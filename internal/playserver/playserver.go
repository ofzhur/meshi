// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package playserver has ump's fake server (installtest.Machine) answer what
// meshi asks a server beside ump's own scripts: its hardware, how old its
// system is, who uses its disks. hack/devserver and hack/clustertest play the
// servers of their accounts with it.
package playserver

import (
	"bytes"
	"fmt"
	"io"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// stayCommand is what internal/controller runs in the rescue system that a
// server is to stay in, to turn its password logins off.
const stayCommand = "sh -s -- stay"

// umpScript begins the scripts that ump gives to a shell of the rescue system:
// an erase is run with the command of an inspection.
const umpScript = "# ump-"

// Server describes a server with recordings of internal/inspect/inspecttest.
type Server struct {
	// Address is its IPv4 address.
	Address string
	// Facts are its hardware as its own system says it, Rescue as a rescue
	// system does. Without Rescue the ISP's says the same as Facts, and ump's
	// that it runs from memory.
	Facts, Rescue string
	// Disks is what is on its disks.
	Disks string
	// Talos is the cluster that it belongs to with Talos on it; nil while
	// nobody knows.
	Talos *installtest.Talos
}

// Start starts what plays the server; Close it then.
func (s Server) Start() (*installtest.Machine, error) {
	survey, err := s.survey()
	if err != nil {
		return nil, fmt.Errorf("its disks: %w", err)
	}
	m, err := installtest.Start(installtest.Options{Address: s.Address, ImageVersion: controller.DefaultRescueVersion, Exec: s.Answer, Talos: s.Talos})
	if err != nil {
		return nil, err
	}
	if err := m.SetDisks(survey); err != nil {
		_ = m.Close()
		return nil, fmt.Errorf("its disks: %w", err)
	}
	return m, nil
}

// survey is what a look finds on the server's disks. Its two recordings come
// from different machines, so the look takes over which one the facts name: a
// decision without a look, the only one there is while Talos runs, holds for
// the machine that an inspection saw.
func (s Server) survey() (*disks.Survey, error) {
	survey, err := inspecttest.SurveyOf(s.Disks)
	if err != nil {
		return nil, err
	}
	hw, err := inspect.Parse(s.Facts)
	if err != nil {
		return nil, err
	}
	survey.Machine = hostdisks.MachineOf(&v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Hardware: hw}})
	return survey, nil
}

// Answer answers meshi's own scripts (installtest.Options.Exec): those that
// read the hardware with its recordings. What is on its disks the Machine knows
// itself, also after an install.
func (s Server) Answer(c *installtest.Command) (status int, handled bool) {
	inRescue := c.System == installtest.SystemRescue || c.System == installtest.SystemImage
	switch c.Line {
	case inspect.LookCommand:
		if inRescue {
			inspecttest.LookInMemory(c)
			return 0, false
		}
		c.Line = disks.Command
		return 0, false
	case inspect.DiskUseCommand, inspect.HoldDisksCommand, inspect.ReleaseDisksCommand:
		// nobody logs in there, and nothing writes to them
		return say(c, inspecttest.DiskUseAnswer())
	case inspect.Command, inspect.AcquireCommand:
		if script, err := io.ReadAll(c.Stdin); err != nil || bytes.HasPrefix(script, []byte(umpScript)) {
			c.Stdin = bytes.NewReader(script)
			return 0, false
		}
		switch {
		case inRescue && s.Rescue != "":
			return say(c, s.Rescue)
		case c.System == installtest.SystemImage:
			return say(c, inspecttest.InMemory(s.Facts))
		}
		return say(c, s.Facts)
	case inspect.AgeCommand:
		// the systems of these servers were there before, and nobody asks them
		return say(c, "")
	case stayCommand:
		// it takes keys only anyway
		return say(c, "")
	}
	return 0, false
}

// say answers a script, once it is there as a whole.
func say(c *installtest.Command, text string) (status int, handled bool) {
	_, _ = io.Copy(io.Discard, c.Stdin)
	_, _ = io.WriteString(c.Stdout, text)
	return 0, true
}
