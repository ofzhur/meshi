// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/session"
)

const (
	rootPassword = "Root-pass-0123456789"
	veraPassword = "Vera-pass-0123456789"
)

// withPage sends another page value than the browser's own; none for "".
func withPage(value string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Del(PageHeader)
		if value != "" {
			r.Header.Set(PageHeader, value)
		}
	}
}

func (b *browser) signIn(name, pw string) SignInStep {
	b.h.t.Helper()
	b.h.clock.Add(time.Second)
	return decode[SignInStep](b.h.t, b.post("/api/v1/auth/login/password", map[string]string{"username": name, "password": pw}))
}

// TestSessionNeedsItsPage: on an http address the cookie of a local user's
// session opens nothing without the value its page got.
func TestSessionNeedsItsPage(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTP})
	h.localUser("root", rootPassword)
	b := h.browser()
	if step := b.signIn("root", rootPassword); step.Next != "done" || b.page == "" {
		t.Fatalf("the sign-in: %+v, a value: %v", step, b.page != "")
	}
	if s := decode[Session](t, b.get("/api/v1/session")); s.Principal.Name != "user:root" {
		t.Errorf("with the value: %+v", s.Principal)
	}

	// The same user in another browser has another value.
	h.clock.Add(time.Second)
	other := h.browser()
	other.signIn("root", rootPassword)
	for name, value := range map[string]string{
		"none": "", "the one of another session": other.page, "the cookie": b.sessionCookie(), "a guess": "x",
	} {
		h.clock.Add(time.Minute)
		expectError(t, b.get("/api/v1/session", withPage(value)), http.StatusUnauthorized, authz.CodePageValueRequired)
		expectError(t, b.post("/api/v1/session/activity", nil, withPage(value)), http.StatusUnauthorized, authz.CodePageValueRequired)
		h.secret("Another-pass-123456789")
		expectError(t, b.post("/api/v1/session/password", map[string]string{"currentPassword": rootPassword, "newPassword": "Another-pass-123456789"}, withPage(value)),
			http.StatusUnauthorized, authz.CodePageValueRequired)
		if ev := h.events(audit.SessionFailure); len(ev) == 0 || ev[len(ev)-1].Reason != authz.CodePageValueRequired || ev[len(ev)-1].Details["user"] != "root" ||
			ev[len(ev)-1].Target == nil || ev[len(ev)-1].Source.Address != "192.0.2.10" {
			t.Errorf("%s: the audit log says %+v", name, ev)
		}
	}
	// A refused request is no activity, and ends nothing.
	if s := decode[Session](t, b.get("/api/v1/session")); s.Principal.Name != "user:root" {
		t.Errorf("the session is over: %+v", s.Principal)
	}

	// A change of the password makes a new session, with a new value.
	old := b.page
	h.clock.Add(time.Second)
	h.secret("Plum-lantern-Quartz-4821")
	expectStatus(t, b.post("/api/v1/session/password", map[string]string{"currentPassword": rootPassword, "newPassword": "Plum-lantern-Quartz-4821"}), http.StatusNoContent)
	if b.page == old {
		t.Error("the new session has the old value")
	}
	decode[Session](t, b.get("/api/v1/session"))
	expectError(t, b.get("/api/v1/session", withPage(old)), http.StatusUnauthorized, authz.CodePageValueRequired)

	// To end the session the cookie is enough: nobody is kept signed in.
	before := len(h.sessionRecords())
	expectStatus(t, b.post("/api/v1/auth/logout", nil, withPage("")), http.StatusOK)
	if n := len(h.sessionRecords()); n != before-1 || b.sessionCookie() != "" {
		t.Errorf("%d of %d sessions are left", n, before)
	}
}

// TestSignInStepsNeedTheirPage: the cookie between two steps of a sign-in on
// an http address is worth nothing alone either: whoever reads it cannot sign
// in in place of the person who gave the password.
func TestSignInStepsNeedTheirPage(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTP, mfaRequired: true})
	h.localUser("vera", veraPassword)
	b := h.browser()
	if step := b.signIn("vera", veraPassword); step.Next != "mfa-enrollment" || b.page == "" {
		t.Fatalf("%+v", step)
	}
	first := b.page
	for _, value := range []string{"", "x"} {
		expectError(t, b.post("/api/v1/auth/login/mfa-enrollment", nil, withPage(value)), http.StatusUnauthorized, authz.CodePageValueRequired)
	}
	enr := decode[TOTPEnrollment](t, b.post("/api/v1/auth/login/mfa-enrollment", nil))
	h.secret(enr.Secret)
	seed, err := totp.DecodeSeed(enr.Secret)
	if err != nil {
		t.Fatal(err)
	}
	code := h.code(seed)
	expectError(t, b.post("/api/v1/auth/login/mfa-enrollment/confirm", map[string]string{"code": code}, withPage(first)), http.StatusUnauthorized, authz.CodePageValueRequired)
	done := decode[SignInStep](t, b.post("/api/v1/auth/login/mfa-enrollment/confirm", map[string]string{"code": code}))
	h.secret(done.RecoveryCodes...)
	if done.Next != "done" {
		t.Fatalf("%+v", done)
	}
	decode[Session](t, b.get("/api/v1/session"))

	b2 := h.browser()
	if step := b2.signIn("vera", veraPassword); step.Next != "mfa" {
		t.Fatalf("%+v", step)
	}
	code = h.code(seed)
	failed := h.user("vera").Status.FailedAttempts
	expectError(t, b2.post("/api/v1/auth/login/mfa", map[string]string{"code": code}, withPage("")), http.StatusUnauthorized, authz.CodePageValueRequired)
	expectError(t, b2.post("/api/v1/auth/login/password-change", map[string]string{"newPassword": "Plum-lantern-Quartz-4821"}, withPage("")), http.StatusUnauthorized, authz.CodePageValueRequired)
	if n := h.user("vera").Status.FailedAttempts; n != failed {
		t.Errorf("a request without the value counted for vera's lock: %d", n)
	}
	if step := decode[SignInStep](t, b2.post("/api/v1/auth/login/mfa", map[string]string{"code": code})); step.Next != "done" {
		t.Errorf("%+v", step)
	}
	// Without a step there is nothing a value belongs to.
	expectError(t, h.browser().post("/api/v1/auth/login/mfa", map[string]string{"code": "123456"}), http.StatusUnauthorized, authz.CodeInvalidSession)
	expectError(t, h.browser().post("/api/v1/auth/login/mfa", map[string]string{"code": "123456"}, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "meshi-step", Value: "v1.forged.AAAA"})
	}), http.StatusUnauthorized, authz.CodeInvalidSession)
}

// TestWrongPageValuesAreThrottled: a wrong value counts for the address like
// any wrong credential, and one page that is behind counts once a minute.
func TestWrongPageValuesAreThrottled(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTP})
	h.localUser("root", rootPassword)
	b := h.browser()
	b.signIn("root", rootPassword)
	for range 100 {
		expectError(t, b.get("/api/v1/session", withPage("the value of a page that is behind")), http.StatusUnauthorized, authz.CodePageValueRequired)
		expectError(t, b.get("/api/v1/session", withPage("")), http.StatusUnauthorized, authz.CodePageValueRequired)
	}
	tries := 0
	for ; tries < 100; tries++ {
		if rr := b.get("/api/v1/session", withPage(fmt.Sprint("guess ", tries))); rr.Code == http.StatusTooManyRequests {
			break
		}
	}
	if tries == 0 || tries >= 100 {
		t.Errorf("throttled after %d guesses", tries)
	}
	// The log has the first ones of a minute, not hundreds.
	if n := len(h.events(audit.SessionFailure)); n == 0 || n > 20 {
		t.Errorf("%d lines in the audit log", n)
	}
}

// TestNoPageValueNeeded: with https a cookie goes to meshi alone, and
// sessions of shared tokens and of providers are as they were.
func TestNoPageValueNeeded(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	h.localUser("root", rootPassword)
	b := h.browser()
	if step := b.signIn("root", rootPassword); step.Next != "done" || b.page != "" {
		t.Errorf("with https there is a value: %+v", step)
	}
	decode[Session](t, b.get("/api/v1/session"))
	if m := decode[AuthMethods](t, b.get("/api/v1/auth/methods")); m.PageValue {
		t.Error("the page is told that it needs a value")
	}

	h = newHarness(t, options{publicURL: publicHTTP})
	if m := decode[AuthMethods](t, h.browser().get("/api/v1/auth/methods")); !m.PageValue {
		t.Error("the page is not told that it needs a value")
	}
	b = h.browser()
	signedInWithToken(t, b, adminToken)
	decode[Session](t, b.get("/api/v1/session", withPage("")))
	b2 := h.browser()
	redirect(t, b2.providerSignIn("corp", "alice", ""))
	decode[Session](t, b2.get("/api/v1/session", withPage("")))
	if b.page != "" || b2.page != "" {
		t.Error("a session of a token or a provider has a value")
	}
	// A bearer token beside the cookie is what counts, as ever.
	h.localUser("root", rootPassword)
	b3 := h.browser()
	b3.signIn("root", rootPassword)
	if s := decode[Session](t, b3.get("/api/v1/session", withPage(""), func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+adminToken) })); s.Principal.Name != "token:admin" {
		t.Errorf("a token beside the cookie: %+v", s.Principal)
	}
}

// TestStreamNeedsItsPage: an event stream goes on only with the value it
// began with.
func TestStreamNeedsItsPage(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTP})
	h.localUser("root", rootPassword)
	b := h.browser()
	b.signIn("root", rootPassword)
	req := httptest.NewRequest(http.MethodGet, publicHTTP+"/api/v1/events", nil)
	req.AddCookie(&http.Cookie{Name: CookieName(session.SessionCookie, h.cfg), Value: b.sessionCookie()})
	req.Header.Set(PageHeader, b.page)
	a := h.svc.Authenticator()
	p, err := a.Authenticate(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Recheck(req, p); err != nil {
		t.Errorf("with the value: %v", err)
	}
	before := len(h.events(audit.SessionFailure))
	req.Header.Del(PageHeader)
	if err := a.Recheck(req, p); err == nil {
		t.Error("the stream goes on without the value")
	}
	if n := len(h.events(audit.SessionFailure)) - before; n != 0 {
		t.Errorf("a recheck wrote %d lines to the audit log", n)
	}
	if _, err := a.Authenticate(req); err == nil {
		t.Error("a stream begins without the value")
	}
}

// TestNamesOfThisMachine: at an http publicURL of this machine, localhost,
// 127.0.0.1 and [::1] are one place for a local user.
func TestNamesOfThisMachine(t *testing.T) {
	for _, publicURL := range []string{"http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080"} {
		t.Run(publicURL, func(t *testing.T) {
			h := newHarness(t, options{publicURL: publicURL})
			h.localUser("root", rootPassword)
			for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080", "LOCALHOST:8080"} {
				b := h.browser()
				b.host = host
				m := decode[AuthMethods](t, b.get("/api/v1/auth/methods"))
				if !m.Sessions || m.Local == nil || !m.PageValue {
					t.Errorf("%s: the page offers %+v", host, m)
				}
				if step := b.signIn("root", rootPassword); step.Next != "done" {
					t.Fatalf("%s: %+v", host, step)
				}
				if s := decode[Session](t, b.get("/api/v1/session")); s.Principal.Name != "user:root" {
					t.Errorf("%s: %+v", host, s.Principal)
				}
				expectStatus(t, b.post("/api/v1/session/activity", nil), http.StatusNoContent)
				expectStatus(t, b.post("/api/v1/auth/logout", nil), http.StatusOK)
			}
			// Another program of this machine, and another machine.
			for _, host := range []string{"10.0.0.1:8080", "meshi.example.com:8080", "127.0.0.2:8080"} {
				b := h.browser()
				b.host = host
				if m := decode[AuthMethods](t, b.get("/api/v1/auth/methods")); m.Sessions || m.Local != nil {
					t.Errorf("%s: the page offers %+v", host, m)
				}
			}
			// A provider knows one address to come back to.
			for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080"} {
				b := h.browser()
				b.host = host
				loc := redirect(t, b.get("/auth/login/corp?return=/hosts"))
				own := strings.HasSuffix(publicURL, "//"+host)
				at := publicURL
				if own {
					at = ""
				}
				if m := decode[AuthMethods](t, b.get("/api/v1/auth/methods")); len(m.IdentityProviders) == 0 || m.IdentityProvidersAt != at {
					t.Errorf("%s: %d providers, their buttons work at %q, want %q", host, len(m.IdentityProviders), m.IdentityProvidersAt, at)
				}
				if atProvider := strings.HasPrefix(loc.String(), h.corp.Issuer()); atProvider != own {
					t.Errorf("a sign-in with the provider at %s goes to %s", host, loc)
				}
				if !own && (!strings.HasPrefix(loc.String(), publicURL+"/auth/login/corp") || !strings.Contains(loc.RawQuery, "return")) {
					t.Errorf("a sign-in with the provider at %s goes to %s", host, loc)
				}
			}
		})
	}
	// A shared token makes a session at publicURL's own name only: its cookie
	// goes by itself to every program on that name, and no page value stands
	// against that. At the others the page keeps the token, as before, also
	// where tokens.uiSignIn is off.
	for _, ui := range []bool{true, false} {
		h := newHarness(t, options{publicURL: "http://localhost:8080", uiSignIn: &ui})
		for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080"} {
			b := h.browser()
			b.host = host
			own := host == "localhost:8080"
			if m := decode[AuthMethods](t, b.get("/api/v1/auth/methods")); m.Tokens != (ui || !own) || m.TokenSessions != (ui && own) {
				t.Errorf("uiSignIn %v, %s: the page offers %+v", ui, host, m)
			}
			rr := b.post("/api/v1/auth/login/token", map[string]string{"token": adminToken})
			if own && ui {
				expectStatus(t, rr, http.StatusOK)
				continue
			}
			expectError(t, rr, http.StatusNotFound, codeNotFound)
			if b.sessionCookie() != "" {
				t.Errorf("uiSignIn %v, %s: a cookie that is token:admin by itself", ui, host)
			}
			if s := decode[Session](t, b.get("/api/v1/session", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+adminToken) })); s.Principal.Name != "token:admin" {
				t.Errorf("%s: the token as a bearer token is %+v", host, s.Principal)
			}
		}
	}
	// The other names count with the port of publicURL alone: another port
	// is another program.
	h := newHarness(t, options{publicURL: "http://localhost:8080"})
	b := h.browser()
	b.host = "127.0.0.1:9090"
	if m := decode[AuthMethods](t, b.get("/api/v1/auth/methods")); m.Sessions {
		t.Errorf("another port: %+v", m)
	}
	h = newHarness(t, options{publicURL: publicHTTPS})
	b = h.browser()
	b.host = "localhost"
	if m := decode[AuthMethods](t, b.get("/api/v1/auth/methods")); m.Sessions {
		t.Errorf("an https publicURL: %+v", m)
	}
	rr := b.post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": rootPassword})
	if body := rr.Body.String(); !strings.Contains(body, `open meshi at `+publicHTTPS+`"`) {
		t.Errorf("an https publicURL: %s", body)
	}
	expectStatus(t, rr, http.StatusNotFound)
}

// TestBuiltInAtEveryPort: nobody has written the publicURL of the settings that
// meshi has built in, so people sign in at every port of this machine that
// leads to meshi, as with a tunnel or a container's port that is published as
// another one. At another name than this machine's they do not, and the answer
// says where they do.
func TestBuiltInAtEveryPort(t *testing.T) {
	h := newHarness(t, options{publicURL: "http://127.0.0.1:8080"})
	h.cfg.BuiltIn = true
	h.svc.SetConfig(h.cfg)
	h.localUser("root", rootPassword)
	for _, host := range []string{"127.0.0.1:8080", "127.0.0.1:18080", "localhost:9000", "[::1]:7000", "localhost"} {
		b := h.browser()
		b.host = host
		if step := b.signIn("root", rootPassword); step.Next != "done" {
			t.Fatalf("%s: %+v", host, step)
		}
		if s := decode[Session](t, b.get("/api/v1/session")); s.Principal.Name != "user:root" {
			t.Errorf("%s: %+v", host, s.Principal)
		}
	}
	for _, host := range []string{"192.0.2.7:8080", "meshi.example.com", "127.0.0.2:8080", "localhost.example.com:8080"} {
		b := h.browser()
		b.host = host
		rr := b.post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": rootPassword})
		if body := rr.Body.String(); !strings.Contains(body, "open meshi at http://127.0.0.1:8080, on a machine where that leads to meshi") || b.sessionCookie() != "" {
			t.Errorf("%s: %s", host, body)
		}
		expectStatus(t, rr, http.StatusNotFound)
	}
}

// TestTokenFieldOnlyWithTokens: the page has a field for a shared token only
// where there is one.
func TestTokenFieldOnlyWithTokens(t *testing.T) {
	no := false
	for _, c := range []struct {
		name   string
		o      options
		tokens map[authz.Role]string
		want   bool
	}{
		{"tokens", options{publicURL: publicHTTPS}, map[authz.Role]string{authz.RoleViewer: viewerToken}, true},
		{"no tokens", options{publicURL: publicHTTPS}, nil, false},
		{"no tokens and no sign-in", options{}, nil, false},
		{"tokens and no sign-in", options{}, map[authz.Role]string{authz.RoleAdmin: adminToken}, true},
		{"tokens that the page does not take", options{publicURL: publicHTTPS, uiSignIn: &no}, map[authz.Role]string{authz.RoleAdmin: adminToken}, false},
		{"nobody can tell", options{publicURL: publicHTTPS, noTokens: true}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.o)
			h.source.tokens = c.tokens
			if m := decode[AuthMethods](t, h.browser().get("/api/v1/auth/methods")); m.Tokens != c.want {
				t.Errorf("the page offers %+v", m)
			}
		})
	}
}

// TestNewAppAfterARecoveryCode: whoever signs in with a recovery code sets up
// a new app in the same sign-in, on http as on https.
func TestNewAppAfterARecoveryCode(t *testing.T) {
	for _, publicURL := range []string{publicHTTPS, publicHTTP} {
		t.Run(publicURL, func(t *testing.T) {
			h := newHarness(t, options{publicURL: publicURL, mfaRequired: true})
			h.localUser("vera", veraPassword)
			b := h.browser()
			b.signIn("vera", veraPassword)
			enr := decode[TOTPEnrollment](t, b.post("/api/v1/auth/login/mfa-enrollment", nil))
			h.secret(enr.Secret)
			seed, err := totp.DecodeSeed(enr.Secret)
			if err != nil {
				t.Fatal(err)
			}
			done := decode[SignInStep](t, b.post("/api/v1/auth/login/mfa-enrollment/confirm", map[string]string{"code": h.code(seed)}))
			h.secret(done.RecoveryCodes...)
			b2 := h.browser()
			b2.signIn("vera", veraPassword)
			if step := decode[SignInStep](t, b2.post("/api/v1/auth/login/mfa", map[string]string{"code": h.code(seed)})); step.Next != "done" || step.NewAppTicket != "" {
				t.Errorf("a sign-in with the app: %+v", step)
			}

			lost := h.browser()
			lost.signIn("vera", veraPassword)
			rr := lost.post("/api/v1/auth/login/mfa", map[string]string{"recoveryCode": done.RecoveryCodes[0]})
			step := decode[SignInStep](t, rr)
			if step.Next != "done" || step.NewAppTicket == "" || *step.RecoveryCodesLeft != 9 {
				t.Fatalf("a sign-in with a recovery code: next %q, %v codes left, a ticket: %v", step.Next, step.RecoveryCodesLeft, step.NewAppTicket != "")
			}
			h.secret(step.NewAppTicket)
			for name, values := range rr.Header() {
				if strings.Contains(strings.Join(values, " "), step.NewAppTicket) {
					t.Errorf("the ticket is in the header %s", name)
				}
			}
			ticket := map[string]string{"ticket": step.NewAppTicket}
			const path = "/api/v1/session/mfa/totp/recovered"
			// Only this session has it.
			expectError(t, b2.post(path, ticket), http.StatusConflict, "conflict")
			expectError(t, lost.post(path, map[string]string{"ticket": ""}), http.StatusConflict, "conflict")
			expectError(t, h.browser().post(path, ticket), http.StatusUnauthorized, authz.CodeUnauthorized)
			tb := h.browser()
			signedInWithToken(t, tb, adminToken)
			expectError(t, tb.post(path, ticket), http.StatusForbidden, authz.CodeForbidden)

			enr = decode[TOTPEnrollment](t, lost.post(path, ticket))
			h.secret(enr.Secret)
			if seed, err = totp.DecodeSeed(enr.Secret); err != nil {
				t.Fatal(err)
			}
			before := lost.sessionCookie()
			codes := decode[RecoveryCodes](t, lost.post("/api/v1/session/mfa/totp/confirm", map[string]string{"code": h.code(seed)}))
			h.secret(codes.RecoveryCodes...)
			if len(codes.RecoveryCodes) != 10 || lost.sessionCookie() == before {
				t.Errorf("%d codes", len(codes.RecoveryCodes))
			}
			if s := decode[Session](t, lost.get("/api/v1/session")); !s.Principal.MFA {
				t.Errorf("the session after it: %+v", s.Principal)
			}
			expectError(t, b2.get("/api/v1/session"), http.StatusUnauthorized, authz.CodeSessionEnded)
			expectError(t, lost.post(path, ticket), http.StatusConflict, "conflict")

			var outcomes []string
			for _, ev := range h.events(audit.MFAEnrollmentStarted) {
				outcomes = append(outcomes, ev.Outcome)
				if ev.Actor.Name != "user:vera" || ev.Source.Address == "" || ev.RequestID == "" {
					t.Errorf("the audit log says %+v", ev)
				}
			}
			if !slices.Equal(outcomes, []string{audit.Failure, audit.Failure, audit.Success, audit.Failure}) {
				t.Errorf("the audit log says %v", outcomes)
			}
		})
	}
}

// TestLastProviderManagerStaysActive: whoever manages access by a group of a
// provider counts by the groups of their last sign-in, and is no more
// inactive than a local user when they are the last one.
func TestLastProviderManagerStaysActive(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTPS})
	h.localUser("root", rootPassword)
	h.localUser("vera", veraPassword)
	redirect(t, h.browser().providerSignIn("corp", "alice", ""))
	redirect(t, h.browser().providerSignIn("corp", "bob", ""))
	groups := func(name string) string { return h.user(name).Annotations["auth.meshi.zhurko.de/sign-in-groups"] }
	if a, b := groups("corp-alice"), groups("corp-bob"); !strings.Contains(a, `"meshi-admins"`) || strings.Contains(b, "meshi-admins") || !strings.Contains(b, `"meshi-viewers"`) {
		t.Errorf("the groups are %s and %s", a, b)
	}

	// Alice signed in last of the two managers: root is out, she is not.
	h.clock.Add(91 * 24 * time.Hour)
	expectError(t, h.browser().post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": rootPassword}), http.StatusUnauthorized, authz.CodeUserInactive)
	signInError(t, h.browser().providerSignIn("corp", "bob", ""), authz.SignInUserInactive)
	redirect(t, h.browser().providerSignIn("corp", "alice", ""))
	states := map[string]string{}
	for _, u := range h.users() {
		states[u.Name] = h.svc.userOf(h.ctx, &u, h.authz.Snapshot(), h.clock.Now()).State
	}
	if states["corp-alice"] != "Active" || states["root"] != "Inactive" || states["corp-bob"] != "Inactive" || states["vera"] != "Inactive" {
		t.Errorf("the states are %v", states)
	}
}
