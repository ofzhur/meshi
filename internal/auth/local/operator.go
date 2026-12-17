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
	"github.com/ofzhur/meshi/internal/auth/token"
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
	set, now := s.Settings(), s.now()
	var users authv1alpha1.MeshiUserList
	if err := s.api.List(ctx, &users, client.InNamespace(s.ns)); err != nil {
		return nil, fmt.Errorf("listing the users: %w", err)
	}
	bindings := authz.NewBindingAuthorizer(s.ns, s.now)
	bindings.SetConfiguration(set.bindings, set.providers)
	if err := bindings.Sync(ctx, s.api); err != nil {
		return nil, err
	}
	for i := range users.Items {
		if u := &users.Items[i]; s.isBootstrapUser(u, set) {
			bindings.SetBootstrap(u.Name, u.UID)
		}
	}
	snap := bindings.Snapshot()
	out := make([]UserOverview, 0, len(users.Items))
	for _, u := range users.Items {
		out = append(out, UserOverview{User: u, State: s.stateOf(&u, now), Roles: snap.Grants(authz.PrincipalOfUser(&u), now).Roles})
	}
	slices.SortFunc(out, func(a, b UserOverview) int { return strings.Compare(a.User.Name, b.User.Name) })
	return out, nil
}

// InitialPassword is the one-time password of the bootstrap user.
type InitialPassword struct {
	Username, Password string
	ExpiresAt          time.Time
}

// ErrNoInitialPassword says that no one-time password of the bootstrap
// user works.
var ErrNoInitialPassword = errors.New("there is no one-time password of a first administrator: it has been used or has expired, or auth.yaml names none (local.bootstrap.username)")

// InitialPassword returns the one-time password of the bootstrap user as
// long as it works.
func (s *Service) InitialPassword(ctx context.Context) (*InitialPassword, error) {
	_, data, err := s.store.Get(ctx, s.bootstrapRef(), "")
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		return nil, ErrNoInitialPassword
	case err != nil:
		return nil, fmt.Errorf("reading the bootstrap secret: %w", err)
	}
	u, err := s.liveUser(ctx, string(data[KeyUsername]))
	if err != nil {
		return nil, err
	}
	// The secret may be a moment older than the user (expireBootstrap).
	if u == nil || string(u.UID) != string(data[KeyUID]) || !temporary(u) || temporaryExpired(u, s.now()) ||
		u.Status.Password.ExpiresAt == nil || u.Status.Password.ExpiresAt.UTC().Format(time.RFC3339) != string(data[KeyExpiresAt]) {
		return nil, ErrNoInitialPassword
	}
	return &InitialPassword{Username: u.Name, Password: string(data[KeyPassword]), ExpiresAt: u.Status.Password.ExpiresAt.Time}, nil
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
// returned and not in a Secret. It also clears a lockout.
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
	return s.giveTemporary(context.WithoutCancel(ctx), set, u, mfa, reason, in.Actor, token.Origin{})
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
	return was, s.stateOf(u, s.now()), nil
}

// reactivate lets an inactive user sign in again: inactivity counts from
// now. It says whether the user was inactive.
func (s *Service) reactivate(ctx context.Context, u *authv1alpha1.MeshiUser) (*authv1alpha1.MeshiUser, bool, error) {
	set, now := s.Settings(), s.now()
	at := metav1.NewTime(now)
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		if !Inactive(n, set.InactiveAfter, now) && n.Status.State != authv1alpha1.UserInactive {
			return errNoChange
		}
		n.Status.ReactivatedAt = &at
		return nil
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
