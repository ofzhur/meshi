// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/osprofile"
)

const (
	adminToken  = "admin-token-for-tests-0123456789"
	viewerToken = "viewer-token-for-tests-9876543210"
	ns          = "default"
)

// t0 is the tests' "now".
var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func testScheme(t testing.TB) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// testEnv is a server on a fake client.
type testEnv struct {
	t       *testing.T
	srv     *Server
	client  client.WithWatch
	handler http.Handler
	dir     string
	clock   *fakeClock
	// audit holds the events the server recorded (unless the test gave
	// its own Recorder); logs its log lines, at V(1) too (unless the test
	// gave its own Log).
	audit *audit.MemoryRecorder
	logs  *lineLog
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// envConfig adjusts a test environment.
type envConfig struct {
	opts         func(*Options)
	interceptors *interceptor.Funcs
}

// newEnv builds a server in token mode (both tokens set) on a fake client
// holding objs.
func newEnv(t *testing.T, objs ...client.Object) *testEnv {
	return newEnvWith(t, envConfig{}, objs...)
}

func newEnvWith(t *testing.T, cfg envConfig, objs ...client.Object) *testEnv {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "admin"), adminToken+"\n")
	writeFile(t, filepath.Join(dir, "viewer"), viewerToken)

	uid := 0
	funcs := interceptor.Funcs{
		// The API server sets these; the fake client does not.
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			uid++
			obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uid)))
			obj.SetCreationTimestamp(metav1.NewTime(t0))
			// The fake client does not look for the name in a dry run.
			if o := new(client.CreateOptions).ApplyOptions(opts); len(o.DryRun) > 0 {
				there := obj.DeepCopyObject().(client.Object)
				if err := c.Get(ctx, client.ObjectKeyFromObject(obj), there); err == nil {
					return apierrors.NewAlreadyExists(schema.GroupResource{}, obj.GetName())
				} else if !apierrors.IsNotFound(err) {
					return err
				}
			}
			return c.Create(ctx, obj, opts...)
		},
	}
	if cfg.interceptors != nil {
		if cfg.interceptors.Create != nil {
			inner := funcs.Create
			outer := cfg.interceptors.Create
			funcs.Create = func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				return outer(ctx, interceptor.NewClient(c, interceptor.Funcs{Create: inner}), obj, opts...)
			}
		}
		funcs.Patch = cfg.interceptors.Patch
		funcs.Update = cfg.interceptors.Update
		funcs.Delete = cfg.interceptors.Delete
		funcs.Get = cfg.interceptors.Get
		funcs.List = cfg.interceptors.List
	}
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithStatusSubresource(&v1alpha1.MeshiHost{}, &v1alpha1.MeshiAccount{}, &v1alpha1.MeshiOSProfile{}).
		WithObjects(objs...).
		WithInterceptorFuncs(funcs).
		Build()
	rec, logs := &audit.MemoryRecorder{}, &lineLog{}
	opts := Options{
		Client:    c,
		TokensDir: dir,
		Version:   "v0.1.0-test",
		Recorder:  rec,
		Log:       logs.logger(),
		// nothing answers there: no test reads ump's storage
		Profiles: osprofile.New(osprofile.Options{URL: "http://127.0.0.1:9"}),
	}
	if cfg.opts != nil {
		cfg.opts(&opts)
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// What New made (the token store, the throttle) reads srv.now.
	clock := &fakeClock{now: t0}
	srv.now = clock.Now
	return &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: dir, clock: clock, audit: rec, logs: logs}
}

func writeFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// do sends a request with a token ("" for none) and a body (a string is
// sent as it is, anything else as JSON). Without a token it sends the
// CSRF header, as the UI does; with one it does not, as scripts do.
func (e *testEnv) do(method, path, token string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		r = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.Header.Set(CSRFHeader, "1")
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func newRequest(t testing.TB, method, path, body string) *http.Request {
	t.Helper()
	return httptest.NewRequest(method, path, strings.NewReader(body))
}

// serve runs a prepared request through the server.
func serve(e *testEnv, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, r)
	return rec
}

func jsonReader(t testing.TB, v any) io.Reader {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(data)
}

func (e *testEnv) admin(method, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(method, path, adminToken, body)
}

// decode reads a JSON answer.
func decode[T any](t testing.TB, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %q: %v", rec.Body.String(), err)
	}
	return v
}

// expectStatus fails unless the answer has the status.
func expectStatus(t testing.TB, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status %d, want %d; body: %s", rec.Code, want, rec.Body.String())
	}
}

// expectError fails unless the answer is the error with the status and
// code, and its message holds every part.
func expectError(t testing.TB, rec *httptest.ResponseRecorder, status int, code string, parts ...string) {
	t.Helper()
	expectStatus(t, rec, status)
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q, want application/json", ct)
	}
	body := decode[errorBody](t, rec)
	if body.Error.Code != code {
		t.Errorf("code %q, want %q (message %q)", body.Error.Code, code, body.Error.Message)
	}
	for _, p := range parts {
		if !strings.Contains(body.Error.Message, p) {
			t.Errorf("message %q does not hold %q", body.Error.Message, p)
		}
	}
}

func (e *testEnv) getAccount(namespace, name string) *v1alpha1.MeshiAccount {
	e.t.Helper()
	var a v1alpha1.MeshiAccount
	if err := e.client.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &a); err != nil {
		e.t.Fatalf("getting account %s/%s: %v", namespace, name, err)
	}
	return &a
}

func (e *testEnv) getHost(namespace, name string) *v1alpha1.MeshiHost {
	e.t.Helper()
	var h v1alpha1.MeshiHost
	if err := e.client.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &h); err != nil {
		e.t.Fatalf("getting host %s/%s: %v", namespace, name, err)
	}
	return &h
}

func (e *testEnv) getSecret(namespace, name string) (*corev1.Secret, bool) {
	e.t.Helper()
	var s corev1.Secret
	err := e.client.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &s)
	if err != nil {
		return nil, false
	}
	return &s, true
}

func mtime(t time.Time) *metav1.Time {
	m := metav1.NewTime(t)
	return &m
}

func condition(typ string, status metav1.ConditionStatus, reason, msg string) metav1.Condition {
	return metav1.Condition{Type: typ, Status: status, Reason: reason, Message: msg, LastTransitionTime: metav1.NewTime(t0.Add(-time.Hour))}
}

var allCapabilities = []string{"inventory", "describe", "rename", "rdns", "power", "rescue"}

// robotAccount is a synced Hetzner Robot account default/robot-main.
func robotAccount(mods ...func(*v1alpha1.MeshiAccount)) *v1alpha1.MeshiAccount {
	a := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main", UID: "uid-robot-main", CreationTimestamp: metav1.NewTime(t0.Add(-240 * time.Hour))},
		Spec: v1alpha1.MeshiAccountSpec{
			Type:           v1alpha1.ProviderHetznerRobot,
			CredentialsRef: v1alpha1.SecretReference{Name: "robot-main-credentials"},
		},
		Status: v1alpha1.MeshiAccountStatus{
			Conditions: []metav1.Condition{
				condition(v1alpha1.ConditionReady, metav1.ConditionTrue, "ProviderBuilt", ""),
				condition(v1alpha1.ConditionSynced, metav1.ConditionTrue, "Listed", ""),
			},
			LastSyncTime:    mtime(t0),
			LastSyncAttempt: mtime(t0),
			Hosts:           2,
			Capabilities:    allCapabilities,
		},
	}
	for _, m := range mods {
		m(a)
	}
	return a
}

// cloudAccount is a Hetzner Cloud account.
func cloudAccount(namespace, name string, mods ...func(*v1alpha1.MeshiAccount)) *v1alpha1.MeshiAccount {
	a := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID("uid-" + name), CreationTimestamp: metav1.NewTime(t0.Add(-48 * time.Hour))},
		Spec: v1alpha1.MeshiAccountSpec{
			Type:           v1alpha1.ProviderHetznerCloud,
			CredentialsRef: v1alpha1.SecretReference{Name: name + "-credentials"},
		},
	}
	for _, m := range mods {
		m(a)
	}
	return a
}

// managedSecret is a Secret the API made for an account.
func managedSecret(namespace, name string, owner *v1alpha1.MeshiAccount, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: managedLabels(owner.Name)},
		Data:       bytesMap(data),
	}
	s.OwnerReferences = []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiAccount", Name: owner.Name, UID: owner.UID}}
	return s
}

// bareHost is a host just made by the sync worker: nothing known yet.
func bareHost(namespace, account, serverID string) *v1alpha1.MeshiHost {
	return &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: v1alpha1.HostName(account, serverID),
			CreationTimestamp: metav1.NewTime(t0.Add(-24 * time.Hour)),
		},
		Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: account}, ServerID: serverID},
	}
}

// runsTalos has meshi have installed Talos on the host's server.
func runsTalos(h *v1alpha1.MeshiHost) {
	h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "i1", State: v1alpha1.InstallSucceeded, System: "Talos (v1.13.0)"}}
}

// robotHost is a described, listed Robot server of robot-main.
func robotHost(serverID string, mods ...func(*v1alpha1.MeshiHost)) *v1alpha1.MeshiHost {
	h := bareHost(ns, "robot-main", serverID)
	h.Labels = map[string]string{
		v1alpha1.LabelAccount:  "robot-main",
		v1alpha1.LabelProvider: "hetzner-robot",
		v1alpha1.LabelServerID: serverID,
		"role":                 "worker",
	}
	mem := resource.MustParse("64Gi")
	h.Status = v1alpha1.MeshiHostStatus{
		Phase: v1alpha1.HostAvailable,
		Provider: v1alpha1.ProviderInfo{
			Type: v1alpha1.ProviderHetznerRobot, ServerName: "worker-" + serverID, Kind: "bare-metal",
			Product: "AX41-NVMe", Location: "fsn1-dc14", Status: "running", Arch: "amd64",
		},
		Addresses: v1alpha1.HostAddresses{IPv4: "192.0.2.17", IPv6: "2001:db8:10:7::/64"},
		Power:     v1alpha1.PowerOn,
		Price:     &v1alpha1.Price{Amount: "39.00", Currency: "EUR", Period: "month"},
		Hardware: &v1alpha1.HostHardware{
			Source: v1alpha1.HardwareSourceCatalog, Arch: "amd64",
			CPU:    v1alpha1.HostCPU{Model: "AMD Ryzen 5 3600", Cores: 6, Threads: 12},
			Memory: &mem,
			Disks: []v1alpha1.HostDisk{
				{Size: resource.MustParse("512Gi"), Type: "nvme"},
				{Size: resource.MustParse("512Gi"), Type: "nvme"},
			},
			Description: []string{"AMD Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"},
			CollectedAt: mtime(t0),
		},
		Details: []v1alpha1.DetailSection{
			{Name: "Contract", Fields: []v1alpha1.DetailField{{Key: "paid_until", Label: "Paid until", Value: "2027-01-01"}}},
			{Name: "Empty"},
		},
		FirstSeen:      mtime(t0.Add(-24 * time.Hour)),
		LastSeen:       mtime(t0),
		DetailsUpdated: mtime(t0),
		Conditions: []metav1.Condition{
			condition(v1alpha1.ConditionListed, metav1.ConditionTrue, "Listed", ""),
		},
	}
	for _, m := range mods {
		m(h)
	}
	return h
}

// cloudHost is a listed Cloud server of account.
func cloudHost(namespace, account, serverID string, mods ...func(*v1alpha1.MeshiHost)) *v1alpha1.MeshiHost {
	h := bareHost(namespace, account, serverID)
	h.Labels = map[string]string{v1alpha1.LabelAccount: account, v1alpha1.LabelProvider: "hetzner-cloud", "env": "dev"}
	mem := resource.MustParse("8Gi")
	h.Status = v1alpha1.MeshiHostStatus{
		Provider: v1alpha1.ProviderInfo{
			Type: v1alpha1.ProviderHetznerCloud, ServerName: "edge-" + serverID, Kind: "cloud",
			Product: "cax21", Location: "nbg1", Status: "off", Arch: "arm64",
		},
		Addresses: v1alpha1.HostAddresses{IPv4: "198.51.100.23", IPv6: "2001:db8:20::/64"},
		Power:     v1alpha1.PowerOff,
		Price:     &v1alpha1.Price{Amount: "0.0120", Currency: "EUR", Period: "hour"},
		Hardware: &v1alpha1.HostHardware{
			Source: v1alpha1.HardwareSourceAPI, Arch: "arm64",
			CPU:    v1alpha1.HostCPU{Cores: 4, Type: "shared"},
			Memory: &mem,
			Disks:  []v1alpha1.HostDisk{{Size: resource.MustParse("80Gi")}},
		},
		DetailsUpdated: mtime(t0),
		Conditions:     []metav1.Condition{condition(v1alpha1.ConditionListed, metav1.ConditionTrue, "Listed", "")},
	}
	for _, m := range mods {
		m(h)
	}
	return h
}
