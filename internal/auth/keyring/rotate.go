// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package keyring

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/secrets"
)

// DefaultCheckInterval is how often the Rotator looks whether the newest
// key is due.
const DefaultCheckInterval = time.Minute

// Rotator adds a key to the ring when the newest is older than
// sessions.keyRotationInterval. It runs on the leader only.
type Rotator struct {
	k        *Keyring
	interval time.Duration
	// waiting is the newest key's ID while a rotation waits for the
	// oldest key to be no longer needed, so that it is logged once.
	waiting string
}

// Rotator returns the leader's runnable that rotates this ring, looking
// every interval (DefaultCheckInterval when not positive).
func (k *Keyring) Rotator(interval time.Duration) *Rotator {
	if interval <= 0 {
		interval = DefaultCheckInterval
	}
	return &Rotator{k: k, interval: interval}
}

// Start rotates when due, at once and every interval, until ctx ends.
func (r *Rotator) Start(ctx context.Context) error {
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		if _, err := r.Rotate(ctx); err != nil && ctx.Err() == nil {
			r.k.log.Error(err, "cannot rotate the keyring; the keys in use stay")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection is true: one replica rotates.
func (r *Rotator) NeedLeaderElection() bool { return true }

// Rotate adds a key when the newest is older than the rotation
// interval: notBefore now plus ActivationDelay, written with a
// check-and-set on the secret's version. The ring holds at most MaxKeys:
// the oldest key leaves when another would be added, but only once it has
// been unused for longer than sessions.absoluteTimeout (its successor's
// notBefore is that long ago); until then the rotation waits. It reports
// whether it added a key. Without a ring in memory it does nothing: the
// replica's reads make one.
func (r *Rotator) Rotate(ctx context.Context) (bool, error) {
	k := r.k
	cur := k.ring.Load()
	if cur == nil {
		return false, nil
	}
	now := k.now()
	rotation, absolute := k.limits()
	if now.Sub(cur.newest().created) < rotation {
		return false, nil
	}

	// The ring in memory may be 30 seconds old: decide on the secret as
	// it is.
	meta, data, err := k.store.Get(ctx, k.ref, "")
	if err != nil {
		return false, err
	}
	entries, err := decode(data)
	if err != nil {
		return false, err
	}
	if now.Sub(entries[len(entries)-1].Created) < rotation {
		return false, nil
	}
	kept := entries
	var removed []string
	for len(kept) >= MaxKeys {
		if until := kept[1].NotBefore.Add(absolute); now.Before(until) {
			if newest := kept[len(kept)-1].ID; r.waiting != newest {
				r.waiting = newest
				k.log.Info("keyring rotation waits: the oldest key is in use until its sessions end",
					"oldest", kept[0].ID, "until", until.UTC().Format(time.RFC3339))
			}
			return false, nil
		}
		removed = append(removed, kept[0].ID)
		kept = kept[1:]
	}
	next, err := k.newEntry(now, now.Add(ActivationDelay))
	if err != nil {
		return false, err
	}
	kept = append(append([]entry(nil), kept...), next)
	out, err := encode(kept)
	if err != nil {
		return false, err
	}
	written, err := k.store.Update(ctx, k.ref, out, secrets.AuthOwner, meta.Version)
	if errors.Is(err, secrets.ErrConflict) {
		// Someone wrote the ring in between; the next look decides again.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ring, err := newRing(written.Version, kept)
	if err != nil {
		return false, err
	}
	k.readMu.Lock()
	k.ring.Store(ring)
	k.good(now, ring)
	k.readMu.Unlock()
	r.waiting = ""

	details := map[string]string{
		"keyID":     next.ID,
		"notBefore": next.NotBefore.Format(time.RFC3339),
		"location":  written.Location,
	}
	if len(removed) > 0 {
		details["removed"] = strings.Join(removed, ",")
	}
	k.log.Info("keyring rotated", "keyID", next.ID, "notBefore", next.NotBefore.Format(time.RFC3339), "removed", removed, "keys", ring.ids())
	k.rec.Record(ctx, audit.Event{
		Event:   audit.KeyringRotated,
		Outcome: audit.Success,
		Actor:   audit.SystemActor("keyring"),
		Target:  k.target(),
		Details: details,
	})
	return true, nil
}

// Replace puts a keyring with one new key, usable at once, in the place of
// the one there is, in one write: everything that the old keys have signed
// or sealed ends, sessions above all. by is who asked for it, and reason
// why, for the audit log. It returns the IDs of the keys that went, and the
// new one's: nothing when there is no keyring, as nobody has signed in with
// a session yet.
//
// A keyring that cannot be read is replaced too. Another replica takes the
// new one with its next read.
func (k *Keyring) Replace(ctx context.Context, by audit.Actor, reason string) (removed []string, added string, err error) {
	k.readMu.Lock()
	defer k.readMu.Unlock()
	for attempt := 1; ; attempt++ {
		meta, data, err := k.store.Get(ctx, k.ref, "")
		if errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrDeleted) {
			return nil, "", nil
		}
		if err != nil {
			return nil, "", err
		}
		removed = nil
		if entries, err := decode(data); err == nil {
			for _, e := range entries {
				removed = append(removed, e.ID)
			}
		}
		now := k.now()
		next, err := k.newEntry(now, now)
		if err != nil {
			return nil, "", err
		}
		out, err := encode([]entry{next})
		if err != nil {
			return nil, "", err
		}
		written, err := k.store.Update(ctx, k.ref, out, secrets.AuthOwner, meta.Version)
		if errors.Is(err, secrets.ErrConflict) && attempt < replaceAttempts {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		ring, err := newRing(written.Version, []entry{next})
		if err != nil {
			return nil, "", err
		}
		k.ring.Store(ring)
		k.good(now, ring)
		k.log.Info("keyring replaced; every session ends", "keyID", next.ID, "removed", removed)
		k.rec.Record(ctx, audit.Event{
			Event:   audit.KeyringReplaced,
			Outcome: audit.Success,
			Actor:   by,
			Target:  k.target(),
			Reason:  reason,
			Details: map[string]string{"keyID": next.ID, "removed": strings.Join(removed, ","), "location": written.Location},
		})
		return removed, next.ID, nil
	}
}

// replaceAttempts bounds Replace when the leader rotates the ring at the
// same time.
const replaceAttempts = 5
