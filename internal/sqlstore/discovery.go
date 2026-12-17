// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"net/http"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// verbs are what a client can do with every kind.
var verbs = metav1.Verbs{"create", "delete", "deletecollection", "get", "list", "patch", "update", "watch"}

// serveDiscovery answers which groups, versions and resources there are,
// from which clients learn the resource of a Go type: /api, /apis,
// /apis/<group> and the two with a version. Clients also ask for the
// newer, aggregated form; they see from the content type that this is not
// it, and go on.
func (e *endpoint) serveDiscovery(w http.ResponseWriter, r *http.Request, gv schema.GroupVersion) error {
	if r.Method != http.MethodGet {
		return apierrors.NewMethodNotSupported(schema.GroupResource{Resource: "discovery"}, strings.ToLower(r.Method))
	}
	switch {
	case gv.Version != "":
		return e.serveResources(w, gv)
	case strings.Trim(r.URL.Path, "/") == "api":
		writeJSON(w, http.StatusOK, &metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}})
		return nil
	case gv.Group == "":
		writeJSON(w, http.StatusOK, &metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}, Groups: e.store.kinds.groups()})
		return nil
	}
	for _, g := range e.store.kinds.groups() {
		if g.Name == gv.Group {
			g.TypeMeta = metav1.TypeMeta{Kind: "APIGroup", APIVersion: "v1"}
			writeJSON(w, http.StatusOK, &g)
			return nil
		}
	}
	return apierrors.NewNotFound(schema.GroupResource{Group: gv.Group}, "")
}

// serveResources answers with the resources of one version of a group.
func (e *endpoint) serveResources(w http.ResponseWriter, gv schema.GroupVersion) error {
	out := &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"}, GroupVersion: gv.String()}
	for _, k := range e.store.kinds.sorted() {
		if k.gvk.GroupVersion() != gv {
			continue
		}
		resource := metav1.APIResource{
			Name: k.resource, SingularName: strings.ToLower(k.gvk.Kind), Kind: k.gvk.Kind, Namespaced: k.namespaced, Verbs: verbs,
		}
		out.APIResources = append(out.APIResources, resource)
		if k.status {
			resource.Name, resource.SingularName, resource.Verbs = k.resource+"/"+statusSubresource, "", metav1.Verbs{"get", "patch", "update"}
			out.APIResources = append(out.APIResources, resource)
		}
	}
	if len(out.APIResources) == 0 {
		return apierrors.NewNotFound(schema.GroupResource{Group: gv.Group}, "")
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// groups are the API groups of the kinds, without the core group, which
// has a path of its own. Each has one version.
func (ks kinds) groups() []metav1.APIGroup {
	var out []metav1.APIGroup
	for _, k := range ks.sorted() {
		if k.gvk.Group == "" || slices.ContainsFunc(out, func(g metav1.APIGroup) bool { return g.Name == k.gvk.Group }) {
			continue
		}
		v := metav1.GroupVersionForDiscovery{GroupVersion: k.gvk.GroupVersion().String(), Version: k.gvk.Version}
		out = append(out, metav1.APIGroup{Name: k.gvk.Group, Versions: []metav1.GroupVersionForDiscovery{v}, PreferredVersion: v})
	}
	return out
}
