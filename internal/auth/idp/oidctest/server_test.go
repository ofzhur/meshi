// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidctest_test

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
)

// redirectURL is the client's redirect URI in these tests.
const redirectURL = "https://meshi.example.com/auth/callback/test"

// flow is a client of a fake: go-oidc for discovery and verification,
// x/oauth2 for the code exchange, as meshi uses them.
type flow struct {
	t        *testing.T
	s        *oidctest.Server
	ctx      context.Context
	provider *oidc.Provider
	cfg      oauth2.Config
}

// newFlow discovers s and makes a client of it.
func newFlow(t *testing.T, s *oidctest.Server) *flow {
	t.Helper()
	ctx := oidc.ClientContext(t.Context(), s.Client())
	p, err := oidc.NewProvider(ctx, s.Issuer())
	if err != nil {
		t.Fatalf("discovery: %v", err)
	}
	scopes := []string{oidc.ScopeOpenID, "profile", "email"}
	return &flow{t: t, s: s, ctx: ctx, provider: p, cfg: oauth2.Config{
		ClientID:     s.ClientID(),
		ClientSecret: s.ClientSecret(),
		Endpoint:     p.Endpoint(),
		RedirectURL:  redirectURL,
		Scopes:       scopes,
	}}
}

// attempt is one sign-in's client side.
type attempt struct {
	state, nonce, verifier string
	callback               *url.URL
}

// authURL is the authorization URL of a, with PKCE, state and nonce, and
// extra parameters.
func (f *flow) authURL(a *attempt, extra ...oauth2.AuthCodeOption) string {
	if a.state == "" {
		a.state, a.nonce, a.verifier = oauth2.GenerateVerifier(), oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	}
	opts := append([]oauth2.AuthCodeOption{oidc.Nonce(a.nonce), oauth2.S256ChallengeOption(a.verifier)}, extra...)
	return f.cfg.AuthCodeURL(a.state, opts...)
}

// signIn runs the browser part as the identity name and checks that the
// callback carries a code and the state.
func (f *flow) signIn(name string, extra ...oauth2.AuthCodeOption) *attempt {
	f.t.Helper()
	a := &attempt{}
	cb, err := f.s.Authorize(f.ctx, f.authURL(a, extra...), name)
	if err != nil {
		f.t.Fatalf("authorizing as %s: %v", name, err)
	}
	if !strings.HasPrefix(cb.String(), redirectURL+"?") {
		f.t.Fatalf("redirected to %s://%s%s, want the redirect URI", cb.Scheme, cb.Host, cb.Path)
	}
	if e := cb.Query().Get("error"); e != "" {
		f.t.Fatalf("authorization error %q: %s", e, cb.Query().Get("error_description"))
	}
	if cb.Query().Get("code") == "" || cb.Query().Get("state") != a.state {
		f.t.Fatal("the callback lacks the code or the state")
	}
	a.callback = cb
	return a
}

// exchange redeems a's code and returns the token and the raw ID token.
func (f *flow) exchange(a *attempt) (*oauth2.Token, string, error) {
	tok, err := f.cfg.Exchange(f.ctx, a.callback.Query().Get("code"), oauth2.VerifierOption(a.verifier))
	if err != nil {
		return nil, "", err
	}
	raw, _ := tok.Extra("id_token").(string)
	return tok, raw, nil
}

// verify checks a raw ID token as meshi's verifier does.
func (f *flow) verify(raw string) (*oidc.IDToken, error) {
	return f.provider.Verifier(&oidc.Config{ClientID: f.s.ClientID()}).Verify(f.ctx, raw)
}

// signInAndVerify signs in as name and returns the verified ID token's
// claims, its token and the attempt.
func (f *flow) signInAndVerify(name string, extra ...oauth2.AuthCodeOption) (map[string]any, *oauth2.Token, *attempt) {
	f.t.Helper()
	a := f.signIn(name, extra...)
	tok, raw, err := f.exchange(a)
	if err != nil {
		f.t.Fatalf("exchanging the code: %v", err)
	}
	if raw == "" {
		f.t.Fatal("the token answer has no id_token")
	}
	idt, err := f.verify(raw)
	if err != nil {
		f.t.Fatalf("verifying the ID token: %v", err)
	}
	if err := idt.VerifyAccessToken(tok.AccessToken); err != nil {
		f.t.Errorf("at_hash: %v", err)
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		f.t.Fatal(err)
	}
	if claims["nonce"] != a.nonce {
		f.t.Error("the ID token's nonce is not the request's")
	}
	return claims, tok, a
}

// userinfo reads userinfo with tok.
func (f *flow) userinfo(tok *oauth2.Token) map[string]any {
	f.t.Helper()
	ui, err := f.provider.UserInfo(f.ctx, oauth2.StaticTokenSource(tok))
	if err != nil {
		f.t.Fatalf("userinfo: %v", err)
	}
	var c map[string]any
	if err := ui.Claims(&c); err != nil {
		f.t.Fatal(err)
	}
	return c
}

// unverified decodes a JWT's header and claims without checking it.
func unverified(t *testing.T, raw string) (header, claims map[string]any) {
	t.Helper()
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		t.Fatalf("a JWT has 3 parts, this one %d", len(parts))
	}
	for i, dst := range []*map[string]any{&header, &claims} {
		b, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, dst); err != nil {
			t.Fatal(err)
		}
	}
	return header, claims
}

// strs turns a JSON array into strings.
func strs(v any) []string {
	a, _ := v.([]any)
	out := make([]string, 0, len(a))
	for _, x := range a {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func TestEveryPresetSignsIn(t *testing.T) {
	for _, p := range oidctest.Presets {
		t.Run(string(p), func(t *testing.T) {
			s := oidctest.Start(t, oidctest.Options{Preset: p, Identities: oidctest.People(p), ISSParameter: true})
			f := newFlow(t, s)
			if p == oidctest.Okta {
				f.cfg.Scopes = append(f.cfg.Scopes, "groups")
			}
			claims, tok, a := f.signInAndVerify("alice")
			alice, _ := s.Identity("alice")
			if claims["sub"] != alice.Subject || claims["iss"] != s.Issuer() || claims["aud"] != s.ClientID() {
				t.Errorf("sub, iss, aud: %v %v %v", claims["sub"], claims["iss"], claims["aud"])
			}
			if a.callback.Query().Get("iss") != s.Issuer() {
				t.Errorf("iss parameter %q, want the issuer", a.callback.Query().Get("iss"))
			}
			if _, ok := claims["auth_time"]; !ok {
				t.Error("no auth_time")
			}
			ui := f.userinfo(tok)
			if ui["sub"] != alice.Subject {
				t.Errorf("userinfo sub %v, want the ID token's", ui["sub"])
			}

			switch p {
			case oidctest.Google:
				if claims["hd"] != oidctest.ExampleDomain || claims["azp"] != s.ClientID() || claims["email_verified"] != true {
					t.Errorf("hd, azp, email_verified: %v %v %v", claims["hd"], claims["azp"], claims["email_verified"])
				}
				if _, ok := claims["groups"]; ok {
					t.Error("Google sends no groups")
				}
				if _, ok := claims["preferred_username"]; ok {
					t.Error("Google sends no preferred_username")
				}
				if s.EndSessionURL() != "" {
					t.Error("Google has no end_session_endpoint")
				}
			case oidctest.Entra:
				if !strings.HasSuffix(s.Issuer(), "/"+oidctest.DefaultTenantID+"/v2.0") {
					t.Errorf("issuer %s", s.Issuer())
				}
				if claims["tid"] != oidctest.DefaultTenantID || claims["oid"] == nil || claims["ver"] != "2.0" || claims["preferred_username"] != "alice@example.com" {
					t.Errorf("tid, oid, ver, preferred_username: %v %v %v %v", claims["tid"], claims["oid"], claims["ver"], claims["preferred_username"])
				}
				if g := strs(claims["groups"]); !slices.Equal(g, []string{oidctest.EntraGroupUsers, oidctest.EntraGroupAdmins}) {
					t.Errorf("groups %v", g)
				}
				if !slices.Equal(strs(claims["amr"]), []string{"pwd", "mfa"}) {
					t.Errorf("amr %v", claims["amr"])
				}
				if _, ok := ui["groups"]; ok {
					t.Error("Entra's userinfo has no groups")
				}
			case oidctest.Keycloak:
				if !strings.HasSuffix(s.Issuer(), "/realms/"+oidctest.DefaultRealm) {
					t.Errorf("issuer %s", s.Issuer())
				}
				if g := strs(claims["groups"]); !slices.Equal(g, []string{"/meshi-users", "/meshi-admins"}) {
					t.Errorf("groups %v", g)
				}
				if claims["azp"] != s.ClientID() || claims["acr"] != "1" || claims["typ"] != "ID" {
					t.Errorf("azp, acr, typ: %v %v %v", claims["azp"], claims["acr"], claims["typ"])
				}
			case oidctest.Okta:
				if !strings.HasSuffix(s.Issuer(), "/oauth2/default") {
					t.Errorf("issuer %s", s.Issuer())
				}
				if g := strs(claims["groups"]); !slices.Equal(g, []string{"meshi-users", "meshi-admins"}) {
					t.Errorf("groups %v", g)
				}
			case oidctest.GitLab:
				if claims["nickname"] != "alice" || !slices.Equal(strs(claims["groups_direct"]), []string{"meshi-users", "meshi-admins"}) {
					t.Errorf("nickname, groups_direct: %v %v", claims["nickname"], claims["groups_direct"])
				}
				if _, ok := claims["groups"]; ok {
					t.Error("GitLab's ID token has groups_direct, not groups")
				}
				if g := strs(ui["groups"]); !slices.Equal(g, []string{"meshi-users", "meshi-admins"}) {
					t.Errorf("userinfo groups %v", g)
				}
			case oidctest.Auth0:
				if !strings.HasSuffix(s.Issuer(), "/") {
					t.Errorf("issuer %s has no trailing slash", s.Issuer())
				}
			case oidctest.Generic:
				if claims["preferred_username"] != "alice" || claims["name"] != "Alice Example" || claims["email"] != "alice@example.com" {
					t.Errorf("profile and email claims: %v", claims)
				}
				if g := strs(claims["groups"]); !slices.Equal(g, []string{"meshi-users", "meshi-admins"}) {
					t.Errorf("groups %v", g)
				}
				if _, ok := claims["azp"]; ok {
					t.Error("a generic provider sends no azp")
				}
			}
		})
	}
}

func TestPeople(t *testing.T) {
	for _, p := range oidctest.Presets {
		people := oidctest.People(p)
		names := map[string]bool{}
		subjects := map[string]bool{}
		for _, id := range people {
			names[id.Name] = true
			subjects[id.Subject] = true
			if !id.EmailVerified || id.Email == "" {
				t.Errorf("%s %s: email %q verified %v", p, id.Name, id.Email, id.EmailVerified)
			}
		}
		if len(names) != 4 || !names["alice"] || !names["bob"] || !names["carol"] || !names["dave"] || len(subjects) != 4 {
			t.Errorf("%s: people %v, subjects %d", p, names, len(subjects))
		}
		if again := oidctest.People(p); again[0].Subject != people[0].Subject {
			t.Errorf("%s: subjects differ between calls", p)
		}
	}
	google := oidctest.People(oidctest.Google)
	for _, id := range google {
		_, hd := id.Claims["hd"]
		if hd != (id.Name != "dave") {
			t.Errorf("google %s: hd %v", id.Name, id.Claims["hd"])
		}
	}
	if s := google[0].Subject; len(s) != 21 || strings.Trim(s, "0123456789") != "" {
		t.Errorf("google subject %q is not 21 digits", s)
	}
	if s := oidctest.People(oidctest.Okta)[0].Subject; !strings.HasPrefix(s, "00u") || len(s) != 20 {
		t.Errorf("okta subject %q", s)
	}
	if g := oidctest.People(oidctest.Keycloak)[0].Groups; !slices.Equal(g, []string{"/meshi-users", "/meshi-admins"}) {
		t.Errorf("keycloak groups %v", g)
	}
	dave := oidctest.People(oidctest.Generic)[3]
	if dave.Name != "dave" || len(dave.Groups) != 0 || !strings.HasSuffix(dave.Email, "@"+oidctest.OtherDomain) {
		t.Errorf("dave %+v", dave)
	}
}

func TestPickerPage(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Keycloak, Identities: oidctest.People(oidctest.Keycloak)})
	f := newFlow(t, s)
	a := &attempt{}
	client := noFollow(s)
	resp, body := get(t, client, f.authURL(a))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("picker page: %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "form-action") || strings.Contains(body, "<script") {
		t.Errorf("CSP %q (no form-action, no scripts)", csp)
	}
	for _, name := range []string{"alice", "bob", "carol", "dave"} {
		if !strings.Contains(body, `<button type="submit" name="user" value="`+name+`">`+name+`</button>`) {
			t.Errorf("no button for %s", name)
		}
	}
	if !strings.Contains(body, "Keycloak (fake)") || !strings.Contains(body, "/meshi-admins") {
		t.Error("the page names neither the provider nor alice's groups")
	}

	// Cancel: access_denied with the state.
	m := strings.SplitN(strings.SplitN(body, `name="request" value="`, 2)[1], `"`, 2)[0]
	resp = post(t, client, s.Endpoint().AuthURL, url.Values{"request": {m}, "cancel": {"1"}})
	loc, _ := resp.Location()
	if resp.StatusCode != http.StatusFound || loc == nil || loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != a.state {
		t.Fatalf("cancel: %s %v", resp.Status, loc)
	}
	// The request is used up.
	resp = post(t, client, s.Endpoint().AuthURL, url.Values{"request": {m}, "user": {"alice"}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a used picker request: %s", resp.Status)
	}
	// An unknown person.
	if _, err := s.Authorize(f.ctx, f.authURL(&attempt{}), "mallory"); err == nil {
		t.Error("signing in as an unknown person worked")
	}
	if _, err := s.Authorize(f.ctx, "https://elsewhere.example/authorize?x=1", "alice"); err == nil {
		t.Error("Authorize took another provider's URL")
	}
}

func TestAutoApprove(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), AutoApprove: "bob"})
	f := newFlow(t, s)
	claims, _, _ := f.signInAndVerify("ignored")
	if claims["preferred_username"] != "bob" {
		t.Errorf("signed in as %v, want bob", claims["preferred_username"])
	}
	s.SetAutoApprove("carol")
	if claims, _, _ = f.signInAndVerify("ignored"); claims["preferred_username"] != "carol" {
		t.Errorf("signed in as %v, want carol", claims["preferred_username"])
	}
	s.SetAutoApprove("")
	if claims, _, _ = f.signInAndVerify("alice"); claims["preferred_username"] != "alice" {
		t.Errorf("signed in as %v, want alice", claims["preferred_username"])
	}
}

func TestAuthorizationRefusals(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), RedirectURIs: []string{redirectURL}})
	f := newFlow(t, s)
	client := noFollow(s)
	base := func() url.Values {
		a := &attempt{}
		u, _ := url.Parse(f.authURL(a))
		return u.Query()
	}
	cases := []struct {
		name   string
		change func(url.Values)
		status int    // without a redirect
		code   string // the error of the redirect
	}{
		{"unknown client", func(q url.Values) { q.Set("client_id", "other") }, http.StatusBadRequest, ""},
		{"unregistered redirect URI", func(q url.Values) { q.Set("redirect_uri", "https://evil.example/cb") }, http.StatusBadRequest, ""},
		{"no redirect URI", func(q url.Values) { q.Del("redirect_uri") }, http.StatusBadRequest, ""},
		{"implicit flow", func(q url.Values) { q.Set("response_type", "id_token") }, 0, "unsupported_response_type"},
		{"form_post", func(q url.Values) { q.Set("response_mode", "form_post") }, 0, "invalid_request"},
		{"no openid scope", func(q url.Values) { q.Set("scope", "profile email") }, 0, "invalid_scope"},
		{"no PKCE", func(q url.Values) { q.Del("code_challenge"); q.Del("code_challenge_method") }, 0, "invalid_request"},
		{"plain PKCE", func(q url.Values) { q.Set("code_challenge_method", "plain") }, 0, "invalid_request"},
		{"PKCE without method", func(q url.Values) { q.Del("code_challenge_method") }, 0, "invalid_request"},
		{"short challenge", func(q url.Values) { q.Set("code_challenge", "abc") }, 0, "invalid_request"},
		{"prompt none", func(q url.Values) { q.Set("prompt", "none") }, 0, "login_required"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := base()
			c.change(q)
			resp, _ := get(t, client, s.Endpoint().AuthURL+"?"+q.Encode())
			if c.status != 0 {
				if resp.StatusCode != c.status {
					t.Errorf("status %s, want %d", resp.Status, c.status)
				}
				return
			}
			loc, err := resp.Location()
			if resp.StatusCode != http.StatusFound || err != nil {
				t.Fatalf("status %s, want a redirect", resp.Status)
			}
			if loc.Query().Get("error") != c.code || loc.Query().Get("state") != q.Get("state") {
				t.Errorf("error %q state kept %v, want %q", loc.Query().Get("error"), loc.Query().Get("state") == q.Get("state"), c.code)
			}
		})
	}

	s.SetFaults(oidctest.Faults{AuthorizeError: "access_denied"})
	cb, err := s.Authorize(f.ctx, f.authURL(&attempt{}), "alice")
	if err != nil || cb.Query().Get("error") != "access_denied" {
		t.Errorf("AuthorizeError: %v %v", cb, err)
	}
	if n := len(s.AuthorizationRequests()); n != len(cases)+1 {
		t.Errorf("%d authorization requests recorded, want %d", n, len(cases)+1)
	}
}

// TestBrowserFlow follows the redirects as a Go client with a cookie jar
// does in envtest: with AutoApprove the fake sends it straight back to the
// client's callback.
func TestBrowserFlow(t *testing.T) {
	codes := make(chan string, 1)
	cb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		codes <- r.URL.Query().Get("code")
		_, _ = io.WriteString(w, "signed in")
	}))
	defer cb.Close()
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), AutoApprove: "alice", RedirectURIs: []string{cb.URL + "/auth/callback/test"}})
	f := newFlow(t, s)
	f.cfg.RedirectURL = cb.URL + "/auth/callback/test"
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	a := &attempt{}
	resp, body := get(t, browser, f.authURL(a))
	if resp.StatusCode != http.StatusOK || body != "signed in" {
		t.Fatalf("%s %q", resp.Status, body)
	}
	tok, err := f.cfg.Exchange(f.ctx, <-codes, oauth2.VerifierOption(a.verifier))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.verify(tok.Extra("id_token").(string)); err != nil {
		t.Error(err)
	}
}

func TestPKCEOptional(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), PKCEOptional: true, AutoApprove: "alice"})
	f := newFlow(t, s)
	cb, err := s.Authorize(f.ctx, f.cfg.AuthCodeURL("st", oidc.Nonce("n")), "")
	if err != nil || cb.Query().Get("code") == "" {
		t.Fatalf("without PKCE: %v %v", cb, err)
	}
	tok, err := f.cfg.Exchange(f.ctx, cb.Query().Get("code"))
	if err != nil || tok.Extra("id_token") == nil {
		t.Fatalf("exchange without PKCE: %v", err)
	}
}

func TestTokenEndpointRefusals(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), Now: clock})
	f := newFlow(t, s)
	code := func(t *testing.T, err error) string {
		t.Helper()
		var re *oauth2.RetrieveError
		if !errors.As(err, &re) {
			t.Fatalf("error %v is not a RetrieveError", err)
		}
		return re.ErrorCode
	}

	t.Run("wrong secret", func(t *testing.T) {
		for _, style := range []oauth2.AuthStyle{oauth2.AuthStyleInHeader, oauth2.AuthStyleInParams} {
			cfg := f.cfg
			cfg.ClientSecret = "wrong"
			cfg.Endpoint.AuthStyle = style
			a := f.signIn("alice")
			_, err := cfg.Exchange(f.ctx, a.callback.Query().Get("code"), oauth2.VerifierOption(a.verifier))
			if c := code(t, err); c != "invalid_client" {
				t.Errorf("auth style %d: %q", style, c)
			}
		}
	})
	t.Run("both client authentication methods", func(t *testing.T) {
		for _, style := range []oauth2.AuthStyle{oauth2.AuthStyleInHeader, oauth2.AuthStyleInParams} {
			cfg := f.cfg
			cfg.Endpoint.AuthStyle = style
			a := f.signIn("alice")
			if _, err := cfg.Exchange(f.ctx, a.callback.Query().Get("code"), oauth2.VerifierOption(a.verifier)); err != nil {
				t.Errorf("auth style %d: %v", style, err)
			}
		}
	})
	t.Run("wrong verifier", func(t *testing.T) {
		a := f.signIn("alice")
		_, err := f.cfg.Exchange(f.ctx, a.callback.Query().Get("code"), oauth2.VerifierOption(oauth2.GenerateVerifier()))
		if c := code(t, err); c != "invalid_grant" {
			t.Errorf("%q", c)
		}
	})
	t.Run("no verifier", func(t *testing.T) {
		a := f.signIn("alice")
		_, err := f.cfg.Exchange(f.ctx, a.callback.Query().Get("code"))
		if c := code(t, err); c != "invalid_grant" {
			t.Errorf("%q", c)
		}
	})
	t.Run("code used twice", func(t *testing.T) {
		a := f.signIn("alice")
		if _, _, err := f.exchange(a); err != nil {
			t.Fatal(err)
		}
		_, _, err := f.exchange(a)
		if c := code(t, err); c != "invalid_grant" {
			t.Errorf("%q", c)
		}
	})
	t.Run("other redirect URI", func(t *testing.T) {
		a := f.signIn("alice")
		cfg := f.cfg
		cfg.RedirectURL = "https://meshi.example.com/auth/callback/other"
		_, err := cfg.Exchange(f.ctx, a.callback.Query().Get("code"), oauth2.VerifierOption(a.verifier))
		if c := code(t, err); c != "invalid_grant" {
			t.Errorf("%q", c)
		}
	})
	t.Run("expired code", func(t *testing.T) {
		a := f.signIn("alice")
		advance(oidctest.CodeLifetime + time.Second)
		_, _, err := f.exchange(a)
		if c := code(t, err); c != "invalid_grant" {
			t.Errorf("%q", c)
		}
	})
	t.Run("TokenError", func(t *testing.T) {
		for _, c := range []struct {
			code   string
			status int
		}{{"invalid_grant", 400}, {"server_error", 500}, {"invalid_client", 401}} {
			s.SetFaults(oidctest.Faults{TokenError: c.code})
			a := f.signIn("alice")
			_, _, err := f.exchange(a)
			var re *oauth2.RetrieveError
			if !errors.As(err, &re) || re.ErrorCode != c.code || re.Response.StatusCode != c.status {
				t.Errorf("%s: %v", c.code, err)
			}
		}
		s.SetFaults(oidctest.Faults{})
	})
	t.Run("OmitIDToken", func(t *testing.T) {
		s.SetFaults(oidctest.Faults{OmitIDToken: true})
		defer s.SetFaults(oidctest.Faults{})
		a := f.signIn("alice")
		_, raw, err := f.exchange(a)
		if err != nil || raw != "" {
			t.Errorf("%v, id_token %v", err, raw != "")
		}
	})
}

// TestIDTokenFaults: each fault of section 17.1 that go-oidc refuses is
// refused, and each that meshi must check itself is in the token.
func TestIDTokenFaults(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Generic, Identities: oidctest.People(oidctest.Generic)})
	f := newFlow(t, s)

	refused := map[string]oidctest.Faults{
		"wrong issuer":              {Issuer: "https://other.example"},
		"wrong audience":            {Audience: []string{"other-client"}},
		"no audience":               {Audience: []string{}},
		"expired":                   {Expired: true},
		"nbf in the future":         {NotBeforeIn: 10 * time.Minute},
		"alg none":                  {Algorithm: oidctest.AlgNone},
		"HS256 with the public key": {Algorithm: oidctest.AlgHS256PublicKey},
		"unpublished key":           {UnpublishedKey: true},
	}
	for name, faults := range refused {
		t.Run(name, func(t *testing.T) {
			s.SetFaults(faults)
			defer s.SetFaults(oidctest.Faults{})
			a := f.signIn("alice")
			_, raw, err := f.exchange(a)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.verify(raw); err == nil {
				t.Error("go-oidc accepted the token")
			}
		})
	}

	t.Run("alg headers", func(t *testing.T) {
		for alg, want := range map[string]string{oidctest.AlgNone: "none", oidctest.AlgHS256PublicKey: "HS256"} {
			s.SetFaults(oidctest.Faults{Algorithm: alg})
			raw, err := s.IDToken("alice", "n")
			if err != nil {
				t.Fatal(err)
			}
			h, _ := unverified(t, raw)
			if h["alg"] != want {
				t.Errorf("%s: alg %v", alg, h["alg"])
			}
			if alg == oidctest.AlgNone && !strings.HasSuffix(raw, ".") {
				t.Error("alg none has a signature")
			}
		}
		s.SetFaults(oidctest.Faults{})
	})

	// Faults go-oidc accepts and meshi checks.
	accepted := []struct {
		name   string
		faults oidctest.Faults
		check  func(t *testing.T, c map[string]any, nonce string)
	}{
		{"nonce mismatch", oidctest.Faults{Nonce: "other-nonce"}, func(t *testing.T, c map[string]any, nonce string) {
			if c["nonce"] != "other-nonce" {
				t.Errorf("nonce %v", c["nonce"])
			}
		}},
		{"no nonce", oidctest.Faults{OmitNonce: true}, func(t *testing.T, c map[string]any, _ string) {
			if _, ok := c["nonce"]; ok {
				t.Error("nonce sent")
			}
		}},
		{"several audiences without azp", oidctest.Faults{Audience: []string{oidctest.DefaultClientID, "other-client"}}, func(t *testing.T, c map[string]any, _ string) {
			if a := strs(c["aud"]); len(a) != 2 || c["azp"] != nil {
				t.Errorf("aud %v azp %v", c["aud"], c["azp"])
			}
		}},
		{"azp of another client", oidctest.Faults{AuthorizedParty: "other-client"}, func(t *testing.T, c map[string]any, _ string) {
			if c["azp"] != "other-client" {
				t.Errorf("azp %v", c["azp"])
			}
		}},
		{"iat in the future", oidctest.Faults{IssuedAtIn: 10 * time.Minute}, func(t *testing.T, c map[string]any, _ string) {
			if iat, _ := c["iat"].(float64); time.Unix(int64(iat), 0).Before(time.Now().Add(9 * time.Minute)) {
				t.Errorf("iat %v", c["iat"])
			}
		}},
		{"nbf within the skew", oidctest.Faults{NotBeforeIn: time.Minute}, func(t *testing.T, c map[string]any, _ string) {
			if _, ok := c["nbf"]; !ok {
				t.Error("no nbf")
			}
		}},
		{"no auth_time", oidctest.Faults{OmitAuthTime: true}, func(t *testing.T, c map[string]any, _ string) {
			if _, ok := c["auth_time"]; ok {
				t.Error("auth_time sent")
			}
		}},
		{"claims set and removed", oidctest.Faults{Claims: map[string]any{"email_verified": false, "groups": nil, "tid": "x"}}, func(t *testing.T, c map[string]any, _ string) {
			if c["email_verified"] != false || c["tid"] != "x" {
				t.Errorf("email_verified %v tid %v", c["email_verified"], c["tid"])
			}
			if _, ok := c["groups"]; ok {
				t.Error("groups not removed")
			}
		}},
	}
	for _, c := range accepted {
		t.Run(c.name, func(t *testing.T) {
			s.SetFaults(c.faults)
			defer s.SetFaults(oidctest.Faults{})
			claims, _, a := f.signInAndVerifyLoose("alice")
			c.check(t, claims, a.nonce)
		})
	}
}

// signInAndVerifyLoose is signInAndVerify without the nonce check.
func (f *flow) signInAndVerifyLoose(name string) (map[string]any, *oauth2.Token, *attempt) {
	f.t.Helper()
	a := f.signIn(name)
	tok, raw, err := f.exchange(a)
	if err != nil {
		f.t.Fatal(err)
	}
	idt, err := f.verify(raw)
	if err != nil {
		f.t.Fatalf("verifying: %v", err)
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		f.t.Fatal(err)
	}
	return claims, tok, a
}

func TestIdentityClaims(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Generic, Identities: []oidctest.Identity{
		{Name: "erin", Email: "erin@example.com", EmailVerified: false, AMR: []string{"pwd", "user"}, ACR: "silver", AuthAge: 2 * time.Hour},
		{Name: "frank", Claims: map[string]any{"preferred_username": "Frank", "custom": "x"}},
	}})
	f := newFlow(t, s)
	c, _, _ := f.signInAndVerify("erin", oauth2.SetAuthURLParam("max_age", "60"))
	if c["email_verified"] != false || c["acr"] != "silver" || !slices.Equal(strs(c["amr"]), []string{"pwd", "user"}) {
		t.Errorf("email_verified, acr, amr: %v %v %v", c["email_verified"], c["acr"], c["amr"])
	}
	at, _ := c["auth_time"].(float64)
	if age := time.Since(time.Unix(int64(at), 0)); age < 2*time.Hour-time.Minute || age > 2*time.Hour+time.Minute {
		t.Errorf("auth_time is %v ago, want 2h", age)
	}
	if q := s.AuthorizationRequests(); q[len(q)-1].Get("max_age") != "60" {
		t.Errorf("max_age not recorded: %v", q[len(q)-1])
	}
	c, _, _ = f.signInAndVerify("frank")
	if c["preferred_username"] != "Frank" || c["custom"] != "x" {
		t.Errorf("claims override: %v", c)
	}

	// The scopes decide which claims come.
	f.cfg.Scopes = []string{oidc.ScopeOpenID}
	c, tok, _ := f.signInAndVerify("erin")
	for _, name := range []string{"email", "email_verified", "preferred_username"} {
		if _, ok := c[name]; ok {
			t.Errorf("%s sent without its scope", name)
		}
	}
	if ui := f.userinfo(tok); len(ui) != 1 {
		t.Errorf("userinfo without profile and email: %v", ui)
	}

	// SetIdentity replaces; RemoveIdentity removes.
	s.SetIdentity(oidctest.Identity{Name: "erin", DisplayName: "Erin Two"})
	if id, _ := s.Identity("erin"); id.DisplayName != "Erin Two" || id.Subject == "" {
		t.Errorf("replaced identity %+v", id)
	}
	s.RemoveIdentity("frank")
	if _, ok := s.Identity("frank"); ok {
		t.Error("frank not removed")
	}
}

func TestEntra(t *testing.T) {
	many := make([]string, oidctest.EntraOverageLimit+1)
	for i := range many {
		many[i] = "group-" + string(rune('a'+i%26))
	}
	const tenant = "11111111-2222-4333-8444-555555555555"
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Entra, TenantID: tenant, Identities: []oidctest.Identity{
		{Name: "many", Groups: many},
		{Name: "flag", Groups: []string{oidctest.EntraGroupUsers}, GroupOverage: true},
		{Name: "roles", Roles: []string{"meshi.admin"}, Groups: []string{oidctest.EntraGroupUsers}},
		{Name: "guest", Claims: map[string]any{"tid": "99999999-2222-4333-8444-555555555555"}},
		{Name: "personal", Claims: map[string]any{"tid": oidctest.EntraConsumerTenant}},
	}})
	if !strings.HasSuffix(s.Issuer(), "/"+tenant+"/v2.0") || s.TenantID() != tenant {
		t.Fatalf("issuer %s", s.Issuer())
	}
	f := newFlow(t, s)
	for _, name := range []string{"many", "flag"} {
		c, _, _ := f.signInAndVerify(name)
		if _, ok := c["groups"]; ok {
			t.Errorf("%s: groups sent with the overage marker", name)
		}
		names, _ := c["_claim_names"].(map[string]any)
		sources, _ := c["_claim_sources"].(map[string]any)
		if names["groups"] != "src1" || sources["src1"] == nil {
			t.Errorf("%s: overage marker %v %v", name, c["_claim_names"], c["_claim_sources"])
		}
	}
	c, _, _ := f.signInAndVerify("roles")
	if !slices.Equal(strs(c["roles"]), []string{"meshi.admin"}) || !slices.Equal(strs(c["groups"]), []string{oidctest.EntraGroupUsers}) {
		t.Errorf("roles %v groups %v", c["roles"], c["groups"])
	}
	if c["tid"] != tenant {
		t.Errorf("tid %v", c["tid"])
	}
	if c, _, _ = f.signInAndVerify("guest"); c["tid"] == tenant {
		t.Error("the identity's tid did not override")
	}
	if c, _, _ = f.signInAndVerify("personal"); c["tid"] != oidctest.EntraConsumerTenant {
		t.Errorf("a personal account's tid %v", c["tid"])
	}
	// tid and oid need the profile scope.
	f.cfg.Scopes = []string{oidc.ScopeOpenID, "email"}
	if c, _, _ = f.signInAndVerify("roles"); c["tid"] != nil || c["oid"] != nil {
		t.Errorf("tid %v oid %v without profile", c["tid"], c["oid"])
	}
}

func TestOktaOrgServer(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Okta, OktaOrgServer: true, Identities: oidctest.People(oidctest.Okta)})
	if s.Issuer() != s.URL() || s.Endpoint().AuthURL != s.URL()+"/oauth2/v1/authorize" || s.EndSessionURL() != s.URL()+"/oauth2/v1/logout" {
		t.Errorf("issuer %s, endpoints %v %s", s.Issuer(), s.Endpoint(), s.EndSessionURL())
	}
	newFlow(t, s).signInAndVerify("bob")
	custom := oidctest.Start(t, oidctest.Options{Preset: oidctest.Okta})
	if custom.Endpoint().TokenURL != custom.URL()+"/oauth2/default/v1/token" {
		t.Errorf("custom server's token endpoint %s", custom.Endpoint().TokenURL)
	}
}

func TestOktaGroupsNeedTheScope(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Okta, Identities: oidctest.People(oidctest.Okta)})
	f := newFlow(t, s)
	c, tok, _ := f.signInAndVerify("alice")
	if _, ok := c["groups"]; ok {
		t.Error("groups without the groups scope")
	}
	if _, ok := f.userinfo(tok)["groups"]; ok {
		t.Error("userinfo groups without the groups scope")
	}
	f.cfg.Scopes = append(f.cfg.Scopes, "groups")
	if c, _, _ = f.signInAndVerify("alice"); len(strs(c["groups"])) != 2 {
		t.Errorf("groups %v", c["groups"])
	}
}

func TestUserinfo(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), UserinfoOnly: []string{"groups", "email", "email_verified"}})
	f := newFlow(t, s)
	c, tok, _ := f.signInAndVerify("alice")
	for _, name := range []string{"groups", "email", "email_verified"} {
		if _, ok := c[name]; ok {
			t.Errorf("%s in the ID token", name)
		}
	}
	ui := f.userinfo(tok)
	if len(strs(ui["groups"])) != 2 || ui["email"] != "alice@example.com" || ui["email_verified"] != true {
		t.Errorf("userinfo %v", ui)
	}

	s.SetFaults(oidctest.Faults{UserinfoSubject: "someone-else", UserinfoClaims: map[string]any{"email": "x@example.org", "groups": nil}})
	ui = f.userinfo(tok)
	if ui["sub"] != "someone-else" || ui["email"] != "x@example.org" || ui["groups"] != nil {
		t.Errorf("userinfo with faults %v", ui)
	}

	// Without a token, and with an unknown one.
	for _, auth := range []string{"", "Bearer unknown", "Basic eDp5"} {
		req, _ := http.NewRequest(http.MethodGet, f.provider.UserInfoEndpoint(), nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("%q: %s %q", auth, resp.Status, resp.Header.Get("WWW-Authenticate"))
		}
	}
}

func TestDiscovery(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Keycloak, ISSParameter: true})
	doc := func() map[string]any {
		resp, body := get(t, s.Client(), strings.TrimSuffix(s.Issuer(), "/")+"/.well-known/openid-configuration")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("discovery: %s", resp.Status)
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(body), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := doc()
	if d["issuer"] != s.Issuer() || !slices.Equal(strs(d["code_challenge_methods_supported"]), []string{"S256"}) ||
		d["authorization_response_iss_parameter_supported"] != true || d["end_session_endpoint"] != s.EndSessionURL() ||
		d["authorization_endpoint"] != s.Endpoint().AuthURL || d["token_endpoint"] != s.Endpoint().TokenURL {
		t.Errorf("discovery %v", d)
	}
	if !strings.Contains(s.Endpoint().AuthURL, "/realms/meshi/protocol/openid-connect/auth") {
		t.Errorf("Keycloak's authorization endpoint %s", s.Endpoint().AuthURL)
	}

	s.SetFaults(oidctest.Faults{CodeChallengeMethods: []string{"plain"}})
	if m := strs(doc()["code_challenge_methods_supported"]); !slices.Equal(m, []string{"plain"}) {
		t.Errorf("methods %v", m)
	}
	s.SetFaults(oidctest.Faults{OmitCodeChallengeMethods: true})
	if _, ok := doc()["code_challenge_methods_supported"]; ok {
		t.Error("methods not omitted")
	}

	s.SetFaults(oidctest.Faults{DiscoveryIssuer: "https://other.example"})
	_, err := oidc.NewProvider(oidc.ClientContext(t.Context(), s.Client()), s.Issuer())
	var mismatch *oidc.IssuerMismatchError
	if !errors.As(err, &mismatch) {
		t.Errorf("another issuer in discovery: %v", err)
	}

	s.SetFaults(oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointDiscovery: http.StatusServiceUnavailable}})
	if _, err := oidc.NewProvider(oidc.ClientContext(t.Context(), s.Client()), s.Issuer()); err == nil {
		t.Error("discovery failing with 503 worked")
	}
	s.SetFaults(oidctest.Faults{})
	if _, err := oidc.NewProvider(oidc.ClientContext(t.Context(), s.Client()), s.Issuer()); err != nil {
		t.Errorf("discovery back: %v", err)
	}
	if n := s.Hits(oidctest.EndpointDiscovery); n != 6 {
		t.Errorf("%d discovery hits, want 6", n)
	}
}

func TestDelay(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{Delay: map[oidctest.Endpoint]time.Duration{oidctest.EndpointDiscovery: time.Minute}}})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := oidc.NewProvider(oidc.ClientContext(ctx, s.Client()), s.Issuer()); err == nil {
		t.Error("a delayed discovery answered within the timeout")
	}
	if time.Since(start) > 10*time.Second {
		t.Error("the delay did not end with the request")
	}
}

// TestDelayedPost: a delayed POST ends when its client goes away, and
// the handler still reads the body. Close does not wait out the delay.
func TestDelayedPost(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{Delay: map[oidctest.Endpoint]time.Duration{oidctest.EndpointToken: time.Minute}}})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint().TokenURL, strings.NewReader("grant_type=authorization_code&code=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, err := s.Client().Do(req); err == nil {
		_ = resp.Body.Close()
		t.Error("a delayed token endpoint answered within the timeout")
	}
	start := time.Now()
	s.Close()
	if time.Since(start) > 10*time.Second {
		t.Error("Close waited for the delay of a request whose client went away")
	}

	s = oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{Delay: map[oidctest.Endpoint]time.Duration{oidctest.EndpointToken: time.Millisecond}}})
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, s.Endpoint().TokenURL, strings.NewReader("grant_type=authorization_code&code=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(s.ClientID(), s.ClientSecret())
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	// The handler read the form after the delay: the code is unknown.
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
		t.Errorf("token after a delay: %s %s", resp.Status, body)
	}
}

func TestISSParameter(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic)})
	f := newFlow(t, s)
	if iss := f.signIn("alice").callback.Query().Get("iss"); iss != "" {
		t.Errorf("iss %q sent without ISSParameter", iss)
	}
	s.SetFaults(oidctest.Faults{ISS: "https://attacker.example"})
	if iss := f.signIn("alice").callback.Query().Get("iss"); iss != "https://attacker.example" {
		t.Errorf("iss %q, want the fault's", iss)
	}

	s2 := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), ISSParameter: true, Faults: oidctest.Faults{OmitISS: true}})
	f2 := newFlow(t, s2)
	if iss := f2.signIn("alice").callback.Query().Get("iss"); iss != "" {
		t.Errorf("iss %q sent with OmitISS", iss)
	}
	s2.SetFaults(oidctest.Faults{AuthorizeError: "access_denied"})
	cb, err := s2.Authorize(f2.ctx, f2.authURL(&attempt{}), "alice")
	if err != nil || cb.Query().Get("iss") != s2.Issuer() {
		t.Errorf("an error redirect carries iss too: %v %v", cb, err)
	}
}

func TestKeyRotation(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic)})
	f := newFlow(t, s)
	f.signInAndVerify("alice")
	first := s.KeyIDs()
	if n := s.Hits(oidctest.EndpointKeys); n != 1 || len(first) != 1 {
		t.Fatalf("%d JWKS fetches, %d keys", n, len(first))
	}
	kid, err := s.RotateKey()
	if err != nil {
		t.Fatal(err)
	}
	if ids := s.KeyIDs(); !slices.Equal(ids, []string{first[0], kid}) || kid == first[0] {
		t.Fatalf("keys after rotation %v", ids)
	}
	// The verifier meets an unknown key ID and fetches the JWKS again.
	f.signInAndVerify("alice")
	if n := s.Hits(oidctest.EndpointKeys); n != 2 {
		t.Errorf("%d JWKS fetches after the rotation, want 2", n)
	}
	raw, err := s.IDToken("alice", "n")
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := unverified(t, raw); h["kid"] != kid {
		t.Errorf("signed with %v, want the new key", h["kid"])
	}
	s.RetireKeys()
	if ids := s.KeyIDs(); !slices.Equal(ids, []string{kid}) {
		t.Errorf("keys after retiring %v", ids)
	}
	if n := s.Hits(oidctest.EndpointKeys); n != 2 {
		t.Errorf("%d JWKS fetches", n)
	}
}

func TestOwnKeys(t *testing.T) {
	a := oidctest.Start(t, oidctest.Options{KeyAlgorithm: oidctest.ES256})
	b := oidctest.Start(t, oidctest.Options{KeyAlgorithm: oidctest.ES256})
	if !slices.Equal(a.KeyIDs(), b.KeyIDs()) {
		t.Errorf("fakes without OwnKeys sign with %v and %v, want the pool's key", a.KeyIDs(), b.KeyIDs())
	}
	c := oidctest.Start(t, oidctest.Options{KeyAlgorithm: oidctest.ES256, OwnKeys: true})
	d := oidctest.Start(t, oidctest.Options{KeyAlgorithm: oidctest.ES256, OwnKeys: true})
	if _, err := c.RotateKey(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RotateKey(); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range append(append(a.KeyIDs(), c.KeyIDs()...), d.KeyIDs()...) {
		if seen[id] {
			t.Errorf("key %s is shared; fakes with OwnKeys want keys of their own", id)
		}
		seen[id] = true
	}
}

func TestES256(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{KeyAlgorithm: oidctest.ES256, Identities: oidctest.People(oidctest.Generic)})
	f := newFlow(t, s)
	f.signInAndVerify("alice")
	raw, _ := s.IDToken("alice", "")
	if h, _ := unverified(t, raw); h["alg"] != "ES256" {
		t.Errorf("alg %v", h["alg"])
	}
	if _, err := oidctest.NewServer(oidctest.Options{KeyAlgorithm: "HS256"}); err == nil {
		t.Error("HS256 keys accepted")
	}
}

func TestTLSAndHost(t *testing.T) {
	s := oidctest.Start(t, oidctest.Options{TLS: true, Host: "localhost", Identities: oidctest.People(oidctest.Generic)})
	u, err := url.Parse(s.Issuer())
	if err != nil || u.Scheme != "https" || u.Hostname() != "localhost" {
		t.Fatalf("issuer %s", s.Issuer())
	}
	f := newFlow(t, s)
	f.signInAndVerify("alice")

	block, _ := pem.Decode(s.CertificatePEM())
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	if _, err := cert.Verify(x509.VerifyOptions{DNSName: "localhost", Roots: pool}); err != nil {
		t.Errorf("the certificate does not verify for localhost: %v", err)
	}
	// Without the CA, TLS fails.
	if _, err := oidc.NewProvider(oidc.ClientContext(t.Context(), &http.Client{Transport: &http.Transport{}}), s.Issuer()); err == nil {
		t.Error("a client without the CA connected")
	}

	plain := oidctest.Start(t, oidctest.Options{})
	if plain.CertificatePEM() != nil || !strings.HasPrefix(plain.URL(), "http://127.0.0.1:") {
		t.Errorf("plain server %s", plain.URL())
	}
}

func TestEndSession(t *testing.T) {
	const back = "https://meshi.example.com/"
	s := oidctest.Start(t, oidctest.Options{Preset: oidctest.Okta, PostLogoutRedirectURIs: []string{back}})
	client := noFollow(s)
	q := url.Values{"client_id": {s.ClientID()}, "post_logout_redirect_uri": {back}, "state": {"st"}}
	resp, _ := get(t, client, s.EndSessionURL()+"?"+q.Encode())
	loc, _ := resp.Location()
	if resp.StatusCode != http.StatusFound || loc == nil || loc.Query().Get("state") != "st" || !strings.HasPrefix(loc.String(), back) {
		t.Errorf("logout: %s %v", resp.Status, loc)
	}
	q.Set("post_logout_redirect_uri", "https://evil.example/")
	if resp, _ = get(t, client, s.EndSessionURL()+"?"+q.Encode()); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unregistered post-logout URI: %s", resp.Status)
	}
	q.Set("client_id", "other")
	q.Set("post_logout_redirect_uri", back)
	if resp, _ = get(t, client, s.EndSessionURL()+"?"+q.Encode()); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("other client: %s", resp.Status)
	}
	if resp, body := get(t, client, s.EndSessionURL()); resp.StatusCode != http.StatusOK || !strings.Contains(body, "signed out") {
		t.Errorf("logout without a redirect: %s", resp.Status)
	}
	if l := s.Logouts(); len(l) != 4 || l[0].Get("client_id") != s.ClientID() || l[0].Get("id_token_hint") != "" {
		t.Errorf("logouts %v", l)
	}

	g := oidctest.Start(t, oidctest.Options{Preset: oidctest.Google})
	if g.EndSessionURL() != "" {
		t.Error("Google has an end-session URL")
	}
}

func TestIssuedSecrets(t *testing.T) {
	const marker = "MESHI-LEAK-0123456789-"
	s := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), TokenPrefix: marker})
	f := newFlow(t, s)
	_, tok, a := f.signInAndVerify("alice")
	code := a.callback.Query().Get("code")
	raw, _ := tok.Extra("id_token").(string)
	if !strings.HasPrefix(code, marker) || !strings.HasPrefix(tok.AccessToken, marker) {
		t.Error("the code or the access token lacks the prefix")
	}
	issued := s.IssuedSecrets()
	for _, v := range []string{code, tok.AccessToken, raw} {
		if !slices.Contains(issued, v) {
			t.Error("a secret is missing from IssuedSecrets")
		}
	}
	if len(issued) != 3 {
		t.Errorf("%d secrets issued, want 3", len(issued))
	}
}

func TestOptionsRefused(t *testing.T) {
	for name, o := range map[string]oidctest.Options{
		"unknown preset":   {Preset: "saml"},
		"relative issuer":  {IssuerPath: "realms/x"},
		"unknown key type": {KeyAlgorithm: "RS512"},
		"busy address":     {Addr: "256.0.0.1:0"},
	} {
		if s, err := oidctest.NewServer(o); err == nil {
			s.Close()
			t.Errorf("%s: accepted", name)
		}
	}
}

// fakeTB records Start's failure.
type fakeTB struct {
	failed   bool
	cleanups []func()
}

func (f *fakeTB) Helper()               {}
func (f *fakeTB) Fatalf(string, ...any) { f.failed = true }
func (f *fakeTB) Cleanup(fn func())     { f.cleanups = append(f.cleanups, fn) }

func (f *fakeTB) runCleanups() {
	slices.Reverse(f.cleanups)
	for _, c := range f.cleanups {
		c()
	}
}

func (f *fakeTB) assert(t *testing.T, want bool) {
	t.Helper()
	if f.failed != want {
		t.Errorf("failed %v, want %v", f.failed, want)
	}
}

func TestStart(t *testing.T) {
	tb := &fakeTB{}
	s := oidctest.Start(tb, oidctest.Options{})
	tb.assert(t, false)
	if len(tb.cleanups) != 1 {
		t.Fatal("Start registered no cleanup")
	}
	tb.runCleanups()
	if _, err := http.Get(s.Issuer() + "/.well-known/openid-configuration"); err == nil {
		t.Error("the server serves after the cleanup")
	}
	tb = &fakeTB{}
	if s := oidctest.Start(tb, oidctest.Options{Preset: "saml"}); s != nil {
		t.Error("Start returned a server for bad options")
	}
	tb.assert(t, true)
}

// noFollow is s's client, not following redirects.
func noFollow(s *oidctest.Server) *http.Client {
	c := *s.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// get fetches u and returns the answer and its body.
func get(t *testing.T, c *http.Client, u string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// post posts form to u.
func post(t *testing.T, c *http.Client, u string, form url.Values) *http.Response {
	t.Helper()
	resp, err := c.PostForm(u, form)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}
