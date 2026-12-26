// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/elliptic"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// The tests of a server that waited in the rescue system, restarted, and that
// meshi moves back by itself (returns.go): when it does, what keeps it from that at
// each moment until the server shuts down, and what a person sees of it.

// waitThere has the account's servers wait in the rescue system.
func waitThere(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = requires(true) }

// seenThere has the server wait in the rescue system, and this meshi see it there
// in the look of a loop, which the test goes on with.
func (d *rescueHost) seenThere() *waitingLoop {
	d.t.Helper()
	d.waiting()
	return d.sees()
}

// sees has a loop of its own find the server ready in the rescue system.
func (d *rescueHost) sees() *waitingLoop {
	d.t.Helper()
	return d.seesIn(d.loop())
}

func (d *rescueHost) seesIn(l *waitingLoop) *waitingLoop {
	d.t.Helper()
	if n := l.due(d.t); n != 1 || !v1alpha1.WaitsInRescue(d.host()) {
		d.t.Fatalf("%d looks, and the host says %+v", n, d.host().Status.Waiting)
	}
	return l
}

// alone has the loop find this host only: one of another in the namespace would look
// for its server at this one's.
func (d *rescueHost) alone(l *waitingLoop) *waitingLoop {
	l.r.Client = interceptor.NewClient(l.r.Client.(client.WithWatch), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			err := c.List(ctx, list, opts...)
			if hosts, ok := list.(*v1alpha1.MeshiHostList); ok {
				hosts.Items = slices.DeleteFunc(hosts.Items, func(h v1alpha1.MeshiHost) bool { return h.Name != d.key.Name })
			}
			return err
		},
	})
	return l
}

// findsRestart has the server restart, and the loop find that at its next turn. It
// returns the request for the move back, nil for none.
func (d *rescueHost) findsRestart(l *waitingLoop) (*v1alpha1.MeshiHost, *v1alpha1.OperationRequest) {
	d.t.Helper()
	d.restarts()
	d.clock.Add(waitingEvery)
	if n := l.due(d.t); n != 1 {
		d.t.Fatalf("the loop looked %d times", n)
	}
	h := d.host()
	return h, v1alpha1.MoveAsked(h)
}

// expectReturn checks that meshi asked for the move back by itself.
func (d *rescueHost) expectReturn(h *v1alpha1.MeshiHost, req *v1alpha1.OperationRequest) {
	d.t.Helper()
	if req == nil {
		d.t.Fatalf("nobody asked for a move: %+v", h.Status.Waiting)
	}
	if req.RequestedBy != "meshi" || req.Reason != "restarted" || req.Params[v1alpha1.ParamThen] != v1alpha1.ThenWait || len(req.Params) != 1 || !v1alpha1.ReturnAsked(h) || !v1alpha1.Returns(h) {
		d.t.Errorf("the request %+v", req)
	}
	if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != ownRunsText || w.By != "" {
		d.t.Errorf("the host says %+v", w)
	}
}

// expectDerived checks what the host says of the rescue system by what it holds now:
// the condition follows with the next write of its status.
func (d *rescueHost) expectDerived(reason, message string) {
	d.t.Helper()
	if state, why := v1alpha1.RescueState(d.host()); state != reason || why != message {
		d.t.Errorf("the host says %s, %q, want %s, %q", state, why, reason, message)
	}
}

// strangerLater is a switch: once it is on, and as long as the server runs its own
// system, another SSH server answers at this port, with a host key that nobody
// knows.
func (d *rescueHost) strangerLater(port int) *atomic.Bool {
	d.t.Helper()
	_, stranger := serverWithCurve(d.t, elliptic.P256())
	own, there := d.dial, new(atomic.Bool)
	if own == nil {
		own = d.srv.Dial
	}
	d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, p, _ := net.SplitHostPort(addr); there.Load() && p == strconv.Itoa(port) && d.srv.System() == installtest.SystemRunning {
			return stranger(ctx, network, addr)
		}
		return own(ctx, network, addr)
	}
	d.restart()
	return there
}

// expectStays checks that nothing was asked of the ISP, that the server runs its
// own system on, and that the host says why.
func (d *rescueHost) expectStays(effects []string, why string) *v1alpha1.MeshiHost {
	d.t.Helper()
	h := d.host()
	if req := v1alpha1.MoveAsked(h); req != nil {
		d.t.Errorf("a move is asked for: %+v", req)
	}
	d.quiet(effects)
	d.expectSwitched()
	d.expectServer(installtest.SystemRunning)
	if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != ownRunsText+why {
		d.t.Errorf("the host says %s, %q, want %q", w.State, w.Message, ownRunsText+why)
	}
	return h
}

// TestReturns: a server that waited restarts, and meshi moves it back, with a clean
// shutdown and without a reset of its old system. That is a move like any other in
// the history, the events and the audit log, and names meshi and the reason. It
// does so three times in 24 hours, also where meshi itself restarts in between; the
// fourth time a person decides. Their move brings the server there, and the count
// begins anew.
func TestReturns(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ, account: waitThere})
			l := d.seenThere()
			times := 1
			if typ == cloudType {
				times = v1alpha1.MaxReturns
			}
			for i := range times {
				effects := d.srv.Effects()
				h, req := d.findsRestart(l)
				d.expectReturn(h, req)
				d.expectDerived(v1alpha1.InRescueMoving, "it restarted, and its own system runs again: meshi moves it back, and the move waits for its turn")
				if h.Status.Phase != v1alpha1.HostPending || len(h.Status.Waiting.Returns) != i {
					t.Errorf("%s, moved back at %v", h.Status.Phase, h.Status.Waiting.Returns)
				}
				if got := d.srv.Effects(); !slices.Equal(got[len(effects):], []string{"reset"}) {
					t.Errorf("the server saw %q since", got[len(effects):])
				}
				if said := drain(d.events); !slices.Contains(said, "Warning LeftRescue "+ownRunsText) {
					t.Errorf("events %q", said)
				}
				began := metav1.NewTime(d.clock.Now())
				d.once()
				d.expectState(v1alpha1.InRescueMoving, "it restarted, and its own system ran again: meshi moves it back to the rescue system")
				if got := d.host().Status.Waiting.Returns; len(got) != i+1 || !got[i].Equal(&began) {
					t.Errorf("moved back at %v, want one more at %v", got, began)
				}

				h = d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationSucceeded || op.RequestedBy != "meshi" || op.Reason != "restarted" || !v1alpha1.WaitsInRescue(h) || h.Status.Phase != v1alpha1.HostAvailable {
					t.Fatalf("%s: %+v, and the host says %+v", h.Status.Phase, op, h.Status.Waiting)
				}
				d.expectState(v1alpha1.InRescueReady, "ready in the rescue system")
				if len(h.Status.Waiting.Returns) != i+1 {
					t.Errorf("moved back at %v", h.Status.Waiting.Returns)
				}
				d.expectServer(installtest.SystemRescue)
				d.expectSpared()
				if last := h.Status.History[len(h.Status.History)-1]; !slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool {
					return e.OperationID == op.ID && e.Type == v1alpha1.HistoryOperation && e.By == "meshi" && e.State == "Succeeded"
				}) {
					t.Errorf("the history does not name the move, and ends with %+v", last)
				}
				ended := d.audit.Named(audit.OperationSucceeded)
				if len(ended) != 1 || ended[0].Actor.Name != "meshi:host-controller" || ended[0].Details["requestedBy"] != "meshi" || ended[0].Details["reason"] != "restarted" || ended[0].Details["operationID"] != op.ID {
					t.Errorf("audit events %+v", d.audit.Events())
				}
				d.audit = &audit.MemoryRecorder{}
				d.mu.Lock()
				d.switched = nil
				d.mu.Unlock()
				d.expectNoSecrets()
				// a meshi that restarted sees the server again before it moves it back
				d.clock.Add(time.Hour)
				d.restart()
				l = d.sees()
			}
			if typ != cloudType {
				return
			}

			effects := d.srv.Effects()
			d.mu.Lock()
			d.requests = 0
			d.mu.Unlock()
			h, _ := d.findsRestart(l)
			d.expectStays(append(effects, "reset"), "; meshi does not move it back: it did so 3 times within 24 hours, and the server goes on restarting")
			if h.Status.Phase != v1alpha1.HostPending || len(h.Status.Waiting.Returns) != 3 {
				t.Errorf("%s, %+v", h.Status.Phase, h.Status.Waiting)
			}
			// that is final, also a day later
			d.clock.Add(25 * time.Hour)
			d.restart()
			d.loop().due(t)
			d.once()
			if req := v1alpha1.MoveAsked(d.host()); req != nil {
				t.Errorf("a day later: %+v", req)
			}
			d.move(v1alpha1.ThenWait)
			if h = d.run(""); !v1alpha1.WaitsInRescue(h) || len(h.Status.Waiting.Returns) != 0 {
				t.Errorf("after a person's move: %+v", h.Status.Waiting)
			}
			// (this meshi made it ready itself, and needs no look of its own)
			if h, req := d.findsRestart(d.loop()); req == nil {
				t.Errorf("after a person's move: %+v", h.Status.Waiting)
			}
		})
	}
}

// TestReturnOfItsOwnSystemOnly: meshi moves back the very system that was shut down
// for the rescue system, which it knows by the host keys that this one had, on
// either port, and whether or not that system lets the account's key in. Any other
// one it leaves to a person.
func TestReturnOfItsOwnSystemOnly(t *testing.T) {
	s := needSuite(t)
	onAnotherPort := rescueSetup{login: true}
	for _, tc := range []struct {
		name  string
		setup rescueSetup
		// before is what holds already when meshi sees the server wait.
		before func(*rescueHost)
		// says is what the host says; "" where meshi moves it back.
		says string
	}{
		{name: "its host key at port 22 is known from before the move alone", before: func(d *rescueHost) {
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" })
		}},
		{name: "at the port of the host's own login", setup: onAnotherPort},
		{name: "beside something else at port 22", setup: onAnotherPort, before: func(d *rescueHost) { d.strangerLater(rescuePort).Store(true) }},
		{
			name: "nobody saw its host keys as it went down", before: (*rescueHost).forgetOwnKeys,
			says: ownRunsText + "; meshi does not move it back: it did not see this system's host keys as it shut the server down for the rescue system",
		},
		{
			name: "it is another one", before: func(d *rescueHost) {
				d.setStatus(func(h *v1alpha1.MeshiHost) {
					h.Status.Waiting.OwnKeys = []string{strangeKeys["an older key"]}
					h.Status.Inspection.HostKey = ""
				})
			},
			says: strangerText,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.setup.typ, tc.setup.account = robotType, waitThere
			d := s.rescueHost(t, tc.setup)
			d.waiting()
			if tc.before != nil {
				tc.before(d)
			}
			effects := d.srv.Effects()
			h, req := d.findsRestart(d.sees())
			if tc.says == "" {
				d.expectReturn(h, req)
				if h = d.run(""); !v1alpha1.WaitsInRescue(h) {
					t.Errorf("%s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
				}
				d.expectSpared()
				return
			}
			d.quiet(append(effects, "reset"))
			if req != nil || h.Status.Waiting.Message != tc.says {
				t.Errorf("asked for %+v, and the host says %q, want %q", req, h.Status.Waiting.Message, tc.says)
			}
		})
	}
}

// settingOff is the one of the takings that changes the account's setting.
const settingOff = "the setting is turned off"

// takings are what somebody can do with a server, or its account, after which meshi
// restarts it no more by itself, and what the host says of that.
var takings = []struct {
	name string
	do   func(*rescueHost)
	undo func(*rescueHost)
	why  string
}{
	{
		"somebody leaves it alone", func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
				h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", Note: "runs the old shop"}
			})
		},
		func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
		},
		"bob had left it alone",
	},
	{
		"a cluster claims it", func(d *rescueHost) {
			if err := d.claim(""); err != nil {
				d.t.Fatal(err)
			}
		},
		func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = nil })
		},
		"its host was claimed by MeshiMachine clusters/worker-1",
	},
	{
		"it goes into maintenance", func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
		},
		func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false })
		},
		"its host was in maintenance",
	},
	{
		"its host is archived", (*rescueHost).archive,
		func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Archive = nil })
		},
		"archived",
	},
	{
		"the account is paused", func(d *rescueHost) { d.pause(true) }, func(d *rescueHost) { d.pause(false) },
		"the account was paused",
	},
	{
		settingOff, func(d *rescueHost) {
			d.s.changeAccount(d.t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = requires(false) })
		},
		func(d *rescueHost) { d.s.changeAccount(d.t, d.key.Namespace, "rescue", waitThere) },
		"the account did not have its servers wait in the rescue system",
	},
	{
		"the ISP does not list it", func(d *rescueHost) { d.isListed(false) }, func(d *rescueHost) { d.isListed(true) },
		"the ISP's account did not list it",
	},
}

// accountSeen is what the account's reconciler does with the notes of the servers
// that meshi saw wait, as the account is now (AccountReconciler.Reconcile).
func (d *rescueHost) accountSeen() {
	d.t.Helper()
	var acct v1alpha1.MeshiAccount
	if err := d.s.c.Get(context.Background(), types.NamespacedName{Namespace: d.key.Namespace, Name: "rescue"}, &acct); err != nil {
		d.t.Fatal(err)
	}
	if why := accountForbids(&acct); why != "" {
		d.r.Options.returns.forgetAll(client.ObjectKeyFromObject(&acct), why, d.clock.Now())
	}
}

// settles has both reconcilers look, as the watches bring them to after a change of
// the account or the host.
func (d *rescueHost) settles() {
	d.t.Helper()
	d.accountSeen()
	d.once()
}

// isListed has the last sync have found the server in the ISP's account, or not.
func (d *rescueHost) isListed(is bool) {
	d.t.Helper()
	d.setStatus(func(h *v1alpha1.MeshiHost) {
		status, reason := metav1.ConditionTrue, ReasonListed
		if !is {
			status, reason = metav1.ConditionFalse, "NotListed"
		}
		meta.SetStatusCondition(&h.Status.Conditions, metav1.Condition{Type: v1alpha1.ConditionListed, Status: status, Reason: reason, Message: "as the test says"})
	})
}

// TestReturnTakenAway: somebody takes the server, or its account, out of meshi's
// hands, at each moment of a move back until the server was asked to shut down.
// Nothing is sent to the ISP that changes the server then, it runs on, and the
// operation says why where there is one. That it was taken away for a moment is
// enough: meshi has to see the server wait again first.
func TestReturnTakenAway(t *testing.T) {
	s := needSuite(t)
	for _, when := range []string{"before it restarts", "and back, before it restarts", "after it restarted", "as the request is written", "while the request waits", "as the move begins", "right before the shutdown"} {
		for _, tc := range takings {
			if when == "as the request is written" && tc.name != takings[0].name && tc.name != settingOff {
				continue // (one place in the code, whatever forbids it)
			}
			t.Run(tc.name+" "+when, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
				l := d.seenThere()
				var h *v1alpha1.MeshiHost
				switch when {
				case "before it restarts", "and back, before it restarts":
					tc.do(d)
					d.settles()
					if when != "before it restarts" {
						tc.undo(d)
						d.settles()
					}
					d.restarts()
					d.clock.Add(waitingEvery)
					l.due(t)
				case "after it restarted":
					d.restarts()
					tc.do(d)
					d.clock.Add(waitingEvery)
					l.due(t)
				case "as the request is written":
					d.restarts()
					d.clock.Add(waitingEvery)
					// (the write of the annotation, after that of the status)
					var taken sync.Once
					l.r.Client = interceptor.NewClient(l.r.Client.(client.WithWatch), interceptor.Funcs{
						Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
							taken.Do(func() { tc.do(d) })
							return c.Patch(ctx, obj, patch, opts...)
						},
					})
					l.due(t)
					d.once()
				case "while the request waits":
					if h, req := d.findsRestart(l); req == nil {
						t.Fatalf("nobody asked for a move: %+v", h.Status.Waiting)
					}
					d.others(3)
					d.once()
					tc.do(d)
					d.once()
				case "as the move begins":
					d.findsRestart(l)
					d.beforeWrite = func() { tc.do(d) }
					d.once()
					h = d.run("")
				case "right before the shutdown":
					d.findsRestart(l)
					d.until("the shutdown", func(h *v1alpha1.MeshiHost) bool {
						sh := recordOf(h).Shut
						return h.Status.LastOperation.Step == v1alpha1.StepShutDown && (sh == nil || sh.PressedAt == nil)
					})
					tc.do(d)
					h = d.run("")
				}
				if h == nil {
					h = d.host()
				}
				d.expectSwitched()
				d.expectServer(installtest.SystemRunning)
				if d.srv.Armed() {
					t.Error("the rescue system is armed")
				}
				if req := v1alpha1.MoveAsked(h); req != nil {
					t.Errorf("a move is asked for: %+v", req)
				}
				if op := h.Status.LastOperation; op.RequestedBy == "meshi" && (op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.why)) {
					t.Errorf("the operation ended %s: %q, want %q", op.State, op.Message, tc.why)
				}
				// (of an archived host nobody asks that)
				if w := h.Status.Waiting; w.State == v1alpha1.WaitingNotThere && tc.name != settingOff && !isArchived(h) && when != "and back, before it restarts" && w.Message == ownRunsText {
					t.Errorf("the host does not say why meshi does not move it back: %q", w.Message)
				}
				for range 3 {
					d.clock.Add(waitingEvery)
					l.due(t)
					d.once()
				}
				d.expectSwitched()
				if req := v1alpha1.MoveAsked(d.host()); req != nil {
					t.Errorf("a move is asked for later: %+v", req)
				}
			})
		}
	}
}

// TestReturnKeepsData: a person decides that the server's data is to be kept, at each
// moment until it starts into the rescue system. Its own system runs with data that
// somebody wants: meshi leaves that running, or starts it again, and the install that
// keeps the data can start from it as it is. What the host says of its disks is not
// enough for that: it does not follow the decision while a move waits, or is under way.
func TestReturnKeepsData(t *testing.T) {
	s := needSuite(t)
	const kept = "its data was to be kept"
	for _, tc := range []struct {
		name string
		do   func(d *rescueHost, l *waitingLoop, keep, unkeep func())
		// says is what the host says after ownRunsText; op what the operation does, ""
		// where there is none
		says, op string
		switched []string
	}{
		{name: "before the server restarts", do: func(d *rescueHost, l *waitingLoop, keep, _ func()) {
			keep()
			d.once()
			d.findsRestart(l)
		}, says: notBackText + kept},
		{name: "before the server restarts, and takes that back", do: func(d *rescueHost, l *waitingLoop, keep, unkeep func()) {
			keep()
			d.once()
			unkeep()
			d.once()
			d.findsRestart(l)
		}, says: notBackText + "meshi has not seen it wait there since " + kept + ", and it may be in use again"},
		{name: "as the loop finds the restart", do: func(d *rescueHost, l *waitingLoop, keep, _ func()) {
			keep()
			d.findsRestart(l)
			d.once()
		}, says: notBackText + kept, op: "does not move %s back: " + kept},
		{name: "while the move waits", do: func(d *rescueHost, l *waitingLoop, keep, _ func()) {
			d.others(3)
			d.findsRestart(l)
			d.once()
			keep()
			d.once()
		}, says: notBackText + kept, op: "does not move %s back: " + kept},
		{name: "as the move begins", do: func(d *rescueHost, l *waitingLoop, keep, _ func()) {
			d.findsRestart(l)
			d.beforeWrite = keep
			d.run("")
		}, says: backFailedText, op: "stopped the move back of %s: " + kept},
		{name: "right before the shutdown", do: func(d *rescueHost, l *waitingLoop, keep, _ func()) {
			d.findsRestart(l)
			d.until("the shutdown", func(h *v1alpha1.MeshiHost) bool {
				sh := recordOf(h).Shut
				return h.Status.LastOperation.Step == v1alpha1.StepShutDown && (sh == nil || sh.PressedAt == nil)
			})
			keep()
			d.run("")
		}, says: backFailedText, op: "stopped the move back of %s: " + kept},
		{name: "as the server shuts down", do: func(d *rescueHost, l *waitingLoop, keep, _ func()) {
			d.findsRestart(l)
			d.sincePress(0, keep)
		}, says: backFailedText, op: "stopped the move back of %s: " + kept, switched: []string{"press: running", "start: off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallSetup(t, rescueSetup{typ: robotType, account: waitThere}, umpdisks.Wish{Way: umpdisks.WayKeep}, installtest.LVMSurvey())
			decide := func(to *v1alpha1.DiskDecision) func() {
				return func() { d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = to.DeepCopy() }) }
			}
			decide(nil)()
			l := d.sees()
			d.action = v1alpha1.ActionAcquireRescue
			tc.do(d, l, decide(decision), decide(nil))
			h := d.host()
			d.expectSwitched(tc.switched...)
			d.expectServer(installtest.SystemRunning)
			op := h.Status.LastOperation
			if tc.op == "" && v1alpha1.IsReturn(op.Action, op.RequestedBy) || tc.op != "" && (op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, fmt.Sprintf(tc.op, v1alpha1.Title(h)))) {
				t.Errorf("the operation: %+v", op)
			}
			if req := v1alpha1.MoveAsked(h); req != nil {
				t.Errorf("a move is asked for: %+v", req)
			}
			if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != ownRunsText+tc.says {
				t.Errorf("the host says %s, %q, want %q", w.State, w.Message, ownRunsText+tc.says)
			}
			if why := v1alpha1.WaitingKeepProblem(h, false); why != "" {
				t.Errorf("no install that keeps the data can start: %s", why)
			}
		})
	}
}

// TestReturnThenKeep: a server restarts while it waits, and an install keeps its data
// afterwards. Whether that starts in the rescue system goes by how the old system ended
// before the server came back there, whoever moved it: a move of meshi's own counts
// like any other. One that meshi leaves running, as its data is to be kept, is moved by
// a person, or installed as it is.
func TestReturnThenKeep(t *testing.T) {
	s := needSuite(t)
	const kept = notBackText + "its data was to be kept"
	keep := umpdisks.Wish{Way: umpdisks.WayKeep}
	movedBack := func(d *rescueHost, l *waitingLoop) {
		d.t.Helper()
		h, req := d.findsRestart(l)
		d.expectReturn(h, req)
		if h = d.run(""); !v1alpha1.WaitsInRescue(h) {
			d.t.Fatalf("%s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
		}
	}
	leftAlone := func(d *rescueHost, l *waitingLoop) {
		d.t.Helper()
		h, req := d.findsRestart(l)
		d.once()
		if h = d.host(); req != nil || h.Status.Waiting.Message != ownRunsText+kept || h.Status.Phase != v1alpha1.HostPending {
			d.t.Fatalf("%s, asked for %+v, and the host says %+v", h.Status.Phase, req, h.Status.Waiting)
		}
		if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Message != "its data is to be kept: it can be installed, not claimed" {
			d.t.Errorf("the host says of its disks %+v", c)
		}
		d.expectSwitched()
	}
	for _, tc := range []struct {
		name string
		// before is what is decided as the server waits; nil for nothing.
		before *umpdisks.Wish
		do     func(d *rescueHost, l *waitingLoop)
		clean  string
		phase  v1alpha1.HostPhase
		// saw is what the server sees of the install, says why it does not start.
		saw  []string
		says string
	}{
		{name: "meshi moved it back, and somebody decides then", do: movedBack, clean: "true", phase: v1alpha1.HostAvailable, saw: fromThere},
		{name: "meshi reset it on its way back, as everything might go", before: &eraseWish, do: func(d *rescueHost, l *waitingLoop) {
			d.ignoreButton(true)
			movedBack(d, l)
			d.ignoreButton(false)
		}, clean: "false", phase: v1alpha1.HostPending, says: "its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: " + v1alpha1.ThenInstall},
		{name: "meshi leaves it, and a person moves it", before: &keep, do: func(d *rescueHost, l *waitingLoop) {
			leftAlone(d, l)
			d.move(v1alpha1.ThenWait)
			if h := d.run(""); !v1alpha1.WaitsInRescue(h) {
				d.t.Fatalf("%s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
			}
			d.expectSpared()
		}, clean: "true", phase: v1alpha1.HostAvailable, saw: fromThere},
		{name: "meshi leaves it, and it is installed as it is", before: &keep, do: leftAlone, clean: "unknown", phase: v1alpha1.HostPending, saw: append([]string{"arm", "shutdown", "reset"}, fromThere...)},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallSetup(t, rescueSetup{typ: typ, account: waitThere}, keep, installtest.LVMSurvey())
				d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil })
				if tc.before != nil {
					decision = d.decideInstall(*tc.before)
				}
				d.once()
				before := d.srv.Disks()
				tc.do(d, d.sees())
				if tc.before != &keep {
					d.keepSurvey()
					decision = d.decideInstall(keep)
					d.once()
				}
				h := d.host()
				if got := cleanWord(h.Status.Waiting.Clean); got != tc.clean || h.Status.Phase != tc.phase {
					t.Errorf("%s, shut down cleanly: %s, want %s, %s", h.Status.Phase, got, tc.phase, tc.clean)
				}
				if problem := v1alpha1.WaitingKeepProblem(h, false); (problem == "") != (tc.says == "") || !strings.HasSuffix(problem, tc.says) {
					t.Errorf("the host refuses it: %q, want %q", problem, tc.says)
				}
				d.clock.Add(time.Minute)
				effects := d.srv.Effects()
				d.mu.Lock()
				d.restarted = nil // (the ISP's button is no shutdown of an install's: expectNoneCut)
				d.mu.Unlock()
				req := d.keepAgain(decision)
				h = d.run("")
				if tc.says != "" {
					if op := h.Status.LastOperation; !endedInCheck(op) || !strings.Contains(op.Message, tc.says) || !slices.Equal(d.srv.Effects(), effects) {
						t.Errorf("ended %s, and the server saw %q: %s", op.State, d.srv.Effects()[len(effects):], op.Message)
					}
					d.expectNotHeld(h)
					return
				}
				d.expectKeptData(h, req, before)
				d.expectNewSystem(h, effects, tc.saw...)
			})
		}
	}
}

// TestReturnAfterALongTime: a server may be in use again where meshi did not see it
// wait within the last two hours, whatever its host, its clock or another meshi's
// record says.
func TestReturnAfterALongTime(t *testing.T) {
	s := needSuite(t)
	const inUse = ", and it may be in use again"
	for _, tc := range []struct {
		name string
		// away is what happens between the last look at the server that waits and the
		// one that finds its own system.
		away func(d *rescueHost)
		why  string // "" where meshi moves it back
	}{
		{"a look after an hour and a half", func(d *rescueHost) { d.clock.Add(90 * time.Minute) }, ""},
		{"meshi slept for three hours", func(d *rescueHost) { d.clock.Add(3 * time.Hour) }, "meshi last saw it wait there 3 hours ago" + inUse},
		{"meshi restarts, and looks a few minutes later", func(d *rescueHost) { d.restart() }, "meshi has not seen it wait there since it started" + inUse},
		{"the host's record is put back to a younger one", func(d *rescueHost) {
			d.clock.Add(3 * time.Hour)
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.ReadyAt = ptrTime(d.clock.Now()) })
		}, "meshi last saw it wait there 3 hours ago" + inUse},
		{"the host's record is put back to an older one", func(d *rescueHost) {
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.ReadyAt = ptrTime(d.clock.Now().Add(-5 * time.Hour)) })
		}, "meshi last saw it wait there 5 hours ago" + inUse},
		{"the host's record says nothing any more", func(d *rescueHost) {
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.ReadyAt = nil })
		}, "nothing says when meshi last saw it wait there" + inUse},
		{"the clock is set back", func(d *rescueHost) { d.clock.Add(-time.Hour) }, "the clock was set back since meshi last saw it wait there" + inUse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			d.seenThere()
			effects := d.srv.Effects()
			d.restarts()
			tc.away(d)
			l := d.loop() // (its first list has every host due)
			if n := l.due(t); n != 1 {
				t.Fatalf("the loop looked %d times", n)
			}
			if tc.why == "" {
				d.expectReturn(d.host(), v1alpha1.MoveAsked(d.host()))
				return
			}
			d.expectStays(append(effects, "reset"), "; meshi does not move it back: "+tc.why)
		})
	}
}

// TestReturnAfterARestore: the hosts of a database that was put back do not say when
// their servers were last found waiting. meshi leaves one to a person that restarted
// since the backup; one that waits there still says it again after the first look,
// and is moved back from then on.
func TestReturnAfterARestore(t *testing.T) {
	s := needSuite(t)
	for _, waits := range []bool{false, true} {
		t.Run(fmt.Sprintf("it waits there still: %t", waits), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			d.seenThere()
			effects := d.srv.Effects()
			if !waits {
				d.restarts()
			}
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.ReadyAt = nil })
			d.restart()
			l := d.loop()
			if n := l.due(t); n != 1 {
				t.Fatalf("the loop looked %d times", n)
			}
			if !waits {
				d.expectStays(append(effects, "reset"), "; meshi does not move it back: nothing says when meshi last saw it wait there, and it may be in use again")
				return
			}
			d.quiet(effects)
			if h := d.host(); !v1alpha1.WaitsInRescue(h) || h.Status.Waiting.ReadyAt == nil {
				t.Fatalf("after the first look the host says %+v", h.Status.Waiting)
			}
			d.expectReturn(d.findsRestart(l))
		})
	}
}

// TestReturnWaits: a move back waits behind the account's other moves, and one that
// waits for more than two hours ends. When its turn comes, the server has to show its
// own system still: one that answers nothing is looked at again, and one that runs
// another system is left to a person. The ISP is asked nothing meanwhile.
func TestReturnWaits(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		do   func(d *rescueHost, silent, stranger func(bool), others []types.NamespacedName)
		// why is how the operation ends; "" where the server is moved.
		why string
	}{
		{"its turn comes", func(d *rescueHost, _, _ func(bool), others []types.NamespacedName) {
			for _, o := range others {
				d.ended(o)
			}
		}, ""},
		{"its turn does not come", func(d *rescueHost, _, _ func(bool), others []types.NamespacedName) {
			d.clock.Add(returnWithin)
			d.pretend(others)
		}, "meshi last saw it wait there 2 hours ago, and it may be in use again"},
		{"nothing answers for a while", func(d *rescueHost, silent, _ func(bool), others []types.NamespacedName) {
			d.ended(others[0])
			silent(true)
			for range 3 {
				if res := d.once(); res.RequeueAfter != returnLook {
					d.t.Errorf("a move back that has its turn looks again after %s", res.RequeueAfter)
				}
				if op := d.host().Status.LastOperation; op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "answers nothing now") {
					d.t.Fatalf("the operation: %+v", op)
				}
				d.clock.Add(returnLook)
			}
			silent(false)
		}, ""},
		{"nothing answers any more", func(d *rescueHost, _, _ func(bool), others []types.NamespacedName) {
			d.ended(others[0])
			d.srv.PowerOff()
			d.once()
			d.clock.Add(returnWithin)
		}, "meshi last saw it wait there 2 hours ago, and it may be in use again"},
		{"another system runs", func(d *rescueHost, _, stranger func(bool), others []types.NamespacedName) {
			d.ended(others[0])
			stranger(true)
		}, strangerText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			d.waiting()
			silent := d.silence()
			stranger := d.strangerLater(rescuePort)
			l := d.sees()
			others := d.others(3)
			h, req := d.findsRestart(l)
			d.expectReturn(h, req)
			d.once()
			if op := d.host().Status.LastOperation; op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, atATime) || op.Reason != "restarted" {
				t.Fatalf("the operation: %+v", op)
			}
			d.expectState(v1alpha1.InRescueMoving, "it restarted, and its own system runs again: meshi moves it back, and the move waits for its turn")
			tc.do(d, silent.Store, stranger.Store, others)
			d.mu.Lock()
			requests := d.requests
			d.mu.Unlock()
			if requests != 0 {
				t.Errorf("%d requests to the ISP before the turn", requests)
			}
			h = d.run("")
			op := h.Status.LastOperation
			if tc.why == "" {
				if op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) || len(h.Status.Waiting.Returns) != 1 {
					t.Errorf("%+v, and the host says %+v", op, h.Status.Waiting)
				}
				d.expectSpared()
				return
			}
			d.expectSwitched()
			if op.State != v1alpha1.OperationFailed || op.Message != "meshi does not move "+v1alpha1.Title(h)+" back: "+tc.why || op.ID != req.ID || op.StartedAt != nil {
				t.Errorf("the operation: %+v", op)
			}
			if w := h.Status.Waiting; len(w.Returns) != 0 || w.State != v1alpha1.WaitingNotThere || tc.why != strangerText && w.Message != ownRunsText+notBackText+tc.why || tc.why == strangerText && w.Message != strangerText {
				t.Errorf("the host says %+v", w)
			}
		})
	}
}

// TestReturnUnderWay: what happens to the server between the start of a move back
// and the request to shut down, or while it does not shut down. meshi starts no
// server that is off, asks no other system to shut down, and resets none that does
// not show its old one; it says so, and the server is left as it is.
func TestReturnUnderWay(t *testing.T) {
	s := needSuite(t)
	pressed := func(h *v1alpha1.MeshiHost) bool { sh := recordOf(h).Shut; return sh != nil && sh.PressedAt != nil }
	atShutdown := func(h *v1alpha1.MeshiHost) bool {
		return h.Status.LastOperation.Step == v1alpha1.StepShutDown && !pressed(h)
	}
	for _, tc := range []struct {
		name  string
		erase bool // somebody decided that everything on the disks may go
		at    func(*v1alpha1.MeshiHost) bool
		do    func(d *rescueHost, stranger func(bool))
		// switched is what the ISP was asked for, runs what the server runs at the end
		switched []string
		runs     string
		says     string
	}{
		{
			name: "it is off", at: atShutdown, do: func(d *rescueHost, _ func(bool)) { d.srv.PowerOff() },
			runs: installtest.SystemOff, says: "is off, and meshi starts no server by itself that somebody may have switched off",
		},
		{
			name: "another system runs", at: atShutdown, do: func(_ *rescueHost, stranger func(bool)) { stranger(true) },
			runs: installtest.SystemRunning, says: "shows another system now than the one that was shut down for the rescue system, and meshi moves back no other: it runs on",
		},
		{
			name:     "it does not shut down",
			switched: []string{"press: running"}, runs: installtest.SystemRunning,
		},
		{
			name: "it does not shut down, and nothing on it is to be kept", erase: true,
			switched: []string{"press: running", "reset: running"}, runs: installtest.SystemRescue,
		},
		{
			name: "it does not shut down, and another system runs", erase: true, at: pressed, do: func(_ *rescueHost, stranger func(bool)) { stranger(true) },
			switched: []string{"press: running"}, runs: installtest.SystemRunning,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			d.waiting()
			if tc.erase {
				d.decideErase()
			}
			if strings.HasPrefix(tc.name, "it does not shut down") {
				d.ignoreButton(true)
			}
			stranger := d.strangerLater(rescuePort)
			d.findsRestart(d.sees())
			if tc.at != nil {
				d.until("where the test wants it", tc.at)
				tc.do(d, stranger.Store)
			}
			h := d.run("")
			op := h.Status.LastOperation
			d.expectSwitched(tc.switched...)
			if d.awaitBoot(); d.srv.System() != tc.runs {
				t.Errorf("the server runs %s", d.srv.System())
			}
			if tc.runs == installtest.SystemRescue {
				if op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) {
					t.Errorf("%+v, and the host says %+v", op, h.Status.Waiting)
				}
				return
			}
			if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.says) || len(h.Status.Waiting.Returns) != 1 {
				t.Errorf("%+v, want %q; moved back at %v", op, tc.says, h.Status.Waiting.Returns)
			}
			// nobody asks for it again
			d.mu.Lock()
			d.switched = nil
			d.mu.Unlock()
			l := d.loop()
			for range 3 {
				d.clock.Add(waitingEvery)
				l.due(t)
				d.once()
			}
			d.expectSwitched()
			if req := v1alpha1.MoveAsked(d.host()); req != nil {
				t.Errorf("a move is asked for later: %+v", req)
			}
		})
	}
}

// TestReturnLeavesASilentServer: a move back reset the server into the rescue system,
// and meshi stopped. Until it goes on, somebody started the server's own system, which
// lets nothing of meshi's in any more, and maybe took the server over. The cleanup sends
// it nothing, whoever decided what about its disks, and says that it left it as it is.
// It starts a server that the ISP calls off, as that may be its own doing.
func TestReturnLeavesASilentServer(t *testing.T) {
	s := needSuite(t)
	type fate struct {
		name string
		do   func(*rescueHost)
	}
	fates := []fate{
		{"nobody says anything", func(*rescueHost) {}},
		{"the database is put back", func(d *rescueHost) {
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.ReadyAt = nil })
		}},
		{"it is off", func(d *rescueHost) { d.srv.PowerOff() }},
	}
	for _, tc := range takings {
		if tc.name != "the ISP does not list it" { // (its look at the server says nothing of it either)
			fates = append(fates, fate{tc.name, tc.do})
		}
	}
	for _, typ := range bothTypes {
		for _, tc := range fates {
			for _, erase := range []bool{false, true} {
				later := map[bool]time.Duration{false: 24 * time.Hour, true: 20 * time.Minute}[erase]
				t.Run(fmt.Sprintf("%s, %s, its disks may be erased: %t", typ, tc.name, erase), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ, account: waitThere})
					d.waiting()
					if erase {
						d.decideErase()
					}
					open := d.firewalled()
					open.Store(true)
					d.findsRestart(d.sees())
					d.until("the reset", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).ResetAt != nil })
					d.awaitBoot()
					open.Store(false)
					d.startFromDisks(installtest.SystemRunning)
					tc.do(d)
					d.restart()
					d.clock.Add(later)
					asked := len(d.asked())
					h := d.run("")
					var want []string
					says := leftText(leftSilent)
					if tc.name == "it is off" {
						want, says = []string{"start: off"}, leftText(leftQuiet)
					}
					if got := d.asked()[asked:]; !slices.Equal(got, want) {
						t.Errorf("meshi asked the ISP for %q since, want %q", got, want)
					}
					d.expectServer(installtest.SystemRunning)
					if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, says) {
						t.Errorf("the operation ended %s: %q, want %q", op.State, op.Message, says)
					}
				})
			}
		}
	}
}

// TestReturnLeavesSomebodysRescue: a day after a move back got stuck somebody works in a
// rescue system that they started themselves, on a server of Hetzner Cloud, which does not
// say which host key its rescue system has. The cleanup does not reset that one.
func TestReturnLeavesSomebodysRescue(t *testing.T) {
	s := needSuite(t)
	for _, when := range []string{"after the reset", "after the shutdown was asked for"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType, account: waitThere})
			d.waiting()
			if when == "after the reset" {
				d.stopped, d.stopEffect = false, fmt.Sprintf("reset %d or power-on %d", d.srv.Count("reset")+2, d.srv.Count("power-on")+1)
			} else {
				d.ignoreButton(true)
			}
			d.findsRestart(d.sees())
			d.until(when, func(h *v1alpha1.MeshiHost) bool {
				rec := recordOf(h)
				return rec.ResetAt != nil || when != "after the reset" && rec.pressed()
			})
			if when == "after the reset" && !d.stopped {
				t.Fatalf("meshi did not stop there: %v", d.srv.Effects())
			}
			d.awaitBoot()
			if _, err := d.srv.Arm([]string{d.pub.Line}); err != nil {
				t.Fatal(err)
			}
			d.srv.PowerOff()
			d.srv.PowerOn()
			theirs := func() {
				t.Helper()
				if d.awaitBoot(); d.srv.System() != installtest.SystemRescue || d.srv.Armed() {
					t.Errorf("the server runs %s (%v)", d.srv.System(), d.srv.Effects())
				}
			}
			theirs()
			d.restart()
			d.clock.Add(24 * time.Hour)
			asked := len(d.asked())
			h := d.run("")
			if got := d.asked()[asked:]; len(got) != 0 {
				t.Errorf("meshi asked the ISP for %q since", got)
			}
			theirs()
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, leftText(leftOther)) {
				t.Errorf("the operation ended %s: %q", op.State, op.Message)
			}
		})
	}
}

// TestReturnAfterAnotherSystem: a look finds a server that waited out of the rescue
// system for something else than a restart into its old system, or not ready there. That
// the old one runs later is no restart which nobody asked for, whatever finds it: meshi
// asks the ISP nothing.
func TestReturnAfterAnotherSystem(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// first is what the loop finds, and says what the host says of it; then is what
		// has the old system run.
		first func(d *rescueHost, stranger func(bool))
		says  string
		then  func(d *rescueHost, stranger func(bool))
	}{
		{
			"somebody started another system", func(d *rescueHost, stranger func(bool)) { stranger(true); d.restarts() },
			strangerText, func(_ *rescueHost, stranger func(bool)) { stranger(false) },
		},
		{
			"the account had another key", func(d *rescueHost, _ func(bool)) { d.setKey(d.key.Namespace, false) },
			otherKeyText, func(d *rescueHost, _ func(bool)) { d.restarts() },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			d.waiting()
			stranger := d.strangerLater(rescuePort)
			l := d.sees()
			effects := d.srv.Effects()
			tc.first(d, stranger.Store)
			d.clock.Add(waitingEvery)
			if n := l.due(t); n != 1 {
				t.Fatalf("the loop looked %d times", n)
			}
			if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != tc.says {
				t.Fatalf("the host says %s, %q, want %q", w.State, w.Message, tc.says)
			}
			tc.then(d, stranger.Store)
			d.ask(v1alpha1.ActionInspect, nil)
			d.run("")
			for range 3 {
				d.clock.Add(waitingEvery)
				l.due(t)
				d.once()
			}
			d.expectStays(append(effects, "reset"), notBackText+"meshi has not seen it wait there since a look found it out of there, or not ready, and it may be in use again")
		})
	}
}

// TestReturnOfATwin: the same account of the ISP is in meshi twice, and somebody holds
// the server in the other one. Its host here says nothing of that, and meshi leaves the
// server alone all the same. Another account that has a server with the same number, of
// another ISP, or that is gone, keeps nobody from anything.
func TestReturnOfATwin(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name  string
		typ   v1alpha1.ProviderType // of the other account; "" for one that is gone
		moves bool
	}{
		{"of the same ISP", robotType, false},
		{"of another ISP", cloudType, true},
		{"gone", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			l := d.seenThere()
			if tc.typ != "" {
				if err := s.c.Create(t.Context(), &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: "again"}, Spec: v1alpha1.MeshiAccountSpec{
					Type: tc.typ, CredentialsRef: v1alpha1.SecretReference{Name: "none"}, Paused: true,
				}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.c.Create(t.Context(), &v1alpha1.MeshiHost{
				ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: "again-1", Labels: map[string]string{labelDirect: "true"}},
				Spec: v1alpha1.MeshiHostSpec{
					AccountRef: v1alpha1.LocalReference{Name: "again"}, ServerID: d.host().Spec.ServerID,
					Hold: &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob"},
				},
			}); err != nil {
				t.Fatal(err)
			}
			effects := d.srv.Effects()
			d.expectReturn(d.findsRestart(l))
			h := d.run("")
			if tc.moves {
				if !v1alpha1.WaitsInRescue(h) {
					t.Errorf("%s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
				}
				return
			}
			for range 3 {
				d.clock.Add(waitingEvery)
				l.due(t)
				d.once()
			}
			d.expectStays(append(effects, "reset"), notBackText+"account again has the same server, as host again-1, and it may be in use there")
		})
	}
}

// TestReturnSilentInLine: a server that answers nothing as its move back has its turn
// keeps no other from moving. Its own move goes on once it answers.
func TestReturnSilentInLine(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
	d.waiting()
	silent := d.silence()
	d.restart()
	first := d.seesIn(d.alone(d.loop()))
	next := d.sibling()
	next.r.Options.moves, next.r.Options.returns = d.r.Options.moves, d.r.Options.returns
	next.options = func(o *Options) { o.moves, o.returns = d.r.Options.moves, d.r.Options.returns }
	next.waiting()
	second := next.seesIn(next.alone(next.loop()))

	d.findsRestart(first)
	silent.Store(true)
	for range 3 {
		d.once()
		d.clock.Add(returnLook)
	}
	if op := d.host().Status.LastOperation; op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "answers nothing now") {
		t.Fatalf("the first server's operation: %+v", op)
	}
	next.clock.Add(d.clock.Now().Sub(next.clock.Now()))
	next.expectReturn(next.findsRestart(second))
	if next.once(); next.host().Status.LastOperation.State != v1alpha1.OperationRunning {
		t.Fatalf("the second server's operation: %+v", next.host().Status.LastOperation)
	}
	// the first one answers, and waits for its turn then: meshi moves one at a time
	silent.Store(false)
	d.once()
	if op := d.host().Status.LastOperation; op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "meshi moves one server of an account at a time back by itself, now ") {
		t.Errorf("the first server's operation: %+v", op)
	}
	if h := next.run(""); !v1alpha1.WaitsInRescue(h) {
		t.Errorf("%s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
	}
	if h := d.run(""); !v1alpha1.WaitsInRescue(h) || len(h.Status.Waiting.Returns) != 1 {
		t.Errorf("%s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
	}
}

// TestReturnReasonStays: what the host says of the move back holds on after somebody
// checked the server again, for as long as its own system runs.
func TestReturnReasonStays(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
	d.letIn()
	l := d.seenThere()
	effects := d.srv.Effects()
	d.clock.Add(3 * time.Hour)
	d.findsRestart(l)
	const why = "; meshi does not move it back: meshi last saw it wait there 3 hours ago, and it may be in use again"
	d.expectStays(append(effects, "reset"), why)
	for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionInspect} {
		d.ask(action, nil)
		d.run("")
		d.clock.Add(time.Minute)
		l.due(t)
	}
	d.expectStays(append(effects, "reset"), why)
	// (it is over once the server waits there again)
	d.move(v1alpha1.ThenWait)
	if h := d.run(""); !v1alpha1.WaitsInRescue(h) || h.Status.Waiting.Message != readyText {
		t.Errorf("after a move the host says %+v", h.Status.Waiting)
	}
}

// TestReturnJudgedLater: something else than the loop found the restart, and nothing is
// left of what meshi saw, or somebody withdrew its request before the host's record had
// it. The loop says within a minute or two why meshi does not move the server back.
func TestReturnJudgedLater(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		do  func(d *rescueHost, l *waitingLoop)
		why string
	}{
		"meshi restarts right after an inspection": {func(d *rescueHost, l *waitingLoop) {
			d.restarts()
			d.ask(v1alpha1.ActionInspect, nil)
			d.run("")
			d.restart()
		}, "meshi has not seen it wait there since it started, and it may be in use again"},
		"its request is withdrawn at once": {func(d *rescueHost, l *waitingLoop) {
			d.expectReturn(d.findsRestart(l))
			d.removeRequest()
		}, "somebody withdrew the move back that it had asked for"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			d.letIn()
			l := d.seenThere()
			effects := d.srv.Effects()
			tc.do(d, l)
			if h := d.host(); h.Status.Waiting.Message != ownRunsText || !v1alpha1.ReturnOpen(h, d.clock.Now()) {
				t.Fatalf("the host says %+v", h.Status.Waiting)
			}
			l = d.loop()
			for range 2 {
				l.due(t)
				d.once()
				d.clock.Add(waitingList)
			}
			d.expectStays(append(effects, "reset"), notBackText+tc.why)
		})
	}
}

// TestReturnAndAPerson: a person's request takes the place of meshi's own, at each
// moment. Whoever cancels a move back has the server run its own system, and meshi
// leaves it there; and so it does where the move fails.
func TestReturnAndAPerson(t *testing.T) {
	s := needSuite(t)
	t.Run("they ask as meshi does", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
		l := d.seenThere()
		d.restarts()
		d.clock.Add(waitingEvery)
		var asked v1alpha1.OperationRequest
		d.beforeWrite = func() { asked = d.move(v1alpha1.ThenBack) }
		l.due(t)
		if req := v1alpha1.MoveAsked(d.host()); req == nil || req.ID != asked.ID {
			t.Fatalf("asked for: %+v", req)
		}
		if h := d.run(""); h.Status.LastOperation.ID != asked.ID || h.Status.LastOperation.RequestedBy != "admin" || len(h.Status.Waiting.Returns) != 0 {
			t.Errorf("the operation: %+v", h.Status.LastOperation)
		}
	})
	t.Run("they ask while meshi's waits", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
		l := d.seenThere()
		d.others(3)
		d.findsRestart(l)
		d.once()
		req := d.ask(v1alpha1.ActionReboot, nil)
		d.once()
		h := d.host()
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || v1alpha1.MoveAsked(h) != nil {
			t.Errorf("the operation: %+v", op)
		}
		d.expectSwitched("reboot: running")
	})
	t.Run("they ask while meshi's waits, and withdraw it", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
		l := d.seenThere()
		d.others(3)
		d.findsRestart(l)
		d.once()
		effects := d.srv.Effects()
		req := d.move(v1alpha1.ThenWait)
		d.once()
		if op := d.host().Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationPending {
			t.Fatalf("the operation: %+v", op)
		}
		d.removeRequest()
		d.once()
		// (at once, before the loop looks again)
		h := d.expectStays(effects, notBackText+"meshi has not seen it wait there since admin asked for acquire-rescue, and it may be in use again")
		if v1alpha1.ReturnOpen(h, d.clock.Now()) {
			t.Error("the host says that meshi has yet to decide")
		}
	})
	for _, when := range []string{"while it waits", "as it shuts down"} {
		t.Run("they cancel it "+when, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			l := d.seenThere()
			if when == "while it waits" {
				d.others(3)
			}
			d.findsRestart(l)
			var h *v1alpha1.MeshiHost
			if when == "while it waits" {
				d.once()
				d.removeRequest()
				d.once()
				h = d.host()
			} else {
				h = d.sincePress(0, d.removeRequest)
			}
			d.expectServer(installtest.SystemRunning)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "cancelled: ") {
				t.Errorf("the operation: %+v", op)
			}
			if w := h.Status.Waiting; w.Message != ownRunsText+"; somebody cancelled the move back that meshi had asked for" {
				t.Errorf("the host says %+v", w)
			}
			for range 3 {
				d.clock.Add(waitingEvery)
				l.due(t)
				d.once()
			}
			if req := v1alpha1.MoveAsked(d.host()); req != nil {
				t.Errorf("asked for again: %+v", req)
			}
		})
	}
	t.Run("somebody writes a request as meshi", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
		l := d.seenThere()
		effects := d.srv.Effects()
		d.restarts()
		req := operationRequest(v1alpha1.ActionAcquireRescue, d.clock.Now())
		req.Params = map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
		d.annotate(req.String())
		h := d.run("")
		d.quiet(append(effects, "reset"))
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "back: it was not meshi that asked for this move") {
			t.Errorf("the operation: %+v", op)
		}
		_ = l
	})
}

// TestReturnFoundByAnInspection: something else than the loop finds the restart. The
// loop looks at the server right after it then, and meshi moves it back.
func TestReturnFoundByAnInspection(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
	d.letIn()
	l := d.seenThere()
	d.restarts()
	d.clock.Add(time.Minute)
	d.ask(v1alpha1.ActionInspect, nil)
	h := d.run("")
	if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != ownRunsText || v1alpha1.MoveAsked(h) != nil {
		t.Fatalf("after the inspection: %+v, %s", w, h.Status.LastOperation.Message)
	}
	d.clock.Add(time.Minute)
	if n := l.due(t); n != 1 {
		t.Fatalf("the loop looked %d times", n)
	}
	h = d.host()
	d.expectReturn(h, v1alpha1.MoveAsked(h))
	if h = d.run(""); !v1alpha1.WaitsInRescue(h) {
		t.Errorf("%s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
	}
}

// TestReturnOnAnOlderCRD: on a cluster whose MeshiHost CRD does not know how often meshi
// moved a server back, it moves none: nobody would count.
func TestReturnOnAnOlderCRD(t *testing.T) {
	old := needSuite(t).withOlderHosts(t, func(schema map[string]any) {
		waiting := schema["status"].(map[string]any)["properties"].(map[string]any)["waiting"].(map[string]any)["properties"].(map[string]any)
		if _, ok := waiting["returns"]; !ok {
			t.Fatal("the CRD has no status.waiting.returns to take away")
		}
		delete(waiting, "returns")
	})
	d := old.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
	l := d.seenThere()
	effects := d.srv.Effects()
	d.expectReturn(d.findsRestart(l))
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "is older than meshi and does not know status.waiting.returns; upgrade meshi's CRDs") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	for range 3 {
		d.clock.Add(waitingEvery)
		l.due(t)
		d.once()
	}
	d.expectStays(append(effects, "reset"), backFailedText)
}

// TestNothingReturnsAfterAnUpdate: hosts as the version before wrote them, in every
// state that they can be in there, of an account that has its servers wait in the
// rescue system and of one that does not. The new meshi moves none of them back, and
// asks the ISP nothing.
func TestNothingReturnsAfterAnUpdate(t *testing.T) {
	s := needSuite(t)
	for _, required := range []bool{true, false} {
		for _, tc := range []struct {
			name string
			is   func(d *rescueHost)
		}{
			{"it waits, and restarted during the update", func(*rescueHost) {}},
			{"it did not answer", func(d *rescueHost) {
				d.setStatus(func(h *v1alpha1.MeshiHost) {
					h.Status.Waiting.State, h.Status.Waiting.Message = v1alpha1.WaitingNoAnswer, silentText
				})
			}},
			{"its restart was found before", func(d *rescueHost) {
				d.setStatus(func(h *v1alpha1.MeshiHost) {
					h.Status.Waiting.State, h.Status.Waiting.Message = v1alpha1.WaitingNotThere, ownRunsText
				})
			}},
			{"somebody restarted it through meshi", func(d *rescueHost) {
				d.setStatus(func(h *v1alpha1.MeshiHost) {
					w := h.Status.Waiting
					w.State, w.Message, w.By, w.OperationID, w.Runs = v1alpha1.WaitingNotThere, "admin asked to reboot it", "admin", "id-1", v1alpha1.WaitingRunsLeaving
				})
			}},
			{"nobody ever moved it", func(d *rescueHost) { d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting = nil }) }},
			{"it is held", func(d *rescueHost) { takings[0].do(d) }},
		} {
			t.Run(fmt.Sprintf("%s, required: %t", tc.name, required), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = requires(required) }})
				d.waiting()
				effects := d.srv.Effects()
				d.restarts()
				tc.is(d)
				d.restart()
				l := d.loop()
				for range 5 {
					d.once()
					l.due(t)
					d.clock.Add(waitingEvery)
				}
				h := d.host()
				d.quiet(append(effects, "reset"))
				d.expectServer(installtest.SystemRunning)
				if req := v1alpha1.MoveAsked(h); req != nil || h.Status.LastOperation.RequestedBy == "meshi" {
					t.Errorf("asked for %+v, last operation %+v", req, h.Status.LastOperation)
				}
				if w := h.Status.Waiting; !required && w != nil && strings.Contains(w.Message, "meshi") && w.Message != ownRunsText {
					t.Errorf("the host of an account that never asked for it says %q", w.Message)
				}
			})
		}
	}
}

// TestNotBack is each reason for which meshi leaves a server to a person, in the
// words that a person reads, on a host and an account that differ from a server
// that meshi moves back in that alone.
func TestNotBack(t *testing.T) {
	now := time.Date(2026, 12, 25, 3, 10, 0, 0, time.UTC)
	ago := func(d time.Duration) *metav1.Time { return ptrTime(now.Add(-d)) }
	disks := func(h *v1alpha1.MeshiHost, reason string) {
		h.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionDisksFree, Status: metav1.ConditionFalse, Reason: reason}}
	}
	for _, tc := range []struct {
		name string
		is   func(h *v1alpha1.MeshiHost, a *v1alpha1.MeshiAccount, c *returnNotes)
		id   string
		why  string
	}{
		{name: "nothing is in the way", is: func(*v1alpha1.MeshiHost, *v1alpha1.MeshiAccount, *returnNotes) {}},
		{name: "moved back twice today", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Status.Waiting.Returns = []metav1.Time{*ago(25 * time.Hour), *ago(23 * time.Hour), *ago(time.Hour)}
		}},
		{name: "moved back three times today", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Status.Waiting.Returns = []metav1.Time{*ago(23 * time.Hour), *ago(2 * time.Hour), *ago(time.Hour)}
		}, why: "it did so 3 times within 24 hours, and the server goes on restarting"},
		{name: "moved back three times, and the clock was set back since", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Status.Waiting.Returns = []metav1.Time{*ago(-48 * time.Hour), *ago(-49 * time.Hour), *ago(-50 * time.Hour)}
		}, why: "it did so 3 times within 24 hours, and the server goes on restarting"},
		{name: "moved back three times, and the clock was set forward since", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, c *returnNotes) {
			h.Status.Waiting.Returns = []metav1.Time{*ago(48 * time.Hour), *ago(49 * time.Hour), *ago(50 * time.Hour)}
			c.of[client.ObjectKeyFromObject(h)].began = []time.Time{now.Add(-3 * time.Hour), now.Add(-2 * time.Hour), now.Add(-time.Hour)}
		}, why: "it did so 3 times within 24 hours, and the server goes on restarting"},
		{name: "the account is gone", is: func(_ *v1alpha1.MeshiHost, a *v1alpha1.MeshiAccount, _ *returnNotes) {
			a.DeletionTimestamp = ago(0)
		}, why: "its account was deleted"},
		{name: "the account's host is deleted", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.DeletionTimestamp = ago(0)
		}, why: "its host was deleted"},
		{name: "the account does not acquire servers", is: func(_ *v1alpha1.MeshiHost, a *v1alpha1.MeshiAccount, _ *returnNotes) {
			a.Spec.Acquisition.Enabled = false
		}, why: "the account did not have its servers wait in the rescue system"},
		{name: "the account has no SSH key", is: func(_ *v1alpha1.MeshiHost, a *v1alpha1.MeshiAccount, _ *returnNotes) {
			a.Spec.Inspection = nil
		}, why: "acquire-rescue needs the account's SSH key"},
		{name: "another host key waits there", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Status.Waiting.HostKey = "SHA256:another"
		}, why: "meshi has not seen it wait there since somebody moved it, and it may be in use again"},
		{name: "the host says that it never was there", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Status.Waiting = nil
		}, why: "nothing says when meshi last saw it wait there, and it may be in use again"},
		{name: "somebody holds it", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, By: "user:bob"}
		}, why: "its host was held by bob"},
		{name: "its data is to be kept", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			disks(h, v1alpha1.DisksFreeKeepsData)
		}, why: "its data was to be kept"},
		{name: "its data is to be kept, and that decision ran out", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Status.Disks = &v1alpha1.HostDisks{Way: v1alpha1.DisksWayKeep}
			disks(h, v1alpha1.DisksFreeRunOut)
		}, why: "its data was to be kept"},
		{name: "somebody decided for an install that keeps nothing", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, _ *returnNotes) {
			h.Status.Disks = &v1alpha1.HostDisks{Way: "erase", Gate: true}
			disks(h, v1alpha1.DisksFreeDecided)
		}},
		{name: "meshi asked for it", id: "own", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, c *returnNotes) {
			c.asks(client.ObjectKeyFromObject(h), "own")
		}},
		{name: "somebody else asked", id: "another", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, c *returnNotes) {
			c.asks(client.ObjectKeyFromObject(h), "own")
		}, why: "it was not meshi that asked for this move"},
		{name: "meshi asked for it, and nothing asks any more", is: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, c *returnNotes) {
			c.asks(client.ObjectKeyFromObject(h), "own")
		}, why: "somebody withdrew the move back that it had asked for"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := types.NamespacedName{Namespace: "ns", Name: "main"}
			h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "node-1"}, Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "main"}}}
			h.Status.Addresses.IPv4 = "192.0.2.11"
			h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere, HostKey: "SHA256:there", ReadyAt: ago(5 * time.Minute)}
			a := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "main"}, Spec: v1alpha1.MeshiAccountSpec{
				Type: robotType, Acquisition: requires(true), Inspection: &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "key"}},
			}}
			c := &returnNotes{of: map[types.NamespacedName]*returnNote{client.ObjectKeyFromObject(h): {account: key, seen: now.Add(-5 * time.Minute), hostKey: "SHA256:there"}}}
			tc.is(h, a, c)
			r := &HostReconciler{Options: Options{returns: c}}
			if got := r.notBack(h, a, tc.id, now); got != tc.why && (tc.why == "" || !strings.HasPrefix(got, tc.why)) {
				t.Errorf("%q, want %q", got, tc.why)
			}
		})
	}
}

// TestReturnTurns: the moves that people asked for go first, whenever they did, and
// at most one of the three at a time is one that meshi asked for by itself.
func TestReturnTurns(t *testing.T) {
	l := newLine(t, cloudType, 40, 15*time.Minute)
	own := func(h *v1alpha1.MeshiHost) {
		req := operationRequest(v1alpha1.ActionAcquireRescue, l.now)
		req.ID, req.Params = "id-"+h.Name, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	}
	started := func(name string) {
		l.changes(name, func(h *v1alpha1.MeshiHost) {
			by := v1alpha1.MoveAsked(h).RequestedBy
			moves(v1alpha1.OperationRunning, l.now, false)(h)
			h.Status.LastOperation.RequestedBy = by
		})
	}
	for _, name := range []string{"own-0", "own-1"} {
		l.asks(name, own)
		l.now = l.now.Add(time.Second)
	}
	const one = "meshi moves one server of an account at a time back by itself"
	l.expect("own-1", "1 move of the account is before it: "+one)
	l.expect("own-0", "")
	l.expect("own-1", "it is the next move of the account: "+one+", now own-0")
	started("own-0")
	l.expect("own-1", "it is the next move of the account: "+one+", now own-0")
	for i := range 3 {
		l.asks(fmt.Sprintf("host-%d", i), nil)
		l.now = l.now.Add(time.Second)
	}
	l.expect("own-1", "3 moves of the account are before it: "+atATime+", now own-0")
	l.expect("host-0", "")
	started("host-0")
	l.expect("host-1", "")
	started("host-1")
	l.expect("host-2", "it is the next move of the account: "+atATime+", now host-0, host-1 and own-0")
	l.is("own-0", v1alpha1.OperationSucceeded, false)
	l.expect("own-1", "1 move of the account is before it: "+atATime+", now host-0 and host-1")
	l.expect("host-2", "")
	started("host-2")
	l.is("host-0", v1alpha1.OperationSucceeded, false)
	l.expect("own-1", "")
}

// TestSilentHasNoPlaceInLine: a move of meshi's own whose server answered nothing at its
// turn is before no other one, and has a place again once the server answers.
func TestSilentHasNoPlaceInLine(t *testing.T) {
	l := newLine(t, cloudType, 40, 15*time.Minute)
	for _, name := range []string{"own-0", "own-1"} {
		l.asks(name, func(h *v1alpha1.MeshiHost) {
			req := operationRequest(v1alpha1.ActionAcquireRescue, l.now)
			req.ID, req.Params = "id-"+name, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
			h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
		})
		l.now = l.now.Add(time.Second)
	}
	const one = "meshi moves one server of an account at a time back by itself"
	silent := func() {
		l.expect("own-0", "")
		l.q.leave(client.ObjectKeyFromObject(l.acct), "id-own-0")
		l.q.putOff("id-own-0", l.now)
	}
	l.expect("own-1", "1 move of the account is before it: "+one)
	silent()
	if !l.q.isPutOff("id-own-0") || l.q.isPutOff("id-own-1") {
		t.Errorf("put off: %v", l.q.silent)
	}
	l.q.answers("id-own-0")
	l.expect("own-1", "1 move of the account is before it: "+one)
	silent()
	l.expect("own-1", "")
	l.expect("own-0", "it is the next move of the account: "+one+", now own-1")
	// (nothing is kept of one that is long over)
	l.now = l.now.Add(returnWithin + time.Second)
	l.q.putOff("id-other", l.now)
	if l.q.isPutOff("id-own-0") {
		t.Errorf("put off: %v", l.q.silent)
	}
}

// TestReturnsCountForRobotsHour: a move back is one of the moves of the hour of a
// Robot account like any other.
func TestReturnsCountForRobotsHour(t *testing.T) {
	l := newLine(t, robotType, 20, 30*time.Minute) // 5 an hour
	for i := range 5 {
		name := fmt.Sprintf("host-%d", i)
		l.asks(name, nil)
		l.expect(name, "")
		l.is(name, v1alpha1.OperationSucceeded, false)
	}
	l.asks("own", func(h *v1alpha1.MeshiHost) {
		req := operationRequest(v1alpha1.ActionAcquireRescue, l.now)
		req.ID, req.Params = "id-own", map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	})
	if got := l.turn("own"); got.now || !strings.Contains(got.message(), "5 moves an hour") {
		t.Errorf("starts now: %t, %q", got.now, got.message())
	}
	l.now = l.now.Add(61 * time.Minute)
	l.expect("own", "")
}
