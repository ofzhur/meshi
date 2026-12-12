// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package oidc is the identity provider of the OpenID Connect presets of
// auth.yaml: google, entra, gitlab, okta, keycloak and oidc (Dex, Auth0,
// Authentik, Zitadel, AD FS). It reads the provider's discovery document
// when it is built, sends the browser to the authorization endpoint with
// state, nonce and PKCE S256, redeems the code with x/oauth2, verifies
// the ID token with coreos/go-oidc (signature, issuer, audience, expiry,
// nbf with 5 minutes of skew) and then checks what go-oidc does not: the
// nonce, azp, iat, auth_time with maxAuthAge, amr and acr, each preset's
// own claims (Google's hd and email_verified, Entra's tid and the group
// overage), userinfo's sub, and the restrictions.
package oidc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-logr/logr"
	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

// MaxClockSkew is how far in the future an ID token's iat may be.
const MaxClockSkew = 5 * time.Minute

// Provider is a provider of an OpenID Connect preset, built from its
// discovery document. It is safe for concurrent use.
type Provider struct {
	p      config.ResolvedProvider
	secret func() string
	client *http.Client
	now    func() time.Time
	log    logr.Logger

	endpoint     oauth2.Endpoint
	userinfo     string
	endSession   string
	issParameter bool
	keys         *gooidc.RemoteKeySet
	verifier     *gooidc.IDTokenVerifier
}

var _ idp.Provider = (*Provider)(nil)

// Build builds the provider of opts.Provider: it reads the discovery
// document at the issuer, checks it (the issuer exactly, https endpoints
// for an https issuer, S256 when it lists code challenge methods, a
// signing algorithm meshi accepts, a client authentication it supports)
// and reads the keys once. The error says why the provider is not ready.
func Build(ctx context.Context, opts idp.BuildOptions) (idp.Provider, error) {
	if opts.Provider == nil {
		return nil, errors.New("no provider to build")
	}
	p := &Provider{p: *opts.Provider, secret: opts.ClientSecret, client: opts.HTTPClient, now: opts.Now, log: opts.Log}
	if p.p.Preset == config.PresetGitHub {
		return nil, fmt.Errorf("the provider %s is a GitHub OAuth App, not OpenID Connect", p.p.ID)
	}
	if p.p.Issuer == "" {
		return nil, fmt.Errorf("the provider %s has no issuer", p.p.ID)
	}
	if p.secret == nil {
		p.secret = func() string { return "" }
	}
	if p.client == nil {
		c, err := idp.NewHTTPClient(p.p.CAFile)
		if err != nil {
			return nil, err
		}
		p.client = c
	}
	if p.now == nil {
		p.now = time.Now
	}
	d, err := discover(ctx, p.client, p.p.Issuer)
	if err != nil {
		return nil, err
	}
	algs, err := d.algorithms()
	if err != nil {
		return nil, err
	}
	style, err := d.authStyle()
	if err != nil {
		return nil, err
	}
	if err := checkKeys(ctx, p.client, d.JWKSURI); err != nil {
		return nil, err
	}
	p.endpoint = oauth2.Endpoint{AuthURL: d.AuthorizationEndpoint, TokenURL: d.TokenEndpoint, AuthStyle: style}
	p.userinfo = d.UserinfoEndpoint
	p.endSession = d.EndSessionEndpoint
	p.issParameter = d.ISSParameterSupported
	// The key set's context only carries the HTTP client: go-oidc uses it
	// for every later fetch of the keys, without its cancellation.
	p.keys = gooidc.NewRemoteKeySet(gooidc.ClientContext(context.Background(), p.client), d.JWKSURI)
	p.verifier = gooidc.NewVerifier(p.p.Issuer, p.keys, &gooidc.Config{
		ClientID:             p.p.ClientID,
		SupportedSigningAlgs: algs,
		Now:                  p.now,
	})
	return p, nil
}

// ID implements idp.Provider.
func (p *Provider) ID() string { return p.p.ID }

// oauth2Config is the client configuration with the current client
// secret.
func (p *Provider) oauth2Config() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     p.p.ClientID,
		ClientSecret: p.secret(),
		Endpoint:     p.endpoint,
		RedirectURL:  p.p.RedirectURL,
		Scopes:       p.p.Scopes,
	}
}

// AuthCodeURL implements idp.Provider: response_type=code,
// response_mode=query, the scopes, state, nonce and the S256 challenge;
// max_age with maxAuthAge, acr_values with requireACR, hd for Google with
// one domain, and extraAuthParams.
func (p *Provider) AuthCodeURL(state, nonce, verifier string, opts idp.AuthOptions) string {
	var o []oauth2.AuthCodeOption
	for _, kv := range idp.ExtraAuthParams(&p.p, opts) {
		o = append(o, oauth2.SetAuthURLParam(kv[0], kv[1]))
	}
	o = append(o,
		gooidc.Nonce(nonce),
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("response_mode", "query"),
	)
	if p.p.MaxAuthAge > 0 {
		secs := int64((p.p.MaxAuthAge + time.Second - 1) / time.Second)
		o = append(o, oauth2.SetAuthURLParam("max_age", strconv.FormatInt(secs, 10)))
	}
	if len(p.p.RequireACR) > 0 {
		o = append(o, oauth2.SetAuthURLParam("acr_values", strings.Join(p.p.RequireACR, " ")))
	}
	if p.p.Preset == config.PresetGoogle && len(p.p.Domains) == 1 {
		o = append(o, oauth2.SetAuthURLParam("hd", p.p.Domains[0]))
	}
	return p.oauth2Config().AuthCodeURL(state, o...)
}

// CheckResponseIssuer implements idp.Provider (RFC 9207).
func (p *Provider) CheckResponseIssuer(params url.Values) error {
	iss, has := params["iss"]
	switch {
	case has && (len(iss) != 1 || iss[0] != p.p.Issuer):
		got := ""
		if len(iss) > 0 {
			got = idp.Clip(idp.Printable(iss[0]), idp.MaxErrorDetail)
		}
		return &idp.Error{Code: authz.SignInStateMismatch, Check: "iss",
			Message: fmt.Sprintf("the answer's iss %q is not the provider's issuer %q: it may come from another provider (mix-up)", got, p.p.Issuer)}
	case !has && p.issParameter:
		return &idp.Error{Code: authz.SignInStateMismatch, Check: "iss",
			Message: "the provider sends iss with its answers (RFC 9207), and this answer has none"}
	}
	return nil
}

// EndSessionURL implements idp.Provider.
func (p *Provider) EndSessionURL(postLogoutRedirectURI string) string {
	if p.p.Logout != config.LogoutProvider || p.endSession == "" {
		return ""
	}
	u, err := url.Parse(p.endSession)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("client_id", p.p.ClientID)
	if postLogoutRedirectURI != "" {
		q.Set("post_logout_redirect_uri", postLogoutRedirectURI)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// signingAlgorithms are the ID token algorithms meshi accepts: the
// asymmetric ones go-oidc verifies. HS256 and none never.
var signingAlgorithms = []string{
	gooidc.RS256, gooidc.RS384, gooidc.RS512,
	gooidc.ES256, gooidc.ES384, gooidc.ES512,
	gooidc.PS256, gooidc.PS384, gooidc.PS512,
	gooidc.EdDSA,
}

// algorithms are the signing algorithms of the discovery document that
// meshi accepts; RS256 (OpenID Connect's default) when it lists none.
func (d *discovery) algorithms() ([]string, error) {
	if len(d.SigningAlgs) == 0 {
		return []string{gooidc.RS256}, nil
	}
	var out []string
	for _, a := range d.SigningAlgs {
		if slices.Contains(signingAlgorithms, a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the provider signs ID tokens with %s, none of which meshi accepts (%s)",
			idp.Clip(strings.Join(d.SigningAlgs, ", "), idp.MaxErrorDetail), strings.Join(signingAlgorithms, ", "))
	}
	return out, nil
}

// authStyle is how meshi authenticates at the token endpoint:
// client_secret_basic, or client_secret_post when the provider lists only
// that.
func (d *discovery) authStyle() (oauth2.AuthStyle, error) {
	m := d.TokenAuthMethods
	switch {
	case len(m) == 0 || slices.Contains(m, "client_secret_basic"):
		return oauth2.AuthStyleInHeader, nil
	case slices.Contains(m, "client_secret_post"):
		return oauth2.AuthStyleInParams, nil
	}
	return 0, fmt.Errorf("the token endpoint takes neither client_secret_basic nor client_secret_post (it lists %s)",
		idp.Clip(strings.Join(m, ", "), idp.MaxErrorDetail))
}
