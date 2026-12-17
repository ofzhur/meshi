// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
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

// scopedReader is an API reader with the rights of Roles in one namespace.
type scopedReader struct {
	client.Reader
	namespace string
}

func (r scopedReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key.Namespace != r.namespace {
		return apierrors.NewForbidden(schema.GroupResource{Group: v1alpha1.GroupVersion.Group, Resource: "meshiosprofiles"}, key.Name,
			fmt.Errorf("cannot get the resource in the namespace %q", key.Namespace))
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

// What the API reads past the cache in a namespace it does not watch is
// not found either, whether meshi's RBAC reaches there or not.
func TestWatchNamespacesPastTheCache(t *testing.T) {
	for name, reader := range map[string]func(c client.Client) client.Reader{
		"Roles":         func(c client.Client) client.Reader { return scopedReader{c, "default"} },
		"a ClusterRole": func(c client.Client) client.Reader { return c },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: func(o *Options) {
				o.WatchNamespaces = []string{"default"}
				o.APIReader = reader(o.Client)
			}}, ownProfile("default", "web"), ownProfile("other", "web"))
			body := map[string]any{"yaml": webProfile + "# changed\n"}
			const other = "/api/v1/osprofiles/other/web"
			for _, rec := range []*httptest.ResponseRecorder{
				e.admin(http.MethodGet, other, nil),
				e.admin(http.MethodPatch, other, body),
				e.admin(http.MethodPatch, other+"?dryRun=true", body),
				e.admin(http.MethodDelete, other, nil),
			} {
				expectError(t, rec, http.StatusNotFound, CodeNotFound, "meshiosprofile other/web not found")
			}
			if p := e.getOSProfile("other", "web"); p.Spec.YAML != webProfile || p.DeletionTimestamp != nil {
				t.Errorf("a profile in an unwatched namespace was changed: %+v", p)
			}
			if log := strings.Join(e.logs.all(), "\n"); strings.Contains(log, "API request failed") {
				t.Errorf("the log has an error: %s", log)
			}

			// the watched namespace is read as before
			const at = "/api/v1/osprofiles/default/web"
			expectStatus(t, e.admin(http.MethodPatch, at, body), http.StatusOK)
			expectStatus(t, e.admin(http.MethodDelete, at, nil), http.StatusNoContent)
		})
	}
}

// Lists and the summary show the namespaces where the principal holds
// inventory.read, and nothing of the others, also when the query names
// one (design section 4.5).
func TestListsPerNamespace(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice",
		authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}},
		authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-b"}})
	ts.add("s-dave", "dave", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-c"}})
	ts.add("s-root", "root", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{authz.AllNamespaces}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)},
		cloudAccount("team-a", "cloud-a"), cloudAccount("team-b", "cloud-b"), robotAccount(),
		cloudHost("team-a", "cloud-a", "1"), cloudHost("team-b", "cloud-b", "2"), robotHost("2345678"), robotHost("3456789"))

	for _, tt := range []struct {
		name, session, query string
		want                 []string // namespaces of the objects, sorted
	}{
		{"operator and viewer", "s-alice", "", []string{"team-a", "team-b"}},
		{"a namespace read", "s-alice", "?namespace=team-b", []string{"team-b"}},
		{"a namespace not read", "s-alice", "?namespace=default", nil},
		{"a namespace without objects", "s-dave", "", nil},
		{"all namespaces", "s-root", "", []string{"default", "team-a", "team-b"}},
		{"all namespaces, one asked", "s-root", "?namespace=default", []string{"default"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			rec := e.as(tt.session, http.MethodGet, "/api/v1/accounts"+tt.query, nil)
			expectStatus(t, rec, http.StatusOK)
			var got []string
			for _, a := range decode[AccountList](t, rec).Items {
				got = append(got, a.Namespace)
			}
			sort.Strings(got)
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("accounts in %v, want %v", got, tt.want)
			}

			rec = e.as(tt.session, http.MethodGet, "/api/v1/hosts"+tt.query, nil)
			expectStatus(t, rec, http.StatusOK)
			hosts := decode[HostList](t, rec)
			nss := map[string]bool{}
			for _, h := range hosts.Items {
				nss[h.Namespace] = true
			}
			got = got[:0]
			for ns := range nss {
				got = append(got, ns)
			}
			sort.Strings(got)
			if strings.Join(got, ",") != strings.Join(tt.want, ",") || hosts.Total != len(hosts.Items) {
				t.Errorf("hosts in %v (total %d of %d), want %v", got, hosts.Total, len(hosts.Items), tt.want)
			}

			rec = e.as(tt.session, http.MethodGet, "/api/v1/summary"+tt.query, nil)
			expectStatus(t, rec, http.StatusOK)
			sum := decode[Summary](t, rec)
			if sum.Hosts.Total != len(hosts.Items) || sum.Accounts.Total != len(tt.want) {
				t.Errorf("summary of %d hosts and %d accounts, want %d and %d", sum.Hosts.Total, sum.Accounts.Total, len(hosts.Items), len(tt.want))
			}
		})
	}
	e.t = t
	// A principal without inventory.read anywhere gets no list at all.
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}})
	for _, path := range []string{"/api/v1/accounts", "/api/v1/hosts", "/api/v1/summary", "/api/v1/events"} {
		expectError(t, e.as("s-carol", http.MethodGet, path, nil), http.StatusForbidden, CodeForbidden, "inventory.read")
	}
}

// The scope of a list request.
func TestListScope(t *testing.T) {
	alice := &authz.Principal{Name: "user:alice", Kind: authz.KindUser}
	alice.SetGrants(authz.Grants{Roles: []authz.RoleGrant{
		{Role: authz.RoleViewer, Namespaces: []string{"team-b", "team-a"}},
		{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}},
	}})
	root := &authz.Principal{Name: "token:viewer", Kind: authz.KindToken}
	root.SetGrants(authz.FixedGrants(authz.RoleViewer))
	for _, tt := range []struct {
		p     *authz.Principal
		query string
		want  readScope
	}{
		{alice, "", readScope{namespaces: []string{"team-a", "team-b"}}},
		{alice, "?namespace=team-a", readScope{namespaces: []string{"team-a"}}},
		{alice, "?namespace=default", readScope{}},
		{root, "", readScope{all: true}},
		{root, "?namespace=default", readScope{namespaces: []string{"default"}}},
		{nil, "", readScope{}},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/hosts"+tt.query, nil)
		if tt.p != nil {
			r = r.WithContext(authz.WithPrincipal(r.Context(), tt.p))
		}
		if got := listScope(r); got.all != tt.want.all || strings.Join(got.namespaces, ",") != strings.Join(tt.want.namespaces, ",") {
			t.Errorf("%v%s: scope %+v, want %+v", tt.p, tt.query, got, tt.want)
		}
	}
}
