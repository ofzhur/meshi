// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/manager"
)

func TestVersionLess(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"1.34.1", "1.35.0", true},
		{"1.35.0", "1.34.1", false},
		{"1.9.0", "1.10.0", true},
		{"1.34", "1.34.1", true},
		{"1.34.1", "1.34.1", false},
	} {
		if got := versionLess(tc.a, tc.b); got != tc.want {
			t.Errorf("versionLess(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

func TestEnvtestAssets(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("KUBEBUILDER_ASSETS", "")
	if _, err := envtestAssets(repo); err == nil || !strings.Contains(err.Error(), "make envtest") {
		t.Errorf("no binaries: %v", err)
	}
	for _, v := range []string{"1.9.0", "1.34.1", "1.10.2"} {
		dir := filepath.Join(repo, "bin", "k8s", v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "kube-apiserver"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got, err := envtestAssets(repo)
	if err != nil || got != filepath.Join(repo, "bin", "k8s", "1.34.1") {
		t.Errorf("the newest version: %s, %v", got, err)
	}
	t.Setenv("KUBEBUILDER_ASSETS", filepath.Join(repo, "bin", "k8s", "1.9.0"))
	if got, err := envtestAssets(repo); err != nil || got != filepath.Join(repo, "bin", "k8s", "1.9.0") {
		t.Errorf("KUBEBUILDER_ASSETS: %s, %v", got, err)
	}
	t.Setenv("KUBEBUILDER_ASSETS", repo)
	if _, err := envtestAssets(repo); err == nil || !strings.Contains(err.Error(), "has no kube-apiserver") {
		t.Errorf("KUBEBUILDER_ASSETS without binaries: %v", err)
	}
}

func TestRepoRoot(t *testing.T) {
	// The tests run in hack/devserver of the checkout.
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "crd", "bases")); err != nil {
		t.Errorf("%s is not the checkout: %v", root, err)
	}
	t.Chdir(t.TempDir())
	if _, err := repoRoot(); err == nil || !strings.Contains(err.Error(), "not in a checkout of meshi") {
		t.Errorf("outside the checkout: %v", err)
	}
}

func TestWriteTokens(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	if err := writeTokens(dir, "a-token", ""); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "admin")); err != nil || string(b) != "a-token\n" {
		t.Errorf("admin: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "viewer")); !os.IsNotExist(err) {
		t.Errorf("an empty viewer token must leave the role off: %v", err)
	}
}

func TestPortFree(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := portFree(l.Addr().String()); err == nil || !strings.Contains(err.Error(), "--port") {
		t.Errorf("a port in use: %v", err)
	}
}

func TestRunFlags(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"-h"}, &out, &errOut); code != 0 || !strings.Contains(errOut.String(), "--viewer-token") && !strings.Contains(errOut.String(), "-viewer-token") {
		t.Errorf("-h: %d %s", code, errOut.String())
	}
	errOut.Reset()
	if code := run([]string{"--token="}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "--token is empty") {
		t.Errorf("empty token: %d %s", code, errOut.String())
	}
	if code := run([]string{"extra"}, &out, &errOut); code != 2 {
		t.Errorf("arguments: %d", code)
	}
}

func TestSeed(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	ctx := context.Background()
	if err := seed(ctx, c, "http://127.0.0.1:1", "http://127.0.0.1:2"); err != nil {
		t.Fatal(err)
	}
	var robot v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: robotAccount}, &robot); err != nil {
		t.Fatal(err)
	}
	if robot.Spec.Type != v1alpha1.ProviderHetznerRobot || robot.Spec.SyncInterval.Duration != syncInterval || robot.Spec.CredentialsRef.Name != "robot-demo-credentials" {
		t.Errorf("robot account: %+v", robot.Spec)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: "cloud-demo-credentials"}, &sec); err != nil {
		t.Fatal(err)
	}
	if sec.StringData["token"] != CloudToken || sec.StringData["url"] != "http://127.0.0.1:2" {
		t.Errorf("cloud secret: %v", sec.StringData)
	}
}

func TestCollectOrphans(t *testing.T) {
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	owner := func(uid types.UID) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiAccount", Name: "a", UID: uid}}
	}
	live := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "live", UID: "live-uid"}}
	objs := []client.Object{
		live,
		&v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "kept", UID: "h1", OwnerReferences: owner("live-uid")}},
		&v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "orphan", UID: "h2", OwnerReferences: owner("gone-uid")}},
		&v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "unowned", UID: "h3"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "orphan-credentials", UID: "s1", OwnerReferences: owner("gone-uid")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "other-owner", UID: "s2", OwnerReferences: []metav1.OwnerReference{
			{APIVersion: "v1", Kind: "ConfigMap", Name: "x", UID: "cm"},
		}}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	ctx := context.Background()
	if err := collectOnce(ctx, c, logr.Discard()); err != nil {
		t.Fatal(err)
	}
	exists := func(o client.Object, name string) bool {
		err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, o)
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		return err == nil
	}
	for name, want := range map[string]bool{"kept": true, "orphan": false, "unowned": true} {
		if got := exists(&v1alpha1.MeshiHost{}, name); got != want {
			t.Errorf("host %s exists: %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]bool{"orphan-credentials": false, "other-owner": true} {
		if got := exists(&corev1.Secret{}, name); got != want {
			t.Errorf("secret %s exists: %v, want %v", name, got, want)
		}
	}
}
