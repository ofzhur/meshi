// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// noStorage is a URL where no storage answers, for --ump-storage: no test
// reads ump's own.
const noStorage = "http://127.0.0.1:9"

// startEnv starts a kube-apiserver and etcd with meshi's CRDs, or skips
// the test without them (KUBEBUILDER_ASSETS) or with -short.
func startEnv(t *testing.T) (*rest.Config, client.Client) {
	t.Helper()
	return startEnvCRDs(t, filepath.Join("..", "..", "config", "crd", "bases"))
}

// startEnvCRDs is startEnv with the CRDs of these directories and files.
func startEnvCRDs(t *testing.T, crds ...string) (*rest.Config, client.Client) {
	t.Helper()
	if testing.Short() {
		t.Skip("envtest does not run with -short")
	}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set: this test needs kube-apiserver and etcd (make test sets it to bin/k8s/<version>)")
	}
	scheme, err := NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     crds,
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
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return cfg, c
}

// freeAddr returns an address of 127.0.0.1 nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func waitFor(t *testing.T, what string, timeout time.Duration, check func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// get answers a GET with its status and body.
func get(url, token string) (int, string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

// send writes to the API of a meshi without authentication: body as JSON,
// nil for none.
func send(method, url string, body any) (int, string, error) {
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, "", err
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apiserver.CSRFHeader, "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func createNamespace(t *testing.T, c client.Client, name string) {
	t.Helper()
	if err := c.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
		t.Fatalf("creating namespace %s: %v", name, err)
	}
}

// createCloudAccount creates a hetzner-cloud account and its Secret; url
// empty leaves the Secret without one.
func createCloudAccount(t *testing.T, c client.Client, ns, name, token, url string) {
	t.Helper()
	data := map[string]string{"token": token}
	if url != "" {
		data["url"] = url
	}
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-credentials"}, StringData: data}); err != nil {
		t.Fatal(err)
	}
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerCloud, CredentialsRef: v1alpha1.SecretReference{Name: name + "-credentials"},
		},
	}
	if err := c.Create(ctx, acct); err != nil {
		t.Fatal(err)
	}
}

// TestRun runs meshi against envtest and a fake Hetzner Cloud API, as
// cmd/meshi does: the controllers sync an account in a watched namespace
// and leave one in another alone, the API answers with the token, the
// probes and metrics answer, the leader holds its Lease, and Run returns
// when its context ends.
func TestRun(t *testing.T) {
	cfg, c := startEnv(t)
	createNamespace(t, c, "team-a")
	createNamespace(t, c, "team-b")
	createNamespace(t, c, "meshi-system")

	cloud := fakehetzner.NewDefaultCloud("run-token")
	fake := httptest.NewServer(cloud)
	defer fake.Close()
	createCloudAccount(t, c, "team-a", "watched", "run-token", fake.URL)
	createCloudAccount(t, c, "team-b", "unwatched", "run-token", fake.URL)

	tokens := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokens, "admin"), []byte("manager-test-admin-token-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html><title>meshi test</title>"), 0o600); err != nil {
		t.Fatal(err)
	}
	apiAddr, healthAddr, metricsAddr := freeAddr(t), freeAddr(t), freeAddr(t)
	opts := DefaultOptions()
	opts.APIBindAddress = apiAddr
	opts.HealthProbeBindAddress = healthAddr
	opts.MetricsBindAddress = metricsAddr
	opts.LeaderElect = true
	opts.LeaderElectionNamespace = "meshi-system"
	opts.WatchNamespaces = []string{"team-a"}
	opts.TokensDir = tokens
	opts.UmpStorage = noStorage
	opts.UIDir = uiDir
	opts.AuditLog = io.Discard
	opts.skipNameValidation = true

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, opts) }()

	api := "http://" + apiAddr
	waitFor(t, "readiness", time.Minute, func() error {
		code, body, err := get("http://"+healthAddr+"/readyz", "")
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("/readyz %d: %s", code, body)
		}
		return nil
	})
	if code, _, err := get("http://"+healthAddr+"/healthz", ""); err != nil || code != http.StatusOK {
		t.Errorf("/healthz: %d, %v", code, err)
	}

	// The API, with and without the token.
	code, body, err := get(api+"/api/v1/info", "manager-test-admin-token-0123456789")
	if err != nil || code != http.StatusOK {
		t.Fatalf("info: %d %s %v", code, body, err)
	}
	var info struct {
		Role, DefaultNamespace string
		MultiNamespace         bool
	}
	// One watched namespace: the account of team-b does not count.
	if err := json.Unmarshal([]byte(body), &info); err != nil || info.Role != "admin" || info.DefaultNamespace != "team-a" || info.MultiNamespace {
		t.Errorf("info: %s (%v)", body, err)
	}
	if code, _, _ := get(api+"/api/v1/info", ""); code != http.StatusUnauthorized {
		t.Errorf("info without a token: %d, want 401", code)
	}
	if code, body, _ := get(api+"/", ""); code != http.StatusOK || !strings.Contains(body, "meshi test") {
		t.Errorf("the UI from --ui-dir: %d %q", code, body)
	}

	// The account in the watched namespace syncs; its hosts are served.
	waitFor(t, "the watched account's hosts in the API", time.Minute, func() error {
		code, body, err := get(api+"/api/v1/hosts?namespace=team-a", "manager-test-admin-token-0123456789")
		if err != nil {
			return err
		}
		var list struct{ Total int }
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			return fmt.Errorf("%d %s: %w", code, body, err)
		}
		if list.Total != 8 {
			return fmt.Errorf("%d hosts, want 8", list.Total)
		}
		return nil
	})
	// The API finds nothing in the unwatched namespace (no cache error)
	// and creates no account there.
	code, body, err = get(api+"/api/v1/hosts?namespace=team-b", "manager-test-admin-token-0123456789")
	if err != nil || code != http.StatusOK || !strings.Contains(body, `"total":0`) {
		t.Errorf("hosts of an unwatched namespace: %d %s %v", code, body, err)
	}
	req, _ := http.NewRequest(http.MethodPost, api+"/api/v1/accounts", strings.NewReader(`{"namespace":"team-b","name":"x","type":"hetzner-cloud","credentials":{"token":"t"}}`))
	req.Header.Set("Authorization", "Bearer manager-test-admin-token-0123456789")
	req.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("an account in an unwatched namespace: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	// The one in the other namespace is left alone.
	var other v1alpha1.MeshiAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: "team-b", Name: "unwatched"}, &other); err != nil {
		t.Fatal(err)
	}
	if len(other.Status.Conditions) != 0 {
		t.Errorf("the account of an unwatched namespace was reconciled: %+v", other.Status.Conditions)
	}

	// Metrics, and the leader's Lease.
	if code, body, err := get("http://"+metricsAddr+"/metrics", ""); err != nil || code != http.StatusOK || !strings.Contains(body, "controller_runtime_reconcile_total") {
		t.Errorf("metrics: %d, %v", code, err)
	}
	var lease coordinationv1.Lease
	if err := c.Get(ctx, types.NamespacedName{Namespace: "meshi-system", Name: LeaderElectionID}, &lease); err != nil {
		t.Errorf("the leader's lease: %v", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run returned %v after its context ended", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return within 30s of its context ending")
	}
}

// TestRunDevelopmentProviderURLs: accounts whose Secret names no url use
// the development URL of their type (hack/devserver). Info's
// multiNamespace follows the namespaces of the accounts in the cache.
func TestRunDevelopmentProviderURLs(t *testing.T) {
	cfg, c := startEnv(t)
	cloud := fakehetzner.NewDefaultCloud("dev-token")
	fake := httptest.NewServer(cloud)
	defer fake.Close()
	createCloudAccount(t, c, "default", "dev", "dev-token", "")

	opts := DefaultOptions()
	opts.APIBindAddress = freeAddr(t)
	opts.HealthProbeBindAddress = "0"
	opts.MetricsBindAddress = "0"
	opts.AuthMode = "none"
	opts.UmpStorage = noStorage
	opts.DevelopmentProviderURLs = map[v1alpha1.ProviderType]string{v1alpha1.ProviderHetznerCloud: fake.URL}
	opts.AuditLog = io.Discard
	opts.skipNameValidation = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, opts) }()

	waitFor(t, "the account's hosts", time.Minute, func() error {
		var list v1alpha1.MeshiHostList
		if err := c.List(ctx, &list, client.InNamespace("default")); err != nil {
			return err
		}
		if len(list.Items) != 8 {
			return fmt.Errorf("%d hosts, want 8", len(list.Items))
		}
		return nil
	})

	// One namespace in use, then two: multiNamespace turns on.
	multi := func() (bool, error) {
		code, body, err := get("http://"+opts.APIBindAddress+"/api/v1/info", "")
		if err != nil {
			return false, err
		}
		var info struct{ MultiNamespace *bool }
		if err := json.Unmarshal([]byte(body), &info); err != nil || code != http.StatusOK || info.MultiNamespace == nil {
			return false, fmt.Errorf("info: %d %s (%v)", code, body, err)
		}
		return *info.MultiNamespace, nil
	}
	if on, err := multi(); err != nil || on {
		t.Errorf("one namespace in use: multiNamespace %v (%v), want false", on, err)
	}
	createNamespace(t, c, "team-a")
	createCloudAccount(t, c, "team-a", "second", "dev-token", "")
	waitFor(t, "multiNamespace with an account in team-a", 30*time.Second, func() error {
		on, err := multi()
		if err == nil && !on {
			err = errors.New("multiNamespace is false")
		}
		return err
	})
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run: %v", err)
	}
}

// TestRunOSProfiles: --ump-storage is the storage of the published
// profiles the API lists and of the named entries the controller checks
// profiles with.
func TestRunOSProfiles(t *testing.T) {
	cfg, c := startEnv(t)
	storage := osprofiletest.New()
	fake := httptest.NewServer(storage)
	defer fake.Close()

	opts := DefaultOptions()
	opts.APIBindAddress = freeAddr(t)
	opts.HealthProbeBindAddress = "0"
	opts.MetricsBindAddress = "0"
	opts.AuthMode = "none"
	opts.UmpStorage = fake.URL + "/"
	opts.AuditLog = io.Discard
	opts.skipNameValidation = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, opts) }()

	var catalogue struct {
		Storage  string
		Profiles []struct{ Name string }
	}
	waitFor(t, "the API", time.Minute, func() error {
		if n := storage.Total(); n != 0 {
			return fmt.Errorf("meshi read the storage %d times at start", n)
		}
		_, _, err := get("http://"+opts.APIBindAddress+"/api/v1/info", "")
		return err
	})
	code, body, err := get("http://"+opts.APIBindAddress+"/api/v1/osprofile-catalogue", "")
	if err != nil || code != http.StatusOK {
		t.Fatalf("the catalogue: %d %s (%v)", code, body, err)
	}
	if err := json.Unmarshal([]byte(body), &catalogue); err != nil || catalogue.Storage != fake.URL || len(catalogue.Profiles) != 3 {
		t.Errorf("the catalogue: %s (%v)", body, err)
	}

	p := &v1alpha1.MeshiOSProfile{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec:       v1alpha1.MeshiOSProfileSpec{YAML: "os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n"},
	}
	if err := c.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the profile's check", time.Minute, func() error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
			return err
		}
		if !meta.IsStatusConditionTrue(p.Status.Conditions, v1alpha1.ConditionValid) {
			return fmt.Errorf("status %+v", p.Status)
		}
		return nil
	})

	// Changes one right after the other, the second one undoing the first:
	// each is stored, though meshi's cache may not have the one before.
	at := "http://" + opts.APIBindAddress + "/api/v1/osprofiles"
	first := p.Spec.YAML
	second := strings.Replace(first, "lvm-linear", "lvm-raid1", 1)
	for i := range 10 {
		for _, yaml := range []string{second, first} {
			if code, body, err := send(http.MethodPatch, at+"/default/web", map[string]string{"yaml": yaml}); err != nil || code != http.StatusOK {
				t.Fatalf("change %d: %d %s (%v)", i+1, code, body, err)
			}
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
			t.Fatal(err)
		}
		if p.Spec.YAML != first {
			t.Fatalf("change %d is answered 200, and stored is %q", i+1, p.Spec.YAML)
		}
		// and a profile lives as long as its requests say
		for _, r := range []struct {
			method, url string
			body        any
			want        int
		}{
			{http.MethodPost, at, map[string]string{"name": "short", "yaml": first}, http.StatusCreated},
			{http.MethodPatch, at + "/default/short", map[string]string{"yaml": second}, http.StatusOK},
			{http.MethodDelete, at + "/default/short", nil, http.StatusNoContent},
		} {
			if code, body, err := send(r.method, r.url, r.body); err != nil || code != r.want {
				t.Fatalf("round %d: %s %s: %d %s (%v), want %d", i+1, r.method, r.url, code, body, err, r.want)
			}
		}
	}

	if n := storage.Requests(osprofiletest.Index); n != 1 {
		t.Errorf("the API and the controller read the index %d times, want once", n)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run: %v", err)
	}
}

// TestRunRefusesBadOptions: Run checks its options before it starts.
func TestRunRefusesBadOptions(t *testing.T) {
	opts := DefaultOptions()
	opts.AuthMode = "basic"
	err := Run(context.Background(), &rest.Config{Host: "http://127.0.0.1:1"}, opts)
	if err == nil || !strings.Contains(err.Error(), "--auth-mode") {
		t.Errorf("got %v", err)
	}
	opts = DefaultOptions()
	opts.LeaderElect = true
	old := namespaceFile
	namespaceFile = filepath.Join(t.TempDir(), "missing")
	defer func() { namespaceFile = old }()
	err = Run(context.Background(), &rest.Config{Host: "http://127.0.0.1:1"}, opts)
	if err == nil || !strings.Contains(err.Error(), "--leader-election-namespace") {
		t.Errorf("leader election outside a pod: %v", err)
	}
}
