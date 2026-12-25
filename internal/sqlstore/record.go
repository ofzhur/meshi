// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
)

// record is one object of the database.
type record struct {
	kind                 *kind
	namespace, name, uid string
	// created and rev are the revisions the object began with and changed
	// at last.
	created, rev int64
	// object is the object as clients get it, its resourceVersion
	// included.
	object *unstructured.Unstructured
}

// setRevision gives the object the revision that a write took.
func (r *record) setRevision(rev int64) {
	r.rev = rev
	r.object.SetResourceVersion(strconv.FormatInt(rev, 10))
}

// bound names the object for Key.seal.
func (r *record) bound() []byte { return bound(r.kind.id(), r.namespace, r.name, r.uid) }

func bound(kind, namespace, name, uid string) []byte {
	return []byte(strings.Join([]string{kind, namespace, name, uid}, "\x00"))
}

// String names the object in errors.
func (r *record) String() string {
	return strings.TrimSpace(r.kind.id() + " " + strings.TrimPrefix(r.namespace+"/"+r.name, "/"))
}

// damagedError is an object in the database that cannot be read. Its
// cause is for the log: it may quote what the row holds.
type damagedError struct {
	object string
	cause  error
}

func (e *damagedError) Error() string {
	return fmt.Sprintf("%s in the database cannot be read: %v", e.object, e.cause)
}

func (e *damagedError) Unwrap() error { return e.cause }

// encode is what the columns data and sealed keep of r: the object's JSON
// without its resourceVersion and, for a kind with encrypted data, without
// the data, which sealed has.
func (tx *writeTx) encode(r *record) (data string, sealed []byte, err error) {
	o := maps.Clone(r.object.Object)
	if meta, ok := o["metadata"].(map[string]any); ok {
		meta = maps.Clone(meta)
		delete(meta, "resourceVersion")
		o["metadata"] = meta
	}
	if r.kind.sealed {
		if secret, ok := o["data"].(map[string]any); ok && len(secret) > 0 {
			plain, err := json.Marshal(secret)
			if err != nil {
				return "", nil, err
			}
			key, err := tx.sealKey()
			if err != nil {
				return "", nil, err
			}
			if sealed, err = key.seal(plain, r.bound()); err != nil {
				return "", nil, err
			}
		}
		delete(o, "data")
	}
	b, err := json.Marshal(o)
	return string(b), sealed, err
}

// decode puts the object of the columns data and sealed into r, in the
// form that today's CRDs give it.
func (s *Store) decode(r *record, data, sealed []byte) error {
	o := &unstructured.Unstructured{}
	if err := unmarshalObject(data, &o.Object); err != nil {
		return &damagedError{object: r.String(), cause: err}
	}
	if sealed != nil {
		plain, err := s.keys.open(sealed, r.bound())
		if missing := (*missingKeyError)(nil); errors.As(err, &missing) {
			return err
		}
		if err != nil {
			return &damagedError{object: r.String(), cause: err}
		}
		var secret map[string]any
		if err := unmarshalObject(plain, &secret); err != nil {
			return &damagedError{object: r.String(), cause: errors.New("its sealed data is no JSON object")}
		}
		o.Object["data"] = secret
	}
	r.kind.rules.upgrade(o)
	r.object = o
	r.setRevision(r.rev)
	return nil
}

// unmarshalObject is utiljson.Unmarshal for a JSON object: null is none.
func unmarshalObject(b []byte, into *map[string]any) error {
	if err := utiljson.Unmarshal(b, into); err != nil {
		return err
	}
	if *into == nil {
		return errors.New("not a JSON object")
	}
	return nil
}

// query reads the objects of a kind for which the condition where holds.
func (s *Store) query(ctx context.Context, db querier, k *kind, where string, args ...any) ([]*record, error) {
	return s.queryColumns(ctx, db, k, `data, sealed`, where, args...)
}

// queryColumns is query with what to read as the columns data and sealed.
func (s *Store) queryColumns(ctx context.Context, db querier, k *kind, columns, where string, args ...any) ([]*record, error) {
	rows, err := db.QueryContext(ctx, `SELECT namespace, name, uid, created, rev, `+columns+` FROM objects WHERE kind = ? AND `+where,
		append([]any{k.id()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*record
	for rows.Next() {
		r := &record{kind: k}
		var data, sealed sql.RawBytes
		if err := rows.Scan(&r.namespace, &r.name, &r.uid, &r.created, &r.rev, &data, &sealed); err != nil {
			return nil, err
		}
		if err := s.decode(r, data, sealed); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// get reads one object.
func (s *Store) get(ctx context.Context, db querier, k *kind, namespace, name string) (*record, error) {
	found, err := s.query(ctx, db, k, `namespace = ? AND name = ?`, namespace, name)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, apierrors.NewNotFound(k.groupResource(), name)
	}
	return found[0], nil
}

// list reads the objects of a kind in one namespace, or in all of them
// when it is empty.
func (s *Store) list(ctx context.Context, db querier, k *kind, namespace string) ([]*record, error) {
	if namespace == "" {
		return s.query(ctx, db, k, `1 = 1 ORDER BY namespace, name`)
	}
	return s.query(ctx, db, k, `namespace = ? ORDER BY name`, namespace)
}
