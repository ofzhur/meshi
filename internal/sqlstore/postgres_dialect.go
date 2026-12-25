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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// postgresDialect is a database on a PostgreSQL server.
//
// Writes run one after the other, as on SQLite, also when several processes
// write: each begins by locking the one row of meta. That lock ends with the
// transaction, so nobody may hold it while he waits for something else.
type postgresDialect struct {
	log logr.Logger
	at  Postgres
	// wake wakes the watches of a kind.
	wake func(kind string)

	config          *pgx.ConnConfig
	writer, readers *sql.DB

	// ends are the ends of the writes that are being found out (postgresEnd).
	// Their context is ending, until close calls giveUp.
	ends   sync.WaitGroup
	ending context.Context
	giveUp context.CancelFunc
}

var _ dialect = (*postgresDialect)(nil)

func newPostgresDialect(at Postgres, log logr.Logger, wake func(kind string)) *postgresDialect {
	d := &postgresDialect{log: log, at: at, wake: wake}
	d.ending, d.giveUp = context.WithCancel(context.Background())
	return d
}

func (d *postgresDialect) open(ctx context.Context) (writer, readers querier, err error) {
	if d.config, err = d.at.config(); err != nil {
		return nil, nil, fmt.Errorf("opening the database %s: %w", d.at, err)
	}
	d.writer, d.readers = d.pool(1), d.pool(postgresReaders)
	if err := d.check(ctx); err != nil {
		return nil, nil, fmt.Errorf("opening the database %s: %w", d.at, err)
	}
	return postgresPool{d.writer}, postgresPool{d.readers}, nil
}

func (d *postgresDialect) update(ctx context.Context) error {
	return d.catchUp(ctx, postgresMigrations, objectVersion)
}

// background has nothing to do: the server removes by itself what writes
// have replaced (autovacuum).
func (*postgresDialect) background(context.Context) {}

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

func (*postgresDialect) limit(a access) time.Duration {
	if a == accessWrite {
		return writeLimit
	}
	return readLimit
}

// clean has nothing to do. What was deleted stays in the server's files, its
// log and its backups for a while; a Secret among it is encrypted.
func (*postgresDialect) clean(context.Context) error { return nil }

// postgresKeyID is keyID for PostgreSQL, where sealed is a BYTEA.
var postgresKeyID = `encode(substr(sealed, 1, ` + strconv.Itoa(keyIDSize) + `), 'escape')`

func (*postgresDialect) keyID() string { return postgresKeyID }

// abandonedSettings let the server end a transaction whose meshi is frozen
// or cut off: after idleTimeout between two statements, and after 11 s in the
// middle of a message, where the first one does not run. They end with the
// transaction, as all settings here do: the session may go on to other
// clients (pgbouncer).
var abandonedSettings = `SET LOCAL idle_in_transaction_session_timeout = ` + milliseconds(idleTimeout) + `; ` +
	`SET LOCAL tcp_keepalives_idle = 5; SET LOCAL tcp_keepalives_interval = 2; SET LOCAL tcp_keepalives_count = 3; `

// milliseconds is d for a setting of the server, and never 0, which means
// for ever.
func milliseconds(d time.Duration) string {
	return strconv.FormatInt(max(1, d.Milliseconds()), 10)
}

// beginRead reads the row of meta first. That makes the moment whose state
// the transaction sees. And all transactions, migrations too, begin with that
// table, so none waits for another that waits for it.
func (d *postgresDialect) beginRead(ctx context.Context) (snapshot, error) {
	tx, _, err := d.begin(ctx, d.readers, `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; `+abandonedSettings+
		`SET LOCAL statement_timeout = `+milliseconds(readLimit)+`; SELECT rev FROM meta WHERE id = 1`)
	if err != nil {
		return nil, err
	}
	return tx, nil
}

// beginWrite takes the lock. READ COMMITTED lets the write see what the one
// before it has stored, for which it may have waited; with REPEATABLE READ it
// would fail.
func (d *postgresDialect) beginWrite(ctx context.Context) (transaction, error) {
	// The server ends what this process cannot end any more.
	statement, whole := "0", "0"
	if end, ok := ctx.Deadline(); ok {
		statement, whole = milliseconds(time.Until(end)), milliseconds(time.Until(end)+idleTimeout)
	}
	tx, results, err := d.begin(ctx, d.writer, `BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE; `+abandonedSettings+
		`SET LOCAL lock_timeout = `+milliseconds(lockTimeout)+`; SET LOCAL statement_timeout = `+statement+`; `+
		// Servers before 17 do not have this one.
		`SELECT set_config('transaction_timeout', '`+whole+`', true) WHERE current_setting('server_version_num')::int >= 170000; `+
		// With off, a crash of the server could lose a write that was answered.
		// Whether a write waits for a standby is up to who runs the server.
		`SELECT set_config('synchronous_commit', 'local', true) WHERE current_setting('synchronous_commit') = 'off'; `+
		`SELECT m.rev, (extract(epoch FROM clock_timestamp()) * 1000000)::bigint FROM (SELECT rev FROM meta WHERE id = 1 FOR UPDATE) m`)
	if err != nil {
		if sqlState(err) == lockNotAvailable {
			d.logWriters(context.WithoutCancel(ctx))
		}
		return nil, err
	}
	out := &postgresWrite{postgresTx: tx, d: d}
	var micros int64
	if err := scanRow(results, &out.rev, &micros); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	out.began, out.at = out.rev, time.UnixMicro(micros)
	return out, nil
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
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// logWriters names the transactions that may hold the lock of the writes.
func (d *postgresDialect) logWriters(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	rows, err := d.readers.QueryContext(ctx, `SELECT pid, application_name, state, coalesce(wait_event, ''), xact_start::text FROM pg_stat_activity
		WHERE datname = current_database() AND usename = current_user AND backend_xid IS NOT NULL ORDER BY xact_start`)
	if err != nil {
		return // the request that waited in vain has its error
	}
	defer func() { _ = rows.Close() }()
	var sessions []string
	for rows.Next() {
		var pid int
		var program, state, waits, since string
		if err := rows.Scan(&pid, &program, &state, &waits, &since); err != nil {
			return
		}
		sessions = append(sessions, strings.TrimSpace(fmt.Sprintf("%d (%s) since %s: %s %s", pid, program, since, state, waits)))
	}
	d.log.Info("a write waited in vain for the one before it to end; these sessions are in a write", "waited", lockTimeout.String(), "sessions", sessions)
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
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx := &postgresTx{conn: conn}
	results, err := tx.send(ctx, statements)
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
