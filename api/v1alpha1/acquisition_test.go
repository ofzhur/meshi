// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// acquiredReasons are the reasons of the Acquired condition, with the
// status each has.
var acquiredReasons = map[string]metav1.ConditionStatus{
	AcquiredNotRequired:   metav1.ConditionTrue,
	AcquiredGrandfathered: metav1.ConditionTrue,
	AcquiredAcquired:      metav1.ConditionTrue,
	AcquiredOverridden:    metav1.ConditionTrue,
	AcquiredWaiting:       metav1.ConditionFalse,
	AcquiredInProgress:    metav1.ConditionFalse,
	AcquiredFailed:        metav1.ConditionFalse,
	AcquiredRuledOut:      metav1.ConditionFalse,
}

// TestComputePhaseWithAcquisition: the Acquired condition keeps a host
// that would be Available Pending while it is False, whatever its reason,
// and changes no other phase; without it every phase is as before.
func TestComputePhaseWithAcquisition(t *testing.T) {
	now := metav1.Now()
	archive := &HostArchive{ArchivedAt: now}
	for _, tt := range []struct {
		name      string
		spec      MeshiHostSpec
		listed    metav1.ConditionStatus
		described bool
		// without is the phase without the condition and with a True one,
		// with the phase with a False one.
		without, with HostPhase
	}{
		{"described", MeshiHostSpec{}, metav1.ConditionTrue, true, HostAvailable, HostPending},
		{"not described", MeshiHostSpec{}, metav1.ConditionTrue, false, HostPending, HostPending},
		{"claimed", MeshiHostSpec{ConsumerRef: &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}}, metav1.ConditionTrue, true, HostClaimed, HostClaimed},
		{"maintenance", MeshiHostSpec{Maintenance: true}, metav1.ConditionTrue, true, HostMaintenance, HostMaintenance},
		{"held", MeshiHostSpec{Hold: &HostHold{Reason: HoldInUse}}, metav1.ConditionTrue, true, HostHeld, HostHeld},
		{"missing", MeshiHostSpec{}, metav1.ConditionFalse, true, HostMissing, HostMissing},
		{"archived", MeshiHostSpec{Archive: archive}, metav1.ConditionTrue, true, HostArchived, HostArchived},
	} {
		h := &MeshiHost{Spec: tt.spec, Status: MeshiHostStatus{Conditions: []metav1.Condition{{Type: ConditionListed, Status: tt.listed}}}}
		if tt.described {
			h.Status.DetailsUpdated = &now
		}
		if got := ComputePhase(h); got != tt.without {
			t.Errorf("%s without the condition: %s, want %s", tt.name, got, tt.without)
		}
		for reason, status := range acquiredReasons {
			g := h.DeepCopy()
			g.Status.Conditions = append(g.Status.Conditions, metav1.Condition{Type: ConditionAcquired, Status: status, Reason: reason})
			want := tt.without
			if status == metav1.ConditionFalse {
				want = tt.with
			}
			if got := ComputePhase(g); got != want {
				t.Errorf("%s, %s: %s, want %s", tt.name, reason, got, want)
			}
		}
	}
}

// TestArrival: which servers were there before, and which somebody has looked
// at: the hardware an ISP names is no look.
func TestArrival(t *testing.T) {
	for _, tt := range []struct {
		name           string
		status         MeshiHostStatus
		before, looked bool
	}{
		{"nothing known", MeshiHostStatus{}, false, false},
		{"came later", MeshiHostStatus{Acquisition: &HostAcquisition{}, Hardware: &HostHardware{Source: HardwareSourceSSH}}, false, true},
		{"there before", MeshiHostStatus{Acquisition: &HostAcquisition{Arrival: ArrivalBefore}}, true, false},
		{"there before, the catalog's hardware", MeshiHostStatus{Acquisition: &HostAcquisition{Arrival: ArrivalBefore}, Hardware: &HostHardware{Source: HardwareSourceCatalog}}, true, false},
		{"there before, the API's hardware", MeshiHostStatus{Acquisition: &HostAcquisition{Arrival: ArrivalBefore}, Hardware: &HostHardware{Source: HardwareSourceAPI}}, true, false},
		{"there before, looked at", MeshiHostStatus{Acquisition: &HostAcquisition{Arrival: ArrivalBefore}, Hardware: &HostHardware{Source: HardwareSourceSSH}}, true, true},
	} {
		h := &MeshiHost{Status: tt.status}
		if before, looked := WasThereBefore(h), LookedAt(h); before != tt.before || looked != tt.looked {
			t.Errorf("%s: before %v, looked at %v", tt.name, before, looked)
		}
	}
}

// TestAcceptable: a person's accept changes something for a host that
// waits, failed or is ruled out, and every state has words of its own.
func TestAcceptable(t *testing.T) {
	texts := map[string]string{}
	for reason, status := range acquiredReasons {
		h := &MeshiHost{Status: MeshiHostStatus{Conditions: []metav1.Condition{{Type: ConditionAcquired, Status: status, Reason: reason}}}}
		want := reason == AcquiredWaiting || reason == AcquiredFailed || reason == AcquiredRuledOut
		if got := Acceptable(h); got != want {
			t.Errorf("%s: acceptable %v, want %v", reason, got, want)
		}
		text := AcquisitionState(h)
		if other, ok := texts[text]; ok || text == "" {
			t.Errorf("%s reads %q, as %s", reason, text, other)
		}
		texts[text] = reason
	}
	if Acceptable(&MeshiHost{}) {
		t.Error("a host without the condition is acceptable")
	}
}
