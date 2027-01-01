// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The tests of a give-back, on a host that a machine of a cluster has. Most of them
// begin on a server whose disks say that the cluster's node runs from them, with the
// record that its install left (takenHost); TestGiveBackAfterInstall has it installed.

// takenID is the operation that installed the cluster's node on a takenHost.
const takenID = "machine-4f1c2d3e-5a6b-4c7d-8e9f-0a1b2c3d4e5f-1"

// takenHost is a host that a machine of a cluster claimed, and whose disks it took.
type takenHost struct {
	*clusterHost
	// left are the disks as the cluster left them.
	left *umpdisks.Survey
	// began is how much the server had seen when the order came, and idle how much as it
	// was restarted and had nothing to start: nobody waits for that one again (goesOn).
	began, idle int
}

// takenHost makes such a server. Talos has no SSH, so meshi logs in to it only where
// the host has a login of its own (letsIn).
func (s *testSuite) takenHost(t *testing.T, setup rescueSetup) *takenHost {
	t.Helper()
	setup.refuses = true
	setup.machine = looksAtDisks(setup.machine)
	d := &takenHost{clusterHost: &clusterHost{talosHost: s.installHost(t, setup).takesTalos(nil, "")}}
	d.action = v1alpha1.ActionGiveBack
	d.keepSurvey()
	d.left = d.srv.Disks()
	d.claimed("worker-1")
	d.setStatus(func(h *v1alpha1.MeshiHost) {
		at := metav1.NewTime(d.clock.Now().Add(-24 * time.Hour))
		h.Status.Installs = []v1alpha1.HostInstall{{
			OperationID: takenID, Profile: talosProfile, ProfileSource: "published", State: v1alpha1.InstallSucceeded, By: byMachine, System: "Talos (v1.15.0)", StartedAt: &at, FinishedAt: &at,
		}}
		h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Reason: "Talos has no SSH", Gate: true}
	})
	d.takes(d.left, nil)
	return d
}

// looksAtDisks has the look at the disks in the rescue system find what is on the
// server's disks, and not a recording.
func looksAtDisks(change func(*installtest.Options)) func(*installtest.Options) {
	return func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line == inspect.LookCommand && c.System == installtest.SystemRescue {
				c.Line = umpdisks.Command
				return 0, false
			}
			return exec(c)
		}
		if change != nil {
			change(o)
		}
	}
}

// takes writes the record of the disks that the cluster took: all of the look, with the
// system on the first one that has a partition table.
func (d *takenHost) takes(survey *umpdisks.Survey, change func(*v1alpha1.DisksClaimed)) {
	d.t.Helper()
	w := &umpdisks.Written{}
	for _, disk := range survey.Disks {
		use := umpdisks.UseErase
		if disk.Table != "" && len(w.Tables) == 0 {
			use, w.Tables = umpdisks.UseSystem, []string{disk.Table}
		}
		w.Disks = append(w.Disks, umpdisks.DiskRef{Key: disk.Key, IDs: disk.IDs, Table: disk.Table, Model: disk.Model, Size: disk.Size, Use: use})
	}
	kept := keptWritten(w, takenID, d.clock.Now().Add(-24*time.Hour))
	d.setDisksStatus(func(k *v1alpha1.MeshiHostDisks) {
		k.Status.Survey = nil
		k.Status.Claimed = &v1alpha1.DisksClaimed{
			Consumer: v1alpha1.HostConsumer{Namespace: "clusters", Name: "worker-1"}, OperationID: takenID, At: kept.At, Disks: kept.Disks, Tables: kept.Tables,
		}
		if change != nil {
			change(k.Status.Claimed)
		}
	})
}

// setDisksStatus changes the status of the host's MeshiHostDisks.
func (d *takenHost) setDisksStatus(mutate func(*v1alpha1.MeshiHostDisks)) {
	d.t.Helper()
	ctx := context.Background()
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var kept v1alpha1.MeshiHostDisks
		if err := d.s.c.Get(ctx, d.key, &kept); err != nil {
			return err
		}
		mutate(&kept)
		return d.s.c.Status().Update(ctx, &kept)
	}); err != nil {
		d.t.Fatalf("changing what is known of the disks: %v", err)
	}
}

// noRecord takes the record of the disks away.
func (d *takenHost) noRecord() {
	d.setDisksStatus(func(k *v1alpha1.MeshiHostDisks) { k.Status.Claimed = nil })
}

// neverInstalled is a host that the machine claimed, and nothing else.
func (d *takenHost) neverInstalled() {
	d.noRecord()
	d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Installs, h.Status.Disks = nil, nil })
}

// orders gives the host back, as the machine or a person with kubectl does.
func (d *takenHost) orders(disks v1alpha1.GiveBackDisks, change func(*v1alpha1.HostGiveBack)) {
	d.t.Helper()
	at := metav1.NewTime(d.clock.Now())
	order := &v1alpha1.HostGiveBack{Disks: disks, By: "anna", At: &at, Provisioned: true}
	if change != nil {
		change(order)
	}
	d.began = len(d.srv.Effects())
	d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.GiveBack = order })
}

// givesUp has a person give up.
func (d *takenHost) givesUp() {
	d.t.Helper()
	d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
		if h.Spec.GiveBack != nil {
			h.Spec.GiveBack.GiveUp = true
		}
	})
}

// goesOn has meshi go on, over all operations, until there says that it is where the
// test wants it (what names that). The clock goes on by what the last look asked for.
func (d *takenHost) goesOn(what string, there func(*v1alpha1.MeshiHost) bool) *v1alpha1.MeshiHost {
	d.t.Helper()
	still := 0
	for i := range 3000 {
		if saw := len(d.srv.Effects()); saw != d.idle {
			if d.awaitBoot(); d.srv.System() == installtest.SystemBooting {
				d.idle = saw
			}
		}
		stopping := d.srv.System() == installtest.SystemStopping
		res := d.once()
		h := d.host()
		if there(h) {
			return h
		}
		if stopping {
			d.awaitShutdown()
		}
		if still++; res.RequeueAfter > 0 {
			still = 0
		}
		if still > 5 {
			d.t.Fatalf("meshi waits for nothing, and did not get to %s: %s", what, d.state(h))
		}
		d.clock.Add(res.RequeueAfter)
		if op := h.Status.LastOperation; i > 10 && op != nil && op.Step == v1alpha1.StepEnterRescue && op.Cleanup == nil && !isFinal(op.State) && res.RequeueAfter == rescueLook {
			d.clock.Add(time.Minute)
		}
	}
	d.t.Fatalf("meshi did not get to %s: %s", what, d.state(d.host()))
	return nil
}

// state says how far a host is.
func (d *takenHost) state(h *v1alpha1.MeshiHost) string {
	raw, _ := json.Marshal([]any{h.Spec, h.Status.Phase, h.Status.GiveBack, h.Status.LastOperation})
	return fmt.Sprintf("%s\nthe server saw %q, and runs %s", raw, d.srv.Effects(), d.srv.System())
}

// isGiven says whether the claim ended, and the operation that ended it too.
func isGiven(h *v1alpha1.MeshiHost) bool {
	st := h.Status.GiveBack
	return st != nil && st.State == v1alpha1.GiveBackEnded && !v1alpha1.OperationActive(h)
}

// given has the give-back go on to its end.
func (d *takenHost) given() *v1alpha1.MeshiHost {
	d.t.Helper()
	d.goesOn("the end of the give-back", isGiven)
	d.once() // (whoever sees the host next)
	return d.host()
}

// at has the give-back go on to a step.
func (d *takenHost) at(step string) *v1alpha1.MeshiHost {
	d.t.Helper()
	return d.goesOn(step, func(h *v1alpha1.MeshiHost) bool {
		op := h.Status.LastOperation
		return op != nil && op.Action == v1alpha1.ActionGiveBack && !isFinal(op.State) && op.Cleanup == nil && op.Step == step
	})
}

// waits has the give-back go on until a try failed.
func (d *takenHost) waits(tries int32) *v1alpha1.MeshiHost {
	d.t.Helper()
	return d.goesOn(fmt.Sprintf("the end of try %d", tries), func(h *v1alpha1.MeshiHost) bool {
		st := h.Status.GiveBack
		return st != nil && st.Tries >= tries && st.State == v1alpha1.GiveBackWaiting && !v1alpha1.OperationActive(h)
	})
}

// did are the side effects that the server saw since the order.
func (d *takenHost) did() []string { return d.srv.Effects()[d.began:] }

// expectEnded checks what every end has: nothing of the claim is left, status.giveBack
// says how it ended, and the history, the audit log and the events do.
func (d *takenHost) expectEnded(h *v1alpha1.MeshiHost, says string) {
	d.t.Helper()
	st := h.Status.GiveBack
	if h.Spec.ConsumerRef != nil || h.Spec.GiveBack != nil || controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) || h.Annotations[v1alpha1.AnnotationOperation] != "" {
		d.t.Errorf("of the claim is left: %+v, %+v, %q, %q", h.Spec.ConsumerRef, h.Spec.GiveBack, h.Finalizers, h.Annotations)
	}
	if st == nil || st.State != v1alpha1.GiveBackEnded || st.StoppedAt == nil || st.NextAt != nil || !st.Consumer.Same(v1alpha1.HostConsumer{Namespace: "clusters", Name: "worker-1"}) ||
		!strings.HasPrefix(st.Message, "the claim of clusters/worker-1 ended: "+says) {
		d.t.Errorf("status.giveBack %+v\nwant in its message: %s", st, says)
	}
	if c := d.kept().Status.Claimed; c != nil {
		d.t.Errorf("the record of what the cluster took is still there: %+v", c)
	}
	var orders, ends []audit.Event
	for _, e := range d.audit.Events() {
		switch e.Event {
		case audit.GiveBackOrdered:
			orders = append(orders, e)
		case audit.GiveBackEnded:
			ends = append(ends, e)
		}
	}
	// (a meshi that stops right after it wrote that it saw the order tells nobody)
	untold := len(orders) == 0 && (d.stopped || d.lost != nil)
	if !untold && (len(orders) != 1 || orders[0].Details["consumer"] != "clusters/worker-1" || orders[0].Details["by"] != "anna") {
		d.t.Errorf("the audit log has the order %+v", orders)
	}
	if len(ends) == 0 || ends[0].Details["consumer"] != "clusters/worker-1" || !strings.Contains(ends[0].Details["message"], says) {
		d.t.Errorf("the audit log has the end %+v", ends)
	}
	if p := d.srv.Problems(); len(p) > 0 {
		d.t.Errorf("side effects without their record before them: %q", p)
	}
	d.expectNoSecrets()
	d.expectNothingClaimed(h)
}

// expectNothingClaimed looks for what nobody promises in what meshi wrote.
func (d *takenHost) expectNothingClaimed(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	events := drain(d.events)
	for _, e := range events {
		d.events.Events <- e
	}
	raw, err := json.Marshal([]any{h, d.audit.Events(), events, d.says})
	if err != nil {
		d.t.Fatal(err)
	}
	if text := strings.ToLower(string(raw) + d.logged.String()); strings.Contains(text, "securely") {
		d.t.Error("something says that the disks were erased securely")
	}
}

// expectFree checks a host whose disks were erased: it is free, and nothing is on them.
func (d *takenHost) expectFree(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	d.expectEnded(h, "its disks were erased, and read back empty")
	if h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable {
		d.t.Errorf("the host is %s, held: %+v", h.Status.Phase, h.Spec.Hold)
	}
	if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Status != metav1.ConditionTrue {
		d.t.Errorf("the condition DisksFree is %+v", c)
	}
	if st := h.Status.GiveBack; st.Total == 0 || st.Done != st.Total {
		d.t.Errorf("%d of %d bytes are erased", st.Done, st.Total)
	}
	kept := d.kept()
	if kept.Spec.Decision != nil || kept.Status.Written != nil || kept.Status.LastCheck != nil || kept.Status.Survey == nil {
		d.t.Errorf("of the disks is kept: decision %+v, written %+v, last check %+v, survey %v", kept.Spec.Decision, kept.Status.Written, kept.Status.LastCheck, kept.Status.Survey != nil)
	}
	for _, disk := range d.srv.Disks().Disks {
		if disk.Word != umpdisks.Blank {
			d.t.Errorf("disk %s is %s", disk.Name, disk.Word)
		}
	}
	d.expectWaitsThere(h)
}

// expectWaitsThere checks that the server waits in the ISP's rescue system.
func (d *takenHost) expectWaitsThere(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	d.expectServer(installtest.SystemRescue)
	if w := h.Status.Waiting; w == nil || w.State != v1alpha1.WaitingReady || w.OperationID != h.Status.LastOperation.ID {
		d.t.Errorf("status.waiting %+v", w)
	}
}

// expectKept checks a host that is held since something of the cluster may be on its
// disks: note is what the hold says. Nothing was erased.
func (d *takenHost) expectKept(h *v1alpha1.MeshiHost, says, note string) {
	d.t.Helper()
	d.expectEnded(h, says)
	d.expectHeldBack(h, note)
	d.expectNoneErased()
	if v1alpha1.DisksGated(h) == (v1alpha1.DisksFreeCondition(h).Status == metav1.ConditionTrue) {
		d.t.Errorf("the condition DisksFree is %+v, and the gate %+v", v1alpha1.DisksFreeCondition(h), h.Status.Disks)
	}
}

// expectHeldBack checks the hold of a host that was given back.
func (d *takenHost) expectHeldBack(h *v1alpha1.MeshiHost, note string) {
	d.t.Helper()
	hold := h.Spec.Hold
	if hold == nil || hold.Reason != v1alpha1.HoldGivenBack || hold.By != "anna" || hold.At == nil || !strings.Contains(hold.Note, note) || h.Status.Phase != v1alpha1.HostHeld {
		d.t.Errorf("the host is %s, and held: %+v\nwant in the note: %s", h.Status.Phase, hold, note)
	}
}

// expectNoneErased checks that nothing was written to the disks.
func (d *takenHost) expectNoneErased() {
	d.t.Helper()
	if n := d.srv.Count("erase"); n != 0 {
		d.t.Errorf("%d erases", n)
	}
	now, left := d.srv.Disks(), *d.left
	now.Boot, left.Boot = "", "" // (the server may have started since)
	got, _ := json.Marshal(now)
	if want, _ := json.Marshal(&left); string(got) != string(want) {
		d.t.Errorf("the disks changed:\n%s\n%s", got, want)
	}
}

// TestGiveBackAfterInstall: the machine of a cluster has Talos installed on the host that
// it claimed, and gives it back. The disks are erased, and the server waits in the ISP's
// rescue system for the next one, which claims it right after. Nothing that meshi wrote
// has the machine configuration in it.
func TestGiveBackAfterInstall(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			c, _ := s.clusterHost(t, rescueSetup{typ: typ, machine: looksAtDisks(nil)}, nil)
			req := c.tries(nil)
			c.expectCluster(c.run(""), req)
			d := &takenHost{clusterHost: c}
			d.orders(v1alpha1.GiveBackErase, nil)
			d.expectFree(d.given())
			d.expectNowhere()

			// the next one takes it at once
			d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
				h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-2"}
			})
			d.once()
			h := d.host()
			if h.Status.Phase != v1alpha1.HostClaimed || !controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) || h.Status.GiveBack == nil || h.Status.GiveBack.Consumer.Name != "worker-1" {
				t.Errorf("the next claim: %s, %q, %+v", h.Status.Phase, h.Finalizers, h.Status.GiveBack)
			}
			if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Status != metav1.ConditionTrue {
				t.Errorf("the next one finds the condition DisksFree %+v", c)
			}
		})
	}
}

// TestGiveBackRows: what meshi knows decides what it does. Only the order to erase and
// the record of the machine that has the claim have disks erased. Where the cluster's
// system may be on them and nobody knows on which, the server is switched off, as it is
// for Keep. Where the cluster wrote nothing, the claim ends, and the server is not touched.
func TestGiveBackRows(t *testing.T) {
	s := needSuite(t)
	const (
		kept    = "its disks were kept: the old node of clusters/worker-1 runs again when the server starts from them"
		unknown = "nobody knows any more which of its disks clusters/worker-1 took, so nothing was erased: they may hold its secrets"
	)
	otherOne := func(d *takenHost) {
		d.setDisksStatus(func(k *v1alpha1.MeshiHostDisks) { k.Status.Claimed.Consumer.Name = "worker-7" })
		d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Installs = nil })
	}
	for name, tc := range map[string]struct {
		before func(*takenHost)
		disks  v1alpha1.GiveBackDisks
		order  func(*v1alpha1.HostGiveBack)
		// off: the server is switched off, and note is what the hold says; "" for a
		// host that is free.
		off  bool
		note string
	}{
		"erase": {disks: v1alpha1.GiveBackErase},
		"keep":  {disks: v1alpha1.GiveBackKeep, off: true, note: kept},
		"keep, with a note of the order": {
			disks: v1alpha1.GiveBackKeep, off: true, note: kept + "; for the forensics", order: func(o *v1alpha1.HostGiveBack) { o.ThenHold = "for the forensics" },
		},
		"no record, and the order says that it ran": {before: (*takenHost).neverInstalled, disks: v1alpha1.GiveBackErase, off: true, note: unknown},
		"no record, and an install that got to the installer": {
			before: (*takenHost).noRecord, disks: v1alpha1.GiveBackErase, off: true, note: unknown, order: func(o *v1alpha1.HostGiveBack) { o.Provisioned = false },
		},
		"no record, and the install's hold": {
			before: func(d *takenHost) {
				d.neverInstalled()
				d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
					h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, By: byMachine}
				})
			},
			disks: v1alpha1.GiveBackErase, off: true, note: unknown, order: func(o *v1alpha1.HostGiveBack) { o.Provisioned = false },
		},
		"another program's claim": {
			before: func(d *takenHost) {
				d.neverInstalled()
				d.claimIs(&corev1.ObjectReference{Kind: "BareMetalHost", Namespace: "clusters", Name: "worker-1"})
			},
			disks: v1alpha1.GiveBackErase, off: true, note: unknown, order: func(o *v1alpha1.HostGiveBack) { o.Provisioned = false },
		},
		"another machine's record, and the order says that it ran": {before: otherOne, disks: v1alpha1.GiveBackErase, off: true, note: unknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, typ := range bothTypes {
				d := s.takenHost(t, rescueSetup{typ: typ})
				if tc.before != nil {
					tc.before(d)
				}
				d.orders(tc.disks, tc.order)
				h := d.given()
				if !tc.off {
					d.expectFree(h)
					continue
				}
				if c := d.kept().Status.Claimed; c != nil && c.Consumer.Name == "worker-7" {
					d.noRecord() // (it is that machine's)
				}
				d.expectKept(h, "the server was switched off; "+tc.note[:20], tc.note)
				d.expectServer(installtest.SystemOff)
				d.expectSwitched(pressed + ": " + installtest.SystemRunning)
				if h.Status.Power != v1alpha1.PowerOff {
					t.Errorf("the power is %s", h.Status.Power)
				}
			}
		})
	}
}

// TestGiveBackNothingWritten: a claim that wrote nothing ends at once, and the server
// goes on as it is; a hold that the order asks for comes. A server that an install left
// in ump's rescue system goes to the ISP's, and waits there.
func TestGiveBackNothingWritten(t *testing.T) {
	s := needSuite(t)
	never := func(o *v1alpha1.HostGiveBack) { o.Provisioned = false }
	for _, hold := range []string{"", "the network card is broken"} {
		t.Run("hold: "+hold, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.neverInstalled()
			d.orders(v1alpha1.GiveBackErase, func(o *v1alpha1.HostGiveBack) { never(o); o.ThenHold = hold })
			h := d.given()
			d.expectEnded(h, "nothing was written to the disks for it")
			d.expectNoneErased()
			d.expectServer(installtest.SystemRunning)
			if len(d.did()) > 0 {
				t.Errorf("the server saw %q", d.did())
			}
			if hold != "" {
				d.expectHeldBack(h, hold)
			} else if h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable {
				t.Errorf("the host is %s, and held: %+v", h.Status.Phase, h.Spec.Hold)
			}
		})
	}
	t.Run("a machine whose install ended before it wrote", func(t *testing.T) {
		t.Parallel()
		d, _ := s.ruledHost(t, robotType)
		d.srv.Configure(func(o *installtest.Options) { o.ImageVersion = "2020.01.01" })
		req := d.tries(nil)
		h := d.run("")
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || d.kept().Status.Claimed != nil {
			t.Fatalf("the install ended %s: %s, and took %+v", op.State, op.Message, d.kept().Status.Claimed)
		}
		b := &takenHost{clusterHost: d, left: d.srv.Disks()}
		b.orders(v1alpha1.GiveBackErase, never)
		h = b.given()
		b.expectEnded(h, "nothing was written to the disks for it")
		b.expectNoneErased()
		if h.Spec.Hold != nil {
			t.Errorf("held: %+v", h.Spec.Hold)
		}
		b.expectServer(installtest.SystemRescue)
	})
}

// elseNote is what the hold says of a server with anotherSystem.
const elseNote = "there is something else on it than clusters/worker-1 left: nothing was erased"

// anotherSystem has another system than the cluster's on the server's first disk.
func (d *takenHost) anotherSystem() {
	d.t.Helper()
	survey := d.srv.Disks()
	survey.Disks[0].Table = "5e0c6b5b-5a0f-4d0b-8f8e-3f2d1c0b9a87"
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
	d.left = d.srv.Disks()
}

// letsIn has the system that runs on the server let meshi in, with a login that a person
// gave the host.
func (d *takenHost) letsIn() {
	d.t.Helper()
	d.letIn()
	d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
		h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey, HostKey: d.runningKey()}
	})
}

// TestGiveBackElse: something else than the cluster's system is on the disks. Nothing is
// erased, and the host is held. Where a person gave the host a login of its own, which
// says that another system than Talos runs there by now, meshi looks there first, and
// does not even restart the server.
func TestGiveBackElse(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ)+", nobody gets in", func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: typ})
			d.anotherSystem()
			d.orders(v1alpha1.GiveBackErase, nil)
			h := d.given()
			d.expectKept(h, elseNote, elseNote)
			d.expectWaitsThere(h)
			if !v1alpha1.DisksGated(h) {
				t.Errorf("the disks are free: %+v", h.Status.Disks)
			}
		})
		t.Run(string(typ)+", meshi gets in", func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: typ})
			d.letsIn()
			d.anotherSystem()
			d.orders(v1alpha1.GiveBackErase, nil)
			d.expectKept(d.given(), elseNote, elseNote)
			d.expectServer(installtest.SystemRunning)
			if len(d.did()) > 0 {
				t.Errorf("the server saw %q", d.did())
			}
		})
	}
	t.Run("the cluster's own lets meshi in", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.letsIn()
		d.orders(v1alpha1.GiveBackErase, nil)
		d.expectFree(d.given())
		if !strings.Contains(strings.Join(d.says, "\n"), "comparing the disks with what the cluster left on them") {
			t.Errorf("meshi did not look at the disks first: %q", d.says)
		}
	})
	t.Run("the look at a system that lets meshi in fails", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) {
			exec := o.Exec
			o.Exec = func(c *installtest.Command) (int, bool) {
				if c.Line == inspect.LookCommand && c.System == installtest.SystemRunning {
					return 1, true
				}
				return exec(c)
			}
		}})
		d.letsIn()
		d.orders(v1alpha1.GiveBackErase, nil)
		h := d.waits(1)
		if st := h.Status.GiveBack; !strings.Contains(st.Message, "the system that runs on the server lets meshi in, and may be somebody else's") || st.StoppedAt != nil || st.NextAt == nil {
			t.Errorf("status.giveBack %+v", st)
		}
		d.expectNoneErased()
		d.expectServer(installtest.SystemRunning)
		if len(d.did()) > 0 {
			t.Errorf("the server saw %q", d.did())
		}
	})
}
