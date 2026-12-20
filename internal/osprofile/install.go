// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"sync"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
)

// Stand-ins for what an install has and a check before it does not: the
// server's name and address. The address is one of the documentation's;
// the check connects to nothing.
const (
	standInHostname = "host"
	standInAddress  = "192.0.2.1"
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

func (standInProvider) Type() string                        { return "meshi-check" }
func (standInProvider) Account() string                     { return "meshi-check" }
func (standInProvider) Capabilities() []provider.Capability { return nil }

// CheckInstall says whether ump's installer installs the profile, as far
// as that is known before anything is asked of a provider or a server: it
// resolves the profile with the stand-in key for ump, and runs ump's
// installation check without a decision about the disks. hostname and
// address are the install's where they are known; "" takes a stand-in.
// FreeBSD, ZFS layouts and keep-data are refused (install.ErrNotCovered),
// and so is a profile without an administrator to log in as afterwards.
// An error that wraps ErrStorage or ErrEntries says that the storage
// cannot be read now, not that the profile is wrong.
func CheckInstall(ctx context.Context, c *Cache, p *profile.Profile, hostname, address string) error {
	signer := standInSigner()
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	spec, err := Resolve(ctx, c, p, line)
	if err != nil {
		return err
	}
	s := *spec
	s.Hostname = hostname
	if s.Hostname == "" {
		s.Hostname = standInHostname
	}
	if address == "" {
		address = standInAddress
	}
	in := &install.Installation{
		Provider: standInProvider{}, Machine: provider.Machine{Provider: "meshi-check", ID: "check", IPv4: address},
		Spec: &s, Storage: c.URL(), Signers: []ssh.Signer{signer},
	}
	return in.Check()
}

// InstallProblem says why meshi cannot install the profile, in a line
// (CheckInstall); "" when nothing is known against it, also while the
// storage cannot be read: the install checks it again.
func InstallProblem(ctx context.Context, c *Cache, p *profile.Profile) string {
	err := CheckInstall(ctx, c, p, "", "")
	if err == nil || errors.Is(err, ErrStorage) || errors.Is(err, ErrEntries) {
		return ""
	}
	return err.Error()
}
