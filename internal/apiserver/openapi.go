// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	_ "embed"
	"net/http"
)

// OpenAPI is the API's description (OpenAPI 3.1), served unauthenticated
// at /api/v1/openapi.yaml.
//
//go:embed openapi.yaml
var OpenAPI []byte

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Content-Type", "application/yaml")
	if r.Method == http.MethodHead {
		return nil
	}
	_, _ = w.Write(OpenAPI)
	return nil
}
