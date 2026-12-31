// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TemplateMetadata is what the objects made from a template get besides
// what Cluster API gives them.
type TemplateMetadata struct {
	// Labels of the objects.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
	// Annotations of the objects.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// MeshiMachineTemplateResource is the MeshiMachine that a template makes.
type MeshiMachineTemplateResource struct {
	// Metadata are the labels and annotations of the MeshiMachines.
	// +optional
	Metadata *TemplateMetadata `json:"metadata,omitempty"`

	// Spec is the spec of the MeshiMachines. It cannot be changed: make a new
	// template, and name it where the old one is named.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec.template.spec is immutable: make a new template and name that one"
	// +required
	Spec MeshiMachineSettings `json:"spec"`
}

// MeshiMachineTemplateSpec holds the template.
type MeshiMachineTemplateSpec struct {
	// Template is what Cluster API copies for every new machine.
	// +required
	Template MeshiMachineTemplateResource `json:"template"`
}

// MeshiMachineTemplate is what Cluster API makes MeshiMachines from: a
// control plane or a MachineDeployment names it.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=meshimachinetemplates,scope=Namespaced,categories=cluster-api;meshi,shortName=mmtemplate
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:metadata:labels="cluster.x-k8s.io/v1beta2=v1alpha1"
// +kubebuilder:metadata:labels="clusterctl.cluster.x-k8s.io="
// +kubebuilder:printcolumn:name="Profile",type=string,JSONPath=`.spec.template.spec.osProfile.name`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiMachineTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec MeshiMachineTemplateSpec `json:"spec"`
}

// MeshiMachineTemplateList is a list of MeshiMachineTemplates.
//
// +kubebuilder:object:root=true
type MeshiMachineTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiMachineTemplate `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiMachineTemplate{}, &MeshiMachineTemplateList{})
}
