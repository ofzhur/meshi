// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/inprocess"
)

// newLeader is a leader with the Lease "leader", which c makes for it, and
// lost counts how often it hears that it leads no more.
func newLeader(t *testing.T, c client.Client) (l *Leader, lease *coordinationv1.Lease, lost *atomic.Int32) {
	t.Helper()
	lost = &atomic.Int32{}
	l = &Leader{Namespace: testNamespace, Name: "leader", Holder: "one_1", Lost: func(error) { lost.Add(1) }}
	lease = &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Namespace: l.Namespace, Name: l.Name},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &l.Holder, LeaseDurationSeconds: new(int32(15))},
	}
	must(t, c.Create(t.Context(), lease))
	return l, lease, lost
}

// TestLeaderWrites: whatever a leader writes is stored while the Lease names
// it, and nothing of it once it does not, for whatever reason.
func TestLeaderWrites(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	c := newClient(t, s)
	l, lease, lost := newLeader(t, c)
	ctx := AsLeader(t.Context(), l)

	kept := newHost("kept")
	must(t, c.Create(t.Context(), kept))
	// Every one of them would change something each time.
	n := 0
	writes := map[string]func(ctx context.Context) error{
		"create": func(ctx context.Context) error { return c.Create(ctx, newHost("made")) },
		"create a Secret": func(ctx context.Context) error {
			return c.Create(ctx, newSecret("made", "correct horse"))
		},
		"create an Event": func(ctx context.Context) error { return c.Create(ctx, newCoreEvent("made")) },
		"update": func(ctx context.Context) error {
			o := newHost("kept")
			if err := c.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
				return err
			}
			n++
			o.Spec.Description = strings.Repeat("x", n)
			return c.Update(ctx, o)
		},
		"patch the status": func(ctx context.Context) error {
			n++
			return c.Status().Patch(ctx, newHost("kept"), client.RawPatch(mergePatch, []byte(`{"status":{"provider":{"status":"`+strings.Repeat("x", n)+`"}}}`)))
		},
		"delete": func(ctx context.Context) error { return c.Delete(ctx, newHost("gone")) },
		"try": func(ctx context.Context) error {
			return c.Create(ctx, newHost("tried"), client.DryRunAll)
		},
	}
	for what, write := range writes {
		if what == "delete" {
			must(t, c.Create(t.Context(), newHost("gone")))
		}
		if err := write(ctx); err != nil {
			t.Errorf("%s as the leader: %v", what, err)
		}
	}
	must(t, c.Delete(t.Context(), newHost("made")))
	must(t, c.Delete(t.Context(), newSecret("made", "")))
	must(t, c.Delete(t.Context(), newCoreEvent("made")))
	must(t, c.Create(t.Context(), newHost("gone")))
	if lost.Load() != 0 {
		t.Fatal("the leader has lost the lead")
	}

	change := func(holder string) {
		t.Helper()
		must(t, c.Get(t.Context(), client.ObjectKeyFromObject(lease), lease))
		lease.Spec.HolderIdentity = &holder
		must(t, c.Update(t.Context(), lease))
	}
	refuses := func(why string, ctx context.Context) {
		t.Helper()
		before, rev := lost.Load(), revisionOf(t, s)
		for what, write := range writes {
			err := write(ctx)
			if !inprocess.IsFailure(err) || !apierrors.IsServiceUnavailable(err) || !strings.Contains(err.Error(), "another meshi has taken the lead, and this one ends") {
				t.Errorf("%s: %s: %v", why, what, err)
			}
		}
		if got := int(lost.Load() - before); got != len(writes) {
			t.Errorf("%s: the leader heard of %d writes that were refused, want %d", why, got, len(writes))
		}
		if after := revisionOf(t, s); after != rev {
			t.Errorf("%s: something was stored: revision %d, then %d", why, rev, after)
		}
	}
	change("two_2")
	refuses("another one leads", ctx)
	change("")
	refuses("the lead was handed back", ctx)
	change(l.Holder)
	must(t, writes["update"](ctx))
	other := *l
	other.LostAt = time.Date(2026, 12, 25, 14, 3, 0, 0, time.UTC)
	refuses("the database has lost changes", AsLeader(t.Context(), &other))
	must(t, c.Delete(t.Context(), lease))
	refuses("there is no Lease", ctx)

	// Everybody else goes on, and no database has failed.
	must(t, writes["update"](t.Context()))
	if failed := gathered(t, s)["meshi_database_errors_total write"]; failed != 0 {
		t.Errorf("the metric says that %v writes have failed", failed)
	}
	if text := log.String(); strings.Contains(text, "the database failed") {
		t.Errorf("the log says that the database failed:\n%s", text)
	}
}

// revisionOf is the newest revision of s.
func revisionOf(t *testing.T, s *Store) int64 {
	t.Helper()
	rev, err := revision(t.Context(), s.readers)
	must(t, err)
	return rev
}

// TestPostgresLeaderEachAttempt: the connection of the leader's write breaks,
// and another process takes the lead before the write begins again. So it is
// for a leader that was frozen inside a write.
func TestPostgresLeaderEachAttempt(t *testing.T) {
	direct := postgresOptions(t)
	opts, p := throughProxy(t, direct)
	s, elsewhere := openSettled(t, opts, direct), openTest(t, direct)
	c := newClient(t, s)
	l, lease, lost := newLeader(t, c)

	var broken, taken atomic.Bool
	p.script(func(message string) fault {
		switch {
		case commits(message) && !broken.Swap(true):
			return cut
		case broken.Load() && !taken.Swap(true): // the next word of this process, whatever it is
			lease.Spec.HolderIdentity = new("two_2")
			if err := newClient(t, elsewhere).Update(context.Background(), lease); err != nil {
				t.Error(err)
			}
		}
		return deliver
	})
	err := c.Create(AsLeader(t.Context(), l), newHost("made"))
	if !taken.Load() {
		t.Fatal("nobody has taken the lead")
	}
	if !apierrors.IsServiceUnavailable(err) || lost.Load() != 1 {
		t.Errorf("the write says %v, and the leader heard %d times that it leads no more", err, lost.Load())
	}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(newHost("made")), newHost("made")); !apierrors.IsNotFound(err) {
		t.Errorf("the write is stored: %v", err)
	}
}

// TestPostgresLeaderLostChanges: a database that has lost its last changes has
// another LostAt from the next write on, also when that is the leader's. The
// leader stores nothing any more, though the Lease still names it.
func TestPostgresLeaderLostChanges(t *testing.T) {
	opts := postgresOptions(t)
	s := openSettled(t, opts, opts)
	c := newClient(t, s)
	l, _, lost := newLeader(t, c)
	ctx := AsLeader(t.Context(), l)
	must(t, c.Create(ctx, newHost("kept")))
	changeDatabase(t, s, `UPDATE meta SET origin = 'another server'`)
	if err := c.Create(ctx, newHost("lost")); !apierrors.IsServiceUnavailable(err) || lost.Load() != 1 {
		t.Fatalf("the write says %v, and the leader heard %d times that it leads no more", err, lost.Load())
	}
	if names := hostNames(t, s); names != "kept" {
		t.Errorf("the database has %q", names)
	}
	// The next leader knows it.
	at, ago, err := s.LostAt(t.Context())
	must(t, err)
	if ago < -time.Second || ago > time.Minute { // lost_at is after the last write, of which only the second is stored
		t.Errorf("the changes were lost %s ago", ago)
	}
	next := *l
	next.LostAt = at
	must(t, c.Create(AsLeader(t.Context(), &next), newHost("next")))

	// A server that was only started again has lost nothing.
	changeDatabase(t, s, `UPDATE meta SET server_start = 1`)
	must(t, c.Create(AsLeader(t.Context(), &next), newHost("restarted")))
}

// TestUnlessLost: a store that has never lost anything stores a write that would be
// wrong if it had, and does not ask about it.
func TestUnlessLost(t *testing.T) {
	c := newClient(t, openTest(t, testOptions(t)))
	ctx := inprocess.UnlessLost(t.Context(), func(at time.Time) bool {
		t.Errorf("asked about a loss at %s", at)
		return true
	})
	h := newHost("kept")
	must(t, c.Create(ctx, h))
	must(t, c.Patch(ctx, h, client.RawPatch(mergePatch, []byte(`{"metadata":{"annotations":{"a":"b"}}}`))))
	must(t, c.Delete(ctx, h))
}

// TestPostgresUnlessLost: a write that is wrong if the database has lost its last
// changes is refused from the very first one on that a new server gets, and then
// nothing is stored. A write that is right all the same is stored.
func TestPostgresUnlessLost(t *testing.T) {
	opts := postgresOptions(t)
	s := openSettled(t, opts, opts)
	c := newClient(t, s)
	var heard []time.Time
	unless := func(wrong bool) context.Context {
		return inprocess.UnlessLost(t.Context(), func(at time.Time) bool { heard = append(heard, at); return wrong })
	}
	h := newHost("kept")
	must(t, c.Create(unless(true), h))
	if len(heard) > 0 {
		t.Errorf("before anything is lost: asked about %v", heard)
	}
	changeDatabase(t, s, `UPDATE meta SET origin = 'another server'`)
	for name, write := range map[string]func(ctx context.Context) error{
		"a patch": func(ctx context.Context) error {
			return c.Patch(ctx, h, client.RawPatch(mergePatch, []byte(`{"metadata":{"annotations":{"a":"b"}}}`)))
		},
		"a creation": func(ctx context.Context) error { return c.Create(ctx, newHost("wrong")) },
		"a deletion": func(ctx context.Context) error { return c.Delete(ctx, newHost("kept")) },
	} {
		if err := write(unless(true)); !inprocess.IsLost(err) || inprocess.IsFailure(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	now := newHost("kept")
	must(t, c.Get(t.Context(), client.ObjectKeyFromObject(now), now))
	if names := hostNames(t, s); names != "kept" || now.ResourceVersion != h.ResourceVersion {
		t.Errorf("the database has %q, and the host the version %s after %s", names, now.ResourceVersion, h.ResourceVersion)
	}
	at, _, err := s.LostAt(t.Context())
	must(t, err)
	if at.IsZero() || len(heard) == 0 {
		t.Fatalf("lost at %s, and asked about %v", at, heard)
	}
	for _, a := range heard {
		if !a.Equal(at) {
			t.Errorf("asked about a loss at %s, and it was at %s", a, at)
		}
	}
	must(t, c.Create(unless(false), newHost("right")))
	must(t, c.Create(t.Context(), newHost("simple")))
}
