// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package idp is meshi's side of the identity providers of auth.yaml:
// the Provider a sign-in goes through, the Identity it returns, the
// restrictions every sign-in passes, and the Registry that builds each
// provider in the background and keeps its client secret current.
//
// meshi is the OAuth client. A sign-in sends the browser to the
// provider's authorization endpoint with state, nonce and PKCE S256
// (AuthCodeURL), checks the iss parameter of the answer (RFC 9207,
// CheckResponseIssuer), redeems the code with the PKCE verifier and checks
// what comes back (Exchange). The OpenID Connect presets are in
// internal/auth/idp/oidc, GitHub's OAuth App in internal/auth/idp/github;
// the fakes the tests use are in oidctest and githubtest.
//
// No provider token is kept: an access token is used during Exchange only
// (GitHub's is revoked afterwards), and no token, code, state, nonce or
// verifier is in an Identity, an Error or a log line.
package idp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/go-logr/logr"
	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// Timeouts of the requests to a provider.
const (
	// TokenTimeout bounds the code exchange at the token endpoint.
	TokenTimeout = 10 * time.Second
	// ExchangeTimeout bounds all of Exchange: the code exchange, userinfo,
	// and GitHub's API calls.
	ExchangeTimeout = 30 * time.Second
	// RequestTimeout bounds every single request of a provider's HTTP
	// client, discovery and the keys included.
	RequestTimeout = 30 * time.Second
	// MaxResponseSize bounds what meshi reads of an answer: discovery,
	// keys, userinfo, GitHub's API.
	MaxResponseSize = 1 << 20
)

// MaxErrorDetail bounds the text of an Error's message and of a check's
// detail that came from a provider: its error description is cut to this
// many characters.
const MaxErrorDetail = 200

// Provider is one identity provider of auth.yaml, built and ready. Its
// methods are safe for concurrent use.
type Provider interface {
	// ID is the provider's ID in auth.yaml.
	ID() string
	// AuthCodeURL is the URL of the provider's authorization endpoint
	// that the browser is sent to: the authorization code flow with
	// state, nonce (OpenID Connect) and the S256 challenge of verifier,
	// the preset's scopes, max_age with maxAuthAge, acr_values with
	// requireACR, Google's hd with one domain, and extraAuthParams.
	AuthCodeURL(state, nonce, verifier string, opts AuthOptions) string
	// CheckResponseIssuer checks the iss parameter of the authorization
	// response (RFC 9207), before anything else of it is used: when it is
	// there it must be the provider's issuer, and when the provider's
	// discovery says it sends one it must be there. The error is an
	// *Error with code state_mismatch: the answer may come from another
	// provider (a mix-up).
	CheckResponseIssuer(params url.Values) error
	// Exchange redeems code with the PKCE verifier and checks what the
	// provider says about the person (design section 5.2). nonce is the
	// nonce of the sign-in, which the ID token must carry.
	//
	// The error is an *Error whose Code is the sign-in error code. The
	// Identity is not nil once the code was redeemed, also with an
	// error: its Checks say which checks passed and which failed, for the
	// test sign-in. Its other fields are set only when the provider's
	// answer itself held (the ID token's signature, issuer, audience,
	// expiry, nonce); a failed restriction, MFA or age check leaves them
	// set.
	Exchange(ctx context.Context, code, verifier, nonce string) (*Identity, error)
	// EndSessionURL is where logout: provider sends the browser after
	// meshi's sign-out (OpenID Connect RP-Initiated Logout), with
	// client_id and post_logout_redirect_uri; "" when the provider has
	// logout: local or no end_session_endpoint.
	EndSessionURL(postLogoutRedirectURI string) string
}

// AuthOptions change one authorization request.
type AuthOptions struct {
	// Prompt is the prompt parameter, in place of one extraAuthParams
	// sets: "login" or "select_account" lets a user-admin's test sign-in
	// sign in as another person.
	Prompt string
}

// BuildOptions are what building a provider needs.
type BuildOptions struct {
	// Provider is the provider of auth.yaml, its preset resolved. The
	// builder keeps a copy.
	Provider *config.ResolvedProvider
	// ClientSecret returns meshi's client secret at the provider, read at
	// every exchange: the Registry swaps it when the Secret changes.
	ClientSecret func() string
	// HTTPClient makes every request to the provider; default
	// NewHTTPClient("").
	HTTPClient *http.Client
	// ReadTeams says, at each GitHub sign-in, whether to read the
	// person's teams when the provider has no teams restriction: true
	// when bindings name teams. nil reads them always.
	ReadTeams func() bool
	// Now is the clock; default time.Now.
	Now func() time.Time
	// Log gets what a sign-in cannot say in its error: a GitHub token
	// that could not be revoked.
	Log logr.Logger
}

// BuildFunc builds a provider: for OpenID Connect presets it reads the
// discovery document and checks it. The error says why the provider is
// not ready, for people; it holds no secret.
type BuildFunc func(ctx context.Context, opts BuildOptions) (Provider, error)

// Error is a refused sign-in at a provider. It holds nothing a log line
// may not: no token, no code, no state, no body of a provider's answer.
type Error struct {
	// Code is the sign-in error code the browser gets
	// (/?signin_error=<code>): one of the authz.SignIn constants.
	Code string
	// Check is the check that failed: "id_token", "nonce", "domains",
	// "organizations", ...
	Check string
	// Message says what happened, for the log, the audit event and the
	// test sign-in page.
	Message string
	// ProviderError is the OAuth error code the provider answered with
	// (invalid_grant, access_denied); "" when it gave none.
	ProviderError string
	// Status is the HTTP status of the provider's answer; 0 when there
	// was none.
	Status int
}

func (e *Error) Error() string {
	s := "identity provider: " + e.Code
	if e.Check != "" {
		s += " (" + e.Check + ")"
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// ErrUnknownProvider is the error of Registry.Provider for an ID that
// auth.yaml does not name.
var ErrUnknownProvider = errors.New("identity provider: no such provider")

// Code returns the sign-in error code of err: an *Error's Code, or
// provider_error for any other error.
func Code(err error) string {
	if err == nil {
		return ""
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Code
	}
	return authz.SignInProviderError
}

// AuthorizationError returns the error of an authorization response that
// carries the error parameter, with code provider_error: the provider's
// error code, and its description cut to MaxErrorDetail characters; nil
// when params carry no error.
func AuthorizationError(params url.Values) *Error {
	code := params.Get("error")
	if code == "" && !params.Has("error") {
		return nil
	}
	e := &Error{
		Code:          authz.SignInProviderError,
		Check:         "authorization",
		ProviderError: Clip(oauthCode(code), 64),
		Message:       "the provider refused the sign-in",
	}
	if e.ProviderError != "" {
		e.Message += " (" + e.ProviderError + ")"
	}
	if d := Printable(params.Get("error_description")); d != "" {
		e.Message += ": " + Clip(d, MaxErrorDetail)
	}
	return e
}

// oauthCode keeps an OAuth error code's characters (RFC 6749: %x20-21,
// %x23-5B, %x5D-7E) and drops the rest.
func oauthCode(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return -1
		}
		return r
	}, s)
}

// Printable replaces control characters and line breaks with spaces and
// trims the result: provider text in a log line or a page.
func Printable(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s))
}

// Clip cuts s to at most n characters, at a character boundary.
func Clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// reservedAuthParams are the parameters meshi sets on an authorization
// request itself: extraAuthParams never replaces them (auth.yaml refuses
// them too).
var reservedAuthParams = []string{
	"response_type", "client_id", "redirect_uri", "scope", "state", "nonce",
	"code_challenge", "code_challenge_method", "response_mode", "max_age",
	"acr_values", "claims", "request", "request_uri", "id_token_hint", "registration",
}

// ExtraAuthParams returns p's extraAuthParams without the parameters
// meshi sets itself (and hd for google), sorted by name, with prompt
// replaced by opts.Prompt when that is set.
func ExtraAuthParams(p *config.ResolvedProvider, opts AuthOptions) [][2]string {
	var out [][2]string
	for k, v := range p.ExtraAuthParams {
		l := strings.ToLower(k)
		if k == "" || slices.Contains(reservedAuthParams, l) || (p.Preset == config.PresetGoogle && l == "hd") {
			continue
		}
		if opts.Prompt != "" && l == "prompt" {
			continue
		}
		out = append(out, [2]string{k, v})
	}
	if opts.Prompt != "" {
		out = append(out, [2]string{"prompt", opts.Prompt})
	}
	slices.SortFunc(out, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	return out
}

// NewHTTPClient returns the HTTP client of a provider: the proxy of
// HTTPS_PROXY and NO_PROXY, TLS 1.2 or later, the system's CAs and the
// PEM bundle in caFile (auth.yaml's caFile) when set, and RequestTimeout.
func NewHTTPClient(caFile string) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyFromEnvironment
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.ResponseHeaderTimeout = RequestTimeout
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return nil, fmt.Errorf("reading the CA bundle %s: %w", caFile, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("the CA bundle %s holds no PEM certificate", caFile)
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	return &http.Client{Transport: tr, Timeout: RequestTimeout}, nil
}

// TokenError is the error of a failed code exchange: the token
// endpoint's status and OAuth error code, never its body (which
// oauth2.RetrieveError's own message holds). A provider that does not
// answer, or answers 5xx, is provider_unavailable; a refusal is
// provider_error.
func TokenError(err error) *Error {
	e := &Error{Code: authz.SignInProviderError, Check: "token"}
	var re *oauth2.RetrieveError
	switch {
	case errors.As(err, &re):
		if re.Response != nil {
			e.Status = re.Response.StatusCode
		}
		e.ProviderError = Clip(oauthCode(re.ErrorCode), 64)
		e.Message = "the token endpoint refused the code"
		if e.Status != 0 {
			e.Message = fmt.Sprintf("the token endpoint answered %d", e.Status)
		}
		if e.ProviderError != "" {
			e.Message += " (" + e.ProviderError + ")"
		}
		if e.Status >= 500 || e.ProviderError == "temporarily_unavailable" {
			e.Code = authz.SignInProviderUnavailable
		}
	case isTransport(err):
		e.Code = authz.SignInProviderUnavailable
		e.Message = TransportError("the token endpoint", err)
	default:
		e.Message = "the token endpoint's answer could not be read"
	}
	return e
}

// isTransport says whether err is a request that got no answer.
func isTransport(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// TransportError is the message of a request to a provider that got no
// answer: what failed, without the URL's query.
func TransportError(what string, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return what + " did not answer in time"
	case errors.Is(err, context.Canceled):
		return what + ": the sign-in was cancelled"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return Clip(what+" did not answer: "+Printable(err.Error()), MaxErrorDetail+len(what))
}
