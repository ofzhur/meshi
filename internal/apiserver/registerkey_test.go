// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/sshkey"
)

const registerKeyPath = "/api/v1/accounts/default/robot-main"

// keySettings are the inspection settings of a robotAccount with a key.
func keySettings(registerKey bool) func(*v1alpha1.MeshiAccount) {
	return func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "our-key"}, User: "ops", Port: 2222, RegisterKey: registerKey}
	}
}

func passwordSettings(registerKey bool) func(*v1alpha1.MeshiAccount) {
	return func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "our-password"}, User: "root", Port: 22, RegisterKey: registerKey}
	}
}

// TestCreateAccountRegisterKey: the setting of a new account is on with a
// key unless the request says otherwise, and off without one.
func TestCreateAccountRegisterKey(t *testing.T) {
	key := testKey(t, "")
	for _, tt := range []struct {
		name       string
		inspection string
		want       bool
		stored     string // of spec.inspection.registerKey, as JSON; "" for none
	}{
		{"a key meshi makes", `{}`, true, "true"},
		{"a pasted key", `{"sshPrivateKey": ` + quote(key) + `}`, true, "true"},
		{"a Secret of its own", `{"existingSecret": "our-key"}`, true, "true"},
		{"a key and a password", `{"password": "pw-9Fk2"}`, true, "true"},
		{"a password only", `{"sshPrivateKey": null, "password": "pw-9Fk2"}`, false, ""},
		{"on", `{"registerKey": true}`, true, "true"},
		{"off", `{"registerKey": false}`, false, ""},
		{"null", `{"registerKey": null}`, false, ""},
		{"on, with a password only", `{"sshPrivateKey": null, "password": "pw-9Fk2", "registerKey": true}`, true, "true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			rec := e.admin(http.MethodPost, "/api/v1/accounts",
				`{"name": "robot-main", "type": "hetzner-robot", "credentials": {"login": "#ws+a", "password": "b"}, "inspection": `+tt.inspection+`}`)
			expectStatus(t, rec, http.StatusCreated)
			got := decode[Account](t, rec)
			if got.Inspection == nil || got.Inspection.RegisterKey != tt.want {
				t.Errorf("answer %+v", got.Inspection)
			}
			if got.SSH != nil && got.SSH.AtISP != nil {
				t.Errorf("a new account's key at the ISP %+v, want null: no sync has run", got.SSH.AtISP)
			}
			if got.SSH != nil && !strings.Contains(rec.Body.String(), `"atISP":null`) {
				t.Errorf("answer %s, want atISP null", rec.Body)
			}
			if stored := storedSetting(t, e.getAccount("default", "robot-main")); stored != tt.stored {
				t.Errorf("stored %q, want %q", stored, tt.stored)
			}
			evs := e.audit.Named(audit.APIWrite)
			if len(evs) != 1 || evs[0].Details["registerKey"] != onOff(tt.want) {
				t.Errorf("audit events %+v, want registerKey %s", evs, onOff(tt.want))
			}
		})
	}

	t.Run("no inspection", func(t *testing.T) {
		e := newEnv(t)
		expectStatus(t, e.admin(http.MethodPost, "/api/v1/accounts",
			`{"name": "robot-main", "type": "hetzner-robot", "credentials": {"login": "#ws+a", "password": "b"}}`), http.StatusCreated)
		if evs := e.audit.Named(audit.APIWrite); len(evs) != 1 || evs[0].Details["registerKey"] != "" {
			t.Errorf("audit events %+v, want no registerKey", evs)
		}
	})
	t.Run("no setting", func(t *testing.T) {
		rec := newEnv(t).admin(http.MethodPost, "/api/v1/accounts",
			`{"name": "robot-main", "type": "hetzner-robot", "credentials": {"login": "#ws+a", "password": "b"}, "inspection": {"registerKey": "yes"}}`)
		expectStatus(t, rec, http.StatusBadRequest)
	})
}

// storedSetting is the account's spec.inspection.registerKey as it is
// stored; "" for none.
func storedSetting(t *testing.T, a *v1alpha1.MeshiAccount) string {
	t.Helper()
	b, err := json.Marshal(a.Spec.Inspection)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	return string(fields["registerKey"])
}

// TestPatchAccountRegisterKey: what each patch leaves of the setting.
func TestPatchAccountRegisterKey(t *testing.T) {
	key := testKey(t, "")
	none := func(*v1alpha1.MeshiAccount) {}
	for _, tt := range []struct {
		name   string
		before func(*v1alpha1.MeshiAccount)
		body   string
		want   bool
		audit  string
	}{
		{"new settings with a key meshi makes", none, `{"inspection": {}}`, true, "on"},
		{"new settings with a pasted key", none, `{"inspection": {"sshPrivateKey": ` + quote(key) + `}}`, true, "on"},
		{"new settings with a password only", none, `{"inspection": {"sshPrivateKey": null, "password": "pw-9Fk2"}}`, false, ""},
		{"new settings, off", none, `{"inspection": {"registerKey": false}}`, false, ""},
		{"left out, it was off", keySettings(false), `{"inspection": {"auto": true}}`, false, ""},
		{"left out, it was on", keySettings(true), `{"inspection": {"auto": true}}`, true, ""},
		{"left out, another key", keySettings(true), `{"inspection": {"existingSecret": "their-key"}}`, true, ""},
		{"left out, the key goes", keySettings(true), `{"inspection": {"sshPrivateKey": null, "password": "pw-9Fk2"}}`, false, "off"},
		{"left out, a key for an account with a password only", passwordSettings(false), `{"inspection": {"sshPrivateKey": ` + quote(key) + `}}`, false, ""},
		{"left out, a password only that said on", passwordSettings(true), `{"inspection": {"sshPrivateKey": ` + quote(key) + `}}`, true, ""},
		{"on", keySettings(false), `{"inspection": {"registerKey": true, "user": "ops", "port": 2222, "auto": true}}`, true, "on"},
		{"on, as it was", keySettings(true), `{"inspection": {"registerKey": true}}`, true, ""},
		{"off", keySettings(true), `{"inspection": {"registerKey": false}}`, false, "off"},
		{"null", keySettings(true), `{"inspection": {"registerKey": null}}`, false, "off"},
		{"no settings any more", keySettings(true), `{"inspection": null}`, false, "off"},
		{"another field", keySettings(true), `{"paused": true}`, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, robotAccount(tt.before))
			rec := e.admin(http.MethodPatch, registerKeyPath, tt.body)
			expectStatus(t, rec, http.StatusOK)
			got, stored := decode[Account](t, rec).Inspection, e.getAccount("default", "robot-main").Spec.Inspection
			if (got != nil && got.RegisterKey) != tt.want || registersKey(stored) != tt.want {
				t.Errorf("answer %+v, stored %+v, want %v", got, stored, tt.want)
			}
			evs := e.audit.Named(audit.APIWrite)
			if len(evs) != 1 || evs[0].Details["registerKey"] != tt.audit {
				t.Errorf("audit events %+v, want registerKey %q", evs, tt.audit)
			}
		})
	}
}

// TestPatchAccountRegisterKeyMeanwhile: a patch that leaves the setting out
// keeps the one that is there when it is written, not the one it read: it
// neither takes back somebody's consent nor gives it again.
func TestPatchAccountRegisterKeyMeanwhile(t *testing.T) {
	for _, was := range []bool{false, true} {
		changed := false
		e := newEnvWith(t, envConfig{interceptors: &interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if a, ok := obj.(*v1alpha1.MeshiAccount); ok && !changed {
					changed = true
					fresh := &v1alpha1.MeshiAccount{}
					if err := c.Get(ctx, client.ObjectKeyFromObject(a), fresh); err != nil {
						return err
					}
					fresh.Spec.Inspection.RegisterKey = !was
					if err := c.Update(ctx, fresh); err != nil {
						return err
					}
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}}, robotAccount(keySettings(was)))
		expectStatus(t, e.admin(http.MethodPatch, registerKeyPath, `{"inspection": {"auto": true}}`), http.StatusOK)
		if in := e.getAccount("default", "robot-main").Spec.Inspection; in.RegisterKey == was || !in.Auto {
			t.Errorf("it was %v and turned meanwhile: stored %+v", was, in)
		}
	}
}

// TestRegisterKeyNeedsAccountsWrite: operators and viewers change nothing of
// it, and the refusal is recorded.
func TestRegisterKeyNeedsAccountsWrite(t *testing.T) {
	ts := newTestSessions()
	for name, role := range map[string]authz.Role{"otto": authz.RoleOperator, "vera": authz.RoleViewer} {
		ts.add("s-"+name, name, authz.RoleGrant{Role: role, Namespaces: []string{ns}})
	}
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(keySettings(false)))
	for _, session := range []string{"s-otto", "s-vera"} {
		rec := e.as(session, http.MethodPatch, registerKeyPath, json.RawMessage(`{"inspection": {"registerKey": true}}`))
		expectError(t, rec, http.StatusForbidden, CodeForbidden)
	}
	if registersKey(e.getAccount(ns, "robot-main").Spec.Inspection) {
		t.Error("a refused patch turned it on")
	}
}

// TestRegisterKeyRefusedPatch: a request that fails says in the audit log
// what it set out to change.
func TestRegisterKeyRefusedPatch(t *testing.T) {
	e := newEnvWith(t, envConfig{interceptors: &interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if o := new(client.PatchOptions).ApplyOptions(opts); len(o.DryRun) == 0 {
				return errors.New("injected failure")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}}, robotAccount(keySettings(false)))
	expectStatus(t, e.admin(http.MethodPatch, registerKeyPath, `{"inspection": {"registerKey": true}}`), http.StatusInternalServerError)
	if evs := e.audit.Named(audit.APIWrite); len(evs) != 1 || evs[0].Outcome != audit.Failure || evs[0].Details["registerKey"] != "on" {
		t.Errorf("audit events %+v", evs)
	}
}

// TestAccountSSHAtISP: what the last sync found out of the key at the ISP,
// in the account's answer and in those of the requests that touch the key.
func TestAccountSSHAtISP(t *testing.T) {
	priv, pub, err := sshkey.Generate("default", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	secret := func(name string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}, Data: map[string][]byte{v1alpha1.SSHPrivateKey: priv}}
	}
	other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "their-key"}, Data: map[string][]byte{v1alpha1.SSHPrivateKey: []byte(testKey(t, ""))}}
	at := SSHKeyAtISP{Name: "ops laptop", Message: "meshi could not ask the ISP for the key: x; it tries again at the next sync"}
	account := func(on bool) *v1alpha1.MeshiAccount {
		return robotAccount(keySettings(on), func(a *v1alpha1.MeshiAccount) {
			d := sshkey.Describe(pub, "default", "robot-main")
			a.Status.SSH = &v1alpha1.AccountSSH{
				PublicKey: d.Line, FingerprintSHA256: d.SHA256, FingerprintMD5: d.MD5,
				AtISP: &v1alpha1.SSHKeyAtISP{Name: at.Name, Message: at.Message},
			}
		})
	}
	for _, tt := range []struct {
		name, method, path, body string
		on, want                 bool
	}{
		{"read", http.MethodGet, "", "", true, true},
		{"read, with the setting off", http.MethodGet, "", "", false, false},
		{"another setting", http.MethodPatch, "", `{"inspection": {"auto": true}}`, true, true},
		{"turned off", http.MethodPatch, "", `{"inspection": {"registerKey": false}}`, true, false},
		{"the same key from another Secret", http.MethodPatch, "", `{"inspection": {"existingSecret": "same-key"}}`, true, true},
		{"another key", http.MethodPatch, "", `{"inspection": {"existingSecret": "their-key"}}`, true, false},
		{"a pasted key", http.MethodPatch, "", `{"inspection": {"sshPrivateKey": ` + quote(testKey(t, "")) + `}}`, true, false},
		{"New key…", http.MethodPost, "/ssh-key", "", true, false},
		{"a sync", http.MethodPost, "/sync", "", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, account(tt.on), secret("our-key"), secret("same-key"), other)
			var body any
			if tt.body != "" {
				body = tt.body
			}
			rec := e.admin(tt.method, registerKeyPath+tt.path, body)
			if rec.Code >= http.StatusBadRequest {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			got := decode[Account](t, rec).SSH
			switch {
			case got == nil || got.PublicKey == "":
				t.Errorf("ssh %+v", got)
			case (got.AtISP != nil) != tt.want, got.AtISP != nil && *got.AtISP != at:
				t.Errorf("the key at the ISP %+v", got.AtISP)
			}
		})
	}
}

// TestCredentialsStartASync: new credentials ask for a sync, which is what
// shows whether they are right; no other change does, and neither does one
// that is refused.
func TestCredentialsStartASync(t *testing.T) {
	acct := robotAccount()
	e := newEnv(t, acct, managedSecret("default", "robot-main-credentials", acct, map[string]string{"login": "old", "password": "old"}))
	asked := func() string {
		return e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSyncRequested]
	}
	expectStatus(t, e.admin(http.MethodPatch, registerKeyPath, `{"description": "main"}`), http.StatusOK)
	expectStatus(t, e.admin(http.MethodPatch, registerKeyPath, `{"credentials": {"login": "#ws+new"}}`), http.StatusUnprocessableEntity)
	if got := asked(); got != "" {
		t.Errorf("a sync was asked for: %q", got)
	}
	expectStatus(t, e.admin(http.MethodPatch, registerKeyPath, `{"credentials": {"login": "#ws+new", "password": "new"}}`), http.StatusOK)
	if got, want := asked(), t0.UTC().Format(time.RFC3339Nano); got != want {
		t.Errorf("the request for a sync %q, want %q", got, want)
	}
}

// olderAccountCRDs are the CRDs with a MeshiAccount that predates
// spec.inspection.registerKey.
func olderAccountCRDs(t *testing.T) string {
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
				for _, field := range []string{"spec", "inspection"} {
					at = at["properties"].(map[string]any)[field].(map[string]any)
				}
				fields := at["properties"].(map[string]any)
				if fields["registerKey"] == nil {
					t.Fatal("the CRD has no spec.inspection.registerKey to take away")
				}
				delete(fields, "registerKey")
			}
			if data, err = yaml.Marshal(crd); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(dir, filepath.Base(f)), string(data))
	}
	return dir
}

// TestOlderCRDRefusesRegisterKey: on a cluster whose MeshiAccount CRD
// predates the setting, a request that turns it on, also by leaving it out,
// fails by the name of the field and leaves nothing behind. Every other
// request goes through.
func TestOlderCRDRefusesRegisterKey(t *testing.T) {
	c := crdClientWith(t, olderAccountCRDs(t))
	namespace := storeNamespace(t, c)
	e := storeServer(t, c, namespace)
	refused := []string{
		"the MeshiAccount CRD in the cluster (meshiaccounts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know spec.inspection.registerKey; " +
			"upgrade meshi's CRDs (docs/install.md), then try again, or send registerKey: false",
	}
	secrets := func() string {
		var list corev1.SecretList
		if err := c.List(t.Context(), &list, client.InNamespace(namespace)); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, s := range list.Items {
			names = append(names, s.Name)
		}
		return strings.Join(names, " ")
	}
	create := func(name, inspection string) string {
		return `{"namespace": "` + namespace + `", "name": "` + name + `", "type": "hetzner-robot", "paused": true, ` +
			`"credentials": {"login": "#ws+a", "password": "b"}, "inspection": ` + inspection + `}`
	}
	for _, inspection := range []string{`{}`, `{"registerKey": true, "password": "pw-9Fk2"}`} {
		expectError(t, e.admin(http.MethodPost, "/api/v1/accounts", create("robot-main", inspection)), http.StatusInternalServerError, CodeInternal, refused...)
		if got := secrets(); got != "" {
			t.Errorf("a refused create left %s", got)
		}
		expectError(t, e.admin(http.MethodGet, "/api/v1/accounts/"+namespace+"/robot-main", nil), http.StatusNotFound, CodeNotFound)
	}

	expectStatus(t, e.admin(http.MethodPost, "/api/v1/accounts", create("robot-main", `{"registerKey": false}`)), http.StatusCreated)
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/accounts", create("robot-second", `{"sshPrivateKey": null, "password": "pw-9Fk2"}`)), http.StatusCreated)
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/accounts",
		`{"namespace": "`+namespace+`", "name": "robot-third", "type": "hetzner-robot", "paused": true, "credentials": {"login": "#ws+a", "password": "b"}}`), http.StatusCreated)

	path := "/api/v1/accounts/" + namespace + "/"
	for name, body := range map[string]string{
		"robot-main":  `{"description": "main", "credentials": {"login": "#ws+new", "password": "new"}, "inspection": {"registerKey": true, "password": "pw-3Rt8"}}`,
		"robot-third": `{"inspection": {}}`,
	} {
		before, beforeSecrets := e.getAccount(namespace, name), secrets()
		expectError(t, e.admin(http.MethodPatch, path+name, body), http.StatusInternalServerError, CodeInternal, refused...)
		if after := e.getAccount(namespace, name); after.ResourceVersion != before.ResourceVersion {
			t.Errorf("a refused patch changed %s: %+v", name, after.Spec)
		}
		if got := secrets(); got != beforeSecrets {
			t.Errorf("a refused patch of %s left %s, it was %s", name, got, beforeSecrets)
		}
		if sec, ok := e.getSecret(namespace, name+"-credentials"); !ok || string(sec.Data["login"]) != "#ws+a" {
			t.Errorf("a refused patch of %s changed the credentials", name)
		}
	}
	for name, body := range map[string]string{
		"robot-main":   `{"description": "main", "inspection": {"auto": true}}`,
		"robot-second": `{"inspection": {"registerKey": null, "user": "ops"}}`,
		"robot-third":  `{"inspection": {"registerKey": false}}`,
	} {
		rec := e.admin(http.MethodPatch, path+name, body)
		expectStatus(t, rec, http.StatusOK)
		if in := decode[Account](t, rec).Inspection; in == nil || in.RegisterKey {
			t.Errorf("%s: %+v", name, in)
		}
	}
}
