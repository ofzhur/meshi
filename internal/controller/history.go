// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Event reasons of the archive, recorded by whichever controller writes
// the host's new phase first.
const (
	EventArchived = "Archived"
	EventRestored = "Restored"
)

// The longest values a history entry takes (the CRD's limits, but for an
// operation's message: an entry has room for the whole note of an accept
// and no more than it needs, as a host keeps a hundred).
const (
	maxHistoryMessage   = 512
	maxHistoryBy        = 256
	maxHistoryAction    = 32
	maxHistoryOperation = 64
	// maxReason is the longest reason of an operation that meshi asked for by
	// itself.
	maxReason = 64
)

// phaseChange is a change of a host's phase; zero when it did not change. came says
// that the write found that its server is a new one, and left why it leaves such a
// server to a person.
type phaseChange struct {
	from, to v1alpha1.HostPhase
	came     bool
	left     string
}

func (c phaseChange) archived() bool {
	return c.from != c.to && c.to == v1alpha1.HostArchived
}

func (c phaseChange) restored() bool {
	return c.from != c.to && c.from == v1alpha1.HostArchived
}

// setPhase recomputes a host's phase and records a change in its
// history: an Archived entry (who and why from spec.archive) when it is
// archived, a Restored entry when the archive is removed, a Phase entry
// for the other changes, except those to and from Missing, which the
// sync's Missing and Listed entries tell. A host's first phase is no
// change. It seeds the history of a host that has none. The writes of the
// controllers go through phaseWriter.setPhase, which brings the condition in
// line that the phase follows.
//
// It runs inside patchStatus's mutate, which may run again on a fresh
// copy after a conflict: it decides from the host it is given only.
func setPhase(h *v1alpha1.MeshiHost, now time.Time) phaseChange {
	seedHistory(h)
	endLostAcquisition(h, now)
	from, to := h.Status.Phase, v1alpha1.ComputePhase(h)
	h.Status.Phase = to
	if from == to || from == "" {
		return phaseChange{}
	}
	at := metav1.NewTime(now)
	switch {
	case to == v1alpha1.HostArchived:
		a := h.Spec.Archive
		if !a.ArchivedAt.IsZero() {
			at = a.ArchivedAt
		}
		v1alpha1.AppendHistory(h, v1alpha1.HistoryEntry{
			Time: at, Type: v1alpha1.HistoryArchived,
			By: truncate(a.ArchivedBy, maxHistoryBy), Message: a.Reason,
		})
	case from == v1alpha1.HostArchived:
		v1alpha1.AppendHistory(h, v1alpha1.HistoryEntry{Time: at, Type: v1alpha1.HistoryRestored, Phase: to})
	case to == v1alpha1.HostMissing, from == v1alpha1.HostMissing:
	default:
		// a server that answers now and then would fill the history
		if e := (v1alpha1.HistoryEntry{Time: at, Type: v1alpha1.HistoryPhase, Phase: to}); !repeatsWaiting(h, e) {
			v1alpha1.AppendHistory(h, e)
		}
	}
	return phaseChange{from: from, to: to}
}

// seedHistory starts the history of a host that has none, as of an
// upgrade from a meshi that kept none: Discovered at firstSeen and, for a
// host whose server is missing, Missing when the listing lost it. A
// Discovered entry missing from a history that is not full yet (the host
// controller wrote first) goes in front.
func seedHistory(h *v1alpha1.MeshiHost) {
	hist := h.Status.History
	first := h.Status.FirstSeen
	if first == nil || first.IsZero() || len(hist) >= v1alpha1.MaxHistory ||
		slices.ContainsFunc(hist, func(e v1alpha1.HistoryEntry) bool { return e.Type == v1alpha1.HistoryDiscovered }) {
		return
	}
	seed := []v1alpha1.HistoryEntry{{Time: *first, Type: v1alpha1.HistoryDiscovered}}
	if c := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionListed); len(hist) == 0 && c != nil && c.Status == metav1.ConditionFalse {
		seed = append(seed, v1alpha1.HistoryEntry{Time: c.LastTransitionTime, Type: v1alpha1.HistoryMissing})
	}
	h.Status.History = append(seed, hist...)
}

// recordOperation adds the history entry of an operation that ended,
// unless the history leaves it out (operationEntry) or it repeats the
// newest entry: a failure of an operation meshi asked for itself right
// after the same failure (a server that never lets meshi in would
// otherwise fill the history within days). Any other entry in between
// ends such a run. It says whether it added the entry: the operation's
// audit event is recorded exactly then.
func recordOperation(h *v1alpha1.MeshiHost, opReq *v1alpha1.OperationRequest, state v1alpha1.OperationState, msg string, now time.Time) bool {
	e, ok := operationEntry(opReq, state, msg, now)
	if !ok || repeatsAutomaticFailure(h.Status.History, e) {
		return false
	}
	if op := h.Status.LastOperation; op != nil && op.ID == opReq.ID {
		e.StartedAt = op.StartedAt.DeepCopy()
	}
	v1alpha1.AppendHistory(h, e)
	return true
}

// repeatsAutomaticFailure says whether e, an operation entry, is a
// failure of an operation meshi asked for itself whose history ends with
// a failure of the same action, asked by meshi too.
func repeatsAutomaticFailure(hist []v1alpha1.HistoryEntry, e v1alpha1.HistoryEntry) bool {
	if len(hist) == 0 || !automaticFailure(e) {
		return false
	}
	last := hist[len(hist)-1]
	return last.Type == v1alpha1.HistoryOperation && automaticFailure(last) && last.Action == e.Action
}

// automaticFailure says whether e is the failure of an operation meshi
// asked for itself, whatever its action (refresh, inspect and acquire
// today, and each try of a give-back, whoever ordered that).
func automaticFailure(e v1alpha1.HistoryEntry) bool {
	return (e.By == RequestedBy || e.Action == v1alpha1.ActionGiveBack) && e.State == string(v1alpha1.OperationFailed)
}

// operationEntry is the history entry of an operation that ended; false
// for the operations the history leaves out: meshi's own successful
// refreshes and inspections, which would crowd out the rest, and its own
// acquires that found they were no longer due (skipped).
func operationEntry(opReq *v1alpha1.OperationRequest, state v1alpha1.OperationState, msg string, now time.Time) (v1alpha1.HistoryEntry, bool) {
	if opReq.RequestedBy == RequestedBy && state == v1alpha1.OperationSucceeded {
		switch opReq.Action {
		case v1alpha1.ActionRefresh, v1alpha1.ActionInspect:
			return v1alpha1.HistoryEntry{}, false
		case v1alpha1.ActionAcquire:
			if strings.HasPrefix(msg, skipped) {
				return v1alpha1.HistoryEntry{}, false
			}
		}
	}
	return v1alpha1.HistoryEntry{
		Time:        metav1.NewTime(now),
		Type:        v1alpha1.HistoryOperation,
		Action:      truncate(opReq.Action, maxHistoryAction),
		State:       string(state),
		OperationID: truncate(opReq.ID, maxHistoryOperation),
		By:          truncate(opReq.RequestedBy, maxHistoryBy),
		Message:     truncate(msg, maxHistoryMessage),
	}, true
}

// recordPhaseEvent records the Archived or Restored event of a change, and what it
// says of a new server.
func recordPhaseEvent(rec events.EventRecorder, h *v1alpha1.MeshiHost, c phaseChange) {
	switch {
	case c.came:
		recordEvent(rec, h, nil, corev1.EventTypeNormal, EventNewServer, "Sync", "%s", newCameText)
	case c.left != "":
		recordEvent(rec, h, nil, corev1.EventTypeNormal, EventNewServerLeft, "Sync", "%s%s", newLeftText, c.left)
	}
	switch {
	case c.archived():
		by, reason := "someone", ""
		if a := h.Spec.Archive; a != nil {
			if a.ArchivedBy != "" {
				by = a.ArchivedBy
			}
			if a.Reason != "" {
				reason = ": " + a.Reason
			}
		}
		recordEvent(rec, h, nil, corev1.EventTypeNormal, EventArchived, "Archive", "archived by %s%s", by, reason)
	case c.restored():
		recordEvent(rec, h, nil, corev1.EventTypeNormal, EventRestored, "Archive", "restored from the archive; the phase is %s", c.to)
	}
}

// isArchived says whether a host is archived.
func isArchived(h *v1alpha1.MeshiHost) bool { return h.Spec.Archive != nil }

// accountOwned says whether a host has an owner reference to a
// MeshiAccount.
func accountOwned(h *v1alpha1.MeshiHost) bool {
	return slices.ContainsFunc(h.OwnerReferences, isAccountOwner)
}

func isAccountOwner(ref metav1.OwnerReference) bool { return v1alpha1.IsAccountOwner(ref) }
