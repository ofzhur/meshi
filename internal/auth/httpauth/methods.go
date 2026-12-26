// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"net/http"
	"net/url"
)

// AuthMethods is what the sign-in page offers (GET /api/v1/auth/methods).
type AuthMethods struct {
	// Sessions says that sign-in sessions are on for this host: publicURL
	// is set, and this is its host, or another name of this machine for an
	// http publicURL.
	Sessions bool `json:"sessions"`
	// PublicURL is where sessions are served, when publicURL is set (also
	// on another host, for the page's link to it).
	PublicURL string `json:"publicURL,omitempty"`
	// Tokens says that the page shows the token field: there is a shared
	// token, and the page takes it.
	Tokens bool `json:"tokens"`
	// TokenSessions says that a token typed into the page becomes a session
	// here (POST /api/v1/auth/login/token). Elsewhere the page keeps it for
	// its tab, and sends it as a bearer token.
	TokenSessions bool `json:"tokenSessions"`
	// PageValue says that a local user's session needs the value of its page
	// here (PageHeader).
	PageValue bool `json:"pageValue"`
	// Local is set when local users are on, with their password policy.
	Local *LocalMethod `json:"local,omitempty"`
	// IdentityProviders are the buttons, in auth.yaml's order.
	IdentityProviders []ProviderButton `json:"identityProviders"`
	// IdentityProvidersAt is where the buttons work, when that is not here:
	// this is another name of publicURL's place, and a provider knows only
	// publicURL to come back to. The page links there in place of the buttons.
	IdentityProvidersAt string `json:"identityProvidersAt,omitempty"`
}

// LocalMethod is the password policy the page shows.
type LocalMethod struct {
	MinLength   int    `json:"minLength"`
	MaxLength   int    `json:"maxLength"`
	Composition string `json:"composition"`
}

// ProviderButton is one identity provider's button.
type ProviderButton struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	// Icon is google, github, microsoft, gitlab, okta, keycloak or key.
	Icon string `json:"icon"`
	// Available is false while the provider is not ready (discovery
	// failed, the client secret is missing): the button is disabled.
	Available bool `json:"available"`
	// LoginURL is /auth/login/<id>; the page adds ?return=<path>.
	LoginURL string `json:"loginURL"`
}

// handleMethods answers GET /api/v1/auth/methods. Without sessions on
// this host the page offers the token field only (and a link to
// publicURL when it is set); with them, local users and the identity
// providers, and the token field unless tokens.uiSignIn is false. That
// setting counts on publicURL's own host, where a token becomes a session.
// Where no shared token is set there is no field for one.
func (s *Service) handleMethods(w http.ResponseWriter, r *http.Request) error {
	c := s.config()
	here := sessionsHere(r, c)
	tokenSessions := tokenSessionsHere(r, c)
	out := AuthMethods{
		Sessions:          here,
		PublicURL:         c.File.PublicURL,
		Tokens:            (!tokenSessions || c.UISignIn()) && s.anyToken(r.Context()),
		TokenSessions:     tokenSessions && c.UISignIn(),
		PageValue:         here && pageNeeded(c),
		IdentityProviders: []ProviderButton{},
	}
	if here && s.local != nil {
		if set := s.local.Settings(); set.Enabled {
			out.Local = &LocalMethod{MinLength: set.Policy.MinLength, MaxLength: set.Policy.MaxLength, Composition: set.Policy.Composition}
		}
	}
	if here && s.providers != nil {
		for _, st := range s.providers.Status() {
			out.IdentityProviders = append(out.IdentityProviders, ProviderButton{
				ID:          st.ID,
				DisplayName: st.DisplayName,
				Icon:        st.Icon,
				Available:   st.Ready,
				LoginURL:    "/auth/login/" + url.PathEscape(st.ID),
			})
		}
		if len(out.IdentityProviders) > 0 && !onPublicHost(r, c) {
			out.IdentityProvidersAt = publicURLOf(c)
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// anyToken says whether a shared token is set, or nobody can tell now.
func (s *Service) anyToken(ctx context.Context) bool {
	roles, err := s.tokens.Store().Enabled(ctx)
	return len(roles) > 0 || err != nil
}

// localOn says whether local sign-ins are served on r: sessions here and
// local users on.
func (s *Service) localOn(r *http.Request) error {
	if !sessionsHere(r, s.config()) {
		return s.errSessionsOff()
	}
	if s.local == nil || !s.local.Settings().Enabled {
		return errNotFound("local users are off")
	}
	return nil
}
