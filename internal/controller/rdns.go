// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/provider"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// After a set-rdns the host controller reads the entries again until
// they show the change, for at most ptrSettle, every ptrPoll: Hetzner
// Cloud changes an entry in an action that takes a moment after its
// answer. Robot's entries show the change at once, and the list read is
// kept (keepsPTRs), so it is read again once only.
var (
	ptrSettle = 20 * time.Second
	ptrPoll   = 2 * time.Second
)

// ptrSet is the reverse DNS entries a provider has for a server; nil
// when they were not read.
type ptrSet []provider.PTR

// records are the entries as status.reverseDNS keeps them: addresses in
// their canonical form, at most v1alpha1.MaxReverseDNS, nil for none.
// An entry the CRD would refuse (an address or a name too long) is left
// out rather than failing the whole write.
func (ps ptrSet) records() []v1alpha1.PTRRecord {
	var out []v1alpha1.PTRRecord
	for _, p := range ps {
		if len(out) == v1alpha1.MaxReverseDNS {
			break
		}
		addr := p.IP
		if a, err := netip.ParseAddr(p.IP); err == nil {
			addr = a.Unmap().String()
		}
		if addr == "" || len(addr) > 64 || len(p.Name) > 255 {
			continue
		}
		out = append(out, v1alpha1.PTRRecord{Address: addr, Name: p.Name})
	}
	return out
}

// name is the name of an address's entry; false when the set has none.
func (ps ptrSet) name(addr netip.Addr) (string, bool) {
	for _, p := range ps {
		if a, err := netip.ParseAddr(p.IP); err == nil && a.Unmap() == addr.Unmap() {
			return p.Name, true
		}
	}
	return "", false
}

// summary says how many of the entries have a name: "no names", "1
// name", "3 names".
func (ps ptrSet) summary() string {
	n := 0
	for _, p := range ps {
		if p.Name != "" {
			n++
		}
	}
	switch n {
	case 0:
		return "no names"
	case 1:
		return "1 name"
	}
	return fmt.Sprintf("%d names", n)
}

// sameName says whether two reverse DNS names are the same: DNS names
// are not case-sensitive, and a trailing dot changes nothing.
func sameName(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}

// cloudDefaultPTR says whether name is the name Hetzner Cloud gives an
// IPv4 address that has no entry of its own:
// static.<the address's bytes in reverse>.clients.your-server.de.
func cloudDefaultPTR(ip netip.Addr, name string) bool {
	ip = ip.Unmap()
	if !ip.Is4() {
		return false
	}
	b := ip.As4()
	return sameName(name, fmt.Sprintf("static.%d.%d.%d.%d.clients.your-server.de", b[3], b[2], b[1], b[0]))
}

// keepsPTRs says whether the account's provider keeps the entries it
// read: Robot's reads the account's whole list and keeps it for 10
// minutes, and a failure to read it for a minute, so reading the entries
// again returns the same until then, until a set-rdns or until the
// provider is built again.
func keepsPTRs(a *ispclient.Account) bool {
	return a.Type == v1alpha1.ProviderHetznerRobot
}

// reverseDNS is the account's provider as a manager of reverse DNS
// entries; false when it is none (it lacks the rdns capability).
func reverseDNS(a *ispclient.Account) (provider.ReverseDNS, bool) {
	rd, ok := a.Provider.(provider.ReverseDNS)
	return rd, ok && a.Has(provider.CapReverseDNS)
}

// ptrs reads the reverse DNS entries of a server: from the account's
// whole list, which the provider keeps for a while, for Robot
// (keepsPTRs), and from the server for Hetzner Cloud. It never runs
// while a set-rdns of the account changes an entry
// (ispclient.Account.Read), so that no list read before the change
// arrived is taken for the one after it.
func ptrs(ctx context.Context, a *ispclient.Account, rd provider.ReverseDNS, m provider.Machine) (ptrSet, error) {
	var out []provider.PTR
	err := a.Read(ctx, func(ctx context.Context) error {
		var err error
		out, err = rd.PTRs(ctx, m)
		return err
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		return ptrSet{}, nil
	}
	return ptrSet(out), nil
}

// readReverseDNS reads the reverse DNS entries of a host's server for a
// refresh, where the account's provider manages them. It returns nil and
// "" where it does not; nil and a note when reading failed, which does
// not fail the refresh (the entries recorded before stay); else the
// entries and a note for the refresh's message.
func (r *HostReconciler) readReverseDNS(ctx context.Context, a *ispclient.Account, m provider.Machine) (ptrSet, string) {
	rd, ok := reverseDNS(a)
	if !ok {
		return nil, ""
	}
	set, err := ptrs(ctx, a, rd, m)
	if err != nil {
		return nil, fmt.Sprintf("reading the reverse DNS failed, the entries read before stay: %v", err)
	}
	return set, "reverse DNS: " + set.summary()
}

// setRDNS sets the reverse DNS entry of one of the host's public
// addresses to a name, or removes it for an empty name (Hetzner Cloud
// then gives an IPv4 address its default name again), and reads the
// entries again.
func (r *HostReconciler) setRDNS(ctx context.Context, h *v1alpha1.MeshiHost, a *ispclient.Account, params map[string]string) outcome {
	rd, ok := reverseDNS(a)
	if !ok {
		return failed(fmt.Errorf("the %s provider does not manage reverse DNS (capability %s)", a.Type, provider.CapReverseDNS))
	}
	ip, err := netip.ParseAddr(params[v1alpha1.ParamIP])
	if err != nil {
		return failed(fmt.Errorf("set-rdns needs the address in the parameter %s: %w", v1alpha1.ParamIP, err))
	}
	ip = ip.Unmap()
	name := params[v1alpha1.ParamName]
	if !v1alpha1.HasAddress(h, ip) {
		return failed(fmt.Errorf("%s is not one of the host's public addresses (%s)", ip, v1alpha1.PublicAddresses(h)))
	}
	m := ispclient.Machine(h)
	// No read of the account's entries overlaps the change (ptrs).
	err = a.Change(ctx, func(ctx context.Context) error { return rd.SetPTR(ctx, m, ip, name) })
	if err != nil {
		if isRateLimited(err) {
			// refused: nothing changed, so it may run again
			return rateLimited("setting the reverse DNS", err)
		}
		return failed(fmt.Errorf("setting the reverse DNS of %s of server %s failed: %w", ip, m.ID, err))
	}
	msg := fmt.Sprintf("set the reverse DNS of %s to %s", ip, name)
	if name == "" {
		msg = fmt.Sprintf("removed the reverse DNS entry of %s", ip)
	}
	// What the entries must show for the change to have arrived: the
	// name set, or for a removal no name, or on Hetzner Cloud an IPv4
	// address's default name. Any other name is the one the address had
	// (recorded or not): Hetzner Cloud shows it until its action is done.
	cloud := a.Type == v1alpha1.ProviderHetznerCloud
	arrived := func(got string, found bool) bool {
		if name != "" {
			return found && sameName(got, name)
		}
		if !found || got == "" {
			return true
		}
		return cloud && cloudDefaultPTR(ip, got)
	}
	start := time.Now()
	for {
		set, err := ptrs(ctx, a, rd, m)
		if err != nil {
			if keepsPTRs(a) {
				// The provider keeps the failure for a while: build it
				// again, so that a refresh reads the entries.
				r.rebuildProvider(a)
			}
			return outcome{message: fmt.Sprintf("%s; reading the entries again failed: %v; a refresh reads them", msg, err)}
		}
		got, found := set.name(ip)
		done := arrived(got, found)
		if done || keepsPTRs(a) || time.Since(start) >= ptrSettle || ctx.Err() != nil {
			if !done && keepsPTRs(a) {
				// The provider keeps what it read: build it again, so
				// that the next read, a refresh's, fetches the entries.
				r.rebuildProvider(a)
			}
			switch {
			case !done && name != "":
				msg += "; the provider does not show it yet: a refresh reads the entries again"
			case !done:
				msg += fmt.Sprintf("; the provider still shows %s for it: a refresh reads the entries again", got)
			case name == "" && got != "":
				// arrived: Hetzner Cloud's default name of an IPv4 address
				msg += fmt.Sprintf("; the provider shows its default name %s for it", got)
			}
			return outcome{message: msg, mutate: func(h *v1alpha1.MeshiHost) { h.Status.ReverseDNS = set.records() }}
		}
		select {
		case <-ctx.Done():
		case <-time.After(ptrPoll):
		}
	}
}

// rebuildProvider makes the account's next provider call build its
// provider again, with nothing kept.
func (r *HostReconciler) rebuildProvider(a *ispclient.Account) {
	r.Options.Cache.Rebuild(types.NamespacedName{Namespace: a.Namespace, Name: a.Name})
}
