// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// rescueKey gives an account the SSH key acquire-rescue needs.
func rescueKey(a *v1alpha1.MeshiAccount) {
	a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: a.Name + "-ssh"}}
}

// rescueBody asks for an acquire-rescue, confirmed with a name.
func rescueBody(confirm string) map[string]any {
	return map[string]any{"action": "acquire-rescue", "confirm": confirm}
}

// rescueThen asks for an acquire-rescue that says what becomes of the server
// then.
func rescueThen(then string) map[string]any {
	return rescueParams(map[string]string{"then": then})
}

// rescueParams asks for an acquire-rescue with these parameters.
func rescueParams(params map[string]string) map[string]any {
	body := rescueBody("robot-main-1")
	body["params"] = params
	return body
}

// TestAcquireRescueThen: the request says whether the server is to stay in the
// rescue system, and whether it may be reset, as it was asked for; one that does
// not say it brings it back, and does not allow the reset. It needs the
// permission of any other acquire-rescue.
func TestAcquireRescueThen(t *testing.T) {
	for _, tt := range []struct {
		body map[string]any
		want map[string]string
	}{
		{rescueBody("robot-main-1"), nil},
		{rescueThen(v1alpha1.ThenBack), map[string]string{"then": "back"}},
		{rescueThen(v1alpha1.ThenWait), map[string]string{"then": "wait"}},
		{rescueParams(map[string]string{"hard": "true"}), map[string]string{"hard": "true"}},
		{rescueParams(map[string]string{"hard": "true", "then": "wait"}), map[string]string{"hard": "true", "then": "wait"}},
	} {
		e := newEnv(t, robotAccount(rescueKey), robotHost("1"))
		const path = "/api/v1/hosts/default/robot-main-1/actions"
		expectError(t, e.do(http.MethodPost, path, viewerToken, tt.body), http.StatusForbidden, CodeForbidden)
		expectStatus(t, e.admin(http.MethodPost, path, tt.body), http.StatusAccepted)
		req, err := v1alpha1.ParseOperationRequest(e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation])
		if err != nil || req.Action != v1alpha1.ActionAcquireRescue || !maps.Equal(req.Params, tt.want) {
			t.Errorf("%v made the request %+v (%v)", tt.body, req, err)
		}
	}
}

// waitsInRescue has the host's server wait in the rescue system, or say how it
// left that.
func waitsInRescue(state v1alpha1.WaitingState, message, by string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Status.Waiting = &v1alpha1.HostWaiting{
			State: state, Since: metav1.NewTime(t0), Message: message, By: by, OperationID: "0123456789abcdef", Address: "192.0.2.17",
			HostKey: "ssh-ed25519 AAAAhostkeyoftherescuesystem", Key: "SHA256:keyoftheaccount", ReadyAt: mtime(t0.Add(time.Hour)), ReadyFrom: mtime(t0.Add(time.Hour)),
			OwnKeys: []string{"SHA256:hostkeyofitsownsystem"},
		}
	}
}

// TestHostRescue: the host's answers say whether its server waits in the
// rescue system, and how it left that; null for one that was never left there.
// The keys that meshi keeps for it are in none of them.
func TestHostRescue(t *testing.T) {
	e := newEnv(t, robotAccount(rescueKey), robotHost("1", func(h *v1alpha1.MeshiHost) {
		waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "user:anna")(h)
		h.Status.Waiting.Clean = new(true)
	}),
		robotHost("2", waitsInRescue(v1alpha1.WaitingNotThere, "it restarted: its own system runs again", "")), robotHost("3"),
		robotHost("4", func(h *v1alpha1.MeshiHost) {
			waitsInRescue(v1alpha1.WaitingNotThere, "it is in the rescue system that an operation left it in", "")(h)
			h.Status.Waiting.Runs, h.Status.Waiting.ReadyAt, h.Status.Waiting.Clean = v1alpha1.WaitingRunsRescue, nil, new(false)
		}),
		robotHost("5", func(h *v1alpha1.MeshiHost) {
			waitsInRescue(v1alpha1.WaitingNotThere, "somebody moved it", "")(h)
			h.Status.Waiting.Runs = v1alpha1.WaitingRunsUnknown
		}),
		robotHost("6", func(h *v1alpha1.MeshiHost) {
			waitsInRescue(v1alpha1.WaitingNotThere, "anna asked to reboot it", "user:anna")(h)
			h.Status.Waiting.Runs = v1alpha1.WaitingRunsLeaving
		}))
	readyAt := t0.Add(time.Hour)
	none := []time.Time{}
	// (waitsInRescue records a host key of each server's own system)
	want := map[string]*HostRescue{
		"robot-main-1": {Returns: none, OwnSystemKnown: true, State: "Ready", Message: "ready in the rescue system", Since: &t0, ReadyAt: &readyAt, By: "user:anna", Clean: new(true)},
		"robot-main-2": {Returns: none, OwnSystemKnown: true, State: "NotThere", Message: "it restarted: its own system runs again", Since: &t0, ReadyAt: &readyAt},
		"robot-main-3": nil,
		"robot-main-4": {Returns: none, OwnSystemKnown: true, State: "NotThere", Message: "it is in the rescue system that an operation left it in", Runs: "Rescue", Since: &t0, Clean: new(false)},
		"robot-main-5": {Returns: none, OwnSystemKnown: true, State: "NotThere", Message: "somebody moved it", Runs: "Unknown", Since: &t0, ReadyAt: &readyAt},
		"robot-main-6": {Returns: none, OwnSystemKnown: true, State: "NotThere", Message: "anna asked to reboot it", Runs: "Leaving", Since: &t0, ReadyAt: &readyAt, By: "user:anna"},
	}
	check := func(name string, got *HostRescue) {
		t.Helper()
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want[name])
		if string(a) != string(b) {
			t.Errorf("%s: rescue %s, want %s", name, a, b)
		}
	}
	list := e.admin(http.MethodGet, "/api/v1/hosts", nil)
	hosts := decode[HostList](t, list).Items
	if len(hosts) != len(want) {
		t.Fatalf("%d hosts", len(hosts))
	}
	for _, h := range hosts {
		check(h.Name, h.Rescue)
	}
	bodies := []string{list.Body.String()}
	for name := range want {
		rec := e.admin(http.MethodGet, "/api/v1/hosts/default/"+name, nil)
		check(name, decode[HostDetail](t, rec).Rescue)
		bodies = append(bodies, rec.Body.String())
	}
	for _, body := range bodies {
		for _, key := range []string{"AAAAhostkeyoftherescuesystem", "SHA256:keyoftheaccount", "SHA256:hostkeyofitsownsystem"} {
			if strings.Contains(body, key) {
				t.Errorf("an answer holds the key %s: %s", key, body)
			}
		}
	}
}

// TestAcquireRescueSteps: the answer counts the steps that the operation runs:
// a server stays in the rescue system, or goes back.
func TestAcquireRescueSteps(t *testing.T) {
	for _, tt := range []struct {
		then, step   string
		index, count int
	}{
		{"", v1alpha1.StepCheck, 1, 7},
		{"", v1alpha1.StepShutDown, 3, 7},
		{"", v1alpha1.StepBootBack, 7, 7},
		{v1alpha1.ThenBack, v1alpha1.StepBootBack, 7, 7},
		{v1alpha1.ThenWait, v1alpha1.StepArmRescue, 2, 7},
		{v1alpha1.ThenWait, v1alpha1.StepLeaveRescue, 6, 7},
		{v1alpha1.ThenWait, v1alpha1.StepStay, 7, 7},
	} {
		op := &v1alpha1.OperationStatus{Action: v1alpha1.ActionAcquireRescue, State: v1alpha1.OperationRunning, Step: tt.step}
		if tt.then != "" {
			op.Params = map[string]string{v1alpha1.ParamThen: tt.then}
		}
		if got := newOperation(op); got.StepIndex != tt.index || got.StepCount != tt.count {
			t.Errorf("then %q, %s: step %d of %d, want %d of %d", tt.then, tt.step, got.StepIndex, got.StepCount, tt.index, tt.count)
		}
	}
}

// TestAcquireRescuePermission: acquire-rescue, and a cancel of it, need
// hosts.operate and hosts.update, whoever asks: a user, a shared token, or
// anyone in auth mode none.
func TestAcquireRescuePermission(t *testing.T) {
	ts := newTestSessions()
	for name, role := range map[string]authz.Role{"alice": authz.RoleOperator, "root": authz.RoleAdmin, "carol": authz.RoleViewer} {
		ts.add("s-"+name, name, authz.RoleGrant{Role: role, Namespaces: []string{ns}})
	}
	none := envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone; o.TokensDir = "" }}
	for _, tt := range []struct {
		name    string
		cfg     envConfig
		session string // a session, or else
		token   string // a token ("" for none)
		status  int
	}{
		{"operator", envConfig{opts: withSessions(ts)}, "s-alice", "", http.StatusAccepted},
		{"admin", envConfig{opts: withSessions(ts)}, "s-root", "", http.StatusAccepted},
		{"viewer", envConfig{opts: withSessions(ts)}, "s-carol", "", http.StatusForbidden},
		{"admin token", envConfig{}, "", adminToken, http.StatusAccepted},
		{"viewer token", envConfig{}, "", viewerToken, http.StatusForbidden},
		{"auth mode none", none, "", "", http.StatusAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, tt.cfg, robotAccount(rescueKey), robotHost("1"))
			send := func(method, path string, body any) *httptest.ResponseRecorder {
				if tt.session != "" {
					return e.as(tt.session, method, path, body)
				}
				return e.do(method, path, tt.token, body)
			}
			rec := send(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", rescueBody("robot-main-1"))
			request := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]
			if tt.status != http.StatusAccepted {
				expectError(t, rec, tt.status, CodeForbidden)
				if request != "" {
					t.Errorf("a refused action left the request %s", request)
				}
				return
			}
			expectStatus(t, rec, http.StatusAccepted)
			op := decode[OperationAnswer](t, rec).Operation
			if op.Action != v1alpha1.ActionAcquireRescue || op.State != "Pending" {
				t.Errorf("operation %+v", op)
			}
			if req, err := v1alpha1.ParseOperationRequest(request); err != nil || req.Action != v1alpha1.ActionAcquireRescue || len(req.Params) != 0 {
				t.Errorf("request %s: %v", request, err)
			}
			evs := e.audit.Named(audit.APIWrite)
			if len(evs) != 1 || evs[0].Details["action"] != v1alpha1.ActionAcquireRescue {
				t.Errorf("audit events %+v", evs)
			}
			expectStatus(t, send(http.MethodDelete, "/api/v1/hosts/default/robot-main-1/actions/"+op.ID, nil), http.StatusAccepted)
			if _, ok := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]; ok {
				t.Error("the cancel left the request")
			}
		})
	}
}

// TestAcquireRescueOwnPermission: hosts.operate alone does not do.
func TestAcquireRescueOwnPermission(t *testing.T) {
	if got := actionPermission(v1alpha1.ActionAcquireRescue); got != authz.HostsUpdate {
		t.Errorf("acquire-rescue needs %s", got)
	}
}

// TestAcquireRescueRefused: a request without the host's name, for a
// claimed host, a server somebody left alone or one whose disks an install
// may have half-written, whatever force says, and for a host or an account
// that lacks what the rescue system needs.
func TestAcquireRescueRefused(t *testing.T) {
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "md-0-abc"}
	}
	held := func(reason string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: reason, By: "user:bob"}
		}
	}
	// halfWritten: the install the host is held for failed once its
	// installer may have written; succeeded: it is done
	installed := func(state v1alpha1.InstallState) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, OperationID: "0123456789abcdef", By: "user:bob"}
			h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "0123456789abcdef", Profile: "ubuntu-24.04", State: state}}
		}
	}
	forced := rescueBody("robot-main-1")
	forced["force"] = true
	withParams := rescueBody("robot-main-1")
	withParams["params"] = map[string]string{"note": "spare"}
	for _, tt := range []struct {
		name    string
		account *v1alpha1.MeshiAccount
		mods    []func(*v1alpha1.MeshiHost)
		body    map[string]any
		status  int
		part    string
	}{
		{"goes through", robotAccount(rescueKey), nil, rescueBody("robot-main-1"), http.StatusAccepted, ""},
		{"acquisition on", robotAccount(rescueKey, acquiring(true)), []func(*v1alpha1.MeshiHost){acquired(v1alpha1.AcquiredFailed, "")}, rescueBody("robot-main-1"), http.StatusAccepted, ""},
		{"no confirm", robotAccount(rescueKey), nil, map[string]any{"action": "acquire-rescue"}, http.StatusUnprocessableEntity, "confirm: type the host's name to confirm (robot-main-1)"},
		{"the server's name", robotAccount(rescueKey), nil, rescueBody("worker-1"), http.StatusUnprocessableEntity, "confirm: type the host's name to confirm (robot-main-1)"},
		{"spaces", robotAccount(rescueKey), nil, rescueBody(" robot-main-1 "), http.StatusUnprocessableEntity, "confirm: "},
		{"parameters", robotAccount(rescueKey), nil, withParams, http.StatusUnprocessableEntity, "params.note: acquire-rescue takes no parameter note (it takes then and hard)"},
		{"then of no kind", robotAccount(rescueKey), nil, rescueThen("stay"), http.StatusUnprocessableEntity, `params.then: "stay" is neither wait nor back`},
		{"then without a word", robotAccount(rescueKey), nil, rescueThen(""), http.StatusUnprocessableEntity, `params.then: "" is neither wait nor back`},
		{"then in capitals", robotAccount(rescueKey), nil, rescueThen("Wait"), http.StatusUnprocessableEntity, `params.then: "Wait" is neither wait nor back`},
		{"hard is false", robotAccount(rescueKey), nil, rescueParams(map[string]string{"hard": "false"}), http.StatusUnprocessableEntity, `params.hard: "false" is not true: leave it out not to allow the reset`},
		{"hard without a word", robotAccount(rescueKey), nil, rescueParams(map[string]string{"hard": ""}), http.StatusUnprocessableEntity, `params.hard: "" is not true`},
		{"hard in capitals", robotAccount(rescueKey), nil, rescueParams(map[string]string{"then": "wait", "hard": "True"}), http.StatusUnprocessableEntity, `params.hard: "True" is not true`},
		{"claimed", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){claimed}, rescueBody("robot-main-1"), http.StatusConflict, "is claimed by meshimachine clusters/md-0-abc; acquire-rescue never runs on a claimed host"},
		{"claimed, with force", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){claimed}, forced, http.StatusConflict, "acquire-rescue never runs on a claimed host"},
		{"left alone", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){held(v1alpha1.HoldInUse)}, rescueBody("robot-main-1"), http.StatusConflict, "bob left worker-1 alone: it is in use. Release it first"},
		{"left alone, with force", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){held(v1alpha1.HoldInUse)}, forced, http.StatusConflict, "bob left worker-1 alone: it is in use. Release it first"},
		{"held for a reason of a later version", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){held("Rented")}, rescueBody("robot-main-1"), http.StatusConflict, "worker-1 is held by bob (Rented); release it first"},
		{"held after an install", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){held(v1alpha1.HoldInstall)}, rescueBody("robot-main-1"), http.StatusAccepted, ""},
		{"held after an install that is done", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){installed(v1alpha1.InstallSucceeded)}, rescueBody("robot-main-1"), http.StatusAccepted, ""},
		{
			"held after an install that may have half-written the disks", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){installed(v1alpha1.InstallFailed)}, forced, http.StatusConflict,
			"the disks of worker-1 may be half-written by an install, and acquire-rescue would start the server from them: install again, or release it first",
		},
		{"missing", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse }}, rescueBody("robot-main-1"), http.StatusConflict, "meshiaccount default/robot-main does not list the server of meshihost default/robot-main-1; acquire-rescue needs it listed"},
		{"archived", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){archived("returned")}, rescueBody("robot-main-1"), http.StatusConflict, "archived"},
		{"another operation", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){request(v1alpha1.ActionRefresh)}, rescueBody("robot-main-1"), http.StatusConflict, "refresh"},
		{"paused", robotAccount(rescueKey, func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true }), nil, rescueBody("robot-main-1"), http.StatusConflict, "is paused"},
		{"no SSH settings", robotAccount(), nil, rescueBody("robot-main-1"), http.StatusUnprocessableEntity, "action: acquire-rescue needs the account's SSH key"},
		{
			"a password only", robotAccount(func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-ssh-password"}}
			}), nil, rescueBody("robot-main-1"), http.StatusUnprocessableEntity, "a password does not open one",
		},
		{
			"Hetzner Cloud", robotAccount(rescueKey, func(a *v1alpha1.MeshiAccount) { a.Spec.Type = v1alpha1.ProviderHetznerCloud }), nil,
			rescueBody("robot-main-1"), http.StatusUnprocessableEntity, `Hetzner Cloud reports no host key for its rescue system: turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`,
		},
		{
			"Hetzner Cloud that trusts the first key", robotAccount(rescueKey, func(a *v1alpha1.MeshiAccount) {
				a.Spec.Type, a.Spec.Inspection.PasswordToNewHostKey = v1alpha1.ProviderHetznerCloud, true
			}), nil, rescueBody("robot-main-1"), http.StatusAccepted, "",
		},
		{"no IPv4", robotAccount(rescueKey), []func(*v1alpha1.MeshiHost){func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "" }}, rescueBody("robot-main-1"), http.StatusUnprocessableEntity, "needs an IPv4 address"},
		{
			"no rescue system", robotAccount(rescueKey, func(a *v1alpha1.MeshiAccount) { a.Status.Capabilities = []string{"inventory", "power"} }), nil,
			rescueBody("robot-main-1"), http.StatusUnprocessableEntity, "acquire-rescue needs the rescue capability",
		},
		{
			"no power", robotAccount(rescueKey, func(a *v1alpha1.MeshiAccount) { a.Status.Capabilities = []string{"inventory", "rescue"} }), nil,
			rescueBody("robot-main-1"), http.StatusUnprocessableEntity, "acquire-rescue needs the power capability",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, tt.account, robotHost("1", tt.mods...))
			before := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]
			rec := e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", tt.body)
			after := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]
			if tt.status == http.StatusAccepted {
				expectStatus(t, rec, tt.status)
				return
			}
			code := CodeConflict
			if tt.status == http.StatusUnprocessableEntity {
				code = CodeInvalid
			}
			expectError(t, rec, tt.status, code, tt.part)
			if after != before {
				t.Errorf("a refused action left the request %s", after)
			}
		})
	}
}

// TestConfirmIgnored: the other actions take a confirm and do not ask for
// one.
func TestConfirmIgnored(t *testing.T) {
	for _, body := range []map[string]any{{"action": "reset"}, {"action": "reset", "confirm": "anything"}} {
		e := newEnv(t, robotAccount(), robotHost("1"))
		expectStatus(t, e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", body), http.StatusAccepted)
	}
}

// TestKeyChangeDuringAcquireRescue: the account's key stays while an
// acquire-rescue of one of its hosts is under way or cleaning up; everything else
// of the account changes. Moves that wait for their turns keep nothing: they take
// the key that the account has when they start.
func TestKeyChangeDuringAcquireRescue(t *testing.T) {
	const path = "/api/v1/accounts/default/robot-main"
	underWay := running(v1alpha1.ActionAcquireRescue, v1alpha1.StepCollect)
	cleaning := func(h *v1alpha1.MeshiHost) {
		running(v1alpha1.ActionAcquireRescue, v1alpha1.StepBootBack)(h)
		h.Status.LastOperation.Cleanup = &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupFailed, Message: "x", Steps: []string{v1alpha1.StepBootBack}, StartedAt: mtime(t0)}
	}
	ended := func(h *v1alpha1.MeshiHost) {
		underWay(h)
		h.Status.LastOperation.State, h.Status.LastOperation.FinishedAt = v1alpha1.OperationSucceeded, mtime(t0)
	}
	ownKey := func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "old-key"}}
	}
	changes := map[string]struct {
		method, path string
		body         any
	}{
		"a given key":      {http.MethodPatch, path, map[string]any{"inspection": map[string]any{"sshPrivateKey": testKey(t, "")}}},
		"another secret":   {http.MethodPatch, path, json.RawMessage(`{"inspection":{"existingSecret":"my-key"}}`)},
		"a password alone": {http.MethodPatch, path, json.RawMessage(`{"inspection":{"sshPrivateKey":null,"password":"` + sshPassword1 + `"}}`)},
		"no inspection":    {http.MethodPatch, path, json.RawMessage(`{"inspection":null}`)},
		"a new key":        {http.MethodPost, path + "/ssh-key", nil},
	}
	for _, tt := range []struct {
		name    string
		host    *v1alpha1.MeshiHost
		refused bool
	}{
		{"requested", robotHost("1", request(v1alpha1.ActionAcquireRescue)), false},
		{"waiting for its turn", robotHost("1", func(h *v1alpha1.MeshiHost) {
			asksToWait(v1alpha1.ThenWait, t0)(h)
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: stepsID, Action: v1alpha1.ActionAcquireRescue, State: v1alpha1.OperationPending}
		}), false},
		{"requested while another one runs", robotHost("1", running(v1alpha1.ActionAcquireRescue, v1alpha1.StepCollect), func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation.ID = "another"
		}, asksToWait(v1alpha1.ThenWait, t0)), true},
		{"under way", robotHost("1", underWay), true},
		{"cleaning up", robotHost("1", cleaning), true},
		{"ended", robotHost("1", ended), false},
		{"another action", robotHost("1", request(v1alpha1.ActionAcquire)), false},
		{"another account's host", robotHost("1", underWay, func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "robot-2" }), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for name, change := range changes {
				e := newEnv(t, robotAccount(ownKey), tt.host.DeepCopy())
				before := e.getAccount(ns, "robot-main")
				rec := e.admin(change.method, change.path, change.body)
				if !tt.refused {
					if rec.Code != http.StatusOK {
						t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
					}
					continue
				}
				expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/robot-main has acquire-rescue under way on robot-main-1; wait for it or cancel it")
				if after := e.getAccount(ns, "robot-main"); !reflect.DeepEqual(after.Spec, before.Spec) {
					t.Errorf("%s: a refused change left %+v", name, after.Spec.Inspection)
				}
				if _, ok := e.getSecret(ns, "robot-main-ssh"); ok {
					t.Errorf("%s: a refused change wrote a key", name)
				}
			}
			// what leaves the key alone goes through
			for _, body := range []string{
				`{"description":"spare"}`, `{"acquisition":{"enabled":true}}`, `{"inspection":{"user":"meshi","port":2222}}`, `{"inspection":{"password":"` + sshPassword1 + `"}}`,
			} {
				e := newEnv(t, robotAccount(ownKey), tt.host.DeepCopy())
				if rec := e.admin(http.MethodPatch, path, json.RawMessage(body)); rec.Code != http.StatusOK {
					t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
				}
			}
		})
	}
}

// TestKeysAtISP: the keys meshi registered at the ISP, in the account's
// answer; an empty list without one. A record's way shows in the host's.
func TestKeysAtISP(t *testing.T) {
	e := newEnv(t, robotAccount(func(a *v1alpha1.MeshiAccount) {
		for i := range 2 {
			a.Status.KeysAtISP = append(a.Status.KeysAtISP, v1alpha1.KeyAtISP{
				FingerprintMD5: fmt.Sprintf("0%d:aa", i), FingerprintSHA256: fmt.Sprintf("SHA256:%d", i), Name: "meshi-default-robot-main", RegisteredAt: mtime(t0),
			})
		}
	}), cloudAccount(ns, "cloud-main"), robotHost("1", func(h *v1alpha1.MeshiHost) {
		h.Status.Acquisition = &v1alpha1.HostAcquisition{Result: v1alpha1.AcquisitionAcquired, Via: v1alpha1.AcquiredViaRescue}
	}))
	rec := e.admin(http.MethodGet, "/api/v1/accounts/default/robot-main", nil)
	expectStatus(t, rec, http.StatusOK)
	got := decode[Account](t, rec).KeysAtISP
	want := KeyAtISP{FingerprintMD5: "01:aa", FingerprintSHA256: "SHA256:1", Name: "meshi-default-robot-main", RegisteredAt: &t0}
	if len(got) != 2 || got[1].RegisteredAt == nil || !got[1].RegisteredAt.Equal(t0) {
		t.Fatalf("keys %+v", got)
	}
	if got[1].RegisteredAt = &t0; got[1] != want {
		t.Errorf("key %+v, want %+v", got[1], want)
	}
	rec = e.admin(http.MethodGet, "/api/v1/accounts/default/cloud-main", nil)
	expectStatus(t, rec, http.StatusOK)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || string(raw["keysAtISP"]) != "[]" {
		t.Errorf("keysAtISP %s without a key (%v)", raw["keysAtISP"], err)
	}
	rec = e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-1", nil)
	expectStatus(t, rec, http.StatusOK)
	if a := decode[HostDetail](t, rec).AcquisitionRecord; a == nil || a.Via != "rescue" {
		t.Errorf("record %+v", a)
	}
}
