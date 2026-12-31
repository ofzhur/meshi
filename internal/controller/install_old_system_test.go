// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// The tests of an install over a system that meshi installed itself, and of
// what the host says afterwards of the system that its server runs.

// TestInstallEntryOldSystem: the entry of an install that failed says that the
// server runs what it ran before, or has it on its disks as it was, where the
// record proves it, and in no other case.
func TestInstallEntryOldSystem(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	at := metav1.NewTime(now.Add(-time.Hour))
	rec := func(cp install.Checkpoint, change func(*installRecord)) string {
		out := &installRecord{rescueRecord: rescueRecord{ResetAt: &at, Rescue: &cp}}
		if change != nil {
			change(out)
		}
		return out.String()
	}
	// left is the record that leave-rescue leaves of an install that came to a
	// step.
	left := func(from install.Step, change func(*installRecord)) string {
		return rec(install.Checkpoint{Step: install.StepDone}, func(r *installRecord) {
			r.LeftFrom, r.LeftStarted = from, true
			change(r)
		})
	}
	begun := install.Checkpoint{Step: install.StepRunInstaller, Started: true}
	for _, tc := range []struct {
		name, checkpoint string
		state            v1alpha1.OperationState
		want             bool
	}{
		{"its installer had not begun", rec(install.Checkpoint{Step: install.StepRunInstaller}, nil), v1alpha1.OperationFailed, true},
		{"refused, and started again", left(install.StepRunInstaller, func(r *installRecord) { r.Unwritten = true }), v1alpha1.OperationFailed, true},
		{"refused on half-written disks", left(install.StepRunInstaller, func(r *installRecord) { r.Unwritten, r.Earlier = true, true }), v1alpha1.OperationFailed, true},
		{"refused, and nobody knows what runs", left(install.StepRunInstaller, func(r *installRecord) { r.Unwritten, r.Left = true, leftUnknown }), v1alpha1.OperationFailed, true},
		{"it wrote", rec(begun, nil), v1alpha1.OperationFailed, false},
		{"it wrote, and the server stays in the rescue system", left(install.StepRunInstaller, func(r *installRecord) { r.Left = leftRescue }), v1alpha1.OperationFailed, false},
		{"it goes on after an earlier one", rec(begun, func(r *installRecord) { r.Resumed, r.Began = true, true }), v1alpha1.OperationFailed, false},
		{"it may have written, and the old system runs", left(install.StepRunInstaller, func(r *installRecord) { r.Left = leftRuns }), v1alpha1.OperationFailed, true},
		{"it is done, and nobody saw the new system", rec(install.Checkpoint{Step: install.StepVerify}, nil), v1alpha1.OperationFailed, false},
		{"it is done, and a system runs", left(install.StepReboot, func(r *installRecord) { r.Left = leftRuns }), v1alpha1.OperationFailed, false},
		{"it is done, and the old system started", rec(install.Checkpoint{Step: install.StepVerify}, func(r *installRecord) { r.OldSystem = true }), v1alpha1.OperationFailed, true},
		{"its record was lost", left(install.StepRunInstaller, func(r *installRecord) { r.Unwritten, r.rescueRecord.Lost = true, &lostRecord{At: now} }), v1alpha1.OperationFailed, false},
		{"it has no record", "", v1alpha1.OperationFailed, false},
		{"nobody can read its record", "{", v1alpha1.OperationFailed, false},
		{"it went through", rec(install.Checkpoint{Step: install.StepRunInstaller}, nil), v1alpha1.OperationSucceeded, false},
	} {
		op := &v1alpha1.OperationStatus{ID: "op-2", Action: v1alpha1.ActionInstall, State: tc.state, Checkpoint: tc.checkpoint}
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{LastOperation: op, Installs: []v1alpha1.HostInstall{
			{OperationID: "op-1", State: v1alpha1.InstallSucceeded, Admin: "ump"},
			{OperationID: "op-2", State: v1alpha1.InstallRunning},
		}}}
		endInstall(h, op, now)
		if in := h.Status.Installs[1]; in.OldSystem != tc.want || in.State == v1alpha1.InstallRunning || h.Status.Installs[0].OldSystem {
			t.Errorf("%s: the installs are %+v, want the old system: %v", tc.name, h.Status.Installs, tc.want)
		}
		if got := v1alpha1.RunsInstalledSystem(h); got != tc.want {
			t.Errorf("%s: the server runs a system that meshi installed: %v", tc.name, got)
		}
	}
}

// TestAppendInstall: status.installs keeps MaxInstalls entries. The oldest go,
// but for the one whose system the server runs: also one of an install that may
// have half-written the disks, so that no older one counts again.
func TestAppendInstall(t *testing.T) {
	entry := func(id string, state v1alpha1.InstallState, old bool) v1alpha1.HostInstall {
		return v1alpha1.HostInstall{OperationID: id, State: state, OldSystem: old}
	}
	good, half := entry("good", v1alpha1.InstallSucceeded, false), entry("half", v1alpha1.InstallFailed, false)
	for _, tc := range []struct {
		name  string
		first []v1alpha1.HostInstall
		more  int // installs after them, that were refused
		want  string
	}{
		{"as many as there is room for", []v1alpha1.HostInstall{good}, 9, "good 0 1 2 3 4 5 6 7 8"},
		{"ten refused", []v1alpha1.HostInstall{good}, 10, "good 1 2 3 4 5 6 7 8 9"},
		{"25 refused", []v1alpha1.HostInstall{good}, 25, "good 16 17 18 19 20 21 22 23 24"},
		{"ten refused on half-written disks", []v1alpha1.HostInstall{good, half}, 10, "half 1 2 3 4 5 6 7 8 9"},
		{"nothing that meshi installed", nil, 12, "2 3 4 5 6 7 8 9 10 11"},
	} {
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Installs: tc.first}}
		for i := range tc.more {
			appendInstall(h, entry(fmt.Sprint(i), v1alpha1.InstallRunning, false))
			h.Status.Installs[len(h.Status.Installs)-1] = entry(fmt.Sprint(i), v1alpha1.InstallFailed, true)
		}
		var ids []string
		for _, in := range h.Status.Installs {
			ids = append(ids, in.OperationID)
		}
		if got := strings.Join(ids, " "); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	// any other install than a refused one has the oldest go
	h := &v1alpha1.MeshiHost{}
	for i := range 12 {
		appendInstall(h, entry(fmt.Sprint(i), v1alpha1.InstallSucceeded, false))
	}
	if n := len(h.Status.Installs); n != v1alpha1.MaxInstalls || h.Status.Installs[0].OperationID != "2" || h.Status.Installs[n-1].OperationID != "11" {
		t.Errorf("after 12 installs: %+v", h.Status.Installs)
	}
}

// expectLoginAs has meshi inspect the server, and checks that it logged in to
// the system of the install in, as its administrator on port 22, with the
// account's key alone and to the host key known.
func (d *rescueHost) expectLoginAs(logins *loginsAfter, in *v1alpha1.HostInstall, known string) {
	d.t.Helper()
	was, _ := logins.seen()
	d.action = v1alpha1.ActionInspect
	req := d.ask(v1alpha1.ActionInspect, nil)
	h := d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		d.t.Errorf("the inspection ended %s: %s", op.State, op.Message)
	}
	targets, _ := logins.seen()
	if targets = targets[len(was):]; len(targets) != 1 {
		d.t.Fatalf("%d logins", len(targets))
	}
	if got := targets[0]; in.Admin == "" || got.User != in.Admin || got.Port != 22 || got.Signer == nil || got.Password != "" || got.PasswordToNewHostKey || got.KnownHostKey != known {
		d.t.Errorf("the login: port %d, user %q, key %v, password %v, to a new host key %v, host key %s; want port 22, user %q, host key %s",
			got.Port, got.User, got.Signer != nil, got.Password != "", got.PasswordToNewHostKey, got.KnownHostKey, in.Admin, known)
	}
}

// TestInstallOverInstalled: meshi installed the server's system, and an install
// over it ends without another one there: the installer refuses, also as the
// tenth install in a row that was refused, or a person cancels right before it
// begins. The server starts its system again, the entry says so, and meshi logs
// in there as the first install's administrator. The account names another port,
// and has a password, which goes nowhere.
func TestInstallOverInstalled(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, tc := range []struct {
			name    string
			refused int  // the installs before that were refused as well
			cancels bool // in place of the refusal
		}{
			{name: "refused"},
			{name: "refused for the tenth time", refused: 9},
			{name: "cancelled before it wrote", cancels: true},
		} {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, logins, first := s.installedLogin(t, typ, nil)
				known := d.host().Status.Inspection.HostKey
				if tc.refused > 0 {
					d.setStatus(func(h *v1alpha1.MeshiHost) {
						for i := range tc.refused {
							h.Status.Installs = append(h.Status.Installs, v1alpha1.HostInstall{
								OperationID: fmt.Sprintf("refused-%d", i), Profile: installProfile, ProfileSource: v1alpha1.ProfilePublished,
								Hostname: "web-01", State: v1alpha1.InstallFailed, OldSystem: true,
							})
						}
					})
				}
				d.keepSurvey()
				decision := d.decideInstall(eraseWish)
				before := d.srv.Disks()
				if !tc.cancels {
					d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Refuse })
				}
				d.action = v1alpha1.ActionInstall
				req := d.install(decision)
				if tc.cancels {
					d.stopRecord = func(*rescueAcquisition) bool { return v1alpha1.InstallOf(d.host(), req.ID) != nil }
					d.untilStopped()
					d.withdraw()
				}
				h := d.run("")
				if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || strings.Contains(op.Message, "half-written") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectServer(installtest.SystemInstalled)
				if n := d.srv.Count("install"); n != 1 {
					t.Errorf("%d installers wrote", n)
				}
				d.expectSameDisks(before)
				in := v1alpha1.LatestInstall(h)
				if in.OperationID != req.ID || in.State != v1alpha1.InstallFailed || !in.OldSystem || in.FinishedAt == nil || len(h.Status.Installs) != min(tc.refused+2, v1alpha1.MaxInstalls) {
					t.Errorf("the installs are %+v", h.Status.Installs)
				}
				system := v1alpha1.SystemInstall(h)
				if system == nil || system.OperationID != first.ID || !v1alpha1.RunsInstalledSystem(h) {
					t.Fatalf("the server runs the system of %+v", system)
				}
				d.expectLoginAs(logins, system, known)
				d.expectNowhere(loginPassword)
				d.expectNoSecrets()
			})
		}
	}
}

// expectSameDisks checks that nothing on the server's disks changed.
func (d *rescueHost) expectSameDisks(before *umpdisks.Survey) {
	d.t.Helper()
	if diffs := hostdisks.Differences(installDecisionFor(d.t, before).Check(d.srv.Disks(), nil)); len(diffs) > 0 {
		d.t.Errorf("the disks changed: %q", diffs)
	}
}

// TestInstallOverInstalledWritten: an install over a system that meshi
// installed fails once it wrote. Nobody knows then what the server runs, also
// once a later install was refused on those disks: that one wrote nothing, and
// brings no older system back.
func TestInstallOverInstalledWritten(t *testing.T) {
	s := needSuite(t)
	d, _, first := s.installedLogin(t, robotType, nil)
	d.keepSurvey()
	decision := d.decideInstall(eraseWish)
	d.action = v1alpha1.ActionInstall
	for _, tc := range []struct {
		name    string
		outcome installtest.Outcome
		old     bool
	}{
		{"failed while it wrote", installtest.Fail, false},
		{"refused on half-written disks", installtest.Refuse, true},
	} {
		d.srv.Configure(func(o *installtest.Options) { o.Install = tc.outcome })
		req := d.install(decision)
		h := d.run("")
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, halfNote) {
			t.Fatalf("%s: ended %s: %s", tc.name, op.State, op.Message)
		}
		if in := v1alpha1.LatestInstall(h); in.OperationID != req.ID || in.OldSystem != tc.old {
			t.Errorf("%s: the installs are %+v", tc.name, h.Status.Installs)
		}
		if in := v1alpha1.SystemInstall(h); in.OperationID == first.ID || in.State != v1alpha1.InstallFailed || v1alpha1.RunsInstalledSystem(h) || !v1alpha1.HalfWritten(h) {
			t.Errorf("%s: the host says that its server runs the system of %+v", tc.name, in)
		}
		acct, err := d.s.getAccount(d.key.Namespace, "rescue")
		if err != nil {
			t.Fatal(err)
		}
		if user, port := v1alpha1.LoginUser(h, acct), v1alpha1.LoginPort(h, acct); user != "root" || port != 2222 {
			t.Errorf("%s: meshi logs in as %s on port %d", tc.name, user, port)
		}
	}
}

// installedEarlier has the host say that meshi installed the system that its
// server runs, named so, and with that administrator, who alone gets in there
// with the account's key; "" for none.
func (d *rescueHost) installedEarlier(system, admin string) *v1alpha1.HostInstall {
	d.t.Helper()
	key, at := d.runningKey(), metav1.NewTime(d.clock.Now().Add(-time.Hour))
	in := v1alpha1.HostInstall{
		OperationID: "op-0", Profile: installProfile, ProfileSource: v1alpha1.ProfilePublished, Hostname: "web-01", System: system, Admin: admin,
		StartedAt: &at, FinishedAt: &at, State: v1alpha1.InstallSucceeded,
	}
	d.setStatus(func(h *v1alpha1.MeshiHost) {
		h.Status.Installs, h.Status.Inspection.HostKey = []v1alpha1.HostInstall{in}, key
	})
	if admin != "" {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
		if err != nil {
			d.t.Fatal(err)
		}
		d.srv.Allow(installtest.SystemRunning, admin, pub)
	}
	return &in
}

// TestInstallOldSystemInstalled: the installer was done, and the server started
// the system that it ran before, which meshi had installed: the entry says so,
// and meshi logs in to that one as its administrator.
func TestInstallOldSystemInstalled(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType, refuses: true, machine: func(o *installtest.Options) { o.OldSystemStarts = true }})
	logins := d.watchLogins()
	in := d.installedEarlier("Debian GNU/Linux 13 (trixie)", "ump")
	d.keepSurvey()
	req := d.install(d.decideInstall(eraseWish))
	h := d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "started the old one") {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	d.expectServer(installtest.SystemRunning)
	if got := v1alpha1.LatestInstall(h); got.OperationID != req.ID || got.State != v1alpha1.InstallFailed || !got.OldSystem || !v1alpha1.RunsInstalledSystem(h) {
		t.Errorf("the installs are %+v", h.Status.Installs)
	}
	d.expectLoginAs(logins, in, d.runningKey())
}

// TestInstallRefusedOverTalos: an install over the Talos that meshi installed is
// refused before it writes. Nothing there takes SSH, before and after: an
// inspection offers the account's key to nobody.
func TestInstallRefusedOverTalos(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: cloudType, machine: func(o *installtest.Options) { o.Install = installtest.Refuse }})
	logins := d.watchLogins()
	d.installedEarlier("Talos (v1.13.0)", "")
	d.keepSurvey()
	req := d.install(d.decideInstall(eraseWish))
	h := d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "exit status 2") {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	d.expectServer(installtest.SystemRunning)
	if in := v1alpha1.LatestInstall(h); in.OperationID != req.ID || !in.OldSystem || !v1alpha1.RunsWithoutSSH(h) {
		t.Errorf("the installs are %+v", h.Status.Installs)
	}
	d.action = v1alpha1.ActionInspect
	d.ask(v1alpha1.ActionInspect, nil)
	h = d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "Talos has no SSH") {
		t.Errorf("the inspection ended %s: %s", op.State, op.Message)
	}
	if targets, _ := logins.seen(); len(targets) > 0 {
		t.Errorf("meshi logged in: %+v", targets)
	}
}
