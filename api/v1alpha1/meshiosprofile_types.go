// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// MaxOSProfileYAML is the longest spec.yaml of a MeshiOSProfile: the
// CRD's limit, in characters, and the API's, in bytes.
const MaxOSProfileYAML = 65536

// MeshiOSProfileSpec is one OS profile as ump writes it.
type MeshiOSProfileSpec struct {
	// YAML is the profile: what a server becomes when ump installs it
	// (the OS, the disk layout, the users and their keys, userdata, the
	// firewall, the network), in the format of ump's profile files. Its
	// name field is left out or equals the object's name. It holds no
	// secrets: whoever reads the object reads it whole.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	YAML string `json:"yaml"`
}

// MeshiOSProfileStatus is what meshi's ump says of the profile. It is
// for display only.
type MeshiOSProfileStatus struct {
	// ObservedGeneration is the generation of the spec the last check
	// read.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions: Valid (ump takes the profile, with the named entries
	// of the storage; Unknown while the storage cannot be read).
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// OS is the profile's operating system, such as ubuntu-26.04, at
	// most 256 characters of it.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	OS string `json:"os,omitempty"`

	// Family is the OS's family, as ump's library names it, such as image.
	// +kubebuilder:validation:MaxLength=32
	// +optional
	Family string `json:"family,omitempty"`

	// Archs are the architectures the storage's catalogue names for the
	// OS (amd64, arm64), at most 16; none when it names none or could not
	// be read.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=32
	// +optional
	Archs []string `json:"archs,omitempty"`

	// Description is the first line of the profile's description, at
	// most 256 characters.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Description string `json:"description,omitempty"`
}

// MeshiOSProfile is an OS profile of your own: what a server becomes
// when it is installed, for the hosts of its namespace. Its name is the
// profile's name. ump's published profiles are not objects; meshi reads
// them from ump's storage.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshiosprofiles,scope=Namespaced,categories=cluster-api;meshi,shortName=mosp
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="OS",type=string,JSONPath=`.status.os`
// +kubebuilder:printcolumn:name="Valid",type=string,JSONPath=`.status.conditions[?(@.type=="Valid")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiOSProfile struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   MeshiOSProfileSpec   `json:"spec"`
	Status MeshiOSProfileStatus `json:"status,omitempty"`
}

// MeshiOSProfileList is a list of MeshiOSProfiles.
//
// +kubebuilder:object:root=true
type MeshiOSProfileList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiOSProfile `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiOSProfile{}, &MeshiOSProfileList{})
}
