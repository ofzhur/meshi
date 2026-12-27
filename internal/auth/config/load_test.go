// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

const header = "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\n"

// minimalFile turns sessions on and nothing else.
const minimalFile = header + "publicURL: https://meshi.example.com\n"

// presetFile has one provider of every preset, and bindings for them.
const presetFile = header + `publicURL: https://Meshi.Example.com/
allowedHosts: [Meshi.Internal.Example.com, 10.1.2.3]
trustedProxies: [10.0.0.0/8, 192.168.1.7, "fd00::1/64"]
local:
  enabled: true
identityProviders:
  - id: google
    google: {domains: [Example.com]}
    clientID: 1234-abc.apps.googleusercontent.com
    clientSecretRef: {name: meshi-idp-google, key: client-secret}
    clientSecretExpires: "2027-06-30"
    extraAuthParams: {prompt: select_account}
  - id: github
    github: {organizations: [example], teams: [example/platform]}
    clientID: Ov23li0123456789abcd
    clientSecretRef: {name: meshi-idp-github, key: client-secret}
    extraScopes: [user:email, read:org]
  - id: ghes
    github: {url: "https://github.example.com/", organizations: [example]}
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: ghecom
    github: {url: "https://acme.ghe.com", organizations: [acme]}
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: corp
    displayName: Example Corp
    entra: {tenantID: 5B1D7C2A-3E4F-4A6B-8C9D-0E1F2A3B4C5D, groupsFrom: both}
    clientID: 6731de76-14a6-49ae-97bc-6eba6914391e
    clientSecretRef: {name: meshi-idp-corp, key: client-secret}
    maxAuthAge: 15m
  - id: gov
    entra: {tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d, cloud: usgov, groupsFrom: roles}
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: cn
    entra: {tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d, cloud: china}
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: gitlab
    gitlab: {groups: [platform/infra]}
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: selfgitlab
    gitlab: {url: "https://gitlab.example.com", groupsFrom: idToken}
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: okta
    okta: {domain: Example.okta.com, allowedGroups: [meshi]}
    clientID: c
    clientSecretRef: {name: s, key: k}
    requireMFA: true
    requireACR: [phr]
    logout: provider
  - id: oktaorg
    okta: {domain: example.okta.com, authorizationServer: "", restrictedByProvider: true}
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: keycloak
    keycloak: {url: "https://sso.example.com/", realm: platform, restrictedByProvider: true}
    clientID: meshi
    clientSecretRef: {name: s, key: k}
    caFile: /etc/meshi/auth-ca/keycloak/ca.crt
  - id: auth0
    oidc:
      issuer: https://example.eu.auth0.com/
      emailVerified: required
      groupsClaim: https://meshi.example.com/groups
      allowedEmailDomains: [Example.com]
    clientID: c
    clientSecretRef: {name: s, key: k}
  - id: dex
    oidc: {issuer: "http://127.0.0.1:5556/dex", usernameClaim: name, restrictedByProvider: true}
    clientID: c
    clientSecretRef: {name: s, key: k}
roleBindings:
  - name: platform-admins
    role: admin
    namespaces: ["*"]
    subjects:
      - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
      - {kind: Group, provider: github, name: example/platform}
      - {kind: Email, provider: google, name: alice@example.com}
      - {kind: Email, provider: auth0, name: bob@example.com}
      - {kind: Subject, provider: github, name: "12345"}
      - {kind: User, name: alice}
  - name: managers
    role: user-admin
    namespaces: ["*"]
    subjects:
      - {kind: Group, provider: keycloak, name: /meshi-admins}
`

func mustParse(t *testing.T, doc string) *Config {
	t.Helper()
	c, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return c
}

func TestDefaults(t *testing.T) {
	c := mustParse(t, minimalFile)
	f := c.File
	if f.PublicURL != "https://meshi.example.com" || !c.SessionsEnabled() || !c.UISignIn() || !c.MFARequired() {
		t.Errorf("publicURL %q, sessions %v, uiSignIn %v, mfa %v", f.PublicURL, c.SessionsEnabled(), c.UISignIn(), c.MFARequired())
	}
	want := Default().File
	want.PublicURL = f.PublicURL
	if !reflect.DeepEqual(f, want) {
		t.Errorf("defaults differ:\n%+v\nwant\n%+v", f, want)
	}
	d := Default().File
	for _, tc := range []struct {
		name      string
		got, want any
	}{
		{"idleTimeout", d.Sessions.IdleTimeout.Duration, DefaultIdleTimeout},
		{"absoluteTimeout", d.Sessions.AbsoluteTimeout.Duration, DefaultAbsoluteTimeout},
		{"maxPerUser", d.Sessions.MaxPerUser, int32(DefaultMaxPerUser)},
		{"keyRotationInterval", d.Sessions.KeyRotationInterval.Duration, DefaultKeyRotationInterval},
		{"codeValidFor", d.Sessions.CodeValidFor.Duration, DefaultCodeValidFor},
		{"inactiveAfter", d.Users.InactiveAfter.Duration, DefaultInactiveAfter},
		{"failuresPerAddress", d.Throttle.FailuresPerAddress, int32(DefaultFailuresPerAddress)},
		{"mfa.required", *d.Local.MFA.Required, DefaultMFARequired},
		{"minLength", d.Local.Password.MinLength, int32(DefaultMinLength)},
		{"maxLength", d.Local.Password.MaxLength, int32(DefaultMaxLength)},
		{"composition", d.Local.Password.Composition, DefaultComposition},
		{"history", d.Local.Password.History, int32(DefaultHistory)},
		{"maxAge", d.Local.Password.MaxAge.Duration, DefaultMaxAge},
		{"temporaryLifetime", d.Local.Password.TemporaryLifetime.Duration, DefaultTemporaryLifetime},
		{"lockout.attempts", d.Local.Lockout.Attempts, int32(DefaultLockoutAttempts)},
		{"lockout.duration", d.Local.Lockout.Duration.Duration, DefaultLockoutDuration},
		{"hash", d.Local.Hash.Algorithm, DefaultHashAlgorithm},
		{"uiSignIn", *d.Tokens.UISignIn, DefaultUISignIn},
		{"terminal.enabled", d.Terminal.Enabled, false},
		{"terminal.maxDuration", d.Terminal.MaxDuration.Duration, DefaultTerminalMaxDuration},
		{"terminal.idleTimeout", d.Terminal.IdleTimeout.Duration, DefaultIdleTimeout},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("default %s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if Default().SessionsEnabled() || Default().TerminalsEnabled() || c.TerminalsEnabled() || len(Default().BelowFloor) != 0 {
		t.Error("Default turns sessions or terminals on, or warns")
	}
}

// TestExplicitZero: a setting given as 0 keeps it, where 0 is in range,
// and is refused where it is not; it is never taken for the default.
// TestEmptyListsLeftOut: an empty list or map the file may leave out
// parses as left out, so the file written back parses the same (the
// fuzz target found "roleBindings: []"). Lists the file must have stay.
func TestEmptyListsLeftOut(t *testing.T) {
	c, err := Parse([]byte(withProviders(provider("x", oidcOK, "extraScopes: []", "requireACR: []", "extraAuthParams: {}")) +
		"allowedHosts: []\ntrustedProxies: []\nroleBindings: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	f := c.File
	if f.AllowedHosts != nil || f.TrustedProxies != nil || f.RoleBindings != nil {
		t.Errorf("allowedHosts %#v, trustedProxies %#v, roleBindings %#v", f.AllowedHosts, f.TrustedProxies, f.RoleBindings)
	}
	p := f.IdentityProviders[0]
	if p.ExtraScopes != nil || p.RequireACR != nil || p.ExtraAuthParams != nil {
		t.Errorf("extraScopes %#v, requireACR %#v, extraAuthParams %#v", p.ExtraScopes, p.RequireACR, p.ExtraAuthParams)
	}
	if p.OIDC == nil || len(p.OIDC.AllowedGroups) != 1 {
		t.Errorf("oidc %+v", p.OIDC)
	}
	// identityProviders: [] is no providers
	if c, err := Parse([]byte(minimalFile + "identityProviders: []\n")); err != nil {
		t.Errorf("identityProviders: []: %v", err)
	} else if c.File.IdentityProviders != nil {
		t.Errorf("identityProviders: [] parses to %#v", c.File.IdentityProviders)
	}
	// a list the file must have keeps its emptiness, and is refused
	if _, err := Parse([]byte(withProviders(provider("x", "google: {domains: []}")))); err == nil {
		t.Error("google with domains: [] is accepted")
	}
}

func TestExplicitZero(t *testing.T) {
	c := mustParse(t, minimalFile+"users: {inactiveAfter: 0s}\nlocal:\n  enabled: true\n  password: {history: 0, maxAge: 0s}\n  mfa: {required: false}\ntokens: {uiSignIn: false}\n")
	if c.File.Users.InactiveAfter.Duration != 0 || c.File.Local.Password.History != 0 || c.MFARequired() || c.UISignIn() {
		t.Errorf("zero values lost: %+v %+v", c.File.Users, c.File.Local)
	}
	for _, doc := range []string{
		"local: {lockout: {attempts: 0}}\n",
		"sessions: {maxPerUser: 0}\n",
		"sessions: {idleTimeout: 0s}\n",
		"throttle: {failuresPerAddress: 0}\n",
		"local: {password: {minLength: 0}}\n",
		"local: {password: {composition: \"\"}}\n",
	} {
		if _, err := Parse([]byte(minimalFile + doc)); err == nil {
			t.Errorf("%q accepted", doc)
		}
	}
	// null is no value.
	c = mustParse(t, minimalFile+"sessions: {idleTimeout: null, maxPerUser: null}\nlocal:\n  lockout:\n    duration:\n")
	if c.File.Sessions.IdleTimeout.Duration != DefaultIdleTimeout || c.File.Sessions.MaxPerUser != DefaultMaxPerUser || c.File.Local.Lockout.Duration.Duration != DefaultLockoutDuration {
		t.Errorf("null values: %+v %+v", c.File.Sessions, c.File.Local.Lockout)
	}
	// An unknown field is refused, null or not.
	if _, err := Parse([]byte(minimalFile + "sessions: {idleTimout: null}\n")); err == nil {
		t.Error("an unknown field set to null accepted")
	}
}

func TestPublicURL(t *testing.T) {
	for _, tc := range []struct {
		url, want, err string
	}{
		{"https://meshi.example.com", "https://meshi.example.com", ""},
		{"https://meshi.example.com/", "https://meshi.example.com", ""},
		{"https://Meshi.Example.COM:8443", "https://meshi.example.com:8443", ""},
		{"http://localhost:5173", "http://localhost:5173", ""},
		{"http://127.0.0.1:18081/", "http://127.0.0.1:18081", ""},
		{"http://[::1]:8080", "http://[::1]:8080", ""},
		{"http://meshi.example.com", "", "is not https"},
		{"http://10.0.0.1", "", "is not https"},
		{"ftp://meshi.example.com", "", "is not https"},
		{"meshi.example.com", "", "is not https"},
		{"https://meshi.example.com/meshi", "", "has a path"},
		{"https://meshi.example.com/?a=b", "", "has a query"},
		{"https://meshi.example.com?", "", "has a query"},
		{"https://meshi.example.com/#top", "", "has a fragment"},
		{"https://user@meshi.example.com", "", "has a user name"},
		{"https://", "", "has no host"},
		{"https://meshi.example.com:99999", "", "invalid port"},
		{"https://meshi example.com", "", "is not a URL"},
	} {
		c, err := Parse([]byte(header + fmt.Sprintf("publicURL: %q\n", tc.url)))
		switch {
		case tc.err == "" && err != nil:
			t.Errorf("%s: %v", tc.url, err)
		case tc.err == "" && c.File.PublicURL != tc.want:
			t.Errorf("%s: publicURL %q, want %q", tc.url, c.File.PublicURL, tc.want)
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("%s: %v, want an error with %q", tc.url, err, tc.err)
		}
	}
}

// provider renders one identity provider with its preset block.
func provider(id, preset string, extra ...string) string {
	s := fmt.Sprintf("  - id: %s\n    %s\n    clientID: c\n    clientSecretRef: {name: s, key: k}\n", id, preset)
	for _, e := range extra {
		s += "    " + e + "\n"
	}
	return s
}

func withProviders(ps ...string) string {
	return minimalFile + "identityProviders:\n" + strings.Join(ps, "")
}

const (
	googleOK   = "google: {domains: [example.com]}"
	githubOK   = "github: {organizations: [example]}"
	entraOK    = "entra: {tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d}"
	gitlabOK   = "gitlab: {groups: [platform]}"
	oktaOK     = "okta: {domain: example.okta.com, allowedGroups: [meshi]}"
	keycloakOK = "keycloak: {url: https://sso.example.com, realm: r, allowedGroups: [/meshi]}"
	oidcOK     = "oidc: {issuer: https://idp.example.com, allowedGroups: [meshi]}"
)

var presetsOK = map[string]string{
	PresetGoogle: googleOK, PresetGitHub: githubOK, PresetEntra: entraOK, PresetGitLab: gitlabOK,
	PresetOkta: oktaOK, PresetKeycloak: keycloakOK, PresetOIDC: oidcOK,
}

// TestRefusals: every refusal of section 7.2, each preset's required
// restriction, and the ranges of section 6.1.
func TestRefusals(t *testing.T) {
	cases := map[string]struct{ doc, want string }{
		// The file.
		"apiVersion":         {"apiVersion: v1\nkind: AuthConfig\n", "apiVersion"},
		"kind":               {"apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: Config\n", "kind"},
		"no apiVersion":      {"kind: AuthConfig\n", "apiVersion"},
		"empty file":         {"", "not a mapping"},
		"a list":             {"- a\n- b\n", "not a mapping"},
		"a scalar":           {"hello\n", "not a mapping"},
		"not YAML":           {"a: [b\n", "not valid YAML"},
		"unknown field":      {minimalFile + "publicUrl: https://x.example.com\n", "unknown field"},
		"field case":         {minimalFile + "Sessions: {}\n", "unknown field"},
		"duplicate key":      {minimalFile + "publicURL: https://x.example.com\n", "already set"},
		"wrong type":         {minimalFile + "sessions: {maxPerUser: many}\n", "maxPerUser"},
		"bad duration":       {minimalFile + "sessions: {idleTimeout: 15 minutes}\n", "sessions.idleTimeout: 15 minutes is not a duration"},
		"duration a number":  {minimalFile + "local: {lockout: {duration: 900}}\n", "local.lockout.duration: 900 is not a duration"},
		"maxAuthAge invalid": {withProviders(provider("x", oidcOK, "maxAuthAge: soon")), "identityProviders[0].maxAuthAge: soon is not a duration"},
		"caConfigMap (Helm)": {withProviders(provider("k", keycloakOK, "caConfigMap: {name: ca, key: ca.crt}")), "unknown field"},

		// What needs publicURL.
		"providers without publicURL": {header + "identityProviders:\n" + provider("g", googleOK), "identity providers need publicURL"},
		"local without publicURL":     {header + "local: {enabled: true}\n", "local users need publicURL"},
		"bindings without publicURL":  {header + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: User, name: a}]}]\n", "role bindings need publicURL"},

		// Hosts and proxies.
		"allowedHosts with scheme":  {minimalFile + "allowedHosts: [https://meshi.example.com]\n", "allowedHosts[0]"},
		"allowedHosts with port":    {minimalFile + "allowedHosts: [meshi.example.com:443]\n", "allowedHosts[0]"},
		"trustedProxies not a CIDR": {minimalFile + "trustedProxies: [ingress]\n", "trustedProxies[0]"},
		"trustedProxies zone":       {minimalFile + "trustedProxies: [\"fe80::1%eth0\"]\n", "trustedProxies[0]"},
		"trustedProxies mixed":      {minimalFile + "trustedProxies: [\"::ffff:0.0.0.0/80\"]\n", "mixes IPv4 and IPv6"},
		"allowedHosts zone":         {minimalFile + "allowedHosts: [\"fe80::1%eth0\"]\n", "IPv6 zone"},

		// Providers in general.
		"no preset":            {withProviders("  - id: x\n    clientID: c\n    clientSecretRef: {name: s, key: k}\n"), "exactly one of"},
		"two presets":          {withProviders(provider("x", googleOK, githubOK)), "exactly one of"},
		"two providers one ID": {withProviders(provider("x", googleOK), provider("x", githubOK)), "a second provider with the ID x"},
		"ID empty":             {withProviders(provider("", googleOK)), ".id: is empty"},
		"ID not a label":       {withProviders(provider("Corp", googleOK)), "not a lower-case DNS label"},
		"ID too long":          {withProviders(provider(strings.Repeat("a", 33), googleOK)), "at most 32"},
		"no clientID":          {withProviders("  - id: x\n    " + googleOK + "\n    clientSecretRef: {name: s, key: k}\n"), "clientID: is empty"},
		"clientID with space":  {withProviders("  - id: x\n    " + googleOK + "\n    clientID: a b\n    clientSecretRef: {name: s, key: k}\n"), "clientID: contains a space"},
		"no clientSecretRef":   {withProviders("  - id: x\n    " + googleOK + "\n    clientID: c\n"), "clientSecretRef.name: is empty"},
		"bad secret name":      {withProviders("  - id: x\n    " + googleOK + "\n    clientID: c\n    clientSecretRef: {name: My_Secret, key: k}\n"), "is not a Secret name"},
		"no secret key":        {withProviders("  - id: x\n    " + googleOK + "\n    clientID: c\n    clientSecretRef: {name: s}\n"), "clientSecretRef.key: is empty"},
		"bad secret key":       {withProviders("  - id: x\n    " + googleOK + "\n    clientID: c\n    clientSecretRef: {name: s, key: \"a b\"}\n"), "is not a key"},
		"bad expiry date":      {withProviders(provider("x", googleOK, `clientSecretExpires: "30.06.2027"`)), "is not a date"},
		"long displayName":     {withProviders(provider("x", googleOK, "displayName: "+strings.Repeat("d", 65))), "at most 64"},
		"bad logout":           {withProviders(provider("x", oidcOK, "logout: everywhere")), "logout"},
		"extraScopes space":    {withProviders(provider("x", oidcOK, `extraScopes: ["a b"]`)), "is not a scope"},
		"caFile relative":      {withProviders(provider("x", oidcOK, "caFile: ca.crt")), "clean absolute path"},
		"negative maxAuthAge":  {withProviders(provider("x", oidcOK, "maxAuthAge: -1m")), "negative"},
		"empty requireACR":     {withProviders(provider("x", oidcOK, `requireACR: [""]`)), "requireACR[0]"},

		// Per preset.
		"requireMFA on google":         {withProviders(provider("x", googleOK, "requireMFA: true")), "requireMFA: is refused for google"},
		"requireMFA on github":         {withProviders(provider("x", githubOK, "requireMFA: true")), "requireMFA: is refused for github"},
		"logout provider on google":    {withProviders(provider("x", googleOK, "logout: provider")), "logout: provider: is refused for google"},
		"logout provider on github":    {withProviders(provider("x", githubOK, "logout: provider")), "logout: provider: is refused for github"},
		"maxAuthAge on github":         {withProviders(provider("x", githubOK, "maxAuthAge: 15m")), "maxAuthAge: is refused for github"},
		"requireACR on github":         {withProviders(provider("x", githubOK, "requireACR: [x]")), "requireACR: is refused for github"},
		"google without domains":       {withProviders(provider("x", "google: {domains: []}")), "google.domains: is empty"},
		"google domain invalid":        {withProviders(provider("x", "google: {domains: [example]}")), "is not a domain"},
		"github without organizations": {withProviders(provider("x", "github: {}")), "github.organizations: is empty"},
		"github bad organization":      {withProviders(provider("x", "github: {organizations: [a/b]}")), "not an organization name"},
		"github bad team":              {withProviders(provider("x", "github: {organizations: [a], teams: [platform]}")), "is not org/team-slug"},
		"github http url":              {withProviders(provider("x", "github: {url: http://github.example.com, organizations: [a]}")), "is not https"},
		"github bad apiURL":            {withProviders(provider("x", "github: {apiURL: http://api.example.com, organizations: [a]}")), "github.apiURL"},
		"entra without tenant":         {withProviders(provider("x", "entra: {}")), "tenantID: is empty"},
		"entra common":                 {withProviders(provider("x", "entra: {tenantID: common}")), "admits accounts of every tenant"},
		"entra organizations":          {withProviders(provider("x", "entra: {tenantID: Organizations}")), "admits accounts of every tenant"},
		"entra consumers":              {withProviders(provider("x", "entra: {tenantID: consumers}")), "admits accounts of every tenant"},
		"entra consumer tenant":        {withProviders(provider("x", "entra: {tenantID: 9188040D-6C67-4C5B-B112-36A304B66DAD}")), "personal Microsoft accounts"},
		"entra not a GUID":             {withProviders(provider("x", "entra: {tenantID: contoso.onmicrosoft.com}")), "is not a GUID"},
		"entra bad cloud":              {withProviders(provider("x", "entra: {tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d, cloud: germany}")), "entra.cloud"},
		"entra bad groupsFrom":         {withProviders(provider("x", "entra: {tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d, groupsFrom: all}")), "entra.groupsFrom"},
		"gitlab.com without groups":    {withProviders(provider("x", "gitlab: {}")), "on gitlab.com, name the groups"},
		"gitlab bad groupsFrom":        {withProviders(provider("x", "gitlab: {groups: [a], groupsFrom: both}")), "gitlab.groupsFrom"},
		"okta unrestricted":            {withProviders(provider("x", "okta: {domain: example.okta.com}")), "anyone with an account there could sign in"},
		"okta domain with scheme":      {withProviders(provider("x", "okta: {domain: https://example.okta.com, restrictedByProvider: true}")), "is not a host name"},
		"okta bad server":              {withProviders(provider("x", "okta: {domain: example.okta.com, authorizationServer: a/b, restrictedByProvider: true}")), "authorization server"},
		"keycloak unrestricted":        {withProviders(provider("x", "keycloak: {url: https://sso.example.com, realm: r}")), "anyone with an account there could sign in"},
		"keycloak without realm":       {withProviders(provider("x", "keycloak: {url: https://sso.example.com, restrictedByProvider: true}")), "is not a realm name"},
		"keycloak url with realm":      {withProviders(provider("x", "keycloak: {url: https://sso.example.com/realms/r, realm: r, restrictedByProvider: true}")), "names a realm"},
		"oidc unrestricted":            {withProviders(provider("x", "oidc: {issuer: https://idp.example.com}")), "allowedGroups or allowedEmailDomains"},
		"oidc empty group":             {withProviders(provider("x", `oidc: {issuer: https://idp.example.com, allowedGroups: [""]}`)), "allowedGroups[0]: is empty"},
		"oidc http issuer":             {withProviders(provider("x", "oidc: {issuer: http://idp.example.com, restrictedByProvider: true}")), "is not https"},
		"oidc bad emailVerified":       {withProviders(provider("x", "oidc: {issuer: https://idp.example.com, emailVerified: yes, restrictedByProvider: true}")), "oidc.emailVerified"},
		"oidc email domains unverified": {withProviders(provider("x", "oidc: {issuer: https://idp.example.com, allowedEmailDomains: [example.com]}")),
			"needs emailVerified: required"},
		"google hd in extraAuthParams": {withProviders(provider("x", googleOK, "extraAuthParams: {hd: example.com}")), "hd is set by meshi"},

		// Bindings.
		"binding unknown provider":   {minimalFile + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: Group, provider: nope, name: g}]}]\n", `provider "nope" is not in identityProviders`},
		"user-admin with namespaces": {minimalFile + "roleBindings: [{name: a, role: user-admin, namespaces: [x], subjects: [{kind: User, name: a}]}]\n", `namespaces must be ["*"]`},
		"binding bad role":           {minimalFile + "roleBindings: [{name: a, role: owner, namespaces: [x], subjects: [{kind: User, name: a}]}]\n", "is not viewer, operator, admin or user-admin"},
		"binding bootstrap":          {minimalFile + "roleBindings: [{name: bootstrap, role: viewer, namespaces: [x], subjects: [{kind: User, name: a}]}]\n", "is reserved"},
		"binding twice": {minimalFile + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: User, name: a}]}, {name: a, role: viewer, namespaces: [z], subjects: [{kind: User, name: b}]}]\n",
			"a second binding named a"},
		"binding user with provider": {minimalFile + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: User, provider: p, name: a}]}]\n", "has no provider"},
		"Email on entra": {withProviders(provider("corp", entraOK)) + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: Email, provider: corp, name: a@example.com}]}]\n",
			"Email bindings are refused: provider corp (entra)"},
		"Email on github": {withProviders(provider("gh", githubOK)) + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: Email, provider: gh, name: a@example.com}]}]\n",
			"Email bindings are refused: provider gh (github)"},
		"Email on oidc ignore": {withProviders(provider("o", oidcOK)) + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: Email, provider: o, name: a@example.com}]}]\n",
			"emailVerified: ignore"},
		"Group on google": {withProviders(provider("g", googleOK)) + "roleBindings: [{name: a, role: viewer, namespaces: [x], subjects: [{kind: Group, provider: g, name: admins}]}]\n",
			"sends no groups"},

		// Local users.
		"bootstrap without local": {minimalFile + "local: {bootstrap: {username: alice}}\n", "set local.enabled"},
		"bootstrap bad name":      {minimalFile + "local: {enabled: true, bootstrap: {username: Alice}}\n", "is not a user name"},
		"bad composition":         {minimalFile + "local: {password: {composition: upper-lower}}\n", "local.password.composition"},
		"bad hash":                {minimalFile + "local: {hash: {algorithm: bcrypt}}\n", "local.hash.algorithm"},
	}
	// Every parameter of the refuse list, in any case.
	for _, k := range refusedAuthParams {
		cases["extraAuthParams "+k] = struct{ doc, want string }{withProviders(provider("x", oidcOK, fmt.Sprintf("extraAuthParams: {%s: x}", strings.ToUpper(k)))), "is set by meshi"}
	}
	// Ranges: one below, one above.
	ranges := []struct{ path, below, above string }{
		{"sessions.idleTimeout", "59s", "8h1s"},
		{"sessions.absoluteTimeout", "14m", "24h1s"},
		{"sessions.maxPerUser", "0", "51"},
		{"sessions.keyRotationInterval", "23h", "8761h"},
		{"sessions.codeValidFor", "14m", "61m"},
		{"users.inactiveAfter", "167h", "8761h"},
		{"throttle.failuresPerAddress", "4", "1001"},
		{"local.password.minLength", "7", "65"},
		{"local.password.maxLength", "63", "1025"},
		{"local.password.history", "-1", "25"},
		{"local.password.maxAge", "23h", "8761h"},
		{"local.password.temporaryLifetime", "59m", "169h"},
		{"local.lockout.attempts", "0", "101"},
		{"local.lockout.duration", "59s", "24h1m"},
		{"terminal.maxDuration", "4m59s", "24h1s"},
		{"terminal.idleTimeout", "59s", "8h1s"},
	}
	for _, r := range ranges {
		for _, v := range []string{r.below, r.above} {
			cases["range "+r.path+"="+v] = struct{ doc, want string }{minimalFile + nested(r.path, v), r.path + ": "}
		}
	}
	for name, tc := range cases {
		_, err := Parse([]byte(tc.doc))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v\nwant it to say %q", name, err, tc.want)
		}
	}
	// The edges of each range are accepted.
	edges := []struct{ path, min, max string }{
		{"sessions.idleTimeout", "1m", "8h"},
		{"sessions.absoluteTimeout", "15m", "24h"},
		{"sessions.maxPerUser", "1", "50"},
		{"sessions.keyRotationInterval", "24h", "8760h"},
		{"sessions.codeValidFor", "15m", "1h"},
		{"users.inactiveAfter", "168h", "8760h"},
		{"throttle.failuresPerAddress", "5", "1000"},
		{"local.password.minLength", "8", "64"},
		{"local.password.maxLength", "64", "1024"},
		{"local.password.history", "0", "24"},
		{"local.password.maxAge", "24h", "8760h"},
		{"local.password.temporaryLifetime", "1h", "168h"},
		{"local.lockout.attempts", "1", "100"},
		{"local.lockout.duration", "1m", "24h"},
		{"terminal.maxDuration", "5m", "24h"},
		{"terminal.idleTimeout", "1m", "8h"},
	}
	for _, e := range edges {
		for _, v := range []string{e.min, e.max} {
			if _, err := Parse([]byte(minimalFile + nested(e.path, v))); err != nil {
				t.Errorf("%s=%s refused: %v", e.path, v, err)
			}
		}
	}
}

// nested renders path=value as nested YAML.
func nested(path, value string) string {
	parts := strings.Split(path, ".")
	var b strings.Builder
	for i, p := range parts {
		b.WriteString(strings.Repeat("  ", i) + p + ":")
		if i == len(parts)-1 {
			b.WriteString(" " + value)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// TestEveryProblemListed: one error lists every problem of the file.
func TestEveryProblemListed(t *testing.T) {
	_, err := Parse([]byte(header + "publicURL: http://meshi.example.com\nsessions: {maxPerUser: 99}\nlocal: {lockout: {attempts: 0}}\n"))
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"publicURL", "sessions.maxPerUser", "local.lockout.attempts"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q not in %v", want, err)
		}
	}
}

func TestEveryPresetAccepted(t *testing.T) {
	for preset, block := range presetsOK {
		c, err := Parse([]byte(withProviders(provider("p", block))))
		if err != nil {
			t.Errorf("%s: %v", preset, err)
			continue
		}
		if p, ok := c.Provider("p"); !ok || p.Preset != preset {
			t.Errorf("%s: resolved as %+v", preset, p)
		}
	}
	// Self-managed GitLab needs no groups; allowed parameters pass.
	mustParse(t, withProviders(provider("x", "gitlab: {url: https://gitlab.example.com}")))
	mustParse(t, withProviders(provider("x", oidcOK, "extraAuthParams: {prompt: login, login_hint: a, domain_hint: example.com}")))
	mustParse(t, withProviders(provider("x", oktaOK, "extraAuthParams: {hd: example.com}")))
}

// TestTrustedProxiesAsTheFlag checks that trustedProxies come back in the
// form the API server's --trusted-proxies reads: IPv4 ranges written as
// IPv6 as IPv4, an address alone as its /32 or /128.
func TestTrustedProxiesAsTheFlag(t *testing.T) {
	c := mustParse(t, minimalFile+`trustedProxies: ["::ffff:10.0.0.0/104", "::ffff:192.0.2.1", "2001:db8::1"]`+"\n")
	want := []string{"10.0.0.0/8", "192.0.2.1/32", "2001:db8::1/128"}
	if !slices.Equal(c.File.TrustedProxies, want) {
		t.Errorf("trustedProxies %v, want %v", c.File.TrustedProxies, want)
	}
}

func TestPresets(t *testing.T) {
	c := mustParse(t, presetFile)
	f := c.File
	if f.PublicURL != "https://meshi.example.com" {
		t.Errorf("publicURL %q", f.PublicURL)
	}
	if !slices.Equal(f.AllowedHosts, []string{"meshi.internal.example.com", "10.1.2.3"}) {
		t.Errorf("allowedHosts %v", f.AllowedHosts)
	}
	if !slices.Equal(f.TrustedProxies, []string{"10.0.0.0/8", "192.168.1.7/32", "fd00::/64"}) {
		t.Errorf("trustedProxies %v", f.TrustedProxies)
	}
	get := func(id string) ResolvedProvider {
		p, ok := c.Provider(id)
		if !ok {
			t.Fatalf("no provider %s", id)
		}
		return *p
	}
	oidcScopes := []string{"openid", "profile", "email"}

	g := get("google")
	if g.Issuer != "https://accounts.google.com" || g.Icon != IconGoogle || g.DisplayName != "Google" || !g.EmailVerified ||
		g.GroupsClaim != "" || !slices.Equal(g.Domains, []string{"example.com"}) || !slices.Equal(g.Scopes, oidcScopes) ||
		g.RedirectURL != "https://meshi.example.com/auth/callback/google" || g.Subject != SubjectSub || g.Logout != LogoutLocal ||
		!g.ClientSecretExpires.Equal(time.Date(2027, 6, 30, 23, 59, 59, 0, time.UTC)) || g.ExtraAuthParams["prompt"] != "select_account" ||
		g.ClientSecretRef != (SecretKeyRef{Name: "meshi-idp-google", Key: "client-secret"}) || g.HasGroups() {
		t.Errorf("google = %+v", g)
	}
	gh := get("github")
	if gh.Issuer != "" || gh.APIURL != "https://api.github.com" || gh.Endpoint.AuthURL != "https://github.com/login/oauth/authorize" ||
		gh.Endpoint.TokenURL != "https://github.com/login/oauth/access_token" || gh.Subject != SubjectGitHubID ||
		!slices.Equal(gh.Scopes, []string{"read:org", "user:email"}) || !slices.Equal(gh.Organizations, []string{"example"}) ||
		!slices.Equal(gh.Teams, []string{"example/platform"}) || gh.EmailVerified || !gh.HasGroups() || gh.Icon != IconGitHub {
		t.Errorf("github = %+v", gh)
	}
	if p := get("ghes"); p.APIURL != "https://github.example.com/api/v3" || p.Endpoint.AuthURL != "https://github.example.com/login/oauth/authorize" {
		t.Errorf("ghes = %+v", p)
	}
	if p := get("ghecom"); p.APIURL != "https://api.acme.ghe.com" || p.Endpoint.TokenURL != "https://acme.ghe.com/login/oauth/access_token" {
		t.Errorf("ghe.com = %+v", p)
	}
	corp := get("corp")
	if corp.Issuer != "https://login.microsoftonline.com/5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d/v2.0" || corp.TenantID != "5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d" ||
		corp.Subject != SubjectEntra || corp.GroupsClaim != "groups" || corp.RolesClaim != "roles" || corp.EmailClaim != "" || corp.EmailVerified ||
		corp.MaxAuthAge != 15*time.Minute || corp.DisplayName != "Example Corp" || corp.Icon != IconMicrosoft || !slices.Equal(corp.Scopes, oidcScopes) {
		t.Errorf("entra = %+v", corp)
	}
	if f.IdentityProviders[4].Entra.TenantID != corp.TenantID || f.IdentityProviders[4].Entra.Cloud != EntraCloudGlobal {
		t.Errorf("entra file = %+v", f.IdentityProviders[4].Entra)
	}
	if p := get("gov"); p.Issuer != "https://login.microsoftonline.us/5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d/v2.0" || p.GroupsClaim != "" || p.RolesClaim != "roles" || !p.HasGroups() {
		t.Errorf("usgov = %+v", p)
	}
	if p := get("cn"); p.Issuer != "https://login.chinacloudapi.cn/5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d/v2.0" || p.GroupsClaim != "groups" || p.RolesClaim != "" {
		t.Errorf("china = %+v", p)
	}
	gl := get("gitlab")
	if gl.Issuer != "https://gitlab.com" || gl.GroupsClaim != "groups" || !gl.GroupsFromUserinfo || !slices.Equal(gl.AllowedGroups, []string{"platform/infra"}) || !gl.EmailVerified {
		t.Errorf("gitlab = %+v", gl)
	}
	if p := get("selfgitlab"); p.Issuer != "https://gitlab.example.com" || p.GroupsClaim != "groups_direct" || p.GroupsFromUserinfo || p.AllowedGroups != nil {
		t.Errorf("self-managed gitlab = %+v", p)
	}
	ok := get("okta")
	if ok.Issuer != "https://example.okta.com/oauth2/default" || !slices.Equal(ok.Scopes, []string{"openid", "profile", "email", "groups"}) ||
		!ok.RequireMFA || !slices.Equal(ok.RequireACR, []string{"phr"}) || ok.Logout != LogoutProvider {
		t.Errorf("okta = %+v", ok)
	}
	if p := get("oktaorg"); p.Issuer != "https://example.okta.com" || !p.RestrictedByProvider {
		t.Errorf("okta org server = %+v", p)
	}
	kc := get("keycloak")
	if kc.Issuer != "https://sso.example.com/realms/platform" || kc.CAFile != "/etc/meshi/auth-ca/keycloak/ca.crt" || !slices.Equal(kc.UsernameClaims, []string{"preferred_username", "email", "sub"}) {
		t.Errorf("keycloak = %+v", kc)
	}
	a0 := get("auth0")
	if a0.Issuer != "https://example.eu.auth0.com/" || !a0.EmailVerified || a0.GroupsClaim != "https://meshi.example.com/groups" || a0.EmailClaim != "email" ||
		!slices.Equal(a0.AllowedEmailDomains, []string{"example.com"}) || a0.Icon != IconKey || a0.DisplayName != "auth0" {
		t.Errorf("auth0 = %+v", a0)
	}
	if p := get("dex"); p.Issuer != "http://127.0.0.1:5556/dex" || !slices.Equal(p.UsernameClaims, []string{"name", "sub"}) || p.EmailVerified || p.GroupsClaim != "groups" {
		t.Errorf("dex = %+v", p)
	}

	// Bindings and their rules.
	bs := c.Bindings()
	if len(bs) != 2 || bs[0].Source != authz.SourceConfiguration || bs[1].Role != authz.RoleUserAdmin {
		t.Fatalf("bindings = %+v", bs)
	}
	rules := c.ProviderRules()
	if !rules["github"].GroupsIgnoreCase || !rules["ghes"].GroupsIgnoreCase || rules["corp"].GroupsIgnoreCase || len(rules) != len(c.Providers) {
		t.Errorf("rules = %+v", rules)
	}
	a := authz.NewBindingAuthorizer("meshi-system", nil)
	a.SetConfiguration(c.Bindings(), c.ProviderRules())
	p := &authz.Principal{Kind: authz.KindUser, Provider: "github", Groups: []string{"Example/Platform"}}
	if !a.Grants(p).Can(authz.HostsDelete, "team-a") {
		t.Error("a GitHub team in another case does not match")
	}
}

func TestCheckSubject(t *testing.T) {
	c := mustParse(t, presetFile)
	for _, tc := range []struct {
		s       authv1alpha1.Subject
		warning bool
		err     string
	}{
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: "alice"}, false, ""},
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectEmail, Provider: "google", Name: "a@example.com"}, false, ""},
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "gov", Name: "role:admin"}, false, ""},
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "later", Name: "g"}, true, ""},
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectEmail, Provider: "corp", Name: "a@example.com"}, false, "(entra)"},
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectEmail, Provider: "github", Name: "a@example.com"}, false, "(github)"},
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectEmail, Provider: "dex", Name: "a@example.com"}, false, "emailVerified"},
		{authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "google", Name: "g"}, false, "sends no groups"},
	} {
		w, err := c.CheckSubject(tc.s)
		if (w != "") != tc.warning {
			t.Errorf("%+v: warning %q", tc.s, w)
		}
		if (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%+v: %v, want %q", tc.s, err, tc.err)
		}
	}
}

func TestFloors(t *testing.T) {
	local := minimalFile + "local:\n  enabled: true\n"
	for _, tc := range []struct {
		name string
		doc  string
		want []string
	}{
		{"defaults", local, nil},
		{"no local users, sessions on", minimalFile + "local: {password: {minLength: 8}}\n", nil},
		{"no sessions", header + "sessions: {idleTimeout: 30m}\nusers: {inactiveAfter: 0s}\n", nil},
		{"lockout", local + "  lockout: {attempts: 20, duration: 10m}\n", []string{
			"lockout.attempts=20, floor 10 (PCI DSS 8.3.4)", "lockout.duration=10m, floor 30m (PCI DSS 8.3.4)"}},
		{"password", local + "  password: {minLength: 10, composition: none, history: 2}\n", []string{
			"password.minLength=10, floor 12 (PCI DSS 8.3.6)", "password.composition=none, floor letters-and-digits (PCI DSS 8.3.6)",
			"password.history=2, floor 4 (PCI DSS 8.3.7)"}},
		{"without MFA", local + "  mfa: {required: false}\n  password: {minLength: 12}\n", []string{
			"mfa.required=false, floor true (PCI DSS 8.4.1, 8.4.2)", "password.minLength=12, floor 15 (NIST SP 800-63B-4)",
			"password.maxAge=0s, floor 2160h (PCI DSS 8.3.9)"}},
		{"without MFA, compliant", local + "  mfa: {required: false}\n  password: {minLength: 15, maxAge: 2160h}\n", []string{
			"mfa.required=false, floor true (PCI DSS 8.4.1, 8.4.2)"}},
		{"without MFA, maxAge too long", local + "  mfa: {required: false}\n  password: {minLength: 15, maxAge: 2400h}\n", []string{
			"mfa.required=false, floor true (PCI DSS 8.4.1, 8.4.2)", "password.maxAge=2400h, floor 2160h (PCI DSS 8.3.9)"}},
		{"sessions and users", minimalFile + "sessions: {idleTimeout: 1h30m}\nusers: {inactiveAfter: 0s}\n", []string{
			"users.inactiveAfter=0s, floor 2160h (PCI DSS 8.2.6)", "sessions.idleTimeout=1h30m, floor 15m (PCI DSS 8.2.8)"}},
		{"inactiveAfter too long", minimalFile + "users: {inactiveAfter: 4320h}\n", []string{"users.inactiveAfter=4320h, floor 2160h (PCI DSS 8.2.6)"}},
		{"a long idle terminal", minimalFile + "terminal: {enabled: true, idleTimeout: 1h}\n", []string{"terminal.idleTimeout=1h, floor 15m (PCI DSS 8.2.8)"}},
		{"a terminal as idle as its session", minimalFile + "sessions: {idleTimeout: 30m}\nterminal: {enabled: true}\n", []string{
			"sessions.idleTimeout=30m, floor 15m (PCI DSS 8.2.8)", "terminal.idleTimeout=30m, floor 15m (PCI DSS 8.2.8)"}},
		{"terminals that are off", minimalFile + "terminal: {idleTimeout: 1h}\n", nil},
		{"terminals without people", header + "terminal: {enabled: true, idleTimeout: 1h}\n", nil},
		{"stricter than the floors", local + "  lockout: {attempts: 5, duration: 1h}\n  password: {minLength: 16, history: 10}\nsessions: {idleTimeout: 5m}\nusers: {inactiveAfter: 720h}\n", nil},
	} {
		c := mustParse(t, tc.doc)
		var got []string
		for _, b := range c.BelowFloor {
			got = append(got, b.String())
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(filepath.Join(dir, "auth.yaml")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	path := filepath.Join(dir, "auth.yaml")
	if err := os.WriteFile(path, []byte(minimalFile), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.File.PublicURL != "https://meshi.example.com" || len(c.SHA256) != 64 {
		t.Fatalf("Load = %+v, %v", c, err)
	}
	big := minimalFile + "# " + strings.Repeat("x", MaxFileSize) + "\n"
	if err := os.WriteFile(path, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a large file: %v", err)
	}
}

// logLines collects log lines.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{})
}

func (l *logLines) count(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.Contains(s, substr) {
			n++
		}
	}
	return n
}

// TestLongMaxAuthAge: whoever is to sign in again for a second factor may not be
// asked by a provider with a long maxAuthAge, and meshi says so once.
func TestLongMaxAuthAge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.yaml")
	entry := func(id, preset, maxAuthAge string) string {
		return fmt.Sprintf("  - id: %s\n    %s\n    clientID: meshi\n    clientSecretRef: {name: s, key: k}\n%s", id, preset, maxAuthAge)
	}
	provider := func(id, maxAuthAge string) string {
		return entry(id, `keycloak: {url: "https://sso.example.com/", realm: platform, restrictedByProvider: true}`, maxAuthAge)
	}
	doc := minimalFile + "sessions: {codeValidFor: 30m}\nidentityProviders:\n" +
		provider("long", "    maxAuthAge: 12h\n") + provider("same", "    maxAuthAge: 30m\n") + provider("none", "") +
		// Nobody of Google is asked: it tells of no second factor.
		entry("google", googleOK, "    maxAuthAge: 12h\n")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs logLines
	w := NewWatcher(path, WatcherOptions{Log: logs.logger(), Now: func() time.Time { return t0 }})
	for range 2 {
		if c := w.Reload(context.Background()); len(c.Providers) != 4 {
			t.Fatalf("%d providers\n%s", len(c.Providers), strings.Join(logs.lines, "\n"))
		}
	}
	if logs.count("WARNING: the maxAuthAge of an identity provider is longer") != 1 || logs.count(`"provider"="long" "maxAuthAge"="12h0m0s" "codeValidFor"="30m0s"`) != 1 {
		t.Errorf("want one WARNING, of the provider long\n%s", strings.Join(logs.lines, "\n"))
	}
}

func TestWatcher(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.yaml")
	write := func(doc string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var logs logLines
	rec := &audit.MemoryRecorder{}
	w := NewWatcher(path, WatcherOptions{Log: logs.logger(), Recorder: rec, Now: func() time.Time { return t0 }})
	var seen []*Config
	w.Subscribe(func(c *Config) { seen = append(seen, c) })
	if len(seen) != 1 || seen[0].SessionsEnabled() {
		t.Fatalf("Subscribe did not call with the current configuration: %v", seen)
	}
	ctx := context.Background()

	// No file: tokens only.
	if c := w.Reload(ctx); c.SessionsEnabled() || !w.Valid() || value(t, configValid) != 1 {
		t.Errorf("no file: sessions %v valid %v", c.SessionsEnabled(), w.Valid())
	}
	if ev := rec.Named(audit.ConfigLoaded); len(ev) != 1 || ev[0].Reason != "absent" || ev[0].Actor.Name != "meshi:config" {
		t.Errorf("absent events = %+v", ev)
	}
	w.Reload(ctx)
	if n := len(rec.Named(audit.ConfigLoaded)); n != 1 {
		t.Errorf("a second read of no file recorded again: %d", n)
	}

	// A valid file with a value below its floor.
	valid := minimalFile + "local:\n  enabled: true\n  lockout: {attempts: 20}\n"
	write(valid)
	c := w.Reload(ctx)
	if !c.SessionsEnabled() || w.Current() != c || len(seen) != 3 || seen[2] != c {
		t.Fatalf("valid file not swapped in: %+v (%d calls)", c, len(seen))
	}
	if n := logs.count("WARNING auth setting below its floor: lockout.attempts=20, floor 10 (PCI DSS 8.3.4)"); n != 1 {
		t.Errorf("%d WARNING lines\n%s", n, strings.Join(logs.lines, "\n"))
	}
	if value(t, configBelowFloor.WithLabelValues("lockout.attempts")) != 1 {
		t.Error("meshi_auth_config_below_floor not set")
	}
	ev := rec.Named(audit.ConfigLoaded)
	if len(ev) != 2 || ev[1].Details["sha256"] != c.SHA256 || !strings.Contains(ev[1].Details["belowFloor"], "lockout.attempts=20") || ev[1].Outcome != audit.Success || !ev[1].Time.Equal(t0) {
		t.Errorf("loaded events = %+v", ev)
	}
	// Unchanged: nothing.
	w.Reload(ctx)
	if len(rec.Named(audit.ConfigLoaded)) != 2 || len(seen) != 3 || logs.count("WARNING") != 1 {
		t.Error("an unchanged file was loaded again")
	}

	// An invalid file: the last valid one stays.
	write(minimalFile + "sessions: {maxPerUser: 0}\n")
	if got := w.Reload(ctx); got != c || w.Valid() || value(t, configValid) != 0 {
		t.Errorf("invalid file: current changed or still valid")
	}
	w.Reload(ctx)
	rej := rec.Named(audit.ConfigRejected)
	if len(rej) != 1 || rej[0].Outcome != audit.Failure || !strings.Contains(rej[0].Details["error"], "sessions.maxPerUser") || rej[0].Details["sha256"] == "" {
		t.Errorf("rejected events = %+v", rej)
	}
	if n := logs.count("the last valid configuration stays in use"); n != 1 {
		t.Errorf("%d refusal lines", n)
	}
	// Back to the valid content: valid again, nothing reloaded.
	write(valid)
	if got := w.Reload(ctx); got != c || !w.Valid() || value(t, configValid) != 1 {
		t.Error("back to the valid file")
	}
	// The floor warning is gone with a stricter file.
	write(minimalFile)
	c2 := w.Reload(ctx)
	if c2 == c || len(c2.BelowFloor) != 0 || series(configBelowFloor) != 0 {
		t.Errorf("new file: %+v, gauges %d", c2, series(configBelowFloor))
	}

	// The file goes away: no configuration.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if c := w.Reload(ctx); c.SessionsEnabled() {
		t.Error("a removed file keeps sessions on")
	}
	if ev := rec.Named(audit.ConfigLoaded); ev[len(ev)-1].Reason != "absent" {
		t.Errorf("last loaded event %+v", ev[len(ev)-1])
	}
}

func TestWatcherInvalidAtStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.yaml")
	if err := os.WriteFile(path, []byte(minimalFile+"local: {enabled: maybe}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs logLines
	w := NewWatcher(path, WatcherOptions{Log: logs.logger()})
	if w.Loaded() {
		t.Error("the watcher says that it has read the file, and has not")
	}
	if c := w.Reload(context.Background()); c.SessionsEnabled() || w.Valid() {
		t.Error("an invalid file at start turned sessions on, or counts as valid")
	}
	if !w.Loaded() { // meshi would wait for the file to be right before it is ready
		t.Error("an invalid file does not count as read")
	}
	if logs.count("shared tokens only until it is fixed") != 1 {
		t.Errorf("logs:\n%s", strings.Join(logs.lines, "\n"))
	}
}

func TestWatcherStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.yaml")
	w := NewWatcher(path, WatcherOptions{Interval: 5 * time.Millisecond, Log: logr.Discard()})
	if w.NeedLeaderElection() {
		t.Error("the watcher needs the leader")
	}
	changed := make(chan *Config, 10)
	w.Subscribe(func(c *Config) { changed <- c })
	<-changed
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- w.Start(ctx) }()
	if err := os.WriteFile(path, []byte(minimalFile), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for !w.Current().SessionsEnabled() {
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("the change was not picked up")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Start: %v", err)
	}

	// No path: Default, and Start waits for the end.
	empty := NewWatcher("", WatcherOptions{})
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { done <- empty.Start(ctx2) }()
	cancel2()
	if err := <-done; err != nil || empty.Current().SessionsEnabled() || !empty.Valid() || !empty.Loaded() {
		t.Errorf("no path: %v", err)
	}
}

var t0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// value is the value of a counter or gauge.
func value(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()
	var d dto.Metric
	if err := m.Write(&d); err != nil {
		t.Fatal(err)
	}
	if d.Counter != nil {
		return d.Counter.GetValue()
	}
	return d.Gauge.GetValue()
}

// series counts the series of a vector.
func series(c prometheus.Collector) int {
	ch := make(chan prometheus.Metric, 100)
	c.Collect(ch)
	close(ch)
	return len(ch)
}
