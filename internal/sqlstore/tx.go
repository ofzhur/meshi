// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"

	"github.com/ofzhur/meshi/internal/inprocess"
)

// querier is what reads have in common, inside a transaction or not.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// read runs fn in a read transaction: everything fn reads is the state of
// one moment, whatever is written meanwhile.
func (s *Store) read(ctx context.Context, fn func(tx snapshot) error) error {
	tx, err := s.db.beginRead(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return endedBy(ctx, fn(tx))
}

// endedBy is err, the error of a transaction that began with ctx, or that
// of ctx when ctx is the reason. database/sql rolls a transaction back in
// the background as soon as its context ends. What the transaction does
// after that, a commit too, fails with an error that names no reason. So does
// a statement that pgx did not send, as its context had ended.
func endedBy(ctx context.Context, err error) error {
	if ctx.Err() != nil && (errors.Is(err, sql.ErrTxDone) || errors.Is(err, driver.ErrBadConn)) {
		return ctx.Err()
	}
	return err
}

// revision is the newest revision of the database.
func revision(ctx context.Context, db querier) (rev int64, err error) {
	err = db.QueryRowContext(ctx, `SELECT rev FROM meta WHERE id = 1`).Scan(&rev)
	return rev, err
}

// errLost says that the object changed between the read a write is based
// on and the write.
var errLost = errors.New("the object changed meanwhile")

// unknownEndError says that a write may be stored, or not: the database did
// not say how it ended.
type unknownEndError struct{ cause error }

func (e *unknownEndError) Error() string {
	return "nobody knows whether the write was stored: " + e.cause.Error()
}

func (e *unknownEndError) Unwrap() error { return e.cause }

// limited is ctx with the time that the database gives a request. It is over a
// little before the client's own time: a client whose time is over does not
// hear any more what the store says, that a write may be stored for one.
func (s *Store) limited(ctx context.Context, a access) (context.Context, context.CancelFunc) {
	limit := s.db.limit(a)
	if limit == 0 {
		return ctx, func() {}
	}
	if end, ok := ctx.Deadline(); ok {
		left := time.Until(end)
		limit = min(limit, left-min(left/10, time.Second))
	}
	return context.WithTimeout(ctx, limit)
}

// maxRepeats is how often a write begins again after its connection to the
// database broke.
const maxRepeats = 2

// repeatPause is a little longer than the second after which an idle
// connection is asked whether it still works (postgresDialect.pool). When a
// server ends, all connections break at once, and the next attempt must not
// get another of them. (A variable for the tests.)
var repeatPause = 1200 * time.Millisecond

// whole runs fn, which is a write together with what it reads before, and
// runs it again when the database says that nothing of it was stored and that
// it may succeed. A write alone (Store.write) cannot begin again: it has
// changed the object that it stores, and is based on what was read.
func (s *Store) whole(ctx context.Context, fn func() error) error {
	for repeats := 0; ; repeats++ {
		err := fn()
		if err == nil || repeats == maxRepeats || !s.db.mayRepeat(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(repeatPause):
		}
		s.log.Info("a write begins again, as nothing of it was stored", "error", err.Error())
	}
}

// writeWhole is write for a fn that is a whole write by itself: it is based
// on nothing that was read before it.
func (s *Store) writeWhole(ctx context.Context, dryRun bool, fn func(tx *writeTx) error) error {
	return s.whole(ctx, func() error { return s.write(ctx, dryRun, fn) })
}

// writeTx is one write transaction, with what the Store does after it.
type writeTx struct {
	transaction
	store *Store
	// changed are the kinds whose watches have something to read.
	changed map[string]bool
	// secretsFreed says that sealed data was replaced or deleted.
	secretsFreed bool
	// cascade is what the removal of an owner has read ahead, and has yet to
	// write. It is nil at any other time.
	cascade *cascade
}

// write runs fn in a write transaction and then tells the watches. With
// dryRun nothing of it stays.
func (s *Store) write(ctx context.Context, dryRun bool, fn func(tx *writeTx) error) error {
	inner, err := s.db.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = inner.Rollback() }()
	tx := &writeTx{transaction: inner, store: s, changed: map[string]bool{}}
	if err := tx.requireLead(ctx); err != nil {
		return endedBy(ctx, err)
	}
	if lostAt := tx.lostAt(); !lostAt.IsZero() && inprocess.WrongSince(ctx, lostAt) {
		return inprocess.Lost()
	}
	if err := fn(tx); err != nil || dryRun {
		return endedBy(ctx, err)
	}
	err = inner.commit(ctx, tx.changed)
	var unknown *unknownEndError
	if err != nil && !errors.As(err, &unknown) {
		return endedBy(ctx, err) // nothing was stored
	}
	for k := range tx.changed {
		s.changes.wake(k)
	}
	if unknown != nil {
		return err
	}
	if len(tx.changed) > 0 {
		s.metrics.wrote()
	}
	if tx.secretsFreed {
		_ = s.db.clean(context.WithoutCancel(ctx)) // the write has succeeded in any case
	}
	return nil
}

// sealKey is the key that seals what tx writes. Where the database names it,
// this process may not have it yet (missingKeyError).
func (tx *writeTx) sealKey() (Key, error) {
	if id := tx.sealsWith(); id != "" {
		return tx.store.keys.find(id)
	}
	return (*tx.store.keys.Load())[0], nil
}

// exec runs a statement and returns how many rows it changed.
func (tx *writeTx) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// statement is one that changes rows.
type statement struct {
	query string
	args  []any
	// none is the error when it changes no row, or nil when that is all right.
	none error
}

// ran is the error of a statement that has changed so many rows, or has
// failed with err.
func (st statement) ran(rows int64, err error) error {
	if err == nil && rows == 0 {
		return st.none
	}
	return err
}

// change runs a statement, and fails with none, unless that is nil, when it
// has changed no row. In a cascade it runs later (cascade.add).
func (tx *writeTx) change(ctx context.Context, none error, query string, args ...any) error {
	st := statement{query, args, none}
	if tx.cascade != nil {
		return tx.cascade.add(ctx, tx, st)
	}
	return st.ran(tx.exec(ctx, query, args...))
}

// compact forgets the deletions that are older than tombstones, and deletes
// the Events whose last write is longer ago than events. Nobody in meshi
// watches Events, so an expired one leaves no tombstone.
func (s *Store) compact(ctx context.Context, tombstones, events time.Duration) error {
	if err := s.writeWhole(ctx, false, func(tx *writeTx) error {
		// By the clock that the rows have their time from.
		tombstonesBefore, eventsBefore := tx.clock().Add(-tombstones), tx.clock().Add(-events)
		for _, k := range s.kinds.sorted() {
			if k.expires {
				if _, err := tx.exec(ctx, `DELETE FROM objects WHERE kind = ? AND written < ?`, k.id(), eventsBefore.Unix()); err != nil {
					return err
				}
			}
		}
		if _, err := tx.exec(ctx, `
			INSERT INTO compactions (kind, rev) SELECT kind, MAX(rev) FROM tombstones WHERE deleted < ? GROUP BY kind
			ON CONFLICT (kind) DO UPDATE SET rev = excluded.rev WHERE excluded.rev > compactions.rev`, tombstonesBefore.Unix()); err != nil {
			return err
		}
		if _, err := tx.exec(ctx, `DELETE FROM tombstones WHERE rev <= (SELECT c.rev FROM compactions c WHERE c.kind = tombstones.kind)`); err != nil {
			return err
		}
		return tx.compact(ctx, tombstonesBefore)
	}); err != nil {
		return err
	}
	_ = s.db.clean(ctx) // which also keeps SQLite's log from growing for ever
	return nil
}

// compacted is the revision up to which the deletions of a kind have been
// forgotten. A new history (moment) forgets those of every kind besides.
func compacted(ctx context.Context, db querier, k *kind) (rev int64, err error) {
	err = db.QueryRowContext(ctx, `SELECT rev FROM compactions WHERE kind = ?`, k.id()).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return rev, err
}
