// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// firstWriter is the field manager of the objects that a new database begins
// with.
const firstWriter = "meshi"

// beginning stores the objects of Options.First in tx, which makes the tables.
func (s *Store) beginning(ctx context.Context, inner transaction, first []*unstructured.Unstructured) error {
	tx := &writeTx{transaction: inner, store: s, changed: map[string]bool{}} // nobody watches yet
	for _, o := range first {
		gvk := o.GroupVersionKind()
		var k *kind
		for _, known := range s.kinds {
			if known.gvk == gvk {
				k = known
			}
		}
		if k == nil {
			return fmt.Errorf("a new database cannot begin with a %s: there is no such kind", gvk.Kind)
		}
		o = o.DeepCopy()
		if unknown, err := k.rules.decode(o); err != nil || len(unknown) > 0 {
			return errors.Join(fmt.Errorf("a new database cannot begin with the %s %s, which has unknown fields: %v", gvk.Kind, o.GetName(), unknown), err)
		}
		r, err := newRecord(ctx, k, o, firstWriter)
		if err != nil {
			return err
		}
		if err := tx.insert(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// beginningWith are steps for a new database that begins with what begin
// stores. A database that has tables already never runs the first step.
func beginningWith(steps []migration, begin func(ctx context.Context, tx transaction) error) []migration {
	out := append([]migration{}, steps...)
	out[0] = func(ctx context.Context, tx *sql.Tx) error {
		if err := steps[0](ctx, tx); err != nil {
			return err
		}
		return begin(ctx, sqliteWrite{tx})
	}
	return out
}
