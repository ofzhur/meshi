// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package v1alpha1 holds the API types of CAPSHI, the Cluster API
// infrastructure provider "meshi": the inventory of servers that ISP
// accounts hold (MeshiAccount, MeshiHost), what meshi saw on the servers'
// disks (MeshiHostDisks), and OS profiles of your own (MeshiOSProfile).
//
// +kubebuilder:object:generate=true
// +groupName=infrastructure.cluster.x-k8s.io
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is the group and version of the meshi API types.
	GroupVersion = schema.GroupVersion{Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha1"}

	// SchemeBuilder registers the types with a scheme.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types of this group-version to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
