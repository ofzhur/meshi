// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// installProfile is the published profile the tests install: the fake
// storage's.
const installProfile = "ubuntu-24.04"

// installHost is a rescueHost whose server meshi installs an operating
// system on: its rescue image is the one meshi loads, its running system
// lets the account's key in as root, and each of its systems answers
// meshi's look at the disks from what is on them (installtest's disks). ump's
// rescue system answers an inspection as well, and says that it runs from memory.
func (s *testSuite) installHost(t *testing.T, setup rescueSetup) *rescueHost {
	t.Helper()
	machine := setup.machine
	var host *rescueHost
	setup.machine = func(o *installtest.Options) {
		o.ImageVersion = DefaultRescueVersion
		o.RunTime = 50 * time.Millisecond
		rescue := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			image := c.System == installtest.SystemImage
			switch {
			case c.Line == inspect.LookCommand && image:
				inspecttest.LookInMemory(c)
				return 0, false
			case c.Line == inspect.LookCommand && c.System != installtest.SystemRescue:
				// the machine answers ump's script itself
				c.Line = umpdisks.Command
				return 0, false
			case c.Line == inspect.Command && (image || c.System == installtest.SystemRunning) && host != nil:
				// what an inspection reads of the hardware
				_, _ = io.Copy(io.Discard, c.Stdin)
				host.mu.Lock()
				out := host.output
				host.mu.Unlock()
				if image {
					out = inspecttest.InMemory(out)
				}
				_, _ = io.WriteString(c.Stdout, out)
				return 0, true
			}
			return rescue(c)
		}
		if machine != nil {
			machine(o)
		}
	}
	d := s.rescueHost(t, setup)
	host = d
	d.action = v1alpha1.ActionInstall
	profiles := osprofile.New(osprofile.Options{URL: s.storage.URL})
	d.options = func(o *Options) { o.Profiles = profiles }
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			data, _ := patch.Data(obj)
			err := c.Patch(ctx, obj, patch, opts...)
			if _, ok := obj.(*v1alpha1.MeshiHostDisks); ok && err == nil {
				d.diskWritten(bytes.Contains(data, []byte(`"usedBy":"`)))
			}
			return err
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			err := c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			if _, ok := obj.(*v1alpha1.MeshiHostDisks); ok && err == nil {
				d.diskWritten(false)
			}
			return err
		},
	})
	d.restart()
	if !setup.refuses {
		d.letIn()
	}
	return d
}

// letIn lets the account's key in as root on the server's own system.
func (d *rescueHost) letIn() {
	d.t.Helper()
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
	if err != nil {
		d.t.Fatal(err)
	}
	d.srv.Allow(installtest.SystemRunning, "root", key)
}

// diskWritten counts a write of the host's MeshiHostDisks, used says that
// it marked the decision as an operation's, and stops meshi after the
// write it is to stop after.
func (d *rescueHost) diskWritten(used bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.diskWrites++
	if used {
		d.usedBy++
	}
	if !d.stopped && d.cancel != nil && d.diskWrites == d.stopDiskWrite {
		d.stopped = true
		d.cancel()
	}
}

// keepSurvey keeps what is on the server's disks now in the host's
// MeshiHostDisks, as a look in a rescue system would.
func (d *rescueHost) keepSurvey() *umpdisks.Survey {
	d.t.Helper()
	survey := d.srv.Disks()
	survey.From = umpdisks.FromRescue
	kept, err := hostdisks.Encode(survey, d.clock.Now(), "look")
	if err != nil {
		d.t.Fatal(err)
	}
	ctx := context.Background()
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var disks v1alpha1.MeshiHostDisks
		err := d.s.c.Get(ctx, d.key, &disks)
		if apierrors.IsNotFound(err) {
			disks = v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
			if err := controllerutil.SetControllerReference(d.host(), &disks, d.s.c.Scheme()); err != nil {
				return err
			}
			if err := d.s.c.Create(ctx, &disks); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		disks.Status.Survey = kept
		return d.s.c.Status().Update(ctx, &disks)
	})
	if err != nil {
		d.t.Fatalf("keeping the survey: %v", err)
	}
	return survey
}

// decideInstall writes a person's decision about the disks from the survey
// kept, as the API does, and returns it.
func (d *rescueHost) decideInstall(w umpdisks.Wish) *v1alpha1.DiskDecision {
	d.t.Helper()
	kept := d.s.hostDisks(d.t, d.key)
	survey, ok := hostdisks.Decode(kept.Status.Survey)
	if !ok {
		d.t.Fatal("no survey to decide from")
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
		Text: text, Hash: decision.Hash(), Source: v1alpha1.DecisionByPerson, By: "user:anna",
		At: metav1.NewTime(now), Expires: hostdisks.Expires(decision, now), Survey: kept.Status.Survey.Hash,
	}
	d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = out })
	return out
}

// changeDisks changes the spec of the host's MeshiHostDisks, as kubectl
// would.
func (d *rescueHost) changeDisks(change func(*v1alpha1.MeshiHostDisks)) {
	d.t.Helper()
	ctx := context.Background()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var kept v1alpha1.MeshiHostDisks
		if err := d.s.c.Get(ctx, d.key, &kept); err != nil {
			return err
		}
		change(&kept)
		return d.s.c.Update(ctx, &kept)
	})
	if err != nil {
		d.t.Fatalf("changing the host's disks: %v", err)
	}
}

// install asks for an install of the test profile, with the decision's
// hash where there is one.
func (d *rescueHost) install(decision *v1alpha1.DiskDecision) v1alpha1.OperationRequest {
	d.t.Helper()
	params := map[string]string{v1alpha1.ParamProfile: installProfile, v1alpha1.ParamHostname: "web-01"}
	if decision != nil {
		params[v1alpha1.ParamDecision] = decision.Hash
	}
	return d.s.requestOperationWith(d.t, d.key.Namespace, d.key.Name, v1alpha1.ActionInstall, params)
}

// expectOld checks that the server runs what it ran before, from the disks
// it had, its rescue system not armed, and that nothing was written.
func (d *rescueHost) expectOld(off bool, before *umpdisks.Survey) {
	d.t.Helper()
	system := installtest.SystemRunning
	if off {
		system = installtest.SystemOff
	}
	d.expectServer(system)
	if d.srv.Spec() != nil {
		d.t.Errorf("the installer ran with %s", d.srv.Spec())
	}
	if diffs := hostdisks.Differences(installDecisionFor(d.t, before).Check(d.srv.Disks(), nil)); before != nil && len(diffs) > 0 {
		d.t.Errorf("the disks changed: %q", diffs)
	}
}

// installDecisionFor is a decision that keeps everything of a survey:
// compared with a later look, it names what changed.
func installDecisionFor(t *testing.T, s *umpdisks.Survey) *umpdisks.Decision {
	t.Helper()
	if s == nil {
		return &umpdisks.Decision{}
	}
	dec, plan := hostdisks.Make(s, umpdisks.Wish{Way: umpdisks.WayErase}, umpdisks.Machine{})
	if dec == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	return dec
}

// expectNotHeld checks that the host is as before the install: not held.
func (d *rescueHost) expectNotHeld(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	if h.Spec.Hold != nil || h.Status.Phase == v1alpha1.HostHeld {
		d.t.Errorf("the host is held: %+v, %s", h.Spec.Hold, h.Status.Phase)
	}
}

// TestInstall: an install on a server with an old system, which a person
// decided to erase, on Robot and on Hetzner Cloud, switched on or off: the
// new system runs, the host is held, its record names what was installed,
// the decision is gone with what it was to write, the look afterwards
// passed, the account lists the key meshi left at the ISP, and an event
// says that the install went through.
func TestInstall(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, off := range []bool{false, true} {
			name := string(typ) + map[bool]string{false: ", on", true: ", off"}[off]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				testInstall(t, s, typ, off)
			})
		}
	}
}

// testInstall is TestInstall on a server of the type, switched off or not.
func testInstall(t *testing.T, s *testSuite, typ v1alpha1.ProviderType, off bool) {
	d := s.installHost(t, rescueSetup{typ: typ, off: off})
	d.keepSurvey()
	decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
	req := d.install(decision)
	h := d.run(v1alpha1.StepTakeDecision)
	if h.Spec.Hold == nil || h.Spec.Hold.Reason != v1alpha1.HoldInstall || h.Spec.Hold.OperationID != req.ID || h.Status.Phase != v1alpha1.HostHeld {
		t.Errorf("meanwhile: hold %+v, %s", h.Spec.Hold, h.Status.Phase)
	}
	if got := d.srv.System(); got != installtest.SystemImage {
		t.Errorf("the server runs %s before the installer", got)
	}
	if kept := d.s.hostDisks(t, d.key); kept.Status.LastCheck == nil || kept.Status.LastCheck.OperationID != req.ID ||
		kept.Status.LastCheck.Result != v1alpha1.DiskCheckSame || kept.Status.LastCheck.Decision != decision.Hash {
		t.Errorf("the check before the first write: %+v", kept.Status.LastCheck)
	}
	h = d.run(v1alpha1.StepRunInstaller)
	if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != req.ID ||
		kept.Status.Written == nil || kept.Status.Written.OperationID != req.ID || len(kept.Status.Written.Disks) == 0 {
		t.Errorf("the decision taken: %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
	h = d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "is installed as web-01. Held until someone releases it") {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.System(); got != installtest.SystemInstalled {
		t.Errorf("the server runs %s", got)
	}
	if p := d.srv.Problems(); len(p) > 0 {
		t.Errorf("side effects without their record before them: %q", p)
	}
	if h.Spec.Hold == nil || h.Spec.Hold.Reason != v1alpha1.HoldInstall || h.Spec.Hold.By != "admin" || h.Status.Phase != v1alpha1.HostHeld {
		t.Errorf("hold %+v, %s", h.Spec.Hold, h.Status.Phase)
	}
	in := v1alpha1.LatestInstall(h)
	if in == nil || in.OperationID != req.ID || in.State != v1alpha1.InstallSucceeded || in.Profile != installProfile ||
		in.ProfileSource != v1alpha1.ProfilePublished || in.Hostname != "web-01" || in.Admin == "" || in.System == "" ||
		in.RescueVersion != DefaultRescueVersion || in.Way != umpdisks.WayErase || in.Decision != decision.Hash ||
		in.By != "admin" || in.StartedAt == nil || in.FinishedAt == nil || !v1alpha1.RunsInstalledSystem(h) {
		t.Errorf("install %+v", in)
	}
	if hist := h.Status.History; !slices.ContainsFunc(hist, func(e v1alpha1.HistoryEntry) bool {
		return e.Type == v1alpha1.HistoryInstalled && e.OperationID == req.ID && strings.Contains(e.Message, "as web-01, profile published/"+installProfile)
	}) {
		t.Errorf("history %+v", hist)
	}
	kept := d.s.hostDisks(t, d.key)
	if kept.Spec.Decision != nil || kept.Status.Written != nil {
		t.Errorf("after the install: decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
	if a := kept.Status.Afterwards; a == nil || a.OperationID != req.ID || a.Result != v1alpha1.AfterwardsPassed {
		t.Errorf("afterwards %+v", kept.Status.Afterwards)
	}
	if kept.Status.Survey == nil || kept.Status.Survey.OperationID != req.ID {
		t.Errorf("the look afterwards was not kept: %+v", kept.Status.Survey)
	}
	ev := d.expectAudit(req)
	if ev.Details["decision"] != decision.Hash || ev.Details["way"] != umpdisks.WayErase || ev.Details["lost"] == "" {
		t.Errorf("audit details %v", ev.Details)
	}
	d.expectKeysListed()
	evs := drain(d.events)
	if !hasEvent(evs, "Normal "+EventOperationSucceeded+" install: ") {
		t.Errorf("events %q", evs)
	}
	// expectNoSecrets looks at the events as well
	for _, e := range evs {
		d.events.Events <- e
	}
	d.expectNoSecrets()
}

// expectAudit is the audit event of the operation.
func (d *rescueHost) expectAudit(req v1alpha1.OperationRequest) audit.Event {
	d.t.Helper()
	for _, ev := range d.audit.Events() {
		if ev.Details["operationID"] == req.ID || ev.Details["id"] == req.ID {
			return ev
		}
	}
	d.t.Fatalf("no audit event of %s: %+v", req.ID, d.audit.Events())
	return audit.Event{}
}

// TestInstallBlank: on a server whose disks look empty, nobody decides:
// the install decides itself to write only while they are, and is done.
func TestInstallBlank(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType})
	if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
		t.Fatal(err)
	}
	d.keepSurvey()
	req := d.install(nil)
	h := d.run(v1alpha1.StepLook)
	kept := d.s.hostDisks(t, d.key)
	dec := kept.Spec.Decision
	if dec == nil || dec.Source != v1alpha1.DecisionByPerson || dec.By != "admin" {
		t.Fatalf("the decision check made: %+v", dec)
	}
	if read, err := hostdisks.ReadDecision(dec); err != nil || read.Way != umpdisks.WayErase || read.Allow != umpdisks.AllowBlank {
		t.Errorf("decision %+v, %v", read, err)
	}
	h = d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	if in := v1alpha1.LatestInstall(h); in == nil || in.Decision != dec.Hash || in.OperationID != req.ID {
		t.Errorf("install %+v", in)
	}
}

// TestInstallNotBlank: a server whose disks looked empty when the install
// began, and on which ump's rescue system finds a volume: the install that
// decided to write only to blank disks writes nothing, and the server
// starts again from its disks.
func TestInstallNotBlank(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType})
	if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
		t.Fatal(err)
	}
	d.keepSurvey()
	d.install(nil)
	d.run(v1alpha1.StepCheckDisks)
	survey := d.srv.Disks()
	disk := &survey.Disks[1]
	disk.Table, disk.Samples, disk.Word = "7d1e2f3a-4b5c-4d6e-8f70-81920a3b4c5d", "", ""
	survey.Things = append(survey.Things, umpdisks.Thing{
		Key: "mail", On: []string{disk.Key}, Kind: umpdisks.KindPartition, Name: disk.Name + "1", Holds: "ext4", Label: "mail",
		Start: 1 << 20, Size: 40 << 30, Used: 30 << 30,
		Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "3f2b1c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"}},
		Place:    []umpdisks.Identity{{Kind: umpdisks.IDPartition, Value: "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"}},
	})
	if err := d.srv.SetDisks(survey); err != nil {
		t.Fatal(err)
	}
	before := d.srv.Disks()
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "Nothing was written") || strings.Contains(op.Message, "half-written") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	d.expectOld(false, before)
	d.expectNotHeld(h)
	if kept := d.s.hostDisks(t, d.key); kept.Status.Written != nil || kept.Spec.Decision != nil && kept.Spec.Decision.UsedBy != "" {
		t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
}

// blankSurvey is a survey of the same disks with nothing on them.
func blankSurvey(s *umpdisks.Survey) *umpdisks.Survey {
	out := &umpdisks.Survey{Machine: s.Machine}
	for _, disk := range s.Disks {
		disk.Table, disk.Samples, disk.Word = "", "", ""
		out.Disks = append(out.Disks, disk)
	}
	return out
}

// TestInstallWithoutDecision: a server with data that nobody decided about
// is not installed on: the install ends in check, and nothing happened to
// the server or the host.
func TestInstallWithoutDecision(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType})
	before := d.keepSurvey()
	d.install(nil)
	h := d.run("")
	op := h.Status.LastOperation
	if !failedInCheck(op) || !strings.Contains(op.Message, "node-1 has data, and nobody decided what happens to it") {
		t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
	}
	d.expectOld(false, before)
	d.expectEffects()
	d.expectNotHeld(h)
	if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision != nil {
		t.Errorf("a decision was made: %+v", kept.Spec.Decision)
	}
}

// TestInstallNothingWritten: what nobody agreed to lose stops the install
// before the first write, and the server runs its old system again: a
// volume that came after the decision, seen before the restart, or only in
// ump's rescue system when the running system lets nobody in; a disk that
// was replaced; another machine; a decision taken back, run out or changed
// meanwhile, also once the install took it; the install's hold removed.
func TestInstallNothingWritten(t *testing.T) {
	s := needSuite(t)
	holdOnly := []string{v1alpha1.StepRestoreHold}
	wayBack := []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack, v1alpha1.StepRestoreHold}
	addVolume := func(d *rescueHost) {
		survey := d.srv.Disks()
		disk := survey.Disks[1]
		survey.Things = append(survey.Things, umpdisks.Thing{
			Key: "mail", On: []string{disk.Key}, Kind: umpdisks.KindPartition, Name: disk.Name + "1", Holds: "ext4", Label: "mail",
			Start: 1 << 20, Size: 40 << 30, Used: 30 << 30,
			Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "3f2b1c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"}},
			Place:    []umpdisks.Identity{{Kind: umpdisks.IDPartition, Value: "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"}},
		})
		survey.Disks[1].Table, survey.Disks[1].Samples, survey.Disks[1].Word = "7d1e2f3a-4b5c-4d6e-8f70-81920a3b4c5d", "", ""
		if err := d.srv.SetDisks(survey); err != nil {
			d.t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// change changes the server or the decision after the decision,
		// before the step at.
		at     string
		change func(d *rescueHost)
		// message is in the operation's message; cleanup are the steps of
		// its cleanup.
		message string
		cleanup []string
		// restarted says that the server went through the rescue systems.
		restarted bool
	}{
		{
			name: "a volume seen before the restart", at: v1alpha1.StepCheck, change: addVolume,
			message: "Nothing was written and node-1 was not restarted. Since anna decided: \"mail\"", cleanup: holdOnly,
		},
		{
			name: "a volume seen in the rescue system only", at: v1alpha1.StepCheck,
			change: func(d *rescueHost) {
				addVolume(d)
				// the running system answers on another port than the account says
				d.s.changeAccount(d.t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 })
			},
			message: "Nothing was written. node-1 starts its old system again. Since anna decided: \"mail\"", cleanup: wayBack, restarted: true,
		},
		{
			name: "a disk replaced", at: v1alpha1.StepCheckDisks,
			change: func(d *rescueHost) {
				survey := d.srv.Disks()
				survey.Disks[1].IDs = []umpdisks.Identity{{Kind: umpdisks.IDNAA, Value: "5000c500a1b2c3ff"}, {Kind: umpdisks.IDSerialVPD, Value: "zc1zyxwv"}}
				if err := d.srv.SetDisks(survey); err != nil {
					d.t.Fatal(err)
				}
			},
			message: "Nothing was written. node-1 starts its old system again. Since anna decided: ", cleanup: wayBack, restarted: true,
		},
		{
			name: "another machine", at: v1alpha1.StepCheckDisks,
			change: func(d *rescueHost) {
				survey := d.srv.Disks()
				survey.Machine.UUID = "0b1c2d3e-4f50-4617-8293-a4b5c6d7e8f9"
				if err := d.srv.SetDisks(survey); err != nil {
					d.t.Fatal(err)
				}
			},
			message: "Nothing was written. node-1 starts its old system again. Since anna decided: this is another machine", cleanup: wayBack, restarted: true,
		},
		{
			name: "the decision ran out", at: v1alpha1.StepLoadImage,
			change: func(d *rescueHost) {
				d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
					k.Spec.Decision.Expires = &metav1.Time{Time: d.clock.Now().Add(-time.Minute)}
				})
			},
			message: "the decision is older than 30 days: nothing was written", cleanup: wayBack, restarted: true,
		},
		{
			name: "the decision removed once taken", at: v1alpha1.StepRunInstaller,
			change:  func(d *rescueHost) { d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil }) },
			message: "the decision about the disks of node-1 was taken back during the install", cleanup: wayBack, restarted: true,
		},
		{
			name: "the hold removed", at: v1alpha1.StepCheckDisks,
			change: func(d *rescueHost) {
				d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
			},
			message: "the hold on node-1 was removed during the install", cleanup: wayBack, restarted: true,
		},
		{
			name: "the decision taken back", at: v1alpha1.StepEnterProviderRescue,
			change:  func(d *rescueHost) { d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil }) },
			message: "the decision about the disks of node-1 was taken back: nothing was written", cleanup: holdOnly,
		},
		{
			name: "another decision", at: v1alpha1.StepCheckDisks,
			change: func(d *rescueHost) {
				d.clock.Add(2 * time.Minute)
				// bob decides to install only while the disks look empty
				dec, _ := hostdisks.Make(nil, umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowBlank}, d.srv.Disks().Machine)
				text, err := hostdisks.Text(dec)
				if err != nil {
					d.t.Fatal(err)
				}
				d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
					k.Spec.Decision = &v1alpha1.DiskDecision{Text: text, Hash: dec.Hash(), Source: v1alpha1.DecisionByPerson, By: "user:bob", At: metav1.NewTime(d.clock.Now())}
				})
			},
			message: "bob decided something else about node-1 just now: nothing was written", cleanup: wayBack, restarted: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType})
			before := d.keepSurvey()
			decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
			d.install(decision)
			d.run(tc.at)
			tc.change(d)
			if tc.name != "another decision" {
				before = d.srv.Disks()
			}
			h := d.run("")
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, tc.cleanup) || !strings.Contains(op.Message, tc.message) {
				t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
			}
			if strings.Contains(op.Message, "half-written") {
				t.Errorf("the message says the disks may be half-written: %s", op.Message)
			}
			d.expectOld(false, before)
			if n := d.srv.Count("reset"); tc.restarted != (n > 0) || n > 3 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			d.expectNotHeld(h)
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision != nil && kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
				t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
		})
	}
}

// TestInstallImageRefused: what ump's storage and rescue system cannot
// prove or do ends the install with nothing written, and the server starts
// its old system again: a storage without the installer's capabilities, an
// entry script that passes no word, a rescue image without the runner, and
// an old installer behind a storage that says it is new.
func TestInstallImageRefused(t *testing.T) {
	s := needSuite(t)
	wayBack := []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack, v1alpha1.StepRestoreHold}
	for _, tc := range []struct {
		name    string
		machine func(*installtest.Options)
		// oldStorage: the storage has no install/capabilities.json.
		oldStorage bool
		message    string
		// cleanup are the steps of the cleanup; none for an install
		// refused in check.
		cleanup []string
		// started: the installer was started, and refused before it wrote.
		started bool
	}{
		{name: "a storage without the installer's capabilities", oldStorage: true, message: "the installer in ump's storage is too old for this: publish ump "},
		{
			name: "no word", machine: func(o *installtest.Options) { o.NoWord = true },
			message: "the storage's entry script does not prove its rescue system", cleanup: wayBack,
		},
		{
			name: "a rescue image without the runner", machine: func(o *installtest.Options) { o.NoRunner = true },
			message: "has no runner for the installer", cleanup: wayBack,
		},
		{
			name: "an old installer behind a lying storage", machine: func(o *installtest.Options) { o.OldInstaller = true },
			message: "stopped before anything was written", cleanup: wayBack, started: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType, machine: tc.machine})
			if tc.oldStorage {
				storage := osprofiletest.New()
				old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/install/capabilities.json") {
						http.NotFound(w, r)
						return
					}
					storage.ServeHTTP(w, r)
				}))
				t.Cleanup(old.Close)
				profiles := osprofile.New(osprofile.Options{URL: old.URL})
				d.options = func(o *Options) { o.Profiles = profiles }
				d.restart()
			}
			before := d.keepSurvey()
			d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
			h := d.run("")
			op := h.Status.LastOperation
			switch {
			case tc.cleanup == nil:
				if !failedInCheck(op) || !strings.Contains(op.Message, tc.message) {
					t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
				}
				d.expectEffects()
			case op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, tc.cleanup) || !strings.Contains(op.Message, tc.message):
				t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
			}
			if strings.Contains(op.Message, "half-written") {
				t.Errorf("the message says the disks may be half-written: %s", op.Message)
			}
			if tc.started {
				d.expectServer(installtest.SystemRunning)
				if diffs := hostdisks.Differences(installDecisionFor(t, before).Check(d.srv.Disks(), nil)); len(diffs) > 0 {
					t.Errorf("the disks changed: %q", diffs)
				}
			} else {
				d.expectOld(false, before)
			}
			d.expectNotHeld(h)
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
				t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
		})
	}
}

// TestInstallHalfWritten: once the installer may have written, a failure
// leaves the server in ump's rescue system, the host held and the
// decision taken; nothing starts the half-written disks. An install again
// counts the same decision, with what the first one wrote, and is done.
func TestInstallHalfWritten(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.Install = installtest.Fail }})
	d.keepSurvey()
	decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
	req := d.install(decision)
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "Writing had begun") ||
		!strings.Contains(op.Message, "the disks may be half-written: install again, or release") {
		t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	if got := d.srv.System(); got != installtest.SystemImage {
		t.Errorf("the server runs %s (%q)", got, d.srv.Effects())
	}
	if h.Spec.Hold == nil || h.Spec.Hold.OperationID != req.ID {
		t.Errorf("hold %+v", h.Spec.Hold)
	}
	in := v1alpha1.LatestInstall(h)
	if in == nil || in.State != v1alpha1.InstallFailed || in.OperationID != req.ID {
		t.Errorf("install %+v", in)
	}
	kept := d.s.hostDisks(t, d.key)
	if kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != req.ID || kept.Status.Written == nil || kept.Status.Written.OperationID != req.ID {
		t.Fatalf("decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}

	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
	again := d.install(decision)
	h = d.run("")
	if op := h.Status.LastOperation; op.ID != again.ID || op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("again: ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.System(); got != installtest.SystemInstalled {
		t.Errorf("the server runs %s", got)
	}
	if n := len(h.Status.Installs); n != 2 {
		t.Errorf("%d installs", n)
	}
}

// TestInstallStoppedWhileWriting: an install whose installer runs is
// cancelled by a person, or runs into the operation's deadline: the
// installer is not started again, and nothing starts the server from its
// half-written disks or resets it: it stays in ump's rescue system, the
// host held and the decision taken, and the message says so.
func TestInstallStoppedWhileWriting(t *testing.T) {
	s := needSuite(t)
	for _, cancel := range []bool{true, false} {
		name := "deadline"
		if cancel {
			name = "cancelled"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// the installer does not end while the test runs
			d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.RunTime = time.Hour }})
			d.keepSurvey()
			req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
			d.until("the installer", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("install") == 1 })
			resets := d.srv.Count("reset")
			if cancel {
				d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
			} else {
				info, _ := v1alpha1.LookupAction(v1alpha1.ActionInstall)
				d.clock.Add(info.Deadline)
			}
			h := d.run("")
			op := h.Status.LastOperation
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the disks may be half-written: install again, or release") {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if got := d.srv.System(); got != installtest.SystemImage || d.srv.Count("install") != 1 || d.srv.Count("reset") != resets || d.srv.Count("reboot") != 0 {
				t.Errorf("the server runs %s: %q", got, d.srv.Effects())
			}
			if h.Spec.Hold == nil || h.Spec.Hold.Reason != v1alpha1.HoldInstall {
				t.Errorf("hold %+v", h.Spec.Hold)
			}
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != req.ID || kept.Status.Written == nil {
				t.Errorf("decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
		})
	}
}

// TestInstallRestarts stops meshi right after every write of the
// operation's record, of the host's MeshiHostDisks, and after every side
// effect; a new host controller goes on each time. Nothing is sent twice:
// one arm, the resets of the way, one installer; and one write marks the
// decision as the install's.
func TestInstallRestarts(t *testing.T) {
	s := needSuite(t)
	start := func(t *testing.T) *rescueHost {
		d := s.installHost(t, rescueSetup{typ: robotType})
		d.keepSurvey()
		decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
		d.install(decision)
		return d
	}
	d := start(t)
	d.run("")
	if op := d.host().Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	want := d.srv.Effects()
	if d.writes < 10 || d.diskWrites < 3 {
		t.Fatalf("%d writes, %d of the disks: nothing to stop at", d.writes, d.diskWrites)
	}
	if d.usedBy != 1 {
		t.Errorf("%d writes marked the decision", d.usedBy)
	}
	check := func(t *testing.T, d *rescueHost) {
		t.Helper()
		h := d.run("")
		op := h.Status.LastOperation
		if p := d.srv.Problems(); len(p) > 0 {
			t.Errorf("side effects without their record before them: %q", p)
		}
		if op.State != v1alpha1.OperationSucceeded {
			// an arm or a reset that was recorded may have gone out: meshi
			// does not send it again
			if !strings.Contains(op.Message, "look at the server") && !strings.Contains(op.Message, startedOwn+" again, not into the rescue system, or the reset did not restart it") {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if n := d.srv.Count("install"); n > 0 && d.srv.System() != installtest.SystemInstalled && d.srv.System() != installtest.SystemImage {
				t.Errorf("after the installer the server runs %s", d.srv.System())
			}
			if d.srv.Count("arm") > 1 || d.srv.Count("install") > 1 || d.usedBy > 1 {
				t.Errorf("the server saw %q; %d writes marked the decision", d.srv.Effects(), d.usedBy)
			}
			return
		}
		if got := d.srv.Effects(); !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
		if d.usedBy != 1 {
			t.Errorf("%d writes marked the decision", d.usedBy)
		}
		if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision != nil {
			t.Errorf("the decision stayed: %+v", kept.Spec.Decision)
		}
	}
	for n := 1; n <= d.writes; n++ {
		t.Run(fmt.Sprintf("after write %d", n), func(t *testing.T) {
			t.Parallel()
			d := start(t)
			d.stopWrite = n
			check(t, d)
		})
	}
	for n := 1; n <= d.diskWrites; n++ {
		t.Run(fmt.Sprintf("after disk write %d", n), func(t *testing.T) {
			t.Parallel()
			d := start(t)
			d.stopDiskWrite = n
			check(t, d)
			if !d.stopped {
				t.Error("meshi did not stop")
			}
		})
	}
	counts := map[string]int{}
	for _, e := range want {
		counts[e]++
		stop := fmt.Sprintf("%s %d", e, counts[e])
		t.Run("at "+stop, func(t *testing.T) {
			t.Parallel()
			d := start(t)
			d.stopEffect = stop
			check(t, d)
			if !d.stopped {
				t.Error("meshi did not stop")
			}
		})
	}
}

// TestInstallRefused: what ump's installer does not take, or what the
// account lacks, ends the install in check with nothing done: nothing is
// armed, and no key is registered at the ISP.
func TestInstallRefused(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name    string
		typ     v1alpha1.ProviderType
		params  map[string]string
		account func(*v1alpha1.MeshiAccount)
		message string
	}{
		{name: "FreeBSD", params: map[string]string{v1alpha1.ParamProfile: "freebsd-15.1"}, message: "FreeBSD"},
		{name: "a profile that is not there", params: map[string]string{v1alpha1.ParamProfile: "plan9"}, message: "plan9"},
		{name: "an own profile that is not there", params: map[string]string{v1alpha1.ParamProfileSource: v1alpha1.ProfileOwn}, message: "has no MeshiOSProfile"},
		{
			name: "no key",
			account: func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection.SSHKeyRef, a.Spec.Inspection.PasswordRef = nil, &v1alpha1.SecretReference{Name: "rescue-password"}
			},
			message: "install needs the account's SSH key",
		},
		{
			name: "Hetzner Cloud without the leave to trust the first key", typ: cloudType,
			account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.PasswordToNewHostKey = false },
			message: `turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			typ := tc.typ
			if typ == "" {
				typ = robotType
			}
			d := s.installHost(t, rescueSetup{typ: typ, account: tc.account})
			if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
			d.keepSurvey()
			params := map[string]string{v1alpha1.ParamProfile: installProfile, v1alpha1.ParamHostname: "web-01"}
			for k, v := range tc.params {
				params[k] = v
			}
			d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionInstall, params)
			h := d.run("")
			op := h.Status.LastOperation
			if !failedInCheck(op) || !strings.Contains(op.Message, tc.message) {
				t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
			}
			d.expectEffects()
			d.expectNotHeld(h)
			if d.srv.Armed() || len(d.keys()) != 0 {
				t.Errorf("armed %v, keys at the ISP %v", d.srv.Armed(), d.keys())
			}
		})
	}
}

// failedInCheck says whether an install failed in check: its cleanup
// gives the hold back, and nothing else.
func failedInCheck(op *v1alpha1.OperationStatus) bool {
	return op.State == v1alpha1.OperationFailed && strings.HasPrefix(op.Message, "check of install failed: ") &&
		op.Cleanup != nil && slices.Equal(op.Cleanup.Steps, []string{v1alpha1.StepRestoreHold})
}

// TestInstallRecord: the cleanup follows from the record alone, and the
// record keeps no more of the new system than its image's version.
func TestInstallRecord(t *testing.T) {
	at := metav1.NewTime(time.Now())
	for _, tc := range []struct {
		name string
		rec  installRecord
		held bool
		want []string
	}{
		{"no hold of this operation", installRecord{}, false, nil},
		{"held, nothing armed", installRecord{}, true, []string{v1alpha1.StepRestoreHold}},
		{"armed, no reset", installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepEnterProviderRescue, Rescue: &install.Rescue{Armed: true}}}}, true,
			[]string{v1alpha1.StepLeaveRescue, v1alpha1.StepRestoreHold}},
		{"reset, nothing written", installRecord{rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: install.StepCheckDisks, Rescue: &install.Rescue{Armed: true}}}}, true,
			[]string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack, v1alpha1.StepRestoreHold}},
		{"reset, the installer may have written", installRecord{rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: install.StepBootFromDisks}}}, true,
			[]string{v1alpha1.StepLeaveRescue}},
		{"left before anything was written", installRecord{Unwritten: true, rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: install.StepDone, Rescue: &install.Rescue{Armed: true}}}}, true,
			[]string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack, v1alpha1.StepRestoreHold}},
	} {
		if got := tc.rec.cleanup(tc.held); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}

	var rec installRecord
	rec.keep(install.Checkpoint{Step: install.StepVerify, System: &install.System{
		Admin: "ump", Facts: map[string]string{"image_version": "2026.12.16", "userdata": "planted-userdata-value"},
	}}, time.Now())
	raw := rec.String()
	if strings.Contains(raw, "planted-userdata-value") || !strings.Contains(raw, "2026.12.16") {
		t.Errorf("the record keeps %s", raw)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	for k := range fields {
		if strings.Contains(strings.ToLower(k), "password") || strings.Contains(strings.ToLower(k), "private") {
			t.Errorf("the record has the field %s", k)
		}
	}
}

func TestCheckRescueVersion(t *testing.T) {
	for v, ok := range map[string]bool{
		DefaultRescueVersion: true, "2026.12.16-rc.1": true, "dev_1": true,
		"": false, "2026 12": false, "../x": false, strings.Repeat("1", 65): false,
	} {
		if err := CheckRescueVersion(v); (err == nil) != ok {
			t.Errorf("%q: %v", v, err)
		}
	}
}
