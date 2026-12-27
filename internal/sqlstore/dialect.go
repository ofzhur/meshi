// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"time"

	"github.com/prometheus/client_golang/prometheus"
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
	// returns runs single statements, beside the writes. What has to come after
	// all of them is read in a write transaction.
	open(ctx context.Context) (readers querier, err error)
	// update makes the tables of a new database, and brings one that an older
	// meshi has written up to date. It refuses one of a newer meshi. In the
	// tables, kinds, namespaces and names sort by their bytes: the lists
	// have that order.
	update(ctx context.Context) error
	// openKeys reads the key file, and refuses one that lacks a key which the
	// database needs. It makes the file only when the database needs none yet.
	openKeys(ctx context.Context, file string) (Keys, error)
	// background does what is to be done while the database is open, until
	// ctx ends. Where other processes write too, it wakes the watches of this
	// one for what they have written.
	background(ctx context.Context)
	// close waits for the transactions that are still being rolled back, and
	// gives up everything that open has taken, also when that has failed.
	close() error

	// name names the database in errors.
	name() string
	// sizes are the sizes of what the database consists of, in bytes, by the
	// names that the metrics have for its parts.
	sizes() map[string]int64
	// metrics are those that only this kind of database has.
	metrics() []prometheus.Collector
	// limit is how long a request may take, or 0 for as long as its client
	// waits.
	limit(a access) time.Duration
	// together fails while the connections of this process do not lead to one
	// and the same server. It asks nobody: after a read that has succeeded it
	// says whether the process is ready.
	together() error

	// beginRead begins a read transaction.
	beginRead(ctx context.Context) (snapshot, error)
	// beginWrite begins a write transaction, once the one before it has
	// ended.
	beginWrite(ctx context.Context) (transaction, error)
	// absences is Store.Absences.
	absences() [][2]time.Time
	// clean takes what writes have replaced or deleted, Secrets among it, out
	// of the places where the database keeps it for a while. What it has to
	// leave there for now, background takes out later. The writes are stored
	// also when it fails.
	clean(ctx context.Context) error
	// untilCompaction is how long to wait before the next Store.compact.
	untilCompaction() time.Duration

	// keyID is the SQL for the id of the key in the column sealed, as text.
	keyID() string

	// failure is the answer to a request that failed with err: 503 for what
	// may pass, so that clients try again, and 500 for the rest.
	failure(err error) *apierrors.StatusError
	// mayRepeat says of a write that failed with err that nothing of it is
	// stored, and that it may well succeed when it begins again.
	mayRepeat(err error) bool
	// resumes says of a watch whose read failed with err that it keeps its
	// place and reads again, for the reason passes. Otherwise the watch ends.
	resumes(err error) bool
	// advise adds to err, for which the database did not open, what the
	// person who started meshi can do about it, unless it says that already.
	advise(err error) error
}

// snapshot is a read transaction: everything it reads is the state of one
// moment, whatever is written meanwhile. Feeds and lists count on that: they
// would miss changes without a word.
type snapshot interface {
	querier
	// at is the moment.
	at(ctx context.Context) (moment, error)
	Rollback() error
}

// moment is where a snapshot is in the life of the database. Without a server,
// a database has one history: whoever puts another file in its place has ended
// meshi first, and nobody is left who knows the one before.
type moment struct {
	// rev is the newest revision.
	rev int64
	// history names what the revisions count in. The same revision in another
	// one says nothing.
	history string
	// began is the revision with which the history began. What was before it, no
	// watch can go on from.
	began int64
	// lostAt is that of Store.LostAt, and clock the time that the database's
	// server has at this moment; both are zero without a server.
	lostAt, clock time.Time
	// seals is transaction.sealsWith.
	seals string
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
	// sealsWith is the id of the key that seals what is written now, or "" for
	// the first one in the key file.
	sealsWith() string
	// lostAt is that of Store.LostAt, as this write sees it.
	lostAt() time.Time
	// compact deletes what the database keeps for itself about the writes
	// before a time.
	compact(ctx context.Context, before time.Time) error
	// commit stores everything, or nothing when it fails, except with an
	// unknownEndError: then everything may be stored, or be stored later.
	// changed are the kinds whose watches have something to read then.
	commit(ctx context.Context, changed map[string]bool) error
	Rollback() error
}
