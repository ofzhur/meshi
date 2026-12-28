// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/session/ulid"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/inprocess"
)

func ptr[T any](v T) *T { return &v }

func TestReturnPath(t *testing.T) {
	long := "/" + strings.Repeat("a", MaxReturnLength)
	for _, tc := range []struct{ in, want string }{
		{"", "/"},
		{"/", "/"},
		{"/hosts", "/hosts"},
		{"/hosts/", "/hosts/"},
		{"/hosts?ns=lab&q=a/b", "/hosts?ns=lab&q=a/b"},
		{"/hosts#top", "/hosts#top"},
		{"/a/./b/../c", "/a/c"},
		{"/.//example.com", "/example.com"},
		{"/..//example.com", "/example.com"},
		{"/a//b", "/a/b"},
		{"//example.com", "/"},
		{"/\\example.com", "/"},
		{"/a\\b", "/"},
		{"https://example.com/", "/"},
		{"javascript:alert(1)", "/"},
		{"hosts", "/"},
		{"/a\tb", "/"},
		{"/\t/example.com", "/"},
		{"/a\nb", "/"},
		{"/a\x00b", "/"},
		{"/a\u0085b", "/"},
		{"/\xff", "/"},
		{long, "/"},
		{long[:MaxReturnLength], long[:MaxReturnLength]},
		{"/%2F%2Fexample.com", "/%2F%2Fexample.com"},
	} {
		if got := ReturnPath(tc.in); got != tc.want {
			t.Errorf("ReturnPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUserNameCandidates(t *testing.T) {
	got := userNameCandidates("corp", "Bob@Example.com", "subject-1")
	if got[0] != "corp-bob-example-com" {
		t.Errorf("first name %q, want corp-bob-example-com", got[0])
	}
	for i, n := range got {
		if len(n) > 63 || strings.HasSuffix(n, "-") || n != strings.ToLower(n) {
			t.Errorf("name %d %q is no DNS label", i, n)
		}
	}
	if !strings.HasPrefix(got[1], "corp-bob-example-com-") || len(got[1]) != len(got[0])+5 {
		t.Errorf("second name %q", got[1])
	}
	if other := userNameCandidates("corp", "Bob@Example.com", "subject-2"); other[1] == got[1] {
		t.Errorf("the suffix does not depend on the subject")
	}
	long := userNameCandidates("corp", strings.Repeat("x", 100), "s")
	for _, n := range long {
		if len(n) > 63 {
			t.Errorf("name %q is longer than 63", n)
		}
	}
	if n := userNameCandidates("corp", "---", "s")[0]; n != "corp-user" {
		t.Errorf("empty user name gives %q", n)
	}
}

// signedInWithToken signs b in with the admin token.
func signedInWithToken(t *testing.T, b *browser, tok string) Session {
	t.Helper()
	return decode[Session](t, b.post("/api/v1/auth/login/token", map[string]string{"token": tok}))
}

func TestCookieAttributes(t *testing.T) {
	for _, tc := range []struct {
		publicURL, session, login, step string
		secure                          bool
	}{
		{publicHTTPS, "__Host-meshi-session", "__Host-meshi-login", "__Host-meshi-step", true},
		{publicHTTP, "meshi-session", "meshi-login", "meshi-step", false},
	} {
		t.Run(tc.publicURL, func(t *testing.T) {
			h := newHarness(t, options{publicURL: tc.publicURL})
			b := h.browser()
			rr := b.post("/api/v1/auth/login/token", map[string]string{"token": adminToken})
			if rr.Code != http.StatusOK {
				t.Fatalf("token sign-in: %d %s", rr.Code, rr.Body.String())
			}
			c := findCookie(t, rr, tc.session)
			if c.Secure != tc.secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.MaxAge != 0 {
				t.Errorf("session cookie %+v", c)
			}
			if raw := rr.Header().Get("Set-Cookie"); strings.Contains(raw, "Max-Age") || strings.Contains(raw, "Expires") {
				t.Errorf("the session cookie has a lifetime: %s", raw)
			}
			if !strings.HasPrefix(c.Value, "v1.s-") {
				t.Errorf("session cookie value is not v1.<name>.<secret>")
			}
			if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control %q", cc)
			}

			start := b.get("/auth/login/corp?return=/hosts")
			redirect(t, start)
			lc := findCookie(t, start, tc.login)
			if lc.Secure != tc.secure || !lc.HttpOnly || lc.SameSite != http.SameSiteLaxMode || lc.Path != "/" || lc.MaxAge != 600 {
				t.Errorf("login cookie %+v", lc)
			}

			b2 := h.browser()
			h.localUser("rita", "Rita-pass-1234567")
			rr = b2.post("/api/v1/auth/login/password", map[string]string{"username": "rita", "password": "Rita-pass-1234567"})
			if rr.Code != http.StatusOK {
				t.Fatalf("password step: %d %s", rr.Code, rr.Body.String())
			}
			// Done at once: the step cookie is cleared.
			sc := findCookie(t, rr, tc.step)
			if sc.MaxAge >= 0 || sc.SameSite != http.SameSiteStrictMode || sc.Secure != tc.secure {
				t.Errorf("step cookie %+v", sc)
			}

			out := b.post("/api/v1/auth/logout", nil)
			if out.Code != http.StatusOK {
				t.Fatalf("logout: %d %s", out.Code, out.Body.String())
			}
			for _, name := range []string{tc.session, tc.login, tc.step} {
				if c := findCookie(t, out, name); c.MaxAge >= 0 || c.Value != "" {
					t.Errorf("logout does not expire %s: %+v", name, c)
				}
			}
			if out.Header().Get("Clear-Site-Data") != "" {
				t.Errorf("logout sends Clear-Site-Data")
			}
		})
	}
}

func findCookie(t *testing.T, rr *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range rr.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no cookie %s in %v", name, rr.Header().Values("Set-Cookie"))
	return nil
}

func TestTokenSignIn(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	s := signedInWithToken(t, b, adminToken)
	if s.Principal.Name != "token:admin" || s.Principal.Method != "token" || s.Session == nil || !s.Session.Current {
		t.Fatalf("answer %+v", s)
	}
	if s.Principal.AuthTime == nil || s.Session.ExpiresAt.Sub(*s.Principal.AuthTime) != 8*time.Hour {
		t.Errorf("auth time %v, expires %v", s.Principal.AuthTime, s.Session.ExpiresAt)
	}
	if !slices.Contains(s.Permissions["*"], string(authz.InventoryRead)) || slices.Contains(s.Permissions["*"], string(authz.AccessManage)) {
		t.Errorf("permissions %v", s.Permissions)
	}
	if b.sessionCookie() == "" {
		t.Fatal("no session cookie")
	}
	for _, name := range []string{audit.LoginSuccess, audit.TokenSession, audit.SessionCreated} {
		if len(h.events(name)) != 1 {
			t.Errorf("%d %s events, want 1", len(h.events(name)), name)
		}
	}
	if e := h.events(audit.LoginSuccess)[0]; e.Details["method"] != "token" || e.Actor.Name != "token:admin" || e.Actor.SessionID == "" {
		t.Errorf("login event %+v", e)
	}

	// The session answers GET /api/v1/session; no token is sent.
	got := decode[Session](t, b.get("/api/v1/session"))
	if got.Principal.Name != "token:admin" || got.Session == nil || got.Session.Name != s.Session.Name {
		t.Errorf("GET /session %+v", got)
	}

	// A wrong token is a 401 invalid_token, recorded.
	before := counter(t, "meshi_auth_failures_total", map[string]string{"method": "token", "reason": "invalid_token"})
	e := expectError(t, h.browser().post("/api/v1/auth/login/token", map[string]string{"token": "MESHI-LEAK-not-a-token-at-all-0123456789"}), 401, authz.CodeInvalidToken)
	if !strings.HasPrefix(e.Error.Message, "Sign-in failed.") {
		t.Errorf("message %q", e.Error.Message)
	}
	h.secret("MESHI-LEAK-not-a-token-at-all-0123456789")
	if f := h.events(audit.LoginFailure); len(f) != 1 || f[0].Reason != authz.CodeInvalidToken || f[0].Details["method"] != "token" {
		t.Errorf("failure events %+v", f)
	}
	if after := counter(t, "meshi_auth_failures_total", map[string]string{"method": "token", "reason": "invalid_token"}); after != before+1 {
		t.Errorf("meshi_auth_failures_total went from %v to %v", before, after)
	}

	// A POST without the CSRF header is refused before the handler.
	rr := h.browser().post("/api/v1/auth/login/token", map[string]string{"token": adminToken}, func(r *http.Request) { r.Header.Del("X-Meshi-CSRF") })
	expectError(t, rr, http.StatusForbidden, authz.CodeCSRFHeaderMissing)
	// So is one from another site.
	rr = h.browser().post("/api/v1/auth/login/token", map[string]string{"token": adminToken}, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Origin", "https://evil.example.net")
	})
	if rr.Code != http.StatusForbidden {
		t.Errorf("a cross-site token sign-in: %d", rr.Code)
	}
}

func TestTokenSignInOff(t *testing.T) {
	t.Run("no publicURL", func(t *testing.T) {
		h := newHarness(t, options{noLocal: true})
		expectError(t, h.browser().post("/api/v1/auth/login/token", map[string]string{"token": adminToken}), 404, "not_found")
		m := decode[AuthMethods](t, h.browser().get("/api/v1/auth/methods"))
		if m.Sessions || !m.Tokens || m.PublicURL != "" || len(m.IdentityProviders) != 0 || m.Local != nil {
			t.Errorf("methods %+v", m)
		}
	})
	t.Run("another host", func(t *testing.T) {
		h := newHarness(t, options{publicURL: publicHTTPS})
		b := h.browser()
		b.host = "meshi.internal:8080"
		expectError(t, b.post("/api/v1/auth/login/token", map[string]string{"token": adminToken}), 404, "not_found")
		m := decode[AuthMethods](t, b.get("/api/v1/auth/methods"))
		if m.Sessions || !m.Tokens || m.PublicURL != publicHTTPS || len(m.IdentityProviders) != 0 {
			t.Errorf("methods %+v", m)
		}
	})
	t.Run("uiSignIn false", func(t *testing.T) {
		h := newHarness(t, options{publicURL: publicHTTPS, uiSignIn: ptr(false)})
		expectError(t, h.browser().post("/api/v1/auth/login/token", map[string]string{"token": adminToken}), 404, "not_found")
		m := decode[AuthMethods](t, h.browser().get("/api/v1/auth/methods"))
		if !m.Sessions || m.Tokens {
			t.Errorf("methods %+v", m)
		}
	})
}

func TestMethods(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	h.provs.down["strict"] = true
	m := decode[AuthMethods](t, h.browser().get("/api/v1/auth/methods"))
	if !m.Sessions || !m.Tokens || m.PublicURL != publicHTTPS {
		t.Errorf("methods %+v", m)
	}
	if m.Local == nil || m.Local.MinLength != 12 || m.Local.Composition != "letters-and-digits" {
		t.Errorf("local %+v", m.Local)
	}
	want := []ProviderButton{
		{ID: "corp", DisplayName: "Provider corp", Icon: "key", Available: true, LoginURL: "/auth/login/corp"},
		{ID: "strict", DisplayName: "Provider strict", Icon: "key", Available: false, LoginURL: "/auth/login/strict"},
	}
	if !slices.Equal(m.IdentityProviders, want) {
		t.Errorf("buttons %+v", m.IdentityProviders)
	}
}

func TestPrecedence(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	signedInWithToken(t, b, adminToken)

	// An Authorization header wins over the cookie.
	got := decode[Session](t, b.get("/api/v1/session", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+viewerToken) }))
	if got.Principal.Name != "token:viewer" || got.Session != nil {
		t.Errorf("with a bearer token: %+v", got.Principal)
	}
	// Another scheme is a 401, the cookie notwithstanding.
	expectError(t, b.get("/api/v1/session", func(r *http.Request) { r.Header.Set("Authorization", "Basic YWRtaW46YWRtaW4=") }), 401, authz.CodeInvalidToken)
	// The cookie is not read on another host.
	b.host = "meshi.internal"
	expectError(t, b.get("/api/v1/session"), 401, authz.CodeUnauthorized)
	// Nor without publicURL... on publicURL's host with another port it
	// is (cookies ignore ports).
	b.host = "meshi.example.com:8443"
	if got := decode[Session](t, b.get("/api/v1/session")); got.Principal.Name != "token:admin" {
		t.Errorf("on another port: %+v", got.Principal)
	}
}

func TestSessionCookieFailures(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	signedInWithToken(t, b, adminToken)
	name := CookieName(session.SessionCookie, h.cfg)
	good := b.cookies[name]
	forged := good[:len(good)-4] + "AAAA"
	h.secret(forged)
	b.cookies[name] = forged
	expectError(t, b.get("/api/v1/session"), 401, authz.CodeInvalidSession)
	if ev := h.events(audit.SessionFailure); len(ev) != 1 || ev[0].Source.Address != "192.0.2.10" || ev[0].Reason != authz.CodeInvalidSession {
		t.Errorf("session failure events %+v", ev)
	}
	// Past the throttle's limit (30), the address gets 429.
	var last *httptest.ResponseRecorder
	for range 30 {
		last = b.get("/api/v1/session")
	}
	expectError(t, last, http.StatusTooManyRequests, authz.CodeTooManyFailures)
	if last.Header().Get("Retry-After") == "" {
		t.Errorf("no Retry-After")
	}
	// A valid cookie is not throttled.
	b.cookies[name] = good
	decode[Session](t, b.get("/api/v1/session"))
}

// TestForgedRecentSessionNames: a forged cookie with a recent name costs
// a live read. It counts as a failure for the address's throttle, so one
// address cannot use up the replica's live reads.
func TestForgedRecentSessionNames(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	name := CookieName(session.SessionCookie, h.cfg)
	forge := func() {
		t.Helper()
		c, err := session.NewCookie(h.clock.Now(), nil)
		if err != nil {
			t.Fatal(err)
		}
		h.secret(c.Value())
		b.cookies[name] = c.Value()
	}
	forge()
	if e := expectError(t, b.get("/api/v1/session"), 401, authz.CodeSessionEnded); e.Error.Reason != authz.ReasonRevoked {
		t.Errorf("reason %q, want revoked", e.Error.Reason)
	}
	if ev := h.events(audit.SessionFailure); len(ev) != 1 || ev[0].Source.Address != "192.0.2.10" || ev[0].Reason != authz.CodeSessionEnded {
		t.Errorf("session failure events %+v", ev)
	}
	// Past the throttle's limit (30), the address gets 429.
	var last *httptest.ResponseRecorder
	for range 30 {
		h.clock.Add(time.Second / session.LiveReadsPerSecond)
		forge()
		last = b.get("/api/v1/session")
	}
	expectError(t, last, http.StatusTooManyRequests, authz.CodeTooManyFailures)
}

func TestActivity(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	s := signedInWithToken(t, b, adminToken)
	h.clock.Add(10 * time.Minute)
	if rr := b.post("/api/v1/session/activity", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("activity: %d %s", rr.Code, rr.Body.String())
	}
	got := decode[Session](t, b.get("/api/v1/session"))
	if !got.Session.LastActivityAt.After(s.Session.LastActivityAt) || !got.Session.IdleExpiresAt.Equal(h.clock.Now().Add(15*time.Minute)) {
		t.Errorf("activity not recorded: %v %v", got.Session.LastActivityAt, got.Session.IdleExpiresAt)
	}
	// A read is no activity: 14 minutes later the session ends at 15. Neither is
	// the question how to prove the second factor, which a page asks by itself.
	h.clock.Add(14 * time.Minute)
	decode[Session](t, b.get("/api/v1/session"))
	expectStatus(t, b.post(factorPath, map[string]string{"for": "terminal"}), http.StatusForbidden)
	h.clock.Add(2 * time.Minute)
	e := expectError(t, b.get("/api/v1/session"), 401, authz.CodeSessionEnded)
	if e.Error.Reason != authz.ReasonIdle {
		t.Errorf("reason %q", e.Error.Reason)
	}
	// A bearer token has no activity to record.
	expectError(t, h.browser().post("/api/v1/session/activity", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+adminToken) }), 404, "not_found")
}

func TestOldSessionReplaced(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	first := signedInWithToken(t, b, adminToken)
	old := b.sessionCookie()
	second := signedInWithToken(t, b, viewerToken)
	if second.Session.Name == first.Session.Name {
		t.Fatal("no new session")
	}
	ended := h.events(audit.SessionEnded)
	if len(ended) != 1 || ended[0].Reason != authz.ReasonReplaced || ended[0].Target == nil || ended[0].Target.Name != first.Session.Name {
		t.Fatalf("session.ended events %+v", ended)
	}
	ob := h.browser()
	ob.cookies[CookieName(session.SessionCookie, h.cfg)] = old
	e := expectError(t, ob.get("/api/v1/session"), 401, authz.CodeSessionEnded)
	if e.Error.Reason != authz.ReasonRevoked {
		t.Errorf("reason %q", e.Error.Reason)
	}
	if n := len(h.sessionRecords()); n != 1 {
		t.Errorf("%d session records, want 1", n)
	}
}

func TestLogout(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	s := signedInWithToken(t, b, adminToken)
	out := decode[LogoutAnswer](t, b.post("/api/v1/auth/logout", nil))
	if out.ProviderLogoutURL != "" {
		t.Errorf("a token session has a provider logout URL: %q", out.ProviderLogoutURL)
	}
	if ev := h.events(audit.SessionEnded); len(ev) != 1 || ev[0].Reason != authz.ReasonSignedOut || ev[0].Target.Name != s.Session.Name || ev[0].Actor.Name != "token:admin" {
		t.Errorf("session.ended %+v", ev)
	}
	if len(h.sessionRecords()) != 0 {
		t.Errorf("the record is still there")
	}
	// Without a session, logout still clears the cookies.
	if rr := h.browser().post("/api/v1/auth/logout", nil); rr.Code != http.StatusOK {
		t.Errorf("logout without a session: %d", rr.Code)
	}
}

func TestRecheck(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	signedInWithToken(t, b, adminToken)
	req := httptest.NewRequest(http.MethodGet, publicHTTPS+"/api/v1/events", nil)
	req.AddCookie(&http.Cookie{Name: CookieName(session.SessionCookie, h.cfg), Value: b.sessionCookie()})
	a := h.svc.Authenticator()
	p, err := a.Authenticate(req)
	if err != nil {
		t.Fatal(err)
	}
	if p.SessionID == "" || p.Name != "token:admin" {
		t.Fatalf("principal %+v", p)
	}
	if err := a.Recheck(req, p); err != nil {
		t.Errorf("recheck: %v", err)
	}
	other := *p
	other.SessionID = "s-01aaaaaaaaaaaaaaaaaaaaaaaa"
	if err := a.Recheck(req, &other); err == nil {
		t.Errorf("a recheck against another session passed")
	}
	b.post("/api/v1/auth/logout", nil)
	if err := a.Recheck(req, p); err == nil {
		t.Errorf("a recheck after sign-out passed")
	}
	// A bearer token's principal is the token authenticator's.
	breq := httptest.NewRequest(http.MethodGet, publicHTTPS+"/api/v1/events", nil)
	breq.Header.Set("Authorization", "Bearer "+viewerToken)
	bp, err := a.Authenticate(breq)
	if err != nil || bp.Name != "token:viewer" || bp.SessionID != "" {
		t.Fatalf("bearer: %+v %v", bp, err)
	}
	if err := a.Recheck(breq, bp); err != nil {
		t.Errorf("bearer recheck: %v", err)
	}
	// No credentials at all.
	if _, err := a.Authenticate(httptest.NewRequest(http.MethodGet, publicHTTPS+"/", nil)); err != authz.ErrNoCredentials {
		t.Errorf("no credentials: %v", err)
	}
}

// counter reads a counter of the metrics registry.
func counter(t *testing.T, name string, labels map[string]string) float64 {
	t.Helper()
	var m dto.Metric
	switch name {
	case "meshi_auth_failures_total":
		c, err := failures.GetMetricWith(labels)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Write(&m); err != nil {
			t.Fatal(err)
		}
	case "meshi_auth_sign_ins_total":
		c, err := signIns.GetMetricWith(labels)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Write(&m); err != nil {
			t.Fatal(err)
		}
	}
	return m.GetCounter().GetValue()
}

// subjectOf is the fake corp provider's subject of name.
func (h *harness) subjectOf(fk *oidctest.Server, name string) string {
	h.t.Helper()
	id, ok := fk.Identity(name)
	if !ok {
		h.t.Fatalf("no identity %s", name)
	}
	return id.Subject
}

// signInError checks a redirect to the sign-in page with code and a
// reference, and returns the reference.
func signInError(t *testing.T, rr *httptest.ResponseRecorder, code string) string {
	t.Helper()
	loc := redirect(t, rr)
	if loc.Path != "/" || loc.Host != "" || loc.Query().Get("signin_error") != code {
		t.Fatalf("redirect to %s, want /?signin_error=%s", loc, code)
	}
	ref := loc.Query().Get("ref")
	if len(ref) == 0 || len(ref) > 40 {
		t.Errorf("reference %q", ref)
	}
	if q := loc.Query(); len(q) != 2 {
		t.Errorf("the redirect carries more than the code and the reference: %s", loc)
	}
	return ref
}

func TestProviderSignIn(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	rr := b.providerSignIn("corp", "alice", "?return=%2Fhosts%3Fns%3Dlab")
	if loc := redirect(t, rr); loc.String() != "/hosts?ns=lab" {
		t.Errorf("return path %s", loc)
	}
	if c := findCookie(t, rr, "__Host-meshi-login"); c.MaxAge >= 0 {
		t.Errorf("the login cookie is not cleared: %+v", c)
	}
	findCookie(t, rr, "__Host-meshi-session")

	s := decode[Session](t, b.get("/api/v1/session"))
	p := s.Principal
	if p.Name != "user:corp-alice" || p.User != "corp-alice" || p.Method != "oidc" || p.Provider != "corp" || !p.MFA || p.DisplayName != "Alice Example" {
		t.Errorf("principal %+v", p)
	}
	if !slices.Contains(p.Groups, oidctest.GroupAdmins) || !slices.Contains(s.Permissions["*"], string(authz.AccessManage)) {
		t.Errorf("groups %v, permissions %v", p.Groups, s.Permissions)
	}
	if s.Session == nil || s.Session.Method != "oidc" || s.Session.Provider != "corp" || s.Session.Address != "192.0.2.10" {
		t.Errorf("session %+v", s.Session)
	}

	u := h.user("corp-alice")
	if u == nil {
		t.Fatal("no user corp-alice")
	}
	ext := u.Spec.External
	if u.Spec.Type != authv1alpha1.UserExternal || ext == nil || ext.Provider != "corp" || ext.Subject != h.subjectOf(h.corp, "alice") || ext.Email != "" {
		t.Errorf("spec %+v %+v", u.Spec, ext)
	}
	st := u.Status
	if st.CreatedBy != "meshi" || st.State != authv1alpha1.UserActive || st.Username != "alice" || st.LastSignIn == nil {
		t.Fatalf("status %+v", st)
	}
	if ls := st.LastSignIn; ls.Method != "oidc" || ls.Provider != "corp" || ls.Address != "192.0.2.10" || !slices.Contains(ls.Claims, "sub") || !slices.Contains(ls.Claims, "groups") {
		t.Errorf("last sign-in %+v", ls)
	}
	for _, c := range st.LastSignIn.Claims {
		if strings.Contains(c, "@") || strings.Contains(c, "alice") {
			t.Errorf("a claim's value is in the claim names: %q", c)
		}
	}
	if ev := h.events(audit.UserCreated); len(ev) != 1 || ev[0].Target.Name != "corp-alice" || ev[0].Actor.Name != "meshi:meshi" && ev[0].Actor.Kind != "System" {
		t.Errorf("user.created %+v", ev)
	}
	if ev := h.events(audit.LoginSuccess); len(ev) != 1 || ev[0].Details["provider"] != "corp" || ev[0].Details["method"] != "oidc" || ev[0].Actor.Name != "user:corp-alice" {
		t.Errorf("auth.login.success %+v", ev)
	}

	// Another sign-in of the same person uses the same user.
	b2 := h.browser()
	redirect(t, b2.providerSignIn("corp", "alice", ""))
	if n := len(h.users()); n != 1 {
		t.Errorf("%d users after the second sign-in, want 1", n)
	}
	if n := len(h.sessionRecords()); n != 2 {
		t.Errorf("%d sessions, want 2", n)
	}
	// A sign-in in a browser that has a session replaces it, though the
	// browser does not send the SameSite=Strict session cookie with the
	// provider's redirect back (a cross-site navigation).
	first := decode[Session](t, b.get("/api/v1/session")).Session.Name
	cb := b.authorize("corp", "alice", "")
	redirect(t, b.get(cb.RequestURI(), crossSite(b)))
	if b.sessionCookie() == "" || strings.Contains(b.sessionCookie(), first) {
		t.Errorf("the browser has no new session cookie")
	}
	if n := len(h.sessionRecords()); n != 2 {
		t.Errorf("%d sessions after a sign-in in the same browser, want 2", n)
	}
	if ev := h.events(audit.SessionEnded); len(ev) != 1 || ev[0].Reason != authz.ReasonReplaced || ev[0].Target.Name != first {
		t.Errorf("session.ended %+v", ev)
	}

	// No provider token, code or ID token is kept in a user or session.
	h.noProviderSecretsStored()
}

// TestProviderUserNameOfABinding: a first sign-in never takes a user name
// that a binding's User subject names. Here the binding old-bob made
// corp-bob an admin, and that user was deleted since: another person
// whose user name at corp is bob gets corp-bob-<hash>, and nothing of
// that binding.
func TestProviderUserNameOfABinding(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	h.authz.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{{
		ObjectMeta: metav1.ObjectMeta{Name: "old-bob", Namespace: testNS},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role:       string(authz.RoleAdmin),
			Namespaces: []string{authz.AllNamespaces},
			Subjects:   []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: "corp-bob"}},
		},
	}})
	b := h.browser()
	redirect(t, b.providerSignIn("corp", "bob", ""))
	if h.user("corp-bob") != nil {
		t.Fatal("the first sign-in took the user name the binding old-bob names")
	}
	s := decode[Session](t, b.get("/api/v1/session"))
	if !strings.HasPrefix(s.Principal.User, "corp-bob-") {
		t.Errorf("user %q, want corp-bob-<hash>", s.Principal.User)
	}
	if !slices.Contains(s.Permissions["*"], string(authz.InventoryRead)) || slices.Contains(s.Permissions["*"], string(authz.HostsDelete)) {
		t.Errorf("permissions %v: want the viewers binding's only", s.Permissions)
	}
	// The person's next sign-in finds the user by its subject.
	redirect(t, h.browser().providerSignIn("corp", "bob", ""))
	if n := len(h.users()); n != 1 {
		t.Errorf("%d users after the second sign-in, want 1", n)
	}
}

// noProviderSecretsStored fails when a code or token of a fake provider
// is in a MeshiUser or MeshiSession.
func (h *harness) noProviderSecretsStored() {
	h.t.Helper()
	var all []string
	all = append(all, h.corp.IssuedSecrets()...)
	all = append(all, h.strict.IssuedSecrets()...)
	if len(all) == 0 {
		h.t.Fatal("the fakes issued nothing")
	}
	objs, err := json.Marshal([]any{h.users(), h.sessionRecords()})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, s := range all {
		if bytes.Contains(objs, []byte(s)) {
			h.t.Errorf("a provider secret is stored in an object")
		}
	}
}

func TestProviderNoAccess(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	subject := h.subjectOf(h.corp, "carol")
	h.secret(subject)
	before := counter(t, "meshi_auth_sign_ins_total", map[string]string{"method": "oidc", "provider": "corp", "result": "failure"})
	ref := signInError(t, h.browser().providerSignIn("corp", "carol", ""), authz.SignInNoAccess)
	if len(h.users()) != 0 || len(h.sessionRecords()) != 0 {
		t.Errorf("no_access wrote %d users and %d sessions", len(h.users()), len(h.sessionRecords()))
	}
	ev := h.events(audit.LoginFailure)
	if len(ev) != 1 || ev[0].Reason != authz.SignInNoAccess || ev[0].Details["provider"] != "corp" || ev[0].RequestID != ref {
		t.Fatalf("auth.login.failure %+v", ev)
	}
	if !strings.HasPrefix(ev[0].Details["subject"], "hmac:") || !strings.Contains(h.logs.String(), "hmac:") {
		t.Errorf("the event or the log does not name the subject's hash: %+v", ev[0].Details)
	}
	if after := counter(t, "meshi_auth_sign_ins_total", map[string]string{"method": "oidc", "provider": "corp", "result": "failure"}); after != before+1 {
		t.Errorf("sign-ins counter %v -> %v", before, after)
	}
}

func TestProviderRefusals(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	signInError(t, h.browser().providerSignIn("strict", "dave", ""), authz.SignInRestricted)
	signInError(t, h.browser().providerSignIn("strict", "bob", ""), authz.SignInMFARequired)
	if len(h.users()) != 0 || len(h.sessionRecords()) != 0 {
		t.Fatalf("a refused sign-in wrote objects")
	}
	b := h.browser()
	if loc := redirect(t, b.providerSignIn("strict", "alice", "")); loc.String() != "/" {
		t.Errorf("redirect %s", loc)
	}
	if h.user("strict-alice") == nil {
		t.Errorf("no user strict-alice")
	}
	ev := h.events(audit.LoginFailure)
	if len(ev) != 2 || ev[0].Details["check"] == "" {
		t.Errorf("failures %+v", ev)
	}
}

func TestIdentityConflict(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	// dave is in no group; the Email binding names his verified email,
	// which his new user pins.
	redirect(t, h.browser().providerSignIn("corp", "dave", ""))
	dave := h.user("corp-dave")
	if dave == nil || dave.Spec.External.Email != "dave@example.net" {
		t.Fatalf("dave %+v", dave)
	}
	// Another subject of corp with the same verified email is refused.
	h.corp.SetIdentity(oidctest.Identity{Name: "eve", DisplayName: "Eve", Email: "Dave@Example.net", EmailVerified: true, AMR: []string{"pwd"}})
	signInError(t, h.browser().providerSignIn("corp", "eve", ""), authz.SignInIdentityConflict)
	if h.user("corp-eve") != nil {
		t.Errorf("the conflicting user was made")
	}
	ev := h.events(audit.IdentityConflict)
	if len(ev) != 1 || ev[0].Target == nil || ev[0].Target.Name != "corp-dave" || !strings.HasPrefix(ev[0].Details["subject"], "hmac:") {
		t.Errorf("auth.identity_conflict %+v", ev)
	}
}

func TestProviderUserStates(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	redirect(t, h.browser().providerSignIn("corp", "bob", ""))
	u := h.user("corp-bob")
	u.Spec.Disabled = true
	if err := h.api.Update(h.ctx, u); err != nil {
		t.Fatal(err)
	}
	signInError(t, h.browser().providerSignIn("corp", "bob", ""), authz.SignInUserDisabled)
	u = h.user("corp-bob")
	u.Spec.Disabled = false
	if err := h.api.Update(h.ctx, u); err != nil {
		t.Fatal(err)
	}
	// 91 days without sign-in: inactive (users.inactiveAfter is 90 days).
	h.clock.Add(91 * 24 * time.Hour)
	signInError(t, h.browser().providerSignIn("corp", "bob", ""), authz.SignInUserInactive)
	// An existing user whom no binding names any more gets no session.
	h.clock.Add(-91 * 24 * time.Hour)
	id, _ := h.corp.Identity("bob")
	id.Groups = []string{oidctest.GroupUsers}
	h.corp.SetIdentity(id)
	signInError(t, h.browser().providerSignIn("corp", "bob", ""), authz.SignInNoAccess)
	if n := len(h.sessionRecords()); n != 1 {
		t.Errorf("%d sessions, want the first sign-in's only", n)
	}
}

// staleUsers is the cache of a replica that has not seen the last
// writes to some users yet: Get and List give the copies it holds for
// them, even of users deleted since. Writes go to the API server.
type staleUsers struct {
	client.Client
	held map[string]*authv1alpha1.MeshiUser
}

func (c *staleUsers) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if u, ok := obj.(*authv1alpha1.MeshiUser); ok && c.held[key.Name] != nil {
		c.held[key.Name].DeepCopyInto(u)
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *staleUsers) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	l, ok := list.(*authv1alpha1.MeshiUserList)
	if !ok {
		return c.Client.List(ctx, list, opts...)
	}
	if err := c.Client.List(ctx, l, opts...); err != nil {
		return err
	}
	l.Items = slices.DeleteFunc(l.Items, func(u authv1alpha1.MeshiUser) bool { return c.held[u.Name] != nil })
	index := map[string]func(client.Object) []string{ExternalIndex: ExternalValues, PinnedEmailIndex: PinnedEmailValues}
	for _, h := range c.held {
		keep := true
		for _, o := range opts {
			if mf, ok := o.(client.MatchingFields); ok {
				for field, value := range mf {
					keep = keep && index[field] != nil && slices.Contains(index[field](h), value)
				}
			}
		}
		if keep {
			l.Items = append(l.Items, *h.DeepCopy())
		}
	}
	return nil
}

// A provider sign-in on a replica whose cache is behind a disable or a
// delete made elsewhere: the user is read past the cache once the
// identity is verified. A disabled user gets no session; a deleted one
// is made again, as at a first sign-in.
func TestProviderUserStaleCache(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	redirect(t, h.browser().providerSignIn("corp", "bob", ""))
	stale := &staleUsers{Client: h.api, held: map[string]*authv1alpha1.MeshiUser{"corp-bob": h.user("corp-bob")}}
	h.svc.client = stale

	u := h.user("corp-bob")
	u.Spec.Disabled = true
	if err := h.api.Update(h.ctx, u); err != nil {
		t.Fatal(err)
	}
	signInError(t, h.browser().providerSignIn("corp", "bob", ""), authz.SignInUserDisabled)
	if n := len(h.sessionRecords()); n != 1 {
		t.Errorf("%d sessions, want the first sign-in's only", n)
	}

	old := h.user("corp-bob")
	stale.held["corp-bob"] = old.DeepCopy()
	stale.held["corp-bob"].Spec.Disabled = false
	if err := h.api.Delete(h.ctx, old); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	redirect(t, b.providerSignIn("corp", "bob", ""))
	now := h.user("corp-bob")
	if now == nil || now.UID == old.UID {
		t.Fatalf("the deleted user was not made again: %+v", now)
	}
	recs := h.sessionRecords()
	ofNew := slices.IndexFunc(recs, func(r authv1alpha1.MeshiSession) bool { return r.Spec.User != nil && r.Spec.User.UID == now.UID })
	if len(recs) != 2 || ofNew < 0 {
		t.Fatalf("%d sessions, want a second one of the new user %s", len(recs), now.UID)
	}
}

func TestCallbackChecks(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})

	t.Run("state", func(t *testing.T) {
		b := h.browser()
		cb := b.authorize("corp", "alice", "")
		q := cb.Query()
		q.Set("state", "MESHI-LEAK-other-state")
		cb.RawQuery = q.Encode()
		signInError(t, b.get(cb.RequestURI()), authz.SignInStateMismatch)
	})
	t.Run("no login cookie", func(t *testing.T) {
		cb := h.browser().authorize("corp", "alice", "")
		signInError(t, h.browser().get(cb.RequestURI()), authz.SignInLoginExpired)
	})
	t.Run("expired", func(t *testing.T) {
		b := h.browser()
		cb := b.authorize("corp", "alice", "")
		h.clock.Add(11 * time.Minute)
		defer h.clock.Add(-11 * time.Minute)
		signInError(t, b.get(cb.RequestURI()), authz.SignInLoginExpired)
	})
	t.Run("another provider", func(t *testing.T) {
		b := h.browser()
		cb := b.authorize("corp", "alice", "")
		signInError(t, b.get("/auth/callback/strict?"+cb.RawQuery), authz.SignInStateMismatch)
	})
	t.Run("forged cookie", func(t *testing.T) {
		b := h.browser()
		cb := b.authorize("corp", "alice", "")
		b.cookies["__Host-meshi-login"] = "v1.k1.AAAA"
		signInError(t, b.get(cb.RequestURI()), authz.SignInStateMismatch)
	})
	t.Run("forged cookie with a newer key", func(t *testing.T) {
		// A key ID newer than the ring makes the replica read the ring
		// again and answer auth_unavailable; the ERROR line comes at
		// most once a minute, whoever sends such cookies.
		newer, err := ulid.New(h.clock.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		forged := keyring.IDPrefix + newer.String()
		const line = "the login cookie could not be opened"
		before := strings.Count(h.logs.String(), line)
		send := func() {
			b := h.browser()
			cb := b.authorize("corp", "alice", "")
			b.cookies["__Host-meshi-login"] = "v1." + forged + ".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
			signInError(t, b.get(cb.RequestURI()), authz.CodeAuthUnavailable)
		}
		for range 5 {
			send()
		}
		if n := strings.Count(h.logs.String(), line) - before; n != 1 {
			t.Errorf("%d ERROR lines for 5 forged cookies in a minute, want 1", n)
		}
		h.clock.Add(time.Minute)
		send()
		logs := h.logs.String()
		if n := strings.Count(logs, line) - before; n != 2 || !strings.Contains(logs[strings.LastIndex(logs, line):], `"skipped"=4`) {
			t.Errorf("after a minute: %d ERROR lines, want 2, the last with skipped 4:\n%s", n, logs[strings.LastIndex(logs, line):])
		}
	})
	t.Run("second sign-in in another tab", func(t *testing.T) {
		b := h.browser()
		first := b.authorize("corp", "alice", "")
		b.authorize("corp", "alice", "")
		signInError(t, b.get(first.RequestURI()), authz.SignInStateMismatch)
	})
	t.Run("issuer mix-up", func(t *testing.T) {
		h.corp.SetFaults(oidctest.Faults{ISS: "https://other.example.com"})
		defer h.corp.SetFaults(oidctest.Faults{})
		signInError(t, h.browser().providerSignIn("corp", "alice", ""), authz.SignInStateMismatch)
	})
	t.Run("provider error", func(t *testing.T) {
		h.corp.SetFaults(oidctest.Faults{AuthorizeError: "access_denied"})
		defer h.corp.SetFaults(oidctest.Faults{})
		signInError(t, h.browser().providerSignIn("corp", "alice", ""), authz.SignInProviderError)
		if !strings.Contains(h.logs.String(), "access_denied") {
			t.Errorf("the provider's error code is not logged")
		}
	})
	t.Run("token error", func(t *testing.T) {
		h.corp.SetFaults(oidctest.Faults{TokenError: "invalid_grant"})
		defer h.corp.SetFaults(oidctest.Faults{})
		signInError(t, h.browser().providerSignIn("corp", "alice", ""), authz.SignInProviderError)
	})
	t.Run("another host", func(t *testing.T) {
		b := h.browser()
		cb := b.authorize("corp", "alice", "")
		b.host = "meshi.internal"
		expectError(t, b.get(cb.RequestURI()), http.StatusMisdirectedRequest, authz.CodeMisdirectedHost)
	})
	if len(h.sessionRecords()) != 0 || len(h.users()) != 0 {
		t.Errorf("a refused callback wrote objects")
	}
	// The callback's query is never logged.
	if strings.Contains(h.logs.String(), "code=") || strings.Contains(h.logs.String(), "state=") {
		t.Errorf("a callback query is in the logs")
	}
}

func TestLoginStart(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	t.Run("redirect", func(t *testing.T) {
		loc := redirect(t, h.browser().get("/auth/login/corp?return=/hosts"))
		q := loc.Query()
		if !strings.HasPrefix(loc.String(), h.corp.URL()) || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
			len(q.Get("state")) < 43 || len(q.Get("nonce")) < 43 || q.Get("redirect_uri") != publicHTTPS+"/auth/callback/corp" || q.Get("prompt") != "" {
			t.Errorf("authorization URL %s", loc)
		}
	})
	for _, site := range []string{"cross-site", "same-site"} {
		t.Run(site, func(t *testing.T) {
			rr := h.browser().get("/auth/login/corp", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", site) })
			if loc := redirect(t, rr); loc.String() != "/" {
				t.Errorf("redirect %s", loc)
			}
			if len(rr.Result().Cookies()) != 0 {
				t.Errorf("a start from %s set a cookie", site)
			}
		})
	}
	for _, site := range []string{"same-origin", "none"} {
		rr := h.browser().get("/auth/login/corp", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", site) })
		if loc := redirect(t, rr); !strings.HasPrefix(loc.String(), h.corp.URL()) {
			t.Errorf("%s: redirect %s", site, loc)
		}
	}
	t.Run("another host", func(t *testing.T) {
		b := h.browser()
		b.host = "meshi.internal:8080"
		if loc := redirect(t, b.get("/auth/login/corp?return=%2Fhosts")); loc.String() != publicHTTPS+"/auth/login/corp?return=%2Fhosts" {
			t.Errorf("redirect %s", loc)
		}
	})
	t.Run("unavailable", func(t *testing.T) {
		h.provs.down["corp"] = true
		defer delete(h.provs.down, "corp")
		signInError(t, h.browser().get("/auth/login/corp"), authz.SignInProviderUnavailable)
		signInError(t, h.browser().get("/auth/login/nope"), authz.SignInProviderUnavailable)
	})
	t.Run("return paths", func(t *testing.T) {
		for raw, want := range map[string]string{
			"%2F%2Fevil.example.com":    "/",
			"%2F.%2F%2Fexample.com":     "/example.com",
			"https%3A%2F%2Fexample.com": "/",
			"%2F%5Cexample.com":         "/",
		} {
			loc := redirect(t, h.browser().providerSignIn("corp", "alice", "?return="+raw))
			if loc.String() != want {
				t.Errorf("return=%s: redirect %s, want %s", raw, loc, want)
			}
		}
	})
	t.Run("throttle", func(t *testing.T) {
		b := h.browser()
		b.header.Set("X-Test", "throttle")
		var rr *httptest.ResponseRecorder
		for range ProviderStartsPerMinute + 1 {
			rr = b.get("/auth/login/strict")
		}
		// A browser navigation: the sign-in page, not the JSON of a 429.
		signInError(t, rr, authz.CodeTooManyFailures)
		var found bool
		for _, e := range h.events(audit.Throttled) {
			found = found || e.Details["kind"] == "provider_start"
		}
		if !found {
			t.Errorf("no auth.throttled of kind provider_start")
		}
		h.clock.Add(time.Minute)
		redirect(t, b.get("/auth/login/strict"))
	})
}

// The throttle of provider sign-in starts counts an IPv6 address with
// its /64, an IPv4 address alone.
func TestStartThrottleGroupsIPv6By64(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 10, 0, 30, 0, time.UTC)
	th := newStartThrottle(audit.NopRecorder{}, logr.Discard(), func() time.Time { return now })
	for i := range ProviderStartsPerMinute {
		a := fmt.Sprintf("2001:db8:7:1::%x", i+1)
		if err := th.allow(ctx, token.Origin{Address: a}); err != nil {
			t.Fatalf("start %d from %s: %v", i+1, a, err)
		}
	}
	var ae *authz.AuthError
	if err := th.allow(ctx, token.Origin{Address: "2001:db8:7:1:ffff::1"}); !errors.As(err, &ae) || ae.Code != authz.CodeTooManyFailures {
		t.Errorf("another address of the /64: %v, want too_many_failures", err)
	}
	if err := th.allow(ctx, token.Origin{Address: "2001:db8:7:2::1"}); err != nil {
		t.Errorf("an address of the next /64: %v", err)
	}
	for i := range ProviderStartsPerMinute {
		if err := th.allow(ctx, token.Origin{Address: "192.0.2.50"}); err != nil {
			t.Fatalf("IPv4 start %d: %v", i+1, err)
		}
	}
	if err := th.allow(ctx, token.Origin{Address: "192.0.2.51"}); err != nil {
		t.Errorf("IPv4 addresses share a count: %v", err)
	}
}

func TestLoginStartWithoutSessions(t *testing.T) {
	h := newHarness(t, options{noLocal: true})
	expectError(t, h.browser().get("/auth/login/corp"), 404, "not_found")
	expectError(t, h.browser().get("/auth/callback/corp?code=x&state=y"), 404, "not_found")
}

func TestTestSignIn(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})

	// Without a session, or without access.manage: 403.
	e := expectError(t, h.browser().get("/auth/login/corp?test=1"), http.StatusForbidden, authz.CodeForbidden)
	if e.Error.Permission != string(authz.AccessManage) {
		t.Errorf("permission %q", e.Error.Permission)
	}
	tb := h.browser()
	signedInWithToken(t, tb, adminToken)
	expectError(t, tb.get("/auth/login/corp?test=1"), http.StatusForbidden, authz.CodeForbidden)
	bob := h.browser()
	redirect(t, bob.providerSignIn("corp", "bob", ""))
	expectError(t, bob.get("/auth/login/corp?test=1"), http.StatusForbidden, authz.CodeForbidden)

	// alice is a user-admin.
	alice := h.browser()
	redirect(t, alice.providerSignIn("corp", "alice", ""))
	aliceSession := decode[Session](t, alice.get("/api/v1/session")).Session.Name
	users, sessions := len(h.users()), len(h.sessionRecords())

	start := alice.get("/auth/login/corp?test=1&return=/hosts")
	loc := redirect(t, start)
	if loc.Query().Get("prompt") != "login" {
		t.Errorf("a test sign-in does not ask the provider to sign in again: %s", loc)
	}
	cb, err := h.corp.Authorize(h.ctx, loc.String(), "carol")
	if err != nil {
		t.Fatal(err)
	}
	rr := alice.get(cb.RequestURI())
	if l := redirect(t, rr); l.String() != "/admin/identity-providers/corp" {
		t.Errorf("redirect %s", l)
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == "__Host-meshi-session" {
			t.Errorf("a test sign-in touched the tester's session cookie")
		}
	}
	if len(h.users()) != users || len(h.sessionRecords()) != sessions {
		t.Errorf("a test sign-in made a user or a session")
	}
	if got := decode[Session](t, alice.get("/api/v1/session")); got.Session.Name != aliceSession {
		t.Errorf("the tester's session changed")
	}
	rec := h.sessionRecord(aliceSession)
	res := h.sessions.LastTest(rec)
	if res == nil || res.Provider != "corp" || res.Passed || res.Code != authz.SignInNoAccess || res.Subject != h.subjectOf(h.corp, "carol") || res.Username != "carol" {
		t.Fatalf("test result %+v", res)
	}
	if last := res.Checks[len(res.Checks)-1]; last.Name != "bindings" || last.Passed {
		t.Errorf("checks %+v", res.Checks)
	}
	ev := h.events(audit.ProviderTested)
	if len(ev) != 1 || ev[0].Actor.Name != "user:corp-alice" || ev[0].Outcome != audit.Failure || ev[0].Reason != authz.SignInNoAccess {
		t.Errorf("auth.provider.tested %+v", ev)
	}

	// bob would pass, with the viewers binding.
	loc = redirect(t, alice.get("/auth/login/corp?test=1"))
	cb, err = h.corp.Authorize(h.ctx, loc.String(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	redirect(t, alice.get(cb.RequestURI()))
	res = h.sessions.LastTest(h.sessionRecord(aliceSession))
	if !res.Passed || res.Code != "" || !slices.Equal(res.Matches, []string{"viewers"}) || !slices.Contains(res.Permissions["*"], string(authz.InventoryRead)) {
		t.Errorf("test result %+v", res)
	}
}

// sessionRecord reads a MeshiSession.
func (h *harness) sessionRecord(name string) *authv1alpha1.MeshiSession {
	h.t.Helper()
	rec := &authv1alpha1.MeshiSession{}
	if err := h.api.Get(h.ctx, client.ObjectKey{Namespace: testNS, Name: name}, rec); err != nil {
		h.t.Fatal(err)
	}
	return rec
}

func TestProviderLogout(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	b := h.browser()
	redirect(t, b.providerSignIn("corp", "alice", ""))
	out := decode[LogoutAnswer](t, b.post("/api/v1/auth/logout", nil))
	u, err := url.Parse(out.ProviderLogoutURL)
	if err != nil || !strings.HasPrefix(out.ProviderLogoutURL, h.corp.EndSessionURL()) ||
		u.Query().Get("post_logout_redirect_uri") != publicHTTPS+"/" || u.Query().Get("client_id") != "meshi" || u.Query().Has("id_token_hint") {
		t.Errorf("provider logout URL %q", out.ProviderLogoutURL)
	}
	if len(h.sessionRecords()) != 0 {
		t.Errorf("the session is still there")
	}
	// strict has logout: local.
	b = h.browser()
	redirect(t, b.providerSignIn("strict", "alice", ""))
	if out := decode[LogoutAnswer](t, b.post("/api/v1/auth/logout", nil)); out.ProviderLogoutURL != "" {
		t.Errorf("logout: local gives %q", out.ProviderLogoutURL)
	}
}

// code is the TOTP code of seed at the next step.
func (h *harness) code(seed []byte) string {
	h.clock.Add(totp.Period)
	c := totp.CodeAt(seed, totp.StepAt(h.clock.Now()))
	h.secret(c)
	return c
}

func TestLocalSignIn(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	h.localUser("root", "Root-pass-0123456789")
	b := h.browser()
	step := decode[SignInStep](t, b.post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": "Root-pass-0123456789"}))
	if step.Next != "done" {
		t.Fatalf("next %q", step.Next)
	}
	s := decode[Session](t, b.get("/api/v1/session"))
	if s.Principal.Name != "user:root" || s.Principal.Method != "local" || s.Principal.MFA || !slices.Contains(s.Permissions["*"], string(authz.AccessManage)) {
		t.Errorf("principal %+v %v", s.Principal, s.Permissions)
	}
	if n := len(h.events(audit.LoginSuccess)); n != 1 {
		t.Errorf("%d auth.login.success events: local records its own, once", n)
	}
	// A wrong password.
	h.clock.Add(time.Second)
	h.secret("Wrong-pass-0123456789")
	before := counter(t, "meshi_auth_failures_total", map[string]string{"method": "local", "reason": "invalid_credentials"})
	expectError(t, h.browser().post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": "Wrong-pass-0123456789"}), 401, authz.CodeInvalidCredentials)
	if after := counter(t, "meshi_auth_failures_total", map[string]string{"method": "local", "reason": "invalid_credentials"}); after != before+1 {
		t.Errorf("failures %v -> %v", before, after)
	}
	// A code step without a step cookie (expired, or another browser):
	// invalid_session, which the UI answers by starting again, not
	// invalid_credentials, which it shows as a wrong code.
	expectError(t, h.browser().post("/api/v1/auth/login/mfa", map[string]string{"code": "123456"}), 401, authz.CodeInvalidSession)
	h.secret("Root-pass-9876543210")
	expectError(t, h.browser().post("/api/v1/auth/login/password-change", map[string]string{"newPassword": "Root-pass-9876543210"}), 401, authz.CodeInvalidSession)
	// Both a code and a recovery code, or neither.
	expectError(t, h.browser().post("/api/v1/auth/login/mfa", map[string]string{"code": "123456", "recoveryCode": "x"}), 400, "bad_request")
	expectError(t, h.browser().post("/api/v1/auth/login/mfa", map[string]string{}), 400, "bad_request")
	// An unknown field.
	expectError(t, h.browser().post("/api/v1/auth/login/password", map[string]string{"user": "root"}), 400, "bad_request")
	// Without the CSRF header.
	expectError(t, h.browser().post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": "x"},
		func(r *http.Request) { r.Header.Del("X-Meshi-CSRF") }), http.StatusForbidden, authz.CodeCSRFHeaderMissing)
	// Self-service needs a local user's session.
	tb := h.browser()
	signedInWithToken(t, tb, adminToken)
	expectError(t, tb.post("/api/v1/session/password", map[string]string{"currentPassword": "a", "newPassword": "b"}), http.StatusForbidden, authz.CodeForbidden)

	t.Run("local off", func(t *testing.T) {
		h := newHarness(t, options{publicURL: publicHTTPS, noLocal: true})
		expectError(t, h.browser().post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": "x"}), 404, "not_found")
		if m := decode[AuthMethods](t, h.browser().get("/api/v1/auth/methods")); m.Local != nil {
			t.Errorf("methods %+v", m)
		}
	})
}

func TestLocalPasswordChangeAtSignIn(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	u := h.localUser("rita", "Rita-temp-0123456789")
	exp := metav1.NewTime(h.clock.Now().Add(24 * time.Hour))
	u.Status.Password.MustChange = true
	u.Status.Password.ExpiresAt = &exp
	u.Status.State = authv1alpha1.UserPendingPasswordChange
	if err := h.api.Status().Update(h.ctx, u); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	if step := decode[SignInStep](t, b.post("/api/v1/auth/login/password", map[string]string{"username": "rita", "password": "Rita-temp-0123456789"})); step.Next != "password-change" {
		t.Fatalf("next %q", step.Next)
	}
	if b.cookies["__Host-meshi-step"] == "" {
		t.Fatal("no step cookie")
	}
	h.secret("short1")
	e := expectError(t, b.post("/api/v1/auth/login/password-change", map[string]string{"newPassword": "short1"}), http.StatusUnprocessableEntity, authz.CodePasswordPolicy)
	if len(e.Error.Rules) == 0 || e.Error.Rules[0].Rule != "too_short" || e.Error.Rules[0].Message == "" {
		t.Errorf("rules %+v", e.Error.Rules)
	}
	h.secret("Plum-lantern-Quartz-4821")
	if step := decode[SignInStep](t, b.post("/api/v1/auth/login/password-change", map[string]string{"newPassword": "Plum-lantern-Quartz-4821"})); step.Next != "done" {
		t.Fatalf("next %q", step.Next)
	}
	if b.sessionCookie() == "" || b.cookies["__Host-meshi-step"] != "" {
		t.Errorf("cookies after the change: %v", slices.Collect(maps.Keys(b.cookies)))
	}
	if got := decode[Session](t, b.get("/api/v1/session")); got.Principal.Name != "user:rita" {
		t.Errorf("principal %+v", got.Principal)
	}
}

func TestLocalMFA(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS, mfaRequired: true})
	pw := "Vera-pass-0123456789"
	h.localUser("vera", pw)
	b := h.browser()
	if step := decode[SignInStep](t, b.post("/api/v1/auth/login/password", map[string]string{"username": "vera", "password": pw})); step.Next != "mfa-enrollment" {
		t.Fatalf("next %q", step.Next)
	}
	enr := decode[TOTPEnrollment](t, b.post("/api/v1/auth/login/mfa-enrollment", nil))
	h.secret(enr.Secret)
	if !strings.HasPrefix(enr.OTPAuthURI, "otpauth://totp/") {
		t.Errorf("URI %q", enr.OTPAuthURI)
	}
	seed, err := totp.DecodeSeed(enr.Secret)
	if err != nil {
		t.Fatal(err)
	}
	done := decode[SignInStep](t, b.post("/api/v1/auth/login/mfa-enrollment/confirm", map[string]string{"code": h.code(seed)}))
	h.secret(done.RecoveryCodes...)
	if done.Next != "done" || len(done.RecoveryCodes) != 10 {
		t.Fatalf("confirm: %+v", done)
	}
	s := decode[Session](t, b.get("/api/v1/session"))
	if !s.Principal.MFA || s.Principal.Method != "local" {
		t.Errorf("principal %+v", s.Principal)
	}

	// Sign out and in again, with a code.
	decode[LogoutAnswer](t, b.post("/api/v1/auth/logout", nil))
	h.clock.Add(time.Second)
	if step := decode[SignInStep](t, b.post("/api/v1/auth/login/password", map[string]string{"username": "vera", "password": pw})); step.Next != "mfa" {
		t.Fatalf("next %q", step.Next)
	}
	if step := decode[SignInStep](t, b.post("/api/v1/auth/login/mfa", map[string]string{"code": h.code(seed)})); step.Next != "done" || step.RecoveryCodesLeft != nil {
		t.Fatalf("mfa step %+v", step)
	}
	// And with a recovery code, in another browser.
	b2 := h.browser()
	h.clock.Add(time.Second)
	decode[SignInStep](t, b2.post("/api/v1/auth/login/password", map[string]string{"username": "vera", "password": pw}))
	step := decode[SignInStep](t, b2.post("/api/v1/auth/login/mfa", map[string]string{"recoveryCode": done.RecoveryCodes[0]}))
	if step.Next != "done" || step.RecoveryCodesLeft == nil || *step.RecoveryCodesLeft != 9 {
		t.Fatalf("recovery code step %+v", step)
	}

	// Self-service: a new password ends every session of the user and
	// gives this browser a new one.
	old := b.sessionCookie()
	newPW := "Fig-orchard-Maple-9137"
	h.secret(newPW)
	rr := b.post("/api/v1/session/password", map[string]string{"currentPassword": pw, "newPassword": newPW, "code": h.code(seed)})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("password change: %d %s", rr.Code, rr.Body.String())
	}
	if b.sessionCookie() == "" || b.sessionCookie() == old {
		t.Fatal("no new session cookie")
	}
	s2 := decode[Session](t, b.get("/api/v1/session"))
	if !s2.Principal.MFA || s2.Session.Name == s.Session.Name || !s2.Session.ExpiresAt.Equal(s2.Principal.AuthTime.Add(8*time.Hour)) {
		t.Errorf("new session %+v %+v", s2.Principal, s2.Session)
	}
	expectError(t, b2.get("/api/v1/session"), 401, authz.CodeSessionEnded)

	// New recovery codes.
	codes := decode[RecoveryCodes](t, b.post("/api/v1/session/mfa/recovery-codes", map[string]string{"password": newPW, "code": h.code(seed)}))
	h.secret(codes.RecoveryCodes...)
	if len(codes.RecoveryCodes) != 10 {
		t.Errorf("%d codes", len(codes.RecoveryCodes))
	}

	// A new authenticator.
	enr = decode[TOTPEnrollment](t, b.post("/api/v1/session/mfa/totp", map[string]string{"password": newPW, "code": h.code(seed)}))
	h.secret(enr.Secret)
	seed2, err := totp.DecodeSeed(enr.Secret)
	if err != nil {
		t.Fatal(err)
	}
	before := b.sessionCookie()
	codes = decode[RecoveryCodes](t, b.post("/api/v1/session/mfa/totp/confirm", map[string]string{"code": h.code(seed2)}))
	h.secret(codes.RecoveryCodes...)
	if len(codes.RecoveryCodes) != 10 || b.sessionCookie() == before || b.cookies["__Host-meshi-step"] != "" {
		t.Errorf("confirm: %d codes, cookies %v", len(codes.RecoveryCodes), slices.Collect(maps.Keys(b.cookies)))
	}
	if got := decode[Session](t, b.get("/api/v1/session")); !got.Principal.MFA {
		t.Errorf("principal %+v", got.Principal)
	}
}

// TestStoreFailures: what the store failed is a 503 with a general text,
// which says so when a change may be stored all the same.
func TestStoreFailures(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	for want, err := range map[string]error{
		inprocess.UnavailableMessage: inprocess.Failure(http.StatusServiceUnavailable, "the disk is full"),
		inprocess.UnknownMessage:     inprocess.Unknown("no answer to the COMMIT"),
	} {
		rr := httptest.NewRecorder()
		h.svc.writeError(rr, httptest.NewRequest(http.MethodPost, "/api/v1/users", nil), fmt.Errorf("making the user: %w", err))
		if e := expectError(t, rr, http.StatusServiceUnavailable, codeUnavailable); !strings.HasPrefix(e.Error.Message, want) {
			t.Errorf("%v: the message is %q", err, e.Error.Message)
		}
	}
}

// TestTokensUnavailable: while the shared tokens have never been read, nobody
// signs in with one, and nobody is refused for a wrong one: nothing is
// recorded, and nothing counts against the address.
func TestTokensUnavailable(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS, noTokens: true})
	failures := func(reason string) float64 {
		return counter(t, "meshi_auth_failures_total", map[string]string{"method": "token", "reason": reason})
	}
	wrong, unavailable := failures(authz.CodeInvalidToken), failures(authz.CodeAuthUnavailable)
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+adminToken) }
	for range 40 { // more than the throttle lets through
		h.clock.Add(time.Second)
		rr := h.browser().post("/api/v1/auth/login/token", map[string]string{"token": adminToken})
		expectError(t, rr, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
		if rr.Header().Get("Retry-After") != "5" || rr.Header().Get("Set-Cookie") != "" {
			t.Fatalf("Retry-After %q, Set-Cookie %q", rr.Header().Get("Retry-After"), rr.Header().Get("Set-Cookie"))
		}
		expectError(t, h.browser().get("/api/v1/session", bearer), http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	}
	if ev := h.rec.Events(); len(ev) != 0 {
		t.Errorf("the audit log has %+v", ev)
	}
	if n := failures(authz.CodeInvalidToken) - wrong; n != 0 {
		t.Errorf("%v tokens were counted as wrong", n)
	}
	// As without a keyring: the sign-ins, and not each request.
	if n := failures(authz.CodeAuthUnavailable) - unavailable; n != 40 {
		t.Errorf("%v sign-ins were counted as not possible, want 40", n)
	}
	if n := len(h.sessionRecords()); n != 0 {
		t.Errorf("%d sessions were made", n)
	}

	h.source.away.Store(false)
	h.clock.Add(token.DefaultCheckInterval)
	b := h.browser()
	if s := signedInWithToken(t, b, adminToken); s.Principal.Name != "token:admin" {
		t.Errorf("signed in as %+v", s.Principal)
	}
	// Once they were read, the session and the tokens hold without them.
	h.source.away.Store(true)
	for range 40 {
		h.clock.Add(token.DefaultCheckInterval)
		for _, got := range []Session{decode[Session](t, b.get("/api/v1/session")), decode[Session](t, h.browser().get("/api/v1/session", bearer))} {
			if got.Principal.Name != "token:admin" {
				t.Errorf("principal %+v", got.Principal)
			}
		}
	}
}

func TestKeyringUnavailable(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS, noRing: true})
	rr := h.browser().post("/api/v1/auth/login/token", map[string]string{"token": adminToken})
	expectError(t, rr, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	if rr.Header().Get("Retry-After") != "30" {
		t.Errorf("Retry-After %q", rr.Header().Get("Retry-After"))
	}
	signInError(t, h.browser().get("/auth/login/corp"), authz.CodeAuthUnavailable)
	h.localUser("root", "Root-pass-0123456789")
	rr = h.browser().post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": "Root-pass-0123456789"})
	expectError(t, rr, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	if len(h.sessionRecords()) != 0 {
		t.Errorf("a session was made without a keyring")
	}
	// Bearer tokens work without a keyring.
	got := decode[Session](t, h.browser().get("/api/v1/session", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+adminToken) }))
	if got.Principal.Name != "token:admin" {
		t.Errorf("principal %+v", got.Principal)
	}
}

// The access summary may write a new provider user's status before the
// sign-in does: the sign-in's write still goes through, and keeps it.
func TestProviderUserStatusAfterAnotherWrite(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS, racingWriter: true})
	b := h.browser()
	if loc := redirect(t, b.providerSignIn("corp", "alice", "")); loc.Query().Get("signin_error") != "" {
		t.Fatalf("sign-in refused: %s", loc)
	}
	u := h.user("corp-alice")
	if u == nil {
		t.Fatal("no user corp-alice")
	}
	if st := u.Status; st.CreatedBy != "meshi" || st.State != authv1alpha1.UserActive || st.Username != "alice" || st.Access != "written by the access summary" {
		t.Errorf("status %+v", st)
	}
	if strings.Contains(h.logs.String(), "could not be written") {
		t.Errorf("the status write failed:\n%s", h.logs)
	}
}
