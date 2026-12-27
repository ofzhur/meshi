// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// shorter sets one of the times that things may take until the test ends.
func shorter(t *testing.T, limit *time.Duration, to time.Duration) {
	t.Helper()
	old := *limit
	*limit = to
	t.Cleanup(func() { *limit = old })
}

// eventually waits until ok, which something in the background brings about.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after a minute still not: %s", what)
		}
	}
}

// newestRevision is the revision of the database, read past the store and
// past its proxy.
func newestRevision(t *testing.T, opts Options) (rev int64) {
	t.Helper()
	db, err := testpostgres.Open(databaseOf(opts.Postgres))
	must(t, err)
	defer func() { must(t, db.Close()) }()
	must(t, db.QueryRowContext(t.Context(), `SELECT rev FROM meta WHERE id = 1`).Scan(&rev))
	return rev
}

// openSettled is openTest that waits for the first compaction of the store.
// That is a write like others, and would meet what a proxy is told to do with
// those of the test. direct leads past the proxy.
func openSettled(t *testing.T, opts, direct Options) *Store {
	t.Helper()
	return settled(t, direct, func() *Store { return openTest(t, opts) })
}

// settled is openSettled for a store that open opens.
func settled(t *testing.T, direct Options, open func() *Store) *Store {
	t.Helper()
	db := elsewhere(t, direct)
	const noSuchTable = "42P01" // before the first start
	rows := func() (n int) {
		if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM commits`).Scan(&n); sqlState(err) != noSuchTable {
			must(t, err)
		}
		return n
	}
	before := rows()
	s := open()
	eventually(t, "the store has compacted its database", func() bool { return rows() > before })
	return s
}

// TestPostgresBrokenWrite cuts the connection at every message of every kind
// of write, one after the other. The write succeeds each time, and is done
// once: the revision counts it once.
func TestPostgresBrokenWrite(t *testing.T) {
	shorter(t, &repeatPause, 10*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	finalizers := []string{"meshi.zhurko.de/test"}
	for _, test := range []struct {
		what      string
		prepare   func(o *v1alpha1.MeshiHost) // before it is created, or nil for no object
		write     func(o *v1alpha1.MeshiHost) error
		revisions int64
	}{
		{"create", nil, func(o *v1alpha1.MeshiHost) error { return c.Create(t.Context(), o) }, 1},
		{"update", func(*v1alpha1.MeshiHost) {}, func(o *v1alpha1.MeshiHost) error {
			o.Spec.Description = "changed"
			return c.Update(t.Context(), o)
		}, 1},
		{"status patch", func(*v1alpha1.MeshiHost) {}, func(o *v1alpha1.MeshiHost) error {
			return c.Status().Patch(t.Context(), o, client.RawPatch(mergePatch, []byte(`{"status":{"provider":{"serverName":"changed"}}}`)))
		}, 1},
		{"delete", func(*v1alpha1.MeshiHost) {}, func(o *v1alpha1.MeshiHost) error { return c.Delete(t.Context(), o) }, 1},
		{"delete with a finalizer", func(o *v1alpha1.MeshiHost) { o.Finalizers = finalizers }, func(o *v1alpha1.MeshiHost) error { return c.Delete(t.Context(), o) }, 1},
		{"delete with dependents", func(*v1alpha1.MeshiHost) {}, func(o *v1alpha1.MeshiHost) error { return c.Delete(t.Context(), o) }, 3},
	} {
		for _, f := range []fault{cut, swallow} {
			places := 0
			for hit := true; hit; places++ {
				o := newHost(fmt.Sprintf("%s-%d-%d", strings.ReplaceAll(test.what, " ", "-"), f, places))
				if test.prepare != nil {
					test.prepare(o)
					must(t, c.Create(t.Context(), o))
				}
				for i := range test.revisions - 1 {
					dependent := newHost(fmt.Sprintf("%s-%d", o.Name, i))
					dependent.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(o, v1alpha1.GroupVersion.WithKind("MeshiHost"))}
					must(t, c.Create(t.Context(), dependent))
				}
				before, n := newestRevision(t, direct), 0
				hit = false
				p.script(func(string) fault {
					n++
					if n != places+1 {
						return deliver
					}
					hit = true
					return f
				})
				err := test.write(o)
				p.script(nil)
				if err != nil {
					t.Errorf("%s, fault %d at message %d: %v", test.what, f, places, err)
				}
				if after := newestRevision(t, direct); after != before+test.revisions {
					t.Errorf("%s, fault %d at message %d: the revision %d became %d", test.what, f, places, before, after)
				}
			}
			if places < 5 {
				t.Errorf("%s has %d messages: this test tests nothing", test.what, places)
			}
		}
	}
}

// TestPostgresBrokenAlways: a write whose connection breaks each time fails
// after its last attempt, and the client may count on it that nothing is
// stored.
func TestPostgresBrokenAlways(t *testing.T) {
	shorter(t, &repeatPause, 10*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	before, attempts := newestRevision(t, direct), 0
	p.script(func(message string) fault {
		if strings.Contains(message, "INSERT INTO objects") {
			attempts++
			return cut
		}
		return deliver
	})
	err := c.Create(t.Context(), newHost("robot-main-1"))
	p.script(nil)
	checkFailure(t, err, opts, log, http.StatusServiceUnavailable, "the server of the database cannot be reached", "a write begins again")
	if inprocess.IsUnknown(err) {
		t.Errorf("the end of the write is known: %v", err)
	}
	if after := newestRevision(t, direct); attempts != 1+maxRepeats || after != before {
		t.Errorf("%d attempts, and the revision %d became %d", attempts, before, after)
	}
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
}

// TestPostgresSilentCommit: a COMMIT without an answer is given up after its
// time, and the server is asked on another connection. Nothing cancels it.
func TestPostgresSilentCommit(t *testing.T) {
	shorter(t, &commitLimit, 200*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	before := newestRevision(t, direct)
	p.onCommit(silence)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	p.script(nil)
	if after := newestRevision(t, direct); after != before+1 {
		t.Errorf("the revision %d became %d", before, after)
	}
	if n := p.cancels.Load(); n != 0 {
		t.Errorf("%d statements were cancelled", n)
	}
	wantText(t, log.String(), "the database did not answer a COMMIT", `"stored"=true`)
	must(t, c.Create(t.Context(), newHost("robot-main-2")))
}

// TestPostgresOverrun: a COMMIT gets no answer, and is not stored. Before
// meshi can ask about it, another write is there. That says nothing about the
// first one, which begins again and is not lost.
//
// First, another server is there in place of the one that got the COMMIT, a
// standby without the last writes, say. Two databases play the two servers.
// So the transaction was committed (pg_xact_status) and is not there. The other
// write has begun a new history.
func TestPostgresOverrun(t *testing.T) {
	overrun(t, true, func(t *testing.T, direct Options, server testpostgres.Database) (commit func()) {
		name, standby := direct.Postgres.Database, direct.Postgres.Database+"_standby"
		t.Cleanup(func() { must(t, testpostgres.Run(server, `DROP DATABASE IF EXISTS `+standby+` WITH (FORCE)`)) })
		endSessions(t, direct)
		must(t, testpostgres.Run(server, `CREATE DATABASE `+standby+` OWNER `+direct.Postgres.User+` TEMPLATE `+name))
		before := newestRevision(t, direct)
		return func() {
			eventually(t, "the first server has the write", func() bool { return newestRevision(t, direct) == before+1 })
			endSessions(t, direct)
			must(t, testpostgres.Run(server, `ALTER DATABASE `+name+` RENAME TO `+name+`_old`, `ALTER DATABASE `+standby+` RENAME TO `+name,
				`ALTER DATABASE `+name+`_old RENAME TO `+standby))
		}
	}, swallow)
}

// alone is set in a run whose server nobody else uses meanwhile.
const alone = "MESHI_TEST_POSTGRES_ALONE"

// TestPostgresCrash is the same with a server that crashes when it gets the
// COMMIT, as when the kernel ends one of its processes. It starts again within
// a second, has forgotten the transaction, and gives its number and its
// revision to the next. Nobody has seen what is gone, and the history stays.
func TestPostgresCrash(t *testing.T) {
	if os.Getenv(alone) == "" && onPostgres() {
		t.Skip("this test lets the server crash, and other tests with it: it runs with " + alone + "=true")
	}
	// A change of the key waits for that long afterwards, and so do the tests of one.
	t.Cleanup(func() { time.Sleep(returnTime) })
	overrun(t, false, func(_ *testing.T, _ Options, server testpostgres.Database) (commit func()) {
		return func() { crash(t, server) }
	}, cut)
}

// crash has the kernel end a process of the server, whose superuser is given. All
// sessions end, and the server recovers by itself.
func crash(t *testing.T, server testpostgres.Database) {
	t.Helper()
	// The shell's parent is the process of this session.
	if err := testpostgres.Run(server, `COPY (SELECT 1) TO PROGRAM 'kill -9 $PPID'`); !broke(err) {
		t.Errorf("the server did not crash: %v", err)
	}
}

// overrun writes while something becomes of the server: prepare returns what
// is to happen when the COMMIT was sent, after which f happens to it. anew says
// that a new history begins then.
func overrun(t *testing.T, anew bool, prepare func(t *testing.T, direct Options, server testpostgres.Database) (commit func()), f fault) {
	t.Helper()
	shorter(t, &askLimit, time.Minute)
	shorter(t, &repeatPause, 10*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	server, err := testpostgres.Server()
	must(t, err)
	closeTest(t, openSettled(t, direct, direct)) // it makes the tables, and writes once
	commit := prepare(t, direct, server)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	c := newClient(t, openSettled(t, opts, direct))
	before := newestRevision(t, direct)
	sent := make(chan struct{})
	p.script(func(message string) fault {
		if !commits(message) || p.closed.Swap(true) {
			return deliver
		}
		close(sent)
		return f
	})
	answer := make(chan error, 1)
	go func() { answer <- c.Create(t.Context(), newHost("robot-main-1")) }()
	<-sent
	commit()
	var other *Store
	eventually(t, "another meshi writes", func() bool {
		if other == nil {
			if other, err = Open(t.Context(), direct); err != nil {
				return false
			}
		}
		return newClient(t, other).Create(t.Context(), newHost("robot-main-2")) == nil
	})
	defer closeTest(t, other)
	between := newestRevision(t, direct)
	if !anew && between != before+1 || anew && between < before+historyStep {
		t.Fatalf("the revision %d became %d: this test tests nothing", before, between)
	}
	p.script(nil)
	p.closed.Store(false)
	must(t, <-answer)
	wantText(t, log.String(), "the database did not answer a COMMIT", `"stored"=false`, "a write begins again")
	for _, name := range []string{"robot-main-1", "robot-main-2"} {
		must(t, newClient(t, other).Get(t.Context(), client.ObjectKeyFromObject(newHost(name)), newHost("")))
	}
	if after := newestRevision(t, direct); after != between+1 {
		t.Errorf("the revision %d became %d after the second write", between, after)
	}
}

// TestPostgresCommits: a compaction deletes what is old in the table commits,
// and a write that may be among it has an unknown end. It is not said to be
// lost, and does not begin again.
func TestPostgresCommits(t *testing.T) {
	shorter(t, &askLimit, time.Minute)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	c := newClient(t, openSettled(t, opts, direct))
	other := openSettled(t, direct, direct)
	kept := func() (n int) {
		t.Helper()
		must(t, other.readers.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM commits`).Scan(&n))
		return n
	}
	for i := range 5 {
		must(t, c.Create(t.Context(), newHost(fmt.Sprintf("before-%d", i))))
	}
	must(t, other.compact(t.Context(), time.Hour, time.Hour))
	if n := kept(); n < 6 {
		t.Errorf("%d rows are left of 6 or more that are some seconds old", n)
	}

	before := newestRevision(t, direct)
	p.script(func(message string) fault {
		if commits(message) {
			p.closed.Store(true)
			return swallow
		}
		return deliver
	})
	answer := make(chan error, 1)
	go func() { answer <- c.Create(t.Context(), newHost("robot-main-1")) }()
	eventually(t, "the server has the write", func() bool { return newestRevision(t, direct) == before+1 })
	must(t, newClient(t, other).Create(t.Context(), newHost("robot-main-2")))
	must(t, other.compact(t.Context(), -time.Minute, time.Hour))
	if n := kept(); n != 2 { // of the last write, and of the compaction
		t.Errorf("%d rows are left, want 2", n)
	}
	p.script(nil)
	p.closed.Store(false)
	if err := <-answer; !inprocess.IsUnknown(err) {
		t.Errorf("error %v, want one that says that nobody knows the end", err)
	}
	wantText(t, log.String(), "keeps nothing any more about the writes of that time")
	if after := newestRevision(t, direct); after != before+2 {
		t.Errorf("the revision %d became %d after two writes", before, after)
	}
}

// TestPostgresOddAnswer: an answer to COMMIT that is none proves nothing. The
// server is asked, as when there is no answer.
func TestPostgresOddAnswer(t *testing.T) {
	const ready = "Z\x00\x00\x00\x05I"
	for what, answer := range map[string]string{
		"nothing but the end":        ready,
		"the tag of something else":  "C\x00\x00\x00\x0dUPDATE 1\x00" + ready,
		"an answer without its text": "C\x00\x00\x00\x05\x00" + ready,
	} {
		t.Run(what, func(t *testing.T) {
			log := &logLines{}
			direct := postgresOptions(t)
			opts, p := throughProxy(t, direct)
			opts.Log = log.logger()
			c := newClient(t, openSettled(t, opts, direct))
			before := newestRevision(t, direct)
			p.lies = []byte(answer)
			p.onCommit(lie)
			must(t, c.Create(t.Context(), newHost("robot-main-1")))
			p.script(nil)
			wantText(t, log.String(), "the database did not answer a COMMIT", `"stored"=true`)
			if after := newestRevision(t, direct); after != before+1 {
				t.Errorf("the revision %d became %d", before, after)
			}
			must(t, c.Create(t.Context(), newHost("robot-main-2")))
		})
	}
}

// TestPostgresOwnTime: a client whose own time ends during the COMMIT learns
// that the write may be stored, for the store answers before that.
func TestPostgresOwnTime(t *testing.T) {
	shorter(t, &commitLimit, 5*time.Second)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	p.onCommit(silence)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := c.Create(ctx, newHost("robot-main-1"))
	if !inprocess.IsUnknown(err) || inprocess.FailureMessage(err) != inprocess.UnknownMessage {
		t.Errorf("error %v, and people read %q", err, inprocess.FailureMessage(err))
	}
	p.script(nil)
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")))

	for own, want := range map[time.Duration]time.Duration{time.Hour: writeLimit, 10 * time.Second: 9 * time.Second, time.Second: 900 * time.Millisecond} {
		ctx, cancel := context.WithTimeout(t.Context(), own)
		limited, done := s.limited(ctx, accessWrite)
		end, _ := limited.Deadline()
		if left := time.Until(end); left > want {
			t.Errorf("of its %s, a client's write may take %s, want %s", own, left, want)
		}
		done()
		cancel()
	}
}

// TestPostgresUnknownEnd: when the server cannot be asked either, the client
// learns that nobody knows the end, and the watches get the object as soon
// as it is known.
func TestPostgresUnknownEnd(t *testing.T) {
	shorter(t, &askLimit, 200*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	before := newHost("before")
	must(t, c.Create(t.Context(), before))
	w := hostWatch(t, c, before.ResourceVersion)

	p.script(func(message string) fault {
		if commits(message) {
			p.closed.Store(true)
			return swallow
		}
		return deliver
	})
	err := c.Create(t.Context(), newHost("robot-main-1"))
	if !inprocess.IsUnknown(err) || !inprocess.IsFailure(err) {
		t.Errorf("error %v, want one that says that nobody knows the end", err)
	}
	checkFailure(t, err, opts, log, http.StatusServiceUnavailable, "did not say whether the change was stored", "nobody knows whether the write was stored")
	p.script(nil)
	p.away(false)
	if e := nextEvent(t, w); e.Type != watch.Added || e.Object.(*v1alpha1.MeshiHost).Name != "robot-main-1" {
		t.Errorf("event %+v", e)
	}
	eventually(t, "the log tells the end", func() bool { return strings.Contains(log.String(), `"stored"=true`) })
	if n := p.cancels.Load(); n != 0 {
		t.Errorf("%d statements were cancelled", n)
	}
}

// TestPostgresAbsences: a process knows when it could not reach the database,
// and nothing was away for the one that could.
func TestPostgresAbsences(t *testing.T) {
	shorter(t, &lookInterval, 50*time.Millisecond)
	shorter(t, &lookAlone, 20*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s, other := openTest(t, opts), openTest(t, direct)
	if got := s.Absences(); len(got) != 0 {
		t.Fatalf("at first it was away %v", got)
	}
	for n := range 2 {
		cut := time.Now()
		p.away(true)
		eventually(t, "it is away", func() bool { return len(s.Absences()) == n+1 })
		for range 2 {
			now := time.Now()
			if a := s.Absences(); len(a) != n+1 || a[n][0].After(now) || a[n][0].Before(cut.Add(-time.Minute)) || a[n][1].Before(now) {
				t.Errorf("cut at %s, at %s it has been away %v", cut, now, a)
			}
			time.Sleep(20 * time.Millisecond)
		}
		back := time.Now()
		p.away(false)
		eventually(t, "it is back", func() bool { a := s.Absences(); return a[n] == s.Absences()[n] })
		if a := s.Absences(); a[n][0].After(cut.Add(time.Minute)) || a[n][1].Before(back) {
			t.Errorf("cut at %s, back at %s, and it was away %v", cut, back, a)
		}
		must(t, newClient(t, s).Create(t.Context(), newHost(fmt.Sprintf("host-%d", n))))
	}
	if a := s.Absences(); len(a) != 2 || a[1][0].Before(a[0][1]) {
		t.Errorf("in the end it was away %v", a)
	}
	if got := other.Absences(); len(got) != 0 {
		t.Errorf("another process that was not cut off: %v", got)
	}
}

// TestPostgresImpatientClient: a client that leaves during the COMMIT does
// not end it, and what it has written reaches the watches.
func TestPostgresImpatientClient(t *testing.T) {
	shorter(t, &commitLimit, 500*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	before := newHost("before")
	must(t, c.Create(t.Context(), before))
	w := hostWatch(t, c, before.ResourceVersion)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	p.script(func(message string) fault {
		if commits(message) {
			leave()
			return silence
		}
		return deliver
	})
	if err := c.Create(ctx, newHost("robot-main-1")); err == nil {
		t.Error("the write of a client that had left succeeded")
	}
	p.script(nil)
	if e := nextEvent(t, w); e.Type != watch.Added || e.Object.(*v1alpha1.MeshiHost).Name != "robot-main-1" {
		t.Errorf("event %+v", e)
	}
	if n := p.cancels.Load(); n != 0 {
		t.Errorf("%d statements were cancelled", n)
	}
}

// TestPostgresRandomBreaks: many writes at once over a connection that
// breaks at any moment, and to a server that is out of reach now and then.
// What was answered is stored, once; what failed is not; and only an answer
// that says so leaves it open.
func TestPostgresRandomBreaks(t *testing.T) {
	shorter(t, &repeatPause, 10*time.Millisecond)
	shorter(t, &askLimit, 50*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	before := newestRevision(t, direct)
	p.script(func(message string) fault {
		switch n := rand.N(100); {
		case commits(message) && n < 5:
			p.closed.Store(true)
			time.AfterFunc(150*time.Millisecond, func() { p.closed.Store(false) })
			return swallow
		case commits(message) && n < 25:
			return swallow
		case n < 4:
			return cut
		}
		return deliver
	})
	var mu sync.Mutex
	stored, failed, unknown := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var writers sync.WaitGroup
	for i := range 6 {
		writers.Go(func() {
			for n, mine := 0, 0; mine < 40; n++ {
				name := fmt.Sprintf("host-%d-%d", i, n)
				err := c.Create(t.Context(), newHost(name))
				mu.Lock()
				switch {
				case err == nil:
					stored[name] = true
					mine++
				case inprocess.IsUnknown(err):
					unknown[name] = true
				case inprocess.IsFailure(err):
					failed[name] = true
				default:
					t.Errorf("%s: %v", name, err) // that it is there already, say
				}
				mu.Unlock()
				if err != nil {
					time.Sleep(20 * time.Millisecond)
				}
			}
		})
	}
	writers.Wait()
	p.script(nil)
	p.away(false)
	closeTest(t, s) // it waits for the ends that are being found out
	after := newestRevision(t, direct)

	var list v1alpha1.MeshiHostList
	must(t, newClient(t, openTest(t, opts)).List(t.Context(), &list))
	there := 0
	for _, o := range list.Items {
		if failed[o.Name] {
			t.Errorf("%s is stored, and its client was told that it is not", o.Name)
		}
		if stored[o.Name] {
			there++
		}
	}
	if there != len(stored) {
		t.Errorf("%d of %d writes that were answered are stored", there, len(stored))
	}
	if got := int(after - before); got != len(list.Items) {
		t.Errorf("%d revisions for %d hosts", got, len(list.Items))
	}
	if len(failed) == 0 || len(unknown) == 0 {
		t.Errorf("%d writes stored, %d not, %d unknown: this test tests nothing", len(stored), len(failed), len(unknown))
	}
}

// standbyServer is the server of a test, whose superuser says which standbys
// the COMMITs of the test's database wait for.
type standbyServer struct {
	t        *testing.T
	super    *sql.DB
	database string
}

func newStandbyServer(t *testing.T, opts Options) *standbyServer {
	t.Helper()
	server, err := testpostgres.Server()
	must(t, err)
	super, err := testpostgres.Open(server)
	must(t, err)
	t.Cleanup(func() { must(t, super.Close()) })
	s := &standbyServer{t, super, opts.Postgres.Database}
	s.run(`SET synchronous_commit = local`)
	s.run(`SELECT pg_advisory_lock(1936030319)`) // another run of such a test on the same server
	s.run(`ALTER DATABASE ` + s.database + ` SET synchronous_commit = on`)
	return s
}

func (s *standbyServer) run(stmt string) {
	s.t.Helper()
	_, err := s.super.Exec(stmt)
	must(s.t, err)
}

// standbys sets their names. "" is for none.
func (s *standbyServer) standbys(names string) {
	s.t.Helper()
	s.run(`ALTER SYSTEM SET synchronous_standby_names = '` + names + `'`)
	s.run(`SELECT pg_reload_conf()`)
	eventually(s.t, "the server has its new setting", func() bool {
		var now string
		must(s.t, s.super.QueryRow(`SHOW synchronous_standby_names`).Scan(&now))
		return now == names
	})
	time.Sleep(200 * time.Millisecond) // the other sessions read it too
}

// waiting is how many COMMITs wait for a standby, and the process of one.
func (s *standbyServer) waiting() (n, pid int) {
	s.t.Helper()
	must(s.t, s.super.QueryRow(`SELECT count(*), coalesce(max(pid), 0) FROM pg_stat_activity WHERE datname = $1 AND wait_event = 'SyncRep'`, s.database).Scan(&n, &pid))
	return n, pid
}

// TestPostgresNoStandby: a server that waits for a standby which is not
// there answers no COMMIT. Writes end with a word about it, nothing cancels
// what waits, reads go on, and when the server goes on the watches get what
// was stored.
func TestPostgresNoStandby(t *testing.T) {
	shorter(t, &commitLimit, 300*time.Millisecond)
	shorter(t, &askLimit, 300*time.Millisecond)
	shorter(t, &lockTimeout, 300*time.Millisecond)
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	server := newStandbyServer(t, opts)
	s := openTest(t, opts)
	c := newClient(t, s)
	before := newHost("before")
	must(t, c.Create(t.Context(), before))
	w := hostWatch(t, c, before.ResourceVersion)
	defer server.standbys("")
	server.standbys("nobody")

	err := c.Create(t.Context(), newHost("robot-main-1"))
	if !inprocess.IsUnknown(err) {
		t.Fatalf("error %v, want one that says that nobody knows the end", err)
	}
	if n, _ := server.waiting(); n != 1 {
		t.Errorf("%d transactions wait for the standby, want 1", n)
	}
	checkFailure(t, c.Create(t.Context(), newHost("robot-main-2")), opts, log, http.StatusServiceUnavailable, "the write before this one does not end", "SyncRep")
	var list v1alpha1.MeshiHostList
	must(t, c.List(t.Context(), &list))
	if len(list.Items) != 1 {
		t.Errorf("a list has %d hosts before the COMMIT has ended", len(list.Items))
	}
	if n, _ := server.waiting(); n != 1 {
		t.Errorf("%d transactions wait for the standby after some time, want 1", n)
	}

	server.standbys("")
	if e := nextEvent(t, w); e.Type != watch.Added || e.Object.(*v1alpha1.MeshiHost).Name != "robot-main-1" {
		t.Errorf("event %+v", e)
	}
	must(t, c.Create(t.Context(), newHost("robot-main-2")))
}

// TestPostgresStandbyLacksIt: a COMMIT waits for a standby, and the wait is
// broken off, by an administrator or a restart. The server has the write then,
// and shows it, but no standby has it: one that takes over would lose it. So
// it does not count as stored before the server has a standby again, or needs
// none. The question about it waits in the same way, and is broken off too.
func TestPostgresStandbyLacksIt(t *testing.T) {
	for what, breaks := range map[string]string{
		"the session is ended":    `SELECT pg_terminate_backend(%d, 10000)`,
		"the COMMIT is cancelled": `SELECT pg_cancel_backend(%d)`, // whose answer is COMMIT, with a warning
	} {
		t.Run(what, func(t *testing.T) {
			shorter(t, &askLimit, 300*time.Millisecond)
			log := &logLines{}
			opts := postgresOptions(t)
			opts.Log = log.logger()
			server := newStandbyServer(t, opts)
			c := newClient(t, openTest(t, opts))
			before := newHost("before")
			must(t, c.Create(t.Context(), before))
			w := hostWatch(t, c, before.ResourceVersion)
			defer server.standbys("")
			server.standbys("nobody")

			answer := make(chan error, 1)
			go func() { answer <- c.Create(t.Context(), newHost("robot-main-1")) }()
			last := 0
			next := func(what string) {
				t.Helper()
				eventually(t, what+" waits for the standby", func() bool {
					n, pid := server.waiting()
					if n != 1 || pid == last {
						return false
					}
					last = pid
					return true
				})
			}
			next("the write")
			server.run(fmt.Sprintf(breaks, last))
			next("the question")
			server.run(fmt.Sprintf(breaks, last))
			next("the next question")
			if err := <-answer; !inprocess.IsUnknown(err) {
				t.Errorf("error %v, want one that says that nobody knows the end", err)
			}
			must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost(""))) // else this test tests nothing
			if text := log.String(); !strings.Contains(text, "the database did not answer a COMMIT") || strings.Contains(text, "asked the database about the COMMIT") {
				t.Errorf("without the standby the log says\n%s", text)
			}

			server.standbys("")
			eventually(t, "the log tells the end", func() bool { return strings.Contains(log.String(), `"stored"=true`) })
			if e := nextEvent(t, w); e.Type != watch.Added || e.Object.(*v1alpha1.MeshiHost).Name != "robot-main-1" {
				t.Errorf("event %+v", e)
			}
			must(t, c.Create(t.Context(), newHost("robot-main-2")))
		})
	}
}

// TestPostgresWatchEnd: a watch whose time ends while it waits for the
// database ends as any other, and nobody hears of a failure.
func TestPostgresWatchEnd(t *testing.T) {
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	c := newClient(t, openSettled(t, opts, direct))
	reads := 0
	p.script(func(message string) fault {
		if strings.HasPrefix(message, "QBEGIN ISOLATION LEVEL REPEATABLE READ") {
			reads++
			return silence
		}
		return deliver
	})
	second := int64(1)
	w, err := c.Watch(t.Context(), &v1alpha1.MeshiHostList{}, &client.ListOptions{Raw: &metav1.ListOptions{TimeoutSeconds: &second}})
	must(t, err)
	defer w.Stop()
	for e := range w.ResultChan() {
		t.Errorf("event %+v", e)
	}
	p.script(nil)
	if reads != 1 {
		t.Errorf("%d reads: this test tests nothing", reads)
	}
	if text := log.String(); strings.Contains(text, "did not answer") || strings.Contains(text, "failed") {
		t.Errorf("the log says\n%s", text)
	}
}

// TestPostgresLockHeld: another program that keeps the lock of the writes
// makes them fail after a while. The log names its session, and reads go on.
func TestPostgresLockHeld(t *testing.T) {
	shorter(t, &lockTimeout, 200*time.Millisecond)
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	tx, err := elsewhere(t, opts).BeginTx(t.Context(), nil)
	must(t, err)
	var pid, rev int
	must(t, tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid(), rev FROM meta WHERE id = 1 FOR UPDATE`).Scan(&pid, &rev))
	checkFailure(t, c.Create(t.Context(), newHost("robot-main-2")), opts, log, http.StatusServiceUnavailable, "the write before this one does not end", fmt.Sprintf("%d (", pid))
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-1")), newHost("")))
	must(t, tx.Rollback())
	must(t, c.Create(t.Context(), newHost("robot-main-2")))
}

// TestPostgresRestart: the server ends all sessions at once, as when it
// starts again. The next write succeeds by itself, and the watch goes on. A
// read does not begin again by itself. It can fail as long as there are
// connections of which nobody has noticed that they are broken.
func TestPostgresRestart(t *testing.T) {
	opts := postgresOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	w := hostWatch(t, c, "")
	for i := range 3 {
		endSessions(t, opts)
		o := newHost(fmt.Sprintf("robot-main-%d", i))
		must(t, c.Create(t.Context(), o))
		eventually(t, "a read succeeds", func() bool {
			err := c.Get(t.Context(), client.ObjectKeyFromObject(o), o)
			if err != nil && !inprocess.IsFailure(err) {
				t.Fatal(err)
			}
			return err == nil
		})
		if e := nextEvent(t, w); e.Type != watch.Added || e.Object.(*v1alpha1.MeshiHost).Name != o.Name {
			t.Errorf("event %+v", e)
		}
	}
}

// TestPostgresRefuses are answers of the server that leave meshi outside.
func TestPostgresRefuses(t *testing.T) {
	for _, test := range []struct{ what, change, want, cause string }{
		{"too many connections", `ALTER ROLE %s CONNECTION LIMIT 0`, "the server of the database has too many connections", "SQLSTATE 53300"},
		{"another password", `ALTER ROLE %s PASSWORD 'another'`, "the server of the database does not let meshi in", "SQLSTATE 28P01"},
		{"no writes", `ALTER ROLE %s SET default_transaction_read_only = on`, "the server of the database takes no writes", "read only"},
	} {
		t.Run(test.what, func(t *testing.T) {
			log := &logLines{}
			opts := postgresOptions(t)
			opts.Log = log.logger()
			s := openTest(t, opts)
			c := newClient(t, s)
			server, err := testpostgres.Server()
			must(t, err)
			must(t, testpostgres.Run(server, fmt.Sprintf(test.change, opts.Postgres.User)))
			endSessions(t, opts)
			checkFailure(t, c.Create(t.Context(), newHost("robot-main-1")), opts, log, http.StatusServiceUnavailable, test.want, test.cause)
			if strings.Contains(log.String(), opts.Postgres.Password) {
				t.Error("the log has the password")
			}
		})
	}
}

// TestPostgresCompactionClock: what is old enough to be forgotten is decided
// by the clock that the rows have their time from, and that is the server's.
// Here it is two hours behind.
func TestPostgresCompactionClock(t *testing.T) {
	opts := postgresOptions(t)
	must(t, testpostgres.Run(databaseOf(opts.Postgres),
		`CREATE FUNCTION public.clock_timestamp() RETURNS timestamptz LANGUAGE sql AS $$ SELECT pg_catalog.clock_timestamp() - interval '2 hours' $$`,
		`ALTER ROLE `+opts.Postgres.User+` SET search_path = public, pg_catalog`))
	s := openTest(t, opts)
	c := newClient(t, s)
	for _, o := range []client.Object{newHost("robot-main-1"), newCoreEvent("robot-main-1.1")} {
		must(t, c.Create(t.Context(), o))
	}
	var written int64
	must(t, s.readers.QueryRowContext(t.Context(), `SELECT written FROM objects WHERE kind = 'events'`).Scan(&written))
	if age := time.Since(time.Unix(written, 0)); age < 119*time.Minute || age > 121*time.Minute {
		t.Fatalf("the event is %s old: this test tests nothing", age)
	}
	must(t, c.Delete(t.Context(), newHost("robot-main-1")))
	count := func() (n int) {
		t.Helper()
		must(t, s.readers.QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM tombstones) + (SELECT COUNT(*) FROM objects WHERE kind = 'events')`).Scan(&n))
		return n
	}
	must(t, s.compact(t.Context(), time.Hour, time.Hour))
	if n := count(); n != 2 {
		t.Errorf("%d of a deletion and an event are left after some seconds", n)
	}
	must(t, s.compact(t.Context(), -time.Minute, -time.Minute))
	if n := count(); n != 0 {
		t.Errorf("%d of a deletion and an event are left after their time", n)
	}
}
