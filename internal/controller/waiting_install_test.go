// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The tests of an install on a server that waits in the rescue system.

// waitingInstallHost is an installHost whose server waits in the rescue system,
// where its disks were looked at, with a decision about them.
func (s *testSuite) waitingInstallHost(t *testing.T, typ v1alpha1.ProviderType, wish umpdisks.Wish, disks *umpdisks.Survey) (*rescueHost, *v1alpha1.DiskDecision) {
	t.Helper()
	return s.waitingInstallSetup(t, rescueSetup{typ: typ}, wish, disks)
}

func (s *testSuite) waitingInstallSetup(t *testing.T, setup rescueSetup, wish umpdisks.Wish, disks *umpdisks.Survey) (*rescueHost, *v1alpha1.DiskDecision) {
	t.Helper()
	setup.machine = func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line == inspect.LookCommand && c.System == installtest.SystemRescue {
				// the machine answers ump's script itself
				c.Line = umpdisks.Command
				return 0, false
			}
			return exec(c)
		}
	}
	d := s.installHost(t, setup)
	if disks != nil {
		if err := d.srv.SetDisks(disks); err != nil {
			t.Fatal(err)
		}
	}
	d.waiting()
	d.action = v1alpha1.ActionInstall
	if disks != nil {
		// a decision to keep needs what only a running system tells
		d.keepSurvey()
	}
	return d, d.decideInstall(wish)
}

// waitsLong has the server have waited for so long that only this keeps the
// decision about its disks: the decision's own 30 days were over 5 days ago.
func (d *rescueHost) waitsLong() *v1alpha1.DiskDecision {
	d.t.Helper()
	const day = 24 * time.Hour
	at := func(ago time.Duration) *metav1.Time { return &metav1.Time{Time: d.clock.Now().Add(-ago)} }
	d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.ReadyFrom = at(40 * day) })
	var decision *v1alpha1.DiskDecision
	d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
		k.Spec.Decision.At, k.Spec.Decision.Expires = *at(35 * day), at(5*day)
		decision = k.Spec.Decision
	})
	return decision
}

// TestInstallOnWaitingRequired: an install on a server that waits, in an account
// that requires its servers to. The host is Held from its start on, says Ready
// until the jump and NotThere from then on, and is no move for the queue. It is
// Available again only where the server waits on, and not where the disks
// differ: the decision does not hold any more. After an install that went through
// it stays Held, and once somebody released it it is Pending until the server
// waits there again and its disks are free: the release frees them only where
// somebody says so. The decision's own 30 days are over before: it holds as long
// as the server waits, through the install, and for another one after the
// installer failed. It has run out where the install ended before that and left
// the server in ump's rescue system, which nobody made ready.
func TestInstallOnWaitingRequired(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// fail has the install fail once it is at the step at.
		at   string
		fail func(*rescueHost)
		// shows are the phase and the state that the host has one after the
		// other, and free is what its disks are in the end.
		shows []string
		free  string
		// release is what somebody releases it with, and again what it is once
		// the server waits there again.
		release map[string]string
		again   string
	}{
		{"it goes through", "", nil, []string{"Held Ready", "Held NotThere"}, v1alpha1.DisksFreeUndecided,
			map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseFree}, "Available Ready"},
		{"it goes through, and nobody frees its disks", "", nil, []string{"Held Ready", "Held NotThere"}, v1alpha1.DisksFreeUndecided,
			nil, "Pending Ready"},
		{"the disks differ", v1alpha1.StepCheck, (*rescueHost).otherDisk, []string{"Held Ready", "Pending Ready"}, v1alpha1.DisksFreeChanged, nil, ""},
		{"cancelled before the jump", v1alpha1.StepLoadImage, (*rescueHost).removeRequestOf, []string{"Held Ready", "Available Ready"}, v1alpha1.DisksFreeDecided, nil, ""},
		{"cancelled in ump's rescue system", v1alpha1.StepCheckDisks, (*rescueHost).removeRequestOf, []string{"Held Ready", "Held NotThere", "Pending NotThere"}, v1alpha1.DisksFreeRunOut, nil, ""},
		{"the installer fails", v1alpha1.StepRunInstaller, installerEnds(installtest.Fail), []string{"Held Ready", "Held NotThere"}, v1alpha1.DisksFreeDecided, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := s.waitingInstallHost(t, robotType, eraseWish, nil)
			shows := func(h *v1alpha1.MeshiHost) string {
				state, _ := v1alpha1.CountedRescueState(h)
				if c := v1alpha1.InRescueCondition(h); c == nil || c.Reason != state {
					t.Errorf("the condition is %+v, and the host counts as %s", c, state)
				}
				return string(h.Status.Phase) + " " + state
			}
			decision := d.waitsLong()
			s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = requires(true) })
			d.once()
			if got := shows(d.host()); got != "Available Ready" {
				t.Fatalf("before the install: %s; %+v", got, d.host().Status.Conditions)
			}
			d.install(decision)
			var got []string
			h := d.until("", func(h *v1alpha1.MeshiHost) bool {
				if now := shows(h); len(got) == 0 || got[len(got)-1] != now {
					got = append(got, now)
				}
				if v1alpha1.Moving(h) || v1alpha1.MoveAsked(h) != nil {
					t.Error("the install is a move of the account")
				}
				if fail := tc.fail; fail != nil && h.Status.LastOperation.Step == tc.at {
					tc.fail = nil
					fail(d)
				}
				return false
			})
			if end := shows(h); len(got) == 0 || got[len(got)-1] != end {
				got = append(got, end)
			}
			if !slices.Equal(got, tc.shows) {
				t.Errorf("the host was %q, want %q", got, tc.shows)
			}
			d.once()
			if c := v1alpha1.DisksFreeCondition(d.host()); c == nil || c.Reason != tc.free {
				t.Errorf("its disks are %+v, want %s", c, tc.free)
			}
			d.expectTruth(h)
			if op := h.Status.LastOperation; tc.at != "" {
				return
			} else if op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			d.ask(v1alpha1.ActionRelease, tc.release)
			h = d.run("")
			if got := shows(h); got != "Pending NotThere" || !strings.HasSuffix(h.Status.LastOperation.Message, "is Pending") {
				t.Errorf("released: %s: %s", got, h.Status.LastOperation.Message)
			}
			if tc.release != nil {
				expectFree(t, h, metav1.ConditionTrue, v1alpha1.DisksFreeFreed, "admin said on", v1alpha1.DecisionFree)
			} else {
				expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "there is something on its disks", v1alpha1.DecisionNone)
			}
			d.clock.Add(time.Minute)
			d.move(v1alpha1.ThenWait)
			if h = d.run(""); shows(h) != tc.again {
				t.Errorf("moved there again: %s, want %s: %s; %+v", shows(h), tc.again, h.Status.LastOperation.Message, h.Status.Conditions)
			}
		})
	}
}

var eraseWish = umpdisks.Wish{Way: umpdisks.WayErase}

// changes are the requests to the ISP since the server waits that ask for more
// than an answer: those that arm, disarm, restart or switch it, or leave a key.
func (d *rescueHost) changes() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(d.calls), func(ask string) bool { return strings.HasPrefix(ask, "GET ") })
}

// expectWaitsOn checks that the server is where it waited before, and that its
// host says so as it did then: since when, made ready by whom, and how the
// server's own system ended.
func (d *rescueHost) expectWaitsOn(h *v1alpha1.MeshiHost, was *v1alpha1.HostWaiting) {
	d.t.Helper()
	w := h.Status.Waiting
	if w.State != v1alpha1.WaitingReady || w.Message != was.Message || w.HostKey != was.HostKey || !w.Since.Equal(&was.Since) || w.ReadyAt == nil || w.By != was.By || w.OperationID != was.OperationID ||
		cleanWord(w.Clean) != cleanWord(was.Clean) || !sameStrings(w.OwnKeys, was.OwnKeys) || w.WentOff {
		d.t.Errorf("the host says %+v, before %+v", w, was)
	}
	if !d.inPinned(was) || d.srv.Armed() {
		d.t.Errorf("the server runs %s, its rescue system armed: %t (%q)", d.srv.System(), d.srv.Armed(), d.srv.Effects())
	}
	d.expectTruth(h)
}

// TestInstallOnWaiting: an install that erases goes on in the rescue system that
// the server waits in: it looks at the disks there, and loads ump's rescue system
// from there. Nothing is armed and nothing restarts the server before that, the
// ISP is asked nothing until the new system is to start, and it is never asked
// for a change. The host says who took the server out before that happens.
func TestInstallOnWaiting(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			other := s.installHost(t, rescueSetup{typ: typ})
			other.keepSurvey()
			other.install(other.decideInstall(eraseWish))
			if op := other.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("without the rescue system before: %s: %s", op.State, op.Message)
			}
			before := other.srv.Effects()
			if !slices.Equal(before[:2], []string{"arm", "reset"}) || len(other.changes()) == 0 {
				t.Fatalf("one that did not wait saw %q; the ISP was asked %q", before, other.changes())
			}
			d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
			was, moved, stays := d.host().Status.Waiting, len(d.srv.Effects()), d.stays
			req := d.install(decision)
			h := d.run(v1alpha1.StepLook)
			if got := h.Status.LastOperation.Progress; got != "the server waits in the rescue system: looking at its disks there next" {
				t.Errorf("after the check: %s", got)
			}
			h = d.run(v1alpha1.StepLoadImage)
			if got := h.Status.LastOperation.Progress; got != "the disks are as decided; loading ump's rescue system from the one that the server waits in next" {
				t.Errorf("after the look: %s", got)
			}
			d.expectWaitsOn(h, was)
			d.stopEffect, d.atEffect = "entry 1", func() {
				if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != "an install runs, asked for by admin" || w.OperationID != req.ID || w.By != "admin" {
					t.Errorf("at the jump the host says %+v", w)
				}
			}
			h = d.run(v1alpha1.StepBootFromDisks)
			if d.requests != 0 {
				t.Errorf("up to the end of the installer the ISP was asked %q", d.calls)
			}
			h = d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationSucceeded || !d.stopped {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			if got := d.srv.System(); got != installtest.SystemInstalled {
				t.Errorf("the server runs %s", got)
			}
			if got, want := d.srv.Effects()[moved:], before[2:]; !slices.Equal(got, want) {
				t.Errorf("the server saw %q, and one that did not wait %q", got, before)
			}
			if got := d.changes(); len(got) != 0 {
				t.Errorf("the ISP was asked %q", got)
			}
			if d.stays != stays {
				t.Error("password logins were dealt with again")
			}
			if w.State != v1alpha1.WaitingNotThere || w.Message != "admin installed "+installProfile+" on it" || w.OperationID != req.ID {
				t.Errorf("the host says %+v", w)
			}
			if want := []string{"InRescue: " + readyText, "LeftRescue: an install runs, asked for by admin"}; !slices.Equal(waitingHistory(h), want) {
				t.Errorf("history %q", waitingHistory(h))
			}
			if d.loop().due(t) != 0 {
				t.Error("the loop looks at a server that meshi installed")
			}
			d.expectTruth(h)
			d.expectNoSecrets()
		})
	}
}

// TestInstallOnWaitingDisksChanged: a disk that changed since the decision is
// seen in the rescue system that the server waits in: nothing is restarted, and
// the server waits on.
func TestInstallOnWaitingDisksChanged(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	d.otherDisk()
	was, effects := d.host().Status.Waiting, d.srv.Effects()
	d.install(decision)
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "Nothing was written and node-1 was not restarted. Since anna decided: ") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.Effects(); !slices.Equal(got, effects) || d.requests != 0 || len(waitingHistory(h)) != 1 {
		t.Errorf("the server saw %q; the ISP was asked %q; history %q", got, d.calls, waitingHistory(h))
	}
	d.expectWaitsOn(h, was)
	d.expectNotHeld(h)
}

// TestInstallKeepOnWaiting: an install that is to keep the data needs the old
// system shut down in an orderly way, and it does not run any more: the
// controller refuses it before anything happens to the server, also on one that
// an operation left in a rescue system that is not ready.
func TestInstallKeepOnWaiting(t *testing.T) {
	s := needSuite(t)
	for name, left := range map[string]bool{"ready": false, "not ready": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, umpdisks.Wish{Way: umpdisks.WayKeep}, installtest.LVMSurvey())
			if left {
				d.failsToMove(v1alpha1.ThenWait)
				d.action = v1alpha1.ActionInstall
			}
			before, was := d.srv.Disks(), d.host().Status.Waiting
			effects := d.srv.Effects()
			d.install(decision)
			h := d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "start it from its disks first") || !failedInCheck(op) {
				t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
			}
			if got := d.srv.Effects(); !slices.Equal(got, effects) || w.State != was.State || w.Runs != was.Runs || left != (w.Runs == v1alpha1.WaitingRunsRescue) || w.Message != was.Message {
				t.Errorf("the server saw %q; the host says %+v", got, w)
			}
			d.expectDataKept(before)
			d.expectNotHeld(h)

			// started from its disks, it is as any other
			d.move(v1alpha1.ThenBack)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("starting it from its disks ended %s: %s", op.State, op.Message)
			}
			d.expectServer(installtest.SystemRunning)
			if v1alpha1.WaitingKeepProblem(d.host()) != "" {
				t.Error("the install is refused still")
			}
		})
	}
}

// otherDisk has one of the disks be another one than the one decided about.
func (d *rescueHost) otherDisk() {
	d.t.Helper()
	survey := d.srv.Disks()
	survey.Disks[1].IDs = []umpdisks.Identity{{Kind: umpdisks.IDNAA, Value: "5000c500a1b2c3ff"}, {Kind: umpdisks.IDSerialVPD, Value: "zc1zyxwv"}}
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
}

// otherServer has the disks belong to another machine than the one decided about.
func (d *rescueHost) otherServer() {
	d.t.Helper()
	survey := d.srv.Disks()
	survey.Machine.UUID = "0b1c2d3e-4f50-4617-8293-a4b5c6d7e8f9"
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
}

// withdrawMeanwhile removes the operation request while meshi writes to the host:
// a patch meets none of its writes.
func (d *rescueHost) withdrawMeanwhile() {
	h := d.host()
	before := h.DeepCopy()
	delete(h.Annotations, v1alpha1.AnnotationOperation)
	if err := d.s.c.Patch(context.Background(), h, client.MergeFrom(before)); err != nil {
		d.t.Errorf("removing the request: %v", err)
		return
	}
	d.s.waitCached(d.t, h)
}

// entryEnds has ump's entry script end so, and installerEnds its installer.
func entryEnds(how installtest.Outcome) func(*rescueHost) {
	return func(d *rescueHost) { d.srv.Configure(func(o *installtest.Options) { o.Entry = how }) }
}

func installerEnds(how installtest.Outcome) func(*rescueHost) {
	return func(d *rescueHost) { d.srv.Configure(func(o *installtest.Options) { o.Install = how }) }
}

// installFails are the ways in which an install that started in the rescue system
// that the server waits in ends without a new system.
var installFails = []struct {
	name string
	at   string
	fail func(*rescueHost)
	// left is what the host says, "" where the server waits on; runs is the
	// system that runs then, and note is in the message.
	left, runs, note string
}{
	{"cancelled in the check", v1alpha1.StepCheck, (*rescueHost).removeRequestOf, "", installtest.SystemRescue, ""},
	{"cancelled before the look", v1alpha1.StepLook, (*rescueHost).removeRequestOf, "", installtest.SystemRescue, staysThereNote},
	{"cancelled before the jump", v1alpha1.StepLoadImage, (*rescueHost).removeRequestOf, "", installtest.SystemRescue, staysThereNote},
	{"ump's entry script cannot be fetched", v1alpha1.StepLoadImage, entryEnds(installtest.FetchFail), "", installtest.SystemRescue, staysThereNote},
	{"too little memory", v1alpha1.StepLoadImage, entryEnds(installtest.Refuse), "", installtest.SystemRescue, staysThereNote},
	{"ump's entry script fails", v1alpha1.StepLoadImage, entryEnds(installtest.Fail), "", installtest.SystemRescue, staysThereNote},
	{"cancelled as it jumps", v1alpha1.StepLoadImage, func(d *rescueHost) {
		d.srv.Configure(func(o *installtest.Options) {
			before := o.Effect
			o.Effect = func(name string) {
				if before(name); name == "entry" {
					d.withdrawMeanwhile()
				}
			}
		})
	}, "was cancelled, and " + leftInImage, installtest.SystemImage, inImageNote},
	{"cancelled in ump's rescue system", v1alpha1.StepCheckDisks, (*rescueHost).removeRequestOf, "was cancelled, and " + leftInImage, installtest.SystemImage, inImageNote},
	{"another machine", v1alpha1.StepCheckDisks, (*rescueHost).otherServer, "failed, and " + leftInImage, installtest.SystemImage, inImageNote},
	{"the installer refuses", v1alpha1.StepRunInstaller, installerEnds(installtest.Refuse), "failed, and " + leftInImage, installtest.SystemImage, inImageNote},
	{"the installer fails", v1alpha1.StepRunInstaller, installerEnds(installtest.Fail), "failed, and its disks may be half-written", installtest.SystemImage, ""},
}

const (
	leftInImage    = "left it in ump's rescue system: make it ready again, or start it from its disks"
	staysThereNote = "; the server was not restarted, and stays in the rescue system"
	inImageNote    = "; the server was left in ump's rescue system, and not started from its disks"
)

// TestInstallOnWaitingFails: an install that fails, or that somebody cancels, on
// a server that waited in the rescue system. Before the jump into ump's the
// server waits on, as it did. After it nothing starts the server from its disks,
// as nothing of its owner ran since it was moved there, and the host says that it
// is in ump's. Nothing asks the ISP for anything, and only one whose installer may
// have written holds the host.
func TestInstallOnWaitingFails(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, tc := range installFails {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				was, disks := d.host().Status.Waiting, d.srv.Disks()
				d.install(decision)
				d.run(tc.at)
				tc.fail(d)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.note) {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				if got := d.srv.System(); got != tc.runs || d.srv.Count("reset") != 0 || d.srv.Count("arm") != 1 {
					t.Errorf("the server runs %s (%q)", got, d.srv.Effects())
				}
				if d.requests != 0 {
					t.Errorf("the ISP was asked %q", d.calls)
				}
				d.expectTruth(h)
				if strings.Contains(op.Message, "starts its old system") || strings.Contains(op.Message, "runs its old system") || strings.Contains(op.Message, startedOwn) {
					t.Errorf("the message: %s", op.Message)
				}
				if tc.name == "the installer fails" {
					if h.Spec.Hold == nil || h.Spec.Hold.Reason != v1alpha1.HoldInstall {
						t.Errorf("the hold is %+v", h.Spec.Hold)
					}
				} else {
					d.expectNotHeld(h)
					if d.srv.Count("install") != 0 {
						t.Errorf("the server saw %q", d.srv.Effects())
					}
					if tc.name != "another machine" {
						d.expectDataKept(disks)
					}
				}
				if tc.left == "" {
					d.expectWaitsOn(h, was)
					return
				}
				if w.State != v1alpha1.WaitingNotThere || w.Message != "an install that admin asked for "+tc.left && !strings.HasPrefix(w.Message, "an install that admin asked for "+tc.left+": ") ||
					w.By != "admin" || w.OperationID != op.ID {
					t.Errorf("the host says %+v, want %q", w, tc.left)
				}
				wrote, clean := strings.Contains(tc.left, "half-written"), "true"
				if wrote {
					clean = "unknown" // (the old system may be gone)
				}
				if (w.Runs == v1alpha1.WaitingRunsRescue) == wrote || w.ReadyAt != nil && !wrote || cleanWord(w.Clean) != clean {
					t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
				}
			})
		}
	}
}

// TestInstallOnWaitingRestarts stops meshi after each write, each request, and at
// each thing that happens to the server in an install on one that waits. It goes
// through each time: nothing in it is sent that meshi would not know of
// afterwards. Nothing resets the server, it is installed once, and it jumps into
// ump's rescue system once.
func TestInstallOnWaitingRestarts(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
			moved := len(d.srv.Effects())
			writes := d.diskWrites
			d.install(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			want := d.srv.Effects()
			stops := d.stops(1)
			for n := writes + 1; n <= d.diskWrites; n++ {
				stops[fmt.Sprintf("after disk write %d", n)] = func(d *rescueHost) { d.stopDiskWrite = n }
			}
			for _, e := range want[moved:] {
				stops["at "+e] = func(d *rescueHost) { d.stopEffect = e + " 1" }
			}
			if len(stops) < 25 {
				t.Fatalf("%d places to stop at", len(stops))
			}
			for name, stop := range stops {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
					stop(d)
					req := d.install(decision)
					h := d.run("")
					op, w := h.Status.LastOperation, h.Status.Waiting
					d.expectTruth(h)
					if d.stopDiskWrite == 0 && d.stopEffect == "" {
						d.expectStopped()
					} else if !d.stopped {
						t.Error("meshi did not stop")
					}
					if op.State != v1alpha1.OperationSucceeded || w.Message != "admin installed "+installProfile+" on it" || w.OperationID != req.ID {
						t.Errorf("ended %s at %s: %s; the host says %+v", op.State, op.Step, op.Message, w)
					}
					if got := d.srv.Effects(); !slices.Equal(got, want) {
						t.Errorf("the server saw %q, want %q", got, want)
					}
					if got := d.changes(); len(got) != 0 {
						t.Errorf("the ISP was asked %q", got)
					}
					if in := h.Status.Installs; len(in) != 1 {
						t.Errorf("installs %+v", in)
					}
				})
			}
		})
	}
}

// TestInstallOnWaitingFailsRestarts stops meshi after each write of an install
// that fails, or that somebody cancels, before the jump and after it. The server
// ends where it ends without that, the host says so, and nothing resets it.
func TestInstallOnWaitingFailsRestarts(t *testing.T) {
	s := needSuite(t)
	for _, tc := range installFails {
		switch tc.name {
		case "cancelled before the look", "ump's entry script fails", "cancelled as it jumps", "another machine", "the installer refuses", "the installer fails":
		default:
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fail := func(t *testing.T, stop int) *rescueHost {
				t.Helper()
				d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
				d.install(decision)
				d.run(tc.at)
				before := d.writes
				tc.fail(d)
				if stop > 0 {
					d.stopWrite = before + stop
				}
				d.run("")
				d.writes -= before
				return d
			}
			d := fail(t, 0)
			want := d.host()
			for n := 1; n <= d.writes; n++ {
				t.Run(fmt.Sprintf("after write %d", n), func(t *testing.T) {
					t.Parallel()
					d := fail(t, n)
					h := d.host()
					op, w := h.Status.LastOperation, h.Status.Waiting
					d.expectTruth(h)
					// (as in expectStopped: a server that boots faster takes fewer looks)
					if !d.stopped && n <= d.writes {
						t.Error("meshi did not stop")
					}
					// Disks that differ are recorded before the install ends: one that
					// goes on after that finds the decision changed, in other words.
					const nothing = "nothing was written"
					why, end, _ := strings.Cut(op.Message, "; cleanup: ")
					wantWhy, wantEnd, _ := strings.Cut(want.Status.LastOperation.Message, "; cleanup: ")
					if op.State != v1alpha1.OperationFailed || end != wantEnd ||
						why != wantWhy && (!strings.Contains(strings.ToLower(why), nothing) || !strings.Contains(strings.ToLower(wantWhy), nothing)) {
						t.Errorf("ended %s: %s; without a stop: %s", op.State, op.Message, want.Status.LastOperation.Message)
					}
					if w.State != want.Status.Waiting.State || w.Runs != want.Status.Waiting.Runs || w.Message != want.Status.Waiting.Message {
						t.Errorf("the host says %+v, without a stop %+v", w, want.Status.Waiting)
					}
					installs := 1
					if tc.name == "the installer fails" {
						// as on any other server, an installer whose failure is all that
						// was recorded runs once more
						installs = 2
					}
					if d.srv.System() != tc.runs || d.srv.Count("reset") != 0 || tc.left != "" && d.srv.Count("entry") != 1 || d.srv.Count("install") > installs || d.requests != 0 {
						t.Errorf("the server runs %s: %q; the ISP was asked %q", d.srv.System(), d.srv.Effects(), d.calls)
					}
					if (h.Spec.Hold == nil) != (want.Spec.Hold == nil) {
						t.Errorf("the hold is %+v, without a stop %+v", h.Spec.Hold, want.Spec.Hold)
					}
				})
			}
		})
	}
}
