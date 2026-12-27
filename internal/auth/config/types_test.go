// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"slices"
	"testing"
	"time"

	kjson "sigs.k8s.io/json"
	"sigs.k8s.io/yaml"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// exampleFile is the file of docs/authentication.md: every section, and
// one provider per preset.
const exampleFile = `
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: https://meshi.example.com
allowedHosts: [meshi.internal.example.com]
trustedProxies: [10.0.0.0/8]
tokens:
  uiSignIn: false
sessions:
  idleTimeout: 15m
  absoluteTimeout: 8h
  maxPerUser: 5
  keyRotationInterval: 720h
  codeValidFor: 15m
users:
  inactiveAfter: 2160h
throttle:
  failuresPerAddress: 30
local:
  enabled: true
  bootstrap:
    username: alice
  mfa:
    required: true
  password:
    minLength: 12
    maxLength: 128
    composition: letters-and-digits
    history: 4
    maxAge: 0s
    temporaryLifetime: 24h
  lockout:
    attempts: 10
    duration: 30m
  hash:
    algorithm: argon2id
identityProviders:
  - id: google
    displayName: Google
    google:
      domains: [example.com]
    clientID: 1234567890-abc.apps.googleusercontent.com
    clientSecretRef: {name: meshi-idp-google, key: client-secret}
  - id: github
    displayName: GitHub
    github:
      url: https://github.example.com
      apiURL: https://github.example.com/api/v3
      organizations: [example]
      teams: [example/platform, example/team-a]
    clientID: Ov23li0123456789abcd
    clientSecretRef: {name: meshi-idp-github, key: client-secret}
    extraScopes: [user:email]
  - id: corp
    displayName: Example Corp
    entra:
      tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d
      cloud: global
      groupsFrom: both
      allowedGroups: [0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11]
    clientID: 6731de76-14a6-49ae-97bc-6eba6914391e
    clientSecretRef: {name: meshi-idp-corp, key: client-secret}
    clientSecretExpires: "2027-06-30"
    requireMFA: false
    maxAuthAge: 15m
    logout: local
  - id: gitlab
    displayName: GitLab
    gitlab:
      url: https://gitlab.example.com
      groups: [platform]
      groupsFrom: idToken
    clientID: 4f1c
    clientSecretRef: {name: meshi-idp-gitlab, key: client-secret}
  - id: okta
    displayName: Okta
    okta:
      domain: example.okta.com
      authorizationServer: ""
      allowedGroups: [meshi]
      restrictedByProvider: true
    clientID: 0oa1b2c3d4
    clientSecretRef: {name: meshi-idp-okta, key: client-secret}
    requireACR: [phr]
    logout: provider
    extraAuthParams: {prompt: login}
  - id: keycloak
    displayName: Keycloak
    keycloak:
      url: https://sso.example.com
      realm: platform
      allowedGroups: [/meshi-users]
      restrictedByProvider: false
    clientID: meshi
    clientSecretRef: {name: meshi-idp-keycloak, key: client-secret}
    caFile: /etc/meshi/auth-ca/keycloak/ca.crt
  - id: auth0
    displayName: Auth0
    oidc:
      issuer: https://example.eu.auth0.com/
      usernameClaim: nickname
      emailClaim: email
      emailVerified: required
      groupsClaim: https://meshi.example.com/groups
      groupsFromUserinfo: true
      allowedGroups: [meshi]
      allowedEmailDomains: [example.com]
      restrictedByProvider: false
    clientID: abc123
    clientSecretRef: {name: meshi-idp-auth0, key: client-secret}
roleBindings:
  - name: platform-admins
    role: admin
    namespaces: ["*"]
    subjects:
      - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
      - {kind: Email, provider: google, name: alice@example.com}
      - {kind: User, name: alice}
    description: The platform team.
terminal:
  enabled: true
  maxDuration: 1h
  idleTimeout: 15m
audit:
  reads: true
`

// decodeStrict decodes a file as config.Load should: YAML without
// duplicate keys, then JSON with field names compared with case (unlike
// encoding/json, which would take publicUrl for publicURL), refusing
// unknown fields.
func decodeStrict(doc string, c *AuthConfig) error {
	j, err := yaml.YAMLToJSONStrict([]byte(doc))
	if err != nil {
		return err
	}
	strict, err := kjson.UnmarshalStrict(j, c, kjson.DisallowDuplicateFields, kjson.DisallowUnknownFields)
	if err != nil {
		return err
	}
	return errors.Join(strict...)
}

// TestExampleFile: the documented file decodes strictly into the types,
// so every field name of the docs is a field here.
func TestExampleFile(t *testing.T) {
	var c AuthConfig
	if err := decodeStrict(exampleFile, &c); err != nil {
		t.Fatalf("the example does not decode: %v", err)
	}
	if c.APIVersion != APIVersion || c.Kind != Kind {
		t.Errorf("apiVersion %q, kind %q", c.APIVersion, c.Kind)
	}
	if c.Tokens.UISignIn == nil || *c.Tokens.UISignIn {
		t.Errorf("tokens.uiSignIn = %v", c.Tokens.UISignIn)
	}
	if c.Sessions.IdleTimeout.Duration != DefaultIdleTimeout || c.Sessions.AbsoluteTimeout.Duration != DefaultAbsoluteTimeout ||
		c.Sessions.KeyRotationInterval.Duration != DefaultKeyRotationInterval || c.Sessions.MaxPerUser != DefaultMaxPerUser {
		t.Errorf("sessions = %+v", c.Sessions)
	}
	if c.Users.InactiveAfter.Duration != DefaultInactiveAfter || c.Throttle.FailuresPerAddress != DefaultFailuresPerAddress {
		t.Errorf("users %+v, throttle %+v", c.Users, c.Throttle)
	}
	l := c.Local
	if !l.Enabled || l.Bootstrap.Username != "alice" || l.MFA.Required == nil || !*l.MFA.Required ||
		l.Password.MinLength != DefaultMinLength || l.Password.MaxLength != DefaultMaxLength ||
		l.Password.Composition != DefaultComposition || l.Password.History != DefaultHistory ||
		l.Password.MaxAge.Duration != DefaultMaxAge || l.Password.TemporaryLifetime.Duration != DefaultTemporaryLifetime ||
		l.Lockout.Attempts != DefaultLockoutAttempts || l.Lockout.Duration.Duration != DefaultLockoutDuration ||
		l.Hash.Algorithm != DefaultHashAlgorithm {
		t.Errorf("local = %+v", l)
	}
	if len(c.IdentityProviders) != 7 {
		t.Fatalf("%d providers, want 7", len(c.IdentityProviders))
	}
	p := c.IdentityProviders
	if p[0].Google == nil || !slices.Equal(p[0].Google.Domains, []string{"example.com"}) || p[0].ClientSecretRef != (SecretKeyRef{Name: "meshi-idp-google", Key: "client-secret"}) {
		t.Errorf("google = %+v", p[0])
	}
	if p[1].GitHub == nil || p[1].GitHub.APIURL == "" || len(p[1].GitHub.Teams) != 2 {
		t.Errorf("github = %+v", p[1].GitHub)
	}
	if p[2].Entra == nil || p[2].Entra.GroupsFrom != EntraGroupsFromBoth || p[2].MaxAuthAge.Duration != 15*time.Minute || p[2].ClientSecretExpires != "2027-06-30" {
		t.Errorf("entra = %+v", p[2])
	}
	if p[3].GitLab == nil || p[3].GitLab.GroupsFrom != GitLabGroupsFromIDToken {
		t.Errorf("gitlab = %+v", p[3].GitLab)
	}
	if p[4].Okta == nil || p[4].Okta.AuthorizationServer == nil || *p[4].Okta.AuthorizationServer != "" || p[4].Logout != LogoutProvider || p[4].ExtraAuthParams["prompt"] != "login" {
		t.Errorf("okta = %+v", p[4])
	}
	if p[5].Keycloak == nil || p[5].Keycloak.Realm != "platform" || p[5].CAFile == "" {
		t.Errorf("keycloak = %+v", p[5])
	}
	if p[6].OIDC == nil || p[6].OIDC.EmailVerified != EmailVerifiedRequired || !p[6].OIDC.GroupsFromUserinfo {
		t.Errorf("oidc = %+v", p[6].OIDC)
	}
	b := c.RoleBindings
	if len(b) != 1 || len(b[0].Subjects) != 3 || b[0].Subjects[2] != (authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: "alice"}) {
		t.Errorf("roleBindings = %+v", b)
	}
	if !c.Terminal.Enabled || c.Terminal.MaxDuration.Duration != DefaultTerminalMaxDuration || c.Terminal.IdleTimeout.Duration != DefaultIdleTimeout {
		t.Errorf("terminal = %+v", c.Terminal)
	}
	if !c.Audit.Reads {
		t.Error("audit.reads lost")
	}
}

// TestUnknownFieldsRefused: a strict decoder sees a misspelt or Helm-only
// field (caConfigMap is a Helm value; the file has caFile), a field in
// the wrong case, and a key given twice.
func TestUnknownFieldsRefused(t *testing.T) {
	for _, doc := range []string{
		"publicUrl: https://meshi.example.com\n",
		"publicURL: https://a.example.com\npublicURL: https://b.example.com\n",
		"identityProviders:\n  - id: k\n    caConfigMap: {name: sso-ca, key: ca.crt}\n",
		"local:\n  mfa:\n    require: true\n",
		"sessions:\n  idle: 15m\n",
	} {
		var c AuthConfig
		if err := decodeStrict(doc, &c); err == nil {
			t.Errorf("%q decoded", doc)
		}
	}
}

func TestScopesOIDC(t *testing.T) {
	if !slices.Equal(ScopesOIDC, []string{"openid", "profile", "email"}) {
		t.Errorf("ScopesOIDC = %v", ScopesOIDC)
	}
}
