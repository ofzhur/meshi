// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

func TestStartServesAndShutsDown(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.BindAddress = "127.0.0.1:0"
		o.Events = hub
	}})
	srv, err := New(e.srv.opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	if srv.Listening() {
		t.Error("it listens before Start")
	}
	go func() { done <- srv.Start(ctx) }()
	waitFor(t, srv.Listening)
	base := "http://" + srv.Addr().String()

	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("healthz %d %q", resp.StatusCode, body)
	}

	// An open event stream does not hold the shutdown up.
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	r := &sseReader{t: t, r: bufio.NewReader(stream.Body)}
	if ev, _ := r.next(); ev != "ready" {
		t.Fatalf("first event %q", ev)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return after its context ended")
	}
	if _, err := http.Get(base + "/healthz"); err == nil {
		t.Error("the server still answers after shutdown")
	}
	if srv.Listening() {
		t.Error("it says that it listens after shutdown")
	}
}

// TestReady: /readyz says yes or no to anybody, and nothing else. The
// cause, the names of checks and what else somebody may ask for are not in
// it, and a no is no line in the log for each time.
func TestReady(t *testing.T) {
	var cause error
	asked := 0
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.AllowedHosts = []string{"meshi.example.com"}
		o.Ready = func() error {
			asked++
			return cause
		}
	}})
	e.audit.Reset() // the tokens that it has read
	ask := func(method, target string, status int, body string) {
		t.Helper()
		r := newRequest(t, method, target, "")
		r.Host = "192.0.2.10:8080" // a load balancer asks by address
		r.Header.Set("Authorization", "Bearer not-a-token")
		rec := serve(e, r)
		if rec.Code != status || rec.Body.String() != body {
			t.Errorf("%s %s: %d %q, want %d %q", method, target, rec.Code, rec.Body.String(), status, body)
		}
		if h := rec.Header(); h.Get("Cache-Control") != "no-store" || h.Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s %s: %v", method, target, h)
		}
		checkSecurityHeaders(t, rec.Header())
	}
	ask(http.MethodGet, "/readyz", http.StatusOK, "ok")
	cause = errors.New("database: /srv/meshi/meshi.db: disk I/O error")
	for range 5 {
		ask(http.MethodGet, "/readyz", http.StatusServiceUnavailable, "not ready")
	}
	ask(http.MethodGet, "/readyz?verbose&exclude=database", http.StatusServiceUnavailable, "not ready")
	ask(http.MethodGet, "/healthz", http.StatusOK, "ok")
	if asked != 7 {
		t.Errorf("readiness was asked %d times, want 7: /healthz has nothing to do with it", asked)
	}
	for _, line := range e.logs.all() {
		if strings.Contains(line, "/readyz") && !strings.Contains(line, `"level"=1`) {
			t.Errorf("the log has %s", line)
		}
	}
	if n := len(e.audit.Events()); n != 0 {
		t.Errorf("the audit log has %d events: %+v", n, e.audit.Events())
	}
}

func TestStartFailsOnBusyAddress(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.BindAddress = "127.0.0.1:0" }})
	first, _ := New(e.srv.opts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = first.Start(ctx) }()
	waitFor(t, func() bool { return first.Addr() != nil })
	opts := e.srv.opts
	opts.BindAddress = first.Addr().String()
	second, _ := New(opts)
	if err := second.Start(ctx); err == nil {
		t.Error("Start on a busy address succeeded")
	}
}

// The http.Server's limits: ReadTimeout bounds reading a request, the
// event stream clears it.
func TestHTTPServerLimits(t *testing.T) {
	e := newEnv(t)
	srv := e.srv.httpServer(context.Background())
	if srv.ReadTimeout != 30*time.Second || srv.ReadHeaderTimeout != 10*time.Second || srv.IdleTimeout != 2*time.Minute || srv.MaxHeaderBytes != 64<<10 {
		t.Errorf("limits: read %v, header %v, idle %v, header bytes %d", srv.ReadTimeout, srv.ReadHeaderTimeout, srv.IdleTimeout, srv.MaxHeaderBytes)
	}
}

// hostRequest is a GET of path for host, with the admin token.
func hostRequest(host, path string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = host
	r.Header.Set("Authorization", "Bearer "+adminToken)
	return r
}

// The Host check is in front of everything but the health checks; the
// host of publicURL and auth.yaml's allowedHosts count while
// --allowed-hosts lists a host.
func TestPipelineHostCheck(t *testing.T) {
	cfg := &testConfig{}
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.AllowedHosts = []string{"meshi", "Meshi.Meshi-System.svc", "localhost"}
		o.AuthConfig = cfg
	}})
	for _, tt := range []struct {
		host, path string
		want       int
	}{
		{"meshi:8080", "/api/v1/info", http.StatusOK},
		{"MESHI.meshi-system.svc", "/api/v1/info", http.StatusOK},
		{"localhost:5173", "/", http.StatusOK},
		{"evil.example", "/api/v1/info", http.StatusMisdirectedRequest},
		{"evil.example", "/", http.StatusMisdirectedRequest},
		{"evil.example", "/healthz", http.StatusOK},
		{"evil.example", "/readyz", http.StatusOK},
		{"meshi.example.com", "/api/v1/info", http.StatusMisdirectedRequest},
	} {
		if rec := serve(e, hostRequest(tt.host, tt.path)); rec.Code != tt.want {
			t.Errorf("%s %s: status %d, want %d; body %s", tt.host, tt.path, rec.Code, tt.want, rec.Body.String())
		}
	}
	rec := serve(e, hostRequest("evil.example", "/api/v1/info"))
	expectError(t, rec, http.StatusMisdirectedRequest, authz.CodeMisdirectedHost, "evil.example")
	checkSecurityHeaders(t, rec.Header())

	cfg.set(parseConfig(t, "publicURL: https://meshi.example.com\nallowedHosts: [meshi.internal.example]\n"))
	for _, host := range []string{"meshi.example.com", "meshi.example.com:443", "meshi.internal.example"} {
		expectStatus(t, serve(e, hostRequest(host, "/api/v1/info")), http.StatusOK)
	}
	cfg.set(parseConfig(t, ""))
	expectStatus(t, serve(e, hostRequest("meshi.example.com", "/api/v1/info")), http.StatusMisdirectedRequest)
}

// Without --allowed-hosts the check is off, whatever auth.yaml says.
func TestPipelineHostCheckOff(t *testing.T) {
	cfg := &testConfig{conf: parseConfig(t, "publicURL: https://meshi.example.com\nallowedHosts: [meshi.internal.example]\n")}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = cfg }})
	expectStatus(t, serve(e, hostRequest("anything.example", "/api/v1/info")), http.StatusOK)
	var warned bool
	for _, l := range e.logs.all() {
		if strings.Contains(l, "WARNING: the Host header check is off") {
			warned = true
		}
	}
	if !warned {
		t.Error("no WARNING that the Host check is off while publicURL is set")
	}
}

// With the settings that meshi has built in, people sign in at the names of
// this machine only, so nothing warns that the check is off.
func TestPipelineHostCheckOffBuiltIn(t *testing.T) {
	c, err := config.BuiltIn("http://127.0.0.1:8080", true)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = &testConfig{conf: c} }})
	expectStatus(t, serve(e, hostRequest("127.0.0.1:18080", "/api/v1/info")), http.StatusOK)
	for _, l := range e.logs.all() {
		if strings.Contains(l, "WARNING") {
			t.Errorf("a line warns: %s", l)
		}
	}
}

// HSTS goes on every answer for the host of an https publicURL, and only
// there; no-store goes on /api/*, /auth/* and the health checks.
func TestSecurityHeadersHSTSAndNoStore(t *testing.T) {
	cfg := &testConfig{}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = cfg; o.UI = testUI() }})
	hsts := func(host, path string) string {
		return serve(e, hostRequest(host, path)).Header().Get("Strict-Transport-Security")
	}
	if got := hsts("meshi.example.com", "/api/v1/info"); got != "" {
		t.Errorf("HSTS without publicURL: %q", got)
	}
	cfg.set(parseConfig(t, "publicURL: https://Meshi.Example.com\n"))
	for _, tt := range []struct {
		host, path, want string
	}{
		{"meshi.example.com", "/api/v1/info", "max-age=31536000"},
		{"MESHI.example.com:443", "/", "max-age=31536000"},
		{"meshi.example.com", "/healthz", "max-age=31536000"},
		{"meshi.example.com", "/auth/login/google", "max-age=31536000"},
		{"meshi.meshi-system.svc", "/api/v1/info", ""},
		{"10.0.0.7:8080", "/", ""},
	} {
		if got := hsts(tt.host, tt.path); got != tt.want {
			t.Errorf("%s %s: HSTS %q, want %q", tt.host, tt.path, got, tt.want)
		}
	}
	cfg.set(parseConfig(t, "publicURL: http://127.0.0.1:8080\n"))
	if got := hsts("127.0.0.1:8080", "/api/v1/info"); got != "" {
		t.Errorf("HSTS with an http publicURL: %q", got)
	}

	// Without sign-in routes, /auth/ paths are no UI page.
	expectError(t, serve(e, hostRequest("meshi.example.com", "/auth/login/google")), http.StatusNotFound, CodeNotFound, "no sign-in route GET /auth/login/google")
	for path, want := range map[string]string{
		"/auth/login/google":  "no-store",
		"/auth/callback/corp": "no-store",
		"/api/v1/info":        "no-store",
		"/healthz":            "no-store",
		"/":                   "no-cache",
		"/authors":            "no-cache",
	} {
		if got := serve(e, hostRequest("meshi.example.com", path)).Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: Cache-Control %q, want %q", path, got, want)
		}
	}
}

// auth.yaml's trustedProxies count with --trusted-proxies for the source
// address.
func TestConfigTrustedProxies(t *testing.T) {
	cfg := &testConfig{}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = cfg }}, robotAccount())
	sync := func() string {
		e.audit.Reset()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
		req.RemoteAddr = "10.1.1.1:4000"
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
		req.Header.Set("Authorization", "Bearer "+adminToken)
		expectStatus(t, serve(e, req), http.StatusAccepted)
		return e.audit.Named(audit.APIWrite)[0].Source.Address
	}
	if got := sync(); got != "10.1.1.1" {
		t.Errorf("address %q before trustedProxies, want the peer", got)
	}
	cfg.set(parseConfig(t, "trustedProxies: [10.0.0.0/8]\n"))
	if got := sync(); got != "203.0.113.9" {
		t.Errorf("address %q with trustedProxies, want the forwarded one", got)
	}
}

// Auth mode none does not take publicURL: it logs an ERROR, trusts no
// origin for it and sets no HSTS.
func TestAuthModeNoneRefusesPublicURL(t *testing.T) {
	cfg := &testConfig{conf: parseConfig(t, "publicURL: https://meshi.example.com\n")}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone; o.AuthConfig = cfg }})
	var logged bool
	for _, l := range e.logs.all() {
		if strings.Contains(l, "auth mode none does not take publicURL") {
			logged = true
		}
	}
	if !logged {
		t.Error("no ERROR about publicURL in auth mode none")
	}
	if got := serve(e, hostRequest("meshi.example.com", "/api/v1/info")).Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS %q", got)
	}
}

// The routes of Options.AuthRoutes: mounted behind the CSRF check, with
// their permission checked first unless they are public, and the
// principal in the handler's context.
func TestMountedRoutes(t *testing.T) {
	sessions := newTestSessions()
	sessions.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}})
	sessions.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{authz.AllNamespaces}})
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := "none"
		if p, ok := authz.FromContext(r.Context()); ok {
			name = p.Name
			if !p.Can(authz.AccessRead, "") && !p.Can(authz.InventoryRead, "x") {
				name += " without grants"
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"principal": name, "path": r.PathValue("provider")})
	})
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		withSessions(sessions)(o)
		o.AuthRoutes = []Route{
			{http.MethodGet, "/api/v1/auth/methods", authz.Public, echo},
			{http.MethodPost, "/api/v1/auth/login/password", authz.Public, echo},
			{http.MethodGet, "/auth/login/{provider}", authz.Public, echo},
			{http.MethodGet, "/api/v1/session", authz.Authenticated, echo},
			{http.MethodGet, "/api/v1/users", authz.AccessRead, echo},
			{http.MethodPut, "/api/v1/rolebindings/{name}", authz.AccessManage, echo},
		}
	}})
	type answer struct {
		Principal, Path string
	}
	for _, tt := range []struct {
		name, session, method, path string
		csrf                        bool
		status                      int
		code, principal             string
	}{
		{"public", "", http.MethodGet, "/api/v1/auth/methods", false, http.StatusOK, "", "none"},
		{"public with a wildcard", "", http.MethodGet, "/auth/login/google", false, http.StatusOK, "", "none"},
		{"sign-in without the CSRF header", "", http.MethodPost, "/api/v1/auth/login/password", false, http.StatusForbidden, authz.CodeCSRFHeaderMissing, ""},
		{"sign-in with the CSRF header", "", http.MethodPost, "/api/v1/auth/login/password", true, http.StatusOK, "", "none"},
		{"authenticated without credentials", "", http.MethodGet, "/api/v1/session", false, http.StatusUnauthorized, CodeUnauthorized, ""},
		{"authenticated", "s-alice", http.MethodGet, "/api/v1/session", false, http.StatusOK, "", "user:alice"},
		{"access.read held", "s-carol", http.MethodGet, "/api/v1/users", false, http.StatusOK, "", "user:carol"},
		{"access.read lacking", "s-alice", http.MethodGet, "/api/v1/users", false, http.StatusForbidden, CodeForbidden, ""},
		{"access.manage held", "s-carol", http.MethodPut, "/api/v1/rolebindings/ops", true, http.StatusOK, "", "user:carol"},
		{"access.manage lacking", "s-alice", http.MethodPut, "/api/v1/rolebindings/ops", true, http.StatusForbidden, CodeForbidden, ""},
		{"wrong method", "s-carol", http.MethodDelete, "/api/v1/rolebindings/ops", true, http.StatusMethodNotAllowed, CodeMethodNotAllowed, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.session != "" {
				req.Header.Set(sessionHeader, tt.session)
			}
			if tt.csrf {
				req.Header.Set(CSRFHeader, "1")
			}
			rec := serve(e, req)
			if tt.code != "" {
				expectError(t, rec, tt.status, tt.code)
				return
			}
			expectStatus(t, rec, tt.status)
			if got := decode[answer](t, rec); got.Principal != tt.principal {
				t.Errorf("principal %q, want %q", got.Principal, tt.principal)
			}
		})
	}
	rec := serve(e, func() *http.Request {
		r := httptest.NewRequest(http.MethodDelete, "/api/v1/rolebindings/ops", nil)
		r.Header.Set(CSRFHeader, "1")
		return r
	}())
	if got := rec.Header().Get("Allow"); got != "PUT" {
		t.Errorf("Allow %q, want PUT", got)
	}
	rec = serve(e, func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
		r.Header.Set(sessionHeader, "s-alice")
		return r
	}())
	if d := decode[errorBody](t, rec).Error; d.Permission != "access.read" {
		t.Errorf("403 of a mounted route: %+v", d)
	}
	// The sign-in without the CSRF header is recorded too.
	var forbidden []audit.Event
	csrf := 0
	for _, ev := range e.audit.Named(audit.AccessDenied) {
		if ev.Reason == authz.CodeCSRFHeaderMissing {
			csrf++
			continue
		}
		forbidden = append(forbidden, ev)
	}
	if csrf != 1 || len(forbidden) != 3 || forbidden[0].Details["permission"] != "access.read" || forbidden[0].Actor.Name != "user:alice" {
		t.Errorf("access.denied events: %d of the CSRF check, others %+v", csrf, forbidden)
	}
}

// The CSRF checks sit before the mux: every path, a sign-in route
// included. In auth mode token an Authorization header of any scheme
// spares the header (the request is a bearer token's or a 401); in auth
// mode none nothing does.
func TestPipelineCSRF(t *testing.T) {
	for _, mode := range []string{AuthModeToken, AuthModeNone} {
		t.Run(mode, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = mode }}, robotAccount())
			post := func(path, authorization string, csrf bool) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodPost, path, nil)
				if authorization != "" {
					r.Header.Set("Authorization", authorization)
				}
				if csrf {
					r.Header.Set(CSRFHeader, "1")
				}
				return serve(e, r)
			}
			sync := "/api/v1/accounts/default/robot-main/sync"
			for _, path := range []string{sync, "/api/v1/auth/login/password", "/api/v1/auth/logout", "/api/v1/nothing", "/hosts"} {
				expectError(t, post(path, "", false), http.StatusForbidden, authz.CodeCSRFHeaderMissing)
			}
			if mode == AuthModeToken {
				expectStatus(t, post(sync, "Bearer "+adminToken, false), http.StatusAccepted)
				expectError(t, post(sync, "Basic YWRtaW46eA==", false), http.StatusUnauthorized, authz.CodeInvalidToken)
				expectError(t, post(sync, "", true), http.StatusUnauthorized, CodeUnauthorized)
				return
			}
			expectError(t, post(sync, "Bearer from-the-proxy", false), http.StatusForbidden, authz.CodeCSRFHeaderMissing)
			expectStatus(t, post(sync, "Bearer from-the-proxy", true), http.StatusAccepted)
		})
	}
}

// publicURL's origin is trusted by the CSRF check once auth.yaml names
// it: a proxy that rewrites Host does not break the UI's writes.
func TestPipelineCSRFPublicURL(t *testing.T) {
	cfg := &testConfig{}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = cfg; o.AuthMode = AuthModeNone }}, robotAccount())
	send := func() int {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
		r.Host = "meshi.meshi-system.svc:8080"
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set(CSRFHeader, "1")
		return serve(e, r).Code
	}
	if got := send(); got != http.StatusForbidden {
		t.Fatalf("another origin without publicURL: %d", got)
	}
	e2 := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = cfg }}, robotAccount())
	cfg.set(parseConfig(t, "publicURL: http://127.0.0.1:8080\n"))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
	r.Host = "meshi.meshi-system.svc:8080"
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	r.Header.Set("Authorization", "Bearer "+adminToken)
	expectStatus(t, serve(e2, r), http.StatusAccepted)
	// Mode none ignored publicURL: the origin is still refused there.
	if got := send(); got != http.StatusForbidden {
		t.Errorf("auth mode none trusted publicURL's origin: %d", got)
	}
}

// Start runs the token authenticator, the throttle and the aggregator of
// CSRF refusals New made, and stops them with the server.
func TestStartRunsWhatNewMade(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.BindAddress = "127.0.0.1:0" }})
	if len(e.srv.runnables) != 3 {
		t.Fatalf("%d runnables, want the token authenticator, the throttle and the CSRF refusals' aggregator", len(e.srv.runnables))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.srv.Start(ctx) }()
	waitFor(t, func() bool { return e.srv.Addr() != nil })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return")
	}
	// What the caller gives, the caller runs; the server's own
	// aggregator of CSRF refusals is left.
	given := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.Throttle = e.srv.throttle
		o.Tokens = e.srv.tokens
	}})
	if len(given.srv.runnables) != 1 || given.srv.runnables[0] != given.srv.csrfDenials || given.srv.throttle != e.srv.throttle || given.srv.tokens != e.srv.tokens {
		t.Errorf("runnables %d; the given throttle and tokens were not used", len(given.srv.runnables))
	}
}
