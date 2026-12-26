// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"net/url"

	"github.com/ofzhur/meshi/internal/auth/idp/githubtest"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
)

// clientSecretKey is the key of the client secret in each provider's
// Secret in the system namespace.
const clientSecretKey = "client-secret"

// fakeIDP is one fake identity provider of --auth=all, with its entry
// of auth.yaml.
type fakeIDP struct {
	// id is the provider's ID in auth.yaml, and its callback's last part.
	id string
	// kind says what the fake imitates, for the banner.
	kind string
	// url is the fake's base URL.
	url string
	// clientSecret is the secret of the client meshi is at the fake.
	clientSecret string
	// config is the provider's entry of identityProviders.
	config map[string]any
	// admins and viewers are the binding subjects of the provider's
	// people who get admin and viewer in every namespace.
	admins, viewers map[string]any
	// people says who gets what, for the banner.
	people string
	// authorize presses the button of person on the fake's page of
	// authURL and returns where the fake sends the browser.
	authorize func(ctx context.Context, authURL, person string) (*url.URL, error)
	// issued are the codes and tokens the fake handed out.
	issued func() []string
	close  func()
}

// secretName is the name of the Secret of the provider's client secret.
func (p *fakeIDP) secretName() string { return "dev-idp-" + p.id }

// The people of the fakes, as oidctest.People and githubtest.People
// make them. carol passes each provider's restriction but no binding
// names her; dave fails the restriction.
const (
	oidcPeople   = "alice: admin, bob: viewer, carol: no binding, dave: outside the allowed groups or domain"
	githubPeople = "alice: admin (team meshi-admins), bob: viewer (team meshi-viewers), carol: in no team, dave: not a member, erin: invitation pending"
)

// otherLoopback is the loopback name the fakes use in their URLs:
// localhost when meshi is reached at an address, 127.0.0.1 when at
// localhost. The browser then goes from one site to another at each
// redirect, as with a real provider, and the cookies' SameSite rules
// apply as they would.
func otherLoopback(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err == nil && u.Hostname() == "localhost" {
		return "127.0.0.1"
	}
	return "localhost"
}

// startIDPs starts the fake identity providers on free ports of
// 127.0.0.1, each knowing meshi's callback and post-logout URLs under
// publicURL. Close them with closeIDPs.
func startIDPs(publicURL string) (idps []*fakeIDP, err error) {
	defer func() {
		if err != nil {
			closeIDPs(idps)
			idps = nil
		}
	}()
	host := otherLoopback(publicURL)
	oidcFake := func(id string, o oidctest.Options) (*oidctest.Server, error) {
		o.Addr, o.Host = "127.0.0.1:0", host
		o.Identities = oidctest.People(o.Preset)
		o.RedirectURIs = []string{publicURL + "/auth/callback/" + id}
		o.PostLogoutRedirectURIs = []string{publicURL + "/"}
		s, err := oidctest.NewServer(o)
		if err != nil {
			return nil, fmt.Errorf("starting the fake provider %s: %w", id, err)
		}
		return s, nil
	}
	group := func(id, name string) map[string]any {
		return map[string]any{"kind": "Group", "provider": id, "name": name}
	}
	email := func(id, name string) map[string]any {
		return map[string]any{"kind": "Email", "provider": id, "name": name}
	}
	fromOIDC := func(id, kind string, s *oidctest.Server, cfg map[string]any, admins, viewers map[string]any) *fakeIDP {
		p := &fakeIDP{
			id: id, kind: kind, url: s.URL(), clientSecret: s.ClientSecret(), config: cfg,
			admins: admins, viewers: viewers, people: oidcPeople,
			authorize: s.Authorize, issued: s.IssuedSecrets, close: s.Close,
		}
		cfg["id"] = id
		cfg["clientID"] = s.ClientID()
		cfg["clientSecretRef"] = map[string]any{"name": p.secretName(), "key": clientSecretKey}
		return p
	}

	// Google-like: hd and azp, no groups. auth.yaml's google preset
	// names Google's own issuer, so the generic preset takes the fake's,
	// with the domain as Google's restriction would be.
	google, err := oidcFake("google", oidctest.Options{Preset: oidctest.Google, Name: "Google (fake)"})
	if err != nil {
		return idps, err
	}
	idps = append(idps, fromOIDC("google", "Google-like, through the generic OIDC preset", google, map[string]any{
		"displayName": "Google (fake)",
		"oidc": map[string]any{
			"issuer":              google.Issuer(),
			"emailVerified":       "required",
			"allowedEmailDomains": []string{oidctest.ExampleDomain},
		},
	}, email("google", "alice@"+oidctest.ExampleDomain), email("google", "bob@"+oidctest.ExampleDomain)))

	// Microsoft Entra ID-like: tid, oid and groups as object IDs. As
	// with Google, the entra preset names Microsoft's issuer.
	corp, err := oidcFake("corp", oidctest.Options{Preset: oidctest.Entra, Name: "Example Corp (fake Entra ID)"})
	if err != nil {
		return idps, err
	}
	idps = append(idps, fromOIDC("corp", "Microsoft Entra ID-like, groups as object IDs, through the generic OIDC preset", corp, map[string]any{
		"displayName": "Example Corp (fake)",
		"oidc": map[string]any{
			"issuer":        corp.Issuer(),
			"allowedGroups": []string{oidctest.EntraGroupUsers},
		},
	}, group("corp", oidctest.EntraGroupAdmins), group("corp", oidctest.EntraGroupViewers)))

	// Keycloak: full group paths, the iss parameter of RFC 9207, and
	// logout at the provider. With maxAuthAge a sign-in of alice, who shows a
	// second factor there, counts as one in meshi for a while.
	keycloak, err := oidcFake("keycloak", oidctest.Options{Preset: oidctest.Keycloak, ISSParameter: true})
	if err != nil {
		return idps, err
	}
	kcAlice, _ := keycloak.Identity("alice")
	kcAlice.Name, kcAlice.AMR = "alice-password", []string{"pwd"}
	kcAlice.Claims = map[string]any{"preferred_username": "alice"}
	keycloak.SetIdentity(kcAlice)
	keycloak.SetIdentity(oidctest.Identity{Name: "carl", DisplayName: "Carl Example", Email: "carl@" + oidctest.ExampleDomain, EmailVerified: true,
		Groups: []string{"/" + oidctest.GroupUsers, "/" + oidctest.GroupAdmins}, AMR: []string{"pwd", "otp"}})
	idps = append(idps, fromOIDC("keycloak", "Keycloak, full group paths, iss parameter, logout at the provider", keycloak, map[string]any{
		"displayName": "Keycloak (fake)",
		"keycloak": map[string]any{
			"url":           keycloak.URL(),
			"realm":         oidctest.DefaultRealm,
			"allowedGroups": []string{"/" + oidctest.GroupUsers},
		},
		"logout":     "provider",
		"maxAuthAge": "15m",
	}, group("keycloak", "/"+oidctest.GroupAdmins), group("keycloak", "/"+oidctest.GroupViewers)))

	// GitLab: nickname, and the groups in userinfo.
	gitlab, err := oidcFake("gitlab", oidctest.Options{Preset: oidctest.GitLab})
	if err != nil {
		return idps, err
	}
	idps = append(idps, fromOIDC("gitlab", "GitLab, groups from userinfo", gitlab, map[string]any{
		"displayName": "GitLab (fake)",
		"gitlab": map[string]any{
			"url":    gitlab.URL(),
			"groups": []string{oidctest.GroupUsers},
		},
	}, group("gitlab", oidctest.GroupAdmins), group("gitlab", oidctest.GroupViewers)))

	// GitHub: an OAuth App, the organization's members, teams.
	gh, err := githubtest.NewServer(githubtest.Options{
		Name: "GitHub (fake)", Addr: "127.0.0.1:0", Host: host,
		RedirectURIs: []string{publicURL + "/auth/callback/github"},
		Users:        githubtest.People(),
	})
	if err != nil {
		return idps, fmt.Errorf("starting the fake GitHub: %w", err)
	}
	p := &fakeIDP{
		id: "github", kind: "GitHub OAuth App, organization and teams", url: gh.URL(), clientSecret: gh.ClientSecret(),
		admins:    group("github", githubtest.PeopleOrg+"/"+githubtest.TeamAdmins),
		viewers:   group("github", githubtest.PeopleOrg+"/"+githubtest.TeamViewers),
		people:    githubPeople,
		authorize: gh.Authorize, issued: gh.IssuedSecrets, close: gh.Close,
	}
	p.config = map[string]any{
		"id":              p.id,
		"displayName":     "GitHub (fake)",
		"github":          map[string]any{"url": gh.URL(), "organizations": []string{githubtest.PeopleOrg}},
		"clientID":        gh.ClientID(),
		"clientSecretRef": map[string]any{"name": p.secretName(), "key": clientSecretKey},
	}
	return append(idps, p), nil
}

// closeIDPs stops the fakes.
func closeIDPs(idps []*fakeIDP) {
	for _, p := range idps {
		p.close()
	}
}
