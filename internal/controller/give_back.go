// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// This file holds how a claimed host is given back (docs/design.md, "Giving a
// claimed host back"): what meshi does with the order in spec.giveBack, when it asks
// for the action give-back, and how a claim ends. The steps of the action are in
// give_back_steps.go, and what the disks have to hold for an erase is in
// give_back_disks.go.
//
// Two rules stand above all else here. The claim stays until the disks were erased,
// the server was switched off, or a person gave up. And nothing is erased because
// something is missing: it takes the order, the record of what the cluster took
// (status.claimed of the MeshiHostDisks), and disks that still hold what it left.

// giveBackAgain is how long meshi waits after a try that failed: after the first, the
// second, the third, and every other one.
var giveBackAgain = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// giveBackLook is how often meshi looks again for what a give-back waits for that no
// change of the host tells of: its account, and the server in the ISP's listing.
const giveBackLook = time.Minute

// EventGivenBack is the event of a claim that ended after a give-back, and
// EventDeletionWaits that of a deleted host that nobody has ordered to be given back.
const (
	EventGivenBack     = "GivenBack"
	EventDeletionWaits = "DeletionWaits"
)

// ReasonClaimed is the reason of the condition Deleting.
const ReasonClaimed = "Claimed"

// giveBackWay is what a give-back does with a server.
type giveBackWay string

const (
	// wayErase: the cluster's disks are erased.
	wayErase giveBackWay = "erase"
	// wayKeep: the server is switched off, as whoever ordered it wants.
	wayKeep giveBackWay = "keep"
	// wayUnknown: the cluster's system may be on the disks, and no record says on
	// which. The server is switched off.
	wayUnknown giveBackWay = "unknown"
	// wayNothing: the cluster wrote nothing there.
	wayNothing giveBackWay = "nothing"
)

// giveBackWayOf is what a give-back does with the server of a host, by what meshi
// knows; d is the host's MeshiHostDisks, nil without one. Only a record of the
// machine that has the claim has anything erased.
func giveBackWayOf(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) giveBackWay {
	order, by := h.Spec.GiveBack, v1alpha1.ConsumerRequester(h)
	switch {
	case order == nil:
		return wayUnknown
	case claimedBy(h, d) != nil && order.Disks == v1alpha1.GiveBackErase:
		return wayErase
	case claimedBy(h, d) != nil:
		return wayKeep
	case order.Provisioned, by == "", h.Spec.Hold != nil && h.Spec.Hold.Reason == v1alpha1.HoldInstall, installedSinceLook(h, by):
		return wayUnknown
	}
	return wayNothing
}

// claimedBy is the record of the disks that the machine which has the claim took; nil
// where there is none, or only that of another one.
func claimedBy(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) *v1alpha1.DisksClaimed {
	c := v1alpha1.ConsumerOf(h)
	if d == nil || c == nil || v1alpha1.ConsumerRequester(h) == "" {
		return nil
	}
	if claimed := d.Status.Claimed; claimed != nil && claimed.Consumer.Same(*c) && len(claimed.Disks) > 0 {
		return claimed
	}
	return nil
}

// installedSinceLook says whether an installer started for the machine by, and no look at
// the disks found them empty after that. The one that ends an erase did. Any other look
// says nothing of what the installs wrote, also where it came later: that of a try which
// did not get through found the cluster's system.
func installedSinceLook(h *v1alpha1.MeshiHost, by string) bool {
	return slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool {
		d := h.Status.Disks
		return in.By == cutBytes(by, 256) && in.StartedAt != nil && (d == nil || d.At == nil || d.Word != v1alpha1.DisksBlank || !in.StartedAt.Before(d.At))
	})
}

// leftByInstall says whether an install for a cluster left the server in a rescue
// system that nobody made ready for another install.
func leftByInstall(h *v1alpha1.MeshiHost) bool {
	return v1alpha1.MayBeInRescue(h) && !v1alpha1.WaitsInRescue(h) && v1alpha1.ForMachine(h.Status.Waiting.By)
}

// consumerText names the object that had the claim, in a sentence.
func consumerText(c v1alpha1.HostConsumer) string {
	return cutBytes(oneLine(c.Namespace+"/"+c.Name), 100)
}

// keepClaim keeps the finalizer of a claim on every host that is claimed, whoever
// claimed it, and on no other: a deleted host stays until its server was given back.
// Where the same object claims a host again, what was said of its last give-back goes:
// it is not to be taken for the answer to the next one. gone says that nothing keeps a
// deleted host any more.
func (r *HostReconciler) keepClaim(ctx context.Context, h *v1alpha1.MeshiHost) (gone bool, err error) {
	off := func(h *v1alpha1.MeshiHost) bool {
		has := controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed)
		// (nobody adds a finalizer to an object that is being deleted)
		return has != (h.Spec.ConsumerRef != nil) && (has || h.DeletionTimestamp.IsZero())
	}
	if off(h) {
		err := patchMeta(ctx, r.patcher(), h, true, func(h *v1alpha1.MeshiHost) {
			switch {
			case !off(h):
			case h.Spec.ConsumerRef != nil:
				controllerutil.AddFinalizer(h, v1alpha1.FinalizerClaimed)
			default:
				controllerutil.RemoveFinalizer(h, v1alpha1.FinalizerClaimed)
			}
		})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if h.Spec.ConsumerRef == nil && !h.DeletionTimestamp.IsZero() {
			return true, nil
		}
	}
	stale := func(h *v1alpha1.MeshiHost) bool {
		st, c := h.Status.GiveBack, v1alpha1.ConsumerOf(h)
		return c != nil && h.Spec.GiveBack == nil && st != nil && st.State == v1alpha1.GiveBackEnded && st.Consumer.Same(*c)
	}
	if !stale(h) {
		return false, nil
	}
	err = patchStatus(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if stale(h) {
			h.Status.GiveBack = nil
		}
	})
	return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
}

// deleted says of a host that is being deleted whether nothing is done with it any
// more. One that is claimed goes on: its server is to be given back first.
func deleted(h *v1alpha1.MeshiHost) bool {
	return !h.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed)
}

// noteDeletion has a deleted host that is claimed say why it is still there. tell says
// that nothing said so before, and that somebody has to do something for it.
func noteDeletion(h *v1alpha1.MeshiHost, now time.Time) (tell bool) {
	if h.DeletionTimestamp.IsZero() || h.Spec.ConsumerRef == nil {
		return false
	}
	why := "it goes once its server was given back: order that in spec.giveBack"
	if v1alpha1.GivingBack(h) {
		why = "it goes once its server was given back, which status.giveBack tells of"
	}
	tell = !v1alpha1.GivingBack(h) && !meta.IsStatusConditionTrue(h.Status.Conditions, v1alpha1.ConditionDeleting)
	setCondition(&h.Status.Conditions, v1alpha1.ConditionDeleting, metav1.ConditionTrue, ReasonClaimed, why, h.Generation, now)
	return tell
}

// giveBackFirst does what comes before the give-back of a host that has a request or an
// operation: it writes down that the order was seen, and takes the request of the
// cluster's install away, which cancels it, as a person does. Every other operation is
// waited for.
func (r *HostReconciler) giveBackFirst(ctx context.Context, h *v1alpha1.MeshiHost) error {
	if !v1alpha1.GivingBack(h) {
		return nil
	}
	value := h.Annotations[v1alpha1.AnnotationOperation]
	req, err := v1alpha1.ParseOperationRequest(value)
	install := err == nil && req.Action == v1alpha1.ActionInstall && v1alpha1.ForMachine(req.RequestedBy)
	waits := ""
	switch op := h.Status.LastOperation; {
	case install, v1alpha1.StepsActive(h) && op.Action == v1alpha1.ActionInstall:
		waits = "the install that ran is cancelled first"
	case v1alpha1.OperationActive(h) && op != nil && !isFinal(op.State):
		waits = "it waits until " + truncate(op.Action, 32) + " has ended"
	}
	if err := r.beginGiveBack(ctx, h, waits); err != nil {
		return err
	}
	if !install {
		return nil
	}
	if err := removeOperation(ctx, r.Client, h, value); err != nil {
		return fmt.Errorf("cancelling the install for the give-back: %w", err)
	}
	logf.FromContext(ctx).Info("cancelled the cluster's install, as the host is to be given back", "operation", req.ID)
	return nil
}

// beginGiveBack writes that the order was seen, once for each, and tells the audit log.
func (r *HostReconciler) beginGiveBack(ctx context.Context, h *v1alpha1.MeshiHost, waits string) error {
	begins := func(h *v1alpha1.MeshiHost) bool {
		st := h.Status.GiveBack
		return v1alpha1.GivingBack(h) && (st == nil || st.State == v1alpha1.GiveBackEnded || !st.Consumer.Same(*v1alpha1.ConsumerOf(h)))
	}
	if !begins(h) {
		return nil
	}
	began := false
	err := patchStatus(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if began = begins(h); began {
			h.Status.GiveBack = v1alpha1.NewGiveBack(*v1alpha1.ConsumerOf(h), waits)
		}
	})
	if err != nil || !began {
		return client.IgnoreNotFound(err)
	}
	c, order := h.Status.GiveBack.Consumer, h.Spec.GiveBack
	logf.FromContext(ctx).Info("the host is to be given back", "consumer", consumerText(c), "disks", order.Disks, "by", order.By)
	details := map[string]string{"consumer": consumerText(c), "disks": string(order.Disks), "by": order.By, "provisioned": strconv.FormatBool(order.Provisioned)}
	if order.At != nil {
		details["at"] = order.At.UTC().Format(time.RFC3339)
	}
	if order.ThenHold != "" {
		details["thenHold"] = oneLine(order.ThenHold)
	}
	r.auditGiveBack(ctx, h, audit.GiveBackOrdered, details)
	return nil
}

// auditGiveBack records an event about a give-back.
func (r *HostReconciler) auditGiveBack(ctx context.Context, h *v1alpha1.MeshiHost, event string, details map[string]string) {
	r.Options.Audit.Record(ctx, audit.Event{
		Event: event, Outcome: audit.Success, Actor: audit.SystemActor(auditActor),
		Target:  &audit.Target{Kind: "MeshiHost", Namespace: h.Namespace, Name: h.Name},
		Details: details,
	})
}

// syncGiveBack goes on with the give-back of a host that no operation runs on: it asks
// for the next try once that is due, says what it waits for, and ends the claim itself
// where there is no server or no account to ask any more and a person gave up. d is the
// host's MeshiHostDisks. next is when to look again; 0 for never.
func (r *HostReconciler) syncGiveBack(ctx context.Context, h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) (next time.Duration, err error) {
	if !v1alpha1.GivingBack(h) {
		return 0, r.giveBackWithdrawn(ctx, h)
	}
	if v1alpha1.OperationActive(h) {
		return 0, nil // (its end brings the next reconcile)
	}
	if err := r.beginGiveBack(ctx, h, ""); err != nil {
		return 0, err
	}
	st, now := h.Status.GiveBack, r.now()
	if st == nil || !v1alpha1.GivingBack(h) {
		return 0, nil // (the host is gone, or another process ended the claim meanwhile)
	}
	order, way := h.Spec.GiveBack, giveBackWayOf(h, d)
	blocked, missing, err := r.giveBackBlocked(ctx, h)
	switch {
	case err != nil:
		return 0, err
	case blocked != "" && (order.GiveUp || way == wayNothing):
		return 0, r.endBlocked(ctx, h, way, blocked)
	case blocked != "":
		return giveBackLook, r.giveBackWaits(ctx, h, blocked, missing)
	case !order.GiveUp && st.NextAt != nil && now.Before(st.NextAt.Time):
		// (a listing that has lost the server brings no reconcile)
		return min(st.NextAt.Sub(now)+time.Second, giveBackLook), nil
	}
	err = patchStatus(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if st := h.Status.GiveBack; v1alpha1.GivingBack(h) && st != nil && st.State != v1alpha1.GiveBackEnded {
			st.State, st.NextAt, st.Message = v1alpha1.GiveBackStopping, nil, ""
			if st.StoppedAt != nil && st.Total > 0 {
				st.State = v1alpha1.GiveBackErasing
			}
		}
	})
	if err != nil {
		return 0, client.IgnoreNotFound(err)
	}
	req := operationRequest(v1alpha1.ActionGiveBack, now)
	req.RequestedBy = cmp.Or(cutBytes(order.By, maxHistoryBy), RequestedBy)
	added, err := requestWhile(ctx, r.patcher(), h, req, func(h *v1alpha1.MeshiHost) bool {
		return !v1alpha1.OperationActive(h) && !isArchived(h) && v1alpha1.GivingBack(h)
	})
	if added {
		logf.FromContext(ctx).Info("giving the host back", "operation", req.ID, "tries", st.Tries, "way", way)
	}
	// (the request brings its own reconcile, and so does whatever stands in its way)
	return giveBackLook, client.IgnoreNotFound(err)
}

// giveBackBlocked says why nobody can do anything with the server now, "" where meshi
// can; missing says that the ISP does not list it any more.
func (r *HostReconciler) giveBackBlocked(ctx context.Context, h *v1alpha1.MeshiHost) (why string, missing bool, err error) {
	switch {
	case isArchived(h):
		return "the host is archived, and meshi does nothing with its server: restore it", false, nil
	case v1alpha1.ComputePhase(h) == v1alpha1.HostMissing:
		return fmt.Sprintf("account %s does not list the server any more", h.Spec.AccountRef.Name), true, nil
	}
	var acct v1alpha1.MeshiAccount
	key := client.ObjectKey{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
	switch err := r.Get(ctx, key, &acct); {
	case apierrors.IsNotFound(err):
		return fmt.Sprintf("its account %s does not exist: create it again, with the same name", key.Name), false, nil
	case err != nil:
		return "", false, fmt.Errorf("reading meshiaccount %s: %w", key, err)
	case acct.Spec.Paused:
		return fmt.Sprintf("account %s is paused: resume it", key.Name), false, nil
	}
	return "", false, nil
}

// orGiveUp ends the message of a give-back that waits for what only a person changes, and
// untilGivenUp that of one whose last try failed.
const (
	orGiveUp     = "; or give up (spec.giveBack.giveUp)"
	untilGivenUp = "; meshi tries again until it gets through or a person gives up (spec.giveBack.giveUp)"
)

// giveBackWaits writes what a give-back waits for before there is another try. A server
// that the ISP does not list any more has stopped.
func (r *HostReconciler) giveBackWaits(ctx context.Context, h *v1alpha1.MeshiHost, why string, missing bool) error {
	now := r.now()
	return client.IgnoreNotFound(patchStatus(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		st := h.Status.GiveBack
		if !v1alpha1.GivingBack(h) || st == nil || st.State == v1alpha1.GiveBackEnded {
			return
		}
		st.State, st.NextAt, st.Message = v1alpha1.GiveBackWaiting, nil, cutBytes(why+orGiveUp, v1alpha1.MaxGiveBackMessage)
		if missing {
			st.Stopped(now)
		}
	}))
}

// giveBackWithdrawn closes the status of a give-back whose claim somebody took away
// with kubectl: nobody was asked, and nobody made sure of the server.
func (r *HostReconciler) giveBackWithdrawn(ctx context.Context, h *v1alpha1.MeshiHost) error {
	open := func(h *v1alpha1.MeshiHost) bool {
		st := h.Status.GiveBack
		return st != nil && st.State != v1alpha1.GiveBackEnded && !v1alpha1.GivingBack(h)
	}
	if !open(h) || v1alpha1.OperationActive(h) {
		return nil
	}
	return client.IgnoreNotFound(patchStatus(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if open(h) {
			st := h.Status.GiveBack
			st.State, st.NextAt = v1alpha1.GiveBackEnded, nil
			left := "the cluster's system may still run on the server, and its disks were not erased"
			switch { // (Total is there once an erase had begun)
			case st.Total > 0 && st.Done >= st.Total:
				left = "its disks were erased, but no look since has found them empty"
			case st.Total > 0:
				left = "its disks were erased in part, and may hold the secrets of " + consumerText(st.Consumer)
			}
			st.Message = cutBytes("the claim was taken away by hand during the give-back: "+left, v1alpha1.MaxGiveBackMessage)
		}
	}))
}

// giveBackEnded writes, with the end of a try that failed, why, and when the next one
// comes; note is what its cleanup leaves. It runs in the write of that end, on whatever
// copy that is made from.
func giveBackEnded(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, note string, now time.Time) {
	st := h.Status.GiveBack
	if op.Action != v1alpha1.ActionGiveBack || op.State != v1alpha1.OperationFailed || !v1alpha1.GivingBack(h) || st == nil || st.State == v1alpha1.GiveBackEnded {
		return
	}
	why := op.Message
	if op.Cleanup != nil {
		why = op.Cleanup.Message
	}
	if _, rest, ok := strings.Cut(why, " of "+v1alpha1.ActionGiveBack+" failed: "); ok {
		why = rest
	}
	st.Tries++
	st.State, st.Message = v1alpha1.GiveBackWaiting, truncate(joinNotes(oneLine(why), note), v1alpha1.MaxGiveBackMessage-len(untilGivenUp))+untilGivenUp
	st.NextAt = ptrTime(now.Add(giveBackAgain[min(int(st.Tries), len(giveBackAgain))-1]))
}

// giveBackRefuses says why an operation does not run on a host that is being given back,
// and why a give-back does not run on any other; nil where nothing speaks against it.
func giveBackRefuses(h *v1alpha1.MeshiHost, action string) error {
	if action == v1alpha1.ActionGiveBack {
		if !v1alpha1.GivingBack(h) {
			return errOrderGone
		}
		return nil
	}
	if why := v1alpha1.GiveBackRefusal(h, action); why != "" {
		return errors.New(why)
	}
	if v1alpha1.GivingBack(h) && action == v1alpha1.ActionInstall {
		return fmt.Errorf("%s is being given back: nothing is installed on it any more", v1alpha1.Title(h))
	}
	return nil
}

// errOrderGone is why a give-back does not go on.
var errOrderGone = errors.New("nobody orders that the host be given back (spec.giveBack), or its claim is gone")

// claimEnd is how a claim ends.
type claimEnd struct {
	// consumer has the claim, and by is the name under which it asked for installs.
	consumer v1alpha1.HostConsumer
	by       string
	// erased says that the disks were erased, so that everything that was decided
	// about them is over. hold, when set, holds the host with that note.
	erased bool
	hold   string
	gaveUp bool
	// says is what became of the disks.
	says string
	// request is the operation that ends the claim.
	request *v1alpha1.OperationRequest
	// mine says of a copy of the host whether this process still has it, and disks
	// writes to the MeshiHostDisks while it does.
	mine  func(h *v1alpha1.MeshiHost) bool
	disks patcher
}

// text is how a give-back ended, for the operation's message and the host's status.
func (e *claimEnd) text() string {
	text := "the claim of " + consumerText(e.consumer) + " ended"
	if e.says != "" {
		text += ": " + e.says
	}
	if e.hold != "" {
		text += "; the host is held"
	}
	return text
}

// endClaim ends the claim of a host that is given back. The record of what the cluster
// took goes first, and with it the decision that its machine made; after an erase every
// decision goes, with what is known of an install that did not go through and of the last
// look's differences: what they were about is gone. Then one write takes the claim, the
// order, the finalizer and the install's hold away, and holds the host where it is to be
// held. Each of them does nothing where it was done before, so that it does not matter
// where meshi stopped. A claim that is another one's by now is not touched. It returns the
// host's MeshiHostDisks as they are then.
func (r *HostReconciler) endClaim(ctx context.Context, h *v1alpha1.MeshiHost, e *claimEnd) (*v1alpha1.MeshiHostDisks, error) {
	stands := func(h *v1alpha1.MeshiHost) bool {
		return v1alpha1.GivingBack(h) && v1alpha1.ConsumerOf(h).Same(e.consumer)
	}
	d, err := r.hostDisks(ctx, h)
	if err != nil {
		return nil, err
	}
	if d != nil && stands(h) {
		if err := r.endClaimed(ctx, h, d, e); err != nil {
			return nil, err
		}
	}
	now, ended, taken := r.now(), false, false
	err = changeHold(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		ended = false
		if taken = !e.mine(h); taken || !stands(h) {
			return
		}
		by := h.Spec.GiveBack.By
		ended = true
		h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil
		controllerutil.RemoveFinalizer(h, v1alpha1.FinalizerClaimed)
		if hold := h.Spec.Hold; hold != nil && hold.Reason == v1alpha1.HoldInstall {
			h.Spec.Hold = nil // (any other one is a person's)
		}
		if e.hold != "" {
			h.Spec.Hold = &v1alpha1.HostHold{
				Reason: v1alpha1.HoldGivenBack, OperationID: cutBytes(e.request.ID, v1alpha1.MaxHoldOperationID),
				By: cutBytes(by, v1alpha1.MaxHoldBy), At: ptrTime(now), Note: cutRunes(e.hold, v1alpha1.MaxHoldNote),
			}
		}
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("ending the claim failed: %w", err)
	case taken:
		return nil, errTaken
	}
	if st := h.Status.GiveBack; !ended && (st == nil || st.State == v1alpha1.GiveBackEnded || h.Spec.ConsumerRef != nil) {
		return d, nil // (another claim, or all of it was done)
	}
	// (also where meshi stopped right after that write)
	details := map[string]string{
		"consumer": consumerText(e.consumer), "erased": strconv.FormatBool(e.erased), "held": strconv.FormatBool(e.hold != ""),
		"operationID": e.request.ID, "message": e.text(),
	}
	if e.gaveUp {
		r.auditGiveBack(ctx, h, audit.GiveBackGivenUp, map[string]string{"consumer": consumerText(e.consumer), "operationID": e.request.ID, "message": e.says})
	}
	r.auditGiveBack(ctx, h, audit.GiveBackEnded, details)
	logf.FromContext(ctx).Info("the claim of the host ended", "consumer", consumerText(e.consumer), "erased", e.erased, "held", e.hold != "", "gaveUp", e.gaveUp)
	r.event(h, nil, corev1.EventTypeNormal, EventGivenBack, v1alpha1.ActionGiveBack, "%s", e.text())
	return d, nil
}

// endClaimed takes away what the MeshiHostDisks say of the cluster (endClaim).
func (r *HostReconciler) endClaimed(ctx context.Context, h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, e *claimEnd) error {
	var gone *v1alpha1.DiskDecision
	err := patchMeta(ctx, e.disks, d, true, func(d *v1alpha1.MeshiHostDisks) {
		gone = nil
		if dec := d.Spec.Decision; dec != nil && (e.erased || e.by != "" && dec.By == cutBytes(e.by, v1alpha1.MaxDecisionBy)) {
			gone, d.Spec.Decision = dec.DeepCopy(), nil
		}
	})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("taking back the decision about the disks failed: %w", err)
	}
	if gone != nil {
		r.auditDecision(ctx, h, audit.DisksDecisionRemoved, gone, e.request)
	}
	err = patchStatus(ctx, e.disks, d, func(d *v1alpha1.MeshiHostDisks) {
		if c := d.Status.Claimed; c != nil && c.Consumer.Same(e.consumer) {
			d.Status.Claimed = nil
		}
		if e.erased {
			d.Status.Written, d.Status.LastCheck = nil, nil
		}
	})
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("taking away what the cluster took of the disks failed: %w", err)
	}
	return nil
}

// endStatus writes the end of a give-back to the host's status. A cluster's system that
// may be on the disks keeps the host from others until somebody has decided about them.
func (e *claimEnd) endStatus(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, gate bool, now time.Time) {
	if st := h.Status.GiveBack; st != nil && st.Consumer.Same(e.consumer) && !v1alpha1.GivingBack(h) {
		st.State, st.NextAt, st.Message = v1alpha1.GiveBackEnded, nil, cutBytes(e.text(), v1alpha1.MaxGiveBackMessage)
		st.Stopped(now)
	}
	if gate {
		gateDisks(h)
	}
	noteDisks(h, d, now, nil)
}

// endBlocked ends the claim of a host whose server nobody can reach through its ISP
// (why): a person gave up, or there is nothing to do there.
func (r *HostReconciler) endBlocked(ctx context.Context, h *v1alpha1.MeshiHost, way giveBackWay, why string) error {
	st, order := h.Status.GiveBack, h.Spec.GiveBack
	decided := h.Status.LastOperation.DeepCopy()
	w, req := r.over(h, decided), operationRequest(v1alpha1.ActionGiveBack, r.now())
	req.RequestedBy = cmp.Or(cutBytes(order.By, maxHistoryBy), RequestedBy)
	e := &claimEnd{
		consumer: st.Consumer, by: v1alpha1.ConsumerRequester(h), gaveUp: order.GiveUp && way != wayNothing, request: &req, disks: w.disks,
		mine: func(h *v1alpha1.MeshiHost) bool { return sameRecord(h.Status.LastOperation, decided) },
	}
	if way == wayNothing {
		e.says, e.hold = nothingWritten, order.ThenHold
	} else {
		says := notErased(st.Consumer, st.Total > 0 && st.Done >= st.Total, percentText(st), stillThere(st, st.Total > st.Done))
		e.hold, e.says = holdNote(order, says), says+" ("+why+")"
	}
	now := r.now()
	if err := patchStatus(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if st := h.Status.GiveBack; e.mine(h) && v1alpha1.GivingBack(h) && st != nil && st.State != v1alpha1.GiveBackEnded {
			st.Stopped(now)
		}
	}); err != nil {
		return client.IgnoreNotFound(err)
	}
	d, err := r.endClaim(ctx, h, e)
	switch {
	case errors.Is(err, errTaken):
		return nil
	case err != nil:
		return client.IgnoreNotFound(err)
	}
	var change phaseChange
	phases := phasesOf(r.Client, h)
	_, err = w.host(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		e.endStatus(h, d, way != wayNothing, now)
		change = phases.setPhase(h, now)
	})
	if err == nil {
		recordPhaseEvent(r.Recorder, h, change)
	}
	return client.IgnoreNotFound(err)
}

// The texts of how a give-back ended.
const (
	// nothingWritten: the cluster never wrote to the server's disks.
	nothingWritten = "nothing was written to the disks for it"
	// mayStillErase and mayStillRun are what nobody could make sure of.
	mayStillErase = "an erase may still run there"
	mayStillRun   = "its old node may still run"
)

// notErased is the note of a host that is held since a person gave up. done says that all
// of its disks were erased, so that only the look after that is missing; else far is how
// far the erase came. sure is what nobody could make sure of.
func notErased(c v1alpha1.HostConsumer, done bool, far, sure string) string {
	if done {
		return joinNotes("its disks were erased, but no look since has found them empty: may hold the secrets of "+consumerText(c), sure)
	}
	return joinNotes("not erased: may hold the secrets of "+consumerText(c), far, sure)
}

// percentText says how much of the disks was erased; "" where nothing was.
func percentText(st *v1alpha1.HostGiveBackStatus) string {
	if n, ok := st.Percent(); ok && st.Done > 0 {
		return fmt.Sprintf("%d %% is done", n)
	}
	return ""
}

// stillThere says what may still run on a server that nobody could make sure of;
// erasing says that an erase had begun, and was not seen to end.
func stillThere(st *v1alpha1.HostGiveBackStatus, erasing bool) string {
	switch {
	case erasing:
		return mayStillErase
	case st == nil || st.StoppedAt == nil:
		return mayStillRun
	}
	return ""
}

// shortestHoldNote is how many characters of what is known of the disks are worth a place
// in the note of a hold.
const shortestHoldNote = 24

// holdNote is the note of the hold: what is known of the disks, then what whoever
// ordered the give-back wants to have there (thenHold). Where there is no room for both,
// the second one stays whole, since nothing else on the host has it once the order is
// gone, and the first is cut: status.giveBack and the history have all of that. It is
// empty only where neither says anything, as an empty note means that nobody holds the
// host. The CRD's limit is in characters, for both.
func holdNote(order *v1alpha1.HostGiveBack, says string) string {
	note, also := oneLine(says), ""
	if order != nil {
		also = oneLine(order.ThenHold)
	}
	switch room := v1alpha1.MaxHoldNote - utf8.RuneCountInString(also) - len("; "); {
	case also == "":
		return shortened(note, v1alpha1.MaxHoldNote)
	case note == "" || room < shortestHoldNote:
		return cutRunes(also, v1alpha1.MaxHoldNote)
	default:
		return shortened(note, room) + "; " + also
	}
}

// shortened cuts s to at most n characters, and ends what it cut with "...".
func shortened(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimRight(cutRunes(s, n-3), " ;:,") + "..."
}

// giveBackCount is what the metrics count a host as that is being given back; false for
// any other.
func giveBackCount(h *v1alpha1.MeshiHost) (string, bool) {
	if !v1alpha1.GivingBack(h) {
		return "", false
	}
	st := h.Status.GiveBack
	if st == nil || !slices.Contains(giveBackStates, st.State) {
		return string(v1alpha1.GiveBackStopping), true
	}
	return string(st.State), true
}

// giveBackStates are the states that the metrics count.
var giveBackStates = []v1alpha1.GiveBackState{v1alpha1.GiveBackStopping, v1alpha1.GiveBackErasing, v1alpha1.GiveBackWaiting}
