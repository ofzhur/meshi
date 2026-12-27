// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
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
// new one in front, sealing everything again, and then taking the old one
// out (Store.RotateKey). On PostgreSQL the database names the key that seals
// (transaction.sealsWith), as each process has a copy of the file.
type Keys []Key

// has says whether the key with that id is among ks.
func (ks Keys) has(id string) bool {
	_, ok := ks.find(id)
	return ok
}

// find is the key with that id.
func (ks Keys) find(id string) (Key, bool) {
	i := slices.IndexFunc(ks, func(k Key) bool { return k.id == id })
	if i < 0 {
		return Key{}, false
	}
	return ks[i], true
}

// ids are the ids of ks.
func (ks Keys) ids() []string {
	out := make([]string, 0, len(ks))
	for _, k := range ks {
		out = append(out, k.id)
	}
	return out
}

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

// seal encrypts plain with k. The result is the key's id, the nonce and the
// ciphertext. bound is checked when it is opened: it names the object, so a
// sealed value that is copied to another row does not open there.
func (k Key) seal(plain, bound []byte) ([]byte, error) {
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
	k, ok := ks.find(id)
	if !ok {
		return nil, fmt.Errorf("it is sealed with the key %q, which is not in the key file", id)
	}
	n := k.aead.NonceSize()
	if len(rest) < n {
		return nil, errors.New("the sealed data is too short")
	}
	return k.aead.Open(nil, rest[:n], rest[n:], bound)
}

// sealedWith is the id of the key that sealed has been made with.
func sealedWith(sealed []byte) string { return string(sealed[:min(keyIDSize, len(sealed))]) }

// usedKeys are the ids of the keys that the database's Secrets are sealed
// with. keyID is the dialect's.
func usedKeys(ctx context.Context, db querier, keyID string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT `+keyID+` FROM objects WHERE sealed IS NOT NULL`)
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
				"put the key file back from its backup%s", file, strings.Join(used, " and the key "), lostKeyAdvice)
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
		advice := ""
		if unread := (*fs.PathError)(nil); len(used) > 0 && !errors.As(err, &unread) { // it is there, and no key file any more
			advice = lostKeyAdvice
		}
		return nil, fmt.Errorf("the database's key file: %w%s", err, advice)
	}
	if err := lacksKey(file, keys, used); err != nil {
		return nil, fmt.Errorf("%w%s", err, lostKeyAdvice)
	}
	return keys, nil
}

// lacksKey is the error for a key file that has keys and not all of used.
func lacksKey(file string, keys Keys, used []string) error {
	for _, id := range used {
		if !keys.has(id) {
			return fmt.Errorf("the database holds secrets sealed with the key %s, which is not in the key file %s: "+
				"add the key from a backup of the file", id, file)
		}
	}
	return nil
}

// rightKeyFile is what to do about a file that is no key file.
const rightKeyFile = "name the key file of this database, or put it back from its backup"

// readKeys reads a key file. A file that holds keys is made private;
// another one, which a wrong name led to, stays as it is.
func readKeys(file string, log logr.Logger) (Keys, error) {
	lines, err := readKeyLines(file)
	if err != nil {
		return nil, err
	}
	return lines.keys(), tighten(file, log)
}

// keyLines are the lines of a key file: one key a line, in base64, the one
// that seals first. Empty lines and lines that begin with # do not count.
type keyLines []keyLine

// keyLine is one line, with the key it holds, if it holds one. bad says why
// a line that should hold one does not.
type keyLine struct {
	text string
	key  *Key
	bad  error
}

// readKeyLines reads a key file, and changes nothing on it. No error
// quotes it. The lines are there beside an error about one of them: the
// others may still be keys.
func readKeyLines(file string) (keyLines, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out keyLines
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		text := strings.TrimSpace(line)
		if text == "" || text[0] == '#' {
			out = append(out, keyLine{text: line})
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			out = append(out, keyLine{text: text, bad: errors.New("not a key in base64")})
			continue
		}
		k, err := newKey(raw)
		if err != nil {
			out = append(out, keyLine{text: text, bad: err})
			continue
		}
		out = append(out, keyLine{text: text, key: &k})
	}
	for i, l := range out {
		if l.bad != nil {
			return out, fmt.Errorf("%s, line %d: %w: %s", file, i+1, l.bad, rightKeyFile)
		}
	}
	if len(out.keys()) == 0 {
		return out, fmt.Errorf("%s holds no key: %s", file, rightKeyFile)
	}
	return out, nil
}

// keys are the keys of the lines, in their order.
func (ls keyLines) keys() Keys {
	var out Keys
	for _, l := range ls {
		if l.key != nil {
			out = append(out, *l.key)
		}
	}
	return out
}

// String is the file. It holds the keys.
func (ls keyLines) String() string {
	var b strings.Builder
	for _, l := range ls {
		b.WriteString(l.text + "\n")
	}
	return b.String()
}

// newKeyLine makes a line with a new random key.
func newKeyLine() (keyLine, error) {
	raw := make([]byte, keySize)
	if _, err := rand.Read(raw); err != nil {
		return keyLine{}, err
	}
	k, err := newKey(raw)
	if err != nil {
		return keyLine{}, err
	}
	return keyLine{text: base64.StdEncoding.EncodeToString(raw), key: &k}, nil
}

// makeKeyFile writes a key file with one new key, and says whether it did:
// a file that somebody else has made meanwhile stays, such as another
// meshi that starts with the same key file for a database of its own. The
// file appears whole or not at all, and is on the disk when this returns:
// a Secret sealed with a key that a power failure then takes away would be
// lost.
func makeKeyFile(file string) (made bool, err error) {
	line, err := newKeyLine()
	if err != nil {
		return false, err
	}
	return makeKeyFileOf(file, line)
}

// makeKeyFileOf is makeKeyFile for the key in line, with more comments in the
// file.
func makeKeyFileOf(file string, line keyLine, comments ...string) (made bool, err error) {
	lines := keyLines{{text: "# The key of the secrets in meshi's database. Keep a copy apart from the database."}}
	for _, text := range comments {
		lines = append(lines, keyLine{text: "# " + text})
	}
	lines = append(lines, line)
	tmp, err := writeBeside(file, lines.String())
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp) }()
	// A link fails when the name is taken, where a rename would replace
	// the file: the key of who made it, and has used it, would be gone.
	switch err := os.Link(tmp, file); {
	case err == nil:
		made = true
	case errors.Is(err, fs.ErrExist):
	default:
		if made, err = renameLocked(tmp, file); err != nil {
			return false, err
		}
	}
	return made, syncDirectory(filepath.Dir(file))
}

// writeBeside writes text to a new file beside file, for this user only,
// and returns its name once the text is on the disk.
func writeBeside(file, text string) (name string, err error) {
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*") // with mode 0600
	if err != nil {
		return "", err
	}
	return tmp.Name(), fillNew(tmp, text)
}

// fillNew writes text to the new file f, and closes it once the text is on
// the disk. When that fails, the file is gone.
func fillNew(f *os.File, text string) error {
	_, err := f.WriteString(text)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return nil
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
