// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
)

// sqliteDialect is a database in an SQLite file. What can be done with the
// file without a Store is File's.
type sqliteDialect struct {
	log logr.Logger
	// file is the database, as Options name it until open finds it.
	file string
	// lock is nil until open takes it, unless the caller of openWith has it.
	lock *fileLock
	// begin stores what a new database begins with, in the transaction that
	// makes its tables; nil for nothing.
	begin func(ctx context.Context, tx transaction) error
	// writer has one connection, so writes run one after the other.
	// readers has several: in WAL mode they never wait for a write, nor a
	// write for them. The one exception is emptyLog, which waits a moment
	// for the reads that are running and holds the writer meanwhile.
	writer, readers *sql.DB
	// logWaits says that the write-ahead log may hold deleted Secrets, and
	// that keepLogClean has yet to empty it.
	logWaits atomic.Bool
}

var _ dialect = (*sqliteDialect)(nil)

func (d *sqliteDialect) open(ctx context.Context) (readers querier, err error) {
	file, err := databaseFile(d.file)
	if err != nil {
		return nil, err
	}
	d.file = file
	if d.lock == nil {
		if d.lock, err = lockDatabase(file); err != nil {
			return nil, err
		}
	}
	if err := checkRights(file); err != nil {
		return nil, fmt.Errorf("opening the database %s: %w", file, err)
	}
	if err := checkForeign(ctx, file); err != nil {
		return nil, fmt.Errorf("opening the database %s: %w", file, err)
	}
	if err := makePrivate(file, d.log); err != nil {
		return nil, err
	}
	if d.writer, d.readers, err = connect(file); err != nil {
		return nil, err
	}
	return d.readers, nil
}

func (d *sqliteDialect) update(ctx context.Context) error {
	steps := migrations
	if d.begin != nil {
		steps = beginningWith(steps, d.begin)
	}
	return d.catchUp(ctx, steps, objectVersion)
}

func (d *sqliteDialect) openKeys(ctx context.Context, file string) (Keys, error) {
	used, err := usedKeys(ctx, d.readers, sqliteKeyID)
	if err != nil {
		return nil, fmt.Errorf("opening the database %s: %w", d.file, err)
	}
	return openKeys(file, used, d.log)
}

func (d *sqliteDialect) background(ctx context.Context) { d.keepLogClean(ctx, emptyLogInterval) }

func (d *sqliteDialect) close() error {
	err := d.closeConnections()
	if d.lock != nil {
		err = errors.Join(err, d.lock.release())
	}
	return err
}

// closeConnections closes every connection to the database, the writer's
// last: the last one to close empties the write-ahead log into the
// database and removes it. Nothing new begins on them any more.
func (d *sqliteDialect) closeConnections() error {
	var err error
	if d.readers != nil {
		waitUnused(d.readers)
		err = d.readers.Close()
	}
	if d.writer != nil {
		waitUnused(d.writer)
		// A connection whose statement was interrupted leaves the log when it
		// closes. The driver has dropped such a one, and Ping makes another.
		// Should that fail, the next start empties the log.
		_ = d.writer.PingContext(context.Background())
		err = errors.Join(err, d.writer.Close())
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

func (d *sqliteDialect) name() string { return d.file }

// sizes has the files that are there.
func (d *sqliteDialect) sizes() map[string]int64 {
	out := map[string]int64{}
	for label, file := range map[string]string{"database": d.file, "log": d.file + "-wal"} {
		if st, err := os.Stat(file); err == nil {
			out[label] = st.Size()
		}
	}
	return out
}

// metrics has none: the files are all there is to say about.
func (*sqliteDialect) metrics() []prometheus.Collector { return nil }

// limit is none: the file is on this machine, and what waits for it ends with
// its client.
func (*sqliteDialect) limit(access) time.Duration { return 0 }

// beginRead needs no word about the state it sees: SQLite has no other than
// that of one moment.
func (d *sqliteDialect) beginRead(ctx context.Context) (snapshot, error) {
	tx, err := d.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	return sqliteRead{tx}, err
}

// sqliteRead is a read transaction.
type sqliteRead struct{ *sql.Tx }

func (tx sqliteRead) at(ctx context.Context) (moment, error) {
	rev, err := revision(ctx, tx)
	return moment{rev: rev}, err
}

// together is always true: there is one file.
func (*sqliteDialect) together() error { return nil }

// absences are none: a file is there, or meshi has to end.
func (*sqliteDialect) absences() [][2]time.Time { return nil }

func (d *sqliteDialect) beginWrite(ctx context.Context) (transaction, error) {
	tx, err := d.writer.BeginTx(ctx, nil)
	return sqliteWrite{tx}, err
}

// sqliteWrite is a write transaction on the one connection of the writer.
type sqliteWrite struct{ *sql.Tx }

func (tx sqliteWrite) next(ctx context.Context) (rev int64, err error) {
	err = tx.QueryRowContext(ctx, `UPDATE meta SET rev = rev + 1 WHERE id = 1 RETURNING rev`).Scan(&rev)
	return rev, err
}

func (tx sqliteWrite) execAll(ctx context.Context, all []statement) error {
	for _, st := range all {
		res, err := tx.ExecContext(ctx, st.query, st.args...)
		var rows int64
		if err == nil {
			rows, err = res.RowsAffected()
		}
		if err := st.ran(rows, err); err != nil {
			return err
		}
	}
	return nil
}

func (sqliteWrite) clock() time.Time { return time.Now() }

// sealsWith leaves it to the key file, which this process has for itself.
func (sqliteWrite) sealsWith() string { return "" }

func (sqliteWrite) lostAt() time.Time { return time.Time{} }

// compact has nothing to delete: the end of a write is always known.
func (sqliteWrite) compact(context.Context, time.Time) error { return nil }

func (tx sqliteWrite) commit(context.Context, map[string]bool) error { return tx.Commit() }

func (*sqliteDialect) untilCompaction() time.Duration { return compactInterval }

// resumes is false: a file that cannot be read is no matter of a short break.
func (*sqliteDialect) resumes(error) bool { return false }

// sqliteKeyID is keyID for SQLite, where sealed is a BLOB.
var sqliteKeyID = `CAST(substr(sealed, 1, ` + strconv.Itoa(keyIDSize) + `) AS TEXT)`

func (*sqliteDialect) keyID() string { return sqliteKeyID }

func (*sqliteDialect) advise(err error) error { return advise(err) }
