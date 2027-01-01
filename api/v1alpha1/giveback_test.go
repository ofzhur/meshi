// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestGiveBackSays: the sentence about how far a give-back is, in each state.
func TestGiveBackSays(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 31, 14, 20, 0, 0, time.UTC))
	for _, tc := range []struct {
		status *HostGiveBackStatus
		gone   bool
		want   string
	}{
		{nil, false, "it is about to begin"},
		{&HostGiveBackStatus{State: GiveBackEnded, Message: "the last one"}, false, "it is about to begin"},
		{&HostGiveBackStatus{State: GiveBackEnded, Message: "the last one"}, true, "its claim has ended"},
		{&HostGiveBackStatus{State: GiveBackStopping}, false, "the cluster's system on it is being stopped"},
		{&HostGiveBackStatus{State: GiveBackStopping, Message: "it waits until inspect has ended"}, false, "the cluster's system on it is being stopped: it waits until inspect has ended"},
		{&HostGiveBackStatus{State: GiveBackErasing}, false, "its disks are being erased"},
		{&HostGiveBackStatus{State: GiveBackErasing, Done: 319, Total: 1000}, false, "its disks are being erased, 31 %"},
		{&HostGiveBackStatus{State: GiveBackErasing, Done: 1999, Total: 1000}, false, "its disks are being erased, 100 %"},
		{&HostGiveBackStatus{State: GiveBackWaiting, NextAt: &at, Message: "a write failed"}, false, "the last try failed, and the next one is at 14:20 UTC: a write failed"},
		{&HostGiveBackStatus{State: GiveBackWaiting, Message: "account robot is paused"}, false, "it waits: account robot is paused"},
	} {
		h := &MeshiHost{Status: MeshiHostStatus{GiveBack: tc.status}}
		if !tc.gone {
			h.Spec.ConsumerRef, h.Spec.GiveBack = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "w-1"}, &HostGiveBack{Disks: GiveBackErase}
		}
		if got := GiveBackSays(h); got != tc.want {
			t.Errorf("%+v says %q, want %q", tc.status, got, tc.want)
		}
	}
}

// TestGiveBackRefusals: which actions a host refuses once it is to be given back.
func TestGiveBackRefusals(t *testing.T) {
	h := &MeshiHost{Status: MeshiHostStatus{Provider: ProviderInfo{ServerName: "node-7"}}}
	h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "w-1"}
	for _, action := range Actions {
		if why := GiveBackRefusal(h, action); why != "" {
			t.Errorf("without an order %s is refused: %s", action, why)
		}
	}
	h.Spec.GiveBack = &HostGiveBack{Disks: GiveBackErase}
	refused := map[string]bool{ActionPowerOn: true, ActionReboot: true, ActionReset: true}
	for _, action := range Actions {
		why := GiveBackRefusal(h, action)
		if (why != "") != refused[action] || refused[action] && why != "node-7 is being given back, and "+action+" would start the cluster's system on it again: it is about to begin" {
			t.Errorf("%s: %q", action, why)
		}
	}
	if why := ClaimedRefusal(h); why != "node-7 is claimed by meshimachine clusters/w-1: what is on it is the cluster's; it is being given back: it is about to begin" {
		t.Errorf("a decision about its disks is refused with %q", why)
	}
	if why := GiveBackCannotBeCancelled(h); !strings.Contains(why, "spec.giveBack.giveUp") || !strings.HasSuffix(why, ": it is about to begin") {
		t.Errorf("a cancel is refused with %q", why)
	}
	h.Spec.ConsumerRef = nil
	if GivingBack(h) {
		t.Error("a host that nobody claimed is given back")
	}
}

// TestGiveBackAction: give-back is meshi's own, and no other action is. It runs on claimed
// hosts, takes nothing, and has 72 hours; none of its steps holds a worker for longer than
// a step of any other action does, but those that ask how far the erase is.
func TestGiveBackAction(t *testing.T) {
	for _, action := range Actions {
		if info, _ := LookupAction(action); info.Own != (action == ActionGiveBack) {
			t.Errorf("%s is meshi's own: %v", action, info.Own)
		}
	}
	info, _ := LookupAction(ActionGiveBack)
	if err := info.Check(); err != nil {
		t.Error(err)
	}
	if info.Unclaimed || info.HostOnly || info.SparesHeld || info.Confirm || info.Queued || len(info.Params) > 0 || info.Deadline != 72*time.Hour || info.Permission != PermissionHostsInstall {
		t.Errorf("give-back is %+v", info)
	}
	for _, s := range slices.Concat(info.Steps, info.CleanupSteps) {
		if asks := s.Name == StepUnbootable || s.Name == StepErase; s.Timeout() > 10*time.Minute != asks {
			t.Errorf("%s may take %s", s.Name, s.Timeout())
		}
	}
}

// TestGiveBackStopped: when the cluster's system stopped is written once.
func TestGiveBackStopped(t *testing.T) {
	st := NewGiveBack(HostConsumer{Namespace: "clusters", Name: "w-1"}, "")
	first := time.Date(2026, 12, 31, 14, 20, 0, 0, time.UTC)
	st.Stopped(first)
	st.Stopped(first.Add(time.Hour))
	if st.State != GiveBackStopping || !st.StoppedAt.Time.Equal(first) {
		t.Errorf("%+v", st)
	}
	if n, ok := st.Percent(); ok || n != 0 {
		t.Errorf("before an erase %d %% is done", n)
	}
}

// TestHeldGivenBack: the text of a host that is held since it was given back.
func TestHeldGivenBack(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 17, 14, 20, 0, 0, time.UTC))
	h := &MeshiHost{Status: MeshiHostStatus{Provider: ProviderInfo{ServerName: "node-7"}}}
	h.Spec.Hold = &HostHold{Reason: HoldGivenBack, By: "anna", At: &at, Note: "not erased: may hold the secrets of clusters/w-1"}
	const want = "node-7 was given back on 17 Dec, and is held: not erased: may hold the secrets of clusters/w-1"
	if got := HeldText(h, at.Add(24*time.Hour)); got != want {
		t.Errorf("the text is %q, want %q", got, want)
	}
}
