// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"errors"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/profile"

	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// TestCheckInstallTalos: Talos needs a machine configuration whose network fits
// the server, as the provider's rules for it say, and the rest of an install is
// checked without one.
func TestCheckInstallTalos(t *testing.T) {
	cluster, err := installtest.NewTalos("worker")
	if err != nil {
		t.Fatal(err)
	}
	data, err := cluster.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	file := string(data)
	// one that sets up the network itself, without the server's address
	itself := strings.Replace(file, "machine:\n", "machine:\n    network:\n        interfaces:\n            - interface: eth0\n              dhcp: true\n", 1)
	c, _ := newCache(t, osprofiletest.New())

	for _, tt := range []struct {
		name, profile string
		with          InstallCheck
		is            error
		want          string
	}{
		{name: "no file", profile: "talos-1.15", is: install.ErrNeedsMachineConfig},
		{name: "no file, Hetzner Cloud", profile: "talos-1.15", with: InstallCheck{Provider: "hetzner-cloud"}, is: install.ErrNeedsMachineConfig},
		{name: "a file", profile: "talos-1.15", with: InstallCheck{MachineConfig: []byte(file)}},
		{name: "all of it", profile: "talos-1.15", with: InstallCheck{Provider: "hetzner-robot", Hostname: "web-01", Address: "203.0.113.10", MachineConfig: []byte(file)}},
		{name: "Hetzner Cloud", profile: "talos-1.15", with: InstallCheck{Provider: "hetzner-cloud", Hostname: "web-01", Address: "203.0.113.10", MachineConfig: []byte(file)}},
		{name: "a network of its own", profile: "talos-1.15", with: InstallCheck{Provider: "hetzner-robot", Address: "203.0.113.10", MachineConfig: []byte(itself)},
			is: install.ErrMachineConfigNetwork, want: "does not name 203.0.113.10"},
		{name: "a network of its own, which is right", profile: "talos-1.15", with: InstallCheck{Provider: "hetzner-robot", Address: "203.0.113.10", MachineConfig: []byte(itself), NetworkFromConfig: true}},
		// Talos asks the provider there
		{name: "a network of its own, Hetzner Cloud", profile: "talos-1.15", with: InstallCheck{Provider: "hetzner-cloud", Address: "203.0.113.10", MachineConfig: []byte(itself)}},
		{name: "a file that is none", profile: "talos-1.15", with: InstallCheck{MachineConfig: []byte("kind: Config")}, want: "the machine configuration"},
		{name: "a file for another system", profile: "ubuntu-24.04", with: InstallCheck{MachineConfig: []byte(file)}, want: "is Talos's"},
		{name: "another system", profile: "ubuntu-24.04", with: InstallCheck{Provider: "hetzner-robot", Hostname: "web-01", Address: "203.0.113.10"}},
		{name: "one that is not covered", profile: "freebsd-15.1", is: install.ErrNotCovered, want: "FreeBSD"},
	} {
		f, err := c.Profile(t.Context(), tt.profile)
		if err != nil {
			t.Fatal(err)
		}
		err = CheckInstall(t.Context(), c, f.Profile, tt.with)
		if refused := tt.is != nil || tt.want != ""; refused != (err != nil) || tt.is != nil && !errors.Is(err, tt.is) || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", tt.name, err)
		}
		if err != nil && strings.Contains(err.Error(), installtest.PlantedToken) {
			t.Errorf("%s: a secret of the file is in %q", tt.name, err)
		}
	}
}

// TestInstallProblemTalos: a Talos profile without a machine configuration is
// installable, as each install brings its own; what else is wrong is said.
func TestInstallProblemTalos(t *testing.T) {
	c, _ := newCache(t, osprofiletest.New())
	const image = "disks:\n  parts:\n    - {type: image, target: [first], size: all}\n"
	for _, yaml := range []string{"os: talos-1.15\n" + image, "description: a copy of an older one\nos: talos-1.14\n" + image} {
		p, err := Parse("mine", yaml)
		if err != nil {
			t.Fatal(err)
		}
		if got := InstallProblem(t.Context(), c, p); got != "" {
			t.Errorf("%q: %s", yaml, got)
		}
	}

	// the file never goes over plain http, but to a storage nearby
	c.storage.URL = "http://ump.example.com/dl"
	p, err := Parse("mine", "os: talos-1.15\n"+image)
	if err != nil {
		t.Fatal(err)
	}
	if got := InstallProblem(t.Context(), c, p); !strings.Contains(got, "http") {
		t.Errorf("a storage over plain http: %q", got)
	}
}

// TestOfferedTalos: the offered Talos is the one of ump's own list, and needs a
// machine configuration and nothing else.
func TestOfferedTalos(t *testing.T) {
	e, ok := profile.Builtin().Lookup("talos-1.15")
	if !ok || e.Family != "talos" || len(e.Needs) != 1 || e.Needs[0] != profile.NeedsMachineConfig || Offered[len(Offered)-1] != "talos-1.15" {
		t.Errorf("%+v (%v), offered %q", e, ok, Offered)
	}
}
