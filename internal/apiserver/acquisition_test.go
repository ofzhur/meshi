// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// acquired gives a host an Acquired condition.
func acquired(reason, message string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		status := metav1.ConditionTrue
		if slices.Contains([]string{v1alpha1.AcquiredWaiting, v1alpha1.AcquiredInProgress, v1alpha1.AcquiredFailed, v1alpha1.AcquiredRuledOut}, reason) {
			status = metav1.ConditionFalse
		}
		h.Status.Conditions = append(h.Status.Conditions, condition(v1alpha1.ConditionAcquired, status, reason, message))
		h.Status.Phase = v1alpha1.ComputePhase(h)
	}
}

func acquiring(on bool) func(*v1alpha1.MeshiAccount) {
	return func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: on} }
}

// TestCreateAccountAcquisition: left out, acquisition is what the
// server's default for new accounts says; given, it is what the request
// says; null writes no setting, which is as off.
func TestCreateAccountAcquisition(t *testing.T) {
	on, off := &v1alpha1.AcquisitionSpec{Enabled: true}, &v1alpha1.AcquisitionSpec{}
	for _, tt := range []struct {
		name  string
		flag  bool
		give  bool
		value any
		want  *v1alpha1.AcquisitionSpec
		audit string
	}{
		{"left out, default on", true, false, nil, on, "on"},
		{"left out, default off", false, false, nil, off, "off"},
		{"on", false, true, map[string]any{"enabled": true}, on, "on"},
		{"off", true, true, map[string]any{"enabled": false}, off, "off"},
		{"null", true, true, nil, nil, "off"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AcquisitionForNewAccounts = tt.flag }})
			body := map[string]any{"name": "cloud-main", "type": "hetzner-cloud", "credentials": map[string]string{"token": "cloud-token"}}
			if tt.give {
				body["acquisition"] = tt.value
			}
			rec := e.admin(http.MethodPost, "/api/v1/accounts", body)
			expectStatus(t, rec, http.StatusCreated)
			got := e.getAccount("default", "cloud-main").Spec.Acquisition
			if (got == nil) != (tt.want == nil) || got != nil && *got != *tt.want {
				t.Errorf("spec.acquisition %+v, want %+v", got, tt.want)
			}
			a := decode[Account](t, rec).Acquisition
			// one that sets nothing is off
			if a == nil || a.Enabled != (tt.want != nil && tt.want.Enabled) || a.EnabledSince != nil || a.NotAcquired != 0 || a.Rescue.Answered {
				t.Errorf("answer %+v", a)
			}
			evs := e.audit.Named(audit.APIWrite)
			if len(evs) != 1 || evs[0].Details["acquisition"] != tt.audit {
				t.Errorf("audit events %+v, want acquisition %s", evs, tt.audit)
			}
			info := decode[Info](t, e.admin(http.MethodGet, "/api/v1/info", nil))
			if info.AcquisitionDefault != tt.flag {
				t.Errorf("info.acquisitionDefault %v, want %v", info.AcquisitionDefault, tt.flag)
			}
		})
	}
}

// TestPatchAccountAcquisition: on, off and null; a patch without it
// leaves it; a setting without enabled is refused; it needs
// accounts.write.
func TestPatchAccountAcquisition(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-adam", "adam", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	ts.add("s-otto", "otto", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount())
	const path = "/api/v1/accounts/default/robot-main"
	for _, tt := range []struct {
		name  string
		body  string
		want  string // spec.acquisition as JSON
		audit string
	}{
		{"on", `{"acquisition": {"enabled": true}}`, `{"enabled":true}`, "on"},
		{"left out", `{"description": "spare"}`, `{"enabled":true}`, ""},
		{"off", `{"acquisition": {"enabled": false}}`, `{}`, "off"},
		{"null", `{"acquisition": null}`, `null`, "off"},
	} {
		before := len(e.audit.Named(audit.APIWrite))
		rec := e.as("s-adam", http.MethodPatch, path, json.RawMessage(tt.body))
		expectStatus(t, rec, http.StatusOK)
		if b, _ := json.Marshal(e.getAccount(ns, "robot-main").Spec.Acquisition); string(b) != tt.want {
			t.Errorf("%s: spec.acquisition %s, want %s", tt.name, b, tt.want)
		}
		if a := decode[Account](t, rec).Acquisition; a == nil || a.Enabled != (tt.want == `{"enabled":true}`) {
			t.Errorf("%s: answer %+v", tt.name, a)
		}
		evs := e.audit.Named(audit.APIWrite)[before:]
		if len(evs) != 1 || evs[0].Details["acquisition"] != tt.audit {
			t.Errorf("%s: audit events %+v, want acquisition %q", tt.name, evs, tt.audit)
		}
	}
	rec := e.as("s-adam", http.MethodPatch, path, json.RawMessage(`{"acquisition": {}}`))
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "acquisition.enabled")
	rec = e.as("s-otto", http.MethodPatch, path, json.RawMessage(`{"acquisition": {"enabled": true}}`))
	expectError(t, rec, http.StatusForbidden, CodeForbidden)
	if e.getAccount(ns, "robot-main").Spec.Acquisition != nil {
		t.Error("a refused patch changed the account")
	}
}

// acquisitionHosts are hosts of robot-main in every state, with those
// that count as not acquired first.
func acquisitionHosts() []client.Object {
	missing := func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse }
	return []client.Object{
		robotHost("1", acquired(v1alpha1.AcquiredWaiting, "the account has no SSH settings")),
		robotHost("2", acquired(v1alpha1.AcquiredInProgress, "")),
		robotHost("3", acquired(v1alpha1.AcquiredFailed, "connection refused")),
		robotHost("4", acquired(v1alpha1.AcquiredRuledOut, "the server has 1 disk, the provider names 2")),
		robotHost("5", acquired(v1alpha1.AcquiredRuledOut, ""), func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }),
		robotHost("6", missing, acquired(v1alpha1.AcquiredWaiting, "")),
		robotHost("7", archived("returned"), acquired(v1alpha1.AcquiredWaiting, "")),
		robotHost("8", acquired(v1alpha1.AcquiredNotRequired, "")),
		robotHost("9", acquired(v1alpha1.AcquiredGrandfathered, "")),
		robotHost("10", acquired(v1alpha1.AcquiredAcquired, "every check passed")),
		robotHost("11", acquired(v1alpha1.AcquiredOverridden, "accepted by user:alice: spare")),
		robotHost("12"),
	}
}

// TestHostAcquisition: a host's state, the filter on it, and the counts
// of the summary and of the account, in the list, one account and the
// event stream.
func TestHostAcquisition(t *testing.T) {
	since := mtime(t0.Add(-time.Hour))
	on := func(a *v1alpha1.MeshiAccount) {
		acquiring(true)(a)
		a.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{EnabledSince: since}
	}
	e := newEnv(t, append(acquisitionHosts(),
		robotAccount(on), cloudAccount(ns, "cloud-main", acquiring(false)), cloudAccount(ns, "cloud-old"),
		// another account's host, and one of an account of the same name
		// in another namespace
		cloudHost(ns, "cloud-main", "1", acquired(v1alpha1.AcquiredWaiting, "")),
		cloudHost("team-a", "robot-main", "1", acquired(v1alpha1.AcquiredWaiting, "")),
	)...)
	states := func(query string) []string {
		t.Helper()
		rec := e.admin(http.MethodGet, "/api/v1/hosts?account=robot-main&namespace=default"+query, nil)
		expectStatus(t, rec, http.StatusOK)
		var out []string
		for _, h := range decode[HostList](t, rec).Items {
			out = append(out, h.ServerID+" "+h.Acquisition.State)
		}
		slices.Sort(out)
		return out
	}
	want := []string{"1 waiting", "10 acquired", "11 overridden", "12 ", "2 inProgress", "3 failed", "4 ruledOut", "5 ruledOut", "6 waiting", "8 notRequired", "9 grandfathered"}
	if got := states(""); !slices.Equal(got, want) {
		t.Errorf("states %q, want %q", got, want)
	}
	if got := states("&acquisition=failed,ruledOut"); !slices.Equal(got, []string{"3 failed", "4 ruledOut", "5 ruledOut"}) {
		t.Errorf("failed and ruled out: %q", got)
	}
	if got := states("&acquisition=acquired&phase=Pending"); got != nil {
		t.Errorf("acquired and Pending: %q", got)
	}
	rec := e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-4", nil)
	expectStatus(t, rec, http.StatusOK)
	h := decode[HostDetail](t, rec)
	if h.Phase != "Pending" || h.Acquisition != (HostAcquisition{State: "ruledOut", Message: "the server has 1 disk, the provider names 2"}) || h.AcquisitionRecord != nil {
		t.Errorf("host %+v", h)
	}
	if !strings.Contains(rec.Body.String(), `"acquisitionRecord":null`) {
		t.Errorf("answer %s, want acquisitionRecord null", rec.Body)
	}

	rec = e.admin(http.MethodGet, "/api/v1/summary", nil)
	expectStatus(t, rec, http.StatusOK)
	by := decode[Summary](t, rec).Hosts.ByAcquisition
	if len(by) != 4 || by["waiting"] != 3 || by["inProgress"] != 1 || by["failed"] != 1 || by["ruledOut"] != 2 {
		t.Errorf("byAcquisition %v", by)
	}

	check := func(where string, a *AccountAcquisition) {
		t.Helper()
		if a == nil || !a.Enabled || a.NotAcquired != 5 || a.EnabledSince == nil || !a.EnabledSince.Equal(since.Time) {
			t.Errorf("%s: acquisition %+v", where, a)
		}
	}
	rec = e.admin(http.MethodGet, "/api/v1/accounts", nil)
	expectStatus(t, rec, http.StatusOK)
	for _, a := range decode[AccountList](t, rec).Items {
		switch a.Name {
		case "robot-main":
			check("the list", a.Acquisition)
		case "cloud-main":
			if a.Acquisition == nil || a.Acquisition.Enabled || a.Acquisition.EnabledSince != nil || a.Acquisition.NotAcquired != 1 {
				t.Errorf("cloud-main: acquisition %+v", a.Acquisition)
			}
		case "cloud-old":
			if a.Acquisition == nil || a.Acquisition.Enabled || a.Acquisition.EnabledSince != nil || a.Acquisition.Rescue.Answered {
				t.Errorf("cloud-old: acquisition %+v", a.Acquisition)
			}
		}
	}
	check("the account", decode[Account](t, e.admin(http.MethodGet, "/api/v1/accounts/default/robot-main", nil)).Acquisition)
	b, ok := e.srv.encodeEvent(t.Context(), Event{Type: EventModified, Object: e.getAccount(ns, "robot-main")})
	if !ok {
		t.Fatal("the account's event was not encoded")
	}
	_, data, _ := bytes.Cut(b, []byte("data: "))
	var ev struct{ Object Account }
	if err := json.Unmarshal(bytes.TrimSpace(data), &ev); err != nil {
		t.Fatalf("event %s: %v", b, err)
	}
	check("the event", ev.Object.Acquisition)
}

// TestHostArrival: a host's answers say whether its server was there before,
// in the list, its details and the event stream, whatever else is known of
// it; the record says nothing of it and is null without anything else.
func TestHostArrival(t *testing.T) {
	arrived := func(rec v1alpha1.HostAcquisition) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) { h.Status.Acquisition = &rec }
	}
	const look = "this server was there before: look at it, then take it or leave it alone"
	e := newEnv(t, robotAccount(acquiring(true)),
		robotHost("1", arrived(v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore}), acquired(v1alpha1.AcquiredWaiting, look)),
		robotHost("2", arrived(v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore, GrandfatheredAt: mtime(t0)}), acquired(v1alpha1.AcquiredGrandfathered, "")),
		robotHost("3", arrived(v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore})),
		robotHost("4", arrived(v1alpha1.HostAcquisition{Result: v1alpha1.AcquisitionFailed}), acquired(v1alpha1.AcquiredFailed, "")),
		robotHost("5"))
	want := map[string]HostAcquisition{
		"robot-main-1": {State: "waiting", Message: look, Arrival: "Before"}, "robot-main-2": {State: "grandfathered", Arrival: "Before"},
		"robot-main-3": {Arrival: "Before"}, "robot-main-4": {State: "failed"}, "robot-main-5": {},
	}
	rec := e.admin(http.MethodGet, "/api/v1/hosts", nil)
	expectStatus(t, rec, http.StatusOK)
	items := decode[HostList](t, rec).Items
	if len(items) != len(want) {
		t.Errorf("%d hosts, want %d", len(items), len(want))
	}
	for _, h := range items {
		if h.Acquisition != want[h.Name] {
			t.Errorf("%s in the list: %+v, want %+v", h.Name, h.Acquisition, want[h.Name])
		}
		rec := e.do(http.MethodGet, "/api/v1/hosts/default/"+h.Name, viewerToken, nil)
		expectStatus(t, rec, http.StatusOK)
		d := decode[HostDetail](t, rec)
		if record := h.Name == "robot-main-2" || h.Name == "robot-main-4"; d.Acquisition != want[h.Name] || (d.AcquisitionRecord != nil) != record {
			t.Errorf("%s: %+v, record %+v, want one %v", h.Name, d.Acquisition, d.AcquisitionRecord, record)
		}
		b, ok := e.srv.encodeEvent(t.Context(), Event{Type: EventModified, Object: e.getHost(ns, h.Name)})
		if !ok || !bytes.Contains(b, []byte(`"arrival":"`+want[h.Name].Arrival+`"`)) {
			t.Errorf("%s: event %s", h.Name, b)
		}
	}
}

// TestHostAcquisitionRecord: the record as the host's details answer it.
func TestHostAcquisitionRecord(t *testing.T) {
	mem := resource.MustParse("64Gi")
	host := robotHost("1", acquired(v1alpha1.AcquiredOverridden, "accepted by user:alice: spare"), func(h *v1alpha1.MeshiHost) {
		h.Status.Acquisition = &v1alpha1.HostAcquisition{
			Expected: &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceCatalog, Memory: &mem, Disks: []v1alpha1.HostDisk{{Size: resource.MustParse("512G")}}, CollectedAt: mtime(t0)},
			Result:   v1alpha1.AcquisitionRuledOut, Message: "the server has 0 disks, the provider names 1", OperationID: "0123456789abcdef", By: "meshi", At: mtime(t0),
			Checks:   []v1alpha1.AcquisitionCheck{{Name: v1alpha1.CheckDiskCount, Result: v1alpha1.CheckFailed, Message: "the server has 0 disks, the provider names 1"}},
			FailedAt: mtime(t0.Add(-time.Hour)), GrandfatheredAt: mtime(t0.Add(-2 * time.Hour)),
			Override: &v1alpha1.AcquisitionOverride{By: "user:alice", At: metav1.NewTime(t0), Note: "spare"},
		}
	})
	e := newEnv(t, robotAccount(acquiring(true)), host)
	rec := e.do(http.MethodGet, "/api/v1/hosts/default/robot-main-1", viewerToken, nil)
	expectStatus(t, rec, http.StatusOK)
	r := decode[HostDetail](t, rec).AcquisitionRecord
	if r == nil || r.Result != "RuledOut" || r.By != "meshi" || r.OperationID != "0123456789abcdef" || !r.At.Equal(t0) || r.AcquiredAt != nil ||
		!r.FailedAt.Equal(t0.Add(-time.Hour)) || !r.GrandfatheredAt.Equal(t0.Add(-2*time.Hour)) ||
		len(r.Checks) != 1 || r.Checks[0] != (AcquisitionCheck{Name: "diskCount", Result: "failed", Message: r.Message}) ||
		r.Override == nil || r.Override.By != "user:alice" || r.Override.Note != "spare" || !r.Override.At.Equal(t0) {
		t.Errorf("record %+v", r)
	}
	if r.Expected == nil || r.Expected.Source != "catalog" || r.Expected.MemoryBytes != 64<<30 || len(r.Expected.Disks) != 1 {
		t.Errorf("expected hardware %+v", r.Expected)
	}
}

// TestAcquisitionActions: who may ask for an acquire and an accept, of
// which hosts, and what an accept's note may be.
func TestAcquisitionActions(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{ns}})
	waiting := acquired(v1alpha1.AcquiredWaiting, "")
	note := func(v string) map[string]any {
		return map[string]any{"action": "accept", "params": map[string]string{"note": v}}
	}
	acquire, inspect := map[string]any{"action": "acquire"}, map[string]any{"action": "inspect"}
	before := func(h *v1alpha1.MeshiHost) {
		waiting(h)
		h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore}
	}
	withKey := func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
	}
	for _, tt := range []struct {
		name    string
		session string
		account *v1alpha1.MeshiAccount
		host    *v1alpha1.MeshiHost
		body    map[string]any
		status  int
		part    string
	}{
		{"acquire", "s-alice", robotAccount(acquiring(true), withKey), robotHost("1", waiting), acquire, http.StatusAccepted, ""},
		{"acquire, off", "s-alice", robotAccount(withKey), robotHost("1"), acquire, http.StatusAccepted, ""},
		{"acquire, claimed", "s-alice", robotAccount(withKey), robotHost("1", func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = &corev1.ObjectReference{Name: "m"} }), acquire, http.StatusAccepted, ""},
		{"acquire, archived", "s-alice", robotAccount(withKey), robotHost("1", archived("spare")), acquire, http.StatusConflict, "archived"},
		{"acquire, no SSH settings", "s-alice", robotAccount(acquiring(true)), robotHost("1", waiting), acquire, http.StatusUnprocessableEntity, "acquire needs something to log in with: the account has no inspection settings (a key or a password for SSH), and the host has no login of its own"},
		{"acquire, viewer", "s-carol", robotAccount(withKey), robotHost("1", waiting), acquire, http.StatusForbidden, ""},

		{"inspect, there before", "s-alice", robotAccount(acquiring(true), withKey), robotHost("1", before), inspect, http.StatusAccepted, ""},
		{"acquire, there before", "s-alice", robotAccount(acquiring(true), withKey), robotHost("1", before), acquire, http.StatusAccepted, ""},
		{"accept, there before", "s-alice", robotAccount(acquiring(true)), robotHost("1", before), note("known"), http.StatusAccepted, ""},

		{"accept, waiting", "s-alice", robotAccount(acquiring(true)), robotHost("1", waiting), note("  spare parts  "), http.StatusAccepted, ""},
		{"accept, failed", "s-alice", robotAccount(acquiring(true)), robotHost("1", acquired(v1alpha1.AcquiredFailed, "")), note("spare parts"), http.StatusAccepted, ""},
		{"accept, ruled out", "s-alice", robotAccount(acquiring(true)), robotHost("1", acquired(v1alpha1.AcquiredRuledOut, "")), note("spare parts"), http.StatusAccepted, ""},
		{"accept, in progress", "s-alice", robotAccount(acquiring(true)), robotHost("1", acquired(v1alpha1.AcquiredInProgress, "")), note("spare parts"), http.StatusConflict, "meshihost default/robot-main-1 needs no accept: an acquisition runs"},
		{"accept, acquired", "s-alice", robotAccount(acquiring(true)), robotHost("1", acquired(v1alpha1.AcquiredAcquired, "")), note("spare parts"), http.StatusConflict, "needs no accept: it is acquired"},
		{"accept, accepted", "s-alice", robotAccount(acquiring(true)), robotHost("1", acquired(v1alpha1.AcquiredOverridden, "")), note("spare parts"), http.StatusConflict, "needs no accept: it is accepted already"},
		{"accept, grandfathered", "s-alice", robotAccount(acquiring(true)), robotHost("1", acquired(v1alpha1.AcquiredGrandfathered, "")), note("spare parts"), http.StatusConflict, "it was Available when acquisition was turned on"},
		{"accept, off", "s-alice", robotAccount(), robotHost("1", acquired(v1alpha1.AcquiredNotRequired, "")), note("spare parts"), http.StatusConflict, "its account's acquisition is off"},
		{"accept, no condition", "s-alice", robotAccount(), robotHost("1"), note("spare parts"), http.StatusConflict, "its account's acquisition is off"},
		{"accept, viewer", "s-carol", robotAccount(acquiring(true)), robotHost("1", waiting), note("spare parts"), http.StatusForbidden, ""},
		{"accept, no note", "s-alice", robotAccount(acquiring(true)), robotHost("1", waiting), map[string]any{"action": "accept"}, http.StatusUnprocessableEntity, "note"},
		{"accept, blank note", "s-alice", robotAccount(acquiring(true)), robotHost("1", waiting), note("   "), http.StatusUnprocessableEntity, "say why the host is accepted"},
		{"accept, long note", "s-alice", robotAccount(acquiring(true)), robotHost("1", waiting), note(strings.Repeat("n", 257)), http.StatusUnprocessableEntity, "note"},
		{"accept, longest note", "s-alice", robotAccount(acquiring(true)), robotHost("1", waiting), note(strings.Repeat("n", 256)), http.StatusAccepted, ""},
		{"accept, another parameter", "s-alice", robotAccount(acquiring(true)), robotHost("1", waiting), map[string]any{"action": "accept", "params": map[string]string{"note": "spare", "force": "yes"}}, http.StatusUnprocessableEntity, "force"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, tt.account, tt.host)
			rec := e.as(tt.session, http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", tt.body)
			request := e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]
			if tt.status != http.StatusAccepted {
				code := map[int]string{http.StatusForbidden: CodeForbidden, http.StatusConflict: CodeConflict, http.StatusUnprocessableEntity: CodeInvalid}[tt.status]
				expectError(t, rec, tt.status, code, tt.part)
				if request != "" {
					t.Errorf("a refused action left the request %s", request)
				}
				return
			}
			expectStatus(t, rec, http.StatusAccepted)
			req, err := v1alpha1.ParseOperationRequest(request)
			if err != nil {
				t.Fatal(err)
			}
			if req.Action != tt.body["action"] || req.RequestedBy != "user:alice" {
				t.Errorf("request %+v", req)
			}
			evs := e.audit.Named(audit.APIWrite)
			if len(evs) != 1 || evs[0].Details["action"] != req.Action {
				t.Fatalf("audit events %+v", evs)
			}
			if req.Action == v1alpha1.ActionAccept {
				want := strings.TrimSpace(tt.body["params"].(map[string]string)["note"])
				if req.Params[v1alpha1.ParamNote] != want || !strings.Contains(evs[0].Details["params"], want) {
					t.Errorf("request %+v, audit %+v", req, evs[0].Details)
				}
			}
		})
	}
}
