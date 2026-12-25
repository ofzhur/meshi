// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// File is a database's file, for what can be done with it without a Store:
// Backup, Check, Restore and ForgetKey.
type File struct {
	name string
	// lock is nil while another process has the database open.
	lock *fileLock
}

// Path is the absolute path of the database in file, with symbolic links
// resolved: one name for each database, whatever it was called.
func Path(file string) (string, error) {
	name, err := databaseFile(file)
	if err != nil {
		return "", advise(err)
	}
	return name, nil
}

// OpenFile finds the database in file, and takes its lock unless another
// process has the database open (InUse). A file that does not exist is
// refused, unless mayBeMissing.
func OpenFile(file string, mayBeMissing bool) (*File, error) {
	name, err := databaseFile(file)
	if err != nil {
		return nil, advise(err)
	}
	if !mayBeMissing {
		if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("there is no database %s: name the one that meshi uses", name)
		}
	}
	lock, err := lockDatabase(name)
	if err != nil && !errors.Is(err, ErrInUse) {
		return nil, advise(err)
	}
	return &File{name: name, lock: lock}, nil
}

// FileInUse is the database in file while another process has it open, as a
// meshi that has answered does: for Backup and Check. It touches nothing.
// OpenFile would make the lock file when it is missing, and as root one
// that the user who runs meshi cannot open.
func FileInUse(file string) (*File, error) {
	name, err := Path(file)
	if err != nil {
		return nil, err
	}
	return &File{name: name}, nil
}

// Name is the absolute path of the database.
func (f *File) Name() string { return f.name }

// InUse says whether another process had the database open when OpenFile
// looked.
func (f *File) InUse() bool { return f.lock == nil }

// Open opens the database, whose lock the Store then has. opts.File does
// not count.
func (f *File) Open(ctx context.Context, opts Options) (*Store, error) {
	if f.InUse() {
		return nil, inUse(f.name)
	}
	opts.File = f.name
	lock := f.lock
	f.lock = nil
	return openWith(ctx, opts, lock)
}

// Close releases the lock.
func (f *File) Close() error {
	if f.lock == nil {
		return nil
	}
	return f.lock.release()
}

// BackedUp is the copy that Backup has written.
type BackedUp struct {
	// Size is its size.
	Size int64
	// Keys says which keys its Secrets need, and whether the key file has
	// them.
	Keys KeyNeed
}

// Backup writes a copy of the database to the new file target. It is the
// database at one moment, also while another process writes, and needs no
// second file beside it. Nothing of what was deleted is in it, and the
// Secrets are sealed as in the database. The file appears whole or not at
// all.
//
// The copy belongs to keyFile as it is at the end. A copy from before a
// RotateKey would not: the key that it needs is about to leave the file, or
// has left it. So Backup makes another one once that is over, unless it
// takes longer than rotationWait; Keys then says what is missing, or is
// about to be.
func (f *File) Backup(ctx context.Context, target, keyFile string) (_ *BackedUp, err error) {
	target, err = filepath.Abs(target)
	if err != nil {
		return nil, err
	}
	if err := checkDirectory(target, "the backup"); err != nil {
		return nil, advise(err)
	}
	if err := notThere(target); err != nil {
		return nil, err
	}
	db, err := f.reader(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	end := time.Now().Add(rotationWait)
	tmp, need, err := copyInto(ctx, db, target, keyFile)
	// With the lock here, nobody rotates.
	for err == nil && !need.settled() && f.InUse() && rotated(ctx, db, keyFile, end) {
		_ = os.Remove(tmp)
		tmp, need, err = copyInto(ctx, db, target, keyFile)
	}
	if err != nil {
		return nil, fmt.Errorf("writing the backup %s: %w", target, advise(err))
	}
	defer func() { _ = os.Remove(tmp) }() // it is gone when all went well
	size, err := syncFile(tmp)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("writing the backup %s: %w", target, err)
	}
	if err := giveName(tmp, target); err != nil {
		return nil, err
	}
	return &BackedUp{Size: size, Keys: *need}, syncDirectory(filepath.Dir(target))
}

// copyInto writes a copy of db to a new file beside target, and returns its
// name and the keys that it needs. When that fails, the file is gone.
func copyInto(ctx context.Context, db *sql.DB, target, keyFile string) (_ string, need *KeyNeed, err error) {
	tmp, err := writeBeside(target, "") // VACUUM takes an empty file, and leaves its rights as they are
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if err != nil {
			removeDatabase(tmp) // SQLite leaves the journal of a copy that it did not finish
		}
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return "", nil, err
	}
	// Nobody writes the copy any more: SQLite needs no file beside it.
	made, err := sql.Open("sqlite", dataSource(tmp, url.Values{"mode": {"ro"}, "immutable": {"1"}}))
	if err != nil {
		return "", nil, err
	}
	need, err = keysNeeded(ctx, made, keyFile)
	return tmp, need, errors.Join(err, made.Close())
}

// rotationWait is how long Backup waits for a RotateKey to end, and
// rotationLook the time between two looks (variables for the tests).
var rotationWait, rotationLook = 10 * time.Second, 50 * time.Millisecond

// rotated waits until no RotateKey is under way on db, and says whether
// that was so before end.
func rotated(ctx context.Context, db *sql.DB, keyFile string, end time.Time) bool {
	for lost := 0; time.Now().Before(end); {
		need, err := keysNeeded(ctx, db, keyFile)
		switch {
		case err != nil:
			return false
		case need.settled():
			return true
		case len(need.Lost) > 0:
			// No RotateKey leaves the database without a key that it needs.
			// One may have ended between the two halves of a look, but not
			// each time.
			if lost++; lost == 3 {
				return false
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(rotationLook):
		}
	}
	return false
}

// KeyNeed is what a database's Secrets need of a key file. It names keys by
// their ids.
type KeyNeed struct {
	// Used are the keys that the Secrets are sealed with, and Lost those of
	// them that the file does not have.
	Used, Lost []string
	// Behind are those that another key is in front of in the file: one
	// that a RotateKey has put there, which then takes these out. It is
	// under way, or was interrupted.
	Behind []string
	// Unread is why the key file could not be read: all keys are lost then.
	Unread error
}

// settled says whether the key file is as a RotateKey leaves it, or as it
// was before one began: the first key opens every Secret.
func (n *KeyNeed) settled() bool { return len(n.Lost) == 0 && len(n.Behind) == 0 }

// keysNeeded compares the Secrets in db with keyFile.
func keysNeeded(ctx context.Context, db querier, keyFile string) (*KeyNeed, error) {
	used, err := usedKeys(ctx, db, sqliteKeyID)
	if err != nil {
		return nil, err
	}
	slices.Sort(used)
	n := &KeyNeed{Used: used}
	// After the database: a RotateKey writes its new key into the file
	// before it seals anything with it.
	ring := readKeyRing(keyFile)
	n.Unread = ring.err
	for _, id := range used {
		switch {
		case !ring.keys.has(id):
			n.Lost = append(n.Lost, id)
		case ring.keys[0].id != id:
			n.Behind = append(n.Behind, id)
		}
	}
	return n, nil
}

// reader opens the database for reading, and checks that it is one of
// meshi's.
//
// Beside another process the connection is a read-only one: SQLite then
// never clears up the write-ahead log, not even as the last one that
// closes it. It would do that by the log's name, which may belong to
// another database by then, as after a restore.
func (f *File) reader(ctx context.Context) (*sql.DB, error) {
	params := url.Values{"_pragma": {busyPragma(), "temp_store(MEMORY)"}}
	if f.InUse() {
		params.Set("mode", "ro")
	} else if err := checkForeign(ctx, f.name); err != nil {
		return nil, fmt.Errorf("opening the database %s: %w", f.name, advise(err))
	}
	db, err := sql.Open("sqlite", dataSource(f.name, params))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	v, err := versionsIn(ctx, db)
	if err == nil && v.tables == 0 {
		err = errors.New("it is empty: no meshi has opened it yet")
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("opening the database %s: %w", f.name, advise(err)), db.Close())
	}
	return db, nil
}

// versionsIn are the versions of a database.
func versionsIn(ctx context.Context, db *sql.DB) (versions, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return versions{}, err
	}
	defer func() { _ = tx.Rollback() }()
	return readVersions(ctx, tx)
}

// notThere fails when there is a file or directory of that name.
func notThere(file string) error {
	_, err := os.Lstat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return advise(err)
	}
	if st, err := os.Stat(file); err == nil && st.IsDir() {
		return fmt.Errorf("%s is a directory: name a file in it", file)
	}
	return fmt.Errorf("there is a file %s already: name another one, or remove that", file)
}

// syncFile puts file on the disk and returns its size.
func syncFile(file string) (size int64, err error) {
	f, err := os.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := f.Sync(); err != nil {
		return 0, err
	}
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// giveName renames tmp to file, which must not be there.
func giveName(tmp, file string) error {
	err := os.Link(tmp, file)
	if err == nil {
		return os.Remove(tmp)
	}
	// There is such a file, or the file system knows no hard links.
	if err := notThere(file); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// Restored is what Restore did.
type Restored struct {
	// File is the database, and Old the file with what it was before: empty
	// when there was none.
	File, Old string
	// OldLogs are the write-ahead log and the journal that lay there
	// without their database, under the names that they have now. They hold
	// changes that the database misses, wherever somebody has put it.
	OldLogs []string
	// Unseen is how many hosts of the backup said when meshi had last found their
	// server ready in the ISP's rescue system.
	Unseen int
}

// Kept are the files that hold what was there before.
func (r *Restored) Kept() []string {
	if r.Old != "" {
		return []string{r.Old}
	}
	return r.OldLogs
}

// Restore puts the database in from, a backup, in the place of this one,
// which it keeps beside under another name. It only does so when the
// backup would open with keyFile: it is a database of meshi's, no newer
// than this meshi, undamaged, and the key file has every key that it
// needs. from stays as it is.
//
// One thing is not as it is in the backup (unseen): when meshi last found a
// server in the rescue system.
//
// The database is the old one or the new one at every moment. After a
// failure, or when the process is killed, a file beside it may be left of
// the attempt, which the next one clears up. Once it begins to change the
// database it does not end with ctx.
func (f *File) Restore(ctx context.Context, from, keyFile string, now time.Time) (*Restored, error) {
	if f.InUse() {
		return nil, inUse(f.name)
	}
	// Another program's database must not go, even if it is kept. A damaged
	// one may: that is what restoring is for.
	damage := checkForeign(ctx, f.name)
	if errors.Is(damage, errForeign) || errors.Is(damage, fs.ErrPermission) || isBusy(damage) || ctx.Err() != nil {
		return nil, fmt.Errorf("the database %s: %w", f.name, advise(damage))
	}
	tmp, err := f.copyOf(ctx, from, keyFile)
	if err != nil {
		return nil, err
	}
	defer removeDatabase(tmp)
	hosts, err := unseen(ctx, tmp)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be restored, and nothing has changed: %w", from, advise(err))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	done, err := f.keep(context.WithoutCancel(ctx), damage != nil, now)
	if err != nil {
		return nil, fmt.Errorf("keeping the database until now: %w", advise(err))
	}
	done.Unseen = hosts
	if err := os.Rename(tmp, f.name); err != nil {
		if kept := done.Kept(); len(kept) > 0 {
			err = fmt.Errorf("%w; what was there is kept as %s", err, strings.Join(kept, " and "))
		}
		return nil, err
	}
	return done, syncDirectory(filepath.Dir(f.name))
}

// unseen has no host of a database say when its server was last found ready in
// the ISP's rescue system, and returns how many did. A server that restarts there
// is moved back by meshi itself where that was a short while ago; and since the
// backup, somebody may have taken it into use. The hosts say it again once meshi
// has looked at their servers (v1alpha1.HostWaiting.MadeReady). Nobody else has
// the database open, and it is in one file before and after.
func unseen(ctx context.Context, file string) (hosts int, err error) {
	db, err := sql.Open("sqlite", dataSource(file, url.Values{"_pragma": {busyPragma(), "synchronous(FULL)", "fullfsync(ON)"}}))
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	const kind, readyAt = "meshihosts.infrastructure.cluster.x-k8s.io", "$.status.waiting.readyAt"
	done, err := db.ExecContext(ctx, `UPDATE objects SET data = json_remove(data, ?) WHERE kind = ? AND json_type(data, ?) IS NOT NULL`, readyAt, kind, readyAt)
	if err != nil {
		return 0, err
	}
	n, err := done.RowsAffected()
	return int(n), err
}

// CheckRestore does what Restore does before it changes anything.
func (f *File) CheckRestore(ctx context.Context, from, keyFile string) (*Report, error) {
	tmp, err := f.copyOf(ctx, from, keyFile)
	if err != nil {
		return nil, err
	}
	defer removeDatabase(tmp)
	return (&File{name: tmp, lock: f.lock}).Check(ctx, keyFile)
}

// besides are the files that may belong to a database, beside its own: its
// write-ahead log and the journal of one without such a log. The log's
// index (-shm) holds nothing that SQLite does not make again.
var besides = []string{"-wal", "-journal"}

// removeDatabase removes a database with everything beside it.
func removeDatabase(file string) {
	for _, suffix := range append([]string{"", "-shm"}, besides...) {
		_ = os.Remove(file + suffix)
	}
}

// copyOf copies the database in from to a file beside this one, checks it
// there and returns its name. The copy is in one file, and on the disk.
// SQLite never opens from itself: it would make files beside it, in a
// place that may be read-only, or change it.
func (f *File) copyOf(ctx context.Context, from, keyFile string) (_ string, err error) {
	from, err = filepath.Abs(from)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(from)
	if err != nil {
		return "", advise(err)
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory: name the backup in it", from)
	}
	if have, err := os.Stat(f.name); err == nil && os.SameFile(have, st) {
		return "", fmt.Errorf("%s is the database itself: name its backup", from)
	}
	if err := notInUse(from); err != nil {
		return "", err
	}
	tmp := f.name + ".restoring" // the lock keeps it to one process
	removeDatabase(tmp)
	defer func() {
		if err != nil {
			removeDatabase(tmp)
		}
	}()
	for _, suffix := range append([]string{""}, besides...) {
		if suffix != "" && !hasContent(from+suffix) {
			continue
		}
		if err := copyFile(from+suffix, tmp+suffix); err != nil {
			return "", fmt.Errorf("copying %s: %w", from+suffix, advise(err))
		}
	}
	copied := &File{name: tmp, lock: f.lock}
	report, err := copied.Check(ctx, keyFile)
	if err == nil {
		err = report.Err()
	}
	if err == nil {
		err = inOneFile(ctx, tmp)
	}
	if err != nil {
		return "", fmt.Errorf("%s cannot be restored, and nothing has changed: %w", from, err)
	}
	_, err = syncFile(tmp)
	return tmp, err
}

// notInUse refuses a file that a running meshi has open: a copy of it
// would be of no single moment.
func notInUse(file string) error {
	lock, err := os.OpenFile(file+lockSuffix, os.O_RDWR, 0)
	if err != nil {
		return nil // nobody has it, or nobody whom this process could find
	}
	defer func() { _ = lock.Close() }()
	if err := lockFile(lock); errors.Is(err, errLockHeld) {
		return fmt.Errorf("a meshi has %s open: make a backup of it with 'meshi database backup', and restore that", file)
	}
	return nil
}

// copyFile copies from to the new file to, for this user only, and puts it
// on the disk.
func copyFile(from, to string) (err error) {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Sync(), dst.Close())
}

// inOneFile brings a database that nobody else has open into its own file:
// its write-ahead log goes into it and away.
func inOneFile(ctx context.Context, file string) error {
	db, err := sql.Open("sqlite", dataSource(file, url.Values{"_pragma": {busyPragma(), "synchronous(FULL)", "fullfsync(ON)"}}))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	var mode string
	err = db.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&mode)
	if err == nil && mode != "delete" {
		err = fmt.Errorf("its write-ahead log could not be closed (the journal's mode is %s)", mode)
	}
	return errors.Join(err, db.Close())
}

// keep gives the database a second name, and says which. When it returns,
// nothing is beside the database that would belong to another one in its
// place.
//
// A damaged database is kept with what is beside it, and SQLite does not
// open it: that could cost more of it. When the process is killed right
// after that, what is left under the first name is worth less than the
// kept one; but it did not open before either.
//
// What lies there without a database is kept too. Somebody has moved the
// database of a killed meshi away without its write-ahead log, and needs
// that to have the newest changes.
func (f *File) keep(ctx context.Context, damaged bool, now time.Time) (_ *Restored, err error) {
	done := &Restored{File: f.name}
	old := f.keptName(now)
	all := append([]string{""}, besides...)
	if !slices.ContainsFunc(all, func(suffix string) bool { return hasContent(f.name + suffix) }) {
		removeDatabase(f.name)
		return done, nil
	}
	if hasContent(f.name) {
		done.Old = old
		if err := f.dropSecondNames(); err != nil {
			return nil, err
		}
		if !damaged {
			if err := inOneFile(ctx, f.name); err != nil {
				return nil, err
			}
		}
	}
	for _, suffix := range all {
		if err := notThere(old + suffix); err != nil {
			return nil, err
		}
	}
	removing := false
	defer func() {
		if err != nil && !removing {
			removeDatabase(old)
		}
	}()
	for _, suffix := range all {
		if !hasContent(f.name + suffix) {
			continue
		}
		// Without hard links it takes a copy.
		if os.Link(f.name+suffix, old+suffix) != nil {
			if err := copyFile(f.name+suffix, old+suffix); err != nil {
				return nil, err
			}
		}
		if done.Old == "" {
			done.OldLogs = append(done.OldLogs, old+suffix)
		}
	}
	dir := filepath.Dir(f.name)
	if err := syncDirectory(dir); err != nil {
		return nil, err
	}
	removing = true
	for _, suffix := range append([]string{"-shm"}, besides...) {
		if err := os.Remove(f.name + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w; what was there is kept as %s", err, old)
		}
	}
	return done, syncDirectory(dir)
}

// keptSuffix is in the name of a database that Restore or ForgetKey keeps,
// before the time.
const keptSuffix = ".before-"

// keptTime is the form of the time in the name of a file that is kept.
const keptTime = "20060102T150405Z"

// keptName is the name under which the database until now is kept.
func (f *File) keptName(now time.Time) string {
	return f.name + keptSuffix + now.UTC().Format(keptTime)
}

// dropSecondNames removes the second names that a killed Restore has given
// the database and not used: they are no copies of what it was then, but
// the database itself.
func (f *File) dropSecondNames() error {
	st, err := os.Stat(f.name)
	if err != nil {
		return err
	}
	dir, base := filepath.Split(f.name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), base+keptSuffix) {
			continue
		}
		name := filepath.Join(dir, e.Name())
		if other, err := os.Lstat(name); err == nil && os.SameFile(st, other) {
			if err := os.Remove(name); err != nil {
				return err
			}
		}
	}
	return nil
}
