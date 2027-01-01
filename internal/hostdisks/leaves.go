// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"slices"

	"github.com/ofzhur/ump/pkg/disks"
)

// LeavesData says whether an install by a decision would leave something on
// a server's disks: a disk that it does not write to does not look empty.
// Such disks are those that the decision leaves alone, and always a volume of
// the provider's, a USB disk and a read-only disk, of which neither the word
// Blank (ump's Survey.Word) nor the condition DisksFree says anything. dec is
// nil for the install that erases a server whose disks look empty.
//
// It says so as well where nobody can tell: for a disk that could not be read,
// something of which nobody knows the disk while a disk is left, more disks
// than a look lists, and a decision that does not fit the look.
func LeavesData(s *disks.Survey, dec *disks.Decision) bool {
	if s == nil || s.TooMany > 0 {
		return true
	}
	if dec == nil {
		if dec, _ = s.Decide(disks.Wish{Way: disks.WayErase}); dec == nil {
			return true
		}
	}
	targets, _ := dec.Targets(s, nil)
	if targets == nil {
		return true
	}
	writes := map[string]bool{}
	for _, t := range slices.Concat(targets.System, targets.Erase) {
		writes[t.Key] = true
	}
	left := false
	for i := range s.Disks {
		switch d := &s.Disks[i]; {
		case writes[d.Key]:
		case d.Word != disks.Blank:
			return true
		default:
			left = true
		}
	}
	return left && slices.ContainsFunc(s.Things, func(t disks.Thing) bool { return t.Role != disks.RoleEmpty && Nowhere(s, t) })
}

// Nowhere says of a thing that nobody can tell on which disk it lies.
func Nowhere(s *disks.Survey, t disks.Thing) bool {
	seen := map[string]bool{}
	for on := slices.Clone(t.On); len(on) > 0; {
		key := on[0]
		on = on[1:]
		if seen[key] {
			continue
		}
		seen[key] = true
		if slices.ContainsFunc(s.Disks, func(d disks.Disk) bool { return d.Key == key }) {
			return false
		}
		if i := slices.IndexFunc(s.Things, func(o disks.Thing) bool { return o.Key == key }); i >= 0 {
			on = append(on, s.Things[i].On...)
		}
	}
	return true
}
