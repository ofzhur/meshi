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
)

// postgresMigrations make the tables, as migrations do for SQLite. Their
// number is the version of the tables on PostgreSQL, which has nothing to do
// with that on SQLite. The version of the objects is the same on both.
var postgresMigrations = []postgresMigration{createPostgresTables}

type postgresMigration func(ctx context.Context, tx *postgresTx) error

// postgresTables are the tables of meshi, in the order in which transactions
// take their locks.
var postgresTables = []string{"meta", "objects", "owners", "tombstones", "compactions", "commits"}

// createPostgresTables makes the tables of version 1. createTables says what
// they are for. Only PostgreSQL has commits: a row for each write of the last
// time, by which the write finds out whether it is stored when nothing has
// answered its COMMIT (postgresEnd).
//
// Kinds, namespaces and names sort by their bytes, as in SQLite and in etcd,
// whatever the order of the database is. The other keys do too: another
// version of the server's C library then cannot damage an index.
func createPostgresTables(ctx context.Context, tx *postgresTx) error {
	_, err := tx.send(ctx, `
		CREATE TABLE meta (
			id INTEGER PRIMARY KEY, schema_version INTEGER NOT NULL, object_version INTEGER NOT NULL, rev BIGINT NOT NULL);
		INSERT INTO meta (id, schema_version, object_version, rev) VALUES (1, 0, 0, 1);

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
	_, err := d.currentVersions(ctx)
	return err
}

// currentVersions are the versions beside whatever else runs. An update by
// another process has the tables locked, and this waits for it, but not for
// ever: its COMMIT may wait for a standby that is not there.
func (d *postgresDialect) currentVersions(ctx context.Context) (versions, error) {
	ctx, cancel := context.WithTimeout(ctx, updateLimit)
	defer cancel()
	v, err := d.versions(ctx, postgresPool{d.readers})
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("its tables cannot be read, perhaps because another meshi is updating them: %w", err)
	}
	return v, err
}

// versions are those that the database has, zero for a schema without
// tables. It refuses other tables than meshi's.
func (d *postgresDialect) versions(ctx context.Context, db querier) (versions, error) {
	var schema, other string
	var tables, own int
	// What belongs to an extension is not another program's.
	if err := db.QueryRowContext(ctx, `
		SELECT coalesce(current_schema(), ''), count(*), count(CASE WHEN c.relname = 'meta' THEN 1 END),
			coalesce((SELECT min(n.nspname::text) FROM pg_namespace n WHERE n.nspname <> current_schema() AND
				(SELECT count(*) FROM pg_class o WHERE o.relnamespace = n.oid AND o.relkind = 'r' AND
					o.relname IN ('`+strings.Join(postgresTables, `', '`)+`')) = `+fmt.Sprint(len(postgresTables))+`), '')
		FROM pg_class c WHERE c.relkind IN ('r', 'p', 'f') AND c.relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema())
			AND NOT EXISTS (SELECT 1 FROM pg_depend e WHERE e.classid = 'pg_class'::regclass AND e.objid = c.oid AND e.deptype = 'e')`).
		Scan(&schema, &tables, &own, &other); err != nil {
		return versions{}, err
	}
	switch {
	case schema == "":
		return versions{}, errors.New("it has no schema that meshi may use; " + adviceSchema)
	case other != "":
		return versions{}, fmt.Errorf("%w: the schema %s has the tables of another meshi, and a database is for one", errForeignSchema, other)
	case tables == 0:
		return versions{}, nil
	case own == 0:
		return versions{}, fmt.Errorf("%w: the schema %s has the tables of another program", errForeignSchema, schema)
	}
	var v versions
	err := db.QueryRowContext(ctx, `SELECT schema_version, object_version FROM meta WHERE id = 1`).Scan(&v.tables, &v.objects)
	if code := sqlState(err); code == undefinedColumn || errors.Is(err, sql.ErrNoRows) || err == nil && v.tables < 1 {
		return versions{}, fmt.Errorf("%w: the table meta in the schema %s is another program's", errForeignSchema, schema)
	}
	return v, err
}

// firstStartLock is the lock that a first start takes, a number that all
// programs of the database share: there is no table yet that it could lock.
const firstStartLock = 0x6d65736869 // "meshi"

// catchUp brings the database to the tables that steps make and the format
// objects of the objects. Several processes may do that at once: one does it,
// and the others find it done. An update that fails leaves the database as it
// was.
func (d *postgresDialect) catchUp(ctx context.Context, steps []postgresMigration, objects int) error {
	want := versions{len(steps), objects}
	var last error
	for end := time.Now().Add(updateLimit); ; {
		have, err := d.currentVersions(ctx)
		if err != nil {
			return err
		}
		if have.tables > want.tables || have.objects > want.objects {
			return fmt.Errorf("a newer meshi wrote it (tables %d, objects %d; this meshi knows tables %d, objects %d). Start that version or a later one",
				have.tables, have.objects, want.tables, want.objects)
		}
		if have == want {
			return nil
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
			case <-time.After(time.Second):
			}
		}
		if last = d.migrate(ctx, have, steps, objects); last != nil && !passes(last) {
			return last
		}
	}
}

// errOvertaken says that another process has changed the tables meanwhile.
var errOvertaken = errors.New("another meshi changed the tables meanwhile")

// passes says whether an update that failed with err may succeed soon.
// After a COMMIT without an answer, the versions tell whether it was stored.
func passes(err error) bool {
	var unanswered *noAnswerError
	code := sqlState(err)
	return errors.Is(err, errOvertaken) || errors.As(err, &unanswered) || broke(err) || code == lockNotAvailable || code == deadlockDetected
}

// migrate runs the steps that a database with the versions have still
// lacks, in one transaction. Nobody else reads or writes meanwhile.
func (d *postgresDialect) migrate(ctx context.Context, have versions, steps []postgresMigration, objects int) error {
	// Not a lock on the row of meta: a write that waits for that has a lock on
	// the table already, for which the update would wait.
	lock := `LOCK TABLE ` + strings.Join(postgresTables, `, `) + ` IN ACCESS EXCLUSIVE MODE`
	if have.tables == 0 {
		lock = fmt.Sprintf(`SELECT pg_advisory_xact_lock(%d)`, firstStartLock)
	}
	tx, _, err := d.begin(ctx, d.writer, `BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE; `+abandonedSettings+
		`SET LOCAL statement_timeout = 0; SET LOCAL lock_timeout = `+milliseconds(updateLock)+`; `+lock)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now, err := d.versions(ctx, tx)
	if err != nil {
		return err
	}
	if now != have {
		return errOvertaken
	}
	for i, step := range steps[have.tables:] {
		if err := step(ctx, tx); err != nil {
			return fmt.Errorf("updating the tables to version %d: %w", have.tables+i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET schema_version = ?, object_version = ? WHERE id = 1`, len(steps), objects); err != nil {
		return err
	}
	tx.over = true
	return tx.finish(ctx, `COMMIT`)
}
