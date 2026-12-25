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

// Rotation is what RotateKey did. It names keys by their ids, which say
// nothing about the keys.
type Rotation struct {
	// KeyFile is the file with the keys.
	KeyFile string
	// New is the key that seals now, and Removed are the ones that are no
	// longer in the file.
	New     string
	Removed []string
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
func (s *Store) RotateKey(ctx context.Context) (*Rotation, error) {
	s.rotating.Lock()
	defer s.rotating.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	id, err := s.addKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("adding a new key to the key file %s: %w", s.keyFile, err)
	}
	const kept = "the old keys stay in the key file too, and the database works with both. Try again once the cause is gone"
	n, err := s.Reseal(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w; the new key %s is in the key file %s already, %s", err, id, s.keyFile, kept)
	}
	removed, err := s.dropKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("the secrets are sealed with the new key %s, but taking the old keys out of the key file %s failed: %w; %s", id, s.keyFile, err, kept)
	}
	return &Rotation{KeyFile: s.keyFile, New: id, Removed: removed, Resealed: n}, nil
}

// addKey puts a new key in front of the others in the key file, and seals
// with it from now on. It refuses a file that has lost a key since the
// store read it, as it would otherwise write that loss down.
func (s *Store) addKey(ctx context.Context) (id string, err error) {
	used, err := usedKeys(ctx, s.writer, s.db.keyID())
	if err != nil {
		return "", err
	}
	lines, err := readKeyLines(s.keyFile)
	if err != nil {
		return "", err
	}
	if err := lacksKey(s.keyFile, lines.keys(), used); err != nil {
		return "", err
	}
	line, err := newKeyLine()
	if err != nil {
		return "", err
	}
	first := slices.IndexFunc(lines, func(l keyLine) bool { return l.key != nil })
	lines = slices.Insert(lines, first, line)
	if err := replaceKeyFile(s.keyFile, lines); err != nil {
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
	used, err := usedKeys(ctx, s.writer, s.db.keyID())
	if err != nil {
		return nil, err
	}
	lines, err := readKeyLines(s.keyFile)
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
	return removed, replaceKeyFile(s.keyFile, lines)
}

// replaceKeyFile writes the key file anew. It is the old one or the new
// one at every moment, and on the disk when this returns. A symbolic link
// stays one.
func replaceKeyFile(file string, lines keyLines) error {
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
func (s *Store) Reseal(ctx context.Context) (int, error) {
	n := 0
	err := s.writeWhole(ctx, false, func(tx *writeTx) error {
		n = 0 // also when it begins again
		for _, k := range s.kinds.sorted() {
			if !k.sealed {
				continue
			}
			records, err := tx.sealedWithOtherKeys(ctx, k)
			if err != nil {
				return err
			}
			for _, r := range records {
				if err := tx.reseal(ctx, r); err != nil {
					return err
				}
			}
			n += len(records)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("sealing the secrets again: %w", err)
	}
	return n, nil
}

// sealedWithOtherKeys are the objects of k that the first key did not
// seal.
func (tx *writeTx) sealedWithOtherKeys(ctx context.Context, k *kind) ([]*record, error) {
	return tx.store.query(ctx, tx, k, `sealed IS NOT NULL AND `+tx.store.db.keyID()+` <> ?`, tx.sealKey().id)
}

// reseal writes the sealed data of r again. The object stays as it was,
// its revision too.
func (tx *writeTx) reseal(ctx context.Context, r *record) error {
	_, sealed, err := tx.encode(r)
	if err != nil {
		return err
	}
	tx.secretsFreed = true
	_, err = tx.exec(ctx, `UPDATE objects SET sealed = ? WHERE kind = ? AND namespace = ? AND name = ?`, sealed, r.kind.id(), r.namespace, r.name)
	return err
}
