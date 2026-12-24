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
	// (in the fake's own handler, which holds its lock)
	refused := make(chan struct{})
	d.stopped, d.stopEffect, d.atEffect = false, fmt.Sprintf("power-off %d", d.srv.Count("power-off")+1), func() {
		go func() { d.noPower(); close(refused) }()
	}
	d.ask(v1alpha1.ActionPowerOff, nil)
	h := d.run("")
	<-refused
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
