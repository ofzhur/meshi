// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
)

func TestAuthentication(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678"))
	tests := []struct {
		name       string
		method     string
		path       string
		header     string
		body       any
		wantStatus int
		wantCode   string
	}{
		{"no token", http.MethodGet, "/api/v1/info", "", nil, http.StatusUnauthorized, CodeUnauthorized},
		{"unknown token", http.MethodGet, "/api/v1/hosts", "Bearer not-a-token", nil, http.StatusUnauthorized, CodeUnauthorized},
		{"not bearer", http.MethodGet, "/api/v1/hosts", "Basic " + adminToken, nil, http.StatusUnauthorized, CodeUnauthorized},
		{"token prefix", http.MethodGet, "/api/v1/hosts", "Bearer " + adminToken[:10], nil, http.StatusUnauthorized, CodeUnauthorized},
		{"admin reads", http.MethodGet, "/api/v1/hosts", "Bearer " + adminToken, nil, http.StatusOK, ""},
		{"scheme any case", http.MethodGet, "/api/v1/hosts", "bearer " + adminToken, nil, http.StatusOK, ""},
		{"viewer reads", http.MethodGet, "/api/v1/accounts", "Bearer " + viewerToken, nil, http.StatusOK, ""},
		{"viewer HEAD", http.MethodHead, "/api/v1/accounts", "Bearer " + viewerToken, nil, http.StatusOK, ""},
		{"viewer syncs", http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "Bearer " + viewerToken, nil, http.StatusForbidden, CodeForbidden},
		{"viewer patches", http.MethodPatch, "/api/v1/hosts/default/robot-main-2345678", "Bearer " + viewerToken, map[string]any{"maintenance": true}, http.StatusForbidden, CodeForbidden},
		{"viewer deletes", http.MethodDelete, "/api/v1/accounts/default/robot-main", "Bearer " + viewerToken, nil, http.StatusForbidden, CodeForbidden},
		{"admin syncs", http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "Bearer " + adminToken, nil, http.StatusAccepted, ""},
		{"openapi needs none", http.MethodGet, "/api/v1/openapi.yaml", "", nil, http.StatusOK, ""},
		{"healthz needs none", http.MethodGet, "/healthz", "", nil, http.StatusOK, ""},
		{"readyz needs none", http.MethodGet, "/readyz", "", nil, http.StatusOK, ""},
		{"ui needs none", http.MethodGet, "/hosts", "", nil, http.StatusOK, ""},
		{"no route under api", http.MethodGet, "/api/v1/nothing", "", nil, http.StatusNotFound, CodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.body != nil {
				req = httptest.NewRequest(tt.method, tt.path, jsonReader(t, tt.body))
				req.Header.Set("Content-Type", "application/json")
			}
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			e.handler.ServeHTTP(rec, req)
			if tt.wantCode != "" {
				expectError(t, rec, tt.wantStatus, tt.wantCode)
			} else {
				expectStatus(t, rec, tt.wantStatus)
			}
			if tt.wantStatus == http.StatusUnauthorized {
				if got := rec.Header().Get("WWW-Authenticate"); got == "" || got[:6] != "Bearer" {
					t.Errorf("WWW-Authenticate %q, want Bearer", got)
				}
			}
		})
	}
}

func TestInfoRoles(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		token    string
		role     string
		readOnly bool
	}{{adminToken, "admin", false}, {viewerToken, "viewer", true}} {
		rec := e.do(http.MethodGet, "/api/v1/info", tt.token, nil)
		expectStatus(t, rec, http.StatusOK)
		info := decode[Info](t, rec)
		if info.Role != tt.role || info.ReadOnly != tt.readOnly || info.AuthMode != "token" {
			t.Errorf("info %+v, want role %s readOnly %v authMode token", info, tt.role, tt.readOnly)
		}
	}
}

func TestAuthModeNone(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone; o.TokensDir = "" }}, robotAccount())
	rec := e.do(http.MethodGet, "/api/v1/info", "", nil)
	expectStatus(t, rec, http.StatusOK)
	info := decode[Info](t, rec)
	if info.Role != "admin" || info.AuthMode != "none" || info.ReadOnly {
		t.Errorf("info %+v, want admin in auth mode none", info)
	}
	rec = e.do(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", "", nil)
	expectStatus(t, rec, http.StatusAccepted)
	// Any token is fine too: the proxy in front decides.
	rec = e.do(http.MethodGet, "/api/v1/hosts", "whatever", nil)
	expectStatus(t, rec, http.StatusOK)
}

func TestCrossSiteChangeRefused(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone }}, robotAccount())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	expectError(t, rec, http.StatusForbidden, CodeForbidden, "another site")

	// Reads and same-origin changes go through.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	expectStatus(t, rec, http.StatusOK)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec = httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	expectStatus(t, rec, http.StatusAccepted)

	// A sibling host name (another app under the same site) is another
	// origin: cookies of an authenticating proxy still go with it, even
	// SameSite ones, so it is refused too. A request the user typed
	// (none) and one without the header (no browser) go through.
	for site, want := range map[string]int{"same-site": http.StatusForbidden, "none": http.StatusAccepted, "": http.StatusAccepted} {
		req = httptest.NewRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", strings.NewReader("a=b"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		rec = httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Sec-Fetch-Site %q: status %d, want %d; body %s", site, rec.Code, want, rec.Body.String())
		}
	}
}

func TestTokenFilesReload(t *testing.T) {
	e := newEnv(t)
	get := func(token string) int {
		return e.do(http.MethodGet, "/api/v1/info", token, nil).Code
	}
	if got := get(adminToken); got != http.StatusOK {
		t.Fatalf("admin token: %d", got)
	}

	// Rotate the admin token (a mounted Secret is replaced in place).
	adminPath := filepath.Join(e.dir, "admin")
	writeFile(t, adminPath, "rotated-admin-token-000000000000000")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(adminPath, later, later); err != nil {
		t.Fatal(err)
	}
	// Within the check interval the old token still holds.
	e.clock.Add(2 * time.Second)
	if got := get(adminToken); got != http.StatusOK {
		t.Fatalf("old admin token before the re-check: %d, want 200", got)
	}
	e.clock.Add(tokenCheckInterval)
	if got := get(adminToken); got != http.StatusUnauthorized {
		t.Fatalf("old admin token after rotation: %d, want 401", got)
	}
	if got := get("rotated-admin-token-000000000000000"); got != http.StatusOK {
		t.Fatalf("new admin token: %d, want 200", got)
	}

	// An empty file disables the role.
	viewerPath := filepath.Join(e.dir, "viewer")
	writeFile(t, viewerPath, "\n")
	later = later.Add(time.Minute)
	if err := os.Chtimes(viewerPath, later, later); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(tokenCheckInterval)
	if got := get(viewerToken); got != http.StatusUnauthorized {
		t.Fatalf("viewer token after its file was emptied: %d, want 401", got)
	}
	if got := get(""); got != http.StatusUnauthorized {
		t.Fatalf("no token with an empty file: %d, want 401", got)
	}

	// A missing file disables the role; a new one enables it.
	if err := os.Remove(adminPath); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(tokenCheckInterval)
	if got := get("rotated-admin-token-000000000000000"); got != http.StatusUnauthorized {
		t.Fatalf("admin token after its file was removed: %d, want 401", got)
	}
	writeFile(t, viewerPath, "new-viewer-token-1111111111111111")
	later = later.Add(time.Minute)
	if err := os.Chtimes(viewerPath, later, later); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(tokenCheckInterval)
	rec := e.do(http.MethodGet, "/api/v1/info", "new-viewer-token-1111111111111111", nil)
	expectStatus(t, rec, http.StatusOK)
	if info := decode[Info](t, rec); info.Role != "viewer" {
		t.Errorf("role %q, want viewer", info.Role)
	}
}

func TestTokenStoreNoDir(t *testing.T) {
	ts := newTokenStore(filepath.Join(t.TempDir(), "missing"), time.Now, logr.Discard())
	if got := ts.enabledRoles(); len(got) != 0 {
		t.Errorf("enabled roles %v, want none", got)
	}
	if _, ok := ts.authenticate("anything"); ok {
		t.Error("a token was accepted with no token files")
	}
	if _, ok := ts.authenticate(""); ok {
		t.Error("the empty token was accepted")
	}
}

func TestNewRefusesBadOptions(t *testing.T) {
	c := newEnv(t).client
	for _, tt := range []struct {
		name string
		opts Options
	}{
		{"no client", Options{TokensDir: "/x"}},
		{"unknown auth mode", Options{Client: c, AuthMode: "basic", TokensDir: "/x"}},
		{"token mode without dir", Options{Client: c}},
	} {
		if _, err := New(tt.opts); err == nil {
			t.Errorf("%s: New succeeded", tt.name)
		}
	}
	s, err := New(Options{Client: c, AuthMode: AuthModeNone})
	if err != nil {
		t.Fatal(err)
	}
	if s.opts.BindAddress != DefaultBindAddress || s.opts.DefaultNamespace != DefaultNamespace || s.opts.DefaultSyncInterval != DefaultSyncInterval || s.opts.Version != "dev" {
		t.Errorf("defaults not filled in: %+v", s.opts)
	}
	if s.NeedLeaderElection() {
		t.Error("NeedLeaderElection is true")
	}
}

// A short token still works (turning a role off is the operator's call),
// but the log says it can be guessed.
func TestShortTokenWarned(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "admin"), "changeme\n")
	writeFile(t, filepath.Join(dir, "viewer"), viewerToken)
	var lines []string
	log := funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{})
	ts := newTokenStore(dir, time.Now, log)
	if role, ok := ts.authenticate("changeme"); !ok || role != RoleAdmin {
		t.Fatalf("the short admin token: %q %v", role, ok)
	}
	var warned []string
	for _, l := range lines {
		if strings.Contains(l, "WARNING") {
			warned = append(warned, l)
		}
	}
	if len(warned) != 1 || !strings.Contains(warned[0], `"role"="admin"`) || !strings.Contains(warned[0], `"length"=8`) {
		t.Errorf("warnings %q, want one for the admin token", warned)
	}
}
