// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The tests of an install on a server that waits in the rescue system.

// waitingInstallHost is an installHost whose server waits in the rescue system,
// where its disks were looked at, with a decision about them.
func (s *testSuite) waitingInstallHost(t *testing.T, typ v1alpha1.ProviderType, wish umpdisks.Wish, disks *umpdisks.Survey) (*rescueHost, *v1alpha1.DiskDecision) {
	t.Helper()
	d := s.installHost(t, rescueSetup{typ: typ, machine: func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line == inspect.LookCommand && c.System == installtest.SystemRescue {
				// the machine answers ump's script itself
				c.Line = umpdisks.Command
				return 0, false
			}
			return exec(c)
		}
	}})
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

var eraseWish = umpdisks.Wish{Way: umpdisks.WayErase}

// TestInstallOnWaiting: an install that erases goes through on a server that
// waits in the rescue system as on any other: it looks at the disks there first,
// restarts the server once more, and the host says before that who took the
// server out.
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
			d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
			moved := len(d.srv.Effects())
			req := d.install(decision)
			h := d.run(v1alpha1.StepEnterProviderRescue)
			if w := h.Status.Waiting; w.State != v1alpha1.WaitingReady || !strings.Contains(h.Status.LastOperation.Progress, "the disks are as decided") && len(d.srv.Effects()) != moved {
				t.Errorf("before the restart the host says %+v; %s; the server saw %q", w, h.Status.LastOperation.Progress, d.srv.Effects())
			}
			d.stopEffect, d.atEffect = "reset 2", func() {
				if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != "an install runs, asked for by admin" || w.OperationID != req.ID || w.By != "admin" {
					t.Errorf("at the reset the host says %+v", w)
				}
			}
			h = d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationSucceeded || !d.stopped {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			if got := d.srv.System(); got != installtest.SystemInstalled {
				t.Errorf("the server runs %s", got)
			}
			if got, want := d.srv.Effects()[moved:], other.srv.Effects(); !slices.Equal(got, want) {
				t.Errorf("the server saw %q, and one that did not wait %q", got, want)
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
		})
	}
}

// TestInstallOnWaitingDisksChanged: a disk that changed since the decision is
// seen in the rescue system that the server waits in: nothing is restarted, and
// the server waits on.
func TestInstallOnWaitingDisksChanged(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	survey := d.srv.Disks()
	survey.Disks[1].IDs = []umpdisks.Identity{{Kind: umpdisks.IDNAA, Value: "5000c500a1b2c3ff"}, {Kind: umpdisks.IDSerialVPD, Value: "zc1zyxwv"}}
	if err := d.srv.SetDisks(survey); err != nil {
		t.Fatal(err)
	}
	effects := d.srv.Effects()
	d.install(decision)
	h := d.run("")
	op, w := h.Status.LastOperation, h.Status.Waiting
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "Nothing was written and node-1 was not restarted. Since anna decided: ") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.Effects(); !slices.Equal(got, effects) || w.State != v1alpha1.WaitingReady || len(waitingHistory(h)) != 1 {
		t.Errorf("the server saw %q; the host says %+v", got, w)
	}
	d.expectTruth(h)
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

// TestInstallOnWaitingFails: an install that fails, or that somebody cancels,
// on a server that waited in the rescue system: nothing starts it from its
// disks, and the host says how it was left. Before the reset it waits on.
func TestInstallOnWaitingFails(t *testing.T) {
	s := needSuite(t)
	const asked = "an install that admin asked for "
	for _, tc := range []struct {
		name string
		at   string
		fail func(*rescueHost)
		// left is what the host says, "" where the server waits on; runs is
		// the system that runs then.
		left, runs string
	}{
		{"cancelled in the check", v1alpha1.StepCheck, (*rescueHost).removeRequestOf, "", installtest.SystemRescue},
		{"cancelled before the look", v1alpha1.StepLook, (*rescueHost).removeRequestOf, "", installtest.SystemRescue},
		{"cancelled before the arm", v1alpha1.StepEnterProviderRescue, (*rescueHost).removeRequestOf, "", installtest.SystemRescue},
		{"the ISP refuses the reset", v1alpha1.StepEnterProviderRescue, func(d *rescueHost) { d.refuse("/reset/", "") }, "", installtest.SystemRescue},
		{
			"cancelled in the fresh rescue system", v1alpha1.StepLoadImage, (*rescueHost).removeRequestOf,
			asked + "was cancelled, and left it in the rescue system that it had started: make it ready again, or start it from its disks", installtest.SystemRescue,
		},
		{
			"cancelled in ump's rescue system", v1alpha1.StepCheckDisks, (*rescueHost).removeRequestOf,
			asked + "was cancelled, and ", installtest.SystemImage,
		},
		{
			"another machine", v1alpha1.StepCheckDisks, func(d *rescueHost) {
				survey := d.srv.Disks()
				survey.Machine.UUID = "0b1c2d3e-4f50-4617-8293-a4b5c6d7e8f9"
				if err := d.srv.SetDisks(survey); err != nil {
					d.t.Fatal(err)
				}
			}, asked + "failed, and ", installtest.SystemImage,
		},
		{
			"the installer fails", v1alpha1.StepRunInstaller, func(d *rescueHost) {
				d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Fail })
			}, asked + "failed, and its disks may be half-written", installtest.SystemImage,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
			was := d.host().Status.Waiting
			d.install(decision)
			d.run(tc.at)
			tc.fail(d)
			h := d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationFailed {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			if got := d.srv.System(); got != tc.runs {
				t.Errorf("the server runs %s (%q)", got, d.srv.Effects())
			}
			d.expectTruth(h)
			if n := d.srv.Count("reset"); n > 2 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			if tc.left == "" {
				if w.State != v1alpha1.WaitingReady || w.HostKey != was.HostKey || !w.Since.Equal(&was.Since) || d.srv.Count("reset") != 1 {
					t.Errorf("the host says %+v, before %+v; the server saw %q", w, was, d.srv.Effects())
				}
				return
			}
			if w.State != v1alpha1.WaitingNotThere || !strings.HasPrefix(w.Message, tc.left) || w.By != "admin" || w.OperationID != op.ID {
				t.Errorf("the host says %+v, want %q", w, tc.left)
			}
			if tc.runs == installtest.SystemImage && strings.Contains(w.Message, "own system") {
				t.Errorf("the host says %q", w.Message)
			}
			if strings.Contains(op.Message, "starts its old system") || strings.Contains(op.Message, "runs its old system") {
				t.Errorf("the message: %s", op.Message)
			}
		})
	}
}

// TestInstallOnWaitingRestarts stops meshi after each write and each request of
// an install on a server that waits: it goes through, or fails, and never
// starts the old system.
func TestInstallOnWaitingRestarts(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	d.install(decision)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	stops := d.stops(1)
	if len(stops) < 15 {
		t.Fatalf("%d places to stop at", len(stops))
	}
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
			stop(d)
			d.install(decision)
			h := d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			d.expectTruth(h)
			d.expectStopped()
			if n := d.srv.Count("reset"); n > 2 || d.srv.Count("install") > 1 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			want := "admin installed " + installProfile + " on it"
			if op.State != v1alpha1.OperationSucceeded {
				if !d.lostAnswer() && !strings.Contains(op.Message, "look at the server") {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				want = "an install that admin asked for failed, and "
				if w.State == v1alpha1.WaitingReady {
					want = readyText
				}
			}
			if !strings.HasPrefix(w.Message, want) {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
			if d.srv.System() == installtest.SystemRunning {
				t.Errorf("the server runs its old system: %q", d.srv.Effects())
			}
			if p := fmt.Sprint(d.restarted); strings.Contains(p, "poweroff") {
				t.Errorf("the server was switched off: %s", p)
			}
		})
	}
}
