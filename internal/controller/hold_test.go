// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/testenv"
)

// lastEntries are the last n entries of a host's history, in a line each.
func lastEntries(h *v1alpha1.MeshiHost, n int) []string {
	var out []string
	for _, e := range h.Status.History[max(0, len(h.Status.History)-n):] {
		out = append(out, strings.TrimSpace(strings.Join([]string{e.Type, string(e.Phase), e.Action, e.State, e.By, e.Message}, " ")))
	}
	return out
}

// TestHoldAndRelease: a person leaves a server alone and another one
// releases it: spec.hold, the phase, the history and the audit events, on
// a host of each phase that takes a hold, and on one whose account is
// paused or gone. Nothing asks the server or the provider anything.
func TestHoldAndRelease(t *testing.T) {
	inMaintenance := func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }
	for _, tc := range []struct {
		name string
		// prepare changes the world before the hold; phase is the host's
		// without the hold, held the one with it.
		prepare func(g *gate)
		note    string
		phase   v1alpha1.HostPhase
		held    v1alpha1.HostPhase
	}{
		{name: "an Available host", note: "runs the old shop", phase: v1alpha1.HostAvailable},
		{name: "without a note", phase: v1alpha1.HostAvailable},
		{name: "a Pending host", note: "x", phase: v1alpha1.HostPending, prepare: func(g *gate) {
			g.setHost(101, func(h *v1alpha1.MeshiHost) { setAcquired(h, v1alpha1.AcquiredWaiting, "waits", g.clock.Now()) })
		}},
		{name: "a host in maintenance", note: "x", phase: v1alpha1.HostMaintenance, prepare: func(g *gate) { g.changeHost(101, inMaintenance) }},
		{name: "a Missing host", note: "x", phase: v1alpha1.HostMissing, held: v1alpha1.HostMissing, prepare: func(g *gate) {
			g.cloud.RemoveServer(101)
			g.sync()
		}},
		{name: "a paused account", note: "x", phase: v1alpha1.HostAvailable, prepare: func(g *gate) {
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
		}},
		{name: "an account that is gone", note: "x", phase: v1alpha1.HostAvailable, prepare: func(g *gate) {
			if err := g.c.Delete(context.Background(), g.account()); err != nil {
				g.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := tc.held
			if held == "" {
				held = v1alpha1.HostHeld
			}
			g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
			g.discover(101)
			if tc.prepare != nil {
				tc.prepare(g)
			}
			g.run(101)
			before := g.host(101)
			if before.Status.Phase != tc.phase {
				t.Fatalf("phase %s before the hold, want %s", before.Status.Phase, tc.phase)
			}
			g.cloud.ResetRequests()
			g.asked = nil

			var params map[string]string
			if tc.note != "" {
				params = map[string]string{v1alpha1.ParamNote: tc.note}
			}
			req := g.ask(101, v1alpha1.ActionHold, params)
			g.run(101)
			h := g.host(101)
			want := v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, OperationID: req.ID, By: "ops", Note: tc.note}
			if h.Spec.Hold == nil {
				t.Fatalf("no hold; last operation %+v", h.Status.LastOperation)
			}
			if at := h.Spec.Hold.At; at == nil || !at.Time.Equal(g.clock.Now()) {
				t.Errorf("held at %v, want %v", at, g.clock.Now())
			}
			if got := *h.Spec.Hold; got.Reason != want.Reason || got.OperationID != want.OperationID || got.By != want.By || got.Note != want.Note {
				t.Errorf("hold %+v, want %+v", got, want)
			}
			if h.Status.Phase != held {
				t.Errorf("phase %s with the hold, want %s", h.Status.Phase, held)
			}
			msg := "left alone: it is in use"
			if tc.note != "" {
				msg = "left alone: " + tc.note
			}
			entries := []string{"Operation  hold Succeeded ops " + msg}
			if held != tc.phase {
				entries = append(entries, "Phase Held")
			}
			if got := lastEntries(h, len(entries)); !slices.Equal(got, entries) {
				t.Errorf("history %q, want %q", got, entries)
			}

			g.clock.Add(24 * time.Hour)
			req = g.ask(101, v1alpha1.ActionRelease, nil)
			g.run(101)
			h = g.host(101)
			if h.Spec.Hold != nil || h.Status.Phase != tc.phase {
				t.Errorf("after the release: hold %+v, phase %s, want %s", h.Spec.Hold, h.Status.Phase, tc.phase)
			}
			msg = fmt.Sprintf("released: the disks are kept; node-101 is %s", tc.phase)
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || op.Message != msg {
				t.Errorf("last operation %+v, want %q", op, msg)
			}
			entries = []string{"Operation  release Succeeded ops " + msg}
			if held != tc.phase {
				entries = append(entries, "Phase "+string(tc.phase))
			}
			if got := lastEntries(h, len(entries)); !slices.Equal(got, entries) {
				t.Errorf("history %q, want %q", got, entries)
			}

			var audited []string
			for _, e := range g.audit.Named(audit.OperationSucceeded) {
				audited = append(audited, e.Details["action"])
			}
			if !slices.Equal(audited, []string{"hold", "release"}) {
				t.Errorf("audited %q", audited)
			}
			if len(g.asked) != 0 || g.cloud.TotalRequests() != 0 {
				t.Errorf("logged in to %v and asked the provider %d times", g.asked, g.cloud.TotalRequests())
			}
			if g.requested(101) != "" {
				t.Errorf("still requested: %s", g.requested(101))
			}
			// The Acquired condition is as before: neither touches it.
			if a, b := v1alpha1.AcquiredCondition(before), v1alpha1.AcquiredCondition(h); *a != *b {
				t.Errorf("acquired %+v, was %+v", b, a)
			}
		})
	}
}

// TestHoldRefused: a request that came past the API (with kubectl) on a
// host that does not take it fails and says why, and leaves spec.hold as
// it was; a release of a host nobody holds does nothing.
func TestHoldRefused(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	alices := &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, OperationID: "alices", By: "user:alice", At: &at, Note: "hers"}
	for _, tc := range []struct {
		name, action string
		change       func(h *v1alpha1.MeshiHost)
		state        v1alpha1.OperationState
		want         string
	}{
		{"hold of a claimed host", v1alpha1.ActionHold, func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
		}, v1alpha1.OperationFailed, "node-101 is claimed by meshimachine clusters/worker-1: what is on it is the cluster's"},
		{"hold of a held host", v1alpha1.ActionHold, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = alices.DeepCopy() },
			v1alpha1.OperationFailed, "alice left node-101 alone on 30 Nov: it is in use"},
		{"hold of a host held after an install", v1alpha1.ActionHold, func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, By: "user:alice"}
		}, v1alpha1.OperationFailed, "node-101 is held after an install by alice"},
		{"hold of an archived host", v1alpha1.ActionHold, func(h *v1alpha1.MeshiHost) {
			h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare", ArchivedAt: at}
		}, v1alpha1.OperationFailed, "the host is archived"},
		{"release of a host nobody holds", v1alpha1.ActionRelease, func(*v1alpha1.MeshiHost) {},
			v1alpha1.OperationSucceeded, "not held any more: the disks are kept; node-101 is Available"},
		{"release of a claimed host", v1alpha1.ActionRelease, func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
		}, v1alpha1.OperationFailed, "node-101 is claimed by meshimachine clusters/worker-1: what is on it is the cluster's"},
		{"release of a hold set with kubectl", v1alpha1.ActionRelease, func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse}
		}, v1alpha1.OperationSucceeded, "released: the disks are kept; node-101 is Available"},
		{"release of a hold of a later release", v1alpha1.ActionRelease, func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: "Audit", By: "user:alice"}
		}, v1alpha1.OperationSucceeded, "released: the disks are kept; node-101 is Available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
			g.discover(101)
			g.changeHost(101, tc.change)
			before := g.host(101).Spec.Hold
			g.ask(101, tc.action, nil)
			g.run(101)
			h := g.host(101)
			if op := h.Status.LastOperation; op.Action != tc.action || op.State != tc.state || !strings.Contains(op.Message, tc.want) {
				t.Errorf("last operation %+v, want %s with %q", op, tc.state, tc.want)
			}
			if tc.action == v1alpha1.ActionRelease {
				before = nil
			}
			if got := h.Spec.Hold; (got == nil) != (before == nil) || got != nil && (got.Reason != before.Reason || got.OperationID != before.OperationID || got.By != before.By) {
				t.Errorf("hold %+v, want %+v", got, before)
			}
		})
	}
}

// TestHoldNotWritten: a hold or a release whose write the API server did
// not take fails, and the host keeps the phase it had.
func TestHoldNotWritten(t *testing.T) {
	g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(101)
	// run has the host controller run the request; removing the request
	// fails too then, and the next reconcile does that.
	run := func(action string) *v1alpha1.MeshiHost {
		t.Helper()
		g.ask(101, action, nil)
		g.failPatch = cloudHost(101)
		_, err := g.hosts.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(101)}})
		g.failPatch = ""
		if err == nil {
			t.Errorf("%s: the request was removed", action)
		}
		h := g.host(101)
		if op := h.Status.LastOperation; op.Action != action || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the API server did not answer") {
			t.Errorf("last operation %+v", op)
		}
		g.run(101)
		return h
	}
	if h := run(v1alpha1.ActionHold); h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable {
		t.Errorf("after the failed hold: hold %+v, phase %s", h.Spec.Hold, h.Status.Phase)
	}
	g.ask(101, v1alpha1.ActionHold, nil)
	g.run(101)
	if h := run(v1alpha1.ActionRelease); h.Spec.Hold == nil || h.Status.Phase != v1alpha1.HostHeld {
		t.Errorf("after the failed release: hold %+v, phase %s", h.Spec.Hold, h.Status.Phase)
	}
}

// TestHoldOfAPausedAccount: a hold runs while the account is paused; a
// power action of the held host, which a person may ask for, waits for the
// account as ever and runs then.
func TestHoldOfAPausedAccount(t *testing.T) {
	g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(101)
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
	g.ask(101, v1alpha1.ActionHold, nil)
	g.run(101)
	g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredNotRequired)
	g.ask(101, v1alpha1.ActionPowerOff, nil)
	g.run(101)
	if op := g.host(101).Status.LastOperation; op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "is paused") {
		t.Errorf("last operation %+v, want waiting for the account", op)
	}
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false })
	g.run(101)
	h := g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredNotRequired)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Status.Power != v1alpha1.PowerOff {
		t.Errorf("last operation %+v, power %s", op, h.Status.Power)
	}
}

// TestHeldHostsAreLeftOut: nothing meshi starts by itself takes a held
// host: not the sync's inspections, not the acquisitions it asks for,
// neither of which it asked for before the hold. A person's inspect and
// acquire still run, and the host stays held.
func TestHeldHostsAreLeftOut(t *testing.T) {
	t.Run("inspections", func(t *testing.T) {
		g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) {
			a.Spec.Acquisition = nil
			a.Spec.Inspection.Auto = true
		}, nil)
		g.sync()
		g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} })
		g.run(101)
		g.run(102)
		g.sync()
		if got := g.requestedOf(101, 102); !slices.Equal(got, []int{102}) {
			t.Fatalf("requested of %v, want the host nobody holds", got)
		}
		if h := g.host(101); inspectionDue(h, g.clock.Now()) {
			t.Error("an inspection of a held host is due")
		}
		g.ask(101, v1alpha1.ActionInspect, nil)
		g.run(101)
		if h := g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredNotRequired); h.Status.Hardware == nil || h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH {
			t.Errorf("a person's inspection read %+v; last operation %+v", h.Status.Hardware, h.Status.LastOperation)
		}
		if len(g.asked) != 1 {
			t.Errorf("logged in to %v, want only for the person", g.asked)
		}
	})
	// A hold set with kubectl while meshi's own inspection waits for a
	// worker, or for its paused account, wins.
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprintf("an inspection asked for before, account paused %v", paused), func(t *testing.T) {
			g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) {
				a.Spec.Acquisition = nil
				a.Spec.Inspection.Auto = true
			}, nil)
			g.discover(101, 102)
			g.sync()
			if a, b := g.requested(101), g.requested(102); a != "inspect by meshi" || b != a {
				t.Fatalf("requested %q and %q", a, b)
			}
			entries := len(g.host(101).Status.History)
			if paused {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
				g.run(101)
				if op := g.host(101).Status.LastOperation; op.State != v1alpha1.OperationPending {
					t.Fatalf("last operation %+v, want one that waits", op)
				}
			}
			g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} })
			if paused {
				g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false })
			}
			g.run(101)
			h := g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredNotRequired)
			if op := h.Status.LastOperation; op.Action != v1alpha1.ActionInspect || op.State != v1alpha1.OperationSucceeded ||
				op.Message != "skipped: the server is left alone, as it is in use: it waits until it is released" {
				t.Errorf("last operation %+v", op)
			}
			if got := g.requested(101); got != "" || len(g.asked) != 0 {
				t.Errorf("still requested %q; logged in to %v", got, g.asked)
			}
			if got := lastEntries(h, 1); len(h.Status.History) != entries+1 || got[0] != "Phase Held" {
				t.Errorf("history %+v, want only the phase more", h.Status.History)
			}
			g.sync()
			if got := g.requested(101); got != "" {
				t.Errorf("requested %q of a held host", got)
			}
			g.run(102)
			if h := g.host(102); h.Status.LastOperation.Action != v1alpha1.ActionInspect || len(g.asked) != 1 {
				t.Errorf("the host nobody holds: last operation %+v, logged in to %v", h.Status.LastOperation, g.asked)
			}

			// Released, it is inspected after the next sync.
			g.ask(101, v1alpha1.ActionRelease, nil)
			g.run(101)
			g.sync()
			if got := g.requested(101); got != "inspect by meshi" {
				t.Errorf("requested %q of a released host", got)
			}
		})
	}
	t.Run("a hold just before the request of an inspection", func(t *testing.T) {
		g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) {
			a.Spec.Acquisition = nil
			a.Spec.Inspection.Auto = true
		}, nil)
		g.discover(101)
		held := false
		g.cached.Client = interceptor.NewClient(g.c.(client.WithWatch), interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if h, ok := obj.(*v1alpha1.MeshiHost); ok && !held && strings.Contains(h.Annotations[v1alpha1.AnnotationOperation], v1alpha1.ActionInspect) {
					held = true
					g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} })
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		g.sync()
		if got := g.requested(101); !held || got != "" {
			t.Errorf("held %v, requested %q", held, got)
		}
		g.run(101)
		g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredNotRequired)
		if len(g.asked) != 0 {
			t.Errorf("meshi logged in to %v", g.asked)
		}
	})
	t.Run("acquisitions", func(t *testing.T) {
		g := newGate(t, []int{101, 102}, nil, nil)
		g.cameLater()
		g.discover(101, 102)
		g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} })
		g.run(101)
		g.sync()
		if got := g.requestedOf(101, 102); !slices.Equal(got, []int{102}) {
			t.Fatalf("requested of %v, want the host nobody holds", got)
		}
		g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredWaiting, "the server is left alone, as it is in use: it waits until it is released")

		// A hold that comes between meshi's request and its run wins.
		g.changeHost(102, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall} })
		g.run(102)
		h := g.want(102, v1alpha1.HostHeld, v1alpha1.AcquiredWaiting)
		if op := h.Status.LastOperation; op.Action != v1alpha1.ActionAcquire || op.Message != skipped+"held after an install: it waits until it is released" {
			t.Errorf("last operation %+v", op)
		}
		if len(g.asked) != 0 {
			t.Errorf("meshi logged in to %v", g.asked)
		}

		// A person may acquire a held host; it stays held.
		g.ask(101, v1alpha1.ActionAcquire, nil)
		g.run(101)
		g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredAcquired)
		if len(g.asked) != 1 {
			t.Errorf("a person's acquire logged in to %v", g.asked)
		}

		// Released, the other one waits for its turn again.
		g.ask(102, v1alpha1.ActionRelease, nil)
		g.run(102)
		g.want(102, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
		g.sync()
		if got := g.requested(102); got != "acquire by meshi" {
			t.Errorf("requested %q of a released host", got)
		}
	})
}

// TestHeldAtTheAcquisitionSwitch: a host that is held when its account's
// acquisition is turned on does not count as one that was Available then:
// it waits, and is Pending once it is released.
func TestHeldAtTheAcquisitionSwitch(t *testing.T) {
	g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(101, 102)
	g.ask(101, v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: "runs the old shop"})
	g.run(101)
	g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredNotRequired)
	g.setAcquisition(true)
	g.sync()
	g.want(101, v1alpha1.HostHeld, v1alpha1.AcquiredWaiting, "it waits until it is released")
	g.want(102, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
	g.ask(101, v1alpha1.ActionRelease, nil)
	g.run(101)
	h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
	if op := h.Status.LastOperation; op.Message != "released: the disks are kept; node-101 is Pending" {
		t.Errorf("last operation %+v", op)
	}
}

// ask puts a person's request on the host.
func (d *directHost) ask(action string, params map[string]string) v1alpha1.OperationRequest {
	d.t.Helper()
	return d.s.requestOperationWith(d.t, d.key.Namespace, d.key.Name, action, params)
}

// claim sets spec.consumerRef as a cluster's machine does, locked to
// resourceVersion rv when that is set.
func (d *directHost) claim(rv string) error {
	meta := ""
	if rv != "" {
		meta = fmt.Sprintf(`"metadata":{"resourceVersion":%q},`, rv)
	}
	patch := fmt.Sprintf(`{%s"spec":{"consumerRef":{"kind":"MeshiMachine","namespace":"clusters","name":"worker-1"}}}`, meta)
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
	return d.s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(patch)))
}

// TestHoldAndClaimRace: a cluster claims the host at the moment a person
// leaves it alone. A claim that comes first fails the hold; one that comes
// later is refused by the CRD, whether it is locked to the host as it was
// read or not. Both never stand.
func TestHoldAndClaimRace(t *testing.T) {
	s := needSuite(t)
	t.Run("the claim first", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		d.ask(v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: "runs the old shop"})
		base, err := client.NewWithWatch(s.env.Config, client.Options{Scheme: s.c.Scheme()})
		if err != nil {
			t.Fatal(err)
		}
		// The claim lands between the hold's read of the host and its
		// write.
		claimed := false
		d.r.Client = interceptor.NewClient(base, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if h, ok := obj.(*v1alpha1.MeshiHost); ok && h.Spec.Hold != nil && !claimed {
					claimed = true
					if err := d.claim(""); err != nil {
						return err
					}
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		d.reconcile()
		h := d.host()
		if !claimed || h.Spec.ConsumerRef == nil || h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostClaimed {
			t.Errorf("claimed %v: consumer %+v, hold %+v, phase %s", claimed, h.Spec.ConsumerRef, h.Spec.Hold, h.Status.Phase)
		}
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "steps-1 is claimed by meshimachine clusters/worker-1") {
			t.Errorf("last operation %+v", op)
		}
	})
	t.Run("the hold first", func(t *testing.T) {
		d := s.stepsHost(t, true, nil)
		rv := d.host().ResourceVersion
		d.ask(v1alpha1.ActionHold, nil)
		d.reconcile()
		if h := d.host(); h.Spec.Hold == nil || h.Status.Phase != v1alpha1.HostHeld {
			t.Fatalf("hold %+v, phase %s, last operation %+v", h.Spec.Hold, h.Status.Phase, h.Status.LastOperation)
		}
		if err := d.claim(rv); !apierrors.IsConflict(err) && !apierrors.IsInvalid(err) {
			t.Errorf("a claim locked to the host before the hold: %v", err)
		}
		for what, rv := range map[string]string{"not locked": "", "locked to the host as it is": d.host().ResourceVersion} {
			if err := d.claim(rv); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "a held host cannot be claimed; release it first") {
				t.Errorf("a claim %s: %v", what, err)
			}
		}
		// Released, the host can be claimed.
		d.ask(v1alpha1.ActionRelease, nil)
		d.reconcile()
		if err := d.claim(""); err != nil {
			t.Errorf("a claim of the released host: %v", err)
		}
	})
}

// TestHoldAfterARestart: meshi stops after it wrote the hold and before
// it recorded how that went. Started again, it runs the request again: the
// hold is the operation's own, so it succeeded, and a release whose hold
// is gone did too.
func TestHoldAfterARestart(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	base, err := client.NewWithWatch(s.env.Config, client.Options{Scheme: s.c.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	// stopAfterWrite has the controller stop right after its write of the
	// host's spec.
	stopAfterWrite := func() {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d.r.Client = interceptor.NewClient(base, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				err := c.Patch(ctx, obj, patch, opts...)
				cancel()
				return err
			},
		})
		if _, err := d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key}); err == nil {
			t.Fatal("the controller did not stop")
		}
		d.restart()
	}
	req := d.ask(v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: "runs the old shop"})
	stopAfterWrite()
	h := d.host()
	if h.Spec.Hold == nil || h.Status.LastOperation.State != v1alpha1.OperationRunning {
		t.Fatalf("stopped: hold %+v, last operation %+v", h.Spec.Hold, h.Status.LastOperation)
	}
	taken := h.Spec.Hold.DeepCopy()
	d.clock.Add(time.Hour)
	d.reconcile()
	h = d.host()
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || op.Message != "left alone: runs the old shop" {
		t.Errorf("last operation %+v", op)
	}
	if h.Spec.Hold == nil || !h.Spec.Hold.At.Equal(taken.At) || h.Status.Phase != v1alpha1.HostHeld {
		t.Errorf("hold %+v, was %+v; phase %s", h.Spec.Hold, taken, h.Status.Phase)
	}

	d.ask(v1alpha1.ActionRelease, nil)
	stopAfterWrite()
	if h := d.host(); h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostHeld {
		t.Fatalf("stopped: hold %+v, phase %s", h.Spec.Hold, h.Status.Phase)
	}
	d.reconcile()
	h = d.host()
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "not held any more: the disks are kept; steps-1 is Available" || h.Status.Phase != v1alpha1.HostAvailable {
		t.Errorf("phase %s, last operation %+v", h.Status.Phase, op)
	}
}

// TestHoldOnAnOlderCRD: on a cluster whose MeshiHost CRD predates
// spec.hold, a hold fails naming the CRD; it would otherwise succeed and
// hold nothing.
func TestHoldOnAnOlderCRD(t *testing.T) {
	old := needSuite(t).withOlderHosts(t, func(schema map[string]any) {
		spec := schema["spec"].(map[string]any)
		properties := spec["properties"].(map[string]any)
		if _, ok := properties["hold"]; !ok {
			t.Fatal("the CRD has no spec.hold to take away")
		}
		delete(properties, "hold")
		spec["x-kubernetes-validations"] = slices.DeleteFunc(spec["x-kubernetes-validations"].([]any), func(r any) bool {
			return strings.Contains(r.(map[string]any)["rule"].(string), "self.hold")
		})
	})
	d := old.stepsHost(t, true, nil)
	d.ask(v1alpha1.ActionHold, nil)
	d.reconcile()
	h := d.host()
	want := "the MeshiHost CRD in the cluster (meshihosts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know spec.hold; upgrade meshi's CRDs (docs/install.md), then try again"
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || op.Message != want || h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable {
		t.Errorf("phase %s, hold %+v, last operation %+v", h.Status.Phase, h.Spec.Hold, op)
	}
}

// withOlderHosts is a store of its own, without a manager, whose MeshiHost
// CRD is that of an earlier meshi: older takes from the properties of its
// schema what that one did not have.
func (s *testSuite) withOlderHosts(t *testing.T, older func(properties map[string]any)) *testSuite {
	t.Helper()
	return s.withOlderCRD(t, "meshihosts", older)
}

// withOlderCRD is withOlderHosts for the CRD of any kind, by its plural.
func (s *testSuite) withOlderCRD(t *testing.T, plural string, older func(properties map[string]any)) *testSuite {
	t.Helper()
	dir := t.TempDir()
	files, err := filepath.Glob(filepath.Join("..", "..", "config", "crd", "bases", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("CRDs: %v %v", files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f, "_"+plural+".yaml") {
			var crd map[string]any
			if err := yaml.Unmarshal(data, &crd); err != nil {
				t.Fatal(err)
			}
			versions, _, err := unstructured.NestedSlice(crd, "spec", "versions")
			if err != nil || len(versions) == 0 {
				t.Fatalf("the CRD's versions: %v %v", versions, err)
			}
			for _, v := range versions {
				properties, ok, err := unstructured.NestedMap(v.(map[string]any), "schema", "openAPIV3Schema", "properties")
				if err != nil || !ok {
					t.Fatalf("the CRD's schema: %v %v", ok, err)
				}
				older(properties)
				if err := unstructured.SetNestedMap(v.(map[string]any), properties, "schema", "openAPIV3Schema", "properties"); err != nil {
					t.Fatal(err)
				}
			}
			if err := unstructured.SetNestedSlice(crd, versions, "spec", "versions"); err != nil {
				t.Fatal(err)
			}
			if data, err = yaml.Marshal(crd); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(f)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := &testenv.Environment{CRDDirectoryPaths: []string{dir}, ErrorIfCRDPathMissing: true, Scheme: s.c.Scheme()}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting the store: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stopping the store: %v", err)
		}
	})
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: s.c.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	return &testSuite{c: c, env: env}
}

// TestHoldOnServer: a hold and its release through the suite's manager:
// the sync takes a held host as any other, and leaves its hold alone.
func TestHoldOnServer(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	s.robotAccount(t, ns, "robot-main", nil)
	hosts := s.waitSettled(t, ns, "robot-main", 10)
	name := hosts[0].Name
	note := strings.Repeat("ü", v1alpha1.MaxHoldNote/2)
	h := s.waitOperation(t, ns, name, s.requestOperationWith(t, ns, name, v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: note}))
	if h.Status.Phase != v1alpha1.HostHeld || h.Spec.Hold == nil || h.Spec.Hold.Note != note || h.Spec.Hold.By != "admin" {
		t.Fatalf("phase %s, hold %+v, last operation %+v", h.Status.Phase, h.Spec.Hold, h.Status.LastOperation)
	}
	s.syncAndWait(t, ns, "robot-main")
	if h, err := s.getHost(ns, name); err != nil || h.Spec.Hold == nil || h.Status.Phase != v1alpha1.HostHeld || h.Annotations[v1alpha1.AnnotationOperation] != "" {
		t.Errorf("after a sync: %v, hold %+v, phase %s, annotations %v", err, h.Spec.Hold, h.Status.Phase, h.Annotations)
	}
	// A hold taken away with kubectl has the phase follow.
	h = &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	if err := s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"hold":null}}`))); err != nil {
		t.Fatal(err)
	}
	s.waitHost(t, ns, name, "not held", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase == v1alpha1.HostHeld {
			return fmt.Errorf("phase %s", h.Status.Phase)
		}
		return nil
	})
}
