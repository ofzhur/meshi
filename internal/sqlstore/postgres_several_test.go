// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// Two Stores of one test on one database share nothing but the database, as
// two processes do. What only real processes can show is in
// postgres_processes_test.go.

// eventText is an event of a host as a test compares it.
func eventText(e watch.Event) string {
	if o, ok := e.Object.(client.Object); ok {
		return string(e.Type) + " " + o.GetName()
	}
	return fmt.Sprintf("%s %v", e.Type, apierrors.FromObject(e.Object))
}

// wantEvents checks that the next events of w are these, and that their
// revisions rise.
func wantEvents(t *testing.T, w watch.Interface, want ...string) {
	t.Helper()
	last := int64(0)
	for _, text := range want {
		e := nextEvent(t, w)
		if got := eventText(e); got != text {
			t.Fatalf("event %q, want %q of %q", got, text, want)
		}
		if o, ok := e.Object.(client.Object); ok {
			rev, err := parseRevision(o.GetResourceVersion())
			must(t, err)
			if rev < last {
				t.Errorf("%s has the revision %d after %d", text, rev, last)
			}
			last = rev
		}
	}
}

// TestPostgresAnnounced: a write wakes the watches of another process by its
// announcement. No look helps here.
func TestPostgresAnnounced(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	shorter(t, &lookAlone, time.Hour)
	opts := postgresOptions(t)
	one, other := openTest(t, opts), openTest(t, opts)
	c := newClient(t, one)
	listening := func(s *Store) bool { return gathered(t, s)["meshi_database_listening"] == 1 }
	eventually(t, "both listen", func() bool { return listening(one) && listening(other) })
	w := hostWatch(t, newClient(t, other), "")
	secrets, err := newClient(t, other).Watch(t.Context(), &corev1.SecretList{})
	must(t, err)
	defer secrets.Stop()
	var want []string
	for i := range 5 {
		o := newHost(fmt.Sprintf("host-%d", i))
		must(t, c.Create(t.Context(), o))
		wantEvents(t, w, "ADDED "+o.Name)
		must(t, c.Create(t.Context(), newSecret(o.Name, planted)))
		want = append(want, "ADDED "+o.Name)
	}
	wantEvents(t, secrets, want...)
}

func TestAnnounce(t *testing.T) {
	text := announce(105, map[string]bool{"secrets": true, "meshihosts.meshi.zhurko.de": true})
	if want := `SELECT pg_notify('meshi', '105 meshihosts.meshi.zhurko.de,secrets'); `; text != want {
		t.Errorf("%q, want %q", text, want)
	}
	rev, kinds, ok := announced("105 meshihosts.meshi.zhurko.de,secrets")
	if !ok || rev != 105 || !reflect.DeepEqual(kinds, []string{"meshihosts.meshi.zhurko.de", "secrets"}) {
		t.Errorf("read as %d %q %v", rev, kinds, ok)
	}
	for _, text := range []string{"", "105", "secrets", "secrets 105"} {
		if _, _, ok := announced(text); ok {
			t.Errorf("%q is an announcement", text)
		}
	}
}

// TestPostgresForeignAnnouncement: what others send on the same channel does no
// harm.
func TestPostgresForeignAnnouncement(t *testing.T) {
	opts := postgresOptions(t)
	one, other := openTest(t, opts), openTest(t, opts)
	w := hostWatch(t, newClient(t, other), "")
	for i, text := range []string{"", "nonsense", "1 ", "99999999999999999999 secrets"} {
		must(t, testpostgres.Run(testpostgres.Database(*opts.Postgres), `SELECT pg_notify('meshi', '`+text+`')`))
		o := newHost(fmt.Sprintf("host-%d", i))
		must(t, newClient(t, one).Create(t.Context(), o))
		wantEvents(t, w, "ADDED "+o.Name)
	}
}

// TestPostgresDeaf: when nothing is announced to a process, as behind a pooler
// that keeps no sessions, its looks find the writes, and the log and a metric
// say so. When it hears of writes again, they say that.
func TestPostgresDeaf(t *testing.T) {
	shorter(t, &lookInterval, 30*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	p.deaf.Store(true)
	one, other := openTest(t, direct), openTest(t, opts)
	c := newClient(t, one)
	w := hostWatch(t, newClient(t, other), "")
	const said, again = "the database does not announce the writes of other processes", "the database announces the writes of other processes again"
	n := 0
	write := func() {
		t.Helper()
		o := newHost(fmt.Sprintf("host-%d", n))
		n++
		must(t, c.Create(t.Context(), o))
		wantEvents(t, w, "ADDED "+o.Name)
	}
	// Each of these is found by a look, as nothing else tells of it.
	for range deafAfter - 1 {
		write()
	}
	time.Sleep(5 * lookInterval)
	if text := log.String(); strings.Contains(text, said) {
		t.Errorf("after %d writes, the log says\n%s", deafAfter-1, text)
	}
	for range 3 * deafAfter {
		write()
	}
	eventually(t, "the log says that nothing is announced", func() bool { return strings.Contains(log.String(), said) })
	if n := strings.Count(log.String(), said); n != 1 {
		t.Errorf("the log says it %d times", n)
	}
	if got := gathered(t, other)["meshi_database_listening"]; got != 0 {
		t.Errorf("the metric says %v", got)
	}

	p.deaf.Store(false)
	p.cutAll()
	eventually(t, "the log says that writes are announced again", func() bool {
		write()
		return strings.Contains(log.String(), again)
	})
	if got := gathered(t, other)["meshi_database_listening"]; got != 1 {
		t.Errorf("the metric says %v", got)
	}
}

// TestPostgresLooksBesideAnnouncements: both use one connection, which looks
// and hears by turns all the time here. Neither breaks it.
func TestPostgresLooksBesideAnnouncements(t *testing.T) {
	shorter(t, &lookInterval, time.Millisecond)
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	for i := range 100 {
		must(t, c.Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
	}
	if text := log.String(); strings.Contains(text, "no connection hears") {
		t.Errorf("the log says\n%s", text)
	}
}

// TestPostgresNoListener: a process that gets no connection to listen on looks
// every second with a reader, and says once that it does.
func TestPostgresNoListener(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	shorter(t, &lookAlone, 30*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	p.script(func(message string) fault {
		if message == listens {
			return cut
		}
		return deliver
	})
	one, other := openTest(t, direct), openTest(t, opts)
	c := newClient(t, one)
	w := hostWatch(t, newClient(t, other), "")
	for i := range 5 {
		o := newHost(fmt.Sprintf("host-%d", i))
		must(t, c.Create(t.Context(), o))
		wantEvents(t, w, "ADDED "+o.Name)
	}
	if n := strings.Count(log.String(), "no connection hears of the writes of other processes"); n != 1 {
		t.Errorf("the log says %d times that there is no connection:\n%s", n, log)
	}
	if got := gathered(t, other)["meshi_database_listening"]; got != 0 {
		t.Errorf("the metric says %v", got)
	}
	p.script(nil)
	eventually(t, "it listens again", func() bool { return gathered(t, other)["meshi_database_listening"] == 1 })
	wantText(t, log.String(), "a connection hears of the writes of other processes again")
}

// TestPostgresLookFails: a process may listen, but its look on that connection
// fails each time. It does not connect again and again without a pause, and a
// reader looks meanwhile.
func TestPostgresLookFails(t *testing.T) {
	shorter(t, &lookInterval, 5*time.Millisecond)
	shorter(t, &lookAlone, 100*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	one, other := openTest(t, direct), openTest(t, opts)
	eventually(t, "the other one listens", func() bool { return gathered(t, other)["meshi_database_listening"] == 1 })
	w := hostWatch(t, newClient(t, other), "")
	var tries atomic.Int32
	begin := time.Now()
	p.script(func(message string) fault {
		switch message {
		case listens:
			tries.Add(1)
		case looks:
			return cut
		}
		return deliver
	})
	eventually(t, "it has tried several times", func() bool { return tries.Load() >= 5 })
	n := tries.Load()
	if took := time.Since(begin); took < time.Duration(n-1)*lookAlone {
		t.Errorf("%d connections in %s, want one every %s at most", n, took, lookAlone)
	}
	must(t, newClient(t, one).Create(t.Context(), newHost("robot-main-1")))
	wantEvents(t, w, "ADDED robot-main-1")
	if n := strings.Count(log.String(), "no connection hears of the writes of other processes"); n != 1 {
		t.Errorf("the log says %d times that there is no connection:\n%s", n, log)
	}
	p.script(nil)
	eventually(t, "it listens again", func() bool { return gathered(t, other)["meshi_database_listening"] == 1 })
}

// TestPostgresLost: all connections of a process die, and neither end hears of
// it. New ones work. A process that has nothing to do learns it from the
// time-outs of its look, and of the question that a connection of a pool gets
// before it is used again. So its watches, of which there are more than readers,
// a list and a write do not wait for as long as they may take, nor do they fail.
func TestPostgresLost(t *testing.T) {
	shorter(t, &lookInterval, 50*time.Millisecond)
	shorter(t, &lookTimeout, 2*time.Second)
	shorter(t, &readLimit, time.Hour) // a watch that waits for this is not seen again
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	one, other := openTest(t, direct), openSettled(t, opts, direct)
	eventually(t, "the other one listens", func() bool { return gathered(t, other)["meshi_database_listening"] == 1 })
	c, watcher := newClient(t, one), newClient(t, other)
	must(t, c.Create(t.Context(), newHost("before")))
	var watches []watch.Interface
	for range 3 * postgresReaders {
		w := hostWatch(t, watcher, "")
		wantEvents(t, w, "ADDED before")
		watches = append(watches, w)
	}
	// Every reader has a connection, and none has been in use for a second.
	var readers []*sql.Conn
	for range postgresReaders {
		conn, err := postgresOf(other).readers.Conn(t.Context())
		must(t, err)
		readers = append(readers, conn)
	}
	for _, conn := range readers {
		must(t, conn.Close())
	}
	time.Sleep(1100 * time.Millisecond)

	p.lose()
	start := time.Now()
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	must(t, watcher.List(ctx, &v1alpha1.MeshiHostList{}))
	t.Logf("a list took %s", time.Since(start).Round(100*time.Millisecond))
	for _, w := range watches {
		wantEvents(t, w, "ADDED robot-main-1")
	}
	t.Logf("the watches had it after %s", time.Since(start).Round(100*time.Millisecond))
	start = time.Now()
	must(t, watcher.Create(t.Context(), newHost("robot-main-2")))
	t.Logf("a write took %s", time.Since(start).Round(100*time.Millisecond))
	for _, w := range watches {
		wantEvents(t, w, "ADDED robot-main-2")
	}
}

// TestPostgresBeforeListen: what another process writes while a new connection
// is not listening yet, nobody announces to it, and no reader finds it here.
// The first look on that connection does.
func TestPostgresBeforeListen(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	shorter(t, &lookAlone, 5*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	one, other := openTest(t, direct), openTest(t, opts)
	eventually(t, "the other one listens", func() bool { return gathered(t, other)["meshi_database_listening"] == 1 })
	w := hostWatch(t, newClient(t, other), "")
	must(t, newClient(t, one).Create(t.Context(), newHost("before")))
	wantEvents(t, w, "ADDED before") // now it waits for the next write
	p.held = make(chan struct{})
	release := sync.OnceFunc(func() { close(p.held) })
	defer release()
	asked := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	reads := false // the read of a watch asks the same as the look of a reader, in a transaction
	p.script(func(message string) fault {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case message == listens:
			once.Do(func() { close(asked) })
			return hold
		case beginsRead(message):
			reads = true
		case message[0] == 'P' && strings.Contains(message, "SELECT rev FROM meta WHERE id = 1"):
			if !reads {
				return cut
			}
			reads = false
		}
		return deliver
	})
	p.cutAll()
	<-asked
	must(t, newClient(t, one).Create(t.Context(), newHost("robot-main-1")))
	release()
	wantEvents(t, w, "ADDED robot-main-1")
}

// TestPostgresListenerBreaks: the connection that listens breaks again and
// again, or is replaced as it is old, while another process writes. What
// was announced meanwhile, nobody has heard. The watch has every write, once.
func TestPostgresListenerBreaks(t *testing.T) {
	// Only an announcement, or the first look on a new connection, helps.
	shorter(t, &lookInterval, time.Hour)
	shorter(t, &lookAlone, time.Hour)
	for what, breaks := range map[string]func(p *proxy){
		"it breaks": func(p *proxy) {
			for range 40 {
				p.cutAll()
				time.Sleep(rand.N(20 * time.Millisecond))
			}
		},
		"it is old": func(*proxy) { time.Sleep(400 * time.Millisecond) },
	} {
		t.Run(what, func(t *testing.T) {
			direct := postgresOptions(t)
			opts, p := throughProxy(t, direct)
			if what == "it is old" {
				shorter(t, &connectionLifetime, 5*time.Millisecond)
				shorter(t, &lookInterval, time.Millisecond)
			} else {
				shorter(t, &lookAlone, 5*time.Millisecond)
			}
			one, other := openTest(t, direct), openTest(t, opts)
			c := newClient(t, one)
			w := hostWatch(t, newClient(t, other), newestText(t, direct))
			var breaking sync.WaitGroup
			breaking.Go(func() { breaks(p) })
			const hosts = 100
			for i := range hosts {
				must(t, c.Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
			}
			for i := range hosts {
				wantEvents(t, w, fmt.Sprintf("ADDED host-%d", i))
			}
			breaking.Wait()
		})
	}
}

// waitsForLock says that a session of the database waits for a lock.
func waitsForLock(t *testing.T, opts Options) bool {
	t.Helper()
	db, err := testpostgres.Open(testpostgres.Database(*opts.Postgres))
	must(t, err)
	defer func() { must(t, db.Close()) }()
	var n int
	must(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n))
	return n > 0
}

// TestPostgresHeldCommit: a write of one process is done but for its COMMIT,
// which is on the way for a while. The writes of others wait, and the watches
// and lists of all read without it. When it is stored, every watch gets it,
// and before all that came after it.
func TestPostgresHeldCommit(t *testing.T) {
	shorter(t, &lookInterval, 5*time.Millisecond) // the watches read all the time
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	slow, quick := openSettled(t, opts, direct), openSettled(t, direct, direct)
	first := newHost("first")
	must(t, newClient(t, quick).Create(t.Context(), first))
	watches := []watch.Interface{hostWatch(t, newClient(t, slow), first.ResourceVersion), hostWatch(t, newClient(t, quick), first.ResourceVersion)}
	for round := range 5 {
		before := newestRevision(t, direct)
		p.held = make(chan struct{})
		release := sync.OnceFunc(func() { close(p.held) })
		defer release() // else a failure here would be a test that hangs
		sent := make(chan struct{})
		var once sync.Once
		p.script(func(message string) fault {
			if commits(message) {
				once.Do(func() { close(sent) })
				return hold
			}
			return deliver
		})
		var writers sync.WaitGroup
		write := func(s *Store, name string) {
			writers.Go(func() {
				if err := newClient(t, s).Create(context.Background(), newHost(name)); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			})
		}
		write(slow, fmt.Sprintf("a-%d", round))
		<-sent
		write(quick, fmt.Sprintf("b-%d", round))
		eventually(t, "the other write waits", func() bool { return waitsForLock(t, direct) })
		for _, s := range []*Store{slow, quick} {
			var list v1alpha1.MeshiHostList
			must(t, newClient(t, s).List(t.Context(), &list))
			if len(list.Items) != 1+2*round || list.ResourceVersion != strconv.FormatInt(before, 10) {
				t.Errorf("round %d: before the COMMIT a list has %d hosts at the revision %s", round, len(list.Items), list.ResourceVersion)
			}
		}
		release()
		writers.Wait()
		p.script(nil)
		want := []string{fmt.Sprintf("ADDED a-%d", round), fmt.Sprintf("ADDED b-%d", round)}
		// A machine that is so slow that the server has given the first one up
		// lets the second one go first. Then a comes after b, once.
		if stored(t, quick)[fmt.Sprintf("a-%d", round)] != strconv.FormatInt(before+1, 10) {
			want[0], want[1] = want[1], want[0]
		}
		for _, w := range watches {
			wantEvents(t, w, want...)
		}
		if after := newestRevision(t, direct); after != before+2 {
			t.Errorf("round %d: the revision %d became %d", round, before, after)
		}
	}
}

// beginsRead is the first message of the read of a watch, or of a list.
func beginsRead(message string) bool {
	return strings.HasPrefix(message, "QBEGIN ISOLATION LEVEL REPEATABLE READ")
}

// TestPostgresBrokenWatch cuts the connection at every message of the reads of
// a watch, one after the other: of its first read, which has to find out what
// its client has, and of a later one. The watch goes on. It has every change
// once, also that of an object which its selector does not match any more.
func TestPostgresBrokenWatch(t *testing.T) {
	shorter(t, &lookInterval, time.Hour)
	shorter(t, &lookAlone, time.Hour)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	one, other := openTest(t, direct), openSettled(t, opts, direct)
	eventually(t, "the other one listens", func() bool { return gathered(t, other)["meshi_database_listening"] == 1 })
	c, watcher := newClient(t, one), newClient(t, other)
	host := func(name, team string) *v1alpha1.MeshiHost {
		o := newHost(name)
		o.Labels = map[string]string{"team": team}
		must(t, c.Create(t.Context(), o))
		return o
	}
	for _, selector := range []string{"", "team=a"} {
		for places, hit := 0, true; hit; places++ {
			name := func(what string) string { return fmt.Sprintf("%s-%d-%d", what, len(selector), places) }
			gone, moved := host(name("gone"), "a"), host(name("moved"), "a")
			begin := moved.ResourceVersion
			must(t, c.Delete(t.Context(), gone))
			must(t, c.Patch(t.Context(), moved, client.RawPatch(mergePatch, []byte(`{"metadata":{"labels":{"team":"b"}}}`))))
			n := 0
			hit = false
			var mu sync.Mutex
			p.script(func(string) fault { // nobody else says anything there
				mu.Lock()
				defer mu.Unlock()
				if n++; n != places+1 {
					return deliver
				}
				hit = true
				return cut
			})
			w, err := watcher.Watch(t.Context(), &v1alpha1.MeshiHostList{}, &client.ListOptions{
				Raw: &metav1.ListOptions{ResourceVersion: begin, LabelSelector: selector},
			})
			must(t, err)
			after := "MODIFIED "
			if selector != "" {
				after = "DELETED "
			}
			wantEvents(t, w, "DELETED "+gone.Name, after+moved.Name)
			host(name("new"), "a")
			wantEvents(t, w, "ADDED "+name("new"))
			mu.Lock()
			reached := hit
			mu.Unlock()
			p.script(nil)
			w.Stop()
			if hit = reached; !hit && places < 20 {
				t.Errorf("with the selector %q, two reads have %d messages: this test tests nothing", selector, places)
			}
		}
	}
	if text := log.String(); !strings.Contains(text, "a watch cannot read the database") || strings.Contains(text, "the database failed") {
		t.Errorf("the log says\n%s", text)
	}
	if got := gathered(t, other)["meshi_database_errors_total read"]; got < 10 {
		t.Errorf("the metrics count %v failed reads", got)
	}
}

// TestPostgresOutage: the database is out of reach for a while. The watches
// stay, the log says once that they cannot read and once that they do again,
// and then they have what others have written meanwhile. A watch that begins
// meanwhile waits as well.
func TestPostgresOutage(t *testing.T) {
	shorter(t, &lookAlone, 20*time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	one, other := openTest(t, direct), openTest(t, opts)
	c, watcher := newClient(t, one), newClient(t, other)
	changed, deleted := newHost("changed"), newHost("deleted")
	must(t, c.Create(t.Context(), changed))
	must(t, c.Create(t.Context(), deleted))
	w := hostWatch(t, watcher, "")
	wantEvents(t, w, "ADDED changed", "ADDED deleted")

	p.away(true)
	other.changes.wakeAll() // so that it notices
	late := hostWatch(t, watcher, deleted.ResourceVersion)
	eventually(t, "the watches have failed several times", func() bool { return gathered(t, other)["meshi_database_errors_total read"] >= 6 })
	if err := watcher.List(t.Context(), &v1alpha1.MeshiHostList{}); !inprocess.IsFailure(err) {
		t.Errorf("a list meanwhile: %v", err)
	}
	must(t, c.Create(t.Context(), newHost("new")))
	must(t, c.Patch(t.Context(), changed, client.RawPatch(mergePatch, []byte(`{"spec":{"description":"changed"}}`))))
	must(t, c.Delete(t.Context(), deleted))
	p.away(false)
	for _, w := range []watch.Interface{w, late} {
		wantEvents(t, w, "ADDED new", "MODIFIED changed", "DELETED deleted")
	}
	eventually(t, "the log says that it is over", func() bool { return strings.Contains(log.String(), "the watches read the database again") })
	if n := strings.Count(log.String(), "a watch cannot read the database"); n != 1 {
		t.Errorf("the log says it %d times:\n%s", n, log)
	}
	must(t, c.Create(t.Context(), newHost("end")))
	for _, w := range []watch.Interface{w, late} {
		wantEvents(t, w, "ADDED end")
	}
	if n := other.watchesAway.Load(); n != 0 {
		t.Errorf("%d watches count as away", n)
	}
}

// TestPostgresLongOutage: a watch that could not read for longer than deletions
// are kept gets 410, and its client reads everything again.
func TestPostgresLongOutage(t *testing.T) {
	shorter(t, &awayLimit, time.Millisecond)
	log := &logLines{}
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	one, other := openTest(t, direct), openTest(t, opts)
	first := newHost("first")
	must(t, newClient(t, one).Create(t.Context(), first))
	w := hostWatch(t, newClient(t, other), first.ResourceVersion)
	var cuts atomic.Int32
	p.script(func(message string) fault {
		if beginsRead(message) && cuts.Add(1) <= 2 {
			return cut
		}
		return deliver
	})
	must(t, newClient(t, one).Create(t.Context(), newHost("second")))
	e := nextEvent(t, w)
	if err := apierrors.FromObject(e.Object); e.Type != watch.Error || !apierrors.IsResourceExpired(err) {
		t.Fatalf("event %s, want 410 Expired", eventText(e))
	}
	if e, ok := <-w.ResultChan(); ok {
		t.Errorf("after it came %s", eventText(e))
	}
	p.script(nil)
	wantText(t, log.String(), "a watch cannot read the database", "the watches read the database again")
}

// TestWatchReadFails: an error that does not pass by itself ends a watch, on
// both databases. On SQLite every error does.
func TestWatchReadFails(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	w := hostWatch(t, c, "")
	wantEvents(t, w, "ADDED robot-main-1")
	changeDatabase(t, s, `ALTER TABLE tombstones RENAME TO away`)
	must(t, c.Create(t.Context(), newHost("robot-main-2")))
	e := nextEvent(t, w)
	if err := apierrors.FromObject(e.Object); e.Type != watch.Error || !apierrors.IsInternalError(err) || !inprocess.IsFailure(err) {
		t.Fatalf("event %s, want 500", eventText(e))
	}
	if e, ok := <-w.ResultChan(); ok {
		t.Errorf("after it came %s", eventText(e))
	}
	wantText(t, strings.ReplaceAll(log.String(), `\"`, `"`), noTable("tombstones"))
	changeDatabase(t, s, `ALTER TABLE away RENAME TO tombstones`)

	if !onPostgres() {
		for _, err := range []error{context.DeadlineExceeded, errors.New("disk I/O error"), errLost} {
			if s.db.resumes(err) {
				t.Errorf("after %q a watch goes on", err)
			}
		}
	}
}

// TestPostgresAnnouncementFails: the server refuses the COMMIT of a write that
// it has no room to announce. The client learns that nothing is stored.
func TestPostgresAnnouncementFails(t *testing.T) {
	log := &logLines{}
	opts := postgresOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	// The queue has 8 GB. A trigger that runs with the COMMIT says that it is full.
	changeDatabase(t, s, `CREATE FUNCTION full_queue() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		RAISE EXCEPTION 'too many notifications in the NOTIFY queue' USING ERRCODE = 'program_limit_exceeded'; END $$`)
	changeDatabase(t, s, `CREATE CONSTRAINT TRIGGER full_queue AFTER INSERT ON commits DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION full_queue()`)
	before := newestRevision(t, opts)
	err := c.Create(t.Context(), newHost("robot-main-1"))
	checkFailure(t, err, opts, log, http.StatusServiceUnavailable, "the server of the database is out of order", "too many notifications")
	if after := newestRevision(t, opts); after != before || inprocess.IsUnknown(err) {
		t.Errorf("the revision %d became %d, and the error is %v", before, after, err)
	}
	changeDatabase(t, s, `DROP TRIGGER full_queue ON commits`)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
}

// TestPostgresAnnouncementWaits: the server ends one transaction with an
// announcement at a time, whatever database it is in. While that of another
// program waits for a standby, the writes of this one fail, and nobody has to
// ask whether they are stored.
func TestPostgresAnnouncementWaits(t *testing.T) {
	shorter(t, &lockTimeout, 300*time.Millisecond)
	log := &logLines{}
	opts, foreign := postgresOptions(t), postgresOptions(t)
	opts.Log = log.logger()
	server := newStandbyServer(t, foreign)
	c := newClient(t, openTest(t, opts))
	before := newHost("before")
	must(t, c.Create(t.Context(), before))
	defer server.standbys("")
	server.standbys("nobody")
	ended := make(chan error, 1)
	program := elsewhere(t, foreign)
	go func() {
		_, err := program.Exec(`DO $$ BEGIN CREATE TABLE anything (); PERFORM pg_notify('anybody', ''); END $$`)
		ended <- err
	}()
	eventually(t, "the other program waits for the standby", func() bool { n, _ := server.waiting(); return n == 1 })

	err := c.Create(t.Context(), newHost("robot-main-1"))
	checkFailure(t, err, opts, log, http.StatusServiceUnavailable, "the write before this one does not end", "SQLSTATE 55P03")
	if after := newestRevision(t, opts); strconv.FormatInt(after, 10) != before.ResourceVersion || inprocess.IsUnknown(err) {
		t.Errorf("the revision %s became %d, and the error is %v", before.ResourceVersion, after, err)
	}
	server.standbys("")
	must(t, <-ended)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
}

// TestPostgresIdle: a process that has nothing to do asks the database for the
// counter every few seconds and nothing else, however many watches it has. In
// an hour that is 720 short statements, and some 40 for six compactions.
func TestPostgresIdle(t *testing.T) {
	shorter(t, &lookInterval, 2*time.Millisecond)
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s := openSettled(t, opts, direct)
	c := newClient(t, s)
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	for range 10 {
		wantEvents(t, hostWatch(t, c, ""), "ADDED robot-main-1")
	}
	var mu sync.Mutex
	quiet, last := 0, "" // looks since something else was said, and what that was
	p.script(func(message string) fault {
		mu.Lock()
		defer mu.Unlock()
		if quiet++; message != looks {
			quiet, last = 0, message
		}
		return deliver
	})
	defer func() {
		if t.Failed() {
			t.Logf("the last thing beside the looks was %q", last)
		}
	}()
	// At first the watches still read what the write has done.
	eventually(t, "200 looks and nothing else", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return quiet >= 200
	})
	p.script(nil)

	// A compaction that finds nothing. "Q" and "E" have the server do something.
	n := 0
	p.script(func(message string) fault {
		if message != looks && (message[0] == 'Q' || message[0] == 'E') {
			n++
		}
		return deliver
	})
	must(t, s.compact(t.Context(), tombstoneTTL, eventTTL))
	p.script(nil)
	if n < 5 || n > 8 {
		t.Errorf("a compaction that finds nothing is %d statements", n)
	}
	for range 100 {
		if d := s.db.untilCompaction(); d < 8*time.Minute || d > 12*time.Minute {
			t.Errorf("%s until the next compaction", d)
		}
	}
}

// TestPostgresCompactionElsewhere: one process forgets a deletion that a watch
// in another one has not read yet, as its client is slow. That watch gets 410
// and never goes on without the deletion. One that has read it goes on, and so
// does one of a kind that has no deletion.
func TestPostgresCompactionElsewhere(t *testing.T) {
	opts := postgresOptions(t)
	one, other := openTest(t, opts), openTest(t, opts)
	c, watcher := newClient(t, one), newClient(t, other)
	slow := hostWatch(t, watcher, "")
	hosts := map[string]bool{}
	for i := range 40 {
		o := newHost(fmt.Sprintf("host-%d", i))
		// More than the buffers on the way to the client hold, so its watch
		// stands still.
		o.Annotations = map[string]string{"note": strings.Repeat("x", 100<<10)}
		must(t, c.Create(t.Context(), o))
	}
	quick := hostWatch(t, watcher, newestText(t, opts))
	accounts, err := watcher.Watch(t.Context(), &v1alpha1.MeshiAccountList{}, &client.ListOptions{Raw: listOptionsAt("1")})
	must(t, err)
	defer accounts.Stop()
	for i := range 40 {
		must(t, c.Delete(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
	}
	for i := range 40 {
		wantEvents(t, quick, fmt.Sprintf("DELETED host-%d", i))
	}
	must(t, one.compact(t.Context(), -time.Minute, time.Hour))
	must(t, c.Create(t.Context(), newHost("end")))
	must(t, c.Create(t.Context(), newAccount("robot-main")))
	wantEvents(t, quick, "ADDED end")
	wantEvents(t, accounts, "ADDED robot-main")
	for {
		e := nextEvent(t, slow)
		if e.Type == watch.Error {
			if err := apierrors.FromObject(e.Object); !apierrors.IsResourceExpired(err) {
				t.Errorf("event %s, want 410 Expired", eventText(e))
			}
			break
		}
		o := e.Object.(*v1alpha1.MeshiHost)
		if o.Name == "end" {
			t.Fatalf("the slow watch goes on with %d hosts that are deleted", len(hosts))
		}
		if hosts[o.Name] = true; e.Type == watch.Deleted {
			delete(hosts, o.Name)
		}
	}
	if len(hosts) == 0 {
		t.Error("the watch was not slow: this test tests nothing")
	}
}

func newestText(t *testing.T, opts Options) string {
	t.Helper()
	return strconv.FormatInt(newestRevision(t, opts), 10)
}

// informed is a cache of the hosts as meshi's own are, and how often it has
// read all of them.
type informed struct {
	toolscache.Store
	lists atomic.Int32
}

func newInformed(t *testing.T, s *Store) *informed {
	t.Helper()
	c := newClient(t, s)
	out := &informed{}
	store, controller := toolscache.NewInformerWithOptions(toolscache.InformerOptions{
		ListerWatcher: &toolscache.ListWatch{
			ListWithContextFunc: func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
				out.lists.Add(1)
				list := &v1alpha1.MeshiHostList{}
				return list, c.List(ctx, list, &client.ListOptions{Raw: &opts})
			},
			WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
				return c.Watch(ctx, &v1alpha1.MeshiHostList{}, &client.ListOptions{Raw: &opts})
			},
		},
		ObjectType: &v1alpha1.MeshiHost{}, Handler: toolscache.ResourceEventHandlerFuncs{},
	})
	out.Store = store
	ctx, stop := context.WithCancel(t.Context())
	var running sync.WaitGroup
	running.Go(func() { controller.RunWithContext(ctx) })
	t.Cleanup(func() {
		stop()
		running.Wait()
	})
	eventually(t, "the cache is filled", controller.HasSynced)
	return out
}

// revisions are those of the hosts in the cache, by name.
func (i *informed) revisions() map[string]string {
	out := map[string]string{}
	for _, o := range i.List() {
		h := o.(*v1alpha1.MeshiHost)
		out[h.Name] = h.ResourceVersion
	}
	return out
}

// stored are the revisions of the hosts in the database, by name.
func stored(t *testing.T, s *Store) map[string]string {
	t.Helper()
	var list v1alpha1.MeshiHostList
	must(t, newClient(t, s).List(t.Context(), &list))
	out := map[string]string{}
	for _, h := range list.Items {
		out[h.Name] = h.ResourceVersion
	}
	return out
}

// TestPostgresCompactionsBesideWrites: three processes write and delete, and
// all of them forget each deletion as soon as they can, one after the other.
// The caches have the state of the database at the end.
func TestPostgresCompactionsBesideWrites(t *testing.T) {
	opts := postgresOptions(t)
	var stores []*Store
	var caches []*informed
	for range 3 {
		s := openTest(t, opts)
		stores, caches = append(stores, s), append(caches, newInformed(t, s))
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var writers, compactors sync.WaitGroup
	for i, s := range stores {
		c := newClient(t, s)
		writers.Go(func() {
			for n := range 60 {
				o := newHost(fmt.Sprintf("host-%d-%d", i, n))
				err := c.Create(t.Context(), o)
				if err == nil && n%3 > 0 {
					err = c.Delete(t.Context(), o)
				}
				if err != nil {
					t.Error(err)
				}
			}
		})
		compactors.Go(func() {
			for ctx.Err() == nil {
				if err := s.compact(ctx, -time.Minute, time.Hour); err != nil && ctx.Err() == nil {
					t.Error(err)
				}
			}
		})
	}
	writers.Wait()
	stop()
	compactors.Wait()
	want := stored(t, stores[0])
	if len(want) != 3*20 {
		t.Errorf("%d hosts are left", len(want))
	}
	for i, cache := range caches {
		eventually(t, fmt.Sprintf("the cache %d has the state of the database", i), func() bool { return reflect.DeepEqual(cache.revisions(), want) })
		t.Logf("the cache %d has read all hosts %d times", i, cache.lists.Load())
	}
}

// TestPostgresReadOwnWrite: what a client has written, or has heard to be
// written, it reads at once, in every process: only watches come later.
func TestPostgresReadOwnWrite(t *testing.T) {
	opts := postgresOptions(t)
	clients := []client.WithWatch{newClient(t, openTest(t, opts)), newClient(t, openTest(t, opts)), newClient(t, openTest(t, opts))}
	for n := range 60 {
		writer, reader := clients[n%3], clients[(n+1)%3]
		o := newHost("robot-main-1")
		if n == 0 {
			must(t, writer.Create(t.Context(), o))
		} else {
			must(t, writer.Get(t.Context(), client.ObjectKeyFromObject(o), o))
			o.Spec.Description = strconv.Itoa(n)
			must(t, writer.Update(t.Context(), o))
		}
		got := newHost(o.Name)
		must(t, reader.Get(t.Context(), client.ObjectKeyFromObject(o), got))
		var list v1alpha1.MeshiHostList
		// At least as new as what the other process has answered: a store that
		// was behind would refuse this.
		must(t, reader.List(t.Context(), &list, &client.ListOptions{Raw: listOptionsAt(o.ResourceVersion)}))
		if got.ResourceVersion != o.ResourceVersion || len(list.Items) != 1 || list.Items[0].ResourceVersion != o.ResourceVersion {
			t.Fatalf("after the write %d at the revision %s, another process has %s and %d hosts", n, o.ResourceVersion, got.ResourceVersion, len(list.Items))
		}
	}
}

// TestPostgresMinute: the database is away for a minute, by the clock and with
// the real times. Meanwhile another process writes. The cache of a meshi and
// its watches are right soon after, and nothing was read again.
func TestPostgresMinute(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a minute")
	}
	log := &logLines{}
	direct := postgresOptions(t)
	t.Parallel()
	opts, p := throughProxy(t, direct)
	opts.Log = log.logger()
	one, other := openTest(t, direct), openTest(t, opts)
	c := newClient(t, one)
	for i := range 10 {
		must(t, c.Create(t.Context(), newHost(fmt.Sprintf("host-%d", i))))
	}
	cache := newInformed(t, other)
	w := hostWatch(t, newClient(t, other), newestText(t, direct))
	lists := cache.lists.Load()

	p.away(true)
	over := time.Now().Add(time.Minute)
	other.changes.wakeAll()
	var want []string
	for n := 0; time.Now().Before(over); n++ {
		must(t, c.Create(t.Context(), newHost(fmt.Sprintf("new-%d", n))))
		must(t, c.Delete(t.Context(), newHost(fmt.Sprintf("new-%d", n))))
		must(t, c.Create(t.Context(), newHost(fmt.Sprintf("stays-%d", n))))
		want = append(want, fmt.Sprintf("ADDED new-%d", n), fmt.Sprintf("DELETED new-%d", n), fmt.Sprintf("ADDED stays-%d", n))
		if err := other.Ping(t.Context()); err == nil {
			t.Error("the database answers: this test tests nothing")
		}
		time.Sleep(time.Second)
	}
	p.away(false)
	back := time.Now()
	wantEvents(t, w, want...)
	state := stored(t, one)
	eventually(t, "the cache has the state of the database", func() bool { return reflect.DeepEqual(cache.revisions(), state) })
	t.Logf("right after %s", time.Since(back))
	if n := cache.lists.Load(); n != lists {
		t.Errorf("the cache has read everything again %d times", n-lists)
	}
	if text := log.String(); strings.Count(text, "\n") > 15 {
		t.Errorf("the log has %d lines about it:\n%s", strings.Count(text, "\n"), text)
	}
}
