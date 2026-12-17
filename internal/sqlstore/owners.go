// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// In Kubernetes the garbage collector deletes what an owner that is gone
// has left, some time after the API server let the owner go. The store
// has no such process. It deletes the dependents with their owner, in one
// transaction, and takes no new dependent of an owner that is gone, which
// nothing would ever delete.

// requireOwners refuses a write that names an owner, in refs, which does
// not exist. An owner that is being deleted but still has finalizers does
// exist. The error is a 404 about the owner: for the caller it is gone.
func (tx *writeTx) requireOwners(ctx context.Context, r *record, refs []metav1.OwnerReference) error {
	for _, ref := range refs {
		k, exists, err := tx.owner(ctx, r.namespace, ref)
		if err != nil {
			return err
		}
		if !exists {
			return newOwnerGone(r, k, ref)
		}
	}
	return nil
}

// owner looks for the object that ref names, by its uid, kind, name and
// namespace together, as the garbage collector does. k is nil when the
// store does not have the kind at all.
func (tx *writeTx) owner(ctx context.Context, namespace string, ref metav1.OwnerReference) (k *kind, exists bool, err error) {
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	if err != nil {
		return nil, false, apierrors.NewBadRequest(err.Error())
	}
	gk := gv.WithKind(ref.Kind).GroupKind()
	for _, known := range tx.store.kinds {
		if known.gvk.GroupKind() == gk {
			k = known
		}
	}
	if k == nil {
		return nil, false, nil
	}
	if !k.namespaced {
		namespace = ""
	}
	var n int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM objects WHERE uid = ? AND kind = ? AND namespace = ? AND name = ?`,
		string(ref.UID), k.id(), namespace, ref.Name).Scan(&n)
	return k, n > 0, err
}

func newOwnerGone(r *record, k *kind, ref metav1.OwnerReference) error {
	gr := schema.GroupResource{Resource: strings.ToLower(ref.Kind)}
	if k != nil {
		gr = k.groupResource()
	}
	err := apierrors.NewNotFound(gr, ref.Name)
	err.ErrStatus.Message = fmt.Sprintf("%s %q not found: %s names it, with the uid %s, as its owner", gr, ref.Name, r, ref.UID)
	return err
}

// newOwners are the owner references that a write adds. The others were
// checked when they were added.
func newOwners(next, old *unstructured.Unstructured) []metav1.OwnerReference {
	before := old.GetOwnerReferences()
	return slices.DeleteFunc(next.GetOwnerReferences(), func(ref metav1.OwnerReference) bool {
		return slices.ContainsFunc(before, func(b metav1.OwnerReference) bool {
			return b.UID == ref.UID && b.Kind == ref.Kind && b.APIVersion == ref.APIVersion && b.Name == ref.Name
		})
	})
}

// setOwners makes refs the owners of r in the table owners.
func (tx *writeTx) setOwners(ctx context.Context, r *record, refs []metav1.OwnerReference) error {
	if _, err := tx.exec(ctx, `DELETE FROM owners WHERE kind = ? AND namespace = ? AND name = ?`, r.kind.id(), r.namespace, r.name); err != nil {
		return err
	}
	for _, ref := range refs {
		if _, err := tx.exec(ctx, `INSERT INTO owners (owner_uid, kind, namespace, name) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			string(ref.UID), r.kind.id(), r.namespace, r.name); err != nil {
			return err
		}
	}
	return nil
}

// removeOwned deletes the dependents of the owner uid, which is gone. One
// that has another owner stays, and loses the reference to this one.
func (tx *writeTx) removeOwned(ctx context.Context, uid string) error {
	dependents, err := tx.dependents(ctx, uid)
	if err != nil {
		return err
	}
	for _, d := range dependents {
		r, err := tx.store.get(ctx, tx, d.kind, d.namespace, d.name)
		if apierrors.IsNotFound(err) {
			continue // deleted as a dependent of one of the others
		}
		if err != nil {
			return err
		}
		others := slices.DeleteFunc(r.object.GetOwnerReferences(), func(ref metav1.OwnerReference) bool { return string(ref.UID) == uid })
		kept, err := tx.anyOwner(ctx, r, others)
		if err != nil {
			return err
		}
		if kept {
			r.object.SetOwnerReferences(others)
			err = errors.Join(tx.update(ctx, r, noLimit), tx.setOwners(ctx, r, others))
		} else {
			err = tx.delete(ctx, r)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// anyOwner says whether one of refs, owners of r, exists.
func (tx *writeTx) anyOwner(ctx context.Context, r *record, refs []metav1.OwnerReference) (bool, error) {
	for _, ref := range refs {
		if _, exists, err := tx.owner(ctx, r.namespace, ref); err != nil || exists {
			return exists, err
		}
	}
	return false, nil
}

// dependents are the objects that the owner uid has, without their state.
func (tx *writeTx) dependents(ctx context.Context, uid string) (out []record, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT kind, namespace, name FROM owners WHERE owner_uid = ? ORDER BY kind, namespace, name`, uid)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var id string
		var r record
		if err := rows.Scan(&id, &r.namespace, &r.name); err != nil {
			return nil, err
		}
		if r.kind = tx.store.kinds[id]; r.kind == nil {
			continue // a kind that this meshi no longer has
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
