// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// syncHarness runs the sync worker's Reconcile against a fake client and
// a fake Robot with the default fleet (10 servers): deterministic tests
// of how a sync meets other writers. The fake client leaves an object's
// generation alone; interceptors that change a spec set it.
type syncHarness struct {
	c     client.Client
	r     *AccountReconciler
	robot *fakehetzner.Robot
	key   types.NamespacedName
}

func newSyncHarness(t *testing.T, funcs interceptor.Funcs) *syncHarness {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	robot := fakehetzner.NewDefaultRobot("#ws+meshitest", "robot-password")
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: "robot-main-credentials"},
		Data: map[string][]byte{
			"login": []byte("#ws+meshitest"), "password": []byte("robot-password"), "url": []byte(newServer(t, robot)),
		},
	}
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: "robot-main", UID: "8f2c1d4e-0000-4000-8000-000000000001", Generation: 1},
		Spec: v1alpha1.MeshiAccountSpec{
			Type:           v1alpha1.ProviderHetznerRobot,
			CredentialsRef: v1alpha1.SecretReference{Name: secret.Name},
			SyncInterval:   &metav1.Duration{Duration: time.Hour},
			HostLabels:     map[string]string{"env": "prod"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(secret, acct).
		WithStatusSubresource(&v1alpha1.MeshiAccount{}, &v1alpha1.MeshiHost{}).
		WithIndex(&v1alpha1.MeshiHost{}, IndexHostAccount, func(o client.Object) []string {
			return []string{o.(*v1alpha1.MeshiHost).Spec.AccountRef.Name}
		}).
		WithInterceptorFuncs(funcs).
		Build()
	opts := Options{Cache: ispclient.New(c, ispclient.Options{})}.withDefaults(nil)
	r := &AccountReconciler{Client: c, APIReader: c, Scheme: scheme, Options: opts}
	return &syncHarness{c: c, r: r, robot: robot, key: client.ObjectKeyFromObject(acct)}
}

func (h *syncHarness) reconcile(t *testing.T) ctrl.Result {
	t.Helper()
	res, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: h.key})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

func (h *syncHarness) account(t *testing.T) *v1alpha1.MeshiAccount {
	t.Helper()
	var acct v1alpha1.MeshiAccount
	if err := h.c.Get(context.Background(), h.key, &acct); err != nil {
		t.Fatal(err)
	}
	return &acct
}

func (h *syncHarness) hosts(t *testing.T) []v1alpha1.MeshiHost {
	t.Helper()
	var list v1alpha1.MeshiHostList
	if err := h.c.List(context.Background(), &list, client.InNamespace(h.key.Namespace)); err != nil {
		t.Fatal(err)
	}
	return list.Items
}

// TestSyncSpecChangedDuringSync: a spec that changes while a sync runs
// is not recorded as observed by that sync (whose status patch meets a
// conflict and is applied again to the new object), so the next
// reconcile syncs again at once with the new spec.
func TestSyncSpecChangedDuringSync(t *testing.T) {
	var changed atomic.Bool
	h := newSyncHarness(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if _, ok := obj.(*v1alpha1.MeshiAccount); ok && changed.CompareAndSwap(false, true) {
				// an operator changes hostLabels while the listing runs
				var cur v1alpha1.MeshiAccount
				if err := c.Get(ctx, client.ObjectKeyFromObject(obj), &cur); err != nil {
					return err
				}
				cur.Spec.HostLabels = map[string]string{"env": "staging"}
				cur.Generation++
				if err := c.Update(ctx, &cur); err != nil {
					return err
				}
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})

	h.reconcile(t)
	acct := h.account(t)
	if !changed.Load() || acct.Generation != 2 {
		t.Fatalf("the spec was not changed during the sync: generation %d", acct.Generation)
	}
	if acct.Status.ObservedGeneration != 1 {
		t.Errorf("observedGeneration %d after a sync of generation 1", acct.Status.ObservedGeneration)
	}
	if c := meta.FindStatusCondition(acct.Status.Conditions, v1alpha1.ConditionSynced); c == nil || c.ObservedGeneration != 1 {
		t.Errorf("Synced condition %+v, want observedGeneration 1", c)
	}
	for _, host := range h.hosts(t) {
		if host.Labels["env"] != "prod" {
			t.Fatalf("host %s labels %v", host.Name, host.Labels)
		}
	}

	// the reconcile the spec change brings syncs again, at once
	requests := h.robot.TotalRequests()
	if res := h.reconcile(t); res.RequeueAfter != time.Hour {
		t.Errorf("requeue after %s, want the interval", res.RequeueAfter)
	}
	if h.robot.TotalRequests() == requests {
		t.Fatal("no sync after the spec changed")
	}
	acct = h.account(t)
	if acct.Status.ObservedGeneration != 2 {
		t.Errorf("observedGeneration %d after a sync of generation 2", acct.Status.ObservedGeneration)
	}
	for _, host := range h.hosts(t) {
		if host.Labels["env"] != "staging" {
			t.Errorf("host %s labels %v", host.Name, host.Labels)
		}
	}
}

// TestSyncHostDeletedDuringSync: a host an operator deletes while a sync
// runs is no failure of the sync; the next one creates it again.
func TestSyncHostDeletedDuringSync(t *testing.T) {
	var victim atomic.Value
	victim.Store("")
	deleteFirst := func(ctx context.Context, c client.Client, obj client.Object) {
		if name := victim.Load().(string); name != "" && obj.GetName() == name {
			if _, ok := obj.(*v1alpha1.MeshiHost); ok {
				victim.Store("")
				_ = c.Delete(ctx, obj.DeepCopyObject().(client.Object))
			}
		}
	}
	h := newSyncHarness(t, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			deleteFirst(ctx, c, obj)
			return c.Patch(ctx, obj, patch, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			deleteFirst(ctx, c, obj)
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	h.reconcile(t)
	if n := len(h.hosts(t)); n != 10 {
		t.Fatalf("%d hosts after the first sync", n)
	}

	// a listed host deleted before its patch
	victim.Store(robotHost(fakehetzner.RobotWorker1))
	h.r.Options.Clock = shiftedClock(2 * time.Hour)
	h.reconcile(t)
	acct := h.account(t)
	if err := cond(acct.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced); err != nil || acct.Status.LastSyncError != "" {
		t.Errorf("sync with a host deleted meanwhile: %v, last error %q", err, acct.Status.LastSyncError)
	}
	if n := len(h.hosts(t)); n != 9 {
		t.Errorf("%d hosts, want 9", n)
	}

	// a host that is no longer listed, deleted before its patch
	victim.Store(robotHost(fakehetzner.RobotCI))
	h.robot.RemoveServer(fakehetzner.RobotCI)
	h.r.Options.Clock = shiftedClock(4 * time.Hour)
	h.reconcile(t)
	acct = h.account(t)
	if err := cond(acct.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced); err != nil || acct.Status.LastSyncError != "" {
		t.Errorf("sync with a missing host deleted meanwhile: %v, last error %q", err, acct.Status.LastSyncError)
	}
	if victim.Load().(string) != "" {
		t.Fatal("the missing host was not patched")
	}

	// the next sync creates the listed one again
	h.r.Options.Clock = shiftedClock(6 * time.Hour)
	h.reconcile(t)
	key := types.NamespacedName{Namespace: "inventory", Name: robotHost(fakehetzner.RobotWorker1)}
	if err := h.c.Get(context.Background(), key, &v1alpha1.MeshiHost{}); err != nil {
		t.Errorf("the deleted host was not created again: %v", err)
	}
}

// TestSyncErrorTruncated: the status keeps a bounded part of the errors
// of many failed host updates.
func TestSyncErrorTruncated(t *testing.T) {
	long := strings.Repeat("the API server refused the patch; ", 60)
	h := newSyncHarness(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if _, ok := obj.(*v1alpha1.MeshiHost); ok {
				return apierrors.NewForbidden(v1alpha1.GroupVersion.WithResource("meshihosts").GroupResource(), obj.GetName(), errors.New(long))
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	h.reconcile(t)
	acct := h.account(t)
	if err := cond(acct.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonHostUpdateFailed); err != nil {
		t.Fatal(err)
	}
	if n := len(acct.Status.LastSyncError); n == 0 || n > 4096 {
		t.Errorf("lastSyncError of %d bytes", n)
	}
	if !strings.HasPrefix(acct.Status.LastSyncError, "updating the hosts failed") {
		t.Errorf("lastSyncError %.100q", acct.Status.LastSyncError)
	}
}

// shiftedClock is the system's clock moved by d.
type shiftedClock time.Duration

func (c shiftedClock) Now() time.Time { return time.Now().Add(time.Duration(c)) }
