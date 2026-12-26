// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
)

// fakeSource is a ConfigSource the test sets.
type fakeSource struct {
	cur  *config.Config
	subs []func(*config.Config)
}

func (f *fakeSource) Subscribe(fn func(*config.Config)) {
	f.subs = append(f.subs, fn)
	fn(f.cur)
}

func (f *fakeSource) set(c *config.Config) {
	f.cur = c
	for _, fn := range f.subs {
		fn(c)
	}
}

func parseConfig(t *testing.T, body string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\n" + body))
	if err != nil {
		t.Fatalf("auth.yaml: %v", err)
	}
	return c
}

// TestConfigGate: until sessions are on, the gate hands auth.yaml on
// without publicURL, its host added to allowedHosts, and wakes the
// activator; once open, it hands the file on as it is.
func TestConfigGate(t *testing.T) {
	src := &fakeSource{cur: config.Default()}
	g := newConfigGate(src, 0)
	var got []*config.Config
	g.Subscribe(func(c *config.Config) { got = append(got, c) })
	if len(got) != 1 || got[0].SessionsEnabled() || g.wanted() || g.isOpen() {
		t.Fatalf("at start: %d configurations, wanted %v, open %v", len(got), g.wanted(), g.isOpen())
	}
	select {
	case <-g.wake:
		t.Fatal("woken without publicURL")
	default:
	}

	withURL := parseConfig(t, "publicURL: https://meshi.example.com:8443\nallowedHosts: [meshi.internal]\n")
	src.set(withURL)
	view := got[len(got)-1]
	if view.SessionsEnabled() || view.File.PublicURL != "" {
		t.Errorf("publicURL handed on before sessions are on: %q", view.File.PublicURL)
	}
	if !slices.Equal(view.File.AllowedHosts, []string{"meshi.internal", "meshi.example.com"}) {
		t.Errorf("allowed hosts %v, want those of auth.yaml and publicURL's host", view.File.AllowedHosts)
	}
	if withURL.File.PublicURL != "https://meshi.example.com:8443" || len(withURL.File.AllowedHosts) != 1 {
		t.Errorf("the watcher's configuration was changed: %+v", withURL.File)
	}
	if !g.wanted() || g.publicURL() != "https://meshi.example.com:8443" {
		t.Errorf("wanted %v, publicURL %q", g.wanted(), g.publicURL())
	}
	select {
	case <-g.wake:
	default:
		t.Error("publicURL did not wake the activator")
	}

	g.open()
	if last := got[len(got)-1]; last != withURL || !g.isOpen() || g.wanted() {
		t.Errorf("after open: %+v, open %v, wanted %v", last.File, g.isOpen(), g.wanted())
	}
	n := len(got)
	g.open()
	if len(got) != n {
		t.Error("opening twice handed the configuration on again")
	}
	without := parseConfig(t, "")
	src.set(without)
	if got[len(got)-1] != without {
		t.Error("a configuration without publicURL is not handed on as it is")
	}
	select {
	case <-g.wake:
		t.Error("woken while open")
	default:
	}
}

// TestConfigGateIdle: the dev server's idle limit replaces auth.yaml's,
// below its range too, before and after sessions are on, and the
// watcher's configuration stays as it was.
func TestConfigGateIdle(t *testing.T) {
	withURL := parseConfig(t, "publicURL: http://127.0.0.1:8080\nsessions: {idleTimeout: 5m}\n")
	src := &fakeSource{cur: withURL}
	g := newConfigGate(src, 20*time.Second)
	var got *config.Config
	g.Subscribe(func(c *config.Config) { got = c })
	if d := got.File.Sessions.IdleTimeout.Duration; d != 20*time.Second {
		t.Errorf("idle timeout while off: %s", d)
	}
	g.open()
	if d := got.File.Sessions.IdleTimeout.Duration; d != 20*time.Second || got.File.PublicURL != "http://127.0.0.1:8080" {
		t.Errorf("once on: idle timeout %s, publicURL %q", d, got.File.PublicURL)
	}
	src.set(parseConfig(t, "publicURL: http://127.0.0.1:8080\n"))
	if d := got.File.Sessions.IdleTimeout.Duration; d != 20*time.Second {
		t.Errorf("after a change of auth.yaml: %s", d)
	}
	if d := withURL.File.Sessions.IdleTimeout.Duration; d != 5*time.Minute {
		t.Errorf("the watcher's configuration was changed: %s", d)
	}
	noURL := parseConfig(t, "sessions: {idleTimeout: 5m}\n")
	plain := newConfigGate(&fakeSource{cur: noURL}, 0)
	plain.Subscribe(func(c *config.Config) { got = c })
	if got != noURL {
		t.Error("without the dev server's idle limit, auth.yaml is not handed on as it is")
	}
}

// TestRoutesWhileOff: while sessions are off, only the sign-in methods
// and the caller's own principal answer; the rest answers 404 and reads
// nothing.
func TestRoutesWhileOff(t *testing.T) {
	a := &authStack{gate: newConfigGate(&fakeSource{cur: config.Default()}, 0)}
	served := 0
	h := a.whileOn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		w.WriteHeader(http.StatusNoContent)
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/users", nil))
	var body struct {
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || rr.Code != http.StatusNotFound || body.Error.Code != "not_found" ||
		!strings.Contains(body.Error.Message, "sign-in sessions are off") || served != 0 {
		t.Errorf("while off: %d %s (%v), served %d", rr.Code, rr.Body.String(), err, served)
	}
	a.gate.open()
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/users", nil))
	if rr.Code != http.StatusNoContent || served != 1 {
		t.Errorf("while on: %d, served %d", rr.Code, served)
	}

	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/api/v1/auth/methods", true},
		{http.MethodGet, "/api/v1/session", true},
		{http.MethodPost, "/api/v1/session/password", false},
		{http.MethodPost, "/api/v1/auth/login/token", false},
		{http.MethodGet, "/auth/login/{provider}", false},
		{http.MethodGet, "/api/v1/users", false},
	} {
		if got := servedWhileOff(apiserver.Route{Method: tc.method, Path: tc.path}); got != tc.want {
			t.Errorf("%s %s: served while off %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

// TestReadTeams: a GitHub sign-in reads the teams when a binding names a
// team ("org/team") of its provider, or of any provider.
func TestReadTeams(t *testing.T) {
	a := &authStack{authorizer: authz.NewBindingAuthorizer("meshi", nil)}
	if a.readTeams("gh") {
		t.Error("no binding names a team")
	}
	group := func(provider, name string) authz.Binding {
		return authz.Binding{Name: name, Role: authz.RoleViewer, Namespaces: []string{"*"}, Source: authz.SourceConfiguration,
			Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectGroup, Provider: provider, Name: name}}}
	}
	a.authorizer.SetConfiguration([]authz.Binding{group("gh", "acme"), group("corp", "acme/ops")}, nil)
	if a.readTeams("gh") {
		t.Error("an organization and another provider's team read the teams")
	}
	a.authorizer.SetConfiguration([]authz.Binding{group("gh", "acme/ops")}, nil)
	if !a.readTeams("gh") || a.readTeams("other") {
		t.Error("a team of the provider")
	}
	a.authorizer.SetConfiguration([]authz.Binding{group("", "acme/ops")}, nil)
	if !a.readTeams("gh") {
		t.Error("a team of any provider")
	}
}

// syncBuffer is a buffer the manager's goroutines write to.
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

// authMeshi is meshi with --auth-config, running against a store.
type authMeshi struct {
	t      *testing.T
	api    string
	health string
	cache  *systemCache
	logs   *syncBuffer
	audit  *syncBuffer
	config string
}

const (
	authAdminToken  = "manager-auth-admin-token-0123456789ab"
	authSystemNS    = "meshi-system"
	authConfigFresh = 100 * time.Millisecond
)

// startAuthMeshi writes auth.yaml (body after kind; {{publicURL}}
// stands for meshi's address) and runs meshi with it until the test
// ends; edit changes opts first.
func startAuthMeshi(t *testing.T, cfg *rest.Config, body string, edit func(*Options)) *authMeshi {
	t.Helper()
	tokens := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokens, "admin"), []byte(authAdminToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	apiAddr := testport.Addr(t)
	m := &authMeshi{
		t: t, api: "http://" + apiAddr, health: "http://" + testport.Addr(t),
		logs: &syncBuffer{}, audit: &syncBuffer{}, config: filepath.Join(t.TempDir(), "auth.yaml"),
	}
	m.writeConfig(body)
	opts := DefaultOptions()
	opts.APIBindAddress = apiAddr
	opts.HealthProbeBindAddress = strings.TrimPrefix(m.health, "http://")
	opts.MetricsBindAddress = "0"
	opts.TokensDir = tokens
	opts.AuthConfig = m.config
	opts.SystemNamespace = authSystemNS
	opts.UmpStorage = noStorage
	opts.Logger = ctrlzap.New(ctrlzap.WriteTo(m.logs))
	opts.AuditLog = m.audit
	opts.skipNameValidation = true
	opts.authConfigInterval = authConfigFresh
	opts.passwordHash = password.Options{Argon2: &password.Argon2Params{Memory: 8, Time: 1, Threads: 1}}
	if edit != nil {
		edit(&opts)
	}

	ctx, cancel := context.WithCancel(context.Background())
	mgr, err := New(ctx, cfg, opts)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	sc, ok := mgr.GetCache().(*systemCache)
	if !ok {
		cancel()
		t.Fatalf("the manager's cache is a %T, not the system namespace's", mgr.GetCache())
	}
	m.cache = sc
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the manager stopped with %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("the manager did not stop within 30s")
		}
		if t.Failed() {
			t.Logf("meshi's log:\n%s", m.logs.String())
		}
	})
	waitFor(t, "readiness", time.Minute, func() error {
		code, body, err := get(m.health+"/readyz", "")
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("/readyz %d: %s", code, body)
		}
		return nil
	})
	return m
}

// writeConfig writes auth.yaml.
func (m *authMeshi) writeConfig(body string) {
	m.t.Helper()
	body = strings.ReplaceAll(body, "{{publicURL}}", m.api)
	data := "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\n" + body
	tmp := m.config + ".tmp"
	if err := os.WriteFile(tmp, []byte(data), 0o600); err != nil {
		m.t.Fatal(err)
	}
	if err := os.Rename(tmp, m.config); err != nil {
		m.t.Fatal(err)
	}
}

// methods is GET /api/v1/auth/methods.
func (m *authMeshi) methods() (sessions bool, err error) {
	code, body, err := get(m.api+"/api/v1/auth/methods", "")
	if err != nil {
		return false, err
	}
	if code != http.StatusOK {
		return false, fmt.Errorf("/api/v1/auth/methods %d: %s", code, body)
	}
	var out struct{ Sessions, Tokens bool }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return false, err
	}
	if !out.Tokens && !out.Sessions {
		return false, fmt.Errorf("neither sessions nor tokens: %s", body)
	}
	return out.Sessions, nil
}

// waitSessions waits until sign-in sessions are on.
func (m *authMeshi) waitSessions() {
	m.t.Helper()
	waitFor(m.t, "sign-in sessions on", time.Minute, func() error {
		on, err := m.methods()
		if err != nil {
			return err
		}
		if !on {
			return fmt.Errorf("sessions are off")
		}
		return nil
	})
}

// checkTokenWorks checks the shared token against /api/v1/info.
func (m *authMeshi) checkTokenWorks() {
	m.t.Helper()
	code, body, err := get(m.api+"/api/v1/info", authAdminToken)
	if err != nil || code != http.StatusOK || !strings.Contains(body, `"role":"admin"`) {
		m.t.Errorf("info with the shared token: %d %s %v", code, body, err)
	}
}

// browser is an HTTP client with cookies that follows no redirects.
type browser struct {
	t *testing.T
	m *authMeshi
	c *http.Client
	// page is the value of the page beside the cookies.
	page string
}

func (m *authMeshi) browser() *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		m.t.Fatal(err)
	}
	return &browser{t: m.t, m: m, c: &http.Client{
		Jar:           jar,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// do sends a request (with the CSRF header unless it is a GET) and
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
		target = b.m.api + target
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
	if b.page != "" {
		req.Header.Set(httpauth.PageHeader, b.page)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	if v := resp.Header.Get(httpauth.PageHeader); v != "" {
		b.page = v
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Location"), string(data)
}

// cookies are the values of the browser's cookies for meshi, and of its page.
func (b *browser) cookies() []string {
	var out []string
	u, _ := http.NewRequest(http.MethodGet, b.m.api, nil)
	for _, c := range b.c.Jar.Cookies(u.URL) {
		out = append(out, c.Value)
	}
	if b.page != "" {
		out = append(out, b.page)
	}
	return out
}

// principal is GET /api/v1/session: the principal's name and its roles.
func (b *browser) principal() (string, []string) {
	b.t.Helper()
	code, _, body := b.do(http.MethodGet, "/api/v1/session", nil)
	if code != http.StatusOK {
		b.t.Fatalf("/api/v1/session %d: %s", code, body)
	}
	var s struct {
		Principal struct{ Name string }
		Session   *struct{}
		Roles     []struct{ Role string }
	}
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		b.t.Fatal(err)
	}
	if s.Session == nil {
		b.t.Fatalf("no session: %s", body)
	}
	var roles []string
	for _, r := range s.Roles {
		roles = append(roles, r.Role)
	}
	return s.Principal.Name, roles
}

// countIn is the number of objects of list in meshi's namespace.
func countIn(t *testing.T, c client.Client, list client.ObjectList) int {
	t.Helper()
	if err := c.List(context.Background(), list, client.InNamespace(authSystemNS)); err != nil {
		t.Fatal(err)
	}
	return meta.LenList(list)
}

// TestAuthWithoutPublicURL: with --auth-config but no publicURL, meshi
// serves the shared tokens as without it, watches no auth kind and
// creates nothing; publicURL written later turns sign-in sessions on
// without a restart.
func TestAuthWithoutPublicURL(t *testing.T) {
	cfg, c := startEnv(t)
	createNamespace(t, c, authSystemNS)
	m := startAuthMeshi(t, cfg, "", nil)

	m.checkTokenWorks()
	if on, err := m.methods(); err != nil || on {
		t.Errorf("sign-in methods: sessions %v, %v", on, err)
	}
	if code, body, _ := get(m.api+"/api/v1/sessions", authAdminToken); code != http.StatusNotFound || !strings.Contains(body, "sign-in sessions are off") {
		t.Errorf("sessions while sessions are off: %d %s", code, body)
	}
	b := m.browser()
	if code, _, body := b.do(http.MethodPost, "/api/v1/auth/login/token", map[string]string{"token": authAdminToken}); code != http.StatusNotFound {
		t.Errorf("a token sign-in while sessions are off: %d %s", code, body)
	}
	if len(b.cookies()) != 0 {
		t.Error("a cookie was set while sessions are off")
	}
	// Give the activator time to do what it should not.
	time.Sleep(5 * authConfigFresh)
	if n := countIn(t, c, &corev1.SecretList{}); n != 0 {
		t.Errorf("%d Secrets in meshi's namespace, want none", n)
	}
	if n := countIn(t, c, &authv1alpha1.MeshiUserList{}); n != 0 {
		t.Errorf("%d users, want none", n)
	}
	if n := countIn(t, c, &authv1alpha1.MeshiSessionList{}); n != 0 {
		t.Errorf("%d sessions, want none", n)
	}
	if kinds := m.cache.usedKinds(); len(kinds) != 0 {
		t.Errorf("meshi watches %v without publicURL", kinds)
	}
	if !strings.Contains(m.audit.String(), `"event":"audit.started"`) {
		t.Errorf("the audit log has no audit.started:\n%s", m.audit.String())
	}

	// publicURL at runtime.
	m.writeConfig("publicURL: {{publicURL}}\nlocal:\n  enabled: true\n  bootstrap: {username: admin}\n  mfa: {required: false}\n")
	m.waitSessions()
	m.checkTokenWorks()
	waitFor(t, "the bootstrap user", time.Minute, func() error {
		var s corev1.Secret
		return c.Get(context.Background(), client.ObjectKey{Namespace: authSystemNS, Name: secrets.KubernetesSecretName(secrets.ItemBootstrap)}, &s)
	})
	var ring corev1.Secret
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: authSystemNS, Name: secrets.KubernetesSecretName(secrets.ItemKeyring)}, &ring); err != nil {
		t.Errorf("the keyring: %v", err)
	}
	kinds := m.cache.usedKinds()
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"MeshiRoleBinding", "MeshiSession", "MeshiUser"}) {
		t.Errorf("watched kinds %v, want the three sign-in kinds", kinds)
	}
	if code, _, body := b.do(http.MethodPost, "/api/v1/auth/login/token", map[string]string{"token": authAdminToken}); code != http.StatusOK {
		t.Fatalf("a token sign-in: %d %s", code, body)
	}
	if name, roles := b.principal(); name != "token:admin" || !slices.Contains(roles, "admin") {
		t.Errorf("the token's session: %s %v", name, roles)
	}
	if !strings.Contains(m.logs.String(), "sign-in sessions are on") {
		t.Error("the log does not say that sign-in sessions are on")
	}
}

// TestAuthWithoutCRDs: publicURL without the auth CRDs keeps meshi up
// with shared tokens, logs an ERROR that names the fix, and turns
// sessions on once the CRDs are installed.
func TestAuthWithoutCRDs(t *testing.T) {
	testenv.KubernetesOnly(t, "the database has the CRDs of its meshi, always")
	infra, err := filepath.Glob(filepath.Join("..", "..", "config", "crd", "bases", "infrastructure.*.yaml"))
	if err != nil || len(infra) == 0 {
		t.Fatalf("the infrastructure CRDs: %v", err)
	}
	authCRDs, err := filepath.Glob(filepath.Join("..", "..", "config", "crd", "bases", "auth.*.yaml"))
	if err != nil || len(authCRDs) != 3 {
		t.Fatalf("the auth CRDs: %v %v", authCRDs, err)
	}
	cfg, c := startEnvCRDs(t, infra...)
	createNamespace(t, c, authSystemNS)
	m := startAuthMeshi(t, cfg, "publicURL: {{publicURL}}\nlocal: {enabled: true, mfa: {required: false}}\n", func(o *Options) {
		o.authRetry = 300 * time.Millisecond
	})

	m.checkTokenWorks()
	if on, err := m.methods(); err != nil || on {
		t.Errorf("sign-in methods without the CRDs: sessions %v, %v", on, err)
	}
	logs := m.logs.String()
	for _, want := range []string{`"level":"error"`, "sign-in sessions stay off", "crds.install", "missing: MeshiUser, MeshiRoleBinding, MeshiSession"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log has no %q", want)
		}
	}
	if n := countIn(t, c, &corev1.SecretList{}); n != 0 {
		t.Errorf("%d Secrets in meshi's namespace, want none", n)
	}

	if _, err := envtest.InstallCRDs(cfg, envtest.CRDInstallOptions{Paths: authCRDs, ErrorIfPathMissing: true}); err != nil {
		t.Fatal(err)
	}
	m.waitSessions()
	m.checkTokenWorks()
	b := m.browser()
	if code, _, body := b.do(http.MethodPost, "/api/v1/auth/login/token", map[string]string{"token": authAdminToken}); code != http.StatusOK {
		t.Fatalf("a token sign-in: %d %s", code, body)
	}
	if n := countIn(t, c, &authv1alpha1.MeshiSessionList{}); n != 1 {
		t.Errorf("%d sessions, want 1", n)
	}
}

// TestAuthSignIn signs in through the binary's manager with a shared
// token, the bootstrap local user and an OIDC provider; the users, role
// bindings and sessions come from meshi's namespace only, which is not
// one of --watch-namespaces.
func TestAuthSignIn(t *testing.T) {
	cfg, c := startEnv(t)
	ctx := context.Background()
	createNamespace(t, c, authSystemNS)
	createNamespace(t, c, "team-a")

	corp := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), TokenPrefix: "MESHI-LEAK-corp-"})
	if err := c.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: authSystemNS, Name: "corp-oidc"},
		StringData: map[string]string{"clientSecret": corp.ClientSecret()},
	}); err != nil {
		t.Fatal(err)
	}
	m := startAuthMeshi(t, cfg, fmt.Sprintf(`publicURL: {{publicURL}}
local:
  enabled: true
  bootstrap: {username: admin}
  mfa: {required: false}
identityProviders:
  - id: corp
    displayName: Example Corp
    oidc: {issuer: %q, restrictedByProvider: true}
    clientID: %s
    clientSecretRef: {name: corp-oidc, key: clientSecret}
roleBindings:
  - name: corp-admins
    role: admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-admins}]
`, corp.Issuer(), corp.ClientID()), func(o *Options) {
		o.WatchNamespaces = []string{"team-a"}
	})
	m.waitSessions()
	var secretValues []string
	defer func() {
		// No secret value is in meshi's log or audit log.
		secretValues = append(secretValues, corp.IssuedSecrets()...)
		logs, auditLog := m.logs.String(), m.audit.String()
		for _, v := range append(secretValues, authAdminToken, corp.ClientSecret(), "MESHI-LEAK") {
			if v != "" && (strings.Contains(logs, v) || strings.Contains(auditLog, v)) {
				t.Errorf("a secret value (%d bytes) is in the logs", len(v))
			}
		}
	}()

	// A user outside meshi's namespace is never seen.
	if err := c.Create(ctx, &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "stray"},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
	}); err != nil {
		t.Fatal(err)
	}

	// The shared token, typed into the sign-in page.
	tb := m.browser()
	if code, _, body := tb.do(http.MethodPost, "/api/v1/auth/login/token", map[string]string{"token": authAdminToken}); code != http.StatusOK {
		t.Fatalf("a token sign-in: %d %s", code, body)
	}
	secretValues = append(secretValues, tb.cookies()...)
	if name, roles := tb.principal(); name != "token:admin" || !slices.Contains(roles, "admin") {
		t.Errorf("the token's session: %s %v", name, roles)
	}

	// The bootstrap user: its one-time password, then a new one.
	var boot corev1.Secret
	waitFor(t, "the bootstrap user's Secret", time.Minute, func() error {
		return c.Get(ctx, client.ObjectKey{Namespace: authSystemNS, Name: secrets.KubernetesSecretName(secrets.ItemBootstrap)}, &boot)
	})
	temp := string(boot.Data[local.KeyPassword])
	newPassword := "Envtest-Bootstrap-Passphrase-4821"
	secretValues = append(secretValues, temp, newPassword)
	if string(boot.Data[local.KeyUsername]) != "admin" || temp == "" {
		t.Fatalf("the bootstrap Secret has the keys %v", slices.Sorted(maps.Keys(boot.Data)))
	}
	lb := m.browser()
	code, _, body := lb.do(http.MethodPost, "/api/v1/auth/login/password", map[string]string{"username": "admin", "password": temp})
	if code != http.StatusOK || !strings.Contains(body, `"next":"password-change"`) {
		t.Fatalf("the bootstrap sign-in: %d %s", code, body)
	}
	code, _, body = lb.do(http.MethodPost, "/api/v1/auth/login/password-change", map[string]string{"newPassword": newPassword})
	if code != http.StatusOK || !strings.Contains(body, `"next":"done"`) {
		t.Fatalf("the bootstrap password change: %d %s", code, body)
	}
	secretValues = append(secretValues, lb.cookies()...)
	if name, roles := lb.principal(); name != "user:admin" || !slices.Contains(roles, "user-admin") {
		t.Errorf("the bootstrap user's session: %s %v", name, roles)
	}

	// An OIDC sign-in: alice is in meshi-admins.
	ab := m.browser()
	code, loc, body := ab.do(http.MethodGet, "/auth/login/corp", nil)
	if code != http.StatusFound {
		t.Fatalf("starting the provider sign-in: %d %s", code, body)
	}
	cb, err := corp.Authorize(ctx, loc, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if code, _, body := ab.do(http.MethodGet, cb.String(), nil); code != http.StatusFound {
		t.Fatalf("the provider's callback: %d %s", code, body)
	}
	secretValues = append(secretValues, ab.cookies()...)
	name, roles := ab.principal()
	if !strings.HasPrefix(name, "user:") || !slices.Contains(roles, "admin") {
		t.Errorf("alice's session: %s %v", name, roles)
	}
	aliceUser := strings.TrimPrefix(name, "user:")

	// The administration endpoints, from the cache of meshi's namespace.
	code, _, body = lb.do(http.MethodGet, "/api/v1/users", nil)
	if code != http.StatusOK || !strings.Contains(body, `"name":"admin"`) || !strings.Contains(body, `"name":"`+aliceUser+`"`) || strings.Contains(body, "stray") {
		t.Errorf("the users: %d %s", code, body)
	}
	if n := countIn(t, c, &authv1alpha1.MeshiSessionList{}); n != 3 {
		t.Errorf("%d sessions, want 3", n)
	}
	// The access summary of the bootstrap user (alice's roles come from
	// a group, which counts at a sign-in only).
	waitFor(t, "the bootstrap user's access summary", time.Minute, func() error {
		var u authv1alpha1.MeshiUser
		if err := c.Get(ctx, client.ObjectKey{Namespace: authSystemNS, Name: "admin"}, &u); err != nil {
			return err
		}
		if !strings.Contains(u.Status.Access, "user-admin(*)") {
			return fmt.Errorf("access %q", u.Status.Access)
		}
		return nil
	})

	// A MeshiRoleBinding made with kubectl gives bob (meshi-viewers) his
	// role through the authorizer's informer.
	if err := c.Create(ctx, &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: authSystemNS, Name: "corp-viewers"},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role: "viewer", Namespaces: []string{"team-a"},
			Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectGroup, Provider: "corp", Name: "meshi-viewers"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bob's role from the MeshiRoleBinding", time.Minute, func() error {
		bb := m.browser()
		code, loc, body := bb.do(http.MethodGet, "/auth/login/corp", nil)
		if code != http.StatusFound {
			return fmt.Errorf("starting the provider sign-in: %d %s", code, body)
		}
		cb, err := corp.Authorize(ctx, loc, "bob")
		if err != nil {
			return err
		}
		if code, _, body := bb.do(http.MethodGet, cb.String(), nil); code != http.StatusFound {
			return fmt.Errorf("the provider's callback: %d %s", code, body)
		}
		secretValues = append(secretValues, bb.cookies()...)
		code, _, body = bb.do(http.MethodGet, "/api/v1/hosts?namespace=team-a", nil)
		if code != http.StatusOK {
			return fmt.Errorf("bob's hosts: %d %s", code, body)
		}
		return nil
	})
	m.checkTokenWorks()
}

// TestConfigLoaded: in auth mode none meshi is not ready before it has read
// auth.yaml.
func TestConfigLoaded(t *testing.T) {
	w := config.NewWatcher(filepath.Join(t.TempDir(), "auth.yaml"), config.WatcherOptions{})
	check := configLoaded(w)
	if check(nil) == nil {
		t.Error("ready before auth.yaml was read")
	}
	w.Reload(t.Context())
	if err := check(nil); err != nil {
		t.Errorf("not ready after auth.yaml was read: %v", err)
	}
}

// TestAuthModeNone: auth mode none takes trustedProxies from
// --auth-config and the person's name from --proxy-user-header into the
// audit log; it mounts no sign-in route and watches no auth kind.
func TestAuthModeNone(t *testing.T) {
	cfg, c := startEnv(t)
	authConfig := filepath.Join(t.TempDir(), "auth.yaml")
	if err := os.WriteFile(authConfig, []byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\ntrustedProxies: [127.0.0.1]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	apiAddr, healthAddr := testport.Addr(t), testport.Addr(t)
	opts := DefaultOptions()
	opts.APIBindAddress = apiAddr
	opts.HealthProbeBindAddress = healthAddr
	opts.MetricsBindAddress = "0"
	opts.AuthMode = "none"
	opts.AuthConfig = authConfig
	opts.ProxyUserHeader = "X-Forwarded-User"
	// The account below syncs with a fake Hetzner Cloud.
	fake := httptest.NewServer(fakehetzner.NewDefaultCloud("t"))
	defer fake.Close()
	opts.DevelopmentProviderURLs = map[v1alpha1.ProviderType]string{v1alpha1.ProviderHetznerCloud: fake.URL}
	opts.UmpStorage = noStorage
	auditLog := &syncBuffer{}
	opts.AuditLog = auditLog
	opts.skipNameValidation = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr, err := New(ctx, cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.GetCache().(*systemCache); ok {
		t.Error("auth mode none uses the cache of the sign-in kinds")
	}
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	waitFor(t, "readiness", time.Minute, func() error {
		code, body, err := get("http://"+healthAddr+"/readyz", "")
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("/readyz %d: %s", code, body)
		}
		return nil
	})

	// Ready includes that auth.yaml has been read: only it trusts the proxy.
	if code, body, _ := get("http://"+healthAddr+"/readyz/auth", ""); code != http.StatusOK {
		t.Errorf("the readiness check of auth.yaml: %d %s", code, body)
	}

	api := "http://" + apiAddr
	if code, body, _ := get(api+"/api/v1/auth/methods", ""); code != http.StatusNotFound {
		t.Errorf("the sign-in methods in auth mode none: %d %s", code, body)
	}
	req, _ := http.NewRequest(http.MethodPost, api+"/api/v1/accounts", strings.NewReader(`{"namespace":"default","name":"proxied","type":"hetzner-cloud","credentials":{"token":"t"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apiserver.CSRFHeader, "1")
	req.Header.Set("X-Forwarded-User", "alice@example.com")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("creating an account: %d", resp.StatusCode)
	}
	waitFor(t, "the proxy's user in the audit log", 10*time.Second, func() error {
		if !strings.Contains(auditLog.String(), "alice@example.com") {
			return fmt.Errorf("not in the audit log:\n%s", auditLog.String())
		}
		return nil
	})
	var acct v1alpha1.MeshiAccount
	if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "proxied"}, &acct); err != nil {
		t.Error(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("the manager stopped with %v", err)
	}
}
