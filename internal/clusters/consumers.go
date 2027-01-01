// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// consumers looks for claims that nobody cares for: hosts that are claimed for a machine of
// a listed namespace which is gone, or whose Machine is. Nothing is done to such a server.
// The condition ConsumerFound says so on the host, for a person; where all is well it is
// not there.
type consumers struct {
	// hosts reads MeshiHosts from the manager's cache and writes them, and claims reads past
	// it. objects reads the listed namespace from its cache, and live past it.
	hosts         client.Client
	claims        claims
	objects, live client.Reader
	namespace     string
	every         time.Duration
	log           logr.Logger
}

// keep looks at the start and then again and again, until ctx ends. synced says when the
// cache of the namespace is there.
func (c *consumers) keep(ctx context.Context, synced func(context.Context) bool) {
	if !synced(ctx) {
		return
	}
	look := time.NewTicker(c.every)
	defer look.Stop()
	for {
		if err := c.look(ctx); err != nil && ctx.Err() == nil {
			c.log.Error(err, "looking for claims that nobody cares for")
		}
		select {
		case <-ctx.Done():
			return
		case <-look.C:
		}
	}
}

// look looks at every claimed host once. What is wrong with one host is no reason to leave
// the others out.
func (c *consumers) look(ctx context.Context) (failed error) {
	all, err := c.claims.cached(ctx)
	if err != nil {
		return err
	}
	for i := range all {
		h := &all[i]
		has := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionConsumerFound) != nil
		ns := consumerNamespace(h)
		if ns != c.namespace && !(has && h.Spec.ConsumerRef == nil) {
			continue
		}
		lost, err := c.lost(ctx, c.objects, h)
		if err == nil && lost != nil { // (a cache may be behind)
			lost, err = c.lost(ctx, c.live, h)
		}
		if err == nil && (lost != nil || has) {
			err = c.says(ctx, h, lost)
		}
		if err != nil {
			failed = fmt.Errorf("the host %s/%s: %w", h.Namespace, h.Name, err)
		}
	}
	return failed
}

// consumerNamespace is the namespace of the MeshiMachine that claimed a host; "" where none
// did.
func consumerNamespace(h *v1alpha1.MeshiHost) string {
	if v1alpha1.ConsumerRequester(h) == "" {
		return ""
	}
	return h.Spec.ConsumerRef.Namespace
}

// lost says why nobody cares for the claim on a host; nil where somebody does. One that is
// being given back is cared for, whoever ordered that.
func (c *consumers) lost(ctx context.Context, objects client.Reader, h *v1alpha1.MeshiHost) (*waits, error) {
	if consumerNamespace(h) == "" || v1alpha1.GivingBack(h) {
		return nil, nil
	}
	ref := h.Spec.ConsumerRef
	who := ref.Namespace + "/" + ref.Name
	var mm v1alpha1.MeshiMachine
	err := objects.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, &mm)
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return nil, fmt.Errorf("reading the MeshiMachine %s: %w", who, err)
	case !own(h, &mm):
		return &waits{v1alpha1.ReasonConsumerElsewhere, "its machine " + who + " has another host, and nothing was erased: the server may still run it. To give it back: " + giveBackCommand(h)}, nil
	case earlier(h, &mm) != nil && openInstall(h, requester(&mm)) == "" && ranHere(h, &mm):
		return &waits{v1alpha1.ReasonConsumerGone, "its machine " + who + " is gone, and another one has its name, which may be the same one after a restore. Nothing was erased: the server may still run it. That machine says what to do. To give the server back: " + giveBackCommand(h)}, nil
	default:
		m, err := ownerMachine(ctx, objects, &mm)
		if err != nil || m != nil {
			return nil, err
		}
	}
	return &waits{v1alpha1.ReasonConsumerGone, "its machine " + who + " is gone, and nothing was erased: the server may still run it. To give it back: " + giveBackCommand(h)}, nil
}

// says writes the condition to a host, or takes it away, and has the audit log say once
// that a claim is nobody's any more.
func (c *consumers) says(ctx context.Context, cached *v1alpha1.MeshiHost, lost *waits) error {
	var h v1alpha1.MeshiHost
	if err := c.claims.inventory.live.Get(ctx, client.ObjectKeyFromObject(cached), &h); err != nil {
		return client.IgnoreNotFound(err)
	}
	if (h.Spec.ConsumerRef == nil) != (cached.Spec.ConsumerRef == nil) || h.Spec.ConsumerRef != nil && *h.Spec.ConsumerRef != *cached.Spec.ConsumerRef || v1alpha1.GivingBack(&h) != v1alpha1.GivingBack(cached) {
		return nil // (the next look is about the host as it is now)
	}
	turned, err := consumerFound(ctx, c.hosts, &h, lost)
	if err != nil || !turned {
		return err
	}
	if lost == nil {
		c.log.Info("the claim on a host is somebody's again, or has ended", "host", h.Name)
		return nil
	}
	who := h.Spec.ConsumerRef.Namespace + "/" + h.Spec.ConsumerRef.Name
	c.log.Info("the machine of a claimed host is gone: nothing is done to its server", "host", h.Name, "machine", who, "reason", lost.reason)
	c.claims.audit.Record(ctx, audit.Event{
		Event: audit.HostConsumerGone, Outcome: audit.Success, Actor: audit.SystemActor(auditActor),
		Target:  &audit.Target{Kind: "MeshiHost", Namespace: h.Namespace, Name: h.Name},
		Details: map[string]string{"consumer": who, "reason": lost.reason},
	})
	return nil
}

// consumerFound writes the condition ConsumerFound to a host as it was read past the cache,
// or takes it away where nothing is lost. turned says that it is another one than before.
func consumerFound(ctx context.Context, hosts client.Client, h *v1alpha1.MeshiHost, lost *waits) (turned bool, err error) {
	before := h.DeepCopy()
	if lost == nil {
		turned = meta.RemoveStatusCondition(&h.Status.Conditions, v1alpha1.ConditionConsumerFound)
	} else {
		turned = setConditions(&h.Status.Conditions, condition(h, v1alpha1.ConditionConsumerFound, metav1.ConditionFalse, lost.reason, lost.message))
	}
	if !turned {
		return false, nil
	}
	if err := hosts.Status().Patch(ctx, h, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			return false, nil // (the next look does it)
		}
		return false, fmt.Errorf("writing the condition %s: %w", v1alpha1.ConditionConsumerFound, err)
	}
	return true, nil
}

// unlistedConsumer says whether a host has a condition ConsumerFound that nobody keeps any
// more: its claim ended, or its machine's namespace was taken off the list.
func unlistedConsumer(h *v1alpha1.MeshiHost, listed []string) bool {
	return meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionConsumerFound) != nil && !slices.Contains(listed, consumerNamespace(h))
}
