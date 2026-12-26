// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"k8s.io/apimachinery/pkg/util/uuid"
)

// postgresWrite is a write transaction. It has the lock on the row of meta.
type postgresWrite struct {
	*postgresTx
	d *postgresDialect
	// meta is what the lock found, and rev the newest revision.
	meta postgresMeta
	rev  int64
}

func (tx *postgresWrite) next(context.Context) (int64, error) {
	tx.rev++
	return tx.rev, nil
}

// clock is the server's: with several machines there is no other that all of
// them share.
func (tx *postgresWrite) clock() time.Time { return tx.meta.clock }

// sealsWith is what the lock has found, so it holds until the transaction ends.
func (tx *postgresWrite) sealsWith() string { return tx.meta.sealKey }

func (tx *postgresWrite) lostAt() time.Time { return tx.meta.lostAt }

// compact deletes old rows of commits, and leaves the newest of the old ones:
// so each row that is gone has a lower revision than all that are there, and
// postgresEnd.ask can tell one that is gone from one that never was. The clock
// has no say in that.
func (tx *postgresWrite) compact(ctx context.Context, before time.Time) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM commits WHERE rev < (SELECT MAX(rev) FROM commits WHERE written < ?)`, before.Unix())
	return err
}

// commit stores the revision, tells the other processes, and ends the
// transaction, in one message. The server tells them when the transaction is
// stored, and nothing when it is not.
//
// It goes on when ctx ends or the connection breaks: a COMMIT that has been
// sent may be stored, and to cancel one that waits for a standby would store
// it without. Nobody knows its end then, and commit returns an
// unknownEndError. The end is found out in the background, and the watches
// of what turns out to be stored are woken once more.
func (tx *postgresWrite) commit(ctx context.Context, changed map[string]bool) error {
	if err := ctx.Err(); err != nil {
		return err // and Rollback follows
	}
	// What the old server stores now, the new one may never get.
	if err := tx.raw(tx.d.servers.check); err != nil {
		return err
	}
	tx.over = true // for Rollback: the connection is the end's now
	end := &postgresEnd{postgresWrite: tx, mark: string(uuid.NewUUID()), changed: changed, asking: make(chan struct{}), done: make(chan error, 1)}
	tx.d.ends.Go(end.run)
	asking, enough := end.asking, (<-chan time.Time)(nil)
	for {
		var why error
		select {
		case err := <-end.done:
			return err
		case <-asking:
			asking, enough = nil, time.After(askLimit)
			continue
		case <-enough:
			why = errors.New("the database did not say in time whether it was stored")
		case <-ctx.Done():
			why = ctx.Err()
		}
		end.left.Store(true) // before the caller wakes the watches
		return &unknownEndError{why}
	}
}

// postgresEnd is a COMMIT on its way.
type postgresEnd struct {
	*postgresWrite
	// mark is the id of the row that the transaction leaves in commits.
	mark    string
	changed map[string]bool
	// asking is closed when the COMMIT got no answer.
	asking chan struct{}
	// done gets the error of the COMMIT, or nil when it is stored.
	done chan error
	// left says that nobody waits for done any more.
	left atomic.Bool
}

func (e *postgresEnd) run() {
	rev := strconv.FormatInt(e.rev, 10)
	statements := `INSERT INTO commits (id, rev, written) VALUES ('` + e.mark + `', ` + rev + `, ` + strconv.FormatInt(e.clock().Unix(), 10) + `); COMMIT`
	if e.rev != e.meta.rev {
		statements = `UPDATE meta SET rev = ` + rev + ` WHERE id = 1; ` + announce(e.rev, e.changed) + statements
	}
	err := e.finish(e.d.ending, statements)
	var broken *noAnswerError
	if errors.As(err, &broken) {
		e.d.log.Info("the database did not answer a COMMIT; asking it whether that was stored", "error", broken.Error())
		close(e.asking)
		err = e.find()
		e.d.log.Info("asked the database about the COMMIT without an answer", "stored", err == nil, "error", errorText(err))
	}
	if err == nil {
		e.d.seen.add(e.meta.history, e.rev)
	}
	e.done <- err
	if e.left.Load() {
		// The caller has woken the watches when he left. What is stored they
		// could not see then.
		for kind := range e.changed {
			e.d.changes.wake(kind)
		}
	}
}

// errorText is the text of err, or "" for none.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// noAnswerError says that a COMMIT was sent, and that its answer is
// missing, or says nothing.
type noAnswerError struct{ error }

func (e *noAnswerError) Unwrap() error { return e.error }

var errRolledBack = errors.New("the database rolled the transaction back")

// sendCommit sends statements, which end with COMMIT. Without an error the
// transaction is stored, also where the server waits for a standby. Only
// errRolledBack, and a refusal of the server that leaves the connection open,
// say that it is not.
func sendCommit(ctx context.Context, conn *pgconn.PgConn, statements string) error {
	d := dialerOf(conn)
	d.warning = ""
	results, err := conn.Exec(ctx, statements).ReadAll()
	if err != nil {
		return err
	}
	var answer string
	if n := len(results); n > 0 {
		answer = results[n-1].CommandTag.String()
	}
	switch {
	case answer == "COMMIT" && d.warning != "":
		// Somebody has cancelled the wait for a standby, say, and it may lack
		// the transaction.
		return fmt.Errorf("the answer was COMMIT with a warning: %s", d.warning)
	case answer == "COMMIT":
		return nil
	case answer == "ROLLBACK":
		return errRolledBack
	}
	// Whatever says that is no server that one can believe.
	return fmt.Errorf("the answer was %q", answer)
}

// finish sends statements, which end with COMMIT, and gives the connection
// back; the caller has set over. The server must not end a COMMIT that waits
// for a standby, so it gets no limit, and at the one that is here the
// connection is given up without a word. A noAnswerError says that nobody
// knows whether it was stored. After any other error nothing was.
func (tx *postgresTx) finish(ctx context.Context, statements string) error {
	ctx, cancel := context.WithTimeout(ctx, commitLimit)
	defer cancel()
	defer func() { _ = tx.conn.Close() }()
	err := tx.raw(func(conn *pgconn.PgConn) error {
		d := dialerOf(conn)
		d.committing.Store(true)
		err := sendCommit(ctx, conn, `SET LOCAL statement_timeout = 0; `+statements)
		if !conn.IsClosed() {
			d.committing.Store(false)
		}
		return err
	})
	var refused *pgconn.PgError
	switch {
	case err == nil || errors.Is(err, errRolledBack):
		return err
	case errors.As(err, &refused) && !fatal(refused):
		_ = tx.rollback()
		return err
	}
	tx.drop()
	return &noAnswerError{err}
}

// find asks the server how the transaction ended, until it knows or close
// has no more patience. It returns nil when it is stored, an abortedError
// when not.
func (e *postgresEnd) find() error {
	for pause := 100 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		err := e.ask()
		var unknown *unknownEndError
		var aborted *abortedError
		if err == nil || errors.As(err, &aborted) || errors.As(err, &unknown) {
			return err
		}
		select {
		case <-e.d.ending.Done():
			return &unknownEndError{err}
		case <-time.After(pause):
		}
	}
}

// ask asks once, on a connection of its own: the pool of the writer may be
// waited for by others. The lock on the row of meta comes first. When it is
// there, the transaction has ended, and nothing of it is on its way any more.
// The next statement sees what it has stored.
//
// The transaction's row in commits is stored with all the rest or not at all,
// whatever became of the server. Neither the revision says that nor the
// server's number for the transaction (pg_xact_status): when a server crashes
// before the COMMIT is on its disk, both go to the next write, and that one
// may be there first. After a standby took over without the last writes, or a
// backup was put back, the row is not there either, also when meta names another
// history by then. The connection is a new one, and so it is to the server that
// everything here goes to from now on (servers). Only when that server has never
// had the history of the write does it say nothing: the address of the database
// may have gone back to an older server for a moment.
//
// That the row is there is not enough. A server that waits for a standby keeps
// a transaction for itself, and shows it, when the wait is broken off: it
// starts again, or somebody ends the session or cancels the COMMIT. If the
// standby takes over, the write is gone. So ask ends with a COMMIT of its own,
// and only the answer to that counts. The lock has made ask a transaction that
// waits as every write does, and it is behind the other one in the write-ahead
// log: a standby that has this one has that one too. It changes nothing, so
// meshi may cancel it.
func (e *postgresEnd) ask() error {
	ctx, cancel := context.WithTimeout(e.d.ending, connectTimeout+lockTimeout)
	defer cancel()
	conn, err := e.d.connect(ctx, usedToAsk)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	results, err := conn.PgConn().Exec(ctx, `BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE; `+abandonedSettings+
		`SET LOCAL lock_timeout = `+milliseconds(lockTimeout)+`; SELECT 1 FROM meta WHERE id = 1 FOR UPDATE; `+
		`SELECT CASE WHEN EXISTS (SELECT 1 FROM commits WHERE id = '`+e.mark+`') THEN 'stored' `+
		`WHEN history::text <> '`+e.meta.history+`' AND ended ->> '`+e.meta.history+`' IS NULL THEN 'elsewhere' `+
		`WHEN (SELECT MIN(rev) FROM commits) > `+strconv.FormatInt(e.rev, 10)+` THEN 'forgotten' ELSE 'not stored' END FROM meta WHERE id = 1`).ReadAll()
	if err != nil {
		return err
	}
	var end string
	if err := scanRow(results, &end); err != nil {
		return err
	}
	switch end {
	case "stored":
		return sendCommit(ctx, conn.PgConn(), `COMMIT`)
	case "not stored":
		return &abortedError{}
	case "elsewhere":
		return &unknownEndError{errors.New("the database that is there now has never had the history that the write was made in")}
	}
	return &unknownEndError{errors.New("the database keeps nothing any more about the writes of that time")}
}

// abortedError says that a write is not stored whose COMMIT got no answer.
type abortedError struct{}

func (*abortedError) Error() string {
	return "the connection to the database broke, and the write was not stored"
}
