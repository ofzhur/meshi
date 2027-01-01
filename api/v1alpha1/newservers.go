// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// This file holds what a new server is (docs/design.md, "New servers"): one that
// came to an account which has meshi take those (spec.acquisition.rescue.
// newServers), and that meshi moves into the ISP's rescue system by itself. Which
// server is one, and when it is moved, is the controller's (internal/controller/
// known_servers.go, new_servers.go).

// The limits of the list of an account's servers (KnownServers).
const (
	// MaxKnownServers is how many servers it keeps. An account that had more has
	// no new servers any more.
	MaxKnownServers = 2000
	// MaxKnownID is the longest number of a server that it keeps, in bytes.
	MaxKnownID = 32
	// MaxNewServers is how many servers may come at once and be new. More are a
	// listing that is about something else, as another account's.
	MaxNewServers = 25
	// KnownClosesAfter is how long a listing has to stay the same before a
	// server that comes after it is new.
	KnownClosesAfter = 10 * time.Minute
	// KnownHolds is how long after the last good sync a server that comes may
	// still be new.
	KnownHolds = 7 * 24 * time.Hour
)

// PolicyNewServers is the id of the account's rule for new servers
// (DiskDecision.Policy).
const PolicyNewServers = "newServers"

// MaxArrivalMessage is the longest HostAcquisition.ArrivalMessage, in bytes (the
// CRD's limit is in characters).
const MaxArrivalMessage = 512

// KnownServers is the list of the servers that an account ever had since meshi was
// to take its new ones. It is open at first: every server that is there or comes
// was there before. The second of two complete listings with the same servers, ten
// minutes apart, closes it, and a server that comes after that and is not in it may
// be new. It is begun anew when the setting is turned on, and with other
// credentials. Its servers are only ever added to, before their hosts say what they
// are.
type KnownServers struct {
	// Secret is the credentials' Secret that the list is of: its UID and its
	// version.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	Secret string `json:"secret,omitempty"`
	// IDs are the ISP's numbers of the servers, sorted.
	// +kubebuilder:validation:MaxItems=2000
	// +kubebuilder:validation:items:MaxLength=32
	// +listType=atomic
	// +optional
	IDs []string `json:"ids,omitempty"`
	// Listing is a hash of the servers that the last listing had, while the
	// list is open; empty after one that was not complete or had none.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Listing string `json:"listing,omitempty"`
	// SeenAt is when a listing had these servers first, while the list is
	// open.
	// +optional
	SeenAt *metav1.Time `json:"seenAt,omitempty"`
	// ClosedAt is when the list was closed: a server is new only where it was
	// made since. Absent while it is open.
	// +optional
	ClosedAt *metav1.Time `json:"closedAt,omitempty"`
	// Message says why no server that comes to the account is new at the moment,
	// though the list is closed.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Message string `json:"message,omitempty"`
}

// AsksForNewServers says whether an account's setting is that meshi takes its new
// servers (rescue.newServers), whatever else keeps meshi from it.
func AsksForNewServers(a *MeshiAccount) bool {
	return RescueRequired(a) && a.Spec.Acquisition.Rescue.NewServers
}

// KnownOf is the list of an account's servers; nil without one.
func KnownOf(a *MeshiAccount) *KnownServers {
	if a.Status.Acquisition == nil {
		return nil
	}
	return a.Status.Acquisition.Known
}

// CameNew says whether a host's server came new to its account and nobody has used
// it since, as far as meshi knows (HostAcquisition.Arrival).
func CameNew(h *MeshiHost) bool {
	return h.Status.Acquisition != nil && h.Status.Acquisition.Arrival == ArrivalNew
}

// ArrivalLeft is why meshi left a server to a person that came while the account
// had it take new ones; "" for any other.
func ArrivalLeft(h *MeshiHost) string {
	if !WasThereBefore(h) {
		return ""
	}
	return h.Status.Acquisition.ArrivalMessage
}

// IsNewServerMove says whether a request, or an operation, is a move of a new
// server that meshi asked for by itself.
func IsNewServerMove(action, requestedBy, reason string) bool {
	return IsOwnMove(action, requestedBy) && reason == ReasonNewServer
}

// TakesNew says whether a move of meshi's own of a new server is asked for on a
// host, or under way there forward.
func TakesNew(h *MeshiHost) bool {
	reason, own := ownMove(h)
	return own && reason == ReasonNewServer
}

// DecidedByRule says whether a decision about the disks is that of the account's
// rule for new servers.
func DecidedByRule(d *DiskDecision) bool {
	return d != nil && d.Source == DecisionByPolicy && d.Policy == PolicyNewServers
}

// TakenFromRule says whether a decision about the disks was that of the account's
// rule for new servers before the machine of a cluster made it its own: still nobody
// decided. A machine decides nothing itself: the only other decision under its name is
// the one for empty disks, which its install makes without a look.
func TakenFromRule(d *DiskDecision) bool {
	return d != nil && d.Source == DecisionByPerson && ForMachine(d.By) && d.Survey != ""
}
