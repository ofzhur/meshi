// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"errors"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The reasons of a hold (HostHold.Reason).
const (
	// HoldInUse: a person said that the server is in use, and nothing is
	// to be installed on it (the action hold).
	HoldInUse = "InUse"
	// HoldInstall: an install runs (the action install), or left the server
	// half written, or the server runs a system that was installed on it
	// outside a cluster. The hold of an install for a cluster stands beside
	// the claim, and goes once the install went through.
	HoldInstall = "Install"
	// HoldGivenBack: a cluster gave the server back, and its disks were not
	// erased, or whoever ordered that wanted it held (the action give-back). The
	// note says what is known of the disks.
	HoldGivenBack = "GivenBack"
)

// MaxHoldNote is the longest note of a hold: in bytes where a person writes it through
// the API, and in characters in the CRD.
const MaxHoldNote = 256

// The longest operation ID and name a hold keeps, in bytes (the CRD's
// limits are in characters).
const (
	MaxHoldOperationID = 64
	MaxHoldBy          = 256
)

// HostHold keeps a host as it is: while it is there, no cluster claims
// the host, nothing is installed on it, and meshi starts nothing on the
// server by itself. The hold of an install stops no other install.
type HostHold struct {
	// Reason is why the host is held: InUse (a person left the server
	// alone), Install (an install runs or did not finish, or the server
	// runs a system that was installed on it outside a cluster) or GivenBack
	// (a cluster gave it back, and note says what is known of its disks). The
	// CRD checks its form, not a list, so that a later release may add one.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z]*$`
	// +required
	Reason string `json:"reason"`
	// OperationID is the operation request's ID that took the hold; empty
	// for one set with kubectl.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	OperationID string `json:"operationID,omitempty"`
	// By is who holds it: the principal's name for a request of the API
	// ("user:alice", "token:admin"); empty for a hold set with kubectl
	// that names nobody.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// At is since when.
	// +optional
	At *metav1.Time `json:"at,omitempty"`
	// Note says why, in the words of whoever holds it: text without
	// control characters.
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[^\x00-\x1f\x7f-\x9f]*$`
	// +optional
	Note string `json:"note,omitempty"`
}

// IsHeld says whether a host is held (spec.hold).
func IsHeld(h *MeshiHost) bool { return h.Spec.Hold != nil }

// LeftAlone says whether somebody left a server alone, as it is in use. A
// host held after an install is not: meshi knows what runs on it. A reason
// that this version does not know counts as left alone.
func LeftAlone(h *MeshiHost) bool {
	return h.Spec.Hold != nil && h.Spec.Hold.Reason != HoldInstall
}

// Title is what people know a host by: its server's name at the
// provider, or the object's name where that is empty. The UI names hosts
// the same way.
func Title(h *MeshiHost) string {
	if n := h.Status.Provider.ServerName; n != "" {
		return n
	}
	return h.Name
}

// PersonText names who asked for something in a sentence: a user without
// the "user:" of the principal's name, every other principal as it is,
// "someone" for nobody.
func PersonText(by string) string {
	if by = strings.TrimPrefix(by, "user:"); by == "" {
		return "someone"
	}
	return by
}

// DayText is the UTC day of a time in a sentence: "17 Dec", with the year
// when it is not the year of now.
func DayText(at, now time.Time) string {
	at, now = at.UTC(), now.UTC()
	if at.Year() != now.Year() {
		return at.Format("2 Jan 2006")
	}
	return at.Format("2 Jan")
}

// AgoText says how long ago something happened, in a sentence: "2
// minutes ago", "on 17 Dec".
func AgoText(at, now time.Time) string {
	d := now.Sub(at)
	switch {
	case d < time.Minute:
		return "just now"
	case d < 2*time.Minute:
		return "a minute ago"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d/time.Minute))
	case d < 2*time.Hour:
		return "an hour ago"
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d/time.Hour))
	}
	return "on " + DayText(at, now)
}

// HeldText says who holds a host, since when and why, in a sentence
// without its full stop: "bob left ax41-05 alone on 17 Dec: it is in
// use"; "" for a host that is not held.
func HeldText(h *MeshiHost, now time.Time) string {
	hold := h.Spec.Hold
	if hold == nil {
		return ""
	}
	who, on, since := PersonText(hold.By), "", ""
	if hold.At != nil && !hold.At.IsZero() {
		day := DayText(hold.At.Time, now)
		on, since = " on "+day, " since "+day
	}
	switch hold.Reason {
	case HoldInUse:
		return fmt.Sprintf("%s left %s alone%s: it is in use", who, Title(h), on)
	case HoldInstall:
		return fmt.Sprintf("%s is held after an install by %s", Title(h), who)
	case HoldGivenBack:
		return fmt.Sprintf("%s was given back%s, and is held: %s", Title(h), on, hold.Note)
	}
	return fmt.Sprintf("%s is held by %s%s (%s)", Title(h), who, since, hold.Reason)
}

// HeldRefusal refuses what a held host does not take (its archive, its
// deletion and its account's): HeldText, and what helps.
func HeldRefusal(h *MeshiHost, now time.Time) string {
	if h.Spec.Hold != nil && h.Spec.Hold.Reason == HoldInUse {
		return HeldText(h, now) + ". Release it first"
	}
	return HeldText(h, now) + "; release it first"
}

// ClaimedRefusal refuses what nobody does with a host while a cluster has
// it (leaving it alone, releasing it, deciding about its disks): it names
// the cluster's object, and says how far its give-back is; "" for a host that
// nobody claimed.
func ClaimedRefusal(h *MeshiHost) string {
	c := h.Spec.ConsumerRef
	if c == nil {
		return ""
	}
	ns := c.Namespace
	if ns == "" {
		ns = h.Namespace
	}
	why := fmt.Sprintf("%s is claimed by %s %s/%s: what is on it is the cluster's", Title(h), strings.ToLower(c.Kind), ns, c.Name)
	if GivingBack(h) {
		why += "; it is being given back: " + GiveBackSays(h)
	}
	return why
}

// HoldProblem says why a host cannot be left alone as it is now: a
// cluster claimed it, or somebody holds it; "" when it can. An archived
// host takes no operation at all.
func HoldProblem(h *MeshiHost, now time.Time) string {
	if why := ClaimedRefusal(h); why != "" {
		return why
	}
	return HeldText(h, now)
}

// CheckHoldNote checks the note of a hold and returns it trimmed: at most
// MaxHoldNote bytes; it may be empty.
func CheckHoldNote(v string) (string, error) {
	note := strings.TrimSpace(v)
	if len(note) > MaxHoldNote {
		return "", errors.New("is longer than 256 bytes")
	}
	return note, nil
}
