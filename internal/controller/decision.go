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
	"strings"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// This file holds what the host controller makes of the decision about a
// server's disks (docs/hosts.md, "What happens to a server's disks"): a
// person writes it to spec.decision of the host's MeshiHostDisks through
// the API; the controller checks it against every look, and writes to the
// host what it says: the condition DisksFree, where the decision is in
// status.disks, and the host's history. It starts nothing.

// diskNews is what the host's status is to say of its disks after a look,
// or after what is kept of them was read.
type diskNews struct {
	// summary is the summary of the survey, with why the last look failed.
	summary *v1alpha1.HostDisks
	// disks is the host's MeshiHostDisks as written or read; nil without
	// one.
	disks *v1alpha1.MeshiHostDisks
	// changed are the differences a look found against the decision, when
	// they are news: none was found for this survey before.
	changed []string
}

// apply writes the news to the host's status: the summary, with where the
// decision is and the gate kept, then the decision's verdict (noteDisks).
// It may run more than once, on fresh copies.
func (n *diskNews) apply(h *v1alpha1.MeshiHost, now time.Time) {
	if n == nil || n.summary == nil {
		return
	}
	out := n.summary.DeepCopy()
	if prev := h.Status.Disks; prev != nil {
		out.Decision, out.Way, out.By, out.DecidedAt, out.Gate = prev.Decision, prev.Way, prev.By, prev.DecidedAt.DeepCopy(), prev.Gate
	}
	h.Status.Disks = out
	noteDisks(h, n.disks, now, n.changed)
}

// noteDisks writes what the host's MeshiHostDisks says of the decision to
// the host's status: the condition DisksFree, where the decision is in
// status.disks, and in the history a decision that was made or taken
// back, that ran out, or that a look found changed (changed, from
// checkLook; without it, the differences of the check that d keeps). d is
// nil without a MeshiHostDisks. A new server is left to a person where the decision
// of the account's rule does not hold any more (leaveDecided). A look that found empty
// disks goes from status.disks once an install wrote to them (hostdisks.WrittenOver),
// but for why the last look failed. It may run more than once, on fresh copies: what it
// records it records once.
func noteDisks(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, now time.Time, changed []string) {
	leaveDecided(h, d, now)
	v := hostdisks.Free(h, d, now)
	setCondition(&h.Status.Conditions, v1alpha1.ConditionDisksFree, v.Status, v.Reason, v.Message, h.Generation, now)
	prev := h.Status.Disks
	if prev == nil {
		if v.State == v1alpha1.DecisionNone {
			return
		}
		prev = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked}
		h.Status.Disks = prev
	}
	if hostdisks.WrittenOver(h, d) {
		*prev = v1alpha1.HostDisks{
			Word: v1alpha1.DisksNotLooked, Reason: cmp.Or(prev.Reason, hostdisks.WrittenSince),
			Decision: prev.Decision, Way: prev.Way, By: prev.By, DecidedAt: prev.DecidedAt, Gate: prev.Gate,
		}
	}
	at := metav1.NewTime(now)
	var entries []v1alpha1.HistoryEntry
	switch {
	case v.At != nil && (prev.DecidedAt == nil || !prev.DecidedAt.Equal(v.At) || prev.By != truncate(v.By, maxHistoryBy) || prev.Way != v.Way):
		entries = append(entries, v1alpha1.HistoryEntry{
			Time: *v.At, Type: v1alpha1.HistoryDisksDecided, By: truncate(v.By, maxHistoryBy), Message: truncate(v.Words, maxHistoryMessage),
		})
	case v.At == nil && v.Problem == "" && prev.DecidedAt != nil:
		entries = append(entries, v1alpha1.HistoryEntry{Time: at, Type: v1alpha1.HistoryDisksDecisionRemoved})
	}
	if v.State == v1alpha1.DecisionChanged && len(changed) == 0 && d != nil && d.Spec.Decision != nil {
		// a look whose host write failed, or that meshi stopped after, left
		// its check without the host's word of it; the look that runs again
		// finds the same and calls it no news
		if last := d.Status.LastCheck; last != nil && last.Result == v1alpha1.DiskCheckDifferent && last.Decision == d.Spec.Decision.Hash {
			changed = last.Differences
		}
	}
	if len(changed) > 0 && v.State == v1alpha1.DecisionChanged {
		if words := truncate(changedWords(changed), maxHistoryMessage); !toldSince(h, v1alpha1.HistoryDisksChanged, words, v.At) {
			entries = append(entries, v1alpha1.HistoryEntry{Time: at, Type: v1alpha1.HistoryDisksChanged, Message: words})
		}
	}
	if v.State == v1alpha1.DecisionRunOut && prev.Decision != v1alpha1.DecisionRunOut {
		entries = append(entries, v1alpha1.HistoryEntry{Time: at, Type: v1alpha1.HistoryDisksRunOut, Message: v.Message})
	}
	if len(entries) > 0 {
		seedHistory(h)
		v1alpha1.AppendHistory(h, entries...)
	}
	prev.Decision, prev.Way, prev.By = v.State, v.Way, truncate(v.By, maxHistoryBy)
	prev.DecidedAt = v.At
	if v.State == v1alpha1.DecisionNone {
		// as a meshi before decisions wrote it: an upgrade changes nothing
		prev.Decision, prev.Way, prev.By, prev.DecidedAt = "", "", "", nil
	}
}

// toldSince says whether the host's history has an entry of typ with
// message since the decision made at since: a look that finds again what
// an earlier one found under the same decision (a volume mounted, then
// not, then again) is no news. The same survey checked against the same
// decision has the same words.
func toldSince(h *v1alpha1.MeshiHost, typ, message string, since *metav1.Time) bool {
	for _, e := range h.Status.History {
		if e.Type == typ && e.Message == message && (since == nil || !e.Time.Before(since)) {
			return true
		}
	}
	return false
}

// changedWords are the differences of a check in one line.
func changedWords(changed []string) string {
	parts := make([]string, 0, len(changed))
	for _, c := range changed {
		parts = append(parts, strings.TrimSuffix(c, "."))
	}
	return strings.Join(parts, "; ")
}

// checkLook compares a look (survey, kept as kept) with the decision in
// d's spec: the check that status.lastCheck keeps, and the differences
// when they are news (none were found for this survey and this decision
// before). Without a decision it compares the look with the one before
// (before, nil without one), so that a person who decides from the
// earlier one learns what came since; nil when there is nothing to
// compare. Where the decision's install did not go through, what that one
// wrote is no difference (hostdisks.LeftBy), nor is the rescue system that it
// left the server in.
func checkLook(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, before, survey *umpdisks.Survey, kept *v1alpha1.DiskSurvey, operationID string) (*v1alpha1.DiskCheck, []string) {
	check := &v1alpha1.DiskCheck{OperationID: operationID, At: kept.At, Survey: kept.Hash, Result: v1alpha1.DiskCheckSame}
	if dec := d.Spec.Decision; dec != nil {
		check.Decision = dec.Hash
		decision, err := hostdisks.ReadDecision(dec)
		if err != nil {
			check.Result, check.Differences = v1alpha1.DiskCheckRefused, []string{hostdisks.Differences([]umpdisks.Difference{{Text: "the decision cannot be read: " + err.Error()}})[0]}
			return check, nil
		}
		var half *umpdisks.Written
		if w := hostdisks.LeftBy(h, d); w != nil {
			half, survey = writtenOf(w), withoutRescue(survey)
		}
		check.Differences = hostdisks.Differences(decision.Check(survey, half))
		if len(check.Differences) == 0 {
			return check, nil
		}
		check.Result = v1alpha1.DiskCheckDifferent
		last := d.Status.LastCheck
		if last != nil && last.Result == v1alpha1.DiskCheckDifferent && last.Decision == check.Decision && last.Survey == check.Survey {
			return check, nil
		}
		return check, slices.Clone(check.Differences)
	}
	if before == nil {
		return nil, nil
	}
	if before.Hash() != survey.Hash() {
		if check.Differences = hostdisks.Differences(hostdisks.Compare(before, survey)); len(check.Differences) > 0 {
			check.Result = v1alpha1.DiskCheckDifferent
		}
	}
	return check, nil
}

// withoutRescue is a look without the rescue system that it was made in, where the
// login took that one for the server's own: it is named as the system that runs, and
// its root is on none of the disks, so that it counts as one that uses all of them.
func withoutRescue(survey *umpdisks.Survey) *umpdisks.Survey {
	if !survey.InMemory {
		return survey
	}
	out := *survey
	out.Systems = slices.DeleteFunc(slices.Clone(survey.Systems), func(y umpdisks.System) bool { return y.Running && y.Root == "" })
	return &out
}

// due is when the host's decision is to be judged again, from now: when it runs
// out, or would if meshi did not see the server ready in the rescue system
// until then (Verdict.Again); zero when it does not, or has.
func due(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, now time.Time) time.Duration {
	v := hostdisks.Free(h, d, now)
	if v.Again == nil {
		return 0
	}
	// a second late, so that the reconcile finds it run out
	return v.Again.Sub(now) + time.Second
}

// keepsElsewhere lets a write of a host's status through that changes whether an
// install can start in the rescue system that the server is in, where its data is
// to be kept: the condition DisksFree says that (hostdisks.Free), and the loop that
// looks at servers which wait, and the listing, write what they found without the
// decision. While an operation is asked for, its own end brings the reconcile.
func keepsElsewhere() predicate.Funcs {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		was, old := e.ObjectOld.(*v1alpha1.MeshiHost)
		is, ok := e.ObjectNew.(*v1alpha1.MeshiHost)
		if !old || !ok || is.Annotations[v1alpha1.AnnotationOperation] != "" {
			return false
		}
		c := v1alpha1.DisksFreeCondition(is)
		return c != nil && c.Reason == v1alpha1.DisksFreeKeepsData &&
			(v1alpha1.StillInRescue(was) != v1alpha1.StillInRescue(is) || v1alpha1.WaitingKeepWhy(was, false) != v1alpha1.WaitingKeepWhy(is, false))
	}}
}

// disksChanged asks for a reconcile of the host of a MeshiHostDisks whose
// spec changed (a decision made or taken back), that was made with a
// decision (the API's decision without a look, on a host that had no
// object), or that was deleted while its host is there; and of a
// MeshiHostDisks without its host (withoutHost). Status writes are the
// controller's own: the look that wrote one writes the host too, and the
// objects its looks make have no decision.
func (r *HostReconciler) disksChanged() handler.TypedEventHandler[client.Object, reconcile.Request] {
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if d, ok := e.Object.(*v1alpha1.MeshiHostDisks); ok && d.Spec.Decision != nil {
				q.Add(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(e.Object)})
				return
			}
			for _, req := range r.withoutHost(ctx, e.Object) {
				q.Add(req)
			}
		},
		UpdateFunc: func(_ context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() {
				q.Add(reconcile.Request{NamespacedName: types.NamespacedName{Namespace: e.ObjectNew.GetNamespace(), Name: e.ObjectNew.GetName()}})
			}
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if r.ofLiveHost(ctx, e.Object) {
				q.Add(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(e.Object)})
			}
		},
	}
}

// ofLiveHost says whether a MeshiHostDisks belongs to the host of its name
// that the cache has: the host's condition DisksFree is to forget it once
// it is gone. One of a host that went before, which a look deletes, says
// nothing of the host there now.
func (r *HostReconciler) ofLiveHost(ctx context.Context, o client.Object) bool {
	var h v1alpha1.MeshiHost
	if err := r.Get(ctx, client.ObjectKeyFromObject(o), &h); err != nil {
		return false
	}
	return metav1.IsControlledBy(o, &h)
}

// decideOnRelease does what a release asks of the decision about the
// disks: with disks=ask (the default) it takes the decision away, so that
// whoever uses the server next decides again; with disks=free it writes
// one that erases everything on the disks as the last look found them and
// frees the server for others. A host without a look gets none, nor does one
// whose empty disks an install wrote to since: nobody saw what would be lost;
// nor does one whose data a person decided to keep. On a host that a cluster
// claimed neither is done: what is on its disks is the cluster's.
// It returns the host's MeshiHostDisks as it is then; nil without one.
func (r *HostReconciler) decideOnRelease(ctx context.Context, h *v1alpha1.MeshiHost, opReq *v1alpha1.OperationRequest) (*v1alpha1.MeshiHostDisks, error) {
	if why := v1alpha1.ClaimedRefusal(h); why != "" {
		return nil, errors.New(why)
	}
	how := opReq.Params[v1alpha1.ParamDisks]
	d, err := r.hostDisks(ctx, h)
	if err != nil {
		return nil, err
	}
	// A host that nobody holds can be claimed at any time, and the claim is
	// not on the object that is written here: so it is looked for before each
	// write.
	claimed := ""
	unclaimed := r.disksPatcher(h, func(h *v1alpha1.MeshiHost) bool {
		claimed = v1alpha1.ClaimedRefusal(h)
		return claimed == "" && runs(h, opReq.ID)
	})
	if how != v1alpha1.ReleaseFree {
		if d == nil || d.Spec.Decision == nil {
			return d, nil
		}
		var gone *v1alpha1.DiskDecision
		err := patchMeta(ctx, unclaimed, d, true, func(d *v1alpha1.MeshiHostDisks) {
			gone = d.Spec.Decision.DeepCopy()
			d.Spec.Decision = nil
		})
		switch {
		case claimed != "":
			return nil, errors.New(claimed)
		case apierrors.IsNotFound(err):
			return nil, nil
		case err != nil:
			return nil, fmt.Errorf("taking the decision about the disks back failed: %w", err)
		}
		if gone != nil {
			r.auditDecision(ctx, h, audit.DisksDecisionRemoved, gone, opReq)
		}
		return d, nil
	}
	forOwn := fmt.Errorf("a server whose data is kept is not for others: take the decision about the disks of %s back first, or release it with disks=ask", v1alpha1.Title(h))
	if d != nil && hostdisks.KeptForOwn(d.Spec.Decision) {
		return nil, forOwn
	}
	if hostdisks.WrittenOver(h, d) {
		return nil, errors.New(v1alpha1.WrittenReleaseText(h))
	}
	var survey *umpdisks.Survey
	if d != nil {
		survey, _ = hostdisks.Decode(d.Status.Survey)
	}
	if survey == nil {
		return nil, fmt.Errorf("nobody has looked at the disks of %s: look at it first, or release it with disks=ask", v1alpha1.Title(h))
	}
	decision, plan := hostdisks.Make(survey, umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowListed}, umpdisks.Machine{})
	if decision == nil {
		why := "ump made none"
		if len(plan.Problems) > 0 {
			why = plan.Problems[0].Text
		}
		return nil, fmt.Errorf("no decision to erase the disks of %s can be made: %s", v1alpha1.Title(h), why)
	}
	text, err := hostdisks.Text(decision)
	if err != nil {
		return nil, err
	}
	now := r.now()
	kept := &v1alpha1.DiskDecision{
		Text: text, Hash: decision.Hash(), Survey: d.Status.Survey.Hash, Free: true, Source: v1alpha1.DecisionByRelease,
		By: cutBytes(opReq.RequestedBy, v1alpha1.MaxDecisionBy), At: metav1.NewTime(now), Expires: hostdisks.Expires(decision, now),
	}
	lookedAgain, keptSince := false, false
	err = patchMeta(ctx, unclaimed, d, true, func(d *v1alpha1.MeshiHostDisks) {
		// the decision is of the survey that was read: a look that came
		// in between found what nobody saw; and a person may have decided
		// in between to keep the data
		lookedAgain = d.Status.Survey == nil || d.Status.Survey.Hash != kept.Survey
		if keptSince = hostdisks.KeptForOwn(d.Spec.Decision); !lookedAgain && !keptSince {
			d.Spec.Decision = kept.DeepCopy()
		}
	})
	switch {
	case claimed != "":
		return nil, errors.New(claimed)
	case err != nil:
		return nil, fmt.Errorf("writing the decision about the disks failed: %w", err)
	case keptSince:
		return nil, forOwn
	case lookedAgain:
		return nil, fmt.Errorf("%s was looked at again while it was released: release it again", v1alpha1.Title(h))
	}
	r.auditDecision(ctx, h, audit.DisksDecided, kept, opReq)
	logf.FromContext(ctx).Info("released with the disks free", "decision", kept.Hash)
	return d, nil
}

// auditDecision records a decision about the disks that a release wrote
// or took back, with the details of the API's events of a person's
// (hostdisks.AuditDetails), and the operation and who asked for it. The
// actor is the host controller, as for the operation's own event: a
// release asked for with kubectl has no other.
func (r *HostReconciler) auditDecision(ctx context.Context, h *v1alpha1.MeshiHost, event string, kept *v1alpha1.DiskDecision, opReq *v1alpha1.OperationRequest) {
	details := hostdisks.AuditDetails(kept)
	details["operationID"], details["requestedBy"] = opReq.ID, opReq.RequestedBy
	r.Options.Audit.Record(ctx, audit.Event{
		Event:   event,
		Outcome: audit.Success,
		Actor:   audit.SystemActor(auditActor),
		Target:  &audit.Target{Kind: "MeshiHost", Namespace: h.Namespace, Name: h.Name},
		Details: details,
	})
}
