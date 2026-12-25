// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of a provider that tells the power late, and of a meshi that was
// stopped while a server is off.

// powerSince is whether the server is on, from then on.
type powerSince struct {
	on   bool
	from time.Time
}

// keepPower notes whether the server is on, for a Robot that says so late.
func (d *rescueHost) keepPower() {
	on := d.srv.System() != installtest.SystemOff
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := len(d.powers); n == 0 || d.powers[n-1].on != on {
		d.powers = append(d.powers, powerSince{on: on, from: d.clock.Now()})
	}
}

// powerThen is whether the server was on at that time.
func (d *rescueHost) powerThen(at time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	on := d.powers[0].on
	for _, p := range d.powers {
		if !p.from.After(at) {
			on = p.on
		}
	}
	return on
}

// serve answers a request to the provider. Robot's word on the power is as old
// as late says.
func (d *rescueHost) serve(api http.Handler, w http.ResponseWriter, req *http.Request) {
	if d.late == 0 {
		api.ServeHTTP(w, req)
		return
	}
	d.keepPower()
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	d.keepPower()
	body := rec.Body.String()
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/reset/") {
		word := map[bool]string{true: "running", false: "shut off"}
		is, was := d.srv.System() != installtest.SystemOff, d.powerThen(d.clock.Now().Add(-d.late))
		body = strings.Replace(body, `"`+word[is]+`"`, `"`+word[was]+`"`, 1)
	}
	w.Header().Set("Content-Type", rec.Header().Get("Content-Type"))
	w.WriteHeader(rec.Code)
	_, _ = w.Write([]byte(body))
}

// TestShutDownOldWord: somebody cancels once the server is off, its own system
// answers nobody after the start, and what Robot says of the power is minutes old.
// A word of up to 5 minutes ago presses the button of the running server no second
// time. One that is older may, and the server runs in the end all the same.
func TestShutDownOldWord(t *testing.T) {
	s := needSuite(t)
	once := []string{"press: running", "start: off"}
	for _, tc := range []struct {
		late time.Duration
		want []string
	}{
		{time.Second, once},
		{100 * time.Second, once},
		{3 * time.Minute, once},
		{backLimit, once},
		{backLimit + time.Minute, append(once[:2:2], once...)},
		{8 * time.Minute, append(once[:2:2], once...)},
	} {
		for _, then := range thens {
			t.Run(fmt.Sprintf("%s old, then %s", tc.late, then), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType})
				d.late = tc.late
				d.firewalled()
				d.move(then)
				d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
				d.removeRequest()
				h := d.run("")
				d.expectSwitched(tc.want...)
				d.expectServer(installtest.SystemRunning)
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftQuiet)) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
			})
		}
	}
}

// TestShutDownOldWordStarts: meshi stops as it starts the server into the rescue
// system, which takes 4 minutes to answer, and Robot's word on the power is as old:
// the button is not pressed once more, and the server gets there.
func TestShutDownOldWordStarts(t *testing.T) {
	s := needSuite(t)
	for _, then := range thens {
		t.Run(then, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.late = 4 * time.Minute
			d.stopEffect = "power-on 1"
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					if d.srv.System() == installtest.SystemRescue && !d.powerThen(d.clock.Now().Add(-d.late)) {
						return nil, dialError(network, syscall.EHOSTUNREACH)
					}
					return way(ctx, network, addr)
				}
			})
			d.move(then)
			h := d.run("")
			if !d.stopped {
				t.Error("meshi did not stop")
			}
			want := []string{"press: running", "start: off"}
			if then == v1alpha1.ThenBack {
				want = append(want, "reset: rescue")
			}
			d.expectSwitched(want...)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
		})
	}
}

// TestShutDownGoesOffAgain: the server goes off each time it starts from its disks,
// as with a broken power supply. meshi starts it three times in all, waits longer
// each time, and says that it is off.
func TestShutDownGoesOffAgain(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.move(v1alpha1.ThenWait)
			d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
			d.removeRequest()
			var starts []time.Time
			h := d.until("", func(*v1alpha1.MeshiHost) bool {
				if d.srv.Count("power-on") > len(starts) {
					starts = append(starts, d.clock.Now())
					d.awaitBoot()
					d.srv.PowerOff()
				}
				return false
			})
			d.expectSwitched("press: running", "start: off", "start: off", "start: off")
			d.expectServer(installtest.SystemOff)
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftOff)) || h.Status.Power != v1alpha1.PowerOff {
				t.Errorf("ended %s: %s; power %s", op.State, op.Message, h.Status.Power)
			}
			ends := append(starts, op.FinishedAt.Time)
			for i, wait := range []time.Duration{backLimit, 2 * backLimit, 4 * backLimit} {
				if took := ends[i+1].Sub(ends[i]); took < wait || took > wait+time.Minute {
					t.Errorf("start %d was looked at after %s, want %s", i+1, took, wait)
				}
			}
		})
	}
}

// TestShutDownWaitedOnce: a server waited in the rescue system once, and somebody
// had it start from its disks again. The next move shuts it down and leaves it off:
// the provider takes no start for as long as meshi asks for it, or the server goes
// off each time that it starts. Its host says so, and not what held before.
func TestShutDownWaitedOnce(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for name, tc := range map[string]struct {
			required bool
			leave    func(*rescueHost)
			says     string
		}{
			"no start is taken": {true, func(d *rescueHost) {
				answer := refusals["no"][typ]
				d.refuses = func(int) *fakeAnswer {
					if call := d.calls[len(d.calls)-1]; strings.HasPrefix(call, "POST /reset/") || strings.HasSuffix(call, "/actions/poweron") {
						return &answer
					}
					return nil
				}
			}, "failed"},
			"it goes off again": {false, func(d *rescueHost) {
				starts := d.srv.Count("power-on")
				d.looked = func() {
					if d.srv.Count("power-on") > starts {
						starts++
						d.awaitBoot()
						d.srv.PowerOff()
					}
				}
				d.removeRequest()
			}, "was cancelled"},
		} {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = requires(tc.required) }})
				d.waiting()
				d.move(v1alpha1.ThenBack)
				if w := d.run("").Status.Waiting; w.Message != "admin started it from its disks" {
					t.Fatalf("the host says %+v", w)
				}
				d.clock.Add(time.Hour)
				req := d.move(v1alpha1.ThenWait)
				d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
				tc.leave(d)
				h := d.run("")
				d.looked = nil
				d.expectServer(installtest.SystemOff)
				d.expectTruth(h)
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; "+leftText(leftOff)) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				says := "a restart into the rescue system that admin asked for " + tc.says + ", and it is off: switch it on, or try again"
				if w.State != v1alpha1.WaitingNotThere || w.Message != says || w.Runs != "" || w.OperationID != req.ID {
					t.Errorf("the host says %+v, want %q", w, says)
				}
				if tc.required {
					d.expectState(v1alpha1.InRescueNotThere, says)
				}
			})
		}
	}
}

// cleansUp has somebody cancel a move right after the request to shut down, whose
// server runs on for now, and goes on until the cleanup is at that step.
func (d *rescueHost) cleansUp(then, step string) {
	d.t.Helper()
	d.ignoreButton(true)
	d.move(then)
	d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
	d.removeRequest()
	d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool {
		op := h.Status.LastOperation
		return op.Cleanup != nil && op.Cleanup.StartedAt != nil && op.Step == step
	})
}

// TestShutDownMeshiStopped: meshi is stopped as it cleans up after a shutdown, and
// the server goes off meanwhile. However long that takes, meshi starts the server
// once it is back.
func TestShutDownMeshiStopped(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for i, hours := range []time.Duration{5, 7, 12} {
			for j, step := range []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack} {
				then := thens[(i+j)%2]
				t.Run(fmt.Sprintf("%s, for %d hours at %s, then %s", typ, hours, step, then), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.cleansUp(then, step)
					d.srv.PowerOff()
					d.clock.Add(hours * time.Hour)
					if hours < 12 { // (else the machine that meshi runs on slept)
						d.restart()
					}
					h := d.run("")
					d.expectSwitched("press: running", "start: off")
					d.expectServer(installtest.SystemRunning)
					if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftUp)) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
				})
			}
		}
	}
}

// TestShutDownStartUnknown: the cleanup of a server that was asked to shut down
// ends before meshi knows how the server is: its account is gone, or the provider
// answers nothing for 30 minutes after a meshi that was stopped is back. The end
// says that the server may be off, and nothing more is said of it.
func TestShutDownStartUnknown(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, step := range []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack} {
			for _, gone := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, at %s, the account is gone: %t", typ, step, gone), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.cleansUp(v1alpha1.ThenBack, step)
					d.srv.PowerOff()
					why := "the cleanup did not finish within 6h0m0s"
					if gone {
						why = "does not exist"
						if err := s.c.Delete(context.Background(), &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: "rescue"}}); err != nil {
							t.Fatal(err)
						}
					} else {
						d.clock.Add(7 * time.Hour)
						d.restart()
						answer := refusals["a gateway's 502"][typ]
						d.refuses = func(int) *fakeAnswer { return &answer }
					}
					back := d.clock.Now()
					h := d.run("")
					op := h.Status.LastOperation
					if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, why) || !strings.HasSuffix(op.Message, "; see troubleshooting; "+startOwedText) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					if took := op.FinishedAt.Sub(back); !gone && (took < CleanupTimeout || took > CleanupTimeout+2*RateLimitDelay) {
						t.Errorf("it took %s after meshi was back", took)
					}
					d.expectSwitched("press: running")
				})
			}
		}
	}
}

// TestShutDownPowerNotTold: the server was started from its disks and answers
// nothing, and the provider answers with an error as meshi asks whether it is on. The
// end says that nobody knows it, and the host goes on with the power that it had.
func TestShutDownPowerNotTold(t *testing.T) {
	s := needSuite(t)
	for i, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.firewalled()
			d.move(thens[i])
			d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
			d.removeRequest()
			d.until("the start", func(h *v1alpha1.MeshiHost) bool { back := recordOf(h).Back; return back != nil && back.Accepted })
			d.noPower()
			h := d.run("")
			d.expectSwitched("press: running", "start: off")
			if op := h.Status.LastOperation; !strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftMaybeOff)) || h.Status.Power != v1alpha1.PowerOn {
				t.Errorf("ended %s: %s; its power is %s", op.State, op.Message, h.Status.Power)
			}
		})
	}
}
