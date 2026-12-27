// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/ofzhur/meshi/internal/version"
)

// postgresDialect is a database on a PostgreSQL server.
//
// Writes run one after the other, as on SQLite, also when several processes
// write: each begins by locking the one row of meta. That lock ends with the
// transaction, so nobody may hold it while he waits for something else.
type postgresDialect struct {
	log logr.Logger
	at  Postgres
	// keys are the keys of the process, and session is the name of its sessions,
	// which says which ones it has.
	keys    *keyring
	session sessionName
	// password is that of the role, and key the key of its certificate, if it
	// has one.
	password postgresPassword
	key      privateFile
	// changes wakes the watches of this process, and end has the process end.
	changes *hub
	end     func(why error)
	// steps make the tables of this meshi, objects is its version of the
	// objects, and release its name.
	steps   []postgresMigration
	objects int
	release string
	// beginning stores what a new database begins with, if anything, and made
	// says that this process has made the tables.
	beginning func(ctx context.Context, tx transaction) error
	made      bool
	// asItIs is Options.AsItIs, and lost Options.Lost.
	asItIs bool
	lost   func(at, last time.Time, why string)
	// lockWait, listening and historyChanges are the metrics.
	lockWait       prometheus.Histogram
	listening      prometheus.Gauge
	historyChanges prometheus.Counter

	config          *pgx.ConnConfig
	writer, readers *sql.DB
	servers         servers
	seen            histories
	gone            absences

	// ends are the ends of the writes that are being found out (postgresEnd).
	// Their context is ending, until close calls giveUp.
	ends   sync.WaitGroup
	ending context.Context
	giveUp context.CancelFunc
}

var _ dialect = (*postgresDialect)(nil)

func newPostgresDialect(at Postgres, keys *keyring, log logr.Logger, changes *hub, end func(why error)) *postgresDialect {
	const danger = "can sign in to the database, and is the administrator of meshi there"
	d := &postgresDialect{log: log, at: at, keys: keys, session: newSessionName(version.Version), changes: changes, end: end,
		password: postgresPassword{given: at.Password, file: privateFile{log: log, name: at.PasswordFile, what: "the password file of the database", danger: danger}},
		key:      privateFile{log: log, name: at.Key, what: "the key of the certificate for the database", danger: danger},
		steps:    postgresMigrations, objects: objectVersion, release: version.Version,
		lockWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "meshi_database_lock_wait_seconds",
			Help:    "How long writes waited for those before them, of this and of other processes, before they had the lock of the writes. Those that gave up count too.",
			Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 15, 20},
		}),
		listening: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "meshi_database_listening",
			Help: "1 while the database tells this process of the writes of other processes, 0 while the process has to look for them every few seconds.",
		}),
		historyChanges: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "meshi_database_history_changes_total",
			Help: "How often the database went on with a new history since this process started: its server was started again or replaced by another one, or the database was put back from a backup. All lists are read again then.",
		}),
	}
	d.ending, d.giveUp = context.WithCancel(context.Background())
	return d
}

func (d *postgresDialect) open(ctx context.Context) (readers querier, err error) {
	if d.config, err = d.at.config(); err != nil {
		return nil, fmt.Errorf("opening the database %s: %w", d.at, err)
	}
	d.writer, d.readers = d.pool(1, usedToWrite), d.pool(postgresReaders, usedToRead)
	if err := d.check(ctx); err != nil {
		return nil, fmt.Errorf("opening the database %s: %w", d.at, err)
	}
	return postgresPool{d.readers}, nil
}

// background hears of the writes of other processes. What writes have
// replaced, the server removes by itself (autovacuum).
func (d *postgresDialect) background(ctx context.Context) {
	d.gone.looked(true, time.Now()) // it was just opened
	(&lookout{d: d}).run(ctx)
}

// closeWait is how long close waits for the end of a COMMIT.
const closeWait = 5 * time.Second

func (d *postgresDialect) close() error {
	impatient := time.AfterFunc(closeWait, d.giveUp)
	d.ends.Wait()
	impatient.Stop()
	d.giveUp()
	var err error
	for _, db := range []*sql.DB{d.readers, d.writer} {
		if db != nil {
			waitUnused(db)
			err = errors.Join(err, db.Close())
		}
	}
	return err
}

func (d *postgresDialect) name() string { return d.at.String() }

// sizes asks the server, and has nothing when it does not answer soon.
func (d *postgresDialect) sizes() map[string]int64 {
	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	var size int64
	if err := d.readers.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&size); err != nil {
		return nil
	}
	return map[string]int64{"database": size}
}

func (d *postgresDialect) metrics() []prometheus.Collector {
	return []prometheus.Collector{d.lockWait, d.listening, d.historyChanges}
}

func (*postgresDialect) limit(a access) time.Duration {
	if a == accessWrite {
		return writeLimit
	}
	return readLimit
}

// clean has nothing to do. What was deleted stays in the server's files, its
// log and its backups for a while; a Secret among it is encrypted.
func (*postgresDialect) clean(context.Context) error { return nil }

// untilCompaction is about compactInterval. Several processes that have
// started together do not come at the same moment then. What one of them has
// removed, the next one does not find any more.
func (*postgresDialect) untilCompaction() time.Duration {
	return compactInterval*4/5 + rand.N(compactInterval*2/5)
}

// postgresKeyID is keyID for PostgreSQL, where sealed is a BYTEA.
var postgresKeyID = `encode(substr(sealed, 1, ` + strconv.Itoa(keyIDSize) + `), 'escape')`

func (*postgresDialect) keyID() string { return postgresKeyID }

// abandonedSettings let the server end a transaction whose meshi is frozen
// or cut off: after idleTimeout between two statements, and after 11 s in the
// middle of a message when the network is gone, where the first one does not
// run. What they leave, a write that waits for the lock ends (endAbandoned).
// They end with the transaction, as all settings here do: the session may go
// on to other clients (pgbouncer). The tcp_user_timeout of the session is off
// meanwhile: Linux would go by it, and not by the count of the keepalives.
var abandonedSettings = `SET LOCAL idle_in_transaction_session_timeout = ` + milliseconds(idleTimeout) + `; ` +
	`SET LOCAL tcp_keepalives_idle = 5; SET LOCAL tcp_keepalives_interval = 2; SET LOCAL tcp_keepalives_count = 3; SET LOCAL tcp_user_timeout = 0; `

// milliseconds is d for a setting of the server, and never 0, which means
// for ever.
func milliseconds(d time.Duration) string {
	return strconv.FormatInt(max(1, d.Milliseconds()), 10)
}

// beginRead reads the row of meta first. That makes the moment whose state
// the transaction sees: the lock before it takes none. And all transactions,
// migrations too, begin with that table, so none waits for another that waits
// for it.
func (d *postgresDialect) beginRead(ctx context.Context) (snapshot, error) {
	before := d.seen.now()
	tx, results, err := d.begin(ctx, d.readers, `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; `+abandonedSettings+
		`SET LOCAL statement_timeout = `+milliseconds(readLimit)+`; `+readMeta(before))
	if err != nil {
		return nil, d.unread(ctx, err)
	}
	m, err := d.meets(before, results, func(statement string) ([]*pgconn.Result, error) { return tx.send(ctx, statement) })
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return postgresRead{tx, m.moment}, nil
}

// postgresRead is a read transaction.
type postgresRead struct {
	*postgresTx
	moment moment
}

func (tx postgresRead) at(context.Context) (moment, error) { return tx.moment, nil }

// historyTries is how many new histories one write may begin. It needs one. If
// it needs more, its connections lead to one server after the other.
const historyTries = 3

// beginWrite takes the lock. When the database needs a new history, that is
// stored first, by itself, and then the write begins again.
func (d *postgresDialect) beginWrite(ctx context.Context) (transaction, error) {
	for range historyTries {
		before := d.seen.now()
		tx, err := d.lock(ctx, before)
		if err != nil {
			return nil, err
		}
		if tx.meta.why == "" {
			return tx, nil
		}
		if err := tx.beginHistory(ctx, before); err != nil {
			return nil, err
		}
	}
	return nil, errReplaced
}

// lock begins a transaction and takes the lock of the writes. READ COMMITTED
// lets the write see what the one before it has stored, for which it may have
// waited; with REPEATABLE READ it would fail. before is what this process has
// seen until now.
//
// Who waits in vain has to hear it from the server, and not from the end of his
// own time: only then the session that is in the way is ended (endAbandoned).
// So a write that has less time than lockTimeout waits for a part of it only.
// The writes of the Lease are such ones, and often there are no others.
func (d *postgresDialect) lock(ctx context.Context, before sight) (*postgresWrite, error) {
	asked, patience := time.Now(), lockTimeout
	tx, results, err := d.beginWith(ctx, d.writer, func() string {
		// The server ends what this process cannot end any more.
		statement, whole := "0", "0"
		if end, ok := ctx.Deadline(); ok {
			left := time.Until(end)
			statement, whole, patience = milliseconds(left), milliseconds(left+idleTimeout), min(patience, left*3/4)
		}
		return `BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE; ` + abandonedSettings +
			`SET LOCAL lock_timeout = ` + milliseconds(patience) + `; SET LOCAL statement_timeout = ` + statement + `; ` +
			// Servers before 17 do not have this one.
			`SELECT set_config('transaction_timeout', '` + whole + `', true) WHERE current_setting('server_version_num')::int >= 170000; ` +
			// With off, a crash of the server could lose a write that was answered.
			// Whether a write waits for a standby is up to who runs the server.
			`SELECT set_config('synchronous_commit', 'local', true) WHERE current_setting('synchronous_commit') = 'off'; ` +
			lockMeta(before)
	})
	if inVain := sqlState(err) == lockNotAvailable; err == nil || inVain || ctx.Err() != nil {
		d.lockWait.Observe(time.Since(asked).Seconds())
		if inVain {
			sessions := d.endAbandoned(context.WithoutCancel(ctx), `usename = current_user AND backend_xid IS NOT NULL`)
			d.log.Info("a write waited in vain for the one before it to end; these sessions are in a write", "waited", patience.String(), "sessions", sessions)
		}
	}
	if err != nil {
		return nil, d.unread(ctx, err)
	}
	m, err := d.meets(before, results, func(statement string) ([]*pgconn.Result, error) { return tx.send(ctx, statement) })
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return &postgresWrite{postgresTx: tx, d: d, meta: m, rev: m.rev}, nil
}

// scanRow reads the one row of the last of results, as text.
func scanRow(results []*pgconn.Result, into ...any) error {
	if n := len(results); n == 0 || len(results[n-1].Rows) != 1 || len(results[n-1].Rows[0]) != len(into) {
		return errors.New("the database has no row in the table meta")
	}
	for i, v := range results[len(results)-1].Rows[0] {
		var err error
		switch to := into[i].(type) {
		case *string:
			*to = string(v)
		case *int64:
			*to, err = strconv.ParseInt(string(v), 10, 64)
		case *int:
			*to, err = strconv.Atoi(string(v))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// endAbandoned names the sessions for which which is true, and ends the
// transactions of meshi among them that no setting ends (abandonedSettings).
//
// That is where the server has waited for its client for a while in the middle
// of a message: to read the rest of it, or to hand over an answer. The time
// for an idle transaction does not run then, and the kernel of a frozen
// process still answers the keepalives. Nothing of such a transaction is
// stored, and when its process goes on after all, the write begins again
// (mayRepeat). A COMMIT that waits for a standby waits for no client.
func (d *postgresDialect) endAbandoned(ctx context.Context, which string) (sessions []string) {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	// What a session of another role does, the server does not say.
	rows, err := d.readers.QueryContext(ctx, `SELECT pid, application_name, usename, coalesce(state, ''), coalesce(wait_event, ''), coalesce(xact_start::text, 'a time that is not shown'),
			CASE WHEN state = 'active' AND wait_event IN ('ClientRead', 'ClientWrite') AND clock_timestamp() - state_change > `+milliseconds(idleTimeout)+` * interval '1 ms'
					AND split_part(application_name, ' ', 1) = '`+applicationName+`' AND usename = current_user
				THEN pg_terminate_backend(pid) ELSE false END
		FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid() AND `+which+` ORDER BY xact_start`)
	if err != nil {
		return nil // who waited in vain has his error
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var pid int
		var program, role, state, waits, since string
		var ended bool
		if err := rows.Scan(&pid, &program, &role, &state, &waits, &since, &ended); err != nil {
			return sessions
		}
		session := strings.TrimSpace(strings.TrimRight(fmt.Sprintf("%d (%s, role %s) since %s: %s %s", pid, program, role, since, state, waits), ": "))
		if ended {
			session += ", whose client did not go on: ended"
		}
		sessions = append(sessions, session)
	}
	return sessions
}

// postgresTx is a transaction. It has its connection for itself, and gives
// it back with Rollback or finish.
//
// It is not a sql.Tx, as that can neither begin and lock in one message nor
// let a COMMIT go on after its context has ended.
type postgresTx struct {
	conn *sql.Conn
	over bool
}

// begin sends statements, which begin a transaction, on a connection of
// its own.
func (d *postgresDialect) begin(ctx context.Context, pool *sql.DB, statements string) (*postgresTx, []*pgconn.Result, error) {
	return d.beginWith(ctx, pool, func() string { return statements })
}

// beginWith is begin for statements that say how much time is left once the
// connection is there: whoever has it may keep it for a while.
func (d *postgresDialect) beginWith(ctx context.Context, pool *sql.DB, statements func() string) (*postgresTx, []*pgconn.Result, error) {
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx := &postgresTx{conn: conn}
	results, err := tx.send(ctx, statements())
	if err != nil {
		_ = tx.Rollback()
		return nil, nil, err
	}
	return tx, results, nil
}

// send runs statements that have no parameters, in one message.
func (tx *postgresTx) send(ctx context.Context, statements string) (results []*pgconn.Result, err error) {
	err = tx.raw(func(conn *pgconn.PgConn) error {
		results, err = conn.Exec(ctx, statements).ReadAll()
		return err
	})
	return results, err
}

// raw runs fn with the driver's connection.
func (tx *postgresTx) raw(fn func(conn *pgconn.PgConn) error) error {
	return tx.conn.Raw(func(c any) error { return fn(c.(*stdlib.Conn).Conn().PgConn()) })
}

func (tx *postgresTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return tx.conn.QueryRowContext(ctx, numbered(query), storable(args)...)
}

func (tx *postgresTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return tx.conn.QueryContext(ctx, numbered(query), storable(args)...)
}

func (tx *postgresTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return tx.conn.ExecContext(ctx, numbered(query), storable(args)...)
}

// execAll sends all of them before it reads the first answer, so they cost
// one round trip together.
func (tx *postgresTx) execAll(ctx context.Context, all []statement) error {
	batch := &pgx.Batch{}
	for _, st := range all {
		batch.Queue(numbered(st.query), storable(st.args)...)
	}
	return tx.conn.Raw(func(c any) error {
		results := c.(*stdlib.Conn).Conn().SendBatch(ctx, batch)
		defer func() { _ = results.Close() }() // its error is that of a statement
		for _, st := range all {
			tag, err := results.Exec()
			if err := st.ran(tag.RowsAffected(), err); err != nil {
				return err
			}
		}
		return results.Close()
	})
}

// rollbackTimeout is how long the server may take to end a transaction.
const rollbackTimeout = 2 * time.Second

// Rollback ends the transaction if it has not ended, whatever has become of
// its context. The server does it too, when it hears that the connection is
// closed.
func (tx *postgresTx) Rollback() error {
	if tx.over {
		return nil
	}
	tx.over = true
	return tx.rollback()
}

func (tx *postgresTx) rollback() error {
	ctx, cancel := context.WithTimeout(context.Background(), rollbackTimeout)
	defer cancel()
	if _, err := tx.send(ctx, `ROLLBACK`); err != nil {
		tx.drop()
	}
	return tx.conn.Close()
}

// drop closes the connection, which then does not go back to its pool.
func (tx *postgresTx) drop() {
	_ = tx.conn.Raw(func(any) error { return driver.ErrBadConn })
}

// postgresPool runs single statements.
type postgresPool struct{ db *sql.DB }

func (p postgresPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return p.db.QueryRowContext(ctx, numbered(query), storable(args)...)
}

func (p postgresPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return p.db.QueryContext(ctx, numbered(query), storable(args)...)
}

// numberedStatements are the Store's statements as PostgreSQL takes them.
// There are some dozens, all of them constants.
var numberedStatements sync.Map

// numbered is query with $1, $2, ... for its question marks. None of the
// Store's statements has one that is anything else.
func numbered(query string) string {
	if known, ok := numberedStatements.Load(query); ok {
		return known.(string)
	}
	var out strings.Builder
	for i, part := range strings.Split(query, "?") {
		if i > 0 {
			out.WriteString("$" + strconv.Itoa(i))
		}
		out.WriteString(part)
	}
	numberedStatements.Store(query, out.String())
	return out.String()
}

// storable is args without what PostgreSQL does not take in a text: the
// character NUL, and bytes that are no UTF-8. A client can ask for a name
// with them. No object has such a name, so nothing is found for it, and that
// is the answer.
func storable(args []any) []any {
	for i, arg := range args {
		if s, ok := arg.(string); ok {
			args[i] = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
		}
	}
	return args
}
