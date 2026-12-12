// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package oidctest is a fake OpenID Connect provider for meshi's tests,
// envtest suites, dev server and end-to-end tests. It serves discovery,
// the JWKS (keys rotate on demand), the authorization endpoint, the token
// endpoint, userinfo and end_session over HTTP or HTTPS, as a provider
// does: the authorization code flow with PKCE S256, client_secret_basic
// and client_secret_post, nonce, state and the RFC 9207 iss parameter.
//
// The authorization endpoint either approves at once as a configured
// identity (AutoApprove, for Go tests with a cookie jar) or shows a page
// with a button per identity (the dev server and Playwright). Authorize
// presses such a button from Go.
//
// Presets imitate the providers meshi supports: Google (hd, azp),
// Microsoft Entra ID (tid, oid, group object IDs, the group overage
// marker), Keycloak (full group paths), Okta (groups with the groups
// scope), GitLab (groups in userinfo) and Auth0 (an issuer with a slash).
// People gives the identities of the dev server.
//
// Faults make the fake misbehave in each way meshi must refuse: another
// issuer or audience, an expired token, nbf or iat in the future, another
// nonce or azp, alg none, HS256 keyed with the public key, an unpublished
// key, missing or wrong claims, userinfo for another subject, an iss
// parameter of another provider, discovery without S256, and failing or
// slow endpoints.
//
// Codes and access tokens start with Options.TokenPrefix, and
// IssuedSecrets lists every code, access token and ID token, so that a
// test can search logs for them. The fake itself logs nothing.
package oidctest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// Defaults of Options.
const (
	// DefaultClientID is the client ID when Options.ClientID is empty.
	DefaultClientID = "meshi"
	// DefaultClientSecret is the client secret when Options.ClientSecret
	// is empty.
	DefaultClientSecret = "oidctest-client-secret"
	// DefaultTokenPrefix starts codes and access tokens when
	// Options.TokenPrefix is empty.
	DefaultTokenPrefix = "oidctest-"
	// CodeLifetime is how long an authorization code may be redeemed.
	CodeLifetime = 10 * time.Minute
	// TokenLifetime is the lifetime of ID and access tokens.
	TokenLifetime = time.Hour
	// EntraOverageLimit is the number of groups above which the Entra
	// preset sends the overage marker in place of groups.
	EntraOverageLimit = 200
)

// Endpoint names an endpoint of the fake, for Hits and the Fail and Delay
// faults.
type Endpoint string

// The endpoints.
const (
	EndpointDiscovery  Endpoint = "discovery"
	EndpointKeys       Endpoint = "keys"
	EndpointAuthorize  Endpoint = "authorize"
	EndpointToken      Endpoint = "token"
	EndpointUserinfo   Endpoint = "userinfo"
	EndpointEndSession Endpoint = "end_session"
)

// Options configure a fake provider.
type Options struct {
	// Preset is the provider imitated; default Generic.
	Preset Preset
	// Name is the provider's name on the picker page; default after the
	// preset ("Google (fake)").
	Name string

	// Addr is the address to listen on; default 127.0.0.1:0 (a free port).
	Addr string
	// Host is the host name in the fake's URLs; default Addr's host. The
	// dev server listens on 127.0.0.1 and names localhost, so that the
	// redirects between meshi (on 127.0.0.1) and the fake cross sites as
	// with a real provider.
	Host string
	// TLS serves HTTPS with a self-signed certificate for Host, localhost,
	// 127.0.0.1 and ::1 (CertificatePEM is the CA bundle to trust).
	TLS bool

	// IssuerPath is the issuer's path below the URL; default the preset's:
	// "" (Generic, Google, GitLab, Okta's organization server), "/"
	// (Auth0), "/<TenantID>/v2.0" (Entra), "/realms/<Realm>" (Keycloak),
	// "/oauth2/default" (Okta). The endpoints follow it, except Google's
	// and Entra's userinfo.
	IssuerPath string
	// TenantID is the Entra preset's tenant; default DefaultTenantID.
	TenantID string
	// OktaOrgServer plays Okta's organization authorization server, not
	// a custom one: the issuer at the root and the endpoints below
	// /oauth2/v1 (auth.yaml's authorizationServer: "").
	OktaOrgServer bool
	// Realm is the Keycloak preset's realm; default DefaultRealm.
	Realm string

	// ClientID and ClientSecret are the one client the fake knows;
	// default DefaultClientID and DefaultClientSecret.
	ClientID     string
	ClientSecret string
	// RedirectURIs are the client's registered redirect URIs, matched
	// exactly; empty: any absolute URI.
	RedirectURIs []string
	// PostLogoutRedirectURIs are the registered post_logout_redirect_uri
	// values; empty: any absolute URI.
	PostLogoutRedirectURIs []string
	// PKCEOptional accepts an authorization request without
	// code_challenge. By default the fake refuses one, so that tests see
	// the client send PKCE.
	PKCEOptional bool
	// ISSParameter says authorization_response_iss_parameter_supported in
	// discovery and sends iss with the code (RFC 9207), as Keycloak does.
	ISSParameter bool
	// UserinfoOnly are claims userinfo sends and the ID token leaves out
	// ("groups", or "email" and "email_verified"), as some providers do.
	UserinfoOnly []string

	// Identities are the people the fake signs in; default none.
	Identities []Identity
	// AutoApprove approves every authorization request at once as the
	// identity of this name, without the picker page.
	AutoApprove string

	// KeyAlgorithm is RS256 (default) or ES256.
	KeyAlgorithm string
	// OwnKeys gives the fake signing keys no other fake in the process
	// has: for tests in which one provider must not be able to sign for
	// another (an issuer mix-up). By default fakes share keys, which are
	// slow to make under the race detector; their issuers differ.
	OwnKeys bool
	// TokenPrefix starts every code and access token; default
	// DefaultTokenPrefix. A leak test sets a marker it searches for.
	TokenPrefix string
	// Now is the clock; default time.Now.
	Now func() time.Time
	// Faults are the faults the fake starts with.
	Faults Faults
}

// Faults make the fake misbehave. A zero Faults is a correct provider.
// They apply to every request from SetFaults on.
type Faults struct {
	// Fail answers the endpoints with these HTTP statuses (and an OAuth
	// error body) instead of serving them.
	Fail map[Endpoint]int
	// Delay holds the answers of the endpoints this long, or until the
	// request is cancelled.
	Delay map[Endpoint]time.Duration

	// DiscoveryIssuer is the issuer discovery names in place of the
	// fake's.
	DiscoveryIssuer string
	// CodeChallengeMethods replace code_challenge_methods_supported
	// (["S256"]) in discovery, as ["plain"] for a provider without S256.
	CodeChallengeMethods []string
	// OmitCodeChallengeMethods leaves code_challenge_methods_supported
	// out of discovery.
	OmitCodeChallengeMethods bool

	// AuthorizeError redirects back with this error code (access_denied,
	// login_required, ...) in place of a code.
	AuthorizeError string
	// ISS sends this iss with the code (RFC 9207), as from another
	// provider, whether or not ISSParameter is set.
	ISS string
	// OmitISS sends no iss with the code although discovery says it does.
	OmitISS bool

	// TokenError answers the token endpoint with this OAuth error code
	// (invalid_grant, invalid_client, server_error, ...).
	TokenError string
	// OmitIDToken answers the token endpoint without an id_token.
	OmitIDToken bool

	// Issuer is the ID token's iss in place of the fake's issuer.
	Issuer string
	// Audience is the ID token's aud in place of the client ID: one value
	// is a string, more are an array, an empty non-nil list removes aud.
	Audience []string
	// AuthorizedParty is the ID token's azp.
	AuthorizedParty string
	// OmitAuthorizedParty leaves azp out where the preset sends it.
	OmitAuthorizedParty bool
	// Expired sends an ID token that expired a minute ago.
	Expired bool
	// NotBeforeIn sets nbf this far in the future.
	NotBeforeIn time.Duration
	// IssuedAtIn sets iat this far in the future.
	IssuedAtIn time.Duration
	// Nonce is the ID token's nonce in place of the request's.
	Nonce string
	// OmitNonce leaves the nonce out.
	OmitNonce bool
	// OmitAuthTime leaves auth_time out.
	OmitAuthTime bool
	// Algorithm signs the ID token as AlgNone or AlgHS256PublicKey.
	Algorithm string
	// UnpublishedKey signs the ID token with a key the JWKS never lists.
	UnpublishedKey bool
	// Claims are set in the ID token last; a nil value removes a claim.
	Claims map[string]any

	// UserinfoSubject is userinfo's sub in place of the identity's.
	UserinfoSubject string
	// UserinfoClaims are set in userinfo last; a nil value removes a
	// claim.
	UserinfoClaims map[string]any
}

// clone copies the faults' maps and slices.
func (f Faults) clone() Faults {
	f.Fail = maps.Clone(f.Fail)
	f.Delay = maps.Clone(f.Delay)
	f.CodeChallengeMethods = slices.Clone(f.CodeChallengeMethods)
	f.Audience = slices.Clone(f.Audience)
	f.Claims = maps.Clone(f.Claims)
	f.UserinfoClaims = maps.Clone(f.UserinfoClaims)
	return f
}

// paths are the endpoints' paths below the server's URL.
type paths struct {
	issuer, discovery, authorize, token, userinfo, keys, endSession string
}

// pathsFor lays out the endpoints as the preset's provider does.
func pathsFor(o Options) paths {
	base := strings.TrimSuffix(o.IssuerPath, "/")
	ps := paths{issuer: o.IssuerPath, discovery: base + "/.well-known/openid-configuration"}
	tenant := o.TenantID
	if o.Preset == Okta && o.OktaOrgServer {
		base += "/oauth2"
	}
	switch o.Preset {
	case Google:
		ps.authorize, ps.token, ps.userinfo, ps.keys = base+"/o/oauth2/v2/auth", base+"/token", "/v1/userinfo", base+"/oauth2/v3/certs"
	case Entra:
		t := "/" + tenant
		ps.authorize, ps.token, ps.userinfo, ps.keys, ps.endSession = t+"/oauth2/v2.0/authorize", t+"/oauth2/v2.0/token", "/oidc/userinfo", t+"/discovery/v2.0/keys", t+"/oauth2/v2.0/logout"
	case Keycloak:
		oc := base + "/protocol/openid-connect"
		ps.authorize, ps.token, ps.userinfo, ps.keys, ps.endSession = oc+"/auth", oc+"/token", oc+"/userinfo", oc+"/certs", oc+"/logout"
	case Okta:
		ps.authorize, ps.token, ps.userinfo, ps.keys, ps.endSession = base+"/v1/authorize", base+"/v1/token", base+"/v1/userinfo", base+"/v1/keys", base+"/v1/logout"
	case GitLab:
		ps.authorize, ps.token, ps.userinfo, ps.keys = base+"/oauth/authorize", base+"/oauth/token", base+"/oauth/userinfo", base+"/oauth/discovery/keys"
	case Auth0:
		ps.authorize, ps.token, ps.userinfo, ps.keys, ps.endSession = base+"/authorize", base+"/oauth/token", base+"/userinfo", base+"/.well-known/jwks.json", base+"/oidc/logout"
	default:
		ps.authorize, ps.token, ps.userinfo, ps.keys, ps.endSession = base+"/authorize", base+"/token", base+"/userinfo", base+"/keys", base+"/logout"
	}
	return ps
}

// presetNames are the picker page's titles.
var presetNames = map[Preset]string{
	Generic:  "OpenID Connect provider (fake)",
	Google:   "Google (fake)",
	Entra:    "Microsoft Entra ID (fake)",
	Keycloak: "Keycloak (fake)",
	Okta:     "Okta (fake)",
	GitLab:   "GitLab (fake)",
	Auth0:    "Auth0 (fake)",
}

// Server is a running fake provider. Its methods are safe for concurrent
// use while it serves.
type Server struct {
	opts    Options
	srv     *httptest.Server
	url     string
	issuer  string
	paths   paths
	certPEM []byte
	now     func() time.Time

	mu          sync.Mutex
	identities  []Identity
	autoApprove string
	faults      Faults
	keys        []*signingKey // published; the last one signs
	rotations   int
	spare       *signingKey // UnpublishedKey's
	pending     map[string]*authRequest
	codes       map[string]*grant
	tokens      map[string]*grant
	hits        map[Endpoint]int
	authReqs    []url.Values
	logouts     []url.Values
	issued      []string
}

// authRequest is a validated authorization request.
type authRequest struct {
	redirectURI string
	state       string
	nonce       string
	scopes      []string
	challenge   string
	created     time.Time
}

// grant is what a code, and then an access token, stands for.
type grant struct {
	authRequest
	identity Identity
	authTime time.Time
	expires  time.Time
}

// NewServer starts a fake provider. Close it when done.
func NewServer(opts Options) (*Server, error) {
	if opts.Preset == "" {
		opts.Preset = Generic
	}
	if !slices.Contains(Presets, opts.Preset) {
		return nil, fmt.Errorf("preset %q is not one of %v", opts.Preset, Presets)
	}
	if opts.Name == "" {
		opts.Name = presetNames[opts.Preset]
	}
	if opts.TenantID == "" {
		opts.TenantID = DefaultTenantID
	}
	if opts.Realm == "" {
		opts.Realm = DefaultRealm
	}
	if opts.ClientID == "" {
		opts.ClientID = DefaultClientID
	}
	if opts.ClientSecret == "" {
		opts.ClientSecret = DefaultClientSecret
	}
	if opts.KeyAlgorithm == "" {
		opts.KeyAlgorithm = RS256
	}
	if opts.TokenPrefix == "" {
		opts.TokenPrefix = DefaultTokenPrefix
	}
	if opts.IssuerPath == "" {
		switch opts.Preset {
		case Auth0:
			opts.IssuerPath = "/"
		case Entra:
			opts.IssuerPath = "/" + opts.TenantID + "/v2.0"
		case Keycloak:
			opts.IssuerPath = "/realms/" + opts.Realm
		case Okta:
			if !opts.OktaOrgServer {
				opts.IssuerPath = "/oauth2/default"
			}
		}
	}
	if opts.IssuerPath != "" && !strings.HasPrefix(opts.IssuerPath, "/") {
		return nil, fmt.Errorf("issuer path %q does not start with /", opts.IssuerPath)
	}
	opts.RedirectURIs = slices.Clone(opts.RedirectURIs)
	opts.PostLogoutRedirectURIs = slices.Clone(opts.PostLogoutRedirectURIs)
	opts.UserinfoOnly = slices.Clone(opts.UserinfoOnly)
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	key, err := keyFor(opts, 0)
	if err != nil {
		return nil, err
	}
	s := &Server{
		opts:        opts,
		now:         now,
		paths:       pathsFor(opts),
		autoApprove: opts.AutoApprove,
		faults:      opts.Faults.clone(),
		keys:        []*signingKey{key},
		pending:     map[string]*authRequest{},
		codes:       map[string]*grant{},
		tokens:      map[string]*grant{},
		hits:        map[Endpoint]int{},
	}
	for _, id := range opts.Identities {
		s.setIdentity(id)
	}
	var start func()
	s.srv, s.url, s.certPEM, start, err = listener(s.routes(), opts.Addr, opts.Host, opts.TLS)
	if err != nil {
		return nil, err
	}
	s.issuer = s.url + s.paths.issuer
	start()
	return s, nil
}

// Start starts a fake provider for a test and closes it when the test
// ends; it fails the test if the provider does not start.
func Start(tb TB, opts Options) *Server {
	tb.Helper()
	s, err := NewServer(opts)
	if err != nil {
		tb.Fatalf("starting the fake OIDC provider: %v", err)
		return nil
	}
	tb.Cleanup(s.Close)
	return s
}

// Close stops the fake and waits for its requests to end.
func (s *Server) Close() { s.srv.Close() }

// URL is the fake's base URL, without a trailing slash.
func (s *Server) URL() string { return s.url }

// Issuer is the fake's issuer, exactly as its ID tokens and discovery
// name it.
func (s *Server) Issuer() string { return s.issuer }

// ClientID is the client ID the fake knows.
func (s *Server) ClientID() string { return s.opts.ClientID }

// ClientSecret is the client's secret.
func (s *Server) ClientSecret() string { return s.opts.ClientSecret }

// TenantID is the Entra preset's tenant.
func (s *Server) TenantID() string { return s.opts.TenantID }

// Endpoint is the fake's authorization and token endpoint, for clients
// that skip discovery.
func (s *Server) Endpoint() oauth2.Endpoint {
	return oauth2.Endpoint{AuthURL: s.url + s.paths.authorize, TokenURL: s.url + s.paths.token}
}

// EndSessionURL is the end_session_endpoint; empty for presets without
// one (Google, GitLab).
func (s *Server) EndSessionURL() string {
	if s.paths.endSession == "" {
		return ""
	}
	return s.url + s.paths.endSession
}

// CertificatePEM is the PEM of the fake's certificate, its own CA, with
// TLS; nil without.
func (s *Server) CertificatePEM() []byte { return slices.Clone(s.certPEM) }

// Client is an HTTP client that trusts the fake's certificate.
func (s *Server) Client() *http.Client { return s.srv.Client() }

// SetFaults replaces the faults.
func (s *Server) SetFaults(f Faults) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = f.clone()
}

// Faults returns the current faults.
func (s *Server) Faults() Faults {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.faults.clone()
}

// SetAutoApprove approves every following authorization request at once
// as the identity of this name; "" shows the picker page again.
func (s *Server) SetAutoApprove(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.autoApprove = name
}

// SetIdentity adds an identity, or replaces the one of the same name.
func (s *Server) SetIdentity(id Identity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setIdentity(id)
}

// setIdentity is SetIdentity with mu held (or before serving).
func (s *Server) setIdentity(id Identity) {
	id = id.clone()
	if id.Subject == "" {
		id.Subject = subjectFor(s.opts.Preset, id.Name)
	}
	for i := range s.identities {
		if s.identities[i].Name == id.Name {
			s.identities[i] = id
			return
		}
	}
	s.identities = append(s.identities, id)
}

// RemoveIdentity removes the identity of this name.
func (s *Server) RemoveIdentity(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.identities = slices.DeleteFunc(s.identities, func(id Identity) bool { return id.Name == name })
}

// Identity returns the identity of this name, with its subject filled in.
func (s *Server) Identity(name string) (Identity, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.identity(name)
	return id.clone(), ok
}

// identity finds an identity; the caller holds mu.
func (s *Server) identity(name string) (Identity, bool) {
	for _, id := range s.identities {
		if id.Name == name {
			return id, true
		}
	}
	return Identity{}, false
}

// RotateKey makes a new key the signing key and returns its ID. The JWKS
// lists it at once, and the old keys until RetireKeys: a client that
// cached the old JWKS meets an unknown key ID and must fetch it again.
func (s *Server) RotateKey() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, err := keyFor(s.opts, s.rotations+1)
	if err != nil {
		return "", err
	}
	s.rotations++
	s.keys = append(s.keys, k)
	return k.kid, nil
}

// RetireKeys removes every key but the signing key from the JWKS.
func (s *Server) RetireKeys() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = s.keys[len(s.keys)-1:]
}

// KeyIDs are the IDs of the keys the JWKS lists, the signing key last.
func (s *Server) KeyIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, len(s.keys))
	for i, k := range s.keys {
		ids[i] = k.kid
	}
	return ids
}

// Hits is how many requests an endpoint got, including failed ones.
func (s *Server) Hits(ep Endpoint) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[ep]
}

// AuthorizationRequests are the query parameters of every authorization
// request the endpoint got (the picker's form posts not included).
func (s *Server) AuthorizationRequests() []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]url.Values, len(s.authReqs))
	for i, v := range s.authReqs {
		out[i] = cloneValues(v)
	}
	return out
}

// Logouts are the parameters of every end_session request.
func (s *Server) Logouts() []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]url.Values, len(s.logouts))
	for i, v := range s.logouts {
		out[i] = cloneValues(v)
	}
	return out
}

// IssuedSecrets are every code, access token and ID token the fake has
// issued, for a test that searches logs and answers for them.
func (s *Server) IssuedSecrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.issued)
}

// Authorize does what a person does in a browser: it opens authURL (the
// fake's authorization endpoint with the client's parameters), presses
// the button of the identity name on the picker page, and returns the
// URL the fake redirects to: the client's redirect URI with code and state,
// or with an error. With AutoApprove set, the fake redirects at once and
// name is not used.
func (s *Server) Authorize(ctx context.Context, authURL, name string) (*url.URL, error) {
	if !strings.HasPrefix(authURL, s.url+s.paths.authorize+"?") {
		return nil, errors.New("the URL is not this provider's authorization endpoint")
	}
	return pick(ctx, noRedirects(s.Client()), authURL, name)
}

// IDToken mints an ID token for the identity name with nonce, as the token
// endpoint would after a sign-in with the preset's scopes, with the
// current faults; for tests of a verifier without the flow.
func (s *Server) IDToken(name, nonce string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.identity(name)
	if !ok {
		return "", fmt.Errorf("no identity %q", name)
	}
	now := s.now()
	g := &grant{
		authRequest: authRequest{nonce: nonce, scopes: s.defaultScopes(), created: now},
		identity:    id.clone(),
		authTime:    now.Add(-id.AuthAge),
	}
	tok, err := s.mintIDToken(g, "", s.faults)
	if err != nil {
		return "", err
	}
	s.issued = append(s.issued, tok)
	return tok, nil
}

// defaultScopes are the scopes meshi asks the preset's provider for.
func (s *Server) defaultScopes() []string {
	sc := []string{"openid", "profile", "email"}
	if s.opts.Preset == Okta {
		sc = append(sc, "groups")
	}
	return sc
}
