// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// CheckStorage says whether the storage has what an install of the profile
// takes on a machine of a type of provider and an architecture: an installer
// that can do it, and for Talos the profile's version. "" as the type takes
// CheckInstall's stand-in; with "" as the architecture one that the storage
// has is enough. An error that wraps install.ErrNotCovered says what is
// missing, and install.ErrNotInStorage beside it that it is the version; one
// that wraps ErrStorage says that the storage cannot be read now.
//
// The answer is kept as the profiles are; but what is missing is asked for
// again after RetryInterval, as somebody may publish it.
func CheckStorage(ctx context.Context, c *Cache, p *profile.Profile, providerType, arch string) error {
	in := &install.Installation{
		Machine: provider.Machine{Provider: providerType, Arch: arch}, Spec: &profile.Spec{OS: p.OS},
		Storage: c.URL(), StorageClient: c.storage.Client, Disks: anyDisks(),
	}
	// (no profile has a name with a blank)
	key := strings.Join([]string{"install", p.OS, providerType, arch}, " ")
	for again := false; ; again = true {
		file := c.file(key)
		t, at, err := file.get(ctx, c, "what an install of "+p.OS+" takes", func(ctx context.Context) (text, error) {
			err := in.CheckStorage(ctx)
			if errors.Is(err, install.ErrNotCovered) {
				return text{problem: err}, nil
			}
			return text{}, err
		})
		switch {
		case at.IsZero():
			return err
		case t.problem == nil, again, c.now().Before(at.Add(c.retry)):
			return t.problem
		}
		c.forget(key, file)
	}
}

// forget drops the kept file of a name, unless another took its place.
func (c *Cache) forget(name string, file *kept[text]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files[name] == file {
		delete(c.files, name)
		c.asked = slices.DeleteFunc(c.asked, func(n string) bool { return n == name })
	}
}
