// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// informers are a cache with one MeshiMachine in it.
type informers struct {
	informertest.FakeInformers
	machine v1alpha1.MeshiMachine
}

func (i *informers) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	list.(*v1alpha1.MeshiMachineList).Items = []v1alpha1.MeshiMachine{i.machine}
	return nil
}

// TestMachineWakes changes one object, and nothing beside it. In the tests with an API
// server, and in a cluster, several change at a time, or the next look comes soon enough:
// there nobody sees that a watch is missing.
func TestMachineWakes(t *testing.T) {
	const ns, name = "clusters", "first-workers-x"
	meta := metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{clusterv1.ClusterNameLabel: "first"}}
	machineFor := func(group string) *clusterv1.Machine {
		return &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "its-machine"}, Spec: clusterv1.MachineSpec{
			InfrastructureRef: clusterv1.ContractVersionedObjectReference{APIGroup: group, Kind: "MeshiMachine", Name: name},
		}}
	}
	clusterCalled := func(name string) *clusterv1.Cluster {
		return &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	}
	hostOf := func(claimed, gaveBack string) *v1alpha1.MeshiHost {
		return &v1alpha1.MeshiHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-2345679"},
			Spec:       v1alpha1.MeshiHostSpec{ConsumerRef: &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: ns, Name: claimed}},
			Status:     v1alpha1.MeshiHostStatus{GiveBack: &v1alpha1.HostGiveBackStatus{Consumer: v1alpha1.HostConsumer{Namespace: ns, Name: gaveBack}}},
		}
	}
	scheme, err := newScheme()
	must(t, err)
	for _, tt := range []struct {
		name    string
		changed client.Object
		wakes   bool
	}{
		{"itself", &v1alpha1.MeshiMachine{ObjectMeta: meta}, true},
		{"its Machine", machineFor(v1alpha1.GroupVersion.Group), true},
		{"a Machine on servers of another provider", machineFor("infrastructure.example.com"), false},
		{"its Cluster", clusterCalled("first"), true},
		{"another Cluster", clusterCalled("second"), false},
		{"the host that it claimed", hostOf(name, "another-machine"), true},
		{"the host that it gave back", hostOf("another-machine", name), true},
		{"the host of another machine", hostOf("another-machine", "a-third-machine"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			objects := &informers{FakeInformers: informertest.FakeInformers{Scheme: scheme}, machine: v1alpha1.MeshiMachine{ObjectMeta: meta}}
			queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			defer queue.ShutDown()
			for _, src := range machineSources(ns, objects, objects) {
				must(t, src.Start(t.Context(), queue))
				if s, ok := src.(source.SyncingSource); ok {
					must(t, s.WaitForSync(t.Context()))
				}
			}
			inf, err := objects.FakeInformerFor(t.Context(), tt.changed)
			must(t, err)
			now := tt.changed.DeepCopyObject().(client.Object)
			now.SetResourceVersion("2")
			inf.Update(tt.changed, now)
			// (the informers call the handlers before they return)
			woken := false
			for queue.Len() > 0 {
				req, _ := queue.Get()
				woken = woken || req.Namespace == ns && req.Name == name
			}
			if woken != tt.wakes {
				t.Errorf("the change woke the MeshiMachine: %t, want %t", woken, tt.wakes)
			}
		})
	}
}
