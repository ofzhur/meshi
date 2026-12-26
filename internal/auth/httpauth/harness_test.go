// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	meshiv1alpha1 "github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
	"github.com/ofzhur/meshi/internal/auth/idp/oidc"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

const (
	testNS = "meshi-system"
	// publicHTTPS and publicHTTP are the two kinds of publicURL.
	publicHTTPS = "https://meshi.example.com"
	publicHTTP  = "http://localhost:5173"

	adminToken  = "MESHI-LEAK-admin-token-for-httpauth-tests-0123456789"
	viewerToken = "MESHI-LEAK-viewer-token-for-httpauth-tests-01234567"
)

// fakeClock is the tests' clock of sessions, cookies and throttles.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.Add(d)
	return nil
}

// logBuffer keeps every log line of a test.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.b.WriteString(prefix + " " + args + "\n")
	}, funcr.Options{Verbosity: 10})
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// tokenSource is a token.Source in memory.
type tokenSource struct {
	tokens map[authz.Role]string
	away   atomic.Bool // it cannot be read
}

func (s *tokenSource) Read(_ context.Context, role authz.Role, known string) ([]byte, string, error) {
	if s.away.Load() {
		return nil, "", token.ErrUnavailable
	}
	v, ok := s.tokens[role]
	if !ok {
		return nil, "", fs.ErrNotExist
	}
	if known == "1" {
		return nil, "1", nil
	}
	return []byte(v), "1", nil
}

func (s *tokenSource) Where(role authz.Role) string { return "memory/" + string(role) }
func (s *tokenSource) What() string                 { return "token" }

// configSource is an apiserver.ConfigSource that hands out one
// configuration.
type configSource struct{ c *config.Config }

func (s configSource) Subscribe(fn func(*config.Config)) { fn(s.c) }

// fakeProviders are built providers, all ready.
type fakeProviders struct {
	order []string
	m     map[string]idp.Provider
	down  map[string]bool
}

func (f *fakeProviders) Provider(id string) (idp.Provider, error) {
	p, ok := f.m[id]
	switch {
	case !ok:
		return nil, idp.ErrUnknownProvider
	case f.down[id]:
		return nil, &idp.Error{Code: authz.SignInProviderUnavailable, Message: "discovery failed"}
	}
	return p, nil
}

func (f *fakeProviders) Status() []idp.ProviderStatus {
	var out []idp.ProviderStatus
	for _, id := range f.order {
		out = append(out, idp.ProviderStatus{ID: id, DisplayName: "Provider " + id, Icon: config.IconKey, Ready: !f.down[id]})
	}
	return out
}

// options of a harness.
type options struct {
	publicURL   string // "" for none
	mfaRequired bool
	uiSignIn    *bool
	noLocal     bool
	// noRing starts without a keyring, as a replica whose secret store
	// does not answer.
	noRing bool
	// noTokens starts with shared tokens that cannot be read.
	noTokens bool
	// racingWriter writes every new MeshiUser once right after it is
	// made, as the access summary does: the creator's copy is stale.
	racingWriter bool
}

// harness is one replica of meshi with the sign-in service behind the
// API server's pipeline, against a fake API server, two fake identity
// providers (corp and strict) and a memory secret store.
type harness struct {
	t        *testing.T
	ctx      context.Context
	clock    *fakeClock
	api      client.WithWatch
	store    *memory.Store
	ring     *keyring.Keyring
	sessions *session.Store
	throttle *token.Throttle
	source   *tokenSource
	tokens   *token.Authenticator
	authz    *authz.BindingAuthorizer
	local    *local.Service
	provs    *fakeProviders
	corp     *oidctest.Server
	strict   *oidctest.Server
	rec      *audit.MemoryRecorder
	logs     *logBuffer
	cfg      *config.Config
	svc      *Service
	handler  http.Handler

	// beforePatch and beforeDelete, when set, run before a MeshiUser is
	// patched and deleted, on a client that does not run them: what
	// somebody else writes at that moment.
	beforePatch, beforeDelete func(c client.Client, key client.ObjectKey) error

	// secrets must never be in a log line or an audit event.
	mu      sync.Mutex
	secrets []string
}

// authYAML is the auth.yaml of the tests.
func authYAML(o options, corpIssuer, strictIssuer string) string {
	var b strings.Builder
	b.WriteString("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\n")
	if o.publicURL == "" {
		return b.String()
	}
	fmt.Fprintf(&b, "publicURL: %s\n", o.publicURL)
	if o.uiSignIn != nil {
		fmt.Fprintf(&b, "tokens: {uiSignIn: %v}\n", *o.uiSignIn)
	}
	fmt.Fprintf(&b, "local:\n  enabled: %v\n  mfa: {required: %v}\n", !o.noLocal, o.mfaRequired)
	fmt.Fprintf(&b, `identityProviders:
  - id: corp
    displayName: Example Corp
    oidc: {issuer: %q, emailVerified: required, restrictedByProvider: true}
    clientID: meshi
    clientSecretRef: {name: corp-oidc, key: clientSecret}
    logout: provider
  - id: strict
    displayName: Strict Corp
    oidc: {issuer: %q, allowedGroups: [meshi-users]}
    requireMFA: true
    clientID: meshi
    clientSecretRef: {name: strict-oidc, key: clientSecret}
roleBindings:
  - name: corp-admins
    role: admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-admins}, {kind: Group, provider: strict, name: meshi-admins}]
  - name: user-admins
    role: user-admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-admins}, {kind: User, name: root}]
  - name: viewers
    role: viewer
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-viewers}, {kind: Email, provider: corp, name: dave@example.net}, {kind: Group, provider: strict, name: meshi-users}, {kind: User, name: vera}]
`, corpIssuer, strictIssuer)
	return b.String()
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := meshiv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func newHarness(t *testing.T, o options) *harness {
	t.Helper()
	h := &harness{
		t:     t,
		ctx:   context.Background(),
		clock: &fakeClock{now: time.Now().UTC().Truncate(time.Second)},
		store: memory.New(secrets.Kubernetes),
		rec:   &audit.MemoryRecorder{},
		logs:  &logBuffer{},
	}
	h.secret(adminToken, viewerToken)
	var uids atomic.Int64
	h.api = fake.NewClientBuilder().WithScheme(newScheme(t)).
		WithStatusSubresource(&authv1alpha1.MeshiSession{}, &authv1alpha1.MeshiUser{}).
		WithIndex(&authv1alpha1.MeshiSession{}, session.HolderIndex, session.HolderValues).
		WithIndex(&authv1alpha1.MeshiUser{}, ExternalIndex, ExternalValues).
		WithIndex(&authv1alpha1.MeshiUser{}, PinnedEmailIndex, PinnedEmailValues).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*authv1alpha1.MeshiUser); ok && h.beforePatch != nil {
					if err := h.beforePatch(c, client.ObjectKeyFromObject(obj)); err != nil {
						return err
					}
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*authv1alpha1.MeshiUser); ok && h.beforeDelete != nil {
					if err := h.beforeDelete(c, client.ObjectKeyFromObject(obj)); err != nil {
						return err
					}
				}
				return c.Delete(ctx, obj, opts...)
			},
			// The API server gives every object a UID and a creation
			// time; the fake does not.
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetUID() == "" {
					obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uids.Add(1))))
				}
				if ts := obj.GetCreationTimestamp(); ts.IsZero() {
					obj.SetCreationTimestamp(metav1.NewTime(h.clock.Now()))
				}
				if err := c.Create(ctx, obj, opts...); err != nil || !o.racingWriter {
					return err
				}
				if _, ok := obj.(*authv1alpha1.MeshiUser); !ok {
					return nil
				}
				other := &authv1alpha1.MeshiUser{}
				if err := c.Get(ctx, client.ObjectKeyFromObject(obj), other); err != nil {
					return err
				}
				other.Status.Access = "written by the access summary"
				return c.Status().Update(ctx, other)
			},
		}).Build()

	// Two fake providers: corp, and strict with a group restriction and
	// MFA required.
	people := oidctest.People(oidctest.Generic)
	h.corp = oidctest.Start(t, oidctest.Options{Identities: people, TokenPrefix: "MESHI-LEAK-corp-"})
	strictPeople := oidctest.People(oidctest.Generic)
	for i := range strictPeople {
		if strictPeople[i].Name == "dave" {
			strictPeople[i].AMR = []string{"pwd", "otp"}
		}
	}
	h.strict = oidctest.Start(t, oidctest.Options{Identities: strictPeople, TokenPrefix: "MESHI-LEAK-strict-"})

	cfg, err := config.Parse([]byte(authYAML(o, h.corp.Issuer(), h.strict.Issuer())))
	if err != nil {
		t.Fatalf("auth.yaml: %v\n%s", err, authYAML(o, h.corp.Issuer(), h.strict.Issuer()))
	}
	h.cfg = cfg
	h.provs = &fakeProviders{m: map[string]idp.Provider{}, down: map[string]bool{}}
	for i := range cfg.Providers {
		rp := cfg.Providers[i]
		fk := map[string]*oidctest.Server{"corp": h.corp, "strict": h.strict}[rp.ID]
		p, err := oidc.Build(h.ctx, idp.BuildOptions{Provider: &rp, ClientSecret: fk.ClientSecret, HTTPClient: fk.Client()})
		if err != nil {
			t.Fatalf("building provider %s: %v", rp.ID, err)
		}
		h.provs.order = append(h.provs.order, rp.ID)
		h.provs.m[rp.ID] = p
	}

	h.ring = keyring.New(keyring.Options{Store: h.store, Now: h.clock.Now})
	if !o.noRing {
		if err := h.ring.Load(h.ctx); err != nil {
			t.Fatal(err)
		}
	}
	h.source = &tokenSource{tokens: map[authz.Role]string{authz.RoleAdmin: adminToken, authz.RoleViewer: viewerToken}}
	h.source.away.Store(o.noTokens)
	tokenStore := token.NewStore(token.Options{Source: h.source, Now: h.clock.Now, Log: h.logs.logger(), Recorder: h.rec})
	h.throttle = token.NewThrottle(token.ThrottleOptions{Limit: 30, Now: h.clock.Now, Recorder: h.rec, Log: h.logs.logger()})
	h.tokens = token.NewAuthenticator(token.AuthenticatorOptions{
		Store: tokenStore, Throttle: h.throttle, Origin: apiserver.RequestOrigin, Recorder: h.rec, Log: h.logs.logger(), Now: h.clock.Now,
	})
	h.sessions = session.NewStore(session.Options{
		Namespace: testNS, Client: h.api, APIReader: h.api, Keys: h.ring, Tokens: tokenStore,
		Recorder: h.rec, Log: h.logs.logger(), Now: h.clock.Now,
	})
	h.authz = authz.NewBindingAuthorizer(testNS, h.clock.Now)
	h.authz.SetConfiguration(cfg.Bindings(), cfg.ProviderRules())
	if !o.noLocal {
		ls, err := local.New(local.Options{
			Namespace: testNS, Client: h.api, APIReader: h.api, Secrets: h.store,
			Sealer:   local.StepCookie(h.sessions.Sealer(), func() string { return CookieName(session.StepCookie, h.cfg) }),
			Throttle: h.throttle, Bindings: h.authz, NameKey: h.ring, Recorder: h.rec, Log: h.logs.logger(),
			Now: h.clock.Now, Sleep: h.clock.Sleep, MinAnswerTime: -1,
			Hash: password.Options{Argon2: &password.Argon2Params{Memory: 8, Time: 1, Threads: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := ls.SetConfig(cfg); err != nil {
			t.Fatal(err)
		}
		h.local = ls
	}
	h.svc, err = New(Options{
		Namespace: testNS, Client: h.api, APIReader: h.api, Sessions: h.sessions, Tokens: h.tokens,
		Throttle: h.throttle, Bindings: h.authz, Providers: h.provs, Local: h.local, NameKey: h.ring,
		Recorder: h.rec, Origin: apiserver.RequestOrigin, Log: h.logs.logger(), Now: h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.svc.SetConfig(cfg)
	var routes []apiserver.Route
	for _, r := range h.svc.Routes() {
		routes = append(routes, apiserver.Route(r))
	}
	srv, err := apiserver.New(apiserver.Options{
		Client: h.api, Tokens: h.tokens, Throttle: h.throttle, Authenticator: h.svc.Authenticator(),
		Authorizer: h.authz, AuthRoutes: routes, AuthConfig: configSource{cfg}, Recorder: h.rec, Log: h.logs.logger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = srv.Handler()
	t.Cleanup(h.checkNoLeaks)
	return h
}

// secret adds values that must never be logged or recorded.
func (h *harness) secret(values ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range values {
		if v != "" {
			h.secrets = append(h.secrets, v)
		}
	}
}

// checkNoLeaks fails the test when a token, password, code, cookie value,
// state or nonce is in a log line or an audit event.
func (h *harness) checkNoLeaks() {
	h.secret(h.corp.IssuedSecrets()...)
	h.secret(h.strict.IssuedSecrets()...)
	events, err := json.Marshal(h.rec.Events())
	if err != nil {
		h.t.Fatal(err)
	}
	logs := h.logs.String()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.secrets {
		if strings.Contains(logs, s) {
			h.t.Errorf("a secret value (%d bytes) is in the logs", len(s))
		}
		if bytes.Contains(events, []byte(s)) {
			h.t.Errorf("a secret value (%d bytes) is in an audit event", len(s))
		}
	}
	if strings.Contains(logs, "MESHI-LEAK") || bytes.Contains(events, []byte("MESHI-LEAK")) {
		h.t.Errorf("a MESHI-LEAK marker is in the logs or audit events")
	}
}

// browser is one browser: its cookies for meshi, and where it is.
type browser struct {
	h       *harness
	host    string // the Host it sends; publicURL's by default
	scheme  string
	cookies map[string]string
	// header is sent with every request.
	header http.Header
	// page is the value of the page (PageHeader), which it keeps and sends
	// as the UI does.
	page string
	// factor is the ticket of a second factor proved again (FactorHeader),
	// which the page of the UI keeps in its memory.
	factor string
	// handler takes its requests; nil is the harness's.
	handler http.Handler
}

func (h *harness) browser() *browser {
	u, _ := url.Parse(h.cfg.File.PublicURL)
	b := &browser{h: h, host: "meshi.example.com", scheme: "https", cookies: map[string]string{}, header: http.Header{}}
	if u != nil && u.Host != "" {
		b.host, b.scheme = u.Host, u.Scheme
	}
	return b
}

// do sends a request through the API server's pipeline and keeps the
// cookies the answer sets.
func (b *browser) do(method, target string, body any, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	b.h.t.Helper()
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			b.h.t.Fatal(err)
		}
		rd = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, b.scheme+"://"+b.host+target, rd)
	req.RemoteAddr = "192.0.2.10:40000"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set(apiserver.CSRFHeader, "1")
	}
	for k, vs := range b.header {
		req.Header[k] = vs
	}
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	if b.page != "" {
		req.Header.Set(PageHeader, b.page)
	}
	if b.factor != "" {
		req.Header.Set(FactorHeader, b.factor)
	}
	for _, m := range mutate {
		m(req)
	}
	rr := httptest.NewRecorder()
	handler := b.handler
	if handler == nil {
		handler = b.h.handler
	}
	handler.ServeHTTP(rr, req)
	for _, c := range rr.Result().Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c.Value
		b.h.secret(c.Value)
	}
	if v := rr.Header().Get(PageHeader); v != "" {
		b.page = v
		b.h.secret(v)
	}
	var tickets struct {
		FactorTicket
		Factor FactorTicket `json:"factor"`
	}
	if json.Unmarshal(rr.Body.Bytes(), &tickets) == nil {
		b.h.secret(tickets.Ticket, tickets.Factor.Ticket)
	}
	return rr
}

func (b *browser) get(target string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	return b.do(http.MethodGet, target, nil, mutate...)
}

func (b *browser) post(target string, body any, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	return b.do(http.MethodPost, target, body, mutate...)
}

// sessionCookie is the browser's session cookie value.
func (b *browser) sessionCookie() string {
	return b.cookies[CookieName(session.SessionCookie, b.h.cfg)]
}

// crossSite makes a request the one a browser sends on a cross-site
// navigation, such as a provider's redirect back: without the
// SameSite=Strict cookies (session and step), with the Lax login cookie.
func crossSite(b *browser) func(*http.Request) {
	return func(r *http.Request) {
		strict := map[string]bool{
			CookieName(session.SessionCookie, b.h.cfg): true,
			CookieName(session.StepCookie, b.h.cfg):    true,
		}
		cookies := r.Cookies()
		r.Header.Del("Cookie")
		for _, c := range cookies {
			if !strict[c.Name] {
				r.AddCookie(c)
			}
		}
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	}
}

// apiError is an error answer's body.
type apiError struct {
	Error struct {
		Code       string               `json:"code"`
		Message    string               `json:"message"`
		Reason     string               `json:"reason"`
		Permission string               `json:"permission"`
		Rules      []password.Violation `json:"rules"`
	} `json:"error"`
}

// expectError checks an error answer's status and code.
func expectError(t *testing.T, rr *httptest.ResponseRecorder, status int, code string) apiError {
	t.Helper()
	var e apiError
	if rr.Code != status {
		t.Fatalf("status %d, want %d: %s", rr.Code, status, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &e); err != nil {
		t.Fatalf("the answer is not an error body: %v: %s", err, rr.Body.String())
	}
	if e.Error.Code != code {
		t.Fatalf("code %q, want %q: %s", e.Error.Code, code, rr.Body.String())
	}
	return e
}

// decode decodes a 200 answer.
func decode[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %s: %v", rr.Body.String(), err)
	}
	return v
}

// redirect checks a 302 and returns its Location.
func redirect(t *testing.T, rr *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	if rr.Code != http.StatusFound {
		t.Fatalf("status %d, want 302: %s", rr.Code, rr.Body.String())
	}
	u, err := url.Parse(rr.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// providerSignIn runs a provider sign-in in b as name and returns the
// callback's answer.
func (b *browser) providerSignIn(provider, name, query string) *httptest.ResponseRecorder {
	b.h.t.Helper()
	cb := b.authorize(provider, name, query)
	return b.get(cb.RequestURI())
}

// authorize starts a provider sign-in in b and lets the fake approve it
// as name; it returns the URL the provider sends the browser back to.
func (b *browser) authorize(provider, name, query string) *url.URL {
	b.h.t.Helper()
	start := b.get("/auth/login/" + provider + query)
	loc := redirect(b.h.t, start)
	b.h.secret(loc.Query().Get("state"), loc.Query().Get("nonce"))
	fk := map[string]*oidctest.Server{"corp": b.h.corp, "strict": b.h.strict}[provider]
	cb, err := fk.Authorize(b.h.ctx, loc.String(), name)
	if err != nil {
		b.h.t.Fatalf("authorizing as %s: %v", name, err)
	}
	return cb
}

// user reads a MeshiUser; nil when there is none.
func (h *harness) user(name string) *authv1alpha1.MeshiUser {
	h.t.Helper()
	u := &authv1alpha1.MeshiUser{}
	if err := h.api.Get(h.ctx, client.ObjectKey{Namespace: testNS, Name: name}, u); err != nil {
		return nil
	}
	return u
}

// users lists the MeshiUsers.
func (h *harness) users() []authv1alpha1.MeshiUser {
	h.t.Helper()
	var l authv1alpha1.MeshiUserList
	if err := h.api.List(h.ctx, &l, client.InNamespace(testNS)); err != nil {
		h.t.Fatal(err)
	}
	return l.Items
}

// sessionRecords lists the MeshiSessions.
func (h *harness) sessionRecords() []authv1alpha1.MeshiSession {
	h.t.Helper()
	var l authv1alpha1.MeshiSessionList
	if err := h.api.List(h.ctx, &l, client.InNamespace(testNS)); err != nil {
		h.t.Fatal(err)
	}
	return l.Items
}

// localUser makes a local user with a password that need not change.
func (h *harness) localUser(name, pw string) *authv1alpha1.MeshiUser {
	h.t.Helper()
	h.secret(pw)
	u := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS, Finalizers: []string{authv1alpha1.FinalizerCredentials}},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal, DisplayName: strings.ToUpper(name)},
	}
	if err := h.api.Create(h.ctx, u); err != nil {
		h.t.Fatal(err)
	}
	hash, err := h.local.Hasher().Hash(h.ctx, pw)
	if err != nil {
		h.t.Fatal(err)
	}
	ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem(u.UID))
	if _, err := h.store.Create(h.ctx, ref, map[string][]byte{password.Key: []byte(hash)}, secrets.UserOwner(testNS, name, u.UID)); err != nil {
		h.t.Fatal(err)
	}
	now := metav1.NewTime(h.clock.Now())
	u.Status.State = authv1alpha1.UserActive
	u.Status.Password = &authv1alpha1.PasswordStatus{ChangedAt: &now}
	u.Status.CredentialGeneration = 1
	if err := h.api.Status().Update(h.ctx, u); err != nil {
		h.t.Fatal(err)
	}
	return u
}

// events are the audit events of a name.
func (h *harness) events(name string) []audit.Event { return h.rec.Named(name) }
