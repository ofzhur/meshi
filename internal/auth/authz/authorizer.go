// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// BindingAuthorizer is the Authorizer of sessions: it computes a
// principal's grants from the current Snapshot of role bindings, made of
// the bindings of auth.yaml, the implicit bootstrap bindings and the
// MeshiRoleBindings in meshi's namespace. Requests read the snapshot
// without a lock; every change builds a new one and swaps it in, so a
// changed binding applies from the next request on.
type BindingAuthorizer struct {
	namespace string
	now       func() time.Time

	mu        sync.Mutex // serialises changes
	config    []Binding
	providers map[string]ProviderRules
	bootstrap []Binding
	objects   map[string]Binding

	snap atomic.Pointer[Snapshot]
}

var _ Authorizer = (*BindingAuthorizer)(nil)

// NewBindingAuthorizer makes an authorizer of the MeshiRoleBindings in
// namespace (meshi's namespace; bindings elsewhere are ignored). now is
// the clock of expiry; nil is time.Now. It holds no binding until it is
// given some.
func NewBindingAuthorizer(namespace string, now func() time.Time) *BindingAuthorizer {
	if now == nil {
		now = time.Now
	}
	a := &BindingAuthorizer{namespace: namespace, now: now, objects: map[string]Binding{}}
	a.snap.Store(emptySnapshot)
	return a
}

// Snapshot returns the current bindings.
func (a *BindingAuthorizer) Snapshot() *Snapshot { return a.snap.Load() }

// Grants returns what p holds now (Authorizer).
func (a *BindingAuthorizer) Grants(p *Principal) Grants {
	return a.snap.Load().Grants(p, a.now())
}

// GrantsFrom is Grants with the MeshiRoleBindings that r lists now, in place of
// those that the authorizer has been given: past the cache, for what must not
// go on with a binding whose end this replica has not seen. It keeps nothing of
// the list, and the authorizer stays as it is.
func (a *BindingAuthorizer) GrantsFrom(ctx context.Context, r client.Reader, p *Principal) (Grants, error) {
	var list authv1alpha1.MeshiRoleBindingList
	if err := r.List(ctx, &list, client.InNamespace(a.namespace)); err != nil {
		return Grants{}, fmt.Errorf("listing role bindings: %w", err)
	}
	a.mu.Lock()
	snap := a.snapshotOf(objectBindings(list.Items, a.namespace))
	a.mu.Unlock()
	return snap.Grants(p, a.now()), nil
}

// rebuild swaps in a snapshot of the current bindings; the caller holds
// mu.
func (a *BindingAuthorizer) rebuild() { a.snap.Store(a.snapshotOf(a.objects)) }

// snapshotOf is a snapshot of the bindings of auth.yaml, the implicit ones and
// objects; the caller holds mu.
func (a *BindingAuthorizer) snapshotOf(objects map[string]Binding) *Snapshot {
	all := make([]Binding, 0, len(a.config)+len(a.bootstrap)+len(objects))
	all = append(all, a.config...)
	all = append(all, a.bootstrap...)
	for _, b := range objects {
		all = append(all, b)
	}
	return NewSnapshot(all, a.providers)
}

// objectBindings are the MeshiRoleBindings of items in namespace, by name.
func objectBindings(items []authv1alpha1.MeshiRoleBinding, namespace string) map[string]Binding {
	out := map[string]Binding{}
	for i := range items {
		if items[i].Namespace == namespace {
			out[items[i].Name] = BindingFromObject(&items[i])
		}
	}
	return out
}

// SetConfiguration replaces the bindings of auth.yaml and the rules of
// its providers (config.Config.Bindings and ProviderRules), at start and
// at every reload.
func (a *BindingAuthorizer) SetConfiguration(bindings []Binding, providers map[string]ProviderRules) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.config = make([]Binding, 0, len(bindings))
	for _, b := range bindings {
		b = b.clone()
		b.Source = SourceConfiguration
		a.config = append(a.config, b)
	}
	a.providers = map[string]ProviderRules{}
	for id, r := range providers {
		a.providers[id] = r
	}
	a.rebuild()
}

// SetBootstrap gives the MeshiUser of uid, the bootstrap user named
// username, user-admin and admin in all namespaces (BootstrapBindings).
// An empty uid takes the grant away: local.bootstrap.username was
// removed, or no bootstrap user exists.
func (a *BindingAuthorizer) SetBootstrap(username string, uid types.UID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bootstrap = nil
	if uid != "" {
		a.bootstrap = BootstrapBindings(username, uid)
	}
	a.rebuild()
}

// SetRoleBindings replaces every MeshiRoleBinding with items (a list from
// the cache). Items of other namespaces are ignored.
func (a *BindingAuthorizer) SetRoleBindings(items []authv1alpha1.MeshiRoleBinding) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.objects = objectBindings(items, a.namespace)
	a.rebuild()
}

// UpsertRoleBinding adds or replaces one MeshiRoleBinding. One of
// another namespace is ignored.
func (a *BindingAuthorizer) UpsertRoleBinding(obj *authv1alpha1.MeshiRoleBinding) {
	if obj == nil || obj.Namespace != a.namespace {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.objects[obj.Name] = BindingFromObject(obj)
	a.rebuild()
}

// DeleteRoleBinding removes the MeshiRoleBinding of that name.
func (a *BindingAuthorizer) DeleteRoleBinding(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.objects[name]; !ok {
		return
	}
	delete(a.objects, name)
	a.rebuild()
}

// Sync replaces every MeshiRoleBinding with those r lists in meshi's
// namespace: at start, before the event handler has seen them all.
func (a *BindingAuthorizer) Sync(ctx context.Context, r client.Reader) error {
	var list authv1alpha1.MeshiRoleBindingList
	if err := r.List(ctx, &list, client.InNamespace(a.namespace)); err != nil {
		return fmt.Errorf("listing role bindings: %w", err)
	}
	a.SetRoleBindings(list.Items)
	return nil
}

// EventHandler keeps the authorizer up to date from an informer of
// MeshiRoleBindings.
func (a *BindingAuthorizer) EventHandler() toolscache.ResourceEventHandlerFuncs {
	upsert := func(obj any) {
		if b, ok := obj.(*authv1alpha1.MeshiRoleBinding); ok {
			a.UpsertRoleBinding(b)
		}
	}
	return toolscache.ResourceEventHandlerFuncs{
		AddFunc:    upsert,
		UpdateFunc: func(_, obj any) { upsert(obj) },
		DeleteFunc: func(obj any) {
			if t, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
				obj = t.Obj
			}
			if b, ok := obj.(*authv1alpha1.MeshiRoleBinding); ok && b.Namespace == a.namespace {
				a.DeleteRoleBinding(b.Name)
			}
		},
	}
}

// RoleBindingNames returns the names of the MeshiRoleBindings the
// authorizer holds, sorted.
func (a *BindingAuthorizer) RoleBindingNames() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, 0, len(a.objects))
	for n := range a.objects {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}
