// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of a server that waits in the rescue system: the loop that looks at
// it, and what the power actions, an inspection and an acquisition do with it.

// loop is the loop of a meshi that just started. It sees this test's hosts
// only.
func (d *rescueHost) loop() *waitingLoop {
	r := *d.r
	r.Client = interceptor.NewClient(d.r.Client.(client.WithWatch), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			return c.List(ctx, list, append(opts, client.InNamespace(d.key.Namespace))...)
		},
	})
	return &waitingLoop{r: &r}
}

// due has the loop look at every host that is due, and returns at how many.
func (l *waitingLoop) due(t *testing.T) int {
	t.Helper()
	for n := 0; ; n++ {
		if !l.step(context.Background()) {
			return n
		}
		if n == 100 {
			t.Fatal("the loop does not come to an end")
		}
	}
}

// counted counts the connections to the server, and has fail answer for it
// where that returns an error.
func (d *rescueHost) counted(fail func() error) *atomic.Int32 {
	d.t.Helper()
	var n atomic.Int32
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			n.Add(1)
			if fail != nil {
				if err := fail(); err != nil {
					return nil, dialError(network, err)
				}
			}
			return way(ctx, network, addr)
		}
	})
	return &n
}

// restarts is a restart that nobody asked meshi for: the server's own system
// runs then.
func (d *rescueHost) restarts() {
	d.t.Helper()
	d.srv.Reset()
	d.expectServer(installtest.SystemRunning)
}

// forgetOwnKeys has the host not know which host keys its server's own system
// had, as after a move that shut nothing down.
func (d *rescueHost) forgetOwnKeys() {
	d.t.Helper()
	d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.OwnKeys = nil })
}

// strangerAt has another SSH server answer at this port of the server, whatever
// the server runs.
func (d *rescueHost) strangerAt(port int) {
	d.t.Helper()
	_, stranger := serverWithCurve(d.t, elliptic.P256())
	own := d.dial
	d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, p, _ := net.SplitHostPort(addr); p == strconv.Itoa(port) {
			return stranger(ctx, network, addr)
		}
		return own(ctx, network, addr)
	}
	d.restart()
}

// pause pauses the account, or lets it go on.
func (d *rescueHost) pause(paused bool) {
	d.t.Helper()
	d.s.changeAccount(d.t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = paused })
}

// quiet checks that nothing was asked of the ISP and nothing happened to the
// server since the server waited.
func (d *rescueHost) quiet(effects []string) {
	d.t.Helper()
	d.mu.Lock()
	requests := d.requests
	d.mu.Unlock()
	if requests != 0 {
		d.t.Errorf("%d requests to the ISP", requests)
	}
	if got := d.srv.Effects(); !slices.Equal(got, effects) {
		d.t.Errorf("the server saw %q, before %q", got, effects)
	}
}

// TestWaitingLoopFinds: each thing that a look can find, what the host says
// then, and that the loop asks nothing of the ISP and does nothing to the
// server.
func TestWaitingLoopFinds(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name  string
		setup rescueSetup
		// meanwhile is what happened to the server since it waits there.
		meanwhile func(*rescueHost)
		state     v1alpha1.WaitingState
		message   string
		// tries is how many looks it takes to say so, a minute apart.
		tries int
	}{
		{name: "it is there", state: v1alpha1.WaitingReady, message: "ready in the rescue system"},
		{
			name: "its own system runs", meanwhile: (*rescueHost).restarts,
			state: v1alpha1.WaitingNotThere, message: "it restarted: its own system runs again", tries: 1,
		},
		{
			name: "its own system runs, on another port", setup: rescueSetup{login: true, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 }},
			meanwhile: (*rescueHost).restarts,
			state:     v1alpha1.WaitingNotThere, message: "it restarted: its own system runs again", tries: 1,
		},
		{
			name: "its own system runs, which meshi never logged in to", meanwhile: func(d *rescueHost) {
				d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" })
				d.restarts()
			},
			state: v1alpha1.WaitingNotThere, message: "it restarted: its own system runs again", tries: 1,
		},
		{
			name: "its own system runs, on another port that meshi never logged in to", setup: rescueSetup{login: true, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 }},
			meanwhile: func(d *rescueHost) {
				d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.LoginHostKey = "" })
				d.restarts()
			},
			state: v1alpha1.WaitingNotThere, message: "it restarted: its own system runs again", tries: 1,
		},
		{
			name: "its own system runs, beside something else on port 22", setup: rescueSetup{login: true, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 }},
			meanwhile: func(d *rescueHost) {
				d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.LoginHostKey = "" })
				d.strangerAt(rescuePort)
				d.restarts()
			},
			state: v1alpha1.WaitingNotThere, message: "it restarted: its own system runs again", tries: 1,
		},
		{
			name: "a system that is not its own", meanwhile: func(d *rescueHost) {
				d.forgetOwnKeys()
				d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = strangeKeys["an older key"] })
				d.restarts()
			},
			state: v1alpha1.WaitingNotThere, message: "it runs a system that meshi did not see before", tries: 1,
		},
		{
			name: "a system, and meshi never saw its own", meanwhile: func(d *rescueHost) {
				d.forgetOwnKeys()
				d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" })
				d.restarts()
			},
			state: v1alpha1.WaitingNotThere, message: "it runs a system that meshi did not see before", tries: 1,
		},
		{
			name: "another rescue system", meanwhile: func(d *rescueHost) {
				// (somebody armed it at the provider)
				d.srv.Record(install.Checkpoint{Step: install.StepEnterProviderRescue, Started: true})
				if _, err := d.srv.Arm([]string{d.pub.Line}); err != nil {
					d.t.Fatal(err)
				}
				d.srv.Reset()
				d.expectServer(installtest.SystemRescue)
			},
			state: v1alpha1.WaitingNotThere, message: "it runs a system that meshi did not see before", tries: 1,
		},
		{
			name: "it refuses the key", meanwhile: func(d *rescueHost) {
				d.setKey(d.key.Namespace, false)
				d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.Key = d.pub.SHA256 })
			},
			state: v1alpha1.WaitingNotThere, message: "it still runs that rescue system, which refuses the account's key now", tries: 1,
		},
		{
			name: "the account has another key", meanwhile: func(d *rescueHost) { d.setKey(d.key.Namespace, false) },
			state: v1alpha1.WaitingNotThere, message: "the account has another key now: the rescue system there lets the old one in until the server restarts", tries: 1,
		},
		{
			name: "the account's Secret is gone", meanwhile: func(d *rescueHost) {
				if err := d.s.c.Delete(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: "rescue-ssh"}}); err != nil {
					d.t.Fatal(err)
				}
			},
			state: v1alpha1.WaitingNotThere, message: "meshi cannot log in to that rescue system any more: secret rescue-ssh is not there", tries: 3,
		},
		{
			name: "the account's Secret holds no key", meanwhile: func(d *rescueHost) {
				d.s.updateSecret(d.t, d.key.Namespace, "rescue-ssh", map[string]string{v1alpha1.SSHPrivateKey: "no key"})
			},
			state: v1alpha1.WaitingNotThere, message: "meshi cannot log in to that rescue system any more: ", tries: 3,
		},
		{
			name: "it is off", meanwhile: func(d *rescueHost) { d.srv.PowerOff() },
			state: v1alpha1.WaitingNoAnswer, message: "nothing answers there: it may be off, or out of meshi's reach", tries: 3,
		},
		{
			name: "no way there", meanwhile: func(d *rescueHost) { d.silence().Store(true) },
			state: v1alpha1.WaitingNoAnswer, message: "nothing answers there: it may be off, or out of meshi's reach", tries: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.setup.typ = robotType
			d := s.rescueHost(t, tc.setup)
			before := d.waiting()
			if tc.meanwhile != nil {
				tc.meanwhile(d)
			}
			effects := d.srv.Effects()
			before.Status.Waiting = d.host().Status.Waiting
			l := d.loop()
			for try := 1; try <= tc.tries; try++ {
				if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingReady {
					t.Fatalf("after %d looks the host says %s: %s", try-1, w.State, w.Message)
				}
				if n := l.due(t); n != 1 {
					t.Fatalf("the loop looked %d times at try %d", n, try)
				}
				d.clock.Add(waitingAgain)
			}
			if tc.tries == 0 {
				l.due(t)
			}
			h := d.host()
			w := h.Status.Waiting
			d.expectTruth(h)
			d.quiet(effects)
			if w.State != tc.state || !strings.HasPrefix(w.Message, tc.message) {
				t.Fatalf("the host says %s: %q, want %s: %q", w.State, w.Message, tc.state, tc.message)
			}
			if h.Status.Phase != before.Status.Phase || h.Status.LastOperation.ID != before.Status.LastOperation.ID || w.HostKey != before.Status.Waiting.HostKey {
				t.Errorf("phase %s, operation %+v, waiting %+v", h.Status.Phase, h.Status.LastOperation, w)
			}
			said := drain(d.events)
			if tc.tries == 0 {
				if len(said) != 0 || w.By != "admin" || w.OperationID == "" || !w.Since.Equal(&before.Status.Waiting.Since) {
					t.Errorf("events %q, waiting %+v", said, w)
				}
				return
			}
			since := metav1.NewTime(d.clock.Now().Add(-waitingAgain))
			if !w.Since.Equal(&since) {
				t.Errorf("since %s, want %s", w.Since, since)
			}
			typ := v1alpha1.HistoryLeftRescue
			if tc.state == v1alpha1.WaitingNoAnswer {
				typ = v1alpha1.HistoryInRescue
			} else if w.By != "" || w.OperationID != "" {
				t.Errorf("waiting %+v: nobody asked for that", w)
			}
			if hist := waitingHistory(h); len(hist) != 2 || hist[1] != typ+": "+w.Message {
				t.Errorf("history %q", hist)
			}
			if last := h.Status.History[len(h.Status.History)-1]; last.By != "" || last.OperationID != "" {
				t.Errorf("the entry names somebody: %+v", last)
			}
			if want := []string{"Warning " + typ + " " + w.Message}; !slices.Equal(said, want) {
				t.Errorf("events %q, want %q", said, want)
			}
			if tc.state == v1alpha1.WaitingNotThere {
				// that is final: a person has it looked at again, or nobody, unless
				// nothing but the account's key is missing (TestKeyComesBack)
				dials := d.counted(nil)
				l = d.loop()
				for range 30 {
					l.due(t)
					d.clock.Add(waitingAgain)
				}
				if (dials.Load() != 0) != lacksKey(w) {
					t.Errorf("%d connections to a server that is not ready any more", dials.Load())
				}
			}
			if events := d.audit.Events(); len(events) != 0 {
				t.Errorf("audit events %+v", events)
			}
			d.expectNoSecrets()
		})
	}
}

// TestWaitingLoopSilence: a server counts as one that does not answer after
// three looks within five minutes, not after two and not after three with an
// answer between them. One that answers again is ready again, at the next look.
func TestWaitingLoopSilence(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	d.waiting()
	effects := d.srv.Effects()
	silent := d.silence()
	l := d.loop()
	minutes := func(n int) (looked int) {
		t.Helper()
		for range n {
			looked += l.due(t)
			d.clock.Add(time.Minute)
		}
		return looked
	}
	state := func(want v1alpha1.WaitingState, message string) {
		t.Helper()
		if w := d.host().Status.Waiting; w.State != want || w.Message != message {
			t.Fatalf("the host says %s: %q, want %s: %q", w.State, w.Message, want, message)
		}
	}
	silent.Store(true)
	if n := minutes(2); n != 2 {
		t.Errorf("%d looks in two minutes", n)
	}
	silent.Store(false)
	if n := minutes(1); n != 1 {
		t.Errorf("%d looks in the third", n)
	}
	silent.Store(true)
	minutes(13)
	state(v1alpha1.WaitingNoAnswer, silentText)
	noAnswer := d.host().Status.Waiting
	writes := d.writes
	if n := minutes(30); n < 3 || n > 4 {
		t.Errorf("%d looks in half an hour at a server that does not answer", n)
	}
	if d.writes != writes {
		t.Errorf("%d writes about a server that still does not answer", d.writes-writes)
	}
	silent.Store(false)
	minutes(10)
	state(v1alpha1.WaitingReady, readyAgainText)
	h := d.host()
	w := h.Status.Waiting
	if !w.Since.After(noAnswer.Since.Time) || !w.ReadyAt.Equal(&w.Since) || w.By != "admin" || w.OperationID != h.Status.LastOperation.ID {
		t.Errorf("waiting %+v", w)
	}
	if want := []string{"Warning InRescue " + silentText, "Normal InRescue " + readyAgainText}; !slices.Equal(drain(d.events), want) {
		t.Errorf("events are not %q", want)
	}
	if want := []string{"InRescue: " + readyText, "InRescue: " + silentText, "InRescue: " + readyAgainText}; !slices.Equal(waitingHistory(h), want) {
		t.Errorf("history %q", waitingHistory(h))
	}
	// a bad network does not fill the history: the same is not said twice a day
	for range 5 {
		silent.Store(true)
		minutes(13)
		state(v1alpha1.WaitingNoAnswer, silentText)
		silent.Store(false)
		minutes(10)
		state(v1alpha1.WaitingReady, readyAgainText)
	}
	if n := len(waitingHistory(d.host())); n != 3 {
		t.Errorf("%d entries in the history", n)
	}
	d.quiet(effects)
}

// TestWaitingLoopOwnSide: a failure on meshi's own side says nothing about the
// server, however often it comes.
func TestWaitingLoopOwnSide(t *testing.T) {
	s := needSuite(t)
	for name, err := range map[string]error{"no free port": syscall.EADDRNOTAVAIL, "no route": syscall.ENETUNREACH, "no more files": syscall.EMFILE, "cancelled": context.Canceled} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			before := d.waiting()
			var fails atomic.Bool
			fails.Store(true)
			dials := d.counted(func() error {
				if fails.Load() {
					return err
				}
				return nil
			})
			l := d.loop()
			for range 60 {
				l.due(t)
				d.clock.Add(time.Minute)
			}
			if h := d.host(); h.ResourceVersion != before.ResourceVersion || d.writes != 0 || dials.Load() < 6 || len(drain(d.events)) != 0 {
				t.Errorf("%d writes after %d connections; the host says %+v", d.writes, dials.Load(), h.Status.Waiting)
			}
			fails.Store(false)
			for range 10 {
				l.due(t)
				d.clock.Add(time.Minute)
			}
			if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingReady || !w.ReadyAt.After(before.Status.Waiting.ReadyAt.Time) || !w.Since.Equal(&before.Status.Waiting.Since) {
				t.Errorf("once it reaches the server again the host says %+v", w)
			}
		})
	}
}

// TestWaitingLoopStops: a look that ends with meshi says nothing.
func TestWaitingLoopStops(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	before := d.waiting()
	ctx, cancel := context.WithCancel(context.Background())
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			cancel()
			return way(ctx, network, addr)
		}
	})
	l := d.loop()
	for range waitingTries {
		l.step(ctx)
		d.clock.Add(time.Minute)
	}
	if h := d.host(); h.ResourceVersion != before.ResourceVersion {
		t.Errorf("the host says %+v", h.Status.Waiting)
	}
}

// TestWaitingLoopTurns: the loop looks at a server that waits as meshi starts,
// and every ten minutes then; it writes that the server is ready still at most
// every half an hour.
func TestWaitingLoopTurns(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	before := d.waiting()
	effects := d.srv.Effects()
	dials := d.counted(nil)
	l := d.loop()
	if n := l.due(t); n != 1 {
		t.Fatalf("%d looks as meshi starts", n)
	}
	if d.writes != 0 {
		t.Error("a look within half an hour of the last wrote something")
	}
	for range 120 {
		d.clock.Add(time.Minute)
		l.due(t)
	}
	if n := dials.Load(); n != 13 {
		t.Errorf("%d connections in two hours, one as meshi started", n)
	}
	h := d.host()
	w := h.Status.Waiting
	if d.writes < 3 || d.writes > 4 {
		t.Errorf("%d writes in two hours", d.writes)
	}
	if w.State != v1alpha1.WaitingReady || !w.Since.Equal(&before.Status.Waiting.Since) || w.Message != readyText || d.clock.Now().Sub(w.ReadyAt.Time) > readyWrite+waitingEvery {
		t.Errorf("the host says %+v", w)
	}
	if len(waitingHistory(h)) != 1 || len(drain(d.events)) != 0 {
		t.Errorf("history %q", waitingHistory(h))
	}
	d.quiet(effects)
	// a meshi that starts again looks at once
	d.restart()
	was := dials.Load()
	if n := d.loop().due(t); n != 1 || dials.Load() != was+1 {
		t.Errorf("%d looks as meshi starts again", n)
	}
}

// TestWaitingLoopLooksAt: a server that somebody holds, or that is in
// maintenance, is looked at; one of an archived host, of one that the account
// does not list any more, of a paused account or of a host with an operation is
// not, and nothing is written about it.
func TestWaitingLoopLooksAt(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name   string
		change func(*rescueHost)
		looks  bool
	}{
		{"held", func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
				h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse}
			})
		}, true},
		{"in maintenance", func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
		}, true},
		{"archived", func(d *rescueHost) { d.archive() }, false},
		{"Missing", func(d *rescueHost) {
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Phase = v1alpha1.HostMissing })
		}, false},
		{"paused", func(d *rescueHost) { d.pause(true) }, false},
		{"with an operation", func(d *rescueHost) { d.ask(v1alpha1.ActionRefresh, nil) }, false},
		{"with an operation that cleans up", func(d *rescueHost) {
			// (its request is gone)
			d.setStatus(func(h *v1alpha1.MeshiHost) {
				h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "op-1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: v1alpha1.StepBootBack}
			})
		}, false},
		{"never moved there", func(d *rescueHost) { d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting = nil }) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.waiting()
			d.restarts()
			tc.change(d)
			before := d.host()
			dials := d.counted(nil)
			l := d.loop()
			for range 20 {
				l.due(t)
				d.clock.Add(time.Minute)
			}
			h := d.host()
			if tc.looks {
				if h.Status.Waiting.State != v1alpha1.WaitingNotThere {
					t.Errorf("the host says %+v", h.Status.Waiting)
				}
				return
			}
			if dials.Load() != 0 || h.ResourceVersion != before.ResourceVersion || len(drain(d.events)) != 0 {
				t.Errorf("%d connections; the host says %+v", dials.Load(), h.Status.Waiting)
			}
		})
	}
	t.Run("again, once the account goes on", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		d.waiting()
		d.pause(true)
		dials := d.counted(nil)
		l := d.loop()
		l.due(t)
		d.pause(false)
		d.clock.Add(waitingAgain)
		if l.due(t); dials.Load() != 1 {
			t.Errorf("%d connections within a minute", dials.Load())
		}
	})
}

// TestWaitingLoopYields: an operation that begins while the loop looks at a
// server says itself what becomes of that; what the look found is dropped. So
// it is with a host that waits in another rescue system by then.
func TestWaitingLoopYields(t *testing.T) {
	s := needSuite(t)
	for name, meanwhile := range map[string]func(*v1alpha1.MeshiHost){
		"an operation": func(h *v1alpha1.MeshiHost) {
			op := &v1alpha1.OperationStatus{ID: "op-1", Action: v1alpha1.ActionReset, State: v1alpha1.OperationRunning, RequestedBy: "admin"}
			h.Status.LastOperation = op
			powerTakesOut(h, op, time.Now())
		},
		"another rescue system": func(h *v1alpha1.MeshiHost) { h.Status.Waiting.HostKey = "ssh-ed25519 AAAA" },
		"it waits no more":      func(h *v1alpha1.MeshiHost) { h.Status.Waiting = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.waiting()
			d.restarts()
			var once sync.Once
			var after *v1alpha1.MeshiHost
			d.counted(func() error {
				once.Do(func() {
					d.setStatus(meanwhile)
					after = d.host()
				})
				return nil
			})
			d.loop().due(t)
			if h := d.host(); after == nil || h.ResourceVersion != after.ResourceVersion {
				t.Errorf("the host says %+v", h.Status.Waiting)
			}
		})
	}
}

// TestWaitingLoopTakesNoWorker: servers that do not answer keep the loop's
// workers, and no operation waits for them; and an operation that takes the only
// place there is does not keep the loop from its servers.
func TestWaitingLoopTakesNoWorker(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	mark := func(a *v1alpha1.MeshiAccount) {
		a.Labels = map[string]string{labelDirect: "true"}
		a.Spec.HostLabels = map[string]string{labelDirect: "true"}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "waiting-key"}}
	}
	sshd := startSSH(t, "")
	s.secret(t, ns, "waiting-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	clock := &forwardClock{}
	var mu sync.Mutex
	hold, dials := map[string]chan struct{}{}, map[string]int{}
	opts := Options{
		DefaultSyncInterval: time.Hour, MaxConcurrentOperations: 1, Clock: clock,
		Dial: func(_ context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			mu.Lock()
			dials[host]++
			wait := hold[host]
			mu.Unlock()
			if wait != nil {
				<-wait
			}
			return nil, dialError(network, syscall.ETIMEDOUT)
		},
	}
	s.robotAccount(t, ns, "waiting", mark)
	skip := true
	mgr, err := ctrl.NewManager(s.env.Config, ctrl.Options{
		Scheme: s.env.Scheme, Metrics: metricsserver.Options{BindAddress: "0"}, HealthProbeBindAddress: "0",
		Controller: config.Controller{SkipNameValidation: &skip},
		Cache:      cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Setup(mgr, opts); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	var hosts []v1alpha1.MeshiHost
	eventually(t, "the account's hosts", func() error {
		all, err := s.hosts(ns, "waiting")
		if err != nil {
			return err
		}
		hosts = slices.DeleteFunc(all, func(h v1alpha1.MeshiHost) bool {
			return h.Status.Phase != v1alpha1.HostAvailable || h.Status.Addresses.IPv4 == ""
		})
		if len(hosts) < 3 {
			return fmt.Errorf("%d hosts", len(hosts))
		}
		return nil
	})
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	other, waits := hosts[0], hosts[1:]
	workers := min(len(waits), waitingWorkers)
	stuck := make(chan struct{})
	free := sync.OnceFunc(func() { close(stuck) })
	defer free()
	mu.Lock()
	for i := range waits {
		hold[waits[i].Status.Addresses.IPv4] = stuck
	}
	mu.Unlock()
	for i := range waits {
		err := patchStatus(context.Background(), patcher{c: s.c, reader: s.c}, &waits[i], func(h *v1alpha1.MeshiHost) {
			h.Status.Waiting = &v1alpha1.HostWaiting{
				State: v1alpha1.WaitingReady, Since: metav1.Now(), Message: readyText, Address: h.Status.Addresses.IPv4,
				HostKey: hostKeyLine(signer.PublicKey()), Key: "SHA256:" + strings.Repeat("A", 43),
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	looked := func(want int) func() error {
		return func() error {
			clock.shift.Add(int64(time.Minute))
			mu.Lock()
			defer mu.Unlock()
			n := 0
			for i := range waits {
				if dials[waits[i].Status.Addresses.IPv4] > 0 {
					n++
				}
			}
			if n < want {
				return fmt.Errorf("connections to %v", dials)
			}
			return nil
		}
	}
	eventually(t, "the loop's workers in their looks", looked(workers))
	s.waitOperation(t, ns, other.Name, s.requestOperation(t, ns, other.Name, v1alpha1.ActionRefresh, false))

	// an inspection that hangs in the only place that there is
	slow := make(chan struct{})
	mu.Lock()
	hold[other.Status.Addresses.IPv4] = slow
	mu.Unlock()
	defer close(slow)
	s.requestOperation(t, ns, other.Name, v1alpha1.ActionInspect, false)
	eventually(t, "the inspection in its login", func() error {
		mu.Lock()
		defer mu.Unlock()
		if dials[other.Status.Addresses.IPv4] == 0 {
			return errors.New("no connection yet")
		}
		return nil
	})
	mu.Lock()
	clear(dials)
	for i := range waits {
		delete(hold, waits[i].Status.Addresses.IPv4)
	}
	mu.Unlock()
	free()
	eventually(t, "the loop beside the inspection", looked(len(waits)))
	if h, err := s.getHost(ns, other.Name); err != nil || h.Status.LastOperation.State != v1alpha1.OperationRunning {
		t.Errorf("the inspection is %+v (%v)", h.Status.LastOperation, err)
	}
}

// forwardClock runs as the time does, and may be put forward.
type forwardClock struct{ shift atomic.Int64 }

func (c *forwardClock) Now() time.Time { return time.Now().Add(time.Duration(c.shift.Load())) }

// TestWaitingLoopOfMany: the turns of 500 servers, of which half do not answer
// from one moment on, which is more than the loop's workers look at in ten
// minutes. Each is looked at again within twenty minutes, and whether one
// answers is known within the time in which three looks make it one that does
// not.
func TestWaitingLoopOfMany(t *testing.T) {
	const servers = 500
	clock := &testClock{now: time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)}
	hosts := make([]v1alpha1.MeshiHost, servers)
	for i := range hosts {
		hosts[i].Namespace, hosts[i].Name = "default", fmt.Sprintf("node-%d", i)
		hosts[i].Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady}
	}
	r := &HostReconciler{Client: listOfHosts{items: &hosts}, Options: Options{Clock: clock}.withDefaults(nil)}
	l := &waitingLoop{r: r}
	type look struct {
		key  types.NamespacedName
		at   int
		ends time.Time
	}
	start := clock.Now()
	last, began, known := make([]time.Time, servers), make([]time.Time, servers), make([]time.Time, servers)
	var workers [waitingWorkers]*look
	silentAt := start.Add(30 * time.Minute)
	var worst time.Duration
	for clock.Now().Before(start.Add(2 * time.Hour)) {
		now := clock.Now()
		for w := range workers {
			if k := workers[w]; k != nil && !k.ends.After(now) {
				workers[w] = nil
				waiting := hosts[k.at].Status.Waiting
				found := &waitingLook{at: waiting.DeepCopy(), found: foundThere}
				if k.at%2 == 0 && !now.Before(silentAt) {
					found.found = foundSilent
					if began[k.at].IsZero() {
						began[k.at] = now
					}
				}
				if l.end(k.key, found, now) {
					waiting.State, known[k.at] = v1alpha1.WaitingNoAnswer, now
				}
			}
			if workers[w] == nil {
				if key, ok := l.take(context.Background()); ok {
					var i int
					if _, err := fmt.Sscanf(key.Name, "node-%d", &i); err != nil {
						t.Fatal(err)
					}
					if !last[i].IsZero() {
						worst = max(worst, now.Sub(last[i]))
					}
					last[i] = now
					took := time.Second
					if i%2 == 0 && !now.Before(silentAt) {
						took = scanTimeout
					}
					workers[w] = &look{key: key, at: i, ends: now.Add(took)}
				}
			}
		}
		clock.Add(time.Second)
	}
	if worst > 20*time.Minute {
		t.Errorf("a server was not looked at for %s", worst)
	}
	for i := range hosts {
		switch {
		case last[i].IsZero():
			t.Errorf("node-%d was never looked at", i)
		case i%2 == 0 && known[i].IsZero():
			t.Errorf("node-%d does not answer, and nobody knows", i)
		case i%2 == 0 && known[i].Sub(began[i]) > waitingWithin:
			t.Errorf("node-%d: known after %s", i, known[i].Sub(began[i]))
		case i%2 == 0 && known[i].Sub(silentAt) > 30*time.Minute:
			t.Errorf("node-%d: known only %s after it went silent", i, known[i].Sub(silentAt))
		case i%2 != 0 && !known[i].IsZero():
			t.Errorf("node-%d answers, and counts as one that does not", i)
		}
	}
}

// listOfHosts answers a list of the hosts, and that there are no accounts.
type listOfHosts struct {
	client.Client
	items *[]v1alpha1.MeshiHost
}

func (l listOfHosts) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	if hosts, ok := list.(*v1alpha1.MeshiHostList); ok {
		hosts.Items = slices.Clone(*l.items)
	}
	return nil
}

// TestWaitingSlot: the turns of the servers are spread over the ten minutes,
// and each host has the same one after a restart.
func TestWaitingSlot(t *testing.T) {
	now := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	minutes := make([]int, waitingEvery/time.Minute)
	for i := range 1000 {
		key := types.NamespacedName{Namespace: "default", Name: fmt.Sprintf("node-%d", i)}
		at := waitingSlot(key, now)
		if !at.After(now) || at.Sub(now) > waitingEvery {
			t.Fatalf("%s: %s after %s", key, at, now)
		}
		if next := waitingSlot(key, at); next.Sub(at) != waitingEvery {
			t.Fatalf("%s: %s after its turn at %s", key, next.Sub(at), at)
		}
		minutes[at.Sub(now)/time.Minute%time.Duration(len(minutes))]++
	}
	for i, n := range minutes {
		if n < 50 || n > 150 {
			t.Errorf("%d of 1000 turns in minute %d", n, i)
		}
	}
}

// TestWaitingPowerActions: a power action on a server that waits in the rescue
// system writes first that it leaves that, and by whom; then the request goes
// to the ISP. The system that starts then may be somebody's, so meshi does not
// log in there by itself.
func TestWaitingPowerActions(t *testing.T) {
	s := needSuite(t)
	const rebootTaken = "admin asked to reboot it, and the ISP took that: check again whether it still waits"
	const leaving, unknown = v1alpha1.WaitingRunsLeaving, v1alpha1.WaitingRunsUnknown
	for _, tc := range []struct {
		typ                          v1alpha1.ProviderType
		action, effect, asked, ended string
		system                       string
		// runs is what the host says of the system that runs there as the ISP
		// carries the action out, and then.
		runs, then v1alpha1.WaitingRuns
	}{
		{robotType, v1alpha1.ActionReset, "reset 1", "admin asked to reset it", "admin reset it: it starts from its disks", installtest.SystemRunning, leaving, leaving},
		{cloudType, v1alpha1.ActionReset, "reset 1", "admin asked to reset it", "admin reset it: it starts from its disks", installtest.SystemRunning, leaving, leaving},
		{robotType, v1alpha1.ActionPowerOffHard, "power-off 2", "admin asked to switch it off", "admin switched it off", installtest.SystemOff, unknown, ""},
		{cloudType, v1alpha1.ActionPowerOffHard, "power-off 2", "admin asked to switch it off", "admin switched it off", installtest.SystemOff, unknown, ""},
		// its system is asked to: the power says whether it went down, and
		// nothing says whether it restarted
		{cloudType, v1alpha1.ActionPowerOff, "power-off 2", "admin asked to switch it off", "admin switched it off", installtest.SystemOff, unknown, ""},
		{robotType, v1alpha1.ActionPowerOff, "power-off 2", "admin asked to switch it off", "admin switched it off", installtest.SystemOff, unknown, ""},
		{cloudType, v1alpha1.ActionReboot, "reset 1", "admin asked to reboot it", rebootTaken, installtest.SystemRunning, leaving, leaving},
		{robotType, v1alpha1.ActionReboot, "reset 1", "admin asked to reboot it", rebootTaken, installtest.SystemRunning, leaving, leaving},
	} {
		t.Run(string(tc.typ)+", "+tc.action, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: tc.typ})
			d.waiting()
			d.stopEffect, d.atEffect = tc.effect, func() {
				h := d.host()
				if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != tc.asked || w.Runs != tc.runs || w.By != "admin" || h.Status.Acquisition.Arrival != v1alpha1.ArrivalBefore {
					t.Errorf("as the ISP does it the host says %+v, arrival %q", w, h.Status.Acquisition.Arrival)
				}
			}
			req := d.ask(tc.action, nil)
			h := d.run("")
			w := h.Status.Waiting
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !d.stopped {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			d.expectServer(tc.system)
			if w.State != v1alpha1.WaitingNotThere || w.Message != tc.ended || w.Runs != tc.then || w.By != "admin" || w.OperationID != req.ID {
				t.Errorf("the host says %+v", w)
			}
			if hist := waitingHistory(h); !slices.Equal(hist, []string{"InRescue: " + readyText, "LeftRescue: " + tc.asked}) {
				t.Errorf("history %q", hist)
			}
			if said := drain(d.events); !hasEvent(said, "Normal LeftRescue "+tc.asked) {
				t.Errorf("events %q", said)
			}
			if d.loop().due(t) != 0 {
				t.Error("the loop still looks at it")
			}
		})
	}
}

// TestWaitingPowerOn: a server that answers in the rescue system is on, and
// switching it on does nothing to it, also where the last listing is from before
// it was moved there and says that it is off. One that does not answer may be off:
// it starts from its disks then. One that is off, as the ISP said, does, and the
// host says so without an if.
func TestWaitingPowerOn(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		off, told bool
		message   string
		runs      v1alpha1.WaitingRuns
		// before is called before the server is moved there.
		before func(*rescueHost)
	}{
		"it is there":        {},
		"it was listed off":  {before: (*rescueHost).listedOff},
		"it does not answer": {off: true, message: "admin switched it on, and it starts from its disks if it was off: check again whether it still waits", runs: v1alpha1.WaitingRunsLeaving},
		"the ISP says off":   {off: true, told: true, message: "admin switched it on: it starts from its disks"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			if tc.before != nil {
				tc.before(d)
			}
			before := d.waiting().Status.Waiting
			if tc.off {
				d.srv.PowerOff()
				l := d.loop()
				for range waitingTries {
					l.due(t)
					d.clock.Add(waitingAgain)
				}
			}
			if tc.told {
				d.listedOff()
			}
			d.ask(v1alpha1.ActionPowerOn, nil)
			h := d.run("")
			w := h.Status.Waiting
			if tc.off {
				d.expectServer(installtest.SystemRunning)
				if w.State != v1alpha1.WaitingNotThere || w.Message != tc.message || w.Runs != tc.runs || w.By != "admin" {
					t.Errorf("the host says %+v", w)
				}
				return
			}
			d.expectServer(installtest.SystemRescue)
			if w.State != v1alpha1.WaitingReady || !w.Since.Equal(&before.Since) || w.OperationID != before.OperationID {
				t.Errorf("the host says %+v, before %+v", w, before)
			}
		})
	}
}

// TestWaitingPowerLost: nobody knows whether a power action went through whose
// answer got lost, or which the ISP refused. The host never says that the server
// waits then; a check finds it where it is.
func TestWaitingPowerLost(t *testing.T) {
	s := needSuite(t)
	const lost = "admin asked to reset it, and nothing says that this went through: check again whether it still waits"
	path := func(d *rescueHost) string { return fmt.Sprintf("/reset/%d", d.server) }
	for _, tc := range []struct {
		name string
		do   func(*rescueHost)
		// there says that the server waits still.
		there bool
	}{
		{"the answer", func(d *rescueHost) {
			d.stopEffect, d.atEffect = "reset 1", nil
			d.ask(v1alpha1.ActionReset, nil)
		}, false},
		{"refused", func(d *rescueHost) {
			d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: path(d), Status: http.StatusConflict, Code: "RESET_FAILED", Times: 1})
			d.ask(v1alpha1.ActionReset, nil)
		}, true},
		{"withdrawn while the ISP has it wait", func(d *rescueHost) {
			d.robot.Fail(fakehetzner.Failure{Path: path(d), Status: http.StatusForbidden, Code: "RATE_LIMIT_EXCEEDED"})
			d.ask(v1alpha1.ActionReset, nil)
			d.once()
			h := d.host()
			if w := h.Status.Waiting; h.Status.LastOperation.State != v1alpha1.OperationPending || w.State != v1alpha1.WaitingNotThere ||
				w.Message != "admin asked to reset it, and the ISP has not taken that yet" {
				d.t.Errorf("while it waits the operation is %+v and the host says %+v", h.Status.LastOperation, w)
			}
			d.removeRequest()
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.letIn()
			d.readable()
			before := d.waiting().Status.Waiting
			tc.do(d)
			h := d.run("")
			w := h.Status.Waiting
			if h.Status.LastOperation.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Message != lost || w.Runs != v1alpha1.WaitingRunsLeaving {
				t.Fatalf("the operation is %+v and the host says %+v", h.Status.LastOperation, w)
			}
			if d.loop().due(t) != 0 {
				t.Error("the loop looks at a server that somebody took out")
			}
			resets := d.srv.Count("reset")
			d.clock.Add(backLimit)
			d.ask(v1alpha1.ActionInspect, nil)
			h = d.run("")
			w = h.Status.Waiting
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("the check ended %s: %s", op.State, op.Message)
			}
			d.expectTruth(h)
			if d.srv.Count("reset") != resets {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			if !tc.there {
				d.expectServer(installtest.SystemRunning)
				if w.State != v1alpha1.WaitingNotThere || w.Message != ownRunsText || w.Runs != "" || w.By != "admin" {
					t.Errorf("the host says %+v", w)
				}
				return
			}
			d.expectServer(installtest.SystemRescue)
			if w.State != v1alpha1.WaitingReady || w.Runs != "" || w.Message != readyFoundText || w.HostKey != before.HostKey || w.By != "" {
				t.Errorf("the host says %+v", w)
			}
		})
	}
}

// TestWaitingInspected: an inspection and an acquisition read a server that
// waits in the rescue system there, with the account's key. The host's own login,
// its password and the host keys recorded of the server's own system are neither
// used nor changed; the server is not restarted, and waits on.
func TestWaitingInspected(t *testing.T) {
	s := needSuite(t)
	for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
		for _, login := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, own login %t", action, login), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType, login: login})
				d.readable()
				before := d.waiting()
				effects := d.srv.Effects()
				if login {
					// what is written there is not to be used
					s.giveLogin(t, d.key, v1alpha1.HostLogin{User: "deploy", Auth: v1alpha1.LoginPassword, Port: 2222, HostKey: d.runningKey()}, ownPassword)
				}
				d.ask(action, nil)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, " in the rescue system: ") {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				d.expectServer(installtest.SystemRescue)
				d.expectTruth(h)
				d.quiet(effects)
				if want := "ready in the rescue system"; w.State != v1alpha1.WaitingReady || w.Message != want || !w.Since.Equal(&before.Status.Waiting.Since) ||
					!w.ReadyAt.Time.Equal(d.clock.Now()) || w.OperationID != before.Status.Waiting.OperationID {
					t.Errorf("the host says %+v, before %+v", w, before.Status.Waiting)
				}
				if h.Status.Inspection.HostKey != before.Status.Inspection.HostKey || h.Status.Inspection.LoginHostKey != before.Status.Inspection.LoginHostKey {
					t.Errorf("the host keys are %+v, before %+v", h.Status.Inspection, before.Status.Inspection)
				}
				if !h.Status.Hardware.CollectedAt.Time.Equal(d.clock.Now()) || !h.Status.Inspection.LastInspected.Time.Equal(d.clock.Now()) {
					t.Errorf("the hardware is from %s", h.Status.Hardware.CollectedAt)
				}
				if h.Status.Disks == nil || h.Status.Disks.At == nil || !h.Status.Disks.At.Time.Equal(d.clock.Now()) || h.Status.Disks.From != v1alpha1.DisksFromRescue {
					t.Errorf("the disks: %+v", h.Status.Disks)
				}
				if a := h.Status.Acquisition; action == v1alpha1.ActionAcquire && a.Via != v1alpha1.AcquiredViaRescue {
					t.Errorf("acquired via %q", a.Via)
				}
				for _, c := range d.commands {
					if !strings.HasPrefix(c, "root ") {
						t.Errorf("ran %q", c)
					}
				}
				d.expectNoSecrets()
			})
		}
	}
}

// TestWaitingInspectedElsewhere: a server that says that it waits and does not
// is read in the system that runs, as any other, and the host says so. One that
// is there and does not let meshi in is not read, also not with a password.
func TestWaitingInspectedElsewhere(t *testing.T) {
	s := needSuite(t)
	t.Run("its own system runs", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		d.letIn()
		d.readable()
		d.waiting()
		d.restarts()
		effects := d.srv.Effects()
		d.ask(v1alpha1.ActionInspect, nil)
		h := d.run("")
		d.quiet(effects)
		if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || strings.Contains(op.Message, "rescue") || w.State != v1alpha1.WaitingNotThere || w.Message != ownRunsText {
			t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
		}
		if want := []string{"InRescue: " + readyText, "LeftRescue: " + ownRunsText}; !slices.Equal(waitingHistory(h), want) {
			t.Errorf("history %q", waitingHistory(h))
		}
	})
	t.Run("another key", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType, account: func(a *v1alpha1.MeshiAccount) {
			a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "rescue-password"}
		}})
		s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: ownPassword})
		d.waiting()
		d.setKey(d.key.Namespace, false)
		effects := d.srv.Effects()
		d.ask(v1alpha1.ActionInspect, nil)
		h := d.run("")
		d.quiet(effects)
		if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Message != otherKeyText ||
			!strings.Contains(op.Message, "the server was left in the rescue system, and meshi read nothing there: "+otherKeyText) {
			t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
		}
		d.expectNoSecrets()
	})
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		before := d.waiting().Status.Waiting
		d.silence().Store(true)
		d.ask(v1alpha1.ActionInspect, nil)
		h := d.run("")
		if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingReady || !w.ReadyAt.Equal(before.ReadyAt) {
			t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
		}
	})
}

// TestWaitingTriesNoPassword: the passwords that the host and the account have
// for the server's own system go to no system that answers in the place of the
// rescue system, nor to that.
func TestWaitingTriesNoPassword(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: cloudType, account: func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "rescue-password"}
	}})
	s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: ownPassword})
	d.readable()
	g := d.passwords()
	d.stay = func(*installtest.Command) (int, bool) { g.set(true); return 0, true }
	d.move(v1alpha1.ThenWait)
	if h := d.run(""); !v1alpha1.WaitsInRescue(h) {
		t.Fatalf("the server does not wait: %s", h.Status.LastOperation.Message)
	}
	s.giveLogin(t, d.key, v1alpha1.HostLogin{User: "root", Auth: v1alpha1.LoginPassword, Port: 22, HostKey: d.runningKey()}, ownPassword)
	g.set(false) // somebody turned them on again
	tried := g.tried
	l := d.loop()
	for range 3 {
		l.due(t)
		d.clock.Add(waitingEvery)
	}
	d.ask(v1alpha1.ActionInspect, nil)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	if g.tried != tried {
		t.Errorf("%d passwords were tried", g.tried-tried)
	}
}
