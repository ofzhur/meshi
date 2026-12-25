// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// The tests of an install that is to start in the rescue system that the server
// waits in, and what it does where the server is not there any more, or does not
// let meshi in. waiting_install_test.go has those of one that finds it there.

// follow has the operation go on to its end, and returns the progress lines that
// it showed, by step. at is called after each look at the host.
func (d *rescueHost) follow(at func(*v1alpha1.MeshiHost)) (*v1alpha1.MeshiHost, map[string][]string) {
	d.t.Helper()
	lines := map[string][]string{}
	h := d.until("", func(h *v1alpha1.MeshiHost) bool {
		op := h.Status.LastOperation
		if said := lines[op.Step]; op.Progress != "" && (len(said) == 0 || said[len(said)-1] != op.Progress) {
			lines[op.Step] = append(said, op.Progress)
		}
		if at != nil {
			at(h)
		}
		return false
	})
	return h, lines
}

// expectNewSystem checks that the install went through, and what the server saw
// for it.
func (d *rescueHost) expectNewSystem(h *v1alpha1.MeshiHost, before []string, want ...string) {
	d.t.Helper()
	op, w := h.Status.LastOperation, h.Status.Waiting
	if op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingNotThere || w.Message != "admin installed "+installProfile+" on it" {
		d.t.Fatalf("ended %s at %s: %s; the host says %+v", op.State, op.Step, op.Message, w)
	}
	if got := d.srv.Effects()[len(before):]; !slices.Equal(got, want) {
		d.t.Errorf("the server saw %q, want %q", got, want)
	}
	d.expectServer(installtest.SystemInstalled)
	d.expectTruth(h)
}

// What the server sees of an install that starts in the rescue system that it
// waits in, and of one that restarts it.
var (
	fromThere = []string{"entry", "install", "reboot"}
	afresh    = append([]string{"arm", "reset"}, fromThere...)
)

// TestInstallNotThere: the server does not wait there any more, or does not let
// meshi in, for a reason that meshi knows. The install goes the way of any other
// server then, as somebody asked for it, and the progress says why from the check
// to the restart.
func TestInstallNotThere(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name  string
		setup rescueSetup
		// meanwhile is what happened since the server waits.
		meanwhile func(*rescueHost)
		// answers is called as the rescue system is armed.
		answers func(*rescueHost)
		why     string
		// looks is how long the check looks before that.
		looks time.Duration
	}{
		{
			name: "its own system runs", meanwhile: (*rescueHost).restarts,
			why: "the server is not in the rescue system any more (it restarted: its own system runs again)",
		},
		{
			name: "its own system runs at another port", setup: rescueSetup{login: true}, meanwhile: (*rescueHost).restarts,
			why: "the server is not in the rescue system any more (it restarted: its own system runs again)",
		},
		{
			name: "nothing answers there", meanwhile: func(d *rescueHost) { d.srv.Cut(24 * time.Hour) }, answers: func(d *rescueHost) { d.srv.Cut(0) },
			why: "nothing has answered for 2 minutes in the rescue system that the server waited in", looks: thereSilent,
		},
		{
			name: "nothing answered there for some time", meanwhile: func(d *rescueHost) {
				d.srv.Cut(24 * time.Hour)
				l := d.loop()
				for range waitingTries {
					l.due(d.t)
					d.clock.Add(waitingAgain)
				}
				if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNoAnswer {
					d.t.Fatalf("the host says %+v", w)
				}
			}, answers: func(d *rescueHost) { d.srv.Cut(0) },
			why: "nothing has answered for 2 minutes in the rescue system that the server waited in", looks: thereSilent,
		},
		{
			name: "the account has another key", meanwhile: func(d *rescueHost) { d.setKey(d.key.Namespace, false) },
			why: "the server does not wait ready any more (" + otherKeyText + ")",
		},
		{
			name: "nobody made it ready", meanwhile: func(d *rescueHost) { d.failsToMove(v1alpha1.ThenWait) },
			why: "nobody made the rescue system ready that the server is in, and it may take passwords",
		},
		{
			name: "somebody asked for a restart just now", meanwhile: func(d *rescueHost) {
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
				d.ask(v1alpha1.ActionReboot, nil)
				d.run("")
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
				d.clock.Add(time.Minute)
			},
			why: "somebody asked for a restart of the server a moment ago",
		},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				setup := tc.setup
				setup.typ = typ
				d, decision := s.waitingInstallSetup(t, setup, eraseWish, nil)
				tc.meanwhile(d)
				before, asked := d.srv.Effects(), len(d.changes())
				if tc.answers != nil {
					d.stopped, d.stopEffect, d.atEffect = false, fmt.Sprintf("arm %d", d.srv.Count("arm")+1), func() { tc.answers(d) }
				}
				start := d.clock.Now()
				d.install(decision)
				checked := time.Duration(-1)
				h, lines := d.follow(func(h *v1alpha1.MeshiHost) {
					switch step := h.Status.LastOperation.Step; {
					case step == v1alpha1.StepCheck && len(d.changes()) != asked:
						t.Errorf("in the check the ISP was asked %q", d.changes())
					case step == v1alpha1.StepLook && checked < 0:
						checked = d.clock.Now().Sub(start)
					}
				})
				d.expectNewSystem(h, before, afresh...)
				if checked < tc.looks || checked > tc.looks+time.Minute {
					t.Errorf("the look began after %s, want %s", checked, tc.looks)
				}
				for _, step := range []string{v1alpha1.StepLook, v1alpha1.StepEnterProviderRescue} {
					if len(lines[step]) == 0 || slices.ContainsFunc(lines[step], func(l string) bool {
						return !strings.HasPrefix(l, tc.why+": meshi restarts it into a fresh one; ")
					}) {
						t.Errorf("%s says %q", step, lines[step])
					}
				}
				for _, step := range []string{v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks, v1alpha1.StepRunInstaller} {
					if slices.ContainsFunc(lines[step], func(l string) bool { return strings.Contains(l, "a fresh one") }) {
						t.Errorf("%s says %q", step, lines[step])
					}
				}
			})
		}
	}
}

// TestInstallAnswersAgain: nothing answers in the rescue system for less than 2
// minutes, connections are refused there, or meshi has no network for a while. The
// install waits for that, says so, and goes on in the rescue system that the server
// waits in.
func TestInstallAnswersAgain(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		errno syscall.Errno
		says  string
	}{
		"nothing answers": {syscall.EHOSTUNREACH, "nothing answers in the rescue system that the server waits in; meshi looks again for 2 minutes"},
		"a system starts": {
			syscall.ECONNREFUSED, "the rescue system does not answer, and a system runs there that takes no SSH connection; meshi looks again for 2 minutes",
		},
		"meshi is offline": {syscall.ENETUNREACH, "meshi could not look at the server in the rescue system ("},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
			before, until := d.srv.Effects(), d.clock.Now().Add(100*time.Second)
			d.counted(func() error {
				if d.clock.Now().Before(until) {
					return tc.errno
				}
				return nil
			})
			d.install(decision)
			h, lines := d.follow(nil)
			d.expectNewSystem(h, before, fromThere...)
			if got := d.changes(); len(got) != 0 {
				t.Errorf("the ISP was asked %q", got)
			}
			if !slices.ContainsFunc(lines[v1alpha1.StepCheck], func(l string) bool { return strings.HasPrefix(l, tc.says) }) {
				t.Errorf("the check says %q", lines[v1alpha1.StepCheck])
			}
		})
	}
}

// TestInstallCannotLook: meshi itself has no network for longer. That says
// nothing of the server: the install ends, nothing is restarted, and the server
// waits on.
func TestInstallCannotLook(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	was, before := d.host().Status.Waiting, d.srv.Effects()
	d.counted(func() error { return syscall.ENETUNREACH })
	d.install(decision)
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "check of install failed: meshi could not look at the server in the rescue system that it waits in: ") ||
		!strings.Contains(op.Message, "; the server was not restarted") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	d.dial = d.srv.Dial
	d.expectWaitsOn(h, was)
	d.expectNotHeld(h)
	d.quiet(before)
}

// TestInstallOnWaitingStranger: a system answers at the address of a server that waits in
// the rescue system, and nobody knows it: it shows another host key than the
// server's own. Somebody may use it. The install ends and restarts nothing, also
// where meshi stops in between, and the host says what runs there. Somebody who
// asks again knows, and the install goes the way of any other server then.
func TestInstallOnWaitingStranger(t *testing.T) {
	s := needSuite(t)
	run := func(t *testing.T, typ v1alpha1.ProviderType, stop int) (*rescueHost, []string) {
		t.Helper()
		d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
		d.rebuild()
		before := d.srv.Effects()
		d.stopWrite = stop
		d.install(decision)
		h := d.run("")
		op, w := h.Status.LastOperation, h.Status.Waiting
		if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message,
			"Nothing was written and node-1 was not restarted. It is not in the rescue system any more: "+strangerText+". Look at it, then install again") {
			t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
		}
		if w.State != v1alpha1.WaitingNotThere || w.Message != strangerText || w.Runs != "" {
			t.Errorf("the host says %+v", w)
		}
		d.quiet(before)
		d.expectNotHeld(h)
		d.expectServer(installtest.SystemRunning)
		return d, before
	}
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, before := run(t, typ, 0)
			d.clock.Add(time.Minute)
			for n := 1; n <= d.writes; n++ {
				t.Run(fmt.Sprintf("meshi stops after write %d", n), func(t *testing.T) {
					t.Parallel()
					if d, _ := run(t, typ, n); !d.stopped {
						t.Error("meshi did not stop")
					}
				})
			}
			d.srv.Configure(func(o *installtest.Options) { o.ImageVersion, o.RunTime = DefaultRescueVersion, 50*time.Millisecond })
			d.installAgain()
			d.expectNewSystem(d.run(""), before, afresh...)
		})
	}
}

// TestInstallLeavesTheRescueSystem: the server is there in the check, and
// restarts into its own system before the look, or before ump's rescue system is
// loaded. The check decides again: the install arms the rescue system and resets
// the server, and says why. Nothing is loaded into the server's own system.
func TestInstallLeavesTheRescueSystem(t *testing.T) {
	s := needSuite(t)
	for _, step := range []string{v1alpha1.StepLook, v1alpha1.StepLoadImage} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", before "+step, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				d.install(decision)
				d.run(step)
				// (somebody restarts it: no record of meshi's says so before)
				d.srv.Record(install.Checkpoint{Step: install.StepDone})
				d.restarts()
				before := d.srv.Effects()
				h, lines := d.follow(nil)
				d.expectNewSystem(h, before, afresh...)
				if n := len(d.srv.Entries()); n != 1 {
					t.Errorf("%d times ump's entry script ran", n)
				}
				if got := lines[v1alpha1.StepCheck]; !slices.Contains(got, "the rescue system that the server waits in did not let meshi in; meshi checks where it is") {
					t.Errorf("the check says %q", got)
				}
				if got := lines[v1alpha1.StepEnterProviderRescue]; len(got) == 0 || !strings.HasPrefix(got[0], "the server is not in the rescue system any more ("+ownRunsText+"): ") {
					t.Errorf("the restart says %q", got)
				}
			})
		}
	}
}

// TestInstallComesAndGoes: the rescue system answers in each check and in no look
// after it. The install does not go round for ever, nor does it restart a server
// that is there: it ends, and the server waits on.
func TestInstallComesAndGoes(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	was, before, silent := d.host().Status.Waiting, d.srv.Effects(), d.silence()
	d.install(decision)
	h, lines := d.follow(func(h *v1alpha1.MeshiHost) { silent.Store(h.Status.LastOperation.Step == v1alpha1.StepLook) })
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the rescue system that the server waits in answers one time and not the next (") ||
		!strings.Contains(op.Message, "; nothing was written") {
		t.Errorf("ended %s: %s (%q)", op.State, op.Message, lines)
	}
	d.expectWaitsOn(h, was)
	d.expectNotHeld(h)
	d.quiet(before)
}

// TestInstallJumpLost: the connection ends while ump's entry script runs, and
// nothing jumped. The rescue system that the server waits in still answers:
// the install loads ump's again from there, and where that never works it ends,
// and the server waits on. Nothing resets it: what answers might have been on
// its way.
func TestInstallJumpLost(t *testing.T) {
	s := needSuite(t)
	for name, works := range map[string]bool{"once": true, "each time": false} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				was, before := d.host().Status.Waiting, d.srv.Effects()
				entryEnds(installtest.LoseConnection)(d)
				d.install(decision)
				h, _ := d.follow(func(h *v1alpha1.MeshiHost) {
					if works && len(d.srv.Entries()) > 0 {
						entryEnds(installtest.Succeed)(d)
					}
				})
				if works {
					d.expectNewSystem(h, before, fromThere...)
					if got := d.changes(); len(got) != 0 {
						t.Errorf("the ISP was asked %q", got)
					}
					return
				}
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "; the server still waits in the rescue system") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if w.HostKey != was.HostKey || len(d.srv.Entries()) < 2 {
					t.Errorf("the host says %+v, before %+v; ump's entry script ran %d times", w, was, len(d.srv.Entries()))
				}
				d.expectWaitsOn(h, was)
				d.expectNotHeld(h)
				d.quiet(before)
			})
		}
	}
}

// TestInstallSilentAfterJump: the server jumps, and nothing answers from then on.
// The install does not reset it: it may run ump's rescue system. It ends, asks the
// ISP once whether the server is on, and the host says that nothing answers there.
// A decision whose own 30 days are over holds on, as nothing says that the server
// runs another system: until 30 days after meshi saw it ready last.
func TestInstallSilentAfterJump(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	decision = d.waitsLong()
	was, before := d.host().Status.Waiting, d.srv.Effects()
	d.stopEffect, d.atEffect = "entry 1", func() { d.srv.Cut(24 * time.Hour) }
	d.install(decision)
	h := d.run("")
	op, w := h.Status.LastOperation, h.Status.Waiting
	if op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsUnknown ||
		w.Message != "an install that admin asked for failed, and nothing answers there: look at it at its provider, and check again" {
		t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
	}
	if end := hostdisks.Ends(h, decision, d.clock.Now()); w.ReadyAt == nil || w.ReadyAt.Before(was.ReadyAt) || end == nil || !end.Time.Equal(w.ReadyAt.Add(v1alpha1.DecisionLife)) {
		t.Errorf("the decision ends %v; the host says %+v, before %+v", end, w, was)
	}
	d.once()
	expectFree(t, d.host(), metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided)
	d.srv.Cut(0)
	d.expectTruth(h)
	d.expectNotHeld(h)
	if got := d.changes(); len(got) != 0 || d.requests != 1 {
		t.Errorf("the ISP was asked %q", d.calls)
	}
	d.expectEffects(append(before, "entry")...)
}

// TestInstallLeftInImage: an install ended in ump's rescue system with nothing
// written. What a person can do with the server then works: make it wait again,
// start it from its disks, look at it, and install again.
func TestInstallLeftInImage(t *testing.T) {
	s := needSuite(t)
	for name, next := range map[string]func(d *rescueHost, before []string){
		"make it wait again": func(d *rescueHost, before []string) {
			d.move(v1alpha1.ThenWait)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Status.Waiting.State != v1alpha1.WaitingReady {
				d.t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, h.Status.Waiting)
			}
			d.expectEffects(append(before, "arm", "reset")...)
			d.expectTruth(h)
		},
		"start it from its disks": func(d *rescueHost, before []string) {
			d.move(v1alpha1.ThenBack)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Status.Waiting.Runs != "" {
				d.t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, h.Status.Waiting)
			}
			d.expectServer(installtest.SystemRunning)
			d.expectTruth(h)
		},
		"check again": func(d *rescueHost, before []string) {
			was := d.host().Status.Waiting
			d.srv.Configure(func(o *installtest.Options) { o.ImageVersion = DefaultRescueVersion })
			d.readable()
			h := d.check(v1alpha1.ActionInspect)
			if w := h.Status.Waiting; !reflect.DeepEqual(w, was) {
				d.t.Errorf("the host says %+v, before %+v", w, was)
			}
			d.expectEffects(before...)
			d.expectTruth(h)
		},
		"install again": func(d *rescueHost, before []string) {
			d.installAgain()
			d.expectNewSystem(d.run(""), before, afresh...)
		},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				d.install(decision)
				d.run(v1alpha1.StepCheckDisks)
				d.removeRequest()
				h := d.run("")
				if w := h.Status.Waiting; w.Message != "an install that admin asked for was cancelled, and "+leftInImage || w.Runs != v1alpha1.WaitingRunsRescue {
					t.Fatalf("the host says %+v", w)
				}
				if problem := v1alpha1.WaitingKeepProblem(h, false); problem == "" {
					t.Error("an install that keeps the data is not refused")
				}
				d.clock.Add(time.Minute)
				next(d, d.srv.Effects())
			})
		}
	}
}

// TestInstallOnWaitingHeld: a host that somebody holds, or that an install before
// left held, is held as it was once an install on it ends before the jump, or in
// ump's rescue system.
func TestInstallOnWaitingHeld(t *testing.T) {
	s := needSuite(t)
	for _, at := range []string{v1alpha1.StepLook, v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks} {
		t.Run("cancelled before "+at, func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
			d.install(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			d.clock.Add(time.Minute)
			d.move(v1alpha1.ThenWait)
			h := d.run("")
			hold := h.Spec.Hold
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || hold == nil || !v1alpha1.WaitsInRescue(h) {
				t.Fatalf("ended %s: %s; the hold is %+v", op.State, op.Message, hold)
			}
			d.clock.Add(time.Minute)
			d.installAgain()
			if h = d.run(at); at != v1alpha1.StepLook && (h.Spec.Hold == nil || h.Spec.Hold.OperationID == hold.OperationID) {
				t.Errorf("meanwhile the hold is %+v", h.Spec.Hold)
			}
			d.removeRequest()
			h = d.run("")
			if got := h.Spec.Hold; !reflect.DeepEqual(got, hold) {
				t.Errorf("the hold is %+v, before %+v", got, hold)
			}
			d.expectTruth(h)
		})
	}
}

// TestInstallOnWaitingPasswords: the rescue system that the install starts in
// takes no password, as it was made ready, and the install turns that on nowhere:
// it arms no other one, which would.
func TestInstallOnWaitingPasswords(t *testing.T) {
	s := needSuite(t)
	d, _ := s.waitingInstallHost(t, cloudType, eraseWish, nil)
	// (the gate has one host key, which no system showed before it)
	d.restarts()
	g := d.passwords()
	d.stay = func(*installtest.Command) (int, bool) { g.set(true); return 0, true }
	d.move(v1alpha1.ThenWait)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	given, before := len(d.cloud.RescuePasswords()), d.srv.Effects()
	d.clock.Add(time.Minute)
	d.installAgain()
	for _, step := range []string{v1alpha1.StepLook, v1alpha1.StepLoadImage} {
		d.run(step)
		if err := d.tryPassword(); err == nil {
			t.Errorf("before %s the rescue system lets root in with the provider's password", step)
		}
	}
	g.mu.Lock()
	tried := g.tried
	g.mu.Unlock()
	d.expectNewSystem(d.run(""), before, fromThere...)
	if n := len(d.cloud.RescuePasswords()); n != given {
		t.Errorf("the provider gave out %d passwords, before %d", n, given)
	}
	if g.tried != tried || !g.closed {
		t.Errorf("meshi tried %d passwords; closed: %t", g.tried-tried, g.closed)
	}
	d.expectNoSecrets()
}

// TestInstallOnWaitingProfiles: every kind of system goes on from the rescue
// system that the server waits in, whether its profile is a published one or
// one's own.
func TestInstallOnWaitingProfiles(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct{ profile, yaml string }{
		"Ubuntu":               {profile: installProfile},
		"Arch Linux":           {profile: "archlinux"},
		"NixOS":                {yaml: "os: nixos-25.11\ntimezone: UTC\ndisks: lvm-linear\nusers: [ump]\n"},
		"one's own, of Ubuntu": {yaml: ownProfileYAML},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
			before := d.srv.Effects()
			params := map[string]string{v1alpha1.ParamProfile: tc.profile, v1alpha1.ParamHostname: "web-01", v1alpha1.ParamDecision: decision.Hash}
			if tc.yaml != "" {
				d.ownProfile(tc.yaml)
				params[v1alpha1.ParamProfile], params[v1alpha1.ParamProfileSource] = "web", v1alpha1.ProfileOwn
			}
			d.ask(v1alpha1.ActionInstall, params)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if got := d.srv.Effects()[len(before):]; !slices.Equal(got, fromThere) || len(d.changes()) != 0 {
				t.Errorf("the server saw %q; the ISP was asked %q", got, d.changes())
			}
			d.expectServer(installtest.SystemInstalled)
		})
	}
}

// TestInstallJumpRecord: what a record says of an install that started in the
// rescue system that the server waited in, at each point of its way. One that a
// reset started, and one of a server that did not wait, say none of that.
func TestInstallJumpRecord(t *testing.T) {
	const pinned, image = "ssh-ed25519 pinned", "ssh-ed25519 image"
	now, later := time.Unix(1000, 0), time.Unix(2000, 0)
	waited := &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, HostKey: pinned}
	record := func(step install.Step, started bool, rescue string) *installRecord {
		return &installRecord{rescueRecord: rescueRecord{Waited: waited, Rescue: &install.Checkpoint{
			Step: step, Started: started, HostKeys: install.HostKeys{Rescue: rescue}, Rescue: &install.Rescue{},
		}}}
	}
	for _, tc := range []struct {
		name   string
		rec    *installRecord
		undone bool
		jumped bool
	}{
		{"it starts there", record(install.StepLoadImage, false, pinned), false, false},
		{"the jump may go out", record(install.StepLoadImage, true, pinned), false, true},
		{"nothing jumped", record(install.StepLoadImage, false, pinned), true, false},
		{"ump's is waited for", record(install.StepWaitImage, false, pinned), false, true},
		{"ump's runs", record(install.StepCheckDisks, false, pinned), false, true},
		{"a reset started the one it is in", record(install.StepLoadImage, true, image), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.rec.noteJump(now, tc.undone); tc.rec.jumped() != tc.jumped || (tc.rec.ResetAt != nil) != tc.jumped {
				t.Fatalf("jumped: %t, at %v", tc.rec.jumped(), tc.rec.ResetAt)
			}
			if !tc.jumped {
				return
			}
			// it says when the first one may have gone out, and goes on saying so
			tc.rec.Rescue.Step, tc.rec.Rescue.Started = install.StepLoadImage, false
			tc.rec.noteJump(later, false)
			if !tc.rec.jumped() || !tc.rec.ResetAt.Time.Equal(now) {
				t.Errorf("a look at the old system later: jumped %t, at %v", tc.rec.jumped(), tc.rec.ResetAt)
			}
			if tc.rec.noteJump(later, true); tc.rec.jumped() {
				t.Error("ump's entry script ended without a jump, and the record says that it jumped")
			}
		})
	}
	none := record(install.StepLoadImage, true, pinned)
	none.Waited = nil
	if none.noteJump(now, false); none.jumped() || none.ResetAt != nil {
		t.Errorf("a server that did not wait jumped at %v", none.ResetAt)
	}
	for _, err := range []error{install.ErrFetch, install.ErrNoMemory, install.ErrFailed} {
		if !notLoaded(fmt.Errorf("loading: %w", err)) {
			t.Errorf("after %v the server may have jumped", err)
		}
	}
	for _, err := range []error{nil, install.ErrConnectionLost, errors.New("something else")} {
		if notLoaded(err) {
			t.Errorf("after %v the server did not jump", err)
		}
	}
}

// TestInstallNotThereRestarts stops meshi after each write and each request of an
// install that finds the server's own system in place of the rescue system: it
// goes through, or ends as any install does whose reset may have gone out. It
// resets the server once at the most.
func TestInstallNotThereRestarts(t *testing.T) {
	s := needSuite(t)
	start := func(t *testing.T) *rescueHost {
		t.Helper()
		d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
		d.restarts()
		d.install(decision)
		return d
	}
	d := start(t)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	resets, stops := d.srv.Count("reset"), d.stops(1)
	for _, name := range slices.Sorted(maps.Keys(stops)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := start(t)
			stops[name](d)
			h := d.run("")
			op := h.Status.LastOperation
			d.expectTruth(h)
			d.expectStopped()
			if op.State != v1alpha1.OperationSucceeded && !d.lostAnswer() && !strings.Contains(op.Message, "look at the server") {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if op.State == v1alpha1.OperationSucceeded && d.srv.Count("reset") != resets || d.srv.Count("arm") != 2 && op.State == v1alpha1.OperationSucceeded || d.srv.Count("install") > 1 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
		})
	}
}
