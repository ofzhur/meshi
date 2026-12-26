// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"reflect"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds the condition InRescue (docs/design.md, "Available means:
// waits in the rescue system"): who writes it, and from what.

// phaseWriter keeps a host's phase in line with what the host is and with
// what its account wants of it, in the writes of the host's status. The
// phase reads the host alone (v1alpha1.ComputePhase); what the account wants
// is in the condition InRescue, which every such write brings in line first
// (syncInRescue).
//
// It reads the account before each try of a write (with): a write that came
// after a change of the setting goes by the new one, and one that lost
// against another and is made again on a fresh copy does so too. A change of
// the setting brings a reconcile of every host of the account.
type phaseWriter struct {
	reader client.Reader
	key    types.NamespacedName
	// account is the host's account as of the last read; nil when there is
	// none.
	account *v1alpha1.MeshiAccount
	// isNew and left are what the host said of a new server before the write.
	isNew bool
	left  string
}

// phasesOf is the phaseWriter of a host.
func phasesOf(reader client.Reader, h *v1alpha1.MeshiHost) *phaseWriter {
	return &phaseWriter{reader: reader, key: accountOf(h), isNew: v1alpha1.CameNew(h), left: v1alpha1.ArrivalLeft(h)}
}

// with is p for a write that says what the host's phase is (setPhase). The
// write fails where the account cannot be read: a host whose account's
// setting nobody knows must not become Available.
func (w *phaseWriter) with(p patcher) patcher {
	p.before = w.read
	return p
}

// read reads the account anew.
func (w *phaseWriter) read(ctx context.Context) error {
	var acct v1alpha1.MeshiAccount
	err := w.reader.Get(ctx, w.key, &acct)
	switch {
	case apierrors.IsNotFound(err):
		w.account = nil
	case err != nil:
		return fmt.Errorf("reading meshiaccount %s: %w", w.key, err)
	default:
		w.account = &acct
	}
	return nil
}

// setPhase brings the host's condition InRescue and its phase in line, inside
// the mutate of a write (with); see setPhase. A new server that is somebody's by now
// is none any more (arrivalOver).
func (w *phaseWriter) setPhase(h *v1alpha1.MeshiHost, now time.Time) phaseChange {
	notLookedAt(h, now)
	if why := arrivalOver(h, w.account, now); why != "" {
		w.leave(h, why, now)
	}
	syncInRescue(h, w.account, now)
	c := setPhase(h, now)
	c.came = v1alpha1.CameNew(h) && !w.isNew
	if left := v1alpha1.ArrivalLeft(h); left != w.left {
		c.left = left
	}
	return c
}

// leave is leaveNew for a host that may wait for its acquisition: it waits for a person
// then, and says so.
func (w *phaseWriter) leave(h *v1alpha1.MeshiHost, why string, now time.Time) {
	leaveNew(h, why, now)
	if w.account != nil && acquiredReason(h) == v1alpha1.AcquiredWaiting && v1alpha1.AcquisitionEnabled(w.account) {
		setAcquired(h, v1alpha1.AcquiredWaiting, beforeWaits(h, w.account), now)
	}
}

// What status.waiting says of a server that waited in the rescue system, from
// when its host was archived, or not listed any more, until meshi has looked at
// it again.
const (
	archivedSinceText = "meshi has not looked at it since its host was archived"
	unlistedSinceText = "meshi has not looked at it since the ISP's account did not list it"
)

// notLookedAt has a host not say any more that its server waits ready in the
// rescue system, once meshi stopped to look at it: while the host is archived or
// Missing, and until the first look after that (loopLooks). Its own system may
// have run meanwhile. The history has an entry of the archive, or of the listing,
// already. It goes before syncInRescue.
func notLookedAt(h *v1alpha1.MeshiHost, now time.Time) {
	w := h.Status.Waiting
	if w == nil || w.State != v1alpha1.WaitingReady {
		return
	}
	phase, why := v1alpha1.ComputePhase(h), ""
	switch {
	case phase == v1alpha1.HostArchived, h.Status.Phase == v1alpha1.HostArchived:
		why = archivedSinceText
	case phase == v1alpha1.HostMissing, h.Status.Phase == v1alpha1.HostMissing:
		why = unlistedSinceText
	default:
		return
	}
	w.State, w.Message, w.Since = v1alpha1.WaitingNoAnswer, why, metav1.NewTime(now)
}

// inLine says whether a host's condition InRescue is what the account as last
// read makes of it, and that its server is no new one any more where it is none.
func (w *phaseWriter) inLine(h *v1alpha1.MeshiHost, now time.Time) bool {
	next := h.DeepCopy()
	syncInRescue(next, w.account, time.Time{})
	return arrivalOver(h, w.account, now) == "" && reflect.DeepEqual(next.Status.Conditions, h.Status.Conditions)
}

// syncInRescue writes a host's condition InRescue: whether its server waits
// in the ISP's rescue system (v1alpha1.RescueState), where its account
// requires that (v1alpha1.RescueRequired). Of any other account's host the
// condition goes, and the phase is what it was without the setting. acct is
// nil for an account that is gone: a host that had the condition keeps it, as
// nobody says that the server need not wait any more.
func syncInRescue(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, now time.Time) {
	switch {
	case acct == nil && v1alpha1.InRescueCondition(h) == nil:
		return
	case acct != nil && !v1alpha1.RescueRequired(acct):
		meta.RemoveStatusCondition(&h.Status.Conditions, v1alpha1.ConditionInRescue)
		return
	}
	state, why := v1alpha1.RescueState(h)
	status := metav1.ConditionFalse
	if state == v1alpha1.InRescueReady {
		status = metav1.ConditionTrue
	}
	setCondition(&h.Status.Conditions, v1alpha1.ConditionInRescue, status, state, why, h.Generation, now)
}
