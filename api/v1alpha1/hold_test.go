// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestHeldText(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	at := func(y int, m time.Month, d, h int) *metav1.Time {
		mt := metav1.Date(y, m, d, h, 0, 0, 0, time.UTC)
		return &mt
	}
	host := func(hold *HostHold) *MeshiHost {
		h := &MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-2345678"}, Spec: MeshiHostSpec{Hold: hold}}
		h.Status.Provider.ServerName = "ax41-05"
		return h
	}
	unnamed := host(&HostHold{Reason: HoldInUse, By: "user:bob", At: at(2026, 12, 17, 9)})
	unnamed.Status.Provider.ServerName = ""
	for _, tt := range []struct {
		name          string
		h             *MeshiHost
		text, refusal string
	}{
		{"in use", host(&HostHold{Reason: HoldInUse, By: "user:bob", At: at(2026, 12, 17, 9)}),
			"bob left ax41-05 alone on 17 Dec: it is in use",
			"bob left ax41-05 alone on 17 Dec: it is in use. Release it first"},
		{"last year", host(&HostHold{Reason: HoldInUse, By: "token:admin", At: at(2025, 3, 2, 9)}),
			"token:admin left ax41-05 alone on 2 Mar 2025: it is in use",
			"token:admin left ax41-05 alone on 2 Mar 2025: it is in use. Release it first"},
		{"the day is UTC's", host(&HostHold{Reason: HoldInUse, By: "user:bob",
			At: &metav1.Time{Time: time.Date(2026, 12, 18, 1, 0, 0, 0, time.FixedZone("", 2*3600))}}),
			"bob left ax41-05 alone on 17 Dec: it is in use",
			"bob left ax41-05 alone on 17 Dec: it is in use. Release it first"},
		{"with kubectl, nothing but the reason", host(&HostHold{Reason: HoldInUse}),
			"someone left ax41-05 alone: it is in use",
			"someone left ax41-05 alone: it is in use. Release it first"},
		{"a server without a name", unnamed,
			"bob left robot-main-2345678 alone on 17 Dec: it is in use",
			"bob left robot-main-2345678 alone on 17 Dec: it is in use. Release it first"},
		{"after an install", host(&HostHold{Reason: HoldInstall, By: "user:alice", At: at(2026, 12, 17, 9)}),
			"ax41-05 is held after an install by alice",
			"ax41-05 is held after an install by alice; release it first"},
		{"a reason of a later release", host(&HostHold{Reason: "Audit", By: "user:alice", At: at(2026, 12, 17, 9)}),
			"ax41-05 is held by alice since 17 Dec (Audit)",
			"ax41-05 is held by alice since 17 Dec (Audit); release it first"},
	} {
		if got := HeldText(tt.h, now); got != tt.text {
			t.Errorf("%s: HeldText %q, want %q", tt.name, got, tt.text)
		}
		if got := HeldRefusal(tt.h, now); got != tt.refusal {
			t.Errorf("%s: HeldRefusal %q, want %q", tt.name, got, tt.refusal)
		}
		if got := HoldProblem(tt.h, now); got != tt.text {
			t.Errorf("%s: HoldProblem %q, want %q", tt.name, got, tt.text)
		}
	}
	if got := HeldText(host(nil), now); got != "" || IsHeld(host(nil)) {
		t.Errorf("a host nobody holds: %q", got)
	}
	for reason, want := range map[string]bool{HoldInUse: true, HoldInstall: false, "Audit": true} {
		if got := LeftAlone(host(&HostHold{Reason: reason})); got != want {
			t.Errorf("a server held for the reason %s is left alone: %v, want %v", reason, got, want)
		}
	}
	if LeftAlone(host(nil)) {
		t.Error("a host nobody holds is left alone")
	}
	if got := HoldProblem(host(nil), now); got != "" {
		t.Errorf("HoldProblem of a free host: %q", got)
	}
	claimed := host(nil)
	claimed.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "worker-1"}
	want := "ax41-05 is claimed by meshimachine default/worker-1: what is on it is the cluster's"
	if got := HoldProblem(claimed, now); got != want {
		t.Errorf("HoldProblem of a claimed host: %q, want %q", got, want)
	}
	if got := ClaimedRefusal(claimed); got != want {
		t.Errorf("ClaimedRefusal %q, want %q", got, want)
	}
	if got := ClaimedRefusal(host(&HostHold{Reason: HoldInUse})); got != "" {
		t.Errorf("ClaimedRefusal of a held host that nobody claimed: %q", got)
	}
}

func TestCheckHoldNote(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "",
		"  ":                            "",
		" runs the old shop\t":          "runs the old shop",
		strings.Repeat("ä", 128):        strings.Repeat("ä", 128),
		strings.Repeat("a", 256) + "  ": strings.Repeat("a", 256),
	} {
		if got, err := CheckHoldNote(in); err != nil || got != want {
			t.Errorf("CheckHoldNote(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	if _, err := CheckHoldNote(strings.Repeat("ä", 129)); err == nil {
		t.Error("a note of 258 bytes passes")
	}
}
