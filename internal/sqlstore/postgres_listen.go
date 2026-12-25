// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Several processes write to one database, and each has watches that are to
// hear of it soon. A write announces itself in its own transaction (NOTIFY),
// and the server passes that on to every process that listens (LISTEN), once
// the transaction is stored.
//
// An announcement only wakes the watches. What has changed they read from the
// tables, each from the revision up to which it has read. So nothing is lost
// with an announcement, and one can get lost: while there is no connection,
// or in a pooler between. That is why each process also looks at the counter
// of the revisions, every few seconds, and wakes all of its watches when it is
// not that of the look before. It keeps no account of what it has heard.

// channel is where the writes announce themselves.
const channel = "meshi"

// Times of the listener (variables for the tests).
var (
	// lookInterval is how often a process that listens looks at the counter,
	// and so how late a watch may be that nothing has woken.
	lookInterval = 5 * time.Second
	// lookAlone is the same for one that has no connection to listen on. It
	// tries to get one no more often than that either.
	lookAlone = time.Second
	// lookTimeout is how long the answer may take. After that the connection
	// is given up.
	lookTimeout = 5 * time.Second
)

// deafAfter is how many looks have to find writes that nothing has announced
// before the log says that the server announces none.
const deafAfter = 3

// announce is the statement with which a write that has brought the counter
// to rev announces itself. It names the kinds that have changed, and no
// objects: every user of the database may listen.
func announce(rev int64, changed map[string]bool) string {
	text := strconv.FormatInt(rev, 10) + " " + strings.Join(slices.Sorted(maps.Keys(changed)), ",")
	return `SELECT pg_notify('` + channel + `', '` + strings.ReplaceAll(text, `'`, `''`) + `'); `
}

// announced reads what announce has sent. ok is false for anything else that
// somebody sends there.
func announced(text string) (rev int64, kinds []string, ok bool) {
	number, list, found := strings.Cut(text, " ")
	rev, err := strconv.ParseInt(number, 10, 64)
	if !found || err != nil {
		return 0, nil, false
	}
	return rev, strings.Split(list, ","), true
}

// lookout wakes the watches of this process for what others have written.
// Only its goroutine uses it.
type lookout struct {
	d *postgresDialect
	// last is the revision that the last look found.
	last int64
	// heard is the highest revision that was announced, and at least the one
	// that the first look on this connection found.
	heard int64
	// open is a revision that the last look found and that was not announced
	// before, or 0. Its announcement may have been on the way then, and does
	// not come any more if it is not there at the next look. missed counts the
	// looks that found such writes since the last announcement.
	open   int64
	missed int
	// silent says that the log has it that nothing is announced, and lost that
	// there is no connection.
	silent, lost bool
}

// run listens until ctx ends.
func (l *lookout) run(ctx context.Context) {
	for {
		conn := l.connect(ctx)
		if conn == nil {
			return
		}
		began := time.Now()
		err := l.listen(ctx, conn)
		l.d.listening.Set(0)
		closeSoon(conn)
		if err == nil || ctx.Err() != nil {
			continue
		}
		l.lose(err)
		// The next one may fail at once too, say because nobody can read meta.
		// So they come no faster than a reader looks.
		if early := lookAlone - time.Since(began); early > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(early):
				l.lookAside(ctx)
			}
		}
	}
}

// closeSoon closes conn, and does not wait for long for a server that does not
// answer any more.
func closeSoon(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), rollbackTimeout)
	defer cancel()
	_ = conn.Close(ctx)
}

// lose notes that there is no connection to listen on. The log has it once.
func (l *lookout) lose(err error) {
	if !l.lost {
		l.lost = true
		l.d.log.Info("no connection hears of the writes of other processes; looking for them every "+lookAlone.String()+" until there is one again", "error", err.Error())
	}
}

// connect is a connection that listens. Until there is one, a reader looks.
// It is nil when ctx has ended.
func (l *lookout) connect(ctx context.Context) *pgx.Conn {
	looks := time.NewTicker(lookAlone)
	defer looks.Stop()
	for {
		type result struct {
			conn *pgx.Conn
			err  error
		}
		attempt := make(chan result, 1)
		go func() {
			conn, err := l.d.connectListening(ctx)
			attempt <- result{conn, err}
		}()
		var got result
		for waiting := true; waiting; {
			select {
			case got = <-attempt:
				waiting = false
			case <-looks.C:
				l.lookAside(ctx)
			}
		}
		switch {
		case ctx.Err() != nil:
			if got.conn != nil {
				closeSoon(got.conn)
			}
			return nil
		case got.err == nil:
			return got.conn
		}
		l.lose(got.err)
		select {
		case <-ctx.Done():
			return nil
		case <-looks.C:
			l.lookAside(ctx)
		}
	}
}

// connectListening is a connection beside the pools that hears of every write
// from now on.
func (d *postgresDialect) connectListening(ctx context.Context) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout+lookTimeout)
	defer cancel()
	conn, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.PgConn().Exec(ctx, `LISTEN `+channel).ReadAll(); err != nil {
		closeSoon(conn)
		return nil, err
	}
	return conn, nil
}

// listen wakes the watches for what conn hears, until it breaks, or is as old
// as a connection may become. The error is nil then.
func (l *lookout) listen(ctx context.Context, conn *pgx.Conn) error {
	old := time.Now().Add(connectionLifetime)
	// What was written since the last look and before conn listened, nobody has
	// announced to it. This look finds that.
	rev, err := l.look(ctx, conn)
	if err != nil {
		return err
	}
	l.heard, l.open, l.missed = rev, 0, 0
	if l.lost {
		l.lost = false
		l.d.log.Info("a connection hears of the writes of other processes again")
	}
	if !l.silent {
		l.d.listening.Set(1)
	}
	for time.Now().Before(old) {
		if err := l.hear(ctx, conn, time.Now().Add(lookInterval)); err != nil {
			return err
		}
		rev, err := l.look(ctx, conn)
		if err != nil {
			return err
		}
		l.compare(rev)
	}
	return nil
}

// hear wakes the watches for what is announced until end.
func (l *lookout) hear(ctx context.Context, conn *pgx.Conn, end time.Time) error {
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	for {
		n, err := conn.WaitForNotification(ctx)
		if n != nil {
			l.wake(n.Payload)
		}
		switch {
		case err == nil:
		case errors.Is(ctx.Err(), context.DeadlineExceeded) && !conn.IsClosed():
			return nil // it is time for a look
		default:
			return err
		}
	}
}

// wake wakes the watches for one announcement.
func (l *lookout) wake(text string) {
	rev, kinds, ok := announced(text)
	if !ok {
		l.d.changes.wakeAll()
		return
	}
	for _, kind := range kinds {
		l.d.changes.wake(kind)
	}
	l.heard, l.missed = max(l.heard, rev), 0
	if l.silent {
		l.silent = false
		l.d.listening.Set(1)
		l.d.log.Info("the database announces the writes of other processes again")
	}
}

// look asks conn for the counter, and wakes all watches when it is not that of
// the last look.
func (l *lookout) look(ctx context.Context, conn *pgx.Conn) (rev int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	results, err := conn.PgConn().Exec(ctx, `SELECT rev FROM meta WHERE id = 1`).ReadAll()
	if err != nil {
		return 0, err
	}
	if err := scanRow(results, &rev); err != nil {
		return 0, err
	}
	l.found(rev)
	return rev, nil
}

// lookAside looks with one of the readers, while there is no other connection.
// Whether that succeeds, the watches see for themselves.
func (l *lookout) lookAside(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	if rev, err := revision(ctx, postgresPool{l.d.readers}); err == nil {
		l.found(rev)
	}
}

func (l *lookout) found(rev int64) {
	if rev != l.last {
		l.d.changes.wakeAll()
	}
	l.last = rev
}

// compare finds out whether the writes up to rev, which a look has found, are
// announced at all. A pooler that gives each transaction another connection
// says yes to LISTEN, and nothing ever comes, for example.
func (l *lookout) compare(rev int64) {
	if l.open > l.heard {
		l.heard = l.open
		if l.missed++; l.missed == deafAfter && !l.silent {
			l.silent = true
			l.d.listening.Set(0)
			l.d.log.Info("the database does not announce the writes of other processes, though it was asked to; they are seen up to " + lookInterval.String() + " later. Is there a pooler between that keeps no sessions?")
		}
	}
	l.open = 0
	if rev > l.heard {
		l.open = rev
	}
}
