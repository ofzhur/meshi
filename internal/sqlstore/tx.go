// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// querier is what reads have in common, inside a transaction or not.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// read runs fn in a read transaction: everything fn reads is the state of
// one moment, whatever is written meanwhile.
func (s *Store) read(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return endedBy(ctx, fn(tx))
}

// endedBy is err, the error of a transaction that began with ctx, or that
// of ctx when ctx is the reason. database/sql rolls a transaction back in
// the background as soon as its context ends. What the transaction does
// after that, a commit too, fails with an error that names no reason.
func endedBy(ctx context.Context, err error) error {
	if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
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

// writeTx is one write transaction. The database has one writer, so write
// transactions run one after the other, and each takes its revisions
// (next) in that order: who has read revision n has read everything up to
// n.
type writeTx struct {
	*sql.Tx
	store *Store
	// changed are the kinds whose watches have something to read.
	changed map[string]bool
	// secretsFreed says that sealed data was replaced or deleted.
	secretsFreed bool
}

// write runs fn in a write transaction and then tells the watches. With
// dryRun nothing of it stays.
func (s *Store) write(ctx context.Context, dryRun bool, fn func(tx *writeTx) error) error {
	inner, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = inner.Rollback() }()
	tx := &writeTx{Tx: inner, store: s, changed: map[string]bool{}}
	if err := fn(tx); err != nil || dryRun {
		return endedBy(ctx, err)
	}
	if err := inner.Commit(); err != nil {
		return endedBy(ctx, err) // nothing was stored
	}
	for k := range tx.changed {
		s.changes.wake(k)
	}
	if len(tx.changed) > 0 {
		s.metrics.wrote()
	}
	if tx.secretsFreed {
		s.cleanLog(context.WithoutCancel(ctx))
	}
	return nil
}

// next is the next revision.
func (tx *writeTx) next(ctx context.Context) (rev int64, err error) {
	err = tx.QueryRowContext(ctx, `UPDATE meta SET rev = rev + 1 WHERE id = 1 RETURNING rev`).Scan(&rev)
	return rev, err
}

// exec runs a statement and returns how many rows it changed.
func (tx *writeTx) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// compact forgets the deletions before tombstonesBefore, and deletes the
// Events last written before eventsBefore. Nobody in meshi watches
// Events, so an expired one leaves no tombstone.
func (s *Store) compact(ctx context.Context, tombstonesBefore, eventsBefore time.Time) error {
	if err := s.write(ctx, false, func(tx *writeTx) error {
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
		_, err := tx.exec(ctx, `DELETE FROM tombstones WHERE rev <= (SELECT c.rev FROM compactions c WHERE c.kind = tombstones.kind)`)
		return err
	}); err != nil {
		return err
	}
	s.cleanLog(ctx) // which also keeps its file from growing for ever
	return nil
}

// compacted is the revision up to which the deletions of a kind have been
// forgotten.
func compacted(ctx context.Context, db querier, k *kind) (rev int64, err error) {
	err = db.QueryRowContext(ctx, `SELECT rev FROM compactions WHERE kind = ?`, k.id()).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return rev, err
}
