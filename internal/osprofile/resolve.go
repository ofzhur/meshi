// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ofzhur/ump/pkg/profile"
	"golang.org/x/crypto/ssh"
)

// maxDescription is how many characters of a description's first line,
// and of the name of an OS, Summary keeps.
const maxDescription = 256

// KeyResolver says what the key references of a profile's users mean in
// meshi. accountKey is the public line of the account's key, which the
// caller takes from the signer it loaded (sshkey.Load), or StandIn's to
// check a profile.
//
//   - a public key line is itself;
//   - ump is the account's key;
//   - local is no key: meshi has no ~/.ssh. The published user ump has
//     both references and gets the account's key alone; a user left
//     without any key fails ump's Resolve;
//   - everything else (agent, a file, a named key) is refused.
func KeyResolver(accountKey string) profile.KeyResolver {
	return func(ref string) ([]string, error) {
		switch {
		case profile.IsKeyLine(ref):
			// first: the key's base64 may hold a slash
			return []string{ref}, nil
		case ref == "ump":
			return []string{accountKey}, nil
		case ref == "local":
			return nil, nil
		case ref == "agent":
			return nil, errors.New("meshi has no SSH agent; use ump (the account's key) or a public key line")
		case strings.HasPrefix(ref, "~") || strings.Contains(ref, "/") || strings.HasSuffix(ref, ".pub"):
			return nil, errors.New("meshi reads no files; write the public key line instead")
		}
		return nil, errors.New("meshi has no named keys; write the public key line instead")
	}
}

// StandIn is a public key line to check profiles with where no account's
// key is at hand: made once per process, its private half dropped, and
// never sent anywhere.
var StandIn = sync.OnceValue(func() string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic("making the stand-in key: " + err.Error())
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		panic("making the stand-in key: " + err.Error())
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " meshi:check"
})

// namesEntries says whether the profile names an entry of the storage: a
// layout, a user, userdata or a firewall.
func namesEntries(p *profile.Profile) bool {
	if p.Disks.Layout == nil || (p.Firewall.Rules == nil && p.Firewall.Name != "") {
		return true
	}
	for _, u := range p.Users {
		if u.User == nil {
			return true
		}
	}
	for _, u := range p.Userdata {
		if u.Data == nil {
			return true
		}
	}
	return false
}

// Resolve is the specification ump's installer takes for the profile,
// with accountKey as the account's public key line (KeyResolver). It
// reads the storage's named entries only when the profile names one; when
// they cannot be read the error wraps ErrStorage or ErrEntries. It holds
// the layout, named or not, to meshi's limits, and refuses an OS that
// the storage's catalogue, where it can be read, gives a family this
// meshi's ump does not know. The specification shares the cache's
// entries: do not change them. It has no private network: meshi gives
// installed servers none.
func Resolve(ctx context.Context, c *Cache, p *profile.Profile, accountKey string) (*profile.Spec, error) {
	if err := validate(p); err != nil {
		return nil, err
	}
	if snap := c.Catalogue(ctx); snap.Catalogue != nil {
		for _, e := range snap.Catalogue.Profiles {
			if e.OS != p.OS {
				continue
			}
			if err := checkFamily(e); err != nil {
				return nil, plain(fmt.Errorf("profile %s: %w", p.Name, err))
			}
		}
	}
	sets := &profile.Sets{}
	if namesEntries(p) {
		var err error
		if sets, err = c.Sets(ctx); err != nil {
			return nil, err
		}
	}
	if p.Disks.Layout == nil {
		if err := checkTargets(sets.Layouts[p.Disks.Name]); err != nil {
			return nil, plain(fmt.Errorf("profile %s: layout %s: %w", p.Name, p.Disks.Name, err))
		}
	}
	spec, err := sets.Resolve(p, KeyResolver(accountKey))
	if err != nil {
		return nil, plain(err)
	}
	return spec, nil
}

// Summary is what meshi shows of a profile besides its YAML.
type Summary struct {
	// OS is the profile's OS, at most 256 characters of it.
	OS string
	// Family is the OS's family: the storage's word for an OS its
	// catalogue lists, else ump's.
	Family string
	// Archs are the architectures of the catalogue's profiles with the
	// same OS, sorted, at most 16; none when it lists none or cannot be
	// read.
	Archs []string
	// Description is the first line of the description, at most 256
	// characters.
	Description string
}

// Summarize is the summary of a profile.
func Summarize(ctx context.Context, c *Cache, p *profile.Profile) Summary {
	s := Summary{OS: cut(p.OS, maxDescription), Family: profile.Family(p.OS)}
	if snap := c.Catalogue(ctx); snap.Catalogue != nil {
		for _, e := range snap.Catalogue.Profiles {
			if e.OS != p.OS {
				continue
			}
			if e.Family != "" {
				s.Family = e.Family
			}
			for _, a := range e.Archs {
				if len(s.Archs) < maxArchs && !slices.Contains(s.Archs, a) {
					s.Archs = append(s.Archs, a)
				}
			}
		}
	}
	slices.Sort(s.Archs)
	line, _, _ := strings.Cut(strings.TrimSpace(p.Description), "\n")
	s.Description = cut(strings.TrimSpace(line), maxDescription)
	return s
}

// cut is s cut to at most n characters.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	end := 0
	for range n - 3 {
		_, size := utf8.DecodeRuneInString(s[end:])
		end += size
	}
	return s[:end] + "..."
}
