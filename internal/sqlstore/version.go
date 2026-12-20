// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// objectVersion is the version of the objects' format. A meshi that knows
// less than a database says does not open it: it would drop the fields it
// does not know with its first write. The package's comment says when to
// raise it. crdHash is of the CRDs the number was last decided for;
// TestObjectVersion fails when they change, and says what to do.
const (
	objectVersion = 1
	crdHash       = "b8e4b6169dba2c37f8373593d79b89ccbdbdedaeb012a72de8a008624eaf5ae5"
)

// migration changes the tables from one version to the next.
type migration func(ctx context.Context, tx *sql.Tx) error

// migrations make the tables. The version of the tables is how many of
// them have run, so a new version is a new function at the end; those that
// a release of meshi has run never change. Each of them must leave the
// objects readable, and a database of version 0 has no tables yet.
var migrations = []migration{createTables}

// createTables makes the tables of version 1.
//
//   - meta is one row: the versions, and the newest revision. Its columns
//     schema_version and object_version stay as they are in every later
//     version, so that each meshi can tell that a database is too new.
//   - objects has the current state of each object. data is its JSON
//     without resourceVersion, which is rev; created is the revision it
//     began with, and written the time of the last write (Unix seconds).
//     sealed is a Secret's data, encrypted, which data then lacks.
//   - owners has the owner references, by the owner's uid.
//   - tombstones are the deletions the watches may not have seen yet,
//     with the object's last state.
//   - compactions says up to which revision the deletions of a kind have
//     been forgotten. It is per kind, so that a kind that rarely changes
//     does not lose its watches to one that changes all the time.
func createTables(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`CREATE TABLE meta (
			id INTEGER PRIMARY KEY, schema_version INTEGER NOT NULL, object_version INTEGER NOT NULL, rev BIGINT NOT NULL)`,
		`INSERT INTO meta (id, schema_version, object_version, rev) VALUES (1, 0, 0, 1)`,

		`CREATE TABLE objects (
			kind TEXT NOT NULL, namespace TEXT NOT NULL, name TEXT NOT NULL, uid TEXT NOT NULL UNIQUE,
			created BIGINT NOT NULL, rev BIGINT NOT NULL, written BIGINT NOT NULL,
			data TEXT NOT NULL, sealed BLOB,
			PRIMARY KEY (kind, namespace, name))`,
		`CREATE INDEX objects_by_revision ON objects (kind, rev)`,

		`CREATE TABLE owners (
			owner_uid TEXT NOT NULL, kind TEXT NOT NULL, namespace TEXT NOT NULL, name TEXT NOT NULL,
			PRIMARY KEY (owner_uid, kind, namespace, name))`,
		`CREATE INDEX owners_by_dependent ON owners (kind, namespace, name)`,

		`CREATE TABLE tombstones (
			rev BIGINT PRIMARY KEY, kind TEXT NOT NULL, namespace TEXT NOT NULL, name TEXT NOT NULL,
			created BIGINT NOT NULL, deleted BIGINT NOT NULL, data TEXT NOT NULL)`,
		`CREATE INDEX tombstones_by_kind ON tombstones (kind, rev)`,

		`CREATE TABLE compactions (kind TEXT PRIMARY KEY, rev BIGINT NOT NULL)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// errForeign says that the database is another program's.
var errForeign = errors.New("it is an SQLite database, but not one of meshi's")

// versions are what a database says about itself.
type versions struct{ tables, objects int }

// migrate brings the database to the tables that steps make and the
// object format objects, in one transaction: an update that fails leaves
// the database as it was. It refuses a database that is ahead of them.
func migrate(ctx context.Context, db *sql.DB, steps []migration, objects int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	have, err := readVersions(ctx, tx)
	if err != nil {
		return err
	}
	if err := tooNew(have, len(steps), objects); err != nil {
		return err
	}
	if have.tables == len(steps) && have.objects == objects {
		return nil
	}
	for i, step := range steps[have.tables:] {
		if err := step(ctx, tx); err != nil {
			return fmt.Errorf("updating the tables to version %d: %w", have.tables+i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET schema_version = ?, object_version = ? WHERE id = 1`, len(steps), objects); err != nil {
		return err
	}
	return tx.Commit()
}

// tooNew is the error for a database that is ahead of what this meshi
// knows.
func tooNew(have versions, tables, objects int) error {
	if have.tables <= tables && have.objects <= objects {
		return nil
	}
	return fmt.Errorf("a newer meshi wrote it (tables %d, objects %d; this meshi knows tables %d, objects %d). "+
		"Start that version or a later one, or put a copy of the database and its key file from before the update back",
		have.tables, have.objects, tables, objects)
}

// readVersions are the versions of the database, zero for a new one.
func readVersions(ctx context.Context, tx *sql.Tx) (versions, error) {
	var tables, meta int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(CASE WHEN name = 'meta' THEN 1 END) FROM sqlite_master WHERE type = 'table'`).Scan(&tables, &meta)
	if err != nil || tables == 0 {
		return versions{}, err
	}
	var v versions
	if meta > 0 {
		err = tx.QueryRowContext(ctx, `SELECT schema_version, object_version FROM meta WHERE id = 1`).Scan(&v.tables, &v.objects)
	}
	// SQLITE_ERROR says that the statement does not fit the table. Every other
	// code is about the file or the disk, and the database may well be meshi's.
	var e *sqlite.Error
	if err != nil && (ctx.Err() != nil || errors.As(err, &e) && e.Code()&0xff != sqlite3.SQLITE_ERROR) {
		return versions{}, err
	}
	if meta == 0 || err != nil || v.tables < 1 {
		return versions{}, errors.Join(errForeign, err)
	}
	return v, nil
}
