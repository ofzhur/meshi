// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A key of a database on a server is lost when it is in no key file any more, of
// all the machines that had one. No program can see that: a machine that is
// switched off may have the file. So what one can see is refused, and a person
// decides the rest.
//
// What one can see is the key file here, the files beside it, and who is connected
// to the database. A process that has it open has every key that it needed at its
// start, at least in its memory, whatever has become of its file. So none may be
// there, as nobody may have a file open whose key is given up.
//
// A process that is cut off from the server is not connected, and has the key all
// the same. If it led, the Lease says so: one that stops in order hands that back.
// For as long as the Lease lasts, which a process renews that is only cut off for a
// moment, nothing is given up. After that the question names its machine.
//
// All of it is one transaction with the lock of the writes: the Secrets that go,
// what else speaks of them, and the key that seals from then on. A second
// ForgetKeyOnServer waits, and finds the lost key needed no more. The new key file
// is on the disk before the end of the transaction. When that end does not come,
// the file is left over, and has a key that the database does not know. So the file
// says for which lost key it was made, and the next one takes the key in it, rather
// than take the file for that of another database.

// LostOnServer is File.Lost for a database on a server. newKey is the id of a key
// that a person has put into the key file, to seal from then on: where meshi cannot
// make that file, say. Without one it is "".
//
// It has an error, too, while a meshi is connected to the database.
func LostOnServer(ctx context.Context, what ServerCheck, newKey string, kinds ...string) (_ *Lost, err error) {
	if newKey != "" && !isKeyID(newKey) {
		return nil, errNoKeyID
	}
	keyFile, err := filepath.Abs(what.KeyFile)
	if err != nil {
		return nil, err
	}
	d := newPostgresDialect(what.Postgres, &keyring{log: what.Log, file: keyFile}, what.Log, &hub{}, func(error) {})
	defer d.giveUp()
	d.asItIs = true
	failed := func(err error) error {
		return d.advise(fmt.Errorf("reading the database %s: %w", d.at, endedBy(ctx, err)))
	}
	if d.config, err = d.at.config(); err != nil {
		return nil, failed(err)
	}
	db, err := d.checkConnection(ctx)
	if err != nil {
		return nil, failed(err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	d.readers = db
	var standby bool
	if err := db.QueryRowContext(ctx, `SELECT pg_is_in_recovery()`).Scan(&standby); err != nil {
		return nil, failed(err)
	}
	if standby {
		return nil, failed(errors.New("this server is a standby, and takes no writes: name the one that does, or all of them with commas between"))
	}
	if err := d.update(ctx); err != nil { // which only looks at the versions
		return nil, failed(err)
	}
	tx, err := d.beginRead(ctx)
	if err != nil {
		return nil, failed(err)
	}
	defer func() { _ = tx.Rollback() }()
	l := &Lost{KeyFile: keyFile, onServer: true, named: newKey, lease: what.Lease, Objects: map[string][]*unstructured.Unstructured{}}
	if err := tx.QueryRowContext(ctx, `SELECT seal_key FROM meta WHERE id = 1`).Scan(&l.seals); err != nil {
		return nil, failed(err)
	}
	needed, err := neededIn(ctx, tx, l.seals)
	if err != nil {
		return nil, failed(err)
	}
	if err := l.compare(d.at.String(), needed); err != nil || len(l.Keys) == 0 {
		return l, err
	}
	all, err := d.replicas(ctx, tx)
	if err != nil {
		return nil, failed(err)
	}
	if err := l.heldBy(all); err != nil {
		return nil, err
	}
	left, err := l.ledBy(ctx, tx)
	if err != nil {
		return nil, failed(err)
	}
	if left > 0 {
		return nil, l.ledNow(left)
	}
	if err := l.collect(ctx, tx, postgresKeyID, kinds); err != nil {
		return nil, failed(err)
	}
	if l.NoKeyFile && len(l.Secrets) == 0 {
		return nil, fmt.Errorf("the database needs the key %s, and nothing is encrypted with it yet. So it is a new one, most likely from another machine, where this command has made it in the place of a lost one. "+
			"Copy the key file from there to %s. Only when no machine has it: make the file yourself, with a new key in it ('openssl rand -base64 32' makes one). "+
			"'meshi database check' lists its id, and 'meshi database forget-key --new-key=ID' goes on with it", strings.Join(l.Keys, andKey), l.KeyFile)
	}
	return l, nil
}

// ledBy fills in Led and LedAt from the Lease, and returns for how long that still
// lasts, by the clock of the server: until then its holder may only be cut off.
func (l *Lost) ledBy(ctx context.Context, tx querier) (left time.Duration, err error) {
	var data []byte
	var written, now int64
	switch err := tx.QueryRowContext(ctx, `SELECT data, written, extract(epoch FROM clock_timestamp())::bigint FROM objects WHERE kind = ? AND namespace = ? AND name = ?`,
		leases, l.lease.Namespace, l.lease.Name).Scan(&data, &written, &now); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, err
	}
	var lease coordinationv1.Lease
	if err := json.Unmarshal(data, &lease); err != nil {
		return 0, err
	}
	if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity == "" {
		return 0, nil
	}
	holder := *lease.Spec.HolderIdentity
	// It is the name of the machine and what tells the process from others there.
	l.Led, l.LedAt = nameWord(holder[:max(0, strings.LastIndex(holder, "_"))]), time.Unix(written, 0)
	var lasts time.Duration
	if seconds := lease.Spec.LeaseDurationSeconds; seconds != nil {
		lasts = time.Duration(*seconds) * time.Second
	}
	return max(0, lasts-(time.Duration(now-written)*time.Second).Abs()), nil
}

// ledNow is the error for a Lease that lasts for left still.
func (l *Lost) ledNow(left time.Duration) error {
	return fmt.Errorf("the key may not be lost: the database needs the key %s. The meshi on %s has led a moment ago, and it has not stopped in order since: it may only be cut off from the database. "+
		"Look into its key file, and into the older copies of that. If that machine is gone, run this command again in %s", strings.Join(l.Keys, andKey), l.Led, left)
}

// heldBy is the error for the processes that are connected to the database, and so
// have the lost keys, or may have them.
func (l *Lost) heldBy(all []replica) error {
	keys := strings.Join(l.Keys, andKey)
	all = slices.DeleteFunc(slices.Clone(all), func(r replica) bool { return slices.Contains(r.keys, forgetsKey) })
	const gone = "The server notices within two minutes that a machine is gone"
	if there := machines(all, func(r replica) bool {
		return slices.ContainsFunc(l.Keys, func(id string) bool { return slices.Contains(r.keys, id) })
	}); there != "" {
		return fmt.Errorf("the key is not lost: the database needs the key %s, and a meshi that is connected to it has that: %s. Copy its key file to %s. "+
			"If that file is gone too, only the memory of that meshi has the key, and nobody gets it out from there. But that meshi works until it stops: "+
			"get new credentials ready, stop it then, and run this command again. %s", keys, there, l.KeyFile, gone)
	}
	if there := machines(all, func(r replica) bool { return !slices.Contains(r.keys, noKeys) }); there != "" {
		return fmt.Errorf("the key may not be lost: the database needs the key %s, and this meshi, which is connected to it, has needed that to start: %s. "+
			"Look into its key file, and into the older copies of that: 'meshi database check' says there which keys the file has. If the key is not there, stop that meshi, and run this command again. %s", keys, there, gone)
	}
	if there := machines(all, func(replica) bool { return true }); there != "" {
		return fmt.Errorf("the key may not be lost: the database needs the key %s, and a meshi starts at this moment that may have it: %s. "+
			"If it starts again and again, as it lacks the key, stop its service. Then run this command again", keys, there)
	}
	return nil
}

// lookAround is lookBeside for a database on a server. It looks where a symbolic
// link leads, too: a tool may have put the key file there, and a person a copy
// beside it. And it finds a key where meshi does not read it (hidden).
func (l *Lost) lookAround(damaged bool) (maybe error) {
	var dirs, names []string
	for _, file := range linked(l.KeyFile) {
		if dir := filepath.Dir(file); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
		names = append(names, filepath.Base(file))
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			l.Unread = append(l.Unread, err.Error())
		}
		for _, e := range entries {
			name, file := e.Name(), filepath.Join(dir, e.Name())
			ours := slices.ContainsFunc(names, func(of string) bool { return strings.HasPrefix(name, of) })
			if file == l.KeyFile || !ours && !strings.Contains(strings.ToLower(name), "key") {
				continue
			}
			lines, err := readSmall(file)
			have, bad := lines.search(l.Keys)
			if len(have) > 0 {
				return l.foundIn(file, have, bad, damaged)
			}
			if err := lines.hidden(file, l.Keys); err != nil {
				return fmt.Errorf("the key is not lost: the file %w, and run this command again", err)
			}
			unread := (*fs.PathError)(nil)
			switch {
			case errors.Is(err, fs.ErrNotExist) && e.Type() == fs.ModeSymlink:
				to := linked(file)
				l.Unread = append(l.Unread, fmt.Sprintf("%s, a symbolic link to %s, which is not there", file, to[len(to)-1]))
				if ours {
					maybe = fmt.Errorf("the database needs the key %s, and %w", strings.Join(l.Keys, andKey), deadLink("the file "+file, to[len(to)-1]))
				}
			case errors.Is(err, fs.ErrNotExist): // it has gone at this moment
			case errors.As(err, &unread):
				l.Unread = append(l.Unread, err.Error())
				if ours && errors.Is(err, fs.ErrPermission) {
					maybe = l.maybeIn(file, err)
				}
			case ours && len(bad) > 0:
				l.Unread = append(l.Unread, err.Error())
			}
		}
	}
	return maybe
}

// readSmall is readKeyLines for a file that may be anything. It has no lines for
// what cannot be a key file.
func readSmall(file string) (keyLines, error) {
	st, err := os.Stat(file)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxKeyFile {
		return nil, err
	}
	return readKeyLines(file)
}

// linked is file, and where that leads as a symbolic link, one step after the
// other, also when nothing is at the end.
func linked(file string) []string {
	files := []string{file}
	for len(files) < 40 { // as many as a system follows
		to, err := os.Readlink(file)
		if err != nil {
			break
		}
		if !filepath.IsAbs(to) {
			dir := filepath.Dir(file)
			if real, err := filepath.EvalSymlinks(dir); err == nil {
				dir = real
			}
			to = filepath.Join(dir, to)
		}
		file = to
		files = append(files, file)
	}
	return files
}

// hiddenIn is what hidden says of the key file, for those of ids that it lacks.
func hiddenIn(file string, ids []string) error {
	lines, _ := readKeyLines(file) // whose error does not matter here
	return lines.hidden(file, slices.DeleteFunc(slices.Clone(ids), lines.keys().has))
}

// hidden is the error for a key among ids that file has in a line where meshi does
// not read it: behind a # or a quote, or together with another key, as when the
// line before had no end and something was added below it. A person sees the key
// there, and so it is not lost.
func (ls keyLines) hidden(file string, ids []string) error {
	left := maxKeyFile
	for i, l := range ls {
		if l.key != nil {
			continue
		}
		for text := l.text; len(text) >= keyDigits && left > 0; text, left = text[1:], left-1 {
			raw, err := base64.RawStdEncoding.DecodeString(text[:keyDigits])
			if err != nil {
				continue
			}
			if k, err := newKey(raw); err == nil && slices.Contains(ids, k.id) {
				return fmt.Errorf("%s has the key %s in its line %d, where meshi does not read it: give the key a line of its own, without #, quotes or another key in it", file, k.id, i+1)
			}
		}
	}
	return nil
}

// keyDigits is how many digits of base64 a key has, without the = at its end.
const keyDigits = (keySize*8 + 5) / 6

// checkNew says why this command could make no key file, before anything is
// deleted.
func (l *Lost) checkNew() error {
	if l.named != "" {
		return fmt.Errorf("there is no key file %s that could have the key %s", l.KeyFile, l.named)
	}
	f, err := os.CreateTemp(filepath.Dir(l.KeyFile), filepath.Base(l.KeyFile)+".*")
	if err == nil {
		err = errors.Join(f.Close(), os.Remove(f.Name()))
	}
	if err != nil {
		return fmt.Errorf("the database needs a new key file %s, and it cannot be made: %w. %s", l.KeyFile, advise(err), forgetByHand)
	}
	return nil
}

const forgetByHand = keyByHand + ", and 'meshi database forget-key --new-key=ID' goes on with it"

// replaced finds New for a key file that is there and lacks l.Keys, which are
// some or all of those that the database needs. It refuses a file that has nothing
// to do with the database.
func (l *Lost) replaced(ring keyRing, needed []string) error {
	switch {
	case l.named != "" && !ring.keys.has(l.named):
		return fmt.Errorf("the key file %s has no key %s: it has the key %s", l.KeyFile, l.named, strings.Join(ring.keys.ids(), andKey))
	case l.named != "":
		l.New = l.named
		return nil
	}
	if l.New = ring.lines.madeInstead(l.Keys); l.New != "" {
		return nil
	}
	if len(l.Keys) == len(needed) {
		return l.another(ring.keys, strings.Join(needed, andKey), "or add the line of that key to this one, from another machine with a meshi on the database or from a backup. "+
			"Keep the lines that are there: a key that was given up as lost may be among them")
	}
	if slices.Contains(l.Keys, l.seals) {
		// The last one is the newest, as AddKey puts a key below the others.
		for _, k := range ring.keys {
			if slices.Contains(needed, k.id) {
				l.New = k.id
			}
		}
	}
	return nil
}

// madeText is what a key file that ForgetKeyOnServer makes says of its key.
const madeText = "The key %s was made by 'meshi database forget-key' in place of the lost key %s."

var madeLine = regexp.MustCompile(`^# ` + strings.Replace(strings.Replace(regexp.QuoteMeta(madeText), `%s`, `(`+anID+`)`, 1), `%s`, `(`+anID+`(?:`+andKey+anID+`)*)`, 1) + `$`)

const anID = `[0-9a-f]{8}`

// madeInstead is the key that the file has in the place of all of lost, or "".
func (ls keyLines) madeInstead(lost []string) string {
	for _, k := range ls.keys() {
		made := ls.madeFor(k.id)
		if len(made) > 0 && !slices.ContainsFunc(lost, func(id string) bool { return !slices.Contains(made, id) }) {
			return k.id
		}
	}
	return ""
}

// madeFor are the lost keys in the place of which the key id was made.
func (ls keyLines) madeFor(id string) (lost []string) {
	for _, line := range ls {
		if m := madeLine.FindStringSubmatch(strings.TrimSpace(line.text)); m != nil && m[1] == id {
			lost = append(lost, strings.Split(m[2], andKey)...)
		}
	}
	return lost
}

// ForgetKeyOnServer is File.ForgetKey for a database on a server, and lost what
// LostOnServer has found there. It deletes nothing that lost does not have, and
// refuses once more what LostOnServer refuses. It keeps no copy of the database.
//
// An error alone says that nothing is known to have changed: everything is as it
// was, or, when that is what the error says, nobody knows. The next LostOnServer
// does.
func ForgetKeyOnServer(ctx context.Context, opts Options, lost *Lost, amendments ...Amendment) (_ *Forgotten, err error) {
	opts.KeyFile, opts.AsItIs, opts.KeyFileMustExist, opts.lost = lost.KeyFile, true, false, lost.Keys
	line, err := newKeyLine()
	if err != nil {
		return nil, err
	}
	s, err := Open(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("%w. Nothing has changed", err)
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	for {
		var done *Forgotten
		var early *earlyError
		// An interruption by itself must not leave the question open whether it is
		// done.
		limited, cancel := s.limited(context.WithoutCancel(ctx), accessWrite)
		err := s.writeWhole(limited, false, func(tx *writeTx) (err error) {
			done, err = tx.forgetOnServer(limited, lost, line, amendments)
			return err
		})
		cancel()
		if err == nil {
			return done, nil
		}
		if !errors.As(err, &early) {
			return nil, s.unforgotten(err, line)
		}
		s.log.Info("WARNING: the server of the database was started again, or another one has taken over: waiting until every meshi that runs is connected again", "wait", early.left.String())
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(early.left):
		}
	}
}

// unforgotten is err with what a ForgetKeyOnServer that has failed with it leaves.
func (s *Store) unforgotten(err error, line keyLine) error {
	err = fmt.Errorf("deleting the secrets that the lost key has encrypted: %w", s.db.advise(err))
	if MayBeStored(err) {
		// Not wrapped, as an interruption by itself says that nothing has changed.
		return &mayBeStoredError{fmt.Sprintf("%v. Run the command again: it says whether that is done, or goes on", err)}
	}
	if lines, readErr := readKeyLines(s.keys.file); readErr == nil && lines.keys().has(line.key.id) {
		return fmt.Errorf("%w. No secret has been deleted. The new key file %s is there already: nothing uses the key in it, and the next run of the command takes it", err, s.keys.file)
	}
	return fmt.Errorf("%w. Nothing has changed", err)
}

// mayBeStoredError is an unknownEndError in words.
type mayBeStoredError struct{ text string }

func (e *mayBeStoredError) Error() string { return e.text }

// MayBeStored says of the error of a write that nobody knows whether it was
// stored: the database did not say.
func MayBeStored(err error) bool {
	return errors.As(err, new(*unknownEndError)) || errors.As(err, new(*mayBeStoredError))
}

// earlyError says that a meshi that runs may not be connected again yet.
type earlyError struct{ left time.Duration }

func (e *earlyError) Error() string {
	return "it is too early for this: try again in " + e.left.String()
}

// early is how long to wait until every meshi that runs has a session again, or
// 0, when the present history began at begun, by the clock of the server.
//
// A restart of the server and a change to another one both begin a history, before
// any other write. A crash of one of its processes ends all sessions, too, and
// begins none (serverStart). But the server counts its statistics anew then, and
// says since when.
func early(ctx context.Context, db querier, begun time.Time) (time.Duration, error) {
	var now, counts int64
	if err := db.QueryRowContext(ctx, `SELECT (extract(epoch FROM clock_timestamp()) * 1000000)::bigint, coalesce(extract(epoch FROM stats_reset) * 1000000, 0)::bigint FROM pg_stat_bgwriter`).
		Scan(&now, &counts); err != nil {
		return 0, err
	}
	var left time.Duration
	for _, since := range []int64{begun.UnixMicro(), counts} {
		left = max(left, returnTime-(time.Duration(now-since)*time.Microsecond).Abs())
	}
	if left == 0 {
		return 0, nil
	}
	return left.Truncate(time.Second) + time.Second, nil
}

// forgetOnServer is what ForgetKeyOnServer does in its transaction. line has the
// key for a new key file.
func (tx *writeTx) forgetOnServer(ctx context.Context, lost *Lost, line keyLine, amendments []Amendment) (*Forgotten, error) {
	d, meta := tx.store.db.(*postgresDialect), tx.transaction.(*postgresWrite).meta
	if left, err := early(ctx, tx, meta.begunAt); err != nil {
		return nil, err
	} else if left > 0 {
		return nil, &earlyError{left}
	}
	// Whoever starts now has a session already and is seen, or reads the new key.
	if _, err := tx.exec(ctx, `SELECT pg_advisory_xact_lock(?)`, int64(keysLock)); err != nil {
		return nil, err
	}
	needed, err := neededIn(ctx, tx, meta.sealKey)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(needed, func(id string) bool { return slices.Contains(lost.Keys, id) }) {
		return nil, fmt.Errorf("the database does not need the key %s any more, but the key %s: somebody has run this command on another machine meanwhile. Copy the key file from there to %s",
			strings.Join(lost.Keys, andKey), strings.Join(needed, andKey), lost.KeyFile)
	}
	// What was true when the person was asked must still be.
	now := &Lost{KeyFile: lost.KeyFile, onServer: true, named: lost.named, seals: meta.sealKey, lease: lost.lease}
	if err := now.compare(d.at.String(), needed); err != nil {
		return nil, err
	}
	if lost.NoKeyFile && now.New == line.key.id { // the write begins again
		now.NoKeyFile, now.New = true, ""
	}
	slices.Sort(now.Keys)
	if !slices.Equal(now.Keys, slices.Sorted(slices.Values(lost.Keys))) || now.NoKeyFile != lost.NoKeyFile || now.New != lost.New {
		return nil, errOtherLoss
	}
	all, err := d.replicas(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := now.heldBy(all); err != nil {
		return nil, err
	}
	if left, err := now.ledBy(ctx, tx); err != nil {
		return nil, err
	} else if left > 0 {
		return nil, now.ledNow(left)
	}
	gone, err := tx.forget(ctx, lost.Keys, amendments)
	if err != nil {
		return nil, err
	}
	for _, r := range gone {
		if !slices.ContainsFunc(lost.Secrets, func(o *unstructured.Unstructured) bool { return string(o.GetUID()) == r.uid }) {
			return nil, errOtherLoss
		}
	}
	done := &Forgotten{Keys: lost.Keys, Secrets: len(gone), KeyFile: lost.KeyFile}
	seals := meta.sealKey
	switch {
	case lost.NoKeyFile:
		if err := makeInstead(lost.KeyFile, line, lost.Keys); err != nil {
			return nil, fmt.Errorf("making a new key file: %w. %s", advise(err), forgetByHand)
		}
		seals, done.New = line.key.id, line.key.id
	case lost.New != "":
		if err := settle(lost.KeyFile); err != nil {
			return nil, err
		}
		if seals = lost.New; !slices.Contains(needed, seals) {
			done.New = seals
		}
	}
	done.Seals = seals
	return done, tx.sealWith(ctx, seals)
}

var errOtherLoss = errors.New("something else is lost now than what was listed: run the command again")

// makeInstead makes the key file with the key in line, for the lost ones. When the
// write begins again, it is there already.
func makeInstead(file string, line keyLine, lost []string) error {
	var comments []string
	// What is no id comes from a damaged row, and can be anything.
	if ids := slices.DeleteFunc(slices.Clone(lost), func(id string) bool { return !isKeyID(id) }); len(ids) > 0 {
		comments = append(comments, fmt.Sprintf(madeText, line.key.id, strings.Join(ids, andKey)))
	}
	if made, err := makeKeyFileOf(file, line, comments...); made || err != nil {
		return err
	}
	if lines, err := readKeyLines(file); err != nil || !lines.keys().has(line.key.id) {
		return errors.Join(errors.New("somebody else has made it at this moment"), err)
	}
	return nil
}

// sealWith has the key with that id seal from the next write on, and checks that
// the key file has each key that is needed then. A next key stays, if the file
// has it.
func (tx *writeTx) sealWith(ctx context.Context, id string) error {
	needed, err := neededIn(ctx, tx, id)
	if err != nil {
		return err
	}
	lines, err := readKeyLines(tx.store.keys.file)
	if err != nil {
		return err
	}
	keys, next := lines.keys(), tx.transaction.(*postgresWrite).meta.nextKey
	if err := lacksKey(tx.store.keys.file, keys, needed); err != nil {
		return err
	}
	if next == id || !keys.has(next) {
		next = ""
	}
	_, err = tx.exec(ctx, `UPDATE meta SET seal_key = ?, next_key = ? WHERE id = 1`, id, next)
	return err
}
