// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// The SSH passwords of these tests: none may be in an answer, a log line
// or an audit event.
const (
	sshPassword1 = "pw-first-7Kq2Lx9Vw3"
	sshPassword2 = "pw-second-4Ht8Zr1Nm6"
)

// noPasswords fails when an answer, a log line or an audit event of the
// environment holds one of the passwords.
func noPasswords(t *testing.T, e *testEnv, answers ...string) {
	t.Helper()
	texts := map[string]string{"the log": strings.Join(e.logs.all(), "\n")}
	for i, a := range answers {
		texts["answer "+string(rune('1'+i))] = a
	}
	for _, ev := range e.audit.Events() {
		for k, v := range ev.Details {
			texts["the audit event "+ev.Event+" "+k] += v
		}
		texts["the audit event "+ev.Event+" reason"] += ev.Reason
	}
	for where, text := range texts {
		for _, pw := range []string{sshPassword1, sshPassword2} {
			if strings.Contains(text, pw) {
				t.Errorf("a password is in %s: %s", where, text)
			}
		}
	}
}

// auditDetail is a detail of the last api.write event.
func auditDetail(t *testing.T, e *testEnv, key string) string {
	t.Helper()
	writes := e.audit.Named(audit.APIWrite)
	if len(writes) == 0 {
		t.Fatal("no api.write event")
	}
	return writes[len(writes)-1].Details[key]
}

func TestCreateAccountPassword(t *testing.T) {
	e := newEnv(t)
	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-pw", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"sshPrivateKey": nil, "password": sshPassword1, "passwordToNewHostKey": true},
	})
	expectStatus(t, rec, http.StatusCreated)
	answers := []string{rec.Body.String()}
	got := decode[Account](t, rec)
	want := AccountInspection{PasswordSet: true, PasswordToNewHostKey: true, User: "root", Port: 22}
	if got.Inspection == nil || *got.Inspection != want {
		t.Errorf("inspection %+v, want %+v", got.Inspection, want)
	}
	sec, ok := e.getSecret("default", "cloud-pw-ssh-password")
	if !ok {
		t.Fatal("the password Secret was not created")
	}
	acct := e.getAccount("default", "cloud-pw")
	if sec.Type != corev1.SecretTypeBasicAuth || string(sec.Data[v1alpha1.SSHPassword]) != sshPassword1 || len(sec.Data) != 1 ||
		sec.Labels[v1alpha1.LabelManagedBy] != "meshi" || sec.Labels[v1alpha1.LabelAccount] != "cloud-pw" ||
		len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != acct.UID {
		t.Errorf("password secret %+v", sec)
	}
	in := acct.Spec.Inspection
	if in == nil || in.SSHKeyRef != nil || refName(in.PasswordRef) != "cloud-pw-ssh-password" || !in.PasswordToNewHostKey {
		t.Errorf("spec %+v", in)
	}
	if _, ok := e.getSecret("default", "cloud-pw-ssh"); ok {
		t.Error("a key Secret was made for an account without a key")
	}
	if d := auditDetail(t, e, "password"); d != "set" {
		t.Errorf("audit detail password %q, want set", d)
	}

	// A key and a password: both Secrets.
	key := testKey(t, "")
	rec = e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-both", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"sshPrivateKey": key, "password": sshPassword2},
	})
	expectStatus(t, rec, http.StatusCreated)
	answers = append(answers, rec.Body.String())
	got = decode[Account](t, rec)
	if got.Inspection == nil || got.Inspection.SSHKeySecret != "cloud-both-ssh" || !got.Inspection.PasswordSet || got.Inspection.PasswordToNewHostKey {
		t.Errorf("inspection %+v", got.Inspection)
	}
	if sec, ok := e.getSecret("default", "cloud-both-ssh-password"); !ok || string(sec.Data[v1alpha1.SSHPassword]) != sshPassword2 {
		t.Error("the password Secret of cloud-both was not written")
	}
	if d := auditDetail(t, e, "sshKey"); d != "set" {
		t.Errorf("audit detail sshKey %q, want set", d)
	}

	// Reading the accounts shows that a password is set, never which.
	for _, path := range []string{"/api/v1/accounts", "/api/v1/accounts/default/cloud-pw"} {
		rec = e.admin(http.MethodGet, path, nil)
		expectStatus(t, rec, http.StatusOK)
		answers = append(answers, rec.Body.String())
		if !strings.Contains(rec.Body.String(), `"passwordSet":true`) {
			t.Errorf("%s does not say a password is set: %s", path, rec.Body.String())
		}
	}
	noPasswords(t, e, answers...)
}

func TestPatchAccountPassword(t *testing.T) {
	key := testKey(t, "")
	e := newEnv(t, robotAccount())
	path := "/api/v1/accounts/default/robot-main"
	var answers []string
	patch := func(body string, status int) Account {
		t.Helper()
		rec := e.admin(http.MethodPatch, path, body)
		answers = append(answers, rec.Body.String())
		expectStatus(t, rec, status)
		if status != http.StatusOK {
			return Account{}
		}
		return decode[Account](t, rec)
	}
	password := func() (string, bool) {
		sec, ok := e.getSecret("default", "robot-main-ssh-password")
		if !ok {
			return "", false
		}
		return string(sec.Data[v1alpha1.SSHPassword]), true
	}

	// A key first, then a password next to it: the key stays.
	patch(`{"inspection":{"sshPrivateKey":`+quote(key)+`}}`, http.StatusOK)
	got := patch(`{"inspection":{"password":"`+sshPassword1+`"}}`, http.StatusOK)
	if in := got.Inspection; in == nil || in.SSHKeySecret != "robot-main-ssh" || !in.PasswordSet {
		t.Errorf("inspection %+v", got.Inspection)
	}
	if pw, ok := password(); !ok || pw != sshPassword1 {
		t.Error("the password Secret was not written")
	}
	if d := auditDetail(t, e, "password"); d != "set" {
		t.Errorf("audit detail password %q, want set", d)
	}
	if d := auditDetail(t, e, "sshKey"); d != "" {
		t.Errorf("audit detail sshKey %q for a key that stayed", d)
	}

	// Leaving the password out keeps it; the opt-in goes with the
	// settings.
	got = patch(`{"inspection":{"auto":true,"passwordToNewHostKey":true}}`, http.StatusOK)
	if in := got.Inspection; in == nil || !in.PasswordSet || !in.PasswordToNewHostKey || !in.Auto || in.SSHKeySecret != "robot-main-ssh" {
		t.Errorf("inspection %+v", got.Inspection)
	}
	if d := auditDetail(t, e, "password"); d != "" {
		t.Errorf("audit detail password %q for a password that stayed", d)
	}

	// A new password replaces it.
	patch(`{"inspection":{"password":"`+sshPassword2+`"}}`, http.StatusOK)
	if pw, _ := password(); pw != sshPassword2 {
		t.Error("the password was not replaced")
	}
	if d := auditDetail(t, e, "password"); d != "replaced" {
		t.Errorf("audit detail password %q, want replaced", d)
	}

	// The key goes, the password stays.
	got = patch(`{"inspection":{"sshPrivateKey":null}}`, http.StatusOK)
	if in := got.Inspection; in == nil || in.SSHKeySecret != "" || !in.PasswordSet {
		t.Errorf("inspection %+v", got.Inspection)
	}
	if spec := e.getAccount("default", "robot-main").Spec.Inspection; spec.SSHKeyRef != nil || spec.PasswordRef == nil {
		t.Errorf("spec %+v", spec)
	}
	if _, ok := e.getSecret("default", "robot-main-ssh"); ok {
		t.Error("the managed key Secret is still there")
	}
	if d := auditDetail(t, e, "sshKey"); d != "removed" {
		t.Errorf("audit detail sshKey %q, want removed", d)
	}

	// Without a key the password cannot go.
	rec := e.admin(http.MethodPatch, path, `{"inspection":{"password":null}}`)
	answers = append(answers, rec.Body.String())
	expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "inspection: the account would have neither a key nor a password")
	if _, ok := password(); !ok {
		t.Error("a refused removal deleted the password Secret")
	}

	// With a key again, it can.
	patch(`{"inspection":{"sshPrivateKey":`+quote(key)+`}}`, http.StatusOK)
	got = patch(`{"inspection":{"password":null}}`, http.StatusOK)
	if in := got.Inspection; in == nil || in.PasswordSet || in.SSHKeySecret != "robot-main-ssh" {
		t.Errorf("inspection %+v", got.Inspection)
	}
	if _, ok := password(); ok {
		t.Error("the managed password Secret is still there")
	}
	if d := auditDetail(t, e, "password"); d != "removed" {
		t.Errorf("audit detail password %q, want removed", d)
	}

	// Turning inspection off deletes both managed Secrets.
	patch(`{"inspection":{"password":"`+sshPassword1+`"}}`, http.StatusOK)
	got = patch(`{"inspection":null}`, http.StatusOK)
	if got.Inspection != nil {
		t.Errorf("inspection %+v, want null", got.Inspection)
	}
	for _, name := range []string{"robot-main-ssh", "robot-main-ssh-password"} {
		if _, ok := e.getSecret("default", name); ok {
			t.Errorf("%s is still there", name)
		}
	}
	if d := auditDetail(t, e, "password"); d != "removed" {
		t.Errorf("audit detail password %q, want removed", d)
	}

	// A password alone sets inspection up (no key: null).
	got = patch(`{"inspection":{"sshPrivateKey":null,"password":"`+sshPassword2+`","user":"admin"}}`, http.StatusOK)
	if in := got.Inspection; in == nil || in.SSHKeySecret != "" || !in.PasswordSet || in.User != "admin" {
		t.Errorf("inspection %+v", got.Inspection)
	}
	noPasswords(t, e, answers...)
}

func quote(s string) string {
	b := strings.Builder{}
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\n':
			b.WriteString(`\n`)
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// TestAccountPasswordValidation: a refused password is never in the
// answer, and a refused request writes no Secret.
func TestAccountPasswordValidation(t *testing.T) {
	long := sshPassword1 + strings.Repeat("x", 1024)
	tests := []struct {
		name       string
		inspection map[string]any
		parts      []string
	}{
		{"line break", map[string]any{"password": sshPassword1 + "\n"}, []string{"inspection.password: must not hold control characters"}},
		{"tab", map[string]any{"password": "\t" + sshPassword1}, []string{"inspection.password: must not hold control characters"}},
		{"too long", map[string]any{"password": long}, []string{"inspection.password: must be at most 1024 bytes"}},
		{"key removed and named", map[string]any{"sshPrivateKey": nil, "existingSecret": "k", "password": sshPassword1},
			[]string{"inspection: sshPrivateKey null removes the key"}},
		{"nothing to log in with", map[string]any{"sshPrivateKey": nil, "password": nil}, []string{"inspection: the account would have neither"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
				"name": "cloud-x", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
				"inspection": tt.inspection,
			})
			expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, tt.parts...)
			if strings.Contains(rec.Body.String(), "pw-first") {
				t.Errorf("the answer holds the password: %s", rec.Body.String())
			}
			var list corev1.SecretList
			if err := e.client.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
				t.Errorf("a refused request left %d Secrets (%v)", len(list.Items), err)
			}
			noPasswords(t, e)
		})
	}
}

// TestAccountPasswordSecretTaken: a Secret meshi does not manage under the
// password Secret's name is neither replaced nor deleted.
func TestAccountPasswordSecretTaken(t *testing.T) {
	theirs := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-ssh-password"},
		Data:       map[string][]byte{v1alpha1.SSHPassword: []byte("theirs")},
	}
	e := newEnv(t, robotAccount(), theirs)
	rec := e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"password":"`+sshPassword1+`"}}`)
	expectError(t, rec, http.StatusConflict, CodeConflict, "secret default/robot-main-ssh-password is there and meshi does not manage it")
	if sec, ok := e.getSecret("default", "robot-main-ssh-password"); !ok || string(sec.Data[v1alpha1.SSHPassword]) != "theirs" {
		t.Error("a Secret meshi does not manage was changed")
	}

	// It may be named with kubectl, and then stays when the password goes.
	acct := e.getAccount("default", "robot-main")
	acct.Spec.Inspection = &v1alpha1.InspectionSpec{
		SSHKeyRef:   &v1alpha1.SecretReference{Name: "shared-key"},
		PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-ssh-password"},
	}
	if err := e.client.Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	// Replacing it says to change that Secret: the account names it
	// already.
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"password":"`+sshPassword1+`"}}`)
	expectError(t, rec, http.StatusConflict, CodeConflict,
		"secret default/robot-main-ssh-password is there and meshi does not manage it; it is the account's own password Secret, which meshi does not write; change its password with kubectl")
	if strings.Contains(rec.Body.String(), "name it in") {
		t.Errorf("the answer advises naming a Secret the account names: %s", rec.Body.String())
	}
	if sec, ok := e.getSecret("default", "robot-main-ssh-password"); !ok || string(sec.Data[v1alpha1.SSHPassword]) != "theirs" {
		t.Error("a Secret meshi does not manage was changed")
	}
	noPasswords(t, e, rec.Body.String())
	expectStatus(t, e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"password":null}}`), http.StatusOK)
	if _, ok := e.getSecret("default", "robot-main-ssh-password"); !ok {
		t.Error("removing the password deleted a Secret meshi does not manage")
	}

	// A password Secret of its own under another name (the chart's
	// existingPasswordSecret): a new password is refused as well, and no
	// Secret is made for it; the account keeps naming its own.
	own := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-root-password"},
		Data:       map[string][]byte{v1alpha1.SSHPassword: []byte("theirs")},
	}
	e = newEnv(t, robotAccount(func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{
			SSHKeyRef:   &v1alpha1.SecretReference{Name: "shared-key"},
			PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-root-password"},
		}
	}), own)
	writes := len(e.audit.Named(audit.APIWrite))
	rec = e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"password":"`+sshPassword1+`"}}`)
	expectError(t, rec, http.StatusConflict, CodeConflict,
		"meshiaccount default/robot-main names secret default/robot-main-root-password for its password; it is the account's own password Secret, which meshi does not write; change its password with kubectl")
	if got := e.getAccount("default", "robot-main").Spec.Inspection; got == nil || refName(got.PasswordRef) != "robot-main-root-password" {
		t.Errorf("passwordRef %+v, want the account's own Secret", got)
	}
	if _, ok := e.getSecret("default", "robot-main-ssh-password"); ok {
		t.Error("a refused password was written into a Secret of meshi's")
	}
	if sec, ok := e.getSecret("default", "robot-main-root-password"); !ok || string(sec.Data[v1alpha1.SSHPassword]) != "theirs" {
		t.Error("a Secret meshi does not manage was changed")
	}
	if ws := e.audit.Named(audit.APIWrite); len(ws) != writes+1 || ws[writes].Outcome != audit.Failure || ws[writes].Details["password"] != "" {
		t.Errorf("audit of the refused patch: %+v", ws[writes:])
	}
	noPasswords(t, e, rec.Body.String())
	// The other settings may still change, and the password may go.
	expectStatus(t, e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"auto":true}}`), http.StatusOK)
	if got := e.getAccount("default", "robot-main").Spec.Inspection; got == nil || refName(got.PasswordRef) != "robot-main-root-password" || !got.Auto {
		t.Errorf("inspection %+v after a patch that keeps the password", got)
	}
	expectStatus(t, e.admin(http.MethodPatch, "/api/v1/accounts/default/robot-main", `{"inspection":{"password":null}}`), http.StatusOK)
	if got := e.getAccount("default", "robot-main").Spec.Inspection; got == nil || got.PasswordRef != nil {
		t.Errorf("inspection %+v after removing the password", got)
	}
	if _, ok := e.getSecret("default", "robot-main-root-password"); !ok {
		t.Error("removing the password deleted a Secret meshi does not manage")
	}

	// A new account whose password Secret's name is taken is refused and
	// leaves nothing behind.
	e = newEnv(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cloud-x-ssh-password"}})
	rec = e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-x", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
		"inspection": map[string]any{"password": sshPassword1},
	})
	expectError(t, rec, http.StatusConflict, CodeConflict, "secret default/cloud-x-ssh-password already exists")
	if _, ok := e.getSecret("default", "cloud-x-credentials"); ok {
		t.Error("a refused account left its credentials Secret")
	}
	noPasswords(t, e, rec.Body.String())
}

// TestAccountPatchChecksSecretsFirst: a patch that writes several Secrets
// checks them all before it writes one, so a refusal changes nothing.
func TestAccountPatchChecksSecretsFirst(t *testing.T) {
	firstKey, newKey := testKey(t, ""), testKey(t, "")
	theirs := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-ssh-password"},
		Data:       map[string][]byte{v1alpha1.SSHPassword: []byte("theirs")},
	}
	creds := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-credentials", Labels: managedLabels("robot-main")},
		Data:       map[string][]byte{"login": []byte("#ws+old"), "password": []byte("old-robot-password")},
	}
	e := newEnv(t, robotAccount(), theirs, creds)
	path := "/api/v1/accounts/default/robot-main"
	expectStatus(t, e.admin(http.MethodPatch, path, `{"inspection":{"sshPrivateKey":`+quote(firstKey)+`}}`), http.StatusOK)
	acct := e.getAccount("default", "robot-main")
	acct.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "robot-main-ssh-password"}
	if err := e.client.Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	writes := len(e.audit.Named(audit.APIWrite))

	// A new key and a new password: the password Secret is not meshi's,
	// so the key Secret stays as it was.
	rec := e.admin(http.MethodPatch, path, `{"inspection":{"sshPrivateKey":`+quote(newKey)+`,"password":"`+sshPassword1+`"}}`)
	expectError(t, rec, http.StatusConflict, CodeConflict, "secret default/robot-main-ssh-password is there and meshi does not manage it")
	if sec, ok := e.getSecret("default", "robot-main-ssh"); !ok || string(sec.Data[v1alpha1.SSHPrivateKey]) != firstKey {
		t.Error("a refused patch replaced the key")
	}

	// New credentials and a new password: the credentials stay.
	rec2 := e.admin(http.MethodPatch, path, `{"credentials":{"login":"#ws+new","password":"new-robot-password"},"inspection":{"password":"`+sshPassword1+`"}}`)
	expectError(t, rec2, http.StatusConflict, CodeConflict, "secret default/robot-main-ssh-password is there and meshi does not manage it")
	if sec, ok := e.getSecret("default", "robot-main-credentials"); !ok || string(sec.Data["login"]) != "#ws+old" {
		t.Error("a refused patch replaced the credentials")
	}
	if spec := e.getAccount("default", "robot-main").Spec.Inspection; refName(spec.PasswordRef) != "robot-main-ssh-password" || refName(spec.SSHKeyRef) != "robot-main-ssh" {
		t.Errorf("a refused patch changed the spec: %+v", spec)
	}
	// The audit log records the refusals, with no change to a Secret.
	events := e.audit.Named(audit.APIWrite)[writes:]
	if len(events) != 2 {
		t.Fatalf("%d api.write events, want 2", len(events))
	}
	for _, ev := range events {
		if ev.Details["sshKey"] != "" || ev.Details["password"] != "" {
			t.Errorf("a refused patch recorded changes: %v", ev.Details)
		}
	}
	noPasswords(t, e, rec.Body.String(), rec2.Body.String())
}
