// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// This file tests servers as an ISP hands them over: in its rescue system,
// which has a host key until the next restart, and with a power that the ISP
// does not tell.

// What the message of a login ends with that a system in memory let in, or one
// that cannot tell.
const (
	keepsNoKey  = "; the server runs from memory, as a rescue system does: meshi keeps no host key of it"
	hasOldKey   = "; the server runs from memory, as a rescue system does: it has the host key that was recorded before"
	tillRestart = "; the server runs from memory, as a rescue system does: this host's login is good only until the server restarts"
	keptUnsure  = "; the server cannot tell whether it runs from memory, as a rescue system does: meshi recorded its host key"
)

// restartInto has the server answer as another system: with this output, and
// a host key of its own.
func restartInto(t *testing.T, sshd *inspecttest.Server, output string) {
	t.Helper()
	if err := sshd.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	sshd.SetOutput(output, 0)
}

// TestHandedOverInRescue: a server that its ISP hands over in the rescue
// system is acquired by itself and Available, and meshi keeps no host key of
// it. The key of the system that runs next is recorded, and from then on a
// rescue system is refused, as any other server is.
func TestHandedOverInRescue(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd := startSSH(t, inspecttest.AcquireCloudRescue)
	sshd.SetDisks(inspecttest.DisksEmptyRunning)
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	s.cloudAccountLater(t, ns, "cloud-main", []fakehetzner.CloudServer{
		{ID: 53000071, Name: "node-1", Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"},
	}, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port)}
	})
	s.waitSettled(t, ns, "cloud-main", 1)
	name := cloudHost(53000071)
	s.waitAddress(t, ns, name)
	s.syncUntilAcquiring(t, ns, "cloud-main")
	h := s.waitHost(t, ns, name, "acquired", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredAcquired {
			return fmt.Errorf("phase %s, condition %+v, last operation %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h), h.Status.LastOperation)
		}
		return nil
	})
	op, rec := h.Status.LastOperation, h.Status.Acquisition
	if op.RequestedBy != RequestedBy || !strings.HasPrefix(op.Message, "acquired: ") || !strings.HasSuffix(op.Message, keepsNoKey) {
		t.Errorf("last operation %+v", op)
	}
	if rec.Result != v1alpha1.AcquisitionAcquired || rec.Via != v1alpha1.AcquiredViaRunning || h.Status.Hardware == nil || h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH {
		t.Errorf("record %+v, hardware %+v", rec, h.Status.Hardware)
	}
	if in := h.Status.Inspection; in.HostKey != "" || in.LoginHostKey != "" || in.LastInspected == nil || in.LastError != "" {
		t.Errorf("inspection %+v", in)
	}

	restartInto(t, sshd, inspecttest.AcquireCloudDisk)
	h = s.waitOperation(t, ns, name, s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false))
	installed := sshd.HostKeyFingerprint()
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || strings.Contains(op.Message, "memory, as") || h.Status.Inspection.HostKey != installed {
		t.Errorf("last operation %+v, inspection %+v", op, h.Status.Inspection)
	}

	seen := len(sshd.Attempts())
	restartInto(t, sshd, inspecttest.AcquireCloudRescue)
	h = s.waitOperation(t, ns, name, s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false))
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonHostKeyMismatch); err != nil {
		t.Error(err)
	}
	if got := attempts(sshd, seen); got != "" || h.Status.Inspection.HostKey != installed {
		t.Errorf("a server with another host key saw %q, inspection %+v", got, h.Status.Inspection)
	}
}

// TestLoginInMemory: what an inspection and an acquisition record and say
// of a system that runs from memory, for each way to log in, and how the
// login to the system goes that runs after a restart, with another host key.
func TestLoginInMemory(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// account and status change what lookHost made; the account has a
		// key that the server takes.
		account func(*v1alpha1.MeshiAccount)
		status  func(d *lookHost, h *v1alpha1.MeshiHost)
		// login gives the host its own login.
		login func(d *lookHost)
		// recorded: the server's key was recorded before; note ends the
		// message.
		recorded bool
		note     string
		// attempts are what the server saw. next is the reason of the login
		// after the restart, "" where it goes through and records the key.
		attempts, next string
	}{
		{name: "the account's key", note: keepsNoKey, attempts: "publickey+"},
		{
			name: "the account's password to a new host key", note: keepsNoKey, attempts: "password+",
			account: func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection.SSHKeyRef, a.Spec.Inspection.PasswordToNewHostKey = nil, true
			},
		},
		{
			name: "a recorded key", recorded: true, note: hasOldKey, attempts: "publickey+", next: ReasonHostKeyMismatch,
			status: func(d *lookHost, h *v1alpha1.MeshiHost) {
				h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: d.sshd.HostKeyFingerprint()}
			},
		},
		{
			name: "a password of its own", note: tillRestart, attempts: "password+", next: ReasonHostKeyMismatch,
			account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil },
			login: func(d *lookHost) {
				d.s.giveLogin(d.t, d.key, v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, Port: int32(d.sshd.Port), HostKey: d.sshd.HostKeyFingerprint()}, ownPassword)
			},
		},
		{
			name: "a key of its own, for any host key", note: keepsNoKey, attempts: "publickey+",
			account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil },
			login: func(d *lookHost) {
				d.s.giveLogin(d.t, d.key, v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, Port: int32(d.sshd.Port)}, string(d.sshd.ClientKeyPEM))
			},
		},
	} {
		for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
			t.Run(tc.name+", "+action, func(t *testing.T) {
				t.Parallel()
				d := s.lookHost(t)
				d.sshd.SetOutput(inspecttest.AcquireCloudRescue, 0)
				d.sshd.SetDisks(inspecttest.DisksEmptyRunning)
				d.sshd.SetPassword(ownPassword)
				s.secret(t, d.key.Namespace, "disks-password", map[string]string{v1alpha1.SSHPassword: ownPassword})
				s.changeAccount(t, d.key.Namespace, "disks", func(a *v1alpha1.MeshiAccount) {
					a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "disks-password"}
					if tc.account != nil {
						tc.account(a)
					}
				})
				if tc.status != nil {
					d.setStatus(func(h *v1alpha1.MeshiHost) { tc.status(d, h) })
				}
				if tc.login != nil {
					tc.login(d)
				}
				recorded := ""
				if tc.recorded {
					recorded = d.sshd.HostKeyFingerprint()
				}

				h := d.askFor(action)
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.HasSuffix(op.Message, tc.note) {
					t.Errorf("%s: %s, want an end %q", op.State, op.Message, tc.note)
				}
				if got, in := attempts(d.sshd, 0), h.Status.Inspection; got != tc.attempts || in.HostKey != recorded || in.LoginHostKey != "" {
					t.Errorf("the server saw %q, inspection %+v, want the key %q", got, in, recorded)
				}
				if h.Status.Phase != v1alpha1.HostAvailable {
					t.Errorf("phase %s, disks %+v", h.Status.Phase, h.Status.Disks)
				}

				seen := len(d.sshd.Attempts())
				restartInto(t, d.sshd, inspecttest.AcquireCloudDisk)
				h = d.askFor(action)
				op, in := h.Status.LastOperation, h.Status.Inspection
				if tc.next == "" {
					want := d.sshd.HostKeyFingerprint()
					if op.State != v1alpha1.OperationSucceeded || strings.Contains(op.Message, "memory, as") || in.HostKey+in.LoginHostKey != want {
						t.Errorf("after the restart %s: %s, inspection %+v, want the key %q", op.State, op.Message, in, want)
					}
				} else {
					if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, tc.next); err != nil {
						t.Error(err)
					}
					if got := attempts(d.sshd, seen); got != "" || in.HostKey != recorded || in.LoginHostKey != "" {
						t.Errorf("after the restart the server saw %q, inspection %+v", got, in)
					}
					if tc.login != nil && !strings.Contains(op.Message, "set the login again") {
						t.Errorf("after the restart: %s", op.Message)
					}
				}
				d.expectNowhere(ownPassword)
			})
		}
	}
}

// TestLoginUnsure: a rescue system where somebody mounted a disk after meshi's
// first login cannot tell any more what it runs from. Its host key is recorded
// then, as that of any other system, and the message says so once: the system
// that runs next is refused. Where the host's own login names the key, none is
// new.
func TestLoginUnsure(t *testing.T) {
	s := needSuite(t)
	for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			d := s.lookHost(t)
			d.sshd.SetDisks(inspecttest.DisksEmptyRunning)
			rescue := d.sshd.HostKeyFingerprint()
			for _, step := range []struct{ output, note, key string }{
				{inspecttest.AcquireCloudRescue, keepsNoKey, ""},
				{inspecttest.AcquireCloudUnsure, keptUnsure, rescue},
				{inspecttest.AcquireCloudUnsure, "", rescue},
			} {
				d.sshd.SetOutput(step.output, 0)
				h := d.askFor(action)
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationSucceeded || !strings.HasSuffix(op.Message, step.note) || step.note == "" && strings.Contains(op.Message, "memory, as") {
					t.Errorf("%s: %s, want an end %q", op.State, op.Message, step.note)
				}
				if in := h.Status.Inspection; in.HostKey != step.key || in.LoginHostKey != "" {
					t.Errorf("inspection %+v, want the key %q", in, step.key)
				}
			}
			restartInto(t, d.sshd, inspecttest.AcquireCloudDisk)
			h := d.askFor(action)
			if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonHostKeyMismatch); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("a login with a host key", func(t *testing.T) {
		t.Parallel()
		d := s.lookHost(t)
		d.sshd.SetOutput(inspecttest.AcquireCloudUnsure, 0)
		d.sshd.SetPassword(ownPassword)
		s.giveLogin(t, d.key, v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, Port: int32(d.sshd.Port), HostKey: d.sshd.HostKeyFingerprint()}, ownPassword)
		h := d.askFor(v1alpha1.ActionInspect)
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || strings.Contains(op.Message, "memory, as") {
			t.Errorf("%s: %s", op.State, op.Message)
		}
	})
}

// TestRuledOutInMemory: a host that its checks rule out says of a system in
// memory what one says that passes them.
func TestRuledOutInMemory(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.sshd.SetOutput(inspecttest.AcquireCloudRescue, 0)
	d.sshd.SetDisks(inspecttest.DisksEmptyRunning)
	d.setStatus(func(h *v1alpha1.MeshiHost) {
		h.Status.Acquisition = &v1alpha1.HostAcquisition{Expected: names(4, 2)}
	})
	h := d.askFor(v1alpha1.ActionAcquire)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.HasPrefix(op.Message, "ruled out: the server has 1 disk") || !strings.HasSuffix(op.Message, ")"+keepsNoKey) {
		t.Errorf("last operation %+v", op)
	}
	if rec, in := h.Status.Acquisition, h.Status.Inspection; rec.Result != v1alpha1.AcquisitionRuledOut || in.HostKey != "" {
		t.Errorf("record %+v, inspection %+v", rec, in)
	}
}

// TestHandedOverWithoutPower: Robot does not tell the power of every server.
// meshi acquires one that was handed over by itself all the same, and leaves
// one alone that is still being made.
func TestHandedOverWithoutPower(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd := startSSH(t, inspecttest.AcquireCloudRescue)
	sshd.SetDisks(inspecttest.DisksEmptyRunning)
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	robot := fakehetzner.NewRobot("#ws+meshitest", "robot-password", nil, nil)
	s.secret(t, ns, "robot-main-credentials", map[string]string{"login": "#ws+meshitest", "password": "robot-password", "url": newServer(t, robot)})
	s.account(t, ns, "robot-main", robotType, "robot-main-credentials", func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port), Auto: true}
	})
	s.waitAccount(t, ns, "robot-main", "acquisition on", func(a *v1alpha1.MeshiAccount) error {
		if a.Status.Acquisition == nil || a.Status.Acquisition.EnabledSince == nil {
			return errors.New("no sync has gone through")
		}
		return nil
	})
	const ready, made = 2345801, 2345802
	robot.AddServer(fakehetzner.RobotServer{Number: ready, Product: "SB38", DC: "FSN1-DC14", IPv4: sshd.Host, NoReset: true})
	robot.AddServer(fakehetzner.RobotServer{Number: made, Product: "SB38", DC: "FSN1-DC14", IPv4: sshd.Host, NoReset: true, Status: "in process"})
	s.syncAndWait(t, ns, "robot-main")
	for _, id := range []int{ready, made} {
		s.waitAddress(t, ns, robotHost(id))
	}
	s.syncUntilAcquiring(t, ns, "robot-main")
	h := s.waitHost(t, ns, robotHost(ready), "acquired", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredAcquired {
			return fmt.Errorf("phase %s, condition %+v, last operation %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h), h.Status.LastOperation)
		}
		return nil
	})
	if h.Status.Power != v1alpha1.PowerUnknown || h.Status.Provider.Status != statusReady || h.Status.LastOperation.RequestedBy != RequestedBy {
		t.Errorf("power %s, status %q, last operation %+v", h.Status.Power, h.Status.Provider.Status, h.Status.LastOperation)
	}
	for range 2 {
		s.syncAndWait(t, ns, "robot-main")
	}
	h, err := s.getHost(ns, robotHost(made))
	if err != nil {
		t.Fatal(err)
	}
	if c := v1alpha1.AcquiredCondition(h); c == nil || c.Reason != v1alpha1.AcquiredWaiting || c.Message != "the power is unknown: ask for acquire" {
		t.Errorf("condition %+v of a server that is being made", c)
	}
	if got := attempts(sshd, 0); got != "publickey+" {
		t.Errorf("the servers saw %q, want one login", got)
	}
}

// TestUnknownPowerFails: a server that is off in truth fails its
// acquisition, and meshi tries it again after an hour, as any that failed.
func TestUnknownPowerFails(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	acct := &v1alpha1.MeshiAccount{
		Spec: v1alpha1.MeshiAccountSpec{
			Acquisition: &v1alpha1.AcquisitionSpec{Enabled: true},
			Inspection:  &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}},
		},
		Status: v1alpha1.MeshiAccountStatus{Acquisition: &v1alpha1.AccountAcquisitionStatus{EnabledSince: ptrTime(now)}},
	}
	h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{
		Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed}},
		Power:      v1alpha1.PowerUnknown, Provider: v1alpha1.ProviderInfo{Type: robotType, Status: statusReady},
		DetailsUpdated: ptrTime(now), Addresses: v1alpha1.HostAddresses{IPv4: "192.0.2.11"},
	}}
	opts := Options{}.withDefaults(nil)
	syncAcquired(h, acct, opts, now)
	if !acquisitionDue(h, acct, now) {
		t.Fatalf("not due: %+v", v1alpha1.AcquiredCondition(h))
	}
	endAcquisition(h, &v1alpha1.OperationStatus{Action: v1alpha1.ActionAcquire, State: v1alpha1.OperationFailed, Message: "no route to host", FinishedAt: ptrTime(now)}, nil, true, now)
	for after, want := range map[time.Duration]bool{0: false, 59 * time.Minute: false, time.Hour: true} {
		if due := acquisitionDue(h, acct, now.Add(after)); due != want {
			t.Errorf("due %v %s after it failed: %+v", due, after, v1alpha1.AcquiredCondition(h))
		}
	}
}
