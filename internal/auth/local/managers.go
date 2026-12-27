// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// This file says who is inactive. A user who has not signed in for
// users.inactiveAfter is, except for the last person who can manage access:
// nobody could reactivate them. And it says who is the only one, so that they
// add somebody before they lose their phone.

// Users lists every MeshiUser.
type Users func(ctx context.Context) ([]authv1alpha1.MeshiUser, error)

// Inactive says whether u is refused for a time without a sign-in: Overdue,
// and not the last person who can manage access. That is the one of them who
// signed in last, when the time is up for all of them; the others stay out.
//
// Who can manage access is counted as a sign-in counts it: by the role
// bindings of snap that name the user or, for a user of an identity provider,
// a group; and only of users who can sign in. groups are those of u's sign-in
// now; nil takes those of the last one. snap nil has no bindings. users is
// asked only when u is overdue and can manage access.
func (set Settings) Inactive(ctx context.Context, u *authv1alpha1.MeshiUser, groups []string, snap *authz.Snapshot, users Users, now time.Time) (bool, error) {
	if !Overdue(u, set.InactiveAfter, now) {
		return false, nil
	}
	if snap == nil || !manages(u, groups, snap, now) {
		return true, nil
	}
	all, err := users(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range set.otherManagers(u, snap, all, now) {
		if !Overdue(v, set.InactiveAfter, now) {
			return true, nil
		}
		if c := LastActive(v).Compare(LastActive(u)); c > 0 || (c == 0 && v.Name < u.Name) {
			return true, nil
		}
	}
	return false, nil
}

// otherManagers are those of all who can manage access beside u, and can sign
// in, were it not for a time without a sign-in.
func (set Settings) otherManagers(u *authv1alpha1.MeshiUser, snap *authz.Snapshot, all []authv1alpha1.MeshiUser, now time.Time) []*authv1alpha1.MeshiUser {
	var out []*authv1alpha1.MeshiUser
	for i := range all {
		v := &all[i]
		if v.UID != u.UID && set.canSignIn(v, now) && (manages(v, nil, snap, now) || mayManage(v, snap, now)) {
			out = append(out, v)
		}
	}
	return out
}

// OnlyManager says whether nobody but u can manage access. It counts who can
// as Inactive does, with groups as there, and of all users those who are not
// inactive. Where a role binding lets somebody manage access whom meshi has not
// seen, as anybody in a group of an identity provider, nobody is the only one.
func (set Settings) OnlyManager(u *authv1alpha1.MeshiUser, groups []string, snap *authz.Snapshot, all []authv1alpha1.MeshiUser, now time.Time) bool {
	if snap == nil || !manages(u, groups, snap, now) || set.unseenManager(snap, all, now) {
		return false
	}
	for _, v := range set.otherManagers(u, snap, all, now) {
		if !Overdue(v, set.InactiveAfter, now) {
			return false
		}
	}
	return true
}

// unseenManager says whether a role binding lets somebody manage access who is
// none of all: somebody in a group, or with an email or a subject, of an
// identity provider that is there.
func (set Settings) unseenManager(snap *authz.Snapshot, all []authv1alpha1.MeshiUser, now time.Time) bool {
	for _, b := range snap.Bindings() {
		if b.UserUID != "" || b.Expired(now) || !b.Role.Has(authz.AccessManage) || !slices.Equal(b.Namespaces, []string{authz.AllNamespaces}) {
			continue
		}
		for _, sub := range b.Subjects {
			if _, ok := set.providers[sub.Provider]; !ok || sub.Kind == authv1alpha1.SubjectUser {
				continue
			}
			if sub.Kind == authv1alpha1.SubjectGroup {
				return true
			}
			one := authz.Binding{Subjects: []authv1alpha1.Subject{sub}}
			if !slices.ContainsFunc(all, func(v authv1alpha1.MeshiUser) bool { return snap.Matches(&one, authz.PrincipalOfUser(&v)) }) {
				return true
			}
		}
	}
	return false
}

// manages says whether u can manage access with groups, or with those of the
// last sign-in when groups is nil.
func manages(u *authv1alpha1.MeshiUser, groups []string, snap *authz.Snapshot, now time.Time) bool {
	p := authz.PrincipalOfUser(u)
	if groups == nil {
		groups, _ = signInGroups(u)
	}
	p.Groups = groups
	return snap.Grants(p, now).Can(authz.AccessManage, authz.AllNamespaces)
}

// mayManage says whether nobody knows if u can manage access: the groups of
// their last sign-in were not recorded, and a group of their provider can.
// They count as somebody who can until they sign in again.
func mayManage(u *authv1alpha1.MeshiUser, snap *authz.Snapshot, now time.Time) bool {
	if u.Spec.External == nil || u.Status.LastSignIn == nil {
		return false
	}
	_, known := signInGroups(u)
	return !known && snap.GroupGives(u.Spec.External.Provider, authz.AccessManage, now)
}

// canSignIn says whether u could sign in now, were it not for a time without
// a sign-in or a lockout, which ends by itself.
func (set Settings) canSignIn(u *authv1alpha1.MeshiUser, now time.Time) bool {
	switch {
	case u.Spec.Disabled || !u.DeletionTimestamp.IsZero():
		return false
	case u.Spec.Type == authv1alpha1.UserLocal:
		return set.Enabled && hasPassword(u) && !temporaryExpired(u, now)
	case u.Spec.External != nil:
		_, ok := set.providers[u.Spec.External.Provider]
		return ok
	}
	return false
}

// maxSignInGroups bounds the groups kept on a user.
const maxSignInGroups = 100

// SignInGroups is the value of authv1alpha1.AnnotationSignInGroups for a
// sign-in with groups: those that a role binding of snap names.
func SignInGroups(snap *authz.Snapshot, provider string, groups []string) string {
	named := []string{}
	if snap != nil {
		named = append(named, snap.NamedGroups(provider, groups)...)
	}
	slices.Sort(named)
	b, err := json.Marshal(named[:min(len(named), maxSignInGroups)])
	if err != nil {
		return "[]"
	}
	return string(b)
}

// signInGroups are the groups of u's last sign-in that a role binding named
// then; ok is false when they were not recorded.
func signInGroups(u *authv1alpha1.MeshiUser) (groups []string, ok bool) {
	v, ok := u.Annotations[authv1alpha1.AnnotationSignInGroups]
	if !ok || json.Unmarshal([]byte(v), &groups) != nil {
		return nil, false
	}
	return groups, true
}

// inactive is Settings.Inactive with the role bindings and the users as they
// are past the cache: at a start, and in a command, there is no other copy.
func (s *Service) inactive(ctx context.Context, u *authv1alpha1.MeshiUser, now time.Time) (bool, error) {
	set := s.Settings()
	if !Overdue(u, set.InactiveAfter, now) {
		return false, nil
	}
	snap, err := s.liveBindings(ctx, set)
	if err != nil {
		return false, err
	}
	return set.Inactive(ctx, u, nil, snap, s.liveUsers, now)
}

// liveUsers lists every MeshiUser past the cache.
func (s *Service) liveUsers(ctx context.Context) ([]authv1alpha1.MeshiUser, error) {
	var l authv1alpha1.MeshiUserList
	if err := s.api.List(ctx, &l, client.InNamespace(s.ns)); err != nil {
		return nil, fmt.Errorf("listing the users: %w", err)
	}
	return l.Items, nil
}

// liveBindings are the role bindings of auth.yaml and of the objects, read
// past the cache, and the implicit one of a bootstrap user who has none of
// their own yet.
func (s *Service) liveBindings(ctx context.Context, set Settings) (*authz.Snapshot, error) {
	bindings := authz.NewBindingAuthorizer(s.ns, s.now)
	bindings.SetConfiguration(set.bindings, set.providers)
	if err := bindings.Sync(ctx, s.api); err != nil {
		return nil, err
	}
	if set.Enabled && set.Bootstrap != "" && validName(set.Bootstrap) {
		u, err := s.liveUser(ctx, set.Bootstrap)
		if err != nil {
			return nil, err
		}
		if u != nil && s.isBootstrapUser(u, set) && !hasOwnBindings(u) {
			bindings.SetBootstrap(u.Name, u.UID)
		}
	}
	return bindings.Snapshot(), nil
}
