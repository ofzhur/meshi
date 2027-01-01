// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// halfNote is what the message of an install adds where the disks may be
// half-written.
const halfNote = "the disks may be half-written: install again, or release"

// halfWritten is an installHost after an install whose installer failed
// once it had begun to write: the server waits in ump's rescue system, the
// host is held for that install, and the decision is its own, with what
// it wrote to. Its installer succeeds from then on.
func (s *testSuite) halfWritten(t *testing.T, typ v1alpha1.ProviderType) (*rescueHost, *v1alpha1.DiskDecision, v1alpha1.OperationRequest) {
	t.Helper()
	d := s.installHost(t, rescueSetup{typ: typ, machine: func(o *installtest.Options) { o.Install = installtest.Fail }})
	d.keepSurvey()
	decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
	first := d.install(decision)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || d.srv.System() != installtest.SystemImage {
		t.Fatalf("the first install ended %s, the server runs %s: %s", op.State, d.srv.System(), op.Message)
	}
	if !v1alpha1.HalfWritten(h) {
		t.Fatalf("the host does not count as half-written: hold %+v, installs %+v", h.Spec.Hold, h.Status.Installs)
	}
	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
	return d, decision, first
}

// expectHalfKept checks that the host is as the half-written install left
// it: held for that install, its decision and what it wrote to (written)
// as they were. Its run may name the host keys of the rescue systems that a
// later install left the server in.
func (d *rescueHost) expectHalfKept(h *v1alpha1.MeshiHost, first v1alpha1.OperationRequest, written *v1alpha1.DisksWritten) {
	d.t.Helper()
	if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldInstall || hold.OperationID != first.ID || h.Status.Phase != v1alpha1.HostHeld {
		d.t.Errorf("hold %+v, %s", h.Spec.Hold, h.Status.Phase)
	}
	if !v1alpha1.HalfWritten(h) {
		d.t.Errorf("the host does not count as half-written any more: installs %+v", h.Status.Installs)
	}
	kept := d.s.hostDisks(d.t, d.key)
	if kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != first.ID {
		d.t.Errorf("the decision %+v", kept.Spec.Decision)
	}
	if w := kept.Status.Written; w != nil && written != nil {
		run, _ := readSavedRun(w.Run)
		run.Keys = nil
		if raw, err := json.Marshal(run); err == nil && w.Run != "" {
			w.Run = string(raw)
		}
	}
	if !reflect.DeepEqual(kept.Status.Written, written) {
		d.t.Errorf("written %+v, want %+v", kept.Status.Written, written)
	}
}

// TestInstallAfterHalfWritten: an install again after one that may have
// half-written the disks, which ends before its own installer writes: a
// person cancels it, its entry script refuses, its rescue image has no
// runner. Its cleanup never starts the server from the half-written disks
// (no boot-back, no reset after the install's own), and gives back the
// first install's hold, its mark on the decision and what it wrote to; the
// message says that the disks may be half-written. An install after that
// with the same decision is done.
func TestInstallAfterHalfWritten(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		typ  v1alpha1.ProviderType
		// at is the step at which the person cancels; "" for none.
		at      string
		machine func(*installtest.Options)
		message string
	}{
		{name: "cancelled at wait-image", typ: robotType, at: v1alpha1.StepWaitImage},
		{name: "cancelled at check-disks", typ: cloudType, at: v1alpha1.StepCheckDisks},
		{name: "cancelled at run-installer", typ: robotType, at: v1alpha1.StepRunInstaller},
		{name: "an entry script that refuses", typ: robotType, machine: func(o *installtest.Options) { o.Entry = installtest.Refuse }},
		{name: "a rescue image without the runner", typ: cloudType, machine: func(o *installtest.Options) { o.NoRunner = true }, message: "has no runner for the installer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision, first := s.halfWritten(t, tc.typ)
			written := d.s.hostDisks(t, d.key).Status.Written
			if tc.machine != nil {
				d.srv.Configure(tc.machine)
			}
			resets := d.srv.Count("reset")
			again := d.install(decision)
			if tc.at != "" {
				d.until(tc.at, func(h *v1alpha1.MeshiHost) bool {
					op := h.Status.LastOperation
					return op.ID == again.ID && op.Step == tc.at
				})
				d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
			}
			h := d.run("")
			op := h.Status.LastOperation
			if op.ID != again.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.message) || !strings.Contains(op.Message, halfNote) {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if op.Cleanup == nil || slices.Contains(op.Cleanup.Steps, v1alpha1.StepBootBack) || !slices.Contains(op.Cleanup.Steps, v1alpha1.StepRestoreHold) {
				t.Errorf("cleanup %+v", op.Cleanup)
			}
			if got := d.srv.System(); got != installtest.SystemImage && got != installtest.SystemRescue ||
				d.srv.Count("reset") != resets+1 || d.srv.Count("install") != 1 || d.srv.Count("reboot") != 0 {
				t.Errorf("the server runs %s: %q", got, d.srv.Effects())
			}
			if p := d.srv.Problems(); len(p) > 0 {
				t.Errorf("side effects without their record before them: %q", p)
			}
			d.expectHalfKept(h, first, written)

			d.srv.Configure(func(o *installtest.Options) { o.Entry, o.NoRunner = installtest.Succeed, false })
			third := d.install(decision)
			h = d.run("")
			if op := h.Status.LastOperation; op.ID != third.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("the third install ended %s: %s", op.State, op.Message)
			}
			if got := d.srv.System(); got != installtest.SystemInstalled {
				t.Errorf("the server runs %s", got)
			}
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision != nil || kept.Status.Written != nil {
				t.Errorf("after the install: decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
		})
	}
}

// TestInstallAfterHalfWrittenChanged: somebody repaired the server by hand
// after an install half-wrote it: its disk has another partition table
// than the install's plan gave it, and a system on it. The decision covers
// what the install wrote only while the table is the plan's: an install
// again with it writes nothing and leaves the server where it is.
func TestInstallAfterHalfWrittenChanged(t *testing.T) {
	s := needSuite(t)
	d, decision, first := s.halfWritten(t, robotType)
	written := d.s.hostDisks(t, d.key).Status.Written
	survey := d.srv.Disks()
	i := slices.IndexFunc(survey.Disks, func(disk umpdisks.Disk) bool { return disk.Name == "nvme0n1" })
	if i < 0 {
		t.Fatalf("no nvme0n1: %+v", survey.Disks)
	}
	disk := &survey.Disks[i]
	disk.Table, disk.Samples, disk.Word = "6c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e", "", ""
	survey.Things = append(survey.Things, umpdisks.Thing{
		Key: "repaired", On: []string{disk.Key}, Kind: umpdisks.KindPartition, Name: disk.Name + "p9", Holds: "ext4", Label: "root",
		Start: 1 << 20, Size: 20 << 30, Used: 4 << 30,
		Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "2e4f6a8b-0c1d-4e2f-8a3b-4c5d6e7f8091"}},
		Place:    []umpdisks.Identity{{Kind: umpdisks.IDPartition, Value: "8f7e6d5c-4b3a-4291-8e0f-1a2b3c4d5e6f"}},
	})
	survey.Systems = append(survey.Systems, umpdisks.System{Name: "Debian 13", ID: "debian", Version: "13", Root: "repaired"})
	if err := d.srv.SetDisks(survey); err != nil {
		t.Fatal(err)
	}
	before := d.srv.Disks()
	resets := d.srv.Count("reset")
	d.install(decision)
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "Nothing was written. node-1 stays in ump's rescue system. Since anna decided: ") ||
		!strings.Contains(op.Message, halfNote) {
		t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	if op.Cleanup == nil || slices.Contains(op.Cleanup.Steps, v1alpha1.StepBootBack) {
		t.Errorf("cleanup %+v", op.Cleanup)
	}
	if d.srv.Count("reset") != resets+1 || d.srv.Count("install") != 1 {
		t.Errorf("the server saw %q", d.srv.Effects())
	}
	if diffs := installDecisionFor(t, before).Check(d.srv.Disks(), nil); len(diffs) > 0 {
		t.Errorf("the disks changed: %+v", diffs)
	}
	if last := d.s.hostDisks(t, d.key).Status.LastCheck; last == nil || last.Result != v1alpha1.DiskCheckDifferent {
		t.Errorf("the check %+v", last)
	}
	d.expectHalfKept(h, first, written)
}

// TestInstallAcquireRescueHalfWritten: acquire-rescue, which ends by
// starting the server from its disks, does not run on a host whose disks
// an install may have half-written: nothing reaches the server.
func TestInstallAcquireRescueHalfWritten(t *testing.T) {
	s := needSuite(t)
	d, _, first := s.halfWritten(t, robotType)
	effects := d.srv.Effects()
	written := d.s.hostDisks(t, d.key).Status.Written
	d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionAcquireRescue, nil)
	d.action = v1alpha1.ActionAcquireRescue
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the disks of node-1 may be half-written by an install, and acquire-rescue would start the server from them") {
		t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	d.expectEffects(effects...)
	if got := d.srv.System(); got != installtest.SystemImage {
		t.Errorf("the server runs %s", got)
	}
	d.expectHalfKept(h, first, written)
}

// TestInstallConnectionLost: the connection to the installer breaks once
// it wrote: meshi looks again and the install is done, or it fails with
// the server in ump's rescue system and the message saying that the disks
// may be half-written; the installer runs once.
func TestInstallConnectionLost(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.Install = installtest.LoseConnection }})
	d.keepSurvey()
	d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
	h := d.run("")
	op := h.Status.LastOperation
	switch {
	case d.srv.Count("install") != 1:
		t.Errorf("the server saw %q", d.srv.Effects())
	case op.State == v1alpha1.OperationSucceeded:
		if got := d.srv.System(); got != installtest.SystemInstalled {
			t.Errorf("the server runs %s", got)
		}
	case !strings.Contains(op.Message, halfNote) || d.srv.System() != installtest.SystemImage:
		t.Errorf("ended %s at %s, the server runs %s: %s", op.State, op.Step, d.srv.System(), op.Message)
	}
}

// TestInstallRecordHalf: what a record says of the server's disks and of
// ump's rescue system: an install after a half-written one never boots
// back, nor does one that may have written; one whose new system answered
// undoes nothing; ump's rescue system may run once the jump into it may
// have gone out, also after leave-rescue moved ump's checkpoint to its end.
func TestInstallRecordHalf(t *testing.T) {
	at := metav1.NewTime(time.Now())
	armed := &install.Rescue{Armed: true}
	for _, tc := range []struct {
		name string
		rec  installRecord
		want []string
	}{
		{"after a half-written install, reset", installRecord{Earlier: true, rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: install.StepCheckDisks, Rescue: armed}}},
			[]string{v1alpha1.StepLeaveRescue, v1alpha1.StepRestoreHold}},
		{"after a half-written install, left", installRecord{Earlier: true, Unwritten: true, LeftFrom: install.StepWaitImage, rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: install.StepDone, Rescue: armed}}},
			[]string{v1alpha1.StepLeaveRescue, v1alpha1.StepRestoreHold}},
		{"after a half-written install, nothing armed", installRecord{Earlier: true}, []string{v1alpha1.StepRestoreHold}},
		{"the new system answered", installRecord{rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: install.StepDone, System: &install.System{Admin: "ump"}}}}, nil},
		{"the old system started", installRecord{OldSystem: true, rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: install.StepVerify}}},
			[]string{v1alpha1.StepLeaveRescue}},
	} {
		if got := tc.rec.cleanup(true); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		rec  installRecord
		want bool
	}{
		{"nothing recorded", installRecord{}, false},
		{"entering the provider's rescue system", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseWait}}}, false},
		{"before the jump", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepLoadImage}}}, false},
		{"the jump may have gone out", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepLoadImage, Started: true}}}, true},
		{"waiting for the image", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepWaitImage}}}, true},
		{"left before the jump", installRecord{LeftFrom: install.StepEnterProviderRescue, Unwritten: true, rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepDone}}}, false},
		{"left after the jump", installRecord{LeftFrom: install.StepCheckDisks, Unwritten: true, rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepDone}}}, true},
		{"left while the installer ran", installRecord{LeftFrom: install.StepRunInstaller, LeftStarted: true, rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepDone}}}, true},
	} {
		if got := tc.rec.imageMayRun(); got != tc.want {
			t.Errorf("%s: image may run %v", tc.name, got)
		}
	}

	for _, tc := range []struct {
		name string
		rec  installRecord
		want string
	}{
		{"nothing written", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepCheckDisks}}}, ""},
		{"after a half-written install", installRecord{Earlier: true, rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepCheckDisks}}}, halfNote},
		{"the installer may have written", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepRunInstaller, Started: true}}}, halfNote},
		{"the old system started", installRecord{OldSystem: true, rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepVerify}}}, ""},
		{"the new system answered", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepDone, System: &install.System{Admin: "ump"}}}}, ""},
	} {
		if got := installNote(&v1alpha1.OperationStatus{Checkpoint: tc.rec.String()}); got != tc.want {
			t.Errorf("%s: note %q, want %q", tc.name, got, tc.want)
		}
	}
}

// losesStart has the store take the record that the installer starts, and its answer get
// lost: no installer starts then.
func (d *rescueHost) losesStart() {
	d.lost = apierrors.NewInternalError(errors.New("the store is down"))
	lost := false
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			err := c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			h, ok := obj.(*v1alpha1.MeshiHost)
			if err != nil || !ok || lost || h.Status.LastOperation == nil {
				return err
			}
			rec, rerr := readInstallRecord(h.Status.LastOperation.Checkpoint)
			if rerr != nil {
				return rerr
			}
			if lost = rec.mayHaveWritten(); lost {
				return d.lost
			}
			return nil
		},
	})
	d.restart()
}

// TestInstallStartLost: the store has the record that the installer starts, and its answer
// was lost. The host's message says that the disks may be half-written, and so do the hold
// and the decision, which stay as the install left them, on a server that waited in the
// rescue system and on one that ran. The next install goes on from there.
func TestInstallStartLost(t *testing.T) {
	s := needSuite(t)
	for name, start := range map[string]func(*testing.T) (*rescueHost, *v1alpha1.DiskDecision){
		"it ran": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			d := s.installHost(t, rescueSetup{typ: robotType})
			d.keepSurvey()
			return d, d.decideInstall(eraseWish)
		},
		"it waited": func(t *testing.T) (*rescueHost, *v1alpha1.DiskDecision) {
			return s.waitingInstallHost(t, robotType, eraseWish, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision := start(t)
			d.losesStart()
			first := d.install(decision)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, halfNote) || d.srv.Count("install") > 0 {
				t.Errorf("ended %s: %s; the installer ran %d times", op.State, op.Message, d.srv.Count("install"))
			}
			written := s.hostDisks(t, d.key).Status.Written
			if written == nil || written.OperationID != first.ID {
				t.Errorf("written %+v", written)
			}
			d.expectHalfKept(h, first, written)
			d.clock.Add(time.Minute)
			d.once()
			d.install(decision)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Errorf("the next install ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectServer(installtest.SystemInstalled)
		})
	}
}
