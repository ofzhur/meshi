// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// authEnv is an authenticator on a store with both tokens set, a throttle
// and a fake clock.
type authEnv struct {
	*storeEnv
	throttle *Throttle
	auth     *Authenticator
}

func newAuthEnv(t *testing.T) *authEnv {
	t.Helper()
	e := &authEnv{storeEnv: newStoreEnv(t, adminToken, viewerToken)}
	e.throttle = NewThrottle(ThrottleOptions{Now: e.clock.Now, Recorder: e.rec, Log: e.logs.logger()})
	e.auth = NewAuthenticator(AuthenticatorOptions{
		Store:    e.store,
		Throttle: e.throttle,
		Origin: func(r *http.Request) Origin {
			return Origin{Address: PeerAddress(r.RemoteAddr), RequestID: r.Header.Get("X-Test-Request-ID")}
		},
		Recorder: e.rec,
		Log:      e.logs.logger(),
		Now:      e.clock.Now,
	})
	return e
}

// request is a request from address with the Authorization headers.
func request(address string, authorization ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	r.RemoteAddr = address + ":40000"
	for _, a := range authorization {
		r.Header.Add("Authorization", a)
	}
	return r
}

func asAuthError(t testing.TB, err error) *authz.AuthError {
	t.Helper()
	var ae *authz.AuthError
	if !errors.As(err, &ae) {
		t.Fatalf("error %v (%T) is no *authz.AuthError", err, err)
	}
	return ae
}

func TestAuthenticate(t *testing.T) {
	e := newAuthEnv(t)
	for _, tt := range []struct {
		name          string
		authorization []string
		wantRole      authz.Role
		wantCode      string
	}{
		{"admin", []string{"Bearer " + adminToken}, authz.RoleAdmin, ""},
		{"viewer", []string{"Bearer " + viewerToken}, authz.RoleViewer, ""},
		{"scheme in any case", []string{"bEARER " + adminToken}, authz.RoleAdmin, ""},
		{"white space around", []string{"  Bearer   " + adminToken + "  "}, authz.RoleAdmin, ""},
		{"unknown token", []string{"Bearer not-a-token-of-any-role-0000000000"}, "", authz.CodeInvalidToken},
		{"prefix of a token", []string{"Bearer " + adminToken[:20]}, "", authz.CodeInvalidToken},
		{"token with more", []string{"Bearer " + adminToken + "x"}, "", authz.CodeInvalidToken},
		{"basic", []string{"Basic " + adminToken}, "", authz.CodeInvalidToken},
		{"no scheme", []string{adminToken}, "", authz.CodeInvalidToken},
		{"bearer alone", []string{"Bearer"}, "", authz.CodeInvalidToken},
		{"empty header", []string{""}, "", authz.CodeInvalidToken},
		{"two headers", []string{"Bearer " + adminToken, "Bearer " + adminToken}, "", authz.CodeInvalidToken},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, err := e.auth.Authenticate(request("192.0.2.10", tt.authorization...))
			if tt.wantCode != "" {
				ae := asAuthError(t, err)
				if ae.Status != http.StatusUnauthorized || ae.Code != tt.wantCode || p != nil {
					t.Fatalf("got %v %v, want 401 %s", p, err, tt.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := authz.NewTokenPrincipal(tt.wantRole)
			if p.Name != want.Name || p.Kind != authz.KindToken || p.Method != authz.MethodToken || p.TokenRole != tt.wantRole || p.SessionID != "" {
				t.Errorf("principal %+v, want %+v", p, want)
			}
			if p.Can(authz.InventoryRead, "") {
				t.Error("the principal has grants; the Authorizer gives them")
			}
		})
	}
}

func TestAuthenticateNoCredentials(t *testing.T) {
	e := newAuthEnv(t)
	p, err := e.auth.Authenticate(request("192.0.2.10"))
	if p != nil || err != authz.ErrNoCredentials { //nolint:errorlint // the contract is ErrNoCredentials itself
		t.Fatalf("got %v %v, want ErrNoCredentials itself", p, err)
	}
	if got := e.rec.Events(); len(got) != 0 {
		t.Errorf("events %+v: a request without credentials is no failure", got)
	}
}

func TestRoleOffIsInvalid(t *testing.T) {
	e := newAuthEnv(t)
	e.change(t, authz.RoleViewer, "short")
	e.clock.Add(DefaultCheckInterval)
	_, err := e.auth.Authenticate(request("192.0.2.10", "Bearer "+viewerToken))
	if ae := asAuthError(t, err); ae.Code != authz.CodeInvalidToken {
		t.Errorf("the token of a role that is off: %v", err)
	}
}

func TestFailureLog(t *testing.T) {
	ctx := context.Background()
	e := newAuthEnv(t)
	e.rec.Reset()
	fail := func(address string, n int) {
		for range n {
			r := request(address, "Bearer wrong-token-000000000000000000000000")
			r.Header.Set("X-Test-Request-ID", "req-"+address)
			if _, err := e.auth.Authenticate(r); err == nil {
				t.Fatal("a wrong token was accepted")
			}
		}
	}
	fail("203.0.113.7", 25)
	fail("198.51.100.2", 3)

	one := e.logs.containing(`"msg"="bearer token refused"`)
	if len(one) != 13 {
		t.Fatalf("%d single lines, want 10 + 3: %q", len(one), one)
	}
	if !strings.Contains(one[0], `"address"="203.0.113.7"`) || !strings.Contains(one[0], `"requestID"="req-203.0.113.7"`) {
		t.Errorf("line %q lacks the address or the request ID", one[0])
	}
	events := e.rec.Named(audit.TokenFailure)
	if len(events) != 13 {
		t.Fatalf("%d auth.token.failure events, want 13", len(events))
	}
	ev := events[0]
	if ev.Outcome != audit.Failure || ev.Reason != authz.CodeInvalidToken || ev.Source.Address != "203.0.113.7" || ev.RequestID != "req-203.0.113.7" || ev.Actor.Name != authz.NameAnonymous {
		t.Errorf("event %+v", ev)
	}

	// After the minute, the rest are one line and one event with their
	// count.
	e.clock.Add(time.Minute)
	e.auth.failures.Flush(ctx)
	agg := e.logs.containing(`"msg"="more bearer tokens refused"`)
	if len(agg) != 1 || !strings.Contains(agg[0], `"count"="15"`) || !strings.Contains(agg[0], `"address"="203.0.113.7"`) || !strings.Contains(agg[0], `"window"="2026-12-12T10:00:00Z"`) {
		t.Fatalf("aggregated lines %q, want one for 203.0.113.7 with 15", agg)
	}
	events = e.rec.Named(audit.TokenFailure)
	if len(events) != 14 || events[13].Details["count"] != "15" || events[13].Source.Address != "203.0.113.7" {
		t.Fatalf("events %+v, want an aggregated 14th with count 15", events)
	}

	// A new minute logs one by one again.
	fail("203.0.113.7", 1)
	if got := len(e.logs.containing(`"msg"="bearer token refused"`)); got != 14 {
		t.Errorf("%d single lines in the new minute, want 14", got)
	}
}

func TestTokenThrottle(t *testing.T) {
	e := newAuthEnv(t)
	e.rec.Reset()
	attempt := func(address, token string) error {
		_, err := e.auth.Authenticate(request(address, "Bearer "+token))
		return err
	}
	const attacker = "203.0.113.9"
	for i := range 30 {
		if ae := asAuthError(t, attempt(attacker, "wrong")); ae.Status != http.StatusUnauthorized {
			t.Fatalf("failure %d: %v, want 401", i+1, ae)
		}
		e.clock.Add(time.Second)
	}
	ae := asAuthError(t, attempt(attacker, "wrong"))
	if ae.Status != http.StatusTooManyRequests || ae.Code != authz.CodeTooManyFailures || ae.RetryAfter <= 0 || ae.RetryAfter > 10*time.Minute {
		t.Fatalf("31st failure: %+v, want 429 too_many_failures with Retry-After", ae)
	}
	// A valid token is never throttled; another address is not either.
	if err := attempt(attacker, adminToken); err != nil {
		t.Errorf("a valid token from a throttled address: %v", err)
	}
	if ae := asAuthError(t, attempt("198.51.100.3", "wrong")); ae.Status != http.StatusUnauthorized {
		t.Errorf("another address: %v, want 401", ae)
	}
	// An address that goes on failing stays refused; one that stops for
	// the window's length is let back in.
	e.clock.Add(9 * time.Minute)
	if ae := asAuthError(t, attempt(attacker, "wrong")); ae.Status != http.StatusTooManyRequests {
		t.Errorf("after 9 more minutes: %v, want 429", ae)
	}
	e.clock.Add(10*time.Minute + time.Second)
	if ae := asAuthError(t, attempt(attacker, "wrong")); ae.Status != http.StatusUnauthorized {
		t.Errorf("after a quiet window: %v, want 401", ae)
	}
	if got := e.rec.Named(audit.Throttled); len(got) != 1 || got[0].Source.Address != attacker || got[0].Reason != authz.CodeTooManyFailures {
		t.Errorf("auth.throttled %+v, want one for the attacker", got)
	}
}

func TestRecheck(t *testing.T) {
	e := newAuthEnv(t)
	r := request("192.0.2.10", "Bearer "+viewerToken)
	p, err := e.auth.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.auth.Recheck(r, p); err != nil {
		t.Fatalf("Recheck of a valid token: %v", err)
	}
	before := counterValue(t, tokenUses, "viewer")
	for range 3 {
		_ = e.auth.Recheck(r, p)
	}
	if got := counterValue(t, tokenUses, "viewer"); got != before {
		t.Errorf("Recheck counted %v uses", got-before)
	}

	// A token that became another role's does not hold for this one.
	e.change(t, authz.RoleViewer, "another-viewer-token-33333333333333333")
	e.change(t, authz.RoleAdmin, viewerToken)
	e.clock.Add(DefaultCheckInterval)
	if ae := asAuthError(t, e.auth.Recheck(r, p)); ae.Status != http.StatusUnauthorized || ae.Code != authz.CodeInvalidToken {
		t.Errorf("Recheck after the role changed: %v", ae)
	}
	e.change(t, authz.RoleAdmin, "")
	e.clock.Add(DefaultCheckInterval)
	if err := e.auth.Recheck(r, p); err == nil {
		t.Error("Recheck of a removed token passed")
	}

	// Principals that are not a bearer token's are not checked here.
	session := authz.NewTokenPrincipal(authz.RoleAdmin)
	session.SessionID = "s-01"
	user := &authz.Principal{Name: "user:alice", Kind: authz.KindUser}
	for _, p := range []*authz.Principal{nil, session, user} {
		if err := e.auth.Recheck(request("192.0.2.10"), p); err != nil {
			t.Errorf("Recheck of %+v: %v", p, err)
		}
	}
}

func TestAuthenticatorLogsNoToken(t *testing.T) {
	ctx := context.Background()
	e := newAuthEnv(t)
	presented := []string{"MESHI-LEAK-presented-0000000000000000000", "MESHI-LEAK-x"}
	for i := range 40 {
		for _, tok := range presented {
			_, _ = e.auth.Authenticate(request("203.0.113.7", "Bearer "+tok))
			_, _ = e.auth.Authenticate(request("203.0.113.8", "Basic "+tok))
		}
		if i%10 == 0 {
			e.clock.Add(time.Minute)
		}
	}
	e.clock.Add(time.Hour)
	e.auth.failures.Flush(ctx)
	e.throttle.refusals.Flush(ctx)
	b, err := json.Marshal(e.rec.Events())
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(e.logs.all(), "\n") + "\n" + string(b)
	if strings.Contains(all, "MESHI-LEAK") || strings.Contains(all, adminToken) {
		t.Errorf("a token leaked:\n%s", all)
	}
	if len(e.rec.Named(audit.TokenFailure)) == 0 || len(e.rec.Named(audit.Throttled)) == 0 {
		t.Error("the scenario recorded no failures or no throttling")
	}
}

func TestDefaults(t *testing.T) {
	a := NewAuthenticator(AuthenticatorOptions{})
	r := request("192.0.2.10", "Bearer "+adminToken)
	if _, err := a.Authenticate(r); err == nil {
		t.Error("a token was accepted by an authenticator without tokens")
	}
	if a.Store() == nil || a.NeedLeaderElection() {
		t.Error("defaults not filled in")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.Start(ctx); err != nil {
		t.Errorf("Start: %v", err)
	}
}

func TestBearerToken(t *testing.T) {
	for _, tt := range []struct {
		headers []string
		token   string
		has     bool
	}{
		{nil, "", false},
		{[]string{""}, "", true},
		{[]string{"Bearer abc"}, "abc", true},
		{[]string{"bearer  abc "}, "abc", true},
		{[]string{"Bearer"}, "", true},
		{[]string{"Basic abc"}, "", true},
		{[]string{"Bearer abc", "Bearer abc"}, "", true},
	} {
		r := request("192.0.2.1", tt.headers...)
		if got := BearerToken(r); got != tt.token {
			t.Errorf("%q: BearerToken %q, want %q", tt.headers, got, tt.token)
		}
		if got := HasAuthorization(r); got != tt.has {
			t.Errorf("%q: HasAuthorization %v, want %v", tt.headers, got, tt.has)
		}
	}
}

func TestPeerOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.1:1234":         "192.0.2.1",
		"192.0.2.1":              "192.0.2.1",
		"[2001:db8::1]:443":      "2001:db8::1",
		"2001:db8::1":            "2001:db8::1",
		"[::ffff:192.0.2.1]:80":  "192.0.2.1",
		"[fe80::1%eth0]:80":      "fe80::1",
		"pipe":                   "pipe",
		"":                       "",
		"[2001:DB8:0::1]:8080":   "2001:db8::1",
		"example.com:80":         "example.com:80",
		"@":                      "@",
		"192.0.2.1:not-a-port":   "192.0.2.1",
		"[::1]:1234":             "::1",
		"0000:0000::0001":        "::1",
		"::ffff:10.1.2.3":        "10.1.2.3",
		"203.0.113.300:1":        "203.0.113.300:1",
		"[203.0.113.4]:1":        "203.0.113.4",
		" 192.0.2.1:1":           " 192.0.2.1:1",
		"192.0.2.1:1:2":          "192.0.2.1:1:2",
		"[2001:db8::1]":          "[2001:db8::1]",
		"127.0.0.1:0":            "127.0.0.1",
		"[::ffff:7f00:1]:65535":  "127.0.0.1",
		"[2001:db8::1%25en0]:80": "2001:db8::1",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = in
		if got := PeerOrigin(r); got.Address != want || got.RequestID != "" {
			t.Errorf("PeerOrigin(%q) = %+v, want address %q", in, got, want)
		}
	}
}
