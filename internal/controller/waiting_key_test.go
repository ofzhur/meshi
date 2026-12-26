// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of a server that may let an older key of its account in as root: one
// that waited in the rescue system as the account got another key, or that an
// operation left there.

// keyRead has the account's status say which key it has, as its sync does.
func (d *rescueHost) keyRead() {
	d.t.Helper()
	ctx := context.Background()
	acct, err := d.s.getAccount(d.key.Namespace, "rescue")
	if err != nil {
		d.t.Fatal(err)
	}
	acct.Status.SSH = &v1alpha1.AccountSSH{FingerprintSHA256: d.pub.SHA256}
	if err := d.s.c.Status().Update(ctx, acct); err != nil {
		d.t.Fatal(err)
	}
	d.s.waitCached(d.t, acct)
}

// newKey gives the account another key, which the server's own system takes too.
func (d *rescueHost) newKey() {
	d.t.Helper()
	d.setKey(d.key.Namespace, false)
	d.letIn()
	d.keyRead()
}

// noKey takes the account's key away, and has no other.
func (d *rescueHost) noKey() {
	d.t.Helper()
	d.s.changeAccount(d.t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil })
	d.pub.SHA256 = ""
}

// commandsRun counts the commands that somebody runs on the server: each login
// that asks it anything.
func (d *rescueHost) commandsRun() *atomic.Int32 {
	d.t.Helper()
	var n atomic.Int32
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			n.Add(1)
			if exec == nil {
				return 0, false
			}
			return exec(c)
		}
	})
	return &n
}

// openToOldKey says whether the account warns that the server may let another key
// in than its own, or any where it has none.
func (d *rescueHost) openToOldKey() bool {
	d.t.Helper()
	return v1alpha1.OpenToOldKey(d.host(), d.pub.SHA256)
}

// TestOldKeyLeaves: a server that waited lets the key in that the account had
// before, until it restarts, however that comes about. The loop goes on looking at
// it, so that the account does not warn of it for longer than that. It reads host
// keys and logs in nowhere: the server's own system may run by then.
func TestOldKeyLeaves(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name      string
		meanwhile func(*rescueHost)
		// message is what the host says afterwards of a server that left; "" for
		// one that may be there still.
		message string
		// early: one look, right after it, says nothing yet.
		early bool
		// none: the account has no key afterwards, instead of another one.
		none bool
	}{
		{name: "it still runs that rescue system", meanwhile: func(*rescueHost) {}},
		{name: "nothing answers", meanwhile: func(d *rescueHost) { d.silence().Store(true) }},
		{name: "somebody restarts it at its provider", meanwhile: (*rescueHost).restarts, message: ownRunsText},
		{name: "somebody restarts it at its provider, and nobody knows its own host key", meanwhile: func(d *rescueHost) {
			d.setStatus(forgetsOwn)
			d.restarts()
		}, message: strangerText},
		{name: "somebody reboots it", meanwhile: func(d *rescueHost) {
			d.ask(v1alpha1.ActionReboot, nil)
			d.run("")
			d.expectServer(installtest.SystemRunning)
		}, message: ownRunsText},
		{name: "somebody reboots it, and nobody knows its own host key", meanwhile: func(d *rescueHost) {
			d.setStatus(forgetsOwn)
			d.ask(v1alpha1.ActionReboot, nil)
			d.run("")
			d.expectServer(installtest.SystemRunning)
		}, message: strangerText, early: true},
		{name: "somebody reboots it, and its own system is behind a firewall", meanwhile: func(d *rescueHost) {
			d.ask(v1alpha1.ActionReboot, nil)
			d.run("")
			d.expectServer(installtest.SystemRunning)
			d.behindFirewall()
		}, message: "admin asked to reboot it, and nothing answers in the rescue system any more", early: true},
		{name: "a reboot that does nothing", meanwhile: func(d *rescueHost) {
			d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
			d.ask(v1alpha1.ActionReboot, nil)
			d.run("")
		}},
		{name: "the account has no key any more, and it still runs that rescue system", meanwhile: func(*rescueHost) {}, none: true},
		{name: "the account has no key any more, and somebody restarts it at its provider", meanwhile: (*rescueHost).restarts, message: ownRunsText, none: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.keyRead()
			d.waiting()
			if d.openToOldKey() {
				t.Fatal("the server lets the account's own key in")
			}
			says := otherKeyText
			if tc.none {
				d.noKey()
				says = "meshi cannot log in to that rescue system any more: the account has no SSH key"
			} else {
				d.newKey()
			}
			knows := d.loop()
			for range 2 * waitingEvery / waitingAgain {
				knows.due(t)
				d.clock.Add(waitingAgain)
			}
			if w := d.host().Status.Waiting; w.Message != says || !d.openToOldKey() {
				t.Fatalf("the host says %+v", w)
			}
			tc.meanwhile(d)
			asked, before := d.commandsRun(), d.host()
			effects, requests := d.srv.Effects(), d.requests
			l := d.loop()
			l.due(t)
			if h := d.host(); tc.early && h.ResourceVersion != before.ResourceVersion {
				t.Errorf("the host says at once %+v", h.Status.Waiting)
			}
			for range 2 * waitingEvery / waitingAgain {
				d.clock.Add(waitingAgain)
				l.due(t)
			}
			h := d.host()
			switch w := h.Status.Waiting; {
			case tc.message == "":
				if h.ResourceVersion != before.ResourceVersion || !d.openToOldKey() {
					t.Errorf("the host says %+v, before %+v", w, before.Status.Waiting)
				}
			case w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Message != tc.message || d.openToOldKey():
				t.Errorf("the host says %+v, want %q", w, tc.message)
			}
			if n := asked.Load(); n != 0 {
				t.Errorf("%d commands ran on a server that nobody asked about", n)
			}
			if got := d.srv.Effects(); len(got) != len(effects) || d.requests != requests {
				t.Errorf("the server saw %q, before %q; %d requests to the ISP, before %d", got, effects, d.requests, requests)
			}
			// one that left is not looked at any more
			dials := d.counted(nil)
			d.loop().due(t)
			if n := dials.Load(); (n == 0) != (tc.message != "") {
				t.Errorf("%d connections of a loop that begins now", n)
			}
		})
	}
}

// TestKeyComesBack: the account of servers that wait has another key for a while,
// or none, and then the one again that the rescue system there lets in. Nothing
// is missing then, so the host is ready again, and Available where its account
// asks for that, without anybody who looks. Until then the loop reads the host key
// each ten minutes, and it logs in only where the key of that rescue system
// answers. What an operation says of the server stays.
func TestKeyComesBack(t *testing.T) {
	s := needSuite(t)
	noKeyInSecret := func(d *rescueHost) {
		d.s.updateSecret(d.t, d.key.Namespace, "rescue-ssh", map[string]string{v1alpha1.SSHPrivateKey: ""})
	}
	for _, tc := range []struct {
		name string
		// away takes the account's key away, and says is what the host says then.
		away func(*rescueHost)
		says string
		// then happens before the key is back; now is what the host says after it,
		// where the loop is to look before that; "" else.
		then func(*rescueHost)
		now  string
		// message and runs are what the host says once the key is back; "" for
		// what it said before.
		message string
		runs    v1alpha1.WaitingRuns
		ready   bool
		// refuses: the rescue system does not let that key in.
		refuses bool
	}{
		{name: "another key", away: (*rescueHost).newKey, says: otherKeyText, message: readyFoundText, ready: true},
		{name: "no key in the Secret", away: noKeyInSecret, says: noKeyText + "secret rescue-ssh has no ssh-privatekey", message: readyFoundText, ready: true},
		{name: "no key at all", away: (*rescueHost).noKey, says: noKeyText + "the account has no SSH key", message: readyFoundText, ready: true},
		{name: "no key in the Secret, and then another one", away: noKeyInSecret, says: noKeyText + "secret rescue-ssh has no ssh-privatekey",
			then: (*rescueHost).newKey, now: otherKeyText, message: readyFoundText, ready: true},
		{name: "and the server restarted, and nobody knows its own host key", away: (*rescueHost).newKey, says: otherKeyText,
			then: func(d *rescueHost) { d.setStatus(forgetsOwn); d.restarts() }, message: strangerText},
		{name: "and the rescue system refuses it", away: (*rescueHost).newKey, says: otherKeyText, refuses: true, message: refusedText, runs: v1alpha1.WaitingRunsRescue},
		{name: "and somebody asked for a restart that did nothing", away: (*rescueHost).newKey, says: otherKeyText, then: func(d *rescueHost) {
			d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
			d.ask(v1alpha1.ActionReboot, nil)
			d.run("")
		}},
		{name: "of a server that a failed move left there", away: func(d *rescueHost) {
			d.failsToMove(v1alpha1.ThenWait)
			d.newKey()
			d.check(v1alpha1.ActionInspect)
		}, says: otherKeyText, message: leftThereText, runs: v1alpha1.WaitingRunsRescue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			var inspection *v1alpha1.InspectionSpec
			d.s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) {
				a.Spec.Acquisition, inspection = requires(true), a.Spec.Inspection.DeepCopy()
			})
			d.keyRead()
			d.waiting()
			d.once()
			if h := d.host(); h.Status.Phase != v1alpha1.HostAvailable {
				t.Fatalf("%s, and its server waits: %+v", h.Status.Phase, h.Status.Conditions)
			}
			private, pub := d.private, d.pub
			dials := d.counted(nil)
			tc.away(d)
			l := d.loop()
			// a turn, and the tries that a look without a key needs
			const turn = int(waitingEvery/waitingAgain) + waitingTries
			minutes := func(n int) {
				t.Helper()
				for range n {
					d.clock.Add(waitingAgain)
					l.due(t)
				}
			}
			expect := func(says string) *v1alpha1.MeshiHost {
				t.Helper()
				h := d.host()
				if w := h.Status.Waiting; h.Status.Phase != v1alpha1.HostPending || w.State != v1alpha1.WaitingNotThere || w.Message != says {
					t.Fatalf("%s, and says %+v, want %q", h.Status.Phase, w, says)
				}
				return h
			}
			minutes(turn)
			before, was := expect(tc.says), dials.Load()
			minutes(2 * int(waitingEvery/waitingAgain))
			if h := expect(tc.says); h.ResourceVersion != before.ResourceVersion || dials.Load() != was+2 {
				t.Errorf("%d connections in 20 minutes, and the host says %+v", dials.Load()-was, h.Status.Waiting)
			}
			if tc.then != nil {
				tc.then(d)
			}
			if tc.now != "" {
				minutes(turn)
				expect(tc.now)
			}
			before = d.host()
			asked, effects, requests := d.commandsRun(), len(d.srv.Effects()), d.requests
			if tc.refuses {
				d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.Key = d.pub.SHA256 })
			} else {
				d.private, d.pub = private, pub
				d.s.updateSecret(t, d.key.Namespace, "rescue-ssh", map[string]string{v1alpha1.SSHPrivateKey: private})
				d.s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = inspection })
				d.keyRead()
			}
			minutes(turn)
			h := d.host()
			w := h.Status.Waiting
			switch {
			case tc.message == "":
				if h.ResourceVersion != before.ResourceVersion {
					t.Errorf("the host says %+v, before %+v", w, before.Status.Waiting)
				}
			case tc.ready:
				if h.Status.Phase != v1alpha1.HostAvailable || w.State != v1alpha1.WaitingReady || w.Runs != "" || w.Message != tc.message {
					t.Errorf("%s, and says %+v", h.Status.Phase, w)
				}
				d.expectTruth(h)
				if hist := waitingHistory(h); hist[len(hist)-1] != v1alpha1.HistoryInRescue+": "+tc.message {
					t.Errorf("history %q", hist)
				}
			default:
				if h.Status.Phase != v1alpha1.HostPending || w.State != v1alpha1.WaitingNotThere || w.Runs != tc.runs || w.Message != tc.message {
					t.Errorf("%s, and says %+v, want %q", h.Status.Phase, w, tc.message)
				}
			}
			if n := asked.Load(); n != 0 || len(d.srv.Effects()) != effects || d.requests != requests {
				t.Errorf("%d commands ran on the server, which saw %q; %d requests to the ISP, before %d", n, d.srv.Effects(), d.requests, requests)
			}
			// one that nothing but the key was missing for is looked at on and on
			was = dials.Load()
			if minutes(2 * int(waitingEvery/waitingAgain)); (dials.Load() != was) != tc.ready {
				t.Errorf("%d connections in the 20 minutes after that", dials.Load()-was)
			}
		})
	}
}

// TestUIKnowsLacksKey: the host's page says of a server that only the account's key
// is missing for that meshi goes on looking. It knows one by the same words
// (lacksKey in ui/src/lib/waiting.ts).
func TestUIKnowsLacksKey(t *testing.T) {
	b, err := os.ReadFile("../../ui/src/lib/waiting.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{otherKeyText, noKeyText} {
		begins, _, _ := strings.Cut(text, ": ")
		if want := "rescue.message.startsWith('" + begins + ": ')"; !strings.Contains(string(b), want) {
			t.Errorf("ui/src/lib/waiting.ts does not have %s", want)
		}
	}
}

// refusesResets has the ISP refuse every request to restart the server from now
// on.
func (d *rescueHost) refusesResets() {
	if d.typ == cloudType {
		d.cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/re*", Status: http.StatusLocked, Code: "locked"})
		return
	}
	d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusConflict, Code: "RESET_FAILED"})
}

// TestFirstWayLeftOpen: an operation resets a server into the rescue system that
// never waited there, fails, and the ISP refuses each reset back. The server is
// still in that rescue system, so its host says so, and that it lets in the key
// that the account had then: nobody else tells the person who changes that key.
func TestFirstWayLeftOpen(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for name, tc := range map[string]struct {
			begin func(*rescueHost)
			step  string
			says  string
		}{
			"a move to wait":  {func(d *rescueHost) { d.move(v1alpha1.ThenWait) }, v1alpha1.StepCollect, "a restart into the rescue system that admin asked for "},
			"a move and back": {func(d *rescueHost) { d.move(v1alpha1.ThenBack) }, v1alpha1.StepCollect, "a restart into the rescue system that admin asked for "},
			"an install":      {func(d *rescueHost) { d.installAgain() }, v1alpha1.StepLoadImage, "an install that admin asked for "},
		} {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d := s.installHost(t, rescueSetup{typ: typ})
				d.keyRead()
				tc.begin(d)
				d.run(tc.step)
				d.refusesResets()
				d.removeRequest()
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || !inMemory(d.srv.System()) {
					t.Fatalf("ended %s: %s; the server runs %s", op.State, op.Message, d.srv.System())
				}
				if w == nil || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsLeaving || !strings.HasPrefix(w.Message, tc.says+"was cancelled, and ") ||
					w.By != "admin" || w.OperationID != op.ID || w.Address != d.address || w.HostKey == "" || w.Key != d.pub.SHA256 || w.ReadyAt != nil {
					t.Fatalf("the host says %+v", w)
				}
				if state, why := v1alpha1.RescueState(h); state != v1alpha1.InRescueNotThere || why != w.Message {
					t.Errorf("%s: %s", state, why)
				}
				if hist := waitingHistory(h); hist != nil {
					t.Errorf("history %q", hist)
				}
				for _, e := range append(d.seen, drain(d.events)...) {
					if strings.Contains(e, " "+EventLeftRescue+" ") || strings.Contains(e, " "+EventInRescue+" ") {
						t.Errorf("event %q", e)
					}
				}
				if d.openToOldKey() {
					t.Error("it counts as open to an old key, and lets the account's own in")
				}
				if n := d.loop().due(t); n != 0 {
					t.Errorf("the loop looked at it %d times", n)
				}
				d.newKey()
				if !d.openToOldKey() {
					t.Error("the account does not say that the server lets its old key in")
				}
				if typ == cloudType {
					// a system that nobody knows may be another rescue system: only
					// a login tells, and nobody asked for one
					d.setStatus(forgetsOwn)
					d.restarts()
					was, asked := d.host(), d.commandsRun()
					d.clock.Add(time.Hour)
					if n := d.loop().due(t); n != 1 || asked.Load() != 0 || d.host().ResourceVersion != was.ResourceVersion || !d.openToOldKey() {
						t.Errorf("the loop looked at it %d times and ran %d commands, and the host says %+v", n, asked.Load(), d.host().Status.Waiting)
					}
					return
				}
				d.restarts()
				if n := d.loop().due(t); n != 1 || d.openToOldKey() {
					t.Errorf("the loop looked at it %d times, and the host says %+v", n, d.host().Status.Waiting)
				}
			})
		}
	}
}

// TestFirstWayLeftUnseen: so, and nothing answered in the rescue system, so that
// nobody knows its host key, and the ISP takes nothing any more. Only a look that somebody asks for tells what the
// server runs.
func TestFirstWayLeftUnseen(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		meanwhile func(*rescueHost)
		message   string
		runs      v1alpha1.WaitingRuns
	}{
		"it is in the rescue system":     {func(d *rescueHost) { d.srv.Cut(0) }, leftThereText, v1alpha1.WaitingRunsRescue},
		"its own system runs":            {func(d *rescueHost) { d.srv.Cut(0); d.restarts() }, ownRunsText, ""},
		"it runs a system on its disks":  {func(d *rescueHost) { d.srv.Cut(0); d.setStatus(forgetsOwn); d.restarts(); d.letIn() }, strangerText, ""},
		"it still does not answer meshi": {func(*rescueHost) {}, "", v1alpha1.WaitingRunsLeaving},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			d.readable()
			d.goesSilent()
			d.move(v1alpha1.ThenWait)
			d.until("the start", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("power-on") == 1 })
			d.cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/*", Status: http.StatusLocked, Code: "locked"})
			h := d.run("")
			d.stopped, d.stopEffect, d.atEffect = false, "", nil
			before := h.Status.Waiting
			if before == nil || before.Runs != v1alpha1.WaitingRunsLeaving || before.HostKey != "" || before.Address != d.address || before.Key != d.pub.SHA256 {
				t.Fatalf("ended %s; the host says %+v", h.Status.LastOperation.Message, before)
			}
			d.clock.Add(10 * time.Minute)
			tc.meanwhile(d)
			d.ask(v1alpha1.ActionInspect, nil)
			w := d.run("").Status.Waiting
			if w.State != v1alpha1.WaitingNotThere || w.Runs != tc.runs || w.Message != nonEmpty(tc.message, before.Message) || (w.HostKey != "") != (tc.runs == v1alpha1.WaitingRunsRescue) {
				t.Errorf("the host says %+v, want %q", w, tc.message)
			}
		})
	}
}
