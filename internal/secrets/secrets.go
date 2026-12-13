// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package secrets is the one way meshi reads and writes secrets: the
// secrets of authentication now (the session keyring, local users'
// credentials, the bootstrap password, identity providers' client
// secrets), the credentials of ISP accounts later.
//
// A Ref names a secret in a backend: kubernetes (a Secret) or, with the
// Vault pull request, vault (a KV v2 item). A Store reads and writes
// through the backend a Ref names. Values never appear in an error, a
// log line or a Meta: every error is an *Error that names the location
// and the cause.
//
// meshi writes only secrets it manages (an Owner is recorded on each),
// and refuses to overwrite or delete what people wrote. Secrets people
// write for meshi itself are named with SystemRef; secrets meshi writes
// for itself with SystemManagedRef.
package secrets

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

// Backend is where a secret lives.
type Backend string

const (
	// Kubernetes keeps secrets in Secrets. System secrets are in meshi's
	// own namespace (--system-namespace).
	Kubernetes Backend = "kubernetes"
	// Vault keeps secrets in a KV v2 mount (the Vault pull request).
	Vault Backend = "vault"
)

// Ref names one secret. SystemRef and SystemManagedRef build the refs of
// meshi's own secrets; the Vault pull request adds FromSpec (an object's
// reference) and ManagedRef (an item meshi manages for an object).
type Ref struct {
	// Backend is the backend that holds the secret.
	Backend Backend
	// Namespace is the namespace of the object that refers to the
	// secret; empty when System.
	Namespace string
	// Name is, for kubernetes, the Secret's name; for vault, the path
	// below the namespace's tree (or below system/ when System).
	Name string
	// System says that the secret is meshi's own: in kubernetes a Secret
	// in --system-namespace, in vault an item below system/.
	System bool
	// Item is the item of a secret meshi manages for itself
	// ("auth/keyring", "auth/users/<uid>"), set by SystemManagedRef
	// only. The kubernetes backend records it on the Secret (the
	// annotation AnnotationSystemItem) and uses a Secret of that name
	// only when the annotation names the same item.
	Item string
}

// IsSystemManaged says whether r names a secret meshi manages for itself
// (SystemManagedRef).
func (r Ref) IsSystemManaged() bool { return r.System && r.Item != "" }

// Meta is what is known about a secret without its values.
type Meta struct {
	// Version is opaque and changes with every write: the Secret's
	// resourceVersion, or the KV item's version.
	Version string
	// UpdatedAt is the time of the last write; zero when the backend
	// does not know.
	UpdatedAt time.Time
	// Deleted says, for vault, that the current version is deleted or
	// destroyed.
	Deleted bool
	// Owner is set when meshi manages the secret.
	Owner *Owner
	// Location names the secret for people and logs:
	// "secret meshi-system/meshi-auth-keyring",
	// "vault meshi/clusters/main/system/managed/auth/keyring".
	Location string
	// RequestID is, for vault, the request ID Vault logged, for the
	// audit trail.
	RequestID string
}

// Owner kinds of meshi's own secrets.
const (
	// OwnerKindMeshiUser owns a user's items: credentials and the
	// temporary password of a reset.
	OwnerKindMeshiUser = "MeshiUser"
	// OwnerKindSystem owns the items of a component of meshi: the keyring,
	// the bootstrap password.
	OwnerKindSystem = "System"
)

// Owner is who a managed secret belongs to.
type Owner struct {
	// Kind of the owner: MeshiUser, System, or an inventory kind.
	Kind string
	// Namespace of the owner; empty for System.
	Namespace string
	// Name of the owner; "auth" for the authentication's own items.
	Name string
	// UID of the owner, recorded on the secret (in kubernetes as an owner
	// reference, so that a user's Secret goes with the user); not
	// compared where the backend cannot keep it.
	UID types.UID
}

// Reader reads secrets.
type Reader interface {
	// Head returns the secret's Meta, without values.
	Head(ctx context.Context, ref Ref) (Meta, error)
	// Get returns the values of a version ("" for the current one).
	Get(ctx context.Context, ref Ref, version string) (Meta, map[string][]byte, error)
	// Keys returns the names of the secret's keys, without values.
	Keys(ctx context.Context, ref Ref) (Meta, []string, error)
}

// Writer writes secrets meshi manages. It never changes or removes a
// secret that has no owner, or another owner's (ErrNotManaged).
type Writer interface {
	// Create writes a new secret managed for owner. ErrExists if one is
	// there: the caller reads it, and for a system item checks that it is
	// meshi's, before it uses it.
	Create(ctx context.Context, ref Ref, data map[string][]byte, owner Owner) (Meta, error)
	// Update replaces a managed secret's values if its version is still
	// ifVersion ("" skips the check). ErrConflict when it moved,
	// ErrNotManaged when the secret is not owner's, ErrNotFound when it
	// is gone.
	Update(ctx context.Context, ref Ref, data map[string][]byte, owner Owner, ifVersion string) (Meta, error)
	// Bind records owner's UID on a secret written before the owner
	// existed, or after a move or a restore gave the owner a new UID.
	Bind(ctx context.Context, ref Ref, owner Owner) error
	// Destroy removes a managed secret: every version and its metadata.
	// ErrNotManaged when the secret is not owner's; a secret that is gone
	// already is no error.
	Destroy(ctx context.Context, ref Ref, owner Owner) error
	// Delete removes a managed secret only if its version is still
	// ifVersion, so that one replica alone consumes a one-time secret
	// (the bootstrap password, a reset's temporary password).
	// ErrConflict when the version moved, ErrNotManaged when the secret
	// is not owner's, ErrNotFound when it is gone, ErrInvalid when
	// ifVersion is empty.
	Delete(ctx context.Context, ref Ref, owner Owner, ifVersion string) error
}

// Store reads and writes secrets in every configured backend.
type Store interface {
	Reader
	Writer
	// Status reports each configured backend and its state, for
	// /api/v1/info, the banner and the metrics.
	Status() []BackendStatus
}

// States of a backend.
const (
	// StateAvailable: the backend answers.
	StateAvailable = "available"
	// StateUnavailable: the backend does not answer (connection refused,
	// timeout, TLS failure, a 5xx).
	StateUnavailable = "unavailable"
	// StateSealed: Vault answers that it is sealed.
	StateSealed = "sealed"
	// StateAuthFailed: the backend refuses meshi's login.
	StateAuthFailed = "auth_failed"
	// StateNotConfigured: no such backend is configured.
	StateNotConfigured = "not_configured"
)

// BackendStatus is a backend's state.
type BackendStatus struct {
	// Backend is the backend.
	Backend Backend
	// State is available, unavailable, sealed, auth_failed or
	// not_configured.
	State string
	// Since is when the backend entered State.
	Since time.Time
	// Message says why, for people: "vault at https://vault:8200 has not
	// answered since 09:12:44". Never a value.
	Message string
}
