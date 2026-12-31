// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/authz"
	authconfig "github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/sshkey"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
)

// TestWaitSessions: sessions are at publicURL's host only, and the dev server asks
// meshi for that one, whatever leads there from outside.
func TestWaitSessions(t *testing.T) {
	meshi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sessions": %t}`, r.URL.Path == "/api/v1/auth/methods" && r.Host == "meshi.example.com")
	}))
	t.Cleanup(meshi.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := waitSessions(ctx, meshi.URL, "https://meshi.example.com", nil); err != nil {
		t.Error(err)
	}
}

func TestVersionLess(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"1.34.1", "1.35.0", true},
		{"1.35.0", "1.34.1", false},
		{"1.9.0", "1.10.0", true},
		{"1.34", "1.34.1", true},
		{"1.34.1", "1.34.1", false},
	} {
		if got := versionLess(tc.a, tc.b); got != tc.want {
			t.Errorf("versionLess(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

func TestEnvtestAssets(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("KUBEBUILDER_ASSETS", "")
	if _, err := envtestAssets(repo); err == nil || !strings.Contains(err.Error(), "make envtest") {
		t.Errorf("no binaries: %v", err)
	}
	for _, v := range []string{"1.9.0", "1.34.1", "1.10.2"} {
		dir := filepath.Join(repo, "bin", "k8s", v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "kube-apiserver"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got, err := envtestAssets(repo)
	if err != nil || got != filepath.Join(repo, "bin", "k8s", "1.34.1") {
		t.Errorf("the newest version: %s, %v", got, err)
	}
	t.Setenv("KUBEBUILDER_ASSETS", filepath.Join(repo, "bin", "k8s", "1.9.0"))
	if got, err := envtestAssets(repo); err != nil || got != filepath.Join(repo, "bin", "k8s", "1.9.0") {
		t.Errorf("KUBEBUILDER_ASSETS: %s, %v", got, err)
	}
	t.Setenv("KUBEBUILDER_ASSETS", repo)
	if _, err := envtestAssets(repo); err == nil || !strings.Contains(err.Error(), "has no kube-apiserver") {
		t.Errorf("KUBEBUILDER_ASSETS without binaries: %v", err)
	}
}

func TestRepoRoot(t *testing.T) {
	// The tests run in hack/devserver of the checkout.
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "crd", "bases")); err != nil {
		t.Errorf("%s is not the checkout: %v", root, err)
	}
	t.Chdir(t.TempDir())
	if _, err := repoRoot(); err == nil || !strings.Contains(err.Error(), "not in a checkout of meshi") {
		t.Errorf("outside the checkout: %v", err)
	}
}

func TestWriteTokens(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	const token = "devserver-test-admin-token-0123456789"
	if err := writeTokens(dir, token, ""); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "admin")); err != nil || string(b) != token+"\n" {
		t.Errorf("admin: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "viewer")); !os.IsNotExist(err) {
		t.Errorf("an empty viewer token must leave the role off: %v", err)
	}
}

func TestPortFree(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := portFree(l.Addr().String()); err == nil || !strings.Contains(err.Error(), "--port") {
		t.Errorf("a port in use: %v", err)
	}
}

func TestRunFlags(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"-h"}, &out, &errOut); code != 0 || !strings.Contains(errOut.String(), "-viewer-token") ||
		!strings.Contains(errOut.String(), "-auth-idle-timeout") || !strings.Contains(errOut.String(), "devserver totp") {
		t.Errorf("-h: %d %s", code, errOut.String())
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--token="}, "--token is empty"},
		{[]string{"extra"}, "unexpected arguments"},
		{[]string{"--store=postgres"}, `--store "postgres": use sqlite or kubernetes`},
		{[]string{"--auth=oidc"}, `--auth "oidc": use token, all or none`},
		{[]string{"--public-url=http://localhost:5173"}, "--public-url needs --auth=all"},
		{[]string{"--auth-idle-timeout=30s"}, "--auth-idle-timeout needs --auth=all"},
		{[]string{"--terminals"}, "--terminals needs --auth=all"},
		{[]string{"--auth=all", "--auth-idle-timeout=-1s"}, "--auth-idle-timeout -1s is negative"},
		{[]string{"--proxy-user-header=X-Forwarded-User"}, "need --auth=none"},
		{[]string{"--auth=all", "--trusted-proxies=127.0.0.1/32"}, "need --auth=none"},
		{[]string{"--auth=all", "--no-meshi"}, "--no-meshi runs no meshi"},
		{[]string{"--auth=all", "--address=192.0.2.10"}, "needs --public-url"},
	} {
		errOut.Reset()
		if code := run(tc.args, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("%v: %d %s, want %q", tc.args, code, errOut.String(), tc.want)
		}
	}
	if cfg, code := parseFlags(nil, &errOut); code != -1 || cfg.store != storeSQLite {
		t.Errorf("without flags: %d, store %q", code, cfg.store)
	}
	// The token is not checked in auth mode none.
	if cfg, code := parseFlags([]string{"--auth=none", "--token="}, &errOut); code != -1 || cfg.auth != authNone {
		t.Errorf("--auth=none without a token: %d %s", code, errOut.String())
	}
	// People sign in without one.
	if _, code := parseFlags([]string{"--auth=all", "--token="}, &errOut); code != -1 {
		t.Errorf("--auth=all without a token: %d %s", code, errOut.String())
	}
}

func TestCheck(t *testing.T) {
	var errOut bytes.Buffer
	for _, tc := range []struct {
		args            []string
		publicURL       string
		trustedProxies  string
		proxyUserHeader string
	}{
		{args: nil},
		{args: []string{"--auth=all", "--port=18081"}, publicURL: "http://127.0.0.1:18081"},
		{args: []string{"--auth=all", "--address=0.0.0.0"}, publicURL: "http://127.0.0.1:8080"},
		{args: []string{"--auth=all", "--address=::1"}, publicURL: "http://[::1]:8080"},
		{args: []string{"--auth=all", "--address=localhost"}, publicURL: "http://localhost:8080"},
		{args: []string{"--auth=all", "--public-url=http://localhost:5173/"}, publicURL: "http://localhost:5173"},
		{args: []string{"--auth=none"}},
		{args: []string{"--auth=none", "--proxy-user-header=X-Forwarded-User"}, proxyUserHeader: "X-Forwarded-User", trustedProxies: "127.0.0.1/32,::1/128"},
		{args: []string{"--auth=none", "--proxy-user-header=X-User", "--trusted-proxies=10.0.0.0/8"}, proxyUserHeader: "X-User", trustedProxies: "10.0.0.0/8"},
	} {
		cfg, code := parseFlags(tc.args, &errOut)
		if code != -1 || cfg.publicURL != tc.publicURL || cfg.trustedProxies != tc.trustedProxies || cfg.proxyUserHeader != tc.proxyUserHeader {
			t.Errorf("%v: code %d, publicURL %q, proxies %q, header %q", tc.args, code, cfg.publicURL, cfg.trustedProxies, cfg.proxyUserHeader)
		}
	}
	if got := splitList(" 10.0.0.0/8, ,::1/128,"); !slices.Equal(got, []string{"10.0.0.0/8", "::1/128"}) {
		t.Errorf("splitList: %q", got)
	}
	if cfg, code := parseFlags([]string{"--multi-namespace"}, &errOut); code != -1 || !cfg.multiNamespace {
		t.Errorf("--multi-namespace: code %d, multiNamespace %v", code, cfg.multiNamespace)
	}
}

func TestOtherLoopback(t *testing.T) {
	for publicURL, want := range map[string]string{
		"http://127.0.0.1:8080":     "localhost",
		"http://[::1]:8080":         "localhost",
		"http://localhost:5173":     "127.0.0.1",
		"https://meshi.example.com": "localhost",
	} {
		if got := otherLoopback(publicURL); got != want {
			t.Errorf("%s: %s, want %s", publicURL, got, want)
		}
	}
}

// TestDevUsers: the local users have DNS-label names, passwords the
// default policy takes, and fixed TOTP seeds (the Playwright tests have
// them: a change here is a change there).
func TestDevUsers(t *testing.T) {
	seen := map[string]bool{}
	policy := password.DefaultPolicy()
	for _, u := range devUsers() {
		if seen[u.name] {
			t.Errorf("user %s twice", u.name)
		}
		seen[u.name] = true
		if msgs := validation.IsDNS1123Label(u.name); len(msgs) > 0 {
			t.Errorf("user %s: %v", u.name, msgs)
		}
		if v := policy.Check(u.password, password.User{Username: u.name, DisplayName: u.displayName}); len(v) > 0 {
			t.Errorf("the password of %s breaks the policy: %+v", u.name, v)
		}
		switch seed := u.seedText(); {
		case u.temporary && seed != "":
			t.Errorf("%s has a temporary password and a TOTP seed", u.name)
		case !u.temporary:
			if _, err := totp.DecodeSeed(seed); err != nil {
				t.Errorf("the seed of %s: %v", u.name, err)
			}
		}
	}
	for _, name := range []string{"alice", "bob", "olivia", "alice-chromium", "locked-firefox", "new-webkit"} {
		if !seen[name] {
			t.Errorf("no user %s", name)
		}
	}
	for name, want := range map[string]string{
		"alice":          "LB5ITC66BIUHMIA4QH4LWXRI5OPAVO4O",
		"alice-chromium": "VMSDXZQTE7XY6ICCMH6GITKWEP62VVEP",
	} {
		if u, _ := findDevUser(name); u.seedText() != want {
			t.Errorf("the TOTP seed of %s changed: %s", name, u.seedText())
		}
	}
	if _, ok := findDevUser("carol"); ok {
		t.Error("carol is a local user")
	}
}

// TestDevBindings: the bindings name only the dev server's users, and
// give olivia a role in one namespace each.
func TestDevBindings(t *testing.T) {
	roles := map[string][]string{}
	for _, b := range devBindings() {
		if b.Namespace != systemNamespace {
			t.Errorf("binding %s in %s", b.Name, b.Namespace)
		}
		for _, s := range b.Spec.Subjects {
			if _, ok := findDevUser(s.Name); !ok || s.Kind != authv1alpha1.SubjectUser {
				t.Errorf("binding %s names %s %s", b.Name, s.Kind, s.Name)
			}
			roles[s.Name] = append(roles[s.Name], b.Spec.Role+"("+strings.Join(b.Spec.Namespaces, ",")+")")
		}
	}
	for name, want := range map[string][]string{
		"alice":           {"user-admin(*)", "admin(*)"},
		"alice-webkit":    {"user-admin(*)", "admin(*)"},
		"bob":             {"viewer(*)"},
		"olivia":          {"operator(default)", "viewer(team-b)"},
		"locked-chromium": {"viewer(*)"},
		"new-firefox":     {"viewer(*)"},
	} {
		if !slices.Equal(roles[name], want) {
			t.Errorf("%s: %v, want %v", name, roles[name], want)
		}
	}
}

// TestAuthYAML: meshi takes the dev server's auth.yaml; its providers
// call back to publicURL; and its own bindings give no user-admin, so
// that meshi makes the bootstrap user.
func TestAuthYAML(t *testing.T) {
	const publicURL = "http://127.0.0.1:18081"
	idps, err := startIDPs(publicURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeIDPs(idps) })
	path, err := writeAuthYAML(t.TempDir(), publicURL, idps, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	c, err := authconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	f := c.File
	if f.Terminal.Enabled {
		t.Error("terminals are on, and nobody asked for them")
	}
	if f.PublicURL != publicURL || !f.Local.Enabled || f.Local.Bootstrap.Username != bootstrapUser ||
		f.Sessions.MaxPerUser != maxSessionsPerUser || f.Throttle.FailuresPerAddress != failuresPerAddress || !c.MFARequired() {
		t.Errorf("auth.yaml: %+v", f)
	}
	var ids []string
	for _, p := range c.Providers {
		ids = append(ids, p.ID)
		if p.RedirectURL != publicURL+"/auth/callback/"+p.ID {
			t.Errorf("provider %s calls back to %s", p.ID, p.RedirectURL)
		}
	}
	if !slices.Equal(ids, []string{"google", "corp", "keycloak", "gitlab", "github"}) {
		t.Errorf("providers %v", ids)
	}
	for _, p := range idps {
		if u, err := url.Parse(p.url); err != nil || u.Hostname() != "localhost" {
			t.Errorf("provider %s at %s, not on localhost", p.id, p.url)
		}
	}
	now := time.Now()
	if authz.NewSnapshot(c.Bindings(), c.ProviderRules()).AnyBindingGives(authz.AccessManage, now) {
		t.Error("a binding of auth.yaml gives access.manage: meshi would make no bootstrap user")
	}
	bindings := c.Bindings()
	for _, b := range devBindings() {
		bindings = append(bindings, authz.BindingFromObject(b))
	}
	if !authz.NewSnapshot(bindings, c.ProviderRules()).AnyBindingGives(authz.AccessManage, now) {
		t.Error("no binding of the dev server gives access.manage")
	}

	// Through Vite, meshi is at localhost and the fakes at 127.0.0.1.
	vite, err := startIDPs("http://localhost:5173")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeIDPs(vite) })
	if u, _ := url.Parse(vite[0].url); u.Hostname() != "127.0.0.1" {
		t.Errorf("with meshi at localhost, a fake is at %s", vite[0].url)
	}
}

func TestPrintTOTP(t *testing.T) {
	at := time.Unix(1_765_000_005, 0) // 15 s into a step
	var out, errOut bytes.Buffer
	if code := printTOTP([]string{"alice"}, at, &out, &errOut); code != 0 {
		t.Fatalf("alice: %d %s", code, errOut.String())
	}
	if want := totp.CodeAt(totpSeed("alice"), totp.StepAt(at)); strings.TrimSpace(out.String()) != want {
		t.Errorf("alice's code %q, want %s", out.String(), want)
	}
	if !strings.Contains(errOut.String(), "valid for another 15s") {
		t.Errorf("stderr: %s", errOut.String())
	}
	out.Reset()
	if code := printTOTP([]string{totp.EncodeSeed(totpSeed("bob"))}, at, &out, &errOut); code != 0 ||
		strings.TrimSpace(out.String()) != totp.CodeAt(totpSeed("bob"), totp.StepAt(at)) {
		t.Errorf("a seed: %d %q", code, out.String())
	}
	for _, args := range [][]string{nil, {"new-chromium"}, {"no-such-user"}, {"a", "b"}} {
		out.Reset()
		errOut.Reset()
		if code := printTOTP(args, at, &out, &errOut); code != 2 || out.Len() != 0 {
			t.Errorf("%v: %d %q %s", args, code, out.String(), errOut.String())
		}
	}
	// Through run, as `go run ./hack/devserver totp alice`.
	out.Reset()
	if code := run([]string{"totp", "alice"}, &out, &errOut); code != 0 || len(strings.TrimSpace(out.String())) != totp.Digits {
		t.Errorf("run totp: %d %q", code, out.String())
	}
}

func TestPrepareAuth(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	ctx := context.Background()
	idps := []*fakeIDP{{id: "corp", clientSecret: "corp-client-secret-value"}}
	if err := prepareAuth(ctx, c, idps, "http://127.0.0.1:3"); err != nil {
		t.Fatal(err)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: systemNamespace, Name: "dev-idp-corp"}, &sec); err != nil ||
		sec.StringData[clientSecretKey] != "corp-client-secret-value" {
		t.Errorf("the client secret: %v %v", sec.StringData, err)
	}
	var acct v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: teamNamespace, Name: teamAccount}, &acct); err != nil ||
		acct.Spec.CredentialsRef.Name != teamAccount+"-credentials" {
		t.Errorf("team-b's account: %+v %v", acct.Spec, err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: teamNamespace, Name: teamAccount + "-credentials"}, &sec); err != nil ||
		sec.StringData["token"] != TeamCloudToken || sec.StringData["url"] != "http://127.0.0.1:3" {
		t.Errorf("team-b's secret: %v %v", sec.StringData, err)
	}
}

func TestPrintBanner(t *testing.T) {
	var b bytes.Buffer
	kube, db := &store{kubeconfig: "/k"}, &store{database: "/d/meshi.db"}
	cfg, _ := parseFlags(nil, &b)
	sshd := startTestSSH(t)
	printBanner(&b, "http://127.0.0.1:8080", cfg, kube, "http://r", "http://c", "http://q", "http://n", "http://s", "/tmp/x", "/tmp/x/audit.log", sshd, nil)
	if s := b.String(); !strings.Contains(s, "admin token   "+cfg.token) || !strings.Contains(s, "audit log     /tmp/x/audit.log") ||
		!strings.Contains(s, "OS profiles   http://s ") || !strings.Contains(s, "kubectl --kubeconfig /k get macct,mhost,mdisks,mosp\n") ||
		strings.Contains(s, "Sign-in sessions") || !strings.HasSuffix(s, "Ctrl-C stops the dev server and removes /tmp/x.\n") {
		t.Errorf("token mode:\n%s", s)
	}
	// How to log in to the servers that take logins, and what to compare.
	for _, want := range []string{
		"old-web-01    root, port 22, password Juniper-harvest-2026\n                host key " + sshd.at["192.0.2.41:22"].HostKeyFingerprint() + "\n",
		"old-git-01    admin, port 2222, password Walnut-compass-2026\n                host key " + sshd.at["192.0.2.42:2222"].HostKeyFingerprint() + "\n",
		"port 22 is its Git service, with a host key of its own: " + sshd.at["192.0.2.42:22"].HostKeyFingerprint() + "\n",
		"private key   " + sshd.keyFile + "\n",
		"shop-web-01   has the account's key: Inspect gets in\n",
		"The server rack-spare-01 of rescue-demo restarts when meshi tells its ISP to",
		"for a control plane, is\nthe file\n\n  " + sshd.talosFile + "\n",
		"The server rack-spare-02 of rescue-demo does the same, but does not shut down",
		"The UI asks what Available is to mean in rescue-demo",
		"  curl -u dev-robot-login:dev-robot-password -d type=hw http://q/reset/2345721\n",
		"  curl -H 'Authorization: Bearer dev-new-servers-token' -d '{\"name\":\"app-01\"}' http://n/servers\n",
		"shop-db-01    refuses the account's key; root, port 22, password Cobalt-orchard-2026\n                host key " + sshd.at["192.0.2.52:22"].HostKeyFingerprint() + "\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the banner has no %q:\n%s", want, b.String())
		}
	}
	b.Reset()
	printBanner(&b, "http://127.0.0.1:8080", cfg, db, "http://r", "http://c", "http://q", "http://n", "http://s", "/tmp/x", "/tmp/x/audit.log", sshd, nil)
	if s := b.String(); !strings.Contains(s, "database      /d/meshi.db ") || strings.Contains(s, "kubeconfig") ||
		!strings.Contains(s, "curl -s -H 'Authorization: Bearer "+cfg.token+"' http://127.0.0.1:8080/api/v1/hosts ") {
		t.Errorf("token mode on a database:\n%s", s)
	}
	b.Reset()
	cfg, _ = parseFlags([]string{"--auth=none", "--proxy-user-header=X-Forwarded-User"}, &b)
	printBanner(&b, "http://127.0.0.1:8080", cfg, db, "http://r", "http://c", "http://q", "http://n", "http://s", "/tmp/x", "stderr", sshd, func(w io.Writer) { fmt.Fprintln(w, "EXTRA") })
	if s := b.String(); strings.Contains(s, "admin token") || !strings.Contains(s, "curl -s http://127.0.0.1:8080/api/v1/hosts ") || !strings.Contains(s, "auth mode     none") ||
		!strings.Contains(s, "the header X-Forwarded-User of a request from 127.0.0.1/32,::1/128") || !strings.Contains(s, "EXTRA\n\nCtrl-C") {
		t.Errorf("auth mode none:\n%s", s)
	}
	b.Reset()
	printStackBanner(&b, kube, "http://r", "http://c", "http://s", "/tmp/x")
	if s := b.String(); !strings.Contains(s, "OS profiles   http://s ") ||
		!strings.Contains(s, "go run ./cmd/meshi --kubeconfig /k --auth-mode none --ump-storage http://s\n") || !strings.HasSuffix(s, "removes /tmp/x.\n") {
		t.Errorf("--no-meshi:\n%s", s)
	}
	b.Reset()
	printStackBanner(&b, db, "http://r", "http://c", "http://s", "/tmp/x")
	if s := b.String(); !strings.Contains(s, "database      /d/meshi.db\n") ||
		!strings.Contains(s, "go run ./cmd/meshi --database sqlite:/d/meshi.db --auth-mode none --ump-storage http://s\n") {
		t.Errorf("--no-meshi on a database:\n%s", s)
	}
}

func TestSeed(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	ctx := context.Background()
	if err := seed(ctx, c, "http://127.0.0.1:1", "http://127.0.0.1:2", "http://127.0.0.1:3", "http://127.0.0.1:4"); err != nil {
		t.Fatal(err)
	}
	var robot v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: robotAccount}, &robot); err != nil {
		t.Fatal(err)
	}
	if robot.Spec.Type != v1alpha1.ProviderHetznerRobot || robot.Spec.SyncInterval.Duration != syncInterval || robot.Spec.CredentialsRef.Name != "robot-demo-credentials" {
		t.Errorf("robot account: %+v", robot.Spec)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: "cloud-demo-credentials"}, &sec); err != nil {
		t.Fatal(err)
	}
	if sec.StringData["token"] != CloudToken || sec.StringData["url"] != "http://127.0.0.1:2" {
		t.Errorf("cloud secret: %v", sec.StringData)
	}
	// The key of this one is one meshi made, and goes to the ISP.
	var cloud v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cloudAccount}, &cloud); err != nil {
		t.Fatal(err)
	}
	in := cloud.Spec.Inspection
	if in == nil || !in.RegisterKey || in.SSHKeyRef == nil || in.User != "root" || in.Port != 22 || v1alpha1.AcquisitionEnabled(&cloud) || robot.Spec.Inspection != nil {
		t.Fatalf("inspection of cloud-demo %+v, of robot-demo %+v", in, robot.Spec.Inspection)
	}
	if _, info, err := sshkey.Load(ctx, c, &cloud); err != nil || !info.Generated {
		t.Errorf("the key of cloud-demo: %+v, %v", info, err)
	}
	// The hosts of this one wait for a login of their own.
	var existing v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: existingAccount}, &existing); err != nil {
		t.Fatal(err)
	}
	if !v1alpha1.AcquisitionEnabled(&existing) || existing.Spec.Inspection != nil {
		t.Errorf("existing-demo: acquisition %+v, inspection %+v", existing.Spec.Acquisition, existing.Spec.Inspection)
	}
	if v1alpha1.AcquisitionEnabled(&robot) {
		t.Error("the acquisition of robot-demo is on: nobody answers there")
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: "existing-demo-credentials"}, &sec); err != nil || sec.StringData["url"] != "http://127.0.0.1:3" {
		t.Errorf("the secret of existing-demo: %v %v", sec.StringData, err)
	}
	// The server of this one takes the account's key, and its host waits for nobody.
	var spare v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: rescueAccount}, &spare); err != nil {
		t.Fatal(err)
	}
	if in := spare.Spec.Inspection; in == nil || !in.RegisterKey || in.Auto || v1alpha1.AcquisitionEnabled(&spare) {
		t.Errorf("rescue-demo: acquisition %+v, inspection %+v", spare.Spec.Acquisition, in)
	}
	// Whoever tries its moves is not held up by the queue of its Robot soon.
	spare.Status.Hosts = 2
	if moves, _ := v1alpha1.MovesAnHour(&spare, spare.Spec.SyncInterval.Duration); moves < 7 {
		t.Errorf("rescue-demo: %d moves an hour", moves)
	}
	// It is the one account that the UI asks about.
	var all v1alpha1.MeshiAccountList
	if err := c.List(ctx, &all); err != nil || len(all.Items) != 4 {
		t.Fatalf("%d accounts, %v", len(all.Items), err)
	}
	for _, a := range all.Items {
		if open := a.Spec.Acquisition == nil || a.Spec.Acquisition.Rescue == nil; open != (a.Name == rescueAccount) || v1alpha1.RescueRequired(&a) {
			t.Errorf("%s: acquisition %+v", a.Name, a.Spec.Acquisition)
		}
	}
	signer, info, err := sshkey.Load(ctx, c, &spare)
	if err != nil || !info.Generated {
		t.Fatalf("the key of rescue-demo: %+v, %v", info, err)
	}
	if pub, err := accountKey(ctx, c, rescueAccount); err != nil || !bytes.Equal(pub.Marshal(), signer.PublicKey().Marshal()) {
		t.Errorf("accountKey answers another key, %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: "rescue-demo-credentials"}, &sec); err != nil || sec.StringData["url"] != "http://127.0.0.1:4" {
		t.Errorf("the secret of rescue-demo: %v %v", sec.StringData, err)
	}
}

// TestSeedHold: the host the first sync brings is left alone; a sync that
// does not bring it, and a meshi that stops, end the wait.
func TestSeedHold(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	seeded := make(chan error, 1)
	go func() { seeded <- seedHold(ctx, c, nil) }()
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "robot-demo-2345608"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: robotAccount}, ServerID: "2345608"},
	}
	if err := c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	if err := <-seeded; err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), h); err != nil {
		t.Fatal(err)
	}
	if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldInUse || hold.By != "dev-server" || hold.At == nil || hold.Note == "" {
		t.Errorf("hold %+v", hold)
	}

	c = fake.NewClientBuilder().WithScheme(scheme).Build()
	stopped := make(chan error, 1)
	stopped <- errors.New("no port")
	if err := seedHold(ctx, c, stopped); err == nil || !strings.Contains(err.Error(), "meshi stopped: no port") {
		t.Errorf("a meshi that stopped: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := seedHold(cancelled, c, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

// TestSeedInstall: the host the first sync brings is held for an install
// whose entry succeeded, so that its disks do not count as half-written;
// a meshi that stops ends the wait.
func TestSeedInstall(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "robot-demo-2345607"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: robotAccount}, ServerID: "2345607"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.MeshiHost{}).WithObjects(h).Build()
	if err := seedInstall(ctx, c, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), h); err != nil {
		t.Fatal(err)
	}
	if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldInstall || hold.OperationID != seededInstallID || hold.By != "dev-server" || hold.At == nil {
		t.Errorf("hold %+v", hold)
	}
	in := v1alpha1.LatestInstall(h)
	if len(h.Status.Installs) != 1 || in.State != v1alpha1.InstallSucceeded || in.OperationID != seededInstallID ||
		in.Hostname != seededHostname || in.FinishedAt == nil || in.StartedAt == nil || !in.StartedAt.Before(in.FinishedAt) {
		t.Errorf("installs %+v", h.Status.Installs)
	}
	if v1alpha1.HalfWritten(h) || !v1alpha1.RunsInstalledSystem(h) {
		t.Errorf("half-written %v, runs the installed system %v", v1alpha1.HalfWritten(h), v1alpha1.RunsInstalledSystem(h))
	}
	if !strings.Contains(seededHostname, ".") || strings.HasPrefix(seededHostname, "fsn-arm-01") {
		t.Errorf("the host name %s is not one the host page offers to point the reverse DNS to", seededHostname)
	}

	stopped := make(chan error, 1)
	stopped <- errors.New("no port")
	if err := seedInstall(ctx, fake.NewClientBuilder().WithScheme(scheme).Build(), stopped); err == nil || !strings.Contains(err.Error(), "meshi stopped: no port") {
		t.Errorf("a meshi that stopped: %v", err)
	}
}

// TestSeedDisks: the four hosts have what a recorded look found, in the
// host's status and in the MeshiHostDisks that belongs to it.
func TestSeedDisks(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.MeshiHost{}, &v1alpha1.MeshiHostDisks{})
	words := map[string]v1alpha1.DisksWord{
		"robot-demo-2345602": v1alpha1.DisksHasData, "robot-demo-2345604": v1alpha1.DisksHasData,
		"robot-demo-2345605": v1alpha1.DisksOldSystem, "robot-demo-2345610": v1alpha1.DisksBlank,
	}
	for name := range words {
		b.WithObjects(&v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID("uid-" + name)}})
	}
	c := b.Build()
	if err := seedDisks(ctx, c, nil); err != nil {
		t.Fatal(err)
	}
	for name, word := range words {
		key := types.NamespacedName{Namespace: namespace, Name: name}
		var h v1alpha1.MeshiHost
		if err := c.Get(ctx, key, &h); err != nil {
			t.Fatal(err)
		}
		if h.Status.Disks == nil || h.Status.Disks.Word != word || h.Status.Disks.At == nil {
			t.Errorf("%s: status.disks %+v, want %s", name, h.Status.Disks, word)
		}
		var d v1alpha1.MeshiHostDisks
		if err := c.Get(ctx, key, &d); err != nil {
			t.Fatal(err)
		}
		if s, ok := hostdisks.Decode(d.Status.Survey); !ok || hostdisks.Word(s.Word()) != word || !metav1.IsControlledBy(&d, &h) {
			t.Errorf("%s: meshihostdisks %+v", name, d)
		}
	}

	stopped := make(chan error, 1)
	stopped <- errors.New("no port")
	if err := seedDisks(ctx, fake.NewClientBuilder().WithScheme(scheme).Build(), stopped); err == nil || !strings.Contains(err.Error(), "meshi stopped: no port") {
		t.Errorf("a meshi that stopped: %v", err)
	}
}

func TestCollectOrphans(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	owner := func(uid types.UID) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiAccount", Name: "a", UID: uid}}
	}
	host := func(uid types.UID) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: "h", UID: uid}}
	}
	live := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "live", UID: "live-uid"}}
	objs := []client.Object{
		live,
		&v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "kept", UID: "h1", OwnerReferences: owner("live-uid")}},
		&v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "orphan", UID: "h2", OwnerReferences: owner("gone-uid")}},
		&v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "unowned", UID: "h3"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "orphan-credentials", UID: "s1", OwnerReferences: owner("gone-uid")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "other-owner", UID: "s2", OwnerReferences: []metav1.OwnerReference{
			{APIVersion: "v1", Kind: "ConfigMap", Name: "x", UID: "cm"},
		}}},
		// what belongs to a host: its login and what is on its disks
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "kept-login", UID: "s3", OwnerReferences: host("h1")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "deleted-login", UID: "s4", OwnerReferences: host("gone-host")}},
		&v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "kept", UID: "d1", OwnerReferences: host("h1")}},
		&v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "deleted", UID: "d2", OwnerReferences: host("gone-host")}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	ctx := context.Background()
	if err := collectOnce(ctx, c, logr.Discard()); err != nil {
		t.Fatal(err)
	}
	exists := func(o client.Object, name string) bool {
		err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, o)
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		return err == nil
	}
	for name, want := range map[string]bool{"kept": true, "orphan": false, "unowned": true} {
		if got := exists(&v1alpha1.MeshiHost{}, name); got != want {
			t.Errorf("host %s exists: %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]bool{"orphan-credentials": false, "other-owner": true, "kept-login": true, "deleted-login": false} {
		if got := exists(&corev1.Secret{}, name); got != want {
			t.Errorf("secret %s exists: %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]bool{"kept": true, "deleted": false} {
		if got := exists(&v1alpha1.MeshiHostDisks{}, name); got != want {
			t.Errorf("meshihostdisks %s exists: %v, want %v", name, got, want)
		}
	}
}

// syncBuffer is a bytes.Buffer for several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// browser is an HTTP client with cookies that follows no redirects, as
// the UI's requests are.
type browser struct {
	t    *testing.T
	base string
	c    *http.Client
	// token is a shared token that every request carries; "": none.
	token string
	// page is the page value of the last answer that gave one.
	page string
}

func newBrowser(t *testing.T, base string) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, base: base, c: &http.Client{
		// Hashing ten recovery codes takes over 10 seconds with the race
		// detector on a busy machine.
		Jar: jar, Timeout: 2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// do sends a request, with the CSRF header unless it is a GET, and
// returns the status, the Location and the body.
func (b *browser) do(method, target string, body any) (int, string, string) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			b.t.Fatal(err)
		}
		rd = bytes.NewReader(data)
	}
	if !strings.HasPrefix(target, "http") {
		target = b.base + target
	}
	req, err := http.NewRequest(method, target, rd)
	if err != nil {
		b.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set(apiserver.CSRFHeader, "1")
	}
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	if b.page != "" && strings.HasPrefix(target, b.base) {
		req.Header.Set(httpauth.PageHeader, b.page)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	if page := resp.Header.Get(httpauth.PageHeader); page != "" {
		b.page = page
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Location"), string(data)
}

// step posts one step of a local sign-in and checks that next comes.
func (b *browser) step(path string, body any, next string) string {
	b.t.Helper()
	code, _, out := b.do(http.MethodPost, path, body)
	if code != http.StatusOK || !strings.Contains(out, `"next":"`+next+`"`) {
		b.t.Fatalf("POST %s: %d %s, want next %s", path, code, out, next)
	}
	return out
}

// sessionInfo is what the tests read of GET /api/v1/session.
type sessionInfo struct {
	Principal struct {
		Name string `json:"name"`
	} `json:"principal"`
	Session *struct {
		LastActivityAt time.Time `json:"lastActivityAt"`
		IdleExpiresAt  time.Time `json:"idleExpiresAt"`
	} `json:"session"`
	Roles []struct {
		Role string `json:"role"`
	} `json:"roles"`
}

// session is GET /api/v1/session: the principal, its session and its
// roles.
func (b *browser) session() sessionInfo {
	b.t.Helper()
	code, _, body := b.do(http.MethodGet, "/api/v1/session", nil)
	var s sessionInfo
	if code != http.StatusOK || json.Unmarshal([]byte(body), &s) != nil || s.Session == nil {
		b.t.Fatalf("/api/v1/session %d: %s", code, body)
	}
	return s
}

// roles are the roles of the session.
func (s sessionInfo) roles() []string {
	var out []string
	for _, r := range s.Roles {
		out = append(out, r.Role)
	}
	slices.Sort(out)
	return out
}

// providerSignIn signs person in at the fake p and returns where meshi
// sends the browser after the callback.
func (b *browser) providerSignIn(ctx context.Context, p *fakeIDP, person string) string {
	b.t.Helper()
	code, loc, body := b.do(http.MethodGet, "/auth/login/"+p.id, nil)
	if code != http.StatusFound || !strings.HasPrefix(loc, p.url+"/") {
		b.t.Fatalf("starting the sign-in at %s: %d %s %s", p.id, code, loc, body)
	}
	cb, err := p.authorize(ctx, loc, person)
	if err != nil {
		b.t.Fatalf("%s at the fake %s: %v", person, p.id, err)
	}
	if !strings.HasPrefix(cb.String(), b.base+"/auth/callback/"+p.id+"?") {
		b.t.Fatalf("the fake %s sends the browser to %s", p.id, cb.Redacted())
	}
	code, loc, body = b.do(http.MethodGet, cb.String(), nil)
	if code != http.StatusFound {
		b.t.Fatalf("the callback of %s: %d %s", p.id, code, body)
	}
	return loc
}

// TestServeNoMeshi: with --no-meshi the demo accounts are in a database
// that a meshi of one's own can open.
func TestServeNoMeshi(t *testing.T) {
	var stdout, stderr syncBuffer
	cfg, code := parseFlags([]string{"--no-meshi"}, &stderr)
	if code != -1 {
		t.Fatalf("flags: %d %s", code, stderr.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, &stdout, &stderr) }()
	var database string
	waitFor(t, "the banner", time.Minute, func() error {
		_, after, ok := strings.Cut(stdout.String(), "--database ")
		if !ok || !strings.Contains(after, "Ctrl-C") {
			return fmt.Errorf("the output is %q, and on stderr %q", stdout.String(), stderr.String())
		}
		database, _, _ = strings.Cut(after, " ")
		return nil
	})
	opts := manager.DefaultOptions()
	opts.Database, opts.APIBindAddress = database, "127.0.0.1:0"
	db, err := manager.OpenDatabase(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(db.Config(), client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	var accounts v1alpha1.MeshiAccountList
	if err := c.List(ctx, &accounts); err != nil || len(accounts.Items) != 6 {
		t.Errorf("%d demo accounts (%v)", len(accounts.Items), err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("the dev server stopped with %v", err)
	}
	if _, err := os.Stat(strings.TrimPrefix(database, "sqlite:")); !os.IsNotExist(err) {
		t.Errorf("the database is still there: %v", err)
	}
}

// devserver is a dev server that runs for a test.
type devserver struct {
	*running
	cfg            config
	stdout, stderr *syncBuffer
}

// startDevserver runs the dev server on the store that MESHI_TEST_STORE
// selects and on a free port, with these flags too, until the test ends.
func startDevserver(t *testing.T, flags ...string) *devserver {
	t.Helper()
	if testing.Short() {
		t.Skip("starts a store and meshi")
	}
	selected, err := testenv.Selected()
	if err != nil {
		t.Fatal(err)
	}
	if selected == testenv.Postgres {
		t.Skip("the dev server runs on SQLite and on Kubernetes only")
	}
	on := storeSQLite
	if selected == testenv.Kubernetes {
		on = storeKubernetes
		repo, err := repoRoot()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := envtestAssets(repo); err != nil {
			t.Skipf("no envtest binaries: %v", err)
		}
	}
	_, port, err := net.SplitHostPort(testport.Addr(t))
	if err != nil {
		t.Fatal(err)
	}

	d := &devserver{stdout: &syncBuffer{}, stderr: &syncBuffer{}}
	cfg, code := parseFlags(append([]string{"--store", on, "--port", port}, flags...), d.stderr)
	if code != -1 {
		t.Fatalf("flags: %d %s", code, d.stderr.String())
	}
	d.cfg = cfg
	started := make(chan *running, 1)
	cfg.ready, cfg.again = func(r *running) { started <- r }, true
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, d.stdout, d.stderr) }()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the dev server's log:\n%s", d.stderr.String())
		}
	})
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the dev server stopped with %v", err)
			}
		case <-time.After(time.Minute):
			t.Error("the dev server did not stop within a minute")
		}
	})
	select {
	case d.running = <-started:
	case err := <-done:
		done <- nil
		t.Fatalf("the dev server stopped: %v\n%s", err, d.stderr.String())
	case <-time.After(4 * time.Minute):
		t.Fatalf("the dev server did not start within 4 minutes:\n%s", d.stderr.String())
	}
	return d
}

// TestServeAuthAll runs the dev server with --auth=all and signs in with
// each kind of method: a local user with the code of its TOTP seed, a first
// sign-in of a user with a temporary password, the bootstrap user, GitHub
// and Keycloak people, a person without a binding, an operator in one
// namespace, and the shared token. No password, seed, code, token or cookie
// is in meshi's log or audit log.
func TestServeAuthAll(t *testing.T) {
	ctx := t.Context()
	d := startDevserver(t, "--auth=all", "--auth-idle-timeout=45s")
	r, cfg := d.running, d.cfg
	if r.publicURL != r.base || r.boot == nil || r.boot.password == "" {
		t.Fatalf("publicURL %s, meshi at %s, bootstrap %v", r.publicURL, r.base, r.boot != nil)
	}
	banner := d.stdout.String()
	for _, want := range []string{"one-time password " + r.boot.password, "alice            " + alicePassword, "keycloak", "github"} {
		if !strings.Contains(banner, want) {
			t.Errorf("the banner has no %q:\n%s", want, banner)
		}
	}
	waitFor(t, "the host that is left alone", time.Minute, func() error {
		var h v1alpha1.MeshiHost
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: heldHost}, &h); err != nil {
			return err
		}
		if h.Status.Phase != v1alpha1.HostHeld || h.Status.Provider.ServerName != "nbg-backup-01" {
			return fmt.Errorf("%s is %s", h.Status.Provider.ServerName, h.Status.Phase)
		}
		return nil
	})
	// The recorded install stays as the host controller reconciles the host.
	waitFor(t, "the host with an install", time.Minute, func() error {
		var h v1alpha1.MeshiHost
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: installedHost}, &h); err != nil {
			return err
		}
		if h.Status.Phase != v1alpha1.HostHeld || h.Status.Provider.ServerName != "fsn-arm-01" || len(h.Status.Installs) != 1 || v1alpha1.HalfWritten(&h) {
			return fmt.Errorf("%s is %s with installs %+v", h.Status.Provider.ServerName, h.Status.Phase, h.Status.Installs)
		}
		return nil
	})
	waitFor(t, "the key of cloud-demo at the fake project", time.Minute, func() error {
		var acct v1alpha1.MeshiAccount
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cloudAccount}, &acct); err != nil {
			return err
		}
		if st := acct.Status.SSH; st == nil || st.AtISP == nil || !strings.HasPrefix(st.AtISP.Name, "meshi-default-cloud-demo-") || len(acct.Status.KeysAtISP) != 1 {
			return fmt.Errorf("status.ssh %+v, keysAtISP %v", st, acct.Status.KeysAtISP)
		}
		return nil
	})
	idp := map[string]*fakeIDP{}
	for _, p := range r.idps {
		idp[p.id] = p
	}
	secretValues := []string{r.boot.password, cfg.token, cfg.viewerToken, alicePassword, temporaryPassword, oliviaPassword}
	ctx2 := context.Background()

	// alice: the password, then the code of her seed.
	alice := newBrowser(t, r.base)
	alice.step("/api/v1/auth/login/password", map[string]string{"username": "alice", "password": alicePassword}, "mfa")
	code1 := totp.CodeAt(totpSeed("alice"), totp.StepAt(time.Now()))
	secretValues = append(secretValues, code1, totp.EncodeSeed(totpSeed("alice")))
	alice.step("/api/v1/auth/login/mfa", map[string]string{"code": code1}, "done")
	s := alice.session()
	if s.Principal.Name != "user:alice" || !slices.Equal(s.roles(), []string{"admin", "user-admin"}) {
		t.Errorf("alice's session: %s %v", s.Principal.Name, s.roles())
	}
	// The idle limit of --auth-idle-timeout.
	if d := s.Session.IdleExpiresAt.Sub(s.Session.LastActivityAt); d != 45*time.Second {
		t.Errorf("the idle limit is %s, want 45s", d)
	}
	if code, _, body := alice.do(http.MethodGet, "/api/v1/users", nil); code != http.StatusOK || !strings.Contains(body, `"name":"new-webkit"`) {
		t.Errorf("alice lists the users: %d %s", code, body)
	}

	// new-chromium's first sign-in: TOTP, the recovery codes, a new
	// password.
	nb := newBrowser(t, r.base)
	nb.step("/api/v1/auth/login/password", map[string]string{"username": "new-chromium", "password": temporaryPassword}, "mfa-enrollment")
	code, _, body := nb.do(http.MethodPost, "/api/v1/auth/login/mfa-enrollment", map[string]string{})
	var enrol struct {
		Secret string `json:"secret"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &enrol) != nil || enrol.Secret == "" {
		t.Fatalf("starting the TOTP enrolment: %d", code)
	}
	seed, err := totp.DecodeSeed(enrol.Secret)
	if err != nil {
		t.Fatal(err)
	}
	newCode := totp.CodeAt(seed, totp.StepAt(time.Now()))
	secretValues = append(secretValues, enrol.Secret, newCode)
	out := nb.step("/api/v1/auth/login/mfa-enrollment/confirm", map[string]string{"code": newCode}, "password-change")
	if !strings.Contains(out, `"recoveryCodes":[`) {
		t.Errorf("no recovery codes after the enrolment")
	}
	const chosen = "Chosen-passphrase-4711"
	secretValues = append(secretValues, chosen)
	nb.step("/api/v1/auth/login/password-change", map[string]string{"newPassword": chosen}, "done")
	if s := nb.session(); s.Principal.Name != "user:new-chromium" || !slices.Equal(s.roles(), []string{"viewer"}) {
		t.Errorf("new-chromium's session: %s %v", s.Principal.Name, s.roles())
	}

	// The bootstrap user's one-time password works.
	bb := newBrowser(t, r.base)
	bb.step("/api/v1/auth/login/password", map[string]string{"username": bootstrapUser, "password": r.boot.password}, "mfa-enrollment")

	// olivia: operator in default, viewer in team-b, nothing elsewhere.
	ob := newBrowser(t, r.base)
	ob.step("/api/v1/auth/login/password", map[string]string{"username": "olivia", "password": oliviaPassword}, "mfa")
	ob.step("/api/v1/auth/login/mfa", map[string]string{"code": totp.CodeAt(totpSeed("olivia"), totp.StepAt(time.Now()))}, "done")
	waitFor(t, "team-b's hosts", time.Minute, func() error {
		code, _, body := ob.do(http.MethodGet, "/api/v1/hosts?namespace="+teamNamespace, nil)
		if code != http.StatusOK || !strings.Contains(body, "team-b-app-1") {
			return fmt.Errorf("%d %s", code, body)
		}
		return nil
	})
	if code, _, body := ob.do(http.MethodGet, "/api/v1/users", nil); code != http.StatusForbidden {
		t.Errorf("olivia lists the users: %d %s", code, body)
	}

	// GitHub: alice is in the team meshi-admins.
	gh := newBrowser(t, r.base)
	if loc := gh.providerSignIn(ctx2, idp["github"], "alice"); strings.Contains(loc, "signin_error") {
		t.Fatalf("the GitHub sign-in of alice ends at %s", loc)
	}
	if s := gh.session(); s.Principal.Name != "user:github-alice" || !slices.Equal(s.roles(), []string{"admin"}) {
		t.Errorf("alice's GitHub session: %s %v", s.Principal.Name, s.roles())
	}
	// Keycloak, with the iss parameter: bob is in /meshi-viewers.
	kc := newBrowser(t, r.base)
	if loc := kc.providerSignIn(ctx2, idp["keycloak"], "bob"); strings.Contains(loc, "signin_error") {
		t.Fatalf("the Keycloak sign-in of bob ends at %s", loc)
	}
	if s := kc.session(); s.Principal.Name != "user:keycloak-bob" || !slices.Equal(s.roles(), []string{"viewer"}) {
		t.Errorf("bob's Keycloak session: %s %v", s.Principal.Name, s.roles())
	}
	// carol passes Google's domain but no binding names her; dave is
	// outside the domain.
	for person, want := range map[string]string{"carol": "signin_error=no_access", "dave": "signin_error=restricted"} {
		if loc := newBrowser(t, r.base).providerSignIn(ctx2, idp["google"], person); !strings.Contains(loc, want) {
			t.Errorf("the Google sign-in of %s ends at %s, want %s", person, loc, want)
		}
	}

	// The shared token works as without sessions.
	req, _ := http.NewRequest(http.MethodGet, r.base+"/api/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.token)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("the shared token: %v %v", resp, err)
	} else {
		_ = resp.Body.Close()
	}

	// Nothing secret in meshi's log or audit log, the page values neither.
	secretValues = append(secretValues, alice.page, nb.page, ob.page)
	auditLog, err := os.ReadFile(r.auditLog)
	if err != nil || !strings.Contains(string(auditLog), "auth.login.success") {
		t.Errorf("the audit log %s: %v", r.auditLog, err)
	}
	for _, p := range r.idps {
		secretValues = append(append(secretValues, p.clientSecret), p.issued()...)
	}
	logs := d.stderr.String()
	for _, v := range secretValues {
		if v != "" && (strings.Contains(logs, v) || strings.Contains(string(auditLog), v)) {
			t.Errorf("a secret value (%d bytes) is in the logs", len(v))
		}
	}
}

// waitFor calls f until it succeeds or timeout passes.
func waitFor(t *testing.T, what string, timeout time.Duration, f func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := f()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
