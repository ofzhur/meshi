// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"sync"

	"github.com/go-logr/logr"
)

// maxPassword is how large a password file may be: anything larger is another
// file.
const maxPassword = 4096

// postgresPassword is the password of the role, for each new connection.
type postgresPassword struct {
	// given is the password itself, where there is no file.
	given string
	file  privateFile
}

// passwordError says that the password file cannot be used. Nothing was sent
// to the server.
type passwordError struct {
	file string
	err  error
}

func (e *passwordError) Error() string {
	// Somebody may have given the password itself.
	if errors.Is(e.err, fs.ErrNotExist) && !strings.Contains(strings.TrimPrefix(e.file, "/"), "/") {
		return "--database-password-file names no file that is there: write its whole path, such as /etc/meshi/db-password, and the password into that file"
	}
	return fmt.Sprintf("the password file %s: %v", e.file, e.err)
}

func (e *passwordError) Unwrap() error { return e.err }

func (p *postgresPassword) read() (string, error) {
	if p.file.name == "" {
		return p.given, nil
	}
	password, err := p.file.password()
	if err != nil {
		return "", &passwordError{file: p.file.name, err: err}
	}
	return password, nil
}

// privateFile is a file with a secret that people write and put there, at any
// time. It is only read.
type privateFile struct {
	log  logr.Logger
	name string
	// what it is, and what whoever has read it can do, for the warning.
	what, danger string
}

// seenFiles are the private files as they were when check last looked at them.
// They are those of the process, for a start opens the database again and again
// until the server answers.
var seenFiles = struct {
	sync.Mutex
	byName map[string]fs.FileInfo
}{byName: map[string]fs.FileInfo{}}

// password is the only line of the file. The errors do not quote it.
func (f *privateFile) password() (string, error) {
	st, err := os.Stat(f.name)
	if err != nil {
		return "", bare(err)
	}
	// Whoever reads from a pipe or a device may wait for ever.
	if !st.Mode().IsRegular() || st.Size() > maxPassword {
		return "", errors.New("it is no file with a password")
	}
	text, err := os.ReadFile(f.name)
	if err != nil {
		return "", bare(err)
	}
	f.check()
	line := strings.TrimSuffix(strings.TrimSuffix(string(text), "\n"), "\r")
	switch {
	case line == "":
		return "", errors.New("it is empty: write the password into it, and nothing else")
	case strings.ContainsAny(line, "\n\r\x00"):
		return "", errors.New("it has more than one line: write only the password into it")
	}
	return line, nil
}

// bare is err without the name of the file, which the caller names.
func bare(err error) error {
	if e := (*fs.PathError)(nil); errors.As(err, &e) {
		return e.Err
	}
	return err
}

// check warns when other users can read the file. It changes nothing on it,
// and does not warn of the same file twice.
func (f *privateFile) check() {
	if f.name == "" {
		return
	}
	seenFiles.Lock()
	defer seenFiles.Unlock()
	st, err := os.Stat(f.name)
	if err != nil {
		return // whoever reads it says so
	}
	last := seenFiles.byName[f.name]
	seenFiles.byName[f.name] = st
	if last != nil && os.SameFile(last, st) && last.ModTime().Equal(st.ModTime()) && last.Mode() == st.Mode() {
		return
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		f.log.Info("WARNING: other users have rights on "+f.what+", and whoever reads it "+f.danger+": take them away (chmod 600), and make a new one",
			"file", f.name, "mode", st.Mode().Perm().String())
	}
	if uid, other := OtherOwner(st); other {
		f.log.Info("WARNING: "+f.what+" belongs to another user, who "+f.danger+": give it to the user who runs meshi (chown), and make a new one",
			"file", f.name, "owner", uid)
	}
}
