// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ofzhur/ump/pkg/provider"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// An operation of several steps (an action whose table entry has more
// than one step) runs one step per reconcile. run records it Running
// with its first step; each step records its start before its side
// effect (stepRun.record) and ends with the next step, done, a look
// again or an error. Between steps the controller requeues itself
// (status writes start no reconcile), so a worker runs a step, never a
// wait. When the forward steps end without success (an error, the
// deadline or a step's limit, a cancel, an archive, an interrupted
// step), the action's cleanup runs its steps the same way, within
// CleanupTimeout; the operation then ends Failed. Every decision reads
// the host past the cache.

// requestID is the ID of the request an operation annotation holds; ""
// for none, "?" for one whose ID cannot be read.
func requestID(value string) string {
	if value == "" {
		return ""
	}
	var raw struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(value), &raw); err != nil || raw.ID == "" {
		return "?"
	}
	return raw.ID
}

// freshHost reads a host past the cache, into a new object.
func (r *HostReconciler) freshHost(ctx context.Context, key types.NamespacedName) (*v1alpha1.MeshiHost, error) {
	var h v1alpha1.MeshiHost
	if err := r.APIReader.Get(ctx, key, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

// startSteps starts an operation of several steps: Running, startedAt,
// its first step and the request's params and force, in one write, unless
// the request was withdrawn or replaced meanwhile or the host archived;
// then its first step runs. A host claimed meanwhile is refused as in run,
// on the copy the write is locked to. So is a move of meshi's own that is not its to
// make any more (ownMoveStays); a move back that begins counts, however it ends. Where
// another process began the operation, or ended it, since decided was the host's last
// one, this one does not (standAside).
func (r *HostReconciler) startSteps(ctx context.Context, h *v1alpha1.MeshiHost, value string, opReq *v1alpha1.OperationRequest, info v1alpha1.ActionInfo, decided *v1alpha1.OperationStatus) (ctrl.Result, error) {
	started := metav1.NewTime(r.now())
	var change phaseChange
	began, taken := false, false
	var refused error
	phases := phasesOf(r.Client, h)
	own, back, stays := v1alpha1.IsOwnMove(opReq.Action, opReq.RequestedBy), v1alpha1.IsReturn(opReq.Action, opReq.RequestedBy, opReq.Reason), ""
	if own {
		phases = phasesOf(r.APIReader, h) // (the account as it is now)
	}
	err := patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		began, taken, refused, stays = false, false, nil, ""
		if h.Annotations[v1alpha1.AnnotationOperation] != value || isArchived(h) {
			return
		}
		if taken = !sameRecord(h.Status.LastOperation, decided); taken {
			return
		}
		if own {
			if stays = r.ownMoveStays(h, phases.account, opReq.Reason, opReq.ID, started.Time); stays != "" {
				return
			}
		}
		if back {
			h.Status.Waiting.BeginReturn(started)
		}
		if refused = hostRefuses(h, opReq, info, started.Time); refused != nil {
			return
		}
		if opReq.Action == v1alpha1.ActionAcquireRescue {
			startAcquisition(h, opReq.Action, started.Time)
		}
		op := operationStatus(opReq, v1alpha1.OperationRunning, "", &started, nil)
		op.Step = info.Steps[0].Name
		h.Status.LastOperation = op
		change = phases.setPhase(h, started.Time)
		h.Status.ObservedGeneration = h.Generation
		began = true
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if refused != nil {
		return r.finish(ctx, h, value, opReq, nil, failed(refused))
	}
	if stays != "" {
		return r.endOwn(ctx, h, value, opReq, failed(errors.New(stays)))
	}
	if taken {
		return r.standAside(ctx, h), nil
	}
	if back && began {
		r.Options.returns.begins(client.ObjectKeyFromObject(h), started.Time)
	}
	if !began {
		// the change of the annotation or the archive brings its own
		// reconcile
		return ctrl.Result{}, nil
	}
	recordPhaseEvent(r.Recorder, h, change)
	logf.FromContext(ctx).Info("running the operation", "operation", opReq.ID, "action", opReq.Action, "steps", len(info.Steps))
	r.event(h, nil, corev1.EventTypeNormal, EventOperationStarted, opReq.Action, "%s requested by %s", opReq.Action, requester(opReq))
	return r.runSteps(ctx, h, value)
}

// runSteps runs the next step of an operation of several steps under way
// (v1alpha1.StepsActive(h)), forward or cleanup. h is fresh; value is its
// operation annotation: the operation's own request, another, or none.
func (r *HostReconciler) runSteps(ctx context.Context, h *v1alpha1.MeshiHost, value string) (ctrl.Result, error) {
	switch taken, err := r.keepPhase(ctx, h); {
	case apierrors.IsNotFound(err):
		return ctrl.Result{}, nil
	case err != nil:
		return ctrl.Result{}, err
	case taken:
		return r.standAside(ctx, h), nil
	}
	// h may be newer now (the API server's answer)
	value = h.Annotations[v1alpha1.AnnotationOperation]
	op := h.Status.LastOperation
	if !v1alpha1.StepsActive(h) {
		return ctrl.Result{RequeueAfter: stepRequeue}, nil
	}
	ctx = logf.IntoContext(ctx, logf.FromContext(ctx).WithValues("operation", op.ID, "action", op.Action, "step", op.Step))
	if at, lost := r.lostSteps(op); lost && op.Action == v1alpha1.ActionGiveBack {
		// the next try begins anew: it looks at everything itself, and starts the
		// server into a fresh rescue system, which ends an erase that runs
		return r.finishSteps(ctx, h, value, v1alpha1.OperationFailed, "interrupted: "+lostText(at, r.now()), nil, "did not start")
	} else if lost {
		return r.beginLost(ctx, h, value, requestOf(op), at)
	}
	info, known := lookupAction(op.Action)
	code, coded := stepsTable[op.Action]
	if !known || !info.MultiStep() || !coded {
		msg := fmt.Sprintf("interrupted: meshi stopped during %s of %s, and %s is no action of several steps now; check the server", op.Step, op.Action, op.Action)
		if op.Cleanup != nil {
			msg = fmt.Sprintf("%s; cleanup did not finish at %s (%s is no action of several steps now); see troubleshooting", op.Cleanup.Message, op.Step, op.Action)
		}
		return r.finishSteps(ctx, h, value, v1alpha1.OperationFailed, msg, nil, "unknown action")
	}
	acctKey := types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
	acct := &v1alpha1.MeshiAccount{}
	if err := r.Get(ctx, acctKey, acct); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("reading meshiaccount %s: %w", acctKey, err)
		}
		acct = nil
	}
	if op.Cleanup != nil {
		return r.runCleanupStep(ctx, h, value, info, code, acct, acctKey)
	}
	return r.runForwardStep(ctx, h, value, info, code, acct, acctKey)
}

// keepPhase keeps the phase of a host whose operation of several steps
// is under way current, as syncPhase does for the others: its spec may
// change meanwhile (maintenance, an archive with kubectl). An archived
// host loses its account's owner reference; its cleanup still reads the
// account. Each of the two writes may bring a copy with the record of another
// process that has gone on with the operation meanwhile, or with the next one:
// taken says so. This process would take that for the record of one that stopped.
func (r *HostReconciler) keepPhase(ctx context.Context, h *v1alpha1.MeshiHost) (taken bool, err error) {
	found := h.Status.LastOperation.DeepCopy()
	if isArchived(h) && accountOwned(h) {
		if err := r.disown(ctx, h); err != nil {
			return false, err
		}
	}
	phases := phasesOf(r.Client, h)
	if err := phases.read(ctx); err != nil {
		return false, err
	}
	if taken = !sameRecord(h.Status.LastOperation, found); taken || v1alpha1.ComputePhase(h) == h.Status.Phase && h.Status.ObservedGeneration == h.Generation && phases.inLine(h, r.now()) {
		return taken, nil
	}
	var change phaseChange
	err = patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		change = phaseChange{}
		if taken = !sameRecord(h.Status.LastOperation, found); taken {
			return
		}
		change = phases.setPhase(h, r.now())
		h.Status.ObservedGeneration = h.Generation
	})
	if err != nil {
		return false, err
	}
	recordPhaseEvent(r.Recorder, h, change)
	return taken, nil
}

// forwardEnded says why the forward steps of the operation under way
// end before their next step: its request was removed or replaced
// (Cancelled), or the host was archived (Archived); "" when they go on.
func forwardEnded(h *v1alpha1.MeshiHost, value string) (v1alpha1.CleanupReason, string) {
	op := h.Status.LastOperation
	switch id := requestID(value); {
	case id == "":
		return v1alpha1.CleanupCancelled, fmt.Sprintf("cancelled: the request was removed while %s ran", op.Action)
	case id == "?":
		return v1alpha1.CleanupCancelled, fmt.Sprintf("cancelled: the request was replaced by another request while %s ran", op.Action)
	case id != op.ID:
		return v1alpha1.CleanupCancelled, fmt.Sprintf("cancelled: the request was replaced by request %s while %s ran", id, op.Action)
	case isArchived(h):
		return v1alpha1.CleanupArchived, fmt.Sprintf("archived: the host was archived while %s ran", op.Action)
	}
	return "", ""
}

// runForwardStep runs the current forward step, or ends the forward
// steps when they cannot go on.
func (r *HostReconciler) runForwardStep(ctx context.Context, h *v1alpha1.MeshiHost, value string, info v1alpha1.ActionInfo, code actionCode, acct *v1alpha1.MeshiAccount, acctKey types.NamespacedName) (ctrl.Result, error) {
	op := h.Status.LastOperation
	step, action := op.Step, op.Action
	s := r.stepRun(h, acct)
	end := func(reason v1alpha1.CleanupReason, format string, args ...any) (ctrl.Result, error) {
		return r.endForward(ctx, s, value, info, code, reason, fmt.Sprintf(format, args...))
	}
	sc, coded := code.steps[step]
	limits, inTable := info.Step(step)
	if !coded || !inTable || sc.run == nil {
		return end(v1alpha1.CleanupInterrupted, "interrupted: %s has no step %s now (meshi changed while it ran)", action, step)
	}
	if reason, msg := forwardEnded(h, value); reason != "" {
		return end(reason, "%s", msg)
	}
	if acct == nil {
		return end(v1alpha1.CleanupFailed, "meshiaccount %s does not exist", acctKey)
	}
	if s.resumed && sc.resume == resumeNone {
		return end(v1alpha1.CleanupInterrupted, "interrupted: meshi stopped during %s of %s, after it may have reached the ISP", step, action)
	}
	if op.StartedAt != nil && !r.now().Before(op.StartedAt.Add(info.Deadline)) {
		text := fmt.Sprintf("%s did not finish within %s", action, info.Deadline)
		if op.StepStartedAt == nil && op.Progress == rateLimitText(op) {
			text += ": the ISP takes no more requests for now, for its rate limit"
		}
		return end(v1alpha1.CleanupTimedOut, "%s", text)
	}

	if v1alpha1.IsOwnMove(action, op.RequestedBy) {
		s.guard, s.accounts = r.ownGuard(ctx, op.Reason, op.ID), r.APIReader
	}
	limit := sc.limitOf(op, limits.Timeout())
	stepCtx, cancel := context.WithTimeout(ctx, limit)
	s.stop = cancel
	out, verdict := stepOutcome{}, checkNotDone
	if s.resumed && sc.resume == resumeCheck && sc.check != nil {
		out, verdict = sc.check(stepCtx, s)
	}
	if verdict == checkNotDone {
		out = sc.run(stepCtx, s)
	}
	timedOut := errors.Is(stepCtx.Err(), context.DeadlineExceeded)
	cancel()
	if ctx.Err() != nil {
		// the manager stops: the record stays, and the next leader
		// resumes the step by its rule
		return ctrl.Result{}, ctx.Err()
	}
	if s.taken || errors.Is(out.err, errTaken) {
		return r.standAside(ctx, s.host), nil
	}
	if s.refused != nil && out.err != nil {
		out.err = s.refused // (and not that its context ended)
	}
	if verdict == checkUnknown {
		return end(v1alpha1.CleanupInterrupted, "interrupted: meshi stopped during %s of %s, after it may have reached the ISP, and its check cannot tell whether it went through", step, action)
	}
	switch {
	case out.err != nil && errors.Is(out.err, errGaveUp):
		// cancelled, archived or changed meanwhile: the next reconcile
		// reads what happened
		return ctrl.Result{RequeueAfter: stepRequeue}, nil
	case out.err != nil && isCheckpointError(out.err):
		return end(v1alpha1.CleanupFailed, "%v", out.err)
	case out.err != nil && timedOut:
		return end(v1alpha1.CleanupTimedOut, "%s of %s did not finish within %s: %v", step, action, limit, out.err)
	case out.err != nil && refusedForRateLimit(out.err):
		return r.stepRateLimited(ctx, s)
	case out.err != nil && worded(out.err) != "":
		return end(v1alpha1.CleanupFailed, "%s", worded(out.err))
	case out.err != nil:
		return end(v1alpha1.CleanupFailed, "%s of %s failed: %v", step, action, out.err)
	case out.after > 0:
		if sc.resume == resumeNone {
			return end(v1alpha1.CleanupFailed, "%s of %s looked again, which a step that cannot be resumed may not", step, action)
		}
		return r.stepAgain(ctx, s, out)
	case out.next != "":
		if _, ok := info.Step(out.next); !ok {
			return end(v1alpha1.CleanupFailed, "%s of %s named %q as the next step, which %s does not have", step, action, truncate(out.next, 64), action)
		}
		return r.stepTo(ctx, s, out, out.next)
	case out.done != nil:
		return r.finishStepsDone(ctx, s, value, out)
	}
	return end(v1alpha1.CleanupFailed, "%s of %s ended without saying how it went", step, action)
}

// refusedForRateLimit says whether a provider refused a step's request
// for its rate limit: nothing happened, so the step may run again. An
// action the provider accepted before the limit hit is no refusal.
func refusedForRateLimit(err error) bool {
	return isRateLimited(err) && !errors.Is(err, provider.ErrActionAccepted)
}

func isCheckpointError(err error) bool {
	var ce *checkpointError
	return errors.As(err, &ce)
}

// worded is the whole message of a step's error that says it all itself
// (endMessage); "" for another error.
func worded(err error) string {
	var em *endMessage
	if errors.As(err, &em) {
		return em.text
	}
	return ""
}

// maxForwardMessage is the longest message of why the forward steps of an
// operation ended. An error in it may quote an ISP or a server at any
// length; how the cleanup went follows it in the operation's message, which
// takes 4 KiB.
const maxForwardMessage = 3 << 10

// endForward ends the forward steps of an operation that did not
// succeed: the action's cleanup says from the record which cleanup steps
// run, and the operation goes on with the first; without any, it ends
// at once.
func (r *HostReconciler) endForward(ctx context.Context, s *stepRun, value string, info v1alpha1.ActionInfo, code actionCode, reason v1alpha1.CleanupReason, msg string) (ctrl.Result, error) {
	if !s.holds(s.host) {
		return r.standAside(ctx, s.host), nil
	}
	msg = truncate(msg, maxForwardMessage)
	op := s.host.Status.LastOperation
	var steps []string
	if code.cleanup != nil {
		steps = code.cleanup(op.DeepCopy())
	}
	if len(steps) > v1alpha1.MaxCleanupSteps {
		return r.finishRun(ctx, s, value, v1alpha1.OperationFailed, fmt.Sprintf(
			"%s; cleanup did not start: %s asked for %d cleanup steps, more than %d; see troubleshooting", msg, op.Action, len(steps), v1alpha1.MaxCleanupSteps), nil, "did not start")
	}
	for _, step := range steps {
		if _, ok := info.CleanupStep(step); !ok || code.cleanupSteps[step].run == nil {
			return r.finishRun(ctx, s, value, v1alpha1.OperationFailed, fmt.Sprintf(
				"%s; cleanup did not start: %s has no cleanup step %q; see troubleshooting", msg, op.Action, truncate(step, 64)), nil, "did not start")
		}
	}
	now := metav1.NewTime(r.now())
	if len(steps) == 0 {
		// nothing to undo: the record says why the forward steps ended
		cl := &v1alpha1.OperationCleanup{Reason: reason, Message: msg, StartedAt: now.DeepCopy()}
		return r.finishRun(ctx, s, value, v1alpha1.OperationFailed, msg+"; cleanup: done", &outcome{mutate: func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation.Cleanup = cl.DeepCopy()
		}}, "done")
	}
	var change phaseChange
	phases := phasesOf(r.Client, s.host)
	begun, err := s.write(ctx, phases.with(r.patcher()), s.host, func(h *v1alpha1.MeshiHost) {
		op := h.Status.LastOperation
		op.Cleanup = &v1alpha1.OperationCleanup{Reason: reason, Message: msg, Steps: slices.Clone(steps), StartedAt: now.DeepCopy()}
		op.Step, op.StepStartedAt, op.Progress = steps[0], nil, ""
		change = phases.setPhase(h, now.Time)
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !begun {
		return r.standAside(ctx, s.host), nil
	}
	recordPhaseEvent(r.Recorder, s.host, change)
	logf.FromContext(ctx).Info("the operation's forward steps ended; it cleans up", "reason", reason, "message", msg, "cleanup", steps)
	return ctrl.Result{RequeueAfter: stepRequeue}, nil
}

// cleanupAway is how long after the last run of a cleanup step meshi counts as
// having been away: more than any wait between two runs.
const cleanupAway = 2 * RateLimitDelay

// cleanupRuns holds, in memory only, since when this meshi runs the cleanup of
// each host's operation.
type cleanupRuns struct {
	mu sync.Mutex
	of map[types.NamespacedName]cleanupRun
}

// cleanupRun is that of one operation: since is the first run after meshi was
// away, or the first of all, and last the last one.
type cleanupRun struct {
	id          string
	since, last time.Time
}

// since notes a run now, and says since when this meshi runs that cleanup.
func (c *cleanupRuns) since(key types.NamespacedName, id string, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	run, ok := c.of[key]
	if !ok || run.id != id || now.Sub(run.last) > cleanupAway {
		run = cleanupRun{id: id, since: now}
	}
	run.last = now
	c.of[key] = run
	return run.since
}

// forget drops the run of an operation that ended.
func (c *cleanupRuns) forget(key types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.of, key)
}

// outOfTime says whether the cleanup of a host's operation has had its time
// (cleanupTimeout). Where the server is owed a start, meshi goes on for
// CleanupTimeout once it is back, however long it was away: the server may have
// gone off meanwhile, and nobody has asked for its start yet.
func (r *HostReconciler) outOfTime(h *v1alpha1.MeshiHost, code actionCode) bool {
	op, now := h.Status.LastOperation, r.now()
	since := r.Options.cleanups.since(client.ObjectKeyFromObject(h), op.ID, now)
	limit := code.cleanupTimeout(op)
	if op.Cleanup.StartedAt == nil || now.Before(op.Cleanup.StartedAt.Add(limit)) {
		return false
	}
	return limit != StartTimeout || !now.Before(since.Add(CleanupTimeout))
}

// runCleanupStep runs the current cleanup step, or ends the operation
// when its cleanup cannot go on: the account is gone, its time passed
// (outOfTime), or the step cannot be resumed.
func (r *HostReconciler) runCleanupStep(ctx context.Context, h *v1alpha1.MeshiHost, value string, info v1alpha1.ActionInfo, code actionCode, acct *v1alpha1.MeshiAccount, acctKey types.NamespacedName) (ctrl.Result, error) {
	op := h.Status.LastOperation
	cl, step, action := op.Cleanup, op.Step, op.Action
	sc, coded := code.cleanupSteps[step]
	limits, inTable := info.CleanupStep(step)
	idx := slices.Index(cl.Steps, step)
	s := r.stepRun(h, acct)
	unfinished := func(format string, args ...any) (ctrl.Result, error) {
		leaves := sc.leaves
		if leaves == "" {
			leaves = "what it was to undo may be left as it is"
		}
		return r.finishRun(ctx, s, value, v1alpha1.OperationFailed, fmt.Sprintf("%s; cleanup did not finish at %s (%s): %s; see troubleshooting",
			cl.Message, step, fmt.Sprintf(format, args...), leaves), nil, "did not finish at "+step)
	}
	switch {
	case idx < 0 || !coded || !inTable || sc.run == nil:
		return unfinished("%s has no cleanup step %s now", action, step)
	case acct == nil:
		return unfinished("meshiaccount %s does not exist", acctKey)
	case r.outOfTime(h, code):
		return unfinished("the cleanup did not finish within %s", code.cleanupTimeout(op))
	}
	limit := limits.Timeout()
	stepCtx, cancel := context.WithTimeout(ctx, limit)
	s.stop = cancel
	out, verdict := stepOutcome{}, checkNotDone
	if s.resumed && sc.resume == resumeCheck && sc.check != nil {
		out, verdict = sc.check(stepCtx, s)
	}
	if verdict == checkNotDone {
		out = sc.run(stepCtx, s)
	}
	timedOut := errors.Is(stepCtx.Err(), context.DeadlineExceeded)
	cancel()
	if ctx.Err() != nil {
		return ctrl.Result{}, ctx.Err()
	}
	if s.taken || errors.Is(out.err, errTaken) {
		return r.standAside(ctx, s.host), nil
	}
	if verdict == checkUnknown {
		return unfinished("meshi cannot tell whether it went through")
	}
	switch {
	case out.err != nil && errors.Is(out.err, errGaveUp):
		return ctrl.Result{RequeueAfter: stepRequeue}, nil
	case out.err != nil && isCheckpointError(out.err):
		return unfinished("%v", out.err)
	case out.err != nil && !timedOut && refusedForRateLimit(out.err):
		return r.stepRateLimited(ctx, s)
	case out.err != nil:
		// tried again after a while, until CleanupTimeout or StartTimeout
		retry := max(CleanupRetry, out.after)
		if cl.StartedAt != nil && !r.now().Before(cl.StartedAt.Add(CleanupTimeout)) {
			retry = RateLimitDelay // for hours, perhaps: the account has other servers to ask for
		}
		msg := truncate(out.err.Error(), maxForwardMessage)
		why := fmt.Sprintf("%s failed: %s", step, msg)
		if timedOut {
			why = fmt.Sprintf("%s did not finish within %s: %s", step, limit, msg)
		}
		logf.FromContext(ctx).Info("a cleanup step failed; it runs again", "error", msg, "retryIn", retry)
		return r.stepAgain(ctx, s, stepAgain(retry).withProgress(fmt.Sprintf("%s; it runs again in %s", why, retry), out.checkpoint))
	case out.after > 0:
		return r.stepAgain(ctx, s, out)
	case out.next != "":
		return unfinished("%s named a next step; cleanup steps run in the order the cleanup gave", step)
	case out.done != nil:
		if idx+1 < len(cl.Steps) {
			return r.stepTo(ctx, s, out, cl.Steps[idx+1])
		}
		if op := s.op(); out.checkpoint != nil && s.holds(s.host) {
			// the message says how this step left things too
			op.Checkpoint = *out.checkpoint
			s.marks = append(s.marks, markOf(op))
			out.recordsLast()
		}
		return r.finishRun(ctx, s, value, v1alpha1.OperationFailed, cl.Message+"; cleanup: done", out.done, "done")
	}
	return unfinished("%s ended without saying how it went", step)
}

// recordsLast has the write that ends the operation begin with the checkpoint of
// its last step, for what the action records then (actionEnds.record): also on
// the fresh copy that a conflict brings.
func (o stepOutcome) recordsLast() {
	mutate := o.done.mutate
	o.done.mutate = func(h *v1alpha1.MeshiHost) {
		h.Status.LastOperation.Checkpoint = *o.checkpoint
		if mutate != nil {
			mutate(h)
		}
	}
}

// withProgress sets the progress line, and the checkpoint when given.
func (o stepOutcome) withProgress(progress string, checkpoint *string) stepOutcome {
	o.progress, o.checkpoint = progress, checkpoint
	return o
}

// stepEnd writes the end of a run of a step: mutate on the operation's
// record, the checkpoint and progress line out has and what it found, while
// the run holds the operation. It says whether it wrote.
func (r *HostReconciler) stepEnd(ctx context.Context, s *stepRun, out stepOutcome, mutate func(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus)) (bool, error) {
	if out.checkpoint != nil && len(*out.checkpoint) > MaxCheckpoint {
		return false, &checkpointError{step: s.step}
	}
	var change phaseChange
	var waited *v1alpha1.HostWaiting
	phases := phasesOf(r.Client, s.host)
	wrote, err := s.write(ctx, phases.with(r.patcher()), s.host, func(h *v1alpha1.MeshiHost) {
		waited = h.Status.Waiting.DeepCopy()
		op := h.Status.LastOperation
		if out.checkpoint != nil {
			op.Checkpoint = *out.checkpoint
		}
		if out.progress != "" {
			op.Progress = cutProgress(out.progress)
		}
		if out.mutate != nil {
			out.mutate(h)
		}
		if mutate != nil {
			mutate(h, op)
		}
		change = phases.setPhase(h, r.now())
	})
	if err == nil && wrote {
		recordPhaseEvent(r.Recorder, s.host, change)
		r.tellWaiting(s.host, waited)
	}
	return wrote, err
}

// stepTo moves the operation on to step (a forward step's next, or the
// next cleanup step): stepStartedAt goes, and a reconcile comes back in
// stepRequeue.
func (r *HostReconciler) stepTo(ctx context.Context, s *stepRun, out stepOutcome, step string) (ctrl.Result, error) {
	var mutate func(*v1alpha1.MeshiHost)
	if out.done != nil {
		mutate = out.done.mutate
	}
	wrote, err := r.stepEnd(ctx, s, out, func(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus) {
		if mutate != nil {
			mutate(h)
		}
		op.Step, op.StepStartedAt = step, nil
	})
	if err != nil {
		return r.stepEndFailed(ctx, s, err)
	}
	if !wrote {
		return r.standAside(ctx, s.host), nil
	}
	return ctrl.Result{RequeueAfter: stepRequeue}, nil
}

// stepAgain records a step that looks again after out.after:
// stepStartedAt stays, so that the next run resumes it by its rule.
func (r *HostReconciler) stepAgain(ctx context.Context, s *stepRun, out stepOutcome) (ctrl.Result, error) {
	if out.checkpoint != nil || out.progress != "" || out.mutate != nil {
		wrote, err := r.stepEnd(ctx, s, out, nil)
		if err != nil {
			return r.stepEndFailed(ctx, s, err)
		}
		if !wrote {
			return r.standAside(ctx, s.host), nil
		}
	}
	return ctrl.Result{RequeueAfter: out.after}, nil
}

// stepRateLimited records a step the provider refused for its rate
// limit: nothing happened, so stepStartedAt goes and the step runs again
// after RateLimitDelay. The operation stays Running, its startedAt and
// deadline as they were.
func (r *HostReconciler) stepRateLimited(ctx context.Context, s *stepRun) (ctrl.Result, error) {
	msg := rateLimitText(s.op())
	wrote, err := r.stepEnd(ctx, s, stepOutcome{progress: msg}, func(_ *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus) {
		op.StepStartedAt = nil
	})
	if err != nil {
		return r.stepEndFailed(ctx, s, err)
	}
	if !wrote {
		return r.standAside(ctx, s.host), nil
	}
	r.event(s.host, nil, corev1.EventTypeNormal, EventOperationWaiting, s.action, "%s waits: %s", s.action, msg)
	return ctrl.Result{RequeueAfter: RateLimitDelay}, nil
}

// rateLimitText is the progress of an operation whose step the provider refused
// for its rate limit. A person who sees a server that is off reads why.
func rateLimitText(op *v1alpha1.OperationStatus) string {
	if owes := stepsTable[op.Action].owes; owes != nil {
		if _, off := owes(op); off {
			return "it is off: the ISP takes no requests now; meshi starts it as soon as it does"
		}
	}
	return fmt.Sprintf("%s hit the provider's rate limit; it runs again in %s", op.Step, RateLimitDelay)
}

// stepEndFailed handles a step's end that could not be written: a
// checkpoint too large ends the forward steps or the cleanup, and a host that
// is gone has nothing left to do; any other error is the API server's, and the
// reconcile tries again.
func (r *HostReconciler) stepEndFailed(ctx context.Context, s *stepRun, err error) (ctrl.Result, error) {
	if !isCheckpointError(err) {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	h := s.host
	info, _ := lookupAction(s.action)
	code := stepsTable[s.action]
	if s.cleaning {
		op := h.Status.LastOperation
		return r.finishRun(ctx, s, h.Annotations[v1alpha1.AnnotationOperation], v1alpha1.OperationFailed, fmt.Sprintf(
			"%s; cleanup did not finish at %s (%v): %s; see troubleshooting", op.Cleanup.Message, s.step, err, code.cleanupSteps[s.step].leaves), nil, "did not finish at "+s.step)
	}
	return r.endForward(ctx, s, h.Annotations[v1alpha1.AnnotationOperation], info, code, v1alpha1.CleanupFailed, err.Error())
}

// finishStepsDone ends an operation whose last forward step said done:
// Succeeded.
func (r *HostReconciler) finishStepsDone(ctx context.Context, s *stepRun, value string, out stepOutcome) (ctrl.Result, error) {
	if out.checkpoint != nil || out.progress != "" {
		if _, err := r.stepEnd(ctx, s, stepOutcome{progress: out.progress}, nil); err != nil {
			return r.stepEndFailed(ctx, s, err)
		}
	}
	if out.checkpoint != nil {
		out.recordsLast()
	}
	return r.finishRun(ctx, s, value, v1alpha1.OperationSucceeded, out.done.message, out.done, "")
}

// finishSteps is finishRun for an operation whose step does not run: h has it.
func (r *HostReconciler) finishSteps(ctx context.Context, h *v1alpha1.MeshiHost, value string, state v1alpha1.OperationState, msg string, done *outcome, cleanup string) (ctrl.Result, error) {
	return r.finishRun(ctx, r.stepRun(h, nil), value, state, msg, done, cleanup)
}

// finishRun ends an operation of several steps, from the run of its last step,
// or leaves it to another process that has it (standAside): its state and
// message, done's status change, the history entry, events and the audit event,
// as for any operation that ends; stepStartedAt, the checkpoint and the progress
// line go, the step it ended at, the steps that started and its cleanup stay.
// An acquire-rescue writes the record of the acquisition and the Acquired
// condition too (endAcquisition), in the same write as the phase; one that was
// cancelled, and cleaned up, leaves a server that was there before to a person
// again (waitAgain). The host's
// own login goes first where the operation took away the system that it was
// to: a restart of meshi after that finds the operation as it is, and ends
// it. That of a host that was archived meanwhile stays until the operation
// has ended (tidyLogin), since its port tells the old system: without it, a
// last step that runs again would take a server that runs for one that does
// not answer, and reset it. Its request is removed if it is still there, then
// the machine configuration of an install; another request, which waited for it,
// runs next. cleanup says how the cleanup went, for the audit log ("" for none).
func (r *HostReconciler) finishRun(ctx context.Context, s *stepRun, value string, state v1alpha1.OperationState, msg string, done *outcome, cleanup string) (ctrl.Result, error) {
	h := s.host
	if !s.holds(h) {
		return r.standAside(ctx, h), nil
	}
	op0 := h.Status.LastOperation
	acquiring, enabled := op0.Action == v1alpha1.ActionAcquireRescue, false
	var acct *v1alpha1.MeshiAccount
	if acquiring {
		var err error
		if acct, enabled, err = r.acquisitionEnabled(ctx, h); err != nil {
			return ctrl.Result{}, err
		}
	}
	now := metav1.NewTime(r.now())
	ends := stepsTable[op0.Action].ends
	var details map[string]string
	if ends != nil {
		if ends.over != nil && s.cleaning {
			if rest, ok := strings.CutPrefix(msg, op0.Cleanup.Message); ok {
				msg = ends.over(op0.Cleanup.Message) + rest
			}
		}
		if note := ends.note; note != nil && state == v1alpha1.OperationFailed {
			if n := note(op0); n != "" {
				msg += "; " + n
			}
		}
		if ends.audit != nil {
			details = ends.audit(op0)
		}
	}
	if h.Spec.Login != nil && ends != nil && ends.systemGone != nil && ends.systemGone(op0) {
		removed, err := r.removeLogin(ctx, h, "the operation took its system away", s.holds)
		if err != nil {
			return ctrl.Result{}, err
		}
		if removed {
			if details == nil {
				details = map[string]string{}
			}
			details["login"] = "removed"
		}
	}
	msg = truncate(msg, 4096)
	var change phaseChange
	var ended *v1alpha1.OperationStatus
	var waited *v1alpha1.HostWaiting
	recorded := false
	p, before := r.patcher(), h
	if done != nil && done.strict != "" {
		// the write changes h also where the API server refuses it
		p, before = strictly(p), h.DeepCopy()
	}
	phases := phasesOf(r.Client, h)
	held, err := s.write(ctx, phases.with(p), h, func(h *v1alpha1.MeshiHost) {
		waited = h.Status.Waiting.DeepCopy()
		if done != nil && done.mutate != nil {
			done.mutate(h)
		}
		op := h.Status.LastOperation
		op.State, op.Message, op.FinishedAt = state, msg, now.DeepCopy()
		if ends != nil && ends.record != nil {
			ends.record(h, op, now.Time)
		}
		// the progress line told where it was going; the message says how
		// it ended
		op.StepStartedAt, op.Checkpoint, op.Progress = nil, "", ""
		if acquiring {
			var checks []v1alpha1.AcquisitionCheck
			if done != nil {
				checks = done.checks
			}
			endAcquisition(h, op, checks, enabled, now.Time)
			if acct != nil && cancelled(op) && cleanup == "done" {
				waitAgain(h, acct, r.Options, now.Time)
			}
		}
		seedHistory(h)
		recorded = recordOperation(h, requestOf(op), state, msg, now.Time)
		change = phases.setPhase(h, now.Time)
		h.Status.ObservedGeneration = h.Generation
		ended = op.DeepCopy()
	})
	if done != nil && done.strict != "" && unknownField(err) {
		info, _ := lookupAction(op0.Action)
		s.host = before
		return r.endForward(ctx, s, value, info, stepsTable[op0.Action], v1alpha1.CleanupFailed, oldCRD(done.strict))
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !held {
		return r.standAside(ctx, h), nil
	}
	r.Options.cleanups.forget(client.ObjectKeyFromObject(h))
	if state == v1alpha1.OperationFailed && v1alpha1.IsNewServerMove(ended.Action, ended.RequestedBy, ended.Reason) {
		r.Options.moves.newFailed(accountOf(h), now.Time)
	}
	if w := h.Status.Waiting; acquiring && w != nil && w.State == v1alpha1.WaitingReady && w.OperationID == s.id {
		r.Options.returns.moved(h, now.Time)
	} else if acquiring {
		r.Options.returns.forget(client.ObjectKeyFromObject(h), "a move of it ended elsewhere", now.Time)
	}
	recordPhaseEvent(r.Recorder, h, change)
	r.tellWaiting(h, waited)
	log := logf.FromContext(ctx)
	if state == v1alpha1.OperationSucceeded {
		log.Info("the operation succeeded", "result", msg)
		r.event(h, nil, corev1.EventTypeNormal, EventOperationSucceeded, ended.Action, "%s: %s", ended.Action, msg)
	} else {
		log.Info("the operation failed", "error", msg)
		r.event(h, nil, corev1.EventTypeWarning, EventOperationFailed, ended.Action, "%s failed: %s", ended.Action, msg)
	}
	if recorded {
		r.auditOperation(ctx, h, ended, cleanup, details)
	}
	if done != nil {
		if err := r.labelArch(ctx, h, done.arch); err != nil {
			return ctrl.Result{}, err
		}
	}
	if requestID(value) == s.id {
		if err := removeOperation(ctx, r.Client, h, value); err != nil {
			return ctrl.Result{}, err
		}
	}
	if ended.Action == v1alpha1.ActionInstall {
		// also where another request runs next, before the host is synced
		if err := r.tidyConfig(ctx, h); err != nil {
			log.Error(err, "the machine configuration of the install may be left over; meshi looks for it again")
		}
		if err := r.endHold(ctx, h); err != nil {
			log.Error(quiet(err), "the host of a cluster is still held for its install; meshi tries again")
		}
	}
	if requestID(value) == s.id {
		return ctrl.Result{}, nil
	}
	// Another request that waited for this operation runs now. A cancelled
	// operation has none any more whose removal would start the next look: that
	// judges what was decided about the disks, which may have run out or changed
	// meanwhile, and says when to look again, and it takes the login and the
	// account's ownership of a host that was archived.
	return ctrl.Result{RequeueAfter: stepRequeue}, nil
}

// requestOf is the request an operation's record keeps.
func requestOf(op *v1alpha1.OperationStatus) *v1alpha1.OperationRequest {
	req := &v1alpha1.OperationRequest{ID: op.ID, Action: op.Action, RequestedBy: op.RequestedBy, Force: op.Force, Params: op.Params, Reason: op.Reason}
	if op.RequestedAt != nil {
		req.RequestedAt = op.RequestedAt.Time
	}
	return req
}

// auditOperation records an operation that ended in the audit log, as
// its history entry: operation.succeeded, operation.failed or
// operation.cancelled, by meshi's host controller (a kubectl request's
// requestedBy is whatever was written). cleanup says how the cleanup of
// an operation of several steps went; extra are details its action adds.
func (r *HostReconciler) auditOperation(ctx context.Context, h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, cleanup string, extra map[string]string) {
	event, outcome := audit.OperationFailed, audit.Failure
	switch {
	case op.State == v1alpha1.OperationSucceeded:
		event, outcome = audit.OperationSucceeded, audit.Success
	case cancelled(op):
		event = audit.OperationCancelled
	}
	details := map[string]string{
		"action":      op.Action,
		"operationID": op.ID,
		"requestedBy": op.RequestedBy,
		"force":       fmt.Sprint(op.Force),
		"message":     cutRunes(op.Message, maxAuditMessage),
	}
	if len(op.Params) > 0 {
		b, _ := json.Marshal(op.Params)
		details["params"] = string(b)
	}
	if op.Reason != "" {
		details["reason"] = op.Reason
	}
	if op.Step != "" {
		details["step"] = op.Step
		details["cleanup"] = cleanup
		if cleanup == "" {
			details["cleanup"] = "none"
		}
	}
	for k, v := range extra {
		if _, ok := details[k]; !ok {
			details[k] = v
		}
	}
	r.Options.Audit.Record(ctx, audit.Event{
		Event:   event,
		Outcome: outcome,
		Actor:   audit.SystemActor(auditActor),
		Target:  &audit.Target{Kind: "MeshiHost", Namespace: h.Namespace, Name: h.Name},
		Details: details,
	})
}

// cancelled says whether an operation ended cancelled: its request was
// removed or replaced while it ran (its cleanup's reason), or withdrawn
// before it ran.
func cancelled(op *v1alpha1.OperationStatus) bool {
	if op.Cleanup != nil {
		return op.Cleanup.Reason == v1alpha1.CleanupCancelled
	}
	return op.State == v1alpha1.OperationFailed && op.Message == msgWithdrawn
}

// cutRunes cuts s to at most n characters.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// cutBytes cuts s to at most n bytes without splitting a character.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// back to the start of the character that s[n] is in the middle of; text
	// that is not UTF-8 is cut within the length of one character too
	for i := 1; i < utf8.UTFMax && n > 0 && !utf8.RuneStart(s[n]); i++ {
		n--
	}
	return s[:n]
}

// labelArch sets the host's arch label from what an operation found,
// where it has none.
func (r *HostReconciler) labelArch(ctx context.Context, h *v1alpha1.MeshiHost, found string) error {
	arch := v1alpha1.LabelValue(found)
	if arch == "" || h.Labels[v1alpha1.LabelArch] != "" {
		return nil
	}
	return patchMeta(ctx, r.patcher(), h, false, func(h *v1alpha1.MeshiHost) {
		if h.Labels == nil {
			h.Labels = map[string]string{}
		}
		if h.Labels[v1alpha1.LabelArch] == "" {
			h.Labels[v1alpha1.LabelArch] = arch
		}
	})
}
