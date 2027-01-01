// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
)

// The ports that the servers answer on.
const (
	portSSH   = 22
	portTalos = 50000
)

// server is a server of one of the accounts: a Machine, and where it stands in
// the network.
type server struct {
	account, name, id, address string

	m *installtest.Machine
	// iface gets the address; empty: it has it already.
	iface string
	// up says that the server has its address; only the loop of run knows it.
	up   bool
	open map[int]net.Listener

	mu sync.Mutex
	// config is the machine configuration of the last installation.
	config *machineConfig
	// registered says that its node is in the cluster since it started.
	registered bool
}

// settle has the network show the server as it is now: a system that runs takes
// connections, one that starts or shuts down refuses them, and without one
// nothing answers at the address.
func (s *server) settle(ctx context.Context) error {
	system := s.m.System()
	silent := system == installtest.SystemOff || system == installtest.SystemHalted
	ports := map[int]bool{}
	switch {
	case silent, system == installtest.SystemBooting, system == installtest.SystemStopping:
	case s.runsTalos():
		ports[portTalos] = true
	default:
		ports[portSSH] = true
	}
	for port, ln := range s.open {
		if !ports[port] {
			_ = ln.Close()
			delete(s.open, port)
		}
	}
	if s.up == silent {
		if err := s.move(ctx, !silent); err != nil {
			return err
		}
	}
	for port := range ports {
		if s.open[port] == nil {
			ln, err := net.Listen("tcp4", net.JoinHostPort(s.address, strconv.Itoa(port)))
			if err != nil {
				return fmt.Errorf("%s: %w", s.name, err)
			}
			s.open[port] = ln
			go s.serve(ln, port)
		}
	}
	return nil
}

// move gives the server its address, or takes it away: a machine that does
// not forward drops what is for an address that it has not.
func (s *server) move(ctx context.Context, up bool) error {
	if s.iface != "" {
		what := map[bool]string{true: "add", false: "del"}[up]
		if out, err := exec.CommandContext(ctx, "ip", "address", what, s.address+"/32", "dev", s.iface).CombinedOutput(); err != nil {
			return fmt.Errorf("ip address %s %s: %w: %s", what, s.address, err, strings.TrimSpace(string(out)))
		}
	}
	s.up = up
	return nil
}

// serve takes the connections to a port to the Machine, which has the last word
// on whether it answers.
func (s *server) serve(ln net.Listener, port int) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			to, err := s.m.Dial(ctx, "tcp", net.JoinHostPort(s.address, strconv.Itoa(port)))
			if err != nil {
				return
			}
			defer func() { _ = to.Close() }()
			done := make(chan struct{}, 2)
			for _, way := range [][2]net.Conn{{conn, to}, {to, conn}} {
				go func() {
					_, _ = io.Copy(way[0], way[1])
					if c, ok := way[0].(*net.TCPConn); ok {
						_ = c.CloseWrite()
					}
					done <- struct{}{}
				}()
			}
			<-done
			<-done
		}()
	}
}

// runsTalos says whether the system on the server is an installed Talos.
func (s *server) runsTalos() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.config != nil && s.m.System() == installtest.SystemInstalled
}

// configuration is the machine configuration of the last installation, nil
// before the first.
func (s *server) configuration() *machineConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.config
}

func (s *server) isRegistered() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registered
}

// installed reads the machine configuration that the installer got.
func (s *server) installed() (*machineConfig, error) {
	var spec struct {
		OS    string `json:"os"`
		Talos *struct {
			MachineConfig []byte `json:"machine_config"`
		} `json:"talos"`
	}
	if err := json.Unmarshal(s.m.Spec(), &spec); err != nil {
		return nil, fmt.Errorf("the installer's specification: %w", err)
	}
	if spec.Talos == nil {
		return nil, fmt.Errorf("the installer got %s, which is not Talos", spec.OS)
	}
	return readConfig(spec.Talos.MachineConfig)
}

// view is what the script is told of a server.
type view struct {
	Account string `json:"account"`
	Name    string `json:"name"`
	ID      string `json:"id"`
	Address string `json:"address"`
	// System is what runs on it: installtest's name for it.
	System string `json:"system"`
	// Blank says that its disks hold nothing.
	Blank bool `json:"blank"`
	// Installs and Erases are how often it was installed and erased, and
	// ErasedLast whether the last of these was an erase.
	Installs   int  `json:"installs"`
	Erases     int  `json:"erases"`
	ErasedLast bool `json:"erasedLast"`
	// Node is the name of its node, ProviderID the one in its machine
	// configuration, while Talos runs there.
	Node       string `json:"node"`
	ProviderID string `json:"providerID"`
	// Flannel says that its machine configuration has Talos's own network plug-in.
	Flannel bool `json:"flannel"`
	// Effects are what was done to it, in order.
	Effects []string `json:"effects"`
}

func (s *server) view() view {
	v := view{Account: s.account, Name: s.name, ID: s.id, Address: s.address, System: s.m.System(), Effects: s.m.Effects()}
	survey := s.m.Disks()
	v.Blank = len(survey.Things) == 0
	for _, e := range v.Effects {
		switch e {
		case "install":
			v.Installs++
			v.ErasedLast = false
		case "erase", "wipe":
			v.Erases++
			v.ErasedLast = v.Installs > 0
		}
	}
	if s.runsTalos() {
		s.mu.Lock()
		defer s.mu.Unlock()
		v.Node, v.ProviderID, v.Flannel = s.config.hostname, s.config.providerID, s.config.flannel
	}
	return v
}
