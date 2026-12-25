// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// moveRequest is the annotation of an acquire-rescue that somebody asked for.
func moveRequest(id, then string) string {
	return OperationRequest{ID: id, Action: ActionAcquireRescue, RequestedBy: "user:alice",
		RequestedAt: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), Params: map[string]string{ParamThen: then}}.String()
}

// TestPhaseInRescue: every way through the phase of a host whose account
// requires the rescue system, and of one whose account does not. With the
// condition a host is Available only while its server waits ready and its disks
// are decided or blank; without it, the phase is what it was before there was
// the setting.
func TestPhaseInRescue(t *testing.T) {
	now := metav1.Now()
	free := map[string]metav1.ConditionStatus{
		DisksFreeBlank: metav1.ConditionTrue, DisksFreeFreed: metav1.ConditionTrue, DisksFreeUndecided: metav1.ConditionFalse,
		DisksFreeDecided: metav1.ConditionFalse, DisksFreeKeepsData: metav1.ConditionFalse, DisksFreeChanged: metav1.ConditionFalse,
		DisksFreeRunOut: metav1.ConditionFalse, DisksFreeNotLooked: metav1.ConditionUnknown, "": "",
	}
	// the reasons that leave a server that waits ready to install; for a decision
	// that replaces the system alone see TestPhaseKeepsThere
	installable := map[string]bool{DisksFreeBlank: true, DisksFreeFreed: true, DisksFreeDecided: true, DisksFreeKeepsData: true}
	keeps := map[string]struct {
		change func(*MeshiHost)
		phase  HostPhase
	}{
		"nothing":     {func(*MeshiHost) {}, ""},
		"no details":  {func(h *MeshiHost) { h.Status.DetailsUpdated = nil }, HostPending},
		"archived":    {func(h *MeshiHost) { h.Spec.Archive = &HostArchive{ArchivedAt: now} }, HostArchived},
		"claimed":     {func(h *MeshiHost) { h.Spec.ConsumerRef = &corev1.ObjectReference{Name: "a-machine"} }, HostClaimed},
		"held":        {func(h *MeshiHost) { h.Spec.Hold = &HostHold{Reason: HoldInUse} }, HostHeld},
		"maintenance": {func(h *MeshiHost) { h.Spec.Maintenance = true }, HostMaintenance},
		"missing": {func(h *MeshiHost) {
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: ConditionListed, Status: metav1.ConditionFalse})
		}, HostMissing},
		"not acquired": {func(h *MeshiHost) {
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: ConditionAcquired, Status: metav1.ConditionFalse, Reason: "Waiting"})
		}, HostPending},
		"acquired": {func(h *MeshiHost) {
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: ConditionAcquired, Status: metav1.ConditionTrue, Reason: "Acquired"})
		}, ""},
	}
	for _, state := range append([]string{""}, InRescueStates...) {
		for reason, status := range free {
			for _, gate := range []bool{false, true} {
				for what, keep := range keeps {
					h := &MeshiHost{Status: MeshiHostStatus{DetailsUpdated: &now, Disks: &HostDisks{Word: DisksHasData, Gate: gate}}}
					if state != "" {
						inRescue := metav1.ConditionFalse
						if state == InRescueReady {
							inRescue = metav1.ConditionTrue
						}
						h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: ConditionInRescue, Status: inRescue, Reason: state})
					}
					if reason != "" {
						h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: ConditionDisksFree, Status: status, Reason: reason})
					}
					keep.change(h)
					before := HostAvailable
					if status != metav1.ConditionTrue && (gate || reason == DisksFreeKeepsData) {
						before = HostPending
					}
					want := before
					if state != "" {
						if want = HostPending; state == InRescueReady && installable[reason] {
							want = HostAvailable
						}
					}
					if keep.phase != "" {
						before, want = keep.phase, keep.phase
					}
					name := fmt.Sprintf("in rescue %q, disks %q, gate %t, %s", state, reason, gate, what)
					if got := ComputePhase(h); got != want {
						t.Errorf("%s: %s, want %s", name, got, want)
					}
					if got := PhaseWithoutRescue(h); got != before {
						t.Errorf("%s: %s without the condition, want %s", name, got, before)
					}
				}
			}
		}
	}
}

// TestPhaseKeepsThere: with a decision that keeps the data and replaces the
// system alone, a host of an account that requires the rescue system is Available
// where the install can start there, and Pending where its old system did not shut
// down, or nobody knows. A decision disk by disk needs no such system.
func TestPhaseKeepsThere(t *testing.T) {
	now := metav1.Now()
	for _, tt := range []struct {
		name  string
		way   string
		clean *bool
		state string
		want  HostPhase
	}{
		{"shut down", DisksWayKeep, new(true), InRescueReady, HostAvailable},
		{"reset", DisksWayKeep, new(false), InRescueReady, HostPending},
		{"nobody knows", DisksWayKeep, nil, InRescueReady, HostPending},
		{"shut down, and not there", DisksWayKeep, new(true), InRescueNotThere, HostPending},
		{"disk by disk, reset", "custom", new(false), InRescueReady, HostAvailable},
	} {
		h := &MeshiHost{Status: MeshiHostStatus{DetailsUpdated: &now, Disks: &HostDisks{Word: DisksHasData, Way: tt.way, Gate: true},
			Waiting: &HostWaiting{State: WaitingReady, Clean: tt.clean}}}
		in := metav1.ConditionFalse
		if tt.state == InRescueReady {
			in = metav1.ConditionTrue
		} else {
			h.Status.Waiting.State = WaitingNotThere
		}
		h.Status.Conditions = []metav1.Condition{{Type: ConditionInRescue, Status: in, Reason: tt.state}, {Type: ConditionDisksFree, Status: metav1.ConditionFalse, Reason: DisksFreeKeepsData}}
		if got := ComputePhase(h); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
	}
}

// TestRescueState: where a server is, from what its host says of it and from
// the move that is asked for or under way; whether a decision about its disks
// has an end there; and whether the counts have the host.
func TestRescueState(t *testing.T) {
	details := metav1.Now()
	running := func(action, then string, cleans bool) func(*MeshiHost) {
		return func(h *MeshiHost) {
			h.Annotations = map[string]string{AnnotationOperation: moveRequest("m1", then)}
			op := &OperationStatus{ID: "m1", Action: action, State: OperationRunning, Step: StepEnterRescue, Params: map[string]string{ParamThen: then}}
			if cleans {
				op.Cleanup = &OperationCleanup{Reason: "Failed"}
			}
			h.Status.LastOperation = op
		}
	}
	asked := func(then string) func(*MeshiHost) {
		return func(h *MeshiHost) { h.Annotations = map[string]string{AnnotationOperation: moveRequest("m2", then)} }
	}
	// ended is a move that ended so, and moved its entry in the history; one that
	// never began has no startedAt
	ended := func(state OperationState, began bool) func(*MeshiHost) {
		return func(h *MeshiHost) {
			op := &OperationStatus{ID: "m2", Action: ActionAcquireRescue, State: state, FinishedAt: &details, Params: map[string]string{ParamThen: ThenWait}}
			if began {
				op.StartedAt = &details
			}
			h.Status.LastOperation = op
		}
	}
	moved := func(state OperationState, began bool) HistoryEntry {
		e := HistoryEntry{Time: details, Type: HistoryOperation, Action: ActionAcquireRescue, State: string(state)}
		if began {
			e.StartedAt = &details
		}
		return e
	}
	waits := func(state WaitingState, runs WaitingRuns, message string) *HostWaiting {
		return &HostWaiting{State: state, Runs: runs, Message: message}
	}
	for _, tt := range []struct {
		name  string
		w     *HostWaiting
		do    func(*MeshiHost)
		state string
		why   string
		// tells: there is something to tell without an account that requires the
		// rescue system.
		tells bool
	}{
		{name: "nobody moved it", state: InRescueNotThere, why: "nobody moved it to the rescue system yet"},
		{name: "no IPv4 address", do: func(h *MeshiHost) { h.Status.Addresses.IPv4 = "" }, state: InRescueNotThere,
			why: "it has no IPv4 address, so it cannot wait in the rescue system: leave it alone, or do not require the rescue system of the account's servers (acquisition.rescue.required)"},
		{name: "no IPv4 address known yet", do: func(h *MeshiHost) { h.Status.Addresses.IPv4, h.Status.DetailsUpdated = "", nil }, state: InRescueNotThere,
			why: "nobody moved it to the rescue system yet"},
		{name: "ready", w: waits(WaitingReady, "", "ready in the rescue system"), state: InRescueReady, why: "ready in the rescue system", tells: true},
		{name: "no answer", w: waits(WaitingNoAnswer, "", "it answers nothing"), state: InRescueNoAnswer, why: "it answers nothing", tells: true},
		{name: "it left", w: waits(WaitingNotThere, "", "it restarted: its own system runs again"), state: InRescueNotThere, why: "it restarted: its own system runs again", tells: true},
		{name: "it left, and has no address", w: waits(WaitingNotThere, "", "it restarted: its own system runs again"),
			do: func(h *MeshiHost) { h.Status.Addresses.IPv4 = "" }, state: InRescueNotThere, tells: true, why: rescueNoAddress},
		{name: "not ready there", w: waits(WaitingNotThere, WaitingRunsRescue, "the move failed"), state: InRescueNotThere, why: "the move failed", tells: true},
		{name: "it left without a word", w: waits(WaitingNotThere, "", ""), state: InRescueNotThere, why: "nobody moved it to the rescue system yet", tells: true},
		{name: "a state of a later meshi", w: waits("Asleep", "", "it sleeps"), state: InRescueNotThere, why: "it sleeps", tells: true},
		{name: "a move there runs", do: running(ActionAcquireRescue, ThenWait, false), state: InRescueMoving, why: "it is on its way to the rescue system", tells: true},
		{name: "a move there runs of one that waits", w: waits(WaitingReady, "", "ready in the rescue system"),
			do: running(ActionAcquireRescue, ThenWait, false), state: InRescueMoving, why: "it is on its way to the rescue system", tells: true},
		{name: "a move there cleans up", w: waits(WaitingNotThere, WaitingRunsLeaving, "it failed"),
			do: running(ActionAcquireRescue, ThenWait, true), state: InRescueNotThere, why: "it failed", tells: true},
		{name: "a move and back runs", do: running(ActionAcquireRescue, ThenBack, false), state: InRescueNotThere, why: "nobody moved it to the rescue system yet"},
		{name: "an install runs, and it still waits", w: waits(WaitingReady, "", "ready in the rescue system"),
			do: running(ActionInstall, "", false), state: InRescueReady, why: "ready in the rescue system", tells: true},
		{name: "an install took it out", w: waits(WaitingNotThere, WaitingRunsUnknown, "an install runs, asked for by anna"),
			do: running(ActionInstall, "", false), state: InRescueNotThere, why: "an install runs, asked for by anna", tells: true},
		{name: "an install that took it out cleans up", w: waits(WaitingNotThere, WaitingRunsUnknown, "an install runs, asked for by anna"),
			do: running(ActionInstall, "", true), state: InRescueNotThere, why: "an install runs, asked for by anna", tells: true},
		{name: "a move there is asked for", do: asked(ThenWait), state: InRescueMoving, why: "a move to the rescue system is asked for, and waits for its turn", tells: true},
		{name: "a move there is asked for of one that waits", w: waits(WaitingReady, "", "ready in the rescue system"),
			do: asked(ThenWait), state: InRescueReady, why: "ready in the rescue system", tells: true},
		{name: "a move there is asked for of one that is silent", w: waits(WaitingNoAnswer, "", "it answers nothing"),
			do: asked(ThenWait), state: InRescueMoving, why: "a move to the rescue system is asked for, and waits for its turn", tells: true},
		{name: "a move and back is asked for", do: asked(ThenBack), state: InRescueNotThere, why: "nobody moved it to the rescue system yet", tells: true},
		{name: "a move that was withdrawn as it waited", do: func(h *MeshiHost) {
			asked(ThenWait)(h)
			ended(OperationFailed, false)(h)
		}, state: InRescueNotThere, why: "nobody moved it to the rescue system yet"},
		{name: "a move that failed", do: ended(OperationFailed, true), state: InRescueNotThere, why: rescueFailed},
		{name: "a move that failed, and another operation since", do: func(h *MeshiHost) {
			h.Status.History = []HistoryEntry{moved(OperationSucceeded, true), moved(OperationFailed, true), moved(OperationFailed, false)}
			h.Status.LastOperation = &OperationStatus{ID: "r1", Action: ActionRefresh, State: OperationSucceeded, StartedAt: &details, FinishedAt: &details}
		}, state: InRescueNotThere, why: rescueFailed},
		{name: "a move that failed, and one and back since", do: func(h *MeshiHost) {
			h.Status.History = []HistoryEntry{moved(OperationFailed, true), moved(OperationSucceeded, true)}
			ended(OperationSucceeded, true)(h)
		}, state: InRescueNotThere, why: "nobody moved it to the rescue system yet"},
		{name: "a move that failed, of one that left", w: waits(WaitingNotThere, "", "it restarted: its own system runs again"), do: ended(OperationFailed, true),
			state: InRescueNotThere, why: "it restarted: its own system runs again", tells: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &MeshiHost{Status: MeshiHostStatus{DetailsUpdated: &details, Addresses: HostAddresses{IPv4: "192.0.2.11"}, Waiting: tt.w}}
			if tt.do != nil {
				tt.do(h)
			}
			if state, why := RescueState(h); state != tt.state || why != tt.why {
				t.Errorf("%s, %q; want %s, %q", state, why, tt.state, tt.why)
			}
			counted := func(name string, want bool) {
				if state, ok := CountedRescueState(h); ok != want || ok && state != tt.state {
					t.Errorf("%s: it counts as %q, %t; want %t", name, state, ok, want)
				}
			}
			counted("the account does not require it", tt.tells)
			h.Status.Conditions = []metav1.Condition{{Type: ConditionInRescue, Status: metav1.ConditionFalse, Reason: InRescueNotThere}}
			counted("the account requires it", true)
			h.Spec.Archive = &HostArchive{ArchivedAt: details}
			counted("archived", false)
			h.Spec.Archive = nil
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: ConditionListed, Status: metav1.ConditionFalse})
			counted("missing", false)
		})
	}
}

// TestRescueSetting: what an account wants of the rescue system, and what keeps
// its servers from waiting there.
func TestRescueSetting(t *testing.T) {
	yes, no := true, false
	key := &InspectionSpec{SSHKeyRef: &SecretReference{Name: "k"}}
	rescue := func(enabled bool, r *RescueSpec) *AcquisitionSpec {
		return &AcquisitionSpec{Enabled: enabled, Rescue: r}
	}
	all := []string{CapabilityRescue, CapabilityPower}
	const noKey = "servers cannot wait in the rescue system: the account has no SSH key, and the rescue system lets nobody in without one"
	const trust = `Hetzner Cloud reports no host key for its rescue system: turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`
	for _, tt := range []struct {
		name             string
		typ              ProviderType
		in               *InspectionSpec
		acq              *AcquisitionSpec
		caps             []string
		required, trusts bool
		problem          string
	}{
		{name: "nothing said", typ: ProviderHetznerRobot, in: key, caps: all},
		{name: "not answered", typ: ProviderHetznerRobot, in: key, acq: rescue(true, nil)},
		{name: "not answered, the key trusted", typ: ProviderHetznerCloud, in: key, acq: rescue(true, &RescueSpec{TrustFirstHostKey: true}), trusts: true},
		{name: "no", typ: ProviderHetznerRobot, in: key, acq: rescue(true, &RescueSpec{Required: &no})},
		{name: "yes", typ: ProviderHetznerRobot, in: key, acq: rescue(true, &RescueSpec{Required: &yes}), required: true, caps: all},
		{name: "yes, and nobody knows what the ISP can", typ: ProviderHetznerRobot, in: key, acq: rescue(true, &RescueSpec{Required: &yes}), required: true},
		{name: "yes, without the acquisition", typ: ProviderHetznerRobot, in: key, acq: rescue(false, &RescueSpec{Required: &yes})},
		{name: "no key", typ: ProviderHetznerRobot, acq: rescue(true, &RescueSpec{Required: &yes}), required: true, problem: noKey},
		{name: "a password only", typ: ProviderHetznerRobot, in: &InspectionSpec{PasswordRef: &SecretReference{Name: "p"}}, problem: noKey},
		{name: "Cloud", typ: ProviderHetznerCloud, in: key, acq: rescue(true, &RescueSpec{Required: &yes}), required: true, problem: trust},
		{name: "Cloud, the old setting", typ: ProviderHetznerCloud, in: &InspectionSpec{SSHKeyRef: key.SSHKeyRef, PasswordToNewHostKey: true}, trusts: true},
		{name: "Cloud, trust without the acquisition", typ: ProviderHetznerCloud, in: key, acq: rescue(false, &RescueSpec{TrustFirstHostKey: true}), trusts: true},
		{name: "no rescue system", typ: "example", in: key, caps: []string{CapabilityPower}, problem: "servers cannot wait in the rescue system: example has no rescue system that meshi can start"},
		{name: "no power control", typ: "example", in: key, caps: []string{CapabilityRescue}, problem: "servers cannot wait in the rescue system: example has no power control"},
	} {
		a := &MeshiAccount{Spec: MeshiAccountSpec{Type: tt.typ, Inspection: tt.in, Acquisition: tt.acq}, Status: MeshiAccountStatus{Capabilities: tt.caps}}
		if got := RescueRequired(a); got != tt.required {
			t.Errorf("%s: required %t", tt.name, got)
		}
		if got := TrustsFirstHostKey(a); got != tt.trusts {
			t.Errorf("%s: trusts the first host key %t", tt.name, got)
		}
		if got := RescueSettingProblem(a); got != tt.problem {
			t.Errorf("%s: problem %q, want %q", tt.name, got, tt.problem)
		}
	}
}

// TestOpenToOldKey: a server is open to the key before while the rescue system
// may run that took it, and no longer once it was reset, was seen elsewhere or
// was moved again.
func TestOpenToOldKey(t *testing.T) {
	const old, now = "SHA256:old", "SHA256:new"
	reset := func(state OperationState) *OperationStatus {
		return &OperationStatus{ID: "r1", Action: ActionReset, State: state}
	}
	for _, tt := range []struct {
		name string
		w    *HostWaiting
		op   *OperationStatus
		hist []HistoryEntry
		want bool
	}{
		{name: "never waited"},
		{name: "ready", w: &HostWaiting{State: WaitingReady, Key: old}, want: true},
		{name: "ready with the new key", w: &HostWaiting{State: WaitingReady, Key: now}},
		{name: "ready, and nobody knows with which", w: &HostWaiting{State: WaitingReady}},
		{name: "no answer", w: &HostWaiting{State: WaitingNoAnswer, Key: old}, want: true},
		{name: "it lets only the old key in", w: &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsRescue, Key: old}, want: true},
		{name: "nobody knows what runs", w: &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsUnknown, Key: old}, want: true},
		{name: "its own system runs", w: &HostWaiting{State: WaitingNotThere, Key: old}},
		{name: "a reboot was asked for", w: &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsLeaving, Key: old, OperationID: "b1"},
			op: &OperationStatus{ID: "b1", Action: ActionReboot, State: OperationSucceeded}, want: true},
		{name: "a reset went through", w: &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsLeaving, Key: old, OperationID: "r1"}, op: reset(OperationSucceeded)},
		{name: "a reset failed", w: &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsLeaving, Key: old, OperationID: "r1"}, op: reset(OperationFailed), want: true},
		{name: "a reset went through, and something else after it", w: &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsLeaving, Key: old, OperationID: "r1"},
			op:   &OperationStatus{ID: "x", Action: ActionRefresh, State: OperationSucceeded},
			hist: []HistoryEntry{{Type: HistoryOperation, OperationID: "r1", Action: ActionReset, State: string(OperationSucceeded)}}},
	} {
		h := &MeshiHost{Status: MeshiHostStatus{Waiting: tt.w, LastOperation: tt.op, History: tt.hist}}
		if got := OpenToOldKey(h, now); got != tt.want {
			t.Errorf("%s: open to the old key %t, want %t", tt.name, got, tt.want)
		}
	}
}

// TestInRescueTexts: what a host says fits into a condition, and ends without a
// full stop, as the other messages do.
func TestInRescueTexts(t *testing.T) {
	for _, text := range []string{rescueMoves, rescueAsked, rescueNobody, rescueNoAddress} {
		if text == "" || strings.HasSuffix(text, ".") || len(text) > 512 {
			t.Errorf("%q", text)
		}
	}
}
