// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package machineconfig_test

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostsecret"
	"github.com/ofzhur/meshi/internal/machineconfig"
	"github.com/ofzhur/meshi/internal/testenv"
)

// The tests here write the Secret to a real kube-apiserver, or to meshi's
// database (internal/testenv).

var store client.Client

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if testenv.SkipReason() != "" {
		return m.Run()
	}
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	env := &testenv.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "..", "config", "crd", "bases")}, Scheme: scheme}
	cfg, err := env.Start()
	if err == nil {
		defer func() { _ = env.Stop() }()
		store, err = client.New(cfg, client.Options{Scheme: scheme})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting the suite:", err)
		return 1
	}
	return m.Run()
}

// newNamespace makes a namespace for one test.
func newNamespace(t *testing.T) string {
	t.Helper()
	testenv.Need(t)
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "machineconfig-"}}
	if err := testenv.CreateNamespace(t.Context(), store, ns); err != nil {
		t.Fatal(err)
	}
	return ns.Name
}

// newHost makes the host robot-main-2345678 in ns.
func newHost(t *testing.T, ns string) *v1alpha1.MeshiHost {
	t.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-2345678"}, Spec: v1alpha1.MeshiHostSpec{
		AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345678",
	}}
	if err := store.Create(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	return h
}

// ask puts the request for an install with this ID into the host's
// annotation; "" takes it away.
func ask(t *testing.T, h *v1alpha1.MeshiHost, id string) {
	t.Helper()
	orig := h.DeepCopy()
	h.Annotations = nil
	if id != "" {
		req := v1alpha1.OperationRequest{ID: id, Action: v1alpha1.ActionInstall, RequestedBy: "user:alice", RequestedAt: time.Now().UTC().Truncate(time.Second),
			Params: map[string]string{v1alpha1.ParamProfile: "talos-1.15", v1alpha1.ParamHostname: "web-01"}}
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	}
	if err := store.Patch(t.Context(), h, client.MergeFrom(orig)); err != nil {
		t.Fatal(err)
	}
}

// secretOf is the Secret with the host's machine configuration; nil without one.
func secretOf(t *testing.T, h *v1alpha1.MeshiHost) *corev1.Secret {
	t.Helper()
	sec, err := hostsecret.Read(t.Context(), store, h, v1alpha1.HostInstallSecretName(h.Name))
	if err != nil {
		t.Fatal(err)
	}
	return sec
}

// has says for which operation the host has a file; "none" without one.
func has(t *testing.T, h *v1alpha1.MeshiHost) string {
	t.Helper()
	if sec := secretOf(t, h); sec != nil {
		return string(sec.Data[v1alpha1.InstallSecretOperation])
	}
	return "none"
}

func file(t *testing.T) []byte {
	t.Helper()
	cluster, err := installtest.NewTalos("controlplane")
	if err != nil {
		t.Fatal(err)
	}
	config, err := cluster.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// TestStoreInstall: the file is there from the request to the end of its
// install, byte for byte, and for no other one; nobody changes it meanwhile.
func TestStoreInstall(t *testing.T) {
	h := newHost(t, newNamespace(t))
	config := append([]byte("# a comment, and a line that ends as on Windows\r\n"), file(t)...)
	load := func(id string) string {
		t.Helper()
		got, err := machineconfig.Load(t.Context(), store, h, id)
		if err != nil && !errors.Is(err, machineconfig.ErrGone) {
			t.Fatal(err)
		}
		return string(got)
	}

	if err := machineconfig.Put(t.Context(), store, store, h, "first", config); !errors.Is(err, machineconfig.ErrWithdrawn) || has(t, h) != "none" {
		t.Errorf("without a request: %v, and there is %s", err, has(t, h))
	}
	ask(t, h, "first")
	for range 2 { // (the second finds it there)
		if err := machineconfig.Put(t.Context(), store, store, h, "first", config); err != nil {
			t.Fatal(err)
		}
	}
	if load("first") != string(config) || load("second") != "" {
		t.Errorf("there is %s: for its own install %v, for another one %v", has(t, h), load("first") == string(config), load("second") != "")
	}
	sec := secretOf(t, h)
	sec.Data[v1alpha1.InstallSecretConfig] = []byte("another file")
	if err := store.Update(t.Context(), sec); err == nil {
		t.Error("somebody has changed the file of an install that waits")
	}

	// It begins: its request is in the annotation until the end.
	h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "first", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: v1alpha1.StepCheck, RequestedBy: "user:alice"}
	if err := store.Status().Update(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	ask(t, h, "")
	if err := machineconfig.Tidy(t.Context(), store, store, h); err != nil || has(t, h) != "first" {
		t.Errorf("while it runs: %v, and there is %s", err, has(t, h))
	}
	h.Status.LastOperation.State = v1alpha1.OperationSucceeded
	if err := store.Status().Update(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := machineconfig.Tidy(t.Context(), store, store, h); err != nil || has(t, h) != "none" {
			t.Errorf("after its end: %v, and there is %s", err, has(t, h))
		}
	}

	// A second install; the Put of an earlier one comes after its own.
	ask(t, h, "second")
	if err := machineconfig.Put(t.Context(), store, store, h, "second", config); err != nil {
		t.Fatal(err)
	}
	before := secretOf(t, h).ResourceVersion
	if err := machineconfig.Put(t.Context(), store, store, h, "first", []byte("late")); !errors.Is(err, machineconfig.ErrWithdrawn) {
		t.Errorf("one that comes late: %v", err)
	}
	if sec := secretOf(t, h); sec == nil || sec.ResourceVersion != before || load("second") != string(config) {
		t.Error("one that came late has touched the file of the next install")
	}
	ask(t, h, "third")
	if err := machineconfig.Put(t.Context(), store, store, h, "third", config); err != nil || has(t, h) != "third" {
		t.Errorf("over that of an install that was withdrawn: %v, and there is %s", err, has(t, h))
	}
}

// TestStoreAtOnce: whoever stores a file at the same time, the one stays whose
// request the host has.
func TestStoreAtOnce(t *testing.T) {
	h := newHost(t, newNamespace(t))
	config := file(t)
	ask(t, h, "op-2")
	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Go(func() {
			errs[i] = machineconfig.Put(t.Context(), store, store, h, fmt.Sprintf("op-%d", i%3), config)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if mine := i%3 == 2; mine && err != nil || !mine && !errors.Is(err, machineconfig.ErrWithdrawn) {
			t.Errorf("op-%d: %v", i%3, err)
		}
	}
	if got := has(t, h); got != "op-2" {
		t.Errorf("there is %s", got)
	}
}

// TestStoreLeftover: the file of an earlier host of the name never gets into an
// install of this one, and goes; one that somebody made by hand stays, and is
// used for the operation that it names.
func TestStoreLeftover(t *testing.T) {
	ns := newNamespace(t)
	config := file(t)
	secret := func(id string, change func(*corev1.Secret)) *corev1.Secret {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-2345678-install"},
			Data: map[string][]byte{v1alpha1.InstallSecretConfig: config, v1alpha1.InstallSecretOperation: []byte(id)}}
		change(sec)
		return sec
	}
	h := newHost(t, ns)
	ask(t, h, "op-1")
	const earlier = "of an earlier host"
	for _, tt := range []struct {
		name   string
		change func(*corev1.Secret)
	}{
		{"without an owner", func(s *corev1.Secret) { s.Labels = hostsecret.Labels(h) }},
		{earlier, func(s *corev1.Secret) {
			s.Labels = hostsecret.Labels(h)
			s.OwnerReferences = []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: h.Name, UID: "4cc1e5a0-0000-4000-8000-000000000001"}}
		}},
	} {
		put := func() {
			t.Helper()
			if err := store.Create(t.Context(), secret("op-1", tt.change)); err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
		}
		if tt.name == earlier && testenv.OnDatabase() {
			// (a database takes no object of an owner that is gone)
			if err := store.Create(t.Context(), secret("op-1", tt.change)); !apierrors.IsNotFound(err) {
				t.Errorf("%s: %v", tt.name, err)
			}
			continue
		}
		put()
		if _, err := machineconfig.Load(t.Context(), store, h, "op-1"); !errors.Is(err, machineconfig.ErrGone) {
			t.Errorf("%s: loaded (%v)", tt.name, err)
		}
		if err := machineconfig.Tidy(t.Context(), store, store, h); err != nil || has(t, h) != "none" {
			t.Errorf("%s: Tidy left %s (%v)", tt.name, has(t, h), err)
		}
		put()
		if err := errors.Join(machineconfig.Check(t.Context(), store, h), machineconfig.Put(t.Context(), store, store, h, "op-1", config)); err != nil || !hostsecret.Managed(secretOf(t, h), h, "robot-main-2345678-install") {
			t.Errorf("%s: %v", tt.name, err)
		}
		if err := store.Delete(t.Context(), secretOf(t, h)); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.Create(t.Context(), secret("op-1", func(*corev1.Secret) {})); err != nil {
		t.Fatal(err)
	}
	if got, err := machineconfig.Load(t.Context(), store, h, "op-1"); err != nil || string(got) != string(config) {
		t.Errorf("made by hand: %d bytes, %v", len(got), err)
	}
	for what, err := range map[string]error{"Check": machineconfig.Check(t.Context(), store, h), "Put": machineconfig.Put(t.Context(), store, store, h, "op-1", config)} {
		if !errors.Is(err, hostsecret.ErrNotManaged) {
			t.Errorf("made by hand, %s: %v", what, err)
		}
	}
	ask(t, h, "")
	if err := machineconfig.Tidy(t.Context(), store, store, h); err != nil || has(t, h) != "op-1" {
		t.Errorf("made by hand: Tidy left %s (%v)", has(t, h), err)
	}
}

// TestStoreHostGone: the file goes with its host. The kube-apiserver of the
// tests has no garbage collector: there it is a leftover for the next host of
// the name.
func TestStoreHostGone(t *testing.T) {
	ns := newNamespace(t)
	h := newHost(t, ns)
	ask(t, h, "op-1")
	if err := machineconfig.Put(t.Context(), store, store, h, "op-1", file(t)); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if err := machineconfig.Put(t.Context(), store, store, h, "op-1", file(t)); !errors.Is(err, machineconfig.ErrWithdrawn) {
		t.Errorf("without the host: %v", err)
	}
	if err := machineconfig.Tidy(t.Context(), store, store, h); err != nil {
		t.Errorf("without the host: %v", err)
	}
	h = newHost(t, ns)
	if got := has(t, h); testenv.OnDatabase() != (got == "none") {
		t.Errorf("after the host was deleted there is %s", got)
	}
	if err := machineconfig.Tidy(t.Context(), store, store, h); err != nil || has(t, h) != "none" {
		t.Errorf("Tidy left %s (%v)", has(t, h), err)
	}
}
