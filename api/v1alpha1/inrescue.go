// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RescueSpec says what the ISP's rescue system is to an account's hosts.
//
// +kubebuilder:validation:XValidation:rule="!has(self.newServers) || !self.newServers || (has(self.required) && self.required)",message="rescue.newServers needs rescue.required: a new server is moved to wait in the rescue system"
type RescueSpec struct {
	// Required has a host of the account be Available only while its server
	// waits in the ISP's rescue system, ready for an install: its InRescue
	// condition says so. Turning it on or off restarts no server. Turned on,
	// the hosts whose servers run something else are Pending until somebody
	// moves them (acquire-rescue with then=wait); turned off, the condition
	// goes, and the servers stay where they are. false: Available means what
	// it means without it. Absent: nobody answered yet, which is as false.
	// +optional
	Required *bool `json:"required,omitempty"`

	// NewServers has meshi move a new server into the ISP's rescue system by
	// itself, where it waits, ready for an install: it restarts one that takes
	// the account's key and has nothing but a fresh system on its disks. That
	// system may be erased then. A server counts as new only where meshi saw the
	// account without it and it proves its age itself; any other waits for a
	// person, and so does one with data. Turning it on or off restarts nothing:
	// the servers that are there as it is turned on are none of the new ones.
	// +optional
	NewServers bool `json:"newServers,omitempty"`

	// TrustFirstHostKey lets meshi trust the first host key that a rescue
	// system shows which meshi started itself, where the ISP does not report
	// its key (Hetzner Cloud): acquire-rescue and install need it there. The
	// account's password goes nowhere because of it. The older setting
	// passwordToNewHostKey of spec.inspection allows the same, and lets the
	// password go to a new host key as well.
	// +optional
	TrustFirstHostKey bool `json:"trustFirstHostKey,omitempty"`
}

// ConditionInRescue (MeshiHost): the server waits in the ISP's rescue
// system, ready for an install. Only hosts of an account that requires it
// (RescueRequired) have it; one without it keeps the phase that it had
// before there was such a setting.
const ConditionInRescue = "InRescue"

// Where a server is, seen from the ISP's rescue system: the reasons of the
// InRescue condition, the API's filter and counts, and the labels of the
// metric. With Ready the condition is True, with the others False.
const (
	// InRescueReady: it waits in the rescue system, and let meshi in when it
	// was last asked.
	InRescueReady = "Ready"
	// InRescueMoving: it is being moved there, or waits for its turn.
	InRescueMoving = "Moving"
	// InRescueNoAnswer: it waited there, and answers nothing now, or was not
	// asked since its host was archived or Missing.
	InRescueNoAnswer = "NoAnswer"
	// InRescueNotThere: it runs something else, or is off, or nobody knows.
	InRescueNotThere = "NotThere"
)

// InRescueStates are the reasons of the InRescue condition.
var InRescueStates = []string{InRescueReady, InRescueMoving, InRescueNoAnswer, InRescueNotThere}

// What RescueState says of a host whose status.waiting says nothing of it.
const (
	rescueMoves     = "it is on its way to the rescue system"
	rescueAsked     = "a move to the rescue system is asked for, and waits for its turn"
	rescueReturns   = "it restarted, and its own system ran again: meshi moves it back to the rescue system"
	rescueBack      = "it restarted, and its own system runs again: meshi moves it back, and the move waits for its turn"
	rescueNew       = "a new server: meshi moves it there by itself"
	rescueNewAsked  = "a new server: meshi moves it there by itself, and the move waits for its turn"
	rescueNewMoves  = "a new server: meshi restarts it into the rescue system"
	rescueNewLeft   = "a new server that meshi left to a person: "
	rescueNobody    = "nobody moved it to the rescue system yet"
	rescueFailed    = "the last move to the rescue system did not go through: the host's history says why"
	rescueNoAddress = "it has no IPv4 address, so it cannot wait in the rescue system: leave it alone, or do not require the rescue system of the account's servers (acquisition.rescue.required)"
)

// RescueRequired says whether the hosts of an account are Available only
// while their servers wait in the ISP's rescue system.
func RescueRequired(a *MeshiAccount) bool {
	if !AcquisitionEnabled(a) {
		return false
	}
	r := a.Spec.Acquisition.Rescue
	return r != nil && r.Required != nil && *r.Required
}

// TrustsFirstHostKey says whether an account lets meshi trust the first host
// key of a rescue system that meshi started. It says nothing of the
// account's password.
func TrustsFirstHostKey(a *MeshiAccount) bool {
	if in := a.Spec.Inspection; in != nil && in.PasswordToNewHostKey {
		return true
	}
	return a.Spec.Acquisition != nil && a.Spec.Acquisition.Rescue != nil && a.Spec.Acquisition.Rescue.TrustFirstHostKey
}

// RescueSettingProblem says what keeps the servers of an account from
// waiting in the ISP's rescue system, whichever they are; "" when nothing is
// known to. An account that requires it all the same has no Available host.
func RescueSettingProblem(a *MeshiAccount) string {
	caps := a.Status.Capabilities
	for _, need := range []string{CapabilityRescue, CapabilityPower} {
		// (before the first sync nobody knows them)
		if len(caps) > 0 && !slices.Contains(caps, need) {
			what := "no rescue system that meshi can start"
			if need == CapabilityPower {
				what = "no power control"
			}
			return "servers cannot wait in the rescue system: " + string(a.Spec.Type) + " has " + what
		}
	}
	switch {
	case a.Spec.Inspection == nil || a.Spec.Inspection.SSHKeyRef == nil:
		return "servers cannot wait in the rescue system: the account has no SSH key, and the rescue system lets nobody in without one"
	case a.Spec.Type == ProviderHetznerCloud && !TrustsFirstHostKey(a):
		return newHostKeyProblem
	}
	return ""
}

// InRescueCondition is a host's InRescue condition; nil without one.
func InRescueCondition(h *MeshiHost) *metav1.Condition {
	return meta.FindStatusCondition(h.Status.Conditions, ConditionInRescue)
}

// RescueState says where a host's server is, seen from the ISP's rescue
// system (one of InRescueStates), and why. It reads the host only: what
// status.waiting says, and the move that is asked for or under way. The
// controller writes it as the InRescue condition of a host whose account
// requires it. A server that waits there ready is Ready until a move of it
// starts, and one that is to go back to its disks afterwards is not Moving.
func RescueState(h *MeshiHost) (state, why string) {
	w := h.Status.Waiting
	waits := w != nil && string(w.State) == InRescueReady
	switch {
	case MovesToRescue(h) && Returns(h):
		return InRescueMoving, rescueReturns
	case MovesToRescue(h) && TakesNew(h):
		return InRescueMoving, rescueNewMoves
	case MovesToRescue(h):
		return InRescueMoving, rescueMoves
	case waits:
		return InRescueReady, w.Message
	case Returns(h):
		return InRescueMoving, rescueBack
	case TakesNew(h):
		return InRescueMoving, rescueNewAsked
	case asksForRescue(h):
		return InRescueMoving, rescueAsked
	case w != nil && string(w.State) == InRescueNoAnswer:
		return InRescueNoAnswer, w.Message
	case h.Status.DetailsUpdated != nil && h.Status.Addresses.IPv4 == "":
		return InRescueNotThere, rescueNoAddress
	case w != nil && w.Message != "":
		return InRescueNotThere, w.Message
	case lastMoveFailed(h):
		return InRescueNotThere, rescueFailed
	case CameNew(h):
		return InRescueNotThere, rescueNew
	case ArrivalLeft(h) != "":
		return InRescueNotThere, rescueNewLeft + ArrivalLeft(h)
	}
	return InRescueNotThere, rescueNobody
}

// lastMoveFailed says whether the last acquire-rescue of a host that began did not
// go through, as far back as its history goes. One that was withdrawn while it
// waited for its turn, or refused, never moved the server.
func lastMoveFailed(h *MeshiHost) bool {
	for e := range endedOperations(h) {
		if e.Action == ActionAcquireRescue && e.StartedAt != nil {
			return e.State == string(OperationFailed)
		}
	}
	return false
}

// TellsRescueState says whether RescueState is anything to tell of a host:
// its account requires that its server waits in the rescue system, or somebody
// moved it there once, or asked for a move.
func TellsRescueState(h *MeshiHost) bool {
	return h.Status.Waiting != nil || InRescueCondition(h) != nil || MovesToRescue(h) || MoveAsked(h) != nil
}

// CountedRescueState is RescueState of a host that the counts of the states
// have: the API's summary and account, and the metric. ok is false for a host
// of which there is nothing to tell, and for one that is archived or Missing.
func CountedRescueState(h *MeshiHost) (state string, ok bool) {
	if !TellsRescueState(h) {
		return "", false
	}
	switch ComputePhase(h) {
	case HostArchived, HostMissing:
		return "", false
	}
	state, _ = RescueState(h)
	return state, true
}

// MovesToRescue says whether an operation is under way that leaves the
// server in the rescue system. One that cleans up does not any more.
func MovesToRescue(h *MeshiHost) bool {
	op := h.Status.LastOperation
	return StepsActive(h) && op.Cleanup == nil && op.Action == ActionAcquireRescue && op.Params[ParamThen] == ThenWait
}

// asksForRescue says whether somebody asked for a move that has not started
// and that leaves the server in the rescue system.
func asksForRescue(h *MeshiHost) bool {
	req := MoveAsked(h)
	return req != nil && req.Params[ParamThen] == ThenWait
}

// installableFrom says whether the InRescue condition c and the disks of a
// host leave it Available: the server waits, and somebody decided about its
// disks, for everybody or for an install of their own, or they are blank. With a
// decision that keeps the data and replaces the system alone, it is Available
// where that install can start in the rescue system (KeepsThere).
func installableFrom(h *MeshiHost, c *metav1.Condition) bool {
	d := DisksFreeCondition(h)
	if c.Status != metav1.ConditionTrue || d == nil {
		return false
	}
	switch d.Reason {
	case DisksFreeBlank, DisksFreeFreed, DisksFreePolicy, DisksFreeDecided:
		return true
	case DisksFreeKeepsData:
		return h.Status.Disks == nil || h.Status.Disks.Way != DisksWayKeep || KeepsThere(h)
	}
	return false
}

// OpenToOldKey says whether a host's server may run a rescue system that
// still lets the holder of another key than fingerprint in as root: the
// account's key was changed while the server waited there, and only a
// restart ends that. A power action that was asked for does not end it until
// somebody has seen another system there, or the server off; a reset that the
// ISP took does.
func OpenToOldKey(h *MeshiHost, fingerprint string) bool {
	w := h.Status.Waiting
	switch {
	case w == nil || w.Key == "" || w.Key == fingerprint:
		return false
	case w.Runs == WaitingRunsLeaving:
		return !wasReset(h, w.OperationID)
	}
	return WaitsInRescue(h) || w.Runs != ""
}

// wasReset says whether the operation id of a host was a reset that went
// through.
func wasReset(h *MeshiHost, id string) bool {
	if op := h.Status.LastOperation; op != nil && op.ID == id {
		return op.Action == ActionReset && op.State == OperationSucceeded
	}
	return slices.ContainsFunc(h.Status.History, func(e HistoryEntry) bool {
		return e.Type == HistoryOperation && e.OperationID == id && e.Action == ActionReset && e.State == string(OperationSucceeded)
	})
}
