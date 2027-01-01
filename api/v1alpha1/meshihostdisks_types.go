// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// MaxDiskSurvey is the longest status.survey.text of a MeshiHostDisks:
// the CRD's limit, in characters, and ump's (pkg/disks' MaxSurvey), in
// bytes.
const MaxDiskSurvey = 262144

// MaxDisksText is the longest sentence and the longest reason of a host's
// status.disks, in characters.
const MaxDisksText = 256

// DisksWord says in one word what a look found on a server's disks. The
// words are ump's (pkg/disks' Survey.Word).
//
// +kubebuilder:validation:Enum=NotLooked;HasData;CannotTell;OldSystem;Blank
type DisksWord string

const (
	// DisksNotLooked: every look so far failed, what is kept of one cannot
	// be read by this meshi, or the last one found empty disks and an install
	// wrote to them since.
	DisksNotLooked DisksWord = "NotLooked"
	// DisksHasData: something is on the disks besides a system.
	DisksHasData DisksWord = "HasData"
	// DisksCannotTell: something could not be read or recognised; it may
	// be data.
	DisksCannotTell DisksWord = "CannotTell"
	// DisksOldSystem: only a system, its boot partitions and swap.
	DisksOldSystem DisksWord = "OldSystem"
	// DisksBlank: no partitions, no file systems, and every place that
	// was read holds zeros.
	DisksBlank DisksWord = "Blank"
)

// DisksFrom is the system a look at the disks ran in.
//
// +kubebuilder:validation:Enum=Running;Rescue
type DisksFrom string

const (
	// DisksFromRunning: the server's own system, while it ran.
	DisksFromRunning DisksFrom = "Running"
	// DisksFromRescue: the provider's rescue system, which meshi started.
	DisksFromRescue DisksFrom = "Rescue"
)

// HostDisks says in short what is on a server's disks, for lists and
// filters; the whole is in the MeshiHostDisks of the host's name.
type HostDisks struct {
	// Word is NotLooked, HasData, CannotTell, OldSystem or Blank.
	Word DisksWord `json:"word"`
	// Sentence says what is there: the systems, then what is beside them,
	// then how much is used. Names the server gave stand in double quotes.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Sentence string `json:"sentence,omitempty"`
	// Count is how many disks the server has; one that the server lists
	// under several names counts once.
	// +optional
	Count int32 `json:"count,omitempty"`
	// Size is the size of these disks together, in bytes.
	// +optional
	Size int64 `json:"size,omitempty"`
	// At is when the look ended that this is from; unset with NotLooked.
	// +optional
	At *metav1.Time `json:"at,omitempty"`
	// From is the system the look ran in: Running or Rescue.
	// +optional
	From DisksFrom `json:"from,omitempty"`
	// Shape is the same for servers whose disks look alike: 16
	// hexadecimal digits.
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{16}$`
	// +optional
	Shape string `json:"shape,omitempty"`
	// Reason is why the last look failed; empty when it did not. What an
	// earlier look found stays beside it.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Reason string `json:"reason,omitempty"`
	// Decision is where the decision about the disks is: None (or empty),
	// Decided, Free, Changed or RunOut.
	// +optional
	Decision DisksDecisionState `json:"decision,omitempty"`
	// Way is the decision's way, as ump names it: erase, disks or keep.
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z][a-zA-Z]*$`
	// +optional
	Way string `json:"way,omitempty"`
	// By is who decided.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// DecidedAt is when.
	// +optional
	DecidedAt *metav1.Time `json:"decidedAt,omitempty"`
	// Gate says that the host is Pending until the condition DisksFree is
	// True. An acquisition whose look went through sets it when it ends
	// well on a host of an account with acquisition, an install that keeps
	// the data and one of Talos set it once they may have written, and an
	// install for a cluster before it writes, and so does a give-back that
	// leaves what the cluster wrote; nothing unsets it.
	// +optional
	Gate bool `json:"gate,omitempty"`
}

// DisksDecisionState says where the decision about a server's disks is.
//
// +kubebuilder:validation:Enum=None;Decided;Free;Changed;RunOut
type DisksDecisionState string

const (
	// DecisionNone: nobody decided, or the decision cannot be read.
	DecisionNone DisksDecisionState = "None"
	// DecisionDecided: a person decided; it holds.
	DecisionDecided DisksDecisionState = "Decided"
	// DecisionFree: a person decided that others may use the server.
	DecisionFree DisksDecisionState = "Free"
	// DecisionChanged: a look since showed something that the decision
	// does not cover.
	DecisionChanged DisksDecisionState = "Changed"
	// DecisionRunOut: the decision is older than 30 days and lost data.
	DecisionRunOut DisksDecisionState = "RunOut"
)

// DiskSurvey is what a look at a server's disks found, as ump writes it.
type DiskSurvey struct {
	// Format is the form of the text (ump's Survey.Format). A meshi that
	// does not know it takes the disks as not looked at.
	Format int32 `json:"format"`
	// At is when the look ended.
	At metav1.Time `json:"at"`
	// From is the system the look ran in: Running or Rescue.
	From DisksFrom `json:"from"`
	// OperationID is the operation that looked.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	OperationID string `json:"operationID,omitempty"`
	// Hash is ump's checksum of what is on the disks. Two looks from the
	// same kind of system have the same when nothing came, went or moved.
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	Hash string `json:"hash"`
	// Text is ump's survey as JSON, at most 256 KiB: the disks, what lies
	// on them, and what could not be told. Its fields are ump's, not
	// meshi's.
	// +kubebuilder:validation:MaxLength=262144
	Text string `json:"text"`
}

// MaxDiskDecision is the longest spec.decision.text of a MeshiHostDisks:
// the CRD's limit, in characters, and ump's (pkg/disks' MaxDecision), in
// bytes.
const MaxDiskDecision = 65536

// The longest note and name a decision keeps, in bytes (the CRD's limits
// are in characters).
const (
	MaxDecisionNote = 256
	MaxDecisionBy   = 256
)

// The longest difference of a check and how many it keeps.
const (
	MaxDiskDifference  = 256
	MaxDiskDifferences = 32
)

// MaxDiskPlan is the longest status.lastCheck.plan of a MeshiHostDisks: the
// CRD's limit, in characters, and ump's (pkg/disks' MaxKeepPlan), in bytes.
const MaxDiskPlan = 131072

// DecisionSource says who or what made a decision about a server's disks.
//
// +kubebuilder:validation:Enum=Person;Same;Policy;Release
type DecisionSource string

const (
	// DecisionByPerson: a person decided about this server.
	DecisionByPerson DecisionSource = "Person"
	// DecisionLikeOther: a person decided the same as for another server
	// (like). meshi writes none yet.
	DecisionLikeOther DecisionSource = "Same"
	// DecisionByPolicy: the account's rule for new servers decided
	// (policy).
	DecisionByPolicy DecisionSource = "Policy"
	// DecisionByRelease: a person released the server and said that its
	// disks may be erased (the action release, disks free).
	DecisionByRelease DecisionSource = "Release"
)

// DiskDecision is what a person, or the account's rule for new servers,
// decided about a server's disks: ump's decision, a list of what may be lost
// and what must stay. It starts nothing.
//
// +kubebuilder:validation:XValidation:rule="!has(self.like) || self.source == 'Same'",message="like is only for a decision made the same as for another server (source Same)"
// +kubebuilder:validation:XValidation:rule="!has(self.policy) || self.source == 'Policy'",message="policy is only for a decision of the account's rule (source Policy)"
type DiskDecision struct {
	// Text is ump's decision as JSON (pkg/disks' Decision), at most 64
	// KiB. Its fields are ump's, not meshi's.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	Text string `json:"text"`
	// Hash is ump's hash of the decision (Decision.Hash): the API takes a
	// decision only when it is the one the person saw.
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	Hash string `json:"hash"`
	// Survey is the hash of the survey the decision was made from; absent
	// for a decision made without a look at the server.
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +optional
	Survey string `json:"survey,omitempty"`
	// Free says that others, and later clusters, may use the server
	// without another question.
	// +optional
	Free bool `json:"free,omitempty"`
	// Source is who or what decided: Person, Same, Policy or Release.
	Source DecisionSource `json:"source"`
	// Like is the host whose decision this one is the same as (source
	// Same).
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Like string `json:"like,omitempty"`
	// Policy is the id of the account's rule that decided (source
	// Policy): newServers. It counts only while the server is a new one
	// (status.acquisition.arrival of its host).
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Policy string `json:"policy,omitempty"`
	// By is who decided: the principal's name ("user:anna").
	// +kubebuilder:validation:MaxLength=256
	// +optional
	By string `json:"by,omitempty"`
	// At is when.
	At metav1.Time `json:"at"`
	// Expires is when the decision runs out: 30 days after At where
	// something known is lost (ump's Decision.Loses); absent otherwise.
	// +optional
	Expires *metav1.Time `json:"expires,omitempty"`
	// Note says why, in the words of whoever decided: text without control
	// characters.
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[^\x00-\x1f\x7f-\x9f]*$`
	// +optional
	Note string `json:"note,omitempty"`
	// UsedBy is the install that took the decision to write to the disks
	// with it: from then on the API takes it back no more, and once the
	// install ended, a retry of a half-written one counts it again.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	UsedBy string `json:"usedBy,omitempty"`
}

// DiskCheckResult is how a check of a decision against a look ended.
//
// +kubebuilder:validation:Enum=Same;Different;Refused
type DiskCheckResult string

const (
	// DiskCheckSame: the look shows nothing that the decision does not
	// cover.
	DiskCheckSame DiskCheckResult = "Same"
	// DiskCheckDifferent: the look shows something that it does not.
	DiskCheckDifferent DiskCheckResult = "Different"
	// DiskCheckRefused: the stored decision could not be read, so the
	// look could not be checked against it.
	DiskCheckRefused DiskCheckResult = "Refused"
)

// DiskCheck is the last look compared with the decision, or, without
// one, with the look before it.
type DiskCheck struct {
	// OperationID is the operation that looked.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	OperationID string `json:"operationID,omitempty"`
	// At is when.
	At metav1.Time `json:"at"`
	// Result is Same, Different or Refused.
	Result DiskCheckResult `json:"result"`
	// Decision is the hash of the decision that was checked; absent when
	// the look was compared with the one before it.
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +optional
	Decision string `json:"decision,omitempty"`
	// Survey is the hash of the survey of the look.
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +optional
	Survey string `json:"survey,omitempty"`
	// Differences say in ump's words what the decision does not cover: at
	// most 32 of at most 256 characters.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=256
	// +listType=atomic
	// +optional
	Differences []string `json:"differences,omitempty"`
	// Plan is what ump's installer said it would write, as JSON, at most
	// 128 KiB, where the decision keeps the data (way keep): what it
	// formats, what stays, and where that is mounted. Its fields are ump's,
	// not meshi's; it holds no secret.
	// +kubebuilder:validation:MaxLength=131072
	// +optional
	Plan string `json:"plan,omitempty"`
}

// MeshiHostDisksSpec is what was decided about the server's disks.
type MeshiHostDisksSpec struct {
	// Decision is what may happen to the disks; absent while nobody
	// decided. The API writes it for a person with the right to install.
	// meshi writes one by itself for an install that a person asked for on a
	// server whose disks look empty, and, where nobody decided, for a new
	// server with nothing but a fresh system on its disks, where the account
	// has meshi take those (rescue.newServers). It takes away the one an
	// install used once it looked afterwards.
	// +optional
	Decision *DiskDecision `json:"decision,omitempty"`
}

// MeshiHostDisksStatus is what meshi saw on the server's disks.
type MeshiHostDisksStatus struct {
	// Survey is what the last look that went through found.
	// +optional
	Survey *DiskSurvey `json:"survey,omitempty"`
	// LastCheck is the last look compared with the decision, or, without
	// one, with the look before it.
	// +optional
	LastCheck *DiskCheck `json:"lastCheck,omitempty"`
	// Written is what the install that took the decision may write to:
	// what a retry of a half-written install counts as its leftover. It
	// goes with the decision once the install looked afterwards.
	// +optional
	Written *DisksWritten `json:"written,omitempty"`
	// Afterwards is the last look after an install: whether what was to
	// stay is there.
	// +optional
	Afterwards *DisksAfterwards `json:"afterwards,omitempty"`
	// Claimed is what the machine of a cluster that claimed the host took:
	// the server's own disks, as its installs found them. An install for
	// the machine writes it before it sends or writes anything, and the
	// machine's next ones only add to it. No install takes it away; the end of
	// the give-back does (spec.giveBack of the host).
	// +optional
	Claimed *DisksClaimed `json:"claimed,omitempty"`
}

// The most disks and partition tables status.written keeps, the most
// identities of a disk, the most places it formats, and the longest record
// of how far the installer came, in bytes.
const (
	MaxWrittenDisks  = 64
	MaxDiskIDs       = 16
	MaxWrittenPlaces = 256
	MaxWrittenRun    = 16384
)

// DisksWritten is what an install writes to, as ump's installation
// library found it in its rescue system (Checkpoint.Disks): the disks and
// the partition tables it makes.
type DisksWritten struct {
	// OperationID is the install.
	// +kubebuilder:validation:MaxLength=64
	OperationID string `json:"operationID"`
	// At is when it took the decision.
	At metav1.Time `json:"at"`
	// Disks are the disks it writes to, by their identities.
	// +kubebuilder:validation:MaxItems=64
	// +listType=atomic
	Disks []WrittenDisk `json:"disks"`
	// Tables are the GUIDs of the partition tables it makes.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=36
	// +listType=atomic
	// +optional
	Tables []string `json:"tables,omitempty"`
	// Places are the partitions and volumes it formats, by their
	// identities, where the decision keeps the data (way keep): a retry
	// knows the old root by them once it is formatted.
	// +kubebuilder:validation:MaxItems=256
	// +listType=atomic
	// +optional
	Places []DiskIdentity `json:"places,omitempty"`
	// Run is how far the install came, as JSON, where the decision keeps
	// the data and the install did not go through once it may have written:
	// ump's checkpoint, the new system's administrator and the host keys of
	// the rescue systems that the server was left in. A retry goes on from
	// it while the server still runs the same rescue system, and knows the
	// server by it. It holds no secret.
	// +kubebuilder:validation:MaxLength=16384
	// +optional
	Run string `json:"run,omitempty"`
}

// MaxClaimedTables is how many partition tables status.claimed keeps.
const MaxClaimedTables = 256

// DisksClaimed says which disks of a server belong to a cluster, whose
// machine claimed the host: what is erased of them once the cluster is done
// with the server. Nothing else says so after the install, as nobody can
// look at the disks while Talos runs.
type DisksClaimed struct {
	// Consumer is the machine that claimed the host.
	Consumer HostConsumer `json:"consumer"`
	// OperationID is its last install that came as far as this.
	// +kubebuilder:validation:MaxLength=64
	OperationID string `json:"operationID"`
	// At is when that install wrote this.
	At metav1.Time `json:"at"`
	// Disks are the server's own disks, those that the installs leave alone
	// too: neither volumes of the provider nor USB disks nor read-only ones.
	// +kubebuilder:validation:MaxItems=64
	// +listType=atomic
	Disks []WrittenDisk `json:"disks"`
	// Tables are the GUIDs that the installs give the partition tables
	// which they make.
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=36
	// +listType=atomic
	// +optional
	Tables []string `json:"tables,omitempty"`
	// Erase is there once the give-back of the server began to erase these
	// disks: ump's record of it, as text, with the places that held data and how
	// far it came. The erase goes on from it after a restart of the server, and
	// in the next try. It holds nothing that was on the disks.
	// +kubebuilder:validation:MaxLength=16384
	// +optional
	Erase string `json:"erase,omitempty"`
}

// MaxClaimedErase is the longest status.claimed.erase, in bytes.
const MaxClaimedErase = 16384

// WrittenDisk is a disk an install writes to, or one that a cluster took
// with the server, as ump names it (pkg/disks' DiskRef).
type WrittenDisk struct {
	// Key is the disk's key in the look the decision was made from, in
	// status.claimed in the one before the install wrote.
	// +kubebuilder:validation:MaxLength=64
	Key string `json:"key"`
	// IDs are its identities: serial numbers, WWIDs.
	// +kubebuilder:validation:MaxItems=16
	// +listType=atomic
	// +optional
	IDs []DiskIdentity `json:"ids,omitempty"`
	// Table is the GUID of its partition table before.
	// +kubebuilder:validation:MaxLength=36
	// +optional
	Table string `json:"table,omitempty"`
	// Model is the disk's model.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Model string `json:"model,omitempty"`
	// Size is its size in bytes.
	Size int64 `json:"size"`
	// Use is system or erase; empty in status.claimed for a disk that the
	// installs leave alone.
	// +kubebuilder:validation:MaxLength=16
	Use string `json:"use"`
}

// DiskIdentity is one identity of a disk, a partition or a volume, as ump
// writes it.
type DiskIdentity struct {
	// +kubebuilder:validation:MaxLength=32
	Kind string `json:"kind"`
	// +kubebuilder:validation:MaxLength=256
	Value string `json:"value"`
}

// AfterwardsResult is how the look after an install ended.
//
// +kubebuilder:validation:Enum=Passed;Failed;NotLooked
type AfterwardsResult string

const (
	// AfterwardsPassed: everything that was to stay is there.
	AfterwardsPassed AfterwardsResult = "Passed"
	// AfterwardsFailed: something that was to stay is not there, or not
	// mounted.
	AfterwardsFailed AfterwardsResult = "Failed"
	// AfterwardsNotLooked: nobody could look.
	AfterwardsNotLooked AfterwardsResult = "NotLooked"
)

// DisksAfterwards is the look after an install compared with the
// decision (ump's Decision.After).
type DisksAfterwards struct {
	// OperationID is the install.
	// +kubebuilder:validation:MaxLength=64
	OperationID string `json:"operationID"`
	// At is when.
	At metav1.Time `json:"at"`
	// Result is Passed, Failed or NotLooked.
	Result AfterwardsResult `json:"result"`
	// Missing say in ump's words what was to stay and is not there: at
	// most 32 of at most 256 characters.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=256
	// +listType=atomic
	// +optional
	Missing []string `json:"missing,omitempty"`
}

// MeshiHostDisks is what meshi saw on the disks of a MeshiHost's server,
// when it acquired or inspected it, and what a person decided about them.
// It has the host's name and belongs to it: the host controller writes its
// status, and deletes it once the host is gone. The status says what was
// there at the time of the look, as the server told it.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshihostdisks,singular=meshihostdisks,scope=Namespaced,categories=cluster-api;meshi,shortName=mdisks
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="Looked",type=date,JSONPath=`.status.survey.at`
// +kubebuilder:printcolumn:name="From",type=string,JSONPath=`.status.survey.from`
// +kubebuilder:printcolumn:name="Decided",type=date,JSONPath=`.spec.decision.at`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiHostDisks struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec   MeshiHostDisksSpec   `json:"spec,omitempty"`
	Status MeshiHostDisksStatus `json:"status,omitempty"`
}

// MeshiHostDisksList is a list of MeshiHostDisks.
//
// +kubebuilder:object:root=true
type MeshiHostDisksList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiHostDisks `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiHostDisks{}, &MeshiHostDisksList{})
}
