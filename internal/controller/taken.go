// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Two processes of meshi may both believe that they run the operations: one
// that was paused, or cut off, goes on for a moment after another one took
// over. This file has the one that comes second leave an operation alone. What
// restarts a server or writes to it is sent only after a write of
// status.lastOperation that says so, and that write is made only over the
// record that this process knows: an operation begins over the one it was
// decided on (sameRecord), and a run of a step writes over what it found and
// what it wrote itself (stepRun.holds). Where another record is there, nothing
// is sent, nothing is written and nobody is told of a failure: this process
// stands aside (standAside).
//
// It cannot see what was on its way to a server or an ISP when its process was
// paused, nor that another process still runs a step whose start was recorded
// before this one read the host: it takes that up as after a crash.

// errTaken is the error of a record that found another process at the step. It
// is an errGaveUp: the step stops before its side effect.
var errTaken = fmt.Errorf("another meshi runs the operation: %w", errGaveUp)

// opRecord is what tells the record of an operation from another one. Times
// are in seconds, as the API server keeps them.
type opRecord struct {
	id, step, progress string
	state              v1alpha1.OperationState
	started            int64
	cleaning           bool
	mark               stepMark
}

// stepMark is how far the record says that a step is: when it started (0:
// not yet), and its checkpoint.
type stepMark struct {
	started    int64
	checkpoint string
}

func opRecordOf(op *v1alpha1.OperationStatus) opRecord {
	if op == nil {
		return opRecord{}
	}
	rec := opRecord{id: op.ID, step: op.Step, progress: op.Progress, state: op.State, cleaning: op.Cleanup != nil, mark: markOf(op)}
	if op.StartedAt != nil {
		rec.started = op.StartedAt.Unix()
	}
	return rec
}

func markOf(op *v1alpha1.OperationStatus) stepMark {
	m := stepMark{checkpoint: op.Checkpoint}
	if op.StepStartedAt != nil {
		m.started = op.StepStartedAt.Unix()
	}
	return m
}

// sameRecord says whether two copies of a host's last operation are of the
// same record; nil: none.
func sameRecord(a, b *v1alpha1.OperationStatus) bool { return opRecordOf(a) == opRecordOf(b) }

// holds says whether h still has the operation at the step of this run, and as
// the run found it or wrote it.
func (s *stepRun) holds(h *v1alpha1.MeshiHost) bool {
	op := h.Status.LastOperation
	return sameStep(op, s.id, s.step, s.cleaning) && slices.Contains(s.marks, markOf(op))
}

// write is patchStatus on a copy of the run's host, with mutate only while the
// run holds the operation there; it says whether it did. A write that failed
// may be there all the same, since only its answer may be lost: the run goes
// on from either, until a write that was stored says which it is. Where the run
// does not hold the operation any more, it is over (lost).
func (s *stepRun) write(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, mutate func(h *v1alpha1.MeshiHost)) (bool, error) {
	held, version := false, h.ResourceVersion
	var wrote stepMark
	err := patchStatus(ctx, p, h, func(h *v1alpha1.MeshiHost) {
		if held = s.holds(h); held {
			mutate(h)
			wrote = markOf(h.Status.LastOperation)
		}
	})
	switch {
	case !held && err == nil:
		s.lost()
	case !held:
	case err != nil, h.ResourceVersion == version:
		// Where nothing was to change, nothing was sent: that says nothing of
		// a write before it that failed.
		s.marks = append(s.marks, wrote)
	default:
		// (the run's copy may be the one before)
		s.marks = []stepMark{markOf(s.host.Status.LastOperation), wrote}
	}
	return held, err
}

// lost ends the run, as another process has the operation. Its context ends
// too: a progress line comes right before a side effect, and has no error to
// stop it with.
func (s *stepRun) lost() {
	s.taken = true
	if s.stop != nil {
		s.stop()
	}
}

// disksPatcher writes to the MeshiHostDisks of h for an operation, while mine
// says of the host that this process has it. That object does not say who runs
// the operation, so the host is read before each try. The write is locked to the
// copy it was made from: where another process wrote there meanwhile, it is
// tried again, and the host read again.
//
// A process that wakes up late could do harm there: beside a decision marked as
// used by an install, status.written of that install tells the next one not to
// compare those disks with the decision.
func (r *HostReconciler) disksPatcher(h *v1alpha1.MeshiHost, mine func(h *v1alpha1.MeshiHost) bool) patcher {
	p, key := r.patcher(), client.ObjectKeyFromObject(h)
	p.before = func(ctx context.Context) error {
		now, err := r.freshHost(ctx, key)
		if err == nil && !mine(now) {
			err = errTaken
		}
		return err
	}
	return p
}

// disksOf is disksPatcher for the operation id, of one step.
func (r *HostReconciler) disksOf(h *v1alpha1.MeshiHost, id string) patcher {
	return r.disksPatcher(h, func(h *v1alpha1.MeshiHost) bool { return runs(h, id) })
}

// disks is disksPatcher for a run of a step, which is over where another process
// has the operation.
func (s *stepRun) disks() patcher {
	return s.r.disksPatcher(s.host, func(h *v1alpha1.MeshiHost) bool {
		if s.holds(h) {
			return true
		}
		s.lost()
		return false
	})
}

// still is errTaken where another process has the operation: the host is read past
// the cache. It stands before a command that has no record of its own, as it does
// nothing where it comes twice, but does harm where it comes late.
func (s *stepRun) still(ctx context.Context) error { return s.disks().before(ctx) }

// writer is how something writes to a host, and to its MeshiHostDisks, only while
// this process has what it writes for.
type writer struct {
	// disks is a patcher for the MeshiHostDisks (disksPatcher).
	disks patcher
	// host is patchStatus, with mutate only then; it says whether it did.
	host func(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, mutate func(h *v1alpha1.MeshiHost)) (bool, error)
}

// over is the writer of what is found, or decided, while no operation runs: it writes
// for as long as the host has decided, the record of its last operation as this process
// went by it. A login before a move takes a while, and another process may begin that
// move meanwhile, or end it.
func (r *HostReconciler) over(h *v1alpha1.MeshiHost, decided *v1alpha1.OperationStatus) writer {
	decided = decided.DeepCopy()
	same := func(h *v1alpha1.MeshiHost) bool { return sameRecord(h.Status.LastOperation, decided) }
	return writer{
		disks: r.disksPatcher(h, same),
		host: func(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, mutate func(h *v1alpha1.MeshiHost)) (held bool, err error) {
			err = patchStatus(ctx, p, h, func(h *v1alpha1.MeshiHost) {
				if held = same(h); held {
					mutate(h)
				}
			})
			return held, err
		},
	}
}

// writer is the one of a run of a step.
func (s *stepRun) writer() writer { return writer{disks: s.disks(), host: s.write} }

// asideTime is how long a process stands aside from an operation of several
// steps that does not move: longer than two processes lead beside each other.
const asideTime = time.Minute

// asideFor is how long a process stands aside from an operation: as long as
// one of a single step may run, at most (HostReconciler.run), with asideTime for
// the write of its end.
func asideFor(op *v1alpha1.OperationStatus) time.Duration {
	info, _ := lookupAction(op.Action)
	if info.MultiStep() {
		return asideTime
	}
	return oneStepLimit(info, op.Action) + waitingLimit + newLoginLimit + asideTime
}

// asides holds, in memory only, the operations that this process leaves to
// another one.
type asides struct {
	mu sync.Mutex
	of map[types.NamespacedName]aside
}

// aside is one of them: its record as last seen, and until when this process
// waits for it to change.
type aside struct {
	record opRecord
	until  time.Time
}

// begin notes that another process runs op, and says for how long this one
// leaves it alone.
func (a *asides) begin(key types.NamespacedName, op *v1alpha1.OperationStatus, now time.Time) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	wait := asideFor(op)
	a.of[key] = aside{record: opRecordOf(op), until: now.Add(wait)}
	return wait
}

// left is how much longer this process leaves the operation of a host alone,
// op as it is now; 0: it does not. As long as the record moves, another
// process is there.
func (a *asides) left(key types.NamespacedName, op *v1alpha1.OperationStatus, now time.Time) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	as, ok := a.of[key]
	if !ok {
		return 0
	}
	if rec := opRecordOf(op); rec != as.record && rec.state == v1alpha1.OperationRunning {
		as = aside{record: rec, until: now.Add(asideFor(op))}
		a.of[key] = as
	} else if rec != as.record || !now.Before(as.until) {
		delete(a.of, key)
		return 0
	}
	return as.until.Sub(now)
}

// drop forgets a host that is gone.
func (a *asides) drop(key types.NamespacedName) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.of, key)
}

// standAside leaves the operation that h has to the process that wrote its
// record. This one looks at the host again when that has had its time, and goes
// on with the operation then as after a crash; one that does not run any more is
// decided on anew right away.
func (r *HostReconciler) standAside(ctx context.Context, h *v1alpha1.MeshiHost) ctrl.Result {
	op := h.Status.LastOperation
	if op == nil || op.State != v1alpha1.OperationRunning {
		return ctrl.Result{RequeueAfter: stepRequeue}
	}
	wait := r.Options.asides.begin(client.ObjectKeyFromObject(h), op, r.now())
	logf.FromContext(ctx).Info("another meshi runs the operation of the host: this one leaves it alone, and looks again later", "operation", op.ID, "action", op.Action, "lookAgainIn", wait)
	return ctrl.Result{RequeueAfter: wait}
}
