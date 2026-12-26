// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"strings"

	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Marks of the Secrets meshi writes for itself in its own namespace. Such
// a Secret never carries the account label v1alpha1.LabelManagedBy, so
// it is never taken for an account's; account references to it are
// refused, and the kubernetes backend uses a Secret of a system item's
// name only when it carries both marks for that item.
const (
	// LabelSystemSecret, with the value SystemSecretValue, marks a Secret
	// meshi writes for itself.
	LabelSystemSecret = v1alpha1.Domain + "/system-secret"
	// SystemSecretValue is the value of LabelSystemSecret.
	SystemSecretValue = "true"
	// AnnotationSystemItem names the item a system Secret holds
	// ("auth/keyring").
	AnnotationSystemItem = v1alpha1.Domain + "/system-item"
)

// Items of authentication, for SystemManagedRef. In kubernetes they are
// the Secrets meshi-auth-keyring, meshi-auth-users-<uid>,
// meshi-auth-bootstrap and meshi-auth-resets-<uid>; in vault the items
// below system/managed/.
const (
	// ItemKeyring is the session keyring.
	ItemKeyring = "auth/keyring"
	// ItemBootstrap is the bootstrap user's one-time password.
	ItemBootstrap = "auth/bootstrap"
)

// ItemTokens is the shared tokens of a meshi that has them in its own
// database (token.Secret). In kubernetes it is the Secret meshi-api-tokens,
// which the chart makes there under the same name, without the marks.
const ItemTokens = "api/tokens"

// UserItem is the item of a local user's credentials: password hash,
// history, TOTP seed and recovery code hashes.
func UserItem(uid types.UID) string { return "auth/users/" + string(uid) }

// ResetItem is the item of the temporary password a credential-reset
// annotation made for a user.
func ResetItem(uid types.UID) string { return "auth/resets/" + string(uid) }

// AuthOwner owns authentication's items that belong to no user: the
// keyring and the bootstrap password.
var AuthOwner = Owner{Kind: OwnerKindSystem, Name: "auth"}

// UserOwner owns a user's items (UserItem, ResetItem). In kubernetes the
// Secret gets an owner reference to the MeshiUser, so it goes with the
// user.
func UserOwner(namespace, name string, uid types.UID) Owner {
	return Owner{Kind: OwnerKindMeshiUser, Namespace: namespace, Name: name, UID: uid}
}

// SystemRef names a secret people write for meshi itself, such as an
// identity provider's client secret: for kubernetes the Secret of that
// name in --system-namespace, for vault the path below system/
// ("auth/providers/corp"). The kubernetes backend refuses a Secret that
// carries the account label or LabelSystemSecret (ErrForbidden), so that
// a provider cannot be pointed at an account's credentials or at the
// keyring.
func SystemRef(b Backend, name string) Ref {
	return Ref{Backend: b, Name: name, System: true}
}

// SystemManagedRef names a secret meshi writes for itself. item is
// "auth/keyring", "auth/users/<uid>", ...: for kubernetes the Secret
// KubernetesSecretName(item) in --system-namespace, for vault (and any
// other backend) the path managed/<item> below system/.
func SystemManagedRef(b Backend, item string) Ref {
	name := "managed/" + item
	if b == Kubernetes {
		name = KubernetesSecretName(item)
	}
	return Ref{Backend: b, Name: name, System: true, Item: item}
}

// KubernetesSecretName is the name of the Secret of a system item:
// "meshi-" and the item with "/" as "-" ("auth/users/<uid>" is
// meshi-auth-users-<uid>).
func KubernetesSecretName(item string) string {
	return "meshi-" + strings.ReplaceAll(item, "/", "-")
}
