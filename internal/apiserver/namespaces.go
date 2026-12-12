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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
)

// watchedClient is the API's client when meshi watches some namespaces
// only (--watch-namespaces): the manager's cache holds nothing of the
// others and fails to read them. Here a read of another namespace finds
// nothing, as in an empty namespace; writes go through.
type watchedClient struct {
	client.Client
	namespaces []string
}

func (c watchedClient) watched(ns string) bool {
	return ns == "" || slices.Contains(c.namespaces, ns)
}

func (c watchedClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if !c.watched(key.Namespace) {
		gr := schema.GroupResource{}
		if gvk, err := apiutil.GVKForObject(obj, c.Scheme()); err == nil {
			gr = schema.GroupResource{Group: gvk.Group, Resource: strings.ToLower(gvk.Kind) + "s"}
		}
		return apierrors.NewNotFound(gr, key.Name)
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c watchedClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	lo := (&client.ListOptions{}).ApplyOptions(opts)
	if !c.watched(lo.Namespace) {
		return meta.SetList(list, nil)
	}
	return c.Client.List(ctx, list, opts...)
}
