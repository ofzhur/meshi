// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// With WatchNamespaces, the API creates accounts in those namespaces only
// and finds nothing in the others (the manager's cache holds nothing of
// them).
func TestWatchNamespaces(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.WatchNamespaces = []string{"default", "team-a"}
	}}, robotHost("2345678"), bareHost("other", "robot-other", "1"))

	rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": "other", "name": "cloud-other", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
	})
	expectStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), `namespace: meshi does not watch namespace \"other\" (it watches default, team-a)`) {
		t.Errorf("create in an unwatched namespace: %s", rec.Body.String())
	}
	if _, ok := e.getSecret("other", "cloud-other-credentials"); ok {
		t.Error("a refused account left its Secret")
	}
	rec = e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": "team-a", "name": "cloud-a", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
	})
	expectStatus(t, rec, http.StatusCreated)

	rec = e.admin(http.MethodGet, "/api/v1/hosts?namespace=other", nil)
	expectStatus(t, rec, http.StatusOK)
	if list := decode[HostList](t, rec); list.Total != 0 {
		t.Errorf("hosts of an unwatched namespace: %d", list.Total)
	}
	rec = e.admin(http.MethodGet, "/api/v1/hosts/other/robot-other-1", nil)
	expectStatus(t, rec, http.StatusNotFound)
	rec = e.admin(http.MethodGet, "/api/v1/hosts?namespace=default", nil)
	expectStatus(t, rec, http.StatusOK)
	if list := decode[HostList](t, rec); list.Total != 1 {
		t.Errorf("hosts of a watched namespace: %d", list.Total)
	}
	expectStatus(t, e.admin(http.MethodGet, "/api/v1/accounts/other/robot-other", nil), http.StatusNotFound)
	expectStatus(t, e.admin(http.MethodGet, "/api/v1/summary?namespace=other", nil), http.StatusOK)
}

// What the API cannot read in a namespace it does not watch, it cannot
// change or delete there either: the answer is the 404 of a read.
func TestWatchNamespacesWrites(t *testing.T) {
	other := cloudAccount("other", "cloud-other")
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.WatchNamespaces = []string{"default"}
	}}, other, managedSecret("other", "cloud-other-credentials", other, map[string]string{"token": "t"}), cloudHost("other", "cloud-other", "1"))

	expectStatus(t, e.admin(http.MethodGet, "/api/v1/accounts/other/cloud-other", nil), http.StatusNotFound)
	expectError(t, e.admin(http.MethodDelete, "/api/v1/accounts/other/cloud-other", nil), http.StatusNotFound, CodeNotFound, "meshiaccount other/cloud-other not found")
	expectError(t, e.admin(http.MethodPatch, "/api/v1/accounts/other/cloud-other", `{"paused":true}`), http.StatusNotFound, CodeNotFound)
	expectError(t, e.admin(http.MethodPost, "/api/v1/accounts/other/cloud-other/sync", nil), http.StatusNotFound, CodeNotFound)
	expectError(t, e.admin(http.MethodPatch, "/api/v1/hosts/other/cloud-other-1", `{"maintenance":true}`), http.StatusNotFound, CodeNotFound)
	expectError(t, e.admin(http.MethodDelete, "/api/v1/hosts/other/cloud-other-1", nil), http.StatusNotFound, CodeNotFound)
	expectError(t, e.admin(http.MethodPost, "/api/v1/hosts/other/cloud-other-1/actions", `{"action":"refresh"}`), http.StatusNotFound, CodeNotFound)
	a := e.getAccount("other", "cloud-other")
	if a.Spec.Paused || a.DeletionTimestamp != nil || len(a.Annotations) != 0 {
		t.Errorf("an account in an unwatched namespace was changed: %+v", a)
	}
	if h := e.getHost("other", "cloud-other-1"); h.Spec.Maintenance || len(h.Annotations) != 0 {
		t.Errorf("a host in an unwatched namespace was changed: %+v", h)
	}

	// The client itself refuses writes there (no later write path can
	// escape the scope); cluster-scoped and watched objects go through.
	c := e.srv.opts.Client
	ctx := context.Background()
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: "cloud-other"}}
	for name, err := range map[string]error{
		"create":     c.Create(ctx, cloudAccount("other", "new")),
		"update":     c.Update(ctx, other.DeepCopy()),
		"patch":      c.Patch(ctx, acct, client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"paused":true}}`))),
		"delete":     c.Delete(ctx, acct),
		"delete all": c.DeleteAllOf(ctx, &v1alpha1.MeshiHost{}, client.InNamespace("other")),
	} {
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("%s in an unwatched namespace: %v, want not found", name, err)
		}
	}
	if err := c.DeleteAllOf(ctx, &v1alpha1.MeshiHost{}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("delete all in every namespace: %v, want not found", err)
	}
	e.getAccount("other", "cloud-other")
	e.getHost("other", "cloud-other-1")
	if err := c.Create(ctx, cloudAccount("default", "new")); err != nil {
		t.Errorf("create in a watched namespace: %v", err)
	}
}
