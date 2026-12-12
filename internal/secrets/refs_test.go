// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

const testUID = types.UID("9a0c3e2b-4d5f-4a6b-8c7d-0e1f2a3b4c5d")

func TestSystemManagedRef(t *testing.T) {
	for _, tc := range []struct {
		backend Backend
		item    string
		name    string
	}{
		{Kubernetes, ItemKeyring, "meshi-auth-keyring"},
		{Kubernetes, ItemBootstrap, "meshi-auth-bootstrap"},
		{Kubernetes, UserItem(testUID), "meshi-auth-users-" + string(testUID)},
		{Kubernetes, ResetItem(testUID), "meshi-auth-resets-" + string(testUID)},
		{Vault, ItemKeyring, "managed/auth/keyring"},
		{Vault, UserItem(testUID), "managed/auth/users/" + string(testUID)},
		{Vault, ResetItem(testUID), "managed/auth/resets/" + string(testUID)},
	} {
		ref := SystemManagedRef(tc.backend, tc.item)
		want := Ref{Backend: tc.backend, Name: tc.name, System: true, Item: tc.item}
		if ref != want {
			t.Errorf("SystemManagedRef(%s, %q) = %+v, want %+v", tc.backend, tc.item, ref, want)
		}
		if !ref.IsSystemManaged() {
			t.Errorf("SystemManagedRef(%s, %q) is not system-managed", tc.backend, tc.item)
		}
		if tc.backend == Kubernetes {
			if errs := validation.IsDNS1123Subdomain(ref.Name); len(errs) > 0 {
				t.Errorf("Secret name %q: %s", ref.Name, strings.Join(errs, "; "))
			}
		}
	}
}

func TestSystemRef(t *testing.T) {
	for _, tc := range []struct {
		backend Backend
		name    string
	}{
		{Kubernetes, "meshi-idp-corp"},
		{Vault, "auth/providers/corp"},
	} {
		ref := SystemRef(tc.backend, tc.name)
		want := Ref{Backend: tc.backend, Name: tc.name, System: true}
		if ref != want {
			t.Errorf("SystemRef(%s, %q) = %+v, want %+v", tc.backend, tc.name, ref, want)
		}
		if ref.IsSystemManaged() {
			t.Errorf("SystemRef(%s, %q) is system-managed; people write it", tc.backend, tc.name)
		}
	}
}

func TestOwners(t *testing.T) {
	if AuthOwner.Kind != OwnerKindSystem || AuthOwner.Name != "auth" || AuthOwner.Namespace != "" || AuthOwner.UID != "" {
		t.Errorf("AuthOwner = %+v", AuthOwner)
	}
	o := UserOwner("meshi-system", "alice", testUID)
	if o != (Owner{Kind: OwnerKindMeshiUser, Namespace: "meshi-system", Name: "alice", UID: testUID}) {
		t.Errorf("UserOwner = %+v", o)
	}
}

func TestMarksAreNotTheAccountLabel(t *testing.T) {
	for _, key := range []string{LabelSystemSecret, AnnotationSystemItem} {
		if errs := validation.IsQualifiedName(key); len(errs) > 0 {
			t.Errorf("%q: %s", key, strings.Join(errs, "; "))
		}
	}
	if LabelSystemSecret != "meshi.zhurko.de/system-secret" || AnnotationSystemItem != "meshi.zhurko.de/system-item" {
		t.Errorf("marks are %q and %q", LabelSystemSecret, AnnotationSystemItem)
	}
}

func TestError(t *testing.T) {
	cause := fmt.Errorf("%w: connection refused", ErrUnavailable)
	err := error(&Error{Op: OpGet, Location: "secret meshi-system/meshi-auth-keyring", Err: cause})
	if got, want := err.Error(), "secrets: get secret meshi-system/meshi-auth-keyring: unavailable: connection refused"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) {
		t.Errorf("errors.Is does not see the cause of %v", err)
	}
	var se *Error
	if !errors.As(fmt.Errorf("reading the keyring: %w", err), &se) || se.Op != OpGet {
		t.Errorf("errors.As does not find the *Error")
	}
	if got := (&Error{Op: OpCreate, Err: ErrExists}).Error(); got != "secrets: create: already exists" {
		t.Errorf("Error() without location = %q", got)
	}
}
