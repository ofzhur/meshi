// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of the ISP's rescue system as the place where servers wait: the
// account's setting (spec.acquisition.rescue) and what the API tells of it.

const robotMain = "/api/v1/accounts/default/robot-main"

// What keeps the servers of an account from waiting in the rescue system.
const (
	lacksKey        = "servers cannot wait in the rescue system: the account has no SSH key, and the rescue system lets nobody in without one"
	lacksPower      = "servers cannot wait in the rescue system: hetzner-robot has no power control"
	lacksRescue     = "servers cannot wait in the rescue system: hetzner-robot has no rescue system that meshi can start"
	lacksHostKey    = `Hetzner Cloud reports no host key for its rescue system: turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`
	lacksAcquire    = "needs acquisition.enabled: a host is acquired before it is Available; send required: false to turn both off"
	refusedRequired = "acquisition.rescue.required: "
)

// rescueSetting gives an account spec.acquisition, with the rescue system's
// part as the JSON says it.
func rescueSetting(enabled bool, rescue string) func(*v1alpha1.MeshiAccount) {
	return func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: enabled}
		if err := json.Unmarshal([]byte(rescue), &a.Spec.Acquisition.Rescue); err != nil {
			panic(err)
		}
	}
}

// setting is spec.acquisition of an account as JSON.
func (e *testEnv) setting(account string) string {
	e.t.Helper()
	b, err := json.Marshal(e.getAccount(ns, account).Spec.Acquisition)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

// rescueDetails are the details of the last write in the audit log that tell
// of the setting.
func rescueDetails(t *testing.T, e *testEnv) map[string]string {
	t.Helper()
	writes := e.audit.Named(audit.APIWrite)
	if len(writes) == 0 {
		t.Fatal("no api.write event")
	}
	out := map[string]string{}
	for _, k := range []string{"rescueRequired", "rescueRequiredBefore", "trustFirstHostKey", "trustFirstHostKeyBefore"} {
		if v, ok := writes[len(writes)-1].Details[k]; ok {
			out[k] = v
		}
	}
	return out
}

// TestPatchRescueSetting: a change of the setting changes what the request
// names, null takes it back, and the audit log has the values before and after;
// a request that says nothing of it leaves it alone.
func TestPatchRescueSetting(t *testing.T) {
	e := newEnv(t, robotAccount(rescueKey))
	for _, tt := range []struct {
		name, body, want string // spec.acquisition afterwards
		audit            map[string]string
	}{
		{"acquisition alone", `{"acquisition": {"enabled": true}}`, `{"enabled":true}`, nil},
		{"required", `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`, `{"enabled":true,"rescue":{"required":true}}`,
			map[string]string{"rescueRequired": "on", "rescueRequiredBefore": "not answered"}},
		{"left out", `{"acquisition": {"enabled": true}, "description": "spare"}`, `{"enabled":true,"rescue":{"required":true}}`, nil},
		{"the account without it", `{"description": "main"}`, `{"enabled":true,"rescue":{"required":true}}`, nil},
		{"the other one", `{"acquisition": {"enabled": true, "rescue": {"trustFirstHostKey": true}}}`, `{"enabled":true,"rescue":{"required":true,"trustFirstHostKey":true}}`,
			map[string]string{"trustFirstHostKey": "on", "trustFirstHostKeyBefore": "off"}},
		{"both off, acquisition too", `{"acquisition": {"enabled": false, "rescue": {"required": false, "trustFirstHostKey": false}}}`, `{"rescue":{"required":false}}`,
			map[string]string{"rescueRequired": "off", "rescueRequiredBefore": "on", "trustFirstHostKey": "off", "trustFirstHostKeyBefore": "on"}},
		{"the answer taken back", `{"acquisition": {"enabled": true, "rescue": {"required": null}}}`, `{"enabled":true}`,
			map[string]string{"rescueRequired": "not answered", "rescueRequiredBefore": "off"}},
		{"both on", `{"acquisition": {"enabled": true, "rescue": {"required": true, "trustFirstHostKey": true}}}`, `{"enabled":true,"rescue":{"required":true,"trustFirstHostKey":true}}`,
			map[string]string{"rescueRequired": "on", "rescueRequiredBefore": "not answered", "trustFirstHostKey": "on", "trustFirstHostKeyBefore": "off"}},
		{"an empty object", `{"acquisition": {"enabled": true, "rescue": {}}}`, `{"enabled":true,"rescue":{"required":true,"trustFirstHostKey":true}}`, nil},
		{"null", `{"acquisition": {"enabled": true, "rescue": null}}`, `{"enabled":true}`,
			map[string]string{"rescueRequired": "not answered", "rescueRequiredBefore": "on", "trustFirstHostKey": "off", "trustFirstHostKeyBefore": "on"}},
		{"on again", `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`, `{"enabled":true,"rescue":{"required":true}}`,
			map[string]string{"rescueRequired": "on", "rescueRequiredBefore": "not answered"}},
		{"all of acquisition", `{"acquisition": null}`, `null`, map[string]string{"rescueRequired": "not answered", "rescueRequiredBefore": "on"}},
	} {
		rec := e.admin(http.MethodPatch, robotMain, tt.body)
		expectStatus(t, rec, http.StatusOK)
		if got := e.setting("robot-main"); got != tt.want {
			t.Errorf("%s: spec.acquisition %s, want %s", tt.name, got, tt.want)
		}
		r := rescueSpec(e.getAccount(ns, "robot-main"))
		a := decode[Account](t, rec).Acquisition.Rescue
		if a.Answered != (r != nil && r.Required != nil) || (a.Required != nil) != a.Answered || a.Answered && *a.Required != *r.Required ||
			a.TrustFirstHostKey != (r != nil && r.TrustFirstHostKey) || a.Problem != "" {
			t.Errorf("%s: answer %+v", tt.name, a)
		}
		if got := rescueDetails(t, e); !maps.Equal(got, tt.audit) {
			t.Errorf("%s: audit %v, want %v", tt.name, got, tt.audit)
		}
	}
	expectError(t, e.admin(http.MethodPatch, robotMain, `{"acquisition": {"rescue": {"required": true}}}`), http.StatusUnprocessableEntity, CodeInvalid, "acquisition.enabled")
	expectStatus(t, e.admin(http.MethodPatch, robotMain, `{"acquisition": {"enabled": true, "rescue": {"required": "yes"}}}`), http.StatusBadRequest)
	expectStatus(t, e.admin(http.MethodPatch, robotMain, `{"acquisition": {"enabled": true, "rescue": {"newServers": "Wait"}}}`), http.StatusBadRequest)
	if got := e.setting("robot-main"); got != "null" {
		t.Errorf("a refused patch left %s", got)
	}
}

// TestRescueSettingRefused: an account whose servers cannot wait does not
// require it, whether the request asks for that or takes away what they need;
// the answer says what is missing, and nothing is changed. One that somebody
// wrote so with kubectl can be changed otherwise.
func TestRescueSettingRefused(t *testing.T) {
	const require = `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`
	on := rescueSetting(true, `{"required":true}`)
	without := func(capability string) func(*v1alpha1.MeshiAccount) {
		return func(a *v1alpha1.MeshiAccount) {
			a.Status.Capabilities = slices.DeleteFunc(slices.Clone(a.Status.Capabilities), func(c string) bool { return c == capability })
		}
	}
	for _, tt := range []struct {
		name    string
		account *v1alpha1.MeshiAccount
		body    string
		why     string // "": it goes through
	}{
		{"a key", robotAccount(rescueKey), require, ""},
		{"no key", robotAccount(), require, lacksKey},
		{"a key in the same request", robotAccount(), `{"inspection": {}, "acquisition": {"enabled": true, "rescue": {"required": true}}}`, ""},
		{"no rescue system", robotAccount(rescueKey, without("rescue")), require, lacksRescue},
		{"no power control", robotAccount(rescueKey, without("power")), require, lacksPower},
		{"before the first sync", robotAccount(rescueKey, func(a *v1alpha1.MeshiAccount) { a.Status.Capabilities = nil }), require, ""},
		{"acquisition off", robotAccount(rescueKey), `{"acquisition": {"enabled": false, "rescue": {"required": true}}}`, lacksAcquire},
		{"acquisition turned off", robotAccount(rescueKey, on), `{"acquisition": {"enabled": false}}`, lacksAcquire},
		{"both turned off", robotAccount(rescueKey, on), `{"acquisition": {"enabled": false, "rescue": {"required": false}}}`, ""},
		{"the key taken away", robotAccount(rescueKey, on), `{"inspection": {"sshPrivateKey": null, "password": "` + sshPassword1 + `"}}`, lacksKey},
		{"SSH taken away", robotAccount(rescueKey, on), `{"inspection": null}`, lacksKey},
		{"the key and the setting taken away", robotAccount(rescueKey, on), `{"inspection": null, "acquisition": null}`, ""},
		{"written so, something else", robotAccount(on), `{"description": "spare"}`, ""},
		{"written so, turned on", robotAccount(on), require, lacksKey},
		{"written so, turned off", robotAccount(on), `{"acquisition": {"enabled": true, "rescue": {"required": false}}}`, ""},
		{"not required, no key", robotAccount(), `{"acquisition": {"enabled": true, "rescue": {"required": false, "trustFirstHostKey": true}}}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, tt.account)
			before := e.getAccount(ns, "robot-main")
			rec := e.admin(http.MethodPatch, robotMain, tt.body)
			if tt.why == "" {
				expectStatus(t, rec, http.StatusOK)
				return
			}
			expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, refusedRequired+tt.why)
			if after := e.getAccount(ns, "robot-main"); after.ResourceVersion != before.ResourceVersion {
				t.Errorf("a refused patch left %+v", after.Spec)
			}
			if _, ok := e.getSecret(ns, "robot-main-ssh-password"); ok {
				t.Error("a refused patch wrote a password")
			}
		})
	}

	// Hetzner Cloud reports no host key
	e := newEnv(t, cloudAccount(ns, "cloud-main", rescueKey))
	const cloudMain = "/api/v1/accounts/default/cloud-main"
	expectError(t, e.admin(http.MethodPatch, cloudMain, require), http.StatusUnprocessableEntity, CodeInvalid, refusedRequired+lacksHostKey)
	if a := decode[Account](t, e.admin(http.MethodGet, cloudMain, nil)); a.Acquisition.Rescue.Problem != lacksHostKey {
		t.Errorf("the account says %q", a.Acquisition.Rescue.Problem)
	}
	expectStatus(t, e.admin(http.MethodPatch, cloudMain, `{"acquisition": {"enabled": true, "rescue": {"required": true, "trustFirstHostKey": true}}}`), http.StatusOK)
	if in := e.getAccount(ns, "cloud-main").Spec.Inspection; in.PasswordToNewHostKey {
		t.Error("the older setting is on, which lets the password go to a new host key")
	}
	expectError(t, e.admin(http.MethodPatch, cloudMain, `{"acquisition": {"enabled": true, "rescue": {"trustFirstHostKey": false}}}`),
		http.StatusUnprocessableEntity, CodeInvalid, refusedRequired+lacksHostKey)
}

// TestRescueSettingOvertaken: a key that somebody takes away while the request
// is on its way: the write goes by the account as it is then.
func TestRescueSettingOvertaken(t *testing.T) {
	var before func(client.Client)
	e := newEnvWith(t, envConfig{interceptors: &interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			if do := before; do != nil && len(new(client.PatchOptions).ApplyOptions(opts).DryRun) == 0 {
				before = nil
				do(c)
			}
			return c.Patch(ctx, obj, p, opts...)
		},
	}}, robotAccount(rescueKey, rescueSetting(true, `{"trustFirstHostKey":true}`)))
	change := func(mutate func(*v1alpha1.MeshiAccount)) func(client.Client) {
		return func(c client.Client) {
			a := e.getAccount(ns, "robot-main")
			mutate(a)
			if err := c.Update(context.Background(), a); err != nil {
				t.Error(err)
			}
		}
	}
	before = change(func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil })
	expectError(t, e.admin(http.MethodPatch, robotMain, `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`), http.StatusUnprocessableEntity, CodeInvalid, refusedRequired+lacksKey)
	if got := e.setting("robot-main"); got != `{"enabled":true,"rescue":{"trustFirstHostKey":true}}` {
		t.Errorf("a refused patch left %s", got)
	}
	change(rescueKey)(e.client)
	// what the request leaves out is as the other one wrote it, and the audit
	// log tells of the change that was made
	before = change(rescueSetting(true, `{"required":false}`))
	expectStatus(t, e.admin(http.MethodPatch, robotMain, `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`), http.StatusOK)
	if got := e.setting("robot-main"); got != `{"enabled":true,"rescue":{"required":true}}` {
		t.Errorf("spec.acquisition %s", got)
	}
	if got := rescueDetails(t, e); got["rescueRequired"] != "on" || got["rescueRequiredBefore"] != "off" {
		t.Errorf("audit %v", got)
	}
}

// TestCreateRescueSetting: what a new account says of the rescue system. One that
// says nothing requires it where its acquisition is on and it has a key, and trusts
// no first host key by that.
func TestCreateRescueSetting(t *testing.T) {
	key := testKey(t, "")
	for _, tt := range []struct {
		name, typ, inspection, acquisition string
		want, why                          string
		audit                              map[string]string
	}{
		{"left out", "hetzner-robot", `{}`, `{"enabled": true}`, `{"enabled":true,"rescue":{"required":true}}`, "",
			map[string]string{"rescueRequired": "on", "trustFirstHostKey": "off"}},
		{"left out on Cloud", "hetzner-cloud", `{}`, `{"enabled": true}`, `{"enabled":true,"rescue":{"required":true}}`, "",
			map[string]string{"rescueRequired": "on", "trustFirstHostKey": "off"}},
		{"left out, beside the other one", "hetzner-cloud", `{}`, `{"enabled": true, "rescue": {"trustFirstHostKey": true}}`, `{"enabled":true,"rescue":{"required":true,"trustFirstHostKey":true}}`, "",
			map[string]string{"rescueRequired": "on", "trustFirstHostKey": "on"}},
		{"left out, and no key", "hetzner-robot", `null`, `{"enabled": true}`, `{"enabled":true}`, "", nil},
		{"left out, and a password alone", "hetzner-robot", `{"sshPrivateKey": null, "password": "` + sshPassword1 + `"}`, `{"enabled": true}`, `{"enabled":true}`, "", nil},
		{"left out, and acquisition off", "hetzner-robot", `{}`, `{"enabled": false}`, `{}`, "", nil},
		{"required null", "hetzner-robot", `{}`, `{"enabled": true, "rescue": {"required": null}}`, `{"enabled":true}`, "", nil},
		{"required", "hetzner-robot", `{}`, `{"enabled": true, "rescue": {"required": true}}`, `{"enabled":true,"rescue":{"required":true}}`, "",
			map[string]string{"rescueRequired": "on", "trustFirstHostKey": "off"}},
		{"required, a given key", "hetzner-robot", `{"sshPrivateKey": ` + fmt.Sprintf("%q", key) + `}`, `{"enabled": true, "rescue": {"required": true}}`, `{"enabled":true,"rescue":{"required":true}}`, "",
			map[string]string{"rescueRequired": "on", "trustFirstHostKey": "off"}},
		{"answered with no", "hetzner-robot", `null`, `{"enabled": true, "rescue": {"required": false}}`, `{"enabled":true,"rescue":{"required":false}}`, "",
			map[string]string{"rescueRequired": "off", "trustFirstHostKey": "off"}},
		{"null", "hetzner-robot", `{}`, `{"enabled": true, "rescue": null}`, `{"enabled":true}`, "", nil},
		{"required on Cloud", "hetzner-cloud", `{}`, `{"enabled": true, "rescue": {"required": true, "trustFirstHostKey": true}}`, `{"enabled":true,"rescue":{"required":true,"trustFirstHostKey":true}}`, "",
			map[string]string{"rescueRequired": "on", "trustFirstHostKey": "on"}},
		{"no key", "hetzner-robot", `null`, `{"enabled": true, "rescue": {"required": true}}`, "", lacksKey, nil},
		{"a password alone", "hetzner-robot", `{"sshPrivateKey": null, "password": "` + sshPassword1 + `"}`, `{"enabled": true, "rescue": {"required": true}}`, "", lacksKey, nil},
		{"acquisition off", "hetzner-robot", `{}`, `{"enabled": false, "rescue": {"required": true}}`, "", lacksAcquire, nil},
		{"no trust on Cloud", "hetzner-cloud", `{}`, `{"enabled": true, "rescue": {"required": true}}`, "", lacksHostKey, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			credentials := `{"login": "#ws+a", "password": "b"}`
			if tt.typ == "hetzner-cloud" {
				credentials = `{"token": "cloud-token"}`
			}
			rec := e.admin(http.MethodPost, "/api/v1/accounts", `{"name": "new", "type": "`+tt.typ+`", "credentials": `+credentials+`, "inspection": `+tt.inspection+`, "acquisition": `+tt.acquisition+`}`)
			if tt.why != "" {
				expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, refusedRequired+tt.why)
				if _, ok := e.getSecret(ns, "new-credentials"); ok {
					t.Error("a refused create left the credentials")
				}
				return
			}
			expectStatus(t, rec, http.StatusCreated)
			if got := e.setting("new"); got != tt.want {
				t.Errorf("spec.acquisition %s, want %s", got, tt.want)
			}
			if got := rescueDetails(t, e); !maps.Equal(got, tt.audit) {
				t.Errorf("audit %v, want %v", got, tt.audit)
			}
		})
	}
	// the UI's add dialog starts its box the same way
	b, err := os.ReadFile("../../ui/src/lib/rescueSetting.ts")
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("export const RESCUE_FOR_NEW_ACCOUNTS = %t;", rescueForNewAccounts); !strings.Contains(string(b), want) {
		t.Errorf("ui/src/lib/rescueSetting.ts does not say %q", want)
	}
	account := func(enabled bool, mods ...func(*v1alpha1.MeshiAccount)) *v1alpha1.MeshiAccount {
		return robotAccount(append(mods, acquiring(enabled))...)
	}
	for name, tt := range map[string]struct {
		on   bool
		a    *v1alpha1.MeshiAccount
		want bool
	}{
		"off":            {false, account(true, rescueKey), false},
		"on":             {true, account(true, rescueKey), true},
		"no acquisition": {true, account(false, rescueKey), false},
		"no key":         {true, account(true), false},
	} {
		if got := requiredByDefault(tt.on, tt.a); (got != nil) != tt.want || got != nil && (got.Required == nil || !*got.Required || got.TrustFirstHostKey) {
			t.Errorf("the default, %s: %+v", name, got)
		}
	}
}

// TestRescueSettingRights: the setting and the account's key are the business
// of who may change accounts; one who may not see the account learns nothing.
func TestRescueSettingRights(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-adam", "adam", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	ts.add("s-otto", "otto", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-vera", "vera", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{ns}})
	ts.add("s-else", "else", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{"team-a"}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(rescueKey), robotHost("1", waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "")))
	const require = `{"acquisition": {"enabled": true, "rescue": {"required": true}}}`
	for session, status := range map[string]int{"s-otto": http.StatusForbidden, "s-vera": http.StatusForbidden, "s-else": http.StatusNotFound} {
		before := e.getAccount(ns, "robot-main").ResourceVersion
		for _, rec := range []int{
			e.as(session, http.MethodPatch, robotMain, json.RawMessage(require)).Code,
			e.as(session, http.MethodPost, robotMain+"/ssh-key", json.RawMessage(`{"force": true}`)).Code,
		} {
			if rec != status && rec != http.StatusForbidden {
				t.Errorf("%s: %d, want %d", session, rec, status)
			}
		}
		if e.getAccount(ns, "robot-main").ResourceVersion != before {
			t.Errorf("%s changed the account", session)
		}
	}
	expectStatus(t, e.as("s-adam", http.MethodPatch, robotMain, json.RawMessage(require)), http.StatusOK)
	// everybody who sees the account sees the setting
	if r := decode[Account](t, e.as("s-vera", http.MethodGet, robotMain, nil)).Acquisition.Rescue; !r.Answered || r.Required == nil || !*r.Required || r.Counts["Ready"] != 1 {
		t.Errorf("a viewer sees %+v", r)
	}
}

// inRescue gives a host the InRescue condition that the controller writes.
func inRescue(h *v1alpha1.MeshiHost) {
	state, why := v1alpha1.RescueState(h)
	status := metav1.ConditionFalse
	if state == v1alpha1.InRescueReady {
		status = metav1.ConditionTrue
	}
	h.Status.Conditions = append(h.Status.Conditions, condition(v1alpha1.ConditionInRescue, status, state, why))
}

// asksToWait asks for a move that leaves a host's server in the rescue system,
// or takes it back to its disks.
func asksToWait(then string, at time.Time) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		req := v1alpha1.OperationRequest{ID: stepsID, Action: v1alpha1.ActionAcquireRescue, RequestedBy: "user:bob", RequestedAt: at, Params: map[string]string{v1alpha1.ParamThen: then}}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	}
}

// TestWhereServersAre: where the servers of an account are, in its answer (the
// list, one account, the event), in the summary and by the hosts' filter; a
// host's place in the queue of the moves; and the servers that the account's
// key before still opens.
func TestWhereServersAre(t *testing.T) {
	pub := publicOf(t, testKey(t, ""))
	newKey := sshOf(pub, ns, "robot-main", false).FingerprintSHA256
	acct := robotAccount(rescueKey, rescueSetting(true, `{"required":true}`), func(a *v1alpha1.MeshiAccount) {
		a.Status.SSH = &v1alpha1.AccountSSH{PublicKey: sshOf(pub, ns, "robot-main", false).PublicKey, FingerprintSHA256: newKey}
		a.Status.Hosts = 40
		a.Spec.SyncInterval = &metav1.Duration{Duration: 30 * time.Minute}
	})
	ready := waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "user:anna")
	withNewKey := func(h *v1alpha1.MeshiHost) { h.Status.Waiting.Key = newKey }
	moving := func(h *v1alpha1.MeshiHost) {
		running(v1alpha1.ActionAcquireRescue, v1alpha1.StepEnterRescue)(h)
		h.Status.LastOperation.Params = map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
	}
	e := newEnv(t, acct, cloudAccount(ns, "cloud-main"),
		robotHost("1", ready, inRescue),             // the key before still opens it
		robotHost("2", ready, withNewKey, inRescue), // this one was moved again
		robotHost("3", moving, inRescue),
		robotHost("4", waitsInRescue(v1alpha1.WaitingNoAnswer, "nothing answers there: it may be off, or out of meshi's reach", ""), inRescue),
		robotHost("5", inRescue),
		robotHost("6", asksToWait(v1alpha1.ThenWait, t0.Add(time.Minute)), inRescue),
		robotHost("7", ready, asksToWait(v1alpha1.ThenBack, t0), inRescue),
		robotHost("8", ready, archived("returned")),
		robotHost("9", inRescue, func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse }),
		// of an account that requires nothing: one that somebody moved, one
		// that nobody did
		cloudHost(ns, "cloud-main", "21", ready), cloudHost(ns, "cloud-main", "22"),
		// and another account's queue
		cloudHost(ns, "cloud-main", "23", asksToWait(v1alpha1.ThenWait, t0.Add(-time.Hour))),
	)
	counts := map[string]int{"Ready": 3, "Moving": 2, "NoAnswer": 1, "NotThere": 1}
	open := []string{"robot-main-1", "robot-main-4", "robot-main-7", "robot-main-8"}
	check := func(where string, r AccountRescue) {
		t.Helper()
		if !maps.Equal(r.Counts, counts) || !slices.Equal(r.OpenToOldKey, open) {
			t.Errorf("%s: counts %v, open to the old key %v; want %v and %v", where, r.Counts, r.OpenToOldKey, counts, open)
		}
		if r.MovesAnHour == nil || *r.MovesAnHour != 3 || r.SyncRequestsAnHour == nil || *r.SyncRequestsAnHour != 82 || r.Problem != "" {
			t.Errorf("%s: %+v", where, r)
		}
	}
	check("the account", decode[Account](t, e.admin(http.MethodGet, robotMain, nil)).Acquisition.Rescue)
	for _, a := range decode[AccountList](t, e.admin(http.MethodGet, "/api/v1/accounts", nil)).Items {
		if a.Name == "robot-main" {
			check("the list", a.Acquisition.Rescue)
			continue
		}
		r := a.Acquisition.Rescue
		if !maps.Equal(r.Counts, map[string]int{"Ready": 1, "Moving": 1, "NoAnswer": 0, "NotThere": 0}) || r.Answered || r.MovesAnHour != nil || r.SyncRequestsAnHour != nil ||
			!slices.Equal(r.OpenToOldKey, []string{"cloud-main-21"}) { // the account has no key any more
			t.Errorf("%s: %+v", a.Name, r)
		}
	}
	event := func(o client.Object, into any) {
		t.Helper()
		b, ok := e.srv.encodeEvent(t.Context(), Event{Type: EventModified, Object: o})
		_, data, _ := bytes.Cut(b, []byte("data: "))
		if !ok {
			t.Fatal("no event")
		}
		if err := json.Unmarshal(bytes.TrimSpace(data), into); err != nil {
			t.Fatal(err)
		}
	}
	var ofAccount struct{ Object Account }
	event(e.getAccount(ns, "robot-main"), &ofAccount)
	check("the event", ofAccount.Object.Acquisition.Rescue)
	// of those that are ready, cloud-main-21 alone is Available: nobody decided
	// about the others' disks
	if sum := decode[Summary](t, e.admin(http.MethodGet, "/api/v1/summary", nil)).Hosts; !maps.Equal(sum.ByRescue, map[string]int{"Ready": 4, "Moving": 3, "NoAnswer": 1, "NotThere": 1}) ||
		sum.AvailableReady != 1 || sum.ByPhase["Available"] != 3 {
		t.Errorf("the summary: %+v", sum)
	}

	names := func(query string) string {
		t.Helper()
		rec := e.admin(http.MethodGet, "/api/v1/hosts?"+query, nil)
		expectStatus(t, rec, http.StatusOK)
		var out []string
		for _, h := range decode[HostList](t, rec).Items {
			out = append(out, h.Name)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	for query, want := range map[string]string{
		"rescue=Ready":                       "cloud-main-21 robot-main-1 robot-main-2 robot-main-7",
		"rescue=Ready&phase=Archived":        "robot-main-8",
		"rescue=Moving":                      "cloud-main-23 robot-main-3 robot-main-6",
		"rescue=NoAnswer,NotThere":           "robot-main-4 robot-main-5 robot-main-9",
		"rescue=Ready&account=cloud-main":    "cloud-main-21",
		"rescue=NotThere&account=cloud-main": "",
		"rescue=Nowhere":                     "",
	} {
		if got := names(query); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}

	minute := t0.Add(time.Minute)
	first, second := 0, 1
	none := []time.Time{}
	want := map[string]HostRescue{
		"robot-main-3": {Returns: none, State: "Moving", Message: "it is on its way to the rescue system", Since: &t0, By: "user:alice"},
		"robot-main-4": {Returns: none, State: "NoAnswer", Message: "nothing answers there: it may be off, or out of meshi's reach", Since: &t0, ReadyAt: timePtr(mtime(t0.Add(time.Hour))), OwnSystemKnown: true},
		"robot-main-5": {Returns: none, State: "NotThere", Message: "nobody moved it to the rescue system yet"},
		"robot-main-6": {Returns: none, State: "Moving", Message: "a move to the rescue system is asked for, and waits for its turn", Since: &minute, By: "user:bob", Before: &second},
		// it waits there until its move starts
		"robot-main-7": {Returns: none, State: "Ready", Message: "ready in the rescue system", Since: &t0, ReadyAt: timePtr(mtime(t0.Add(time.Hour))), By: "user:anna", Before: &first, OwnSystemKnown: true},
	}
	for _, h := range decode[HostList](t, e.admin(http.MethodGet, "/api/v1/hosts", nil)).Items {
		w, ok := want[h.Name]
		if !ok {
			continue
		}
		var ofHost struct{ Object Host }
		event(e.getHost(ns, h.Name), &ofHost)
		for where, got := range map[string]*HostRescue{
			"the list": h.Rescue, "the event": ofHost.Object.Rescue,
			"the host": decode[HostDetail](t, e.admin(http.MethodGet, "/api/v1/hosts/default/"+h.Name, nil)).Rescue,
		} {
			a, _ := json.Marshal(got)
			b, _ := json.Marshal(w)
			if string(a) != string(b) {
				t.Errorf("%s, %s: %s, want %s", h.Name, where, a, b)
			}
		}
	}

	// right after a change of the key nobody has read the new one: the list
	// waits for that
	change := e.getAccount(ns, "robot-main")
	change.Status.SSH = nil
	if err := e.client.Status().Update(t.Context(), change); err != nil {
		t.Fatal(err)
	}
	if r := decode[Account](t, e.admin(http.MethodGet, robotMain, nil)).Acquisition.Rescue; len(r.OpenToOldKey) != 0 {
		t.Errorf("open to a key that nobody knows to be old: %v", r.OpenToOldKey)
	}
}

// TestNoMovesAnHour: an account whose syncs leave no room for a move says so with
// its numbers, and not as one without a limit.
func TestNoMovesAnHour(t *testing.T) {
	acct := robotAccount(func(a *v1alpha1.MeshiAccount) { a.Status.Hosts = 48 })
	r := newAccountRescue(acct, 15*time.Minute)
	if r.MovesAnHour == nil || *r.MovesAnHour != 0 || r.SyncRequestsAnHour == nil || *r.SyncRequestsAnHour != 196 {
		t.Errorf("48 servers, every 15 minutes: %+v", r)
	}
}

// TestNewKeyWhileServersWait: another key of an account whose servers wait in
// the rescue system needs force, as they go on letting the old one in; the
// answer to one with force names them.
func TestNewKeyWhileServersWait(t *testing.T) {
	ready := waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "")
	leftThere := func(h *v1alpha1.MeshiHost) {
		waitsInRescue(v1alpha1.WaitingNotThere, "it is in the rescue system that an operation left it in", "")(h)
		h.Status.Waiting.Runs = v1alpha1.WaitingRunsRescue
	}
	gone := waitsInRescue(v1alpha1.WaitingNotThere, "it restarted: its own system runs again", "")
	var many []client.Object
	for i := range 7 {
		many = append(many, robotHost(fmt.Sprint(i+1), ready))
	}
	const (
		one   = "1 server of meshiaccount default/robot-main waits in the rescue system (robot-main-1), and it goes on letting the old key in as root until it restarts: send force: true to change the key all the same"
		two   = "2 servers of meshiaccount default/robot-main wait in the rescue system (robot-main-1, robot-main-2), and they go on letting the old key in as root until they restart: send force: true to change the key all the same"
		seven = "7 servers of meshiaccount default/robot-main wait in the rescue system (robot-main-1, robot-main-2, robot-main-3, robot-main-4, robot-main-5 and 2 more), and"
	)
	key := testKey(t, "")
	for _, tt := range []struct {
		name  string
		hosts []client.Object
		why   string
		open  []string
	}{
		{"nobody", nil, "", []string{}},
		{"one", []client.Object{robotHost("1", ready), robotHost("2", gone), cloudHost(ns, "cloud-main", "1", ready)}, one, []string{"robot-main-1"}},
		{"one that an operation left there", []client.Object{robotHost("1", ready), robotHost("2", leftThere)}, two, []string{"robot-main-1", "robot-main-2"}},
		{"seven", many, seven, []string{"robot-main-1", "robot-main-2", "robot-main-3", "robot-main-4", "robot-main-5", "robot-main-6", "robot-main-7"}},
	} {
		for name, change := range map[string]struct{ method, path, body string }{
			"New key…":       {http.MethodPost, robotMain + "/ssh-key", `{"force": %t}`},
			"a given key":    {http.MethodPatch, robotMain, `{"force": %t, "inspection": {"sshPrivateKey": ` + fmt.Sprintf("%q", key) + `}}`},
			"no SSH at all":  {http.MethodPatch, robotMain, `{"force": %t, "inspection": null}`},
			"another Secret": {http.MethodPatch, robotMain, `{"force": %t, "inspection": {"existingSecret": "my-key"}}`},
		} {
			t.Run(tt.name+", "+name, func(t *testing.T) {
				e := newEnv(t, append([]client.Object{robotAccount(func(a *v1alpha1.MeshiAccount) {
					a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "old-key"}}
				})}, tt.hosts...)...)
				before := e.getAccount(ns, "robot-main")
				rec := e.admin(change.method, change.path, fmt.Sprintf(change.body, tt.why == ""))
				// the audit log says of a change with force that it needed it
				forced := func() string {
					writes := e.audit.Named(audit.APIWrite)
					return writes[len(writes)-1].Details["force"]
				}
				if tt.why == "" {
					expectStatus(t, rec, http.StatusOK)
					if got := forced(); got != "" {
						t.Errorf("audit force %q", got)
					}
					return
				}
				expectError(t, rec, http.StatusConflict, CodeConflict, tt.why)
				if _, ok := e.getSecret(ns, "robot-main-ssh"); ok || e.getAccount(ns, "robot-main").ResourceVersion != before.ResourceVersion {
					t.Error("a refused change changed something")
				}
				rec = e.admin(change.method, change.path, fmt.Sprintf(change.body, true))
				expectStatus(t, rec, http.StatusOK)
				if got := forced(); got != "true" {
					t.Errorf("audit force %q", got)
				}
				open := decode[Account](t, rec).Acquisition.Rescue.OpenToOldKey
				if name == "another Secret" {
					// nobody has read that one yet
					if len(open) != 0 {
						t.Errorf("open to the old key: %v", open)
					}
				} else if !slices.Equal(open, tt.open) {
					t.Errorf("open to the old key: %v, want %v", open, tt.open)
				}
			})
		}
	}
	// a body that is no JSON, and one with another field
	e := newEnv(t, robotAccount(rescueKey), robotHost("1", ready))
	for _, body := range []string{`{`, `{"forced": true}`} {
		expectStatus(t, e.admin(http.MethodPost, robotMain+"/ssh-key", body), http.StatusBadRequest)
	}
	expectError(t, e.admin(http.MethodPost, robotMain+"/ssh-key", nil), http.StatusConflict, CodeConflict, one)
	// what leaves the key alone needs no force
	expectStatus(t, e.admin(http.MethodPatch, robotMain, `{"inspection": {"user": "meshi"}, "acquisition": {"enabled": true, "rescue": {"required": true}}}`), http.StatusOK)
}

// TestFirstKeyBackWhileServersWait: whoever gives an account the key back that
// its waiting servers were started with needs no force for them, as they let in
// what the account has then, whether the key comes with the request or in a
// Secret that is there. One that was moved with the key between the two counts.
func TestFirstKeyBackWhileServersWait(t *testing.T) {
	first := testKey(t, "")
	ready := waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "")
	withFirst := func(h *v1alpha1.MeshiHost) {
		ready(h)
		h.Status.Waiting.Key = sshOf(publicOf(t, first), ns, "robot-main", false).FingerprintSHA256
	}
	const second = "1 server of meshiaccount default/robot-main waits in the rescue system (robot-main-2), and it goes on letting the old key in as root until it restarts: send force: true to change the key all the same"
	for name, body := range map[string]string{
		"a given key":    `{"inspection": {"sshPrivateKey": ` + fmt.Sprintf("%q", first) + `}}`,
		"another Secret": `{"inspection": {"existingSecret": "first-key"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			acct := robotAccount(rescueKey)
			secret := managedSecret(ns, "first-key", acct, map[string]string{v1alpha1.SSHPrivateKey: first})
			e := newEnv(t, acct, secret, robotHost("1", withFirst))
			rec := e.admin(http.MethodPatch, robotMain, body)
			expectStatus(t, rec, http.StatusOK)
			if open := decode[Account](t, rec).Acquisition.Rescue.OpenToOldKey; len(open) != 0 {
				t.Errorf("open to the old key: %v", open)
			}
			writes := e.audit.Named(audit.APIWrite)
			if got, ok := writes[len(writes)-1].Details["force"]; ok {
				t.Errorf("audit force %q", got)
			}
			e = newEnv(t, acct, secret, robotHost("1", withFirst), robotHost("2", ready))
			expectError(t, e.admin(http.MethodPatch, robotMain, body), http.StatusConflict, CodeConflict, second)
		})
	}
}

// TestMovingServerRuns: of a server whose move is asked for or under way, the
// API tells also what it runs, as that decides what becomes of it when the move
// fails or is cancelled: it stays in the rescue system that it is in, or may be
// in, and is started from its disks otherwise.
func TestMovingServerRuns(t *testing.T) {
	leaves := func(runs v1alpha1.WaitingRuns) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			waitsInRescue(v1alpha1.WaitingNotThere, "it left", "")(h)
			h.Status.Waiting.Runs = runs
		}
	}
	asked := asksToWait(v1alpha1.ThenWait, t0)
	moves := func(h *v1alpha1.MeshiHost) {
		running(v1alpha1.ActionAcquireRescue, v1alpha1.StepShutDown)(h)
		h.Status.LastOperation.Params = map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
	}
	for name, tt := range map[string]struct {
		was  func(*v1alpha1.MeshiHost)
		move func(*v1alpha1.MeshiHost)
		want string
	}{
		"nobody was there":                 {nil, moves, ""},
		"it is ready there":                {waitsInRescue(v1alpha1.WaitingReady, "ready", ""), moves, "Rescue"},
		"it is there, and does not answer": {waitsInRescue(v1alpha1.WaitingNoAnswer, "nothing answers", ""), asked, "Rescue"},
		"it is there, and is not ready":    {leaves(v1alpha1.WaitingRunsRescue), asked, "Rescue"},
		"it may be there":                  {leaves(v1alpha1.WaitingRunsUnknown), moves, "Unknown"},
		"it was asked to restart":          {leaves(v1alpha1.WaitingRunsLeaving), moves, "Leaving"},
		"its own system runs":              {leaves(""), asked, ""},
	} {
		opts := []func(*v1alpha1.MeshiHost){tt.move}
		if tt.was != nil {
			opts = append(opts, tt.was)
		}
		r := NewHost(robotHost("1", opts...)).Rescue
		if r == nil || r.State != v1alpha1.InRescueMoving || r.Runs != tt.want {
			t.Errorf("%s: %+v, want Moving that runs %q", name, r, tt.want)
		}
	}
}

// TestActionBehindAMove: a host whose move waits for its turn takes no other
// action until that is withdrawn, and the answer says so; the hosts beside it
// take every action.
func TestActionBehindAMove(t *testing.T) {
	e := newEnv(t, robotAccount(rescueKey), robotHost("1", asksToWait(v1alpha1.ThenWait, t0)), robotHost("2"))
	const actions = "/api/v1/hosts/default/robot-main-1/actions"
	reboot := map[string]any{"action": "reboot"}
	expectError(t, e.admin(http.MethodPost, actions, reboot), http.StatusConflict, CodeConflict,
		"meshihost default/robot-main-1 has an acquire-rescue request (id "+stepsID+") that waits for its turn and has not started: withdraw it, then ask again")
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-2/actions", reboot), http.StatusAccepted)
	expectStatus(t, e.admin(http.MethodDelete, actions+"/"+stepsID, nil), http.StatusAccepted)
	expectStatus(t, e.admin(http.MethodPost, actions, reboot), http.StatusAccepted)
}

// TestDecisionWaitsWithTheServer: while a server waits ready in the rescue
// system, a decision about its disks and the plan of one say no end; of any
// other the decision ends 30 days after the server was last seen ready there, or
// after its own 30 days, whichever is later. That a move was asked for changes
// nothing.
func TestDecisionWaitsWithTheServer(t *testing.T) {
	const month = 30 * 24 * time.Hour
	for _, tt := range []struct {
		name       string
		mods       []func(*v1alpha1.MeshiHost)
		ends, plan *time.Time
	}{
		{"it never was there", nil, timePtr(mtime(t0.Add(month))), timePtr(mtime(t0.Add(month)))},
		{"it waits", []func(*v1alpha1.MeshiHost){waitsInRescue(v1alpha1.WaitingReady, "ready in the rescue system", "")}, nil, nil},
		{"it answers nothing", []func(*v1alpha1.MeshiHost){waitsInRescue(v1alpha1.WaitingNoAnswer, "", "")},
			timePtr(mtime(t0.Add(time.Hour + month))), timePtr(mtime(t0.Add(time.Hour + month)))},
		{"it is to go there", []func(*v1alpha1.MeshiHost){asksToWait(v1alpha1.ThenWait, t0)}, nil, timePtr(mtime(t0.Add(month)))},
		{"it left", []func(*v1alpha1.MeshiHost){waitsInRescue(v1alpha1.WaitingNotThere, "it restarted: its own system runs again", "")},
			timePtr(mtime(t0.Add(time.Hour + month))), timePtr(mtime(t0.Add(time.Hour + month)))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, kept := decisionHost(t, inspecttest.DisksData, tt.mods...)
			e := newEnv(t, robotAccount(rescueKey), h, kept)
			p := e.plan(eraseAll)
			same := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
			if !same(p.Expires, tt.plan) {
				t.Errorf("the plan ends %v, want %v", p.Expires, tt.plan)
			}
			rec := e.admin(http.MethodPut, decisionPath, saveBody(eraseAll, p, nil))
			if len(h.Annotations) > 0 {
				// nobody decides while an operation is asked for
				expectError(t, rec, http.StatusConflict, CodeConflict, "an operation is under way on worker-2345678")
				return
			}
			expectStatus(t, rec, http.StatusOK)
			if d := decode[HostDisks](t, rec).Decision; d == nil || !same(d.Expires, tt.ends) {
				t.Errorf("the decision %+v, want its end %v", d, tt.ends)
			}
			// what is stored does not depend on where the server is
			if stored := e.stored().Spec.Decision; stored.Expires == nil || !stored.Expires.Time.Equal(t0.Add(month)) {
				t.Errorf("stored with the end %v", stored.Expires)
			}
		})
	}
	// (the words that the controller goes by)
	if v1alpha1.DecisionLife != month || hostdisks.Ends(robotHost("1"), &v1alpha1.DiskDecision{}, t0) != nil {
		t.Error("a decision's life changed")
	}
}

// TestOlderCRDRefusesRescueSetting: on a cluster whose MeshiAccount CRD does
// not have the setting, a request that gives it fails by the name of the field
// and changes nothing, and so does one for a new account that would have it by
// default. Every other one goes through.
func TestOlderCRDRefusesRescueSetting(t *testing.T) {
	c := crdClientWith(t, crdsWithoutRescueSetting(t))
	namespace := storeNamespace(t, c)
	e := storeServer(t, c, namespace)
	const refused = "the MeshiAccount CRD in the cluster (meshiaccounts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know spec.acquisition.rescue; " +
		"upgrade meshi's CRDs (docs/install.md), then try again, or send acquisition.rescue: null"
	create := func(acquisition string) string {
		return `{"namespace": "` + namespace + `", "name": "robot-main", "type": "hetzner-robot", "paused": true, "credentials": {"login": "#ws+a", "password": "b"}, ` +
			`"inspection": {"registerKey": false}, "acquisition": ` + acquisition + `}`
	}
	for _, acquisition := range []string{`{"enabled": true, "rescue": {"required": true}}`, `{"enabled": true}`} {
		expectError(t, e.admin(http.MethodPost, "/api/v1/accounts", create(acquisition)), http.StatusInternalServerError, CodeInternal, refused)
	}
	path := "/api/v1/accounts/" + namespace + "/robot-main"
	expectError(t, e.admin(http.MethodGet, path, nil), http.StatusNotFound, CodeNotFound)
	if _, ok := e.getSecret(namespace, "robot-main-credentials"); ok {
		t.Error("a refused create left the credentials")
	}
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/accounts", create(`{"enabled": true, "rescue": null}`)), http.StatusCreated)
	before := e.getAccount(namespace, "robot-main").ResourceVersion
	for _, rescue := range []string{`{"required": true}`, `{"required": false}`, `{"trustFirstHostKey": true}`} {
		expectError(t, e.admin(http.MethodPatch, path, `{"description": "main", "acquisition": {"enabled": true, "rescue": `+rescue+`}}`), http.StatusInternalServerError, CodeInternal, refused)
	}
	if e.getAccount(namespace, "robot-main").ResourceVersion != before {
		t.Error("a refused patch changed the account")
	}
	for _, body := range []string{`{"acquisition": {"enabled": false}}`, `{"acquisition": {"enabled": true, "rescue": null}}`, `{"description": "main"}`} {
		rec := e.admin(http.MethodPatch, path, body)
		expectStatus(t, rec, http.StatusOK)
		if r := decode[Account](t, rec).Acquisition.Rescue; r.Answered || r.TrustFirstHostKey {
			t.Errorf("%s: %+v", body, r)
		}
	}
}

// crdsWithoutRescueSetting are the CRDs with a MeshiAccount that predates
// spec.acquisition.rescue.
func crdsWithoutRescueSetting(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files, err := filepath.Glob(filepath.Join(crdDir, "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("CRDs in %s: %v %v", crdDir, files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f, "_meshiaccounts.yaml") {
			var crd map[string]any
			if err := yaml.Unmarshal(data, &crd); err != nil {
				t.Fatal(err)
			}
			for _, v := range crd["spec"].(map[string]any)["versions"].([]any) {
				at := v.(map[string]any)["schema"].(map[string]any)["openAPIV3Schema"].(map[string]any)
				for _, field := range []string{"spec", "acquisition"} {
					at = at["properties"].(map[string]any)[field].(map[string]any)
				}
				fields := at["properties"].(map[string]any)
				if fields["rescue"] == nil {
					t.Fatal("the CRD has no spec.acquisition.rescue to take away")
				}
				delete(fields, "rescue")
				delete(at, "x-kubernetes-validations")
			}
			if data, err = yaml.Marshal(crd); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(dir, filepath.Base(f)), string(data))
	}
	return dir
}
