// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	"github.com/ofzhur/meshi/internal/inprocess"
)

// Options configure a Store. File or Postgres, KeyFile and CRDs are
// required.
type Options struct {
	// File is the database's file. Open makes it when it is missing, but
	// not its directory.
	File string
	// Postgres is the database when it is not a file. It must be there, and
	// Open makes the tables in it when it is empty. Several processes may have
	// it open, with the same keys in their KeyFile.
	Postgres *Postgres
	// KeyFile holds the keys of the Secrets (Keys). Open makes it, with
	// one new key, when it is missing and the database holds no Secret. For a
	// database on PostgreSQL it does so only together with the tables, and
	// every other process needs a copy of the file.
	KeyFile string
	// KeyFileMustExist has Open refuse a KeyFile that is missing, whatever
	// the database holds. It is for a caller who may have got the wrong
	// name: what a new key there seals, meshi's own key file does not open.
	KeyFileMustExist bool
	// CRDs are the CRD files of the kinds the store keeps, beside Secrets,
	// Events and Leases: config/crd.Bases.
	CRDs fs.FS
	// First are objects that a new database begins with. Open stores them in
	// the transaction that makes the tables, so there is never a database of
	// meshi's that has yet to get them: one without them was there before. When
	// several processes open an empty one at once, it gets those of one of them.
	First []*unstructured.Unstructured
	// AsItIs is for a process that works beside the meshis on a database on
	// PostgreSQL, and only for a while: a command. Open makes and changes no
	// tables then, and fails with ErrNoTables when there are none. The Store
	// does nothing by itself: it removes nothing that is old, and hears of the
	// writes of others only as it reads.
	AsItIs bool
	// Lost, if any, hears that a database on PostgreSQL may have lost writes that
	// were answered: at is the new Store.LostAt, last the time of the last write that
	// is there from before, or the zero time when the database does not know it, and
	// why how the loss is known. Of all processes on the database only the one that
	// has noted it there is told, and once for each loss, even before Open returns.
	Lost func(at, last time.Time, why string)
	// Log gets what callers must not see: the causes of failures. The
	// zero value logs nothing.
	Log logr.Logger

	// lost are the keys that the database needs and KeyFile may lack, for
	// File.ForgetKey and ForgetKeyOnServer, which delete what they have sealed.
	lost []string
}

// Store keeps Kubernetes objects in a database. See the package's comment.
type Store struct {
	log   logr.Logger
	kinds kinds
	// keys are the keys of the Secrets. What changes them, or their file, does
	// it one at a time.
	keys     keyring
	rotating sync.Mutex
	// db is the database, and readers runs single statements on it
	// (dialect.open).
	db      dialect
	readers querier
	server  *inprocess.Server
	changes hub
	metrics *storeMetrics
	// over is Over, and end ends it.
	over context.Context
	end  context.CancelCauseFunc
	// unreadable says that the last Ping failed.
	unreadable atomic.Bool
	// watchesAway is how many watches cannot read the database at the moment
	// (outage).
	watchesAway atomic.Int32

	// stop ends the background work, which done waits for.
	stop   context.CancelFunc
	done   sync.WaitGroup
	closer sync.Once
}

// Open opens the database, makes it when it is missing, and brings an
// older one up to date, a file with a copy beside it of how it was. One
// process at a time can have a file open: the error for a second one is an
// ErrInUse.
func Open(ctx context.Context, opts Options) (*Store, error) { return openWith(ctx, opts, nil) }

// openWith is Open for a caller that may have the database's lock already.
// The Store releases it, also when this fails.
func openWith(ctx context.Context, opts Options, lock *fileLock) (*Store, error) {
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	s := &Store{log: opts.Log, server: inprocess.NewServer(opts.Log), metrics: newStoreMetrics(opts.Postgres != nil), stop: func() {}}
	s.over, s.end = context.WithCancelCause(context.Background())
	s.keys.log = opts.Log
	begin := func(ctx context.Context, tx transaction) error { return s.beginning(ctx, tx, opts.First) }
	if opts.Postgres != nil {
		s.keys.shared = true
		d := newPostgresDialect(*opts.Postgres, &s.keys, opts.Log, &s.changes, s.end)
		d.asItIs, d.lost = opts.AsItIs, opts.Lost
		if len(opts.lost) > 0 {
			d.session.keys = forgetsKey
		}
		if len(opts.First) > 0 {
			d.beginning = begin
		}
		s.db = d
	} else {
		s.db = &sqliteDialect{log: opts.Log, file: opts.File, lock: lock, begin: begin}
	}
	if err := s.open(ctx, opts); err != nil {
		return nil, errors.Join(s.db.advise(err), s.Close())
	}
	background, stop := context.WithCancel(context.Background())
	s.stop = stop
	if opts.AsItIs {
		return s, nil
	}
	s.done.Go(func() { s.compactRegularly(background) })
	s.done.Go(func() { s.db.background(background) })
	return s, nil
}

// open does the parts of Open that Close undoes.
func (s *Store) open(ctx context.Context, opts Options) (err error) {
	if s.kinds, err = loadKinds(opts.CRDs); err != nil {
		return fmt.Errorf("the kinds of the database: %w", err)
	}
	if opts.KeyFile != "" {
		if s.keys.file, err = filepath.Abs(opts.KeyFile); err != nil {
			return err
		}
	}
	if s.readers, err = s.db.open(ctx); err != nil {
		return err
	}
	s.metrics.sizes, s.metrics.own = s.db.sizes, s.db.metrics()
	// Before the update: a wrong name is no reason for one.
	if _, err := os.Stat(opts.KeyFile); opts.KeyFileMustExist && errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("there is no key file %s: name the one that meshi is started with (--database-key-file), or put it back from its backup%s", opts.KeyFile, lostKeyAdvice)
	}
	if err := s.db.update(ctx); err != nil {
		return fmt.Errorf("opening the database %s: %w", s.db.name(), err)
	}
	var keys Keys
	if len(opts.lost) > 0 {
		keys = readKeyRing(opts.KeyFile).keys // none where there is no such file
	} else if keys, err = s.db.openKeys(ctx, opts.KeyFile); err != nil {
		return err
	}
	s.keys.hold(keys)
	// A crash may have come between a write and what cleans up after it.
	if err := s.db.clean(ctx); err != nil {
		return fmt.Errorf("opening the database %s: %w", s.db.name(), err)
	}
	return nil
}

// RESTConfig is a client configuration whose requests the store answers
// inside this process. fieldManager is the name noted for writes that
// name no field manager themselves.
func (s *Store) RESTConfig(fieldManager string) *rest.Config {
	return s.server.Config(&endpoint{store: s, fieldManager: fieldManager})
}

// pingTimeout bounds Ping, and what else only asks whether the database
// answers.
const pingTimeout = 2 * time.Second

// Ping reads a little from the database, and fails when that is not
// possible. It says nothing about writes: with a full disk, reads go on. But it
// fails, too, while this process lacks the key that seals: other processes store
// Secrets then that it cannot read, and it can store none.
//
// A failure counts in the metrics like that of any read, and its cause
// goes to the log here: the readiness check that asks shows it to nobody.
// It asks every few seconds, so the log has the first failure only, and a
// word when it is over.
func (s *Store) Ping(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	err := s.read(limited, func(tx snapshot) error {
		at, err := tx.at(limited)
		if err == nil && at.seals != "" {
			_, err = s.keys.find(at.seals)
		}
		return err
	})
	if err == nil {
		err = s.db.together()
	}
	what := "the database cannot be read; meshi is not ready until it can"
	switch missing := (*missingKeyError)(nil); {
	case errors.As(err, &missing):
		what = "the key file of this meshi lacks the key that seals the secrets in the database; meshi is not ready until it is there"
	case errors.Is(err, errApart):
		what = "meshi is not ready until all of its connections to the database are to one server; it makes them anew"
	}
	switch {
	case err == nil:
		if s.unreadable.Swap(false) {
			s.log.Info("the database can be read again")
		}
	case ctx.Err() != nil: // who asked is gone, which says nothing about the database
	default:
		s.metrics.failed(accessRead)
		if !s.unreadable.Swap(true) {
			s.log.Error(err, what)
		}
	}
	return err
}

// Over is a context that ends when this process must not go on with the
// database, which refuses it from then on. Its cause says why, for who runs
// meshi. A newer meshi has taken over a database on PostgreSQL, say. The
// caller then ends the process, as when somebody stops it.
func (s *Store) Over() context.Context { return s.over }

// Shared says that other processes may have the database open too. Those of
// meshi then have to agree on which of them does what must be done once
// (AsLeader).
func (s *Store) Shared() bool {
	_, alone := s.db.(*sqliteDialect)
	return !alone
}

// Made says that Open has made the tables: the database was empty. It is not
// known for a file, where the name says it before.
func (s *Store) Made() bool {
	d, ok := s.db.(*postgresDialect)
	return ok && d.made
}

// LostAt is when the database may have lost writes the last time that were
// answered, by its own clock: when a standby has taken over, or a backup was
// put back. It is the zero time if that has never been noticed, and always for
// a file. It is later than every write that is still there from before, so it
// may be ahead of the clock now, if that of an earlier server was. Each new one
// is later than the last. Compare it with what it was, not with another clock.
//
// ago is how long ago that was by the clock of the database, at least, and
// negative while lostAt is ahead of it.
func (s *Store) LostAt(ctx context.Context) (lostAt time.Time, ago time.Duration, err error) {
	ctx, cancel := s.limited(ctx, accessRead)
	defer cancel()
	err = s.read(ctx, func(tx snapshot) error {
		at, err := tx.at(ctx)
		lostAt, ago = at.lostAt, at.clock.Sub(at.lostAt)
		return err
	})
	return lostAt, ago, err
}

// Absences are the times in which the database did not answer this process, the
// oldest first: each from the last moment at which it did, to when it did again,
// or to now while it is away. There are none for a file, and none from before
// this process. They are for whoever counts time by what is stored, as nobody
// could store anything then.
func (s *Store) Absences() [][2]time.Time { return s.db.absences() }

// Close ends the running requests, the watches among them, and closes the
// database. Requests that come later are refused.
func (s *Store) Close() error {
	var err error
	s.closer.Do(func() {
		s.server.Close()
		s.stop()
		s.done.Wait()
		err = s.db.close()
	})
	return err
}

// How long the store keeps what is gone.
const (
	compactInterval = 10 * time.Minute
	// tombstoneTTL is how long a deletion stays in the feed of the
	// watches. A watcher that was away for longer reads everything again.
	tombstoneTTL = time.Hour
	// eventTTL is how long an Event lives after its last write, as with
	// the API server's default --event-ttl.
	eventTTL = time.Hour
)

// compactRegularly removes old deletions and Events until ctx ends. It has as
// much time as a request, for other writes wait for it. Each process that has
// the database open does it.
func (s *Store) compactRegularly(ctx context.Context) {
	for {
		limited, cancel := s.limited(ctx, accessWrite)
		err := s.compact(limited, tombstoneTTL, eventTTL)
		cancel()
		if err != nil && ctx.Err() == nil {
			s.metrics.failed(accessWrite)
			s.log.Error(err, "removing old deletions and events from the database; trying again later")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.db.untilCompaction()):
		}
	}
}
