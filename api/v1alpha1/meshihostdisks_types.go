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
	// DisksNotLooked: every look so far failed, or what is kept of one
	// cannot be read by this meshi.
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
}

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

// MeshiHostDisksSpec is empty.
type MeshiHostDisksSpec struct{}

// MeshiHostDisksStatus is what meshi saw on the server's disks.
type MeshiHostDisksStatus struct {
	// Survey is what the last look that went through found.
	// +optional
	Survey *DiskSurvey `json:"survey,omitempty"`
}

// MeshiHostDisks is what meshi saw on the disks of a MeshiHost's server,
// when it acquired or inspected it. It has the host's name and belongs to
// it: the host controller writes it, and deletes it once the host is gone.
// It says what was there at the time of the look, as the server told it.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshihostdisks,singular=meshihostdisks,scope=Namespaced,categories=cluster-api;meshi,shortName=mdisks
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="Looked",type=date,JSONPath=`.status.survey.at`
// +kubebuilder:printcolumn:name="From",type=string,JSONPath=`.status.survey.from`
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
