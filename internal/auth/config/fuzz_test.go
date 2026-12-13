// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// FuzzAuthConfig: Parse never panics, and a file it accepts keeps every
// rule: each provider restricted, publicURL where needed, user-admin on
// every namespace only. Written back as YAML, an accepted file parses to
// the same configuration.
func FuzzAuthConfig(f *testing.F) {
	for _, seed := range []string{
		"",
		header,
		minimalFile,
		presetFile,
		minimalFile + "users: {inactiveAfter: 0s}\nlocal:\n  enabled: true\n  password: {history: 0}\n  mfa: {required: false}\n",
		minimalFile + "local: {enabled: true, bootstrap: {username: admin}, lockout: {attempts: 20}}\n",
		withProviders(provider("corp", entraOK, "requireMFA: true", "maxAuthAge: 15m")),
		withProviders(provider("x", "entra: {tenantID: common}")),
		withProviders(provider("x", "gitlab: {}")),
		withProviders(provider("x", googleOK, "extraAuthParams: {HD: example.com}")),
		withProviders(provider("x", oidcOK), provider("x", githubOK)),
		minimalFile + "roleBindings: [{name: a, role: user-admin, namespaces: [x], subjects: [{kind: User, name: a}]}]\n",
		minimalFile + "sessions: {idleTimeout: null, maxPerUser: 99}\n",
		minimalFile + "publicURL: https://other.example.com\n",
		header + "publicURL: http://meshi.example.com/path?q#f\n",
		"a: [b\n",
		"- 1\n",
		"{\"apiVersion\": \"auth.meshi.zhurko.de/v1alpha1\", \"kind\": \"AuthConfig\", \"publicURL\": \"https://m.example.com\"}",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := Parse(data)
		if err != nil {
			if err.Error() == "" {
				t.Fatal("an error without a message")
			}
			return
		}
		checkInvariants(t, c)
		out, err := yaml.Marshal(c.File)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		again, err := Parse(out)
		if err != nil {
			t.Fatalf("the accepted file, written back, is refused: %v\n%s", err, out)
		}
		if !reflect.DeepEqual(again.File, c.File) || !reflect.DeepEqual(again.Providers, c.Providers) || !reflect.DeepEqual(again.BelowFloor, c.BelowFloor) {
			t.Fatalf("written back, the file parses differently:\n%s", out)
		}
	})
}

func checkInvariants(t *testing.T, c *Config) {
	t.Helper()
	f := &c.File
	if len(c.SHA256) != 64 {
		t.Errorf("SHA256 %q", c.SHA256)
	}
	if f.PublicURL == "" && (len(f.IdentityProviders) > 0 || f.Local.Enabled || len(f.RoleBindings) > 0) {
		t.Error("providers, local users or bindings without publicURL")
	}
	if len(c.Providers) != len(f.IdentityProviders) {
		t.Fatalf("%d providers resolved of %d", len(c.Providers), len(f.IdentityProviders))
	}
	ids := map[string]bool{}
	for i, p := range c.Providers {
		if p.ID != f.IdentityProviders[i].ID || ids[p.ID] {
			t.Errorf("provider %d: ID %q", i, p.ID)
		}
		ids[p.ID] = true
		if p.ClientID == "" || p.ClientSecretRef.Name == "" || p.ClientSecretRef.Key == "" || p.RedirectURL != f.PublicURL+"/auth/callback/"+p.ID {
			t.Errorf("provider %s: client %+v", p.ID, p)
		}
		var restricted bool
		switch p.Preset {
		case PresetGoogle:
			restricted = len(p.Domains) > 0 && !p.RequireMFA && p.Logout == LogoutLocal
		case PresetGitHub:
			restricted = len(p.Organizations) > 0 && !p.RequireMFA && p.MaxAuthAge == 0 && len(p.RequireACR) == 0 && p.Logout == LogoutLocal
		case PresetEntra:
			restricted = p.TenantID != "" && !slices.Contains([]string{"common", "organizations", "consumers", "9188040d-6c67-4c5b-b112-36a304b66dad"}, p.TenantID)
		case PresetGitLab:
			restricted = p.Issuer != "https://gitlab.com" || len(p.AllowedGroups) > 0
		case PresetOkta, PresetKeycloak, PresetOIDC:
			restricted = len(p.AllowedGroups) > 0 || len(p.AllowedEmailDomains) > 0 || p.RestrictedByProvider
		default:
			t.Errorf("provider %s: preset %q", p.ID, p.Preset)
		}
		if !restricted {
			t.Errorf("provider %s (%s) is not restricted: %+v", p.ID, p.Preset, p)
		}
		if len(p.AllowedEmailDomains) > 0 && !p.EmailVerified {
			t.Errorf("provider %s: email domains without verified email", p.ID)
		}
		for k := range p.ExtraAuthParams {
			if refused(k, p.Preset) {
				t.Errorf("provider %s: extraAuthParams %s", p.ID, k)
			}
		}
	}
	names := map[string]bool{}
	for _, b := range c.Bindings() {
		if names[b.Name] || b.Name == authz.BootstrapBindingName {
			t.Errorf("binding name %q", b.Name)
		}
		names[b.Name] = true
		if !b.Role.Valid() || b.Role == authz.RoleUserAdmin && !slices.Equal(b.Namespaces, []string{"*"}) {
			t.Errorf("binding %s: %s on %v", b.Name, b.Role, b.Namespaces)
		}
		for _, s := range b.Subjects {
			if _, err := c.CheckSubject(s); err != nil {
				t.Errorf("binding %s: %v", b.Name, err)
			}
		}
	}
}

// refused says whether extraAuthParams may not set k.
func refused(k, preset string) bool {
	k = strings.ToLower(k)
	return slices.Contains(refusedAuthParams, k) || preset == PresetGoogle && k == "hd"
}
