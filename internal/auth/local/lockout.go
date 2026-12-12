// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

var lockouts = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "meshi_auth_lockouts_total",
	Help: "Local users locked after too many failed sign-in attempts.",
})

func init() {
	metrics.Registry.MustRegister(lockouts)
}

// locked says whether u is locked now: status.lockedUntil is later than
// now.
func locked(u *authv1alpha1.MeshiUser, now time.Time) bool {
	return u.Status.LockedUntil != nil && now.Before(u.Status.LockedUntil.Time)
}

// Locked says whether a local user is locked now.
func Locked(u *authv1alpha1.MeshiUser, now time.Time) bool { return locked(u, now) }

// countFailure counts one failed attempt of u (a wrong password, TOTP
// code or recovery code) in status.failedAttempts. At
// local.lockout.attempts the user is locked for local.lockout.duration
// and the counter goes back to 0. A locked user's failures are not
// counted: they change nothing. When the write fails the attempt is
// logged and the answer stays the same; u nil (no such user) counts
// nothing.
func (s *Service) countFailure(ctx context.Context, u *authv1alpha1.MeshiUser, set Settings, origin token.Origin) {
	if u == nil || u.Spec.Type != authv1alpha1.UserLocal || set.LockoutAttempts <= 0 {
		return
	}
	now := s.now()
	lockedNow := false
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		lockedNow = false
		if locked(n, now) {
			return errNoChange
		}
		n.Status.LockedUntil = nil
		n.Status.FailedAttempts++
		if int(n.Status.FailedAttempts) >= set.LockoutAttempts {
			until := metav1.NewTime(now.Add(set.LockoutDuration))
			n.Status.LockedUntil = &until
			n.Status.FailedAttempts = 0
			lockedNow = true
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoChange), errors.Is(err, errUserChanged):
		return
	case err != nil:
		s.log.Error(err, "a failed sign-in attempt could not be counted", "user", u.Name)
		return
	}
	if !lockedNow {
		return
	}
	lockouts.Inc()
	s.log.Info("a local user is locked after too many failed sign-in attempts", "user", done.Name,
		"until", done.Status.LockedUntil.UTC().Format(time.RFC3339))
	s.record(ctx, audit.Event{
		Event:     audit.Lockout,
		Outcome:   audit.Success,
		Actor:     audit.SystemActor("local"),
		Source:    origin.Source(),
		RequestID: origin.RequestID,
		Target:    s.userTarget(done.Name),
		Details: map[string]string{
			"attempts": strconv.Itoa(set.LockoutAttempts),
			"until":    done.Status.LockedUntil.UTC().Format(time.RFC3339),
		},
	})
}

// UnlockInput is a user-admin's request to unlock a local user before
// the lockout ends: POST /api/v1/users/{name}/unlock.
type UnlockInput struct {
	// Caller is the user-admin's principal.
	Caller *authz.Principal
	// Name is the user's.
	Name string
	// Reason is required: 3 to 500 characters.
	Reason string
	Origin token.Origin
}

// Unlock ends a lockout and sets the failure counter to 0. A user who is
// not locked is returned as it is.
func (s *Service) Unlock(ctx context.Context, in UnlockInput) (*authv1alpha1.MeshiUser, error) {
	if err := requireManager(in.Caller); err != nil {
		return nil, err
	}
	reason, err := requireReason(in.Reason)
	if err != nil {
		return nil, err
	}
	u, err := s.adminUser(ctx, in.Name, true)
	if err != nil {
		return nil, err
	}
	now := s.now()
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		if !locked(n, now) && n.Status.FailedAttempts == 0 {
			return errNoChange
		}
		n.Status.LockedUntil = nil
		n.Status.FailedAttempts = 0
		return nil
	})
	switch {
	case errors.Is(err, errNoChange):
		return done, nil
	case errors.Is(err, errUserChanged):
		return nil, errNoUser(in.Name)
	case err != nil:
		return nil, err
	}
	s.record(ctx, audit.Event{
		Event:     audit.Unlock,
		Outcome:   audit.Success,
		Actor:     audit.ActorOf(in.Caller),
		Source:    in.Origin.Source(),
		RequestID: in.Origin.RequestID,
		Target:    s.userTarget(done.Name),
		Reason:    reason,
	})
	return done, nil
}
