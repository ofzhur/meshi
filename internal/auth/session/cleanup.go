// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// DefaultCleanupInterval is how often the leader looks for sessions that
// ended.
const DefaultCleanupInterval = time.Minute

var sessionsGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "meshi_auth_sessions",
	Help: "Sessions per sign-in method (token, local, oidc, github), as the leader counted them at its last clean-up.",
}, []string{"method"})

var sessionMethods = []string{authv1alpha1.MethodToken, authv1alpha1.MethodLocal, authv1alpha1.MethodOIDC, authv1alpha1.MethodGitHub}

func init() {
	metrics.Registry.MustRegister(sessionsGauge)
}

// Cleanup deletes the records of sessions that ended, on the leader: past
// their absolute or idle limit, of a user who is gone, disabled or whose
// credentials changed, of a token that changed, and signed with a key
// that left the ring. Each is recorded as session.ended with its reason.
// It also clears test sign-in results older than LastTestTTL, and sets
// meshi_auth_sessions.
type Cleanup struct {
	s        *Store
	interval time.Duration
}

// Cleanup returns the leader's runnable that cleans up every interval
// (DefaultCleanupInterval when not positive).
func (s *Store) Cleanup(interval time.Duration) *Cleanup {
	if interval <= 0 {
		interval = DefaultCleanupInterval
	}
	return &Cleanup{s: s, interval: interval}
}

// Start cleans up every interval until ctx ends.
func (c *Cleanup) Start(ctx context.Context) error {
	t := time.NewTicker(c.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if _, err := c.Run(ctx); err != nil && ctx.Err() == nil {
				c.s.log.Error(err, "cannot clean up sessions")
			}
		}
	}
}

// NeedLeaderElection is true: one replica cleans up.
func (c *Cleanup) NeedLeaderElection() bool { return true }

// Run cleans up once and returns how many sessions it ended. It goes on
// past a session it cannot end, and returns the first such error.
func (c *Cleanup) Run(ctx context.Context) (int, error) {
	s := c.s
	var l authv1alpha1.MeshiSessionList
	if err := s.client.List(ctx, &l, client.InNamespace(s.ns)); err != nil {
		return 0, fmt.Errorf("session: listing sessions: %w", err)
	}
	now := s.now()
	by := audit.SystemActor("sessions")
	counts := map[string]int{}
	ended := 0
	var first error
	for i := range l.Items {
		rec := &l.Items[i]
		if reason := s.endReason(ctx, rec, now); reason != "" {
			if err := s.End(ctx, rec, reason, by, token.Origin{}); err != nil {
				first = keepFirst(first, err)
				counts[rec.Spec.Method]++
				continue
			}
			ended++
			continue
		}
		counts[rec.Spec.Method]++
		if t := rec.Status.LastTest; t != nil && !now.Before(t.At.Add(LastTestTTL)) {
			if err := s.patchStatus(ctx, rec.Name, map[string]any{"lastTest": nil}); err != nil && !apierrors.IsNotFound(err) {
				first = keepFirst(first, err)
			}
		}
	}
	for _, m := range sessionMethods {
		sessionsGauge.WithLabelValues(m).Set(float64(counts[m]))
	}
	return ended, first
}

func keepFirst(first, err error) error {
	if first != nil {
		return first
	}
	return err
}

// endReason says why a session has ended, "" when it has not, or when it
// cannot be told now (no ring: only the absolute limit is checked; shared
// tokens that cannot be read).
func (s *Store) endReason(ctx context.Context, rec *authv1alpha1.MeshiSession, now time.Time) string {
	if !now.Before(rec.Spec.ExpiresAt.Time) {
		return authz.ReasonAbsolute
	}
	if _, err := s.keys.Key(ctx, rec.Spec.KeyID, keyring.SessionMAC); err != nil {
		if errors.Is(err, keyring.ErrKeyRetired) {
			return authz.ReasonKeyRetired
		}
		// No ring, or a record whose key ID meshi did not make: it is
		// refused where it is used.
		return ""
	}
	if !now.Before(s.lastActivity(ctx, rec).Add(rec.Spec.IdleTimeout.Duration)) {
		return authz.ReasonIdle
	}
	if rec.Spec.Kind == authv1alpha1.SessionToken {
		key, err := s.keys.Key(ctx, rec.Spec.KeyID, keyring.TokenFingerprint)
		if err != nil {
			return ""
		}
		current, err := s.tokenCurrent(ctx, authz.Role(rec.Spec.TokenRole), key, rec.Spec.TokenFingerprint)
		if err != nil || current {
			return ""
		}
		return authz.ReasonTokenRotated
	}
	if rec.Spec.User == nil {
		return ""
	}
	u := &authv1alpha1.MeshiUser{}
	key := client.ObjectKey{Namespace: s.ns, Name: rec.Spec.User.Name}
	err := s.client.Get(ctx, key, u)
	if apierrors.IsNotFound(err) && s.api != nil {
		// The cache may not show a user made a moment ago: ask the API
		// server before ending a session for it.
		u = &authv1alpha1.MeshiUser{}
		err = s.api.Get(ctx, key, u)
	}
	switch {
	case apierrors.IsNotFound(err):
		if isFresh(rec.CreationTimestamp.Time, now) && s.api == nil {
			return ""
		}
		return authz.ReasonUserDeleted
	case err != nil:
		return ""
	}
	return userReason(rec, u)
}
