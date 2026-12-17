// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package keyring

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

// TestReplace: none of the old keys is left, here at once and in another
// replica with its next read, and the new one signs.
func TestReplace(t *testing.T) {
	ctx, jane := context.Background(), audit.OSActor("jane", "")
	e := newEnv()
	r, other := e.replica(), e.replica()
	if removed, added, err := r.Replace(ctx, jane, "a leak"); removed != nil || added != "" || err != nil {
		t.Fatalf("without a ring: %v %q %v", removed, added, err)
	}
	if len(r.rec.Events()) != 0 || e.calls(secrets.OpCreate)+e.calls(secrets.OpUpdate) != 0 {
		t.Error("that has written something")
	}
	mustLoad(t, r)
	mustLoad(t, other)
	e.clock.Add(31 * 24 * time.Hour)
	if ok, err := r.Rotator(0).Rotate(ctx); !ok || err != nil {
		t.Fatalf("Rotate = %v, %v", ok, err)
	}
	old := ids(r.Info())
	removed, added, err := r.Replace(ctx, jane, "a leak")
	if err != nil || !slices.Equal(slices.Sorted(slices.Values(removed)), slices.Sorted(slices.Values(old))) || slices.Contains(old, added) {
		t.Fatalf("Replace = %v %q %v, had %v", removed, added, err, old)
	}
	mustLoad(t, other)
	for _, k := range []*replica{r, other} {
		if got := ids(k.Info()); !slices.Equal(got, []string{added}) || signingID(t, k) != added {
			t.Errorf("a replica has the keys %v, and signs with %s", got, signingID(t, k))
		}
		if _, err := k.Key(ctx, old[0], SessionMAC); err == nil {
			t.Error("an old key still works")
		}
	}
	if events := r.rec.Named(audit.KeyringReplaced); len(events) != 1 || events[0].Actor != jane || events[0].Reason != "a leak" || events[0].Details["keyID"] != added {
		t.Errorf("the audit log has %+v", events)
	}

	// The leader rotates at the same moment.
	defer e.store.Inject(memory.Fault{Ops: []string{secrets.OpUpdate}, Err: secrets.ErrConflict, Count: 2})()
	if _, again, err := r.Replace(ctx, jane, "a leak"); err != nil || again == added || len(e.stored(t)) != 1 {
		t.Errorf("after conflicts: %q %v", again, err)
	}
	e.store.SetState(secrets.StateUnavailable)
	have := ids(r.Info())
	if _, _, err := r.Replace(ctx, jane, "a leak"); !errors.Is(err, secrets.ErrUnavailable) || !slices.Equal(ids(r.Info()), have) {
		t.Errorf("without the store: %v", err)
	}
}
