// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"slices"

	"github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds what an install for the machine of a cluster asks of a decision about
// the disks, which both the choice of a host and the install itself go by.

// ServersOwn says whether a disk is the server's own: a volume of the provider, a USB
// disk and a read-only one are never a cluster's.
func ServersOwn(d *disks.Disk) bool {
	return !d.ReadOnly && d.Kind != disks.DiskVolume && d.Kind != disks.DiskUSB
}

// ErasesOthers says whether a decision has an install write to a disk that is not the
// server's own. Nobody would clear that one once the cluster gives the server back. dec
// is nil for the install that erases a server whose disks look empty: it takes the
// server's own disks only.
func ErasesOthers(s *disks.Survey, dec *disks.Decision) bool {
	if s == nil || dec == nil {
		return false
	}
	targets, _ := dec.Targets(s, nil)
	if targets == nil {
		return false // (LeavesData says so of a decision that does not fit the look)
	}
	return slices.ContainsFunc(slices.Concat(targets.System, targets.Erase), func(t disks.Target) bool {
		i := slices.IndexFunc(s.Disks, func(d disks.Disk) bool { return d.Key == t.Key })
		return i < 0 || !ServersOwn(&s.Disks[i])
	})
}

// ForEmpty says whether a stored decision is the one that an install makes by itself, on
// the request of by, for a server whose disks look empty: erase them, and only while they
// are empty.
func ForEmpty(kept *v1alpha1.DiskDecision, by string) bool {
	if kept == nil || kept.Source != v1alpha1.DecisionByPerson || kept.By != by {
		return false
	}
	dec, err := ReadDecision(kept)
	return err == nil && dec.Allow == disks.AllowBlank && dec.Way == disks.WayErase
}
