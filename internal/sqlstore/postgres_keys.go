// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Several processes seal with one key, and each has a file of its own with a
// copy of it. So the row of meta names the key that seals (seal_key), whatever
// comes first in the files. Every write reads that with the lock of the writes,
// so there is no moment at which two processes seal with different keys.
//
// The first start stores the name together with the tables. Whoever comes later
// needs that key, and is refused without it, also when nothing is sealed yet.
//
// A new key goes to every process first, and seals only then (AddKey,
// SwitchKey). To know who has it, each process shows the ids of its keys in the
// name of its sessions (sessionName).

// keysLock is a lock that all programs of the database share, as
// firstStartLock is. A process that opens the database has it, together with
// others, while it reads which keys it needs, and SwitchKey alone while it looks
// who has the new one. So a process that starts at that moment either has a
// session already and is seen, or reads the new key.
const keysLock = firstStartLock + 1

// firstKey is the id of the key that seals in a new database: the first one in
// the key file, which a person may have brought. Otherwise it makes the file.
func (d *postgresDialect) firstKey() (string, error) {
	keys, err := openKeys(d.keys.file, nil, d.log)
	if err != nil {
		return "", err
	}
	return keys[0].id, nil
}

func (d *postgresDialect) openKeys(ctx context.Context, file string) (Keys, error) {
	needed, next, err := d.neededKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("opening the database %s: %w", d.at, err)
	}
	if file == "" {
		return nil, errors.New("the database needs a key file for its secrets, with the key " + needed[0])
	}
	keys, err := readKeys(file, d.log)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the database's key file: %w", cmp.Or(hiddenIn(file, needed), err))
	}
	lacks := slices.DeleteFunc(slices.Clone(needed), keys.has)
	switch {
	case err != nil:
		return nil, fmt.Errorf("the database has secrets under the key %s, and the key file %s does not exist: %s", strings.Join(lacks, " and the key "), file, adviceKeyFile)
	case len(lacks) > 0:
		if err := hiddenIn(file, lacks); err != nil {
			return nil, fmt.Errorf("the database's key file: %w", err)
		}
		return nil, fmt.Errorf("the database has secrets under the key %s, which is not in the key file %s: %s", strings.Join(lacks, " and the key "), file, adviceKeyLine)
	}
	if d.asItIs { // nothing looks at the file later (followKeys)
		d.session.set(keys.ids(), needed[0], next)
	}
	return keys, nil
}

const (
	adviceKeyFile = "copy the key file of another meshi on this database there, or put it back from its backup" + lostEverywhere
	// adviceKeyLine is for a file that has other keys. After an older backup of
	// the database was put back, they may be newer than that, and nowhere else.
	adviceKeyLine = "add the line of that key, from the key file of another meshi on this database or from a backup, and keep the lines that are there" + lostEverywhere
	// lostEverywhere is lostKeyAdvice for a database on a server.
	lostEverywhere = ". Only when no machine and no backup has a copy of the key: see 'meshi help database forget-key'"
)

// neededKeys are the ids of the keys that the database needs: the one that
// seals first, and then every other one that something is sealed with. next is
// the one that AddKey has added, which nothing needs yet, or "".
func (d *postgresDialect) neededKeys(ctx context.Context) (needed []string, next string, err error) {
	// READ COMMITTED: another level would see the state of before the wait.
	tx, results, err := d.begin(ctx, d.readers, `BEGIN ISOLATION LEVEL READ COMMITTED READ ONLY; `+abandonedSettings+
		`SET LOCAL lock_timeout = `+milliseconds(lockTimeout)+`; SET LOCAL statement_timeout = `+milliseconds(readLimit)+`; `+
		`SELECT pg_advisory_xact_lock_shared(`+strconv.FormatInt(keysLock, 10)+`); SELECT seal_key, next_key FROM meta WHERE id = 1`)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = tx.Rollback() }()
	var seals string
	if err := scanRow(results, &seals, &next); err != nil {
		return nil, "", err
	}
	needed, err = neededIn(ctx, tx, seals)
	return needed, next, err
}

// neededIn is neededKeys for whoever knows that the key seals does.
func neededIn(ctx context.Context, db querier, seals string) ([]string, error) {
	used, err := usedKeys(ctx, db, postgresKeyID)
	if err != nil {
		return nil, err
	}
	slices.Sort(used)
	return append([]string{seals}, slices.DeleteFunc(used, func(id string) bool { return id == seals })...), nil
}

// followKeys looks at the key file, and has the name of the sessions say which
// keys it has. m is what the database says now.
func (d *postgresDialect) followKeys(m postgresMeta) {
	d.keys.refresh(false)
	// Not only when somebody asks for a Secret: this process could not store one.
	_, _ = d.keys.find(m.sealKey)
	d.session.set(d.keys.ids(), m.sealKey, m.nextKey)
}

// sessionName is the name of this process's sessions on the server
// (application_name), for whoever looks there, and for SwitchKey:
//
//	meshi 7k2qx.3 5f0c1a2b,9d3e4f5a web1 v0.1.0
//
// The second word tells the processes apart. It ends with a number that goes up
// with each change of the name: a session that nobody has used since has an old
// one. Then come the ids of the keys in the file of the process, the one that
// seals first, the next one second, and only the number of those that find no
// place. A server keeps 63 bytes of a name, so the version is what may be cut.
type sessionName struct {
	mu      sync.Mutex
	process string
	changes int
	keys    string
	host    string
	release string
}

const (
	// nameSize is how much of a name the server keeps.
	nameSize = 63
	// shownKeys is how many ids of keys the name has.
	shownKeys = 2
	// noKeys stands in for the ids until the key file is read, and forgetsKey is
	// there for a ForgetKeyOnServer, which lacks some.
	noKeys     = "-"
	forgetsKey = "forget-key"
)

func newSessionName(release string) sessionName {
	const letters = 36
	least := int64(letters * letters * letters * letters)
	host, _ := os.Hostname()
	return sessionName{process: strconv.FormatInt(least+rand.Int64N(least*(letters-1)), letters), keys: noKeys, host: nameWord(host), release: nameWord(release)}
}

// nameWord is s as one word of a name.
func nameWord(s string) string {
	if s == "" {
		return "unknown"
	}
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._", r) {
			return r
		}
		return '_'
	}, s)
}

// set has the name show the keys listed from now on.
func (n *sessionName) set(listed []string, seals, next string) {
	var shown []string
	for _, id := range slices.Concat([]string{seals, next}, listed) {
		if slices.Contains(listed, id) && !slices.Contains(shown, id) {
			shown = append(shown, id)
		}
	}
	keys := strings.Join(shown[:min(shownKeys, len(shown))], ",")
	if more := len(shown) - shownKeys; more > 0 {
		keys += "+" + strconv.Itoa(more)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if keys != "" && keys != n.keys {
		n.keys = keys
		n.changes++
	}
}

func (n *sessionName) String() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	name := fmt.Sprintf("%s %s.%d %s %s %s", applicationName, n.process, n.changes, n.keys, n.host, n.release)
	return name[:min(nameSize, len(name))]
}

// introduce gives a session the name that the process has now.
func (d *postgresDialect) introduce(ctx context.Context, conn *pgconn.PgConn) error {
	name, mine := d.session.String(), dialerOf(conn)
	if mine.name == name {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if _, err := conn.Exec(ctx, `SET application_name = '`+name+`'`).ReadAll(); err != nil {
		return err
	}
	mine.name = name
	return nil
}

// replica is another process that has the database open.
type replica struct {
	// where names its machine for a person, and host is the name that the machine
	// has for itself, as one word.
	where, host string
	// keys are the ids of its keys that its name shows, and more says that it has
	// others.
	keys []string
	more bool
	// silent is how long the server has heard nothing of it. A process that runs
	// says something every few seconds (lookout).
	silent time.Duration
}

// replicas are all other processes of meshi that have a session now. The server
// keeps the session of one whose machine is gone until it notices that, which can
// take hours.
func (d *postgresDialect) replicas(ctx context.Context, db querier) ([]replica, error) {
	// Of the sessions of another role the server shows the name, and NULL for
	// the rest.
	rows, err := db.QueryContext(ctx, `SELECT application_name, coalesce(host(client_addr), ''),
			coalesce(extract(epoch FROM clock_timestamp() - greatest(backend_start, query_start, state_change)), 0)::bigint
		FROM pg_stat_activity
		WHERE datname = current_database() AND coalesce(backend_type, 'client backend') = 'client backend' AND split_part(application_name, ' ', 1) = '`+applicationName+`'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type sessions struct {
		replica
		changes int
	}
	found := map[string]*sessions{}
	for rows.Next() {
		var name, address string
		var silent int64
		if err := rows.Scan(&name, &address, &silent); err != nil {
			return nil, err
		}
		// Whoever has no such name is a process that shows no key.
		words := append(strings.Fields(name), make([]string, 4)...)
		process, number, _ := strings.Cut(words[1], ".")
		if process == d.session.process {
			continue
		}
		changes, _ := strconv.Atoi(number)
		shown, _, more := strings.Cut(words[2], "+")
		where := words[3]
		if address != "" {
			where = strings.TrimSpace(where + " (" + address + ")")
		}
		if where == "" {
			where = "a machine that the server does not name"
		}
		p := found[process]
		if p == nil {
			p = &sessions{changes: -1}
			p.silent = time.Duration(silent) * time.Second
			found[process] = p
		}
		p.silent = min(p.silent, time.Duration(silent)*time.Second)
		if changes > p.changes {
			p.changes, p.where, p.host, p.keys, p.more = changes, where, words[3], strings.Split(shown, ","), more
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]replica, 0, len(found))
	for _, p := range found {
		out = append(out, p.replica)
	}
	slices.SortFunc(out, func(a, b replica) int { return strings.Compare(a.where, b.where) })
	return out, nil
}

// silentAfter is how long a process says nothing before a message names that. It
// is some looks.
const silentAfter = time.Minute

// machines names those of all for which is is true.
func machines(all []replica, is func(r replica) bool) string {
	var out []string
	for _, r := range all {
		if where := r.String(); is(r) && !slices.Contains(out, where) {
			out = append(out, where)
		}
	}
	return strings.Join(out, "; ")
}

func (r replica) String() string {
	if r.silent >= silentAfter {
		return r.where + ", which the server has not heard of for " + r.silent.String()
	}
	return r.where
}

// AddKey is the first half of a change of the key, for a database on a server.
// It adds a new key to the key file of this machine. Nothing uses the key until
// SwitchKey, and before that each meshi on the database needs a copy of the
// file, which it reads while it runs. When it has been called before, without a
// SwitchKey since, it says again which key is the new one.
func (s *Store) AddKey(ctx context.Context) (*Rotation, error) { return s.addNext(ctx, "") }

// UseKey is AddKey for a key that a person has put into the key file: where
// meshi cannot write that, or something else does. It is the one with the id, and
// no other one, whatever the file has.
func (s *Store) UseKey(ctx context.Context, id string) (*Rotation, error) {
	if !isKeyID(id) {
		return nil, errNoKeyID
	}
	return s.addNext(ctx, id)
}

// errNoKeyID does not repeat what it is about: that may be a key.
var errNoKeyID = errors.New("that is no id of a key, which has 8 digits and small letters from a to f, such as 1a2b3c4d: 'meshi database check' lists those in the key file. " +
	"If it was the key itself, take another one: the history of the shell and the list of the programs that run may have it now")

func (s *Store) addNext(ctx context.Context, named string) (*Rotation, error) {
	d, ok := s.db.(*postgresDialect)
	if !ok {
		return nil, errors.New("the key of a database that one meshi has for itself changes in one step")
	}
	s.rotating.Lock()
	defer s.rotating.Unlock()
	file := s.keys.file
	line, err := newKeyLine()
	if err != nil {
		return nil, err
	}
	var seals, next string
	ctx, cancel := s.limited(ctx, accessWrite)
	defer cancel()
	// The key is in the file before the database names it. A process that is
	// killed between the two leaves a key that nobody uses, and SwitchKey says
	// later that it is not needed.
	err = s.writeWhole(ctx, false, func(tx *writeTx) error {
		meta := tx.transaction.(*postgresWrite).meta
		lines, needed, err := tx.keysHere(ctx)
		if err != nil {
			return err
		}
		seals, next = meta.sealKey, meta.nextKey
		if next == seals || len(needed) > 1 {
			left := ""
			if len(needed) > 1 {
				left = ", and there are still secrets under the key " + strings.Join(needed[1:], " and the key ")
			}
			return fmt.Errorf("the last change of the key is not finished: the key %s seals%s. Do the second step of that change once more, on any machine: it goes on where it was", seals, left)
		}
		if named != "" {
			next = named
			return tx.nextIs(ctx, d, lines.keys(), next)
		}
		if next != "" && lines.keys().has(next) {
			return nil
		}
		if next != "" {
			all, err := d.replicas(ctx, tx)
			if err != nil {
				return err
			}
			if there := machines(all, func(r replica) bool { return slices.Contains(r.keys, next) }); there != "" {
				return fmt.Errorf("a change of the key has begun already: the key file on %s has the new key %s, and %s lacks it. Copy the file from there", there, next, file)
			}
			// Nothing is sealed with it, so nothing is lost with it either.
			d.log.Info("the new key that a change of the key began with is in no key file of a running meshi; the change begins again", "key", next)
		}
		next = line.key.id
		if !lines.keys().has(next) { // it has when the write begins again
			if err := appendKey(file, lines, line); err != nil {
				return fmt.Errorf("%w. %s, and 'meshi database rotate-key --new-key=ID' begins the change with it", err, keyByHand)
			}
		}
		return tx.nextIs(ctx, d, append(lines.keys(), *line.key), next)
	})
	s.keys.refresh(true)
	if err != nil {
		if named != "" {
			return nil, fmt.Errorf("beginning a change of the key with the key %s: %w", named, err)
		}
		return nil, fmt.Errorf("adding a new key to the key file %s: %w", file, err)
	}
	d.session.set(s.keys.ids(), seals, next)
	return &Rotation{KeyFile: file, New: next}, nil
}

// keyByHand is how a person makes a key where meshi cannot write its key file.
const keyByHand = "Where a tool or a cluster provides the file, put a new key into it there, in a line of its own below the lines that are there ('openssl rand -base64 32' makes one), " +
	"and bring the file to every machine with a meshi on the database. 'meshi database check' lists its id then"

// nextIs has the database name next as the key that is to follow the one that
// seals. here are the keys in the file of this machine.
//
// The name of this session says before the end of the transaction that this
// process has the key: a second AddKey, on another machine, waits for that end,
// and would else find nobody who has it, and begin with another one.
func (tx *writeTx) nextIs(ctx context.Context, d *postgresDialect, here Keys, next string) error {
	file, seals := d.keys.file, tx.sealsWith()
	if err := (&KeyChange{KeyFile: file, Seals: seals, keys: here}).Takes(next); err != nil {
		return err
	}
	if err := settle(file); err != nil {
		return err
	}
	d.session.set(here.ids(), seals, next)
	if err := tx.transaction.(*postgresWrite).raw(func(conn *pgconn.PgConn) error { return d.introduce(ctx, conn) }); err != nil {
		return err
	}
	_, err := tx.exec(ctx, `UPDATE meta SET next_key = ? WHERE id = 1`, next)
	return err
}

// appendKey adds line to the key file, which has lines. The file keeps its owner
// and its rights: a tool or another user may have given it.
func appendKey(file string, lines keyLines, line keyLine) error {
	old, err := os.Stat(file)
	if err != nil {
		return err
	}
	return replaceKeyFileWith(file, append(slices.Clone(lines), line), func(f *os.File) error {
		// What somebody has changed since it was read must not be lost.
		if now, err := readKeyLines(file); err != nil || now.String() != lines.String() {
			return errors.Join(errors.New("somebody changes the file at this moment: try again"), err)
		}
		return keepRights(f, old)
	})
}

// settle puts the key file and its name on the disk, whoever has written it: with
// a key that a power failure takes away, what it has sealed would be lost.
func settle(file string) error {
	file, err := filepath.EvalSymlinks(file)
	if err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	// Not every file system can do that, nor may every user open the directory.
	_, _ = f.Sync(), syncDirectory(filepath.Dir(file))
	return f.Close()
}

// resealAtOnce is how many Secrets SwitchKey seals in one transaction, for
// which all other writes wait.
const resealAtOnce = 100

// SwitchKey is the second half: the key that AddKey has added seals from now on,
// for all processes at the same moment, and every Secret is sealed with it
// again. It refuses that while a process runs that does not have the key. One
// that does not run now it cannot see.
//
// It refuses it, too, for returnTime after the server ended all sessions, when a process
// that runs may not have its sessions back.
//
// Every process can open every Secret all the time, also when this one is cut
// off in the middle: then the next SwitchKey goes on where it was, and AddKey
// waits for that. The old keys stay in the files. Rotation.Unneeded has those that
// may leave them.
func (s *Store) SwitchKey(ctx context.Context) (*Rotation, error) {
	d, ok := s.db.(*postgresDialect)
	if !ok {
		return nil, errors.New("the key of a database that one meshi has for itself changes in one step")
	}
	s.rotating.Lock()
	defer s.rotating.Unlock()
	done := &Rotation{KeyFile: s.keys.file}
	first, cancel := s.limited(ctx, accessWrite)
	defer cancel()
	if err := s.writeWhole(first, false, func(tx *writeTx) (err error) {
		done.New, err = tx.switchKey(first, d)
		return err
	}); err != nil {
		return nil, fmt.Errorf("changing the key of the database: %w", err)
	}
	for more := true; more; {
		var n int
		seals := done.New
		limited, cancel := s.limited(ctx, accessWrite)
		err := s.writeWhole(limited, false, func(tx *writeTx) (err error) {
			if seals = tx.sealsWith(); seals != done.New {
				return errors.New("another key seals")
			}
			if n, err = tx.resealSome(limited, resealAtOnce); err != nil || n == resealAtOnce {
				return err
			}
			// Nothing is left under another key, and nothing can come.
			done.Unneeded, err = tx.endSwitch(limited)
			return err
		})
		cancel()
		switch {
		case seals != done.New:
			return nil, fmt.Errorf("the database was changed to the key %s, and seals with the key %s now: it has gone back to an older state, or somebody has changed the key once more meanwhile. The old keys have to stay in the key files. If %s is to be the key, try again",
				done.New, seals, done.New)
		case err != nil:
			return nil, fmt.Errorf("the database seals with the key %s now, and %s sealed with it again, but not all: %w. The old keys have to stay in the key files. Try again once the cause is gone, and it goes on from there",
				done.New, secretsAre(done.Resealed), err)
		}
		done.Resealed += n
		more = n == resealAtOnce
	}
	return done, nil
}

// endSwitch ends the change of the key, and returns the keys of the file that
// nothing needs any more. Until then the database names the new key twice, so
// that whoever comes after a SwitchKey that was cut off knows that there is
// something left to do. When somebody else has ended it meanwhile, there may be a
// next key already.
func (tx *writeTx) endSwitch(ctx context.Context) (unneeded []string, err error) {
	lines, needed, err := tx.keysHere(ctx)
	if err != nil {
		return nil, err
	}
	needed = append(needed, tx.transaction.(*postgresWrite).meta.nextKey)
	_, err = tx.exec(ctx, `UPDATE meta SET next_key = '' WHERE id = 1 AND next_key = seal_key`)
	return slices.DeleteFunc(lines.keys().ids(), func(id string) bool { return slices.Contains(needed, id) }), err
}

// secretsAre is "1 secret is" or "2 secrets are".
func secretsAre(n int) string {
	if n == 1 {
		return "1 secret is"
	}
	return strconv.Itoa(n) + " secrets are"
}

// returnTime is how long after a restart or a crash of the server, or after another
// one has taken over, SwitchKey counts on it that every meshi that runs has a session
// again. A connection may take some looks to find out that its server is gone. (A
// variable for the tests.)
var returnTime = 30 * time.Second

// switchKey has the next key seal from the next write on, and returns its id.
// When it does already, as after a SwitchKey that was cut off, that is all.
func (tx *writeTx) switchKey(ctx context.Context, d *postgresDialect) (string, error) {
	meta := tx.transaction.(*postgresWrite).meta
	lines, needed, err := tx.keysHere(ctx)
	if err != nil {
		return "", err
	}
	next := meta.nextKey
	switch {
	case next == meta.sealKey, next == "" && len(needed) > 1:
		return meta.sealKey, nil
	case next == "":
		return "", fmt.Errorf("there is no new key yet: every secret is sealed with the key %s, and no other one was added", meta.sealKey)
	case !lines.keys().has(next):
		return "", fmt.Errorf("the key file %s lacks the new key %s: copy the file from the machine where the key was added", d.keys.file, next)
	}
	if err := settle(d.keys.file); err != nil {
		return "", err
	}
	if left, err := early(ctx, tx, meta.begunAt); err != nil {
		return "", err
	} else if left > 0 {
		return "", fmt.Errorf("the new key %s cannot seal yet: the server of the database was started again, or another one has taken over, and a meshi that runs may not be connected again yet. Try again in %s",
			next, left)
	}
	if _, err := tx.exec(ctx, `SELECT pg_advisory_xact_lock(?)`, int64(keysLock)); err != nil {
		return "", err
	}
	all, err := d.replicas(ctx, tx)
	if err != nil {
		return "", err
	}
	if lack := machines(all, func(r replica) bool { return !slices.Contains(r.keys, next) }); lack != "" {
		return "", fmt.Errorf("the new key %s cannot seal yet, for not every meshi that is connected to the database has it. Copy the key file %s to these machines: %s. A meshi reads the file again within %s. Try again after that, or when the server has noticed that a meshi is gone",
			next, d.keys.file, lack, 2*lookInterval)
	}
	_, err = tx.exec(ctx, `UPDATE meta SET seal_key = next_key WHERE id = 1`)
	return next, err
}

// keysHere are the lines of the key file, and the ids of the keys that the
// database needs, the one that seals first. It refuses a file that lacks one of
// them: whoever wrote it anew would write that loss down.
func (tx *writeTx) keysHere(ctx context.Context) (lines keyLines, needed []string, err error) {
	if needed, err = neededIn(ctx, tx, tx.sealsWith()); err != nil {
		return nil, nil, err
	}
	file := tx.store.keys.file
	if lines, err = readKeyLines(file); err != nil {
		return nil, nil, err
	}
	return lines, needed, lacksKey(file, lines.keys(), needed)
}
