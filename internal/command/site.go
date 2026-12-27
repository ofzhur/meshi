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
	// Database is the database's file, or the name of one on a server.
	Database string
	// Postgres is there for a database on a server. Open and Options are for
	// a file.
	Postgres *Postgres
	// Files are the ones that the flags name. Those of a running meshi win:
	// it may have other flags.
	Files Files
	// Settings is the file that named the database when neither a flag nor
	// a variable did: the settings of meshi's service. Else it is empty.
	Settings string
	// Expected says that the settings or a variable named the database, and
	// nobody typed it: where it is not there yet, a meshi that starts for
	// the first time may be about to make it.
	Expected bool
	// Open opens the database, whose lock file has, while meshi is stopped.
	// close closes it again.
	Open func(ctx context.Context, file *sqlstore.File, files Files) (env *Env, close func() error, err error)
	// Options are what a command opens the database with that needs it for
	// itself.
	Options sqlstore.Options
	// Audit and Now are for the commands that need no open database.
	Audit audit.Recorder
	Now   func() time.Time

	// wait replaces waitTime in the tests.
	wait time.Duration
}

// waitTime is how long a command waits for a meshi that has the database
// open and takes no commands: it may have just been started, or be about
// to end, as another command may. It waits as long for what a first start
// makes (Site.Expected).
const waitTime = 5 * time.Second

// way carries out a Call: in the running meshi, or here.
type way struct {
	do    func(context.Context, Call) (Answer, error)
	close func() error
}

// reach finds the way for cmd, which is called with args.
func (s *Site) reach(ctx context.Context, cmd *Command, args []string) (*way, error) {
	if s.Postgres != nil {
		return s.onServer(ctx, cmd, args)
	}
	owner, mine := s.owner()
	if !mine && os.Geteuid() != 0 {
		return nil, s.notMine(owner, os.Geteuid())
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
			return nil, fmt.Errorf("meshi runs on the database %s: stop it first, as %s", database, cmd.stopped(hello.Files))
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
			// could not use. And that user decides what the names there lead
			// to: root would write where it must not.
			return nil, s.notMine(owner, os.Geteuid())
		case os.Geteuid() == 0:
			if err := s.safeForRoot(cmd, args); err != nil {
				return nil, err
			}
		}
		if s.Expected && !s.made(database, cmd, args) && time.Now().Before(end) {
			// Without OpenFile, whose lock a meshi that starts could meet.
			if err := pause(ctx); err != nil {
				return nil, err
			}
			continue
		}
		file, err := sqlstore.OpenFile(database, cmd.makesDatabase)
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
		if err := pause(ctx); err != nil {
			return nil, err
		}
	}
}

// pause is the time between two looks, unless ctx ends before.
func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(100 * time.Millisecond):
		return nil
	}
}

// made says whether the first start of a meshi has made what cmd needs, or
// cmd does not need it.
func (s *Site) made(database string, cmd *Command, args []string) bool {
	if cmd.makesDatabase {
		return true
	}
	if _, err := os.Lstat(database); errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if cmd.file == nil {
		return true
	}
	file := cmd.file(s.Files, args)
	_, err := os.Lstat(file)
	return file == "" || !errors.Is(err, fs.ErrNotExist)
}

// here is the way in this process.
func (s *Site) here(ctx context.Context, cmd *Command, file *sqlstore.File, files Files) (*way, error) {
	w := &way{close: file.Close}
	env := &Env{Files: files, Database: file.Name(), File: file, Options: s.Options, Audit: s.Audit, Now: s.Now}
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
func (s *Site) owner() (uid int, mine bool) { return ownerOf(s.Database) }

// ownerOf is owner for any file.
func ownerOf(file string) (uid int, mine bool) {
	me := os.Geteuid()
	name, err := filepath.Abs(file)
	if err != nil {
		return me, true
	}
	if link, err := os.Lstat(name); me == 0 && err == nil {
		// A link of another user is that user's, also when it leads to a
		// file of root's.
		if uid, ok := sqlstore.Owner(link); ok && uid != me {
			return uid, false
		}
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

// safeForRoot refuses a command of root's when another user can put
// something else in the place of the database, or of the token that cmd
// deals with: root can write everywhere, and would do it where that user
// wants. The key file needs such a look only when cmd makes one: else, one
// without a key of the database is refused before anything is written.
func (s *Site) safeForRoot(cmd *Command, args []string) error {
	if why := inOtherHands(s.Database, 0); why != nil {
		return fmt.Errorf("root does not open the database %s while meshi is stopped: %w", s.Database, why)
	}
	if cmd.makesKey {
		if why := inOtherHands(s.Files.KeyFile, 0); why != nil {
			return fmt.Errorf("root does not make the key file %s: %w", s.Files.KeyFile, why)
		}
	}
	return s.safeToken(cmd, args)
}

// safeToken is safeForRoot for the token alone.
func (s *Site) safeToken(cmd *Command, args []string) error {
	if cmd.needs != needsTokens || s.Files.TokensDir == "" {
		return nil
	}
	file := tokenFile(s.Files, args)
	if why := inOtherHands(file, 0); why != nil {
		when := " while meshi is stopped"
		if s.Postgres != nil {
			when = ""
		}
		return fmt.Errorf("root does not use the token in %s%s: %w", file, when, why)
	}
	return nil
}

// maxLinks is how many symbolic links inOtherHands follows: as many as
// filepath.EvalSymlinks, which finds the files.
const maxLinks = 255

// inOtherHands says how another user than me and root can put something
// else in the place of file: a directory or a symbolic link on the way to it
// is theirs, or they may write in such a directory. In a sticky one, as /tmp
// is, they can only add names. That is enough where a name on the way is
// missing, and beside file, where other files of meshi's go. Where the way
// ends, using file fails with its own message.
func inOtherHands(file string, me int) error {
	name, err := filepath.Abs(file)
	if err != nil {
		return nil
	}
	at, rest := "/", strings.Split(name, "/")
	var sticky error // what there is to say of the directory before at, if it is sticky
	for links := 0; ; {
		st, err := os.Lstat(at)
		if err != nil {
			return sticky
		}
		sticky = nil
		// Whom file itself belongs to does not matter: the place is the directory's.
		if uid, ok := sqlstore.Owner(st); ok && uid != me && uid != 0 && !st.Mode().IsRegular() {
			return fmt.Errorf("%s belongs to %s, who can put another file in its place. Give both to one user, and run meshi and its commands as that one",
				at, userText(uid))
		}
		if mode := st.Mode(); mode.IsDir() && mode.Perm()&0o022 != 0 {
			why := fmt.Errorf("%s has the mode %#o, so other users can put another file in its place. Take that right away (chmod go-w), or give both to one user, and run meshi and its commands as that one",
				at, mode.Perm())
			if mode&fs.ModeSticky == 0 || len(rest) == 1 {
				return why
			}
			sticky = why
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(at)
			if links++; err != nil || links > maxLinks {
				return nil
			}
			at, rest = filepath.Dir(at), append(strings.Split(target, "/"), rest...)
			if filepath.IsAbs(target) {
				at = "/"
			}
		}
		if len(rest) == 0 {
			return nil
		}
		at, rest = filepath.Join(at, rest[0]), rest[1:]
	}
}

// notMine tells the user me what to do about a database of owner's.
func (s *Site) notMine(owner, me int) error {
	text := fmt.Sprintf("the database %s belongs to %s", s.Database, userText(owner))
	if s.Settings != "" {
		// A meshi with a socket would have answered root.
		if me == 0 {
			return fmt.Errorf("%s, and no meshi takes commands there: start it, or run this command as that user, with sudo -u %s. If it runs, its log says at its start why it has no socket", text, sudoName(owner))
		}
		return fmt.Errorf("%s: run this command with sudo, or as that user, with sudo -u %s, while meshi is stopped", text, sudoName(owner))
	}
	// sudo keeps $MESHI_DATABASE from the command.
	return fmt.Errorf("%s: run this command as that user, such as with sudo -u %s, and name the database there with --database, as sudo does not pass $MESHI_DATABASE on", text, sudoName(owner))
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
