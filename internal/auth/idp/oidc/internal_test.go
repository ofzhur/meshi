// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

// mini is a provider of a few handlers for what oidctest does not serve:
// any discovery document, a userinfo answer as a JWT, and a record of how
// the client authenticated at the token endpoint. Its token endpoint
// redeems any code.
type mini struct {
	srv *httptest.Server
	key *ecdsa.PrivateKey

	mu          sync.Mutex
	doc         map[string]any
	idClaims    map[string]any
	userinfo    map[string]any
	userinfoJWT bool
	userinfoKey *ecdsa.PrivateKey
	tokenAuth   string
}

const miniKeyID = "mini-1"

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// newMini starts a mini provider over HTTPS; edit changes its discovery
// document.
func newMini(t *testing.T, edit func(doc map[string]any)) *mini {
	t.Helper()
	m := &mini{key: newKey(t)}
	mux := http.NewServeMux()
	m.srv = httptest.NewTLSServer(mux)
	t.Cleanup(m.srv.Close)
	base := m.srv.URL
	m.doc = map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/authorize",
		"token_endpoint":                        base + "/token",
		"userinfo_endpoint":                     base + "/userinfo",
		"jwks_uri":                              base + "/keys",
		"id_token_signing_alg_values_supported": []string{"ES256"},
		"code_challenge_methods_supported":      []string{"S256"},
	}
	if edit != nil {
		edit(m.doc)
	}
	m.idClaims = map[string]any{"preferred_username": "alice"}
	m.userinfo = map[string]any{}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		writeJSON(w, m.doc)
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		pub, _ := m.key.PublicKey.Bytes()
		writeJSON(w, map[string]any{"keys": []any{map[string]any{
			"kty": "EC", "crv": "P-256", "kid": miniKeyID, "alg": "ES256", "use": "sig",
			"x": b64(pub[1:33]), "y": b64(pub[33:65]),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.Header.Get("Authorization") != "":
			m.tokenAuth = "basic"
		case r.PostForm.Get("client_secret") != "":
			m.tokenAuth = "post"
		default:
			m.tokenAuth = "none"
		}
		now := time.Now()
		c := map[string]any{"iss": base, "sub": "s-1", "aud": "meshi", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
		maps.Copy(c, m.idClaims)
		writeJSON(w, map[string]any{"access_token": "mini-access", "token_type": "Bearer", "id_token": sign(m.key, c)})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		c := map[string]any{"sub": "s-1"}
		maps.Copy(c, m.userinfo)
		if !m.userinfoJWT {
			writeJSON(w, c)
			return
		}
		key := m.key
		if m.userinfoKey != nil {
			key = m.userinfoKey
		}
		w.Header().Set("Content-Type", "application/jwt; charset=utf-8")
		_, _ = w.Write([]byte(sign(key, c)))
	})
	return m
}

// provider is a generic provider of m, groups from userinfo.
func (m *mini) provider() config.ResolvedProvider {
	return config.ResolvedProvider{
		ID: "m", Preset: config.PresetOIDC, Issuer: m.srv.URL, ClientID: "meshi",
		RedirectURL: "https://meshi.example.com/auth/callback/m", Scopes: config.ScopesOIDC,
		Subject: config.SubjectSub, UsernameClaims: []string{"preferred_username", "sub"},
		EmailClaim: "email", GroupsClaim: "groups", GroupsFromUserinfo: true, RestrictedByProvider: true,
		Logout: config.LogoutLocal,
	}
}

func (m *mini) build(t *testing.T, rp config.ResolvedProvider) *Provider {
	t.Helper()
	p, err := Build(t.Context(), idp.BuildOptions{Provider: &rp, ClientSecret: func() string { return "mini-secret" }, HTTPClient: m.srv.Client()})
	if err != nil {
		t.Fatalf("building: %v", err)
	}
	return p.(*Provider)
}

// exchange redeems a code with the nonce the ID token carries.
func (m *mini) exchange(t *testing.T, p *Provider) (*idp.Identity, error) {
	t.Helper()
	nonce := oauth2.GenerateVerifier()
	m.update(func(m *mini) { m.idClaims["nonce"] = nonce })
	return p.Exchange(t.Context(), "any-code", oauth2.GenerateVerifier(), nonce)
}

// update changes m under its lock, as its handlers read it.
func (m *mini) update(f func(m *mini)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f(m)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// sign makes an ES256 JWT of claims.
func sign(key *ecdsa.PrivateKey, claims map[string]any) string {
	h, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": miniKeyID, "typ": "JWT"})
	p, _ := json.Marshal(claims)
	in := b64(h) + "." + b64(p)
	sum := sha256.Sum256([]byte(in))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		panic(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return in + "." + b64(sig)
}

func TestDiscoveryChecks(t *testing.T) {
	cases := []struct {
		name string
		edit func(doc map[string]any)
		want string // "" builds
	}{
		{"complete", nil, ""},
		{"issuer with a trailing slash", func(d map[string]any) { d["issuer"] = d["issuer"].(string) + "/" }, "names the issuer"},
		{"no authorization_endpoint", func(d map[string]any) { delete(d, "authorization_endpoint") }, "has no authorization_endpoint"},
		{"no token_endpoint", func(d map[string]any) { delete(d, "token_endpoint") }, "has no token_endpoint"},
		{"no jwks_uri", func(d map[string]any) { delete(d, "jwks_uri") }, "has no jwks_uri"},
		{"no userinfo_endpoint", func(d map[string]any) { delete(d, "userinfo_endpoint") }, ""},
		{"an http token endpoint", func(d map[string]any) { d["token_endpoint"] = "http://idp.example.com/token" }, "token_endpoint: http://idp.example.com is not https"},
		{"an http userinfo endpoint", func(d map[string]any) { d["userinfo_endpoint"] = "http://idp.example.com/userinfo" }, "userinfo_endpoint: http://idp.example.com is not https"},
		{"a relative endpoint", func(d map[string]any) { d["token_endpoint"] = "/token" }, "not an absolute URL"},
		{"a user name", func(d map[string]any) { d["token_endpoint"] = "https://u@idp.example.com/token" }, "has a user name"},
		{"a fragment", func(d map[string]any) { d["end_session_endpoint"] = "https://idp.example.com/logout#x" }, "has a fragment"},
		{"plain PKCE only", func(d map[string]any) { d["code_challenge_methods_supported"] = []string{"plain"} }, "without S256"},
		{"no PKCE methods listed", func(d map[string]any) { delete(d, "code_challenge_methods_supported") }, ""},
		{"HS256 only", func(d map[string]any) { d["id_token_signing_alg_values_supported"] = []string{"HS256", "none"} }, "none of which meshi accepts"},
		{"no algorithms listed", func(d map[string]any) { delete(d, "id_token_signing_alg_values_supported") }, ""},
		{"private_key_jwt only", func(d map[string]any) { d["token_endpoint_auth_methods_supported"] = []string{"private_key_jwt"} }, "neither client_secret_basic nor client_secret_post"},
		{"not JSON", func(d map[string]any) { d["issuer"] = func() {} }, "not the JSON meshi expects"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMini(t, tc.edit)
			rp := m.provider()
			_, err := Build(t.Context(), idp.BuildOptions{Provider: &rp, HTTPClient: m.srv.Client()})
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("error %v, want one with %q", err, tc.want)
			}
		})
	}
}

func TestDiscoveryHTTPIssuer(t *testing.T) {
	// A plain http issuer (on a loopback address) may have http
	// endpoints; an https one may not.
	u, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:5556/dex", nil)
	if err := checkEndpoint(u.URL, "http://127.0.0.1:5556/dex/token"); err != nil {
		t.Errorf("http endpoint of an http issuer: %v", err)
	}
	u, _ = http.NewRequest(http.MethodGet, "https://idp.example.com", nil)
	if err := checkEndpoint(u.URL, "http://idp.example.com/token"); err == nil {
		t.Error("http endpoint of an https issuer")
	}
}

func TestAlgorithms(t *testing.T) {
	cases := []struct {
		listed []string
		want   []string
	}{
		{nil, []string{"RS256"}},
		{[]string{"RS256", "HS256", "none"}, []string{"RS256"}},
		{[]string{"ES256", "PS384", "EdDSA", "ES256"}, []string{"ES256", "PS384", "EdDSA"}},
		{[]string{"HS256"}, nil},
	}
	for _, tc := range cases {
		got, err := (&discovery{SigningAlgs: tc.listed}).algorithms()
		if !slices.Equal(got, tc.want) || (tc.want == nil) != (err != nil) {
			t.Errorf("algorithms(%q) = %q, %v; want %q", tc.listed, got, err, tc.want)
		}
	}
}

func TestAuthStyle(t *testing.T) {
	cases := []struct {
		listed []string
		want   oauth2.AuthStyle
		err    bool
	}{
		{nil, oauth2.AuthStyleInHeader, false},
		{[]string{"client_secret_post", "client_secret_basic"}, oauth2.AuthStyleInHeader, false},
		{[]string{"client_secret_post", "private_key_jwt"}, oauth2.AuthStyleInParams, false},
		{[]string{"private_key_jwt", "tls_client_auth"}, 0, true},
	}
	for _, tc := range cases {
		got, err := (&discovery{TokenAuthMethods: tc.listed}).authStyle()
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("authStyle(%q) = %v, %v", tc.listed, got, err)
		}
	}
}

func TestTokenEndpointAuthentication(t *testing.T) {
	for _, tc := range []struct {
		methods []string
		want    string
	}{
		{nil, "basic"},
		{[]string{"client_secret_post"}, "post"},
	} {
		m := newMini(t, func(d map[string]any) {
			if tc.methods != nil {
				d["token_endpoint_auth_methods_supported"] = tc.methods
			}
		})
		p := m.build(t, m.provider())
		if _, err := m.exchange(t, p); err != nil {
			t.Fatalf("exchange: %v", err)
		}
		var got string
		m.update(func(m *mini) { got = m.tokenAuth })
		if got != tc.want {
			t.Errorf("methods %q: the client authenticated with %s, want %s", tc.methods, got, tc.want)
		}
	}
}

func TestUserinfoAsJWT(t *testing.T) {
	m := newMini(t, nil)
	p := m.build(t, m.provider())
	m.update(func(m *mini) {
		m.userinfo = map[string]any{"groups": []string{"meshi-users"}}
		m.userinfoJWT = true
	})
	id, err := m.exchange(t, p)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if !slices.Equal(id.Groups, []string{"meshi-users"}) {
		t.Errorf("groups %q, want userinfo's", id.Groups)
	}

	other := newKey(t)
	m.update(func(m *mini) { m.userinfoKey = other })
	id, err = m.exchange(t, p)
	if idp.Code(err) != authz.SignInInvalidToken || err.(*idp.Error).Check != "userinfo" {
		t.Errorf("a userinfo JWT of another key: %v", err)
	}
	if id == nil || id.Passed() {
		t.Error("the failed check is not recorded")
	}
}

// A signed userinfo answer that holds iss must hold the issuer's, and
// one that holds aud must name meshi's client ID (OpenID Connect Core
// 5.3.2). Without them it is accepted, as is a JSON answer.
func TestUserinfoJWTIssuerAndAudience(t *testing.T) {
	m := newMini(t, nil)
	p := m.build(t, m.provider())
	base := m.srv.URL
	for _, tc := range []struct {
		name   string
		claims map[string]any
		jwt    bool
		ok     bool
	}{
		{"no iss, no aud", map[string]any{}, true, true},
		{"the issuer and meshi", map[string]any{"iss": base, "aud": "meshi"}, true, true},
		{"meshi among audiences", map[string]any{"iss": base, "aud": []string{"other", "meshi"}}, true, true},
		{"a null aud", map[string]any{"aud": nil}, true, true},
		{"another issuer", map[string]any{"iss": "https://evil.example"}, true, false},
		{"the issuer with a slash", map[string]any{"iss": base + "/"}, true, false},
		{"a number as iss", map[string]any{"iss": 7}, true, false},
		{"another audience", map[string]any{"aud": "other"}, true, false},
		{"audiences without meshi", map[string]any{"aud": []string{"other", "third"}}, true, false},
		{"an empty audience list", map[string]any{"aud": []string{}}, true, false},
		{"JSON with another issuer", map[string]any{"iss": "https://evil.example", "aud": "other"}, false, true},
	} {
		m.update(func(m *mini) {
			m.userinfo = map[string]any{"groups": []string{"meshi-users"}}
			maps.Copy(m.userinfo, tc.claims)
			m.userinfoJWT = tc.jwt
		})
		id, err := m.exchange(t, p)
		if tc.ok {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			} else if !slices.Equal(id.Groups, []string{"meshi-users"}) {
				t.Errorf("%s: groups %q, want userinfo's", tc.name, id.Groups)
			}
			continue
		}
		var e *idp.Error
		if !errors.As(err, &e) || e.Code != authz.SignInInvalidToken || e.Check != "userinfo" {
			t.Errorf("%s: %v, want invalid_token at the userinfo check", tc.name, err)
		}
		if id == nil || id.Passed() {
			t.Errorf("%s: the failed check is not recorded", tc.name)
		}
	}
}

func TestUserinfoAnswers(t *testing.T) {
	m := newMini(t, nil)
	p := m.build(t, m.provider())
	m.update(func(m *mini) { m.userinfo = map[string]any{"sub": 42} })
	if _, err := m.exchange(t, p); idp.Code(err) != authz.SignInInvalidToken {
		t.Errorf("a numeric sub of another value: %v", err)
	}
	m.update(func(m *mini) { m.userinfo = map[string]any{"sub": nil} })
	if _, err := m.exchange(t, p); idp.Code(err) != authz.SignInInvalidToken {
		t.Errorf("a userinfo without sub: %v", err)
	}
	m.update(func(m *mini) { m.userinfo = map[string]any{"groups": "single-group"} })
	id, err := m.exchange(t, p)
	if err != nil || !slices.Equal(id.Groups, []string{"single-group"}) {
		t.Errorf("a group as a string: %v, %q", err, id.Groups)
	}

	// The groups come from userinfo: none there means none, even when
	// the ID token has some.
	m.update(func(m *mini) {
		m.userinfo = map[string]any{}
		m.idClaims["groups"] = []string{"from-the-id-token"}
	})
	id, err = m.exchange(t, p)
	if err != nil || len(id.Groups) != 0 {
		t.Errorf("groups of the ID token used: %v, %q", err, id.Groups)
	}

	// A discovery document without userinfo, and groups from userinfo.
	m2 := newMini(t, func(d map[string]any) { delete(d, "userinfo_endpoint") })
	p2 := m2.build(t, m2.provider())
	if _, err := m2.exchange(t, p2); idp.Code(err) != authz.SignInProviderError {
		t.Errorf("groups from a userinfo the provider lacks: %v", err)
	}
}

func TestEntraSubjectNeedsTenantAndObject(t *testing.T) {
	m := newMini(t, nil)
	rp := m.provider()
	rp.Preset, rp.Subject, rp.TenantID = config.PresetEntra, config.SubjectEntra, "7f3c2a1e-5b4d-4e6f-8a9b-0c1d2e3f4a5b"
	rp.GroupsFromUserinfo, rp.GroupsClaim = false, "groups"
	p := m.build(t, rp)
	m.update(func(m *mini) { m.idClaims["tid"] = rp.TenantID })
	_, err := m.exchange(t, p)
	if idp.Code(err) != authz.SignInInvalidToken || err.(*idp.Error).Check != "subject" {
		t.Errorf("no oid: %v", err)
	}
	m.update(func(m *mini) { m.idClaims["oid"] = "0b1c2d3e-4f5a-4b6c-8d7e-9f0a1b2c3d4e" })
	id, err := m.exchange(t, p)
	if err != nil || id.Subject != rp.TenantID+"/0b1c2d3e-4f5a-4b6c-8d7e-9f0a1b2c3d4e" {
		t.Errorf("subject %q, error %v", id.Subject, err)
	}
}

func TestClaims(t *testing.T) {
	c, err := parseClaims([]byte(`{"s":"x","n":12345678901234,"b":true,"bs":"true","bf":"no","l":["a",1,"b"],
		"one":"g","t":1700000000.5,"neg":-1,"big":1e12,"o":{"groups":"src1"},"null":null,"num_list":[1,2]}`))
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := c.str("s"); !ok || s != "x" {
		t.Error("str of a string")
	}
	if s, ok := c.str("n"); !ok || s != "12345678901234" {
		t.Errorf("str of a number: %q", s)
	}
	if _, ok := c.str("l"); ok {
		t.Error("str of a list")
	}
	if !c.boolean("b") || !c.boolean("bs") || c.boolean("bf") || c.boolean("missing") || c.boolean("s") {
		t.Error("boolean")
	}
	if got := c.strs("l"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("strs of a mixed list: %q", got)
	}
	if got := c.strs("one"); !slices.Equal(got, []string{"g"}) {
		t.Errorf("strs of a string: %q", got)
	}
	if got := c.strs("num_list"); len(got) != 0 {
		t.Errorf("strs of numbers: %q", got)
	}
	if tm, ok := c.unix("t"); !ok || tm.Unix() != 1700000000 {
		t.Errorf("unix: %v", tm)
	}
	for _, n := range []string{"neg", "big", "s", "missing"} {
		if _, ok := c.unix(n); ok {
			t.Errorf("unix(%s) accepted", n)
		}
	}
	if o, ok := c.object("o"); !ok || !o.has("groups") {
		t.Error("object")
	}
	if _, ok := c.object("s"); ok {
		t.Error("object of a string")
	}
	if c.has("null") || !c.has("s") || c.has("missing") {
		t.Error("has")
	}
	if got := c.first([]string{"missing", "null", "s"}); got != "x" {
		t.Errorf("first: %q", got)
	}
	if _, err := parseClaims([]byte(`[1]`)); err == nil {
		t.Error("a list parsed as claims")
	}
	if c, err := parseClaims([]byte(`null`)); err != nil || c == nil {
		t.Error("null claims")
	}
}
