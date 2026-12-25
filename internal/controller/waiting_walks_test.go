// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"fmt"
	"io"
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
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// This file walks servers through random events, one after another: operations
// that fail, are cancelled or go through, power actions that the ISP or the
// system there may ignore, restarts at the provider, looks, a new key of the
// account, a system that ignores the request to shut down or is slow to, a meshi
// that stops in between, and somebody who restarts the server at the ISP, or
// switches it off or on there, while an operation runs. After each event it compares
// what the server runs with what the host says and with what meshi was allowed to
// do (the rules below). The other tests of a server that waits have an order of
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
	// shut decides what the server's system does when it is asked to shut down,
	// and whether a move may reset it. It is a source of its own, so that a seed
	// keeps its other events. So is isp, which decides what somebody does at the
	// ISP: in half of the walks nobody does more there than to restart the server
	// between two operations (meddled).
	shut, isp *rand.Rand
	meddled   bool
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
	way *atomic.Int32
	// refuse says that the ISP answers no request to restart the server as long as
	// the event goes on, and deaf that what runs there takes no notice of a request
	// to shut down, or a while to.
	refuse, deaf bool
	// silent says that nothing answers from the next start of the server on, as long
	// as the event goes on, and unseen is the host key of a rescue system that the
	// server runs although nobody at meshi could see that: somebody restarted it at
	// the ISP while the system was armed.
	silent bool
	unseen string
	// wasIn is the host key of the rescue system that the server ran as an
	// operation began, or since somebody restarted it before its system was asked to
	// shut down; "" where it ran none.
	wasIn string
	// byISP is what somebody did last at the ISP while the operation ran, "" for
	// nothing, and since how often the host controller looked at the host after it.
	byISP  string
	since  int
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
		shut:  rand.New(rand.NewPCG(seed, 1)),
		isp:   rand.New(rand.NewPCG(seed, 2)),
		known: seed/2%2 == 0,
		own:   []string{letsIn, refusesKey, noAnswer}[seed/4%3],
	}
	w.meddled = w.isp.IntN(2) == 0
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
			switch {
			case c.Line == inspect.LookCommand:
				// the machine answers ump's script itself, whatever it runs
				c.Line = umpdisks.Command
				return 0, false
			case w.meddled && inMemory(c.System) && (c.Line == inspect.Command || c.Line == inspect.AcquireCommand):
				// a rescue system says that it runs from memory: nothing else tells meshi
				// so of one that somebody started at the ISP unseen. In the other walks
				// its host key has to tell that
				to, said := c.Stdout, new(bytes.Buffer)
				c.Stdout = said
				status, done := exec(c)
				c.Stdout = to
				_, _ = io.WriteString(to, inspecttest.InMemory(said.String()))
				return status, done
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

func oneOf[T any](from interface{ IntN(n int) int }, of ...T) T { return of[from.IntN(len(of))] }

// IntN has the walk's own source draw for oneOf.
func (w *walk) IntN(n int) int { return w.rng.IntN(n) }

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
			w.silent = true
			w.move(then)
			w.run("")
		})
	case 5:
		w.cancelled("a move", func() { w.move(v1alpha1.ThenBack) }, v1alpha1.StepEnterRescue, v1alpha1.StepCollect, v1alpha1.StepBootBack)
	case 6:
		first := v1alpha1.StepEnterProviderRescue
		if at := w.host().Status.Waiting; mayRunThere(at) && at.ReadyAt != nil {
			first = v1alpha1.StepLook // (it starts no other rescue system where it gets in)
		}
		w.cancelled("an install", func() { w.installAgain() }, first, v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks)
		// (what was decided for it allows no reset later on)
		w.changeDisks(func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = nil })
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

// visible says whether meshi can tell that the server's own system runs: it gets
// in, or knows the host key, from a login or from before the move.
func (w *walk) visible() bool {
	own, keys := w.ownKeys(), w.host().Status.Waiting.OwnKeys
	known := w.known || slices.ContainsFunc(keys, func(k string) bool { return slices.Contains(own, k) })
	return w.own == letsIn || known && w.own != noAnswer
}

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
	there := func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Step == step }
	if w.shut.IntN(3) == 0 && slices.Contains(steps, v1alpha1.StepCollect) {
		// (a server that has no system to shut down is not asked to)
		step = v1alpha1.StepShutDown
		there = func(h *v1alpha1.MeshiHost) bool {
			at := h.Status.LastOperation.Step
			return at == v1alpha1.StepShutDown && recordOf(h).pressed() || at == v1alpha1.StepEnterRescue
		}
	}
	w.operation(what+" is cancelled at "+step, func() {
		ask()
		h := w.until("", there)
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
	w.refuse = times == 0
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
	w.hard, w.slow, w.downAt, w.refuse, w.deaf, w.silent = false, 0, time.Time{}, false, false, false
	w.ignoreButton(false)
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
// sends nothing more to it, and the server stays there; so does one that no reset
// restarts, and one that was off, answers nothing and does not shut down. One that
// went off stays off where the ISP starts it for no request.
// The host, or the operation, says so then:
// Unknown for a server that was off, which no later failure starts either, and
// Leaving for one that was in use, which the next one brings back.
//
// The other rule: it does not reset the server's own running system, or switch it
// off hard, unless whoever asked for the operation allowed that, a person decided
// that everything on the disks may go, or the last look found nothing on them. That
// holds whatever somebody does at the ISP meanwhile. How the server is left is that
// person's, too: only what they did not do is held against the operation then, and
// nothing where they had started a rescue system that nobody at meshi could see. And
// what is said of how it left the server is so (told).
func (w *walk) operation(what string, do func()) {
	w.t.Helper()
	const rule = "what an operation does that fails"
	what += w.toShutDown()
	w.byISP, w.since = "", 0
	if w.meddled && w.isp.IntN(3) == 0 {
		w.meddle()
	}
	may, asked := w.hard || w.nothingToLose(), len(w.asked())
	before := w.runs()
	w.wasIn = w.runningIn()
	hidden := w.wasIn != "" && w.wasIn == w.unseen
	wasInUse := w.inUse || before == installtest.SystemRunning && w.visible()
	if w.rng.IntN(3) == 0 {
		after := 1 + w.rng.IntN(22)
		w.mu.Lock()
		w.stopped, w.stopWrite = false, w.writes+after
		w.mu.Unlock()
		what += fmt.Sprintf(", and meshi stops after its write %d", after)
	}
	do()
	w.between = nil
	if w.byISP != "" {
		what += fmt.Sprintf(", and somebody %s at the ISP meanwhile, %d looks before the end", w.byISP, w.since)
	}
	if w.byISP != "" && (w.since < 2 || w.silent) {
		w.unseen = w.runningIn()
	}
	ignores, refuses, deaf := false, w.refuse, w.deaf
	w.srv.Configure(func(o *installtest.Options) { ignores = o.ResetDoesNotTake })
	w.asBefore()
	h := w.note(what)
	may = may || w.nothingToLose()
	for _, did := range w.asked()[asked:] {
		cut, ran, _ := strings.Cut(did, ": ")
		if _, others := strings.CutSuffix(cut, bySomebody); others || ran != installtest.SystemRunning || cut == pressed || cut == started {
			continue
		}
		if !may {
			w.bad("what an operation cuts off", "%s, and nobody allowed that", did)
		}
	}
	after, op, said := w.runs(), h.Status.LastOperation, h.Status.Waiting
	stays := func(runs v1alpha1.WaitingRuns) bool {
		return (w.typ == cloudType || ignores || deaf && before == installtest.SystemOff) && inMemory(after) && said.Runs == runs && said.OperationID == op.ID
	}
	if op.State == v1alpha1.OperationFailed {
		switch {
		case w.byISP != "", hidden:
		case before != installtest.SystemRunning && after == installtest.SystemRunning && !wasInUse:
			w.bad(rule, "it started the old system, and nobody asked for that")
		case before == installtest.SystemRunning && after == installtest.SystemOff && refuses && strings.HasSuffix(op.Message, "; "+leftText(leftOff)):
		case before == installtest.SystemRunning && after != installtest.SystemRunning && wasInUse && !stays(v1alpha1.WaitingRunsLeaving):
			w.bad(rule, "the server's own system was in use, and it runs %s now", after)
		case before == installtest.SystemOff && after != installtest.SystemOff && !stays(v1alpha1.WaitingRunsUnknown):
			w.bad(rule, "the server was off, and it runs %s now", after)
		}
	}
	switch {
	case w.byISP != "":
		w.inUse = w.asSaid(h)
	case after == installtest.SystemRunning:
		// (meshi knows it by the host keys that it had before the move, too)
		w.inUse = wasInUse || op.State == v1alpha1.OperationSucceeded || !v1alpha1.MayBeInRescue(h)
	default:
		// (one that waits there again is not in use any more)
		w.inUse = wasInUse && inMemory(after) && !v1alpha1.MayBeInRescue(h)
	}
	w.expectTold(op.Message, after)
	if said.OperationID == op.ID {
		w.expectTold(said.Message, after)
	}
	w.expectSaid(h)
}

// toShutDown has the next move allow the reset of a server that does not shut
// down, or not, and its system ignore the request to, or take a while: less than
// a move waits that may reset the server, less than any other one waits, or less
// than its cleanup does.
func (w *walk) toShutDown() (what string) {
	w.t.Helper()
	if w.hard = w.shut.IntN(4) == 0; w.hard {
		what = ", hard"
	}
	switch n := w.shut.IntN(8); {
	case n == 0:
		what += ", and the system there ignores the request to shut down"
	case n < 4:
		w.slow = []time.Duration{hardAfter - 2*time.Minute, hardAfter + 2*time.Minute, shutLimit + 5*time.Minute}[n-1]
		what += fmt.Sprintf(", and the system there takes %s to shut down", w.slow)
	default:
		return what
	}
	w.deaf = true
	w.ignoreButton(true)
	return what
}

// nothingToLose says whether a person decided that everything on the server's
// disks may go, or whether the last look found nothing on them.
func (w *walk) nothingToLose() bool {
	w.t.Helper()
	h := w.host()
	d, err := w.r.hostDisks(w.t.Context(), h)
	if err != nil {
		w.t.Fatal(err)
	}
	return hostdisks.NothingToLose(h, d, w.clock.Now()) || emptyDisks(h)
}

// What somebody does at the ISP.
const (
	resetsIt   = "resets the server"
	cutsIt     = "switches the server off"
	cyclesIt   = "switches the server off and on"
	cutsAWhile = "switches the server off, and on later"
)

// meddle has somebody act at the ISP while the next operation runs, before one of
// the first looks of the host controller at the host, or right after meshi asked
// the ISP for something: they restart the server, switch it off, or on where it is
// off.
func (w *walk) meddle() {
	does := oneOf(w.isp, resetsIt, cutsIt, cyclesIt, cutsAWhile)
	at, again := 1+w.isp.IntN(30), 1+w.isp.IntN(20)
	now := func(looks int) bool { return looks == at }
	if w.isp.IntN(2) == 0 {
		requests := len(w.asked()) + 1 + w.isp.IntN(3)
		now = func(int) bool { return len(w.asked()) >= requests }
	}
	looks, acted := 0, false
	w.between = func() {
		looks++
		if acted {
			w.since++
		}
		switch {
		case !acted && now(looks):
			acted = true
			w.atISP(does)
		case w.byISP == cutsAWhile && w.since == again && w.srv.System() == installtest.SystemOff:
			w.atISP(cutsAWhile)
		}
	}
}

// atISP is somebody who does this with the server at the ISP. One that is off they
// switch on.
func (w *walk) atISP(does string) {
	ran := w.runs()
	switch how := wasCut; {
	case ran == installtest.SystemOff:
		does = "switches the server on"
		w.srv.PowerOn()
	case does == resetsIt:
		w.did(wasReset, ran)
		w.srv.Reset()
	default:
		if rec := recordOf(w.host()); rec.pressed() && !rec.Shut.Down {
			how = wasUnseen
		}
		w.did(how, ran)
		if w.srv.PowerOff(); does == cyclesIt {
			w.srv.PowerOn()
		}
	}
	w.byISP, w.since = does, 0
	if in := w.runningIn(); !recordOf(w.host()).pressed() {
		w.wasIn = in
	}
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
		w.inUse = true
		if in := w.runningIn(); in != w.inVain || asked.Before(w.askedAt.Add(backLimit)) {
			w.inVain, w.askedAt = in, asked
		}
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
	does := resetsIt
	if w.meddled {
		does = oneOf(w.isp, resetsIt, cutsIt, cyclesIt)
	}
	w.atISP(does)
	h := w.note("somebody " + w.byISP + " at the ISP")
	w.inUse = w.asSaid(h)
	w.expectSaid(h)
}

// asSaid is whether a server is in use that somebody restarted at the ISP, or
// switched off or on: as the host says. Who starts it there asks for its own system,
// as far as meshi can see that.
func (w *walk) asSaid(h *v1alpha1.MeshiHost) bool {
	return w.runs() != installtest.SystemOff && !v1alpha1.MayBeInRescue(h)
}

// wasUnseen is how a system ended whose power somebody cut at the ISP after it was
// asked to shut down, before it did: the ISP says that the server is off, as after a
// shutdown.
const wasUnseen = "unseen"

// bySomebody marks what somebody did at the ISP among what meshi asked it for.
const bySomebody = " by somebody"

// did writes down, beside what the ISP was asked for, what somebody did there to
// the system that the server ran.
func (w *walk) did(what, ran string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.switched = append(w.switched, what+bySomebody+": "+ran)
}

// ended is how the server's own system ended when it ran last, as the ISP was
// asked for it; pressed at the start of a walk.
func (w *walk) ended() string {
	how := pressed
	for _, did := range w.asked() {
		if cut, ran, _ := strings.Cut(did, ": "); ran == installtest.SystemRunning {
			how = strings.TrimSuffix(cut, bySomebody)
		}
	}
	return how
}

// expectSaid checks what the host says, whatever happened before.
//
// The rules: it does not say that a server which runs a rescue system runs
// another one, or that the system on its disks shut down where that was cut off,
// or the reverse; no host key of a rescue system is recorded as the server's own,
// and the account's password does not go to one. Three deviations are decided: a
// restart that somebody asked for counts as done after 5 minutes, also where
// nothing came of it. A system that refuses the login counts as another one from
// then on, and gets the password where the account allows that. And where somebody
// restarted the server at the ISP into the rescue system that an operation had armed,
// as that ended or while nothing answered it, the host says what held before. How
// the system on the disks ended is only said of a server that is in the rescue
// system as far as anybody saw.
func (w *walk) expectSaid(h *v1alpha1.MeshiHost) {
	w.t.Helper()
	op, said, in := h.Status.LastOperation, h.Status.Waiting, w.runningIn()
	counts := in != "" && (in == w.inVain && !w.clock.Now().Before(w.askedAt.Add(backLimit)) || in == w.unseen)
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
	runs := w.runs()
	switch how := w.ended(); {
	case said.Clean == nil:
	case !v1alpha1.StillInRescue(h) || h.Status.Power == v1alpha1.PowerOff:
		w.bad("how the server's own system ended", "the host says that it shut down: %t, and does not know that the server is in the rescue system since", *said.Clean)
	case runs != installtest.SystemRunning && how != wasUnseen && *said.Clean != (how == pressed):
		w.bad("how the server's own system ended", "the host says that it shut down: %t, and it ended by %s", *said.Clean, how)
	}
	if in != "" && slices.Contains(said.OwnKeys, in) {
		w.bad("which host keys are the server's own", "%q, and the rescue system that runs there has one of them", said.OwnKeys)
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

// told is what a message says of how an operation left the server, and what the
// server runs where that is so.
var told = map[string]func(runs string) bool{
	leftText(leftOff):                  isOffNow,
	leftOffThere:                       isOffNow,
	"the server is switched off again": isOffNow,
	"it is off again":                  isOffNow,
	leftText(leftOn):                   isOwnNow,
	leftText(leftUp):                   isOwnNow,
	leftText(leftOnUnseen):             isOnNow,
	leftText(leftStays):                isOnNow,
	leftText(leftQuiet):                isOnNow,
	leftText(leftSilent):               isOnNow,
	leftText(leftOther):                isOnNow,
	"was left in the rescue system":    inMemory,
	"was left in ump's rescue system":  inMemory,
	"still waits in the rescue system": inMemory,
}

func isOffNow(runs string) bool { return runs == installtest.SystemOff }
func isOwnNow(runs string) bool { return runs == installtest.SystemRunning }
func isOnNow(runs string) bool  { return runs != installtest.SystemOff }

// expectTold checks what a message says of the server right after the operation: not
// where somebody did something at the ISP as it ended, which meshi may have seen no
// more. One that runs another rescue system than the one that it ran as it was asked
// to shut down did go off.
func (w *walk) expectTold(message, runs string) {
	w.t.Helper()
	if strings.Contains(message, "meshi watches") {
		w.bad("what the end of an operation says", "%q, and nobody watches the server any more", message)
	}
	if w.byISP != "" && w.since < 2 {
		return
	}
	if in := w.runningIn(); in != "" && in != w.wasIn && in != w.unseen && strings.Contains(message, leftText(leftStays)) {
		w.bad("what the end of an operation says", "%q, and the server runs a rescue system that it did not run then", message)
	}
	for says, holds := range told {
		if strings.Contains(message, says) && !holds(runs) {
			w.bad("what the end of an operation says", "%q, and the server runs %s", message, runs)
		}
	}
}

// expectSeen checks what the host says after a look at a server whose own system
// runs, where that can tell: that it left the rescue system, and not that it is off.
// The server is in use from then on.
func (w *walk) expectSeen(h *v1alpha1.MeshiHost) {
	w.t.Helper()
	if w.runs() != installtest.SystemRunning || !w.visible() {
		return
	}
	if mayRunThere(h.Status.Waiting) {
		w.bad("what a look finds", "the host says %s, runs %q, and the server runs its own system", h.Status.Waiting.State, h.Status.Waiting.Runs)
	}
	if saysOff(h.Status.Waiting) {
		w.bad("what a look finds", "%q, and the server runs its own system", h.Status.Waiting.Message)
	}
	w.inUse = true
}
