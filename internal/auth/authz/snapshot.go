// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// Where a binding comes from (Binding.Source).
const (
	// SourceConfiguration is a binding of auth.yaml, or the implicit
	// bootstrap binding: the API lists it and answers 409 to every change.
	SourceConfiguration = "configuration"
	// SourceRoleBinding is a MeshiRoleBinding object, made through the API
	// or with kubectl.
	SourceRoleBinding = "rolebinding"
)

// BootstrapBindingName names the implicit configuration binding that
// gives the bootstrap user user-admin and admin in all namespaces until
// role bindings of their own do, while local.bootstrap.username is set. The
// name is always reserved.
const BootstrapBindingName = "bootstrap"

// Binding gives one role in some namespaces, or all, to its subjects: a
// binding of auth.yaml, the implicit bootstrap binding, or a
// MeshiRoleBinding.
type Binding struct {
	Name string
	Role Role
	// Namespaces are namespace names, or ["*"] for all.
	Namespaces []string
	Subjects   []authv1alpha1.Subject
	// Description is free text.
	Description string
	// ExpiresAt, when set and not after now, makes the binding grant
	// nothing.
	ExpiresAt *time.Time
	// Source is SourceConfiguration or SourceRoleBinding.
	Source string
	// UserUID, when set, makes the binding match the MeshiUser of that
	// UID only, whatever Subjects say (the bootstrap binding: a user of
	// the same name made by someone else, or made again, gets nothing).
	UserUID types.UID
	// ResourceVersion is the MeshiRoleBinding's.
	ResourceVersion string
}

// BindingFromObject is the binding of a MeshiRoleBinding.
func BindingFromObject(obj *authv1alpha1.MeshiRoleBinding) Binding {
	b := Binding{
		Name:            obj.Name,
		Role:            Role(obj.Spec.Role),
		Namespaces:      slices.Clone(obj.Spec.Namespaces),
		Subjects:        slices.Clone(obj.Spec.Subjects),
		Description:     obj.Spec.Description,
		Source:          SourceRoleBinding,
		ResourceVersion: obj.ResourceVersion,
	}
	if obj.Spec.ExpiresAt != nil {
		t := obj.Spec.ExpiresAt.Time
		b.ExpiresAt = &t
	}
	return b
}

// Spec is the binding as a MeshiRoleBinding's spec.
func (b *Binding) Spec() authv1alpha1.MeshiRoleBindingSpec {
	s := authv1alpha1.MeshiRoleBindingSpec{
		Role:        string(b.Role),
		Namespaces:  slices.Clone(b.Namespaces),
		Subjects:    slices.Clone(b.Subjects),
		Description: b.Description,
	}
	if b.ExpiresAt != nil {
		t := metav1.NewTime(*b.ExpiresAt)
		s.ExpiresAt = &t
	}
	return s
}

// BootstrapBindings are the implicit configuration bindings of the
// bootstrap user: user-admin and admin in all namespaces, both named
// BootstrapBindingName, for the MeshiUser of that UID only. username is
// shown as their subject.
func BootstrapBindings(username string, uid types.UID) []Binding {
	subjects := []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: username}}
	out := make([]Binding, 0, 2)
	for _, r := range []Role{RoleUserAdmin, RoleAdmin} {
		out = append(out, Binding{
			Name:        BootstrapBindingName,
			Role:        r,
			Namespaces:  []string{AllNamespaces},
			Subjects:    slices.Clone(subjects),
			Description: "The first administrator, until they have role bindings of their own.",
			Source:      SourceConfiguration,
			UserUID:     uid,
		})
	}
	return out
}

// Expired says whether the binding grants nothing at now.
func (b *Binding) Expired(now time.Time) bool {
	return b.ExpiresAt != nil && !now.Before(*b.ExpiresAt)
}

// clone copies the binding's slices and time.
func (b Binding) clone() Binding {
	b.Namespaces = slices.Clone(b.Namespaces)
	b.Subjects = slices.Clone(b.Subjects)
	if b.ExpiresAt != nil {
		t := *b.ExpiresAt
		b.ExpiresAt = &t
	}
	return b
}

// ProviderRules are what bindings need to know of an identity provider.
type ProviderRules struct {
	// GroupsIgnoreCase compares group names without case, as GitHub does
	// with organizations and teams.
	GroupsIgnoreCase bool
}

// Snapshot is the role bindings at one moment: those of auth.yaml first,
// then the MeshiRoleBindings by name. It never changes; the
// BindingAuthorizer swaps a new one in when a binding or the
// configuration changes. Every method is safe for concurrent use.
type Snapshot struct {
	bindings  []Binding
	providers map[string]ProviderRules
	reserved  map[string]bool

	byUser    map[string][]int
	byUID     map[types.UID][]int
	byGroup   map[string]map[string][]int // provider, group key
	byEmail   map[string]map[string][]int // provider, email key
	bySubject map[string]map[string][]int // provider, subject key
}

// NewSnapshot indexes bindings (configuration bindings first) with the
// rules of the providers they name. The snapshot keeps its own copy.
func NewSnapshot(bindings []Binding, providers map[string]ProviderRules) *Snapshot {
	s := &Snapshot{
		providers: map[string]ProviderRules{},
		reserved:  map[string]bool{BootstrapBindingName: true},
		byUser:    map[string][]int{},
		byUID:     map[types.UID][]int{},
		byGroup:   map[string]map[string][]int{},
		byEmail:   map[string]map[string][]int{},
		bySubject: map[string]map[string][]int{},
	}
	for id, r := range providers {
		s.providers[id] = r
	}
	// Configuration bindings first, in their order; then the others by
	// name.
	var cfg, objs []Binding
	for _, b := range bindings {
		if b.Source == SourceConfiguration {
			cfg = append(cfg, b.clone())
		} else {
			objs = append(objs, b.clone())
		}
	}
	slices.SortStableFunc(objs, func(a, b Binding) int { return strings.Compare(a.Name, b.Name) })
	s.bindings = append(cfg, objs...)

	add := func(m map[string]map[string][]int, provider, key string, i int) {
		if m[provider] == nil {
			m[provider] = map[string][]int{}
		}
		if !slices.Contains(m[provider][key], i) {
			m[provider][key] = append(m[provider][key], i)
		}
	}
	for i := range s.bindings {
		b := &s.bindings[i]
		if b.Source == SourceConfiguration {
			s.reserved[b.Name] = true
		}
		if b.UserUID != "" {
			s.byUID[b.UserUID] = append(s.byUID[b.UserUID], i)
			continue
		}
		for _, sub := range b.Subjects {
			switch sub.Kind {
			case authv1alpha1.SubjectUser:
				if !slices.Contains(s.byUser[sub.Name], i) {
					s.byUser[sub.Name] = append(s.byUser[sub.Name], i)
				}
			case authv1alpha1.SubjectGroup:
				add(s.byGroup, sub.Provider, s.groupKey(sub.Provider, sub.Name), i)
			case authv1alpha1.SubjectEmail:
				add(s.byEmail, sub.Provider, emailKey(sub.Name), i)
			case authv1alpha1.SubjectSubject:
				add(s.bySubject, sub.Provider, sub.Name, i)
			}
		}
	}
	return s
}

// emptySnapshot holds no binding.
var emptySnapshot = NewSnapshot(nil, nil)

func (s *Snapshot) groupKey(provider, group string) string {
	g := Normalize(group)
	if s.providers[provider].GroupsIgnoreCase {
		g = strings.ToLower(g)
	}
	return g
}

// emailKey is an email as bindings compare it: NFKC, without case.
func emailKey(email string) string { return strings.ToLower(Normalize(email)) }

// Bindings returns every binding, configuration bindings first, as
// copies.
func (s *Snapshot) Bindings() []Binding {
	out := make([]Binding, len(s.bindings))
	for i, b := range s.bindings {
		out[i] = b.clone()
	}
	return out
}

// Configuration returns the configuration bindings of that name (the
// bootstrap name gives two), as copies.
func (s *Snapshot) Configuration(name string) []Binding {
	var out []Binding
	for _, b := range s.bindings {
		if b.Source == SourceConfiguration && b.Name == name {
			out = append(out, b.clone())
		}
	}
	return out
}

// Reserved says whether name is taken by a configuration binding (or is
// BootstrapBindingName): the API refuses to create a MeshiRoleBinding of
// that name (409).
func (s *Snapshot) Reserved(name string) bool { return s.reserved[name] }

// NamesUser says whether a binding, expired or not, has a User subject
// of that name. A provider user made at a first sign-in does not take
// such a name: the binding was written for another person (a user
// deleted since, or one not made yet), and a binding that expired may
// be renewed.
func (s *Snapshot) NamesUser(name string) bool { return len(s.byUser[name]) > 0 }

// NamedGroups returns those of groups that a Group subject of provider names,
// in a binding that is expired or not: all that the groups of a sign-in can
// give.
func (s *Snapshot) NamedGroups(provider string, groups []string) []string {
	named := s.byGroup[provider]
	var out []string
	for _, g := range groups {
		if len(named[s.groupKey(provider, g)]) > 0 && !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

// GroupGives says whether a binding that has not expired at now gives perm in
// all namespaces to some group of provider.
func (s *Snapshot) GroupGives(provider string, perm Permission, now time.Time) bool {
	for _, is := range s.byGroup[provider] {
		for _, i := range is {
			b := &s.bindings[i]
			if !b.Expired(now) && b.Role.Has(perm) && slices.Equal(b.Namespaces, []string{AllNamespaces}) {
				return true
			}
		}
	}
	return false
}

// HasRoleBinding says whether the snapshot holds a MeshiRoleBinding of that
// name.
func (s *Snapshot) HasRoleBinding(name string) bool {
	return slices.ContainsFunc(s.bindings, func(b Binding) bool { return b.Source == SourceRoleBinding && b.Name == name })
}

// Providers returns the rules of the providers the snapshot knows.
func (s *Snapshot) Providers() map[string]ProviderRules {
	out := make(map[string]ProviderRules, len(s.providers))
	for id, r := range s.providers {
		out[id] = r
	}
	return out
}

// Matches says whether b names p, expired or not: a User subject with
// p's user name, a Group subject with one of p's groups, an Email subject
// with p's verified email, or a Subject subject with p's subject, each
// of p's provider. A binding with UserUID matches p's UID only. Only
// principals of kind User match. Groups and emails are compared in NFKC;
// emails, and a GitHub provider's groups, without case. A subject is
// opaque and compared exactly: on a provider whose subject a person can
// choose, NFKC would let 'ａｄｍｉｎ' (fullwidth) stand for 'admin'.
func (s *Snapshot) Matches(b *Binding, p *Principal) bool {
	if b == nil || p == nil || p.Kind != KindUser {
		return false
	}
	if b.UserUID != "" {
		return p.UserUID != "" && p.UserUID == b.UserUID
	}
	var email string
	if p.Email != "" {
		email = emailKey(p.Email)
	}
	for _, sub := range b.Subjects {
		switch sub.Kind {
		case authv1alpha1.SubjectUser:
			if p.User != "" && sub.Provider == "" && sub.Name == p.User {
				return true
			}
		case authv1alpha1.SubjectGroup:
			if p.Provider == "" || sub.Provider != p.Provider {
				continue
			}
			key := s.groupKey(sub.Provider, sub.Name)
			for _, g := range p.Groups {
				if s.groupKey(p.Provider, g) == key {
					return true
				}
			}
		case authv1alpha1.SubjectEmail:
			if email != "" && p.Provider != "" && sub.Provider == p.Provider && emailKey(sub.Name) == email {
				return true
			}
		case authv1alpha1.SubjectSubject:
			if p.Subject != "" && p.Provider != "" && sub.Provider == p.Provider && sub.Name == p.Subject {
				return true
			}
		}
	}
	return false
}

// candidates returns the indexes of the bindings that may match p, in
// the snapshot's order.
func (s *Snapshot) candidates(p *Principal) []int {
	var out []int
	add := func(is []int) {
		for _, i := range is {
			if !slices.Contains(out, i) {
				out = append(out, i)
			}
		}
	}
	if p.User != "" {
		add(s.byUser[p.User])
	}
	if p.UserUID != "" {
		add(s.byUID[p.UserUID])
	}
	if p.Provider != "" {
		if m := s.byGroup[p.Provider]; m != nil {
			for _, g := range p.Groups {
				add(m[s.groupKey(p.Provider, g)])
			}
		}
		if m := s.byEmail[p.Provider]; m != nil && p.Email != "" {
			add(m[emailKey(p.Email)])
		}
		if m := s.bySubject[p.Provider]; m != nil && p.Subject != "" {
			add(m[p.Subject])
		}
	}
	slices.Sort(out)
	return out
}

// Matching returns the bindings that match p and have not expired at
// now, in the snapshot's order, as copies: what the test sign-in shows,
// and, at a provider user's first sign-in, whether anything allows them.
func (s *Snapshot) Matching(p *Principal, now time.Time) []Binding {
	if p == nil || p.Kind != KindUser {
		return nil
	}
	var out []Binding
	for _, i := range s.candidates(p) {
		b := &s.bindings[i]
		if !b.Expired(now) && s.Matches(b, p) {
			out = append(out, b.clone())
		}
	}
	return out
}

// Grants returns what p holds at now: for a shared token (kind Token)
// admin or viewer in all namespaces; for a user (kind User) the roles of
// the bindings that match p and have not expired; nothing for any other
// principal.
func (s *Snapshot) Grants(p *Principal, now time.Time) Grants {
	if p == nil {
		return Grants{}
	}
	switch p.Kind {
	case KindToken:
		if p.TokenRole == RoleAdmin || p.TokenRole == RoleViewer {
			return FixedGrants(p.TokenRole)
		}
		return Grants{}
	case KindUser:
		var bs []*Binding
		for _, i := range s.candidates(p) {
			b := &s.bindings[i]
			if !b.Expired(now) && s.Matches(b, p) {
				bs = append(bs, b)
			}
		}
		return grantsOf(bs)
	default:
		return Grants{}
	}
}

// grantsOf merges bindings into grants: one RoleGrant per role, in the
// order of the role table, with the namespaces sorted ("*" alone when a
// binding gives all) and the binding names sorted.
func grantsOf(bs []*Binding) Grants {
	var g Grants
	for _, d := range roleTable {
		var rg RoleGrant
		all := false
		for _, b := range bs {
			if b.Role != d.Name {
				continue
			}
			if !slices.Contains(rg.Bindings, b.Name) {
				rg.Bindings = append(rg.Bindings, b.Name)
			}
			for _, ns := range b.Namespaces {
				switch {
				case ns == AllNamespaces:
					all = true
				case ns != "" && !slices.Contains(rg.Namespaces, ns):
					rg.Namespaces = append(rg.Namespaces, ns)
				}
			}
		}
		if rg.Bindings == nil {
			continue
		}
		if all {
			rg.Namespaces = []string{AllNamespaces}
		}
		if d.AllNamespacesOnly && !all {
			// A user-admin binding with a namespace list gives nothing;
			// the CRD and the API refuse such a binding.
			continue
		}
		if len(rg.Namespaces) == 0 {
			continue
		}
		slices.Sort(rg.Namespaces)
		slices.Sort(rg.Bindings)
		rg.Role = d.Name
		g.Roles = append(g.Roles, rg)
	}
	return g
}

// AnyBindingGives says whether a binding that has not expired at now
// gives perm, in any namespace, leaving out the implicit bootstrap
// bindings: the bootstrap user is made only when no other binding gives
// access.manage, and meshi warns while one does and the bootstrap user
// is still set.
func (s *Snapshot) AnyBindingGives(perm Permission, now time.Time) bool {
	for i := range s.bindings {
		b := &s.bindings[i]
		if b.UserUID != "" || b.Expired(now) || !b.Role.Has(perm) {
			continue
		}
		if b.Role.AllNamespacesOnly() && !slices.Equal(b.Namespaces, []string{AllNamespaces}) {
			continue
		}
		return true
	}
	return false
}
