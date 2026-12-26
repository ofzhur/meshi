// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The tests of a server that waited in the rescue system, and that an operation
// left in a fresh one that nobody made ready.

// failsToMove moves the server that waits, and the operation fails in the fresh
// rescue system.
func (d *rescueHost) failsToMove(then string) *v1alpha1.MeshiHost {
	d.t.Helper()
	output, status := d.output, d.status
	d.output, d.status = "", 1
	d.move(then)
	h := d.run("")
	d.output, d.status = output, status
	d.clock.Add(time.Minute)
	return h
}

// refusedLogin is the one of leavesThere at whose end the rescue system refuses
// the account's key. Hetzner Cloud does not say which host key its rescue system
// has, so that nobody knows then that this is it.
const refusedLogin = "a move, and the login is refused"

// inTheFresh is the one of an install that somebody cancels in the rescue system
// that it started itself: on a server that does not wait ready any more.
const inTheFresh = "an install is cancelled in the fresh rescue system"

// leavesThere are operations that take a server which waits out of the rescue
// system and end in a fresh one, or in ump's: they failed, or somebody cancelled
// them. runs is the system that the server runs then.
var leavesThere = map[string]struct {
	leave func(*rescueHost) *v1alpha1.MeshiHost
	runs  string
}{
	"a move fails": {func(d *rescueHost) *v1alpha1.MeshiHost { return d.failsToMove(v1alpha1.ThenWait) }, installtest.SystemRescue},
	refusedLogin:   {func(d *rescueHost) *v1alpha1.MeshiHost { return d.lockedOut(v1alpha1.ThenWait) }, installtest.SystemRescue},
	"a start from its disks is cancelled": {func(d *rescueHost) *v1alpha1.MeshiHost {
		d.move(v1alpha1.ThenBack)
		d.run(v1alpha1.StepCollect)
		d.removeRequest()
		return d.run("")
	}, installtest.SystemRescue},
	"an install is cancelled": {func(d *rescueHost) *v1alpha1.MeshiHost {
		d.installAgain()
		d.run(v1alpha1.StepCheckDisks)
		d.removeRequest()
		return d.run("")
	}, installtest.SystemImage},
	inTheFresh: {func(d *rescueHost) *v1alpha1.MeshiHost {
		if v1alpha1.WaitsInRescue(d.host()) {
			d.failsToMove(v1alpha1.ThenWait)
		}
		d.installAgain()
		d.run(v1alpha1.StepLoadImage)
		d.removeRequest()
		return d.run("")
	}, installtest.SystemRescue},
	"an install fails before it writes": {func(d *rescueHost) *v1alpha1.MeshiHost {
		d.installAgain()
		d.run(v1alpha1.StepCheckDisks)
		survey := d.srv.Disks()
		was := survey.Machine.UUID
		change := func(uuid string) {
			survey.Machine.UUID = uuid
			if err := d.srv.SetDisks(survey); err != nil {
				d.t.Fatal(err)
			}
		}
		change("0b1c2d3e-4f50-4617-8293-a4b5c6d7e8f9")
		defer change(was)
		return d.run("")
	}, installtest.SystemImage},
}

// installAgain asks for an install that erases, with a decision about the disks
// as they are.
func (d *rescueHost) installAgain() v1alpha1.OperationRequest {
	d.t.Helper()
	d.action = v1alpha1.ActionInstall
	d.keepSurvey()
	return d.install(d.decideInstall(eraseWish))
}

// locksOut has the next rescue system take another key than the account's, so
// that it shows its host key and lets meshi in with none.
func (d *rescueHost) locksOut() {
	d.t.Helper()
	_, pub, err := sshkey.Generate(d.key.Namespace, "somebody")
	if err != nil {
		d.t.Fatal(err)
	}
	line := sshkey.Describe(pub, d.key.Namespace, "somebody").Line
	d.stopped, d.stopEffect, d.atEffect = false, fmt.Sprintf("arm %d", d.srv.Count("arm")+1), func() {
		if _, err := d.srv.Arm([]string{line}); err != nil {
			d.t.Error(err)
		}
	}
}

// lockedOut moves the server that waits, and the fresh rescue system refuses the
// account's key.
func (d *rescueHost) lockedOut(then string) *v1alpha1.MeshiHost {
	d.t.Helper()
	d.locksOut()
	d.move(then)
	h := d.run("")
	d.stopped, d.stopEffect, d.atEffect = false, "", nil
	d.clock.Add(time.Minute)
	return h
}

// expectLeft checks that the host says who left its server in a rescue system
// that is not ready, that it is one with a host key of its own, and that the
// server's old system was not started. An install on a server that waited ready
// (before) went into ump's rescue system from there, and started no other.
func (d *rescueHost) expectLeft(h *v1alpha1.MeshiHost, runs string, before *v1alpha1.HostWaiting) {
	d.t.Helper()
	op, w := h.Status.LastOperation, h.Status.Waiting
	in, which := "the rescue system", " that it had started"
	if op.Action == v1alpha1.ActionInstall && before.State == v1alpha1.WaitingReady {
		in, which = "ump's rescue system", ""
	}
	d.expectNotStarted(h, runs, "; the server was left in "+in+", and not started from its disks")
	if w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsRescue || !strings.HasSuffix(w.Message, " and left it in "+in+which+": "+notReadyThere) ||
		w.By != "admin" || w.OperationID != op.ID || w.ReadyAt != nil || w.Address != d.address || w.Key != d.pub.SHA256 || w.HostKey == before.HostKey {
		d.t.Errorf("the host says %+v, before %+v", w, before)
	}
	if problem := v1alpha1.WaitingKeepProblem(h, false); problem == "" {
		d.t.Error("an install that keeps the data is not refused")
	}
}

// expectUnknown checks that the host says that nobody knows which system its
// server runs, where that is a rescue system, and that its old system was not
// started.
func (d *rescueHost) expectUnknown(h *v1alpha1.MeshiHost, says string) {
	d.t.Helper()
	d.expectNotStarted(h, installtest.SystemRescue, "; it runs a system that meshi does not know, which may be the provider's rescue system: look at it")
	op, w := h.Status.LastOperation, h.Status.Waiting
	if w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsUnknown || !strings.HasSuffix(w.Message, says) || w.By != "admin" || w.OperationID != op.ID {
		d.t.Errorf("the host says %+v", w)
	}
}

// expectNotStarted checks that an operation that failed left the server in this
// system, and disarmed the rescue system.
func (d *rescueHost) expectNotStarted(h *v1alpha1.MeshiHost, runs, note string) {
	d.t.Helper()
	op, w := h.Status.LastOperation, h.Status.Waiting
	d.expectTruth(h)
	if got := d.srv.System(); got != runs {
		d.t.Fatalf("%s ended %s: %s; the server runs %s (%q)", op.Action, op.State, op.Message, got, d.srv.Effects())
	}
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, note) {
		d.t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
	}
	if d.srv.Armed() {
		d.t.Error("the rescue system is armed still")
	}
	if n := d.loop().due(d.t); n != 0 {
		d.t.Errorf("the loop looked at it %d times", n)
	}
}

// TestWaitingLeftThereTwice: an operation that fails leaves a server that waited
// in a fresh rescue system. The next one that fails, or that somebody cancels,
// does not start it from its disks either: its old system stopped when it was
// moved there first. So it is where nobody could say which system runs, as the
// login was refused. An operation that goes through ends that.
func TestWaitingLeftThereTwice(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for first, a := range leavesThere {
			for second, b := range leavesThere {
				t.Run(fmt.Sprintf("%s, %s, then %s", typ, first, second), func(t *testing.T) {
					t.Parallel()
					d, _ := s.waitingInstallHost(t, typ, eraseWish, nil)
					w := d.host().Status.Waiting
					resets, wantResets, presses := d.srv.Count("reset"), 2, 1
					if strings.HasPrefix(first, "an install") && first != inTheFresh {
						wantResets = 1 // (it starts in the rescue system that the server waits in)
					}
					if first == refusedLogin && typ == cloudType && !strings.HasPrefix(second, "an install") {
						// nobody knows which system runs, so that it is shut down first
						wantResets, presses = 1, 2
					}
					expect := func(h *v1alpha1.MeshiHost, way, runs string) {
						t.Helper()
						if way == refusedLogin && typ == cloudType {
							d.expectUnknown(h, "failed, and it runs a system that meshi does not know: look at it, and check again")
						} else {
							d.expectLeft(h, runs, w)
						}
						w = h.Status.Waiting
						d.clock.Add(time.Minute)
					}
					if first == inTheFresh {
						d.failsToMove(v1alpha1.ThenWait)
						w, resets = d.host().Status.Waiting, resets+1
					}
					expect(a.leave(d), first, a.runs)
					expect(b.leave(d), second, b.runs)
					if n := d.srv.Count("reset") - resets; n != wantResets || d.srv.Count("power-off") != presses {
						t.Errorf("the server saw %q", d.srv.Effects())
					}
					req := d.move(v1alpha1.ThenWait)
					h := d.run("")
					if op, now := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || now.State != v1alpha1.WaitingReady || now.Runs != "" ||
						now.ReadyAt == nil || now.OperationID != req.ID || now.HostKey == w.HostKey {
						t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, now)
					}
					d.expectTruth(h)
				})
			}
		}
	}
}

// TestWaitingLeftUnseen: nothing answered in the fresh rescue system, so that
// nobody knows its host key. The next operation finds no rescue system that it
// knows there, and does not start the server from its disks when it fails.
func TestWaitingLeftUnseen(t *testing.T) {
	s := needSuite(t)
	for name, answers := range map[string]bool{"it answers again": true, "it answers no more": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			before := d.waiting().Status.Waiting
			d.leaveUnseen()
			if answers {
				d.srv.Cut(0)
			}
			h := d.host()
			if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsUnknown || w.HostKey != before.HostKey || !strings.HasSuffix(w.Message, "nothing answers there: look at it at its provider, and check again") {
				t.Errorf("the host says %+v", w)
			}
			resets := d.srv.Count("reset")
			d.stopped, d.stopEffect, d.atEffect = false, fmt.Sprintf("reset %d", resets+1), func() { d.srv.Cut(0) }
			h = d.failsToMove(v1alpha1.ThenBack)
			d.expectLeft(h, installtest.SystemRescue, before)
			if n := d.srv.Count("reset") - resets; n != 1 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
		})
	}
}

// leaveUnseen moves the server that waits, and nothing answers there after the
// reset, until the test ends that (Cut).
func (d *rescueHost) leaveUnseen() {
	d.t.Helper()
	d.goesSilent()
	d.move(v1alpha1.ThenWait)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed {
		d.t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	d.clock.Add(time.Minute)
}

// goesSilent has nothing answer from the next start of the server on: a reset, or
// the start of one that is off, or whose system was shut down for it.
func (d *rescueHost) goesSilent() {
	d.t.Helper()
	d.stopped, d.stopEffect = false, fmt.Sprintf("reset %d or power-on %d", d.srv.Count("reset")+1, d.srv.Count("power-on")+1)
	d.atEffect = func() { d.srv.Cut(24 * time.Hour) }
}

// TestWaitingLeftTakenOut: a server runs a rescue system that meshi does not get
// in to, or that nobody made ready. Whatever takes it out of that, the host says
// so, and by whom, and nothing says that a rescue system runs there.
func TestWaitingLeftTakenOut(t *testing.T) {
	s := needSuite(t)
	for there, left := range map[string]func(*rescueHost){
		"after a move that failed": func(d *rescueHost) { d.failsToMove(v1alpha1.ThenWait) },
		"with the key that the account had": func(d *rescueHost) {
			d.setKey(d.key.Namespace, false)
			d.letIn()
			d.loop().due(d.t)
			if w := d.host().Status.Waiting; w.Message != otherKeyText || w.Runs != v1alpha1.WaitingRunsRescue {
				d.t.Fatalf("the host says %+v", w)
			}
		},
	} {
		for _, tc := range []struct {
			name string
			// out takes the server out, or somebody does at its provider.
			out  func(*rescueHost) v1alpha1.OperationRequest
			says string
			runs string
			// before says that the system which starts may be somebody's.
			before bool
			// open is what the host says of the system that runs there.
			open v1alpha1.WaitingRuns
		}{
			{"reset", func(d *rescueHost) v1alpha1.OperationRequest { return d.ask(v1alpha1.ActionReset, nil) }, "admin reset it: it starts from its disks", installtest.SystemRunning, true, v1alpha1.WaitingRunsLeaving},
			{"switched off", func(d *rescueHost) v1alpha1.OperationRequest { return d.ask(v1alpha1.ActionPowerOffHard, nil) }, "admin switched it off", installtest.SystemOff, true, ""},
			{"asked to go down", func(d *rescueHost) v1alpha1.OperationRequest { return d.ask(v1alpha1.ActionPowerOff, nil) }, "admin switched it off", installtest.SystemOff, true, ""},
			{"asked to restart", func(d *rescueHost) v1alpha1.OperationRequest { return d.ask(v1alpha1.ActionReboot, nil) }, "admin asked to reboot it, and the ISP took that: " + checkAgain, installtest.SystemRunning, true, v1alpha1.WaitingRunsLeaving},
			{"started from its disks", func(d *rescueHost) v1alpha1.OperationRequest { return d.move(v1alpha1.ThenBack) }, "admin started it from its disks", installtest.SystemRunning, false, ""},
			{"installed", (*rescueHost).installAgain, "admin installed " + installProfile + " on it", installtest.SystemInstalled, false, ""},
			{"restarted at its provider", func(d *rescueHost) v1alpha1.OperationRequest {
				d.restarts()
				d.ask(v1alpha1.ActionInspect, nil)
				return v1alpha1.OperationRequest{}
			}, ownRunsText, installtest.SystemRunning, false, ""},
		} {
			t.Run(there+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, _ := s.waitingInstallHost(t, robotType, eraseWish, nil)
				d.readable()
				left(d)
				d.clock.Add(time.Minute)
				if a := d.host().Status.Acquisition; a != nil && a.Arrival != "" {
					t.Fatalf("arrival %+v", a)
				}
				drain(d.events)
				was := d.host()
				d.seen = nil
				req := tc.out(d)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("%s ended %s: %s", op.Action, op.State, op.Message)
				}
				d.expectTruth(h)
				d.expectServer(tc.runs)
				by := map[bool]string{true: "admin"}[req.ID != ""]
				if w.State != v1alpha1.WaitingNotThere || w.Runs != tc.open || w.Message != tc.says || w.By != by || w.OperationID != req.ID || !w.Since.After(was.Status.Waiting.Since.Time) {
					t.Errorf("the host says %+v", w)
				}
				if hist, before := waitingHistory(h), waitingHistory(was); len(hist) != len(before)+1 || !strings.HasPrefix(hist[len(hist)-1], v1alpha1.HistoryLeftRescue+": ") {
					t.Errorf("history %q, before %q", hist, before)
				}
				if said := append(d.seen, drain(d.events)...); !slices.ContainsFunc(said, func(e string) bool { return strings.Contains(e, " "+EventLeftRescue+" ") }) {
					t.Errorf("events %q", said)
				}
				if got := h.Status.Acquisition != nil && h.Status.Acquisition.Arrival == v1alpha1.ArrivalBefore; got != tc.before {
					t.Errorf("arrival %+v", h.Status.Acquisition)
				}
			})
		}
	}
}

// TestInstallOnWaitingAfterHalfWritten: what the host said of disks that an install left
// half-written goes with the next install that goes through.
func TestInstallOnWaitingAfterHalfWritten(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Fail })
	d.install(decision)
	h := d.run("")
	if w := h.Status.Waiting; h.Status.LastOperation.State != v1alpha1.OperationFailed || w.Runs != "" || !strings.HasPrefix(w.Message, "an install that admin asked for failed, and its disks may be half-written") {
		t.Fatalf("ended %s: %s; the host says %+v", h.Status.LastOperation.State, h.Status.LastOperation.Message, w)
	}
	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
	d.clock.Add(time.Minute)
	req := d.installAgain()
	h = d.run("")
	if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingNotThere || w.Runs != "" ||
		w.Message != "admin installed "+installProfile+" on it" || w.By != "admin" || w.OperationID != req.ID || !w.Since.Time.Equal(d.clock.Now()) {
		t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
	}
	d.expectTruth(h)
}

// TestInstallOnWaitingHalfWrittenBefore: an install that jumped into ump's rescue
// system ends there before it writes, and an earlier one had left the disks
// half-written. The host says that, and not that a rescue system runs there: it does
// not go on saying either how the server's own system shut down. Without the earlier
// one it says both.
func TestInstallOnWaitingHalfWrittenBefore(t *testing.T) {
	now, clean := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), true
	at := metav1.NewTime(now.Add(-time.Minute))
	for _, tc := range []struct {
		earlier     bool
		says, clean string
		runs        v1alpha1.WaitingRuns
	}{
		{true, "its disks may be half-written", "unknown", ""},
		{false, leftInImage, "true", v1alpha1.WaitingRunsRescue},
	} {
		waited := v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, HostKey: "ssh-ed25519 AAAA", OwnKeys: []string{"SHA256:own"}, Clean: &clean}
		rec := &installRecord{
			Earlier: tc.earlier, Unwritten: true, LeftFrom: install.StepCheckDisks,
			rescueRecord: rescueRecord{Waited: &waited, ResetAt: &at, Left: leftRescue,
				Rescue: &install.Checkpoint{Step: install.StepDone, HostKeys: install.HostKeys{Rescue: waited.HostKey}, Rescue: &install.Rescue{}}},
		}
		op := &v1alpha1.OperationStatus{ID: "op-1", Action: v1alpha1.ActionInstall, RequestedBy: "anna", State: v1alpha1.OperationFailed, Checkpoint: rec.String()}
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{LastOperation: op, Waiting: &v1alpha1.HostWaiting{
			State: v1alpha1.WaitingNotThere, Runs: v1alpha1.WaitingRunsUnknown, By: "anna", OperationID: op.ID, Since: at, OwnKeys: waited.OwnKeys,
		}}}
		endInstall(h, op, now)
		if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != tc.runs || w.Message != "an install that anna asked for failed, and "+tc.says || cleanWord(w.Clean) != tc.clean {
			t.Errorf("after an install that wrote: %t: the host says %+v, clean: %s", tc.earlier, w, cleanWord(w.Clean))
		}
	}
}

// TestWaitingLeftInspected: an inspection of a server that an operation left in
// a fresh rescue system reads it there, and does not take that for the server's
// own system: the host key that is recorded of this one stays, and none is
// recorded where there was none. The server is not ready there for all that.
func TestWaitingLeftInspected(t *testing.T) {
	s := needSuite(t)
	for name, leave := range map[string]func(*rescueHost){
		"a move failed": func(d *rescueHost) { d.failsToMove(v1alpha1.ThenWait) },
		"a move was cancelled": func(d *rescueHost) {
			d.move(v1alpha1.ThenBack)
			d.run(v1alpha1.StepCollect)
			d.removeRequest()
			d.run("")
		},
		"nothing answered": func(d *rescueHost) { d.leaveUnseen(); d.srv.Cut(0) },
	} {
		for known, setup := range map[string]rescueSetup{
			"its own key is recorded": {typ: cloudType},
			"its own key is not":      {typ: cloudType, host: func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" }},
		} {
			t.Run(name+", "+known, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, setup)
				d.letIn()
				d.readable()
				d.waiting()
				leave(d)
				before, effects := d.host(), d.srv.Effects()
				own := before.Status.Inspection.HostKey
				for range 2 {
					d.clock.Add(time.Minute)
					d.ask(v1alpha1.ActionInspect, nil)
					h := d.run("")
					op, w := h.Status.LastOperation, h.Status.Waiting
					if op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, " in the rescue system: ") {
						t.Fatalf("ended %s: %s", op.State, op.Message)
					}
					d.expectTruth(h)
					if w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsRescue || !strings.HasSuffix(w.Message, notReadyThere) || w.ReadyAt != nil || w.Key != d.pub.SHA256 {
						t.Errorf("the host says %+v, before %+v", w, before.Status.Waiting)
					}
					if in := h.Status.Inspection; in.HostKey != own || in.LoginHostKey != before.Status.Inspection.LoginHostKey {
						t.Errorf("the host keys are %+v, before %+v", in, before.Status.Inspection)
					}
					if h.Status.Disks == nil || h.Status.Disks.From != v1alpha1.DisksFromRescue {
						t.Errorf("the disks: %+v", h.Status.Disks)
					}
				}
				if got := d.srv.Effects(); !slices.Equal(got, effects) {
					t.Errorf("the server saw %q, before %q", got, effects)
				}

				// its own system lets meshi in as ever
				d.restarts()
				d.clock.Add(time.Minute)
				d.ask(v1alpha1.ActionInspect, nil)
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Status.Waiting.Runs != "" || h.Status.Inspection.HostKey == "" {
					t.Errorf("its own system: %s: %s; the host says %+v", op.State, op.Message, h.Status.Waiting)
				}
				d.expectTruth(h)
			})
		}
	}
}

// TestWaitingUnseenRestarted: nothing answered after the reset, and the server
// started from its disks since. An inspection reads its own system there, also
// where meshi knows no key of it: that runs from a disk.
func TestWaitingUnseenRestarted(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: cloudType, host: func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" }})
	d.letIn()
	d.readable()
	d.waiting()
	d.forgetOwnKeys()
	d.leaveUnseen()
	d.srv.Cut(0)
	d.restarts()
	d.ask(v1alpha1.ActionInspect, nil)
	h := d.run("")
	op, w := h.Status.LastOperation, h.Status.Waiting
	if op.State != v1alpha1.OperationSucceeded || strings.Contains(op.Message, "rescue") || w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Message != strangerText {
		t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
	}
	if h.Status.Inspection.HostKey == "" {
		t.Error("the host key of its own system is not recorded")
	}
}

// TestWaitingRebootIgnored: the ISP takes a request to restart, and the rescue
// system pays no heed to it. The host does not say that the server started from
// its disks, a check finds it ready once a restart would be over, and a move that
// fails meanwhile does not start it from them.
func TestWaitingRebootIgnored(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.waiting()
			ignored := func() {
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
				d.ask(v1alpha1.ActionReboot, nil)
				h := d.run("")
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
				if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsLeaving ||
					w.Message != "admin asked to reboot it, and the ISP took that: check again whether it still waits" {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
				}
				d.expectServer(installtest.SystemRescue)
				d.expectTruth(h)
				d.clock.Add(time.Minute)
			}
			ignored()
			d.readable()
			d.clock.Add(backLimit)
			d.ask(v1alpha1.ActionInspect, nil)
			h := d.run("")
			w := h.Status.Waiting
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingReady || w.Message != readyFoundText {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
			d.expectTruth(h)
			d.clock.Add(time.Minute)
			ignored()
			d.expectLeft(d.failsToMove(v1alpha1.ThenBack), installtest.SystemRescue, w)
		})
	}
}

// TestPowerSays: the provider's listing, or an operation that asks it, says whether
// a server that was left in the rescue system is on. How the system on its disks
// ended before the move is only said while nothing says that the server was off
// since; and that it is off, only while the provider does not say that it is on.
func TestPowerSays(t *testing.T) {
	for _, tc := range []struct {
		name  string
		power v1alpha1.PowerState
		// off says that the server had gone off there, and clean what the host said.
		off, wentOff bool
		clean        *bool
		want         string
		// told is what the host said, and says what it says then, "" for the same.
		told, says string
	}{
		{name: "it is on", power: v1alpha1.PowerOn, clean: new(true), want: "true"},
		{name: "it is on, and its system was cut off", power: v1alpha1.PowerOn, clean: new(false), want: "false"},
		{name: "its power is not told", power: v1alpha1.PowerUnknown, clean: new(true), want: "true"},
		{name: "it is off", power: v1alpha1.PowerOff, clean: new(true), want: "unknown"},
		{name: "it is off, and its system was cut off", power: v1alpha1.PowerOff, clean: new(false), want: "unknown"},
		{name: "it went off there", power: v1alpha1.PowerOff, off: true, wentOff: true, want: "unknown"},
		{name: "it went off there, and somebody started it", power: v1alpha1.PowerOn, off: true, want: "unknown", told: "bob switched it off"},
		{name: "it was left off there, and somebody started it", power: v1alpha1.PowerOn, off: true, want: "unknown", told: "a move failed, and " + leftOffThere, says: startedText},
		{name: "it was left off, and somebody started it", power: v1alpha1.PowerOn, want: "unknown", told: "bob asked to start it from its disks, and it is off: switch it on", says: startedText},
		{name: "it was left off, and is off still", power: v1alpha1.PowerOff, want: "unknown", told: "a move failed, and it is off again"},
		{name: "it was left off, and its power is not told", power: v1alpha1.PowerUnknown, want: "unknown", told: "a move failed, and it is off again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for who, says := range map[string]func(h *v1alpha1.MeshiHost){
				"the listing":  func(h *v1alpha1.MeshiHost) { powerSays(h, tc.power) },
				"an operation": func(h *v1alpha1.MeshiHost) { notePower(h, provider.PowerState(tc.power)) },
			} {
				h := &v1alpha1.MeshiHost{}
				says(h)
				if h.Status.Waiting != nil {
					t.Fatal("a server that never waited is said to")
				}
				h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere, Message: tc.told, Clean: tc.clean, WentOff: tc.off}
				says(h)
				w := h.Status.Waiting
				if w.Message != nonEmpty(tc.says, tc.told) {
					t.Errorf("%s: the host says %q", who, w.Message)
				}
				if cleanWord(w.Clean) != tc.want || w.WentOff != tc.wentOff {
					t.Errorf("%s: clean: %s, went off: %t; want %s, %t", who, cleanWord(w.Clean), w.WentOff, tc.want, tc.wentOff)
				}
			}
		})
	}
}

// TestPowerWords: what the host says as somebody asks for a power action, and
// once it ended, whatever was said of the server before.
func TestPowerWords(t *testing.T) {
	const on, off, unknown = v1alpha1.PowerOn, v1alpha1.PowerOff, v1alpha1.PowerUnknown
	const left, open, leaving = v1alpha1.WaitingRunsRescue, v1alpha1.WaitingRunsUnknown, v1alpha1.WaitingRunsLeaving
	was := func(state v1alpha1.WaitingState, runs v1alpha1.WaitingRuns, message string) v1alpha1.HostWaiting {
		return v1alpha1.HostWaiting{State: state, Runs: runs, Message: message, Since: metav1.NewTime(time.Unix(1000, 0))}
	}
	ready, silent := was(v1alpha1.WaitingReady, "", readyText), was(v1alpha1.WaitingNoAnswer, "", "silent")
	there, gone := was(v1alpha1.WaitingNotThere, left, leftThereText), was(v1alpha1.WaitingNotThere, "", ownRunsText)
	// (the message says nothing of what is open)
	unseen, asked := was(v1alpha1.WaitingNotThere, open, "somebody moved it"), was(v1alpha1.WaitingNotThere, leaving, "somebody restarted it")
	off0 := was(v1alpha1.WaitingNotThere, "", wasOffText)
	off0.WentOff = true
	// by gives what the history says of who left it so
	by := func(w v1alpha1.HostWaiting, action string) v1alpha1.HostWaiting {
		w.OperationID = action
		return w
	}
	const switchedOn = "bob switched it on, and it starts from its disks if it was off: " + checkAgain
	const wasOff = "bob asked to switch it on, and nothing says that this went through; it was off, and the rescue system went with its power"
	unsure := func(what string) string {
		return "bob asked to " + what + ", and nothing says that this went through: " + checkAgain
	}
	for _, tc := range []struct {
		name, action string
		was          v1alpha1.HostWaiting
		// power is what was known before, and after what the ISP says once it
		// took the request, or "" where it did not.
		power, after v1alpha1.PowerState
		// said is what the host says at the end, "" for the same as before; first
		// is what it says of the system that runs there as the request goes out,
		// and then at the end.
		said        string
		first, then v1alpha1.WaitingRuns
	}{
		{"a reset", v1alpha1.ActionReset, ready, on, on, "bob reset it: it starts from its disks", leaving, leaving},
		{"a reset that fails", v1alpha1.ActionReset, ready, on, "", unsure("reset it"), leaving, leaving},
		{"a restart that may be ignored", v1alpha1.ActionReboot, ready, on, on, "bob asked to reboot it, and the ISP took that: " + checkAgain, leaving, leaving},
		{"it goes down", v1alpha1.ActionPowerOff, ready, on, off, "bob switched it off", open, ""},
		{"it does not go down", v1alpha1.ActionPowerOff, ready, on, on, "bob asked to switch it off, and the ISP took that: " + checkAgain, open, open},
		{"nobody knows whether it went down", v1alpha1.ActionPowerOff, ready, on, unknown, "bob asked to switch it off, and the ISP took that: " + checkAgain, open, open},
		{"its power is cut", v1alpha1.ActionPowerOffHard, ready, on, off, "bob switched it off", open, ""},
		{"nobody sees that its power is cut", v1alpha1.ActionPowerOffHard, ready, on, on, "bob asked to switch it off, and the ISP took that: " + checkAgain, open, open},
		{"its power is not cut", v1alpha1.ActionPowerOffHard, ready, on, "", unsure("switch it off"), open, open},
		{"one that is ready is on", v1alpha1.ActionPowerOn, ready, on, on, "", "", ""},
		{"one that is ready, and the ISP does not say", v1alpha1.ActionPowerOn, ready, unknown, on, "", "", ""},
		{"one that was ready, and is off since", v1alpha1.ActionPowerOn, ready, off, on, "bob switched it on: it starts from its disks", "", ""},
		{"one that was ready, and is off since, in vain", v1alpha1.ActionPowerOn, ready, off, "", wasOff, "", ""},
		{"one that does not answer", v1alpha1.ActionPowerOn, silent, unknown, on, switchedOn, leaving, leaving},
		{"one that does not answer, and is off", v1alpha1.ActionPowerOn, silent, off, on, "bob switched it on: it starts from its disks", "", ""},
		{"one that is off, in vain", v1alpha1.ActionPowerOn, silent, off, "", wasOff, "", ""},
		{"left there, reset", v1alpha1.ActionReset, there, on, on, "bob reset it: it starts from its disks", leaving, leaving},
		{"left there, and on", v1alpha1.ActionPowerOn, there, on, on, "", left, left},
		{"left there, and off since", v1alpha1.ActionPowerOn, there, off, on, "bob switched it on: it starts from its disks", "", ""},
		{"nobody knows what runs", v1alpha1.ActionReset, unseen, on, on, "bob reset it: it starts from its disks", leaving, leaving},
		{"nobody knows whether it restarted", v1alpha1.ActionReset, asked, on, on, "bob reset it: it starts from its disks", leaving, leaving},
		{"nobody knows whether it restarted, and it is switched off", v1alpha1.ActionPowerOffHard, asked, on, unknown, "bob asked to switch it off, and the ISP took that: " + checkAgain, open, open},
		{"nobody knows what runs, and it is on", v1alpha1.ActionPowerOn, by(unseen, v1alpha1.ActionAcquireRescue), on, on, "", open, open},
		{"nobody knows what runs, nor who left it so, and it is on", v1alpha1.ActionPowerOn, unseen, on, on, "", open, open},
		{"nobody knows what runs, and the ISP does not say", v1alpha1.ActionPowerOn, by(unseen, v1alpha1.ActionAcquireRescue), unknown, on, switchedOn, leaving, leaving},
		{"nobody knows what runs, and it is off", v1alpha1.ActionPowerOn, by(unseen, v1alpha1.ActionAcquireRescue), off, on, "bob switched it on: it starts from its disks", "", ""},
		{"asked to go down, and still on", v1alpha1.ActionPowerOn, by(unseen, v1alpha1.ActionPowerOff), on, on, switchedOn, leaving, leaving},
		{"its power was to be cut, and it is still on", v1alpha1.ActionPowerOn, by(unseen, v1alpha1.ActionPowerOffHard), on, on, switchedOn, leaving, leaving},
		{"it was in use, a move failed, and it is on", v1alpha1.ActionPowerOn, by(asked, v1alpha1.ActionAcquireRescue), on, on, "", leaving, leaving},
		{"somebody restarted it, and it is on", v1alpha1.ActionPowerOn, by(asked, v1alpha1.ActionReboot), on, on, switchedOn, leaving, leaving},
		{"it went off there, and is switched on", v1alpha1.ActionPowerOn, off0, off, on, "bob switched it on: it starts from its disks", "", ""},
		{"it went off there, and is switched on in vain", v1alpha1.ActionPowerOn, off0, off, "", wasOff, "", ""},
		{"it went off there, and is reset", v1alpha1.ActionReset, off0, off, on, "bob reset it: it starts from its disks", "", ""},
		{"it went off there, and is restarted", v1alpha1.ActionReboot, off0, off, on, "bob asked to reboot it, and the ISP took that; it was off, and the rescue system went with its power", "", ""},
		{"it went off there, and is switched off", v1alpha1.ActionPowerOffHard, off0, off, off, "", "", ""},
		{"it left before", v1alpha1.ActionReset, gone, on, on, "", "", ""},
		{"no power action", v1alpha1.ActionRefresh, ready, on, on, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &v1alpha1.MeshiHost{}
			tc.was.Clean = nil
			if v1alpha1.StillInRescue(&v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Waiting: &tc.was}}) {
				tc.was.Clean = new(true)
			}
			h.Status.Waiting, h.Status.Power = tc.was.DeepCopy(), tc.power
			h.Status.History = []v1alpha1.HistoryEntry{{Type: v1alpha1.HistoryOperation, Action: tc.was.OperationID, OperationID: tc.was.OperationID}}
			op := &v1alpha1.OperationStatus{ID: "op-1", Action: tc.action, State: v1alpha1.OperationRunning, RequestedBy: "user:bob"}
			powerTakesOut(h, op, time.Unix(1500, 0))
			first := *h.Status.Waiting
			if tc.said == "" {
				powerTookOut(h, op)
				if w := *h.Status.Waiting; !reflect.DeepEqual(w, tc.was) || h.Status.Acquisition != nil {
					t.Errorf("the host says %+v", w)
				}
				return
			}
			if first.State != v1alpha1.WaitingNotThere || first.Runs != tc.first || !strings.HasPrefix(first.Message, "bob asked to ") || first.By != "user:bob" || first.OperationID != "op-1" {
				t.Errorf("as it is asked for the host says %+v", first)
			}
			// the ISP has it wait: what follows counts from when it goes out
			op.State = v1alpha1.OperationPending
			powerTookOut(h, op)
			if w := h.Status.Waiting; w.Runs != tc.first || w.Message != first.Message+", and the ISP has not taken that yet" {
				t.Errorf("while the ISP has it wait the host says %+v", w)
			}
			op.State = v1alpha1.OperationRunning
			powerTakesOut(h, op, time.Unix(2000, 0))
			op.State = v1alpha1.OperationFailed
			if tc.after != "" {
				h.Status.Power, op.State = tc.after, v1alpha1.OperationSucceeded
			}
			powerTookOut(h, op)
			w := *h.Status.Waiting
			if w.Message != tc.said || w.State != v1alpha1.WaitingNotThere || w.Runs != tc.then || !w.Since.Time.Equal(time.Unix(2000, 0)) || h.Status.Acquisition.Arrival != v1alpha1.ArrivalBefore {
				t.Errorf("the host says %+v", w)
			}
			// nobody looked right before whether the system on its disks ran again
			goes := tc.action == v1alpha1.ActionPowerOff || tc.action == v1alpha1.ActionPowerOffHard
			if w.Clean != nil || w.WentOff != (w.Runs == "" && (goes || tc.after == "")) {
				t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
			}
		})
	}
}
