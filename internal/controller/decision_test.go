// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

var eraseAll = umpdisks.Wish{Way: umpdisks.WayErase}

// decide writes a person's decision to the host's MeshiHostDisks as the
// API does: made from the survey kept (without one, from the wish alone),
// by anna at the test clock's now. It returns what it wrote.
func (d *lookHost) decide(w umpdisks.Wish, free bool) *v1alpha1.DiskDecision {
	d.t.Helper()
	kept := d.s.hostDisks(d.t, d.key)
	var survey *umpdisks.Survey
	if kept != nil {
		survey, _ = hostdisks.Decode(kept.Status.Survey)
	}
	decision, plan := hostdisks.Make(survey, w, umpdisks.Machine{})
	if decision == nil {
		d.t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(decision)
	if err != nil {
		d.t.Fatal(err)
	}
	now := d.clock.Now()
	out := &v1alpha1.DiskDecision{
		Text: text, Hash: decision.Hash(), Free: free, Source: v1alpha1.DecisionByPerson,
		By: "user:anna", At: metav1.NewTime(now), Expires: hostdisks.Expires(decision, now),
	}
	if survey != nil {
		out.Survey = kept.Status.Survey.Hash
	}
	d.writeDecision(out)
	return out
}

// writeDecision writes spec.decision of the host's MeshiHostDisks, as
// kubectl would; one that belongs to the host is made where there is
// none.
func (d *lookHost) writeDecision(decision *v1alpha1.DiskDecision) {
	d.t.Helper()
	if err := d.tryDecision(decision); err != nil {
		d.t.Fatalf("writing the decision: %v", err)
	}
}

func (d *lookHost) tryDecision(decision *v1alpha1.DiskDecision) error {
	ctx := context.Background()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var kept v1alpha1.MeshiHostDisks
		err := d.s.c.Get(ctx, d.key, &kept)
		if apierrors.IsNotFound(err) {
			kept = v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
			if err := controllerutil.SetControllerReference(d.host(), &kept, d.s.c.Scheme()); err != nil {
				return err
			}
			kept.Spec.Decision = decision
			return d.s.c.Create(ctx, &kept)
		}
		if err != nil {
			return err
		}
		kept.Spec.Decision = decision
		return d.s.c.Update(ctx, &kept)
	})
}

// look has the server answer recording and inspects it.
func (d *lookHost) look(recording string) (*v1alpha1.MeshiHost, v1alpha1.OperationRequest) {
	d.t.Helper()
	d.sshd.SetDisks(ofMachine(recording))
	return d.do(v1alpha1.ActionInspect)
}

// expectFree checks the host's DisksFree condition and where its
// decision is.
func expectFree(t *testing.T, h *v1alpha1.MeshiHost, status metav1.ConditionStatus, reason, message string, state v1alpha1.DisksDecisionState) {
	t.Helper()
	c := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionDisksFree)
	if c == nil || c.Status != status || c.Reason != reason || !strings.Contains(c.Message, message) {
		t.Errorf("DisksFree %+v, want %s %s %q", c, status, reason, message)
	}
	got := v1alpha1.DisksDecisionState("")
	if h.Status.Disks != nil {
		got = h.Status.Disks.Decision
	}
	if state == v1alpha1.DecisionNone {
		state = ""
	}
	if got != state {
		t.Errorf("status.disks.decision %q, want %q", got, state)
	}
}

// historyOf are the host's history entries of a type.
func historyOf(h *v1alpha1.MeshiHost, typ string) []v1alpha1.HistoryEntry {
	var out []v1alpha1.HistoryEntry
	for _, e := range h.Status.History {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// TestDecisionLifecycle: a look finds something and nobody decided; a
// decision holds until a look finds what it does not cover, holds again
// after a look that finds what it does, runs out after 30 days to the
// minute, is renewed by the same wish after a newer look, and is taken
// back. The host records each once; a reconcile without news writes
// nothing.
func TestDecisionLifecycle(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	h, _ := d.do(v1alpha1.ActionInspect)
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "there is something on its disks: decide what happens to it", v1alpha1.DecisionNone)
	if h.Status.Phase != v1alpha1.HostAvailable || h.Status.Disks.Gate {
		t.Errorf("an inspection gates the host: phase %s, %+v", h.Status.Phase, h.Status.Disks)
	}

	decidedAt := d.clock.Now()
	dec := d.decide(eraseAll, false)
	res := d.reconcile()
	h = d.host()
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna: ready to install", v1alpha1.DecisionDecided)
	if sd := h.Status.Disks; sd.Way != umpdisks.WayErase || sd.By != "user:anna" || sd.DecidedAt == nil || !sd.DecidedAt.Time.Equal(decidedAt) || sd.Word != v1alpha1.DisksHasData {
		t.Errorf("status.disks %+v", sd)
	}
	decided := historyOf(h, v1alpha1.HistoryDisksDecided)
	if len(decided) != 1 || decided[0].By != "user:anna" || !decided[0].Time.Time.Equal(decidedAt) || decided[0].Message != "erase everything: 7 things are lost, about 772 GB used" {
		t.Errorf("history %+v", decided)
	}
	if want := 30*24*time.Hour + time.Second; res.RequeueAfter != want {
		t.Errorf("the reconcile comes back after %s, want %s", res.RequeueAfter, want)
	}
	rv := h.ResourceVersion
	if d.reconcile(); d.host().ResourceVersion != rv {
		t.Error("a reconcile without news wrote the host")
	}

	// a new volume
	h, req := d.look(inspecttest.DisksDataMail)
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeChanged, `the disks changed since anna decided: data/mail (40 GB) is new`, v1alpha1.DecisionChanged)
	kept := s.hostDisks(t, d.key)
	if c := kept.Status.LastCheck; c == nil || c.OperationID != req.ID || c.Result != v1alpha1.DiskCheckDifferent || c.Decision != dec.Hash ||
		c.Survey != kept.Status.Survey.Hash || len(c.Differences) != 1 || !strings.Contains(c.Differences[0], "data/mail (40 GB) is new") {
		t.Errorf("last check %+v", c)
	}
	if changed := historyOf(h, v1alpha1.HistoryDisksChanged); len(changed) != 1 || !strings.Contains(changed[0].Message, "data/mail (40 GB) is new") {
		t.Errorf("history %+v", changed)
	}
	if h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("a look that finds a change fails: %+v", h.Status.LastOperation)
	}
	// the same again is no news
	h, _ = d.look(inspecttest.DisksDataMail)
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeChanged, "data/mail", v1alpha1.DecisionChanged)
	if changed := historyOf(h, v1alpha1.HistoryDisksChanged); len(changed) != 1 {
		t.Errorf("the same change is recorded again: %+v", changed)
	}
	// gone again: the decision holds
	h, _ = d.look(inspecttest.DisksData)
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided)
	if c := s.hostDisks(t, d.key).Status.LastCheck; c.Result != v1alpha1.DiskCheckSame || len(c.Differences) != 0 {
		t.Errorf("last check %+v", c)
	}
	// and back: Changed again, but the history told it once under this
	// decision
	h, _ = d.look(inspecttest.DisksDataMail)
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeChanged, "data/mail", v1alpha1.DecisionChanged)
	if changed := historyOf(h, v1alpha1.HistoryDisksChanged); len(changed) != 1 {
		t.Errorf("a change that came back is recorded again: %+v", changed)
	}
	h, _ = d.look(inspecttest.DisksData)
	if len(historyOf(h, v1alpha1.HistoryDisksDecided)) != 1 {
		t.Errorf("history %+v", h.Status.History)
	}

	// it runs out to the minute
	res = d.reconcile()
	expires := dec.Expires.Time
	if want := expires.Sub(d.clock.Now()) + time.Second; res.RequeueAfter != want {
		t.Fatalf("the reconcile comes back after %s, want %s", res.RequeueAfter, want)
	}
	d.clock.Add(res.RequeueAfter - 2*time.Second)
	res = d.reconcile()
	expectFree(t, d.host(), metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided)
	if res.RequeueAfter != 2*time.Second {
		t.Errorf("a second before: back after %s", res.RequeueAfter)
	}
	res = d.next(res)
	h = d.host()
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeRunOut, "the decision is older than 30 days", v1alpha1.DecisionRunOut)
	if runOut := historyOf(h, v1alpha1.HistoryDisksRunOut); len(runOut) != 1 || res.RequeueAfter != 0 {
		t.Errorf("history %+v, back after %s", runOut, res.RequeueAfter)
	}
	rv = h.ResourceVersion
	if d.clock.Add(time.Hour); d.reconcile().RequeueAfter != 0 || d.host().ResourceVersion != rv {
		t.Error("a decision that ran out is written again")
	}

	// renewed: the same wish after a newer look
	d.look(inspecttest.DisksData)
	renewed := d.decide(eraseAll, false)
	if renewed.Hash != dec.Hash {
		t.Errorf("the same wish of the same disks is another decision")
	}
	d.reconcile()
	h = d.host()
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided)
	if n := len(historyOf(h, v1alpha1.HistoryDisksDecided)); n != 2 || !h.Status.Disks.DecidedAt.Time.Equal(renewed.At.Time) {
		t.Errorf("renewed: %d decisions in the history, %+v", n, h.Status.Disks)
	}

	// taken back
	d.writeDecision(nil)
	d.reconcile()
	h = d.host()
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "decide what happens to it", v1alpha1.DecisionNone)
	if removed := historyOf(h, v1alpha1.HistoryDisksDecisionRemoved); len(removed) != 1 || h.Status.Disks.By != "" || h.Status.Disks.DecidedAt != nil || h.Status.Disks.Way != "" {
		t.Errorf("history %+v, status.disks %+v", removed, h.Status.Disks)
	}
	// nothing of it reached the server
	if n := len(d.sshd.Looks()); n != 7 {
		t.Errorf("%d looks, want 7", n)
	}
}

// TestDecisionChangedAfterStop: a meshi that stops between the survey of a
// look that found a change and the host's status still tells the change
// once: when the look runs again after the restart and finds the same,
// and when the request was removed while meshi was away.
func TestDecisionChangedAfterStop(t *testing.T) {
	s := needSuite(t)
	for _, name := range []string{"looked again", "request removed"} {
		t.Run(name, func(t *testing.T) {
			d := s.lookHost(t)
			d.do(v1alpha1.ActionInspect)
			dec := d.decide(eraseAll, false)
			d.reconcile()

			d.sshd.SetDisks(ofMachine(inspecttest.DisksDataMail))
			d.action = v1alpha1.ActionInspect
			d.clock.Add(time.Minute)
			req := d.request(false)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d.afterSurvey = cancel
			_, _ = d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key})
			d.afterSurvey = nil
			kept := s.hostDisks(t, d.key)
			if c := kept.Status.LastCheck; c == nil || c.OperationID != req.ID || c.Result != v1alpha1.DiskCheckDifferent || c.Decision != dec.Hash {
				t.Fatalf("meshi did not stop after the check: %+v", c)
			}
			if h := d.host(); len(historyOf(h, v1alpha1.HistoryDisksChanged)) != 0 || h.Status.Disks.Decision != v1alpha1.DecisionDecided {
				t.Fatalf("meshi did not stop before the host's status: %+v", h.Status.Disks)
			}

			d.restart()
			d.clock.Add(time.Minute)
			if name == "request removed" {
				d.removeRequest()
				d.reconcile()
			} else {
				d.finish(d.reconcile(), 5)
			}
			h := d.host()
			if op := h.Status.LastOperation; op == nil || op.ID != req.ID || !isFinal(op.State) {
				t.Fatalf("after the restart: %+v", op)
			}
			expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeChanged, "data/mail (40 GB) is new", v1alpha1.DecisionChanged)
			if changed := historyOf(h, v1alpha1.HistoryDisksChanged); len(changed) != 1 || !strings.Contains(changed[0].Message, "data/mail (40 GB) is new") {
				t.Errorf("history %+v", changed)
			}
			rv := h.ResourceVersion
			if d.reconcile(); d.host().ResourceVersion != rv {
				t.Error("a reconcile without news wrote the host")
			}
		})
	}
}

// gate sets status.disks.gate, as an acquisition that ended well does.
func (d *lookHost) gate() {
	d.t.Helper()
	patch := `{"status":{"disks":{"gate":true}}}`
	if d.host().Status.Disks == nil {
		patch = `{"status":{"disks":{"word":"NotLooked","gate":true}}}`
	}
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
	if err := d.s.c.Status().Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		d.t.Fatalf("setting the gate: %v", err)
	}
}

// TestDecisionGate: a gated host is Pending until its disks are free: a
// decision for an installation of one's own keeps it Pending, freeing the
// disks makes it Available, taking that back Pending again. A release
// with disks=free frees the disks as the last look found them; with
// disks=ask it takes the decision back.
func TestDecisionGate(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.look(inspecttest.DisksData)
	d.gate()
	d.reconcile()
	h := d.host()
	if h.Status.Phase != v1alpha1.HostPending || !h.Status.Disks.Gate {
		t.Fatalf("gated: phase %s, %+v", h.Status.Phase, h.Status.Disks)
	}

	d.decide(eraseAll, false)
	d.reconcile()
	if h = d.host(); h.Status.Phase != v1alpha1.HostPending {
		t.Errorf("decided: phase %s", h.Status.Phase)
	}
	d.decide(eraseAll, true)
	d.reconcile()
	h = d.host()
	expectFree(t, h, metav1.ConditionTrue, v1alpha1.DisksFreeFreed, "anna said on "+v1alpha1.DayText(d.clock.Now(), d.clock.Now())+" that its disks may be erased", v1alpha1.DecisionFree)
	if h.Status.Phase != v1alpha1.HostAvailable {
		t.Errorf("freed: phase %s", h.Status.Phase)
	}
	d.writeDecision(nil)
	d.reconcile()
	if h = d.host(); h.Status.Phase != v1alpha1.HostPending || !h.Status.Disks.Gate {
		t.Errorf("taken back: phase %s, %+v", h.Status.Phase, h.Status.Disks)
	}

	// left alone, then released with the disks free
	d.ask(v1alpha1.ActionHold, nil)
	d.reconcile()
	d.clock.Add(time.Minute)
	req := d.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseFree})
	d.reconcile()
	h = d.host()
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded ||
		op.Message != "released: the disks are kept, and may be erased, by others too; node-1 is Available" || h.Status.Phase != v1alpha1.HostAvailable {
		t.Errorf("phase %s, last operation %+v", h.Status.Phase, op)
	}
	kept := s.hostDisks(t, d.key)
	if dec := kept.Spec.Decision; dec == nil || dec.Source != v1alpha1.DecisionByRelease || !dec.Free || dec.By != "admin" ||
		dec.Survey != kept.Status.Survey.Hash || !dec.At.Time.Equal(d.clock.Now()) || dec.Expires == nil {
		t.Errorf("decision %+v", dec)
	}
	expectFree(t, h, metav1.ConditionTrue, v1alpha1.DisksFreeFreed, "admin said on", v1alpha1.DecisionFree)
	freed := d.audit.Named(audit.DisksDecided)
	if len(freed) != 1 || freed[0].Actor.Name != "meshi:"+auditActor || freed[0].Details["source"] != string(v1alpha1.DecisionByRelease) ||
		freed[0].Details["free"] != "true" || freed[0].Details["hash"] != kept.Spec.Decision.Hash || freed[0].Details["lost"] != "7" ||
		freed[0].Details["requestedBy"] != "admin" || freed[0].Details["operationID"] != req.ID || freed[0].Target.Name != d.key.Name {
		t.Errorf("audit %+v", freed)
	}

	// left alone, then released asking the next one
	d.ask(v1alpha1.ActionHold, nil)
	d.reconcile()
	req = d.ask(v1alpha1.ActionRelease, nil)
	d.reconcile()
	h = d.host()
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || op.Message != "released: the disks are kept; node-1 is Pending" || h.Status.Phase != v1alpha1.HostPending {
		t.Errorf("phase %s, last operation %+v", h.Status.Phase, op)
	}
	if kept := s.hostDisks(t, d.key); kept.Spec.Decision != nil || kept.Status.Survey == nil {
		t.Errorf("the decision is kept, or the survey gone: %+v", kept)
	}
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "decide what happens to it", v1alpha1.DecisionNone)
	removed := d.audit.Named(audit.DisksDecisionRemoved)
	if len(removed) != 1 || removed[0].Details["source"] != string(v1alpha1.DecisionByRelease) || removed[0].Details["operationID"] != req.ID {
		t.Errorf("audit %+v", removed)
	}
	// a release without a decision takes nothing back
	d.ask(v1alpha1.ActionHold, nil)
	d.reconcile()
	d.ask(v1alpha1.ActionRelease, nil)
	d.reconcile()
	if n := len(d.audit.Named(audit.DisksDecisionRemoved)); n != 1 {
		t.Errorf("%d decisions taken back", n)
	}
}

// TestDecisionKeepsData: a host whose data a person decided to keep is not
// for others, with the gate or without it, also once the decision ran out,
// and where somebody wrote free beside it: it is Pending, and a release does
// not free its disks. Taking the decision back ends that.
func TestDecisionKeepsData(t *testing.T) {
	s := needSuite(t)
	for _, gated := range []bool{false, true} {
		t.Run(fmt.Sprintf("gate %v", gated), func(t *testing.T) {
			d := s.lookHost(t)
			d.look(inspecttest.DisksOldSystem)
			if gated {
				d.gate()
			}
			dec := d.decide(umpdisks.Wish{Way: umpdisks.WayKeep}, true)
			d.reconcile()
			h := d.host()
			expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeKeepsData, "its data is to be kept: it can be installed, not claimed", v1alpha1.DecisionDecided)
			if h.Status.Phase != v1alpha1.HostPending || h.Status.Disks.Way != v1alpha1.DisksWayKeep || h.Status.Disks.Gate != gated {
				t.Errorf("phase %s, %+v", h.Status.Phase, h.Status.Disks)
			}

			d.ask(v1alpha1.ActionHold, nil)
			d.reconcile()
			req := d.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseFree})
			d.reconcile()
			h = d.host()
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "a server whose data is kept is not for others") {
				t.Errorf("released: %+v", op)
			}
			if kept := s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.Hash != dec.Hash || h.Spec.Hold == nil {
				t.Errorf("decision %+v, hold %+v", kept.Spec.Decision, h.Spec.Hold)
			}
			d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })

			expired := *dec
			expired.Expires = &metav1.Time{Time: d.clock.Now().Add(-time.Minute)}
			d.writeDecision(&expired)
			d.reconcile()
			h = d.host()
			expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeRunOut, "the decision is older than 30 days", v1alpha1.DecisionRunOut)
			if h.Status.Phase != v1alpha1.HostPending {
				t.Errorf("run out: phase %s", h.Status.Phase)
			}

			d.writeDecision(nil)
			d.reconcile()
			want := v1alpha1.HostAvailable
			if gated {
				want = v1alpha1.HostPending
			}
			if h = d.host(); h.Status.Phase != want {
				t.Errorf("taken back: phase %s, want %s", h.Status.Phase, want)
			}
		})
	}
}

// TestDecisionAfterACancel: a decision that frees the disks for others runs out
// some time after somebody cancelled an operation of several steps, and nothing else
// changes on the host. meshi looks at it by itself then, so that nobody is given its
// server any more.
func TestDecisionAfterACancel(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		ask func(*rescueHost)
		// step is where it is cancelled: nothing was sent to the server.
		step string
	}{
		"a move":     {func(d *rescueHost) { d.move(v1alpha1.ThenWait) }, v1alpha1.StepArmRescue},
		"an install": {func(d *rescueHost) { d.install(d.s.hostDisks(d.t, d.key).Spec.Decision) }, v1alpha1.StepEnterProviderRescue},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: cloudType})
			d.decideEraseOf(inspecttest.DisksData)
			d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision.Free = true })
			end := d.clock.Now().Add(v1alpha1.DecisionLife)
			d.once()
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Disks.Gate = true })
			if d.once(); d.host().Status.Phase != v1alpha1.HostAvailable || d.again < v1alpha1.DecisionLife-time.Hour {
				t.Fatalf("%s before, and looked at again in %s", d.host().Status.Phase, d.again)
			}
			tc.ask(d)
			d.run(tc.step)
			d.removeRequest()
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "cancelled: ") || h.Status.Phase != v1alpha1.HostAvailable {
				t.Fatalf("ended %s: %s; %s", op.State, op.Message, h.Status.Phase)
			}
			for looks := 0; d.clock.Now().Before(end); looks++ {
				if d.again == 0 || looks > 5 {
					t.Fatalf("after %d looks nobody looks at the host any more", looks)
				}
				d.clock.Add(d.again)
				d.once()
			}
			if h := d.host(); h.Status.Phase != v1alpha1.HostPending || h.Status.Disks.Decision != v1alpha1.DecisionRunOut {
				t.Errorf("the decision ran out, and the host is %s, its disks %+v", h.Status.Phase, h.Status.Disks)
			}
		})
	}
}

// TestReleaseFreeKeptMeanwhile: a person decides to keep the server's data
// while a release with disks=free is about to write its own decision. The
// person's stays, and the release ends as it does where that decision was
// there before.
func TestReleaseFreeKeptMeanwhile(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.look(inspecttest.DisksOldSystem)
	d.gate()
	d.ask(v1alpha1.ActionHold, nil)
	d.reconcile()
	keep := d.decide(umpdisks.Wish{Way: umpdisks.WayKeep}, false)
	d.writeDecision(nil)
	d.reconcile()
	meanwhile := false
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if o, ok := obj.(*v1alpha1.MeshiHostDisks); ok && o.Spec.Decision != nil && !meanwhile {
				meanwhile = true
				d.writeDecision(keep)
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	d.restart()
	req := d.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseFree})
	d.reconcile()
	h := d.host()
	if op := h.Status.LastOperation; !meanwhile || op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "a server whose data is kept is not for others") {
		t.Errorf("decided meanwhile: %v; %+v", meanwhile, op)
	}
	if kept := s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.Hash != keep.Hash || kept.Spec.Decision.Free || h.Spec.Hold == nil || h.Status.Phase == v1alpha1.HostAvailable {
		t.Errorf("decision %+v, hold %+v, %s", kept.Spec.Decision, h.Spec.Hold, h.Status.Phase)
	}
}

// TestReleaseOfAClaimedHost: a release asked for with kubectl does nothing on
// a host that a cluster claimed: neither the decision about its disks changes
// nor the claim, whether the claim was there before, or comes while the release
// reads what is known of the disks, or right before it removes a hold that
// somebody took off with kubectl.
func TestReleaseOfAClaimedHost(t *testing.T) {
	s := needSuite(t)
	const refused = "node-1 is claimed by meshimachine clusters/worker-1: what is on it is the cluster's"
	const before, reads, writes = "claimed before", "claimed while it reads the disks", "claimed right before it writes the host"
	for _, disks := range []string{v1alpha1.ReleaseAsk, v1alpha1.ReleaseFree} {
		for _, when := range []string{before, reads, writes} {
			if when == writes && disks == v1alpha1.ReleaseAsk {
				continue // the decision was taken back by then, while nobody had the host
			}
			t.Run(disks+", "+when, func(t *testing.T) {
				d := s.lookHost(t)
				d.look(inspecttest.DisksOldSystem)
				d.gate()
				dec := d.decide(eraseAll, true)
				d.reconcile()
				if when == writes {
					d.ask(v1alpha1.ActionHold, nil)
					d.reconcile()
				}
				if when == before {
					if err := d.claim(""); err != nil {
						t.Fatal(err)
					}
				}
				req, claimed := v1alpha1.OperationRequest{}, when == before
				claimNow := func() error {
					claimed = true
					if d.host().Spec.Hold != nil {
						s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
					}
					return d.claim("")
				}
				runs := func() bool {
					op := d.host().Status.LastOperation
					return op != nil && op.ID == req.ID && op.State == v1alpha1.OperationRunning
				}
				d.r.APIReader = interceptor.NewClient(s.c.(client.WithWatch), interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*v1alpha1.MeshiHostDisks); ok && when == reads && !claimed && runs() {
							if err := claimNow(); err != nil {
								return err
							}
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})
				d.r.Client = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
					Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if h, ok := obj.(*v1alpha1.MeshiHost); ok && when == writes && !claimed && h.Spec.Hold == nil && runs() {
							if err := claimNow(); err != nil {
								return err
							}
						}
						return c.Patch(ctx, obj, patch, opts...)
					},
				})
				req = d.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: disks})
				d.reconcile()
				h := d.host()
				if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Message != refused {
					t.Errorf("last operation %+v, want it refused", op)
				}
				if !claimed || h.Spec.ConsumerRef == nil || h.Status.Phase != v1alpha1.HostClaimed || h.Annotations[v1alpha1.AnnotationOperation] != "" {
					t.Errorf("claimed %v, consumer %+v, phase %s, still requested %q", claimed, h.Spec.ConsumerRef, h.Status.Phase, h.Annotations[v1alpha1.AnnotationOperation])
				}
				got, changed := s.hostDisks(t, d.key).Spec.Decision, len(d.audit.Named(audit.DisksDecided))+len(d.audit.Named(audit.DisksDecisionRemoved))
				if when == writes {
					// nobody had the host when the release freed its disks
					if got == nil || got.Source != v1alpha1.DecisionByRelease || changed != 1 {
						t.Errorf("decision %+v, %d in the audit log", got, changed)
					}
					return
				}
				if got == nil || got.Hash != dec.Hash || got.Source != v1alpha1.DecisionByPerson || got.By != "user:anna" || changed != 0 {
					t.Errorf("the decision is %+v, was %+v; %d in the audit log", got, dec, changed)
				}
			})
		}
	}
}

// TestReleaseClaimedWhileMeshiWasStopped: meshi stops right after a release ended the
// hold, and a cluster claims the host, which is free by then. The release runs again and
// is refused. What it had written stays: with disks=free its decision, with disks=ask
// that nobody decided.
func TestReleaseClaimedWhileMeshiWasStopped(t *testing.T) {
	s := needSuite(t)
	for disks, free := range map[string]metav1.ConditionStatus{v1alpha1.ReleaseAsk: metav1.ConditionFalse, v1alpha1.ReleaseFree: metav1.ConditionTrue} {
		t.Run(disks, func(t *testing.T) {
			d := s.lookHost(t)
			d.look(inspecttest.DisksOldSystem)
			d.gate()
			d.decide(eraseAll, false)
			d.ask(v1alpha1.ActionHold, nil)
			d.reconcile()
			req := d.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: disks})
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			d.r.Client = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					err := c.Patch(ctx, obj, patch, opts...)
					if _, ok := obj.(*v1alpha1.MeshiHost); ok {
						stop()
					}
					return err
				},
			})
			if _, err := d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key}); err == nil {
				t.Fatal("the controller did not stop")
			}
			if h := d.host(); h.Spec.Hold != nil || h.Status.LastOperation.ID != req.ID || h.Status.LastOperation.State != v1alpha1.OperationRunning {
				t.Fatalf("stopped: hold %+v, last operation %+v", h.Spec.Hold, h.Status.LastOperation)
			}
			if err := d.claim(""); err != nil {
				t.Fatal(err)
			}
			d.restart()
			d.reconcile()
			d.reconcile()
			h := d.host()
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Message != "node-1 is claimed by meshimachine clusters/worker-1: what is on it is the cluster's" {
				t.Errorf("last operation %+v", op)
			}
			if h.Spec.Hold != nil || h.Spec.ConsumerRef == nil || h.Status.Phase != v1alpha1.HostClaimed {
				t.Errorf("hold %+v, consumer %+v, phase %s", h.Spec.Hold, h.Spec.ConsumerRef, h.Status.Phase)
			}
			got := s.hostDisks(t, d.key).Spec.Decision
			if free == metav1.ConditionTrue && (got == nil || got.Source != v1alpha1.DecisionByRelease) || free == metav1.ConditionFalse && got != nil {
				t.Errorf("decision %+v", got)
			}
			if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Status != free {
				t.Errorf("DisksFree %+v, want %s", c, free)
			}
			if n := len(d.audit.Named(audit.DisksDecided)) + len(d.audit.Named(audit.DisksDecisionRemoved)); n != 1 {
				t.Errorf("%d decisions in the audit log, want 1", n)
			}
		})
	}
}

// TestHostGivenBack: a claimed host whose claim somebody takes away with kubectl is as it
// was before: nobody holds it, and what a person decided about its disks stands. So there
// is nothing to release, and a release asked for all the same takes that decision back.
func TestHostGivenBack(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.look(inspecttest.DisksOldSystem)
	d.gate()
	dec := d.decide(eraseAll, true)
	d.reconcile()
	if err := d.claim(""); err != nil {
		t.Fatal(err)
	}
	d.reconcile()
	if h := d.host(); h.Status.Phase != v1alpha1.HostClaimed {
		t.Fatalf("phase %s", h.Status.Phase)
	}
	s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = nil })
	d.reconcile()
	h, got := d.host(), s.hostDisks(t, d.key).Spec.Decision
	if h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable || got == nil || got.Hash != dec.Hash || got.By != "user:anna" {
		t.Fatalf("given back: hold %+v, phase %s, decision %+v", h.Spec.Hold, h.Status.Phase, got)
	}
	d.ask(v1alpha1.ActionRelease, nil)
	d.reconcile()
	h, got = d.host(), s.hostDisks(t, d.key).Spec.Decision
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "not held any more: the disks are kept; node-1 is Pending" ||
		h.Status.Phase != v1alpha1.HostPending || got != nil {
		t.Errorf("released: last operation %+v, phase %s, decision %+v", op, h.Status.Phase, got)
	}
}

// TestDecisionSeenByTheManager: the suite's running manager notes a
// decision about the disks on the host as it is made, changed and goes
// away: one that the API makes together with the object (a decision
// without a look on a host that had none), a change of it, and the object
// deleted.
func TestDecisionSeenByTheManager(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)
	name := cloudHost(fakehetzner.CloudWebFSN)
	free := func(reason string, state v1alpha1.DisksDecisionState, history string, n int) func(*v1alpha1.MeshiHost) error {
		return func(h *v1alpha1.MeshiHost) error {
			c := v1alpha1.DisksFreeCondition(h)
			got := v1alpha1.DisksDecisionState("")
			if h.Status.Disks != nil {
				got = h.Status.Disks.Decision
			}
			if c == nil || c.Reason != reason || got != state || (history != "" && len(historyOf(h, history)) != n) {
				return fmt.Errorf("DisksFree %+v, status.disks %+v", c, h.Status.Disks)
			}
			return nil
		}
	}
	h := s.waitHost(t, ns, name, "nobody looked", free(v1alpha1.DisksFreeNotLooked, "", "", 0))

	decision := func(w umpdisks.Wish, free bool, at time.Time) *v1alpha1.DiskDecision {
		d, plan := hostdisks.Make(nil, w, hostdisks.MachineOf(h))
		if d == nil {
			t.Fatalf("no decision: %+v", plan.Problems)
		}
		text, err := hostdisks.Text(d)
		if err != nil {
			t.Fatal(err)
		}
		return &v1alpha1.DiskDecision{Text: text, Hash: d.Hash(), Free: free, Source: v1alpha1.DecisionByPerson, By: "user:anna", At: metav1.NewTime(at.UTC().Truncate(time.Second))}
	}
	// made with the object, as the API does
	kept := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	if err := controllerutil.SetControllerReference(h, kept, s.c.Scheme()); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	kept.Spec.Decision = decision(umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowBlank}, false, at)
	if err := s.c.Create(context.Background(), kept); err != nil {
		t.Fatal(err)
	}
	s.waitHost(t, ns, name, "decided", free(v1alpha1.DisksFreeDecided, v1alpha1.DecisionDecided, v1alpha1.HistoryDisksDecided, 1))

	// changed: the disks freed for others
	change(t, s.c, kept, func(d *v1alpha1.MeshiHostDisks) {
		d.Spec.Decision = decision(umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowOldSystem}, true, at.Add(time.Minute))
	})
	s.waitHost(t, ns, name, "freed", free(v1alpha1.DisksFreeFreed, v1alpha1.DecisionFree, v1alpha1.HistoryDisksDecided, 2))

	// deleted: nothing is known of the disks any more
	if err := s.c.Delete(context.Background(), kept); err != nil {
		t.Fatal(err)
	}
	s.waitHost(t, ns, name, "forgotten", free(v1alpha1.DisksFreeNotLooked, "", v1alpha1.HistoryDisksDecisionRemoved, 1))
}

// TestDecisionKeepsDataSeenByTheManager: where the data is to be kept, the suite's
// running manager brings what the host says of its disks in line with every write
// that changes whether an install can start in the rescue system. The loop that looks
// at servers which wait, and the listing, make such writes, and none of the two reads
// the decision.
func TestDecisionKeepsDataSeenByTheManager(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)
	name := cloudHost(fakehetzner.CloudWebFSN)
	// (nothing else looks at the server meanwhile)
	s.changeAccount(t, ns, "cloud-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	h := s.waitHost(t, ns, name, "listed", func(*v1alpha1.MeshiHost) error { return nil })

	m, err := installtest.Start(installtest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.SetDisks(installtest.LVMSurvey()); err != nil {
		t.Fatal(err)
	}
	survey := m.Disks()
	survey.From = umpdisks.FromRescue
	seen := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	looked, err := hostdisks.Encode(survey, seen, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	d, plan := hostdisks.Make(survey, umpdisks.Wish{Way: umpdisks.WayKeep}, hostdisks.MachineOf(h))
	if d == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(d)
	if err != nil {
		t.Fatal(err)
	}
	kept := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	if err := controllerutil.SetControllerReference(h, kept, s.c.Scheme()); err != nil {
		t.Fatal(err)
	}
	if err := s.c.Create(context.Background(), kept); err != nil {
		t.Fatal(err)
	}
	direct := patcher{c: s.c, reader: s.c}
	if err := patchStatus(context.Background(), direct, kept, func(d *v1alpha1.MeshiHostDisks) { d.Status.Survey = looked }); err != nil {
		t.Fatal(err)
	}
	change(t, s.c, kept, func(k *v1alpha1.MeshiHostDisks) {
		k.Spec.Decision = &v1alpha1.DiskDecision{Text: text, Hash: d.Hash(), Survey: looked.Hash, Source: v1alpha1.DecisionByPerson, By: "user:anna", At: metav1.NewTime(seen.Add(time.Minute))}
	})
	says := func(want string) {
		t.Helper()
		s.waitHost(t, ns, name, want, func(h *v1alpha1.MeshiHost) error {
			if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Reason != v1alpha1.DisksFreeKeepsData || c.Message != want {
				return fmt.Errorf("DisksFree %+v", c)
			}
			return nil
		})
	}
	const cannot = "its data is to be kept, and an install cannot start in the rescue system: "
	says("its data is to be kept: it can be installed, not claimed")
	at := metav1.NewTime(seen)
	for _, tc := range []struct {
		state v1alpha1.WaitingState
		clean *bool
		want  string
	}{
		{v1alpha1.WaitingReady, new(true), "its data is to be kept: it can be installed from the rescue system that it waits in, not claimed"},
		{v1alpha1.WaitingReady, nil, cannot + "nobody knows whether its old system was shut down cleanly: " + v1alpha1.ThenInstall},
		{v1alpha1.WaitingReady, new(false), cannot + "its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: " + v1alpha1.ThenInstall},
		{v1alpha1.WaitingNotThere, nil, "its data is to be kept: it can be installed, not claimed"},
	} {
		if err := patchStatus(context.Background(), direct, h, func(h *v1alpha1.MeshiHost) {
			h.Status.Waiting = &v1alpha1.HostWaiting{State: tc.state, Message: "as somebody found it", Address: "192.0.2.11", HostKey: "ssh-ed25519 AAAA", Since: at, ReadyAt: &at, Clean: tc.clean}
		}); err != nil {
			t.Fatal(err)
		}
		says(tc.want)
	}
}

// TestNoteDisksLongBy: a name longer than the host's status keeps (one
// written with kubectl: the CRD counts characters, the status bytes) is
// noted once, not at every reconcile.
func TestNoteDisksLongBy(t *testing.T) {
	d, plan := hostdisks.Make(nil, umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowBlank}, umpdisks.Machine{})
	if d == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(d)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	by := strings.Repeat("ä", 200)
	kept := &v1alpha1.MeshiHostDisks{Spec: v1alpha1.MeshiHostDisksSpec{Decision: &v1alpha1.DiskDecision{
		Text: text, Hash: d.Hash(), Source: v1alpha1.DecisionByPerson, By: by, At: metav1.NewTime(at),
	}}}
	h := &v1alpha1.MeshiHost{}
	for i := range 3 {
		noteDisks(h, kept, at.Add(time.Duration(i+1)*time.Hour), nil)
	}
	decided := historyOf(h, v1alpha1.HistoryDisksDecided)
	if len(decided) != 1 || len(decided[0].By) > maxHistoryBy || !strings.HasPrefix(by, strings.TrimSuffix(decided[0].By, "...")) {
		t.Errorf("history %+v", decided)
	}
	if sd := h.Status.Disks; sd == nil || sd.By != decided[0].By || sd.Decision != v1alpha1.DecisionDecided {
		t.Errorf("status.disks %+v", sd)
	}
}

// TestReleaseFreeWithoutLook: nobody saw what is on the disks, so a
// release cannot free them; the host stays held and nothing is written.
func TestReleaseFreeWithoutLook(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.ask(v1alpha1.ActionHold, nil)
	d.reconcile()
	req := d.ask(v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseFree})
	d.reconcile()
	h := d.host()
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed ||
		op.Message != "nobody has looked at the disks of node-1: look at it first, or release it with disks=ask" || h.Spec.Hold == nil {
		t.Errorf("hold %+v, last operation %+v", h.Spec.Hold, op)
	}
	if kept := s.hostDisks(t, d.key); kept != nil {
		t.Errorf("something was written: %+v", kept)
	}
	if len(d.sshd.Looks()) != 0 {
		t.Error("the server was looked at")
	}
}

// TestDecisionWithoutLook: a decision made without a look holds without
// one, and does not run out.
func TestDecisionWithoutLook(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.reconcile()
	expectFree(t, d.host(), metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, "meshi has not read its disks", v1alpha1.DecisionNone)
	d.gate()
	d.reconcile()
	if h := d.host(); h.Status.Phase != v1alpha1.HostPending {
		t.Errorf("gated, not looked: phase %s", h.Status.Phase)
	}
	dec := d.decide(umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowOldSystem}, false)
	if dec.Survey != "" || dec.Expires != nil {
		t.Errorf("decision %+v", dec)
	}
	kept := s.hostDisks(t, d.key)
	if !metav1.IsControlledBy(kept, d.host()) || kept.Status.Survey != nil {
		t.Errorf("made %+v", kept)
	}
	res := d.reconcile()
	h := d.host()
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna: ready to install", v1alpha1.DecisionDecided)
	if res.RequeueAfter != 0 || h.Status.Disks.Word != v1alpha1.DisksNotLooked || h.Status.Phase != v1alpha1.HostPending {
		t.Errorf("back after %s, phase %s, %+v", res.RequeueAfter, h.Status.Phase, h.Status.Disks)
	}
	if e := historyOf(h, v1alpha1.HistoryDisksDecided); len(e) != 1 || e[0].Message != "without a look: only if it is blank or has an old system and nothing else" {
		t.Errorf("history %+v", e)
	}
}

// TestDecisionWrittenByHand: a decision that kubectl wrote is checked as
// one of the API: one that cannot be read leaves the host Undecided with
// the reason, once; what the CRD's rules refuse is never stored.
func TestDecisionWrittenByHand(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.look(inspecttest.DisksData)
	good := d.decide(eraseAll, false)
	d.reconcile()

	for name, tc := range map[string]struct {
		change func(*v1alpha1.DiskDecision)
		why    string
	}{
		"no JSON":        {func(dec *v1alpha1.DiskDecision) { dec.Text = "erase it all" }, "the decision is no JSON"},
		"other format":   {func(dec *v1alpha1.DiskDecision) { dec.Text = strings.Replace(dec.Text, `"format":1`, `"format":7`, 1) }, "format"},
		"other hash":     {func(dec *v1alpha1.DiskDecision) { dec.Hash = strings.Repeat("a", 64) }, "its hash is not that of its text"},
		"without survey": {func(dec *v1alpha1.DiskDecision) { dec.Survey = "" }, "names no survey"},
	} {
		dec := good.DeepCopy()
		tc.change(dec)
		d.writeDecision(dec)
		d.reconcile()
		h := d.host()
		expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "the decision about them cannot be read: ", v1alpha1.DecisionNone)
		if c := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionDisksFree); !strings.Contains(c.Message, tc.why) {
			t.Errorf("%s: %q", name, c.Message)
		}
		rv := h.ResourceVersion
		if d.reconcile(); d.host().ResourceVersion != rv {
			t.Errorf("%s: written again", name)
		}
		d.writeDecision(good)
		d.reconcile()
		expectFree(t, d.host(), metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided)
	}
	if n := len(historyOf(d.host(), v1alpha1.HistoryDisksDecisionRemoved)); n != 0 {
		t.Errorf("a decision that cannot be read is recorded as taken back: %d", n)
	}

	for name, tc := range map[string]struct {
		change func(*v1alpha1.DiskDecision)
		why    string
	}{
		"like of a person":   {func(dec *v1alpha1.DiskDecision) { dec.Like = "other-host" }, "like is only for a decision made the same as for another server (source Same)"},
		"policy of a person": {func(dec *v1alpha1.DiskDecision) { dec.Policy = "new-servers" }, "policy is only for a decision of the account's rule (source Policy)"},
		"too long":           {func(dec *v1alpha1.DiskDecision) { dec.Text = strings.Repeat("x", v1alpha1.MaxDiskDecision+1) }, "spec.decision.text"},
		"no hash":            {func(dec *v1alpha1.DiskDecision) { dec.Hash = "erase" }, "spec.decision.hash"},
		"other source":       {func(dec *v1alpha1.DiskDecision) { dec.Source = "Robot" }, "spec.decision.source"},
		"long note":          {func(dec *v1alpha1.DiskDecision) { dec.Note = strings.Repeat("n", v1alpha1.MaxDecisionNote+1) }, "spec.decision.note"},
	} {
		dec := good.DeepCopy()
		tc.change(dec)
		err := d.tryDecision(dec)
		if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if kept := s.hostDisks(t, d.key); !equality.Semantic.DeepEqual(kept.Spec.Decision, good) {
		t.Errorf("the decision changed: %+v", kept.Spec.Decision)
	}
}

// TestDecisionRestored: a MeshiHostDisks that comes back from a backup
// without its status keeps its decision; meshi has no look until the
// next one, which the decision then holds for again.
func TestDecisionRestored(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.look(inspecttest.DisksData)
	dec := d.decide(eraseAll, false)
	d.reconcile()
	ctx := context.Background()
	old := s.hostDisks(t, d.key)
	if err := s.c.Delete(ctx, old); err != nil {
		t.Fatal(err)
	}
	restored := &v1alpha1.MeshiHostDisks{
		ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name, OwnerReferences: old.OwnerReferences},
		Spec:       *old.Spec.DeepCopy(),
	}
	if err := s.c.Create(ctx, restored); err != nil {
		t.Fatal(err)
	}
	d.reconcile()
	h := d.host()
	expectFree(t, h, metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, "meshi has not read its disks", v1alpha1.DecisionDecided)
	if kept := s.hostDisks(t, d.key); !equality.Semantic.DeepEqual(kept.Spec.Decision, dec) {
		t.Errorf("the decision is not kept: %+v", kept.Spec.Decision)
	}
	h, _ = d.look(inspecttest.DisksData)
	expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided)
	if n := len(historyOf(h, v1alpha1.HistoryDisksDecided)); n != 1 {
		t.Errorf("%d decisions in the history", n)
	}
}

// TestUpgradeKeepsPhases: hosts that an earlier meshi stored, of every
// phase, with and without acquisition, keep their phase and what
// status.disks says when this one reconciles them (syncPhase); only the
// condition is new, and nothing is due later.
func TestUpgradeKeepsPhases(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	seen := metav1.NewTime(now.Add(-time.Hour))
	s, err := inspecttest.SurveyOf(inspecttest.DisksData)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := hostdisks.Encode(s, seen.Time, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	sum := hostdisks.Summary(s, seen.Time)
	scheme := runtime.NewScheme()
	// core: it looks for the Secrets of hosts' own logins
	if err := errors.Join(corev1.AddToScheme(scheme), v1alpha1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	listed := func(status metav1.ConditionStatus) []metav1.Condition {
		return []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: status, Reason: ReasonListed, Message: "listed", LastTransitionTime: seen}}
	}
	acquired := func(status metav1.ConditionStatus, reason string) []metav1.Condition {
		return append(listed(metav1.ConditionTrue), metav1.Condition{Type: v1alpha1.ConditionAcquired, Status: status, Reason: reason, Message: reason, LastTransitionTime: seen})
	}
	claim := &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
	for name, h := range map[string]*v1alpha1.MeshiHost{
		"available":     {Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: listed(metav1.ConditionTrue)}},
		"pending":       {Status: v1alpha1.MeshiHostStatus{Conditions: listed(metav1.ConditionTrue)}},
		"waits":         {Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: acquired(metav1.ConditionFalse, v1alpha1.AcquiredWaiting)}},
		"ruled-out":     {Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: acquired(metav1.ConditionFalse, v1alpha1.AcquiredRuledOut)}},
		"acquired":      {Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: acquired(metav1.ConditionTrue, v1alpha1.AcquiredAcquired)}},
		"grandfathered": {Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: acquired(metav1.ConditionTrue, v1alpha1.AcquiredGrandfathered)}},
		"not-required":  {Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: acquired(metav1.ConditionTrue, v1alpha1.AcquiredNotRequired)}},
		"claimed":       {Spec: v1alpha1.MeshiHostSpec{ConsumerRef: claim}, Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: listed(metav1.ConditionTrue)}},
		"held":          {Spec: v1alpha1.MeshiHostSpec{Hold: &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", At: &seen}}, Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: listed(metav1.ConditionTrue)}},
		"maintenance":   {Spec: v1alpha1.MeshiHostSpec{Maintenance: true}, Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: listed(metav1.ConditionTrue)}},
		"missing":       {Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: listed(metav1.ConditionFalse)}},
		"archived":      {Spec: v1alpha1.MeshiHostSpec{Archive: &v1alpha1.HostArchive{ArchivedAt: seen}}, Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &seen, Conditions: listed(metav1.ConditionTrue)}},
	} {
		for what, look := range map[string]bool{"no-look": false, "a-look": true} {
			g := h.DeepCopy()
			g.Namespace, g.Name, g.UID = "default", name+"-"+what, types.UID("uid-"+name+"-"+what)
			g.Spec.AccountRef, g.Spec.ServerID = v1alpha1.LocalReference{Name: "robot-main"}, "2345678"
			g.Status.History = []v1alpha1.HistoryEntry{{Time: seen, Type: v1alpha1.HistoryDiscovered}}
			g.Status.Phase = v1alpha1.ComputePhase(g)
			objs := []client.Object{g}
			if look {
				g.Status.Disks = sum.DeepCopy()
				d := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: g.Namespace, Name: g.Name}, Status: v1alpha1.MeshiHostDisksStatus{Survey: kept.DeepCopy()}}
				if err := controllerutil.SetControllerReference(g, d, scheme); err != nil {
					t.Fatal(err)
				}
				objs = append(objs, d)
			}
			before := g.DeepCopy()
			c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.MeshiHost{}, &v1alpha1.MeshiHostDisks{}).WithObjects(objs...).Build()
			r := &HostReconciler{Client: c, APIReader: c, Scheme: scheme, Recorder: events.NewFakeRecorder(100), Options: Options{Clock: &testClock{now: now}}.withDefaults(nil)}
			stored := &v1alpha1.MeshiHost{}
			if err := c.Get(context.Background(), client.ObjectKeyFromObject(g), stored); err != nil {
				t.Fatal(err)
			}
			res, err := r.syncPhase(context.Background(), stored)
			if err != nil {
				t.Fatalf("%s: %v", g.Name, err)
			}
			after := &v1alpha1.MeshiHost{}
			if err := c.Get(context.Background(), client.ObjectKeyFromObject(g), after); err != nil {
				t.Fatal(err)
			}
			if after.Status.Phase != before.Status.Phase || res.RequeueAfter != 0 {
				t.Errorf("%s: %s, was %s; back after %s", g.Name, after.Status.Phase, before.Status.Phase, res.RequeueAfter)
			}
			if !equality.Semantic.DeepEqual(after.Status.Disks, before.Status.Disks) || !equality.Semantic.DeepEqual(after.Status.History, before.Status.History) {
				t.Errorf("%s: status.disks %+v, was %+v; history %+v", g.Name, after.Status.Disks, before.Status.Disks, after.Status.History)
			}
			want := v1alpha1.DisksFreeNotLooked
			if look {
				want = v1alpha1.DisksFreeUndecided
			}
			if c := meta.FindStatusCondition(after.Status.Conditions, v1alpha1.ConditionDisksFree); c == nil || c.Reason != want {
				t.Errorf("%s: DisksFree %+v, want %s", g.Name, c, want)
			}
		}
	}
}

// TestHostCounts: the metrics count hosts by word, by DisksFree and by where
// their servers are, seen from the rescue system, without archived hosts, with
// every word, reason and state named.
func TestHostCounts(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	host := func(name string, word v1alpha1.DisksWord, reason string, archived bool) *v1alpha1.MeshiHost {
		h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name}}
		if word != "" {
			h.Status.Disks = &v1alpha1.HostDisks{Word: word}
		}
		if reason != "" {
			h.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionDisksFree, Status: metav1.ConditionFalse, Reason: reason}}
		}
		if archived {
			h.Spec.Archive = &v1alpha1.HostArchive{}
		}
		return h
	}
	waits := func(h *v1alpha1.MeshiHost, state v1alpha1.WaitingState) *v1alpha1.MeshiHost {
		h.Status.Waiting = &v1alpha1.HostWaiting{State: state}
		return h
	}
	missing := func(h *v1alpha1.MeshiHost) *v1alpha1.MeshiHost {
		h.Status.Conditions = append(h.Status.Conditions, metav1.Condition{Type: v1alpha1.ConditionListed, Status: metav1.ConditionFalse, Reason: "NotListed"})
		return h
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		host("a", v1alpha1.DisksHasData, v1alpha1.DisksFreeUndecided, false),
		waits(host("b", v1alpha1.DisksHasData, v1alpha1.DisksFreeDecided, false), v1alpha1.WaitingReady),
		missing(waits(host("c", v1alpha1.DisksBlank, v1alpha1.DisksFreeBlank, false), v1alpha1.WaitingReady)),
		host("d", "", "", false),
		waits(host("e", v1alpha1.DisksHasData, v1alpha1.DisksFreeUndecided, true), v1alpha1.WaitingReady),
	).Build()
	counts := &hostCounts{words: hostsCounted.words, free: hostsCounted.free, rescue: hostsCounted.rescue, giving: hostsCounted.giving}
	var reader client.Reader = c
	counts.hosts.Store(&reader)
	got := map[string]float64{}
	ch := make(chan prometheus.Metric, 100)
	counts.Collect(ch)
	close(ch)
	for m := range ch {
		var out dto.Metric
		if err := m.Write(&out); err != nil {
			t.Fatal(err)
		}
		got[out.GetLabel()[0].GetName()+"="+out.GetLabel()[0].GetValue()] = out.GetGauge().GetValue()
	}
	for k, want := range map[string]float64{
		"word=has-data": 2, "word=blank": 1, "word=not-looked": 1, "word=old-system": 0,
		"reason=Undecided": 1, "reason=Decided": 1, "reason=Blank": 1, "reason=Freed": 0, "reason=RunOut": 0, "reason=Changed": 0, "reason=NotLooked": 0,
		"state=Ready": 1, "state=Moving": 0, "state=NoAnswer": 0, "state=NotThere": 0,
	} {
		if v, ok := got[k]; !ok || v != want {
			t.Errorf("%s: %v (%v), want %v", k, v, ok, want)
		}
	}
}
