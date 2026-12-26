// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestMoveFailed: a host says why its last move to the rescue system did not go
// through as long as that is what is to be said of its server, also after other
// operations.
func TestMoveFailed(t *testing.T) {
	now := metav1.Now()
	const why = "enter-rescue of acquire-rescue failed: the ISP refused it; cleanup: done"
	ended := func(action string, state OperationState, began bool, message string) HistoryEntry {
		e := HistoryEntry{Time: now, Type: HistoryOperation, Action: action, State: string(state), Message: message}
		if began {
			e.StartedAt = &now
		}
		return e
	}
	failed := ended(ActionAcquireRescue, OperationFailed, true, why)
	last := func(e HistoryEntry) *OperationStatus {
		return &OperationStatus{ID: "m1", Action: e.Action, State: OperationState(e.State), Message: e.Message, StartedAt: e.StartedAt, FinishedAt: &now}
	}
	for _, tt := range []struct {
		name    string
		last    *OperationStatus
		history []HistoryEntry
		do      func(*MeshiHost)
		want    string
	}{
		{name: "nobody moved it"},
		{name: "it failed", last: last(failed), want: why},
		{name: "it failed, and somebody refreshed the host and looked at it", last: last(ended(ActionInspect, OperationSucceeded, true, "")),
			history: []HistoryEntry{failed, ended(ActionRefresh, OperationSucceeded, true, ""), ended(ActionInspect, OperationSucceeded, true, "")}, want: why},
		{name: "it failed, and an install after it as well", last: last(ended(ActionInstall, OperationFailed, true, "")), history: []HistoryEntry{failed}, want: why},
		{name: "it failed, and a system was installed since", last: last(ended(ActionRefresh, OperationSucceeded, true, "")),
			history: []HistoryEntry{failed, ended(ActionInstall, OperationSucceeded, true, "")}},
		{name: "it failed, and the next one went through", last: last(ended(ActionAcquireRescue, OperationSucceeded, true, "")), history: []HistoryEntry{failed}},
		{name: "it failed, and the next one was withdrawn while it waited", last: last(ended(ActionAcquireRescue, OperationFailed, false, "cancelled: the request was removed before the operation ran")),
			history: []HistoryEntry{failed}, want: why},
		{name: "somebody cancelled it", last: last(ended(ActionAcquireRescue, OperationFailed, true, "cancelled: the request was removed while acquire-rescue ran; cleanup: done")),
			history: []HistoryEntry{failed}},
		{name: "it failed, and is asked for again", last: last(failed), do: func(h *MeshiHost) {
			h.Annotations = map[string]string{AnnotationOperation: moveRequest("m2", ThenBack)}
		}},
		{name: "it failed, and runs again", history: []HistoryEntry{failed}, do: func(h *MeshiHost) {
			h.Status.LastOperation = &OperationStatus{ID: "m2", Action: ActionAcquireRescue, State: OperationRunning, Step: StepShutDown, StartedAt: &now, Params: map[string]string{ParamThen: ThenBack}}
		}},
		{name: "it failed, and the server waits there still", last: last(failed), do: func(h *MeshiHost) {
			h.Status.Waiting = &HostWaiting{State: WaitingReady, Message: "ready in the rescue system"}
		}},
		{name: "it failed, and the host is Missing", last: last(failed), do: func(h *MeshiHost) {
			h.Status.Conditions = []metav1.Condition{{Type: ConditionListed, Status: metav1.ConditionFalse}}
		}},
		{name: "it failed, and the host is archived", last: last(failed), do: func(h *MeshiHost) { h.Spec.Archive = &HostArchive{ArchivedAt: now} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &MeshiHost{Status: MeshiHostStatus{DetailsUpdated: &now, Addresses: HostAddresses{IPv4: "192.0.2.11"}, LastOperation: tt.last, History: tt.history}}
			if tt.do != nil {
				tt.do(h)
			}
			if got := MoveFailed(h); got != tt.want {
				t.Errorf("%q, want %q", got, tt.want)
			}
		})
	}
}
