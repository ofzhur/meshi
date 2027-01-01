// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// HostPhase is where a host is in its life in the inventory: Pending,
// Available, Maintenance, Held, Claimed, Missing or Archived. Later
// releases may add phases, so the CRD checks a phase's form, not a list.
//
// +kubebuilder:validation:MaxLength=32
// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z]*$`
type HostPhase string

const (
	// HostPending: listed by its account, its details not read yet,
	// waiting for its acquisition (the Acquired condition is False) or for
	// a decision about its disks, or not in the ISP's rescue system where
	// its account requires that (the InRescue condition is not True).
	HostPending HostPhase = "Pending"
	// HostAvailable: listed, described, acquired where its account asks
	// for it, free to be provisioned; where its account requires the rescue
	// system, its server waits there.
	HostAvailable HostPhase = "Available"
	// HostMaintenance: taken out of provisioning by an operator.
	HostMaintenance HostPhase = "Maintenance"
	// HostHeld: somebody left the server alone, as it is in use
	// (spec.hold), until it is released.
	HostHeld HostPhase = "Held"
	// HostClaimed: a consumer (a MeshiMachine) holds the host.
	HostClaimed HostPhase = "Claimed"
	// HostMissing: the account's last successful listing did not have it.
	HostMissing HostPhase = "Missing"
	// HostArchived: decommissioned by a person (spec.archive); kept with
	// its history and counted nowhere, until restored or deleted.
	HostArchived HostPhase = "Archived"
)

// PowerState is the provider's word on a host's power.
//
// +kubebuilder:validation:Enum=on;off;unknown
type PowerState string

const (
	PowerOn      PowerState = "on"
	PowerOff     PowerState = "off"
	PowerUnknown PowerState = "unknown"
)

// MeshiHostSpec is what operators and controllers want of a host. The
// sync worker creates the host with AccountRef and ServerID; the rest is
// the operators'.
//
// +kubebuilder:validation:XValidation:rule="self.accountRef == oldSelf.accountRef",message="accountRef is immutable"
// +kubebuilder:validation:XValidation:rule="self.serverID == oldSelf.serverID",message="serverID is immutable"
// +kubebuilder:validation:XValidation:rule="!has(self.archive) || !has(self.consumerRef)",message="an archived host cannot be claimed"
// +kubebuilder:validation:XValidation:rule="!has(self.hold) || !has(self.consumerRef) || self.hold.reason == 'Install'",message="a claimed host cannot be held, but for an install"
// +kubebuilder:validation:XValidation:rule="!has(self.consumerRef) || has(oldSelf.consumerRef) || !has(self.hold)",message="a held host cannot be claimed; release it first"
// +kubebuilder:validation:XValidation:rule="!has(self.hold) || !has(self.archive)",message="a held host cannot be archived; release it first"
// +kubebuilder:validation:XValidation:rule="!has(self.giveBack) || has(self.consumerRef)",message="only a claimed host is given back"
// +kubebuilder:validation:XValidation:rule="!has(self.giveBack) || !has(oldSelf.giveBack) || self.consumerRef == oldSelf.consumerRef",message="the claim cannot change while the host is given back"
// +kubebuilder:validation:XValidation:rule="!has(self.giveBack) || !has(oldSelf.giveBack) || self.giveBack.disks == oldSelf.giveBack.disks",message="giveBack.disks cannot change once the give-back was ordered"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.giveBack) || has(self.giveBack) || !has(self.consumerRef)",message="an order to give a host back goes only together with the claim; set giveBack.giveUp to end one that does not get through"
type MeshiHostSpec struct {
	// AccountRef names the MeshiAccount, in the host's namespace, that
	// lists the server.
	AccountRef LocalReference `json:"accountRef"`

	// ServerID is the provider's ID of the server: the Robot server
	// number, the Cloud server ID.
	// +kubebuilder:validation:MinLength=1
	ServerID string `json:"serverID"`

	// Maintenance takes the host out of provisioning.
	// +optional
	Maintenance bool `json:"maintenance,omitempty"`

	// Description is free text for the operators.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Description string `json:"description,omitempty"`

	// Price is what the server costs as you know it. It wins over
	// status.price, the provider's, in the API, the UI and the monthly
	// cost; meshi never writes it.
	// +optional
	Price *PriceSpec `json:"price,omitempty"`

	// Since is when the server came, as you know it (when you ordered
	// it, for example): a date, YYYY-MM-DD. It wins over the date of
	// status.firstSeen; meshi never writes it.
	// +kubebuilder:validation:Format=date
	// +kubebuilder:validation:MaxLength=10
	// +optional
	Since string `json:"since,omitempty"`

	// Archive, when set, archives the host: a decommissioned server, kept
	// with what meshi knew of it and its history, and counted in neither
	// the capacity, the monthly cost nor the host counts. The sync keeps
	// recording what the listing says of it but asks for no refresh or
	// inspection, and the host controller runs no operations on it.
	// Removing it restores the host. meshi never sets or removes it by
	// itself: the API's archive and restore do, for a person.
	// +optional
	Archive *HostArchive `json:"archive,omitempty"`

	// Hold, when set, keeps the host as it is: nothing is installed on
	// the server, no cluster claims the host, and meshi starts no
	// acquisition and no inspection of it by itself, until somebody
	// releases it. The host controller sets it for the action hold and
	// removes it for the action release, which a person asks for; meshi
	// never does either by itself. Setting or removing it with kubectl
	// bypasses the permissions those actions need. An install holds the host
	// as well. Beside a claim only such a hold stands, that of an install
	// for the object which claimed the host, and a claim never begins beside
	// a hold.
	// +optional
	Hold *HostHold `json:"hold,omitempty"`

	// Login, when set, is how meshi logs in to the server's own system,
	// instead of the account's SSH settings. A person sets it; its password
	// or private key is in the Secret <host>-login.
	// +optional
	Login *HostLogin `json:"login,omitempty"`

	// ConsumerRef is the object that claimed the host for a cluster (a
	// MeshiMachine). Set and cleared by the provisioning controller. An
	// install of a claimed host runs only where this object asked for it:
	// requestedBy is "machine:<namespace>/<name>" then.
	// +optional
	ConsumerRef *corev1.ObjectReference `json:"consumerRef,omitempty"`

	// GiveBack, when set, orders that a claimed host be given back: meshi
	// stops the cluster's system, erases what it left on the disks or
	// switches the server off, and ends the claim, which takes this away with
	// it. The object that claimed the host writes it, or a person with
	// kubectl. status.giveBack says how it goes.
	// +optional
	GiveBack *HostGiveBack `json:"giveBack,omitempty"`
}

// HostArchive records that a host was archived: by whom, when and why,
// and what it cost and since when at that moment.
type HostArchive struct {
	// Reason is why, in the words of whoever archived it; may be empty.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Reason string `json:"reason,omitempty"`
	// ArchivedBy is who archived it: the principal's name for the API
	// ("user:alice", "token:admin"), a kubectl user's note otherwise.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	ArchivedBy string `json:"archivedBy,omitempty"`
	// ArchivedAt is when it was archived.
	// +required
	ArchivedAt metav1.Time `json:"archivedAt"`
	// Price is the host's effective price when it was archived: spec.price
	// where it was set, else the provider's.
	// +optional
	Price *Price `json:"price,omitempty"`
	// PriceSource is where Price came from: manual (spec.price) or
	// provider (status.price).
	// +kubebuilder:validation:Enum=manual;provider
	// +optional
	PriceSource string `json:"priceSource,omitempty"`
	// Since is the host's effective date when it was archived, YYYY-MM-DD:
	// spec.since where it was set, else the date of status.firstSeen.
	// +kubebuilder:validation:Format=date
	// +kubebuilder:validation:MaxLength=10
	// +optional
	Since string `json:"since,omitempty"`
	// SinceSource is where Since came from: manual (spec.since) or
	// firstSeen.
	// +kubebuilder:validation:Enum=manual;firstSeen
	// +optional
	SinceSource string `json:"sinceSource,omitempty"`
}

// ProviderInfo is what the provider's listing says of the server.
type ProviderInfo struct {
	// Type is the ump provider type.
	Type ProviderType `json:"type,omitempty"`
	// ServerName is the server's name at the provider, updated at every
	// sync; empty for a Robot server without a name. The UI shows it as
	// the host's title, kubectl in the Server column, and field selectors
	// take it (status.provider.serverName=web-1); the object's name stays
	// <account>-<server ID>.
	ServerName string `json:"serverName,omitempty"`
	// Kind is bare-metal or cloud.
	Kind string `json:"kind,omitempty"`
	// Product is the server model or the cloud server type.
	Product string `json:"product,omitempty"`
	// Location is the datacenter, region or zone, lower-cased.
	Location string `json:"location,omitempty"`
	// Status is the provider's status of the server, lower-cased
	// (running, off, ready, in process, initializing...).
	Status string `json:"status,omitempty"`
	// Arch is the CPU architecture where the provider says.
	Arch string `json:"arch,omitempty"`
	// Labels are the provider-side labels or tags.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
}

// HostAddresses are a host's public addresses.
type HostAddresses struct {
	// IPv4 is the primary public IPv4 address.
	// +optional
	IPv4 string `json:"ipv4,omitempty"`
	// IPv6 is the primary public IPv6 address or prefix.
	// +optional
	IPv6 string `json:"ipv6,omitempty"`
}

// PTRRecord is the reverse DNS (PTR) entry of one of a host's public
// addresses.
type PTRRecord struct {
	// Address is the IP address.
	// +kubebuilder:validation:MaxLength=64
	Address string `json:"address"`
	// Name is the name the address points to; empty when it has no entry.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	Name string `json:"name,omitempty"`
}

// MaxReverseDNS is how many entries status.reverseDNS keeps.
const MaxReverseDNS = 256

// Price is what a server costs per period, as the provider says (in
// status). Amount is a decimal string.
type Price struct {
	// Amount, e.g. "39.00".
	Amount string `json:"amount"`
	// Currency, e.g. EUR.
	Currency string `json:"currency"`
	// Period is month or hour.
	Period string `json:"period"`
}

// PriceSpec is a price set by hand (in spec): Price's fields, checked.
type PriceSpec struct {
	// Amount is a decimal string with a dot and at most 6 decimals, e.g.
	// "39.00"; quote it in YAML.
	// +kubebuilder:validation:MaxLength=16
	// +kubebuilder:validation:Pattern=`^(0|[1-9][0-9]{0,8})([.][0-9]{1,6})?$`
	// +required
	Amount string `json:"amount"`
	// Currency is a three-letter code in capitals, e.g. EUR.
	// +kubebuilder:validation:Pattern=`^[A-Z]{3}$`
	// +required
	Currency string `json:"currency"`
	// Period is month or hour.
	// +kubebuilder:validation:Enum=month;hour
	// +required
	Period string `json:"period"`
}

// Hardware sources, in increasing precedence: an inspection's facts are
// never replaced by the provider's.
const (
	HardwareSourceCatalog = "catalog"
	HardwareSourceAPI     = "api"
	HardwareSourceSSH     = "ssh"
)

// HostHardware is what meshi knows of a host's hardware.
type HostHardware struct {
	// Source is where the facts come from: catalog (the provider's
	// product catalog), api (the provider's API) or ssh (an inspection).
	// +kubebuilder:validation:Enum=catalog;api;ssh
	Source string `json:"source"`
	// Arch is the CPU architecture: amd64, arm64.
	// +optional
	Arch string `json:"arch,omitempty"`
	// CPU is the processor.
	// +optional
	CPU HostCPU `json:"cpu,omitempty"`
	// Memory is the RAM.
	// +optional
	Memory *resource.Quantity `json:"memory,omitempty"`
	// Disks are the local disks.
	// +optional
	Disks []HostDisk `json:"disks,omitempty"`
	// NICs are the network interfaces (from an inspection).
	// +optional
	NICs []HostNIC `json:"nics,omitempty"`
	// Description is the provider's text the facts were read from.
	// +optional
	Description []string `json:"description,omitempty"`
	// DMI is what the firmware says of the machine (SMBIOS, from
	// /sys/class/dmi/id): its maker, model, serial number and UUID, the
	// board's and the BIOS's. From an inspection; the serials and the
	// UUID need a login as root.
	// +optional
	DMI *HostDMI `json:"dmi,omitempty"`
	// Firmware is how the machine booted: uefi or bios; empty when
	// unknown (from an inspection).
	// +kubebuilder:validation:Enum=uefi;bios
	// +optional
	Firmware string `json:"firmware,omitempty"`
	// BMC is the machine's baseboard management controller (IPMI), as
	// an acquisition found it; empty after an inspection, which runs no
	// ipmitool.
	// +optional
	BMC *HostBMC `json:"bmc,omitempty"`
	// CollectedAt is when the facts were read.
	// +optional
	CollectedAt *metav1.Time `json:"collectedAt,omitempty"`
}

// Firmware types (HostHardware.Firmware).
const (
	FirmwareUEFI = "uefi"
	FirmwareBIOS = "bios"
)

// HostDMI is what the firmware's SMBIOS tables say of the machine, as
// Linux shows them in /sys/class/dmi/id. Values the makers leave as
// placeholders ("To Be Filled By O.E.M.", "Default string") are left
// out.
type HostDMI struct {
	// SystemVendor is the machine's maker (sys_vendor).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	SystemVendor string `json:"systemVendor,omitempty"`
	// SystemProduct is the machine's model (product_name).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	SystemProduct string `json:"systemProduct,omitempty"`
	// SystemSerial is the machine's serial number (product_serial;
	// readable by root only).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	SystemSerial string `json:"systemSerial,omitempty"`
	// SystemUUID is the machine's UUID, in lower case (product_uuid;
	// readable by root only).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	SystemUUID string `json:"systemUUID,omitempty"`
	// BoardVendor is the mainboard's maker (board_vendor).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	BoardVendor string `json:"boardVendor,omitempty"`
	// BoardProduct is the mainboard's model (board_name).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	BoardProduct string `json:"boardProduct,omitempty"`
	// BoardSerial is the mainboard's serial number (board_serial;
	// readable by root only).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	BoardSerial string `json:"boardSerial,omitempty"`
	// BIOSVendor is the firmware's maker (bios_vendor).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	BIOSVendor string `json:"biosVendor,omitempty"`
	// BIOSVersion is the firmware's version (bios_version).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	BIOSVersion string `json:"biosVersion,omitempty"`
	// BIOSDate is the firmware's release date as the firmware writes
	// it, e.g. 03/14/2024 (bios_date).
	// +kubebuilder:validation:MaxLength=256
	// +optional
	BIOSDate string `json:"biosDate,omitempty"`
}

// BMC presence (HostBMC.Present).
const (
	BMCPresent         = "yes"
	BMCAbsent          = "no"
	BMCPresenceUnknown = "unknown"
)

// HostBMC is the machine's baseboard management controller (IPMI).
type HostBMC struct {
	// Present is yes when the firmware lists an IPMI controller or the
	// kernel has an IPMI device, no when it lists none and there is no
	// device, unknown when that could not be told.
	// +kubebuilder:validation:Enum=yes;no;unknown
	Present string `json:"present"`
	// MAC is the controller's own network address, in lower case, as
	// ipmitool lan print says it.
	// +kubebuilder:validation:MaxLength=17
	// +optional
	MAC string `json:"mac,omitempty"`
	// IPv4 is the controller's own IPv4 address, as ipmitool lan print
	// says it.
	// +kubebuilder:validation:MaxLength=15
	// +optional
	IPv4 string `json:"ipv4,omitempty"`
}

// HostCPU describes the processor.
type HostCPU struct {
	// Model, e.g. "AMD Ryzen 7 3700X".
	// +optional
	Model string `json:"model,omitempty"`
	// Cores is the number of physical cores; for a cloud server its vCPUs.
	// +optional
	Cores int32 `json:"cores,omitempty"`
	// Threads is the number of hardware threads.
	// +optional
	Threads int32 `json:"threads,omitempty"`
	// Type is shared or dedicated for cloud vCPUs.
	// +optional
	Type string `json:"type,omitempty"`
}

// HostDisk is one local disk.
type HostDisk struct {
	// Name is the kernel's name (nvme0n1, sda) when inspected.
	// +optional
	Name string `json:"name,omitempty"`
	// Size is the capacity.
	Size resource.Quantity `json:"size"`
	// Type is nvme, ssd or hdd where known.
	// +optional
	Type string `json:"type,omitempty"`
	// Model is the disk's model when inspected.
	// +optional
	Model string `json:"model,omitempty"`
	// Serial is the disk's serial number when inspected.
	// +optional
	Serial string `json:"serial,omitempty"`
	// WWN is the disk's World Wide Name when inspected (lsblk's WWN).
	// +optional
	WWN string `json:"wwn,omitempty"`
	// FirmwareRevision is the disk's firmware revision when inspected
	// (lsblk's REV).
	// +optional
	FirmwareRevision string `json:"firmwareRevision,omitempty"`
	// Health is what the disk's own health check said at an
	// acquisition (smartctl, or nvme smart-log): ok, failed or unknown;
	// empty when not checked (an inspection checks none).
	// +kubebuilder:validation:Enum=ok;failed;unknown
	// +optional
	Health string `json:"health,omitempty"`
	// HealthMessage says why: what the check answered, or why there is
	// no answer.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	HealthMessage string `json:"healthMessage,omitempty"`
}

// Disk health (HostDisk.Health).
const (
	DiskHealthOK      = "ok"
	DiskHealthFailed  = "failed"
	DiskHealthUnknown = "unknown"
)

// HostNIC is one network interface.
type HostNIC struct {
	// Name is the interface's name.
	Name string `json:"name"`
	// MAC is the hardware address.
	// +optional
	MAC string `json:"mac,omitempty"`
	// SpeedMbps is the link speed where the kernel says.
	// +optional
	SpeedMbps int32 `json:"speedMbps,omitempty"`
}

// DetailSection is a named group of facts the provider reports of the
// server (ump's describe), for display.
type DetailSection struct {
	Name string `json:"name"`
	// +optional
	Fields []DetailField `json:"fields,omitempty"`
}

// DetailField is one fact, rendered as text.
type DetailField struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// +optional
	Value string `json:"value,omitempty"`
}

// Operation actions.
const (
	ActionRefresh      = "refresh"
	ActionInspect      = "inspect"
	ActionPowerOn      = "power-on"
	ActionPowerOff     = "power-off"
	ActionPowerOffHard = "power-off-hard"
	ActionReboot       = "reboot"
	ActionReset        = "reset"
	// ActionSetRDNS sets or removes the reverse DNS entry of one of the
	// host's public addresses (parameters ip and name).
	ActionSetRDNS = "set-rdns"
	// ActionAcquire logs in to the host over SSH, reads its hardware and
	// the health of its disks, compares them with what the provider says,
	// and looks at what is on the disks.
	ActionAcquire = "acquire"
	// ActionAcquireRescue reads the same in the provider's rescue system:
	// it restarts the server into it, and from its disks again afterwards,
	// or leaves it there (parameter then).
	ActionAcquireRescue = "acquire-rescue"
	// ActionAccept makes a host that waits for its acquisition, or that
	// failed it, Available as it is (parameter note).
	ActionAccept = "accept"
	// ActionHold leaves a server alone, as it is in use: it sets spec.hold
	// (parameter note, optional).
	ActionHold = "hold"
	// ActionRelease ends a hold: it removes spec.hold. What is on the
	// server's disks stays.
	ActionRelease = "release"
	// ActionGiveBack takes a claimed server out of its cluster: it erases
	// what the cluster left on the disks, or switches the server off, and
	// ends the claim (spec.giveBack). meshi asks for it by itself once that
	// is ordered, and nobody else does.
	ActionGiveBack = "give-back"
)

// Actions are every operation action, in display order. LookupAction
// says what each needs and takes.
var Actions = []string{ActionRefresh, ActionInspect, ActionAcquire, ActionAcquireRescue, ActionAccept, ActionPowerOn, ActionPowerOff, ActionPowerOffHard, ActionReboot, ActionReset, ActionSetRDNS, ActionInstall, ActionHold, ActionRelease, ActionGiveBack}

// PowerActions are the actions that change a host's power.
var PowerActions = []string{ActionPowerOn, ActionPowerOff, ActionPowerOffHard, ActionReboot, ActionReset}

// OperationState is where an operation is.
//
// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Failed
type OperationState string

const (
	OperationPending   OperationState = "Pending"
	OperationRunning   OperationState = "Running"
	OperationSucceeded OperationState = "Succeeded"
	OperationFailed    OperationState = "Failed"
)

// OperationStatus is the last operation asked of a host and how it went.
type OperationStatus struct {
	// ID is the operation request's ID.
	ID string `json:"id"`
	// Action is one of refresh, inspect, acquire, acquire-rescue, accept,
	// power-on, power-off, power-off-hard, reboot, reset, set-rdns,
	// install, hold, release, give-back.
	Action string `json:"action"`
	// State is Pending, Running, Succeeded or Failed.
	State OperationState `json:"state"`
	// Message says what happened, the error when it failed.
	// +optional
	Message string `json:"message,omitempty"`
	// RequestedBy is who asked: the principal's name for requests of the
	// API ("user:alice", "token:admin"), a kubectl user's note otherwise.
	// +optional
	RequestedBy string `json:"requestedBy,omitempty"`
	// +optional
	RequestedAt *metav1.Time `json:"requestedAt,omitempty"`
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// Params are the request's parameters, copied when the operation
	// started, so that its cleanup, history and audit have them after
	// the request is gone. No secrets: anyone who reads the host reads
	// them.
	// +kubebuilder:validation:MaxProperties=16
	// +optional
	Params map[string]string `json:"params,omitempty"`
	// Force is the request's force, copied when the operation started.
	// +optional
	Force bool `json:"force,omitempty"`
	// Reason is why meshi asked for the operation by itself: restarted (the
	// server waited in the ISP's rescue system, restarted, and its old system
	// ran again) or new server (it came new, and the account has meshi take new
	// servers). Absent for whatever a person asked for, and for the operations
	// of meshi's own that need no word.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Reason string `json:"reason,omitempty"`

	// The fields below are written for an operation of several steps
	// only (an action whose table entry has more than one step); an
	// operation of one step has none of them. Such an operation stays
	// Running between its steps and through its cleanup.

	// Step is the operation's current step, forward or cleanup; when it
	// ended, the step it ended at.
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9-]*$`
	// +optional
	Step string `json:"step,omitempty"`
	// StepStartedAt is when the current step recorded its start (before
	// its side effect). Cleared when the step ends (next or done) or the
	// provider refused it for its rate limit; a meshi that finds it set
	// after a restart did not see the step end, and the step's resume
	// rule says what happens.
	// +optional
	StepStartedAt *metav1.Time `json:"stepStartedAt,omitempty"`
	// Started are the forward steps whose start was recorded, each once,
	// in order: the action's cleanup reads them.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=64
	// +listType=atomic
	// +optional
	Started []string `json:"started,omitempty"`
	// Checkpoint is what the action keeps of its progress, JSON only it
	// reads, at most 64 KiB; never a secret. Emptied when the operation
	// ends.
	// +kubebuilder:validation:MaxLength=65536
	// +optional
	Checkpoint string `json:"checkpoint,omitempty"`
	// Progress is the last progress line a step wrote; never a secret.
	// Emptied when the operation ends.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Progress string `json:"progress,omitempty"`
	// Cleanup is the cleanup of an operation of several steps whose
	// forward steps ended without success.
	// +optional
	Cleanup *OperationCleanup `json:"cleanup,omitempty"`
}

// CleanupReason is why the forward steps of an operation of several
// steps ended without success.
//
// +kubebuilder:validation:Enum=Failed;TimedOut;Cancelled;Archived;Interrupted
type CleanupReason string

const (
	// CleanupFailed: a step failed.
	CleanupFailed CleanupReason = "Failed"
	// CleanupTimedOut: the operation's deadline passed, or a step ran
	// over its limit.
	CleanupTimedOut CleanupReason = "TimedOut"
	// CleanupCancelled: the request was removed, or replaced by another.
	CleanupCancelled CleanupReason = "Cancelled"
	// CleanupArchived: the host was archived meanwhile.
	CleanupArchived CleanupReason = "Archived"
	// CleanupInterrupted: meshi stopped during a step that cannot tell
	// whether it went through.
	CleanupInterrupted CleanupReason = "Interrupted"
)

// OperationCleanup is the cleanup of an operation of several steps: the
// steps that undo what its forward steps started, run in order.
type OperationCleanup struct {
	// Reason is why the forward steps ended: Failed, TimedOut,
	// Cancelled, Archived or Interrupted.
	Reason CleanupReason `json:"reason"`
	// Message says why the forward steps ended.
	// +kubebuilder:validation:MaxLength=4096
	// +optional
	Message string `json:"message,omitempty"`
	// Steps are the cleanup steps to run, in order.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=64
	// +listType=atomic
	// +optional
	Steps []string `json:"steps,omitempty"`
	// StartedAt is when the cleanup started; it has 30 minutes from
	// then.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
}

// History entry types. Later stages add their own (Claimed and Released
// with clusters): the CRD checks a type's form, not a list.
const (
	// HistoryDiscovered: a listing first had the server (at firstSeen).
	HistoryDiscovered = "Discovered"
	// HistoryPhase: the phase changed, to Phase (Pending, Available,
	// Maintenance, Held, Claimed); Missing, listed again, archived and
	// restored have entries of their own.
	HistoryPhase = "Phase"
	// HistoryMissing: the account's listing no longer had the server.
	HistoryMissing = "Missing"
	// HistoryListed: the listing had the server again after it was
	// missing; Phase is the phase after.
	HistoryListed = "Listed"
	// HistoryOperation: an operation ended, with its action, state, ID,
	// who asked and its message. meshi's own successful refreshes and
	// inspections are left out, and its own acquisitions that it found no
	// longer due.
	HistoryOperation = "Operation"
	// HistoryArchived: a person archived the host; By and Message are who
	// and why.
	HistoryArchived = "Archived"
	// HistoryRestored: the archive was removed; Phase is the phase after.
	HistoryRestored = "Restored"
	// HistoryDisksDecided: a person decided what happens to the disks; By
	// is who, Message the way and what is lost.
	HistoryDisksDecided = "DisksDecided"
	// HistoryDisksChanged: a look showed something that the decision does
	// not cover; Message says what, in ump's words. Once for each survey.
	HistoryDisksChanged = "DisksChanged"
	// HistoryDisksRunOut: the decision became older than 30 days.
	HistoryDisksRunOut = "DisksRunOut"
	// HistoryDisksDecisionRemoved: the decision was taken back.
	HistoryDisksDecisionRemoved = "DisksDecisionRemoved"
	// HistoryInstalled: an install went through; By is who asked, Message
	// the system, the hostname, the profile and the host key.
	HistoryInstalled = "Installed"
	// HistoryInRescue: the server waits in the rescue system, or whether it
	// answers there changed; By is who moved it there, Message what holds
	// now.
	HistoryInRescue = "InRescue"
	// HistoryLeftRescue: the server waits in the rescue system no more; By is
	// who took it out, Message what is known of it.
	HistoryLeftRescue = "LeftRescue"
	// HistoryNewServer: the server came new to an account that has meshi take its
	// new servers, or meshi leaves such a server to a person; Message says which,
	// and why.
	HistoryNewServer = "NewServer"
)

// MaxHistory is how many entries status.history keeps; the oldest go
// first.
const MaxHistory = 100

// HistoryEntry is one event in a host's life.
type HistoryEntry struct {
	// Time is when it happened.
	Time metav1.Time `json:"time"`
	// Type is what happened: Discovered, Phase, Missing, Listed,
	// Operation, Archived, Restored, DisksDecided, DisksChanged,
	// DisksRunOut, DisksDecisionRemoved, Installed, InRescue, LeftRescue,
	// NewServer or Terminal; later releases add types.
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z]*$`
	Type string `json:"type"`
	// Phase is the host's phase after it (Phase, Listed and Restored
	// entries).
	// +optional
	Phase HostPhase `json:"phase,omitempty"`
	// Action is the operation's action (Operation entries).
	// +kubebuilder:validation:MaxLength=32
	// +optional
	Action string `json:"action,omitempty"`
	// State is how the operation ended: Succeeded or Failed (Operation
	// entries).
	// +kubebuilder:validation:MaxLength=32
	// +optional
	State string `json:"state,omitempty"`
	// OperationID is the operation request's ID (Operation entries).
	// +kubebuilder:validation:MaxLength=64
	// +optional
	OperationID string `json:"operationID,omitempty"`
	// By is who: who asked for the operation, who archived the host, who
	// opened the terminal.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// Message is the operation's outcome (its first 512 bytes), the
	// reason the host was archived, the user a terminal logged in as.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`
	// StartedAt is when the operation began (Operation entries); absent for
	// one that never did, as it was withdrawn or refused before, and in the
	// entries of releases that did not write it.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
}

// InspectionStatus is the state of the SSH inspection of a host.
type InspectionStatus struct {
	// HostKey is the SHA256 fingerprint of the SSH host key the first
	// inspection saw (of a host certificate, the certificate's key);
	// later inspections refuse another key.
	// +optional
	HostKey string `json:"hostKey,omitempty"`
	// LoginHostKey is the SHA256 fingerprint of the SSH host key that the
	// host's own login (spec.login) saw last. The account's password never
	// goes to it: that needs HostKey.
	// +optional
	LoginHostKey string `json:"loginHostKey,omitempty"`
	// LastInspected is when an inspection last went through.
	// +optional
	LastInspected *metav1.Time `json:"lastInspected,omitempty"`
	// LastError is the error of the last inspection; empty when it went
	// through.
	// +optional
	LastError string `json:"lastError,omitempty"`
}

// MeshiHostStatus is what meshi observed of the host.
type MeshiHostStatus struct {
	// Phase is Archived, Missing, Claimed, Held, Maintenance, Pending or
	// Available, the first that applies (docs/concepts.md).
	// +optional
	Phase HostPhase `json:"phase,omitempty"`

	// Provider is what the provider's listing says of the server.
	// +optional
	Provider ProviderInfo `json:"provider,omitempty"`

	// Addresses are the server's public addresses.
	// +optional
	Addresses HostAddresses `json:"addresses,omitempty"`

	// ReverseDNS are the reverse DNS (PTR) entries of the server's public
	// addresses, as the provider has them: the primary IPv4 first (with
	// an empty name when it has none), then every other address that has
	// an entry. The host controller reads them at every refresh where the
	// account's provider manages reverse DNS (capability rdns), and again
	// after a set-rdns; they are kept apart from Addresses, which the
	// sync rewrites. At most 256 entries (MaxReverseDNS).
	// +kubebuilder:validation:MaxItems=256
	// +listType=atomic
	// +optional
	ReverseDNS []PTRRecord `json:"reverseDNS,omitempty"`

	// Power is the provider's word on the server's power.
	// +optional
	Power PowerState `json:"power,omitempty"`

	// Price is what the server costs, where the provider says;
	// spec.price wins over it.
	// +optional
	Price *Price `json:"price,omitempty"`

	// Hardware is what meshi knows of the server's hardware.
	// +optional
	Hardware *HostHardware `json:"hardware,omitempty"`

	// Disks says in short what is on the server's disks, as the last look
	// of an acquisition or an inspection found it, and where the decision
	// about them is; absent while nobody looked or decided. The
	// MeshiHostDisks of the host's name has the whole.
	// +optional
	Disks *HostDisks `json:"disks,omitempty"`

	// Details are the provider's facts of the server, by section.
	// +optional
	Details []DetailSection `json:"details,omitempty"`

	// FirstSeen is when a listing first had the server; spec.since wins
	// over its date.
	// +optional
	FirstSeen *metav1.Time `json:"firstSeen,omitempty"`
	// LastSeen is when a listing last had the server.
	// +optional
	LastSeen *metav1.Time `json:"lastSeen,omitempty"`
	// DetailsUpdated is when Details and the provider's hardware were
	// last read.
	// +optional
	DetailsUpdated *metav1.Time `json:"detailsUpdated,omitempty"`

	// LastOperation is the last operation asked of the host.
	// +optional
	LastOperation *OperationStatus `json:"lastOperation,omitempty"`

	// Inspection is the state of the SSH inspection.
	// +optional
	Inspection *InspectionStatus `json:"inspection,omitempty"`

	// Acquisition is the record of the host's acquisitions; the Acquired
	// condition says whether the host waits for one.
	// +optional
	Acquisition *HostAcquisition `json:"acquisition,omitempty"`

	// Waiting says whether the server waits in the ISP's rescue system, ready
	// for an install, or how it left it; absent while nobody ever left it
	// there (acquire-rescue with then=wait). It says nothing of the phase.
	// Only the host controller writes it.
	// +optional
	Waiting *HostWaiting `json:"waiting,omitempty"`

	// GiveBack says how the give-back that spec.giveBack orders goes, or how
	// the last one ended: it stays until the next one, or until the same object
	// claims the host again. Only the host controller writes it.
	// +optional
	GiveBack *HostGiveBackStatus `json:"giveBack,omitempty"`

	// Installs are the installs of an operating system on the server,
	// oldest first, at most 10 (the oldest go, but for the one whose system the
	// server runs; MaxInstalls). An install gets its entry, Running, right
	// before its installer starts; one that ends before has none. Only the
	// host controller writes it.
	// +kubebuilder:validation:MaxItems=10
	// +listType=atomic
	// +optional
	Installs []HostInstall `json:"installs,omitempty"`

	// History is the host's life, oldest first, at most 100 entries (the
	// oldest go; MaxHistory): when it was discovered, its phases, the
	// operations, when its server went missing and came back, when it
	// was archived and restored, the terminals. Only meshi writes it.
	// +kubebuilder:validation:MaxItems=100
	// +listType=atomic
	// +optional
	History []HistoryEntry `json:"history,omitempty"`

	// Conditions: Listed (the last listing had the server), Described
	// (its details were read), Inspected (an inspection went through),
	// Acquired (False while its account's acquisition keeps the host from
	// being Available: it waits, is being acquired, failed or is ruled
	// out; True when it was acquired, accepted by a person, Available
	// before acquisition was turned on, or when acquisition is off),
	// DisksFree (whether the disks may be written and the server given to
	// others: True when they look empty or a person freed them, False
	// while nobody decided or a decision does not hold, Unknown while
	// meshi has not read them).
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation the status is about.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// MeshiHost is one server of an ISP account in meshi's inventory. The
// sync worker creates it when the account's listing first has the
// server and keeps its status current; operators label it, put it in
// maintenance and ask operations of it; Cluster API machines claim it.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshihosts,scope=Namespaced,categories=cluster-api;meshi,shortName=mhost
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:selectablefield:JSONPath=`.status.provider.serverName`
// +kubebuilder:printcolumn:name="Server",type=string,JSONPath=`.status.provider.serverName`
// +kubebuilder:printcolumn:name="Account",type=string,JSONPath=`.spec.accountRef.name`
// +kubebuilder:printcolumn:name="IPv4",type=string,JSONPath=`.status.addresses.ipv4`
// +kubebuilder:printcolumn:name="Product",type=string,JSONPath=`.status.provider.product`
// +kubebuilder:printcolumn:name="Location",type=string,JSONPath=`.status.provider.location`
// +kubebuilder:printcolumn:name="Cores",type=integer,JSONPath=`.status.hardware.cpu.cores`
// +kubebuilder:printcolumn:name="Memory",type=string,JSONPath=`.status.hardware.memory`
// +kubebuilder:printcolumn:name="Power",type=string,JSONPath=`.status.power`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.status.provider.type`,priority=1
// +kubebuilder:printcolumn:name="Rescue",type=string,JSONPath=`.status.waiting.state`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiHost struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   MeshiHostSpec   `json:"spec"`
	Status MeshiHostStatus `json:"status,omitempty"`
}

// MeshiHostList is a list of MeshiHosts.
//
// +kubebuilder:object:root=true
type MeshiHostList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiHost `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiHost{}, &MeshiHostList{})
}
