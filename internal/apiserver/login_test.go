// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/testenv"
)

const (
	// hostPassword is a host's password: it may be in the host's login
	// Secret and nowhere else.
	hostPassword = "pw-host-3Rv8Jk2Wq5"

	loginHost   = "robot-main-2345678"
	loginPath   = "/api/v1/hosts/default/" + loginHost + "/login"
	hostKeyPath = loginPath + "/host-key"
	loginSecret = loginHost + "-login"
)

// fingerprint is a SHA256 fingerprint of nothing.
func fingerprint(char string) string { return "SHA256:" + strings.Repeat(char, 43) }

// ownLogin gives a host a login of its own.
func ownLogin(auth, hostKey string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Spec.Login = &v1alpha1.HostLogin{Auth: auth, User: "root", Port: 22, HostKey: hostKey}
	}
}

func withUID(uid types.UID) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) { h.UID = uid }
}

func missing(h *v1alpha1.MeshiHost) {
	h.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionListed, metav1.ConditionFalse, "NotListed", "")}
}

func operationAsked(h *v1alpha1.MeshiHost) {
	h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{ID: "0123456789abcdef", Action: "inspect", RequestedBy: "user:bob", RequestedAt: t0}.String()}
}

func withKeyRef(a *v1alpha1.MeshiAccount) {
	a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
}

// loginSecretOf is the Secret that meshi made for the login of the host with
// uid.
func loginSecretOf(uid types.UID, data map[string]string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns, Name: loginSecret, UID: "uid-of-" + uid,
			Labels:          map[string]string{v1alpha1.LabelManagedBy: "meshi", v1alpha1.LabelHost: loginHost},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: loginHost, UID: uid}},
		},
		Data: bytesMap(data),
	}
}

// secretText is what the login's Secret holds, in a line; "none" without
// one.
func secretText(e *testEnv, namespace string) string {
	e.t.Helper()
	sec, ok := e.getSecret(namespace, loginSecret)
	if !ok {
		return "none"
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(sec.Data)) {
		out = append(out, k+"="+string(sec.Data[k]))
	}
	return strings.Join(out, ", ")
}

// nowhere fails when one of the secrets is in the answers, the log, an
// audit event or the host as it is stored.
func nowhere(t *testing.T, e *testEnv, values []string, answers ...*httptest.ResponseRecorder) {
	t.Helper()
	events, err := json.Marshal(e.audit.Events())
	if err != nil {
		t.Fatal(err)
	}
	var hosts v1alpha1.MeshiHostList
	if err := e.client.List(t.Context(), &hosts); err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(hosts)
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{"the log": strings.Join(e.logs.all(), "\n"), "the audit log": string(events), "the hosts": string(stored)}
	for i, a := range answers {
		texts[fmt.Sprintf("answer %d", i+1)] = a.Body.String()
	}
	for where, text := range texts {
		for _, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("a secret value is in %s: %s", where, text)
			}
		}
	}
}

// loginDetails are the details of the last api.write event but for its
// method, path and status.
func loginDetails(t *testing.T, e *testEnv) map[string]string {
	t.Helper()
	writes := e.audit.Named(audit.APIWrite)
	if len(writes) == 0 {
		t.Fatal("no api.write event")
	}
	out := maps.Clone(writes[len(writes)-1].Details)
	for _, k := range []string{"method", "path", "status"} {
		delete(out, k)
	}
	return out
}

// TestSetLogin: a login from kind to kind, as an operator sets it: what is
// in the host, its Secret, the answer and the audit log.
func TestSetLogin(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{ns}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(withKeyRef), robotHost("2345678", withUID("uid-host"), func(h *v1alpha1.MeshiHost) {
		h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: fingerprint("r")}
	}))
	key := testKey(t, "")
	keyLine := strings.Split(key, "\n")[2]
	password := map[string]any{"auth": "Password", "user": "root", "port": 22, "password": hostPassword, "sshPrivateKey": "", "hostKey": fingerprint("a")}

	for method, body := range map[string]any{http.MethodPut: password, http.MethodDelete: nil} {
		expectError(t, e.as("s-carol", method, loginPath, body), http.StatusForbidden, CodeForbidden, "hosts.update")
	}
	expectError(t, e.as("s-carol", http.MethodPost, hostKeyPath, nil), http.StatusForbidden, CodeForbidden, "hosts.update")
	if h := e.getHost(ns, loginHost); h.Spec.Login != nil || secretText(e, ns) != "none" {
		t.Fatalf("a viewer set the login %+v", h.Spec.Login)
	}
	if n := len(e.audit.Named(audit.AccessDenied)); n != 3 {
		t.Errorf("%d refusals in the audit log, want 3", n)
	}

	var answers []*httptest.ResponseRecorder
	for _, step := range []struct {
		name    string
		body    map[string]any
		login   HostLogin
		known   string
		secret  string
		details map[string]string
	}{
		{
			"a password", password,
			HostLogin{Auth: "Password", User: "root", Port: 22, HostKey: fingerprint("a")}, fingerprint("a"),
			"login=Password root 22 " + fingerprint("a") + ", password=" + hostPassword,
			map[string]string{"login": "set", "loginAuth": "Password", "loginUser": "root", "loginPort": "22", "hostKey": fingerprint("a")},
		},
		{
			// the other kind's key goes, and so does the host key
			"a key", map[string]any{"auth": "Key", "user": "debian", "port": 2222, "sshPrivateKey": key},
			HostLogin{Auth: "Key", User: "debian", Port: 2222}, fingerprint("r"),
			"login=Key debian 2222, ssh-privatekey=" + key,
			map[string]string{"login": "replaced", "loginAuth": "Key", "loginUser": "debian", "loginPort": "2222"},
		},
		{
			"the account's key", map[string]any{"auth": "AccountKey", "user": "debian", "hostKey": fingerprint("b")},
			HostLogin{Auth: "AccountKey", User: "debian", Port: 22, HostKey: fingerprint("b")}, fingerprint("b"),
			"none",
			map[string]string{"login": "replaced", "loginAuth": "AccountKey", "loginUser": "debian", "loginPort": "22", "hostKey": fingerprint("b")},
		},
		{
			"nothing but its defaults", map[string]any{},
			HostLogin{Auth: "AccountKey", User: "root", Port: 22}, fingerprint("r"),
			"none",
			map[string]string{"login": "replaced", "loginAuth": "AccountKey", "loginUser": "root", "loginPort": "22"},
		},
		{
			// as an account's: empty is left out
			"nothing but empty values", map[string]any{"auth": "", "user": "", "port": 0, "password": "", "sshPrivateKey": "", "hostKey": ""},
			HostLogin{Auth: "AccountKey", User: "root", Port: 22}, fingerprint("r"),
			"none",
			map[string]string{"login": "replaced", "loginAuth": "AccountKey", "loginUser": "root", "loginPort": "22"},
		},
		{
			"a password again, its user and port left out", map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")},
			HostLogin{Auth: "Password", User: "root", Port: 22, HostKey: fingerprint("a")}, fingerprint("a"),
			"login=Password root 22 " + fingerprint("a") + ", password=" + hostPassword,
			map[string]string{"login": "replaced", "loginAuth": "Password", "loginUser": "root", "loginPort": "22", "hostKey": fingerprint("a")},
		},
	} {
		rec := e.as("s-alice", http.MethodPut, loginPath, step.body)
		answers = append(answers, rec)
		expectStatus(t, rec, http.StatusOK)
		d := decode[HostDetail](t, rec)
		if d.Login == nil || *d.Login != step.login || d.Inspection == nil || d.Inspection.HostKey != step.known || !d.InspectionConfigured {
			t.Errorf("%s: answer %s", step.name, rec.Body.String())
		}
		stored := e.getHost(ns, loginHost).Spec.Login
		if want := (v1alpha1.HostLogin{Auth: step.login.Auth, User: step.login.User, Port: step.login.Port, HostKey: step.login.HostKey}); stored == nil || *stored != want {
			t.Errorf("%s: stored %+v, want %+v", step.name, stored, want)
		}
		if got := secretText(e, ns); got != step.secret {
			t.Errorf("%s: the Secret has %s, want %s", step.name, got, step.secret)
		}
		if got := loginDetails(t, e); !maps.Equal(got, step.details) {
			t.Errorf("%s: audit details %v, want %v", step.name, got, step.details)
		}
	}
	sec, _ := e.getSecret(ns, loginSecret)
	if !hostlogin.Managed(sec, e.getHost(ns, loginHost)) || sec.Type != corev1.SecretTypeOpaque {
		t.Errorf("the Secret is %+v", sec.ObjectMeta)
	}
	rec := e.as("s-alice", http.MethodGet, "/api/v1/hosts/default/"+loginHost, nil)
	expectStatus(t, rec, http.StatusOK)
	if want := `"login":{"auth":"Password","user":"root","port":22,"hostKey":"` + fingerprint("a") + `"}`; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("the host's details lack %s: %s", want, rec.Body.String())
	}

	removed := e.as("s-alice", http.MethodDelete, loginPath, nil)
	answers = append(answers, rec, removed)
	expectStatus(t, removed, http.StatusOK)
	if !strings.Contains(removed.Body.String(), `"login":null`) || e.getHost(ns, loginHost).Spec.Login != nil || secretText(e, ns) != "none" {
		t.Errorf("after removing it: %s, the Secret %s", removed.Body.String(), secretText(e, ns))
	}
	if d := decode[HostDetail](t, removed); d.Inspection.HostKey != fingerprint("r") {
		t.Errorf("the known host key without the login is %s", d.Inspection.HostKey)
	}
	if got := loginDetails(t, e); !maps.Equal(got, map[string]string{"login": "removed"}) {
		t.Errorf("audit details %v", got)
	}
	// once more: nothing to remove
	expectStatus(t, e.as("s-alice", http.MethodDelete, loginPath, nil), http.StatusOK)
	if got := loginDetails(t, e); len(got) != 0 {
		t.Errorf("audit details of nothing removed %v", got)
	}
	if n := strings.Count(strings.Join(e.logs.all(), "\n"), "host login removed"); n != 1 {
		t.Errorf("%d lines say that the login was removed, want 1", n)
	}
	nowhere(t, e, []string{hostPassword, keyLine}, answers...)
}

// TestSetLoginRefused: every refusal comes before the first write, and none
// holds what was sent.
func TestSetLoginRefused(t *testing.T) {
	key, locked := testKey(t, ""), testKey(t, "a passphrase")
	password := func(mods ...func(map[string]any)) map[string]any {
		body := map[string]any{"auth": "Password", "user": "root", "port": 22, "password": hostPassword, "hostKey": fingerprint("a")}
		for _, m := range mods {
			m(body)
		}
		return body
	}
	set := func(k string, v any) func(map[string]any) { return func(m map[string]any) { m[k] = v } }
	byHand := loginSecretOf("uid-host", map[string]string{"password": "their own"})
	byHand.Labels = nil
	for _, tt := range []struct {
		name    string
		account *v1alpha1.MeshiAccount
		host    func(*v1alpha1.MeshiHost)
		sec     *corev1.Secret
		body    any
		status  int
		message string
	}{
		// the body
		{"user with a space", nil, nil, nil, password(set("user", "root "+hostPassword)), 422, "user: must be 1 to 64 characters without white space and control characters"},
		{"user with a control character", nil, nil, nil, password(set("user", "ro\x00ot")), 422, "user: must be 1 to 64 characters without white space and control characters"},
		{"user of 65 characters", nil, nil, nil, password(set("user", strings.Repeat("u", 65))), 422, "user: must be 1 to 64 characters without white space and control characters"},
		{"port below", nil, nil, nil, password(set("port", -1)), 422, "port: must be between 1 and 65535, not -1"},
		{"port above", nil, nil, nil, password(set("port", 65536)), 422, "port: must be between 1 and 65535, not 65536"},
		{"unknown auth", nil, nil, nil, password(set("auth", "password")), 422, "auth: must be AccountKey, Password or Key"},
		{"no fingerprint", nil, nil, nil, password(set("hostKey", "SHA256:short")), 422, "hostKey: must be a SHA256 fingerprint as ssh-keygen -l shows it (SHA256: and 43 characters)"},
		{"more than a fingerprint", nil, nil, nil, password(set("hostKey", fingerprint("a")+"\n")), 422, "hostKey: must be a SHA256 fingerprint as ssh-keygen -l shows it (SHA256: and 43 characters)"},
		{"no password", nil, nil, nil, password(set("password", "")), 422, "password: is required for auth Password"},
		{"password with a line break", nil, nil, nil, password(set("password", hostPassword+"\n")), 422, "password: must not hold control characters (line breaks, tabs)"},
		{"password too long", nil, nil, nil, password(set("password", strings.Repeat(hostPassword, 100))), 422, "password: must be at most 1024 bytes, not 1800"},
		{"no host key", nil, nil, nil, password(set("hostKey", "")), 422, "hostKey: is required for auth Password: a password goes only to a host key that somebody confirmed"},
		{"password and key", nil, nil, nil, password(set("sshPrivateKey", key)), 422, "sshPrivateKey: does not belong to auth Password"},
		{"no key", nil, nil, nil, map[string]any{"auth": "Key"}, 422, "sshPrivateKey: is required for auth Key"},
		{"key and password", nil, nil, nil, map[string]any{"auth": "Key", "sshPrivateKey": key, "password": hostPassword}, 422, "password: does not belong to auth Key"},
		{"no private key", nil, nil, nil, map[string]any{"auth": "Key", "sshPrivateKey": hostPassword}, 422, "sshPrivateKey: is not an SSH private key meshi can read: ssh: no key found"},
		{"key with a passphrase", nil, nil, nil, map[string]any{"auth": "Key", "sshPrivateKey": locked}, 422, "sshPrivateKey: is protected by a passphrase; meshi needs a key without one"},
		{"the account's key and a password", robotAccount(withKeyRef), nil, nil, map[string]any{"password": hostPassword, "sshPrivateKey": key}, 422,
			"password: does not belong to auth AccountKey; sshPrivateKey: does not belong to auth AccountKey"},
		{"the account's key, which it has not", nil, nil, nil, map[string]any{"auth": "AccountKey"}, 422, "auth: the host's login uses the account's key, and the account has none"},
		{"the key of an account that has a password", robotAccount(func(a *v1alpha1.MeshiAccount) {
			a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-ssh-password"}}
		}), nil, nil, map[string]any{"auth": "AccountKey"}, 422, "auth: the host's login uses the account's key, and the account has none"},
		{"the key of an account that is gone", nil, func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "gone" }, nil, map[string]any{"auth": "AccountKey"}, 422, "auth: the host's login uses the account's key, and the account has none"},
		{"all at once", nil, nil, nil, map[string]any{"auth": "Password", "user": "a b", "port": 70000, "sshPrivateKey": key}, 422,
			"user: must be 1 to 64 characters without white space and control characters; port: must be between 1 and 65535, not 70000; password: is required for auth Password; " +
				"hostKey: is required for auth Password: a password goes only to a host key that somebody confirmed; sshPrivateKey: does not belong to auth Password"},
		{"unknown field", nil, nil, nil, password(set("keep", true)), 400, `request body: json: unknown field "keep"`},
		{"a password that is a number", nil, nil, nil, password(set("password", 1234567890)), 400, "request body: field password: expected string, got JSON number"},

		// the host
		{"archived", nil, archived("spare"), nil, password(), 409, "worker-2345678 is archived: restore it first"},
		{"missing", nil, missing, nil, password(), 409, "worker-2345678 is not listed by its account any more, and its address may be another server's by now"},
		{"missing, with a key", nil, missing, nil, map[string]any{"auth": "Key", "sshPrivateKey": key}, 409, "worker-2345678 is not listed by its account any more, and its address may be another server's by now"},
		{"missing, with the account's key", robotAccount(withKeyRef), missing, nil, map[string]any{}, 409, "worker-2345678 is not listed by its account any more, and its address may be another server's by now"},
		{"an operation asked for", nil, operationAsked, nil, password(), 409, "worker-2345678 has inspect, asked for by bob; wait for it"},
		{"a request that cannot be read", nil, func(h *v1alpha1.MeshiHost) { h.Annotations = map[string]string{v1alpha1.AnnotationOperation: "{"} }, nil, password(), 409,
			"worker-2345678 has a request that cannot be read; wait for it"},
		{"an operation that cleans up", nil, func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "0123456789abcdef", Action: "acquire-rescue", State: v1alpha1.OperationRunning, Step: "x", RequestedBy: "token:admin"}
		}, nil, password(), 409, "worker-2345678 has acquire-rescue, asked for by token:admin; wait for it"},
		{"a Secret made by hand", nil, nil, byHand, password(), 409, "the Secret " + loginSecret + " was not made by meshi: change it there, or delete it"},
		{"a Secret made by hand, for the account's key", robotAccount(withKeyRef), nil, byHand, map[string]any{}, 409, "the Secret " + loginSecret + " was not made by meshi: change it there, or delete it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := tt.account
			if account == nil {
				account = robotAccount()
			}
			host := robotHost("2345678", withUID("uid-host"), ownLogin("Password", fingerprint("z")))
			if tt.host != nil {
				tt.host(host)
			}
			sec := tt.sec
			if sec == nil {
				sec = loginSecretOf("uid-host", map[string]string{"login": "Password root 22 " + fingerprint("z"), "password": "the one before"})
			}
			e := newEnv(t, account, host, sec.DeepCopy())
			before, beforeSecret := e.getHost(ns, loginHost), secretText(e, ns)
			rec := e.admin(http.MethodPut, loginPath, tt.body)
			code := map[int]string{400: CodeBadRequest, 409: CodeConflict, 422: CodeInvalid}[tt.status]
			expectError(t, rec, tt.status, code)
			if got := decode[errorBody](t, rec).Error.Message; got != tt.message {
				t.Errorf("message %q, want %q", got, tt.message)
			}
			if after := e.getHost(ns, loginHost); after.ResourceVersion != before.ResourceVersion {
				t.Errorf("a refused login changed the host: %+v", after.Spec.Login)
			}
			if got := secretText(e, ns); got != beforeSecret {
				t.Errorf("a refused login changed the Secret: %s", got)
			}
			nowhere(t, e, []string{hostPassword, strings.Split(key, "\n")[2], strings.Split(locked, "\n")[2], "1234567890"}, rec)
			// what was asked for is in the audit log once the fields are
			// checked: a wrong one may hold a password
			details := loginDetails(t, e)
			if checked := tt.status == 409; (details["loginAuth"] != "") != checked || (details["login"] == "replaced") != checked {
				t.Errorf("audit details %v", details)
			}
		})
	}

	e := newEnv(t, robotAccount())
	expectError(t, e.admin(http.MethodPut, loginPath, password()), http.StatusNotFound, CodeNotFound, "meshihost default/"+loginHost+" not found")
	expectError(t, e.admin(http.MethodDelete, loginPath, nil), http.StatusNotFound, CodeNotFound, "meshihost default/"+loginHost+" not found")
	expectError(t, e.admin(http.MethodPost, hostKeyPath, nil), http.StatusNotFound, CodeNotFound, "meshihost default/"+loginHost+" not found")
}

// TestSetLoginAllowed: a login is only stored, so whoever uses the server
// does not matter, and neither does a Secret of an earlier host of the name.
func TestSetLoginAllowed(t *testing.T) {
	body := map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")}
	for name, mod := range map[string]func(*v1alpha1.MeshiHost){
		"claimed": func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "worker-1"}
		},
		"held": func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob"}
		},
		"maintenance": func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true },
		"an operation that ended": func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "0123456789abcdef", Action: "acquire-rescue", State: v1alpha1.OperationFailed, Step: "x"}
		},
	} {
		e := newEnv(t, robotAccount(), robotHost("2345678", withUID("uid-host"), mod), loginSecretOf("uid-earlier", map[string]string{"password": "the earlier host's"}))
		expectStatus(t, e.admin(http.MethodPut, loginPath, body), http.StatusOK)
		if got, want := secretText(e, ns), "login=Password root 22 "+fingerprint("a")+", password="+hostPassword; got != want {
			t.Errorf("%s: the Secret has %s", name, got)
		}
		if sec, _ := e.getSecret(ns, loginSecret); !hostlogin.Managed(sec, e.getHost(ns, loginHost)) {
			t.Errorf("%s: the Secret is not this host's: %+v", name, sec.OwnerReferences)
		}
	}
}

// TestLoginHostChangedMeanwhile: what the host may not be is checked on the
// copy that is written, not on the one that was read first.
func TestLoginHostChangedMeanwhile(t *testing.T) {
	var change func(*v1alpha1.MeshiHost)
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if _, ok := obj.(*v1alpha1.MeshiHost); ok && change != nil {
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), fresh); err != nil {
				return err
			}
			change(fresh)
			change = nil
			status := fresh.DeepCopy()
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
			status.ResourceVersion = fresh.ResourceVersion
			if err := c.Status().Update(ctx, status); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}
	body := map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")}
	for _, tt := range []struct {
		name, method string
		change       func(*v1alpha1.MeshiHost)
		message      string
	}{
		{"archived", http.MethodPut, archived("spare"), "is archived: restore it first"},
		{"missing", http.MethodPut, missing, "is not listed by its account any more"},
		{"asked", http.MethodPut, operationAsked, "has inspect, asked for by bob; wait for it"},
		{"asked, to remove", http.MethodDelete, operationAsked, "has inspect, asked for by bob; wait for it"},
		{"no matter", http.MethodPut, func(h *v1alpha1.MeshiHost) { h.Spec.Description = "changed" }, ""},
		{"no matter, to remove", http.MethodDelete, func(h *v1alpha1.MeshiHost) { h.Spec.Description = "changed" }, ""},
	} {
		before := "login=Key root 22, ssh-privatekey=the one before"
		e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", withUID("uid-host"), ownLogin("Key", "")),
			loginSecretOf("uid-host", map[string]string{"login": "Key root 22", "ssh-privatekey": "the one before"}))
		change = tt.change
		var in any
		if tt.method == http.MethodPut {
			in = body
		}
		rec := e.do(tt.method, loginPath, adminToken, in)
		h := e.getHost(ns, loginHost)
		if tt.message == "" {
			expectStatus(t, rec, http.StatusOK)
			if h.Spec.Description != "changed" || (h.Spec.Login != nil && h.Spec.Login.Auth == "Key") || secretText(e, ns) == before {
				t.Errorf("%s: %+v, the Secret %s", tt.name, h.Spec, secretText(e, ns))
			}
			continue
		}
		expectError(t, rec, http.StatusConflict, CodeConflict, tt.message)
		if h.Spec.Login == nil || h.Spec.Login.Auth != "Key" || secretText(e, ns) != before {
			t.Errorf("%s: login %+v, the Secret %s", tt.name, h.Spec.Login, secretText(e, ns))
		}
	}
}

// TestSetLoginSecretFails: the host is written, and its Secret is not. The
// answer says so, meshi sends nothing that was not given for the login the
// host has, and the same request again repairs it.
func TestSetLoginSecretFails(t *testing.T) {
	secretsGR := schema.GroupResource{Resource: "secrets"}
	planted := errors.New("the store said " + hostPassword)
	password := map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")}
	key := testKey(t, "")
	before := map[string]string{"login": "Password root 22 " + fingerprint("z"), "password": "the one before"}
	for _, tt := range []struct {
		name    string
		before  map[string]string
		body    map[string]any
		err     error
		status  int
		message string
	}{
		{"made at once", nil, password, apierrors.NewAlreadyExists(secretsGR, loginSecret), 409, "the login of worker-2345678 changed meanwhile; ask again"},
		{"written at once", before, password, apierrors.NewConflict(secretsGR, loginSecret, errors.New("changed")), 409, "the login of worker-2345678 changed meanwhile; ask again"},
		{"deleted at once", before, password, apierrors.NewNotFound(secretsGR, loginSecret), 409, "the login of worker-2345678 changed meanwhile; ask again"},
		{"a failure", nil, password, apierrors.NewInternalError(errors.New("the store is full")), 500, "the login of worker-2345678 is stored, its password is not: ask again"},
		{"a failure, with another login's before", before, password, apierrors.NewForbidden(secretsGR, loginSecret, errors.New("no")), 500, "the login of worker-2345678 is stored, its password is not: ask again"},
		{"a failure that quotes it", nil, password, apierrors.NewBadRequest(planted.Error()), 500, "the login of worker-2345678 is stored, its password is not: ask again"},
		{"a failure, a key", nil, map[string]any{"auth": "Key", "sshPrivateKey": key}, apierrors.NewInternalError(errors.New("the store is full")), 500, "the login of worker-2345678 is stored, its private key is not: ask again"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fail := true
			refuse := func(obj client.Object) error {
				if _, ok := obj.(*corev1.Secret); ok && fail {
					return tt.err
				}
				return nil
			}
			funcs := interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					return cmpErr(refuse(obj), func() error { return c.Create(ctx, obj, opts...) })
				},
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					return cmpErr(refuse(obj), func() error { return c.Update(ctx, obj, opts...) })
				},
			}
			objs := []client.Object{robotAccount(), robotHost("2345678", withUID("uid-host"))}
			was := "none"
			if tt.before != nil {
				objs = append(objs, loginSecretOf("uid-host", tt.before))
				was = "login=" + tt.before["login"] + ", password=" + tt.before["password"]
			}
			e := newEnvWith(t, envConfig{interceptors: &funcs}, objs...)
			first := e.admin(http.MethodPut, loginPath, tt.body)
			expectStatus(t, first, tt.status)
			if got := decode[errorBody](t, first).Error.Message; got != tt.message {
				t.Errorf("message %q, want %q", got, tt.message)
			}
			h := e.getHost(ns, loginHost)
			if h.Spec.Login == nil || h.Spec.Login.Auth != tt.body["auth"] || secretText(e, ns) != was {
				t.Errorf("login %+v, the Secret %s", h.Spec.Login, secretText(e, ns))
			}
			if d := loginDetails(t, e); d["login"] != "set" || d["loginAuth"] != tt.body["auth"] {
				t.Errorf("audit details %v", d)
			}
			if tt.status == 500 && !strings.Contains(strings.Join(e.logs.all(), "\n"), "the Secret of a host's login is not written") {
				t.Errorf("the log does not say why: %q", e.logs.all())
			}
			fail = false
			again := e.admin(http.MethodPut, loginPath, tt.body)
			expectStatus(t, again, http.StatusOK)
			if got := secretText(e, ns); got == was || !strings.HasPrefix(got, "login="+v1alpha1.LoginText(e.getHost(ns, loginHost).Spec.Login)) {
				t.Errorf("after the second request the Secret has %s", got)
			}
			nowhere(t, e, []string{hostPassword, strings.Split(key, "\n")[2]}, first, again)
		})
	}

	// A login that needs no Secret is whole without the delete of the one
	// before; one that changed since says that somebody else set a login.
	for _, tt := range []struct {
		err    error
		status int
	}{{apierrors.NewInternalError(errors.New("the store is full")), 200}, {apierrors.NewConflict(secretsGR, loginSecret, errors.New("changed")), 409}} {
		funcs := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			return tt.err
		}}
		e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(withKeyRef), robotHost("2345678", withUID("uid-host")), loginSecretOf("uid-host", before))
		expectStatus(t, e.admin(http.MethodPut, loginPath, map[string]any{"user": "debian"}), tt.status)
		if h := e.getHost(ns, loginHost); h.Spec.Login == nil || h.Spec.Login.User != "debian" {
			t.Errorf("%v: login %+v", tt.err, h.Spec.Login)
		}
	}
}

// TestSetLoginOvertaken: a second request comes and goes between the two
// writes of the first. The first one is refused, and what the second one
// was told stands: its password, or that there is none. What the first one
// wrote then goes.
func TestSetLoginOvertaken(t *testing.T) {
	const changed = "the login of worker-2345678 changed meanwhile; ask again"
	password := func(port int, password string) map[string]any {
		return map[string]any{"auth": "Password", "port": port, "password": password, "hostKey": fingerprint("a")}
	}
	for _, before := range []map[string]string{nil, {"login": "Key root 22", "ssh-privatekey": "x"}} {
		for _, tt := range []struct {
			name, method, path string
			body               map[string]any
			login, secret      string
		}{
			{"another password", http.MethodPut, loginPath, password(2222, hostPassword), "Password root 2222 " + fingerprint("a"), "login=Password root 2222 " + fingerprint("a") + ", password=" + hostPassword},
			{"the account's key", http.MethodPut, loginPath, map[string]any{"user": "debian"}, "AccountKey debian 22", "none"},
			{"removed", http.MethodDelete, loginPath, nil, "", "none"},
			{"archived", http.MethodPost, "/api/v1/hosts/default/" + loginHost + "/archive", map[string]any{"reason": "returned"}, "", "none"},
		} {
			t.Run(fmt.Sprintf("%s, a Secret before: %v", tt.name, before != nil), func(t *testing.T) {
				var second func()
				funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					err := c.Patch(ctx, obj, patch, opts...)
					if next := second; next != nil {
						second = nil
						next()
					}
					return err
				}}
				objs := []client.Object{robotAccount(withKeyRef), robotHost("2345678", withUID("uid-host"))}
				if before != nil {
					objs = append(objs, loginSecretOf("uid-host", before))
				}
				e := newEnvWith(t, envConfig{interceptors: &funcs}, objs...)
				second = func() {
					var body any
					if tt.body != nil {
						body = tt.body
					}
					expectStatus(t, e.admin(tt.method, tt.path, body), http.StatusOK)
				}
				first := e.admin(http.MethodPut, loginPath, password(22, "the first one's"))
				expectError(t, first, http.StatusConflict, CodeConflict, changed)
				login := ""
				if l := e.getHost(ns, loginHost).Spec.Login; l != nil {
					login = v1alpha1.LoginText(l)
				}
				if got := secretText(e, ns); login != tt.login || got != tt.secret {
					t.Errorf("the host has the login %q, want %q; the Secret has %s, want %s", login, tt.login, got, tt.secret)
				}
				if log := strings.Join(e.logs.all(), "\n"); strings.Contains(log, "the first one's") || strings.Contains(log, `"host login set" "host"="default/robot-main-2345678" "auth"="Password" "user"="root" "port"=22 `) {
					t.Errorf("the log says that the first login was set: %s", log)
				}
			})
		}
	}

	// The other way round: a login with the account's key does not know of
	// the Secret that somebody made after it looked for one.
	var second func()
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if next := second; next != nil {
			second = nil
			next()
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}
	for _, objs := range [][]client.Object{nil, {loginSecretOf("uid-host", map[string]string{"login": "Key root 22", "ssh-privatekey": "x"})}} {
		e := newEnvWith(t, envConfig{interceptors: &funcs}, append(objs, robotAccount(withKeyRef), robotHost("2345678", withUID("uid-host")))...)
		second = func() {
			expectStatus(t, e.admin(http.MethodPut, loginPath, password(22, hostPassword)), http.StatusOK)
		}
		expectStatus(t, e.admin(http.MethodPut, loginPath, map[string]any{"user": "debian"}), http.StatusOK)
		if h := e.getHost(ns, loginHost); h.Spec.Login == nil || h.Spec.Login.User != "debian" || secretText(e, ns) != "none" {
			t.Errorf("with %d Secrets before: login %+v, the Secret %s", len(objs), h.Spec.Login, secretText(e, ns))
		}
	}
}

// TestSetLoginLooksAgain: the look after both writes fails. A login whose
// Secret cannot be read again is set; one whose host cannot be is not
// answered for.
func TestSetLoginLooksAgain(t *testing.T) {
	for _, tt := range []struct {
		name   string
		fails  func(client.Object) bool
		status int
	}{
		{"the Secret", func(obj client.Object) bool { _, ok := obj.(*corev1.Secret); return ok }, http.StatusOK},
		{"the host", func(obj client.Object) bool { _, ok := obj.(*v1alpha1.MeshiHost); return ok }, http.StatusInternalServerError},
	} {
		written := false
		funcs := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if written && tt.fails(obj) {
				return apierrors.NewInternalError(errors.New("the store is slow"))
			}
			return c.Get(ctx, key, obj, opts...)
		}, Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			written = true
			return c.Create(ctx, obj, opts...)
		}}
		e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", withUID("uid-host")))
		rec := e.admin(http.MethodPut, loginPath, map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")})
		expectStatus(t, rec, tt.status)
		written = false
		if log := strings.Join(e.logs.all(), "\n"); !strings.Contains(log, "the store is slow") || secretText(e, ns) == "none" {
			t.Errorf("%s: the Secret has %s, log %s", tt.name, secretText(e, ns), log)
		}
		nowhere(t, e, []string{hostPassword}, rec)
	}
}

// TestLoginCallerGone: whoever asked goes away between the two writes, as a
// proxy does that waited long enough. Nobody would read an answer that says
// that half of it is missing, so the second write is done all the same.
func TestLoginCallerGone(t *testing.T) {
	var gone context.CancelFunc
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		err := c.Patch(ctx, obj, patch, opts...)
		gone()
		return cmpErr(ctx.Err(), func() error { return err })
	}, Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		return cmpErr(ctx.Err(), func() error { return c.Create(ctx, obj, opts...) })
	}, Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		return cmpErr(ctx.Err(), func() error { return c.Delete(ctx, obj, opts...) })
	}}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", withUID("uid-host")))
	for _, step := range []struct {
		method, body, login, secret string
	}{
		{http.MethodPut, `{"auth":"Password","password":"` + hostPassword + `","hostKey":"` + fingerprint("a") + `"}`,
			"Password root 22 " + fingerprint("a"), "login=Password root 22 " + fingerprint("a") + ", password=" + hostPassword},
		{http.MethodDelete, "", "", "none"},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		gone = cancel
		req := newRequest(t, step.method, loginPath, step.body).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminToken)
		expectStatus(t, serve(e, req), http.StatusOK)
		if ctx.Err() == nil {
			t.Errorf("%s: the host was not written", step.method)
		}
		login := ""
		if l := e.getHost(ns, loginHost).Spec.Login; l != nil {
			login = v1alpha1.LoginText(l)
		}
		if got := secretText(e, ns); login != step.login || got != step.secret {
			t.Errorf("%s: login %q, the Secret %s", step.method, login, got)
		}
	}
}

// cmpErr is err, else what next returns.
func cmpErr(err error, next func() error) error {
	if err != nil {
		return err
	}
	return next()
}

// TestRemoveLogin: what stands in the way of removing a login, and which
// Secret goes with it.
func TestRemoveLogin(t *testing.T) {
	made := loginSecretOf("uid-host", map[string]string{"login": "Key root 22", "ssh-privatekey": "x"})
	byHand := made.DeepCopy()
	byHand.OwnerReferences = nil
	system := made.DeepCopy()
	system.Labels[secrets.LabelSystemSecret] = "true"
	for _, tt := range []struct {
		name    string
		host    []func(*v1alpha1.MeshiHost)
		sec     *corev1.Secret
		message string
		stays   bool
	}{
		{"its own", []func(*v1alpha1.MeshiHost){ownLogin("Key", "")}, made, "", false},
		{"missing", []func(*v1alpha1.MeshiHost){ownLogin("Key", ""), missing}, made, "", false},
		{"archived", []func(*v1alpha1.MeshiHost){archived("spare")}, made, "", false},
		{"left over without a login", nil, made, "", false},
		{"left over, and an operation asked for", []func(*v1alpha1.MeshiHost){operationAsked}, made, "", false},
		{"an operation asked for", []func(*v1alpha1.MeshiHost){ownLogin("Key", ""), operationAsked}, made, "worker-2345678 has inspect, asked for by bob; wait for it", true},
		{"made by hand", []func(*v1alpha1.MeshiHost){ownLogin("Key", "")}, byHand, "", true},
		{"one meshi writes for itself", []func(*v1alpha1.MeshiHost){ownLogin("Key", "")}, system, "", true},
	} {
		e := newEnv(t, robotAccount(), robotHost("2345678", append(tt.host, withUID("uid-host"))...), tt.sec.DeepCopy())
		rec := e.admin(http.MethodDelete, loginPath, nil)
		if tt.message != "" {
			expectError(t, rec, http.StatusConflict, CodeConflict, tt.message)
		} else {
			expectStatus(t, rec, http.StatusOK)
			if d := decode[HostDetail](t, rec); d.Login != nil {
				t.Errorf("%s: the answer has the login %+v", tt.name, d.Login)
			}
		}
		if h := e.getHost(ns, loginHost); (h.Spec.Login != nil) != (tt.message != "") {
			t.Errorf("%s: login %+v", tt.name, h.Spec.Login)
		}
		if _, ok := e.getSecret(ns, loginSecret); ok != tt.stays {
			t.Errorf("%s: the Secret is there: %v", tt.name, ok)
		}
	}

	// the Secret cannot be deleted: the login is gone all the same. The log has
	// the reason alone, as the words of an API server may quote the Secret
	funcs := interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
		return apierrors.NewInternalError(errors.New("the store is full"))
	}}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", withUID("uid-host"), ownLogin("Key", "")), made.DeepCopy())
	expectStatus(t, e.admin(http.MethodDelete, loginPath, nil), http.StatusOK)
	if log := strings.Join(e.logs.all(), "\n"); e.getHost(ns, loginHost).Spec.Login != nil || !strings.Contains(log, "the Secret of a host's removed login is not deleted") || !strings.Contains(log, "the API server refused it (InternalError)") || strings.Contains(log, "the store is full") {
		t.Errorf("login %+v, log %s", e.getHost(ns, loginHost).Spec.Login, log)
	}
}

// TestRemoveLoginOnce: of two people who remove a login at once, the audit
// log names the one who did.
func TestRemoveLoginOnce(t *testing.T) {
	var second func()
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if next := second; next != nil {
			second = nil
			next()
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", withUID("uid-host"), ownLogin("Key", "")))
	second = func() {
		expectStatus(t, e.admin(http.MethodDelete, loginPath, nil), http.StatusOK)
		if got := loginDetails(t, e); !maps.Equal(got, map[string]string{"login": "removed"}) {
			t.Errorf("audit details of the removal %v", got)
		}
	}
	expectStatus(t, e.admin(http.MethodDelete, loginPath, nil), http.StatusOK)
	if got := loginDetails(t, e); len(got) != 0 {
		t.Errorf("audit details of the request that found no login %v", got)
	}
	if n := strings.Count(strings.Join(e.logs.all(), "\n"), "host login removed"); n != 1 {
		t.Errorf("%d lines say that the login was removed, want 1", n)
	}

	// one that is refused says what it was about to do
	e = newEnv(t, robotAccount(), robotHost("2345678", ownLogin("Key", ""), operationAsked))
	expectStatus(t, e.admin(http.MethodDelete, loginPath, nil), http.StatusConflict)
	if got := loginDetails(t, e); !maps.Equal(got, map[string]string{"login": "removed"}) {
		t.Errorf("audit details of a refused removal %v", got)
	}
}

// TestLoginPastTheCache: a login that was just set, and that the cache does
// not have yet, is removed, and an acquire or an inspect that the UI asks for
// right after it is not refused.
func TestLoginPastTheCache(t *testing.T) {
	stale := []client.Object{robotHost("2345678", withUID("uid-host"))}
	e := laggingEnv(t, &stale, robotAccount(), robotHost("2345678", withUID("uid-host"), ownLogin("Password", fingerprint("a"))),
		loginSecretOf("uid-host", map[string]string{"password": "x"}))
	for _, action := range []string{"acquire", "inspect"} {
		expectStatus(t, e.admin(http.MethodPost, "/api/v1/hosts/default/"+loginHost+"/actions", map[string]any{"action": action}), http.StatusAccepted)
		h := e.liveHost(ns, loginHost)
		h.Annotations = nil
		if err := e.client.Update(t.Context(), h); err != nil {
			t.Fatal(err)
		}
	}
	expectStatus(t, e.admin(http.MethodDelete, loginPath, nil), http.StatusOK)
	if h := e.liveHost(ns, loginHost); h.Spec.Login != nil || secretText(e, ns) != "none" {
		t.Errorf("login %+v, the Secret %s", h.Spec.Login, secretText(e, ns))
	}
}

// TestLoginActions: what an inspect and an acquire may log in with, and what
// the host's details say of it.
func TestLoginActions(t *testing.T) {
	const none = "the account has no inspection settings (a key or a password for SSH), and the host has no login of its own"
	const talos = "Talos has no SSH: acquire-rescue restarts the server into the rescue system and looks at it there; " +
		"if another system runs on it by now, set a login of its own"
	for _, tt := range []struct {
		name    string
		account *v1alpha1.MeshiAccount
		login   func(*v1alpha1.MeshiHost)
		why     string
	}{
		{"nothing", robotAccount(), func(*v1alpha1.MeshiHost) {}, none},
		{"the account's", robotAccount(withKeyRef), func(*v1alpha1.MeshiHost) {}, ""},
		{"a password of its own", robotAccount(), ownLogin("Password", fingerprint("a")), ""},
		{"a key of its own", robotAccount(), ownLogin("Key", ""), ""},
		{"the account's key", robotAccount(withKeyRef), ownLogin("AccountKey", ""), ""},
		{"the account's key, which it has not", robotAccount(), ownLogin("AccountKey", ""), "the host's login uses the account's key, and the account has none"},
		{"the account's, and Talos has no SSH", robotAccount(withKeyRef), runsTalos, talos},
		{"nothing, and Talos has no SSH", robotAccount(), runsTalos, talos},
		{"the account's, in the rescue system before Talos", robotAccount(withKeyRef), func(h *v1alpha1.MeshiHost) {
			runsTalos(h)
			h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Address: "192.0.2.17"}
		}, ""},
		{"a key of its own, for what runs instead of Talos", robotAccount(), func(h *v1alpha1.MeshiHost) {
			runsTalos(h)
			ownLogin("Key", "")(h)
		}, ""},
	} {
		for _, action := range []string{"inspect", "acquire"} {
			e := newEnv(t, tt.account.DeepCopy(), robotHost("2345678", tt.login))
			d := decode[HostDetail](t, e.admin(http.MethodGet, "/api/v1/hosts/default/"+loginHost, nil))
			if d.InspectionConfigured != (tt.why == "") {
				t.Errorf("%s: inspectionConfigured %v", tt.name, d.InspectionConfigured)
			}
			rec := e.admin(http.MethodPost, "/api/v1/hosts/default/"+loginHost+"/actions", map[string]any{"action": action})
			if tt.why == "" {
				expectStatus(t, rec, http.StatusAccepted)
				continue
			}
			expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid)
			if got, want := decode[errorBody](t, rec).Error.Message, "action: "+action+" needs something to log in with: "+tt.why; got != want {
				t.Errorf("%s: message %q, want %q", tt.name, got, want)
			}
		}
	}

	// the key a login must see: what somebody confirmed, what the host's own
	// login saw, what the account's recorded
	for _, tt := range []struct {
		name            string
		login           func(*v1alpha1.MeshiHost)
		loginKey, known string
	}{
		{"confirmed", ownLogin("Password", fingerprint("a")), fingerprint("b"), fingerprint("a")},
		{"seen by its own login", ownLogin("Key", ""), fingerprint("b"), fingerprint("b")},
		{"recorded by the account's", ownLogin("Key", ""), "", fingerprint("c")},
		{"no login of its own", func(*v1alpha1.MeshiHost) {}, fingerprint("b"), fingerprint("c")},
	} {
		h := robotHost("2345678", tt.login)
		h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: fingerprint("c"), LoginHostKey: tt.loginKey}
		if d := NewHostDetail(h, robotAccount()); d.Inspection == nil || d.Inspection.HostKey != tt.known {
			t.Errorf("%s: %+v, want the host key %s", tt.name, d.Inspection, tt.known)
		}
	}
	// what kubectl leaves out has its default
	h := robotHost("2345678")
	h.Spec.Login = &v1alpha1.HostLogin{}
	if l := NewHostDetail(h, nil).Login; l == nil || *l != (HostLogin{Auth: "AccountKey", User: "root", Port: 22}) {
		t.Errorf("an empty login is %+v", l)
	}
}

// TestArchiveRemovesLogin: the login goes in the write that archives, and a
// restored host has none.
func TestArchiveRemovesLogin(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678", owned, ownLogin("Password", fingerprint("a"))))
	path := "/api/v1/hosts/default/" + loginHost + "/archive"
	rec := e.admin(http.MethodPost, path, map[string]any{"reason": "returned"})
	expectStatus(t, rec, http.StatusOK)
	h := e.getHost(ns, loginHost)
	if d := decode[HostDetail](t, rec); d.Login != nil || d.Archive == nil || h.Spec.Login != nil || h.Spec.Archive == nil || len(h.OwnerReferences) != 0 {
		t.Errorf("archived: login %+v, stored %+v", d.Login, h.Spec)
	}
	rec = e.admin(http.MethodDelete, path, nil)
	expectStatus(t, rec, http.StatusOK)
	if d := decode[HostDetail](t, rec); d.Login != nil {
		t.Errorf("restored with the login %+v", d.Login)
	}
}

// TestAccountRefusesHostLogin: an account cannot name the Secret that meshi
// made for a host's login. Its password would go to every server of the
// account.
func TestAccountRefusesHostLogin(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678", withUID("uid-host"), ownLogin("Password", fingerprint("a"))),
		loginSecretOf("uid-host", map[string]string{"login": "Password root 22 " + fingerprint("a"), "password": hostPassword}))
	const why = ": secret default/" + loginSecret + " is a Secret that meshi made for a host (label meshi.zhurko.de/host); an account cannot use it"
	for _, tt := range []struct {
		method, path string
		body         map[string]any
		field        string
	}{
		{http.MethodPost, "/api/v1/accounts", map[string]any{"name": "robot-x", "type": "hetzner-robot", "existingSecret": loginSecret}, "existingSecret"},
		{http.MethodPost, "/api/v1/accounts", map[string]any{
			"name": "cloud-x", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"}, "inspection": map[string]any{"existingSecret": loginSecret},
		}, "inspection.existingSecret"},
		{http.MethodPatch, "/api/v1/accounts/default/robot-main", map[string]any{"inspection": map[string]any{"existingSecret": loginSecret}}, "inspection.existingSecret"},
	} {
		rec := e.admin(tt.method, tt.path, tt.body)
		expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, tt.field+why)
		nowhere(t, e, []string{hostPassword}, rec)
	}
	if e.getAccount(ns, "robot-main").Spec.Inspection != nil {
		t.Error("the refused inspection was set")
	}
}

// storeHost is default/robot-main-2345678 of a fake store in a namespace of
// a real one, listed by its account.
func storeHost(t *testing.T, c client.Client, namespace string) {
	t.Helper()
	h := bareHost(namespace, "robot-main", "2345678")
	h.CreationTimestamp = metav1.Time{}
	if err := c.Create(t.Context(), h); err != nil {
		t.Fatal(err)
	}
}

func storeNamespace(t *testing.T, c client.Client) string {
	t.Helper()
	obj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := testenv.CreateNamespace(t.Context(), c, obj); err != nil {
		t.Fatal(err)
	}
	return obj.Name
}

// storeServer is an API server on a store.
func storeServer(t *testing.T, c client.WithWatch, namespace string, mods ...func(*Options)) *testEnv {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "admin"), adminToken)
	rec, logs := &audit.MemoryRecorder{}, &lineLog{}
	opts := Options{Client: c, TokensDir: dir, DefaultNamespace: namespace, Version: "v0.1.0-test", Recorder: rec, Log: logs.logger()}
	for _, m := range mods {
		m(&opts)
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: dir, audit: rec, logs: logs}
}

// TestLoginStore: the API's checks against the CRD, the login and its Secret
// in a store, and requests at the same time.
func TestLoginStore(t *testing.T) {
	c := crdClient(t)
	key := testKey(t, "")

	// What the API takes, the CRD takes; what the API refuses for the login
	// itself, the CRD refuses.
	t.Run("the CRD", func(t *testing.T) {
		namespace := storeNamespace(t, c)
		for _, tt := range []struct {
			name string
			in   loginRequest
			ok   bool
		}{
			{"the defaults", loginRequest{}, true},
			{"a password", loginRequest{Auth: "Password", Password: "x", HostKey: fingerprint("+")}, true},
			{"a key", loginRequest{Auth: "Key", SSHPrivateKey: key}, true},
			{"64 characters", loginRequest{User: strings.Repeat("ü", 64)}, true},
			{"65 characters", loginRequest{User: strings.Repeat("u", 65)}, false},
			{"a domain user", loginRequest{User: `CORP\admin`}, true},
			{"a space", loginRequest{User: "a b"}, false},
			{"a no-break space", loginRequest{User: "a\u00a0b"}, false},
			{"a line separator", loginRequest{User: "a\u2028b"}, false},
			{"an ideographic space", loginRequest{User: "a\u3000b"}, false},
			{"a zero-width space", loginRequest{User: "a\u200bb"}, true},
			{"a line break", loginRequest{User: "root\n"}, false},
			{"a C1 control", loginRequest{User: "a\u0085b"}, false},
			{"delete", loginRequest{User: "a\x7fb"}, false},
			{"port 1", loginRequest{Port: 1}, true},
			{"port 65535", loginRequest{Port: 65535}, true},
			{"port 65536", loginRequest{Port: 65536}, false},
			{"port -1", loginRequest{Port: -1}, false},
			{"another auth", loginRequest{Auth: "password"}, false},
			{"a password without a host key", loginRequest{Auth: "Password", Password: "x"}, false},
			{"an MD5 fingerprint", loginRequest{HostKey: "MD5:0f:d0:d5:3a:30:3c:ac:6a:46:03:3e:bd:d6:3d:ed:16"}, false},
			{"a fingerprint of 42 characters", loginRequest{HostKey: "SHA256:" + strings.Repeat("a", 42)}, false},
			{"a fingerprint and more", loginRequest{HostKey: fingerprint("a") + "="}, false},
			{"a fingerprint and a line break", loginRequest{HostKey: fingerprint("a") + "\n"}, false},
		} {
			var p problems
			checkLogin(&p, &tt.in)
			if got := len(p) == 0; got != tt.ok {
				t.Errorf("%s: the API takes it: %v, want %v (%v)", tt.name, got, tt.ok, p)
			}
			h := bareHost(namespace, "robot-main", "2345678")
			h.CreationTimestamp = metav1.Time{}
			h.Spec.Login, _ = tt.in.login()
			if err := c.Create(t.Context(), h, client.DryRunAll); (err == nil) != tt.ok {
				t.Errorf("%s: the CRD takes it: %v, want %v (%v)", tt.name, err == nil, tt.ok, err)
			}
		}
	})

	t.Run("through the API", func(t *testing.T) {
		namespace := storeNamespace(t, c)
		storeHost(t, c, namespace)
		e := storeServer(t, c, namespace)
		path := "/api/v1/hosts/" + namespace + "/" + loginHost + "/login"
		var answers []*httptest.ResponseRecorder
		for _, step := range []struct {
			body map[string]any
			want string
		}{
			{map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")}, "login=Password root 22 " + fingerprint("a") + ", password=" + hostPassword},
			{map[string]any{"auth": "Key", "user": "debian", "port": 2222, "sshPrivateKey": key}, "login=Key debian 2222, ssh-privatekey=" + key},
			{map[string]any{"auth": "Password", "password": hostPassword + "2", "hostKey": fingerprint("b")}, "login=Password root 22 " + fingerprint("b") + ", password=" + hostPassword + "2"},
		} {
			rec := e.admin(http.MethodPut, path, step.body)
			answers = append(answers, rec)
			expectStatus(t, rec, http.StatusOK)
			if got := secretText(e, namespace); got != step.want {
				t.Errorf("the Secret has %s, want %s", got, step.want)
			}
			if h := e.getHost(namespace, loginHost); h.Spec.Login == nil || !strings.HasPrefix(step.want, "login="+v1alpha1.LoginText(h.Spec.Login)+", ") {
				t.Errorf("the host has the login %+v", h.Spec.Login)
			}
			if d := decode[HostDetail](t, rec); d.Login == nil || d.Login.HostKey != cmpString(step.body["hostKey"]) {
				t.Errorf("answer %+v", d.Login)
			}
		}
		rec := e.admin(http.MethodDelete, path, nil)
		expectStatus(t, rec, http.StatusOK)
		if h := e.getHost(namespace, loginHost); h.Spec.Login != nil || secretText(e, namespace) != "none" {
			t.Errorf("after removing it: login %+v, the Secret %s", h.Spec.Login, secretText(e, namespace))
		}
		nowhere(t, e, []string{hostPassword, strings.Split(key, "\n")[2]}, append(answers, rec)...)
	})

	// Requests at the same time: one that is refused says so, and whatever
	// stands in the end, a password is only ever beside the port and the
	// host key it was sent with, and none stays for a host whose login needs
	// none. The next request alone goes through.
	t.Run("at the same time", func(t *testing.T) {
		namespace := storeNamespace(t, c)
		storeHost(t, c, namespace)
		acct := robotAccount(withKeyRef)
		acct.ObjectMeta = metav1.ObjectMeta{Namespace: namespace, Name: acct.Name}
		if err := c.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
		e := storeServer(t, c, namespace)
		path := "/api/v1/hosts/" + namespace + "/" + loginHost + "/login"
		body := func(i int) map[string]any {
			return map[string]any{"auth": "Password", "port": 2200 + i, "password": fmt.Sprintf("password-of-%d", 2200+i), "hostKey": fingerprint(string(rune('a' + i)))}
		}
		want := func(i int) string {
			return fmt.Sprintf("login=Password root %d %s, password=password-of-%d", 2200+i, fingerprint(string(rune('a'+i))), 2200+i)
		}
		// atOnce sends the bodies at the same time, nil for a DELETE.
		atOnce := func(bodies ...map[string]any) {
			t.Helper()
			codes := make([]int, len(bodies))
			var wg sync.WaitGroup
			for i, body := range bodies {
				wg.Go(func() {
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodDelete, path, nil)
					if body != nil {
						data, _ := json.Marshal(body)
						req = httptest.NewRequest(http.MethodPut, path, strings.NewReader(string(data)))
						req.Header.Set("Content-Type", "application/json")
					}
					req.Header.Set("Authorization", "Bearer "+adminToken)
					e.handler.ServeHTTP(rec, req)
					codes[i] = rec.Code
				})
			}
			wg.Wait()
			for i, code := range codes {
				if code != http.StatusOK && code != http.StatusConflict {
					t.Errorf("request %d got %d", i, code)
				}
			}
			got := secretText(e, namespace)
			if got != "none" && got != want(0) && got != want(1) && got != want(2) {
				t.Errorf("the Secret mixes two logins: %s", got)
			}
			if h := e.getHost(namespace, loginHost); !hostlogin.NeedsSecret(h) && got != "none" {
				t.Errorf("a password stayed for a host with the login %+v (answers %v)", h.Spec.Login, codes)
			}
		}
		accountKey := map[string]any{"user": "debian"}
		for round := range 5 {
			atOnce(body(0), body(1), body(2), accountKey, nil)
			expectStatus(t, e.admin(http.MethodPut, path, body(4)), http.StatusOK)
			if h := e.getHost(namespace, loginHost); h.Spec.Login == nil || h.Spec.Login.Port != 2204 || secretText(e, namespace) != want(4) {
				t.Errorf("round %d: login %+v, the Secret %s", round, h.Spec.Login, secretText(e, namespace))
			}
		}
		// two alone, and no Secret before: they meet between their writes
		// more often
		for range 20 {
			expectStatus(t, e.admin(http.MethodDelete, path, nil), http.StatusOK)
			atOnce(body(0), accountKey)
		}
	})
}

// cmpString is a body's text field; "" where it is left out.
func cmpString(v any) string {
	s, _ := v.(string)
	return s
}

// TestOlderCRDRefusesLogin: on a cluster whose MeshiHost CRD predates
// spec.login the login is refused by the name of the field, and no Secret is
// written for one that is not there.
func TestOlderCRDRefusesLogin(t *testing.T) {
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
		if strings.HasSuffix(f, "_meshihosts.yaml") {
			var crd map[string]any
			if err := yaml.Unmarshal(data, &crd); err != nil {
				t.Fatal(err)
			}
			for _, v := range crd["spec"].(map[string]any)["versions"].([]any) {
				schema := v.(map[string]any)["schema"].(map[string]any)["openAPIV3Schema"].(map[string]any)
				spec := schema["properties"].(map[string]any)["spec"].(map[string]any)["properties"].(map[string]any)
				if spec["login"] == nil {
					t.Fatal("the CRD has no spec.login to take away")
				}
				delete(spec, "login")
			}
			if data, err = yaml.Marshal(crd); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(dir, filepath.Base(f)), string(data))
	}
	c := crdClientWith(t, dir)
	namespace := storeNamespace(t, c)
	storeHost(t, c, namespace)
	e := storeServer(t, c, namespace)
	path := "/api/v1/hosts/" + namespace + "/" + loginHost
	rec := e.admin(http.MethodPut, path+"/login", map[string]any{"auth": "Password", "password": hostPassword, "hostKey": fingerprint("a")})
	expectError(t, rec, http.StatusInternalServerError, CodeInternal,
		"the MeshiHost CRD in the cluster (meshihosts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know spec.login",
		"upgrade meshi's CRDs")
	if got := secretText(e, namespace); got != "none" {
		t.Errorf("a Secret was written: %s", got)
	}
	// what needs no login works as before
	expectStatus(t, e.admin(http.MethodDelete, path+"/login", nil), http.StatusOK)
	expectStatus(t, e.admin(http.MethodPost, path+"/archive", nil), http.StatusOK)
	nowhere(t, e, []string{hostPassword}, rec)
}

// TestReadHostKey: the key of the host's own server, on the port asked for,
// without a login and without a trace.
func TestReadHostKey(t *testing.T) {
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	var dialed []string
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return new(net.Dialer).DialContext(ctx, network, fmt.Sprintf("127.0.0.1:%d", sshd.Port))
	}
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{ns}})
	for _, tt := range []struct {
		name  string
		host  func(*v1alpha1.MeshiHost)
		body  any
		port  int32
		known string
	}{
		{"no body", func(*v1alpha1.MeshiHost) {}, nil, 22, ""},
		{"port 0", func(*v1alpha1.MeshiHost) {}, map[string]any{"port": 0}, 22, ""},
		{"a port, known to the account's login", func(h *v1alpha1.MeshiHost) {
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: fingerprint("r")}
		}, map[string]any{"port": 2222}, 2222, fingerprint("r")},
		{"known to its own login", func(h *v1alpha1.MeshiHost) {
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: fingerprint("r"), LoginHostKey: fingerprint("l")}
		}, map[string]any{}, 22, fingerprint("l")},
		{"confirmed, and an operation under way", func(h *v1alpha1.MeshiHost) {
			ownLogin("Password", fingerprint("a"))(h)
			operationAsked(h)
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: fingerprint("r"), LoginHostKey: fingerprint("l")}
		}, map[string]any{"port": 22}, 22, fingerprint("a")},
	} {
		dialed = nil
		e := newEnvWith(t, envConfig{opts: func(o *Options) { withSessions(ts)(o); o.Dial = dial }}, robotAccount(), robotHost("2345678", tt.host))
		before, events := e.getHost(ns, loginHost).ResourceVersion, len(e.audit.Events())
		rec := e.as("s-alice", http.MethodPost, hostKeyPath, tt.body)
		expectStatus(t, rec, http.StatusOK)
		want := HostKeyAnswer{Address: "192.0.2.17", Port: tt.port, HostKey: sshd.HostKeyFingerprint(), KeyType: "ssh-ed25519", Known: tt.known}
		if got := decode[HostKeyAnswer](t, rec); got != want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, want)
		}
		if to := fmt.Sprintf("192.0.2.17:%d", tt.port); len(dialed) != 1 || dialed[0] != to {
			t.Errorf("%s: meshi connected to %v, want %s", tt.name, dialed, to)
		}
		if n := len(e.audit.Events()) - events; n != 0 || e.getHost(ns, loginHost).ResourceVersion != before {
			t.Errorf("%s: %d audit events, the host is at %s, was at %s", tt.name, n, e.getHost(ns, loginHost).ResourceVersion, before)
		}
	}
	if a := sshd.Attempts(); len(a) != 0 {
		t.Errorf("the server saw %d logins", len(a))
	}
}

// TestReadHostKeyProblems: a server that shows no key is an answer in
// meshi's own words; a host whose server is not known to be there is refused
// before anything is dialed.
func TestReadHostKeyProblems(t *testing.T) {
	const planted = "planted-by-the-server"
	pipe := func(server func(net.Conn)) func(context.Context, string, string) (net.Conn, error) {
		return func(context.Context, string, string) (net.Conn, error) {
			ours, theirs := net.Pipe()
			go func() {
				defer theirs.Close()
				server(theirs)
			}()
			return ours, nil
		}
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	never := func(context.Context, string, string) (net.Conn, error) {
		t.Error("meshi connected to something")
		return nil, errors.New(planted)
	}
	address := func(v string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = v }
	}
	for _, tt := range []struct {
		name    string
		host    func(*v1alpha1.MeshiHost)
		dial    func(context.Context, string, string) (net.Conn, error)
		problem string
	}{
		{"no address", address(""), never, "the host has no IPv4 address"},
		{"an IPv6 address", address("2001:db8:10:7::1"), never, "the host has no IPv4 address"},
		{"a name", address("db.example.com"), never, "the host has no IPv4 address"},
		{"silent", address("192.0.2.17"), func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, "nothing answered on port 2222 within 10 seconds"},
		{"no way there", address("192.0.2.17"), func(context.Context, string, string) (net.Conn, error) { return nil, errors.New(planted) }, "nothing answered on port 2222 within 10 seconds"},
		{"refused", address("192.0.2.17"), func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, closed.Addr().String())
		}, "the server refuses connections on port 2222"},
		{"no SSH", address("192.0.2.17"), pipe(func(c net.Conn) {
			go func() { _, _ = io.Copy(io.Discard, c) }()
			_, _ = io.WriteString(c, "HTTP/1.1 400 "+planted+"\r\n\r\n")
		}), "what answers on port 2222 did not show an SSH host key"},
	} {
		run := func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Dial = tt.dial }}, robotAccount(), robotHost("2345678", tt.host, ownLogin("Password", fingerprint("a"))))
			events := len(e.audit.Events())
			rec := e.admin(http.MethodPost, hostKeyPath, map[string]any{"port": 2222})
			expectStatus(t, rec, http.StatusOK)
			want := HostKeyAnswer{Address: "192.0.2.17", Port: 2222, Known: fingerprint("a"), Problem: tt.problem}
			if tt.problem == "the host has no IPv4 address" {
				want.Address = ""
			}
			if got := decode[HostKeyAnswer](t, rec); got != want {
				t.Errorf("%s: %+v, want %+v", tt.name, got, want)
			}
			if len(e.audit.Events()) != events || strings.Contains(strings.Join(e.logs.all(), "\n"), planted) {
				t.Errorf("%s: audit events %v, log %q", tt.name, e.audit.Events(), e.logs.all())
			}
		}
		if tt.name == "refused" {
			run(t) // a connection of the system's, which no fake clock waits for
			continue
		}
		synctest.Test(t, run)
	}

	for name, tt := range map[string]struct {
		host    func(*v1alpha1.MeshiHost)
		body    map[string]any
		status  int
		message string
	}{
		"archived":   {archived("spare"), map[string]any{}, 409, "worker-2345678 is archived: restore it first"},
		"missing":    {missing, map[string]any{}, 409, "worker-2345678 is not listed by its account any more, and its address may be another server's by now"},
		"port":       {func(*v1alpha1.MeshiHost) {}, map[string]any{"port": 65536}, 422, "port: must be between 1 and 65535, not 65536"},
		"port -1":    {func(*v1alpha1.MeshiHost) {}, map[string]any{"port": -1}, 422, "port: must be between 1 and 65535, not -1"},
		"an address": {func(*v1alpha1.MeshiHost) {}, map[string]any{"address": "198.51.100.1"}, 400, `request body: json: unknown field "address"`},
	} {
		e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Dial = never }}, robotAccount(), robotHost("2345678", tt.host))
		rec := e.admin(http.MethodPost, hostKeyPath, tt.body)
		expectStatus(t, rec, tt.status)
		if got := decode[errorBody](t, rec).Error.Message; got != tt.message {
			t.Errorf("%s: %q, want %q", name, got, tt.message)
		}
	}
}

// TestReadHostKeyLimit: four at once, the fifth waits for a place and is
// told to come again; a request that went away leaves its place.
func TestReadHostKeyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dialing atomic.Int32
		e := newEnvWith(t, envConfig{opts: func(o *Options) {
			o.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
				dialing.Add(1)
				defer dialing.Add(-1)
				<-ctx.Done()
				return nil, ctx.Err()
			}
		}}, robotAccount(), robotHost("2345678"))
		ask := func(ctx context.Context) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, hostKeyPath, nil).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+adminToken)
			rec := httptest.NewRecorder()
			e.handler.ServeHTTP(rec, req)
			return rec
		}
		gone, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for i := range hostKeySlots {
			wg.Go(func() {
				if i == 0 {
					if rec := ask(gone); rec.Code != http.StatusServiceUnavailable {
						t.Errorf("a request that went away: %d %s", rec.Code, rec.Body.String())
					}
					return
				}
				if rec := ask(t.Context()); rec.Code != http.StatusOK {
					t.Errorf("a request with a place: %d %s", rec.Code, rec.Body.String())
				}
			})
		}
		synctest.Wait()
		if n := dialing.Load(); n != hostKeySlots {
			t.Fatalf("%d servers are asked at once, want %d", n, hostKeySlots)
		}
		start := time.Now()
		rec := ask(t.Context())
		if waited := time.Since(start); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" || waited != hostKeyWait {
			t.Errorf("the fifth got %d after %s, Retry-After %q", rec.Code, waited, rec.Header().Get("Retry-After"))
		}
		expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable, "too many host keys are being read at once: try again")
		leave()
		synctest.Wait()
		if n := dialing.Load(); n != hostKeySlots-1 {
			t.Errorf("%d servers are asked after one request went away", n)
		}
		if rec := ask(t.Context()); rec.Code != http.StatusOK {
			t.Errorf("the place it left: %d %s", rec.Code, rec.Body.String())
		}
		wg.Wait()
	})
}
