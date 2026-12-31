// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package leader

import (
	"context"
	sqldriver "database/sql/driver"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/stdlib"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/util/retry"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

const namespace, name = "meshi", "leader"

// open opens a new database, on PostgreSQL in a run for that. The leaders of a
// test share the store: what keeps them apart does not know of processes.
func open(t *testing.T) (*sqlstore.Store, testpostgres.Database) {
	t.Helper()
	crds, err := fs.Sub(crd.Bases, "bases")
	must(t, err)
	dir := t.TempDir()
	opts := sqlstore.Options{File: filepath.Join(dir, "meshi.db"), KeyFile: filepath.Join(dir, "meshi.key"), CRDs: crds}
	var db testpostgres.Database
	if testenv.Database() == testenv.Postgres {
		var drop func() error
		db, drop, err = testpostgres.Create()
		must(t, err)
		t.Cleanup(func() { must(t, drop()) })
		opts.File, opts.Postgres = "", testenv.Server(db)
	}
	s, err := sqlstore.Open(t.Context(), opts)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s, db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("after a minute still not: %s", what)
		}
	}
}

// candidate is a process that takes part in the election.
type candidate struct {
	*Leader
	t     *testing.T
	store *sqlstore.Store

	mu    sync.Mutex
	log   strings.Builder
	exits []int
	// later is how much its wall clock is ahead of the true time.
	later time.Duration

	stop    context.CancelFunc
	elector sync.WaitGroup
}

// fast are times with which a test takes seconds. A renewal may be late by
// some of them, as the machine has other things to do.
var fast = DefaultTimes.Divided(15)

func stand(t *testing.T, s *sqlstore.Store, change func(o *Options)) *candidate {
	t.Helper()
	c := &candidate{t: t, store: s}
	opts := Options{Store: s, Namespace: namespace, Name: name, Times: fast, Log: c.logger(), Exit: func(code int) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.exits = append(c.exits, code)
	}}
	if change != nil {
		change(&opts)
	}
	l, err := New(opts)
	must(t, err)
	l.clock = func() instant {
		c.mu.Lock()
		defer c.mu.Unlock()
		i := now()
		i.wall = i.wall.Add(c.later)
		return i
	}
	c.Leader = l
	return c
}

// sleep puts its wall clock forward.
func (c *candidate) sleep(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.later += d
}

func (c *candidate) logger() logr.Logger {
	return funcr.New(func(_, args string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.log.WriteString(args + "\n")
	}, funcr.Options{})
}

func (c *candidate) logged() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.log.String()
}

func (c *candidate) ended() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.exits...)
}

// run begins to take part, as controller-runtime does it.
func (c *candidate) run() {
	c.t.Helper()
	lock, err := c.Lock()
	must(c.t, err)
	e, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: lock, LeaseDuration: c.opts.Times.Lease, RenewDeadline: c.opts.Times.Renewal, RetryPeriod: c.opts.Times.Retry,
		Callbacks: leaderelection.LeaderCallbacks{OnStartedLeading: func(context.Context) {}, OnStoppedLeading: func() {}},
	})
	must(c.t, err)
	ctx, stop := context.WithCancel(context.Background())
	c.stop = stop
	c.elector.Go(func() { e.Run(ctx) })
	c.t.Cleanup(c.quit)
}

// quit ends the part in the election, and gives nothing back.
func (c *candidate) quit() {
	c.stop()
	c.elector.Wait()
}

func (c *candidate) leads() bool { return c.Check() == nil }

func (c *candidate) lastRenewal() instant {
	c.Leader.mu.Lock()
	defer c.Leader.mu.Unlock()
	return c.renewed
}

// holder is whom the Lease names.
func holder(t *testing.T, s *sqlstore.Store) string {
	t.Helper()
	c, err := kubernetes.NewForConfig(s.RESTConfig("test"))
	must(t, err)
	lease, err := c.CoordinationV1().Leases(namespace).Get(t.Context(), name, metav1.GetOptions{})
	must(t, err)
	return *lease.Spec.HolderIdentity
}

// renew renews the Lease for whoever holds it. An elector that was stopped in the
// middle of a renewal may have that stored in between.
func renew(t *testing.T, s *sqlstore.Store) {
	t.Helper()
	c, err := kubernetes.NewForConfig(s.RESTConfig("test"))
	must(t, err)
	must(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		lease, err := c.CoordinationV1().Leases(namespace).Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now()}
		_, err = c.CoordinationV1().Leases(namespace).Update(t.Context(), lease, metav1.UpdateOptions{})
		return err
	}))
}

type roundTripper func(r *http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// write writes a Secret with ctx.
func write(t *testing.T, s *sqlstore.Store, ctx context.Context, name string) error {
	t.Helper()
	c, err := kubernetes.NewForConfig(s.RESTConfig("test"))
	must(t, err)
	_, err = c.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
	return err
}

// TestTimes: the leader has ended before another one can lead, a minute
// without a database does not end it, and the Lease has whole seconds in the
// tests too.
func TestTimes(t *testing.T) {
	d := DefaultTimes
	if d.Lease != 90*time.Second || d.Renewal != 75*time.Second || d.Retry != 5*time.Second {
		t.Errorf("the times are %+v", d)
	}
	if d.Lease-d.Renewal < d.request() || d.Renewal < time.Minute+d.request()+d.Retry {
		t.Errorf("the times %+v do not go together with requests of %s", d, d.request())
	}
	for _, by := range []int{10, 15} {
		if got := d.Divided(by); got.Lease%time.Second != 0 || got.Lease*time.Duration(by) != d.Lease {
			t.Errorf("divided by %d: %+v", by, got)
		}
	}
}

// TestInstant: the clock that says more counts.
func TestInstant(t *testing.T) {
	at := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	begin := instant{monotonic: time.Hour, wall: at}
	for _, c := range []struct {
		what            string
		monotonic, wall time.Duration
		want            time.Duration
	}{
		{"both", time.Minute, time.Minute, time.Minute},
		{"the machine slept", time.Second, time.Hour, time.Hour},
		{"somebody has set the clock back", time.Minute, -time.Hour, time.Minute},
	} {
		if got := (instant{begin.monotonic + c.monotonic, at.Add(c.wall)}).since(begin); got != c.want {
			t.Errorf("%s: %s, want %s", c.what, got, c.want)
		}
	}
	if n := now(); n.since(n) != 0 || n.wall.String() != n.wall.Round(0).String() {
		t.Errorf("now is %+v", n)
	}
}

// TestHandBack: one of two leads, the other one waits, and leads as soon as the
// first one gives the lead back. Only the leader may do what is the leader's.
func TestHandBack(t *testing.T) {
	s, _ := open(t)
	first, second := stand(t, s, nil), stand(t, s, nil)
	var late atomic.Bool
	first.config.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return roundTripper(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPut && late.CompareAndSwap(true, false) {
				renew(t, s)
				time.Sleep(2 * fast.request()) // on a machine that has much else to do
			}
			return next.RoundTrip(r)
		})
	})
	if first.Holder() == second.Holder() {
		t.Fatalf("both are %s", first.Holder())
	}
	if first.Check() == nil || !first.Since().IsZero() {
		t.Error("it leads before the election")
	}
	if err := write(t, s, first.Context(t.Context()), "early"); !apierrors.IsServiceUnavailable(err) || len(first.ended()) != 0 {
		t.Errorf("a write before the election: %v, and the process ended: %v", err, first.ended())
	}
	first.run()
	eventually(t, "the first one leads", first.leads)
	second.run()
	must(t, write(t, s, first.Context(t.Context()), "first"))
	if err := write(t, s, second.Context(t.Context()), "second"); !apierrors.IsServiceUnavailable(err) {
		t.Errorf("a write of one that does not lead: %v", err)
	}
	// It stays the leader for longer than one Lease.
	time.Sleep(fast.Lease + fast.Retry)
	if !first.leads() || second.leads() || !second.Since().IsZero() {
		t.Fatalf("the first one leads: %t, the second one: %t", first.leads(), second.leads())
	}
	// Whoever waits and stops leaves the Lease alone.
	third := stand(t, s, nil)
	third.run()
	third.quit()
	third.HandBack()
	if h := holder(t, s); h != first.Holder() {
		t.Fatalf("the Lease names %s, want %s", h, first.Holder())
	}

	first.quit()
	late.Store(true) // the last renewal is stored while the Lease goes back
	first.HandBack()
	given := time.Now()
	if late.Load() {
		t.Error("nothing was renewed meanwhile")
	}
	if first.leads() {
		t.Error("it leads after it has handed the lead back")
	}
	if err := write(t, s, first.Context(t.Context()), "late"); !apierrors.IsServiceUnavailable(err) {
		t.Errorf("a write after that: %v", err)
	}
	eventually(t, "the second one leads", second.leads)
	if d := time.Since(given); d >= fast.Lease {
		t.Errorf("the next one led after %s: it has waited for the end of the Lease", d)
	}
	if len(first.ended())+len(second.ended()) != 0 {
		t.Errorf("a process has ended: %v %v", first.ended(), second.ended())
	}
	if log := first.logged(); !strings.Contains(log, "this meshi leads now") || !strings.Contains(log, "handed the lead back") {
		t.Errorf("the log says:\n%s", log)
	}
}

// TestHandBackUnknown: a process that is stopped before it hears that it has the
// Lease gives that back too.
func TestHandBackUnknown(t *testing.T) {
	s, _ := open(t)
	c := stand(t, s, nil)
	c.config.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return roundTripper(func(r *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(r)
			if r.Method == http.MethodPost && err == nil {
				_ = resp.Body.Close()
				c.stop()
				return nil, errors.New("the answer got lost")
			}
			return resp, err
		})
	})
	c.run()
	c.elector.Wait()
	if h := holder(t, s); h != c.Holder() || c.leads() {
		t.Fatalf("the Lease names %q, want %s, which does not know it: %t", h, c.Holder(), !c.leads())
	}
	c.HandBack()
	if h := holder(t, s); h != "" {
		t.Errorf("the Lease names %q still", h)
	}
}

// wantEnded: the process of c has ended once, for why, and never touched the
// Lease after that.
func wantEnded(t *testing.T, c *candidate, why string) {
	t.Helper()
	eventually(t, "the process ends", func() bool { return len(c.ended()) > 0 })
	c.quit()
	before := holder(t, c.store)
	c.HandBack()
	if h := holder(t, c.store); h != before {
		t.Errorf("a leader that has lost has changed the holder of the Lease from %q to %q", before, h)
	}
	if err := c.Check(); !errors.Is(err, errNotLeading) {
		t.Errorf("it still leads: %v", err)
	}
	if e := c.ended(); len(e) != 1 || e[0] != 1 {
		t.Errorf("it has ended with %v, want 1 once", e)
	}
	if log := c.logged(); strings.Count(log, "meshi ends at once, for it has lost the lead") != 1 || !strings.Contains(log, why) {
		t.Errorf("the log says:\n%s\nwant %q", log, why)
	}
}

// TestSlept: a leader whose last renewal is too long ago ends, by itself and
// when somebody asks, also when only the wall clock tells.
func TestSlept(t *testing.T) {
	s, _ := open(t)
	c := stand(t, s, nil)
	c.run()
	eventually(t, "it leads", c.leads)
	c.sleep(fast.Renewal)
	if err := c.Check(); err == nil || !strings.Contains(err.Error(), "its last renewal of the Lease began") {
		t.Errorf("the first question after that says: %v", err)
	}
	wantEnded(t, c, "its last renewal of the Lease began")

	// Nobody asks.
	c = stand(t, s, nil)
	c.run()
	eventually(t, "it leads", c.leads)
	c.quit() // no renewal any more
	wantEnded(t, c, "its last renewal of the Lease began")
	if d := now().since(c.renewed); d < fast.Renewal || d > fast.Renewal+10*time.Second {
		t.Errorf("it ended %s after its last renewal, want %s", d, fast.Renewal)
	}
}

// TestSlowAnswers: the time of the watchdog runs from the start of a renewal, and
// not from its answer: the others count from when it was stored.
func TestSlowAnswers(t *testing.T) {
	s, _ := open(t)
	c := stand(t, s, nil)
	var writes atomic.Int32
	var last instant // when the write before this one began
	c.config.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return roundTripper(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet {
				renewed := c.lastRenewal()
				if n := writes.Add(1); n > 1 && renewed.wall.After(last.wall) {
					t.Errorf("write %d of the Lease counts from %s after its start", n-1, renewed.wall.Sub(last.wall))
				}
				last = c.clock()
				c.sleep(time.Second)
			}
			return next.RoundTrip(r)
		})
	})
	c.run()
	eventually(t, "it has renewed the Lease", func() bool { return writes.Load() > 3 })
	if !c.leads() {
		t.Errorf("it leads no more: %s", c.logged())
	}
}

// TestTaken: another process has taken the lead. The one that has led ends with
// the first thing that it asks the database, whatever that is.
func TestTaken(t *testing.T) {
	for what, ask := range map[string]func(t *testing.T, c *candidate){
		"it renews": func(_ *testing.T, c *candidate) { c.run() },
		"it writes": func(t *testing.T, c *candidate) {
			if err := write(t, c.store, c.Context(t.Context()), "late"); !apierrors.IsServiceUnavailable(err) {
				t.Errorf("the write says %v", err)
			}
		},
	} {
		t.Run(what, func(t *testing.T) {
			s, _ := open(t)
			old, next := stand(t, s, nil), stand(t, s, nil)
			old.run()
			eventually(t, "the first one leads", old.leads)
			old.quit()
			// Its clock stands still, as that of a frozen process: it knows of
			// nothing, and no watchdog runs.
			old.mu.Lock()
			old.later = -time.Hour
			old.mu.Unlock()
			old.Leader.mu.Lock()
			old.renewed.monotonic += time.Hour
			old.Leader.mu.Unlock()
			next.run()
			eventually(t, "the next one leads", next.leads)
			if len(old.ended()) > 0 || !old.leads() {
				t.Fatal("the old one knows already")
			}
			ask(t, old)
			wantEnded(t, old, next.Holder())
			if !next.leads() || holder(t, s) != next.Holder() || len(next.ended()) > 0 {
				t.Errorf("the next one leads: %t, the Lease names %s", next.leads(), holder(t, s))
			}
		})
	}
}

// TestNoLease: somebody has deleted the Lease, or the database is one from
// before there was one.
func TestNoLease(t *testing.T) {
	s, _ := open(t)
	c := stand(t, s, nil)
	c.run()
	eventually(t, "it leads", c.leads)
	k, err := kubernetes.NewForConfig(s.RESTConfig("test"))
	must(t, err)
	must(t, k.CoordinationV1().Leases(namespace).Delete(t.Context(), name, metav1.DeleteOptions{}))
	eventually(t, "the process ends", func() bool { return len(c.ended()) > 0 })
	c.quit()
	if log := c.logged(); !strings.Contains(log, "there is no Lease meshi/leader") {
		t.Errorf("the log says:\n%s", log)
	}
}

// TestLostChanges: a leader that finds out that the database has lost changes
// ends with its next renewal, though the Lease still names it. The next one
// knows when that was.
func TestLostChanges(t *testing.T) {
	s, db := open(t)
	if !s.Shared() {
		t.Skip("a database in a file loses nothing")
	}
	c := stand(t, s, nil)
	c.run()
	eventually(t, "it leads", c.leads)
	if !c.LostAt().IsZero() {
		t.Fatalf("a new database has lost changes at %s", c.LostAt())
	}
	must(t, testpostgres.Run(db, `UPDATE meta SET origin = 'another server'`))
	wantEnded(t, c, "the database lost its last changes at 20")
	next := stand(t, s, func(o *Options) { o.Times = DefaultTimes.Divided(3) }) // (it must not end by itself below)
	next.run()
	eventually(t, "the next one leads", next.leads)
	at, _, err := s.LostAt(t.Context())
	must(t, err)
	if at.IsZero() || !next.LostAt().Equal(at) || next.Since().IsZero() {
		t.Errorf("the next one leads since %s and knows of %s, and the database says %s", next.Since(), next.LostAt(), at)
	}
	must(t, write(t, s, next.Context(t.Context()), "next"))

	// One that has ended its work, and has not heard of a loss yet, gives nothing
	// back either: the Lease that it finds may be an old one.
	next.quit()
	must(t, testpostgres.Run(db, `UPDATE meta SET origin = 'one more server'`))
	next.HandBack()
	if h := holder(t, s); h != next.Holder() {
		t.Errorf("the Lease names %q, want %s still", h, next.Holder())
	}
	if log := next.logged(); !strings.Contains(log, "the lead could not be handed back") {
		t.Errorf("the log says:\n%s", log)
	}
}

// TestLostLease: a database that has lost changes may lack the last renewals of
// the Lease, or even that somebody has taken it. Who leads cannot reach it here,
// and so hears of nothing, and has renewed the Lease in the database before it.
// The next one leads only once he has ended.
func TestLostLease(t *testing.T) {
	for _, what := range []string{"an older Lease", "a free Lease", "a free Lease, and a clock that is behind"} {
		t.Run(what, func(t *testing.T) {
			s, db := open(t)
			if !s.Shared() {
				t.Skip("a database in a file loses nothing")
			}
			old, next := stand(t, s, nil), stand(t, s, nil)
			// The server before: from apart on it stores what this one never gets,
			// until it is gone. The next one reaches neither of them meanwhile.
			var apart, gone, away atomic.Bool
			old.config.Wrap(func(here http.RoundTripper) http.RoundTripper {
				return roundTripper(func(r *http.Request) (*http.Response, error) {
					switch {
					case gone.Load():
						return nil, errors.New("nobody answers")
					case apart.Load() && r.Method == http.MethodPut:
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": r.Header["Content-Type"]}, Body: r.Body, Request: r}, nil
					}
					return here.RoundTrip(r)
				})
			})
			next.config.Wrap(func(here http.RoundTripper) http.RoundTripper {
				return roundTripper(func(r *http.Request) (*http.Response, error) {
					if away.Load() {
						return nil, errors.New("nobody answers")
					}
					return here.RoundTrip(r)
				})
			})
			old.run()
			eventually(t, "the first one leads", old.leads)
			next.run()
			apart.Store(true)
			time.Sleep(4 * fast.Retry) // the next one has seen the last renewal
			away.Store(true)
			lostAt := "NULL"
			if strings.HasSuffix(what, "behind") {
				lostAt = strconv.FormatInt(time.Now().Add(2*time.Hour).UnixMicro(), 10)
			}
			if what == "an older Lease" {
				time.Sleep(fast.Lease)
			} else {
				k, err := kubernetes.NewForConfig(s.RESTConfig("test"))
				must(t, err)
				free := []byte(`{"spec":{"holderIdentity":"","leaseDurationSeconds":1}}`)
				_, err = k.CoordinationV1().Leases(namespace).Patch(t.Context(), name, types.MergePatchType, free, metav1.PatchOptions{})
				must(t, err)
			}
			// (the last renewal in the server before comes just before its end)
			at := old.lastRenewal()
			eventually(t, "one more renewal", func() bool { return old.lastRenewal().wall.After(at.wall) })
			gone.Store(true)
			must(t, testpostgres.Run(db, `UPDATE meta SET origin = 'another server', lost_at = `+lostAt))
			away.Store(false)

			eventually(t, "the next one leads", next.leads)
			if len(old.ended()) == 0 {
				t.Error("both lead")
			}
			wantEnded(t, old, "its last renewal of the Lease began")
			if h := holder(t, s); h != next.Holder() || len(next.ended()) > 0 {
				t.Errorf("the Lease names %q, want %s, which has ended with %v", h, next.Holder(), next.ended())
			}
			must(t, write(t, s, next.Context(t.Context()), "next"))
		})
	}
}

// TestSessionInTheWay: another process stands still in the middle of a write, and
// the server waits for the rest of what it was saying. No limit of the server runs
// then. Nothing is written but the Lease, whose writes have less time than others.
// They get that session out of the way all the same, and the leader stays.
func TestSessionInTheWay(t *testing.T) {
	s, db := open(t)
	if !s.Shared() {
		t.Skip("a database in a file has no sessions")
	}
	c := stand(t, s, func(o *Options) { o.Times = DefaultTimes })
	c.run()
	eventually(t, "it leads", c.leads)

	pool, err := testpostgres.Open(db)
	must(t, err)
	defer func() { must(t, pool.Close()) }()
	session, err := pool.Conn(t.Context())
	must(t, err)
	must(t, session.Raw(func(driver any) error {
		conn := driver.(*stdlib.Conn).Conn().PgConn()
		if _, err := conn.Exec(t.Context(), `SET application_name = 'meshi test'; BEGIN; SELECT 1 FROM meta WHERE id = 1 FOR UPDATE`).ReadAll(); err != nil {
			return err
		}
		half, err := (&pgproto3.Parse{Query: `SELECT 1`}).Encode(nil)
		if err == nil {
			_, err = conn.Conn().Write(append(half, "B\x00\x01\x00\x00half of it"...))
		}
		return err
	}))
	begun := c.clock()
	eventually(t, "it has renewed the Lease again", func() bool { return c.lastRenewal().since(begun) > c.opts.Times.Retry })
	if !c.leads() || len(c.ended()) > 0 {
		t.Errorf("it leads: %t, and has ended with %v", c.leads(), c.ended())
	}
	_ = session.Raw(func(any) error { return sqldriver.ErrBadConn }) // its server has ended it
}

// TestLastWords: a process that ends writes what it has kept back, and does
// not wait for ever for a log that nobody reads.
func TestLastWords(t *testing.T) {
	s, _ := open(t)
	var flushed sync.WaitGroup
	flushed.Add(1)
	c := stand(t, s, func(o *Options) { o.Flush = flushed.Done })
	c.run()
	eventually(t, "it leads", c.leads)
	c.lose(errors.New("the test says so"))
	flushed.Wait()
	wantEnded(t, c, "the test says so")

	stuck := make(chan struct{})
	defer close(stuck)
	c = stand(t, s, func(o *Options) { o.Flush = func() { <-stuck } })
	c.run()
	eventually(t, "it leads", c.leads)
	begun := time.Now()
	c.lose(errors.New("the test says so"))
	if d := time.Since(begun); len(c.ended()) != 1 || d > 30*time.Second {
		t.Errorf("after %s it has ended with %v", d, c.ended())
	}
}
