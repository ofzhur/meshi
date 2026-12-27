// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"k8s.io/apimachinery/pkg/util/uuid"
)

// A server can go back to an older state without a word to its clients. A
// standby that takes over may lack the last commits, a backup that is put back
// lacks more, and a copy goes its own way. Then revision 105 may be another
// state than the one that a cache has as 105.
//
// So meta names the history that its counter counts in, and where it was
// written: on which server, since when that runs, and in which table. Every
// write compares that with where it is, once it has the lock, and with what
// this process has seen before. When something does not fit, it begins a new
// history, stores nothing else with it, and starts again. The counter jumps to
// where no other branch of the database comes, and nothing from before that
// revision can be watched any more: every watch gets 410, and its client lists
// again.
//
// The lookout does the same comparison, so it takes no write to find out.
//
// Whether writes may be lost is another question. A server that has started
// again on its files looks like one that has started on a copy of them from
// some time ago. So meta also has the histories that have ended before the
// present one, each with its last revision. What a process has seen last has to
// be in there, whoever has begun the present one, or something is gone that was
// answered. A process that has just started has nothing to compare.
//
// What this cannot see is a server that was set back together with its memory,
// as a virtual machine can be: it runs since the same moment, and its log is
// the same. Only the counter tells then, and only a process that has seen a
// higher one.

const (
	// serverStart is the SQL for the moment at which the server has started, in
	// microseconds. It stays the same when one of its processes crashes and
	// the server recovers by itself. That loses only what was never answered,
	// and nobody has read that: a commit is visible once it is on the disk.
	serverStart = `(extract(epoch FROM pg_postmaster_start_time()) * 1000000)::bigint`
	// serverOrigin is the SQL for what tells the database from others with the
	// same tables: the number that a server's files get when they are made,
	// which its standbys share, the timeline, which goes up when a standby
	// takes over or a backup is recovered, and the database, which another one
	// is with a copy (TEMPLATE).
	serverOrigin = `concat_ws(' ', (SELECT system_identifier FROM pg_control_system()), left(pg_walfile_name(pg_current_wal_lsn()), 8), ` +
		`(SELECT oid FROM pg_database WHERE datname = current_database()))`
)

// readMeta and lockMeta are how all transactions and looks begin. before is what
// this process has seen until then.
//
// readMeta waits for an update of the tables before it takes the moment whose
// state it sees. The statement alone would do that the other way round, and a
// table that the update has written anew has no rows for such a moment.
func readMeta(before sight) string {
	return `LOCK TABLE meta IN ACCESS SHARE MODE; ` + metaOf(`SELECT *, tableoid::bigint AS the_table FROM meta WHERE id = 1`, before)
}

// lockMeta takes the lock of the writes.
func lockMeta(before sight) string {
	return metaOf(`SELECT *, tableoid::bigint AS the_table FROM meta WHERE id = 1 FOR UPDATE`, before)
}

// metaOf is the SQL for a postgresMeta, whose row the SQL row reads. What is not
// in the row is read after it, and so with the lock. The table is a part of the
// origin, for it is another one after a dump was put back into the same
// database.
func metaOf(row string, before sight) string {
	last, begun := before.last, before.untold.history
	return `SELECT rev, history, history_began, history_at, coalesce(lost_at, 0), schema_version, object_version, written_by, seal_key, next_key, server_start, origin, ` +
		serverStart + `, ` + serverOrigin + ` || ' ' || the_table, (extract(epoch FROM clock_timestamp()) * 1000000)::bigint, ` +
		`CASE WHEN history::text = '` + last + `' THEN rev ELSE coalesce((ended ->> '` + last + `')::bigint, 0) END, ` +
		`CASE WHEN history::text = '` + begun + `' OR ended ->> '` + begun + `' IS NOT NULL THEN 1 ELSE 0 END FROM (` + row + `) m`
}

// postgresMeta is the row of meta, and what the server says about itself.
type postgresMeta struct {
	moment
	versions
	// begunAt is when the history began, by the clock of the server then. The
	// first one, which came with the tables, has none.
	begunAt time.Time
	// writtenBy is the meshi that the versions are of.
	writtenBy string
	// sealKey is the id of the key that seals, and nextKey that of the one which
	// is to follow it, or "". They are the same while the Secrets are sealed with
	// it again (SwitchKey).
	sealKey, nextKey string
	// start and origin are those of the server that the history began on, and
	// isStart and isOrigin what they are now.
	start, origin, isStart, isOrigin string
	// holds is the revision up to which the database has the history that this
	// process was in last, or 0 when it has never had it.
	holds int64
	// begun is 1 when it has the history that this process began after a loss, and
	// did not hear the end of (sight.untold).
	begun int
	// why says why the database needs a new history, or "" when it needs none,
	// and lost that writes may be missing then (turned).
	why  string
	lost bool
}

// scanMeta reads the answer to readMeta or lockMeta.
func scanMeta(results []*pgconn.Result) (m postgresMeta, err error) {
	var begun, lost, clock int64
	err = scanRow(results, &m.rev, &m.history, &m.began, &begun, &lost, &m.tables, &m.objects, &m.writtenBy, &m.sealKey, &m.nextKey, &m.start, &m.origin, &m.isStart, &m.isOrigin, &clock, &m.holds, &m.begun)
	m.seals, m.begunAt = m.sealKey, time.UnixMicro(begun)
	if lost != 0 {
		m.lostAt = time.UnixMicro(lost)
	}
	m.clock = time.UnixMicro(clock)
	return m, err
}

// meets is what every transaction and every look does with the row of meta
// that it has read. before is what this process had seen before it asked, and
// ask asks more on the same connection. A database of another version is none
// for this process, nor is one that is not there as a whole yet.
func (d *postgresDialect) meets(before sight, results []*pgconn.Result, ask func(statement string) ([]*pgconn.Result, error)) (postgresMeta, error) {
	m, err := scanMeta(results)
	if err != nil {
		return m, err
	}
	if m.origin != m.isOrigin {
		if results, err = ask(unfinishedTables()); err != nil {
			return m, err
		}
		if err := finished(results); err != nil {
			return m, err
		}
	}
	if err := d.ours(m.versions, m.writtenBy); err != nil {
		return m, err
	}
	if d.seen.add(m.history, m.rev) {
		d.historyChanges.Inc()
		d.log.Info("the database has a new history; the watches begin again")
	}
	if m.begun == 1 {
		d.tell(before.untold)
	}
	if m.why, m.lost = m.turned(before); m.why == "" {
		d.seen.goOn(before, m)
	}
	return m, nil
}

// ours refuses a database of another version, and has the process end then.
func (d *postgresDialect) ours(have versions, writtenBy string) error {
	knows := d.knows()
	if have == knows {
		return nil
	}
	err := &otherVersionError{have: have, knows: knows, writtenBy: writtenBy}
	d.end(err)
	return err
}

// unread is err, for which the row of meta could not be read, or that the
// database is of another version, when it lacks a column for that. The columns
// that say so are in every version.
func (d *postgresDialect) unread(ctx context.Context, err error) error {
	if sqlState(err) != undefinedColumn {
		return err
	}
	have, writtenBy, unknown := d.versions(ctx, postgresPool{d.readers})
	if unknown != nil {
		return err
	}
	return cmp.Or(d.ours(have, writtenBy), err)
}

// turned says why m needs a new history, or "" when it needs none. before is
// what this process had seen before it asked for m. lost says that writes may
// be missing which were answered. A server that was only started again has
// lost none.
//
// When something is missing that this process has seen, it may be known already:
// whoever has begun the present history has noted it (lostAt).
func (m postgresMeta) turned(before sight) (why string, lost bool) {
	switch {
	case m.origin != m.isOrigin:
		return "another server has taken over, or the database is a copy, or was put back from a backup", true
	case m.rev < before.highest[m.history], m.holds < before.highest[before.last] && !m.lostAt.After(before.lostAt):
		return "the database has gone back to an older state", true
	case m.start != m.isStart:
		return "the server of the database has started again", false
	}
	return "", false
}

// historyStep is the least by which the counter jumps with a new history, and
// the most that chance adds to it. (Constants of about 17 minutes, as the
// counter is in microseconds then.)
const historyStep = 1_000_000_000

// jump is the revision that a new history begins with. It is past all that
// another branch of the database can have reached. The clock is past every one
// that has only counted writes. Two servers that go on from the same state are
// kept apart by chance. That matters although the history has an id: a
// resourceVersion that a client brings says nothing about the history it is
// from.
func (m postgresMeta) jump() int64 {
	return max(m.rev, m.clock.UnixMicro()) + historyStep + rand.Int64N(historyStep)
}

// beginHistory stores a new history, and nothing else, and ends the
// transaction. before is what this process had seen before it asked for the
// row of meta.
//
// Whoever has begun the history after a loss tells it (Options.Lost), once, and
// nobody else does. A COMMIT without an answer is no end of that: the next look or
// write sees whether it is stored (meets).
func (tx *postgresWrite) beginHistory(ctx context.Context, before sight) error {
	m := tx.meta
	history, rev := string(uuid.NewUUID()), strconv.FormatInt(m.jump(), 10)
	found, lostAt := loss{}, ``
	if m.lost {
		var err error
		if found, err = tx.lossNow(ctx, before); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("beginning a new history of the database: %w", err)
		}
		found.history, lostAt = history, `, lost_at = `+strconv.FormatInt(found.at.UnixMicro(), 10)
		tx.d.seen.finds(found)
	}
	tx.over = true
	if err := tx.finish(ctx, `UPDATE meta SET history = '`+history+`', history_began = `+rev+`, rev = `+rev+`, history_at = `+strconv.FormatInt(m.clock.UnixMicro(), 10)+
		`, ended = ended || jsonb_build_object(history::text, rev), server_start = `+m.isStart+`, origin = '`+m.isOrigin+`'`+lostAt+
		` WHERE id = 1; `+announceAll(rev)+`COMMIT`); err != nil {
		if unknown := (*noAnswerError)(nil); !errors.As(err, &unknown) {
			tx.d.seen.tells(found) // for there is no such history
		}
		return fmt.Errorf("beginning a new history of the database: %w", err)
	}
	tx.d.tell(found) // first: a leader's process ends as soon as it sees the loss
	tx.d.log.Info("began a new history of the database", "why", m.why, "writesMayBeLost", m.lost)
	tx.d.changes.wakeAll()
	return nil
}

// loss is one of writes that were answered: the history that this process has
// begun after it, its Store.LostAt, the time of the last write that is there from
// before, if the database knows of one, and why it is one. The zero value is none.
type loss struct {
	history  string
	at, last time.Time
	why      string
}

// lossNow is a loss that is found now. Writes were lost before now, but the clock
// of a server that has taken over may be behind. So its lost_at is later than
// every write that is there from before, and than what the database and this
// process knew of it.
func (tx *postgresWrite) lossNow(ctx context.Context, before sight) (loss, error) {
	least := max(tx.meta.clock.UnixMicro(), before.lostAt.UnixMicro()+1)
	results, err := tx.send(ctx, `SELECT greatest(`+strconv.FormatInt(least, 10)+`, lost_at + 1, (last + 1) * 1000000), coalesce(last, 0) `+
		`FROM meta, (SELECT max(written) AS last FROM commits) c WHERE id = 1`)
	if err != nil {
		return loss{}, err
	}
	var at, last int64
	if err := scanRow(results, &at, &last); err != nil {
		return loss{}, err
	}
	found := loss{at: time.UnixMicro(at), why: tx.meta.why}
	if last != 0 {
		found.last = time.Unix(last, 0)
	}
	return found, nil
}

// tell hands on a loss whose history the database has stored, once.
func (d *postgresDialect) tell(l loss) {
	if d.seen.tells(l) && d.lost != nil {
		d.lost(l.at, l.last, l.why)
	}
}

// sight is what a process has seen of the database until one moment.
type sight struct {
	// highest are the histories that it has met, each with the highest revision
	// that it has seen in it. There is one more after each restart of the
	// server, so they stay few.
	highest map[string]int64
	// last is the history that it was in last, and in which nothing was
	// missing, and lostAt what the database said there of lost writes.
	last   string
	lostAt time.Time
	// untold is a loss that it is about to tell: it does not know yet that the
	// database has stored the history that it began after it.
	untold loss
}

// histories is the sight that this process has now.
type histories struct {
	mu sync.Mutex
	sight
}

// add notes that a revision was seen, and says whether the history is another
// one than all before.
func (h *histories) add(history string, rev int64) (another bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.highest == nil {
		h.highest = map[string]int64{}
	}
	highest, known := h.highest[history]
	h.highest[history] = max(highest, rev)
	return !known && len(h.highest) > 1
}

// goOn notes that the process goes on in the history of m, where nothing is
// missing. before is what it had seen before it asked for m: when it has gone on
// elsewhere meanwhile, m is old.
func (h *histories) goOn(before sight, m postgresMeta) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == before.last {
		h.last, h.lostAt = m.history, m.lostAt
	}
}

// finds notes a loss that is to be told.
func (h *histories) finds(l loss) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.untold = l
}

// tells notes that a loss is told now, and says whether it was not before.
func (h *histories) tells(l loss) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if l.history == "" || h.untold.history != l.history {
		return false
	}
	h.untold = loss{}
	return true
}

// now is what was seen until now. Take it before asking the database: of two
// questions on their way the older answer may come later.
func (h *histories) now() sight {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.sight
	now.highest = maps.Clone(h.highest)
	return now
}
