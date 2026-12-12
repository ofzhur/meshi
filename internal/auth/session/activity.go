// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/keyring"
)

// ActivityInterval is how old the stored last activity must be before
// activity writes it again: at most two writes a minute per session. A
// session therefore ends between 14:30 and 15:00 minutes after the
// person's last action, never later.
const ActivityInterval = 30 * time.Second

// maxActivityEntries bounds the activity this replica remembers; past it,
// entries the cache has surely caught up with are dropped.
const maxActivityEntries = 4096

// activityKeep is how long this replica remembers an activity it wrote:
// longer than the cache takes to show it.
const activityKeep = 2 * time.Minute

// Activity is what counts as a session's last activity, for lists of
// sessions: the last activity meshi trusts, and when the session ends
// without more.
func (s *Store) Activity(ctx context.Context, rec *authv1alpha1.MeshiSession) (last, idleExpiresAt time.Time) {
	sess := &Session{Record: rec, LastActivity: s.lastActivity(ctx, rec)}
	sess.fill()
	return sess.LastActivity, sess.IdleExpiresAt
}

// lastActivity is the last activity meshi trusts: status.lastActivityAt
// when its activityMAC holds, and this replica's own last write, which
// the cache may not show yet; otherwise the creation of the record.
func (s *Store) lastActivity(ctx context.Context, rec *authv1alpha1.MeshiSession) time.Time {
	last := rec.CreationTimestamp.Time
	if last.IsZero() {
		last = rec.Spec.AuthTime.Time
	}
	if at := rec.Status.LastActivityAt; at != nil && at.After(last) {
		if key, err := s.keys.Key(ctx, rec.Spec.KeyID, keyring.ActivityMAC); err == nil &&
			macEqual(rec.Status.ActivityMAC, ActivityMAC(key, rec.Name, at.Time)) {
			last = at.Time
		}
	}
	s.activityMu.Lock()
	mine, ok := s.activity[rec.Name]
	s.activityMu.Unlock()
	if ok && mine.After(last) {
		last = mine
	}
	return last
}

// Touch records activity of a session that passed Check: an unsafe
// request, or POST /api/v1/session/activity. It writes
// status.lastActivityAt and its activityMAC when the last activity is
// more than ActivityInterval old, and updates sess. An error is for the
// log: the request goes on.
func (s *Store) Touch(ctx context.Context, sess *Session) error {
	now := s.now()
	if now.Sub(sess.LastActivity) <= ActivityInterval {
		return nil
	}
	rec := sess.Record
	key, err := s.keys.Key(ctx, rec.Spec.KeyID, keyring.ActivityMAC)
	if err != nil {
		return err
	}
	at := metav1.NewTime(now.UTC().Truncate(time.Second))
	mac := ActivityMAC(key, rec.Name, at.Time)
	if err := s.patchStatus(ctx, rec.Name, map[string]any{"lastActivityAt": at, "activityMAC": mac}); err != nil {
		return err
	}
	s.noteActivity(rec.Name, at.Time, now)
	rec.Status.LastActivityAt = &at
	rec.Status.ActivityMAC = mac
	sess.LastActivity = at.Time
	sess.fill()
	return nil
}

// noteActivity remembers an activity this replica wrote.
func (s *Store) noteActivity(name string, at, now time.Time) {
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	if len(s.activity) >= maxActivityEntries {
		for n, t := range s.activity {
			if now.Sub(t) > activityKeep {
				delete(s.activity, n)
			}
		}
	}
	if len(s.activity) < maxActivityEntries {
		s.activity[name] = at
	}
}

func (s *Store) forgetActivity(name string) {
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	delete(s.activity, name)
}
