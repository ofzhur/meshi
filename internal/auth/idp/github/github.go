// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package github is the identity provider of auth.yaml's github preset: a
// GitHub OAuth App on github.com, GitHub Enterprise Server (the API at
// <url>/api/v3) or GHE.com (the API at https://api.<sub>.ghe.com).
//
// GitHub has no ID token. A sign-in redeems the code (with PKCE S256),
// then reads with the access token who the person is (GET /user), their
// email when extraScopes asks for user:email (GET /user/emails, for
// display only), whether they are an active member of an allowed
// organization (GET /user/memberships/orgs/{org}), and their teams
// (GET /user/teams, at most 10 pages of 100) when the teams restriction or
// bindings need them. Then it revokes the token
// (DELETE /applications/{client_id}/token): meshi keeps no GitHub token.
//
// The subject is GitHub's numeric user ID; logins can be renamed. The
// groups are the allowed organizations the person is an active member of,
// and their teams there as "org/team-slug", spelled as GitHub spells
// them; bindings compare them without case.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

// APIVersion is the REST API version meshi asks for
// (X-GitHub-Api-Version).
const APIVersion = "2022-11-28"

// Teams are read a page of TeamsPerPage at a time, at most TeamsPages
// pages.
const (
	TeamsPerPage = 100
	TeamsPages   = 10
)

// RevokeTimeout bounds the revocation of the token after a sign-in.
const RevokeTimeout = 5 * time.Second

// MaxPendingRevocations bounds the revocations that run in the
// background at once, per provider. Past it, a sign-in revokes its token
// before it ends.
const MaxPendingRevocations = 64

// Provider is a GitHub OAuth App. It is safe for concurrent use.
type Provider struct {
	p         config.ResolvedProvider
	secret    func() string
	client    *http.Client
	readTeams func() bool
	now       func() time.Time
	log       logr.Logger
	api       string

	// revoking holds a place for each revocation running in the
	// background; pending counts them for WaitRevocations.
	revoking chan struct{}
	pending  sync.WaitGroup
}

var _ idp.Provider = (*Provider)(nil)

// Build builds the provider of opts.Provider. GitHub has no discovery:
// Build only checks the endpoints of the configuration.
func Build(_ context.Context, opts idp.BuildOptions) (idp.Provider, error) {
	if opts.Provider == nil {
		return nil, errors.New("no provider to build")
	}
	p := &Provider{
		p: *opts.Provider, secret: opts.ClientSecret, client: opts.HTTPClient, readTeams: opts.ReadTeams, now: opts.Now, log: opts.Log,
		revoking: make(chan struct{}, MaxPendingRevocations),
	}
	if p.p.Preset != config.PresetGitHub {
		return nil, fmt.Errorf("the provider %s is not a GitHub OAuth App", p.p.ID)
	}
	for _, ep := range []struct{ name, value string }{
		{"authorization endpoint", p.p.Endpoint.AuthURL},
		{"token endpoint", p.p.Endpoint.TokenURL},
		{"API URL", p.p.APIURL},
	} {
		u, err := url.Parse(ep.value)
		if err != nil || !u.IsAbs() || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, fmt.Errorf("the provider %s has no usable %s", p.p.ID, ep.name)
		}
	}
	if len(p.p.Organizations) == 0 {
		return nil, fmt.Errorf("the provider %s names no organization", p.p.ID)
	}
	p.api = strings.TrimSuffix(p.p.APIURL, "/")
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
	return p, nil
}

// ID implements idp.Provider.
func (p *Provider) ID() string { return p.p.ID }

// oauth2Config is the client configuration with the current client
// secret. GitHub takes the client's credentials in the form.
func (p *Provider) oauth2Config() *oauth2.Config {
	ep := p.p.Endpoint
	ep.AuthStyle = oauth2.AuthStyleInParams
	return &oauth2.Config{
		ClientID:     p.p.ClientID,
		ClientSecret: p.secret(),
		Endpoint:     ep,
		RedirectURL:  p.p.RedirectURL,
		Scopes:       p.p.Scopes,
	}
}

// AuthCodeURL implements idp.Provider: the scopes, state and the S256
// challenge, and extraAuthParams. GitHub has no ID token, so no nonce is
// sent; the login cookie's state binds the answer to the browser.
func (p *Provider) AuthCodeURL(state, _, verifier string, opts idp.AuthOptions) string {
	var o []oauth2.AuthCodeOption
	for _, kv := range idp.ExtraAuthParams(&p.p, opts) {
		o = append(o, oauth2.SetAuthURLParam(kv[0], kv[1]))
	}
	o = append(o, oauth2.S256ChallengeOption(verifier))
	return p.oauth2Config().AuthCodeURL(state, o...)
}

// CheckResponseIssuer implements idp.Provider. A GitHub OAuth App has no
// issuer to compare an iss parameter with; each provider has its own
// redirect URI, and the login cookie names the provider it started at.
func (p *Provider) CheckResponseIssuer(url.Values) error { return nil }

// EndSessionURL implements idp.Provider: GitHub has no end_session
// endpoint (auth.yaml refuses logout: provider for it).
func (p *Provider) EndSessionURL(string) string { return "" }

// hasScope says whether the provider asks for one of scopes.
func (p *Provider) hasScope(scopes ...string) bool {
	return slices.ContainsFunc(p.p.Scopes, func(s string) bool { return slices.Contains(scopes, s) })
}
