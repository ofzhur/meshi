// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// ran makes a worker that runs on node-1.
func (b *bench) ran(t *testing.T, change func(*clusterv1.Machine, *v1alpha1.MeshiMachine)) (*clusterv1.Machine, *v1alpha1.MeshiMachine) {
	t.Helper()
	b.add(t, freeServer(t, "node-1", "2345678"))
	m, mm := b.worker(t, "first-workers-1", change)
	b.until(t, b.runs(t, mm))
	return m, mm
}

// untouched fails where anybody ordered something for node-1, which runs for a machine.
func (b *bench) untouched(t *testing.T, mm *v1alpha1.MeshiMachine) {
	t.Helper()
	h := b.host(t, "node-1")
	if orders := b.side.ordered(); len(orders) > 0 || h.Spec.GiveBack != nil {
		t.Errorf("the server of a cluster is given back: %+v", orders)
	}
	if asked := b.side.asked(); len(asked) != 1 || h.Status.LastOperation.ID != asked[0] || h.Annotations[v1alpha1.AnnotationOperation] != "" {
		t.Errorf("something was asked of the server of a cluster: %q, %+v", asked, h.Status.LastOperation)
	}
	if c := h.Spec.ConsumerRef; c == nil || c.Name != mm.Name || c.Namespace != mm.Namespace {
		t.Errorf("the server of a cluster is not claimed any more: %+v", c)
	}
}

// orders is how a person gives a claimed host back with kubectl.
func (b *bench) orders(t *testing.T, name string) {
	t.Helper()
	change(t, b.apiServer, b.host(t, name), func(h *v1alpha1.MeshiHost) {
		h.Spec.GiveBack = &v1alpha1.HostGiveBack{Disks: v1alpha1.GiveBackErase, By: "anna", Provisioned: true}
	})
}

// owned gives a Machine its ownerReferences.
func (b *bench) owned(t *testing.T, m *clusterv1.Machine, refs ...metav1.OwnerReference) {
	t.Helper()
	change(t, b.apiServer, m, func(m *clusterv1.Machine) { m.OwnerReferences = refs })
}

// isCluster is the reference to the Cluster as it is now.
func (b *bench) isCluster() metav1.OwnerReference {
	ref := before(clusterKind, b.first.Name)
	ref.UID = b.first.UID
	return ref
}

// clusterGoes has the Cluster be deleted: it stays until everything of it is gone.
func (b *bench) clusterGoes(t *testing.T) {
	t.Helper()
	change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Finalizers = []string{clusterv1.ClusterFinalizer} })
	must(t, b.admin.Delete(t.Context(), b.first))
}

// ofWorkers makes Machines those of the MachineSet first-workers, which the
// MachineDeployment first owns, and the Cluster owns that.
func (b *bench) ofWorkers(t *testing.T, machines ...*clusterv1.Machine) {
	t.Helper()
	set := b.owns(t, machineSet, b.listed, "first-workers", b.owns(t, machineDeployment, b.listed, "first", b.isCluster()))
	for _, m := range machines {
		b.owned(t, m, set)
	}
}

// nextSecond waits for it: what is being deleted, or was made, has whole seconds.
func nextSecond() { time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second))) }

// spaceGoes has somebody delete the namespace of the clusters, in a second of its own: what
// is being deleted already was so before, and what goes now goes later.
func (b *bench) spaceGoes(t *testing.T) {
	t.Helper()
	nextSecond()
	must(t, b.admin.Delete(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: b.listed}}))
	nextSecond()
}

// spaceForced has somebody force that namespace away, as kubectl replace --raw
// /api/v1/namespaces/<name>/finalize does. What is in it stays, and nobody can write to it.
func (b *bench) spaceForced(t *testing.T, mm *v1alpha1.MeshiMachine) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: b.listed}}
	b.now(t, ns)
	ns.Spec.Finalizers = nil
	must(t, b.admin.SubResource("finalize").Update(t.Context(), ns))
	eventually(t, func() string {
		err := b.admin.Patch(t.Context(), mm.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`)), client.DryRunAll)
		if !ofNamespace(err) {
			return fmt.Sprintf("writing to an object in it: %v", err)
		}
		return ""
	})
}

// spaceAgain makes a namespace of that name.
func (b *bench) spaceAgain(t *testing.T) {
	t.Helper()
	must(t, b.admin.Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: b.listed}}))
}

// emptied deletes what is in that namespace, as Kubernetes does then and nothing here, and
// Cluster API comes as far with each Machine as it does.
func (b *bench) emptied(t *testing.T) {
	t.Helper()
	in := client.InNamespace(b.listed)
	var clusters clusterv1.ClusterList
	must(t, b.admin.List(t.Context(), &clusters, in))
	for i := range clusters.Items { // (it goes last)
		change(t, b.apiServer, &clusters.Items[i], func(c *clusterv1.Cluster) { c.Finalizers = []string{clusterv1.ClusterFinalizer} })
	}
	all := []client.Object{&v1alpha1.MeshiMachine{}, &v1alpha1.MeshiCluster{}, &clusterv1.Machine{}, &clusterv1.Cluster{}}
	for _, kind := range owners {
		o := &metav1.PartialObjectMetadata{}
		o.SetGroupVersionKind(kind)
		all = append(all, o)
	}
	for _, o := range all {
		must(t, b.admin.DeleteAllOf(t.Context(), o, in))
	}
	var machines clusterv1.MachineList
	must(t, b.admin.List(t.Context(), &machines, in))
	for i := range machines.Items {
		b.drained(t, &machines.Items[i], clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason)
	}
}

// ofControlPlane makes a Machine one of the control plane first-control-plane.
func (b *bench) ofControlPlane(t *testing.T, m *clusterv1.Machine) {
	t.Helper()
	change(t, b.apiServer, m, func(m *clusterv1.Machine) { m.Labels[clusterv1.MachineControlPlaneLabel] = "" })
	b.hasControlPlane(t)
}

// hasControlPlane names the control plane first-control-plane in the Cluster.
func (b *bench) hasControlPlane(t *testing.T) {
	t.Helper()
	change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) {
		c.Spec.ControlPlaneRef = clusterv1.ContractVersionedObjectReference{APIGroup: controlPlane.Group, Kind: controlPlane.Kind, Name: "first-control-plane"}
	})
}

var clusterKind = clusterv1.GroupVersion.WithKind("Cluster")

// TestNothingIsOrdered is every way in which a machine or what is around it goes, but for
// the one: its Machine, found by its UID, is being deleted, and Cluster API waits for
// nothing but the infrastructure. In none of them anything is done to the server, and the
// machine says what a person can do.
func TestNothingIsOrdered(t *testing.T) {
	_, profiles := storage(t)
	yes := true
	deletes := func(t *testing.T, b *bench, mm *v1alpha1.MeshiMachine) { must(t, b.admin.Delete(t.Context(), mm)) }
	for name, tc := range map[string]struct {
		happens func(*testing.T, *bench, *clusterv1.Machine, *v1alpha1.MeshiMachine)
		// reason and words are what Ready says then; nothing new where there is no reason.
		reason string
		words  []string
		// person has a person order it then, and the machine goes.
		person bool
	}{
		"the Cluster is paused": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
			b.goes(t, m, mm)
		}},
		"the MeshiMachine is paused": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Annotations[clusterv1.PausedAnnotation] = "" })
			b.goes(t, m, mm)
		}},
		"clusterctl moved it": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Annotations[annotationDeleteForMove] = "" })
			b.goes(t, m, mm)
		}},
		"somebody deletes the MeshiMachine alone": {happens: func(t *testing.T, b *bench, _ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) { deletes(t, b, mm) },
			reason: v1alpha1.ReasonMachineNotDeleted, words: []string{"delete the Machine instead", "will not be drained any more: drain it by hand first"}},
		"the Machine is drained": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.goes(t, m, mm)
			b.drained(t, m, clusterv1.MachineDeletingDrainingNodeReason)
		}, reason: v1alpha1.ReasonMachineNotDeleted, words: []string{"does not wait for the infrastructure yet"}},
		"the Machine's condition is that of an earlier deletion": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.drained(t, m, clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason)
			deletes(t, b, mm)
		}, reason: v1alpha1.ReasonMachineNotDeleted, words: []string{"delete the Machine instead"}},
		"the Machine is gone": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.torn(t, m)
			deletes(t, b, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"its Machine is gone", "nothing was stopped or erased on the host node-1", `patch meshihost node-1 --type merge -p '{"spec":{"giveBack":{"disks":"Erase"`}, person: true},
		"another Machine has its name": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.torn(t, m)
			next := m.DeepCopy()
			next.ObjectMeta = metav1.ObjectMeta{Namespace: m.Namespace, Name: m.Name, Labels: m.Labels, Finalizers: []string{clusterv1.MachineFinalizer}}
			must(t, b.admin.Create(t.Context(), next))
			b.goes(t, next, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"its Machine is gone, or another one has its name"}, person: true},
		"the Cluster is gone": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.torn(t, b.first)
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"its Cluster is gone"}, person: true},
		"after a restore Kubernetes deletes the Machine, as its MachineSet has another UID": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.owns(t, machineSet, b.listed, "first-workers")
			b.owned(t, m, before(machineSet, "first-workers"))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"what owned it is gone, or another one has its name by now (MachineSet first-workers)", "nothing was stopped or erased on the host node-1", `"giveBack":{"disks":"Erase"`}, person: true},
		"after a restore Kubernetes deletes the Machine, as its control plane is not there": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.owned(t, m, before(controlPlane, "first-control-plane"))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"(TalosControlPlane first-control-plane)"}, person: true},
		"after a restore Kubernetes deletes the Machine, as its Cluster has another UID": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.owned(t, m, before(clusterKind, "first"))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"(Cluster first)"}, person: true},
		"what owns the Machine is of a kind that is not there": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.owned(t, m, before(schema.GroupVersionKind{Group: "controlplane.example.com", Version: "v1", Kind: "OtherControlPlane"}, "first"))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"(OtherControlPlane first)"}, person: true},
		// From here on a person gave the Machine the UID that its owner has now. That one is
		// being deleted too, and has its Machines deleted.
		"after a restore Kubernetes deletes the MachineSet, as its MachineDeployment has another UID": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.owns(t, machineDeployment, b.listed, "first")
			b.owned(t, m, b.goesToo(t, machineSet, b.listed, "first-workers", before(machineDeployment, "first")))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"its Machine is being deleted, and so is the MachineSet first-workers, but what owned it is gone, or another one has its name by now (MachineDeployment first)", "nothing was stopped or erased on the host node-1"}, person: true},
		"after a restore Kubernetes deletes the MachineDeployment, as its Cluster has another UID": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.owned(t, m, b.goesToo(t, machineSet, b.listed, "first-workers", b.goesToo(t, machineDeployment, b.listed, "first", before(clusterKind, "first"))))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"and so is the MachineSet first-workers, and so is the MachineDeployment first, but what owned it is gone", "(Cluster first)"}, person: true},
		"one of the Machine's owners is there, and the one that has it deleted is nobody's": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.owned(t, m, b.isCluster(), b.goesToo(t, machineSet, b.listed, "first-workers", before(machineDeployment, "first")))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"(MachineDeployment first)"}, person: true},
		"the owners own each other, and go": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			set := b.owns(t, machineSet, b.listed, "first-workers")
			b.goesToo(t, machineDeployment, b.listed, "first", set)
			o := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: b.listed, Name: "first"}}
			o.SetGroupVersionKind(machineDeployment)
			b.now(t, o)
			above := before(machineDeployment, "first")
			above.UID = o.UID
			o = &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: b.listed, Name: "first-workers"}}
			o.SetGroupVersionKind(machineSet)
			b.now(t, o)
			patch := client.MergeFrom(o.DeepCopy())
			o.OwnerReferences = []metav1.OwnerReference{above}
			must(t, b.admin.Patch(t.Context(), o, patch))
			must(t, b.admin.Delete(t.Context(), o))
			b.owned(t, m, set)
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"(MachineSet first-workers)"}, person: true},
		"somebody makes what owned the Machine again, which is being deleted already": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.goes(t, m, mm)
			time.Sleep(time.Until(m.DeletionTimestamp.Add(2 * time.Second))) // (they count in seconds)
			b.owned(t, m, b.owns(t, machineSet, b.listed, "first-workers"))
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"(MachineSet first-workers)"}, person: true},
		"after a restore Kubernetes deletes the control plane, as its Cluster has another UID": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.ofControlPlane(t, m)
			b.owned(t, m, b.goesToo(t, controlPlane, b.listed, "first-control-plane", before(clusterKind, "first")))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"and so is the TalosControlPlane first-control-plane, but what owned it is gone", "(Cluster first)"}, person: true},
		"Cluster API gave that control plane the UID of the Cluster since": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.ofControlPlane(t, m)
			b.owned(t, m, b.goesToo(t, controlPlane, b.listed, "first-control-plane", b.isCluster()))
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"its Machine is being deleted, and so is the TalosControlPlane first-control-plane, but not the Cluster first", "nothing was stopped or erased on the host node-1"}, person: true},
		"that control plane has Machines deleted that it does not own": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.ofControlPlane(t, m)
			b.goesToo(t, controlPlane, b.listed, "first-control-plane", b.isCluster())
			b.goes(t, m, mm)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"but not the Cluster first"}, person: true},
		"the namespace is deleted, and everything in it with it": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			b.ofWorkers(t, m)
			b.spaceGoes(t)
			b.emptied(t)
		}, reason: v1alpha1.ReasonNamespaceDeleted, words: []string{"is being deleted, and nobody had deleted the Cluster first or this machine before", "nothing was stopped or erased on the host node-1",
			`patch meshihost node-1 --type merge -p '{"spec":{"giveBack":{"disks":"Erase"`}, person: true},
		"the namespace is deleted, and Kubernetes came to the MeshiMachine first": {happens: func(t *testing.T, b *bench, _ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.spaceGoes(t)
			deletes(t, b, mm)
		}, reason: v1alpha1.ReasonNamespaceDeleted, words: []string{"nothing was stopped or erased on the host node-1"}, person: true},
		"the namespace is deleted, and something keeps Cluster API from waiting for the infrastructure": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			b.ofWorkers(t, m)
			b.spaceGoes(t)
			b.emptied(t)
			b.drained(t, m, clusterv1.MachineDeletingWaitingForPreDrainHookReason)
		}, reason: v1alpha1.ReasonNamespaceDeleted, words: []string{"nothing was stopped or erased on the host node-1"}, person: true},
		"the Cluster and its namespace are deleted in the same second": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			b.ofWorkers(t, m)
			b.clusterGoes(t)
			b.now(t, b.first)
			b.spaceGoes(t)
			b.sees = func(o client.Object) error {
				if ns, ok := o.(*corev1.Namespace); ok {
					ns.DeletionTimestamp = b.first.DeletionTimestamp
				}
				return nil
			}
			b.emptied(t)
		}, reason: v1alpha1.ReasonNamespaceDeleted, words: []string{"nothing was stopped or erased on the host node-1"}, person: true},
		"the control plane went without its Cluster, and somebody deletes the namespace then": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.ofControlPlane(t, m)
			b.owned(t, m, b.goesToo(t, controlPlane, b.listed, "first-control-plane", b.isCluster()))
			b.goes(t, m, mm)
			b.spaceGoes(t)
			b.emptied(t)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"and so is the TalosControlPlane first-control-plane, but the Cluster first only since its namespace is", "nothing was stopped or erased on the host node-1"}, person: true},
		"the MachineDeployment and then the namespace are deleted, and meshi may not read a MachineSet": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			b.ofWorkers(t, m)
			b.ownerGoes(t, machineDeployment, b.listed, "first")
			b.spaceGoes(t)
			b.sees = func(o client.Object) error {
				if o.GetObjectKind().GroupVersionKind() == machineSet {
					return apierrors.NewForbidden(schema.GroupResource{Group: machineSet.Group, Resource: "machinesets"}, o.GetName(), errors.New("no right"))
				}
				return nil
			}
			b.emptied(t)
		}, reason: v1alpha1.ReasonNamespaceDeleted, words: []string{"as far as meshi can tell: it may not read what owns the machine (MachineSet first-workers)", "nothing was stopped or erased on the host node-1"}, person: true},
		"the Cluster is paused, its namespace is deleted, and then somebody ends the pause": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			b.ofWorkers(t, m)
			change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
			b.spaceGoes(t)
			b.emptied(t)
			b.look(t)
			change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = nil })
		}, reason: v1alpha1.ReasonNamespaceDeleted, words: []string{"nothing was stopped or erased on the host node-1"}, person: true},
		"the MeshiCluster is deleted": {happens: func(t *testing.T, b *bench, _ *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			must(t, b.admin.Delete(t.Context(), &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: b.listed, Name: "first"}}))
		}},
		"the namespace is emptied, and no Cluster API is there": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			// Kubernetes deletes the objects in no order, and Cluster API may go with them
			must(t, b.admin.DeleteAllOf(t.Context(), &v1alpha1.MeshiMachine{}, client.InNamespace(b.listed)))
			must(t, b.admin.DeleteAllOf(t.Context(), &v1alpha1.MeshiCluster{}, client.InNamespace(b.listed)))
			must(t, b.admin.DeleteAllOf(t.Context(), &clusterv1.Machine{}, client.InNamespace(b.listed)))
			must(t, b.admin.DeleteAllOf(t.Context(), &clusterv1.Cluster{}, client.InNamespace(b.listed)))
			b.torn(t, m)
		}, reason: v1alpha1.ReasonMachineGone, words: []string{"its Machine is gone"}, person: true},
		"everything of the cluster is torn away": {happens: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.torn(t, mm)
			b.torn(t, m)
			b.torn(t, b.first)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			writes := len(b.writes)
			tc.happens(t, b, m, mm)
			b.calm(t, func() string { return "" })
			b.untouched(t, mm)
			if tc.reason == "" {
				for _, what := range b.writes[writes:] {
					if what != "patch MeshiMachine/status" { // (the condition Paused)
						t.Errorf("meshi wrote %q", b.writes[writes:])
					}
				}
				return
			}
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, tc.reason, tc.words...))
			b.untouched(t, mm)
			if !tc.person {
				return
			}
			b.orders(t, "node-1")
			b.until(t, b.gone(t, mm))
			b.until(t, b.given(t, "node-1"))
			if orders := b.side.ordered(); len(orders) != 1 || orders[0].By != "anna" {
				t.Errorf("the orders are %+v", orders)
			}
		})
	}
}

// TestNamespaceGoes: with a namespace Kubernetes deletes everything in it. What somebody had
// deleted before that goes back, and no other server of the namespace does.
func TestNamespaceGoes(t *testing.T) {
	_, profiles := storage(t)
	for name, tc := range map[string]struct {
		// deletes links the two Machines to what owns them, and deletes something of the
		// first one, or that.
		deletes func(t *testing.T, b *bench, m, other *clusterv1.Machine)
		// cluster is that of the other Machine.
		cluster string
	}{
		"the Cluster goes before it": {cluster: "second", deletes: func(t *testing.T, b *bench, m, _ *clusterv1.Machine) {
			b.ofWorkers(t, m)
			b.clusterGoes(t)
		}},
		"the Cluster goes before it, and nothing says what owns the Machine": {cluster: "second", deletes: func(t *testing.T, b *bench, _, _ *clusterv1.Machine) {
			b.clusterGoes(t)
		}},
		"a MachineDeployment goes before it": {cluster: "first", deletes: func(t *testing.T, b *bench, m, other *clusterv1.Machine) {
			b.ofWorkers(t, m)
			b.owned(t, other, b.isCluster())
			b.ownerGoes(t, machineDeployment, b.listed, "first")
		}},
		"one of two workers goes before it": {cluster: "first", deletes: func(t *testing.T, b *bench, m, other *clusterv1.Machine) {
			b.ofWorkers(t, m, other)
			must(t, b.admin.Delete(t.Context(), m))
		}},
		"one of two machines of the control plane goes before it": {cluster: "first", deletes: func(t *testing.T, b *bench, m, other *clusterv1.Machine) {
			ref := b.owns(t, controlPlane, b.listed, "first-control-plane", b.isCluster())
			for _, m := range []*clusterv1.Machine{m, other} {
				b.ofControlPlane(t, m)
				b.owned(t, m, ref)
			}
			must(t, b.admin.Delete(t.Context(), m))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			if tc.cluster != b.first.Name {
				b.ready(t, tc.cluster)
			}
			b.add(t, another(t, "node-2", "2345679", "192.0.2.18"))
			other, stays := b.worker(t, "other-1", func(m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) { m.Spec.ClusterName = tc.cluster })
			b.until(t, b.runs(t, stays))
			tc.deletes(t, b, m, other)
			b.spaceGoes(t)
			b.emptied(t)
			b.until(t, b.gone(t, mm))
			b.until(t, b.given(t, "node-1"))
			b.calm(t, b.saysNow(t, stays, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNamespaceDeleted, "nothing was stopped or erased on the host node-2"))
			if orders := b.side.ordered(); len(orders) != 1 || orders[0].By != requester(mm) || b.host(t, "node-2").Spec.GiveBack != nil {
				t.Errorf("the orders are %+v", orders)
			}
		})
	}
	t.Run("a give-back is under way, and a machine has no host", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.add(t, another(t, "node-2", "2345679", "192.0.2.18"))
		_, stays := b.worker(t, "other-1", nil)
		b.until(t, b.runs(t, stays))
		_, without := b.worker(t, "other-2", nil)
		b.until(t, b.saysNow(t, without, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoHost))
		b.side.stuck = true
		b.goes(t, m, mm)
		giving := b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack)
		b.until(t, giving)
		b.spaceGoes(t)
		b.emptied(t)
		b.until(t, b.gone(t, without))
		b.calm(t, giving)
		b.side.stuck = false
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
		b.calm(t, b.saysNow(t, stays, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNamespaceDeleted, "nothing was stopped or erased on the host node-2"))
		if orders := b.side.ordered(); len(orders) != 1 {
			t.Errorf("the orders are %+v", orders)
		}
	})
}

// TestNamespaceForcedAway: somebody forces a namespace away that waits for its machines. What
// is in it stays, and is there again in the next one of that name. What was deleted with the
// one before is no order there either.
func TestNamespaceForcedAway(t *testing.T) {
	_, profiles := storage(t)
	all := func(t *testing.T, b *bench, _ *clusterv1.Machine, _ *v1alpha1.MeshiMachine) { b.emptied(t) }
	for name, tc := range map[string]struct {
		// goes deletes something in the namespace after that was deleted, and next does so, or
		// something else, once it is there again.
		goes, next func(*testing.T, *bench, *clusterv1.Machine, *v1alpha1.MeshiMachine)
		// back says that the server goes back.
		back bool
	}{
		"and it is made again": {goes: all},
		"and it is made again in the second in which the Cluster was deleted": {goes: all, next: func(t *testing.T, b *bench, _ *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			b.now(t, b.first)
			b.sees = func(o client.Object) error {
				if ns, ok := o.(*corev1.Namespace); ok {
					ns.CreationTimestamp = *b.first.DeletionTimestamp
				}
				return nil
			}
		}},
		"and it is made again, and deleted again": {goes: all, next: func(t *testing.T, b *bench, _ *clusterv1.Machine, _ *v1alpha1.MeshiMachine) { b.spaceGoes(t) }},
		"after the Cluster was deleted, and Cluster API deletes the Machine in the next one": {
			goes: func(t *testing.T, b *bench, _ *clusterv1.Machine, _ *v1alpha1.MeshiMachine) { b.clusterGoes(t) },
			next: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
				nextSecond()
				b.goes(t, m, mm)
			}},
		"before anything in it was deleted, and somebody deletes the Cluster in the next one": {
			goes: func(*testing.T, *bench, *clusterv1.Machine, *v1alpha1.MeshiMachine) {},
			next: func(t *testing.T, b *bench, _ *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
				nextSecond()
				b.emptied(t)
			}, back: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			b.ofWorkers(t, m)
			b.spaceGoes(t)
			tc.goes(t, b, m, mm)
			b.look(t)
			b.spaceForced(t, mm)
			b.untouched(t, mm)
			b.spaceAgain(t)
			if tc.next != nil {
				tc.next(t, b, m, mm)
			}
			if tc.back {
				b.until(t, b.gone(t, mm))
				b.until(t, b.given(t, "node-1"))
				return
			}
			b.calm(t, func() string { return "" })
			b.untouched(t, mm)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNamespaceDeleted, "the Cluster first or this machine was deleted before the namespace "+b.listed+" was made", "nothing was stopped or erased on the host node-1"))
			b.orders(t, "node-1")
			b.until(t, b.gone(t, mm))
			b.until(t, b.given(t, "node-1"))
			if orders := b.side.ordered(); len(orders) != 1 || orders[0].By != "anna" {
				t.Errorf("the orders are %+v", orders)
			}
		})
	}
	t.Run("and a person orders the server back meanwhile", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		_, mm := b.ran(t, nil)
		b.spaceGoes(t)
		b.emptied(t)
		b.look(t)
		b.spaceForced(t, mm)
		looks := func() error {
			_, err := b.r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(mm)})
			return err
		}
		missing := fmt.Sprintf("namespaces %q not found", b.listed)
		if err := looks(); err == nil || !strings.Contains(err.Error(), "reading the namespace "+b.listed+": "+missing) {
			t.Errorf("without the namespace: %v", err)
		}
		b.orders(t, "node-1")
		for range 20 {
			must(t, b.side.serve(t.Context()))
		}
		if what := b.given(t, "node-1")(); what != "" {
			t.Fatal(what)
		}
		if err := looks(); err == nil || !strings.Contains(err.Error(), "removing the finalizer of the MeshiMachine: "+missing) {
			t.Errorf("the finalizer cannot be removed without the namespace: %v", err)
		}
		b.spaceAgain(t)
		b.until(t, b.gone(t, mm))
	})
}

// TestNamespaceThatCannotBeRead: where meshi may not read the namespace, or cannot now, it
// orders nothing. It names the right, and goes on once it has that.
func TestNamespaceThatCannotBeRead(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	m, mm := b.ran(t, nil)
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: b.listed, Name: b.user + "-meshi-clusters-" + b.listed}}
	must(t, b.admin.Get(t.Context(), client.ObjectKeyFromObject(role), role))
	given := role.DeepCopy().Rules
	// has changes the Role, and waits until the API server goes by it.
	has := func(rules []rbacv1.PolicyRule, may bool) {
		t.Helper()
		change(t, b.apiServer, role, func(r *rbacv1.Role) { r.Rules = rules })
		eventually(t, func() string {
			if err := b.meshi.Get(t.Context(), client.ObjectKey{Name: b.listed}, &corev1.Namespace{}); apierrors.IsForbidden(err) == may {
				return fmt.Sprintf("reading the namespace: %v", err)
			}
			return ""
		})
	}
	without := role.DeepCopy().Rules
	for i := range without {
		without[i].Resources = slices.DeleteFunc(without[i].Resources, func(what string) bool { return what == "namespaces" })
	}
	has(without, false)
	b.goes(t, m, mm)
	b.look(t)
	b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonMachineGone, "meshi may not read the namespace "+b.listed+" (the right get on namespaces)", "nothing was stopped or erased on the host node-1"))
	b.untouched(t, mm)

	has(given, true)
	b.sees = func(o client.Object) error {
		if _, ok := o.(*corev1.Namespace); ok {
			return errors.New("no answer")
		}
		return nil
	}
	if _, err := b.r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(mm)}); err == nil || !strings.Contains(err.Error(), "reading the namespace "+b.listed) {
		t.Errorf("without an answer about the namespace: %v", err)
	}
	b.untouched(t, mm)
	b.sees = nil
	b.until(t, b.gone(t, mm))
	b.until(t, b.given(t, "node-1"))
}

// TestOwnersThatCannotBeRead: where meshi may not read one of the owners, or cannot now, it
// does not take that for a yes.
func TestOwnersThatCannotBeRead(t *testing.T) {
	now := metav1.NewTime(lookedAt)
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: clusterSpace, Name: "first", UID: "now"}}
	cluster.Spec.ControlPlaneRef = clusterv1.ContractVersionedObjectReference{APIGroup: controlPlane.Group, Kind: controlPlane.Kind, Name: "first-control-plane"}
	forbidden := apierrors.NewForbidden(schema.GroupResource{}, "", errors.New("no role gives it"))
	for name, tc := range map[string]struct {
		owner        metav1.OwnerReference
		controlPlane bool
		gone         bool // the kind of the control plane
		err          error
		want         string // what it says; "" for an error
	}{
		"the Machine's":                         {owner: before(machineDeployment, "first"), err: forbidden, want: "its Machine is being deleted, and meshi may not read what owns it (MachineDeployment first)"},
		"a MachineSet's":                        {owner: before(machineSet, "first-workers"), err: forbidden, want: "and so is the MachineSet first-workers, and meshi may not read what owns it (MachineDeployment first)"},
		"the control plane":                     {controlPlane: true, err: forbidden, want: "meshi may not read its control plane (TalosControlPlane first-control-plane)"},
		"the Machine's, and nobody answers":     {owner: before(machineDeployment, "first"), err: errors.New("no answer")},
		"a MachineSet's, and nobody answers":    {owner: before(machineSet, "first-workers"), err: errors.New("no answer")},
		"the control plane, and nobody answers": {controlPlane: true, err: errors.New("no answer")},
		"the control plane, whose kind is gone": {controlPlane: true, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := interceptor.NewClient(fake.NewClientBuilder().Build(), interceptor.Funcs{
				Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, o client.Object, _ ...client.GetOption) error {
					if o.GetObjectKind().GroupVersionKind() != machineSet {
						return tc.err
					}
					o.SetUID(tc.owner.UID)
					o.SetDeletionTimestamp(&now)
					o.SetOwnerReferences([]metav1.OwnerReference{before(machineDeployment, "first")})
					return nil
				},
			})
			m, _ := machineOf("first-1", tc.controlPlane)
			if m.DeletionTimestamp = &now; tc.owner.Name != "" {
				m.OwnerReferences = []metav1.OwnerReference{tc.owner}
			}
			r := &machineReconciler{live: c,
				group: func(context.Context, string) (*metav1.APIGroup, error) {
					return &metav1.APIGroup{Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: controlPlane.GroupVersion().String(), Version: controlPlane.Version}}}, nil
				},
				serves: func(context.Context, string) (*metav1.APIResourceList, error) {
					if tc.gone {
						return &metav1.APIResourceList{}, nil
					}
					return &metav1.APIResourceList{APIResources: []metav1.APIResource{{Kind: controlPlane.Kind}}}, nil
				},
			}
			why, err := r.orphaned(t.Context(), m, cluster, nil)
			if (err != nil) != (tc.want == "") || !strings.Contains(why, tc.want) || tc.want == "" && why != "" {
				t.Errorf("it says %q and %v, want %q", why, err, tc.want)
			}
		})
	}
}

// TestDeletion: what the one permitted way orders, and when the machine goes.
func TestDeletion(t *testing.T) {
	_, profiles := storage(t)
	yes := true
	t.Run("once Cluster API has come so far", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		must(t, b.admin.Delete(t.Context(), mm)) // (alone, by mistake)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonMachineNotDeleted))
		must(t, b.admin.Delete(t.Context(), m))
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonMachineNotDeleted))
		b.untouched(t, mm)
		b.drained(t, m, clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason)
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
	})
	for name, owned := range map[string]func(*testing.T, *bench, *clusterv1.Machine){
		"a MachineSet has it deleted": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.owned(t, m, b.owns(t, machineSet, b.listed, "first-workers", before(machineDeployment, "gone")))
		},
		"its control plane has it deleted": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.ofControlPlane(t, m)
			b.owned(t, m, b.owns(t, controlPlane, b.listed, "first-control-plane", b.isCluster()))
		},
		"a person deletes one of the Cluster's": func(t *testing.T, b *bench, m *clusterv1.Machine) { b.owned(t, m, b.isCluster()) },
		"one of its owners is there": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.owned(t, m, before(machineSet, "gone"), b.owns(t, machineSet, b.listed, "first-workers"))
		},
		"a MachineDeployment has an old MachineSet deleted": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.owned(t, m, b.goesToo(t, machineSet, b.listed, "first-workers", b.owns(t, machineDeployment, b.listed, "first", b.isCluster())))
		},
		"a person deletes the MachineDeployment": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.owned(t, m, b.goesToo(t, machineSet, b.listed, "first-workers", b.goesToo(t, machineDeployment, b.listed, "first", b.isCluster())))
		},
		"a person deletes a MachineSet of nobody's": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.owned(t, m, b.goesToo(t, machineSet, b.listed, "first-workers"))
		},
		"a person deletes a worker, while the control plane goes alone": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.hasControlPlane(t)
			b.goesToo(t, controlPlane, b.listed, "first-control-plane", b.isCluster())
			b.owned(t, m, b.owns(t, machineSet, b.listed, "first-workers"))
		},
		"a person deletes the Cluster, and its control plane goes": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.ofControlPlane(t, m)
			b.owned(t, m, b.goesToo(t, controlPlane, b.listed, "first-control-plane", b.isCluster()))
			b.clusterGoes(t)
		},
		"a person deletes the Cluster, and its workers go": func(t *testing.T, b *bench, m *clusterv1.Machine) {
			b.owned(t, m, b.goesToo(t, machineSet, b.listed, "first-workers", b.goesToo(t, machineDeployment, b.listed, "first", b.isCluster())))
			b.clusterGoes(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			owned(t, b, m)
			b.goes(t, m, mm)
			b.until(t, b.gone(t, mm))
			b.until(t, b.given(t, "node-1"))
			if orders := b.side.ordered(); len(orders) != 1 || orders[0].By != requester(mm) {
				t.Errorf("the orders are %+v", orders)
			}
		})
	}
	t.Run("paused, and the cache does not show that yet", func(t *testing.T) {
		t.Parallel()
		for name, pauses := range map[string]func(*testing.T, *bench, *v1alpha1.MeshiMachine){
			"the Cluster": func(t *testing.T, b *bench, _ *v1alpha1.MeshiMachine) {
				change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
			},
			"the MeshiMachine": func(t *testing.T, b *bench, mm *v1alpha1.MeshiMachine) {
				change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Annotations[clusterv1.PausedAnnotation] = "" })
			},
			"clusterctl moved it": func(t *testing.T, b *bench, mm *v1alpha1.MeshiMachine) {
				change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Annotations[annotationDeleteForMove] = "" })
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				b := newBench(t, profiles)
				m, mm := b.ran(t, nil)
				b.goes(t, m, mm)
				before, err := b.snapshot(t.Context())
				must(t, err)
				pauses(t, b, mm)
				b.cached, b.stale = before, 2
				writes := len(b.writes)
				b.look(t)
				if len(b.writes) != writes {
					t.Errorf("meshi wrote %q", b.writes[writes:])
				}
				b.calm(t, func() string { return "" })
				b.untouched(t, mm)
			})
		}
	})
	t.Run("what becomes of the disks is asked for past the cache", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.goes(t, m, mm)
		before, err := b.snapshot(t.Context())
		must(t, err)
		change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Spec.DisksOnReturn = v1alpha1.DisksKeep })
		b.cached, b.stale = before, 1
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 1 || orders[0].Disks != v1alpha1.GiveBackKeep {
			t.Errorf("the orders are %+v", orders)
		}
	})
	t.Run("paused after the order, and its host goes from the inventory", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		must(t, b.admin.Delete(t.Context(), b.host(t, "node-1")))
		b.goes(t, m, mm)
		b.until(t, func() string {
			if b.host(t, "node-1").Spec.GiveBack == nil {
				return "nothing is ordered"
			}
			return ""
		})
		change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
		b.until(t, b.gone(t, &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1"}}))
		change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = nil })
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack, "was being given back when it went from the inventory", "If the cluster's system does not run there any more, remove the finalizer "+v1alpha1.FinalizerMachine))
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted))
	})
	t.Run("paused for a while", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
		b.goes(t, m, mm)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionPaused, metav1.ConditionTrue, clusterv1.PausedReason))
		b.untouched(t, mm)
		change(t, b.apiServer, b.first, func(c *clusterv1.Cluster) { c.Spec.Paused = nil })
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
	})
	t.Run("the disks stay as they are", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) { mm.Spec.DisksOnReturn = v1alpha1.DisksKeep })
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 1 || orders[0].Disks != v1alpha1.GiveBackKeep || !orders[0].Provisioned {
			t.Errorf("the orders are %+v", orders)
		}
	})
	t.Run("in the middle of the install", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		m, mm := b.worker(t, "first-workers-1", nil)
		b.until(t, func() string {
			if op := b.host(t, "node-1").Status.LastOperation; op == nil || op.State != v1alpha1.OperationRunning {
				return "no install runs"
			}
			return ""
		})
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
		if orders := b.side.ordered(); len(orders) != 1 || orders[0].Provisioned || orders[0].ThenHold != "" {
			t.Errorf("the orders are %+v", orders)
		}
	})
	t.Run("a server that cannot be stopped", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.side.stuck = true
		b.goes(t, m, mm)
		b.until(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack, "the host node-1 is being given back", "To give up on the server: kubectl -n "+b.stock+" patch meshihost node-1",
			`'{"spec":{"giveBack":{"giveUp":true}}}'`))
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack))
		change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Spec.GiveBack.GiveUp = true })
		b.until(t, b.gone(t, mm))
	})
	t.Run("nobody looked at it until somebody else had the server", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		_, next := b.worker(t, "first-workers-2", nil)
		b.goes(t, m, mm)
		b.until(t, func() string {
			if b.host(t, "node-1").Spec.GiveBack == nil {
				return "nothing is ordered"
			}
			return ""
		})
		for range 10 { // the whole give-back, while no machine is looked at
			must(t, b.side.serve(t.Context()))
		}
		if why := b.given(t, "node-1")(); why != "" {
			t.Fatal(why)
		}
		b.until(t, b.gone(t, mm))
		b.until(t, b.runs(t, next))
		if orders := b.side.ordered(); len(orders) != 1 {
			t.Errorf("the orders are %+v", orders)
		}
	})
	t.Run("a person gave the host of a machine that runs back", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.orders(t, "node-1")
		b.until(t, b.given(t, "node-1"))
		b.until(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed, "is not claimed for it any more"))
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed, "it takes no other host", "delete the Machine"))
		if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil || !v1alpha1.Provisioned(mm) {
			t.Errorf("a machine without its host: %+v, %+v", h.Spec, mm.Status)
		}
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 1 {
			t.Errorf("the orders are %+v", orders)
		}
	})
}

// TestLostHost: a machine whose host went away waits for a person, and its finalizer stays
// until they remove it.
func TestLostHost(t *testing.T) {
	_, profiles := storage(t)
	for name, tc := range map[string]struct {
		loses  func(*testing.T, *bench)
		reason string
		words  string
	}{
		"the host object is gone": {func(t *testing.T, b *bench) { b.torn(t, b.host(t, "node-1")) }, v1alpha1.ReasonHostDeleted, "its server hetzner-robot/2345678 is not in the inventory any more"},
		"the claim is gone": {func(t *testing.T, b *bench) {
			change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Finalizers = nil, nil })
		}, v1alpha1.ReasonNotClaimed, "its server hetzner-robot/2345678 is not claimed for it any more"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			tc.loses(t, b)
			b.look(t)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, tc.reason, tc.words, "Nothing is stopped or erased, and it takes no other host"))
			if !v1alpha1.Provisioned(mm) {
				t.Errorf("Cluster API is told that the machine is not there: %+v", mm.Status)
			}
			b.goes(t, m, mm)
			b.look(t)
			b.look(t)
			lists := b.asked.times("list meshihosts")
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, tc.reason, tc.words+" and may still run: nothing is stopped or erased", "remove the finalizer "+v1alpha1.FinalizerMachine))
			if orders := b.side.ordered(); len(orders) > 0 {
				t.Errorf("the orders are %+v", orders)
			}
			if more := b.asked.times("list meshihosts") - lists; more > 0 {
				t.Errorf("a machine that waits for a person had all hosts read %d times past the cache in 6 looks", more)
			}
			change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Finalizers = nil })
			if why := b.gone(t, mm)(); why != "" {
				t.Error(why)
			}
		})
	}
}

// TestRunningMachine: a machine that runs says what becomes of its server, and nothing else
// of it changes.
func TestRunningMachine(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	_, mm := b.ran(t, nil)
	was := fmt.Sprintf("%+v %+v", mm.Spec, mm.Status.Addresses)
	b.lists(t, metav1.ConditionFalse)
	b.until(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonServerMissing, "the host node-1"))
	b.lists(t, metav1.ConditionTrue)
	b.until(t, b.runs(t, mm))
	must(t, b.admin.Delete(t.Context(), b.host(t, "node-1")))
	b.until(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted, "Its server runs on"))
	if now := fmt.Sprintf("%+v %+v", mm.Spec, mm.Status.Addresses); now != was || !v1alpha1.Provisioned(mm) {
		t.Errorf("the machine was %s, and is %s", was, now)
	}
	b.untouched(t, mm)
	// another address in the inventory is none of the machine's
	changeStatus(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "192.0.2.99" })
	b.calm(t, func() string {
		if b.now(t, mm); strings.Contains(fmt.Sprint(mm.Status.Addresses), "192.0.2.99") {
			return "the address of a machine that runs changed"
		}
		return ""
	})
}
