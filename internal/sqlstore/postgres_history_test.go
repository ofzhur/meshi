// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// ownServer is a server that the test may stop and give a standby.
type ownServer struct {
	*testpostgres.Own
	t *testing.T
}

// startServer starts a server for the test alone.
func startServer(t *testing.T) *ownServer {
	t.Helper()
	if !onPostgres() {
		t.Skip("this test is about PostgreSQL: it runs with MESHI_TEST_STORE=postgres")
	}
	if testing.Short() {
		t.Skip("starts servers")
	}
	o, err := testpostgres.StartOwn(t.TempDir())
	if errors.Is(err, testpostgres.ErrNoPlace) && os.Getenv("CI") == "" {
		t.Skip(err)
	}
	must(t, err)
	t.Cleanup(func() { must(t, o.Remove()) })
	return &ownServer{o, t}
}

// standby is one that follows the server.
func (o *ownServer) standby() *ownServer {
	o.t.Helper()
	s, err := o.Standby()
	must(o.t, err)
	o.t.Cleanup(func() { must(o.t, s.Remove()) })
	return &ownServer{s, o.t}
}

// options are those of a new database there.
func (o *ownServer) options() Options {
	o.t.Helper()
	db, err := o.Create()
	must(o.t, err)
	return Options{Postgres: onServer(db), KeyFile: o.t.TempDir() + "/meshi.key", CRDs: meshiCRDs(o.t)}
}

// on is the same database on another server, a standby of the first say.
func (opts Options) on(o *ownServer) Options {
	db := databaseOf(opts.Postgres).On(o.Own)
	opts.Postgres = onServer(db)
	return opts
}

// follows waits until the standby s has everything that the server has stored.
func (o *ownServer) follows(s *ownServer) {
	o.t.Helper()
	position := query(o.t, o.Superuser, `SELECT pg_current_wal_lsn()::text`)
	eventually(o.t, "the standby has everything", func() bool {
		return query(o.t, s.Superuser, `SELECT coalesce(pg_last_wal_replay_lsn() >= '`+position+`', false)::text`) == "true"
	})
}

// takesOver lets the standby s follow no longer, and be the server from now on.
func (s *ownServer) takesOver() {
	s.t.Helper()
	must(s.t, s.Promote())
}

// query is the answer to a query for one text.
func query(t *testing.T, db testpostgres.Database, text string) (out string) {
	t.Helper()
	pool, err := testpostgres.Open(db)
	must(t, err)
	defer func() { must(t, pool.Close()) }()
	must(t, pool.QueryRowContext(t.Context(), text).Scan(&out))
	return out
}

// historyOf is the row of meta.
type historyOf struct {
	history          string
	rev, began, lost int64
}

func readHistory(t *testing.T, opts Options) (h historyOf) {
	t.Helper()
	db, err := testpostgres.Open(databaseOf(opts.Postgres))
	must(t, err)
	defer func() { must(t, db.Close()) }()
	must(t, db.QueryRowContext(t.Context(), `SELECT history, rev, history_began, coalesce(lost_at, 0) FROM meta`).Scan(&h.history, &h.rev, &h.began, &h.lost))
	return h
}

// follower is what a process has open for its clients: a cache of the hosts, a
// watch of them, and one of a kind that nobody writes.
type follower struct {
	t               *testing.T
	s               *Store
	c               client.WithWatch
	cache           *informed
	hosts, accounts watch.Interface
	// newest is the resourceVersion that the client has last heard of.
	newest string
}

func follow(t *testing.T, s *Store) *follower {
	t.Helper()
	f := &follower{t: t, s: s, c: newClient(t, s), cache: newInformed(t, s)}
	f.begin()
	return f
}

func (f *follower) begin() {
	f.t.Helper()
	var hosts v1alpha1.MeshiHostList
	must(f.t, f.c.List(f.t.Context(), &hosts))
	f.newest = hosts.ResourceVersion
	f.hosts = hostWatch(f.t, f.c, f.newest)
	var err error
	f.accounts, err = f.c.Watch(f.t.Context(), &v1alpha1.MeshiAccountList{}, &client.ListOptions{Raw: listOptionsAt(f.newest)})
	must(f.t, err)
	f.t.Cleanup(f.accounts.Stop)
	eventually(f.t, "the cache has every host", func() bool { return reflect.DeepEqual(f.cache.revisions(), stored(f.t, f.s)) })
}

// expired reads w until it ends, which it has to do with a 410.
func expired(t *testing.T, w watch.Interface) {
	t.Helper()
	for {
		e := nextEvent(t, w)
		if e.Type != watch.Error {
			continue
		}
		if err := apierrors.FromObject(e.Object); !apierrors.IsResourceExpired(err) {
			t.Errorf("the watch ended with %v, want a 410", err)
		}
		return
	}
}

// beginsAgain is for a process whose database has a new history: every watch
// ends with a 410, also those that nothing was written for, and nobody can go
// on from what he has heard. The cache gets the state of the database.
func (f *follower) beginsAgain() {
	f.t.Helper()
	expired(f.t, f.hosts)
	expired(f.t, f.accounts)
	expired(f.t, hostWatch(f.t, f.c, f.newest))
	f.begin()
}

func number(t *testing.T, resourceVersion string) int64 {
	t.Helper()
	rev, err := parseRevision(resourceVersion)
	must(t, err)
	return rev
}

// wantHistory checks the row of meta after a new history began. lost says that
// writes may have been lost.
func wantHistory(t *testing.T, before, after historyOf, lost bool) {
	t.Helper()
	switch {
	case after.history == before.history:
		t.Error("the history is the one of before")
	case after.began < before.rev+historyStep || after.rev < after.began:
		t.Errorf("after the revision %d the history began with %d, and is at %d", before.rev, after.began, after.rev)
	case after.lost == before.lost && lost:
		t.Error("nothing says that writes may be lost")
	case after.lost != before.lost && !lost:
		t.Errorf("writes may have been lost at %d, before it was %d", after.lost, before.lost)
	}
}

func hostNames(t *testing.T, s *Store) string {
	t.Helper()
	return strings.Join(slices.Sorted(maps.Keys(stored(t, s))), " ")
}

// TestPostgresFailover: a standby takes over, with every write or without the
// last ones, which were answered. Nobody writes after that. Every process finds
// out by itself, all watches and caches begin again, and the database says that
// writes may be lost.
func TestPostgresFailover(t *testing.T) {
	for what, lost := range map[string]bool{"with every write": false, "without the last writes": true} {
		t.Run(what, func(t *testing.T) {
			old := startServer(t)
			standby := old.standby()
			direct := old.options()
			opts, p := throughProxy(t, direct)
			var processes []*follower
			var logs []*logLines
			var told losses
			opts.Lost = told.add
			for range 2 {
				log := &logLines{}
				opts.Log = log.logger()
				processes, logs = append(processes, follow(t, openSettled(t, opts, direct))), append(logs, log)
			}
			c := processes[0].c
			must(t, c.Create(t.Context(), newHost("kept")))
			old.follows(standby)
			if lost {
				must(t, standby.Stop(false))
			}
			o := newHost("kept")
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(o), o))
			o.Spec.Description = "the last write"
			must(t, c.Update(t.Context(), o))
			must(t, c.Create(t.Context(), newHost("last")))
			if !lost {
				old.follows(standby)
			}
			for _, f := range processes {
				eventually(t, "the cache has every write", func() bool { return len(f.cache.revisions()) == 2 })
				f.newest = o.ResourceVersion
			}
			before := readHistory(t, direct)

			must(t, old.Stop(true))
			if lost {
				must(t, standby.Start())
			}
			standby.takesOver()
			p.lead(direct.on(standby))
			for i, f := range processes {
				f.beginsAgain()
				if n := gathered(t, f.s)["meshi_database_history_changes_total"]; n != 1 {
					t.Errorf("the metric says %v new histories, want 1", n)
				}
				wantText(t, logs[i].String(), "the database has a new history")
				if err := f.s.Ping(t.Context()); err != nil {
					t.Errorf("not ready: %v", err)
				}
			}
			if n := strings.Count(logs[0].String()+logs[1].String(), "began a new history"); n != 1 {
				t.Errorf("%d processes have begun a new history, want 1", n)
			}
			told.want(t, direct.on(standby), 1, "another server has taken over")
			after := readHistory(t, direct.on(standby))
			wantHistory(t, before, after, true)
			at, _, err := processes[1].s.LostAt(t.Context())
			if must(t, err); at.UnixMicro() != after.lost || at.IsZero() {
				t.Errorf("writes may be lost since %s, and the database has %d", at, after.lost)
			}
			want, description := "kept last", "the last write"
			if lost {
				want, description = "kept", ""
			}
			got := newHost("kept")
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(got), got))
			if names := hostNames(t, processes[1].s); names != want || got.Spec.Description != description {
				t.Errorf("the new server has %q, want %q; the description is %q", names, want, got.Spec.Description)
			}
			// Nobody can change what he has read before without another look,
			// unless it is still that.
			o.Spec.Description = "changed"
			if err := c.Update(t.Context(), o); apierrors.IsConflict(err) != lost || !lost && err != nil {
				t.Errorf("a write that is based on the last one: %v", err)
			}
			must(t, c.Create(t.Context(), newHost("new")))
			for _, f := range processes {
				eventually(t, "the cache has the new host", func() bool { return reflect.DeepEqual(f.cache.revisions(), stored(t, f.s)) })
			}
		})
	}
}

// TestPostgresFailoverTwice: two standbys have the same state, and take over
// one after the other. The second one knows nothing of what the first has
// stored, so it is a third history: no revision of the second one is one there.
func TestPostgresFailoverTwice(t *testing.T) {
	old := startServer(t)
	first, second := old.standby(), old.standby()
	direct := old.options()
	opts, p := throughProxy(t, direct)
	f := follow(t, openSettled(t, opts, direct))
	must(t, f.c.Create(t.Context(), newHost("kept")))
	for _, s := range []*ownServer{first, second} {
		old.follows(s)
		must(t, s.Stop(false))
	}
	must(t, f.c.Create(t.Context(), newHost("only-old")))
	seen := []historyOf{readHistory(t, direct)}
	last := old
	for i, s := range []*ownServer{first, second} {
		must(t, last.Stop(true))
		must(t, s.Start())
		s.takesOver()
		p.lead(direct.on(s))
		f.beginsAgain()
		name := fmt.Sprintf("only-%d", i)
		must(t, f.c.Create(t.Context(), newHost(name)))
		if names := hostNames(t, f.s); names != "kept "+name {
			t.Errorf("the hosts are %q", names)
		}
		eventually(t, "the cache has the new host", func() bool { return reflect.DeepEqual(f.cache.revisions(), stored(t, f.s)) })
		h := readHistory(t, direct.on(s))
		wantHistory(t, seen[0], h, true)
		seen, last = append(seen, h), s
		f.newest = strconv.FormatInt(h.rev, 10)
	}
	if seen[1].history == seen[2].history || seen[1].rev >= seen[2].began && seen[1].rev <= seen[2].rev {
		t.Errorf("the second history %+v and the third %+v are not apart", seen[1], seen[2])
	}
}

// TestPostgresFailoversBesideWrites: one server after the other takes over,
// each without the last writes, while two processes write all the time. In the
// eyes of a process a resourceVersion of a host stands for one state of it
// only, whichever server it was on. And what was answered since the last server
// took over is there.
func TestPostgresFailoversBesideWrites(t *testing.T) {
	shorter(t, &repeatPause, 10*time.Millisecond)
	server := startServer(t)
	direct := server.options()
	opts, p := throughProxy(t, direct)
	var told losses
	opts.Lost = told.add
	processes := []*follower{follow(t, openSettled(t, opts, direct)), follow(t, openTest(t, opts))}
	var mu sync.Mutex
	stands := []map[string]string{{}, {}} // for each process, by name and resourceVersion
	answered := map[string]int64{}        // by name
	saw := func(i int, o *v1alpha1.MeshiHost) {
		mu.Lock()
		defer mu.Unlock()
		key := o.Name + " " + o.ResourceVersion
		if before, known := stands[i][key]; known && before != o.Spec.Description {
			t.Errorf("for the process %d, %s stands for %q and for %q", i, key, before, o.Spec.Description)
		}
		stands[i][key] = o.Spec.Description
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var running sync.WaitGroup
	for i, f := range processes {
		running.Go(func() { // what the clients of this process hear
			for ctx.Err() == nil {
				var hosts v1alpha1.MeshiHostList
				if err := f.c.List(ctx, &hosts); err != nil {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				for _, o := range hosts.Items {
					saw(i, &o)
				}
				w, err := f.c.Watch(ctx, &v1alpha1.MeshiHostList{}, &client.ListOptions{Raw: listOptionsAt(hosts.ResourceVersion)})
				if err != nil {
					continue
				}
				for e := range w.ResultChan() {
					if o, ok := e.Object.(*v1alpha1.MeshiHost); ok && e.Type != watch.Deleted {
						saw(i, o)
					}
				}
			}
		})
		running.Go(func() {
			for n := 0; ctx.Err() == nil; n++ {
				o := newHost(fmt.Sprintf("host-%d", rand.N(8)))
				err := f.c.Get(ctx, client.ObjectKeyFromObject(o), o)
				o.Spec.Description = fmt.Sprintf("write %d of %d", n, i)
				if apierrors.IsNotFound(err) {
					err = f.c.Create(ctx, o)
				} else if err == nil {
					err = f.c.Update(ctx, o)
				}
				if err != nil {
					time.Sleep(10 * time.Millisecond) // the server is away, or the other process was faster
					continue
				}
				saw(i, o)
				rev, err := parseRevision(o.ResourceVersion)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				answered[o.Name] = max(answered[o.Name], rev)
				mu.Unlock()
			}
		})
	}
	writes := func(server *ownServer) {
		t.Helper()
		from := newestRevision(t, direct.on(server))
		eventually(t, "the processes write", func() bool { return newestRevision(t, direct.on(server)) >= from+20 })
	}
	const failovers = 3
	for range failovers {
		standby := server.standby()
		writes(server)
		must(t, standby.Stop(false))
		writes(server)
		must(t, server.Stop(true))
		must(t, standby.Start())
		standby.takesOver()
		p.lead(direct.on(standby))
		server = standby
	}
	last := direct.on(server)
	eventually(t, "a new history", func() bool { return readHistory(t, last).began > time.Now().UnixMicro() })
	writes(server)
	stop()
	running.Wait()
	told.want(t, last, failovers, "another server has taken over")
	// A process that was only writing at the end may still have connections for
	// reads that broke less than a second ago, each good for one error more.
	for i, f := range processes {
		eventually(t, fmt.Sprintf("the process %d is ready", i), func() bool { return f.s.Ping(t.Context()) == nil })
	}
	is := stored(t, processes[0].s)
	began := readHistory(t, last).began
	for name, rev := range answered {
		if got := number(t, is[name]); rev >= began && got < rev {
			t.Errorf("%s was stored as %d and is %d", name, rev, got)
		}
	}
	for i, f := range processes {
		// A COMMIT that was on its way when its client left may still come. So
		// this compares with what is stored now.
		eventually(t, fmt.Sprintf("the cache %d has the state of the database", i), func() bool { return reflect.DeepEqual(f.cache.revisions(), stored(t, f.s)) })
		if n := gathered(t, f.s)["meshi_database_history_changes_total"]; n < 1 || n > failovers {
			t.Errorf("the process %d has met %v new histories", i, n)
		}
	}
}

// TestPostgresServerRestart: a server that was started again, in good order or
// after a crash of its machine, has everything that was answered. The watches
// begin again once, for nobody can tell that from a restored copy of its files.
// But no write counts as lost.
func TestPostgresServerRestart(t *testing.T) {
	server := startServer(t)
	opts := server.options()
	log := &logLines{}
	opts.Log = log.logger()
	var told losses
	opts.Lost = told.add
	f := follow(t, openSettled(t, opts, opts))
	for i, suddenly := range []bool{false, true} {
		if i > 0 {
			changeDatabase(t, f.s, `UPDATE meta SET lost_at = 1766600000000000`)
		}
		must(t, f.c.Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
		before := readHistory(t, opts)
		must(t, server.Stop(suddenly))
		must(t, server.Start())
		f.beginsAgain()
		wantHistory(t, before, readHistory(t, opts), false)
		if n := len(stored(t, f.s)); n != i+1 {
			t.Errorf("%d hosts, want %d", n, i+1)
		}
		if n := gathered(t, f.s)["meshi_database_history_changes_total"]; n != float64(i+1) {
			t.Errorf("the metric says %v new histories, want %d", n, i+1)
		}
	}
	wantText(t, log.String(), "the server of the database has started again")
	told.want(t, opts, 0, "")
}

// TestPostgresNoNewHistory: what is no other state of the database begins no
// new history: broken connections, a connection to listen on that is made again
// and again, and a second process.
func TestPostgresNoNewHistory(t *testing.T) {
	shorter(t, &lookInterval, time.Millisecond)
	shorter(t, &lookAlone, time.Millisecond)
	shorter(t, &connectionLifetime, 20*time.Millisecond)
	shorter(t, &repeatPause, 10*time.Millisecond)
	opts := postgresOptions(t)
	stores := []*Store{openTest(t, opts), openTest(t, opts)}
	w := hostWatch(t, newClient(t, stores[1]), "")
	before := readHistory(t, opts)
	for i := range 20 {
		if i%5 == 0 {
			endSessions(t, opts)
		}
		must(t, newClient(t, stores[i%2]).Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
		wantEvents(t, w, fmt.Sprintf("ADDED host-%d", i))
	}
	var writers sync.WaitGroup // so that looks and writes overtake each other
	for i := range 6 {
		c := newClient(t, stores[i%2])
		writers.Go(func() {
			for n := range 60 {
				if err := c.Create(t.Context(), newHost(fmt.Sprintf("beside-%d-%d", i, n))); err != nil {
					t.Error(err)
				}
			}
		})
	}
	writers.Wait()
	if after := readHistory(t, opts); after.history != before.history || after.began != before.began || after.lost != 0 || after.rev != before.rev+380 {
		t.Errorf("380 writes made %+v of %+v", after, before)
	}
}

// TestPostgresSlowConnection: a connection to an old server took longer to make
// than another one to the new server. It is refused, and the write that asked
// for it begins again.
func TestPostgresSlowConnection(t *testing.T) {
	d := openDialect(t, postgresOptions(t), logr.Discard())
	d.servers.mu.Lock()
	d.servers.newest, d.servers.current = 1000, "the new server"
	d.servers.mu.Unlock()
	_, err := d.connect(t.Context(), usedToAsk)
	if !errors.Is(err, errReplaced) || !d.mayRepeat(err) {
		t.Errorf("error %v", err)
	}
	if code := d.failure(err).ErrStatus.Code; code != http.StatusServiceUnavailable {
		t.Errorf("the client gets a %d", code)
	}
}

// TestPostgresTwoServers: a standby takes over, and the old server lives on,
// with the connections that a process has to it. As soon as one connection
// leads to the new server, no write and no read goes to the old one any more,
// whichever connection that was, and the process is not ready before all of
// them are on the new one.
func TestPostgresTwoServers(t *testing.T) {
	for what, first := range map[string]func(d *postgresDialect) *sql.DB{
		"a reader is on the new one first":   func(d *postgresDialect) *sql.DB { return d.readers },
		"the writer is on the new one first": func(d *postgresDialect) *sql.DB { return d.writer },
	} {
		t.Run(what, func(t *testing.T) {
			shorter(t, &lookInterval, time.Hour) // so that nothing moves by itself
			old := startServer(t)
			standby := old.standby()
			direct := old.options()
			opts, p := throughProxy(t, direct)
			log := &logLines{}
			opts.Log = log.logger()
			s := openSettled(t, opts, direct)
			d := postgresOf(s)
			f := follow(t, s)
			must(t, f.c.Create(t.Context(), newHost("before")))
			eventually(t, "the cache has the host", func() bool { return len(f.cache.revisions()) == 1 })
			old.follows(standby)
			standby.takesOver()
			now := direct.on(standby)
			p.lead(now)
			before := readHistory(t, direct)

			must(t, s.Ping(t.Context())) // all are on the old one still
			pool := first(d)
			pool.SetMaxIdleConns(-1)
			pool.SetMaxIdleConns(postgresReaders)
			must(t, pool.PingContext(t.Context()))
			err := s.Ping(t.Context())
			if err == nil {
				t.Fatal("ready with connections to two servers")
			}
			wantText(t, err.Error(), "to different servers")
			wantText(t, log.String(), "meshi is not ready until all of its connections to the database are to one server")
			if strings.Contains(log.String(), "the database cannot be read") {
				t.Errorf("the log says that the database cannot be read:\n%s", log)
			}
			must(t, f.c.Create(t.Context(), newHost("after")))
			f.beginsAgain()
			if names := hostNames(t, s); names != "after before" {
				t.Errorf("the hosts are %q", names)
			}
			wantHistory(t, before, readHistory(t, now), true)
			if h := readHistory(t, direct); h != before {
				t.Errorf("the old server was written to: %+v became %+v", before, h)
			}
			if err := s.Ping(t.Context()); err == nil {
				t.Error("ready while it listens on the old server")
			}
			must(t, old.Stop(true)) // which the connection that listens learns at once
			eventually(t, "the process is ready", func() bool { return s.Ping(t.Context()) == nil })
		})
	}
}

// TestPostgresOldServer is the same with looks: once anything leads to the new
// server, the process is on it as a whole, with nobody reading or writing, and
// although the old one lives on.
func TestPostgresOldServer(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	shorter(t, &lookAlone, 20*time.Millisecond)
	old := startServer(t)
	standby := old.standby()
	direct := old.options()
	opts, p := throughProxy(t, direct)
	s := openSettled(t, opts, direct)
	f := follow(t, s)
	must(t, f.c.Create(t.Context(), newHost("before")))
	old.follows(standby)
	standby.takesOver()
	p.lead(direct.on(standby))
	must(t, f.c.Create(t.Context(), newHost("only-old"))) // the old one still takes it, and only that
	before := newestRevision(t, direct)
	tx, err := postgresOf(s).beginWrite(t.Context())
	must(t, err)
	_, err = tx.next(t.Context())
	must(t, err)
	conn, err := postgresOf(s).connect(t.Context(), usedToAsk)
	must(t, err)
	closeSoon(conn)
	if err := tx.commit(t.Context(), nil); !errors.Is(err, errReplaced) {
		t.Errorf("a write that began on the old server ended there: %v", err)
	}
	_ = tx.Rollback() // the connection may be closed already
	f.beginsAgain()
	eventually(t, "the process is ready", func() bool { return s.Ping(t.Context()) == nil })
	for i := range 5 {
		must(t, f.c.Create(t.Context(), newHost(fmt.Sprintf("after-%d", i))))
	}
	if names := hostNames(t, s); names != "after-0 after-1 after-2 after-3 after-4 before" {
		t.Errorf("the hosts are %q", names)
	}
	if after := newestRevision(t, direct); after != before {
		t.Errorf("the old server was written to: %d became %d", before, after)
	}
	eventually(t, "the cache has the new hosts", func() bool { return reflect.DeepEqual(f.cache.revisions(), stored(t, s)) })
}

// TestPostgresCommitBeforeFailover: the server stores a write and is gone
// before it has answered. The standby that takes over has the write, or lacks
// it. In both cases the client gets an answer, and the write is there once.
func TestPostgresCommitBeforeFailover(t *testing.T) {
	for what, has := range map[string]bool{"the standby has it": true, "the standby lacks it": false} {
		t.Run(what, func(t *testing.T) {
			shorter(t, &askLimit, 2*time.Minute)
			shorter(t, &writeLimit, 2*time.Minute)
			old := startServer(t)
			standby := old.standby()
			direct := old.options()
			opts, p := throughProxy(t, direct)
			log := &logLines{}
			opts.Log = log.logger()
			s := openSettled(t, opts, direct)
			f := follow(t, s)
			old.follows(standby)
			if !has {
				must(t, standby.Stop(false))
			}
			before := readHistory(t, direct)
			p.script(func(message string) fault {
				if !commits(message) {
					return deliver
				}
				p.closed.Store(true)
				return swallow
			})
			o := newHost("robot-main-1")
			answer := make(chan error, 1)
			go func() { answer <- f.c.Create(t.Context(), o) }()
			eventually(t, "the old server has the write", func() bool { return newestRevision(t, direct) == before.rev+1 })
			if has {
				old.follows(standby)
			}
			must(t, old.Stop(true))
			if !has {
				must(t, standby.Start())
			}
			standby.takesOver()
			p.lead(direct.on(standby))
			p.script(nil)
			p.closed.Store(false)
			must(t, <-answer)
			wantText(t, log.String(), "the database did not answer a COMMIT", fmt.Sprintf(`"stored"=%t`, has))
			f.beginsAgain()
			if got := stored(t, s); len(got) != 1 || got[o.Name] != o.ResourceVersion || (number(t, o.ResourceVersion) == before.rev+1) != has {
				t.Errorf("the answer has the revision %s after %d, and stored is %v", o.ResourceVersion, before.rev, got)
			}
			wantHistory(t, before, readHistory(t, direct.on(standby)), true)
		})
	}
}

// TestPostgresOlderDump: a backup is put back into the database while meshi
// runs on it, all or nothing, with other tables or into the same ones. In the
// second case only the counter tells, and only a process that has seen a higher
// one.
func TestPostgresOlderDump(t *testing.T) {
	tables := strings.Join(postgresTables, ", ")
	for what, restore := range map[string]string{
		"with new tables": `pg_restore --clean --if-exists --single-transaction --dbname="$PGDATABASE" backup`,
		"into the same tables": `{ echo "TRUNCATE ` + tables + `;"; pg_restore --data-only --file=- backup; } > script
			psql --quiet --single-transaction --set=ON_ERROR_STOP=1 --file=script`,
	} {
		t.Run(what, func(t *testing.T) {
			server := startServer(t)
			opts := server.options()
			log := &logLines{}
			opts.Log = log.logger()
			var told losses
			opts.Lost = told.add
			f := follow(t, openSettled(t, opts, opts))
			g := follow(t, openTest(t, opts))
			must(t, f.c.Create(t.Context(), newHost("kept")))
			run := func(script string) {
				t.Helper()
				_, err := server.Run(databaseOf(opts.Postgres), script)
				must(t, err)
			}
			run(`pg_dump --format=custom --file=backup`)
			for i := range 3 {
				must(t, f.c.Create(t.Context(), newHost(fmt.Sprintf("later-%d", i))))
			}
			for _, x := range []*follower{f, g} {
				eventually(t, "the cache has every host", func() bool { return len(x.cache.revisions()) == 4 })
				x.newest = strconv.FormatInt(newestRevision(t, opts), 10)
			}
			before := readHistory(t, opts)
			run(restore)
			f.beginsAgain()
			g.beginsAgain()
			wantHistory(t, before, readHistory(t, opts), true)
			told.want(t, opts, 1, "the database")
			if names := hostNames(t, f.s); names != "kept" {
				t.Errorf("the hosts are %q", names)
			}
			must(t, f.c.Create(t.Context(), newHost("later-0")))
			for _, x := range []*follower{f, g} {
				eventually(t, "the cache has the new host", func() bool { return reflect.DeepEqual(x.cache.revisions(), stored(t, x.s)) })
			}
		})
	}
}

// TestPostgresRestoreInParts: pg_restore stores each table by itself, unless it
// is told not to, and the row of meta comes before the hosts. What a process
// would begin then has to wait until all is there: the hosts that come later
// have old revisions, and no watch would hear of them.
func TestPostgresRestoreInParts(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	shorter(t, &lookAlone, 20*time.Millisecond)
	server := startServer(t)
	opts := server.options()
	log := &logLines{}
	opts.Log = log.logger()
	f := follow(t, openSettled(t, opts, opts))
	for i := range 5 {
		must(t, f.c.Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
	}
	run := func(script string) {
		t.Helper()
		_, err := server.Run(databaseOf(opts.Postgres), script)
		must(t, err)
	}
	// The first part ends where the hosts begin.
	run(`pg_dump --format=custom --file=backup
		pg_restore --clean --if-exists --file=- backup | sed -E '/^\\(un)?restrict /d' > script
		awk '/^COPY public.objects / { n = 1 } { print > (n ? "second" : "first") }' script`)
	must(t, f.c.Create(t.Context(), newHost("later")))
	before := readHistory(t, opts)
	run(`psql --quiet --set=ON_ERROR_STOP=1 --file=first`)
	between := readHistory(t, opts)
	if between.history != before.history || between.rev != before.rev-1 {
		t.Fatalf("after the first part meta is %+v, and was %+v: this test tests nothing", between, before)
	}
	const says = "a backup of the database is being put back"
	eventually(t, "it is not ready, and says why", func() bool {
		err := f.s.Ping(t.Context())
		return err != nil && strings.Contains(err.Error(), "a backup is being put back")
	})
	checkFailure(t, f.c.List(t.Context(), &v1alpha1.MeshiHostList{}), opts, log, http.StatusServiceUnavailable, says, "a backup is being put back")
	checkFailure(t, f.c.Create(t.Context(), newHost("early")), opts, log, http.StatusServiceUnavailable, says, "a backup is being put back")
	// Its row is yet to come. "Not found" would be believed.
	checkFailure(t, f.c.Get(t.Context(), client.ObjectKeyFromObject(newHost("host-0")), newHost("host-0")), opts, log, http.StatusServiceUnavailable, says, "a backup is being put back")
	if now := readHistory(t, opts); now != between {
		t.Errorf("before the backup was there as a whole, %+v became %+v", between, now)
	}
	run(`psql --quiet --set=ON_ERROR_STOP=1 --file=second`)
	f.beginsAgain()
	wantHistory(t, before, readHistory(t, opts), true)
	if names := hostNames(t, f.s); names != "host-0 host-1 host-2 host-3 host-4" {
		t.Errorf("the hosts are %q", names)
	}
}

// TestPostgresRestoreBeside: a list and the read of a watch wait while a backup
// is put back in one transaction, which replaces the tables. They find the new
// ones then: the list has their state, and the watch ends with a 410.
func TestPostgresRestoreBeside(t *testing.T) {
	shorter(t, &lookInterval, time.Hour) // the only reads are those of the test
	server := startServer(t)
	opts := server.options()
	s := openSettled(t, opts, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("kept")))
	db := databaseOf(opts.Postgres)
	_, err := server.Run(db, `pg_dump --format=custom --file=backup
		{
			echo "BEGIN; LOCK TABLE `+strings.Join(postgresTables, ", ")+`;"
			echo 'DO $$ BEGIN WHILE (SELECT count(*) FROM pg_locks WHERE NOT granted AND relation = '"'meta'::regclass"') < 2 LOOP PERFORM pg_sleep(0.01); END LOOP; END $$;'
			pg_restore --clean --if-exists --file=- backup
			echo "COMMIT;"
		} > script`)
	must(t, err)
	must(t, c.Create(t.Context(), newHost("later")))
	w := hostWatch(t, c, "")
	wantEvents(t, w, "ADDED kept", "ADDED later")

	restored := make(chan error, 1)
	go func() {
		_, err := server.Run(db, `psql --quiet --set=ON_ERROR_STOP=1 --file=script`)
		restored <- err
	}()
	eventually(t, "the restore has the tables", func() bool {
		return query(t, db, `SELECT count(*)::text FROM pg_locks WHERE granted AND relation = 'meta'::regclass AND mode = 'AccessExclusiveLock'`) == "1"
	})
	postgresOf(s).changes.wakeAll()
	var hosts v1alpha1.MeshiHostList
	if err := c.List(t.Context(), &hosts); err != nil {
		t.Errorf("the list: %v", err)
	}
	if len(hosts.Items) != 1 {
		t.Errorf("the list has %d hosts, and the backup one", len(hosts.Items))
	}
	expired(t, w)
	must(t, <-restored)
}

// TestPostgresRestoreWithoutMeshi: a backup was put back while no meshi ran.
// The next one has not seen a higher revision, and still finds it.
func TestPostgresRestoreWithoutMeshi(t *testing.T) {
	server := startServer(t)
	opts := server.options()
	closeTest(t, openSettled(t, opts, opts))
	before := readHistory(t, opts)
	_, err := server.Run(databaseOf(opts.Postgres), `pg_dump --format=custom --file=backup; pg_restore --clean --if-exists --single-transaction --dbname="$PGDATABASE" backup`)
	must(t, err)
	openTest(t, opts)
	eventually(t, "a new history", func() bool { return readHistory(t, opts).history != before.history })
	wantHistory(t, before, readHistory(t, opts), true)
}

// TestPostgresSetBack: the database goes back by one write only, which the
// process has made and never read. Its counter alone tells.
func TestPostgresSetBack(t *testing.T) {
	shorter(t, &lookInterval, time.Hour) // a look would read it
	opts := postgresOptions(t)
	s := openSettled(t, opts, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("kept")))
	must(t, c.Create(t.Context(), newHost("last")))
	changeDatabase(t, s, `DELETE FROM objects WHERE name = 'last'`)
	changeDatabase(t, s, `UPDATE meta SET rev = rev - 1`)
	before := readHistory(t, opts)
	must(t, c.Create(t.Context(), newHost("next")))
	wantHistory(t, before, readHistory(t, opts), true)
}

// TestPostgresCopy: a database that was made from another one (TEMPLATE) is a
// history of its own, and the first one goes on with its own.
func TestPostgresCopy(t *testing.T) {
	opts := postgresOptions(t)
	s := openSettled(t, opts, opts)
	must(t, newClient(t, s).Create(t.Context(), newHost("kept")))
	closeTest(t, s)
	endSessions(t, opts) // the server ends them a little after that
	server, err := testpostgres.Server()
	must(t, err)
	at := *opts.Postgres
	at.Database += "_copy"
	t.Cleanup(func() { must(t, testpostgres.Run(server, `DROP DATABASE IF EXISTS `+at.Database+` WITH (FORCE)`)) })
	must(t, testpostgres.Run(server, `CREATE DATABASE `+at.Database+` OWNER `+at.User+` TEMPLATE `+opts.Postgres.Database))
	other := opts
	other.Postgres = &at
	before := readHistory(t, opts)
	openTest(t, other)
	openTest(t, opts)
	eventually(t, "the copy has a history of its own", func() bool { return readHistory(t, other).history != before.history })
	wantHistory(t, before, readHistory(t, other), true)
	if after := readHistory(t, opts); after.history != before.history || after.lost != 0 {
		t.Errorf("the database that was copied went from %+v to %+v", before, after)
	}
}

// TestPostgresRestoredAgain: the machine of the database is gone, and its
// backup is restored on a new one in the same way as once before. Then the
// timeline, the numbers of the database and of its tables, and the counter are
// what they were. It is still another server, which may lack writes.
func TestPostgresRestoredAgain(t *testing.T) {
	origin := startServer(t)
	made := origin.options()
	s := openTest(t, made)
	must(t, newClient(t, s).Create(t.Context(), newHost("kept")))
	closeTest(t, s)
	db := made.Postgres
	restored := func(from *ownServer) *ownServer {
		t.Helper()
		o := startServer(t)
		must(t, testpostgres.Run(o.Superuser, `CREATE ROLE `+db.User+` LOGIN PASSWORD '`+db.Password+`'`, `CREATE DATABASE `+db.Database+` OWNER `+db.User))
		_, err := o.Run(databaseOf(db), fmt.Sprintf(`pg_dump --port=%d --format=custom --file=backup; pg_restore --dbname="$PGDATABASE" backup`, from.Superuser.Port))
		must(t, err)
		return o
	}
	numbers := func(o *ownServer) string {
		t.Helper()
		return query(t, databaseOf(made.on(o).Postgres), `SELECT oid || ' ' || 'meta'::regclass::oid FROM pg_database WHERE datname = current_database()`)
	}
	first := restored(origin)
	opts, p := throughProxy(t, made.on(first))
	f := follow(t, openSettled(t, opts, made.on(first)))
	before := readHistory(t, made.on(first))
	second := restored(first)
	if one, other := numbers(first), numbers(second); one != other {
		t.Fatalf("the numbers are %s and %s: this test tests nothing", one, other)
	}
	must(t, first.Stop(true))
	p.lead(made.on(second))
	f.beginsAgain()
	wantHistory(t, before, readHistory(t, made.on(second)), true)
}

// TestPostgresHistoryAnnounced: the other processes hear of a new history, and
// do not wait for their next look.
func TestPostgresHistoryAnnounced(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	opts := postgresOptions(t)
	writes, hears := openSettled(t, opts, opts), openSettled(t, opts, opts)
	f := follow(t, hears)
	changeDatabase(t, writes, `UPDATE meta SET origin = 'elsewhere'`)
	must(t, newClient(t, writes).Create(t.Context(), newHost("robot-main-1")))
	f.beginsAgain()
}

// TestPostgresOtherHistory: the row of meta has another history all at once, and
// the counter says nothing about that: it is the same, or higher. A watch that
// has begun in the one before gets no changes of the other one, but a 410. If the
// other one goes on from the one before, that is all. If it knows nothing of it,
// this is another database, and lacks what was in the one before.
func TestPostgresOtherHistory(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	const known = `, ended = ended || jsonb_build_object(history::text, rev)`
	for what, test := range map[string]struct {
		change string
		lost   bool
	}{
		"that goes on, with the same counter": {`rev = rev` + known, false},
		"that goes on, with a higher one":     {`rev = rev + 100` + known, false},
		"unknown, with the same counter":      {`rev = rev`, true},
		"unknown, with a higher one":          {`rev = rev + 100`, true},
	} {
		t.Run(what, func(t *testing.T) {
			opts := postgresOptions(t)
			s := openSettled(t, opts, opts)
			c := newClient(t, s)
			w := hostWatch(t, c, "")
			must(t, c.Create(t.Context(), newHost("robot-main-1")))
			wantEvents(t, w, "ADDED robot-main-1") // so it has read this one
			const other = "6b1c5b1e-0000-4000-8000-000000000001"
			before := readHistory(t, opts)
			changeDatabase(t, s, `UPDATE meta SET history = '`+other+`', `+test.change)
			expired(t, w)
			changes := func() float64 { return gathered(t, s)["meshi_database_history_changes_total"] }
			if test.lost { // so this process begins one more
				loses(t, opts, other, before)
				eventually(t, "the metric says 2 new histories", func() bool { return changes() == 2 })
				return
			}
			must(t, c.Create(t.Context(), newHost("robot-main-2")))
			if after := readHistory(t, opts); after.history != other || after.lost != 0 || changes() != 1 {
				t.Errorf("the database is %+v, and the metric says %v new histories, want 1", after, changes())
			}
		})
	}
}

// TestPostgresHistoryWaits: a new history that cannot be stored keeps the
// writes from being stored, but not the reads, and is stored when that works.
func TestPostgresHistoryWaits(t *testing.T) {
	shorter(t, &lookInterval, 20*time.Millisecond)
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	var told losses
	opts.Lost = told.add
	f := follow(t, openSettled(t, opts, opts))
	must(t, f.c.Create(t.Context(), newHost("before")))
	changeDatabase(t, f.s, `CREATE FUNCTION full_disk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full'; END $$`)
	changeDatabase(t, f.s, `CREATE TRIGGER full_disk BEFORE UPDATE OF history ON meta EXECUTE FUNCTION full_disk()`)
	before := readHistory(t, opts)
	changeDatabase(t, f.s, `UPDATE meta SET origin = 'elsewhere'`)
	eventually(t, "the log says it", func() bool { return strings.Contains(log.String(), "needs a new history, which cannot be stored") })
	err := f.c.Create(t.Context(), newHost("after"))
	checkFailure(t, err, opts, log, http.StatusServiceUnavailable, "the disk of the database is full", "beginning a new history of the database")
	if names := hostNames(t, f.s); names != "before" {
		t.Errorf("the hosts are %q", names)
	}
	must(t, f.s.Ping(t.Context()))
	if n := strings.Count(log.String(), "needs a new history, which cannot be stored"); n != 1 {
		t.Errorf("the log says it %d times", n)
	}
	told.want(t, opts, 0, "")
	changeDatabase(t, f.s, `DROP TRIGGER full_disk ON meta`)
	f.beginsAgain()
	wantHistory(t, before, readHistory(t, opts), true)
	told.want(t, opts, 1, "another server")
	must(t, f.c.Create(t.Context(), newHost("after")))
}

func TestTurned(t *testing.T) {
	at := time.Now()
	seen := sight{highest: map[string]int64{"a": 105}, last: "a", lostAt: at}
	here := postgresMeta{moment: moment{rev: 105, history: "a", lostAt: at}, start: "1", origin: "x", isStart: "1", isOrigin: "x", holds: 105}
	// next is here once another process has begun the history b.
	next := func(m *postgresMeta) { m.history, m.rev = "b", 2000 }
	for what, test := range map[string]struct {
		change func(m *postgresMeta)
		before sight
		why    string
		lost   bool
	}{
		"nothing new":                {func(*postgresMeta) {}, seen, "", false},
		"a process that has started": {func(m *postgresMeta) { m.holds = 0 }, sight{}, "", false},
		"started again":              {func(m *postgresMeta) { m.isStart = "2" }, seen, "started again", false},
		"another server":             {func(m *postgresMeta) { m.isStart, m.isOrigin = "2", "y" }, seen, "another server", true},
		"a copy":                     {func(m *postgresMeta) { m.isOrigin = "y" }, sight{}, "a copy", true},
		"it went back":               {func(m *postgresMeta) { m.rev, m.holds = 104, 104 }, seen, "older state", true},
		"it went back and started":   {func(m *postgresMeta) { m.rev, m.holds, m.isStart = 104, 104, "2" }, seen, "older state", true},
		"it went back in a history that is new": {func(m *postgresMeta) { next(m) },
			sight{highest: map[string]int64{"a": 105, "b": 2001}, last: "a", lostAt: at}, "older state", true},
		"another process has begun a history":               {next, seen, "", false},
		"another one has, and the server has started again": {func(m *postgresMeta) { next(m); m.isStart = "2" }, seen, "started again", false},
		"another one has, from an older state":              {func(m *postgresMeta) { next(m); m.holds = 104 }, seen, "older state", true},
		"another one has, and has said that":                {func(m *postgresMeta) { next(m); m.holds, m.lostAt = 104, at.Add(1) }, seen, "", false},
		"an earlier history": {func(m *postgresMeta) { m.holds, m.isStart = 0, "2" },
			sight{highest: map[string]int64{"a": 105, "b": 2000}, last: "b", lostAt: at}, "older state", true},
		"an earlier history that the process has not seen": {func(m *postgresMeta) { m.holds, m.lostAt = 0, time.Time{} },
			sight{highest: map[string]int64{"b": 2000}, last: "b", lostAt: at}, "older state", true},
	} {
		m := here
		test.change(&m)
		why, lost := m.turned(test.before)
		if lost != test.lost || (why == "") != (test.why == "") || !strings.Contains(why, test.why) {
			t.Errorf("%s: %q, lost %t", what, why, lost)
		}
	}
}

// TestHistories: an answer that comes late, from before the process went on in
// another history, does not take it back there.
func TestHistories(t *testing.T) {
	var h histories
	at := func(history string, lost int64) postgresMeta {
		return postgresMeta{moment: moment{history: history, lostAt: time.UnixMicro(lost)}}
	}
	first := h.now()
	h.goOn(first, at("a", 1))
	second := h.now()
	h.goOn(second, at("b", 2))
	h.goOn(second, at("a", 1))
	h.goOn(first, at("a", 1))
	if now := h.now(); now.last != "b" || now.lostAt != time.UnixMicro(2) {
		t.Errorf("the process is in %q, with %s", now.last, now.lostAt)
	}
	h.goOn(h.now(), at("c", 3))
	if now := h.now(); now.last != "c" || now.lostAt != time.UnixMicro(3) {
		t.Errorf("the process is in %q, with %s", now.last, now.lostAt)
	}
	h.add("c", 5)
	h.add("c", 4)
	if now := h.now(); now.highest["c"] != 5 {
		t.Errorf("the highest revisions are %v", now.highest)
	}
}

// TestJump: a history begins past everything that was before, whatever the
// clock says, and two that begin from the same state do not begin alike.
func TestJump(t *testing.T) {
	now := time.Now()
	for _, rev := range []int64{105, now.UnixMicro() + 5*historyStep} {
		m := postgresMeta{moment: moment{rev: rev, clock: now}}
		first, second := m.jump(), m.jump()
		if first == second || min(first, second) < max(rev, now.UnixMicro())+historyStep {
			t.Errorf("after the revision %d the histories begin with %d and %d", rev, first, second)
		}
	}
}

// TestServers: the newest connection says where the database is, also when an
// older one took longer to make.
func TestServers(t *testing.T) {
	var s servers
	arrives := func(number int64, use connectionUse, server string, want error) {
		t.Helper()
		if err := s.arrived(number, use, server); !errors.Is(err, want) {
			t.Errorf("the connection %d to %s: %v", number, server, err)
		}
	}
	first, second, third := s.begins(), s.begins(), s.begins()
	arrives(first, usedToWrite, "old", nil)
	arrives(third, usedToRead, "new", nil)
	arrives(second, usedToListen, "old", errReplaced)
	if !s.left(usedToWrite) || s.left(usedToListen) || s.left(usedToRead) {
		t.Errorf("wrong about who has left: %+v", s.last)
	}
	arrives(second, usedToListen, "new", nil) // slow, and right
	arrives(s.begins(), usedToWrite, "new", nil)
	if s.left(usedToWrite) || s.current != "new" || s.newest != 4 {
		t.Errorf("%+v", s.last)
	}
	arrives(s.begins(), usedToListen, "old", nil)
	s.closed(usedToListen)
	if s.left(usedToListen) || !s.left(usedToWrite) {
		t.Errorf("wrong about who has left: %+v", s.last)
	}
	if !broke(errReplaced) || !errors.Is(errReplaced, driver.ErrBadConn) {
		t.Error("a pool would keep such a connection")
	}
}
