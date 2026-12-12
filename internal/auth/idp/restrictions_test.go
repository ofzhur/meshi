// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

func TestCheckRestrictions(t *testing.T) {
	oidcP := func(f func(p *config.ResolvedProvider)) *config.ResolvedProvider {
		p := &config.ResolvedProvider{Preset: config.PresetOIDC}
		f(p)
		return p
	}
	githubP := func(f func(p *config.ResolvedProvider)) *config.ResolvedProvider {
		p := &config.ResolvedProvider{Preset: config.PresetGitHub}
		f(p)
		return p
	}
	verified := func(email string) *idp.Identity { return &idp.Identity{Email: email, VerifiedEmail: email} }
	cases := []struct {
		name  string
		p     *config.ResolvedProvider
		id    *idp.Identity
		code  string
		check string // the failed check, or the passed one
	}{
		{"in allowedGroups", oidcP(func(p *config.ResolvedProvider) { p.AllowedGroups = []string{"admins", "users"} }),
			&idp.Identity{Groups: []string{"x", "users"}}, "", "allowed_groups"},
		{"allowedGroups in NFKC", oidcP(func(p *config.ResolvedProvider) { p.AllowedGroups = []string{"ｕｓｅｒｓ"} }),
			&idp.Identity{Groups: []string{"users"}}, "", "allowed_groups"},
		{"allowedGroups with case", oidcP(func(p *config.ResolvedProvider) { p.AllowedGroups = []string{"Users"} }),
			&idp.Identity{Groups: []string{"users"}}, authz.SignInRestricted, "allowed_groups"},
		{"GitHub allowedGroups without case", githubP(func(p *config.ResolvedProvider) { p.AllowedGroups = []string{"Example-Org"} }),
			&idp.Identity{Groups: []string{"example-org"}}, "", "allowed_groups"},
		{"no group", oidcP(func(p *config.ResolvedProvider) { p.AllowedGroups = []string{"users"} }),
			&idp.Identity{}, authz.SignInRestricted, "allowed_groups"},
		{"email domain", oidcP(func(p *config.ResolvedProvider) { p.AllowedEmailDomains = []string{"example.com"} }),
			verified("alice@Example.COM"), "", "allowed_email_domains"},
		{"email of a subdomain", oidcP(func(p *config.ResolvedProvider) { p.AllowedEmailDomains = []string{"example.com"} }),
			verified("alice@eu.example.com"), authz.SignInRestricted, "allowed_email_domains"},
		{"email with two @", oidcP(func(p *config.ResolvedProvider) { p.AllowedEmailDomains = []string{"example.com"} }),
			verified("alice@example.com@evil.example"), authz.SignInRestricted, "allowed_email_domains"},
		{"unverified email", oidcP(func(p *config.ResolvedProvider) { p.AllowedEmailDomains = []string{"example.com"} }),
			&idp.Identity{Email: "alice@example.com"}, authz.SignInEmailUnverified, "allowed_email_domains"},
		{"no email", oidcP(func(p *config.ResolvedProvider) { p.AllowedEmailDomains = []string{"example.com"} }),
			&idp.Identity{}, authz.SignInRestricted, "allowed_email_domains"},
		{"a team", githubP(func(p *config.ResolvedProvider) { p.Teams = []string{"Org/Ops"} }),
			&idp.Identity{Groups: []string{"org", "org/ops"}}, "", "teams"},
		{"no team", githubP(func(p *config.ResolvedProvider) { p.Teams = []string{"org/ops"} }),
			&idp.Identity{Groups: []string{"org", "org/dev"}}, authz.SignInRestricted, "teams"},
		{"restricted by the provider", oidcP(func(p *config.ResolvedProvider) { p.RestrictedByProvider = true }),
			&idp.Identity{}, "", "restricted_by_provider"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := idp.CheckRestrictions(tc.p, tc.id)
			if tc.code == "" {
				if e != nil {
					t.Fatalf("refused: %v", e)
				}
				if len(tc.id.Checks) != 1 || tc.id.Checks[0].Name != tc.check || !tc.id.Checks[0].Passed {
					t.Errorf("checks %+v", tc.id.Checks)
				}
				return
			}
			if e == nil || e.Code != tc.code || e.Check != tc.check {
				t.Fatalf("error %v, want %s at %s", e, tc.code, tc.check)
			}
		})
	}

	t.Run("every restriction is recorded; the first failure is the error", func(t *testing.T) {
		p := &config.ResolvedProvider{Preset: config.PresetOIDC, AllowedGroups: []string{"users"}, AllowedEmailDomains: []string{"example.com"}}
		id := &idp.Identity{Groups: []string{"other"}, Email: "a@example.net", VerifiedEmail: "a@example.net"}
		e := idp.CheckRestrictions(p, id)
		if e == nil || e.Check != "allowed_groups" || len(id.Checks) != 2 || id.Checks[1].Passed {
			t.Errorf("error %v, checks %+v", e, id.Checks)
		}
	})

	t.Run("long lists in details", func(t *testing.T) {
		var groups []string
		for i := range 40 {
			groups = append(groups, fmt.Sprintf("group-%02d", i))
		}
		id := &idp.Identity{}
		e := idp.CheckRestrictions(&config.ResolvedProvider{AllowedGroups: groups}, id)
		if e == nil || !strings.Contains(e.Message, "group-09 and 30 more]") || strings.Contains(e.Message, "group-10") {
			t.Errorf("message %q", e.Message)
		}
	})
}

func TestContainsFoldAndList(t *testing.T) {
	if !idp.ContainsFold([]string{"Example.com"}, "EXAMPLE.COM") || idp.ContainsFold(nil, "x") {
		t.Error("ContainsFold")
	}
	if got := idp.List([]string{"a", "b"}); got != "[a, b]" {
		t.Errorf("List = %q", got)
	}
}
