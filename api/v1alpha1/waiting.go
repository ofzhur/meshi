// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WaitingState says whether a server waits in the ISP's rescue system.
type WaitingState string

const (
	// WaitingReady: the rescue system that the server was left in let meshi
	// in when it was last asked.
	WaitingReady WaitingState = "Ready"
	// WaitingNoAnswer: the server waited there, and answers nothing now, or
	// meshi has not asked it since its host was archived or Missing. It may be
	// switched off, or out of meshi's reach; meshi asks on.
	WaitingNoAnswer WaitingState = "NoAnswer"
	// WaitingNotThere: the server left the rescue system, or is not ready
	// there. Runs says whether a rescue system may run there all the same, and
	// Message what is known of it. Only a person ends this state, but where
	// nothing except the account's key is missing: that key ends it once the
	// account has it again.
	WaitingNotThere WaitingState = "NotThere"
)

// WaitingRuns says whether a server that is NotThere may run a rescue system
// all the same.
type WaitingRuns string

const (
	// WaitingRunsRescue: a rescue system runs there, as far as meshi knows: the
	// one that it waited in, which does not let meshi in any more, or the one
	// that an operation left it in before anybody made that ready. It is not
	// ready for an install there, somebody may get in, and only a restart ends
	// it.
	WaitingRunsRescue WaitingRuns = "Rescue"
	// WaitingRunsUnknown: nobody knows which system runs there, and nobody asked
	// for the server's own one. It counts as one that is in the rescue system: a
	// cleanup does not start it from its disks.
	WaitingRunsUnknown WaitingRuns = "Unknown"
	// WaitingRunsLeaving: nobody has seen which system runs there, but the server
	// is in use: somebody asked that it start from its disks, or an operation
	// failed on one that had left the rescue system. It does not count as one that
	// is in the rescue system, unless a look finds it there.
	WaitingRunsLeaving WaitingRuns = "Leaving"
)

// The limits of a HostWaiting's texts, in bytes (the CRD's are in
// characters).
const (
	MaxWaitingMessage     = 512
	MaxWaitingBy          = 256
	MaxWaitingOperationID = 64
	MaxWaitingHostKey     = 1024
)

// MaxOwnKeys is how many host keys a HostWaiting keeps of the system on the
// server's disks.
const MaxOwnKeys = 8

// HostWaiting says whether a server waits in the ISP's rescue system, and
// how meshi knows that system again.
type HostWaiting struct {
	// State is Ready (it waits there and let meshi in when it was last
	// asked), NoAnswer (it waited there and answers nothing now, or was not
	// asked since its host was archived or Missing) or NotThere (it left it, or
	// is not ready there: message says what is known). The CRD
	// checks its form, not a list, so that a later release may add one.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z]*$`
	// +required
	State WaitingState `json:"state"`
	// Since is since when this state holds.
	// +required
	Since metav1.Time `json:"since"`
	// Message says why, in a sentence without its full stop.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Message string `json:"message,omitempty"`
	// By is who moved the server there, or took it out: the principal's
	// name as in status.lastOperation; empty where nobody asked for it, as
	// after a power cut.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// OperationID is the operation request's ID that moved it there, or took
	// it out.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	OperationID string `json:"operationID,omitempty"`
	// Runs says of a server that is NotThere whether it may run a rescue system
	// all the same: Rescue (one runs there, as far as meshi knows, and is not
	// ready for an install), Unknown (nobody knows which system runs, and nobody
	// asked for the server's own one) or Leaving (nobody has seen which system
	// runs, but the server is in use: somebody asked that it start from its
	// disks, or an operation on it failed). Absent for any other: another system
	// runs, or the server is off, as message says. The CRD checks its form, not a
	// list, as that of state.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z]*$`
	// +optional
	Runs WaitingRuns `json:"runs,omitempty"`

	// Address is the IPv4 address at which the rescue system that the server
	// was left in answers, on port 22.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Address string `json:"address,omitempty"`
	// HostKey is the public SSH host key of that rescue system, as a line of
	// known_hosts has it without the address. The server runs that system
	// for as long as it shows this key: a rescue system makes a new one at
	// each start.
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:Pattern=`^[^\x00-\x1f\x7f-\x9f]*$`
	// +optional
	HostKey string `json:"hostKey,omitempty"`
	// Key is the SHA256 fingerprint of the account's SSH key that it lets in
	// as root.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Key string `json:"key,omitempty"`
	// ReadyAt is when it last let meshi in there, to about half an hour:
	// meshi asks more often than it writes that down. A rescue system that
	// the server was left in without being made ready there has none, and
	// neither has a host of a database that was put back from a backup, until
	// meshi has looked at its server.
	// +optional
	ReadyAt *metav1.Time `json:"readyAt,omitempty"`
	// ReadyFrom is since when meshi has found it ready there again and again,
	// never more than 30 days apart: the start of the move, or the look, that
	// found it so first. A decision about the server's disks that held then
	// holds until 30 days after readyAt; one that had run out by then does not
	// come back.
	// +optional
	ReadyFrom *metav1.Time `json:"readyFrom,omitempty"`
	// OwnKeys are the SHA256 fingerprints of the host keys of the system on
	// the server's disks, read without a login right before that was shut down
	// for the move. A server that shows one of them again runs that system. A
	// move of a server that waits already, or was switched off there, leaves
	// them as the first one wrote them, unless its own system ran in between, or
	// may have. None where nothing answered then.
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:MaxLength=64
	// +listType=atomic
	// +optional
	OwnKeys []string `json:"ownKeys,omitempty"`
	// Clean says whether the system on the server's disks shut down before the
	// move: true where the ISP said that the server was off after that system was
	// asked to, false where the server was reset, or its power cut, while it ran.
	// Absent where nobody knows, as of a server that was off before the move, and
	// once that system may have run since or the server was off since. A move of a
	// server that waits already leaves it as it is where the server still shows
	// the host key of that rescue system.
	// +optional
	Clean *bool `json:"clean,omitempty"`
	// WentOff says of a server that is NotThere that it went off in the rescue
	// system, or may have, and that nothing was seen to start it since: ownKeys
	// still speak of the system on its disks.
	// +optional
	WentOff bool `json:"wentOff,omitempty"`
	// Returns are the times at which meshi began to move the server back by
	// itself, after it restarted and its old system ran again: the last three,
	// the oldest first. Less than three within 24 hours, however they ended, are
	// needed for another. A move that a person asked for, and that brings the
	// server there, empties them.
	// +kubebuilder:validation:MaxItems=3
	// +listType=atomic
	// +optional
	Returns []metav1.Time `json:"returns,omitempty"`
}

// MadeReady says whether the rescue system that HostKey is about was made ready
// for the server to wait in, and not just left there by an operation that failed.
// ReadyFrom without a ReadyAt is that of a database that was put back from its
// backup: it was made ready, and nobody has looked since whether the server is
// there still.
func (w *HostWaiting) MadeReady() bool { return w.ReadyAt != nil || w.ReadyFrom != nil }

// SeenReady writes that the server was found ready in the rescue system at at,
// and that nothing says of its own system that it ran since from: the start of
// the move that brought it there, or at for a look. before is what was said of
// the server until then, nil for nothing.
func (w *HostWaiting) SeenReady(before *HostWaiting, from, at metav1.Time) {
	w.ReadyAt, w.ReadyFrom = at.DeepCopy(), from.DeepCopy()
	if before != nil && before.ReadyAt != nil && before.ReadyFrom != nil && from.Sub(before.ReadyAt.Time) < DecisionLife {
		w.ReadyFrom = before.ReadyFrom.DeepCopy()
	}
}

// WaitsInRescue says whether a server waits in the ISP's rescue system as
// far as meshi knows: it was left there, and nothing says that it left.
func WaitsInRescue(h *MeshiHost) bool {
	w := h.Status.Waiting
	return w != nil && (w.State == WaitingReady || w.State == WaitingNoAnswer)
}

// StillInRescue says whether a server is in a rescue system as far as meshi
// knows, ready there or not: a restart starts it from its disks.
func StillInRescue(h *MeshiHost) bool {
	w := h.Status.Waiting
	return WaitsInRescue(h) || w != nil && w.State == WaitingNotThere && w.Runs == WaitingRunsRescue
}

// MayBeInRescue says whether a server is in a rescue system as far as meshi
// knows, or may be in one since nobody asked for its own system: where an
// operation on it fails, or somebody cancels that, meshi does not start it from
// its disks.
func MayBeInRescue(h *MeshiHost) bool {
	w := h.Status.Waiting
	return StillInRescue(h) || w != nil && w.State == WaitingNotThere && w.Runs == WaitingRunsUnknown
}

// WaitingKeepProblem says why an install that keeps the data cannot start on
// a server that is in the rescue system: such an install reads the system
// that is on the disks while it runs, and restarts it. "" for a server that
// is not there, and for one of which nobody knows which system it runs: the
// install itself asks that one before anything restarts.
func WaitingKeepProblem(h *MeshiHost) string {
	is := "waits"
	switch {
	case !StillInRescue(h):
		return ""
	case !WaitsInRescue(h):
		is = "is still"
	}
	return fmt.Sprintf("%s %s in the rescue system, and an install that keeps the data starts from the system on its disks: start it from its disks first", Title(h), is)
}
