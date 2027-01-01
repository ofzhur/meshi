// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds what a leader does with the operations whose last records the
// database may have lost (docs/design.md, "After a failover"): another server
// took the place of the database's, or a backup of it, without the last changes.
// What the record of such an operation says is older than what happened to the
// server. So nothing goes on from it: the operation ends, and what it may have
// left behind is looked at before anything is said or done.

// Lead is what the leader knows of its own lead (leader.Leader).
type Lead interface {
	// LostAt is when the database has lost its last changes the last time, by
	// its own clock, which may be ahead of any other; the zero time if never.
	LostAt() time.Time
	// Since is when this process took the lead. It knew LostAt by then.
	Since() time.Time
}

// lostPower is how often, at most, the provider is asked for the power of a
// server that answers nothing, while it may go down, or is off: often enough
// for a stretch.
const lostPower = time.Minute

// lostRecord is what an operation of several steps records of its end after the
// database lost changes: in its checkpoint, from the write that ends its forward
// steps on.
type lostRecord struct {
	// At is when the database lost them, to the nanosecond: a later loss than
	// this has the operation begin with this again.
	At time.Time `json:"at"`
	// Since is when that began. Each wait counts from here: what the leader
	// before this one sent last may still be on its way.
	Since metav1.Time `json:"since"`
	// Stale says that the operation has to have ended long before the database
	// lost those changes, as after a restore from a backup: what the server does
	// now has nothing to do with it any more. Only a record of when it began says
	// so. A request may have waited for as long, and begun right before.
	Stale bool `json:"stale,omitempty"`
	// NoStart says that meshi does not start the server where it is off. No
	// record says that the operation ever began, and somebody else may have
	// switched the server off: the request is as old as a stale operation, or its
	// account is paused, so that no sync has told the host's power since.
	NoStart bool `json:"noStart,omitempty"`
	// Same says that the server was seen to run the very start of the rescue
	// system that the record knows. Nothing restarted it since, so that the way
	// back is that of any operation from there on (bootBack).
	Same bool `json:"same,omitempty"`
	// Ran says that a system on the server's disks answered since, WentOff that
	// the provider said since that the server is off.
	Ran     bool `json:"ran,omitempty"`
	WentOff bool `json:"wentOff,omitempty"`
	// PowerAt is when the provider was asked for the power last, and Off for how
	// long it has said that the server is off.
	PowerAt *metav1.Time `json:"powerAt,omitempty"`
	Off     *stretch     `json:"off,omitempty"`
	// SentAt is when the last start of the server was recorded, right before it
	// went out, and Starts how many did.
	SentAt *metav1.Time `json:"sentAt,omitempty"`
	Starts int          `json:"starts,omitempty"`
	// Armed is what the message has to say of an armed rescue system (stillArmed
	// and the like), "" for nothing.
	Armed string `json:"armed,omitempty"`
	// Held says that the server's disks may be read-only in the rescue system that
	// it waits in, for an install that ends: meshi could not take that back.
	Held bool `json:"held,omitempty"`
}

const (
	// stillArmed: the provider did not take the disarming, or did not say whether
	// there is something to disarm.
	stillArmed = "still"
	// armedLeft: one was armed, the record does not say that this operation did
	// it, and meshi left it.
	armedLeft = "left"
	// armedGone: one of those, which meshi has disarmed to start the server from
	// its disks.
	armedGone = "gone"
)

// lostChanges says whether the database may have lost what happened to an
// operation that has not ended, and when it lost it: the operation was asked for
// before that, or up to v1alpha1.LostClocks after it. The time of the request
// decides, and not when the host was written last, as a sync may have done that
// since. The database's clock may be ahead, but nothing that was asked for after
// this process took the lead was lost then.
func (o Options) lostChanges(requestedAt time.Time) (at time.Time, lost bool) {
	lead := o.Lead
	if lead == nil || lead.LostAt().IsZero() {
		return time.Time{}, false
	}
	at = lead.LostAt()
	until := at
	if since := lead.Since(); since.Before(until) {
		until = since
	}
	return at, !requestedAt.After(until.Add(v1alpha1.LostClocks))
}

// lostText is when the database lost changes, as a message says it.
func lostText(at, now time.Time) string {
	at, now = at.UTC(), now.UTC()
	form := "2006-01-02 15:04"
	if at.Format(time.DateOnly) == now.Format(time.DateOnly) {
		form = "15:04"
	}
	return "the database lost its last changes at " + at.Format(form) + " UTC"
}

// repeatableLost says whether an action of one step runs again although the
// database may have lost that it ran, and what was asked for since: every
// repeatable one but those that switch a server on or off. Somebody may have
// switched it the other way since. And where the provider does not know the power of
// a server, a second power-on is a press of the button of one that runs. A give-back
// has several steps, and begins anew: it goes by what it finds, and nothing is erased
// without the order, the record and the look.
func repeatableLost(action string) bool {
	switch action {
	case v1alpha1.ActionPowerOn, v1alpha1.ActionPowerOff, v1alpha1.ActionPowerOffHard:
		return false
	case v1alpha1.ActionGiveBack:
		return true
	}
	return repeatable(action)
}

// endLost ends a request of an action that must not run a second time, after the
// database may have lost that it ran: one of one step at once, and one of several
// steps through its cleanup (beginLost). A server that waited in the rescue system
// may have left that for a power action, and a reset may still be on its way there:
// the host says so, as it does from the start of any (run), and nothing counts it as
// one that waits until somebody has looked. value is the host's operation annotation:
// the request itself, or another or none (lostWithdrawn).
func (r *HostReconciler) endLost(ctx context.Context, h *v1alpha1.MeshiHost, value string, opReq *v1alpha1.OperationRequest, at time.Time) (ctrl.Result, error) {
	if info, _ := lookupAction(opReq.Action); info.MultiStep() {
		return r.beginLost(ctx, h, value, opReq, at)
	}
	var started *metav1.Time
	if last := h.Status.LastOperation; last != nil && last.ID == opReq.ID {
		started = last.StartedAt
	}
	now := r.now()
	out := failed(fmt.Errorf("interrupted: %s; the %s may have reached the provider before that: check the server and ask again if it is still needed",
		lostText(at, now), opReq.Action))
	if v1alpha1.IsPowerAction(opReq.Action) {
		out.mutate = func(h *v1alpha1.MeshiHost) {
			powerTakesOut(h, operationStatus(opReq, v1alpha1.OperationRunning, "", started, nil), now)
		}
	}
	if requestID(value) == opReq.ID {
		return r.finish(ctx, h, value, opReq, started, out)
	}
	// (its own request is gone: another one stays, and runs next)
	_, err := r.finish(ctx, h, "", opReq, started, out)
	return ctrl.Result{RequeueAfter: stepRequeue}, err
}

// lostWithdrawn is the operation that a host says waits, although its request is gone,
// or another one took its place: value is the host's operation annotation. at is when
// the database lost changes, and with them perhaps that the operation had begun: whoever
// withdrew it since could not see that. nil for none, and for one of which that does not
// matter. Where no record says that it waits, the request stays until somebody has
// looked (v1alpha1.OperationRequest.MayHaveBegun).
func (r *HostReconciler) lostWithdrawn(h *v1alpha1.MeshiHost, value string) (opReq *v1alpha1.OperationRequest, at time.Time) {
	last := h.Status.LastOperation
	if last == nil || last.State != v1alpha1.OperationPending || last.ID == requestID(value) || repeatableLost(last.Action) {
		return nil, time.Time{}
	}
	opReq = requestOf(last)
	at, lost := r.Options.lostChanges(opReq.RequestedAt)
	if !lost {
		return nil, time.Time{}
	}
	return opReq, at
}

// lostNew says of a new server that meshi may have begun to move it in the changes that
// the database lost: it came before that, this meshi did not see it come, and its host
// neither says that it waits in the rescue system nor has a move of meshi's own. The
// cleanup of such a move says how it left the server.
func (o Options) lostNew(h *v1alpha1.MeshiHost) bool {
	first := h.Status.FirstSeen
	if !v1alpha1.CameNew(h) || h.Status.Waiting != nil || first == nil || v1alpha1.TakesNew(h) {
		return false
	}
	if _, lost := o.lostChanges(first.Time); !lost {
		return false
	}
	_, seen := o.newcomers.of(h)
	return !seen
}

// leaveLost leaves such a server to a person before anything else is made of its host, as
// a sync does (mark). Whatever else ends that it is a new one, as a day that is over, a
// hold, or a pause of the account, which has no syncs then, would not say that somebody
// has to look which system it runs.
func (r *HostReconciler) leaveLost(ctx context.Context, h *v1alpha1.MeshiHost) error {
	if !r.Options.lostNew(h) {
		return nil
	}
	now := r.now()
	var change phaseChange
	phases := phasesOf(r.Client, h)
	err := patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		if change = (phaseChange{}); !r.Options.lostNew(h) {
			return
		}
		phases.leave(h, r.Options.leftAnew(h, now), now)
		change = phases.setPhase(h, now)
	})
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	recordPhaseEvent(r.Recorder, h, change)
	return nil
}

// lostWay is the part of the checkpoint of an operation of several steps that is
// about the server's way, and how the whole is written down.
func lostWay(op *v1alpha1.OperationStatus) (rec *rescueRecord, whole func() string, err error) {
	if op.Action == v1alpha1.ActionInstall {
		in, err := readInstallRecord(op.Checkpoint)
		if err != nil {
			return nil, nil, err
		}
		return &in.rescueRecord, in.String, nil
	}
	cp, err := readRescueAcquisition(op.Checkpoint)
	if err != nil {
		return nil, nil, err
	}
	return &cp.rescueRecord, cp.String, nil
}

// lostSteps says whether an operation of several steps under way has to end since
// the database may have lost what it did last, and when that was. One that has
// begun with it goes on as it is, until more is lost. An install whose new system
// answered has done all that it does to the server.
func (r *HostReconciler) lostSteps(op *v1alpha1.OperationStatus) (at time.Time, lost bool) {
	var requested time.Time
	if op.RequestedAt != nil {
		requested = op.RequestedAt.Time
	}
	if at, lost = r.Options.lostChanges(requested); !lost {
		return at, false
	}
	if in, err := readInstallRecord(op.Checkpoint); op.Action == v1alpha1.ActionInstall && err == nil && in.verified() {
		return at, false
	}
	rec, _, err := lostWay(op)
	return at, err != nil || rec.Lost == nil || at.After(rec.Lost.At)
}

// beginLost ends the forward steps of an operation that the database may have
// lost the last records of, or its request where no record says that it began: its
// cleanup looks at the server (lostLeave, lostBack), and an install's puts the hold
// back where that shows that it did nothing (stayedThere). The write that says so says
// when the database lost them, so that a meshi that takes the lead after this one
// goes on from there. Until the end nobody knows whether a server that waited in the
// rescue system is there still, and the host says so from here on. A move that meshi
// asked for by itself counts as one that began (v1alpha1.MaxReturns). Where another
// process has gone on meanwhile, this one leaves the operation to it (standAside).
func (r *HostReconciler) beginLost(ctx context.Context, h *v1alpha1.MeshiHost, value string, opReq *v1alpha1.OperationRequest, at time.Time) (ctrl.Result, error) {
	info, _ := lookupAction(opReq.Action)
	was, under := h.Status.LastOperation.DeepCopy(), v1alpha1.StepsActive(h)
	steps := []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack}
	if opReq.Action == v1alpha1.ActionInstall {
		steps = append(steps, v1alpha1.StepRestoreHold)
	}
	if len(stepsTable[opReq.Action].cleanupSteps) == 0 || !info.MultiStep() {
		return r.finishSteps(ctx, h, value, v1alpha1.OperationFailed, "interrupted: "+lostText(at, r.now())+", and "+opReq.Action+" is no action of several steps now; check the server", nil, "unknown action")
	}
	began, paused := under && was.StartedAt != nil, false
	if !began {
		acct := &v1alpha1.MeshiAccount{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}, acct); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("reading the account of %s: %w", h.Name, err)
		}
		paused = acct.Spec.Paused
	}
	own := !began && v1alpha1.IsOwnMove(opReq.Action, opReq.RequestedBy)
	back := own && v1alpha1.IsReturn(opReq.Action, opReq.RequestedBy, opReq.Reason)
	now := metav1.NewTime(r.now())
	msg := fmt.Sprintf("interrupted: %s, and the %s may have gone further before that than its record says", lostText(at, now.Time), opReq.Action)
	begun, taken := false, false
	var change phaseChange
	var waited *v1alpha1.HostWaiting
	phases := phasesOf(r.Client, h)
	err := patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		begun, change, waited = false, phaseChange{}, h.Status.Waiting.DeepCopy()
		op := h.Status.LastOperation
		if taken = !sameRecord(op, was); taken || !under && h.Annotations[v1alpha1.AnnotationOperation] != value {
			return
		}
		if !under {
			if opReq.Action == v1alpha1.ActionAcquireRescue {
				startAcquisition(h, opReq.Action, now.Time)
			}
			op = operationStatus(opReq, v1alpha1.OperationRunning, "", now.DeepCopy(), nil)
		}
		lost := &lostRecord{At: at, Since: now}
		if long := info.Deadline + StartTimeout; began {
			lost.Stale = at.After(op.StartedAt.Add(long))
		} else {
			// (nor does meshi start one that it was to move by itself, and that
			// somebody may have switched off: rescueTrip.isOffText)
			lost.NoStart = paused || own || at.After(opReq.RequestedAt.Add(long))
		}
		if back && h.Status.Waiting != nil {
			h.Status.Waiting.BeginReturn(now)
		}
		cl := &v1alpha1.OperationCleanup{Reason: v1alpha1.CleanupInterrupted, Message: msg, Steps: slices.Clone(steps), StartedAt: now.DeepCopy()}
		if op.Cleanup != nil {
			// (why its forward steps ended holds on; a second loss says so again)
			cl.Reason, cl.Message = op.Cleanup.Reason, truncate(op.Cleanup.Message+"; "+msg, maxForwardMessage)
		}
		op.Checkpoint = lostCheckpoint(h, op, lost)
		if rec, _, err := lostWay(op); err == nil && rec.Waited != nil && h.Status.Waiting != nil && !tookOut(h, op.ID) {
			takenOut(h, op, rec.lostWaitingText(op, "meshi looks which system it runs", now.Time), v1alpha1.WaitingRunsUnknown, now.Time)
		}
		op.Cleanup, op.Step, op.StepStartedAt, op.Progress = cl, steps[0], nil, ""
		h.Status.LastOperation = op
		change = phases.setPhase(h, now.Time)
		h.Status.ObservedGeneration = h.Generation
		begun = true
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if taken {
		return r.standAside(ctx, h), nil
	}
	recordPhaseEvent(r.Recorder, h, change)
	if begun {
		r.tellWaiting(h, waited)
		logf.FromContext(ctx).Info("the database may have lost the last records of the operation: it ends, and its cleanup looks at the server",
			"operation", opReq.ID, "action", opReq.Action, "lostAt", at)
	}
	return ctrl.Result{RequeueAfter: stepRequeue}, nil
}

// lostCheckpoint is the checkpoint with which the cleanup of such an operation
// begins: what the record says of the server before, and nothing of what the
// operation did to it since, which is not known any more. One that cannot be read
// says nothing, as one that is not there; the power and the waiting are then as the
// host has them. After a second loss, what the first one had said of the server's
// start holds on.
func lostCheckpoint(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, lost *lostRecord) string {
	rec, whole, err := lostWay(op)
	if err != nil {
		op = op.DeepCopy()
		op.Checkpoint = ""
		rec, whole, _ = lostWay(op)
	}
	if rec.Rescue == nil {
		rec.Rescue = &install.Checkpoint{Address: h.Status.Addresses.IPv4}
		rec.Power = h.Status.Power
		if v1alpha1.MayBeInRescue(h) {
			rec.Waited = h.Status.Waiting.DeepCopy()
		}
	}
	lost.NoStart = lost.NoStart || rec.Lost != nil && rec.Lost.NoStart
	rec.Lost = lost
	rec.Own, rec.Back, rec.Left, rec.LeftKey, rec.Answered = nil, nil, "", "", nil
	rec.Shown, rec.NotAsked = nil, nil
	return whole()
}

// lostKey is the fingerprint of the account's key, where the record has none.
func lostKey(ctx context.Context, s *stepRun, known string) string {
	if known != "" {
		return known
	}
	_, info, err := sshkey.Load(ctx, s.r.APIReader, s.account)
	if err != nil {
		logf.FromContext(ctx).Info("the account's key could not be read: what runs on the server cannot be asked", "error", oneLine(err.Error()))
		return ""
	}
	return info.Public.SHA256
}

// ends says whether the cleanup of a lost operation goes by what it sees of the
// server alone.
func (l *lostRecord) ends() bool { return l != nil && !l.Same }

// lostOwed is actionCode.owes of an operation that the database lost records of:
// its cleanup watches the server for longer than any other may take, and has to
// start it where it goes off.
func lostOwed(op *v1alpha1.OperationStatus) bool {
	rec, _, err := lostWay(op)
	return err == nil && rec.Lost.ends() && rec.Left == ""
}

// lostLeave is leave-rescue of a lost operation: it disarms the rescue system that
// this operation armed. The record says so from right before that on, once the
// provider had said that nothing is armed. Any other one may be somebody else's, who
// armed it before the operation looked, or since. The provider does not say whose it
// is, so that meshi leaves it, and the message says so. A server that waited in the
// rescue system, or whose disks are half-written since an earlier install (half),
// may still start into the one that was armed for it, and gets the time for that
// before: it is not to start from its disks. In that time ump's rescue system starts as
// well, where an install had it on its way: it is downloaded for minutes before the
// jump. A provider that restarts a server as it disarms it is not asked to. (No server
// waits there, staysThere.) Where the provider does not take it, boot-back does not
// wait for it for long: the server may be off.
func (t *rescueTrip) lostLeave(ctx context.Context, half bool) stepOutcome {
	rec, l, now := t.rec, t.rec.Lost, t.s.r.now()
	done := stepDone(outcome{message: "the rescue system is not armed any more"})
	if l.Stale {
		return done.with(t.checkpoint(), "")
	}
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	m := ispclient.Machine(t.s.host)
	if p.RescueReboots(m) {
		return done.with(t.checkpoint(), "")
	}
	late := passed(&l.Since, backLimit, now)
	if (rec.Waited != nil || half) && !late {
		return t.lookAgain("the server may still start into the rescue system: waiting before that is disarmed")
	}
	own := rec.Rescue.Rescue != nil && rec.Rescue.Rescue.Armed
	armed, err := t.disarm(ctx, p, own)
	switch {
	case err != nil && !late:
		return stepFailed(err)
	case err != nil:
		logf.FromContext(ctx).Info("the rescue system was not disarmed", "error", oneLine(err.Error()))
		l.Armed = stillArmed
	case armed && !own:
		l.Armed = armedLeft
	}
	if l.Armed != "" {
		done = stepDone(outcome{message: l.armedText()})
	}
	return done.with(t.checkpoint(), "")
}

// disarm says whether the provider's rescue system was armed, and disarms it then
// where it may.
func (t *rescueTrip) disarm(ctx context.Context, p *rescueProvider, may bool) (armed bool, err error) {
	m := ispclient.Machine(t.s.host)
	if armed, err = p.RescueEnabled(ctx, m); err == nil && armed && may {
		err = p.DisableRescue(ctx, m)
	}
	if err != nil {
		return armed, t.failed(fmt.Errorf("disarming the rescue system failed: %w", err))
	}
	return armed, nil
}

// armedText is what the message says of an armed rescue system.
func (l *lostRecord) armedText() string {
	switch l.Armed {
	case stillArmed:
		return "the rescue system may still be armed for its next start"
	case armedLeft:
		return "a rescue system is armed for its next start, and meshi left it, for it cannot tell who armed it"
	case armedGone:
		return "a rescue system was armed for that start, nobody knows by whom, and meshi disarmed it"
	}
	return ""
}

// lostBack is boot-back of a lost operation. What was sent to the server is not
// known, so that nothing that cuts off a system goes out: no reset, no shutdown and
// no installer. Only two things bring the server on:
//
//   - It runs the very start of the rescue system that the record knows. Then
//     nothing restarted it since, and the way back to its disks, which a move that
//     was not to leave it there owes it, is the first one.
//   - It is off, and ran before: the operation may have shut it down. It is started
//     once the provider has called it off for backLimit, longer than any start of
//     before may take. Not after an install, which may have left half-written
//     disks, unless the system on them answered since: no installer runs then.
//     And not where nothing says that the operation ever began, and somebody else
//     may have switched the server off (NoStart).
//
// A server that still waits in the rescue system gets its disks back there, which an
// install that keeps the data may have made read-only, whether a record says so or
// not (lostRelease). Nothing jumps to an installer from there any more: lostLeave
// gave that its time.
//
// A server whose own system answers may still be going down. It is watched for as
// long as after any request to shut down. Any other is left as it is, and the
// message, the host's power and status.waiting say how.
func (t *rescueTrip) lostBack(ctx context.Context) stepOutcome {
	rec, l, now := t.rec, t.rec.Lost, t.s.r.now()
	switch {
	case l.Same:
		return t.bootBack(ctx)
	case l.Stale:
		return t.lostLeft(ctx, leftUnseen, nil, "")
	}
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	installs := t.s.action == v1alpha1.ActionInstall
	seen, key := t.lookLost(ctx)
	if seen != systemNone {
		l.Off = nil
	}
	on := provider.PowerOn
	switch {
	case seen == systemNone:
		return t.lostSilent(ctx, p)
	case !passed(&l.Since, resetTakes, now):
		return t.lookAgain("waiting until what was sent to the server before had its time")
	case seen == systemWaited && installs && !t.lostRelease(ctx) && !passed(&l.Since, lostWatch(installs), now):
		return t.lookAgain("the server waits in the rescue system, and its disks may be read-only there: meshi tries again to change that")
	case seen == systemWaited:
		return t.lostLeft(ctx, leftWaits, key, on)
	case seen == systemInRescue && !installs && rec.Waited == nil && t.sameStart(key) && thenOf(t.s.op()) == v1alpha1.ThenBack:
		l.Same = true
		rec.Rescue.HostKeys.Rescue = nonEmpty(rec.Rescue.HostKeys.Rescue, hostKeyLine(key))
		rec.Asked, rec.ResetAt = true, ptrTime(nonZero(rec.ResetAt, now))
		if sh := rec.Shut; sh != nil {
			sh.Restarted, sh.OffAgain, sh.Silent = true, false, false
		}
		return t.bootBack(ctx)
	case seen == systemInRescue:
		return t.lostLeft(ctx, leftRescue, key, on)
	case seen == systemDisks:
		l.Ran = true
		switch {
		case l.WentOff:
			return t.lostLeft(ctx, leftUp, nil, on)
		case rec.Power == v1alpha1.PowerOff && !installs:
			return t.lostLeft(ctx, leftOn, nil, on)
		case passed(&l.Since, lostWatch(installs), now):
			return t.lostLeft(ctx, leftRuns, nil, on)
		}
	case passed(&l.Since, lostWatch(installs), now):
		return t.lostLeft(ctx, leftOther, nil, on)
	}
	return t.lookAgain(l.watching())
}

// madeReady says whether the rescue system that the server waited in is one that
// meshi had made ready for it: the provider's. One that an install left it in is not.
func (rec *rescueRecord) madeReady() bool { return rec.Waited != nil && rec.Waited.MadeReady() }

// stayedThere says of a lost operation that it did nothing to the server, which still
// runs the very start of the provider's rescue system that it waited in before. Each
// way to an installer leaves that system: a jump into ump's, or a reset.
func (rec *rescueRecord) stayedThere() bool {
	return rec.Lost.ends() && rec.Left == leftWaits && rec.madeReady()
}

// lostRelease takes back what an install may have done to the disks of a server that
// waits on (holdDisks); false where that did not go through.
func (t *rescueTrip) lostRelease(ctx context.Context) bool {
	l := t.rec.Lost
	if !t.rec.madeReady() {
		return true
	}
	h := t.s.host.DeepCopy()
	h.Status.Waiting = t.rec.Waited.DeepCopy()
	released, err := t.s.releaseOn(ctx, h)
	l.Held = !released || err != nil
	return !l.Held
}

// watching is the progress line while nothing is decided.
func (l *lostRecord) watching() string {
	text := "nobody knows what the server was told to do last: meshi watches it"
	if l.NoStart {
		return text
	}
	return text + ", and starts it again if it goes off"
}

// lostWatch is for how long a server is watched that may be going down: as after a
// request to shut down (watchLimit); after an install, whose host stays held for a
// person, for as long as a system may take to go down.
func lostWatch(installs bool) time.Duration {
	if installs {
		return shutLimit
	}
	return watchLimit
}

// nonZero is at, or def where it is nil.
func nonZero(at *metav1.Time, def time.Time) time.Time {
	if at == nil {
		return def
	}
	return at.Time
}

// lostSilent is lostBack for a server that shows nothing: the provider says
// whether it is on.
func (t *rescueTrip) lostSilent(ctx context.Context, p *rescueProvider) stepOutcome {
	rec, l, now := t.rec, t.rec.Lost, t.s.r.now()
	installs := t.s.action == v1alpha1.ActionInstall
	often := lostPower
	if l.Off == nil && passed(&l.Since, backLimit, now) {
		often = slowLook
	}
	if !passed(l.PowerAt, often, now) {
		return t.lookAgain("")
	}
	l.PowerAt = ptrTime(now)
	state, err := t.power(ctx, p)
	if err != nil {
		return stepFailed(err)
	}
	off := state == provider.PowerOff
	l.Off, l.WentOff = l.Off.next(off, now), l.WentOff || off
	switch {
	case !off && l.SentAt != nil && passed(l.SentAt, backLimit, now):
		return t.lostLeft(ctx, leftQuiet, nil, state)
	case !off && passed(&l.Since, lostWatch(installs), now):
		if state != provider.PowerOn {
			return t.lostLeft(ctx, leftMaybeOff, nil, state)
		}
		return t.lostLeft(ctx, leftSilent, nil, state)
	case !off:
		return t.lookAgain(l.watching())
	case !l.Off.lasted(backLimit):
		return t.lookAgain("the server is off: meshi waits whether a start is on its way")
	case rec.Waited != nil, l.Starts > moreStarts, installs && !l.Ran:
		return t.lostLeft(ctx, leftOff, nil, state)
	case rec.Power == v1alpha1.PowerOff && !l.Ran:
		return t.lostLeft(ctx, leftAsBefore, nil, state)
	case l.NoStart:
		return t.lostLeft(ctx, leftOff, nil, state)
	}
	return t.lostStart(ctx, p)
}

// lostStart starts the server from its disks, and records that before. It would
// start into a rescue system that is still armed, whoever armed that.
func (t *rescueTrip) lostStart(ctx context.Context, p *rescueProvider) stepOutcome {
	l, before := t.rec.Lost, t.rec.Lost.SentAt
	if l.Armed == stillArmed || l.Armed == armedLeft {
		switch armed, err := t.disarm(ctx, p, true); {
		case err != nil && l.Armed == armedLeft:
			return stepFailed(err)
		case err != nil: // (it was asked for backLimit)
		case armed && l.Armed == armedLeft:
			l.Armed = armedGone
		default:
			l.Armed = ""
		}
	}
	l.SentAt, l.Off = ptrTime(t.s.r.now()), nil
	l.Starts++
	if err := t.save(ctx, "starting the server from its disks"); err != nil {
		return stepFailed(err)
	}
	err := p.PowerOn(ctx, ispclient.Machine(t.s.host))
	switch {
	case err == nil || errors.Is(err, provider.ErrActionAccepted):
		return t.lookAgain("the server was off, and starts from its disks")
	case refusedByProvider(err):
		l.SentAt = before
		l.Starts--
		return stepFailed(errors.Join(t.failed(fmt.Errorf("starting the server failed: %w", err)), t.save(ctx, "")))
	}
	return t.lookAgain(fmt.Sprintf("the provider did not say whether it took the start of the server (%s); meshi looks at it", oneLine(err.Error())))
}

// lookLost is look for a lost operation, with the host key that tells. What the
// record does not know was perhaps started since: a key is that of the rescue
// system or of the server's own only where it is known as such, or where the system
// says itself what it runs from. ump's rescue system counts as one.
func (t *rescueTrip) lookLost(ctx context.Context) (rescueSystem, ssh.PublicKey) {
	t.at = sightSilent
	if port := t.ownPort(); port != rescuePort {
		if key := t.hostKeyAt(ctx, port); key != nil {
			return systemDisks, key // no rescue system answers there
		}
	}
	keys, _ := t.hostKeys(ctx, nil)
	own := t.ownKeys()
	for _, key := range keys {
		switch {
		case t.rec.waitedIn(key):
			return systemWaited, key
		case slices.Contains(own, ssh.FingerprintSHA256(key)):
			return systemDisks, key
		case t.sameStart(key):
			return systemInRescue, key
		}
	}
	if len(keys) == 0 {
		if t.at == sightOpen || t.at == sightRefused {
			return systemUnknown, nil
		}
		return systemNone, nil
	}
	switch t.runsFrom(ctx, keys[0]) {
	case install.RootInMemory:
		return systemInRescue, keys[0]
	case install.RootOnDisk:
		return systemDisks, keys[0]
	}
	return systemUnknown, keys[0]
}

// sameStart says whether a host key is that of the start of the provider's rescue
// system that the record knows: each start makes another one, and what the provider
// reports of one that it armed is good for one start.
func (t *rescueTrip) sameStart(key ssh.PublicKey) bool {
	known := parseHostKey(t.rec.Rescue.HostKeys.Rescue)
	return known != nil && sameKey(known, key) || t.reported(key)
}

// How the cleanup of a lost operation leaves a server (rescueRecord.Left), beside
// what shutdown.go and install_keep.go have.
const (
	// leftAsBefore: it is off, and was before.
	leftAsBefore = "as-before"
	// leftUnseen: nobody looked at it.
	leftUnseen = "unseen"
)

// lostLeft ends lostBack: how is how the server is left, key the host key that
// told, and state the power that is known of it, "" for none. Since lostLeave has
// looked, the server may have started into the rescue system that was armed.
func (t *rescueTrip) lostLeft(ctx context.Context, how string, key ssh.PublicKey, state provider.PowerState) stepOutcome {
	rec := t.rec
	rec.Left = how
	if key != nil && how == leftRescue {
		rec.LeftKey = hostKeyLine(key)
	}
	if l := rec.Lost; l.Armed == stillArmed || l.Armed == armedLeft {
		if p, err := t.provider(ctx); err == nil {
			if armed, err := t.disarm(ctx, p, false); err == nil && !armed {
				l.Armed = ""
			}
		}
	}
	done := outcome{message: rec.lostNote(t.s.action)}
	if state != "" {
		done.mutate = func(h *v1alpha1.MeshiHost) { notePower(h, state) }
	}
	return stepDone(done).with(t.checkpoint(), "")
}

// lostNote is what the message of a lost operation says of the server.
func (rec *rescueRecord) lostNote(action string) string {
	note := rec.lostLeftText(action)
	switch {
	case action != v1alpha1.ActionInstall:
	case rec.stayedThere():
		note += ", and nothing was written to its disks"
		if rec.Lost.Held {
			note += "; they may be read-only there until it restarts"
		}
	default:
		note += "; the installer may have written to its disks: look at the server, then install again, or release it; until then the host stays held"
	}
	return joinNotes(note, rec.Lost.armedText())
}

// lostLeftText is how the server is, as lostNote says it.
func (rec *rescueRecord) lostLeftText(action string) string {
	switch installs := action == v1alpha1.ActionInstall; rec.Left {
	case leftWaits:
		return leftText(leftWaits)
	case leftRescue:
		if installs {
			return "the server runs a rescue system, and an installer may be at work there"
		}
		return "the server runs a rescue system, and meshi did not restart it: " + notReadyThere
	case leftOn:
		return "the server was off before, and its own system runs now"
	case leftRuns:
		if installs {
			return "the server runs a system from its disks, and was not seen to go off"
		}
		return "the server's own system runs, and was not seen to go off: whoever shuts it down now starts it as well"
	case leftUp:
		return leftText(leftUp)
	case leftQuiet:
		return "the server was started, and does not answer yet"
	case leftAsBefore:
		return "the server is off, as it was before"
	case leftOff:
		return "the server is off, and meshi did not start it: look at it before you switch it on"
	case leftSilent:
		return "the server is on and answers nothing: look at it at its provider"
	case leftMaybeOff:
		return leftText(leftMaybeOff)
	case leftOther:
		return "the server runs a system that meshi does not know" + lookAtIt
	}
	return "nobody has looked at the server since: look at it at its provider"
}

// endLostWaiting writes what a lost operation leaves in status.waiting: a rescue
// system that the server was found in and that nobody made ready, or that it may be
// in. key is the fingerprint of the account's key that it lets in. goesOn says that the
// next install goes on in that system, where this one may have written.
func (rec *rescueRecord) endLostWaiting(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, key string, goesOn bool, now time.Time) {
	runs, says := v1alpha1.WaitingRunsUnknown, rec.lostLeftText(op.Action)
	switch rec.Left {
	case leftWaits:
		if h.Status.Waiting != nil {
			rec.stillWaits(h, op, now)
		}
		return
	case leftRescue:
		if runs = v1alpha1.WaitingRunsRescue; goesOn {
			runs, says = "", "its disks may be half-written"
		}
	case leftOn, leftRuns, leftUp, leftOff, leftAsBefore:
		runs = ""
	}
	if h.Status.Waiting == nil && runs == "" {
		return
	}
	w := h.Status.Waiting.DeepCopy()
	if w == nil {
		w = &v1alpha1.HostWaiting{Since: metav1.NewTime(now)}
	}
	w.State, w.Runs, w.By, w.OperationID = v1alpha1.WaitingNotThere, runs, op.RequestedBy, op.ID
	w.Message, w.Clean, w.WentOff = rec.lostWaitingText(op, says, now), nil, rec.Left == leftOff
	switch was := rec.Waited; {
	case goesOn:
		// (as after any install that failed while it wrote: a look must not take ump's
		// rescue system for the one that the server was left in)
	case rec.madeReady() && (rec.Left == leftSilent || rec.Left == leftMaybeOff || rec.Left == leftUnseen):
		// (nobody saw another system: a look may find it where it waited)
		w.Address, w.HostKey, w.Key, w.ReadyAt, w.ReadyFrom = was.Address, was.HostKey, was.Key, was.ReadyAt.DeepCopy(), was.ReadyFrom.DeepCopy()
	default:
		w.Address, w.HostKey, w.Key = nonEmpty(rec.Rescue.Address, nonEmpty(w.Address, h.Status.Addresses.IPv4)), rec.LeftKey, key
		w.ReadyAt, w.ReadyFrom = nil, nil
		if rec.Left == leftRescue && len(w.HostKey) > v1alpha1.MaxWaitingHostKey {
			w.HostKey = ""
		}
	}
	if keys := rec.lostOwnKeys(); len(keys) > 0 {
		w.OwnKeys = keys
	}
	changeWaiting(h, w, op, now)
}

// lostWaitingText is what status.waiting says of a server during a lost operation, and
// after it.
func (rec *rescueRecord) lostWaitingText(op *v1alpha1.OperationStatus, says string, now time.Time) string {
	return fmt.Sprintf("%s while the %s ran that %s asked for: %s", lostText(rec.Lost.At, now), op.Action, v1alpha1.PersonText(op.RequestedBy), says)
}

// lostOwnKeys are the fingerprints of the host keys of the server's own system that
// the record has.
func (rec *rescueRecord) lostOwnKeys() []string {
	if rec.Shut == nil || rec.Shut.Unplaced {
		return nil
	}
	return rec.Shut.OwnKeys
}

// endLostInstall is endInstall for one that the database lost records of. One that did
// nothing to the server (stayedThere) leaves the host as it was, and a new server a new
// one. Any other marks it as one whose disks may be half-written: nothing starts the
// server from them then, a look from before says nothing of them (v1alpha1.HalfWritten,
// hostdisks.InstalledSince), and the account's rule frees them no more. Where this one
// kept the data and its record has it at the installer, in the rescue system that the
// server runs still, the next one goes on there (goOn), and the host says what it says
// after any install that failed while it wrote.
func (rec *installRecord) endLostInstall(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
	if !rec.stayedThere() {
		rec.markLost(h, op, now)
		newNoMore(h, now)
	}
	goesOn := rec.keeps() && rec.mayHaveWritten() && rec.Left == leftRescue && rec.LeftKey != "" && rec.LeftKey == rec.Rescue.HostKeys.Image
	rec.endLostWaiting(h, op, rec.Key, goesOn, now)
}

// markLost has the host's status.installs name a lost install, where its record went.
func (rec *installRecord) markLost(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
	id := cutBytes(op.ID, 64)
	if hasInstall(h, id) {
		return // (endInstall ends it)
	}
	appendInstall(h, v1alpha1.HostInstall{
		OperationID:   id,
		Profile:       op.Params[v1alpha1.ParamProfile],
		ProfileSource: v1alpha1.ProfileSourceOf(op.Params),
		Hostname:      op.Params[v1alpha1.ParamHostname],
		Way:           rec.Way,
		Kept:          rec.Kept,
		Decision:      rec.Decision,
		By:            cutBytes(op.RequestedBy, 256),
		StartedAt:     ptrTime(now),
		State:         v1alpha1.InstallRunning,
	})
}

// knowDisks reads what check finds of the server's disks for a lost install whose record
// does not have it: whether an earlier one may have left them half-written, and which way
// this one was to go, from the decision that it names. PrevHold is what held the host
// before it.
func (rec *installRecord) knowDisks(ctx context.Context, s *stepRun) error {
	if rec.Way != "" {
		return nil
	}
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil {
		return err
	}
	w := writtenBy(d)
	// (writeLost puts this install in the place of the earlier one there)
	rec.Earlier = rec.Earlier || heldHalfWritten(s.host, rec.PrevHold) || w != "" && w != cutBytes(s.id, 64) && !installSucceeded(s.host, w)
	if d == nil || d.Spec.Decision == nil || d.Spec.Decision.Hash != s.params()[v1alpha1.ParamDecision] {
		return nil
	}
	if decision, err := hostdisks.ReadDecision(d.Spec.Decision); err == nil {
		rec.Way, rec.Decision, rec.Kept = decision.Way, d.Spec.Decision.Hash, keptBy(decision)
	}
	return nil
}

// writeLost writes that a lost install may have written to the disks (status.written),
// where that write itself was lost: with what the record has of them, or with nothing.
// Without it nothing says so once the host is released, and a look that found empty
// disks counts again. As in take-decision, it takes the place of an earlier install there
// and on the decision, and with what that one wrote to where the record has nothing: the
// next install with that decision goes on from there. What it took the place of is
// recorded first, for restore-hold: an install that did nothing to the server wrote
// nothing.
//
// For an install that keeps the data it is written only where the record has the disks,
// and its decision is there. Without them the next one with that decision finds other
// disks than somebody decided about, and once the old root is gone nobody can decide to
// keep the data any more.
func (rec *installRecord) writeLost(ctx context.Context, s *stepRun) error {
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil || d == nil || writtenBy(d) == cutBytes(s.id, 64) {
		return err
	}
	w, dec, prev := rec.writes(), d.Spec.Decision, d.Status.Written.DeepCopy()
	if rec.keeps() && (rec.Rescue.Written() == nil || dec == nil || dec.Hash != rec.Decision) {
		return nil
	}
	if prev != nil {
		rec.PrevWritten = prev
		if dec != nil && dec.UsedBy != s.id {
			rec.PrevUsedBy = dec.UsedBy
		}
		if err := s.record(ctx, rec.String(), "recording that the install may have written to the disks"); err != nil {
			return err
		}
	}
	if prev != nil && rec.PrevUsedBy == prev.OperationID {
		err := patchMeta(ctx, s.disks(), d, true, func(d *v1alpha1.MeshiHostDisks) {
			if dec := d.Spec.Decision; dec != nil && dec.UsedBy == rec.PrevUsedBy {
				dec.UsedBy = s.id
			}
		})
		if err != nil {
			return fmt.Errorf("marking the decision about the disks failed: %w", err)
		}
		if w == nil {
			w = writtenOf(prev)
		}
	}
	if w == nil {
		w = &umpdisks.Written{}
	}
	return s.r.writeWritten(ctx, s, d, rec, w)
}

// holdLost holds the host of a lost install for it, where nothing else does: the
// record of the hold may be gone. What held it before is recorded first, for
// restore-hold. The hold stands beside a claim, whoever has that: without it nothing
// says that the server may be half written.
func (rec *installRecord) holdLost(ctx context.Context, s *stepRun) error {
	if holdsFor(s.host, s.id) {
		return nil
	}
	rec.PrevHold = s.host.Spec.Hold.DeepCopy()
	if err := s.record(ctx, rec.String(), "holding the host: the install may have written to its disks"); err != nil {
		return err
	}
	op, now, taken := s.op(), s.r.now(), false
	err := changeHold(ctx, s.r.patcher(), s.host, func(h *v1alpha1.MeshiHost) {
		if taken = !s.holds(h); taken || v1alpha1.LeftAlone(h) {
			return
		}
		h.Spec.Hold = &v1alpha1.HostHold{
			Reason:      v1alpha1.HoldInstall,
			OperationID: cutBytes(s.id, v1alpha1.MaxHoldOperationID),
			By:          cutBytes(op.RequestedBy, v1alpha1.MaxHoldBy),
			At:          ptrTime(now),
		}
	})
	if err != nil {
		return fmt.Errorf("holding the host failed: %w", err)
	}
	if taken {
		return errTaken
	}
	return nil
}
