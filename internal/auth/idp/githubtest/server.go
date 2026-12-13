// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package githubtest is a fake GitHub for meshi's tests, envtest suites,
// dev server and end-to-end tests: the OAuth App web flow
// (/login/oauth/authorize with PKCE S256, /login/oauth/access_token) and
// the REST API calls meshi makes with the token: GET /user,
// GET /user/emails, GET /user/memberships/orgs/{org}, GET /user/teams
// (paginated, with Link headers) and DELETE /applications/{client_id}/token.
// Answers have GitHub's shapes, headers (X-OAuth-Scopes, X-RateLimit-*)
// and quirks: the token endpoint answers errors with 200, scopes decide
// what a token may read, organization logins match without case.
//
// The REST API is where GitHub Enterprise Server has it (<url>/api/v3,
// LayoutServer, the default) or on a host of its own as on github.com and
// GHE.com (LayoutCloud).
//
// The authorization endpoint either approves at once as a configured
// account (AutoApprove) or shows a page with a button per account, the
// same picker as oidctest's. Authorize presses such a button from Go.
//
// Organizations can have OAuth App access restrictions (403 with
// GitHub's message) or enforce SAML single sign-on (403 with
// X-GitHub-SSO); faults add rate limits, failing or slow endpoints,
// token endpoint errors, a GitHub Enterprise Server without PKCE and a
// failing token revocation.
//
// Codes and access tokens start with Options.TokenPrefix, and
// IssuedSecrets lists them, so that a test can search logs for them. The
// fake itself logs nothing.
package githubtest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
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
	// DefaultClientID is the client ID when Options.ClientID is empty, in
	// the format of an OAuth App's.
	DefaultClientID = "Ov23liGithubtest0001"
	// DefaultClientSecret is the client secret when Options.ClientSecret
	// is empty.
	DefaultClientSecret = "githubtest-client-secret"
	// DefaultTokenPrefix starts codes and access tokens when
	// Options.TokenPrefix is empty: an OAuth App token's prefix.
	DefaultTokenPrefix = "gho_"
	// CodeLifetime is how long an authorization code may be redeemed.
	CodeLifetime = 10 * time.Minute
	// TokenLifetime is how long an access token works: 8 hours, as an
	// expiring user token.
	TokenLifetime = 8 * time.Hour
	// RateLimit is the requests per hour a token may make.
	RateLimit = 5000
	// EnterpriseVersion is the version LayoutServer names in
	// X-GitHub-Enterprise-Version.
	EnterpriseVersion = "3.17.0"
)

// Layout is where the fake serves the REST API.
type Layout string

// The layouts.
const (
	// LayoutServer is GitHub Enterprise Server's: the API at <url>/api/v3
	// on the web host. auth.yaml's github.url alone gives it.
	LayoutServer Layout = "server"
	// LayoutCloud is github.com's and GHE.com's: the API at the root of a
	// host of its own (api.github.com, api.<sub>.ghe.com); auth.yaml
	// names it in github.apiURL.
	LayoutCloud Layout = "cloud"
)

// Endpoint names an endpoint of the fake, for Hits, Requests and the Fail
// and Delay faults.
type Endpoint string

// The endpoints.
const (
	EndpointAuthorize  Endpoint = "authorize"
	EndpointToken      Endpoint = "token"
	EndpointUser       Endpoint = "user"
	EndpointEmails     Endpoint = "emails"
	EndpointMembership Endpoint = "membership"
	EndpointTeams      Endpoint = "teams"
	EndpointRevoke     Endpoint = "revoke"
)

// Rate limits (Faults.RateLimit).
const (
	// RateLimitPrimary answers 403 with X-RateLimit-Remaining: 0 and the
	// reset time, as when a token used its 5000 requests of the hour.
	RateLimitPrimary = "primary"
	// RateLimitSecondary answers 403 with Retry-After: 60, as GitHub's
	// limit on bursts.
	RateLimitSecondary = "secondary"
)

// Options configure a fake GitHub.
type Options struct {
	// Name is the title of the picker page; default "GitHub (fake)".
	Name string
	// Addr is the address to listen on; default 127.0.0.1:0 (a free port).
	Addr string
	// APIAddr is the API host's address with LayoutCloud; default Addr's
	// host on a free port.
	APIAddr string
	// Host is the host name in the fake's URLs; default Addr's host. The
	// dev server listens on 127.0.0.1 and names localhost, so that the
	// redirects between meshi (on 127.0.0.1) and the fake cross sites as
	// with the real GitHub.
	Host string
	// TLS serves HTTPS with a self-signed certificate for Host, localhost,
	// 127.0.0.1 and ::1 (CertificatePEM is the CA bundle to trust).
	TLS bool
	// Layout is where the REST API is; default LayoutServer.
	Layout Layout

	// ClientID and ClientSecret are the one OAuth App the fake knows;
	// default DefaultClientID and DefaultClientSecret.
	ClientID     string
	ClientSecret string
	// RedirectURIs are the app's callback URLs, matched exactly; empty:
	// any absolute URL. A request without redirect_uri goes to the first.
	RedirectURIs []string
	// PKCEOptional accepts an authorization request without
	// code_challenge, as GitHub does. By default the fake refuses one, so
	// that tests see the client send PKCE.
	PKCEOptional bool

	// Users are the accounts; Orgs and Teams the organizations' and
	// teams' settings, where the defaults do not do.
	Users []User
	Orgs  []Org
	Teams []Team
	// AutoApprove approves every authorization request at once as the
	// account of this login, without the picker page.
	AutoApprove string

	// TokenPrefix starts every code and access token; default
	// DefaultTokenPrefix. A leak test sets a marker it searches for.
	TokenPrefix string
	// Now is the clock; default time.Now.
	Now func() time.Time
	// Faults are the faults the fake starts with.
	Faults Faults
}

// Faults make the fake misbehave. A zero Faults is GitHub on a good day.
// They apply to every request from SetFaults on.
type Faults struct {
	// Fail answers the endpoints with these HTTP statuses (and GitHub's
	// error body) instead of serving them.
	Fail map[Endpoint]int
	// Delay holds the answers of the endpoints this long, or until the
	// request is cancelled.
	Delay map[Endpoint]time.Duration
	// AuthorizeError redirects back with this error code (access_denied)
	// in place of a code.
	AuthorizeError string
	// TokenError answers the token endpoint with this error code
	// (bad_verification_code, incorrect_client_credentials,
	// redirect_uri_mismatch, unverified_user_email), with status 200 as
	// GitHub does.
	TokenError string
	// IgnorePKCE plays a GitHub Enterprise Server without PKCE: the
	// authorization endpoint ignores code_challenge and the token endpoint
	// code_verifier.
	IgnorePKCE bool
	// RateLimit answers every REST API request as over RateLimitPrimary
	// or RateLimitSecondary.
	RateLimit string
	// RevokeStatus answers token revocation with this status and keeps
	// the token working.
	RevokeStatus int
}

// clone copies the faults' maps.
func (f Faults) clone() Faults {
	f.Fail = maps.Clone(f.Fail)
	f.Delay = maps.Clone(f.Delay)
	return f
}

// Server is a running fake GitHub. Its methods are safe for concurrent
// use while it serves.
type Server struct {
	opts    Options
	web     *httptest.Server
	api     *httptest.Server // LayoutCloud's API host; nil with LayoutServer
	url     string
	apiURL  string
	certPEM []byte
	now     func() time.Time

	mu          sync.Mutex
	users       []User
	orgs        []Org
	teams       []Team
	autoApprove string
	faults      Faults
	pending     map[string]*authRequest
	codes       map[string]*grant
	tokens      map[string]*grant
	hits        map[Endpoint]int
	requests    map[Endpoint][]url.Values
	authReqs    []url.Values
	issued      []string
	requestID   int
}

// authRequest is a validated authorization request.
type authRequest struct {
	redirectURI string
	state       string
	scopes      []string
	challenge   string
	created     time.Time
}

// grant is what a code, and then an access token, stands for.
type grant struct {
	authRequest
	login   string
	expires time.Time
	uses    int
	revoked bool
}

// NewServer starts a fake GitHub. Close it when done.
func NewServer(opts Options) (*Server, error) {
	if opts.Name == "" {
		opts.Name = "GitHub (fake)"
	}
	if opts.Layout == "" {
		opts.Layout = LayoutServer
	}
	if opts.Layout != LayoutServer && opts.Layout != LayoutCloud {
		return nil, fmt.Errorf("layout %q is not %q or %q", opts.Layout, LayoutServer, LayoutCloud)
	}
	if opts.ClientID == "" {
		opts.ClientID = DefaultClientID
	}
	if opts.ClientSecret == "" {
		opts.ClientSecret = DefaultClientSecret
	}
	if opts.TokenPrefix == "" {
		opts.TokenPrefix = DefaultTokenPrefix
	}
	opts.RedirectURIs = slices.Clone(opts.RedirectURIs)
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	s := &Server{
		opts:        opts,
		now:         now,
		autoApprove: opts.AutoApprove,
		faults:      opts.Faults.clone(),
		pending:     map[string]*authRequest{},
		codes:       map[string]*grant{},
		tokens:      map[string]*grant{},
		hits:        map[Endpoint]int{},
		requests:    map[Endpoint][]url.Values{},
	}
	for _, o := range opts.Orgs {
		s.setOrg(o)
	}
	for _, t := range opts.Teams {
		s.setTeam(t)
	}
	for _, u := range opts.Users {
		s.setUser(u)
	}

	var cert *tls.Certificate
	if opts.TLS {
		host := opts.Host
		if host == "" {
			host = hostOf(opts.Addr, "127.0.0.1")
		}
		c, pemBytes, err := selfSigned(host)
		if err != nil {
			return nil, err
		}
		cert, s.certPEM = &c, pemBytes
	}
	var starts []func()
	if opts.Layout == LayoutServer {
		mux := http.NewServeMux()
		s.webRoutes(mux)
		s.apiRoutes(mux, "/api/v3")
		srv, base, start, err := listener(mux, opts.Addr, opts.Host, cert)
		if err != nil {
			return nil, err
		}
		s.web, s.url, s.apiURL = srv, base, base+"/api/v3"
		starts = append(starts, start)
	} else {
		webMux, apiMux := http.NewServeMux(), http.NewServeMux()
		s.webRoutes(webMux)
		s.apiRoutes(apiMux, "")
		srv, base, start, err := listener(webMux, opts.Addr, opts.Host, cert)
		if err != nil {
			return nil, err
		}
		apiAddr := opts.APIAddr
		if apiAddr == "" {
			host, _, _ := net.SplitHostPort(srv.Listener.Addr().String())
			apiAddr = net.JoinHostPort(host, "0")
		}
		asrv, abase, astart, err := listener(apiMux, apiAddr, opts.Host, cert)
		if err != nil {
			_ = srv.Listener.Close()
			return nil, err
		}
		s.web, s.api, s.url, s.apiURL = srv, asrv, base, abase
		starts = append(starts, start, astart)
	}
	for _, start := range starts {
		start()
	}
	return s, nil
}

// Start starts a fake GitHub for a test and closes it when the test ends;
// it fails the test if the fake does not start.
func Start(tb TB, opts Options) *Server {
	tb.Helper()
	s, err := NewServer(opts)
	if err != nil {
		tb.Fatalf("starting the fake GitHub: %v", err)
		return nil
	}
	tb.Cleanup(s.Close)
	return s
}

// Close stops the fake and waits for its requests to end.
func (s *Server) Close() {
	s.web.Close()
	if s.api != nil {
		s.api.Close()
	}
}

// URL is the web host's URL (auth.yaml's github.url), without a
// trailing slash.
func (s *Server) URL() string { return s.url }

// APIURL is the REST API's URL (auth.yaml's github.apiURL): <url>/api/v3
// with LayoutServer, the API host's with LayoutCloud.
func (s *Server) APIURL() string { return s.apiURL }

// Endpoint is the OAuth App's authorization and token endpoint.
func (s *Server) Endpoint() oauth2.Endpoint {
	return oauth2.Endpoint{AuthURL: s.url + "/login/oauth/authorize", TokenURL: s.url + "/login/oauth/access_token"}
}

// ClientID is the OAuth App's client ID.
func (s *Server) ClientID() string { return s.opts.ClientID }

// ClientSecret is the OAuth App's client secret.
func (s *Server) ClientSecret() string { return s.opts.ClientSecret }

// CertificatePEM is the PEM of the fake's certificate, its own CA, with
// TLS; nil without.
func (s *Server) CertificatePEM() []byte { return slices.Clone(s.certPEM) }

// Client is an HTTP client that trusts the fake's certificate, on both
// hosts.
func (s *Server) Client() *http.Client { return s.web.Client() }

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
// as the account of this login; "" shows the picker page again.
func (s *Server) SetAutoApprove(login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.autoApprove = login
}

// SetUser adds an account, or replaces the one of the same login. Its
// tokens keep working with the new data.
func (s *Server) SetUser(u User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setUser(u)
}

// setUser is SetUser with mu held (or before serving).
func (s *Server) setUser(u User) {
	u = u.clone()
	if u.ID == 0 {
		u.ID = derivedID("user", u.Login)
	}
	for org := range u.Orgs {
		if _, ok := s.org(org); !ok {
			s.setOrg(Org{Login: org})
		}
	}
	for _, t := range u.Teams {
		org, slug, _ := strings.Cut(t, "/")
		if _, ok := s.team(org, slug); !ok {
			s.setTeam(Team{Org: org, Slug: slug})
		}
	}
	for i := range s.users {
		if strings.EqualFold(s.users[i].Login, u.Login) {
			s.users[i] = u
			return
		}
	}
	s.users = append(s.users, u)
}

// User returns the account of this login, with its ID filled in.
func (s *Server) User(login string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.user(login)
	return u.clone(), ok
}

// user finds an account; the caller holds mu.
func (s *Server) user(login string) (User, bool) {
	for _, u := range s.users {
		if strings.EqualFold(u.Login, login) {
			return u, true
		}
	}
	return User{}, false
}

// SetOrg adds an organization's settings, or replaces those of the same
// login.
func (s *Server) SetOrg(o Org) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setOrg(o)
}

// setOrg is SetOrg with mu held (or before serving).
func (s *Server) setOrg(o Org) {
	if o.ID == 0 {
		o.ID = derivedID("org", o.Login)
	}
	for i := range s.orgs {
		if strings.EqualFold(s.orgs[i].Login, o.Login) {
			s.orgs[i] = o
			return
		}
	}
	s.orgs = append(s.orgs, o)
}

// org finds an organization without case; the caller holds mu.
func (s *Server) org(login string) (Org, bool) {
	for _, o := range s.orgs {
		if strings.EqualFold(o.Login, login) {
			return o, true
		}
	}
	return Org{}, false
}

// setTeam adds a team's settings, or replaces those of the same org and
// slug; the caller holds mu (or the fake is not serving yet).
func (s *Server) setTeam(t Team) {
	if t.ID == 0 {
		t.ID = derivedID("team", t.Org+"/"+t.Slug)
	}
	if t.Name == "" {
		t.Name = t.Slug
	}
	if _, ok := s.org(t.Org); !ok {
		s.setOrg(Org{Login: t.Org})
	}
	for i := range s.teams {
		if strings.EqualFold(s.teams[i].Org, t.Org) && strings.EqualFold(s.teams[i].Slug, t.Slug) {
			s.teams[i] = t
			return
		}
	}
	s.teams = append(s.teams, t)
}

// team finds a team without case; the caller holds mu.
func (s *Server) team(org, slug string) (Team, bool) {
	for _, t := range s.teams {
		if strings.EqualFold(t.Org, org) && strings.EqualFold(t.Slug, slug) {
			return t, true
		}
	}
	return Team{}, false
}

// Hits is how many requests an endpoint got, including failed ones.
func (s *Server) Hits(ep Endpoint) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[ep]
}

// Requests are the query parameters of every request of a REST API
// endpoint, in order (per_page and page of GET /user/teams).
func (s *Server) Requests(ep Endpoint) []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]url.Values, len(s.requests[ep]))
	for i, v := range s.requests[ep] {
		out[i] = cloneValues(v)
	}
	return out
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

// ActiveTokens is the number of access tokens issued and neither revoked
// nor expired: zero after a client that revokes its tokens is done.
func (s *Server) ActiveTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	now := s.now()
	for _, g := range s.tokens {
		if !g.revoked && now.Before(g.expires) {
			n++
		}
	}
	return n
}

// IssuedSecrets are every code and access token the fake has issued, for
// a test that searches logs and answers for them.
func (s *Server) IssuedSecrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.issued)
}

// Authorize does what a person does in a browser: it opens authURL (the
// fake's authorization endpoint with the app's parameters), presses the
// button of the account login on the picker page, and returns the URL the
// fake redirects to: the callback with code and state, or with an error.
// With AutoApprove set, the fake redirects at once and login is not used.
func (s *Server) Authorize(ctx context.Context, authURL, login string) (*url.URL, error) {
	if !strings.HasPrefix(authURL, s.Endpoint().AuthURL+"?") {
		return nil, errors.New("the URL is not this fake's authorization endpoint")
	}
	return pick(ctx, noRedirects(s.Client()), authURL, login)
}

// cloneValues copies url.Values.
func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vs := range v {
		out[k] = slices.Clone(vs)
	}
	return out
}
