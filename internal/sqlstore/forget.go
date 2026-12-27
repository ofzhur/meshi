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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// lostKeyAdvice follows what is to be tried first: the key file is most
// often in another place, or in a backup.
const lostKeyAdvice = ". Only when no copy of the key is left: see 'meshi help database forget-key'"

// Lost is what a database holds that nobody can open any more, as the key
// that sealed it is not in the key file. It names keys by their ids, and
// has nothing of a Secret's data, not even sealed.
type Lost struct {
	// KeyFile is the file that should have the keys. NoKeyFile says that
	// there is none of that name: ForgetKey makes one then.
	KeyFile   string
	NoKeyFile bool
	// Keys are the lost keys, and Secrets the ones that they have sealed.
	// Both are empty when the database holds no Secret at all.
	Keys    []string
	Secrets []*unstructured.Unstructured
	// Unread are the errors for files beside KeyFile and the database that
	// may have a lost key, and that this process could not read.
	Unread []string
	// Kinds is how many objects there are of each kind, those in Secrets
	// among them.
	Kinds map[string]int
	// Objects are the objects of the kinds that were asked for.
	Objects map[string][]*unstructured.Unstructured
	// New is the key in KeyFile that seals from ForgetKeyOnServer on, where that
	// makes none: a person has named it, or one that was cut off has made it. Else
	// it is empty, and always for a file.
	New string
	// Forgotten are the lost keys in the place of which KeyFile has the key that
	// seals. There is nothing left to do then, and Keys is empty.
	Forgotten []string
	// Led names the machine of the meshi that has led last, until LedAt, when that
	// has not stopped in order since. It is empty else, and always for a file.
	Led   string
	LedAt time.Time

	// versions are those of the database.
	versions versions
	// onServer says that the database is on a server, where other machines have
	// copies of KeyFile. seals is the key that seals there, and named the one that
	// a person has named for New. lease is that of the meshi that leads.
	onServer     bool
	seals, named string
	lease        types.NamespacedName
}

// Lost says what is lost with the keys that keyFile does not have, and
// reads the objects of kinds, which are named as in Report.Kinds. It
// changes nothing.
//
// Its error says why the key is most likely not lost at all: the key file
// has every key that the database needs, or may have it and cannot be read,
// or it is another one, or a file beside it has the key.
func (f *File) Lost(ctx context.Context, keyFile string, kinds ...string) (_ *Lost, err error) {
	if f.InUse() {
		return nil, inUse(f.name)
	}
	db, err := f.reader(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	l := &Lost{KeyFile: keyFile, Objects: map[string][]*unstructured.Unstructured{}}
	if err := l.read(ctx, db, f.name, kinds); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Lost) read(ctx context.Context, db *sql.DB, name string, kinds []string) error {
	failed := func(err error) error {
		return fmt.Errorf("reading the database %s: %w", name, advise(endedBy(ctx, err)))
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return failed(err)
	}
	defer func() { _ = tx.Rollback() }()
	v, err := readVersions(ctx, tx)
	if err == nil {
		err = tooNew(v, len(migrations), objectVersion)
	}
	if err != nil {
		return failed(err)
	}
	l.versions = v
	used, err := usedKeys(ctx, tx, sqliteKeyID)
	if err != nil {
		return failed(err)
	}
	if err := l.compare(name, used); err != nil {
		return err
	}
	if err := l.collect(ctx, tx, sqliteKeyID, kinds); err != nil {
		return failed(err)
	}
	return nil
}

// collect reads what the lost keys have sealed, and the objects of kinds. keyID
// is the dialect's.
func (l *Lost) collect(ctx context.Context, tx querier, keyID string, kinds []string) (err error) {
	r := Report{}
	if err := r.count(ctx, tx); err != nil {
		return err
	}
	l.Kinds = r.Kinds
	for _, id := range l.Keys {
		found, err := objectsIn(ctx, tx, `sealed IS NOT NULL AND `+keyID+` = ?`, id)
		if err != nil {
			return err
		}
		l.Secrets = append(l.Secrets, found...)
	}
	for _, k := range kinds {
		if l.Objects[k], err = objectsIn(ctx, tx, `kind = ?`, k); err != nil {
			return err
		}
	}
	return nil
}

// objectsIn reads the objects for which the condition where holds, as the
// column data has them: without what is sealed, and in the form in which
// the meshi that wrote them left them.
func objectsIn(ctx context.Context, db querier, where string, args ...any) ([]*unstructured.Unstructured, error) {
	rows, err := db.QueryContext(ctx, `SELECT data FROM objects WHERE `+where+` ORDER BY namespace, name`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*unstructured.Unstructured
	for rows.Next() {
		var data sql.RawBytes
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		o := &unstructured.Unstructured{}
		if err := unmarshalObject(data, &o.Object); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// compare finds the lost ones among the keys used by the database, and
// refuses when they are more likely somewhere else than lost.
func (l *Lost) compare(database string, used []string) error {
	slices.Sort(used)
	ring := readKeyRing(l.KeyFile)
	l.NoKeyFile = errors.Is(ring.err, fs.ErrNotExist)
	needs := strings.Join(used, andKey)
	if l.onServer {
		if err := ring.lines.hidden(l.KeyFile, slices.DeleteFunc(slices.Clone(used), ring.lines.keys().has)); err != nil {
			return fmt.Errorf("the key is not lost: the key file %w, and start meshi", err)
		}
	}
	switch {
	case l.NoKeyFile && l.onServer: // what is beside it comes first
	case l.NoKeyFile:
		if err := l.checkPlace(); err != nil {
			return err
		}
	case ring.err != nil && len(used) == 0:
		return fmt.Errorf("the database holds no secret, so no key is lost. But meshi does not start with this key file: %w", advise(ring.err))
	case errors.Is(ring.err, fs.ErrPermission):
		return fmt.Errorf("the database needs the key %s, and the key file may have it: %w. %s", needs, advise(ring.err), giveRights)
	case ring.err != nil:
		if err := l.damaged(ring.lines, used); err != nil {
			return err
		}
	}
	for _, id := range used {
		if !ring.keys.has(id) {
			l.Keys = append(l.Keys, id)
		}
	}
	switch {
	case len(used) == 0:
		return nil
	case len(l.Keys) == 0 && l.onServer && len(ring.lines.madeFor(l.seals)) > 0:
		l.Forgotten = ring.lines.madeFor(l.seals)
		return nil
	case len(l.Keys) == 0:
		others := ""
		if l.onServer {
			others = ". If a meshi on another machine says so, copy the file there"
		}
		return fmt.Errorf("the key is not lost: the key file %s has every key that the database needs, the key %s. "+
			"If meshi says that it is missing, meshi reads another file: start it with this one, --database-key-file=%s%s", l.KeyFile, needs, l.KeyFile, others)
	}
	var found error
	if l.onServer {
		found = l.lookAround(ring.err != nil)
	} else {
		found = l.lookBeside(database, ring.err != nil)
	}
	if found != nil {
		return found
	}
	switch {
	case l.NoKeyFile && l.onServer:
		if err := l.checkPlace(); err != nil {
			return err
		}
		return l.checkNew()
	case l.NoKeyFile:
	case ring.err != nil:
		return fmt.Errorf("the database needs the key %s, and the key file cannot be read: %w. "+
			"Only when no copy of the key is left: move that file away, and run this command again", needs, ring.err)
	case l.onServer:
		return l.replaced(ring, used)
	case len(l.Keys) == len(used):
		return l.another(ring.keys, needs, "or put it back from its backup")
	}
	return nil
}

// another is the error for a key file with other keys than those of the database.
func (l *Lost) another(has Keys, needs, or string) error {
	return fmt.Errorf("the key file %s is not the one of this database: it has the key %s, and the database needs the key %s. "+
		"Name the right file with --database-key-file, %s. "+
		"Only when no copy of the key is left: move that file away, as another database may need it, and run this command again",
		l.KeyFile, strings.Join(has.ids(), andKey), needs, or)
}

const (
	// andKey is between two keys in a message.
	andKey = " and the key "
	// giveRights follows adviceRights where the file may have a lost key.
	giveRights = "Give the file to that user (chown, chmod 600), and run this command again: it says then whether the key is lost"
)

// damaged is the error for a key file that meshi does not read because of
// some of its lines, when others are keys that the database needs. It is nil
// when none is.
func (l *Lost) damaged(lines keyLines, used []string) error {
	have, bad := lines.search(used)
	if len(have) == 0 {
		return nil
	}
	text := fmt.Sprintf("the key file %s has the key %s, which the database needs. But meshi does not read the file as it is: %s", l.KeyFile, strings.Join(have, andKey), mend(bad))
	missing := slices.DeleteFunc(slices.Clone(used), func(id string) bool { return slices.Contains(have, id) })
	if len(missing) == 0 {
		return fmt.Errorf("the key is not lost: %s, and start meshi", text)
	}
	return fmt.Errorf("%s, and run this command again. The database needs the key %s too, which is in no line of the file: "+
		"if you do not find that one, what it has encrypted is lost, and nothing else", text, strings.Join(missing, andKey))
}

// search finds the keys ids among the lines, and the numbers of the lines
// for which meshi does not read the file.
func (ls keyLines) search(ids []string) (have []string, bad []int) {
	for i, line := range ls {
		switch {
		case line.bad != nil:
			bad = append(bad, i+1)
		case line.key != nil && slices.Contains(ids, line.key.id) && !slices.Contains(have, line.key.id):
			have = append(have, line.key.id)
		}
	}
	return have, bad
}

// mend says what to do about the lines bad of a key file. They stay in it:
// one of them may be what is left of a key.
func mend(bad []int) string {
	if len(bad) == 1 {
		return fmt.Sprintf("put # before its line %d, which is no key", bad[0])
	}
	var lines []string
	for _, n := range bad[:min(len(bad), maxProblems)] {
		lines = append(lines, strconv.Itoa(n))
	}
	more := ""
	if n := len(bad) - len(lines); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return fmt.Sprintf("put # before each of its lines %s%s, which are no keys", strings.Join(lines, ", "), more)
}

// checkPlace looks at the place of a key file that is not there. A key on a
// disk that is not mounted is not lost.
func (l *Lost) checkPlace() error {
	if err := checkDirectory(l.KeyFile, "the database's key file"); err != nil {
		return fmt.Errorf("%w%s", err, ifMounted)
	}
	if to, err := os.Readlink(l.KeyFile); err == nil {
		return deadLink("the key file "+l.KeyFile, to)
	}
	return nil
}

const ifMounted = ". If it is on a disk that is not mounted now, mount that: the key is not lost then"

func deadLink(file, to string) error {
	return fmt.Errorf("%s is a symbolic link to %s, which is not there%s. Else remove the link, and run this command again", file, to, ifMounted)
}

// maxKeyFile is the size up to which lookBeside looks into a file. A key
// takes 45 bytes in a key file.
const maxKeyFile = 64 << 10

// lookBeside is the error for a lost key that is in another file, or may be
// in one that has the key file's name and cannot be read. It looks at the
// files in the directories of the key file and of the database that are
// named after one of them, or after a key: such as a copy that somebody has
// made there. damaged says that the key file is there, and is none as it is.
func (l *Lost) lookBeside(database string, damaged bool) (maybe error) {
	keyFile, databaseName := filepath.Base(l.KeyFile), filepath.Base(database)
	named := func(name string) bool { return strings.Contains(strings.ToLower(name), "key") }
	var dirs []string
	for _, file := range []string{l.KeyFile, database} {
		if dir := filepath.Dir(file); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			l.Unread = append(l.Unread, err.Error())
		}
		for _, e := range entries {
			name, file := e.Name(), filepath.Join(dir, e.Name())
			if !named(name) && !strings.HasPrefix(name, keyFile) && !strings.HasPrefix(name, databaseName) {
				continue
			}
			st, err := e.Info()
			if err == nil && (!st.Mode().IsRegular() || st.Size() > maxKeyFile) {
				continue
			}
			var lines keyLines
			if err == nil {
				lines, err = readKeyLines(file)
			}
			if have, bad := lines.search(l.Keys); len(have) > 0 {
				return l.foundIn(file, have, bad, damaged)
			}
			unread := (*fs.PathError)(nil)
			if !errors.As(err, &unread) || errors.Is(err, fs.ErrNotExist) {
				continue
			}
			l.Unread = append(l.Unread, err.Error())
			if ours := strings.HasPrefix(name, keyFile) || strings.HasPrefix(name, databaseName) && named(name); ours && errors.Is(err, fs.ErrPermission) {
				maybe = l.maybeIn(file, err)
			}
		}
	}
	return maybe
}

// maybeIn is the error for a file that may have the lost keys, and that this user
// may not read: err says so.
func (l *Lost) maybeIn(file string, err error) error {
	return fmt.Errorf("the database needs the key %s, and the file %s may have it: %w. %s", strings.Join(l.Keys, andKey), file, advise(err), giveRights)
}

// foundIn is the error for the lost keys have, which are in file. bad are
// the lines of it for which meshi would not read it.
func (l *Lost) foundIn(file string, have []string, bad []int, damaged bool) error {
	advice := fmt.Sprintf("name it with --database-key-file, or add its key to the key file %s", l.KeyFile)
	switch {
	case l.NoKeyFile:
		place := linked(l.KeyFile)
		advice = fmt.Sprintf("put it back as %s, or name it with --database-key-file", place[len(place)-1])
	case damaged:
		advice = fmt.Sprintf("name it with --database-key-file, or move the key file %s away, which is damaged, and put it there", l.KeyFile)
	}
	if len(bad) > 0 {
		advice += fmt.Sprintf(". But meshi does not read %s as it is: %s", filepath.Base(file), mend(bad))
	}
	return fmt.Errorf("the key is not lost: the database needs the key %s, and the file %s has it: %s", strings.Join(have, andKey), file, advice)
}

// Amendment is a change of the objects of one kind that belongs to a
// ForgetKey: they say something of a Secret that is gone then.
type Amendment struct {
	// Kind is named as in Report.Kinds.
	Kind string
	// Status says that Change changes the status, and nothing else.
	Status bool
	// Manager is who changes them, for metadata.managedFields.
	Manager string
	// Change changes o, or leaves it as it is.
	Change func(o *unstructured.Unstructured) error
}

// Forgotten is what ForgetKey did.
type Forgotten struct {
	// Kept is a copy of the database as it was. With the lost key, should
	// that turn up, Restore brings everything back.
	Kept string
	// Keys are the lost keys, and Secrets is how many Secrets went with
	// them.
	Keys    []string
	Secrets int
	// KeyFile has the keys, and New is the one that was made. It is empty
	// when the file has other keys of the database, and stays as it is.
	KeyFile, New string
	// Seals is the key that seals now, for a database on a server.
	Seals string
}

// ForgetKey deletes the Secrets that nobody can open any more, since their
// key is not in opts.KeyFile, and nothing else. It refuses what Lost
// refuses. With the Secrets it changes what amendments change.
//
// All of it is one transaction: killed in between, the database is as it
// was. A copy of it from before is kept beside it. When there is no key
// file, a new one is made at the end. The other way round, a killed
// ForgetKey would leave one that opens nothing in the database; without a
// key file and without Secrets, the next start makes one.
//
// A result beside an error says that it is done, and the error what failed
// afterwards. An error alone says that no Secret has been deleted, and
// whether anything else has changed. Once it begins to change the database
// it does not end with ctx.
func (f *File) ForgetKey(ctx context.Context, opts Options, now time.Time, amendments ...Amendment) (*Forgotten, error) {
	lost, err := f.Lost(ctx, opts.KeyFile)
	if err != nil {
		return nil, err
	}
	if len(lost.Keys) == 0 {
		return nil, fmt.Errorf("the database %s holds no secret: no key of it is lost", f.name)
	}
	done := &Forgotten{Kept: f.keptName(now), Keys: lost.Keys, KeyFile: opts.KeyFile}
	if _, err := f.Backup(ctx, done.Kept, opts.KeyFile); err != nil {
		return nil, fmt.Errorf("keeping a copy of the database: %w. Nothing has changed", err)
	}
	opts.lost = lost.Keys
	s, err := f.Open(ctx, opts)
	if err != nil {
		return nil, f.unforgotten(ctx, err, lost.versions, done.Kept)
	}
	if err = ctx.Err(); err == nil {
		done.Secrets, err = s.forget(context.WithoutCancel(ctx), lost.Keys, amendments)
	}
	if err != nil {
		err = errors.Join(fmt.Errorf("deleting the secrets that the lost key has encrypted: %w", advise(err)), s.Close())
		return nil, f.unforgotten(ctx, err, lost.versions, done.Kept)
	}
	if lost.NoKeyFile {
		if done.New, err = newKeyFile(opts.KeyFile); err != nil {
			err = fmt.Errorf("making a new key file: %w. The next start of meshi makes one, once the cause is gone", advise(err))
		}
	}
	return done, errors.Join(err, s.Close())
}

// unforgotten is err with what a ForgetKey that has failed with it leaves.
// The copy kept goes when the database, which is closed again, is as it was.
// One of an older meshi may have been brought up to date by Open, which
// stays: then the copy is what that meshi still opens. err is not wrapped
// then, as an interruption by itself says that nothing has changed.
func (f *File) unforgotten(ctx context.Context, err error, was versions, kept string) error {
	now, readErr := f.versions(context.WithoutCancel(ctx))
	brought := "has brought"
	switch {
	case readErr != nil:
		brought = "may have brought"
	case now == was:
		return errors.Join(fmt.Errorf("%w. Nothing has changed", err), os.Remove(kept))
	}
	return fmt.Errorf("%v. No secret has been deleted. But this meshi %s the database up to date, and an older one does not open it any more: %s is the database from before", err, brought, kept)
}

// versions are those of the database, which nobody in this process has
// open.
func (f *File) versions(ctx context.Context) (_ versions, err error) {
	again, err := OpenFile(f.name, false)
	if err != nil {
		return versions{}, err
	}
	defer func() { err = errors.Join(err, again.Close()) }()
	db, err := again.reader(ctx)
	if err != nil {
		return versions{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return versionsIn(ctx, db)
}

// newKeyFile makes a key file, and returns the id of its key.
func newKeyFile(file string) (id string, err error) {
	if _, err := makeKeyFile(file); err != nil {
		return "", err
	}
	lines, err := readKeyLines(file)
	if err != nil {
		return "", err
	}
	return lines.keys()[0].id, nil
}

// forget deletes the Secrets that the keys ids have sealed, and returns how
// many there were.
func (s *Store) forget(ctx context.Context, ids []string, amendments []Amendment) (n int, err error) {
	err = s.write(ctx, false, func(tx *writeTx) error {
		gone, err := tx.forget(ctx, ids, amendments)
		if err != nil {
			return err
		}
		n = len(gone)
		used, err := usedKeys(ctx, tx, s.db.keyID())
		if err != nil {
			return err
		}
		return lacksKey(s.keys.file, *s.keys.Load(), used)
	})
	return n, err
}

// forget deletes the Secrets that the keys ids have sealed, and carries out the
// amendments.
func (tx *writeTx) forget(ctx context.Context, ids []string, amendments []Amendment) (gone []*record, err error) {
	s := tx.store
	for _, k := range s.kinds.sorted() {
		if !k.sealed {
			continue
		}
		for _, id := range ids {
			// Without the sealed data, which could not be opened.
			records, err := s.queryColumns(ctx, tx, k, `data, NULL`, `sealed IS NOT NULL AND `+s.db.keyID()+` = ?`, id)
			if err != nil {
				return nil, err
			}
			for _, r := range records {
				// Whatever its finalizers wait for, there is nothing left.
				if err := tx.remove(ctx, r); err != nil {
					return nil, err
				}
			}
			gone = append(gone, records...)
		}
	}
	for _, a := range amendments {
		if err := tx.amend(ctx, a); err != nil {
			return nil, err
		}
	}
	return gone, nil
}

// amend carries out one Amendment. The CRD does not check the objects
// again: one that an older meshi wrote, and that this one would refuse for
// another reason, must not keep everything from going on.
func (tx *writeTx) amend(ctx context.Context, a Amendment) error {
	k := tx.store.kinds[a.Kind]
	if k == nil {
		return fmt.Errorf("the database has no kind %s", a.Kind)
	}
	sub := ""
	if a.Status {
		sub = statusSubresource
	}
	records, err := tx.store.list(ctx, tx, k, "")
	if err != nil {
		return err
	}
	for _, r := range records {
		old := r.object.DeepCopy()
		if err := a.Change(r.object); err != nil {
			return fmt.Errorf("changing %s: %w", r, err)
		}
		if unchanged(r.object, old) {
			continue
		}
		k.writers.note(old, r.object, a.Manager, sub)
		if err := tx.update(ctx, r, noLimit); err != nil {
			return fmt.Errorf("changing %s: %w", r, err)
		}
	}
	return nil
}
