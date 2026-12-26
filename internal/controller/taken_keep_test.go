// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The tests of taken_test.go for an install that keeps the data on a server that
// waits in the rescue system: it sends commands there that are not in the way of
// one another, but are where they come late. The disks that one process makes
// read-only for its jump stay so on a server that waits on, and what a late one
// makes writable again another one may be about to jump from.

// trace is what a process that woke up late may not change: what the host and its
// disks say, what the server saw, and what its rescue system and the ISP were asked.
type trace struct {
	Host, Disks          string
	Effects, Uses, Calls []string
}

func (d *rescueHost) trace() trace {
	d.t.Helper()
	d.mu.Lock()
	uses := slices.Clone(d.useCalls)
	d.mu.Unlock()
	return trace{Host: d.host().ResourceVersion, Disks: d.s.hostDisks(d.t, d.key).ResourceVersion, Effects: d.srv.Effects(), Uses: uses, Calls: d.changes()}
}

// pausedAtLogin is pausedAt for the first time that the host controller reaches
// for the server once there says so.
func (d *rescueHost) pausedAtLogin(there func() bool, meanwhile func()) *atomic.Bool {
	d.t.Helper()
	slept := new(atomic.Bool)
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !slept.Load() && there() && slept.CompareAndSwap(false, true) {
				paused := d.r
				d.restart()
				meanwhile()
				d.r = paused
			}
			return way(ctx, network, addr)
		}
	})
	return slept
}

// diesHolding has the host controller go on with an install until the disks are
// held in the rescue system, and die right before it records the jump.
func (d *rescueHost) diesHolding() {
	d.t.Helper()
	died := false
	d.atWrite = func(cp *rescueAcquisition) error {
		if died || cp.Rescue == nil || cp.Rescue.Step != install.StepLoadImage || !cp.Rescue.Started {
			return nil
		}
		died = true
		d.mu.Lock()
		defer d.mu.Unlock()
		d.cancel()
		return context.Canceled
	}
	d.until("the jump", func(*v1alpha1.MeshiHost) bool { return died })
	d.atWrite = nil
	if !d.holds() {
		d.t.Fatalf("the disks are not held right before the jump: %q", d.useCalls)
	}
}

// What the second controller does while the first one sleeps.
const (
	itEnds       = "it is cancelled"
	nextHolds    = "the next one holds the disks"
	nextInstalls = "the next one goes through"
)

// endsMeanwhile has the second controller end the install, as somebody cancelled
// it, and go on with the next one as how says, where the server still waits. req is
// the request of the last install.
func (d *rescueHost) endsMeanwhile(how string, decision *v1alpha1.DiskDecision) (req v1alpha1.OperationRequest) {
	d.t.Helper()
	d.inUseAt("")
	d.removeRequest()
	d.run("")
	d.once()
	if how == itEnds {
		return req
	}
	if h := d.host(); !v1alpha1.KeepsThere(h) {
		d.t.Fatalf("the server does not wait any more: %s; %+v", h.Status.LastOperation.Message, h.Status.Waiting)
	}
	d.clock.Add(time.Minute)
	req = d.keepAgain(decision)
	if how == nextHolds {
		d.diesHolding()
		return req
	}
	d.run("")
	d.once()
	return req
}

// expectLate checks that the first controller did nothing after it woke up, and
// that the server is as the second one left it; then the next install, if there is
// one, goes through.
func (d *rescueHost) expectLate(how string, req v1alpha1.OperationRequest, left trace, was *v1alpha1.HostWaiting, before *umpdisks.Survey, effects []string) {
	d.t.Helper()
	if got := d.trace(); !reflect.DeepEqual(got, left) {
		d.t.Errorf("the first controller did something after it woke up: %+v, before %+v", got, left)
	}
	if how == nextHolds {
		if !d.holds() {
			d.t.Errorf("the disks are not held any more: %q", d.useCalls)
		}
		d.run("")
	}
	h := d.settle()
	switch {
	case how != itEnds:
		d.expectKeptData(h, req, before)
		d.expectNewSystem(h, effects, fromThere...)
	case d.srv.System() == installtest.SystemRescue:
		d.expectStillWaits(h, was, before, effects)
	default:
		d.expectDataKept(before)
		d.expectNotHeld(h)
		d.expectTruth(h)
	}
	if got := d.trace(); how != nextHolds && !reflect.DeepEqual(got, left) {
		d.t.Errorf("the first controller did something later: %+v, before %+v", got, left)
	}
}

// TestTakenKeep: an install that keeps the data on a server that waits, whose first
// controller sleeps right before each of its writes up to the installer. The second
// one ends the install, and the next one has begun to jump, or went through, before
// the first one wakes up. That one sends nothing to the server and writes nothing.
func TestTakenKeep(t *testing.T) {
	s := needSuite(t)
	d, decision, _ := s.keepWaiting(t, robotType)
	d.install(decision)
	d.run(v1alpha1.StepRunInstaller)
	jump := 0
	for n, step := range d.writeSteps {
		if step == v1alpha1.StepLoadImage {
			jump = n + 1
		}
	}
	if jump < 6 || d.writes < jump+4 {
		t.Fatalf("the jump is recorded in write %d of %d", jump, d.writes)
	}
	for n := 1; n <= d.writes; n++ {
		for _, how := range []string{itEnds, nextHolds, nextInstalls} {
			if n > jump && how != itEnds {
				continue // (the server waits no more)
			}
			t.Run(fmt.Sprintf("%s before write %d", how, n), func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, robotType)
				was, effects := d.host().Status.Waiting, d.srv.Effects()
				var left trace
				var next v1alpha1.OperationRequest
				slept := d.pausedAt(n, func() {
					next = d.endsMeanwhile(how, decision)
					left = d.trace()
				})
				d.install(decision)
				d.until("", func(*v1alpha1.MeshiHost) bool { return *slept })
				if !*slept {
					t.Fatal("nobody took over")
				}
				d.expectLate(how, next, left, was, before, effects)
			})
		}
	}
}

// TestTakenHoldDisks: the first controller sleeps as it logs in to hold the disks
// once more, or to take back that they are held, after the jump did not go out or
// in the cleanup. It does neither when it wakes up: those that the next install
// holds stay so, and those of a server that waits on stay free.
func TestTakenHoldDisks(t *testing.T) {
	s := needSuite(t)
	mounted := []string{inspect.UseMount, "/dev/mapper/data-pg", "ext4", "/mnt"}
	inUse := func(d *rescueHost) { d.inUseAt(inspect.HoldDisksCommand, mounted) }
	cleansUp := func(_ *rescueHost, op *v1alpha1.OperationStatus, _ int) bool {
		return op.Cleanup != nil && op.Step == v1alpha1.StepLeaveRescue
	}
	asked := func(d *rescueHost, command string) bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return slices.Contains(d.useCalls, command)
	}
	for name, tc := range map[string]struct {
		meets func(d *rescueHost)
		// there says of a login whether it is that one, logins how many came
		// since the disks were released.
		there func(d *rescueHost, op *v1alpha1.OperationStatus, logins int) bool
	}{
		"to hold them once more, as the connection ended": {(*rescueHost).cutAtHold, func(_ *rescueHost, op *v1alpha1.OperationStatus, logins int) bool {
			// (one looks whether the server is there, and one is ump's)
			return op.Step == v1alpha1.StepLoadImage && logins == 3
		}},
		"to release them, as the jump did not go out": {inUse, func(d *rescueHost, _ *v1alpha1.OperationStatus, _ int) bool {
			return asked(d, inspect.HoldDisksCommand)
		}},
		"to release them in the cleanup":                 {inUse, cleansUp},
		"to release them in the cleanup after the check": {(*rescueHost).cancelledInCheck, cleansUp},
	} {
		for _, typ := range bothTypes {
			for _, how := range []string{itEnds, nextHolds, nextInstalls} {
				t.Run(fmt.Sprintf("%s, %s, %s", typ, name, how), func(t *testing.T) {
					t.Parallel()
					d, decision, before := s.keepWaiting(t, typ)
					was, effects := d.host().Status.Waiting, d.srv.Effects()
					var left trace
					var next v1alpha1.OperationRequest
					logins := 0
					slept := d.pausedAtLogin(func() bool {
						if asked(d, inspect.ReleaseDisksCommand) {
							logins++
						}
						return tc.there(d, d.host().Status.LastOperation, logins)
					}, func() {
						next = d.endsMeanwhile(how, decision)
						left = d.trace()
					})
					tc.meets(d)
					d.install(decision)
					d.until("", func(*v1alpha1.MeshiHost) bool { return slept.Load() })
					if !slept.Load() {
						t.Fatal("nobody took over")
					}
					d.expectLate(how, next, left, was, before, effects)
				})
			}
		}
	}
}

// cutAtHold has the connection end once as the disks are held: meshi does not hear
// that they are.
func (d *rescueHost) cutAtHold() {
	cut := new(atomic.Bool)
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			status, done := exec(c)
			if c.Line == inspect.HoldDisksCommand && cut.CompareAndSwap(false, true) {
				d.srv.Cut(0)
			}
			return status, done
		}
	})
}

// atHeld asks, at each login while the disks are held, whether the server refuses it:
// logins are counted from one.
func (d *rescueHost) atHeld(refuses func(login int32) bool) *atomic.Int32 {
	way, logins := d.dial, new(atomic.Int32)
	d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if d.holds() && refuses(logins.Add(1)) {
			return nil, dialError(network, syscall.ECONNREFUSED)
		}
		return way(ctx, network, addr)
	}
	d.restart()
	return logins
}

// cancelledInCheck has the connection end as the disks are held, the server refuse
// the next two logins, so that check is to look again where it is, and somebody
// cancel the install then.
func (d *rescueHost) cancelledInCheck() {
	d.cutAtHold()
	d.atHeld(func(login int32) bool { return login <= 2 })
	d.atWrite = func(rec *rescueAcquisition) error {
		if d.holds() && rec.Rescue == nil {
			d.atWrite = nil
			d.withdrawMeanwhile()
		}
		return nil
	}
}

// unread reads past the cache, and gets no answer to the next read of a host once
// lost says so.
type unread struct {
	client.Reader
	lost atomic.Bool
}

func (u *unread) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*v1alpha1.MeshiHost); ok && u.lost.CompareAndSwap(true, false) {
		return errLostAnswer
	}
	return u.Reader.Get(ctx, key, obj, opts...)
}

// TestHeldAsCheckEnds: the connection ends as the disks are held, and what takes that
// back does not go out: nobody could tell whether the install is still this process's,
// or the server let nobody in for a moment. It refuses the login after that too, so
// that check is to look again where the server is, and the install ends there, before
// it holds the disks once more. The cleanup takes back what holds them.
func TestHeldAsCheckEnds(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		unread  bool
		refused []int32 // the logins since the disks are held
	}{
		"the host could not be read": {true, []int32{2}},
		"the server let nobody in":   {false, []int32{1, 2}},
	} {
		for how, ends := range map[string]func(*rescueHost){
			"it is cancelled":  (*rescueHost).removeRequestOf,
			"check refuses it": func(d *rescueHost) { d.setClean(nil) },
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, robotType)
				effects, reader := d.srv.Effects(), &unread{Reader: d.s.c}
				logins := d.atHeld(func(login int32) bool {
					reader.lost.Store(tc.unread && login == 1)
					return slices.Contains(tc.refused, login)
				})
				d.r.APIReader = reader
				d.cutAtHold()
				d.install(decision)
				h := d.until("check looks again", func(h *v1alpha1.MeshiHost) bool {
					return logins.Load() > 0 && h.Status.LastOperation.Step == v1alpha1.StepCheck
				})
				if got := logins.Load(); got != 2 || !d.holds() || h.Status.LastOperation.Cleanup != nil {
					t.Fatalf("after %d logins, the disks held: %t (%q): %+v", got, d.holds(), d.useCalls, h.Status.LastOperation)
				}
				ends(d)
				was := d.host().Status.Waiting
				h = d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectStillWaits(h, was, before, effects)
				if want := []string{inspect.DiskUseCommand, inspect.HoldDisksCommand, inspect.ReleaseDisksCommand}; !slices.Equal(d.useCalls, want) {
					t.Errorf("the rescue system was asked %q, want %q", d.useCalls, want)
				}
			})
		}
	}
}

// keepEnds are ways in which an install that keeps the data ends on a server that
// was left in the rescue system, with a word on what is where.
func keepEnds(t *testing.T) map[string]func(d *rescueHost) {
	out := map[string]func(d *rescueHost){
		"not unmounted cleanly, at the look": func(d *rescueHost) {
			d.inUseAt(inspect.DiskUseCommand, uncleanOf(t, d.srv.Disks(), "system/root"))
		},
		"not unmounted cleanly, in the plan":                 warnsOfRoot,
		"not unmounted cleanly, and the plan is another one": warnsAndFormatsMore,
		"in use, at the look": func(d *rescueHost) {
			d.inUseAt(inspect.DiskUseCommand, []string{inspect.UseMount, "/dev/mapper/data-pg", "ext4", "/mnt"})
		},
		"in use, before the jump": func(d *rescueHost) {
			d.inUseAt(inspect.HoldDisksCommand, []string{inspect.UseMount, "/dev/mapper/data-pg", "ext4", "/mnt"})
		},
		"ump's entry script fails": entryEnds(installtest.Fail),
	}
	for _, tc := range keepEndsThere {
		switch tc.name {
		case "a system that takes no SSH connection", "meshi has no network":
			// (these end as others here do, after many looks)
		default:
			out[tc.name] = tc.meanwhile
		}
	}
	return out
}

// endOf is what an install left: how it ended, and what the host says of the server.
func endOf(h *v1alpha1.MeshiHost) string {
	op, w := h.Status.LastOperation, h.Status.Waiting
	return fmt.Sprintf("%s: %s; the host says %s %s %q, clean %s", op.State, op.Message, w.State, w.Runs, w.Message, cleanWord(w.Clean))
}

// TestTakenKeepEnds: each way in which such an install ends, taken over right before
// each write of the first controller by one that brings it to its end, which is that
// of an install with one controller, as is what the host says of the server then; or,
// where the old system's file systems were not unmounted cleanly, by one that ends
// it as somebody cancelled it. The first controller writes nothing over that.
func TestTakenKeepEnds(t *testing.T) {
	s := needSuite(t)
	for name, meets := range keepEnds(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision, *umpdisks.Survey) {
				d, decision, before := s.keepWaiting(t, robotType)
				meets(d)
				return d, decision, before
			}
			alone, decision, _ := start(t)
			first := alone.writes
			alone.keepAgain(decision)
			want := endOf(alone.run(""))
			if !strings.HasPrefix(want, "Failed: ") || strings.HasPrefix(name, "not unmounted cleanly") && !strings.HasSuffix(want, ", clean false") {
				t.Fatalf("with one controller: %s", want)
			}
			hows := []string{"it goes on"}
			if strings.HasPrefix(name, "not unmounted cleanly") {
				hows = append(hows, itEnds) // (these have writes of their own)
			}
			for i := range len(hows) * (alone.writes - first) {
				n, how, ends := i/len(hows)+1, hows[i%len(hows)], 1
				if n == 1 && how == itEnds {
					ends = 0 // (it did not begin)
				}
				t.Run(fmt.Sprintf("%s before write %d", how, n), func(t *testing.T) {
					t.Parallel()
					d, decision, before := start(t)
					audited := len(d.audit.Events())
					var left trace
					slept := d.pausedAt(n, func() {
						if how == itEnds {
							d.endsMeanwhile(how, decision)
						} else {
							d.run("")
							d.once()
						}
						left = d.trace()
					})
					req := d.keepAgain(decision)
					d.run("")
					h := d.settle()
					if !*slept {
						t.Fatal("nobody took over")
					}
					if got := d.trace(); !reflect.DeepEqual(got, left) {
						t.Errorf("the first controller did something after it woke up: %+v, before %+v", got, left)
					}
					// (a comparison that is kept is not made again: the decision
					// says what changed)
					got, kept := endOf(h), "the disks changed since anna decided: the installer would format /dev/data/pg"
					if _, says, _ := strings.Cut(got, "; cleanup: done; "); strings.Contains(got, kept) && strings.HasSuffix(want, says) {
						got = want
					}
					expectUncleanSaid(t, h)
					if (h.Status.LastOperation.ID == req.ID) != (ends == 1) || how != itEnds && got != want {
						t.Errorf("it ended %s, want %s", got, want)
					}
					if got := d.audit.Events()[audited:]; len(got) != ends {
						t.Errorf("audit events %+v, want %d", got, ends)
					}
					d.expectDataKept(before)
					d.expectNotHeld(h)
					if d.holds() {
						t.Errorf("the disks are held: %q", d.useCalls)
					}
				})
			}
		})
	}
}

// unanswered says whether an install that ended with this message did so for a write
// without an answer: that of a record, or of the hold.
func unanswered(message string) bool {
	return strings.Contains(message, "recording the start of ") || strings.Contains(message, "holding the host failed: ")
}

// TestLostAnswersKeep: the same ways, with one controller. Each of its writes may
// be stored without an answer. The install ends all the same; what it says of a file
// system that was not unmounted cleanly, the host says too; and nothing holds the
// disks.
func TestLostAnswersKeep(t *testing.T) {
	s := needSuite(t)
	for name, meets := range keepEnds(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := func(t *testing.T, n int) (string, int) {
				d, decision, before := s.keepWaiting(t, robotType)
				meets(d)
				was := d.host().Status.Waiting
				writes := d.losesAnswer(n)
				d.looked = func() {
					if of := d.r.Options.asides.of; len(of) > 0 {
						t.Fatalf("the controller leaves its own operation alone: %+v", of)
					}
				}
				d.keepAgain(decision)
				h := d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || op.Cleanup == nil {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if strings.Contains(op.Message, "cleanly before it was moved") && cleanWord(h.Status.Waiting.Clean) == "true" {
					t.Errorf("ended: %s; and the host says %+v", op.Message, h.Status.Waiting)
				}
				expectUncleanSaid(t, h)
				if !reflect.DeepEqual(h.Status.Waiting, was) || !unanswered(op.Message) {
					d.expectTruth(h) // (else it ended before it looked)
				}
				d.expectDataKept(before)
				d.expectNotHeld(h)
				if d.holds() {
					t.Errorf("the disks are held: %q", d.useCalls)
				}
				return endOf(h), *writes
			}
			want, writes := run(t, 0)
			for n := 1; n <= writes; n++ {
				t.Run(fmt.Sprintf("write %d", n), func(t *testing.T) {
					t.Parallel()
					if got, _ := run(t, n); got != want && !unanswered(got) {
						t.Errorf("it ended %s, want %s", got, want)
					}
				})
			}
		})
	}
}
