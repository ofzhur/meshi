// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package githubtest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/idp/githubtest"
)

// callback is the app's redirect URI in these tests.
const callback = "https://meshi.example.com/auth/callback/github"

// app is a client of a fake: x/oauth2 for the web flow, plain requests
// for the REST API, as meshi uses them.
type app struct {
	t   *testing.T
	s   *githubtest.Server
	ctx context.Context
	cfg oauth2.Config
}

func newApp(t *testing.T, s *githubtest.Server, scopes ...string) *app {
	if scopes == nil {
		scopes = []string{"read:org", "user:email"}
	}
	return &app{t: t, s: s, ctx: context.WithValue(t.Context(), oauth2.HTTPClient, s.Client()), cfg: oauth2.Config{
		ClientID:     s.ClientID(),
		ClientSecret: s.ClientSecret(),
		Endpoint:     s.Endpoint(),
		RedirectURL:  callback,
		Scopes:       scopes,
	}}
}

// login is one sign-in's client side.
type login struct {
	state, verifier string
	callback        *url.URL
}

// authURL is the authorization URL of l with PKCE and state.
func (a *app) authURL(l *login) string {
	l.state, l.verifier = oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	return a.cfg.AuthCodeURL(l.state, oauth2.S256ChallengeOption(l.verifier))
}

// signIn runs the browser part as the account and checks the callback.
func (a *app) signIn(account string) *login {
	a.t.Helper()
	l := &login{}
	cb, err := a.s.Authorize(a.ctx, a.authURL(l), account)
	if err != nil {
		a.t.Fatalf("authorizing as %s: %v", account, err)
	}
	if !strings.HasPrefix(cb.String(), callback+"?") || cb.Query().Get("code") == "" || cb.Query().Get("state") != l.state {
		a.t.Fatalf("callback %s://%s%s with error %q", cb.Scheme, cb.Host, cb.Path, cb.Query().Get("error"))
	}
	l.callback = cb
	return l
}

// exchange redeems l's code.
func (a *app) exchange(l *login) (*oauth2.Token, error) {
	return a.cfg.Exchange(a.ctx, l.callback.Query().Get("code"), oauth2.VerifierOption(l.verifier))
}

// token signs in as the account and returns its access token.
func (a *app) token(account string) string {
	a.t.Helper()
	tok, err := a.exchange(a.signIn(account))
	if err != nil {
		a.t.Fatalf("exchange: %v", err)
	}
	return tok.AccessToken
}

// call makes a REST API request with tok and decodes the JSON answer into
// out (when not nil).
func (a *app) call(method, path, tok string, out any) *http.Response {
	a.t.Helper()
	req, err := http.NewRequestWithContext(a.ctx, method, a.s.APIURL()+path, nil)
	if err != nil {
		a.t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := a.s.Client().Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			a.t.Fatalf("%s %s: %s: %v", method, path, resp.Status, err)
		}
	}
	return resp
}

// revoke revokes tok as the app does.
func (a *app) revoke(tok, clientID, secret string) *http.Response {
	a.t.Helper()
	body, _ := json.Marshal(map[string]string{"access_token": tok})
	if tok == "" {
		body = []byte("{}")
	}
	req, _ := http.NewRequestWithContext(a.ctx, http.MethodDelete, a.s.APIURL()+"/applications/"+clientID+"/token", bytes.NewReader(body))
	req.SetBasicAuth(clientID, secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.s.Client().Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}

// apiMessage is GitHub's error body.
type apiMessage struct {
	Message string `json:"message"`
}

func TestSignInBothLayouts(t *testing.T) {
	for _, c := range []struct {
		layout githubtest.Layout
		tls    bool
	}{{githubtest.LayoutServer, false}, {githubtest.LayoutCloud, true}} {
		t.Run(string(c.layout), func(t *testing.T) {
			s := githubtest.Start(t, githubtest.Options{Layout: c.layout, TLS: c.tls, Users: githubtest.People(), RedirectURIs: []string{callback}})
			a := newApp(t, s)
			switch c.layout {
			case githubtest.LayoutServer:
				if s.APIURL() != s.URL()+"/api/v3" {
					t.Errorf("API URL %s", s.APIURL())
				}
			case githubtest.LayoutCloud:
				if s.APIURL() == s.URL() || strings.HasSuffix(s.APIURL(), "/api/v3") || !strings.HasPrefix(s.APIURL(), "https://") {
					t.Errorf("API URL %s, web URL %s", s.APIURL(), s.URL())
				}
			}

			tok, err := a.exchange(a.signIn("alice"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(tok.AccessToken, githubtest.DefaultTokenPrefix) || len(tok.AccessToken) != 40 || tok.TokenType != "bearer" || tok.Extra("scope") != "read:org,user:email" {
				t.Errorf("token type %q, scope %v, length %d", tok.TokenType, tok.Extra("scope"), len(tok.AccessToken))
			}
			at := tok.AccessToken

			var user map[string]any
			resp := a.call("GET", "/user", at, &user)
			if resp.StatusCode != 200 || user["login"] != "alice" || user["id"] != float64(1001) || user["name"] != "Alice Example" || user["email"] != "alice@example.com" {
				t.Errorf("GET /user: %s %v", resp.Status, user)
			}
			if got := resp.Header.Get("X-GitHub-Enterprise-Version") != ""; got != (c.layout == githubtest.LayoutServer) {
				t.Errorf("X-GitHub-Enterprise-Version %q", resp.Header.Get("X-GitHub-Enterprise-Version"))
			}
			if resp.Header.Get("X-OAuth-Scopes") != "read:org, user:email" || resp.Header.Get("X-RateLimit-Remaining") != "4999" || resp.Header.Get("X-GitHub-Request-Id") == "" {
				t.Errorf("headers %v", resp.Header)
			}

			var emails []map[string]any
			if resp := a.call("GET", "/user/emails", at, &emails); resp.StatusCode != 200 || len(emails) != 1 || emails[0]["primary"] != true || emails[0]["verified"] != true {
				t.Errorf("GET /user/emails: %s %v", resp.Status, emails)
			}
			var m map[string]any
			if resp := a.call("GET", "/user/memberships/orgs/example-org", at, &m); resp.StatusCode != 200 || m["state"] != "active" {
				t.Errorf("membership: %s %v", resp.Status, m)
			}
			var teams []map[string]any
			if resp := a.call("GET", "/user/teams?per_page=100", at, &teams); resp.StatusCode != 200 || len(teams) != 1 || teams[0]["slug"] != githubtest.TeamAdmins {
				t.Errorf("teams: %s %v", resp.Status, teams)
			} else if org, _ := teams[0]["organization"].(map[string]any); org["login"] != githubtest.PeopleOrg {
				t.Errorf("team's organization %v", teams[0]["organization"])
			}

			// The app revokes the token; it stops working.
			if s.ActiveTokens() != 1 {
				t.Errorf("%d active tokens before revoking", s.ActiveTokens())
			}
			if resp := a.revoke(at, s.ClientID(), s.ClientSecret()); resp.StatusCode != http.StatusNoContent {
				t.Errorf("revoke: %s", resp.Status)
			}
			var msg apiMessage
			if resp := a.call("GET", "/user", at, &msg); resp.StatusCode != 401 || msg.Message != "Bad credentials" {
				t.Errorf("after revoking: %s %q", resp.Status, msg.Message)
			}
			if s.ActiveTokens() != 0 || s.Hits(githubtest.EndpointRevoke) != 1 {
				t.Errorf("%d active tokens, %d revocations", s.ActiveTokens(), s.Hits(githubtest.EndpointRevoke))
			}
		})
	}
}

func TestCloudLayoutPaths(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Layout: githubtest.LayoutCloud, Users: githubtest.People()})
	a := newApp(t, s)
	tok := a.token("bob")
	for _, u := range []string{s.URL() + "/user", s.URL() + "/api/v3/user", s.APIURL() + "/api/v3/user", s.APIURL() + "/login/oauth/authorize"} {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("Authorization", "token "+tok)
		resp, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %s, want 404", strings.TrimPrefix(u, "http://"), resp.Status)
		}
	}
	// "token" works as the scheme as well as "Bearer".
	req, _ := http.NewRequest(http.MethodGet, s.APIURL()+"/user", nil)
	req.Header.Set("Authorization", "token "+tok)
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("token scheme: %s", resp.Status)
	}
}

func TestMemberships(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{
		Users: append(githubtest.People(), githubtest.User{
			Login: "Grace",
			Orgs:  map[string]string{"Acme-Corp": githubtest.Active, "locked-down": githubtest.Active, "sso-org": githubtest.Active},
		}),
		Orgs: []githubtest.Org{{Login: "locked-down", Restricted: true}, {Login: "sso-org", SAML: true}},
	})
	a := newApp(t, s)
	cases := []struct {
		account, org string
		status       int
		state        string
		message      string
	}{
		{"alice", "example-org", 200, "active", ""},
		{"erin", "example-org", 200, "pending", ""},
		{"dave", "example-org", 404, "", "Not Found"},
		{"alice", "no-such-org", 404, "", "Not Found"},
		{"grace", "acme-corp", 200, "active", ""},
		{"grace", "ACME-CORP", 200, "active", ""},
		{"grace", "locked-down", 403, "", "OAuth App access restrictions"},
		{"grace", "sso-org", 403, "", "SAML enforcement"},
	}
	for _, c := range cases {
		t.Run(c.account+"/"+c.org, func(t *testing.T) {
			tok := a.token(c.account)
			var m map[string]any
			resp := a.call("GET", "/user/memberships/orgs/"+c.org, tok, &m)
			if resp.StatusCode != c.status {
				t.Fatalf("status %s, want %d", resp.Status, c.status)
			}
			if c.state != "" {
				if m["state"] != c.state || m["role"] != "member" {
					t.Errorf("membership %v", m)
				}
				if org, _ := m["organization"].(map[string]any); c.account == "grace" && org["login"] != "Acme-Corp" {
					t.Errorf("organization login %v, want GitHub's spelling", org["login"])
				}
				if user, _ := m["user"].(map[string]any); !strings.EqualFold(fmt.Sprint(user["login"]), c.account) {
					t.Errorf("user %v", m["user"])
				}
				return
			}
			if msg, _ := m["message"].(string); !strings.Contains(msg, c.message) {
				t.Errorf("message %q, want %q", msg, c.message)
			}
			sso := resp.Header.Get("X-GitHub-SSO")
			if want := c.org == "sso-org"; strings.HasPrefix(sso, "required; url="+s.URL()+"/orgs/sso-org/sso?authorization_request=") != want {
				t.Errorf("X-GitHub-SSO %q", sso)
			}
		})
	}
	if u, ok := s.User("GRACE"); !ok || u.Login != "Grace" || u.ID == 0 {
		t.Errorf("user lookup without case: %+v", u)
	}
}

func TestTeams(t *testing.T) {
	var many []string
	for i := range 250 {
		many = append(many, fmt.Sprintf("big-org/team-%03d", i))
	}
	many = append(many, "locked-down/hidden", "sso-org/hidden", "invited/hidden", "example-org/child")
	s := githubtest.Start(t, githubtest.Options{
		Users: []githubtest.User{{
			Login: "henry",
			Orgs:  map[string]string{"big-org": githubtest.Active, "locked-down": githubtest.Active, "sso-org": githubtest.Active, "invited": githubtest.Pending, "example-org": githubtest.Active},
			Teams: many,
		}},
		Orgs:  []githubtest.Org{{Login: "locked-down", Restricted: true}, {Login: "sso-org", SAML: true, ID: 4242}},
		Teams: []githubtest.Team{{Org: "example-org", Slug: "child", Name: "Child Team", Parent: "parent"}, {Org: "example-org", Slug: "parent"}},
	})
	a := newApp(t, s)
	tok := a.token("henry")

	var all []map[string]any
	for page := 1; ; page++ {
		var teams []map[string]any
		resp := a.call("GET", fmt.Sprintf("/user/teams?per_page=100&page=%d", page), tok, &teams)
		if resp.StatusCode != 200 {
			t.Fatalf("page %d: %s", page, resp.Status)
		}
		if sso := resp.Header.Get("X-GitHub-SSO"); sso != "partial-results; organizations=4242" {
			t.Errorf("page %d: X-GitHub-SSO %q", page, sso)
		}
		all = append(all, teams...)
		link := resp.Header.Get("Link")
		if !strings.Contains(link, `rel="next"`) {
			if page != 3 || len(teams) != 51 || !strings.Contains(link, `rel="prev"`) || !strings.Contains(link, `rel="first"`) {
				t.Errorf("last page %d with %d teams, Link %q", page, len(teams), link)
			}
			break
		}
		if !strings.Contains(link, fmt.Sprintf(`<%s/user/teams?per_page=100&page=%d>; rel="next"`, s.APIURL(), page+1)) ||
			!strings.Contains(link, fmt.Sprintf(`<%s/user/teams?per_page=100&page=3>; rel="last"`, s.APIURL())) {
			t.Errorf("page %d: Link %q", page, link)
		}
		if page > 10 {
			t.Fatal("no end of pages")
		}
	}
	if len(all) != 251 {
		t.Fatalf("%d teams, want 251 (none of the restricted, SAML or pending organizations)", len(all))
	}
	child := all[250]
	if child["slug"] != "child" || child["name"] != "Child Team" {
		t.Errorf("last team %v", child)
	}
	if p, _ := child["parent"].(map[string]any); p["slug"] != "parent" {
		t.Errorf("parent %v", child["parent"])
	}
	var reqs []string
	for _, q := range s.Requests(githubtest.EndpointTeams) {
		reqs = append(reqs, q.Encode())
	}
	if !slices.Equal(reqs, []string{"page=1&per_page=100", "page=2&per_page=100", "page=3&per_page=100"}) {
		t.Errorf("requests %v", reqs)
	}

	var teams []map[string]any
	if a.call("GET", "/user/teams", tok, &teams); len(teams) != 30 {
		t.Errorf("default page size %d, want 30", len(teams))
	}
	if a.call("GET", "/user/teams?per_page=500", tok, &teams); len(teams) != 100 {
		t.Errorf("page size capped at %d, want 100", len(teams))
	}
	if resp := a.call("GET", "/user/teams?per_page=100&page=9", tok, &teams); len(teams) != 0 || resp.StatusCode != 200 {
		t.Errorf("a page past the end: %s %d teams", resp.Status, len(teams))
	}
}

func TestScopes(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People()})
	orgOnly := newApp(t, s, "read:org").token("alice")
	emailOnly := newApp(t, s, "user:email").token("alice")
	a := newApp(t, s)
	cases := []struct {
		tok, path string
		status    int
	}{
		{orgOnly, "/user", 200},
		{orgOnly, "/user/emails", 404},
		{orgOnly, "/user/memberships/orgs/example-org", 200},
		{orgOnly, "/user/teams", 200},
		{emailOnly, "/user/emails", 200},
		{emailOnly, "/user/memberships/orgs/example-org", 404},
		{emailOnly, "/user/teams", 404},
	}
	for _, c := range cases {
		resp := a.call("GET", c.path, c.tok, nil)
		if resp.StatusCode != c.status {
			t.Errorf("%s with scopes %q: %s, want %d", c.path, resp.Header.Get("X-OAuth-Scopes"), resp.Status, c.status)
		}
	}
	resp := a.call("GET", "/user/emails", orgOnly, nil)
	if resp.Header.Get("X-Accepted-OAuth-Scopes") != "user, user:email" {
		t.Errorf("X-Accepted-OAuth-Scopes %q", resp.Header.Get("X-Accepted-OAuth-Scopes"))
	}
	// GitHub takes scopes separated by commas too.
	a.cfg.Scopes = []string{"read:org,user:email"}
	tok, err := a.exchange(a.signIn("bob"))
	if err != nil || tok.Extra("scope") != "read:org,user:email" {
		t.Errorf("comma-separated scopes: %v %v", tok.Extra("scope"), err)
	}
}

func TestEmails(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: []githubtest.User{{
		Login: "ivan",
		Emails: []githubtest.Email{
			{Email: "ivan@old.example", Primary: true, Verified: false},
			{Email: "ivan@example.com", Verified: true, Visibility: "public"},
		},
	}}})
	a := newApp(t, s)
	tok := a.token("ivan")
	var emails []map[string]any
	a.call("GET", "/user/emails", tok, &emails)
	if len(emails) != 2 || emails[0]["verified"] != false || emails[0]["visibility"] != nil || emails[1]["visibility"] != "public" {
		t.Errorf("emails %v", emails)
	}
	var user map[string]any
	if a.call("GET", "/user", tok, &user); user["email"] != nil || user["name"] != nil {
		t.Errorf("no public email and no name are null: %v %v", user["email"], user["name"])
	}
}

func TestTokenEndpoint(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People(), Now: clock})
	a := newApp(t, s)
	errorCode := func(t *testing.T, err error) string {
		t.Helper()
		var re *oauth2.RetrieveError
		if !errors.As(err, &re) {
			t.Fatalf("error %v is not a RetrieveError", err)
		}
		if re.Response.StatusCode != http.StatusOK {
			t.Errorf("status %d; GitHub answers token errors with 200", re.Response.StatusCode)
		}
		return re.ErrorCode
	}

	t.Run("both client authentication methods", func(t *testing.T) {
		for _, style := range []oauth2.AuthStyle{oauth2.AuthStyleInHeader, oauth2.AuthStyleInParams} {
			b := *a
			b.cfg.Endpoint.AuthStyle = style
			if _, err := b.exchange(b.signIn("alice")); err != nil {
				t.Errorf("auth style %d: %v", style, err)
			}
		}
	})
	t.Run("wrong secret", func(t *testing.T) {
		b := *a
		b.cfg.ClientSecret = "wrong"
		b.cfg.Endpoint.AuthStyle = oauth2.AuthStyleInParams
		_, err := b.exchange(b.signIn("alice"))
		if c := errorCode(t, err); c != "incorrect_client_credentials" {
			t.Errorf("%q", c)
		}
	})
	t.Run("wrong verifier", func(t *testing.T) {
		l := a.signIn("alice")
		l.verifier = oauth2.GenerateVerifier()
		_, err := a.exchange(l)
		if c := errorCode(t, err); c != "bad_verification_code" {
			t.Errorf("%q", c)
		}
	})
	t.Run("code used twice", func(t *testing.T) {
		l := a.signIn("alice")
		if _, err := a.exchange(l); err != nil {
			t.Fatal(err)
		}
		_, err := a.exchange(l)
		if c := errorCode(t, err); c != "bad_verification_code" {
			t.Errorf("%q", c)
		}
	})
	t.Run("other redirect URI", func(t *testing.T) {
		l := a.signIn("alice")
		b := *a
		b.cfg.RedirectURL = "https://meshi.example.com/elsewhere"
		_, err := b.exchange(l)
		if c := errorCode(t, err); c != "redirect_uri_mismatch" {
			t.Errorf("%q", c)
		}
	})
	t.Run("expired code", func(t *testing.T) {
		l := a.signIn("alice")
		advance(githubtest.CodeLifetime + time.Second)
		_, err := a.exchange(l)
		if c := errorCode(t, err); c != "bad_verification_code" {
			t.Errorf("%q", c)
		}
	})
	t.Run("TokenError", func(t *testing.T) {
		s.SetFaults(githubtest.Faults{TokenError: "unverified_user_email"})
		defer s.SetFaults(githubtest.Faults{})
		_, err := a.exchange(a.signIn("alice"))
		if c := errorCode(t, err); c != "unverified_user_email" {
			t.Errorf("%q", c)
		}
	})
	t.Run("JSON or form", func(t *testing.T) {
		for accept, ct := range map[string]string{"application/json": "application/json", "": "application/x-www-form-urlencoded"} {
			l := a.signIn("alice")
			form := url.Values{"client_id": {s.ClientID()}, "client_secret": {s.ClientSecret()}, "code": {l.callback.Query().Get("code")}, "code_verifier": {l.verifier}}
			req, _ := http.NewRequest(http.MethodPost, s.Endpoint().TokenURL, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if accept != "" {
				req.Header.Set("Accept", accept)
			}
			resp, err := s.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if !strings.HasPrefix(resp.Header.Get("Content-Type"), ct) || !strings.Contains(string(body), "access_token") {
				t.Errorf("Accept %q: %s", accept, resp.Header.Get("Content-Type"))
			}
		}
	})
	t.Run("GitHub Enterprise Server without PKCE", func(t *testing.T) {
		s.SetFaults(githubtest.Faults{IgnorePKCE: true})
		defer s.SetFaults(githubtest.Faults{})
		l := a.signIn("alice")
		tok, err := a.cfg.Exchange(a.ctx, l.callback.Query().Get("code"))
		if err != nil || tok.AccessToken == "" {
			t.Errorf("exchange without a verifier: %v", err)
		}
		if _, err := a.cfg.Exchange(a.ctx, a.signIn("alice").callback.Query().Get("code"), oauth2.VerifierOption(oauth2.GenerateVerifier())); err != nil {
			t.Errorf("exchange with another verifier: %v", err)
		}
	})
}

func TestAuthorizeRefusals(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People(), RedirectURIs: []string{callback, callback + "2"}})
	a := newApp(t, s)
	client := noFollow(s)
	base := func() url.Values {
		u, _ := url.Parse(a.authURL(&login{}))
		return u.Query()
	}
	cases := []struct {
		name   string
		change func(url.Values)
		status int    // without a redirect
		to     string // the redirect's target
		code   string // the redirect's error
	}{
		{"unknown client", func(q url.Values) { q.Set("client_id", "other") }, http.StatusNotFound, "", ""},
		{"unregistered redirect URI", func(q url.Values) { q.Set("redirect_uri", "https://evil.example/cb") }, 0, callback, "redirect_uri_mismatch"},
		{"no PKCE", func(q url.Values) { q.Del("code_challenge"); q.Del("code_challenge_method") }, 0, callback, "invalid_request"},
		{"plain PKCE", func(q url.Values) { q.Set("code_challenge_method", "plain") }, 0, callback, "invalid_request"},
		{"short challenge", func(q url.Values) { q.Set("code_challenge", "x") }, 0, callback, "invalid_request"},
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
			if err != nil || !strings.HasPrefix(loc.String(), c.to+"?") || loc.Query().Get("error") != c.code || loc.Query().Get("state") != q.Get("state") {
				t.Errorf("redirect %v, want %s with %s", loc, c.to, c.code)
			}
		})
	}

	// Without redirect_uri, the first callback URL.
	q := base()
	q.Del("redirect_uri")
	s.SetAutoApprove("alice")
	resp, _ := get(t, client, s.Endpoint().AuthURL+"?"+q.Encode())
	if loc, err := resp.Location(); err != nil || loc.Scheme+"://"+loc.Host+loc.Path != callback || loc.Query().Get("code") == "" {
		t.Errorf("without redirect_uri: %s, want a code at the first callback URL", resp.Status)
	}
	s.SetAutoApprove("")

	s.SetFaults(githubtest.Faults{AuthorizeError: "access_denied"})
	cb, err := s.Authorize(a.ctx, a.authURL(&login{}), "alice")
	if err != nil || cb.Query().Get("error") != "access_denied" || cb.Query().Get("error_uri") == "" {
		t.Errorf("AuthorizeError: %v %v", cb, err)
	}
	s.SetFaults(githubtest.Faults{})
	if _, err := s.Authorize(a.ctx, a.authURL(&login{}), "mallory"); err == nil {
		t.Error("signing in as an unknown account worked")
	}
	if _, err := s.Authorize(a.ctx, "https://github.com/login/oauth/authorize?x=1", "alice"); err == nil {
		t.Error("Authorize took another URL")
	}
}

func TestPickerAndAutoApprove(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People(), PKCEOptional: true})
	a := newApp(t, s)
	l := &login{}
	resp, body := get(t, noFollow(s), a.authURL(l))
	if resp.StatusCode != 200 || strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action") || strings.Contains(body, "<script") {
		t.Fatalf("picker: %s %q", resp.Status, resp.Header.Get("Content-Security-Policy"))
	}
	for _, p := range githubtest.People() {
		if !strings.Contains(body, `value="`+p.Login+`">`+p.Login+`</button>`) {
			t.Errorf("no button for %s", p.Login)
		}
	}
	if !strings.Contains(body, "example-org (pending)") || !strings.Contains(body, "read:org user:email") {
		t.Error("the page shows neither erin's pending membership nor the scopes")
	}
	// Cancel.
	id := strings.SplitN(strings.SplitN(body, `name="request" value="`, 2)[1], `"`, 2)[0]
	resp = post(t, noFollow(s), s.Endpoint().AuthURL, url.Values{"request": {id}, "cancel": {"1"}})
	if loc, _ := resp.Location(); loc == nil || loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != l.state {
		t.Errorf("cancel: %v", loc)
	}

	s.SetAutoApprove("carol")
	tok := a.token("ignored")
	var user map[string]any
	if a.call("GET", "/user", tok, &user); user["login"] != "carol" {
		t.Errorf("auto-approved as %v", user["login"])
	}
	// PKCEOptional: a request without PKCE.
	cb, err := s.Authorize(a.ctx, a.cfg.AuthCodeURL("st"), "")
	if err != nil || cb.Query().Get("code") == "" {
		t.Fatalf("without PKCE: %v %v", cb, err)
	}
	if _, err := a.cfg.Exchange(a.ctx, cb.Query().Get("code")); err != nil {
		t.Errorf("exchange without PKCE: %v", err)
	}
	if n := len(s.AuthorizationRequests()); n != 3 {
		t.Errorf("%d authorization requests, want 3", n)
	}
}

func TestRateLimitsAndAuthentication(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People()})
	a := newApp(t, s)
	tok := a.token("alice")
	var msg apiMessage
	if resp := a.call("GET", "/user", "", &msg); resp.StatusCode != 401 || msg.Message != "Requires authentication" {
		t.Errorf("no token: %s %q", resp.Status, msg.Message)
	}
	if resp := a.call("GET", "/user", "gho_unknown", &msg); resp.StatusCode != 401 || msg.Message != "Bad credentials" {
		t.Errorf("unknown token: %s %q", resp.Status, msg.Message)
	}

	s.SetFaults(githubtest.Faults{RateLimit: githubtest.RateLimitPrimary})
	resp := a.call("GET", "/user", tok, &msg)
	reset, _ := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	if resp.StatusCode != 403 || resp.Header.Get("X-RateLimit-Remaining") != "0" || reset <= time.Now().Unix() || !strings.Contains(msg.Message, "rate limit exceeded for user ID 1001") {
		t.Errorf("primary: %s %v %q", resp.Status, resp.Header, msg.Message)
	}
	s.SetFaults(githubtest.Faults{RateLimit: githubtest.RateLimitSecondary})
	if resp := a.call("GET", "/user/teams", tok, &msg); resp.StatusCode != 403 || resp.Header.Get("Retry-After") != "60" || !strings.Contains(msg.Message, "secondary rate limit") {
		t.Errorf("secondary: %s %q", resp.Status, msg.Message)
	}
	s.SetFaults(githubtest.Faults{})
	if resp := a.call("GET", "/user", tok, nil); resp.StatusCode != 200 || resp.Header.Get("X-RateLimit-Used") != "3" {
		t.Errorf("after the limits: %s, used %s", resp.Status, resp.Header.Get("X-RateLimit-Used"))
	}
}

func TestRevoke(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People()})
	a := newApp(t, s)
	tok := a.token("alice")
	cases := []struct {
		name              string
		tok, id, secret   string
		status            int
		stillWorks        bool
		faultRevokeStatus int
	}{
		{"wrong secret", tok, s.ClientID(), "wrong", 401, true, 0},
		{"other app", tok, "Ov23liOther", s.ClientSecret(), 404, true, 0},
		{"no token", "", s.ClientID(), s.ClientSecret(), 422, true, 0},
		{"unknown token", "gho_unknown", s.ClientID(), s.ClientSecret(), 404, true, 0},
		{"failing", tok, s.ClientID(), s.ClientSecret(), 500, true, 500},
		{"revoked", tok, s.ClientID(), s.ClientSecret(), 204, false, 0},
	}
	for _, c := range cases {
		s.SetFaults(githubtest.Faults{RevokeStatus: c.faultRevokeStatus})
		if resp := a.revoke(c.tok, c.id, c.secret); resp.StatusCode != c.status {
			t.Errorf("%s: %s, want %d", c.name, resp.Status, c.status)
		}
		if works := a.call("GET", "/user", tok, nil).StatusCode == 200; works != c.stillWorks {
			t.Errorf("%s: the token works %v", c.name, works)
		}
	}
}

func TestFailAndDelay(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People(), Faults: githubtest.Faults{
		Fail:  map[githubtest.Endpoint]int{githubtest.EndpointTeams: http.StatusBadGateway},
		Delay: map[githubtest.Endpoint]time.Duration{githubtest.EndpointEmails: time.Minute},
	}})
	a := newApp(t, s)
	tok := a.token("alice")
	if resp := a.call("GET", "/user/teams", tok, nil); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("teams: %s", resp.Status)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.APIURL()+"/user/emails", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	start := time.Now()
	if resp, err := s.Client().Do(req); err == nil {
		_ = resp.Body.Close()
		t.Error("a delayed endpoint answered within the timeout")
	}
	if time.Since(start) > 10*time.Second {
		t.Error("the delay did not end with the request")
	}
	if s.Hits(githubtest.EndpointTeams) != 1 || s.Hits(githubtest.EndpointEmails) != 1 || s.Hits(githubtest.EndpointToken) != 1 {
		t.Errorf("hits teams %d emails %d token %d", s.Hits(githubtest.EndpointTeams), s.Hits(githubtest.EndpointEmails), s.Hits(githubtest.EndpointToken))
	}
}

// TestDelayedPost: a delayed POST ends when its client goes away, and
// the handler still reads the form. Close does not wait out the delay.
func TestDelayedPost(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Faults: githubtest.Faults{Delay: map[githubtest.Endpoint]time.Duration{githubtest.EndpointToken: time.Minute}}})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	form := url.Values{"client_id": {s.ClientID()}, "client_secret": {s.ClientSecret()}, "code": {"x"}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint().TokenURL, strings.NewReader(form.Encode()))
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

	s = githubtest.Start(t, githubtest.Options{Faults: githubtest.Faults{Delay: map[githubtest.Endpoint]time.Duration{githubtest.EndpointToken: time.Millisecond}}})
	form.Set("client_id", s.ClientID())
	form.Set("client_secret", s.ClientSecret())
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, s.Endpoint().TokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	// The handler read the form after the delay: the client is right and
	// the code unknown.
	if !strings.Contains(string(body), "bad_verification_code") {
		t.Errorf("token after a delay: %s %s", resp.Status, body)
	}
}

func TestSetUserAndOrg(t *testing.T) {
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People()})
	a := newApp(t, s)
	tok := a.token("bob")
	// Bob leaves the organization while his token lives.
	s.SetUser(githubtest.User{Login: "bob", ID: 1002, Name: "Bob Example"})
	if resp := a.call("GET", "/user/memberships/orgs/example-org", tok, nil); resp.StatusCode != 404 {
		t.Errorf("after leaving: %s", resp.Status)
	}
	// The organization turns on OAuth App restrictions.
	s.SetOrg(githubtest.Org{Login: githubtest.PeopleOrg, Restricted: true})
	if resp := a.call("GET", "/user/memberships/orgs/example-org", a.token("alice"), nil); resp.StatusCode != 403 {
		t.Errorf("restricted: %s", resp.Status)
	}
	if u, ok := s.User("bob"); !ok || len(u.Orgs) != 0 {
		t.Errorf("bob %+v", u)
	}
}

func TestPeople(t *testing.T) {
	p := githubtest.People()
	want := map[string]string{"alice": githubtest.Active, "bob": githubtest.Active, "carol": githubtest.Active, "dave": "", "erin": githubtest.Pending}
	ids := map[int64]bool{}
	for _, u := range p {
		if u.Orgs[githubtest.PeopleOrg] != want[u.Login] {
			t.Errorf("%s: membership %q", u.Login, u.Orgs[githubtest.PeopleOrg])
		}
		if len(u.Emails) != 1 || !u.Emails[0].Primary || !u.Emails[0].Verified {
			t.Errorf("%s: emails %+v", u.Login, u.Emails)
		}
		ids[u.ID] = true
	}
	if len(p) != 5 || len(ids) != 5 || !slices.Equal(p[0].Teams, []string{"example-org/meshi-admins"}) || len(p[2].Teams) != 0 {
		t.Errorf("people %+v", p)
	}
	s := githubtest.Start(t, githubtest.Options{Users: []githubtest.User{{Login: "zed"}}})
	if u, _ := s.User("zed"); u.ID == 0 {
		t.Error("no ID derived")
	}
}

func TestIssuedSecrets(t *testing.T) {
	const marker = "MESHI-LEAK-0123456789-"
	s := githubtest.Start(t, githubtest.Options{Users: githubtest.People(), TokenPrefix: marker})
	a := newApp(t, s)
	l := a.signIn("alice")
	tok, err := a.exchange(l)
	if err != nil {
		t.Fatal(err)
	}
	code := l.callback.Query().Get("code")
	if !strings.HasPrefix(code, marker) || !strings.HasPrefix(tok.AccessToken, marker) {
		t.Error("the code or token lacks the prefix")
	}
	if got := s.IssuedSecrets(); !slices.Equal(got, []string{code, tok.AccessToken}) {
		t.Errorf("%d secrets issued", len(got))
	}
}

func TestOptions(t *testing.T) {
	if s, err := githubtest.NewServer(githubtest.Options{Layout: "enterprise"}); err == nil {
		s.Close()
		t.Error("an unknown layout was accepted")
	}
	if s, err := githubtest.NewServer(githubtest.Options{Addr: "256.0.0.1:0"}); err == nil {
		s.Close()
		t.Error("a bad address was accepted")
	}
	s := githubtest.Start(t, githubtest.Options{Host: "localhost", Layout: githubtest.LayoutCloud, TLS: true})
	for _, u := range []string{s.URL(), s.APIURL()} {
		if pu, _ := url.Parse(u); pu.Hostname() != "localhost" || pu.Scheme != "https" {
			t.Errorf("URL %s", u)
		}
	}
	if len(s.CertificatePEM()) == 0 {
		t.Error("no certificate")
	}
	tb := &fakeTB{}
	if githubtest.Start(tb, githubtest.Options{Layout: "x"}) != nil || !tb.failed {
		t.Error("Start did not fail the test")
	}
}

// fakeTB records Start's failure.
type fakeTB struct{ failed bool }

func (f *fakeTB) Helper()               {}
func (f *fakeTB) Fatalf(string, ...any) { f.failed = true }
func (f *fakeTB) Cleanup(func())        {}

// noFollow is s's client, not following redirects.
func noFollow(s *githubtest.Server) *http.Client {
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
