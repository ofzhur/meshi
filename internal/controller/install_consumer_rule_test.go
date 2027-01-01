// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of an install for a cluster on a new server, where nobody but the account's
// rule decided about the disks: that holds only while the server waits in the rescue
// system, as what its own system does once it runs again, nobody has seen.

// expectElsewhere checks that an install ended at a step since the server runs its own
// system. That was neither shut down nor reset, and nothing was armed or written: the
// server saw nothing since before.
func (d *clusterHost) expectElsewhere(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest, step string, before []string) {
	d.t.Helper()
	want := step + " of install failed: " + v1alpha1.RuleElsewhereText(h)
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, want) {
		d.t.Errorf("%s ended %s at %s: %s\nwant: %s", op.ID, op.State, op.Step, op.Message, want)
	}
	if got := d.srv.Effects(); !slices.Equal(got, before) {
		d.t.Errorf("the server saw %q, before %q", got, before)
	}
	d.expectServer(installtest.SystemRunning)
	d.expectNotHeld(h)
	if v1alpha1.StillInRescue(h) || slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool { return !in.OldSystem }) {
		d.t.Errorf("waiting %+v, installs %+v", h.Status.Waiting, h.Status.Installs)
	}
	if kept := d.kept(); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
		d.t.Errorf("the decision is %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
	d.once() // (a file that nobody waits for goes with the next look at the host)
	d.expectSecret("")
}

// TestInstallForClusterRuleLeft: the machine's first attempt made the rule's decision its
// own, and ended before the installer; then the server was started from its disks. No later
// attempt with that decision resets it, whether or not the host says already where the
// server is, and neither does a person's once the claim is gone.
func TestInstallForClusterRuleLeft(t *testing.T) {
	s := needSuite(t)
	withdrawn := func(step string) func(*clusterHost, v1alpha1.OperationRequest) {
		return func(d *clusterHost, _ v1alpha1.OperationRequest) {
			d.run(step)
			d.withdraw()
			h := d.run("")
			d.expectNotHeld(h)
			if !v1alpha1.StillInRescue(h) {
				d.t.Fatalf("after the first attempt the server is not in a rescue system: %+v", h.Status.Waiting)
			}
			d.startFromDisks(installtest.SystemRunning)
		}
	}
	for name, ends := range map[string]func(*clusterHost, v1alpha1.OperationRequest){
		"refused for that": func(d *clusterHost, req v1alpha1.OperationRequest) {
			way := d.ways()
			d.srv.Reset()
			before := d.srv.Effects()
			way.Store(waySilent)
			d.run(v1alpha1.StepEnterProviderRescue)
			way.Store(wayOpen)
			d.expectElsewhere(d.run(""), req, v1alpha1.StepEnterProviderRescue, before)
		},
		"withdrawn before ump's rescue system": withdrawn(v1alpha1.StepLoadImage),
		"withdrawn in ump's rescue system":     withdrawn(v1alpha1.StepCheckDisks),
		"withdrawn before the installer":       withdrawn(v1alpha1.StepRunInstaller),
	} {
		for _, person := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, then a person %v", name, person), func(t *testing.T) {
				t.Parallel()
				d, decision := s.ruledHost(t, robotType)
				ends(d, d.tries(decision))
				d.expectServer(installtest.SystemRunning)
				if dec := d.kept().Spec.Decision; !v1alpha1.TakenFromRule(dec) || dec.By != byMachine || dec.Hash != decision.Hash || dec.Free {
					t.Errorf("after the first attempt the decision is %+v", dec)
				}
				if person {
					d.claimed("")
				}
				for range 2 {
					d.clock.Add(time.Minute)
					d.once()
					before, ask := d.srv.Effects(), d.tries
					if person {
						ask = func(dec *v1alpha1.DiskDecision) v1alpha1.OperationRequest { return d.installs(dec) }
					}
					req := ask(decision)
					d.expectElsewhere(d.run(""), req, v1alpha1.StepCheck, before)
				}
			})
		}
	}
}

// TestInstallForClusterRuleStopped: meshi stops right after it made the rule's decision the
// machine's, and the server is started from its disks before it goes on. The check that
// runs once more ends the install as it finds the old system, and so does the step before
// the rescue system is armed, where that system took a while to answer.
func TestInstallForClusterRuleStopped(t *testing.T) {
	s := needSuite(t)
	for _, silent := range []bool{false, true} {
		t.Run(fmt.Sprintf("silent in the check %v", silent), func(t *testing.T) {
			t.Parallel()
			d, decision := s.ruledHost(t, robotType)
			way := d.ways()
			d.diskWrites, d.stopDiskWrite = 0, 1
			req := d.tries(decision)
			d.untilStopped()
			if dec, op := d.kept().Spec.Decision, d.host().Status.LastOperation; !v1alpha1.TakenFromRule(dec) || op.Step != v1alpha1.StepCheck {
				t.Fatalf("meshi stopped at %s, with the decision %+v", op.Step, dec)
			}
			d.startFromDisks(installtest.SystemRunning)
			before, step := d.srv.Effects(), v1alpha1.StepCheck
			if silent {
				way.Store(waySilent)
				step = v1alpha1.StepEnterProviderRescue
				d.run(step)
				way.Store(wayOpen)
			}
			d.expectElsewhere(d.run(""), req, step, before)
		})
	}
}

// TestInstallForClusterRuleQuiet: nothing answers on the server for a while during the
// machine's first attempt, so that the host says of no system that it runs there. The next
// attempt looks itself: it is refused as long as nothing answers, and once the server's own
// system runs; it goes through once the rescue system answers again.
func TestInstallForClusterRuleQuiet(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, step := range []string{v1alpha1.StepLook, v1alpha1.StepLoadImage, v1alpha1.StepWaitImage, v1alpha1.StepCheckDisks, v1alpha1.StepTakeDecision, v1alpha1.StepRunInstaller} {
			for _, own := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, from %s, then its own system %v", typ, step, own), func(t *testing.T) {
					t.Parallel()
					d, decision := s.ruledHost(t, typ)
					way := d.ways()
					d.tries(decision)
					d.run(step)
					way.Store(waySilent)
					h := d.run("")
					t.Log(h.Status.LastOperation.Message)
					if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsUnknown {
						t.Fatalf("the first attempt ended %s, and the host says %+v", op.State, w)
					}
					d.expectNotHeld(h)
					if dec := d.kept().Spec.Decision; !v1alpha1.TakenFromRule(dec) || dec.Hash != decision.Hash {
						t.Errorf("after the first attempt the decision is %+v", dec)
					}

					again := func(after time.Duration) (*v1alpha1.MeshiHost, v1alpha1.OperationRequest, []string) {
						d.clock.Add(after)
						d.once()
						before := d.srv.Effects()
						req := d.tries(decision)
						return d.run(""), req, before
					}
					h, req, before := again(time.Minute)
					want := "check of install failed: " + v1alpha1.RuleElsewhereText(h)
					if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, want) || !strings.Contains(want, "decide about its disks once the claim is gone") {
						t.Errorf("while nothing answers it ended %s: %s\nwant: %s", op.State, op.Message, want)
					}
					if got := d.srv.Effects(); !slices.Equal(got, before) {
						t.Errorf("while nothing answers the server saw %q, before %q", got, before)
					}

					if own {
						d.startFromDisks(installtest.SystemRunning)
					}
					way.Store(wayOpen)
					h, req, before = again(5 * time.Minute)
					if own {
						d.expectElsewhere(h, req, v1alpha1.StepCheck, before)
						return
					}
					d.expectCluster(h, req)
				})
			}
		}
	}
}

// TestInstallForClusterStartLost: the store has the record that the installer starts, and
// meshi does not know: it chose the cleanup of an install that wrote nothing. The host says
// that its disks may be half-written, so all the rest says so too: the hold stays, and the
// decision is that install's. The machine's next attempt goes on from there.
func TestInstallForClusterStartLost(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, on := range []string{"empty disks", "disks to erase", "by the rule"} {
			t.Run(string(typ)+", "+on, func(t *testing.T) {
				t.Parallel()
				var d *clusterHost
				var decision *v1alpha1.DiskDecision
				switch on {
				case "empty disks":
					d, decision = s.clusterHost(t, rescueSetup{typ: typ}, nil)
				case "disks to erase":
					d, decision = s.clusterHost(t, rescueSetup{typ: typ}, &eraseWish)
				default:
					d, decision = s.ruledHost(t, typ)
				}
				d.losesStart()
				first := d.tries(decision)
				h := d.run("")
				t.Log(h.Status.LastOperation.Message)
				d.expectHalf(h, first)
				if d.srv.Count("install") > 0 {
					t.Error("the installer ran")
				}
				if msg := h.Status.LastOperation.Message; !strings.Contains(msg, "the disks may be half-written: its cluster installs again, or release it once the claim is gone") {
					t.Errorf("the message is %q", msg)
				}
				if !v1alpha1.HalfWritten(h) || h.Status.Installs[0].OldSystem {
					t.Errorf("installs %+v", h.Status.Installs)
				}
				if kept := d.kept(); kept.Spec.Decision.UsedBy != first.ID || kept.Status.Written == nil || kept.Status.Written.OperationID != first.ID {
					t.Errorf("the decision is %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
				}

				d.clock.Add(time.Minute)
				d.once()
				second := d.tries(decision)
				h = d.run("")
				if op := h.Status.LastOperation; op.ID != second.ID || op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("the second attempt ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				d.expectServer(installtest.SystemInstalled)
				d.expectNotHeld(h)
				if took := d.expectTook(second.ID); len(took.Tables) != 2 {
					t.Errorf("the partition tables of the two attempts are %q", took.Tables)
				}
				d.expectNowhere()
			})
		}
	}
}
