// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// acquisitionQueue admits the acquisitions meshi asks for by itself
// (docs/design.md, "The queue"). A host that waits for its turn carries no
// request: the queue is worked out from the hosts each time.
//
// The syncs and every worker of the host controller admit, and the cache
// they read may lack a request that was put on a host, or the end of one,
// a moment ago. Counted from the cache alone, several admissions at once
// would each put a host over the bounds, and after several ends at once
// each would find the bounds still reached and nobody would admit. So both
// controllers share one queue, which admits one at a time and remembers
// what this process wrote until the cache has it. After a restart it
// remembers nothing, and the cache has everything.
type acquisitionQueue struct {
	mu sync.Mutex
	// underWay are the hosts with an operation of the queue requested or
	// under way, as of the last admission, and those of which it could not
	// tell: the next one does (look).
	underWay map[types.NamespacedName]queuedOperation
	// ended are the IDs of the operations that ended on a host and that
	// the cache may still show there.
	ended map[types.NamespacedName]string
	// turns say when the queue last asked for a host of an account: the
	// higher, the later; none for an account it has not asked for yet.
	turns map[types.NamespacedName]uint64
	turn  uint64
}

// queuedOperation is an operation of the queue: its ID, empty while it is
// not known whether there is one, and the account of its host.
type queuedOperation struct {
	id      string
	account types.NamespacedName
}

// queued says whether an operation counts in meshi's queue: one meshi
// asked for itself, of an action the table marks so (ActionInfo.Queued).
func queued(action, by string) bool {
	info, ok := lookupAction(action)
	return ok && info.Queued && by == RequestedBy
}

// queuedOn is the operation of the queue that is requested or under way
// on a host; false without one.
func queuedOn(h *v1alpha1.MeshiHost) (queuedOperation, bool) {
	if value := h.Annotations[v1alpha1.AnnotationOperation]; value != "" {
		if req, err := v1alpha1.ParseOperationRequest(value); err == nil && queued(req.Action, req.RequestedBy) {
			return queuedOperation{id: req.ID, account: accountOf(h)}, true
		}
	}
	if op := h.Status.LastOperation; v1alpha1.StepsActive(h) && queued(op.Action, op.RequestedBy) {
		return queuedOperation{id: op.ID, account: accountOf(h)}, true
	}
	return queuedOperation{}, false
}

// accountOf is the key of a host's account.
func accountOf(h *v1alpha1.MeshiHost) types.NamespacedName {
	return types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
}

// maxAutomaticOperations is how many of meshi's queued operations may be
// under way on the hosts of all accounts together: one fewer than the
// workers, so that a person's request always finds one, but at least one.
func (o Options) maxAutomaticOperations() int {
	return max(1, o.MaxConcurrentOperations-1)
}

// end records that an operation of the queue ended on a host: the cache
// may show it there for a while.
func (q *acquisitionQueue) end(host types.NamespacedName, id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.underWay, host)
	if q.ended == nil {
		q.ended = map[types.NamespacedName]string{}
	}
	q.ended[host] = id
}

// holds says whether the queue counts an operation on a host as under way.
func (q *acquisitionQueue) holds(host types.NamespacedName) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.underWay[host]
	return ok
}

// accountTurn is an account whose hosts meshi acquires by itself, as an
// admission finds it.
type accountTurn struct {
	key     types.NamespacedName
	account *v1alpha1.MeshiAccount
	// underWay is how many of its hosts have an operation of the queue.
	underWay int
	// due are its hosts whose acquisition is due, the next one first.
	due []*v1alpha1.MeshiHost
}

// admit asks for an acquire of hosts that are due, while all accounts
// together, and the account of the host, have fewer of meshi's queued
// operations under way than the options allow. It asks no provider.
//
// The place goes to the account with the fewest under way, then to the one
// whose last turn is longest ago, so that an account with many hosts that
// fail keeps no other account out; within an account the hosts go as
// compareDue orders them. It admits for every account, whoever calls: a
// place that one account leaves free is another's.
//
// The hosts come from the cache; known are copies the caller has just
// written, which the cache may not have yet. They say only which hosts are
// due: a request is put on a host whose fresh copy is still due.
//
// The error is of reading the hosts, or of asking for one of the account
// own. Another account's is logged, as a sync tells its errors in its own
// account's status.
func (q *acquisitionQueue) admit(ctx context.Context, p patcher, opts Options, own types.NamespacedName, known []*v1alpha1.MeshiHost, now time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	// read only: every host that is written is copied first
	var accounts v1alpha1.MeshiAccountList
	if err := p.c.List(ctx, &accounts, client.UnsafeDisableDeepCopy); err != nil {
		return fmt.Errorf("listing the meshiaccounts: %w", err)
	}
	var hosts v1alpha1.MeshiHostList
	if err := p.c.List(ctx, &hosts, client.UnsafeDisableDeepCopy); err != nil {
		return fmt.Errorf("listing the meshihosts: %w", err)
	}
	if err := q.look(ctx, p.reader, hosts.Items); err != nil {
		return err
	}

	turns := map[types.NamespacedName]*accountTurn{}
	for i := range accounts.Items {
		a := &accounts.Items[i]
		if v1alpha1.AcquisitionEnabled(a) && !a.Spec.Paused && a.DeletionTimestamp.IsZero() {
			key := client.ObjectKeyFromObject(a)
			turns[key] = &accountTurn{key: key, account: a}
		}
	}
	maps.DeleteFunc(q.turns, func(key types.NamespacedName, _ uint64) bool { return turns[key] == nil })
	for _, op := range q.underWay {
		if a := turns[op.account]; a != nil {
			a.underWay++
		}
	}
	seen := map[types.NamespacedName]bool{}
	consider := func(h *v1alpha1.MeshiHost) {
		key, a := client.ObjectKeyFromObject(h), turns[accountOf(h)]
		if _, busy := q.underWay[key]; busy || seen[key] || a == nil || !acquisitionDue(h, a.account, now) {
			return
		}
		seen[key] = true
		a.due = append(a.due, h)
	}
	for _, h := range known {
		consider(h)
	}
	for i := range hosts.Items {
		consider(&hosts.Items[i])
	}
	for _, a := range turns {
		slices.SortFunc(a.due, compareDue)
	}

	var ownErr error
	for len(q.underWay) < opts.maxAutomaticOperations() {
		a := q.next(turns, opts.MaxAutomaticOperationsPerAccount)
		if a == nil {
			break
		}
		h := a.due[0].DeepCopy()
		a.due = a.due[1:]
		key := client.ObjectKeyFromObject(h)
		asked, err := requestAcquire(ctx, p, h, a.account, now)
		switch {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			// The request may be there all the same, with only the answer
			// lost: then it counts like any other.
			var fresh v1alpha1.MeshiHost
			if rerr := p.reader.Get(ctx, key, &fresh); rerr != nil && !apierrors.IsNotFound(rerr) {
				q.underWay[key] = queuedOperation{account: a.key}
				return fmt.Errorf("%w; reading it again: %w", err, rerr)
			}
			if _, asked = queuedOn(&fresh); asked {
				h = &fresh
				break
			}
			// no more of this account's now: the others must not wait for it
			a.due = nil
			if a.key == own {
				ownErr = err
			} else {
				logf.FromContext(ctx).Error(err, "asking for an acquisition", "host", key)
			}
			continue
		}
		// Its fresh copy may say that it is not due any more, and that may
		// be for an operation of the queue.
		op, ok := queuedOn(h)
		if !ok {
			continue
		}
		q.underWay[key] = op
		a.underWay++
		if asked {
			if q.turns == nil {
				q.turns = map[types.NamespacedName]uint64{}
			}
			q.turn++
			q.turns[a.key] = q.turn
			logf.FromContext(ctx).Info("asked for an acquisition", "host", key)
		}
	}
	return ownErr
}

// look brings underWay and ended in line with the hosts of the cache. An
// operation the cache shows counts unless it ended; one it does not show
// is either too new for it or gone without an end (its request withdrawn
// before it ran, its host deleted), which the API server tells.
func (q *acquisitionQueue) look(ctx context.Context, reader client.Reader, hosts []v1alpha1.MeshiHost) error {
	found := map[types.NamespacedName]queuedOperation{}
	for i := range hosts {
		if op, ok := queuedOn(&hosts[i]); ok {
			found[client.ObjectKeyFromObject(&hosts[i])] = op
		}
	}
	for key, id := range q.ended {
		if op, ok := found[key]; ok && op.id == id {
			delete(found, key)
		} else {
			// The cache has its end by now. Were it behind even the request,
			// the operation would count again until the host's reconcile that
			// the request's removal brings finds none (admitLeft).
			delete(q.ended, key)
		}
	}
	for key := range q.underWay {
		if _, ok := found[key]; ok {
			continue
		}
		var h v1alpha1.MeshiHost
		if err := reader.Get(ctx, key, &h); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("reading meshihost %s: %w", key, err)
		}
		if op, ok := queuedOn(&h); ok {
			found[key] = op
		}
	}
	q.underWay = found
	return nil
}

// next is the account whose turn it is: of those with a host that is due
// and fewer than limit under way, the one with the fewest, then the one
// asked for longest ago, then the one whose next host comes first; nil
// without one.
func (q *acquisitionQueue) next(turns map[types.NamespacedName]*accountTurn, limit int) *accountTurn {
	var first *accountTurn
	for _, a := range turns {
		if len(a.due) == 0 || a.underWay >= limit {
			continue
		}
		if first == nil || cmp.Or(
			cmp.Compare(a.underWay, first.underWay),
			cmp.Compare(q.turns[a.key], q.turns[first.key]),
			compareDue(a.due[0], first.due[0]),
			strings.Compare(a.key.String(), first.key.String()),
		) < 0 {
			first = a
		}
	}
	return first
}

// compareDue orders the hosts of an account that are due: those that wait
// for their first acquisition before those whose last one failed, so that
// servers that never answer keep no new host waiting; among the first the
// one a listing had first, then the name; among the second the one that
// failed longest ago.
func compareDue(a, b *v1alpha1.MeshiHost) int {
	return cmp.Or(
		failedAt(a).Compare(failedAt(b)),
		firstSeen(a).Compare(firstSeen(b)),
		strings.Compare(a.Name, b.Name),
	)
}

// failedAt is when the acquisition of a host whose last one failed did;
// zero for any other host.
func failedAt(h *v1alpha1.MeshiHost) time.Time {
	if rec := h.Status.Acquisition; acquiredReason(h) == v1alpha1.AcquiredFailed && rec != nil && rec.FailedAt != nil {
		return rec.FailedAt.Time
	}
	return time.Time{}
}

// firstSeen is when a listing first had a host's server; when the host
// was created, while no sync has recorded it yet.
func firstSeen(h *v1alpha1.MeshiHost) time.Time {
	if h.Status.FirstSeen != nil {
		return h.Status.FirstSeen.Time
	}
	return h.CreationTimestamp.Time
}

// requestAcquire puts meshi's acquire request on a host that is still due
// on the copy the request is written to; false when it was not. h is that
// copy then.
func requestAcquire(ctx context.Context, p patcher, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, now time.Time) (bool, error) {
	req := operationRequest(v1alpha1.ActionAcquire, now)
	asked := false
	err := patchMeta(ctx, p, h, true, func(h *v1alpha1.MeshiHost) {
		asked = acquisitionDue(h, acct, now)
		if !asked {
			return
		}
		if h.Annotations == nil {
			h.Annotations = map[string]string{}
		}
		h.Annotations[v1alpha1.AnnotationOperation] = req.String()
	})
	return asked, err
}

// admitNext has the queue ask for the next acquisitions once an operation
// of it ended on a host, so that a large account does not wait for its
// next sync between two hosts. An operation of another kind may have taken
// the place of the queue's on the host: that one is gone then too.
func (r *HostReconciler) admitNext(ctx context.Context, host types.NamespacedName, id, action, by string) {
	if !queued(action, by) {
		r.admitLeft(ctx, host)
		return
	}
	r.Options.queue.end(host, id)
	r.admit(ctx)
}

// admitLeft has the queue ask for the next acquisitions when it counts an
// operation as under way on a host where the caller found none: its
// request was withdrawn before it ran, or the host deleted.
func (r *HostReconciler) admitLeft(ctx context.Context, host types.NamespacedName) {
	if r.Options.queue.holds(host) {
		r.admit(ctx)
	}
}

// admit has the queue ask for the next acquisitions. What goes wrong is
// logged only: the next sync asks again.
func (r *HostReconciler) admit(ctx context.Context) {
	if err := r.Options.queue.admit(ctx, r.patcher(), r.Options, types.NamespacedName{}, nil, r.now()); err != nil {
		logf.FromContext(ctx).Error(err, "asking for the next acquisitions")
	}
}
