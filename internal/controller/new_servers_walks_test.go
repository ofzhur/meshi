// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// This file walks servers that come to an account which has meshi take its new ones
// (new_servers.go) through random events: a server that is as new as it can be, or one
// that only seems so, and until meshi has moved it into the rescue system, syncs that
// fail, a meshi that restarts, somebody who takes the server or its account, asks for
// something else, logs in to the server, puts data on it or restarts it at the ISP, an
// ISP that refuses, also for the number of the requests, a clock that is set back, other
// credentials. Once the server waits there, the events of the other walks go on with it
// (waiting_walks_test.go), with their rules, and in some of the walks somebody decides
// there that its data is to be kept: those of the walks that keep it go on then
// (waiting_walks_keep_test.go).
//
// The rules: meshi asks a server's own system to shut down by itself only once, where
// the server came while this meshi watched, its system was made since, and up to then
// nothing showed that anybody uses it, nobody took it, or its account, out of meshi's
// hands or asked for anything, and it came less than 24 hours ago; and it never cuts
// that system off. Whatever else happens leaves the server to a person, for good, and
// running its own system. Where nothing at all happens it is moved. And what the
// account's rule decided about the disks is there only for as long as the server is a
// new one, which ends as well where somebody used its own system between two stays in the
// rescue system.

// usualArrivals are the seeds of a usual run.
var usualArrivals = []uint64{1, 2, 3, 4, 5, 6, 7, 8}

const ruleNew = "what meshi does with a new server by itself"

// arrivalWalk is a server that comes, and that things happen to.
type arrivalWalk struct {
	*arrivingHost
	rng *rand.Rand
	// keeping draws whether who decides about the disks keeps what is on them, and when
	// somebody does once the server waits.
	keeping *rand.Rand
	way     *atomic.Int32
	events  []string
	// came is when the listing began that had the server first.
	came time.Time
	// never says why meshi may not ask the server to shut down by itself, from now on
	// and for good; "" while nothing forbids it. maybe says why it need not, though it
	// may.
	never, maybe string
	// there says that the server came in the rescue system.
	there bool
	// deleted says of a host that somebody deleted that its server had been switched
	// before (somebodySwitched): the history went with it.
	deleted bool
	// before is how much the ISP was asked for before the last look of the host
	// controller, and presses are meshi's own requests to shut down.
	before, presses int
}

// TestWaitingWalksOfNewServers: whatever a server is like that comes, and whatever
// happens to it, in whatever order, meshi keeps the rules.
func TestWaitingWalksOfNewServers(t *testing.T) {
	s := needSuite(t)
	for _, seed := range walkSeeds(t, usualArrivals) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			w := s.arrivalWalk(t, seed)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("MESHI_TEST_WALKS=%d go test -run '^TestWaitingWalksOfNewServers$/^seed_%d$' ./internal/controller walks it again:\n%s", seed, seed, strings.Join(w.events, "\n"))
				}
			})
			for range 8 {
				if h := w.host(); t.Failed() || h.Status.Waiting != nil {
					break
				}
				w.event()
				w.goesOn()
			}
			if w.ends(); !t.Failed() && v1alpha1.CameNew(w.host()) {
				w.waitsOn(seed)
			}
		})
	}
}

func (w *arrivalWalk) IntN(n int) int { return w.rng.IntN(n) }

func (w *arrivalWalk) note(what string, args ...any) {
	w.events = append(w.events, fmt.Sprintf(what, args...))
}

func (w *arrivalWalk) bad(format string, args ...any) {
	w.t.Helper()
	w.t.Errorf("%s: %s", ruleNew, fmt.Sprintf(format, args...))
}

// arrivalWalk has the server of the walk with this seed come, and one sync find it.
func (s *testSuite) arrivalWalk(t *testing.T, seed uint64) *arrivalWalk {
	t.Helper()
	w := &arrivalWalk{rng: rand.New(rand.NewPCG(seed, 6)), keeping: rand.New(rand.NewPCG(seed, 7))}
	how := arriving{typ: bothTypes[seed%2], ready: func(n *arrivingHost) { w.way = n.ways() }}
	age := func(*inspecttest.Age) {}
	like := "a fresh one"
	odd := func(what string) { like, w.never = what, what }
	switch w.IntN(24) {
	case 0:
		odd("its system was made before the last listing without it")
		age = func(a *inspecttest.Age) { a.Made = a.Made.Add(-2 * time.Minute) }
	case 1:
		odd("it has run since before that")
		age = func(a *inspecttest.Age) { a.Started = a.Made.Add(-time.Hour) }
	case 2:
		odd("somebody used it")
		age = func(a *inspecttest.Age) { a.Used = []string{oneOf(w, "login", "history", "script")} }
	case 3:
		odd("it has a service")
		age = func(a *inspecttest.Age) { a.Ports = []int{443} }
	case 4:
		odd("ump installed it")
		age = func(a *inspecttest.Age) { a.Ump = true }
	case 5:
		odd("its clock is off")
		age = func(a *inspecttest.Age) { a.ClockOff = oneOf(w, -time.Hour, time.Hour) }
	case 6:
		odd("it has data")
		how.disks = oneOf(w, installtest.LVMSurvey(), withUnknown(installtest.DefaultSurvey()), blankSurvey(installtest.DefaultSurvey()))
	case 7:
		odd("it does not take the key")
		how.refuses = true
	case 8:
		odd("it came before the list was closed")
		how.open = true
	case 9:
		like, w.never, w.there = "one in the rescue system", "it is there already", true
		how.handedOver = true
	case 10:
		odd("it is in the rescue system, with data")
		w.there, how.handedOver, how.disks = true, true, installtest.LVMSurvey()
	}
	w.arrivingHost = s.arrivingServer(t, how)
	if rand.New(rand.NewPCG(seed, 8)).IntN(3) == 0 && !w.there {
		like += ", made by the ISP's installer"
		byInstaller(&w.age)
	}
	age(&w.age)
	w.between = func() { w.before = len(w.asked()) }
	w.looked = w.check
	w.clock.Add(oneOf(w, time.Minute, 10*time.Minute, time.Hour))
	w.came = w.clock.Now()
	w.sync()
	w.note("%s: %s, %s", how.typ, like, w.host().Status.Acquisition.Arrival)
	return w
}

// takes notes that something happened that ends what meshi does with the server by
// itself, until its system was asked to shut down: also what only a look there shows,
// as meshi looks once more right before that.
func (w *arrivalWalk) takes(why string) {
	if w.maybe = why; w.presses == 0 && w.never == "" {
		w.never = why
	}
}

// used has somebody log in to the server, at a terminal or with a tool.
func (w *arrivalWalk) used(terminal bool) (what string) {
	if terminal {
		w.age.Used = []string{"login"}
		return "somebody logs in to it"
	}
	w.log.Login(w.clock.Now(), "198.51.100.7 50122")
	return "a tool logs in to it, without a terminal"
}

// event has the next thing happen.
func (w *arrivalWalk) event() {
	w.t.Helper()
	ns, name := w.key.Namespace, w.key.Name
	h := w.host()
	asked := v1alpha1.OperationActive(h)
	switch w.IntN(29) {
	case 0:
		w.fail(fakehetzner.Failure{Method: http.MethodGet, Path: map[v1alpha1.ProviderType]string{robotType: "/server", cloudType: "/servers"}[w.typ], Status: http.StatusInternalServerError, Times: 5})
		w.sync()
		w.clears()
		w.note("a sync fails")
	case 1:
		w.restart()
		w.takes("another meshi goes on")
		w.note("meshi restarts")
	case 2, 3, 4:
		tc := oneOf(w, arrivalOwners...)
		tc.do(w)
		w.takes(tc.name)
		w.note("%s", tc.name)
		if w.IntN(2) == 0 {
			w.sync()
			w.once()
			if v1alpha1.OperationActive(w.host()) {
				w.runs(3)
			}
			tc.undo(w)
			w.note("and gives it back")
		}
	case 5:
		if !asked {
			break
		}
		w.removeRequest()
		if op := w.host().Status.LastOperation; op != nil && v1alpha1.IsOwnMove(op.Action, op.RequestedBy) || v1alpha1.OwnMoveAsked(h) {
			w.takes("somebody cancels the move")
		}
		w.maybe = "somebody cancels something"
		w.note("somebody cancels what is asked for")
	case 6:
		action := oneOf(w, v1alpha1.ActionInspect, v1alpha1.ActionRefresh, v1alpha1.ActionAcquire)
		if !asked || v1alpha1.OwnMoveAsked(h) {
			w.ask(action, nil)
			w.maybe = "somebody looks at it"
			w.note("somebody asks for %s", action)
		}
	case 7:
		action := oneOf(w, v1alpha1.ActionReboot, v1alpha1.ActionPowerOff, v1alpha1.ActionSetRDNS)
		if !asked || v1alpha1.OwnMoveAsked(h) {
			var params map[string]string
			if action == v1alpha1.ActionSetRDNS {
				params = map[string]string{v1alpha1.ParamIP: w.address, v1alpha1.ParamName: "shop.example.com"}
			}
			w.ask(action, params)
			w.takes("somebody asks for " + action)
			w.note("somebody asks for %s", action)
		}
	case 8:
		if w.srv.System() == installtest.SystemRunning {
			w.did(wasReset, installtest.SystemRunning)
			w.srv.Reset()
			w.age.Started = w.clock.Now()
			w.maybe = "somebody restarts it at the ISP"
			w.note("somebody restarts it at the ISP")
		}
	case 9:
		what := w.used(w.IntN(2) == 0)
		w.takes(what)
		w.note("%s", what)
	case 10:
		if !w.there && w.srv.System() == installtest.SystemRunning {
			if err := w.srv.SetDisks(installtest.LVMSurvey()); err != nil {
				w.t.Fatal(err)
			}
			w.takes("somebody puts data on it")
			w.note("somebody puts data on it")
		}
	case 11, 12:
		way := oneOf(w, waySilent, wayNoKey)
		w.way.Store(way)
		w.maybe = "nothing answers for a while"
		w.note("nothing answers at its address (%d)", way)
	case 13:
		w.way.Store(wayStranger)
		w.maybe = "another server answers"
		w.note("another server answers at its address")
	case 14:
		w.way.Store(wayOpen)
		w.note("it answers again")
	case 15:
		path := map[v1alpha1.ProviderType]string{robotType: "/boot/*", cloudType: "/servers/*/actions/enable_rescue"}[w.typ]
		w.fail(fakehetzner.Failure{Method: http.MethodPost, Path: path, Status: http.StatusConflict, Code: "BOOT_ALREADY_ENABLED", Times: 1 + w.IntN(8)})
		w.maybe = "the ISP refuses to arm its rescue system"
		w.note("the ISP refuses to arm its rescue system")
	case 16:
		w.ignoreButton(true)
		w.maybe = "its system ignores the button"
		w.note("its system ignores the request to shut down")
	case 17:
		back := oneOf(w, time.Hour, 3*time.Hour)
		w.clock.Add(-back)
		// (the server's clock goes on)
		w.age.ClockOff += back
		for _, at := range []*time.Time{&w.age.Made, &w.age.Started, &w.age.LogFrom, &w.age.Journals, &w.age.Journal} {
			if !at.IsZero() {
				*at = at.Add(-back)
			}
		}
		w.takes("the clock was set back")
		w.note("the clock is set back by %s", back)
	case 18:
		w.s.changeSecret(w.t, ns, "rescue-credentials", func(s *corev1.Secret) {
			s.Annotations = map[string]string{"example.com/rotated": w.clock.Now().String()}
		})
		w.sync()
		w.takes("the account has other credentials")
		w.note("the account gets other credentials")
	case 19:
		if asked || w.accountNow().Spec.Paused { // (no sync makes another then)
			break
		}
		w.deleted = w.somebodySwitched()
		if err := w.s.c.Delete(context.Background(), h); err != nil {
			w.t.Fatal(err)
		}
		w.looked = nil // (there is no host to look at)
		w.once()
		w.looked = w.check
		w.sync()
		w.takes("somebody deleted its host")
		w.note("somebody deletes its host, and a sync makes another")
	case 20:
		w.takes("another account has the same server")
		w.note("another account gets the same server")
		o := &v1alpha1.MeshiHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: w.s.namespace(w.t), Name: "theirs-" + name, Labels: map[string]string{labelDirect: "true"}},
			Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "theirs"}, ServerID: h.Spec.ServerID},
		}
		if err := w.s.c.Create(context.Background(), o); err != nil {
			w.t.Fatal(err)
		}
		w.near = append(w.near, o.Namespace)
	case 21:
		if d := w.s.hostDisks(w.t, w.key); d == nil || d.Status.Survey == nil {
			break
		} else if d.Spec.Decision != nil {
			w.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil })
			w.takes("somebody took the decision back")
			w.note("somebody takes the decision about its disks back")
		} else if !w.there {
			what := "somebody decides that everything on its disks may go"
			if w.keeping.IntN(2) == 0 {
				what = "somebody puts data on it, and decides that it is to be kept"
				w.keepsData()
			} else {
				w.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowListed})
			}
			w.takes(what)
			w.note("%s", what)
		}
	case 22:
		hours := oneOf(w, 3*time.Hour, 26*time.Hour)
		w.clock.Add(hours)
		w.maybe = "time goes by"
		w.note("%s later", hours)
	case 23, 24, 25:
		path, times := oneOf(w, map[v1alpha1.ProviderType][]string{
			robotType: {"/boot/*", "/boot/*/rescue", "/reset/*", "/server/*"},
			cloudType: {"/servers/*", "/servers/*/actions/enable_rescue", "/servers/*/actions/shutdown"},
		}[w.typ]...), 1+w.IntN(9)
		if w.typ == cloudType {
			w.cloud.RateLimit(path, times)
		} else {
			w.robot.RateLimit(path, times)
		}
		w.maybe = "the ISP refuses requests for their number"
		w.note("the ISP refuses %d requests for %s for their number", times, path)
	default:
		w.note("nothing happens")
	}
}

// arrivalOwners are who takes a server, or its account, from meshi: some of
// arrivalTakings, through the store.
var arrivalOwners = []struct {
	name     string
	do, undo func(*arrivalWalk)
}{
	{"somebody leaves it alone", func(w *arrivalWalk) {
		w.changes(func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", Note: "runs the old shop", At: ptrTime(w.clock.Now())}
		})
	}, func(w *arrivalWalk) { w.changes(func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil }) }},
	{"it goes into maintenance", func(w *arrivalWalk) {
		w.changes(func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
	}, func(w *arrivalWalk) { w.changes(func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false }) }},
	{"it gets a login of its own", func(w *arrivalWalk) {
		w.changes(func(h *v1alpha1.MeshiHost) { h.Spec.Login = &v1alpha1.HostLogin{User: "root"} })
	}, func(w *arrivalWalk) { w.changes(func(h *v1alpha1.MeshiHost) { h.Spec.Login = nil }) }},
	{"the account is paused", func(w *arrivalWalk) {
		w.changesAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	}, func(w *arrivalWalk) {
		w.changesAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = false })
	}},
	{"the setting is turned off", func(w *arrivalWalk) {
		w.changesAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(false) })
	}, func(w *arrivalWalk) {
		w.changesAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(true) })
	}},
	{"the acquisition is turned off", func(w *arrivalWalk) {
		w.changesAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil })
	}, func(w *arrivalWalk) {
		w.changesAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(true) })
	}},
}

func (w *arrivalWalk) changes(do func(*v1alpha1.MeshiHost)) {
	w.t.Helper()
	w.s.changeHost(w.t, w.key.Namespace, w.key.Name, do)
}

func (w *arrivalWalk) changesAccount(do func(*v1alpha1.MeshiAccount)) {
	w.t.Helper()
	w.s.changeAccount(w.t, w.account.Namespace, w.account.Name, do)
	w.sync() // (a sync follows each change of the account)
}

func (w *arrivalWalk) fail(f fakehetzner.Failure) {
	if w.typ == cloudType {
		w.cloud.Fail(f)
	} else {
		w.robot.Fail(f)
	}
}

// decision is what is decided about the server's disks, nil for nothing.
func (w *arrivalWalk) decision() *v1alpha1.DiskDecision {
	w.t.Helper()
	if d := w.s.hostDisks(w.t, w.key); d != nil {
		return d.Spec.Decision
	}
	return nil
}

func (w *arrivalWalk) clears() {
	if w.typ == cloudType {
		w.cloud.ClearFailures()
	} else {
		w.robot.ClearFailures()
	}
}

// did notes what somebody did at the ISP, as walk.did does.
func (w *arrivalWalk) did(what, ran string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.switched = append(w.switched, what+bySomebody+": "+ran)
}

// goesOn has the two controllers go on for a while.
func (w *arrivalWalk) goesOn() {
	w.t.Helper()
	switch w.IntN(6) {
	case 0:
	case 1:
		w.clock.Add(DefaultSyncInterval)
		w.sync()
	case 2, 3:
		w.runs(1 + w.IntN(4))
	case 4:
		w.runs(5 + w.IntN(20))
	default:
		w.runs(60)
	}
}

// runs has the host controller look so many times, with a sync where nothing is under
// way.
func (w *arrivalWalk) runs(looks int) {
	w.t.Helper()
	for range looks {
		if w.srv.System() == installtest.SystemStopping {
			w.awaitShutdown()
		}
		w.awaitBoot()
		res := w.once()
		h := w.host()
		if h.Status.Waiting != nil || w.t.Failed() {
			return
		}
		if v1alpha1.OperationActive(h) {
			w.clock.Add(res.RequeueAfter)
			continue
		}
		w.clock.Add(DefaultSyncInterval)
		w.sync()
	}
}

// check looks at what the last look of the host controller did to the server, and at
// what the host says.
func (w *arrivalWalk) check() {
	w.t.Helper()
	h := w.host()
	op := h.Status.LastOperation
	own := op != nil && v1alpha1.IsOwnMove(op.Action, op.RequestedBy)
	for _, did := range w.asked()[w.before:] {
		what, ran, _ := strings.Cut(did, ": ")
		switch {
		case strings.HasSuffix(what, bySomebody), what == started:
		case op != nil && !own: // somebody asked for it
		case op == nil || !onDisks(ran):
			w.bad("the ISP was asked for %q, and the operation is %+v", did, op)
		case what != pressed:
			w.bad("%q cuts its own system off, and nobody asked for that", did)
		case w.presses > 0: // (once more, as its system started in place of the rescue system)
		case w.never != "":
			w.bad("it is asked to shut down although %s", w.never)
		case w.way.Load() == wayStranger:
			w.bad("it is asked to shut down although another server answers at its address")
		case w.clock.Now().Sub(w.came) > 24*time.Hour:
			w.bad("it is asked to shut down %s after it came", w.clock.Now().Sub(w.came))
		default:
			w.presses++
		}
	}
	if want := v1alpha1.ComputePhase(h); h.Status.Phase != want {
		w.bad("the host is %s, and is to be %s", h.Status.Phase, want)
	}
	if h.Status.Phase == v1alpha1.HostAvailable && !v1alpha1.WaitsInRescue(h) && v1alpha1.RescueRequired(w.accountNow()) {
		w.bad("the host is Available, and its server does not wait in the rescue system: %+v", h.Status.Waiting)
	}
}

// ends has everything be as it was again, but for what is somebody's now, and both
// controllers come to rest. It checks what became of the server.
func (w *arrivalWalk) ends() {
	w.t.Helper()
	w.clears()
	w.way.Store(wayOpen)
	w.ignoreButton(false)
	for _, tc := range arrivalOwners {
		tc.undo(w)
	}
	h := w.rests()
	op, dec := h.Status.LastOperation, w.decision()
	w.note("at the end: arrival %+v, waiting %+v, %s %s: %s", *h.Status.Acquisition, h.Status.Waiting, op.Action, op.State, op.Message)
	if w.t.Failed() {
		return
	}
	system := w.srv.System()
	switch waits := v1alpha1.WaitsInRescue(h); {
	case v1alpha1.CameNew(h) && !waits:
		w.bad("it is new still, and does not wait in the rescue system")
	case w.never != "" && !w.there && (v1alpha1.CameNew(h) || waits):
		w.bad("it waits in the rescue system, or is new, although %s", w.never)
	case w.there && waits && len(w.asked()) > 0:
		w.bad("a server that came in the rescue system saw %q", w.asked())
	case !waits && w.never == "" && w.maybe == "":
		w.bad("nothing happened to it, and it was not moved")
	case !waits && !w.there && system != installtest.SystemRunning && !w.somebodySwitched():
		w.bad("it runs %s", system)
	case waits && system != installtest.SystemRescue:
		w.bad("the host says that it waits, and it runs %s", system)
	}
	if v1alpha1.DecidedByRule(dec) && !v1alpha1.CameNew(h) {
		w.bad("the rule's decision is there, and it is no new one: %+v", dec)
	}
	if own := len(ownMoves(h)); own > 1 {
		w.bad("meshi moved it %d times by itself", own)
	}
}

// somebodySwitched says whether somebody asked meshi to switch the server.
func (w *arrivalWalk) somebodySwitched() bool {
	return w.deleted || slices.ContainsFunc(w.host().Status.History, func(e v1alpha1.HistoryEntry) bool {
		return e.Type == v1alpha1.HistoryOperation && e.By != RequestedBy && (e.Action == v1alpha1.ActionPowerOff || e.Action == v1alpha1.ActionReboot)
	})
}

// waitsOn has the events of the other walks happen to the server that waits, which is a
// new one still, and checks after each of them that it is that only for as long as
// nobody asked for its own system, wrote to its disks, or decided about them, and that
// it is none once it waits again after somebody used its own system, whoever moved it.
func (w *arrivalWalk) waitsOn(seed uint64) {
	w.t.Helper()
	source := func(n uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 10+n)) }
	on := &walk{rescueHost: w.rescueHost, rng: source(0), shut: source(1), isp: source(2), setting: source(3), known: true, own: letsIn, way: w.way, required: true}
	on.meddled = on.isp.IntN(2) == 0
	on.back.rng, on.back.later = source(4), source(5)
	on.back.often = on.back.rng.IntN(2) == 0
	w.between, w.looked = nil, nil
	on.logins = w.watchLogins() // (with a meshi that goes on)
	on.rescueHost.sees()
	on.waits()
	on.looked = on.expectInLine
	on.once()
	on.began = len(w.asked())
	on.events = append(w.events, "it waits, and is a new one")
	syncs, users := source(6), source(7)
	on.started = func() { w.age.Started = w.clock.Now() }
	used := ""
	on.uses = func() string {
		if !v1alpha1.CameNew(w.host()) || users.IntN(3) != 0 {
			return ""
		}
		used = w.used(users.IntN(2) == 0)
		return used
	}
	for range 5 {
		if !on.keeps && v1alpha1.WaitsInRescue(w.host()) && w.srv.System() == installtest.SystemRescue && w.keeping.IntN(6) == 0 {
			on.keeps, on.back.keeping, on.decided = true, source(8), w.keepsData()
			on.away(keptText)
			on.once()
			on.events = append(on.events, "somebody puts data on it there, and decides that it is to be kept")
		}
		if on.step(); on.keeps && !w.t.Failed() {
			on.triesToKeep()
		}
		if w.t.Failed() {
			break
		}
		if syncs.IntN(3) == 0 {
			w.sync()
			on.events = append(on.events, "a sync")
		}
		on.once()
		h := w.host()
		dec := w.decision()
		said := h.Status.Waiting
		switch isNew := v1alpha1.CameNew(h); {
		case v1alpha1.DecidedByRule(dec) && !isNew:
			on.bad(ruleNew, "the rule's decision is there, and it is no new one: %+v", h.Status.Acquisition)
		case isNew && w.srv.Count("install") > 0:
			on.bad(ruleNew, "it is new, and an install wrote to it")
		case isNew && on.inUse && !v1alpha1.ReturnOpen(h, w.clock.Now()) && !v1alpha1.Returns(h):
			on.bad(ruleNew, "it is new, and in use: the host says %+v", said)
		case isNew && dec != nil && !v1alpha1.DecidedByRule(dec):
			on.bad(ruleNew, "it is new, and somebody decided about its disks")
		case isNew && used != "" && v1alpha1.WaitsInRescue(h) && w.srv.System() == installtest.SystemRescue:
			on.bad(ruleNew, "it is new, and waits again after %s: %+v", used, said)
		}
		on.events = append(on.events, fmt.Sprintf("a new one: %t", v1alpha1.CameNew(h)))
	}
	if on.keeps && !w.t.Failed() {
		on.installsKeeping()
	}
	w.events = on.events
}
