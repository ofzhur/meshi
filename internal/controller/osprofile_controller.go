// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// OSProfileReconciler checks each MeshiOSProfile with ump and keeps its
// status: the condition Valid, and what the lists show of it. It checks a
// profile when its spec changes, and again after the profile cache's
// refresh interval, since the entries of the storage it names may have
// changed; every retry interval while the storage, or its named entries,
// cannot be read. The status is for display: the storage's entries may
// change after it, so nothing may rely on it without resolving the
// profile again.
type OSProfileReconciler struct {
	client.Client
	// APIReader reads from the API server, past the cache.
	APIReader client.Reader
	Options   Options
}

// SetupWithManager registers the reconciler with the manager.
func (r *OSProfileReconciler) SetupWithManager(mgr ctrl.Manager, opts Options) error {
	r.Options = opts.withDefaults(mgr)
	if r.Client == nil {
		r.Client = mgr.GetClient()
	}
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("meshiosprofile").
		For(&v1alpha1.MeshiOSProfile{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

// Reconcile checks a profile and says when to check it again.
func (r *OSProfileReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p v1alpha1.MeshiOSProfile
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading meshiosprofile %s: %w", req.NamespacedName, err)
	}
	if !p.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	checked := p.Generation
	v := osprofile.Check(ctx, r.Options.Profiles, p.Name, p.Spec.YAML)
	if err := ctx.Err(); err != nil {
		// meshi stops: the check did not wait for the storage
		return ctrl.Result{}, err
	}
	now := r.Options.Clock.Now()
	err := patchStatus(ctx, patcher{c: r.Client, reader: r.APIReader}, &p, func(p *v1alpha1.MeshiOSProfile) {
		p.Status.ObservedGeneration = checked
		p.Status.OS, p.Status.Family = v.Summary.OS, v.Summary.Family
		p.Status.Archs, p.Status.Description = v.Summary.Archs, v.Summary.Description
		setCondition(&p.Status.Conditions, v1alpha1.ConditionValid, v.Status, v.Reason, v.Message, checked, now)
	})
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{RequeueAfter: r.recheck(v)}, nil
}

// recheck is how long after a verdict the profile is checked again.
func (r *OSProfileReconciler) recheck(v osprofile.Verdict) time.Duration {
	if v.Status == metav1.ConditionUnknown {
		return r.Options.Profiles.RetryInterval()
	}
	return r.Options.Profiles.RefreshInterval()
}
