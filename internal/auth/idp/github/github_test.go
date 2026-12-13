// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package github_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
	"github.com/ofzhur/meshi/internal/auth/idp/github"
	"github.com/ofzhur/meshi/internal/auth/idp/githubtest"
)

const publicURL = "http://127.0.0.1:8080"

// org is People's organization.
const org = githubtest.PeopleOrg

// logs collects a logger's lines.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 10})
}

func (l *logs) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// env is a fake GitHub and meshi's provider for it.
type env struct {
	t    *testing.T
	fake *githubtest.Server
	rp   config.ResolvedProvider
	p    idp.Provider
	logs *logs
	// readTeams is what BuildOptions.ReadTeams says; nil: no function.
	readTeams *bool
}

// setup starts a fake GitHub with People (unless opts names users) and
// builds the provider of the github block body, in which $URL and $API
// are the fake's.
func setup(t *testing.T, opts githubtest.Options, body string, extra ...string) *env {
	t.Helper()
	if opts.Users == nil {
		opts.Users = githubtest.People()
	}
	if opts.RedirectURIs == nil {
		opts.RedirectURIs = []string{publicURL + "/auth/callback/gh"}
	}
	fake := githubtest.Start(t, opts)
	body = strings.ReplaceAll(body, "$API", fake.APIURL())
	body = strings.ReplaceAll(body, "$URL", fake.URL())
	doc := "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: " + publicURL + "\nidentityProviders:\n" +
		"  - id: gh\n    github: " + body + "\n    clientID: " + fake.ClientID() + "\n    clientSecretRef: {name: s, key: k}\n"
	for _, e := range extra {
		doc += "    " + e + "\n"
	}
	c, err := config.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("auth.yaml refused: %v\n%s", err, doc)
	}
	e := &env{t: t, fake: fake, rp: c.Providers[0], logs: &logs{}}
	e.build()
	return e
}

func (e *env) build() {
	e.t.Helper()
	opts := idp.BuildOptions{
		Provider:     &e.rp,
		ClientSecret: e.fake.ClientSecret,
		HTTPClient:   e.fake.Client(),
		Log:          e.logs.logger(),
	}
	if e.readTeams != nil {
		v := *e.readTeams
		opts.ReadTeams = func() bool { return v }
	}
	p, err := github.Build(e.t.Context(), opts)
	if err != nil {
		e.t.Fatalf("building: %v", err)
	}
	e.p = p
}

// signIn signs login in and checks that nothing secret leaked into the
// answer or the logs.
func (e *env) signIn(login string) (*idp.Identity, error) {
	e.t.Helper()
	state, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	cb, err := e.fake.Authorize(e.t.Context(), e.p.AuthCodeURL(state, "", verifier, idp.AuthOptions{}), login)
	if err != nil {
		e.t.Fatalf("authorizing as %s: %v", login, err)
	}
	q := cb.Query()
	if q.Get("state") != state {
		e.t.Fatal("the callback's state is not the sign-in's")
	}
	if err := e.p.CheckResponseIssuer(q); err != nil {
		e.t.Fatalf("the iss check: %v", err)
	}
	if ae := idp.AuthorizationError(q); ae != nil {
		e.t.Fatalf("GitHub refused: %v", ae)
	}
	id, err := e.p.Exchange(e.t.Context(), q.Get("code"), verifier, "")
	// The token is revoked in the background; the tests check it.
	e.waitRevocations()
	var text []string
	if err != nil {
		text = append(text, err.Error())
	}
	if id != nil {
		text = append(text, fmt.Sprintf("%+v", *id))
	}
	text = append(text, e.logs.text())
	all := strings.Join(text, "\n")
	for _, s := range append(e.fake.IssuedSecrets(), state, verifier, e.fake.ClientSecret()) {
		if strings.Contains(all, s) {
			e.t.Error("a secret of the sign-in is in its error, identity or logs")
		}
	}
	return id, err
}

func (e *env) mustSignIn(login string) *idp.Identity {
	e.t.Helper()
	id, err := e.signIn(login)
	if err != nil {
		e.t.Fatalf("signing %s in: %v (checks %+v)", login, err, id.Checks)
	}
	if !id.Passed() {
		e.t.Errorf("a check failed without an error: %+v", id.Checks)
	}
	return id
}

// waitRevocations waits for the revocations the provider runs in the
// background.
func (e *env) waitRevocations() {
	if w, ok := e.p.(interface{ WaitRevocations() }); ok {
		w.WaitRevocations()
	}
}

// wantRevoked checks that every token the fake issued is revoked.
func (e *env) wantRevoked() {
	e.t.Helper()
	if n := e.fake.ActiveTokens(); n != 0 {
		e.t.Errorf("%d GitHub tokens are still active", n)
	}
}

func wantError(t *testing.T, id *idp.Identity, err error, code, check string) *idp.Error {
	t.Helper()
	var e *idp.Error
	if !errors.As(err, &e) || e.Code != code || e.Check != check {
		t.Fatalf("error %v, want code %s at check %s", err, code, check)
	}
	if id == nil || !slices.ContainsFunc(id.Checks, func(c idp.Check) bool { return c.Name == check && !c.Passed }) {
		t.Errorf("the checks do not record %s as failed: %+v", check, checksOf(id))
	}
	return e
}

func checksOf(id *idp.Identity) []idp.Check {
	if id == nil {
		return nil
	}
	return id.Checks
}

func checkDetail(id *idp.Identity, name string) string {
	for _, c := range id.Checks {
		if c.Name == name {
			return c.Detail
		}
	}
	return ""
}

const orgs = "{url: $URL, organizations: [" + org + "]}"

func TestSignIn(t *testing.T) {
	for _, layout := range []githubtest.Layout{githubtest.LayoutServer, githubtest.LayoutCloud} {
		t.Run(string(layout), func(t *testing.T) {
			body := orgs
			if layout == githubtest.LayoutCloud {
				body = "{url: $URL, apiURL: $API, organizations: [" + org + "]}"
			}
			e := setup(t, githubtest.Options{Layout: layout}, body)
			id := e.mustSignIn("alice")
			alice, _ := e.fake.User("alice")
			switch {
			case id.Provider != "gh" || id.Method != authz.MethodGitHub:
				t.Errorf("provider %q, method %q", id.Provider, id.Method)
			case id.Subject != strconv.FormatInt(alice.ID, 10):
				t.Errorf("subject %q, want the user ID %d", id.Subject, alice.ID)
			case id.Username != "alice" || id.DisplayName != "Alice Example":
				t.Errorf("user name %q, display name %q", id.Username, id.DisplayName)
			case id.Email != "alice@example.com" || id.VerifiedEmail != "":
				t.Errorf("email %q, verified email %q: GitHub's public email is for display", id.Email, id.VerifiedEmail)
			case !slices.Equal(id.Groups, []string{org, org + "/" + githubtest.TeamAdmins}):
				t.Errorf("groups %q", id.Groups)
			case len(id.Warnings) != 0:
				t.Errorf("warnings %q", id.Warnings)
			case !slices.Equal(id.ClaimNames, []string{"email", "id", "login", "name"}):
				t.Errorf("claim names %q", id.ClaimNames)
			}
			e.wantRevoked()
			if e.fake.Hits(githubtest.EndpointRevoke) != 1 || e.fake.Hits(githubtest.EndpointEmails) != 0 {
				t.Errorf("revocations %d, email reads %d", e.fake.Hits(githubtest.EndpointRevoke), e.fake.Hits(githubtest.EndpointEmails))
			}

			// bob has no public email and another team.
			id = e.mustSignIn("bob")
			if id.Email != "" || id.DisplayName != "Bob Example" || !slices.Equal(id.Groups, []string{org, org + "/" + githubtest.TeamViewers}) {
				t.Errorf("bob: email %q, display %q, groups %q", id.Email, id.DisplayName, id.Groups)
			}
		})
	}
}

func TestAuthCodeURL(t *testing.T) {
	e := setup(t, githubtest.Options{}, orgs, "extraScopes: [user:email]", "extraAuthParams: {allow_signup: \"false\", prompt: none}")
	state, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	u, err := url.Parse(e.p.AuthCodeURL(state, "a nonce", verifier, idp.AuthOptions{Prompt: "select_account"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u.String(), e.fake.URL()+"/login/oauth/authorize?") {
		t.Errorf("authorization URL %s", u.Redacted())
	}
	q := u.Query()
	want := map[string]string{
		"client_id":             e.fake.ClientID(),
		"redirect_uri":          publicURL + "/auth/callback/gh",
		"scope":                 "read:org user:email",
		"state":                 state,
		"code_challenge_method": "S256",
		"allow_signup":          "false",
		"prompt":                "select_account",
		"response_type":         "code",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if q.Has("nonce") || q.Get("code_challenge") == "" {
		t.Errorf("nonce %q, code_challenge %q", q.Get("nonce"), q.Get("code_challenge"))
	}
	if e.p.EndSessionURL(publicURL+"/") != "" || e.p.ID() != "gh" {
		t.Error("GitHub has an end session URL")
	}
	if err := e.p.CheckResponseIssuer(url.Values{"iss": {"https://idp.example.com"}}); err != nil {
		t.Errorf("CheckResponseIssuer: %v", err)
	}
}

func TestMembership(t *testing.T) {
	cases := []struct {
		login  string
		detail string
	}{
		{"dave", org + ": not a member"},
		{"erin", "membership pending, not active"},
	}
	for _, tc := range cases {
		t.Run(tc.login, func(t *testing.T) {
			e := setup(t, githubtest.Options{}, orgs)
			id, err := e.signIn(tc.login)
			wantError(t, id, err, authz.SignInRestricted, "organizations")
			if d := checkDetail(id, "organizations"); !strings.Contains(d, tc.detail) {
				t.Errorf("detail %q, want %q", d, tc.detail)
			}
			if id.Subject == "" || len(id.Groups) != 0 || e.fake.Hits(githubtest.EndpointTeams) != 0 {
				t.Errorf("subject %q, groups %q, team reads %d", id.Subject, id.Groups, e.fake.Hits(githubtest.EndpointTeams))
			}
			e.wantRevoked()
		})
	}

	t.Run("organization logins without case", func(t *testing.T) {
		e := setup(t, githubtest.Options{}, "{url: $URL, organizations: [EXAMPLE-ORG]}")
		id := e.mustSignIn("carol")
		if !slices.Equal(id.Groups, []string{org}) {
			t.Errorf("groups %q, want the organization as GitHub spells it", id.Groups)
		}
	})
}

func TestOrganizationRestrictions(t *testing.T) {
	users := func() []githubtest.User {
		ps := githubtest.People()
		ps[0].Orgs = map[string]string{org: githubtest.Active, "locked-org": githubtest.Active, "saml-org": githubtest.Active}
		ps[0].Teams = append(ps[0].Teams, "locked-org/ops", "saml-org/ops")
		return ps
	}
	opts := githubtest.Options{Users: users(), Orgs: []githubtest.Org{{Login: "locked-org", Restricted: true}, {Login: "saml-org", SAML: true}}}

	t.Run("OAuth App restrictions", func(t *testing.T) {
		e := setup(t, opts, "{url: $URL, organizations: [locked-org]}")
		id, err := e.signIn("alice")
		wantError(t, id, err, authz.SignInRestricted, "organizations")
		if d := checkDetail(id, "organizations"); !strings.Contains(d, "restricts OAuth Apps") {
			t.Errorf("detail %q", d)
		}
	})
	t.Run("SAML single sign-on", func(t *testing.T) {
		e := setup(t, opts, "{url: $URL, organizations: [saml-org]}")
		id, err := e.signIn("alice")
		wantError(t, id, err, authz.SignInRestricted, "organizations")
		if d := checkDetail(id, "organizations"); !strings.Contains(d, "SAML single sign-on") || strings.Contains(d, "http") {
			t.Errorf("detail %q, want the SAML hint without GitHub's URL", d)
		}
	})
	t.Run("one of three organizations", func(t *testing.T) {
		e := setup(t, opts, "{url: $URL, organizations: [locked-org, saml-org, "+org+"]}")
		id := e.mustSignIn("alice")
		if !slices.Equal(id.Groups, []string{org, org + "/" + githubtest.TeamAdmins}) {
			t.Errorf("groups %q", id.Groups)
		}
		d := checkDetail(id, "organizations")
		if !strings.Contains(d, "locked-org: the organization restricts") || !strings.Contains(d, "saml-org: the organization enforces") || !strings.Contains(d, org+" (ID ") {
			t.Errorf("detail %q", d)
		}
		if !slices.ContainsFunc(id.Warnings, func(w string) bool { return strings.Contains(w, "SAML") }) {
			t.Errorf("no warning about the teams GitHub left out: %q", id.Warnings)
		}
	})
}

func TestTeams(t *testing.T) {
	t.Run("restriction", func(t *testing.T) {
		e := setup(t, githubtest.Options{}, "{url: $URL, organizations: ["+org+"], teams: [Example-Org/MESHI-ADMINS]}")
		id := e.mustSignIn("alice")
		if !slices.ContainsFunc(id.Checks, func(c idp.Check) bool { return c.Name == "teams" && c.Passed }) {
			t.Errorf("no passed teams check: %+v", id.Checks)
		}
		id, err := e.signIn("bob")
		wantError(t, id, err, authz.SignInRestricted, "teams")
		id, err = e.signIn("carol")
		wantError(t, id, err, authz.SignInRestricted, "teams")
		e.wantRevoked()
	})

	t.Run("pages", func(t *testing.T) {
		ps := githubtest.People()
		for i := range 250 {
			ps[2].Teams = append(ps[2].Teams, fmt.Sprintf("%s/team-%03d", org, i))
		}
		e := setup(t, githubtest.Options{Users: ps}, orgs)
		id := e.mustSignIn("carol")
		if len(id.Groups) != 251 || id.Groups[250] != org+"/team-249" {
			t.Errorf("%d groups, want the organization and 250 teams", len(id.Groups))
		}
		reqs := e.fake.Requests(githubtest.EndpointTeams)
		if len(reqs) != 3 || reqs[0].Get("per_page") != "100" || reqs[2].Get("page") != "3" {
			t.Errorf("team requests %v", reqs)
		}
	})

	t.Run("more than ten pages", func(t *testing.T) {
		ps := githubtest.People()
		ps[2].Orgs["other-org"] = githubtest.Active
		ps[2].Teams = []string{org + "/first"}
		for i := range 1050 {
			ps[2].Teams = append(ps[2].Teams, fmt.Sprintf("other-org/team-%04d", i))
		}
		ps[2].Teams = append(ps[2].Teams, org+"/last")
		e := setup(t, githubtest.Options{Users: ps}, orgs)
		id := e.mustSignIn("carol")
		if !slices.Equal(id.Groups, []string{org, org + "/first"}) {
			t.Errorf("groups %q: want only the allowed organization's teams of the pages read", id.Groups)
		}
		if n := len(e.fake.Requests(githubtest.EndpointTeams)); n != github.TeamsPages {
			t.Errorf("%d team pages read", n)
		}
		if !slices.ContainsFunc(id.Warnings, func(w string) bool { return strings.Contains(w, "more than 1000 teams") }) {
			t.Errorf("warnings %q", id.Warnings)
		}
	})

	t.Run("not needed", func(t *testing.T) {
		e := setup(t, githubtest.Options{}, orgs)
		no := false
		e.readTeams = &no
		e.build()
		id := e.mustSignIn("alice")
		if !slices.Equal(id.Groups, []string{org}) || e.fake.Hits(githubtest.EndpointTeams) != 0 {
			t.Errorf("groups %q, team reads %d", id.Groups, e.fake.Hits(githubtest.EndpointTeams))
		}
	})

	t.Run("needed by the restriction whatever bindings need", func(t *testing.T) {
		e := setup(t, githubtest.Options{}, "{url: $URL, organizations: ["+org+"], teams: ["+org+"/meshi-admins]}")
		no := false
		e.readTeams = &no
		e.build()
		e.mustSignIn("alice")
	})

	t.Run("bindings need them", func(t *testing.T) {
		e := setup(t, githubtest.Options{}, orgs)
		yes := true
		e.readTeams = &yes
		e.build()
		if id := e.mustSignIn("alice"); len(id.Groups) != 2 {
			t.Errorf("groups %q", id.Groups)
		}
	})
}

func TestEmails(t *testing.T) {
	ps := githubtest.People()
	ps[1].Emails = []githubtest.Email{{Email: "bob@example.com", Primary: true}, {Email: "bob@example.org", Verified: true}}
	e := setup(t, githubtest.Options{Users: ps}, orgs, "extraScopes: [user:email]")
	id := e.mustSignIn("alice")
	if id.Email != "alice@example.com" || !id.EmailVerified || id.VerifiedEmail != "" {
		t.Errorf("email %q (verified %v), verified email %q", id.Email, id.EmailVerified, id.VerifiedEmail)
	}
	if e.fake.Hits(githubtest.EndpointEmails) != 1 {
		t.Errorf("email reads %d", e.fake.Hits(githubtest.EndpointEmails))
	}
	id = e.mustSignIn("bob")
	if id.Email != "" || !slices.ContainsFunc(id.Warnings, func(w string) bool { return strings.Contains(w, "no verified primary email") }) {
		t.Errorf("email %q, warnings %q", id.Email, id.Warnings)
	}

	e.fake.SetFaults(githubtest.Faults{Fail: map[githubtest.Endpoint]int{githubtest.EndpointEmails: 500}})
	id = e.mustSignIn("alice")
	if !slices.ContainsFunc(id.Warnings, func(w string) bool { return strings.Contains(w, "emails could not be read") }) {
		t.Errorf("warnings %q", id.Warnings)
	}
}

func TestGitHubFails(t *testing.T) {
	cases := []struct {
		name   string
		faults githubtest.Faults
		code   string
		check  string
		msg    string
	}{
		{"primary rate limit", githubtest.Faults{RateLimit: githubtest.RateLimitPrimary}, authz.SignInProviderUnavailable, "user", "rate limit is reached; try again in"},
		{"secondary rate limit", githubtest.Faults{RateLimit: githubtest.RateLimitSecondary}, authz.SignInProviderUnavailable, "user", "try again in 1m0s"},
		{"user fails", githubtest.Faults{Fail: map[githubtest.Endpoint]int{githubtest.EndpointUser: 502}}, authz.SignInProviderUnavailable, "user", "GitHub answered 502"},
		{"token refused by the API", githubtest.Faults{Fail: map[githubtest.Endpoint]int{githubtest.EndpointUser: 401}}, authz.SignInProviderError, "user", "refused the access token"},
		{"membership fails", githubtest.Faults{Fail: map[githubtest.Endpoint]int{githubtest.EndpointMembership: 500}}, authz.SignInProviderUnavailable, "organizations", "GitHub answered 500"},
		{"teams fail", githubtest.Faults{Fail: map[githubtest.Endpoint]int{githubtest.EndpointTeams: 503}}, authz.SignInProviderUnavailable, "teams", "GitHub answered 503"},
		{"token endpoint fails", githubtest.Faults{Fail: map[githubtest.Endpoint]int{githubtest.EndpointToken: 503}}, authz.SignInProviderUnavailable, "token", ""},
		{"bad verification code", githubtest.Faults{TokenError: "bad_verification_code"}, authz.SignInProviderError, "token", "bad_verification_code"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t, githubtest.Options{}, orgs)
			e.fake.SetFaults(tc.faults)
			id, err := e.signIn("alice")
			ie := wantError(t, id, err, tc.code, tc.check)
			if !strings.Contains(ie.Error()+" "+ie.ProviderError, tc.msg) {
				t.Errorf("error %q (provider error %q), want %q", ie.Error(), ie.ProviderError, tc.msg)
			}
			if tc.check != "token" && e.fake.Hits(githubtest.EndpointRevoke) != 1 {
				t.Errorf("revocations %d, want 1 after a failed sign-in", e.fake.Hits(githubtest.EndpointRevoke))
			}
		})
	}
}

func TestWithoutPKCE(t *testing.T) {
	// A GitHub Enterprise Server without PKCE ignores the challenge.
	e := setup(t, githubtest.Options{PKCEOptional: true, Faults: githubtest.Faults{IgnorePKCE: true}}, orgs)
	e.mustSignIn("alice")
}

func TestRevocationFails(t *testing.T) {
	e := setup(t, githubtest.Options{TokenPrefix: "gho_leakmarker"}, orgs)
	e.fake.SetFaults(githubtest.Faults{RevokeStatus: http.StatusInternalServerError})
	e.mustSignIn("alice")
	if e.fake.ActiveTokens() != 1 {
		t.Errorf("%d active tokens, want the one GitHub did not revoke", e.fake.ActiveTokens())
	}
	text := e.logs.text()
	if !strings.Contains(text, "could not be revoked") || !strings.Contains(text, `"status"=500`) {
		t.Errorf("log %q", text)
	}
	if strings.Contains(text, "leakmarker") {
		t.Error("the token is in the log")
	}
}

// A GitHub that does not answer the revocation does not hold up the
// sign-in: the token is revoked in the background, within RevokeTimeout.
func TestRevocationInBackground(t *testing.T) {
	e := setup(t, githubtest.Options{}, orgs)
	e.fake.SetFaults(githubtest.Faults{Delay: map[githubtest.Endpoint]time.Duration{githubtest.EndpointRevoke: time.Minute}})
	state, verifier := oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	cb, err := e.fake.Authorize(t.Context(), e.p.AuthCodeURL(state, "", verifier, idp.AuthOptions{}), "alice")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	id, err := e.p.Exchange(t.Context(), cb.Query().Get("code"), verifier, "")
	if err != nil || !id.Passed() {
		t.Fatalf("sign-in: %v", err)
	}
	if d := time.Since(start); d >= github.RevokeTimeout {
		t.Errorf("the sign-in took %s, waiting for the revocation", d)
	}
	// The fake ends the held request when it stops.
	e.fake.Close()
	e.waitRevocations()
	if !strings.Contains(e.logs.text(), "could not be revoked") {
		t.Errorf("no log line for the revocation that failed: %q", e.logs.text())
	}
}

func TestClientSecretChanges(t *testing.T) {
	e := setup(t, githubtest.Options{}, orgs)
	secret := "an old secret"
	p, err := github.Build(t.Context(), idp.BuildOptions{Provider: &e.rp, ClientSecret: func() string { return secret }, HTTPClient: e.fake.Client()})
	if err != nil {
		t.Fatal(err)
	}
	e.p = p
	id, err := e.signIn("alice")
	wantError(t, id, err, authz.SignInProviderError, "token")
	secret = e.fake.ClientSecret()
	e.mustSignIn("alice")
	e.wantRevoked()
}

func TestBuild(t *testing.T) {
	e := setup(t, githubtest.Options{}, orgs)
	for name, edit := range map[string]func(rp *config.ResolvedProvider){
		"not github":      func(rp *config.ResolvedProvider) { rp.Preset = config.PresetOIDC },
		"no organization": func(rp *config.ResolvedProvider) { rp.Organizations = nil },
		"no token URL":    func(rp *config.ResolvedProvider) { rp.Endpoint.TokenURL = "" },
		"no API URL":      func(rp *config.ResolvedProvider) { rp.APIURL = "ftp://github.example.com" },
		"no CA file":      func(rp *config.ResolvedProvider) { rp.CAFile = "/nonexistent/ca.crt" },
	} {
		rp := e.rp
		edit(&rp)
		if _, err := github.Build(t.Context(), idp.BuildOptions{Provider: &rp}); err == nil {
			t.Errorf("%s: built", name)
		}
	}
	if _, err := github.Build(t.Context(), idp.BuildOptions{}); err == nil {
		t.Error("built nothing")
	}
}
