// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// dialect is the database of one Store: what the Store cannot say in
// statements that every database takes. sqliteDialect and postgresDialect
// are the two.
//
// The placeholders in the Store's statements are question marks. What a
// dialect hands out to run them on (querier, snapshot, transaction) takes
// them so, whatever its database has.
type dialect interface {
	// open opens the database, and refuses one that is not meshi's. What it
	// returns is for single statements: readers runs them beside the writes,
	// and writer on their connection, after the write that this process is
	// running. Another process may be writing meanwhile: what has to come after
	// its writes too is read in a write transaction.
	open(ctx context.Context) (writer, readers querier, err error)
	// update makes the tables of a new database, and brings one that an older
	// meshi has written up to date. It refuses one of a newer meshi. In the
	// tables, kinds, namespaces and names sort by their bytes: the lists
	// have that order.
	update(ctx context.Context) error
	// background does what is to be done while the database is open, until
	// ctx ends.
	background(ctx context.Context)
	// close waits for the transactions that are still being rolled back, and
	// gives up everything that open has taken, also when that has failed.
	close() error

	// name names the database in errors.
	name() string
	// sizes are the sizes of what the database consists of, in bytes, by the
	// names that the metrics have for its parts.
	sizes() map[string]int64
	// limit is how long a request may take, or 0 for as long as its client
	// waits.
	limit(a access) time.Duration

	// beginRead begins a read transaction.
	beginRead(ctx context.Context) (snapshot, error)
	// beginWrite begins a write transaction, once the one before it has
	// ended.
	beginWrite(ctx context.Context) (transaction, error)
	// clean takes what writes have replaced or deleted, Secrets among it, out
	// of the places where the database keeps it for a while. What it has to
	// leave there for now, background takes out later. The writes are stored
	// also when it fails.
	clean(ctx context.Context) error

	// keyID is the SQL for the id of the key in the column sealed, as text.
	keyID() string

	// failure is the answer to a request that failed with err: 503 for what
	// may pass, so that clients try again, and 500 for the rest.
	failure(err error) *apierrors.StatusError
	// mayRepeat says of a write that failed with err that nothing of it is
	// stored, and that it may well succeed when it begins again.
	mayRepeat(err error) bool
	// advise adds to err, for which the database did not open, what the
	// person who started meshi can do about it, unless it says that already.
	advise(err error) error
}

// snapshot is a read transaction: everything it reads is the state of one
// moment, whatever is written meanwhile. Feeds and lists count on that: they
// would miss changes without a word.
type snapshot interface {
	querier
	Rollback() error
}

// transaction is a write transaction. They run one after the other over the
// whole database: nothing changes between what one reads and what it writes,
// which requireOwners counts on, and their revisions are in the order of
// their commits. So who has read revision n has read everything up to n.
type transaction interface {
	querier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	// execAll runs statements one after the other, up to the first that fails,
	// and returns its error. A database on another machine gets them together.
	execAll(ctx context.Context, all []statement) error
	// next is the next revision.
	next(ctx context.Context) (int64, error)
	// clock is the time that the rows get which are written now.
	clock() time.Time
	// compact deletes what the database keeps for itself about the writes
	// before a time.
	compact(ctx context.Context, before time.Time) error
	// commit stores everything, or nothing when it fails, except with an
	// unknownEndError: then everything may be stored, or be stored later.
	// changed are the kinds whose watches have something to read then.
	commit(ctx context.Context, changed map[string]bool) error
	Rollback() error
}
