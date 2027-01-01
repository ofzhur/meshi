// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// This file holds how a claimed host is given back (docs/hosts.md, "Giving a
// claimed host back"): the order, which the claim's machine or a person writes to
// spec.giveBack, and the answer, which meshi's host controller writes to
// status.giveBack.

// FinalizerClaimed is on every host that is claimed (spec.consumerRef). A deleted
// host stays until its server was given back: its record of what is to be erased
// would go with it, and nobody would know of the system that still runs there.
const FinalizerClaimed = Domain + "/claimed"

// GiveBackDisks says what happens to the disks of a server that is given back.
//
// +kubebuilder:validation:Enum=Erase;Keep
type GiveBackDisks string

const (
	// GiveBackErase erases the disks that status.claimed of the host's
	// MeshiHostDisks names, and none else.
	GiveBackErase GiveBackDisks = "Erase"
	// GiveBackKeep changes nothing on the disks: the server is switched off.
	GiveBackKeep GiveBackDisks = "Keep"
)

// HostGiveBack is the order to give a claimed host back.
type HostGiveBack struct {
	// Disks is Erase (what the cluster left on the disks is erased, and the host
	// can be used again) or Keep (the server is switched off, nothing on its disks
	// changes, and the host is Held for a person). It cannot be changed any more.
	// +required
	Disks GiveBackDisks `json:"disks"`
	// By is who ordered it, as the history and the audit log are to name them.
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[^\x00-\x1f\x7f-\x9f]*$`
	// +optional
	By string `json:"by,omitempty"`
	// At is when.
	// +optional
	At *metav1.Time `json:"at,omitempty"`
	// Provisioned says that the cluster's system ran on the server. It matters
	// only where the record of the disks is lost (status.claimed of the host's
	// MeshiHostDisks): the server is switched off then, whatever runs on it.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`
	// ThenHold, when set, has the host end Held with this note, also when the
	// disks were erased: text without control characters. What meshi knows of the
	// disks stands before it, and is cut where there is no room for both.
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[^\x00-\x1f\x7f-\x9f]*$`
	// +optional
	ThenHold string `json:"thenHold,omitempty"`
	// GiveUp has meshi stop trying, for a server that cannot be erased or
	// switched off: the claim ends, and the host is Held with what is known of
	// its disks. Only a person sets it.
	// +optional
	GiveUp bool `json:"giveUp,omitempty"`
}

// GiveBackState says how far a server is on its way back.
type GiveBackState string

const (
	// GiveBackStopping: the old system may still run, or start again.
	GiveBackStopping GiveBackState = "Stopping"
	// GiveBackErasing: the old system cannot start any more, and the disks are
	// being erased.
	GiveBackErasing GiveBackState = "Erasing"
	// GiveBackWaiting: meshi does nothing with the server now; message says what it
	// waits for, and nextAt when meshi tries again. Whether the old system has
	// stopped is in stoppedAt.
	GiveBackWaiting GiveBackState = "Waiting"
	// GiveBackEnded: the claim is gone; message says how it ended.
	GiveBackEnded GiveBackState = "Ended"
)

// MaxGiveBackMessage is the longest message of a HostGiveBackStatus, in bytes
// (the CRD's limit is in characters).
const MaxGiveBackMessage = 1024

// HostGiveBackStatus says how the give-back of a host goes, or how the last one
// ended.
type HostGiveBackStatus struct {
	// Consumer is the object whose claim it is about.
	Consumer HostConsumer `json:"consumer"`
	// State is Stopping (the old system may still run), Erasing (it cannot start
	// any more), Waiting (meshi does nothing with the server until the next try, or
	// until what message says; stoppedAt says whether the old system has stopped) or
	// Ended.
	// The CRD checks its form, not a list, so that a later release may add one.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z]*$`
	State GiveBackState `json:"state"`
	// StoppedAt is since when it is sure that the cluster's system does not run
	// and does not start by itself: its disks cannot start any more, the provider
	// says that the server is off, the provider's listing has lost the server, or
	// the give-back ended. It is written once: until the disks are erased, a later
	// try may start that system again for some minutes, where the rescue system
	// does not start.
	// +optional
	StoppedAt *metav1.Time `json:"stoppedAt,omitempty"`
	// Tries is how many tries failed.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Tries int32 `json:"tries,omitempty"`
	// NextAt is when meshi tries again, after a try that failed.
	// +optional
	NextAt *metav1.Time `json:"nextAt,omitempty"`
	// Done and Total are the bytes of the disks that were erased, and all of
	// them, as the last look at the erase found it.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Done int64 `json:"done,omitempty"`
	// +kubebuilder:validation:Minimum=0
	// +optional
	Total int64 `json:"total,omitempty"`
	// Message says what it waits for, why the last try failed, or how it ended.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`
}

// GivingBack says whether a host is being given back.
func GivingBack(h *MeshiHost) bool { return h.Spec.GiveBack != nil && h.Spec.ConsumerRef != nil }

// Percent is how much of the disks was erased, rounded down; false where nothing
// is known of it.
func (st *HostGiveBackStatus) Percent() (int, bool) {
	if st == nil || st.Total <= 0 || st.Done < 0 {
		return 0, false
	}
	return int(min(float64(st.Done)/float64(st.Total), 1) * 100), true
}

// GiveBackSays says how far the give-back of a host is, in a sentence without its
// full stop that calls the server it.
func GiveBackSays(h *MeshiHost) string {
	st := h.Status.GiveBack
	switch {
	case !GivingBack(h):
		return "its claim has ended"
	case st == nil || st.State == GiveBackEnded:
		return "it is about to begin"
	}
	switch st.State {
	case GiveBackErasing:
		if n, ok := st.Percent(); ok {
			return fmt.Sprintf("its disks are being erased, %d %%", n)
		}
		return "its disks are being erased"
	case GiveBackWaiting:
		if st.NextAt != nil {
			return fmt.Sprintf("the last try failed, and the next one is at %s: %s", st.NextAt.UTC().Format("15:04 MST"), st.Message)
		}
		return "it waits: " + st.Message
	}
	if st.Message != "" {
		return "the cluster's system on it is being stopped: " + st.Message
	}
	return "the cluster's system on it is being stopped"
}

// giveBackRefuses are the actions that nobody runs on a host from the order to give
// it back on: what starts its server would start the system that is to go. What
// claimed hosts never take is refused anyway (ActionInfo.Unclaimed, ClaimedRefusal).
var giveBackRefuses = map[string]bool{ActionPowerOn: true, ActionReboot: true, ActionReset: true}

// GiveBackRefusal says why an action does not run on a host that is being given back,
// and how far that is; "" where it does.
func GiveBackRefusal(h *MeshiHost, action string) string {
	if !GivingBack(h) || !giveBackRefuses[action] {
		return ""
	}
	return fmt.Sprintf("%s is being given back, and %s would start the cluster's system on it again: %s", Title(h), action, GiveBackSays(h))
}

// GiveBackCannotBeCancelled says why nobody cancels the give-back of a host, and
// what a person does instead.
func GiveBackCannotBeCancelled(h *MeshiHost) string {
	return fmt.Sprintf("the give-back of %s cannot be cancelled, as a part of its disks may be erased already; "+
		"to end one that does not get through, set spec.giveBack.giveUp (docs/hosts.md): %s", Title(h), GiveBackSays(h))
}

// NewGiveBack is the status of a give-back that begins.
func NewGiveBack(consumer HostConsumer, message string) *HostGiveBackStatus {
	return &HostGiveBackStatus{Consumer: consumer, State: GiveBackStopping, Message: message}
}

// Stopped writes that the cluster's system does not run any more, once.
func (st *HostGiveBackStatus) Stopped(now time.Time) {
	if st.StoppedAt == nil {
		at := metav1.NewTime(now)
		st.StoppedAt = &at
	}
}
