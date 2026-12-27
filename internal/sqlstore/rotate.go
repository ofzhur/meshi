// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Rotation is what RotateKey did, or AddKey, or SwitchKey. It names keys by
// their ids, which say nothing about the keys.
type Rotation struct {
	// KeyFile is the file with the keys.
	KeyFile string
	// New is the key that seals now, or after AddKey the one that will.
	// Removed are those that are no longer in the file, and Unneeded are those
	// that SwitchKey leaves there and that nothing needs any more.
	New               string
	Removed, Unneeded []string
	// Resealed is how many Secrets were sealed again.
	Resealed int
}

// RotateKey seals every Secret with a new key, and takes the keys that
// nothing needs any more out of the key file.
//
// The database opens with its key file at every moment in between, also
// when the process is killed there: the new key is in the file before
// anything is sealed with it, and an old one leaves it when nothing is
// sealed with it any more. After a failure, the next RotateKey takes a new
// key of its own and clears up the others. Once it has begun it does not
// end with ctx.
//
// It is for a database that one process has for itself. On a server, AddKey and
// SwitchKey do the same in two steps.
func (s *Store) RotateKey(ctx context.Context) (*Rotation, error) {
	if s.keys.shared {
		return nil, errors.New("the key of a database that several meshis may use changes in two steps, as each of them needs a copy of the new key first")
	}
	s.rotating.Lock()
	defer s.rotating.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	id, err := s.addKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("adding a new key to the key file %s: %w", s.keys.file, err)
	}
	const kept = "the old keys stay in the key file too, and the database works with both. Try again once the cause is gone"
	n, err := s.Reseal(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w; the new key %s is in the key file %s already, %s", err, id, s.keys.file, kept)
	}
	removed, err := s.dropKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("the secrets are sealed with the new key %s, but taking the old keys out of the key file %s failed: %w; %s", id, s.keys.file, err, kept)
	}
	return &Rotation{KeyFile: s.keys.file, New: id, Removed: removed, Resealed: n}, nil
}

// usedKeys is usedKeys after all writes that have begun, so that none of them
// seals with a key that is not among them.
func (s *Store) usedKeys(ctx context.Context) (used []string, err error) {
	err = s.write(ctx, true, func(tx *writeTx) (err error) {
		used, err = usedKeys(ctx, tx, s.db.keyID())
		return err
	})
	return used, err
}

// addKey puts a new key in front of the others in the key file, and seals
// with it from now on. It refuses a file that has lost a key since the
// store read it, as it would otherwise write that loss down.
func (s *Store) addKey(ctx context.Context) (id string, err error) {
	used, err := s.usedKeys(ctx)
	if err != nil {
		return "", err
	}
	lines, err := readKeyLines(s.keys.file)
	if err != nil {
		return "", err
	}
	if err := lacksKey(s.keys.file, lines.keys(), used); err != nil {
		return "", err
	}
	line, err := newKeyLine()
	if err != nil {
		return "", err
	}
	first := slices.IndexFunc(lines, func(l keyLine) bool { return l.key != nil })
	lines = slices.Insert(lines, first, line)
	if err := replaceKeyFile(s.keys.file, lines); err != nil {
		return "", err
	}
	// The old ones stay for reading as long as the process runs: a read
	// may have begun before the Secrets are sealed again.
	keys := append(Keys{*line.key}, *s.keys.Load()...)
	s.keys.Store(&keys)
	return line.key.id, nil
}

// dropKeys takes the keys out of the key file that no Secret is sealed
// with, except the first one, and returns their ids.
func (s *Store) dropKeys(ctx context.Context) (removed []string, err error) {
	used, err := s.usedKeys(ctx)
	if err != nil {
		return nil, err
	}
	lines, err := readKeyLines(s.keys.file)
	if err != nil {
		return nil, err
	}
	first := lines.keys()[0].id
	lines = slices.DeleteFunc(lines, func(l keyLine) bool {
		if l.key == nil || l.key.id == first || slices.Contains(used, l.key.id) {
			return false
		}
		removed = append(removed, l.key.id)
		return true
	})
	if len(removed) == 0 {
		return nil, nil
	}
	return removed, replaceKeyFile(s.keys.file, lines)
}

// replaceKeyFile writes the key file anew. It is the old one or the new
// one at every moment, and on the disk when this returns. A symbolic link
// stays one.
func replaceKeyFile(file string, lines keyLines) error {
	return replaceKeyFileWith(file, lines, func(*os.File) error { return nil })
}

// replaceKeyFileWith is replaceKeyFile, which has prepare see to the new file
// before anything is in it. It belongs to this user, and to nobody else.
func replaceKeyFileWith(file string, lines keyLines, prepare func(f *os.File) error) error {
	file, err := filepath.EvalSymlinks(file)
	if err != nil {
		return err
	}
	// The lock of the database keeps the name to one process. What a killed
	// one has left there holds keys that should go.
	tmp := file + ".rotating"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := prepare(f); err != nil {
		return errors.Join(err, f.Close(), os.Remove(tmp))
	}
	if err := fillNew(f, lines.String()); err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }() // it is gone when all went well
	if err := os.Rename(tmp, file); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(file))
}

// Reseal seals the data of every Secret again that is not sealed with the
// first key, and returns how many there were.
func (s *Store) Reseal(ctx context.Context) (n int, err error) {
	if err := s.writeWhole(ctx, false, func(tx *writeTx) (err error) {
		n, err = tx.resealSome(ctx, 0)
		return err
	}); err != nil {
		return 0, fmt.Errorf("sealing the secrets again: %w", err)
	}
	return n, nil
}

// resealSome is Reseal for as many Secrets as most says, or for all of them when
// that is 0. The key is the one that seals now (sealKey).
func (tx *writeTx) resealSome(ctx context.Context, most int) (n int, err error) {
	var waiting portion
	for _, k := range tx.store.kinds.sorted() {
		if !k.sealed || most > 0 && n == most {
			continue
		}
		records, err := tx.sealedWithOtherKeys(ctx, k, most-n)
		if err != nil {
			return 0, err
		}
		for _, r := range records {
			if err := tx.reseal(ctx, r, &waiting); err != nil {
				return 0, err
			}
		}
		n += len(records)
	}
	return n, waiting.flush(ctx, tx)
}

// sealedWithOtherKeys are the objects of k that another key has sealed than the
// one that seals now, as many as most says, or all of them when that is 0.
func (tx *writeTx) sealedWithOtherKeys(ctx context.Context, k *kind, most int) ([]*record, error) {
	key, err := tx.sealKey()
	if err != nil {
		return nil, err
	}
	where, args := `sealed IS NOT NULL AND `+tx.store.db.keyID()+` <> ?`, []any{key.id}
	if most > 0 {
		where, args = where+` ORDER BY namespace, name LIMIT ?`, append(args, most)
	}
	return tx.store.query(ctx, tx, k, where, args...)
}

// reseal writes the sealed data of r again, together with what waits. The
// object stays as it was, its revision too.
func (tx *writeTx) reseal(ctx context.Context, r *record, waiting *portion) error {
	_, sealed, err := tx.encode(r)
	if err != nil {
		return err
	}
	tx.secretsFreed = true
	return waiting.add(ctx, tx, statement{query: `UPDATE objects SET sealed = ? WHERE kind = ? AND namespace = ? AND name = ?`,
		args: []any{sealed, r.kind.id(), r.namespace, r.name}})
}
