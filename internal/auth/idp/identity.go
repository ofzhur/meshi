// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// Limits of an Identity: what a MeshiUser, a MeshiSession and a test
// result can hold.
const (
	// MaxSubjectLength is the longest subject (ExternalIdentity.Subject);
	// a longer one is refused.
	MaxSubjectLength = 512
	// MaxUsernameLength is the longest user name kept; a longer one is
	// cut.
	MaxUsernameLength = 512
	// MaxDisplayNameLength is the longest display name kept; a longer one
	// is cut.
	MaxDisplayNameLength = 256
	// MaxEmailLength is the longest email (RFC 5321); a longer one is
	// dropped.
	MaxEmailLength = 254
	// MaxGroups is the most groups of a sign-in (MeshiSession.spec.groups);
	// more are refused with too_many_groups.
	MaxGroups = authv1alpha1.MaxGroups
	// MaxGroupLength is the longest group name; a longer one is dropped,
	// with a warning.
	MaxGroupLength = authv1alpha1.MaxGroupLength
	// MaxClaimNames is the most claim names recorded
	// (SignInRecord.claims).
	MaxClaimNames = 128
	// MaxClaimNameLength is the longest claim name recorded.
	MaxClaimNameLength = 256
	// MaxCheckDetail is the longest detail of a check (TestCheck.detail).
	MaxCheckDetail = 512
	// MaxWarnings is the most warnings kept.
	MaxWarnings = 32
)

// Identity is who a provider says the person is, after meshi's checks.
// Strings from the provider are in Unicode NFKC, but the subject, which
// is opaque and compared exactly.
type Identity struct {
	// Provider is the provider's ID in auth.yaml.
	Provider string
	// Method is oidc or github.
	Method authz.Method
	// Subject is the provider's stable identifier of the person: sub,
	// "<tid>/<oid>" for Microsoft Entra ID, GitHub's numeric user ID. It
	// is case-sensitive and compared byte for byte.
	Subject string
	// Username is the provider's user name of the person (the preset's
	// user name claim, GitHub's login), for display and the name of a
	// new MeshiUser; never for matching bindings.
	Username string
	// DisplayName is the person's name for display.
	DisplayName string
	// Email is the email the provider sent, for display.
	Email string
	// EmailVerified says that the provider says it verified Email.
	EmailVerified bool
	// VerifiedEmail is the email Email bindings may match: Email when the
	// provider verified it and the preset trusts that (google, gitlab,
	// okta, keycloak, oidc with emailVerified: required); "" otherwise.
	VerifiedEmail string
	// Groups are the person's groups at the provider, as it spells them:
	// group names or paths, Entra's object IDs, "role:<value>" for Entra's
	// app roles, GitHub's organizations and "org/team-slug".
	Groups []string
	// MFA says that the provider's amr shows multi-factor authentication,
	// or that its acr is one of requireACR.
	MFA bool
	// AMR is the ID token's amr (RFC 8176 values).
	AMR []string
	// ACR is the ID token's acr.
	ACR string
	// AuthTime is when the person signed in at the provider (auth_time);
	// zero when the provider does not say (GitHub).
	AuthTime time.Time
	// ClaimNames are the names of the claims the provider sent (ID token
	// and userinfo, or the fields of GitHub's user), sorted, never their
	// values: for checking a claim mapping.
	ClaimNames []string
	// Checks are the checks of the sign-in in order, with their result,
	// for the test sign-in.
	Checks []Check
	// Warnings name what may surprise: an unverified email, a group
	// overage meshi ignores, a group name too long to keep.
	Warnings []string
}

// Check is one check of a sign-in.
type Check struct {
	// Name of the check: "id_token", "nonce", "domains", "organizations".
	Name string
	// Passed says whether it passed.
	Passed bool
	// Detail says what was compared, without secrets: "hd example.com in
	// domains [example.com]".
	Detail string
}

// Pass records a check that passed.
func (id *Identity) Pass(name, detail string) {
	id.Checks = append(id.Checks, Check{Name: name, Passed: true, Detail: Clip(detail, MaxCheckDetail)})
}

// Fail records a check that failed and returns its error, with code.
func (id *Identity) Fail(code, name, detail string) *Error {
	detail = Clip(detail, MaxCheckDetail)
	id.Checks = append(id.Checks, Check{Name: name, Passed: false, Detail: detail})
	return &Error{Code: code, Check: name, Message: detail}
}

// FailWith records a check that failed with e, and returns e.
func (id *Identity) FailWith(e *Error) *Error {
	id.Checks = append(id.Checks, Check{Name: e.Check, Passed: false, Detail: Clip(e.Message, MaxCheckDetail)})
	return e
}

// Warn records a warning, once.
func (id *Identity) Warn(format string, args ...any) {
	w := Clip(fmt.Sprintf(format, args...), MaxCheckDetail)
	if !slices.Contains(id.Warnings, w) && len(id.Warnings) < MaxWarnings {
		id.Warnings = append(id.Warnings, w)
	}
}

// Passed says whether every recorded check passed.
func (id *Identity) Passed() bool {
	for _, c := range id.Checks {
		if !c.Passed {
			return false
		}
	}
	return true
}

// Finish puts the provider's strings in the form meshi compares them in,
// within the limits of the objects that keep them, once the provider's
// answer is read: NFKC for the user name, the display name, the email
// and the groups (not the subject); repeated groups once; VerifiedEmail
// when p trusts the provider's verification. It refuses a missing or too
// long subject (invalid_token) and more than MaxGroups groups
// (too_many_groups).
func (id *Identity) Finish(p *config.ResolvedProvider) *Error {
	switch {
	case id.Subject == "":
		return id.Fail(authz.SignInInvalidToken, "subject", "the provider sent no subject")
	case len(id.Subject) > MaxSubjectLength:
		return id.Fail(authz.SignInInvalidToken, "subject", fmt.Sprintf("the subject has %d bytes, more than %d", len(id.Subject), MaxSubjectLength))
	case !utf8.ValidString(id.Subject):
		return id.Fail(authz.SignInInvalidToken, "subject", "the subject is not UTF-8")
	}
	id.Username = Clip(strings.TrimSpace(authz.Normalize(id.Username)), MaxUsernameLength)
	id.DisplayName = Clip(strings.TrimSpace(authz.Normalize(id.DisplayName)), MaxDisplayNameLength)
	id.Email = strings.TrimSpace(authz.Normalize(id.Email))
	if n := utf8.RuneCountInString(id.Email); n > MaxEmailLength {
		id.Warn("the email has %d characters, more than %d: not used", n, MaxEmailLength)
		id.Email = ""
	}
	if id.Email == "" {
		id.EmailVerified = false
	}
	id.VerifiedEmail = ""
	trusted := p != nil && p.EmailVerified
	switch {
	case id.Email == "" || !trusted:
		// A provider whose verification meshi does not use (entra,
		// github, oidc with emailVerified: ignore) has no verified email
		// and no warning about it.
	case !id.EmailVerified:
		id.Warn("the provider did not verify the email: Email bindings do not match it")
	default:
		id.VerifiedEmail = id.Email
	}

	// A map, not a search of the list: a provider may send a megabyte of
	// short group names.
	groups := make([]string, 0, min(len(id.Groups), MaxGroups+1))
	seen := make(map[string]bool, min(len(id.Groups), MaxGroups+1))
	for _, g := range id.Groups {
		g = authz.Normalize(g)
		switch {
		case g == "":
		case len(g) > MaxGroupLength:
			id.Warn("a group name of %d bytes, more than %d, is left out", len(g), MaxGroupLength)
		case !seen[g]:
			seen[g] = true
			groups = append(groups, g)
		}
	}
	id.Groups = groups
	if len(id.Groups) > MaxGroups {
		return id.Fail(authz.SignInTooManyGroups, "groups", fmt.Sprintf("the provider sent %d groups, more than %d", len(id.Groups), MaxGroups))
	}

	names := make([]string, 0, len(id.ClaimNames))
	seenNames := make(map[string]bool, len(id.ClaimNames))
	for _, n := range id.ClaimNames {
		n = Clip(Printable(n), MaxClaimNameLength)
		if n != "" && !seenNames[n] {
			seenNames[n] = true
			names = append(names, n)
		}
	}
	slices.Sort(names)
	if len(names) > MaxClaimNames {
		names = names[:MaxClaimNames]
	}
	id.ClaimNames = names
	return nil
}
