// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
)

// bootable is a server of either fake, as the tests of its boots use it.
type bootable struct {
	name    string
	p       provider.Provider
	m       provider.Machine
	booted  func() string
	armed   func() bool
	machine func(*installtest.Machine) error
}

// bootables are a server of Robot and one of Hetzner Cloud, switched on.
func bootables(t *testing.T) []bootable {
	t.Helper()
	r := NewDefaultRobot("u", "p")
	c := NewDefaultCloud("tok")
	c.SetActionDuration(0)
	return []bootable{
		{
			name: "robot", p: robotProvider(t, r, "u", "p"),
			m:       provider.Machine{Provider: "hetzner-robot", Account: "robot-main", ID: strconv.Itoa(RobotWorker2), Name: "fsn-worker-02", IPv4: "192.0.2.12"},
			booted:  func() string { return r.Booted(RobotWorker2) },
			armed:   func() bool { return r.RescueActive(RobotWorker2) },
			machine: func(m *installtest.Machine) error { return r.SetMachine(RobotWorker2, m) },
		},
		{
			name: "cloud", p: cloudProvider(t, c, "tok"),
			m:       provider.Machine{Provider: "hetzner-cloud", Account: "cloud-main", ID: strconv.Itoa(CloudWebFSN), Name: "web-fsn-1", IPv4: "198.51.100.11"},
			booted:  func() string { return c.Booted(CloudWebFSN) },
			armed:   func() bool { s, _ := c.Server(CloudWebFSN); return s.RescueEnabled },
			machine: func(m *installtest.Machine) error { return c.SetMachine(CloudWebFSN, m) },
		},
	}
}

// expect checks what a server runs and whether its rescue system is
// armed. A server with a Machine boots for a moment.
func (b bootable) expect(t *testing.T, after, booted string, armed bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); b.booted() == Booting && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := b.booted(); got != booted || b.armed() != armed {
		t.Errorf("after %s: booted %s, armed %v; want %s, %v", after, got, b.armed(), booted, armed)
	}
}

// TestBoots: an armed rescue system is for one boot, however the server
// boots, with a Machine behind the server and without one.
func TestBoots(t *testing.T) {
	ctx := context.Background()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, withMachine := range []bool{false, true} {
		for _, b := range bootables(t) {
			name := b.name
			if withMachine {
				name += " with a machine"
			}
			t.Run(name, func(t *testing.T) {
				var m *installtest.Machine
				if withMachine {
					var err error
					m, err = installtest.Start(installtest.Options{Address: b.m.IPv4, BootTime: 10 * time.Millisecond})
					must(t, err)
					defer m.Close()
					must(t, b.machine(m))
				}
				rs, pw := b.p.(provider.Rescue), b.p.(provider.Power)
				arm := func() {
					t.Helper()
					_, err := rs.EnableRescue(ctx, b.m, provider.RescueOptions{Keys: []provider.PublicKey{testKey(t)}})
					must(t, err)
				}
				b.expect(t, "nothing", BootedDisks, false)
				arm()
				b.expect(t, "the arm", BootedDisks, true)
				must(t, pw.Reboot(ctx, b.m, provider.RebootHard))
				b.expect(t, "the reset", BootedRescue, false)
				must(t, pw.Reboot(ctx, b.m, provider.RebootHard))
				b.expect(t, "the next reset", BootedDisks, false)

				must(t, pw.PowerOff(ctx, b.m, true))
				b.expect(t, "the switch-off", BootedOff, false)
				if state, err := pw.PowerState(ctx, b.m); err != nil || state != provider.PowerOff {
					t.Errorf("the power is %s, %v", state, err)
				}
				arm()
				must(t, pw.PowerOn(ctx, b.m))
				b.expect(t, "switching it on", BootedRescue, false)

				arm()
				must(t, rs.DisableRescue(ctx, b.m))
				must(t, pw.Reboot(ctx, b.m, provider.RebootHard))
				b.expect(t, "a reset of a disarmed server", BootedDisks, false)

				if m != nil {
					want := []string{"arm", "reset", "reset", "power-off", "arm", "power-on", "arm", "disarm", "reset"}
					if got := m.Effects(); !slices.Equal(got, want) {
						t.Errorf("the machine saw %v, want %v", got, want)
					}
				}
			})
		}
	}
}

// entry is what ump's library needs to enter the rescue system of a
// server with a machine.
func entry(t *testing.T, b bootable, m *installtest.Machine) *install.RescueEntry {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &install.RescueEntry{
		Provider: b.p, Machine: b.m, Signers: []ssh.Signer{signer}, Dial: m.Dial,
		Waits: install.Waits{Rescue: 2 * time.Second, Down: time.Second, Poll: 10 * time.Millisecond},
	}
}

// TestHostKeyReports: ump checks the rescue system of a Machine against
// the host keys Robot reports, in both forms, and lets nobody else pass.
func TestHostKeyReports(t *testing.T) {
	for _, tc := range []struct {
		name   string
		report HostKeyReport
		enters bool
	}{
		{"MD5", HostKeyReport{}, true},
		{"SHA256", HostKeyReport{SHA256: true}, true},
		{"unreadable", HostKeyReport{Unreadable: true}, false},
		{"other keys, MD5", HostKeyReport{OtherKeys: true}, false},
		{"other keys, SHA256", HostKeyReport{OtherKeys: true, SHA256: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewDefaultRobot("u", "p")
			m, err := installtest.Start(installtest.Options{Address: "192.0.2.12", BootTime: 10 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			if err := r.SetMachine(RobotWorker2, m); err != nil {
				t.Fatal(err)
			}
			r.ReportHostKeys(tc.report)
			b := bootable{p: robotProvider(t, r, "u", "p"), m: provider.Machine{Provider: "hetzner-robot", Account: "robot-main", ID: strconv.Itoa(RobotWorker2), IPv4: "192.0.2.12"}}
			e := entry(t, b, m)
			if !tc.enters {
				e.Waits.Rescue = 100 * time.Millisecond
			}
			cp, err := install.StartRescue(e)
			if err != nil {
				t.Fatal(err)
			}
			err = install.EnterRescue(context.Background(), e, &cp)
			if tc.enters && err != nil || !tc.enters && !errors.Is(err, install.ErrWaited) {
				t.Errorf("entering: %v", err)
			}
			if got := r.Booted(RobotWorker2); got != BootedRescue {
				t.Errorf("the server runs %s", got)
			}
		})
	}
}

// TestCloudRescuePasswords: the password Hetzner Cloud gives out with a
// rescue system armed with keys, kept for the tests that look for it.
func TestCloudRescuePasswords(t *testing.T) {
	c := NewDefaultCloud("tok")
	c.SetActionDuration(0)
	p := cloudProvider(t, c, "tok").(provider.Rescue)
	key := testKey(t)
	info, err := p.EnableRescue(context.Background(), provider.Machine{ID: strconv.Itoa(CloudWebFSN)}, provider.RescueOptions{Keys: []provider.PublicKey{key}})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.RescuePasswords(); len(got) != 1 || got[0] == "" || got[0] != info.Password {
		t.Errorf("the passwords given out: %d, want the one of the answer", len(got))
	}
	if got := c.Keys(); len(got) != 1 || got[key.Fingerprint] != key.Name {
		t.Errorf("the project's keys: %v", got)
	}
}
