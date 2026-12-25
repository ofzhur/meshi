// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of what the host says of the system that runs on a server which is
// not in the rescue system that it was left in (status.waiting.runs), and of
// what an operation does with a server of which nobody knows that.

// ownKeyUnknown is a host whose own system meshi never logged in to.
func ownKeyUnknown(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" }

// forgetsOwn is that of a host whose server was moved as well: its own system
// showed no host key either before it was shut down for that.
func forgetsOwn(h *v1alpha1.MeshiHost) {
	ownKeyUnknown(h)
	h.Status.Waiting.OwnKeys = nil
}

// check has the server looked at again, and returns the host then.
func (d *rescueHost) check(action string) *v1alpha1.MeshiHost {
	d.t.Helper()
	d.ask(action, nil)
	h := d.run("")
	d.clock.Add(time.Second)
	return h
}

// behindFirewall has the server's own system answer nothing.
func (d *rescueHost) behindFirewall() {
	d.t.Helper()
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if d.srv.System() == installtest.SystemRunning {
				return nil, dialError(network, syscall.ETIMEDOUT)
			}
			return way(ctx, network, addr)
		}
	})
}

// firstDialFails has the next connection to the server time out, and counts all.
func (d *rescueHost) firstDialFails() *atomic.Int32 {
	d.t.Helper()
	var n atomic.Int32
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if n.Add(1) == 1 {
				return nil, dialError(network, syscall.ETIMEDOUT)
			}
			return way(ctx, network, addr)
		}
	})
	return &n
}

// TestWaitingLoginRefused: a move ends in a rescue system that shows its host key
// and refuses the account's key. Where the ISP does not say which key that system
// has, nobody knows that this is it: the host says so, before and after a look,
// no login takes it for the server's own system, and the next operation that
// fails does not start the old system.
func TestWaitingLoginRefused(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, known := range []bool{true, false} {
			for _, action := range []string{"", v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
				t.Run(fmt.Sprintf("%s, own key known %t, then %s", typ, known, nonEmpty(action, "nothing")), func(t *testing.T) {
					t.Parallel()
					setup := rescueSetup{typ: typ}
					if !known {
						setup.host = ownKeyUnknown
					}
					d := s.rescueHost(t, setup)
					d.letIn()
					d.readable()
					before := d.waiting()
					h := d.lockedOut(v1alpha1.ThenWait)
					runs, says := v1alpha1.WaitingRunsRescue, refusedText
					if typ == cloudType {
						runs, says = v1alpha1.WaitingRunsUnknown, unaskedText
						d.expectUnknown(h, "failed, and it runs a system that meshi does not know: look at it, and check again")
					} else {
						d.expectLeft(h, installtest.SystemRescue, before.Status.Waiting)
					}
					if action != "" {
						effects, was := d.srv.Effects(), h
						for range 2 {
							h = d.check(action)
							op, w := h.Status.LastOperation, h.Status.Waiting
							if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server was left in the rescue system, and ") || !strings.Contains(op.Message, says) {
								t.Errorf("the look ended %s: %s", op.State, op.Message)
							}
							if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonLoginRefused); err != nil {
								t.Error(err)
							}
							if w.State != v1alpha1.WaitingNotThere || w.Runs != runs || w.Message != says || !w.Since.Equal(&was.Status.Waiting.Since) {
								t.Errorf("after a look the host says %+v", w)
							}
							if typ == cloudType && (w.By != "admin" || w.OperationID != was.Status.Waiting.OperationID) {
								t.Errorf("after a look the host names %q, %q", w.By, w.OperationID)
							}
							if got := h.Status.Inspection.HostKey; got != before.Status.Inspection.HostKey {
								t.Errorf("the host key %q is recorded", got)
							}
						}
						if got := d.srv.Effects(); !slices.Equal(got, effects) || len(waitingHistory(h)) != len(waitingHistory(was)) {
							t.Errorf("the server saw %q, before %q; history %q", got, effects, waitingHistory(h))
						}
					}
					w := h.Status.Waiting
					d.expectLeft(d.failsToMove(v1alpha1.ThenWait), installtest.SystemRescue, w)
				})
			}
		}
	}
}

// TestWaitingResetLost: nobody could log in to the rescue system that a move
// started. It ignores the request to shut down, and the reset of the next
// operation, which a person allowed, does nothing. What answers is the
// system from before that reset, and no proof that the server's own one runs: the
// host does not say so, and one more failure does not start the old system.
func TestWaitingResetLost(t *testing.T) {
	s := needSuite(t)
	for way, lose := range map[string]func(*rescueHost){
		"the ISP does nothing": func(d *rescueHost) { d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true }) },
		"meshi stops before it goes out": func(d *rescueHost) {
			d.stopped, d.stopRecord = false, func(cp *rescueAcquisition) bool {
				return cp.Rescue != nil && cp.Rescue.Phase == install.PhaseReset && cp.Rescue.Started
			}
		},
	} {
		for what, again := range map[string]func(*rescueHost){
			"a move":     func(d *rescueHost) { d.ignoreButton(true); d.moveHard(v1alpha1.ThenBack, true) },
			"an install": func(d *rescueHost) { d.installAgain() },
		} {
			for _, typ := range bothTypes {
				for _, known := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s, own key known %t, %s, and %s", typ, known, what, way), func(t *testing.T) {
						t.Parallel()
						d, _ := s.waitingInstallHost(t, typ, eraseWish, nil)
						if !known {
							d.setStatus(ownKeyUnknown)
						}
						before := d.lockedOut(v1alpha1.ThenWait).Status.Waiting
						lose(d)
						again(d)
						h := d.run("")
						stopped := d.stopped
						d.stopRecord = nil
						d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
						d.ignoreButton(false)
						op, w := h.Status.LastOperation, h.Status.Waiting
						if stopped != (way != "the ISP does nothing") {
							t.Errorf("meshi stopped: %t", stopped)
						}
						if op.State != v1alpha1.OperationFailed || strings.Contains(op.Message, startedOwn) || strings.Contains(op.Message, "own system") {
							t.Errorf("ended %s: %s", op.State, op.Message)
						}
						d.expectServer(installtest.SystemRescue)
						d.expectTruth(h)
						if w.State != v1alpha1.WaitingNotThere || w.Runs != before.Runs || w.HostKey != before.HostKey || strings.Contains(w.Message, "own system") {
							t.Errorf("the host says %+v, before %+v", w, before)
						}
						d.clock.Add(time.Minute)
						d.expectLeft(d.failsToMove(v1alpha1.ThenBack), installtest.SystemRescue, w)
					})
				}
			}
		}
	}
}

// TestWaitingAsked: after a move at whose end nothing answered, a look asks the
// system that answers by then what it runs from. Only that it runs from a disk, or
// a host key of the server's own system, says that this is no rescue system. As
// long as nobody could ask it, the host says that nobody knows, and why.
func TestWaitingAsked(t *testing.T) {
	s := needSuite(t)
	const (
		rescue  = v1alpha1.WaitingRunsRescue
		unknown = v1alpha1.WaitingRunsUnknown
	)
	for _, tc := range []struct {
		name string
		// setup is of the host, meanwhile what happened since nothing answered.
		setup     rescueSetup
		meanwhile func(*rescueHost)
		runs      v1alpha1.WaitingRuns
		says      string
		// system is what runs there, left what does after one more move fails.
		system, left string
	}{
		{"from memory", rescueSetup{}, nil, rescue, leftThereText, installtest.SystemRescue, installtest.SystemRescue},
		{"it does not say", rescueSetup{}, func(d *rescueHost) {
			d.srv.Configure(func(o *installtest.Options) { o.RescueRoot = installtest.RootUnknown })
		}, unknown, unsureText, installtest.SystemRescue, installtest.SystemRescue},
		{"the account has no key any more", rescueSetup{}, func(d *rescueHost) {
			if err := d.s.c.Delete(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: "rescue-ssh"}}); err != nil {
				d.t.Fatal(err)
			}
		}, unknown, "it runs a system that meshi does not know, and meshi cannot log in there: secret rescue-ssh is not there: look at it, and check again", installtest.SystemRescue, ""},
		{"from a disk", rescueSetup{}, func(d *rescueHost) { d.restarts(); d.letIn() }, "", strangerText, installtest.SystemRunning, installtest.SystemRunning},
		{"from a disk, for another user", rescueSetup{account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.User = "admin" }}, func(d *rescueHost) {
			d.restarts()
			key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
			if err != nil {
				d.t.Fatal(err)
			}
			d.srv.Allow(installtest.SystemRunning, "admin", key)
		}, "", strangerText, installtest.SystemRunning, installtest.SystemRunning},
		{"its own system, which refuses the key", rescueSetup{}, (*rescueHost).restarts, unknown, unaskedText, installtest.SystemRunning, installtest.SystemRescue},
		{"its own key", rescueSetup{}, func(d *rescueHost) {
			d.restarts()
			d.letIn()
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = d.runningKey() })
		}, "", ownRunsText, installtest.SystemRunning, installtest.SystemRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.setup.typ, tc.setup.host = cloudType, ownKeyUnknown
			d := s.rescueHost(t, tc.setup)
			d.readable()
			d.waiting()
			d.forgetOwnKeys()
			d.leaveUnseen()
			d.srv.Cut(0)
			if tc.meanwhile != nil {
				tc.meanwhile(d)
			}
			before := d.host()
			h := d.check(v1alpha1.ActionInspect)
			op, w := h.Status.LastOperation, h.Status.Waiting
			d.expectServer(tc.system)
			d.expectTruth(h)
			if w.State != v1alpha1.WaitingNotThere || w.Runs != tc.runs || w.Message != tc.says {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
			if in := h.Status.Inspection.HostKey; (in != "") != (tc.runs == "") {
				t.Errorf("the recorded host key is %q", in)
			}
			if want := map[bool]v1alpha1.OperationState{true: v1alpha1.OperationFailed, false: v1alpha1.OperationSucceeded}[tc.runs == unknown]; op.State != want {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			// what ends it is new, and an entry of the history says it
			if n := len(waitingHistory(h)) - len(waitingHistory(before)); (n == 1) != (tc.runs == "") || w.Since.Equal(&before.Status.Waiting.Since) != (n == 0) {
				t.Errorf("history %q, before %q; since %s", waitingHistory(h), waitingHistory(before), w.Since)
			}
			if tc.left == "" {
				return
			}
			d.srv.Configure(func(o *installtest.Options) { o.RescueRoot = installtest.RootInMemory })
			d.failsToMove(v1alpha1.ThenBack)
			d.expectServer(tc.left)
		})
	}
}

// restartsIt are the requests that start a server which waits from its disks, and
// what the host says once nothing answered in the rescue system any more. open
// says that nobody has seen that it did.
var restartsIt = map[string]struct {
	before func(*rescueHost)
	action string
	open   bool
	says   string
}{
	"reboot": {nil, v1alpha1.ActionReboot, true, "admin asked to reboot it, and nothing answers in the rescue system any more"},
	"reset":  {nil, v1alpha1.ActionReset, true, "admin asked to reset it, and nothing answers in the rescue system any more"},
	"power on": {func(d *rescueHost) { d.offAndSilent() }, v1alpha1.ActionPowerOn, true,
		"admin asked to switch it on, and nothing answers in the rescue system any more"},
	"power on, off at the ISP": {func(d *rescueHost) {
		d.offAndSilent()
		d.listedOff()
	}, v1alpha1.ActionPowerOn, false, "admin switched it on: it starts from its disks"},
	"power on, off at the ISP before a look": {func(d *rescueHost) {
		d.srv.PowerOff()
		d.listedOff()
	}, v1alpha1.ActionPowerOn, false, "admin switched it on: it starts from its disks"},
}

// offAndSilent switches the server off at its provider, and has the loop see
// that it does not answer.
func (d *rescueHost) offAndSilent() {
	d.t.Helper()
	d.srv.PowerOff()
	l := d.loop()
	for range waitingTries {
		l.due(d.t)
		d.clock.Add(waitingAgain)
	}
	if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNoAnswer {
		d.t.Fatalf("the host says %+v", w)
	}
}

// listedOff has the account's listing say that the server is off.
func (d *rescueHost) listedOff() {
	d.t.Helper()
	d.setStatus(func(h *v1alpha1.MeshiHost) { notePower(h, provider.PowerOff) })
}

// TestWaitingTakenBack: somebody takes a server that waited back into use, and its
// own system does not answer meshi. It does not count as one that waits: an
// operation that fails starts it from its disks. A look that finds nothing once a
// restart is over ends what the host says of it, and one before that does not.
func TestWaitingTakenBack(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for name, tc := range restartsIt {
			for _, looks := range []string{"", v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
				t.Run(fmt.Sprintf("%s, %s, then %s", typ, name, nonEmpty(looks, "nothing")), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.waiting()
					d.behindFirewall()
					if tc.before != nil {
						tc.before(d)
					}
					req := d.ask(tc.action, nil)
					h := d.run("")
					d.expectServer(installtest.SystemRunning)
					w := h.Status.Waiting
					if (w.Runs == v1alpha1.WaitingRunsLeaving) != tc.open || !tc.open && (w.Runs != "" || w.Message != tc.says) || w.OperationID != req.ID {
						t.Fatalf("ended %s: %s; the host says %+v", h.Status.LastOperation.State, h.Status.LastOperation.Message, w)
					}
					drain(d.events)
					look := func(runs v1alpha1.WaitingRuns, says string) {
						t.Helper()
						h := d.check(looks)
						now := h.Status.Waiting
						if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || strings.Contains(op.Message, "check again") {
							t.Errorf("the look ended %s: %s", op.State, op.Message)
						}
						if now.State != v1alpha1.WaitingNotThere || now.Runs != runs || now.Message != says || now.By != "admin" || now.OperationID != req.ID || !now.Since.Equal(&w.Since) {
							t.Errorf("the host says %+v, before %+v", now, w)
						}
						if got, want := waitingHistory(h), waitingHistory(d.host()); !slices.Equal(got, want) || slices.ContainsFunc(drain(d.events), func(e string) bool { return strings.Contains(e, EventLeftRescue) }) {
							t.Errorf("history %q", got)
						}
					}
					if looks != "" {
						d.clock.Add(time.Minute)
						look(w.Runs, w.Message)
						d.clock.Add(backLimit)
						look("", tc.says)
						d.clock.Add(24 * 14 * time.Hour)
						look("", tc.says)
					}
					resets := d.srv.Count("reset")
					h = d.failsToMove(v1alpha1.ThenBack)
					d.expectServer(installtest.SystemRunning)
					if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || d.srv.Count("reset") != resets+2 {
						t.Errorf("ended %s: %s; the server saw %q", op.State, op.Message, d.srv.Effects())
					}
				})
			}
		}
	}
}

// TestWaitingCheckedEarly: somebody asks for a restart, and checks while the
// rescue system has not gone down yet. The host does not say that the server waits
// there after all, and goes on saying who asked for what: once the restart took
// effect, an operation that fails starts the server from its disks.
func TestWaitingCheckedEarly(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for action, asked := range map[string]string{v1alpha1.ActionReboot: "admin asked to reboot it", v1alpha1.ActionReset: "admin asked to reset it"} {
			for _, ready := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, ready %t", typ, action, ready), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.readable()
					d.waiting()
					if !ready {
						d.failsToMove(v1alpha1.ThenWait)
					}
					d.behindFirewall()
					d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
					req := d.ask(action, nil)
					w := d.run("").Status.Waiting
					d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
					hist := waitingHistory(d.host())
					expect := func(h *v1alpha1.MeshiHost, runs v1alpha1.WaitingRuns, says string) {
						t.Helper()
						now := h.Status.Waiting
						if now.State != v1alpha1.WaitingNotThere || now.Runs != runs || now.Message != says || now.By != "admin" || now.OperationID != req.ID || !now.Since.Equal(&w.Since) || !slices.Equal(waitingHistory(h), hist) {
							t.Errorf("the host says %+v, before %+v; history %q", now, w, waitingHistory(h))
						}
					}
					for _, after := range []time.Duration{3 * time.Second, backLimit - 10*time.Second} {
						d.clock.Add(after)
						h := d.check(v1alpha1.ActionInspect)
						if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, " in the rescue system: ") {
							t.Errorf("the look ended %s: %s", op.State, op.Message)
						}
						expect(h, v1alpha1.WaitingRunsLeaving, asked+", and the rescue system still answers there: check again in 5 minutes")
					}
					d.restarts()
					d.clock.Add(time.Minute)
					expect(d.check(v1alpha1.ActionInspect), "", asked+", and nothing answers in the rescue system any more")
					d.failsToMove(v1alpha1.ThenBack)
					d.expectServer(installtest.SystemRunning)
				})
			}
		}
	}
}

// TestWaitingTakenBackMoved: a server whose restart nobody saw is moved once more,
// and started from its disks: the host says that, and nothing is open any more.
func TestWaitingTakenBackMoved(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	d.waiting()
	d.behindFirewall()
	d.ask(v1alpha1.ActionReboot, nil)
	d.run("")
	req := d.move(v1alpha1.ThenBack)
	h := d.run("")
	if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingNotThere || w.Runs != "" ||
		w.Message != "admin started it from its disks" || w.OperationID != req.ID || !w.Since.Time.Equal(op.FinishedAt.Time) {
		t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
	}
	d.expectServer(installtest.SystemRunning)
	d.expectTruth(h)
}

// TestWaitingBackUnseen: somebody has a server that waits started from its disks
// (then=back), and nothing answers after the reset back. That is what was asked
// for: the host does not count it as one that is in the rescue system still, and
// the next operation that fails starts it from its disks.
func TestWaitingBackUnseen(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.waiting()
			d.move(v1alpha1.ThenBack)
			d.stopEffect, d.atEffect = fmt.Sprintf("reset %d", d.srv.Count("reset")+2), func() { d.srv.Cut(24 * time.Hour) }
			d.run(v1alpha1.StepBootBack)
			back := d.host()
			d.until("the reset back", func(*v1alpha1.MeshiHost) bool { return d.stopped })
			d.removeRequest()
			h := d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsLeaving || w.By != "admin" || w.OperationID != op.ID ||
				!strings.HasSuffix(w.Message, "was cancelled, and nothing answers there: look at it at its provider, and check again") || w.Since.Before(&back.Status.Waiting.Since) {
				t.Fatalf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
			d.clock.Add(backLimit)
			h = d.check(v1alpha1.ActionInspect)
			if now := h.Status.Waiting; now.Runs != w.Runs || now.Message != w.Message || !now.Since.Equal(&w.Since) {
				t.Errorf("the host says %+v, before %+v", now, w)
			}
			d.srv.Cut(0)
			d.failsToMove(v1alpha1.ThenBack)
			d.expectServer(installtest.SystemRunning)
		})
	}
}

// TestWaitingFirstDialFails: the look that an inspection begins with loses its
// one connection, and the next one would go through. The server may be in the
// rescue system, and meshi knows no host key of its own system: it does not log
// in to whatever answers, and records no host key. A server that somebody
// restarted is logged in to as ever; what runs from memory there, or cannot tell,
// is not taken for its own system.
func TestWaitingFirstDialFails(t *testing.T) {
	s := needSuite(t)
	ignored := func(d *rescueHost) {
		d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
		d.ask(v1alpha1.ActionReboot, nil)
		d.run("")
		d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
	}
	const silent = "the server was left in the rescue system, and nothing answered there: check again"
	for _, tc := range []struct {
		name  string
		leave func(*rescueHost)
		// known says that a host key of the server's own system is recorded.
		known bool
		// output is what the system that answers says of itself.
		output string
		// says ends or begins the message; ok says that the look goes through.
		says string
		ok   bool
		// runs is what the host says then, "same" for what it said, and system
		// what the server runs.
		runs, system string
	}{
		{name: "ready", leave: func(*rescueHost) {}, says: silent, runs: "same"},
		{name: "left there", leave: func(d *rescueHost) { d.failsToMove(v1alpha1.ThenWait) }, says: silent, runs: "same"},
		{name: "nothing answered", leave: func(d *rescueHost) { d.leaveUnseen(); d.srv.Cut(0) }, says: silent, runs: "same"},
		{name: "the login refused", leave: func(d *rescueHost) { d.lockedOut(v1alpha1.ThenWait) }, says: silent, runs: "same"},
		{name: "ready, and its own key is known", leave: func(*rescueHost) {}, known: true, says: "the SSH host key differs from the recorded one", runs: "same"},
		{name: "nothing answered, and its own key is known", leave: func(d *rescueHost) { d.leaveUnseen(); d.srv.Cut(0) }, known: true, says: "the SSH host key differs from the recorded one", runs: "same"},
		{name: "restarted at its provider, and its own key is known", leave: (*rescueHost).restarts, known: true, output: inspecttest.AcquireCloudDisk, ok: true, says: "inspected: ", runs: "", system: installtest.SystemRunning},
		{name: "rebooted", leave: func(d *rescueHost) {
			d.ask(v1alpha1.ActionReboot, nil)
			d.run("")
			d.expectServer(installtest.SystemRunning)
		}, output: inspecttest.AcquireCloudDisk, ok: true, says: "inspected: ", runs: "", system: installtest.SystemRunning},
		{name: "a reboot ignored", leave: ignored, output: inspecttest.AcquireCloudRescue, ok: true, says: keepsNoKey, runs: "same"},
		{name: "a reboot ignored, and the system cannot tell", leave: ignored, output: inspecttest.AcquireCloudUnsure, ok: true, says: leftUnsureNote, runs: "same"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			setup := rescueSetup{typ: cloudType}
			if !tc.known {
				setup.host = ownKeyUnknown
			}
			d := s.rescueHost(t, setup)
			d.letIn()
			d.readable()
			d.waiting()
			tc.leave(d)
			before := d.host()
			dials := d.firstDialFails()
			output := d.output
			if tc.output != "" {
				d.output = tc.output
			}
			// (long after any restart: silence would mean something)
			d.clock.Add(backLimit)
			h := d.check(v1alpha1.ActionInspect)
			op, w, was := h.Status.LastOperation, h.Status.Waiting, before.Status.Waiting
			if (op.State == v1alpha1.OperationSucceeded) != tc.ok || !strings.Contains(op.Message, tc.says) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if tc.says == silent && dials.Load() != 1 {
				t.Errorf("%d connections", dials.Load())
			}
			d.expectServer(nonEmpty(tc.system, installtest.SystemRescue))
			d.expectTruth(h)
			key := before.Status.Inspection.HostKey
			if tc.runs == "same" {
				if w.State != was.State || w.Runs != was.Runs || w.Message != was.Message || !w.Since.Equal(&was.Since) {
					t.Errorf("the host says %+v, before %+v", w, was)
				}
			} else {
				key = d.runningKey()
				if w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Message != ownRunsText {
					t.Errorf("the host says %+v", w)
				}
			}
			if in := h.Status.Inspection; in.HostKey != key || in.LoginHostKey != "" {
				t.Errorf("the recorded host keys are %+v, want %q", in, key)
			}
			// the server's own system is read as ever, and gives its key
			d.output = output
			if d.srv.System() != installtest.SystemRunning {
				d.restarts()
			}
			for range 2 {
				h = d.check(v1alpha1.ActionInspect)
			}
			if tc.name == "the login refused" {
				return // (the fresh rescue system's key is not known: its own system lets meshi in)
			}
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Status.Waiting.Runs != "" || h.Status.Inspection.HostKey != d.runningKey() {
				t.Errorf("its own system: %s: %s; the host says %+v", op.State, op.Message, h.Status.Waiting)
			}
		})
	}
}

// TestInstallKeepUnknown: an install that keeps the data asks the server itself
// where nobody knows which system it runs. It goes on with the system on the
// disks; what runs from memory, or lets nobody in, ends it before anything
// restarts.
func TestInstallKeepUnknown(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// meanwhile is what happened since nothing answered after a move, at the
		// step that the install is at; "" before it begins.
		at        string
		meanwhile func(*rescueHost)
		refused   bool
		says      string
		runs      v1alpha1.WaitingRuns
		ends      string
	}{
		{"it is in the rescue system", "", func(d *rescueHost) { d.srv.Cut(0) }, false, "node-1 is still in the rescue system, and an install that keeps the data starts from the system on its disks: start it from its disks first", v1alpha1.WaitingRunsRescue, leftThereText},
		{"it runs a system that refuses the login", "", func(d *rescueHost) { d.srv.Cut(0) }, true, "node-1 lets nobody in, so it cannot be shut down cleanly", v1alpha1.WaitingRunsUnknown, unaskedText},
		{"it answers late, in the rescue system", v1alpha1.StepLook, func(d *rescueHost) { d.srv.Cut(0) }, false, "Nothing was written and node-1 was not restarted. It runs from memory, as a rescue system does, and an install that keeps the data starts from the system on its disks: start it from its disks first", v1alpha1.WaitingRunsUnknown, ""},
		{"it answers nothing", "", nil, false, "node-1 lets nobody in, so it cannot be shut down cleanly", v1alpha1.WaitingRunsUnknown, ""},
		{"its own system runs", "", func(d *rescueHost) {
			d.srv.Cut(0)
			d.restarts()
		}, false, "", "", "admin installed " + installProfile + " on it"},
		{"its own system runs, and answers late", v1alpha1.StepLook, func(d *rescueHost) { d.srv.Cut(0) }, false, "", "", "admin installed " + installProfile + " on it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := s.waitingInstallHost(t, cloudType, umpdisks.Wish{Way: umpdisks.WayKeep}, installtest.LVMSurvey())
			d.setStatus(ownKeyUnknown)
			if tc.refused {
				d.lockedOut(v1alpha1.ThenWait)
			} else {
				d.leaveUnseen()
			}
			d.srv.Configure(func(o *installtest.Options) {
				before := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					switch {
					case c.System != installtest.SystemRescue:
					case strings.HasPrefix(c.Line, umpdisks.Command):
						return 0, false
					case c.Line == inspect.Command:
						_, _ = io.Copy(io.Discard, c.Stdin)
						_, _ = io.WriteString(c.Stdout, inspecttest.AcquireCloudRescue)
						return 0, true
					}
					return before(c)
				}
			})
			if tc.at == "" && tc.meanwhile != nil {
				tc.meanwhile(d)
			} else if tc.says == "" {
				d.restarts()
			}
			before, effects := d.srv.Disks(), d.srv.Effects()
			d.action = v1alpha1.ActionInstall
			d.keepSurvey()
			d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayKeep}))
			if tc.at != "" {
				d.run(tc.at)
				if w := d.host().Status.Waiting; w.Runs != v1alpha1.WaitingRunsUnknown {
					t.Fatalf("after the check the host says %+v", w)
				}
				tc.meanwhile(d)
				effects = d.srv.Effects()
			}
			h := d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if w.State != v1alpha1.WaitingNotThere || w.Runs != tc.runs || tc.ends != "" && w.Message != tc.ends {
				t.Errorf("the host says %+v", w)
			}
			d.expectDataKept(before)
			if tc.says == "" {
				if op.State != v1alpha1.OperationSucceeded {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				return
			}
			if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.says) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if got := d.srv.Effects(); !slices.Equal(got, effects) {
				t.Errorf("the server saw %q, before %q", got, effects)
			}
			d.expectNotHeld(h)
		})
	}
}

// TestWaitingLookWords: what each thing that a look can find makes of what the
// host said before, whoever took the server out.
func TestWaitingLookWords(t *testing.T) {
	const rescue, unknown, leaving = v1alpha1.WaitingRunsRescue, v1alpha1.WaitingRunsUnknown, v1alpha1.WaitingRunsLeaving
	const never = -time.Minute
	const said, leftOff = "as it was said before", "a move failed, and " + leftOffThere
	const stillAnswers = "bob asked to reboot it, and the rescue system still answers there: check again in 5 minutes"
	const move, install = v1alpha1.ActionAcquireRescue, v1alpha1.ActionInstall
	for _, tc := range []struct {
		name string
		was  v1alpha1.WaitingRuns
		// action is what somebody asked for, "" for a reboot; a move or an install
		// failed, unless went says that it did not.
		action string
		went   bool
		found  waitingFound
		why    string
		// after is how long after the host said it the look is.
		after time.Duration
		// gone says that the history does not hold the operation any more.
		gone bool
		runs v1alpha1.WaitingRuns
		says string
		by   string
		// entry says that the look is one for the history.
		entry bool
		// wentOff says that the server went off in the rescue system before; clean,
		// that the host says still how its own system shut down for the move.
		wentOff, clean bool
		// off says that the host said that the server is off.
		off bool
	}{
		{name: "a reboot, too early for silence", was: leaving, found: foundSilent, after: backLimit - time.Second, runs: leaving, says: said, by: "user:bob"},
		{name: "a reboot, and silence", was: leaving, found: foundSilent, after: backLimit, says: "bob asked to reboot it, and nothing answers in the rescue system any more", by: "user:bob"},
		{name: "a reboot long ago, and silence", was: leaving, found: foundSilent, after: backLimit, gone: true, runs: leaving, says: said, by: "user:bob"},
		{name: "a reboot, and it is off", was: leaving, found: foundOther, why: wasOffText, says: wasOffText, by: "user:bob"},
		{name: "a reboot, and its own system", was: leaving, found: foundOther, why: ownRunsText, says: ownRunsText, by: "user:bob"},
		{name: "a reboot, and no look", was: leaving, found: foundNothing, after: time.Hour, runs: leaving, says: said, by: "user:bob"},
		{name: "a reboot, too early for the rescue system", was: leaving, found: foundThere, after: backLimit - time.Second, runs: leaving, says: stillAnswers, by: "user:bob"},
		{name: "switched on, and the rescue system: it was on", was: leaving, action: v1alpha1.ActionPowerOn, found: foundThere, after: time.Second, runs: rescue, says: leftThereText},
		{name: "a reboot, too early for one that lets nobody in", was: leaving, found: foundLocked, why: refusedText, after: backLimit - time.Second, runs: leaving, says: stillAnswers, by: "user:bob"},
		{name: "a reboot that did nothing", was: leaving, found: foundThere, after: backLimit, runs: rescue, says: leftThereText},
		{name: "a reboot that did nothing, and nobody gets in", was: leaving, found: foundLocked, why: refusedText, after: backLimit, runs: rescue, says: refusedText},
		{name: "a reboot, too early for one that nobody could ask", was: leaving, found: foundUnasked, why: earlyText, after: time.Minute, runs: leaving, says: "bob asked to reboot it, and " + earlyText, by: "user:bob"},
		{name: "a move that failed, and nobody could ask", was: leaving, action: move, found: foundUnasked, why: unaskedText, after: time.Hour, runs: leaving, says: "a restart into the rescue system that bob asked for did not go through, and " + unaskedText, by: "user:bob"},
		{name: "a move that failed, and silence", was: leaving, action: move, found: foundSilent, after: 24 * time.Hour, runs: leaving, says: said, by: "user:bob"},
		{name: "a start from its disks that nobody saw, and nobody could ask", was: leaving, action: move, went: true, found: foundUnasked, why: unaskedText, after: time.Hour, runs: leaving, says: "bob asked to start it from its disks, and " + unaskedText, by: "user:bob"},
		{name: "a move that failed, and the rescue system", was: leaving, action: move, found: foundThere, after: time.Second, runs: rescue, says: leftThereText},
		{name: "an install that failed, and nobody gets in", was: leaving, action: install, found: foundLocked, why: refusedText, after: time.Second, runs: rescue, says: refusedText},
		{name: "an install that failed, and its own system", was: leaving, action: install, found: foundOther, why: ownRunsText, after: time.Second, says: ownRunsText, by: "user:bob"},
		{name: "an install that failed, and silence", was: leaving, action: install, found: foundSilent, after: 24 * time.Hour, runs: leaving, says: said, by: "user:bob"},
		{name: "nobody knows, and silence", was: unknown, found: foundSilent, after: 24 * time.Hour, runs: unknown, says: said, by: "user:bob"},
		{name: "nobody knows, and nobody could ask", was: unknown, found: foundUnasked, why: unaskedText, runs: unknown, says: unaskedText, by: "user:bob"},
		{name: "nobody knows, and its own system", was: unknown, found: foundOther, why: ownRunsText, says: ownRunsText, entry: true},
		{name: "in the rescue system, and silence", was: rescue, found: foundSilent, after: 24 * time.Hour, runs: rescue, says: said, by: "user:bob", clean: true},
		{name: "in the rescue system, and nobody could ask", was: rescue, found: foundUnasked, why: unaskedText, runs: unknown, says: unaskedText, entry: true},
		{name: "in the rescue system, and its own system", was: rescue, found: foundOther, why: ownRunsText, says: ownRunsText, entry: true},
		{name: "in the rescue system, and it is off", was: rescue, found: foundOther, why: wasOffText, says: wasOffText, entry: true},
		{name: "in the rescue system, and it is there", was: rescue, found: foundThere, runs: rescue, says: said, by: "user:bob", clean: true},
		{name: "it went off there, and is off still", wentOff: true, found: foundOther, why: wasOffText, after: never, says: said, by: "user:bob"},
		{name: "it went off there, and its own system runs", wentOff: true, found: foundOther, why: ownRunsText, after: never, says: said, by: "user:bob"},
		{name: "it was left off there, and its own system runs", wentOff: true, off: true, found: foundOther, why: ownRunsText, after: never, says: ownRunsText},
		{name: "it was left off, and its own system runs", off: true, found: foundOther, why: ownRunsText, after: never, says: ownRunsText},
		{name: "it was left off, and another system runs", off: true, found: foundOther, why: strangerText, after: never, says: strangerText},
		{name: "it was left off, and is off still", wentOff: true, off: true, found: foundOther, why: wasOffText, after: never, says: leftOff, by: "user:bob"},
		{name: "it was left off, and silence", off: true, found: foundSilent, after: time.Hour, says: leftOff, by: "user:bob"},
		{name: "another system, and still", found: foundOther, why: strangerText, after: never, says: said, by: "user:bob"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			since := time.Unix(10000, 0)
			now := since.Add(tc.after)
			h := &v1alpha1.MeshiHost{}
			h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere, Runs: tc.was, Message: said, By: "user:bob", OperationID: "op-1", Since: metav1.NewTime(since), Address: "192.0.2.11", HostKey: "ssh-ed25519 AAAA"}
			h.Status.History = []v1alpha1.HistoryEntry{{Type: v1alpha1.HistoryDiscovered}, {Type: v1alpha1.HistoryOperation, Action: nonEmpty(tc.action, v1alpha1.ActionReboot), OperationID: "op-1"},
				{Type: v1alpha1.HistoryOperation, Action: v1alpha1.ActionReset, OperationID: "op-2"}}
			if tc.went {
				h.Status.History[1].State = string(v1alpha1.OperationSucceeded)
			}
			if tc.gone {
				h.Status.History = h.Status.History[:1]
			}
			n := len(h.Status.History)
			if tc.was == rescue {
				h.Status.Waiting.Clean = new(true)
			}
			h.Status.Waiting.WentOff = tc.wentOff
			if tc.off {
				h.Status.Waiting.Message = leftOff
			}
			(&waitingLook{at: h.Status.Waiting.DeepCopy(), found: tc.found, why: tc.why, off: tc.why == wasOffText}).apply(h, now)
			w := h.Status.Waiting
			if clean := h.Status.Waiting.Clean != nil; clean != tc.clean || w.WentOff != (tc.why == wasOffText) {
				t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
			}
			if w.State != v1alpha1.WaitingNotThere || w.Runs != tc.runs || w.Message != tc.says || w.By != tc.by || (w.OperationID != "") != (tc.by != "") {
				t.Errorf("the host says %+v", w)
			}
			if entry := len(h.Status.History) - n; (entry == 1) != tc.entry || w.Since.Time.Equal(now) != (tc.entry || tc.after == 0) {
				t.Errorf("%d entries, since %s", entry, w.Since)
			}
		})
	}
}
