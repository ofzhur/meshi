// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// Site is a database with what belongs to it, as the flags name them.
type Site struct {
	// Database is the database's file.
	Database string
	// Files are the ones that the flags name. Those of a running meshi win:
	// it may have other flags.
	Files Files
	// Open opens the database, whose lock file has, while meshi is stopped.
	// close closes it again.
	Open func(ctx context.Context, file *sqlstore.File, files Files) (env *Env, close func() error, err error)
	// Audit and Now are for the commands that need no open database.
	Audit audit.Recorder
	Now   func() time.Time

	// wait replaces waitTime in the tests.
	wait time.Duration
}

// waitTime is how long a command waits for a meshi that has the database
// open and takes no commands: it may have just been started, or be about
// to end, as another command may.
const waitTime = 5 * time.Second

// way carries out a Call: in the running meshi, or here.
type way struct {
	do    func(context.Context, Call) (Answer, error)
	close func() error
}

// reach finds the way for cmd.
func (s *Site) reach(ctx context.Context, cmd *Command) (*way, error) {
	owner, mine := s.owner()
	if !mine && os.Geteuid() != 0 {
		return nil, s.notMine(owner)
	}
	database, err := sqlstore.Path(s.Database)
	if err != nil {
		return nil, err
	}
	wait := s.wait
	if wait == 0 {
		wait = waitTime
	}
	for end := time.Now().Add(wait); ; {
		hello, running, err := send(ctx, database, owner, request{})
		if err != nil {
			return nil, err
		}
		switch {
		case running && cmd.needs == needsStopped:
			return nil, fmt.Errorf("meshi runs on the database %s: stop it first, as this puts another database in its place", database)
		case running && hello.Error != "":
			return nil, errors.New(hello.Error)
		case running && served(cmd.Name) != nil:
			return &way{close: func() error { return nil }, do: func(ctx context.Context, c Call) (Answer, error) {
				r, ok, err := send(ctx, database, owner, request{Call: &c})
				if err == nil && !ok {
					err = errors.New("meshi has just ended: try again")
				}
				if err != nil {
					return Answer{}, err
				}
				return r.Answer, nil
			}}, nil
		case running:
			file, err := sqlstore.FileInUse(database)
			if err != nil {
				return nil, err
			}
			return s.here(ctx, cmd, file, hello.Files)
		case !mine:
			// What root makes beside the database, the user who runs meshi
			// could not use.
			return nil, s.notMine(owner)
		}
		file, err := sqlstore.OpenFile(database, cmd.needs == needsStopped)
		if err != nil {
			return nil, err
		}
		if !file.InUse() || cmd.needs == needsFile {
			return s.here(ctx, cmd, file, s.Files)
		}
		if len(database) > MaxDatabaseName {
			return nil, fmt.Errorf("another process has the database %s open, most likely meshi, and cannot take commands: %w. Stop it first", database, errNameTooLong)
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("another process has the database %s open and takes no commands: a meshi that starts or stops, or another command. "+
				"Try again. If that does not help, the log of meshi says at its start why it has no socket, and you have to stop it first", database)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// here is the way in this process.
func (s *Site) here(ctx context.Context, cmd *Command, file *sqlstore.File, files Files) (*way, error) {
	w := &way{close: file.Close}
	env := &Env{Files: files, Database: file.Name(), File: file, Audit: s.Audit, Now: s.Now}
	if cmd.needs == needsObjects {
		open, closeStore, err := s.Open(ctx, file, files)
		if err != nil {
			return nil, errors.Join(err, file.Close())
		}
		env, w.close = open, closeStore
	}
	w.do = func(ctx context.Context, c Call) (Answer, error) { return cmd.do(ctx, env, c), nil }
	return w, nil
}

// owner is the user whom the database belongs to, and whether that is who
// runs this command. Of a database in a directory that this user cannot
// look into, it is the directory's. What cannot be found out counts as
// this user's: using it fails with its own message.
func (s *Site) owner() (uid int, mine bool) {
	me := os.Geteuid()
	name, err := filepath.Abs(s.Database)
	if err != nil {
		return me, true
	}
	st, err := os.Stat(name)
	if errors.Is(err, fs.ErrNotExist) && me == 0 {
		// root can make files everywhere, and the user of the directory is
		// who needs them.
		st, err = os.Stat(filepath.Dir(name))
	}
	for errors.Is(err, fs.ErrPermission) && name != filepath.Dir(name) {
		name = filepath.Dir(name)
		st, err = os.Stat(name)
	}
	if err != nil {
		return me, true
	}
	uid, ok := sqlstore.Owner(st)
	if !ok {
		return me, true
	}
	return uid, uid == me
}

func (s *Site) notMine(owner int) error {
	// sudo keeps $MESHI_DATABASE from the command.
	return fmt.Errorf("the database %s belongs to %s: run this command as that user, such as with sudo -u %s, and name the database there with --database, as sudo does not pass $MESHI_DATABASE on",
		s.Database, userText(owner), sudoName(owner))
}

// userName is the name of a user of the operating system, or the number
// where the system knows no name.
func userName(uid int) string {
	number := strconv.Itoa(uid)
	if u, err := user.LookupId(number); err == nil && u.Username != "" {
		return u.Username
	}
	return number
}

// userText names a user of the operating system in a message.
func userText(uid int) string {
	if name := userName(uid); name != strconv.Itoa(uid) {
		return "the user " + name
	}
	return fmt.Sprintf("the user with the number %d", uid)
}

// sudoName is a user as sudo -u takes it.
func sudoName(uid int) string {
	if name := userName(uid); name != strconv.Itoa(uid) {
		return name
	}
	return fmt.Sprintf("'#%d'", uid)
}

// caller is the name of who runs this command, for the audit log.
func caller() string {
	if uid := os.Geteuid(); uid >= 0 {
		return userName(uid)
	}
	if u, err := user.Current(); err == nil { // Windows, which has no numbers
		return u.Username
	}
	return "unknown"
}

// isUserName says whether name looks like that of a user, such as jane,
// jane@example.com or EXAMPLE\jane.
func isUserName(name string) bool {
	return name != "" && len(name) <= 128 && !strings.ContainsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(`._-+@$\`, r)
	})
}
