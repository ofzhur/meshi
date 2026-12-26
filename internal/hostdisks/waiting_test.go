// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestDecisionWaits: a decision about the disks of a server that meshi sees ready
// in the rescue system does not run out, whoever it is for. Of any other the 30
// days count from when it was last seen ready there: also of one that answers
// nothing, whose own system may run behind a firewall. A move holds the decision
// from when it starts, not from when it was asked for. A decision that had run
// out stays run out, whatever brought the server there since; and one of a server
// that never waited runs out as ever.
func TestDecisionWaits(t *testing.T) {
	const day = 24 * time.Hour
	made := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return made.Add(time.Duration(n) * day) }
	data := survey(t, inspecttest.DisksData)
	stamp := func(day int) *metav1.Time { at := metav1.NewTime(days(day)); return &at }
	// it was found ready there from one day on, and last on another
	seen := func(state v1alpha1.WaitingState, from, last int) *v1alpha1.HostWaiting {
		return &v1alpha1.HostWaiting{State: state, ReadyAt: stamp(last), ReadyFrom: stamp(from)}
	}
	const ready, silent, left = v1alpha1.WaitingReady, v1alpha1.WaitingNoAnswer, v1alpha1.WaitingNotThere
	for _, tt := range []struct {
		name string
		w    *v1alpha1.HostWaiting
		// asked: a move is asked for; moved is the day a move that runs began.
		asked bool
		moved int
		// day is the day after the decision at which it is judged, 40 if not set.
		day int
		// holds: the decision holds then; ends is the day it runs out, 0 for
		// never; again the day by which it is to be judged once more.
		holds       bool
		ends, again int
	}{
		{name: "never waited"},
		{name: "never waited, in time", day: 10, holds: true, ends: 30, again: 30},
		{name: "waits ready", w: seen(ready, 1, 40), holds: true, again: 70},
		{name: "waits ready since before the decision", w: seen(ready, -50, 40), holds: true, again: 70},
		{name: "waited ready when meshi was last on", w: seen(ready, 1, 5)},
		{name: "answers nothing for ten days", w: seen(silent, 1, 30), holds: true, ends: 60, again: 60},
		{name: "answers nothing, and the 30 days are over", w: seen(silent, 1, 5)},
		{name: "left it yesterday", w: seen(left, 1, 39), holds: true, ends: 69, again: 69},
		{name: "left it long ago", w: seen(left, 1, 5)},
		{name: "left it before the decision", w: seen(left, -30, -20), day: 10, holds: true, ends: 30, again: 30},
		{name: "was never ready there", w: &v1alpha1.HostWaiting{State: left, Runs: v1alpha1.WaitingRunsRescue}},
		{name: "a move is asked for", asked: true},
		{name: "a move is asked for, in time", asked: true, day: 10, holds: true, ends: 30, again: 30},
		{name: "a move began in time", moved: 29, holds: true},
		{name: "a move began too late", moved: 31},
		{name: "a move began while it still held after the last wait", w: seen(left, 1, 20), moved: 45, day: 51, holds: true},
		{name: "a move began after that", w: seen(left, 1, 20), moved: 50, day: 51},
		{name: "ran out, and then waits", w: seen(ready, 31, 40)},
		{name: "a meshi before this one said that it waits", w: &v1alpha1.HostWaiting{State: ready, ReadyAt: stamp(40)}},
	} {
		at := days(nonZero(tt.day, 40))
		for _, free := range []bool{false, true} {
			look, err := Encode(data, made, "0123456789abcdef")
			if err != nil {
				t.Fatal(err)
			}
			d := &v1alpha1.MeshiHostDisks{
				Spec:   v1alpha1.MeshiHostDisksSpec{Decision: kept(t, data, disks.Wish{Way: disks.WayErase}, made, free)},
				Status: v1alpha1.MeshiHostDisksStatus{Survey: look},
			}
			h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Waiting: tt.w}}
			if tt.asked || tt.moved != 0 {
				params := map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
				h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{ID: "m1", Action: v1alpha1.ActionAcquireRescue, Params: params}.String()}
				if tt.moved != 0 {
					h.Status.LastOperation = &v1alpha1.OperationStatus{
						ID: "m1", Action: v1alpha1.ActionAcquireRescue, State: v1alpha1.OperationRunning, Step: v1alpha1.StepEnterRescue, Params: params, StartedAt: stamp(tt.moved),
					}
				}
			}
			before := d.DeepCopy()
			v := Free(h, d, at)
			if d.Spec.Decision.Expires == nil || !d.Spec.Decision.Expires.Equal(before.Spec.Decision.Expires) {
				t.Errorf("%s: the decision as it is kept changed", tt.name)
			}
			want := v1alpha1.DisksFreeRunOut
			if tt.holds {
				if want = v1alpha1.DisksFreeDecided; free {
					want = v1alpha1.DisksFreeFreed
				}
			}
			if v.Reason != want {
				t.Errorf("%s, free %t: %s (%s), want %s", tt.name, free, v.Reason, v.Message, want)
			}
			on := func(what string, got *time.Time, day int) {
				if day == 0 && got != nil || day != 0 && (got == nil || !got.Equal(days(day))) {
					t.Errorf("%s, free %t: %s %v, want day %d (%v)", tt.name, free, what, got, day, days(day))
				}
			}
			if tt.holds {
				on("it runs out", v.Expires, tt.ends)
			}
			on("it is to be judged again", v.Again, tt.again)
		}
	}
}

// TestDecisionLives: what a server did over the weeks, and until when a decision
// of the first day holds then. The looks and the moves are written as the
// controller writes them (SeenReady).
func TestDecisionLives(t *testing.T) {
	const day = 24 * time.Hour
	made := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	stamp := func(day0 int) metav1.Time { return metav1.NewTime(made.Add(time.Duration(day0) * day)) }
	expires := stamp(30)
	kept := &v1alpha1.DiskDecision{At: stamp(0), Expires: &expires}
	// moved: a move began a day before that brought it there; look: a look found
	// it ready; anything else is what a look found instead.
	type event struct {
		day  int
		what string
	}
	const moved, look, silent, away = "moved", "look", "silent", "away"
	for _, tt := range []struct {
		name   string
		events []event
		// at is the day at which the end is asked for, and ends the day it is, -1
		// for never. One before at is over.
		at, ends int
	}{
		{"it waits for months", []event{{2, moved}, {25, look}, {50, look}, {75, look}}, 80, -1},
		{"it waits for months, and then is silent", []event{{2, moved}, {25, look}, {50, look}, {51, silent}}, 60, 80},
		{"its own system runs behind a firewall for two months, and somebody moves it back", []event{{2, moved}, {5, look}, {6, silent}, {66, moved}, {67, look}}, 67, 30},
		{"it was silent for ten days", []event{{2, moved}, {5, look}, {6, silent}, {15, look}, {40, look}}, 40, -1},
		{"it went, and came back in time", []event{{2, moved}, {20, look}, {21, away}, {49, moved}, {60, look}}, 60, -1},
		{"it went, and came back too late", []event{{2, moved}, {20, look}, {21, away}, {52, moved}, {60, look}}, 60, 30},
		{"it came there too late", []event{{40, moved}, {41, look}}, 41, 30},
		{"it waited before the decision, and went", []event{{-60, moved}, {-40, look}, {-39, away}}, 10, 30},
	} {
		h := &v1alpha1.MeshiHost{}
		for _, e := range tt.events {
			next := &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady}
			at := stamp(e.day)
			switch w := h.Status.Waiting; e.what {
			case moved:
				next.SeenReady(w, metav1.NewTime(at.Add(-day)), at)
			case look:
				next.SeenReady(w, at, at)
			case silent, away:
				next = w.DeepCopy()
				if next.State = v1alpha1.WaitingNoAnswer; e.what == away {
					next.State = v1alpha1.WaitingNotThere
				}
			}
			h.Status.Waiting = next
		}
		got := Ends(h, kept, stamp(tt.at).Time)
		if want := stamp(tt.ends); tt.ends == -1 && got != nil || tt.ends != -1 && (got == nil || !got.Equal(&want)) {
			t.Errorf("%s: at day %d it ends %v, want day %d", tt.name, tt.at, got, tt.ends)
		}
	}
}

func nonZero(n, other int) int {
	if n != 0 {
		return n
	}
	return other
}
