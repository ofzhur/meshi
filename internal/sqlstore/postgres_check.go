// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"k8s.io/apimachinery/pkg/types"
)

// checkName is the first word of the name that the server shows for a check. It
// is another one than applicationName, for a check is no meshi that has the
// database open (replicas).
const checkName = "meshi-check"

// ServerReport is what a check found out about the server of a database.
type ServerReport struct {
	// Version is that of the server.
	Version string
	// Standby says that the server only follows another one, and Followers how
	// many connections for a standby, or for a backup, it has itself.
	Standby   bool
	Followers int
	// Way is how the connection is protected.
	Way string
	// Fsync, SynchronousCommit and SynchronousStandbyNames are the settings
	// that say when a write is safe.
	Fsync, SynchronousCommit, SynchronousStandbyNames string
	// Ahead is how far the clock of the server is ahead of that of this machine.
	Ahead time.Duration
	// Meshis are the ones that are connected to the database now.
	Meshis []string
	// SealKey is the id of the key that seals, which every backup needs.
	SealKey string
	// Change says how far a change of the key is. It is nil when the check has
	// ended before it asked.
	Change *KeyChange
	// LostAt is Store.LostAt. Moved says that the database is on another server
	// than the one that a meshi has written on last, or was put back from a
	// backup, and that no meshi has written since. LastWrite is the time of the last
	// write that is there from before that, by the clock of the server then, or the
	// zero time when the database does not know it any more: an hour or so after a
	// loss was noted it forgets the times of the writes before (commits).
	LostAt    time.Time
	Moved     bool
	LastWrite time.Time
	// TokensWritten is when ServerCheck.Tokens was written, by the clock of the
	// server then, and the zero time when there is no such Secret.
	TokensWritten time.Time
	// Notes are what a person should know, and need not do anything about.
	Notes []string
}

// ServerCheck is what CheckPostgres looks at.
type ServerCheck struct {
	Postgres Postgres
	KeyFile  string
	// Tokens is the Secret with the shared tokens, if they are in the database.
	Tokens types.NamespacedName
	// Lease is that of the meshi that leads. LostOnServer looks at it.
	Lease types.NamespacedName
	Log   logr.Logger
}

// CheckPostgres looks at a whole database on a server: its versions, every row,
// whether the keys in the key file open every Secret, and what the server says
// about itself. It changes nothing, and can run beside any number of meshis.
//
// Its error is for a database that it cannot read at all. What it finds in one
// that it can is in the Report.
func CheckPostgres(ctx context.Context, what ServerCheck) (_ *Report, err error) {
	d := newPostgresDialect(what.Postgres, &keyring{log: what.Log}, what.Log, &hub{}, func(error) {})
	defer d.giveUp()
	r := &Report{File: d.at.String(), KeyFile: what.KeyFile, KnownTables: len(d.steps), KnownObjects: d.objects, Server: &ServerReport{}}
	failed := func(err error) error {
		return d.advise(fmt.Errorf("checking the database %s: %w", d.at, endedBy(ctx, err)))
	}
	if d.config, err = d.at.config(); err != nil {
		return nil, failed(err)
	}
	db, err := d.checkConnection(ctx)
	if err != nil {
		return nil, failed(err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	d.readers = db
	if err := r.server(ctx, d, db); err != nil {
		return nil, failed(err)
	}
	ring := readKeyRing(what.KeyFile)
	// One transaction, for the state of one moment.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, failed(err)
	}
	defer func() { _ = tx.Rollback() }()
	have, _, err := d.versions(ctx, tx)
	if err != nil {
		return nil, failed(err)
	}
	if have.tables == 0 && len(r.Problems) == 0 {
		return nil, failed(ErrNoTables)
	}
	if have.tables == 0 {
		// To start the service, as that error says, would not do.
		r.Server.note("it is empty: a meshi that starts makes the tables, once the problems are gone")
		return r, nil
	}
	r.Tables, r.Objects = have.tables, have.objects
	if have.newer(d.knows()) {
		// Whatever else there is to read, this meshi would read it wrong.
		r.Problems = append(r.Problems, "a newer meshi has written it: update this one")
		return r, nil
	}
	if have != d.knows() {
		r.Server.note("it is that of an older meshi, and the next start of this one brings it up to date")
	}
	var unfinished int
	if err := tx.QueryRowContext(ctx, unfinishedTables()).Scan(&unfinished); err != nil {
		return nil, failed(err)
	}
	if unfinished > 0 {
		r.Problems = append(r.Problems, errUnfinished.Error()+": wait until that has ended, or put the backup into another, empty database")
		return r, nil
	}
	// The key file was read before that moment, and is read again after it: a
	// change of the key may be under way.
	ring = readKeyRing(what.KeyFile).with(ring)
	for _, step := range []func() error{
		func() error { return r.rows(ctx, tx) },
		func() error { return r.count(ctx, tx) },
		func() error { return r.meta(ctx, tx, what.Tokens) },
		func() error { return r.postgresSecrets(ctx, tx, ring) },
	} {
		if err := step(); err != nil {
			if code := sqlState(err); class(code) == "XX" || code == "58030" {
				r.Problems = append(r.Problems, "the database is damaged ("+err.Error()+"): put a backup back, or take a standby in its place")
				return r, nil
			}
			return nil, failed(err)
		}
	}
	return r, r.connected(ctx, d, tx)
}

func (s *ServerReport) note(format string, args ...any) {
	s.Notes = append(s.Notes, fmt.Sprintf(format, args...))
}

// checkConnection is a pool of one connection for a check: to a server that
// takes writes, or to a standby when there is no other one. The other
// connections of meshi go to no standby.
func (d *postgresDialect) checkConnection(ctx context.Context) (*sql.DB, error) {
	c := d.config.Copy()
	var err error
	if c.Password, err = d.password.read(); err != nil {
		return nil, err
	}
	d.key.check()
	name := checkName + " " + d.release
	c.RuntimeParams["application_name"] = name[:min(nameSize, len(name))]
	open := func() (*sql.DB, error) {
		db := sql.OpenDB(connector{d: d, Connector: stdlib.GetConnector(*c)})
		db.SetMaxOpenConns(1)
		if err := db.PingContext(ctx); err != nil {
			return nil, errors.Join(err, db.Close())
		}
		return db, nil
	}
	db, err := open()
	if errors.Is(err, pgconn.ErrReadOnlyConnection) {
		c.ValidateConnect = nil
		return open()
	}
	return db, err
}

// lets says that the server lets meshi in without asking for its password. That
// is refused in the first place where no certificate says who the server is
// (Postgres.authentication).
func (d *postgresDialect) lets(ctx context.Context) bool {
	if !d.at.checked() || !d.at.hasPassword() || d.at.Cert != "" {
		return false
	}
	c := d.config.Copy()
	var err error
	if c.Password, err = d.password.read(); err != nil {
		return false
	}
	c.RequireAuth = "scram-sha-256,password,md5"
	conn, err := pgx.ConnectConfig(ctx, c)
	if err != nil {
		return strings.Contains(err.Error(), unasked)
	}
	_ = conn.Close(ctx)
	return false
}

// server asks what the server is.
func (r *Report) server(ctx context.Context, d *postgresDialect, db *sql.DB) error {
	s := r.Server
	var version int
	var encoding string
	var clock int64
	asked := time.Now()
	if err := db.QueryRowContext(ctx, `SELECT current_setting('server_version'), current_setting('server_version_num')::int, current_setting('server_encoding'),
			pg_is_in_recovery(), current_setting('fsync'), current_setting('synchronous_commit'), current_setting('synchronous_standby_names'),
			(extract(epoch FROM clock_timestamp()) * 1000000)::bigint, pg_database_size(current_database()), (SELECT count(*) FROM pg_stat_replication)`).
		Scan(&s.Version, &version, &encoding, &s.Standby, &s.Fsync, &s.SynchronousCommit, &s.SynchronousStandbyNames, &clock, &r.Size, &s.Followers); err != nil {
		return err
	}
	s.Ahead = time.UnixMicro(clock).Sub(asked.Add(time.Since(asked) / 2)).Round(time.Second)
	if ahead := s.Ahead.Abs(); ahead >= 10*time.Second {
		s.note("the clocks of the server and of this machine are %s apart: have both follow a time server. The codes of authenticator apps go by the clock of the machine that meshi runs on", ahead)
	}
	if major := version / 10000; major < oldestPostgres {
		r.Problems = append(r.Problems, fmt.Sprintf("the server is PostgreSQL %d, and meshi needs %d or newer", major, oldestPostgres))
	}
	if encoding != "UTF8" {
		r.Problems = append(r.Problems, "the encoding of the database is "+encoding+", and meshi needs UTF8")
	}
	switch {
	case s.Standby && len(d.at.Others) > 0:
		r.Problems = append(r.Problems, "this server is a standby, and meshi finds no server in the URL that takes writes: make one of them the primary, or add the one that is")
	case s.Standby:
		r.Problems = append(r.Problems, "this server is a standby, and takes no writes: name the one that does, or all of them with commas between")
	}
	if s.Fsync != "on" {
		r.Problems = append(r.Problems, "fsync is off on the server: when that loses its power, the whole database may be damaged. Turn it on")
	}
	if s.SynchronousStandbyNames != "" && s.Followers == 0 && s.SynchronousCommit != "off" && s.SynchronousCommit != "local" && !s.Standby {
		r.Problems = append(r.Problems, "every write waits for a standby (synchronous_standby_names), and none is connected: nothing can be stored until one is")
	}
	if d.lets(ctx) {
		s.note("the server lets the role in without asking for the password that meshi has: so do others who reach it get in. Look at the line for the role in its pg_hba.conf (trust, peer)")
	}
	if s.SynchronousCommit == "off" {
		s.note("synchronous_commit is off on the server. meshi waits for the disk all the same, but for no standby")
	}
	if !s.Standby {
		var origin string
		if err := db.QueryRowContext(ctx, `SELECT `+serverOrigin).Scan(&origin); err != nil {
			unnamed := (*unnamedServerError)(nil)
			if err = unnamedServer(err); !errors.As(err, &unnamed) {
				return err
			}
			r.Problems = append(r.Problems, err.Error())
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.Raw(func(c any) error {
		s.Way = d.way(c.(*stdlib.Conn).Conn().PgConn())
		return nil
	}); err != nil {
		return err
	}
	return s.rights(ctx, d, conn)
}

// way says how conn is protected.
func (d *postgresDialect) way(conn *pgconn.PgConn) string {
	secured, ok := conn.Conn().(*tls.Conn)
	switch {
	case !ok && d.at.local():
		return "no TLS, and no network between"
	case !ok:
		return "no TLS: whoever is between can read and change everything (sslmode=disable)"
	}
	version := tls.VersionName(secured.ConnectionState().Version)
	switch d.at.tls() {
	case tlsFull:
		return version + ", with a checked certificate for the name of the server"
	case tlsChain:
		return version + ", with a checked certificate, for whatever name (sslmode=verify-ca)"
	}
	return version + ", with a certificate that nobody checks (sslmode=require)"
}

// rights notes what the role may do on the server that meshi has no use for,
// and who else can write in the tables.
func (s *ServerReport) rights(ctx context.Context, d *postgresDialect, db querier) error {
	var role, may string
	if err := db.QueryRowContext(ctx, `SELECT rolname, concat_ws(', ',
			CASE WHEN rolsuper THEN 'it is a superuser' END,
			CASE WHEN rolcreaterole AND NOT rolsuper THEN 'it can make other roles (CREATEROLE)' END,
			CASE WHEN rolcreatedb AND NOT rolsuper THEN 'it can make databases (CREATEDB)' END,
			CASE WHEN rolreplication AND NOT rolsuper THEN 'it can copy the whole server (REPLICATION)' END,
			CASE WHEN rolbypassrls AND NOT rolsuper THEN 'no row is hidden from it (BYPASSRLS)' END,
			(SELECT 'it has the rights of ' || string_agg(g.rolname, ' and ' ORDER BY g.rolname) FROM pg_roles g
				WHERE NOT r.rolsuper AND pg_has_role(r.oid, g.oid, 'MEMBER') AND g.rolname IN ('pg_execute_server_program', 'pg_read_server_files',
					'pg_write_server_files', 'pg_read_all_data', 'pg_write_all_data', 'pg_signal_backend', 'pg_checkpoint', 'pg_maintain', 'pg_create_subscription')))
		FROM pg_roles r WHERE rolname = current_user`).Scan(&role, &may); err != nil {
		return err
	}
	if may != "" {
		s.note("the role %s has more rights on the server than meshi needs: %s. Whoever gets its password has them too", role, may)
	}
	// Whoever is given a right on a table or on a column, owns one, or belongs to a
	// role that does. TRIGGER is such a right: a function of whoever has it runs
	// with the rights of the role that writes next. Superusers write everywhere.
	var others string
	var open bool
	if err := db.QueryRowContext(ctx, `WITH tables AS (SELECT oid, relowner, relacl FROM pg_class WHERE oid IN (SELECT to_regclass(name)::oid FROM `+theTables()+`)),
			may AS (
				SELECT a.grantee AS role FROM tables, aclexplode(relacl) a WHERE a.privilege_type IN ('INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'TRIGGER')
				UNION SELECT a.grantee FROM pg_attribute c, aclexplode(c.attacl) a WHERE c.attrelid IN (SELECT oid FROM tables) AND a.privilege_type IN ('INSERT', 'UPDATE')
				UNION SELECT relowner FROM tables
				UNION SELECT oid FROM pg_roles WHERE rolname IN ('pg_write_all_data', current_user))
		SELECT coalesce(string_agg(who, ', ' ORDER BY who), ''), has_database_privilege('public', current_database(), 'CONNECT') FROM (
			SELECT 'every role (PUBLIC)' AS who FROM may WHERE role = 0
			UNION SELECT rolname::text FROM pg_roles r WHERE rolname <> current_user AND rolname !~ '^pg_' AND
				(oid IN (SELECT role FROM may) OR NOT rolsuper AND EXISTS (SELECT 1 FROM may WHERE role <> 0 AND pg_has_role(r.oid, role, 'MEMBER')))) w`).Scan(&others, &open); err != nil {
		return err
	}
	if others != "" {
		s.note("others than the role %s can write in meshi's tables, and so are its administrators: %s", role, others)
	}
	if open {
		s.note("every role that the server lets in may connect to this database, and whoever does can keep a meshi from starting. As an administrator of the server: REVOKE CONNECT, TEMPORARY ON DATABASE %s FROM PUBLIC;", Identifier(d.at.Database))
	}
	return nil
}

// Identifier is a name for SQL. It has quotes, as it may be a word of SQL, but
// where it begins as meshi's own names do.
func Identifier(name string) string {
	if strings.HasPrefix(name, "meshi") && !strings.ContainsFunc(name, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' }) {
		return name
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// rows has the server read every row, with what it keeps apart from the table.
func (r *Report) rows(ctx context.Context, tx querier) error {
	var bytes int64
	return tx.QueryRowContext(ctx, `SELECT ((SELECT coalesce(sum(length(uid) + length(data) + coalesce(length(sealed), 0)), 0) FROM objects)
		+ (SELECT coalesce(sum(length(owner_uid) + length(name)), 0) FROM owners) + (SELECT coalesce(sum(length(name) + length(data)), 0) FROM tombstones)
		+ (SELECT coalesce(sum(rev % 2), 0) FROM compactions) + (SELECT coalesce(sum(length(id::text)), 0) FROM commits))::bigint`).Scan(&bytes)
}

// meta reads what the database says about itself, and when the tokens were
// written.
func (r *Report) meta(ctx context.Context, tx querier, tokens types.NamespacedName) error {
	s := r.Server
	var lost, last int64
	var next string
	// A standby cannot say where it is in the log, and so not which server it is.
	origin := serverOrigin + ` || ' ' || 'meta'::regclass::oid`
	if s.Standby || len(r.Problems) > 0 {
		origin = `origin`
	}
	// A loss is noted together with a new history. What a later one began after is
	// no loss.
	if err := tx.QueryRowContext(ctx, `SELECT seal_key, next_key, coalesce(lost_at, 0), moved, coalesce(CASE
				WHEN moved THEN (SELECT max(written) FROM commits)
				WHEN lost_at >= history_at THEN (SELECT max(written) FROM commits WHERE rev < history_began) END, 0)
			FROM (SELECT *, origin <> `+origin+` AS moved FROM meta WHERE id = 1) m`).Scan(&s.SealKey, &next, &lost, &s.Moved, &last); err != nil {
		return err
	}
	s.Change = &KeyChange{KeyFile: r.KeyFile, Seals: s.SealKey, Next: next}
	if lost != 0 {
		s.LostAt = time.UnixMicro(lost)
	}
	if last != 0 {
		s.LastWrite = time.Unix(last, 0)
	}
	var written int64
	switch err := tx.QueryRowContext(ctx, `SELECT written FROM objects WHERE kind = 'secrets' AND namespace = $1 AND name = $2`, tokens.Namespace, tokens.Name).Scan(&written); {
	case err == nil:
		s.TokensWritten = time.Unix(written, 0)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return nil
}

// postgresSecrets is secrets for a server, where a key file is never made for a
// database that has its tables.
func (r *Report) postgresSecrets(ctx context.Context, tx querier, ring keyRing) error {
	_, lost, unreadable, err := r.openSecrets(ctx, tx, ring)
	if err != nil {
		return err
	}
	seal := r.Server.SealKey
	if !ring.keys.has(seal) && !slices.Contains(lost, seal) {
		lost = append([]string{seal}, lost...)
		r.Keys = append(r.Keys, KeyUse{ID: seal})
	}
	hidden := ring.lines.hidden(r.KeyFile, lost)
	switch missing := strings.Join(lost, " and the key "); {
	case hidden != nil:
		r.Problems = append(r.Problems, fmt.Sprintf("the database's key file: %v", hidden))
	case errors.Is(ring.err, fs.ErrNotExist):
		r.Problems = append(r.Problems, fmt.Sprintf("the database has secrets under the key %s, and the key file %s does not exist: %s", missing, r.KeyFile, adviceKeyFile))
	case ring.err != nil:
		r.Problems = append(r.Problems, fmt.Sprintf("the database's key file: %v", ring.err))
	case len(lost) > 0:
		r.Problems = append(r.Problems, fmt.Sprintf("the database has secrets under the key %s, which is not in the key file %s: %s", missing, r.KeyFile, adviceKeyLine))
	}
	r.unreadable(unreadable, "the database")
	needed := []string{seal}
	for _, k := range r.Keys {
		if k.Secrets > 0 && k.ID != seal {
			needed = append(needed, k.ID)
		}
	}
	r.Server.Change.follow(needed, ring.lines)
	return nil
}

// connected are the meshis that have the database open now.
func (r *Report) connected(ctx context.Context, d *postgresDialect, db querier) error {
	all, err := d.replicas(ctx, db)
	if err != nil {
		return fmt.Errorf("asking the database %s who is connected: %w", d.at, endedBy(ctx, err))
	}
	for _, m := range all {
		r.Server.Meshis = append(r.Server.Meshis, m.String())
	}
	r.Server.Change.among(all, d.session.host)
	if lack := machines(all, func(m replica) bool {
		return !slices.Contains(m.keys, r.Server.SealKey) && !slices.Contains(m.keys, noKeys) && !slices.Contains(m.keys, forgetsKey)
	}); lack != "" {
		r.Problems = append(r.Problems, fmt.Sprintf("not every meshi has the key %s, with which the database seals. Copy the key file %s to: %s", r.Server.SealKey, r.KeyFile, lack))
	}
	return nil
}

// ConnectedMeshis are the meshis that have the database open now, for a
// message.
func ConnectedMeshis(ctx context.Context, at Postgres, log logr.Logger) (_ []string, err error) {
	d := newPostgresDialect(at, &keyring{log: log}, log, &hub{}, func(error) {})
	defer d.giveUp()
	if d.config, err = d.at.config(); err != nil {
		return nil, err
	}
	db, err := d.checkConnection(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	all, err := d.replicas(ctx, db)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range all {
		out = append(out, m.String())
	}
	return out, nil
}
