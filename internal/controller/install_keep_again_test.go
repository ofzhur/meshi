// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
)

// writtenNote is what the message of an install that keeps the data adds
// where its installer was done and nobody saw the new system run.
const writtenNote = "the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release"

// shutsDownLater is what it adds where the system took the shutdown and
// still runs.
const shutsDownLater = "its system took the shutdown and may still go down: once nothing has answered there for 2 minutes, reset it"

// halfShutsDownLater is newSystemNote where the server still shuts down: a
// reset would start what is half-written.
const halfShutsDownLater = newSystemNote + "; its system took the shutdown and may still go down: switch it off at its provider only once nothing has answered there for 2 minutes, then install again"

// withdraw takes the operation's request back, as a person does who cancels
// it.
func (d *rescueHost) withdraw() {
	d.t.Helper()
	d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
}

// lookNow keeps a look at the server's disks beside the decision, as an
// inspection does.
func (d *rescueHost) lookNow() {
	d.t.Helper()
	ctx, h := context.Background(), d.host()
	survey := d.srv.Disks()
	survey.From = umpdisks.FromRescue
	news := d.r.keepLook(ctx, d.r.patcher(), h, "look-between", &inspect.Look{Survey: survey}, "")
	if err := patchStatus(ctx, d.r.patcher(), h, func(h *v1alpha1.MeshiHost) { news.apply(h, d.clock.Now()) }); err != nil {
		d.t.Fatalf("keeping the look: %v", err)
	}
}

// expectVerdict checks what the host says of its disks, once the controller
// looked at it again.
func (d *rescueHost) expectVerdict(state v1alpha1.DisksDecisionState, reason, message string) {
	d.t.Helper()
	d.once()
	h := d.host()
	cond := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionDisksFree)
	if cond == nil || cond.Reason != reason || !strings.Contains(cond.Message, message) || h.Status.Disks == nil || h.Status.Disks.Decision != state {
		d.t.Errorf("DisksFree %+v, disks %+v; want %s, %s: %s", cond, h.Status.Disks, state, reason, message)
	}
}

// TestInstallKeepLookBetween: somebody looks at the server between an
// install that failed while it wrote and the next one. The look finds the
// old system gone, and nobody can decide to keep the data from it: the
// decision holds, and the next install goes on with it, in the rescue system
// where the server waits or, after a restart, in a new one.
func TestInstallKeepLookBetween(t *testing.T) {
	s := needSuite(t)
	for _, restarted := range []bool{false, true} {
		t.Run(map[bool]string{false: "still in the rescue system", true: "restarted"}[restarted], func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: robotType})
			if restarted {
				d.srv.Reset()
				d.srv.PowerOff()
			}
			d.lookNow()
			if again, _ := hostdisks.Make(d.srv.Disks(), umpdisks.Wish{Way: umpdisks.WayKeep}, umpdisks.Machine{}); again != nil {
				t.Error("the data can be kept from the look as well")
			}
			// also once it is old
			d.clock.Add(v1alpha1.DecisionLife + time.Hour)
			d.expectVerdict(v1alpha1.DecisionDecided, v1alpha1.DisksFreeKeepsData, "it can be installed, not claimed")
			req := d.install(decision)
			h := d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectInstalled(h, req)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepMissedOnce: a kept volume is away in one attempt after an
// install that failed while it wrote, and back in the next: what is missing
// ends the one, and the other goes through, also where the server still runs
// the rescue system of the attempt between.
func TestInstallKeepMissedOnce(t *testing.T) {
	s := needSuite(t)
	for _, off := range []bool{false, true} {
		t.Run(map[bool]string{false: "still in the rescue system", true: "switched off"}[off], func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: robotType})
			d.srv.PowerOff()
			all := d.srv.Disks()
			d.changeSurvey(func(s *umpdisks.Survey) {
				s.Things = slices.DeleteFunc(s.Things, func(t umpdisks.Thing) bool { return t.Name == "data/backup" })
			})
			d.install(decision)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "Since anna decided: data/backup was to stay, and it is not there") || !strings.Contains(op.Message, newSystemNote) {
				t.Errorf("without it: ended %s: %s", op.State, op.Message)
			}
			d.expectVerdict(v1alpha1.DecisionDecided, v1alpha1.DisksFreeKeepsData, "")
			if off {
				d.srv.PowerOff()
			}
			if err := d.srv.SetDisks(all); err != nil {
				t.Fatal(err)
			}
			req := d.install(decision)
			h = d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("with it: ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectInstalled(h, req)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepWrittenAlready: an install that ended after its installer
// was done, and before the new system was seen to run. Its message says so,
// and does not ask to install again. An install with the same decision finds
// the new system in place of the one that was decided about, where the server
// runs it with no restart: nothing is written, and the message says what a
// person can do. A new decision, from the look of that install, replaces the
// system.
func TestInstallKeepWrittenAlready(t *testing.T) {
	s := needSuite(t)
	for _, step := range []string{v1alpha1.StepBootFromDisks, v1alpha1.StepReboot, v1alpha1.StepVerify} {
		for _, off := range []bool{false, true} {
			t.Run(step+map[bool]string{true: ", then off"}[off], func(t *testing.T) {
				t.Parallel()
				d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
				before := d.srv.Disks()
				first := d.install(decision)
				d.run(step)
				d.withdraw()
				h := d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, writtenNote) || strings.Contains(op.Message, "half-written") {
					t.Errorf("cancelled: ended %s: %s", op.State, op.Message)
				}
				if hold := h.Spec.Hold; hold == nil || hold.OperationID != first.ID {
					t.Errorf("hold %+v", hold)
				}
				if off {
					d.srv.PowerOff()
				}
				runs := step == v1alpha1.StepVerify && !off
				effects := d.srv.Effects()

				d.install(decision)
				h = d.run("")
				op = h.Status.LastOperation
				want := []string{
					"Nothing was written. node-1 stays in ump's rescue system. The system that the last install wrote is on system/root, in place of the one that anna decided about",
					"to replace it too, decide about the disks of node-1 again, as they are now; to keep it, release the host and reset it",
				}
				if runs {
					want = []string{
						"Nothing was written and node-1 was not restarted. The system that the last install wrote runs there, in place of the one that anna decided about",
						"to replace it too, decide about the disks of node-1 again, as they are now; to keep it, release the host",
					}
					d.expectEffects(effects...)
				}
				for _, text := range want {
					if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, text) {
						t.Errorf("again: ended %s: %s; want %q", op.State, op.Message, text)
					}
				}
				if strings.Contains(op.Message, "half-written") || strings.Contains(op.Message, "install again") || d.srv.Count("install") != 1 {
					t.Errorf("again: the server saw %q: %s", d.srv.Effects(), op.Message)
				}
				d.expectDataKept(before)
				d.expectVerdict(v1alpha1.DecisionChanged, v1alpha1.DisksFreeChanged, "the installer would replace the system on system/root")

				last := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayKeep}))
				h = d.run("")
				if op := h.Status.LastOperation; op.ID != last.ID || op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("with a new decision: ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				d.expectInstalled(h, last)
				d.expectDataKept(before)
			})
		}
	}
}

// keepWritten is a keepHost after an install that ended once its installer
// was done, before anybody saw the new system run, and which runs; and a
// person's new decision to keep the data, which is about that system.
func (s *testSuite) keepWritten(t *testing.T, setup rescueSetup) (*rescueHost, *v1alpha1.DiskDecision, v1alpha1.OperationRequest) {
	t.Helper()
	d, decision := s.keepHost(t, setup, nil)
	first := d.install(decision)
	d.run(v1alpha1.StepVerify)
	d.withdraw()
	if h := d.run(""); h.Status.LastOperation.State != v1alpha1.OperationFailed || !strings.Contains(h.Status.LastOperation.Message, writtenNote) {
		t.Fatalf("the first install ended %s: %s", h.Status.LastOperation.State, h.Status.LastOperation.Message)
	}
	d.expectServer(installtest.SystemInstalled)
	d.giveFstab()
	d.lookNow()
	last := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayKeep})
	if last.Hash == decision.Hash {
		t.Fatal("the new decision is the one before")
	}
	return d, last, first
}

// giveFstab has a look find an /etc/fstab in the system that an installer
// wrote, as one does on a real server: installtest's has none.
func (d *rescueHost) giveFstab() {
	d.t.Helper()
	d.changeSurvey(func(s *umpdisks.Survey) {
		for i := range s.Systems {
			y := &s.Systems[i]
			j := slices.IndexFunc(s.Things, func(t umpdisks.Thing) bool { return t.Key == y.Root })
			if j >= 0 && len(y.Mounts) == 0 {
				y.Mounts = []umpdisks.SystemMount{{At: "/", Type: s.Things[j].Holds, Thing: y.Root}}
			}
		}
	})
}

// expectHeldFor checks that the host is held for an install, as it was
// before a later one that wrote nothing.
func (d *rescueHost) expectHeldFor(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest) {
	d.t.Helper()
	if hold := h.Spec.Hold; hold == nil || hold.OperationID != req.ID {
		d.t.Errorf("hold %+v, want that of %s", hold, req.ID)
	}
}

// TestInstallKeepWrittenShutDown: an install after one that wrote its system
// completely shuts that system down, and does not come to its reset: a person
// cancels it, or the system hangs. Nothing is half-written, so a server that
// went down starts that system again, also where somebody started it into the
// provider's rescue system meanwhile; one that hangs is left, and the
// message says so. No message speaks of half-written disks.
func TestInstallKeepWrittenShutDown(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name   string
		typ    v1alpha1.ProviderType
		hangs  bool
		starts bool
	}{
		{name: "cancelled", typ: robotType},
		{name: "cancelled, Hetzner Cloud", typ: cloudType},
		{name: "cancelled, then started by somebody", typ: robotType, starts: true},
		{name: "hangs", typ: robotType, hangs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision, first := s.keepWritten(t, rescueSetup{typ: tc.typ})
			before := d.srv.Disks()
			effects := append(d.srv.Effects(), "arm", "shutdown")
			if tc.hangs {
				d.srv.Configure(func(o *installtest.Options) { o.ShutdownTime = -1 })
			}
			d.install(decision)
			if !tc.hangs {
				d.cancelledShutdown(nil)
				d.awaitShutdown()
			}
			if tc.starts {
				d.srv.Reset()
				effects = append(effects, "reset")
			}
			h := d.run("")
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || strings.Contains(op.Message, "half-written") || strings.Contains(op.Message, shutsDownLater) != tc.hangs {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectDataKept(before)
			d.expectHeldFor(h, first)
			if tc.hangs {
				d.expectServer(installtest.SystemStopping)
				d.expectEffects(append(effects, "disarm")...)
				return
			}
			d.expectServer(installtest.SystemInstalled)
			if !tc.starts {
				// the start by somebody used the arm up
				effects = append(effects, "disarm")
			}
			d.expectEffects(append(effects, "reset")...)
			req := d.install(decision)
			h = d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("again: ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectInstalled(h, req)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepWrittenOtherPort: the system that an earlier install wrote
// has its SSH server on port 22, whatever port the account has for the one
// before it. meshi stops before its shutdown goes out, the install is
// cancelled, and later the way to the server is gone. That nothing listens on
// the account's port does not say that the system took the shutdown: it runs,
// and is not reset.
func TestInstallKeepWrittenOtherPort(t *testing.T) {
	s := needSuite(t)
	d, decision, _ := s.keepWritten(t, rescueSetup{
		typ:     robotType,
		machine: func(o *installtest.Options) { o.RunningPort = 2222 },
		account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 },
	})
	before, shutdowns := d.srv.Disks(), d.srv.Count("shutdown")
	d.install(decision)
	d.stopRecord = func(cp *rescueAcquisition) bool {
		return cp.Rescue != nil && cp.Rescue.Phase == install.PhaseShutdown && cp.Rescue.Started
	}
	d.until("the shutdown", func(*v1alpha1.MeshiHost) bool { return d.stopped })
	if n := d.srv.Count("shutdown"); n > shutdowns {
		t.Fatalf("%d shutdowns went out", n-shutdowns)
	}
	d.withdraw()
	var looks atomic.Int32
	d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, port, _ := net.SplitHostPort(addr); port == "2222" {
			looks.Add(1)
		}
		if looks.Load() > 1 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrDeadlineExceeded}
		}
		return d.srv.Dial(ctx, network, addr)
	}
	d.restart()
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server may be shut down: look at it at its provider") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if looks.Load() < 2 {
		t.Errorf("%d looks at the account's port", looks.Load())
	}
	d.expectServer(installtest.SystemInstalled)
	d.expectDataKept(before)
}

// TestInstallKeepHalfWrittenShutDown: the disks are half-written, and an
// attempt in between left the server in the provider's rescue system. The
// next one shuts that system down, and is cancelled as it does. Nothing
// starts the server from its disks. The message says that it may still go
// down, and that it has to be switched off before the next install, but only
// once it is down. That install goes through then.
func TestInstallKeepHalfWrittenShutDown(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: typ})
			d.srv.PowerOff()
			d.install(decision)
			d.run(v1alpha1.StepLoadImage)
			d.withdraw()
			if op := d.run("").Status.LastOperation; !strings.HasSuffix(op.Message, newSystemNote) {
				t.Errorf("cancelled in the rescue system: ended %s: %s", op.State, op.Message)
			}
			d.expectServer(installtest.SystemRescue)
			effects := d.srv.Effects()
			d.install(decision)
			d.cancelledShutdown(nil)
			d.awaitShutdown()
			h := d.run("")
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, halfShutsDownLater) || slices.Contains(op.Cleanup.Steps, v1alpha1.StepBootBack) {
				t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
			}
			d.expectServer(installtest.SystemHalted)
			d.expectEffects(append(effects, "arm", "shutdown", "disarm")...)
			d.srv.PowerOff()
			req := d.install(decision)
			h = d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("again: ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectInstalled(h, req)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepAnotherName: an install is cancelled as its installer runs,
// and asked for again with another host name. The installer was done
// meanwhile: the next install does not follow its run, finds the new system
// there, and says so.
func TestInstallKeepAnotherName(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	d.install(decision)
	d.stopEffect, d.atEffect = "install 1", d.withdraw
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, newSystemNote) {
		t.Errorf("cancelled: ended %s: %s", op.State, op.Message)
	}
	for end := time.Now().Add(waitTimeout); len(sameThings(before, d.srv.Disks(), replacedVolumes)) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the installer did not write")
		}
	}
	d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionInstall,
		map[string]string{v1alpha1.ParamProfile: installProfile, v1alpha1.ParamHostname: "web-02", v1alpha1.ParamDecision: decision.Hash})
	h = d.run("")
	const want = "Nothing more was written. node-1 stays in ump's rescue system. The system that the last install wrote is on system/root, in place of the one that anna decided about"
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, want) || strings.Contains(op.Message, "install again") || d.srv.Count("install") != 1 {
		t.Errorf("ended %s: %s; the server saw %q", op.State, op.Message, d.srv.Effects())
	}
	d.expectDataKept(before)
}

// TestInstallKeepSavedAgain: a person saves the same decision again after an
// install that failed while it wrote, or takes it back and decides the same
// again, which takes the install's mark off it. The next install knows what
// that one wrote to, and goes on in its rescue system.
func TestInstallKeepSavedAgain(t *testing.T) {
	s := needSuite(t)
	for _, takenBack := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved again", true: "taken back and decided again"}[takenBack], func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: robotType})
			effects := d.srv.Effects()
			if takenBack {
				d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil })
				d.once()
			}
			again := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayKeep})
			if again.Hash != decision.Hash {
				t.Fatalf("another decision: %s, %s", again.Hash, decision.Hash)
			}
			d.once()
			req := d.install(again)
			h := d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectEffects(append(effects, "install", "reboot")...)
			d.expectInstalled(h, req)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepUsedDecision: an install went through and was cancelled at
// its look afterwards, so that its decision is still there. It is about the
// system that is gone, and is good for no other install.
func TestInstallKeepUsedDecision(t *testing.T) {
	s := needSuite(t)
	for _, keepRoot := range []bool{false, true} {
		t.Run(map[bool]string{false: "the old root formatted", true: "its files kept"}[keepRoot], func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType}, &umpdisks.KeepWish{KeepRoot: keepRoot})
			before := d.srv.Disks()
			first := d.install(decision)
			d.run(v1alpha1.StepLookAfter)
			d.withdraw()
			h := d.run("")
			if in := v1alpha1.LatestInstall(h); in == nil || in.OperationID != first.ID || in.State != v1alpha1.InstallSucceeded {
				t.Fatalf("install %+v: %s", in, h.Status.LastOperation.Message)
			}
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != first.ID {
				t.Fatalf("the decision %+v", kept.Spec.Decision)
			}
			const used = "node-1 was installed with this decision already: look at it and decide again"
			d.expectVerdict(v1alpha1.DecisionChanged, v1alpha1.DisksFreeChanged, used)
			effects := d.srv.Effects()
			d.install(decision)
			h = d.run("")
			if op := h.Status.LastOperation; !failedInCheck(op) || !strings.Contains(op.Message, used) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if hold := h.Spec.Hold; hold == nil || hold.OperationID != first.ID {
				t.Errorf("hold %+v", hold)
			}
			d.expectEffects(effects...)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepUnread: an install whose installer was done, and whose
// record of the new system could not be read. The next one reads it, and its
// entry says what was kept like any other.
func TestInstallKeepUnread(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	var broken atomic.Bool
	broken.Store(true)
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if broken.Load() && strings.Contains(c.Line, "/ssh_host_*_key.pub") && strings.Contains(c.Line, "fact") {
				return 1, true
			}
			return exec(c)
		}
	})
	d.install(decision)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || d.srv.Count("install") != 1 {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	broken.Store(false)
	req := d.install(decision)
	h = d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || d.srv.Count("install") != 1 {
		t.Fatalf("ended %s: %s; the server saw %q", op.State, op.Message, d.srv.Effects())
	}
	d.expectInstalled(h, req)
	if in := v1alpha1.LatestInstall(h); in.Kept != 3 {
		t.Errorf("install %+v", in)
	}
	d.expectDataKept(before)
}

// TestInstallKeepReleased: a host that an install kept the data on, or half
// wrote, is not for others once it is released: its data is still there. It
// is Pending until somebody frees the disks, also where the account never had
// acquisition, so that nothing else set the gate.
func TestInstallKeepReleased(t *testing.T) {
	s := needSuite(t)
	for _, half := range []bool{false, true} {
		t.Run(map[bool]string{false: "installed", true: "half-written"}[half], func(t *testing.T) {
			t.Parallel()
			var d *rescueHost
			if half {
				d, _, _ = s.keepHalfWritten(t, rescueSetup{typ: robotType})
			} else {
				var decision *v1alpha1.DiskDecision
				d, decision = s.keepHost(t, rescueSetup{typ: robotType}, nil)
				if d.once(); d.host().Status.Disks.Gate {
					t.Fatal("the host has the gate before the install")
				}
				d.install(decision)
				d.run("")
			}
			d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionRelease, map[string]string{v1alpha1.ParamDisks: v1alpha1.ReleaseAsk})
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "released: the disks are kept; node-1 is Pending" {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.once()
			if h = d.host(); h.Status.Phase != v1alpha1.HostPending || h.Status.Disks == nil || !h.Status.Disks.Gate || h.Spec.Hold != nil {
				t.Errorf("phase %s, disks %+v, hold %+v", h.Status.Phase, h.Status.Disks, h.Spec.Hold)
			}
		})
	}
}
