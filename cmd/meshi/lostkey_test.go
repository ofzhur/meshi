// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/secrets"
)

// condition is what TestLostKey reads of an account's condition.
type condition struct{ Type, Status, Reason, Message string }

// account is what TestLostKey reads of an account.
type account struct {
	CredentialsSecret string
	SSH               *struct{ PublicKey, Message string }
	Conditions        []condition
}

func (a account) condition(kind string) condition {
	for _, c := range a.Conditions {
		if c.Type == kind {
			return c
		}
	}
	return condition{}
}

// TestLostKey follows a meshi whose key file is lost in the middle of its
// work, to the end: it does not start, the command deletes what nobody can
// open, and then meshi has every host with what people know of it, says at
// the account, the login and the user what is missing, and works again with
// new credentials.
func TestLostKey(t *testing.T) {
	const firstToken, secondToken = "planted-provider-token-4715", "planted-provider-token-4716"
	const password, loginPassword = "planted-ssh-password-4715", "planted-login-password-4715"
	const description, profile = "belongs to the shop", "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"
	const web, api = fakehetzner.CloudWebFSN, fakehetzner.CloudAPI
	cloud := fakehetzner.NewDefaultCloud(firstToken)
	cloud.SetActionDuration(0)
	door := &gate{isp: cloud}
	isp := httptest.NewServer(door)
	defer isp.Close()
	s := newSite(t)
	for what, secret := range map[string]string{"the ISP's first token": firstToken, "the ISP's second token": secondToken, "the SSH password": password, "the login's password": loginPassword} {
		s.secrets[what] = secret
	}
	auth := s.file("auth.yaml")
	if err := os.WriteFile(auth, []byte(`apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: http://`+s.api+`
local:
  enabled: true
  bootstrap: {username: alice}
  mfa: {required: false}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The API takes no URL of an ISP. Until the account's Secret has the
	// fake's, nothing leaves this machine: there is no such proxy.
	env := []string{"HTTPS_PROXY=http://127.0.0.1:9"}
	args := []string{"--auth-config=" + auth, "--acquisition-for-new-accounts=false"}
	run := func() *meshi { return s.start(env, args...) }
	toFake := func() {
		t.Helper()
		s.store(func(c client.Client) error {
			var sec corev1.Secret
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "cloud-main-credentials"}, &sec); err != nil {
				return err
			}
			sec.Data["url"] = []byte(isp.URL)
			return c.Update(t.Context(), &sec)
		})
	}
	const accountPath = "/api/v1/accounts/default/cloud-main"
	read := func() account {
		t.Helper()
		var a account
		s.want(http.MethodGet, accountPath, nil, &a)
		return a
	}
	waitAccount := func(what string, ok func(a account) bool) account {
		t.Helper()
		var a account
		waitFor(t, what, func() error {
			if a = read(); !ok(a) {
				return fmt.Errorf("the account is %+v", a)
			}
			return nil
		})
		return a
	}

	m := s.start(env) // without people's sign-in, which makes the tokens
	b, err := os.ReadFile(s.file("tokens/admin"))
	if err != nil {
		t.Fatal(err)
	}
	s.secrets["the admin token"] = strings.TrimSpace(string(b))
	m.stop()
	m = run()
	s.want(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-main", "type": "hetzner-cloud", "paused": true,
		"credentials": map[string]string{"token": firstToken}, "inspection": map[string]any{"password": password},
	}, nil)
	m.stop()
	toFake()
	m = run()
	s.want(http.MethodPatch, accountPath, map[string]any{"paused": false}, nil)
	waitFor(t, "the account's hosts", func() error {
		if n := len(s.hosts()); n != len(cloud.Servers()) {
			return fmt.Errorf("there are %d, want %d", n, len(cloud.Servers()))
		}
		return nil
	})
	first := waitAccount("the account's key", func(a account) bool {
		return a.SSH != nil && a.SSH.PublicKey != "" && a.condition("Synced").Status == "True"
	})
	s.want(http.MethodPost, "/api/v1/osprofiles", map[string]string{"name": "web", "yaml": profile}, nil)
	webPath := "/api/v1/hosts/default/" + s.hosts()[fmt.Sprint(web)].Name
	login := map[string]any{"auth": "Password", "user": "admin", "password": loginPassword, "hostKey": "SHA256:" + strings.Repeat("A", 43)}
	s.want(http.MethodPatch, webPath, map[string]any{"description": description}, nil)
	s.want(http.MethodPut, webPath+"/login", login, nil)
	own := "Planted-Passphrase-4715"
	s.secrets["alice's password"] = own
	oneTime := strings.TrimSpace(s.must("", "user", "initial-password"))
	s.secrets["the first one-time password"] = oneTime
	signIn := func(oneTime, own string) *http.Client {
		t.Helper()
		alice := s.browser()
		s.signIn(alice, oneTime, "password-change")
		if code, body := s.do(alice, http.MethodPost, "/api/v1/auth/login/password-change", map[string]string{"newPassword": own}); code != http.StatusOK {
			t.Fatalf("a password of one's own: %d %s", code, body)
		}
		return alice
	}
	alice := signIn(oneTime, own)

	// Two operations are at the ISP when the machine goes, and the key with
	// it. One of them may run again.
	door.shut()
	s.act(web, "power-off")
	s.act(api, "reset")
	waitFor(t, "both operations at the ISP", func() error {
		door.mu.Lock()
		defer door.mu.Unlock()
		if len(door.waiting) != 2 {
			return fmt.Errorf("there are %v", door.waiting)
		}
		return nil
	})
	if err := m.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.wait()
	door.mu.Lock()
	open := door.open
	door.open = nil
	door.mu.Unlock()
	close(open)
	key, err := os.ReadFile(s.file("meshi.db.key"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(key)), "\n")
	s.secrets["the lost key"] = lines[len(lines)-1]
	if err := os.Remove(s.file("meshi.db.key")); err != nil {
		t.Fatal(err)
	}

	// meshi says what is wrong and what to do, and makes no other key.
	without := start(t, append([]string{"HOME=" + s.home}, env...), s.args(args...)...)
	s.logs = append(s.logs, without.log)
	if code, refused := without.wait(), without.log.String(); code != 1 || strings.Count(refused, "\n") != 1 || !regexp.MustCompile(`^meshi: .*the key file \S+/meshi\.db\.key is missing.*Only when no copy of the key is left: see 'meshi help database forget-key'\n$`).MatchString(refused) {
		t.Errorf("without its key meshi ends with the code %d and says %q", code, refused)
	}
	code, out, said := s.command("", "database", "forget-key")
	if code != 1 || out != "" || !strings.Contains(said, "account default/cloud-main: the credentials at the ISP, the SSH key that meshi made, the SSH password\n") ||
		!strings.Contains(said, "user alice: the password\n") || !strings.Contains(said, "nothing has changed. With --yes, ") {
		t.Errorf("without --yes: %d\n%s%s", code, out, said)
	}
	if _, err := os.Lstat(s.file("meshi.db.key")); err == nil {
		t.Error("there is a new key file without --yes")
	}
	out = s.must("", "database", "forget-key", "--yes")
	for _, want := range []string{"  host default/", "the password of its own login", "The new key ", "With an operation under way: "} {
		if !strings.Contains(out, want) {
			t.Errorf("forgetting the key does not say %q:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(s.must("", "database", "check"), "It is in order.\n") {
		t.Error("the database is not in order")
	}
	s.checkPrivate("after the key was forgotten")
	s.checkNoLeak("after the key was forgotten")

	// meshi runs, with everything but the secrets, and says what is missing.
	cloud.ResetRequests()
	m = run()
	missing := waitAccount("the word that the credentials are gone", func(a account) bool {
		return a.condition("Ready").Reason == "SecretNotFound" && a.SSH != nil && a.SSH.Message != ""
	})
	if c := missing.condition("Ready"); c.Status != "False" || !strings.Contains(c.Message, "the credentials secret default/cloud-main-credentials does not exist") {
		t.Errorf("the account's condition is %+v", c)
	}
	if missing.SSH.Message != "secret cloud-main-ssh is not there" {
		t.Errorf("the account's key: %+v", missing.SSH)
	}
	if n := len(s.hosts()); n != len(cloud.Servers()) {
		t.Errorf("there are %d hosts", n)
	}
	var h struct {
		Description string
		History     []struct{ Type string }
		Login       *struct{ User, HostKey string }
	}
	if s.want(http.MethodGet, webPath, nil, &h); h.Description != description || len(h.History) == 0 || h.Login == nil || h.Login.User != "admin" {
		t.Errorf("the host is %+v", h)
	}
	var p struct{ YAML string }
	if s.want(http.MethodGet, "/api/v1/osprofiles/default/web", nil, &p); p.YAML != profile {
		t.Errorf("the profile is %+v", p)
	}
	if o := s.waitOperation(web, "power-off", "Failed").LastOperation; !strings.Contains(o.Message, "the credentials secret default/cloud-main-credentials does not exist") {
		t.Errorf("the power-off ended with %q", o.Message)
	}
	if o := s.waitOperation(api, "reset", "Failed").LastOperation; !strings.HasPrefix(o.Message, "interrupted: meshi stopped") {
		t.Errorf("the reset ended with %q", o.Message)
	}
	if n := cloud.TotalRequests(); n != 0 {
		t.Errorf("the ISP got %d requests without credentials", n)
	}

	// alice's session and her password are gone, and an administrator at the
	// machine lets her in again. The shared token works as before.
	if code, _ := s.do(alice, http.MethodGet, "/api/v1/hosts", nil); code != http.StatusUnauthorized {
		t.Errorf("alice's session of before: %d", code)
	}
	if code, body := s.do(s.browser(), http.MethodPost, "/api/v1/auth/login/password", map[string]string{"username": "alice", "password": own}); code != http.StatusUnauthorized || !strings.Contains(body, "invalid_credentials") {
		t.Errorf("alice's password of before: %d %s", code, body)
	}
	if out := s.must("", "user", "list"); !regexp.MustCompile(`(?m)^alice +NoCredentials +\S.*admin\(\*\)`).MatchString(out) {
		t.Errorf("the users are\n%s", out)
	}
	s.refuses("there is no one-time password: alice has no password.*: meshi user reset-password alice --reason WHY", "user", "initial-password")
	oneTime = strings.TrimSpace(s.must("", "user", "reset-password", "alice", "--yes", "--reason=the key of the database is lost"))
	own = "Planted-Passphrase-4716"
	s.secrets["alice's second password"], s.secrets["the second one-time password"] = own, oneTime
	alice = signIn(oneTime, own)

	// She enters the new credentials, and all is as it was.
	cloud.SetToken(secondToken)
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPatch, accountPath, map[string]any{"credentials": map[string]string{"token": secondToken}}},
		{http.MethodPost, accountPath + "/ssh-key", nil},
		{http.MethodPatch, accountPath, map[string]any{"inspection": map[string]any{"password": password}}},
		{http.MethodPut, webPath + "/login", login},
	} {
		if code, body := s.do(alice, r.method, r.path, r.body); code < 200 || code > 299 {
			t.Fatalf("%s %s: %d %s", r.method, r.path, code, body)
		}
	}
	m.stop()
	if n := strings.Count(m.log.String(), "cloud-main-credentials does not exist"); n > 100 {
		t.Errorf("the log says %d times that the credentials are gone", n)
	}
	toFake()
	m = run()
	again := waitAccount("a sync with the new credentials", func(a account) bool {
		return a.condition("Ready").Status == "True" && a.condition("Synced").Status == "True" && a.SSH != nil && a.SSH.Message == ""
	})
	if again.SSH.PublicKey == "" || again.SSH.PublicKey == first.SSH.PublicKey {
		t.Error("the account has no new key")
	}
	s.act(web, "reboot")
	s.waitOperation(web, "reboot", "Succeeded")
	if code, _ := s.do(alice, http.MethodGet, "/api/v1/hosts", nil); code != http.StatusOK {
		t.Errorf("alice's session after another start: %d", code)
	}
	m.stop()
	s.store(func(c client.Client) error {
		var sec corev1.Secret
		name := v1alpha1.HostLoginSecretName(path.Base(webPath))
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: name}, &sec); err != nil {
			return err
		}
		if string(sec.Data[v1alpha1.SSHPassword]) != loginPassword {
			return errors.New("the host's login has another password")
		}
		return nil
	})

	// Later another key is lost, which has sealed no more than the one-time
	// password of a reset of alice's. Her own one goes on working.
	key, err = os.ReadFile(s.file("meshi.db.key"))
	if err != nil {
		t.Fatal(err)
	}
	keyFile := func(text string) {
		t.Helper()
		if err := os.WriteFile(s.file("meshi.db.key"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keyFile(strings.Repeat("A", 43) + "=\n" + string(key))
	s.store(func(c client.Client) error {
		var users authv1alpha1.MeshiUserList
		if err := c.List(t.Context(), &users); err != nil || len(users.Items) != 1 {
			return fmt.Errorf("the users are %v (%w)", users.Items, err)
		}
		item := secrets.ResetItem(users.Items[0].UID)
		return c.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: users.Items[0].Namespace, Name: secrets.KubernetesSecretName(item),
				Labels: map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}, Annotations: map[string]string{secrets.AnnotationSystemItem: item},
			},
			Data: map[string][]byte{"password": []byte("placeholder")},
		})
	})
	keyFile(string(key))
	if out := s.must("", "database", "forget-key", "--yes"); !strings.HasPrefix(out, "1 secret has been deleted") || !strings.Contains(out, "  user alice: a one-time password\n") {
		t.Errorf("forgetting the key of a one-time password says\n%s", out)
	}
	m = run()
	s.signIn(s.browser(), own, "done")
	m.stop()
	s.checkPrivate("at the end")
	s.checkNoLeak("at the end")
	if !slices.ContainsFunc(s.logs, func(l *lockedBuffer) bool {
		return strings.Contains(l.String(), `"event":"database.key.forgotten","outcome":"success"`)
	}) {
		t.Error("the audit log does not say that the key was forgotten")
	}
}

// TestKilledForgetKey: whenever a forget-key is killed, the database is the
// one of before, which the key opens when it turns up, or the one after it,
// which meshi opens with a key file or without one.
func TestKilledForgetKey(t *testing.T) {
	const n = 300
	s := newSite(t)
	s.secretsIn(n)
	file := s.file("meshi.db.key")
	key, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lose := func() {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	lose()
	s.killed(12, []string{"database", "forget-key", "--yes"}, func() {
		_, err := os.Lstat(file)
		made := err == nil
		code, out, errs := s.command("", "database", "check")
		was := regexp.MustCompile(`(?m)^Contents: .* (\d+) secrets?$`).FindStringSubmatch(out)
		switch {
		case was == nil:
			if code != 0 {
				t.Errorf("without a secret, the check says %d\n%s%s", code, out, errs)
			}
			// as the next start, which makes a key file when there is none
			s.store(func(client.Client) error { return nil })
		case was[1] != fmt.Sprint(n):
			t.Errorf("a part of the secrets is gone; the check says\n%s", out)
		case code != 1 || made || !strings.Contains(out, "is missing"):
			t.Errorf("the key file is there: %v; the check says %d\n%s%s", made, code, out, errs)
		}
		if err := os.WriteFile(file, key, 0o600); err != nil {
			t.Fatal(err)
		}
		if was == nil {
			s.secretsIn(n)
		}
		s.checkSecretsIn(n)
		lose()
		// Each copy has a name of its own, of one second.
		time.Sleep(1100 * time.Millisecond)
	})
}
