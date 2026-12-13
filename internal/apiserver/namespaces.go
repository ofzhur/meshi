// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
)

// watchedClient is the API's client when meshi watches some namespaces
// only (--watch-namespaces): the manager's cache holds nothing of the
// others and fails to read them. Here a read of another namespace finds
// nothing, as in an empty namespace, and a write there finds nothing to
// write (not found): meshi's RBAC may reach further than the namespaces
// it watches (a ClusterRole, several meshis in one cluster), the API
// does not.
type watchedClient struct {
	client.Client
	namespaces []string
}

func (c watchedClient) watched(ns string) bool {
	return ns == "" || slices.Contains(c.namespaces, ns)
}

// notFound is the error of an object in a namespace meshi does not watch.
func (c watchedClient) notFound(obj runtime.Object, name string) error {
	gr := schema.GroupResource{}
	if gvk, err := apiutil.GVKForObject(obj, c.Scheme()); err == nil {
		gr = schema.GroupResource{Group: gvk.Group, Resource: strings.ToLower(strings.TrimSuffix(gvk.Kind, "List")) + "s"}
	}
	return apierrors.NewNotFound(gr, name)
}

func (c watchedClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if !c.watched(key.Namespace) {
		return c.notFound(obj, key.Name)
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c watchedClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if !c.watched(obj.GetNamespace()) {
		return c.notFound(obj, obj.GetName())
	}
	return c.Client.Create(ctx, obj, opts...)
}

func (c watchedClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if !c.watched(obj.GetNamespace()) {
		return c.notFound(obj, obj.GetName())
	}
	return c.Client.Update(ctx, obj, opts...)
}

func (c watchedClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if !c.watched(obj.GetNamespace()) {
		return c.notFound(obj, obj.GetName())
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func (c watchedClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	if !c.watched(obj.GetNamespace()) {
		return c.notFound(obj, obj.GetName())
	}
	return c.Client.Delete(ctx, obj, opts...)
}

// DeleteAllOf needs a watched namespace for a namespaced kind: without
// one it would delete in every namespace.
func (c watchedClient) DeleteAllOf(ctx context.Context, obj client.Object, opts ...client.DeleteAllOfOption) error {
	o := (&client.DeleteAllOfOptions{}).ApplyOptions(opts)
	ns := o.Namespace
	if ns == "" {
		if namespaced, err := c.IsObjectNamespaced(obj); err != nil || namespaced {
			return c.notFound(obj, "")
		}
	}
	if !c.watched(ns) {
		return c.notFound(obj, "")
	}
	return c.Client.DeleteAllOf(ctx, obj, opts...)
}

func (c watchedClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	lo := (&client.ListOptions{}).ApplyOptions(opts)
	if !c.watched(lo.Namespace) {
		return meta.SetList(list, nil)
	}
	return c.Client.List(ctx, list, opts...)
}
