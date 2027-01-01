// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"slices"
	"time"

	"github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// NothingToLose says whether a person decided that everything which the system
// on the server's disks may still have to write can go, so that it may be cut
// off: a decision to erase the disks that holds now, and that was made from
// what the last look found and leaves no data on any of them; or one that
// allows whatever is on them. One that was made without a look and holds for
// empty disks or an old system only does not count, as nobody knows whether
// that is what is there. Neither do disks that looked empty, with a decision
// about them or without, nor a look from before an install: a system that runs
// there was not seen. Nor does the decision of the account's rule for new servers,
// a machine's or not (ByRule): nobody said that such a server may be cut off, and one
// that ignores the shutdown may be in use since.
func NothingToLose(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, now time.Time) bool {
	if d == nil || d.Spec.Decision == nil || ByRule(h, d.Spec.Decision) {
		return false
	}
	dec, err := ReadDecision(d.Spec.Decision)
	if err != nil || dec.Way != disks.WayErase {
		return false
	}
	v := Free(h, d, now)
	if v.State != v1alpha1.DecisionDecided && v.State != v1alpha1.DecisionFree {
		return false // it ran out, or the disks changed since
	}
	switch dec.Allow {
	case disks.AllowAnything:
		return true
	case disks.AllowListed:
		return v.Reason != v1alpha1.DisksFreeNotLooked && !StaleLook(h, d) && len(dec.Gone) > 0 && !slices.ContainsFunc(dec.Stays, holdsData)
	}
	return false
}
