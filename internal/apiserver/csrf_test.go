// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// csrfRequest is a request to meshi.example.com with the headers given
// ("" leaves one out).
func csrfRequest(method, path, site, origin, csrf, authorization string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Host = "meshi.example.com"
	for k, v := range map[string]string{"Sec-Fetch-Site": site, "Origin": origin, CSRFHeader: csrf, "Authorization": authorization} {
		if v != "" {
			r.Header.Set(k, v)
		}
	}
	return r
}

func TestCSRFMatrix(t *testing.T) {
	const (
		sync    = "/api/v1/accounts/default/robot-main/sync"
		ok      = http.StatusNoContent
		refused = CodeForbidden
		missing = authz.CodeCSRFHeaderMissing
		self    = "https://meshi.example.com"
		evil    = "https://evil.example"
	)
	for _, tt := range []struct {
		name          string
		mode          string
		method        string
		path          string
		site          string
		origin        string
		csrf          string
		authorization string
		want          string // "" for 204, else the error code
	}{
		// Reads pass, whatever their headers.
		{"GET cross-site", AuthModeToken, http.MethodGet, "/api/v1/hosts", "cross-site", evil, "", "", ""},
		{"HEAD cross-site", AuthModeNone, http.MethodHead, "/api/v1/hosts", "cross-site", evil, "", "", ""},
		{"OPTIONS without header", AuthModeNone, http.MethodOptions, "/api/v1/hosts", "", "", "", "", ""},

		// Fetch Metadata.
		{"same-origin with header", AuthModeToken, http.MethodPost, sync, "same-origin", self, "1", "", ""},
		{"none with header", AuthModeToken, http.MethodPost, sync, "none", "", "1", "", ""},
		{"same-site", AuthModeToken, http.MethodPost, sync, "same-site", "https://other.example.com", "1", "", refused},
		{"cross-site", AuthModeToken, http.MethodPost, sync, "cross-site", evil, "1", "", refused},
		{"cross-site with a bearer token", AuthModeToken, http.MethodPost, sync, "cross-site", evil, "", "Bearer t", refused},
		{"cross-site in mode none", AuthModeNone, http.MethodDelete, sync, "cross-site", evil, "1", "", refused},

		// Without Fetch Metadata, Origin against Host.
		{"Origin equals Host", AuthModeToken, http.MethodPost, sync, "", self, "1", "", ""},
		{"Origin differs", AuthModeToken, http.MethodPost, sync, "", evil, "1", "", refused},
		{"neither header (no browser)", AuthModeToken, http.MethodPost, sync, "", "", "1", "", ""},

		// The header.
		{"same-origin without header", AuthModeToken, http.MethodPost, sync, "same-origin", self, "", "", missing},
		{"no browser without header", AuthModeToken, http.MethodPatch, "/api/v1/hosts/default/h", "", "", "", "", missing},
		{"DELETE without header", AuthModeToken, http.MethodDelete, sync, "", "", "", "", missing},
		{"PUT without header", AuthModeToken, http.MethodPut, sync, "", "", "", "", missing},
		{"header 0", AuthModeToken, http.MethodPost, sync, "same-origin", "", "0", "", missing},
		{"header true", AuthModeToken, http.MethodPost, sync, "same-origin", "", "true", "", missing},
		{"header with spaces", AuthModeToken, http.MethodPost, sync, "same-origin", "", " 1 ", "", ""},
		{"a UI path too", AuthModeToken, http.MethodPost, "/hosts", "same-origin", "", "", "", missing},

		// Bearer requests need no header in mode token, of any scheme.
		{"bearer token", AuthModeToken, http.MethodPost, sync, "", "", "", "Bearer t", ""},
		{"basic", AuthModeToken, http.MethodPost, sync, "", "", "", "Basic dTpw", ""},
		{"same-origin bearer", AuthModeToken, http.MethodDelete, sync, "same-origin", self, "", "Bearer t", ""},

		// Mode none: no exemption, a proxy may add Authorization.
		{"mode none with Authorization", AuthModeNone, http.MethodPost, sync, "same-origin", self, "", "Bearer from-the-proxy", missing},
		{"mode none without anything", AuthModeNone, http.MethodPost, sync, "", "", "", "", missing},
		{"mode none with header", AuthModeNone, http.MethodPost, sync, "same-origin", self, "1", "Bearer from-the-proxy", ""},

		// The sign-in and sign-out routes are covered.
		{"password sign-in without header", AuthModeToken, http.MethodPost, "/api/v1/auth/login/password", "same-origin", self, "", "", missing},
		{"token sign-in without header", AuthModeToken, http.MethodPost, "/api/v1/auth/login/token", "same-origin", self, "", "", missing},
		{"sign-out without header", AuthModeToken, http.MethodPost, "/api/v1/auth/logout", "same-origin", self, "", "", missing},
		{"password sign-in cross-site", AuthModeToken, http.MethodPost, "/api/v1/auth/login/password", "cross-site", evil, "1", "", refused},
		{"password sign-in with header", AuthModeToken, http.MethodPost, "/api/v1/auth/login/password", "same-origin", self, "1", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := newCSRFGuard(tt.mode)
			var denied []string
			g.denied = func(_ *http.Request, code string) { denied = append(denied, code) }
			rec := httptest.NewRecorder()
			g.wrap(okHandler).ServeHTTP(rec, csrfRequest(tt.method, tt.path, tt.site, tt.origin, tt.csrf, tt.authorization))
			if tt.want == "" {
				if rec.Code != ok {
					t.Fatalf("status %d, want %d; body %s", rec.Code, ok, rec.Body.String())
				}
				if len(denied) != 0 {
					t.Errorf("a request that passed was reported refused: %v", denied)
				}
				return
			}
			if len(denied) != 1 || denied[0] != tt.want {
				t.Errorf("refusals reported %v, want [%s]", denied, tt.want)
			}
			d := checkErrorAnswer(t, rec, http.StatusForbidden, tt.want)
			switch tt.want {
			case refused:
				if !strings.Contains(d.Message, "from another site is refused") {
					t.Errorf("message %q", d.Message)
				}
			case missing:
				if !strings.Contains(d.Message, "X-Meshi-CSRF: 1") || !strings.Contains(d.Message, tt.path) {
					t.Errorf("message %q", d.Message)
				}
			}
		})
	}
}

// The origin of publicURL is trusted, so a proxy that rewrites Host does
// not break the UI's writes from browsers without Fetch Metadata.
func TestCSRFPublicURL(t *testing.T) {
	g := newCSRFGuard(AuthModeToken)
	send := func(site, origin string) int {
		r := csrfRequest(http.MethodPost, "/api/v1/hosts/default/h/actions", site, origin, "1", "")
		r.Host = "meshi.meshi-system.svc:8080"
		rec := httptest.NewRecorder()
		g.wrap(okHandler).ServeHTTP(rec, r)
		return rec.Code
	}
	if got := send("", "https://meshi.example.com"); got != http.StatusForbidden {
		t.Fatalf("rewritten Host before publicURL is set: %d", got)
	}
	if err := g.setPublicURL("https://Meshi.Example.com:443"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		site, origin string
		want         int
	}{
		{"", "https://meshi.example.com", http.StatusNoContent},
		{"same-origin", "https://meshi.example.com", http.StatusNoContent},
		{"", "http://meshi.example.com", http.StatusForbidden},
		{"", "https://meshi.example.com:8443", http.StatusForbidden},
		{"", "https://evil.example", http.StatusForbidden},
		{"cross-site", "https://evil.example", http.StatusForbidden},
	} {
		if got := send(tt.site, tt.origin); got != tt.want {
			t.Errorf("Sec-Fetch-Site %q Origin %q: %d, want %d", tt.site, tt.origin, got, tt.want)
		}
	}
	// A new publicURL replaces the trusted origin.
	if err := g.setPublicURL("http://127.0.0.1:8080"); err != nil {
		t.Fatal(err)
	}
	if got := send("", "https://meshi.example.com"); got != http.StatusForbidden {
		t.Errorf("the old publicURL is still trusted: %d", got)
	}
	if got := send("", "http://127.0.0.1:8080"); got != http.StatusNoContent {
		t.Errorf("the new publicURL is not trusted: %d", got)
	}
	if err := g.setPublicURL(""); err != nil {
		t.Fatal(err)
	}
	if got := send("", "http://127.0.0.1:8080"); got != http.StatusForbidden {
		t.Errorf("an origin is still trusted without publicURL: %d", got)
	}
	if err := g.setPublicURL("ftp://meshi.example.com"); err == nil {
		t.Error("an ftp publicURL was taken")
	}
}

func TestOriginOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://meshi.example.com":          "https://meshi.example.com",
		"https://Meshi.Example.COM:443":      "https://meshi.example.com",
		"https://meshi.example.com:8443":     "https://meshi.example.com:8443",
		"http://127.0.0.1:8080":              "http://127.0.0.1:8080",
		"http://localhost:80":                "http://localhost",
		"http://[::1]:8080":                  "http://[::1]:8080",
		"HTTP://[::1]:80":                    "http://[::1]",
		"https://meshi.example.com/":         "https://meshi.example.com",
		"https://meshi.example.com:443/path": "https://meshi.example.com",
	} {
		got, err := originOf(in)
		if err != nil || got != want {
			t.Errorf("originOf(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "meshi.example.com", "ftp://meshi.example.com", "https://", "://x"} {
		if got, err := originOf(bad); err == nil {
			t.Errorf("originOf(%q) = %q, want an error", bad, got)
		}
	}
}

// A refusal of the CSRF guard is an access.denied in the audit log, as
// other 403s are. The guard runs before authentication, so anyone can
// cause them: per source address the first ten a minute are recorded one
// by one, then their count.
func TestCSRFRefusalsRecorded(t *testing.T) {
	e := newEnv(t)
	send := func(site, origin string) {
		r := csrfRequest(http.MethodPost, "/api/v1/accounts/default/robot-main/sync", site, origin, "", "")
		r.Host = "example.com"
		expectStatus(t, serve(e, r), http.StatusForbidden)
	}
	send("same-origin", "")
	send("cross-site", "https://evil.example")
	denied := e.audit.Named(audit.AccessDenied)
	if len(denied) != 2 {
		t.Fatalf("%d access.denied events, want 2: %+v", len(denied), denied)
	}
	for i, want := range []string{authz.CodeCSRFHeaderMissing, CodeForbidden} {
		d := denied[i]
		if d.Reason != want || d.Outcome != audit.Failure || d.Actor.Name != authz.NameAnonymous ||
			d.Details["method"] != http.MethodPost || d.Details["path"] != "/api/v1/accounts/default/robot-main/sync" ||
			d.Details["status"] != "403" || d.Target == nil || d.Target.Kind != "MeshiAccount" || d.RequestID == "" || d.Source.Address != "192.0.2.1" {
			t.Errorf("access.denied %d: %+v", i, d)
		}
	}

	for range audit.DefaultAggregateLimit + 5 {
		send("same-origin", "")
	}
	if n := len(e.audit.Named(audit.AccessDenied)); n != audit.DefaultAggregateLimit {
		t.Fatalf("%d access.denied events in one minute, want %d", n, audit.DefaultAggregateLimit)
	}
	e.clock.Add(time.Minute)
	e.srv.csrfDenials.Flush(context.Background())
	all := e.audit.Named(audit.AccessDenied)
	if len(all) != audit.DefaultAggregateLimit+1 || all[len(all)-1].Details["count"] != "7" {
		t.Errorf("after the minute: %d events, the last %+v; want one more with count 7", len(all), all[len(all)-1])
	}
}
