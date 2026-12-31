// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"

	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// TestCheckStorage: what the storage lacks for an install, for how long meshi keeps that,
// and what it says while the storage does not answer.
func TestCheckStorage(t *testing.T) {
	const installer, amd64, arm64 = "/install/capabilities.json", "/os/talos-1.15/amd64/manifest.json", "/os/talos-1.15/arm64/manifest.json"
	st := osprofiletest.New()
	c, ck := newCache(t, st)
	talos := &profile.Profile{OS: "talos-1.15"}
	check := func(what string, p *profile.Profile, arch string, is error) {
		t.Helper()
		if err := CheckStorage(t.Context(), c, p, "hetzner-robot", arch); !errors.Is(err, is) || is == nil && err != nil {
			t.Errorf("%s: %v, want %v", what, err, is)
		}
	}
	check("a version that is there", talos, "amd64", nil)
	check("a version that is not", &profile.Profile{OS: "talos-9.99"}, "", install.ErrNotInStorage)
	check("another system", &profile.Profile{OS: "debian-13"}, "", nil)

	// what is there is kept as the profiles are
	manifest := st.File(amd64)
	st.Remove(amd64)
	ck.forward(RefreshInterval - time.Second)
	check("within the interval", talos, "amd64", nil)
	if n := st.Requests(amd64); n != 1 {
		t.Errorf("%d requests within the interval, want 1", n)
	}
	check("one of two architectures", talos, "", nil)
	ck.forward(time.Second)
	check("after the interval", talos, "amd64", install.ErrNotInStorage)
	check("the other architecture", talos, "arm64", nil)

	// what is missing, for less long
	st.Set(amd64, manifest)
	ck.forward(RetryInterval - time.Second)
	check("published right after", talos, "amd64", install.ErrNotInStorage)
	ck.forward(time.Second)
	check("published a minute ago", talos, "amd64", nil)

	// a storage that does not answer is no word against the profile, and what it said counts
	st.Fail(http.StatusBadGateway)
	check("never asked", talos, "riscv64", ErrStorage)
	ck.forward(RefreshInterval)
	check("asked before", talos, "arm64", nil)
	st.Fail(0)
	st.Set(installer, `{"format": 1, "features": ["exact-disks"]}`)
	ck.forward(RefreshInterval)
	if err := CheckStorage(t.Context(), c, talos, "hetzner-robot", "arm64"); !errors.Is(err, install.ErrNotCovered) || errors.Is(err, install.ErrNotInStorage) {
		t.Errorf("an old installer: %v", err)
	}
}
