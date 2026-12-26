// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
)

// goesDownUnseen has somebody ask the server that waits to go down, and the ISP
// not say what came of that: the host says that nobody knows which system runs.
func (d *rescueHost) goesDownUnseen() {
	d.t.Helper()
	d.afterEffect(fmt.Sprintf("power-off %d", d.srv.Count("power-off")+1), d.noPower)
	d.ask(v1alpha1.ActionPowerOff, nil)
	h := d.run("")
	d.stopped, d.stopEffect, d.atEffect = false, "", nil
	if d.typ == cloudType {
		d.cloud.ClearFailures()
	} else {
		d.robot.ClearFailures()
	}
	d.expectServer(installtest.SystemOff)
	if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsUnknown || w.By != "admin" {
		d.t.Fatalf("the host says %+v", w)
	}
}

// noPower has the ISP fail to say whether the server is on.
func (d *rescueHost) noPower() {
	f := fakehetzner.Failure{Method: http.MethodGet, Path: "/reset/*", Status: http.StatusBadGateway}
	if d.typ == cloudType {
		f.Path = "/servers/*"
		d.cloud.Fail(f)
		return
	}
	d.robot.Fail(f)
}

// TestWaitingCheckedOff: somebody checks a server that was left in the rescue
// system, and nothing answers. The ISP is asked once whether it is on. Where it is
// off, the host says so and that the rescue system went, and nothing logs in to
// it. Where it is on, or the ISP does not say, the host says what it said.
func TestWaitingCheckedOff(t *testing.T) {
	s := needSuite(t)
	const again = "the server was left in the rescue system, and nothing answered there: check again"
	for _, typ := range bothTypes {
		for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
			for _, tc := range []struct {
				name string
				// before is what happens to the server that waits, and how the ISP
				// answers.
				before func(*rescueHost)
				// off says that the ISP says so, and power what the host says then of it.
				off   bool
				power v1alpha1.PowerState
			}{
				{"it was switched off at its provider", func(d *rescueHost) { d.srv.PowerOff() }, true, v1alpha1.PowerOff},
				{"it did not answer the loop, and is off", (*rescueHost).offAndSilent, true, v1alpha1.PowerOff},
				{"it was asked to go down, and nobody saw it", (*rescueHost).goesDownUnseen, true, v1alpha1.PowerOff},
				{"it was left there by an operation, and is off", func(d *rescueHost) { d.failsToMove(v1alpha1.ThenWait); d.srv.PowerOff() }, true, v1alpha1.PowerOff},
				{"it is on, and out of reach", func(d *rescueHost) { d.silence().Store(true) }, false, v1alpha1.PowerOn},
				{"it is off, and the ISP does not say", func(d *rescueHost) { d.srv.PowerOff(); d.noPower() }, false, ""},
			} {
				t.Run(fmt.Sprintf("%s, %s, %s", typ, action, tc.name), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ, host: ownKeyUnknown})
					d.waiting()
					tc.before(d)
					d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Power = "" })
					was := d.host().Status.Waiting
					effects := d.srv.Effects()
					d.mu.Lock()
					d.requests = 0
					d.mu.Unlock()
					h := d.check(action)
					op, w := h.Status.LastOperation, h.Status.Waiting
					says := again
					if tc.off {
						says = "the server is off, and the rescue system went with its power: switched on, it starts from its disks"
						if w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Message != wasOffText || w.By != "" {
							t.Errorf("the host says %+v", w)
						}
					} else if w.State != was.State || w.Runs != was.Runs || w.Message != was.Message {
						t.Errorf("the host says %+v, before %+v", w, was)
					}
					if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, says) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					if h.Status.Power != tc.power {
						t.Errorf("the power is %q", h.Status.Power)
					}
					d.mu.Lock()
					defer d.mu.Unlock()
					if tc.power != "" && d.requests != 1 {
						t.Errorf("%d requests to the ISP", d.requests)
					}
					if got := d.srv.Effects(); !slices.Equal(got, effects) {
						t.Errorf("the server saw %q, before %q", got, effects)
					}
				})
			}
		}
	}
}

// TestWaitingOwnLookAsksNothing: meshi's own look at such a server asks nothing
// of the ISP, whose requests are few.
func TestWaitingOwnLookAsksNothing(t *testing.T) {
	d := needSuite(t).rescueHost(t, rescueSetup{typ: robotType, host: ownKeyUnknown})
	d.waiting()
	d.srv.PowerOff()
	effects := d.srv.Effects()
	h := d.host()
	acct, err := d.s.getAccount(h.Namespace, h.Spec.AccountRef.Name)
	if err != nil {
		t.Fatal(err)
	}
	_, look, err := d.r.readServer(t.Context(), h, acct, inspect.ModeAcquire, &v1alpha1.OperationRequest{Action: v1alpha1.ActionAcquire, RequestedBy: RequestedBy})
	if err == nil || look.found != foundSilent || look.power != "" {
		t.Errorf("found %v, power %q: %v", look.found, look.power, err)
	}
	d.quiet(effects)
}

// goesOff has the server go off each time its own system starts, until the
// operation ends.
func (d *rescueHost) goesOff() *v1alpha1.MeshiHost {
	d.t.Helper()
	return d.until("", func(*v1alpha1.MeshiHost) bool {
		d.awaitBoot()
		if d.srv.System() == installtest.SystemRunning {
			d.srv.PowerOff()
		}
		return false
	})
}

// TestWaitingOffNoMore: an operation leaves a server off that was in the rescue
// system before, and somebody starts it at the ISP. The host does not go on saying
// that it is off: neither once the ISP says that it is on, nor once a look sees its
// own system. So it is where somebody has meshi switch it on.
func TestWaitingOffNoMore(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name  string
		leave func(*rescueHost) *v1alpha1.MeshiHost
		// says is what the host says then, and switched, once meshi switched it on.
		says, switched string
	}{
		{"a move that is cancelled", func(d *rescueHost) *v1alpha1.MeshiHost {
			d.move(v1alpha1.ThenWait)
			d.until("the reset", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).ResetAt != nil })
			d.srv.PowerOff()
			d.removeRequest()
			return d.run("")
		}, "a restart into the rescue system that admin asked for was cancelled, and it is off: switch it on, or have it wait there again", "admin switched it on: it starts from its disks"},
		{"a start from its disks", func(d *rescueHost) *v1alpha1.MeshiHost {
			d.move(v1alpha1.ThenBack)
			d.run(v1alpha1.StepBootBack)
			return d.goesOff()
		}, "admin asked to start it from its disks, and it is off: switch it on", startedText},
		{"a move of one that was reset since", func(d *rescueHost) *v1alpha1.MeshiHost {
			open := d.firewalled()
			defer open.Store(true)
			d.check(v1alpha1.ActionReset)
			d.move(v1alpha1.ThenWait)
			d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
			d.removeRequest()
			return d.goesOff()
		}, "a restart into the rescue system that admin asked for was cancelled, and it is off: switch it on, or try again", startedText},
	} {
		for _, typ := range bothTypes {
			for _, how := range []string{"listed", v1alpha1.ActionInspect, v1alpha1.ActionPowerOn} {
				t.Run(fmt.Sprintf("%s, %s, %s", tc.name, typ, how), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.withData()
					d.waiting()
					left := tc.leave(d).Status.Waiting
					d.expectServer(installtest.SystemOff)
					if left.State != v1alpha1.WaitingNotThere || left.Runs != "" || left.Message != tc.says {
						t.Fatalf("the host says %+v", left)
					}
					if w := d.listed().Status.Waiting; w.Message != tc.says {
						t.Errorf("listed as off, the host says %+v", w)
					}
					says, by, on := startedText, "admin", d.listed
					switch how {
					case v1alpha1.ActionInspect:
						says, by, on = ownRunsText, "", func() *v1alpha1.MeshiHost { return d.check(how) }
					case v1alpha1.ActionPowerOn:
						says, on = tc.switched, func() *v1alpha1.MeshiHost { return d.check(how) }
					}
					if how != v1alpha1.ActionPowerOn {
						d.srv.PowerOn()
						d.awaitBoot()
					}
					h := on()
					d.expectServer(installtest.SystemRunning)
					if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Message != says || w.By != by || w.WentOff || w.Clean != nil {
						t.Errorf("the host says %+v, clean: %s", w, cleanWord(w.Clean))
					}
				})
			}
		}
	}
}

// TestWaitingOffAgain: a server that is off is looked at in a rescue system, and is
// off again then. Where it went off in the rescue system before, the host says so
// still, and that it starts from its disks as somebody switches it on; but not where
// its own system ran since.
func TestWaitingOffAgain(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, ran := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, its own system ran since: %t", typ, ran), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.withData()
				d.waiting()
				if ran {
					d.check(v1alpha1.ActionReset)
					d.check(v1alpha1.ActionInspect)
				}
				d.check(v1alpha1.ActionPowerOffHard)
				d.expectServer(installtest.SystemOff)
				before := d.listed().Status.Waiting
				if before.WentOff == ran {
					t.Fatalf("the host says %+v", before)
				}
				d.move(v1alpha1.ThenBack)
				h := d.run("")
				d.expectServer(installtest.SystemOff)
				if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || w.WentOff == ran || w.Message != before.Message {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
				}
				says := "admin switched it on: it starts from its disks"
				if ran {
					says = before.Message
				}
				if w := d.check(v1alpha1.ActionPowerOn).Status.Waiting; w.Message != says || w.WentOff {
					t.Errorf("the host says %+v", w)
				}
			})
		}
	}
}
