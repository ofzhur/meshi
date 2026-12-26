// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The walks of waiting_walks_test.go on servers whose data is to be kept. After
// each event somebody may ask for an install that keeps it, which ends before it
// writes, at times after somebody started the server from its disks and reset it into
// the ISP's rescue system: it is refused, somebody uses the disks in the rescue system, the old
// system did not unmount them cleanly, or somebody cancels it. At the end of each
// walk such an install replaces the system, or its installer fails, and the next
// one goes on.

// usualKeepWalks are the seeds of a usual run of them. In the last two somebody takes
// the decision back that the data is to be kept, meshi moves the server back that
// restarts then, and they decide so again while that move runs, or after it.
var usualKeepWalks = []uint64{1, 2, 3, 4, 5, 6, 10266, 10228}

// TestWaitingWalksKeep: whatever happened to a server that waited, an install that
// keeps the data loses none of it, and cuts off no system that runs.
func TestWaitingWalksKeep(t *testing.T) {
	walks(t, usualKeepWalks, func(s *testSuite, t *testing.T, seed uint64) *walk { return s.walk(t, seed, true) })
}

// What an install that keeps the data meets in the rescue system that the server
// waits in.
const (
	usedAtLook = "somebody mounted a volume there"
	usedAtJump = "somebody mounts a volume there right before the jump"
	foundDirty = "its old root was not unmounted cleanly"
)

// triesToKeep has somebody ask for an install that keeps the data in some of the
// events, which ends before it writes, and some time go by.
func (w *walk) triesToKeep() {
	w.t.Helper()
	if w.host().Spec.Hold != nil || w.IntN(2) == 0 {
		return
	}
	meets := oneOf(w, "", "", usedAtLook, usedAtJump, foundDirty)
	what := "an install that keeps the data"
	if meets != "" {
		what += ", and " + meets
	}
	settled := w.changesSetting()
	if w.IntN(4) == 0 && w.byHand() {
		what += ", after somebody reset the server into the ISP's rescue system by hand"
	}
	before := w.srv.Disks()
	w.keepsThere(meets, func() {
		w.cancelled(what, w.asksForInstall, v1alpha1.StepLook, v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks, v1alpha1.StepTakeDecision)
	})
	if got := sameThings(before, w.srv.Disks(), replacedVolumes); !slices.Equal(got, replacedVolumes) {
		w.bad(dataStays, "unchanged are only %q of what it would replace, and it was to end before that", got)
	}
	settled()
	w.expectPhase()
	w.clock.Add(oneOf(w, time.Second, time.Minute, 6*time.Minute))
}

// byHand is somebody who starts the server from its disks at the ISP, and resets it
// into the ISP's rescue system there, with the account's key: its own system ran, and
// was cut off, and nobody at meshi saw that. Not where the server is off, nor in the
// walks whose rescue systems do not say that they run from memory: that is all that
// tells meshi so of this one.
func (w *walk) byHand() bool {
	w.t.Helper()
	if !w.meddled || w.runs() == installtest.SystemOff {
		return false
	}
	w.atISP(resetsIt)
	if _, err := w.srv.Arm([]string{w.pub.Line}); err != nil {
		w.t.Fatal(err)
	}
	w.atISP(resetsIt)
	w.unnoticed, w.unseen = true, w.runningIn()
	w.inUse = w.asSaid(w.host())
	return true
}

// dataStays is the rule of these walks.
const dataStays = "what an install that keeps the data does"

// keepsThere has an install that keeps the data run, which meets something in the
// rescue system that the server waits in, and checks what it did to the server.
//
// The rules: what the decision keeps is as before, whatever happened and however
// it ended. An install that says that it did not restart the server did nothing to
// it. It jumps from the rescue system that the server waited in only where the old
// system shut down before, as far as anybody could know, and where nothing uses the
// disks there. Where the host says that the server waits ready and that its old
// system shut down, and that is so, it does start there. And nothing is left on a
// server that waits on.
func (w *walk) keepsThere(meets string, do func()) {
	w.t.Helper()
	before, was, effects := w.srv.Disks(), w.host(), len(w.srv.Effects())
	asked, ready, in := len(w.asked()), w.inPinned(was.Status.Waiting), w.runningIn()
	ended := w.ended()
	switch meets {
	case usedAtLook:
		w.inUseAt(inspect.DiskUseCommand, []string{inspect.UseMount, "/dev/mapper/data-pg", "ext4", "/mnt"})
	case usedAtJump:
		w.inUseAt(inspect.HoldDisksCommand, []string{inspect.UseMount, "/dev/mapper/data-pg", "ext4", "/mnt"})
	case foundDirty:
		w.inUseAt(inspect.DiskUseCommand, uncleanOf(w.t, installtest.LVMSurvey(), "system/root"))
	}
	do()
	w.inUseAt("")
	h := w.host()
	op, saw := h.Status.LastOperation, w.srv.Effects()[effects:]
	if op.Action != v1alpha1.ActionInstall {
		return // (the host refused it before it began)
	}
	if got, want := sameThings(before, w.srv.Disks(), keptVolumes), sameThings(before, before, keptVolumes); !slices.Equal(got, want) {
		w.bad(dataStays, "unchanged are only %q of %q", got, want)
	}
	entry, arm := slices.Index(saw, "entry"), slices.Index(saw, "arm")
	jumped := entry >= 0 && (arm < 0 || entry < arm)
	var did []string
	for _, what := range w.asked()[asked:] {
		if !strings.Contains(what, bySomebody) {
			did = append(did, what)
		}
	}
	if op.State == v1alpha1.OperationFailed && strings.Contains(op.Message, "was not restarted") && (len(did) > 0 || entry >= 0) {
		w.bad(dataStays, "%q, and the ISP was asked %q, the server saw %q", op.Message, did, saw)
	}
	half := v1alpha1.HalfWritten(was)
	switch {
	case half:
	case jumped && meets != "":
		w.bad(dataStays, "it jumped from the rescue system that the server waited in, and %s", meets)
	case jumped && ended != pressed && ended != wasUnseen:
		w.bad(dataStays, "it jumped from the rescue system that the server waited in, and the old system ended by %s", ended)
	case jumped || w.byISP != "" || !ready || in == w.unseen:
	case v1alpha1.KeepsThere(was) && was.Status.Waiting.Key != w.pub.SHA256:
		// (that rescue system lets the account's old key in alone)
	case v1alpha1.KeepsThere(was) && meets == "" && op.State == v1alpha1.OperationFailed && !strings.Contains(op.Message, "cancelled"):
		w.bad(dataStays, "the server waited ready, and it ended: %s", op.Message)
	case !v1alpha1.KeepsThere(was) && len(did) > 0:
		w.bad(dataStays, "the old system did not shut down as far as the host said, and the ISP was asked %q", did)
	}
	if w.byISP == "" && w.holds() {
		w.bad(dataStays, "the rescue system that the server waits in writes to no disk any more")
	}
}

// expectWords checks what the host says of a decision that keeps the data, once its
// controller looked at it as the manager has it do: after an operation, and after a
// write that changes whether an install can start where the server is.
func (w *walk) expectWords(h *v1alpha1.MeshiHost) {
	w.t.Helper()
	if !w.keeps {
		return
	}
	if w.noted == nil || w.noted.Status.LastOperation.ID != h.Status.LastOperation.ID || keepsElsewhere().Update(event.UpdateEvent{ObjectOld: w.noted, ObjectNew: h}) {
		w.reconcile()
		h = w.host()
	}
	w.noted = h
	kept, err := w.r.hostDisks(context.Background(), h)
	if err != nil {
		w.t.Fatal(err)
	}
	c, want := v1alpha1.DisksFreeCondition(h), hostdisks.Free(h, kept, w.clock.Now())
	if want.Reason == v1alpha1.DisksFreeKeepsData && (c == nil || c.Message != want.Message) {
		w.bad(dataStays, "the host says of its disks %+v, want %q", c, want.Message)
	}
}

// installsKeeping is installs for a server whose data is to be kept. Where the
// install says that the server has to start from its disks first, somebody does
// that, and installs; where the installer failed, somebody installs again.
func (w *walk) installsKeeping() {
	w.t.Helper()
	settled, what := w.changesSetting(), "an install that keeps the data"
	how := oneOf(w, installtest.Succeed, installtest.Succeed, installtest.Refuse, installtest.Fail)
	if how != installtest.Succeed {
		installerEnds(how)(w.rescueHost)
		what += ", and the installer ends with " + string(how)
	}
	install := func(what string) *v1alpha1.OperationStatus {
		w.keepsThere("", func() { w.operation(what, func() { w.asksForInstall(); w.run("") }) })
		w.expectPhase()
		w.clock.Add(time.Minute)
		return w.host().Status.LastOperation
	}
	op := install(what)
	settled()
	if !w.t.Failed() && op.State == v1alpha1.OperationFailed && strings.Contains(op.Message, v1alpha1.ThenInstall) && !w.unnoticed {
		w.operation("a move and back", func() { w.move(v1alpha1.ThenBack); w.run("") })
		w.clock.Add(time.Minute)
		op = install(what + ", from its disks")
	}
	installerEnds(installtest.Succeed)(w.rescueHost)
	if h := w.host(); !w.t.Failed() && v1alpha1.HalfWritten(h) {
		there := w.runningIn()
		if w.IntN(3) == 0 {
			w.atProvider()
		}
		stays := there != "" && w.runningIn() == there
		if op = install("an install that keeps the data once more"); stays && w.byISP == "" && op.State != v1alpha1.OperationSucceeded {
			w.bad(dataStays, "the server was still in ump's rescue system, and it ended: %s", op.Message)
		}
	}
	if !w.t.Failed() {
		w.releases()
	}
}
