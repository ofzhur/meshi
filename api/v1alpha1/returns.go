// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// This file holds what a move back is (docs/design.md, "Back after a
// restart"): a server that waited in the ISP's rescue system restarted, its old
// system runs again, and meshi moves it back by itself. When it does is the
// controller's (internal/controller/returns.go); how often it did, whose move
// it is, and the words for it are here, as the API tells them too.

// RequestedByMeshi is who the operations are requested by that meshi asks for
// by itself.
const RequestedByMeshi = "meshi"

// The reasons of the moves that meshi asks for by itself.
const (
	// ReasonRestarted: a server that waited in the rescue system restarted, and is
	// moved back.
	ReasonRestarted = "restarted"
	// ReasonNewServer: a new server is moved there (newservers.go).
	ReasonNewServer = "new server"
)

const (
	// MaxReturns is how often meshi moves a server back by itself within
	// ReturnsWithin: a server that goes on restarting is left to a person then.
	MaxReturns = 3
	// ReturnsWithin is what the moves back are counted over.
	ReturnsWithin = 24 * time.Hour
	// ReturnSeen is how long ago, at most, meshi saw a server wait that it moves
	// back. It may be in use again after that.
	ReturnSeen = 2 * time.Hour
)

// OwnRunsText is what status.waiting says of a server that restarted while it
// waited in the rescue system, and runs its own system again. It stands alone
// until meshi has decided whether it moves the server back (ReturnOpen); why it
// does not, and what became of the move, follow it.
const OwnRunsText = "it restarted: its own system runs again"

// RecentReturns says how many moves back began less than ReturnsWithin before
// now. One that began after now counts: the clock was set back since.
func (w *HostWaiting) RecentReturns(now time.Time) int {
	if w == nil {
		return 0
	}
	n := 0
	for _, at := range w.Returns {
		if now.Sub(at.Time) < ReturnsWithin {
			n++
		}
	}
	return n
}

// BeginReturn notes that a move back begins at at. It keeps the last MaxReturns
// of them: no other begins while so many are recent.
func (w *HostWaiting) BeginReturn(at metav1.Time) {
	w.Returns = append(w.Returns, *at.DeepCopy())
	if more := len(w.Returns) - MaxReturns; more > 0 {
		w.Returns = append([]metav1.Time(nil), w.Returns[more:]...)
	}
}

// IsOwnMove says whether a request, or an operation, is a move that meshi asked
// for by itself: nobody else did.
func IsOwnMove(action, requestedBy string) bool {
	return action == ActionAcquireRescue && requestedBy == RequestedByMeshi
}

// IsReturn says whether it is a move back of a server that restarted: every own
// move that is not for a new server.
func IsReturn(action, requestedBy, reason string) bool {
	return IsOwnMove(action, requestedBy) && reason != ReasonNewServer
}

// OwnMoveAsked says whether a host has a move of meshi's own that is asked for and
// has not started. It stands in nobody's way: whoever asks for a move, a power
// action, an install or a hold takes its place.
func OwnMoveAsked(h *MeshiHost) bool {
	req := MoveAsked(h)
	return req != nil && IsOwnMove(req.Action, req.RequestedBy) && WaitsForMove(h)
}

// ownMove is the reason of the move of meshi's own that is asked for on a host, or
// under way there forward; ok is false without one.
func ownMove(h *MeshiHost) (reason string, ok bool) {
	if op := h.Status.LastOperation; MovesToRescue(h) {
		return op.Reason, IsOwnMove(op.Action, op.RequestedBy)
	}
	if !OwnMoveAsked(h) {
		return "", false
	}
	return MoveAsked(h).Reason, true
}

// ReturnOpen says of a host whether its server restarted while it waited, and
// meshi has yet to say whether it moves it back, where the account has its servers
// wait there: nobody asked for the restart, or for anything since. The loop that
// looks at the servers which wait does so within about a minute, unless the account
// is paused, and only for as long as meshi may move the server back at all.
func ReturnOpen(h *MeshiHost, now time.Time) bool {
	w := h.Status.Waiting
	return w != nil && w.State == WaitingNotThere && w.Runs == "" && w.By == "" && w.Message == OwnRunsText &&
		now.Sub(w.Since.Time) <= ReturnSeen && !OperationActive(h)
}

// Returns says whether a move back of meshi's own is asked for on a host, or under
// way there forward.
func Returns(h *MeshiHost) bool {
	reason, own := ownMove(h)
	return own && reason != ReasonNewServer
}
