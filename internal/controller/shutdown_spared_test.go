// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of a server on which another system runs than an operation expects:
// its own, where meshi does not reach that, or one that started since the
// operation looked. A system on its disks is not cut off there either.

// firewalled has the system on the server's disks answer nothing that meshi
// sends, as behind a firewall that lets SSH in from elsewhere; a rescue system
// answers. The switch opens it.
func (d *rescueHost) firewalled() *atomic.Bool {
	d.t.Helper()
	var open atomic.Bool
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !open.Load() && d.srv.System() == installtest.SystemRunning {
				return nil, dialError(network, syscall.EHOSTUNREACH)
			}
			return way(ctx, network, addr)
		}
	})
	return &open
}

// withData has the look in the rescue system find an old system on the disks.
func (d *rescueHost) withData() {
	recording := inspecttest.DisksOldSystem
	d.disks = &recording
}

// asked are the requests that switched the server, as expectSwitched has them.
func (d *rescueHost) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.switched)
}

// disksFirst has the server's firmware start its disks also where a rescue
// system is armed.
func disksFirst(o *installtest.Options) { o.RescueDoesNotStart = true }

// TestShutDownFirewalled: the server's own system starts in place of the rescue
// system, and meshi does not reach it. The cleanup cannot tell it from a server
// that hangs: it asks what runs there to shut down once more, and starts the
// server, or leaves it on. It resets it only where the operation may.
func TestShutDownFirewalled(t *testing.T) {
	s := needSuite(t)
	first := []string{"press: running", "start: off"}
	failed := "enter-rescue of acquire-rescue failed: the rescue system did not let meshi in within 15m0s of the server's start: "
	for _, tc := range []struct {
		name string
		host func(*v1alpha1.MeshiHost)
		// hard allows the reset, off has the server be off before, cancelled ends
		// the operation as the server starts, and ignores has its system take no
		// notice of the request that the cleanup sends. lost has a gateway answer
		// that one with an error, and nothing come of it. answers has its system
		// answer meshi until the server starts.
		hard, off, cancelled, ignores, lost, answers bool
		want                                         []string
		left                                         string
	}{
		{name: "it shuts down", want: append(slices.Clone(first), first...), left: leftQuiet},
		{name: "cancelled", cancelled: true, want: append(slices.Clone(first), first...), left: leftQuiet},
		{name: "it ignores the shutdown", ignores: true, want: append(slices.Clone(first), "press: running"), left: leftSilent},
		{name: "the request gets lost", lost: true, want: append(slices.Clone(first), first...), left: leftQuiet},
		{name: "with hard", hard: true, want: append(slices.Clone(first), "reset: running"), left: leftQuiet},
		{name: "its disks were empty", host: blank, want: []string{"reset: running", "reset: running"}, left: leftQuiet},
		{name: "its disks were empty, and a system answered before", host: blank, answers: true, want: append(slices.Clone(first), first...), left: leftQuiet},
		{name: "off before", off: true, want: []string{"start: off", "press: running"}},
		{name: "off before, and it ignores the shutdown", off: true, ignores: true, want: []string{"start: off", "press: running"}, left: leftOnUnseen},
		{name: "off before, and it ignores the shutdown, with hard", hard: true, off: true, ignores: true, want: []string{"start: off", "press: running", "cut: running"}},
	} {
		for i, then := range thens {
			for _, typ := range bothTypes {
				if tc.name != "it shuts down" && typ != bothTypes[i] {
					continue
				}
				t.Run(fmt.Sprintf("%s, %s, then %s", tc.name, typ, then), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ, off: tc.off, host: tc.host, machine: disksFirst})
					d.firewalled().Store(tc.answers)
					d.moveHard(then, tc.hard)
					d.until("the shutdown", func(*v1alpha1.MeshiHost) bool { return len(d.asked()) > 0 })
					d.firewalled()
					d.until("the start", func(*v1alpha1.MeshiHost) bool {
						asked := d.asked()
						return !strings.HasPrefix(asked[len(asked)-1], pressed)
					})
					begins := failed
					if tc.cancelled {
						d.removeRequest()
						begins = "cancelled: "
					}
					d.ignoreButton(tc.ignores)
					lost := false
					if tc.lost {
						answer := refusals["a gateway's 502"][typ]
						d.refuses = func(int) *fakeAnswer {
							if lost || !strings.HasPrefix(d.calls[len(d.calls)-1], http.MethodPost) {
								return nil
							}
							lost = true
							return &answer
						}
					}
					h := d.run("")
					if lost != tc.lost {
						t.Error("no request got lost")
					}
					d.expectSwitched(tc.want...)
					ends := "; cleanup: done"
					if tc.left != "" {
						ends += "; " + leftText(tc.left)
					}
					if tc.host != nil && !tc.answers {
						begins = strings.Replace(begins, "start: ", "reset: ", 1)
					}
					if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, begins) || !strings.HasSuffix(op.Message, ends) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					if tc.off && tc.left == "" {
						d.expectServer(installtest.SystemOff)
					} else {
						d.expectServer(installtest.SystemRunning)
					}
				})
			}
		}
	}
}

// TestShutDownSilentSince: the rescue system let meshi in, and the server restarts
// from its disks after that, where its own system answers meshi nothing. It is no
// server that hangs in the rescue system, as far as meshi can tell: it asks what
// runs there to shut down, once, and resets it only where the operation may.
func TestShutDownSilentSince(t *testing.T) {
	s := needSuite(t)
	went := []string{"press: running", "start: off"}
	for _, tc := range []struct {
		name               string
		hard, off, ignores bool
		// then follows what brought the server into the rescue system.
		then []string
		left string
	}{
		{name: "it shuts down", then: went, left: leftQuiet},
		{name: "it ignores the shutdown", ignores: true, then: went[:1], left: leftSilent},
		{name: "with hard", hard: true, then: []string{"reset: running"}, left: leftQuiet},
		{name: "off before", off: true, then: went[:1]},
		{name: "off before, and it ignores the shutdown", off: true, ignores: true, then: went[:1], left: leftOnUnseen},
	} {
		for i, step := range []string{v1alpha1.StepCollect, v1alpha1.StepLeaveRescue} {
			for j, then := range thens {
				typ := bothTypes[(i+j)%2]
				t.Run(fmt.Sprintf("%s, since %s, %s, then %s", tc.name, step, typ, then), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ, off: tc.off})
					d.withData()
					d.firewalled()
					d.moveHard(then, tc.hard)
					d.run(step)
					d.ignoreButton(tc.ignores)
					restarts := func() {
						d.srv.Reset()
						d.awaitBoot()
						d.expectServer(installtest.SystemRunning)
					}
					var h *v1alpha1.MeshiHost
					if step == v1alpha1.StepCollect {
						restarts()
						h = d.run("")
					} else {
						h = d.during(restarts)
					}
					want := went
					if tc.off {
						want = went[1:]
					}
					d.expectSwitched(append(slices.Clone(want), tc.then...)...)
					op := h.Status.LastOperation
					if back := then == v1alpha1.ThenBack && step == v1alpha1.StepLeaveRescue; (op.State == v1alpha1.OperationSucceeded) != back {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					runs, left := installtest.SystemRunning, "; "+leftText(tc.left)
					if tc.off && tc.left == "" {
						runs, left = installtest.SystemOff, ""
					}
					if !strings.HasSuffix(op.Message, left) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					d.expectServer(runs)
				})
			}
		}
	}
}

// TestShutDownFirewalledUnknown: the same at a provider that does not say any
// more whether the server is on: it is asked for a while, and nothing is sent.
func TestShutDownFirewalledUnknown(t *testing.T) {
	s := needSuite(t)
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("told again: %t", again), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, machine: disksFirst})
			d.firewalled()
			d.move(v1alpha1.ThenWait)
			d.until("the start", func(*v1alpha1.MeshiHost) bool { return slices.Contains(d.asked(), "start: off") })
			tells := func(says bool) { d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = !says }) }
			tells(false)
			told := false
			h := d.until("", func(h *v1alpha1.MeshiHost) bool {
				if back := recordOf(h).Back; again && !told && back != nil && back.Quiet.lasted(backLimit+time.Minute) {
					told = true
					tells(true)
				}
				return false
			})
			want, left := []string{"press: running", "start: off"}, leftMaybeOff
			if again {
				want, left = append(want, want...), leftQuiet
			}
			d.expectSwitched(want...)
			if op := h.Status.LastOperation; !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(left)) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectServer(installtest.SystemRunning)
		})
	}
}

// restartsOnce is a server that restarts by itself, into the rescue system that is
// armed.
func (d *rescueHost) restartsOnce() {
	d.t.Helper()
	d.srv.Reset()
	d.awaitBoot()
	if ran := d.srv.System(); ran != installtest.SystemRescue {
		d.t.Errorf("it restarted into %s", ran)
	}
}

// restartsTwice is one that restarts once more after that, from its disks.
func (d *rescueHost) restartsTwice() {
	d.t.Helper()
	d.restartsOnce()
	d.srv.Reset()
	d.awaitBoot()
	if ran := d.srv.System(); ran != installtest.SystemRunning {
		d.t.Errorf("it restarted into %s", ran)
	}
}

// during has the provider take no requests for 20 minutes from now on, and
// calls do in the middle of that; it returns the host at the operation's end.
func (d *rescueHost) during(do func()) *v1alpha1.MeshiHost {
	begun, limit, done := d.clock.Now(), refusals[itsLimit][d.typ], false
	d.refuses = func(int) *fakeAnswer {
		if d.clock.Now().Sub(begun) < 20*time.Minute {
			return &limit
		}
		return nil
	}
	return d.until("", func(*v1alpha1.MeshiHost) bool {
		if !done && d.clock.Now().Sub(begun) > 10*time.Minute {
			done = true
			do()
		}
		return false
	})
}

// TestShutDownStartedSince: the server restarts between the arming and the
// request to shut down, or between the look that found nothing to shut down and
// the reset. In the armed rescue system it is left. Its own system is asked to
// shut down first, and the rescue system is armed anew: the start before used the
// arming up, whether meshi knows that system or not.
func TestShutDownStartedSince(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name, step string
		waits      bool
		does       func(*rescueHost)
		own        bool
		// silent has its own system answer nothing that meshi sends.
		silent bool
	}{
		{name: "into the rescue system before the shutdown", step: v1alpha1.StepShutDown, does: (*rescueHost).restartsOnce},
		{name: "it waits, into the rescue system before the shutdown", step: v1alpha1.StepShutDown, waits: true, does: (*rescueHost).restartsOnce},
		{name: "it waits, into the rescue system before the reset", step: v1alpha1.StepEnterRescue, waits: true, does: (*rescueHost).restartsOnce},
		{name: "it waits, from its disks before the shutdown", step: v1alpha1.StepShutDown, waits: true, does: (*rescueHost).restartsTwice, own: true},
		{name: "it waits, from its disks before the reset", step: v1alpha1.StepEnterRescue, waits: true, does: (*rescueHost).restartsTwice, own: true},
		{name: "from its disks before the shutdown", step: v1alpha1.StepShutDown, does: (*rescueHost).restartsTwice, own: true},
		{name: "silent, from its disks before the shutdown", step: v1alpha1.StepShutDown, does: (*rescueHost).restartsTwice, own: true, silent: true},
		{name: "it waits, silent, from its disks before the shutdown", step: v1alpha1.StepShutDown, waits: true, does: (*rescueHost).restartsTwice, own: true, silent: true},
	} {
		for _, typ := range bothTypes {
			for _, then := range thens {
				t.Run(fmt.Sprintf("%s, %s, then %s", tc.name, typ, then), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.withData()
					if tc.silent {
						d.firewalled()
					}
					if tc.waits {
						d.waiting()
					}
					arms := d.srv.Count("arm")
					d.move(then)
					d.run(tc.step)
					h := d.during(func() { tc.does(d) })
					if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
						t.Fatalf("ended %s: %s", op.State, op.Message)
					}
					var want []string
					if tc.own {
						want = []string{"press: running", "start: off"}
					}
					// of a silent system on one that waited, nobody knows which it was
					known := (tc.waits || tc.own) && !(tc.waits && tc.silent)
					if then == v1alpha1.ThenBack {
						want = append(want, "reset: rescue")
					} else if w := h.Status.Waiting; cleanWord(w.Clean) != map[bool]string{true: "true", false: "unknown"}[known] ||
						(tc.waits || tc.own) && !tc.silent && !sameStrings(w.OwnKeys, d.ownKeys()) {
						t.Errorf("the host says %+v", w)
					}
					d.expectSwitched(want...)
					if n := d.srv.Count("arm") - arms; n != map[bool]int{true: 2, false: 1}[tc.own] {
						t.Errorf("the rescue system was armed %d times", n)
					}
				})
			}
		}
	}
}

// TestShutDownStartedCancelled: the server restarts, or is switched on, between the
// arming and the request to shut down, into the armed rescue system. meshi finds it
// there, and somebody cancels right then. The cleanup brings the server back all the
// same, and what the operation and the host say of it is so.
func TestShutDownStartedCancelled(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name       string
		off, waits bool
		sends      []string
		runs, left string
	}{
		{name: "it was in use", sends: []string{"reset: rescue"}, runs: installtest.SystemRunning},
		{name: "it was off", off: true, sends: []string{"cut: rescue"}, runs: installtest.SystemOff},
		{name: "it waits", waits: true, runs: installtest.SystemRescue, left: "; the server was left in the rescue system, and not started from its disks"},
	} {
		for _, typ := range bothTypes {
			for _, then := range thens {
				t.Run(fmt.Sprintf("%s, %s, then %s", tc.name, typ, then), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ, off: tc.off})
					if tc.waits {
						d.waiting()
					}
					req := d.move(then)
					d.run(v1alpha1.StepShutDown)
					if tc.off {
						d.srv.PowerOn()
						d.awaitBoot()
					} else {
						d.restartsOnce()
					}
					d.run(v1alpha1.StepEnterRescue)
					d.removeRequest()
					h := d.run("")
					d.awaitBoot()
					if ran := d.srv.System(); ran != tc.runs || d.srv.Armed() {
						t.Errorf("the server runs %s, its rescue system armed: %t: %v", ran, d.srv.Armed(), d.srv.Effects())
					}
					d.expectSwitched(tc.sends...)
					d.expectEnd(h, req, v1alpha1.OperationFailed, "cancelled: the request was removed while acquire-rescue ran; cleanup: done"+tc.left, audit.OperationCancelled, "done")
					if w := h.Status.Waiting; tc.waits && (w.Runs != v1alpha1.WaitingRunsRescue || !slices.ContainsFunc(d.srv.HostKeys(tc.runs), func(k ssh.PublicKey) bool { return hostKeyLine(k) == w.HostKey })) {
						t.Errorf("the host says %+v", w)
					}
				})
			}
		}
	}
}

// TestShutDownOffSince: a server waits in the rescue system, and a move from there
// arms a fresh one. Before the request to shut down, or before the reset, somebody
// restarts the server into that one, restarts it again, from its disks, and cuts its
// power. meshi sees only that it is off. It starts the server, and does not say that
// its own system shut down.
func TestShutDownOffSince(t *testing.T) {
	s := needSuite(t)
	for _, step := range []string{v1alpha1.StepShutDown, v1alpha1.StepEnterRescue} {
		for _, typ := range bothTypes {
			t.Run(fmt.Sprintf("%s, before %s", typ, step), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.withData()
				d.waiting()
				d.move(v1alpha1.ThenWait)
				d.run(step)
				h := d.during(func() {
					d.restartsTwice()
					d.srv.PowerOff()
				})
				d.expectSwitched("start: off")
				if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingReady || w.Clean != nil || !sameStrings(w.OwnKeys, d.ownKeys()) {
					t.Errorf("ended %s: %s; the host says %+v, clean: %s", op.State, op.Message, w, cleanWord(w.Clean))
				}
			})
		}
	}
}

// TestShutDownStranger: a server is asked to shut down, and somebody restarts it at
// the provider, into the rescue system that is armed. That one refuses the account's
// key, and the provider does not say which host key it has: meshi sees only that it
// is none of the server's own system. The operation and the host say that, and not
// that the server did not go off, whether its own system had answered or not.
func TestShutDownStranger(t *testing.T) {
	s := needSuite(t)
	for _, silent := range []bool{false, true} {
		for _, then := range thens {
			t.Run(fmt.Sprintf("its own system was silent: %t, then %s", silent, then), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: cloudType})
				d.withData()
				d.waiting()
				d.move(v1alpha1.ThenBack)
				if h := d.run(""); h.Status.Waiting.Runs != "" || d.srv.System() != installtest.SystemRunning {
					t.Fatalf("the server runs %s, and the host says %+v", d.srv.System(), h.Status.Waiting)
				}
				if silent {
					d.firewalled()
				}
				d.ignoreButton(true)
				d.locksOut()
				d.move(then)
				h := d.sincePress(time.Minute, d.restartsOnce)
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftOther)) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if w := h.Status.Waiting; w.Runs != v1alpha1.WaitingRunsLeaving || !strings.Contains(w.Message, "it runs a system that meshi does not know") {
					t.Errorf("the host says %+v", w)
				}
				if ran := d.srv.System(); ran != installtest.SystemRescue || d.srv.Armed() {
					t.Errorf("the server runs %s, its rescue system armed: %t: %v", ran, d.srv.Armed(), d.srv.Effects())
				}
			})
		}
	}
}

// TestShutDownStrangerCut: the same, and whoever asked for the operation allowed the
// reset. What it cuts off after 5 minutes is not the system that was asked to shut
// down: nobody knows whether that did, and nothing says that it was cut off.
func TestShutDownStrangerCut(t *testing.T) {
	s := needSuite(t)
	for _, silent := range []bool{false, true} {
		for _, then := range thens {
			t.Run(fmt.Sprintf("its own system was silent: %t, then %s", silent, then), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: cloudType})
				if silent {
					d.firewalled()
				}
				d.ignoreButton(true)
				d.locksOut()
				d.moveHard(then, true)
				h := d.sincePress(time.Minute, d.restartsOnce)
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				if e := d.audit.Events()[0]; e.Details["hard"] != "true" || e.Details["clean"] != "" {
					t.Errorf("the audit log says %v", e.Details)
				}
				want := []string{"press: running", "reset: rescue"}
				if then == v1alpha1.ThenBack {
					want = append(want, "reset: rescue")
				} else if w := h.Status.Waiting; w.State != v1alpha1.WaitingReady || w.Clean != nil {
					t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
				}
				d.expectSwitched(want...)
			})
		}
	}
}

// TestShutDownDisarmed: the server's system takes a while to go down, and the
// rescue system is not armed any more by then. The provider is asked for that
// once, right before the start, and not at all where the arming is young.
func TestShutDownDisarmed(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name     string
		takes    time.Duration
		disarmed bool
		// asks is how often the provider is asked then whether the rescue system is
		// armed: ump's library asks before it arms anything, too.
		asks int
	}{
		{"at once", time.Minute, false, 0},
		{"after a while", 6 * time.Minute, false, 1},
		{"after a while, and it is armed no more", 6 * time.Minute, true, 2},
	} {
		for i, typ := range bothTypes {
			t.Run(fmt.Sprintf("%s, %s", tc.name, typ), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.ignoreButton(true)
				d.move(thens[i])
				asks := func() (n int) {
					d.mu.Lock()
					defer d.mu.Unlock()
					for _, call := range d.calls {
						if call == fmt.Sprintf("GET /boot/%d/rescue", d.server) {
							n++
						}
					}
					return n
				}
				d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
				arms, asked, done := d.srv.Count("arm"), asks(), false
				d.until("the rescue system", func(h *v1alpha1.MeshiHost) bool {
					if !done && passed(recordOf(h).Shut.PressedAt, tc.takes, d.clock.Now()) {
						done = true
						if tc.disarmed {
							d.srv.Disarm()
						}
						d.srv.PowerOff()
					}
					return h.Status.LastOperation.Step == v1alpha1.StepCollect
				})
				if n := d.srv.Count("arm") - arms; (n == 1) != tc.disarmed {
					t.Errorf("the rescue system was armed %d times more", n)
				}
				// (Hetzner Cloud says it with everything else of a server)
				if n := asks() - asked; typ == robotType && n != tc.asks {
					t.Errorf("the provider was asked %d times whether the rescue system is armed, want %d", n, tc.asks)
				}
				if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if got := d.asked(); !slices.Equal(got[:2], []string{"press: running", "start: off"}) {
					t.Errorf("the provider was asked for %q", got)
				}
			})
		}
	}
}

// TestShutDownPressFails: the provider answers the request to shut down with an
// error of its own, and carries it out all the same, or does not. It is no
// refusal: the server does not stay off, and is asked once more where it runs on.
func TestShutDownPressFails(t *testing.T) {
	s := needSuite(t)
	codes := map[v1alpha1.ProviderType]string{robotType: "RESET_FAILED", cloudType: "server_error"}
	for i, status := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable} {
		for j, typ := range bothTypes {
			for _, works := range []bool{true, false} {
				for _, cancelled := range []bool{false, true} {
					then := thens[(i+j)%2]
					t.Run(fmt.Sprintf("%s, %d, it works: %t, cancelled: %t, then %s", typ, status, works, cancelled, then), func(t *testing.T) {
						t.Parallel()
						d := s.rescueHost(t, rescueSetup{typ: typ})
						d.move(then)
						d.run(v1alpha1.StepShutDown)
						var failed atomic.Bool
						d.refuses = func(int) *fakeAnswer {
							if failed.Load() || !strings.HasPrefix(d.calls[len(d.calls)-1], http.MethodPost) {
								return nil
							}
							failed.Store(true)
							if works {
								d.beside(d.srv.PowerOff)
							}
							return &fakeAnswer{status, codes[typ]}
						}
						if cancelled {
							d.until("the request to shut down", func(*v1alpha1.MeshiHost) bool { return failed.Load() })
							d.removeRequest()
						}
						h := d.run("")
						op := h.Status.LastOperation
						if want := map[bool]v1alpha1.OperationState{false: v1alpha1.OperationSucceeded, true: v1alpha1.OperationFailed}[cancelled]; op.State != want {
							t.Errorf("ended %s: %s", op.State, op.Message)
						}
						if d.srv.System() == installtest.SystemOff {
							t.Errorf("the server is off: %s", op.Message)
						}
						// (one that failed is not in asked)
						if !cancelled && slices.Contains(d.asked(), "press: running") == works {
							t.Errorf("the provider was asked for %q", d.asked())
						}
						d.expectNoCut()
					})
				}
			}
		}
	}
}

// TestShutDownNeverTaken: the provider answers each request to shut down with an
// error of its own, and does nothing. The operation says so at its end, and not
// only that the server still runs.
func TestShutDownNeverTaken(t *testing.T) {
	s := needSuite(t)
	codes := map[v1alpha1.ProviderType]string{robotType: "RESET_FAILED", cloudType: "server_error"}
	const no = "the provider did not say that it took the request to shut down ("
	for _, typ := range bothTypes {
		// begin has the provider answer so from now on; the second answer is a
		// refusal where refused is set.
		begin := func(d *rescueHost, refused bool) {
			n := 0
			d.refuses = func(int) *fakeAnswer {
				if call := d.calls[len(d.calls)-1]; !strings.HasPrefix(call, "POST /reset/") && !strings.HasSuffix(call, "/actions/shutdown") {
					return nil
				}
				if n++; n > 1 && refused {
					answer := refusals["no"][typ]
					return &answer
				}
				return &fakeAnswer{http.StatusInternalServerError, codes[typ]}
			}
		}
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the second is refused: %t", typ, refused), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.move(v1alpha1.ThenWait)
				d.run(v1alpha1.StepShutDown)
				begin(d, refused)
				op := d.run("").Status.LastOperation
				said := codes[typ]
				if refused {
					said = refusals["no"][typ].code
				}
				if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "node-1 was asked to shut down, but "+no) || !strings.Contains(op.Message, said) ||
					!strings.Contains(op.Message, "): it still ran 15 minutes later. Shut it down yourself and ") || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftStays)) || strings.Count(op.Message, said) != 1 {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectSwitched()
			})
		}
		t.Run(string(typ)+", cancelled", func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.move(v1alpha1.ThenWait)
			d.run(v1alpha1.StepShutDown)
			begin(d, false)
			d.until("the answer", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).Shut.Answer != "" })
			d.removeRequest()
			op := d.run("").Status.LastOperation
			if !strings.HasPrefix(op.Message, "cancelled: ") || !strings.Contains(op.Message, "; cleanup: done; "+leftText(leftStays)+"; "+no) || strings.Count(op.Message, codes[typ]) != 1 {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
		})
		t.Run(string(typ)+", of a server that answers nothing after its start", func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ, machine: disksFirst})
			d.firewalled()
			d.move(v1alpha1.ThenWait)
			d.until("the start", func(*v1alpha1.MeshiHost) bool { return slices.Contains(d.asked(), "start: off") })
			begin(d, false)
			op := d.run("").Status.LastOperation
			if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "; cleanup: done; "+leftText(leftSilent)+"; "+no) || strings.Count(op.Message, codes[typ]) != 1 {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectSwitched("press: running", "start: off")
		})
	}
}

// listed has the account's listing come by, which says whether the server is on.
func (d *rescueHost) listed() *v1alpha1.MeshiHost {
	d.t.Helper()
	d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = ptrTime(d.clock.Now()) }) // (no refresh follows)
	var acct v1alpha1.MeshiAccount
	ctx, h := context.Background(), d.host()
	if err := d.s.c.Get(ctx, types.NamespacedName{Namespace: d.key.Namespace, Name: h.Spec.AccountRef.Name}, &acct); err != nil {
		d.t.Fatal(err)
	}
	r := &AccountReconciler{Client: d.s.c, APIReader: d.s.c, Scheme: d.s.c.Scheme(), Recorder: d.events, Options: d.r.Options}
	m := provider.Machine{ID: h.Spec.ServerID, Name: h.Status.Provider.ServerName, IPv4: d.address, Status: map[bool]string{true: "off", false: "running"}[d.srv.System() == installtest.SystemOff]}
	if err := r.updateHost(ctx, &acct, h, m, d.clock.Now()); err != nil {
		d.t.Fatal(err)
	}
	return d.host()
}

// expectNoCut checks that the system on the server's disks was only ever asked
// to shut down.
func (d *rescueHost) expectNoCut() {
	d.t.Helper()
	for _, sent := range d.asked() {
		if strings.HasSuffix(sent, ": "+installtest.SystemRunning) && !strings.HasPrefix(sent, pressed) {
			d.t.Errorf("the provider was asked for %q", d.asked())
			return
		}
	}
}

// TestShutDownPowerUnknownOnce: the provider says at the check that the server is
// on, and not whether it is as its system is to be shut down: it may be going
// down. It is asked again for 5 minutes, whatever the operation may do.
func TestShutDownPowerUnknownOnce(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// tells is after how long the provider says again how the server is, off
		// that this is off then.
		tells time.Duration
		hard  bool
		off   bool
		want  []string
		clean string
		fails string
	}{
		{name: "for two minutes", tells: 2 * time.Minute, want: []string{"press: running", "start: off"}, clean: "true"},
		{name: "for two minutes, with hard", tells: 2 * time.Minute, hard: true, want: []string{"press: running", "start: off"}, clean: "true"},
		// (nobody knows how it went off)
		{name: "until it is off, with hard", tells: 2 * time.Minute, hard: true, off: true, want: []string{"start: off"}, clean: "unknown"},
		{name: "to the end, with hard", hard: true, want: []string{"reset: running"}, clean: "false"},
		{name: "to the end", fails: "it was not asked to, and runs on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.moveHard(v1alpha1.ThenWait, tc.hard)
			d.run(v1alpha1.StepShutDown)
			d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = true })
			begun, asked, told := d.clock.Now(), d.askedFor(http.MethodGet), false
			tell := func() {
				if tc.off {
					d.srv.PowerOff()
				}
				d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = false })
			}
			d.until("the end of the shutdown", func(h *v1alpha1.MeshiHost) bool {
				if !told && tc.tells > 0 && d.clock.Now().Sub(begun) >= tc.tells {
					told = true
					tell()
				}
				return len(d.asked()) > 0 || h.Status.LastOperation.Cleanup != nil
			})
			if took := d.clock.Now().Sub(begun); tc.tells == 0 && (took < hardAfter || took > hardAfter+time.Minute) {
				t.Errorf("meshi went on after %s", took)
			}
			if n, most := d.askedFor(http.MethodGet)-asked, int(d.clock.Now().Sub(begun)/powerLook)+3; n > most {
				t.Errorf("the provider was asked for the power %d times", n)
			}
			h := d.run("")
			d.expectSwitched(tc.want...)
			op := h.Status.LastOperation
			if tc.fails != "" {
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.fails) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectServer(installtest.SystemRunning)
				return
			}
			if op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			if w := h.Status.Waiting; cleanWord(w.Clean) != tc.clean {
				t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
			}
		})
	}
}

// TestWaitingKeepsOldSystem: what the host says of the system on the server's
// disks is so after a second move, too. Its host keys stay known. How it ended for
// the first move is not known any more once the server went off: nobody saw what ran
// before that.
func TestWaitingKeepsOldSystem(t *testing.T) {
	s := needSuite(t)
	const startedThere = "started at the ISP"
	off := map[string]func(*rescueHost){
		"switched off at the provider": func(d *rescueHost) { d.srv.PowerOff() },
		"switched off by meshi": func(d *rescueHost) {
			d.action = v1alpha1.ActionPowerOffHard
			d.ask(v1alpha1.ActionPowerOffHard, nil)
			d.run("")
			d.expectServer(installtest.SystemOff)
		},
		"switched off as a second move began": func(d *rescueHost) {
			d.move(v1alpha1.ThenWait)
			d.run(v1alpha1.StepShutDown)
			d.srv.PowerOff()
			d.removeRequest()
			d.run("")
			d.expectServer(installtest.SystemOff)
		},
	}
	for name, goes := range off {
		for i, hard := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, cut off before: %t", name, hard), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: bothTypes[i]})
				d.withData()
				d.ignoreButton(hard)
				d.moveHard(v1alpha1.ThenWait, hard)
				was := d.run("").Status.Waiting
				clean := strconv.FormatBool(!hard)
				if was == nil || cleanWord(was.Clean) != clean || !sameStrings(was.OwnKeys, d.ownKeys()) {
					t.Fatalf("the first move left %+v", was)
				}
				d.clock.Add(time.Minute)
				goes(d)
				d.clock.Add(time.Minute)
				d.move(v1alpha1.ThenWait)
				h := d.run("")
				if w := h.Status.Waiting; w.State != v1alpha1.WaitingReady || w.WentOff || w.Clean != nil || !sameStrings(w.OwnKeys, was.OwnKeys) {
					t.Errorf("the host says %+v (clean: %s), before %+v; %s", w, cleanWord(w.Clean), was, h.Status.LastOperation.Message)
				}
			})
		}
	}

	// meshi switches it off there and on again: its own system ran since. How that
	// went is known only where the move itself shuts it down
	for i, tc := range []struct {
		name string
		// clean is how it went for the first move.
		clean bool
		// does are the actions before the second one: startedThere is somebody who
		// starts the server at the ISP. refused has the ISP refuse the one that starts
		// it.
		does    []string
		refused bool
		want    string
	}{
		{name: "cut off first, and shut down since", does: []string{v1alpha1.ActionPowerOn, v1alpha1.ActionPowerOff}, want: "unknown"},
		{name: "shut down first, and cut off since", clean: true, does: []string{v1alpha1.ActionPowerOn, v1alpha1.ActionPowerOffHard}, want: "unknown"},
		{name: "shut down first, and started since", clean: true, does: []string{v1alpha1.ActionPowerOn}, want: "true"},
		{name: "shut down first, and reset since", clean: true, does: []string{v1alpha1.ActionReset, v1alpha1.ActionPowerOffHard}, want: "unknown"},
		{name: "shut down first, and not started since", clean: true, does: []string{v1alpha1.ActionPowerOn}, refused: true, want: "unknown"},
		{name: "shut down first, and started at the ISP since", clean: true, does: []string{startedThere, v1alpha1.ActionPowerOffHard}, want: "unknown"},
	} {
		t.Run("switched off by meshi, "+tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: bothTypes[i%2]})
			d.withData()
			d.ignoreButton(!tc.clean)
			d.moveHard(v1alpha1.ThenWait, !tc.clean)
			first := d.run("").Status.Waiting
			d.ignoreButton(false)
			for _, action := range append([]string{v1alpha1.ActionPowerOffHard}, tc.does...) {
				d.clock.Add(time.Minute)
				if tc.refused && action == v1alpha1.ActionPowerOn {
					answer := refusals["no"][d.typ]
					d.refuses = func(int) *fakeAnswer {
						if strings.HasPrefix(d.calls[len(d.calls)-1], http.MethodPost) {
							return &answer
						}
						return nil
					}
				}
				if action == startedThere {
					d.srv.PowerOn()
					d.awaitBoot()
					if w := d.listed().Status.Waiting; w.Clean != nil || w.WentOff {
						t.Errorf("after the listing the host says %+v", w)
					}
					continue
				}
				d.action = action
				d.ask(action, nil)
				h := d.run("")
				d.refuses = nil
				d.awaitBoot()
				op, w := h.Status.LastOperation, h.Status.Waiting
				if (op.State == v1alpha1.OperationFailed) != (tc.refused && action == v1alpha1.ActionPowerOn) {
					t.Fatalf("%s ended %s: %s", action, op.State, op.Message)
				}
				off := action == v1alpha1.ActionPowerOffHard && w.OperationID == op.ID
				if w.Clean != nil || w.WentOff != (off || tc.refused) {
					t.Errorf("after %s the host says %+v, clean: %s", action, w, cleanWord(w.Clean))
				}
				if on := "admin switched it on: it starts from its disks"; action == v1alpha1.ActionPowerOn && !tc.refused && w.Message != on {
					t.Errorf("after %s the host says %q", action, w.Message)
				}
			}
			d.clock.Add(time.Hour)
			d.move(v1alpha1.ThenWait)
			h := d.run("")
			if w := h.Status.Waiting; w.State != v1alpha1.WaitingReady || cleanWord(w.Clean) != tc.want || !sameStrings(w.OwnKeys, first.OwnKeys) {
				t.Errorf("the host says %+v, clean: %s; %s", w, cleanWord(w.Clean), h.Status.LastOperation.Message)
			}
		})
	}

	// its own system runs again, and shows meshi no host key
	for i, tc := range []struct {
		name                string
		ignores, hard, back bool
		clean               string
	}{
		{name: "it runs again and shuts down", clean: "unknown"},
		{name: "it runs again and ignores the shutdown", ignores: true, clean: "unknown"},
		{name: "it runs again and is reset", ignores: true, hard: true, clean: "unknown"},
		{name: "it is started from its disks", back: true, clean: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: bothTypes[i%2]})
			d.withData()
			d.firewalled()
			if w := d.waiting().Status.Waiting; cleanWord(w.Clean) != "true" || len(w.OwnKeys) != 0 {
				t.Fatalf("the first move left %+v", w)
			}
			then := v1alpha1.ThenBack
			if !tc.back {
				d.restarts()
				then = v1alpha1.ThenWait
			}
			d.ignoreButton(tc.ignores)
			d.moveHard(then, tc.hard)
			h := d.run("")
			if op := h.Status.LastOperation; (op.State == v1alpha1.OperationFailed) != (tc.ignores && !tc.hard) {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			if tc.hard {
				d.expectSwitched("press: running", "reset: running")
			}
			if w := h.Status.Waiting; cleanWord(w.Clean) != tc.clean {
				t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
			}
		})
	}
}

// TestShutDownInstalledUnseen: an install put a system on disks that looked empty,
// and nobody looked at them since. That system lets nobody in. A move asks it to
// shut down as any other, and does not take the server for one that nothing runs on.
func TestShutDownInstalledUnseen(t *testing.T) {
	s := needSuite(t)
	for i, name := range []string{"the install went through", "it failed as the new system did not answer"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fails := i == 1
			d := s.installHost(t, rescueSetup{typ: bothTypes[i]})
			if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
			d.keepSurvey()
			d.setStatus(blank)
			var hidden atomic.Bool
			hidden.Store(fails)
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					if hidden.Load() && d.srv.System() == installtest.SystemInstalled {
						return nil, dialError(network, syscall.EHOSTUNREACH)
					}
					return way(ctx, network, addr)
				}
			})
			d.install(nil)
			if !fails {
				d.run(v1alpha1.StepLookAfter)
				d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
			}
			h := d.run("")
			if op := h.Status.LastOperation; (op.State == v1alpha1.OperationFailed) != fails || h.Status.Disks == nil || h.Status.Disks.Word != v1alpha1.DisksBlank || d.srv.System() != installtest.SystemInstalled {
				t.Fatalf("the install ended %s: %s; the disks are %+v, and the server runs %s", op.State, op.Message, h.Status.Disks, d.srv.System())
			}
			hidden.Store(true)
			d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
			d.clock.Add(30 * 24 * time.Hour)
			before := len(d.asked())
			d.move(v1alpha1.ThenWait)
			h = d.run("")
			if got, want := d.asked()[before:], []string{"press: " + installtest.SystemInstalled, "start: off"}; !slices.Equal(got, want) {
				t.Errorf("the provider was asked for %q, want %q", got, want)
			}
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || cleanWord(h.Status.Waiting.Clean) != "true" {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, h.Status.Waiting)
			}
		})
	}
}

// TestSwitchOffAgain: a server that was off is switched off in the rescue system
// at the end. The provider does not do that, and somebody restarts the server; or it
// does, and somebody starts it. Its own system runs then, whether it answers or not:
// it is asked to shut down, and left on where it does not.
func TestSwitchOffAgain(t *testing.T) {
	s := needSuite(t)
	n := 0
	for _, lost := range []bool{true, false} {
		for _, silent := range []bool{false, true} {
			for _, ignores := range []bool{false, true} {
				for _, cancelled := range []bool{false, true} {
					typ := bothTypes[(n+n/2+n/4+n/8)%2]
					n++
					t.Run(fmt.Sprintf("%s, the request is lost: %t, its system is silent: %t, ignores the shutdown: %t, cancelled: %t", typ, lost, silent, ignores, cancelled), func(t *testing.T) {
						t.Parallel()
						d := s.rescueHost(t, rescueSetup{typ: typ, off: true})
						d.withData()
						d.firewalled().Store(!silent)
						d.move(v1alpha1.ThenBack)
						d.run(v1alpha1.StepBootBack)
						answer := refusals["a gateway's 502"][typ]
						d.refuses = func(int) *fakeAnswer {
							if !lost || !strings.HasPrefix(d.calls[len(d.calls)-1], http.MethodPost) {
								return nil
							}
							return &answer
						}
						d.until("the switch-off", func(h *v1alpha1.MeshiHost) bool {
							back := recordOf(h).Back
							return back != nil && back.SentAt != nil
						})
						d.refuses = nil
						if want := []string{"start: off", "cut: rescue"}[:map[bool]int{true: 1, false: 2}[lost]]; !slices.Equal(d.asked(), want) {
							t.Fatalf("the provider was asked for %q, want %q", d.asked(), want)
						}
						d.srv.Reset()
						d.srv.PowerOn()
						d.awaitBoot()
						if runs := d.srv.System(); runs != installtest.SystemRunning {
							t.Fatalf("the server runs %s", runs)
						}
						d.ignoreButton(ignores)
						if cancelled {
							d.removeRequest()
						}
						before := len(d.asked())
						h := d.run("")
						if got, want := d.asked()[before:], []string{"press: running"}; !slices.Equal(got, want) {
							t.Errorf("the provider was asked for %q, want %q", got, want)
						}
						op, left := h.Status.LastOperation, ""
						if ignores {
							if left = leftText(leftOn); silent {
								left = leftText(leftOnUnseen)
							}
						}
						if !strings.HasSuffix(op.Message, left) || strings.Contains(op.Message, "the server was off before") != ignores {
							t.Errorf("ended %s: %s", op.State, op.Message)
						}
						d.expectServer(map[bool]string{true: installtest.SystemRunning, false: installtest.SystemOff}[ignores])
					})
				}
			}
		}
	}
}

// TestOffBeforeNotClean: a server that was off before a move. Whatever switched it
// off, meshi did not see how its system ended last, and does not say that it shut
// down.
func TestOffBeforeNotClean(t *testing.T) {
	s := needSuite(t)
	action := func(d *rescueHost, action string) {
		d.action = action
		d.ask(action, nil)
		if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
			d.t.Fatalf("%s ended %s: %s", action, op.State, op.Message)
		}
		d.awaitShutdown()
	}
	for i, tc := range []struct {
		name string
		goes func(*rescueHost)
	}{
		{"shut down by meshi", func(d *rescueHost) { action(d, v1alpha1.ActionPowerOff) }},
		{"its system ignores meshi's shutdown, and its power is cut at the ISP", func(d *rescueHost) {
			d.ignoreButton(true)
			action(d, v1alpha1.ActionPowerOff)
			d.srv.PowerOff()
			d.ignoreButton(false)
		}},
		{"shut down by meshi, started at the ISP, and its power is cut there", func(d *rescueHost) {
			action(d, v1alpha1.ActionPowerOff)
			d.srv.PowerOn()
			d.awaitBoot()
			d.listed()
			d.clock.Add(60 * 24 * time.Hour)
			d.srv.PowerOff()
		}},
		{"its power is cut by meshi", func(d *rescueHost) { action(d, v1alpha1.ActionPowerOffHard) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: bothTypes[i%2]})
			d.withData()
			tc.goes(d)
			d.expectServer(installtest.SystemOff)
			d.listed()
			d.clock.Add(time.Hour)
			d.move(v1alpha1.ThenWait)
			h := d.run("")
			if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingReady || w.Clean != nil {
				t.Errorf("ended %s: %s; the host says %+v, clean: %s", op.State, op.Message, w, cleanWord(w.Clean))
			}
			for _, e := range d.audit.Events() {
				if e.Details["clean"] != "" {
					t.Errorf("audit details %+v", e.Details)
				}
			}
		})
	}
}

// TestWaitedRanSince: a server that waits in the rescue system restarts from its disks
// between the check of a move and the arming, and once more after that, into the
// armed rescue system. Its own system ran in between, so that nobody says any more
// how it ended before.
func TestWaitedRanSince(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, runs := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, its own system runs in between: %t", typ, runs), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.withData()
				if w := d.waiting().Status.Waiting; cleanWord(w.Clean) != "true" {
					t.Fatalf("the host says %+v", w)
				}
				d.move(v1alpha1.ThenWait)
				d.run(v1alpha1.StepArmRescue)
				if runs {
					d.srv.Reset()
					d.awaitBoot()
					if ran := d.srv.System(); ran != installtest.SystemRunning {
						t.Fatalf("it restarted into %s", ran)
					}
				}
				d.run(v1alpha1.StepShutDown)
				d.restartsOnce()
				h := d.run("")
				d.expectSwitched()
				want := "true"
				if runs {
					want = "unknown"
				}
				if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingReady || cleanWord(w.Clean) != want {
					t.Errorf("ended %s: %s; the host says %+v, clean: %s; want %s", op.State, op.Message, w, cleanWord(w.Clean), want)
				}
			})
		}
	}
}
