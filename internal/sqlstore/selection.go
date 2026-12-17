// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
)

// selection are the label and field selectors of a request.
type selection struct {
	kind   *kind
	labels labels.Selector
	fields fields.Selector
}

// parseSelection reads the selectors of a request. A field selector may
// name metadata.name, metadata.namespace and what the kind's CRD lists as
// selectableFields; for Events, Secrets and Leases the API server knows
// more fields, which meshi does not use.
func parseSelection(k *kind, label, field string) (*selection, error) {
	l, err := labels.Parse(label)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	f, err := fields.ParseSelector(field)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	for _, r := range f.Requirements() {
		if r.Field != "metadata.name" && r.Field != "metadata.namespace" && k.selectable[r.Field] == nil {
			return nil, apierrors.NewBadRequest("field label not supported: " + r.Field)
		}
	}
	return &selection{kind: k, labels: l, fields: f}, nil
}

// everything says whether the selection leaves nothing out.
func (s *selection) everything() bool { return s.labels.Empty() && s.fields.Empty() }

// matches says whether o is selected. A field that is missing is the
// empty string.
func (s *selection) matches(o *unstructured.Unstructured) bool {
	if !s.labels.Empty() && !s.labels.Matches(labels.Set(o.GetLabels())) {
		return false
	}
	if s.fields.Empty() {
		return true
	}
	values := fields.Set{"metadata.name": o.GetName(), "metadata.namespace": o.GetNamespace()}
	for name, path := range s.kind.selectable {
		values[name] = ""
		if v, found, err := unstructured.NestedFieldNoCopy(o.Object, path...); found && err == nil && v != nil {
			values[name] = fmt.Sprint(v)
		}
	}
	return s.fields.Matches(values)
}

// selected are those of records that the selection matches.
func (s *selection) selected(records []*record) []*record {
	if s.everything() {
		return records
	}
	var out []*record
	for _, r := range records {
		if s.matches(r.object) {
			out = append(out, r)
		}
	}
	return out
}
