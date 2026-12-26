// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// The tests of this file are about databases that come back in a state that a
// process has seen already, and has seen followed by another one. No revision
// is too low there for the history that meta names. Still, answered writes are
// gone, and the database has to say so.

// loses waits until the database at opts, which was in the history last, has
// begun another one, and checks that it says that writes may be lost now,
// after what was known of that before.
func loses(t *testing.T, opts Options, last string, before historyOf) {
	t.Helper()
	eventually(t, "a new history that says that writes are lost", func() bool {
		h := readHistory(t, opts)
		return h.history != last && h.history != before.history && h.lost > before.lost
	})
}

// caughtUp waits until the cache is as the database, and lets the client go on
// from there.
func (f *follower) caughtUp() {
	f.t.Helper()
	eventually(f.t, "the cache is as the database", func() bool { return reflect.DeepEqual(f.cache.revisions(), stored(f.t, f.s)) })
	var hosts v1alpha1.MeshiHostList
	must(f.t, f.c.List(f.t.Context(), &hosts))
	f.newest = hosts.ResourceVersion
}

// TestPostgresOldFiles: the files of the server are put back as they were
// before it was started the last time, from a snapshot of its disk, say. It
// looks as if it had only been started again: meta names the history of that
// time, with a revision that is not too low for it. So it is too when another
// process comes first, which has seen nothing of what is gone.
func TestPostgresOldFiles(t *testing.T) {
	for what, another := range map[string]bool{"the process that has seen more finds out": false, "another process comes first": true} {
		t.Run(what, func(t *testing.T) {
			server := startServer(t)
			direct := server.options()
			opts, p := throughProxy(t, direct)
			f := follow(t, openSettled(t, opts, direct))
			must(t, f.c.Create(t.Context(), newHost("kept")))
			f.caughtUp()
			first := readHistory(t, direct)
			files := func(script string) {
				t.Helper()
				must(t, server.Stop(false))
				_, err := server.Run(server.Superuser, script)
				must(t, err)
				must(t, server.Start())
			}
			files(`cp -Rp data before`)
			f.beginsAgain()
			must(t, f.c.Create(t.Context(), newHost("gone")))
			f.caughtUp()
			before := readHistory(t, direct)
			if before.lost != 0 || before.history == first.history {
				t.Fatalf("a server that was only started again: %+v after %+v", before, first)
			}

			p.away(another)
			files(`rm -rf data; mv before data`)
			last := first.history
			if another {
				s := openTest(t, direct)
				eventually(t, "the other process has begun a history", func() bool { return readHistory(t, direct).history != first.history })
				h := readHistory(t, direct)
				if h.lost != 0 {
					t.Errorf("it cannot know that writes are lost, and says so: %+v", h)
				}
				last = h.history
				must(t, newClient(t, s).Create(t.Context(), newHost("next")))
				p.away(false)
			}
			loses(t, direct, last, before)
			f.beginsAgain()
			if names := hostNames(t, f.s); names != map[bool]string{false: "kept", true: "kept next"}[another] {
				t.Errorf("the hosts are %q", names)
			}
		})
	}
}

// TestPostgresThereAndBack: a standby takes over and has answered writes, and
// then the address leads back to the old server, which has lived on. There
// everything is as meta says, and nothing of the other server is known: neither
// to a process that was there before nor to one that has started since.
func TestPostgresThereAndBack(t *testing.T) {
	for what, since := range map[string]bool{"a process that was there": false, "one that has started since": true} {
		t.Run(what, func(t *testing.T) {
			old := startServer(t)
			standby := old.standby()
			direct := old.options()
			other := direct.on(standby)
			opts, p := throughProxy(t, direct)
			f := follow(t, openSettled(t, opts, direct))
			must(t, f.c.Create(t.Context(), newHost("kept")))
			f.caughtUp()
			old.follows(standby)
			first := readHistory(t, direct)
			standby.takesOver()
			p.lead(other)
			p.cutAll()
			f.beginsAgain()
			if since {
				closeTest(t, f.s)
				f = follow(t, openTest(t, opts))
			}
			must(t, f.c.Create(t.Context(), newHost("gone")))
			f.caughtUp()
			before := readHistory(t, other)
			if before.lost == 0 {
				t.Fatalf("a failover: %+v", before)
			}
			p.lead(direct)
			p.cutAll()
			loses(t, direct, first.history, before)
			f.beginsAgain()
			if names := hostNames(t, f.s); names != "kept" {
				t.Errorf("the hosts are %q", names)
			}
		})
	}
}

// TestPostgresNameAgain is the same with one server: another database has the
// name for a while, a restored one, say. Then the first one has it again.
func TestPostgresNameAgain(t *testing.T) {
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	f := follow(t, openSettled(t, opts, direct))
	must(t, f.c.Create(t.Context(), newHost("kept")))
	f.caughtUp()
	server, err := testpostgres.Server()
	must(t, err)
	name := direct.Postgres.Database
	first, other := name+"_first", name+"_other"
	t.Cleanup(func() {
		for _, name := range []string{first, other} {
			must(t, testpostgres.Run(server, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`))
		}
	})
	change := func(statements ...string) {
		t.Helper()
		p.away(true)
		endSessions(t, direct)
		must(t, testpostgres.Run(server, statements...))
		p.away(false)
	}
	one := readHistory(t, direct)
	change(`CREATE DATABASE `+other+` OWNER `+direct.Postgres.User+` TEMPLATE `+name, `ALTER DATABASE `+name+` RENAME TO `+first, `ALTER DATABASE `+other+` RENAME TO `+name)
	f.beginsAgain()
	must(t, f.c.Create(t.Context(), newHost("gone")))
	f.caughtUp()
	before := readHistory(t, direct)
	change(`ALTER DATABASE `+name+` RENAME TO `+other, `ALTER DATABASE `+first+` RENAME TO `+name)
	loses(t, direct, one.history, before)
	f.beginsAgain()
	if names := hostNames(t, f.s); names != "kept" {
		t.Errorf("the hosts are %q", names)
	}
}

// TestPostgresRestartsElsewhere: the server starts again several times while a
// process cannot reach it, and another process begins a history each time.
// Everything that the first one has seen is there, so nothing counts as lost.
func TestPostgresRestartsElsewhere(t *testing.T) {
	server := startServer(t)
	direct := server.options()
	opts, p := throughProxy(t, direct)
	f := follow(t, openSettled(t, opts, direct))
	must(t, f.c.Create(t.Context(), newHost("kept")))
	f.caughtUp()
	p.away(true)
	for i := range 3 {
		before := readHistory(t, direct)
		must(t, server.Stop(i == 1))
		must(t, server.Start())
		s := openTest(t, direct)
		must(t, newClient(t, s).Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
		closeTest(t, s)
		wantHistory(t, before, readHistory(t, direct), false)
	}
	before := readHistory(t, direct)
	p.away(false)
	f.beginsAgain()
	must(t, f.c.Create(t.Context(), newHost("last"))) // which asks the same once more
	if after := readHistory(t, direct); after.history != before.history || after.lost != 0 {
		t.Errorf("%+v became %+v", before, after)
	}
	if names := hostNames(t, f.s); names != "host-0 host-1 host-2 kept last" {
		t.Errorf("the hosts are %q", names)
	}
}

// TestPostgresClockBehind: the clock of the server that has taken over is two
// hours behind. What counts as lost is still later than every write that is
// there, and than what was known before of lost writes.
func TestPostgresClockBehind(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	hour := time.Hour.Microseconds()
	for what, test := range map[string]struct {
		change string
		// known is the time that lost_at has to be later than.
		known func(now int64) int64
	}{
		"the last write":                      {`UPDATE meta SET origin = 'elsewhere'`, func(now int64) int64 { return now }},
		"what the database says":              {`UPDATE meta SET origin = 'elsewhere', lost_at = %d`, func(now int64) int64 { return now + hour }},
		"what the process has seen elsewhere": {`UPDATE meta SET origin = 'elsewhere'`, func(now int64) int64 { return now + hour }},
	} {
		t.Run(what, func(t *testing.T) {
			opts := postgresOptions(t)
			s := openSettled(t, opts, opts)
			hasLooked(t, s)
			must(t, newClient(t, s).Create(t.Context(), newHost("kept")))
			before := readHistory(t, opts)
			var now int64
			must(t, elsewhere(t, opts).QueryRowContext(t.Context(), `SELECT max(written) * 1000000 FROM commits`).Scan(&now))
			known := test.known(now)
			if test.change != `UPDATE meta SET origin = 'elsewhere'` {
				test.change = fmt.Sprintf(test.change, known)
			} else if known != now {
				d := postgresOf(s)
				d.seen.mu.Lock()
				d.seen.lostAt = time.UnixMicro(known)
				d.seen.mu.Unlock()
			}
			// The functions of a schema that comes before pg_catalog in the path
			// are found first.
			server, err := testpostgres.Server()
			must(t, err)
			server.Database = opts.Postgres.Database
			must(t, testpostgres.Run(server,
				`CREATE FUNCTION public.clock_timestamp() RETURNS timestamptz LANGUAGE sql AS $$ SELECT pg_catalog.clock_timestamp() - interval '2 hours' $$`,
				`ALTER ROLE `+opts.Postgres.User+` SET search_path = public, pg_catalog`,
				test.change))
			endSessions(t, opts)
			eventually(t, "a write is stored", func() bool { return newClient(t, s).Create(t.Context(), newHost("next")) == nil })
			after := readHistory(t, opts)
			wantHistory(t, before, after, true)
			if after.lost <= known {
				t.Errorf("writes are lost since %s, and it has to be later than %s", time.UnixMicro(after.lost), time.UnixMicro(known))
			}
			var written int64
			must(t, elsewhere(t, opts).QueryRowContext(t.Context(), `SELECT written * 1000000 FROM commits ORDER BY rev DESC LIMIT 1`).Scan(&written))
			if written >= now {
				t.Error("the clock is not behind: this test tests nothing")
			}
		})
	}
}

// TestPostgresCommitElsewhere: a COMMIT gets no answer, and when meshi asks
// about it, the address leads to a server that has never had the history of the
// write, for a moment. That one cannot say that the write is not stored. Were it
// believed, the write would begin again, and could be there twice.
func TestPostgresCommitElsewhere(t *testing.T) {
	old := startServer(t)
	standby := old.standby()
	direct := old.options()
	other := direct.on(standby)
	opts, p := throughProxy(t, direct)
	f := follow(t, openSettled(t, opts, direct))
	old.follows(standby)
	standby.takesOver()
	p.lead(other)
	p.cutAll()
	f.beginsAgain()
	p.script(func(message string) fault {
		if !commits(message) {
			return deliver
		}
		p.server = addressOf(*direct.Postgres) // as lead does, which would wait for this script
		return swallow
	})
	before := newestRevision(t, other)
	err := f.c.Create(t.Context(), newHost("robot-main-1"))
	p.script(nil)
	if !inprocess.IsUnknown(err) {
		t.Errorf("error %v, want one that says that the end is unknown", err)
	}
	if after := newestRevision(t, other); after != before+1 {
		t.Errorf("the revision %d became %d", before, after)
	}
	if n := query(t, testpostgres.Database(*direct.Postgres), `SELECT count(*)::text FROM objects`); n != "0" {
		t.Errorf("the write was made again on the other server: %s hosts", n)
	}
}
