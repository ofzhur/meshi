// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// newSystemNote is what the message of an install that keeps the data adds
// where the new system may be half-written.
const newSystemNote = "the new system may be half-written: install again, or release"

// staysNote is newSystemNote where the server is still in the rescue system.
const staysNote = newSystemNote + "; the server stays in the rescue system"

// silentNote is newSystemNote where the server answers nothing.
const silentNote = newSystemNote + "; the server does not answer: look at it at its provider"

// keptVolumes are the names of what the way keep leaves alone on an
// installtest.LVMSurvey server, and replacedVolumes of what it formats.
var (
	keptVolumes     = []string{"nvme0n1p1", "nvme0n1p3", "system/home", "sda", "sdb", "data/pg", "data/backup"}
	replacedVolumes = []string{"nvme0n1p2", "system/root"}
)

// keepHost is an installHost whose server has installtest.LVMSurvey on its
// disks: Debian 12 with its root and /home in the volume group "system",
// and the group "data" with PostgreSQL's files on two others. keepSurvey
// has seen them, and a person decided to keep the data.
func (s *testSuite) keepHost(t *testing.T, setup rescueSetup, wish *umpdisks.KeepWish) (*rescueHost, *v1alpha1.DiskDecision) {
	t.Helper()
	d := s.installHost(t, setup)
	if err := d.srv.SetDisks(installtest.LVMSurvey()); err != nil {
		t.Fatal(err)
	}
	d.keepSurvey()
	return d, d.decideInstall(umpdisks.Wish{Way: umpdisks.WayKeep, Keep: wish})
}

// thingNamed is a partition or volume of a look, by its name; nil for none.
func thingNamed(s *umpdisks.Survey, name string) *umpdisks.Thing {
	for i := range s.Things {
		if s.Things[i].Name == name {
			return &s.Things[i]
		}
	}
	return nil
}

// sameThings are those of the named partitions and volumes that are on both
// looks with the same contents.
func sameThings(a, b *umpdisks.Survey, names []string) []string {
	var out []string
	for _, name := range names {
		x, y := thingNamed(a, name), thingNamed(b, name)
		if x != nil && y != nil && x.Holds == y.Holds && x.Used == y.Used && slices.Equal(x.Contents, y.Contents) {
			out = append(out, name)
		}
	}
	return out
}

// expectDataKept checks what the way keep promises, wherever an install ended:
// no kept volume was formatted, and no system that ran was cut off
// (expectNoneCut).
func (d *rescueHost) expectDataKept(before *umpdisks.Survey) {
	d.t.Helper()
	if got, want := sameThings(before, d.srv.Disks(), keptVolumes), sameThings(before, before, keptVolumes); !slices.Equal(got, want) {
		d.t.Errorf("unchanged are only %q of %q", got, want)
	}
	d.expectNoneCut()
}

// expectNoneCut checks that the provider was asked to restart or switch the
// server only while no system ran there that had not shut down (one that
// shuts down still runs).
func (d *rescueHost) expectNoneCut() {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.restarted {
		if strings.HasSuffix(r, ": "+installtest.SystemRunning) || strings.HasSuffix(r, ": "+installtest.SystemStopping) || strings.HasSuffix(r, ": "+installtest.SystemInstalled) {
			d.t.Errorf("the provider was asked for a %s (%q)", r, d.restarted)
		}
	}
}

// TestInstallKeep: the owner's example: the old root is formatted, the
// volume group with its volumes stays and is mounted where it was. On Robot
// and on Hetzner Cloud, on a server that is on, which is shut down before
// the reset, and on one that is off.
func TestInstallKeep(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, off := range []bool{false, true} {
			name := string(typ) + map[bool]string{false: ", on", true: ", off"}[off]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				testInstallKeep(t, s, typ, off)
			})
		}
	}
}

func testInstallKeep(t *testing.T, s *testSuite, typ v1alpha1.ProviderType, off bool) {
	d, decision := s.keepHost(t, rescueSetup{typ: typ, off: off}, nil)
	before := d.srv.Disks()
	req := d.install(decision)
	d.run(v1alpha1.StepTakeDecision)
	d.expectDataKept(before)
	kept := d.s.hostDisks(t, d.key)
	if c := kept.Status.LastCheck; c == nil || c.OperationID != req.ID || c.Result != v1alpha1.DiskCheckSame || !strings.Contains(c.Plan, `"entries"`) {
		t.Errorf("the check before the first write: %+v", c)
	}
	d.run(v1alpha1.StepRunInstaller)
	kept = d.s.hostDisks(t, d.key)
	if kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != req.ID || kept.Status.Written == nil || len(kept.Status.Written.Places) == 0 {
		t.Errorf("the decision taken: %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "is installed as web-01. Held until someone releases it") {
		t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	want := []string{"arm", "shutdown", "reset", "entry", "install", "reboot"}
	switch {
	case off && typ == cloudType:
		// Hetzner Cloud's reset switches a server on that is off
		want = []string{"arm", "reset", "entry", "install", "reboot"}
	case off:
		want = []string{"arm", "power-on", "entry", "install", "reboot"}
	}
	d.expectEffects(want...)
	if p := d.srv.Problems(); len(p) > 0 {
		t.Errorf("side effects without their record before them: %q", p)
	}
	d.expectDataKept(before)
	after := d.srv.Disks()
	if got := sameThings(before, after, replacedVolumes); len(got) > 0 {
		t.Errorf("not formatted: %q", got)
	}
	if pg := thingNamed(after, "data/pg"); pg == nil || !slices.Contains(pg.At, "/var/lib/postgresql") {
		t.Errorf("data/pg is not mounted where it was: %+v", pg)
	}
	d.expectInstalled(h, req)
	if in := v1alpha1.LatestInstall(h); in == nil || in.Way != umpdisks.WayKeep || in.Kept != 3 || in.KeptRoot != "" {
		t.Errorf("install %+v", in)
	}
	kept = d.s.hostDisks(t, d.key)
	if kept.Spec.Decision != nil || kept.Status.Written != nil {
		t.Errorf("after the install: decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
	if a := kept.Status.Afterwards; a == nil || a.OperationID != req.ID || a.Result != v1alpha1.AfterwardsPassed {
		t.Errorf("afterwards %+v", a)
	}
	if h.Spec.Hold == nil || h.Spec.Hold.Reason != v1alpha1.HoldInstall || h.Status.Phase != v1alpha1.HostHeld {
		t.Errorf("hold %+v, %s", h.Spec.Hold, h.Status.Phase)
	}
	if ev := d.expectAudit(req); ev.Details["way"] != umpdisks.WayKeep {
		t.Errorf("audit details %v", ev.Details)
	}
	d.expectKeysListed()
	d.expectNoSecrets()
}

// changeSurvey changes what is on the server's disks, as somebody does who
// works on the server.
func (d *rescueHost) changeSurvey(change func(*umpdisks.Survey)) {
	d.t.Helper()
	survey := d.srv.Disks()
	change(survey)
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
}

// addMail adds a volume with mail to the group "data", which the old system
// mounts at at; nowhere for "".
func (d *rescueHost) addMail(at string) {
	d.t.Helper()
	d.changeSurvey(func(s *umpdisks.Survey) {
		mail := umpdisks.Thing{
			Key: "mail", On: []string{thingNamed(s, "sda").Key}, Kind: umpdisks.KindVolume, Name: "data/mail", Holds: "ext4", Label: "mail", Size: 40 << 30, Used: 30 << 30,
			Contents: []umpdisks.Identity{{Kind: umpdisks.IDVolume, Value: "a1b2c3-d4e5-f6a7-b8c9-d0e1-f2a3-b4c5d6"}, {Kind: umpdisks.IDFS, Value: "3f2b1c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"}},
		}
		if at != "" {
			mail.At = []string{at}
		}
		s.Things = append(s.Things, mail)
		for i := range s.Groups {
			if s.Groups[i].Name == "data" {
				s.Groups[i].Members = append(s.Groups[i].Members, "mail")
			}
		}
	})
}

// TestInstallKeepAdded: a volume that somebody added after the decision,
// before the shutdown or while the server restarts. The way keep writes to
// the old system alone, so the install goes through and the volume is as it
// was.
func TestInstallKeepAdded(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct{ name, step, at string }{
		{name: "before the shutdown", step: v1alpha1.StepLook},
		{name: "before the shutdown, mounted", step: v1alpha1.StepLook, at: "/var/mail"},
		{name: "in the rescue system", step: v1alpha1.StepCheckDisks},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
			req := d.install(decision)
			d.run(tc.step)
			d.addMail(tc.at)
			before := d.srv.Disks()
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectInstalled(h, req)
			d.expectDataKept(before)
			if got := sameThings(before, d.srv.Disks(), []string{"data/mail"}); len(got) != 1 {
				t.Error("data/mail is not as it was")
			}
		})
	}
}

// TestInstallKeepNothingWritten: what ends an install that keeps the data
// before its first write. Up to the shutdown the server is not touched;
// after it the server starts its old system again. The hold, and the
// decision's mark, are gone.
func TestInstallKeepNothingWritten(t *testing.T) {
	s := needSuite(t)
	holdOnly := []string{v1alpha1.StepRestoreHold}
	dropBackup := func(d *rescueHost) {
		d.changeSurvey(func(s *umpdisks.Survey) {
			s.Things = slices.DeleteFunc(s.Things, func(t umpdisks.Thing) bool { return t.Name == "data/backup" })
		})
	}
	fillRoot := func(d *rescueHost) {
		d.changeSurvey(func(s *umpdisks.Survey) { thingNamed(s, "system/root").Used = 45 << 30 })
	}
	for _, tc := range []struct {
		name string
		// machine is how the server is, storage changes ump's storage.
		machine func(*installtest.Options)
		storage func(*osprofiletest.Storage)
		account func(*v1alpha1.MeshiAccount)
		// change changes the server right before the step at.
		at     string
		change func(*rescueHost)
		// message is in the operation's message; restarted says that the
		// server was shut down and restarted.
		message   string
		restarted bool
	}{
		{
			name: "a kept volume gone, seen before the shutdown", at: v1alpha1.StepLook, change: dropBackup,
			message: "Nothing was written and node-1 was not restarted. Since anna decided: data/backup",
		},
		{
			name: "a kept volume gone, seen in ump's rescue system", at: v1alpha1.StepCheckDisks, change: dropBackup,
			message: "Nothing was written. node-1 starts its old system again. Since anna decided: data/backup", restarted: true,
		},
		{
			name: "more on the old root, seen before the shutdown", at: v1alpha1.StepLook, change: fillRoot,
			message: "Nothing was written and node-1 was not restarted. Since anna decided: system/root",
		},
		{
			name: "more on the old root, seen in ump's rescue system", at: v1alpha1.StepCheckDisks, change: fillRoot,
			message: "Nothing was written. node-1 starts its old system again. Since anna decided: system/root", restarted: true,
		},
		{
			name: "an installer that would format a kept volume",
			machine: func(o *installtest.Options) {
				o.Plan = func(plan map[string]any) {
					for _, one := range plan["entries"].([]any) {
						if e := one.(map[string]any); e["mountpoint"] == "/var/lib/postgresql" {
							plan["format"] = append(plan["format"].([]any), map[string]any{
								"device": e["device"], "filesystem": "ext4", "mountpoint": e["mountpoint"], "how": "mkfs", "subvolume": "", "was": "xfs", "label": "", "size_mb": 1000 << 10,
								"uuid": strings.TrimPrefix(e["spec"].(string), "UUID="),
							})
						}
					}
				}
			},
			message: `Nothing was written. node-1 starts its old system again. Since anna decided: `, restarted: true,
		},
		{
			name: "an installer that refuses", machine: func(o *installtest.Options) { o.Install = installtest.Refuse },
			message: "the old root is read-only", restarted: true,
		},
		{
			name: "an installer older than the storage says", machine: func(o *installtest.Options) { o.OldInstaller = true },
			message: "check-disks of install failed: ", restarted: true,
		},
		{
			name: "a storage with an older installer",
			storage: func(st *osprofiletest.Storage) {
				st.Set("/install/capabilities.json", `{"format": 1, "features": ["exact-disks", "writing-begins", "checked"]}`)
			},
			message: "check of install failed: the installer in ump's storage is too old for this",
		},
		{
			name: "nobody lets meshi in", account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 },
			message: "node-1 lets nobody in, so it cannot be shut down cleanly",
		},
		{
			name: "a key the server does not know", account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.User = "ops" },
			message: "node-1 lets nobody in, so it cannot be shut down cleanly: meshi shuts it down with the account's key only. Put that key on the server, have it wait in the rescue system first, without a reset, and install there, or choose another way",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType, machine: tc.machine, account: tc.account}, nil)
			if tc.storage != nil {
				d.storage(tc.storage)
			}
			d.install(decision)
			if tc.at != "" {
				d.run(tc.at)
			}
			if tc.change != nil {
				tc.change(d)
			}
			before := d.srv.Disks()
			h := d.run("")
			op := h.Status.LastOperation
			cleanup := holdOnly
			if tc.restarted {
				cleanup = wayBack
			}
			if op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, cleanup) || !strings.Contains(op.Message, tc.message) {
				t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
			}
			if strings.Contains(op.Message, "half-written") || strings.Contains(op.Message, "not be reset") || strings.Contains(op.Message, "rescue system;") ||
				strings.Contains(op.Message, "UMP's rescue system") || tc.restarted && !strings.Contains(op.Message, "node-1 starts its old system again") {
				t.Errorf("the message says more than was done: %s", op.Message)
			}
			d.expectServer(installtest.SystemRunning)
			if got := d.srv.Count("reset"); d.srv.Count("shutdown") != map[bool]int{true: 1}[tc.restarted] || (got > 0) != tc.restarted || got > 2 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			d.expectDataKept(before)
			if same := sameThings(before, d.srv.Disks(), replacedVolumes); len(same) != len(replacedVolumes) {
				t.Errorf("of the old system only %q are as before", same)
			}
			d.expectNotHeld(h)
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
				t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
		})
	}
}

// storage has the host's install read ump's files from a storage of its
// own, which change changes.
func (d *rescueHost) storage(change func(*osprofiletest.Storage)) {
	d.t.Helper()
	st := osprofiletest.New()
	change(st)
	url := newServer(d.t, st)
	profiles := osprofile.New(osprofile.Options{URL: url})
	d.options = func(o *Options) { o.Profiles = profiles }
	d.restart()
}

// TestInstallKeepShutdownHangs: a system that takes the shutdown and does
// not go down in ump's time: the provider was asked for no restart, its
// rescue system is disarmed, the old system is left as it is, and the
// message says so and what to do.
func TestInstallKeepShutdownHangs(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: typ, machine: func(o *installtest.Options) { o.ShutdownTime = -1 }}, nil)
			before := d.srv.Disks()
			req := d.install(decision)
			h := d.run("")
			op := h.Status.LastOperation
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message,
				"node-1 did not shut down. Nothing was written, and it was not reset. Stop what hangs there, or look through the rescue system") {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if op.Cleanup == nil || slices.Contains(op.Cleanup.Steps, v1alpha1.StepBootBack) || !slices.Contains(op.Cleanup.Steps, v1alpha1.StepRestoreHold) {
				t.Errorf("cleanup %+v", op.Cleanup)
			}
			d.mu.Lock()
			restarted := slices.Clone(d.restarted)
			d.mu.Unlock()
			if got := d.srv.System(); got != installtest.SystemStopping || len(restarted) > 0 || d.srv.Armed() {
				t.Errorf("the server runs %s, armed %v; the provider was asked for %q", got, d.srv.Armed(), restarted)
			}
			d.expectDataKept(before)
			d.expectNotHeld(h)
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != "" {
				t.Errorf("the decision %+v", kept.Spec.Decision)
			}
		})
	}
}

// TestInstallKeepNotMounted: a kept volume that the new system did not
// start: the install succeeded, and its message names the place and what is
// there and unchanged.
func TestInstallKeepNotMounted(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	req := d.install(decision)
	d.run(v1alpha1.StepLookAfter)
	after := d.srv.Disks()
	pg := thingNamed(after, "data/pg")
	pg.At = nil
	for i := range after.Systems {
		after.Systems[i].Mounts = nil
	}
	if err := d.srv.SetDisks(after); err != nil {
		t.Fatal(err)
	}
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "Installed, but /var/lib/postgresql is not mounted: data/pg is there and unchanged") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	kept := d.s.hostDisks(t, d.key)
	if a := kept.Status.Afterwards; a == nil || a.Result != v1alpha1.AfterwardsFailed || len(a.Missing) != 1 {
		t.Errorf("afterwards %+v", a)
	}
	d.expectInstalled(h, req)
	d.expectDataKept(before)
}

// TestInstallKeepOldRoot: with the old system's files kept, the old root is
// not formatted: they stay in a folder of it.
func TestInstallKeepOldRoot(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, &umpdisks.KeepWish{KeepRoot: true})
	before := d.srv.Disks()
	req := d.install(decision)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	d.expectInstalled(h, req)
	d.expectDataKept(before)
	if in := v1alpha1.LatestInstall(h); in.Kept != 3 {
		t.Errorf("install %+v", in)
	}
}

// keepHalfWritten is a keepHost after an install whose installer failed
// once it had begun to write: the old root is gone, the server waits in
// ump's rescue system, and the decision is that install's. Its installer
// succeeds from then on.
func (s *testSuite) keepHalfWritten(t *testing.T, setup rescueSetup) (*rescueHost, *v1alpha1.DiskDecision, *umpdisks.Survey) {
	t.Helper()
	machine := setup.machine
	setup.machine = func(o *installtest.Options) {
		o.Install = installtest.Fail
		if machine != nil {
			machine(o)
		}
	}
	d, decision := s.keepHost(t, setup, nil)
	before := d.srv.Disks()
	req := d.install(decision)
	h := d.run("")
	op := h.Status.LastOperation
	const want = `Writing had begun: install.sh: the image does not unpack. The old root is gone. "system" (1 volume) and "data" (2 volumes) were not touched; cleanup: done; ` + staysNote
	if op.ID != req.ID || op.State != v1alpha1.OperationFailed || op.Message != want {
		t.Errorf("the first install ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.System(); got != installtest.SystemImage || op.Cleanup == nil || slices.Contains(op.Cleanup.Steps, v1alpha1.StepBootBack) {
		t.Fatalf("the server runs %s, cleanup %+v", got, op.Cleanup)
	}
	d.expectDataKept(before)
	if !v1alpha1.HalfWritten(h) {
		t.Errorf("the host does not count as half-written: hold %+v, installs %+v", h.Spec.Hold, h.Status.Installs)
	}
	if w := d.s.hostDisks(t, d.key).Status.Written; w == nil || w.OperationID != req.ID || len(w.Places) == 0 || w.Run == "" {
		t.Errorf("written %+v", w)
	}
	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
	return d, decision, before
}

// TestInstallKeepAgain: an install again after one that failed while it
// wrote goes on in the rescue system that one left, with no restart: what
// the installer saved of the old system may lie there alone.
func TestInstallKeepAgain(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: typ})
			effects := d.srv.Effects()
			req := d.install(decision)
			h := d.run("")
			op := h.Status.LastOperation
			if op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectEffects(append(effects, "install", "reboot")...)
			d.expectInstalled(h, req)
			d.expectDataKept(before)
			if in := v1alpha1.LatestInstall(h); in.Kept != 3 || len(h.Status.Installs) != 2 {
				t.Errorf("installs %+v", h.Status.Installs)
			}
			if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision != nil || kept.Status.Written != nil {
				t.Errorf("after the install: decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
			d.expectNoSecrets()
		})
	}
}

// TestInstallKeepAgainRestarted: somebody restarted the server after an
// install that failed while it wrote, so that ump's rescue system is gone.
// Nobody can say what runs there, so an install again does not reset it,
// and says to switch it off; from then on one takes the way through the
// provider's rescue system. It goes on where the installer finds what it
// saved on the old root; where it does not, the install ends with nothing
// more written, names what is untouched, and says what a person can do
// instead of another try.
func TestInstallKeepAgainRestarted(t *testing.T) {
	s := needSuite(t)
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved on the old root", true: "lost"}[lost], func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: robotType})
			written := d.s.hostDisks(t, d.key).Status.Written
			if lost {
				d.srv.Configure(func(o *installtest.Options) {
					o.Plan = func(plan map[string]any) { plan["root"].(map[string]any)["known"] = false }
				})
			}
			d.srv.Reset()
			first := d.install(decision)
			h := d.run("")
			op := h.Status.LastOperation
			if op.ID != first.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "switch it off yourself") || !strings.Contains(op.Message, newSystemNote) {
				t.Errorf("before it is off: ended %s: %s", op.State, op.Message)
			}
			d.expectHalfKept(h, v1alpha1.OperationRequest{ID: written.OperationID}, written)
			d.srv.PowerOff()
			installs := d.srv.Count("install")
			req := d.install(decision)
			h = d.run("")
			op = h.Status.LastOperation
			d.expectDataKept(before)
			if d.srv.Count("shutdown") != 1 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			if !lost {
				if op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				d.expectInstalled(h, req)
				return
			}
			const want = `Nothing was written. node-1 stays in ump's rescue system. The installer finds no old system on system/root any more: ` +
				`what it saved of it went with the rescue system it was in. "system" (1 volume) and "data" (2 volumes) were not touched. ` +
				`No install with this decision gets further: use ump's command line (--keep-data --root), or decide disk by disk and leave them as they are, ` +
				`which erases "system" (1 volume): it is on the old system's disk`
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, want) ||
				!strings.Contains(op.Message, "decide about its disks again, disk by disk, or release") || strings.Contains(op.Message, "install again") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if d.srv.Count("install") != installs || op.Cleanup == nil || slices.Contains(op.Cleanup.Steps, v1alpha1.StepBootBack) {
				t.Errorf("the server saw %q, cleanup %+v", d.srv.Effects(), op.Cleanup)
			}
			d.expectHalfKept(h, v1alpha1.OperationRequest{ID: written.OperationID}, written)
		})
	}
}

// TestInstallKeepDisksOfOwn: after an install that keeps the data and
// failed while it wrote, with the old system lost, a person decides disk by
// disk and leaves the group's disks alone: that install goes through.
func TestInstallKeepDisksOfOwn(t *testing.T) {
	s := needSuite(t)
	d, _, before := s.keepHalfWritten(t, rescueSetup{typ: robotType})
	survey := d.keepSurvey()
	w := umpdisks.Wish{Way: umpdisks.WayDisks}
	for _, disk := range survey.Disks {
		use := umpdisks.UseLeave
		if disk.Name == "nvme0n1" {
			use = umpdisks.UseSystem
		}
		w.Disks = append(w.Disks, umpdisks.DiskWish{Key: disk.Key, Use: use})
	}
	req := d.install(d.decideInstall(w))
	h := d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	d.expectInstalled(h, req)
	left := []string{"sda", "sdb", "data/pg", "data/backup"}
	if got := sameThings(before, d.srv.Disks(), left); !slices.Equal(got, left) {
		t.Errorf("unchanged are only %q of %q", got, left)
	}
}

// keepSteps are the steps in which an install that keeps the data does
// something else than another one; TestInstallRestarts stops meshi in the
// others.
var keepSteps = []string{v1alpha1.StepLook, v1alpha1.StepEnterProviderRescue, v1alpha1.StepCheckDisks, v1alpha1.StepTakeDecision, v1alpha1.StepRunInstaller}

// downOnceSeen has the server's system shut down for as long as meshi has not
// seen it do so: by a connection that it refuses. A meshi that stopped as the
// shutdown went out comes back in time for that, however long it takes; for
// one that does not, see TestInstallKeepRestartedLate.
func (d *rescueHost) downOnceSeen() {
	d.t.Helper()
	d.srv.Configure(func(o *installtest.Options) { o.ShutdownTime = -1 })
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := way(ctx, network, addr)
			if errors.Is(err, syscall.ECONNREFUSED) && ctx.Err() == nil && d.srv.System() == installtest.SystemStopping {
				d.srv.Configure(func(o *installtest.Options) { o.ShutdownTime = 0 })
			}
			return c, err
		}
	})
}

// TestInstallKeepRestarts stops meshi after every write of the steps that
// differ where the data is kept, after every write of the host's
// MeshiHostDisks, and as the shutdown and the installer go out; a new host
// controller goes on each time. Wherever it stopped, no kept volume is
// formatted, and the provider is asked for no restart while a system runs
// that has not shut down. A server that goes down is installed, but where a
// request to its provider was recorded and may not have gone out; one that
// hangs in its shutdown is left as it is; and so is one whose installer
// failed before, and which is installed again.
func TestInstallKeepRestarts(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// start is a server whose install was asked for.
		start func(t *testing.T) (*rescueHost, *umpdisks.Survey)
		// steps are those in whose writes meshi stops, effects the side
		// effects at which it does.
		steps, effects []string
		// disks says that it stops after each write of the MeshiHostDisks.
		disks bool
		end   func(t *testing.T, d *rescueHost, h *v1alpha1.MeshiHost)
	}{
		{
			name: "a server that shuts down", steps: keepSteps, effects: []string{"shutdown 1", "install 1"}, disks: true,
			start: func(t *testing.T) (*rescueHost, *umpdisks.Survey) {
				d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
				d.downOnceSeen()
				d.install(decision)
				return d, d.srv.Disks()
			},
			end: func(t *testing.T, d *rescueHost, h *v1alpha1.MeshiHost) {
				op := h.Status.LastOperation
				if n := d.srv.Count("shutdown"); d.srv.Count("arm") > 2 || n > 2 || d.srv.Count("install") > 1 || d.usedBy > 1 {
					t.Errorf("the server saw %q; %d writes marked the decision", d.srv.Effects(), d.usedBy)
				}
				if op.State == v1alpha1.OperationSucceeded {
					d.expectServer(installtest.SystemInstalled)
					return
				}
				// an arm, a reset or an installer that was recorded may have
				// gone out: meshi does not send it again
				if !strings.Contains(op.Message, "look at the server") {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
			},
		},
		{
			name: "a server that hangs", steps: []string{v1alpha1.StepEnterProviderRescue}, effects: []string{"shutdown 1"},
			start: func(t *testing.T) (*rescueHost, *umpdisks.Survey) {
				d, decision := s.keepHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.ShutdownTime = -1 }}, nil)
				d.install(decision)
				return d, d.srv.Disks()
			},
			end: func(t *testing.T, d *rescueHost, h *v1alpha1.MeshiHost) {
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || d.srv.Count("reset") > 0 || d.srv.Count("install") > 0 || d.srv.Armed() {
					t.Errorf("ended %s at %s, the server saw %q, armed %v: %s", op.State, op.Step, d.srv.Effects(), d.srv.Armed(), op.Message)
				}
				d.expectNotHeld(h)
			},
		},
		{
			name: "after an installer that failed", steps: keepSteps, effects: []string{"install 2"},
			start: func(t *testing.T) (*rescueHost, *umpdisks.Survey) {
				d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: robotType})
				d.install(decision)
				return d, before
			},
			end: func(t *testing.T, d *rescueHost, h *v1alpha1.MeshiHost) {
				op := h.Status.LastOperation
				if d.srv.Count("reset") != 1 || d.srv.Count("install") > 2 {
					t.Errorf("the server saw %q", d.srv.Effects())
				}
				if op.State != v1alpha1.OperationSucceeded {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check := func(t *testing.T, d *rescueHost, before *umpdisks.Survey) {
				t.Helper()
				h := d.run("")
				if p := d.srv.Problems(); len(p) > 0 {
					t.Errorf("side effects without their record before them: %q", p)
				}
				d.expectDataKept(before)
				tc.end(t, d, h)
			}
			d, before := tc.start(t)
			first, disks := d.writes+1, d.diskWrites+1
			check(t, d, before)
			stops := 0
			for n := first; n <= d.writes; n++ {
				if !slices.Contains(tc.steps, d.writeSteps[n-1]) {
					continue
				}
				stops++
				t.Run(fmt.Sprintf("after write %d, %s", n, d.writeSteps[n-1]), func(t *testing.T) {
					t.Parallel()
					d, before := tc.start(t)
					d.stopWrite = n
					check(t, d, before)
				})
			}
			if stops < 4 {
				t.Errorf("only %d writes to stop at: %q", stops, d.writeSteps)
			}
			for n := disks; tc.disks && n <= d.diskWrites; n++ {
				t.Run(fmt.Sprintf("after disk write %d", n), func(t *testing.T) {
					t.Parallel()
					d, before := tc.start(t)
					d.stopDiskWrite = n
					check(t, d, before)
					if !d.stopped {
						t.Error("meshi did not stop")
					}
				})
			}
			for _, stop := range tc.effects {
				t.Run("at "+stop, func(t *testing.T) {
					t.Parallel()
					d, before := tc.start(t)
					d.stopEffect = stop
					check(t, d, before)
					if !d.stopped {
						t.Error("meshi did not stop")
					}
				})
			}
		})
	}
}

// TestInstallKeepCancelled: a person cancels the install as the shutdown
// goes out. A server that went down starts its old system again, with a
// reset, or switched on where it is off; one that hangs in the shutdown is
// left, and the message says that it may still go down. meshi may stop at
// every write and every side effect of that cleanup: the end is the same,
// but where the reset was recorded and did not go out. meshi does not send
// it again, for it may have, and the system may run: the message says to
// look at the server.
func TestInstallKeepCancelled(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		typ  v1alpha1.ProviderType
		// hangs says that the system does not go down, off that somebody
		// switches the server off once it is down.
		hangs, off bool
		want       []string
		system     string
	}{
		{name: "goes down", typ: robotType, want: []string{"arm", "shutdown", "disarm", "reset"}, system: installtest.SystemRunning},
		{name: "goes down, Hetzner Cloud", typ: cloudType, want: []string{"arm", "shutdown", "disarm", "reset"}, system: installtest.SystemRunning},
		{name: "switched off", typ: robotType, off: true, want: []string{"arm", "shutdown", "power-off", "disarm", "power-on"}, system: installtest.SystemRunning},
		{name: "hangs", typ: robotType, hangs: true, want: []string{"arm", "shutdown", "disarm"}, system: installtest.SystemStopping},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := func(t *testing.T) (*rescueHost, *umpdisks.Survey) {
				d, decision := s.keepHost(t, rescueSetup{typ: tc.typ, machine: func(o *installtest.Options) {
					if tc.hangs {
						o.ShutdownTime = -1
					}
				}}, nil)
				d.install(decision)
				d.stopEffect = "shutdown 1"
				d.atEffect = func() {
					d.atEffect = nil
					if tc.off {
						d.srv.PowerOff()
					}
					d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
				}
				before := d.srv.Disks()
				d.until("the shutdown", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("shutdown") > 0 })
				d.stopped, d.stopEffect = false, ""
				return d, before
			}
			check := func(t *testing.T, d *rescueHost, before *umpdisks.Survey) {
				t.Helper()
				h := d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, wayBack) {
					t.Errorf("ended %s at %s, cleanup %+v: %s", op.State, op.Step, op.Cleanup, op.Message)
				}
				if got := strings.Contains(op.Message, shutsDownLater); got != tc.hangs {
					t.Errorf("the message: %s", op.Message)
				}
				at := d.stoppedAt
				unsent := at != nil && at.Back != nil && at.Back.SentAt != nil && !at.Back.Accepted
				if want := tc.want[:len(tc.want)-1]; unsent && tc.want[len(want)] == "reset" && d.srv.Count("reset") == 0 {
					if !strings.Contains(op.Message, "the server may be shut down: look at it at its provider, and reset it there if nothing runs") {
						t.Errorf("the message: %s", op.Message)
					}
					d.expectServer(installtest.SystemHalted)
					d.expectEffects(want...)
				} else {
					d.expectServer(tc.system)
					d.expectEffects(tc.want...)
				}
				d.expectDataKept(before)
				d.expectNotHeld(h)
				if kept := d.s.hostDisks(t, d.key); kept.Spec.Decision == nil || kept.Spec.Decision.UsedBy != "" || kept.Status.Written != nil {
					t.Errorf("the decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
				}
			}
			d, before := start(t)
			first, effects := d.writes+1, len(d.srv.Effects())
			check(t, d, before)
			for n := first; n <= d.writes; n++ {
				t.Run(fmt.Sprintf("after write %d", n), func(t *testing.T) {
					t.Parallel()
					d, before := start(t)
					d.stopWrite = n
					check(t, d, before)
				})
			}
			for _, e := range tc.want[min(effects, len(tc.want)):] {
				t.Run("at "+e, func(t *testing.T) {
					t.Parallel()
					d, before := start(t)
					d.stopEffect = e + " 1"
					check(t, d, before)
				})
			}
		})
	}
}
