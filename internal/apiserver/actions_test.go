// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/provider"
	corev1 "k8s.io/api/core/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// TestActionTable checks that every action's permission is one of the
// API's and every capability one of ump's.
func TestActionTable(t *testing.T) {
	caps := []provider.Capability{provider.CapDescribe, provider.CapPower, provider.CapRescue, provider.CapReverseDNS}
	for _, action := range v1alpha1.Actions {
		perm := actionPermission(action)
		if !perm.Valid() || (perm != authz.HostsOperate && perm != authz.HostsUpdate && perm != authz.HostsInstall) {
			t.Errorf("%s needs permission %q", action, perm)
		}
		info, _ := lookupAction(action)
		for _, c := range info.Capabilities {
			if !slices.Contains(caps, provider.Capability(c)) {
				t.Errorf("%s needs capability %q, which ump does not name", action, c)
			}
		}
	}
	if got := actionPermission(v1alpha1.ActionSetRDNS); got != authz.HostsUpdate {
		t.Errorf("set-rdns needs %q, want hosts.update", got)
	}
	if info, _ := lookupAction(v1alpha1.ActionSetRDNS); !slices.Equal(info.Capabilities, []string{string(provider.CapReverseDNS)}) {
		t.Errorf("set-rdns needs capabilities %q, want rdns", info.Capabilities)
	}
	if got := actionPermission(v1alpha1.ActionAcquireRescue); got != authz.HostsUpdate {
		t.Errorf("acquire-rescue needs %q, want hosts.update", got)
	}
	if got := actionPermission(v1alpha1.ActionReset); got != authz.HostsOperate {
		t.Errorf("reset needs %q, want hosts.operate", got)
	}
	// The built-in roles that hold hosts.operate hold hosts.update and
	// hosts.install too: whoever may ask for one action may ask for all.
	for _, d := range authz.Roles() {
		if d.Name.Has(authz.HostsOperate) && (!d.Name.Has(authz.HostsUpdate) || !d.Name.Has(authz.HostsInstall)) {
			t.Errorf("role %s holds hosts.operate without hosts.update or hosts.install", d.Name)
		}
	}
}

func TestSetRDNSAction(t *testing.T) {
	withPTRs := func(h *v1alpha1.MeshiHost) {
		h.Status.ReverseDNS = []v1alpha1.PTRRecord{
			{Address: "192.0.2.17", Name: "worker-1.example.com"},
			{Address: "203.0.113.21", Name: "extra.example.com"},
		}
	}
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
	}
	setRDNS := func(params any) map[string]any {
		return map[string]any{"action": "set-rdns", "params": params}
	}
	tests := []struct {
		name    string
		account *v1alpha1.MeshiAccount
		host    *v1alpha1.MeshiHost
		body    any
		token   string
		status  int
		code    string
		part    string
		params  map[string]string
	}{
		{"IPv4", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17", "name": "worker-1.example.com."}), adminToken,
			http.StatusAccepted, "", "", map[string]string{"ip": "192.0.2.17", "name": "worker-1.example.com"}},
		{"IPv6 in the prefix", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "2001:DB8:10:7::1", "name": "worker-1.example.com"}), adminToken,
			http.StatusAccepted, "", "", map[string]string{"ip": "2001:db8:10:7::1", "name": "worker-1.example.com"}},
		{"remove", robotAccount(), robotHost("1", withPTRs), setRDNS(map[string]string{"ip": "192.0.2.17", "name": ""}), adminToken,
			http.StatusAccepted, "", "", map[string]string{"ip": "192.0.2.17", "name": ""}},
		{"address of an entry", robotAccount(), robotHost("1", withPTRs), setRDNS(map[string]string{"ip": "203.0.113.21", "name": "mail.example.com"}), adminToken,
			http.StatusAccepted, "", "", map[string]string{"ip": "203.0.113.21", "name": "mail.example.com"}},
		{"claimed host", robotAccount(), robotHost("1", claimed), setRDNS(map[string]string{"ip": "192.0.2.17", "name": "worker-1.example.com"}), adminToken,
			http.StatusAccepted, "", "", map[string]string{"ip": "192.0.2.17", "name": "worker-1.example.com"}},
		{"not the host's address", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.18", "name": "worker-1.example.com"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.ip: 192.0.2.18 is not one of the public addresses of meshihost default/robot-main-1 (192.0.2.17, 2001:db8:10:7::/64)", nil},
		{"outside the prefix", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "2001:db8:10:8::1", "name": "worker-1.example.com"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.ip: 2001:db8:10:8::1 is not one of", nil},
		{"no address", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "worker-1", "name": "worker-1.example.com"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, `params.ip: "worker-1" is no IP address`, nil},
		{"bad name", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17", "name": "worker_1.example.com"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.name: ", nil},
		{"single label", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17", "name": "worker-1"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.name: \"worker-1\" is no fully qualified host name", nil},
		{"no name", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.name: is required", nil},
		{"no params", robotAccount(), robotHost("1"), map[string]any{"action": "set-rdns"}, adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.ip: is required; params.name: is required", nil},
		{"unknown param", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17", "name": "a.example.com", "ttl": "60"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.ttl: set-rdns takes no parameter ttl (it takes ip and name)", nil},
		{"control characters", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17", "name": "a.example.com\n"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.name: must be text without control characters", nil},
		{"too long", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17", "name": strings.Repeat("a", 300)}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params.name: is longer than 256 bytes", nil},
		{"not text", robotAccount(), robotHost("1"), setRDNS(map[string]any{"ip": "192.0.2.17", "name": 1}), adminToken,
			http.StatusBadRequest, CodeBadRequest, "params", nil},
		{"no rdns capability", robotAccount(func(a *v1alpha1.MeshiAccount) { a.Status.Capabilities = []string{"inventory", "describe", "power"} }), robotHost("1"),
			setRDNS(map[string]string{"ip": "192.0.2.17", "name": "worker-1.example.com"}), adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "set-rdns needs the rdns capability", nil},
		{"viewer", robotAccount(), robotHost("1"), setRDNS(map[string]string{"ip": "192.0.2.17", "name": "worker-1.example.com"}), viewerToken,
			http.StatusForbidden, CodeForbidden, "viewer", nil},
		{"params for refresh", robotAccount(), robotHost("1"), map[string]any{"action": "refresh", "params": map[string]string{"ip": "192.0.2.17"}}, adminToken,
			http.StatusUnprocessableEntity, CodeInvalid, "params: refresh takes no parameters", nil},
		{"empty params for refresh", robotAccount(), robotHost("1"), map[string]any{"action": "refresh", "params": map[string]string{}}, adminToken,
			http.StatusAccepted, "", "", nil},
		{"null params for refresh", robotAccount(), robotHost("1"), map[string]any{"action": "refresh", "params": nil}, adminToken,
			http.StatusAccepted, "", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, tt.account, tt.host)
			rec := e.do(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", tt.token, tt.body)
			h := e.getHost("default", "robot-main-1")
			if tt.code != "" {
				expectError(t, rec, tt.status, tt.code, tt.part)
				if a, ok := h.Annotations[v1alpha1.AnnotationOperation]; ok {
					t.Errorf("a refused action left the request %s", a)
				}
				return
			}
			expectStatus(t, rec, tt.status)
			req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation])
			if err != nil {
				t.Fatalf("annotation: %v", err)
			}
			if !maps.Equal(req.Params, tt.params) || (tt.params == nil && req.Params != nil) {
				t.Errorf("params %#v, want %#v", req.Params, tt.params)
			}
			if tt.params == nil && strings.Contains(h.Annotations[v1alpha1.AnnotationOperation], "params") {
				t.Errorf("annotation %s has params", h.Annotations[v1alpha1.AnnotationOperation])
			}
		})
	}
}

// TestActionAuditDetails checks that api.write records what was asked:
// the action, force and the parameters, whatever the outcome.
func TestActionAuditDetails(t *testing.T) {
	path := "/api/v1/hosts/default/robot-main-1/actions"
	tests := []struct {
		name   string
		body   any
		status int
		want   map[string]string
		absent []string
	}{
		{"set-rdns", map[string]any{"action": "set-rdns", "params": map[string]string{"ip": "2001:DB8:10:7::1", "name": "worker-1.example.com."}},
			http.StatusAccepted, map[string]string{"action": "set-rdns", "force": "false", "params": `{"ip":"2001:db8:10:7::1","name":"worker-1.example.com"}`}, nil},
		{"forced reset", map[string]any{"action": "reset", "force": true},
			http.StatusAccepted, map[string]string{"action": "reset", "force": "true"}, []string{"params"}},
		{"refused address", map[string]any{"action": "set-rdns", "params": map[string]string{"ip": "192.0.2.99", "name": "x.example.com"}},
			http.StatusUnprocessableEntity, map[string]string{"action": "set-rdns", "force": "false", "params": `{"ip":"192.0.2.99","name":"x.example.com"}`}, nil},
		{"refused params", map[string]any{"action": "refresh", "params": map[string]string{"ip": "192.0.2.17"}},
			http.StatusUnprocessableEntity, map[string]string{"action": "refresh", "force": "false"}, []string{"params"}},
		{"unknown action", map[string]any{"action": "reinstall"},
			http.StatusUnprocessableEntity, map[string]string{}, []string{"action", "force", "params"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, robotAccount(), robotHost("1"))
			rec := e.do(http.MethodPost, path, adminToken, tt.body)
			expectStatus(t, rec, tt.status)
			writes := e.audit.Named(audit.APIWrite)
			if len(writes) != 1 {
				t.Fatalf("api.write events %+v, want one", writes)
			}
			d := writes[0].Details
			for k, v := range tt.want {
				if d[k] != v {
					t.Errorf("details[%s] = %q, want %q (details %v)", k, d[k], v, d)
				}
			}
			for _, k := range tt.absent {
				if _, ok := d[k]; ok {
					t.Errorf("details have %s: %v", k, d)
				}
			}
			if d["method"] != http.MethodPost || d["path"] != path {
				t.Errorf("details %v lost the method and path", d)
			}
		})
	}
}

// TestActionAuditDetailsRefused checks the details of a request that a
// permission of the action refuses: the checked params are there too, so
// the log shows which entry the caller tried to change; params that fail
// their checks are not, and a 403 still comes before their 422.
func TestActionAuditDetailsRefused(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	path := "/api/v1/hosts/default/robot-main-1/actions"
	for _, tt := range []struct {
		name   string
		body   map[string]any
		want   map[string]string
		absent []string
	}{
		{"valid params", map[string]any{"action": "set-rdns", "force": true, "params": map[string]string{"ip": "192.0.2.17", "name": "Mail.example.com."}},
			map[string]string{"action": "set-rdns", "force": "true", "params": `{"ip":"192.0.2.17","name":"Mail.example.com"}`}, nil},
		{"refused params", map[string]any{"action": "set-rdns", "force": true, "params": map[string]string{"ip": "192.0.2.17", "name": "bad_name.example.com"}},
			map[string]string{"action": "set-rdns", "force": "true"}, []string{"params"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("1"))
			rec := e.as("s-alice", http.MethodPost, path, tt.body)
			expectError(t, rec, http.StatusForbidden, CodeForbidden)
			if d := decode[errorBody](t, rec).Error; d.Permission != string(authz.HostsForce) {
				t.Errorf("permission %q, want %s", d.Permission, authz.HostsForce)
			}
			writes := e.audit.Named(audit.APIWrite)
			if len(writes) != 1 {
				t.Fatalf("api.write events %+v, want one", writes)
			}
			d := writes[0].Details
			for k, v := range tt.want {
				if d[k] != v {
					t.Errorf("details[%s] = %q, want %q (details %v)", k, d[k], v, d)
				}
			}
			for _, k := range tt.absent {
				if _, ok := d[k]; ok {
					t.Errorf("details have %s: %v", k, d)
				}
			}
			if a, ok := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]; ok {
				t.Errorf("a refused action left the request %s", a)
			}
		})
	}
}

// TestSetRDNSNeedsHostsUpdate checks the action's own permission on top of
// the route's: an operator may set the reverse DNS in its namespaces
// only.
func TestSetRDNSNeedsHostsUpdate(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-a"}})
	host := cloudHost("team-a", "cloud-a", "1")
	path := "/api/v1/hosts/team-a/" + host.Name + "/actions"
	body := map[string]any{"action": "set-rdns", "params": map[string]string{"ip": "198.51.100.23", "name": "edge-1.example.com"}}
	for _, tt := range []struct {
		name, session string
		status        int
		permission    string
	}{
		{"operator", "s-alice", http.StatusAccepted, ""},
		{"viewer", "s-carol", http.StatusForbidden, string(authz.HostsOperate)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, cloudAccount("team-a", "cloud-a"), host.DeepCopy())
			rec := e.as(tt.session, http.MethodPost, path, body)
			if tt.status != http.StatusAccepted {
				expectError(t, rec, tt.status, CodeForbidden)
				if d := decode[errorBody](t, rec).Error; d.Permission != tt.permission {
					t.Errorf("permission %q, want %q", d.Permission, tt.permission)
				}
				return
			}
			expectStatus(t, rec, tt.status)
			op := decode[OperationAnswer](t, rec).Operation
			if op.Action != v1alpha1.ActionSetRDNS || op.RequestedBy != "user:alice" {
				t.Errorf("operation %+v", op)
			}
		})
	}
}

// TestActionOwnPermission checks that the API asks for the permission the
// action table names, whatever it is: every built-in role that holds
// hosts.operate also holds hosts.update, so set-rdns alone cannot show
// it. With a table where refresh needs hosts.delete, an operator is
// refused and an admin is not.
func TestActionOwnPermission(t *testing.T) {
	orig := lookupAction
	t.Cleanup(func() { lookupAction = orig })
	lookupAction = func(action string) (v1alpha1.ActionInfo, bool) {
		info, ok := orig(action)
		if action == v1alpha1.ActionRefresh {
			info.Permission = string(authz.HostsDelete)
		}
		return info, ok
	}
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	path := "/api/v1/hosts/default/robot-main-1/actions"
	body := map[string]any{"action": "refresh"}
	for _, tt := range []struct {
		name, session string
		status        int
	}{
		{"operator", "s-alice", http.StatusForbidden},
		{"admin", "s-root", http.StatusAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("1"))
			rec := e.as(tt.session, http.MethodPost, path, body)
			_, annotated := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]
			if tt.status == http.StatusAccepted {
				expectStatus(t, rec, tt.status)
				if !annotated {
					t.Error("the accepted action left no request")
				}
				return
			}
			expectError(t, rec, tt.status, CodeForbidden)
			if d := decode[errorBody](t, rec).Error; d.Permission != string(authz.HostsDelete) {
				t.Errorf("permission %q, want %s", d.Permission, authz.HostsDelete)
			}
			if annotated {
				t.Error("a refused action left the request")
			}
			writes := e.audit.Named(audit.APIWrite)
			if len(writes) != 1 {
				t.Fatalf("api.write events %+v, want one", writes)
			}
			if d := writes[0].Details; d["action"] != "refresh" || d["force"] != "false" {
				t.Errorf("details %v, want action refresh and force false", d)
			}
		})
	}
}

// TestHostDetailReverseDNS checks the entries on the host's detail: an
// empty list for none.
func TestHostDetailReverseDNS(t *testing.T) {
	ptrs := []v1alpha1.PTRRecord{{Address: "192.0.2.17", Name: "worker-1.example.com"}, {Address: "2001:db8:10:7::1"}}
	e := newEnv(t, robotAccount(), robotHost("1", func(h *v1alpha1.MeshiHost) { h.Status.ReverseDNS = ptrs }), robotHost("2"))
	rec := e.do(http.MethodGet, "/api/v1/hosts/default/robot-main-1", adminToken, nil)
	expectStatus(t, rec, http.StatusOK)
	got := decode[HostDetail](t, rec).ReverseDNS
	want := []PTRRecord{{Address: "192.0.2.17", Name: "worker-1.example.com"}, {Address: "2001:db8:10:7::1"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("reverseDNS %+v, want %+v", got, want)
	}
	rec = e.do(http.MethodGet, "/api/v1/hosts/default/robot-main-2", adminToken, nil)
	expectStatus(t, rec, http.StatusOK)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["reverseDNS"]) != "[]" {
		t.Errorf("reverseDNS %s, want []", raw["reverseDNS"])
	}
}
