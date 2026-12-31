// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// rescueAccount is the seeded account of servers that restart when their
// ISP's API is told so, and that start the rescue system where that is
// armed: an acquisition through the rescue system goes through there, and
// can leave a server in it ("A server that waits in the rescue system" in
// docs/hosts.md). The account's acquisition is off, so its hosts are Available
// at once.
const rescueAccount = "rescue-demo"

// The servers of rescueAccount.
const (
	rescueSpare    = 2345721
	rescueStubborn = 2345722
)

// rescueSyncInterval is the sync interval of rescueAccount, longer than that
// of the others: meshi counts an account's syncs as requests to its Robot, and
// with one a minute it would allow itself one move into the rescue system an
// hour, so whoever tries a second one would wait.
const rescueSyncInterval = time.Hour

// rescueServers are the servers of rescueAccount, each with an old system on
// its disks, which lets the account's key in: one shuts down when it is asked
// to, the other takes no notice.
func rescueServers() []existingServer {
	return []existingServer{
		{number: rescueSpare, name: "rack-spare-01", product: "AX41-NVMe", dc: "NBG1-DC3", ipv4: "192.0.2.61", ipv6Net: "2001:db8:10:f::",
			user: "root", port: 22, accountKey: true,
			facts: inspecttest.AcquireAMDRyzenNVMe, disks: inspecttest.DisksOldSystem},
		{number: rescueStubborn, name: "rack-spare-02", product: "AX41-NVMe", dc: "NBG1-DC3", ipv4: "192.0.2.62", ipv6Net: "2001:db8:10:10::",
			user: "root", port: 22, accountKey: true, ignoresButton: true,
			facts: inspecttest.AcquireAMDRyzenNVMe, disks: inspecttest.DisksOldSystem},
	}
}

// answered is the acquisition of every seeded account but rescueAccount:
// somebody said there that Available stays as it is, so the UI asks what it is
// to mean in rescueAccount alone, where both answers can be tried.
func answered(enabled bool) *v1alpha1.AcquisitionSpec {
	return &v1alpha1.AcquisitionSpec{Enabled: enabled, Rescue: &v1alpha1.RescueSpec{Required: new(false)}}
}

// stayCommand is what internal/controller runs in the rescue system that a
// server is to stay in, to turn its password logins off.
const stayCommand = "sh -s -- stay"

// accountKey is the public half of the key that seedKey made for an account.
func accountKey(ctx context.Context, c client.Client, name string) (ssh.PublicKey, error) {
	acct := &v1alpha1.MeshiAccount{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, acct); err != nil {
		return nil, fmt.Errorf("reading account %s/%s: %w", namespace, name, err)
	}
	signer, _, err := sshkey.Load(ctx, c, acct)
	if err != nil {
		return nil, fmt.Errorf("the key of account %s: %w", name, err)
	}
	return signer.PublicKey(), nil
}

// startRescue starts what plays the rescueServers, and has their fake Robot
// restart them. The rescue system lets in the keys that it was armed with, as
// the ISP's does. With Talos on it, each becomes a control plane of the same
// made-up cluster, whose machine configuration goes into the directory dir.
func (s *sshServers) startRescue(robot *fakehetzner.Robot, accountKey ssh.PublicKey, dir string) error {
	talos, err := installtest.NewTalos("controlplane")
	if err != nil {
		return fmt.Errorf("the cluster of %s: %w", rescueAccount, err)
	}
	file, err := talos.MachineConfig()
	if err != nil {
		return fmt.Errorf("the machine configuration for %s: %w", rescueAccount, err)
	}
	s.talosFile = filepath.Join(dir, "talos-controlplane.yaml")
	if err := os.WriteFile(s.talosFile, file, 0o600); err != nil {
		return fmt.Errorf("writing the machine configuration for %s: %w", rescueAccount, err)
	}
	for _, srv := range rescueServers() {
		addr, err := netip.ParseAddr(srv.ipv4)
		if err != nil {
			return fmt.Errorf("the address of %s: %w", srv.name, err)
		}
		survey, err := surveyOf(srv)
		if err != nil {
			return fmt.Errorf("the disks of %s: %w", srv.name, err)
		}
		m, err := installtest.Start(installtest.Options{Address: srv.ipv4, ImageVersion: controller.DefaultRescueVersion, Exec: answers(srv.facts), Talos: talos})
		if err != nil {
			return fmt.Errorf("starting what plays %s: %w", srv.name, err)
		}
		s.add(addr, m)
		if err := m.SetDisks(survey); err != nil {
			return fmt.Errorf("the disks of %s: %w", srv.name, err)
		}
		if srv.accountKey {
			m.Allow(installtest.SystemRunning, srv.user, accountKey)
		}
		if err := robot.SetMachine(srv.number, m); err != nil {
			return fmt.Errorf("having the fake Robot restart %s: %w", srv.name, err)
		}
		if err := robot.IgnoreButton(srv.number, srv.ignoresButton); err != nil {
			return fmt.Errorf("the power button of %s: %w", srv.name, err)
		}
	}
	return nil
}

// surveyOf is what a look finds on a server's disks. Its two recordings come
// from different machines, so the look takes over which one the facts name: a
// decision without a look, the only one there is while Talos runs, holds for
// the machine that an inspection saw.
func surveyOf(srv existingServer) (*disks.Survey, error) {
	survey, err := inspecttest.SurveyOf(srv.disks)
	if err != nil {
		return nil, err
	}
	hw, err := inspect.Parse(srv.facts)
	if err != nil {
		return nil, err
	}
	survey.Machine = hostdisks.MachineOf(&v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Hardware: hw}})
	return survey, nil
}

// answers has a machine answer meshi's own scripts: those that read the
// hardware with facts. What is on its disks it knows itself, also after an
// install.
func answers(facts string) func(*installtest.Command) (int, bool) {
	return func(c *installtest.Command) (int, bool) {
		switch c.Line {
		case inspect.LookCommand:
			c.Line = disks.Command
			return 0, false
		case inspect.DiskUseCommand, inspect.HoldDisksCommand, inspect.ReleaseDisksCommand:
			// nobody logs in there, and nothing writes to them
			_, _ = io.Copy(io.Discard, c.Stdin)
			_, _ = io.WriteString(c.Stdout, inspecttest.DiskUseAnswer())
			return 0, true
		case inspect.Command, inspect.AcquireCommand:
			_, _ = io.Copy(io.Discard, c.Stdin)
			_, _ = io.WriteString(c.Stdout, facts)
			return 0, true
		case inspect.AgeCommand:
			// the systems of these servers were there before, and nobody asks them
			_, _ = io.Copy(io.Discard, c.Stdin)
			return 0, true
		case stayCommand:
			// it takes keys only anyway
			_, _ = io.Copy(io.Discard, c.Stdin)
			return 0, true
		}
		return 0, false
	}
}

// printRescue says in the banner what the rescueServers are there for, and how
// to restart one at its fake ISP, which is at url; talosFile is the machine
// configuration that Talos takes there.
func printRescue(w io.Writer, url, talosFile string) {
	for _, srv := range rescueServers() {
		if srv.ignoresButton {
			fmt.Fprintf(w, `
The server %s of %s does the same, but does not shut down when it is
asked to: Acquire through rescue… resets it after 5 minutes if you allow that,
and ends after 15 if you do not.
`, srv.name, rescueAccount)
			continue
		}
		fmt.Fprintf(w, `
The server %s of %s restarts when meshi tells its ISP to, and starts
the rescue system where that is armed: Acquire through rescue… goes through on
its host's page, and leaves the server there if you ask for that. Install OS…
goes through too, and starts from there while the server waits. Talos needs a
machine configuration for it: one of a made-up cluster, for a control plane, is
the file

  %s

The UI asks what Available is to mean in %s: have its servers wait in the
rescue system, and the host is Pending until you make the server ready for an
install. Nobody asked for it in meshi when somebody restarts it at its ISP:

  curl -u %s:%s -d type=hw %s/reset/%d

Where Available means that here, meshi moves a server back that waited: Check
again on its host's page has it see the restart sooner.
`, srv.name, rescueAccount, talosFile, rescueAccount, RobotLogin, RobotPassword, url, srv.number)
	}
}
