// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"fmt"
	"slices"
	"sync"

	"github.com/ofzhur/ump/pkg/profile"
)

// Offered are the published profiles meshi offers, in the order it shows
// them. The others a storage publishes are listed after them and may be
// used as well: nothing is refused for not being here.
var Offered = []string{
	"ubuntu-26.04",
	"ubuntu-24.04",
	"debian-13",
	"debian-12",
	"nixos-25.11",
	"archlinux",
	"talos-1.15",
}

// Entry is a published profile as meshi lists it.
type Entry struct {
	profile.Published
	// Offered says that the profile is one of Offered.
	Offered bool
	// Problem says why meshi, or the ump in it, cannot install it, as far
	// as the catalogue tells; "" for nothing known.
	Problem string
}

// Entries are the profiles of a catalogue (nil: none) in the order meshi
// shows them: those of Offered in its order, then the others in the
// catalogue's.
func Entries(c *profile.Catalogue) []Entry {
	if c == nil {
		return nil
	}
	out := make([]Entry, 0, len(c.Profiles))
	add := func(p profile.Published, offered bool) {
		e := Entry{Published: p, Offered: offered}
		if e.Family == "" {
			e.Family = profile.Family(p.OS)
		}
		if err := checkFamily(p); err != nil {
			e.Problem = err.Error()
		}
		out = append(out, e)
	}
	for _, name := range Offered {
		if p, ok := c.Lookup(name); ok {
			add(p, true)
		}
	}
	for _, p := range c.Profiles {
		if !slices.Contains(Offered, p.Name) {
			add(p, false)
		}
	}
	return out
}

// families are the OS families this meshi's ump knows: those of the
// catalogue it was built with.
var families = sync.OnceValue(func() []string {
	var out []string
	for _, p := range profile.Builtin().Profiles {
		if !slices.Contains(out, p.Family) {
			out = append(out, p.Family)
		}
	}
	return out
})

// checkFamily refuses a published profile that this meshi's ump would
// install as another family than the storage says, or that needs something
// of each installation that it does not know: ump takes every OS it does
// not know for an image to unpack, and a newer storage may publish systems
// that are none, or that want more than a profile.
func checkFamily(p profile.Published) error {
	family := profile.Family(p.OS)
	switch {
	case p.Family == "" || p.Family == family:
	case !slices.Contains(families(), p.Family):
		return fmt.Errorf("this meshi's ump does not know the family %s of %s; a newer meshi may", p.Family, p.OS)
	default:
		return fmt.Errorf("the storage says that %s is of the family %s, and this meshi's ump takes it for %s", p.OS, p.Family, family)
	}
	for _, need := range p.Needs {
		if need != profile.NeedsMachineConfig {
			return fmt.Errorf("this meshi's ump does not know what %s needs (%s); a newer meshi may", p.OS, need)
		}
	}
	return nil
}
