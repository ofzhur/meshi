// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"fmt"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// settleTimeout is the longest a write waits for this process's cache.
	settleTimeout = time.Second
	// settlePoll is the longest pause between two looks into the cache;
	// the first ones are shorter.
	settlePoll = 5 * time.Millisecond
)

// settlingClient is the manager's client when meshi runs on its database.
// The manager's client reads from a cache that follows the store, some
// milliseconds behind it: a person who was just created could not sign in
// yet, and a session that was just ended would still be taken. So a write
// here returns once this process's own cache has it, or after
// settleTimeout.
//
// It is for the store only, whose resourceVersions are numbers that grow
// with every write of any object. In Kubernetes the same race exists, and
// there a resourceVersion is opaque to a client.
type settlingClient struct {
	client.Client
	cache cache.Cache
	// live are the kinds the client reads from the store itself.
	live map[schema.GroupVersionKind]bool
}

var _ client.NewClientFunc = newSettlingClient

// newSettlingClient makes the client for ctrl.Options.NewClient.
func newSettlingClient(cfg *rest.Config, opts client.Options) (client.Client, error) {
	c, err := client.New(cfg, opts)
	if err != nil {
		return nil, err
	}
	ca, ok := opts.Cache.Reader.(cache.Cache)
	if !ok {
		return nil, fmt.Errorf("the client reads from a %T, which is no cache", opts.Cache.Reader)
	}
	s := &settlingClient{Client: c, cache: ca, live: map[schema.GroupVersionKind]bool{}}
	for _, obj := range opts.Cache.DisableFor {
		gvk, err := c.GroupVersionKindFor(obj)
		if err != nil {
			return nil, err
		}
		s.live[gvk] = true
	}
	return s, nil
}

func (s *settlingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if err := s.Client.Create(ctx, obj, opts...); err != nil {
		return err
	}
	s.waitWritten(ctx, obj, (&client.CreateOptions{}).ApplyOptions(opts).DryRun)
	return nil
}

func (s *settlingClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if err := s.Client.Update(ctx, obj, opts...); err != nil {
		return err
	}
	s.waitWritten(ctx, obj, (&client.UpdateOptions{}).ApplyOptions(opts).DryRun)
	return nil
}

func (s *settlingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if err := s.Client.Patch(ctx, obj, patch, opts...); err != nil {
		return err
	}
	s.waitWritten(ctx, obj, (&client.PatchOptions{}).ApplyOptions(opts).DryRun)
	return nil
}

func (s *settlingClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	if err := s.Client.Delete(ctx, obj, opts...); err != nil {
		return err
	}
	if dryRun := (&client.DeleteOptions{}).ApplyOptions(opts).DryRun; len(dryRun) == 0 {
		// One with finalizers is only marked as deleted.
		s.wait(ctx, obj, func(have client.Object) bool {
			return have == nil || !have.GetDeletionTimestamp().IsZero() || newer(have, obj)
		})
	}
	return nil
}

func (s *settlingClient) Status() client.SubResourceWriter {
	return &settlingStatus{SubResourceWriter: s.Client.Status(), client: s}
}

// settlingStatus is settlingClient for the status subresource.
type settlingStatus struct {
	client.SubResourceWriter
	client *settlingClient
}

func (s *settlingStatus) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	if err := s.SubResourceWriter.Update(ctx, obj, opts...); err != nil {
		return err
	}
	s.client.waitWritten(ctx, obj, (&client.SubResourceUpdateOptions{}).ApplyOptions(opts).DryRun)
	return nil
}

func (s *settlingStatus) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	if err := s.SubResourceWriter.Patch(ctx, obj, patch, opts...); err != nil {
		return err
	}
	s.client.waitWritten(ctx, obj, (&client.SubResourcePatchOptions{}).ApplyOptions(opts).DryRun)
	return nil
}

// waitWritten waits for the state obj that a write has returned.
func (s *settlingClient) waitWritten(ctx context.Context, obj client.Object, dryRun []string) {
	if len(dryRun) > 0 {
		return
	}
	want := revisionOf(obj)
	if want == 0 {
		return
	}
	// A write that takes the last finalizer from a deleted object removes
	// the object.
	if !obj.GetDeletionTimestamp().IsZero() && len(obj.GetFinalizers()) == 0 {
		s.wait(ctx, obj, func(have client.Object) bool { return have == nil || newer(have, obj) })
		return
	}
	s.wait(ctx, obj, func(have client.Object) bool { return have != nil && revisionOf(have) >= want })
}

// newer says whether have, from the cache, is another object of the same
// name, made after obj. That is not known when the caller has named obj
// only, as a delete by name does.
func newer(have, obj client.Object) bool {
	return obj.GetUID() != "" && have.GetUID() != obj.GetUID() && revisionOf(have) > revisionOf(obj)
}

// revisionOf is the resourceVersion of an object of the store, 0 when it
// has none.
func revisionOf(obj client.Object) int64 {
	rev, err := strconv.ParseInt(obj.GetResourceVersion(), 10, 64)
	if err != nil {
		return 0
	}
	return rev
}

// wait looks for obj in the cache until done accepts what is there, nil
// for nothing. The write has succeeded already, so nothing here is an
// error: when the time is over, ctx ends, or the cache does not have this
// kind or this namespace, the caller goes on as it does with Kubernetes.
func (s *settlingClient) wait(ctx context.Context, obj client.Object, done func(have client.Object) bool) {
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	if !s.cached(ctx, obj) {
		return
	}
	pause := 100 * time.Microsecond
	for {
		have, err := s.read(ctx, obj)
		if err != nil || done(have) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, settlePoll)
	}
}

// cached says whether the client reads objects like obj from a cache that
// is filled. One that still fills does not answer readers before it has;
// a write must not wait for that.
func (s *settlingClient) cached(ctx context.Context, obj client.Object) bool {
	if _, ok := obj.(runtime.Unstructured); ok {
		return false
	}
	gvk, err := s.GroupVersionKindFor(obj)
	if err != nil || s.live[gvk] {
		return false
	}
	inf, err := s.cache.GetInformer(ctx, obj, cache.BlockUntilSynced(false))
	return err == nil && inf.HasSynced()
}

// read reads obj from the cache, nil when it is not there.
func (s *settlingClient) read(ctx context.Context, obj client.Object) (client.Object, error) {
	gvk, err := s.GroupVersionKindFor(obj)
	if err != nil {
		return nil, err
	}
	fresh, err := s.Scheme().New(gvk)
	if err != nil {
		return nil, err
	}
	have, ok := fresh.(client.Object)
	if !ok {
		return nil, fmt.Errorf("%s is no object", gvk)
	}
	err = s.cache.Get(ctx, client.ObjectKeyFromObject(obj), have)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return have, err
}
