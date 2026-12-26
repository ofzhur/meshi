// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of what the dialog "Make ready for an install" needs of the API
// besides the decision and the operation.

// TestPlanSaysNothingToLose: a plan says whether everything on the disks may go
// with it, and the same decision says so once it is saved: a server that does not
// shut down is reset then, without the parameter hard.
func TestPlanSaysNothingToLose(t *testing.T) {
	installed := func(h *v1alpha1.MeshiHost) {
		h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "fedcba9876543210", Profile: "ubuntu-24.04", State: v1alpha1.InstallSucceeded, StartedAt: mtime(t0.Add(-time.Minute))}}
	}
	for _, tt := range []struct {
		name string
		look string // the recording of the look; "" without one
		mods []func(*v1alpha1.MeshiHost)
		wish map[string]any
		want bool
	}{
		{name: "what a look found", look: inspecttest.DisksData, wish: eraseAll, want: true},
		{name: "what a look from before an install found", look: inspecttest.DisksData, mods: []func(*v1alpha1.MeshiHost){installed}, wish: eraseAll},
		{name: "without a look, whatever is on it", wish: map[string]any{"way": "erase", "allow": "anything"}, want: true},
		{name: "without a look, an old system", wish: map[string]any{"way": "erase", "allow": "ifOldSystem"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := robotHost("2345678", tt.mods...)
			h.UID = "uid-default-" + hostName
			e := newEnv(t, robotAccount(), h)
			if tt.look != "" {
				looked, kept := decisionHost(t, tt.look, tt.mods...)
				e = newEnv(t, robotAccount(), looked, kept)
			}
			p := e.plan(tt.wish)
			if p.Hash == "" || p.NothingToLose != tt.want {
				t.Fatalf("the plan says %t, want %t: %+v", p.NothingToLose, tt.want, p)
			}
			rec := e.admin(http.MethodPut, decisionPath, saveBody(tt.wish, p, map[string]any{"confirm": hostName}))
			expectStatus(t, rec, http.StatusOK)
			if got := decode[HostDisks](t, rec); got.NothingToLose != tt.want {
				t.Errorf("the decision says %t, want %t", got.NothingToLose, tt.want)
			}
		})
	}
	e := newEnv(t, robotAccount(), robotHost("2345678"))
	if p := e.plan(eraseAll); p.Hash != "" || p.NothingToLose {
		t.Errorf("a plan that is no decision: %+v", p)
	}
}

// TestWithdrawOnlyWhatWaits: with waiting=true a move that waits for its turn
// goes, and one that has begun meanwhile goes on; without it, both end.
func TestWithdrawOnlyWhatWaits(t *testing.T) {
	waits := asksToWait(v1alpha1.ThenWait, t0)
	// the host controller writes it once it asked for the move's turn
	says := func(h *v1alpha1.MeshiHost) {
		waits(h)
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: stepsID, Action: v1alpha1.ActionAcquireRescue, State: v1alpha1.OperationPending,
			Message: "it is the next move of the account: meshi moves at most 3 servers of an account at a time"}
	}
	began := func(h *v1alpha1.MeshiHost) {
		waits(h)
		running(v1alpha1.ActionAcquireRescue, v1alpha1.StepCheck)(h)
	}
	for _, tt := range []struct {
		name   string
		mod    func(*v1alpha1.MeshiHost)
		query  string
		status int
		text   string
	}{
		{"it waits", waits, "?waiting=true", http.StatusAccepted, ""},
		{"it waits, and says for what", says, "?waiting=true", http.StatusAccepted, ""},
		{"it began", began, "?waiting=true", http.StatusConflict, "meshihost default/robot-main-1: acquire-rescue has begun, and goes on"},
		{"it began, and is cancelled", began, "", http.StatusAccepted, ""},
		{"no such answer", waits, "?waiting=yes", http.StatusUnprocessableEntity, `waiting: "yes" is not true`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, robotAccount(rescueKey), robotHost("1", tt.mod))
			rec := e.admin(http.MethodDelete, cancelPath(stepsID)+tt.query, nil)
			_, there := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			if tt.status == http.StatusAccepted {
				expectStatus(t, rec, tt.status)
			} else {
				code := CodeConflict
				if tt.status == http.StatusUnprocessableEntity {
					code = CodeInvalid
				}
				expectError(t, rec, tt.status, code, tt.text)
			}
			if there != (tt.status != http.StatusAccepted) {
				t.Errorf("the request is still there: %t", there)
			}
		})
	}
}

// TestHostsWhoseMoveFailed: the filter rescue finds them by MoveFailed, in every
// account, and each host says why.
func TestHostsWhoseMoveFailed(t *testing.T) {
	const why = "shut-down of acquire-rescue failed: worker-1 was asked to shut down, and still ran 15 minutes later"
	failed := func(h *v1alpha1.MeshiHost) {
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: stepsID, Action: v1alpha1.ActionAcquireRescue, State: v1alpha1.OperationFailed,
			Message: why, StartedAt: mtime(t0), FinishedAt: mtime(t0.Add(time.Hour))}
	}
	again := func(h *v1alpha1.MeshiHost) {
		failed(h)
		h.Status.LastOperation.ID = "0123456789abcdef"
		asksToWait(v1alpha1.ThenWait, t0.Add(2*time.Hour))(h)
	}
	e := newEnv(t, robotAccount(rescueKey, rescueSetting(true, `{"required":true}`)), cloudAccount(ns, "cloud-main"),
		robotHost("1", failed, inRescue), robotHost("2", inRescue), robotHost("3", again, inRescue), cloudHost(ns, "cloud-main", "21", failed))
	for query, want := range map[string]string{
		"rescue=MoveFailed":          "cloud-main-21 robot-main-1",
		"rescue=MoveFailed,Moving":   "cloud-main-21 robot-main-1 robot-main-3",
		"rescue=NotThere":            "robot-main-1 robot-main-2",
		"rescue=MoveFailed&power=on": "robot-main-1",
	} {
		rec := e.admin(http.MethodGet, "/api/v1/hosts?"+query, nil)
		expectStatus(t, rec, http.StatusOK)
		var got []string
		for _, h := range decode[HostList](t, rec).Items {
			got = append(got, h.Name)
			if says := h.MoveFailed; (says == why) != (h.Name == "robot-main-1" || h.Name == "cloud-main-21") {
				t.Errorf("%s says %q", h.Name, says)
			}
		}
		slices.Sort(got)
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
}
