// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/internal/ispclient"
)

// rescueProvider is an account's provider as ump's library calls it on
// its way into a server's rescue system and back (install.EnterRescue,
// install.LeaveRescue), and as meshi switches the server afterwards: the
// library makes its calls itself, so each takes one of the account's
// slots here (ispclient.Account.Do), as every other call of meshi does.
// Arming goes through Change: it registers the account's key at the ISP
// where the ISP does not have it, and two arms of one account at once
// would both find it missing (Robot refuses the second with
// KEY_ALREADY_EXISTS).
type rescueProvider struct {
	account *ispclient.Account
	rescue  provider.Rescue
	power   provider.Power
	// off says that the server is off. What ump's library calls for as a reset
	// then switches it on: a reset does nothing to a server that is off at some
	// providers. startErr is the error of that.
	off      bool
	startErr error
	// taken says that the provider took what ump's library called for as a
	// reset.
	taken bool
}

// What ump's library looks for in a provider.
var (
	_ provider.Rescue                = (*rescueProvider)(nil)
	_ provider.Power                 = (*rescueProvider)(nil)
	_ provider.RescueHostKeyReporter = (*rescueProvider)(nil)
	_ provider.KeylessRescue         = (*rescueProvider)(nil)
	_ provider.RescueRebooter        = (*rescueProvider)(nil)
	_ provider.DiskRescue            = (*rescueProvider)(nil)
	_ provider.Preflight             = (*rescueProvider)(nil)
	_ provider.DiskBooter            = (*diskBootingProvider)(nil)
)

// newRescueProvider wraps an account's provider; an error for one that
// has no rescue system or cannot reset servers.
func newRescueProvider(a *ispclient.Account) (*rescueProvider, error) {
	rescue, ok := a.Provider.(provider.Rescue)
	if !ok {
		return nil, fmt.Errorf("the %s provider has no rescue system", a.Type)
	}
	power, ok := a.Provider.(provider.Power)
	if !ok {
		return nil, fmt.Errorf("the %s provider cannot switch the power of servers", a.Type)
	}
	return &rescueProvider{account: a, rescue: rescue, power: power}, nil
}

func (p *rescueProvider) Type() string    { return p.account.Provider.Type() }
func (p *rescueProvider) Account() string { return p.account.Provider.Account() }
func (p *rescueProvider) Capabilities() []provider.Capability {
	return p.account.Provider.Capabilities()
}

// ReportsRescueHostKeys says whether the provider reports the host keys
// of a server's rescue system when it arms it (Robot does, Hetzner Cloud
// does not); false for one that does not say.
func (p *rescueProvider) ReportsRescueHostKeys(m provider.Machine) bool {
	r, ok := p.account.Provider.(provider.RescueHostKeyReporter)
	return ok && r.ReportsRescueHostKeys(m)
}

// RescueTakesNoKey says whether a server's rescue system takes no SSH
// key; false for a provider that does not say.
func (p *rescueProvider) RescueTakesNoKey(m provider.Machine) bool {
	k, ok := p.account.Provider.(provider.KeylessRescue)
	return ok && k.RescueTakesNoKey(m)
}

// RescueReboots says whether the provider restarts a server as it arms its
// rescue system (OVHcloud's instances): an install that keeps data shuts
// the server down before that. False for a provider that does not say.
func (p *rescueProvider) RescueReboots(m provider.Machine) bool {
	r, ok := p.account.Provider.(provider.RescueRebooter)
	return ok && r.RescueReboots(m)
}

// InDiskRescue says whether a server runs a rescue system of the provider
// that runs from a disk of its own (OVHcloud's instances): from inside, such
// a one looks like the server's own system. False for a provider that has
// none, which is not asked.
func (p *rescueProvider) InDiskRescue(ctx context.Context, m provider.Machine) (bool, error) {
	r, ok := p.account.Provider.(provider.DiskRescue)
	if !ok {
		return false, nil
	}
	var in bool
	err := p.account.Do(ctx, func(ctx context.Context) error {
		var err error
		in, err = r.InDiskRescue(ctx, m)
		return err
	})
	return in, err
}

func (p *rescueProvider) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	var on bool
	err := p.account.Do(ctx, func(ctx context.Context) error {
		var err error
		on, err = p.rescue.RescueEnabled(ctx, m)
		return err
	})
	return on, err
}

// EnableRescue arms the rescue system. Its answer holds the password of
// the rescue system where the provider makes one; ump's library keeps
// none, and meshi never looks at the answer.
func (p *rescueProvider) EnableRescue(ctx context.Context, m provider.Machine, opts provider.RescueOptions) (*provider.RescueInfo, error) {
	var info *provider.RescueInfo
	err := p.account.Change(ctx, func(ctx context.Context) error {
		var err error
		info, err = p.rescue.EnableRescue(ctx, m, opts)
		return err
	})
	return info, err
}

func (p *rescueProvider) DisableRescue(ctx context.Context, m provider.Machine) error {
	return p.account.Do(ctx, func(ctx context.Context) error { return p.rescue.DisableRescue(ctx, m) })
}

func (p *rescueProvider) PowerState(ctx context.Context, m provider.Machine) (provider.PowerState, error) {
	state := provider.PowerUnknown
	err := p.account.Do(ctx, func(ctx context.Context) error {
		var err error
		state, err = p.power.PowerState(ctx, m)
		return err
	})
	return state, err
}

func (p *rescueProvider) Reboot(ctx context.Context, m provider.Machine, mode provider.RebootMode) error {
	if p.off {
		p.startErr = p.PowerOn(ctx, m)
		p.taken = p.startErr == nil || errors.Is(p.startErr, provider.ErrActionAccepted)
		return p.startErr
	}
	err := p.account.Do(ctx, func(ctx context.Context) error { return p.power.Reboot(ctx, m, mode) })
	p.taken = err == nil || errors.Is(err, provider.ErrActionAccepted)
	return err
}

func (p *rescueProvider) PowerOn(ctx context.Context, m provider.Machine) error {
	return p.account.Do(ctx, func(ctx context.Context) error { return p.power.PowerOn(ctx, m) })
}

func (p *rescueProvider) PowerOff(ctx context.Context, m provider.Machine, hard bool) error {
	return p.account.Do(ctx, func(ctx context.Context) error { return p.power.PowerOff(ctx, m, hard) })
}

// errNotNow is the error of AskOff for a request that did not go out.
var errNotNow = errors.New("the request to shut down waited too long for its turn, and did not go out")

// AskOff asks the server's system to shut down where may says that it still can as the
// request has its turn: one that waits for a free slot of the account may wait for
// minutes.
func (p *rescueProvider) AskOff(ctx context.Context, m provider.Machine, may func() bool) error {
	return p.account.Do(ctx, func(ctx context.Context) error {
		if !may() {
			return errNotNow
		}
		return p.power.PowerOff(ctx, m, false)
	})
}

// Preflight says what of the provider's settings stands in the way of an
// install (install.Warnings); nothing for a provider that does not say.
func (p *rescueProvider) Preflight(ctx context.Context, m provider.Machine) ([]string, error) {
	pf, ok := p.account.Provider.(provider.Preflight)
	if !ok {
		return nil, nil
	}
	var warnings []string
	err := p.account.Do(ctx, func(ctx context.Context) error {
		var err error
		warnings, err = pf.Preflight(ctx, m)
		return err
	})
	return warnings, err
}

// forInstall is the provider as an install takes it: one that boots its
// own kernel by default is switched to the disks after the installer
// (provider.DiskBooter), which ump's library asks of a provider only where
// it can.
func (p *rescueProvider) forInstall() provider.Provider {
	if b, ok := p.account.Provider.(provider.DiskBooter); ok {
		return &diskBootingProvider{rescueProvider: p, booter: b}
	}
	return p
}

// diskBootingProvider is the wrapper of a provider that can switch a
// server to start from its disks.
type diskBootingProvider struct {
	*rescueProvider
	booter provider.DiskBooter
}

func (p *diskBootingProvider) BootFromDisk(ctx context.Context, m provider.Machine) error {
	return p.account.Do(ctx, func(ctx context.Context) error { return p.booter.BootFromDisk(ctx, m) })
}
