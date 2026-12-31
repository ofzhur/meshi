// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ControlPlaneEndpoint is where a cluster's API server answers.
type ControlPlaneEndpoint struct {
	// Host is a DNS name or an address.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +required
	Host string `json:"host"`
	// Port is the port there.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +required
	Port int32 `json:"port"`
}

// MeshiClusterSpec is what a cluster of your own servers needs besides them.
type MeshiClusterSpec struct {
	// ControlPlaneEndpoint is where the cluster's API server answers: a name
	// or an address that leads to its control plane. You give it, meshi makes
	// none. It may be on the Cluster (spec.controlPlaneEndpoint) instead.
	// +optional
	ControlPlaneEndpoint *ControlPlaneEndpoint `json:"controlPlaneEndpoint,omitempty"`

	// FailureDomains are the locations that the control plane is spread
	// over, as the label meshi.zhurko.de/location of the hosts names them.
	// meshi does not take them from the inventory: a new server elsewhere
	// must not change where a control plane goes.
	// +listType=set
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`
	// +optional
	FailureDomains []string `json:"failureDomains,omitempty"`
}

// ClusterFailureDomain is one failure domain as Cluster API reads it.
type ClusterFailureDomain struct {
	// Name is the location.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +required
	Name string `json:"name"`
	// ControlPlane says that control plane machines may go there.
	// +optional
	ControlPlane bool `json:"controlPlane,omitempty"`
}

// ClusterInitialization is how far a cluster's own part is.
type ClusterInitialization struct {
	// Provisioned is true once the endpoint is known; it stays true.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`
}

// MeshiClusterStatus is what Cluster API reads of a cluster.
type MeshiClusterStatus struct {
	// Initialization says whether the machines may begin.
	// +optional
	Initialization *ClusterInitialization `json:"initialization,omitempty"`

	// FailureDomains are those of the spec.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	// +optional
	FailureDomains []ClusterFailureDomain `json:"failureDomains,omitempty"`

	// Conditions: Ready (the endpoint is known), Paused.
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// MeshiCluster is the infrastructure of a Cluster of Cluster API whose
// machines are hosts of meshi's inventory.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshiclusters,scope=Namespaced,categories=cluster-api;meshi,shortName=mcluster
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta2=v1alpha1"
// +kubebuilder:metadata:labels="clusterctl.cluster.x-k8s.io="
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.metadata.labels.cluster\.x-k8s\.io/cluster-name`
// +kubebuilder:printcolumn:name="Endpoint",type=string,JSONPath=`.spec.controlPlaneEndpoint.host`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +optional
	Spec   MeshiClusterSpec   `json:"spec,omitempty"`
	Status MeshiClusterStatus `json:"status,omitempty"`
}

// MeshiClusterList is a list of MeshiClusters.
//
// +kubebuilder:object:root=true
type MeshiClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiCluster{}, &MeshiClusterList{})
}
