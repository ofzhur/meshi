// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// wayBack is the cleanup of an install that wrote nothing after the
// server's reset: the rescue system disarmed, the server back as it was,
// the hold given back.
var wayBack = []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack, v1alpha1.StepRestoreHold}

// TestInstallFailsBeforeWriting: what ends an install in ump's rescue
// systems before its installer writes leaves the server as it was, on
// from the disks it had or off: the entry script or the installer cannot
// be fetched from ump's storage, the server has too little memory for
// ump's rescue system, ump's rescue system is of another version than
// --ump-rescue-version, the account's key or the profile changed
// meanwhile.
func TestInstallFailsBeforeWriting(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name    string
		machine func(*installtest.Options)
		// at is the step before which change changes the account or the
		// profile.
		at      string
		change  func(d *rescueHost)
		own     bool
		message string
		// started: prepare gave the installer its spec, and the installer
		// could not be fetched.
		started bool
	}{
		{name: "the entry script cannot be fetched", machine: func(o *installtest.Options) { o.Entry = installtest.FetchFail }, message: "load-image of install failed: "},
		{name: "the installer cannot be fetched", machine: func(o *installtest.Options) { o.Install = installtest.FetchFail }, message: "the server must reach the storage", started: true},
		{name: "too little memory", machine: func(o *installtest.Options) { o.Entry = installtest.Refuse }, message: "load-image of install failed: "},
		{name: "another rescue image", machine: func(o *installtest.Options) { o.ImageVersion = "2026.11.01" }, message: "(--ump-rescue-version " + DefaultRescueVersion + ")"},
		{
			name: "the key changed", at: v1alpha1.StepWaitImage, message: "the account's key changed during the operation",
			change: func(d *rescueHost) { d.setKey(d.key.Namespace, false) },
		},
		{
			name: "the profile changed", at: v1alpha1.StepCheckDisks, own: true, message: "the profile own/web changed during the installation; install again",
			change: func(d *rescueHost) {
				d.ownProfile(strings.Replace(ownProfileYAML, "timezone: UTC", "timezone: Europe/Berlin", 1))
			},
		},
	} {
		for _, off := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: ", on", true: ", off"}[off], func(t *testing.T) {
				t.Parallel()
				d := s.installHost(t, rescueSetup{typ: robotType, off: off, machine: tc.machine})
				before := d.keepSurvey()
				decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
				if tc.own {
					d.ownProfile(ownProfileYAML)
					d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionInstall, map[string]string{
						v1alpha1.ParamProfile: "web", v1alpha1.ParamProfileSource: v1alpha1.ProfileOwn, v1alpha1.ParamHostname: "web-01", v1alpha1.ParamDecision: decision.Hash,
					})
				} else {
					d.install(decision)
				}
				if tc.change != nil {
					d.run(tc.at)
					tc.change(d)
				}
				h := d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, wayBack) ||
					!strings.Contains(op.Message, tc.message) || !strings.HasSuffix(op.Message, "; cleanup: done") || strings.Contains(op.Message, "half-written") {
					t.Errorf("ended %s at %s, cleanup %+v: %s", op.State, op.Step, op.Cleanup, op.Message)
				}
				if tc.started {
					d.expectServer(map[bool]string{false: installtest.SystemRunning, true: installtest.SystemOff}[off])
					if diffs := hostdisks.Differences(installDecisionFor(t, before).Check(d.srv.Disks(), nil)); len(diffs) > 0 {
						t.Errorf("the disks changed: %q", diffs)
					}
				} else {
					d.expectOld(off, before)
				}
				if d.srv.Count("arm") != 1 || d.srv.Count("install") != 0 {
					t.Errorf("the server saw %q", d.srv.Effects())
				}
				d.expectNotHeld(h)
				if in := v1alpha1.LatestInstall(h); in != nil && in.State != v1alpha1.InstallFailed {
					t.Errorf("install %+v", in)
				}
				if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
					t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
				}
			})
		}
	}
}

// ownProfileYAML is a profile of one's own the tests install.
const ownProfileYAML = "os: ubuntu-24.04\ntimezone: UTC\ndisks: lvm-linear\nusers: [ump]\n"

// ownProfile writes the MeshiOSProfile web in the host's namespace.
func (d *rescueHost) ownProfile(yaml string) {
	d.t.Helper()
	p := &v1alpha1.MeshiOSProfile{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: "web"}}
	err := d.s.c.Get(context.Background(), client.ObjectKeyFromObject(p), p)
	switch {
	case apierrors.IsNotFound(err):
		p.Spec.YAML = yaml
		err = d.s.c.Create(context.Background(), p)
	case err == nil:
		change(d.t, d.s.c, p, func(p *v1alpha1.MeshiOSProfile) { p.Spec.YAML = yaml })
	}
	if err != nil {
		d.t.Fatalf("writing the profile: %v", err)
	}
}

// TestInstallISP: what the provider says on the way into its rescue
// system. Its rate limit at the arm has the step wait, and the install
// goes through; a rescue system armed before, by somebody else, is
// replaced; a Hetzner Cloud token of Read permission arms nothing.
func TestInstallISP(t *testing.T) {
	s := needSuite(t)
	t.Run("a rate limit at the arm", func(t *testing.T) {
		t.Parallel()
		d := s.installHost(t, rescueSetup{typ: robotType})
		d.keepSurvey()
		req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		d.run(v1alpha1.StepEnterProviderRescue)
		d.robot.Fail(fakehetzner.Failure{
			Method: http.MethodPost, Path: "/boot/" + strconv.Itoa(d.server) + "/rescue", Status: http.StatusForbidden, Code: "RATE_LIMIT_EXCEEDED", Times: 1,
		})
		started := d.clock.Now()
		h := d.run("")
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
			t.Fatalf("ended %s: %s", op.State, op.Message)
		}
		if waited := d.clock.Now().Sub(started); waited < RateLimitDelay {
			t.Errorf("the install took %s more", waited)
		}
		if evs := drain(d.events); !hasEvent(evs, "Normal "+EventOperationWaiting+" install waits: enter-provider-rescue hit the provider's rate limit; it runs again in 5m0s") {
			t.Errorf("events %q", evs)
		}
		if d.srv.Count("arm") != 1 || d.srv.Count("install") != 1 {
			t.Errorf("the server saw %q", d.srv.Effects())
		}
		d.expectInstalled(h, req)
	})
	t.Run("a rescue system armed before", func(t *testing.T) {
		t.Parallel()
		_, other, err := sshkey.Generate("someone", "else")
		if err != nil {
			t.Fatal(err)
		}
		d := s.installHost(t, rescueSetup{typ: robotType})
		d.keepSurvey()
		req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		d.run(v1alpha1.StepEnterProviderRescue)
		if _, err := d.srv.Arm([]string{string(ssh.MarshalAuthorizedKey(other))}); err != nil {
			t.Fatal(err)
		}
		h := d.run("")
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
			t.Fatalf("ended %s: %s", op.State, op.Message)
		}
		if d.srv.Count("arm") != 2 || d.srv.Count("install") != 1 || d.srv.Armed() {
			t.Errorf("the server saw %q, armed %v", d.srv.Effects(), d.srv.Armed())
		}
		d.expectInstalled(h, req)
	})
	t.Run("a Read token", func(t *testing.T) {
		t.Parallel()
		d := s.installHost(t, rescueSetup{typ: cloudType})
		before := d.keepSurvey()
		d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		d.readToken()
		h := d.run("")
		op := h.Status.LastOperation
		if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the account's Hetzner Cloud token has Read permission only") {
			t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
		}
		d.expectEffects()
		d.expectOld(false, before)
		d.expectNotHeld(h)
		if len(d.keys()) != 0 {
			t.Errorf("keys at the ISP: %v", d.keys())
		}
	})
}

// TestInstallRefusedByInstaller: the installer refuses the specification
// before it writes (exit status 2). The message says what the cleanup does
// with the server, not ump's words that it stays in ump's rescue system:
// it starts its old system again, it is switched off again, or, after an
// earlier install that may have half-written the disks, it stays in ump's
// rescue system. The install's entry says the same.
func TestInstallRefusedByInstaller(t *testing.T) {
	s := needSuite(t)
	const refused = "the installer stopped before anything was written to the disks (exit status 2): " +
		"install.sh: no disk matches the layout lvm-raid1 (it needs 2, the machine has 1); nothing was written: "
	for _, tc := range []struct {
		name    string
		off     bool
		earlier bool
		end     string
		system  string
	}{
		{name: "on", end: "node-1 starts its old system again", system: installtest.SystemRunning},
		{name: "off", off: true, end: "node-1 is switched off again", system: installtest.SystemOff},
		{name: "after a half-written install", earlier: true, end: "node-1 stays in ump's rescue system", system: installtest.SystemImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var d *rescueHost
			var decision *v1alpha1.DiskDecision
			var first v1alpha1.OperationRequest
			if tc.earlier {
				d, decision, first = s.halfWritten(t, robotType)
			} else {
				d = s.installHost(t, rescueSetup{typ: robotType, off: tc.off})
				d.keepSurvey()
				decision = d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
			}
			written := d.s.hostDisks(t, d.key).Status.Written
			installs := d.srv.Count("install")
			d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Refuse })
			req := d.install(decision)
			h := d.run("")
			op := h.Status.LastOperation
			want := refused + tc.end
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, want) ||
				strings.Contains(op.Message, "UMP's rescue system") || tc.earlier != strings.Contains(op.Message, halfNote) {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			in := v1alpha1.LatestInstall(h)
			if in == nil || in.OperationID != req.ID || in.State != v1alpha1.InstallFailed || !strings.Contains(in.Message, want) ||
				strings.Contains(in.Message, "UMP's rescue system") {
				t.Errorf("install %+v", in)
			}
			d.expectServer(tc.system)
			// the installer refused: it wrote nothing
			if d.srv.Count("install") != installs {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			if tc.earlier {
				d.expectHalfKept(h, first, written)
				return
			}
			d.expectNotHeld(h)
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
				t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
		})
	}
}

// TestInstallDecisionBetweenSteps: the decision about the disks is taken
// back, runs out or is changed between each two steps up to the
// installer. Nothing is written: the install ends, before the arm with
// the hold given back only, after it with the server back as it was. A
// decision that runs out once the install took it does not stop it.
func TestInstallDecisionBetweenSteps(t *testing.T) {
	s := needSuite(t)
	changes := []struct {
		name   string
		change func(d *rescueHost)
	}{
		{name: "taken back", change: func(d *rescueHost) { d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil }) }},
		{name: "run out", change: func(d *rescueHost) {
			d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
				k.Spec.Decision.Expires = &metav1.Time{Time: d.clock.Now().Add(-time.Minute)}
			})
		}},
		{name: "changed", change: func(d *rescueHost) {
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
		}},
	}
	messages := map[string]string{"taken back": "was taken back", "run out": "the decision is older than 30 days", "changed": "bob decided something else about node-1"}
	steps := []string{
		v1alpha1.StepCheck, v1alpha1.StepLook, v1alpha1.StepEnterProviderRescue, v1alpha1.StepLoadImage,
		v1alpha1.StepWaitImage, v1alpha1.StepCheckDisks, v1alpha1.StepTakeDecision, v1alpha1.StepRunInstaller,
	}
	for i, step := range steps {
		for _, c := range changes {
			t.Run(c.name+" before "+step, func(t *testing.T) {
				t.Parallel()
				d := s.installHost(t, rescueSetup{typ: robotType})
				before := d.keepSurvey()
				req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
				d.run(step)
				c.change(d)
				h := d.run("")
				op := h.Status.LastOperation
				if step == v1alpha1.StepRunInstaller && c.name == "run out" {
					// the install took the decision while it held
					if op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
						t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
					}
					return
				}
				message, cleanup := messages[c.name], wayBack
				if step == v1alpha1.StepRunInstaller {
					// whatever replaced the install's decision is not the one it took
					message = "the decision about the disks of node-1 was taken back during the install"
				}
				if i < 3 {
					cleanup = []string{v1alpha1.StepRestoreHold}
				}
				if op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, cleanup) ||
					!strings.Contains(op.Message, message) || !strings.HasSuffix(op.Message, "; cleanup: done") || strings.Contains(op.Message, "half-written") {
					t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
				}
				d.expectOld(false, before)
				if n := d.srv.Count("reset"); (i >= 3) != (n > 0) || n > 3 || d.srv.Count("install") != 0 {
					t.Errorf("the server saw %q", d.srv.Effects())
				}
				d.expectNotHeld(h)
				if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision != nil && kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
					t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
				}
			})
		}
	}
}

// TestInstallCleanupRestarts: meshi stops after each write of the
// cleanup, after each write of the host's MeshiHostDisks and at each of
// the cleanup's side effects, of an install whose installer refused (the cleanup takes the
// server back, on or off, and gives the decision back) or failed once it
// had written (the cleanup leaves the server in ump's rescue system).
// Started again, it ends the cleanup as a run without a stop does: no
// side effect twice, the server, the hold and the decision as then.
func TestInstallCleanupRestarts(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name    string
		off     bool
		outcome installtest.Outcome
		cleanup []string
	}{
		{name: "refused, on", outcome: installtest.Refuse, cleanup: wayBack},
		{name: "refused, off", off: true, outcome: installtest.Refuse, cleanup: wayBack},
		{name: "failed", outcome: installtest.Fail, cleanup: []string{v1alpha1.StepLeaveRescue}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := func(t *testing.T) (*rescueHost, v1alpha1.OperationRequest) {
				d := s.installHost(t, rescueSetup{typ: robotType, off: tc.off, machine: func(o *installtest.Options) { o.Install = tc.outcome }})
				d.keepSurvey()
				return d, d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
			}
			// end is how an install ended: the side effects, the system the
			// server runs, whether the host is held for it, its decision is
			// marked as its own and status.written names it.
			type end struct {
				effects                []string
				system                 string
				held, used, wrote, any bool
			}
			ended := func(t *testing.T, d *rescueHost, req v1alpha1.OperationRequest) end {
				t.Helper()
				h := d.run("")
				op := h.Status.LastOperation
				if op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, tc.cleanup) ||
					!strings.Contains(op.Message, "; cleanup: done") {
					t.Errorf("ended %s at %s, cleanup %+v: %s", op.State, op.Step, op.Cleanup, op.Message)
				}
				if p := d.srv.Problems(); len(p) > 0 {
					t.Errorf("side effects without their record before them: %q", p)
				}
				kept := d.s.hostDisks(t, d.key)
				return end{
					effects: d.srv.Effects(), system: d.srv.System(),
					held:  h.Spec.Hold != nil && h.Spec.Hold.OperationID == req.ID,
					used:  kept.Spec.Decision != nil && kept.Spec.Decision.UsedBy == req.ID,
					wrote: kept.Status.Written != nil && kept.Status.Written.OperationID == req.ID,
					any:   kept.Spec.Decision != nil,
				}
			}
			d, req := start(t)
			want := ended(t, d, req)
			if d.cleanupWrite == 0 || d.cleanupWrite > d.writes {
				t.Fatalf("the cleanup began at write %d of %d", d.cleanupWrite, d.writes)
			}
			check := func(t *testing.T, d *rescueHost, req v1alpha1.OperationRequest) {
				t.Helper()
				if got := ended(t, d, req); !reflect.DeepEqual(got, want) {
					t.Errorf("ended with %+v, want %+v", got, want)
				}
				// A server that is up again before meshi looks at it saves the
				// write that says that meshi waits: such a run has no last
				// write to stop at.
				if !d.stopped && (d.stopWrite == 0 || d.writes < d.stopWrite-1) {
					t.Errorf("meshi did not stop in %d writes", d.writes)
				}
			}
			for n := d.cleanupWrite; n <= d.writes; n++ {
				t.Run(fmt.Sprintf("after write %d", n), func(t *testing.T) {
					t.Parallel()
					d, req := start(t)
					d.stopWrite = n
					check(t, d, req)
				})
			}
			for n := 1; n <= d.diskWrites; n++ {
				t.Run(fmt.Sprintf("after disk write %d", n), func(t *testing.T) {
					t.Parallel()
					d, req := start(t)
					d.stopDiskWrite = n
					check(t, d, req)
				})
			}
			counts := map[string]int{}
			for i, e := range want.effects {
				counts[e]++
				if i < d.cleanupEffects {
					// a stop before the cleanup is TestInstallRestarts'
					continue
				}
				stop := fmt.Sprintf("%s %d", e, counts[e])
				t.Run("at "+stop, func(t *testing.T) {
					t.Parallel()
					d, req := start(t)
					d.stopEffect = stop
					check(t, d, req)
				})
			}
		})
	}
}

// TestInstallClaimRace: a cluster claims the host as the install begins.
// A claim before the hold ends the install with nothing done; one after
// it is refused by the CRD, locked to the host as it was read or not, and
// the install goes through.
func TestInstallClaimRace(t *testing.T) {
	s := needSuite(t)
	t.Run("the claim first", func(t *testing.T) {
		t.Parallel()
		d := s.installHost(t, rescueSetup{typ: robotType})
		d.keepSurvey()
		d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		claimed := false
		d.beforeWrite = func() {
			if err := d.claim(""); err != nil {
				d.t.Error(err)
			}
			claimed = true
		}
		h := d.run("")
		op := h.Status.LastOperation
		if !claimed || op.State != v1alpha1.OperationFailed || !strings.Contains(strings.ToLower(op.Message), "claimed by meshimachine") {
			t.Errorf("claimed %v; ended %s at %s: %s", claimed, op.State, op.Step, op.Message)
		}
		d.expectNothingDone(h)
	})
	t.Run("the claim between the hold's read and its write", func(t *testing.T) {
		t.Parallel()
		d := s.installHost(t, rescueSetup{typ: robotType})
		d.keepSurvey()
		d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		claimed := false
		d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if h, ok := obj.(*v1alpha1.MeshiHost); ok && h.Spec.Hold != nil && !claimed {
					claimed = true
					if err := d.claim(""); err != nil {
						return err
					}
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		d.restart()
		h := d.run("")
		op := h.Status.LastOperation
		if !claimed || op.State != v1alpha1.OperationFailed ||
			!strings.HasPrefix(op.Message, "hold of install failed: node-1 was claimed by meshimachine worker-1 before the install began") {
			t.Errorf("claimed %v; ended %s at %s: %s", claimed, op.State, op.Step, op.Message)
		}
		d.expectNothingDone(h)
	})
	t.Run("the hold first", func(t *testing.T) {
		t.Parallel()
		d := s.installHost(t, rescueSetup{typ: robotType})
		d.keepSurvey()
		rv := d.host().ResourceVersion
		req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		d.run(v1alpha1.StepCheck)
		if err := d.claim(rv); !apierrors.IsConflict(err) && !apierrors.IsInvalid(err) {
			t.Errorf("a claim locked to the host before the hold: %v", err)
		}
		for what, rv := range map[string]string{"not locked": "", "locked to the host as it is": d.host().ResourceVersion} {
			if err := d.claim(rv); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "a held host cannot be claimed; release it first") {
				t.Errorf("a claim %s: %v", what, err)
			}
		}
		h := d.run("")
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || h.Spec.ConsumerRef != nil {
			t.Errorf("ended %s: %s; consumer %+v", op.State, op.Message, h.Spec.ConsumerRef)
		}
	})
}

// expectNothingDone checks that an install refused at its start did
// nothing: no side effect, no key at the ISP, the host claimed and not
// held.
func (d *rescueHost) expectNothingDone(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	d.expectEffects()
	if d.srv.Armed() || len(d.keys()) != 0 {
		d.t.Errorf("armed %v, keys at the ISP %v", d.srv.Armed(), d.keys())
	}
	if h.Spec.Hold != nil || h.Spec.ConsumerRef == nil {
		d.t.Errorf("hold %+v, consumer %+v", h.Spec.Hold, h.Spec.ConsumerRef)
	}
}

// TestInstallVerifyUnanswered: the new system never answers after the
// reboot. The install fails once verify waited its time; meshi neither
// resets nor switches the server, the host stays held, the decision
// stays the install's, and the message says that the disks may be
// half-written.
func TestInstallVerifyUnanswered(t *testing.T) {
	s := needSuite(t)
	t.Parallel()
	d := s.installHost(t, rescueSetup{typ: robotType})
	d.keepSurvey()
	req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
	d.stopEffect, d.atEffect = "reboot 1", func() { go d.srv.Cut(time.Hour) }
	d.run(v1alpha1.StepVerify)
	d.srv.Cut(time.Hour)
	effects := d.srv.Effects()
	// verify has waited its window already: its next look is its last,
	// whose wait for the server is ump's (installWaits.System)
	d.setRecord(func(op *v1alpha1.OperationStatus) {
		rec, err := readInstallRecord(op.Checkpoint)
		if err != nil {
			t.Fatal(err)
		}
		rec.WaitSince = ptrTime(d.clock.Now().Add(-waitWindow))
		op.Checkpoint = rec.String()
	})
	h := d.run("")
	d.srv.Cut(0)
	op := h.Status.LastOperation
	if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "verify of install failed: waited in vain: ") || !strings.Contains(op.Message, halfNote) ||
		op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, []string{v1alpha1.StepLeaveRescue}) {
		t.Errorf("ended %s at %s, cleanup %+v: %s", op.State, op.Step, op.Cleanup, op.Message)
	}
	d.expectEffects(effects...)
	if h.Spec.Hold == nil || h.Spec.Hold.OperationID != req.ID || !v1alpha1.HalfWritten(h) {
		t.Errorf("hold %+v, installs %+v", h.Spec.Hold, h.Status.Installs)
	}
	if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != req.ID || kept.Status.Written == nil {
		t.Errorf("decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
}

// TestInstallOneLoadAtATime: two installs on one meshi: while one loads
// ump's rescue image, the other waits at load-image without a jump of its
// server, and goes on once the first is done with it.
func TestInstallOneLoadAtATime(t *testing.T) {
	s := needSuite(t)
	slot := &loadSlot{}
	var mu sync.Mutex
	// atEntry is called as the first server begins its jump, while the
	// first install's load-image waits for it
	var atEntry func()
	hosts := make([]*rescueHost, 2)
	reqs := make([]v1alpha1.OperationRequest, 2)
	for i := range hosts {
		d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) {
			if i > 0 {
				return
			}
			exec := o.Exec
			o.Exec = func(c *installtest.Command) (int, bool) {
				if strings.Contains(c.Line, "kexec-into-rescue.sh") {
					mu.Lock()
					at := atEntry
					atEntry = nil
					mu.Unlock()
					if at != nil {
						at()
					}
				}
				return exec(c)
			}
		}})
		options := d.options
		d.options = func(o *Options) {
			options(o)
			o.loads = slot
		}
		d.restart()
		d.keepSurvey()
		reqs[i] = d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
		d.run(v1alpha1.StepLoadImage)
		hosts[i] = d
	}
	first, second := hosts[0], hosts[1]
	var waited *v1alpha1.OperationStatus
	var waitErr error
	mu.Lock()
	atEntry = func() {
		_, err := second.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: second.key})
		h, gerr := s.getHost(second.key.Namespace, second.key.Name)
		if err == nil {
			err = gerr
		}
		mu.Lock()
		defer mu.Unlock()
		waitErr = err
		if h != nil {
			waited = h.Status.LastOperation
		}
	}
	mu.Unlock()
	first.run(v1alpha1.StepWaitImage)
	mu.Lock()
	if waitErr != nil || waited == nil || waited.Step != v1alpha1.StepLoadImage || waited.State != v1alpha1.OperationRunning ||
		waited.Progress != "another install loads ump's rescue image now; this one waits" {
		t.Errorf("the second install meanwhile: %+v, %v", waited, waitErr)
	}
	mu.Unlock()
	if n := second.srv.Count("entry"); n != 0 {
		t.Errorf("the second server jumped %d times while the first loaded", n)
	}
	for i, d := range hosts {
		h := d.run("")
		if op := h.Status.LastOperation; op.ID != reqs[i].ID || op.State != v1alpha1.OperationSucceeded {
			t.Errorf("install %d ended %s: %s", i, op.State, op.Message)
		}
		if d.srv.Count("entry") != 1 {
			t.Errorf("install %d: the server saw %q", i, d.srv.Effects())
		}
	}
	if !slot.take("another") {
		t.Error("the slot is still taken")
	}
}

// TestLoadSlot: the slot is the first operation's until it gives it
// back; it takes it again as often as it likes, and nobody else gives it
// back for it.
func TestLoadSlot(t *testing.T) {
	var l loadSlot
	switch {
	case !l.take("a"), !l.take("a"):
		t.Fatal("a does not get the slot")
	case l.take("b"):
		t.Fatal("b gets the slot a has")
	}
	l.give("b")
	if l.take("b") {
		t.Fatal("b gave back the slot a has")
	}
	l.give("a")
	if !l.take("b") {
		t.Fatal("b does not get the slot a gave back")
	}
}

// TestInstallProgress: the connection to the installer ends while it
// runs, and meshi follows it again from where it was. Each line of the
// installer that progress shows, it shows once, in the installer's order.
func TestInstallProgress(t *testing.T) {
	s := needSuite(t)
	t.Parallel()
	d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.Install = installtest.LoseConnection }})
	var mu sync.Mutex
	var shown []string
	inner := d.c.(client.WithWatch)
	d.c = interceptor.NewClient(inner, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			err := c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			if h, ok := obj.(*v1alpha1.MeshiHost); ok && err == nil && h.Status.LastOperation != nil {
				mu.Lock()
				if p := h.Status.LastOperation.Progress; len(shown) == 0 || shown[len(shown)-1] != p {
					shown = append(shown, p)
				}
				mu.Unlock()
			}
			return err
		},
	})
	d.restart()
	d.keepSurvey()
	req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
	h := d.run("")
	op := h.Status.LastOperation
	if op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || d.srv.Count("install") != 1 {
		t.Fatalf("ended %s: %s; the server saw %q", op.State, op.Message, d.srv.Effects())
	}
	mu.Lock()
	defer mu.Unlock()
	var lines []string
	for _, p := range shown {
		if line, ok := strings.CutPrefix(p, "run-installer: ==> "); ok {
			lines = append(lines, line)
		}
	}
	order := []string{"writing begins", "wiping the disks", "partitioning /dev/nvme0n1", "unpacking the OS image", "installing the boot loader", "done"}
	last := -1
	for _, line := range lines {
		i := slices.Index(order, line)
		if i <= last {
			raw, _ := json.Marshal(shown)
			t.Fatalf("progress showed %q out of the installer's order, or twice: %s", line, raw)
		}
		last = i
	}
	if len(lines) == 0 {
		t.Errorf("progress showed no line of the installer: %q", shown)
	}
}
