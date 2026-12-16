// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

func fakeHost() *v1alpha1.MeshiHost {
	return &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: "robot-main-2345601"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345601"},
	}
}

func TestPatchStatus(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	patches, conflicts := 0, 1
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fakeHost()).WithStatusSubresource(&v1alpha1.MeshiHost{}).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				patches++
				if conflicts > 0 {
					conflicts--
					return apierrors.NewConflict(schema.GroupResource{Group: v1alpha1.GroupVersion.Group, Resource: "meshihosts"}, obj.GetName(), nil)
				}
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	p := patcher{c: c, reader: c}
	ctx := context.Background()

	var h v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(fakeHost()), &h); err != nil {
		t.Fatal(err)
	}
	calls := 0
	err := patchStatus(ctx, p, &h, func(h *v1alpha1.MeshiHost) {
		calls++
		h.Status.Phase = v1alpha1.HostAvailable
	})
	if err != nil {
		t.Fatalf("patchStatus: %v", err)
	}
	if patches != 2 || calls != 2 {
		t.Errorf("%d patches and %d mutations, want 2 each (one conflict)", patches, calls)
	}
	var stored v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(&h), &stored); err != nil || stored.Status.Phase != v1alpha1.HostAvailable {
		t.Errorf("stored phase %q, %v", stored.Status.Phase, err)
	}

	// nothing changed: nothing is sent
	patches = 0
	if err := patchStatus(ctx, p, &h, func(h *v1alpha1.MeshiHost) { h.Status.Phase = v1alpha1.HostAvailable }); err != nil || patches != 0 {
		t.Errorf("a patch without changes: %d sent, %v", patches, err)
	}

	// a write that keeps failing says what failed on what
	conflicts = 100
	err = patchStatus(ctx, p, &h, func(h *v1alpha1.MeshiHost) { h.Status.Phase = v1alpha1.HostMaintenance })
	if !apierrors.IsConflict(err) || !strings.Contains(err.Error(), "meshihost inventory/robot-main-2345601") {
		t.Errorf("error %v", err)
	}
}

// TestPatchStatusDeletedMeanwhile: a write that conflicts with a host
// deleted meanwhile fails NotFound and leaves the caller's copy as it
// was (the sync then still knows which server it was).
func TestPatchStatusDeletedMeanwhile(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fakeHost()).WithStatusSubresource(&v1alpha1.MeshiHost{}).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				// another writer came first, then the host was deleted
				if err := c.Delete(ctx, fakeHost()); err != nil {
					return err
				}
				return apierrors.NewConflict(schema.GroupResource{Group: v1alpha1.GroupVersion.Group, Resource: "meshihosts"}, obj.GetName(), nil)
			},
		}).Build()
	ctx := context.Background()
	var h v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(fakeHost()), &h); err != nil {
		t.Fatal(err)
	}
	err := patchStatus(ctx, patcher{c: c, reader: c}, &h, func(h *v1alpha1.MeshiHost) { h.Status.Phase = v1alpha1.HostMissing })
	if !apierrors.IsNotFound(err) {
		t.Errorf("error %v, want NotFound", err)
	}
	if h.Name != fakeHost().Name || h.Spec.ServerID != fakeHost().Spec.ServerID {
		t.Errorf("the caller's copy is now %q, server %q", h.Name, h.Spec.ServerID)
	}
}

// TestRequestOperationArchivedMeanwhile: a person archives the host
// after the sync read it; the locked write conflicts, and the fresh copy
// gets no request.
func TestRequestOperationArchivedMeanwhile(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fakeHost()).Build()
	ctx := context.Background()
	var read, stored v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(fakeHost()), &read); err != nil {
		t.Fatal(err)
	}
	read.DeepCopyInto(&stored)
	stored.Spec.Archive = &v1alpha1.HostArchive{ArchivedBy: "token:admin", ArchivedAt: metav1.Now()}
	if err := c.Update(ctx, &stored); err != nil {
		t.Fatal(err)
	}
	added, err := requestOperation(ctx, patcher{c: c, reader: c}, &read, operationRequest(v1alpha1.ActionInspect, time.Now()))
	if err != nil || added {
		t.Fatalf("requestOperation: added %v, %v", added, err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(fakeHost()), &stored); err != nil {
		t.Fatal(err)
	}
	if v, ok := stored.Annotations[v1alpha1.AnnotationOperation]; ok {
		t.Errorf("the archived host got a request: %s", v)
	}
	if read.Spec.Archive == nil {
		t.Error("the caller's copy is not the fresh one")
	}
}

// TestRequestOperationDuringCleanup: the sync asks for nothing while an
// operation of several steps cleans up after a cancel (no request of its
// own).
func TestRequestOperationDuringCleanup(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	h := fakeHost()
	h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a", Action: "acquire", State: v1alpha1.OperationRunning, Step: "disarm",
		Cleanup: &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupCancelled, Steps: []string{"disarm"}}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(h).WithStatusSubresource(&v1alpha1.MeshiHost{}).Build()
	ctx := context.Background()
	if err := c.Status().Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	var read v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), &read); err != nil {
		t.Fatal(err)
	}
	added, err := requestOperation(ctx, patcher{c: c, reader: c}, &read, operationRequest(v1alpha1.ActionRefresh, time.Now()))
	if err != nil || added {
		t.Fatalf("requestOperation: added %v, %v", added, err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(h), &read); err != nil {
		t.Fatal(err)
	}
	if v, ok := read.Annotations[v1alpha1.AnnotationOperation]; ok {
		t.Errorf("a host that cleans up got a request: %s", v)
	}
}

// TestRemoveOperation runs against the API server: a JSON patch's test
// operation is what keeps a newer request. The host's account is paused,
// so that the host controller leaves the requests be.
func TestRemoveOperation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	ctx := context.Background()
	s.account(t, ns, "robot-main", "hetzner-robot", "robot-main-credentials", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	at := time.Date(2026, 3, 14, 9, 26, 53, 0, time.UTC)
	older := v1alpha1.OperationRequest{ID: "old", Action: v1alpha1.ActionRefresh, RequestedAt: at}.String()
	newer := v1alpha1.OperationRequest{ID: "new", Action: v1alpha1.ActionRefresh, RequestedAt: at}.String()
	h := fakeHost()
	h.Namespace = ns
	h.Annotations = map[string]string{v1alpha1.AnnotationOperation: newer, "keep": "me"}
	if err := s.c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	if err := removeOperation(ctx, s.c, h, older); err != nil {
		t.Fatalf("removing a replaced request: %v", err)
	}
	got, _ := s.getHost(ns, h.Name)
	if got.Annotations[v1alpha1.AnnotationOperation] != newer {
		t.Errorf("the newer request was removed: %v", got.Annotations)
	}
	if err := removeOperation(ctx, s.c, got, newer); err != nil {
		t.Fatalf("removing the request: %v", err)
	}
	got, _ = s.getHost(ns, h.Name)
	if _, ok := got.Annotations[v1alpha1.AnnotationOperation]; ok || got.Annotations["keep"] != "me" {
		t.Errorf("annotations %v", got.Annotations)
	}
	// gone already, or the host is: no error
	if err := removeOperation(ctx, s.c, got, newer); err != nil {
		t.Errorf("removing a removed request: %v", err)
	}
	if err := s.c.Delete(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := removeOperation(ctx, s.c, got, newer); err != nil {
		t.Errorf("removing the request of a deleted host: %v", err)
	}
}
