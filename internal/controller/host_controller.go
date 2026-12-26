// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// Event reasons of the host controller.
const (
	EventOperationStarted   = "OperationStarted"
	EventOperationSucceeded = "OperationSucceeded"
	EventOperationFailed    = "OperationFailed"
	EventOperationWaiting   = "OperationWaiting"
)

// HostReconciler is the host controller: it runs the operations asked of
// MeshiHosts through their operation annotation (refresh, inspect,
// acquire, acquire-rescue, accept, the power actions, set-rdns, hold and
// release), one per host at a time, records how they went in
// status.lastOperation and keeps the hosts' phase current
// (docs/design.md, "Host controller"). An operation of one step runs in
// one go; one of several steps runs a step per reconcile, resumes after a
// restart at its recorded step and cleans up when it does not succeed
// (stepper.go).
type HostReconciler struct {
	client.Client
	// APIReader reads from the API server, past the cache: the Secrets that
	// meshi logs in to servers with (the manager does not cache Secrets) and
	// a fresh copy of a host before an operation runs.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	Recorder  events.EventRecorder
	Options   Options
}

// SetupWithManager registers the reconciler with the manager. Hosts are
// reconciled when created and when their spec or annotations change; the
// hosts of an account whose spec changed or that was deleted are reconciled
// too (hostsOf). Status writes start no reconcile: an operation of several steps
// requeues itself between its steps. A MeshiHostDisks that appears, also
// at the start, without a host of its name has that name reconciled, which
// deletes it. The workers (MaxConcurrentOperations) bound the steps that
// run at once.
func (r *HostReconciler) SetupWithManager(mgr ctrl.Manager, opts Options) error {
	r.Options = opts.withDefaults(mgr)
	if r.Client == nil {
		r.Client = mgr.GetClient()
	}
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Scheme == nil {
		r.Scheme = mgr.GetScheme()
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorder(v1alpha1.Domain + "/host-controller")
	}
	if err := indexHosts(context.Background(), mgr.GetFieldIndexer()); err != nil {
		return err
	}
	countHosts(mgr.GetClient())
	return ctrl.NewControllerManagedBy(mgr).
		Named("meshihost").
		For(&v1alpha1.MeshiHost{}, builder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}, keepsElsewhere()))).
		Watches(&v1alpha1.MeshiAccount{}, handler.EnqueueRequestsFromMapFunc(r.hostsOf),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&v1alpha1.MeshiHostDisks{}, r.disksChanged()).
		WithOptions(controller.Options{MaxConcurrentReconciles: r.Options.MaxConcurrentOperations}).
		Complete(r)
}

// withoutHost is the name of a MeshiHostDisks that has no host. Where the
// host is there, nothing is asked for: the first look of an operation makes
// the object while it runs, and one that is to wait then (the provider's
// rate limit) would run again at once. A host that is deleted later has a
// reconcile of its own.
func (r *HostReconciler) withoutHost(ctx context.Context, o client.Object) []reconcile.Request {
	key := client.ObjectKeyFromObject(o)
	if err := r.Get(ctx, key, &v1alpha1.MeshiHost{}); err == nil {
		return nil
	}
	return []reconcile.Request{{NamespacedName: key}}
}

// hostsOf are the hosts of an account whose spec changed: those that have an
// operation requested or under way go on where it was resumed, or end it
// where the account is gone; and every host gets the condition and the phase
// that the account's setting makes of it (phaseWriter), also where the
// account is paused or its syncs fail. All of them, whatever they say now: a
// write that is under way may still go by the setting of before. A host that
// is in line is read from the cache only, and not written.
func (r *HostReconciler) hostsOf(ctx context.Context, o client.Object) []reconcile.Request {
	var list v1alpha1.MeshiHostList
	if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace()), client.MatchingFields{IndexHostAccount: o.GetName()}); err != nil {
		logf.FromContext(ctx).Error(err, "listing the hosts of an account failed", "account", client.ObjectKeyFromObject(o))
		return nil
	}
	out := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return out
}

func (r *HostReconciler) patcher() patcher {
	return patcher{c: r.Client, reader: r.APIReader}
}

func (r *HostReconciler) now() time.Time { return r.Options.Clock.Now() }

// outcome is how an operation went.
type outcome struct {
	// message says what the operation did; err why it failed.
	message string
	err     error
	// wait, when set, puts the operation back: it stays requested
	// (Pending, with message) and runs again after wait.
	wait time.Duration
	// mutate applies what the operation found to the host's status; it
	// may run more than once (on a conflict, on a fresh copy).
	mutate func(h *v1alpha1.MeshiHost)
	// over is the record of the operation that its end or its wait is written
	// over; nil: the one that the host had before.
	over *v1alpha1.OperationStatus
	// arch is the CPU architecture the operation found.
	arch string
	// counts says of a wait that its message counts something down: another
	// number is no news (wait).
	counts bool
	// checks are what an acquire or acquire-rescue that went through
	// checked.
	checks []v1alpha1.AcquisitionCheck
	// via is where an acquire read the hardware, or was to, where that is
	// not the system that the server runs from its disks (AcquiredViaRescue).
	via string
	// strict names a field of the host's status that the end of an operation
	// of several steps must not lose: a CRD that does not know it fails the
	// operation (finishSteps).
	strict string
}

func failed(err error) outcome { return outcome{err: err} }

// Reconcile runs the host's operation request, if it has one, or the
// next step of its operation of several steps under way, and recomputes
// its phase.
func (r *HostReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cached v1alpha1.MeshiHost
	if err := r.Get(ctx, req.NamespacedName, &cached); err != nil {
		if apierrors.IsNotFound(err) {
			r.Options.returns.drop(req.NamespacedName)
			r.Options.newcomers.drop(req.NamespacedName)
			r.Options.asides.drop(req.NamespacedName)
			r.admitLeft(ctx, req.NamespacedName)
			return ctrl.Result{}, r.forgetDisks(ctx, req.NamespacedName)
		}
		return ctrl.Result{}, fmt.Errorf("reading meshihost %s: %w", req.NamespacedName, err)
	}
	r.mindReturns(&cached)
	if !cached.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if err := r.leaveLost(ctx, &cached); err != nil {
		return ctrl.Result{}, err
	}
	if last := cached.Status.LastOperation; cached.Annotations[v1alpha1.AnnotationOperation] == "" && (last == nil || isFinal(last.State)) {
		res, err := r.syncPhase(ctx, &cached)
		// also after an error: no operation is under way here either way
		r.admitLeft(ctx, req.NamespacedName)
		return res, err
	}
	// The cache may not have this controller's last writes yet (the
	// final status, a step's record, the annotation's removal): decide on
	// a fresh copy, so that a finished operation or step is never run
	// twice.
	fresh, err := r.freshHost(ctx, req.NamespacedName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading meshihost %s: %w", req.NamespacedName, err)
	}
	h := *fresh
	if !h.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if wait := r.Options.asides.left(req.NamespacedName, h.Status.LastOperation, r.now()); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	value := h.Annotations[v1alpha1.AnnotationOperation]
	if v1alpha1.StepsActive(&h) {
		// its own request, none (cancelled) or another's, which waits
		// until it ended
		return r.runSteps(ctx, &h, value)
	}
	if opReq, at := r.lostWithdrawn(&h, value); opReq != nil {
		return r.endLost(ctx, &h, value, opReq, at)
	}
	if value == "" {
		return r.syncPhase(ctx, &h)
	}
	opReq, err := v1alpha1.ParseOperationRequest(value)
	if err != nil {
		return r.reject(ctx, &h, value, err)
	}
	if at, lost := r.Options.lostChanges(opReq.RequestedAt); lost && !repeatableLost(opReq.Action) && !ended(&h, opReq.ID) {
		// also without a record that it ran: the database may have lost that
		return r.endLost(ctx, &h, value, opReq, at)
	}
	if last := h.Status.LastOperation; last != nil && last.ID == opReq.ID {
		switch {
		case isFinal(last.State):
			// ran already; only the annotation's removal did not go through
			if err := removeOperation(ctx, r.Client, &h, value); err != nil {
				return ctrl.Result{}, err
			}
			r.admitNext(ctx, req.NamespacedName, opReq.ID, opReq.Action, opReq.RequestedBy)
			return r.syncPhase(ctx, &h)
		case last.State == v1alpha1.OperationRunning && !repeatable(opReq.Action):
			// meshi stopped while it ran, or could not record how it went:
			// the provider may have taken it, and sending it again would
			// reboot the server a second time
			return r.finish(ctx, &h, value, opReq, last.StartedAt, failed(fmt.Errorf(
				"interrupted: meshi stopped or lost its connection to the API server while the %s ran, after it may have reached the provider; "+
					"check the server and ask again if it is still needed", opReq.Action)))
		}
	}
	return r.run(ctx, &h, value, opReq)
}

// ended says whether the host has the record of how a request's operation ended.
func ended(h *v1alpha1.MeshiHost, id string) bool {
	last := h.Status.LastOperation
	return last != nil && last.ID == id && isFinal(last.State)
}

func isFinal(s v1alpha1.OperationState) bool {
	return s == v1alpha1.OperationSucceeded || s == v1alpha1.OperationFailed
}

// repeatableActions are the actions an operation that was interrupted
// while it ran may simply run again from the start: the reads (an
// acquisition only reads), accepting a host, switching the power on or
// off (the providers do nothing to a server that they know to be in that
// state already), setting a reverse DNS entry (setting it again sets the
// same), and taking and ending a hold (a hold names its operation, and a
// host without one is released). Not a reboot or reset, whose second run
// reboots the server again, nor acquire-rescue, which resumes step by
// step, nor any action added later unless it is put here.
var repeatableActions = []string{
	v1alpha1.ActionRefresh,
	v1alpha1.ActionInspect,
	v1alpha1.ActionAcquire,
	v1alpha1.ActionAccept,
	v1alpha1.ActionPowerOn,
	v1alpha1.ActionPowerOff,
	v1alpha1.ActionPowerOffHard,
	v1alpha1.ActionSetRDNS,
	v1alpha1.ActionHold,
	v1alpha1.ActionRelease,
}

// repeatable says whether an operation that was interrupted while it ran
// may run again (repeatableActions); every other one ends Failed with
// "interrupted".
func repeatable(action string) bool {
	return slices.Contains(repeatableActions, action)
}

// syncPhase recomputes the host's phase, and closes a last operation that
// is not done although its request is gone (removed while it waited, or
// while a meshi that stopped mid-operation was away): no reconcile would
// ever finish it. An operation of several steps under way is no such
// operation: it cleans up (runSteps). An archived host loses its
// account's owner reference, so that deleting the account leaves it:
// archived with kubectl, or while meshi was away, it may still have one.
// It writes what the host's MeshiHostDisks says of the decision about the
// disks too (noteDisks), and asks to run again when that runs out. A host
// that waits for its acquisition gets the message of what it waits for now:
// a login of its own may be there since the last sync. What a login left
// behind goes after that (tidyLogin), so that a Secret meshi may not read or delete
// holds up nothing else but what comes last: how meshi goes on with a new server
// (syncNew).
func (r *HostReconciler) syncPhase(ctx context.Context, h *v1alpha1.MeshiHost) (ctrl.Result, error) {
	if isArchived(h) && accountOwned(h) {
		if err := r.disown(ctx, h); err != nil {
			return ctrl.Result{}, err
		}
	}
	enabled := false
	if op := h.Status.LastOperation; op != nil && op.Action == v1alpha1.ActionAcquire && !isFinal(op.State) {
		var err error
		if _, enabled, err = r.acquisitionEnabled(ctx, h); err != nil {
			return ctrl.Result{}, err
		}
	}
	waits, err := r.waitingAccount(ctx, h)
	if err != nil {
		return ctrl.Result{}, err
	}
	disks, err := r.hostDisks(ctx, h)
	if err != nil {
		return ctrl.Result{}, err
	}
	now := metav1.NewTime(r.now())
	var closed *v1alpha1.OperationStatus
	recorded := false
	var change phaseChange
	phases := phasesOf(r.Client, h)
	err = patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		closed, recorded = nil, false
		if op := h.Status.LastOperation; op != nil && !isFinal(op.State) && !v1alpha1.StepsActive(h) && h.Annotations[v1alpha1.AnnotationOperation] == "" {
			msg := msgWithdrawn
			ran := op.State == v1alpha1.OperationRunning
			if ran {
				msg = "interrupted: the request was removed while the operation ran and meshi was stopped; how it went is unknown"
			}
			op.State, op.Message, op.FinishedAt = v1alpha1.OperationFailed, msg, now.DeepCopy()
			powerTookOut(h, op)
			returnEnded(h, op)
			r.returnTaken(h, phases.account, op, now.Time)
			closed = op.DeepCopy()
			if op.Action == v1alpha1.ActionAcquire && (ran || acquiredReason(h) == v1alpha1.AcquiredInProgress) {
				endAcquisition(h, closed, nil, enabled, now.Time)
			}
			seedHistory(h)
			recorded = recordOperation(h, requestOf(op), op.State, msg, now.Time)
		}
		if waits != nil && acquiredReason(h) == v1alpha1.AcquiredWaiting {
			setWaiting(h, waits, r.Options, now.Time)
		}
		noteDisks(h, disks, now.Time, nil)
		change = phases.setPhase(h, now.Time)
		h.Status.ObservedGeneration = h.Generation
	})
	if apierrors.IsNotFound(err) {
		return ctrl.Result{}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	recordPhaseEvent(r.Recorder, h, change)
	if closed != nil {
		r.event(h, nil, corev1.EventTypeWarning, EventOperationFailed, closed.Action, "%s failed: %s", closed.Action, closed.Message)
		if recorded {
			r.auditOperation(ctx, h, closed, "", nil)
		}
		r.admitNext(ctx, client.ObjectKeyFromObject(h), closed.ID, closed.Action, closed.RequestedBy)
	}
	if err := r.tidyLogin(ctx, h); err != nil {
		return ctrl.Result{}, err
	}
	again := due(h, disks, r.now())
	next, err := r.syncNew(ctx, h, disks)
	if next > 0 && (again == 0 || next < again) {
		again = next
	}
	return ctrl.Result{RequeueAfter: again}, err
}

// disown removes an archived host's owner references to its account.
func (r *HostReconciler) disown(ctx context.Context, h *v1alpha1.MeshiHost) error {
	err := patchMeta(ctx, r.patcher(), h, true, func(h *v1alpha1.MeshiHost) {
		if isArchived(h) && accountOwned(h) {
			h.OwnerReferences = slices.DeleteFunc(slices.Clone(h.OwnerReferences), isAccountOwner)
		}
	})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	logf.FromContext(ctx).Info("the archived host no longer belongs to its account", "account", h.Spec.AccountRef.Name)
	return nil
}

// reject records a request that could not be read as failed, with as
// much of it as could be read, and removes it.
func (r *HostReconciler) reject(ctx context.Context, h *v1alpha1.MeshiHost, value string, parseErr error) (ctrl.Result, error) {
	var raw struct {
		ID          string    `json:"id"`
		Action      string    `json:"action"`
		RequestedBy string    `json:"requestedBy"`
		RequestedAt time.Time `json:"requestedAt"`
	}
	_ = json.Unmarshal([]byte(value), &raw)
	if last := h.Status.LastOperation; last != nil && last.ID == raw.ID && isFinal(last.State) {
		// recorded already; only the annotation's removal did not go through
		return ctrl.Result{}, removeOperation(ctx, r.Client, h, value)
	}
	if raw.ID == "" {
		raw.ID = newOperationID()
	}
	opReq := &v1alpha1.OperationRequest{ID: raw.ID, Action: raw.Action, RequestedBy: raw.RequestedBy, RequestedAt: raw.RequestedAt}
	return r.finish(ctx, h, value, opReq, nil, failed(fmt.Errorf("the operation request cannot be run: %w", parseErr)))
}

// run runs an operation request: Pending while the account is paused (an
// acquire meshi asked for itself ends, as it is not due then), else
// Running, then Succeeded or Failed. An acquire-rescue waits for its turn
// (moveQueue); one that meshi asked for itself, for a server that restarted or a new
// one, ends once it is not meshi's to make any more (returns.go). An action of one
// step runs in one go, within its step's limit; one of several steps runs its
// first step and goes on step by step (startSteps). An acquire meshi asked for
// itself runs only while it is still due on the copy its Running is
// written to, and an inspection it asked for itself only while that copy
// leaves it one (inspectionWaits). An action that changes only the host
// (HostOnly) does not ask for the account: it runs when that is paused, or
// gone. An operation that another process began, or ended, since h was read is
// left to that one (standAside).
func (r *HostReconciler) run(ctx context.Context, h *v1alpha1.MeshiHost, value string, opReq *v1alpha1.OperationRequest) (ctrl.Result, error) {
	log := logf.FromContext(ctx).WithValues("operation", opReq.ID, "action", opReq.Action)
	if isArchived(h) {
		return r.finish(ctx, h, value, opReq, nil, failed(errors.New(
			"the host is archived: meshi runs no operations on archived hosts; restore it first")))
	}
	info, _ := lookupAction(opReq.Action)
	// (what is found before a move of meshi's own begins may bring a newer copy of h)
	decided := h.Status.LastOperation.DeepCopy()
	own := v1alpha1.IsOwnMove(opReq.Action, opReq.RequestedBy)
	if !own && takesServer(info, opReq.Action) {
		r.Options.returns.forget(client.ObjectKeyFromObject(h), v1alpha1.PersonText(opReq.RequestedBy)+" asked for "+opReq.Action, r.now())
	}
	var acct v1alpha1.MeshiAccount
	if !info.HostOnly {
		acctKey := types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
		if err := r.Get(ctx, acctKey, &acct); err != nil {
			if apierrors.IsNotFound(err) {
				return r.finish(ctx, h, value, opReq, nil, failed(fmt.Errorf("meshiaccount %s does not exist", acctKey)))
			}
			return ctrl.Result{}, fmt.Errorf("reading meshiaccount %s: %w", acctKey, err)
		}
	}
	if own {
		why := r.ownMoveStays(h, &acct, opReq.Reason, opReq.ID, r.now())
		if why == "" {
			var err error
			if why, err = r.ownDecision(ctx, h, opReq.Reason); err != nil {
				return ctrl.Result{}, err
			}
		}
		if why != "" {
			return r.endOwn(ctx, h, value, opReq, failed(errors.New(why)))
		}
	}
	if acct.Spec.Paused {
		if queued(opReq.Action, opReq.RequestedBy) {
			// Waiting, it would hold its place in the queue, which all
			// accounts share, for as long as the account is paused. The sync
			// after the account is resumed asks again.
			return r.finish(ctx, h, value, opReq, nil, r.skipAcquire(&acct, msgPaused))
		}
		return r.wait(ctx, h, opReq, outcome{
			message: fmt.Sprintf("account %s is paused: the operation waits until it is resumed", acct.Name), wait: PausedRequeue,
		})
	}
	if err := hostRefuses(h, opReq, info, r.now()); err != nil {
		return r.finish(ctx, h, value, opReq, nil, failed(err))
	}
	if opReq.Action == v1alpha1.ActionAcquireRescue {
		// (a move of meshi's own whose server answered nothing looks at it before it
		// asks for a turn again, and any other once it has one)
		looked := own && r.Options.moves.isPutOff(opReq.ID)
		if looked {
			if out := r.begin(ctx, h, &acct, opReq, r.over(h, decided)); out != nil {
				return r.putsOff(ctx, h, value, opReq, decided, *out)
			}
			r.Options.moves.answers(opReq.ID)
		}
		waits, err := r.moveWaits(ctx, h, &acct, opReq)
		switch {
		case err != nil:
			return ctrl.Result{}, err
		case waits != nil:
			waits.over = decided
			return r.wait(ctx, h, opReq, *waits)
		}
		// (a request that was withdrawn meanwhile, or refused, took no turn)
		defer func() {
			if op := h.Status.LastOperation; op == nil || op.ID != opReq.ID || op.StartedAt == nil {
				r.Options.moves.leave(client.ObjectKeyFromObject(&acct), opReq.ID)
			}
		}()
		if own && !looked {
			if out := r.begin(ctx, h, &acct, opReq, r.over(h, decided)); out != nil {
				return r.putsOff(ctx, h, value, opReq, decided, *out)
			}
		}
	}
	if info.MultiStep() {
		return r.startSteps(ctx, h, value, opReq, info, decided)
	}

	started := metav1.NewTime(r.now())
	var change phaseChange
	var waited *v1alpha1.HostWaiting
	began, taken, notAnyMore := false, false, ""
	phases := phasesOf(r.Client, h)
	err := patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		// A request withdrawn or replaced meanwhile (the write is locked
		// to the host as read, and a conflict reads it again), or a host
		// archived, does not run: nothing reaches the provider.
		began, taken, notAnyMore, waited = false, false, "", h.Status.Waiting.DeepCopy()
		if h.Annotations[v1alpha1.AnnotationOperation] != value || isArchived(h) {
			return
		}
		if taken = !sameRecord(h.Status.LastOperation, decided); taken {
			return
		}
		if opReq.RequestedBy == RequestedBy {
			switch {
			case opReq.Action == v1alpha1.ActionAcquire:
				notAnyMore = notDue(h, &acct, started.Time)
			case opReq.Action == v1alpha1.ActionInspect:
				notAnyMore = inspectionWaits(h, &acct)
			}
			if notAnyMore != "" {
				return
			}
		}
		if opReq.Action == v1alpha1.ActionAcquire {
			startAcquisition(h, opReq.Action, started.Time)
		}
		h.Status.LastOperation = operationStatus(opReq, v1alpha1.OperationRunning, "", &started, nil)
		powerTakesOut(h, h.Status.LastOperation, started.Time)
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
	if taken {
		return r.standAside(ctx, h), nil
	}
	if notAnyMore != "" {
		log.Info("the operation is not due any more", "reason", notAnyMore)
		out := outcome{message: skipped + notAnyMore}
		if opReq.Action == v1alpha1.ActionAcquire {
			out = r.skipAcquire(&acct, notAnyMore)
		}
		return r.finish(ctx, h, value, opReq, nil, out)
	}
	if !began {
		// the change of the annotation or the archive brings its own
		// reconcile, which closes a recorded Pending as withdrawn
		log.Info("the request was withdrawn or replaced, or the host archived, before the operation ran")
		return ctrl.Result{}, nil
	}
	running := h.Status.LastOperation.DeepCopy()
	recordPhaseEvent(r.Recorder, h, change)
	r.tellWaiting(h, waited)
	log.Info("running the operation")
	r.event(h, nil, corev1.EventTypeNormal, EventOperationStarted, opReq.Action, "%s requested by %s", opReq.Action, requester(opReq))

	limit := oneStepLimit(info, opReq.Action) // (more of it: asideFor)
	if h.Status.Waiting != nil {
		limit += waitingLimit // the look before it (readServer)
	}
	if v1alpha1.CameNew(h) {
		limit += newLoginLimit
	}
	opCtx, cancel := context.WithTimeout(ctx, limit)
	out := r.do(opCtx, h, &acct, opReq)
	timedOut := errors.Is(opCtx.Err(), context.DeadlineExceeded)
	cancel()
	out.over = running
	if ctx.Err() != nil {
		// the manager stops: the request stays, and the next leader runs
		// it again, or, for a reboot or reset, records it as interrupted
		return ctrl.Result{}, ctx.Err()
	}
	if out.err != nil && timedOut {
		out.err = fmt.Errorf("the operation did not finish within %s: %w", limit, out.err)
	}
	if out.wait > 0 {
		return r.wait(ctx, h, opReq, out)
	}
	if out.err != nil {
		log.Info("the operation failed", "error", out.err.Error())
	} else {
		log.Info("the operation succeeded", "result", out.message)
	}
	return r.finish(ctx, h, value, opReq, &started, out)
}

// hostRefuses says why a claimed host, or one that somebody left alone,
// refuses an operation: an action that never runs on such a host
// (ActionInfo.Unclaimed, SparesHeld), whatever force says, or a power
// action without force on a claimed one. An acquisition through the rescue
// system, which ends by starting the server from its disks, does not run
// where an install may have half-written them.
func hostRefuses(h *v1alpha1.MeshiHost, opReq *v1alpha1.OperationRequest, info v1alpha1.ActionInfo, now time.Time) error {
	c := h.Spec.ConsumerRef
	switch {
	case info.SparesHeld && v1alpha1.LeftAlone(h):
		return errors.New(v1alpha1.HeldRefusal(h, now))
	case opReq.Action == v1alpha1.ActionAcquireRescue && v1alpha1.HalfWritten(h):
		return errors.New(v1alpha1.HalfWrittenRefusal(h, opReq.Action))
	case c == nil:
		return nil
	case info.Unclaimed:
		return fmt.Errorf("the host is claimed by %s %s/%s: %s never runs on a claimed host", c.Kind, c.Namespace, c.Name, opReq.Action)
	case v1alpha1.IsPowerAction(opReq.Action) && !opReq.Force:
		return fmt.Errorf("the host is claimed by %s %s/%s: a power action on it needs force", c.Kind, c.Namespace, c.Name)
	}
	return nil
}

// oneStepLimit is how long an operation of one step may run: its step's
// limit (OperationTimeout for an action the table lacks), and for the
// actions that log in to the server inspectSecretsAllowance more, for
// reading the Secrets and writing what was on the disks.
func oneStepLimit(info v1alpha1.ActionInfo, action string) time.Duration {
	limit := OperationTimeout
	if len(info.Steps) > 0 {
		limit = info.Steps[0].Timeout()
	}
	if action == v1alpha1.ActionInspect || action == v1alpha1.ActionAcquire {
		limit += inspectSecretsAllowance
	}
	return limit
}

// do runs an operation of one step: its step's code (steps.go).
func (r *HostReconciler) do(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	code, ok := stepCodeOf(opReq.Action, opReq.Action)
	if !ok || code.once == nil {
		return failed(fmt.Errorf("unknown action %q", opReq.Action))
	}
	return code.once(r, ctx, h, acct, opReq)
}

// rateLimited puts an operation back for RateLimitDelay: the provider
// refused its request, so nothing happened. An action the provider
// accepted before the rate limit hit (provider.ErrActionAccepted) is no
// refusal and never comes here.
func rateLimited(what string, err error) outcome {
	return outcome{
		wait:    RateLimitDelay,
		message: fmt.Sprintf("%s hit the provider's rate limit (%v): the operation runs again in %s", what, err, RateLimitDelay),
	}
}

// refresh reads the server's details and the provider's word on its
// hardware. The first one of a host whose account's acquisition is on has
// it wait for that in the write that records its details: the host is
// never Available in between. A host that waits is told anew what for.
func (r *HostReconciler) refresh(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, a *ispclient.Account) outcome {
	describer, canDescribe := a.Provider.(provider.Describer)
	reporter, canReport := a.Provider.(provider.HardwareReporter)
	if !canDescribe && !canReport {
		return failed(fmt.Errorf("the %s provider can neither describe servers nor say what hardware they have", a.Type))
	}
	m := ispclient.Machine(h)
	described := h.Status.DetailsUpdated != nil
	refreshFailed := func(what string, err error) outcome {
		if isRateLimited(err) {
			return rateLimited(what, err)
		}
		err = fmt.Errorf("%s of server %s failed: %w", what, m.ID, err)
		return outcome{err: err, mutate: func(h *v1alpha1.MeshiHost) {
			if !described {
				setCondition(&h.Status.Conditions, v1alpha1.ConditionDescribed, metav1.ConditionFalse, ReasonDescribeFailed,
					err.Error(), h.Generation, r.now())
			}
		}}
	}

	var details *provider.Details
	if canDescribe {
		err := a.Do(ctx, func(ctx context.Context) error {
			var err error
			details, err = describer.Describe(ctx, m)
			return err
		})
		if err != nil {
			return refreshFailed("describing", err)
		}
		if details != nil && details.ID != "" {
			// the provider's fresh word, e.g. the product the catalog needs
			m = details.Machine
		}
	}

	var hw *provider.Hardware
	hwNote := ""
	if canReport {
		err := a.Do(ctx, func(ctx context.Context) error {
			var err error
			hw, err = reporter.Hardware(ctx, m)
			return err
		})
		switch {
		case errors.Is(err, provider.ErrHardwareUnknown):
			hw, hwNote = nil, "the provider does not say what hardware it has"
		case err != nil:
			return refreshFailed("reading the hardware", err)
		}
	}

	// The reverse DNS entries come last: reading them may fail without
	// failing the refresh.
	ptrs, ptrNote := r.readReverseDNS(ctx, a, m)

	now := r.now()
	var next *v1alpha1.HostHardware
	if hw != nil {
		next = hardwareFromProvider(hw, now)
		hwNote = fmt.Sprintf("hardware from the %s: %s", map[string]string{
			v1alpha1.HardwareSourceAPI: "API", v1alpha1.HardwareSourceCatalog: "catalog",
		}[next.Source], hardwareSummary(next))
	}
	msg := "read the server's details"
	if details == nil {
		msg = "the provider has no details of servers"
	}
	if hwNote != "" {
		msg += "; " + hwNote
	}
	if ptrNote != "" {
		msg += "; " + ptrNote
	}
	return outcome{
		message: msg,
		arch:    archOf(next),
		mutate: func(h *v1alpha1.MeshiHost) {
			if details != nil {
				h.Status.Details = renderSections(details.Sections)
			}
			first := h.Status.DetailsUpdated == nil
			h.Status.DetailsUpdated = ptrTime(now)
			if next != nil {
				h.Status.Hardware = mergeHardware(h.Status.Hardware, next.DeepCopy())
				acquisitionRecord(h).Expected = expectedHardware(next)
			}
			if v1alpha1.AcquisitionEnabled(acct) && (first && unacquired(h) || acquiredReason(h) == v1alpha1.AcquiredWaiting) {
				setWaiting(h, acct, r.Options, now)
			}
			if ptrs != nil {
				h.Status.ReverseDNS = ptrs.records()
			}
			setCondition(&h.Status.Conditions, v1alpha1.ConditionDescribed, metav1.ConditionTrue, ReasonDescribed, msg, h.Generation, now)
		},
	}
}

func archOf(hw *v1alpha1.HostHardware) string {
	if hw == nil {
		return ""
	}
	return hw.Arch
}

// inspect logs in to the server over SSH, reads its hardware and looks at
// its disks. A host that waits for its acquisition is told anew what for:
// somebody has looked at it now. One whose server was there before waits
// again, where an acquisition failed before this look (waitAgain).
func (r *HostReconciler) inspect(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	in, look, err := r.readServer(ctx, h, acct, inspect.ModeInspect, opReq)
	if err != nil {
		return look.with(r, r.loginFailed(err))
	}
	return look.with(r, outcome{message: "inspected" + in.where() + ": " + in.summary + in.note, arch: in.hw.Arch, mutate: func(h *v1alpha1.MeshiHost) {
		in.record(h)
		if v1alpha1.AcquisitionEnabled(acct) && acquiredReason(h) == v1alpha1.AcquiredWaiting {
			setWaiting(h, acct, r.Options, r.now())
		}
		waitAgain(h, acct, r.Options, r.now())
	}})
}

// loginFailed is the outcome of an inspection or an acquisition that read
// nothing: the host's inspection says why.
func (r *HostReconciler) loginFailed(err error) outcome {
	now := r.now()
	reason := ReasonInspectionFailed
	var refused *ispclient.Error
	switch {
	case errors.Is(err, inspect.ErrHostKeyMismatch):
		reason = ReasonHostKeyMismatch
	case errors.Is(err, inspect.ErrPasswordNeedsHostKey):
		reason = ReasonHostKeyUnknown
	case errors.Is(err, inspect.ErrLoginRefused):
		reason = ReasonLoginRefused
	case errors.As(err, &refused):
		reason = refused.Reason
	}
	return outcome{err: err, mutate: func(h *v1alpha1.MeshiHost) {
		if h.Status.Inspection == nil {
			h.Status.Inspection = &v1alpha1.InspectionStatus{}
		}
		h.Status.Inspection.LastError = truncate(err.Error(), 4096)
		setCondition(&h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, reason, err.Error(), h.Generation, now)
	}}
}

// login is what a login over SSH read of a server.
type login struct {
	hw       *v1alpha1.HostHardware
	readings inspect.Readings
	// hostKey is the host key the server showed; "" keeps what is recorded
	// of its own system, as that of a system that runs from memory does
	// (logIn). own says that the host's own login read it.
	hostKey string
	own     bool
	// shown is the host key that the server showed, whichever system runs there, and
	// byKey says that the account's key let meshi in, without any password. age is
	// what the system said of its age, of a new server only (new_servers.go); others
	// that its log has another login than meshi's own, and logins stands for those
	// (inspect.Age.Others).
	shown  string
	byKey  bool
	age    *inspect.Age
	others bool
	logins string
	// inRescue says that the server was read in the rescue system that it was
	// left in (readInRescue).
	inRescue bool
	// disks is what the host's status is to say of the disks; nil: what it
	// says already.
	disks *diskNews
	// summary says what hardware was found, in a line.
	summary string
	at      time.Time
	// note ends the operation's message where the system that answered is not
	// one to stay (memoryNote), or may not be (unsureNote); "" else.
	note string
}

// where names the system that was read, in the message of an operation, where
// that is not the server's own.
func (l *login) where() string {
	if l.inRescue {
		return " in the rescue system"
	}
	return ""
}

// record writes what the login read to the host's status. The host key that
// the host's own login saw goes into a field of its own: the account's
// password goes to the other one, and whoever may set a host's login must not
// choose where that is.
func (l *login) record(h *v1alpha1.MeshiHost) {
	h.Status.Hardware = l.hw.DeepCopy()
	l.disks.apply(h, l.at)
	in := &v1alpha1.InspectionStatus{LastInspected: ptrTime(l.at)}
	if was := h.Status.Inspection; was != nil {
		in.HostKey, in.LoginHostKey = was.HostKey, was.LoginHostKey
	}
	switch {
	case l.hostKey == "":
	case l.own:
		in.LoginHostKey = l.hostKey
	default:
		in.HostKey, in.LoginHostKey = l.hostKey, ""
	}
	h.Status.Inspection = in
	setCondition(&h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionTrue, ReasonInspected,
		l.summary, h.Generation, l.at)
}

// logIn logs in to the server over SSH (loginTarget), runs the commands of
// mode and looks at the disks. What the look found is stored before it
// returns (keepLook), with disks: a patcher for whatever the login is for.
//
// The server may be in its ISP's rescue system without meshi having started
// that: Robot hands over a server so that was ordered with a key and without
// a system, and somebody may have booted it by hand. Such a system says that
// it runs from memory, and has a new host key at each boot. That key is not
// recorded: the system that runs next would be refused for having another. One
// that cannot tell, such as a rescue system where somebody mounted a disk, has
// its key recorded as any system has, or a server that never can tell would
// have none for good. The message says so when that key is the first. Where the
// server may run the rescue system that it was left in, the first key of such a
// system is not recorded either: once nothing leaves that open any more, it is.
func (r *HostReconciler) logIn(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, mode inspect.Mode, opReq *v1alpha1.OperationRequest, disks patcher) (*login, error) {
	target, err := r.loginTarget(ctx, h, acct, mode)
	if err != nil {
		return nil, err
	}
	target.Folders, target.Age, target.Now = opReq.Params[v1alpha1.ParamFolders] == "true", v1alpha1.CameNew(h), r.now
	res, err := r.Options.Inspect(ctx, target)
	if err != nil {
		if target.Password == "" && errors.Is(err, inspect.ErrKeyRefused) {
			err = refusedKey(err, h, target.Signer, target.User, mode)
		}
		// it may quote the server
		return nil, &loginError{err: err, msg: oneLine(err.Error())}
	}
	if err := checkHardwareSize(&res.Hardware); err != nil {
		return nil, err
	}
	now := r.now()
	hw := res.Hardware.DeepCopy()
	hw.Source = v1alpha1.HardwareSourceSSH
	hw.CollectedAt = ptrTime(now)
	in := &login{
		hw: hw, readings: res.Readings, hostKey: res.HostKey, own: h.Spec.Login != nil, summary: oneLine(hardwareSummary(hw)), at: now,
		disks: r.keepLook(ctx, disks, h, opReq.ID, res.Disks, machineUUID(hw)),
		shown: res.HostKey, byKey: res.ByKey, age: res.Age,
	}
	if in.age != nil {
		in.others, in.logins = r.otherLogins(h, in.age)
	}
	switch {
	case in.readings.InMemory:
		in.hostKey, in.note = "", memoryNote(target)
	case in.readings.InMemoryUnknown && target.KnownHostKey == "" && mayRunThere(h.Status.Waiting):
		in.hostKey, in.note = "", leftUnsureNote
	case in.readings.InMemoryUnknown && target.KnownHostKey == "":
		in.note = unsureNote
	}
	return in, nil
}

// loginTarget is the login to the system a server runs: the host's own login
// where it has one (hostTarget), else the account's key, password or both, to
// the host key inspections recorded. A system meshi installed
// (v1alpha1.RunsInstalledSystem) lets in the install's administrator, on port
// 22, with the account's key only: what only root reads stays empty there.
// While the server may run a rescue system that it was left in, the account's
// password goes to no new host key, whatever the account allows: it is meant
// for the server's own system.
func (r *HostReconciler) loginTarget(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, mode inspect.Mode) (inspect.Target, error) {
	spec := acct.Spec.Inspection
	if spec == nil && h.Spec.Login == nil {
		return inspect.Target{}, fmt.Errorf("account %s has no inspection settings (spec.inspection)", acct.Name)
	}
	target, err := r.ownSystem(h, acct, mode)
	if err != nil {
		return inspect.Target{}, err
	}
	if h.Spec.Login != nil {
		return r.hostTarget(ctx, h, acct, target)
	}
	if v1alpha1.RunsInstalledSystem(h) {
		if spec.SSHKeyRef == nil {
			return inspect.Target{}, fmt.Errorf("%s runs a system meshi installed, which lets in %s with the account's key only", v1alpha1.Title(h), target.User)
		}
		signer, _, err := sshkey.Load(ctx, r.APIReader, acct)
		if err != nil {
			return inspect.Target{}, err
		}
		target.Signer = signer
		return target, nil
	}
	target.PasswordToNewHostKey = spec.PasswordToNewHostKey
	if mayRunThere(h.Status.Waiting) {
		target.PasswordHeld = "the server may still run the rescue system that it was left in; check again once its own system runs"
	}
	if spec.SSHKeyRef == nil && spec.PasswordRef == nil {
		return inspect.Target{}, fmt.Errorf("account %s has neither a key nor a password for inspections (spec.inspection.sshKeyRef, spec.inspection.passwordRef)", acct.Name)
	}
	if spec.SSHKeyRef != nil {
		signer, _, err := sshkey.Load(ctx, r.APIReader, acct)
		if err != nil {
			return inspect.Target{}, err
		}
		target.Signer = signer
	}
	password, err := r.sshPassword(ctx, acct)
	if err != nil {
		return inspect.Target{}, err
	}
	target.Password = password
	return target, nil
}

// machineUUID is the machine's UUID as its firmware says it; "" when it is
// not known.
func machineUUID(hw *v1alpha1.HostHardware) string {
	if hw.DMI == nil {
		return ""
	}
	return hw.DMI.SystemUUID
}

// sshPassword is the password the account logs in with; "" when it names
// none (spec.inspection.passwordRef).
func (r *HostReconciler) sshPassword(ctx context.Context, acct *v1alpha1.MeshiAccount) (string, error) {
	if acct.Spec.Inspection == nil || acct.Spec.Inspection.PasswordRef == nil {
		return "", nil
	}
	ref := acct.Spec.Inspection.PasswordRef
	if err := r.notCredentials(ctx, acct.Namespace, ref.Name); err != nil {
		return "", err
	}
	value, key, err := r.inspectionSecret(ctx, acct.Namespace, ref.Name, v1alpha1.SSHPassword)
	if err != nil {
		return "", err
	}
	// a file written by echo ends in a line break; the password does not
	password := strings.TrimSuffix(strings.TrimSuffix(string(value), "\n"), "\r")
	if password == "" {
		return "", fmt.Errorf("the %s of secret %s is empty", v1alpha1.SSHPassword, key)
	}
	return password, nil
}

// checkHardwareSize refuses hardware that is larger than a host keeps
// (MaxHardware). Its error is meshi's own words and a number.
func checkHardwareSize(hw *v1alpha1.HostHardware) error {
	raw, err := json.Marshal(hw)
	if err != nil {
		return fmt.Errorf("the server's answer cannot be recorded: %w", err)
	}
	if len(raw) > MaxHardware {
		return fmt.Errorf("the server's answer describes more hardware than meshi keeps of a host (%d bytes, at most %d)", len(raw), MaxHardware)
	}
	return nil
}

// notCredentials refuses an inspection password Secret that an account
// of the namespace names as its ISP credentials: a Robot web service
// user's Secret holds a password too, and meshi would send it in clear
// to every server it inspects. Its error names the Secret and the
// account, never a value.
func (r *HostReconciler) notCredentials(ctx context.Context, namespace, name string) error {
	var list v1alpha1.MeshiAccountList
	if err := r.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("listing the accounts of namespace %s: %w", namespace, err)
	}
	for i := range list.Items {
		if a := &list.Items[i]; a.Spec.CredentialsRef.Name == name {
			return &ispclient.Error{Reason: ispclient.ReasonSecretNotAllowed, Err: fmt.Errorf(
				"the inspection password secret %s/%s holds the ISP credentials of account %s; meshi does not send ISP credentials over SSH",
				namespace, name, a.Name)}
		}
	}
	return nil
}

// inspectionSecret reads the value under dataKey of a Secret an account
// names for its inspection (the password; the key goes through
// sshkey.Load), through the API server (Secrets are not cached), and
// refuses a Secret an account may not read (ispclient.CheckAccountSecret).
// Its errors name the Secret and the key, never a value.
func (r *HostReconciler) inspectionSecret(ctx context.Context, namespace, name, dataKey string) ([]byte, types.NamespacedName, error) {
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: namespace, Name: name}
	if err := r.APIReader.Get(ctx, key, &secret); err != nil {
		return nil, key, fmt.Errorf("reading the inspection secret %s: %w", key, err)
	}
	if err := ispclient.CheckAccountSecret(&secret); err != nil {
		return nil, key, &ispclient.Error{Reason: ispclient.ReasonSecretNotAllowed, Err: fmt.Errorf("the inspection secret %s: %w", key, err)}
	}
	value := secret.Data[dataKey]
	if len(value) == 0 {
		return nil, key, fmt.Errorf("the inspection secret %s has no %s", key, dataKey)
	}
	return value, key, nil
}

// power runs a power action and reads the power again.
func (r *HostReconciler) power(ctx context.Context, h *v1alpha1.MeshiHost, a *ispclient.Account, action string) outcome {
	pw, ok := a.Provider.(provider.Power)
	if !ok {
		return failed(fmt.Errorf("the %s provider cannot switch the power of servers", a.Type))
	}
	m := ispclient.Machine(h)
	err := a.Do(ctx, func(ctx context.Context) error {
		switch action {
		case v1alpha1.ActionPowerOn:
			return pw.PowerOn(ctx, m)
		case v1alpha1.ActionPowerOff:
			return pw.PowerOff(ctx, m, false)
		case v1alpha1.ActionPowerOffHard:
			return pw.PowerOff(ctx, m, true)
		case v1alpha1.ActionReboot:
			return pw.Reboot(ctx, m, provider.RebootSoft)
		case v1alpha1.ActionReset:
			return pw.Reboot(ctx, m, provider.RebootHard)
		}
		return fmt.Errorf("%q is no power action", action)
	})
	if err != nil {
		if errors.Is(err, provider.ErrActionAccepted) {
			// the provider took the action and only following it failed
			// (its rate limit, say): running the operation again would
			// send it a second time, a second reboot
			return failed(fmt.Errorf("%s of server %s: %w; meshi does not send it again: check the power before asking again", action, m.ID, err))
		}
		if isRateLimited(err) {
			// refused: nothing happened, so it may run again
			return rateLimited(action, err)
		}
		return failed(fmt.Errorf("%s of server %s failed: %w", action, m.ID, err))
	}
	var state provider.PowerState
	stateErr := a.Do(ctx, func(ctx context.Context) error {
		var err error
		state, err = pw.PowerState(ctx, m)
		return err
	})
	if stateErr != nil {
		return outcome{message: fmt.Sprintf("%s accepted by the provider; reading the power afterwards failed: %v", action, stateErr)}
	}
	return outcome{
		message: fmt.Sprintf("%s accepted by the provider; the power is %s", action, state),
		mutate:  func(h *v1alpha1.MeshiHost) { notePower(h, state) },
	}
}

// notePower writes the power an operation read at the provider to a
// host's status, and keeps the listing's status in line with it until the
// next sync.
func notePower(h *v1alpha1.MeshiHost, state provider.PowerState) {
	h.Status.Power = v1alpha1.PowerState(state)
	powerSays(h, h.Status.Power)
	switch {
	case state == provider.PowerOn && h.Status.Provider.Status == "off":
		h.Status.Provider.Status = "running"
	case state == provider.PowerOff && h.Status.Provider.Status == "running":
		h.Status.Provider.Status = "off"
	}
}

// wait records that an operation waits (Pending, with out.message),
// applies what it found so far, and asks to be run again after out.wait;
// the request stays. Where another process has the operation now, it writes
// nothing (standAside).
func (r *HostReconciler) wait(ctx context.Context, h *v1alpha1.MeshiHost, opReq *v1alpha1.OperationRequest, out outcome) (ctrl.Result, error) {
	msg := out.message
	last, over := h.Status.LastOperation, out.over
	if over == nil {
		over = last.DeepCopy()
	}
	already := last != nil && last.ID == opReq.ID && last.State == v1alpha1.OperationPending && (last.Message == msg || out.counts)
	var change phaseChange
	var waited *v1alpha1.HostWaiting
	taken := false
	phases := phasesOf(r.Client, h)
	err := patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		if taken = !sameRecord(h.Status.LastOperation, over); taken {
			return
		}
		waited = h.Status.Waiting.DeepCopy()
		if out.mutate != nil {
			out.mutate(h)
		}
		h.Status.LastOperation = operationStatus(opReq, v1alpha1.OperationPending, msg, nil, nil)
		powerTookOut(h, h.Status.LastOperation)
		change = phases.setPhase(h, r.now())
		h.Status.ObservedGeneration = h.Generation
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
	r.tellWaiting(h, waited)
	if !already {
		r.event(h, nil, corev1.EventTypeNormal, EventOperationWaiting, opReq.Action, "%s waits: %s", opReq.Action, msg)
	}
	return ctrl.Result{RequeueAfter: out.wait}, nil
}

// finish records how an operation went, applies what it found, and
// removes the request. Once an acquire meshi asked for itself ended, the
// queue asks for the next one. Where another process has the operation now, or
// ended it, this one writes nothing and tells nobody (standAside).
func (r *HostReconciler) finish(ctx context.Context, h *v1alpha1.MeshiHost, value string, opReq *v1alpha1.OperationRequest, started *metav1.Time, out outcome) (ctrl.Result, error) {
	enabled := false
	if opReq.Action == v1alpha1.ActionAcquire {
		var err error
		if _, enabled, err = r.acquisitionEnabled(ctx, h); err != nil {
			return ctrl.Result{}, err
		}
	}
	now := metav1.NewTime(r.now())
	state, msg := v1alpha1.OperationSucceeded, out.message
	if out.err != nil {
		state, msg = v1alpha1.OperationFailed, out.err.Error()
	}
	msg = truncate(msg, 4096)
	over := out.over
	if over == nil {
		over = h.Status.LastOperation.DeepCopy()
	}
	var change phaseChange
	var ended *v1alpha1.OperationStatus
	recorded := false
	var waited *v1alpha1.HostWaiting
	key := client.ObjectKeyFromObject(h)
	phases := phasesOf(r.Client, h)
	err := patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		if ended = nil; !sameRecord(h.Status.LastOperation, over) {
			return
		}
		waited = h.Status.Waiting.DeepCopy()
		if out.mutate != nil {
			out.mutate(h)
		}
		h.Status.LastOperation = operationStatus(opReq, state, msg, started, &now)
		powerTookOut(h, h.Status.LastOperation)
		if opReq.Action == v1alpha1.ActionAcquire && (started != nil || acquiredReason(h) == v1alpha1.AcquiredInProgress) {
			endAcquisition(h, h.Status.LastOperation, out.checks, enabled, now.Time)
			if out.via != "" {
				acquisitionRecord(h).Via = out.via
			}
		}
		seedHistory(h)
		recorded = recordOperation(h, opReq, state, msg, now.Time)
		change = phases.setPhase(h, now.Time)
		h.Status.ObservedGeneration = h.Generation
		ended = h.Status.LastOperation.DeepCopy()
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			r.admitNext(ctx, key, opReq.ID, opReq.Action, opReq.RequestedBy)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if ended == nil {
		return r.standAside(ctx, h), nil
	}
	recordPhaseEvent(r.Recorder, h, change)
	r.tellWaiting(h, waited)
	if err := r.labelArch(ctx, h, out.arch); err != nil {
		return ctrl.Result{}, err
	}
	if state == v1alpha1.OperationSucceeded {
		r.event(h, nil, corev1.EventTypeNormal, EventOperationSucceeded, opReq.Action, "%s: %s", opReq.Action, msg)
	} else {
		r.event(h, nil, corev1.EventTypeWarning, EventOperationFailed, opReq.Action, "%s failed: %s", opReq.Action, msg)
	}
	if recorded {
		r.auditOperation(ctx, h, ended, "", nil)
	}
	if err := removeOperation(ctx, r.Client, h, value); err != nil {
		return ctrl.Result{}, err
	}
	r.admitNext(ctx, key, opReq.ID, opReq.Action, opReq.RequestedBy)
	return ctrl.Result{}, nil
}

// operationStatus is the status of an operation request, with the
// request's params and force.
func operationStatus(opReq *v1alpha1.OperationRequest, state v1alpha1.OperationState, msg string, started, finished *metav1.Time) *v1alpha1.OperationStatus {
	st := &v1alpha1.OperationStatus{
		ID: opReq.ID, Action: opReq.Action, State: state, Message: msg, RequestedBy: opReq.RequestedBy,
		StartedAt: started, FinishedAt: finished, Force: opReq.Force, Params: maps.Clone(opReq.Params), Reason: cutBytes(opReq.Reason, maxReason),
	}
	if len(st.Params) == 0 {
		st.Params = nil
	}
	if !opReq.RequestedAt.IsZero() {
		st.RequestedAt = ptrTime(opReq.RequestedAt)
	}
	return st
}

func requester(opReq *v1alpha1.OperationRequest) string {
	if opReq.RequestedBy == "" {
		return "someone"
	}
	return opReq.RequestedBy
}

// event records a Kubernetes event; the action is the operation's, or
// "Operation" for a request that names none.
func (r *HostReconciler) event(regarding, related runtime.Object, typ, reason, action, note string, args ...any) {
	if action == "" || len(action) > 128 {
		action = "Operation"
	}
	recordEvent(r.Recorder, regarding, related, typ, reason, action, note, args...)
}
