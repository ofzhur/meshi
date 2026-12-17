// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-logr/logr"
)

// Keys are the keys of the Secrets in the database, as in the key file.
// The first one seals; all of them open. So a key is replaced by putting a
// new one in front, sealing everything again (Store.Reseal), and then
// taking the old one out.
type Keys []Key

// Key is one AES-256 key.
type Key struct {
	// id names the key in what it sealed: the first 8 hex digits of its
	// SHA-256. It says nothing about the key itself.
	id   string
	aead cipher.AEAD
}

const (
	keySize   = 32 // AES-256
	keyIDSize = 8
)

// newKey makes a key of keySize bytes.
func newKey(raw []byte) (Key, error) {
	if len(raw) != keySize {
		return Key{}, fmt.Errorf("a key has %d bytes, not %d", keySize, len(raw))
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return Key{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return Key{}, err
	}
	sum := sha256.Sum256(raw)
	return Key{id: hex.EncodeToString(sum[:])[:keyIDSize], aead: aead}, nil
}

// seal encrypts plain with the first key. The result is the key's id, the
// nonce and the ciphertext. bound is checked when it is opened: it names
// the object, so a sealed value that is copied to another row does not
// open there.
func (ks Keys) seal(plain, bound []byte) ([]byte, error) {
	k := ks[0]
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.aead.Seal(slices.Concat([]byte(k.id), nonce), nonce, plain, bound), nil
}

// open decrypts what seal made of the same bound.
func (ks Keys) open(sealed, bound []byte) ([]byte, error) {
	if len(sealed) < keyIDSize {
		return nil, errors.New("the sealed data is too short")
	}
	id, rest := string(sealed[:keyIDSize]), sealed[keyIDSize:]
	i := slices.IndexFunc(ks, func(k Key) bool { return k.id == id })
	if i < 0 {
		return nil, fmt.Errorf("it is sealed with the key %q, which is not in the key file", id)
	}
	n := ks[i].aead.NonceSize()
	if len(rest) < n {
		return nil, errors.New("the sealed data is too short")
	}
	return ks[i].aead.Open(nil, rest[:n], rest[n:], bound)
}

// usedKeys are the ids of the keys that the database's Secrets are sealed
// with.
func usedKeys(ctx context.Context, db querier) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT CAST(substr(sealed, 1, ?) AS TEXT) FROM objects WHERE sealed IS NOT NULL`, keyIDSize)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// openKeys reads the key file and refuses one that lacks a key of used. A
// missing file is made, unless used names keys: a new key would not open
// what they sealed.
func openKeys(file string, used []string, log logr.Logger) (Keys, error) {
	if file == "" {
		return nil, errors.New("the database needs a key file for its secrets")
	}
	if err := checkDirectory(file, "the database's key file"); err != nil {
		return nil, err
	}
	keys, err := readKeys(file, log)
	if errors.Is(err, fs.ErrNotExist) {
		if len(used) > 0 {
			return nil, fmt.Errorf("the key file %s is missing, and the database holds secrets sealed with the key %s: "+
				"put the key file back from its backup", file, strings.Join(used, " and the key "))
		}
		made, err := makeKeyFile(file)
		if err != nil {
			return nil, fmt.Errorf("making the database's key file: %w", err)
		}
		if made {
			log.Info("made a new key for the secrets in the database. Back this file up, and apart from the database: "+
				"without it the credentials of the ISP accounts, the SSH keys and the secrets of the sign-in are lost, "+
				"and whoever has both files can read them", "file", file)
		}
		// What counts is what the file has now, whoever made it.
		if keys, err = readKeys(file, log); err != nil {
			return nil, fmt.Errorf("the database's key file: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("the database's key file: %w", err)
	}
	for _, id := range used {
		if !slices.ContainsFunc(keys, func(k Key) bool { return k.id == id }) {
			return nil, fmt.Errorf("the database holds secrets sealed with the key %s, which is not in the key file %s: "+
				"add the key from a backup of the file", id, file)
		}
	}
	return keys, nil
}

// rightKeyFile is what to do about a file that is no key file.
const rightKeyFile = "name the key file of this database, or put it back from its backup"

// readKeys reads a key file: one key a line, in base64, the one that
// seals first. Empty lines and lines that begin with # do not count. No
// error quotes the file. A file that holds keys is made private; another
// one, which a wrong name led to, stays as it is.
func readKeys(file string, log logr.Logger) (Keys, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out Keys
	for i, line := range bytes.Split(b, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(string(line))
		if err != nil {
			return nil, fmt.Errorf("%s, line %d: not a key in base64: %s", file, i+1, rightKeyFile)
		}
		k, err := newKey(raw)
		if err != nil {
			return nil, fmt.Errorf("%s, line %d: %w: %s", file, i+1, err, rightKeyFile)
		}
		out = append(out, k)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no key: %s", file, rightKeyFile)
	}
	return out, tighten(file, log)
}

// makeKeyFile writes a key file with one new key, and says whether it did:
// a file that somebody else has made meanwhile stays, such as another
// meshi that starts with the same key file for a database of its own. The
// file appears whole or not at all, and is on the disk when this returns:
// a Secret sealed with a key that a power failure then takes away would be
// lost.
func makeKeyFile(file string) (made bool, err error) {
	raw := make([]byte, keySize)
	if _, err := rand.Read(raw); err != nil {
		return false, err
	}
	dir := filepath.Dir(file)
	tmp, err := os.CreateTemp(dir, filepath.Base(file)+".*") // with mode 0600
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.WriteString("# The key of the secrets in meshi's database. Keep a copy apart from the database.\n" +
		base64.StdEncoding.EncodeToString(raw) + "\n")
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return false, err
	}
	// A link fails when the name is taken, where a rename would replace
	// the file: the key of who made it, and has used it, would be gone.
	switch err := os.Link(tmp.Name(), file); {
	case err == nil:
		made = true
	case errors.Is(err, fs.ErrExist):
	default:
		if made, err = renameLocked(tmp.Name(), file); err != nil {
			return false, err
		}
	}
	return made, syncDirectory(dir)
}

// renameLocked gives tmp the name file, unless there is such a file, and
// says whether it did. It is for file systems without hard links, where
// only a lock beside the file keeps others from making it meanwhile.
func renameLocked(tmp, file string) (renamed bool, err error) {
	lock, err := os.OpenFile(file+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Close() }()
	if err := lockFile(lock); err != nil {
		if errors.Is(err, errLockHeld) {
			return false, fmt.Errorf("another meshi is making %s at this moment: start again", file)
		}
		return false, fmt.Errorf("locking %s: %w", lock.Name(), err)
	}
	if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
		return false, err // nil: there is one
	}
	return true, os.Rename(tmp, file)
}

// syncDirectory puts the names in dir on the disk. Not every system can
// do that to a directory, so it is no error when it fails.
func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	_ = d.Sync()
	return d.Close()
}

// Reseal seals the data of every Secret again that is not sealed with the
// first key, and returns how many there were. After it, the other keys can
// be taken out of the key file.
func (s *Store) Reseal(ctx context.Context) (int, error) {
	n := 0
	err := s.write(ctx, false, func(tx *writeTx) error {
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
	return tx.store.query(ctx, tx, k, `sealed IS NOT NULL AND CAST(substr(sealed, 1, ?) AS TEXT) <> ?`, keyIDSize, tx.store.keys[0].id)
}

// reseal writes the sealed data of r again. The object stays as it was,
// its revision too.
func (tx *writeTx) reseal(ctx context.Context, r *record) error {
	_, sealed, err := tx.store.encode(r)
	if err != nil {
		return err
	}
	tx.secretsFreed = true
	_, err = tx.exec(ctx, `UPDATE objects SET sealed = ? WHERE kind = ? AND namespace = ? AND name = ?`, sealed, r.kind.id(), r.namespace, r.name)
	return err
}
