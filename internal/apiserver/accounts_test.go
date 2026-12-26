// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// testKey is an SSH private key, OpenSSH form; with a passphrase when one
// is given.
func testKey(t testing.TB, passphrase string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, "test key")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "test key", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block))
}

func TestListAccounts(t *testing.T) {
	e := newEnv(t,
		robotAccount(func(a *v1alpha1.MeshiAccount) {
			a.Spec.SyncInterval = &metav1.Duration{Duration: time.Hour}
			a.Spec.HostLabels = map[string]string{"env": "prod"}
			a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
		}),
		cloudAccount("default", "cloud-a", func(a *v1alpha1.MeshiAccount) {
			a.Spec.Paused = true
			a.Status.Conditions = []metav1.Condition{
				condition(v1alpha1.ConditionReady, metav1.ConditionTrue, "ProviderBuilt", ""),
				condition(v1alpha1.ConditionSynced, metav1.ConditionFalse, "Paused", ""),
			}
		}),
		cloudAccount("team-b", "cloud-b", func(a *v1alpha1.MeshiAccount) {
			a.Status.Conditions = []metav1.Condition{
				condition(v1alpha1.ConditionReady, metav1.ConditionFalse, "CredentialsMissing", "secret team-b/cloud-b-credentials not found"),
			}
		}),
	)
	rec := e.admin(http.MethodGet, "/api/v1/accounts", nil)
	expectStatus(t, rec, http.StatusOK)
	list := decode[AccountList](t, rec)
	var names []string
	for _, a := range list.Items {
		names = append(names, a.Namespace+"/"+a.Name)
	}
	if got := strings.Join(names, " "); got != "default/cloud-a default/robot-main team-b/cloud-b" {
		t.Fatalf("accounts %q, want sorted by namespace and name", got)
	}
	cloudA, robot, cloudB := list.Items[0], list.Items[1], list.Items[2]

	if robot.SyncInterval != "1h0m0s" || cloudA.SyncInterval != "15m0s" {
		t.Errorf("syncInterval %q and %q, want 1h0m0s and the default 15m0s", robot.SyncInterval, cloudA.SyncInterval)
	}
	if robot.Inspection == nil || *robot.Inspection != (AccountInspection{SSHKeySecret: "robot-main-ssh", User: "root", Port: 22}) {
		t.Errorf("inspection %+v, want robot-main-ssh root 22", robot.Inspection)
	}
	if !robot.Ready || !robot.Synced || robot.Message != "" || robot.Hosts != 2 || len(robot.Capabilities) != len(allCapabilities) {
		t.Errorf("robot account state %+v", robot)
	}
	if robot.CredentialsSecret != "robot-main-credentials" || robot.HostLabels["env"] != "prod" || robot.LastSyncTime == nil || !robot.LastSyncTime.Equal(t0) {
		t.Errorf("robot account %+v", robot)
	}
	if !cloudA.Paused || !cloudA.Ready || cloudA.Synced || cloudA.Message != "Paused" {
		t.Errorf("paused account %+v, want ready, not synced, message Paused", cloudA)
	}
	if cloudB.Ready || cloudB.Message != "secret team-b/cloud-b-credentials not found" {
		t.Errorf("failing account %+v", cloudB)
	}

	// The null and empty rules.
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	b := raw.Items[2]
	for key, want := range map[string]string{
		"inspection": "null", "lastSyncTime": "null", "lastSyncAttempt": "null",
		"hostLabels": "{}", "capabilities": "[]", "lastSyncError": `""`, "description": `""`,
	} {
		if got := string(b[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	if _, ok := b["credentials"]; ok {
		t.Error("the account shows credentials")
	}

	rec = e.admin(http.MethodGet, "/api/v1/accounts?namespace=team-b", nil)
	expectStatus(t, rec, http.StatusOK)
	if got := decode[AccountList](t, rec).Items; len(got) != 1 || got[0].Name != "cloud-b" {
		t.Errorf("namespace filter: %+v", got)
	}
	rec = e.admin(http.MethodGet, "/api/v1/accounts?namespace=nothing-here", nil)
	expectStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("empty list %s, want items []", rec.Body.String())
	}
}

func TestGetAccount(t *testing.T) {
	e := newEnv(t, robotAccount())
	rec := e.admin(http.MethodGet, "/api/v1/accounts/default/robot-main", nil)
	expectStatus(t, rec, http.StatusOK)
	if a := decode[Account](t, rec); a.Name != "robot-main" || a.Type != "hetzner-robot" {
		t.Errorf("account %+v", a)
	}
	rec = e.admin(http.MethodGet, "/api/v1/accounts/default/nope", nil)
	expectError(t, rec, http.StatusNotFound, CodeNotFound, "meshiaccount default/nope not found")
}

func TestCreateAccount(t *testing.T) {
	e := newEnv(t)
	body := map[string]any{
		"name":         "robot-main",
		"type":         "hetzner-robot",
		"description":  "the main Robot account",
		"syncInterval": "30m",
		"hostLabels":   map[string]string{"env": "prod"},
		"credentials":  map[string]string{"login": "#ws+example", "password": "example-password"},
	}
	rec := e.admin(http.MethodPost, "/api/v1/accounts", body)
	expectStatus(t, rec, http.StatusCreated)
	got := decode[Account](t, rec)
	if got.Namespace != "default" || got.Name != "robot-main" || got.SyncInterval != "30m0s" || got.CredentialsSecret != "robot-main-credentials" || got.Description != "the main Robot account" {
		t.Errorf("answer %+v", got)
	}
	acct := e.getAccount("default", "robot-main")
	if acct.Spec.Type != v1alpha1.ProviderHetznerRobot || acct.Spec.CredentialsRef.Name != "robot-main-credentials" || acct.Spec.SyncInterval.Duration != 30*time.Minute || acct.Spec.HostLabels["env"] != "prod" || acct.Spec.Inspection != nil {
		t.Errorf("account spec %+v", acct.Spec)
	}
	sec, ok := e.getSecret("default", "robot-main-credentials")
	if !ok {
		t.Fatal("the credentials Secret was not created")
	}
	if sec.Labels[v1alpha1.LabelManagedBy] != "meshi" || string(sec.Data["login"]) != "#ws+example" || string(sec.Data["password"]) != "example-password" || sec.Type != corev1.SecretTypeOpaque {
		t.Errorf("secret %+v", sec)
	}
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Kind != "MeshiAccount" || sec.OwnerReferences[0].Name != "robot-main" || sec.OwnerReferences[0].UID != acct.UID || acct.UID == "" {
		t.Errorf("secret owners %+v, want the account (uid %s)", sec.OwnerReferences, acct.UID)
	}

	// Again: the account is there.
	rec = e.admin(http.MethodPost, "/api/v1/accounts", body)
	expectError(t, rec, http.StatusConflict, CodeConflict, "meshiaccount default/robot-main already exists")
}

func TestCreateAccountExistingSecretAndInspection(t *testing.T) {
	e := newEnv(t)
	key := testKey(t, "")
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace":      "team-a",
		"name":           "cloud-main",
		"type":           "hetzner-cloud",
		"existingSecret": "my-cloud-token",
		"paused":         true,
		"inspection":     map[string]any{"sshPrivateKey": key, "user": "admin", "port": 2222, "auto": true},
	})
	expectStatus(t, rec, http.StatusCreated)
	got := decode[Account](t, rec)
	if got.CredentialsSecret != "my-cloud-token" || !got.Paused || got.Inspection == nil || *got.Inspection != (AccountInspection{SSHKeySecret: "cloud-main-ssh", User: "admin", Port: 2222, Auto: true, RegisterKey: true}) {
		t.Errorf("answer %+v inspection %+v", got, got.Inspection)
	}
	if _, ok := e.getSecret("team-a", "cloud-main-credentials"); ok {
		t.Error("a credentials Secret was made for an account on an existing Secret")
	}
	sec, ok := e.getSecret("team-a", "cloud-main-ssh")
	if !ok {
		t.Fatal("the SSH Secret was not created")
	}
	acct := e.getAccount("team-a", "cloud-main")
	if sec.Type != corev1.SecretTypeSSHAuth || string(sec.Data[v1alpha1.SSHPrivateKey]) != key || sec.Labels[v1alpha1.LabelManagedBy] != "meshi" || len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != acct.UID {
		t.Errorf("ssh secret %+v", sec)
	}

	// Inspection on an existing key Secret, defaults filled in.
	rec = e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-two", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"existingSecret": "shared-ssh-key"},
	})
	expectStatus(t, rec, http.StatusCreated)
	acct = e.getAccount("default", "cloud-two")
	if in := acct.Spec.Inspection; in == nil || refName(in.SSHKeyRef) != "shared-ssh-key" || in.User != "root" || in.Port != 22 || in.Auto {
		t.Errorf("inspection %+v", acct.Spec.Inspection)
	}
}

func TestCreateAccountValidation(t *testing.T) {
	valid := func() map[string]any {
		return map[string]any{
			"name": "robot-main", "type": "hetzner-robot",
			"credentials": map[string]string{"login": "#ws+example", "password": "example-password"},
		}
	}
	with := func(mod func(map[string]any)) map[string]any {
		b := valid()
		mod(b)
		return b
	}
	tests := []struct {
		name   string
		body   any
		status int
		code   string
		parts  []string
	}{
		{"malformed JSON", `{"name": `, http.StatusBadRequest, CodeBadRequest, []string{"malformed JSON"}},
		{"unknown field", with(func(b map[string]any) { b["token"] = "x" }), http.StatusBadRequest, CodeBadRequest, []string{`unknown field "token"`}},
		{"wrong type", with(func(b map[string]any) { b["paused"] = "yes" }), http.StatusBadRequest, CodeBadRequest, []string{"paused"}},
		{"two values", `{"name":"a"} {"name":"b"}`, http.StatusBadRequest, CodeBadRequest, []string{"after the JSON value"}},
		{"empty body", "", http.StatusBadRequest, CodeBadRequest, []string{"empty"}},
		{"no name", with(func(b map[string]any) { delete(b, "name") }), http.StatusUnprocessableEntity, CodeInvalid, []string{"name: is required"}},
		{"upper-case name", with(func(b map[string]any) { b["name"] = "Robot" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"name:", "DNS-1123"}},
		{"long name", with(func(b map[string]any) { b["name"] = strings.Repeat("a", 41) }), http.StatusUnprocessableEntity, CodeInvalid, []string{"name: must be at most 40 characters"}},
		{"bad namespace", with(func(b map[string]any) { b["namespace"] = "Team_A" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"namespace:"}},
		{"unknown type", with(func(b map[string]any) { b["type"] = "hetzner-storage" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"type: must be one of hetzner-robot, hetzner-cloud"}},
		{"unsupported ump type", with(func(b map[string]any) { b["type"] = "vultr" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"type:"}},
		{"both credentials and secret", with(func(b map[string]any) { b["existingSecret"] = "x" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"credentials: give credentials or existingSecret, not both"}},
		{"neither", with(func(b map[string]any) { delete(b, "credentials") }), http.StatusUnprocessableEntity, CodeInvalid, []string{"credentials:"}},
		{"unknown credential", with(func(b map[string]any) {
			b["credentials"] = map[string]string{"login": "l", "password": "p", "token": "t"}
		}), http.StatusUnprocessableEntity, CodeInvalid, []string{"credentials.token: is not a setting of provider type hetzner-robot"}},
		{"missing required credential", with(func(b map[string]any) { b["credentials"] = map[string]string{"login": "l"} }), http.StatusUnprocessableEntity, CodeInvalid, []string{"credentials.password: is required"}},
		{"blank required credential", with(func(b map[string]any) { b["credentials"] = map[string]string{"login": "l", "password": "  "} }), http.StatusUnprocessableEntity, CodeInvalid, []string{"credentials.password: is required"}},
		{"bad secret name", with(func(b map[string]any) { delete(b, "credentials"); b["existingSecret"] = "Bad_Name" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"existingSecret:"}},
		{"short sync interval", with(func(b map[string]any) { b["syncInterval"] = "30s" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"syncInterval: must be at least 1m0s"}},
		{"bad sync interval", with(func(b map[string]any) { b["syncInterval"] = "often" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"syncInterval:", "not a duration"}},
		{"system host label", with(func(b map[string]any) { b["hostLabels"] = map[string]string{"meshi.zhurko.de/account": "x"} }), http.StatusUnprocessableEntity, CodeInvalid, []string{"hostLabels:", "meshi's own"}},
		{"bad host label key", with(func(b map[string]any) { b["hostLabels"] = map[string]string{"bad key": "x"} }), http.StatusUnprocessableEntity, CodeInvalid, []string{"hostLabels: key \"bad key\""}},
		{"bad host label value", with(func(b map[string]any) { b["hostLabels"] = map[string]string{"env": "not ok"} }), http.StatusUnprocessableEntity, CodeInvalid, []string{"hostLabels: value of \"env\""}},
		{"long description", with(func(b map[string]any) { b["description"] = strings.Repeat("x", 1025) }), http.StatusUnprocessableEntity, CodeInvalid, []string{"description: must be at most 1024 characters, not 1025"}},
		{"long description, not ASCII", with(func(b map[string]any) { b["description"] = strings.Repeat("é", 1025) }), http.StatusUnprocessableEntity, CodeInvalid, []string{"description: must be at most 1024 characters, not 1025"}},
		{"too many host labels", with(func(b map[string]any) { b["hostLabels"] = manyLabels(65) }), http.StatusUnprocessableEntity, CodeInvalid, []string{"hostLabels: must have at most 64 entries, not 65"}},
		{"inspection without key or password", with(func(b map[string]any) { b["inspection"] = map[string]any{"sshPrivateKey": nil, "user": "root"} }), http.StatusUnprocessableEntity, CodeInvalid, []string{"inspection: the account would have neither a key nor a password"}},
		{"inspection with both", with(func(b map[string]any) {
			b["inspection"] = map[string]any{"sshPrivateKey": "x", "existingSecret": "y"}
		}), http.StatusUnprocessableEntity, CodeInvalid, []string{"inspection: give sshPrivateKey or existingSecret, not both"}},
		{"inspection bad key", with(func(b map[string]any) { b["inspection"] = map[string]any{"sshPrivateKey": "not a key"} }), http.StatusUnprocessableEntity, CodeInvalid, []string{"inspection.sshPrivateKey: is not an SSH private key"}},
		{"inspection bad port", with(func(b map[string]any) {
			b["inspection"] = map[string]any{"existingSecret": "k", "port": 70000}
		}), http.StatusUnprocessableEntity, CodeInvalid, []string{"inspection.port"}},
		{"inspection bad user", with(func(b map[string]any) {
			b["inspection"] = map[string]any{"existingSecret": "k", "user": "two words"}
		}), http.StatusUnprocessableEntity, CodeInvalid, []string{"inspection.user"}},
		{"inspection unknown field", with(func(b map[string]any) {
			b["inspection"] = map[string]any{"existingSecret": "k", "privateKey": "x"}
		}), http.StatusBadRequest, CodeBadRequest, []string{"privateKey"}},
		{"several problems", with(func(b map[string]any) { b["name"] = "Robot"; b["syncInterval"] = "1s" }), http.StatusUnprocessableEntity, CodeInvalid, []string{"name:", "syncInterval:"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			rec := e.admin(http.MethodPost, "/api/v1/accounts", tt.body)
			expectError(t, rec, tt.status, tt.code, tt.parts...)
			var secrets corev1.SecretList
			if err := e.client.List(context.Background(), &secrets); err != nil {
				t.Fatal(err)
			}
			if len(secrets.Items) != 0 {
				t.Errorf("a refused request left Secrets: %d", len(secrets.Items))
			}
		})
	}
}

// manyLabels is n valid labels.
func manyLabels(n int) map[string]string {
	m := make(map[string]string, n)
	for i := range n {
		m[fmt.Sprintf("example.com/label-%d", i)] = "x"
	}
	return m
}

// TestAccountLimits: a description counts characters as Kubernetes does,
// not bytes; hostLabels takes 64 entries and no more.
func TestAccountLimits(t *testing.T) {
	e := newEnv(t)
	desc := strings.Repeat("é", 1024) // 2048 bytes
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-main", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"description": desc, "hostLabels": manyLabels(64),
	})
	expectStatus(t, rec, http.StatusCreated)
	acct := e.getAccount("default", "cloud-main")
	if acct.Spec.Description != desc || len(acct.Spec.HostLabels) != 64 {
		t.Errorf("stored description of %d bytes, %d host labels", len(acct.Spec.Description), len(acct.Spec.HostLabels))
	}

	path := "/api/v1/accounts/default/cloud-main"
	rec = e.admin(http.MethodPatch, path, map[string]any{"hostLabels": manyLabels(65)})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "hostLabels: must have at most 64 entries, not 65")
	rec = e.admin(http.MethodPatch, path, map[string]any{"description": strings.Repeat("€", 1025)})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "description: must be at most 1024 characters, not 1025")
	if a := e.getAccount("default", "cloud-main"); a.Spec.Description != desc || len(a.Spec.HostLabels) != 64 {
		t.Error("a refused patch changed the account")
	}
	desc = strings.Repeat("€", 1024) // 3072 bytes
	rec = e.admin(http.MethodPatch, path, map[string]any{"description": desc, "hostLabels": map[string]string{"env": "prod"}})
	expectStatus(t, rec, http.StatusOK)
	if a := decode[Account](t, rec); a.Description != desc || len(a.HostLabels) != 1 {
		t.Errorf("answer: description of %d bytes, host labels %v", len(a.Description), a.HostLabels)
	}
}

func TestCreateAccountPassphraseKey(t *testing.T) {
	e := newEnv(t)
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-main", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"sshPrivateKey": testKey(t, "secret words")},
	})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "inspection.sshPrivateKey: is protected by a passphrase")
}

func TestCreateAccountContentType(t *testing.T) {
	e := newEnv(t)
	req := `{"name":"cloud-main","type":"hetzner-cloud","credentials":{"token":"t"}}`
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		r := newRequest(t, http.MethodPost, "/api/v1/accounts", req)
		r.Header.Set("Authorization", "Bearer "+adminToken)
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		rec := serve(e, r)
		expectError(t, rec, http.StatusBadRequest, CodeBadRequest, "Content-Type must be application/json")
	}
	r := newRequest(t, http.MethodPost, "/api/v1/accounts", req)
	r.Header.Set("Authorization", "Bearer "+adminToken)
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	expectStatus(t, serve(e, r), http.StatusCreated)
}

func TestCreateAccountBodyLimit(t *testing.T) {
	e := newEnv(t)
	big := `{"name":"cloud-main","type":"hetzner-cloud","description":"` + strings.Repeat("x", maxBodyBytes) + `"}`
	rec := e.admin(http.MethodPost, "/api/v1/accounts", big)
	expectError(t, rec, http.StatusBadRequest, CodeBadRequest, "larger than")
}

func TestCreateAccountSecretTaken(t *testing.T) {
	taken := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-credentials"}}
	e := newEnv(t, taken)
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "robot-main", "type": "hetzner-robot", "credentials": map[string]string{"login": "l", "password": "p"},
	})
	expectError(t, rec, http.StatusConflict, CodeConflict, "secret default/robot-main-credentials already exists")
	var list v1alpha1.MeshiAccountList
	if err := e.client.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Error("the account was created")
	}
	if sec, _ := e.getSecret("default", "robot-main-credentials"); sec.Labels[v1alpha1.LabelManagedBy] != "" {
		t.Error("the Secret that was there was changed")
	}
}

func TestCreateAccountCleansUpSecrets(t *testing.T) {
	failAccount := interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(*v1alpha1.MeshiAccount); ok {
			return errors.New("injected failure")
		}
		return c.Create(ctx, obj, opts...)
	}}
	e := newEnvWith(t, envConfig{interceptors: &failAccount})
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-main", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"sshPrivateKey": testKey(t, "")},
	})
	expectError(t, rec, http.StatusInternalServerError, CodeInternal, "creating meshiaccount default/cloud-main", "injected failure")
	var secrets corev1.SecretList
	if err := e.client.List(context.Background(), &secrets); err != nil {
		t.Fatal(err)
	}
	if len(secrets.Items) != 0 {
		t.Errorf("Secrets left after the account failed: %d", len(secrets.Items))
	}
}

func TestPatchAccount(t *testing.T) {
	acct := robotAccount(func(a *v1alpha1.MeshiAccount) {
		a.Spec.SyncInterval = &metav1.Duration{Duration: time.Hour}
		a.Spec.HostLabels = map[string]string{"env": "prod", "team": "a"}
		a.Spec.Description = "old"
	})
	e := newEnv(t, acct, managedSecret("default", "robot-main-credentials", acct, map[string]string{"login": "old", "password": "old"}))

	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{
		"description": "new", "paused": true, "syncInterval": "", "hostLabels": map[string]string{"env": "dev"},
	})
	expectStatus(t, rec, http.StatusOK)
	got := decode[Account](t, rec)
	if got.Description != "new" || !got.Paused || got.SyncInterval != "15m0s" || len(got.HostLabels) != 1 || got.HostLabels["env"] != "dev" {
		t.Errorf("answer %+v", got)
	}
	a := e.getAccount("default", "robot-main")
	if a.Spec.SyncInterval != nil || len(a.Spec.HostLabels) != 1 || a.Spec.HostLabels["team"] != "" || !a.Spec.Paused {
		t.Errorf("spec %+v", a.Spec)
	}

	// Fields left out stay; null clears.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"syncInterval":"2h","hostLabels":null}`)
	expectStatus(t, rec, http.StatusOK)
	a = e.getAccount("default", "robot-main")
	if a.Spec.SyncInterval.Duration != 2*time.Hour || a.Spec.HostLabels != nil || a.Spec.Description != "new" || !a.Spec.Paused {
		t.Errorf("spec %+v", a.Spec)
	}

	// Rotation replaces the managed Secret's data.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{
		"credentials": map[string]string{"login": "#ws+new", "password": "new-password"},
	})
	expectStatus(t, rec, http.StatusOK)
	sec, _ := e.getSecret("default", "robot-main-credentials")
	if string(sec.Data["login"]) != "#ws+new" || string(sec.Data["password"]) != "new-password" || len(sec.Data) != 2 {
		t.Errorf("secret data %v", sec.Data)
	}

	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"credentials": map[string]string{"login": "x"}})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "credentials.password: is required")
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"credentials":null}`)
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "credentials: cannot be removed")
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"syncInterval":"10s"}`)
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "syncInterval")
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"hostLabels":{"meshi.zhurko.de/kind":"x"}}`)
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "hostLabels")
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"type":"hetzner-cloud"}`)
	expectError(t, rec, http.StatusBadRequest, CodeBadRequest, `unknown field "type"`)
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/nope", `{"paused":false}`)
	expectError(t, rec, http.StatusNotFound, CodeNotFound, "meshiaccount default/nope not found")
}

func TestPatchAccountCredentialsOnExistingSecret(t *testing.T) {
	acct := robotAccount()
	unmanaged := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-credentials"}, Data: bytesMap(map[string]string{"login": "l", "password": "p"})}
	e := newEnv(t, acct, unmanaged)
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"credentials": map[string]string{"login": "x", "password": "y"}})
	expectError(t, rec, http.StatusConflict, CodeConflict, "meshi does not manage")
	sec, _ := e.getSecret("default", "robot-main-credentials")
	if string(sec.Data["login"]) != "l" {
		t.Error("an unmanaged Secret was changed")
	}

	// Another account's managed Secret is not this account's.
	other := cloudAccount("default", "other")
	e = newEnv(t, acct, other, managedSecret("default", "robot-main-credentials", other, map[string]string{"login": "l", "password": "p"}))
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"credentials": map[string]string{"login": "x", "password": "y"}})
	expectError(t, rec, http.StatusConflict, CodeConflict)

	// One of a name of its own that is not there.
	acct = robotAccount()
	acct.Spec.CredentialsRef.Name = "my-robot"
	e = newEnv(t, acct)
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"credentials": map[string]string{"login": "x", "password": "y"}})
	expectError(t, rec, http.StatusConflict, CodeConflict, "uses the existing secret default/my-robot, which is not there")
	for _, name := range []string{"my-robot", "robot-main-credentials"} {
		if _, ok := e.getSecret("default", name); ok {
			t.Errorf("there is a Secret %s", name)
		}
	}
}

// TestPatchAccountCredentialsGone: new credentials make the API's own
// Secret again when it is gone, such as with the lost key of a database.
// The account gets one like that of a new account, and is synced.
func TestPatchAccountCredentialsGone(t *testing.T) {
	t.Run("without a store", func(t *testing.T) { patchCredentialsGone(t, newEnv(t, robotAccount())) })
	t.Run("on a store", func(t *testing.T) {
		c := crdClient(t)
		acct := robotAccount(func(a *v1alpha1.MeshiAccount) { a.UID, a.CreationTimestamp = "", metav1.Time{} })
		if err := c.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
		tokens := t.TempDir()
		writeFile(t, filepath.Join(tokens, "admin"), adminToken)
		srv, err := New(Options{Client: c, TokensDir: tokens, DefaultNamespace: ns, Version: "v0.1.0-test"})
		if err != nil {
			t.Fatal(err)
		}
		patchCredentialsGone(t, &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: tokens})
	})
}

// patchCredentialsGone is the test on the account robot-main of e, which
// has no Secret.
func patchCredentialsGone(t *testing.T, e *testEnv) {
	t.Helper()
	uid := e.getAccount("default", "robot-main").UID
	body := func(password string) map[string]any {
		return map[string]any{"credentials": map[string]string{"login": "#ws+new", "password": password}}
	}
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"credentials": map[string]string{"login": "x"}})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "credentials.password: is required")
	if _, ok := e.getSecret("default", "robot-main-credentials"); ok {
		t.Fatal("a refused request has made the Secret")
	}
	for _, password := range []string{"planted-password", "planted-password-2"} { // made, then replaced
		rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", body(password))
		expectStatus(t, rec, http.StatusOK)
		if strings.Contains(rec.Body.String(), password) {
			t.Error("the answer has the password")
		}
		sec, ok := e.getSecret("default", "robot-main-credentials")
		if !ok || string(sec.Data["login"]) != "#ws+new" || string(sec.Data["password"]) != password || len(sec.Data) != 2 {
			t.Fatalf("the Secret %+v", sec.ObjectMeta)
		}
		if !maps.Equal(sec.Labels, managedLabels("robot-main")) || sec.Type != corev1.SecretTypeOpaque || !sshkey.ManagedSecret(sec, e.getAccount("default", "robot-main")) ||
			len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != uid {
			t.Errorf("the Secret is %+v, type %s", sec.ObjectMeta, sec.Type)
		}
	}
	if e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSyncRequested] == "" {
		t.Error("no sync was asked for")
	}
}

func TestPatchAccountInspection(t *testing.T) {
	acct := robotAccount()
	e := newEnv(t, acct)

	// No key and no password is refused.
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"auto":true,"sshPrivateKey":null}}`)
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "inspection: the account would have neither a key nor a password")

	key := testKey(t, "")
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"inspection": map[string]any{"sshPrivateKey": key}})
	expectStatus(t, rec, http.StatusOK)
	if got := decode[Account](t, rec).Inspection; got == nil || *got != (AccountInspection{SSHKeySecret: "robot-main-ssh", User: "root", Port: 22, RegisterKey: true}) {
		t.Errorf("inspection %+v", got)
	}
	sec, ok := e.getSecret("default", "robot-main-ssh")
	if !ok || string(sec.Data[v1alpha1.SSHPrivateKey]) != key || len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != acct.UID {
		t.Fatalf("ssh secret %+v", sec)
	}

	// Toggling auto keeps the key.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"auto":true,"port":2222}}`)
	expectStatus(t, rec, http.StatusOK)
	if in := e.getAccount("default", "robot-main").Spec.Inspection; in == nil || refName(in.SSHKeyRef) != "robot-main-ssh" || !in.Auto || in.Port != 2222 {
		t.Errorf("inspection %+v", in)
	}

	// A new key replaces the managed Secret's.
	key2 := testKey(t, "")
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"inspection": map[string]any{"sshPrivateKey": key2}})
	expectStatus(t, rec, http.StatusOK)
	if sec, _ := e.getSecret("default", "robot-main-ssh"); string(sec.Data[v1alpha1.SSHPrivateKey]) != key2 {
		t.Error("the key was not replaced")
	}

	// Moving to an existing Secret drops the managed one.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"existingSecret":"shared-key"}}`)
	expectStatus(t, rec, http.StatusOK)
	if _, ok := e.getSecret("default", "robot-main-ssh"); ok {
		t.Error("the managed SSH Secret is still there")
	}

	// null removes the inspection.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"inspection": map[string]any{"sshPrivateKey": key}})
	expectStatus(t, rec, http.StatusOK)
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":null}`)
	expectStatus(t, rec, http.StatusOK)
	if got := decode[Account](t, rec); got.Inspection != nil {
		t.Errorf("inspection %+v, want null", got.Inspection)
	}
	if e.getAccount("default", "robot-main").Spec.Inspection != nil {
		t.Error("the spec still has the inspection")
	}
	if _, ok := e.getSecret("default", "robot-main-ssh"); ok {
		t.Error("the managed SSH Secret was not deleted with the inspection")
	}
}

func TestPatchAccountSSHSecretTaken(t *testing.T) {
	e := newEnv(t, robotAccount(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-ssh"}})
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"inspection": map[string]any{"sshPrivateKey": testKey(t, "")}})
	expectError(t, rec, http.StatusConflict, CodeConflict, "secret default/robot-main-ssh is there")
}

func TestPatchAccountRetriesOnConflict(t *testing.T) {
	conflicts := 0
	var funcs interceptor.Funcs
	funcs.Patch = func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if a, ok := obj.(*v1alpha1.MeshiAccount); ok && conflicts == 0 {
			conflicts++
			// Somebody else changes the account first.
			other := &v1alpha1.MeshiAccount{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(a), other); err != nil {
				return err
			}
			other.Spec.HostLabels = map[string]string{"added": "elsewhere"}
			if err := c.Update(ctx, other); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount())
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"hostLabels":{"env":"prod"}}`)
	expectStatus(t, rec, http.StatusOK)
	if conflicts != 1 {
		t.Fatalf("conflicts %d", conflicts)
	}
	// The replacement holds against the fresh state: the label added
	// meanwhile is gone too.
	if got := e.getAccount("default", "robot-main").Spec.HostLabels; len(got) != 1 || got["env"] != "prod" {
		t.Errorf("hostLabels %v, want only env=prod", got)
	}
}

func TestDeleteAccount(t *testing.T) {
	e := newEnv(t, robotAccount())
	rec := e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil)
	expectStatus(t, rec, http.StatusNoContent)
	if rec.Body.Len() != 0 {
		t.Errorf("body %q, want none", rec.Body.String())
	}
	rec = e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil)
	expectError(t, rec, http.StatusNotFound, CodeNotFound, "meshiaccount default/robot-main not found")
	rec = e.admin(http.MethodGet, "/api/v1/accounts/default/robot-main", nil)
	expectStatus(t, rec, http.StatusNotFound)
}

func TestSyncAccount(t *testing.T) {
	e := newEnv(t, robotAccount())
	rec := e.admin(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
	expectStatus(t, rec, http.StatusAccepted)
	if got := decode[Account](t, rec); got.Name != "robot-main" {
		t.Errorf("answer %+v", got)
	}
	v := e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSyncRequested]
	at, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || !at.Equal(t0) {
		t.Errorf("sync-requested %q, want the time %s", v, t0)
	}
	// A new request is a new value.
	e.clock.Add(time.Second)
	rec = e.admin(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
	expectStatus(t, rec, http.StatusAccepted)
	if v2 := e.getAccount("default", "robot-main").Annotations[v1alpha1.AnnotationSyncRequested]; v2 == v {
		t.Error("the second request did not change the annotation")
	}
	rec = e.admin(http.MethodPost, "/api/v1/accounts/default/nope/sync", nil)
	expectError(t, rec, http.StatusNotFound, CodeNotFound)
}

// Hidden settings (url) are not the API's to set: an admin token must not
// let its holder send meshi's requests, with the account's credentials,
// to an address of their choosing. A url set with kubectl stays when the
// credentials are rotated through the API.
func TestCredentialsRefuseHiddenSettings(t *testing.T) {
	e := newEnv(t)
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-x", "type": "hetzner-cloud",
		"credentials": map[string]string{"token": "example-token", "url": "http://192.0.2.10:9999"},
	})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "credentials.url: is not a setting of provider type hetzner-cloud (settings: token)")
	if _, ok := e.getSecret("default", "cloud-x-credentials"); ok {
		t.Error("a refused account left its credentials Secret")
	}
	rec = e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "robot-x", "type": "hetzner-robot",
		"credentials": map[string]string{"login": "#ws+example", "password": "example-password", "url": "http://198.51.100.5/"},
	})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "credentials.url: is not a setting of provider type hetzner-robot (settings: login, password)")

	acct := cloudAccount("default", "cloud-y")
	e = newEnv(t, acct, managedSecret("default", "cloud-y-credentials", acct, map[string]string{"token": "old-token", "url": "http://198.51.100.7:8080"}))
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/cloud-y", map[string]any{
		"credentials": map[string]string{"token": "new-token", "url": "http://203.0.113.5/"},
	})
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "credentials.url: is not a setting")
	sec, _ := e.getSecret("default", "cloud-y-credentials")
	if string(sec.Data["token"]) != "old-token" || string(sec.Data["url"]) != "http://198.51.100.7:8080" {
		t.Errorf("a refused rotation changed the Secret: %v", sec.Data)
	}
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/cloud-y", map[string]any{"credentials": map[string]string{"token": "new-token"}})
	expectStatus(t, rec, http.StatusOK)
	sec, _ = e.getSecret("default", "cloud-y-credentials")
	if string(sec.Data["token"]) != "new-token" || string(sec.Data["url"]) != "http://198.51.100.7:8080" || len(sec.Data) != 2 {
		t.Errorf("rotation: secret data %v, want the new token and the url kept", sec.Data)
	}
}

// Removing an inspection whose key Secret is the account's credentials
// Secret must not delete the credentials.
func TestPatchAccountInspectionKeepsCredentialsSecret(t *testing.T) {
	e := newEnv(t)
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-y", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"existingSecret": "cloud-y-credentials"},
	})
	expectStatus(t, rec, http.StatusCreated)
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/cloud-y", `{"inspection":null}`)
	expectStatus(t, rec, http.StatusOK)
	if _, ok := e.getSecret("default", "cloud-y-credentials"); !ok {
		t.Fatal("removing the inspection deleted the account's credentials Secret")
	}
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/cloud-y", map[string]any{"credentials": map[string]string{"token": "new-token"}})
	expectStatus(t, rec, http.StatusOK)

	// Moving the inspection off it keeps it as well.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/cloud-y", map[string]any{"inspection": map[string]any{"existingSecret": "cloud-y-credentials"}})
	expectStatus(t, rec, http.StatusOK)
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/cloud-y", map[string]any{"inspection": map[string]any{"existingSecret": "shared-ssh-key"}})
	expectStatus(t, rec, http.StatusOK)
	if _, ok := e.getSecret("default", "cloud-y-credentials"); !ok {
		t.Fatal("moving the inspection to another Secret deleted the account's credentials Secret")
	}
}

// paused: null would unpause an account by accident; like maintenance on
// hosts, it must be true or false.
func TestPatchAccountPausedNull(t *testing.T) {
	e := newEnv(t, robotAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true }))
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"description":"x","paused":null}`)
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "paused: must be true or false")
	if a := e.getAccount("default", "robot-main"); !a.Spec.Paused || a.Spec.Description != "" {
		t.Errorf("a refused patch changed the account: %+v", a.Spec)
	}
}

// Deleting an account deletes its hosts, so it is refused while one of
// them is claimed, as deleting the claimed host itself is.
func TestDeleteAccountWithClaimedHost(t *testing.T) {
	claimed := robotHost("2345678", func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: ns, Name: "workers-abcde"}
	})
	e := newEnv(t, robotAccount(), claimed, robotHost("2345679"), cloudHost(ns, "cloud-main", "4711"))
	expectError(t, e.admin(http.MethodDelete, "/api/v1/hosts/default/robot-main-2345678", nil), http.StatusConflict, CodeConflict, "claimed")
	rec := e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "meshihost default/robot-main-2345678 is claimed by meshimachine default/workers-abcde")
	e.getAccount("default", "robot-main")

	// Unclaimed, it goes.
	h := e.getHost(ns, "robot-main-2345678")
	h.Spec.ConsumerRef = nil
	if err := e.client.Update(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil), http.StatusNoContent)
}

// systemSecret is a Secret meshi writes for itself (the session keyring).
func systemSecret(namespace, name string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}},
		Data:       map[string][]byte{"token": []byte("system-value-1")},
	}
}

// An account cannot name a Secret meshi writes for itself, neither as its
// credentials nor as its inspection key.
func TestAccountRefusesSystemSecrets(t *testing.T) {
	e := newEnv(t, robotAccount(), systemSecret("default", "meshi-keyring"))
	for _, tt := range []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"credentials", map[string]any{"name": "cloud-x", "type": "hetzner-cloud", "existingSecret": "meshi-keyring"}, "existingSecret"},
		{"inspection key", map[string]any{
			"name": "cloud-x", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
			"inspection": map[string]any{"existingSecret": "meshi-keyring"},
		}, "inspection.existingSecret"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			rec := e.admin(http.MethodPost, "/api/v1/accounts", tt.body)
			expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid,
				tt.field+": secret default/meshi-keyring is a Secret meshi writes for itself (label meshi.zhurko.de/system-secret)")
			if strings.Contains(rec.Body.String(), "system-value-1") {
				t.Error("the answer shows the Secret's data")
			}
			if _, ok := e.getSecret("default", "cloud-x-credentials"); ok {
				t.Error("a refused account left its Secret")
			}
			var list v1alpha1.MeshiAccountList
			if err := e.client.List(context.Background(), &list); err != nil || len(list.Items) != 1 {
				t.Errorf("accounts %d (%v), want robot-main only", len(list.Items), err)
			}
		})
	}
	e.t = t
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"existingSecret":"meshi-keyring"}}`)
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "inspection.existingSecret: secret default/meshi-keyring is a Secret meshi writes for itself")
	if e.getAccount("default", "robot-main").Spec.Inspection != nil {
		t.Error("the refused inspection was set")
	}
	// A Secret that is not there yet passes: the account controller
	// reports it.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"existingSecret":"later-key"}}`)
	expectStatus(t, rec, http.StatusOK)
}

// When the Secret cannot be read, the request fails rather than skip the
// check.
func TestAccountSecretCheckUnreadable(t *testing.T) {
	failSecrets := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*corev1.Secret); ok && key.Name == "my-token" {
			return errors.New("injected failure")
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	e := newEnvWith(t, envConfig{interceptors: &failSecrets})
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{"name": "cloud-x", "type": "hetzner-cloud", "existingSecret": "my-token"})
	expectError(t, rec, http.StatusInternalServerError, CodeInternal)
	var list v1alpha1.MeshiAccountList
	if err := e.client.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
		t.Errorf("accounts %d (%v), want none", len(list.Items), err)
	}
}

// Creating an account needs accounts.write in its namespace: a namespace
// the principal cannot read answers 404, one it reads without the
// permission 403 naming both.
func TestCreateAccountPerNamespace(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice",
		authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{"team-b"}},
		authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)})
	body := func(ns string) map[string]any {
		return map[string]any{"namespace": ns, "name": "cloud-x", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"}}
	}
	rec := e.as("s-alice", http.MethodPost, "/api/v1/accounts", body("team-a"))
	expectError(t, rec, http.StatusForbidden, CodeForbidden, "user:alice does not hold the permission accounts.write in")
	if d := decode[errorBody](t, rec).Error; d.Permission != "accounts.write" || d.Namespace != "team-a" {
		t.Errorf("permission %q namespace %q, want accounts.write team-a", d.Permission, d.Namespace)
	}
	for _, ns := range []string{"default", ""} {
		rec = e.as("s-alice", http.MethodPost, "/api/v1/accounts", body(ns))
		expectError(t, rec, http.StatusNotFound, CodeNotFound, "namespace default not found")
	}
	var list v1alpha1.MeshiAccountList
	if err := e.client.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("accounts %d (%v) after refusals", len(list.Items), err)
	}
	if _, ok := e.getSecret("team-a", "cloud-x-credentials"); ok {
		t.Error("a refused account left its Secret")
	}
	rec = e.as("s-alice", http.MethodPost, "/api/v1/accounts", body("team-b"))
	expectStatus(t, rec, http.StatusCreated)
	if got := e.logs.all(); !slices.ContainsFunc(got, func(l string) bool {
		return strings.Contains(l, "account created") && strings.Contains(l, "user:alice")
	}) {
		t.Errorf("log %q, want the account created by user:alice", got)
	}
}

// While sign-in sessions are on (publicURL), no account is created in
// meshi's own namespace, and those there are named in a warning.
func TestAccountsInSystemNamespace(t *testing.T) {
	cfg := &testConfig{conf: parseConfig(t, "")}
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.SystemNamespace = "meshi-system"
		o.AuthConfig = cfg
	}}, cloudAccount("meshi-system", "cloud-old"), cloudAccount("meshi-system", "cloud-older"))
	body := func(name string) map[string]any {
		return map[string]any{"namespace": "meshi-system", "name": name, "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"}}
	}
	warnings := func() []string {
		var out []string
		for _, l := range e.logs.all() {
			if strings.Contains(l, "WARNING: accounts in meshi's own namespace") {
				out = append(out, l)
			}
		}
		return out
	}

	// Without publicURL, as today.
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/accounts", body("cloud-a")), http.StatusCreated)
	e.srv.warnSystemAccounts(context.Background())
	if w := warnings(); len(w) != 0 {
		t.Errorf("warnings without publicURL: %q", w)
	}

	cfg.set(parseConfig(t, "publicURL: https://meshi.example.com\n"))
	rec := e.admin(http.MethodPost, "/api/v1/accounts", body("cloud-b"))
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, `namespace: "meshi-system" is meshi's own namespace`)
	if _, ok := e.getSecret("meshi-system", "cloud-b-credentials"); ok {
		t.Error("a refused account left its Secret")
	}
	// Other namespaces are fine.
	rec = e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{"namespace": "team-a", "name": "cloud-b", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"}})
	expectStatus(t, rec, http.StatusCreated)
	// Accounts that are there keep working.
	expectStatus(t, e.admin(http.MethodPatch, "/api/v1/accounts/meshi-system/cloud-old", `{"paused":true}`), http.StatusOK)

	e.srv.warnSystemAccounts(context.Background())
	w := warnings()
	if len(w) != 1 || !strings.Contains(w[0], "cloud-a, cloud-old, cloud-older") || !strings.Contains(w[0], "meshi-system") {
		t.Errorf("warnings %q, want one naming cloud-a, cloud-old, cloud-older", w)
	}

	// A running server warns when publicURL comes, not on every change.
	e.srv.started.Store(true)
	cfg.set(parseConfig(t, ""))
	cfg.set(parseConfig(t, "publicURL: https://meshi.example.com\n"))
	deadline := time.Now().Add(5 * time.Second)
	for len(warnings()) == 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cfg.set(parseConfig(t, "publicURL: https://meshi.example.com\nallowedHosts: [meshi.internal.example]\n"))
	time.Sleep(50 * time.Millisecond)
	if w := warnings(); len(w) != 2 {
		t.Errorf("warnings %q, want another one when publicURL was set", w)
	}
}
