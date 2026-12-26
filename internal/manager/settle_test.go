// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
)

// never is a delay of the cache that no test waits for.
const never = time.Hour

// settleEnv is a database, a cache that is late, and a settlingClient on
// both.
type settleEnv struct {
	*testing.T
	cfg   *rest.Config
	cache cache.Cache
	c     client.Client
}

func newSettleEnv(t *testing.T, delay time.Duration) *settleEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("opens a database")
	}
	scheme, err := NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	env := &testenv.Environment{
		CRDDirectoryPaths: []string{filepath.Join("..", "..", "config", "crd", "bases")}, Scheme: scheme,
		Store: testenv.Database(), FeedDelay: delay,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	ca, err := cache.New(cfg, cache.Options{Scheme: scheme, DefaultNamespaces: map[string]cache.Config{"team-a": {}}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := newSettlingClient(cfg, client.Options{Scheme: scheme, Cache: &client.CacheOptions{Reader: ca, DisableFor: []client.Object{&corev1.Secret{}}}})
	if err != nil {
		t.Fatal(err)
	}
	return &settleEnv{T: t, cfg: cfg, cache: ca, c: c}
}

// start starts the cache and waits until it has the hosts.
func (e *settleEnv) start() {
	e.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.cache.Start(ctx) }()
	e.Cleanup(func() {
		cancel()
		e.must(<-done)
	})
	if _, err := e.cache.GetInformer(ctx, &v1alpha1.MeshiHost{}); err != nil {
		e.Fatal(err)
	}
	// GetInformer waits for the hosts only when the cache has started by now.
	if !e.cache.WaitForCacheSync(ctx) {
		e.Fatal("the cache did not fill")
	}
}

func (e *settleEnv) must(err error) {
	e.Helper()
	if err != nil {
		e.Fatal(err)
	}
}

// cached is the host of this name in the cache, nil when there is none.
func (e *settleEnv) cached(name string) *v1alpha1.MeshiHost {
	e.Helper()
	h := &v1alpha1.MeshiHost{}
	err := e.c.Get(e.Context(), types.NamespacedName{Namespace: "team-a", Name: name}, h)
	if apierrors.IsNotFound(err) {
		return nil
	}
	e.must(err)
	return h
}

// took calls fn, which must succeed, and returns how long it took.
func (e *settleEnv) took(fn func() error) time.Duration {
	e.Helper()
	start := time.Now()
	e.must(fn())
	return time.Since(start)
}

func settleHost(name string) *v1alpha1.MeshiHost {
	return &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: name},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345678"},
	}
}

// TestSettle: after every kind of write the cache has it.
func TestSettle(t *testing.T) {
	for _, delay := range []time.Duration{0, 20 * time.Millisecond, 100 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			e := newSettleEnv(t, delay)
			e.start()
			ctx := t.Context()
			h := settleHost("robot-main-1")
			h.Finalizers = []string{"meshi.zhurko.de/test"}
			e.must(e.c.Create(ctx, h))
			if got := e.cached(h.Name); got == nil || got.UID != h.UID {
				t.Fatalf("after the create the cache has %+v", got)
			}
			h.Spec.Description = "updated"
			e.must(e.c.Update(ctx, h))
			if got := e.cached(h.Name); got.Spec.Description != "updated" {
				t.Errorf("after the update the cache has %+v", got.Spec)
			}
			before := h.DeepCopy()
			h.Spec.Description = "patched"
			e.must(e.c.Patch(ctx, h, client.MergeFrom(before)))
			if got := e.cached(h.Name); got.Spec.Description != "patched" {
				t.Errorf("after the patch the cache has %+v", got.Spec)
			}
			h.Status.Phase = v1alpha1.HostAvailable
			e.must(e.c.Status().Update(ctx, h))
			if got := e.cached(h.Name); got.Status.Phase != v1alpha1.HostAvailable {
				t.Errorf("after the update of the status the cache has %+v", got.Status)
			}
			before = h.DeepCopy()
			h.Status.Phase = v1alpha1.HostMaintenance
			e.must(e.c.Status().Patch(ctx, h, client.MergeFrom(before)))
			if got := e.cached(h.Name); got.Status.Phase != v1alpha1.HostMaintenance {
				t.Errorf("after the patch of the status the cache has %+v", got.Status)
			}

			// Marked as deleted, then gone with its finalizer, and the name
			// made again while nobody looks.
			e.must(e.c.Delete(ctx, h))
			marked := e.cached(h.Name)
			if marked == nil || marked.DeletionTimestamp.IsZero() {
				t.Fatalf("after the delete the cache has %+v", marked)
			}
			before = marked.DeepCopy()
			marked.Finalizers = nil
			// Waiting for an object that never comes ends only with the
			// time, and the cache is right then too.
			if d := e.took(func() error { return e.c.Patch(ctx, marked, client.MergeFrom(before)) }); d >= settleTimeout {
				t.Errorf("the patch that takes the last finalizer took %s", d)
			}
			if got := e.cached(h.Name); got != nil {
				t.Errorf("after the last finalizer the cache has %+v", got)
			}
			again := settleHost(h.Name)
			e.must(e.c.Create(ctx, again))
			if got := e.cached(h.Name); got == nil || got.UID != again.UID {
				t.Errorf("after the second create the cache has %+v", got)
			}
			// By the name alone, as a session is ended.
			e.must(e.c.Delete(ctx, settleHost(h.Name)))
			if got := e.cached(h.Name); got != nil {
				t.Errorf("after the delete by name the cache has %+v", got)
			}
		})
	}
}

// TestSettleGivesUp: a cache that does not get the write holds the writer
// up for a second, or until its context ends, and is no error.
func TestSettleGivesUp(t *testing.T) {
	e := newSettleEnv(t, never)
	e.start()
	if d := e.took(func() error { return e.c.Create(t.Context(), settleHost("robot-main-1")) }); d < settleTimeout || d > 3*settleTimeout {
		t.Errorf("the create took %s, want about %s", d, settleTimeout)
	}
	// The context ends while the writer waits, however long the write took.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var ended time.Time
	c, err := newSettlingClient(e.cfg, client.Options{Scheme: e.c.Scheme(), Cache: &client.CacheOptions{Reader: looked{e.cache, func() {
		if ended.IsZero() {
			ended = time.Now()
		}
		cancel()
	}}}})
	e.must(err)
	e.must(c.Create(ctx, settleHost("robot-main-2")))
	switch {
	case ended.IsZero():
		t.Error("the create did not look into the cache")
	case time.Since(ended) > settleTimeout/2:
		t.Errorf("after its context had ended, the create took %s", time.Since(ended))
	}
}

// looked is a cache that tells when somebody has read from it.
type looked struct {
	cache.Cache
	then func()
}

func (c looked) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	defer c.then()
	return c.Cache.Get(ctx, key, obj, opts...)
}

// TestSettleDoesNotWait: where the cache says nothing about the write,
// nothing is waited for.
func TestSettleDoesNotWait(t *testing.T) {
	ctx := t.Context()
	quick := func(e *settleEnv, what string, fn func() error) {
		t.Helper()
		if d := e.took(fn); d >= settleTimeout {
			t.Errorf("%s took %s", what, d)
		}
	}
	idle := newSettleEnv(t, never)
	quick(idle, "a create before the cache has started", func() error { return idle.c.Create(ctx, settleHost("robot-main-1")) })

	e := newSettleEnv(t, never)
	h := settleHost("robot-main-1")
	e.must(e.c.Create(ctx, h))
	e.start()
	quick(e, "a create with dry run", func() error { return e.c.Create(ctx, settleHost("robot-main-2"), client.DryRunAll) })
	quick(e, "an update with dry run", func() error {
		changed := h.DeepCopy()
		changed.Spec.Maintenance = true
		return e.c.Update(ctx, changed, client.DryRunAll)
	})
	quick(e, "a patch with dry run", func() error {
		changed := h.DeepCopy()
		changed.Spec.Maintenance = true
		return e.c.Patch(ctx, changed, client.MergeFrom(h), client.DryRunAll)
	})
	quick(e, "a status patch with dry run", func() error {
		changed := h.DeepCopy()
		changed.Status.Phase = v1alpha1.HostAvailable
		return e.c.Status().Patch(ctx, changed, client.MergeFrom(h), client.DryRunAll)
	})
	quick(e, "a delete with dry run", func() error { return e.c.Delete(ctx, h.DeepCopy(), client.DryRunAll) })
	quick(e, "a write that changes nothing", func() error { return e.c.Update(ctx, h.DeepCopy()) })
	quick(e, "a Secret, which is read live", func() error {
		return e.c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "robot-main-credentials"}})
	})
	quick(e, "a namespace that the cache leaves out", func() error {
		other := settleHost("robot-main-1")
		other.Namespace = "team-b"
		return e.c.Create(ctx, other)
	})
	quick(e, "an object without a type", func() error {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"serverID": "2345678", "accountRef": map[string]any{"name": "robot-main"}}}}
		u.SetGroupVersionKind(v1alpha1.GroupVersion.WithKind("MeshiHost"))
		u.SetNamespace("team-a")
		u.SetName("robot-main-3")
		return e.c.Create(ctx, u)
	})
}

// unsynced is a cache whose informers still fill.
type unsynced struct {
	cache.Cache
	t *testing.T
}

type unsyncedInformer struct{ cache.Informer }

func (unsyncedInformer) HasSynced() bool { return false }

func (c unsynced) GetInformer(context.Context, client.Object, ...cache.InformerGetOption) (cache.Informer, error) {
	return unsyncedInformer{}, nil
}

func (c unsynced) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	c.t.Error("a write reads from a cache that has not synced, which blocks")
	return errors.New("not synced")
}

func TestSettleUnsyncedCache(t *testing.T) {
	e := newSettleEnv(t, 0)
	c, err := newSettlingClient(e.cfg, client.Options{Scheme: e.c.Scheme(), Cache: &client.CacheOptions{Reader: unsynced{t: t}}})
	e.must(err)
	e.must(c.Create(t.Context(), settleHost("robot-main-1")))
}

// TestSettleErrors: an error of the write is the caller's, at once.
func TestSettleErrors(t *testing.T) {
	e := newSettleEnv(t, never)
	e.start()
	ctx := t.Context()
	start := time.Now()
	missing := settleHost("missing")
	missing.ResourceVersion = "1"
	for what, err := range map[string]error{
		"update":        e.c.Update(ctx, missing.DeepCopy()),
		"patch":         e.c.Patch(ctx, missing.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(`{}`))),
		"delete":        e.c.Delete(ctx, missing.DeepCopy()),
		"status update": e.c.Status().Update(ctx, missing.DeepCopy()),
		"status patch":  e.c.Status().Patch(ctx, missing.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(`{}`))),
	} {
		if !apierrors.IsNotFound(err) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := e.c.Create(ctx, settleHost("Not_A_Name")); !apierrors.IsInvalid(err) {
		t.Errorf("create: %v", err)
	}
	if d := time.Since(start); d >= settleTimeout {
		t.Errorf("the errors took %s", d)
	}
}

// TestClientOfTheStore: only on the database does the manager's client
// wait. With Kubernetes it is controller-runtime's own.
func TestClientOfTheStore(t *testing.T) {
	cfg, _ := startEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := DefaultOptions()
	opts.APIBindAddress, opts.HealthProbeBindAddress, opts.MetricsBindAddress = testport.Addr(t), testport.Addr(t), "0"
	opts.AuthMode = "none"
	opts.skipNameValidation = true
	mgr, err := New(ctx, cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, settles := mgr.GetClient().(*settlingClient); settles != testenv.OnDatabase() {
		t.Errorf("on the store %v the client is a %T", testenv.OnDatabase(), mgr.GetClient())
	}
}
