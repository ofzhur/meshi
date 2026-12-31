// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// heldBy has a host held for a reason, by somebody, since t0.
func heldBy(reason, by, note string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Spec.Hold = &v1alpha1.HostHold{Reason: reason, OperationID: "0123456789abcdef", By: by, At: mtime(t0), Note: note}
		h.Status.Phase = v1alpha1.ComputePhase(h)
	}
}

// requested has an operation asked of a host.
func requested(action, by string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{
			ID: "fedcba9876543210", Action: action, RequestedBy: by, RequestedAt: t0,
		}.String()}
	}
}

const hostOnePath = "/api/v1/hosts/default/robot-main-1"

// TestHoldActions: who may leave a server alone and who may release it, of
// which hosts, what a hold's note may be, and that neither depends on the
// account.
func TestHoldActions(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{ns}})
	ts.add("s-dave", "dave", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}})
	ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	hold := map[string]any{"action": "hold"}
	note := func(v string) map[string]any {
		return map[string]any{"action": "hold", "params": map[string]string{"note": v}}
	}
	release := map[string]any{"action": "release"}
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
	}
	inUse := heldBy(v1alpha1.HoldInUse, "user:bob", "runs the old shop")
	installed := heldBy(v1alpha1.HoldInstall, "user:bob", "")
	paused := robotAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	missing := func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse }
	noDetails := func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = nil }
	inMaintenance := func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }
	cleaning := func(h *v1alpha1.MeshiHost) {
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "1", Action: "reboot", State: v1alpha1.OperationRunning, Step: "undo", RequestedBy: "user:bob",
			Cleanup: &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupCancelled}}
	}
	releasedBefore := func(h *v1alpha1.MeshiHost) {
		v1alpha1.AppendHistory(h,
			v1alpha1.HistoryEntry{Time: metav1.NewTime(t0.Add(-48 * time.Hour)), Type: v1alpha1.HistoryOperation, Action: "release", State: "Succeeded", By: "user:erin"},
			v1alpha1.HistoryEntry{Time: metav1.NewTime(t0.Add(-24 * time.Hour)), Type: v1alpha1.HistoryOperation, Action: "release", State: "Succeeded", By: "user:bob"},
			v1alpha1.HistoryEntry{Time: metav1.NewTime(t0), Type: v1alpha1.HistoryOperation, Action: "release", State: "Failed", By: "user:carol"})
	}
	for _, tt := range []struct {
		name    string
		session string
		account *v1alpha1.MeshiAccount // nil: gone
		host    *v1alpha1.MeshiHost
		body    map[string]any
		status  int
		part    string // in the message, or the permission a 403 names
	}{
		{"hold, Available", "s-alice", robotAccount(), robotHost("1"), note("  runs the old shop "), http.StatusAccepted, ""},
		{"hold, no note", "s-alice", robotAccount(), robotHost("1"), hold, http.StatusAccepted, ""},
		{"hold, a blank note", "s-alice", robotAccount(), robotHost("1"), note("  "), http.StatusAccepted, ""},
		{"hold, the longest note", "s-alice", robotAccount(), robotHost("1"), note(strings.Repeat("ü", 128)), http.StatusAccepted, ""},
		{"hold, Pending", "s-alice", robotAccount(), robotHost("1", noDetails), hold, http.StatusAccepted, ""},
		{"hold, Maintenance", "s-alice", robotAccount(), robotHost("1", inMaintenance), hold, http.StatusAccepted, ""},
		{"hold, Missing", "s-alice", robotAccount(), robotHost("1", missing), hold, http.StatusAccepted, ""},
		{"hold, a paused account", "s-alice", paused, robotHost("1"), hold, http.StatusAccepted, ""},
		{"hold, a deleted account", "s-alice", nil, robotHost("1"), hold, http.StatusAccepted, ""},
		{"hold, an account without capabilities", "s-alice", robotAccount(func(a *v1alpha1.MeshiAccount) { a.Status.Capabilities = []string{"inventory"} }), robotHost("1"), hold, http.StatusAccepted, ""},
		{"hold, claimed", "s-alice", robotAccount(), robotHost("1", claimed), hold, http.StatusConflict,
			"worker-1 is claimed by meshimachine default/md-0-abc: what is on it is the cluster's"},
		{"hold, archived", "s-alice", robotAccount(), robotHost("1", archived("spare")), hold, http.StatusConflict, "meshihost default/robot-main-1 is archived"},
		{"hold, an operation requested", "s-alice", robotAccount(), robotHost("1", requested("refresh", "meshi")), hold, http.StatusConflict,
			"an operation is under way on worker-1: cancel it or wait for it (refresh, asked for by meshi)"},
		{"hold, cleaning up", "s-alice", robotAccount(), robotHost("1", cleaning), hold, http.StatusConflict,
			"an operation is under way on worker-1: cancel it or wait for it (reboot, asked for by bob)"},
		{"hold, held", "s-alice", robotAccount(), robotHost("1", inUse), hold, http.StatusConflict, "bob left worker-1 alone on 12 Dec: it is in use"},
		{"hold, held after an install", "s-alice", robotAccount(), robotHost("1", installed), hold, http.StatusConflict, "worker-1 is held after an install by bob"},
		{"hold, an install under way", "s-alice", robotAccount(), robotHost("1", installed, running(v1alpha1.ActionInstall, v1alpha1.StepRunInstaller)), hold, http.StatusConflict,
			"an operation is under way on worker-1: cancel it or wait for it (install, asked for by alice)"},
		{"hold, a long note", "s-alice", robotAccount(), robotHost("1"), note(strings.Repeat("n", 257)), http.StatusUnprocessableEntity, "params.note: is longer than 256 bytes"},
		{"hold, a note with a control character", "s-alice", robotAccount(), robotHost("1"), note("two\nlines"), http.StatusUnprocessableEntity, "params.note: must be text without control characters"},
		{"hold, another parameter", "s-alice", robotAccount(), robotHost("1"), map[string]any{"action": "hold", "params": map[string]string{"reason": "Install"}}, http.StatusUnprocessableEntity, "hold takes no parameter reason (it takes note)"},
		{"hold, viewer", "s-carol", robotAccount(), robotHost("1"), hold, http.StatusForbidden, "hosts.operate"},
		{"hold, operator elsewhere", "s-dave", robotAccount(), robotHost("1"), hold, http.StatusNotFound, "not found"},

		{"release", "s-alice", robotAccount(), robotHost("1", inUse), release, http.StatusAccepted, ""},
		{"release, after an install", "s-alice", robotAccount(), robotHost("1", installed), release, http.StatusAccepted, ""},
		{"release, an install under way", "s-alice", robotAccount(), robotHost("1", installed, running(v1alpha1.ActionInstall, v1alpha1.StepRunInstaller)), release, http.StatusConflict,
			"an operation is under way on worker-1: cancel it or wait for it (install, asked for by alice)"},
		{"release, set with kubectl", "s-alice", robotAccount(), robotHost("1", func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: "InUse"} }), release, http.StatusAccepted, ""},
		{"release, Missing", "s-alice", robotAccount(), robotHost("1", missing, inUse), release, http.StatusAccepted, ""},
		{"release, a paused account", "s-alice", paused, robotHost("1", inUse), release, http.StatusAccepted, ""},
		{"release, a deleted account", "s-alice", nil, robotHost("1", inUse), release, http.StatusAccepted, ""},
		{"release, not held", "s-alice", robotAccount(), robotHost("1"), release, http.StatusConflict, "worker-1 is not held"},
		{"release, claimed", "s-alice", robotAccount(), robotHost("1", claimed), release, http.StatusConflict,
			"worker-1 is claimed by meshimachine default/md-0-abc: what is on it is the cluster's"},
		{"release, claimed and lost", "s-alice", robotAccount(), robotHost("1", claimed, missing), release, http.StatusConflict,
			"worker-1 is claimed by meshimachine default/md-0-abc: what is on it is the cluster's"},
		{"release, claimed, held as well", "s-alice", robotAccount(), robotHost("1", claimed, installed), release, http.StatusConflict,
			"worker-1 is claimed by meshimachine default/md-0-abc: what is on it is the cluster's"},
		{"release, claimed, with force", "s-root", robotAccount(), robotHost("1", claimed, installed), map[string]any{"action": "release", "force": true}, http.StatusConflict,
			"worker-1 is claimed by meshimachine default/md-0-abc: what is on it is the cluster's"},
		{"release, released before", "s-alice", robotAccount(), robotHost("1", releasedBefore), release, http.StatusConflict, "worker-1 is not held: bob released it on 11 Dec"},
		{"release, release requested", "s-alice", robotAccount(), robotHost("1", inUse, requested("release", "user:bob")), release, http.StatusConflict,
			"an operation is under way on worker-1: cancel it or wait for it (release, asked for by bob)"},
		{"release, with a parameter", "s-alice", robotAccount(), robotHost("1", inUse), map[string]any{"action": "release", "params": map[string]string{"note": "x"}}, http.StatusUnprocessableEntity, "release takes no parameter note (it takes disks)"},
		{"release, viewer", "s-carol", robotAccount(), robotHost("1", inUse), release, http.StatusForbidden, "hosts.operate"},

		// What a person asks of a held host still runs.
		{"power off, held", "s-alice", robotAccount(), robotHost("1", inUse), map[string]any{"action": "power-off"}, http.StatusAccepted, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			objs := []client.Object{tt.host}
			if tt.account != nil {
				objs = append(objs, tt.account.DeepCopy())
			}
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, objs...)
			before := tt.host.Annotations[v1alpha1.AnnotationOperation]
			rec := e.as(tt.session, http.MethodPost, hostOnePath+"/actions", tt.body)
			h := e.getHost(ns, "robot-main-1")
			if tt.status != http.StatusAccepted {
				code := map[int]string{http.StatusForbidden: CodeForbidden, http.StatusNotFound: CodeNotFound, http.StatusConflict: CodeConflict, http.StatusUnprocessableEntity: CodeInvalid}[tt.status]
				expectError(t, rec, tt.status, code)
				switch body := decode[errorBody](t, rec).Error; {
				case tt.status == http.StatusForbidden && body.Permission != tt.part:
					t.Errorf("permission %q, want %q", body.Permission, tt.part)
				case tt.status != http.StatusForbidden && !strings.Contains(body.Message, tt.part):
					t.Errorf("message %q, want %q in it", body.Message, tt.part)
				}
				if got := h.Annotations[v1alpha1.AnnotationOperation]; got != before {
					t.Errorf("a refused action left the request %s, before it was %q", got, before)
				}
				return
			}
			expectStatus(t, rec, http.StatusAccepted)
			req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation])
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if p, ok := tt.body["params"].(map[string]string); ok {
				want = strings.TrimSpace(p["note"])
			}
			if req.Action != tt.body["action"] || req.RequestedBy != "user:alice" || req.Params[v1alpha1.ParamNote] != want {
				t.Errorf("request %+v, want the note %q", req, want)
			}
			// The API asks; only the host controller changes the hold.
			if !equality.Semantic.DeepEqual(h.Spec, tt.host.Spec) {
				t.Errorf("the request changed the spec: %+v, was %+v", h.Spec, tt.host.Spec)
			}
			evs := e.audit.Named(audit.APIWrite)
			if len(evs) != 1 || evs[0].Details["action"] != req.Action || !strings.Contains(evs[0].Details["params"], want) {
				t.Errorf("audit events %+v", evs)
			}
		})
	}
}

// TestHoldPermissions: the shared tokens and auth mode none, and that the
// API asks for the action's own permission beyond the route's
// hosts.operate. Every built-in role that holds hosts.operate also holds
// hosts.update and hosts.install, so the table stands in: it names one no
// operator has.
func TestHoldPermissions(t *testing.T) {
	none := envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone; o.TokensDir = "" }}
	held := heldBy(v1alpha1.HoldInUse, "user:bob", "")
	for _, tt := range []struct {
		name, token string
		cfg         envConfig
		status      int
	}{
		{"admin token", adminToken, envConfig{}, http.StatusAccepted},
		{"viewer token", viewerToken, envConfig{}, http.StatusForbidden},
		{"auth mode none", "", none, http.StatusAccepted},
	} {
		for action, host := range map[string]*v1alpha1.MeshiHost{"hold": robotHost("1"), "release": robotHost("1", held)} {
			t.Run(tt.name+", "+action, func(t *testing.T) {
				e := newEnvWith(t, tt.cfg, robotAccount(), host)
				expectStatus(t, e.do(http.MethodPost, hostOnePath+"/actions", tt.token, map[string]any{"action": action}), tt.status)
			})
		}
	}
	if hold, release := actionPermission("hold"), actionPermission("release"); hold != authz.HostsUpdate || release != authz.HostsInstall {
		t.Errorf("hold needs %s, release %s", hold, release)
	}

	orig := lookupAction
	t.Cleanup(func() { lookupAction = orig })
	lookupAction = func(action string) (v1alpha1.ActionInfo, bool) {
		info, ok := orig(action)
		if info.HostOnly {
			info.Permission = string(authz.AccountsWrite)
		}
		return info, ok
	}
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("1", held))
	for _, action := range []string{"hold", "release"} {
		rec := e.as("s-alice", http.MethodPost, hostOnePath+"/actions", map[string]any{"action": action})
		expectError(t, rec, http.StatusForbidden, CodeForbidden)
		if d := decode[errorBody](t, rec).Error; d.Permission != string(authz.AccountsWrite) {
			t.Errorf("%s: permission %q", action, d.Permission)
		}
	}
}

// TestHoldTwoAtOnce: of two people who leave a server alone, or release
// it, at the same moment, the first counts; the second is told who was
// first.
func TestHoldTwoAtOnce(t *testing.T) {
	for _, tt := range []struct {
		action string
		host   *v1alpha1.MeshiHost
		// first is what the first person's request left on the host by the
		// time the second's is written.
		first func(*v1alpha1.MeshiHost)
		want  string
	}{
		{"hold", robotHost("1"), requested("hold", "user:bob"), "cancel it or wait for it (hold, asked for by bob)"},
		{"hold", robotHost("1"), heldBy(v1alpha1.HoldInUse, "user:bob", ""), "bob left worker-1 alone on 12 Dec: it is in use"},
		{"release", robotHost("1", heldBy(v1alpha1.HoldInUse, "user:erin", "")), requested("release", "user:bob"), "cancel it or wait for it (release, asked for by bob)"},
		{"release", robotHost("1", heldBy(v1alpha1.HoldInUse, "user:erin", "")), func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = nil
			h.Annotations = map[string]string{"example.com/note": "released meanwhile"}
		}, "worker-1 is not held"},
	} {
		once := false
		funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if h, ok := obj.(*v1alpha1.MeshiHost); ok && !once {
				once = true
				fresh := &v1alpha1.MeshiHost{}
				if err := c.Get(ctx, client.ObjectKeyFromObject(h), fresh); err != nil {
					return err
				}
				tt.first(fresh)
				if err := c.Update(ctx, fresh); err != nil {
					return err
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		}}
		e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), tt.host)
		rec := e.admin(http.MethodPost, hostOnePath+"/actions", map[string]any{"action": tt.action})
		expectError(t, rec, http.StatusConflict, CodeConflict, tt.want)
		if !once {
			t.Errorf("%s: nothing came in between", tt.action)
		}
	}
}

// TestHeldHostRefusals: a held host is neither archived nor deleted, nor
// is its account, until it is released; maintenance may be set and
// removed.
func TestHeldHostRefusals(t *testing.T) {
	const left = "bob left worker-1 alone on 12 Dec: it is in use. Release it first"
	const installed = "worker-1 is held after an install by bob; release it first"
	for reason, want := range map[string]string{v1alpha1.HoldInUse: left, v1alpha1.HoldInstall: installed} {
		e := newEnv(t, robotAccount(), robotHost("1", heldBy(reason, "user:bob", "runs the old shop")), robotHost("2"))
		for what, rec := range map[string]*httptest.ResponseRecorder{
			"archive": e.admin(http.MethodPost, hostOnePath+"/archive", map[string]any{"reason": "spare"}),
			"delete":  e.admin(http.MethodDelete, hostOnePath, nil),
		} {
			expectError(t, rec, http.StatusConflict, CodeConflict)
			if got := decode[errorBody](t, rec).Error.Message; got != want {
				t.Errorf("%s: %s: %q, want %q", reason, what, got, want)
			}
		}
		expectError(t, e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil), http.StatusConflict, CodeConflict,
			"meshiaccount default/robot-main cannot be deleted while one of its hosts is held: "+want)
		e.getAccount(ns, "robot-main")
		if h := e.getHost(ns, "robot-main-1"); h.Spec.Archive != nil || h.Spec.Hold == nil {
			t.Errorf("%s: archive %+v, hold %+v", reason, h.Spec.Archive, h.Spec.Hold)
		}
		for _, on := range []bool{true, false} {
			rec := e.admin(http.MethodPatch, hostOnePath, map[string]any{"maintenance": on})
			expectStatus(t, rec, http.StatusOK)
			if d := decode[HostDetail](t, rec); d.Maintenance != on || d.Phase != string(v1alpha1.HostHeld) {
				t.Errorf("%s: maintenance %v, phase %s", reason, d.Maintenance, d.Phase)
			}
		}

		// Released, all of it goes through again.
		h := e.getHost(ns, "robot-main-1")
		h.Spec.Hold = nil
		if err := e.client.Update(context.Background(), h); err != nil {
			t.Fatal(err)
		}
		expectStatus(t, e.admin(http.MethodPost, hostOnePath+"/archive", nil), http.StatusOK)
		expectStatus(t, e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil), http.StatusNoContent)
	}
}

// TestDeleteHostHeldMeanwhile: a hold taken between the read and the
// delete keeps the host.
func TestDeleteHostHeldMeanwhile(t *testing.T) {
	once := false
	funcs := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if h, ok := obj.(*v1alpha1.MeshiHost); ok && !once {
			once = true
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(h), fresh); err != nil {
				return err
			}
			heldBy(v1alpha1.HoldInUse, "user:bob", "")(fresh)
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
		}
		return c.Delete(ctx, obj, opts...)
	}}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("1"))
	expectError(t, e.admin(http.MethodDelete, hostOnePath, nil), http.StatusConflict, CodeConflict, "bob left worker-1 alone on 12 Dec: it is in use. Release it first")
	e.getHost(ns, "robot-main-1")
}

// TestHostHoldAnswer: a host's hold in the detail, the list and the event
// stream, and the phase Held in the list's filter and the summary.
func TestHostHoldAnswer(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("1", heldBy(v1alpha1.HoldInUse, "user:bob", "runs the old shop")), robotHost("2"),
		robotHost("3", func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: "InUse"} }))
	raw := func(path string) string {
		rec := e.admin(http.MethodGet, path, nil)
		expectStatus(t, rec, http.StatusOK)
		return rec.Body.String()
	}
	const bobs = `"hold":{"reason":"InUse","operationID":"0123456789abcdef","by":"user:bob","at":"2026-12-12T10:00:00Z","note":"runs the old shop"}`
	if got := raw(hostOnePath); !strings.Contains(got, bobs) || !strings.Contains(got, `"phase":"Held"`) {
		t.Errorf("detail %s", got)
	}
	if got := raw("/api/v1/hosts/default/robot-main-2"); !strings.Contains(got, `"hold":null`) || !strings.Contains(got, `"phase":"Available"`) {
		t.Errorf("detail %s", got)
	}
	if got := raw("/api/v1/hosts/default/robot-main-3"); !strings.Contains(got, `"hold":{"reason":"InUse","operationID":"","by":"","at":null,"note":""}`) {
		t.Errorf("detail %s", got)
	}
	rec := e.admin(http.MethodGet, "/api/v1/hosts?phase=Held", nil)
	if list := decode[HostList](t, rec); list.Total != 2 || list.Items[0].Hold == nil || list.Items[0].Hold.By != "user:bob" {
		t.Errorf("held hosts %+v", list)
	}
	if got := raw("/api/v1/hosts"); !strings.Contains(got, bobs) {
		t.Errorf("list %s", got)
	}
	data, ok := e.srv.encodeEvent(t.Context(), Event{Type: EventModified, Object: e.getHost(ns, "robot-main-1")})
	if !ok || !strings.Contains(string(data), bobs) {
		t.Errorf("event %s", data)
	}
	s := decode[Summary](t, e.admin(http.MethodGet, "/api/v1/summary", nil))
	if s.Hosts.Total != 3 || s.Hosts.ByPhase["Held"] != 2 || s.Hosts.ByPhase["Available"] != 1 {
		t.Errorf("summary %+v", s.Hosts)
	}
	// Held hosts count in the capacity and the cost.
	if s.Capacity.Cores != 18 || len(s.MonthlyCost) != 1 || s.MonthlyCost[0].Amount != 117 {
		t.Errorf("capacity %+v, cost %+v", s.Capacity, s.MonthlyCost)
	}
}

// TestAfterTheEnd: the host controller records the end of an operation
// first and removes its request right after. Whoever saw the end may ask for
// the next thing in between. An operation that runs, one that cleans up and
// another request still have to be waited for.
func TestAfterTheEnd(t *testing.T) {
	state := func(id string, state v1alpha1.OperationState, step string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			requested(v1alpha1.ActionRelease, "user:bob")(h)
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: id, Action: v1alpha1.ActionRelease, State: state, Step: step, RequestedBy: "user:bob", RequestedAt: mtime(t0)}
		}
	}
	const asked = "fedcba9876543210" // by requested
	for name, c := range map[string]struct {
		host func(*v1alpha1.MeshiHost)
		free bool
	}{
		"succeeded":       {state(asked, v1alpha1.OperationSucceeded, ""), true},
		"failed":          {state(asked, v1alpha1.OperationFailed, "collect"), true},
		"runs":            {state(asked, v1alpha1.OperationRunning, ""), false},
		"runs a step":     {state(asked, v1alpha1.OperationRunning, "collect"), false},
		"another request": {state("0123456789abcdef", v1alpha1.OperationSucceeded, ""), false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, req := range []struct {
				method, path string
				body         any
				status       int
			}{
				{http.MethodPost, hostOnePath + "/actions", map[string]any{"action": "hold"}, http.StatusAccepted},
				{http.MethodPost, hostOnePath + "/actions", map[string]any{"action": "refresh"}, http.StatusAccepted},
				{http.MethodDelete, hostOnePath + "/login", nil, http.StatusOK},
			} {
				e := newEnv(t, robotAccount(), robotHost("1", ownLogin(v1alpha1.LoginAccountKey, ""), c.host))
				want := req.status
				if !c.free {
					want = http.StatusConflict
				}
				expectStatus(t, e.admin(req.method, req.path, req.body), want)
			}
		})
	}
}
