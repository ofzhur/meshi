// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file is what meshi needs to know of Cluster API's contract. The
// helpers of Cluster API itself are in its module with all controllers, which
// meshi does not import.

// owner is the UID and the name of the object of a kind of Cluster API that
// owns this one; nil without one.
func owner(o client.Object, kind string) *metav1.OwnerReference {
	for _, ref := range o.GetOwnerReferences() {
		if gv, err := schema.ParseGroupVersion(ref.APIVersion); err == nil && gv.Group == clusterv1.GroupVersion.Group && ref.Kind == kind {
			return &ref
		}
	}
	return nil
}

// ownerMachine is the Machine that owns a MeshiMachine; nil where none does, it
// is gone, or another one has its name by now.
func ownerMachine(ctx context.Context, r client.Reader, mm *v1alpha1.MeshiMachine) (*clusterv1.Machine, error) {
	ref := owner(mm, "Machine")
	if ref == nil {
		return nil, nil
	}
	var m clusterv1.Machine
	if err := r.Get(ctx, types.NamespacedName{Namespace: mm.Namespace, Name: ref.Name}, &m); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the Machine %s/%s: %w", mm.Namespace, ref.Name, err)
	}
	if m.UID != ref.UID {
		return nil, nil
	}
	return &m, nil
}

// ownerCluster is ownerMachine for the Cluster that owns a MeshiCluster.
func ownerCluster(ctx context.Context, r client.Reader, mc *v1alpha1.MeshiCluster) (*clusterv1.Cluster, error) {
	ref := owner(mc, "Cluster")
	if ref == nil {
		return nil, nil
	}
	c, err := clusterNamed(ctx, r, mc.Namespace, ref.Name)
	if err != nil || c == nil || c.UID != ref.UID {
		return nil, err
	}
	return c, nil
}

// labelledCluster is the Cluster that Cluster API's label on an object names;
// nil where there is no such label, or no such Cluster.
func labelledCluster(ctx context.Context, r client.Reader, o client.Object) (*clusterv1.Cluster, error) {
	name := o.GetLabels()[clusterv1.ClusterNameLabel]
	if name == "" {
		return nil, nil
	}
	return clusterNamed(ctx, r, o.GetNamespace(), name)
}

// unlinkedCluster is the Cluster of an object that Cluster API has not linked yet, by what
// names the object in infrastructureRef: the Cluster itself, or its Machine. Cluster API
// links nothing of a Cluster that is paused, so without this nobody would know that the
// pause holds for the object. It is good for that question alone: whoever names an object
// does not own it. Of several Clusters it is one that is paused.
func unlinkedCluster(ctx context.Context, r client.Reader, o client.Object) (*clusterv1.Cluster, error) {
	var found *clusterv1.Cluster
	take := func(c *clusterv1.Cluster) {
		if c != nil && (found == nil || isTrue(c.Spec.Paused)) {
			found = c
		}
	}
	in := client.InNamespace(o.GetNamespace())
	switch o.(type) {
	case *v1alpha1.MeshiCluster:
		var all clusterv1.ClusterList
		if err := r.List(ctx, &all, in); err != nil {
			return nil, fmt.Errorf("listing the Clusters of %s: %w", o.GetNamespace(), err)
		}
		for i := range all.Items {
			if refersTo(all.Items[i].Spec.InfrastructureRef, "MeshiCluster", o.GetName()) {
				take(&all.Items[i])
			}
		}
	case *v1alpha1.MeshiMachine:
		var all clusterv1.MachineList
		if err := r.List(ctx, &all, in, client.UnsafeDisableDeepCopy); err != nil { // read only
			return nil, fmt.Errorf("listing the Machines of %s: %w", o.GetNamespace(), err)
		}
		for i := range all.Items {
			if m := &all.Items[i]; refersTo(m.Spec.InfrastructureRef, "MeshiMachine", o.GetName()) {
				c, err := clusterNamed(ctx, r, m.Namespace, m.Spec.ClusterName)
				if err != nil {
					return nil, err
				}
				take(c)
			}
		}
	}
	return found, nil
}

// refersTo says whether a reference of Cluster API is to meshi's object of a kind and a name.
func refersTo(ref clusterv1.ContractVersionedObjectReference, kind, name string) bool {
	return ref.APIGroup == v1alpha1.GroupVersion.Group && ref.Kind == kind && ref.Name == name
}

func clusterNamed(ctx context.Context, r client.Reader, ns, name string) (*clusterv1.Cluster, error) {
	var c clusterv1.Cluster
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &c); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the Cluster %s/%s: %w", ns, name, err)
	}
	return &c, nil
}

// isControlPlane says whether a Machine is one of the control plane.
func isControlPlane(m *clusterv1.Machine) bool {
	_, ok := m.Labels[clusterv1.MachineControlPlaneLabel]
	return ok
}

func isTrue(b *bool) bool { return b != nil && *b }

// pausedFor is the condition Paused of an object of a cluster, which is nil where Cluster
// API has not linked the two yet.
func pausedFor(ctx context.Context, r client.Reader, cluster *clusterv1.Cluster, o client.Object) (metav1.Condition, error) {
	if cluster == nil {
		var err error
		if cluster, err = unlinkedCluster(ctx, r, o); err != nil {
			return metav1.Condition{}, err
		}
	}
	return pausedCondition(cluster, o), nil
}

// pausedCondition is the condition Paused of an object of a cluster, which may
// be nil.
func pausedCondition(cluster *clusterv1.Cluster, o client.Object) metav1.Condition {
	c := metav1.Condition{Type: v1alpha1.ConditionPaused, Status: metav1.ConditionFalse, Reason: clusterv1.NotPausedReason, ObservedGeneration: o.GetGeneration()}
	var why []string
	if cluster != nil && isTrue(cluster.Spec.Paused) {
		why = append(why, "the Cluster is paused (spec.paused)")
	}
	if _, ok := o.GetAnnotations()[clusterv1.PausedAnnotation]; ok {
		why = append(why, "the object has the annotation "+clusterv1.PausedAnnotation)
	}
	if len(why) > 0 {
		c.Status, c.Reason, c.Message = metav1.ConditionTrue, clusterv1.PausedReason, strings.Join(why, ", and ")
	}
	return c
}

// maxMessage is the longest message of a condition, in bytes: ump's words about
// a file can name many keys.
const maxMessage = 1024

// condition is one of a kind of an object, whose message fits.
func condition(o client.Object, kind string, status metav1.ConditionStatus, reason, message string) metav1.Condition {
	if len(message) > maxMessage {
		message = strings.ToValidUTF8(message[:maxMessage-3], "") + "..."
	}
	return metav1.Condition{Type: kind, Status: status, Reason: reason, Message: message, ObservedGeneration: o.GetGeneration()}
}

// setConditions sets conditions, and says whether one of them has another status or
// reason than before.
func setConditions(all *[]metav1.Condition, set ...metav1.Condition) (turned bool) {
	for _, c := range set {
		old := meta.FindStatusCondition(*all, c.Type)
		turned = turned || old == nil || old.Status != c.Status || old.Reason != c.Reason
		meta.SetStatusCondition(all, c)
	}
	return turned
}
