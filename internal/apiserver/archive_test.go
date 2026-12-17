// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/testenv"
)

// accountOwner is the owner reference the sync worker gives the hosts
// of robot-main.
func accountOwner() metav1.OwnerReference {
	return *metav1.NewControllerRef(robotAccount(), v1alpha1.GroupVersion.WithKind("MeshiAccount"))
}

func owned(h *v1alpha1.MeshiHost) { h.OwnerReferences = []metav1.OwnerReference{accountOwner()} }

// sameOwner compares owner references by value.
func sameOwner(a, b metav1.OwnerReference) bool {
	return a.APIVersion == b.APIVersion && a.Kind == b.Kind && a.Name == b.Name && a.UID == b.UID &&
		(a.Controller != nil && *a.Controller) == (b.Controller != nil && *b.Controller)
}

// archived is a host archived through the API: spec.archive, no owner.
func archived(reason string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.OwnerReferences = nil
		h.Spec.Archive = v1alpha1.NewArchive(h, reason, "token:admin", t0.Add(-2*time.Hour))
		h.Status.Phase = v1alpha1.HostArchived
	}
}

// liveKey marks a read past the cache: liveReader's.
type liveKey struct{}

// liveReader is the API reader of a test whose cache lags behind (see
// lagging): its reads carry liveKey.
type liveReader struct{ client.Reader }

func (r liveReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return r.Reader.Get(context.WithValue(ctx, liveKey{}, true), key, obj, opts...)
}

func (r liveReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return r.Reader.List(context.WithValue(ctx, liveKey{}, true), list, opts...)
}

// lagging is a Get interceptor for a cache that still holds the objects
// in *stale: a read not through liveReader gets the stale copy.
func lagging(stale *[]client.Object) func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
	return func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if ctx.Value(liveKey{}) == nil {
			for _, o := range *stale {
				if reflect.TypeOf(o) == reflect.TypeOf(obj) && client.ObjectKeyFromObject(o) == key {
					reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(o.DeepCopyObject()).Elem())
					return nil
				}
			}
		}
		return c.Get(ctx, key, obj, opts...)
	}
}

// laggingEnv is a server whose cache still holds the objects in *stale.
func laggingEnv(t *testing.T, stale *[]client.Object, objs ...client.Object) *testEnv {
	funcs := interceptor.Funcs{Get: lagging(stale)}
	return newEnvWith(t, envConfig{interceptors: &funcs, opts: func(o *Options) { o.APIReader = liveReader{o.Client} }}, objs...)
}

// liveHost reads a host as the API server has it, past a lagging cache.
func (e *testEnv) liveHost(namespace, name string) *v1alpha1.MeshiHost {
	e.t.Helper()
	var h v1alpha1.MeshiHost
	if err := (liveReader{e.client}).Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &h); err != nil {
		e.t.Fatal(err)
	}
	return &h
}

func TestArchiveHost(t *testing.T) {
	other := metav1.OwnerReference{APIVersion: "v1", Kind: "ConfigMap", Name: "keep", UID: "uid-keep"}
	e := newEnv(t, robotAccount(),
		robotHost("2345678", owned),
		robotHost("2345679", owned, func(h *v1alpha1.MeshiHost) {
			h.OwnerReferences = append(h.OwnerReferences, other)
			h.Spec.Price = &v1alpha1.PriceSpec{Amount: "49.00", Currency: "EUR", Period: "month"}
			h.Spec.Since = "2024-03-01"
		}),
		robotHost("2345680"),
		robotHost("2345681", func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
		}),
		robotHost("2345682", func(h *v1alpha1.MeshiHost) {
			h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{ID: "0123456789abcdef", Action: "refresh", RequestedAt: t0}.String()}
		}),
		robotHost("2345683"),
	)
	path := func(id string) string { return "/api/v1/hosts/default/robot-main-" + id + "/archive" }

	rec := e.admin(http.MethodPost, path("2345678"), map[string]any{"reason": "cancelled at Hetzner"})
	expectStatus(t, rec, http.StatusOK)
	d := decode[HostDetail](t, rec)
	a := d.Archive
	if d.Phase != "Archived" || a == nil || a.Reason != "cancelled at Hetzner" || a.ArchivedBy != "token:admin" || a.ArchivedAt == nil || !a.ArchivedAt.Equal(t0) {
		t.Fatalf("answer: phase %s, archive %+v", d.Phase, a)
	}
	if a.Price == nil || *a.Price != (Price{Amount: 39, Currency: "EUR", Period: "month", Source: "provider"}) || a.Since == nil || *a.Since != "2026-12-11" || a.SinceSource != "firstSeen" {
		t.Errorf("snapshot %+v %v %q", a.Price, a.Since, a.SinceSource)
	}
	h := e.getHost("default", "robot-main-2345678")
	if h.Spec.Archive == nil || h.Spec.Archive.Price == nil || h.Spec.Archive.Price.Amount != "39.00" || h.Spec.Archive.PriceSource != "provider" ||
		h.Spec.Archive.Since != "2026-12-11" || h.Spec.Archive.SinceSource != "firstSeen" {
		t.Errorf("stored archive %+v", h.Spec.Archive)
	}
	if len(h.OwnerReferences) != 0 {
		t.Errorf("owners %+v: the account's should be gone", h.OwnerReferences)
	}
	// the reason is the api.write event's
	writes := e.audit.Named(audit.APIWrite)
	if w := writes[len(writes)-1]; w.Reason != "cancelled at Hetzner" || w.Outcome != audit.Success || w.Actor.Name != "token:admin" ||
		w.Details["path"] != path("2345678") || w.Details["method"] != "POST" {
		t.Errorf("audit event %+v", w)
	}
	if !strings.Contains(strings.Join(e.logs.all(), "\n"), "host archived") {
		t.Errorf("log %q", e.logs.all())
	}

	// a manual price and date are the snapshot's; another owner stays
	rec = e.admin(http.MethodPost, path("2345679"), map[string]any{})
	expectStatus(t, rec, http.StatusOK)
	h = e.getHost("default", "robot-main-2345679")
	if a := h.Spec.Archive; a == nil || a.Reason != "" || a.Price == nil || a.Price.Amount != "49.00" || a.PriceSource != "manual" || a.Since != "2024-03-01" || a.SinceSource != "manual" {
		t.Errorf("stored archive %+v", h.Spec.Archive)
	}
	if len(h.OwnerReferences) != 1 || !sameOwner(h.OwnerReferences[0], other) {
		t.Errorf("owners %+v, want the other one only", h.OwnerReferences)
	}

	// no body at all
	rec = e.admin(http.MethodPost, path("2345680"), nil)
	expectStatus(t, rec, http.StatusOK)
	if w := e.audit.Named(audit.APIWrite); w[len(w)-1].Reason != "" {
		t.Errorf("audit reason %q for no reason", w[len(w)-1].Reason)
	}
	// an empty body with a JSON Content-Type, as many clients send
	rec = e.admin(http.MethodPost, path("2345683"), " \n")
	expectStatus(t, rec, http.StatusOK)
	if a := e.getHost("default", "robot-main-2345683").Spec.Archive; a == nil || a.Reason != "" {
		t.Errorf("stored archive %+v", a)
	}

	for _, tt := range []struct {
		name, id string
		body     any
		token    string
		status   int
		code     string
		part     string
	}{
		{"again", "2345678", nil, adminToken, http.StatusConflict, CodeConflict, "is archived already"},
		{"claimed", "2345681", nil, adminToken, http.StatusConflict, CodeConflict, "is claimed by meshimachine default/md-0-abc; a claimed host cannot be archived"},
		{"pending", "2345682", nil, adminToken, http.StatusConflict, CodeConflict, "has a refresh request (id 0123456789abcdef) that is not done yet"},
		{"long reason", "2345682", map[string]any{"reason": strings.Repeat("ä", 1025)}, adminToken, http.StatusUnprocessableEntity, CodeInvalid, "reason: must be at most 1024 characters, not 1025"},
		{"unknown field", "2345682", map[string]any{"why": "x"}, adminToken, http.StatusBadRequest, CodeBadRequest, `unknown field "why"`},
		{"not JSON", "2345682", "reason=x", adminToken, http.StatusBadRequest, CodeBadRequest, "Content-Type"},
		{"no host", "1", nil, adminToken, http.StatusNotFound, CodeNotFound, "meshihost default/robot-main-1 not found"},
		{"viewer", "2345682", nil, viewerToken, http.StatusForbidden, CodeForbidden, "hosts.update"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.t = t
			var rec = e.do(http.MethodPost, path(tt.id), tt.token, tt.body)
			if s, ok := tt.body.(string); ok {
				r := newRequest(t, http.MethodPost, path(tt.id), s)
				r.Header.Set("Authorization", "Bearer "+tt.token)
				r.Header.Del("Content-Type")
				rec = serve(e, r)
			}
			expectError(t, rec, tt.status, tt.code, tt.part)
		})
	}
	e.t = t
	// a reason of 1024 characters is fine, however many bytes they take
	rec = e.admin(http.MethodPost, path("2345681"), map[string]any{"reason": strings.Repeat("ä", 1024)})
	expectError(t, rec, http.StatusConflict, CodeConflict, "claimed")
	if w := e.audit.Named(audit.APIWrite); w[len(w)-1].Reason != CodeConflict || w[len(w)-1].Outcome != audit.Failure {
		t.Errorf("audit event of a refused archive %+v", w[len(w)-1])
	}
	if h := e.getHost("default", "robot-main-2345682"); h.Spec.Archive != nil {
		t.Errorf("a refused archive stored %+v", h.Spec.Archive)
	}
}

// TestArchiveHostChangedMeanwhile: the host is claimed between the read
// and the write; the write's test of the resourceVersion fails, and the
// fresh read refuses the archive.
func TestArchiveHostChangedMeanwhile(t *testing.T) {
	raced := false
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if _, ok := obj.(*v1alpha1.MeshiHost); ok && !raced {
			raced = true
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), fresh); err != nil {
				return err
			}
			fresh.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-xyz"}
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", owned))
	rec := e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-2345678/archive", nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "claimed by meshimachine default/md-0-xyz")
	if h := e.getHost("default", "robot-main-2345678"); h.Spec.Archive != nil || len(h.OwnerReferences) != 1 {
		t.Errorf("archive %+v, owners %+v", h.Spec.Archive, h.OwnerReferences)
	}

	// a change that does not matter: the second try goes through
	raced = false
	funcs.Patch = func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if _, ok := obj.(*v1alpha1.MeshiHost); ok && !raced {
			raced = true
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), fresh); err != nil {
				return err
			}
			fresh.Spec.Description = "changed meanwhile"
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}
	e = newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678", owned))
	rec = e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-2345678/archive", nil)
	expectStatus(t, rec, http.StatusOK)
	if h := e.getHost("default", "robot-main-2345678"); h.Spec.Archive == nil || len(h.OwnerReferences) != 0 || h.Spec.Description != "changed meanwhile" || !raced {
		t.Errorf("archive %+v, owners %+v, description %q", h.Spec.Archive, h.OwnerReferences, h.Spec.Description)
	}
}

func TestRestoreHost(t *testing.T) {
	other := metav1.OwnerReference{APIVersion: "v1", Kind: "ConfigMap", Name: "keep", UID: "uid-keep"}
	gone := func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "gone" }
	e := newEnv(t, robotAccount(),
		robotHost("2345678", archived("returned")),
		robotHost("2345679", archived(""), func(h *v1alpha1.MeshiHost) { h.OwnerReferences = []metav1.OwnerReference{other} }),
		robotHost("2345680"),
		robotHost("2345681", archived(""), gone, func(h *v1alpha1.MeshiHost) {
			h.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionListed, metav1.ConditionFalse, "NotListed", "")}
		}),
		// still listed when its account went: nothing would ever sync it
		robotHost("2345682", archived("cancelled"), gone),
	)
	path := func(id string) string { return "/api/v1/hosts/default/robot-main-" + id + "/archive" }

	rec := e.admin(http.MethodDelete, path("2345678"), nil)
	expectStatus(t, rec, http.StatusOK)
	if d := decode[HostDetail](t, rec); d.Phase != "Available" || d.Archive != nil {
		t.Errorf("answer: phase %s, archive %+v", d.Phase, d.Archive)
	}
	h := e.getHost("default", "robot-main-2345678")
	if h.Spec.Archive != nil || len(h.OwnerReferences) != 1 || !sameOwner(h.OwnerReferences[0], accountOwner()) {
		t.Errorf("archive %+v, owners %+v: want the account back", h.Spec.Archive, h.OwnerReferences)
	}
	if !strings.Contains(strings.Join(e.logs.all(), "\n"), "host restored from the archive") {
		t.Errorf("log %q", e.logs.all())
	}

	// with another owner: the account's is added
	rec = e.admin(http.MethodDelete, path("2345679"), nil)
	expectStatus(t, rec, http.StatusOK)
	if h := e.getHost("default", "robot-main-2345679"); len(h.OwnerReferences) != 2 || !sameOwner(h.OwnerReferences[0], other) || !sameOwner(h.OwnerReferences[1], accountOwner()) {
		t.Errorf("owners %+v", h.OwnerReferences)
	}

	// the account is gone: the host stays archived, listed or not
	for _, id := range []string{"2345681", "2345682"} {
		rec = e.admin(http.MethodDelete, path(id), nil)
		expectError(t, rec, http.StatusConflict, CodeConflict,
			"meshihost default/robot-main-"+id+": its account gone is gone; add the account again before restoring the host, or delete the host")
		if h := e.getHost("default", "robot-main-"+id); h.Spec.Archive == nil || len(h.OwnerReferences) != 0 {
			t.Errorf("%s: archive %+v, owners %+v", id, h.Spec.Archive, h.OwnerReferences)
		}
	}
	// and one that is being deleted
	deleting := robotAccount()
	deleting.Name, deleting.UID = "deleting", "uid-deleting"
	deleting.Finalizers = []string{"test/keep"}
	deleting.ResourceVersion = ""
	ctx := context.Background()
	if err := e.client.Create(ctx, deleting); err != nil {
		t.Fatal(err)
	}
	if err := e.client.Delete(ctx, deleting); err != nil {
		t.Fatal(err)
	}
	stored := e.getHost("default", "robot-main-2345681")
	stored.Spec.AccountRef.Name = "deleting"
	if err := e.client.Update(ctx, stored); err != nil {
		t.Fatal(err)
	}
	rec = e.admin(http.MethodDelete, path("2345681"), nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "its account deleting is being deleted")

	rec = e.admin(http.MethodDelete, path("2345680"), nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "meshihost default/robot-main-2345680 is not archived")
	rec = e.admin(http.MethodDelete, path("2345678"), nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "is not archived")
	rec = e.do(http.MethodDelete, path("2345680"), viewerToken, nil)
	expectError(t, rec, http.StatusForbidden, CodeForbidden, "hosts.update")
	rec = e.admin(http.MethodDelete, path("1"), nil)
	expectError(t, rec, http.StatusNotFound, CodeNotFound)
}

// TestRestoreHostAccountJustDeleted: the cache still holds an account
// the API server has deleted. The restore reads the account past the
// cache and refuses, instead of giving the host an owner that is gone,
// for which the garbage collector would delete the host.
func TestRestoreHostAccountJustDeleted(t *testing.T) {
	stale := []client.Object{robotAccount()}
	e := laggingEnv(t, &stale, robotHost("2345682", archived("cancelled")))
	rec := e.admin(http.MethodDelete, "/api/v1/hosts/default/robot-main-2345682/archive", nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "its account robot-main is gone")
	if h := e.liveHost("default", "robot-main-2345682"); h.Spec.Archive == nil || len(h.OwnerReferences) != 0 {
		t.Errorf("archive %+v, owners %+v", h.Spec.Archive, h.OwnerReferences)
	}
}

// TestPatchHostCacheBehind: the cache has not seen a restore or an
// archive yet. A price, a date or maintenance is written locked to the
// copy it was decided from, so the host is read again past the cache
// instead of getting the record of an archive it no longer has, or an
// archive whose record keeps the old price.
func TestPatchHostCacheBehind(t *testing.T) {
	var stale []client.Object
	e := laggingEnv(t, &stale, robotAccount(),
		robotHost("2345678", owned, func(h *v1alpha1.MeshiHost) {
			h.Spec.Price = &v1alpha1.PriceSpec{Amount: "49.00", Currency: "EUR", Period: "month"}
		}),
		robotHost("2345679", archived("returned")),
	)
	path := func(id string) string { return "/api/v1/hosts/default/robot-main-" + id }
	price := map[string]any{"amount": 59, "currency": "EUR", "period": "month"}

	// restored, and archived in the cache: no record to correct
	stale = []client.Object{e.liveHost("default", "robot-main-2345679")}
	expectStatus(t, e.admin(http.MethodDelete, path("2345679")+"/archive", nil), http.StatusOK)
	for _, body := range []map[string]any{{"price": price}, {"price": nil, "since": "2023-05-01"}} {
		rec := e.admin(http.MethodPatch, path("2345679"), body)
		expectStatus(t, rec, http.StatusOK)
		if d := decode[HostDetail](t, rec); d.Archive != nil || d.Phase == "Archived" {
			t.Errorf("%v: answer: phase %s, archive %+v", body, d.Phase, d.Archive)
		}
		if h := e.liveHost("default", "robot-main-2345679"); h.Spec.Archive != nil {
			t.Errorf("%v: a restored host got the archive %+v", body, h.Spec.Archive)
		}
	}

	// archived, and live in the cache: the record follows the price, and
	// maintenance is refused
	stale = []client.Object{e.liveHost("default", "robot-main-2345678")}
	expectStatus(t, e.admin(http.MethodPost, path("2345678")+"/archive", nil), http.StatusOK)
	expectStatus(t, e.admin(http.MethodPatch, path("2345678"), map[string]any{"price": price}), http.StatusOK)
	h := e.liveHost("default", "robot-main-2345678")
	if a := h.Spec.Archive; h.Spec.Price == nil || h.Spec.Price.Amount != "59.00" || a == nil || a.Price == nil || a.Price.Amount != "59.00" || a.PriceSource != "manual" {
		t.Errorf("price %+v, archive %+v", h.Spec.Price, a)
	}
	rec := e.admin(http.MethodPatch, path("2345678"), map[string]any{"maintenance": true})
	expectError(t, rec, http.StatusConflict, CodeConflict, "is archived: maintenance does not apply to it")
	if h := e.liveHost("default", "robot-main-2345678"); h.Spec.Maintenance {
		t.Error("maintenance set on an archived host")
	}
	// labels and a description alone need no lock
	expectStatus(t, e.admin(http.MethodPatch, path("2345678"), map[string]any{"description": "returned"}), http.StatusOK)
	if h := e.liveHost("default", "robot-main-2345678"); h.Spec.Description != "returned" || h.Spec.Archive == nil {
		t.Errorf("description %q, archive %+v", h.Spec.Description, h.Spec.Archive)
	}
}

// TestArchivedHosts: the list leaves archived hosts out unless the phase
// filter names Archived; the detail shows the archive and the history;
// actions and maintenance are refused; the record can be corrected.
func TestArchivedHosts(t *testing.T) {
	at := t0.Add(-time.Hour)
	e := newEnv(t, robotAccount(),
		robotHost("2345678"),
		robotHost("2345679", archived("returned"), func(h *v1alpha1.MeshiHost) {
			h.Status.Price = nil
			h.Spec.Price = &v1alpha1.PriceSpec{Amount: "49.00", Currency: "EUR", Period: "month"}
			h.Spec.Archive = v1alpha1.NewArchive(h, "returned", "token:admin", at)
			h.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionListed, metav1.ConditionFalse, "NotListed", "")}
			h.Status.History = []v1alpha1.HistoryEntry{
				{Time: metav1.NewTime(t0.Add(-24 * time.Hour)), Type: v1alpha1.HistoryDiscovered},
				{Time: metav1.NewTime(at), Type: v1alpha1.HistoryArchived, By: "token:admin", Message: "returned"},
				{Time: metav1.NewTime(t0.Add(-time.Hour)), Type: v1alpha1.HistoryMissing},
			}
		}),
		robotHost("2345680", archived(""), func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "gone" }),
	)
	list := func(query string) []string {
		t.Helper()
		rec := e.admin(http.MethodGet, "/api/v1/hosts"+query, nil)
		expectStatus(t, rec, http.StatusOK)
		var names []string
		l := decode[HostList](t, rec)
		for _, h := range l.Items {
			names = append(names, h.Name)
		}
		if l.Total != len(names) {
			t.Errorf("%s: total %d of %d", query, l.Total, len(names))
		}
		return names
	}
	if got := strings.Join(list(""), " "); got != "robot-main-2345678" {
		t.Errorf("hosts %s", got)
	}
	if got := strings.Join(list("?phase=Archived"), " "); got != "robot-main-2345679 robot-main-2345680" {
		t.Errorf("archived hosts %s", got)
	}
	if got := strings.Join(list("?phase=Archived,Available&q=2345679"), " "); got != "robot-main-2345679" {
		t.Errorf("hosts %s", got)
	}

	path := "/api/v1/hosts/default/robot-main-2345679"
	rec := e.admin(http.MethodGet, path, nil)
	expectStatus(t, rec, http.StatusOK)
	d := decode[HostDetail](t, rec)
	if d.Phase != "Archived" || d.RemovedAt == nil || !d.RemovedAt.Equal(t0.Add(-time.Hour)) || !d.AccountExists {
		t.Errorf("phase %s, removedAt %v, accountExists %v", d.Phase, d.RemovedAt, d.AccountExists)
	}
	if a := d.Archive; a == nil || a.Reason != "returned" || a.Price == nil || a.Price.Source != "manual" || a.Price.Amount != 49 {
		t.Errorf("archive %+v", d.Archive)
	}
	if len(d.History) != 3 || d.History[1].Type != "Archived" || d.History[1].By != "token:admin" || d.History[1].Message != "returned" ||
		d.History[0].Time == nil || !d.History[0].Time.Equal(t0.Add(-24*time.Hour)) {
		t.Errorf("history %+v", d.History)
	}
	// the time of the last entry, as the list has it too
	if d.HistoryAt == nil || !d.HistoryAt.Equal(t0.Add(-time.Hour)) {
		t.Errorf("historyAt %v", d.HistoryAt)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(raw["history"], &[]any{&entry}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"time", "type", "phase", "action", "state", "operationID", "by", "message"} {
		if _, ok := entry[key]; !ok {
			t.Errorf("history entry %s lacks %s", raw["history"], key)
		}
	}
	rec = e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-2345680", nil)
	if d := decode[HostDetail](t, rec); d.AccountExists || d.History == nil || len(d.History) != 0 {
		t.Errorf("accountExists %v, history %v", d.AccountExists, d.History)
	}
	rec = e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", nil)
	if d := decode[HostDetail](t, rec); !d.AccountExists || d.Archive != nil || d.RemovedAt != nil {
		t.Errorf("a live host: accountExists %v, archive %+v, removedAt %v", d.AccountExists, d.Archive, d.RemovedAt)
	}
	if !strings.Contains(rec.Body.String(), `"archive":null`) || !strings.Contains(rec.Body.String(), `"removedAt":null`) || !strings.Contains(rec.Body.String(), `"history":[]`) {
		t.Errorf("detail JSON %s", rec.Body.String())
	}

	// no operations, no maintenance
	for _, action := range []string{"refresh", "reboot", "power-off"} {
		rec = e.admin(http.MethodPost, path+"/actions", map[string]any{"action": action, "force": true})
		expectError(t, rec, http.StatusConflict, CodeConflict, "is archived: meshi runs no operations on archived hosts; restore it first")
	}
	rec = e.admin(http.MethodPatch, path, map[string]any{"maintenance": true})
	expectError(t, rec, http.StatusConflict, CodeConflict, "is archived: maintenance does not apply to it")
	rec = e.admin(http.MethodPatch, path, map[string]any{"maintenance": false, "description": "x"})
	expectError(t, rec, http.StatusConflict, CodeConflict, "maintenance")

	// the record can be corrected: the archive's price and date follow
	rec = e.admin(http.MethodPatch, path, map[string]any{
		"description": "returned to Hetzner", "labels": map[string]any{"rack": "r1"},
		"price": map[string]any{"amount": 59, "currency": "EUR", "period": "month"}, "since": "2023-05-01",
	})
	expectStatus(t, rec, http.StatusOK)
	h := e.getHost("default", "robot-main-2345679")
	a := h.Spec.Archive
	if h.Spec.Description != "returned to Hetzner" || h.Labels["rack"] != "r1" || h.Spec.Price.Amount != "59.00" || h.Spec.Since != "2023-05-01" {
		t.Errorf("spec %+v, labels %v", h.Spec, h.Labels)
	}
	if a == nil || a.Reason != "returned" || !a.ArchivedAt.Time.Equal(at) || a.Price == nil || a.Price.Amount != "59.00" || a.PriceSource != "manual" ||
		a.Since != "2023-05-01" || a.SinceSource != "manual" {
		t.Errorf("archive %+v", a)
	}
	// removed: the archive has the provider's (none here) and firstSeen's
	rec = e.admin(http.MethodPatch, path, map[string]any{"price": nil, "since": nil})
	expectStatus(t, rec, http.StatusOK)
	a = e.getHost("default", "robot-main-2345679").Spec.Archive
	if a == nil || a.Price != nil || a.PriceSource != "" || a.Since != "2026-12-11" || a.SinceSource != "firstSeen" || a.Reason != "returned" {
		t.Errorf("archive %+v", a)
	}

	// deleting an archived host is hosts.delete's, as any host
	rec = e.do(http.MethodDelete, path, viewerToken, nil)
	expectError(t, rec, http.StatusForbidden, CodeForbidden, "hosts.delete")
	rec = e.admin(http.MethodDelete, path, nil)
	expectStatus(t, rec, http.StatusNoContent)
}

// TestDeleteAccountKeepsArchivedHosts: an archived host still owned by
// its account (archived with kubectl before the host controller let it
// go) is let go before the account is deleted.
func TestDeleteAccountKeepsArchivedHosts(t *testing.T) {
	e := newEnv(t, robotAccount(),
		robotHost("2345678", owned),
		robotHost("2345679", owned, func(h *v1alpha1.MeshiHost) {
			h.Spec.Archive = &v1alpha1.HostArchive{ArchivedBy: "kubectl", ArchivedAt: metav1.NewTime(t0)}
		}),
		robotHost("2345680", archived("")),
	)
	rec := e.admin(http.MethodDelete, "/api/v1/accounts/default/robot-main", nil)
	expectStatus(t, rec, http.StatusNoContent)
	if h := e.getHost("default", "robot-main-2345679"); len(h.OwnerReferences) != 0 || h.Spec.Archive == nil {
		t.Errorf("owners %+v, archive %+v", h.OwnerReferences, h.Spec.Archive)
	}
	// the live host keeps its owner, for the garbage collector
	if h := e.getHost("default", "robot-main-2345678"); len(h.OwnerReferences) != 1 {
		t.Errorf("owners %+v", h.OwnerReferences)
	}
	e.getHost("default", "robot-main-2345680")
}

// TestSummaryArchived: archived hosts count in hosts.archived only, even
// with a price or listed; archivedListed counts those still listed by an
// account that is there.
func TestSummaryArchived(t *testing.T) {
	missing := func(h *v1alpha1.MeshiHost) {
		h.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionListed, metav1.ConditionFalse, "NotListed", "")}
	}
	noPrice := func(h *v1alpha1.MeshiHost) { h.Status.Price = nil }
	hosts := []v1alpha1.MeshiHost{
		*robotHost("1"),
		// archived, still listed (a cancelled server until its term ends)
		*robotHost("2", archived("cancelled")),
		// archived and gone from the listing
		*robotHost("3", missing, archived("returned")),
		// archived without a price: not unpriced
		*robotHost("4", noPrice, archived("")),
		*robotHost("5", missing),
		// archived while listed, then its account went: nothing lists it
		*robotHost("6", archived("cancelled"), func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "gone" }),
	}
	s := summarize(hosts, []v1alpha1.MeshiAccount{*robotAccount()})
	if s.Hosts.Total != 2 || s.Hosts.Archived != 4 || s.Hosts.ArchivedListed != 2 || s.Hosts.Unpriced != 0 {
		t.Errorf("hosts %+v", s.Hosts)
	}
	if len(s.Hosts.ByPhase) != 6 || s.Hosts.ByPhase["Available"] != 1 || s.Hosts.ByPhase["Missing"] != 1 {
		t.Errorf("byPhase %v", s.Hosts.ByPhase)
	}
	if _, ok := s.Hosts.ByPhase["Archived"]; ok {
		t.Errorf("byPhase %v has Archived", s.Hosts.ByPhase)
	}
	if s.Hosts.ByPower["on"] != 2 || s.Hosts.ByProvider["hetzner-robot"] != 2 || s.Hosts.ByLocation["fsn1-dc14"] != 2 {
		t.Errorf("hosts %+v", s.Hosts)
	}
	if s.Capacity.Cores != 6 || len(s.MonthlyCost) != 1 || s.MonthlyCost[0].Amount != 39 {
		t.Errorf("capacity %+v, cost %+v: one host's", s.Capacity, s.MonthlyCost)
	}

	e := newEnv(t, robotAccount(), robotHost("1"), robotHost("2", archived("cancelled")))
	rec := e.admin(http.MethodGet, "/api/v1/summary", nil)
	expectStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"archived":1,"archivedListed":1`) ||
		!strings.Contains(rec.Body.String(), `"byPhase":{"Available":1,"Claimed":0,"Held":0,"Maintenance":0,"Missing":0,"Pending":0}`) {
		t.Errorf("summary %s", rec.Body.String())
	}
}

// TestNamespacesOfArchivedHosts: a namespace that holds only archived
// hosts is still in use.
func TestNamespacesOfArchivedHosts(t *testing.T) {
	e := newEnv(t, robotAccount(), cloudHost("team-b", "gone", "4711", archived("")))
	rec := e.admin(http.MethodGet, "/api/v1/info", nil)
	expectStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"team-b"`) {
		t.Errorf("info %s, want namespace team-b", rec.Body.String())
	}
}

// TestArchiveOnTheAPIServer archives and restores a host on a real API
// server: one JSON patch with its test of the resourceVersion, which the
// API server refuses when the host changed meanwhile, so that the write
// is tried again on a fresh copy.
func TestArchiveOnTheAPIServer(t *testing.T) {
	c := crdClient(t)
	ctx := context.Background()
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := testenv.CreateNamespace(ctx, c, nsObj); err != nil {
		t.Fatal(err)
	}
	namespace := nsObj.Name
	acct := robotAccount()
	acct.Namespace, acct.UID, acct.CreationTimestamp, acct.Status = namespace, "", metav1.Time{}, v1alpha1.MeshiAccountStatus{}
	if err := c.Create(ctx, acct); err != nil {
		t.Fatal(err)
	}
	h := bareHost(namespace, "robot-main", "2345678")
	h.CreationTimestamp = metav1.Time{}
	h.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(acct, v1alpha1.GroupVersion.WithKind("MeshiAccount"))}
	h.Spec.Price = &v1alpha1.PriceSpec{Amount: "49.00", Currency: "EUR", Period: "month"}
	if err := c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	// Another writer changes the host between the API's read and its
	// write, once; the cache may lag behind (stale).
	raced := false
	var stale []client.Object
	racing := interceptor.NewClient(c, interceptor.Funcs{Get: lagging(&stale), Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if _, ok := obj.(*v1alpha1.MeshiHost); ok && !raced {
			raced = true
			other := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"description":"changed meanwhile"}}`))
			if err := c.Patch(ctx, &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: obj.GetNamespace(), Name: obj.GetName()}}, other); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}})
	tokens := t.TempDir()
	writeFile(t, filepath.Join(tokens, "admin"), adminToken)
	srv, err := New(Options{Client: racing, APIReader: liveReader{racing}, TokensDir: tokens, DefaultNamespace: namespace, Version: "v0.1.0-test"})
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: tokens}
	path := "/api/v1/hosts/" + namespace + "/" + h.Name + "/archive"

	rec := e.admin(http.MethodPost, path, map[string]any{"reason": "returned"})
	expectStatus(t, rec, http.StatusOK)
	if !raced {
		t.Fatal("the write did not race")
	}
	stored := e.getHost(namespace, h.Name)
	a := stored.Spec.Archive
	if a == nil || a.Reason != "returned" || a.ArchivedBy != "token:admin" || a.Price == nil || a.Price.Amount != "49.00" || a.PriceSource != "manual" {
		t.Fatalf("archive %+v", a)
	}
	if len(stored.OwnerReferences) != 0 || stored.Spec.Description != "changed meanwhile" {
		t.Errorf("owners %+v, description %q", stored.OwnerReferences, stored.Spec.Description)
	}
	if d := decode[HostDetail](t, rec); d.Phase != "Archived" || d.Description != "changed meanwhile" {
		t.Errorf("answer: phase %s, description %q", d.Phase, d.Description)
	}

	// the CRD refuses a claim of the archived host
	claim := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"consumerRef":{"kind":"MeshiMachine","name":"m-1"}}}`))
	if err := c.Patch(ctx, stored.DeepCopy(), claim); err == nil || !strings.Contains(err.Error(), "an archived host cannot be claimed") {
		t.Errorf("claiming the archived host: %v", err)
	}

	// the record can be corrected on the archived host
	raced = true
	rec = e.admin(http.MethodPatch, "/api/v1/hosts/"+namespace+"/"+h.Name, map[string]any{
		"price": map[string]any{"amount": 59, "currency": "EUR", "period": "month"}, "since": "2023-05-01",
	})
	expectStatus(t, rec, http.StatusOK)
	if a := e.getHost(namespace, h.Name).Spec.Archive; a == nil || a.Price == nil || a.Price.Amount != "59.00" || a.Since != "2023-05-01" || a.Reason != "returned" {
		t.Errorf("archive %+v", a)
	}

	archivedCopy := e.getHost(namespace, h.Name)
	raced = false
	rec = e.admin(http.MethodDelete, path, nil)
	expectStatus(t, rec, http.StatusOK)
	stored = e.getHost(namespace, h.Name)
	if stored.Spec.Archive != nil || len(stored.OwnerReferences) != 1 || stored.OwnerReferences[0].UID != acct.UID || stored.OwnerReferences[0].Controller == nil || !*stored.OwnerReferences[0].Controller {
		t.Errorf("archive %+v, owners %+v", stored.Spec.Archive, stored.OwnerReferences)
	}
	if d := decode[HostDetail](t, rec); d.Archive != nil || d.Phase == "Archived" {
		t.Errorf("answer: phase %s, archive %+v", d.Phase, d.Archive)
	}

	// the cache has not seen the restore yet: the API server refuses the
	// write locked to the archived copy (a conflict, before it validates
	// the record that copy would correct), and the fresh copy has none
	stale = []client.Object{archivedCopy}
	rec = e.admin(http.MethodPatch, "/api/v1/hosts/"+namespace+"/"+h.Name, map[string]any{"price": nil})
	expectStatus(t, rec, http.StatusOK)
	if stored := e.getHost(namespace, h.Name); stored.Spec.Archive != nil || stored.Spec.Price != nil {
		t.Errorf("archive %+v, price %+v", stored.Spec.Archive, stored.Spec.Price)
	}
}

// TestOlderCRDRefusesArchive: on a cluster whose MeshiHost CRD predates
// spec.archive, archiving fails naming the CRD instead of dropping the
// archive and with it the host from the counts.
func TestOlderCRDRefusesArchive(t *testing.T) {
	dir := t.TempDir()
	files, err := filepath.Glob(filepath.Join(crdDir, "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("CRDs in %s: %v %v", crdDir, files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f, "_meshihosts.yaml") {
			var crd map[string]any
			if err := yaml.Unmarshal(data, &crd); err != nil {
				t.Fatal(err)
			}
			for _, v := range crd["spec"].(map[string]any)["versions"].([]any) {
				schema := v.(map[string]any)["schema"].(map[string]any)["openAPIV3Schema"].(map[string]any)
				spec := schema["properties"].(map[string]any)["spec"].(map[string]any)
				if spec["properties"].(map[string]any)["archive"] == nil {
					t.Fatal("the CRD has no spec.archive to take away")
				}
				delete(spec["properties"].(map[string]any), "archive")
				var rules []any
				for _, r := range spec["x-kubernetes-validations"].([]any) {
					if !strings.Contains(r.(map[string]any)["rule"].(string), "archive") {
						rules = append(rules, r)
					}
				}
				spec["x-kubernetes-validations"] = rules
			}
			if data, err = yaml.Marshal(crd); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(dir, filepath.Base(f)), string(data))
	}
	c := crdClientWith(t, dir)
	ctx := context.Background()
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := testenv.CreateNamespace(ctx, c, nsObj); err != nil {
		t.Fatal(err)
	}
	namespace := nsObj.Name
	h := bareHost(namespace, "robot-main", "2345678")
	h.CreationTimestamp = metav1.Time{}
	if err := c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	tokens := t.TempDir()
	writeFile(t, filepath.Join(tokens, "admin"), adminToken)
	srv, err := New(Options{Client: c, TokensDir: tokens, DefaultNamespace: namespace, Version: "v0.1.0-test"})
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: tokens}
	rec := e.admin(http.MethodPost, "/api/v1/hosts/"+namespace+"/"+h.Name+"/archive", map[string]any{"reason": "returned"})
	expectError(t, rec, http.StatusInternalServerError, CodeInternal,
		"the MeshiHost CRD in the cluster (meshihosts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know spec.archive",
		"upgrade meshi's CRDs")
	if stored := e.getHost(namespace, h.Name); stored.Spec.Archive != nil {
		t.Errorf("archive %+v", stored.Spec.Archive)
	}
}
