// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// ActionInstall installs an operating system on a server through ump's
// installation library (parameters profile, profileSource, hostname,
// decision and networkFromConfig): only the disks the decision about them
// names are written, and the host is held afterwards (spec.hold, reason
// Install) until somebody releases it.
const ActionInstall = "install"

// The steps of install, in order; StepLeaveRescue, StepBootBack and
// StepRestoreHold are its cleanup steps. StepEnterProviderRescue to
// StepVerify are those of ump's installation library and carry their
// names.
const (
	// StepHold takes the hold for the operation: no cluster claims the
	// host while it installs.
	StepHold = "hold"
	// StepLook looks at the disks in the system that runs, before the
	// server is restarted.
	StepLook = "look"
	// StepEnterProviderRescue arms the provider's rescue system and resets
	// the server into it.
	StepEnterProviderRescue = "enter-provider-rescue"
	// StepLoadImage loads ump's rescue image there and jumps into it.
	StepLoadImage = "load-image"
	// StepWaitImage waits until ump's rescue system answers.
	StepWaitImage = "wait-image"
	// StepCheckDisks looks at the disks in ump's rescue system and compares
	// them with the decision about them.
	StepCheckDisks = "check-disks"
	// StepTakeDecision marks the decision as used by the operation: the
	// point from which it can no longer be taken back.
	StepTakeDecision = "take-decision"
	// StepRunInstaller runs the installer, which writes the disks.
	StepRunInstaller = "run-installer"
	// StepBootFromDisks tells the provider to start the server from its
	// disks.
	StepBootFromDisks = "boot-from-disks"
	// StepReboot reboots the server into the new system.
	StepReboot = "reboot"
	// StepVerify waits until the new system lets its administrator in.
	StepVerify = "verify"
	// StepLookAfter looks at the disks in the new system: what was to stay
	// is there.
	StepLookAfter = "look-after"
	// StepRestoreHold puts back the hold that was there before the
	// operation, or removes the operation's.
	StepRestoreHold = "restore-hold"
)

// The parameters of install.
const (
	// ParamProfile is the name of the OS profile: a published one, or a
	// MeshiOSProfile in the host's namespace (ParamProfileSource).
	ParamProfile = "profile"
	// ParamProfileSource says where the profile is: ProfilePublished (the
	// default) or ProfileOwn.
	ParamProfileSource = "profileSource"
	// ParamHostname is the new system's hostname.
	ParamHostname = "hostname"
	// ParamDecision is the hash of the decision about the disks that the
	// person saw; absent for a server that looks empty and that nobody
	// decided about.
	ParamDecision = "decision"
	// ParamNetworkFromConfig ("true") says that the network in the machine
	// configuration of an install of Talos is right as it is, also where it
	// does not name the server's address. The file itself is no parameter:
	// parameters are recorded, and it holds the cluster's secrets.
	ParamNetworkFromConfig = "networkFromConfig"
)

// The values of ParamProfileSource.
const (
	// ProfilePublished: a profile of the catalogue in ump's storage.
	ProfilePublished = "published"
	// ProfileOwn: a MeshiOSProfile in the host's namespace.
	ProfileOwn = "own"
)

// MaxHostname is the longest hostname of a new system: ump's rule.
const MaxHostname = 253

// hostnameLabel is one label of a hostname as ump takes it.
var hostnameLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// decisionHash is the form of a decision's hash.
var decisionHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// CheckProfileName checks the name of an OS profile: a DNS-1123
// subdomain of at most 253 characters.
func CheckProfileName(v string) (string, error) {
	if errs := validation.IsDNS1123Subdomain(v); len(errs) > 0 {
		return "", fmt.Errorf("%q is no profile name: lower-case letters, digits, hyphens and dots, at most 253 characters", truncateText(v, 64))
	}
	return v, nil
}

// CheckProfileSource checks where a profile is: published or own.
func CheckProfileSource(v string) (string, error) {
	if v != ProfilePublished && v != ProfileOwn {
		return "", fmt.Errorf("%q is neither %s nor %s", truncateText(v, 64), ProfilePublished, ProfileOwn)
	}
	return v, nil
}

// CheckHostname checks the hostname of a new system by ump's rule: labels
// of lower-case letters, digits and hyphens, 1 to 63 characters each that
// neither start nor end with a hyphen, joined by dots, at most 253
// characters in all, without a dot at the end.
func CheckHostname(v string) (string, error) {
	shown := truncateText(v, 64)
	switch {
	case v == "":
		return "", fmt.Errorf("is empty: give the new system's hostname")
	case len(v) > MaxHostname:
		return "", fmt.Errorf("is longer than %d characters", MaxHostname)
	}
	for _, label := range strings.Split(v, ".") {
		if !hostnameLabel.MatchString(label) {
			return "", fmt.Errorf("%q is no hostname: lower-case letters, digits and hyphens, with dots between labels", shown)
		}
	}
	return v, nil
}

// CheckDecisionHash checks the hash of a decision about the disks: 64
// lower-case hexadecimal digits.
func CheckDecisionHash(v string) (string, error) {
	if !decisionHash.MatchString(v) {
		return "", fmt.Errorf("%q is no hash of a decision: 64 lower-case hexadecimal digits", truncateText(v, 64))
	}
	return v, nil
}

// CheckNetworkFromConfig checks install's networkFromConfig: true, or
// nothing.
func CheckNetworkFromConfig(v string) (string, error) {
	if v != "true" {
		return "", fmt.Errorf("%q is not true: leave it out to have the network in the machine configuration checked", truncateText(v, 64))
	}
	return v, nil
}

// The keys of a host's install Secret (HostInstallSecretName).
const (
	// InstallSecretConfig is the machine configuration, byte for byte as it
	// was given.
	InstallSecretConfig = "machineConfig"
	// InstallSecretOperation is the ID of the one operation that the file is
	// for: meshi uses it for no other.
	InstallSecretOperation = "operation"
)

// HostInstallSecretName is the name of the Secret with the machine
// configuration of the install of Talos that waits or runs on a host:
// <host>-install. The name is fixed, so that whoever may change a host, but
// not read Secrets, cannot have meshi send another Secret of the namespace to
// the server.
func HostInstallSecretName(host string) string { return cutName(host + "-install") }

// ProfileSourceOf is where an install's profile is: its parameter, or
// ProfilePublished without one.
func ProfileSourceOf(params map[string]string) string {
	if s := params[ParamProfileSource]; s != "" {
		return s
	}
	return ProfilePublished
}

// InstallState is where an install recorded in status.installs is.
//
// +kubebuilder:validation:Enum=Running;Succeeded;Failed
type InstallState string

const (
	InstallRunning   InstallState = "Running"
	InstallSucceeded InstallState = "Succeeded"
	InstallFailed    InstallState = "Failed"
)

// MaxInstalls is how many installs status.installs keeps; the oldest go
// first, but for SystemInstall, which tells how to log in to the server.
const MaxInstalls = 10

// HostInstall is one install of an operating system on the server: what
// meshi installed, with which versions, who asked, and how it ended. It is
// meshi's record of what it installed, not a credential.
type HostInstall struct {
	// OperationID is the install's operation ID.
	// +kubebuilder:validation:MaxLength=64
	OperationID string `json:"operationID"`
	// Profile is the OS profile's name.
	// +kubebuilder:validation:MaxLength=253
	Profile string `json:"profile"`
	// ProfileSource is where the profile is: published or own.
	// +kubebuilder:validation:Enum=published;own
	ProfileSource string `json:"profileSource"`
	// Hostname is the new system's hostname.
	// +kubebuilder:validation:MaxLength=253
	Hostname string `json:"hostname"`
	// System is what the new system says it is ("Debian GNU/Linux 13");
	// empty until it answered.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	System string `json:"system,omitempty"`
	// Admin is the user meshi logs in as on the new system, with the
	// account's key only.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Admin string `json:"admin,omitempty"`
	// RescueVersion is the version of ump's rescue image the install ran
	// in.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	RescueVersion string `json:"rescueVersion,omitempty"`
	// ImageVersion is the version of the OS image the installer wrote.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	ImageVersion string `json:"imageVersion,omitempty"`
	// Way is the way of the decision about the disks: erase, disks or keep.
	// +kubebuilder:validation:MaxLength=32
	// +optional
	Way string `json:"way,omitempty"`
	// Kept is how many volumes and partitions with data the decision left
	// as they are, with the way keep.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Kept int32 `json:"kept,omitempty"`
	// KeptRoot is the folder the old system's files are in, where the
	// decision kept them too: /old-root-20261217-113000.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	KeptRoot string `json:"keptRoot,omitempty"`
	// Decision is the hash of the decision about the disks.
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +optional
	Decision string `json:"decision,omitempty"`
	// By is who asked for the install.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// StartedAt is when the installer was started.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// FinishedAt is when the install ended.
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// State is Running, Succeeded or Failed.
	State InstallState `json:"state"`
	// OldSystem says that the server runs the system that it ran before this
	// install, or has it on its disks as it was: the install wrote nothing,
	// or the server started that system again. The newest install without it
	// says then what the server runs.
	// +optional
	OldSystem bool `json:"oldSystem,omitempty"`
	// Message says how it ended.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`
}

// LatestInstall is the newest entry of a host's status.installs; nil
// without one.
func LatestInstall(h *MeshiHost) *HostInstall {
	if n := len(h.Status.Installs); n > 0 {
		return &h.Status.Installs[n-1]
	}
	return nil
}

// InstallOf is the entry of an operation in a host's status.installs; nil
// without one.
func InstallOf(h *MeshiHost, operationID string) *HostInstall {
	for i := range h.Status.Installs {
		if h.Status.Installs[i].OperationID == operationID {
			return &h.Status.Installs[i]
		}
	}
	return nil
}

// SystemInstall is the install whose system the host's server runs, as far as
// meshi knows: the newest one that did not leave the server the system that it
// ran before (OldSystem); nil without one. Where that install did not
// succeed, nothing says what the server runs.
func SystemInstall(h *MeshiHost) *HostInstall {
	for i := len(h.Status.Installs) - 1; i >= 0; i-- {
		if in := &h.Status.Installs[i]; !in.OldSystem {
			return in
		}
	}
	return nil
}

// RunsInstalledSystem says whether the host's server runs a system meshi
// installed: the install of its system (SystemInstall) succeeded. meshi then
// logs in to it as the install's administrator, on port 22, with the account's
// key only.
func RunsInstalledSystem(h *MeshiHost) bool {
	in := SystemInstall(h)
	return in != nil && in.State == InstallSucceeded && in.Admin != ""
}

// HalfWritten says whether an install may have left the host's disks
// half-written: the host is held for an install whose entry in
// status.installs did not succeed. Its server then waits in a rescue
// system, and nothing meshi does starts it from its disks until somebody
// installs again or releases it.
func HalfWritten(h *MeshiHost) bool {
	hold := h.Spec.Hold
	if hold == nil || hold.Reason != HoldInstall || hold.OperationID == "" {
		return false
	}
	for _, in := range h.Status.Installs {
		if in.OperationID == hold.OperationID {
			return in.State != InstallSucceeded
		}
	}
	return false
}

// HalfWrittenRefusal is why an action that ends by starting the server
// from its disks does not run on a host whose disks an install may have
// half-written (HalfWritten).
func HalfWrittenRefusal(h *MeshiHost, action string) string {
	next := "install again, or release it first"
	if h.Spec.ConsumerRef != nil {
		next = "its cluster installs again, or release it once the claim is gone"
	}
	return fmt.Sprintf("the disks of %s may be half-written by an install, and %s would start the server from them: %s", Title(h), action, next)
}

// UndecidedText is why an install does not write to a server with
// something on its disks that nobody decided about.
func UndecidedText(h *MeshiHost) string {
	return fmt.Sprintf("%s has data, and nobody decided what happens to it", Title(h))
}

// WrittenText is why an install does not write to a server that looked empty
// before another one wrote to it.
func WrittenText(h *MeshiHost) string {
	return writtenSince(h) + ": look again, or decide without a look"
}

// WrittenReleaseText is why such a server is not released with its disks free.
func WrittenReleaseText(h *MeshiHost) string {
	return writtenSince(h) + ": look at it first, or release it with " + ParamDisks + "=" + ReleaseAsk
}

func writtenSince(h *MeshiHost) string {
	return fmt.Sprintf("an install wrote to the disks of %s since meshi last looked at them", Title(h))
}

// DecidedText is why an install without a decision does not run on a
// server that somebody decided about: it is to be installed with that
// decision.
func DecidedText(h *MeshiHost, kept *DiskDecision, now time.Time) string {
	return fmt.Sprintf("%s decided about %s %s: install with that decision", PersonText(kept.By), Title(h), AgoText(kept.At.Time, now))
}

// DecidedOtherText is why an install does not run with a decision that is
// not the one stored now.
func DecidedOtherText(h *MeshiHost, kept *DiskDecision, now time.Time) string {
	return fmt.Sprintf("%s decided something else about %s %s", PersonText(kept.By), Title(h), AgoText(kept.At.Time, now))
}

// RuleElsewhereText is why an install does not run with the decision of the
// account's rule for new servers on a server that does not wait in the
// rescue system. About a claimed host nobody decides.
func RuleElsewhereText(h *MeshiHost) string {
	text := fmt.Sprintf("only the account's rule for new servers decided about %s, and that holds for an install only while the server waits in the rescue system: decide about its disks", Title(h))
	if h.Spec.ConsumerRef != nil {
		text += " once the claim is gone"
	}
	return text
}

// InstallProblem says why an install cannot work on a host of an account
// as they are; "" when nothing stands in the way that meshi knows before
// it asks the provider.
func InstallProblem(h *MeshiHost, acct *MeshiAccount) string {
	in := acct.Spec.Inspection
	switch {
	case in == nil || in.SSHKeyRef == nil:
		return "install needs the account's SSH key: meshi arms the rescue system with it, and the new system's administrator gets its public half"
	case acct.Spec.Type == ProviderHetznerCloud && !TrustsFirstHostKey(acct):
		return newHostKeyProblem
	case h.Status.Addresses.IPv4 == "":
		return "install needs an IPv4 address to reach the server at, and the server has none"
	}
	return ""
}
