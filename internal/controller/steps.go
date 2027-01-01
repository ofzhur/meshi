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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// This file holds the code of the actions' steps, one entry per action
// of v1alpha1.Actions and per step of its table entry (lookupAction): a
// run function and a resume rule for each step, what each cleanup step
// leaves when it does not finish, and each action's cleanup. The steps of
// an action of several steps run as stepper.go says (docs/design.md,
// "Host controller"); the one step of an action of one step runs in one
// go (run, do, finish).

// lookupAction is the table of actions the controller reads: what each
// needs and takes, and its steps. A variable, as the API's is, so that
// the tests can add an action of their own.
var lookupAction = v1alpha1.LookupAction

// resumeRule says what happens to a step whose start was recorded
// (status.lastOperation.stepStartedAt) when a reconcile did not see it
// end: after a restart, a look again, an error.
type resumeRule int

const (
	// resumeNone: the step may have reached the ISP and cannot tell;
	// the forward steps end as Interrupted. The default.
	resumeNone resumeRule = iota
	// resumeRepeat: the step is safe to run again (it has no side
	// effect, or one that does nothing when done twice).
	resumeRepeat
	// resumeCheck: the step's check says whether it went through: done
	// (the step's result), not done (the step runs again) or cannot tell
	// (as resumeNone).
	resumeCheck
	// resumeOwn: the step resumes from its own record in the checkpoint
	// (as pkg/install's Checkpoint.Started and Phase do).
	resumeOwn
)

func (r resumeRule) String() string {
	switch r {
	case resumeRepeat:
		return "Repeat"
	case resumeCheck:
		return "Check"
	case resumeOwn:
		return "Own"
	}
	return "None"
}

// checkVerdict is what a step's check says of a step that may have gone
// through.
type checkVerdict int

const (
	// checkUnknown: the check cannot tell.
	checkUnknown checkVerdict = iota
	// checkDone: the step went through; the check's outcome is the
	// step's.
	checkDone
	// checkNotDone: the step did not go through; it runs again.
	checkNotDone
)

// stepCode is the code of a step.
type stepCode struct {
	// resume is the step's resume rule. Cleanup steps are never
	// resumeNone, and only resumeRepeat, resumeCheck and resumeOwn steps
	// may look again.
	resume resumeRule
	// once runs the step of an action of one step: the whole operation,
	// as run, do and finish call it. The account of an action that
	// changes only the host (v1alpha1.ActionInfo.HostOnly) is an empty
	// one: nobody read it.
	once func(r *HostReconciler, ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome
	// run runs a step of an action of several steps, or a cleanup step,
	// within the step's limit.
	run func(ctx context.Context, s *stepRun) stepOutcome
	// limit, when set, is how long this operation's run of the step may
	// take where that is longer than the table's limit (an install that
	// keeps data shuts the server down first); 0 is the table's.
	limit func(op *v1alpha1.OperationStatus) time.Duration
	// check is a resumeCheck step's check: whether the step went
	// through, and when it did, the step's outcome.
	check func(ctx context.Context, s *stepRun) (stepOutcome, checkVerdict)
	// leaves says, for a cleanup step, what is left when it does not
	// finish ("the rescue system may still be armed").
	leaves string
}

// limitOf is how long a run of the step may take: the table's limit, or the
// step's own for this operation.
func (sc stepCode) limitOf(op *v1alpha1.OperationStatus, table time.Duration) time.Duration {
	if sc.limit != nil {
		if d := sc.limit(op); d > 0 {
			return d
		}
	}
	return table
}

// actionCode is the code of an action.
type actionCode struct {
	// steps are the code of its forward steps, by name.
	steps map[string]stepCode
	// cleanupSteps are the code of its cleanup steps, by name.
	cleanupSteps map[string]stepCode
	// cleanup says which cleanup steps an operation whose forward steps
	// ended without success runs, in order, from its record: the steps
	// that started (op.Started) and the checkpoint. Steps never started
	// need no cleanup, and a step may end the cleanup of the steps
	// before it. Called once; an empty list ends the operation at once.
	cleanup func(op *v1alpha1.OperationStatus) []string
	// ends, when set, is what the action adds to the end of its
	// operations.
	ends *actionEnds
	// owes, when set, says of an operation's record whether it switched the
	// server off, or may have, and still owes it a start: its cleanup may take
	// StartTimeout then. off says that nothing but the provider's word is
	// missing to start a server that is off.
	owes func(op *v1alpha1.OperationStatus) (owed, off bool)
}

// cleanupTimeout is how long the cleanup of an operation may take.
func (code actionCode) cleanupTimeout(op *v1alpha1.OperationStatus) time.Duration {
	if code.owes != nil {
		if owed, _ := code.owes(op); owed {
			return StartTimeout
		}
	}
	return CleanupTimeout
}

// actionEnds is what an action adds to the end of its operations, each
// from the record as it is when the operation ends (its checkpoint still
// in it).
type actionEnds struct {
	// note says what the end leaves that a person must know; "" for
	// nothing. A failed operation's message ends with it.
	note func(op *v1alpha1.OperationStatus) string
	// over is what the message of an operation whose cleanup ended has of why
	// its forward steps did, where that speaks of the cleanup.
	over func(why string) string
	// record writes the action's own record of the end, in the write of
	// the end, with op's state and message set.
	record func(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time)
	// systemGone says whether the operation took the system away that the
	// server ran before it: the host's own login, which was to that one,
	// goes as the operation ends.
	systemGone func(op *v1alpha1.OperationStatus) bool
	// audit are details the operation's audit event adds. The operation may
	// have ended before it had a checkpoint.
	audit func(op *v1alpha1.OperationStatus) map[string]string
}

// stepsTable is the code of every action. acquire-rescue, install and give-back
// have several steps; every other action has its one step, named after it,
// which runs in one go.
var stepsTable = map[string]actionCode{
	v1alpha1.ActionRefresh:      oneStepCode(v1alpha1.ActionRefresh, resumeRepeat, (*HostReconciler).runRefresh),
	v1alpha1.ActionInspect:      oneStepCode(v1alpha1.ActionInspect, resumeRepeat, (*HostReconciler).runInspect),
	v1alpha1.ActionAcquire:      oneStepCode(v1alpha1.ActionAcquire, resumeRepeat, (*HostReconciler).runAcquire),
	v1alpha1.ActionAccept:       oneStepCode(v1alpha1.ActionAccept, resumeRepeat, (*HostReconciler).runAccept),
	v1alpha1.ActionPowerOn:      oneStepCode(v1alpha1.ActionPowerOn, resumeRepeat, (*HostReconciler).runPower),
	v1alpha1.ActionPowerOff:     oneStepCode(v1alpha1.ActionPowerOff, resumeRepeat, (*HostReconciler).runPower),
	v1alpha1.ActionPowerOffHard: oneStepCode(v1alpha1.ActionPowerOffHard, resumeRepeat, (*HostReconciler).runPower),
	// a second reboot or reset would restart the server again
	v1alpha1.ActionReboot:  oneStepCode(v1alpha1.ActionReboot, resumeNone, (*HostReconciler).runPower),
	v1alpha1.ActionReset:   oneStepCode(v1alpha1.ActionReset, resumeNone, (*HostReconciler).runPower),
	v1alpha1.ActionSetRDNS: oneStepCode(v1alpha1.ActionSetRDNS, resumeRepeat, (*HostReconciler).runSetRDNS),
	v1alpha1.ActionHold:    oneStepCode(v1alpha1.ActionHold, resumeRepeat, (*HostReconciler).runHold),
	v1alpha1.ActionRelease: oneStepCode(v1alpha1.ActionRelease, resumeRepeat, (*HostReconciler).runRelease),

	v1alpha1.ActionAcquireRescue: acquireRescueCode,
	v1alpha1.ActionInstall:       installCode,
	v1alpha1.ActionGiveBack:      giveBackCode,
}

// oneStepCode is the code of an action of one step, named after it.
func oneStepCode(action string, resume resumeRule, once func(*HostReconciler, context.Context, *v1alpha1.MeshiHost, *v1alpha1.MeshiAccount, *v1alpha1.OperationRequest) outcome) actionCode {
	return actionCode{steps: map[string]stepCode{action: {resume: resume, once: once}}}
}

// stepCodeOf is the code of an action's forward step.
func stepCodeOf(action, step string) (stepCode, bool) {
	code, ok := stepsTable[action]
	if !ok {
		return stepCode{}, false
	}
	sc, ok := code.steps[step]
	return sc, ok
}

// withProvider runs fn with the account's ump provider.
func (r *HostReconciler) withProvider(ctx context.Context, acct *v1alpha1.MeshiAccount, fn func(a *ispclient.Account) outcome) outcome {
	a, err := r.Options.Cache.Get(ctx, acct)
	if err != nil {
		return failed(fmt.Errorf("the provider of account %s cannot be built: %w", acct.Name, err))
	}
	return fn(a)
}

func (r *HostReconciler) runRefresh(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, _ *v1alpha1.OperationRequest) outcome {
	return r.withProvider(ctx, acct, func(a *ispclient.Account) outcome { return r.refresh(ctx, h, acct, a) })
}

func (r *HostReconciler) runInspect(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	return r.inspect(ctx, h, acct, opReq)
}

func (r *HostReconciler) runPower(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	return r.withProvider(ctx, acct, func(a *ispclient.Account) outcome { return r.power(ctx, h, a, opReq.Action) })
}

func (r *HostReconciler) runSetRDNS(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	return r.withProvider(ctx, acct, func(a *ispclient.Account) outcome { return r.setRDNS(ctx, h, a, opReq.Params) })
}

// stepRun is what a run of a step of several has: the host, the
// account, the operation's record and the record callback.
type stepRun struct {
	r *HostReconciler
	// host is the host as the step found it, and after a record as the
	// API server answered it; read it, never write it.
	host *v1alpha1.MeshiHost
	// account is the host's account.
	account *v1alpha1.MeshiAccount
	// id, action and step say which operation and step this is; cleaning
	// that it is a cleanup step.
	id, action, step string
	cleaning         bool
	// resumed says that the step's start was recorded before this run
	// and no reconcile saw it end (a restart, a look again, an error).
	resumed bool
	// marks are what the operation's record may say of the step for this run
	// to go on: what the run found, and what it wrote itself (holds).
	marks []stepMark
	// taken says that a write found the operation with another process, and
	// stop ends the context of the run then.
	taken bool
	stop  context.CancelFunc
	// guard, when set, refuses the records of a forward step on a fresh
	// copy of the host that the operation must not go on with (an install
	// whose hold was removed): the record writes nothing and returns its
	// error, and the step stops before its side effect. acct is the host's account,
	// as accounts has it at that moment (nil: the cache), and nil where it is gone.
	guard    func(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) error
	accounts client.Reader
	// strict has a progress line end the run as well where guard refuses the host, and
	// refused is why it did: that line is the last that is written before a side effect,
	// after its record (a give-back, whose server may be another one's by then).
	strict  bool
	refused error
}

// stepRun is a run of the step that the operation under way on h is at.
func (r *HostReconciler) stepRun(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) *stepRun {
	op := h.Status.LastOperation
	return &stepRun{
		r: r, host: h, account: acct, id: op.ID, action: op.Action, step: op.Step,
		cleaning: op.Cleanup != nil, resumed: op.StepStartedAt != nil, marks: []stepMark{markOf(op)},
	}
}

// op is the operation's record as the step last read or wrote it.
func (s *stepRun) op() *v1alpha1.OperationStatus { return s.host.Status.LastOperation }

// checkpoint is the operation's checkpoint as last recorded: the JSON the
// action keeps of its progress.
func (s *stepRun) checkpoint() string {
	if op := s.op(); op != nil {
		return op.Checkpoint
	}
	return ""
}

// startedAt is when the step recorded its start; zero before its first
// record.
func (s *stepRun) startedAt() time.Time {
	if op := s.op(); op != nil && op.StepStartedAt != nil {
		return op.StepStartedAt.Time
	}
	return time.Time{}
}

// params are the operation's parameters, as its request had them.
func (s *stepRun) params() map[string]string {
	if op := s.op(); op != nil {
		return op.Params
	}
	return nil
}

// provider is the account's ump provider; its calls go through Do, Read
// or Change.
func (s *stepRun) provider(ctx context.Context) (*ispclient.Account, error) {
	a, err := s.r.Options.Cache.Get(ctx, s.account)
	if err != nil {
		return nil, fmt.Errorf("the provider of account %s cannot be built: %w", s.account.Name, err)
	}
	return a, nil
}

// record records, before a side effect, that the step starts it: it sets
// stepStartedAt (once), adds a forward step to started (once) and writes
// checkpoint (the whole of it) and the last progress line ("" keeps the
// one there), locked to a fresh copy of the host. It gives up, and the
// step must stop before its side effect, when that copy no longer has
// this operation at this step, or a record of it that this run neither found
// nor wrote (errTaken); for a forward step, when its request is gone or
// replaced or the host is archived (errGaveUp), and when guard refuses it; a
// checkpoint larger than MaxCheckpoint is refused (checkpointError).
func (s *stepRun) record(ctx context.Context, checkpoint, progress string) error {
	return s.recordWith(ctx, checkpoint, progress, nil)
}

// recordWith is record, with also applied to the host's status in the
// same write.
func (s *stepRun) recordWith(ctx context.Context, checkpoint, progress string, also func(h *v1alpha1.MeshiHost)) error {
	if len(checkpoint) > MaxCheckpoint {
		return &checkpointError{step: s.step}
	}
	r := s.r
	fresh, err := r.freshHost(ctx, client.ObjectKeyFromObject(s.host))
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: the host is gone", errGaveUp)
	case err != nil:
		return fmt.Errorf("recording the start of %s: %w", s.step, err)
	}
	s.host = fresh
	now := metav1.NewTime(r.now())
	gaveUp := false
	var refused error
	// The write is on a copy: one that fails changes it all the same, and
	// what the cleanup undoes is read from the record the API server has.
	written := fresh.DeepCopy()
	var waited *v1alpha1.HostWaiting
	var change phaseChange
	accounts := s.accounts
	if accounts == nil {
		accounts = r.Client
	}
	phases := phasesOf(accounts, written)
	held, err := s.write(ctx, phases.with(r.patcher()), written, func(h *v1alpha1.MeshiHost) {
		op := h.Status.LastOperation
		waited, change = h.Status.Waiting.DeepCopy(), phaseChange{}
		gaveUp, refused = !s.wanted(h), nil
		if gaveUp {
			return
		}
		if s.guard != nil && !s.cleaning {
			if refused = s.guard(h, phases.account); refused != nil {
				return
			}
		}
		if op.StepStartedAt == nil {
			op.StepStartedAt = now.DeepCopy()
		}
		if !s.cleaning && !slices.Contains(op.Started, s.step) {
			op.Started = append(op.Started, s.step)
		}
		op.Checkpoint = checkpoint
		if progress != "" {
			op.Progress = cutProgress(progress)
		}
		if also != nil {
			also(h)
		}
		change = phases.setPhase(h, now.Time)
	})
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: the host is gone", errGaveUp)
	case err != nil:
		return fmt.Errorf("recording the start of %s: %w", s.step, err)
	}
	s.host = written
	if !held {
		return errTaken
	}
	recordPhaseEvent(r.Recorder, written, change)
	r.tellWaiting(written, waited)
	if gaveUp {
		return errGaveUp
	}
	return refused
}

// progress writes the progress line while the step runs, so that a person
// sees what a long step waits for. It records nothing and stops nothing:
// a line that cannot be written is lost. Only a strict run is stopped by it, as the
// record of a step that guard refuses stops it.
func (s *stepRun) progress(ctx context.Context, line string) {
	var refused error
	_, err := s.write(ctx, s.r.patcher(), s.host, func(h *v1alpha1.MeshiHost) {
		refused = nil
		if s.strict && s.guard != nil && !s.cleaning {
			refused = s.guard(h, nil)
		}
		if refused == nil {
			h.Status.LastOperation.Progress = cutProgress(line)
		}
	})
	if refused != nil && s.stop != nil {
		s.refused = refused
		s.stop()
	}
	if err != nil && ctx.Err() == nil {
		logf.FromContext(ctx).Info("writing the operation's progress failed", "error", err.Error())
	}
}

// wanted says whether the step may go on on h: a forward step only with the
// operation's request, on a host that is not archived.
func (s *stepRun) wanted(h *v1alpha1.MeshiHost) bool {
	return s.cleaning || requestID(h.Annotations[v1alpha1.AnnotationOperation]) == s.id && !isArchived(h)
}

// sameStep says whether op is the operation id, Running at step, in its
// cleanup or not.
func sameStep(op *v1alpha1.OperationStatus, id, step string, cleaning bool) bool {
	return op != nil && op.ID == id && op.Step == step && op.State == v1alpha1.OperationRunning && (op.Cleanup != nil) == cleaning
}

// errGaveUp is the error of a record that gave up: the operation was
// cancelled, its host archived or deleted, or another process has the step
// (errTaken). The step stops before its side effect.
var errGaveUp = errors.New("the operation changed while the step ran (its request was removed or replaced, the host was archived, or it ended)")

// checkpointError is a checkpoint larger than MaxCheckpoint.
type checkpointError struct{ step string }

func (e *checkpointError) Error() string {
	return fmt.Sprintf("the checkpoint of %s is larger than 64 KiB", e.step)
}

// cutProgress cuts a progress line to what status.lastOperation.progress
// takes, on a character boundary.
func cutProgress(s string) string {
	return cutBytes(s, maxProgress)
}

// stepOutcome is how a run of a step ended: one of next, done, after and
// err. A step's end may write its checkpoint, a progress line and what it
// found.
type stepOutcome struct {
	// next is the step to run next: any step of the action, an earlier
	// one too.
	next string
	// done ends the operation: Succeeded, with done's message and status
	// change (outcome.mutate); for a cleanup step, the step is done.
	done *outcome
	// after looks again after this long: the step waits for something
	// outside meshi and runs again then (resumed). Beside err, it is how long
	// after it failed a cleanup step runs again, where that is longer than
	// CleanupRetry.
	after time.Duration
	// err is why the step failed.
	err error
	// checkpoint, when set, is written with the step's end.
	checkpoint *string
	// progress, when not empty, is written with the step's end.
	progress string
	// mutate, when set, applies what a step that goes on (next, after)
	// found to the host's status, in the write of the step's end: it stays
	// however the operation ends. It may run more than once.
	mutate func(h *v1alpha1.MeshiHost)
}

func stepNext(step string) stepOutcome          { return stepOutcome{next: step} }
func stepDone(out outcome) stepOutcome          { return stepOutcome{done: &out} }
func stepAgain(after time.Duration) stepOutcome { return stepOutcome{after: after} }
func stepFailed(err error) stepOutcome          { return stepOutcome{err: err} }

// with sets the checkpoint and the progress line the step's end writes.
func (o stepOutcome) with(checkpoint, progress string) stepOutcome {
	o.checkpoint = &checkpoint
	o.progress = progress
	return o
}
