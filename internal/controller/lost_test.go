// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The tests of what a leader does after the database lost its last changes: the
// record of an operation is older than what happened to its server.

// fakeLead is a lead of which the test says when it began and what was lost.
type fakeLead struct{ lostAt, since time.Time }

func (l *fakeLead) LostAt() time.Time { return l.lostAt }
func (l *fakeLead) Since() time.Time  { return l.since }

func TestLostChanges(t *testing.T) {
	lost := time.Date(2026, 12, 25, 14, 3, 7, 123456789, time.UTC)
	for _, tc := range []struct {
		name      string
		lead      Lead
		requested time.Time
		want      bool
	}{
		{name: "no lead, as on SQLite", requested: lost.Add(-time.Hour)},
		{name: "nothing was ever lost", lead: &fakeLead{since: lost}, requested: lost.Add(-time.Hour)},
		{name: "asked for before", lead: &fakeLead{lost, lost.Add(90 * time.Second)}, requested: lost.Add(-time.Hour), want: true},
		{name: "asked for a minute after, by another clock", lead: &fakeLead{lost, lost.Add(90 * time.Second)}, requested: lost.Add(time.Minute), want: true},
		{name: "asked for later", lead: &fakeLead{lost, lost.Add(90 * time.Second)}, requested: lost.Add(61 * time.Second)},
		{name: "the database's clock is ahead", lead: &fakeLead{lost, lost.Add(-time.Hour)}, requested: lost.Add(-50 * time.Minute)},
		{name: "the database's clock is ahead, asked for before the lead", lead: &fakeLead{lost, lost.Add(-time.Hour)}, requested: lost.Add(-time.Hour), want: true},
		{name: "nobody wrote when", lead: &fakeLead{lost, lost.Add(time.Minute)}, want: true},
	} {
		r := &HostReconciler{Options: Options{Lead: tc.lead}}
		at, got := r.Options.lostChanges(tc.requested)
		if got != tc.want || got && !at.Equal(lost) {
			t.Errorf("%s: %v at %s, want %v", tc.name, got, at, tc.want)
		}
	}
	if got := lostText(lost, lost.Add(time.Hour)); got != "the database lost its last changes at 14:03 UTC" {
		t.Errorf("on the same day: %q", got)
	}
	if got := lostText(lost, lost.Add(24*time.Hour)); got != "the database lost its last changes at 2026-12-25 14:03 UTC" {
		t.Errorf("a day later: %q", got)
	}
}

// lostStates are the states of a host that were written, and of what is kept of its
// disks with each, for a database that loses the last of them.
type lostStates struct {
	hosts []*v1alpha1.MeshiHost
	disks []*v1alpha1.MeshiHostDisks
}

// keepStates keeps each state of the host that is written from here on; the first
// one has the request, and nothing of its operation.
func (d *rescueHost) keepStates() *lostStates {
	d.t.Helper()
	states := &lostStates{hosts: []*v1alpha1.MeshiHost{d.host()}, disks: []*v1alpha1.MeshiHostDisks{d.s.hostDisks(d.t, d.key)}}
	keep := func(obj client.Object) {
		h, disks := states.hosts[len(states.hosts)-1], states.disks[len(states.disks)-1]
		switch o := obj.(type) {
		case *v1alpha1.MeshiHost:
			h = o.DeepCopy()
		case *v1alpha1.MeshiHostDisks:
			disks = o.DeepCopy()
		default:
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		states.hosts, states.disks = append(states.hosts, h), append(states.disks, disks)
	}
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			err := c.Patch(ctx, obj, patch, opts...)
			if err == nil {
				keep(obj)
			}
			return err
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			err := c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			if err == nil {
				keep(obj)
			}
			return err
		},
	})
	d.restart()
	return states
}

// lose has the database lose what was written after the n-th state, and another
// meshi take the lead.
func (d *rescueHost) lose(states *lostStates, n int) {
	d.t.Helper()
	ctx := context.Background()
	put := func(old, now client.Object, copyTo func()) {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := d.s.c.Get(ctx, d.key, now); err != nil {
				return err
			}
			now.SetAnnotations(old.GetAnnotations())
			copyTo()
			if err := d.s.c.Update(ctx, now); err != nil {
				return err
			}
			copyTo()
			return d.s.c.Status().Update(ctx, now)
		})
		if err != nil {
			d.t.Fatalf("putting back %T: %v", old, err)
		}
	}
	h, now := states.hosts[n].DeepCopy(), &v1alpha1.MeshiHost{}
	put(h, now, func() { now.Spec, now.Status = h.Spec, h.Status })
	if disks := states.disks[n]; disks != nil {
		disks, now := disks.DeepCopy(), &v1alpha1.MeshiHostDisks{}
		put(disks, now, func() { now.Spec, now.Status = disks.Spec, disks.Status })
	}
	d.mu.Lock()
	d.loses = true
	d.mu.Unlock()
	lost := d.clock.Now().Add(123 * time.Microsecond)
	d.clock.Add(95 * time.Second)
	lead := &fakeLead{lost, d.clock.Now()}
	before := d.options
	d.options = func(o *Options) {
		if before != nil {
			before(o)
		}
		o.Lead = lead
	}
	d.restart()
}

// untilStopped drives the operation until meshi stops where the test has it stop.
func (d *rescueHost) untilStopped() {
	d.t.Helper()
	for range 200 {
		stopping := d.srv.System() == installtest.SystemStopping
		res := d.once()
		d.mu.Lock()
		stopped := d.stopped
		d.mu.Unlock()
		if stopped {
			return
		}
		if stopping {
			d.awaitShutdown()
		}
		d.clock.Add(res.RequeueAfter)
	}
	d.t.Fatalf("meshi did not stop: %+v", d.host().Status.LastOperation)
}

// sent is what the provider was asked to do with the server from the n-th on.
func (d *rescueHost) sent(n int) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.switched[n:])
}

// TestLostOneStep: a request of one step that the database may have lost the record
// of is not sent to the provider again, whatever record is left of it.
func TestLostOneStep(t *testing.T) {
	s := needSuite(t)
	const noRecord, pending, running, done = "no record", "pending", "running", "ended"
	for _, tc := range []struct {
		action string
		does   string // what the provider is asked for as it runs
	}{
		{action: v1alpha1.ActionReboot, does: wasRebooted},
		{action: v1alpha1.ActionReset, does: wasReset},
		{action: v1alpha1.ActionPowerOff, does: pressed},
		{action: v1alpha1.ActionPowerOffHard, does: wasCut},
		{action: v1alpha1.ActionPowerOn, does: started},
	} {
		for _, record := range []string{noRecord, pending, running, done} {
			for _, later := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, asked for later %v", tc.action, record, later), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: cloudType, off: tc.does == started})
					req := d.s.requestOperation(t, d.key.Namespace, d.key.Name, tc.action, false)
					states := d.keepStates()
					h := states.hosts[0]
					started := metav1.NewTime(d.clock.Now())
					switch record {
					case pending:
						h.Status.LastOperation = operationStatus(&req, v1alpha1.OperationPending, "it waits", nil, nil)
					case running:
						h.Status.LastOperation = operationStatus(&req, v1alpha1.OperationRunning, "", &started, nil)
					case done:
						h.Status.LastOperation = operationStatus(&req, v1alpha1.OperationSucceeded, "accepted", &started, &started)
					}
					if later {
						d.clock.Add(-time.Hour)
					}
					d.lose(states, 0)
					h = d.run("")
					op, sent := h.Status.LastOperation, d.sent(0)
					runs := later && (record != running || repeatable(tc.action)) && record != done
					switch {
					case record == done && (op.State != v1alpha1.OperationSucceeded || op.Message != "accepted"):
						t.Errorf("the operation that had ended is %s: %s", op.State, op.Message)
					case runs && (op.State != v1alpha1.OperationSucceeded || len(sent) != 1 || !strings.HasPrefix(sent[0], tc.does+": ")):
						t.Errorf("ended %s: %s; the provider was asked for %q", op.State, op.Message, sent)
					case !runs && len(sent) > 0:
						t.Errorf("the provider was asked for %q", sent)
					case !runs && record != done && op.State != v1alpha1.OperationFailed:
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					want := lostText(d.r.Options.Lead.LostAt(), d.clock.Now()) + "; the " + tc.action + " may have reached the provider before that: check the server and ask again if it is still needed"
					if !runs && !later && record != done && op.Message != "interrupted: "+want {
						t.Errorf("the message is %q", op.Message)
					}
					if value := h.Annotations[v1alpha1.AnnotationOperation]; value != "" {
						d.once()
						if value = d.host().Annotations[v1alpha1.AnnotationOperation]; value != "" {
							t.Errorf("the request is still there: %s", value)
						}
					}
				})
			}
		}
	}
}

// lostAt are the states that the database goes back to, of so many: the last one,
// some before it, and the request alone.
func lostAt(states int) []int {
	var out []int
	for _, n := range []int{states - 1, states - 2, states - 3, states / 2, 1, 0} {
		if n >= 0 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// TestLostMove: the database loses the last records of a move to the rescue system,
// at each of its side effects. No system is ever shut down or cut off for it again,
// the server is reset out of the rescue system only where it runs the start of it
// that the record knows, and it does not stay off where it ran before. What it runs
// in the end is what the host says of it.
func TestLostMove(t *testing.T) {
	s := needSuite(t)
	for _, then := range []string{v1alpha1.ThenBack, v1alpha1.ThenWait} {
		t.Run(then, func(t *testing.T) {
			rescueCases(t, func(t *testing.T, setup rescueSetup) {
				start := func(t *testing.T) (*rescueHost, *lostStates) {
					d := s.rescueHost(t, setup)
					d.move(then)
					return d, d.keepStates()
				}
				d, states := start(t)
				d.run("")
				effects, seen := d.srv.Effects(), map[string]int{}
				if len(effects) < 2 || len(states.hosts) < 8 {
					t.Fatalf("%q, %d states: nothing to stop at", effects, len(states.hosts))
				}
				stops := []string{"the end"}
				for _, e := range effects {
					seen[e]++
					stops = append(stops, fmt.Sprintf("%s %d", e, seen[e]))
				}
				for _, stop := range stops {
					for i := range lostAt(1 << 10) {
						t.Run(fmt.Sprintf("%s, state %d", stop, i), func(t *testing.T) {
							d, states := start(t)
							if stop == "the end" {
								d.run("")
							} else {
								d.stopEffect = stop
								d.untilStopped()
							}
							at := lostAt(len(states.hosts))
							if i >= len(at) || ended(states.hosts[at[i]], d.host().Status.LastOperation.ID) {
								t.Skip("there is no such state, or it has the end")
							}
							d.expectLost(states, at[i], setup.off, then)
						})
					}
				}
			})
		})
	}
}

// expectLost has the database lose what came after a state of a move, and checks how
// the operation ends.
func (d *rescueHost) expectLost(states *lostStates, at int, off bool, then string) {
	d.t.Helper()
	t := d.t
	rec := recordOf(states.hosts[at])
	d.awaitShutdown()
	d.awaitBoot()
	n, was, armed, line := len(d.sent(0)), d.srv.System(), d.srv.Armed(), ""
	if was == installtest.SystemRescue {
		line = hostKeyLine(d.srv.HostKey(installtest.SystemRescue))
	}
	d.lose(states, at)
	lost := d.clock.Now()
	h := d.run("")
	took := d.clock.Now().Sub(lost)
	if took < resetTakes {
		t.Errorf("it ended after %s: a reset that was sent before may still be on its way", took)
	}
	d.awaitBoot()
	op, sent, runs := h.Status.LastOperation, d.sent(n), d.srv.System()
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "interrupted: the database lost its last changes at ") || !strings.Contains(op.Message, "; cleanup: done") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	t.Logf("%s; %+v", op.Message, h.Status.Waiting)
	known := line != "" && (rec.Rescue != nil && rec.Rescue.HostKeys.Rescue == line || d.typ == robotType && rec.Rescue != nil && rec.Rescue.Rescue != nil && len(rec.Rescue.Rescue.HostKeyFingerprints) > 0)
	var want []string
	end := was
	switch {
	case was == installtest.SystemOff && !off:
		want, end = []string{"start: off"}, installtest.SystemRunning
	case was == installtest.SystemRescue && known && then == v1alpha1.ThenBack && off:
		want, end = []string{"cut: rescue"}, installtest.SystemOff
	case was == installtest.SystemRescue && known && then == v1alpha1.ThenBack:
		want, end = []string{"reset: rescue"}, installtest.SystemRunning
	}
	if slices.Contains(want, "start: off") && took < backLimit {
		t.Errorf("the server was started within %s: a start that was sent before may still be on its way", took)
	}
	if !slices.Equal(sent, want) || runs != end {
		t.Errorf("of a server that was %s the provider was asked for %q, want %q; it runs %s, want %s; the record is %+v", was, sent, want, runs, end, rec.rescueRecord)
	}
	d.expectArmTold(&rec.rescueRecord, armed, op.Message)
	if power := map[bool]v1alpha1.PowerState{true: v1alpha1.PowerOff, false: v1alpha1.PowerOn}[runs == installtest.SystemOff]; h.Status.Power != power {
		t.Errorf("the host's power is %s, and the server runs %s", h.Status.Power, runs)
	}
	switch w := h.Status.Waiting; {
	case runs == installtest.SystemRescue && (w == nil || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsRescue || w.HostKey != line || w.Key != d.pub.SHA256):
		t.Errorf("the server is in the rescue system, and status.waiting says %+v", w)
	case runs != installtest.SystemRescue && w != nil && w.Runs != "":
		t.Errorf("the server runs %s, and status.waiting says %+v", runs, w)
	}
	if h.Annotations[v1alpha1.AnnotationOperation] != "" {
		t.Error("the request is still there")
	}
	// (a leader after this one finds the same loss, and nothing to do)
	d.restart()
	d.once()
	if after := d.sent(n); !slices.Equal(after, sent) {
		t.Errorf("the next leader asked the provider for %q", after[len(sent):])
	}
}

// expectArmTold checks what became of an armed rescue system. Where the record shows
// that the operation armed it, it is disarmed. Any other one is left, unless meshi
// started the server from its disks, and the message says what meshi did. armed says
// whether there was one when the database lost the rest.
func (d *rescueHost) expectArmTold(rec *rescueRecord, armed bool, message string) {
	d.t.Helper()
	own := rec.Rescue != nil && rec.Rescue.Rescue != nil && rec.Rescue.Rescue.Armed
	left := strings.Contains(message, "; "+(&lostRecord{Armed: armedLeft}).armedText())
	gone := strings.Contains(message, "; "+(&lostRecord{Armed: armedGone}).armedText())
	switch now := d.srv.Armed(); {
	case own && (now || left || gone):
		d.t.Errorf("a rescue system that the operation had armed is armed: %v; the message is %q", now, message)
	case left != now, gone != (armed && !own && !now && slices.Contains(d.sent(0), "start: off")):
		d.t.Errorf("a rescue system was armed: %v, and is: %v; the message is %q", armed, now, message)
	}
}

// TestLostMoveOfWaiting: the same of a move of a server that waited in the rescue
// system before. Its own system did not run, and is not started: the server stays
// in the rescue system that it runs, or off.
func TestLostMoveOfWaiting(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			for _, stop := range []string{"arm", "reset", "the look"} {
				for i := range lostAt(1 << 10) {
					t.Run(fmt.Sprintf("%s, %s, %s, state %d", typ, then, stop, i), func(t *testing.T) {
						t.Parallel()
						d := s.rescueHost(t, rescueSetup{typ: typ})
						d.waiting()
						before := map[string]int{}
						for _, e := range d.srv.Effects() {
							before[e]++
						}
						d.move(then)
						states := d.keepStates()
						if d.stopEffect = fmt.Sprintf("%s %d", stop, before[stop]+1); stop == "the look" {
							d.stopRecord = func(cp *rescueAcquisition) bool { return cp.Hardware != nil }
						}
						d.untilStopped()
						at := lostAt(len(states.hosts))
						if i >= len(at) {
							t.Skip("there is no such state")
						}
						d.awaitBoot()
						n := len(d.sent(0))
						d.lose(states, at[i])
						lost, armed := d.clock.Now(), d.srv.Armed()
						d.expectNotSaidWaiting()
						if armed {
							// a server that was reset asks for it minutes later
							d.run(v1alpha1.StepBootBack)
							if after := d.clock.Now().Sub(lost); after < backLimit {
								t.Errorf("the rescue system is disarmed after %s: the server may be on its way there", after)
							}
						}
						h := d.run("")
						if sent := d.sent(n); len(sent) > 0 || d.srv.System() != installtest.SystemRescue {
							t.Errorf("the provider was asked for %q, and the server runs %s", sent, d.srv.System())
						}
						d.expectArmTold(&recordOf(states.hosts[at[i]]).rescueRecord, armed, h.Status.LastOperation.Message)
						d.srv.Disarm() // while it is armed, HostKeys are those of its next start
						d.expectTruth(h)
						if w := h.Status.Waiting; !d.inPinned(w) {
							t.Errorf("status.waiting says %+v, and the server runs another one", w)
						}
					})
				}
			}
		}
	}
}

// TestLostMoveGoesDownLate: the server's system was asked to shut down, no record
// says so any more, and it goes off long after another meshi took the lead, or
// never. Nobody asks it again, and it is started once it is off.
func TestLostMoveGoesDownLate(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, slow := range []time.Duration{0, 4 * time.Minute, 25 * time.Minute} {
			for _, silent := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, off after %s, silent %v", typ, slow, silent), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.ignoreButton(true)
					d.slow = slow
					d.move(v1alpha1.ThenBack)
					states := d.keepStates()
					d.stopRecord = func(cp *rescueAcquisition) bool { return cp.pressed() && cp.Shut.Accepted }
					d.untilStopped()
					if silent {
						dial := d.dial
						d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
							if len(d.sent(0)) > 1 {
								return dial(ctx, network, addr)
							}
							return nil, &net.OpError{Op: "dial", Err: context.DeadlineExceeded}
						}
					}
					before := slices.IndexFunc(states.hosts, func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() }) - 1
					d.lose(states, before)
					h := d.run("")
					want, left := []string{"press: running"}, "the server's own system runs, and was not seen to go off"
					switch {
					case slow > 0:
						want, left = append(want, "start: off"), "the server went off, and its own system runs again"
					case silent:
						left = "the server is on and answers nothing"
					}
					d.awaitBoot()
					if sent := d.sent(0); !slices.Equal(sent, want) || d.srv.System() != installtest.SystemRunning {
						t.Errorf("the provider was asked for %q, want %q; the server runs %s", sent, want, d.srv.System())
					}
					if op := h.Status.LastOperation; !strings.Contains(op.Message, "; cleanup: done; "+left) {
						t.Errorf("the message is %q", op.Message)
					}
				})
			}
		}
	}
}

// TestLostStale: what the database came back with is from long before it lost
// changes, as from a backup. Nothing is asked of the server or its provider for an
// operation of then.
func TestLostStale(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	d.move(v1alpha1.ThenBack)
	states := d.keepStates()
	d.stopEffect = "power-off 1"
	d.untilStopped()
	d.clock.Add(24 * time.Hour)
	d.mu.Lock()
	n := len(d.calls)
	d.mu.Unlock()
	d.lose(states, len(states.hosts)-1)
	h := d.run("")
	d.mu.Lock()
	calls := d.calls[n:]
	d.mu.Unlock()
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; nobody has looked at the server since: look at it at its provider") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if len(calls) > 0 {
		t.Errorf("the provider was asked for %q", calls)
	}
}

// TestLostNeverBegan: nothing that the database came back with says that a move ever
// began, and the server is off. Somebody else may have switched it off: the request
// waited for longer than a move takes, or its account is paused, and nothing tells
// meshi of its servers' power then. meshi starts nothing and says how it is, also
// after another loss.
func TestLostNeverBegan(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			for _, why := range []string{"an old request", "an old request, lost twice", "a paused account"} {
				t.Run(fmt.Sprintf("%s, %s, %s", typ, then, why), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					req := d.move(then)
					paused := why == "a paused account"
					if !paused {
						d.clock.Add(8 * time.Hour)
					}
					states := d.keepStates()
					states.hosts[0].Status.LastOperation = operationStatus(&req, v1alpha1.OperationPending, "it waits", nil, nil)
					if paused {
						d.s.changeAccount(t, d.key.Namespace, states.hosts[0].Spec.AccountRef.Name, func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
						d.srv.PowerOff()
					} else {
						d.stopEffect = "power-off 1" // it began just before the loss
						d.untilStopped()
					}
					n, armed := len(d.sent(0)), d.srv.Armed()
					d.lose(states, 0)
					if why == "an old request, lost twice" {
						d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).Lost != nil })
						d.lose(states, len(states.hosts)-1)
					}
					lost := d.clock.Now()
					h := d.run("")
					op := h.Status.LastOperation
					if sent := d.sent(n); len(sent) > 0 || d.srv.System() != installtest.SystemOff {
						t.Errorf("the provider was asked for %q, and the server runs %s", sent, d.srv.System())
					}
					if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "; cleanup: done; the server is off, and meshi did not start it") || h.Status.Power != v1alpha1.PowerOff {
						t.Errorf("ended %s: %s; the host's power is %s", op.State, op.Message, h.Status.Power)
					}
					if took := d.clock.Now().Sub(lost); took < backLimit {
						t.Errorf("it ended after %s: a start that was sent before may still be on its way", took)
					}
					if armed == paused {
						t.Fatalf("a rescue system is armed: %v", armed)
					}
					d.expectArmTold(&recordOf(states.hosts[0]).rescueRecord, armed, op.Message)
				})
			}
		}
	}
}

// pendingAt has a state of a host say that a request waits, and that nothing of it
// began.
func (states *lostStates) pendingAt(n int, req *v1alpha1.OperationRequest) {
	states.hosts[n].Status.LastOperation = operationStatus(req, v1alpha1.OperationPending, "it waits", nil, nil)
}

// TestLostWithdrawn: the database loses that an operation began, whose request it had
// said to wait, and somebody withdraws that, or asks for something else, before the
// next leader has seen it. The operation ends as it does with its request, and never as
// one that did not run. Another request runs after it.
func TestLostWithdrawn(t *testing.T) {
	s := needSuite(t)
	others := map[string]func(d *rescueHost) string{
		"withdrawn": func(d *rescueHost) string { d.removeRequest(); return "" },
		"replaced": func(d *rescueHost) string {
			id := d.ask(v1alpha1.ActionInspect, nil).ID
			d.askedNow()
			return id
		},
	}
	next := func(d *rescueHost, id string) {
		d.t.Helper()
		if id == "" {
			d.once() // (once more, and nothing comes of it)
			return
		}
		if op := d.run("").Status.LastOperation; op.ID != id {
			d.t.Errorf("after it %s ran, and not what was asked for", op.Action)
		}
	}
	for _, typ := range bothTypes {
		for how, withdraw := range others {
			for _, then := range thens {
				t.Run(fmt.Sprintf("%s, a move, then %s, %s", typ, then, how), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					req := d.move(then)
					states := d.keepStates()
					states.pendingAt(0, &req)
					d.stopEffect = "power-off 1"
					d.untilStopped()
					d.lose(states, 0)
					id := withdraw(d)
					h := d.run("")
					op := h.Status.LastOperation
					if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "interrupted: the database lost its last changes at ") || !strings.Contains(op.Message, "; cleanup: done") {
						t.Errorf("%s ended %s: %s", op.Action, op.State, op.Message)
					}
					d.expectSwitched("press: running", "start: off")
					next(d, id)
					d.awaitBoot()
					if d.srv.System() != installtest.SystemRunning {
						t.Errorf("the server runs %s", d.srv.System())
					}
				})
			}
			for _, wish := range []umpdisks.Wish{eraseWish, {Way: umpdisks.WayKeep}} {
				t.Run(fmt.Sprintf("%s, an install to %s, %s", typ, wish.Way, how), func(t *testing.T) {
					t.Parallel()
					d, decision := s.waitingInstallHost(t, typ, wish, installtest.LVMSurvey())
					installerEnds(installtest.Fail)(d)
					req := d.install(decision)
					states := d.keepStates()
					states.pendingAt(0, &req)
					d.run("")
					n := len(d.sent(0))
					d.lose(states, 0)
					id := withdraw(d)
					h := d.run("")
					op := h.Status.LastOperation
					if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "until then the host stays held") || !holdsFor(h, req.ID) || !v1alpha1.HalfWritten(h) {
						t.Errorf("%s ended %s: %s; the hold is %+v", op.Action, op.State, op.Message, h.Spec.Hold)
					}
					d.expectSaysNothing(h)
					d.expectTruth(h)
					next(d, id)
					if sent := d.sent(n); len(sent) > 0 || d.srv.System() != installtest.SystemImage {
						t.Errorf("the provider was asked for %q, and the server runs %s", sent, d.srv.System())
					}
				})
			}
			for _, action := range []string{v1alpha1.ActionReboot, v1alpha1.ActionPowerOff, v1alpha1.ActionInspect} {
				t.Run(fmt.Sprintf("%s, %s, %s", typ, action, how), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					req := d.ask(action, nil)
					states := d.keepStates()
					states.pendingAt(0, &req)
					d.lose(states, 0)
					id := withdraw(d)
					h := d.host()
					for op := h.Status.LastOperation; op.State == v1alpha1.OperationPending; op = h.Status.LastOperation {
						// (the other one has had its look by now, and gets no other)
						if res := d.once(); id != "" && !repeatableLost(action) && res.RequeueAfter <= 0 {
							t.Error("nobody looks at the request that is left")
						}
						h = d.host()
					}
					op, want := h.Status.LastOperation, "interrupted: "+lostText(d.r.Options.Lead.LostAt(), d.clock.Now())+"; the "+action+" may have reached the provider before that: check the server and ask again if it is still needed"
					switch {
					case !repeatableLost(action) && (op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Message != want):
						t.Errorf("%s ended %s: %s", op.Action, op.State, op.Message)
					case repeatableLost(action) && id == "" && (op.State != v1alpha1.OperationFailed || op.Message != msgWithdrawn):
						t.Errorf("%s ended %s: %s", op.Action, op.State, op.Message)
					}
					next(d, id)
					if sent := d.sent(0); len(sent) > 0 {
						t.Errorf("the provider was asked for %q", sent)
					}
				})
			}
		}
	}
	t.Run("nothing of it was lost", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		d.loseNow()
		d.move(v1alpha1.ThenBack)
		d.askedNow()
		req, err := v1alpha1.ParseOperationRequest(d.host().Annotations[v1alpha1.AnnotationOperation])
		if err != nil {
			t.Fatal(err)
		}
		d.setStatus(func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = operationStatus(req, v1alpha1.OperationPending, "it waits", nil, nil)
		})
		d.removeRequest()
		if op := d.run("").Status.LastOperation; op.ID != req.ID || op.Message != msgWithdrawn {
			t.Errorf("%s ended %s: %s", op.Action, op.State, op.Message)
		}
		d.expectSwitched()
	})
}

// TestLostRequestStays: a request that may have begun in the lost changes, with no
// record of it, stays until the host controller has looked: the API keeps those of the
// actions that do not simply run again, and no other.
func TestLostRequestStays(t *testing.T) {
	lost := time.Date(2026, 12, 25, 14, 3, 7, 123456789, time.UTC)
	r := &HostReconciler{Options: Options{Lead: &fakeLead{lost, lost.Add(90 * time.Second)}}}
	for _, action := range v1alpha1.Actions {
		if action == actionTestSteps {
			continue // (the API does not know it)
		}
		for _, after := range []time.Duration{-time.Hour, 0, v1alpha1.LostClocks, v1alpha1.LostClocks + time.Second} {
			req := &v1alpha1.OperationRequest{ID: "1", Action: action, RequestedAt: lost.Add(after)}
			_, ends := r.Options.lostChanges(req.RequestedAt)
			if ends = ends && !repeatableLost(action); req.MayHaveBegun(lost) != ends {
				t.Errorf("%s, asked for %s after the loss: the host controller ends it: %v, and the API keeps it: %v", action, after, ends, req.MayHaveBegun(lost))
			}
		}
	}
}

// TestLostForeignArm: somebody has armed the rescue system of the server before the
// operation comes to that. It stays armed, and the message says so, unless the server
// has started into it since.
func TestLostForeignArm(t *testing.T) {
	s := needSuite(t)
	_, other, err := sshkey.Generate("someone", "else")
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range bothTypes {
		for _, tc := range []struct {
			action string
			starts bool
		}{{v1alpha1.ActionAcquireRescue, false}, {v1alpha1.ActionAcquireRescue, true}, {v1alpha1.ActionInstall, false}} {
			t.Run(fmt.Sprintf("%s, %s, the server starts into it: %v", typ, tc.action, tc.starts), func(t *testing.T) {
				t.Parallel()
				var d *rescueHost
				var states *lostStates
				if tc.action == v1alpha1.ActionInstall {
					d = s.installHost(t, rescueSetup{typ: typ})
					d.keepSurvey()
					d.install(d.decideInstall(eraseWish))
					states = d.keepStates()
					d.run(v1alpha1.StepEnterProviderRescue)
				} else {
					d = s.rescueHost(t, rescueSetup{typ: typ})
					d.move(v1alpha1.ThenBack)
					states = d.keepStates()
					d.run(v1alpha1.StepArmRescue)
				}
				if _, err := d.srv.Arm([]string{string(ssh.MarshalAuthorizedKey(other))}); err != nil {
					t.Fatal(err)
				}
				d.lose(states, len(states.hosts)-1)
				runs := installtest.SystemRunning
				if tc.starts {
					d.run(v1alpha1.StepBootBack)
					d.srv.Reset()
					d.awaitBoot()
					runs = installtest.SystemRescue
				}
				message := d.run("").Status.LastOperation.Message
				if said := strings.Contains(message, "; a rescue system is armed for its next start, and meshi left it, for it cannot tell who armed it"); d.srv.Armed() == tc.starts || said == tc.starts {
					t.Errorf("armed: %v; the message is %q", d.srv.Armed(), message)
				}
				if sent := d.sent(0); len(sent) > 0 || d.srv.System() != runs {
					t.Errorf("the provider was asked for %q, and the server runs %s", sent, d.srv.System())
				}
			})
		}
	}
}

// TestLostAgain: the database loses changes once more while the cleanup looks at
// the server, and the record of a start that it sent is among them. The cleanup
// begins with the server again, and starts none that runs.
func TestLostAgain(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: cloudType})
	d.move(v1alpha1.ThenBack)
	states := d.keepStates()
	d.stopEffect = "power-off 1"
	d.untilStopped()
	d.lose(states, 0)
	d.stopped, d.stopEffect = false, "power-on 1"
	d.untilStopped()
	at := slices.IndexFunc(states.hosts, func(h *v1alpha1.MeshiHost) bool { return recordOf(h).Lost != nil })
	d.awaitBoot()
	d.lose(states, at)
	h := d.run("")
	if op := h.Status.LastOperation; strings.Count(op.Message, "the database lost its last changes") != 2 {
		t.Errorf("the message is %q", op.Message)
	}
	d.expectServer(installtest.SystemRunning)
	d.expectSwitched("press: running", "start: off")
}

// TestLostStartRefused: the provider refuses the start of a server that a lost
// operation left off. It is asked again until it takes it.
func TestLostStartRefused(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: cloudType})
	d.move(v1alpha1.ThenBack)
	states := d.keepStates()
	d.stopEffect = "power-off 1"
	d.untilStopped()
	refused := 0
	d.refuses = func(int) *fakeAnswer {
		if strings.HasSuffix(d.calls[len(d.calls)-1], "/poweron") && refused < 2 {
			refused++
			return &fakeAnswer{status: http.StatusTooManyRequests, code: "rate_limit_exceeded"}
		}
		return nil
	}
	d.lose(states, 1)
	d.run("")
	d.expectServer(installtest.SystemRunning)
	d.expectSwitched("press: running", "start: off")
	if refused != 2 {
		t.Errorf("the provider refused %d starts", refused)
	}
}

// TestLostInstall: the database loses the last records of an install, at each of
// its side effects. Nothing is sent to the server any more, no installer starts a
// second time, and the host stays held as one whose disks may be half-written: but
// for an install whose new system the record knows, which has only a look left, and for
// one whose server still waits in the rescue system where it did before. That one did
// nothing: neither the host is held any more nor its disks there, whatever record is
// left of the install.
func TestLostInstall(t *testing.T) {
	s := needSuite(t)
	ways := map[string]func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision){
		"erase, robot": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d := s.installHost(t, rescueSetup{typ: robotType})
			d.keepSurvey()
			return d, d.decideInstall(eraseWish)
		},
		"erase, cloud": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d := s.installHost(t, rescueSetup{typ: cloudType})
			d.keepSurvey()
			return d, d.decideInstall(eraseWish)
		},
		"erase, looked empty": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d := s.installHost(t, rescueSetup{typ: cloudType})
			if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
			d.lookNow()
			d.once()
			return d, nil
		},
		"keep": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
			d.once() // (the host says what was decided before anybody asks for an install)
			return d, decision
		},
		"waiting": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			return s.waitingInstallHost(t, robotType, eraseWish, nil)
		},
		"keep, waiting, robot": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d, decision, _ := s.keepWaiting(t, robotType)
			return d, decision
		},
		"keep, waiting, cloud": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d, decision, _ := s.keepWaiting(t, cloudType)
			return d, decision
		},
	}
	const system, step, jump = "the new system", "step ", "the record of the jump"
	for way, host := range ways {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			start := func(t *testing.T) (*rescueHost, *lostStates, map[string]int) {
				d, decision := host(t)
				before := map[string]int{}
				for _, e := range d.srv.Effects() {
					before[e]++
				}
				d.install(decision)
				return d, d.keepStates(), before
			}
			d, _, seen := start(t)
			n := len(d.srv.Effects())
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			var stops []string
			for _, e := range d.srv.Effects()[n:] {
				seen[e]++
				stops = append(stops, fmt.Sprintf("%s %d", e, seen[e]))
			}
			if len(stops) < 3 {
				t.Fatalf("%q: nothing to stop at", stops)
			}
			stops = append(stops, system)
			if strings.Contains(way, "waiting") {
				stops = append(stops, step+v1alpha1.StepCheck, step+v1alpha1.StepLook, step+v1alpha1.StepLoadImage, jump, step+v1alpha1.StepCheckDisks)
			}
			for _, stop := range stops {
				for i := range lostAt(1 << 10) {
					t.Run(fmt.Sprintf("%s, state %d", stop, i), func(t *testing.T) {
						t.Parallel()
						d, states, _ := start(t)
						switch at, isStep := strings.CutPrefix(stop, step); {
						case stop == system:
							d.run(v1alpha1.StepLookAfter)
						case isStep:
							d.run(at)
						case stop == jump:
							d.stopsAtJump()
						default:
							d.stopEffect = stop
							d.untilStopped()
						}
						at := lostAt(len(states.hosts))
						if i >= len(at) {
							t.Skip("there is no such state")
						}
						d.expectInstallLost(states, at[i])
					})
				}
			}
		})
	}
}

// stopsAtJump stops meshi before an install's jump out of the rescue system that the
// server waits in, right after the record of it: the disks of one that keeps the data
// are read-only there by then.
func (d *rescueHost) stopsAtJump() {
	d.t.Helper()
	d.stopRecord = func(cp *rescueAcquisition) bool {
		return cp.Rescue != nil && cp.Rescue.Step == install.StepLoadImage && cp.Rescue.Started
	}
	d.untilStopped()
	if d.srv.System() != installtest.SystemRescue {
		d.t.Fatalf("the server runs %s", d.srv.System())
	}
}

// expectNotSaidWaiting checks that the host does not say of a lost operation, once its
// cleanup began, that the server waits in the rescue system, nor that nothing ran from
// its disks.
func (d *rescueHost) expectNotSaidWaiting() {
	d.t.Helper()
	h := d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool {
		rec, _, err := lostWay(h.Status.LastOperation)
		return err == nil && rec.Lost != nil
	})
	if w := h.Status.Waiting; w != nil && (w.State != v1alpha1.WaitingNotThere || w.Clean != nil) {
		d.t.Errorf("nobody knows what the server runs, and the host says %+v", w)
	}
}

// expectInstallLost has the database lose what came after a state of an install,
// and checks how that ends.
func (d *rescueHost) expectInstallLost(states *lostStates, at int) {
	d.t.Helper()
	t := d.t
	// (an installer that was started runs to its end, whoever leads)
	d.awaitShutdown()
	d.awaitBoot()
	n, installs := len(d.sent(0)), d.srv.Count("install")
	op, rec, armed := states.hosts[at].Status.LastOperation, &installRecord{}, d.srv.Armed()
	if op != nil {
		var err error
		if rec, err = readInstallRecord(op.Checkpoint); err != nil {
			t.Fatal(err)
		}
	}
	id, was := d.host().Status.LastOperation.ID, states.hosts[0].Status.Waiting
	d.lose(states, at)
	if !rec.verified() {
		d.expectNotSaidWaiting()
	}
	h := d.run("")
	op = h.Status.LastOperation
	t.Logf("%s; %+v; the server runs %s", op.Message, h.Status.Waiting, d.srv.System())
	if sent := d.sent(n); len(sent) > 0 || d.srv.Count("install") > max(installs, 1) {
		t.Errorf("after the loss the provider was asked for %q; %d installs began", sent, d.srv.Count("install"))
	}
	if rec.verified() {
		if op.State != v1alpha1.OperationSucceeded {
			t.Errorf("ended %s: %s", op.State, op.Message)
		}
		return
	}
	stays, end := was != nil && d.inPinned(was), "until then the host stays held"
	if stays {
		end = "the server still waits in the rescue system, and nothing was written to its disks"
	}
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "interrupted: the database lost its last changes at ") || !strings.Contains(op.Message, end) {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	d.expectArmTold(&rec.rescueRecord, armed, op.Message)
	kept := d.s.hostDisks(t, d.key)
	if stays {
		d.expectWaitsOn(h, was)
		d.expectNotHeld(h)
		if d.holds() || len(h.Status.Installs) > 0 || kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
			t.Errorf("its disks are held: %v; the installs are %+v, the decision is %+v, written was %+v", d.holds(), h.Status.Installs, kept.Spec.Decision, kept.Status.Written)
		}
		return
	}
	if !holdsFor(h, id) || !v1alpha1.HalfWritten(h) {
		t.Errorf("the hold is %+v, the installs are %+v", h.Spec.Hold, h.Status.Installs)
	}
	if in := v1alpha1.SystemInstall(h); in == nil || in.OperationID != id {
		t.Errorf("nobody knows what the server runs, and the installs are %+v", h.Status.Installs)
	}
	off := d.srv.System() == installtest.SystemOff
	if off != (h.Status.Power == v1alpha1.PowerOff) || off && !strings.Contains(op.Message, "the server is off") {
		t.Errorf("the server runs %s, the host's power is %s: %s", d.srv.System(), h.Status.Power, op.Message)
	}
	// (the next install that keeps the data goes on where this one is known to have
	// begun to write)
	goesOn := rec.keeps() && rec.mayHaveWritten()
	if sys, w := d.srv.System(), h.Status.Waiting; (inMemory(sys) && !goesOn) != (w != nil && w.Runs == v1alpha1.WaitingRunsRescue) || w != nil && (w.Clean != nil || w.ReadyAt != nil && !goesOn || v1alpha1.WaitsInRescue(h)) {
		t.Errorf("the server runs %s, and status.waiting says %+v", sys, w)
	}
	d.expectTruth(h)
	if hostdisks.KeptForOwn(kept.Spec.Decision) {
		if h.Status.Disks == nil || !h.Status.Disks.Gate {
			t.Error("a release would have the server free for others, with its data")
		}
		return
	}
	// a release takes the hold, and not that the installer may have written
	if w := kept.Status.Written; w == nil || w.OperationID != id {
		t.Errorf("written is %+v", w)
	}
	looked, ok := hostdisks.Decode(kept.Status.Survey)
	if !ok || looked.Word() != umpdisks.Blank {
		return
	}
	d.ask(v1alpha1.ActionRelease, nil)
	h = d.run("")
	expectFree(t, h, metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, hostdisks.WrittenSince, v1alpha1.DecisionNone)
	if h.Spec.Hold != nil || h.Status.Disks.Word != v1alpha1.DisksNotLooked {
		t.Errorf("released: the hold is %+v, the disks are %+v", h.Spec.Hold, h.Status.Disks)
	}
}

// TestLostInstallMarks: an install that is lost before it did anything to a server,
// which waits on, gives back what an earlier one marked: what that one wrote to, and
// its mark on the decision. The disks count as half-written by it.
func TestLostInstallMarks(t *testing.T) {
	s := needSuite(t)
	for _, decided := range []bool{true, false} {
		t.Run(fmt.Sprintf("decided %v", decided), func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, eraseWish, blankSurvey(installtest.DefaultSurvey()))
			at := metav1.NewTime(d.clock.Now().Add(-time.Hour).Truncate(time.Second))
			d.setStatus(func(h *v1alpha1.MeshiHost) {
				h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "op-0", Profile: installProfile, ProfileSource: v1alpha1.ProfilePublished, Hostname: "web-01", Way: umpdisks.WayErase, StartedAt: &at, State: v1alpha1.InstallFailed}}
			})
			d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
				if k.Spec.Decision.UsedBy = "op-0"; !decided {
					k.Spec.Decision, decision = nil, nil
				}
			})
			marked := d.s.hostDisks(t, d.key)
			marked.Status.Written = &v1alpha1.DisksWritten{OperationID: "op-0", At: at, Disks: []v1alpha1.WrittenDisk{{Key: "d1", Size: 512, Use: "system"}}}
			if err := d.s.c.Status().Update(context.Background(), marked); err != nil {
				t.Fatal(err)
			}
			d.once()
			d.install(decision)
			states := d.keepStates()
			d.stopsAtJump()
			d.lose(states, 0)
			d.run(v1alpha1.StepBootBack)
			if w := d.s.hostDisks(t, d.key).Status.Written; w == nil || w.OperationID == "op-0" {
				t.Errorf("while nobody knows what the install did, written is %+v", w)
			}
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the disks may be half-written since an earlier install") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			kept := d.s.hostDisks(t, d.key)
			if !reflect.DeepEqual(kept.Status.Written, marked.Status.Written) || decided && kept.Spec.Decision.UsedBy != "op-0" {
				t.Errorf("the decision is %+v, written is %+v", kept.Spec.Decision, kept.Status.Written)
			}
		})
	}
}

// TestLostInstallHalfWritten: the same of an install on disks that one before it left
// half-written. It had armed the rescue system, and may have sent the reset: the
// server gets the time to start there, and not from those disks. The next install with
// that decision goes on over what the first one wrote.
func TestLostInstallHalfWritten(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision, _ := s.halfWritten(t, typ)
			arms := d.srv.Count("arm")
			d.install(decision)
			states := d.keepStates()
			d.stopped, d.stopEffect = false, fmt.Sprintf("arm %d", arms+1)
			d.untilStopped()
			d.lose(states, len(states.hosts)-1)
			lost := d.clock.Now()
			d.run(v1alpha1.StepBootBack)
			if after := d.clock.Now().Sub(lost); after < backLimit || d.srv.Armed() {
				t.Errorf("after %s the rescue system is armed: %v", after, d.srv.Armed())
			}
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "until then the host stays held") || !v1alpha1.HalfWritten(h) {
				t.Errorf("ended %s: %s; the hold is %+v", op.State, op.Message, h.Spec.Hold)
			}
			d.stopped, d.stopEffect = false, ""
			d.srv.PowerOff()
			d.clock.Add(time.Minute)
			d.install(decision)
			d.askedNow()
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Errorf("installed again with the same decision: %s: %s", op.State, op.Message)
			}
		})
	}
}

// TestLostInstallOff: a server that is off after such an install stays off, as its
// disks may be half-written, unless the system on them has answered since.
func TestLostInstallOff(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, answers := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, answered %v", typ, answers), func(t *testing.T) {
				t.Parallel()
				d := s.installHost(t, rescueSetup{typ: typ})
				d.keepSurvey()
				d.install(d.decideInstall(eraseWish))
				states := d.keepStates()
				d.stopEffect = "arm 1" // the old system runs
				d.untilStopped()
				if !answers {
					d.srv.PowerOff()
				}
				d.lose(states, len(states.hosts)-1)
				want, left, runs := []string(nil), "the server is off, and meshi did not start it", installtest.SystemOff
				if answers {
					d.until("the answer", func(h *v1alpha1.MeshiHost) bool {
						rec, err := readInstallRecord(h.Status.LastOperation.Checkpoint)
						return err == nil && rec.rescueRecord.Lost != nil && rec.rescueRecord.Lost.Ran
					})
					d.srv.PowerOff()
					want, left, runs = []string{"start: off"}, "the server went off, and its own system runs again", installtest.SystemRunning
				}
				h := d.run("")
				d.awaitBoot()
				if sent := d.sent(0); !slices.Equal(sent, want) || d.srv.System() != runs {
					t.Errorf("the provider was asked for %q, want %q; the server runs %s, want %s", sent, want, d.srv.System(), runs)
				}
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, left) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if h.Spec.Hold == nil || !v1alpha1.HalfWritten(h) {
					t.Errorf("the hold is %+v, the installs are %+v", h.Spec.Hold, h.Status.Installs)
				}
			})
		}
	}
}
