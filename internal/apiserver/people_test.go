// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// TestPeopleSetup: the shared admin token hears how people get accounts of
// their own, with a way that works at the address where it is used, and nobody
// else hears of it.
func TestPeopleSetup(t *testing.T) {
	const people, nobody = "publicURL: https://meshi.example.com\nlocal: {enabled: true}\n", "publicURL: https://meshi.example.com\n"
	flag := PeopleSetup{How: PeopleByFlag, Container: true, Replaces: "--sign-in=token"}
	for _, c := range []struct {
		name  string
		setup PeopleSetup
		yaml  string
		host  string
		want  *PeopleSetup
	}{
		{name: "the flag", setup: flag, host: "127.0.0.1:8080", want: &flag},
		{name: "the flag, through a tunnel", setup: flag, host: "localhost:9000", want: &flag},
		{name: "the flag, from another machine", setup: flag, host: "192.0.2.10:8080", want: &PeopleSetup{How: PeopleOverHTTPS}},
		{name: "the flag, under a name", setup: flag, host: "meshi.example.com", want: &PeopleSetup{How: PeopleOverHTTPS}},
		{name: "the chart", setup: PeopleSetup{How: PeopleByChart}, host: "meshi.example.com", want: &PeopleSetup{How: PeopleByChart}},
		{name: "a file without people", setup: PeopleSetup{How: PeopleInFile}, yaml: nobody, host: "meshi.example.com", want: &PeopleSetup{How: PeopleInFile}},
		{name: "people are here", setup: PeopleSetup{How: PeopleInFile}, yaml: people, host: "meshi.example.com", want: &PeopleSetup{How: PeopleHere}},
		{name: "people are here, seen at another address", setup: PeopleSetup{How: PeopleInFile}, yaml: people, host: "localhost:8080", want: &PeopleSetup{How: PeopleHere}},
		{name: "people are here, with settings built in", yaml: people, host: "meshi.example.com", want: &PeopleSetup{How: PeopleHere}},
		{name: "nothing to say", host: "localhost:8080"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts := newTestSessions()
			ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{authz.AllNamespaces}})
			info := func(session, bearer string) (*PeopleSetup, string) {
				t.Helper()
				e := newEnvWith(t, envConfig{opts: func(o *Options) {
					if session != "" {
						withSessions(ts)(o)
					}
					o.People = c.setup
					o.AuthRoutes = []Route{{Method: http.MethodGet, Path: "/api/v1/session", Permission: authz.Authenticated, Handler: okHandler}}
					if c.yaml != "" {
						o.AuthConfig = &testConfig{conf: parseConfig(t, c.yaml)}
					}
				}})
				r := httptest.NewRequest(http.MethodGet, "/api/v1/info", nil)
				r.Host = c.host
				if session != "" {
					r.Header.Set(sessionHeader, session)
				} else {
					r.Header.Set("Authorization", "Bearer "+bearer)
				}
				rec := serve(e, r)
				expectStatus(t, rec, http.StatusOK)
				return decode[Info](t, rec).Auth.People, rec.Body.String()
			}
			got, body := info("", adminToken)
			if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
				t.Errorf("%s, want %+v", body, c.want)
			}
			if _, body := info("", viewerToken); strings.Contains(body, `"people"`) {
				t.Errorf("the viewer token gets %s", body)
			}
			if _, body := info("s-alice", ""); strings.Contains(body, `"people"`) {
				t.Errorf("an admin with an account gets %s", body)
			}
		})
	}
}

// TestPeopleSetupWithoutSignIn: where nobody signs in there is nothing to set
// up.
func TestPeopleSetupWithoutSignIn(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.AuthMode, o.TokensDir = AuthModeNone, ""
		o.People = PeopleSetup{How: PeopleByChart}
		o.AuthConfig = &testConfig{conf: config.Default()}
	}})
	rec := e.do(http.MethodGet, "/api/v1/info", "", nil)
	expectStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), `"people"`) {
		t.Errorf("%s", rec.Body.String())
	}
}
