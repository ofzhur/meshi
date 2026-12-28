// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// terminalAccount is the account that --terminals adds: servers for each thing
// that the page of a terminal has to say ("Terminals on hosts" in
// docs/install.md). Their shells are made up (fakeShell).
const terminalAccount = "terminal-demo"

// The servers of terminalAccount.
const (
	terminalWeb = 2345731
	// terminalTalos has a system without SSH, and nobody told meshi so.
	terminalTalos = 2345732
	// terminalNode is claimed: what is on it is a cluster's.
	terminalNode = 2345733
	// terminalStrict takes the account's key as one with "restrict" in
	// authorized_keys: for commands, and for no terminal.
	terminalStrict = 2345734
	// terminalFirst is the first of the servers of the Playwright projects: a
	// login is confirmed once, and what a project does to its server is not to
	// be there for the next.
	terminalFirst = 2345741
)

// terminalServers are the servers of terminalAccount. All but the one without
// SSH have the account's key.
func terminalServers() []existingServer {
	servers := []existingServer{
		{number: terminalWeb, name: "shell-web-01", ipv4: "192.0.2.71", ipv6Net: "2001:db8:10:11::", accountKey: true},
		{number: terminalTalos, name: "shell-talos-01", ipv4: "192.0.2.72", ipv6Net: "2001:db8:10:12::"},
		{number: terminalNode, name: "shell-node-01", ipv4: "192.0.2.73", ipv6Net: "2001:db8:10:13::", accountKey: true},
		{number: terminalStrict, name: "shell-strict-01", ipv4: "192.0.2.74", ipv6Net: "2001:db8:10:14::", accountKey: true},
	}
	for i, p := range browserProjects {
		servers = append(servers, existingServer{
			number: terminalFirst + i, name: "shell-" + p, ipv4: fmt.Sprintf("192.0.2.%d", 81+i),
			ipv6Net: fmt.Sprintf("2001:db8:10:2%d::", i), accountKey: true,
		})
	}
	for i := range servers {
		s := &servers[i]
		s.product, s.dc, s.user, s.port = "AX41-NVMe", "FSN1-DC14", "root", 22
		s.facts, s.disks = inspecttest.AcquireAMDRyzenNVMe, inspecttest.DisksOldSystem
	}
	return servers
}

// seedTerminals creates terminalAccount, pointing at its fake Robot, with a key
// as meshi makes one.
func seedTerminals(ctx context.Context, c client.Client, robotURL string) error {
	credentials := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: terminalAccount + "-credentials"},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{"login": RobotLogin, "password": RobotPassword, "url": robotURL},
	}
	if err := c.Create(ctx, credentials); err != nil {
		return fmt.Errorf("creating secret %s/%s: %w", namespace, credentials.Name, err)
	}
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: terminalAccount},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerRobot, SyncInterval: &metav1.Duration{Duration: rescueSyncInterval},
			CredentialsRef: v1alpha1.SecretReference{Name: credentials.Name},
			Description:    "Servers with a shell to try (dev server)",
			HostLabels:     map[string]string{"pool": "terminals"},
			Acquisition:    answered(false),
		},
	}
	if err := seedKey(ctx, c, acct); err != nil {
		return err
	}
	if err := c.Create(ctx, acct); err != nil {
		return fmt.Errorf("creating account %s/%s: %w", namespace, terminalAccount, err)
	}
	return nil
}

// startTerminals starts the SSH servers of the terminalServers, and gives these
// and all others that take logins a shell.
func (s *sshServers) startTerminals(accountKey ssh.PublicKey) error {
	for _, srv := range terminalServers() {
		if !srv.accountKey {
			// It is there, and its port 22 is closed.
			addr, err := netip.ParseAddr(srv.ipv4)
			if err != nil {
				return fmt.Errorf("the address of %s: %w", srv.name, err)
			}
			s.known[addr] = true
			continue
		}
		sshd, err := s.start(srv, srv.port, srv.facts)
		if err != nil {
			return err
		}
		sshd.SetUser(srv.user)
		sshd.SetDisks(srv.disks)
		sshd.Authorize(accountKey)
		sshd.SetShell(&inspecttest.Shell{Run: fakeShell(srv.name, sshd.RotateHostKey), Restricted: srv.number == terminalStrict})
	}
	for _, srv := range append(existingServers(), takeoverServers()...) {
		sshd := s.server(srv, srv.port)
		sshd.SetShell(&inspecttest.Shell{Run: fakeShell(srv.name, sshd.RotateHostKey)})
	}
	return nil
}

// recordTerminals waits for the first sync to bring the hosts of the
// terminalServers in. It records the host key of each as an inspection does, so
// that the first terminal asks for it at once, and claims one as a cluster would.
func recordTerminals(ctx context.Context, c client.Client, s *sshServers, done <-chan error) error {
	for _, srv := range terminalServers() {
		name := v1alpha1.HostName(terminalAccount, fmt.Sprint(srv.number))
		h, err := syncedHost(ctx, c, name, done)
		if err != nil {
			return err
		}
		if srv.accountKey {
			was := h.DeepCopy()
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: s.hostKey(srv, srv.port), LastInspected: new(metav1.NewTime(time.Now()))}
			if err := c.Status().Patch(ctx, h, client.MergeFrom(was)); err != nil {
				return fmt.Errorf("recording the host key of %s/%s: %w", namespace, name, err)
			}
		}
		if srv.number != terminalNode {
			continue
		}
		was := h.DeepCopy()
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: namespace, Name: "demo-worker-1"}
		if err := c.Patch(ctx, h, client.MergeFrom(was)); err != nil {
			return fmt.Errorf("claiming host %s/%s: %w", namespace, name, err)
		}
	}
	return nil
}

// printTerminals says in the banner what the terminalServers are there for.
func (s *sshServers) printTerminals(w io.Writer) {
	fmt.Fprintf(w, `
Terminals on hosts are on. Sign in as alice, and press Terminal on the page of
a host of %s:

`, terminalAccount)
	for _, srv := range terminalServers() {
		what := "is for the Playwright tests"
		switch srv.number {
		case terminalWeb:
			what = "has a shell: type help in it"
		case terminalTalos:
			what = "takes no SSH"
		case terminalNode:
			what = "is claimed by a cluster: its name has to be typed"
		case terminalStrict:
			what = "lets the account's key in, and gives it no terminal"
		}
		fmt.Fprintf(w, "  %-16s %s\n", srv.name, what)
		if srv.accountKey {
			fmt.Fprintf(w, "                   host key %s\n", s.hostKey(srv, srv.port))
		}
	}
	fmt.Fprintf(w, `
The servers of %s and %s that let meshi in have a shell too, once
meshi knows their host keys: inspect them first.
`, existingAccount, takeoverAccount)
}
