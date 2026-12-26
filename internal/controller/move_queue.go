// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// moveQueue has the acquire-rescues of an account's hosts start one after the
// other (docs/design.md, "The queue of the moves"): at most
// v1alpha1.MaxMovesAtOnce at a time, but for those that only watch a server
// which did not shut down (onlyWatched), and on Hetzner Robot as many an hour as
// its limit of requests leaves room for (v1alpha1.MovesAnHour). That limit
// counts for the account, whatever its servers are to do afterwards, so every
// account has the queue, and a move that goes back to the disks (then=back)
// is in it too. No other action is: a power action or an inspection starts at
// once. The moves that meshi asked for by itself (returns.go, new_servers.go) are in
// the same queue, behind everybody else's, and at most v1alpha1.MaxOwnMovesAtOnce of
// those at a time is one of them. Once the move of a new server did not go through,
// the account has no other of those for an hour (newPause): what kept that one may
// keep the next.
//
// A move that waits is a request that waits (HostReconciler.wait): it holds no
// worker, and it can be withdrawn. Who is next is worked out from the hosts
// each time (v1alpha1.MovesInLine), as the API does that tells a host's place.
// The queue remembers only which moves this process started: the cache may
// lack them for a moment, and they count for an hour.
type moveQueue struct {
	mu sync.Mutex
	// since is when this process first asked. What was started before it is
	// read from the hosts.
	since time.Time
	// started are the moves that this process started in the last hour, by
	// account.
	started map[types.NamespacedName][]startedMove
	// silent are the moves of meshi's own that had their turn and did not start, as
	// the server answered nothing, by their IDs, and when that was. No other move
	// waits for them: each looks at its server again without a turn, and asks for one
	// once that answers.
	silent map[string]time.Time
	// failed is when the last move of a new server of an account ended that did not
	// go through.
	failed map[types.NamespacedName]time.Time
}

// startedMove is an acquire-rescue that got its turn.
type startedMove struct {
	host types.NamespacedName
	// name is what a message calls the host.
	name string
	id   string
	at   time.Time
	// own says that meshi asked for it by itself.
	own bool
}

// Of the moves' queue.
const (
	// moveLag is how long the cache may take to have the start of a move.
	moveLag = time.Minute
	// moveSoon and moveLater are how long after it a move that waits asks
	// again: one of the next MaxMovesAtOnce, and any other.
	moveSoon  = 15 * time.Second
	moveLater = time.Minute
	// moveHour is what the moves an hour are counted over.
	moveHour = time.Hour
	// newPause is how long after the move of a new server that did not go through the
	// account's next one waits.
	newPause = time.Hour
)

// moveTurn is what the queue says to a move.
type moveTurn struct {
	// now: it starts now. The queue counts it then (leave takes it back).
	now bool
	// before is how many moves of the account that wait start before it.
	before int
	// why is what the moves wait for, in a sentence without its full stop.
	why string
}

// message is why a move waits, for its host's status.
func (t moveTurn) message() string {
	switch t.before {
	case 0:
		return "it is the next move of the account: " + t.why
	case 1:
		return "1 move of the account is before it: " + t.why
	}
	return fmt.Sprintf("%d moves of the account are before it: %s", t.before, t.why)
}

// again is when a move that waits asks again.
func (t moveTurn) again() time.Duration {
	if t.before < v1alpha1.MaxMovesAtOnce {
		return moveSoon
	}
	return moveLater
}

// turn says whether the acquire-rescue id of a host, which is asked for and
// has not started, starts now. rank says who asked for it.
// reader is the cache.
func (q *moveQueue) turn(ctx context.Context, reader client.Reader, opts Options, acct *v1alpha1.MeshiAccount, h *v1alpha1.MeshiHost, id string, rank v1alpha1.MoveRank, now time.Time) (moveTurn, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	own := rank != v1alpha1.MoveOfPerson
	key, host := client.ObjectKeyFromObject(acct), client.ObjectKeyFromObject(h)
	var list v1alpha1.MeshiHostList
	// read only
	if err := reader.List(ctx, &list, client.InNamespace(acct.Namespace), client.UnsafeDisableDeepCopy); err != nil {
		return moveTurn{}, fmt.Errorf("listing the hosts of meshiaccount %s: %w", key, err)
	}
	if q.since.IsZero() {
		q.since = now
	}
	started := slices.DeleteFunc(q.started[key], func(m startedMove) bool { return m.id == id || now.Sub(m.at) >= moveHour })

	// underWay are the hosts whose moves have a place, with what a message calls
	// them, and recent the moves of the last hour by when they began. older are the
	// ones that have a place and began before that, by their IDs: one whose start
	// the provider goes on refusing takes requests in each hour that it lasts.
	// owns are the ones that have a place and that meshi asked for by itself
	underWay, recent, older := map[types.NamespacedName]string{}, map[string]time.Time{}, map[string]string{}
	owns := map[types.NamespacedName]string{}
	// ahead are the moves that started and that the cache still shows waiting
	ahead := map[string]bool{}
	for _, m := range started {
		ahead[m.id] = now.Sub(m.at) < moveLag
	}
	for i := range list.Items {
		o := &list.Items[i]
		if o.Spec.AccountRef.Name != acct.Name {
			continue
		}
		if v1alpha1.Moving(o) && client.ObjectKeyFromObject(o) != host && !onlyWatched(o.Status.LastOperation) {
			underWay[client.ObjectKeyFromObject(o)] = v1alpha1.Title(o)
			older[o.Status.LastOperation.ID] = v1alpha1.Title(o)
			if v1alpha1.IsOwnMove(o.Status.LastOperation.Action, o.Status.LastOperation.RequestedBy) {
				owns[client.ObjectKeyFromObject(o)] = v1alpha1.Title(o)
			}
		}
		if op := o.Status.LastOperation; op != nil && op.State != v1alpha1.OperationPending {
			delete(ahead, op.ID)
		}
		maps.Copy(recent, movesOf(o, q.since, now))
	}
	for _, m := range started {
		recent[m.id] = m.at
	}
	maps.DeleteFunc(older, func(id, _ string) bool { return !recent[id].IsZero() })
	waits := make([]*v1alpha1.MeshiHost, 0, len(list.Items))
	for _, o := range v1alpha1.MovesInLine(list.Items, acct.Namespace, acct.Name) {
		if req := v1alpha1.MoveAsked(o); !ahead[req.ID] && (req.ID == id || q.silent[req.ID].IsZero()) {
			waits = append(waits, o)
		}
	}
	for _, m := range started {
		if ahead[m.id] && m.host != host {
			underWay[m.host] = m.name
			if m.own {
				owns[m.host] = m.name
			}
		}
	}

	t := moveTurn{before: slices.IndexFunc(waits, func(o *v1alpha1.MeshiHost) bool { return o.Name == h.Name })}
	if t.before < 0 {
		t.before = len(waits) // the cache does not have its request yet
	}
	free := v1alpha1.MaxMovesAtOnce - len(underWay)
	t.why = atATimeText(slices.Sorted(maps.Values(underWay)))
	if limit, syncs := v1alpha1.MovesAnHour(acct, opts.syncInterval(acct)); syncs > 0 && limit-len(recent)-len(older) < free {
		free = limit - len(recent) - len(older)
		most, _ := v1alpha1.MovesAnHour(acct, moveHour)
		t.why = movesAnHourText(limit, syncs, int(acct.Status.Hosts), most > 0)
		switch {
		case limit == 0:
		case len(recent) < limit && len(older) > 0:
			t.why += olderMovesText(slices.Sorted(maps.Values(older)))
		default:
			t.why += nextMoveText(limit, slices.Collect(maps.Values(recent)))
		}
	}
	if own && t.before < free {
		// (those before it in the line have their turn before it, or right after)
		ownBefore := 0
		for _, o := range waits[:min(t.before, len(waits))] {
			if v1alpha1.OwnMoveAsked(o) {
				ownBefore++
			}
		}
		if ownBefore+len(owns) >= v1alpha1.MaxOwnMovesAtOnce {
			free, t.why = 0, ownAtATimeText(slices.Sorted(maps.Values(owns)))
		}
	}
	if until := q.pausedUntil(key, list.Items, acct.Name, now); rank == v1alpha1.MoveOfNewServer && now.Before(until) {
		free, t.why = 0, newPauseText(until)
	}
	if t.before < free {
		t.now = true
		started = append(started, startedMove{host: host, name: v1alpha1.Title(h), id: id, at: now, own: own})
	}
	if q.started == nil {
		q.started = map[types.NamespacedName][]startedMove{}
	}
	q.started[key] = started
	return t, nil
}

// newFailed notes that the move of a new server of an account did not go through.
func (q *moveQueue) newFailed(acct types.NamespacedName, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failed == nil {
		q.failed = map[types.NamespacedName]time.Time{}
	}
	q.failed[acct] = now
}

// pausedUntil is until when no other new server of an account is moved, newPause
// after the last such move that did not go through: this process saw it, or a host
// still says so. One that never began asked nothing of the server.
func (q *moveQueue) pausedUntil(key types.NamespacedName, hosts []v1alpha1.MeshiHost, acct string, now time.Time) time.Time {
	last := q.failed[key]
	for i := range hosts {
		op := hosts[i].Status.LastOperation
		if hosts[i].Spec.AccountRef.Name == acct && op != nil && v1alpha1.IsNewServerMove(op.Action, op.RequestedBy, op.Reason) &&
			op.State == v1alpha1.OperationFailed && op.StartedAt != nil && op.FinishedAt != nil && op.FinishedAt.After(last) {
			last = op.FinishedAt.Time
		}
	}
	if last.After(now) {
		last = now // (the clock was set back since)
	}
	return last.Add(newPause)
}

// newPauseText says why the next new server of an account waits.
func newPauseText(until time.Time) string {
	at := until.Add(time.Minute - time.Nanosecond).Truncate(time.Minute)
	return "the last move of a new server did not go through, and meshi moves the next one at " + at.UTC().Format("15:04") + " UTC at the earliest"
}

// leave takes a move back that got its turn and did not start.
func (q *moveQueue) leave(acct types.NamespacedName, id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if started := q.started[acct]; len(started) > 0 {
		q.started[acct] = slices.DeleteFunc(started, func(m startedMove) bool { return m.id == id })
	}
}

// putOff notes that the server of a move of meshi's own answers nothing, and
// answers that it does. No such move lasts longer than returnWithin.
func (q *moveQueue) putOff(id string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.silent == nil {
		q.silent = map[string]time.Time{}
	}
	maps.DeleteFunc(q.silent, func(_ string, at time.Time) bool { return now.Sub(at) > returnWithin })
	q.silent[id] = now
}

func (q *moveQueue) answers(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.silent, id)
}

// isPutOff says whether the server of such a move answered nothing when it was last
// looked at.
func (q *moveQueue) isPutOff(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.silent[id].IsZero()
}

// atATimeText says how many servers of an account are moved at a time, and which
// are now.
func atATimeText(now []string) string {
	text := fmt.Sprintf("meshi moves at most %d servers of an account at a time", v1alpha1.MaxMovesAtOnce)
	if len(now) == 0 {
		return text
	}
	return text + ", now " + andText(now)
}

// ownAtATimeText says how many servers of an account meshi moves by itself at a time,
// and which one now.
func ownAtATimeText(now []string) string {
	text := "meshi moves one server of an account at a time by itself"
	if len(now) == 0 {
		return text
	}
	return text + ", now " + andText(now)
}

// andText is a list of names in a sentence.
func andText(names []string) string {
	last := len(names) - 1
	if last == 0 {
		return names[0]
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// movesAnHourText says why an account's moves an hour are as many as they
// are. Where there are none, a longer syncInterval helps, unless one sync an hour
// is too much already (room).
func movesAnHourText(moves, syncRequests, hosts int, room bool) string {
	count := func(n int, one, more string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, more)
	}
	many, then := count(moves, "move", "moves")+" an hour", ""
	switch {
	case moves > 0:
	case room:
		many, then = "no move starts", "; set a longer syncInterval"
	default:
		many, then = "no move starts", ", and no syncInterval leaves room for a move"
	}
	return fmt.Sprintf("%s, as Robot allows %d requests an hour and listing %s takes %d of them%s",
		many, v1alpha1.RobotRequestsAnHour, count(hosts, "server", "servers"), syncRequests, then)
}

// olderMovesText says which moves count for this hour although they began before
// it.
func olderMovesText(names []string) string {
	if len(names) == 1 {
		return "; the move of " + names[0] + ", which began more than an hour ago, still counts"
	}
	return "; the moves of " + andText(names) + ", which began more than an hour ago, still count"
}

// nextMoveText says when the next move of an account can start whose moves an
// hour have begun: an hour after the oldest of them that still counts then, to
// the minute. "" while fewer than limit have.
func nextMoveText(limit int, began []time.Time) string {
	over := len(began) - limit
	if over < 0 {
		return ""
	}
	slices.SortFunc(began, time.Time.Compare)
	at := began[over].Add(moveHour + time.Minute - time.Nanosecond).Truncate(time.Minute)
	return "; the next starts at " + at.UTC().Format("15:04") + " UTC at the earliest"
}

// movesOf are the acquire-rescues of a host that another meshi started in the
// hour before now, and before since: when, by their IDs. One that never began asked
// nothing of the ISP: somebody withdrew it as it waited, or it was refused. An
// entry of the history without its start, as a meshi before this one wrote them,
// counts by its end, and only where the move went through.
func movesOf(h *v1alpha1.MeshiHost, since, now time.Time) map[string]time.Time {
	counts := func(at *metav1.Time) bool {
		return at != nil && at.Time.Before(since) && now.Sub(at.Time) < moveHour
	}
	began := map[string]time.Time{}
	if op := h.Status.LastOperation; op != nil && op.Action == v1alpha1.ActionAcquireRescue && counts(op.StartedAt) {
		began[op.ID] = op.StartedAt.Time
	}
	for _, e := range slices.Backward(h.Status.History) {
		if now.Sub(e.Time.Time) >= moveHour {
			break
		}
		at := e.StartedAt
		if at == nil && e.State == string(v1alpha1.OperationSucceeded) {
			at = &e.Time
		}
		if e.Type == v1alpha1.HistoryOperation && e.Action == v1alpha1.ActionAcquireRescue && counts(at) {
			began[e.OperationID] = at.Time
		}
	}
	return began
}

// moveWaits is how an acquire-rescue waits whose turn has not come; nil for one
// that starts now. One that cannot work asks for no turn: its first step says
// why.
func (r *HostReconciler) moveWaits(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) (*outcome, error) {
	if v1alpha1.RescueProblem(h, acct) != "" {
		return nil, nil
	}
	turn, err := r.Options.moves.turn(ctx, r.Client, r.Options, acct, h, opReq.ID, v1alpha1.RankOf(opReq), r.now())
	if err != nil || turn.now {
		return nil, err
	}
	return &outcome{message: turn.message(), wait: turn.again(), counts: true}, nil
}
