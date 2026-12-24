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
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/client-go/rest"

	"github.com/ofzhur/meshi/internal/inprocess"
)

// Options configure a Store. File, KeyFile and CRDs are required.
type Options struct {
	// File is the database's file. Open makes it when it is missing, but
	// not its directory.
	File string
	// KeyFile holds the keys of the Secrets (Keys). Open makes it, with
	// one new key, when it is missing and the database holds no Secret.
	KeyFile string
	// KeyFileMustExist has Open refuse a KeyFile that is missing, whatever
	// the database holds. It is for a caller who may have got the wrong
	// name: what a new key there seals, meshi's own key file does not open.
	KeyFileMustExist bool
	// CRDs are the CRD files of the kinds the store keeps, beside Secrets,
	// Events and Leases: config/crd.Bases.
	CRDs fs.FS
	// Log gets what callers must not see: the causes of failures. The
	// zero value logs nothing.
	Log logr.Logger

	// lost are the keys that the database needs and KeyFile may lack, for
	// File.ForgetKey, which deletes what they have sealed.
	lost []string
}

// Store keeps Kubernetes objects in an SQLite file. See the package's
// comment.
type Store struct {
	log   logr.Logger
	kinds kinds
	// keys are those of keyFile. RotateKey, one at a time, changes both.
	keys     atomic.Pointer[Keys]
	keyFile  string
	rotating sync.Mutex
	lock     *fileLock
	// writer has one connection, so writes run one after the other.
	// readers has several: in WAL mode they never wait for a write, nor a
	// write for them. The one exception is emptyLog, which waits a moment
	// for the reads that are running and holds the writer meanwhile.
	writer, readers *sql.DB
	server          *inprocess.Server
	changes         hub
	metrics         *storeMetrics
	// unreadable says that the last Ping failed.
	unreadable atomic.Bool
	// logWaits says that the write-ahead log may hold deleted Secrets, and
	// that keepLogClean has yet to empty it.
	logWaits atomic.Bool

	// stop ends the background work, which done waits for.
	stop   context.CancelFunc
	done   sync.WaitGroup
	closer sync.Once
}

// Open opens the database, makes it when it is missing, and brings an
// older one up to date, with a copy beside it of how it was. One process at
// a time can have a file open: the error for a second one is an ErrInUse.
func Open(ctx context.Context, opts Options) (*Store, error) { return openWith(ctx, opts, nil) }

// openWith is Open for a caller that may have the database's lock already.
// The Store releases it, also when this fails.
func openWith(ctx context.Context, opts Options, lock *fileLock) (*Store, error) {
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	s := &Store{log: opts.Log, lock: lock, server: inprocess.NewServer(opts.Log), metrics: newStoreMetrics(), stop: func() {}}
	if err := s.open(ctx, opts); err != nil {
		return nil, errors.Join(advise(err), s.Close())
	}
	background, stop := context.WithCancel(context.Background())
	s.stop = stop
	s.done.Go(func() { s.compactRegularly(background) })
	s.done.Go(func() { s.keepLogClean(background, emptyLogInterval) })
	return s, nil
}

// open does the parts of Open that Close undoes.
func (s *Store) open(ctx context.Context, opts Options) (err error) {
	if s.kinds, err = loadKinds(opts.CRDs); err != nil {
		return fmt.Errorf("the kinds of the database: %w", err)
	}
	file, err := databaseFile(opts.File)
	if err != nil {
		return err
	}
	if s.lock == nil {
		if s.lock, err = lockDatabase(file); err != nil {
			return err
		}
	}
	if err := checkRights(file); err != nil {
		return fmt.Errorf("opening the database %s: %w", file, err)
	}
	if err := checkForeign(ctx, file); err != nil {
		return fmt.Errorf("opening the database %s: %w", file, err)
	}
	if err := makePrivate(file, s.log); err != nil {
		return err
	}
	if s.writer, s.readers, err = connect(file); err != nil {
		return err
	}
	s.metrics.file = file
	// Before the update: a wrong name is no reason for one.
	if _, err := os.Stat(opts.KeyFile); opts.KeyFileMustExist && errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("there is no key file %s: name the one that meshi is started with (--database-key-file), or put it back from its backup%s", opts.KeyFile, lostKeyAdvice)
	}
	if err := s.catchUp(ctx, file, migrations, objectVersion); err != nil {
		return fmt.Errorf("opening the database %s: %w", file, err)
	}
	used, err := usedKeys(ctx, s.writer)
	if err != nil {
		return fmt.Errorf("opening the database %s: %w", file, err)
	}
	var keys Keys
	if len(opts.lost) > 0 {
		keys = readKeyRing(opts.KeyFile).keys // none where there is no such file
	} else if keys, err = openKeys(opts.KeyFile, used, s.log); err != nil {
		return err
	}
	s.keys.Store(&keys)
	if s.keyFile, err = filepath.Abs(opts.KeyFile); err != nil {
		return err
	}
	// A crash may have left deleted Secrets in the write-ahead log.
	err = s.emptyLog(ctx)
	if errors.Is(err, errLogInUse) {
		s.logWaits.Store(true) // a program that reads the database, such as a backup, is no reason not to start
		return nil
	}
	if err != nil {
		return fmt.Errorf("opening the database %s: %w", file, err)
	}
	return nil
}

// RESTConfig is a client configuration whose requests the store answers
// inside this process. fieldManager is the name noted for writes that
// name no field manager themselves.
func (s *Store) RESTConfig(fieldManager string) *rest.Config {
	return s.server.Config(&endpoint{store: s, fieldManager: fieldManager})
}

// pingTimeout bounds Ping.
const pingTimeout = 2 * time.Second

// Ping reads a little from the database, and fails when that is not
// possible. It says nothing about writes: with a full disk, reads go on.
//
// A failure counts in the metrics like that of any read, and its cause
// goes to the log here: the readiness check that asks shows it to nobody.
// It asks every few seconds, so the log has the first failure only, and a
// word when it is over.
func (s *Store) Ping(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	err := s.read(limited, func(tx *sql.Tx) error {
		_, err := revision(limited, tx)
		return err
	})
	switch {
	case err == nil:
		if s.unreadable.Swap(false) {
			s.log.Info("the database can be read again")
		}
	case ctx.Err() != nil: // who asked is gone, which says nothing about the database
	default:
		s.metrics.failed(accessRead)
		if !s.unreadable.Swap(true) {
			s.log.Error(err, "the database cannot be read; meshi is not ready until it can")
		}
	}
	return err
}

// Close ends the running requests, the watches among them, and closes the
// database. Requests that come later are refused.
func (s *Store) Close() error {
	var err error
	s.closer.Do(func() {
		s.server.Close()
		s.stop()
		s.done.Wait()
		err = s.closeConnections()
		if s.lock != nil {
			err = errors.Join(err, s.lock.release())
		}
	})
	return err
}

// closeConnections closes every connection to the database, the writer's
// last: the last one to close empties the write-ahead log into the
// database and removes it. Nothing new begins on them any more.
func (s *Store) closeConnections() error {
	var err error
	if s.readers != nil {
		waitUnused(s.readers)
		err = s.readers.Close()
	}
	if s.writer != nil {
		waitUnused(s.writer)
		// A connection whose statement was interrupted leaves the log when it
		// closes. The driver has dropped such a one, and Ping makes another.
		// Should that fail, the next start empties the log.
		_ = s.writer.PingContext(context.Background())
		err = errors.Join(err, s.writer.Close())
	}
	return err
}

// waitUnused waits until no connection of db is in use. database/sql rolls
// the transaction of a cancelled request back in the background (endedBy),
// and db.Close does not wait for that: the file would still be open when
// the lock is released.
func waitUnused(db *sql.DB) {
	for db.Stats().InUse > 0 {
		time.Sleep(time.Millisecond)
	}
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

// compactRegularly removes old deletions and Events until ctx ends.
func (s *Store) compactRegularly(ctx context.Context) {
	tick := time.NewTicker(compactInterval)
	defer tick.Stop()
	for {
		now := time.Now()
		if err := s.compact(ctx, now.Add(-tombstoneTTL), now.Add(-eventTTL)); err != nil && ctx.Err() == nil {
			s.metrics.failed(accessWrite)
			s.log.Error(err, "removing old deletions and events from the database; trying again later")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
