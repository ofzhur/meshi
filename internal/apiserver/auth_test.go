// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// testConfig is a ConfigSource whose configuration a test sets.
type testConfig struct {
	mu   sync.Mutex
	fns  []func(*config.Config)
	conf *config.Config
}

func (c *testConfig) Subscribe(fn func(*config.Config)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fns = append(c.fns, fn)
	fn(c.conf)
}

// set hands a new configuration to the subscribers.
func (c *testConfig) set(conf *config.Config) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conf = conf
	for _, fn := range c.fns {
		fn(conf)
	}
}

// parseConfig parses an auth.yaml body (after apiVersion and kind).
func parseConfig(t testing.TB, body string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\n" + body))
	if err != nil {
		t.Fatalf("auth.yaml: %v", err)
	}
	return c
}

// sessionHeader names the session of a test principal for testSessions.
const sessionHeader = "X-Test-Session"

// testSessions authenticates requests that name a session in
// sessionHeader as that session's principal, the way session cookies
// will; a request without it has no credentials. Ended sessions fail
// Authenticate and Recheck.
type testSessions struct {
	mu       sync.Mutex
	sessions map[string]*authz.Principal
	ended    map[string]bool
	grants   map[string]authz.Grants
}

func newTestSessions() *testSessions {
	return &testSessions{sessions: map[string]*authz.Principal{}, ended: map[string]bool{}, grants: map[string]authz.Grants{}}
}

// add makes a session of user with the roles given.
func (ts *testSessions) add(id, user string, roles ...authz.RoleGrant) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.sessions[id] = &authz.Principal{Name: authz.UserName(user), Kind: authz.KindUser, User: user, Method: authz.MethodLocal, SessionID: id}
	ts.grants[authz.UserName(user)] = authz.Grants{Roles: roles}
}

// setRoles changes what user holds, as a changed binding does.
func (ts *testSessions) setRoles(user string, roles ...authz.RoleGrant) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.grants[authz.UserName(user)] = authz.Grants{Roles: roles}
}

func (ts *testSessions) end(id string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.ended[id] = true
}

func (ts *testSessions) Authenticate(r *http.Request) (*authz.Principal, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if token.HasAuthorization(r) {
		return nil, &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeInvalidToken, Message: "no tokens here"}
	}
	id := r.Header.Get(sessionHeader)
	if id == "" {
		return nil, authz.ErrNoCredentials
	}
	p, ok := ts.sessions[id]
	if !ok || ts.ended[id] {
		return nil, &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeSessionEnded, Reason: authz.ReasonRevoked, Message: "the session ended"}
	}
	c := *p
	return &c, nil
}

func (ts *testSessions) Recheck(_ *http.Request, p *authz.Principal) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.ended[p.SessionID] {
		return &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeSessionEnded, Reason: authz.ReasonRevoked}
	}
	return nil
}

// Grants makes testSessions the Authorizer too.
func (ts *testSessions) Grants(p *authz.Principal) authz.Grants {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if p.Kind == authz.KindToken {
		return authz.FixedGrants(p.TokenRole)
	}
	return ts.grants[p.Name]
}

// withSessions gives a test environment ts as its authenticator and
// authorizer.
func withSessions(ts *testSessions) func(*Options) {
	return func(o *Options) {
		o.Authenticator = ts
		o.Authorizer = ts
	}
}

// as sends a request with a test session, and the CSRF header on unsafe
// requests.
func (e *testEnv) as(session, method, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		r = jsonReader(e.t, body)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(sessionHeader, session)
	req.Header.Set(CSRFHeader, "1")
	return serve(e, req)
}

func TestAuthentication(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678"))
	tests := []struct {
		name       string
		method     string
		path       string
		header     string
		body       any
		wantStatus int
		wantCode   string
	}{
		{"no token", http.MethodGet, "/api/v1/info", "", nil, http.StatusUnauthorized, CodeUnauthorized},
		{"unknown token", http.MethodGet, "/api/v1/hosts", "Bearer not-a-token", nil, http.StatusUnauthorized, authz.CodeInvalidToken},
		{"not bearer", http.MethodGet, "/api/v1/hosts", "Basic " + adminToken, nil, http.StatusUnauthorized, authz.CodeInvalidToken},
		{"empty header", http.MethodGet, "/api/v1/hosts", " ", nil, http.StatusUnauthorized, authz.CodeInvalidToken},
		{"token prefix", http.MethodGet, "/api/v1/hosts", "Bearer " + adminToken[:10], nil, http.StatusUnauthorized, authz.CodeInvalidToken},
		{"admin reads", http.MethodGet, "/api/v1/hosts", "Bearer " + adminToken, nil, http.StatusOK, ""},
		{"scheme any case", http.MethodGet, "/api/v1/hosts", "bearer " + adminToken, nil, http.StatusOK, ""},
		{"viewer reads", http.MethodGet, "/api/v1/accounts", "Bearer " + viewerToken, nil, http.StatusOK, ""},
		{"viewer HEAD", http.MethodHead, "/api/v1/accounts", "Bearer " + viewerToken, nil, http.StatusOK, ""},
		{"viewer syncs", http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "Bearer " + viewerToken, nil, http.StatusForbidden, CodeForbidden},
		{"viewer patches", http.MethodPatch, "/api/v1/hosts/default/robot-main-2345678", "Bearer " + viewerToken, map[string]any{"maintenance": true}, http.StatusForbidden, CodeForbidden},
		{"viewer deletes", http.MethodDelete, "/api/v1/accounts/default/robot-main", "Bearer " + viewerToken, nil, http.StatusForbidden, CodeForbidden},
		{"viewer creates", http.MethodPost, "/api/v1/accounts", "Bearer " + viewerToken, map[string]any{"name": "x"}, http.StatusForbidden, CodeForbidden},
		{"admin syncs", http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "Bearer " + adminToken, nil, http.StatusAccepted, ""},
		{"openapi needs none", http.MethodGet, "/api/v1/openapi.yaml", "", nil, http.StatusOK, ""},
		{"healthz needs none", http.MethodGet, "/healthz", "", nil, http.StatusOK, ""},
		{"readyz needs none", http.MethodGet, "/readyz", "", nil, http.StatusOK, ""},
		{"ui needs none", http.MethodGet, "/hosts", "", nil, http.StatusOK, ""},
		{"no route under api", http.MethodGet, "/api/v1/nothing", "", nil, http.StatusNotFound, CodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.body != nil {
				req = httptest.NewRequest(tt.method, tt.path, jsonReader(t, tt.body))
				req.Header.Set("Content-Type", "application/json")
			}
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			e.handler.ServeHTTP(rec, req)
			if tt.wantCode != "" {
				expectError(t, rec, tt.wantStatus, tt.wantCode)
			} else {
				expectStatus(t, rec, tt.wantStatus)
			}
			if tt.wantStatus == http.StatusUnauthorized {
				if got := rec.Header().Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
					t.Errorf("WWW-Authenticate %q, want Bearer", got)
				}
			}
		})
	}
}

// A 403 names the permission and the namespace it lacks.
func TestForbiddenNamesPermission(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678"))
	for _, tt := range []struct {
		method, path string
		body         any
		perm, ns     string
	}{
		{http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil, "accounts.sync", "default"},
		{http.MethodPatch, "/api/v1/hosts/default/robot-main-2345678", map[string]any{"maintenance": true}, "hosts.update", "default"},
		{http.MethodDelete, "/api/v1/hosts/default/robot-main-2345678", nil, "hosts.delete", "default"},
		{http.MethodPost, "/api/v1/hosts/default/robot-main-2345678/actions", map[string]any{"action": "reboot"}, "hosts.operate", "default"},
		{http.MethodDelete, "/api/v1/accounts/default/robot-main", nil, "accounts.write", "default"},
		{http.MethodPost, "/api/v1/accounts", map[string]any{"name": "x"}, "accounts.write", ""},
	} {
		rec := e.do(tt.method, tt.path, viewerToken, tt.body)
		expectError(t, rec, http.StatusForbidden, CodeForbidden, tt.perm)
		d := decode[errorBody](t, rec).Error
		if d.Permission != tt.perm || d.Namespace != tt.ns {
			t.Errorf("%s %s: permission %q namespace %q, want %q %q", tt.method, tt.path, d.Permission, d.Namespace, tt.perm, tt.ns)
		}
	}
	denied := e.audit.Named(audit.AccessDenied)
	if len(denied) != 6 {
		t.Fatalf("%d access.denied events, want 6", len(denied))
	}
	d := denied[0]
	if d.Actor.Name != "token:viewer" || d.Outcome != audit.Failure || d.Reason != CodeForbidden || d.Details["permission"] != "accounts.sync" ||
		d.Details["namespace"] != "default" || d.Details["path"] != "/api/v1/accounts/default/robot-main/sync" || d.Details["status"] != "403" ||
		d.Target == nil || d.Target.Kind != "MeshiAccount" || d.Target.Name != "robot-main" || d.RequestID == "" || d.Source.Address != "192.0.2.1" {
		t.Errorf("access.denied %+v", d)
	}
}

func TestInfoRoles(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		token    string
		role     string
		readOnly bool
	}{{adminToken, "admin", false}, {viewerToken, "viewer", true}} {
		rec := e.do(http.MethodGet, "/api/v1/info", tt.token, nil)
		expectStatus(t, rec, http.StatusOK)
		info := decode[Info](t, rec)
		if info.Role != tt.role || info.ReadOnly != tt.readOnly || info.AuthMode != "token" {
			t.Errorf("info %+v, want role %s readOnly %v authMode token", info, tt.role, tt.readOnly)
		}
		if info.Storage != StorageKubernetes {
			t.Errorf("the storage is %q, want %q", info.Storage, StorageKubernetes)
		}
	}
}

func TestAuthModeNone(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone; o.TokensDir = "" }}, robotAccount())
	rec := e.do(http.MethodGet, "/api/v1/info", "", nil)
	expectStatus(t, rec, http.StatusOK)
	info := decode[Info](t, rec)
	if info.Role != "admin" || info.AuthMode != "none" || info.ReadOnly {
		t.Errorf("info %+v, want admin in auth mode none", info)
	}
	rec = e.do(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "", nil)
	expectStatus(t, rec, http.StatusAccepted)
	// Any token is fine too: the proxy in front decides.
	rec = e.do(http.MethodGet, "/api/v1/hosts", "whatever", nil)
	expectStatus(t, rec, http.StatusOK)
	// But it does not spare a write the CSRF header: the proxy may add
	// Authorization to a browser's requests.
	rec = e.do(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "whatever", nil)
	expectError(t, rec, http.StatusForbidden, authz.CodeCSRFHeaderMissing)
	// Every request is anonymous's without a proxy user header.
	writes := e.audit.Named(audit.APIWrite)
	if len(writes) != 1 || writes[0].Actor.Name != "anonymous" || writes[0].Actor.Kind != "Anonymous" {
		t.Errorf("api.write events %+v, want one of anonymous", writes)
	}
}

func TestCrossSiteChangeRefused(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone }}, robotAccount())
	post := func(site string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
		req.Header.Set(CSRFHeader, "1")
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		return req
	}
	expectError(t, serve(e, post("cross-site")), http.StatusForbidden, CodeForbidden, "another site")

	// Reads and same-origin changes go through.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	expectStatus(t, serve(e, req), http.StatusOK)
	expectStatus(t, serve(e, post("same-origin")), http.StatusAccepted)

	// A sibling host name (another app under the same site) is another
	// origin: cookies of an authenticating proxy still go with it, even
	// SameSite ones, so it is refused too. A request the user typed
	// (none) and one without the header (no browser) go through.
	for site, want := range map[string]int{"same-site": http.StatusForbidden, "none": http.StatusAccepted, "": http.StatusAccepted} {
		if rec := serve(e, post(site)); rec.Code != want {
			t.Errorf("Sec-Fetch-Site %q: status %d, want %d; body %s", site, rec.Code, want, rec.Body.String())
		}
	}
	// Without the CSRF header, a write is refused whatever the browser
	// says.
	req = post("same-origin")
	req.Header.Del(CSRFHeader)
	expectError(t, serve(e, req), http.StatusForbidden, authz.CodeCSRFHeaderMissing)
}

// The token files are read again when they change: a rotated token
// holds at once after the check interval, an emptied or removed file
// turns its role off, and a new file turns it on.
func TestTokenFilesReload(t *testing.T) {
	e := newEnv(t)
	get := func(token string) int {
		return e.do(http.MethodGet, "/api/v1/info", token, nil).Code
	}
	if got := get(adminToken); got != http.StatusOK {
		t.Fatalf("admin token: %d", got)
	}

	// Rotate the admin token (a mounted Secret is replaced in place).
	adminPath := filepath.Join(e.dir, "admin")
	writeFile(t, adminPath, "rotated-admin-token-000000000000000")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(adminPath, later, later); err != nil {
		t.Fatal(err)
	}
	// Within the check interval the old token still holds.
	e.clock.Add(2 * time.Second)
	if got := get(adminToken); got != http.StatusOK {
		t.Fatalf("old admin token before the re-check: %d, want 200", got)
	}
	e.clock.Add(token.DefaultCheckInterval)
	if got := get(adminToken); got != http.StatusUnauthorized {
		t.Fatalf("old admin token after rotation: %d, want 401", got)
	}
	if got := get("rotated-admin-token-000000000000000"); got != http.StatusOK {
		t.Fatalf("new admin token: %d, want 200", got)
	}

	// An empty file disables the role.
	viewerPath := filepath.Join(e.dir, "viewer")
	writeFile(t, viewerPath, "\n")
	later = later.Add(time.Minute)
	if err := os.Chtimes(viewerPath, later, later); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(token.DefaultCheckInterval)
	if got := get(viewerToken); got != http.StatusUnauthorized {
		t.Fatalf("viewer token after its file was emptied: %d, want 401", got)
	}
	if got := get(""); got != http.StatusUnauthorized {
		t.Fatalf("no token with an empty file: %d, want 401", got)
	}

	// A missing file disables the role; a new one enables it.
	if err := os.Remove(adminPath); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(token.DefaultCheckInterval)
	if got := get("rotated-admin-token-000000000000000"); got != http.StatusUnauthorized {
		t.Fatalf("admin token after its file was removed: %d, want 401", got)
	}
	writeFile(t, viewerPath, "new-viewer-token-1111111111111111")
	later = later.Add(time.Minute)
	if err := os.Chtimes(viewerPath, later, later); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(token.DefaultCheckInterval)
	rec := e.do(http.MethodGet, "/api/v1/info", "new-viewer-token-1111111111111111", nil)
	expectStatus(t, rec, http.StatusOK)
	if info := decode[Info](t, rec); info.Role != "viewer" {
		t.Errorf("role %q, want viewer", info.Role)
	}
}

func TestNewRefusesBadOptions(t *testing.T) {
	c := newEnv(t).client
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, tt := range []struct {
		name string
		opts Options
		want string
	}{
		{"no client", Options{TokensDir: "/x"}, "Client"},
		{"unknown auth mode", Options{Client: c, AuthMode: "basic", TokensDir: "/x"}, "unknown auth mode"},
		{"token mode without tokens", Options{Client: c}, "TokensDir"},
		{"bad allowed host", Options{Client: c, TokensDir: "/x", AllowedHosts: []string{"https://meshi.example.com"}}, "allowed host"},
		{"bad trusted proxy", Options{Client: c, TokensDir: "/x", TrustedProxies: []string{"10.0.0.0/33"}}, "trusted proxy"},
		{"proxy header in token mode", Options{Client: c, TokensDir: "/x", ProxyUserHeader: "X-Auth-Request-Email"}, "auth mode none"},
		{"bad proxy header", Options{Client: c, AuthMode: AuthModeNone, ProxyUserHeader: "X Email"}, "not a header name"},
		{"route outside", Options{Client: c, TokensDir: "/x", AuthRoutes: []Route{{http.MethodGet, "/login", authz.Public, ok}}}, "not under /api/v1/ or /auth/"},
		{"route method", Options{Client: c, TokensDir: "/x", AuthRoutes: []Route{{"TRACE", "/auth/x", authz.Public, ok}}}, "method"},
		{"route permission", Options{Client: c, TokensDir: "/x", AuthRoutes: []Route{{http.MethodGet, "/auth/x", "everything", ok}}}, "no permission"},
		{"route handler", Options{Client: c, TokensDir: "/x", AuthRoutes: []Route{{http.MethodGet, "/auth/x", authz.Public, nil}}}, "no handler"},
		{"route conflict", Options{Client: c, TokensDir: "/x", AuthRoutes: []Route{{http.MethodGet, "/api/v1/info", authz.Public, ok}}}, "/api/v1/info"},
		{"routes conflict", Options{Client: c, TokensDir: "/x", AuthRoutes: []Route{
			{http.MethodGet, "/auth/login/{provider}", authz.Public, ok},
			{http.MethodGet, "/auth/login/{id}", authz.Public, ok},
		}}, "/auth/login/{id}"},
	} {
		if _, err := New(tt.opts); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: New gave %v, want an error about %q", tt.name, err, tt.want)
		}
	}
	s, err := New(Options{Client: c, AuthMode: AuthModeNone})
	if err != nil {
		t.Fatal(err)
	}
	if s.opts.BindAddress != DefaultBindAddress || s.opts.DefaultNamespace != DefaultNamespace || s.opts.DefaultSyncInterval != DefaultSyncInterval || s.opts.Version != "dev" {
		t.Errorf("defaults not filled in: %+v", s.opts)
	}
	if s.NeedLeaderElection() {
		t.Error("NeedLeaderElection is true")
	}
	// Token mode needs no directory when an authenticator or a token
	// authenticator is given.
	if _, err := New(Options{Client: c, Authenticator: newTestSessions()}); err != nil {
		t.Errorf("token mode with an authenticator: %v", err)
	}
	if _, err := New(Options{Client: c, Tokens: token.NewAuthenticator(token.AuthenticatorOptions{})}); err != nil {
		t.Errorf("token mode with a token authenticator: %v", err)
	}
}

// A token file shorter than 32 characters turns its role off with an
// ERROR line that names the role and the length, never the token; the
// other role goes on working.
func TestShortTokenRefused(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.dir, "admin"), "changeme\n")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(e.dir, "admin"), later, later); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(token.DefaultCheckInterval)
	rec := e.do(http.MethodGet, "/api/v1/info", "changeme", nil)
	expectError(t, rec, http.StatusUnauthorized, authz.CodeInvalidToken)
	expectStatus(t, e.do(http.MethodGet, "/api/v1/info", viewerToken, nil), http.StatusOK)

	var refused []string
	for _, l := range e.logs.all() {
		if strings.Contains(l, "at least 32 are required") {
			refused = append(refused, l)
		}
		if strings.Contains(l, "changeme") {
			t.Errorf("a log line holds the token: %s", l)
		}
	}
	if len(refused) != 1 || !strings.Contains(refused[0], "token file admin has 8 characters; at least 32 are required; the role is off") || !strings.Contains(refused[0], "openssl rand -hex 32") {
		t.Errorf("log lines %q, want one ERROR for the admin token", refused)
	}
	if got := e.srv.tokens.Store().State(context.Background(), authz.RoleAdmin); got != token.StateTooShort {
		t.Errorf("admin state %q, want too_short", got)
	}
}

// Failed bearer tokens count for the source address's throttle: past 30
// in 10 minutes it gets 429 too_many_failures with Retry-After, while a
// valid token from it still works. auth.yaml's limit applies at once.
func TestFailedTokensThrottled(t *testing.T) {
	cfg := &testConfig{}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = cfg }})
	fail := func(addr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
		req.RemoteAddr = addr + ":40000"
		req.Header.Set("Authorization", "Bearer wrong-token-0123456789-0123456789")
		return serve(e, req)
	}
	for i := range 30 {
		if rec := fail("198.51.100.7"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: status %d, want 401", i+1, rec.Code)
		}
	}
	rec := fail("198.51.100.7")
	expectError(t, rec, http.StatusTooManyRequests, authz.CodeTooManyFailures)
	if ra, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || ra < 1 || ra > 600 {
		t.Errorf("Retry-After %q", rec.Header().Get("Retry-After"))
	}
	// Another address is not throttled; a valid token from this one works.
	expectStatus(t, fail("198.51.100.8"), http.StatusUnauthorized)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	req.RemoteAddr = "198.51.100.7:40001"
	req.Header.Set("Authorization", "Bearer "+adminToken)
	expectStatus(t, serve(e, req), http.StatusOK)
	if got := e.audit.Named(audit.Throttled); len(got) != 1 || got[0].Source.Address != "198.51.100.7" {
		t.Errorf("auth.throttled events %+v", got)
	}

	// auth.yaml lowers the limit; a changed limit starts afresh.
	cfg.set(parseConfig(t, "throttle:\n  failuresPerAddress: 5\n"))
	if got := e.srv.throttle.Limit(); got != 5 {
		t.Fatalf("limit %d, want 5", got)
	}
	for range 5 {
		expectStatus(t, fail("198.51.100.9"), http.StatusUnauthorized)
	}
	expectError(t, fail("198.51.100.9"), http.StatusTooManyRequests, authz.CodeTooManyFailures)
}

// The first 10 failed tokens per address and minute are logged one by
// one, with the request ID, and recorded as auth.token.failure; the token
// is in neither.
func TestFailedTokensLogged(t *testing.T) {
	e := newEnv(t)
	const wrong = "MESHI-LEAK-wrong-token-0123456789abcdef"
	for range 12 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
		req.Header.Set("Authorization", "Bearer "+wrong)
		expectStatus(t, serve(e, req), http.StatusUnauthorized)
	}
	var refused []string
	for _, l := range e.logs.all() {
		if strings.Contains(l, wrong) {
			t.Errorf("a log line holds the token: %s", l)
		}
		if strings.Contains(l, `"bearer token refused"`) {
			refused = append(refused, l)
		}
	}
	if len(refused) != token.FailuresPerMinute {
		t.Fatalf("%d lines of refused tokens, want %d: %q", len(refused), token.FailuresPerMinute, refused)
	}
	if !strings.Contains(refused[0], `"requestID"="`) || !strings.Contains(refused[0], `"address"="192.0.2.1"`) {
		t.Errorf("line %s lacks the request ID or the address", refused[0])
	}
	events := e.audit.Named(audit.TokenFailure)
	if len(events) != token.FailuresPerMinute || events[0].RequestID == "" || events[0].Reason != authz.CodeInvalidToken {
		t.Errorf("auth.token.failure events %+v", events)
	}
	// The request log line of each names the request ID too.
	var requests int
	for _, l := range e.logs.all() {
		if strings.Contains(l, `"request"`) && strings.Contains(l, `"status"=401`) && strings.Contains(l, `"requestID"=`) {
			requests++
		}
	}
	if requests != 12 {
		t.Errorf("%d request lines with status 401 and an ID, want 12", requests)
	}
}

// In auth mode none a trusted proxy names the person in the proxy user
// header: proxy:<name> in the audit log and the request log. Everyone
// else, and a name that is no name, is anonymous. Every request is
// admin's either way.
func TestProxyUserHeader(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.AuthMode = AuthModeNone
		o.TokensDir = ""
		o.ProxyUserHeader = "X-Auth-Request-Email"
		o.TrustedProxies = []string{"10.0.0.0/8"}
	}}, robotAccount())
	for _, tt := range []struct {
		name, remote string
		values       []string
		want         string
	}{
		{"trusted proxy", "10.1.2.3:5000", []string{"alice@example.com"}, "proxy:alice@example.com"},
		{"spaces", "10.1.2.3:5000", []string{"  bob@example.com "}, "proxy:bob@example.com"},
		{"not a proxy", "192.0.2.9:5000", []string{"alice@example.com"}, "anonymous"},
		{"no header", "10.1.2.3:5000", nil, "anonymous"},
		{"empty", "10.1.2.3:5000", []string{" "}, "anonymous"},
		{"two values", "10.1.2.3:5000", []string{"alice@example.com", "mallory@example.com"}, "anonymous"},
		{"control character", "10.1.2.3:5000", []string{"alice\x00@example.com"}, "anonymous"},
		{"too long", "10.1.2.3:5000", []string{strings.Repeat("a", 257)}, "anonymous"},
		{"not UTF-8", "10.1.2.3:5000", []string{"alice\xff"}, "anonymous"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.audit.Reset()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
			req.RemoteAddr = tt.remote
			req.Header.Set(CSRFHeader, "1")
			for _, v := range tt.values {
				req.Header.Add("X-Auth-Request-Email", v)
			}
			expectStatus(t, serve(e, req), http.StatusAccepted)
			writes := e.audit.Named(audit.APIWrite)
			if len(writes) != 1 || writes[0].Actor.Name != tt.want {
				t.Fatalf("api.write %+v, want the actor %s", writes, tt.want)
			}
			if tt.want != "anonymous" && (writes[0].Actor.Kind != "Proxy" || writes[0].Actor.Method != "proxy") {
				t.Errorf("actor %+v", writes[0].Actor)
			}
		})
	}
	var named bool
	for _, l := range e.logs.all() {
		if strings.Contains(l, `"principal"="proxy:alice@example.com"`) {
			named = true
		}
	}
	if !named {
		t.Error("no request line names proxy:alice@example.com")
	}
}

// Permissions per namespace: a user with operator in team-a and viewer
// in team-b. A namespace the user cannot read answers 404 as if nothing
// were there; a write the user may not make in a namespace they read
// answers 403 with the permission and the namespace.
func TestPermissionsPerNamespace(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice",
		authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}},
		authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-b"}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}})
	ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{authz.AllNamespaces}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)},
		cloudAccount("team-a", "cloud-a"), cloudAccount("team-b", "cloud-b"), robotAccount(),
		cloudHost("team-a", "cloud-a", "1"), cloudHost("team-b", "cloud-b", "2"), robotHost("2345678"))
	hostA, hostB := "/api/v1/hosts/team-a/"+cloudHost("team-a", "cloud-a", "1").Name, "/api/v1/hosts/team-b/"+cloudHost("team-b", "cloud-b", "2").Name
	hostDefault := "/api/v1/hosts/default/robot-main-2345678"
	for _, tt := range []struct {
		name, session, method, path string
		body                        any
		status                      int
		code, perm, ns              string
	}{
		{"read in team-a", "s-alice", http.MethodGet, hostA, nil, http.StatusOK, "", "", ""},
		{"read in team-b", "s-alice", http.MethodGet, hostB, nil, http.StatusOK, "", "", ""},
		{"read elsewhere", "s-alice", http.MethodGet, hostDefault, nil, http.StatusNotFound, CodeNotFound, "", ""},
		{"read an account elsewhere", "s-alice", http.MethodGet, "/api/v1/accounts/default/robot-main", nil, http.StatusNotFound, CodeNotFound, "", ""},
		{"patch in team-a", "s-alice", http.MethodPatch, hostA, map[string]any{"maintenance": true}, http.StatusOK, "", "", ""},
		{"patch in team-b", "s-alice", http.MethodPatch, hostB, map[string]any{"maintenance": true}, http.StatusForbidden, CodeForbidden, "hosts.update", "team-b"},
		{"patch elsewhere", "s-alice", http.MethodPatch, hostDefault, map[string]any{"maintenance": true}, http.StatusNotFound, CodeNotFound, "", ""},
		{"delete in team-a", "s-alice", http.MethodDelete, hostA, nil, http.StatusForbidden, CodeForbidden, "hosts.delete", "team-a"},
		{"sync in team-a", "s-alice", http.MethodPost, "/api/v1/accounts/team-a/cloud-a/sync", nil, http.StatusAccepted, "", "", ""},
		{"sync in team-b", "s-alice", http.MethodPost, "/api/v1/accounts/team-b/cloud-b/sync", nil, http.StatusForbidden, CodeForbidden, "accounts.sync", "team-b"},
		{"create an account", "s-alice", http.MethodPost, "/api/v1/accounts", map[string]any{"name": "x"}, http.StatusForbidden, CodeForbidden, "accounts.write", ""},
		{"list", "s-alice", http.MethodGet, "/api/v1/hosts", nil, http.StatusOK, "", "", ""},
		{"info", "s-alice", http.MethodGet, "/api/v1/info", nil, http.StatusOK, "", "", ""},
		{"user-admin reads no inventory", "s-carol", http.MethodGet, "/api/v1/hosts", nil, http.StatusForbidden, CodeForbidden, "inventory.read", ""},
		{"user-admin reads no host", "s-carol", http.MethodGet, hostDefault, nil, http.StatusNotFound, CodeNotFound, "", ""},
		{"user-admin has info", "s-carol", http.MethodGet, "/api/v1/info", nil, http.StatusOK, "", "", ""},
		{"no session", "", http.MethodGet, "/api/v1/hosts", nil, http.StatusUnauthorized, CodeUnauthorized, "", ""},
		{"unknown session", "s-nobody", http.MethodGet, "/api/v1/hosts", nil, http.StatusUnauthorized, authz.CodeSessionEnded, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			rec := e.as(tt.session, tt.method, tt.path, tt.body)
			if tt.code == "" {
				expectStatus(t, rec, tt.status)
				return
			}
			expectError(t, rec, tt.status, tt.code)
			d := decode[errorBody](t, rec).Error
			if d.Permission != tt.perm || d.Namespace != tt.ns {
				t.Errorf("permission %q namespace %q, want %q %q", d.Permission, d.Namespace, tt.perm, tt.ns)
			}
		})
	}
	e.t = t

	// The 404 of a namespace the user cannot read is the answer of an
	// object that does not exist.
	hidden := e.as("s-alice", http.MethodGet, hostDefault, nil)
	missing := e.as("s-root", http.MethodGet, "/api/v1/hosts/default/robot-main-9", nil)
	if got, want := decode[errorBody](t, hidden).Error.Message, strings.Replace(decode[errorBody](t, missing).Error.Message, "robot-main-9", "robot-main-2345678", 1); got != want {
		t.Errorf("hidden 404 %q, want %q", got, want)
	}
	// The session's request carries the reason of a 401.
	rec := e.as("s-nobody", http.MethodGet, "/api/v1/hosts", nil)
	if d := decode[errorBody](t, rec).Error; d.Reason != authz.ReasonRevoked {
		t.Errorf("reason %q, want revoked", d.Reason)
	}
	// Every refusal is recorded, the hidden ones too, with what they
	// lacked.
	var hiddenDenials int
	for _, ev := range e.audit.Named(audit.AccessDenied) {
		if ev.Details["status"] == "404" {
			hiddenDenials++
			if ev.Details["permission"] == "" || ev.Details["namespace"] != "default" || ev.Actor.Name == "" || ev.Actor.SessionID == "" {
				t.Errorf("access.denied of a 404: %+v", ev)
			}
		}
	}
	if hiddenDenials != 5 {
		t.Errorf("%d access.denied events of a 404, want 5", hiddenDenials)
	}
}

// require checks what a route's permission does not cover.
func TestRequire(t *testing.T) {
	e := newEnv(t)
	p := &authz.Principal{Name: "user:alice", Kind: authz.KindUser}
	p.SetGrants(authz.Grants{Roles: []authz.RoleGrant{
		{Role: authz.RoleOperator, Namespaces: []string{"team-a"}},
		{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}},
	}})
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r = r.WithContext(authz.WithPrincipal(r.Context(), p))
	for _, tt := range []struct {
		perm   authz.Permission
		ns     string
		status int
	}{
		{authz.HostsOperate, "team-a", 0},
		{authz.HostsForce, "team-a", http.StatusForbidden},
		{authz.HostsOperate, "team-b", http.StatusNotFound},
		{authz.AccessManage, "", 0},
		{authz.AccessManage, "team-a", 0},
		{authz.InventoryRead, "", http.StatusForbidden},
		{authz.InventoryRead, "*", http.StatusForbidden},
	} {
		err := e.srv.require(r, tt.perm, tt.ns)
		if tt.status == 0 {
			if err != nil {
				t.Errorf("require(%s, %q): %v", tt.perm, tt.ns, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("require(%s, %q) passed, want %d", tt.perm, tt.ns, tt.status)
			continue
		}
		ae := asAPIError(err)
		if ae.Status != tt.status || ae.denial == nil || ae.denial.permission != tt.perm {
			t.Errorf("require(%s, %q) = %+v, want %d", tt.perm, tt.ns, ae, tt.status)
		}
		if tt.status == http.StatusNotFound && (ae.Permission != "" || ae.Namespace != "") {
			t.Errorf("the 404 shows what it lacks: %+v", ae)
		}
		if tt.status == http.StatusForbidden && ae.Permission != string(tt.perm) {
			t.Errorf("the 403 does not name the permission: %+v", ae)
		}
	}
	// Without a principal, nothing is held.
	if err := e.srv.require(httptest.NewRequest(http.MethodGet, "/", nil), authz.InventoryRead, "team-a"); err == nil || asAPIError(err).Status != http.StatusNotFound {
		t.Errorf("require without a principal: %v", err)
	}
}

// Every write to accounts and hosts by a principal is recorded as
// api.write, whatever its outcome; reads only with audit.reads.
func TestRequestsAudited(t *testing.T) {
	cfg := &testConfig{}
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthConfig = cfg }}, robotAccount(), robotHost("2345678"))
	expectStatus(t, e.admin(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil), http.StatusAccepted)
	expectStatus(t, e.do(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", viewerToken, nil), http.StatusForbidden)
	expectStatus(t, e.admin(http.MethodDelete, "/api/v1/hosts/default/nothing", nil), http.StatusNotFound)
	expectStatus(t, e.admin(http.MethodGet, "/api/v1/hosts", nil), http.StatusOK)
	// No principal, no api.write: the failure is auth.token.failure's.
	expectStatus(t, e.do(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "wrong-token-0123456789-0123456789", nil), http.StatusUnauthorized)

	writes := e.audit.Named(audit.APIWrite)
	if len(writes) != 3 {
		t.Fatalf("%d api.write events, want 3: %+v", len(writes), writes)
	}
	w := writes[0]
	if w.Actor.Name != "token:admin" || w.Outcome != audit.Success || w.Details["status"] != "202" || w.Details["method"] != "POST" ||
		w.Target == nil || *w.Target != (audit.Target{Kind: "MeshiAccount", Namespace: "default", Name: "robot-main"}) || !w.Time.Equal(t0) || w.RequestID == "" {
		t.Errorf("api.write of the sync %+v", w)
	}
	if w := writes[1]; w.Actor.Name != "token:viewer" || w.Outcome != audit.Failure || w.Reason != CodeForbidden || w.Details["status"] != "403" {
		t.Errorf("api.write of the refused sync %+v", w)
	}
	if w := writes[2]; w.Outcome != audit.Failure || w.Reason != CodeNotFound || w.Target.Kind != "MeshiHost" || w.Target.Name != "nothing" {
		t.Errorf("api.write of the delete %+v", w)
	}
	if got := e.audit.Named(audit.APIRead); len(got) != 0 {
		t.Errorf("api.read without audit.reads: %+v", got)
	}

	cfg.set(parseConfig(t, "audit:\n  reads: true\n"))
	expectStatus(t, e.do(http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", viewerToken, nil), http.StatusOK)
	expectStatus(t, e.do(http.MethodGet, "/api/v1/openapi.yaml", "", nil), http.StatusOK)
	reads := e.audit.Named(audit.APIRead)
	if len(reads) != 1 || reads[0].Actor.Name != "token:viewer" || reads[0].Target.Kind != "MeshiHost" || reads[0].Outcome != audit.Success {
		t.Errorf("api.read events %+v", reads)
	}
}

// The request log names the request's ID, source address and principal,
// and the path without the query.
func TestRequestLog(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.TrustedProxies = []string{"10.0.0.0/8"} }})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/info?secret=MESHI-LEAK-query", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.50")
	req.Header.Set("Authorization", "Bearer "+viewerToken)
	expectStatus(t, serve(e, req), http.StatusOK)
	var line string
	for _, l := range e.logs.all() {
		if strings.Contains(l, `"request"`) {
			line = l
		}
		if strings.Contains(l, "MESHI-LEAK") || strings.Contains(l, viewerToken) {
			t.Errorf("a log line holds the query or the token: %s", l)
		}
	}
	for _, want := range []string{`"path"="/api/v1/info"`, `"status"=200`, `"principal"="token:viewer"`, `"address"="203.0.113.50"`, `"peer"="10.0.0.5"`, `"requestID"="`} {
		if !strings.Contains(line, want) {
			t.Errorf("request line %s lacks %s", line, want)
		}
	}
}

// A 503 auth_unavailable answers every request while the keyring or the
// cache cannot be read; its ERROR line comes at most once a minute, with
// the count of the ones held back, so a polling UI does not flood the
// log. Other server errors are logged each time.
func TestUnavailableLoggedOnceAMinute(t *testing.T) {
	unavailable := authz.AuthenticatorFunc(func(r *http.Request) (*authz.Principal, error) {
		switch r.Header.Get(sessionHeader) {
		case "":
			return nil, authz.ErrNoCredentials
		case "s-broken":
			return nil, io.ErrUnexpectedEOF
		}
		return nil, &authz.AuthError{Status: http.StatusServiceUnavailable, Code: authz.CodeAuthUnavailable, Message: "try again", RetryAfter: authz.UnavailableRetryAfter}
	})
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Authenticator = unavailable }})
	failed := func() []string {
		var out []string
		for _, l := range e.logs.all() {
			if strings.Contains(l, "API request failed") {
				out = append(out, l)
			}
		}
		return out
	}
	for range 5 {
		expectError(t, e.as("s-1", http.MethodGet, "/api/v1/info", nil), http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
		e.clock.Add(10 * time.Second)
	}
	if got := failed(); len(got) != 1 || !strings.Contains(got[0], `"skipped"=0`) {
		t.Fatalf("ERROR lines %q, want one", got)
	}
	e.clock.Add(20 * time.Second)
	expectError(t, e.as("s-1", http.MethodGet, "/api/v1/info", nil), http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	if got := failed(); len(got) != 2 || !strings.Contains(got[1], `"skipped"=4`) {
		t.Errorf("ERROR lines %q, want a second a minute later with skipped 4", got)
	}
	// Within that minute, every other server error has its line.
	for range 3 {
		expectError(t, e.as("s-broken", http.MethodGet, "/api/v1/info", nil), http.StatusInternalServerError, CodeInternal)
	}
	if got := failed(); len(got) != 5 || strings.Contains(got[4], `"skipped"`) {
		t.Errorf("ERROR lines %q, want one for each 500", got)
	}
}

// Options.Authenticator replaces the shared tokens: its answers are the
// API's, a 503 with Retry-After included.
func TestAuthenticatorOption(t *testing.T) {
	unavailable := authz.AuthenticatorFunc(func(r *http.Request) (*authz.Principal, error) {
		if r.Header.Get(sessionHeader) == "" {
			return nil, authz.ErrNoCredentials
		}
		return nil, &authz.AuthError{Status: http.StatusServiceUnavailable, Code: authz.CodeAuthUnavailable, Message: "try again", RetryAfter: authz.UnavailableRetryAfter}
	})
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Authenticator = unavailable }})
	rec := e.as("s-1", http.MethodGet, "/api/v1/info", nil)
	expectError(t, rec, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	if got := rec.Header().Get("Retry-After"); got != "30" {
		t.Errorf("Retry-After %q, want 30", got)
	}
	rec = e.do(http.MethodGet, "/api/v1/info", "", nil)
	expectError(t, rec, http.StatusUnauthorized, CodeUnauthorized)
	// The shared tokens are the authenticator's business now.
	expectError(t, e.do(http.MethodGet, "/api/v1/info", adminToken, nil), http.StatusUnauthorized, CodeUnauthorized)
}
