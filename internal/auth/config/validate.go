// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

const day = 24 * time.Hour

// Ranges of section 6.1 and 7.2: a value outside is refused.
var (
	rangeIdleTimeout         = durationRange{time.Minute, 8 * time.Hour}
	rangeAbsoluteTimeout     = durationRange{15 * time.Minute, 24 * time.Hour}
	rangeKeyRotationInterval = durationRange{24 * time.Hour, 8760 * time.Hour}
	rangeCodeValidFor        = durationRange{15 * time.Minute, time.Hour}
	rangeInactiveAfter       = durationRange{7 * day, 365 * day} // or 0
	rangeMaxAge              = durationRange{day, 365 * day}     // or 0
	rangeTemporaryLifetime   = durationRange{time.Hour, 7 * day}
	rangeLockoutDuration     = durationRange{time.Minute, 24 * time.Hour}
	rangeTerminalMax         = durationRange{5 * time.Minute, 24 * time.Hour}
	rangeTerminalIdle        = durationRange{time.Minute, 8 * time.Hour}
	rangeMaxPerUser          = intRange{1, 50}
	rangeFailuresPerAddress  = intRange{5, 1000}
	rangeMinLength           = intRange{8, 64}
	rangeMaxLength           = intRange{64, 1024}
	rangeHistory             = intRange{0, 24}
	rangeLockoutAttempts     = intRange{1, 100}
)

type durationRange struct{ min, max time.Duration }

type intRange struct{ min, max int32 }

// problems collects the errors of a file, each with its path.
type problems []error

func (p *problems) add(path, format string, args ...any) {
	*p = append(*p, fmt.Errorf("%s: %s", path, fmt.Sprintf(format, args...)))
}

func (p *problems) duration(path string, d time.Duration, r durationRange, zeroAllowed bool) {
	if zeroAllowed && d == 0 {
		return
	}
	if d < r.min || d > r.max {
		zero := ""
		if zeroAllowed {
			zero = "0s, or "
		}
		p.add(path, "%s is outside %s%s to %s", formatDuration(d), zero, formatDuration(r.min), formatDuration(r.max))
	}
}

func (p *problems) integer(path string, v int32, r intRange) {
	if v < r.min || v > r.max {
		p.add(path, "%d is outside %d to %d", v, r.min, r.max)
	}
}

func (p *problems) oneOf(path, v string, allowed ...string) {
	for _, a := range allowed {
		if v == a {
			return
		}
	}
	p.add(path, "%q is not %s", v, orList(allowed))
}

// orList renders "a, b or c".
func orList(s []string) string {
	if len(s) == 1 {
		return s[0]
	}
	return strings.Join(s[:len(s)-1], ", ") + " or " + s[len(s)-1]
}

// formatDuration renders d as people write it in the file: 15m, 8h,
// 2160h, 1h30m, 0s.
func formatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// loopbackHosts are the hosts on which an http URL is accepted.
var loopbackHosts = []string{"localhost", "127.0.0.1", "::1"}

// isLoopback says whether host (without port) is a loopback name meshi
// accepts plain http for.
func isLoopback(host string) bool {
	h := strings.ToLower(host)
	for _, l := range loopbackHosts {
		if h == l {
			return true
		}
	}
	return false
}

// checkURL parses an https URL, or an http URL on a loopback host, with
// no user, query or fragment. allowPath allows a path.
func checkURL(raw string, allowPath bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%q is not a URL", raw)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && isLoopback(u.Hostname()):
	default:
		return nil, fmt.Errorf("%q is not https (plain http only on localhost, 127.0.0.1 or [::1])", raw)
	}
	switch {
	case u.Host == "" || u.Hostname() == "":
		return nil, fmt.Errorf("%q has no host", raw)
	case u.User != nil:
		return nil, fmt.Errorf("%q has a user name", raw)
	case u.RawQuery != "" || u.ForceQuery:
		return nil, fmt.Errorf("%q has a query", raw)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, fmt.Errorf("%q has a fragment", raw)
	case u.Opaque != "":
		return nil, fmt.Errorf("%q is not a URL with a host", raw)
	case !allowPath && u.Path != "" && u.Path != "/":
		return nil, fmt.Errorf("%q has a path; meshi is served at the root of its host", raw)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%q has an invalid port", raw)
		}
	}
	return u, nil
}

// hostName checks a host name of allowedHosts: a DNS name or an IP
// address without a zone, without scheme, port or path.
func hostName(h string) error {
	if a, err := netip.ParseAddr(h); err == nil {
		if a.Zone() != "" {
			return fmt.Errorf("%q has an IPv6 zone; give the address without it", h)
		}
		return nil
	}
	if errs := validation.IsDNS1123Subdomain(strings.ToLower(h)); len(errs) > 0 {
		return fmt.Errorf("%q is not a host name or an IP address (no scheme, port or path)", h)
	}
	return nil
}

// trustedProxy reads an entry of trustedProxies as the API server's
// --trusted-proxies does: a CIDR, or an address alone for that address,
// without a zone. An IPv4 range written as IPv6 ("::ffff:10.0.0.0/104")
// is the IPv4 range, since source addresses are compared unmapped. The
// prefix comes back masked.
func trustedProxy(c string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(c)
	if err != nil {
		a, aerr := netip.ParseAddr(c)
		if aerr != nil || a.Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("%q is not a CIDR (10.0.0.0/8) or an IP address", c)
		}
		prefix = netip.PrefixFrom(a, a.BitLen())
	}
	if prefix.Addr().Is4In6() {
		if prefix.Bits() < 96 {
			return netip.Prefix{}, fmt.Errorf("%q mixes IPv4 and IPv6; give the IPv4 range", c)
		}
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix.Masked(), nil
}

// validate checks everything but the providers' presets and the role
// bindings, and canonicalises publicURL, allowedHosts and trustedProxies.
func validate(f *AuthConfig) []error {
	var p problems
	if f.APIVersion != APIVersion {
		p.add("apiVersion", "%q is not %s", f.APIVersion, APIVersion)
	}
	if f.Kind != Kind {
		p.add("kind", "%q is not %s", f.Kind, Kind)
	}

	if f.PublicURL != "" {
		if u, err := checkURL(f.PublicURL, false); err != nil {
			p.add("publicURL", "%v", err)
		} else {
			f.PublicURL = u.Scheme + "://" + strings.ToLower(u.Host)
		}
	} else {
		if len(f.IdentityProviders) > 0 {
			p.add("identityProviders", "identity providers need publicURL")
		}
		if f.Local.Enabled {
			p.add("local.enabled", "local users need publicURL")
		}
		if len(f.RoleBindings) > 0 {
			p.add("roleBindings", "role bindings need publicURL")
		}
	}
	for i, h := range f.AllowedHosts {
		if err := hostName(h); err != nil {
			p.add(fmt.Sprintf("allowedHosts[%d]", i), "%v", err)
		} else {
			f.AllowedHosts[i] = strings.ToLower(h)
		}
	}
	for i, c := range f.TrustedProxies {
		prefix, err := trustedProxy(c)
		if err != nil {
			p.add(fmt.Sprintf("trustedProxies[%d]", i), "%v", err)
			continue
		}
		f.TrustedProxies[i] = prefix.String()
	}

	s := f.Sessions
	p.duration("sessions.idleTimeout", s.IdleTimeout.Duration, rangeIdleTimeout, false)
	p.duration("sessions.absoluteTimeout", s.AbsoluteTimeout.Duration, rangeAbsoluteTimeout, false)
	p.integer("sessions.maxPerUser", s.MaxPerUser, rangeMaxPerUser)
	p.duration("sessions.keyRotationInterval", s.KeyRotationInterval.Duration, rangeKeyRotationInterval, false)
	p.duration("sessions.codeValidFor", s.CodeValidFor.Duration, rangeCodeValidFor, false)
	p.duration("users.inactiveAfter", f.Users.InactiveAfter.Duration, rangeInactiveAfter, true)
	p.integer("throttle.failuresPerAddress", f.Throttle.FailuresPerAddress, rangeFailuresPerAddress)

	l := f.Local
	if u := l.Bootstrap.Username; u != "" {
		if !l.Enabled {
			p.add("local.bootstrap.username", "the bootstrap user is a local user: set local.enabled")
		}
		if errs := validation.IsDNS1123Label(u); len(errs) > 0 {
			p.add("local.bootstrap.username", "%q is not a user name (a lower-case DNS label of at most 63 characters)", u)
		}
	}
	pw := l.Password
	p.integer("local.password.minLength", pw.MinLength, rangeMinLength)
	p.integer("local.password.maxLength", pw.MaxLength, rangeMaxLength)
	p.oneOf("local.password.composition", pw.Composition, CompositionLettersAndDigits, CompositionNone)
	p.integer("local.password.history", pw.History, rangeHistory)
	p.duration("local.password.maxAge", pw.MaxAge.Duration, rangeMaxAge, true)
	p.duration("local.password.temporaryLifetime", pw.TemporaryLifetime.Duration, rangeTemporaryLifetime, false)
	p.integer("local.lockout.attempts", l.Lockout.Attempts, rangeLockoutAttempts)
	p.duration("local.lockout.duration", l.Lockout.Duration.Duration, rangeLockoutDuration, false)
	p.oneOf("local.hash.algorithm", l.Hash.Algorithm, HashArgon2id, HashPBKDF2SHA256)

	p.duration("terminal.maxDuration", f.Terminal.MaxDuration.Duration, rangeTerminalMax, false)
	p.duration("terminal.idleTimeout", f.Terminal.IdleTimeout.Duration, rangeTerminalIdle, false)
	return p
}

// validateBindings checks the role bindings of the file against the
// resolved providers.
func validateBindings(f *AuthConfig, providers []ResolvedProvider) []error {
	var p problems
	byID := map[string]*ResolvedProvider{}
	for i := range providers {
		byID[providers[i].ID] = &providers[i]
	}
	names := map[string]bool{}
	for i, sb := range f.RoleBindings {
		path := fmt.Sprintf("roleBindings[%d]", i)
		if sb.Name != "" {
			path = fmt.Sprintf("roleBindings[%d] (%s)", i, sb.Name)
		}
		switch {
		case sb.Name == authz.BootstrapBindingName:
			p.add(path, "the name %s is reserved for the implicit binding of local.bootstrap.username", authz.BootstrapBindingName)
		case names[sb.Name] && sb.Name != "":
			p.add(path, "a second binding named %s", sb.Name)
		}
		names[sb.Name] = true
		b := staticBinding(sb)
		if err := authz.ValidateBinding(&b); err != nil {
			for _, line := range strings.Split(err.Error(), "\n") {
				p.add(path, "%s", line)
			}
		}
		for j, s := range sb.Subjects {
			if err := checkSubject(byID, s); err != nil {
				p.add(fmt.Sprintf("%s.subjects[%d]", path, j), "%v", err)
			}
		}
	}
	return p
}

// checkSubject refuses a subject that names an unknown provider, a Group
// of a provider without groups (google), or an Email of a provider that
// does not verify emails (entra, github, oidc with emailVerified:
// ignore).
func checkSubject(providers map[string]*ResolvedProvider, s authv1alpha1.Subject) error {
	if s.Kind == authv1alpha1.SubjectUser || s.Provider == "" {
		return nil
	}
	rp, ok := providers[s.Provider]
	if !ok {
		return fmt.Errorf("provider %q is not in identityProviders", s.Provider)
	}
	switch s.Kind {
	case authv1alpha1.SubjectGroup:
		if !rp.HasGroups() {
			return fmt.Errorf("provider %s (%s) sends no groups; bind people by Email or Subject", rp.ID, rp.Preset)
		}
	case authv1alpha1.SubjectEmail:
		if !rp.EmailVerified {
			why := "does not verify emails"
			switch rp.Preset {
			case PresetEntra:
				why = "(entra) has emails that users and administrators can change"
			case PresetGitHub:
				why = "(github) gives the email for display only"
			case PresetOIDC:
				why = "(oidc) has emailVerified: ignore; set emailVerified: required"
			}
			return fmt.Errorf("Email bindings are refused: provider %s %s; bind by Subject or Group", rp.ID, why)
		}
	}
	return nil
}

// CheckSubject checks a subject of a MeshiRoleBinding made through the
// API against the configuration. err refuses it: a Group of a provider
// without groups, an Email of a provider that does not verify emails.
// warning is for a subject that may be a mistake but is kept: a provider
// the configuration does not have (a binding for a provider not added
// yet).
func (c *Config) CheckSubject(s authv1alpha1.Subject) (warning string, err error) {
	if s.Kind == authv1alpha1.SubjectUser || s.Provider == "" {
		return "", nil
	}
	byID := map[string]*ResolvedProvider{}
	for i := range c.Providers {
		byID[c.Providers[i].ID] = &c.Providers[i]
	}
	if _, ok := byID[s.Provider]; !ok {
		return fmt.Sprintf("provider %s is not configured", s.Provider), nil
	}
	return "", checkSubject(byID, s)
}

// HasGroups says whether the provider gives groups that Group bindings
// can name: every preset but google, and entra with app roles only
// (groupsFrom: roles, as role:<value>).
func (p *ResolvedProvider) HasGroups() bool {
	return p.GroupsClaim != "" || p.RolesClaim != "" || p.Preset == PresetGitHub
}
