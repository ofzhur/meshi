// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/go-logr/logr"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// tokenRoles are the roles with a shared token, and the names of their
// files.
var tokenRoles = []authz.Role{authz.RoleAdmin, authz.RoleViewer}

// tokenBytes is how much chance a new token holds.
const tokenBytes = 32

// makeTokens makes a new random token for each role in dir, and logs
// where they are. A directory that has anything in it stays as it is: a
// role whose file somebody has taken out of it is off, and stays off.
func makeTokens(dir string, log logr.Logger) error {
	entries, err := os.ReadDir(dir)
	switch {
	case err == nil && len(entries) > 0:
		return nil
	case err == nil:
		err = fillTokens(dir)
	case errors.Is(err, fs.ErrNotExist):
		err = newTokens(dir)
	}
	if err != nil {
		return err
	}
	log.Info("made new tokens for the API and the UI, one for each role; only the user who runs meshi can read the files",
		"admin", tokenFile(dir, authz.RoleAdmin), "viewer", tokenFile(dir, authz.RoleViewer))
	return nil
}

// newTokens makes dir with the tokens. It appears whole or not at all.
func newTokens(dir string) error {
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("%s is a symbolic link that leads to no directory: make the one it names, or remove the link", dir)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".*") // with mode 0700
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	for _, role := range tokenRoles {
		if err := writeToken(filepath.Join(tmp, string(role))); err != nil {
			return err
		}
	}
	return os.Rename(tmp, dir)
}

// fillTokens writes the tokens into the empty directory dir. It keeps the
// directory, which an operator has put there: it may be a volume, or a
// symbolic link to another place. When a token cannot be written, none
// stays.
func fillTokens(dir string) error {
	// It may belong to somebody else, and the files are private in any
	// case. checkDirectories warns when others can write in it.
	_ = os.Chmod(dir, 0o700)
	var made []string
	for _, role := range tokenRoles {
		file := filepath.Join(dir, string(role))
		if err := writeToken(file); err != nil {
			for _, f := range made {
				_ = os.Remove(f)
			}
			return err
		}
		made = append(made, file)
	}
	return nil
}

// writeToken writes a new random token into file, which must not exist.
// When that fails there is no such file.
func writeToken(file string) error {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, hex.EncodeToString(raw))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(file)
	}
	return err
}

// tokenSource reads the token files of TokensDir; nil when there is none.
func (o Options) tokenSource() token.Source {
	if o.TokensDir == "" {
		return nil
	}
	files := token.Files{Dir: o.TokensDir}
	if o.database != nil {
		return checkedTokens{Files: files, db: o.database}
	}
	return files
}

// checkedTokens are the token files of a meshi with a database. No
// Kubernetes makes them private there: an operator writes them, at any
// time, and with the usual umask every user of the machine can read them.
// So each file that is new or has changed is checked when it is read.
type checkedTokens struct {
	token.Files
	db *Database
}

var _ token.Source = checkedTokens{}

// Read implements token.Source.
func (c checkedTokens) Read(ctx context.Context, role authz.Role, known string) ([]byte, string, error) {
	value, version, err := c.Files.Read(ctx, role, known)
	if value != nil { // it is another one than the known
		c.db.checkTokenFile(c.Dir, role)
	}
	return value, version, err
}

// checkTokenFile warns of role's token file in dir when other users may
// read it. It changes nothing on it, and does not warn of the same file
// twice: meshi reads those again that OpenDatabase has checked. Nothing
// guards tokenFiles, because a token.Store reads one file at a time.
func (d *Database) checkTokenFile(dir string, role authz.Role) {
	if runtime.GOOS == "windows" { // whose files have no such mode
		return
	}
	file := tokenFile(dir, role)
	st, err := os.Stat(file)
	if err != nil {
		return
	}
	last := d.tokenFiles[file]
	d.tokenFiles[file] = st
	if last != nil && os.SameFile(last, st) && last.ModTime().Equal(st.ModTime()) && last.Mode() == st.Mode() {
		return
	}
	if st.Mode().Perm()&0o077 != 0 {
		d.log.Info("WARNING: other users have rights on this token file, and whoever reads it can use the API as "+string(role)+
			": take them away (chmod 600) and write a new token into it", "file", file, "mode", st.Mode().Perm().String())
	}
	if uid, other := sqlstore.OtherOwner(st); other {
		d.log.Info("WARNING: this token file belongs to another user, who can use the API as "+string(role)+
			": give it to the user who runs meshi (chown) and write a new token into it", "file", file, "owner", uid)
	}
}
