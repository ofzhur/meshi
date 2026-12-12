// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ProviderType is the ump provider type of an ISP account.
//
// +kubebuilder:validation:Enum=hetzner-robot;hetzner-cloud
type ProviderType string

const (
	// ProviderHetznerRobot is Hetzner's dedicated servers (Robot web service).
	ProviderHetznerRobot ProviderType = "hetzner-robot"
	// ProviderHetznerCloud is the servers of a Hetzner Cloud project.
	ProviderHetznerCloud ProviderType = "hetzner-cloud"
)

// SupportedProviderTypes are the provider types this version of meshi
// takes accounts of, in display order.
var SupportedProviderTypes = []ProviderType{ProviderHetznerRobot, ProviderHetznerCloud}

// SecretReference names a Secret in the namespace of the object that
// refers to it.
type SecretReference struct {
	// Name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// LocalReference names an object in the same namespace.
type LocalReference struct {
	// Name of the object.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// MeshiAccountSpec is an ISP account whose servers meshi keeps in its
// inventory.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.type) || self.type == oldSelf.type",message="type is immutable"
type MeshiAccountSpec struct {
	// Type is the ump provider type of the account.
	Type ProviderType `json:"type"`

	// CredentialsRef names the Secret, in the account's namespace, whose
	// data keys are the settings of the provider type: login and password
	// for hetzner-robot, token for hetzner-cloud; url overrides the API's
	// base URL (a proxy, a test).
	CredentialsRef SecretReference `json:"credentialsRef"`

	// SyncInterval is how often the account's servers are listed. The
	// default is the manager's (15m). Hetzner Robot allows 200 requests
	// an hour per account; a listing costs one plus one per server.
	// +kubebuilder:validation:Format=duration
	// +optional
	SyncInterval *metav1.Duration `json:"syncInterval,omitempty"`

	// Paused stops the account's syncs and its hosts' operations.
	// +optional
	Paused bool `json:"paused,omitempty"`

	// Description is free text for the operators.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Description string `json:"description,omitempty"`

	// HostLabels are put on every MeshiHost of the account, for host
	// selectors. Keys under meshi.zhurko.de/ are meshi's own and refused.
	// +optional
	HostLabels map[string]string `json:"hostLabels,omitempty"`

	// Inspection, when set, lets meshi log in to the account's servers
	// over SSH with a key and read what hardware they have (read-only
	// commands: /proc, lsblk, ip). Hosts are inspected on request, and
	// by themselves when Auto is set.
	// +optional
	Inspection *InspectionSpec `json:"inspection,omitempty"`
}

// InspectionSpec configures the hardware inspection over SSH.
type InspectionSpec struct {
	// SSHKeyRef names a Secret in the account's namespace holding the
	// private key under ssh-privatekey (type kubernetes.io/ssh-auth).
	SSHKeyRef SecretReference `json:"sshKeyRef"`

	// User is the login name; root by default.
	// +kubebuilder:default=root
	// +optional
	User string `json:"user,omitempty"`

	// Port is the SSH port; 22 by default.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=22
	// +optional
	Port int32 `json:"port,omitempty"`

	// Auto inspects, by itself, every running host of the account whose
	// hardware no inspection has read yet.
	// +optional
	Auto bool `json:"auto,omitempty"`
}

// MeshiAccountStatus is what the last syncs of the account found.
type MeshiAccountStatus struct {
	// ObservedGeneration is the generation the status is about.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions: Ready (credentials resolved and the provider built) and
	// Synced (the last listing went through).
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// LastSyncTime is when the last successful listing finished.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// LastSyncAttempt is when the last listing, successful or not, finished.
	// +optional
	LastSyncAttempt *metav1.Time `json:"lastSyncAttempt,omitempty"`

	// LastSyncError is the error of the last listing; empty when it went
	// through.
	// +optional
	LastSyncError string `json:"lastSyncError,omitempty"`

	// LastSyncRequest is the value of the sync-requested annotation the
	// last sync answered.
	// +optional
	LastSyncRequest string `json:"lastSyncRequest,omitempty"`

	// Hosts is the number of servers the last successful listing found.
	// +optional
	Hosts int32 `json:"hosts,omitempty"`

	// Capabilities are what ump says the account's provider can do
	// (inventory, describe, power, rescue, rename, rdns, hardware).
	// +optional
	Capabilities []string `json:"capabilities,omitempty"`
}

// MeshiAccount is an ISP account (a Hetzner Robot web service user, a
// Hetzner Cloud project) whose servers meshi lists into its inventory as
// MeshiHosts.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshiaccounts,scope=Namespaced,categories=cluster-api;meshi,shortName=macct
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Hosts",type=integer,JSONPath=`.status.hosts`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Synced",type=string,JSONPath=`.status.conditions[?(@.type=="Synced")].status`
// +kubebuilder:printcolumn:name="Last Sync",type=date,JSONPath=`.status.lastSyncTime`
// +kubebuilder:printcolumn:name="Paused",type=boolean,JSONPath=`.spec.paused`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiAccount struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   MeshiAccountSpec   `json:"spec,omitempty"`
	Status MeshiAccountStatus `json:"status,omitempty"`
}

// MeshiAccountList is a list of MeshiAccounts.
//
// +kubebuilder:object:root=true
type MeshiAccountList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiAccount `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiAccount{}, &MeshiAccountList{})
}
