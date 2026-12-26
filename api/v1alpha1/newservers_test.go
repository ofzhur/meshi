// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestNewServerWords: what a host says of the rescue system whose server came new to
// its account: before the move, as it waits, as it runs, after it, and once meshi has
// left it to a person; and whose move it is.
func TestNewServerWords(t *testing.T) {
	now := metav1.Now()
	asked := func(by, reason string) func(*MeshiHost) {
		return func(h *MeshiHost) {
			h.Annotations = map[string]string{AnnotationOperation: OperationRequest{
				ID: "m1", Action: ActionAcquireRescue, RequestedBy: by, Reason: reason, RequestedAt: now.Time, Params: map[string]string{ParamThen: ThenWait},
			}.String()}
		}
	}
	op := func(by, reason string, state OperationState, cleans bool) func(*MeshiHost) {
		return func(h *MeshiHost) {
			asked(by, reason)(h)
			h.Status.LastOperation = &OperationStatus{ID: "m1", Action: ActionAcquireRescue, State: state, Step: StepEnterRescue,
				RequestedBy: by, Reason: reason, StartedAt: &now, Params: map[string]string{ParamThen: ThenWait}}
			if state == OperationFailed {
				h.Status.LastOperation.FinishedAt = &now
			}
			if cleans {
				h.Status.LastOperation.Cleanup = &OperationCleanup{Reason: "Failed"}
			}
		}
	}
	waiting := func(state WaitingState, why string) func(*MeshiHost) {
		return func(h *MeshiHost) {
			h.Status.Waiting = &HostWaiting{State: state, Message: why, Since: now}
		}
	}
	const left = "it has a login of its own"
	for _, tt := range []struct {
		name       string
		arrival    string
		message    string
		do         func(*MeshiHost)
		state, why string
		// moves says that a move of a new server is asked for or under way, back
		// that a move back is.
		moves, back bool
	}{
		{name: "came new", arrival: ArrivalNew, state: InRescueNotThere, why: "a new server: meshi moves it there by itself"},
		{name: "asked for", arrival: ArrivalNew, do: asked(RequestedByMeshi, ReasonNewServer), moves: true,
			state: InRescueMoving, why: "a new server: meshi moves it there by itself, and the move waits for its turn"},
		{name: "runs", arrival: ArrivalNew, do: op(RequestedByMeshi, ReasonNewServer, OperationRunning, false), moves: true,
			state: InRescueMoving, why: "a new server: meshi restarts it into the rescue system"},
		{name: "cleans up", arrival: ArrivalBefore, message: "its move to the rescue system did not go through",
			do:    op(RequestedByMeshi, ReasonNewServer, OperationRunning, true),
			state: InRescueNotThere, why: "a new server that meshi left to a person: its move to the rescue system did not go through"},
		{name: "a person's move of a new one", arrival: ArrivalNew, do: op("user:alice", ReasonNewServer, OperationRunning, false),
			state: InRescueMoving, why: "it is on its way to the rescue system"},
		{name: "waits there", arrival: ArrivalNew, do: waiting(WaitingReady, "ready in the rescue system"),
			state: InRescueReady, why: "ready in the rescue system"},
		{name: "silent there", arrival: ArrivalNew, do: waiting(WaitingNoAnswer, "it answers nothing"),
			state: InRescueNoAnswer, why: "it answers nothing"},
		{name: "moved back", arrival: ArrivalNew, back: true, do: func(h *MeshiHost) {
			waiting(WaitingNotThere, "it restarted: its own system runs again")(h)
			asked(RequestedByMeshi, ReasonRestarted)(h)
		}, state: InRescueMoving, why: "it restarted, and its own system runs again: meshi moves it back, and the move waits for its turn"},
		{name: "left", arrival: ArrivalBefore, message: left,
			state: InRescueNotThere, why: "a new server that meshi left to a person: " + left},
		{name: "left, and a move of a person failed", arrival: ArrivalBefore, message: left, do: op("user:alice", "", OperationFailed, false),
			state: InRescueNotThere, why: "the last move to the rescue system did not go through: the host's history says why"},
		{name: "there before", arrival: ArrivalBefore, state: InRescueNotThere, why: "nobody moved it to the rescue system yet"},
		{name: "a message without an arrival", message: left, state: InRescueNotThere, why: "nobody moved it to the rescue system yet"},
	} {
		h := &MeshiHost{Status: MeshiHostStatus{DetailsUpdated: &now, Addresses: HostAddresses{IPv4: "192.0.2.11"},
			Acquisition: &HostAcquisition{Arrival: tt.arrival, ArrivalMessage: tt.message}}}
		if tt.do != nil {
			tt.do(h)
		}
		if state, why := RescueState(h); state != tt.state || why != tt.why {
			t.Errorf("%s: %s, %q; want %s, %q", tt.name, state, why, tt.state, tt.why)
		}
		if got := TakesNew(h); got != tt.moves {
			t.Errorf("%s: takes a new server %t", tt.name, got)
		}
		if got := Returns(h); got != tt.back {
			t.Errorf("%s: moves back %t", tt.name, got)
		}
		if got := CameNew(h); got != (tt.arrival == ArrivalNew) {
			t.Errorf("%s: came new %t", tt.name, got)
		}
		want := ""
		if tt.arrival == ArrivalBefore {
			want = tt.message
		}
		if got := ArrivalLeft(h); got != want {
			t.Errorf("%s: left to a person because %q, want %q", tt.name, got, want)
		}
	}
	if h := (&MeshiHost{}); CameNew(h) || ArrivalLeft(h) != "" || TakesNew(h) {
		t.Error("a host without a word about its arrival is a new one")
	}
}

// TestAsksForNewServers: the setting counts only where the rescue system is
// required, and the acquisition is on; nothing turns it on by being absent.
func TestAsksForNewServers(t *testing.T) {
	yes, no := true, false
	for _, tt := range []struct {
		name string
		in   *AcquisitionSpec
		want bool
	}{
		{"nothing", nil, false},
		{"the acquisition alone", &AcquisitionSpec{Enabled: true}, false},
		{"required alone", &AcquisitionSpec{Enabled: true, Rescue: &RescueSpec{Required: &yes}}, false},
		{"both", &AcquisitionSpec{Enabled: true, Rescue: &RescueSpec{Required: &yes, NewServers: true}}, true},
		{"not required", &AcquisitionSpec{Enabled: true, Rescue: &RescueSpec{Required: &no, NewServers: true}}, false},
		{"required not answered", &AcquisitionSpec{Enabled: true, Rescue: &RescueSpec{NewServers: true}}, false},
		{"the acquisition off", &AcquisitionSpec{Rescue: &RescueSpec{Required: &yes, NewServers: true}}, false},
	} {
		if got := AsksForNewServers(&MeshiAccount{Spec: MeshiAccountSpec{Acquisition: tt.in}}); got != tt.want {
			t.Errorf("%s: %t, want %t", tt.name, got, tt.want)
		}
	}
}

// TestRankOf: people before moves back, and those before new servers, whenever each
// was asked for; whoever writes meshi's reason into a request of theirs stays a
// person.
func TestRankOf(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	host := func(name string, minute int, by, reason string) MeshiHost {
		req := OperationRequest{ID: name, Action: ActionAcquireRescue, RequestedBy: by, Reason: reason,
			RequestedAt: at.Add(time.Duration(minute) * time.Minute), Params: map[string]string{ParamThen: ThenWait}}
		return MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name, Annotations: map[string]string{AnnotationOperation: req.String()}},
			Spec: MeshiHostSpec{AccountRef: LocalReference{Name: "robot"}}}
	}
	hosts := []MeshiHost{
		host("new-first", 0, RequestedByMeshi, ReasonNewServer),
		host("new-second", 1, RequestedByMeshi, ReasonNewServer),
		host("back", 2, RequestedByMeshi, ReasonRestarted),
		host("back-unsaid", 3, RequestedByMeshi, ""),
		host("alice", 4, "user:alice", ""),
		host("bob", 5, "user:bob", ReasonNewServer),
	}
	var got []string
	for _, h := range MovesInLine(hosts, "ns", "robot") {
		got = append(got, h.Name)
	}
	want := []string{"alice", "bob", "back", "back-unsaid", "new-first", "new-second"}
	if len(got) != len(want) {
		t.Fatalf("in line: %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("in line: %v, want %v", got, want)
		}
	}
	for _, tt := range []struct {
		action, by, reason string
		own, back, new     bool
	}{
		{ActionAcquireRescue, RequestedByMeshi, ReasonNewServer, true, false, true},
		{ActionAcquireRescue, RequestedByMeshi, ReasonRestarted, true, true, false},
		{ActionAcquireRescue, RequestedByMeshi, "", true, true, false},
		{ActionAcquireRescue, "user:meshi", ReasonNewServer, false, false, false},
		{ActionAcquireRescue, "", ReasonNewServer, false, false, false},
		{ActionInstall, RequestedByMeshi, ReasonNewServer, false, false, false},
		{ActionAcquire, RequestedByMeshi, ReasonNewServer, false, false, false},
	} {
		if got := IsOwnMove(tt.action, tt.by); got != tt.own {
			t.Errorf("%s by %q: meshi's own move %t", tt.action, tt.by, got)
		}
		if got := IsReturn(tt.action, tt.by, tt.reason); got != tt.back {
			t.Errorf("%s by %q, %q: a move back %t", tt.action, tt.by, tt.reason, got)
		}
		if got := IsNewServerMove(tt.action, tt.by, tt.reason); got != tt.new {
			t.Errorf("%s by %q, %q: a move of a new server %t", tt.action, tt.by, tt.reason, got)
		}
	}
}
