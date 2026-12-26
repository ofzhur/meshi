// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestMovesAnHour: a Robot account has as many moves an hour as its syncs and
// what meshi keeps back for other requests leave room for, and at least one while
// a move whose server is slow has what it needs: with none left, the server would be
// shut down and not started again. A Hetzner Cloud account has no such limit.
func TestMovesAnHour(t *testing.T) {
	for _, tt := range []struct {
		name         string
		typ          ProviderType
		hosts        int32
		interval     time.Duration
		registers    bool
		moves, syncs int
	}{
		{"12 servers, every 15 minutes", ProviderHetznerRobot, 12, 15 * time.Minute, false, 5, 52},
		{"40 servers, every 15 minutes", ProviderHetznerRobot, 40, 15 * time.Minute, false, 1, 164},
		{"44 servers, every 15 minutes", ProviderHetznerRobot, 44, 15 * time.Minute, false, 0, 180},
		{"44 servers, every 30 minutes", ProviderHetznerRobot, 44, 30 * time.Minute, false, 3, 90},
		{"40 servers, every 30 minutes", ProviderHetznerRobot, 40, 30 * time.Minute, false, 3, 82},
		{"40 servers, every hour", ProviderHetznerRobot, 40, time.Hour, false, 5, 41},
		{"the key is kept at the ISP", ProviderHetznerRobot, 12, 15 * time.Minute, true, 5, 56},
		{"no server yet", ProviderHetznerRobot, 0, time.Hour, false, 7, 1},
		{"every 25 minutes: three times in some hours", ProviderHetznerRobot, 9, 25 * time.Minute, false, 6, 30},
		{"more servers than the limit has requests", ProviderHetznerRobot, 400, 15 * time.Minute, false, 0, 1604},
		{"a sync leaves enough", ProviderHetznerRobot, 169, time.Hour, false, 1, 170},
		{"a sync leaves too little", ProviderHetznerRobot, 169, time.Hour, true, 0, 171},
		{"seldom", ProviderHetznerRobot, 12, 24 * time.Hour, false, 7, 13},
		{"Cloud", ProviderHetznerCloud, 40, 15 * time.Minute, true, 0, 0},
		{"no interval", ProviderHetznerRobot, 12, 0, false, 0, 0},
	} {
		a := &MeshiAccount{Spec: MeshiAccountSpec{Type: tt.typ, Inspection: &InspectionSpec{RegisterKey: tt.registers}}, Status: MeshiAccountStatus{Hosts: tt.hosts}}
		if moves, syncs := MovesAnHour(a, tt.interval); moves != tt.moves || syncs != tt.syncs {
			t.Errorf("%s: %d moves, %d requests; want %d and %d", tt.name, moves, syncs, tt.moves, tt.syncs)
		}
	}
}

// TestMovesInLine: the moves of an account that wait, in the order in which
// somebody asked for them; those that run, ended or cannot start are in no
// line, and neither are the hosts of other accounts and other operations.
func TestMovesInLine(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	host := func(name string, minute int, change func(*MeshiHost)) MeshiHost {
		req := OperationRequest{ID: name, Action: ActionAcquireRescue, RequestedBy: "user:alice", Params: map[string]string{ParamThen: ThenWait}}
		if minute >= 0 {
			req.RequestedAt = at.Add(time.Duration(minute) * time.Minute)
		}
		h := MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name, Annotations: map[string]string{AnnotationOperation: req.String()}},
			Spec: MeshiHostSpec{AccountRef: LocalReference{Name: "robot"}}}
		if change != nil {
			change(&h)
		}
		return h
	}
	op := func(id, action string, state OperationState) func(*MeshiHost) {
		return func(h *MeshiHost) {
			h.Status.LastOperation = &OperationStatus{ID: id, Action: action, State: state, Step: StepEnterRescue}
		}
	}
	deleted := metav1.NewTime(at)
	hosts := []MeshiHost{
		host("no-time", -1, nil),
		host("b-same", 3, nil),
		host("a-same", 3, nil),
		host("first", 1, op("first", ActionAcquireRescue, OperationPending)),
		host("back", 2, func(h *MeshiHost) {
			h.Annotations[AnnotationOperation] = OperationRequest{ID: "back", Action: ActionAcquireRescue, RequestedAt: at.Add(2 * time.Minute)}.String()
		}),
		host("runs", 0, op("runs", ActionAcquireRescue, OperationRunning)),
		host("ended", 0, op("ended", ActionAcquireRescue, OperationFailed)),
		host("after-another", 0, op("other", ActionInstall, OperationRunning)),
		host("resets", 0, func(h *MeshiHost) {
			h.Annotations[AnnotationOperation] = OperationRequest{ID: "x", Action: ActionReset, RequestedAt: at}.String()
		}),
		host("nonsense", 0, func(h *MeshiHost) { h.Annotations[AnnotationOperation] = "{" }),
		host("nothing", 0, func(h *MeshiHost) { h.Annotations = nil }),
		host("archived", 0, func(h *MeshiHost) { h.Spec.Archive = &HostArchive{} }),
		host("goes", 0, func(h *MeshiHost) { h.DeletionTimestamp = &deleted }),
		host("other-account", 0, func(h *MeshiHost) { h.Spec.AccountRef.Name = "cloud" }),
		host("other-namespace", 0, func(h *MeshiHost) { h.Namespace = "ns2" }),
	}
	var got []string
	for _, h := range MovesInLine(hosts, "ns", "robot") {
		got = append(got, h.Name)
	}
	if want := []string{"first", "back", "a-same", "b-same", "no-time"}; !slices.Equal(got, want) {
		t.Errorf("in line: %v, want %v", got, want)
	}
	if h := host("runs", 0, op("runs", ActionAcquireRescue, OperationRunning)); !Moving(&h) || MoveAsked(&h) != nil {
		t.Error("a move that runs is not under way, or still asked for")
	}
	if h := host("first", 0, nil); Moving(&h) || MoveAsked(&h) == nil {
		t.Error("a move that waits is under way, or not asked for")
	}
}
