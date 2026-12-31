// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds what is different about the servers that were there when
// their account's acquisition was turned on (docs/design.md, "Servers that
// were there before"): something may run on them that nobody told meshi of,
// so a person looks at each of them first. The syncs mark their hosts
// (status.acquisition.arrival), and meshi logs in to none of them by itself.

// EventHostsLeft is the reason of the event of an account's sync that marked
// the servers that were there before.
const EventHostsLeft = "HostsLeftToPeople"

// What a host that waits for its acquisition lacks, whoever asks for it.
const (
	waitsForSettings = "the account has no SSH settings: give it a key or a password, enter this server's own login, or accept the host"
	waitsForDetails  = "the server's details are not read yet"
	waitsForAddress  = "no IPv4 address: accept the host"
	waitsForHostKey  = "a password goes only to a recorded host key: give the account a key, enter this server's own login, or set spec.inspection.passwordToNewHostKey"
)

// waitsForSync is what every host waits for until switchedOn: the sync is to
// say first whether its server was there before.
const waitsForSync = "no sync has gone through since the account's acquisition was turned on"

// waitsForNews is what a host waits for of an account that has meshi take its new
// servers, until a sync says whether its server is one (known_servers.go).
const waitsForNews = "no sync has said yet whether it is a new server"

// switchedOn says whether a sync went through since the account's
// acquisition was turned on. Until one did, every server the account lists
// was there before.
func switchedOn(acct *v1alpha1.MeshiAccount) bool {
	return acct.Status.Acquisition != nil && acct.Status.Acquisition.EnabledSince != nil
}

// marksArrival says whether the account's syncs mark their hosts now: its
// acquisition is on, and no sync has gone through since.
func marksArrival(acct *v1alpha1.MeshiAccount) bool {
	return v1alpha1.AcquisitionEnabled(acct) && !switchedOn(acct)
}

// noteArrival records on a host that its server was there before, whatever
// the host is: Available, acquired, held, archived, not listed at the moment.
func noteArrival(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, now time.Time) {
	if marksArrival(acct) {
		leaveNew(h, leftAnewOn, now)
		acquisitionRecord(h).Arrival = v1alpha1.ArrivalBefore
	}
}

// markUnlisted records on a host that a listing left out, one that did not
// have every kind of server, what the acquisition that was turned on makes of
// it, as for the hosts that are listed: that its server was there before, and
// that it stays Available where it was. Nothing else is known of it, and a
// later sync, which lists it again, would take it for one that waits.
func (r *AccountReconciler) markUnlisted(ctx context.Context, acct *v1alpha1.MeshiAccount, h *v1alpha1.MeshiHost) error {
	if !marksArrival(acct) {
		return nil
	}
	now := r.now()
	var change phaseChange
	phases := phasesOf(r.Client, h)
	err := patchStatus(ctx, phases.with(arrivalPatcher(r.patcher(), acct)), h, func(h *v1alpha1.MeshiHost) {
		syncAcquired(h, acct, r.Options, now)
		change = phases.setPhase(h, now)
	})
	if err != nil {
		return arrivalError(err)
	}
	recordPhaseEvent(r.Recorder, h, change)
	return nil
}

// ofFormerAccount says whether a host belongs to an account of the same name
// as acct that was deleted. Kubernetes deletes it a while after that account.
// Were it taken for acct's until then, its successor would come after acct's
// first sync, as a server that is new does.
func ofFormerAccount(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) bool {
	owner := metav1.GetControllerOf(h)
	return owner != nil && isAccountOwner(*owner) && owner.UID != acct.UID
}

// countLeftToPeople counts the hosts whose servers were there before and that
// wait for somebody to look at them, and to take them or leave them alone.
func countLeftToPeople(hosts []*v1alpha1.MeshiHost) int {
	n := 0
	for _, h := range hosts {
		if v1alpha1.WasThereBefore(h) && v1alpha1.AwaitsAcquisition(h) && v1alpha1.ComputePhase(h) == v1alpha1.HostPending {
			n++
		}
	}
	return n
}

// arrivalPatcher is p for a write that may record the arrival. That one is
// strict: a CRD older than meshi would drop the field without a word, and
// meshi would log in to the server by itself.
func arrivalPatcher(p patcher, acct *v1alpha1.MeshiAccount) patcher {
	if marksArrival(acct) || takesNew(acct) {
		p.c = client.WithFieldValidation(p.c, client.FieldValidation(metav1.FieldValidationStrict))
	}
	return p
}

// errArrivalUnknown ends a sync that cannot record which servers were there
// before.
var errArrivalUnknown = errors.New("the MeshiHost CRD in the cluster (meshihosts." + v1alpha1.GroupVersion.Group + ") is older than meshi and does not know status.acquisition.arrival, " +
	"so meshi could not tell the servers that were there before the account's acquisition from new ones; upgrade meshi's CRDs (docs/install.md), then try again")

// arrivalError is the error of a write through an arrivalPatcher.
func arrivalError(err error) error {
	if unknownField(err) {
		return fmt.Errorf("%w (%w)", errArrivalUnknown, err)
	}
	return err
}

// beforeWaits says what a host waits for whose server was there before; it
// is never "", as meshi acquires no such host by itself. It holds no time
// and no count, as waitsFor.
func beforeWaits(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) string {
	switch {
	case isArchived(h):
		return "the host is archived: it waits until it is restored"
	case v1alpha1.ComputePhase(h) == v1alpha1.HostMissing:
		return "the account does not list the server: it waits until it is listed again"
	case h.Spec.ConsumerRef != nil:
		return "the host is claimed: it waits until the cluster gives it back"
	case v1alpha1.IsHeld(h):
		return heldWaits(h)
	case h.Status.DetailsUpdated == nil:
		return waitsForDetails
	}
	msg := "this server was there before: look at it, then take it or leave it alone"
	switch left, looked := v1alpha1.ArrivalLeft(h), v1alpha1.LookedAt(h); {
	case left != "" && looked:
		msg = newLeftText + left + "; take it or leave it alone"
	case left != "":
		msg = newLeftText + left + "; look at it, then take it or leave it alone"
	case looked:
		msg = "this server was there before, and has been looked at: take it or leave it alone"
	}
	if lacks := lookLacks(h, acct); lacks != "" {
		msg += "; " + lacks
	}
	return msg
}

// lookLacks says what keeps a person's inspection or acquisition of a host
// from logging in to its server, as far as meshi can tell; "" for nothing.
// Without an address no login helps, so that comes first.
func lookLacks(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) string {
	in, own := acct.Spec.Inspection, h.Spec.Login != nil
	switch problem := v1alpha1.NoLogin(h, acct); {
	case h.Status.Addresses.IPv4 == "":
		return waitsForAddress
	case problem != "" && (own || v1alpha1.RunsWithoutSSH(h)):
		return problem
	case problem != "":
		return waitsForSettings
	case h.Status.Power == v1alpha1.PowerOff:
		return "the server is off: switch it on first"
	case !own && in.SSHKeyRef == nil && !in.PasswordToNewHostKey && v1alpha1.KnownHostKey(h) == "":
		return waitsForHostKey
	}
	return ""
}

// inspectionWaits says why meshi does not inspect a host by itself, whatever
// else is known of it: somebody holds it, its server was there before and
// nobody has looked at it, or a sync is to say first whether it was; "" when
// none is so.
func inspectionWaits(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) string {
	switch {
	case v1alpha1.IsHeld(h):
		return heldWaits(h)
	case leftToPerson(h):
		return beforeWaits(h, acct)
	case marksArrival(acct) && !v1alpha1.LookedAt(h):
		return waitsForSync
	}
	return ""
}

// waitAgain has a host whose server was there before, and whose acquisition
// failed, wait for a person as it did before that one: somebody has looked at
// it since, or cancelled the acquisition, so that why it failed is no longer
// what keeps the host. The record of the acquisition stays.
func waitAgain(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opts Options, now time.Time) {
	if v1alpha1.AcquisitionEnabled(acct) && v1alpha1.WasThereBefore(h) && acquiredReason(h) == v1alpha1.AcquiredFailed {
		setWaiting(h, acct, opts, now)
	}
}

// leftToPerson says whether a host's server was there before and nobody has
// looked at it: the first login to it is a person's.
func leftToPerson(h *v1alpha1.MeshiHost) bool {
	return v1alpha1.WasThereBefore(h) && !v1alpha1.LookedAt(h)
}
