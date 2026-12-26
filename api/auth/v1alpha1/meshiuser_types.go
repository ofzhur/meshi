// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// FinalizerCredentials is on every local MeshiUser: meshi destroys the
// user's credentials (the Secret meshi-auth-users-<uid>, or its Vault
// item) before the object goes. A user deleted while meshi does not run
// keeps the finalizer until meshi runs again or someone removes it.
const FinalizerCredentials = Group + "/credentials"

// AnnotationCredentialReset on a MeshiUser asks for a credential reset
// through Kubernetes, for whoever has rights in meshi's namespace but no
// user-admin: its value is a CredentialReset in JSON. meshi handles each
// ID once: it makes a temporary password, writes it into the Secret
// meshi-auth-resets-<uid>, clears the lockout, records the ID in
// status.observedResetID and removes the annotation.
const AnnotationCredentialReset = Group + "/credential-reset"

// AnnotationFirstAdministrator marks the first administrator
// (local.bootstrap.username) and the role bindings meshi made for them. On
// the MeshiUser it holds the UIDs of these MeshiRoleBindings, separated by
// commas: they were made, once, and meshi does not make them again, whatever
// becomes of them. On such a MeshiRoleBinding it holds the UID of the
// MeshiUser it was made for, and it goes with that user.
const AnnotationFirstAdministrator = Group + "/first-administrator"

// AnnotationUnfinished marks the first administrator from the moment meshi
// begins to make them until there is a one-time password to sign in with. When
// meshi is ended in between, it makes the user anew at its next start.
const AnnotationUnfinished = Group + "/unfinished"

// AnnotationSignInGroups on a MeshiUser of an identity provider holds those
// groups of the user's last sign-in that a role binding names, as a JSON list.
// They say whether the user can manage access through a group while no session
// of theirs is there (users.inactiveAfter spares the last who can); they give
// nothing.
const AnnotationSignInGroups = Group + "/sign-in-groups"

// Lengths of a reset's reason, in characters; the API asks the same of
// resets by a user-admin.
const (
	MinReasonLength = 3
	MaxReasonLength = 500
)

// maxResetIDLength bounds a reset's ID (it is stored in
// status.observedResetID).
const maxResetIDLength = 128

// UserType says how a user signs in.
//
// +kubebuilder:validation:Enum=Local;External
type UserType string

const (
	// UserLocal signs in with a password and TOTP that meshi keeps.
	UserLocal UserType = "Local"
	// UserExternal signs in at an identity provider. meshi creates the
	// user at the first sign-in that a binding allows.
	UserExternal UserType = "External"
)

// UserState is a user's state, as meshi last wrote it.
//
// +kubebuilder:validation:Enum=Active;Locked;Disabled;Inactive;PendingPasswordChange;NoCredentials
type UserState string

const (
	// UserActive may sign in.
	UserActive UserState = "Active"
	// UserLocked has status.lockedUntil in the future: sign-in is
	// refused with the same answer as a wrong password.
	UserLocked UserState = "Locked"
	// UserDisabled has spec.disabled: sign-in is refused and the user's
	// sessions end at once.
	UserDisabled UserState = "Disabled"
	// UserInactive has not signed in for users.inactiveAfter: sign-in is
	// refused until a user-admin reactivates the user.
	UserInactive UserState = "Inactive"
	// UserPendingPasswordChange holds a temporary password: the next
	// sign-in ends with a password change.
	UserPendingPasswordChange UserState = "PendingPasswordChange"
	// UserNoCredentials is a local user without a password (made with
	// kubectl): sign-in is refused until a reset.
	UserNoCredentials UserState = "NoCredentials"
)

// MeshiUserSpec is a person who signs in to meshi.
//
// +kubebuilder:validation:XValidation:rule="self.type == 'External' ? has(self.external) : !has(self.external)",message="external is set for External users only"
// +kubebuilder:validation:XValidation:rule="self.type == oldSelf.type",message="type is immutable"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.external) || (has(self.external) && self.external == oldSelf.external)",message="external is immutable"
type MeshiUserSpec struct {
	// Type is Local (password and TOTP kept by meshi) or External (an
	// identity provider's user). It cannot change.
	Type UserType `json:"type"`

	// DisplayName is the person's name for display. meshi updates it at
	// each sign-in of an External user.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	DisplayName string `json:"displayName,omitempty"`

	// Email is a contact address of a local user. It is not used to sign
	// in and matches no binding.
	// +kubebuilder:validation:MaxLength=254
	// +optional
	Email string `json:"email,omitempty"`

	// Disabled refuses every sign-in of the user and ends the user's
	// sessions at once. Disable rather than delete a provider user who
	// still matches a Group binding: a deleted one comes back at the
	// next sign-in.
	// +optional
	Disabled bool `json:"disabled,omitempty"`

	// External is the identity at the provider; set for External users
	// only, and it cannot change.
	// +optional
	External *ExternalIdentity `json:"external,omitempty"`
}

// ExternalIdentity is a provider user's identity: the provider and its
// stable subject, never a name or an email that can change.
type ExternalIdentity struct {
	// Provider is the identity provider's ID in auth.yaml.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Provider string `json:"provider"`

	// Subject is the provider's stable identifier of the person: sub;
	// <tid>/<oid> for Microsoft Entra ID; the numeric user ID for GitHub.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Subject string `json:"subject"`

	// Email is the verified email an Email binding matched when it made
	// the user. It stays pinned to this subject: another subject of the
	// same provider with this email is refused (identity_conflict).
	// +kubebuilder:validation:MaxLength=254
	// +optional
	Email string `json:"email,omitempty"`
}

// MeshiUserStatus is what meshi knows of a user's sign-ins and
// credentials. The credentials themselves are in a Secret (local users).
type MeshiUserStatus struct {
	// State is the user's state as meshi last wrote it; sign-in checks it
	// again.
	// +optional
	State UserState `json:"state,omitempty"`

	// Access summarises the user's roles for kubectl, as
	// "admin(*), viewer(team-a,team-b)". The leader keeps it.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Access string `json:"access,omitempty"`

	// Username is the provider's user name at the last sign-in of an
	// External user, for display only.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Username string `json:"username,omitempty"`

	// LastSignIn is the user's last complete sign-in.
	// +optional
	LastSignIn *SignInRecord `json:"lastSignIn,omitempty"`

	// Password is the state of a local user's password.
	// +optional
	Password *PasswordStatus `json:"password,omitempty"`

	// MFA is the state of a local user's second factor.
	// +optional
	MFA *MFAStatus `json:"mfa,omitempty"`

	// FailedAttempts counts failed sign-ins of a local user (passwords,
	// TOTP codes and recovery codes alike) since the last complete
	// sign-in or lockout.
	// +kubebuilder:validation:Minimum=0
	// +optional
	FailedAttempts int32 `json:"failedAttempts,omitempty"`

	// LockedUntil is the end of a lockout.
	// +optional
	LockedUntil *metav1.Time `json:"lockedUntil,omitempty"`

	// CredentialGeneration goes up when the user's credentials are reset
	// or changed, or the user is disabled: every session of an older
	// generation ends.
	// +kubebuilder:validation:Minimum=0
	// +optional
	CredentialGeneration int64 `json:"credentialGeneration,omitempty"`

	// ObservedResetID is the ID of the last credential-reset annotation
	// meshi handled.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	ObservedResetID string `json:"observedResetID,omitempty"`

	// ReactivatedAt is when a user-admin last reactivated the user.
	// Inactivity counts from the newest of the last sign-in, this time
	// and the user's creation.
	// +optional
	ReactivatedAt *metav1.Time `json:"reactivatedAt,omitempty"`

	// CreatedBy is the principal that made the user: "user:alice", or
	// "meshi" for provider users and the bootstrap user.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	CreatedBy string `json:"createdBy,omitempty"`

	// Conditions of the user.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// SignInRecord is one sign-in.
type SignInRecord struct {
	// Time of the sign-in.
	Time metav1.Time `json:"time"`

	// Method is local, oidc or github.
	// +kubebuilder:validation:Enum=local;oidc;github
	Method string `json:"method"`

	// Provider is the identity provider's ID (methods oidc and github).
	// +kubebuilder:validation:MaxLength=32
	// +optional
	Provider string `json:"provider,omitempty"`

	// Address is the source address of the sign-in.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Address string `json:"address,omitempty"`

	// Claims are the names (never the values) of the claims the provider
	// sent, for checking a claim mapping.
	// +kubebuilder:validation:MaxItems=128
	// +kubebuilder:validation:items:MaxLength=256
	// +listType=atomic
	// +optional
	Claims []string `json:"claims,omitempty"`
}

// PasswordStatus is the state of a local user's password.
type PasswordStatus struct {
	// ChangedAt is when the password was last set.
	// +optional
	ChangedAt *metav1.Time `json:"changedAt,omitempty"`

	// ExpiresAt is when a temporary password stops working, or when a
	// password older than password.maxAge must change.
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`

	// MustChange is set while the password is temporary (after a reset,
	// a creation or the bootstrap) or too old: the next sign-in ends with
	// a password change.
	// +optional
	MustChange bool `json:"mustChange,omitempty"`
}

// MFAStatus is the state of a local user's second factor.
type MFAStatus struct {
	// TOTP says whether the user has enrolled a TOTP authenticator.
	TOTP bool `json:"totp"`

	// EnrolledAt is when the user enrolled it.
	// +optional
	EnrolledAt *metav1.Time `json:"enrolledAt,omitempty"`

	// LastStep is the 30-second step of the last TOTP code accepted:
	// meshi takes a code only for a later step, so a code works once.
	// +kubebuilder:validation:Minimum=0
	// +optional
	LastStep int64 `json:"lastStep,omitempty"`

	// RecoveryCodesLeft is the number of unused recovery codes.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10
	// +optional
	RecoveryCodesLeft int32 `json:"recoveryCodesLeft,omitempty"`
}

// MeshiUser is a person who signs in to meshi: a local user, whose
// password and TOTP seed meshi keeps in a Secret, or an identity
// provider's user, made at the first sign-in that a binding allows. A
// user holds no role by itself; MeshiRoleBindings give roles.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshiusers,scope=Namespaced,categories=meshi-auth,shortName=muser
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Display",type=string,JSONPath=`.spec.displayName`
// +kubebuilder:printcolumn:name="Access",type=string,JSONPath=`.status.access`
// +kubebuilder:printcolumn:name="MFA",type=boolean,JSONPath=`.status.mfa.totp`
// +kubebuilder:printcolumn:name="Last sign-in",type=date,JSONPath=`.status.lastSignIn.time`
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=`.status.state`
type MeshiUser struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   MeshiUserSpec   `json:"spec"`
	Status MeshiUserStatus `json:"status,omitempty"`
}

// MeshiUserList is a list of MeshiUsers.
//
// +kubebuilder:object:root=true
type MeshiUserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiUser `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiUser{}, &MeshiUserList{})
}

// CredentialReset is the value of the credential-reset annotation:
//
//	{"id":"2026-12-12-1","mfa":true,"reason":"lost phone, ticket 123"}
//
// +kubebuilder:object:generate=false
type CredentialReset struct {
	// ID identifies the request; meshi handles each ID once.
	ID string `json:"id"`
	// MFA also removes the user's TOTP and recovery codes.
	MFA bool `json:"mfa,omitempty"`
	// Reason is recorded in the audit log: 3 to 500 characters.
	Reason string `json:"reason"`
}

// ParseCredentialReset reads a credential-reset annotation's value.
// Unknown fields are refused, so that a misspelt "mfa" does not reset
// the password alone.
func ParseCredentialReset(value string) (*CredentialReset, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(value)))
	dec.DisallowUnknownFields()
	var r CredentialReset
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("credential reset: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("credential reset: more than one JSON value")
	}
	switch n := utf8.RuneCountInString(r.Reason); {
	case r.ID == "":
		return nil, fmt.Errorf("credential reset: id is empty")
	case len(r.ID) > maxResetIDLength:
		return nil, fmt.Errorf("credential reset: id is longer than %d bytes", maxResetIDLength)
	case n < MinReasonLength || n > MaxReasonLength:
		return nil, fmt.Errorf("credential reset: reason must be %d to %d characters, not %d", MinReasonLength, MaxReasonLength, n)
	}
	return &r, nil
}

// String renders the request as the annotation's value.
func (r CredentialReset) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}
