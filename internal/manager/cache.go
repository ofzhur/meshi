// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
)

// systemCache is the manager's cache when sign-in sessions may be on.
// The kinds of auth.meshi.zhurko.de (MeshiUser, MeshiRoleBinding,
// MeshiSession) come from a cache of meshi's own namespace only, whatever
// --watch-namespaces says; every other kind from the cache of the watched
// namespaces. Both make their informers when a kind is first read or
// watched, so meshi watches no auth kind, and needs none of their CRDs,
// until sign-in sessions start.
//
// cache.Options.ByObject cannot do this: the manager would look the auth
// kinds up at start and fail without their CRDs.
type systemCache struct {
	scheme *runtime.Scheme
	main   cache.Cache
	system cache.Cache

	mu sync.Mutex
	// used are the auth kinds asked for, for the tests.
	used map[string]bool
}

var _ cache.Cache = (*systemCache)(nil)

// newSystemCache makes the cache: opts are the manager's, namespace is
// --system-namespace.
func newSystemCache(cfg *rest.Config, opts cache.Options, namespace string) (*systemCache, error) {
	if namespace == "" {
		return nil, errors.New("the cache of the sign-in kinds needs the system namespace")
	}
	main, err := cache.New(cfg, opts)
	if err != nil {
		return nil, err
	}
	// The sign-in kinds keep their managedFields: the auth controllers
	// read who wrote a user or a role binding from them.
	system, err := cache.New(cfg, cache.Options{
		HTTPClient:        opts.HTTPClient,
		Scheme:            opts.Scheme,
		Mapper:            opts.Mapper,
		SyncPeriod:        opts.SyncPeriod,
		DefaultNamespaces: map[string]cache.Config{namespace: {}},
	})
	if err != nil {
		return nil, err
	}
	return &systemCache{scheme: opts.Scheme, main: main, system: system, used: map[string]bool{}}, nil
}

// isSystemKind says whether gvk is one of the sign-in kinds.
func isSystemKind(gvk schema.GroupVersionKind) bool {
	return gvk.Group == authv1alpha1.Group
}

// forGVK is the cache of gvk.
func (c *systemCache) forGVK(gvk schema.GroupVersionKind) cache.Cache {
	if !isSystemKind(gvk) {
		return c.main
	}
	c.mu.Lock()
	c.used[strings.TrimSuffix(gvk.Kind, "List")] = true
	c.mu.Unlock()
	return c.system
}

// forObject is the cache of obj's kind (or of its items' kind, for a
// list).
func (c *systemCache) forObject(obj runtime.Object) (cache.Cache, error) {
	gvk, err := apiutil.GVKForObject(obj, c.scheme)
	if err != nil {
		return nil, err
	}
	gvk.Kind = strings.TrimSuffix(gvk.Kind, "List")
	return c.forGVK(gvk), nil
}

// usedKinds are the sign-in kinds asked for so far.
func (c *systemCache) usedKinds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for k := range c.used {
		out = append(out, k)
	}
	return out
}

func (c *systemCache) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	ca, err := c.forObject(obj)
	if err != nil {
		return err
	}
	return ca.Get(ctx, key, obj, opts...)
}

func (c *systemCache) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	ca, err := c.forObject(list)
	if err != nil {
		return err
	}
	return ca.List(ctx, list, opts...)
}

func (c *systemCache) GetInformer(ctx context.Context, obj client.Object, opts ...cache.InformerGetOption) (cache.Informer, error) {
	ca, err := c.forObject(obj)
	if err != nil {
		return nil, err
	}
	return ca.GetInformer(ctx, obj, opts...)
}

func (c *systemCache) GetInformerForKind(ctx context.Context, gvk schema.GroupVersionKind, opts ...cache.InformerGetOption) (cache.Informer, error) {
	return c.forGVK(gvk).GetInformerForKind(ctx, gvk, opts...)
}

func (c *systemCache) RemoveInformer(ctx context.Context, obj client.Object) error {
	ca, err := c.forObject(obj)
	if err != nil {
		return err
	}
	return ca.RemoveInformer(ctx, obj)
}

func (c *systemCache) IndexField(ctx context.Context, obj client.Object, field string, extractValue client.IndexerFunc) error {
	ca, err := c.forObject(obj)
	if err != nil {
		return err
	}
	return ca.IndexField(ctx, obj, field, extractValue)
}

// Start runs both caches until ctx ends.
func (c *systemCache) Start(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 2)
	for _, ca := range []cache.Cache{c.main, c.system} {
		go func() { errs <- ca.Start(ctx) }()
	}
	var first error
	for range 2 {
		if err := <-errs; err != nil && !errors.Is(err, context.Canceled) && first == nil {
			first = err
			cancel()
		}
	}
	return first
}

// WaitForCacheSync waits for the informers of both caches.
func (c *systemCache) WaitForCacheSync(ctx context.Context) bool {
	main := c.main.WaitForCacheSync(ctx)
	return c.system.WaitForCacheSync(ctx) && main
}

// withoutTexts takes the texts of the survey and of the decision out of a
// MeshiHostDisks before the cache keeps it: up to 256 and 64 KiB for each
// host, which nobody reads there. Objects of other kinds stay as they are.
func withoutTexts(obj any) (any, error) {
	d, ok := obj.(*v1alpha1.MeshiHostDisks)
	if !ok {
		return obj, nil
	}
	if d.Status.Survey != nil {
		d.Status.Survey.Text = ""
	}
	if d.Spec.Decision != nil {
		d.Spec.Decision.Text = ""
	}
	return obj, nil
}
