// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// The tests of what comes between the tries of a give-back, and what one try leaves to the
// next.

// TestGiveBackNoRestart: nobody starts the cluster's system again while the host is given
// back, also not with force, and with an annotation that no API checked.
func TestGiveBackNoRestart(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.erasesAs(func(e *installtest.EraseAnswer) { e.Refuse = "something has mounted sda" })
	d.orders(v1alpha1.GiveBackErase, nil)
	h := d.waits(1)
	d.expectServer(installtest.SystemOff)
	st, saw := h.Status.GiveBack.DeepCopy(), len(d.srv.Effects())
	for _, action := range []string{v1alpha1.ActionPowerOn, v1alpha1.ActionReboot, v1alpha1.ActionReset} {
		req := operationRequest(action, d.clock.Now())
		req.Force, req.RequestedBy = true, "kubectl"
		d.annotate(req.String())
		d.once()
		h = d.host()
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, action+" would start the cluster's system on it again") {
			t.Errorf("%s ended %+v", action, op)
		}
		if now := h.Status.GiveBack; now.Tries != st.Tries || now.Message != st.Message || !now.NextAt.Equal(st.NextAt) {
			t.Errorf("after %s: %+v, and before it %+v", action, now, st)
		}
	}
	if now := d.srv.Effects()[saw:]; len(now) > 0 {
		t.Errorf("the server saw %q", now)
	}
	d.erasesAs(nil)
	d.expectFree(d.given())
}

// TestGiveBackNotEmptied: the look after the erase finds something on a disk that was
// erased. The host is not free: the try failed, and a person who gives up has the host held.
func TestGiveBackNotEmptied(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.orders(v1alpha1.GiveBackErase, nil)
	d.at(v1alpha1.StepCollect)
	d.puts(func(survey *umpdisks.Survey) { d.installsOn(survey, "sda", tableB) })
	h := d.waits(1)
	if st := h.Status.GiveBack; !strings.Contains(st.Message, "disk ZC1ABCDE was erased, and the look after that finds something on it") || h.Spec.ConsumerRef == nil || d.kept().Status.Claimed == nil {
		t.Errorf("status.giveBack %+v, and the record %+v", st, d.kept().Status.Claimed)
	}
	d.givesUp()
	h = d.given()
	const note = "its disks were erased, but no look since has found them empty: may hold the secrets of clusters/worker-1"
	d.expectEnded(h, note)
	d.expectHeldBack(h, note)
}

// TestGiveBackDecision: what a person decided about the disks is over with an erase, and
// stays where the disks do.
func TestGiveBackDecision(t *testing.T) {
	s := needSuite(t)
	for _, disks := range []v1alpha1.GiveBackDisks{v1alpha1.GiveBackErase, v1alpha1.GiveBackKeep} {
		t.Run(string(disks), func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			record := d.kept().Status.Claimed
			d.keepSurvey()
			decision := d.decideInstall(eraseWish)
			d.setDisksStatus(func(k *v1alpha1.MeshiHostDisks) { k.Status.Claimed = record })
			d.orders(disks, nil)
			h := d.given()
			told := slices.ContainsFunc(d.audit.Events(), func(e audit.Event) bool { return e.Event == audit.DisksDecisionRemoved })
			if disks == v1alpha1.GiveBackErase {
				d.expectFree(h)
				if !told {
					t.Error("the audit log does not say that the decision is over")
				}
				return
			}
			if kept := d.kept().Spec.Decision; kept == nil || kept.Hash != decision.Hash || told {
				t.Errorf("the decision is %+v, and the audit log tells of its end: %v", kept, told)
			}
		})
	}
}

// TestGiveBackLost: the database loses its last changes in the middle of the erase. That
// try ends, as what it knew of the server is gone; the next one looks at everything again,
// and ends the erase that runs before it goes on with it.
func TestGiveBackLost(t *testing.T) {
	s := needSuite(t)
	for _, back := range []int{1, 3} {
		t.Run(map[int]string{1: "the last write", 3: "the last three writes"}[back], func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = -1 })
			d.orders(v1alpha1.GiveBackErase, nil)
			states := d.keepStates()
			d.erasing()
			d.once()
			d.lose(states, len(states.hosts)-1-back)
			h := d.waits(1)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the database lost its last changes") || op.Cleanup != nil {
				t.Errorf("the try ended %+v", op)
			}
			if n := d.srv.Count("reset"); n != 1 {
				t.Errorf("the server was reset %d times before the next try", n)
			}
			d.erasesAs(nil)
			h = d.given()
			d.expectFree(h)
			if h.Status.GiveBack.Tries != 1 {
				t.Errorf("%d tries failed", h.Status.GiveBack.Tries)
			}
		})
	}
}

// TestGiveBackArmed: the ISP's rescue system is armed already as a try begins, by an
// earlier one that could not disarm it or by somebody else. It is armed anew, with
// meshi's key.
func TestGiveBackArmed(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: typ})
			if _, err := d.srv.Arm(nil); err != nil {
				t.Fatal(err)
			}
			d.orders(v1alpha1.GiveBackErase, nil)
			h := d.given()
			d.expectFree(h)
			if h.Status.GiveBack.Tries != 0 {
				t.Errorf("%d tries failed", h.Status.GiveBack.Tries)
			}
		})
	}
}

// TestGiveBackStartedErase: meshi stops right after the erase started, before it could
// write down that it did, and somebody gives up then. meshi knows that an erase may run:
// where it cannot be ended, the server is switched off.
func TestGiveBackStartedErase(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks, e.Stuck = -1, true })
	stopped := false
	d.writing(func(int, client.Object) {
		if stopped || d.srv.Count("erase") == 0 {
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		stopped, d.stopped = true, true
		d.cancel()
	}, nil)
	d.orders(v1alpha1.GiveBackErase, nil)
	d.goesOn("the stop", func(*v1alpha1.MeshiHost) bool { return stopped })
	d.givesUp()
	h := d.given()
	d.expectEnded(h, notErasedNote)
	d.expectHeldBack(h, notErasedNote)
	d.expectServer(installtest.SystemOff)
}

// TestGiveBackPausedMeanwhile: somebody pauses the account after a try was asked for and
// before it began. The try does not wait for the account as other operations do, since the
// give-back says itself what it waits for, and a person may give up.
func TestGiveBackPausedMeanwhile(t *testing.T) {
	s := needSuite(t)
	for _, giveUp := range []bool{false, true} {
		t.Run("given up "+map[bool]string{true: "yes", false: "no"}[giveUp], func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.orders(v1alpha1.GiveBackErase, nil)
			d.goesOn("the request", func(h *v1alpha1.MeshiHost) bool { return h.Annotations[v1alpha1.AnnotationOperation] != "" })
			d.pause(true)
			h := d.goesOn("the wait for the account", func(h *v1alpha1.MeshiHost) bool {
				return h.Status.GiveBack.State == v1alpha1.GiveBackWaiting && strings.HasPrefix(h.Status.GiveBack.Message, "account rescue is paused: resume it")
			})
			if v1alpha1.OperationActive(h) || h.Annotations[v1alpha1.AnnotationOperation] != "" || len(d.did()) > 0 {
				t.Errorf("while the account is paused: %s", d.state(h))
			}
			if giveUp {
				d.givesUp()
				from := d.clock.Now()
				d.expectHeldBack(d.given(), notErasedNote)
				if took := d.clock.Now().Sub(from); took > 5*time.Minute {
					t.Errorf("giving up took %s", took)
				}
				return
			}
			d.pause(false)
			d.expectFree(d.given())
		})
	}
}

// TestGiveBackGoesAhead: somebody gives up in the middle of the erase, and takes that back
// a moment later. Part of the disks is erased, so that the give-back goes on with the
// erase, and does not end as if they had been kept.
func TestGiveBackGoesAhead(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = -1 })
	d.orders(v1alpha1.GiveBackErase, nil)
	d.erasing()
	d.givesUp()
	d.at(v1alpha1.StepSwitchOff)
	d.goesAhead()
	h := d.waits(1)
	if st := h.Status.GiveBack; !strings.HasPrefix(st.Message, "a person gave up, and took that back") || h.Spec.Hold != nil || h.Spec.ConsumerRef == nil {
		t.Errorf("status.giveBack %+v, hold %+v", st, h.Spec.Hold)
	}
	d.erasesAs(nil)
	d.expectFree(d.given())
}

// TestGiveBackThenHold: what the order wants to have in the note of the hold is there,
// whole, however long it is and whatever else is to be said of the disks; and the audit log
// has it. meshi's own text may be cut there, and is whole in the host's status.
func TestGiveBackThenHold(t *testing.T) {
	s := needSuite(t)
	notes := map[string]string{
		"100 characters":                   "ticket 4711: one of the drives reports media errors since 12 December, have it replaced before reuse.",
		"256 characters":                   "one drive is to be replaced: " + strings.Repeat("x", 227),
		"140 characters of another script": strings.Repeat("д", 140),
	}
	for name, note := range notes {
		for _, disks := range []v1alpha1.GiveBackDisks{v1alpha1.GiveBackErase, v1alpha1.GiveBackKeep} {
			t.Run(name+", "+string(disks), func(t *testing.T) {
				t.Parallel()
				d := s.takenHost(t, rescueSetup{typ: robotType})
				d.orders(disks, func(o *v1alpha1.HostGiveBack) { o.ThenHold = note })
				h := d.given()
				d.expectHeldBack(h, note)
				says := "its disks were erased, and read back empty; the host is held"
				if disks == v1alpha1.GiveBackKeep {
					says = "the old node of clusters/worker-1 runs again when the server starts from them; the host is held"
				}
				if !strings.Contains(h.Status.GiveBack.Message, says) {
					t.Errorf("status.giveBack says %q", h.Status.GiveBack.Message)
				}
				if !slices.ContainsFunc(d.audit.Events(), func(e audit.Event) bool { return e.Event == audit.GiveBackOrdered && e.Details["thenHold"] == note }) {
					t.Errorf("the audit log has the order without its note: %+v", d.audit.Events())
				}
			})
		}
	}
}

// TestGiveBackWithdrawnEarly: somebody takes the claim away before anything was erased, or
// once all of it was: what the host says of that.
func TestGiveBackWithdrawnEarly(t *testing.T) {
	s := needSuite(t)
	for step, says := range map[string]string{
		v1alpha1.StepCompare: "the cluster's system may still run on the server, and its disks were not erased",
		v1alpha1.StepCollect: "its disks were erased, but no look since has found them empty",
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.orders(v1alpha1.GiveBackErase, nil)
			d.at(step)
			s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil })
			if got, want := d.given().Status.GiveBack.Message, "the claim was taken away by hand during the give-back: "+says; got != want {
				t.Errorf("status.giveBack says %q, want %q", got, want)
			}
		})
	}
}

// TestGiveBackRestartingISP: an ISP that restarts a server as it arms its rescue system,
// and again as it disarms it (OVHcloud's instances). It is asked to disarm it only where
// nothing starts from the disks any more, and the server is still the one of this claim.
func TestGiveBackRestartingISP(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// looks is how long the erase takes, and then comes in the middle of it
		looks int
		then  func(*testing.T, *takenHost)
		ran   string
		// restarts are how often the server was restarted since
		restarts int
	}{
		// (nothing starts from its disks any more)
		{"erased", 3, nil, installtest.SystemBooting, 1},
		{"somebody took the claim away, and the next machine has one", -1, func(t *testing.T, d *takenHost) {
			d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil })
			d.claimed("worker-2")
		}, installtest.SystemRescue, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			acct, err := s.getAccount(d.key.Namespace, "rescue")
			if err != nil {
				t.Fatal(err)
			}
			a, err := d.r.Options.Cache.Get(context.Background(), acct)
			if err != nil {
				t.Fatal(err)
			}
			isp := installtest.NewProvider(d.srv)
			isp.ArmReboots = true
			a.Provider = isp
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = tc.looks })
			d.orders(v1alpha1.GiveBackErase, nil)
			d.erasing()
			saw := len(d.srv.Effects())
			if tc.then != nil {
				tc.then(t, d)
			}
			for range 100 {
				if isGiven(d.host()) {
					break
				}
				d.clock.Add(d.once().RequeueAfter)
			}
			h, restarts := d.host(), 0
			for _, e := range d.srv.Effects()[saw:] {
				if e == "reset" {
					restarts++
				}
			}
			if w := h.Status.Waiting; !isGiven(h) || w == nil || w.State == v1alpha1.WaitingReady {
				t.Errorf("the host: %s, waiting %+v", d.state(h), w)
			}
			if ran := d.srv.System(); ran != tc.ran || restarts != tc.restarts {
				t.Errorf("the server runs %s after %d restarts, want %s after %d: it saw %q", ran, restarts, tc.ran, tc.restarts, d.srv.Effects())
			}
		})
	}
}
