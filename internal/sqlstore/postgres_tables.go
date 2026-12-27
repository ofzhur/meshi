// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// postgresMigrations make the tables, as migrations do for SQLite. Their
// number is the version of the tables on PostgreSQL, which has nothing to do
// with that on SQLite. The version of the objects is the same on both.
//
// An older meshi goes on for a moment after a migration, and finds out from
// the row of meta. So its schema_version, object_version and written_by stay,
// whatever a migration changes (postgresDialect.unread).
var postgresMigrations = []postgresMigration{createPostgresTables}

type postgresMigration func(ctx context.Context, tx *postgresTx) error

// postgresTables are the tables of meshi, in the order in which transactions
// take their locks. A migration that makes another one adds it at the end.
var postgresTables = []string{"meta", "objects", "owners", "tombstones", "compactions", "commits"}

// firstTables is how many of them version 1 has, and so every version.
const firstTables = 6

// theTables is the SQL for the names of those that the database has, as
// name and n: it may be of a version that has fewer.
func theTables() string {
	return `unnest(ARRAY['` + strings.Join(postgresTables, `', '`) + `']) WITH ORDINALITY AS t(name, n) WHERE to_regclass(name) IS NOT NULL`
}

// unfinishedTables is the SQL for how many of them have no primary key. A backup
// that is put back has them all at first, then their rows, one table after the
// other, and the keys once all rows are there (pg_restore).
func unfinishedTables() string {
	return `SELECT count(*) FROM ` + theTables() + ` AND NOT EXISTS (SELECT 1 FROM pg_index WHERE indrelid = to_regclass(name) AND indisprimary)`
}

// finished reads the answer to unfinishedTables.
func finished(results []*pgconn.Result) error {
	var n int
	if err := scanRow(results, &n); err != nil || n == 0 {
		return err
	}
	return errUnfinished
}

// errUnfinished says that not all of the database is there yet. What a process
// would read or begin now, it would have to do again, and nothing would tell it.
var errUnfinished = errors.New("the tables of the database have no keys yet: a backup is being put back, or that was broken off")

// createPostgresTables makes the tables of version 1. createTables says what
// they are for. Only PostgreSQL has commits: a row for each write of the last
// time, by which the write finds out whether it is stored when nothing has
// answered its COMMIT (postgresEnd). And its meta says which history the counter
// counts in, where and when that began, which ones have ended before it, with the
// last revision of each, when writes may have been lost the last time
// (postgresMeta), which meshi the versions are of, and which key seals.
//
// Kinds, namespaces and names sort by their bytes, as in SQLite and in etcd,
// whatever the order of the database is. The other keys do too: another
// version of the server's C library then cannot damage an index.
func createPostgresTables(ctx context.Context, tx *postgresTx) error {
	_, err := tx.send(ctx, `
		CREATE TABLE meta (
			id INTEGER PRIMARY KEY, schema_version INTEGER NOT NULL, object_version INTEGER NOT NULL, written_by TEXT NOT NULL,
			rev BIGINT NOT NULL, history UUID NOT NULL, history_began BIGINT NOT NULL, history_at BIGINT NOT NULL DEFAULT 0, ended JSONB NOT NULL DEFAULT '{}',
			server_start BIGINT NOT NULL, origin TEXT NOT NULL, lost_at BIGINT,
			seal_key TEXT NOT NULL DEFAULT '', next_key TEXT NOT NULL DEFAULT '');
		INSERT INTO meta (id, schema_version, object_version, written_by, rev, history, history_began, server_start, origin)
			SELECT 1, 0, 0, '', 1, gen_random_uuid(), 0, `+serverStart+`, `+serverOrigin+` || ' ' || 'meta'::regclass::oid;

		CREATE TABLE objects (
			kind TEXT COLLATE "C" NOT NULL, namespace TEXT COLLATE "C" NOT NULL, name TEXT COLLATE "C" NOT NULL,
			uid TEXT COLLATE "C" NOT NULL UNIQUE,
			created BIGINT NOT NULL, rev BIGINT NOT NULL, written BIGINT NOT NULL,
			data TEXT NOT NULL, sealed BYTEA,
			PRIMARY KEY (kind, namespace, name));
		CREATE INDEX objects_by_revision ON objects (kind, rev);

		CREATE TABLE owners (
			owner_uid TEXT COLLATE "C" NOT NULL,
			kind TEXT COLLATE "C" NOT NULL, namespace TEXT COLLATE "C" NOT NULL, name TEXT COLLATE "C" NOT NULL,
			PRIMARY KEY (owner_uid, kind, namespace, name));
		CREATE INDEX owners_by_dependent ON owners (kind, namespace, name);

		CREATE TABLE tombstones (
			rev BIGINT PRIMARY KEY,
			kind TEXT COLLATE "C" NOT NULL, namespace TEXT COLLATE "C" NOT NULL, name TEXT COLLATE "C" NOT NULL,
			created BIGINT NOT NULL, deleted BIGINT NOT NULL, data TEXT NOT NULL);
		CREATE INDEX tombstones_by_kind ON tombstones (kind, rev);

		CREATE TABLE compactions (kind TEXT COLLATE "C" PRIMARY KEY, rev BIGINT NOT NULL);

		CREATE TABLE commits (id UUID PRIMARY KEY, rev BIGINT NOT NULL, written BIGINT NOT NULL)`)
	return err
}

// The versions of the server that meshi is tested with.
const (
	oldestPostgres = 15
	newestPostgres = 19
)

// ErrNoTables and errOldTables are for Options.AsItIs.
var (
	// ErrNoTables says that no meshi has made the tables yet.
	ErrNoTables  = errors.New("it is empty, and only a meshi that starts makes the tables: start the service first, or name the right database")
	errOldTables = errors.New("only a meshi that starts brings it up to date: start the service of this version first")
)

// errForeignSchema says that the tables are not those of this meshi.
var errForeignSchema = errors.New("it is not a database for this meshi")

// check refuses a server that meshi cannot work with, and a schema that is
// not meshi's.
func (d *postgresDialect) check(ctx context.Context) error {
	var version int
	var encoding string
	if err := d.readers.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_encoding')`).Scan(&version, &encoding); err != nil {
		return err
	}
	switch major := version / 10000; {
	case major < oldestPostgres:
		return fmt.Errorf("its server is PostgreSQL %d, and meshi needs %d or newer", major, oldestPostgres)
	case major > newestPostgres:
		d.log.Info("the server of the database is newer than the ones that this meshi was tested with", "server", major, "tested", newestPostgres)
	}
	if encoding != "UTF8" {
		return fmt.Errorf("its encoding is %s, and meshi needs UTF8; make the database with ENCODING 'UTF8'", encoding)
	}
	_, _, err := d.currentVersions(ctx)
	return err
}

// currentVersions are the versions beside whatever else runs. An update by
// another process has the tables locked, and this waits for it, but not for
// ever: its COMMIT may wait for a standby that is not there.
func (d *postgresDialect) currentVersions(ctx context.Context) (v versions, writtenBy string, err error) {
	ctx, cancel := context.WithTimeout(ctx, updateLimit)
	defer cancel()
	v, writtenBy, err = d.versions(ctx, postgresPool{d.readers})
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("its tables cannot be read, perhaps because another meshi is updating them: %w", err)
	}
	return v, writtenBy, err
}

// versions are those that the database has, zero for a schema without
// tables, and the meshi that they are of. It refuses other tables than meshi's.
func (d *postgresDialect) versions(ctx context.Context, db querier) (v versions, writtenBy string, err error) {
	var schema, other string
	var tables, own int
	// What belongs to an extension is not another program's.
	if err := db.QueryRowContext(ctx, `
		SELECT coalesce(current_schema(), ''), count(*), count(CASE WHEN c.relname = 'meta' THEN 1 END),
			coalesce((SELECT min(n.nspname::text) FROM pg_namespace n WHERE n.nspname <> current_schema() AND
				(SELECT count(*) FROM pg_class o WHERE o.relnamespace = n.oid AND o.relkind = 'r' AND
					o.relname IN ('`+strings.Join(postgresTables[:firstTables], `', '`)+`')) = `+fmt.Sprint(firstTables)+`), '')
		FROM pg_class c WHERE c.relkind IN ('r', 'p', 'f') AND c.relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema())
			AND NOT EXISTS (SELECT 1 FROM pg_depend e WHERE e.classid = 'pg_class'::regclass AND e.objid = c.oid AND e.deptype = 'e')`).
		Scan(&schema, &tables, &own, &other); err != nil {
		return versions{}, "", err
	}
	switch {
	case schema == "":
		return versions{}, "", errors.New("it has no schema that meshi may use; " + adviceSchema)
	case other != "":
		return versions{}, "", fmt.Errorf("%w: the schema %s has the tables of another meshi, and a database is for one", errForeignSchema, other)
	case tables == 0:
		return versions{}, "", nil
	case own == 0:
		return versions{}, "", fmt.Errorf("%w: the schema %s has the tables of another program", errForeignSchema, schema)
	}
	err = db.QueryRowContext(ctx, `SELECT schema_version, object_version, written_by FROM meta WHERE id = 1`).Scan(&v.tables, &v.objects, &writtenBy)
	if code := sqlState(err); code == undefinedColumn || errors.Is(err, sql.ErrNoRows) || err == nil && v.tables < 1 {
		return versions{}, "", fmt.Errorf("%w: the table meta in the schema %s is another program's", errForeignSchema, schema)
	}
	return v, writtenBy, err
}

// knows are the versions that this meshi writes.
func (d *postgresDialect) knows() versions { return versions{len(d.steps), d.objects} }

// newer says whether v is of a later meshi than one that knows other: such a
// database may hold what that one does not understand.
func (v versions) newer(other versions) bool {
	return v.tables > other.tables || v.objects > other.objects
}

// otherVersionError says that the database that this process has open is not
// of its version any more. It may not write a word there, and has to end:
// started again, it refuses the database, or brings it up to date.
type otherVersionError struct {
	have, knows versions
	writtenBy   string
}

func (e *otherVersionError) Error() string {
	if e.have.newer(e.knows) {
		return fmt.Sprintf("a newer meshi (%s) has taken over the database: update this one", e.writtenBy)
	}
	return fmt.Sprintf("the database is that of an older meshi (%s) now, as from a backup: start this one again, and it brings the database up to date", e.writtenBy)
}

// firstStartLock is the lock that a first start takes, a number that all
// programs of the database share: there is no table yet that it could lock.
const firstStartLock = 0x6d65736869 // "meshi"

// update brings the database to the tables and the objects of this meshi,
// unless it has to stay as it is. Several processes may do that at once: one
// does it, and the others find it done. An update that fails leaves the
// database as it was.
func (d *postgresDialect) update(ctx context.Context) error {
	want := d.knows()
	var last error
	for end := time.Now().Add(updateLimit); ; {
		have, writtenBy, err := d.currentVersions(ctx)
		if err != nil {
			return err
		}
		if have.newer(want) {
			return fmt.Errorf("a newer meshi (%s) has taken it over (tables %d, objects %d; this meshi, %s, knows tables %d, objects %d): update this one",
				writtenBy, have.tables, have.objects, d.release, want.tables, want.objects)
		}
		if have == want {
			return nil
		}
		if d.asItIs && have.tables == 0 {
			return ErrNoTables
		}
		if d.asItIs {
			return fmt.Errorf("it is that of an older meshi (%s): %w", writtenBy, errOldTables)
		}
		// The next round tells whether anything is left to do.
		if last != nil {
			if time.Now().After(end) {
				return last
			}
			d.log.Info("updating the tables of the database did not succeed yet; trying again", "error", last.Error())
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(updatePause):
			}
		}
		if last = d.migrate(ctx, have); last != nil && !passes(last) {
			return last
		}
		if last == nil && have.tables > 0 {
			d.log.Info("brought the tables of the database up to date; every older meshi on it ends now, and needs this version too",
				"was", fmt.Sprintf("%s (tables %d, objects %d)", writtenBy, have.tables, have.objects), "is", fmt.Sprintf("%s (tables %d, objects %d)", d.release, want.tables, want.objects))
		}
		if sqlState(last) == lockNotAvailable {
			// A meshi that is frozen while the server sends it something would
			// be in the way for ever. The next attempt finds it gone.
			if sessions := d.endAbandoned(ctx, usesTables()); len(sessions) > 0 {
				last = fmt.Errorf("these sessions use its tables, which no update can wait for longer: %s: %w", strings.Join(sessions, "; "), last)
			}
		}
	}
}

// usesTables is true for the sessions that have a lock on a table of meshi, for
// as long as an update has waited in vain. Those that have it for a shorter time
// have waited for the update themselves, and got it when that gave up.
func usesTables() string {
	return `pid IN (SELECT pid FROM pg_locks WHERE granted AND locktype = 'relation' AND
	database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND
	relation IN (SELECT to_regclass(name)::oid FROM ` + theTables() + `)) AND
	coalesce(clock_timestamp() - xact_start >= ` + milliseconds(updateLock) + ` * interval '1 ms', true)`
}

// errOvertaken says that another process has changed the tables meanwhile.
var errOvertaken = errors.New("another meshi changed the tables meanwhile")

// passes says whether an update that failed with err may succeed soon.
// After a COMMIT without an answer, the versions tell whether it was stored. A
// connection that cannot be made is one that a reader has just made.
func passes(err error) bool {
	var unanswered *noAnswerError
	var connecting *pgconn.ConnectError
	code := sqlState(err)
	return errors.Is(err, errOvertaken) || errors.Is(err, errUnfinished) || errors.As(err, &unanswered) || errors.As(err, &connecting) || broke(err) || code == lockNotAvailable || code == deadlockDetected
}

// migrate runs the steps that a database with the versions have still
// lacks, in one transaction. Nobody else reads or writes meanwhile.
func (d *postgresDialect) migrate(ctx context.Context, have versions) error {
	// Not a lock on the row of meta: a write that waits for that has a lock on
	// the table already, for which the update would wait.
	lock := fmt.Sprintf(`SELECT pg_advisory_xact_lock(%d)`, firstStartLock)
	if have.tables > 0 {
		var tables string
		if err := d.readers.QueryRowContext(ctx, `SELECT string_agg(name, ', ' ORDER BY n) FROM `+theTables()).Scan(&tables); err != nil {
			return err
		}
		lock = `LOCK TABLE ` + tables + ` IN ACCESS EXCLUSIVE MODE`
	}
	tx, _, err := d.begin(ctx, d.writer, `BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE; `+abandonedSettings+
		`SET LOCAL statement_timeout = 0; SET LOCAL lock_timeout = `+milliseconds(updateLock)+`; `+lock)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now, _, err := d.versions(ctx, tx)
	if err != nil {
		return err
	}
	if now != have {
		return errOvertaken
	}
	// A step would miss the rows that are yet to come.
	if results, err := tx.send(ctx, unfinishedTables()); err != nil {
		return err
	} else if err := finished(results); err != nil {
		return err
	}
	for i, step := range d.steps[have.tables:] {
		if err := step(ctx, tx); err != nil {
			return fmt.Errorf("updating the tables to version %d: %w", have.tables+i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET schema_version = ?, object_version = ?, written_by = ? WHERE id = 1`, len(d.steps), d.objects, d.release); err != nil {
		return err
	}
	if have.tables == 0 {
		if err := d.storeFirst(ctx, tx); err != nil {
			return err
		}
		// Last, so that no key file is made for tables that cannot be. It is on
		// the disk before the database names its key.
		key, err := d.firstKey()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE meta SET seal_key = ? WHERE id = 1`, key); err != nil {
			return err
		}
	}
	tx.over = true
	err = tx.finish(ctx, `COMMIT`)
	// Without an answer the next round finds out whether it is stored. If it is
	// not, this comes here again.
	var unanswered *noAnswerError
	d.made = have.tables == 0 && (err == nil || errors.As(err, &unanswered))
	return err
}

// storeFirst stores the objects that a new database begins with, in the
// transaction that makes the tables: of several first starts at once, the
// objects are those of the one whose tables they are.
func (d *postgresDialect) storeFirst(ctx context.Context, tx *postgresTx) error {
	if d.beginning == nil {
		return nil
	}
	results, err := tx.send(ctx, lockMeta(sight{}))
	if err != nil {
		return err
	}
	m, err := scanMeta(results)
	if err != nil {
		return err
	}
	write := &postgresWrite{postgresTx: tx, d: d, meta: m, rev: m.rev}
	if err := d.beginning(ctx, write); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE meta SET rev = ? WHERE id = 1`, write.rev)
	return err
}
