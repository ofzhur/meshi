// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// asksItself has meshi have asked for the move back of a server that restarted
// while it waited in the rescue system, once before within the last day.
func asksItself(h *v1alpha1.MeshiHost) {
	waitsInRescue(v1alpha1.WaitingNotThere, "it restarted: its own system runs again", "")(h)
	h.Status.Waiting.Returns = []metav1.Time{metav1.NewTime(t0.Add(-time.Hour))}
	req := v1alpha1.OperationRequest{
		ID: stepsID, Action: v1alpha1.ActionAcquireRescue, RequestedBy: v1alpha1.RequestedByMeshi, Reason: v1alpha1.ReasonRestarted, RequestedAt: t0,
		Params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait},
	}
	h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
}

// takenUp has the host controller have seen the request, which waits.
func takenUp(h *v1alpha1.MeshiHost) {
	h.Status.LastOperation = &v1alpha1.OperationStatus{
		ID: stepsID, Action: v1alpha1.ActionAcquireRescue, State: v1alpha1.OperationPending, RequestedBy: v1alpha1.RequestedByMeshi, Reason: v1alpha1.ReasonRestarted,
		Message: "it is the next move of the account", Params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait},
	}
}

// TestReturnStandsInNobodysWay: while a move back that meshi asked for by itself
// waits, whoever asks for a move, a power action, an install or a hold takes its
// place, and a decision about the disks, a login and an archive go through. What
// leaves the server where it is waits, and says for what. Once the move runs it is
// an operation like any other.
func TestReturnStandsInNobodysWay(t *testing.T) {
	const host = "/api/v1/hosts/default/robot-main-1"
	const back = "robot-main-1 restarted while it waited in the rescue system, and meshi moves it back there: cancel that, or wait for it (an acquire-rescue request (id " + stepsID + "))"
	runs := func(h *v1alpha1.MeshiHost) {
		takenUp(h)
		h.Status.LastOperation.State, h.Status.LastOperation.Step, h.Status.LastOperation.StartedAt = v1alpha1.OperationRunning, v1alpha1.StepShutDown, mtime(t0)
	}
	for _, tt := range []struct {
		action string
		body   string
		// taken says that the action takes the place of meshi's.
		taken bool
	}{
		{v1alpha1.ActionAcquireRescue, `{"action":"acquire-rescue","confirm":"robot-main-1","params":{"then":"wait"}}`, true},
		{v1alpha1.ActionReboot, `{"action":"reboot"}`, true},
		{v1alpha1.ActionReset, `{"action":"reset"}`, true},
		{v1alpha1.ActionPowerOff, `{"action":"power-off"}`, true},
		{v1alpha1.ActionPowerOffHard, `{"action":"power-off-hard"}`, true},
		{v1alpha1.ActionPowerOn, `{"action":"power-on"}`, true},
		{v1alpha1.ActionHold, `{"action":"hold","params":{"note":"runs the old shop"}}`, true},
		{v1alpha1.ActionRefresh, `{"action":"refresh"}`, false},
		{v1alpha1.ActionInspect, `{"action":"inspect"}`, false},
		{v1alpha1.ActionAcquire, `{"action":"acquire"}`, false},
		{v1alpha1.ActionAccept, `{"action":"accept","params":{"note":"known"}}`, false},
		{v1alpha1.ActionSetRDNS, `{"action":"set-rdns","params":{"ip":"192.0.2.11","name":"node-1.example.com"}}`, false},
	} {
		for state, is := range map[string]func(*v1alpha1.MeshiHost){"asked for": func(*v1alpha1.MeshiHost) {}, "waits": takenUp, "runs": runs} {
			e := newEnv(t, robotAccount(rescueKey, rescueSetting(true, `{"required":true}`)), robotHost("1", asksItself, is))
			before := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]
			rec := e.admin(http.MethodPost, host+"/actions", json.RawMessage(tt.body))
			after, err := v1alpha1.ParseOperationRequest(e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation])
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.taken && state != "runs":
				if rec.Code != http.StatusAccepted || after.Action != tt.action || after.RequestedBy == v1alpha1.RequestedByMeshi || after.Reason != "" {
					t.Errorf("%s, and meshi's %s: %d %s; the request %+v", tt.action, state, rec.Code, rec.Body, after)
				}
				continue
			case state == "runs" && tt.action == v1alpha1.ActionHold:
				expectError(t, rec, http.StatusConflict, CodeConflict, "cancel it or wait for it (acquire-rescue, asked for by meshi)")
			case state == "runs":
				expectError(t, rec, http.StatusConflict, CodeConflict, "that is not done yet; wait for it")
			default:
				expectError(t, rec, http.StatusConflict, CodeConflict, back)
			}
			if after.String() != before {
				t.Errorf("%s, and meshi's %s: a refused action left the request %+v", tt.action, state, after)
			}
		}
	}

	e := newEnv(t, robotAccount(rescueKey, rescueSetting(true, `{"required":true}`)), robotHost("1", asksItself, takenUp))
	h := e.getHost(ns, "robot-main-1")
	if busy := underWay(h); busy != "" {
		t.Errorf("under way: %q", busy)
	}
	if err := e.srv.checkDecisionHost(h); err != nil {
		t.Errorf("a decision about the disks: %v", err)
	}
	if err := checkLoginIdle(h); err != nil {
		t.Errorf("a login: %v", err)
	}
	// it says whose move it is, why, and when it did so before
	d := decode[HostDetail](t, e.admin(http.MethodGet, host, nil))
	if op := d.LastOperation; op == nil || op.RequestedBy != "meshi" || op.Reason != "restarted" {
		t.Errorf("the operation %+v", op)
	}
	if r := d.Rescue; r == nil || r.State != v1alpha1.InRescueMoving || r.By != "meshi" || !slices.Equal(r.Returns, []time.Time{t0.Add(-time.Hour)}) || r.Before == nil || *r.Before != 0 {
		t.Errorf("rescue %+v", r)
	}
	expectStatus(t, e.admin(http.MethodPost, host+"/archive", map[string]any{"reason": "returned"}), http.StatusOK)

	// and it can be cancelled like any other
	e = newEnv(t, robotAccount(rescueKey, rescueSetting(true, `{"required":true}`)), robotHost("1", asksItself, takenUp))
	expectStatus(t, e.admin(http.MethodDelete, host+"/actions/"+stepsID, nil), http.StatusAccepted)
	if v, ok := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]; ok {
		t.Errorf("the request is still there: %s", v)
	}
}

// TestReturnUndecided: a host says that nobody has decided yet whether meshi moves its
// server back, as long as the loop looks at the server for that, and whether meshi knows
// the server's own system.
func TestReturnUndecided(t *testing.T) {
	required := rescueSetting(true, `{"required":true}`)
	for name, tt := range map[string]struct {
		is        func(*v1alpha1.MeshiHost)
		undecided bool
	}{
		"it restarted a minute ago": {func(*v1alpha1.MeshiHost) {}, true},
		"it restarted 3 hours ago":  {func(h *v1alpha1.MeshiHost) { h.Status.Waiting.Since = *mtime(time.Now().Add(-3 * time.Hour)) }, false},
		"meshi said why it does not": {func(h *v1alpha1.MeshiHost) {
			h.Status.Waiting.Message += "; meshi does not move it back: its host was in maintenance"
		}, false},
		"somebody asked for that": {func(h *v1alpha1.MeshiHost) { h.Status.Waiting.By = "user:anna" }, false},
		"another system runs": {func(h *v1alpha1.MeshiHost) {
			h.Status.Waiting.Message = "it runs a system that meshi did not see before"
		}, false},
		"it waits": {func(h *v1alpha1.MeshiHost) { h.Status.Waiting.State = v1alpha1.WaitingReady }, false},
		"the move is asked for": {func(h *v1alpha1.MeshiHost) {
			since := h.Status.Waiting.Since
			asksItself(h)
			h.Status.Waiting.Since = since
		}, false},
		"the account does not require it": {func(h *v1alpha1.MeshiHost) {
			meta.RemoveStatusCondition(&h.Status.Conditions, v1alpha1.ConditionInRescue)
		}, false},
		"its host is archived": {func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{Reason: "returned"} }, false},
	} {
		h := robotHost("1", waitsInRescue(v1alpha1.WaitingNotThere, v1alpha1.OwnRunsText, ""), func(h *v1alpha1.MeshiHost) {
			h.Status.Waiting.Since = *mtime(time.Now().Add(-time.Minute))
			meta.SetStatusCondition(&h.Status.Conditions, metav1.Condition{Type: v1alpha1.ConditionInRescue, Status: metav1.ConditionFalse, Reason: v1alpha1.InRescueNotThere, Message: v1alpha1.OwnRunsText})
		}, tt.is)
		for _, known := range []bool{true, false} {
			if !known {
				h.Status.Waiting.OwnKeys = nil
			}
			r := decode[HostDetail](t, newEnv(t, robotAccount(rescueKey, required), h.DeepCopy()).admin(http.MethodGet, "/api/v1/hosts/default/robot-main-1", nil)).Rescue
			if r == nil || r.Undecided != tt.undecided || r.OwnSystemKnown != known {
				t.Errorf("%s: rescue %+v, want undecided %t, and its own system known %t", name, r, tt.undecided, known)
			}
		}
	}
}

// TestReturnsInTheUI: the UI says "1 of 3 today" by the numbers of the controller, and
// knows what the controller says of a server that restarted.
func TestReturnsInTheUI(t *testing.T) {
	b, err := os.ReadFile("../../ui/src/lib/returns.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("export const MAX_RETURNS = %d;", v1alpha1.MaxReturns),
		fmt.Sprintf("export const RETURNS_WITHIN_HOURS = %d;", int(v1alpha1.ReturnsWithin/time.Hour)),
		fmt.Sprintf("const OWN_RUNS = '%s';", v1alpha1.OwnRunsText),
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("ui/src/lib/returns.ts does not say %q", want)
		}
	}
}
