// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
)

// Report is what Check found in a database. It names no value of a Secret,
// and keys by their ids.
type Report struct {
	// File is the file, or the name of the database on a server.
	File string
	// Size is the size of the file, and LogSize that of its write-ahead
	// log.
	Size, LogSize int64
	// Tables and Objects are the versions of the database, and KnownTables
	// and KnownObjects the newest that this meshi knows.
	Tables, Objects, KnownTables, KnownObjects int
	// Kinds is how many objects there are of each kind.
	Kinds map[string]int
	// KeyFile is the file with the keys, and Keys are those in it and those
	// that the Secrets are sealed with.
	KeyFile string
	Keys    []KeyUse
	// Problems are what a person has to do something about, one sentence
	// each. Without any, the database opens, and every Secret with it.
	Problems []string
	// Server is there for a database on a server only.
	Server *ServerReport
}

// KeyUse is one key.
type KeyUse struct {
	ID string
	// InFile says whether the key file has the key, and Secrets how many
	// are sealed with it.
	InFile  bool
	Secrets int
}

// Err is an error with the problems of r, nil when there are none.
func (r *Report) Err() error {
	if len(r.Problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(r.Problems, "; "))
}

// maxProblems is how many findings of one sort a Report lists.
const maxProblems = 5

// Check looks at the whole database: its versions, SQLite's own check of
// the file, and whether the keys in keyFile open every Secret. It changes
// nothing, and can run beside a meshi that has the database open.
//
// Its error is for a database that it cannot read at all. What it finds in
// one that it can is in the Report.
func (f *File) Check(ctx context.Context, keyFile string) (_ *Report, err error) {
	db, err := f.reader(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	ring := readKeyRing(keyFile)
	// One transaction, for the state of one moment.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	v, err := readVersions(ctx, tx)
	if err != nil {
		return nil, advise(err)
	}
	// The moment is fixed with the first read. A RotateKey may be under way:
	// what the old key has sealed is for the file as it was before, and
	// what the new key has sealed for the file as it is now.
	ring = readKeyRing(keyFile).with(ring)
	r := &Report{File: f.name, KeyFile: keyFile, Tables: v.tables, Objects: v.objects, KnownTables: len(migrations), KnownObjects: objectVersion}
	r.Size, r.LogSize = sizeOf(f.name), sizeOf(f.name+"-wal")
	if err := tooNew(v, len(migrations), objectVersion); err != nil {
		// Whatever else there is to read, this meshi would read it wrong.
		r.Problems = append(r.Problems, err.Error())
		return r, nil
	}
	if err := r.integrity(ctx, tx); err != nil {
		return nil, fmt.Errorf("checking the database %s: %w", f.name, advise(endedBy(ctx, err)))
	}
	if len(r.Problems) > 0 {
		return r, nil // SQLite may fail to read the rest, or read nonsense
	}
	if err := r.count(ctx, tx); err != nil {
		return nil, fmt.Errorf("checking the database %s: %w", f.name, advise(endedBy(ctx, err)))
	}
	if err := r.secrets(ctx, tx, ring); err != nil {
		return nil, fmt.Errorf("checking the database %s: %w", f.name, advise(endedBy(ctx, err)))
	}
	return r, nil
}

func sizeOf(file string) int64 {
	if st, err := os.Stat(file); err == nil {
		return st.Size()
	}
	return 0
}

// integrity is SQLite's own check of the file.
func (r *Report) integrity(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`PRAGMA integrity_check(%d)`, maxProblems))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var found []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		if line != "ok" {
			found = append(found, strings.ReplaceAll(line, "\n", ", "))
		}
	}
	if len(found) > 0 {
		r.Problems = append(r.Problems, "the file is damaged ("+strings.Join(found, "; ")+"): restore a backup")
	}
	return rows.Err()
}

// count counts the objects.
func (r *Report) count(ctx context.Context, tx querier) error {
	rows, err := tx.QueryContext(ctx, `SELECT kind, COUNT(*) FROM objects GROUP BY kind`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	r.Kinds = map[string]int{}
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return err
		}
		r.Kinds[kind] = n
	}
	return rows.Err()
}

// keyRing is what a key file held when it was read, or why that failed.
type keyRing struct {
	keys Keys
	// now is how many of them the file had when it was read last. The ones
	// after those it had before (with).
	now int
	err error
	// lines are those of a file that has been read, also when it is no key file
	// as it is (err).
	lines keyLines
}

func readKeyRing(file string) keyRing {
	lines, err := readKeyLines(file)
	if err != nil {
		return keyRing{err: err, lines: lines}
	}
	keys := lines.keys()
	return keyRing{keys: keys, now: len(keys), lines: lines}
}

// with is r with the keys that only before has, behind its own. A file that
// cannot be read any more has none.
func (r keyRing) with(before keyRing) keyRing {
	if r.err != nil {
		return r
	}
	for _, k := range before.keys {
		if !r.keys.has(k.id) {
			r.keys = append(r.keys, k)
		}
	}
	return r
}

// openSecrets opens every Secret with the keys in ring, which are those of the
// Report's KeyFile, and fills in Keys. used is how many there are of each key,
// and lost are those keys that ring lacks. unreadable are the Secrets that do
// not open with their key.
func (r *Report) openSecrets(ctx context.Context, tx querier, ring keyRing) (used map[string]int, lost, unreadable []string, err error) {
	keys := ring.keys
	used = map[string]int{}
	rows, err := tx.QueryContext(ctx, `SELECT kind, namespace, name, uid, sealed FROM objects WHERE sealed IS NOT NULL ORDER BY namespace, name`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var kind, namespace, name, uid string
		var sealed sql.RawBytes
		if err := rows.Scan(&kind, &namespace, &name, &uid, &sealed); err != nil {
			return nil, nil, nil, err
		}
		id := sealedWith(sealed)
		used[id]++
		if !keys.has(id) {
			continue // said once, for the key
		}
		if _, err := keys.open(sealed, bound(kind, namespace, name, uid)); err != nil {
			unreadable = append(unreadable, namespace+"/"+name)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	for i, k := range keys {
		if i < ring.now || used[k.id] > 0 {
			r.Keys = append(r.Keys, KeyUse{ID: k.id, InFile: true, Secrets: used[k.id]})
		}
	}
	lost = slices.DeleteFunc(slices.Sorted(maps.Keys(used)), keys.has)
	for _, id := range lost {
		r.Keys = append(r.Keys, KeyUse{ID: id, Secrets: used[id]})
	}
	return used, lost, unreadable, nil
}

// secrets is openSecrets for a file, with what is wrong.
func (r *Report) secrets(ctx context.Context, tx querier, ring keyRing) error {
	used, lost, unreadable, err := r.openSecrets(ctx, tx, ring)
	if err != nil {
		return err
	}
	keyErr := ring.err
	switch {
	case errors.Is(keyErr, fs.ErrNotExist) && len(used) == 0: // the next start makes one
	case errors.Is(keyErr, fs.ErrNotExist):
		r.Problems = append(r.Problems, fmt.Sprintf("the key file %s is missing, and the secrets are sealed with the key %s: "+
			"put the key file that belongs to this database there, or name it with --database-key-file%s", r.KeyFile, strings.Join(lost, " and the key "), lostKeyAdvice))
	case keyErr != nil:
		r.Problems = append(r.Problems, fmt.Sprintf("the database's key file: %v", keyErr))
	case len(lost) > 0:
		r.Problems = append(r.Problems, fmt.Sprintf("%d secrets are sealed with the key %s, which is not in the key file %s: "+
			"add the key from the key file that belongs to this database%s", r.sealedWithout(), strings.Join(lost, " and the key "), r.KeyFile, lostKeyAdvice))
	}
	r.unreadable(unreadable, "the file")
	return nil
}

// unreadable adds the problem with the Secrets names, which somebody has changed
// in where.
func (r *Report) unreadable(names []string, where string) {
	n := len(names)
	if n == 0 {
		return
	}
	more := ""
	if n > maxProblems {
		more = fmt.Sprintf(" and %d more", n-maxProblems)
	}
	r.Problems = append(r.Problems, fmt.Sprintf("%d secrets do not open with their key, as somebody has changed them in %s: %s%s. "+
		"Restore a backup, or write them anew", n, where, strings.Join(names[:min(n, maxProblems)], ", "), more))
}

// sealedWithout is how many Secrets have a key that is not in the file.
func (r *Report) sealedWithout() int {
	n := 0
	for _, k := range r.Keys {
		if !k.InFile {
			n += k.Secrets
		}
	}
	return n
}
