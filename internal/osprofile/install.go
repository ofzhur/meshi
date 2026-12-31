// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"sync"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
)

// Stand-ins for what an install has and a check before it does not: the
// server's name and address, and the type of its provider. The address is one
// of the documentation's; the check connects to nothing.
const (
	standInHostname = "host"
	standInAddress  = "192.0.2.1"
	standInType     = "meshi-check"
)

// standInSigner is the key ump's installation check gets where no
// account's key is at hand: an Ed25519 key made in memory once per
// process, never written, logged or sent. Unlike StandIn it keeps its
// private half, as the check wants a key the administrator can log in
// with.
var standInSigner = sync.OnceValue(func() ssh.Signer {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic("making the stand-in signer: " + err.Error())
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		panic("making the stand-in signer: " + err.Error())
	}
	return s
})

// standInProvider is the provider of the stand-in installation: ump's
// check asks it nothing.
type standInProvider struct{}

func (standInProvider) Type() string                        { return standInType }
func (standInProvider) Account() string                     { return standInType }
func (standInProvider) Capabilities() []provider.Capability { return nil }

// InstallCheck is what an install brings beside its profile, as far as it is
// known (CheckInstall).
type InstallCheck struct {
	// Provider is the type of the host's account, by which ump takes Talos's
	// image and the rules for the network in a machine configuration.
	Provider string
	// Hostname and Address are the new system's name and the server's IPv4
	// address.
	Hostname, Address string
	// MachineConfig is the machine configuration that Talos needs, and
	// NetworkFromConfig says that its network is right as it is.
	MachineConfig     install.MachineConfig
	NetworkFromConfig bool
}

// anyDisks is the decision that the check of Talos has in the place of the
// install's: Talos goes on one disk, and ump refuses it without a decision.
var anyDisks = sync.OnceValue(func() *disks.Decision {
	d, err := disks.Blind(disks.Wish{Way: disks.WayErase, Allow: disks.AllowAnything}, disks.Machine{})
	if err != nil {
		panic("making the stand-in decision: " + err.Error())
	}
	return d
})

// CheckInstall says whether ump's installer installs the profile, as far
// as that is known before anything is asked of a provider or a server: it
// resolves the profile with the stand-in key for ump, and runs ump's
// installation check without the decision about the disks. What of with is
// "" takes a stand-in. FreeBSD, ZFS layouts and keep-data are refused
// (install.ErrNotCovered), and so is a profile without an administrator to
// log in as afterwards. Talos without a machine configuration is refused
// last: install.ErrNeedsMachineConfig says that the rest is right. An error
// that wraps ErrStorage or ErrEntries says that the storage cannot be read
// now, not that the profile is wrong.
func CheckInstall(ctx context.Context, c *Cache, p *profile.Profile, with InstallCheck) error {
	signer := standInSigner()
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	spec, err := Resolve(ctx, c, p, line)
	if err != nil {
		return err
	}
	s := *spec
	s.Hostname = cmp.Or(with.Hostname, standInHostname)
	in := &install.Installation{
		Provider: standInProvider{}, Machine: provider.Machine{Provider: cmp.Or(with.Provider, standInType), ID: "check", IPv4: cmp.Or(with.Address, standInAddress)},
		Spec: &s, Storage: c.URL(), Signers: []ssh.Signer{signer},
		MachineConfig: with.MachineConfig, NetworkFromConfig: with.NetworkFromConfig,
	}
	if profile.Family(s.OS) == "talos" {
		in.Disks = anyDisks()
	}
	return in.Check()
}

// InstallProblem says why meshi cannot install the profile, in a line
// (CheckInstall); "" when nothing is known against it, also while the
// storage cannot be read: the install checks it again. A machine
// configuration that is missing is nothing against it: each install brings
// its own.
func InstallProblem(ctx context.Context, c *Cache, p *profile.Profile) string {
	err := CheckInstall(ctx, c, p, InstallCheck{})
	if err == nil || errors.Is(err, ErrStorage) || errors.Is(err, ErrEntries) || errors.Is(err, install.ErrNeedsMachineConfig) {
		return ""
	}
	return err.Error()
}
