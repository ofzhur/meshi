// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apiserver/pkg/storage/names"
)

// maxObjectSize is the most an object may take in the database: what etcd
// takes for an API server (--max-request-bytes). Larger objects would
// work here, but not after a move to Kubernetes.
const maxObjectSize = 1536 << 10

// noLimit is for the changes that a deletion makes: they add a few bytes,
// and must not fail for an object that is as large as it may be.
const noLimit = math.MaxInt

// maxAttempts is how often a write starts again after another one came
// between its read and itself. The API server gives up after a while too.
const maxAttempts = 20

// writeOptions are what every write has in common.
type writeOptions struct {
	// manager is who writes, for metadata.managedFields.
	manager string
	// dryRun does everything, and keeps nothing.
	dryRun bool
}

// create stores the new object o, which the kind's rules have decoded.
func (s *Store) create(ctx context.Context, k *kind, o *unstructured.Unstructured, opts writeOptions) (*record, error) {
	r, err := newRecord(ctx, k, o, opts.manager)
	if err != nil {
		return nil, err
	}
	err = s.writeWhole(ctx, opts.dryRun, func(tx *writeTx) error { return tx.insert(ctx, r) })
	if err != nil {
		return nil, err
	}
	if opts.dryRun {
		o.SetResourceVersion("")
	}
	return r, nil
}

// newRecord is the new object o as writeTx.insert takes it, with what the
// server decides filled in, and checked.
func newRecord(ctx context.Context, k *kind, o *unstructured.Unstructured, manager string) (*record, error) {
	if o.GetResourceVersion() != "" {
		return nil, apierrors.NewBadRequest("resourceVersion should not be set on objects to be created")
	}
	prepareCreate(k, o)
	k.writers.note(nil, o, manager, "")
	errs := apivalidation.ValidateObjectMetaAccessor(o, k.namespaced, apivalidation.NameIsDNSSubdomain, field.NewPath("metadata"))
	if errs = append(errs, k.rules.validateCreate(ctx, o)...); len(errs) > 0 {
		return nil, apierrors.NewInvalid(k.gvk.GroupKind(), o.GetName(), errs)
	}
	return &record{kind: k, namespace: o.GetNamespace(), name: o.GetName(), uid: string(o.GetUID()), object: o}, nil
}

// prepareCreate fills in the metadata that the server decides.
func prepareCreate(k *kind, o *unstructured.Unstructured) {
	if o.GetName() == "" && o.GetGenerateName() != "" {
		o.SetName(names.SimpleNameGenerator.GenerateName(o.GetGenerateName()))
	}
	if k.status {
		delete(o.Object, statusSubresource)
	}
	o.SetUID(uuid.NewUUID())
	o.SetCreationTimestamp(now())
	o.SetDeletionTimestamp(nil)
	o.SetDeletionGracePeriodSeconds(nil)
	o.SetManagedFields(nil)
	o.SetGeneration(0)
	if k.generation {
		o.SetGeneration(1)
	}
}

// now is the time as objects keep it, to the second.
func now() metav1.Time { return metav1.Now().Rfc3339Copy() }

// change is an update or a patch of a stored object.
type change struct {
	writeOptions
	// sub is the subresource written: the status, or none.
	sub string
	// uid is the object the client means, when it says so.
	uid types.UID
	// next makes the wanted object, decoded by the kind's rules, from the
	// stored one, which it may change.
	next func(stored *unstructured.Unstructured) (*unstructured.Unstructured, error)
}

// update changes an object. When another write comes between reading and
// writing, it starts again with the new state; a resourceVersion in the
// wanted object then no longer matches, and the client gets the conflict.
func (s *Store) update(ctx context.Context, k *kind, namespace, name string, c change) (r *record, err error) {
	err = s.whole(ctx, func() error {
		r, err = s.tryUpdate(ctx, k, namespace, name, c)
		return err
	})
	return r, err
}

func (s *Store) tryUpdate(ctx context.Context, k *kind, namespace, name string, c change) (*record, error) {
	for range maxAttempts {
		stored, err := s.get(ctx, s.readers, k, namespace, name)
		if err != nil {
			return nil, err
		}
		next, err := c.next(stored.object.DeepCopy())
		if err != nil {
			return nil, err
		}
		r, err := s.replace(ctx, stored, next, c)
		if !errors.Is(err, errLost) {
			return r, err
		}
	}
	return nil, newConflict(k, name)
}

// replace writes next over the state stored.
func (s *Store) replace(ctx context.Context, stored *record, next *unstructured.Unstructured, c change) (*record, error) {
	k, old := stored.kind, stored.object
	if err := checkVersion(stored, next, c.uid); err != nil {
		return nil, err
	}
	next = prepareUpdate(k, next, old, c.sub)
	if unchanged(next, old) {
		return stored, nil
	}
	k.writers.note(old, next, c.manager, c.sub)
	meta := field.NewPath("metadata")
	errs := apivalidation.ValidateObjectMetaAccessor(next, k.namespaced, apivalidation.NameIsDNSSubdomain, meta)
	errs = append(errs, apivalidation.ValidateObjectMetaAccessorUpdate(next, old, meta)...)
	if errs = append(errs, k.rules.validateUpdate(ctx, next, old, c.sub == statusSubresource)...); len(errs) > 0 {
		return nil, apierrors.NewInvalid(k.gvk.GroupKind(), stored.name, errs)
	}
	r := *stored
	r.object = next
	err := s.write(ctx, c.dryRun, func(tx *writeTx) error {
		// Taking the last finalizer from a deleted object deletes it.
		if next.GetDeletionTimestamp() != nil && len(next.GetFinalizers()) == 0 {
			return tx.remove(ctx, &r)
		}
		if err := tx.requireOwners(ctx, &r, newOwners(next, old)); err != nil {
			return err
		}
		if err := tx.update(ctx, &r, maxObjectSize); err != nil {
			return err
		}
		if owners := next.GetOwnerReferences(); !equality.Semantic.DeepEqual(owners, old.GetOwnerReferences()) {
			return tx.setOwners(ctx, &r, owners)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if c.dryRun {
		r.setRevision(stored.rev)
	}
	return &r, nil
}

// checkVersion refuses a write that means another object, or another
// state of it, than the stored one.
func checkVersion(stored *record, next *unstructured.Unstructured, uid types.UID) error {
	k := stored.kind
	if uid != "" && string(uid) != stored.uid {
		return apierrors.NewConflict(k.groupResource(), stored.name,
			fmt.Errorf("Precondition failed: UID in precondition: %v, UID in object meta: %v", uid, stored.uid))
	}
	switch version := next.GetResourceVersion(); {
	case version == "" && k.updatesNeedVersion:
		return apierrors.NewInvalid(k.gvk.GroupKind(), stored.name, field.ErrorList{
			field.Invalid(field.NewPath("metadata", "resourceVersion"), 0, "must be specified for an update"),
		})
	case version != "" && version != stored.object.GetResourceVersion():
		return newConflict(k, stored.name)
	}
	return nil
}

// prepareUpdate is next with everything that this write may not change
// taken from old: all but the status for the status subresource, else the
// status and the metadata that the server decides.
func prepareUpdate(k *kind, next, old *unstructured.Unstructured, sub string) *unstructured.Unstructured {
	if sub == statusSubresource {
		out := old.DeepCopy()
		copyStatus(out, next)
		return out
	}
	if k.status {
		copyStatus(next, old)
	}
	next.SetGeneration(old.GetGeneration())
	if k.generation && !equality.Semantic.DeepEqual(withoutMetadata(next), withoutMetadata(old)) {
		next.SetGeneration(old.GetGeneration() + 1)
	}
	if next.GetUID() == "" {
		next.SetUID(old.GetUID())
	}
	next.SetResourceVersion(old.GetResourceVersion())
	next.SetCreationTimestamp(old.GetCreationTimestamp())
	next.SetDeletionTimestamp(old.GetDeletionTimestamp())
	next.SetDeletionGracePeriodSeconds(old.GetDeletionGracePeriodSeconds())
	next.SetManagedFields(old.GetManagedFields())
	return next
}

// copyStatus gives to the status of from, or none when from has none.
func copyStatus(to, from *unstructured.Unstructured) {
	if st, ok := from.Object[statusSubresource]; ok {
		to.Object[statusSubresource] = st
	} else {
		delete(to.Object, statusSubresource)
	}
}

func withoutMetadata(o *unstructured.Unstructured) map[string]any {
	out := maps.Clone(o.Object)
	delete(out, "metadata")
	return out
}

// unchanged says whether a write would change nothing. Such a write takes
// no revision, and wakes no watch.
func unchanged(next, old *unstructured.Unstructured) bool {
	return equality.Semantic.DeepEqual(next.Object, old.Object)
}

// remove deletes an object, or marks it as deleted while it has
// finalizers.
func (s *Store) remove(ctx context.Context, k *kind, namespace, name string, p metav1.Preconditions, dryRun bool) (r *record, err error) {
	err = s.whole(ctx, func() error {
		r, err = s.tryRemove(ctx, k, namespace, name, p, dryRun)
		return err
	})
	return r, err
}

func (s *Store) tryRemove(ctx context.Context, k *kind, namespace, name string, p metav1.Preconditions, dryRun bool) (*record, error) {
	for range maxAttempts {
		r, err := s.get(ctx, s.readers, k, namespace, name)
		if err != nil {
			return nil, err
		}
		if err := checkPreconditions(r, p); err != nil {
			return nil, err
		}
		err = s.write(ctx, dryRun, func(tx *writeTx) error { return tx.delete(ctx, r) })
		if !errors.Is(err, errLost) {
			return r, err
		}
	}
	return nil, newConflict(k, name)
}

// checkPreconditions says in the API server's words why a delete does not
// mean the stored object.
func checkPreconditions(r *record, p metav1.Preconditions) error {
	gr := r.kind.groupResource()
	if p.UID != nil && string(*p.UID) != r.uid {
		return apierrors.NewConflict(gr, r.name, fmt.Errorf("the UID in the precondition (%s) does not match the UID in record (%s). "+
			"The object might have been deleted and then recreated", *p.UID, r.uid))
	}
	if version := r.object.GetResourceVersion(); p.ResourceVersion != nil && *p.ResourceVersion != version {
		return apierrors.NewConflict(gr, r.name, fmt.Errorf("the ResourceVersion in the precondition (%s) does not match the ResourceVersion in record (%s). "+
			"The object might have been modified", *p.ResourceVersion, version))
	}
	return nil
}

// insert stores the new object r.
func (tx *writeTx) insert(ctx context.Context, r *record) error {
	if err := tx.requireOwners(ctx, r, r.object.GetOwnerReferences()); err != nil {
		return err
	}
	data, sealed, err := tx.encode(r)
	if err != nil {
		return err
	}
	if err := checkSize(data, sealed, maxObjectSize); err != nil {
		return err
	}
	rev, err := tx.next(ctx)
	if err != nil {
		return err
	}
	n, err := tx.exec(ctx, `INSERT INTO objects (kind, namespace, name, uid, created, rev, written, data, sealed)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (kind, namespace, name) DO NOTHING`,
		r.kind.id(), r.namespace, r.name, r.uid, rev, rev, tx.clock().Unix(), data, sealed)
	if err != nil {
		return err
	}
	if n == 0 {
		return apierrors.NewAlreadyExists(r.kind.groupResource(), r.name)
	}
	r.created = rev
	r.setRevision(rev)
	tx.changed[r.kind.id()] = true
	return tx.setOwners(ctx, r, r.object.GetOwnerReferences())
}

// checkSize refuses an object that takes more than limit bytes.
func checkSize(data string, sealed []byte, limit int) error {
	if size := len(data) + len(sealed); size > limit {
		return apierrors.NewRequestEntityTooLargeError(fmt.Sprintf("the object has %d bytes, and the database takes %d", size, limit))
	}
	return nil
}

// update writes r.object over the state with the revision r.rev, and
// fails with errLost when that is no longer the stored one. limit is the
// most the object may take. The owners in the table owners stay.
func (tx *writeTx) update(ctx context.Context, r *record, limit int) error {
	data, sealed, err := tx.encode(r)
	if err != nil {
		return err
	}
	if err := checkSize(data, sealed, limit); err != nil {
		return err
	}
	rev, err := tx.next(ctx)
	if err != nil {
		return err
	}
	if err := tx.change(ctx, errLost, `UPDATE objects SET rev = ?, written = ?, data = ?, sealed = ? WHERE kind = ? AND namespace = ? AND name = ? AND rev = ?`,
		rev, tx.clock().Unix(), data, sealed, r.kind.id(), r.namespace, r.name, r.rev); err != nil {
		return err
	}
	r.setRevision(rev)
	tx.changed[r.kind.id()] = true
	tx.secretsFreed = tx.secretsFreed || r.kind.sealed
	return nil
}

// delete deletes r, or marks it as deleted while it has finalizers.
func (tx *writeTx) delete(ctx context.Context, r *record) error {
	if len(r.object.GetFinalizers()) == 0 {
		return tx.remove(ctx, r)
	}
	if r.object.GetDeletionTimestamp() != nil {
		return nil
	}
	at, none := now(), int64(0)
	r.object.SetDeletionTimestamp(&at)
	r.object.SetDeletionGracePeriodSeconds(&none)
	if g := r.object.GetGeneration(); g > 0 {
		r.object.SetGeneration(g + 1)
	}
	return tx.update(ctx, r, noLimit)
}

// remove takes the object with the state r out of the database, leaves
// its tombstone, and deletes what it owned.
func (tx *writeTx) remove(ctx context.Context, r *record) error {
	if err := tx.change(ctx, errLost, `DELETE FROM objects WHERE kind = ? AND namespace = ? AND name = ? AND rev = ?`, r.kind.id(), r.namespace, r.name, r.rev); err != nil {
		return err
	}
	rev, err := tx.next(ctx)
	if err != nil {
		return err
	}
	// The data of a Secret goes with its row: the tombstone has none.
	data, _, err := tx.encode(r)
	if err != nil {
		return err
	}
	if err := tx.change(ctx, nil, `INSERT INTO tombstones (rev, kind, namespace, name, created, deleted, data) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		rev, r.kind.id(), r.namespace, r.name, r.created, tx.clock().Unix(), data); err != nil {
		return err
	}
	r.setRevision(rev)
	tx.changed[r.kind.id()] = true
	tx.secretsFreed = tx.secretsFreed || r.kind.sealed
	if err := tx.setOwners(ctx, r, nil); err != nil {
		return err
	}
	return tx.removeOwned(ctx, r.uid)
}
