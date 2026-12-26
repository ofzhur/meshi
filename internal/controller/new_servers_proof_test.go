// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"slices"
	"testing"
	"time"
	"unsafe"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
)

// TestProvesNew: what a login has to have seen for a server to be a new one. Every
// answer that is missing, or that could be another server's, says that it is not. The
// list of the account's servers was closed 30 minutes ago, and the last listing without
// the server began 10 minutes ago.
func TestProvesNew(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *metav1.Time { return ptrTime(now.Add(-d)) }
	const key = "SHA256:its-own"
	for _, tt := range []struct {
		name    string
		login   func(*login)
		age     func(*inspect.Age)
		host    func(*v1alpha1.MeshiHost)
		closed  *metav1.Time
		without time.Duration
		why     string
	}{
		{name: "a fresh one"},
		{name: "made right after the listing without it", age: func(a *inspect.Age) { a.Made = 10 * time.Minute }},
		{name: "made right before that", age: func(a *inspect.Age) { a.Made = 10*time.Minute + time.Second }, why: leftOld},
		{name: "running since before that", age: func(a *inspect.Age) { a.Uptime = 10*time.Minute + time.Second }, why: leftOld},
		{name: "made before the list was closed", closed: ago(time.Minute), age: func(a *inspect.Age) { a.Made = 2 * time.Minute }, why: leftOld},
		{name: "running since before the list was closed", closed: ago(time.Minute), age: func(a *inspect.Age) { a.Uptime = 2 * time.Minute }, why: leftOld},
		{name: "the list is closed after now, by a clock that was set back", closed: ago(-time.Hour), why: leftOld},
		{name: "the list is open", closed: &metav1.Time{}, why: leftOpenList},
		{name: "the host's own login read it", login: func(in *login) { in.own = true }, why: leftOwnLogin},
		{name: "the host got a login since", host: func(h *v1alpha1.MeshiHost) { h.Spec.Login = &v1alpha1.HostLogin{User: "root"} }, why: leftOwnLogin},
		{name: "a password let meshi in", login: func(in *login) { in.byKey = false }, why: leftPassword},
		{name: "another user than root", login: func(in *login) { in.readings.Root = false }, why: leftNoRoot},
		{name: "a system in memory or not", login: func(in *login) { in.readings.InMemoryUnknown = true }, why: leftUnsure},
		{name: "no answer about its age", login: func(in *login) { in.age = nil }, why: "its system did not say how old it is"},
		{name: "a problem with that answer", age: func(a *inspect.Age) { a.Problem = "ump installed its system" }, why: "ump installed its system"},
		{name: "somebody used it", age: func(a *inspect.Age) { a.Used = "somebody has logged in to it" }, why: "somebody has logged in to it"},
		{name: "another login in its log", login: func(in *login) { in.others = true }, why: leftLogins},
		{name: "a clock that is 10 minutes slow", age: func(a *inspect.Age) { a.Clock = now.Add(-10 * time.Minute) }},
		{name: "a clock that is slower", age: func(a *inspect.Age) { a.Clock = now.Add(-10*time.Minute - time.Second) }, why: leftClockOff},
		{name: "a clock that is faster", age: func(a *inspect.Age) { a.Clock = now.Add(10*time.Minute + time.Second) }, why: leftClockOff},
		{name: "nobody knows when it was asked", age: func(a *inspect.Age) { a.Asked = time.Time{} }, why: leftClockOff},
		{name: "no clock", age: func(a *inspect.Age) { a.Clock = time.Time{} }, why: leftClockOff},
		{name: "another host key than its system has", age: func(a *inspect.Age) { a.HostKeys = []string{"SHA256:another"} }, why: leftOtherKey},
		{name: "no host key in its system", age: func(a *inspect.Age) { a.HostKeys = nil }, why: leftOtherKey},
		{name: "no host key shown", login: func(in *login) { in.shown = "" }, why: leftOtherKey},
		{name: "empty disks", login: finds(v1alpha1.DisksBlank), why: leftEmpty},
		{name: "data", login: finds(v1alpha1.DisksHasData), why: leftData},
		{name: "disks that nobody can tell", login: finds(v1alpha1.DisksCannotTell), why: leftCannotTell},
		{name: "disks that were not read", login: finds(v1alpha1.DisksNotLooked), why: leftNotRead},
		{name: "a word that a later ump says", login: finds("Unheard"), why: leftNotRead},
		{name: "no look at the disks", login: func(in *login) { in.disks = nil }, why: leftNotRead},
		{name: "a look that failed after an older one", login: func(in *login) { in.disks.summary.Reason = "Unreachable" }, why: leftNotRead},
		{name: "a look that nobody kept", login: func(in *login) { in.disks.disks = nil }, why: leftNotRead},
	} {
		h := &v1alpha1.MeshiHost{}
		in := &login{byKey: true, shown: key, readings: inspect.Readings{Root: true},
			age: &inspect.Age{Answered: true, Asked: now, Clock: now, Uptime: time.Minute, Made: 2 * time.Minute, HostKeys: []string{"SHA256:rsa", key}}}
		finds(v1alpha1.DisksOldSystem)(in)
		closed := ago(30 * time.Minute)
		switch {
		case tt.closed != nil && tt.closed.IsZero():
			closed = nil
		case tt.closed != nil:
			closed = tt.closed
		}
		if tt.host != nil {
			tt.host(h)
		}
		if tt.age != nil {
			tt.age(in.age)
		}
		if tt.login != nil {
			tt.login(in)
		}
		if why := provesNew(h, newcomer{without: now.Add(-10 * time.Minute), came: now.Add(-5 * time.Minute)}, closed, in); why != tt.why {
			t.Errorf("%s: %q, want %q", tt.name, why, tt.why)
		}
	}
}

// TestProvenNow: the proof that nobody uses a new server counts for 10 seconds, by each of
// the two clocks that a time in Go has: the one that measures stands still while the
// machine is suspended, and the other one may be set back.
func TestProvenNow(t *testing.T) {
	at := time.Now()
	// passes is the time after d, on a machine that was suspended for off of it.
	passes := func(d, off time.Duration) time.Time {
		now := at.Add(d - off)
		// (nothing else makes a time whose two clocks do not agree: its seconds, as
		// package time keeps them beside the reading of the clock that measures)
		type both struct {
			wall uint64
			_    int64
			_    *time.Location
		}
		(*both)(unsafe.Pointer(&now)).wall += uint64(int64(off/time.Second) << 30)
		if ran, passed := now.Sub(at), now.Round(0).Sub(at); ran != d-off || passed != d {
			t.Fatalf("%s ran and %s passed, want %s and %s", ran, passed, d-off, d)
		}
		return now
	}
	for name, tt := range map[string]struct {
		now  time.Time
		want bool
	}{
		"at once":                                 {at, true},
		"10 seconds later":                        {passes(proofHolds, 0), true},
		"11 seconds later":                        {passes(proofHolds+time.Second, 0), false},
		"suspended for an hour":                   {passes(time.Hour+time.Second, time.Hour), false},
		"suspended for a while":                   {passes(proofHolds, 5*time.Second), true},
		"set back, a second later":                {passes(time.Second-time.Hour, -time.Hour), false},
		"set back by 5 seconds, 11 seconds later": {passes(6*time.Second, -5*time.Second), false},
	} {
		trip := &rescueTrip{s: &stepRun{r: &HostReconciler{Options: Options{Clock: &testClock{now: tt.now}}}}, proven: &at}
		if got := trip.provenNow(); got != tt.want {
			t.Errorf("%s: %t, want %t", name, got, tt.want)
		}
	}
	if !(&rescueTrip{}).provenNow() {
		t.Error("a server that is not asked has to prove something")
	}
}

// finds has a login find that on the disks.
func finds(word v1alpha1.DisksWord) func(*login) {
	return func(in *login) {
		in.disks = &diskNews{summary: &v1alpha1.HostDisks{Word: word}, disks: &v1alpha1.MeshiHostDisks{}}
		in.disks.disks.Status.Survey = &v1alpha1.DiskSurvey{Hash: "0123"}
	}
}

// TestProvesNewInRescue: a server that comes in the ISP's rescue system is not
// restarted, so that only what is on its disks counts, and whether somebody works
// there: a rescue system proves nothing about the age of a server.
func TestProvesNewInRescue(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		word  v1alpha1.DisksWord
		login func(*login)
		why   string
	}{
		{name: "empty", word: v1alpha1.DisksBlank},
		{name: "a system on its disks", word: v1alpha1.DisksOldSystem, why: leftRescueFull},
		{name: "data", word: v1alpha1.DisksHasData, why: leftRescueFull},
		{name: "nobody can tell", word: v1alpha1.DisksCannotTell, why: leftRescueFull},
		{name: "not read", word: v1alpha1.DisksNotLooked, why: leftNotRead},
		{name: "somebody works there", word: v1alpha1.DisksBlank, login: func(in *login) { in.age.Used = "somebody has logged in to it" }, why: "somebody has logged in to it"},
		{name: "a tool works there", word: v1alpha1.DisksBlank, login: func(in *login) { in.others = true }, why: leftLogins},
		{name: "no log", word: v1alpha1.DisksBlank, login: func(in *login) { in.age.LogBegan = time.Time{} }, why: leftNoLog},
		{name: "a log that begins after its start", word: v1alpha1.DisksBlank, login: func(in *login) { in.age.LogBegan = now.Add(-time.Hour) }, why: leftNoLog},
		{name: "no answer", word: v1alpha1.DisksBlank, login: func(in *login) { in.age = &inspect.Age{} }, why: "its system did not say whether anybody uses it"},
		{name: "not asked", word: v1alpha1.DisksBlank, login: func(in *login) { in.age = nil }, why: "its system did not say whether anybody uses it"},
		{name: "a password let meshi in", word: v1alpha1.DisksBlank, login: func(in *login) { in.byKey = false }, why: leftPassword},
		{name: "not root", word: v1alpha1.DisksBlank, login: func(in *login) { in.readings.Root = false }, why: leftNoRoot},
	} {
		in := &login{byKey: true, readings: inspect.Readings{Root: true, InMemory: true}, age: &inspect.Age{
			Answered: true, Asked: now, Problem: "its system has no SSH host keys in /etc/ssh", Made: 1000 * time.Hour, Clock: now, Uptime: 2 * time.Hour, LogBegan: now.Add(-2*time.Hour + time.Minute),
		}}
		finds(tt.word)(in)
		if tt.login != nil {
			tt.login(in)
		}
		if why := provesNew(&v1alpha1.MeshiHost{}, newcomer{without: now, came: now}, ptrTime(now.Add(-time.Hour)), in); why != tt.why {
			t.Errorf("%s: %q, want %q", tt.name, why, tt.why)
		}
	}
}

// TestNewServerAsked: what a person asks for of a new server before meshi has moved it.
// A look at it says nothing, and it is new still, but not where it takes the place of
// the move that meshi asked for: that ended the move, and it does not come back. Anything
// else has a plan for the server, and it is theirs, whether that goes through or not.
func TestNewServerAsked(t *testing.T) {
	for _, tc := range []struct {
		action string
		params map[string]string
		stays  bool
	}{
		{action: v1alpha1.ActionRefresh, stays: true},
		{action: v1alpha1.ActionInspect, stays: true},
		{action: v1alpha1.ActionAcquire, stays: true},
		{action: v1alpha1.ActionReboot},
		{action: v1alpha1.ActionPowerOff},
		{action: v1alpha1.ActionReset},
		{action: v1alpha1.ActionSetRDNS, params: map[string]string{v1alpha1.ParamIP: "192.0.2.2", v1alpha1.ParamName: "shop.example.com"}},
		{action: v1alpha1.ActionAcquireRescue, params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenBack}},
		{action: v1alpha1.ActionAcquireRescue, params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}},
		{action: v1alpha1.ActionReboot, params: map[string]string{"nonsense": "yes"}},
	} {
		for _, when := range []string{"before meshi logs in", "while the move waits"} {
			t.Run(tc.action+" "+tc.params[v1alpha1.ParamThen]+tc.params["nonsense"]+" "+when, func(t *testing.T) {
				t.Parallel()
				g := newArrivals(t)
				a := g.arrives(comes)
				g.others(11, 12, 13)
				g.sync()
				if when == "while the move waits" {
					g.until(comes, "the move that waits", waitsForTurn)
				} else {
					g.until(comes, "its details", func(h *v1alpha1.MeshiHost) bool { return h.Status.DetailsUpdated != nil })
				}
				g.ask(comes, tc.action, tc.params)
				g.once(comes)
				g.ended(11, 12, 13)
				h := g.quiets(comes)
				why := "ops asked for " + tc.action
				switch {
				case tc.stays && when == "while the move waits":
					why = leftReplaced
				case tc.stays:
					g.expectWaits(comes, v1alpha1.DisksFreePolicy)
					return
				}
				if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left != why {
					t.Errorf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), left, why)
				}
				if v1alpha1.DecidedByRule(g.decision(comes)) || slices.Contains(ownMoves(h), string(v1alpha1.OperationSucceeded)) {
					t.Errorf("the decision %+v, moves %q", g.decision(comes), ownMoves(h))
				}
				seen := len(a.srv.Effects())
				for range 3 {
					g.clock.Add(3 * time.Hour)
					h = g.quiets(comes)
				}
				if v1alpha1.CameNew(h) || len(a.srv.Effects()) != seen {
					t.Errorf("later: %+v, and the server saw %q", h.Status.Acquisition, a.srv.Effects())
				}
			})
		}
	}
}
