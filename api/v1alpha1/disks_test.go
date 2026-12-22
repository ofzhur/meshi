// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// disksFreeReasons are the reasons of the DisksFree condition, with the
// status each has.
var disksFreeReasons = map[string]metav1.ConditionStatus{
	DisksFreeBlank:     metav1.ConditionTrue,
	DisksFreeFreed:     metav1.ConditionTrue,
	DisksFreeUndecided: metav1.ConditionFalse,
	DisksFreeDecided:   metav1.ConditionFalse,
	DisksFreeKeepsData: metav1.ConditionFalse,
	DisksFreeChanged:   metav1.ConditionFalse,
	DisksFreeRunOut:    metav1.ConditionFalse,
	DisksFreeNotLooked: metav1.ConditionUnknown,
}

// TestComputePhaseWithDisks: the gate keeps a host that would be
// Available Pending while DisksFree is not True, after the acquisition's
// rule and below a hold, maintenance, a claim, a missing server and the
// archive. Without the gate DisksFree changes no phase: hosts of an
// earlier meshi, and hosts nobody acquired, stay as they were; but for one
// whose data a person decided to keep, which is Pending whatever became of
// that decision since.
func TestComputePhaseWithDisks(t *testing.T) {
	now := metav1.Now()
	for _, tt := range []struct {
		name      string
		spec      MeshiHostSpec
		listed    metav1.ConditionStatus
		described bool
		acquired  metav1.ConditionStatus
		// without is the phase without the gate, gated the phase with the
		// gate and a DisksFree that is not True.
		without, gated HostPhase
	}{
		{"described", MeshiHostSpec{}, metav1.ConditionTrue, true, "", HostAvailable, HostPending},
		{"acquired", MeshiHostSpec{}, metav1.ConditionTrue, true, metav1.ConditionTrue, HostAvailable, HostPending},
		{"acquisition waits", MeshiHostSpec{}, metav1.ConditionTrue, true, metav1.ConditionFalse, HostPending, HostPending},
		{"not described", MeshiHostSpec{}, metav1.ConditionTrue, false, "", HostPending, HostPending},
		{"claimed", MeshiHostSpec{ConsumerRef: &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}}, metav1.ConditionTrue, true, metav1.ConditionTrue, HostClaimed, HostClaimed},
		{"maintenance", MeshiHostSpec{Maintenance: true}, metav1.ConditionTrue, true, metav1.ConditionTrue, HostMaintenance, HostMaintenance},
		{"held", MeshiHostSpec{Hold: &HostHold{Reason: HoldInUse}}, metav1.ConditionTrue, true, metav1.ConditionTrue, HostHeld, HostHeld},
		{"held after an install", MeshiHostSpec{Hold: &HostHold{Reason: HoldInstall}}, metav1.ConditionTrue, true, metav1.ConditionTrue, HostHeld, HostHeld},
		{"missing", MeshiHostSpec{}, metav1.ConditionFalse, true, metav1.ConditionTrue, HostMissing, HostMissing},
		{"archived", MeshiHostSpec{Archive: &HostArchive{ArchivedAt: now}}, metav1.ConditionTrue, true, metav1.ConditionTrue, HostArchived, HostArchived},
	} {
		h := &MeshiHost{Spec: tt.spec, Status: MeshiHostStatus{Conditions: []metav1.Condition{{Type: ConditionListed, Status: tt.listed}}}}
		if tt.described {
			h.Status.DetailsUpdated = &now
		}
		if tt.acquired != "" {
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: ConditionAcquired, Status: tt.acquired, Reason: AcquiredAcquired})
		}
		for _, gate := range []bool{false, true} {
			for _, reason := range append([]string{""}, keys(disksFreeReasons)...) {
				g := h.DeepCopy()
				g.Status.Disks = &HostDisks{Word: DisksHasData, Gate: gate}
				if reason != "" {
					g.Status.Conditions = append(g.Status.Conditions, metav1.Condition{Type: ConditionDisksFree, Status: disksFreeReasons[reason], Reason: reason})
				}
				want := tt.without
				if (gate || reason == DisksFreeKeepsData) && disksFreeReasons[reason] != metav1.ConditionTrue {
					want = tt.gated
				}
				if got := ComputePhase(g); got != want {
					t.Errorf("%s, gate %v, DisksFree %q: %s, want %s", tt.name, gate, reason, got, want)
				}
				if g.Status.Disks.Way = DisksWayKeep; disksFreeReasons[reason] != metav1.ConditionTrue {
					want = tt.gated
				}
				if got := ComputePhase(g); got != want {
					t.Errorf("%s, gate %v, DisksFree %q, its data to be kept: %s, want %s", tt.name, gate, reason, got, want)
				}
			}
		}
		// a host of an earlier meshi: no status.disks at all
		if got := ComputePhase(h); got != tt.without {
			t.Errorf("%s without status.disks: %s, want %s", tt.name, got, tt.without)
		}
	}
}

func keys(m map[string]metav1.ConditionStatus) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestWaitsForDecision: a host waits for a person's decision about its
// disks while DisksFree says that one is missing or no longer holds, and
// nobody else has the server.
func TestWaitsForDecision(t *testing.T) {
	for reason, status := range disksFreeReasons {
		want := reason == DisksFreeUndecided || reason == DisksFreeChanged || reason == DisksFreeRunOut
		h := &MeshiHost{Status: MeshiHostStatus{Conditions: []metav1.Condition{{Type: ConditionDisksFree, Status: status, Reason: reason}}}}
		if got := WaitsForDecision(h); got != want {
			t.Errorf("%s: %v", reason, got)
		}
		for name, spec := range map[string]MeshiHostSpec{
			"claimed":    {ConsumerRef: &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}},
			"left alone": {Hold: &HostHold{Reason: HoldInUse}},
			"archived":   {Archive: &HostArchive{}},
		} {
			g := h.DeepCopy()
			g.Spec = spec
			if WaitsForDecision(g) {
				t.Errorf("%s, %s waits", reason, name)
			}
		}
	}
	if WaitsForDecision(&MeshiHost{}) {
		t.Error("a host without the condition waits")
	}
}
