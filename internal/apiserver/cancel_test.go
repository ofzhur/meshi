// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

const (
	stepsHost = "robot-main-1"
	stepsID   = "5555555555555555"
)

// withSteps gives refresh three steps (and a cleanup of one) in the
// API's table for the test, and perm as its own permission when set, so that
// a test need not follow the steps of a real action.
func withSteps(t *testing.T, perm authz.Permission) {
	t.Helper()
	orig := lookupAction
	t.Cleanup(func() { lookupAction = orig })
	lookupAction = func(action string) (v1alpha1.ActionInfo, bool) {
		info, ok := orig(action)
		if action == v1alpha1.ActionRefresh {
			info.Steps = []v1alpha1.ActionStep{{Name: "arm"}, {Name: "wait"}, {Name: "boot"}}
			info.CleanupSteps = []v1alpha1.ActionStep{{Name: "disarm"}}
			info.Deadline = time.Hour
			if perm != "" {
				info.Permission = string(perm)
			}
		}
		return info, ok
	}
}

// request puts a request of action with stepsID in the host's annotation.
func request(action string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		req := v1alpha1.OperationRequest{ID: stepsID, Action: action, RequestedBy: "user:alice", RequestedAt: t0}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	}
}

// running is stepsID's operation of action running at step ("" for one
// step).
func running(action, step string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Status.LastOperation = &v1alpha1.OperationStatus{
			ID: stepsID, Action: action, State: v1alpha1.OperationRunning, RequestedBy: "user:alice",
			RequestedAt: mtime(t0), StartedAt: mtime(t0), Step: step, Progress: "copied 3 of 9 parts",
		}
	}
}

// cleaningUpAfter is stepsID's operation of refresh cleaning up after a
// cancel: its request is gone.
func cleaningUpAfter(h *v1alpha1.MeshiHost) {
	running(v1alpha1.ActionRefresh, "disarm")(h)
	h.Status.LastOperation.Cleanup = &v1alpha1.OperationCleanup{
		Reason: v1alpha1.CleanupCancelled, Message: "cancelled: the request was removed while refresh ran",
		Steps: []string{"disarm"}, StartedAt: mtime(t0),
	}
}

func cancelPath(id string) string { return "/api/v1/hosts/default/" + stepsHost + "/actions/" + id }

func TestCancelOperation(t *testing.T) {
	withSteps(t, "")
	for _, tt := range []struct {
		name   string
		mods   []func(*v1alpha1.MeshiHost)
		id     string
		status int
		parts  []string
		want   *Operation // the answer's operation
		action string     // the audit's action; "" for none
	}{
		{"waiting request", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionReboot)}, stepsID, http.StatusAccepted, nil,
			&Operation{ID: stepsID, Action: "reboot", State: "Pending", RequestedBy: "user:alice", RequestedAt: &t0}, "reboot"},
		{"several steps under way", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionRefresh), running(v1alpha1.ActionRefresh, "wait")}, stepsID, http.StatusAccepted, nil,
			&Operation{ID: stepsID, Action: "refresh", State: "Running", RequestedBy: "user:alice", RequestedAt: &t0, StartedAt: &t0,
				Step: "wait", StepIndex: 2, StepCount: 3, Progress: "copied 3 of 9 parts"}, "refresh"},
		{"another id", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionReboot)}, "6666666666666666", http.StatusNotFound,
			[]string{"meshihost default/robot-main-1 has no operation request 6666666666666666"}, nil, ""},
		{"no request", nil, stepsID, http.StatusNotFound, []string{"has no operation request " + stepsID}, nil, ""},
		{"one step running", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionReboot), running(v1alpha1.ActionReboot, "")}, stepsID, http.StatusConflict,
			[]string{"reboot is running and runs to its end"}, nil, "reboot"},
		{"cleaning up", []func(*v1alpha1.MeshiHost){cleaningUpAfter}, stepsID, http.StatusConflict,
			[]string{"refresh (id " + stepsID + ") is cleaning up; its cleanup cannot be cancelled"}, nil, "refresh"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, robotAccount(), robotHost("1", tt.mods...))
			before := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			rec := e.admin(http.MethodDelete, cancelPath(tt.id), nil)
			after, annotated := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			if tt.status == http.StatusAccepted {
				expectStatus(t, rec, tt.status)
				got, _ := json.Marshal(decode[OperationAnswer](t, rec).Operation)
				want, _ := json.Marshal(tt.want)
				if string(got) != string(want) {
					t.Errorf("operation %s\nwant %s", got, want)
				}
				if annotated {
					t.Errorf("the request %s is still there", after)
				}
			} else {
				code := CodeConflict
				if tt.status == http.StatusNotFound {
					code = CodeNotFound
				}
				expectError(t, rec, tt.status, code, tt.parts...)
				if after != before {
					t.Errorf("the annotation %q became %q", before, after)
				}
			}
			writes := e.audit.Named(audit.APIWrite)
			if len(writes) != 1 {
				t.Fatalf("api.write events %+v, want one", writes)
			}
			d := writes[0].Details
			if action, ok := d["action"]; d["id"] != tt.id || action != tt.action || ok != (tt.action != "") {
				t.Errorf("details %v, want id %s and action %q", d, tt.id, tt.action)
			}
		})
	}
}

// TestCancelOwnPermission checks that a cancel needs what starting the
// action needed: hosts.operate, and the action's own permission (here
// hosts.delete), whoever asks: a user, a shared token, or anyone in auth
// mode none.
func TestCancelOwnPermission(t *testing.T) {
	withSteps(t, authz.HostsDelete)
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	for _, tt := range []struct {
		name       string
		cfg        envConfig
		session    string // a session, or else
		token      string // a token ("" for none)
		status     int
		permission string
	}{
		{"operator", envConfig{opts: withSessions(ts)}, "s-alice", "", http.StatusForbidden, string(authz.HostsDelete)},
		{"admin", envConfig{opts: withSessions(ts)}, "s-root", "", http.StatusAccepted, ""},
		{"viewer token", envConfig{}, "", viewerToken, http.StatusForbidden, string(authz.HostsOperate)},
		{"admin token", envConfig{}, "", adminToken, http.StatusAccepted, ""},
		{"auth mode none", envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone; o.TokensDir = "" }}, "", "", http.StatusAccepted, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, tt.cfg, robotAccount(), robotHost("1", request(v1alpha1.ActionRefresh), running(v1alpha1.ActionRefresh, "arm")))
			var rec *httptest.ResponseRecorder
			if tt.session != "" {
				rec = e.as(tt.session, http.MethodDelete, cancelPath(stepsID), nil)
			} else {
				rec = e.do(http.MethodDelete, cancelPath(stepsID), tt.token, nil)
			}
			_, annotated := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			if tt.status == http.StatusAccepted {
				expectStatus(t, rec, tt.status)
				if annotated {
					t.Error("the accepted cancel left the request")
				}
				return
			}
			expectError(t, rec, tt.status, CodeForbidden)
			if d := decode[errorBody](t, rec).Error; d.Permission != tt.permission {
				t.Errorf("permission %q, want %s", d.Permission, tt.permission)
			}
			if !annotated {
				t.Error("a refused cancel removed the request")
			}
		})
	}
}

// TestCancelForcedRequest: cancelling needs the action's own
// permission, not hosts.force, on a host that nobody claimed: an operator, who
// may not ask for a forced power action, may withdraw an admin's forced request.
func TestCancelForcedRequest(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	forced := func(h *v1alpha1.MeshiHost) {
		req := v1alpha1.OperationRequest{ID: stepsID, Action: v1alpha1.ActionPowerOffHard, RequestedBy: "token:admin", RequestedAt: t0, Force: true}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	}
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("1", forced))
	rec := e.as("s-alice", http.MethodDelete, cancelPath(stepsID), nil)
	expectStatus(t, rec, http.StatusAccepted)
	if _, annotated := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]; annotated {
		t.Error("the accepted cancel left the request")
	}
}

// TestCancelOnAClaimedHost: what runs on a claimed host is the cluster's, so
// cancelling any operation there needs hosts.force besides the action's own
// permission: a request that waits, one of several steps, one that is
// withdrawn only while it waits, and one whose host was claimed after the
// cancel read it. Whoever may not reads which permission it is; where there
// is nothing to cancel, that.
func TestCancelOnAClaimedHost(t *testing.T) {
	withSteps(t, "")
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	claim := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
	}
	lost := func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse }
	waits := []func(*v1alpha1.MeshiHost){claim, request(v1alpha1.ActionReboot)}
	runs := []func(*v1alpha1.MeshiHost){claim, request(v1alpha1.ActionRefresh), running(v1alpha1.ActionRefresh, "wait")}
	for _, tt := range []struct {
		name string
		mods []func(*v1alpha1.MeshiHost)
		// between is done to the host after the cancel read it.
		between       func(*v1alpha1.MeshiHost)
		session, path string
		status        int
	}{
		{"an operator, a request that waits", waits, nil, "s-alice", cancelPath(stepsID), http.StatusForbidden},
		{"an operator, only while it waits", waits, nil, "s-alice", cancelPath(stepsID) + "?waiting=true", http.StatusForbidden},
		{"an operator, several steps under way", runs, nil, "s-alice", cancelPath(stepsID), http.StatusForbidden},
		{"an operator, the provider lost the server", append([]func(*v1alpha1.MeshiHost){lost}, runs...), nil, "s-alice", cancelPath(stepsID), http.StatusForbidden},
		{"an operator, claimed meanwhile", waits[1:], claim, "s-alice", cancelPath(stepsID), http.StatusForbidden},
		{"an operator, nothing to cancel", waits, nil, "s-alice", cancelPath("6666666666666666"), http.StatusNotFound},
		{"an admin, a request that waits", waits, nil, "s-root", cancelPath(stepsID), http.StatusAccepted},
		{"an admin, several steps under way", runs, nil, "s-root", cancelPath(stepsID), http.StatusAccepted},
		{"an admin, claimed meanwhile", waits[1:], claim, "s-root", cancelPath(stepsID), http.StatusAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raced := tt.between == nil
			funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if !raced {
					raced = true
					fresh := &v1alpha1.MeshiHost{}
					if err := c.Get(ctx, client.ObjectKeyFromObject(obj), fresh); err != nil {
						return err
					}
					tt.between(fresh)
					if err := c.Update(ctx, fresh); err != nil {
						return err
					}
				}
				return c.Patch(ctx, obj, patch, opts...)
			}}
			e := newEnvWith(t, envConfig{opts: withSessions(ts), interceptors: &funcs}, robotAccount(), robotHost("1", tt.mods...))
			rec := e.as(tt.session, http.MethodDelete, tt.path, nil)
			_, annotated := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
			if !raced {
				t.Error("the host was not claimed meanwhile")
			}
			if annotated == (tt.status == http.StatusAccepted) {
				t.Errorf("answered %d, and the request is there: %v", rec.Code, annotated)
			}
			switch tt.status {
			case http.StatusAccepted:
				expectStatus(t, rec, tt.status)
			case http.StatusNotFound:
				expectError(t, rec, tt.status, CodeNotFound, "has no operation request")
			default:
				expectError(t, rec, tt.status, CodeForbidden)
				if d := decode[errorBody](t, rec).Error; d.Permission != string(authz.HostsForce) || d.Namespace != ns {
					t.Errorf("permission %q in %q, want %s", d.Permission, d.Namespace, authz.HostsForce)
				}
			}
		})
	}
}

// TestDeleteWhileStepsUnderWay checks that a host whose operation of
// several steps is under way or requested is not deleted, nor its
// account, even when the host is archived: the cleanup needs both.
func TestDeleteWhileStepsUnderWay(t *testing.T) {
	withSteps(t, "")
	const refusal = "meshihost default/robot-main-1 has refresh under way; cancel it (Cancel on the host page, or remove the meshi.zhurko.de/operation annotation) and wait for its cleanup, or wait for it to end"
	for _, tt := range []struct {
		name string
		mods []func(*v1alpha1.MeshiHost)
	}{
		{"requested", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionRefresh)}},
		{"under way", []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionRefresh), running(v1alpha1.ActionRefresh, "boot")}},
		{"cleaning up", []func(*v1alpha1.MeshiHost){cleaningUpAfter}},
		{"archived, cleaning up", []func(*v1alpha1.MeshiHost){archived("gone"), cleaningUpAfter}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, robotAccount(), robotHost("1", tt.mods...))
			expectError(t, e.admin(http.MethodDelete, "/api/v1/hosts/default/"+stepsHost, nil), http.StatusConflict, CodeConflict, refusal)
			expectError(t, e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil), http.StatusConflict, CodeConflict, refusal)
			e.getHost(ns, stepsHost)
			e.getAccount(ns, "robot-main")
		})
	}
	// An operation of one step, waiting or running, does not hold a delete
	// back, as before.
	e := newEnv(t, robotAccount(), robotHost("1", request(v1alpha1.ActionReboot), running(v1alpha1.ActionReboot, "")))
	expectStatus(t, e.admin(http.MethodDelete, "/api/v1/hosts/default/"+stepsHost, nil), http.StatusNoContent)
	// Nor does a finished one.
	e = newEnv(t, robotAccount(), robotHost("1", func(h *v1alpha1.MeshiHost) {
		cleaningUpAfter(h)
		h.Status.LastOperation.State = v1alpha1.OperationFailed
	}))
	expectStatus(t, e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil), http.StatusNoContent)
}

// TestRefusedWhileCleaningUp checks that a host cleaning up after a
// cancel takes no new request and is not archived, and that its
// lastOperation is the cleanup, not a request written with kubectl.
func TestRefusedWhileCleaningUp(t *testing.T) {
	withSteps(t, "")
	e := newEnv(t, robotAccount(), robotHost("1", cleaningUpAfter))
	const refusal = "meshihost default/robot-main-1 is cleaning up after refresh; wait for it"
	expectError(t, e.admin(http.MethodPost, "/api/v1/hosts/default/"+stepsHost+"/actions", map[string]any{"action": "power-off"}),
		http.StatusConflict, CodeConflict, refusal)
	expectError(t, e.admin(http.MethodPost, "/api/v1/hosts/default/"+stepsHost+"/archive", map[string]any{"reason": "gone"}),
		http.StatusConflict, CodeConflict, refusal)
	h := e.getHost(ns, stepsHost)
	if _, ok := h.Annotations[v1alpha1.AnnotationOperation]; ok || h.Spec.Archive != nil {
		t.Errorf("annotations %v, archive %+v", h.Annotations, h.Spec.Archive)
	}

	// A request written meanwhile waits: the host shows the cleanup.
	e = newEnv(t, robotAccount(), robotHost("1", cleaningUpAfter, func(h *v1alpha1.MeshiHost) {
		req := v1alpha1.OperationRequest{ID: "7777777777777777", Action: v1alpha1.ActionPowerOff, RequestedBy: "ops"}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	}))
	rec := e.admin(http.MethodGet, "/api/v1/hosts/default/"+stepsHost, nil)
	expectStatus(t, rec, http.StatusOK)
	op := decode[HostDetail](t, rec).LastOperation
	if op == nil || op.ID != stepsID || op.State != "Running" || !op.Cleanup || op.Step != "disarm" || op.StepIndex != 1 || op.StepCount != 1 {
		t.Errorf("lastOperation %+v, want the cleanup", op)
	}
}

// TestOperationSteps checks the DTO's step fields: the place among the
// action's steps forward, among the cleanup's steps while it cleans up,
// and nothing past the end or for one step.
func TestOperationSteps(t *testing.T) {
	withSteps(t, "")
	for _, tt := range []struct {
		name         string
		op           v1alpha1.OperationStatus
		index, count int
		cleanup      bool
		step         string
		wantProgress string
	}{
		{name: "first step", op: v1alpha1.OperationStatus{Action: "refresh", State: v1alpha1.OperationRunning, Step: "arm"}, index: 1, count: 3, step: "arm"},
		{name: "last step", op: v1alpha1.OperationStatus{Action: "refresh", State: v1alpha1.OperationRunning, Step: "boot", Progress: "up"}, index: 3, count: 3, step: "boot", wantProgress: "up"},
		{name: "cleaning up", op: v1alpha1.OperationStatus{Action: "refresh", State: v1alpha1.OperationRunning, Step: "release",
			Cleanup: &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupFailed, Steps: []string{"disarm", "release"}}}, index: 2, count: 2, cleanup: true, step: "release"},
		{name: "a step the table lacks", op: v1alpha1.OperationStatus{Action: "refresh", State: v1alpha1.OperationRunning, Step: "gone"}, index: 0, count: 3, step: "gone"},
		{name: "ended", op: v1alpha1.OperationStatus{Action: "refresh", State: v1alpha1.OperationFailed, Step: "wait",
			Cleanup: &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupFailed}}, step: "wait"},
		{name: "one step", op: v1alpha1.OperationStatus{Action: "reboot", State: v1alpha1.OperationRunning}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := newOperation(&tt.op)
			if got.StepIndex != tt.index || got.StepCount != tt.count || got.Cleanup != tt.cleanup || got.Step != tt.step || got.Progress != tt.wantProgress {
				t.Errorf("operation %+v, want step %q %d of %d, cleanup %v, progress %q", got, tt.step, tt.index, tt.count, tt.cleanup, tt.wantProgress)
			}
		})
	}
	// The JSON has the fields, empty too; never the checkpoint, params or
	// started steps.
	data, _ := json.Marshal(newOperation(&v1alpha1.OperationStatus{
		Action: "refresh", State: v1alpha1.OperationRunning, Step: "wait", Checkpoint: `{"secret":"x"}`,
		Params: map[string]string{"ip": "192.0.2.17"}, Started: []string{"arm", "wait"},
	}))
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"step", "stepIndex", "stepCount", "progress", "cleanup"} {
		if _, ok := m[k]; !ok {
			t.Errorf("%s has no %s", data, k)
		}
	}
	for _, k := range []string{"checkpoint", "params", "started"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s has %s", data, k)
		}
	}
}

// TestCancelReplacedMeanwhile: another request replaces the one to
// cancel between the read and the write; the write's tests fail, and the
// fresh read answers 404, leaving the new request alone. A change that
// does not matter (a step recorded) is read again and the cancel goes
// through.
func TestCancelReplacedMeanwhile(t *testing.T) {
	withSteps(t, "")
	other := v1alpha1.OperationRequest{ID: "8888888888888888", Action: v1alpha1.ActionPowerOn, RequestedBy: "ops"}.String()
	raced := false
	var change func(*v1alpha1.MeshiHost)
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if _, ok := obj.(*v1alpha1.MeshiHost); ok && !raced {
			raced = true
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), fresh); err != nil {
				return err
			}
			change(fresh)
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}
	change = func(h *v1alpha1.MeshiHost) { h.Annotations[v1alpha1.AnnotationOperation] = other }
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("1", request(v1alpha1.ActionRefresh), running(v1alpha1.ActionRefresh, "arm")))
	expectError(t, e.admin(http.MethodDelete, cancelPath(stepsID), nil), http.StatusNotFound, CodeNotFound, "has no operation request "+stepsID)
	if got := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]; got != other {
		t.Errorf("annotation %q, want the new request", got)
	}

	raced = false
	change = func(h *v1alpha1.MeshiHost) { h.Spec.Description = "changed meanwhile" }
	e = newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("1", request(v1alpha1.ActionRefresh), running(v1alpha1.ActionRefresh, "arm")))
	expectStatus(t, e.admin(http.MethodDelete, cancelPath(stepsID), nil), http.StatusAccepted)
	if _, ok := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]; ok {
		t.Error("the request is still there")
	}
}
