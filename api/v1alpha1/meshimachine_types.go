// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// MaxMachineName is the longest name of a MeshiMachine: it can become the
// name of the server, and stands in what meshi records of who asked.
const MaxMachineName = 63

// Conditions of the kinds for Cluster API.
const (
	// ConditionHostClaimed (MeshiMachine): a host of the inventory is this
	// machine's. While it is False, its reason says what the machine waits
	// for.
	ConditionHostClaimed = "HostClaimed"
	// ConditionPaused (MeshiCluster, MeshiMachine): the Cluster or the object
	// is paused, and meshi writes nothing else to it.
	ConditionPaused = "Paused"
)

// Reasons of the conditions of a MeshiCluster and a MeshiMachine.
const (
	// ReasonWaitingForCluster: Cluster API has not linked the object to its
	// Cluster or Machine yet, or the cluster's own part is not provisioned.
	ReasonWaitingForCluster = "WaitingForCluster"
	// ReasonNoEndpoint: neither the MeshiCluster nor its Cluster has an
	// endpoint for the control plane.
	ReasonNoEndpoint = "NoEndpoint"
	// ReasonEndpointKnown: the endpoint is known, which is all that a
	// MeshiCluster needs.
	ReasonEndpointKnown = "EndpointKnown"
	// ReasonWaitingForBootstrapData: the machine configuration is not there
	// yet.
	ReasonWaitingForBootstrapData = "WaitingForBootstrapData"
	// ReasonWaitingForControlPlane: a worker waits until the control plane
	// answers.
	ReasonWaitingForControlPlane = "WaitingForControlPlane"
	// ReasonWrongConfig: the machine configuration cannot be installed.
	ReasonWrongConfig = "WrongConfig"
	// ReasonWrongProfile: the OS profile cannot be installed.
	ReasonWrongProfile = "WrongProfile"
	// ReasonWaitingForStorage: ump's storage, which has the OS profiles, cannot
	// be read now, so nobody knows whether the profile and the machine
	// configuration are right.
	ReasonWaitingForStorage = "WaitingForStorage"
	// ReasonForeignProviderID: somebody else than meshi wrote
	// spec.providerID.
	ReasonForeignProviderID = "ForeignProviderID"
	// ReasonNoHost: no host of the inventory fits and is free.
	ReasonNoHost = "NoHost"
	// ReasonClaimsNone: a host fits, and this version of meshi claims none
	// yet.
	ReasonClaimsNone = "ClaimsNone"
)

// DisksOnReturn is what happens to a server's disks when its machine goes.
//
// +kubebuilder:validation:Enum=Erase;Keep
type DisksOnReturn string

const (
	// DisksErase erases them.
	DisksErase DisksOnReturn = "Erase"
	// DisksKeep leaves them as they are.
	DisksKeep DisksOnReturn = "Keep"
)

// MachineOSProfile names the OS profile that a machine is installed with.
type MachineOSProfile struct {
	// Name is the profile's name: one of ump's published Talos profiles, or a
	// MeshiOSProfile of your own.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +required
	Name string `json:"name"`

	// Source says where the profile is: published (the default), or own, a
	// MeshiOSProfile in the namespace of the inventory.
	// +kubebuilder:validation:Enum=published;own
	// +kubebuilder:default=published
	// +optional
	Source string `json:"source,omitempty"`
}

// MeshiMachineSettings are what a MeshiMachine and its template share.
type MeshiMachineSettings struct {
	// HostSelector says which hosts of the inventory may become the machine,
	// by their labels. An empty one, which would take any, is refused.
	// +kubebuilder:validation:XValidation:rule="(has(self.matchLabels) && self.matchLabels.size() > 0) || (has(self.matchExpressions) && self.matchExpressions.size() > 0)",message="an empty selector would take any host: say which in matchLabels or matchExpressions"
	// +kubebuilder:validation:XValidation:rule="!has(self.matchExpressions) || self.matchExpressions.all(e, e.operator in ['In', 'NotIn'] ? has(e.values) && e.values.size() > 0 : e.operator in ['Exists', 'DoesNotExist'] && (!has(e.values) || e.values.size() == 0))",message="an operator is In or NotIn, with values, or Exists or DoesNotExist, without values"
	// +required
	HostSelector metav1.LabelSelector `json:"hostSelector"`

	// OSProfile is what the server is installed with: a Talos profile.
	// +required
	OSProfile MachineOSProfile `json:"osProfile"`

	// NetworkFromConfig says that the network in the machine configuration is
	// right as it is, also where it does not name the server's address.
	// +kubebuilder:default=false
	// +optional
	NetworkFromConfig bool `json:"networkFromConfig,omitempty"`

	// DisksOnReturn is what happens to the server's disks when the machine
	// goes: Erase (the default) or Keep.
	// +kubebuilder:default=Erase
	// +optional
	DisksOnReturn DisksOnReturn `json:"disksOnReturn,omitempty"`
}

// MeshiMachineSpec says which hosts may become a machine, and with what
// system.
//
// +kubebuilder:validation:XValidation:rule="self.hostSelector == oldSelf.hostSelector",message="hostSelector is immutable"
// +kubebuilder:validation:XValidation:rule="self.osProfile == oldSelf.osProfile",message="osProfile is immutable"
// +kubebuilder:validation:XValidation:rule="self.networkFromConfig == oldSelf.networkFromConfig",message="networkFromConfig is immutable"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.providerID) || (has(self.providerID) && self.providerID == oldSelf.providerID)",message="providerID is immutable once it is set"
type MeshiMachineSpec struct {
	MeshiMachineSettings `json:",inline"`

	// ProviderID is the name under which Cluster API finds the machine's
	// Node. meshi sets it; never set it yourself.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	// +optional
	ProviderID string `json:"providerID,omitempty"`
}

// MeshiMachineStatus is what meshi says of a machine.
type MeshiMachineStatus struct {
	// Conditions: Ready, HostClaimed (a host is this machine's; else what it
	// waits for), Paused.
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// MeshiMachine is the infrastructure of a Machine of Cluster API: a host of
// meshi's inventory. Cluster API makes them from a MeshiMachineTemplate.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshimachines,scope=Namespaced,categories=cluster-api;meshi,shortName=mmachine
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta2=v1alpha1"
// +kubebuilder:metadata:labels="clusterctl.cluster.x-k8s.io="
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 63",message="the name of a MeshiMachine has at most 63 characters: it can become the server's name"
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.metadata.labels.cluster\.x-k8s\.io/cluster-name`
// +kubebuilder:printcolumn:name="Provider ID",type=string,JSONPath=`.spec.providerID`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiMachine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   MeshiMachineSpec   `json:"spec"`
	Status MeshiMachineStatus `json:"status,omitempty"`
}

// MeshiMachineList is a list of MeshiMachines.
//
// +kubebuilder:object:root=true
type MeshiMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiMachine `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiMachine{}, &MeshiMachineList{})
}
