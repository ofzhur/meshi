// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"cmp"
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
)

// TestInstallOverBlank: an install wrote to disks that looked empty, and nobody
// looked at them since: it failed while it wrote, or it went through and the look
// afterwards failed. Held or released, the host says why it counts as not looked at,
// or still what kept the last look from being made; it is not given to others by that
// old look, nor by a decision from it, as a release by an older meshi made one, and no
// install without a decision runs on it. A decision without a look is taken, and a new
// look ends it, whatever it finds.
func TestInstallOverBlank(t *testing.T) {
	s := needSuite(t)
	const refused = "an install wrote to the disks of node-1 since meshi last looked at them: "
	for _, tc := range []struct {
		name  string
		fails bool
		// reason is why a look failed that somebody asked for after the install.
		reason string
	}{
		{"it failed while it wrote", true, ""},
		{"it failed while it wrote, and so did a look after it", true, "the disks could not be read"},
		{"its look afterwards failed", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) {
				if tc.fails {
					o.Install = installtest.Fail
				}
			}})
			silent := d.silence()
			if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
			d.lookNow()
			failLook := func(reason string) {
				news := d.r.keepLook(context.Background(), d.r.patcher(), d.host(), "look-failed", &inspect.Look{Reason: reason}, "")
				d.setStatus(func(h *v1alpha1.MeshiHost) { news.apply(h, d.clock.Now()) })
				d.once()
			}
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Disks.Gate = true })
			d.once()
			if h := d.host(); h.Status.Phase != v1alpha1.HostAvailable {
				t.Fatalf("before the install: %s, %+v", h.Status.Phase, h.Status.Disks)
			}
			d.install(nil)
			if !tc.fails {
				d.run(v1alpha1.StepLookAfter)
				silent.Store(true)
			}
			h := d.run("")
			silent.Store(false)
			if op := h.Status.LastOperation; (op.State == v1alpha1.OperationFailed) != tc.fails || h.Spec.Hold == nil {
				t.Fatalf("ended %s: %s; the hold is %+v", op.State, op.Message, h.Spec.Hold)
			}
			if kept := d.s.hostDisks(t, d.key); (kept.Spec.Decision != nil) != tc.fails || kept.Status.Survey == nil {
				t.Fatalf("after the install meshi keeps the decision %+v, and the look %v", kept.Spec.Decision, kept.Status.Survey != nil)
			}

			if tc.reason != "" {
				failLook(tc.reason)
			}
			says := func(when string) {
				t.Helper()
				if sd := d.host().Status.Disks; sd == nil || sd.Word != v1alpha1.DisksNotLooked || sd.Reason != cmp.Or(tc.reason, hostdisks.WrittenSince) || sd.Sentence != "" || sd.At != nil || !sd.Gate {
					t.Errorf("%s the host says of its disks %+v", when, sd)
				}
			}
			d.once()
			says("held")

			// its disks are not freed by that look, also where the install's own
			// decision for empty disks is still there
			before := d.s.hostDisks(t, d.key)
			req := d.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseFree})
			h = d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Message != refused+"look at it first, or release it with disks=ask" || h.Spec.Hold == nil {
				t.Errorf("released with its disks free: %s: %s; the hold is %+v", op.State, op.Message, h.Spec.Hold)
			}
			if kept := d.s.hostDisks(t, d.key); !reflect.DeepEqual(kept.Spec, before.Spec) {
				t.Errorf("the release that was refused wrote %+v", kept.Spec)
			}

			d.ask(v1alpha1.ActionRelease, nil)
			h = d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Status.Phase != v1alpha1.HostPending || !strings.HasSuffix(op.Message, "node-1 is Pending") {
				t.Errorf("released: %s, %s: %s", h.Status.Phase, op.State, op.Message)
			}
			expectFree(t, h, metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, hostdisks.WrittenSince, v1alpha1.DecisionNone)
			if want := (&v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Reason: cmp.Or(tc.reason, hostdisks.WrittenSince), Gate: true}); !reflect.DeepEqual(h.Status.Disks, want) {
				t.Errorf("the host says of its disks %+v, want %+v", h.Status.Disks, want)
			}
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision != nil {
				t.Errorf("the decision is still there: %+v", kept.Spec.Decision)
			}

			effects := d.srv.Effects()
			d.install(nil)
			h = d.run("")
			if op := h.Status.LastOperation; !failedInCheck(op) || !strings.Contains(op.Message, refused+"look again, or decide without a look") {
				t.Errorf("installed again without a decision: %s: %s", op.State, op.Message)
			}
			d.expectEffects(effects...)
			d.expectNotHeld(h)

			// a decision from the old look frees nothing
			d.decideInstall(eraseWish)
			d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision.Free = true })
			d.once()
			h = d.host()
			expectFree(t, h, metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, hostdisks.WrittenSince, v1alpha1.DecisionFree)
			if h.Status.Phase != v1alpha1.HostPending {
				t.Errorf("free by the old look: %s", h.Status.Phase)
			}
			says("free by the old look,")

			// a person decides without a look, and a look fails: the old one is
			// not back
			for _, allow := range []string{umpdisks.AllowBlank, umpdisks.AllowAnything} {
				blind, _ := hostdisks.Make(nil, umpdisks.Wish{Way: umpdisks.WayErase, Allow: allow}, umpdisks.Machine{})
				text, err := hostdisks.Text(blind)
				if err != nil {
					t.Fatal(err)
				}
				d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
					k.Spec.Decision = &v1alpha1.DiskDecision{Text: text, Hash: blind.Hash(), Source: v1alpha1.DecisionByPerson, By: "user:anna", At: metav1.NewTime(d.clock.Now())}
				})
				d.once()
				tc.reason = "no answer in time"
				failLook(tc.reason)
				expectFree(t, d.host(), metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided)
				says("decided without a look, " + allow + ",")
			}
			d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil })

			// somebody looks again
			word, phase, reason := v1alpha1.DisksHasData, v1alpha1.HostPending, v1alpha1.DisksFreeUndecided
			d.clock.Add(time.Minute)
			if tc.fails {
				word, phase, reason = v1alpha1.DisksBlank, v1alpha1.HostAvailable, v1alpha1.DisksFreeBlank
			}
			if err := d.srv.SetDisks(lookedAgain(t, d.srv.Disks(), tc.fails)); err != nil {
				t.Fatal(err)
			}
			d.lookNow()
			d.once()
			h = d.host()
			if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Reason != reason || h.Status.Disks.Word != word || h.Status.Disks.Reason != "" || h.Status.Phase != phase {
				t.Errorf("looked at again: %s, %+v, %+v", h.Status.Phase, c, h.Status.Disks)
			}
		})
	}
}

// TestInstallAgainOverBlank: an install failed while it wrote to disks that looked
// empty, by its own decision for empty disks or by one that a person made from the look.
// The look counts no more, and that decision still does: an install again with it goes
// on over what the first one left.
func TestInstallAgainOverBlank(t *testing.T) {
	s := needSuite(t)
	for _, own := range []bool{true, false} {
		t.Run(map[bool]string{true: "its own decision", false: "a decision from the look"}[own], func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: cloudType, machine: func(o *installtest.Options) { o.Install = installtest.Fail }})
			if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
			d.lookNow()
			d.once()
			var decision *v1alpha1.DiskDecision
			by := "admin"
			if !own {
				decision, by = d.decideInstall(eraseWish), "anna"
			}
			first := d.install(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, halfNote) {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			d.once()
			h, kept := d.host(), d.s.hostDisks(t, d.key)
			if kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != first.ID {
				t.Fatalf("the decision is %+v", kept.Spec.Decision)
			}
			expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by "+by, v1alpha1.DecisionDecided)
			if sd := h.Status.Disks; sd.Word != v1alpha1.DisksNotLooked || sd.Reason != hostdisks.WrittenSince {
				t.Errorf("the host says of its disks %+v", sd)
			}

			d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
			d.install(kept.Spec.Decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded || d.srv.System() != installtest.SystemInstalled {
				t.Errorf("installed again: %s: %s; the server runs %s", op.State, op.Message, d.srv.System())
			}
		})
	}
}

// lookedAgain is a survey of the same disks, with nothing on them or with files.
func lookedAgain(t *testing.T, s *umpdisks.Survey, blank bool) *umpdisks.Survey {
	t.Helper()
	if blank {
		return blankSurvey(s)
	}
	return archiveSurvey(s)
}
