// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"net/http"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// handleProviderTest answers GET /api/v1/identity-providers/{id}/test:
// the result of the caller's last test sign-in at the provider, which
// the callback kept in the caller's session for session.LastTestTTL
// (the CRD's ProviderTestResult). access.manage is checked again here,
// not only at the start of the test: a person who lost it since sees
// nothing. 404 when the session holds no result of that provider.
func (s *Service) handleProviderTest(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	if !p.Can(authz.AccessManage, authz.AllNamespaces) {
		return errNeeds(authz.AccessManage, "test sign-in results need access.manage (role user-admin)")
	}
	id := r.PathValue("id")
	none := errNotFound("no test sign-in at %s in this session", id)
	if p.SessionID == "" {
		return none
	}
	rec, err := s.sessionRecord(r.Context(), p.SessionID)
	if err != nil {
		return err
	}
	if rec == nil {
		return none
	}
	res := s.sessions.LastTest(rec)
	if res == nil || res.Provider != id {
		return none
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}
