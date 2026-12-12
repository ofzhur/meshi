// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// listDetail is how many entries of a list a check's detail names.
const listDetail = 10

// CheckRestrictions checks the restrictions of p that the identity's
// groups and email decide, records each as a check, and returns the
// first that fails: allowedGroups (restricted), allowedEmailDomains on a
// verified email (email_unverified when the email is not verified,
// restricted otherwise) and GitHub's teams (restricted). A provider
// restricted by the provider itself records that as a passed check.
// Google's domains, Entra's tenant and GitHub's organizations need the
// provider's own claims or calls; the presets check them.
//
// Groups are compared in NFKC, GitHub's without case; email domains
// without case.
func CheckRestrictions(p *config.ResolvedProvider, id *Identity) *Error {
	var first *Error
	fail := func(e *Error) {
		if first == nil {
			first = e
		}
	}
	ignoreCase := p.Preset == config.PresetGitHub

	if len(p.AllowedGroups) > 0 {
		if g, ok := firstMember(id.Groups, p.AllowedGroups, ignoreCase); ok {
			id.Pass("allowed_groups", fmt.Sprintf("%s in allowedGroups", g))
		} else {
			fail(id.Fail(authz.SignInRestricted, "allowed_groups",
				fmt.Sprintf("none of the person's %d groups is in allowedGroups %s", len(id.Groups), list(p.AllowedGroups))))
		}
	}

	if len(p.AllowedEmailDomains) > 0 {
		domain := emailDomain(id.Email)
		switch {
		case id.Email == "":
			fail(id.Fail(authz.SignInRestricted, "allowed_email_domains", "the provider sent no email, and allowedEmailDomains needs one"))
		case id.VerifiedEmail == "":
			fail(id.Fail(authz.SignInEmailUnverified, "allowed_email_domains", "the provider did not verify the email, and allowedEmailDomains counts only verified ones"))
		case !slices.ContainsFunc(p.AllowedEmailDomains, func(d string) bool { return strings.EqualFold(authz.Normalize(d), domain) }):
			fail(id.Fail(authz.SignInRestricted, "allowed_email_domains", fmt.Sprintf("the email's domain %s is not in allowedEmailDomains %s", domain, list(p.AllowedEmailDomains))))
		default:
			id.Pass("allowed_email_domains", fmt.Sprintf("%s in allowedEmailDomains", domain))
		}
	}

	if len(p.Teams) > 0 {
		if t, ok := firstMember(id.Groups, p.Teams, true); ok {
			id.Pass("teams", fmt.Sprintf("%s in teams", t))
		} else {
			fail(id.Fail(authz.SignInRestricted, "teams", fmt.Sprintf("the person is in none of the teams %s", list(p.Teams))))
		}
	}

	if p.RestrictedByProvider {
		id.Pass("restricted_by_provider", "the provider lets only people meant for meshi sign in (restrictedByProvider)")
	}
	return first
}

// firstMember returns the first of groups that allowed names.
func firstMember(groups, allowed []string, ignoreCase bool) (string, bool) {
	key := func(s string) string {
		s = authz.Normalize(s)
		if ignoreCase {
			s = strings.ToLower(s)
		}
		return s
	}
	keys := make([]string, len(allowed))
	for i, a := range allowed {
		keys[i] = key(a)
	}
	for _, g := range groups {
		if slices.Contains(keys, key(g)) {
			return g, true
		}
	}
	return "", false
}

// emailDomain is the part of email after its last @, in lower case; ""
// without one.
func emailDomain(email string) string {
	i := strings.LastIndexByte(email, '@')
	if i < 0 || i == len(email)-1 {
		return ""
	}
	return strings.ToLower(email[i+1:])
}

// list writes a list for a check's detail: [a, b, c], with "and N more"
// past listDetail entries.
func list(items []string) string {
	if len(items) <= listDetail {
		return "[" + strings.Join(items, ", ") + "]"
	}
	return fmt.Sprintf("[%s and %d more]", strings.Join(items[:listDetail], ", "), len(items)-listDetail)
}

// ContainsFold says whether list holds s without case (domains, GUIDs).
func ContainsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// List writes a list for a check's detail: [a, b, c], cut after ten
// entries.
func List(items []string) string { return list(items) }
