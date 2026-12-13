// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The API checks what it writes so that Kubernetes never refuses it: a
// refusal there would be a 500 instead of a 422 naming the field. These
// tests hold the API's checks against the CRDs on a real API server
// (envtest: KUBEBUILDER_ASSETS, e.g. bin/k8s/1.34.1) and skip without
// one.

// crdClient starts an API server with meshi's CRDs for one test.
func crdClient(t *testing.T) client.WithWatch {
	t.Helper()
	switch {
	case testing.Short():
		t.Skip("envtest does not run with -short")
	case os.Getenv("KUBEBUILDER_ASSETS") == "":
		t.Skip("KUBEBUILDER_ASSETS is not set: this test needs kube-apiserver and etcd (make test sets it to bin/k8s/<version>)")
	}
	scheme := testScheme(t)
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting envtest: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stopping envtest: %v", err)
		}
	})
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// subdomain is a DNS subdomain of n characters.
func subdomain(n int) string {
	var b strings.Builder
	for b.Len() < n {
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strings.Repeat("a", min(63, n-b.Len())))
	}
	return b.String()
}

func TestChecksAgreeWithTheCRDs(t *testing.T) {
	c := crdClient(t)
	ctx := context.Background()
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := c.Create(ctx, nsObj); err != nil {
		t.Fatal(err)
	}
	namespace := nsObj.Name
	dryRunAccount := func(mod func(*v1alpha1.MeshiAccountSpec)) error {
		a := &v1alpha1.MeshiAccount{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "robot-main"},
			Spec: v1alpha1.MeshiAccountSpec{
				Type:           v1alpha1.ProviderHetznerRobot,
				CredentialsRef: v1alpha1.SecretReference{Name: "robot-main-credentials"},
			},
		}
		mod(&a.Spec)
		return c.Create(ctx, a, client.DryRunAll)
	}
	dryRunHost := func(description string) error {
		h := bareHost(namespace, "robot-main", "2345678")
		h.CreationTimestamp = metav1.Time{}
		h.Spec.Description = description
		return c.Create(ctx, h, client.DryRunAll)
	}

	t.Run("descriptions", func(t *testing.T) {
		for _, tt := range []struct {
			name, description string
			ok                bool
		}{
			{"empty", "", true},
			{"1024 ASCII characters", strings.Repeat("x", 1024), true},
			{"1025 ASCII characters", strings.Repeat("x", 1025), false},
			{"1024 two-byte characters", strings.Repeat("é", 1024), true},
			{"1025 two-byte characters", strings.Repeat("é", 1025), false},
			{"1024 three-byte characters", strings.Repeat("日", 1024), true},
			{"1024 four-byte characters", strings.Repeat("🐕", 1024), true},
			{"1025 four-byte characters", strings.Repeat("🐕", 1025), false},
			// A letter and its combining accent are two characters.
			{"512 accented letters", strings.Repeat("é", 512), true},
			{"513 accented letters", strings.Repeat("é", 513), false},
		} {
			var p problems
			checkDescription(&p, tt.description)
			if got := len(p) == 0; got != tt.ok {
				t.Errorf("%s: the API takes it: %v, want %v (%v)", tt.name, got, tt.ok, p)
			}
			if err := dryRunAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Description = tt.description }); (err == nil) != tt.ok {
				t.Errorf("%s: Kubernetes takes it on an account: %v, want %v (%v)", tt.name, err == nil, tt.ok, err)
			}
			if err := dryRunHost(tt.description); (err == nil) != tt.ok {
				t.Errorf("%s: Kubernetes takes it on a host: %v, want %v (%v)", tt.name, err == nil, tt.ok, err)
			}
		}
	})

	t.Run("hostLabels", func(t *testing.T) {
		for _, tt := range []struct {
			name     string
			labels   map[string]string
			api, crd bool
		}{
			{"a label", map[string]string{"env": "prod"}, true, true},
			{"prefixed, and an empty value", map[string]string{"example.com/env": "prod", "notmeshi.zhurko.de/x": "y", "team": ""}, true, true},
			{"names with capitals", map[string]string{"a.b-c.d/Some_Name.1": "Value_1.x-y"}, true, true},
			{"a domain that only starts like meshi's", map[string]string{"meshi.zhurko.de.example.com/x": "y", "xmeshi.zhurko.de/a": "b"}, true, true},
			{"63-character name and value", map[string]string{strings.Repeat("n", 63): strings.Repeat("v", 63)}, true, true},
			{"253-character prefix", map[string]string{subdomain(253) + "/env": "x"}, true, true},
			{"64 entries", manyLabels(64), true, true},
			{"65 entries", manyLabels(65), false, false},
			{"meshi's key", map[string]string{v1alpha1.LabelAccount: "hijack"}, false, false},
			{"meshi's domain", map[string]string{v1alpha1.Domain: "x"}, false, false},
			{"a subdomain of meshi's", map[string]string{"x.meshi.zhurko.de/foo": "bar"}, false, false},
			{"a subdomain of meshi's as a name", map[string]string{"x.meshi.zhurko.de": "bar"}, false, false},
			{"a space in the key", map[string]string{"bad key": "v"}, false, false},
			{"an empty prefix", map[string]string{"/env": "v"}, false, false},
			{"a prefix with capitals", map[string]string{"Example.com/env": "v"}, false, false},
			{"two slashes", map[string]string{"a/b/c": "v"}, false, false},
			{"64-character name", map[string]string{strings.Repeat("n", 64): "v"}, false, false},
			{"a name starting with -", map[string]string{"-env": "v"}, false, false},
			{"64-character value", map[string]string{"env": strings.Repeat("v", 64)}, false, false},
			// Kubernetes checks the values' length only (a pattern would go
			// over its cost budget); the API takes label values only.
			{"a value with a space", map[string]string{"env": "has space"}, false, true},
			{"a value that is not ASCII", map[string]string{"env": "prod-ü"}, false, true},
			{"254-character prefix", map[string]string{subdomain(254) + "/env": "x"}, false, true},
		} {
			var p problems
			checkHostLabels(&p, tt.labels)
			apiOK := len(p) == 0
			err := dryRunAccount(func(s *v1alpha1.MeshiAccountSpec) { s.HostLabels = tt.labels })
			if apiOK != tt.api {
				t.Errorf("%s: the API takes them: %v, want %v (%v)", tt.name, apiOK, tt.api, p)
			}
			if (err == nil) != tt.crd {
				t.Errorf("%s: Kubernetes takes them: %v, want %v (%v)", tt.name, err == nil, tt.crd, err)
			}
			if apiOK && err != nil {
				t.Errorf("%s: the API takes what Kubernetes refuses: %v", tt.name, err)
			}
		}
	})

	t.Run("through the API", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "admin"), adminToken)
		srv, err := New(Options{Client: c, TokensDir: dir, DefaultNamespace: namespace, Version: "v0.1.0-test"})
		if err != nil {
			t.Fatal(err)
		}
		e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: dir}

		desc := strings.Repeat("é", 1024)
		rec := e.admin(http.MethodPost, "/api/v1/accounts", map[string]any{
			"name": "cloud-main", "type": "hetzner-cloud", "credentials": map[string]string{"token": "example-token"},
			"description": desc, "hostLabels": manyLabels(64),
		})
		expectStatus(t, rec, http.StatusCreated)
		if a := e.getAccount(namespace, "cloud-main"); a.Spec.Description != desc || len(a.Spec.HostLabels) != 64 {
			t.Errorf("stored description of %d bytes, %d host labels", len(a.Spec.Description), len(a.Spec.HostLabels))
		}
		rec = e.admin(http.MethodPatch, "/api/v1/accounts/"+namespace+"/cloud-main", map[string]any{"hostLabels": manyLabels(65)})
		expectError(t, rec, http.StatusUnprocessableEntity, CodeInvalid, "hostLabels: must have at most 64 entries, not 65")

		h := bareHost(namespace, "cloud-main", "4711")
		h.CreationTimestamp = metav1.Time{}
		if err := c.Create(ctx, h); err != nil {
			t.Fatal(err)
		}
		desc = strings.Repeat("🐕", 1024)
		rec = e.admin(http.MethodPatch, "/api/v1/hosts/"+namespace+"/"+h.Name, map[string]any{"description": desc})
		expectStatus(t, rec, http.StatusOK)
		if got := e.getHost(namespace, h.Name).Spec.Description; got != desc {
			t.Errorf("stored description of %d bytes, want %d", len(got), len(desc))
		}
	})
}
