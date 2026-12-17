// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package osprofile

import (
	"errors"

	"github.com/ofzhur/ump/pkg/profile"
)

// errTalos is why meshi lists Talos profiles and takes none.
var errTalos = errors.New("meshi does not install Talos yet")

// checkInstalled refuses an OS that ump knows and meshi does not install.
// It is the one place that says so: the list of the published profiles,
// the view of one and the check of a profile of your own all ask it, and
// before ump's own checks, which would speak of what Talos has instead of
// users and layouts.
func checkInstalled(os string) error {
	if profile.Family(os) == "talos" {
		return errTalos
	}
	return nil
}
