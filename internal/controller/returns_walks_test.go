// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file has meshi move the servers of the walks (waiting_walks_test.go) back by
// itself. Whenever the loop finds in a walk that a server which waited restarted, and
// asks for the move, the move runs, or somebody takes the server away from it before,
// or in the middle, or cancels it, or asks for something else. In half of the walks
// somebody restarts the server time and again while it waits. In the walks on servers
// whose data is to be kept they take that decision back now and then, and make it again
// at one of the moments of a restart and of the move back.
//
// The rules: meshi asks a system to shut down, or cuts it off, by itself only where
// that is the server's own one, which somebody restarted at the ISP less than two
// hours ago while the server waited; where the account requires the rescue system;
// where nobody took the server out of its hands, or asked for anything, since it saw
// the server wait; where its data is not to be kept; and three times in 24 hours at
// most. Where all of that holds it does move the server back.

// returning is what a walk knows of the moves back. It goes by what happened to the
// server, and not by what the host or meshi's notes say.
type returning struct {
	// rng draws all that has to do with the moves back, so that a seed keeps its
	// other events.
	rng *rand.Rand
	// later draws what came to that later on, and changes nothing else of a walk: a
	// day without meshi in the middle of a move back (meshiAway), and another system
	// that runs for a while (anotherThen).
	later *rand.Rand
	// keeping draws when somebody decides again that the data of a server is to be
	// kept (thinksAgain), and keepsWhen is that moment; "" where there is none left.
	keeping   *rand.Rand
	keepsWhen string
	// often says that somebody restarts the server time and again while it waits.
	often bool
	// there is when the server last ran the rescue system that it waited in, before
	// somebody restarted it at the ISP.
	there time.Time
	// seen is when meshi last saw the server wait there, and notes what that meshi
	// remembers: another one has not seen it.
	seen  time.Time
	notes *returnNotes
	// meshi is the one that the operation began with.
	meshi *HostReconciler
	// taken is what took the server out of meshi's hands since, "" for nothing.
	taken string
	// awayAt is how much the ISP was asked for until somebody took the server, or
	// its account, away, and gone says that this is still so.
	awayAt int
	gone   bool
	// own says that the operation that runs is a move back, and began are the
	// starts of those since a person's move brought the server there.
	own   bool
	began []time.Time
	// used says that somebody used the old system of a new server since somebody
	// restarted it.
	used string
}

const ruleReturns = "what meshi does by itself"

// recent is how many moves back began within 24 hours before now.
func (b *returning) recent(now time.Time) (n int) {
	for _, at := range b.began {
		if now.Sub(at) < 24*time.Hour {
			n++
		}
	}
	return n
}

// apart has do, and all that it calls, draw from the source of the moves back.
func (w *walk) apart(do func()) {
	rng, shut, isp, setting := w.rng, w.shut, w.isp, w.setting
	defer func() { w.rng, w.shut, w.isp, w.setting = rng, shut, isp, setting }()
	w.rng, w.shut, w.isp, w.setting = w.back.rng, w.back.rng, w.back.rng, w.back.rng
	do()
}

// away notes that somebody took the server, or its account, out of meshi's hands.
func (w *walk) away(what string) { w.back.taken, w.back.awayAt = what, len(w.asked()) }

// waits notes that meshi saw the server wait in the rescue system. One whose data is
// to be kept, as somebody decided or as its host says still, is not meshi's to move back
// all the same.
func (w *walk) waits() {
	w.back.taken, w.back.seen, w.back.notes = "", w.clock.Now(), w.r.Options.returns
	if w.kept() || saysKept(w.host()) {
		w.away(keptText)
	}
}

// kept says whether somebody decided that the server's data is to be kept.
func (w *walk) kept() bool {
	w.t.Helper()
	kept, err := w.r.kept(w.t.Context(), w.host())
	if err != nil {
		w.t.Fatal(err)
	}
	return kept != ""
}

// The moments of a restart at which somebody decides again that the data is to be kept.
const (
	keepsBefore    = "before the server restarts"
	keepsRestarted = "before the loop finds the restart"
	keepsAsked     = "once meshi asked for the move back, or did not"
	keepsMeanwhile = "while the move back runs"
	keepsThen      = "after the move back"
	keepsNever     = "for now not at all"
)

// thinksAgain has somebody take the decision back that the data is to be kept, in some
// of the restarts, and draws when they make it again (keepsNow).
func (w *walk) thinksAgain() {
	w.t.Helper()
	w.back.keepsWhen = ""
	if !w.keeps || w.back.keeping.IntN(3) == 0 {
		return
	}
	w.changeDisks(func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = nil })
	w.once()
	w.back.keepsWhen = oneOf(w.back.keeping, keepsBefore, keepsRestarted, keepsAsked, keepsMeanwhile, keepsThen, keepsNever)
	w.events = append(w.events, "its data is not to be kept any more")
}

// keepsNow has somebody make that decision again, where this is the moment for it.
func (w *walk) keepsNow(when string) {
	w.t.Helper()
	if w.back.keepsWhen != when {
		return
	}
	w.back.keepsWhen = ""
	w.decides()
	w.away(keptText)
	w.events = append(w.events, "its data is to be kept again")
}

// asksFor notes that somebody asked for an operation that does something to the
// server, or that meshi did, as it ended.
func (w *walk) asksFor(h *v1alpha1.MeshiHost) {
	op, said := h.Status.LastOperation, h.Status.Waiting
	w.back.taken = op.RequestedBy + " asked for " + op.Action
	if op.Action == v1alpha1.ActionAcquireRescue && said.State == v1alpha1.WaitingReady && said.OperationID == op.ID {
		if w.waits(); !w.back.own {
			w.back.began = nil
		}
		if w.back.meshi != w.r && w.r.Options.returns.unseen(h, "", w.clock.Now()) != "" {
			w.back.notes = nil // (the meshi that made it ready stopped right then)
		}
	}
}

// looks has the loop look at the server, once.
func (w *walk) looks() {
	w.t.Helper()
	was := w.host()
	n := w.loop().due(w.t)
	// (one look without an answer says nothing yet)
	w.unnoticed = w.unnoticed && (n == 0 || w.own == noAnswer || w.runs() == installtest.SystemOff)
	h, now, b := w.note(fmt.Sprintf("the loop looks %d times", n)), w.clock.Now(), &w.back
	w.expectSaid(h)
	said := h.Status.Waiting
	switch {
	case v1alpha1.Returns(h):
		w.expectMayReturn()
		return
	case !w.required:
		w.away("the setting is off")
		return
	case n > 0 && !b.gone && said.State == v1alpha1.WaitingReady && w.inPinned(said):
		w.waits()
		return
	}
	shows := slices.ContainsFunc(w.ownKeys(), func(k string) bool { return slices.Contains(was.Status.Waiting.OwnKeys, k) })
	if n > 0 && v1alpha1.WaitsInRescue(was) && w.runs() == installtest.SystemRunning && w.own != noAnswer && shows && b.taken == "" &&
		b.notes == w.r.Options.returns && now.Sub(b.seen) <= 90*time.Minute && b.recent(now) < 3 {
		w.bad(ruleReturns, "it leaves a server that it could move back: %q", said.Message)
	}
}

// expectMayReturn checks a move back that meshi just asked for.
func (w *walk) expectMayReturn() {
	w.t.Helper()
	b, now := &w.back, w.clock.Now()
	switch {
	case w.runs() != installtest.SystemRunning:
		w.bad(ruleReturns, "it asks for a move back of a server that runs %s", w.runs())
	case !w.required:
		w.bad(ruleReturns, "it asks for a move back, and the account does not require the rescue system")
	case b.taken == keptText && w.kept() && !saysKept(w.host()):
		// (the host does not say so yet: the move ends before it begins)
	case b.taken != "":
		w.bad(ruleReturns, "it asks for a move back although %s", b.taken)
	case b.notes != w.r.Options.returns:
		w.bad(ruleReturns, "it asks for a move back, and this meshi never saw the server wait")
	case now.Sub(b.there) > 2*time.Hour:
		w.bad(ruleReturns, "it asks for a move back of a server that waited %s ago", now.Sub(b.there))
	case b.recent(now) >= 3:
		w.bad(ruleReturns, "it asks for a move back, after those at %v", b.began)
	}
}

// movesBack goes on with the move back that meshi asked for in the event before,
// where it did, in one way or another.
func (w *walk) movesBack() {
	w.t.Helper()
	if w.t.Failed() || !v1alpha1.Returns(w.host()) {
		return
	}
	w.apart(func() {
		const what = "meshi moves it back"
		asked := v1alpha1.OwnMoveAsked(w.host())
		if w.back.keepsWhen == keepsMeanwhile {
			w.moveBack(what+", and somebody decides meanwhile that its data is to be kept", func() {
				w.afterLooks(1+w.back.keeping.IntN(12), func() { w.keepsNow(keepsMeanwhile) })
				w.run("")
				w.between = nil
			})
			w.once()
			return
		}
		if w.back.later.IntN(6) == 0 {
			w.meshiAway(what)
			w.once()
			return
		}
		switch n := w.rng.IntN(12); {
		case n == 0 && asked:
			w.moveBack(what+", and somebody takes it away before that", func() {
				gives := w.takesAway()
				w.settles()
				gives()
				w.run("")
			})
		case n == 1:
			gives := func() {}
			w.moveBack(what+", and somebody takes it away meanwhile", func() {
				w.afterLooks(1+w.rng.IntN(12), func() { gives = w.takesAway() })
				w.run("")
				w.between = nil
				gives()
			})
		case n == 2:
			w.moveBack(what+", and somebody cancels it", func() {
				w.once()
				w.afterLooks(1+w.rng.IntN(12), w.removeRequest)
				w.run("")
			})
		case n == 3 && asked:
			w.operation("a move to wait there, in place of meshi's", func() { w.move(v1alpha1.ThenWait); w.run("") })
		case n == 4 && asked:
			w.power(v1alpha1.ActionReboot)
		default:
			w.moveBack(what, func() { w.run("") })
		}
		w.once()
	})
}

// meshiAway has meshi stop in the middle of a move back, and somebody start the
// server's own system then, which answers nothing of meshi's any more. A new meshi goes
// on a while later, up to a day.
func (w *walk) meshiAway(what string) {
	w.t.Helper()
	away := oneOf(w.back.later, 20*time.Minute, 24*time.Hour)
	w.moveBack(fmt.Sprintf("%s, and stops for %s, while somebody starts the old system, and nothing answers there from then on", what, away), func() {
		w.afterLooks(2+w.back.later.IntN(20), func() {
			if op := w.host().Status.LastOperation; !v1alpha1.Moving(w.host()) || !v1alpha1.IsReturn(op.Action, op.RequestedBy, op.Reason) {
				return
			}
			w.tells.Store(true) // (it may start into the rescue system that meshi armed)
			w.atISP(cyclesIt)
			w.way.Store(waySilent)
			w.silent = true
			w.restart()
			w.clock.Add(away)
			w.away("meshi was away")
		})
		w.run("")
		w.between = nil
		w.way.Store(wayOpen)
	})
}

// anotherThen has another system run on the server that somebody restarted, as the
// loop looks, and then the old one, as somebody checks that.
func (w *walk) anotherThen() {
	w.t.Helper()
	w.way.Store(wayStranger)
	w.clock.Add(waitingEvery)
	n := w.loop().due(w.t)
	w.way.Store(wayOpen)
	if said := w.host().Status.Waiting; n > 0 && said.State == v1alpha1.WaitingNotThere {
		w.away("another system ran there")
	}
	w.expectSaid(w.note("another system answers for a while, and the loop looks"))
	w.once()
	w.check(v1alpha1.ActionInspect)
	w.unnoticed = w.unnoticed && w.own == noAnswer
	w.expectSaid(w.note("a check, as the old system runs"))
}

// afterLooks has do run before a look of the host controller, after so many others.
func (w *walk) afterLooks(looks int, do func()) {
	also := w.between
	w.between = func() {
		if also != nil {
			also()
		}
		if looks--; looks == 0 {
			do()
		}
	}
}

// takesAway has somebody take the server, or its account, out of meshi's hands
// (takings), and returns what gives it back.
func (w *walk) takesAway() (gives func()) {
	w.t.Helper()
	tc := oneOf(w, takings...)
	sets := func(required bool) {
		if tc.name == settingOff {
			w.required = required
		}
	}
	tc.do(w.rescueHost)
	w.accountSeen()
	sets(false)
	w.back.gone = true
	w.away(tc.name)
	w.events = append(w.events, tc.name)
	return func() {
		tc.undo(w.rescueHost)
		sets(true)
		w.back.gone = false
		w.settles()
		w.events = append(w.events, "and gives it back")
	}
}

// moveBack runs a move back as operation does, and checks what it did.
func (w *walk) moveBack(what string, do func()) {
	w.t.Helper()
	b, before := &w.back, len(w.asked())
	b.own, b.awayAt = true, -1
	if w.kept() {
		b.awayAt = before
	}
	usedAt := before
	if b.used == "" && w.uses != nil {
		w.afterLooks(1+b.later.IntN(10), func() {
			if on := v1alpha1.Moving(w.host()) || v1alpha1.OwnMoveAsked(w.host()); on && w.srv.System() == installtest.SystemRunning {
				b.used, usedAt = w.uses(), len(w.asked())
			}
		})
	}
	w.operation(what, do)
	b.own = false
	h := w.host()
	w.expectUnused(before, usedAt)
	op := h.Status.LastOperation
	if !v1alpha1.IsReturn(op.Action, op.RequestedBy, op.Reason) {
		w.bad(ruleReturns, "the last operation is %s of %s", op.Action, op.RequestedBy)
		return
	}
	for i, did := range w.asked()[before:] {
		how, ran, _ := strings.Cut(did, ": ")
		if b.awayAt >= 0 && before+i >= b.awayAt && !strings.HasSuffix(how, bySomebody) && onDisks(ran) && how != started {
			w.bad(ruleReturns, "%s, although somebody had taken it away", did)
		}
	}
	if op.StartedAt != nil {
		if ago := op.StartedAt.Sub(b.there); ago > 2*time.Hour {
			w.bad(ruleReturns, "a move back of a server that waited %s before", ago)
		}
		if b.recent(op.StartedAt.Time) >= 3 {
			w.bad(ruleReturns, "a move back at %s, after those at %v", op.StartedAt, b.began)
		}
		b.began = append(b.began, op.StartedAt.Time)
	}
	if got := len(h.Status.Waiting.Returns); got != min(len(b.began), 3) {
		w.bad(ruleReturns, "the host says that meshi moved it back at %v, and it did at %v", h.Status.Waiting.Returns, b.began)
	}
}

// expectUnused checks that meshi asked for nothing that ends the old system of a new
// server since somebody used it, unless it was asked to shut down before that. asked is
// how much the ISP was asked for before the move back, and usedAt before that use.
func (w *walk) expectUnused(asked, usedAt int) {
	w.t.Helper()
	b := &w.back
	if b.used == "" {
		return
	}
	ends := func(did string) bool {
		how, ran, _ := strings.Cut(did, ": ")
		return !strings.HasSuffix(how, bySomebody) && onDisks(ran) && how != started
	}
	if since := w.asked()[usedAt:]; !slices.ContainsFunc(w.asked()[asked:usedAt], ends) && slices.ContainsFunc(since, ends) {
		w.bad(ruleReturns, "it moves a new server back although %s: %q", b.used, since)
	}
	w.events = append(w.events, b.used)
	w.away(b.used)
	b.used = ""
}

// restartsAgain has somebody restart a server that waits, in the walks that do that
// time and again, up to six times one after the other. Where meshi leaves it alone, or
// does not know the host keys of its own system, somebody moves it there now and then.
func (w *walk) restartsAgain() {
	w.t.Helper()
	for range 6 {
		h := w.host()
		said := h.Status.Waiting
		if w.t.Failed() || !w.back.often || w.back.rng.IntN(5) == 0 {
			return
		}
		waits := said.State == v1alpha1.WaitingReady && w.inPinned(said)
		if (!waits || len(said.OwnKeys) == 0) && w.back.rng.IntN(2) == 0 && h.Spec.Hold == nil {
			w.apart(func() {
				w.once()
				w.operation("a move to wait there", func() { w.move(v1alpha1.ThenWait); w.run("") })
				w.once()
			})
			continue
		}
		if !waits {
			return
		}
		w.restartsWaiting()
	}
}

// restartsWaiting has somebody restart the server that waits, and the loop find that
// sooner or later.
func (w *walk) restartsWaiting() {
	w.t.Helper()
	w.apart(func() {
		w.once() // (as meshi does after its last write)
		if !w.required && w.rng.IntN(4) != 0 {
			w.changeSetting()
			w.once()
		}
		if w.rng.IntN(5) == 0 {
			w.restart()
			w.events = append(w.events, "meshi restarts")
		}
		w.thinksAgain()
		if w.rng.IntN(5) != 0 {
			w.looks()
		}
		if w.rng.IntN(6) == 0 {
			gives := w.takesAway()
			w.settles()
			gives()
		}
		w.keepsNow(keepsBefore)
		w.atProvider()
		if w.started != nil {
			w.started()
		}
		later := oneOf(w, 0, time.Minute, 10*time.Minute, time.Hour, 3*time.Hour)
		w.clock.Add(later)
		w.events = append(w.events, later.String()+" later")
		w.keepsNow(keepsRestarted)
		if w.uses != nil && w.runs() == installtest.SystemRunning {
			w.back.used = w.uses()
		}
		if w.rng.IntN(6) == 0 {
			gives := w.takesAway()
			w.settles()
			w.looks()
			gives()
		}
		if w.back.later.IntN(5) == 0 && w.runs() == installtest.SystemRunning {
			w.anotherThen()
		}
		w.looks()
		w.keepsNow(keepsAsked)
		w.movesBack()
		w.back.used = ""
		w.once()
		if w.back.keepsWhen == keepsThen {
			w.keepsNow(keepsThen)
			w.once()
		}
		w.back.keepsWhen = ""
		w.expectPhase()
	})
}
