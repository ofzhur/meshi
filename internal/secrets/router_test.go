// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package secrets_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
	"github.com/ofzhur/meshi/internal/secrets/secretstest"
)

// TestRouterContract runs the contract through a Router over the memory
// store.
func TestRouterContract(t *testing.T) {
	secretstest.Run(t, func(t *testing.T) secretstest.Harness {
		m := memory.New(secrets.Kubernetes)
		return secretstest.Harness{
			Store:           secrets.NewRouter(map[secrets.Backend]secrets.Store{secrets.Kubernetes: m}),
			Backend:         secrets.Kubernetes,
			Namespace:       "team-a",
			SystemNamespace: "meshi-system",
			Put:             func(t *testing.T, ref secrets.Ref, data map[string][]byte) { m.Put(ref, data) },
			Fail: func(t *testing.T, cause error) secrets.Store {
				if errors.Is(cause, secrets.ErrUnavailable) {
					m.SetState(secrets.StateUnavailable)
				} else {
					m.Inject(memory.Fault{Err: cause})
				}
				return secrets.NewRouter(map[secrets.Backend]secrets.Store{secrets.Kubernetes: m})
			},
		}
	})
}

func TestRouterNotConfigured(t *testing.T) {
	ctx := t.Context()
	r := secrets.NewRouter(map[secrets.Backend]secrets.Store{secrets.Kubernetes: memory.New(secrets.Kubernetes), secrets.Vault: nil})
	vaultRef := secrets.Ref{Backend: secrets.Vault, Namespace: "team-a", Name: "hetzner/robot-main"}
	owner := secrets.Owner{Kind: "MeshiAccount", Namespace: "team-a", Name: "robot-main"}
	data := map[string][]byte{"token": []byte("t")}
	calls := map[string]func(ref secrets.Ref) error{
		secrets.OpHead: func(ref secrets.Ref) error { _, err := r.Head(ctx, ref); return err },
		secrets.OpGet:  func(ref secrets.Ref) error { _, _, err := r.Get(ctx, ref, ""); return err },
		secrets.OpKeys: func(ref secrets.Ref) error { _, _, err := r.Keys(ctx, ref); return err },
		secrets.OpCreate: func(ref secrets.Ref) error {
			_, err := r.Create(ctx, ref, data, owner)
			return err
		},
		secrets.OpUpdate: func(ref secrets.Ref) error {
			_, err := r.Update(ctx, ref, data, owner, "")
			return err
		},
		secrets.OpBind:    func(ref secrets.Ref) error { return r.Bind(ctx, ref, owner) },
		secrets.OpDestroy: func(ref secrets.Ref) error { return r.Destroy(ctx, ref, owner) },
		secrets.OpDelete:  func(ref secrets.Ref) error { return r.Delete(ctx, ref, owner, "1") },
	}
	for op, call := range calls {
		err := call(vaultRef)
		var se *secrets.Error
		if !errors.Is(err, secrets.ErrNotConfigured) || !errors.As(err, &se) || se.Op != op {
			t.Errorf("%s of a vault ref without vault: %v, want ErrNotConfigured", op, err)
			continue
		}
		if se.Location != "vault team-a/hetzner/robot-main" {
			t.Errorf("%s: location %q", op, se.Location)
		}
		if err := call(secrets.Ref{Namespace: "team-a", Name: "x"}); !errors.Is(err, secrets.ErrInvalid) {
			t.Errorf("%s of a ref without a backend: %v, want ErrInvalid", op, err)
		}
	}
	_, _, err := secrets.ReadIfChanged(ctx, r, secrets.SystemRef(secrets.Vault, "auth/providers/corp"), "")
	if !errors.Is(err, secrets.ErrNotConfigured) || !strings.Contains(err.Error(), "vault system auth/providers/corp") {
		t.Errorf("ReadIfChanged of a vault system ref without vault: %v", err)
	}
	if got := r.Backends(); len(got) != 1 || got[0] != secrets.Kubernetes {
		t.Errorf("Backends: %v, want [kubernetes]", got)
	}
}

// oneShot is a store whose ReadIfChanged answers once, so that a test can
// see the Router pass the call on rather than use Head and Get.
type oneShot struct {
	secrets.Store
	used bool
}

func (o *oneShot) ReadIfChanged(ctx context.Context, ref secrets.Ref, known string) (secrets.Meta, map[string][]byte, error) {
	o.used = true
	return secrets.Meta{Version: "7"}, nil, nil
}

func TestRouterPassesReadIfChanged(t *testing.T) {
	o := &oneShot{Store: memory.New(secrets.Kubernetes)}
	r := secrets.NewRouter(map[secrets.Backend]secrets.Store{secrets.Kubernetes: o})
	m, data, err := secrets.ReadIfChanged(t.Context(), r, secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring), "7")
	if err != nil || data != nil || m.Version != "7" || !o.used {
		t.Errorf("ReadIfChanged through the Router: %+v, %v, %v; the backend's own used: %v", m, data, err, o.used)
	}
}

// statusStore reports fixed states.
type statusStore struct {
	secrets.Store
	st []secrets.BackendStatus
}

func (s statusStore) Status() []secrets.BackendStatus { return s.st }

func TestRouterStatus(t *testing.T) {
	since := time.Date(2026, 12, 12, 9, 12, 44, 0, time.UTC)
	vault := secrets.BackendStatus{Backend: secrets.Vault, State: secrets.StateSealed, Since: since, Message: "vault at https://vault:8200 is sealed"}
	for _, tc := range []struct {
		name   string
		stores map[secrets.Backend]secrets.Store
		want   []string
	}{
		{"none", nil, []string{"kubernetes not_configured", "vault not_configured"}},
		{"kubernetes", map[secrets.Backend]secrets.Store{secrets.Kubernetes: memory.New(secrets.Kubernetes)},
			[]string{"kubernetes available", "vault not_configured"}},
		{"vault", map[secrets.Backend]secrets.Store{secrets.Vault: statusStore{st: []secrets.BackendStatus{vault}}},
			[]string{"kubernetes not_configured", "vault sealed"}},
		{"both and another", map[secrets.Backend]secrets.Store{
			"other":            statusStore{},
			secrets.Vault:      statusStore{st: []secrets.BackendStatus{vault}},
			secrets.Kubernetes: memory.New(secrets.Kubernetes),
		}, []string{"kubernetes available", "vault sealed", "other available"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := secrets.NewRouter(tc.stores).Status()
			var got []string
			for _, s := range st {
				got = append(got, string(s.Backend)+" "+s.State)
				if s.Since.IsZero() {
					t.Errorf("%s: no Since", s.Backend)
				}
				if s.State == secrets.StateNotConfigured && s.Message != "meshi runs without a "+string(s.Backend)+" backend" {
					t.Errorf("%s: message %q", s.Backend, s.Message)
				}
				if s.Backend == secrets.Vault && s.State == secrets.StateSealed && s != vault {
					t.Errorf("vault's status changed on the way: %+v", s)
				}
			}
			if strings.Join(got, ", ") != strings.Join(tc.want, ", ") {
				t.Errorf("Status: %v, want %v", got, tc.want)
			}
		})
	}
}
