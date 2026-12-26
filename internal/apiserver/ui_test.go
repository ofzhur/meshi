// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

func testUI() fstest.MapFS {
	return fstest.MapFS{
		"index.html":              {Data: []byte("<!doctype html><title>meshi ui</title>")},
		"assets/index-4f2a9c.js":  {Data: []byte("console.log('ui')")},
		"assets/index-4f2a9c.css": {Data: []byte("body{}")},
		"favicon.svg":             {Data: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")},
		"assets/fonts":            {Mode: fs.ModeDir | 0o755},
	}
}

func checkSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	for k, want := range map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'",
	} {
		if got := h.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

func TestUIFiles(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.UI = testUI() }})
	tests := []struct {
		method, path string
		status       int
		body         string
		cache        string
		contentType  string
	}{
		{"GET", "/", 200, "meshi ui", "no-cache", "text/html"},
		{"GET", "/index.html", 200, "meshi ui", "no-cache", "text/html"},
		{"GET", "/hosts", 200, "meshi ui", "no-cache", "text/html"},
		{"GET", "/hosts/default/robot-main-2345678", 200, "meshi ui", "no-cache", "text/html"},
		{"GET", "/accounts/new?type=hetzner-cloud", 200, "meshi ui", "no-cache", "text/html"},
		{"GET", "/assets/index-4f2a9c.js", 200, "console.log", "public, max-age=31536000, immutable", "javascript"},
		{"GET", "/assets/index-4f2a9c.css", 200, "body{}", "public, max-age=31536000, immutable", "text/css"},
		{"GET", "/assets/missing-000000.js", 404, "", "no-store", ""},
		{"GET", "/assets/fonts", 404, "", "no-store", ""},
		{"GET", "/favicon.svg", 200, "<svg", "no-cache", "image/svg+xml"},
		{"GET", "/etc/passwd", 200, "meshi ui", "no-cache", "text/html"},
		{"GET", "/a/../b//c", http.StatusTemporaryRedirect, "", "", ""},
		{"HEAD", "/", 200, "", "no-cache", "text/html"},
		{"POST", "/", 405, "", "no-store", ""},
		{"GET", "/healthz", 200, "ok", "no-store", "text/plain"},
		{"GET", "/readyz", 200, "ok", "no-store", "text/plain"},
		// The probe port has more under these. Here a monitor that asks for
		// it must not get the page, with its 200.
		{"GET", "/readyz/", 404, "", "no-store", ""},
		{"GET", "/readyz/database", 404, "", "no-store", ""},
		{"HEAD", "/healthz/ping", 404, "", "no-store", ""},
		{"GET", "/readyzz", 200, "meshi ui", "no-cache", "text/html"},
		{"POST", "/readyz", 405, "", "no-store", ""},
		{"GET", "/api/v1/openapi.yaml", 200, "openapi: 3.1.0", "no-store", "application/yaml"},
		{"GET", "/api/v1/nothing/here", 404, `"code":"not_found"`, "no-store", "application/json"},
		{"GET", "/api", http.StatusTemporaryRedirect, "", "no-store", ""},
		{"PUT", "/api/v1/info", 405, `"code":"method_not_allowed"`, "no-store", "application/json"},
		{"DELETE", "/api/v1/accounts", 405, `"code":"method_not_allowed"`, "no-store", "application/json"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			e.t = t
			rec := e.do(tt.method, tt.path, "", nil)
			expectStatus(t, rec, tt.status)
			if !strings.Contains(rec.Body.String(), tt.body) {
				t.Errorf("body %q does not hold %q", rec.Body.String(), tt.body)
			}
			if got := rec.Header().Get("Cache-Control"); got != tt.cache {
				t.Errorf("Cache-Control %q, want %q", got, tt.cache)
			}
			if got := rec.Header().Get("Content-Type"); !strings.Contains(got, tt.contentType) {
				t.Errorf("Content-Type %q, want %q", got, tt.contentType)
			}
			checkSecurityHeaders(t, rec.Header())
		})
	}
	rec := e.do(http.MethodPut, "/api/v1/info", "", nil)
	if got := rec.Header().Get("Allow"); got != "GET" {
		t.Errorf("Allow %q, want GET", got)
	}
	rec = e.do(http.MethodPut, "/api/v1/accounts/default/x", "", nil)
	if got := rec.Header().Get("Allow"); got != "GET, PATCH, DELETE" {
		t.Errorf("Allow %q, want GET, PATCH, DELETE", got)
	}
}

func TestUIPlaceholder(t *testing.T) {
	for name, ui := range map[string]fstest.MapFS{"no UI": nil, "no index.html": {"assets/x.js": {Data: []byte("x")}}} {
		t.Run(name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: func(o *Options) {
				if ui != nil {
					o.UI = ui
				}
			}})
			for _, p := range []string{"/", "/hosts/default/x"} {
				rec := e.do(http.MethodGet, p, "", nil)
				expectStatus(t, rec, http.StatusOK)
				if !strings.Contains(rec.Body.String(), "The web UI was not built into this binary") {
					t.Errorf("%s: body %q", p, rec.Body.String())
				}
				if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
					t.Errorf("Content-Type %q", ct)
				}
				checkSecurityHeaders(t, rec.Header())
			}
		})
	}
}

func TestAPISecurityHeaders(t *testing.T) {
	e := newEnv(t)
	for _, rec := range []interface{ Header() http.Header }{
		e.admin(http.MethodGet, "/api/v1/info", nil),
		e.do(http.MethodGet, "/api/v1/info", "", nil),
		e.admin(http.MethodGet, "/api/v1/hosts/default/none", nil),
	} {
		checkSecurityHeaders(t, rec.Header())
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control %q, want no-store", got)
		}
	}
}
