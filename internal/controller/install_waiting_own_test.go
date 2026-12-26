// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"slices"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of what a host says of the system on its server's disks after an
// install on one that waited in the rescue system: how that system ended as the
// server was moved there, and by which host keys meshi knows it. And of a move
// after such an install.

// cancelAt has the operation go on to this step, and somebody cancel it there.
func cancelAt(step string) func(*rescueHost) {
	return func(d *rescueHost) {
		d.t.Helper()
		d.run(step)
		d.removeRequest()
	}
}

// silentAfterJump has nothing answer once ump's entry script ran, until the test
// ends that (Cut).
func silentAfterJump(d *rescueHost) {
	d.stopEffect, d.atEffect = "entry 1", func() { d.srv.Cut(24 * time.Hour) }
}

// goesOffInImage has the server lose its power in ump's rescue system, and
// somebody cancel the install.
func goesOffInImage(d *rescueHost) {
	d.run(v1alpha1.StepCheckDisks)
	d.srv.PowerOff()
	d.removeRequest()
}

// waitedEnds are the ways in which an install ends on a server that waited in the
// rescue system.
var waitedEnds = []struct {
	name string
	// first is what happens before somebody asks for the install, and then what
	// happens in it.
	first, then func(*rescueHost)
	// says is what the host says in the end; "" where the server waits on.
	says string
	runs v1alpha1.WaitingRuns
	// clean is whether the host still says that the old system shut down, noKeys
	// that it has that one's host keys no more, and off that the server went off
	// in a rescue system.
	clean       string
	noKeys, off bool
}{
	{name: "it goes through", says: "admin installed " + installProfile + " on it", clean: "unknown", noKeys: true},
	{name: "cancelled before the jump", then: cancelAt(v1alpha1.StepLoadImage), clean: "true"},
	{
		name: "cancelled in ump's rescue system", then: cancelAt(v1alpha1.StepCheckDisks),
		says: "an install that admin asked for was cancelled, and " + leftInImage, runs: v1alpha1.WaitingRunsRescue, clean: "true",
	},
	{
		name: "nothing answers after the jump", then: silentAfterJump,
		says: "an install that admin asked for failed, and nothing answers there: look at it at its provider, and check again", runs: v1alpha1.WaitingRunsUnknown, clean: "unknown",
	},
	{
		name: "it goes off in ump's rescue system", then: goesOffInImage,
		says: "an install that admin asked for was cancelled, and it is off: switch it on, or have it wait there again", clean: "unknown", off: true,
	},
	{
		name: "somebody switches it off and on after the jump", then: func(d *rescueHost) {
			goesOffInImage(d)
			d.srv.PowerOn()
			d.expectServer(installtest.SystemRunning)
		},
		says: "an install that admin asked for was cancelled, and its own system runs again", clean: "unknown",
	},
	{
		name: "the installer fails", then: installerEnds(installtest.Fail),
		says: "an install that admin asked for failed, and its disks may be half-written", clean: "unknown",
	},
	{
		// nobody knows what ran before the reset
		name: "it is reset after a silence, and cancelled", first: func(d *rescueHost) { d.srv.Cut(24 * time.Hour) }, then: func(d *rescueHost) {
			d.stopEffect, d.atEffect = "reset 1", func() { d.srv.Cut(0) }
			cancelAt(v1alpha1.StepCheckDisks)(d)
		},
		says: "an install that admin asked for was cancelled, and left it in the rescue system that it had started: " + notReadyThere, runs: v1alpha1.WaitingRunsRescue, clean: "unknown",
	},
	{
		// the rescue system that the server waited in answers until the reset
		name: "it is reset for a new key, and cancelled", first: func(d *rescueHost) { d.setKey(d.key.Namespace, false) }, then: cancelAt(v1alpha1.StepCheckDisks),
		says: "an install that admin asked for was cancelled, and left it in the rescue system that it had started: " + notReadyThere, runs: v1alpha1.WaitingRunsRescue, clean: "true",
	},
	{name: "a system came up that nobody knows", first: (*rescueHost).reinstalled, says: strangerText, clean: "unknown"},
	{
		name: "its own system ran again, and it is cancelled", first: (*rescueHost).restarts, then: cancelAt(v1alpha1.StepCheckDisks),
		says: "it restarted: its own system runs again", clean: "unknown",
	},
}

// TestInstallOnWaitingOwnSystem: that the system on the disks shut down before the
// server was moved into the rescue system is said for as long as the server is in
// one and that system did not run since, and its host keys are known until another
// one is in its place.
func TestInstallOnWaitingOwnSystem(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, tc := range waitedEnds {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				was := d.host().Status.Waiting
				if cleanWord(was.Clean) != "true" || !sameStrings(was.OwnKeys, d.ownKeys()) {
					t.Fatalf("before it the host says %+v", was)
				}
				if tc.first != nil {
					tc.first(d)
				}
				d.install(decision)
				if tc.then != nil {
					tc.then(d)
				}
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if tc.says == "" {
					d.expectWaitsOn(h, was)
				} else if w.State != v1alpha1.WaitingNotThere || w.Message != tc.says || w.Runs != tc.runs {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
				}
				keys := was.OwnKeys
				if tc.noKeys {
					keys = nil
				}
				if cleanWord(w.Clean) != tc.clean || !sameStrings(w.OwnKeys, keys) || w.WentOff != tc.off {
					t.Errorf("clean: %s, went off: %t, host keys %q; want %s, %t, %q", cleanWord(w.Clean), w.WentOff, w.OwnKeys, tc.clean, tc.off, keys)
				}
				d.srv.Cut(0)
				d.expectTruth(h)
			})
		}
	}
}

// TestMoveAfterInstallOnWaiting: somebody moves a server into the rescue system on
// which such an install ended. In ump's there is nothing to shut down. Where nobody
// knows which system runs, it is asked, and one of its own is shut down first, and
// is reset only where a person decided that its disks may go.
func TestMoveAfterInstallOnWaiting(t *testing.T) {
	s := needSuite(t)
	withdrawn := func(d *rescueHost) {
		d.changeDisks(func(h *v1alpha1.MeshiHostDisks) { h.Spec.Decision = nil })
	}
	ownRuns := func(d *rescueHost) {
		d.srv.Cut(0)
		d.restarts()
	}
	inImage := "reset: " + installtest.SystemImage
	for _, tc := range []struct {
		name string
		// end is how the install ends, and since what happens after it.
		end, since func(*rescueHost)
		switched   []string
		clean      string
		// fails: the server runs on, and the move fails.
		fails bool
	}{
		{name: "in ump's rescue system", end: cancelAt(v1alpha1.StepCheckDisks), since: withdrawn, switched: []string{inImage}, clean: "true"},
		{name: "off", end: goesOffInImage, since: withdrawn, switched: []string{"start: off"}, clean: "unknown"},
		{
			name: "nobody knows, and ump's rescue system runs", end: silentAfterJump, since: func(d *rescueHost) { withdrawn(d); d.srv.Cut(0) },
			switched: []string{inImage}, clean: "unknown",
		},
		{
			name: "nobody knows, and its own system runs", end: silentAfterJump, since: func(d *rescueHost) { withdrawn(d); ownRuns(d) },
			switched: []string{"press: running", "start: off"}, clean: "true",
		},
		{
			name: "its own system does not shut down", end: silentAfterJump, since: func(d *rescueHost) { withdrawn(d); ownRuns(d); d.ignoreButton(true) },
			switched: []string{"press: running"}, clean: "unknown", fails: true,
		},
		{
			name: "the same, and the decision holds", end: silentAfterJump, since: func(d *rescueHost) { ownRuns(d); d.ignoreButton(true) },
			switched: []string{"press: running", "reset: running"}, clean: "false",
		},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				keys := d.ownKeys()
				d.install(decision)
				tc.end(d)
				d.run("")
				d.stopped, d.stopEffect, d.atEffect = false, "", nil
				tc.since(d)
				d.clock.Add(time.Minute)
				d.mu.Lock()
				d.switched = nil
				d.mu.Unlock()
				d.move(v1alpha1.ThenWait)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if got := d.asked(); !slices.Equal(got, tc.switched) {
					t.Errorf("the provider was asked for %q, want %q", got, tc.switched)
				}
				if tc.fails != (op.State == v1alpha1.OperationFailed) || tc.fails == (w.State == v1alpha1.WaitingReady) || cleanWord(w.Clean) != tc.clean || !sameStrings(w.OwnKeys, keys) {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
				}
				if tc.fails {
					d.expectServer(installtest.SystemRunning)
				}
				d.expectTruth(h)
			})
		}
	}
}
