// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The tests of the queue of an account's moves into the rescue system.

// line is an account and its hosts in a store of their own, whose moves ask for
// their turns.
type line struct {
	t    *testing.T
	c    client.Client
	acct *v1alpha1.MeshiAccount
	q    *moveQueue
	now  time.Time
}

func newLine(t *testing.T, typ v1alpha1.ProviderType, servers int32, interval time.Duration) *line {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return &line{t: t, c: fake.NewClientBuilder().WithScheme(scheme).Build(), q: &moveQueue{}, now: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), acct: &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "main"},
		Spec:       v1alpha1.MeshiAccountSpec{Type: typ, SyncInterval: &metav1.Duration{Duration: interval}},
		Status:     v1alpha1.MeshiAccountStatus{Hosts: servers},
	}}
}

// asks adds a host whose move somebody asked for now; what changes it as the
// test wants it.
func (l *line) asks(name string, what func(*v1alpha1.MeshiHost)) *v1alpha1.MeshiHost {
	l.t.Helper()
	req := v1alpha1.OperationRequest{ID: "id-" + name, Action: v1alpha1.ActionAcquireRescue, RequestedAt: l.now, Params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}}
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name, Annotations: map[string]string{v1alpha1.AnnotationOperation: req.String()}},
		Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "main"}}}
	if what != nil {
		what(h)
	}
	if err := l.c.Create(context.Background(), h); err != nil {
		l.t.Fatal(err)
	}
	return h
}

func (l *line) turn(name string) moveTurn {
	l.t.Helper()
	h := &v1alpha1.MeshiHost{}
	if err := l.c.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: name}, h); err != nil {
		h = &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name}} // (not there yet)
	}
	rank := v1alpha1.MoveOfPerson
	if req := v1alpha1.MoveAsked(h); req != nil {
		rank = v1alpha1.RankOf(req)
	}
	got, err := l.q.turn(context.Background(), l.c, Options{}.withDefaults(nil), l.acct, h, "id-"+name, rank, l.now)
	if err != nil {
		l.t.Fatal(err)
	}
	return got
}

// expect checks that a move starts now, for "", or what it waits for.
func (l *line) expect(name, waits string) {
	l.t.Helper()
	got := l.turn(name)
	if got.now != (waits == "") || !got.now && got.message() != waits {
		l.t.Errorf("%s: starts now: %t, %q; want %q", name, got.now, got.message(), waits)
	}
}

// is changes what the store says of a host's operation.
func (l *line) is(name string, state v1alpha1.OperationState, cleans bool) {
	l.t.Helper()
	l.changes(name, moves(state, l.now, cleans))
}

func (l *line) changes(name string, what func(*v1alpha1.MeshiHost)) {
	l.t.Helper()
	h := &v1alpha1.MeshiHost{}
	if err := l.c.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: name}, h); err != nil {
		l.t.Fatal(err)
	}
	what(h)
	if err := l.c.Update(context.Background(), h); err != nil {
		l.t.Fatal(err)
	}
}

// moves is a host's move that is in this state, and began at began.
func moves(state v1alpha1.OperationState, began time.Time, cleans bool) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		at := metav1.NewTime(began)
		op := &v1alpha1.OperationStatus{ID: "id-" + h.Name, Action: v1alpha1.ActionAcquireRescue, State: state, Step: v1alpha1.StepEnterRescue, StartedAt: &at,
			Params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}}
		if cleans {
			op.Cleanup = &v1alpha1.OperationCleanup{Reason: "Failed"}
		}
		if h.Status.LastOperation = op; isFinal(state) {
			h.Annotations = nil
		}
	}
}

const atATime = "meshi moves at most 3 servers of an account at a time"

// TestMoveTurns: three moves of an account at a time, in the order in which they
// were asked for, those that clean up included; the others say how many are
// before them, and what they wait for.
func TestMoveTurns(t *testing.T) {
	l := newLine(t, cloudType, 40, 15*time.Minute)
	for i := range 6 {
		l.asks(fmt.Sprintf("host-%d", i), nil)
		l.now = l.now.Add(time.Second)
	}
	l.asks("elsewhere", func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "other" })
	l.asks("elsewhere-too", func(h *v1alpha1.MeshiHost) {
		moves(v1alpha1.OperationRunning, l.now, false)(h)
		h.Spec.AccountRef.Name = "other"
	})
	// whichever asks first, and however often
	l.expect("host-5", "5 moves of the account are before it: "+atATime)
	l.expect("host-3", "3 moves of the account are before it: "+atATime)
	l.expect("host-1", "")
	l.expect("host-0", "")
	l.expect("host-2", "")
	// the store has none of them started yet, and they count all the same
	const three = atATime + ", now host-0, host-1 and host-2"
	l.expect("host-3", "it is the next move of the account: "+three)
	l.expect("host-4", "1 move of the account is before it: "+three)
	for i := range 3 {
		l.is(fmt.Sprintf("host-%d", i), v1alpha1.OperationRunning, i == 0)
	}
	l.now = l.now.Add(10 * time.Minute)
	l.expect("host-3", "it is the next move of the account: "+three)
	if again := l.turn("host-3").again(); again != moveSoon {
		t.Errorf("the next one asks again after %s", again)
	}
	if again := (moveTurn{before: 3}).again(); again != moveLater {
		t.Errorf("a later one asks again after %s", again)
	}
	l.is("host-0", v1alpha1.OperationFailed, false)
	l.expect("host-4", "1 move of the account is before it: "+atATime+", now host-1 and host-2")
	l.expect("host-3", "")
	// it did not start after all: the turn is the next one's
	l.q.leave(client.ObjectKeyFromObject(l.acct), "id-host-3")
	l.expect("host-3", "")
	const others = atATime + ", now host-1, host-2 and host-3"
	l.expect("host-4", "it is the next move of the account: "+others)
	// one that the store does not have yet comes last
	l.expect("host-9", "2 moves of the account are before it: "+others)
}

// TestMoveKeepsItsPlace: a move has its place while its server shuts down, and
// while its cleanup brings the server back or owes it a start. One whose cleanup
// only watches a server that did not shut down has none: that takes up to a
// quarter of an hour, and the others need not wait for it.
func TestMoveKeepsItsPlace(t *testing.T) {
	l := newLine(t, cloudType, 40, 15*time.Minute)
	at := ptrTime(l.now)
	pressed := func() *shutRecord { return &shutRecord{ArmedAt: at, PressedAt: at, Accepted: true} }
	back := func(b *rescueBack) *rescueAcquisition {
		return &rescueAcquisition{rescueRecord: rescueRecord{Shut: pressed(), Back: b}}
	}
	down := back(nil)
	down.Shut.Down = true
	reset := back(nil)
	reset.ResetAt = at
	for _, tc := range []struct {
		name   string
		cleans bool
		cp     *rescueAcquisition
		place  bool
	}{
		{"it shuts down", false, back(nil), true},
		{"the cleanup watches it", true, back(nil), false},
		{"and says how it looks", true, back(&rescueBack{}), false},
		{"it went off, and is owed a start", true, down, true},
		{"it was started from its disks", true, back(&rescueBack{SentAt: at}), true},
		{"it was started into the rescue system", true, reset, true},
		{"it was never asked to shut down", true, &rescueAcquisition{rescueRecord: rescueRecord{Shut: &shutRecord{ArmedAt: at}}}, true},
		{"nobody can read what it recorded", true, nil, true},
	} {
		op := &v1alpha1.OperationStatus{Checkpoint: "[]"}
		if tc.cp != nil {
			op.Checkpoint = tc.cp.String()
		}
		if tc.cleans {
			op.Cleanup = &v1alpha1.OperationCleanup{Reason: "Failed"}
		}
		if got := !onlyWatched(op); got != tc.place {
			t.Errorf("%s: has a place: %t", tc.name, got)
		}
	}

	for i := range 4 {
		l.asks(fmt.Sprintf("host-%d", i), nil)
		l.now = l.now.Add(time.Second)
		if i < 3 {
			l.expect(fmt.Sprintf("host-%d", i), "")
			l.is(fmt.Sprintf("host-%d", i), v1alpha1.OperationRunning, false)
		}
	}
	l.expect("host-3", "it is the next move of the account: "+atATime+", now host-0, host-1 and host-2")
	l.changes("host-1", func(h *v1alpha1.MeshiHost) {
		h.Status.LastOperation.Cleanup = &v1alpha1.OperationCleanup{Reason: "Failed"}
		h.Status.LastOperation.Checkpoint = back(nil).String()
	})
	l.expect("host-3", "")
}

// TestMovesAnHourOfRobot: a Robot account starts as many moves in an hour as the
// requests that its syncs take leave room for. Those count that ended, and those
// that another meshi started before this one; but not one that never began.
func TestMovesAnHourOfRobot(t *testing.T) {
	l := newLine(t, robotType, 20, 30*time.Minute) // 5 an hour
	const five = "5 moves an hour, as Robot allows 200 requests an hour and listing 20 servers takes 42 of them; the next starts at "
	ago := func(d time.Duration) time.Time { return l.now.Add(-d) }
	entry := func(id string, at time.Time) v1alpha1.HistoryEntry {
		return v1alpha1.HistoryEntry{Time: metav1.NewTime(at), Type: v1alpha1.HistoryOperation, Action: v1alpha1.ActionAcquireRescue, OperationID: id, State: "Succeeded"}
	}
	// the meshi before: one that ended, one whose host did more since, one that
	// is more than an hour ago, and another action
	l.asks("a-ended", moves(v1alpha1.OperationSucceeded, ago(20*time.Minute), false))
	l.asks("b-more", func(h *v1alpha1.MeshiHost) {
		h.Annotations = nil
		h.Status.History = []v1alpha1.HistoryEntry{entry("b-old", ago(90*time.Minute)), entry("b-1", ago(50*time.Minute)), {Time: metav1.NewTime(ago(40 * time.Minute)), Type: v1alpha1.HistoryOperation, Action: v1alpha1.ActionReset, OperationID: "b-2"}}
	})
	l.asks("c-old", moves(v1alpha1.OperationSucceeded, ago(61*time.Minute), false))
	// nor do those that somebody withdrew while they waited, or that were refused
	l.asks("d-withdrawn", func(h *v1alpha1.MeshiHost) {
		h.Annotations = nil
		for i := range 5 {
			req := &v1alpha1.OperationRequest{ID: fmt.Sprintf("d-%d", i), Action: v1alpha1.ActionAcquireRescue, RequestedBy: "user:alice"}
			h.Status.LastOperation = operationStatus(req, v1alpha1.OperationFailed, msgWithdrawn, nil, ptrTime(ago(30*time.Minute)))
			recordOperation(h, req, v1alpha1.OperationFailed, msgWithdrawn, ago(30*time.Minute))
		}
	})
	for i := range 5 {
		l.asks(fmt.Sprintf("host-%d", i), nil)
	}
	for i := range 3 {
		l.expect(fmt.Sprintf("host-%d", i), "")
		l.is(fmt.Sprintf("host-%d", i), v1alpha1.OperationSucceeded, false)
	}
	const early = " UTC at the earliest"
	// b-1 was at 8:10
	l.expect("host-3", "it is the next move of the account: "+five+"09:10"+early)
	l.expect("host-4", "1 move of the account is before it: "+five+"09:10"+early)
	l.now = l.now.Add(11 * time.Minute)
	l.expect("host-3", "")
	// a-ended was at 8:40
	l.expect("host-4", "it is the next move of the account: "+five+"09:40"+early)
	// the setting changes, and with it the limit: 6 an hour
	l.acct.Spec.SyncInterval = &metav1.Duration{Duration: time.Hour}
	l.expect("host-4", "")

	// one an hour
	const one = "it is the next move of the account: 1 move an hour, as Robot allows 200 requests an hour and listing 40 servers takes 164 of them"
	l = newLine(t, robotType, 40, 15*time.Minute)
	l.asks("host-0", nil)
	l.asks("host-1", nil)
	l.expect("host-0", "")
	l.is("host-0", v1alpha1.OperationSucceeded, false)
	l.now = l.now.Add(30 * time.Second)
	l.expect("host-1", one+"; the next starts at 10:00 UTC at the earliest")
	l.now = l.now.Add(time.Hour)
	l.expect("host-1", "")

	// one that failed after it began counts from its start, whatever its host did
	// since
	l = newLine(t, robotType, 40, 15*time.Minute)
	l.asks("a-failed", func(h *v1alpha1.MeshiHost) {
		h.Annotations = nil
		req := &v1alpha1.OperationRequest{ID: "a-1", Action: v1alpha1.ActionAcquireRescue, RequestedBy: "user:alice"}
		h.Status.LastOperation = operationStatus(req, v1alpha1.OperationFailed, "no answer", ptrTime(ago(50*time.Minute)), ptrTime(ago(20*time.Minute)))
		recordOperation(h, req, v1alpha1.OperationFailed, "no answer", ago(20*time.Minute))
		h.Status.LastOperation = nil
	})
	l.asks("host-0", nil)
	l.expect("host-0", one+"; the next starts at 09:10 UTC at the earliest")
	l.now = l.now.Add(11 * time.Minute)
	l.expect("host-0", "")
}

// TestLongMoveCounts: a move that began more than an hour ago and still has its
// place counts for the moves of this hour, as one whose start Robot goes on refusing
// takes as many requests in it; not one that only watches its server, or ended. So
// it is where this meshi started it, and where another one did.
func TestLongMoveCounts(t *testing.T) {
	const why = "it is the next move of the account: 1 move an hour, as Robot allows 200 requests an hour and listing 40 servers takes 164 of them; "
	for _, restarted := range []bool{false, true} {
		l := newLine(t, robotType, 40, 15*time.Minute)
		l.asks("host-0", nil)
		l.expect("host-0", "")
		l.is("host-0", v1alpha1.OperationRunning, true)
		l.now = l.now.Add(5 * time.Hour)
		if restarted {
			l.q = &moveQueue{}
		}
		l.asks("host-1", nil)
		l.expect("host-1", why+"the move of host-0, which began more than an hour ago, still counts")
		l.asks("a-too", moves(v1alpha1.OperationRunning, l.now.Add(-2*time.Hour), true))
		l.expect("host-1", why+"the moves of a-too and host-0, which began more than an hour ago, still count")
		watches := &rescueAcquisition{rescueRecord: rescueRecord{Shut: &shutRecord{ArmedAt: ptrTime(l.now), PressedAt: ptrTime(l.now), Accepted: true}}}
		l.changes("a-too", func(h *v1alpha1.MeshiHost) { h.Status.LastOperation.Checkpoint = watches.String() })
		l.changes("host-0", moves(v1alpha1.OperationFailed, l.now.Add(-5*time.Hour), true))
		l.expect("host-1", "")
	}
}

// TestNoRoomForAMove: the syncs of a Robot account take so many of its requests that
// a server which is shut down could not be started again. No move starts, however
// long it waits, and it says what helps; it starts once the syncs leave room.
func TestNoRoomForAMove(t *testing.T) {
	l := newLine(t, robotType, 48, 15*time.Minute)
	l.asks("host-0", nil)
	l.asks("host-1", nil)
	const why = "no move starts, as Robot allows 200 requests an hour and listing 48 servers takes 196 of them; set a longer syncInterval"
	for range 3 {
		l.expect("host-0", "it is the next move of the account: "+why)
		l.expect("host-1", "1 move of the account is before it: "+why)
		l.now = l.now.Add(time.Hour)
	}
	l.acct.Spec.SyncInterval = &metav1.Duration{Duration: 30 * time.Minute}
	l.expect("host-0", "")

	l = newLine(t, robotType, 180, time.Hour)
	l.asks("host-0", nil)
	l.expect("host-0", "it is the next move of the account: no move starts, as Robot allows 200 requests an hour and listing 180 servers takes 181 of them, and no syncInterval leaves room for a move")
}

// TestRequestsOfAMove counts what a move asks Robot, so that v1alpha1.RequestsAMove
// and the reserve are right: an ordinary one stays well below what is counted for
// it. One whose server is slow to go down and answers nothing takes a few more, and
// two more where it goes down after meshi gave up; no more take one that was off and
// never answers, and one whose start got no answer. Three whose start or switch-off
// Robot refuses, or never answers, which keep their places, still leave something of
// the hour.
func TestRequestsOfAMove(t *testing.T) {
	s := needSuite(t)
	silent := func(after time.Duration) func(*rescueHost) {
		return func(d *rescueHost) {
			quiet := d.silence()
			d.ignoreButton(true)
			d.slow = after
			d.looked = func() {
				quiet.Store(recordOf(d.host()).pressed() && d.srv.System() == installtest.SystemRunning)
			}
		}
	}
	// lost has Robot answer the starts of a server that is off with a gateway's
	// error, this many times, and not do them
	lost := func(times int) func(*rescueHost) {
		answer := fakeAnswer{http.StatusGatewayTimeout, "ERROR"}
		return func(d *rescueHost) {
			d.refuses = func(int) *fakeAnswer {
				if times == 0 || d.srv.System() != installtest.SystemOff || !strings.HasPrefix(d.calls[len(d.calls)-1], http.MethodPost+" /reset/") {
					return nil
				}
				times--
				return &answer
			}
		}
	}
	const most, slow, late, refused = 16, 26, 28, 52
	for _, tc := range []struct {
		name, then string
		hard       bool
		setup      func(*rescueHost)
		want       int
	}{
		{"goes down at once", v1alpha1.ThenWait, false, nil, most},
		{"and back to its disks", v1alpha1.ThenBack, false, nil, most},
		{"was off", v1alpha1.ThenBack, false, func(d *rescueHost) { d.srv.PowerOff() }, most},
		{"runs on, and may be reset", v1alpha1.ThenBack, true, func(d *rescueHost) { d.ignoreButton(true) }, most},
		{"goes down after 14 minutes, and answers nothing", v1alpha1.ThenBack, false, silent(14 * time.Minute), slow},
		{"goes down after 27 minutes, and answers nothing", v1alpha1.ThenBack, false, silent(27 * time.Minute), late},
		{"runs on, and answers nothing", v1alpha1.ThenBack, false, silent(24 * time.Hour), slow},
		{"never answers in the rescue system", v1alpha1.ThenBack, false, func(d *rescueHost) { d.goesSilent() }, slow},
		{"was off, and never answers in the rescue system", v1alpha1.ThenBack, false, func(d *rescueHost) { d.srv.PowerOff(); d.goesSilent() }, slow},
		{"was off, and runs its own system", v1alpha1.ThenBack, false, func(d *rescueHost) {
			d.srv.PowerOff()
			d.srv.Configure(disksFirst)
			quiet := d.silence()
			d.looked = func() { quiet.Store(recordOf(d.host()).Own != nil) }
		}, slow},
		{"was off, and nobody can switch it off again", v1alpha1.ThenBack, false, func(d *rescueHost) {
			d.srv.PowerOff()
			d.afterEffect("power-on 1", func() {
				d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusConflict, Code: "RESET_FAILED"})
			})
		}, refused},
		{"was off, and its switch-off never gets an answer", v1alpha1.ThenBack, false, func(d *rescueHost) {
			d.srv.PowerOff()
			d.afterEffect("power-on 1", func() {
				d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusGatewayTimeout, Code: "ERROR"})
			})
		}, refused},
		{"its start gets no answer once", v1alpha1.ThenBack, false, lost(1), slow},
		{"its start never gets an answer", v1alpha1.ThenBack, false, lost(-1), refused},
		{"is off, and nobody can start it", v1alpha1.ThenWait, false, func(d *rescueHost) {
			d.afterEffect("power-off 1", func() {
				d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusConflict, Code: "RESET_FAILED"})
			})
		}, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.withData()
			if tc.setup != nil {
				tc.setup(d)
			}
			d.everyLook = true
			before, began := len(d.calls), d.clock.Now()
			d.moveHard(tc.then, tc.hard)
			got := 0 // in the first hour
			h := d.until("", func(*v1alpha1.MeshiHost) bool {
				if d.clock.Now().Sub(began) >= moveHour {
					return true
				}
				got = len(d.calls) - before
				return false
			})
			if isFinal(h.Status.LastOperation.State) {
				got = len(d.calls) - before
			}
			t.Logf("%d requests in %s, %s", got, d.clock.Now().Sub(began), h.Status.LastOperation.State)
			if got > tc.want {
				t.Errorf("%d requests, want %d at most: %q", got, tc.want, d.calls[before:])
			}
		})
	}
	// what that is for the account
	if most > v1alpha1.RequestsAMove || v1alpha1.MaxMovesAtOnce*refused > v1alpha1.RobotRequestsAnHour*4/5 {
		t.Errorf("a move is counted with %d requests, %d at a time", v1alpha1.RequestsAMove, v1alpha1.MaxMovesAtOnce)
	}
	for _, servers := range []int32{1, 5, 12, 40, 100} {
		a := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Type: robotType}, Status: v1alpha1.MeshiAccountStatus{Hosts: servers}}
		// as docs/accounts.md recommends the interval
		interval := max(15*time.Minute, time.Duration(servers+1)*36*time.Second)
		if moves, syncs := v1alpha1.MovesAnHour(a, interval); moves*slow+syncs > v1alpha1.RobotRequestsAnHour-10 {
			t.Errorf("%d servers: %d slow moves and %d requests of the syncs leave nothing to anybody", servers, moves, syncs)
		}
	}
}

// others are further hosts of the account, whose servers are being moved, as
// another meshi or this one began it.
func (d *rescueHost) others(n int) []types.NamespacedName {
	d.t.Helper()
	ctx, keys := context.Background(), make([]types.NamespacedName, 0, n)
	for i := range n {
		h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: fmt.Sprintf("other-%d", i), Labels: map[string]string{labelDirect: "true"}},
			Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "rescue"}, ServerID: fmt.Sprint(9000 + i)}}
		if err := d.s.c.Create(ctx, h); err != nil {
			d.t.Fatal(err)
		}
		moves(v1alpha1.OperationRunning, d.clock.Now(), false)(h)
		h.Status.LastOperation.Step = v1alpha1.StepEnterRescue
		if err := d.s.c.Status().Update(ctx, h); err != nil {
			d.t.Fatal(err)
		}
		keys = append(keys, client.ObjectKeyFromObject(h))
	}
	return keys
}

// TestMoveWaits: a move whose turn has not come is a request that waits: nothing
// is asked of the ISP, its host says how it stands, and a person can withdraw
// it. A server that waits in the rescue system stays there meanwhile, and is
// looked at. One that goes back to its disks waits like any other, and so does
// one of an account that does not require the rescue system; no other action
// waits. When its turn comes, it goes through.
func TestMoveWaits(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		typ      v1alpha1.ProviderType
		then     string
		required bool
	}{{robotType, v1alpha1.ThenBack, false}, {cloudType, v1alpha1.ThenWait, true}} {
		t.Run(string(tc.typ)+" "+tc.then, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: tc.typ, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = requires(tc.required) }})
			d.waiting()
			if tc.required {
				d.expectState(v1alpha1.InRescueReady, "ready in the rescue system")
			}
			others, effects := d.others(3), d.srv.Effects()

			req := d.move(tc.then)
			const waits = "it is the next move of the account: " + atATime + ", now other-0, other-1 and other-2"
			for range 3 {
				if res := d.once(); res.RequeueAfter != moveSoon {
					t.Errorf("a move that waits asks again after %s", res.RequeueAfter)
				}
				h := d.host()
				if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationPending || op.Message != waits || op.StartedAt != nil {
					t.Fatalf("the move: %+v", op)
				}
				if !v1alpha1.WaitsInRescue(h) || !v1alpha1.WaitsForMove(h) {
					t.Errorf("the host says %+v", h.Status.Waiting)
				}
				d.clock.Add(moveSoon)
			}
			if tc.required {
				d.expectState(v1alpha1.InRescueReady, "ready in the rescue system")
			}
			d.clock.Add(time.Hour)
			d.pretend(others)
			looks := d.counted(nil)
			if d.loop().due(t); looks.Load() == 0 {
				t.Error("nobody looks at a server whose move waits")
			}
			// (Robot is asked nothing, and neither is Hetzner Cloud)
			d.quiet(effects)

			// nothing else waits: another server is restarted at once
			sib := d.sibling()
			sib.r.Options.moves = d.r.Options.moves
			sib.action = v1alpha1.ActionReset
			sib.ask(v1alpha1.ActionReset, nil)
			if sib.once(); sib.host().Status.LastOperation.State != v1alpha1.OperationSucceeded {
				t.Errorf("a reset of another server: %+v", sib.host().Status.LastOperation)
			}

			d.removeRequest()
			d.once()
			if op := d.host().Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "cancelled: the request was removed before the operation ran") {
				t.Errorf("withdrawn: %+v", op)
			}
			d.move(tc.then)
			d.once()
			change(t, s.c, &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: others[1].Namespace, Name: others[1].Name}}, func(h *v1alpha1.MeshiHost) {})
			d.ended(others[1])
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("its turn came: %+v", op)
			}
			want := installtest.SystemRunning
			if tc.then == v1alpha1.ThenWait {
				want = installtest.SystemRescue
				d.expectState(v1alpha1.InRescueReady, "ready in the rescue system")
			}
			d.expectServer(want)
		})
	}
}

// expectState checks the condition InRescue.
func (d *rescueHost) expectState(reason, message string) {
	d.t.Helper()
	if c := v1alpha1.InRescueCondition(d.host()); c == nil || c.Reason != reason || c.Message != message || (c.Status == metav1.ConditionTrue) != (reason == v1alpha1.InRescueReady) {
		d.t.Errorf("the condition %+v, want %s: %s", c, reason, message)
	}
}

// pretend has the moves of other hosts be as old as the test's clock says.
func (d *rescueHost) pretend(others []types.NamespacedName) {
	d.t.Helper()
	for _, key := range others {
		d.setOther(key, func(op *v1alpha1.OperationStatus) { op.StartedAt = ptrTime(d.clock.Now().Add(-2 * moveHour)) })
	}
}

// ended has the move of another host end.
func (d *rescueHost) ended(key types.NamespacedName) {
	d.t.Helper()
	d.setOther(key, func(op *v1alpha1.OperationStatus) { op.State, op.Step = v1alpha1.OperationSucceeded, "" })
}

func (d *rescueHost) setOther(key types.NamespacedName, mutate func(*v1alpha1.OperationStatus)) {
	d.t.Helper()
	h, err := d.s.getHost(key.Namespace, key.Name)
	if err != nil {
		d.t.Fatal(err)
	}
	mutate(h.Status.LastOperation)
	if err := d.s.c.Status().Update(context.Background(), h); err != nil {
		d.t.Fatal(err)
	}
}

// TestTrustsRescueKeyAlone: an account that trusts the first host key of a
// rescue system (spec.acquisition.rescue.trustFirstHostKey) has its Hetzner
// Cloud servers moved there, and its password goes to no host key that nobody
// recorded, neither there nor to the server's own system afterwards.
func TestTrustsRescueKeyAlone(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: cloudType, host: ownKeyUnknown, account: func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection.PasswordRef, a.Spec.Inspection.PasswordToNewHostKey = &v1alpha1.SecretReference{Name: "rescue-password"}, false
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Rescue: &v1alpha1.RescueSpec{TrustFirstHostKey: true}}
	}})
	s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: ownPassword})
	d.readable()
	d.waiting()
	if v1alpha1.InRescueCondition(d.host()) != nil {
		t.Error("a host of an account that does not require the rescue system has the condition")
	}
	logins := d.watchLogins()
	d.check(v1alpha1.ActionInspect)
	d.restarts()
	got := d.refuser()
	for range 3 {
		h := d.check(v1alpha1.ActionInspect)
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed {
			t.Errorf("%+v", op)
		}
		d.clock.Add(2 * backLimit)
	}
	targets, _ := logins.seen()
	if len(targets) == 0 || got.Load() != 0 || slices.ContainsFunc(targets, func(to inspect.Target) bool { return to.PasswordToNewHostKey }) {
		t.Errorf("%d logins, and the server got the password %d times", len(targets), got.Load())
	}
	if n := d.cloud.Requests("/servers/" + fmt.Sprint(fakehetzner.CloudWebFSN) + "/actions/enable_rescue"); n != 1 {
		t.Errorf("%d times armed", n)
	}
	d.expectNoSecrets()
}
