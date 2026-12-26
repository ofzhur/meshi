// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file says when a decision about the disks of a server runs out that
// waits in the ISP's rescue system, or did: nothing writes to its disks there,
// so that the decision holds on while meshi sees it ready there. It goes by
// what meshi saw, never by what somebody asked for, nor by silence: the
// server's own system may run again and write.

// Ends is when a stored decision about a host's disks runs out, or ran out;
// nil for one that does not. At now it has no end while the server waits ready
// in the rescue system, nor while a move there is under way that began before
// it ran out.
func Ends(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision, now time.Time) *metav1.Time {
	end := lastEnd(h, kept)
	if end == nil {
		return nil
	}
	if w := h.Status.Waiting; w != nil && w.State == v1alpha1.WaitingReady && now.Before(end.Time) {
		return nil
	}
	if op := h.Status.LastOperation; v1alpha1.MovesToRescue(h) && op.StartedAt != nil && op.StartedAt.Before(end) {
		return nil
	}
	return end
}

// lastEnd is when a decision runs out unless meshi finds the server ready in
// the rescue system once more: 30 days after it did so last, or at the end that
// the decision was made with, where that is later. The former counts only where
// the decision held as meshi began to find it there (ReadyFrom): one that had
// run out by then stays run out, whatever the host said of it, as nobody has
// decided since. nil for one that never runs out.
func lastEnd(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision) *metav1.Time {
	w := h.Status.Waiting
	if kept.Expires == nil || w == nil || w.ReadyAt == nil || w.ReadyFrom == nil || !w.ReadyFrom.Before(kept.Expires) {
		return kept.Expires
	}
	if end := metav1.NewTime(w.ReadyAt.Add(v1alpha1.DecisionLife)); kept.Expires.Before(&end) {
		return &end
	}
	return kept.Expires
}

// again is when a decision is to be judged anew at the latest: when it runs
// out, or would if meshi did not find the server ready again until then. nil for
// one that never runs out, or has, and while a move holds it: that ends with a
// reconcile.
func again(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision, now time.Time) *time.Time {
	if end := lastEnd(h, kept); end != nil && now.Before(end.Time) {
		return &end.Time
	}
	return nil
}
