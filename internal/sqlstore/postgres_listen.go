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
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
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
// of the revisions and the history it counts in, every few seconds, and wakes
// all of its watches when they are not those of the look before. It keeps no
// account of what it has heard.
//
// A look also does what nothing else would do in a process that writes nothing:
// it finds that the database needs a new history (postgresMeta.turned), that a
// newer meshi has taken it over, that the connections of the process lead to
// different servers, that the key file has changed (followKeys), and that the
// database is away (absences).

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

// everyKind stands for all kinds in an announcement.
const everyKind = "*"

// announceAll is announce for a new history, which begins with rev.
func announceAll(rev string) string {
	return `SELECT pg_notify('` + channel + `', '` + rev + ` ` + everyKind + `'); `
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
	// last is what the last look found.
	last moment
	// heard is the highest revision that was announced, and at least the one
	// that the first look on this connection found.
	heard int64
	// open is a revision that the last look found and that was not announced
	// before, or 0. Its announcement may have been on the way then, and does
	// not come any more if it is not there at the next look. missed counts the
	// looks that found such writes since the last announcement.
	open   int64
	missed int
	// silent says that the log has it that nothing is announced, lost that
	// there is no connection, and stuck that no new history can be stored.
	silent, lost, stuck bool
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
		l.d.servers.closed(usedToListen)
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
	conn, err := d.connect(ctx, usedToListen)
	if err != nil {
		return nil, err
	}
	if _, err := conn.PgConn().Exec(ctx, `LISTEN `+channel).ReadAll(); err != nil {
		d.servers.closed(usedToListen)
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
	if err := l.look(ctx, conn.PgConn()); err != nil {
		return err
	}
	l.heard, l.open, l.missed = l.last.rev, 0, 0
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
		history := l.last.history
		if err := l.look(ctx, conn.PgConn()); err != nil {
			return err
		}
		if l.last.history != history {
			l.heard, l.open = l.last.rev, 0 // the revisions of before say nothing here
		}
		l.compare(l.last.rev)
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
		if kind == everyKind {
			l.d.changes.wakeAll()
			continue
		}
		l.d.changes.wake(kind)
	}
	l.heard, l.missed = max(l.heard, rev), 0
	if l.silent {
		l.silent = false
		l.d.listening.Set(1)
		l.d.log.Info("the database announces the writes of other processes again")
	}
}

// look reads the row of meta on conn, and wakes all watches when the database
// is not where the last look has found it.
func (l *lookout) look(ctx context.Context, conn *pgconn.PgConn) (err error) {
	defer func() { l.looked(ctx, err) }()
	if err := l.d.servers.check(conn); err != nil {
		return err
	}
	before := l.d.seen.now()
	limited, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	ask := func(statement string) ([]*pgconn.Result, error) { return conn.Exec(limited, statement).ReadAll() }
	results, err := ask(readMeta(before.last))
	if err != nil {
		return l.d.unread(limited, err)
	}
	m, err := l.d.meets(before, results, ask)
	if err != nil {
		return err
	}
	l.d.followKeys(m)
	if err := l.d.introduce(limited, conn); err != nil {
		return err
	}
	if m.rev != l.last.rev || m.history != l.last.history {
		l.d.changes.wakeAll()
	}
	l.last = m.moment
	l.settle(ctx, m.why != "")
	return nil
}

// lookAside looks with one of the readers, while there is no other connection.
// Whether that succeeds, the watches see for themselves.
func (l *lookout) lookAside(ctx context.Context) {
	limited, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	conn, err := l.d.readers.Conn(limited)
	if err != nil {
		l.looked(ctx, err)
		return
	}
	defer func() { _ = conn.Close() }()
	_ = conn.Raw(func(c any) error { return l.look(ctx, c.(*stdlib.Conn).Conn().PgConn()) })
}

// looked notes how a look has ended.
func (l *lookout) looked(ctx context.Context, err error) {
	if ctx.Err() == nil { // else this process ends
		l.d.gone.looked(err == nil, time.Now())
	}
}

// absences are the times in which no look had an answer (Store.Absences).
type absences struct {
	mu sync.Mutex
	// answered is when the last look had one, and away says that there was one
	// since that had none.
	answered time.Time
	away     bool
	// ended are those that are over. What is in it does not change any more.
	ended [][2]time.Time
}

// keptAbsences is how many of them are kept, which is more than an hour of a
// database that comes and goes with every look.
const keptAbsences = 1000

func (a *absences) looked(ok bool, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ok && a.away {
		a.ended = append(a.ended[max(0, len(a.ended)+1-keptAbsences):], [2]time.Time{a.answered, now})
	}
	if a.away = !ok; ok {
		a.answered = now
	}
}

func (a *absences) all(now time.Time) [][2]time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	ended := slices.Clip(a.ended)
	if a.away {
		return append(ended, [2]time.Time{a.answered, now})
	}
	return ended
}

func (d *postgresDialect) absences() [][2]time.Time { return d.gone.all(time.Now()) }

// settle has a new history stored, if one is due: a write does that before
// anything else, so it takes one that has nothing else. Otherwise it only
// replaces a connection of the writer that leads to another server than the
// others do, and that nobody has used since.
func (l *lookout) settle(ctx context.Context, due bool) {
	limited, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	if !due {
		if l.d.servers.left(usedToWrite) {
			_ = l.d.writer.PingContext(limited)
		}
		return
	}
	tx, err := l.d.beginWrite(limited)
	if err == nil {
		l.stuck = false
		_ = tx.Rollback()
		return
	}
	if !l.stuck && ctx.Err() == nil {
		l.stuck = true
		l.d.log.Error(err, "the database needs a new history, which cannot be stored; trying again with each look and each write")
	}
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
