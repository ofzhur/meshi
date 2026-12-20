// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ConditionDisksFree (MeshiHost): its disks may be written, and somebody
// else may be given the server. The host controller writes it from the
// host's MeshiHostDisks.
const ConditionDisksFree = "DisksFree"

// Reasons of the DisksFree condition of a MeshiHost.
const (
	// DisksFreeBlank (True): the disks look empty, and nobody decided.
	DisksFreeBlank = "Blank"
	// DisksFreeFreed (True): a person said that the disks may be erased,
	// by others too.
	DisksFreeFreed = "Freed"
	// DisksFreeUndecided (False): there is something on the disks and
	// nobody decided, or the decision cannot be read.
	DisksFreeUndecided = "Undecided"
	// DisksFreeDecided (False): a person decided for an installation of
	// their own.
	DisksFreeDecided = "Decided"
	// DisksFreeChanged (False): a look since the decision showed something
	// that it does not cover.
	DisksFreeChanged = "Changed"
	// DisksFreeRunOut (False): the decision is older than 30 days.
	DisksFreeRunOut = "RunOut"
	// DisksFreeNotLooked (Unknown): meshi has not read the disks.
	DisksFreeNotLooked = "NotLooked"
)

// DecisionLife is how long a decision that loses something known holds.
const DecisionLife = 30 * 24 * time.Hour

// DisksGated says whether a host waits for a decision about its disks:
// its status.disks.gate is set and its DisksFree condition is not True.
func DisksGated(h *MeshiHost) bool {
	return h.Status.Disks != nil && h.Status.Disks.Gate && !meta.IsStatusConditionTrue(h.Status.Conditions, ConditionDisksFree)
}

// DisksFreeCondition is a host's DisksFree condition; nil without one.
func DisksFreeCondition(h *MeshiHost) *metav1.Condition {
	return meta.FindStatusCondition(h.Status.Conditions, ConditionDisksFree)
}

// WaitsForDecision says whether somebody is to decide what happens to a
// host's disks: its DisksFree condition says Undecided, Changed or RunOut,
// and the host is neither claimed, left alone nor archived.
func WaitsForDecision(h *MeshiHost) bool {
	c := DisksFreeCondition(h)
	if c == nil || h.Spec.ConsumerRef != nil || LeftAlone(h) || h.Spec.Archive != nil {
		return false
	}
	switch c.Reason {
	case DisksFreeUndecided, DisksFreeChanged, DisksFreeRunOut:
		return true
	}
	return false
}
