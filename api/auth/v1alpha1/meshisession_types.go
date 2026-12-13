// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Limits of a sign-in's groups (MeshiSessionSpec.Groups), as the CRD's
// schema has them: the identity providers and the session store keep to
// these. TestGroupLimits checks them against the generated CRD.
const (
	// MaxGroups is the most groups of a sign-in.
	MaxGroups = 1000
	// MaxGroupLength is the longest group name, in bytes.
	MaxGroupLength = 512
)

// SessionKind says whose a session is.
//
// +kubebuilder:validation:Enum=User;Token
type SessionKind string

const (
	// SessionUser is a MeshiUser's session.
	SessionUser SessionKind = "User"
	// SessionToken is a shared token exchanged for a session in the UI.
	SessionToken SessionKind = "Token"
)

// Sign-in methods of a session (spec.method) and of a sign-in record.
const (
	MethodToken  = "token"
	MethodLocal  = "local"
	MethodOIDC   = "oidc"
	MethodGitHub = "github"
)

// MeshiSessionSpec is a sign-in session. It never changes: activity goes
// into the status, and a session ends by deletion.
//
// The browser's cookie holds the session's name and a secret; the record
// holds the SHA-256 of the secret (verifier) and an HMAC of every other
// field (mac), so a record written by anyone but meshi is refused.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="a session is immutable"
// +kubebuilder:validation:XValidation:rule="self.kind == 'User' ? (has(self.user) && !has(self.tokenRole)) : (has(self.tokenRole) && !has(self.user))",message="user is set for User sessions, tokenRole for Token sessions"
// +kubebuilder:validation:XValidation:rule="(self.kind == 'Token') == (self.method == 'token')",message="Token sessions, and only they, have method token"
type MeshiSessionSpec struct {
	// Kind is User or Token.
	Kind SessionKind `json:"kind"`

	// User is the MeshiUser of a User session.
	// +optional
	User *UserRef `json:"user,omitempty"`

	// TokenRole is the role of a Token session's shared token: admin or
	// viewer.
	// +kubebuilder:validation:Enum=admin;viewer
	// +optional
	TokenRole string `json:"tokenRole,omitempty"`

	// TokenFingerprint is an HMAC of the token with the keyring's
	// token-fingerprint key: a changed token file ends the session.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	TokenFingerprint string `json:"tokenFingerprint,omitempty"`

	// Method is how the person signed in: token, local, oidc or github.
	// +kubebuilder:validation:Enum=token;local;oidc;github
	Method string `json:"method"`

	// Provider is the identity provider's ID (methods oidc and github).
	// +kubebuilder:validation:MaxLength=32
	// +optional
	Provider string `json:"provider,omitempty"`

	// Groups are the provider's groups at sign-in, at most 1,000. They do
	// not change until the next sign-in.
	// +kubebuilder:validation:MaxItems=1000
	// +kubebuilder:validation:items:MaxLength=512
	// +listType=atomic
	// +optional
	Groups []string `json:"groups,omitempty"`

	// MFA says whether a second factor was used: meshi's TOTP, or the
	// provider's MFA claim.
	// +optional
	MFA bool `json:"mfa,omitempty"`

	// AuthTime is when the person signed in.
	AuthTime metav1.Time `json:"authTime"`

	// ExpiresAt is the absolute end: AuthTime plus
	// sessions.absoluteTimeout.
	ExpiresAt metav1.Time `json:"expiresAt"`

	// IdleTimeout is how long the session lasts without activity.
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=64
	IdleTimeout metav1.Duration `json:"idleTimeout"`

	// CredentialGeneration is the user's status.credentialGeneration at
	// sign-in; a newer one ends the session.
	// +kubebuilder:validation:Minimum=0
	// +optional
	CredentialGeneration int64 `json:"credentialGeneration,omitempty"`

	// Verifier is the base64 SHA-256 of the cookie's secret.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Verifier string `json:"verifier"`

	// KeyID is the keyring key whose session-mac subkey made MAC.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	KeyID string `json:"keyID"`

	// MAC is an HMAC-SHA256 over the session's name and every other
	// field of the spec.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	MAC string `json:"mac"`

	// Address is the source address of the sign-in.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Address string `json:"address,omitempty"`
}

// UserRef names a MeshiUser and the UID it had at sign-in, so that a
// user deleted and made again under the same name does not inherit the
// old user's sessions.
type UserRef struct {
	// Name of the MeshiUser.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// UID of the MeshiUser.
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	UID types.UID `json:"uid"`
}

// MeshiSessionStatus is a session's activity.
type MeshiSessionStatus struct {
	// LastActivityAt is the last unsafe request or activity ping, written
	// when the stored value is more than 30 seconds old. It counts only
	// with a valid ActivityMAC; otherwise the creation time does.
	// +optional
	LastActivityAt *metav1.Time `json:"lastActivityAt,omitempty"`

	// ActivityMAC is an HMAC-SHA256 over the session's name and
	// LastActivityAt, with the keyring's activity-mac subkey.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	ActivityMAC string `json:"activityMAC,omitempty"`

	// LastTest is the result of the last test sign-in a user-admin ran
	// from this session, kept 15 minutes. It creates no user and no
	// session.
	// +optional
	LastTest *ProviderTestResult `json:"lastTest,omitempty"`
}

// ProviderTestResult is what a test sign-in at an identity provider
// found: who the person is to meshi, which checks passed, and what the
// bindings would give. meshi keeps it under 8 KiB.
type ProviderTestResult struct {
	// At is when the test ended.
	At metav1.Time `json:"at"`

	// Provider is the identity provider's ID.
	// +kubebuilder:validation:MaxLength=32
	Provider string `json:"provider"`

	// Passed says whether every check passed: the person could sign in.
	Passed bool `json:"passed"`

	// Code is the sign-in error code when the test did not pass
	// (provider_error, restricted, mfa_required, ...).
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Code string `json:"code,omitempty"`

	// Subject is the provider's stable subject of the person.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Subject string `json:"subject,omitempty"`

	// DisplayName is the person's name from the provider.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	DisplayName string `json:"displayName,omitempty"`

	// Username is the provider's user name of the person.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Username string `json:"username,omitempty"`

	// Email is the email the provider sent.
	// +kubebuilder:validation:MaxLength=254
	// +optional
	Email string `json:"email,omitempty"`

	// EmailVerified says whether the provider verified Email.
	// +optional
	EmailVerified bool `json:"emailVerified,omitempty"`

	// Groups are the first 100 groups the provider sent.
	// +kubebuilder:validation:MaxItems=100
	// +kubebuilder:validation:items:MaxLength=512
	// +listType=atomic
	// +optional
	Groups []string `json:"groups,omitempty"`

	// GroupsTotal is the number of groups the provider sent.
	// +kubebuilder:validation:Minimum=0
	// +optional
	GroupsTotal int32 `json:"groupsTotal,omitempty"`

	// MFA says whether the provider's claims count as MFA.
	// +optional
	MFA bool `json:"mfa,omitempty"`

	// AMR is the provider's amr claim.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=64
	// +listType=atomic
	// +optional
	AMR []string `json:"amr,omitempty"`

	// ACR is the provider's acr claim.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	ACR string `json:"acr,omitempty"`

	// Checks are the checks of the sign-in, in order, with their result.
	// +kubebuilder:validation:MaxItems=64
	// +listType=atomic
	// +optional
	Checks []TestCheck `json:"checks,omitempty"`

	// Matches are the names of the bindings that would match the person.
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=253
	// +listType=atomic
	// +optional
	Matches []string `json:"matches,omitempty"`

	// Permissions are what those bindings would give: namespace ("*" for
	// all) to permissions.
	// +kubebuilder:validation:MaxProperties=256
	// +optional
	Permissions map[string][]string `json:"permissions,omitempty"`

	// Warnings name what may surprise: group overage, an unverified
	// email, a renamed organization.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=512
	// +listType=atomic
	// +optional
	Warnings []string `json:"warnings,omitempty"`
}

// TestCheck is one check of a test sign-in.
type TestCheck struct {
	// Name of the check: "issuer", "nonce", "domains", ...
	// +kubebuilder:validation:MaxLength=64
	Name string `json:"name"`

	// Passed says whether it passed.
	Passed bool `json:"passed"`

	// Detail says what was compared, without secrets: "hd example.com in
	// domains [example.com]", or a GitHub organization's numeric ID.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Detail string `json:"detail,omitempty"`
}

// MeshiSession is a sign-in session: a person (or a shared token typed
// into the UI) signed in, until sign-out, 15 minutes without activity, 8
// hours, or a change of the user's credentials. meshi writes it; deleting
// it ends the session on every replica at once.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshisessions,scope=Namespaced,categories=meshi-auth,shortName=msess
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="User",type=string,JSONPath=`.spec.user.name`
// +kubebuilder:printcolumn:name="Method",type=string,JSONPath=`.spec.method`
// +kubebuilder:printcolumn:name="Last activity",type=date,JSONPath=`.status.lastActivityAt`
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.spec.expiresAt`
type MeshiSession struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   MeshiSessionSpec   `json:"spec"`
	Status MeshiSessionStatus `json:"status,omitempty"`
}

// MeshiSessionList is a list of MeshiSessions.
//
// +kubebuilder:object:root=true
type MeshiSessionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiSession `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiSession{}, &MeshiSessionList{})
}
