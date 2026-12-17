// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEffectivePrice(t *testing.T) {
	isp := &Price{Amount: "15.90", Currency: "EUR", Period: "month"}
	yours := &PriceSpec{Amount: "49.00", Currency: "USD", Period: "hour"}
	for _, tt := range []struct {
		name   string
		spec   *PriceSpec
		status *Price
		want   *Price
		source string
	}{
		{"neither", nil, nil, nil, ""},
		{"the provider's only", nil, isp, isp, SourceProvider},
		{"yours only, as on a Robot host", yours, nil, &Price{Amount: "49.00", Currency: "USD", Period: "hour"}, SourceManual},
		{"yours wins", yours, isp, &Price{Amount: "49.00", Currency: "USD", Period: "hour"}, SourceManual},
	} {
		h := &MeshiHost{Spec: MeshiHostSpec{Price: tt.spec}, Status: MeshiHostStatus{Price: tt.status}}
		got, source := EffectivePrice(h)
		if source != tt.source || (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
			t.Errorf("%s: %+v %q, want %+v %q", tt.name, got, source, tt.want, tt.source)
		}
		// A copy: changing it changes neither the spec nor the status.
		if got != nil {
			got.Amount = "0"
			if (tt.spec != nil && tt.spec.Amount == "0") || (tt.status != nil && tt.status.Amount == "0") {
				t.Errorf("%s: the price is not a copy", tt.name)
			}
		}
	}
}

func TestSince(t *testing.T) {
	at := func(s string) *metav1.Time {
		ts, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		m := metav1.NewTime(ts)
		return &m
	}
	for _, tt := range []struct {
		name, since string
		firstSeen   *metav1.Time
		want        string
		source      string
	}{
		{"neither", "", nil, "", ""},
		{"first seen", "", at("2026-12-01T09:00:00Z"), "2026-12-01", SourceFirstSeen},
		// The UTC date: late in the evening west of UTC is the next day.
		{"first seen, the UTC date", "", at("2026-12-01T23:30:00-02:00"), "2026-12-02", SourceFirstSeen},
		{"yours wins", "2024-03-01", at("2026-12-01T09:00:00Z"), "2024-03-01", SourceManual},
		{"yours only", "2024-02-29", nil, "2024-02-29", SourceManual},
		{"a zero firstSeen is none", "", &metav1.Time{}, "", ""},
	} {
		h := &MeshiHost{Spec: MeshiHostSpec{Since: tt.since}, Status: MeshiHostStatus{FirstSeen: tt.firstSeen}}
		// Never the object's creation.
		h.CreationTimestamp = metav1.NewTime(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
		if got, source := Since(h); got != tt.want || source != tt.source {
			t.Errorf("%s: %q %q, want %q %q", tt.name, got, source, tt.want, tt.source)
		}
	}
}

func TestFormatAmount(t *testing.T) {
	for amount, want := range map[float64]string{
		0: "0.00", 39: "39.00", 4.5: "4.50", 49.5: "49.50", 7.4955: "7.4955", 0.0071: "0.0071", 104: "104.00",
		999999999.999999: "999999999.999999", 0.000001: "0.000001",
	} {
		if got := FormatAmount(amount); got != want {
			t.Errorf("FormatAmount(%v) = %q, want %q", amount, got, want)
		}
	}
}

func TestComputePhase(t *testing.T) {
	listed := func(s metav1.ConditionStatus) []metav1.Condition {
		return []metav1.Condition{{Type: ConditionListed, Status: s}}
	}
	archive := &HostArchive{ArchivedAt: metav1.Now()}
	hold := &HostHold{Reason: HoldInUse}
	for _, tt := range []struct {
		name string
		spec MeshiHostSpec
		cond []metav1.Condition
		want HostPhase
	}{
		{"never described", MeshiHostSpec{}, nil, HostPending},
		{"available", MeshiHostSpec{}, listed(metav1.ConditionTrue), HostAvailable},
		{"maintenance", MeshiHostSpec{Maintenance: true}, listed(metav1.ConditionTrue), HostMaintenance},
		{"missing over maintenance", MeshiHostSpec{Maintenance: true}, listed(metav1.ConditionFalse), HostMissing},
		// Held comes before what it is without the hold, and after Missing.
		{"held", MeshiHostSpec{Hold: hold}, listed(metav1.ConditionTrue), HostHeld},
		{"held over pending", MeshiHostSpec{Hold: hold}, nil, HostHeld},
		{"held over maintenance", MeshiHostSpec{Hold: hold, Maintenance: true}, listed(metav1.ConditionTrue), HostHeld},
		{"missing over held", MeshiHostSpec{Hold: hold}, listed(metav1.ConditionFalse), HostMissing},
		// Archived comes first, whatever the listing and the spec say.
		{"archived", MeshiHostSpec{Archive: archive}, listed(metav1.ConditionTrue), HostArchived},
		{"archived over missing", MeshiHostSpec{Archive: archive}, listed(metav1.ConditionFalse), HostArchived},
		{"archived over maintenance", MeshiHostSpec{Archive: archive, Maintenance: true}, nil, HostArchived},
	} {
		h := &MeshiHost{Spec: tt.spec, Status: MeshiHostStatus{Conditions: tt.cond}}
		if tt.cond != nil {
			now := metav1.Now()
			h.Status.DetailsUpdated = &now
		}
		if got := ComputePhase(h); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestAppendHistory(t *testing.T) {
	h := &MeshiHost{}
	for i := range MaxHistory + 5 {
		AppendHistory(h, HistoryEntry{Type: HistoryOperation, OperationID: fmt.Sprint(i)})
	}
	if len(h.Status.History) != MaxHistory {
		t.Fatalf("%d entries, want %d", len(h.Status.History), MaxHistory)
	}
	// The oldest went first.
	if first, last := h.Status.History[0].OperationID, h.Status.History[MaxHistory-1].OperationID; first != "5" || last != fmt.Sprint(MaxHistory+4) {
		t.Errorf("history runs from %s to %s", first, last)
	}
	AppendHistory(h, HistoryEntry{Type: HistoryArchived}, HistoryEntry{Type: HistoryRestored})
	if n := len(h.Status.History); n != MaxHistory || h.Status.History[n-1].Type != HistoryRestored || h.Status.History[0].OperationID != "7" {
		t.Errorf("after two more: %d entries, the first %+v", n, h.Status.History[0])
	}
}

func TestIsAccountOwner(t *testing.T) {
	for _, tt := range []struct {
		ref  metav1.OwnerReference
		want bool
	}{
		{metav1.OwnerReference{APIVersion: GroupVersion.String(), Kind: "MeshiAccount", Name: "a"}, true},
		// Another version of the same group still is.
		{metav1.OwnerReference{APIVersion: GroupVersion.Group + "/v1beta1", Kind: "MeshiAccount", Name: "a"}, true},
		{metav1.OwnerReference{APIVersion: "example.com/v1", Kind: "MeshiAccount", Name: "a"}, false},
		{metav1.OwnerReference{APIVersion: GroupVersion.String(), Kind: "MeshiMachine", Name: "a"}, false},
		{metav1.OwnerReference{APIVersion: "not/a/version", Kind: "MeshiAccount", Name: "a"}, false},
	} {
		if got := IsAccountOwner(tt.ref); got != tt.want {
			t.Errorf("%+v: %v, want %v", tt.ref, got, tt.want)
		}
	}
}

func TestNewArchive(t *testing.T) {
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	first := metav1.NewTime(time.Date(2025, 3, 1, 8, 0, 0, 0, time.UTC))
	h := &MeshiHost{
		Spec:   MeshiHostSpec{Price: &PriceSpec{Amount: "49.00", Currency: "EUR", Period: "month"}},
		Status: MeshiHostStatus{FirstSeen: &first, Price: &Price{Amount: "39.00", Currency: "EUR", Period: "month"}},
	}
	a := NewArchive(h, "cancelled", "token:admin", at)
	if a.Reason != "cancelled" || a.ArchivedBy != "token:admin" || !a.ArchivedAt.Time.Equal(at) {
		t.Errorf("archive %+v", a)
	}
	// The effective price and date at this moment.
	if a.Price == nil || a.Price.Amount != "49.00" || a.PriceSource != SourceManual || a.Since != "2025-03-01" || a.SinceSource != SourceFirstSeen {
		t.Errorf("snapshot %+v %q %q %q", a.Price, a.PriceSource, a.Since, a.SinceSource)
	}
	// A copy: a later change of the host's price leaves it.
	h.Spec.Price.Amount = "1.00"
	if a.Price.Amount != "49.00" {
		t.Errorf("the snapshot follows the spec: %+v", a.Price)
	}
	// A host with neither has an empty snapshot.
	if a := NewArchive(&MeshiHost{}, "", "", at); a.Price != nil || a.PriceSource != "" || a.Since != "" || a.SinceSource != "" {
		t.Errorf("empty snapshot %+v", a)
	}
}
