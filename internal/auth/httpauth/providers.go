// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

// SecretWarningDays is how many days before a client secret expires
// (clientSecretExpires) the pages warn.
const SecretWarningDays = 30

// ProviderStatus is an identity provider of auth.yaml as meshi runs it.
type ProviderStatus struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	// Type is the preset: google, github, entra, gitlab, okta, keycloak
	// or oidc.
	Type string `json:"type"`
	// Ready says that sign-ins can start: discovery worked and the client
	// secret was read.
	Ready bool `json:"ready"`
	// Reason says why the provider is not ready.
	Reason string `json:"reason"`
	// CallbackURL is the redirect URI to register at the provider.
	CallbackURL string `json:"callbackURL"`
	// Restrictions are the checks of every sign-in, as "domains:
	// example.com".
	Restrictions []string `json:"restrictions"`
	// ClientSecretExpires is auth.yaml's clientSecretExpires, the end of
	// that day in UTC.
	ClientSecretExpires *time.Time `json:"clientSecretExpires"`
	// ClientSecretWarning is "expires in 12 days" within
	// SecretWarningDays of it, and after.
	ClientSecretWarning string `json:"clientSecretWarning"`
	// LastSignIn is the newest sign-in of the provider's users.
	LastSignIn *time.Time `json:"lastSignIn"`
}

// ProviderList is the answer of GET /api/v1/identity-providers.
type ProviderList struct {
	Items []ProviderStatus `json:"items"`
}

// handleProviders answers GET /api/v1/identity-providers: every
// provider of auth.yaml in its order, with its state.
func (s *Service) handleProviders(w http.ResponseWriter, r *http.Request) error {
	c := s.config()
	states := map[string]idp.ProviderStatus{}
	if s.providers != nil {
		for _, st := range s.providers.Status() {
			states[st.ID] = st
		}
	}
	users, err := s.listUsers(r.Context())
	if err != nil {
		return err
	}
	newest := map[string]time.Time{}
	for i := range users {
		if l := users[i].Status.LastSignIn; l != nil && l.Provider != "" && l.Time.After(newest[l.Provider]) {
			newest[l.Provider] = l.Time.Time
		}
	}
	now := s.now()
	out := ProviderList{Items: make([]ProviderStatus, 0, len(c.Providers))}
	for i := range c.Providers {
		rp := &c.Providers[i]
		ps := ProviderStatus{
			ID:           rp.ID,
			DisplayName:  rp.DisplayName,
			Type:         rp.Preset,
			CallbackURL:  rp.RedirectURL,
			Restrictions: restrictionsOf(rp),
		}
		if st, ok := states[rp.ID]; ok {
			ps.Ready, ps.Reason = st.Ready, st.Reason
		} else {
			ps.Reason = "the provider is not built yet"
		}
		if t := rp.ClientSecretExpires; !t.IsZero() {
			t = t.UTC()
			ps.ClientSecretExpires = &t
			ps.ClientSecretWarning = secretWarning(t, now)
		}
		if t, ok := newest[rp.ID]; ok {
			t = t.UTC()
			ps.LastSignIn = &t
		}
		out.Items = append(out.Items, ps)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// restrictionsOf are the checks of rp's sign-ins, with auth.yaml's
// names.
func restrictionsOf(rp *config.ResolvedProvider) []string {
	out := []string{}
	list := func(name string, values []string) {
		if len(values) > 0 {
			out = append(out, name+": "+strings.Join(values, ", "))
		}
	}
	list("domains", rp.Domains)
	if rp.TenantID != "" {
		out = append(out, "tenantID: "+rp.TenantID)
	}
	list("organizations", rp.Organizations)
	list("teams", rp.Teams)
	list("allowedGroups", rp.AllowedGroups)
	list("allowedEmailDomains", rp.AllowedEmailDomains)
	if rp.RestrictedByProvider {
		out = append(out, "restrictedByProvider: true")
	}
	if rp.RequireMFA {
		out = append(out, "requireMFA: true")
	}
	list("requireACR", rp.RequireACR)
	if rp.MaxAuthAge > 0 {
		out = append(out, "maxAuthAge: "+durationText(rp.MaxAuthAge))
	}
	return out
}

// durationText is d without trailing zero units: "12h", "1h30m".
func durationText(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// secretWarning is the note on a client secret that expires at expires
// (the end of a day in UTC): within SecretWarningDays, "expires in 12
// days", "expires today"; after, "expired on 2027-06-30"; "" before.
func secretWarning(expires, now time.Time) string {
	day := expires.Format(time.DateOnly)
	if !now.Before(expires) {
		return "expired on " + day
	}
	y, m, d := now.UTC().Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	ey, em, ed := expires.UTC().Date()
	days := int(time.Date(ey, em, ed, 0, 0, 0, 0, time.UTC).Sub(today).Hours() / 24)
	switch {
	case days > SecretWarningDays:
		return ""
	case days <= 0:
		return "expires today"
	case days == 1:
		return "expires tomorrow (" + day + ")"
	}
	return fmt.Sprintf("expires in %d days (%s)", days, day)
}
