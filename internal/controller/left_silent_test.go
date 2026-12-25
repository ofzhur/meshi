// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of what is said of a server that an operation leaves as it is, and
// that answers nothing: whether it is on is the provider's word.

// silentPowers are what the provider says of such a server, with how the
// cleanup leaves it then. become has the server be so.
var silentPowers = []struct {
	name   string
	become func(*rescueHost)
	left   string
}{
	{"on", func(*rescueHost) {}, leftSilent},
	{"off", func(d *rescueHost) { d.srv.PowerOff() }, leftOff},
	{"not told", func(d *rescueHost) { d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = true }) }, leftMaybeOff},
}

// TestLeftSilentOwn: a server was seen to run its own system in place of the
// rescue system, and answers nothing after that.
func TestLeftSilentOwn(t *testing.T) {
	s := needSuite(t)
	for _, power := range silentPowers {
		for _, way := range []ownWay{ownAcquire, ownErase} {
			for _, typ := range bothTypes {
				if typ == cloudType && power.left == leftMaybeOff {
					continue // (it always says it)
				}
				t.Run(fmt.Sprintf("%s, %s, %s", power.name, way, typ), func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, ownSetup{way: way, typ: typ})
					silent := d.silence()
					ask()
					d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
					silent.Store(true)
					power.become(d)
					asked := d.asked()
					h := d.run("")
					left := power.left
					if left == leftMaybeOff && way != ownAcquire {
						left = leftUnknown
					}
					d.expectFailed(h, leftText(left))
					if off := left == leftOff; off != (h.Status.Power == v1alpha1.PowerOff) {
						t.Errorf("the host's power is %s", h.Status.Power)
					}
					if got := d.asked(); !slices.Equal(got, asked) {
						t.Errorf("the provider was asked for %q, before the cleanup for %q", got, asked)
					}
				})
			}
		}
	}
}

// TestLeftSilentWaited: a server that waited in the rescue system is started
// into a fresh one, and answers nothing since. Nobody starts its own system.
func TestLeftSilentWaited(t *testing.T) {
	s := needSuite(t)
	asks := map[string]func(*rescueHost){
		"a move": func(d *rescueHost) { d.move(v1alpha1.ThenWait) },
		"an install": func(d *rescueHost) {
			// (it starts a fresh one only where it does not get in to the one there)
			d.setKey(d.key.Namespace, false)
			d.installAgain()
		},
	}
	for _, power := range silentPowers {
		for name, ask := range asks {
			for _, typ := range bothTypes {
				if typ == cloudType && power.left == leftMaybeOff {
					continue
				}
				t.Run(fmt.Sprintf("%s, %s, %s", power.name, name, typ), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.withData()
					d.waiting()
					silent := d.silence()
					d.stopped, d.stopEffect, d.atEffect = false, fmt.Sprintf("reset %d", d.srv.Count("reset")+1), func() { silent.Store(true) }
					ask(d)
					d.until("the reset", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).ResetAt != nil && silent.Load() })
					power.become(d)
					h := d.run("")
					left := power.left
					if left == leftMaybeOff && d.action == v1alpha1.ActionInstall {
						left = leftUnknown
					}
					d.expectFailed(h, leftText(left))
					w := h.Status.Waiting
					runs, says := v1alpha1.WaitingRunsUnknown, "nothing answers there: look at it at its provider, and check again"
					if left == leftOff {
						runs, says = "", leftOffThere
					}
					if w.State != v1alpha1.WaitingNotThere || w.Runs != runs || w.WentOff != (left == leftOff) || w.Clean != nil || !strings.HasSuffix(w.Message, ", and "+says) {
						t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
					}
					if off := left == leftOff; off != (h.Status.Power == v1alpha1.PowerOff) {
						t.Errorf("the host's power is %s", h.Status.Power)
					}
				})
			}
		}
	}
}

// TestLeftOwed: the server's system takes no notice of the request to shut down
// for a while, and the reset that follows does nothing: the server still runs that
// system. It goes down in the cleanup, which starts it again.
func TestLeftOwed(t *testing.T) {
	s := needSuite(t)
	for i, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.ignoreButton(true)
			d.moveHard(thens[i], true)
			d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
			d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
			d.srv.PowerOff()
			h := d.run("")
			d.expectSwitched("press: running", "reset: running", "start: off")
			d.expectServer(installtest.SystemRunning)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, startedOwn) || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftUp)) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
		})
	}
}

// TestLeftOwedReset: the provider answers each reset with an error of its own, and
// the server answers nothing. Its system goes down late, as it was asked to: meshi
// starts it again, and does not go on waiting for what the reset did.
func TestLeftOwedReset(t *testing.T) {
	s := needSuite(t)
	for i, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.firewalled()
			d.ignoreButton(true)
			d.moveHard(thens[i], true)
			d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() && recordOf(h).Shut.Accepted })
			answer, resets := refusals["a gateway's 502"][typ], 0
			d.refuses = func(int) *fakeAnswer {
				call := d.calls[len(d.calls)-1]
				if !strings.HasPrefix(call, "POST /reset/") && !strings.HasSuffix(call, "/actions/reset") || d.srv.System() == installtest.SystemOff {
					return nil // (Robot has one path for the start, too)
				}
				resets++
				return &answer
			}
			d.until("the reset back", func(h *v1alpha1.MeshiHost) bool {
				back := recordOf(h).Back
				return back != nil && back.SentAt != nil && !back.Accepted && passed(back.SentAt, resetTakes, d.clock.Now())
			})
			d.srv.PowerOff()
			h := d.run("")
			d.expectSwitched("press: running", "start: off")
			d.expectServer(installtest.SystemRunning)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftQuiet)) || resets < 2 {
				t.Errorf("ended %s after %d resets: %s", op.State, resets, op.Message)
			}
		})
	}
}

// TestLeftNotTold: Robot does not say whether the server is on, takes each reset,
// and that does nothing to a server that is off. Nobody saw it start: meshi says
// that it may be off, and has a person look. Where something there refuses a
// connection the server is on, and was started.
func TestLeftNotTold(t *testing.T) {
	s := needSuite(t)
	notTold := func(d *rescueHost) { d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = true }) }
	for name, tc := range map[string]struct {
		off   bool
		allow func(*rescueHost)
	}{
		"it went down as it was asked to":                       {},
		"it was off before":                                     {off: true},
		"it was off before, and everything on its disks may go": {off: true, allow: func(d *rescueHost) { d.decideErase() }},
	} {
		for _, then := range thens {
			t.Run(name+", then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType, off: tc.off})
				if tc.allow != nil {
					tc.allow(d)
				}
				if tc.off {
					notTold(d)
				}
				d.moveHard(then, tc.allow == nil)
				if !tc.off {
					d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() && recordOf(h).Shut.Accepted })
					notTold(d)
				}
				h := d.run("")
				d.expectServer(installtest.SystemOff)
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftMaybeOff)) {
					t.Errorf("the provider was asked for %q; ended %s: %s", d.asked(), op.State, op.Message)
				}
			})
		}
	}
	for _, refuses := range []bool{true, false} {
		t.Run(fmt.Sprintf("back on its disks, and its system refuses connections: %t", refuses), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			why := syscall.EHOSTUNREACH
			if refuses {
				why = syscall.ECONNREFUSED
			}
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					if d.srv.System() == installtest.SystemRunning {
						return nil, dialError(network, why)
					}
					return way(ctx, network, addr)
				}
			})
			notTold(d)
			d.moveHard(v1alpha1.ThenBack, true)
			h := d.run("")
			d.expectSwitched("reset: running", "reset: rescue")
			want := leftText(leftMaybeOff)
			if refuses {
				want = leftText(leftQuiet)
			}
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.HasSuffix(op.Message, "; "+want) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
		})
	}
}
