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
	if err := tx.change(ctx, nil, `DELETE FROM owners WHERE kind = ? AND namespace = ? AND name = ?`, r.kind.id(), r.namespace, r.name); err != nil {
		return err
	}
	for _, ref := range refs {
		if err := tx.change(ctx, nil, `INSERT INTO owners (owner_uid, kind, namespace, name) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			string(ref.UID), r.kind.id(), r.namespace, r.name); err != nil {
			return err
		}
	}
	return nil
}

// cascade is the removal of all that an owner had which is gone. It reads
// everything below that owner at once, and writes in portions: each statement
// by itself would be a round trip to a database on another machine, and an
// account has thousands of hosts, while every other write waits.
type cascade struct {
	// owned are the dependents of an owner, by its uid.
	owned map[string][]*dependent
	portion
}

// portion are the statements that have not run yet and will run together.
type portion struct {
	waiting []statement
	// size is about how many bytes they carry.
	size int
}

// dependent is an object below the owner that is gone. One that has several
// owners there is the same one for each.
type dependent struct {
	record
	// data and sealed are its columns, until object is made of them.
	data, sealed []byte
	// gone says that the cascade has deleted it.
	gone bool
}

// A portion ends with the first of these.
const (
	portionLength = 1000
	portionSize   = 1 << 20
)

// add runs st after those that wait, together with them.
func (p *portion) add(ctx context.Context, tx *writeTx, st statement) error {
	p.waiting = append(p.waiting, st)
	for _, arg := range st.args {
		switch v := arg.(type) {
		case string:
			p.size += len(v)
		case []byte:
			p.size += len(v)
		}
	}
	if len(p.waiting) < portionLength && p.size < portionSize {
		return nil
	}
	return p.flush(ctx, tx)
}

// flush runs the statements that wait.
func (p *portion) flush(ctx context.Context, tx *writeTx) error {
	if len(p.waiting) == 0 {
		return nil
	}
	err := tx.execAll(ctx, p.waiting)
	p.waiting, p.size = nil, 0
	return err
}

// removeOwned deletes the dependents of the owner uid, which is gone, and
// what they own. One that has another owner stays, and loses the reference to
// this one.
func (tx *writeTx) removeOwned(ctx context.Context, uid string) error {
	if tx.cascade != nil { // uid is a dependent itself
		return tx.removeDependents(ctx, uid)
	}
	owned, err := tx.below(ctx, uid)
	if err != nil || len(owned) == 0 {
		return err
	}
	tx.cascade = &cascade{owned: owned}
	defer func() { tx.cascade = nil }()
	if err := tx.removeDependents(ctx, uid); err != nil {
		return err
	}
	return tx.cascade.flush(ctx, tx)
}

func (tx *writeTx) removeDependents(ctx context.Context, uid string) error {
	for _, d := range tx.cascade.owned[uid] {
		if d.gone {
			continue // as a dependent of one of the others
		}
		if d.object == nil {
			if err := tx.store.decode(&d.record, d.data, d.sealed); err != nil {
				return err
			}
			d.data, d.sealed = nil, nil
		}
		others := slices.DeleteFunc(d.object.GetOwnerReferences(), func(ref metav1.OwnerReference) bool { return string(ref.UID) == uid })
		kept, err := tx.anyOwner(ctx, &d.record, others)
		if err != nil {
			return err
		}
		if kept {
			d.object.SetOwnerReferences(others)
			err = errors.Join(tx.update(ctx, &d.record, noLimit), tx.setOwners(ctx, &d.record, others))
		} else {
			d.gone = len(d.object.GetFinalizers()) == 0
			err = tx.delete(ctx, &d.record)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// anyOwner says whether one of refs, owners of r, exists.
func (tx *writeTx) anyOwner(ctx context.Context, r *record, refs []metav1.OwnerReference) (bool, error) {
	if len(refs) > 0 && tx.cascade != nil {
		if err := tx.cascade.flush(ctx, tx); err != nil { // one of them may be deleted there
			return false, err
		}
	}
	for _, ref := range refs {
		if _, exists, err := tx.owner(ctx, r.namespace, ref); err != nil || exists {
			return exists, err
		}
	}
	return false, nil
}

// belowOwner reads every object that an owner has, and what these own, and so
// on. The CROSS JOIN is for SQLite, which reads the tables of one in the order
// in which they stand there. By itself it begins with owners, which is sorted
// like the result, and goes through all of it for each object that is deleted.
const belowOwner = `
	WITH RECURSIVE gone (uid) AS (
		SELECT owner_uid FROM owners WHERE owner_uid = ?
		UNION
		SELECT b.uid FROM gone JOIN owners o ON o.owner_uid = gone.uid JOIN objects b ON b.kind = o.kind AND b.namespace = o.namespace AND b.name = o.name)
	SELECT o.owner_uid, b.kind, b.namespace, b.name, b.uid, b.created, b.rev, b.data, b.sealed
	FROM gone CROSS JOIN owners o JOIN objects b ON b.kind = o.kind AND b.namespace = o.namespace AND b.name = o.name
	WHERE o.owner_uid = gone.uid ORDER BY o.kind, o.namespace, o.name`

// below is every object that the owner uid has, and what these own, and so
// on: the dependents of each owner in the order of their kinds and names.
func (tx *writeTx) below(ctx context.Context, uid string) (owned map[string][]*dependent, err error) {
	rows, err := tx.QueryContext(ctx, belowOwner, uid)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	owned, known := map[string][]*dependent{}, map[string]*dependent{}
	for rows.Next() {
		var owner, id string
		d := &dependent{}
		if err := rows.Scan(&owner, &id, &d.namespace, &d.name, &d.uid, &d.created, &d.rev, &d.data, &d.sealed); err != nil {
			return nil, err
		}
		if d.kind = tx.store.kinds[id]; d.kind == nil {
			continue // a kind that this meshi no longer has
		}
		if known[d.uid] == nil {
			known[d.uid] = d
		}
		owned[owner] = append(owned[owner], known[d.uid])
	}
	return owned, rows.Err()
}
