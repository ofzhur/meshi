// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"errors"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AcquisitionSpec says whether meshi examines an account's hosts before
// they are Available.
//
// +kubebuilder:validation:XValidation:rule="!has(self.rescue) || !has(self.rescue.required) || !self.rescue.required || (has(self.enabled) && self.enabled)",message="rescue.required needs enabled: a host is acquired before it is Available"
type AcquisitionSpec struct {
	// Enabled has each host of the account examined before it is Available:
	// meshi logs in to it over SSH, with the settings of Inspection, reads
	// its hardware and the health of its disks (read-only commands) and
	// compares it with what the provider says. It looks at what is on the
	// disks as well. Hosts that are Available when it is turned on stay
	// Available; the others wait. To the servers that are there then meshi
	// logs in only when somebody asks for it (status.acquisition.arrival of
	// the host), to those that come later by itself (with rescue.newServers
	// only to those that may be new). Off: a host is Available once its
	// details were read.
	// +optional
	Enabled bool `json:"enabled,omitempty"`

	// Rescue says whether a host is Available only while its server waits in
	// the ISP's rescue system, and which host key of that system meshi
	// trusts. Absent: nobody answered yet, and nothing of it holds.
	// +optional
	Rescue *RescueSpec `json:"rescue,omitempty"`
}

// AccountAcquisitionStatus is where an account's acquisition is.
type AccountAcquisitionStatus struct {
	// EnabledSince is when a sync first found acquisition on and brought
	// every listed host in line with it; from then on a host without an
	// acquisition waits for one. Absent while acquisition is off.
	// +optional
	EnabledSince *metav1.Time `json:"enabledSince,omitempty"`

	// Known is the list of the servers that the account ever had since meshi
	// was to take its new ones (rescue.newServers): it says which server is
	// new. Absent while that setting is off.
	// +optional
	Known *KnownServers `json:"known,omitempty"`
}

// Reasons of the Acquired condition of a MeshiHost. With the first four
// it is True: acquisition does not keep the host from being Available.
// With the others it is False, and the host stays Pending.
const (
	// AcquiredNotRequired: the account's acquisition is off.
	AcquiredNotRequired = "NotRequired"
	// AcquiredGrandfathered: the host was Available when the account's
	// acquisition was turned on.
	AcquiredGrandfathered = "Grandfathered"
	// AcquiredAcquired: an acquisition went through and no check failed.
	AcquiredAcquired = "Acquired"
	// AcquiredOverridden: a person accepted the host as it is.
	AcquiredOverridden = "Overridden"

	// AcquiredWaiting: no acquisition has ended yet.
	AcquiredWaiting = "Waiting"
	// AcquiredInProgress: an acquisition runs.
	AcquiredInProgress = "InProgress"
	// AcquiredFailed: the last acquisition ended before it could say
	// anything of the host.
	AcquiredFailed = "Failed"
	// AcquiredRuledOut: the last acquisition found something wrong with
	// the host.
	AcquiredRuledOut = "RuledOut"
)

// What HostAcquisition.Arrival says.
const (
	// ArrivalBefore: the server was there when a sync first found its
	// account's acquisition on, or it is, or was, somebody's.
	ArrivalBefore = "Before"
	// ArrivalNew: the server came since, to an account that has meshi take its
	// new servers (newservers.go).
	ArrivalNew = "New"
)

// Results of an acquisition (HostAcquisition.Result).
const (
	AcquisitionAcquired = "Acquired"
	AcquisitionRuledOut = "RuledOut"
	AcquisitionFailed   = "Failed"
)

// Where an acquisition reads the hardware (HostAcquisition.Via).
const (
	// AcquiredViaRunning: in the system the server runs (acquire).
	AcquiredViaRunning = "running"
	// AcquiredViaRescue: in the provider's rescue system
	// (acquire-rescue, or acquire of a server that waits there).
	AcquiredViaRescue = "rescue"
)

// The checks of an acquisition (AcquisitionCheck.Name).
const (
	// CheckDiskHealth: no disk's own health check says it fails.
	CheckDiskHealth = "diskHealth"
	// CheckDiskCount: the server has the disks the provider names.
	CheckDiskCount = "diskCount"
	// CheckMemory: the server has the memory the provider names.
	CheckMemory = "memory"
)

// Results of a check (AcquisitionCheck.Result).
const (
	CheckPassed     = "passed"
	CheckFailed     = "failed"
	CheckNotChecked = "notChecked"
)

// MaxAcquisitionNote is the longest note of an accept, in bytes.
const MaxAcquisitionNote = 256

// HostAcquisition is the record of a host's acquisitions: what the
// provider says the server has, how the last acquisition ended, and who
// accepted the host without one. It stays when the account's acquisition
// is turned off; the Acquired condition says what holds now.
type HostAcquisition struct {
	// Arrival is Before for a server that was there when a sync first found
	// the account's acquisition on: something may run on it that nobody told
	// meshi of, so meshi logs in to it only when somebody asks for that. It
	// stays, also when the acquisition is turned off. New: the server came since,
	// to an account that has meshi take its new servers (rescue.newServers), and
	// nothing says that anybody uses it. It becomes Before, for good, as soon as
	// something does: it cannot prove that it is new, it has more than a fresh
	// system, somebody took it, or an install wrote to it. In an account with
	// that setting any other server that comes is Before too. Absent: the server
	// came later, or a meshi without this field had seen it.
	// +kubebuilder:validation:Enum=Before;New
	// +optional
	Arrival string `json:"arrival,omitempty"`
	// ArrivalMessage says why meshi leaves a server to a person that came while
	// the account had it take new ones, in a few words without a full stop.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	ArrivalMessage string `json:"arrivalMessage,omitempty"`

	// Expected is the hardware the provider names: its memory and its
	// disks, as the provider's catalog or API has them, never mixed with
	// what an inspection found. Every refresh writes it.
	// +optional
	Expected *HostHardware `json:"expected,omitempty"`

	// Result is how the last acquisition that ended went: Acquired,
	// RuledOut or Failed.
	// +kubebuilder:validation:Enum=Acquired;RuledOut;Failed
	// +optional
	Result string `json:"result,omitempty"`
	// Message says why.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`
	// OperationID is the operation request's ID of that acquisition.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	OperationID string `json:"operationID,omitempty"`
	// Via is where that acquisition read the hardware, or was to: running
	// (the system the server runs, acquire) or rescue (the provider's
	// rescue system: acquire-rescue, or acquire while the server waits
	// there).
	// +kubebuilder:validation:Enum=running;rescue
	// +optional
	Via string `json:"via,omitempty"`
	// By is who asked for it; meshi for its own.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// At is when it ended.
	// +optional
	At *metav1.Time `json:"at,omitempty"`

	// Checks are the checks of the last acquisition that logged in.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	Checks []AcquisitionCheck `json:"checks,omitempty"`

	// AcquiredAt is when an acquisition last found the host in order.
	// +optional
	AcquiredAt *metav1.Time `json:"acquiredAt,omitempty"`
	// FailedAt is when an acquisition last failed; meshi tries again by
	// itself an hour later, but not on a server whose Arrival is Before.
	// +optional
	FailedAt *metav1.Time `json:"failedAt,omitempty"`
	// GrandfatheredAt is when the host stayed Available as the account's
	// acquisition was turned on.
	// +optional
	GrandfatheredAt *metav1.Time `json:"grandfatheredAt,omitempty"`
	// Override is who last accepted the host as it is, and why.
	// +optional
	Override *AcquisitionOverride `json:"override,omitempty"`
}

// AcquisitionCheck is one check of an acquisition. A host is ruled out
// only by a check that failed.
type AcquisitionCheck struct {
	// Name is what was checked: diskHealth, diskCount or memory; later
	// releases may add checks.
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z][A-Za-z0-9]*$`
	Name string `json:"name"`
	// Result is passed, failed, or notChecked when the server or the
	// provider did not say enough.
	// +kubebuilder:validation:Enum=passed;failed;notChecked
	Result string `json:"result"`
	// Message names what was found and what was expected.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`
}

// AcquisitionOverride is a person's decision to take a host as it is.
type AcquisitionOverride struct {
	// By is who accepted the host.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// At is when.
	At metav1.Time `json:"at"`
	// Note says why.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Note string `json:"note,omitempty"`
}

// AcquisitionEnabled says whether an account's hosts are examined before
// they are Available.
func AcquisitionEnabled(a *MeshiAccount) bool {
	return a.Spec.Acquisition != nil && a.Spec.Acquisition.Enabled
}

// AcquiredCondition is a host's Acquired condition; nil without one (a
// host no sync has seen since meshi has acquisitions).
func AcquiredCondition(h *MeshiHost) *metav1.Condition {
	return meta.FindStatusCondition(h.Status.Conditions, ConditionAcquired)
}

// AwaitsAcquisition says whether acquisition keeps a host from being
// Available: its Acquired condition is there and False.
func AwaitsAcquisition(h *MeshiHost) bool {
	c := AcquiredCondition(h)
	return c != nil && c.Status == metav1.ConditionFalse
}

// WasThereBefore says whether a host's server was there when its account's
// acquisition was turned on, or is somebody's (HostAcquisition.Arrival).
func WasThereBefore(h *MeshiHost) bool {
	return h.Status.Acquisition != nil && h.Status.Acquisition.Arrival == ArrivalBefore
}

// LookedAt says whether meshi read a host's hardware on the server itself
// yet: with an inspection, or with an acquisition that went through.
func LookedAt(h *MeshiHost) bool {
	return h.Status.Hardware != nil && h.Status.Hardware.Source == HardwareSourceSSH
}

// Acceptable says whether an accept changes anything for a host: its
// Acquired condition is Waiting, Failed or RuledOut.
func Acceptable(h *MeshiHost) bool {
	if !AwaitsAcquisition(h) {
		return false
	}
	switch AcquiredCondition(h).Reason {
	case AcquiredWaiting, AcquiredFailed, AcquiredRuledOut:
		return true
	}
	return false
}

// AcquisitionState says in a few words where a host's acquisition is,
// for messages.
func AcquisitionState(h *MeshiHost) string {
	c := AcquiredCondition(h)
	if c == nil {
		return "its account's acquisition is off"
	}
	switch c.Reason {
	case AcquiredNotRequired:
		return "its account's acquisition is off"
	case AcquiredGrandfathered:
		return "it was Available when acquisition was turned on"
	case AcquiredAcquired:
		return "it is acquired"
	case AcquiredOverridden:
		return "it is accepted already"
	case AcquiredWaiting:
		return "it waits for its acquisition"
	case AcquiredInProgress:
		return "an acquisition runs"
	case AcquiredFailed:
		return "its acquisition failed"
	case AcquiredRuledOut:
		return "it is ruled out"
	}
	return "its acquisition is " + c.Reason
}

// RescueProblem says what a host or its account lacks for an
// acquire-rescue: the account's SSH key, which the rescue system is armed
// with; on Hetzner Cloud, the leave to trust the first host key the
// rescue system shows; an IPv4 address. "" when nothing. What the account's
// provider can do is not looked at (ActionInfo.Capabilities).
func RescueProblem(h *MeshiHost, acct *MeshiAccount) string {
	in := acct.Spec.Inspection
	switch {
	case in == nil || in.SSHKeyRef == nil:
		return "acquire-rescue needs the account's SSH key: meshi arms the rescue system with it; a password does not open one"
	case acct.Spec.Type == ProviderHetznerCloud && !TrustsFirstHostKey(acct):
		return newHostKeyProblem
	case h.Status.Addresses.IPv4 == "":
		return "acquire-rescue needs an IPv4 address to reach the rescue system at, and the server has none"
	}
	return ""
}

// newHostKeyProblem is why meshi does not enter the rescue system of a
// Hetzner Cloud account that does not trust the first host key it shows
// (TrustsFirstHostKey). It names the setting that does only that, as the
// UI's checkbox does and as the field; spec.inspection.passwordToNewHostKey
// allows it too, but lets the account's password go to such a key as well.
const newHostKeyProblem = `Hetzner Cloud reports no host key for its rescue system: turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`

// CheckAcquisitionNote checks the note of an accept and returns it
// trimmed: text of 1 to MaxAcquisitionNote bytes.
func CheckAcquisitionNote(v string) (string, error) {
	note := strings.TrimSpace(v)
	switch {
	case note == "":
		return "", errors.New("say why the host is accepted")
	case len(note) > MaxAcquisitionNote:
		return "", errors.New("is longer than 256 bytes")
	}
	return note, nil
}
