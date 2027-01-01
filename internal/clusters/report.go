// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds what Cluster API is told of a machine whose server runs the cluster's
// system (docs/design.md, "What Cluster API is told").

// reports tells Cluster API that the machine is there: its provider ID, its address and its
// location, all at once as far as the API allows it. The provider ID is part of the spec,
// so it is a write of its own, and the first one: Cluster API reads it once the status says
// that the machine is provisioned. Where meshi stops in between, the next look finds the
// install on the host and comes here again.
func (p *pass) reports(ctx context.Context, h *v1alpha1.MeshiHost) error {
	mm := p.mm
	first := p.before.Status.HostRef == nil
	id, err := p.r.claims.providerID(ctx, h)
	if err != nil {
		return err
	}
	if mm.Spec.ProviderID != "" && mm.Spec.ProviderID != id {
		p.is(v1alpha1.ConditionInstalled, metav1.ConditionTrue, v1alpha1.ReasonInstalled, "")
		p.is(v1alpha1.ConditionReady, metav1.ConditionFalse, foreign.reason, "somebody else than meshi wrote spec.providerID, and it cannot be changed: Cluster API would never find the node. Delete its Machine")
		return p.write(ctx)
	}
	if mm.Spec.ProviderID == "" {
		if err := p.change(ctx, "writing the provider ID of the MeshiMachine", func(mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = id }); err != nil {
			return err
		}
	}
	mm.Status.Initialization = &v1alpha1.MachineInitialization{Provisioned: true}
	mm.Status.Addresses = addresses(h)
	mm.Status.FailureDomain = h.Labels[v1alpha1.LabelLocation]
	p.is(v1alpha1.ConditionInstalled, metav1.ConditionTrue, v1alpha1.ReasonInstalled, "")
	p.watches(h)
	if err := p.write(ctx); err != nil {
		return err
	}
	logf.FromContext(ctx).Info("a machine runs", "host", h.Name, "providerID", id)
	if first {
		p.r.claims.record(ctx, mm, h)
	}
	return nil
}

// providerID is the provider ID of a host's server, as its install wrote it into the
// machine configuration.
func (c claims) providerID(ctx context.Context, h *v1alpha1.MeshiHost) (string, error) {
	if id := providerID(h); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("the host %s does not say of which provider its server is", h.Name)
}

// addresses are the one address of a server that a cluster may use: its main public one.
// Further addresses are never reported: one of them may be the endpoint of the cluster, and
// what talks to a machine would reach another server there.
func addresses(h *v1alpha1.MeshiHost) []v1alpha1.MachineAddress {
	address := h.Status.Addresses.IPv4
	if address == "" {
		if v6, err := netip.ParseAddr(h.Status.Addresses.IPv6); err == nil { // (and no network)
			address = v6.String()
		}
	}
	if address == "" {
		return nil
	}
	return []v1alpha1.MachineAddress{{Type: v1alpha1.MachineExternalIP, Address: address}}
}

// watches says whether the server of a machine that ran is still there. meshi changes
// nothing on it, and nothing else of the machine.
func (p *pass) watches(h *v1alpha1.MeshiHost) {
	not := func(reason, message string) {
		p.is(v1alpha1.ConditionReady, metav1.ConditionFalse, reason, message)
	}
	switch {
	case v1alpha1.GivingBack(h):
		not(v1alpha1.ReasonGivingBack, "the host "+h.Name+" is being given back, and its machine is not being deleted: delete the Machine")
	case h.DeletionTimestamp != nil:
		not(v1alpha1.ReasonHostDeleted, "the host "+h.Name+" is being deleted in the inventory. Its server runs on")
	case v1alpha1.ComputePhase(h) == v1alpha1.HostMissing:
		not(v1alpha1.ReasonServerMissing, "the provider does not list the server of the host "+h.Name+" any more")
	default:
		p.is(v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonInstalled, "")
	}
}

// lost says of a machine that had a host that none names it any more, and why. It never gets
// another one: nobody knows what runs on the first.
func (p *pass) lost(ctx context.Context, why *missing) (time.Duration, error) {
	message := why.message
	switch {
	case why.passes:
	case p.givenBack(why):
		message += ". It takes no other host: delete the Machine"
	default:
		message += ". Nothing is stopped or erased, and it takes no other host: if it is not to come back, delete the Machine"
	}
	p.without(why, message)
	return p.r.every, p.write(ctx)
}

// givenBack says whether the host of a machine went from the inventory while it was given
// back. Then Ready stays at that: it is the only thing left that says so.
func (p *pass) givenBack(why *missing) bool {
	return why.reason == v1alpha1.ReasonHostDeleted && saysNot(p.mm, v1alpha1.ConditionReady, v1alpha1.ReasonGivingBack)
}

// without says that a machine which had a host has none.
func (p *pass) without(why *missing, message string) {
	ready := why.reason
	if p.givenBack(why) {
		ready = v1alpha1.ReasonGivingBack
	}
	p.is(v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, why.reason, message)
	if !v1alpha1.Provisioned(p.mm) && p.mm.DeletionTimestamp == nil {
		p.is(v1alpha1.ConditionInstalled, metav1.ConditionFalse, why.reason, message)
	}
	p.is(v1alpha1.ConditionReady, metav1.ConditionFalse, ready, message)
}

// serverText names the server of a machine: by its provider ID as the inventory's people
// know it, "its server hetzner-robot/2345678", or by the host.
func serverText(mm *v1alpha1.MeshiMachine) string {
	if id, ok := strings.CutPrefix(mm.Spec.ProviderID, "meshi://"); ok {
		return "its server " + id
	}
	if ref := mm.Status.HostRef; ref != nil {
		return "the host " + ref.Name
	}
	return "the server of its spec.providerID"
}
