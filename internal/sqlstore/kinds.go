// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// kind is one kind of object the store keeps.
type kind struct {
	gvk        schema.GroupVersionKind
	resource   string
	namespaced bool
	// status says that the kind has the status subresource: status is
	// written through it only, and the rest of the object never through it.
	status bool
	// generation says that metadata.generation counts the changes outside
	// metadata, as it does for custom resources.
	generation bool
	// updatesNeedVersion says that an update without a resourceVersion is
	// refused. With false it overwrites what is there.
	updatesNeedVersion bool
	// sealed says that the object's data is encrypted in the database.
	sealed bool
	// expires says that the object is deleted eventTTL after its last
	// write.
	expires bool
	// selectable are the fields a field selector may name beside
	// metadata.name and metadata.namespace, with their paths.
	selectable map[string][]string

	rules rules
	// writers notes who wrote which field (metadata.managedFields).
	writers writers
}

// rules are what the API server does to the objects of one kind, beyond
// what it does to every object.
type rules interface {
	// decode brings the object of a request into its stored form: without
	// unknown fields, whose paths it returns, and with the defaults. The
	// error is the client's fault.
	decode(o *unstructured.Unstructured) (unknown []string, err error)
	// upgrade brings an object of the database, which an older meshi may
	// have written, into the form decode gives it today.
	upgrade(o *unstructured.Unstructured)
	// strategicMerge applies a strategic merge patch to the JSON doc. The
	// API server takes such patches for the kinds that have a Go type; the
	// event recorders send them. Its errors quote the object, so it is not
	// asked for kinds with encrypted data.
	strategicMerge(doc, patch []byte) ([]byte, error)
	// validateCreate checks a new object, beyond its metadata.
	validateCreate(ctx context.Context, o *unstructured.Unstructured) field.ErrorList
	// validateUpdate checks a change of old, beyond the metadata. With
	// statusOnly it is a write of the status subresource.
	validateUpdate(ctx context.Context, o, old *unstructured.Unstructured, statusOnly bool) field.ErrorList
}

func (k *kind) groupResource() schema.GroupResource {
	return schema.GroupResource{Group: k.gvk.Group, Resource: k.resource}
}

// id is the kind's value in the database's columns "kind". It has no
// version: there is one stored version of a kind.
func (k *kind) id() string { return k.groupResource().String() }

// hasSubresource says whether sub is the main resource ("") or a
// subresource the kind has.
func (k *kind) hasSubresource(sub string) bool {
	return sub == "" || sub == statusSubresource && k.status
}

// statusSubresource is the one subresource the store knows.
const statusSubresource = "status"

// kinds are the kinds of a store, by id.
type kinds map[string]*kind

// notKept are the CRDs whose kinds a database does not keep: those for Cluster API, which
// lives in Kubernetes. A meshi with a database has no clusters.
var notKept = map[string]bool{
	"meshiclusters.infrastructure.cluster.x-k8s.io":         true,
	"meshimachines.infrastructure.cluster.x-k8s.io":         true,
	"meshimachinetemplates.infrastructure.cluster.x-k8s.io": true,
}

// loadKinds returns the kinds a database keeps: those of the CRD files in crds but notKept,
// and the few of Kubernetes itself (builtinKinds).
func loadKinds(crds fs.FS) (kinds, error) {
	all := builtinKinds()
	files, err := readCRDs(crds)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if notKept[f.crd.Name] {
			continue
		}
		k, err := newCustomKind(&f.crd)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.path, err)
		}
		all = append(all, k)
	}
	out := kinds{}
	for _, k := range all {
		if out[k.id()] != nil {
			return nil, fmt.Errorf("two definitions of %s", k.id())
		}
		if k.writers, err = newWriters(k.gvk); err != nil {
			return nil, err
		}
		out[k.id()] = k
	}
	return out, nil
}

// find is the kind that the path of a request names, nil when there is
// none.
func (ks kinds) find(gv schema.GroupVersion, resource string) *kind {
	k := ks[schema.GroupResource{Group: gv.Group, Resource: resource}.String()]
	if k == nil || k.gvk.Version != gv.Version {
		return nil
	}
	return k
}

// sorted are the kinds in the order of their ids.
func (ks kinds) sorted() []*kind {
	out := make([]*kind, 0, len(ks))
	for _, id := range slices.Sorted(maps.Keys(ks)) {
		out = append(out, ks[id])
	}
	return out
}
