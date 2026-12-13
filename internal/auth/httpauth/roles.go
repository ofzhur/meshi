// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"net/http"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// RoleList is the answer of GET /api/v1/roles.
type RoleList struct {
	Items []authz.RoleDefinition `json:"items"`
}

// handleRoles answers GET /api/v1/roles: the built-in roles, their
// permissions, and whether they apply to all namespaces only.
func (s *Service) handleRoles(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, http.StatusOK, RoleList{Items: authz.Roles()})
	return nil
}
