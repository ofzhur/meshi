// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// knownBackends are the backends Status lists even when they are off.
var knownBackends = []Backend{Kubernetes, Vault}

// Router is the Store meshi uses: it passes each call to the store of the
// backend the Ref names. A Ref that names a backend that is off fails
// with ErrNotConfigured, one that names none with ErrInvalid.
type Router struct {
	stores  map[Backend]Store
	created time.Time
}

// NewRouter returns a Router over stores, one per configured backend. A
// nil Store is a backend that is off.
func NewRouter(stores map[Backend]Store) *Router {
	r := &Router{stores: make(map[Backend]Store, len(stores)), created: time.Now()}
	for b, s := range stores {
		if s != nil {
			r.stores[b] = s
		}
	}
	return r
}

// Backends returns the configured backends, sorted.
func (r *Router) Backends() []Backend {
	out := make([]Backend, 0, len(r.stores))
	for b := range r.stores {
		out = append(out, b)
	}
	slices.Sort(out)
	return out
}

// route returns the store of ref's backend.
func (r *Router) route(op string, ref Ref) (Store, error) {
	if ref.Backend == "" {
		return nil, &Error{Op: op, Location: routeLocation(ref), Err: fmt.Errorf("%w: the reference names no backend", ErrInvalid)}
	}
	s, ok := r.stores[ref.Backend]
	if !ok {
		return nil, &Error{Op: op, Location: routeLocation(ref), Err: fmt.Errorf("%w: meshi runs without a %s backend", ErrNotConfigured, ref.Backend)}
	}
	return s, nil
}

// routeLocation names a ref for an error of the Router, which knows no
// backend's naming: "vault team-a/hetzner/robot-main", "vault system
// auth/providers/corp".
func routeLocation(ref Ref) string {
	b := string(ref.Backend)
	if b == "" {
		b = "secret"
	}
	if ref.System {
		return b + " system " + ref.Name
	}
	if ref.Namespace == "" {
		return b + " " + ref.Name
	}
	return b + " " + ref.Namespace + "/" + ref.Name
}

// Head implements Reader.
func (r *Router) Head(ctx context.Context, ref Ref) (Meta, error) {
	s, err := r.route(OpHead, ref)
	if err != nil {
		return Meta{}, err
	}
	return s.Head(ctx, ref)
}

// Get implements Reader.
func (r *Router) Get(ctx context.Context, ref Ref, version string) (Meta, map[string][]byte, error) {
	s, err := r.route(OpGet, ref)
	if err != nil {
		return Meta{}, nil, err
	}
	return s.Get(ctx, ref, version)
}

// Keys implements Reader.
func (r *Router) Keys(ctx context.Context, ref Ref) (Meta, []string, error) {
	s, err := r.route(OpKeys, ref)
	if err != nil {
		return Meta{}, nil, err
	}
	return s.Keys(ctx, ref)
}

// ReadIfChanged implements ChangeReader: it passes the call to the
// backend's own ReadIfChanged when it has one (kubernetes: one GET).
func (r *Router) ReadIfChanged(ctx context.Context, ref Ref, known string) (Meta, map[string][]byte, error) {
	s, err := r.route(OpGet, ref)
	if err != nil {
		return Meta{}, nil, err
	}
	return ReadIfChanged(ctx, s, ref, known)
}

// Create implements Writer.
func (r *Router) Create(ctx context.Context, ref Ref, data map[string][]byte, owner Owner) (Meta, error) {
	s, err := r.route(OpCreate, ref)
	if err != nil {
		return Meta{}, err
	}
	return s.Create(ctx, ref, data, owner)
}

// Update implements Writer.
func (r *Router) Update(ctx context.Context, ref Ref, data map[string][]byte, owner Owner, ifVersion string) (Meta, error) {
	s, err := r.route(OpUpdate, ref)
	if err != nil {
		return Meta{}, err
	}
	return s.Update(ctx, ref, data, owner, ifVersion)
}

// Bind implements Writer.
func (r *Router) Bind(ctx context.Context, ref Ref, owner Owner) error {
	s, err := r.route(OpBind, ref)
	if err != nil {
		return err
	}
	return s.Bind(ctx, ref, owner)
}

// Destroy implements Writer.
func (r *Router) Destroy(ctx context.Context, ref Ref, owner Owner) error {
	s, err := r.route(OpDestroy, ref)
	if err != nil {
		return err
	}
	return s.Destroy(ctx, ref, owner)
}

// Delete implements Writer.
func (r *Router) Delete(ctx context.Context, ref Ref, owner Owner, ifVersion string) error {
	s, err := r.route(OpDelete, ref)
	if err != nil {
		return err
	}
	return s.Delete(ctx, ref, owner, ifVersion)
}

// Status implements Store: the states the configured backends report,
// and not_configured for kubernetes and vault when they are off. The
// order is kubernetes, vault, then any other backend by name.
func (r *Router) Status() []BackendStatus {
	var out []BackendStatus
	for _, b := range knownBackends {
		s, ok := r.stores[b]
		if !ok {
			out = append(out, BackendStatus{
				Backend: b, State: StateNotConfigured, Since: r.created,
				Message: fmt.Sprintf("meshi runs without a %s backend", b),
			})
			continue
		}
		out = append(out, r.backendStatus(b, s)...)
	}
	for _, b := range r.Backends() {
		if !slices.Contains(knownBackends, b) {
			out = append(out, r.backendStatus(b, r.stores[b])...)
		}
	}
	return out
}

// backendStatus is what store s reports for backend b. A store that
// reports nothing is taken as available since the Router was made.
func (r *Router) backendStatus(b Backend, s Store) []BackendStatus {
	st := s.Status()
	if len(st) == 0 {
		return []BackendStatus{{Backend: b, State: StateAvailable, Since: r.created}}
	}
	return st
}

var (
	_ Store        = (*Router)(nil)
	_ ChangeReader = (*Router)(nil)
)
