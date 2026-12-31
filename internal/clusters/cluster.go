// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// clusterReconciler tells Cluster API what it asks of a MeshiCluster: that the
// endpoint is known, and where control planes may go. A MeshiCluster owns nothing
// outside of its object, so there is nothing to do when it goes, and no finalizer.
type clusterReconciler struct {
	// objects reads the listed namespaces from their cache; writer writes.
	objects client.Reader
	writer  client.Client
}

func (r *clusterReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	var mc v1alpha1.MeshiCluster
	if err := r.objects.Get(ctx, req.NamespacedName, &mc); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if mc.DeletionTimestamp != nil {
		return reconcile.Result{}, nil
	}
	if _, ok := mc.Annotations[clusterv1.ManagedByAnnotation]; ok {
		return reconcile.Result{}, nil // another program answers for its status
	}
	cluster, err := ownerCluster(ctx, r.objects, &mc)
	if err != nil {
		return reconcile.Result{}, err
	}
	before := mc.DeepCopy()
	paused, err := pausedFor(ctx, r.objects, cluster, &mc)
	if err != nil {
		return reconcile.Result{}, err
	}
	turned := setConditions(&mc.Status.Conditions, paused)
	ready := metav1.Condition{}
	if paused.Status != metav1.ConditionTrue {
		ready = tellCluster(&mc, cluster)
		turned = setConditions(&mc.Status.Conditions, ready) || turned
	}
	if equality.Semantic.DeepEqual(before.Status, mc.Status) {
		return reconcile.Result{}, nil
	}
	if err := r.writer.Status().Patch(ctx, &mc, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return reconcile.Result{}, patched(err, "writing the status of the MeshiCluster")
	}
	if turned {
		logf.FromContext(ctx).Info("the state of a MeshiCluster changed", "paused", paused.Status, "ready", ready.Status, "reason", ready.Reason)
	}
	return reconcile.Result{}, nil
}

// tellCluster writes the status of a MeshiCluster of a Cluster, which may be nil, and
// returns its condition Ready. What is provisioned stays so, as Cluster API has it: a
// cluster that lost its endpoint is not Ready, and its machines run on.
func tellCluster(mc *v1alpha1.MeshiCluster, cluster *clusterv1.Cluster) metav1.Condition {
	if cluster == nil {
		return condition(mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonWaitingForCluster,
			"no Cluster of Cluster API owns it yet: a Cluster names it in spec.infrastructureRef")
	}
	mc.Status.FailureDomains = nil
	for _, name := range mc.Spec.FailureDomains {
		mc.Status.FailureDomains = append(mc.Status.FailureDomains, v1alpha1.ClusterFailureDomain{Name: name, ControlPlane: true})
	}
	if mc.Spec.ControlPlaneEndpoint == nil && !cluster.Spec.ControlPlaneEndpoint.IsValid() {
		return condition(mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoEndpoint,
			"nobody said where the control plane answers: give spec.controlPlaneEndpoint a host and a port")
	}
	mc.Status.Initialization = &v1alpha1.ClusterInitialization{Provisioned: true}
	return condition(mc, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonEndpointKnown, "")
}

// patched is the error of a write. Where somebody was faster, or the object is gone,
// there is nothing to do: the watch brings what is there now.
func patched(err error, what string) error {
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}
