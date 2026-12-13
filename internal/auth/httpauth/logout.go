// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"errors"
	"net/http"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// LogoutAnswer is the answer of POST /api/v1/auth/logout.
type LogoutAnswer struct {
	// ProviderLogoutURL is where the browser goes next to sign out at the
	// identity provider too (logout: provider).
	ProviderLogoutURL string `json:"providerLogoutURL,omitempty"`
}

// handleLogout answers POST /api/v1/auth/logout: it deletes the record
// of the request's session (reason signed_out), overwrites meshi's
// cookies with expired ones, and names the provider's end-session URL
// when the session's provider has logout: provider. A request without a
// valid session gets its cookies cleared all the same. While the
// keyring cannot be read the answer is 503 and nothing is cleared: the
// session could not be checked, so it could not be ended either.
func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) error {
	c := s.config()
	var out LogoutAnswer
	if !token.HasAuthorization(r) {
		sess, err := s.checkSessionCookie(r, c, false)
		var ae *authz.AuthError
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable:
			return ae
		case err == nil && sess != nil:
			p := sess.Principal()
			o := s.origin(r)
			if err := s.sessions.End(r.Context(), sess.Record, authz.ReasonSignedOut, audit.ActorOf(p), o); err != nil {
				return err
			}
			s.log.Info("signed out", "principal", p.Name, "session", sess.Name(), "address", o.Address, "requestID", o.RequestID)
			out.ProviderLogoutURL = s.providerLogoutURL(c, p)
		}
	}
	for _, base := range []string{session.SessionCookie, session.StepCookie, session.LoginCookie} {
		clearCookie(w, c, base)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// providerLogoutURL is the end-session URL of p's provider with
// logout: provider, which sends the browser back to publicURL; "" for
// logout: local, another method, or a provider that is not ready.
func (s *Service) providerLogoutURL(c *config.Config, p *authz.Principal) string {
	if p.Provider == "" || s.providers == nil {
		return ""
	}
	rp, ok := c.Provider(p.Provider)
	if !ok || rp.Logout != config.LogoutProvider {
		return ""
	}
	prov, err := s.providers.Provider(p.Provider)
	if err != nil {
		return ""
	}
	return prov.EndSessionURL(publicURLOf(c) + "/")
}
