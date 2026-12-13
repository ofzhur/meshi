// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/oauth2"
	"k8s.io/apimachinery/pkg/util/validation"
)

// maxProviderIDLength is the longest provider ID: it is part of user
// names (<provider>-<name>) and URLs.
const maxProviderIDLength = 32

// maxDisplayNameLength is the longest button text.
const maxDisplayNameLength = 64

// Google's issuer.
const googleIssuer = "https://accounts.google.com"

// GitHub's and GitLab's public hosts.
const (
	githubURL    = "https://github.com"
	githubAPIURL = "https://api.github.com"
	gitlabURL    = "https://gitlab.com"
)

// entraHosts are the sign-in hosts of Microsoft Entra ID's clouds.
// [unverified] China (21Vianet): Microsoft lists login.chinacloudapi.cn
// as the endpoint; whether its discovery document names the same host as
// issuer is to be checked with a tenant there.
var entraHosts = map[string]string{
	EntraCloudGlobal: "login.microsoftonline.com",
	EntraCloudUSGov:  "login.microsoftonline.us",
	EntraCloudChina:  "login.chinacloudapi.cn",
}

// Entra tenants that admit every Microsoft account, or every personal
// one: refused, a tenant ID names one organization.
var (
	entraMultiTenant    = []string{"common", "organizations", "consumers"}
	entraConsumerTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"
	guidPattern         = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// refusedAuthParams are the authorization request parameters meshi sets
// itself, or that would change what it checks: extraAuthParams may not
// set them.
var refusedAuthParams = []string{
	"response_type", "client_id", "redirect_uri", "scope", "state", "nonce",
	"code_challenge", "code_challenge_method", "response_mode", "max_age",
	"acr_values", "claims", "request", "request_uri", "id_token_hint", "registration",
}

// presetDisplayNames are the button texts when the file gives none.
var presetDisplayNames = map[string]string{
	PresetGoogle:   "Google",
	PresetGitHub:   "GitHub",
	PresetEntra:    "Microsoft",
	PresetGitLab:   "GitLab",
	PresetOkta:     "Okta",
	PresetKeycloak: "Keycloak",
}

// presetsOf returns the presets a provider sets, in the order of the
// fields.
func presetsOf(p *ProviderConfig) []string {
	var out []string
	if p.Google != nil {
		out = append(out, PresetGoogle)
	}
	if p.GitHub != nil {
		out = append(out, PresetGitHub)
	}
	if p.Entra != nil {
		out = append(out, PresetEntra)
	}
	if p.GitLab != nil {
		out = append(out, PresetGitLab)
	}
	if p.Okta != nil {
		out = append(out, PresetOkta)
	}
	if p.Keycloak != nil {
		out = append(out, PresetKeycloak)
	}
	if p.OIDC != nil {
		out = append(out, PresetOIDC)
	}
	return out
}

// applyProviderDefaults fills in a provider's defaults.
func applyProviderDefaults(p *ProviderConfig) {
	if p.Logout == "" {
		p.Logout = DefaultLogout
	}
	presets := presetsOf(p)
	if len(presets) != 1 {
		return
	}
	if p.DisplayName == "" {
		p.DisplayName = presetDisplayNames[presets[0]]
		if p.DisplayName == "" {
			p.DisplayName = p.ID
		}
	}
	switch {
	case p.GitHub != nil:
		if p.GitHub.URL == "" {
			p.GitHub.URL = githubURL
		}
	case p.Entra != nil:
		if p.Entra.Cloud == "" {
			p.Entra.Cloud = EntraCloudGlobal
		}
		if p.Entra.GroupsFrom == "" {
			p.Entra.GroupsFrom = EntraGroupsFromGroups
		}
	case p.GitLab != nil:
		if p.GitLab.URL == "" {
			p.GitLab.URL = gitlabURL
		}
		if p.GitLab.GroupsFrom == "" {
			p.GitLab.GroupsFrom = GitLabGroupsFromUserinfo
		}
	case p.Okta != nil:
		if p.Okta.AuthorizationServer == nil {
			def := "default"
			p.Okta.AuthorizationServer = &def
		}
	case p.OIDC != nil:
		if p.OIDC.EmailVerified == "" {
			p.OIDC.EmailVerified = EmailVerifiedIgnore
		}
		if p.OIDC.EmailClaim == "" {
			p.OIDC.EmailClaim = "email"
		}
		if p.OIDC.GroupsClaim == "" {
			p.OIDC.GroupsClaim = "groups"
		}
	}
}

// resolveProviders validates every provider and resolves its preset.
func resolveProviders(f *AuthConfig) ([]ResolvedProvider, []error) {
	var p problems
	out := make([]ResolvedProvider, 0, len(f.IdentityProviders))
	ids := map[string]bool{}
	for i := range f.IdentityProviders {
		pc := &f.IdentityProviders[i]
		where := fmt.Sprintf("identityProviders[%d]", i)
		if pc.ID != "" {
			where = fmt.Sprintf("identityProviders[%d] (%s)", i, pc.ID)
		}
		if ids[pc.ID] && pc.ID != "" {
			p.add(where+".id", "a second provider with the ID %s", pc.ID)
		}
		ids[pc.ID] = true
		rp, ok := resolveProvider(f.PublicURL, pc, where, &p)
		if ok {
			out = append(out, rp)
		}
	}
	return out, p
}

// resolveProvider checks one provider and resolves it; ok is false when
// it has problems (they are in p).
func resolveProvider(publicURL string, pc *ProviderConfig, where string, p *problems) (ResolvedProvider, bool) {
	before := len(*p)
	switch {
	case pc.ID == "":
		p.add(where+".id", "is empty")
	case len(pc.ID) > maxProviderIDLength || len(validation.IsDNS1123Label(pc.ID)) > 0:
		p.add(where+".id", "%q is not a lower-case DNS label of at most %d characters", pc.ID, maxProviderIDLength)
	}
	presets := presetsOf(pc)
	if len(presets) != 1 {
		p.add(where, "set exactly one of google, github, entra, gitlab, okta, keycloak and oidc (found %d)", len(presets))
		return ResolvedProvider{}, false
	}
	preset := presets[0]

	if n := utf8.RuneCountInString(pc.DisplayName); n > maxDisplayNameLength {
		p.add(where+".displayName", "has %d characters, at most %d", n, maxDisplayNameLength)
	}
	switch {
	case pc.ClientID == "":
		p.add(where+".clientID", "is empty")
	case strings.IndexFunc(pc.ClientID, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		p.add(where+".clientID", "contains a space or a control character")
	}
	switch {
	case pc.ClientSecretRef.Name == "":
		p.add(where+".clientSecretRef.name", "is empty: name the Secret that holds the client secret")
	case len(validation.IsDNS1123Subdomain(pc.ClientSecretRef.Name)) > 0:
		p.add(where+".clientSecretRef.name", "%q is not a Secret name", pc.ClientSecretRef.Name)
	}
	switch {
	case pc.ClientSecretRef.Key == "":
		p.add(where+".clientSecretRef.key", "is empty: name the key in the Secret")
	case len(validation.IsConfigMapKey(pc.ClientSecretRef.Key)) > 0:
		p.add(where+".clientSecretRef.key", "%q is not a key of a Secret", pc.ClientSecretRef.Key)
	}
	var expires time.Time
	if pc.ClientSecretExpires != "" {
		d, err := time.Parse(time.DateOnly, pc.ClientSecretExpires)
		if err != nil {
			p.add(where+".clientSecretExpires", "%q is not a date (YYYY-MM-DD)", pc.ClientSecretExpires)
		} else {
			expires = time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 59, 0, time.UTC)
		}
	}
	noFor := func(field string, presets ...string) {
		if slices.Contains(presets, preset) {
			p.add(where+"."+field, "is refused for %s", preset)
		}
	}
	if pc.RequireMFA {
		noFor("requireMFA", PresetGoogle, PresetGitHub)
	}
	if len(pc.RequireACR) > 0 {
		noFor("requireACR", PresetGitHub)
		for j, v := range pc.RequireACR {
			if strings.TrimSpace(v) == "" {
				p.add(fmt.Sprintf("%s.requireACR[%d]", where, j), "is empty")
			}
		}
	}
	if pc.MaxAuthAge.Duration != 0 {
		noFor("maxAuthAge", PresetGitHub)
		if pc.MaxAuthAge.Duration < 0 {
			p.add(where+".maxAuthAge", "%s is negative", formatDuration(pc.MaxAuthAge.Duration))
		}
	}
	p.oneOf(where+".logout", pc.Logout, LogoutLocal, LogoutProvider)
	if pc.Logout == LogoutProvider {
		noFor("logout: provider", PresetGoogle, PresetGitHub)
	}
	for j, s := range pc.ExtraScopes {
		if s == "" || strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			p.add(fmt.Sprintf("%s.extraScopes[%d]", where, j), "%q is not a scope (one word per entry)", s)
		}
	}
	refused := refusedAuthParams
	if preset == PresetGoogle {
		refused = append(slices.Clone(refused), "hd")
	}
	for _, k := range sortedKeys(pc.ExtraAuthParams) {
		switch {
		case k == "":
			p.add(where+".extraAuthParams", "a parameter has no name")
		case slices.Contains(refused, strings.ToLower(k)):
			p.add(where+".extraAuthParams", "%s is set by meshi and cannot be set here", k)
		}
	}
	if pc.CAFile != "" && (!path.IsAbs(pc.CAFile) || path.Clean(pc.CAFile) != pc.CAFile) {
		p.add(where+".caFile", "%q is not a clean absolute path", pc.CAFile)
	}

	rp := ResolvedProvider{
		ID:                  pc.ID,
		DisplayName:         pc.DisplayName,
		Preset:              preset,
		ClientID:            pc.ClientID,
		ClientSecretRef:     pc.ClientSecretRef,
		ClientSecretExpires: expires,
		ExtraAuthParams:     cloneMap(pc.ExtraAuthParams),
		Subject:             SubjectSub,
		RequireMFA:          pc.RequireMFA,
		RequireACR:          slices.Clone(pc.RequireACR),
		MaxAuthAge:          pc.MaxAuthAge.Duration,
		Logout:              pc.Logout,
		CAFile:              pc.CAFile,
	}
	if publicURL != "" {
		rp.RedirectURL = publicURL + "/auth/callback/" + pc.ID
	}
	scopes := slices.Clone(ScopesOIDC)

	switch preset {
	case PresetGoogle:
		g := pc.Google
		rp.Icon = IconGoogle
		rp.Issuer = googleIssuer
		rp.UsernameClaims = []string{"email", "sub"}
		rp.DisplayNameClaims = []string{"name", "email"}
		rp.EmailClaim = "email"
		rp.EmailVerified = true
		if len(g.Domains) == 0 {
			p.add(where+".google.domains", "is empty: name the Workspace domains whose people may sign in")
		}
		rp.Domains = domains(where+".google.domains", g.Domains, p)

	case PresetGitHub:
		gh := pc.GitHub
		rp.Icon = IconGitHub
		rp.Subject = SubjectGitHubID
		rp.UsernameClaims = []string{"login"}
		rp.DisplayNameClaims = []string{"name", "login"}
		rp.EmailClaim = "email"
		scopes = []string{"read:org"}
		u, err := checkURL(gh.URL, true)
		if err != nil {
			p.add(where+".github.url", "%v", err)
			break
		}
		base := strings.TrimSuffix(u.String(), "/")
		gh.URL = base
		host := strings.ToLower(u.Hostname())
		if gh.APIURL == "" {
			switch {
			case host == "github.com":
				gh.APIURL = githubAPIURL
			case strings.HasSuffix(host, ".ghe.com") && u.Port() == "":
				gh.APIURL = "https://api." + host
			default:
				gh.APIURL = base + "/api/v3"
			}
		} else if au, err := checkURL(gh.APIURL, true); err != nil {
			p.add(where+".github.apiURL", "%v", err)
		} else {
			gh.APIURL = strings.TrimSuffix(au.String(), "/")
		}
		rp.APIURL = gh.APIURL
		rp.Endpoint = oauth2.Endpoint{
			AuthURL:  base + "/login/oauth/authorize",
			TokenURL: base + "/login/oauth/access_token",
		}
		if len(gh.Organizations) == 0 {
			p.add(where+".github.organizations", "is empty: name the organizations whose members may sign in")
		}
		for j, o := range gh.Organizations {
			if !githubName(o) {
				p.add(fmt.Sprintf("%s.github.organizations[%d]", where, j), "%q is not an organization name", o)
			}
		}
		for j, t := range gh.Teams {
			org, slug, ok := strings.Cut(t, "/")
			if !ok || !githubName(org) || slug == "" || strings.ContainsAny(slug, "/ \t") {
				p.add(fmt.Sprintf("%s.github.teams[%d]", where, j), "%q is not org/team-slug", t)
			}
		}
		rp.Organizations = slices.Clone(gh.Organizations)
		rp.Teams = slices.Clone(gh.Teams)

	case PresetEntra:
		e := pc.Entra
		rp.Icon = IconMicrosoft
		rp.Subject = SubjectEntra
		rp.UsernameClaims = []string{"preferred_username", "oid"}
		rp.DisplayNameClaims = []string{"name", "preferred_username"}
		p.oneOf(where+".entra.cloud", e.Cloud, EntraCloudGlobal, EntraCloudUSGov, EntraCloudChina)
		p.oneOf(where+".entra.groupsFrom", e.GroupsFrom, EntraGroupsFromGroups, EntraGroupsFromRoles, EntraGroupsFromBoth)
		tid := strings.ToLower(e.TenantID)
		switch {
		case e.TenantID == "":
			p.add(where+".entra.tenantID", "is empty: give the Directory (tenant) ID, a GUID")
		case slices.Contains(entraMultiTenant, tid):
			p.add(where+".entra.tenantID", "%q admits accounts of every tenant; give your tenant's ID", e.TenantID)
		case tid == entraConsumerTenant:
			p.add(where+".entra.tenantID", "%s is the tenant of personal Microsoft accounts; give your organization's tenant ID", e.TenantID)
		case !guidPattern.MatchString(e.TenantID):
			p.add(where+".entra.tenantID", "%q is not a GUID", e.TenantID)
		}
		e.TenantID = tid
		rp.TenantID = tid
		if host, ok := entraHosts[e.Cloud]; ok {
			rp.Issuer = "https://" + host + "/" + tid + "/v2.0"
		}
		if e.GroupsFrom == EntraGroupsFromGroups || e.GroupsFrom == EntraGroupsFromBoth {
			rp.GroupsClaim = "groups"
		}
		if e.GroupsFrom == EntraGroupsFromRoles || e.GroupsFrom == EntraGroupsFromBoth {
			rp.RolesClaim = "roles"
		}
		rp.AllowedGroups = slices.Clone(e.AllowedGroups)

	case PresetGitLab:
		gl := pc.GitLab
		rp.Icon = IconGitLab
		rp.UsernameClaims = []string{"nickname", "preferred_username", "sub"}
		rp.DisplayNameClaims = []string{"name", "nickname"}
		rp.EmailClaim = "email"
		rp.EmailVerified = true
		p.oneOf(where+".gitlab.groupsFrom", gl.GroupsFrom, GitLabGroupsFromUserinfo, GitLabGroupsFromIDToken)
		rp.GroupsClaim = "groups"
		rp.GroupsFromUserinfo = true
		if gl.GroupsFrom == GitLabGroupsFromIDToken {
			rp.GroupsClaim = "groups_direct"
			rp.GroupsFromUserinfo = false
		}
		u, err := checkURL(gl.URL, true)
		if err != nil {
			p.add(where+".gitlab.url", "%v", err)
			break
		}
		gl.URL = strings.TrimSuffix(u.String(), "/")
		rp.Issuer = gl.URL
		if strings.EqualFold(u.Hostname(), "gitlab.com") && len(gl.Groups) == 0 {
			p.add(where+".gitlab.groups", "is empty: on gitlab.com, name the groups whose members may sign in")
		}
		rp.AllowedGroups = slices.Clone(gl.Groups)

	case PresetOkta:
		o := pc.Okta
		rp.Icon = IconOkta
		rp.UsernameClaims = []string{"preferred_username", "email", "sub"}
		rp.DisplayNameClaims = []string{"name", "preferred_username"}
		rp.EmailClaim = "email"
		rp.EmailVerified = true
		rp.GroupsClaim = "groups"
		scopes = append(scopes, "groups")
		domain := strings.ToLower(o.Domain)
		if o.Domain == "" || len(validation.IsDNS1123Subdomain(domain)) > 0 {
			p.add(where+".okta.domain", "%q is not a host name (example.okta.com, without https://)", o.Domain)
		}
		o.Domain = domain
		as := *o.AuthorizationServer
		switch {
		case as == "":
			rp.Issuer = "https://" + domain
		case strings.ContainsAny(as, "/?#") || strings.IndexFunc(as, unicode.IsSpace) >= 0:
			p.add(where+".okta.authorizationServer", "%q is not an authorization server ID", as)
		default:
			rp.Issuer = "https://" + domain + "/oauth2/" + as
		}
		restricted(where+".okta", "allowedGroups", o.AllowedGroups, nil, o.RestrictedByProvider, p)
		rp.AllowedGroups = slices.Clone(o.AllowedGroups)
		rp.RestrictedByProvider = o.RestrictedByProvider

	case PresetKeycloak:
		k := pc.Keycloak
		rp.Icon = IconKeycloak
		rp.UsernameClaims = []string{"preferred_username", "email", "sub"}
		rp.DisplayNameClaims = []string{"name", "preferred_username"}
		rp.EmailClaim = "email"
		rp.EmailVerified = true
		rp.GroupsClaim = "groups"
		if k.Realm == "" || strings.ContainsAny(k.Realm, "/?#") || strings.IndexFunc(k.Realm, unicode.IsSpace) >= 0 {
			p.add(where+".keycloak.realm", "%q is not a realm name", k.Realm)
		}
		u, err := checkURL(k.URL, true)
		switch {
		case err != nil:
			p.add(where+".keycloak.url", "%v", err)
		case strings.Contains(u.Path, "/realms"):
			p.add(where+".keycloak.url", "%q names a realm; give Keycloak's URL without /realms, and the realm in realm", k.URL)
		default:
			k.URL = strings.TrimSuffix(u.String(), "/")
			rp.Issuer = k.URL + "/realms/" + k.Realm
		}
		restricted(where+".keycloak", "allowedGroups", k.AllowedGroups, nil, k.RestrictedByProvider, p)
		rp.AllowedGroups = slices.Clone(k.AllowedGroups)
		rp.RestrictedByProvider = k.RestrictedByProvider

	case PresetOIDC:
		o := pc.OIDC
		rp.Icon = IconKey
		if _, err := checkURL(o.Issuer, true); err != nil {
			p.add(where+".oidc.issuer", "%v", err)
		}
		rp.Issuer = o.Issuer
		rp.UsernameClaims = []string{"preferred_username", "email", "sub"}
		if o.UsernameClaim != "" {
			rp.UsernameClaims = []string{o.UsernameClaim, "sub"}
		}
		rp.DisplayNameClaims = append([]string{"name"}, rp.UsernameClaims...)
		p.oneOf(where+".oidc.emailVerified", o.EmailVerified, EmailVerifiedRequired, EmailVerifiedIgnore)
		rp.EmailClaim = o.EmailClaim
		rp.EmailVerified = o.EmailVerified == EmailVerifiedRequired
		rp.GroupsClaim = o.GroupsClaim
		rp.GroupsFromUserinfo = o.GroupsFromUserinfo
		if len(o.AllowedEmailDomains) > 0 && !rp.EmailVerified {
			p.add(where+".oidc.allowedEmailDomains", "needs emailVerified: required (an unverified email proves no domain)")
		}
		restricted(where+".oidc", "allowedGroups or allowedEmailDomains", o.AllowedGroups, o.AllowedEmailDomains, o.RestrictedByProvider, p)
		rp.AllowedGroups = slices.Clone(o.AllowedGroups)
		rp.AllowedEmailDomains = domains(where+".oidc.allowedEmailDomains", o.AllowedEmailDomains, p)
		rp.RestrictedByProvider = o.RestrictedByProvider
	}
	rp.Scopes = mergeScopes(scopes, pc.ExtraScopes)
	return rp, len(*p) == before
}

// restricted refuses a provider without a restriction: allowed groups,
// allowed email domains (oidc), or restrictedByProvider.
func restricted(where, what string, groups, emailDomains []string, byProvider bool, p *problems) {
	if len(groups) == 0 && len(emailDomains) == 0 && !byProvider {
		p.add(where, "anyone with an account there could sign in: set %s, or restrictedByProvider: true when the provider lets only people meant for meshi sign in", what)
	}
	for i, g := range groups {
		if strings.TrimSpace(g) == "" {
			p.add(fmt.Sprintf("%s.allowedGroups[%d]", where, i), "is empty")
		}
	}
}

// domains checks and lower-cases DNS domains.
func domains(where string, ds []string, p *problems) []string {
	out := make([]string, 0, len(ds))
	for i, d := range ds {
		l := strings.ToLower(d)
		if errs := validation.IsDNS1123Subdomain(l); len(errs) > 0 || !strings.Contains(l, ".") {
			p.add(fmt.Sprintf("%s[%d]", where, i), "%q is not a domain", d)
			continue
		}
		out = append(out, l)
	}
	return out
}

// githubName says whether s can be a GitHub organization name.
func githubName(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r == '-' || r == '_' || r == '.' || r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))) {
			return false
		}
	}
	return true
}

// mergeScopes appends extra to base, without repeats.
func mergeScopes(base, extra []string) []string {
	out := slices.Clone(base)
	for _, s := range extra {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func cloneMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
