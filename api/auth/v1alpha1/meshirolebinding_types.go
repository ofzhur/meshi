// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Roles a binding can give. Their permissions are in internal/auth/authz.
const (
	// RoleViewer reads the inventory.
	RoleViewer = "viewer"
	// RoleOperator also runs host actions, changes hosts and syncs
	// accounts.
	RoleOperator = "operator"
	// RoleAdmin also forces actions, deletes hosts and writes accounts
	// and their credentials.
	RoleAdmin = "admin"
	// RoleUserAdmin manages users, bindings and sessions, in all
	// namespaces only. It holds no inventory permission.
	RoleUserAdmin = "user-admin"
)

// AllNamespaces in a binding's namespaces stands for every namespace meshi
// serves (with --watch-namespaces, those).
const AllNamespaces = "*"

// SubjectKind says what a binding's subject matches.
//
// +kubebuilder:validation:Enum=User;Group;Email;Subject
type SubjectKind string

const (
	// SubjectUser matches the MeshiUser of that name.
	SubjectUser SubjectKind = "User"
	// SubjectGroup matches a person whose provider listed that group at
	// sign-in.
	SubjectGroup SubjectKind = "Group"
	// SubjectEmail matches a person whose verified email it is, at
	// providers that verify emails (not Microsoft Entra ID, not GitHub).
	// The first subject seen with that email is pinned.
	SubjectEmail SubjectKind = "Email"
	// SubjectSubject matches the provider's stable subject of a person.
	SubjectSubject SubjectKind = "Subject"
)

// MeshiRoleBindingSpec gives one role in a list of namespaces to a list
// of subjects.
//
// +kubebuilder:validation:XValidation:rule="self.role != 'user-admin' || self.namespaces == ['*']",message="user-admin applies to all namespaces: namespaces must be [\"*\"]"
// +kubebuilder:validation:XValidation:rule="!('*' in self.namespaces) || self.namespaces.size() == 1",message="\"*\" stands alone: all namespaces, or a list of names"
type MeshiRoleBindingSpec struct {
	// Role is viewer, operator, admin or user-admin.
	// +kubebuilder:validation:Enum=viewer;operator;admin;user-admin
	Role string `json:"role"`

	// Namespaces where the role applies: ["*"] for all, or namespace
	// names. user-admin applies to all namespaces only.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^([*]|[a-z0-9]([-a-z0-9]*[a-z0-9])?)$`
	// +listType=set
	Namespaces []string `json:"namespaces"`

	// Subjects who hold the role.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=256
	// +listType=atomic
	Subjects []Subject `json:"subjects"`

	// Description is free text for the people who review access.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Description string `json:"description,omitempty"`

	// ExpiresAt, when set and past, makes the binding grant nothing. meshi
	// does not delete it; it shows it as expired.
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
}

// Subject is who a binding names: a user by name, or a provider's group,
// verified email or subject. Group names are the provider's values,
// unprefixed: GitHub "<org>" and "<org>/<team-slug>" (compared without
// case), Entra group object IDs and "role:<app role>", GitLab full group
// paths, Keycloak "/<group>" with full group paths on.
//
// +kubebuilder:validation:XValidation:rule="self.kind == 'User' ? !has(self.provider) : has(self.provider)",message="provider is set for Group, Email and Subject, not for User"
type Subject struct {
	// Kind is User, Group, Email or Subject.
	Kind SubjectKind `json:"kind"`

	// Provider is the identity provider's ID in auth.yaml; for Group,
	// Email and Subject only.
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +optional
	Provider string `json:"provider,omitempty"`

	// Name is the user's name, the group, the email or the subject.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Name string `json:"name"`
}

// MeshiRoleBinding gives a role in some namespaces, or all, to users,
// groups, emails or subjects of identity providers. Bindings made with
// kubectl apply as they are: meshi's API checks that nobody grants more
// than they hold, but Kubernetes RBAC alone guards the objects, so write
// access to them in meshi's namespace equals full control of meshi.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=meshirolebindings,scope=Namespaced,categories=meshi-auth,shortName=mrb
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="Role",type=string,JSONPath=`.spec.role`
// +kubebuilder:printcolumn:name="Namespaces",type=string,JSONPath=`.spec.namespaces`
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.spec.expiresAt`
type MeshiRoleBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec MeshiRoleBindingSpec `json:"spec"`
}

// MeshiRoleBindingList is a list of MeshiRoleBindings.
//
// +kubebuilder:object:root=true
type MeshiRoleBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiRoleBinding `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiRoleBinding{}, &MeshiRoleBindingList{})
}
