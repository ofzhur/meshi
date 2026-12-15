// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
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
