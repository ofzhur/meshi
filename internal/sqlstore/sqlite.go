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
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	_ "modernc.org/sqlite" // the database/sql driver "sqlite"
)

// busyTimeout is how long a write waits for another program that holds a
// lock on the database (a variable for the tests). Inside meshi no write
// waits for another one so: the store has one writer. Emptying the
// write-ahead log has a shorter time of its own (emptyLogWait).
var busyTimeout = 5 * time.Second

// readConnections is how many reads run at the same time.
const readConnections = 4

// connect opens the connections to the database in file.
//
// The journal is a write-ahead log, so reads and writes do not wait for
// each other, and with synchronous=FULL each commit is on the disk before
// its caller hears of it: a host operation's journal must be there before
// its next step. macOS needs fullfsync for that, because its fsync leaves
// the data in the drive's cache; on other systems it does nothing.
// secure_delete overwrites what is deleted, and temp_store keeps sorted
// rows out of temporary files.
func connect(file string) (writer, readers *sql.DB, err error) {
	shared := []string{busyPragma(), "temp_store(MEMORY)"}
	writer, err = sql.Open("sqlite", dataSource(file, url.Values{
		"_pragma": append([]string{"journal_mode(WAL)", "synchronous(FULL)", "fullfsync(ON)", "secure_delete(ON)"}, shared...),
		// A write transaction takes the lock when it begins: it never finds
		// in the middle that it has to start over.
		"_txlock": {"immediate"},
	}))
	if err != nil {
		return nil, nil, err
	}
	writer.SetMaxOpenConns(1)
	readers, err = sql.Open("sqlite", dataSource(file, url.Values{
		"_pragma": append([]string{"query_only(ON)"}, shared...),
	}))
	if err != nil {
		return writer, nil, err
	}
	readers.SetMaxOpenConns(readConnections)
	readers.SetMaxIdleConns(readConnections)
	return writer, readers, nil
}

// busyPragma sets busyTimeout.
func busyPragma() string {
	return "busy_timeout(" + strconv.FormatInt(busyTimeout.Milliseconds(), 10) + ")"
}

// dataSource is the driver's name of the file: a URI, in which the path is
// escaped, so it may contain a question mark or a percent sign.
func dataSource(file string, params url.Values) string {
	path := filepath.ToSlash(file)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // a Windows drive
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: params.Encode()}).String()
}

// databaseFile is the absolute path of the database, with symbolic links
// resolved, so that every name of a file leads to the same lock. A link
// that cannot be followed is refused: SQLite would make the file it leads
// to, and the next start would then lock that file and not the link.
func databaseFile(file string) (string, error) {
	if file == "" {
		return "", errors.New("the database needs a file")
	}
	if os.IsPathSeparator(file[len(file)-1]) {
		// filepath.Abs drops the separator: a file would be made in the
		// directory's place.
		return "", fmt.Errorf("the database %s names a directory: name a file in it, such as %smeshi.db", file, file)
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", fmt.Errorf("the database %s: %w", file, err)
	}
	if err := checkDirectory(abs, "the database"); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		if st, err := os.Stat(resolved); err == nil && st.IsDir() {
			return "", fmt.Errorf("opening the database %s: it is a directory: name a file in it", file)
		}
		return resolved, nil
	}
	if st, statErr := os.Lstat(abs); statErr == nil && st.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("the database %s is a symbolic link that cannot be followed: %w", file, err)
	}
	// No such file yet.
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", fmt.Errorf("the directory of the database %s: %w", file, err)
	}
	return filepath.Join(dir, filepath.Base(abs)), nil
}

// checkDirectory says which directory is missing when that of file, which
// is for what, does not exist.
func checkDirectory(file, what string) error {
	dir := filepath.Dir(file)
	st, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("the directory %s of %s does not exist: make it, or name a file in another one", dir, what)
	case err != nil:
		return fmt.Errorf("the directory of %s: %w", what, err)
	case !st.IsDir():
		return fmt.Errorf("%s, where %s should be, is not a directory", dir, what)
	}
	return nil
}

// checkRights fails when the user may not read and write the database, or
// one of SQLite's files beside it that is there already. The system's error
// names the file, which SQLite's does not. And SQLite reads a database that
// it may not write all the same, and makes its log and the log's index for
// that, with the database's mode: they would stay, and nobody could start
// on them when the database has its rights back. So this runs before
// anything opens the database.
func checkRights(file string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		f, err := os.OpenFile(file+suffix, os.O_RDWR, 0)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

// checkForeign refuses a file that is no database of meshi's. It only
// reads: a wrong name must not cost another program the rights on its
// file, or its way of writing it. So it runs before makePrivate and
// connect, whose mode and journal would stay in the file.
//
// What a killed program has left beside its file must stay too, and an
// ordinary read would clear it up:
//
//   - The last connection that may write copies a write-ahead log into the
//     file when it closes, and removes it. A read-only one does not. The
//     log's index (-shm), which a read makes when it is missing, then stays
//     behind: another program may have it open by now.
//   - The first read rolls the transaction of a rollback journal back.
//     immutable reads the file as it is, without the journal. Read-only
//     would fail, also for a database of meshi's whose first start was
//     killed while SQLite made the file; this way it counts as a new one.
func checkForeign(ctx context.Context, file string) (err error) {
	if !hasContent(file) { // there is none, or it is as SQLite leaves a new one
		return nil
	}
	params := url.Values{"_pragma": {busyPragma()}}
	if hasContent(file + "-wal") {
		params.Set("mode", "ro")
	} else if hasContent(file + "-journal") {
		params.Set("immutable", "1")
	}
	db, err := sql.Open("sqlite", dataSource(file, params))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = readVersions(ctx, tx)
	return err
}

// hasContent says whether file exists and is not empty.
func hasContent(file string) bool {
	st, err := os.Stat(file)
	return err == nil && st.Size() > 0
}

// makePrivate makes the database's file when it is missing, and keeps it
// and SQLite's files beside it to the user who runs meshi. SQLite gives
// new files beside the database the database's mode.
//
// It must run before connect: closing a file drops every POSIX lock this
// process has on it, SQLite's among them.
func makePrivate(file string, log logr.Logger) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	for _, name := range []string{file, file + "-wal", file + "-shm"} {
		if err := tighten(name, log); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the database: %w", err)
		}
	}
	return nil
}

// tighten takes the rights of other users on file away, and says so when
// there were any: somebody may have used them. The rights of a file's
// owner it cannot take away, so it only says whose they are.
func tighten(file string, log logr.Logger) error {
	st, err := os.Stat(file)
	if err != nil {
		return err
	}
	if uid, other := OtherOwner(st); other {
		log.Info("WARNING: this file belongs to another user, who can read and change it: give it to the user who runs meshi (chown)",
			"file", file, "owner", uid)
	}
	if st.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(file, 0o600); err != nil {
		return fmt.Errorf("other users may read %s, and taking that right away failed: %w", file, err)
	}
	log.Info("WARNING: other users had rights on this file; meshi has taken them away. Find out who could read or change it until now",
		"file", file, "mode", st.Mode().Perm().String())
	return nil
}

// fileLock is the lock that keeps a second process out. SQLite itself
// would let two in, and the watches of one would not hear of the writes of
// the other. The operating system releases it when the process ends,
// however it ends; the empty file stays.
type fileLock struct{ f *os.File }

// ErrInUse says that another process has the database open: a meshi, or
// for a moment a command of meshi's.
var ErrInUse = errors.New("only one process can use it at a time")

func inUse(file string) error {
	return fmt.Errorf("another meshi has the database %s open: %w. Stop that one, or name another file", file, ErrInUse)
}

// lockDatabase locks the database in file. It follows no symbolic link in
// the place of the lock file, and takes the rights of others away on the
// file that it has opened, not on whatever has the name by then: root may
// run this in a directory where another user can change the names.
func lockDatabase(file string) (*fileLock, error) {
	name := file + lockSuffix
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR|noFollow, 0o600)
	if st, statErr := os.Lstat(name); err != nil && statErr == nil && st.Mode().Type() == fs.ModeSymlink {
		return nil, fmt.Errorf("the lock of the database, %s, is a symbolic link: remove it, meshi makes the file anew", name)
	}
	if err != nil {
		return nil, fmt.Errorf("the lock of the database: %w", err)
	}
	if err := makeOwn(f); err != nil {
		return nil, errors.Join(fmt.Errorf("the lock of the database: %w", err), f.Close())
	}
	if err := lockFile(f); err != nil {
		if errors.Is(err, errLockHeld) {
			err = inUse(file)
		} else {
			err = fmt.Errorf("locking the database %s: %w", file, err)
		}
		return nil, errors.Join(err, f.Close())
	}
	return &fileLock{f: f}, nil
}

func (l *fileLock) release() error { return l.f.Close() }

// lockSuffix comes after the database's name in that of its lock file.
const lockSuffix = ".lock"

// makeOwn takes the rights of other users on the empty file f away.
func makeOwn(f *os.File) error {
	st, err := f.Stat()
	if err != nil || st.Mode().Perm()&0o077 == 0 {
		return err
	}
	return f.Chmod(0o600)
}
