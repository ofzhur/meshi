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
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// byMachine is the name under which the machine that claims a host here asks for its
// install.
const byMachine = "machine:clusters/first-abc"

// ofCluster has that machine have the host.
func ofCluster(h *v1alpha1.MeshiHost) {
	h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "first-abc"}
	h.Status.Phase = v1alpha1.ComputePhase(h)
}

// clusterAsks has the machine ask for an install of the host.
func clusterAsks(h *v1alpha1.MeshiHost) {
	h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{
		ID: stepsID, Action: v1alpha1.ActionInstall, RequestedBy: byMachine, RequestedAt: t0,
		Params: map[string]string{v1alpha1.ParamProfile: "talos-1.15", v1alpha1.ParamHostname: "first-abc"},
	}.String()}
}

// clusterInstalls has that install run, at a step.
func clusterInstalls(h *v1alpha1.MeshiHost) {
	clusterAsks(h)
	h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, OperationID: stepsID, By: byMachine, At: mtime(t0)}
	h.Status.LastOperation = &v1alpha1.OperationStatus{ID: stepsID, Action: v1alpha1.ActionInstall, RequestedBy: byMachine, State: v1alpha1.OperationRunning, Step: v1alpha1.StepRunInstaller}
}

// clusterFailed is a host that such an install left half-written.
func clusterFailed(h *v1alpha1.MeshiHost) {
	h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, OperationID: stepsID, By: byMachine, At: mtime(t0)}
	h.Status.LastOperation = &v1alpha1.OperationStatus{ID: stepsID, Action: v1alpha1.ActionInstall, RequestedBy: byMachine, State: v1alpha1.OperationFailed, Message: "run-installer of install failed"}
	h.Status.Installs = []v1alpha1.HostInstall{{OperationID: stepsID, By: byMachine, Profile: "talos-1.15", Hostname: "first-abc", State: v1alpha1.InstallFailed}}
}

// TestNobodyIsAMachine: whatever a user, a token's holder or whoever a proxy names is
// called, no request that the API writes is in the name of a cluster's machine. Nor
// can the body of one say who asks.
func TestNobodyIsAMachine(t *testing.T) {
	names := []string{byMachine, "machine:", "machine", "clusters/first-abc"}
	asked := func(t *testing.T, e *testEnv, rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		expectStatus(t, rec, http.StatusAccepted)
		req, err := v1alpha1.ParseOperationRequest(e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation])
		if err != nil {
			t.Fatal(err)
		}
		if req.RequestedBy != want || v1alpha1.ForMachine(req.RequestedBy) || v1alpha1.AskedByConsumer(e.getHost(ns, stepsHost), req.RequestedBy) {
			t.Errorf("asked for by %q, want %q", req.RequestedBy, want)
		}
	}
	refresh := map[string]any{"action": "refresh"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			ts := newTestSessions()
			ts.add("s-1", name, authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("1", ofCluster))
			asked(t, e, e.as("s-1", http.MethodPost, actionsOf(stepsHost), refresh), "user:"+name)

			e = newEnvWith(t, envConfig{opts: func(o *Options) {
				o.AuthMode, o.TokensDir, o.ProxyUserHeader, o.TrustedProxies = AuthModeNone, "", "X-Auth-Request-Email", []string{"10.0.0.0/8"}
			}}, robotAccount(), robotHost("1", ofCluster))
			for remote, want := range map[string]string{"10.1.2.3:5000": "proxy:" + name, "192.0.2.9:5000": authz.NameAnonymous} {
				h := e.getHost(ns, stepsHost)
				h.Annotations = nil
				if err := e.client.Update(context.Background(), h); err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, actionsOf(stepsHost), jsonReader(t, refresh))
				req.RemoteAddr = remote
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(CSRFHeader, "1")
				req.Header.Set("X-Auth-Request-Email", name)
				asked(t, e, serve(e, req), want)
			}
		})
	}
	e := newEnv(t, robotAccount(), robotHost("1", ofCluster))
	asked(t, e, e.admin(http.MethodPost, actionsOf(stepsHost), refresh), "token:admin")
	for _, field := range []string{"requestedBy", "by", "id"} {
		e := newEnv(t, robotAccount(), robotHost("1", ofCluster))
		expectError(t, e.admin(http.MethodPost, actionsOf(stepsHost), map[string]any{"action": "refresh", field: byMachine}), http.StatusBadRequest, CodeBadRequest, `unknown field "`+field+`"`)
		if v, ok := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]; ok {
			t.Errorf("a refused body left the request %s", v)
		}
	}
}

func actionsOf(host string) string { return "/api/v1/hosts/" + ns + "/" + host + "/actions" }

// TestClusterInstallIsNobodysElse: on a host that a cluster claimed, an admin neither
// installs nor releases, holds, decides, archives or deletes, with force either: not before
// the cluster's install, nor while it runs, nor once it left the server held.
func TestClusterInstallIsNobodysElse(t *testing.T) {
	const claimedBy = "claimed by meshimachine clusters/first-abc"
	for state, mods := range map[string][]func(*v1alpha1.MeshiHost){
		"claimed":        {ofCluster},
		"requested":      {ofCluster, clusterAsks},
		"it runs":        {ofCluster, clusterInstalls},
		"it left a hold": {ofCluster, clusterFailed},
	} {
		busy := state == "requested" || state == "it runs"
		for what, body := range map[string]map[string]any{
			"install":        installBody("", nil),
			"acquire-rescue": {"action": "acquire-rescue", "confirm": hostName},
			"release":        {"action": "release"},
			"hold":           {"action": "hold"},
		} {
			for _, force := range []bool{false, true} {
				t.Run(state+", "+what+map[bool]string{true: ", with force"}[force], func(t *testing.T) {
					h, kept := decisionHost(t, inspecttest.DisksEmpty, mods...)
					e := newEnv(t, h, kept, robotAccount(withKey))
					body["force"] = force
					rec := e.admin(http.MethodPost, actionsPath, body)
					expectStatus(t, rec, http.StatusConflict)
					msg := decode[errorBody](t, rec).Error.Message
					if !strings.Contains(msg, claimedBy) && !(busy && strings.Contains(msg, "install")) {
						t.Errorf("the message is %q", msg)
					}
					if got := e.getHost(ns, hostName); !equality.Semantic.DeepEqual(got.Spec, h.Spec) || got.Annotations[v1alpha1.AnnotationOperation] != h.Annotations[v1alpha1.AnnotationOperation] {
						t.Errorf("it changed the host: %+v, %v", got.Spec, got.Annotations)
					}
				})
			}
		}
	}
}

// TestLoginOnAClusterInstall: nobody confirms a host key for a server that is being
// installed for a cluster, or that such an install left half-written: with a login of any
// kind, and also where the claim came after the request was read. Before the install and
// after one that went through a claimed host takes a login as any other.
func TestLoginOnAClusterInstall(t *testing.T) {
	password := map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")}
	key := map[string]any{"auth": "Key", "sshPrivateKey": testKey(t, "")}
	succeeded := func(h *v1alpha1.MeshiHost) {
		clusterFailed(h)
		h.Spec.Hold = nil
		h.Status.LastOperation.State, h.Status.Installs[0].State = v1alpha1.OperationSucceeded, v1alpha1.InstallSucceeded
	}
	const refusal = "worker-2345678 is being installed for meshimachine clusters/first-abc, or such an install did not finish: nobody confirms a host key for it"
	for _, tc := range []struct {
		name      string
		mods      []func(*v1alpha1.MeshiHost)
		meanwhile func(*v1alpha1.MeshiHost)
		refused   bool
	}{
		{name: "claimed", mods: []func(*v1alpha1.MeshiHost){ofCluster}},
		{name: "it went through", mods: []func(*v1alpha1.MeshiHost){ofCluster, succeeded}},
		{name: "it left a hold, and the claim is gone", mods: []func(*v1alpha1.MeshiHost){clusterFailed}},
		{name: "requested", mods: []func(*v1alpha1.MeshiHost){ofCluster, clusterAsks}, refused: true},
		{name: "it runs", mods: []func(*v1alpha1.MeshiHost){ofCluster, clusterInstalls}, refused: true},
		{name: "it left a hold", mods: []func(*v1alpha1.MeshiHost){ofCluster, clusterFailed}, refused: true},
		{name: "it left a hold, meanwhile", meanwhile: func(h *v1alpha1.MeshiHost) { ofCluster(h); clusterFailed(h) }, refused: true},
	} {
		for auth, body := range map[string]map[string]any{"a password": password, "a key": key} {
			t.Run(tc.name+", "+auth, func(t *testing.T) {
				done := tc.meanwhile == nil
				funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if h, ok := obj.(*v1alpha1.MeshiHost); ok && !done {
						done = true
						fresh := &v1alpha1.MeshiHost{}
						if err := c.Get(ctx, client.ObjectKeyFromObject(h), fresh); err != nil {
							return err
						}
						tc.meanwhile(fresh)
						if err := c.Update(ctx, fresh); err != nil {
							return err
						}
					}
					return c.Patch(ctx, obj, patch, opts...)
				}}
				e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", append([]func(*v1alpha1.MeshiHost){withUID("uid-host")}, tc.mods...)...))
				rec := e.admin(http.MethodPut, loginPath, body)
				if !tc.refused {
					expectStatus(t, rec, http.StatusOK)
					return
				}
				expectError(t, rec, http.StatusConflict, CodeConflict)
				if got := decode[errorBody](t, rec).Error.Message; got != refusal {
					t.Errorf("message %q, want %q", got, refusal)
				}
				if h := e.getHost(ns, loginHost); h.Spec.Login != nil {
					t.Errorf("a refused login is there: %+v", h.Spec.Login)
				}
				nowhere(t, e, []string{hostPassword}, rec)
				if got := secretText(e, ns); got != "none" {
					t.Errorf("a refused login left the Secret %s", got)
				}
			})
		}
	}
}

// TestCancelAClusterInstall: withdrawing the cluster's request or cancelling its install
// needs hosts.force; whoever installs their own systems does not have that.
func TestCancelAClusterInstall(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	for state, mod := range map[string]func(*v1alpha1.MeshiHost){"requested": clusterAsks, "it runs": clusterInstalls} {
		for session, may := range map[string]bool{"s-alice": false, "s-root": true} {
			t.Run(state+", "+session, func(t *testing.T) {
				e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("1", ofCluster, mod))
				rec := e.as(session, http.MethodDelete, cancelPath(stepsID), nil)
				_, asked := e.getHost(ns, stepsHost).Annotations[v1alpha1.AnnotationOperation]
				if may {
					expectStatus(t, rec, http.StatusAccepted)
				} else {
					expectError(t, rec, http.StatusForbidden, CodeForbidden)
					if d := decode[errorBody](t, rec).Error; d.Permission != string(authz.HostsForce) {
						t.Errorf("permission %q", d.Permission)
					}
				}
				if asked == may {
					t.Errorf("the request is there: %v", asked)
				}
			})
		}
	}
}

// TestClusterInstallAnswers: the API says of a claimed host that is held for its install
// both, and who asked for that.
func TestClusterInstallAnswers(t *testing.T) {
	for state, mod := range map[string]func(*v1alpha1.MeshiHost){"requested": clusterAsks, "it runs": clusterInstalls, "it left a hold": clusterFailed} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t, robotAccount(), robotHost("1", ofCluster, mod))
			rec := e.admin(http.MethodGet, hostOnePath, nil)
			expectStatus(t, rec, http.StatusOK)
			h := decode[Host](t, rec)
			if h.Phase != string(v1alpha1.HostClaimed) || h.Consumer == nil {
				t.Errorf("the host is %s, claimed by %+v", h.Phase, h.Consumer)
			}
			if (h.Hold != nil) != (state != "requested") || h.Hold != nil && (h.Hold.By != byMachine || h.Hold.Reason != v1alpha1.HoldInstall) {
				t.Errorf("hold %+v", h.Hold)
			}
			if !strings.Contains(rec.Body.String(), `"requestedBy":"`+byMachine+`"`) {
				t.Errorf("nothing says who asked: %s", rec.Body)
			}
		})
	}
}

// TestClusterLeftDecision: a cluster's machine made the decision of the account's rule its
// own, or installed with one that a person had freed the disks with, and the claim is gone.
// A person's install goes by the first only while the server waits in the rescue system, and
// by the second never.
func TestClusterLeftDecision(t *testing.T) {
	const elsewhere, used = "only while the server waits in the rescue system: decide about its disks", "was installed with this decision already: look at it and decide again"
	waits := waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "meshi")
	runs := func(h *v1alpha1.MeshiHost) {
		waits(h)
		h.Status.Waiting.State = v1alpha1.WaitingNotThere
	}
	installed := func(state v1alpha1.InstallState) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			runs(h)
			h.Status.Installs = []v1alpha1.HostInstall{{OperationID: stepsID, By: byMachine, Profile: "talos-1.15", Hostname: "first-abc", State: state}}
		}
	}
	free := func(d *v1alpha1.DiskDecision) { d.Free = true }
	usedBy := func(d *v1alpha1.DiskDecision) { d.Free, d.UsedBy = true, stepsID }
	for name, tc := range map[string]struct {
		by     string
		change func(*v1alpha1.DiskDecision)
		host   func(*v1alpha1.MeshiHost)
		why    string
		lose   bool
	}{
		"the rule's, and it waits":              {by: byMachine, host: waits},
		"the rule's, and its own system runs":   {by: byMachine, host: runs, why: elsewhere},
		"a person's, and its own system runs":   {by: "user:anna", change: free, host: runs, lose: true},
		"a person's, and the cluster's is on":   {by: "user:anna", change: usedBy, host: installed(v1alpha1.InstallSucceeded), why: used},
		"a person's, and the installer stopped": {by: "user:anna", change: usedBy, host: installed(v1alpha1.InstallFailed), lose: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, kept := decisionHost(t, inspecttest.DisksOldSystem, tc.host)
			dec := decidedBy(t, kept, tc.by, t0.Add(-time.Minute), func(d *v1alpha1.DiskDecision) {
				if tc.change != nil {
					tc.change(d)
				}
			})
			e := newEnv(t, robotAccount(rescueKey), h, kept)
			for _, params := range []map[string]string{{v1alpha1.ParamDecision: dec.Hash}, nil} {
				err := e.srv.checkInstallDisks(t.Context(), e.getHost(ns, hostName), params)
				if (err == nil) != (tc.why == "" && params != nil) || params != nil && err != nil && !strings.Contains(err.Error(), tc.why) {
					t.Errorf("an install with %v: %v", params, err)
				}
			}
			d := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil))
			if (d.Condition.Status == "True") != (tc.change != nil && tc.why == "") || (d.Condition.Reason == v1alpha1.DisksFreeChanged) != (tc.why == used) || d.NothingToLose != tc.lose {
				t.Errorf("condition %+v, nothing to lose %t", d.Condition, d.NothingToLose)
			}
		})
	}
}
