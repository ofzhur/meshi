// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package memory_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
	"github.com/ofzhur/meshi/internal/secrets/secretstest"
)

func harness(b secrets.Backend) func(t *testing.T) secretstest.Harness {
	return func(t *testing.T) secretstest.Harness {
		s := memory.New(b)
		return secretstest.Harness{
			Store:           s,
			Backend:         b,
			Namespace:       "team-a",
			SystemNamespace: "meshi-system",
			Put: func(t *testing.T, ref secrets.Ref, data map[string][]byte) {
				s.Put(ref, data)
			},
			Fail: func(t *testing.T, cause error) secrets.Store {
				if errors.Is(cause, secrets.ErrUnavailable) {
					s.SetState(secrets.StateUnavailable)
				} else {
					s.Inject(memory.Fault{Err: cause})
				}
				return s
			},
			SoftDelete: func(t *testing.T, ref secrets.Ref) {
				if !s.SoftDelete(ref) {
					t.Fatalf("SoftDelete(%s): no such secret", ref.Name)
				}
			},
		}
	}
}

func TestContract(t *testing.T) {
	secretstest.Run(t, harness(secrets.Kubernetes))
}

// TestContractVault runs the contract with vault's refs, whose names are
// paths.
func TestContractVault(t *testing.T) {
	secretstest.Run(t, harness(secrets.Vault))
}

var (
	ref   = secrets.Ref{Backend: secrets.Kubernetes, Namespace: "team-a", Name: "robot-main"}
	owner = secrets.Owner{Kind: "MeshiAccount", Namespace: "team-a", Name: "robot-main", UID: "uid-1"}
)

func TestState(t *testing.T) {
	s := memory.New(secrets.Kubernetes)
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	if _, err := s.Create(t.Context(), ref, map[string][]byte{"token": []byte("t")}, owner); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		state string
		cause error
	}{
		{secrets.StateUnavailable, secrets.ErrUnavailable},
		{secrets.StateSealed, secrets.ErrSealed},
		{secrets.StateAuthFailed, secrets.ErrAuth},
	} {
		now = now.Add(time.Minute)
		s.SetState(tc.state)
		if _, _, err := s.Get(t.Context(), ref, ""); !errors.Is(err, tc.cause) {
			t.Errorf("Get while %s: %v, want %v", tc.state, err, tc.cause)
		}
		st := s.Status()
		if len(st) != 1 || st[0].Backend != secrets.Kubernetes || st[0].State != tc.state || !st[0].Since.Equal(now) || st[0].Message == "" {
			t.Errorf("Status while %s: %+v", tc.state, st)
		}
	}
	s.SetState(secrets.StateAvailable)
	if _, _, err := s.Get(t.Context(), ref, ""); err != nil {
		t.Errorf("Get once available again: %v", err)
	}
	if st := s.Status(); st[0].State != secrets.StateAvailable || st[0].Message != "" {
		t.Errorf("Status once available again: %+v", st)
	}

	defer func() {
		if recover() == nil {
			t.Errorf("SetState(not_configured) did not panic")
		}
	}()
	s.SetState(secrets.StateNotConfigured)
}

func TestFaults(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	m, err := s.Create(ctx, ref, map[string][]byte{"token": []byte("t")}, owner)
	if err != nil {
		t.Fatal(err)
	}
	other := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)
	if _, err := s.Create(ctx, other, map[string][]byte{"keys": []byte("k")}, secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}

	// A fault on one secret and one operation, twice.
	remove := s.Inject(memory.Fault{Ref: ref, Ops: []string{secrets.OpGet}, Err: secrets.ErrForbidden, Count: 2})
	for i := range 2 {
		_, _, err := s.Get(ctx, ref, "")
		var se *secrets.Error
		if !errors.Is(err, secrets.ErrForbidden) || !errors.As(err, &se) || se.Op != secrets.OpGet || se.Location != "memory team-a/robot-main" {
			t.Errorf("Get %d with the fault: %v", i, err)
		}
	}
	if _, _, err := s.Get(ctx, ref, ""); err != nil {
		t.Errorf("Get after the fault's count: %v", err)
	}
	if _, err := s.Head(ctx, ref); err != nil {
		t.Errorf("Head, which the fault does not name: %v", err)
	}
	remove()

	// A conflict on every update, until removed.
	remove = s.Inject(memory.Fault{Ops: []string{secrets.OpUpdate}, Err: secrets.ErrConflict})
	if _, err := s.Update(ctx, ref, map[string][]byte{"token": []byte("u")}, owner, m.Version); !errors.Is(err, secrets.ErrConflict) {
		t.Errorf("Update with a conflict fault: %v", err)
	}
	if _, _, err := s.Get(ctx, other, ""); err != nil {
		t.Errorf("Get, which the fault does not name: %v", err)
	}
	remove()
	if _, err := s.Update(ctx, ref, map[string][]byte{"token": []byte("u")}, owner, m.Version); err != nil {
		t.Errorf("Update once the fault is removed: %v", err)
	}

	// ErrDeleted and ErrNotFound, as the keyring tests need them.
	remove = s.Inject(memory.Fault{Ref: other, Err: secrets.ErrDeleted})
	if _, _, err := secrets.ReadIfChanged(ctx, s, other, ""); !errors.Is(err, secrets.ErrDeleted) {
		t.Errorf("ReadIfChanged with a deleted fault: %v", err)
	}
	remove()

	defer func() {
		if recover() == nil {
			t.Errorf("Inject without Err did not panic")
		}
	}()
	s.Inject(memory.Fault{})
}

func TestCalls(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	if _, err := s.Create(ctx, ref, map[string][]byte{"token": []byte("t")}, owner); err != nil {
		t.Fatal(err)
	}
	m, _, _ := secrets.ReadIfChanged(ctx, s, ref, "")
	_, _, _ = secrets.ReadIfChanged(ctx, s, ref, m.Version)
	_, _ = s.Head(ctx, secrets.Ref{})
	want := []memory.Call{
		{Op: secrets.OpCreate, Ref: ref},
		{Op: secrets.OpGet, Ref: ref},
		{Op: secrets.OpGet, Ref: ref},
		{Op: secrets.OpHead},
	}
	got := s.Calls()
	if len(got) != len(want) {
		t.Fatalf("Calls: %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestVersionsAreNeverReused(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	data := map[string][]byte{"token": []byte("t")}
	m1, err := s.Create(ctx, ref, data, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, ref, owner, m1.Version); err != nil {
		t.Fatal(err)
	}
	m2, err := s.Create(ctx, ref, data, owner)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Version == m1.Version {
		t.Errorf("a secret created again got the version %s of the one deleted", m2.Version)
	}
	// A Delete with the version of the earlier secret does not delete
	// the new one.
	if err := s.Delete(ctx, ref, owner, m1.Version); !errors.Is(err, secrets.ErrConflict) {
		t.Errorf("Delete with the earlier secret's version: %v, want ErrConflict", err)
	}
}

func TestUIDCompared(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	m, err := s.Create(ctx, ref, map[string][]byte{"token": []byte("t")}, owner)
	if err != nil {
		t.Fatal(err)
	}
	moved := owner
	moved.UID = "uid-2"
	if _, err := s.Update(ctx, ref, map[string][]byte{"token": []byte("u")}, moved, m.Version); !errors.Is(err, secrets.ErrNotManaged) {
		t.Errorf("Update by an owner of the same name with another UID: %v, want ErrNotManaged", err)
	}
	noUID := owner
	noUID.UID = ""
	if _, err := s.Update(ctx, ref, map[string][]byte{"token": []byte("u")}, noUID, m.Version); err != nil {
		t.Errorf("Update by the owner without its UID: %v", err)
	}
}

func TestOwnersOfSystemItems(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	keyring := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)
	for _, o := range []secrets.Owner{
		{Kind: secrets.OwnerKindSystem, Name: "vault"},
		{Kind: secrets.OwnerKindSystem, Namespace: "meshi-system", Name: "auth"},
		{Kind: "MeshiAccount", Name: "auth"},
		secrets.UserOwner("meshi-system", "alice", ""),
	} {
		if _, err := s.Create(ctx, keyring, nil, o); !errors.Is(err, secrets.ErrInvalid) {
			t.Errorf("Create of the keyring for %+v: %v, want ErrInvalid", o, err)
		}
	}
}
