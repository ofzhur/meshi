// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
)

// This file walks servers through random events, one after another: operations
// that fail, are cancelled or go through, power actions that the ISP or the
// system there may ignore, restarts at the provider, looks, a new key of the
// account, and a meshi that stops in between. After each event it compares what
// the server runs with what the host says and with what meshi was allowed to do
// (the rules below). The other tests of a server that waits have an order of
// events each; the walks are for the orders that nobody thought of.
//
// A walk is made from its seed alone, the kind of server too: a failure names
// the seed, lists the events, and can be repeated. MESHI_TEST_WALKS=300 walks
// with the seeds 1 to 300, in place of usualWalks.

// usualWalks are the seeds of a usual run: one for each kind of server, and
// among them some whose walks showed a mistake that was made here once.
var usualWalks = []uint64{60, 37, 2, 51, 52, 149, 30, 31, 200, 153, 94, 131}

// walkEvents is how many events a walk has.
const walkEvents = 9

// What a server's own system does with meshi's logins.
const (
	letsIn     = "lets meshi in"
	refusesKey = "refuses the key"
	noAnswer   = "does not answer"
)

// walk is a server that things happen to.
type walk struct {
	*rescueHost
	rng *rand.Rand
	// known says that a host key of the server's own system is recorded at the
	// start, and own what that system does with logins.
	known bool
	own   string
	// inUse says that somebody asked for the server's own system since it was
	// moved into the rescue system last, or that meshi could see that it ran: an
	// operation that fails brings that one back.
	inUse bool
	// inVain is the host key of a rescue system that runs on although somebody
	// asked for a restart, at askedAt.
	inVain  string
	askedAt time.Time
	// way is what the way to the server does (ways).
	way    *atomic.Int32
	logins *loginsAfter
	looked int
	events []string
}

// TestWaitingWalks: whatever happens to a server that waited, in whatever order,
// meshi keeps the rules.
func TestWaitingWalks(t *testing.T) {
	s := needSuite(t)
	seeds := usualWalks
	if v := os.Getenv("MESHI_TEST_WALKS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("MESHI_TEST_WALKS=%q is no number of walks", v)
		}
		seeds = nil
		for i := range n {
			seeds = append(seeds, uint64(i+1))
		}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			w := s.walk(t, seed)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("MESHI_TEST_WALKS=%d go test -run '^TestWaitingWalks$/^seed_%d$' ./internal/controller walks it again:\n%s", seed, seed, strings.Join(w.events, "\n"))
				}
			})
			for range walkEvents {
				if w.step(); t.Failed() {
					return
				}
			}
		})
	}
}

// walk makes the server of the walk with this seed, which waits in the rescue
// system. Twelve seeds in a row have each kind of server once.
func (s *testSuite) walk(t *testing.T, seed uint64) *walk {
	t.Helper()
	w := &walk{
		rng:   rand.New(rand.NewPCG(seed, 0)),
		known: seed/2%2 == 0,
		own:   []string{letsIn, refusesKey, noAnswer}[seed/4%3],
	}
	typ, password := bothTypes[seed%2], oneOf(w, true, false)
	d := s.installHost(t, rescueSetup{typ: typ, refuses: w.own != letsIn, account: func(a *v1alpha1.MeshiAccount) {
		if password {
			a.Spec.Inspection.PasswordRef, a.Spec.Inspection.PasswordToNewHostKey = &v1alpha1.SecretReference{Name: "rescue-password"}, true
		}
	}})
	w.rescueHost = d
	if password {
		s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: ownPassword})
	}
	d.readable()
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line == inspect.LookCommand {
				// the machine answers ump's script itself, whatever it runs
				c.Line = umpdisks.Command
				return 0, false
			}
			return exec(c)
		}
	})
	d.waiting()
	if !w.known {
		d.setStatus(ownKeyUnknown)
	}
	if w.own == noAnswer {
		d.behindFirewall()
	}
	w.way = d.ways()
	w.logins = d.watchLogins()
	w.events = []string{fmt.Sprintf("%s, a host key of its own system is recorded: %t, its own system %s, the account has a password: %t", typ, w.known, w.own, password)}
	return w
}

func oneOf[T any](w *walk, of ...T) T { return of[w.rng.IntN(len(of))] }

// step has the next event happen, and some time go by.
func (w *walk) step() {
	then := oneOf(w, v1alpha1.ThenWait, v1alpha1.ThenBack)
	switch w.rng.IntN(24) {
	case 0, 1:
		w.operation("a move fails", func() { w.failsToMove(then) })
	case 2, 3:
		w.operation("a move, and the rescue system refuses the login", func() { w.lockedOut(then) })
	case 4:
		w.operation("a move, and nothing answers", func() {
			w.goesSilent()
			w.move(then)
			w.run("")
		})
	case 5:
		w.cancelled("a move", func() { w.move(v1alpha1.ThenBack) }, v1alpha1.StepEnterRescue, v1alpha1.StepCollect, v1alpha1.StepBootBack)
	case 6:
		first := v1alpha1.StepEnterProviderRescue
		if v1alpha1.WaitsInRescue(w.host()) {
			first = v1alpha1.StepLook // (it starts no other rescue system)
		}
		w.cancelled("an install", func() { w.installAgain() }, first, v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks)
	case 7:
		w.operation("a move whose reset does nothing", func() {
			w.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
			w.move(then)
			w.run("")
		})
	case 8:
		w.operation("a move whose reset the ISP refuses", func() {
			w.refused(w.rng.IntN(3))
			w.move(then)
			w.run("")
		})
	case 9:
		w.operation("a move, and meshi stops before it sends the reset", func() {
			w.stopped, w.stopWrite, w.stopRecord = false, 0, func(cp *rescueAcquisition) bool {
				return cp.Rescue != nil && cp.Rescue.Phase == install.PhaseReset && cp.Rescue.Started
			}
			w.move(then)
			w.run("")
		})
	case 10:
		w.operation("a move to wait there", func() { w.move(v1alpha1.ThenWait); w.run("") })
	case 11:
		w.operation("a move and back", func() { w.move(v1alpha1.ThenBack); w.run("") })
	case 12:
		w.power(v1alpha1.ActionReboot)
	case 13:
		w.power(v1alpha1.ActionReset)
	case 14:
		w.power(oneOf(w, v1alpha1.ActionPowerOff, v1alpha1.ActionPowerOffHard))
	case 15:
		w.power(v1alpha1.ActionPowerOn)
	case 16:
		w.atProvider()
	case 17, 18:
		action := oneOf(w, v1alpha1.ActionInspect, v1alpha1.ActionAcquire)
		w.check(action)
		h := w.note(action)
		w.expectSaid(h)
		w.expectSeen(h)
	case 19:
		n := w.loop().due(w.t)
		w.expectSaid(w.note(fmt.Sprintf("the loop looks %d times", n)))
	case 20, 21:
		action := oneOf(w, v1alpha1.ActionInspect, v1alpha1.ActionAcquire)
		how := w.broken()
		w.check(action)
		w.way.Store(wayOpen)
		w.expectSaid(w.note(action + ", and " + how))
	case 22, 23:
		how, l, n := w.broken(), w.loop(), 0
		for range waitingTries {
			n += l.due(w.t)
			w.clock.Add(waitingAgain)
		}
		w.way.Store(wayOpen)
		w.expectSaid(w.note(fmt.Sprintf("the loop looks %d times, and %s", n, how)))
	}
	if w.rng.IntN(12) == 0 {
		w.setKey(w.key.Namespace, false)
		if w.own == letsIn {
			w.letIn()
		}
		w.events = append(w.events, "the account has a new key")
	}
	later := oneOf(w, time.Second, time.Minute, 4*time.Minute, 6*time.Minute, 24*time.Hour)
	w.clock.Add(later)
	w.events = append(w.events, later.String()+" later")
}

// broken breaks the way to the server, and says how.
func (w *walk) broken() string {
	if how := oneOf(w, waySilent, wayNoKey); how == waySilent {
		w.way.Store(how)
		return "nothing answers"
	}
	w.way.Store(wayNoKey)
	return "something takes the connections and shows no host key"
}

// runs is the system that the server runs, once it booted or shut down.
func (w *walk) runs() string {
	for end := time.Now().Add(waitTimeout); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if s := w.srv.System(); s != installtest.SystemBooting && s != installtest.SystemStopping {
			return s
		}
	}
	w.t.Fatal("the server does not come to an end of its boot, or its shutdown")
	return ""
}

func inMemory(system string) bool {
	return system == installtest.SystemRescue || system == installtest.SystemImage
}

// runningIn is the host key of the rescue system that the server runs; "" where
// it runs none. Each start of one makes a new key.
func (w *walk) runningIn() string {
	if runs := w.runs(); inMemory(runs) {
		return ssh.FingerprintSHA256(w.srv.HostKeys(runs)[0])
	}
	return ""
}

// visible says whether meshi can tell that the server's own system runs.
func (w *walk) visible() bool { return w.own == letsIn || w.known && w.own != noAnswer }

// bad reports a broken rule.
func (w *walk) bad(rule, format string, args ...any) {
	w.t.Helper()
	w.t.Errorf("%s: %s", rule, fmt.Sprintf(format, args...))
}

// note has the account's listing say whether the server is on, writes down what
// happened, and returns the host then.
func (w *walk) note(what string) *v1alpha1.MeshiHost {
	w.t.Helper()
	runs := w.runs()
	power := provider.PowerOn
	if runs == installtest.SystemOff {
		power = provider.PowerOff
	}
	w.setStatus(func(h *v1alpha1.MeshiHost) { notePower(h, power) })
	h := w.host()
	op, said := h.Status.LastOperation, h.Status.Waiting
	w.events = append(w.events, fmt.Sprintf("%s\n\t%s %s: %s\n\tthe server runs %s, and the host says %s, runs %q: %q", what, op.Action, op.State, op.Message, runs, said.State, said.Runs, said.Message))
	return h
}

// cancelled has somebody cancel an operation at one of these steps, unless it
// failed before that.
func (w *walk) cancelled(what string, ask func(), steps ...string) {
	w.t.Helper()
	step := oneOf(w, steps...)
	w.operation(what+" is cancelled at "+step, func() {
		ask()
		h := w.until("", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Step == step })
		switch h.Status.LastOperation.State {
		case v1alpha1.OperationSucceeded:
			w.t.Fatalf("%s went through, and never was at %s", what, step)
		case v1alpha1.OperationFailed:
		default:
			w.removeRequest()
			w.run("")
		}
	})
}

// refused has the ISP refuse the next requests to restart the server, or not
// answer them.
func (w *walk) refused(times int) {
	f := fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/re*", Status: http.StatusLocked, Code: "locked", Times: times}
	if w.typ != cloudType {
		f.Path, f.Status, f.Code = "/reset/*", http.StatusConflict, "RESET_FAILED"
	}
	if w.rng.IntN(2) == 0 {
		f.Status, f.Code = http.StatusBadGateway, ""
	}
	w.fail(f)
}

func (w *walk) fail(f fakehetzner.Failure) {
	if w.typ == cloudType {
		w.cloud.Fail(f)
	} else {
		w.robot.Fail(f)
	}
}

// asBefore takes back what an event did to the ISP, to the way there and to
// meshi.
func (w *walk) asBefore() {
	w.mu.Lock()
	w.stopWrite = 0
	w.mu.Unlock()
	w.stopped, w.stopEffect, w.stopRecord, w.atEffect = false, "", nil, nil
	w.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
	w.srv.Cut(0)
	if w.typ == cloudType {
		w.cloud.ClearFailures()
	} else {
		w.robot.ClearFailures()
	}
}

// operation runs an operation of several steps, in which meshi may stop, and
// checks what it did to the server.
//
// The rule: an operation that fails starts no old system that nobody asked for,
// and leaves a server that was in use, or off, as it was. One deviation is
// decided: Hetzner Cloud does not say which host key its rescue system has. Where
// that one refuses the login, nobody can tell which system runs, so that meshi
// sends nothing more to it, and the server stays there. The host says so then:
// Unknown for a server that was off, which no later failure starts either, and
// Leaving for one that was in use, which the next one brings back.
func (w *walk) operation(what string, do func()) {
	w.t.Helper()
	const rule = "what an operation does that fails"
	before := w.runs()
	wasInUse := w.inUse || before == installtest.SystemRunning && w.visible()
	if w.rng.IntN(3) == 0 {
		after := 1 + w.rng.IntN(22)
		w.mu.Lock()
		w.stopped, w.stopWrite = false, w.writes+after
		w.mu.Unlock()
		what += fmt.Sprintf(", and meshi stops after its write %d", after)
	}
	do()
	w.asBefore()
	h := w.note(what)
	after, op, said := w.runs(), h.Status.LastOperation, h.Status.Waiting
	stays := func(runs v1alpha1.WaitingRuns) bool {
		return w.typ == cloudType && inMemory(after) && said.Runs == runs && said.OperationID == op.ID
	}
	if op.State == v1alpha1.OperationFailed {
		switch {
		case before != installtest.SystemRunning && after == installtest.SystemRunning && !wasInUse:
			w.bad(rule, "it started the old system, and nobody asked for that")
		case before == installtest.SystemRunning && after != installtest.SystemRunning && wasInUse && !stays(v1alpha1.WaitingRunsLeaving):
			w.bad(rule, "the server's own system was in use, and it runs %s now", after)
		case before == installtest.SystemOff && after != installtest.SystemOff && !stays(v1alpha1.WaitingRunsUnknown):
			w.bad(rule, "the server was off, and it runs %s now", after)
		}
	}
	if after == installtest.SystemRunning {
		w.inUse = wasInUse || op.State == v1alpha1.OperationSucceeded
	} else {
		// (one that waits there again is not in use any more)
		w.inUse = wasInUse && inMemory(after) && !v1alpha1.MayBeInRescue(h)
	}
	w.expectSaid(h)
}

// power has somebody ask for a power action, which the ISP or the server may
// ignore, and checks what the host makes of that.
//
// The rule: who asks for a restart asks for the server's own system, also where
// nothing came of that. Who asks to switch the server off does not, and who
// switches one on that is on asks for nothing. One deviation is decided: where
// somebody asked before to switch it off, or where it does not answer the loop, it
// may be off or going down, whatever the ISP says, so that switching it on is a
// restart.
func (w *walk) power(action string) {
	w.t.Helper()
	const rule = "what somebody asks for"
	before, was := w.runs(), w.host()
	goingDown := was.Status.Waiting.State == v1alpha1.WaitingNoAnswer
	if said := was.Status.Waiting; said.Runs == v1alpha1.WaitingRunsUnknown {
		power, _ := askedFor(was, said)
		goingDown = power != ""
	}
	how := oneOf(w, "taken", "taken", "taken", "ignored", "refused", "not answered")
	switch how {
	case "ignored":
		w.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
	case "refused":
		f := fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/*", Status: http.StatusLocked, Code: "locked", Times: 1}
		if w.typ != cloudType {
			f.Path, f.Status, f.Code = "/reset/*", http.StatusConflict, "RESET_FAILED"
		}
		w.fail(f)
	case "not answered":
		effect := map[string]string{v1alpha1.ActionPowerOff: "power-off", v1alpha1.ActionPowerOffHard: "power-off", v1alpha1.ActionPowerOn: "power-on"}[action]
		effect = nonEmpty(effect, "reset")
		w.stopped, w.stopEffect, w.atEffect = false, fmt.Sprintf("%s %d", effect, w.srv.Count(effect)+1), nil
	}
	asked := w.clock.Now()
	w.ask(action, nil)
	w.run("")
	w.asBefore()
	h, after := w.note(action+", "+how), w.runs()
	restart := false
	switch action {
	case v1alpha1.ActionReboot, v1alpha1.ActionReset:
		restart = true
	case v1alpha1.ActionPowerOn:
		restart = before == installtest.SystemOff || goingDown
	case v1alpha1.ActionPowerOff, v1alpha1.ActionPowerOffHard:
		w.inUse = w.inUse && !v1alpha1.MayBeInRescue(h)
	}
	if after == installtest.SystemOff {
		w.inUse = false
	} else if restart {
		w.inUse, w.inVain, w.askedAt = true, w.runningIn(), asked
		if v1alpha1.MayBeInRescue(h) {
			w.bad(rule, "somebody asked for the server's own system, and an operation that fails would leave it in the rescue system")
		}
	}
	if !restart && !v1alpha1.MayBeInRescue(h) && v1alpha1.MayBeInRescue(was) && inMemory(after) {
		w.bad(rule, "nobody asked for the server's own system, and an operation that fails would start it")
	}
	w.expectSaid(h)
}

// atProvider is somebody who restarts the server at its provider, or switches it
// on there. Where it counts as one that is in the rescue system, and its own
// system does not show which one it is, nothing tells meshi so: an operation that
// fails leaves it in the rescue system, as one that waited.
func (w *walk) atProvider() {
	w.t.Helper()
	what := "restarted at its provider"
	if w.runs() == installtest.SystemOff {
		what = "switched on at its provider"
		w.srv.PowerOn()
	} else {
		w.srv.Reset()
	}
	h := w.note(what)
	w.inUse = !v1alpha1.MayBeInRescue(h)
	w.expectSaid(h)
}

// expectSaid checks what the host says, whatever happened before.
//
// The rules: it does not say that a server which runs a rescue system runs
// another one, no host key of a rescue system is recorded as the server's own,
// and the account's password does not go to one. One deviation is decided: a
// restart that somebody asked for counts as done after 5 minutes, also where
// nothing came of it. A system that refuses the login counts as another one from
// then on, and gets the password where the account allows that.
func (w *walk) expectSaid(h *v1alpha1.MeshiHost) {
	w.t.Helper()
	op, said, in := h.Status.LastOperation, h.Status.Waiting, w.runningIn()
	counts := in != "" && in == w.inVain && !w.clock.Now().Before(w.askedAt.Add(backLimit))
	if in != "" && !counts {
		if !mayRunThere(said) {
			w.bad("what the host says", "%q, and the server runs a rescue system", said.Message)
		}
		for _, message := range []string{said.Message, op.Message} {
			for _, own := range []string{startedOwn, "own system answers", "own system runs again", "the server's own system runs"} {
				if strings.Contains(message, own) {
					w.bad("what the host says", "%q, and the server runs a rescue system", message)
				}
			}
		}
	}
	if key := h.Status.Inspection.HostKey; key != "" && !slices.ContainsFunc(w.srv.HostKeys(installtest.SystemRunning), func(k ssh.PublicKey) bool { return ssh.FingerprintSHA256(k) == key }) {
		w.bad("which host key is recorded", "%s is none of the server's own system", key)
	}
	targets, _ := w.logins.seen()
	for _, to := range targets[w.looked:] {
		if in != "" && !counts && to.Password != "" && to.PasswordToNewHostKey && to.KnownHostKey == "" && to.PasswordHeld == "" {
			w.bad("where the password goes", "to a new host key, and the server runs a rescue system")
		}
	}
	w.looked = len(targets)
}

// expectSeen checks what the host says after a look at a server whose own system
// runs, where that can tell: that it left the rescue system. The server is in use
// from then on.
func (w *walk) expectSeen(h *v1alpha1.MeshiHost) {
	w.t.Helper()
	if w.runs() != installtest.SystemRunning || !w.visible() {
		return
	}
	if mayRunThere(h.Status.Waiting) {
		w.bad("what a look finds", "the host says %s, runs %q, and the server runs its own system", h.Status.Waiting.State, h.Status.Waiting.Runs)
	}
	w.inUse = true
}
