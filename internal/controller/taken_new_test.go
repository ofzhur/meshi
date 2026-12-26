// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// These tests have two meshis at the new servers of an account (as taken_test.go has at
// an operation): the first one saw a server come, moves it by itself, and sleeps;
// another one, which knows only what the store says, goes on, or a person takes the
// server; and the first one wakes up. Nobody asked for that move, so whatever is not
// certain leaves the server to a person, and nothing may happen to it any more.

// another has another meshi in the place of this one while do runs.
func (g *arrivalGate) another(do func()) {
	accounts, hosts := g.accounts, g.hosts
	defer func() { g.accounts, g.hosts = accounts, hosts }()
	g.restart()
	do()
}

// between is a client that has around do each write: write is that write.
type between struct {
	client.Client
	around func(obj client.Object, write func() error) error
}

func (b between) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	return b.around(obj, func() error { return b.Client.Create(ctx, obj, opts...) })
}

func (b between) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	return b.around(obj, func() error { return b.Client.Patch(ctx, obj, patch, opts...) })
}

func (b between) Status() client.SubResourceWriter {
	return betweenStatus{b.Client.Status(), b.around}
}

type betweenStatus struct {
	client.SubResourceWriter
	around func(obj client.Object, write func() error) error
}

func (b betweenStatus) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	return b.around(obj, func() error { return b.SubResourceWriter.Patch(ctx, obj, patch, opts...) })
}

// writes has around do each write of this meshi from now on.
func (g *arrivalGate) writes(around func(obj client.Object, write func() error) error) {
	g.accounts.Client, g.hosts.Client = between{g.cached, around}, between{g.cached, around}
}

// pausedBefore has this meshi call at right before each of its writes, with the number
// of the write and its object; not for the server that was there before.
func (g *arrivalGate) pausedBefore(at func(n int, obj client.Object)) {
	n := 0
	g.writes(func(obj client.Object, write func() error) error {
		if obj.GetName() != cloudHost(there) {
			n++
			at(n, obj)
		}
		return write()
	})
}

// pausedAtLook has the host controller of this meshi call at right before each look past
// the cache at the host that came, with the number of the look.
func (g *arrivalGate) pausedAtLook(at func(n int)) {
	n := 0
	g.hosts.APIReader = pausingReader{g.c, func(key client.ObjectKey, obj client.Object) {
		if _, ok := obj.(*v1alpha1.MeshiHost); ok && key.Name == cloudHost(comes) {
			n++
			at(n)
		}
	}}
}

// maybe is a host; nil where there is none yet.
func (g *arrivalGate) maybe(id int) *v1alpha1.MeshiHost {
	var h v1alpha1.MeshiHost
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(id)}, &h); err != nil {
		return nil
	}
	return &h
}

// rests has everything of this meshi go on until nothing is left to do for the server
// that came, the loop that looks at the servers which wait too.
func (g *arrivalGate) rests() *v1alpha1.MeshiHost {
	g.t.Helper()
	was := g.quiets(comes)
	g.loop().due(g.t)
	if h := g.host(comes); !v1alpha1.OperationActive(h) && reflect.DeepEqual(waitingNow(h), waitingNow(was)) {
		return h
	}
	return g.quiets(comes)
}

// waitingNow is where a host says that its server is, without when that was seen.
func waitingNow(h *v1alpha1.MeshiHost) *v1alpha1.HostWaiting {
	w := h.Status.Waiting.DeepCopy()
	if w != nil {
		w.ReadyAt = nil
	}
	return w
}

// kept is what the store kept of a host, whichever meshi wrote it.
type kept struct {
	mu sync.Mutex
	// moves are the IDs of the moves that meshi asked for by itself.
	moves map[string]bool
	left  bool
	bad   []string
	// seen is what the server saw before, and may what a person asked for since.
	seen []string
	may  map[string]int
	// slept: the first meshi did. theirs is what the server had seen as it woke up; nil
	// where there was still something to do.
	slept  bool
	theirs []string
	// stored is what was stored then, where the first one slept in a look at the host.
	stored []string
	// failed: the move did not go through, and the other one counts that.
	failed bool
}

func (k *kept) look(h *v1alpha1.MeshiHost) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if req := v1alpha1.MoveAsked(h); req != nil && req.RequestedBy == RequestedBy {
		k.moves[req.ID] = true
	}
	if v1alpha1.WasThereBefore(h) {
		k.left = true
	} else if k.left && v1alpha1.CameNew(h) {
		k.bad = append(k.bad, "it was left to a person, and is new again")
	}
}

// watches looks at whatever any meshi stores of a host from now on.
func (g *arrivalGate) watches(id int) *kept {
	g.syncs = 1
	k := &kept{moves: map[string]bool{}, seen: g.arrivals[id].srv.Effects(), may: map[string]int{}}
	look := func(obj client.Object, err error) error {
		if h, ok := obj.(*v1alpha1.MeshiHost); ok && err == nil && h.Name == cloudHost(id) {
			k.look(h)
		}
		return err
	}
	g.cached.Client = interceptor.NewClient(g.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			err := c.Patch(ctx, obj, patch, opts...)
			if err != nil && patch.Type() == types.JSONPatchType && apierrors.ReasonForError(err) == metav1.StatusReasonUnknown {
				// a test that does not hold, as an API server answers it
				return apierrors.NewBadRequest(err.Error())
			}
			return look(obj, err)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			return look(obj, c.SubResource(sub).Patch(ctx, obj, patch, opts...))
		},
	})
	return k
}

// stored is the host that came and its MeshiHostDisks, as they are stored.
func (g *arrivalGate) stored() []string {
	var out []string
	for _, obj := range []client.Object{&v1alpha1.MeshiHost{}, &v1alpha1.MeshiHostDisks{}} {
		if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(comes)}, obj); err == nil {
			out = append(out, obj.GetResourceVersion())
		}
	}
	return out
}

// expectOnce checks that what meshi did by itself with the server that came happened
// once, and that it is where its host says: in the rescue system, as a new one, or with
// its own system running, a person's.
func (g *arrivalGate) expectOnce(k *kept, moves int) *v1alpha1.MeshiHost {
	g.t.Helper()
	h, a := g.host(comes), g.arrivals[comes]
	if len(k.bad) > 0 || len(k.moves) > moves {
		g.t.Errorf("%q; meshi asked for %d moves, %d were due at most", k.bad, len(k.moves), moves)
	}
	ends := map[string]int{}
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryOperation {
			ends[e.OperationID]++
		}
	}
	told := map[string]int{}
	for _, name := range []string{audit.OperationSucceeded, audit.OperationFailed, audit.OperationCancelled} {
		for _, e := range g.audit.Named(name) {
			if e.Target.Name == h.Name {
				told[e.Details["operationID"]]++
			}
		}
	}
	for id, n := range ends {
		if n != 1 || told[id] != 1 {
			g.t.Errorf("operation %s has %d ends in the history, and the audit log has %d", id, n, told[id])
		}
	}
	got, did := a.srv.Effects(), map[string]int{}
	for _, e := range got[len(k.seen):] {
		did[e]++
	}
	if k.theirs != nil && !slices.Equal(got, k.theirs) {
		g.t.Errorf("the server saw %q, and %q before the first meshi woke up", got, k.theirs)
	}
	if did["reset"] > k.may["reset"] || did["power-off"] > moves+k.may["power-off"] || did["arm"] > moves+k.may["arm"] {
		g.t.Errorf("the server saw %q, and %q before", got[len(k.seen):], k.seen)
	}
	if n := len(g.hosts.Options.moves.failed); k.failed && n > 0 {
		g.t.Error("both count the move that did not go through")
	}
	if v1alpha1.WaitsInRescue(h) {
		if got := a.srv.System(); got != installtest.SystemRescue {
			g.t.Errorf("the host says that it waits, and it runs %s: %+v", got, h.Status.Waiting)
		}
		return h
	}
	if a.rescueAge.Made.IsZero() {
		expectOwnSystem(g.t, a)
	}
	if v1alpha1.CameNew(h) || v1alpha1.DecidedByRule(g.decision(comes)) || h.Status.Phase == v1alpha1.HostAvailable {
		g.t.Errorf("%s, arrival %+v, waiting %+v, operation %+v, decided by the rule: %t", h.Status.Phase, h.Status.Acquisition, h.Status.Waiting,
			h.Status.LastOperation, v1alpha1.DecidedByRule(g.decision(comes)))
	}
	return h
}

// newServerWays are the ways on which meshi does something by itself with a server that
// came: starts gets it there, and goes has meshi go on until nothing is left to do.
var newServerWays = []struct {
	name   string
	starts func(t *testing.T) *arrivalGate
	goes   func(*arrivalGate)
	moves  int
}{
	{"a move", func(t *testing.T) *arrivalGate {
		g := newArrivals(t)
		g.arrives(comes)
		return g
	}, func(g *arrivalGate) {
		g.sync()
		g.rests()
	}, 1},
	{"a move back", func(t *testing.T) *arrivalGate {
		g := newArrivals(t)
		a := g.arrives(comes)
		g.sync()
		g.quiets(comes)
		g.expectWaits(comes, v1alpha1.DisksFreePolicy)
		g.loop().due(t)
		a.srv.Reset()
		expectOwnSystem(t, a)
		a.age.Started = g.clock.Now()
		g.clock.Add(waitingEvery)
		return g
	}, func(g *arrivalGate) {
		g.loop().due(g.t)
		g.rests()
	}, 1},
	{"a move that fails", func(t *testing.T) *arrivalGate {
		g := newArrivals(t)
		g.arrives(comes)
		if err := g.cloud.IgnoreButton(comes, true); err != nil {
			t.Fatal(err)
		}
		return g
	}, func(g *arrivalGate) {
		g.sync()
		g.rests()
	}, 1},
	{"handed over", func(t *testing.T) *arrivalGate {
		g := newArrivals(t)
		g.handedOver(comes)
		return g
	}, func(g *arrivalGate) {
		g.sync()
		g.rests()
	}, 0},
}

// TestTakenNewServer: another meshi goes on right before each write of the first one, and
// before each of its looks past the cache at the host, to the end, by one step or by one
// sync, or somebody takes the server for themselves. It is asked to shut down once at
// most, never reset, and nothing happens to it once it is somebody's. Where the other one
// brought all to its end, the first one writes nothing more in that look.
func TestTakenNewServer(t *testing.T) {
	for _, way := range newServerWays {
		t.Run(way.name, func(t *testing.T) {
			writes, reads, all := 0, 0, 0
			alone := way.starts(t)
			k := alone.watches(comes)
			goesOn := func() bool {
				h := alone.maybe(comes)
				ended := h != nil && (h.Status.Phase == v1alpha1.HostAvailable || h.Status.LastOperation != nil && h.Status.LastOperation.State == v1alpha1.OperationFailed)
				return !ended || v1alpha1.OperationActive(h) || v1alpha1.StepsActive(h)
			}
			alone.pausedBefore(func(n int, _ client.Object) {
				if all = n; goesOn() {
					writes = n + 1 // (those after it only say that all is as it was)
				}
			})
			alone.pausedAtLook(func(n int) {
				if goesOn() {
					reads = n
				}
			})
			way.goes(alone)
			alone.expectOnce(k, way.moves)
			fails := way.name == "a move that fails"
			if v1alpha1.WaitsInRescue(alone.host(comes)) == fails || fails != (len(alone.hosts.Options.moves.failed) > 0) {
				t.Fatalf("ended as %+v", alone.host(comes).Status.LastOperation)
			}
			taken := func(how string, n int, look bool) {
				before := "write"
				if look {
					before = "look"
				}
				t.Run(fmt.Sprintf("%s before %s %d", how, before, n), func(t *testing.T) {
					t.Parallel()
					g := way.starts(t)
					k, first := g.watches(comes), g.hosts
					// one that is only late with the disks may have looked at the host just
					// before: that write goes out
					sleeps := func(disks bool) {
						g.another(func() { g.meanwhile(k, how) })
						if g.in == first && how == "another goes on" && !disks {
							k.stored = g.stored()
						}
					}
					if look {
						g.pausedAtLook(func(at int) {
							if at == n {
								sleeps(false)
							}
						})
					} else {
						g.pausedBefore(func(at int, obj client.Object) {
							if _, disks := obj.(*v1alpha1.MeshiHostDisks); at == n {
								sleeps(disks)
							}
						})
					}
					g.looked = func(r *HostReconciler) {
						if r != first || k.stored == nil {
							return
						}
						if got := g.stored(); !slices.Equal(got, k.stored) {
							t.Errorf("it wrote over what another one did: versions %q, and %q before", got, k.stored)
						}
						k.stored = nil
					}
					if way.goes(g); !k.slept {
						t.Fatal("it did not sleep")
					}
					g.expectOnce(k, way.moves)
				})
			}
			for n := 1; n <= min(writes, all); n++ {
				// (not each of them before each write: that takes many minutes)
				hows := []string{"another goes on", []string{"another takes one step", "somebody takes it", "somebody has it moved"}[n%3]}
				if fails {
					hows = []string{[]string{"another goes on", "another takes one step"}[n%2]}
				}
				for _, how := range hows {
					taken(how, n, false)
				}
			}
			for n := 1; n <= reads && !fails; n++ {
				taken("another goes on", n, true)
			}
		})
	}
}

// meanwhile is what happens while the first meshi sleeps. Where that is over then, the
// server sees nothing more (kept.theirs).
func (g *arrivalGate) meanwhile(k *kept, how string) {
	g.t.Helper()
	a := g.arrivals[comes]
	k.slept = true
	defer func() { k.failed = len(g.hosts.Options.moves.failed) > 0 }()
	if how == "another takes one step" {
		g.once(comes)
		return
	}
	if g.sync(); how != "another goes on" && v1alpha1.OperationActive(g.host(comes)) {
		g.withdraw(comes)
		k.may["reset"]++ // (the cancel may have to take it out of the rescue system)
	}
	h := g.rests()
	switch how {
	case "somebody takes it":
		if !v1alpha1.WaitsInRescue(h) {
			a.log.Login(g.clock.Now(), "198.51.100.7 50122")
		}
	case "somebody has it moved":
		k.may["reset"]++
		k.may["power-off"]++
		k.may["arm"]++
		g.ask(comes, v1alpha1.ActionAcquireRescue, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait})
		g.rests()
	}
	k.theirs = append([]string{}, a.srv.Effects()...)
}

// TestTakenNewServerAtLogin: the first meshi sleeps while it logs in to the server: as it
// is acquired, right before its move, and right before it is asked to shut down, and
// again before the move back. The proof that nobody uses the server is worth nothing
// once another one had it.
func TestTakenNewServerAtLogin(t *testing.T) {
	for _, way := range newServerWays[:2] {
		t.Run(way.name, func(t *testing.T) {
			run := func(t *testing.T, n int32, meanwhile func(*arrivalGate, *kept)) (*arrivalGate, *kept, int32) {
				g := way.starts(t)
				k, first := g.watches(comes), g.hosts
				var logins atomic.Int32
				// (a server that shuts down meanwhile ends that login, and the first meshi
				// wakes up at its next write, or at the end of that look)
				var asleep sync.Mutex
				wakes := func() {
					asleep.Lock()
					defer asleep.Unlock()
				}
				g.pausedBefore(func(int, client.Object) { wakes() })
				g.looked = func(r *HostReconciler) {
					if r == first {
						wakes()
					}
				}
				g.arrivals[comes].atAge = func() {
					if g.hosts == first && logins.Add(1) == n {
						asleep.Lock()
						defer asleep.Unlock()
						g.another(func() { meanwhile(g, k) })
					}
				}
				way.goes(g)
				return g, k, logins.Load()
			}
			alone, k, logins := run(t, 0, nil)
			alone.expectOnce(k, way.moves)
			if want := map[string]int32{"a move": 3, "a move back": 2}[way.name]; logins != want {
				t.Fatalf("%d logins ask how old its system is, want %d", logins, want)
			}
			for n := int32(1); n <= logins; n++ {
				for _, how := range []string{"another goes on", "another takes one step", "somebody takes it", "somebody has it moved"} {
					t.Run(fmt.Sprintf("%s at login %d", how, n), func(t *testing.T) {
						t.Parallel()
						g, k, _ := run(t, n, func(g *arrivalGate, k *kept) { g.meanwhile(k, how) })
						g.expectOnce(k, way.moves)
					})
				}
			}
		})
	}
}

// TestTakenHandedOver: the first meshi sleeps while it reads a server that waits in the
// ISP's rescue system, or once it has written what it read; another one leaves that to a
// person, and they work there. The first one does not turn their password logins off.
func TestTakenHandedOver(t *testing.T) {
	for name, wrote := range map[string]bool{"as it reads the server": false, "once it wrote that": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.handedOver(comes)
			k, first, slept := g.watches(comes), g.hosts, false
			sleeps := func() {
				if g.hosts == first && !slept {
					slept = true
					g.another(func() {
						g.sync()
						g.quiets(comes)
					})
				}
			}
			if wrote {
				g.writes(func(obj client.Object, write func() error) error {
					err := write()
					if d, ok := obj.(*v1alpha1.MeshiHostDisks); ok && d.Status.Survey != nil {
						sleeps()
					}
					return err
				})
			} else {
				a.atLook = func(int) { sleeps() }
			}
			g.sync()
			h := g.quiets(comes)
			if !slept || a.closed > 0 {
				t.Errorf("slept: %t, password logins turned off %d times", slept, a.closed)
			}
			if g.expectOnce(k, 0); h.Status.Waiting != nil || !strings.HasPrefix(v1alpha1.ArrivalLeft(h), leftAnew) {
				t.Errorf("left as %q, waiting %+v", v1alpha1.ArrivalLeft(h), h.Status.Waiting)
			}
		})
	}
}

// TestTakenReturnJudged: somebody holds a server right before meshi asks for its move
// back, and meshi is about to say on the host why it does not move it. Meanwhile they
// release it and have it moved: the host says nothing of the kind while that runs.
func TestTakenReturnJudged(t *testing.T) {
	t.Parallel()
	g := newServerWays[1].starts(t)
	held, slept := false, false
	g.writes(func(obj client.Object, write func() error) error {
		switch h, ok := obj.(*v1alpha1.MeshiHost); {
		case !ok || h.Name != cloudHost(comes):
		case !held && v1alpha1.MoveAsked(h) != nil:
			held = true
			g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} })
		case held && !slept && h.Status.Waiting != nil && strings.Contains(h.Status.Waiting.Message, notBackText):
			slept = true
			g.another(func() {
				g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
				g.ask(comes, v1alpha1.ActionAcquireRescue, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait})
				g.once(comes)
			})
		}
		return write()
	})
	g.loop().due(t)
	h := g.host(comes)
	if !slept || !v1alpha1.OperationActive(h) || strings.Contains(h.Status.Waiting.Message, notBackText) {
		t.Errorf("slept: %t, and the host says %+v while %+v runs", slept, h.Status.Waiting, h.Status.LastOperation)
	}
	if h = g.rests(); !v1alpha1.WaitsInRescue(h) {
		t.Errorf("the host says %+v", h.Status.Waiting)
	}
}

// TestTakenLeft: somebody took the rule's decision back, and the first meshi is about to
// leave the server to a person. Meanwhile it is inspected: the first one decides anew,
// and writes nothing over that.
func TestTakenLeft(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	g.arrives(comes)
	g.sync()
	g.until(comes, "the rule's decision", func(*v1alpha1.MeshiHost) bool { return g.decision(comes) != nil })
	g.changeDisks(comes, func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = nil })
	first, stored := g.hosts, []string(nil)
	g.writes(func(obj client.Object, write func() error) error {
		if h, ok := obj.(*v1alpha1.MeshiHost); ok && g.hosts == first && stored == nil && v1alpha1.WasThereBefore(h) {
			g.another(func() {
				req := g.ask(comes, v1alpha1.ActionInspect, nil)
				g.until(comes, "the end of the inspection", func(h *v1alpha1.MeshiHost) bool {
					return h.Status.LastOperation.ID == req.ID && !v1alpha1.OperationActive(h)
				})
			})
			stored = g.stored()
		}
		return write()
	})
	g.once(comes)
	if h := g.host(comes); stored == nil || !slices.Equal(g.stored(), stored) || !v1alpha1.CameNew(h) {
		t.Errorf("versions %q, %q before; arrival %+v", g.stored(), stored, h.Status.Acquisition)
	}
	g.quiets(comes)
	g.expectLeft(comes, leftTakenBack)
}

// TestTakenKnownServers: the first meshi sleeps in the middle of a sync, another one, or
// a person, changes what that goes by, and the first one wakes up. What it listed is not
// what is so any more: it writes nothing over the list of the account's servers, and
// none that it has seen come is new.
func TestTakenKnownServers(t *testing.T) {
	// closed is what the list has to say of these numbers in the end.
	closed := func(ids ...string) func(*testing.T, *arrivalGate) {
		return func(t *testing.T, g *arrivalGate) {
			t.Helper()
			if known := v1alpha1.KnownOf(g.account()); known == nil || known.ClosedAt == nil || !slices.Equal(known.IDs, ids) {
				t.Errorf("the list is %+v, want it closed with %q", known, ids)
			}
		}
	}
	for _, tc := range []struct {
		name string
		// first has the account be as the first meshi begins its sync.
		first func(*arrivalGate)
		// at says of a write whether the first meshi sleeps before it; "read" is its look
		// past the cache at the account.
		at        func(obj client.Object, read bool) bool
		meanwhile func(*testing.T, *arrivalGate)
		expect    func(*testing.T, *arrivalGate)
	}{
		{
			name: "both see a server come", first: func(g *arrivalGate) { g.arrives(comes) },
			at:        func(obj client.Object, read bool) bool { return isAccount(obj) && !read },
			meanwhile: func(_ *testing.T, g *arrivalGate) { g.sync() },
			expect:    closed("1", "2"),
		},
		{
			name: "a server came and went", first: func(g *arrivalGate) { g.arrives(comes) },
			at: func(obj client.Object, read bool) bool { return isAccount(obj) && !read },
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.sync()
				g.delete(comes)
			},
			expect: closed("1", "2"),
		},
		{
			name: "its host was made and removed", first: func(g *arrivalGate) { g.arrives(comes) },
			at: func(obj client.Object, read bool) bool { return isHost(obj, comes) },
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.sync()
				g.delete(comes)
			},
			expect: closed("1", "2"),
		},
		{
			name: "its host was made by a sync that failed at another one, and removed", first: func(g *arrivalGate) { g.arrives(comes) },
			at: func(obj client.Object, read bool) bool { return isHost(obj, comes) },
			meanwhile: func(t *testing.T, g *arrivalGate) {
				g.writes(func(obj client.Object, write func() error) error {
					if isHost(obj, there) {
						return errors.New("the store is full")
					}
					return write()
				})
				g.sync()
				if st := g.account().Status; !st.LastSyncTime.Before(st.LastSyncAttempt) || !v1alpha1.WasThereBefore(g.host(comes)) {
					t.Errorf("the sync went through: %+v", st)
				}
				g.delete(comes)
			},
			expect: closed("1", "2"),
		},
		{
			name: "it could not make the host as the server came, and another one did, and it was removed", first: func(g *arrivalGate) {
				g.arrives(comes)
				g.writes(func(obj client.Object, write func() error) error {
					if isHost(obj, comes) {
						return errors.New("the store is full")
					}
					return write()
				})
				g.sync()
				g.clock.Add(time.Minute)
				g.another(func() {
					g.sync()
					g.delete(comes)
				})
			},
			at:        func(obj client.Object, read bool) bool { return isHost(obj, comes) },
			meanwhile: func(*testing.T, *arrivalGate) {},
			expect:    closed("1", "2"),
		},
		{
			name: "the list closed meanwhile, and a server came", first: func(g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
				g.sync()
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
			},
			at: func(obj client.Object, read bool) bool { return isAccount(obj) && !read },
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.closes()
				g.arrives(comes)
				g.sync()
			},
			expect: closed("1", "2"),
		},
		{
			name: "it listed with credentials that are not the account's any more", first: func(*arrivalGate) {},
			at: func(obj client.Object, read bool) bool { return isAccount(obj) && read },
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.otherCredentials()
				g.closes()
			},
			expect: closed("1"),
		},
		{
			name: "somebody turns new servers off and on again", first: func(g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
			},
			at: func(obj client.Object, read bool) bool { return isAccount(obj) && !read },
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
				g.sync()
			},
			expect: closed("1"),
		},
		{
			name: "somebody turns the acquisition off and on again", first: func(g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = &v1alpha1.AcquisitionSpec{} })
			},
			at: func(obj client.Object, read bool) bool { return isAccount(obj) && !read },
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
				g.sync()
			},
			expect: closed("1"),
		},
		{
			name: "somebody turns the acquisition off as it says since when it is on", first: func(g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = &v1alpha1.AcquisitionSpec{} })
				g.sync()
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
			},
			at: func(obj client.Object, read bool) bool {
				a, ok := obj.(*v1alpha1.MeshiAccount)
				return ok && !read && a.Status.Acquisition != nil && a.Status.Acquisition.EnabledSince != nil
			},
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = &v1alpha1.AcquisitionSpec{} })
				g.sync()
			},
			expect: func(t *testing.T, g *arrivalGate) {
				if a := g.account().Status.Acquisition; a != nil {
					t.Errorf("the acquisition is off, and the account says %+v", a)
				}
			},
		},
		{
			name: "somebody turns new servers off", first: func(g *arrivalGate) { g.arrives(comes) },
			at: func(obj client.Object, read bool) bool { return isAccount(obj) && read },
			meanwhile: func(_ *testing.T, g *arrivalGate) {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
				g.sync()
			},
			expect: func(t *testing.T, g *arrivalGate) {
				if known := v1alpha1.KnownOf(g.account()); known != nil {
					t.Errorf("the account has the list %+v", known)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			tc.first(g)
			g.clock.Add(time.Minute)
			first, slept := g.accounts, false
			sleep := func(obj client.Object, read bool) {
				if g.accounts == first && !slept && tc.at(obj, read) {
					slept = true
					g.clock.Add(time.Minute)
					g.another(func() { tc.meanwhile(t, g) })
				}
			}
			g.pausedBefore(func(_ int, obj client.Object) { sleep(obj, false) })
			first.APIReader = pausingReader{g.c, func(_ client.ObjectKey, obj client.Object) { sleep(obj, true) }}
			g.sync()
			if !slept {
				t.Fatal("it did not sleep")
			}
			tc.expect(t, g)
			g.sync()
			tc.expect(t, g)
			if a := g.arrivals[comes]; a != nil {
				h := g.quiets(comes)
				if v1alpha1.CameNew(h) || len(ownMoves(h)) > 0 || len(a.srv.Effects()) > 0 {
					t.Errorf("arrival %+v, moves %q, and the server saw %q", h.Status.Acquisition, ownMoves(h), a.srv.Effects())
				}
				tc.expect(t, g)
			}
		})
	}
}

// TestLostAnswersNewServer: the store does not answer as meshi asks for a move of its
// own. Where the request is there, that move goes on. Where it is not, meshi asks again,
// and only where nobody can have withdrawn it meanwhile.
func TestLostAnswersNewServer(t *testing.T) {
	for _, way := range newServerWays[:2] {
		for _, tc := range []struct {
			name string
			// stored: the request got there; and somebody withdrew it before meshi looked.
			stored, withdrawn bool
			requests          int
			waits             bool
		}{
			{name: "it is there", stored: true, requests: 1, waits: true},
			{name: "it is not there", requests: 1, waits: true},
			{name: "it was withdrawn", stored: true, withdrawn: true, requests: 1},
		} {
			t.Run(way.name+", and "+tc.name, func(t *testing.T) {
				t.Parallel()
				g := way.starts(t)
				k, lost := g.watches(comes), 0
				g.lost = errors.New("the connection was cut")
				g.writes(func(obj client.Object, write func() error) error {
					h, ok := obj.(*v1alpha1.MeshiHost)
					if !ok || lost > 0 || v1alpha1.MoveAsked(h) == nil || v1alpha1.MoveAsked(g.host(comes)) != nil {
						return write()
					}
					lost++
					was := h.DeepCopy()
					if tc.stored {
						if err := write(); err != nil {
							t.Error(err)
						}
						was.DeepCopyInto(h)
					}
					if tc.withdrawn {
						g.withdraw(comes)
					}
					return g.lost
				})
				way.goes(g)
				g.rests() // (the error ended one look)
				if h := g.expectOnce(k, way.moves); lost != 1 || len(k.moves) != tc.requests || v1alpha1.WaitsInRescue(h) != tc.waits {
					t.Errorf("%d answers lost, %d requests, and it waits: %t (%+v)", lost, len(k.moves), v1alpha1.WaitsInRescue(h), h.Status.Waiting)
				}
				if got := g.arrivals[comes].srv.Effects()[len(k.seen):]; tc.withdrawn && len(got) > 0 {
					t.Errorf("somebody withdrew the move, and the server saw %q", got)
				}
			})
		}
	}
}

// TestTakenNewServerInStore is TestTakenNewServer on a real store, for the writes of the
// move, with another meshi that brings it to its end. Each side effect has its record
// before it.
func TestTakenNewServerInStore(t *testing.T) {
	s := needSuite(t)
	start := func(t *testing.T) *arrivingHost {
		n := s.arrivingServer(t, arriving{typ: robotType})
		n.sync()
		n.goes("the move", func(h *v1alpha1.MeshiHost) bool { return v1alpha1.MoveAsked(h) != nil })
		return n
	}
	expect := func(n *arrivingHost, h *v1alpha1.MeshiHost) {
		n.t.Helper()
		if moves := ownMoves(h); len(moves) != 1 {
			n.t.Errorf("%d moves ended: %q", len(moves), moves)
		}
		if n.srv.Count("reset") > 0 || n.srv.Count("power-off") > 1 || n.srv.Count("arm") > 1 {
			n.t.Errorf("the server saw %q", n.srv.Effects())
		}
		n.expectTruth(h)
		if waits := v1alpha1.WaitsInRescue(h); waits != v1alpha1.CameNew(h) || waits != (n.srv.System() == installtest.SystemRescue) {
			n.t.Errorf("the server runs %s, waiting %+v, arrival %+v, operation %+v", n.srv.System(), h.Status.Waiting, h.Status.Acquisition, h.Status.LastOperation)
		}
	}
	// (pausedAt has another meshi from the start, and only this one saw the server come)
	paused := func(n *arrivingHost, at func(write int)) {
		first, write := n.r, 0
		first.Client = between{first.Client, func(obj client.Object, do func() error) error {
			if h, ok := obj.(*v1alpha1.MeshiHost); ok && h.Name == n.key.Name {
				write++
				at(write)
			}
			return do()
		}}
	}
	alone, writes := start(t), 0
	paused(alone, func(int) {
		if h := alone.host(); !v1alpha1.WaitsInRescue(h) || v1alpha1.OperationActive(h) {
			writes++
		}
	})
	h := alone.rests()
	if expect(alone, h); !v1alpha1.WaitsInRescue(h) {
		t.Fatalf("it does not wait: %+v", h.Status.LastOperation)
	}
	for w := 1; w <= writes; w++ {
		t.Run(fmt.Sprintf("before write %d", w), func(t *testing.T) {
			t.Parallel()
			n := start(t)
			slept, theirs := false, []string(nil)
			paused(n, func(write int) {
				if write != w {
					return
				}
				first := n.r
				n.restart()
				n.sync()
				n.rests()
				n.r, slept, theirs = first, true, n.srv.Effects()
			})
			h := n.rests()
			if expect(n, h); !slept || !slices.Equal(n.srv.Effects(), theirs) {
				t.Errorf("slept: %t, and the server saw %q, %q before the first meshi woke up", slept, n.srv.Effects(), theirs)
			}
		})
	}
}

func isAccount(obj client.Object) bool {
	_, ok := obj.(*v1alpha1.MeshiAccount)
	return ok
}

func isHost(obj client.Object, id int) bool {
	h, ok := obj.(*v1alpha1.MeshiHost)
	return ok && h.Name == cloudHost(id)
}

// pausingReader is a reader that calls before ahead of what it reads by its name.
type pausingReader struct {
	client.Reader
	before func(key client.ObjectKey, obj client.Object)
}

func (p pausingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	p.before(key, obj)
	return p.Reader.Get(ctx, key, obj, opts...)
}
