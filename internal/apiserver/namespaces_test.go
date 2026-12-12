// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"strings"
	"testing"
)

// With WatchNamespaces, the API creates accounts in those namespaces only
// and finds nothing in the others (the manager's cache holds nothing of
// them).
func TestWatchNamespaces(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.WatchNamespaces = []string{"default", "team-a"}
	}}, robotHost("2345678"), bareHost("other", "robot-other", "1"))

	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": "other", "name": "cloud-other", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
	})
	expectStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), `namespace: meshi does not watch namespace \"other\" (it watches default, team-a)`) {
		t.Errorf("create in an unwatched namespace: %s", rec.Body.String())
	}
	if _, ok := e.getSecret("other", "cloud-other-credentials"); ok {
		t.Error("a refused account left its Secret")
	}
	rec = e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": "team-a", "name": "cloud-a", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
	})
	expectStatus(t, rec, http.StatusCreated)

	rec = e.admin(http.MethodGet, "/api/v1/hosts?namespace=other", nil)
	expectStatus(t, rec, http.StatusOK)
	if list := decode[HostList](t, rec); list.Total != 0 {
		t.Errorf("hosts of an unwatched namespace: %d", list.Total)
	}
	rec = e.admin(http.MethodGet, "/api/v1/hosts/other/robot-other-1", nil)
	expectStatus(t, rec, http.StatusNotFound)
	rec = e.admin(http.MethodGet, "/api/v1/hosts?namespace=default", nil)
	expectStatus(t, rec, http.StatusOK)
	if list := decode[HostList](t, rec); list.Total != 1 {
		t.Errorf("hosts of a watched namespace: %d", list.Total)
	}
	expectStatus(t, e.admin(http.MethodGet, "/api/v1/accounts/other/robot-other", nil), http.StatusNotFound)
	expectStatus(t, e.admin(http.MethodGet, "/api/v1/summary?namespace=other", nil), http.StatusOK)
}
