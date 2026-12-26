// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// InactivityInterval is how often the leader looks for users who became
// inactive.
const InactivityInterval = 24 * time.Hour

// LastActive is the time inactivity counts from: the newest of the
// user's last sign-in, reactivation and creation.
func LastActive(u *authv1alpha1.MeshiUser) time.Time {
	t := u.CreationTimestamp.Time
	if s := u.Status.LastSignIn; s != nil && s.Time.After(t) {
		t = s.Time.Time
	}
	if r := u.Status.ReactivatedAt; r != nil && r.After(t) {
		t = r.Time
	}
	return t
}

// Overdue says whether u has not signed in for after (users.inactiveAfter),
// counted from LastActive. after 0 turns inactivity off. It holds for
// local and provider users alike. Whoever is overdue is inactive, but for
// the last person who can manage access (Settings.Inactive).
func Overdue(u *authv1alpha1.MeshiUser, after time.Duration, now time.Time) bool {
	if after <= 0 {
		return false
	}
	t := LastActive(u)
	if t.IsZero() {
		return false
	}
	return !now.Before(t.Add(after))
}

// syncState writes the state of u when it is not the one its fields
// give, and records user.deactivated when the user became inactive. It
// returns the user as written, or as read when nothing changed.
func (s *Service) syncState(ctx context.Context, u *authv1alpha1.MeshiUser) (*authv1alpha1.MeshiUser, error) {
	now := s.now()
	var from authv1alpha1.UserState
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		from = n.Status.State
		if s.stateOf(ctx, n, now) == from {
			return errNoChange
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoChange), errors.Is(err, errUserChanged):
		return done, nil
	case err != nil:
		return nil, err
	}
	if done.Status.State == authv1alpha1.UserInactive && from != authv1alpha1.UserInactive {
		s.log.Info("a user became inactive: no sign-in for users.inactiveAfter", "user", done.Name,
			"lastActive", LastActive(done).UTC().Format(time.RFC3339))
		s.record(ctx, audit.Event{
			Event:   audit.UserDeactivated,
			Outcome: audit.Success,
			Actor:   audit.SystemActor("inactivity"),
			Target:  s.userTarget(done.Name),
			Reason:  "no sign-in for users.inactiveAfter",
			Details: map[string]string{"lastActive": LastActive(done).UTC().Format(time.RFC3339)},
		})
	}
	return done, nil
}

// CheckInactivity writes the state Inactive on every user who has not
// signed in for users.inactiveAfter: one write per user that becomes
// inactive. Sign-in checks inactivity too, so the state is for display
// and for sessions. The last person who can manage access stays active, and
// the log says so.
func (s *Service) CheckInactivity(ctx context.Context) error {
	if s.Settings().InactiveAfter <= 0 {
		return nil
	}
	var list authv1alpha1.MeshiUserList
	if err := s.client.List(ctx, &list, client.InNamespace(s.ns)); err != nil {
		return err
	}
	var errs []error
	for i := range list.Items {
		u := &list.Items[i]
		if !u.DeletionTimestamp.IsZero() || u.Status.State == authv1alpha1.UserInactive {
			continue
		}
		if !Overdue(u, s.Settings().InactiveAfter, s.now()) {
			continue
		}
		done, err := s.syncState(ctx, u)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if done.Status.State != authv1alpha1.UserInactive && !done.Spec.Disabled && Overdue(done, s.Settings().InactiveAfter, s.now()) {
			s.log.Info("a user has not signed in for users.inactiveAfter and stays active: nobody else can manage access", "user", done.Name,
				"lastActive", LastActive(done).UTC().Format(time.RFC3339))
		}
	}
	return errors.Join(errs...)
}

// InactivityCheck returns the leader's runnable that runs
// CheckInactivity at start and every interval (InactivityInterval when
// not positive).
func (s *Service) InactivityCheck(interval time.Duration) *InactivityCheck {
	if interval <= 0 {
		interval = InactivityInterval
	}
	return &InactivityCheck{s: s, interval: interval}
}

// InactivityCheck is a manager.Runnable of the leader.
type InactivityCheck struct {
	s        *Service
	interval time.Duration
}

// Start checks at once and every interval, until ctx ends.
func (c *InactivityCheck) Start(ctx context.Context) error {
	t := time.NewTicker(c.interval)
	defer t.Stop()
	for {
		if err := c.s.CheckInactivity(ctx); err != nil && ctx.Err() == nil {
			c.s.log.Error(err, "the inactivity check failed; it runs again later")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection is true: one replica checks.
func (c *InactivityCheck) NeedLeaderElection() bool { return true }

// ReactivateInput is a user-admin's request to reactivate an inactive
// user: POST /api/v1/users/{name}/reactivate.
type ReactivateInput struct {
	Caller *authz.Principal
	Name   string
	// Reason is required: 3 to 500 characters.
	Reason string
	Origin token.Origin
	// Proof is as that of ResetInput.
	Proof func(ctx context.Context) error
}

// Reactivate lets an inactive user sign in again: inactivity counts
// from now. A user who is not inactive is returned as it is.
func (s *Service) Reactivate(ctx context.Context, in ReactivateInput) (*authv1alpha1.MeshiUser, error) {
	if err := requireManager(in.Caller); err != nil {
		return nil, err
	}
	reason, err := requireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	u, err := s.adminUser(ctx, in.Name, false)
	if err != nil {
		return nil, err
	}
	if err := prove(ctx, in.Proof); err != nil {
		return nil, err
	}
	done, was, err := s.reactivate(ctx, u)
	if err != nil || !was {
		return done, err
	}
	s.record(ctx, audit.Event{
		Event:     audit.UserReactivated,
		Outcome:   audit.Success,
		Actor:     audit.ActorOf(in.Caller),
		Source:    in.Origin.Source(),
		RequestID: in.Origin.RequestID,
		Target:    s.userTarget(done.Name),
		Reason:    reason,
	})
	return done, nil
}
