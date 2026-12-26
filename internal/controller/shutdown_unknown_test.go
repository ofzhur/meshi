// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/elliptic"
	"errors"
	"fmt"
	"net"
	"reflect"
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
)

// unknownRescue leaves the server in a rescue system that refuses the account's
// key, at Hetzner Cloud, which does not say which host key that has: nobody knows
// which system runs there.
func (d *rescueHost) unknownRescue() {
	d.t.Helper()
	d.lockedOut(v1alpha1.ThenWait)
	d.nobodyKnows(installtest.SystemRescue)
}

// unknownOwn has nobody know which system runs on the server, and that is its own,
// which answers nothing.
func (d *rescueHost) unknownOwn() {
	d.t.Helper()
	d.leaveUnseen()
	d.srv.Cut(0)
	d.firewalled()
	d.restarts()
	d.nobodyKnows(installtest.SystemRunning)
}

// nobodyKnows checks that the server runs this system, and that the host says
// that nobody knows which, and forgets what the provider was asked for so far.
func (d *rescueHost) nobodyKnows(runs string) {
	d.t.Helper()
	d.expectServer(runs)
	if w := d.host().Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsUnknown || !sameStrings(w.OwnKeys, d.ownKeys()) {
		d.t.Fatalf("the host says %+v", w)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.switched = nil
}

// TestShutDownNobodyKnows: nobody knows which system runs on a server that was
// left in the rescue system. It may be its own, so that it is asked to shut down,
// and is reset only where a person allowed that. One that does not go down runs
// on, and nobody knows more of it than before: the host keys that it shows do not
// count as those of its own system. Nobody says that the old system ended well.
func TestShutDownNobodyKnows(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name    string
		typ     v1alpha1.ProviderType
		unknown func(*rescueHost)
		runs    string
		// left is what the host says of a server that did not go down.
		left string
	}{
		{"a rescue system that refuses the key", cloudType, (*rescueHost).unknownRescue, installtest.SystemRescue, "it runs a system that meshi does not know: look at it, and check again"},
		{"its own system, which answers nothing", cloudType, (*rescueHost).unknownOwn, installtest.SystemRunning, "nothing answers there: look at it at its provider, and check again"},
		{"its own system, which answers nothing, at Robot", robotType, (*rescueHost).unknownOwn, installtest.SystemRunning, "nothing answers there: look at it at its provider, and check again"},
	} {
		begin := func(t *testing.T, ignores bool) *rescueHost {
			t.Helper()
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: tc.typ})
			d.withData()
			d.waiting()
			tc.unknown(d)
			d.ignoreButton(ignores)
			return d
		}
		waits := func(t *testing.T, d *rescueHost, h *v1alpha1.MeshiHost) {
			t.Helper()
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingReady || w.Clean != nil {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
			for _, fp := range d.ownKeys() {
				if !strings.Contains(strings.Join(w.OwnKeys, " "), fp) {
					t.Errorf("the host does not know the key %s of its own system any more: %q", fp, w.OwnKeys)
				}
			}
			d.expectTruth(h)
		}
		t.Run(tc.name+", goes down", func(t *testing.T) {
			d := begin(t, false)
			d.move(v1alpha1.ThenWait)
			waits(t, d, d.run(""))
			d.expectSwitched("press: "+tc.runs, "start: off")
		})
		for _, then := range thens {
			t.Run(tc.name+", does not go down, then "+then, func(t *testing.T) {
				d := begin(t, true)
				d.move(then)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed ||
					!strings.HasPrefix(op.Message, "node-1 was asked to shut down, ") || !strings.Contains(op.Message, ". It may still go down. Shut it down yourself and try again, or allow the reset; cleanup: done; ") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsUnknown || w.Clean != nil || !sameStrings(w.OwnKeys, d.ownKeys()) || w.OperationID != op.ID ||
					w.Message != "a restart into the rescue system that admin asked for failed, and "+tc.left {
					t.Errorf("the host says %+v", w)
				}
				d.expectSwitched("press: " + tc.runs)
				d.expectServer(tc.runs)
				if d.srv.Armed() {
					t.Error("the rescue system is armed still")
				}
			})
		}
		for name, may := range mayBeReset {
			t.Run(tc.name+", does not go down, "+name, func(t *testing.T) {
				d := begin(t, true)
				if may.decide != nil {
					may.decide(d)
				}
				d.moveHard(v1alpha1.ThenWait, may.hard)
				waits(t, d, d.run(""))
				d.expectSwitched("press: "+tc.runs, "reset: "+tc.runs)
			})
		}
		t.Run(tc.name+", goes down after a cancel", func(t *testing.T) {
			d := begin(t, true)
			d.move(v1alpha1.ThenBack)
			d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
			d.removeRequest()
			d.srv.PowerOff()
			h := d.run("")
			// nobody asked for its own system: it is not started
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftOff)) || h.Status.Power != v1alpha1.PowerOff {
				t.Errorf("ended %s: %s; its power is %s", op.State, op.Message, h.Status.Power)
			}
			if w.State != v1alpha1.WaitingNotThere || w.Runs != "" || !w.WentOff || w.Clean != nil ||
				w.Message != "a restart into the rescue system that admin asked for was cancelled, and "+leftOffThere {
				t.Errorf("the host says %+v", w)
			}
			d.expectSwitched("press: " + tc.runs)
			d.expectServer(installtest.SystemOff)
		})
	}

	t.Run("the provider does not say whether it is on", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		d.withData()
		d.waiting()
		d.unknownOwn()
		d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = true })
		before, arms := d.host().Status.Waiting, d.srv.Count("arm")
		d.move(v1alpha1.ThenWait)
		h := d.run("")
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "nothing was armed, and the server runs on. Allow the reset") {
			t.Errorf("ended %s: %s", op.State, op.Message)
		}
		if w := h.Status.Waiting; !reflect.DeepEqual(w, before) {
			t.Errorf("the host says %+v, before %+v", w, before)
		}
		d.expectSwitched()
		if n := d.srv.Count("arm") - arms; n != 0 {
			t.Errorf("the rescue system was armed %d times", n)
		}
	})
}

// TestShutDownRestartInVain: the server's own system was cut off, and the server is
// in a rescue system that refuses the login. The ISP took a reset that somebody
// asked for, and nothing came of it, so that the host says after a while that
// nothing answers in the rescue system any more. The next move finds a system that
// nobody can place, and shuts it down: that was the rescue system. The host does not
// say then that the server's own system shut down, and still knows that one's keys.
func TestShutDownRestartInVain(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// shows says that the system shows its host key as the last move begins.
		shows, hard bool
	}{
		{"it shuts down", true, false},
		{"it is reset", true, true},
		{"it shows no host key and shuts down", false, false},
		{"it shows no host key and is reset", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			d.withData()
			d.ignoreButton(true)
			d.moveHard(v1alpha1.ThenWait, true)
			if w := d.run("").Status.Waiting; cleanWord(w.Clean) != "false" || !sameStrings(w.OwnKeys, d.ownKeys()) {
				t.Fatalf("the first move left %+v, clean: %s", w, cleanWord(w.Clean))
			}
			d.clock.Add(time.Minute)
			d.unknownRescue()
			d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
			d.ask(v1alpha1.ActionReset, nil)
			d.run("")
			d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
			d.expectServer(installtest.SystemRescue)

			var silent atomic.Bool
			silent.Store(true)
			d.hides(func() bool { return silent.Load() && d.srv.System() == installtest.SystemRescue }, syscall.EHOSTUNREACH)
			d.clock.Add(backLimit + time.Minute)
			if w := d.check(v1alpha1.ActionInspect).Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != "" ||
				w.Message != "admin asked to reset it, and nothing answers in the rescue system any more" {
				t.Fatalf("after the look the host says %+v", w)
			}
			d.mu.Lock()
			d.switched = nil
			d.mu.Unlock()
			silent.Store(!tc.shows)
			d.ignoreButton(tc.hard)
			req := d.moveHard(v1alpha1.ThenWait, tc.hard)
			if tc.shows {
				d.run("")
			} else {
				d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
				d.until("the start", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).ResetAt != nil })
				silent.Store(false)
				d.run("")
			}
			h := d.host()
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingReady || w.Clean != nil {
				t.Errorf("ended %s: %s; the host says %+v, clean: %s", op.State, op.Message, w, cleanWord(w.Clean))
			}
			if clean, said := d.expectAudit(req).Details["clean"]; said {
				t.Errorf("the audit event says clean: %s", clean)
			}
			for _, fp := range d.ownKeys() {
				if !slices.Contains(w.OwnKeys, fp) {
					t.Errorf("the host does not know the key %s of the server's own system any more: %q", fp, w.OwnKeys)
				}
			}
			if tc.hard {
				d.expectSwitched("press: rescue", "reset: rescue")
			} else {
				d.expectSwitched("press: rescue", "start: off")
			}
			d.expectTruth(h)
		})
	}
}

// TestShutDownBackHangs: a server is to start from its disks again, and its rescue
// system takes connections and shows no host key as meshi looks for it. meshi
// sends it no reset, as its own system may run there. The operation went through,
// and the host says that nobody knows which system runs, not that the server
// started from its disks.
func TestShutDownBackHangs(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, waits := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, waits %t", typ, waits), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.waiting()
				if !waits {
					d.move(v1alpha1.ThenBack)
					d.run("")
					d.clock.Add(time.Hour)
				}
				req := d.move(v1alpha1.ThenBack)
				d.run(v1alpha1.StepBootBack)
				d.clock.Add(3 * time.Minute)
				d.through(func(dialer) dialer {
					return func(context.Context, string, string) (net.Conn, error) {
						here, there := net.Pipe()
						_ = there.Close()
						return here, nil
					}
				})
				h := d.run("")
				d.expectServer(installtest.SystemRescue)
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsLeaving || w.By != "admin" || w.OperationID != req.ID ||
					w.Message != "admin asked to start it from its disks, and it runs a system that meshi does not know: look at it, and check again" {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
				}
			})
		}
	}
}

// TestShutDownNobodyKnowsLate: nobody knows which system runs on the server, and
// somebody cancels right after the request to shut down. It goes off a minute later:
// the cleanup waits for that, and the host says that it is off.
func TestShutDownNobodyKnowsLate(t *testing.T) {
	s := needSuite(t)
	for i, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.withData()
			d.waiting()
			d.unknownOwn()
			d.ignoreButton(true)
			d.move(thens[i])
			d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
			d.removeRequest()
			h := d.sincePress(time.Minute, d.srv.PowerOff)
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftOff)) || h.Status.Power != v1alpha1.PowerOff {
				t.Errorf("ended %s: %s; its power is %s", op.State, op.Message, h.Status.Power)
			}
			if w.State != v1alpha1.WaitingNotThere || w.Runs != "" || !strings.HasSuffix(w.Message, " was cancelled, and "+leftOffThere) {
				t.Errorf("the host says %+v", w)
			}
			d.expectSwitched("press: running")
		})
	}
}

// TestShutDownStartedElsewhere: somebody cancels once the server is off, and somebody
// else starts it before meshi does. Nothing answers there. meshi sent no start, so
// that nobody knows which system that was, and the host says so.
func TestShutDownStartedElsewhere(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			t.Run(fmt.Sprintf("%s, then %s", typ, then), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.withData()
				d.waiting()
				d.check(v1alpha1.ActionReset)
				if w := d.check(v1alpha1.ActionInspect).Status.Waiting; w.Runs != "" {
					t.Fatalf("the host says %+v", w)
				}
				d.firewalled()
				d.move(then)
				d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
				d.removeRequest()
				d.until("the way back", func(h *v1alpha1.MeshiHost) bool {
					op := h.Status.LastOperation
					return op.Cleanup != nil && op.Step == v1alpha1.StepBootBack
				})
				before := d.asked()
				d.srv.PowerOn()
				d.awaitBoot()
				h := d.run("")
				d.expectSwitched(before...)
				d.expectServer(installtest.SystemRunning)
				op, w := h.Status.LastOperation, h.Status.Waiting
				if !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftQuiet)) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if w.State != v1alpha1.WaitingNotThere || w.Runs == "" || w.OperationID != op.ID ||
					!strings.HasSuffix(w.Message, " was cancelled, and nothing answers there: look at it at its provider, and check again") {
					t.Errorf("the host says %+v", w)
				}
			})
		}
	}
}

// TestLookRunningAtTwoPorts: a system that meshi does not know shows the same host key at
// port 22 and at the port of the server's own login, as Hetzner Cloud's rescue system
// does at port 222. That does not make it the server's own, whose end would count as a
// clean shutdown then. Whatever answers at that port alone is.
func TestLookRunningAtTwoPorts(t *testing.T) {
	const seen = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	_, stranger := serverWithCurve(t, elliptic.P256())
	_, own := serverWithCurve(t, elliptic.P256())
	refused := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("connection refused") }
	for name, tc := range map[string]struct {
		at22, at222 dialer
		seen        string
		waited      *v1alpha1.HostWaiting
		want        runningSystem
	}{
		"one system at both":                           {at22: stranger, at222: stranger, seen: seen, want: runsOther},
		"one at both, of a server that waited before":  {at22: stranger, at222: stranger, waited: &v1alpha1.HostWaiting{}, want: runsUnplaced},
		"one at both, of a server nobody logged in to": {at22: stranger, at222: stranger, want: runsSystem},
		"another at the port of its own":               {at22: stranger, at222: own, seen: seen, want: runsSystem},
		"its own alone":                                {at22: refused, at222: own, seen: seen, want: runsSystem},
		"nothing at the port of its own":               {at22: stranger, at222: refused, seen: seen, want: runsOther},
	} {
		h := &v1alpha1.MeshiHost{Spec: v1alpha1.MeshiHostSpec{Login: &v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey, Port: 222}}}
		h.Status.Addresses.IPv4, h.Status.Inspection = "192.0.2.10", &v1alpha1.InspectionStatus{HostKey: tc.seen}
		dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
			if strings.HasSuffix(addr, ":222") {
				return tc.at222(ctx, network, addr)
			}
			return tc.at22(ctx, network, addr)
		}
		trip := &rescueTrip{
			s:      &stepRun{r: &HostReconciler{Options: Options{Dial: dial}}, host: h, account: &v1alpha1.MeshiAccount{}},
			rec:    &rescueRecord{Waited: tc.waited, Rescue: &install.Checkpoint{}},
			signer: func(context.Context) (ssh.Signer, error) { return nil, errors.New("no key") },
		}
		if keys, runs := trip.lookRunning(context.Background()); runs != tc.want || len(keys) == 0 {
			t.Errorf("%s: %d with the keys %q, want %d", name, runs, keys, tc.want)
		}
	}
}

// TestShutDownUnplacedGoesOff: nobody knows which system runs on a server that was
// left in the rescue system, and it shows a host key that meshi does not know, and
// lets nobody in. Once it went off as it was asked to, that key is one of the system on
// the disks, and the host keeps it: each start of a rescue system makes a new one. One
// that runs on may be a rescue system, and the host does not call its key the
// server's own.
func TestShutDownUnplacedGoesOff(t *testing.T) {
	s := needSuite(t)
	for _, then := range thens {
		for _, off := range []bool{true, false} {
			t.Run(fmt.Sprintf("then %s, off: %t", then, off), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: cloudType, host: ownKeyUnknown})
				d.withData()
				d.waiting()
				d.lockedOut(v1alpha1.ThenWait)
				d.restarts()
				own := d.ownKeys()
				d.forgetOwnKeys()
				d.setKey(d.key.Namespace, false)
				d.ignoreButton(true)
				d.move(then)
				h := d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
				if sh := recordOf(h).Shut; !sh.Unplaced || !sameStrings(sh.OwnKeys, own) {
					t.Fatalf("the record says %+v, want %q of a system that nobody could place", sh, own)
				}
				d.removeRequest()
				says, runs := "it runs a system that meshi does not know"+lookAtIt, v1alpha1.WaitingRunsUnknown
				if off {
					says, runs = leftOffThere, ""
					d.srv.PowerOff()
				} else {
					own = nil
				}
				h = d.run("")
				w := h.Status.Waiting
				if w.State != v1alpha1.WaitingNotThere || w.Runs != runs || w.Message != "a restart into the rescue system that admin asked for was cancelled, and "+says {
					t.Errorf("ended %s: %s; the host says %+v", h.Status.LastOperation.State, h.Status.LastOperation.Message, w)
				}
				if !sameStrings(w.OwnKeys, own) || w.Clean != nil {
					t.Errorf("the host knows the keys %q of the server's own system, want %q; clean: %s", w.OwnKeys, own, cleanWord(w.Clean))
				}
			})
		}
	}
}
