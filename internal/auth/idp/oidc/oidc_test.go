// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidc_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
	"github.com/ofzhur/meshi/internal/auth/idp/oidc"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
)

// publicURL is meshi's in these tests.
const publicURL = "http://127.0.0.1:8080"

// resolve parses an auth.yaml with the one provider of id whose preset
// lines are body, and returns it resolved.
func resolve(t *testing.T, id, body string, extra ...string) config.ResolvedProvider {
	t.Helper()
	doc := "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: " + publicURL + "\nidentityProviders:\n" +
		"  - id: " + id + "\n    " + body + "\n    clientID: " + oidctest.DefaultClientID + "\n    clientSecretRef: {name: s, key: k}\n"
	for _, e := range extra {
		doc += "    " + e + "\n"
	}
	c, err := config.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("auth.yaml refused: %v\n%s", err, doc)
	}
	return c.Providers[0]
}

// env is a fake provider and meshi's provider for it.
type env struct {
	t    *testing.T
	fake *oidctest.Server
	rp   config.ResolvedProvider
	p    idp.Provider
}

// adjustFunc changes a resolved provider before it is built.
type adjustFunc func(rp *config.ResolvedProvider, fake *oidctest.Server)

// fakeIssuer gives a preset of a fixed issuer (google, entra, okta) the
// fake's.
func fakeIssuer(rp *config.ResolvedProvider, fake *oidctest.Server) { rp.Issuer = fake.Issuer() }

// setup starts a fake of opts.Preset (with People unless opts names
// identities), resolves the provider of body for it, adjusted by adjust
// (the issuer of a fixed-issuer preset, for one), and builds it.
func setup(t *testing.T, opts oidctest.Options, id, body string, adjust adjustFunc, extra ...string) *env {
	t.Helper()
	if opts.Identities == nil {
		opts.Identities = oidctest.People(opts.Preset)
	}
	if opts.RedirectURIs == nil {
		opts.RedirectURIs = []string{publicURL + "/auth/callback/" + id}
	}
	fake := oidctest.Start(t, opts)
	body = strings.ReplaceAll(body, "ISSUER", fake.Issuer())
	body = strings.ReplaceAll(body, "URL", fake.URL())
	rp := resolve(t, id, body, extra...)
	if adjust != nil {
		adjust(&rp, fake)
	}
	e := &env{t: t, fake: fake, rp: rp}
	e.p = e.build(fake.Client())
	return e
}

// build builds the provider with client.
func (e *env) build(client *http.Client) idp.Provider {
	e.t.Helper()
	p, err := oidc.Build(e.t.Context(), idp.BuildOptions{
		Provider:     &e.rp,
		ClientSecret: func() string { return e.fake.ClientSecret() },
		HTTPClient:   client,
	})
	if err != nil {
		e.t.Fatalf("building the provider: %v", err)
	}
	return p
}

// attempt is one sign-in's browser side.
type attempt struct {
	state, nonce, verifier string
	authURL                string
	callback               url.Values
}

// start makes the authorization URL of a new sign-in.
func (e *env) start(opts idp.AuthOptions) *attempt {
	a := &attempt{state: oauth2.GenerateVerifier(), nonce: oauth2.GenerateVerifier(), verifier: oauth2.GenerateVerifier()}
	a.authURL = e.p.AuthCodeURL(a.state, a.nonce, a.verifier, opts)
	return a
}

// authorize runs the browser part as name and returns the callback's
// parameters.
func (e *env) authorize(a *attempt, name string) url.Values {
	e.t.Helper()
	cb, err := e.fake.Authorize(e.t.Context(), a.authURL, name)
	if err != nil {
		e.t.Fatalf("authorizing as %s: %v", name, err)
	}
	if !strings.HasPrefix(cb.String(), e.rp.RedirectURL+"?") {
		e.t.Fatalf("the fake redirected to %s, not the redirect URI", cb.Redacted())
	}
	a.callback = cb.Query()
	if a.callback.Get("state") != a.state {
		e.t.Fatal("the callback's state is not the sign-in's")
	}
	return a.callback
}

// signIn signs name in and returns what Exchange returned, after the
// callback's iss check passed.
func (e *env) signIn(name string) (*idp.Identity, error) {
	e.t.Helper()
	a := e.start(idp.AuthOptions{})
	q := e.authorize(a, name)
	if err := e.p.CheckResponseIssuer(q); err != nil {
		e.t.Fatalf("the iss check: %v", err)
	}
	if ae := idp.AuthorizationError(q); ae != nil {
		e.t.Fatalf("the provider refused: %v", ae)
	}
	id, err := e.p.Exchange(e.t.Context(), q.Get("code"), a.verifier, a.nonce)
	e.noSecrets(id, err, a)
	return id, err
}

// mustSignIn signs name in and fails the test on an error.
func (e *env) mustSignIn(name string) *idp.Identity {
	e.t.Helper()
	id, err := e.signIn(name)
	if err != nil {
		e.t.Fatalf("signing %s in: %v (checks %+v)", name, err, checksOf(id))
	}
	if !id.Passed() {
		e.t.Errorf("a check failed without an error: %+v", id.Checks)
	}
	return id
}

// noSecrets fails the test when the error or the identity holds a code,
// token, state, nonce or verifier.
func (e *env) noSecrets(id *idp.Identity, err error, a *attempt) {
	e.t.Helper()
	var text []string
	if err != nil {
		text = append(text, err.Error())
	}
	if id != nil {
		text = append(text, fmt.Sprintf("%+v", *id))
	}
	all := strings.Join(text, "\n")
	secrets := append(e.fake.IssuedSecrets(), a.state, a.nonce, a.verifier, e.fake.ClientSecret())
	for _, s := range secrets {
		if s != "" && strings.Contains(all, s) {
			e.t.Errorf("a secret of the sign-in is in its error or identity")
		}
	}
}

func checksOf(id *idp.Identity) []idp.Check {
	if id == nil {
		return nil
	}
	return id.Checks
}

// wantError checks that err is an *idp.Error with code and check, and
// that the identity records the failed check.
func wantError(t *testing.T, id *idp.Identity, err error, code, check string) {
	t.Helper()
	var e *idp.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v, want an *idp.Error with code %s", err, code)
	}
	if e.Code != code || e.Check != check {
		t.Fatalf("error %q, want code %s at check %s", err, code, check)
	}
	if idp.Code(err) != code {
		t.Errorf("idp.Code = %q", idp.Code(err))
	}
	if id == nil {
		t.Fatal("no identity with the error")
	}
	if !slices.ContainsFunc(id.Checks, func(c idp.Check) bool { return c.Name == check && !c.Passed }) {
		t.Errorf("the checks do not record %s as failed: %+v", check, id.Checks)
	}
}

// generic is the generic oidc preset of a fake, restricted to meshi-users,
// with verified emails.
const generic = "oidc: {issuer: ISSUER, allowedGroups: [meshi-users], emailVerified: required}"

func TestPresets(t *testing.T) {
	type want struct {
		username, display, email string
		verified                 bool
		groups                   []string
		mfa                      bool
	}
	cases := []struct {
		name   string
		opts   oidctest.Options
		body   string
		issuer bool // set the fake's issuer on the resolved provider
		extra  []string
		want   want
	}{
		{"generic", oidctest.Options{Preset: oidctest.Generic}, generic, false, nil,
			want{"alice", "Alice Example", "alice@example.com", true, []string{"meshi-users", "meshi-admins"}, true}},
		{"auth0", oidctest.Options{Preset: oidctest.Auth0}, "oidc: {issuer: ISSUER, restrictedByProvider: true}", false, nil,
			want{"alice", "Alice Example", "alice@example.com", false, []string{"meshi-users", "meshi-admins"}, true}},
		{"google", oidctest.Options{Preset: oidctest.Google}, "google: {domains: [example.com]}", true, nil,
			want{"alice@example.com", "Alice Example", "alice@example.com", true, nil, false}},
		{"entra", oidctest.Options{Preset: oidctest.Entra}, "entra: {tenantID: " + oidctest.DefaultTenantID + "}", true, nil,
			want{"alice@example.com", "Alice Example", "", false, []string{oidctest.EntraGroupUsers, oidctest.EntraGroupAdmins}, true}},
		{"keycloak", oidctest.Options{Preset: oidctest.Keycloak, ISSParameter: true}, "keycloak: {url: URL, realm: meshi, allowedGroups: [/meshi-users]}", false, nil,
			want{"alice", "Alice Example", "alice@example.com", true, []string{"/meshi-users", "/meshi-admins"}, true}},
		{"okta", oidctest.Options{Preset: oidctest.Okta}, "okta: {domain: example.okta.com, allowedGroups: [meshi-users]}", true, nil,
			want{"alice", "Alice Example", "alice@example.com", true, []string{"meshi-users", "meshi-admins"}, true}},
		{"okta org server", oidctest.Options{Preset: oidctest.Okta, OktaOrgServer: true}, `okta: {domain: example.okta.com, authorizationServer: "", restrictedByProvider: true}`, true, nil,
			want{"alice", "Alice Example", "alice@example.com", true, []string{"meshi-users", "meshi-admins"}, true}},
		{"gitlab", oidctest.Options{Preset: oidctest.GitLab}, "gitlab: {url: URL, groups: [meshi-users]}", false, nil,
			want{"alice", "Alice Example", "alice@example.com", true, []string{"meshi-users", "meshi-admins"}, true}},
		{"gitlab groups_direct", oidctest.Options{Preset: oidctest.GitLab}, "gitlab: {url: URL, groupsFrom: idToken}", false, nil,
			want{"alice", "Alice Example", "alice@example.com", true, []string{"meshi-users", "meshi-admins"}, true}},
		{"es256", oidctest.Options{Preset: oidctest.Generic, KeyAlgorithm: oidctest.ES256}, generic, false, nil,
			want{"alice", "Alice Example", "alice@example.com", true, []string{"meshi-users", "meshi-admins"}, true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var adjust adjustFunc
			if tc.issuer {
				adjust = fakeIssuer
			}
			e := setup(t, tc.opts, "p", tc.body, adjust, tc.extra...)
			id := e.mustSignIn("alice")
			alice, _ := e.fake.Identity("alice")
			wantSubject := alice.Subject
			if tc.opts.Preset == oidctest.Entra {
				tok, err := e.fake.IDToken("alice", "n")
				if err != nil {
					t.Fatal(err)
				}
				wantSubject = oidctest.DefaultTenantID + "/" + claimOf(t, tok, "oid")
			}
			w := tc.want
			switch {
			case id.Provider != "p" || id.Method != authz.MethodOIDC:
				t.Errorf("provider %q, method %q", id.Provider, id.Method)
			case id.Subject != wantSubject:
				t.Errorf("subject %q, want %q", id.Subject, wantSubject)
			case id.Username != w.username || id.DisplayName != w.display:
				t.Errorf("user name %q, display name %q; want %q, %q", id.Username, id.DisplayName, w.username, w.display)
			case id.Email != w.email:
				t.Errorf("email %q, want %q", id.Email, w.email)
			case w.verified && id.VerifiedEmail != w.email || !w.verified && id.VerifiedEmail != "":
				t.Errorf("verified email %q (verified %v), want it %v", id.VerifiedEmail, id.EmailVerified, w.verified)
			case !slices.Equal(id.Groups, w.groups):
				t.Errorf("groups %q, want %q", id.Groups, w.groups)
			case id.MFA != w.mfa:
				t.Errorf("MFA %v, amr %q", id.MFA, id.AMR)
			case id.AuthTime.IsZero():
				t.Error("no auth_time")
			case !slices.Contains(id.ClaimNames, "sub") || !slices.IsSorted(id.ClaimNames):
				t.Errorf("claim names %q", id.ClaimNames)
			}
		})
	}
}

// decodeSegment decodes a JWT's payload.
func decodeSegment(seg string) (map[string]any, error) {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

// replaceJSONField sets a field of a JSON object answer.
func replaceJSONField(resp *http.Response, field, value string) (*http.Response, error) {
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	m[field] = value
	body, err = json.Marshal(m)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return resp, nil
}

// claimOf reads a claim of a JWT without verifying it.
func claimOf(t *testing.T, jwt, name string) string {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatal("not a JWT")
	}
	payload, err := decodeSegment(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	v, _ := payload[name].(string)
	return v
}

func TestAuthCodeURL(t *testing.T) {
	e := setup(t, oidctest.Options{Preset: oidctest.Google}, "g", "google: {domains: [example.com]}", fakeIssuer,
		"maxAuthAge: 90s",
		"extraAuthParams: {prompt: select_account}")
	// Parameters meshi sets itself never come from extraAuthParams, even
	// if a ResolvedProvider were built without the file's checks.
	rp := e.rp
	rp.ExtraAuthParams = map[string]string{"prompt": "consent", "state": "x", "Nonce": "x", "hd": "evil.example", "domain_hint": "example.com"}
	rp.RequireACR = []string{"urn:mfa", "silver"}
	e.rp = rp
	e.p = e.build(e.fake.Client())

	a := e.start(idp.AuthOptions{})
	u, err := url.Parse(a.authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	want := map[string]string{
		"response_type":         "code",
		"client_id":             oidctest.DefaultClientID,
		"redirect_uri":          publicURL + "/auth/callback/g",
		"scope":                 "openid profile email",
		"state":                 a.state,
		"nonce":                 a.nonce,
		"code_challenge_method": "S256",
		"response_mode":         "query",
		"max_age":               "90",
		"acr_values":            "urn:mfa silver",
		"hd":                    "example.com",
		"prompt":                "consent",
		"domain_hint":           "example.com",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if q.Get("code_challenge") == "" || q.Get("code_challenge") == a.verifier {
		t.Error("no S256 code_challenge")
	}
	if q.Has("Nonce") || len(q["state"]) != 1 || len(q["hd"]) != 1 {
		t.Errorf("a reserved parameter came from extraAuthParams: %v", q)
	}

	a = e.start(idp.AuthOptions{Prompt: "login"})
	u, _ = url.Parse(a.authURL)
	if got := u.Query()["prompt"]; !slices.Equal(got, []string{"login"}) {
		t.Errorf("prompt %q, want the option's login", got)
	}

	// Two domains: no hd hint; the hd claim is checked either way.
	rp.Domains = []string{"example.com", "example.org"}
	e.rp = rp
	e.p = e.build(e.fake.Client())
	a = e.start(idp.AuthOptions{})
	u, _ = url.Parse(a.authURL)
	if u.Query().Has("hd") {
		t.Error("hd sent with two domains")
	}
}

func TestIDTokenFaults(t *testing.T) {
	future := 10 * time.Minute
	cases := []struct {
		name   string
		faults oidctest.Faults
		code   string
		check  string
	}{
		{"another issuer", oidctest.Faults{Issuer: "https://idp.example.net"}, authz.SignInInvalidToken, "id_token"},
		{"another audience", oidctest.Faults{Audience: []string{"someone-else"}}, authz.SignInInvalidToken, "id_token"},
		{"no audience", oidctest.Faults{Audience: []string{}}, authz.SignInInvalidToken, "id_token"},
		{"expired", oidctest.Faults{Expired: true}, authz.SignInInvalidToken, "id_token"},
		{"nbf in the future", oidctest.Faults{NotBeforeIn: future}, authz.SignInInvalidToken, "id_token"},
		{"alg none", oidctest.Faults{Algorithm: oidctest.AlgNone}, authz.SignInInvalidToken, "id_token"},
		{"HS256 keyed with the public key", oidctest.Faults{Algorithm: oidctest.AlgHS256PublicKey}, authz.SignInInvalidToken, "id_token"},
		{"an unpublished key", oidctest.Faults{UnpublishedKey: true}, authz.SignInInvalidToken, "id_token"},
		{"no ID token", oidctest.Faults{OmitIDToken: true}, authz.SignInInvalidToken, "id_token"},
		{"another nonce", oidctest.Faults{Nonce: "replayed-nonce"}, authz.SignInInvalidToken, "nonce"},
		{"no nonce", oidctest.Faults{OmitNonce: true}, authz.SignInInvalidToken, "nonce"},
		{"two audiences without azp", oidctest.Faults{Audience: []string{oidctest.DefaultClientID, "other"}}, authz.SignInInvalidToken, "azp"},
		{"azp of another client", oidctest.Faults{AuthorizedParty: "other"}, authz.SignInInvalidToken, "azp"},
		{"iat in the future", oidctest.Faults{IssuedAtIn: future}, authz.SignInInvalidToken, "iat"},
		{"no subject", oidctest.Faults{Claims: map[string]any{"sub": nil}}, authz.SignInInvalidToken, "subject"},
		{"token endpoint refuses", oidctest.Faults{TokenError: "invalid_grant"}, authz.SignInProviderError, "token"},
		{"token endpoint fails", oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointToken: 503}}, authz.SignInProviderUnavailable, "token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
			e.fake.SetFaults(tc.faults)
			id, err := e.signIn("alice")
			wantError(t, id, err, tc.code, tc.check)
			if tc.check != "subject" && (id.Subject != "" || len(id.Groups) != 0) {
				t.Errorf("an identity from an answer that did not hold: %+v", id)
			}
		})
	}

	t.Run("token endpoint error code", func(t *testing.T) {
		e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
		e.fake.SetFaults(oidctest.Faults{TokenError: "invalid_grant"})
		_, err := e.signIn("alice")
		var ie *idp.Error
		if !errors.As(err, &ie) || ie.ProviderError != "invalid_grant" || ie.Status != http.StatusBadRequest {
			t.Errorf("error %+v, want invalid_grant with status 400", ie)
		}
	})

	t.Run("several audiences with azp", func(t *testing.T) {
		e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
		e.fake.SetFaults(oidctest.Faults{Audience: []string{oidctest.DefaultClientID, "other"}, AuthorizedParty: oidctest.DefaultClientID})
		e.mustSignIn("alice")
	})

	t.Run("nbf within the skew", func(t *testing.T) {
		e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
		e.fake.SetFaults(oidctest.Faults{NotBeforeIn: 2 * time.Minute, IssuedAtIn: 2 * time.Minute})
		e.mustSignIn("alice")
	})

	t.Run("a wrong code", func(t *testing.T) {
		e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
		a := e.start(idp.AuthOptions{})
		e.authorize(a, "alice")
		id, err := e.p.Exchange(t.Context(), "not-the-code", a.verifier, a.nonce)
		wantError(t, id, err, authz.SignInProviderError, "token")
	})

	t.Run("a wrong verifier", func(t *testing.T) {
		e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
		a := e.start(idp.AuthOptions{})
		q := e.authorize(a, "alice")
		id, err := e.p.Exchange(t.Context(), q.Get("code"), oauth2.GenerateVerifier(), a.nonce)
		wantError(t, id, err, authz.SignInProviderError, "token")
	})

	t.Run("no nonce of the sign-in", func(t *testing.T) {
		e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
		a := e.start(idp.AuthOptions{})
		q := e.authorize(a, "alice")
		id, err := e.p.Exchange(t.Context(), q.Get("code"), a.verifier, "")
		wantError(t, id, err, authz.SignInInvalidToken, "nonce")
	})

	t.Run("the provider is slow", func(t *testing.T) {
		e := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
		// The fake holds a POST for the whole delay: it waits before it
		// reads the body, so it does not see the client go. The delay is
		// short for that reason; the sign-in gives up long before.
		e.fake.SetFaults(oidctest.Faults{Delay: map[oidctest.Endpoint]time.Duration{oidctest.EndpointToken: 2 * time.Second}})
		a := e.start(idp.AuthOptions{})
		q := e.authorize(a, "alice")
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		id, err := e.p.Exchange(ctx, q.Get("code"), a.verifier, a.nonce)
		wantError(t, id, err, authz.SignInProviderUnavailable, "token")
	})
}

func TestUnknownKeyIDFetchesTheKeysAgain(t *testing.T) {
	e := setup(t, oidctest.Options{Preset: oidctest.Generic, OwnKeys: true}, "p", generic, nil)
	e.mustSignIn("alice")
	before := e.fake.Hits(oidctest.EndpointKeys)
	if _, err := e.fake.RotateKey(); err != nil {
		t.Fatal(err)
	}
	e.mustSignIn("alice")
	if e.fake.Hits(oidctest.EndpointKeys) <= before {
		t.Error("a token of a new key ID did not make meshi fetch the keys again")
	}
	e.fake.RetireKeys()
	e.mustSignIn("bob")
}

// swapIDToken is a transport that replaces the ID token of the token
// endpoint's answers with mint's: a code injection, or a token of another
// provider.
type swapIDToken struct {
	base     http.RoundTripper
	tokenURL string
	mint     func() string
}

func (s *swapIDToken) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(r)
	if err != nil || r.URL.String() != s.tokenURL {
		return resp, err
	}
	return replaceJSONField(resp, "id_token", s.mint())
}

func TestIssuerMixUp(t *testing.T) {
	// meshi trusts B. A, a provider of its own keys, mints ID tokens that
	// claim B's issuer and meshi's audience.
	b := setup(t, oidctest.Options{Preset: oidctest.Generic, OwnKeys: true}, "b", generic, nil)
	a := oidctest.Start(t, oidctest.Options{Preset: oidctest.Generic, OwnKeys: true, Identities: oidctest.People(oidctest.Generic)})
	a.SetFaults(oidctest.Faults{Issuer: b.fake.Issuer()})

	var nonce string
	client := &http.Client{Transport: &swapIDToken{
		base:     http.DefaultTransport,
		tokenURL: b.fake.Endpoint().TokenURL,
		mint: func() string {
			tok, err := a.IDToken("alice", nonce)
			if err != nil {
				t.Error(err)
			}
			return tok
		},
	}}
	b.p = b.build(client)
	at := b.start(idp.AuthOptions{})
	nonce = at.nonce
	q := b.authorize(at, "alice")
	id, err := b.p.Exchange(t.Context(), q.Get("code"), at.verifier, at.nonce)
	wantError(t, id, err, authz.SignInInvalidToken, "id_token")

	// An ID token B signed for another sign-in (another nonce) is refused
	// too.
	client.Transport.(*swapIDToken).mint = func() string {
		tok, err := b.fake.IDToken("bob", "the nonce of another sign-in")
		if err != nil {
			t.Error(err)
		}
		return tok
	}
	at = b.start(idp.AuthOptions{})
	q = b.authorize(at, "alice")
	id, err = b.p.Exchange(t.Context(), q.Get("code"), at.verifier, at.nonce)
	wantError(t, id, err, authz.SignInInvalidToken, "nonce")
}

func TestCheckResponseIssuer(t *testing.T) {
	plain := setup(t, oidctest.Options{Preset: oidctest.Generic}, "p", generic, nil)
	kc := setup(t, oidctest.Options{Preset: oidctest.Keycloak, ISSParameter: true}, "k", "keycloak: {url: URL, realm: meshi, restrictedByProvider: true}", nil)

	check := func(e *env, faults oidctest.Faults) error {
		t.Helper()
		e.fake.SetFaults(faults)
		defer e.fake.SetFaults(oidctest.Faults{})
		a := e.start(idp.AuthOptions{})
		return e.p.CheckResponseIssuer(e.authorize(a, "alice"))
	}
	wantMixUp := func(err error) {
		t.Helper()
		var ie *idp.Error
		if !errors.As(err, &ie) || ie.Code != authz.SignInStateMismatch || ie.Check != "iss" {
			t.Errorf("error %v, want state_mismatch at iss", err)
		}
	}
	if err := check(plain, oidctest.Faults{}); err != nil {
		t.Errorf("no iss from a provider that sends none: %v", err)
	}
	if err := check(kc, oidctest.Faults{}); err != nil {
		t.Errorf("the provider's own iss: %v", err)
	}
	wantMixUp(check(plain, oidctest.Faults{ISS: "https://idp.example.net"}))
	wantMixUp(check(kc, oidctest.Faults{ISS: plain.fake.Issuer()}))
	wantMixUp(check(kc, oidctest.Faults{OmitISS: true}))
	wantMixUp(plain.p.CheckResponseIssuer(url.Values{"iss": {plain.fake.Issuer(), plain.fake.Issuer()}}))

	// The iss check comes before the error parameter is read: an error
	// from another provider is a mix-up too.
	kc.fake.SetFaults(oidctest.Faults{AuthorizeError: "access_denied"})
	a := kc.start(idp.AuthOptions{})
	q := kc.authorize(a, "alice")
	if err := kc.p.CheckResponseIssuer(q); err != nil {
		t.Errorf("an error answer with the provider's iss: %v", err)
	}
	if ae := idp.AuthorizationError(q); ae == nil || ae.ProviderError != "access_denied" || ae.Code != authz.SignInProviderError {
		t.Errorf("authorization error %+v", ae)
	}
}

func TestPersonChecks(t *testing.T) {
	type tc struct {
		name     string
		opts     oidctest.Options
		body     string
		issuer   bool
		extra    []string
		setup    func(*env)
		person   string
		code     string
		check    string
		passed   []string
		warnings string
		after    func(*testing.T, *idp.Identity)
	}
	people := func(p oidctest.Preset, edit func(*oidctest.Identity)) []oidctest.Identity {
		ps := oidctest.People(p)
		for i := range ps {
			if ps[i].Name == "alice" {
				edit(&ps[i])
			}
		}
		return ps
	}
	entra := "entra: {tenantID: " + oidctest.DefaultTenantID + "}"
	cases := []tc{
		// auth_time and maxAuthAge.
		{name: "auth_time within maxAuthAge", opts: oidctest.Options{Identities: people(oidctest.Generic, func(i *oidctest.Identity) { i.AuthAge = 5 * time.Minute })},
			body: generic, extra: []string{"maxAuthAge: 15m"}, person: "alice", passed: []string{"auth_time"}},
		{name: "auth_time too old", opts: oidctest.Options{Identities: people(oidctest.Generic, func(i *oidctest.Identity) { i.AuthAge = 2 * time.Hour })},
			body: generic, extra: []string{"maxAuthAge: 15m"}, person: "alice", code: authz.SignInAuthTooOld, check: "auth_time"},
		{name: "no auth_time with maxAuthAge", opts: oidctest.Options{Faults: oidctest.Faults{OmitAuthTime: true}},
			body: generic, extra: []string{"maxAuthAge: 15m"}, person: "alice", code: authz.SignInAuthTooOld, check: "auth_time"},
		// MFA.
		{name: "requireMFA with pwd and otp", body: generic, extra: []string{"requireMFA: true"}, person: "alice", passed: []string{"amr"}},
		{name: "requireMFA with pwd only", body: generic, extra: []string{"requireMFA: true"}, person: "bob", code: authz.SignInMFARequired, check: "amr"},
		{name: "requireACR met", opts: oidctest.Options{Identities: people(oidctest.Generic, func(i *oidctest.Identity) { i.ACR = "gold" })},
			body: generic, extra: []string{"requireACR: [gold]"}, person: "alice", passed: []string{"acr"}},
		{name: "requireACR not met", opts: oidctest.Options{Identities: people(oidctest.Generic, func(i *oidctest.Identity) { i.ACR = "bronze" })},
			body: generic, extra: []string{"requireACR: [gold]"}, person: "alice", code: authz.SignInMFARequired, check: "acr"},
		{name: "requireACR without acr", body: generic, extra: []string{"requireACR: [gold]"}, person: "alice", code: authz.SignInMFARequired, check: "acr"},
		// Restrictions.
		{name: "not in allowedGroups", body: generic, person: "dave", code: authz.SignInRestricted, check: "allowed_groups"},
		{name: "allowedGroups compare case", body: "oidc: {issuer: ISSUER, allowedGroups: [MESHI-USERS]}", person: "alice", code: authz.SignInRestricted, check: "allowed_groups"},
		{name: "allowedEmailDomains", body: "oidc: {issuer: ISSUER, allowedEmailDomains: [Example.com], emailVerified: required}", person: "alice", passed: []string{"allowed_email_domains"}},
		{name: "outside allowedEmailDomains", body: "oidc: {issuer: ISSUER, allowedEmailDomains: [example.com], emailVerified: required}", person: "dave", code: authz.SignInRestricted, check: "allowed_email_domains"},
		{name: "allowedEmailDomains with an unverified email", opts: oidctest.Options{Identities: people(oidctest.Generic, func(i *oidctest.Identity) { i.EmailVerified = false })},
			body: "oidc: {issuer: ISSUER, allowedEmailDomains: [example.com], emailVerified: required}", person: "alice", code: authz.SignInEmailUnverified, check: "allowed_email_domains"},
		{name: "unverified email without a domain restriction", opts: oidctest.Options{Identities: people(oidctest.Generic, func(i *oidctest.Identity) { i.EmailVerified = false })},
			body: generic, person: "alice", passed: []string{"allowed_groups"}, warnings: "did not verify the email"},
		{name: "restrictedByProvider", body: "oidc: {issuer: ISSUER, restrictedByProvider: true}", person: "dave", passed: []string{"restricted_by_provider"}},
		// Google.
		{name: "google hd", opts: oidctest.Options{Preset: oidctest.Google}, body: "google: {domains: [EXAMPLE.com, example.org]}", issuer: true, person: "alice", passed: []string{"domains", "email_verified"}},
		{name: "google without hd", opts: oidctest.Options{Preset: oidctest.Google}, body: "google: {domains: [example.com]}", issuer: true, person: "dave", code: authz.SignInRestricted, check: "domains"},
		{name: "google with another hd", opts: oidctest.Options{Preset: oidctest.Google, Faults: oidctest.Faults{Claims: map[string]any{"hd": "example.net"}}},
			body: "google: {domains: [example.com]}", issuer: true, person: "alice", code: authz.SignInRestricted, check: "domains"},
		{name: "google email not verified", opts: oidctest.Options{Preset: oidctest.Google, Faults: oidctest.Faults{Claims: map[string]any{"email_verified": false}}},
			body: "google: {domains: [example.com]}", issuer: true, person: "alice", code: authz.SignInEmailUnverified, check: "email_verified"},
		{name: "google email_verified as a string", opts: oidctest.Options{Preset: oidctest.Google, Faults: oidctest.Faults{Claims: map[string]any{"email_verified": "true"}}},
			body: "google: {domains: [example.com]}", issuer: true, person: "alice", passed: []string{"email_verified"}},
		// Entra.
		{name: "entra tenant", opts: oidctest.Options{Preset: oidctest.Entra}, body: entra, issuer: true, person: "alice", passed: []string{"tenant"}},
		{name: "entra another tenant", opts: oidctest.Options{Preset: oidctest.Entra, Faults: oidctest.Faults{Claims: map[string]any{"tid": "11111111-2222-4333-8444-555555555555"}}},
			body: entra, issuer: true, person: "alice", code: authz.SignInRestricted, check: "tenant"},
		{name: "entra consumer tenant", opts: oidctest.Options{Preset: oidctest.Entra, Faults: oidctest.Faults{Claims: map[string]any{"tid": oidctest.EntraConsumerTenant}}},
			body: entra, issuer: true, person: "alice", code: authz.SignInRestricted, check: "tenant"},
		{name: "entra overage with groups", opts: oidctest.Options{Preset: oidctest.Entra, Identities: people(oidctest.Entra, func(i *oidctest.Identity) { i.GroupOverage = true })},
			body: entra, issuer: true, person: "alice", code: authz.SignInTooManyGroups, check: "groups"},
		{name: "entra overage with both", opts: oidctest.Options{Preset: oidctest.Entra, Identities: people(oidctest.Entra, func(i *oidctest.Identity) { i.GroupOverage = true })},
			body: "entra: {tenantID: " + oidctest.DefaultTenantID + ", groupsFrom: both}", issuer: true, person: "alice", code: authz.SignInTooManyGroups, check: "groups"},
		{name: "entra overage with roles only", opts: oidctest.Options{Preset: oidctest.Entra, Identities: people(oidctest.Entra, func(i *oidctest.Identity) {
			i.GroupOverage = true
			i.Roles = []string{"Meshi.Admin"}
		})},
			body: "entra: {tenantID: " + oidctest.DefaultTenantID + ", groupsFrom: roles}", issuer: true, person: "alice", passed: []string{"tenant"}, warnings: "overage"},
		{name: "entra more than 200 groups", opts: oidctest.Options{Preset: oidctest.Entra, Identities: people(oidctest.Entra, func(i *oidctest.Identity) {
			for n := range 201 {
				i.Groups = append(i.Groups, fmt.Sprintf("00000000-0000-4000-8000-%012d", n))
			}
		})},
			body: entra, issuer: true, person: "alice", code: authz.SignInTooManyGroups, check: "groups"},
		// Userinfo.
		{name: "gitlab userinfo of another sub", opts: oidctest.Options{Preset: oidctest.GitLab, Faults: oidctest.Faults{UserinfoSubject: "1"}},
			body: "gitlab: {url: URL}", person: "alice", code: authz.SignInInvalidToken, check: "userinfo"},
		{name: "groups from userinfo that fails", opts: oidctest.Options{Preset: oidctest.GitLab, Faults: oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointUserinfo: 500}}},
			body: "gitlab: {url: URL}", person: "alice", code: authz.SignInProviderUnavailable, check: "userinfo"},
		{name: "groups from userinfo that refuses", opts: oidctest.Options{Preset: oidctest.GitLab, Faults: oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointUserinfo: 403}}},
			body: "gitlab: {url: URL}", person: "alice", code: authz.SignInProviderError, check: "userinfo"},
		{name: "email from userinfo", opts: oidctest.Options{UserinfoOnly: []string{"email", "email_verified"}},
			body: generic, person: "alice", passed: []string{"userinfo"}, after: func(t *testing.T, id *idp.Identity) {
				if id.VerifiedEmail != "alice@"+oidctest.ExampleDomain {
					t.Errorf("verified email %q, want userinfo's", id.VerifiedEmail)
				}
			}},
		{name: "email from userinfo of another sub", opts: oidctest.Options{UserinfoOnly: []string{"email", "email_verified"}, Faults: oidctest.Faults{UserinfoSubject: "someone-else"}},
			body: generic, person: "alice", code: authz.SignInInvalidToken, check: "userinfo"},
		{name: "email from a userinfo that fails", opts: oidctest.Options{UserinfoOnly: []string{"email", "email_verified"}, Faults: oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointUserinfo: 500}}},
			body: generic, person: "alice", passed: []string{"allowed_groups"}, warnings: "userinfo could not be read"},
		{name: "oidc groups from userinfo", opts: oidctest.Options{UserinfoOnly: []string{"groups"}},
			body: "oidc: {issuer: ISSUER, allowedGroups: [meshi-admins], groupsFromUserinfo: true}", person: "alice", passed: []string{"userinfo", "allowed_groups"}},
		{name: "oidc groups in userinfo only, not read", opts: oidctest.Options{UserinfoOnly: []string{"groups"}},
			body: generic, person: "alice", code: authz.SignInRestricted, check: "allowed_groups"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.opts.Preset == "" {
				c.opts.Preset = oidctest.Generic
			}
			var adjust adjustFunc
			if c.issuer {
				adjust = fakeIssuer
			}
			e := setup(t, c.opts, "p", c.body, adjust, c.extra...)
			if c.setup != nil {
				c.setup(e)
			}
			id, err := e.signIn(c.person)
			if c.code != "" {
				wantError(t, id, err, c.code, c.check)
				if c.code != authz.SignInInvalidToken && c.check != "userinfo" && id.Subject == "" {
					t.Error("a failed check of the person left the identity empty")
				}
			} else if err != nil {
				t.Fatalf("sign-in: %v (checks %+v)", err, id.Checks)
			}
			for _, name := range c.passed {
				if !slices.ContainsFunc(id.Checks, func(ch idp.Check) bool { return ch.Name == name && ch.Passed }) {
					t.Errorf("check %s did not pass: %+v", name, id.Checks)
				}
			}
			if c.warnings != "" && !slices.ContainsFunc(id.Warnings, func(w string) bool { return strings.Contains(w, c.warnings) }) {
				t.Errorf("no warning about %q: %q", c.warnings, id.Warnings)
			}
			if c.after != nil {
				c.after(t, id)
			}
		})
	}
}

func TestEntraRoles(t *testing.T) {
	ps := oidctest.People(oidctest.Entra)
	ps[0].Roles = []string{"Meshi.Admin", "Meshi.Viewer"}
	e := setup(t, oidctest.Options{Preset: oidctest.Entra, Identities: ps}, "corp",
		"entra: {tenantID: "+strings.ToUpper(oidctest.DefaultTenantID)+", groupsFrom: both, allowedGroups: [role:Meshi.Admin]}",
		fakeIssuer)
	id := e.mustSignIn("alice")
	want := []string{oidctest.EntraGroupUsers, oidctest.EntraGroupAdmins, "role:Meshi.Admin", "role:Meshi.Viewer"}
	if !slices.Equal(id.Groups, want) {
		t.Errorf("groups %q, want %q", id.Groups, want)
	}
	if id.Email != "" || id.VerifiedEmail != "" {
		t.Errorf("Entra's email is used: %q", id.Email)
	}
}

func TestSubjectIsExact(t *testing.T) {
	// A subject a person could choose (a fullwidth "admin") is kept as it
	// is: never folded into another person's.
	ps := oidctest.People(oidctest.Generic)
	ps[0].Subject = "ａｄｍｉｎ"
	ps[1].Subject = "Admin"
	e := setup(t, oidctest.Options{Preset: oidctest.Generic, Identities: ps}, "p", "oidc: {issuer: ISSUER, restrictedByProvider: true}", nil)
	if id := e.mustSignIn("alice"); id.Subject != "ａｄｍｉｎ" {
		t.Errorf("subject %q, want the fullwidth one unchanged", id.Subject)
	}
	if id := e.mustSignIn("bob"); id.Subject != "Admin" {
		t.Errorf("subject %q, want Admin unchanged", id.Subject)
	}
}

func TestNormalisedStrings(t *testing.T) {
	ps := oidctest.People(oidctest.Generic)
	ps[0].Groups = []string{"ｍｅｓｈｉ-users", "meshi-users", "Team ①"}
	ps[0].DisplayName = "Ａｌｉｃｅ"
	ps[0].Email = "ＡＬＩＣＥ@Example.com"
	e := setup(t, oidctest.Options{Preset: oidctest.Generic, Identities: ps}, "p", generic, nil)
	id := e.mustSignIn("alice")
	if !slices.Equal(id.Groups, []string{"meshi-users", "Team 1"}) {
		t.Errorf("groups %q", id.Groups)
	}
	if id.DisplayName != "Alice" || id.Email != "ALICE@Example.com" || id.VerifiedEmail != id.Email {
		t.Errorf("display name %q, email %q, verified %q", id.DisplayName, id.Email, id.VerifiedEmail)
	}
}

func TestBuild(t *testing.T) {
	t.Run("discovery names another issuer", func(t *testing.T) {
		fake := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{DiscoveryIssuer: "https://idp.example.net"}})
		wantBuildError(t, fake, "names the issuer")
	})
	t.Run("discovery without S256", func(t *testing.T) {
		fake := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{CodeChallengeMethods: []string{"plain"}}})
		wantBuildError(t, fake, "without S256")
	})
	t.Run("discovery with an empty list of methods", func(t *testing.T) {
		fake := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{CodeChallengeMethods: []string{}}})
		wantBuildError(t, fake, "without S256")
	})
	t.Run("discovery without a list of methods", func(t *testing.T) {
		fake := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{OmitCodeChallengeMethods: true}})
		if _, err := buildFor(t, fake, fake.Client()); err != nil {
			t.Errorf("a provider that lists no methods is refused: %v", err)
		}
	})
	t.Run("discovery fails", func(t *testing.T) {
		fake := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointDiscovery: 503}}})
		wantBuildError(t, fake, "answered 503")
	})
	t.Run("keys fail", func(t *testing.T) {
		fake := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{Fail: map[oidctest.Endpoint]int{oidctest.EndpointKeys: 500}}})
		wantBuildError(t, fake, "the keys (jwks_uri) at")
	})
	t.Run("not answering", func(t *testing.T) {
		fake := oidctest.Start(t, oidctest.Options{Faults: oidctest.Faults{Delay: map[oidctest.Endpoint]time.Duration{oidctest.EndpointDiscovery: time.Minute}}})
		rp := providerFor(t, fake)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := oidc.Build(ctx, idp.BuildOptions{Provider: &rp, HTTPClient: fake.Client()})
		if err == nil || !strings.Contains(err.Error(), "did not answer in time") {
			t.Errorf("error %v", err)
		}
	})
	t.Run("a GitHub provider", func(t *testing.T) {
		rp := resolve(t, "gh", "github: {organizations: [example]}")
		if _, err := oidc.Build(t.Context(), idp.BuildOptions{Provider: &rp}); err == nil {
			t.Error("built a GitHub provider")
		}
	})
	t.Run("no provider", func(t *testing.T) {
		if _, err := oidc.Build(t.Context(), idp.BuildOptions{}); err == nil {
			t.Error("built nothing")
		}
	})
}

func TestBuildOverTLSWithACAFile(t *testing.T) {
	fake := oidctest.Start(t, oidctest.Options{TLS: true, Host: "localhost", Identities: oidctest.People(oidctest.Generic)})
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, fake.CertificatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	rp := providerFor(t, fake)
	rp.CAFile = caFile
	// Without the CA bundle, the provider's certificate is not trusted.
	if _, err := oidc.Build(t.Context(), idp.BuildOptions{Provider: &config.ResolvedProvider{ID: "x", Preset: config.PresetOIDC, Issuer: rp.Issuer}}); err == nil {
		t.Error("a self-signed provider was trusted without its CA")
	}
	// BuildOptions without a client make one from the provider's caFile.
	p, err := oidc.Build(t.Context(), idp.BuildOptions{Provider: &rp, ClientSecret: fake.ClientSecret})
	if err != nil {
		t.Fatalf("building with the CA file: %v", err)
	}
	e := &env{t: t, fake: fake, rp: rp, p: p}
	e.mustSignIn("alice")
}

// providerFor is a generic provider of fake, restricted by the provider.
func providerFor(t *testing.T, fake *oidctest.Server) config.ResolvedProvider {
	t.Helper()
	return resolve(t, "p", "oidc: {issuer: "+fake.Issuer()+", restrictedByProvider: true}")
}

func buildFor(t *testing.T, fake *oidctest.Server, client *http.Client) (idp.Provider, error) {
	t.Helper()
	rp := providerFor(t, fake)
	return oidc.Build(t.Context(), idp.BuildOptions{Provider: &rp, HTTPClient: client})
}

func wantBuildError(t *testing.T, fake *oidctest.Server, want string) {
	t.Helper()
	_, err := buildFor(t, fake, fake.Client())
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("build error %v, want one with %q", err, want)
	}
}

func TestEndSessionURL(t *testing.T) {
	kc := setup(t, oidctest.Options{Preset: oidctest.Keycloak}, "kc", "keycloak: {url: URL, realm: meshi, restrictedByProvider: true}", nil, "logout: provider")
	got := kc.p.EndSessionURL(publicURL + "/")
	u, err := url.Parse(got)
	if err != nil || !strings.HasPrefix(got, kc.fake.EndSessionURL()+"?") {
		t.Fatalf("end session URL %q, want the fake's", got)
	}
	if u.Query().Get("client_id") != oidctest.DefaultClientID || u.Query().Get("post_logout_redirect_uri") != publicURL+"/" || u.Query().Has("id_token_hint") {
		t.Errorf("end session parameters %v", u.Query())
	}

	local := setup(t, oidctest.Options{Preset: oidctest.Keycloak}, "kc", "keycloak: {url: URL, realm: meshi, restrictedByProvider: true}", nil)
	if got := local.p.EndSessionURL(publicURL + "/"); got != "" {
		t.Errorf("logout: local gives %q", got)
	}
	gl := setup(t, oidctest.Options{Preset: oidctest.GitLab}, "gl", "gitlab: {url: URL}", nil, "logout: provider")
	if got := gl.p.EndSessionURL(publicURL + "/"); got != "" {
		t.Errorf("a provider without end_session_endpoint gives %q", got)
	}
	if kc.p.ID() != "kc" {
		t.Errorf("ID %q", kc.p.ID())
	}
}

func TestClientSecretChanges(t *testing.T) {
	fake := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), RedirectURIs: []string{publicURL + "/auth/callback/p"}})
	rp := resolve(t, "p", "oidc: {issuer: "+fake.Issuer()+", restrictedByProvider: true}")
	secret := "an old secret"
	p, err := oidc.Build(t.Context(), idp.BuildOptions{Provider: &rp, ClientSecret: func() string { return secret }, HTTPClient: fake.Client()})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, fake: fake, rp: rp, p: p}
	id, err := e.signIn("alice")
	wantError(t, id, err, authz.SignInProviderError, "token")
	secret = fake.ClientSecret()
	e.mustSignIn("alice")
}
