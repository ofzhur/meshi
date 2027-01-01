// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// ordered has the host of a cluster ordered back, before the host controller saw that.
func ordered(h *v1alpha1.MeshiHost) {
	ofCluster(h)
	h.Finalizers = []string{v1alpha1.FinalizerClaimed}
	h.Spec.GiveBack = &v1alpha1.HostGiveBack{Disks: v1alpha1.GiveBackErase, By: "anna", Provisioned: true}
}

// erasesNow has its disks being erased.
func erasesNow(h *v1alpha1.MeshiHost) {
	ordered(h)
	h.Status.GiveBack = &v1alpha1.HostGiveBackStatus{
		Consumer: v1alpha1.HostConsumer{Namespace: "clusters", Name: "first-abc", UID: "1234"}, State: v1alpha1.GiveBackErasing, StoppedAt: mtime(t0), Done: 31, Total: 100,
	}
	request(v1alpha1.ActionGiveBack)(h)
	running(v1alpha1.ActionGiveBack, v1alpha1.StepErase)(h)
}

// failedOnce has the last try failed, and nothing running.
func failedOnce(h *v1alpha1.MeshiHost) {
	erasesNow(h)
	delete(h.Annotations, v1alpha1.AnnotationOperation)
	h.Status.LastOperation.State, h.Status.LastOperation.Message = v1alpha1.OperationFailed, "erase of give-back failed: a write failed"
	st := h.Status.GiveBack
	st.State, st.Tries, st.NextAt, st.Message = v1alpha1.GiveBackWaiting, 1, mtime(t0.Add(5*time.Minute)), "a write failed"
}

// TestGiveBackRefuses: from the order to give it back on, a claimed host refuses what
// would start the cluster's system again and what claimed hosts never take, with force
// too, and everything while meshi works on it. The answer says how far that is. Nothing
// is written to the host.
func TestGiveBackRefuses(t *testing.T) {
	far := map[string]string{
		"ordered":  "it is about to begin",
		"it runs":  "its disks are being erased, 31 %",
		"it waits": "the last try failed, and the next one is at " + t0.Add(5*time.Minute).UTC().Format("15:04 MST") + ": a write failed",
	}
	states := map[string]func(*v1alpha1.MeshiHost){"ordered": ordered, "it runs": erasesNow, "it waits": failedOnce}
	refused := func(t *testing.T, mod func(*v1alpha1.MeshiHost), method, path string, body map[string]any, says ...string) {
		t.Helper()
		h, kept := decisionHost(t, inspecttest.DisksEmpty, mod)
		e := newEnv(t, h, kept, robotAccount(withKey))
		rec := e.admin(method, path, body)
		expectStatus(t, rec, http.StatusConflict)
		msg := decode[errorBody](t, rec).Error.Message
		for _, part := range says {
			if !strings.Contains(msg, part) {
				t.Errorf("the message is %q, want in it %q", msg, part)
			}
		}
		if got := e.getHost(ns, hostName); !equality.Semantic.DeepEqual(got.Spec, h.Spec) || got.Annotations[v1alpha1.AnnotationOperation] != h.Annotations[v1alpha1.AnnotationOperation] {
			t.Errorf("it changed the host: %+v, %v", got.Spec, got.Annotations)
		}
	}
	hostPath := "/api/v1/hosts/" + ns + "/" + hostName
	for state, mod := range states {
		for what, body := range map[string]map[string]any{
			"power-on": {"action": "power-on"}, "reboot": {"action": "reboot"}, "reset": {"action": "reset"},
		} {
			for _, force := range []bool{false, true} {
				t.Run(state+", "+what+map[bool]string{true: ", with force"}[force], func(t *testing.T) {
					body := map[string]any{"action": body["action"], "force": force}
					refused(t, mod, http.MethodPost, actionsPath, body, "is being given back, and "+what+" would start the cluster's system on it again: ", far[state])
				})
			}
		}
		for what, body := range map[string]map[string]any{
			"install": installBody("", nil), "acquire-rescue": {"action": "acquire-rescue", "confirm": hostName}, "release": {"action": "release"}, "hold": {"action": "hold"},
		} {
			t.Run(state+", "+what, func(t *testing.T) {
				refused(t, mod, http.MethodPost, actionsPath, body, "is claimed by meshimachine clusters/first-abc", far[state])
			})
		}
		t.Run(state+", archive", func(t *testing.T) {
			refused(t, mod, http.MethodPost, hostPath+"/archive", map[string]any{}, "a claimed host cannot be archived; it is being given back: ", far[state])
		})
		t.Run(state+", delete", func(t *testing.T) {
			refused(t, mod, http.MethodDelete, hostPath, nil, "it cannot be deleted while claimed; it is being given back: ", far[state])
		})
		t.Run(state+", its account", func(t *testing.T) {
			refused(t, mod, http.MethodDelete, "/api/v1/accounts/"+ns+"/robot-main", nil, "cannot be deleted while one of its hosts is claimed; it is being given back: ", far[state])
		})
		t.Run(state+", a decision about the disks", func(t *testing.T) {
			refused(t, mod, http.MethodPut, disksPath+"/decision", map[string]any{"way": "erase", "hash": "x"}, "what is on it is the cluster's; it is being given back: ", far[state])
		})
	}
	for what, body := range map[string]map[string]any{"refresh": {"action": "refresh"}, "power-off": {"action": "power-off", "force": true}} {
		t.Run("it runs, "+what, func(t *testing.T) {
			refused(t, erasesNow, http.MethodPost, actionsPath, body, "is being given back, and takes no other operation while meshi works on it: ", far["it runs"])
		})
		t.Run("it waits, "+what, func(t *testing.T) {
			e := newEnv(t, robotHost("2345678", failedOnce), robotAccount(withKey))
			expectStatus(t, e.admin(http.MethodPost, actionsPath, body), http.StatusAccepted)
		})
	}
	t.Run("it waits, power-off without force", func(t *testing.T) {
		refused(t, failedOnce, http.MethodPost, actionsPath, map[string]any{"action": "power-off"}, "power-off needs force")
	})
}

// TestGiveBackIsMeshisOwn: nobody asks the API for a give-back, on whatever host, and
// nobody cancels one, whoever ordered it.
func TestGiveBackIsMeshisOwn(t *testing.T) {
	for state, mods := range map[string][]func(*v1alpha1.MeshiHost){"free": nil, "claimed": {ofCluster}, "ordered": {ordered}} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t, robotHost("1", mods...), robotAccount())
			for _, force := range []bool{false, true} {
				expectError(t, e.admin(http.MethodPost, actionsOf(stepsHost), map[string]any{"action": "give-back", "force": force}), http.StatusUnprocessableEntity, CodeInvalid,
					"action: nobody asks for give-back but meshi itself")
			}
			if v, ok := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]; ok {
				t.Errorf("a refused action left the request %s", v)
			}
		})
	}
	if slices.Contains(askedActions(), v1alpha1.ActionGiveBack) || len(askedActions()) != len(v1alpha1.Actions)-1 {
		t.Errorf("the API takes the actions %q", askedActions())
	}
	requestedOnly := func(h *v1alpha1.MeshiHost) { ordered(h); request(v1alpha1.ActionGiveBack)(h) }
	cleans := func(h *v1alpha1.MeshiHost) {
		erasesNow(h)
		delete(h.Annotations, v1alpha1.AnnotationOperation)
		h.Status.LastOperation.Cleanup = &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupFailed, Message: "erase of give-back failed: a write failed", StartedAt: mtime(t0), Steps: []string{v1alpha1.StepSwitchOff}}
	}
	for state, mod := range map[string]func(*v1alpha1.MeshiHost){"requested": requestedOnly, "it runs": erasesNow, "it cleans up": cleans} {
		t.Run("cancelling, "+state, func(t *testing.T) {
			ts := newTestSessions()
			ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
			ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("1", mod))
			before := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			expectError(t, e.as("s-alice", http.MethodDelete, cancelPath(stepsID), nil), http.StatusForbidden, CodeForbidden)
			expectError(t, e.as("s-root", http.MethodDelete, cancelPath(stepsID), nil), http.StatusConflict, CodeConflict,
				"cannot be cancelled, as a part of its disks may be erased already; to end one that does not get through, set spec.giveBack.giveUp (docs/hosts.md)")
			if after := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]; after != before {
				t.Errorf("the request was %q, and is %q", before, after)
			}
		})
	}
}

// TestGiveBackAnswers: the details of a host say how it is given back, also once that
// ended.
func TestGiveBackAnswers(t *testing.T) {
	ended := func(h *v1alpha1.MeshiHost) {
		h.Status.GiveBack = &v1alpha1.HostGiveBackStatus{
			Consumer: v1alpha1.HostConsumer{Namespace: "clusters", Name: "first-abc"}, State: v1alpha1.GiveBackEnded, StoppedAt: mtime(t0), Tries: 2, Done: 100, Total: 100,
			Message: "the claim of clusters/first-abc ended: its disks were erased, and read back empty",
		}
	}
	for name, tc := range map[string]struct {
		mod  func(*v1alpha1.MeshiHost)
		want *HostGiveBack
	}{
		"nobody ordered it": {ofCluster, nil},
		"it runs":           {erasesNow, &HostGiveBack{State: "Erasing", StoppedAt: timePtr(mtime(t0)), Done: 31, Total: 100}},
		"it waits": {failedOnce, &HostGiveBack{
			State: "Waiting", StoppedAt: timePtr(mtime(t0)), Tries: 1, NextAt: timePtr(mtime(t0.Add(5 * time.Minute))), Done: 31, Total: 100, Message: "a write failed",
		}},
		"it ended": {ended, &HostGiveBack{
			State: "Ended", StoppedAt: timePtr(mtime(t0)), Tries: 2, Done: 100, Total: 100, Message: "the claim of clusters/first-abc ended: its disks were erased, and read back empty",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, robotAccount(), robotHost("1", tc.mod))
			rec := e.admin(http.MethodGet, hostOnePath, nil)
			expectStatus(t, rec, http.StatusOK)
			got := decode[HostDetail](t, rec).GiveBack
			if tc.want != nil {
				tc.want.Consumer = GiveBackConsumer{Namespace: "clusters", Name: "first-abc"}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("giveBack is %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestGivenBackHeld: a host that is held since it was given back says why, and is
// released as any other.
func TestGivenBackHeld(t *testing.T) {
	const note = "not erased: may hold the secrets of clusters/first-abc"
	e := newEnv(t, robotAccount(), robotHost("1", func(h *v1alpha1.MeshiHost) {
		h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldGivenBack, By: "anna", At: mtime(t0), Note: note}
		h.Status.Phase = v1alpha1.HostHeld
		h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: v1alpha1.ConditionDisksFree, Status: metav1.ConditionUnknown, Reason: v1alpha1.DisksFreeNotLooked, LastTransitionTime: *mtime(t0)})
	}))
	rec := e.admin(http.MethodGet, hostOnePath, nil)
	expectStatus(t, rec, http.StatusOK)
	if hold := decode[Host](t, rec).Hold; hold == nil || hold.Reason != "GivenBack" || hold.Note != note {
		t.Errorf("hold %+v", hold)
	}
	expectError(t, e.admin(http.MethodDelete, hostOnePath, nil), http.StatusConflict, CodeConflict, "was given back", "and is held: "+note+"; release it first")
	expectStatus(t, e.admin(http.MethodPost, actionsOf(stepsHost), map[string]any{"action": "release"}), http.StatusAccepted)
}
