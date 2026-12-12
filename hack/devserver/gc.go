// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// gcInterval is how often collectOrphans looks for orphans.
const gcInterval = 2 * time.Second

// collectOrphans stands in for Kubernetes' garbage collector, which
// envtest does not run (it is part of kube-controller-manager): until ctx
// ends, it deletes the MeshiHosts and Secrets whose owning MeshiAccounts
// are all gone, as a cluster does when an account is deleted.
func collectOrphans(ctx context.Context, c client.Client, log logr.Logger) {
	t := time.NewTicker(gcInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := collectOnce(ctx, c, log); err != nil && ctx.Err() == nil {
			log.Error(err, "collecting the objects of deleted accounts")
		}
	}
}

// collectOnce deletes the orphans of one pass. The dependents are listed
// before the accounts, so an owner a dependent names either is in the
// account list or was deleted.
func collectOnce(ctx context.Context, c client.Client, log logr.Logger) error {
	var hosts v1alpha1.MeshiHostList
	if err := c.List(ctx, &hosts); err != nil {
		return fmt.Errorf("listing meshihosts: %w", err)
	}
	var secrets corev1.SecretList
	if err := c.List(ctx, &secrets); err != nil {
		return fmt.Errorf("listing secrets: %w", err)
	}
	var accounts v1alpha1.MeshiAccountList
	if err := c.List(ctx, &accounts); err != nil {
		return fmt.Errorf("listing meshiaccounts: %w", err)
	}
	live := map[types.UID]bool{}
	for _, a := range accounts.Items {
		live[a.UID] = true
	}
	var objs []client.Object
	for i := range hosts.Items {
		objs = append(objs, &hosts.Items[i])
	}
	for i := range secrets.Items {
		objs = append(objs, &secrets.Items[i])
	}
	for _, o := range objs {
		if !orphaned(o, live) {
			continue
		}
		uid := o.GetUID()
		if err := c.Delete(ctx, o, client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return fmt.Errorf("deleting %T %s/%s of a deleted account: %w", o, o.GetNamespace(), o.GetName(), err)
		}
		log.Info("deleted an object of a deleted account", "kind", fmt.Sprintf("%T", o), "namespace", o.GetNamespace(), "name", o.GetName())
	}
	return nil
}

// orphaned says whether every owner of o is a MeshiAccount that is gone
// (and it has one).
func orphaned(o client.Object, live map[types.UID]bool) bool {
	refs := o.GetOwnerReferences()
	if len(refs) == 0 {
		return false
	}
	for _, r := range refs {
		if r.Kind != "MeshiAccount" || r.APIVersion != v1alpha1.GroupVersion.String() || live[r.UID] {
			return false
		}
	}
	return true
}
