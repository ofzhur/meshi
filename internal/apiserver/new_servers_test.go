// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of what the API knows of new servers that meshi moves into the ISP's
// rescue system by itself (spec.acquisition.rescue.newServers).

const (
	refusedNew = "acquisition.rescue.newServers: "
	lacksWait  = "needs acquisition.rescue.required: a new server is moved to wait in the rescue system"
)

// newDetails are the details of the last write in the audit log that tell of the
// setting.
func newDetails(e *testEnv) map[string]string {
	out := map[string]string{}
	if writes := e.audit.Named(audit.APIWrite); len(writes) > 0 {
		for _, k := range []string{"newServers", "newServersBefore"} {
			if v, ok := writes[len(writes)-1].Details[k]; ok {
				out[k] = v
			}
		}
	}
	return out
}

// TestPatchNewServers: the setting is what the request says, stays where the request
// does not name it, and goes off with the one that it needs; nothing else turns it
// on. The audit log has it before and after.
func TestPatchNewServers(t *testing.T) {
	const (
		on   = `{"enabled":true,"rescue":{"required":true,"newServers":true}}`
		off  = `{"enabled":true,"rescue":{"required":true}}`
		no   = `{"enabled":true,"rescue":{"required":false}}`
		open = `{"enabled":true}`
	)
	turned := map[string]string{"newServers": "on", "newServersBefore": "off"}
	ended := map[string]string{"newServers": "off", "newServersBefore": "on"}
	for _, tt := range []struct {
		name, before, body, want, why string
		audit                         map[string]string
	}{
		{name: "turned on", before: off, body: `{"acquisition": {"enabled": true, "rescue": {"newServers": true}}}`, want: on, audit: turned},
		{name: "turned on with the one that it needs", before: open, body: `{"acquisition": {"enabled": true, "rescue": {"required": true, "newServers": true}}}`, want: on, audit: turned},
		{name: "turned off", before: on, body: `{"acquisition": {"enabled": true, "rescue": {"newServers": false}}}`, want: off, audit: ended},
		{name: "null", before: on, body: `{"acquisition": {"enabled": true, "rescue": {"newServers": null}}}`, want: off, audit: ended},
		{name: "left out", before: on, body: `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`, want: on},
		{name: "rescue left out", before: on, body: `{"acquisition": {"enabled": true}, "description": "spare"}`, want: on},
		{name: "something else", before: on, body: `{"paused": true}`, want: on},
		{name: "required alone", before: off, body: `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`, want: off},
		{name: "required off", before: on, body: `{"acquisition": {"enabled": true, "rescue": {"required": false}}}`, want: no, audit: ended},
		{name: "required null", before: on, body: `{"acquisition": {"enabled": true, "rescue": {"required": null}}}`, want: open, audit: ended},
		{name: "acquisition off", before: on, body: `{"acquisition": {"enabled": false, "rescue": {"required": false}}}`, want: `{"rescue":{"required":false}}`, audit: ended},
		{name: "acquisition gone", before: on, body: `{"acquisition": null}`, want: `null`, audit: ended},
		{name: "required off and on again", before: no, body: `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`, want: off},
		{name: "without the one that it needs", before: open, body: `{"acquisition": {"enabled": true, "rescue": {"newServers": true}}}`, why: refusedNew + lacksWait},
		{name: "with that turned off", before: on, body: `{"acquisition": {"enabled": true, "rescue": {"required": false, "newServers": true}}}`, why: refusedNew + lacksWait},
		{name: "and no key", before: on, body: `{"inspection": null}`, why: refusedRequired + lacksKey},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, robotAccount(rescueKey, func(a *v1alpha1.MeshiAccount) {
				if err := json.Unmarshal([]byte(tt.before), &a.Spec.Acquisition); err != nil {
					t.Fatal(err)
				}
			}))
			rec := e.admin(http.MethodPatch, robotMain, tt.body)
			if tt.why != "" {
				expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, tt.why)
				if got := e.setting("robot-main"); got != tt.before {
					t.Errorf("a refused patch left %s", got)
				}
				return
			}
			expectStatus(t, rec, http.StatusOK)
			if got := e.setting("robot-main"); got != tt.want {
				t.Errorf("spec.acquisition %s, want %s", got, tt.want)
			}
			if a := decode[Account](t, rec).Acquisition.Rescue; a.NewServers != strings.Contains(tt.want, "newServers") || a.NewSince != nil || a.NewProblem != "" {
				t.Errorf("answer %+v", a)
			}
			if got := newDetails(e); !maps.Equal(got, tt.audit) {
				t.Errorf("audit %v, want %v", got, tt.audit)
			}
		})
	}
	e := newEnv(t, robotAccount(rescueKey))
	expectStatus(t, e.admin(http.MethodPatch, robotMain, `{"acquisition": {"enabled": true, "rescue": {"required": true, "newServers": "yes"}}}`), http.StatusBadRequest)
}

// TestCreateNewServers: a new account has the setting only where the request says
// so; every other default stays.
func TestCreateNewServers(t *testing.T) {
	for _, tt := range []struct {
		name, inspection, acquisition, want, why string
	}{
		{name: "nothing said", inspection: `{}`, acquisition: `{"enabled": true}`, want: `{"enabled":true,"rescue":{"required":true}}`},
		{name: "required", inspection: `{}`, acquisition: `{"enabled": true, "rescue": {"required": true}}`, want: `{"enabled":true,"rescue":{"required":true}}`},
		{name: "both", inspection: `{}`, acquisition: `{"enabled": true, "rescue": {"required": true, "newServers": true}}`, want: `{"enabled":true,"rescue":{"required":true,"newServers":true}}`},
		{name: "with the default of the other", inspection: `{}`, acquisition: `{"enabled": true, "rescue": {"newServers": true}}`, want: `{"enabled":true,"rescue":{"required":true,"newServers":true}}`},
		{name: "null", inspection: `{}`, acquisition: `{"enabled": true, "rescue": {"required": true, "newServers": null}}`, want: `{"enabled":true,"rescue":{"required":true}}`},
		{name: "not required", inspection: `{}`, acquisition: `{"enabled": true, "rescue": {"required": false, "newServers": true}}`, why: refusedNew + lacksWait},
		{name: "no key", inspection: `null`, acquisition: `{"enabled": true, "rescue": {"newServers": true}}`, why: refusedNew + lacksWait},
		{name: "acquisition off", inspection: `{}`, acquisition: `{"enabled": false, "rescue": {"newServers": true}}`, why: refusedNew + lacksWait},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			rec := e.admin(http.MethodPost, "/api/v1/accounts", `{"name": "new", "type": "hetzner-robot", "credentials": {"login": "#ws+a", "password": "b"}, "inspection": `+tt.inspection+`, "acquisition": `+tt.acquisition+`}`)
			if tt.why != "" {
				expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, tt.why)
				if _, ok := e.getSecret(ns, "new-credentials"); ok {
					t.Error("a refused create left the credentials")
				}
				return
			}
			expectStatus(t, rec, http.StatusCreated)
			if got := e.setting("new"); got != tt.want {
				t.Errorf("spec.acquisition %s, want %s", got, tt.want)
			}
			want := onOff(strings.Contains(tt.want, "newServers"))
			if got := newDetails(e); !maps.Equal(got, map[string]string{"newServers": want}) {
				t.Errorf("audit %v, want %s", got, want)
			}
		})
	}
}

// TestNewServersNeedInstall: to turn the setting on is to say of servers that nobody
// has seen yet that they may be installed on: who may not install does not. To turn it
// off, or to leave it on, is the business of who may change accounts.
func TestNewServersNeedInstall(t *testing.T) {
	e := newEnv(t)
	acct := func(acquisition string) *v1alpha1.MeshiAccount {
		a := robotAccount(rescueKey)
		if err := json.Unmarshal([]byte(acquisition), &a.Spec.Acquisition); err != nil {
			t.Fatal(err)
		}
		return a
	}
	const on, off = `{"enabled":true,"rescue":{"required":true,"newServers":true}}`, `{"enabled":true,"rescue":{"required":true}}`
	as := func(role authz.Role) *http.Request {
		r := httptest.NewRequest(http.MethodPatch, robotMain, nil)
		p := &authz.Principal{Name: "user:vera", Kind: authz.KindUser, User: "vera"}
		p.SetGrants(authz.FixedGrants(role))
		return r.WithContext(authz.WithPrincipal(r.Context(), p))
	}
	for _, tt := range []struct {
		name          string
		role          authz.Role
		before, after *v1alpha1.MeshiAccount
		refused       bool
	}{
		{"on", authz.RoleViewer, acct(off), acct(on), true},
		{"on, of a new account", authz.RoleViewer, nil, acct(on), true},
		{"on, where the acquisition was off", authz.RoleViewer, acct(`{"rescue":{"required":true,"newServers":true}}`), acct(on), true},
		{"on by one who may install", authz.RoleOperator, acct(off), acct(on), false},
		{"it was on", authz.RoleViewer, acct(on), acct(on), false},
		{"off", authz.RoleViewer, acct(on), acct(off), false},
		{"off all along", authz.RoleViewer, nil, acct(off), false},
	} {
		err := e.srv.checkNewServers(as(tt.role), tt.before, tt.after)
		if (err != nil) != tt.refused {
			t.Errorf("%s: %v", tt.name, err)
		}
		if err == nil {
			continue
		}
		if ae := asAPIError(err); ae.Status != http.StatusForbidden || ae.Permission != string(authz.HostsInstall) {
			t.Errorf("%s: %+v", tt.name, ae)
		}
	}
}

// TestNewServersAnswer: the account says since when a server that comes is a new one,
// and never which ones it knows.
func TestNewServersAnswer(t *testing.T) {
	const id = "8712345"
	known := func(closed *metav1.Time, message string) func(*v1alpha1.MeshiAccount) {
		return func(a *v1alpha1.MeshiAccount) {
			a.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{
				Known: &v1alpha1.KnownServers{Secret: "uid-of-the-secret/17", IDs: []string{id}, ClosedAt: closed, Message: message},
			}
		}
	}
	on, off := rescueSetting(true, `{"required":true,"newServers":true}`), rescueSetting(true, `{"required":true}`)
	for _, tt := range []struct {
		name    string
		is      []func(*v1alpha1.MeshiAccount)
		since   bool
		problem string
	}{
		{"no sync yet", []func(*v1alpha1.MeshiAccount){on}, false, ""},
		{"the list is open", []func(*v1alpha1.MeshiAccount){on, known(nil, "")}, false, ""},
		{"closed", []func(*v1alpha1.MeshiAccount){on, known(mtime(t0), "")}, true, ""},
		{"full", []func(*v1alpha1.MeshiAccount){on, known(mtime(t0), "too many")}, true, "too many"},
		{"turned off, before the next sync", []func(*v1alpha1.MeshiAccount){off, known(mtime(t0), "too many")}, false, ""},
	} {
		e := newEnv(t, robotAccount(append([]func(*v1alpha1.MeshiAccount){rescueKey}, tt.is...)...))
		for _, path := range []string{robotMain, "/api/v1/accounts"} {
			rec := e.admin(http.MethodGet, path, nil)
			expectStatus(t, rec, http.StatusOK)
			if body := rec.Body.String(); strings.Contains(body, id) || strings.Contains(body, "uid-of-the-secret") {
				t.Errorf("%s: %s has the list: %s", tt.name, path, body)
			}
		}
		r := decode[Account](t, e.admin(http.MethodGet, robotMain, nil)).Acquisition.Rescue
		if (r.NewSince != nil) != tt.since || tt.since && !r.NewSince.Equal(t0) || r.NewProblem != tt.problem {
			t.Errorf("%s: %+v", tt.name, r)
		}
	}
}

// asksForNew has meshi have asked for the move of a new server.
func asksForNew(h *v1alpha1.MeshiHost) {
	h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalNew}
	req := v1alpha1.OperationRequest{
		ID: stepsID, Action: v1alpha1.ActionAcquireRescue, RequestedBy: v1alpha1.RequestedByMeshi, Reason: v1alpha1.ReasonNewServer, RequestedAt: t0,
		Params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait},
	}
	h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
}

// TestNewServerStandsInNobodysWay: the move of a new server that waits gives its place
// to whoever asks for something that decides what the server runs, as a move back does.
func TestNewServerStandsInNobodysWay(t *testing.T) {
	const host = "/api/v1/hosts/default/robot-main-1"
	setting := rescueSetting(true, `{"required":true,"newServers":true}`)
	for action, body := range map[string]string{
		v1alpha1.ActionAcquireRescue: `{"action":"acquire-rescue","confirm":"robot-main-1","params":{"then":"wait"}}`,
		v1alpha1.ActionReboot:        `{"action":"reboot"}`,
		v1alpha1.ActionHold:          `{"action":"hold","params":{"note":"mine"}}`,
	} {
		e := newEnv(t, robotAccount(rescueKey, setting), robotHost("1", asksForNew))
		expectStatus(t, e.admin(http.MethodPost, host+"/actions", json.RawMessage(body)), http.StatusAccepted)
		if req, err := v1alpha1.ParseOperationRequest(e.getHost(ns, "robot-main-1").Annotations[v1alpha1.AnnotationOperation]); err != nil || req.Action != action || req.RequestedBy == v1alpha1.RequestedByMeshi {
			t.Errorf("%s: the request %+v, %v", action, req, err)
		}
	}
	e := newEnv(t, robotAccount(rescueKey, setting), robotHost("1", asksForNew))
	expectError(t, e.admin(http.MethodPost, host+"/actions", json.RawMessage(`{"action":"inspect"}`)), http.StatusConflict, CodeConflict,
		"robot-main-1 is a new server, and meshi moves it to the rescue system by itself: cancel that, or wait for it (an acquire-rescue request (id "+stepsID+"))")
	d := decode[HostDetail](t, e.admin(http.MethodGet, host, nil))
	if d.Acquisition.Arrival != "New" || d.Acquisition.ArrivalMessage != "" || d.AcquisitionRecord != nil {
		t.Errorf("acquisition %+v, record %+v", d.Acquisition, d.AcquisitionRecord)
	}
	if op := d.LastOperation; op == nil || op.RequestedBy != "meshi" || op.Reason != "new server" {
		t.Errorf("the operation %+v", op)
	}
	expectStatus(t, e.admin(http.MethodDelete, host+"/actions/"+stepsID, nil), http.StatusAccepted)

	left := robotHost("2", func(h *v1alpha1.MeshiHost) {
		h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore, ArrivalMessage: "there is more on its disks than a fresh system"}
	})
	e = newEnv(t, robotAccount(rescueKey, setting), left)
	d = decode[HostDetail](t, e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-2", nil))
	if d.Acquisition.Arrival != "Before" || d.Acquisition.ArrivalMessage != "there is more on its disks than a fresh system" || d.AcquisitionRecord != nil {
		t.Errorf("one that was left: %+v, record %+v", d.Acquisition, d.AcquisitionRecord)
	}
}

// TestDecisionOfTheRuleAnswers: the decision of the account's rule is one like a
// person's for whoever installs on a new server; it is none once the server is
// somebody's, before anybody took it away, and no install goes by it then.
func TestDecisionOfTheRuleAnswers(t *testing.T) {
	arrival := func(is string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: is}
			h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: v1alpha1.ConditionAcquired, Status: metav1.ConditionTrue, Reason: v1alpha1.AcquiredAcquired})
			waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "meshi")(h)
		}
	}
	rule := func(d *v1alpha1.DiskDecision) {
		d.Source, d.Policy, d.Free, d.Expires = v1alpha1.DecisionByPolicy, v1alpha1.PolicyNewServers, true, nil
	}
	for is, holds := range map[string]bool{v1alpha1.ArrivalNew: true, v1alpha1.ArrivalBefore: false} {
		h, kept := decisionHost(t, inspecttest.DisksOldSystem, arrival(is))
		dec := decidedBy(t, kept, v1alpha1.RequestedByMeshi, t0.Add(-time.Minute), rule)
		e := newEnv(t, robotAccount(rescueKey, rescueSetting(true, `{"required":true,"newServers":true}`)), h, kept)
		d := decode[HostDisks](t, e.admin(http.MethodGet, disksPath, nil))
		if holds != (d.Decision != nil) || holds && (d.Decision.Source != "Policy" || d.Decision.Policy != "newServers" || d.Decision.By != "meshi" || !d.Decision.Free || d.Decision.Expires != nil) {
			t.Errorf("%s: decision %+v", is, d.Decision)
		}
		if want := map[bool]string{true: v1alpha1.DisksFreePolicy, false: v1alpha1.DisksFreeUndecided}[holds]; d.Condition.Reason != want || d.NothingToLose {
			t.Errorf("%s: condition %+v, nothing to lose %t", is, d.Condition, d.NothingToLose)
		}
		err := e.srv.checkInstallDisks(t.Context(), e.getHost(ns, hostName), map[string]string{v1alpha1.ParamDecision: dec.Hash})
		if (err == nil) != holds || err != nil && !strings.Contains(err.Error(), "was taken back: decide again") {
			t.Errorf("%s: an install: %v", is, err)
		}
		if err := e.srv.checkInstallDisks(t.Context(), e.getHost(ns, hostName), nil); err == nil {
			t.Errorf("%s: an install without the decision goes through", is)
		}
		if holds {
			started := e.getHost(ns, hostName)
			started.Status.Waiting.State = v1alpha1.WaitingNotThere
			for _, params := range []map[string]string{{v1alpha1.ParamDecision: dec.Hash}, nil} {
				if err := e.srv.checkInstallDisks(t.Context(), started, params); err == nil || !strings.Contains(err.Error(), "only while the server waits in the rescue system: decide about its disks") {
					t.Errorf("an install with %v as its own system runs: %v", params, err)
				}
			}
		}
		// a person decides beside it, and nothing of the rule's stays in that
		plan := e.plan(eraseAll)
		if plan.Hash != dec.Hash {
			t.Fatalf("the plan %+v", plan)
		}
		expectStatus(t, e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, plan, nil)), http.StatusOK)
		if got := e.stored().Spec.Decision; got.Source != v1alpha1.DecisionByPerson || got.Policy != "" || got.Free || got.By == v1alpha1.RequestedByMeshi {
			t.Errorf("%s: a person's decision %+v", is, got)
		}
	}
}
