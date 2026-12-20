// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
)

func fakeSystemCache(t *testing.T) (*systemCache, *informertest.FakeInformers, *informertest.FakeInformers) {
	t.Helper()
	scheme, err := NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	main := &informertest.FakeInformers{Scheme: scheme}
	system := &informertest.FakeInformers{Scheme: scheme}
	return &systemCache{scheme: scheme, main: main, system: system, used: map[string]bool{}}, main, system
}

// TestSystemCacheRoutes: the sign-in kinds come from the cache of the
// system namespace, every other kind from the main cache, lists too.
func TestSystemCacheRoutes(t *testing.T) {
	c, main, system := fakeSystemCache(t)
	for _, tc := range []struct {
		obj  client.Object
		want cache.Cache
	}{
		{&authv1alpha1.MeshiUser{}, system},
		{&authv1alpha1.MeshiRoleBinding{}, system},
		{&authv1alpha1.MeshiSession{}, system},
		{&v1alpha1.MeshiAccount{}, main},
		{&v1alpha1.MeshiHost{}, main},
		{&v1alpha1.MeshiHostDisks{}, main},
	} {
		got, err := c.forObject(tc.obj)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%T: the wrong cache", tc.obj)
		}
	}
	got, err := c.forObject(&authv1alpha1.MeshiSessionList{})
	if err != nil || got != system {
		t.Errorf("a list of sessions: the wrong cache (%v)", err)
	}
	got, err = c.forObject(&v1alpha1.MeshiHostList{})
	if err != nil || got != main {
		t.Errorf("a list of hosts: the wrong cache (%v)", err)
	}

	if len(c.usedKinds()) != 3 {
		t.Errorf("used kinds %v, want the three sign-in kinds", c.usedKinds())
	}

	c, main, system = fakeSystemCache(t)
	ctx := context.Background()
	if _, err := c.GetInformer(ctx, &authv1alpha1.MeshiUser{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetInformer(ctx, &v1alpha1.MeshiAccount{}); err != nil {
		t.Fatal(err)
	}
	if len(system.InformersByGVK) != 1 || len(main.InformersByGVK) != 1 {
		t.Errorf("informers: system %v, main %v", system.InformersByGVK, main.InformersByGVK)
	}
	for gvk := range system.InformersByGVK {
		if gvk.Kind != "MeshiUser" {
			t.Errorf("the system cache has an informer of %s", gvk.Kind)
		}
	}
	if kinds := c.usedKinds(); !slices.Equal(kinds, []string{"MeshiUser"}) {
		t.Errorf("used kinds %v, want MeshiUser", kinds)
	}
	if err := c.RemoveInformer(ctx, &authv1alpha1.MeshiUser{}); err != nil || len(system.InformersByGVK) != 0 {
		t.Errorf("removing the users' informer: %v, %v", err, system.InformersByGVK)
	}
	if !c.WaitForCacheSync(ctx) {
		t.Error("WaitForCacheSync: false")
	}
}

// TestWithoutTexts: the cache keeps that there was a look and a
// decision, not what they say.
func TestWithoutTexts(t *testing.T) {
	d := &v1alpha1.MeshiHostDisks{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-2345678"},
		Spec:       v1alpha1.MeshiHostDisksSpec{Decision: &v1alpha1.DiskDecision{Hash: "def", Text: "{}"}},
		Status:     v1alpha1.MeshiHostDisksStatus{Survey: &v1alpha1.DiskSurvey{Format: 1, Hash: "abc", Text: "{}"}},
	}
	got, err := withoutTexts(d)
	if err != nil {
		t.Fatal(err)
	}
	if d := got.(*v1alpha1.MeshiHostDisks); d.Name != "robot-main-2345678" || d.Status.Survey.Hash != "abc" || d.Status.Survey.Text != "" ||
		d.Spec.Decision.Hash != "def" || d.Spec.Decision.Text != "" {
		t.Errorf("%+v", d)
	}
	for _, obj := range []any{&v1alpha1.MeshiHostDisks{}, &v1alpha1.MeshiHost{}, "a tombstone"} {
		if got, err := withoutTexts(obj); err != nil || got != obj {
			t.Errorf("%T became %v, %v", obj, got, err)
		}
	}
}

// TestNewWithoutDisksCRD: the manager is made without the CRD of
// MeshiHostDisks too, so that meshi starts and its log says which kind it
// waits for (docs/install.md, "CRDs and new fields").
func TestNewWithoutDisksCRD(t *testing.T) {
	testenv.KubernetesOnly(t, "the database has the CRDs of its meshi, always")
	all, err := filepath.Glob(filepath.Join("..", "..", "config", "crd", "bases", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	others := slices.DeleteFunc(slices.Clone(all), func(file string) bool { return strings.HasSuffix(file, "_meshihostdisks.yaml") })
	if len(others) != len(all)-1 {
		t.Fatalf("the CRDs: %v", all)
	}
	cfg, _ := startEnvCRDs(t, others...)
	opts := DefaultOptions()
	opts.APIBindAddress = testport.Addr(t)
	opts.HealthProbeBindAddress = "0"
	opts.MetricsBindAddress = "0"
	opts.AuthMode = "none"
	opts.UmpStorage = noStorage
	opts.AuditLog = io.Discard
	opts.skipNameValidation = true
	if _, err := New(t.Context(), cfg, opts); err != nil {
		t.Error(err)
	}
}

// TestSystemCacheStart: an error of either cache stops both and is
// returned.
func TestSystemCacheStart(t *testing.T) {
	c, main, _ := fakeSystemCache(t)
	if err := c.Start(context.Background()); err != nil {
		t.Errorf("Start: %v", err)
	}
	main.Error = errors.New("no watch")
	if err := c.Start(context.Background()); err == nil || err.Error() != "no watch" {
		t.Errorf("Start with a failing cache: %v", err)
	}
	if _, err := newSystemCache(nil, cache.Options{}, ""); err == nil {
		t.Error("a cache without the system namespace was made")
	}
}
