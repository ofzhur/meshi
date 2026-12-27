// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package config reads auth.yaml (kind AuthConfig): meshi's public URL,
// the identity providers, the policies of local users and sessions, and
// the static role bindings. Helm renders the file as a ConfigMap, or
// people write it; meshi reads it at start and every 10 seconds and keeps
// the last valid one.
//
// It is not a custom resource: controller-gen does not see these types,
// and Helm never has to order an object after the CRDs.
package config

import (
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// The file's apiVersion and kind.
const (
	APIVersion = "auth.meshi.zhurko.de/v1alpha1"
	Kind       = "AuthConfig"
)

// Defaults of the settings, filled in where the file leaves a setting
// out.
const (
	DefaultIdleTimeout         = 15 * time.Minute
	DefaultAbsoluteTimeout     = 8 * time.Hour
	DefaultMaxPerUser          = 5
	DefaultKeyRotationInterval = 720 * time.Hour
	DefaultCodeValidFor        = 15 * time.Minute
	DefaultInactiveAfter       = 2160 * time.Hour // 90 days
	DefaultFailuresPerAddress  = 30               // in FailureWindow
	DefaultMFARequired         = true
	DefaultMinLength           = 12
	DefaultMaxLength           = 128
	DefaultComposition         = CompositionLettersAndDigits
	DefaultHistory             = 4
	DefaultMaxAge              = time.Duration(0) // none
	DefaultTemporaryLifetime   = 24 * time.Hour
	DefaultLockoutAttempts     = 10
	DefaultLockoutDuration     = 30 * time.Minute
	DefaultHashAlgorithm       = HashArgon2id
	DefaultLogout              = LogoutLocal
	DefaultUISignIn            = true
	DefaultTerminalMaxDuration = time.Hour
)

// FailureWindow is the window of throttle.failuresPerAddress.
const FailureWindow = 10 * time.Minute

// Values of password.composition.
const (
	// CompositionLettersAndDigits asks for a letter and a digit (PCI DSS
	// 8.3.6).
	CompositionLettersAndDigits = "letters-and-digits"
	// CompositionNone asks for nothing but the length (NIST SP 800-63B-4).
	CompositionNone = "none"
)

// Values of hash.algorithm.
const (
	// HashArgon2id is Argon2id with m=19456 KiB, t=2, p=1.
	HashArgon2id = "argon2id"
	// HashPBKDF2SHA256 is PBKDF2-HMAC-SHA256 with 600,000 iterations, for
	// installations that must use FIPS-approved algorithms.
	HashPBKDF2SHA256 = "pbkdf2-sha256"
)

// Values of a provider's logout.
const (
	// LogoutLocal ends meshi's session only.
	LogoutLocal = "local"
	// LogoutProvider also sends the browser to the provider's
	// end_session_endpoint.
	LogoutProvider = "provider"
)

// Presets: the provider types, one field of ProviderConfig each.
const (
	PresetGoogle   = "google"
	PresetGitHub   = "github"
	PresetEntra    = "entra"
	PresetGitLab   = "gitlab"
	PresetOkta     = "okta"
	PresetKeycloak = "keycloak"
	PresetOIDC     = "oidc"
)

// Values of entra.cloud.
const (
	EntraCloudGlobal = "global"
	EntraCloudUSGov  = "usgov"
	EntraCloudChina  = "china"
)

// Values of entra.groupsFrom.
const (
	EntraGroupsFromGroups = "groups"
	EntraGroupsFromRoles  = "roles"
	EntraGroupsFromBoth   = "both"
)

// Values of gitlab.groupsFrom.
const (
	GitLabGroupsFromUserinfo = "userinfo"
	GitLabGroupsFromIDToken  = "idToken"
)

// Values of oidc.emailVerified.
const (
	EmailVerifiedRequired = "required"
	EmailVerifiedIgnore   = "ignore"
)

// AuthConfig is the file auth.yaml.
type AuthConfig struct {
	// APIVersion is auth.meshi.zhurko.de/v1alpha1.
	APIVersion string `json:"apiVersion"`
	// Kind is AuthConfig.
	Kind string `json:"kind"`
	// PublicURL is the URL people open meshi at: https, or http on
	// localhost, 127.0.0.1 or [::1]. It turns on sessions; identity
	// providers, local users and role bindings need it.
	PublicURL string `json:"publicURL"`
	// AllowedHosts are host names to accept besides --allowed-hosts and
	// the host of PublicURL.
	AllowedHosts []string `json:"allowedHosts,omitempty"`
	// TrustedProxies are CIDRs whose X-Forwarded-For meshi believes,
	// besides --trusted-proxies.
	TrustedProxies []string `json:"trustedProxies,omitempty"`

	Tokens            TokensConfig     `json:"tokens"`
	Sessions          SessionsConfig   `json:"sessions"`
	Users             UsersConfig      `json:"users"`
	Throttle          ThrottleConfig   `json:"throttle"`
	Local             LocalConfig      `json:"local"`
	IdentityProviders []ProviderConfig `json:"identityProviders,omitempty"`
	RoleBindings      []StaticBinding  `json:"roleBindings,omitempty"`
	Terminal          TerminalConfig   `json:"terminal"`
	Audit             AuditConfig      `json:"audit"`
}

// TokensConfig is about the shared tokens in the UI.
type TokensConfig struct {
	// UISignIn shows the token field on the sign-in page (default true).
	// Tokens work as bearer tokens either way.
	UISignIn *bool `json:"uiSignIn,omitempty"`
}

// SessionsConfig sets the limits of sessions.
type SessionsConfig struct {
	// IdleTimeout ends a session without activity (15m; 1m to 8h).
	IdleTimeout metav1.Duration `json:"idleTimeout"`
	// AbsoluteTimeout ends a session after sign-in (8h; 15m to 24h).
	AbsoluteTimeout metav1.Duration `json:"absoluteTimeout"`
	// MaxPerUser is the most sessions of one user; a new one ends the
	// oldest (5; 1 to 50).
	MaxPerUser int32 `json:"maxPerUser"`
	// KeyRotationInterval is how often the leader adds a key to the
	// keyring (720h; 24h to 8760h).
	KeyRotationInterval metav1.Duration `json:"keyRotationInterval"`
	// CodeValidFor is how long a proof that the person has their app
	// counts, before what lets somebody in or gives a right asks for a
	// code again (15m; 15m to 1h).
	CodeValidFor metav1.Duration `json:"codeValidFor"`
}

// UsersConfig is about users of every kind.
type UsersConfig struct {
	// InactiveAfter refuses the sign-in of a user who has not signed in
	// for that long (2160h; 0 for never, or 7 to 365 days).
	InactiveAfter metav1.Duration `json:"inactiveAfter"`
}

// ThrottleConfig sets the throttle of failed authentications.
type ThrottleConfig struct {
	// FailuresPerAddress is the most failed authentications of one source
	// address in 10 minutes, then 429 (30; 5 to 1000).
	FailuresPerAddress int32 `json:"failuresPerAddress"`
}

// LocalConfig is about local users.
type LocalConfig struct {
	// Enabled turns local users on.
	Enabled bool `json:"enabled"`
	// Bootstrap makes the first administrator on a fresh installation.
	Bootstrap BootstrapConfig `json:"bootstrap"`
	// MFA is the policy of the second factor.
	MFA MFAPolicy `json:"mfa"`
	// Password is the password policy.
	Password PasswordPolicy `json:"password"`
	// Lockout is the lockout after failed sign-ins.
	Lockout LockoutPolicy `json:"lockout"`
	// Hash is the password hash.
	Hash HashPolicy `json:"hash"`
}

// BootstrapConfig names the first administrator.
type BootstrapConfig struct {
	// Username is the local user meshi makes, with a one-time password in
	// the Secret meshi-auth-bootstrap, when no local user exists and no
	// other binding gives access.manage. The user gets role bindings of
	// their own; after that the name does nothing.
	Username string `json:"username,omitempty"`
}

// MFAPolicy is the policy of local users' second factor.
type MFAPolicy struct {
	// Required asks every local user for TOTP (default true).
	Required *bool `json:"required,omitempty"`
}

// PasswordPolicy is the policy of local users' passwords.
type PasswordPolicy struct {
	// MinLength in characters (12; 8 to 64).
	MinLength int32 `json:"minLength"`
	// MaxLength in characters (128; 64 to 1024).
	MaxLength int32 `json:"maxLength"`
	// Composition is letters-and-digits (default) or none.
	Composition string `json:"composition"`
	// History is how many earlier passwords may not come back (4; 0 to
	// 24).
	History int32 `json:"history"`
	// MaxAge makes a password expire (0s, none; or 1 to 365 days).
	MaxAge metav1.Duration `json:"maxAge"`
	// TemporaryLifetime is how long a temporary password works (24h; 1h
	// to 7d).
	TemporaryLifetime metav1.Duration `json:"temporaryLifetime"`
}

// LockoutPolicy is the lockout after failed sign-ins of a local user.
type LockoutPolicy struct {
	// Attempts is the failures that lock the user (10; 1 to 100).
	Attempts int32 `json:"attempts"`
	// Duration of a lockout (30m; 1m to 24h).
	Duration metav1.Duration `json:"duration"`
}

// HashPolicy chooses the password hash.
type HashPolicy struct {
	// Algorithm is argon2id (default) or pbkdf2-sha256.
	Algorithm string `json:"algorithm"`
}

// ProviderConfig is one identity provider. Exactly one of the preset
// fields is set.
type ProviderConfig struct {
	// ID names the provider in bindings, users and URLs: a DNS-1123
	// label of at most 32 characters.
	ID string `json:"id"`
	// DisplayName is the button's text: "Sign in with <displayName>".
	DisplayName string `json:"displayName"`

	Google   *GoogleProvider   `json:"google,omitempty"`
	GitHub   *GitHubProvider   `json:"github,omitempty"`
	Entra    *EntraProvider    `json:"entra,omitempty"`
	GitLab   *GitLabProvider   `json:"gitlab,omitempty"`
	Okta     *OktaProvider     `json:"okta,omitempty"`
	Keycloak *KeycloakProvider `json:"keycloak,omitempty"`
	OIDC     *OIDCProvider     `json:"oidc,omitempty"`

	// ClientID is meshi's client ID at the provider.
	ClientID string `json:"clientID"`
	// ClientSecretRef names the Secret that holds meshi's client secret.
	ClientSecretRef SecretKeyRef `json:"clientSecretRef"`
	// ClientSecretExpires is the date the client secret expires
	// (YYYY-MM-DD); the UI warns 30 days before.
	ClientSecretExpires string `json:"clientSecretExpires,omitempty"`
	// RequireMFA refuses a sign-in whose amr does not show MFA. Refused
	// for google and github.
	RequireMFA bool `json:"requireMFA,omitempty"`
	// RequireACR refuses a sign-in whose acr is not one of these.
	RequireACR []string `json:"requireACR,omitempty"`
	// MaxAuthAge sends max_age and refuses an auth_time older than this.
	// Refused for github.
	MaxAuthAge metav1.Duration `json:"maxAuthAge,omitempty"`
	// Logout is local (default) or provider. provider is refused for
	// google and github.
	Logout string `json:"logout,omitempty"`
	// ExtraScopes are asked for besides the preset's.
	ExtraScopes []string `json:"extraScopes,omitempty"`
	// ExtraAuthParams are added to the authorization request: prompt,
	// login_hint, domain_hint. Parameters meshi sets itself are refused.
	ExtraAuthParams map[string]string `json:"extraAuthParams,omitempty"`
	// CAFile is a CA bundle for a provider with a private CA; the chart
	// sets it from caConfigMap.
	CAFile string `json:"caFile,omitempty"`
}

// SecretKeyRef names a key of a secret people write for meshi, in meshi's
// namespace. The Vault pull request adds Vault *VaultRef, as for
// accounts.
type SecretKeyRef struct {
	// Name of the Secret.
	Name string `json:"name"`
	// Key in the Secret.
	Key string `json:"key"`
}

// GoogleProvider is Google Workspace.
type GoogleProvider struct {
	// Domains are the Workspace domains allowed, checked against the ID
	// token's hd; at least one.
	Domains []string `json:"domains"`
}

// GitHubProvider is an OAuth App on github.com, GitHub Enterprise Server
// or GHE.com.
type GitHubProvider struct {
	// URL is GitHub Enterprise Server's or GHE.com's; default
	// https://github.com.
	URL string `json:"url,omitempty"`
	// APIURL is the REST API's; default <url>/api/v3, or
	// https://api.github.com.
	APIURL string `json:"apiURL,omitempty"`
	// Organizations allowed: an active member of one may sign in; at
	// least one.
	Organizations []string `json:"organizations"`
	// Teams, "org/team-slug": when set, the person must be in one.
	Teams []string `json:"teams,omitempty"`
}

// EntraProvider is a Microsoft Entra ID tenant.
type EntraProvider struct {
	// TenantID is the tenant's GUID; common, organizations, consumers and
	// the consumer tenant are refused.
	TenantID string `json:"tenantID"`
	// Cloud is global (default), usgov or china.
	Cloud string `json:"cloud,omitempty"`
	// GroupsFrom is groups (default: group object IDs), roles (app roles,
	// as role:<value>) or both.
	GroupsFrom string `json:"groupsFrom,omitempty"`
	// AllowedGroups, when set, restrict sign-in to their members.
	AllowedGroups []string `json:"allowedGroups,omitempty"`
}

// GitLabProvider is gitlab.com or a self-managed GitLab.
type GitLabProvider struct {
	// URL is a self-managed GitLab's; default https://gitlab.com.
	URL string `json:"url,omitempty"`
	// Groups allowed (full paths); required on gitlab.com.
	Groups []string `json:"groups,omitempty"`
	// GroupsFrom is userinfo (default: groups) or idToken
	// (groups_direct).
	GroupsFrom string `json:"groupsFrom,omitempty"`
}

// OktaProvider is an Okta organization.
type OktaProvider struct {
	// Domain is the organization's, as example.okta.com.
	Domain string `json:"domain"`
	// AuthorizationServer is the custom authorization server's ID:
	// default "default"; "" is the organization's own server.
	AuthorizationServer *string `json:"authorizationServer,omitempty"`
	// AllowedGroups, when set, restrict sign-in to their members.
	AllowedGroups []string `json:"allowedGroups,omitempty"`
	// RestrictedByProvider says that Okta lets only assigned people sign
	// in to meshi; required when AllowedGroups is empty.
	RestrictedByProvider bool `json:"restrictedByProvider,omitempty"`
}

// KeycloakProvider is a Keycloak realm.
type KeycloakProvider struct {
	// URL is Keycloak's, without /realms.
	URL string `json:"url"`
	// Realm is the realm's name.
	Realm string `json:"realm"`
	// AllowedGroups, when set, restrict sign-in to their members (full
	// group paths, /meshi-users, with the mapper's default).
	AllowedGroups []string `json:"allowedGroups,omitempty"`
	// RestrictedByProvider says that the realm or client lets only
	// people meant for meshi sign in; required when AllowedGroups is
	// empty.
	RestrictedByProvider bool `json:"restrictedByProvider,omitempty"`
}

// OIDCProvider is any other OpenID Connect provider: Dex, Auth0,
// Authentik, Zitadel, AD FS.
type OIDCProvider struct {
	// Issuer is the issuer, https, compared exactly.
	Issuer string `json:"issuer"`
	// UsernameClaim names the person (default preferred_username, then
	// email, then sub).
	UsernameClaim string `json:"usernameClaim,omitempty"`
	// EmailClaim holds the email (default email).
	EmailClaim string `json:"emailClaim,omitempty"`
	// EmailVerified is required (Email bindings allowed; email_verified
	// must be true) or ignore (default; no Email bindings).
	EmailVerified string `json:"emailVerified,omitempty"`
	// GroupsClaim holds the groups (default groups).
	GroupsClaim string `json:"groupsClaim,omitempty"`
	// GroupsFromUserinfo reads the groups from userinfo, not the ID
	// token.
	GroupsFromUserinfo bool `json:"groupsFromUserinfo,omitempty"`
	// AllowedGroups, when set, restrict sign-in to their members.
	AllowedGroups []string `json:"allowedGroups,omitempty"`
	// AllowedEmailDomains, when set, restrict sign-in to verified emails
	// of these domains.
	AllowedEmailDomains []string `json:"allowedEmailDomains,omitempty"`
	// RestrictedByProvider says that the provider lets only people meant
	// for meshi sign in; required when no other restriction is set.
	RestrictedByProvider bool `json:"restrictedByProvider,omitempty"`
}

// StaticBinding is a role binding in the file: shown as "configuration"
// in the UI, never changed through the API, and its name is reserved.
type StaticBinding struct {
	Name        string                 `json:"name"`
	Role        string                 `json:"role"`
	Namespaces  []string               `json:"namespaces"`
	Subjects    []authv1alpha1.Subject `json:"subjects"`
	Description string                 `json:"description,omitempty"`
}

// AuditConfig is about the audit log, which is always on.
type AuditConfig struct {
	// Reads also records every read (api.read).
	Reads bool `json:"reads,omitempty"`
}

// TerminalConfig is about the terminals on hosts. Without PublicURL nobody signs
// in as a person, and it does nothing.
type TerminalConfig struct {
	// Enabled turns terminals on (false). With them, whoever cannot prove
	// their second factor again lets nobody in and gives no right.
	Enabled bool `json:"enabled"`
	// MaxDuration is how long a terminal is open before the person has to
	// prove their second factor again (1h; 5m to 24h). None outlives its
	// session.
	MaxDuration metav1.Duration `json:"maxDuration"`
	// IdleTimeout ends a terminal in which nobody pressed a key for so long
	// (sessions.idleTimeout; 1m to 8h). Where it is longer than that, the
	// open terminal keeps the session.
	IdleTimeout metav1.Duration `json:"idleTimeout"`
}

// Icons of sign-in buttons (ResolvedProvider.Icon).
const (
	IconGoogle    = "google"
	IconGitHub    = "github"
	IconMicrosoft = "microsoft"
	IconGitLab    = "gitlab"
	IconOkta      = "okta"
	IconKeycloak  = "keycloak"
	IconKey       = "key"
)

// Where a provider's stable subject comes from (ResolvedProvider.Subject).
const (
	// SubjectSub is the sub claim.
	SubjectSub = "sub"
	// SubjectEntra is "<tid>/<oid>": Entra's sub differs per application.
	SubjectEntra = "tid/oid"
	// SubjectGitHubID is GitHub's numeric user ID.
	SubjectGitHubID = "id"
)

// ScopesOIDC are the scopes every OIDC preset asks for (Entra needs
// profile for oid and tid).
var ScopesOIDC = []string{oidc.ScopeOpenID, "profile", "email"}

// ResolvedProvider is a provider with its preset resolved: what the
// identity provider code needs, with every default filled in. config.Load
// makes one per ProviderConfig.
type ResolvedProvider struct {
	ID          string
	DisplayName string
	// Preset is google, github, entra, gitlab, okta, keycloak or oidc.
	Preset string
	// Icon is the button's icon: google, github, microsoft, gitlab, okta,
	// keycloak or key.
	Icon string

	// Issuer is the OIDC issuer, compared exactly; "" for github.
	Issuer string
	// Endpoint is github's authorization and token endpoints; empty for
	// OIDC presets, which take theirs from discovery.
	Endpoint oauth2.Endpoint
	// APIURL is github's REST API: https://api.github.com, <url>/api/v3,
	// or https://api.<sub>.ghe.com.
	APIURL string

	ClientID        string
	ClientSecretRef SecretKeyRef
	// ClientSecretExpires is the end of the day ClientSecretExpires
	// names, in UTC; zero when not set.
	ClientSecretExpires time.Time
	// RedirectURL is <publicURL>/auth/callback/<id>.
	RedirectURL string
	// Scopes are the preset's (ScopesOIDC, groups for okta, read:org for
	// github) and ExtraScopes.
	Scopes          []string
	ExtraAuthParams map[string]string

	// Subject is where the stable subject comes from: sub, tid/oid or id.
	Subject string
	// UsernameClaims name the person, the first present wins
	// (preferred_username, email, sub; nickname for gitlab; login for
	// github).
	UsernameClaims []string
	// DisplayNameClaims give the display name, the first present wins.
	DisplayNameClaims []string
	// EmailClaim holds the email; "" where the email is not used (entra).
	EmailClaim string
	// EmailVerified says that the provider verifies emails and an email
	// counts only with email_verified true: Email bindings may name its
	// users (google, gitlab, okta, keycloak, oidc with emailVerified
	// required).
	EmailVerified bool
	// GroupsClaim holds the groups; "" where groups are not used (google;
	// entra with groupsFrom roles). github reads its API instead.
	GroupsClaim string
	// GroupsFromUserinfo reads GroupsClaim from userinfo (gitlab by
	// default, oidc with groupsFromUserinfo).
	GroupsFromUserinfo bool
	// RolesClaim holds app roles, which become groups "role:<value>"
	// (entra with groupsFrom roles or both).
	RolesClaim string

	// Restrictions, checked at every sign-in; the preset's required one
	// is set.
	Domains              []string // google: hd
	TenantID             string   // entra: tid
	Organizations        []string // github
	Teams                []string // github: org/team-slug
	AllowedGroups        []string
	AllowedEmailDomains  []string
	RestrictedByProvider bool

	RequireMFA bool
	RequireACR []string
	MaxAuthAge time.Duration
	// Logout is local or provider.
	Logout string
	CAFile string
}

// Config is a loaded auth.yaml: the file with its defaults filled in, its
// providers resolved, and the settings below their floors.
type Config struct {
	// File is the file as read, with every default filled in.
	File AuthConfig
	// Providers are the identity providers, in the file's order.
	Providers []ResolvedProvider
	// BelowFloor are the settings weaker than their floor, each logged
	// with a WARNING and listed in /api/v1/info.
	BelowFloor []BelowFloor
	// SHA256 is the hex SHA-256 of the file, for the audit log.
	SHA256 string
	// BuiltIn says that there is no file: these are the settings of the
	// function BuiltIn.
	BuiltIn bool
}

// BelowFloor is a setting weaker than its floor: accepted, but logged and
// listed.
type BelowFloor struct {
	// Setting is the setting's path: "lockout.attempts".
	Setting string `json:"setting"`
	// Value is the setting's value: "20".
	Value string `json:"value"`
	// Floor is the floor's value: "10".
	Floor string `json:"floor"`
	// Source is where the floor comes from: "PCI DSS 8.3.4".
	Source string `json:"source"`
}
