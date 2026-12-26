// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// The write-ahead log keeps older states of the pages that changed, and
// with them Secrets that were replaced or deleted: secure_delete cleans
// the database's own pages only. So the log is emptied after every write
// that freed sealed data. That has to wait for the reads that are running,
// meshi's own and those of other programs, and all writes wait with it.
const (
	// emptyLogWait is how long one attempt waits. Most of meshi's reads
	// take less; a shell with an open transaction takes any time.
	emptyLogWait = 100 * time.Millisecond
	// emptyLogInterval is the time between the attempts of keepLogClean.
	emptyLogInterval = time.Second
	// emptyLogPatience is how many attempts in a row may fail before the
	// log says so.
	emptyLogPatience = 10
)

// errLogInUse says that a read kept the log from being emptied.
var errLogInUse = errors.New("a read of the database was still running")

// emptyLog copies the write-ahead log into the database and cuts it to
// nothing. It fails with errLogInUse when a read goes on for longer than
// emptyLogWait.
func (d *sqliteDialect) emptyLog(ctx context.Context) (err error) {
	conn, err := d.writer.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	var usual int64
	if err := conn.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&usual); err != nil {
		return err
	}
	// The connection is the one of all writes, which wait longer for
	// another program. It gets its own time back also when ctx has ended.
	defer func() { err = errors.Join(err, setBusyTimeout(context.WithoutCancel(ctx), conn, usual)) }()
	if err := setBusyTimeout(ctx, conn, emptyLogWait.Milliseconds()); err != nil {
		return err
	}
	var busy, pages, copied int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &pages, &copied); err != nil {
		return err
	}
	if busy != 0 {
		return errLogInUse
	}
	return nil
}

func setBusyTimeout(ctx context.Context, conn *sql.Conn, milliseconds int64) error {
	_, err := conn.ExecContext(ctx, `PRAGMA busy_timeout = `+strconv.FormatInt(milliseconds, 10))
	return err
}

// clean empties the log. When that fails it leaves the log to keepLogClean.
// As long as that has not succeeded either, it does not try at all: every
// write would wait for the same read. A program that reads the database,
// such as a backup, is no error: it is no reason not to start.
func (d *sqliteDialect) clean(ctx context.Context) error {
	if d.logWaits.Load() {
		return nil
	}
	err := d.emptyLog(ctx)
	if err != nil {
		d.logWaits.Store(true) // keepLogClean reports an error that stays
	}
	if errors.Is(err, errLogInUse) {
		return nil
	}
	return err
}

// keepLogClean empties the log that a write had to leave. It tries at
// every interval until it succeeds, and ends with ctx.
func (d *sqliteDialect) keepLogClean(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	failed := 0 // attempts in a row
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		// Before the attempt: it includes every write that found logWaits
		// set, and a later one tries by itself.
		if !d.logWaits.Swap(false) {
			failed = 0
			continue
		}
		err := d.emptyLog(ctx)
		if err == nil || ctx.Err() != nil {
			failed = 0
			continue
		}
		d.logWaits.Store(true)
		if failed++; failed == emptyLogPatience {
			d.log.Error(err, "deleted secrets are still in the database's write-ahead log, for example because another program reads the database; "+
				"trying again until they are gone")
		}
	}
}
