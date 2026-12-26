// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"context"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
// switches it off or on there, while an operation runs. Meanwhile somebody turns the
// account's setting that its servers wait there on and off, and where it is on, meshi
// moves a server back that restarted (returns_walks_test.go). After each event it
// compares what the server runs with what the host says and with what meshi was
// allowed to do (the rules below). At the end of each walk somebody installs a new
// system on the server, wherever it is by then. The other tests of a server that
// waits have an order of events each; the walks are for the orders that nobody
// thought of.
//
// A walk is made from its seed alone, the kind of server too: a failure names
// the seed, lists the events, and can be repeated. MESHI_TEST_WALKS=300 walks
// with the seeds 1 to 300, in place of usualWalks.
//
// There are walks of another kind, on servers whose data is to be kept
// (waiting_walks_keep_test.go).

// usualWalks are the seeds of a usual run: one for each kind of server, and
// among them some whose walks showed a mistake that was made here once. In the last
// six meshi moves the server back: several times, and in the last two after another
// system ran there, and with meshi away in the middle of it.
var usualWalks = []uint64{60, 37, 2, 51, 52, 149, 30, 31, 200, 153, 94, 131, 20816, 1432, 1467, 1515, 1548, 3025, 4231}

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
	// tells says that a rescue system says that it runs from memory: nothing else
	// tells meshi so of one that somebody started at the ISP unseen. In the walks where
	// nobody does that its host key has to tell it.
	tells atomic.Bool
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
	// halfWritten is the host key of ump's rescue system that an install left the
	// server in which may have written.
	halfWritten string
	// way is what the way to the server does (ways).
	way *atomic.Int32
	// refuse says that the ISP answers no request to restart the server as long as
	// the event goes on, and deaf that what runs there takes no notice of a request
	// to shut down, or a while to.
	refuse, deaf bool
	// silent says that nothing answers from the next start of the server on, as long
	// as the event goes on, and unseen is the host key of a rescue system that the
	// server runs although nobody at meshi could see that: somebody restarted it at
	// the ISP while the system was armed. hidden is such a one that the last operation
	// began in: it may have logged in there, and left the server in another one.
	silent bool
	unseen string
	hidden string
	// wasIn is the host key of the rescue system that the server ran as an
	// operation began, or since somebody restarted it before its system was asked to
	// shut down; "" where it ran none.
	wasIn string
	// byISP is what somebody did last at the ISP while the operation ran, "" for
	// nothing, and since how often the host controller looked at the host after it.
	byISP  string
	since  int
	logins *loginsAfter
	read   int
	events []string
	// setting draws the changes of the account's setting, apart from rng, so
	// that they change no walk's other events; required is the setting.
	setting  *rand.Rand
	required bool
	// unnoticed says that somebody did something to the server at the ISP, and that
	// meshi could not see it since (sees).
	unnoticed bool
	// began is how much the ISP was asked for before the operation, and turnedDown
	// says that it refuses one of the requests or more while the event goes on.
	began      int
	turnedDown bool
	// back is what has to do with the moves back that meshi asks for by itself.
	back returning
	// keeps says that every install of the walk keeps the data, as decided says.
	keeps   bool
	decided *v1alpha1.DiskDecision
	// noted is the host as its controller last brought it in line (expectWords).
	noted *v1alpha1.MeshiHost
	// uncleanAt is how often the server's own system had ended when a look found
	// that it had not unmounted its file systems cleanly; 0 for never.
	uncleanAt int
	// started and uses are there for a server that came new
	// (new_servers_walks_test.go): its own system was started by somebody, and somebody
	// may use that, as uses says: "" where nobody does.
	started func()
	uses    func() string
}

// TestWaitingWalks: whatever happens to a server that waited, in whatever order,
// meshi keeps the rules.
func TestWaitingWalks(t *testing.T) {
	walks(t, usualWalks, func(s *testSuite, t *testing.T, seed uint64) *walk { return s.walk(t, seed, false) })
}

// walks walks with these seeds (walkSeeds).
func walks(t *testing.T, usual []uint64, start func(s *testSuite, t *testing.T, seed uint64) *walk) {
	t.Helper()
	s, name := needSuite(t), t.Name()
	for _, seed := range walkSeeds(t, usual) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			w := start(s, t, seed)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("MESHI_TEST_WALKS=%d go test -run '^%s$/^seed_%d$' ./internal/controller walks it again:\n%s", seed, name, seed, strings.Join(w.events, "\n"))
				}
			})
			for range walkEvents {
				if w.step(); w.keeps && !t.Failed() {
					w.triesToKeep()
				}
				if t.Failed() {
					return
				}
			}
			w.installs()
		})
	}
}

// walkSeeds are the seeds of a run of the walks.
func walkSeeds(t *testing.T, usual []uint64) []uint64 {
	t.Helper()
	v := os.Getenv("MESHI_TEST_WALKS")
	if v == "" {
		return usual
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		t.Fatalf("MESHI_TEST_WALKS=%q is no number of walks", v)
	}
	var seeds []uint64
	for i := range n {
		seeds = append(seeds, uint64(i+1))
	}
	return seeds
}

// walk makes the server of the walk with this seed, which waits in the rescue
// system. Twelve seeds in a row have each kind of server once. keeps says that the
// data on its disks is to be kept.
func (s *testSuite) walk(t *testing.T, seed uint64, keeps bool) *walk {
	t.Helper()
	w := &walk{
		rng:     rand.New(rand.NewPCG(seed, 0)),
		shut:    rand.New(rand.NewPCG(seed, 1)),
		isp:     rand.New(rand.NewPCG(seed, 2)),
		setting: rand.New(rand.NewPCG(seed, 3)),

		known: seed/2%2 == 0,
		own:   []string{letsIn, refusesKey, noAnswer}[seed/4%3],
		keeps: keeps,
	}
	w.meddled = w.isp.IntN(2) == 0
	w.tells.Store(w.meddled)
	w.back.rng = rand.New(rand.NewPCG(seed, 4))
	w.back.often = w.back.rng.IntN(2) == 0
	w.back.later = rand.New(rand.NewPCG(seed, 5))
	w.back.keeping = rand.New(rand.NewPCG(seed, 6))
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
			case w.tells.Load() && inMemory(c.System) && (c.Line == inspect.Command || c.Line == inspect.AcquireCommand):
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
	if keeps {
		if err := d.srv.SetDisks(installtest.LVMSurvey()); err != nil {
			t.Fatal(err)
		}
	}
	w.decides()
	if seed/12%2 == 0 {
		w.changeSetting()
	}
	d.looked = w.expectInLine
	d.once()
	w.events = []string{fmt.Sprintf("%s, a host key of its own system is recorded: %t, its own system %s, the account has a password: %t, and requires the rescue system: %t", typ, w.known, w.own, password, w.required)}
	return w
}

func oneOf[T any](from interface{ IntN(n int) int }, of ...T) T { return of[from.IntN(len(of))] }

// IntN has the walk's own source draw for oneOf.
func (w *walk) IntN(n int) int { return w.rng.IntN(n) }

// step has the next event happen, and some time go by.
func (w *walk) step() {
	then := oneOf(w, v1alpha1.ThenWait, v1alpha1.ThenBack)
	settled := w.changesSetting()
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
		w.cancelled("an install", w.asksForInstall, first, v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks)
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
		w.unnoticed = w.unnoticed && w.own == noAnswer // (as for the loop)
		h := w.note(action)
		w.expectSaid(h)
		w.expectSeen(h)
	case 19:
		w.looks()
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
	settled()
	w.movesBack()
	w.expectPhase()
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
	w.restartsAgain()
}

// installs has somebody install a new system on the server, which may go through
// or not, release the host where that left it held, and have the server wait in
// the rescue system once more. It comes after a walk's events, and changes none.
func (w *walk) installs() {
	w.t.Helper()
	if w.keeps {
		w.installsKeeping()
		return
	}
	settled, what := w.changesSetting(), "an install"
	if how := oneOf(w, installtest.Succeed, installtest.Succeed, installtest.Refuse, installtest.Fail); how != installtest.Succeed {
		installerEnds(how)(w.rescueHost)
		what += ", and the installer ends with " + string(how)
	}
	w.operation(what, func() { w.asksForInstall(); w.run("") })
	settled()
	w.expectPhase()
	w.clock.Add(time.Minute)
	w.releases()
}

// releases has somebody release the host where an install left it held, and have
// the server wait in the rescue system once more.
func (w *walk) releases() {
	w.t.Helper()
	if w.host().Spec.Hold != nil && !w.t.Failed() {
		settled := w.changesSetting()
		disks := oneOf(w, v1alpha1.ReleaseAsk, v1alpha1.ReleaseFree)
		w.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: disks})
		w.run("")
		w.note("a release, disks " + disks)
		settled()
		w.expectPhase()
		w.clock.Add(time.Minute)
	}
	if !w.t.Failed() {
		w.operation("a move to wait there", func() { w.move(v1alpha1.ThenWait); w.run("") })
		w.once()
		w.expectPhase()
	}
}

// decides has a person decide about the disks as they are now, and nothing else
// uses them.
func (w *walk) decides() {
	w.t.Helper()
	wish := eraseWish
	if w.keeps {
		wish = umpdisks.Wish{Way: umpdisks.WayKeep}
	}
	w.keepSurvey()
	w.decided = w.decideInstall(wish)
}

// asksForInstall has a person decide about the disks and ask for an install. What
// an install left half-written goes on with the decision before.
func (w *walk) asksForInstall() {
	w.t.Helper()
	w.action = v1alpha1.ActionInstall
	if !w.keeps || !v1alpha1.HalfWritten(w.host()) {
		w.decides()
	}
	w.install(w.decided)
}

// changeSetting has somebody turn the setting on or off that the account's
// servers wait in the rescue system.
func (w *walk) changeSetting() {
	w.t.Helper()
	w.required = !w.required
	required := w.required
	w.s.changeAccount(w.t, w.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true, Rescue: &v1alpha1.RescueSpec{Required: &required}}
	})
	w.events = append(w.events, fmt.Sprintf("the account requires the rescue system: %t", required))
	if w.accountSeen(); !required {
		w.away("the setting was off")
	}
}

// changesSetting has somebody change the setting in some of the events: before
// it, or while meshi is about to write the host the first time in it. What it
// returns runs after the event: the look at the host that the manager's watch
// of the accounts brings.
func (w *walk) changesSetting() (settled func()) {
	w.t.Helper()
	switch w.setting.IntN(8) {
	case 0:
		w.changeSetting()
		w.once()
	case 1:
		w.beforeWrite = w.changeSetting
		return func() {
			if w.beforeWrite != nil {
				w.beforeWrite = nil
				w.changeSetting()
			}
			w.once()
		}
	}
	return func() {}
}

// expectInLine checks, after each look of the host controller, also in the middle
// of an operation, that no write forgot the phase or the condition InRescue, and
// what the queue of the moves takes from the host: a move counts from its start
// on, not while it waits; and one that has no place any more only watches a server
// that meshi neither reset nor started since it asked it to shut down.
func (w *walk) expectInLine() {
	w.t.Helper()
	const rule = "what every write keeps in line"
	h := w.host()
	if want := v1alpha1.ComputePhase(h); h.Status.Phase != want {
		w.bad(rule, "the host is %s, and is to be %s: %+v", h.Status.Phase, want, h.Status.LastOperation)
	}
	state, why := v1alpha1.RescueState(h)
	if c := v1alpha1.InRescueCondition(h); c != nil && (c.Reason != state || c.Message != why) {
		w.bad(rule, "the condition says %s, %q, and the host %s, %q: %+v", c.Reason, c.Message, state, why, h.Status.LastOperation)
	}
	now, op := w.clock.Now(), h.Status.LastOperation
	counted := movesOf(h, now.Add(time.Second), now)
	if v1alpha1.Moving(h) {
		if _, ok := counted[op.ID]; !ok && now.Sub(op.StartedAt.Time) < moveHour {
			w.bad(rule, "the queue does not count a move that is under way: %+v", op)
		}
		// (a request that the ISP refuses does nothing, and is among those that it was
		// asked for)
		watched := onlyWatched(op) && !w.turnedDown
		for _, did := range w.asked()[w.began:] {
			if what, _, _ := strings.Cut(did, ": "); watched && what != pressed && !strings.HasSuffix(what, bySomebody) {
				w.bad(rule, "a move has no place in the queue any more, and meshi did more than ask the server to shut down: %q", did)
			}
		}
	} else if req := v1alpha1.MoveAsked(h); req != nil {
		if _, ok := counted[req.ID]; ok {
			w.bad(rule, "the queue counts a move that waits: %+v", op)
		}
	}
}

// expectPhase checks the condition InRescue and the phase, whatever happened
// before.
//
// The rules: a host of an account that does not require the rescue system has no
// condition, and the phase that it had before there was the setting. One that is
// held is Held in every account. Of any other account it is Available where the
// host says that its server waits there ready, and nothing else keeps it, and only
// there; and then the server runs that very
// rescue system, unless somebody restarted it at its provider and meshi could
// not see that yet: the loop looks every 10 minutes.
func (w *walk) expectPhase() {
	w.t.Helper()
	const rule = "whether the host is Available"
	h := w.host()
	defer w.expectWords(h)
	c, phase, said := v1alpha1.InRescueCondition(h), h.Status.Phase, h.Status.Waiting
	if !w.required {
		if want := v1alpha1.PhaseWithoutRescue(h); c != nil || phase != want {
			w.bad(rule, "%s with the condition %+v of an account that does not require it, want %s", phase, c, want)
		}
		return
	}
	if c == nil {
		w.bad(rule, "%s without a condition of an account that requires the rescue system", phase)
		return
	}
	free := v1alpha1.DisksFreeCondition(h)
	ready := said.State == v1alpha1.WaitingReady
	want := v1alpha1.HostPending
	switch {
	case h.Spec.Hold != nil:
		want = v1alpha1.HostHeld
	case ready && !v1alpha1.AwaitsAcquisition(h) && free != nil && (slices.Contains([]string{v1alpha1.DisksFreeBlank, v1alpha1.DisksFreeFreed, v1alpha1.DisksFreePolicy, v1alpha1.DisksFreeDecided}, free.Reason) ||
		free.Reason == v1alpha1.DisksFreeKeepsData && said.Clean != nil && *said.Clean):
		want = v1alpha1.HostAvailable
	}
	if phase != want || c.Reason != string(said.State) || (c.Status == metav1.ConditionTrue) != ready {
		w.bad(rule, "%s, and the condition says %s, %s; the host says that its server is %s, and its disks are %+v; want %s", phase, c.Status, c.Reason, said.State, free, want)
	}
	if ready && !w.unnoticed && !w.inPinned(said) {
		w.bad(rule, "%s, and the server runs %s, not the rescue system that it waited in", phase, w.runs())
	}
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

// runs is the system that the server runs, once it booted or shut down. One whose
// disks an installer left half-written does not come up from them: it goes on
// booting.
func (w *walk) runs() string {
	for start := time.Now(); time.Since(start) < waitTimeout; time.Sleep(5 * time.Millisecond) {
		s := w.srv.System()
		if s != installtest.SystemBooting && s != installtest.SystemStopping || s == installtest.SystemBooting && w.srv.Count("install") > 0 && time.Since(start) > time.Second {
			return s
		}
	}
	w.t.Fatal("the server does not come to an end of its boot, or its shutdown")
	return ""
}

func inMemory(system string) bool {
	return system == installtest.SystemRescue || system == installtest.SystemImage
}

// onDisks says whether the server runs its own system: the one that it had, or
// the one that an install put on its disks.
func onDisks(system string) bool {
	return system == installtest.SystemRunning || system == installtest.SystemInstalled
}

// runningIn is the host key of the rescue system that the server runs, once it
// booted or shut down; "" where it runs none. Each start of one makes a new key.
func (w *walk) runningIn() string {
	w.runs()
	return w.rescueHost.runningIn()
}

// runningIn is the host key of the rescue system that the server runs; "" where
// it runs none.
func (d *rescueHost) runningIn() string {
	if runs := d.srv.System(); inMemory(runs) {
		return ssh.FingerprintSHA256(d.srv.HostKeys(runs)[0])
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
	phases := phasesOf(w.s.c, w.host())
	err := patchStatus(context.Background(), phases.with(patcher{c: w.s.c, reader: w.s.c}), w.host(), func(h *v1alpha1.MeshiHost) {
		notePower(h, power)
		phases.setPhase(h, w.clock.Now())
	})
	if err != nil {
		w.t.Fatal(err)
	}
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
	w.refuse, w.turnedDown = times == 0, true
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
	w.hard, w.slow, w.downAt, w.refuse, w.turnedDown, w.deaf, w.silent = false, 0, time.Time{}, false, false, false, false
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
// Leaving for one that was in use, which the next one brings back. An install that
// fails once it may have written leaves the server where it is, and one that goes
// through leaves it in the new system.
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
	w.byISP, w.since, w.back.meshi = "", 0, w.r
	if w.meddled && w.isp.IntN(3) == 0 {
		w.meddle()
	}
	may, asked := w.hard || w.nothingToLose(), len(w.asked())
	w.began = asked
	before := w.runs()
	w.wasIn = w.runningIn()
	w.hidden = ""
	if w.wasIn == w.unseen {
		w.hidden = w.wasIn
	}
	wasInUse := w.inUse || onDisks(before) && w.visible()
	if w.rng.IntN(3) == 0 {
		after := 1 + w.rng.IntN(22)
		w.mu.Lock()
		w.stopped, w.stopWrite = false, w.writes+after
		w.mu.Unlock()
		what += fmt.Sprintf(", and meshi stops after its write %d", after)
	}
	sees := w.sees()
	do()
	w.between = nil
	if w.byISP != "" {
		what += fmt.Sprintf(", and somebody %s at the ISP meanwhile, %d looks before the end", w.byISP, w.since)
	}
	unseen := w.byISP != "" && (w.since < 2 || w.silent)
	if unseen {
		w.unseen = w.runningIn()
	}
	ignores, refuses, deaf := false, w.refuse, w.deaf
	w.srv.Configure(func(o *installtest.Options) { ignores = o.ResetDoesNotTake })
	w.asBefore()
	sees()
	w.unnoticed = w.unnoticed || unseen
	h := w.note(what)
	w.asksFor(h)
	if strings.Contains(h.Status.LastOperation.Message, "did not unmount system/root") {
		w.uncleanAt = w.endings()
	}
	after, op, said := w.runs(), h.Status.LastOperation, h.Status.Waiting
	installs := op.Action == v1alpha1.ActionInstall
	if w.hidden != "" && w.byISP != "" && said.OperationID != op.ID {
		w.unseen = w.runningIn() // (one system that nobody at meshi knows went for another)
	}
	// (an install resets what runs by the decision that it was given; one that went
	// through or may have written has used that up, and holds the host)
	took := installs && h.Spec.Hold != nil && h.Spec.Hold.OperationID == op.ID
	if may = may || took || w.nothingToLose(); installs && w.keeps {
		may = false // (nothing may, whatever became of the install)
	}
	for _, did := range w.asked()[asked:] {
		cut, ran, _ := strings.Cut(did, ": ")
		if _, others := strings.CutSuffix(cut, bySomebody); others || !onDisks(ran) || cut == pressed || cut == started {
			continue
		}
		if !may {
			w.bad("what an operation cuts off", "%s, and nobody allowed that", did)
		}
	}
	stays := func(runs v1alpha1.WaitingRuns) bool {
		return (w.typ == cloudType || ignores || deaf && before == installtest.SystemOff) && inMemory(after) && said.Runs == runs && said.OperationID == op.ID
	}
	wrote := took && op.State == v1alpha1.OperationFailed
	// (one that ended before it wrote leaves the system that the last install wrote)
	left := before == installtest.SystemInstalled && op.State == v1alpha1.OperationFailed && !wrote
	if installs && w.byISP == "" && ((op.State == v1alpha1.OperationSucceeded) != (after == installtest.SystemInstalled) && !left || wrote && after != installtest.SystemImage) {
		w.bad(rule, "the install ended %s, and the server runs %s", op.State, after)
	}
	if wrote {
		w.halfWritten = w.runningIn()
	}
	if op.State == v1alpha1.OperationFailed && !wrote {
		switch {
		case w.byISP != "", w.hidden != "":
		case !onDisks(before) && onDisks(after) && !wasInUse:
			w.bad(rule, "it started the old system, and nobody asked for that")
		case onDisks(before) && after == installtest.SystemOff && refuses && strings.HasSuffix(op.Message, "; "+leftText(leftOff)):
		case onDisks(before) && after != before && wasInUse && !stays(v1alpha1.WaitingRunsLeaving):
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
		// (one that waits there again is not in use any more; and one that ran its
		// own system was in use where the operation saw another host key than the
		// rescue system's, although nobody can tell whose that is: that may be a rescue
		// system that somebody started by hand)
		saw := (before == installtest.SystemRunning || w.hidden != "") && stays(v1alpha1.WaitingRunsLeaving)
		w.inUse = (wasInUse || saw) && inMemory(after) && !v1alpha1.MayBeInRescue(h)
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
	if w.hard = w.shut.IntN(4) == 0 && !w.back.own; w.hard {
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
	if w.inPinned(w.host().Status.Waiting) {
		w.back.there = w.clock.Now()
	}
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
	asked, sees := w.clock.Now(), w.sees()
	w.ask(action, nil)
	w.run("")
	w.asBefore()
	sees()
	h, after := w.note(action+", "+how), w.runs()
	w.asksFor(h)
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
		// (where the host says already that a restart before took it out of the
		// rescue system it runs, that one goes on counting)
		if in := w.runningIn(); in != w.inVain || asked.Before(w.askedAt.Add(backLimit)) || mayRunThere(was.Status.Waiting) {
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

// sees starts to watch what meshi does to the server. What it returns says at
// the end that meshi knows what the server runs, where it restarted the server
// or logged in to a system that shows which one it is. An operation that the ISP
// refuses before that leaves what the host said.
func (w *walk) sees() func() {
	targets, _ := w.logins.seen()
	restarts := w.srv.Count("reset")
	return func() {
		now, _ := w.logins.seen()
		if w.srv.Count("reset") > restarts || len(now) > len(targets) && w.visible() {
			w.unnoticed = false
		}
	}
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
	w.unnoticed = true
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

// wasUnclean is how a system ended that shut down as far as anybody saw, and left
// a file system that a look then found not unmounted cleanly.
const wasUnclean = "unclean"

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
		if cut, ran, _ := strings.Cut(did, ": "); onDisks(ran) {
			how = strings.TrimSuffix(cut, bySomebody)
		}
	}
	if w.endings() == w.uncleanAt {
		return wasUnclean
	}
	return how
}

// endings is how often the server's own system ended, the one time counted that
// it did before the walk.
func (w *walk) endings() int {
	return 1 + len(slices.DeleteFunc(w.asked(), func(did string) bool {
		_, ran, _ := strings.Cut(did, ": ")
		return !onDisks(ran)
	}))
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
// as that ended or while nothing answered it, the host says what held before, also of
// how the system on the disks ended, until it knows that rescue system. After
// an install that may have written the host says that, and its operation where the
// server is. A later operation whose reset does nothing takes that rescue system for
// the server's own system in its message, as it answers with the key from before, and
// leaves it alone. Why an operation failed tells of the time before its cleanup: where
// somebody restarted the server at the ISP meanwhile, only what the message says from
// there on is about the server now. How the system on the disks ended is only said of a
// server that is in the rescue system as far as anybody saw.
func (w *walk) expectSaid(h *v1alpha1.MeshiHost) {
	w.t.Helper()
	op, said := h.Status.LastOperation, h.Status.Waiting
	// inRescue says whether the server is in the rescue system in at a time, and
	// does not count as one that left it, or that nobody at meshi saw there
	inRescue := func(in string, at time.Time) bool {
		return in != "" && in != w.unseen && (in != w.inVain || at.Before(w.askedAt.Add(backLimit)))
	}
	in := w.runningIn()
	if inRescue(in, w.clock.Now()) {
		if !mayRunThere(said) && !(w.runs() == installtest.SystemImage && strings.Contains(said.Message, "half-written")) {
			w.bad("what the host says", "%q, and the server runs a rescue system", said.Message)
		}
		ended := op.Message
		if _, left, cleaned := strings.Cut(ended, "; cleanup"); cleaned && w.byISP != "" {
			ended = left
		}
		for _, message := range []string{said.Message, ended} {
			for _, own := range []string{startedOwn, "own system answers", "own system runs again", "the server's own system runs"} {
				if strings.Contains(message, own) && (in != w.halfWritten || message != ended) {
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
	case in != "" && in == w.unseen && !w.inPinned(said):
		// (it speaks of the rescue system before that one)
	case !onDisks(runs) && how != wasUnseen && *said.Clean != (how == pressed):
		w.bad("how the server's own system ended", "the host says that it shut down: %t, and it ended by %s", *said.Clean, how)
	}
	if in != "" && slices.Contains(said.OwnKeys, in) {
		w.bad("which host keys are the server's own", "%q, and the rescue system that runs there has one of them", said.OwnKeys)
	}
	own := slices.Concat(w.srv.HostKeys(installtest.SystemRunning), w.srv.HostKeys(installtest.SystemInstalled))
	if key := h.Status.Inspection.HostKey; key != "" && !slices.ContainsFunc(own, func(k ssh.PublicKey) bool { return ssh.FingerprintSHA256(k) == key }) {
		w.bad("which host key is recorded", "%s is none of the server's own system", key)
	}
	targets, _ := w.logins.seen()
	ran, at := w.logins.where()
	for i, to := range targets[w.read:] {
		if i += w.read; ran[i] != w.hidden && inRescue(ran[i], at[i]) && to.Password != "" && to.PasswordToNewHostKey && to.KnownHostKey == "" && to.PasswordHeld == "" {
			w.bad("where the password goes", "to a new host key, and the server ran a rescue system")
		}
	}
	w.read = len(targets)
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
func isOwnNow(runs string) bool { return onDisks(runs) }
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
