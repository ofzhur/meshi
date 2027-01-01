// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// settle is how long meshi waits after a host changed before the machines look again: a
// sync changes many hosts at once.
const settle = time.Second

// clusterSources wake a MeshiCluster: its own changes and those of its Cluster.
func clusterSources(objects cache.Cache) []source.Source {
	return []source.Source{
		source.Kind(objects, &v1alpha1.MeshiCluster{}, &handler.TypedEnqueueRequestForObject[*v1alpha1.MeshiCluster]{}),
		source.Kind(objects, &clusterv1.Cluster{}, handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, c *clusterv1.Cluster) []reconcile.Request {
			return infrastructure(c.Namespace, c.Spec.InfrastructureRef, "MeshiCluster")
		})),
	}
}

// machineSources wake a MeshiMachine: its own changes, those of its Machine and its
// Cluster, those of its host, and those of every host while it looks for one.
func machineSources(ns string, objects cache.Cache, hosts cache.Informers) []source.Source {
	return []source.Source{
		source.Kind(objects, &v1alpha1.MeshiMachine{}, &handler.TypedEnqueueRequestForObject[*v1alpha1.MeshiMachine]{}),
		source.Kind(objects, &clusterv1.Machine{}, handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, m *clusterv1.Machine) []reconcile.Request {
			return infrastructure(m.Namespace, m.Spec.InfrastructureRef, "MeshiMachine")
		})),
		source.Kind(objects, &clusterv1.Cluster{}, handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, c *clusterv1.Cluster) []reconcile.Request {
			return machines(ctx, objects, func(mm *v1alpha1.MeshiMachine) bool {
				of := mm.Labels[clusterv1.ClusterNameLabel]
				return of == c.Name || of == "" // (not linked yet, and its Cluster may be paused)
			}, client.InNamespace(c.Namespace))
		})),
		hostChanges(ns, objects, hosts),
	}
}

// infrastructure is the object of meshi that an object of Cluster API names.
func infrastructure(ns string, ref clusterv1.ContractVersionedObjectReference, kind string) []reconcile.Request {
	if ref.APIGroup != v1alpha1.GroupVersion.Group || ref.Kind != kind {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: ref.Name}}}
}

// machines are the MeshiMachines of the listed namespaces for which want says so.
func machines(ctx context.Context, objects client.Reader, want func(*v1alpha1.MeshiMachine) bool, opts ...client.ListOption) []reconcile.Request {
	var all v1alpha1.MeshiMachineList
	if err := objects.List(ctx, &all, append(opts, client.UnsafeDisableDeepCopy)...); err != nil { // read only
		if ctx.Err() == nil {
			logf.FromContext(ctx).Error(err, "listing the MeshiMachines")
		}
		return nil
	}
	var out []reconcile.Request
	for i := range all.Items {
		if mm := &all.Items[i]; want(mm) {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(mm)})
		}
	}
	return out
}

// looksForHost says whether a machine waits for nothing but a host.
func looksForHost(mm *v1alpha1.MeshiMachine) bool {
	c := meta.FindStatusCondition(mm.Status.Conditions, v1alpha1.ConditionHostClaimed)
	return c != nil && c.Reason == v1alpha1.ReasonNoHost
}

// consumerOf is the MeshiMachine of a namespace that claimed a host, and the one that gave
// it back last.
func consumerOf(ns string, h *v1alpha1.MeshiHost) []reconcile.Request {
	var out []reconcile.Request
	add := func(of, name string) {
		if of == ns && name != "" {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: of, Name: name}})
		}
	}
	if of := consumerNamespace(h); of != "" {
		add(of, h.Spec.ConsumerRef.Name)
	}
	if st := h.Status.GiveBack; st != nil {
		add(st.Consumer.Namespace, st.Consumer.Name)
	}
	return out
}

// hostChanges wakes the machine of a host that changed, and the machines that look for a
// host when one changed in what they look at. The hosts are in the manager's cache, which
// outlives the controllers for clusters: so this source takes its handler away again when
// they stop.
func hostChanges(ns string, objects client.Reader, hosts cache.Informers) source.Source {
	return source.Func(func(ctx context.Context, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
		inf, err := hosts.GetInformer(ctx, &v1alpha1.MeshiHost{})
		if err != nil {
			return fmt.Errorf("watching the hosts: %w", err)
		}
		changed := make(chan struct{}, 1)
		tell := func() {
			select {
			case changed <- struct{}{}:
			default: // the machines look again anyway
			}
		}
		wake := func(o any) {
			if gone, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
				o = gone.Obj
			}
			if h, ok := o.(*v1alpha1.MeshiHost); ok {
				for _, req := range consumerOf(ns, h) {
					queue.Add(req)
				}
			}
		}
		on, err := inf.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc:    func(h any) { wake(h); tell() },
			DeleteFunc: func(h any) { wake(h); tell() },
			UpdateFunc: func(before, now any) {
				a, ok := before.(*v1alpha1.MeshiHost)
				b, ok2 := now.(*v1alpha1.MeshiHost)
				if ok && ok2 && a.ResourceVersion != b.ResourceVersion {
					wake(a)
					wake(b)
				}
				if !ok || !ok2 || changesChoice(a, b) {
					tell()
				}
			},
		})
		if err != nil {
			return fmt.Errorf("watching the hosts: %w", err)
		}
		go func() {
			defer func() { _ = inf.RemoveEventHandler(on) }()
			for {
				select {
				case <-ctx.Done():
					return
				case <-changed:
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(settle):
				}
				for _, req := range machines(ctx, objects, looksForHost) {
					queue.Add(req)
				}
			}
		}()
		return nil
	})
}

// changesChoice says whether a host changed in something that a machine's choice looks at.
// An inspection or a refresh that found nothing new does not count.
func changesChoice(before, now *v1alpha1.MeshiHost) bool {
	return before.Generation != now.Generation || before.Status.Phase != now.Status.Phase ||
		(before.DeletionTimestamp == nil) != (now.DeletionTimestamp == nil) ||
		v1alpha1.OperationActive(before) != v1alpha1.OperationActive(now) ||
		v1alpha1.WaitsInRescue(before) != v1alpha1.WaitsInRescue(now) ||
		before.Status.Addresses.IPv4 != now.Status.Addresses.IPv4 ||
		!equality.Semantic.DeepEqual(before.Labels, now.Labels) ||
		meta.IsStatusConditionTrue(before.Status.Conditions, v1alpha1.ConditionDisksFree) != meta.IsStatusConditionTrue(now.Status.Conditions, v1alpha1.ConditionDisksFree) ||
		!equality.Semantic.DeepEqual(before.Status.Disks, now.Status.Disks)
}
