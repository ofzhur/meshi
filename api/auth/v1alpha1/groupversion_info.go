// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package v1alpha1 holds the API types of meshi's authentication: the
// people who sign in (MeshiUser), the roles they hold (MeshiRoleBinding)
// and their sign-in sessions (MeshiSession).
//
// All three live in meshi's own namespace (--system-namespace) and
// nowhere else; meshi ignores them in other namespaces. They are kept out
// of the Cluster API group: they are not infrastructure. Identity
// providers, policies and static bindings are not objects but the file
// auth.yaml (internal/auth/config).
//
// +kubebuilder:object:generate=true
// +groupName=auth.meshi.zhurko.de
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

// Group is the API group of the authentication types, and the prefix of
// their finalizers and annotations.
const Group = "auth.meshi.zhurko.de"

var (
	// GroupVersion is the group and version of the authentication types.
	GroupVersion = schema.GroupVersion{Group: Group, Version: "v1alpha1"}

	// SchemeBuilder registers the types with a scheme.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types of this group-version to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
