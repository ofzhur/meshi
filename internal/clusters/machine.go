// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// machineReconciler says of a MeshiMachine what it waits for, and which host it would
// take. It claims none: it writes the conditions of the MeshiMachine, and nothing on a
// host.
type machineReconciler struct {
	// objects reads the listed namespaces from their cache; writer writes.
	objects client.Reader
	writer  client.Client
	checker checker
	hosts   inventory
	// again is how often a machine is looked at that waits for something no watch tells
	// of: a Secret, which meshi never watches, a profile in ump's storage, and time,
	// which ends decisions about disks.
	again time.Duration
}

func (r *machineReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	var mm v1alpha1.MeshiMachine
	if err := r.objects.Get(ctx, req.NamespacedName, &mm); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if mm.DeletionTimestamp != nil {
		return reconcile.Result{}, nil // it has no host, and so nothing to give back
	}
	m, err := ownerMachine(ctx, r.objects, &mm)
	if err != nil {
		return reconcile.Result{}, err
	}
	cluster, err := labelledCluster(ctx, r.objects, &mm)
	if err != nil {
		return reconcile.Result{}, err
	}
	before := mm.DeepCopy()
	paused, err := pausedFor(ctx, r.objects, cluster, &mm)
	if err != nil {
		return reconcile.Result{}, err
	}
	turned := setConditions(&mm.Status.Conditions, paused)
	var why *waits
	if paused.Status != metav1.ConditionTrue {
		if why, err = r.waits(ctx, &mm, m, cluster); err != nil {
			return reconcile.Result{}, err
		}
		turned = setConditions(&mm.Status.Conditions,
			condition(&mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, why.reason, why.message),
			condition(&mm, v1alpha1.ConditionReady, metav1.ConditionFalse, why.reason, why.message)) || turned
	}
	if !equality.Semantic.DeepEqual(before.Status, mm.Status) {
		if err := r.writer.Status().Patch(ctx, &mm, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
			return reconcile.Result{}, patched(err, "writing the status of the MeshiMachine")
		}
	}
	if why == nil {
		if turned {
			logf.FromContext(ctx).Info("a MeshiMachine is paused")
		}
		return reconcile.Result{}, nil
	}
	if turned {
		logf.FromContext(ctx).Info("a MeshiMachine waits", "reason", why.reason, "message", why.message)
	}
	switch why.reason {
	case v1alpha1.ReasonWaitingForCluster, v1alpha1.ReasonWaitingForControlPlane, v1alpha1.ReasonForeignProviderID:
		return reconcile.Result{}, nil // a watch tells when that is over
	}
	return reconcile.Result{RequeueAfter: r.again}, nil
}

// waits says what a machine waits for. The order is that of the plan of a machine's
// life: nothing takes a server while something else is missing, so the host comes last.
// m and cluster are nil where Cluster API has not linked them yet.
func (r *machineReconciler) waits(ctx context.Context, mm *v1alpha1.MeshiMachine, m *clusterv1.Machine, cluster *clusterv1.Cluster) (*waits, error) {
	switch {
	case m == nil:
		return &waits{v1alpha1.ReasonWaitingForCluster, "no Machine of Cluster API owns it yet"}, nil
	case cluster == nil:
		return &waits{v1alpha1.ReasonWaitingForCluster, "Cluster API has not linked it to its Cluster yet (label " + clusterv1.ClusterNameLabel + ")"}, nil
	case !isTrue(cluster.Status.Initialization.InfrastructureProvisioned):
		return &waits{v1alpha1.ReasonWaitingForCluster, "the Cluster's infrastructure is not provisioned yet: its MeshiCluster says why"}, nil
	case m.Spec.Bootstrap.DataSecretName == nil || *m.Spec.Bootstrap.DataSecretName == "":
		return &waits{v1alpha1.ReasonWaitingForBootstrapData, "the bootstrap provider has not made the machine configuration yet: the Machine names no Secret"}, nil
	case !isControlPlane(m) && !isTrue(cluster.Status.Initialization.ControlPlaneInitialized):
		return &waits{v1alpha1.ReasonWaitingForControlPlane, "a worker takes no server before the cluster's control plane answers"}, nil
	}
	system, wrong, err := r.checker.checked(ctx, mm, m)
	if err != nil || wrong != nil {
		return wrong, err
	}
	if mm.Spec.ProviderID != "" {
		return &waits{v1alpha1.ReasonForeignProviderID, "somebody else than meshi wrote spec.providerID, and it cannot be changed: such a machine takes no server. Delete its Machine"}, nil
	}
	selector, err := hostSelector(&mm.Spec.HostSelector)
	if err != nil {
		return &waits{v1alpha1.ReasonNoHost, fmt.Sprintf("spec.hostSelector is wrong, and cannot be changed: %s", err)}, nil
	}
	if selector.Empty() {
		return nil, errors.New("spec.hostSelector is empty, which the CRD refuses: meshi's CRDs are not those of this version")
	}
	found, err := r.hosts.choose(ctx, want{selector: selector, location: m.Spec.FailureDomain, installs: system.refuses})
	switch {
	case err != nil:
		return nil, err
	case found.host == nil:
		message := found.String()
		if m.Spec.FailureDomain != "" {
			message += " (the Machine asks for the location " + m.Spec.FailureDomain + ")"
		}
		return &waits{v1alpha1.ReasonNoHost, message}, nil
	}
	return &waits{v1alpha1.ReasonClaimsNone, "the host " + found.host.Name + " fits and is free. This version of meshi claims no host yet, and installs nothing for a cluster"}, nil
}

// hostSelector reads the selector of a machine. With several labels that are none it names
// the first by name, always the same one: a condition that changes each time would be
// written each time.
func hostSelector(s *metav1.LabelSelector) (labels.Selector, error) {
	for _, key := range slices.Sorted(maps.Keys(s.MatchLabels)) {
		if _, err := labels.NewRequirement(key, selection.Equals, []string{s.MatchLabels[key]}); err != nil {
			return nil, err
		}
	}
	return metav1.LabelSelectorAsSelector(s)
}
