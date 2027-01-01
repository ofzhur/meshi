// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of what a give-back waits for, and of what ends it other than an erase: a
// person who gives up, a server that is gone, and objects that are deleted.

// notErasedNote is how the hold of a host begins that a person gave up.
const notErasedNote = "not erased: may hold the secrets of clusters/worker-1"

// TestGiveBackGivesUp: a person gives up, at each place where a give-back may be. The
// claim ends within a few looks, the host is held, and the note says how far the erase
// came, and what nobody could make sure of.
func TestGiveBackGivesUp(t *testing.T) {
	s := needSuite(t)
	refuses := func(d *takenHost) {
		d.refuses = func(int) *fakeAnswer {
			calls := d.calls
			last := calls[len(calls)-1]
			if strings.HasPrefix(last, http.MethodPost) && !strings.Contains(last, "/boot/") {
				return &fakeAnswer{status: http.StatusConflict, code: "RESET_FAILED"}
			}
			return nil
		}
	}
	for name, tc := range map[string]struct {
		before func(*takenHost)
		disks  v1alpha1.GiveBackDisks
		// note is what the hold says after its beginning, and system what the
		// server runs in the end.
		note   string
		none   bool // nothing of the note's beginning: nothing was to be erased
		system string
		erases int
	}{
		"with the order": {
			before: func(d *takenHost) {
				d.orders(v1alpha1.GiveBackErase, func(o *v1alpha1.HostGiveBack) { o.GiveUp = true })
			}, system: installtest.SystemOff,
		},
		"before the first step": {before: func(d *takenHost) { d.orders(v1alpha1.GiveBackErase, nil); d.once() }, system: installtest.SystemOff},
		"on the way into the rescue system": {
			before: func(d *takenHost) { d.orders(v1alpha1.GiveBackErase, nil); d.at(v1alpha1.StepEnterRescue) }, system: installtest.SystemOff,
		},
		"before the look at the disks": {
			before: func(d *takenHost) { d.orders(v1alpha1.GiveBackErase, nil); d.at(v1alpha1.StepCompare) }, system: installtest.SystemRescue,
		},
		"before the erase": {
			before: func(d *takenHost) { d.orders(v1alpha1.GiveBackErase, nil); d.at(v1alpha1.StepUnbootable) }, system: installtest.SystemRescue,
		},
		"in the middle of the erase": {
			before: func(d *takenHost) {
				d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = -1 })
				d.orders(v1alpha1.GiveBackErase, nil)
				d.erasing()
				d.once()
			},
			note: "; 0 of 2 disks are done, ", system: installtest.SystemRescue, erases: 1,
		},
		"in the middle of an erase that cannot be ended": {
			before: func(d *takenHost) {
				d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks, e.Stuck = -1, true })
				d.orders(v1alpha1.GiveBackErase, nil)
				d.erasing()
				d.once()
			},
			note: "; 0 of 2 disks are done, ", system: installtest.SystemOff, erases: 1,
		},
		"in the middle of an erase, with an ISP that switches nothing off": {
			before: func(d *takenHost) {
				d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks, e.Stuck = -1, true })
				d.orders(v1alpha1.GiveBackErase, nil)
				d.erasing()
				d.once()
				refuses(d)
			},
			note: "; 0 of 2 disks are done, S675NX0T123456 to 50 %, ZC1ABCDE to 50 %; an erase may still run there", system: installtest.SystemRescue, erases: 1,
		},
		"before the next try": {
			before: func(d *takenHost) {
				d.erasesAs(func(e *installtest.EraseAnswer) { e.Refuse = "something has mounted sda" })
				d.orders(v1alpha1.GiveBackErase, nil)
				d.waits(4)
			},
			system: installtest.SystemOff,
		},
		"with an ISP that switches nothing": {
			before: func(d *takenHost) { refuses(d); d.orders(v1alpha1.GiveBackErase, nil); d.waits(2) }, note: "; its old node may still run", system: installtest.SystemRunning,
		},
		"while the disks are to be kept": {
			before: func(d *takenHost) { refuses(d); d.orders(v1alpha1.GiveBackKeep, nil); d.waits(1) }, note: "; its old node may still run", system: installtest.SystemRunning,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			tc.before(d)
			d.givesUp()
			from := d.clock.Now()
			h := d.given()
			if took := d.clock.Now().Sub(from); took > 15*time.Minute {
				t.Errorf("giving up took %s", took)
			}
			d.expectEnded(h, notErasedNote+strings.TrimSuffix(tc.note, " "))
			d.expectHeldBack(h, notErasedNote+strings.TrimSuffix(tc.note, " "))
			if tc.note == "" && h.Spec.Hold.Note != notErasedNote {
				t.Errorf("the note is %q", h.Spec.Hold.Note)
			}
			if n := d.srv.Count("erase"); n != tc.erases {
				t.Errorf("%d erases, want %d", n, tc.erases)
			}
			if !v1alpha1.DisksGated(h) {
				t.Errorf("the disks are free: %+v", h.Status.Disks)
			}
			d.expectServer(tc.system)
			if !slices.ContainsFunc(d.audit.Events(), func(e audit.Event) bool {
				return e.Event == audit.GiveBackGivenUp && strings.HasPrefix(e.Details["message"], notErasedNote)
			}) {
				t.Errorf("the audit log does not say that somebody gave up: %+v", d.audit.Events())
			}
		})
	}
}

// TestGiveBackSwitchOff: the server has 15 minutes to shut down once its power button was
// pressed, and is switched off hard after that; so it is where the ISP does not press the
// button. Where the ISP switches nothing, the claim stays, and meshi tries again.
func TestGiveBackSwitchOff(t *testing.T) {
	s := needSuite(t)
	const kept = "its disks were kept"
	for _, typ := range bothTypes {
		t.Run(string(typ)+", the system ignores the button", func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: typ})
			d.ignoreButton(true)
			d.orders(v1alpha1.GiveBackKeep, nil)
			h := d.at(v1alpha1.StepSwitchOff)
			d.once() // presses
			from := d.clock.Now()
			for d.srv.System() == installtest.SystemRunning {
				if d.clock.Now().Sub(from) > time.Hour {
					t.Fatalf("the server runs on: %s", d.state(d.host()))
				}
				d.clock.Add(d.once().RequeueAfter)
				if h = d.host(); d.srv.System() == installtest.SystemRunning && h.Status.GiveBack.StoppedAt != nil {
					t.Fatalf("the server runs, and the host says that it stopped: %+v", h.Status.GiveBack)
				}
			}
			if took := d.clock.Now().Sub(from); took < buttonTakes || took > buttonTakes+3*time.Minute {
				t.Errorf("switched off hard after %s", took)
			}
			d.expectKept(d.given(), "the server was switched off; "+kept, kept)
			d.expectServer(installtest.SystemOff)
		})
	}
	t.Run("a server that is off", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType, off: true})
		d.orders(v1alpha1.GiveBackKeep, nil)
		d.expectKept(d.given(), "the server was switched off; "+kept, kept)
		if len(d.did()) > 0 {
			t.Errorf("the server saw %q", d.did())
		}
	})
	t.Run("the ISP switches nothing", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusConflict, Code: "RESET_FAILED"})
		d.orders(v1alpha1.GiveBackKeep, nil)
		h := d.waits(3)
		if st := h.Status.GiveBack; st.StoppedAt != nil || !strings.Contains(st.Message, "the server was not switched off: ") {
			t.Errorf("status.giveBack %+v", st)
		}
		d.expectServer(installtest.SystemRunning)
		d.expectNoneErased()
	})
}

// TestGiveBackMissing: the ISP does not list the server any more. Nothing runs there as
// far as meshi can know, so that the machine need not wait; the claim stays, since the
// server may come back, and is erased then.
func TestGiveBackMissing(t *testing.T) {
	s := needSuite(t)
	missing := func(t *testing.T, d *takenHost) *v1alpha1.MeshiHost {
		d.isListed(false)
		h := d.goesOn("the wait", func(h *v1alpha1.MeshiHost) bool {
			st := h.Status.GiveBack
			return st != nil && st.State == v1alpha1.GiveBackWaiting && !v1alpha1.OperationActive(h)
		})
		if st := h.Status.GiveBack; st.StoppedAt == nil || !strings.HasPrefix(st.Message, "account rescue does not list the server any more") || !strings.Contains(st.Message, "spec.giveBack.giveUp") {
			t.Errorf("status.giveBack %+v", st)
		}
		for range 5 {
			d.clock.Add(max(d.once().RequeueAfter, time.Hour))
		}
		if h = d.host(); h.Spec.ConsumerRef == nil || h.Status.GiveBack.State != v1alpha1.GiveBackWaiting || h.Status.Phase != v1alpha1.HostMissing {
			t.Errorf("after hours: %s", d.state(h))
		}
		return h
	}
	t.Run("before the order", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.isListed(false)
		d.orders(v1alpha1.GiveBackErase, nil)
		missing(t, d)
		d.expectNoneErased()
		d.isListed(true)
		d.expectFree(d.given())
	})
	t.Run("in the middle of the erase", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = 2 })
		d.orders(v1alpha1.GiveBackErase, nil)
		d.erasing()
		d.isListed(false)
		h := d.goesOn("the end", func(h *v1alpha1.MeshiHost) bool { return !v1alpha1.OperationActive(h) })
		if h.Status.Phase != v1alpha1.HostMissing || h.Spec.ConsumerRef != nil {
			t.Errorf("an erase that ran as the ISP's listing lost the server: %s", d.state(h))
		}
		d.isListed(true)
		d.once()
		h = d.host()
		d.expectEnded(h, "its disks were erased, and read back empty")
		if h.Status.Phase != v1alpha1.HostAvailable || h.Spec.Hold != nil || d.srv.Count("erase") != 1 {
			t.Errorf("listed again: %s", d.state(h))
		}
	})
	t.Run("and a person gives up", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.orders(v1alpha1.GiveBackErase, nil)
		missing(t, d)
		d.givesUp()
		h := d.given()
		d.expectEnded(h, notErasedNote)
		if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldGivenBack || !strings.HasPrefix(hold.Note, notErasedNote) || h.Status.Phase != v1alpha1.HostMissing {
			t.Errorf("the host is %s, held: %+v", h.Status.Phase, hold)
		}
		if len(d.did()) > 0 {
			t.Errorf("the server saw %q", d.did())
		}
	})
	t.Run("and nothing was written", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.neverInstalled()
		d.isListed(false)
		d.orders(v1alpha1.GiveBackErase, func(o *v1alpha1.HostGiveBack) { o.Provisioned = false })
		h := d.given()
		d.expectEnded(h, "nothing was written to the disks for it")
		if h.Spec.Hold != nil {
			t.Errorf("held: %+v", h.Spec.Hold)
		}
	})
}

// TestGiveBackAccount: the account is paused, or deleted. The give-back waits for it and
// says so; a person who gives up ends it. A try that has begun goes on while the account
// is paused.
func TestGiveBackAccount(t *testing.T) {
	s := needSuite(t)
	says := map[string]string{
		"paused":  "account rescue is paused: resume it; or give up (spec.giveBack.giveUp)",
		"deleted": "its account rescue does not exist: create it again, with the same name; or give up (spec.giveBack.giveUp)",
	}
	for how, says := range says {
		for _, giveUp := range []bool{false, true} {
			for _, when := range []string{"before the order", "in the middle of the erase"} {
				t.Run(how+" "+when+", given up "+map[bool]string{true: "yes", false: "no"}[giveUp], func(t *testing.T) {
					t.Parallel()
					d := s.takenHost(t, rescueSetup{typ: robotType})
					var acct *v1alpha1.MeshiAccount
					stop := func() {
						if how == "paused" {
							d.pause(true)
							return
						}
						var err error
						if acct, err = s.getAccount(d.key.Namespace, "rescue"); err != nil {
							t.Fatal(err)
						}
						if err := s.c.Delete(context.Background(), acct); err != nil {
							t.Fatal(err)
						}
					}
					if when == "before the order" {
						stop()
						d.orders(v1alpha1.GiveBackErase, nil)
					} else {
						d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = 3 })
						d.orders(v1alpha1.GiveBackErase, nil)
						d.erasing()
						stop()
					}
					if how == "paused" && when != "before the order" {
						// what has begun goes on, as every operation of several steps does
						if giveUp {
							d.givesUp()
							d.expectHeldBack(d.given(), notErasedNote)
						} else {
							d.expectFree(d.given())
						}
						return
					}
					h := d.goesOn("the wait for the account", func(h *v1alpha1.MeshiHost) bool {
						return h.Status.GiveBack != nil && h.Status.GiveBack.Message == says
					})
					if st := h.Status.GiveBack; st.State != v1alpha1.GiveBackWaiting || (st.StoppedAt != nil) != (when != "before the order") {
						t.Errorf("status.giveBack %+v", st)
					}
					if giveUp {
						d.givesUp()
						h = d.given()
						d.expectEnded(h, notErasedNote)
						d.expectHeldBack(h, notErasedNote)
						return
					}
					if how == "paused" {
						d.pause(false)
					} else {
						acct.ResourceVersion, acct.UID, acct.DeletionTimestamp, acct.Finalizers = "", "", nil, nil
						if err := s.c.Create(context.Background(), acct); err != nil {
							t.Fatal(err)
						}
					}
					d.expectFree(d.given())
				})
			}
		}
	}
}

// TestGiveBackDeletedHost: somebody deletes a claimed host with kubectl. It stays, with
// what is known of its disks, until its server was given back, also where its account was
// deleted; then it goes.
func TestGiveBackDeletedHost(t *testing.T) {
	s := needSuite(t)
	remove := func(d *takenHost) {
		h := d.host()
		if err := s.c.Delete(context.Background(), h); err != nil {
			d.t.Fatal(err)
		}
	}
	gone := func(t *testing.T, d *takenHost) {
		t.Helper()
		for i := 0; ; i++ {
			h, err := s.getHost(d.key.Namespace, d.key.Name)
			if apierrors.IsNotFound(err) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if i > 300 {
				t.Fatalf("the host does not go: %q, %s", h.Finalizers, d.state(h))
			}
			d.awaitBoot()
			d.clock.Add(d.once().RequeueAfter)
		}
		d.once() // (a look at a host that is gone does nothing)
		if !slices.ContainsFunc(d.audit.Events(), func(e audit.Event) bool { return e.Event == audit.GiveBackEnded }) {
			t.Errorf("the audit log has no end: %+v", d.audit.Events())
		}
	}
	for _, when := range []string{"before the order", "after the order", "in the middle of the erase"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.once()
			switch when {
			case "before the order":
				remove(d)
				for range 5 {
					d.clock.Add(max(d.once().RequeueAfter, time.Hour))
				}
				if h := d.host(); h.DeletionTimestamp.IsZero() || h.Spec.ConsumerRef == nil || len(d.srv.Effects()) > 0 || d.kept().Status.Claimed == nil {
					t.Fatalf("a deleted host without an order: %s", d.state(h))
				}
				d.orders(v1alpha1.GiveBackErase, nil)
			case "after the order":
				d.orders(v1alpha1.GiveBackErase, nil)
				remove(d)
			default:
				d.orders(v1alpha1.GiveBackErase, nil)
				d.erasing()
				remove(d)
			}
			gone(t, d)
			if d.srv.Count("erase") != 1 || d.srv.Disks().Disks[0].Table != "" {
				t.Errorf("%d erases, and the disks are %+v", d.srv.Count("erase"), d.srv.Disks().Disks)
			}
		})
	}
	t.Run("and its account too", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.once()
		remove(d)
		acct, err := s.getAccount(d.key.Namespace, "rescue")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.c.Delete(context.Background(), acct); err != nil {
			t.Fatal(err)
		}
		d.orders(v1alpha1.GiveBackErase, nil)
		h := d.goesOn("the wait for the account", func(h *v1alpha1.MeshiHost) bool {
			return h.Status.GiveBack != nil && h.Status.GiveBack.State == v1alpha1.GiveBackWaiting
		})
		if !strings.Contains(h.Status.GiveBack.Message, "does not exist") {
			t.Errorf("status.giveBack %+v", h.Status.GiveBack)
		}
		d.givesUp()
		gone(t, d)
		d.expectNoneErased()
	})
}

// TestGiveBackClaimedByHand: a claim that somebody made with kubectl gets its finalizer
// from meshi, and loses it with the claim.
func TestGiveBackClaimedByHand(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.neverInstalled()
	d.claimed("")
	d.once()
	if h := d.host(); len(h.Finalizers) > 0 {
		t.Fatalf("a host that nobody claimed has %q", h.Finalizers)
	}
	d.claimIs(&corev1.ObjectReference{Kind: "ConfigMap", Name: "by-hand"})
	d.once()
	if h := d.host(); !slices.Equal(h.Finalizers, []string{v1alpha1.FinalizerClaimed}) {
		t.Errorf("a claimed host has %q", h.Finalizers)
	}
	d.claimed("")
	d.once()
	if h := d.host(); len(h.Finalizers) > 0 || h.Status.GiveBack != nil {
		t.Errorf("after the claim the host has %q, and %+v", h.Finalizers, h.Status.GiveBack)
	}
}

// TestGiveBackDuringInstall: the order comes while the cluster's install runs. The install
// is cancelled as a person cancels one, with its cleanup, and then the server is given
// back: erased where the installer may have written, and else as it was.
func TestGiveBackDuringInstall(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		step  string
		wrote bool
	}{
		{v1alpha1.StepCheck, false}, {v1alpha1.StepLoadImage, false}, {v1alpha1.StepRunInstaller, true}, {v1alpha1.StepBootFromDisks, true}, {v1alpha1.StepVerify, true},
	} {
		for _, typ := range bothTypes {
			t.Run(tc.step+", "+string(typ), func(t *testing.T) {
				t.Parallel()
				c, _ := s.clusterHost(t, rescueSetup{typ: typ, machine: looksAtDisks(nil)}, nil)
				req := c.tries(nil)
				if tc.step == v1alpha1.StepCheck {
					c.asksAs(byMachine, nil, false)
				} else {
					c.run(tc.step)
				}
				d := &takenHost{clusterHost: c, left: c.srv.Disks()}
				if tc.wrote {
					d.once()
				}
				d.orders(v1alpha1.GiveBackErase, func(o *v1alpha1.HostGiveBack) { o.Provisioned = false })
				h := d.goesOn("the end of the install", func(h *v1alpha1.MeshiHost) bool {
					op := h.Status.LastOperation
					return op != nil && op.Action == v1alpha1.ActionGiveBack || op != nil && isFinal(op.State) || isGiven(h)
				})
				if op := h.Status.LastOperation; tc.step != v1alpha1.StepCheck && (op == nil || op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "cancelled")) {
					t.Errorf("the install ended %+v", op)
				}
				h = d.given()
				if h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable {
					t.Errorf("the host is %s, held: %+v, %s", h.Status.Phase, h.Spec.Hold, h.Status.GiveBack.Message)
				}
				d.expectNowhere()
				d.expectSecret("")
				if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Status != metav1.ConditionTrue && c.Reason != v1alpha1.DisksFreeNotLooked {
					t.Errorf("the condition DisksFree is %+v", c)
				}
				if tc.wrote && d.kept().Status.Claimed != nil {
					t.Errorf("the record is still there: %+v", d.kept().Status.Claimed)
				}
			})
		}
	}
}

// TestGiveBackAfterOther: any other operation that runs as the order comes goes on to its
// end, and the give-back after it.
func TestGiveBackAfterOther(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.robot.Fail(fakehetzner.Failure{Method: http.MethodGet, Path: "/reset/*", Status: http.StatusTooManyRequests, Code: "RATE_LIMIT_EXCEEDED", Times: 1})
	req := d.ask(v1alpha1.ActionInspect, nil)
	d.orders(v1alpha1.GiveBackErase, nil)
	h := d.goesOn("the end of the inspection", func(h *v1alpha1.MeshiHost) bool {
		op := h.Status.LastOperation
		return op != nil && op.ID == req.ID && isFinal(op.State)
	})
	if h.Status.GiveBack == nil {
		t.Errorf("the host does not say that it is to be given back")
	}
	d.expectFree(d.given())
}
