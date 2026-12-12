// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package secrets_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

// headAndGet is a Reader without ReadIfChanged of its own. Before each
// Get it runs between, to change the secret behind the reader's back.
type headAndGet struct {
	s       *memory.Store
	between func()
	heads   int
	gets    int
}

func (h *headAndGet) Head(ctx context.Context, ref secrets.Ref) (secrets.Meta, error) {
	h.heads++
	return h.s.Head(ctx, ref)
}

func (h *headAndGet) Get(ctx context.Context, ref secrets.Ref, version string) (secrets.Meta, map[string][]byte, error) {
	h.gets++
	if h.between != nil {
		h.between()
	}
	return h.s.Get(ctx, ref, version)
}

func (h *headAndGet) Keys(ctx context.Context, ref secrets.Ref) (secrets.Meta, []string, error) {
	return h.s.Keys(ctx, ref)
}

var (
	keyring = secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)
	ring1   = map[string][]byte{"keys": []byte("ring 1")}
)

func TestReadIfChangedHeadAndGet(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	m1, err := s.Create(ctx, keyring, ring1, secrets.AuthOwner)
	if err != nil {
		t.Fatal(err)
	}
	r := &headAndGet{s: s}

	m, data, err := secrets.ReadIfChanged(ctx, r, keyring, m1.Version)
	if err != nil || data != nil || m.Version != m1.Version || r.heads != 1 || r.gets != 0 {
		t.Errorf("unchanged: %+v, %v, %v after %d heads and %d gets; want the Meta alone after one head", m, data, err, r.heads, r.gets)
	}

	r.heads, r.gets = 0, 0
	m, data, err = secrets.ReadIfChanged(ctx, r, keyring, "")
	if err != nil || string(data["keys"]) != "ring 1" || m.Version != m1.Version || r.heads != 1 || r.gets != 1 {
		t.Errorf("no version known: %+v, %v after %d heads and %d gets", m, err, r.heads, r.gets)
	}
}

// TestReadIfChangedRace: a write between the Head and the Get makes
// ReadIfChanged ask again, so that values and version belong together.
func TestReadIfChangedRace(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	m1, err := s.Create(ctx, keyring, ring1, secrets.AuthOwner)
	if err != nil {
		t.Fatal(err)
	}
	writes := 0
	r := &headAndGet{s: s}
	r.between = func() {
		if writes == 0 {
			writes++
			if _, err := s.Update(ctx, keyring, map[string][]byte{"keys": []byte("ring 2")}, secrets.AuthOwner, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	m, data, err := secrets.ReadIfChanged(ctx, r, keyring, m1.Version+"0")
	if err != nil || string(data["keys"]) != "ring 2" || m.Version == m1.Version || r.heads != 2 || r.gets != 2 {
		t.Errorf("after a write in between: %+v, %q, %v after %d heads and %d gets; want ring 2 after two rounds", m, data["keys"], err, r.heads, r.gets)
	}

	// A secret that changes every time: three rounds, then the conflict.
	r = &headAndGet{s: s}
	r.between = func() {
		if _, err := s.Update(ctx, keyring, ring1, secrets.AuthOwner, ""); err != nil {
			t.Fatal(err)
		}
	}
	_, data, err = secrets.ReadIfChanged(ctx, r, keyring, "")
	if !errors.Is(err, secrets.ErrConflict) || data != nil || r.gets != 3 {
		t.Errorf("a secret that keeps changing: %v after %d gets, want ErrConflict after 3", err, r.gets)
	}
}

func TestReadIfChangedErrors(t *testing.T) {
	ctx := t.Context()
	s := memory.New(secrets.Kubernetes)
	r := &headAndGet{s: s}
	m, data, err := secrets.ReadIfChanged(ctx, r, keyring, "")
	if !errors.Is(err, secrets.ErrNotFound) || data != nil || r.gets != 0 {
		t.Errorf("missing: %+v, %v, %v", m, data, err)
	}
	if _, err := s.Create(ctx, keyring, ring1, secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}
	s.Inject(memory.Fault{Ops: []string{secrets.OpGet}, Err: secrets.ErrForbidden})
	m, data, err = secrets.ReadIfChanged(ctx, r, keyring, "")
	if !errors.Is(err, secrets.ErrForbidden) || data != nil || r.gets != 1 {
		t.Errorf("Get denied: %+v, %v, %v after %d gets", m, data, err, r.gets)
	}
}
