// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

func TestNextLink(t *testing.T) {
	cases := map[string]string{
		`<https://api.github.com/user/teams?per_page=100&page=2>; rel="next", <https://api.github.com/user/teams?per_page=100&page=5>; rel="last"`: "https://api.github.com/user/teams?per_page=100&page=2",
		`<https://a.example/1>; rel="prev", <https://a.example/3>; rel="next"`:                                                                     "https://a.example/3",
		`<https://a.example/3>; title="x"; REL="prev next"`:                                                                                        "https://a.example/3",
		`<https://a.example/1>; rel="prev", <https://a.example/9>; rel="last"`:                                                                     "",
		`https://a.example/3; rel="next"`:                                                                                                          "",
		`<https://a.example/3>`:                                                                                                                    "",
		``:                                                                                                                                         "",
		`<https://a.example/3>; rel="nextpage"`:                                                                                                    "",
	}
	for header, want := range cases {
		if got := nextLink(header); got != want {
			t.Errorf("nextLink(%q) = %q, want %q", header, got, want)
		}
	}
}

func TestRateLimitAnswers(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	h := func(kv ...string) http.Header {
		hd := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			hd.Set(kv[i], kv[i+1])
		}
		return hd
	}
	cases := []struct {
		name    string
		a       answer
		limited bool
		wait    time.Duration
		code    string
	}{
		{"primary", answer{status: 403, header: h("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", strconv.FormatInt(now.Add(90*time.Second).Unix(), 10)), now: now}, true, 90 * time.Second, authz.SignInProviderUnavailable},
		{"secondary", answer{status: 403, header: h("Retry-After", "60"), now: now}, true, time.Minute, authz.SignInProviderUnavailable},
		{"429", answer{status: 429, header: h("Retry-After", "5"), now: now}, true, 5 * time.Second, authz.SignInProviderUnavailable},
		{"reset in the past", answer{status: 403, header: h("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1"), now: now}, true, 0, authz.SignInProviderUnavailable},
		{"restricted organization", answer{status: 403, header: h("X-RateLimit-Remaining", "4999"), now: now}, false, 0, authz.SignInProviderError},
		{"not found", answer{status: 404, header: h(), now: now}, false, 0, authz.SignInProviderError},
		{"server error", answer{status: 500, header: h(), now: now}, false, 0, authz.SignInProviderUnavailable},
	}
	for _, tc := range cases {
		if got := tc.a.rateLimited(); got != tc.limited {
			t.Errorf("%s: rateLimited %v", tc.name, got)
		}
		if got := tc.a.retryAfter(); tc.limited && got != tc.wait {
			t.Errorf("%s: retryAfter %v, want %v", tc.name, got, tc.wait)
		}
		if e := tc.a.error("GET /user", "user"); e.Code != tc.code || e.Status != tc.a.status {
			t.Errorf("%s: error %+v", tc.name, e)
		}
	}
}

// api is a GitHub REST API of handlers, for answers the fake does not
// give.
func api(t *testing.T, teams http.HandlerFunc) *Provider {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id": 7, "login": "octo", "name": null, "email": null}`))
	})
	mux.HandleFunc("GET /user/memberships/orgs/{org}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"state": "active", "organization": {"login": "` + r.PathValue("org") + `", "id": 9}}`))
	})
	mux.HandleFunc("GET /user/teams", teams)
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token": "gho_internal", "token_type": "bearer", "scope": "read:org"}`))
	})
	mux.HandleFunc("DELETE /applications/{id}/token", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rp := config.ResolvedProvider{
		ID: "gh", Preset: config.PresetGitHub, ClientID: "app", Scopes: []string{"read:org"},
		Endpoint: oauth2.Endpoint{AuthURL: srv.URL + "/authorize", TokenURL: srv.URL + "/token"},
		APIURL:   srv.URL, Organizations: []string{"example-org"}, Subject: config.SubjectGitHubID,
	}
	p, err := Build(t.Context(), idp.BuildOptions{Provider: &rp, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return p.(*Provider)
}

func TestTeamsOnAnotherHost(t *testing.T) {
	p := api(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", `<https://elsewhere.example/user/teams?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"slug": "ops", "organization": {"login": "example-org"}}, {"slug": "x", "organization": {"login": "other"}}]`))
	})
	id, err := p.Exchange(t.Context(), "code", "verifier", "")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if len(id.Groups) != 2 || id.Groups[1] != "example-org/ops" || id.DisplayName != "octo" || id.Subject != "7" {
		t.Errorf("identity %+v", id)
	}
	if len(id.Warnings) != 1 || !strings.Contains(id.Warnings[0], "another host") {
		t.Errorf("warnings %q", id.Warnings)
	}
}

func TestOversizedAnswer(t *testing.T) {
	p := api(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[" + strings.Repeat(" ", idp.MaxResponseSize) + "]"))
	})
	_, err := p.Exchange(t.Context(), "code", "verifier", "")
	if idp.Code(err) != authz.SignInProviderError || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("error %v", err)
	}
}

func TestUnreadableTeams(t *testing.T) {
	p := api(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"message": "not a list"}`)) })
	_, err := p.Exchange(t.Context(), "code", "verifier", "")
	if idp.Code(err) != authz.SignInProviderError || !strings.Contains(err.Error(), "not the JSON meshi expects") {
		t.Errorf("error %v", err)
	}
}
