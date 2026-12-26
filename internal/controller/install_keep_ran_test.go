// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The tests of a server whose own system ran after an operation, or somebody's
// restart, took it out of the rescue system that it waited in: an install that
// keeps the data shuts that one down, and starts in no rescue system before
// (install_keep_waiting.go).

// rescuedByHand is what somebody does at the ISP: the server starts from its disks,
// its own system runs, and is reset into the ISP's rescue system with the account's
// key. So nobody shut it down.
func (d *rescueHost) rescuedByHand() { d.rescuedWith(d.pub.Line) }

// rescuedWith is rescuedByHand with this key.
func (d *rescueHost) rescuedWith(line string) {
	d.t.Helper()
	d.srv.Record(install.Checkpoint{Step: install.StepDone}) // (no record of meshi's says so before)
	d.restarts()
	d.srv.Record(install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseArm, Started: true, Rescue: &install.Rescue{Armed: true}})
	if _, err := d.srv.Arm([]string{line}); err != nil {
		d.t.Fatal(err)
	}
	d.srv.Reset()
	d.expectServer(installtest.SystemRescue)
}

// refusesToKeep asks for an install that keeps the data, which ends with nothing
// done to the server, as nobody knows how its old system ended.
func (d *rescueHost) refusesToKeep(decision *v1alpha1.DiskDecision) {
	d.t.Helper()
	before, effects := d.srv.Disks(), d.srv.Effects()
	d.clock.Add(time.Minute)
	d.keepAgain(decision)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "nobody knows whether its old system was shut down cleanly: "+v1alpha1.ThenInstall) {
		d.t.Errorf("an install that keeps the data ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.Effects(); !slices.Equal(got, effects) {
		d.t.Errorf("the server saw %q", got[len(effects):])
	}
	d.expectDataKept(before)
}

// keepsFromDisks starts the server from its disks, and an install that keeps the
// data shuts it down and goes through.
func (d *rescueHost) keepsFromDisks(decision *v1alpha1.DiskDecision) {
	d.t.Helper()
	before := d.srv.Disks()
	d.clock.Add(time.Minute)
	d.move(v1alpha1.ThenBack)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		d.t.Fatalf("starting it from its disks ended %s: %s", op.State, op.Message)
	}
	d.expectServer(installtest.SystemRunning)
	d.shutsDownToKeep(decision, func() *v1alpha1.MeshiHost { return d.run("") })
	d.expectDataKept(before)
}

// shutsDownToKeep has an install that keeps the data go through, which shuts the
// server's own system down first.
func (d *rescueHost) shutsDownToKeep(decision *v1alpha1.DiskDecision, run func() *v1alpha1.MeshiHost) {
	d.t.Helper()
	before, effects := d.srv.Disks(), len(d.srv.Effects())
	d.clock.Add(time.Second)
	req := d.keepAgain(decision)
	d.expectKeptData(run(), req, before)
	if got, want := d.srv.Effects()[effects:], []string{"arm", "shutdown", "reset", "entry", "install", "reboot"}; !slices.Equal(got[len(got)-min(len(got), len(want)):], want) {
		d.t.Errorf("the server saw %q, want %q", got, want)
	}
	d.expectNoHardCut()
}

// TestInstallKeepRanBetween: an operation leaves a server in a rescue system, and
// its old system did not run since that shut down. Then somebody starts it from its
// disks, and resets it into the ISP's rescue system, and nobody looks in between.
// The next move finds a rescue system there that meshi does not know. How the old
// system ended, nobody knows: the host does not say any more that it shut down, and
// no install that keeps the data starts there.
func TestInstallKeepRanBetween(t *testing.T) {
	s := needSuite(t)
	for name, leave := range map[string]func(*rescueHost, *v1alpha1.DiskDecision){
		"after a move that failed": func(d *rescueHost, _ *v1alpha1.DiskDecision) { d.failsToMove(v1alpha1.ThenWait) },
		"after an install that was cancelled": func(d *rescueHost, decision *v1alpha1.DiskDecision) {
			d.install(decision)
			d.run(v1alpha1.StepCheckDisks)
			d.removeRequest()
			d.run("")
			d.clock.Add(time.Minute)
		},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d, decision, _ := s.keepWaiting(t, typ)
				leave(d, decision)
				if w := d.host().Status.Waiting; w.Runs != v1alpha1.WaitingRunsRescue || cleanWord(w.Clean) != "true" {
					t.Fatalf("before it the host says %+v", w)
				}
				d.rescuedByHand()
				d.move(v1alpha1.ThenWait)
				h := d.run("")
				if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) || cleanWord(w.Clean) != "unknown" {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
				}
				d.refusesToKeep(decision)
				d.keepsFromDisks(decision)
			})
		}
	}
}

// TestInstallKeepRanAfterJump: an install that keeps the data jumped, and ends
// while it waits for ump's rescue system, as the time is over or as somebody
// cancels it. It leaves the server in a rescue system that lets the account's key
// in, and saw no word that this is ump's: the server's own system may have run in
// between, and here it did. The host does not say that it shut down cleanly, also
// not after a move, and no install that keeps the data starts there.
func TestInstallKeepRanAfterJump(t *testing.T) {
	s := needSuite(t)
	for name, ends := range map[string]func(*rescueHost){
		"cancelled":        (*rescueHost).removeRequestOf,
		"the time is over": func(*rescueHost) {},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				d.install(decision)
				d.run(v1alpha1.StepWaitImage)
				d.rescuedByHand()
				ends(d)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, inSomeNote+"; "+mayHaveRun) || strings.Contains(op.Message, asItWas) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if w.Runs != v1alpha1.WaitingRunsRescue || cleanWord(w.Clean) != "unknown" || !strings.HasSuffix(w.Message, leftInSome) {
					t.Errorf("the host says %+v", w)
				}
				d.expectTruth(h)
				d.expectDataKept(before)
				d.expectNotHeld(h)
				d.clock.Add(time.Minute)
				d.move(v1alpha1.ThenWait)
				if h = d.run(""); !v1alpha1.WaitsInRescue(h) || cleanWord(h.Status.Waiting.Clean) != "unknown" {
					t.Errorf("moved there again: %s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
				}
				d.refusesToKeep(decision)
				d.keepsFromDisks(decision)
			})
		}
	}
}

// TestMoveCancelledInReset: somebody cancels a move while the server starts in the
// fresh rescue system, before that let meshi in. Hetzner Robot says which host keys
// that one has: it is the one that this move started, so that the old system did not
// run since. Nobody knows that where the ISP does not say it, or where the server
// shows another key.
func TestMoveCancelledInReset(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		typ   v1alpha1.ProviderType
		ran   bool
		clean string
	}{
		{robotType, false, "true"}, {robotType, true, "unknown"},
		{cloudType, false, "unknown"}, {cloudType, true, "unknown"},
	} {
		t.Run(string(tc.typ)+map[bool]string{false: "", true: ", and its own system ran"}[tc.ran], func(t *testing.T) {
			t.Parallel()
			d, decision, _ := s.keepWaiting(t, tc.typ)
			resets := d.srv.Count("reset")
			var answers atomic.Bool
			d.hides(func() bool { return !answers.Load() && d.srv.Count("reset") > resets }, syscall.ETIMEDOUT)
			d.move(v1alpha1.ThenWait)
			d.until("the reset", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("reset") > resets })
			if tc.ran {
				d.rescuedByHand()
			}
			d.removeRequest()
			answers.Store(true)
			h := d.run("")
			if w := h.Status.Waiting; w.Runs != v1alpha1.WaitingRunsRescue || cleanWord(w.Clean) != tc.clean {
				t.Errorf("ended %s; the host says %+v", h.Status.LastOperation.Message, w)
			}
			d.expectTruth(h)
			if tc.clean == "unknown" {
				d.refusesToKeep(decision)
			}
		})
	}
}

// TestMoveOfUnseen: a server that was in the rescue system is not seen there any more,
// and is moved. What shuts down for that counts as its old system only where meshi finds
// that by its host key: of one that answers nothing, nobody knows afterwards how it ended,
// and no install that keeps the data starts there. A rescue system that answers again is
// the one that the old system was shut down for. The dialogs say so before the move
// (keepsDataText in ui/src/lib/waiting.ts).
func TestMoveOfUnseen(t *testing.T) {
	s := needSuite(t)
	silent := func(d *rescueHost) {
		d.t.Helper()
		l := d.loop()
		for range waitingTries {
			l.due(d.t)
			d.clock.Add(waitingAgain)
		}
		if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNoAnswer || cleanWord(w.Clean) != "true" {
			d.t.Fatalf("before it the host says %+v", w)
		}
	}
	runs := func(d *rescueHost, want v1alpha1.WaitingRuns) {
		d.t.Helper()
		if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != want {
			d.t.Fatalf("before it the host says %+v", w)
		}
	}
	for _, tc := range []struct {
		name string
		// unseen has nobody see what runs there, and answer has it answer from then on.
		unseen func(d *rescueHost) (answer func())
		// clean is what the host says after a move of one that goes on answering nothing,
		// "" for none.
		clean string
	}{
		{"it restarted, and does not answer", func(d *rescueHost) func() {
			open := d.firewalled()
			d.restarts()
			silent(d)
			return func() { open.Store(true) }
		}, "unknown"},
		{"its rescue system does not answer", func(d *rescueHost) func() {
			d.srv.Cut(24 * time.Hour)
			silent(d)
			return func() { d.srv.Cut(0) }
		}, ""},
		{"somebody had it start from its disks", func(d *rescueHost) func() {
			open := d.firewalled()
			d.check(v1alpha1.ActionReset)
			d.expectServer(installtest.SystemRunning)
			runs(d, v1alpha1.WaitingRunsLeaving)
			return func() { open.Store(true) }
		}, "unknown"},
		{"nobody knows what runs there", func(d *rescueHost) func() {
			d.leaveUnseen()
			d.srv.Cut(0)
			open := d.firewalled()
			d.restarts()
			runs(d, v1alpha1.WaitingRunsUnknown)
			return func() { open.Store(true) }
		}, "unknown"},
	} {
		for _, typ := range bothTypes {
			for _, answers := range []bool{false, true} {
				want := map[bool]string{false: tc.clean, true: "true"}[answers]
				if want == "" {
					continue
				}
				t.Run(fmt.Sprintf("%s, %s, meshi sees it at the move: %t", typ, tc.name, answers), func(t *testing.T) {
					t.Parallel()
					d, decision, before := s.keepWaiting(t, typ)
					answer := tc.unseen(d)
					if answers {
						answer()
					}
					d.clock.Add(time.Minute)
					d.move(v1alpha1.ThenWait)
					h := d.run("")
					if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingReady || cleanWord(w.Clean) != want || v1alpha1.KeepsThere(h) != answers {
						t.Fatalf("ended %s: %s; the host says %+v, clean: %s, want %s", op.State, op.Message, w, cleanWord(w.Clean), want)
					}
					d.mu.Lock()
					d.restarted = nil // (the ISP's button is no shutdown of an install's: expectNoneCut)
					d.mu.Unlock()
					d.expectDataKept(before)
					if !answers {
						d.refusesToKeep(decision)
					}
				})
			}
		}
	}
}

// TestMoveFailsOffThere: somebody switches a server that waits off while it is moved
// into a fresh rescue system, and the ISP refuses to start it. The move and the host
// say that it is off, and not that it waits on: whoever starts it starts its old
// system.
func TestMoveFailsOffThere(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, _, _ := s.keepWaiting(t, typ)
			d.move(v1alpha1.ThenWait)
			d.run(v1alpha1.StepEnterRescue)
			d.srv.PowerOff()
			if typ == cloudType {
				d.cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/poweron", Status: http.StatusUnprocessableEntity, Code: "unsupported_error", Times: 1})
			} else {
				d.refuse("/reset/", "")
			}
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server is off, and starting it into the rescue system failed: ") || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftOff)) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Clean != nil || !w.WentOff || !strings.HasSuffix(w.Message, leftOffThere) {
				t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
			}
			d.expectServer(installtest.SystemOff)
		})
	}
}

// TestMoveFromSomebodysRescue: a server that was never in the rescue system for meshi
// runs one that somebody started with a key of their own. The host key is not the one
// that meshi saw of the server's own system, and the account's key does not get in.
// The ISP's button shuts that rescue system down for the move, which says nothing of
// how the old system ended. Moved again from its own system, the server is one whose
// data can be kept there.
func TestMoveFromSomebodysRescue(t *testing.T) {
	s := needSuite(t)
	_, pub, err := sshkey.Generate("someone", "else")
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.withData()
			d.rescuedWith(string(ssh.MarshalAuthorizedKey(pub)))
			for _, clean := range []string{"unknown", "true"} {
				d.moveHard(v1alpha1.ThenWait, false)
				h := d.run("")
				if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) || cleanWord(w.Clean) != clean {
					t.Fatalf("ended %s: %s; the host says %+v, clean: %s, want %s", op.State, op.Message, w, cleanWord(w.Clean), clean)
				}
				d.clock.Add(time.Minute)
				d.moveHard(v1alpha1.ThenBack, false)
				d.run("")
				d.expectServer(installtest.SystemRunning)
				d.clock.Add(time.Minute)
			}
		})
	}
}

// TestInstallKeepSomebodysRescue: meshi knows no host key of the server's own system,
// and somebody started the ISP's rescue system there, with the account's key: it lets
// meshi in as the server's own system would, and says that it runs from memory. An
// install that keeps the data does not shut that down in place of the old system, of
// which nobody knows how it ended.
func TestInstallKeepSomebodysRescue(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: typ, host: ownKeyUnknown}, nil)
			d.readsThere()
			d.rescuedByHand()
			d.output = inspecttest.InMemory(d.output)
			d.refusesToKeep(decision)
			d.output = inspecttest.AcquireCloudVM
			d.srv.Record(install.Checkpoint{Step: install.StepDone})
			d.restarts()
			d.shutsDownToKeep(decision, func() *v1alpha1.MeshiHost { return d.run("") })
		})
	}
}

// TestInstallKeepKeyless: the old system was reset for the move, and does not let
// the account's key in: started from its disks, the server cannot be shut down by an
// install. The other way that the messages name works: moved there again, the ISP's
// button shuts it down, and the install starts in the rescue system.
func TestInstallKeepKeyless(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision, _ := s.keepWaiting(t, typ)
			d.setClean(new(false))
			d.s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.User = "ops" }) // (whom it does not know)
			d.clock.Add(time.Minute)
			d.move(v1alpha1.ThenBack)
			d.run("")
			d.expectServer(installtest.SystemRunning)
			d.clock.Add(time.Hour)
			effects := d.srv.Effects()
			d.keepAgain(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, ": meshi shuts it down with the account's key only. "+
				"Put that key on the server, have it wait in the rescue system first, without a reset, and install there, or choose another way") {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			d.expectEffects(effects...)

			d.clock.Add(time.Minute)
			d.moveHard(v1alpha1.ThenWait, false)
			if h := d.run(""); !v1alpha1.KeepsThere(h) {
				t.Fatalf("the move ended %s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
			}
			d.expectSpared()
			d.mu.Lock()
			d.restarted = nil // (the ISP's button is no shutdown of an install's: expectNoneCut)
			d.mu.Unlock()
			effects, before := d.srv.Effects(), d.srv.Disks()
			d.clock.Add(time.Minute)
			req := d.keepAgain(decision)
			h := d.run("")
			d.expectKeptData(h, req, before)
			d.expectNewSystem(h, effects, fromThere...)
			d.expectNoHardCut()
		})
	}
}

// TestInstallKeepStillStarts: the old system was reset for the move, so that the
// server has to start from its disks once more. Whoever does that, and asks for the
// install at once, as the message says, meets a server that still starts, or the
// rescue system as it goes down: the install waits for the server's own system, says
// so, and shuts it down then. One that does not come up in five minutes ends the
// install with nothing restarted.
func TestInstallKeepStillStarts(t *testing.T) {
	s := needSuite(t)
	const looks = "; meshi looks again until 5 minutes after that"
	for _, typ := range bothTypes {
		t.Run(string(typ)+", it still boots", func(t *testing.T) {
			t.Parallel()
			d, decision, _ := s.keepWaiting(t, typ)
			d.setClean(new(false))
			silent := d.silence()
			d.ask(v1alpha1.ActionReset, nil)
			d.run("")
			d.expectServer(installtest.SystemRunning)
			silent.Store(true)
			var lines map[string][]string
			d.shutsDownToKeep(decision, func() (h *v1alpha1.MeshiHost) {
				from := d.clock.Now()
				h, lines = d.follow(func(*v1alpha1.MeshiHost) {
					if d.clock.Now().Sub(from) > 2*time.Minute {
						silent.Store(false)
					}
				})
				return h
			})
			if got := lines[v1alpha1.StepLook]; !slices.Contains(got, "its own system does not answer yet, and the server was to start from its disks a moment ago (admin reset it: it starts from its disks)"+looks) {
				t.Errorf("the progress: %q", got)
			}
		})
		t.Run(string(typ)+", the rescue system still answers", func(t *testing.T) {
			t.Parallel()
			d, decision, _ := s.keepWaiting(t, typ)
			d.readsThere()
			d.setClean(new(false))
			d.rebootRefused()
			var lines map[string][]string
			d.shutsDownToKeep(decision, func() (h *v1alpha1.MeshiHost) {
				from, went := d.clock.Now(), false
				h, lines = d.follow(func(*v1alpha1.MeshiHost) {
					if !went && d.clock.Now().Sub(from) > time.Minute {
						went = true
						d.srv.Record(install.Checkpoint{Step: install.StepDone})
						d.restarts()
					}
				})
				return h
			})
			if got := slices.Concat(lines[v1alpha1.StepCheck], lines[v1alpha1.StepLook]); !slices.ContainsFunc(got, func(l string) bool {
				return strings.HasPrefix(l, "the rescue system still answers there, and the server was to start from its disks a moment ago (") && strings.HasSuffix(l, looks)
			}) {
				t.Errorf("the progress: %q", got)
			}
		})
		t.Run(string(typ)+", it does not come up", func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, typ)
			d.setClean(new(false))
			silent := d.silence()
			d.ask(v1alpha1.ActionReset, nil)
			d.run("")
			silent.Store(true)
			effects, from := d.srv.Effects(), d.clock.Now()
			d.keepAgain(decision)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "node-1 lets nobody in, so it cannot be shut down cleanly (") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if took := d.clock.Now().Sub(from); took < backLimit-time.Second || took > backLimit+time.Minute {
				t.Errorf("it ended after %s", took)
			}
			d.expectEffects(effects...)
			d.expectDataKept(before)
			d.expectNotHeld(h)
		})
	}
}
