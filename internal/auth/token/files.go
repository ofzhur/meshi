// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// tokenBytes is how much chance a new token holds.
const tokenBytes = 32

// random is a new token as a file holds it.
func random() ([]byte, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	return []byte(hex.EncodeToString(raw) + "\n"), nil
}

// Make writes a new random token into role's file, which must not exist.
// When that fails there is no such file.
func (f Files) Make(role authz.Role) error {
	text, err := random()
	if err != nil {
		return err
	}
	file := f.Where(role)
	out, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = out.Write(text)
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		_ = os.Remove(file)
	}
	return err
}

// Replace puts a new random token into role's file in one step, so that
// no reader finds half of one, and for this user only. It makes the file,
// and the directory, when they are missing, and follows a symbolic link to
// the file it names. It says whether the role had a token before. When it
// returns, the new token is on the disk: no power failure brings the old
// one back, which may be in other hands.
func (f Files) Replace(role authz.Role) (had bool, err error) {
	had = f.Has(role)
	text, err := random()
	if err != nil {
		return false, err
	}
	if err := os.Mkdir(f.Dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return false, err
	}
	file := f.Where(role)
	if target, err := filepath.EvalSymlinks(file); err == nil {
		file = target
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".*") // with mode 0600
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // it is gone when all went well
	_, err = tmp.Write(text)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return false, err
	}
	return had, syncDirectory(filepath.Dir(file))
}

// syncDirectory puts the names in dir on the disk. Not every system can do
// that to a directory, so it is no error when it fails.
func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	_ = d.Sync()
	return d.Close()
}

// Has says whether there is anything in role's file that may be a token.
func (f Files) Has(role authz.Role) bool {
	b, _, err := f.Read(context.Background(), role, "")
	return err == nil && strings.TrimSpace(string(b)) != ""
}

// ErrNoToken is the error of a role that has no token at all.
var ErrNoToken = errors.New("the role has no token")

// noToken is an ErrNoToken in words.
type noToken string

func (e noToken) Error() string      { return string(e) }
func (noToken) Is(target error) bool { return target == ErrNoToken }

// Show returns role's token. Its errors are for a person who wants to read
// it: the role may be off, which is an ErrNoToken, or its file may hold the
// token's SHA-256 only.
func (f Files) Show(role authz.Role) (string, error) {
	b, _, err := f.Read(context.Background(), role, "")
	text := strings.TrimSpace(string(b))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", noToken(fmt.Sprintf("the role %s has no token: there is no file %s", role, f.Where(role)))
	case err != nil:
		return "", err
	case text == "":
		return "", noToken(fmt.Sprintf("the role %s has no token: the file %s is empty", role, f.Where(role)))
	case strings.HasPrefix(strings.ToLower(text), VerifierPrefix):
		return "", fmt.Errorf("the file %s holds only the SHA-256 of the token of %s: the token itself is where somebody has kept it", f.Where(role), role)
	case len(text) < MinLength:
		return "", fmt.Errorf("the file %s holds %d characters, which is too short for a token: the role %s is off", f.Where(role), len(text), role)
	}
	return text, nil
}
