// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/util/validation"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// The rules for changing access (design section 4.4), as the
// administration API applies them:
//
//  1. Nobody grants a permission they do not hold: the caller must hold
//     every permission of a binding's role in every namespace of the
//     binding (403 escalation); for an update, of the binding as it is
//     and as it would be.
//  2. Nobody creates, changes or deletes a binding that names
//     themselves: their user, one of their groups, their email or their
//     subject (403 self_grant).
//  3. The last user-admin stays: a change after which no enabled user
//     holds access.manage is refused (409 last_user_admin).
//  4. user-admin applies to all namespaces only.
//  5. Nobody gains access through someone else's credentials: a
//     password or MFA reset needs every permission the user holds, and
//     creating a local user needs every permission the bindings that
//     already name that user give (403 escalation).
//  6. Configuration binding names are reserved (409).
//
// MeshiRoleBindings written with kubectl are not checked: write access to
// them in meshi's namespace equals full control of meshi.

// Codes of the API's answers that are not authentication codes.
const (
	codeConflict = "conflict" // 409, as the API's other conflicts
	codeInvalid  = "invalid"  // 422, as the API's other invalid requests
)

// Limits of a binding, as the CRD's.
const (
	maxBindingNamespaces   = 256
	maxBindingSubjects     = 256
	maxSubjectNameLength   = 512
	maxDescriptionLength   = 1024
	maxProviderIDLength    = 32
	maxBindingNameLength   = validation.DNS1123SubdomainMaxLength
	maxNamespaceNameLength = validation.DNS1123LabelMaxLength
)

// RuleError is a change of access the rules refuse. Its AuthError is the
// API's answer; Permission and Namespace name what an escalation lacks.
type RuleError struct {
	AuthError
	// Permission the caller lacks (escalation, forbidden).
	Permission Permission
	// Namespace where the caller lacks it ("*" for all namespaces).
	Namespace string
}

func (e *RuleError) Error() string { return e.AuthError.Error() }

// Unwrap gives the AuthError, for errors.As.
func (e *RuleError) Unwrap() error { return &e.AuthError }

func ruleError(status int, code, msg string) *RuleError {
	return &RuleError{AuthError: AuthError{Status: status, Code: code, Message: msg}}
}

// namespaceText names a namespace in a message.
func namespaceText(ns string) string {
	if ns == "" || ns == AllNamespaces {
		return "all namespaces"
	}
	return "namespace " + ns
}

// ValidateBinding checks a binding's shape, as the CRD does: a role, one
// to 256 namespaces ("*" alone, or names), user-admin in all namespaces
// only, one to 256 subjects with a provider for Group, Email and Subject
// and none for User. It does not check that providers or users exist.
func ValidateBinding(b *Binding) error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	switch {
	case b.Name == "":
		add("name is empty")
	case len(validation.IsDNS1123Subdomain(b.Name)) > 0:
		add("name %q is not a lower-case DNS name of at most %d characters", b.Name, maxBindingNameLength)
	}
	if !b.Role.Valid() {
		add("role %q is not viewer, operator, admin or user-admin", b.Role)
	}
	switch n := len(b.Namespaces); {
	case n == 0:
		add("namespaces is empty: give [\"*\"] for all namespaces, or names")
	case n > maxBindingNamespaces:
		add("namespaces has %d entries, at most %d", n, maxBindingNamespaces)
	}
	seen := map[string]bool{}
	for _, ns := range b.Namespaces {
		switch {
		case seen[ns]:
			add("namespace %q is listed twice", ns)
		case ns == AllNamespaces:
			if len(b.Namespaces) > 1 {
				add("\"*\" stands alone: all namespaces, or a list of names")
			}
		case len(validation.IsDNS1123Label(ns)) > 0:
			add("namespace %q is not a namespace name (a lower-case DNS label of at most %d characters)", ns, maxNamespaceNameLength)
		}
		seen[ns] = true
	}
	if b.Role.AllNamespacesOnly() && !slices.Equal(b.Namespaces, []string{AllNamespaces}) {
		add("%s applies to all namespaces: namespaces must be [\"*\"]", b.Role)
	}
	switch n := len(b.Subjects); {
	case n == 0 && b.UserUID == "":
		add("subjects is empty")
	case n > maxBindingSubjects:
		add("subjects has %d entries, at most %d", n, maxBindingSubjects)
	}
	for i, s := range b.Subjects {
		if err := ValidateSubject(s); err != nil {
			add("subjects[%d]: %w", i, err)
		}
	}
	if n := utf8.RuneCountInString(b.Description); n > maxDescriptionLength {
		add("description has %d characters, at most %d", n, maxDescriptionLength)
	}
	return errors.Join(errs...)
}

// ValidateSubject checks a subject's shape: a known kind, a provider for
// Group, Email and Subject (a DNS label of at most 32 characters) and
// none for User, and a name of 1 to 512 characters (a MeshiUser name for
// User, an address for Email).
func ValidateSubject(s authv1alpha1.Subject) error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	switch s.Kind {
	case authv1alpha1.SubjectUser:
		if s.Provider != "" {
			add("a User subject names a MeshiUser and has no provider")
		}
	case authv1alpha1.SubjectGroup, authv1alpha1.SubjectEmail, authv1alpha1.SubjectSubject:
		switch {
		case s.Provider == "":
			add("a %s subject needs the provider", s.Kind)
		case len(s.Provider) > maxProviderIDLength || len(validation.IsDNS1123Label(s.Provider)) > 0:
			add("provider %q is not a provider ID (a lower-case DNS label of at most %d characters)", s.Provider, maxProviderIDLength)
		}
	default:
		add("kind %q is not User, Group, Email or Subject", s.Kind)
	}
	switch n := utf8.RuneCountInString(s.Name); {
	case n == 0:
		add("name is empty")
	case n > maxSubjectNameLength:
		add("name has %d characters, at most %d", n, maxSubjectNameLength)
	case s.Kind == authv1alpha1.SubjectUser && len(validation.IsDNS1123Subdomain(s.Name)) > 0:
		add("user %q is not a MeshiUser name (a lower-case DNS name)", s.Name)
	case s.Kind == authv1alpha1.SubjectEmail && !looksLikeEmail(s.Name):
		add("email %q is not an address", s.Name)
	}
	return errors.Join(errs...)
}

// looksLikeEmail says whether s has one @ with something on both sides
// and no space.
func looksLikeEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && domain != "" && !strings.Contains(domain, "@") && !strings.ContainsAny(s, " \t\r\n")
}

// requireManager refuses a caller that may not change access: not a
// user, or without access.manage. Shared tokens never manage access.
func requireManager(caller *Principal) error {
	if caller == nil || caller.Kind != KindUser {
		e := ruleError(http.StatusForbidden, CodeForbidden, "access is changed by a signed-in person with access.manage, not by a shared token")
		e.Permission, e.Namespace = AccessManage, AllNamespaces
		return e
	}
	if !caller.Can(AccessManage, AllNamespaces) {
		e := ruleError(http.StatusForbidden, CodeForbidden, "changing access needs access.manage (role user-admin)")
		e.Permission, e.Namespace = AccessManage, AllNamespaces
		return e
	}
	return nil
}

// CheckCovers refuses (403 escalation) when g holds a permission, in a
// namespace, that caller does not hold there: g are the grants of a
// binding to be made, or of a user whose credentials are to be reset.
func CheckCovers(caller *Principal, g Grants) error {
	for _, rg := range g.Roles {
		for _, perm := range rg.Role.Permissions() {
			for _, ns := range rg.Namespaces {
				if caller.Can(perm, ns) {
					continue
				}
				e := ruleError(http.StatusForbidden, CodeEscalation,
					fmt.Sprintf("this would give %s in %s, which you do not hold there", perm, namespaceText(ns)))
				e.Permission, e.Namespace = perm, ns
				if e.Namespace == "" {
					e.Namespace = AllNamespaces
				}
				return e
			}
		}
	}
	return nil
}

// bindingGrants are the grants a binding gives, expired or not.
func bindingGrants(b *Binding) Grants {
	return grantsOf([]*Binding{b})
}

// CheckBindingChange applies the rules to a change of a MeshiRoleBinding
// through the API: a creation (before nil), an update, or a deletion
// (after nil). users are every MeshiUser, for the last user-admin rule.
// The error is a *RuleError: 403 forbidden without access.manage, 409
// conflict for a configuration binding or a reserved name, 422 invalid
// for a malformed binding, 403 self_grant, 403 escalation, 409
// last_user_admin.
func (s *Snapshot) CheckBindingChange(caller *Principal, before, after *Binding, users []authv1alpha1.MeshiUser, now time.Time) error {
	if err := requireManager(caller); err != nil {
		return err
	}
	if before == nil && after == nil {
		return ruleError(http.StatusUnprocessableEntity, codeInvalid, "no binding to change")
	}
	if before != nil && before.Source == SourceConfiguration {
		return ruleError(http.StatusConflict, codeConflict,
			fmt.Sprintf("binding %s is part of the configuration (auth.yaml); change it there", before.Name))
	}
	if after != nil {
		if err := ValidateBinding(after); err != nil {
			return ruleError(http.StatusUnprocessableEntity, codeInvalid, err.Error())
		}
		if before == nil && s.Reserved(after.Name) {
			return ruleError(http.StatusConflict, codeConflict,
				fmt.Sprintf("the name %s is taken by a binding of the configuration", after.Name))
		}
		if before != nil && before.Name != after.Name {
			return ruleError(http.StatusUnprocessableEntity, codeInvalid, "a binding's name cannot change")
		}
	}
	// Rule 2: neither the binding as it is nor as it would be may name
	// the caller.
	for _, b := range []*Binding{before, after} {
		if b != nil && s.Matches(b, caller) {
			return ruleError(http.StatusForbidden, CodeSelfGrant,
				fmt.Sprintf("binding %s names you; another user-admin must change it", b.Name))
		}
	}
	// Rule 1 (and 4, through ValidateBinding). An update is checked as a
	// new binding as it is and as it would be: a binding that gives more
	// than the caller holds is changed only by someone who holds it (as
	// in Kubernetes, where a binding's role cannot change). A deletion
	// gives nobody anything and is not checked.
	if before != nil && after != nil {
		if err := CheckCovers(caller, bindingGrants(before)); err != nil {
			return err
		}
	}
	if after != nil {
		if err := CheckCovers(caller, bindingGrants(after)); err != nil {
			return err
		}
	}
	// Rule 3.
	afterAll := make([]Binding, 0, len(s.bindings)+1)
	for _, b := range s.bindings {
		if before != nil && b.Source != SourceConfiguration && b.Name == before.Name {
			continue
		}
		afterAll = append(afterAll, b)
	}
	if after != nil {
		a := after.clone()
		a.Source = SourceRoleBinding
		afterAll = append(afterAll, a)
	}
	if s.managersPresent(s.bindings, users, now) && !s.managersPresent(afterAll, users, now) {
		return lastUserAdminError()
	}
	return nil
}

func lastUserAdminError() *RuleError {
	return ruleError(http.StatusConflict, CodeLastUserAdmin,
		"after this change no enabled user would hold access.manage; give another user user-admin first")
}

// CheckUserChange applies the last user-admin rule to a change of users
// (disabling or deleting one): usersBefore and usersAfter are every
// MeshiUser before and after the change. The error is a *RuleError, 409
// last_user_admin.
func (s *Snapshot) CheckUserChange(usersBefore, usersAfter []authv1alpha1.MeshiUser, now time.Time) error {
	if s.managersPresent(s.bindings, usersBefore, now) && !s.managersPresent(s.bindings, usersAfter, now) {
		return lastUserAdminError()
	}
	return nil
}

// CheckUserCreation applies rule 5 to creating the local user name: the
// caller must hold every permission that bindings already naming that
// user give (a user deleted and made again under the same name would
// otherwise come back with a password the caller knows). The error is a
// *RuleError: 403 forbidden or 403 escalation.
func (s *Snapshot) CheckUserCreation(caller *Principal, name string, now time.Time) error {
	if err := requireManager(caller); err != nil {
		return err
	}
	return CheckCovers(caller, s.Grants(&Principal{Kind: KindUser, User: name}, now))
}

// CheckCredentialReset applies rule 5 to a password or MFA reset of
// target by caller: not of oneself (403 forbidden), and only when the
// caller holds every permission the target holds (403 escalation).
func (s *Snapshot) CheckCredentialReset(caller *Principal, target *authv1alpha1.MeshiUser, now time.Time) error {
	if err := requireManager(caller); err != nil {
		return err
	}
	if target == nil {
		return ruleError(http.StatusUnprocessableEntity, codeInvalid, "no user to reset")
	}
	if (caller.UserUID != "" && caller.UserUID == target.UID) || (caller.User != "" && caller.User == target.Name) {
		return ruleError(http.StatusForbidden, CodeForbidden,
			"you cannot reset your own credentials; change your password or authenticator in your account")
	}
	return CheckCovers(caller, s.Grants(PrincipalOfUser(target), now))
}

// PrincipalOfUser is the principal a MeshiUser signs in as, without the
// groups of a sign-in: its name and UID, and for a provider user the
// provider, the subject and the pinned email. Its grants are what
// bindings give the user outside a session (Group bindings need a
// session's groups).
func PrincipalOfUser(u *authv1alpha1.MeshiUser) *Principal {
	p := &Principal{
		Name:        UserName(u.Name),
		Kind:        KindUser,
		User:        u.Name,
		UserUID:     u.UID,
		DisplayName: u.Spec.DisplayName,
		Method:      MethodLocal,
	}
	if ext := u.Spec.External; u.Spec.Type == authv1alpha1.UserExternal && ext != nil {
		p.Method = ""
		p.Provider = ext.Provider
		p.Subject = ext.Subject
		p.Email = ext.Email
	}
	return p
}

// managersPresent says whether some enabled user holds access.manage
// through bindings, for the last user-admin rule. A user-admin binding
// that has not expired counts when it names an enabled MeshiUser (by
// name, by UID for the bootstrap binding, by subject or by pinned email).
// A configuration binding's Group, Email or Subject subject counts as
// present: the API cannot remove it, and a person can sign in with it. A
// MeshiRoleBinding's Group subject does not count: who is in the group is
// known only at sign-in.
func (s *Snapshot) managersPresent(bindings []Binding, users []authv1alpha1.MeshiUser, now time.Time) bool {
	enabled := make([]*authv1alpha1.MeshiUser, 0, len(users))
	for i := range users {
		u := &users[i]
		if !u.Spec.Disabled && u.DeletionTimestamp == nil {
			enabled = append(enabled, u)
		}
	}
	for i := range bindings {
		b := &bindings[i]
		if b.Expired(now) || !b.Role.Has(AccessManage) || !slices.Equal(b.Namespaces, []string{AllNamespaces}) {
			continue
		}
		if b.UserUID != "" {
			for _, u := range enabled {
				if u.UID == b.UserUID {
					return true
				}
			}
			continue
		}
		for _, sub := range b.Subjects {
			if sub.Kind != authv1alpha1.SubjectUser && b.Source == SourceConfiguration {
				return true
			}
			for _, u := range enabled {
				if s.Matches(&Binding{Subjects: []authv1alpha1.Subject{sub}}, PrincipalOfUser(u)) {
					return true
				}
			}
		}
	}
	return false
}

// RFC 8176 authentication method references, by factor type. user,
// geo, rba, mca, wia and unknown values are no factor.
var (
	amrKnow = []string{"pwd", "pin", "kba"}
	amrHave = []string{"otp", "hwk", "swk", "sms", "tel", "sc", "pop"}
	amrAre  = []string{"fpt", "face", "iris", "retina", "vbm"}
)

// AMRShowsMFA says whether an ID token's amr shows multi-factor
// authentication (requireMFA): the value mfa, or values of two different
// factor types of RFC 8176 (something you know: pwd, pin, kba; something
// you have: otp, hwk, swk, sms, tel, sc, pop; something you are: fpt,
// face, iris, retina, vbm). One value alone (otp, hwk, pop) is not MFA,
// and neither is pwd with user: user presence, geolocation, risk-based
// and other values count as no factor.
func AMRShowsMFA(amr []string) bool {
	var know, have, are bool
	for _, v := range amr {
		switch {
		case v == "mfa":
			return true
		case slices.Contains(amrKnow, v):
			know = true
		case slices.Contains(amrHave, v):
			have = true
		case slices.Contains(amrAre, v):
			are = true
		}
	}
	n := 0
	for _, f := range []bool{know, have, are} {
		if f {
			n++
		}
	}
	return n >= 2
}
