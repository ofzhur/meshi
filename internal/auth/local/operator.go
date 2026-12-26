// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/secrets"
)

// This file is for the operator of a meshi with a database, who uses
// meshi's commands (internal/command) where kubectl is the way in
// Kubernetes. Whoever can run them can write the database, so nothing
// here asks for a role.

// UserOverview is a user with the state and the roles of this moment.
type UserOverview struct {
	User  authv1alpha1.MeshiUser
	State authv1alpha1.UserState
	Roles []authz.RoleGrant
}

// Users returns every user, by name, with what the role bindings of the
// objects and of auth.yaml give them.
func (s *Service) Users(ctx context.Context) ([]UserOverview, error) {
	users, err := s.liveUsers(ctx)
	if err != nil {
		return nil, err
	}
	snap, err := s.liveBindings(ctx, s.Settings())
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]UserOverview, 0, len(users))
	for _, u := range users {
		out = append(out, UserOverview{User: u, State: s.stateOf(ctx, &u, now), Roles: snap.Grants(authz.PrincipalOfUser(&u), now).Roles})
	}
	slices.SortFunc(out, func(a, b UserOverview) int { return strings.Compare(a.User.Name, b.User.Name) })
	return out, nil
}

// InitialPassword is the one-time password of the bootstrap user.
type InitialPassword struct {
	Username, Password string
	ExpiresAt          time.Time
}

// NoInitialPasswordError says that no one-time password of the first
// administrator works, and why.
type NoInitialPasswordError struct {
	// Username is the first administrator; "" when meshi made none.
	Username string
	why      string
}

func (e *NoInitialPasswordError) Error() string { return "there is no one-time password: " + e.why }

func noInitialPassword(username, format string, args ...any) error {
	return &NoInitialPasswordError{Username: username, why: fmt.Sprintf(format, args...)}
}

// InitialPassword returns the one-time password of the first administrator
// as long as it works, whatever name auth.yaml has by now.
func (s *Service) InitialPassword(ctx context.Context) (*InitialPassword, error) {
	_, data, err := s.store.Get(ctx, s.bootstrapRef(), "")
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		data = nil
	case err != nil:
		return nil, fmt.Errorf("reading the bootstrap secret: %w", err)
	}
	u, err := s.firstAdministrator(ctx, data)
	if err != nil {
		return nil, err
	}
	if u == nil {
		if set := s.Settings(); set.BuiltIn {
			return nil, noInitialPassword("", "meshi has not made %s, its first administrator; it does when it runs, unless there is a user with a password or somebody can manage access already", set.Bootstrap)
		} else if set.Bootstrap != "" {
			return nil, noInitialPassword("", "meshi has not made %s, the user of local.bootstrap.username; it makes one when it runs, unless there is a local user or somebody can manage access already", set.Bootstrap)
		}
		return nil, noInitialPassword("", "meshi has made no first administrator, and auth.yaml names none (local.bootstrap.username)")
	}
	p := u.Status.Password
	switch {
	case p == nil || p.ChangedAt == nil:
		return nil, noInitialPassword(u.Name, "%s has no password", u.Name)
	case !p.MustChange:
		return nil, noInitialPassword(u.Name, "%s has used it, and has a password of their own", u.Name)
	case temporaryExpired(u, s.now()):
		return nil, noInitialPassword(u.Name, "that of %s ran out at %s, unused", u.Name, p.ExpiresAt.UTC().Format(time.RFC3339))
	case string(u.UID) != string(data[KeyUID]) || p.ExpiresAt == nil || p.ExpiresAt.UTC().Format(time.RFC3339) != string(data[KeyExpiresAt]):
		// The secret may be a moment older than the user (expireBootstrap).
		return nil, noInitialPassword(u.Name, "%s got another one by a reset, which meshi showed once", u.Name)
	}
	return &InitialPassword{Username: u.Name, Password: string(data[KeyPassword]), ExpiresAt: p.ExpiresAt.Time}, nil
}

// LostAccess says for a meshi without an auth.yaml that no user of it can
// manage access, and what to do; "" when somebody can. An older meshi gave its
// first administrator the role through auth.yaml alone, so it is gone when
// people start this one without that file.
func (s *Service) LostAccess(ctx context.Context) (string, error) {
	set := s.Settings()
	if !set.BuiltIn {
		return "", nil
	}
	if fresh, err := s.freshInstallation(ctx, set); err != nil || fresh { // meshi is about to make the first one
		return "", err
	}
	users, err := s.liveUsers(ctx)
	if err != nil {
		return "", err
	}
	snap, err := s.liveBindings(ctx, set)
	if err != nil {
		return "", err
	}
	for i := range users {
		// Nobody signs in with an identity provider without that file either.
		if u := &users[i]; u.Spec.Type == authv1alpha1.UserLocal && snap.Grants(authz.PrincipalOfUser(u), s.now()).Can(authz.AccessManage, authz.AllNamespaces) {
			return "", nil
		}
	}
	return "No user here can manage access. If meshi had an auth.yaml before, start this version once with it (--auth-config, and no --sign-in): the first administrator whom it names (local.bootstrap.username) then has that right for good", nil
}

// also is a sentence more in a message, "" for none.
func also(sentence string) string {
	if sentence == "" {
		return ""
	}
	return ". " + sentence
}

// firstAdministrator is the user the bootstrap secret data belongs to; without
// one the user of local.bootstrap.username, or else the last one that meshi
// made; nil when meshi made none, or was ended while it did.
func (s *Service) firstAdministrator(ctx context.Context, data map[string][]byte) (*authv1alpha1.MeshiUser, error) {
	users, err := s.liveUsers(ctx)
	if err != nil {
		return nil, err
	}
	named := s.Settings().Bootstrap
	var out *authv1alpha1.MeshiUser
	for i := range users {
		u := &users[i]
		if !madeByMeshi(u) || !u.DeletionTimestamp.IsZero() {
			continue
		}
		if string(u.UID) == string(data[KeyUID]) {
			return u, nil
		}
		if unfinished(u) {
			continue
		}
		if out == nil || u.Name == named || out.Name != named && out.CreationTimestamp.Before(&u.CreationTimestamp) {
			out = u
		}
	}
	return out, nil
}

// OperatorChange is a change of a user by the operator.
type OperatorChange struct {
	Name string
	// Reason is required, as in the API, and goes to the audit log.
	Reason string
	// Actor is the operator.
	Actor audit.Actor
}

// CheckOperatorReset says why OperatorReset would refuse, without a
// change.
func (s *Service) CheckOperatorReset(ctx context.Context, name string) error {
	if !s.Settings().Enabled {
		return errLocalOff
	}
	_, err := s.adminUser(ctx, name, true)
	return err
}

// OperatorReset is ResetPassword for the operator: what the
// credential-reset annotation does in Kubernetes, with the password
// returned and not in a Secret. It also clears a lockout, and lets an
// inactive user sign in again.
func (s *Service) OperatorReset(ctx context.Context, in OperatorChange, mfa bool) (*TemporaryPassword, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	reason, err := requireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	u, err := s.adminUser(ctx, in.Name, true)
	if err != nil {
		return nil, err
	}
	// The password and the status are two writes, which belong together.
	return s.giveTemporary(context.WithoutCancel(ctx), set, u, temporaryGrant{mfa: mfa, wake: true, reason: reason, actor: in.Actor})
}

// OperatorEnable lets a disabled or an inactive user sign in again. It
// returns which of the two the user was, nothing for neither, and the
// state now.
func (s *Service) OperatorEnable(ctx context.Context, in OperatorChange) (was []authv1alpha1.UserState, now authv1alpha1.UserState, err error) {
	reason, err := requireReason(in.Reason)
	if err != nil {
		return nil, "", err
	}
	u, err := s.adminUser(ctx, in.Name, false)
	if err != nil {
		return nil, "", err
	}
	ctx = context.WithoutCancel(ctx)
	for attempt := 1; u.Spec.Disabled; attempt++ {
		body, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": u.ResourceVersion}, "spec": map[string]any{"disabled": false}})
		if err != nil {
			return nil, "", err
		}
		err = s.client.Patch(ctx, u, client.RawPatch(types.MergePatchType, body), client.FieldOwner(controllers.FieldManager))
		if err == nil {
			was = append(was, authv1alpha1.UserDisabled)
			s.record(ctx, audit.Event{Event: audit.UserEnabled, Outcome: audit.Success, Actor: in.Actor, Target: s.userTarget(u.Name), Reason: reason})
			break
		}
		if !apierrors.IsConflict(err) || attempt == maxWriteAttempts {
			return nil, "", fmt.Errorf("enabling user %s: %w", in.Name, err)
		}
		if u, err = s.adminUser(ctx, in.Name, false); err != nil {
			return nil, "", err
		}
	}
	u, reactivated, err := s.reactivate(ctx, u)
	if err != nil {
		return was, "", err
	}
	if reactivated {
		was = append(was, authv1alpha1.UserInactive)
		s.record(ctx, audit.Event{Event: audit.UserReactivated, Outcome: audit.Success, Actor: in.Actor, Target: s.userTarget(u.Name), Reason: reason})
	}
	return was, s.stateOf(ctx, u, s.now()), nil
}

// reactivate lets an inactive user sign in again: inactivity counts from
// now. It says whether the user was inactive.
func (s *Service) reactivate(ctx context.Context, u *authv1alpha1.MeshiUser) (*authv1alpha1.MeshiUser, bool, error) {
	now := s.now()
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		was, err := s.wake(ctx, n, now)
		if err == nil && !was {
			return errNoChange
		}
		return err
	})
	switch {
	case errors.Is(err, errNoChange):
		return done, false, nil
	case errors.Is(err, errUserChanged):
		return nil, false, errNoUser(u.Name)
	case err != nil:
		return nil, false, err
	}
	return done, true, nil
}

// wake makes inactivity count from now for the user n, who is about to be
// written, when they are inactive, and says whether they were.
func (s *Service) wake(ctx context.Context, n *authv1alpha1.MeshiUser, now time.Time) (bool, error) {
	was := n.Status.State == authv1alpha1.UserInactive
	if !was {
		var err error
		if was, err = s.inactive(ctx, n, now); err != nil || !was {
			return false, err
		}
	}
	at := metav1.NewTime(now)
	n.Status.ReactivatedAt = &at
	return true, nil
}
