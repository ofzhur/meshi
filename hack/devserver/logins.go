// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// existingAccount is the seeded account of servers that ran before meshi
// came, each with a user and a password of its own, as an ISP hands them
// over. Its acquisition is on and it has no SSH settings, so its hosts wait
// until somebody gives meshi the login of each ("A server with a login of
// its own" in docs/hosts.md).
const existingAccount = "existing-demo"

// The servers of existingAccount.
const (
	existingWeb = 2345701
	existingGit = 2345702
)

// existingServer is a server of existingAccount, takeoverAccount or
// rescueAccount and its login. All others of the dev server's fake servers
// answer no SSH.
type existingServer struct {
	number  int
	name    string
	product string
	dc      string
	ipv4    string
	ipv6Net string

	user, password string
	port           int
	// gitPort is where the SSH of the server's Git service answers, which has
	// a host key of its own and lets nobody in as a system's user; 0: none.
	gitPort int
	// accountKey says that somebody put the account's key on the server.
	accountKey bool
	// ignoresButton says that its system does not shut down when the ISP
	// presses the server's power button.
	ignoresButton bool
	// facts and disks are the recordings the server answers an inspection
	// with.
	facts, disks string
}

// existingServers are the servers of existingAccount, with fixed passwords
// (the Playwright tests have them: a change here is a change there).
func existingServers() []existingServer {
	return []existingServer{
		{number: existingWeb, name: "old-web-01", product: "AX41-NVMe", dc: "FSN1-DC14", ipv4: "192.0.2.41", ipv6Net: "2001:db8:10:b::",
			user: "root", port: 22, password: "Juniper-harvest-2026",
			facts: inspecttest.AcquireAMDRyzenNVMe, disks: inspecttest.DisksOldSystem},
		// admin is not root there: meshi sees less.
		{number: existingGit, name: "old-git-01", product: "SB", dc: "HEL1-DC2", ipv4: "192.0.2.42", ipv6Net: "2001:db8:10:c::",
			user: "admin", port: 2222, password: "Walnut-compass-2026", gitPort: 22,
			facts: inspecttest.AcquireNonRoot, disks: inspecttest.DisksNoRoot},
	}
}

// newExistingRobot is a fake Robot account with these servers.
func newExistingRobot(existing []existingServer) *fakehetzner.Robot {
	_, catalog := fakehetzner.DefaultRobot()
	var servers []fakehetzner.RobotServer
	for _, s := range existing {
		servers = append(servers, fakehetzner.RobotServer{Number: s.number, Name: s.name, Product: s.product, DC: s.dc, IPv4: s.ipv4, IPv6Net: s.ipv6Net, WOL: true})
	}
	robot := fakehetzner.NewRobot(RobotLogin, RobotPassword, servers, catalog)
	for _, s := range servers {
		robot.SetPTR(s.IPv4, s.Name+".example.net")
	}
	return robot
}

// sshServers are the SSH servers behind the addresses of the existingServers
// and the takeoverServers, and what plays the rescueServers. They listen on
// 127.0.0.1, on ports of their own.
type sshServers struct {
	// at is what answers on an address and port of a fake server.
	at map[string]*inspecttest.Server
	// known are the addresses in at, without the port.
	known map[netip.Addr]bool
	// machines play the rescueServers and the servers that somebody orders in the
	// project of arrivalAccount, by address; mu guards them.
	mu       sync.Mutex
	machines map[netip.Addr]*installtest.Machine
	// keyFile is a file with a private key that each of the existingServers
	// takes for its user besides the password; a new key each time.
	keyFile string
	// talosFile is a machine configuration for a Talos on one of the
	// rescueServers; a new cluster each time.
	talosFile string
}

// startSSH starts the SSH servers of the existingServers, and writes the key
// that they take into the directory dir.
func startSSH(dir string) (_ *sshServers, err error) {
	s := &sshServers{
		at: map[string]*inspecttest.Server{}, known: map[netip.Addr]bool{}, machines: map[netip.Addr]*installtest.Machine{},
		keyFile: filepath.Join(dir, "existing-servers.key"),
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.close())
		}
	}()
	var first *inspecttest.Server
	for _, srv := range existingServers() {
		sshd, err := s.start(srv, srv.port, srv.facts)
		if err != nil {
			return nil, err
		}
		sshd.SetUser(srv.user)
		sshd.SetPassword(srv.password)
		sshd.SetDisks(srv.disks)
		if first == nil {
			first = sshd
			if err := os.WriteFile(s.keyFile, sshd.ClientKeyPEM, 0o600); err != nil {
				return nil, fmt.Errorf("writing the key of the existing servers: %w", err)
			}
		}
		sshd.Authorize(first.ClientSigner.PublicKey())
		if srv.gitPort == 0 {
			continue
		}
		git, err := s.start(srv, srv.gitPort, "")
		if err != nil {
			return nil, err
		}
		// no password is set, so it lets nobody in
		git.SetMethods(inspecttest.MethodPassword)
	}
	return s, nil
}

// start starts an SSH server behind a port of srv's address, which answers an
// inspection with facts.
func (s *sshServers) start(srv existingServer, port int, facts string) (*inspecttest.Server, error) {
	addr, err := netip.ParseAddr(srv.ipv4)
	if err != nil {
		return nil, fmt.Errorf("the address of %s: %w", srv.name, err)
	}
	sshd, err := inspecttest.Start(facts)
	if err != nil {
		return nil, fmt.Errorf("starting the SSH server of %s: %w", srv.name, err)
	}
	s.known[addr] = true
	s.at[net.JoinHostPort(srv.ipv4, strconv.Itoa(port))] = sshd
	return sshd, nil
}

// add puts a machine behind an address.
func (s *sshServers) add(addr netip.Addr, m *installtest.Machine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.machines[addr] = m
}

// machine is what plays the server at an address; nil without one.
func (s *sshServers) machine(addr netip.Addr) *installtest.Machine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.machines[addr]
}

// close stops the servers.
func (s *sshServers) close() error {
	var errs []error
	for addr, sshd := range s.at {
		if err := sshd.Close(); err != nil {
			errs = append(errs, fmt.Errorf("stopping the SSH server for %s: %w", addr, err))
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for addr, m := range s.machines {
		if err := m.Close(); err != nil {
			errs = append(errs, fmt.Errorf("stopping what plays the server at %s: %w", addr, err))
		}
	}
	return errors.Join(errs...)
}

// dial is meshi's way to the servers (manager.Testing.Dial): to the SSH
// server behind an address, and nowhere else. Another port of its server
// refuses the connection, and any other address is unreachable, both at
// once: nothing here leaves the machine.
func (s *sshServers) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if sshd := s.at[addr]; sshd != nil {
		return new(net.Dialer).DialContext(ctx, network, sshd.Addr)
	}
	refused := &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
	if to, err := netip.ParseAddrPort(addr); err == nil {
		if m := s.machine(to.Addr()); m != nil {
			return m.Dial(ctx, network, addr)
		}
		refused.Addr = net.TCPAddrFromAddrPort(to)
		if s.known[to.Addr()] {
			refused.Err = os.NewSyscallError("connect", syscall.ECONNREFUSED)
		}
	}
	return nil, refused
}

// server is what answers on a port of srv's address.
func (s *sshServers) server(srv existingServer, port int) *inspecttest.Server {
	return s.at[net.JoinHostPort(srv.ipv4, strconv.Itoa(port))]
}

// hostKey is the fingerprint of the host key that a server shows on port.
func (s *sshServers) hostKey(srv existingServer, port int) string {
	return s.server(srv, port).HostKeyFingerprint()
}

// printLogins says in the banner how to log in to the existingServers, and
// which host key each shows, as the console of a real one would.
func (s *sshServers) printLogins(w io.Writer) {
	fmt.Fprintf(w, `
The servers of %s have logins of their own, which meshi does not know:
its hosts wait until you give them to it (Enter login… on a host's page).

`, existingAccount)
	for _, srv := range existingServers() {
		fmt.Fprintf(w, "  %-13s %s, port %d, password %s\n", srv.name, srv.user, srv.port, srv.password)
		fmt.Fprintf(w, "                host key %s\n", s.hostKey(srv, srv.port))
		if srv.gitPort != 0 {
			fmt.Fprintf(w, "                port %d is its Git service, with a host key of its own: %s\n", srv.gitPort, s.hostKey(srv, srv.gitPort))
		}
	}
	fmt.Fprintf(w, `  private key   %s
                each of them takes it too, for its user
`, s.keyFile)
}
