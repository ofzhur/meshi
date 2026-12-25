// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"iter"
	"slices"
	"strings"
)

// MoveFailed says why the last acquire-rescue of a host did not go through,
// where that is what is to be said of its server: it does not wait in the ISP's
// rescue system, and nobody moves it there now or has installed on it since.
// "" for any other host, for one that is archived or Missing, and where
// somebody cancelled the move or withdrew it.
func MoveFailed(h *MeshiHost) string {
	switch ComputePhase(h) {
	case HostArchived, HostMissing:
		return ""
	}
	if state, _ := RescueState(h); state != InRescueNotThere || Moving(h) || MoveAsked(h) != nil {
		return ""
	}
	for e := range endedOperations(h) {
		switch {
		case e.Action == ActionInstall && e.State == string(OperationSucceeded):
			return ""
		case e.Action != ActionAcquireRescue || e.StartedAt == nil:
		case e.State != string(OperationFailed) || strings.HasPrefix(e.Message, "cancelled: "):
			return ""
		default:
			return e.Message
		}
	}
	return ""
}

// endedOperations are the operations of a host that ended, the last one first,
// as far back as its history goes. That one may come twice: the history has it
// too, with a message that may be cut.
func endedOperations(h *MeshiHost) iter.Seq[HistoryEntry] {
	return func(yield func(HistoryEntry) bool) {
		if op := h.Status.LastOperation; op != nil && op.FinishedAt != nil {
			e := HistoryEntry{Type: HistoryOperation, Action: op.Action, State: string(op.State), OperationID: op.ID, Message: op.Message, StartedAt: op.StartedAt}
			if !yield(e) {
				return
			}
		}
		for _, e := range slices.Backward(h.Status.History) {
			if e.Type == HistoryOperation && !yield(e) {
				return
			}
		}
	}
}
