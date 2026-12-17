// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
)

// writers are the field managers of one kind, by subresource. They are
// the library with which the API server fills in metadata.managedFields;
// meshi reads from those who changed an object last.
//
// The API server knows from the schema which lists have keys. Here the
// types come from the values (a deduced type converter), so a list counts
// as one field.
type writers map[string]*managedfields.FieldManager

func newWriters(gvk schema.GroupVersionKind) (writers, error) {
	out := writers{}
	for _, sub := range []string{"", statusSubresource} {
		m, err := managedfields.NewDefaultCRDFieldManager(managedfields.NewDeducedTypeConverter(),
			singleVersion{}, singleVersion{}, singleVersion{}, gvk, gvk.GroupVersion(), sub, nil)
		if err != nil {
			return nil, fmt.Errorf("the field managers of %s: %w", gvk.Kind, err)
		}
		out[sub] = m
	}
	return out, nil
}

// note records in o, the new state of old, what manager changed through
// the subresource sub. old is nil for a new object.
func (w writers) note(old, o *unstructured.Unstructured, manager, sub string) {
	if old == nil {
		old = &unstructured.Unstructured{}
		old.SetGroupVersionKind(o.GroupVersionKind())
	}
	if u, ok := w[sub].UpdateNoErrors(old, o, manager).(*unstructured.Unstructured); ok {
		o.Object = u.Object
	}
}

// singleVersion converts between the versions of a kind that has one,
// because the field managers ask for a converter, a defaulter and a
// creater.
type singleVersion struct{}

var (
	_ runtime.ObjectConvertor = singleVersion{}
	_ runtime.ObjectDefaulter = singleVersion{}
	_ runtime.ObjectCreater   = singleVersion{}
)

func (singleVersion) Convert(_, _, _ any) error {
	return errors.New("the store has one version of each kind")
}

func (singleVersion) ConvertToVersion(in runtime.Object, _ runtime.GroupVersioner) (runtime.Object, error) {
	return in, nil
}

func (singleVersion) ConvertFieldLabel(_ schema.GroupVersionKind, label, value string) (string, string, error) {
	return label, value, nil
}

func (singleVersion) Default(runtime.Object) {}

func (singleVersion) New(gvk schema.GroupVersionKind) (runtime.Object, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	return u, nil
}
