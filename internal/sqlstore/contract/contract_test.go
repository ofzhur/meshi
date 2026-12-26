// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testenv"
)

// harness is what a case gets: a client of the store under test, and a
// namespace of its own.
type harness struct {
	*testing.T
	ctx    context.Context
	store  testenv.Store
	cfg    *rest.Config
	scheme *runtime.Scheme
	c      client.WithWatch
	ns     string
}

// database says whether the case runs on a database, and not on Kubernetes. A
// case asks only where the two differ on purpose, and says why. The databases
// do not differ.
func (h *harness) database() bool { return h.store != testenv.Kubernetes }

// cases are the contract.
var cases = []struct {
	name string
	run  func(h *harness)
}{
	{"create and get", testCreateAndGet},
	{"create refuses", testCreateRefuses},
	{"generated names", testGenerateName},
	{"not found", testNotFound},
	{"list", testList},
	{"list options", testListOptions},
	{"selectors", testSelectors},
	{"update", testUpdate},
	{"update refuses", testUpdateRefuses},
	{"a write that changes nothing", testNoChange},
	{"merge patch", testMergePatch},
	{"JSON patch", testJSONPatch},
	{"patch refuses", testPatchRefuses},
	{"concurrent patches", testConcurrentPatches},
	{"status subresource", testStatus},
	{"generation", testGeneration},
	{"delete", testDelete},
	{"delete preconditions", testDeletePreconditions},
	{"delete many", testDeleteAllOf},
	{"finalizers", testFinalizers},
	{"dry run", testDryRun},
	{"owners", testOwners},
	{"defaults", testDefaults},
	{"invalid objects", testInvalid},
	{"CEL rules", testRules},
	{"list types", testListTypes},
	{"immutable fields", testImmutable},
	{"unknown fields", testUnknownFields},
	{"large objects", testLargeObjects},
	{"managed fields", testManagedFields},
	{"watch", testWatch},
	{"watch from a revision", testWatchResume},
	{"watch everything first", testWatchFromStart},
	{"watch with a selector", testWatchSelector},
	{"watch that is too old", testWatchExpired},
	{"watch options", testWatchOptions},
	{"informers", testInformers},
	{"secrets", testSecrets},
	{"types of secrets", testSecretTypes},
	{"events", testEvents},
	{"event recorders", testEventRecorders},
	{"leases", testLeases},
	{"discovery", testDiscovery},
	{"unknown kinds", testUnknownKinds},
}

func TestContract(t *testing.T) {
	for _, store := range []testenv.Store{testenv.Database(), testenv.Kubernetes} {
		t.Run(string(store), func(t *testing.T) {
			if store == testenv.Kubernetes {
				testenv.KubernetesOnly(t, "this run is for a database alone")
				testenv.Need(t)
			}
			h := start(t, store)
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					own := *h
					own.T, own.ctx = t, t.Context()
					own.ns = own.namespace()
					c.run(&own)
				})
			}
		})
	}
}

// start starts a store for all the cases.
func start(t *testing.T, store testenv.Store) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.AddToScheme, authv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	env := &testenv.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
		Store:                 store,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting %s: %v", store, err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stopping %s: %v", store, err)
		}
	})
	// The cases run in parallel and must not wait for each other's turn.
	cfg = rest.CopyConfig(cfg)
	cfg.QPS = -1
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return &harness{store: store, cfg: cfg, scheme: scheme, c: c}
}

// namespace makes a namespace.
func (h *harness) namespace() string {
	h.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "contract-"}}
	if err := testenv.CreateNamespace(h.ctx, h.c, ns); err != nil {
		h.Fatal(err)
	}
	return ns.Name
}

// must fails the case at once on an error.
func (h *harness) must(err error) {
	h.Helper()
	if err != nil {
		h.Fatal(err)
	}
}

// wantError fails the case when err is not one that is says.
func (h *harness) wantError(what string, err error, is func(error) bool, texts ...string) {
	h.Helper()
	if !is(err) {
		h.Errorf("%s: error %v (reason %q)", what, err, apierrors.ReasonForError(err))
		return
	}
	for _, text := range texts {
		if !strings.Contains(err.Error(), text) {
			h.Errorf("%s: the error lacks %q: %v", what, text, err)
		}
	}
}

// wantFields fails the case when err is not an Invalid that names exactly
// these fields. The note that some rules did not run has none ("<nil>").
func (h *harness) wantFields(what string, err error, fields ...string) {
	h.Helper()
	var st apierrors.APIStatus
	if !apierrors.IsInvalid(err) || !asStatus(err, &st) {
		h.Errorf("%s: error %v, want Invalid", what, err)
		return
	}
	got, want := map[string]bool{}, map[string]bool{}
	for _, c := range st.Status().Details.Causes {
		if c.Field != "<nil>" {
			got[c.Field] = true
		}
	}
	for _, f := range fields {
		want[f] = true
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		h.Errorf("%s: the error is about %v, want %v: %v", what, got, want, err)
	}
}

func asStatus(err error, into *apierrors.APIStatus) bool {
	st, ok := err.(apierrors.APIStatus)
	if ok {
		*into = st
	}
	return ok
}

// get reads an object again.
func get[T client.Object](h *harness, obj T) T {
	h.Helper()
	fresh := obj.DeepCopyObject().(T)
	h.must(h.c.Get(h.ctx, client.ObjectKeyFromObject(obj), fresh))
	return fresh
}

// response is the answer to a raw request.
type response struct {
	code   int
	header http.Header
	body   []byte
	status metav1.Status // when the body is one
}

// raw sends a request that the client would not. Like the client it asks
// again while the API server is not ready for a kind that it has just been
// given (429).
func (h *harness) raw(method, path, contentType, body string) response {
	h.Helper()
	r := h.rawOnce(method, path, contentType, body)
	for range 30 {
		if r.code != http.StatusTooManyRequests {
			break
		}
		time.Sleep(time.Second)
		r = h.rawOnce(method, path, contentType, body)
	}
	return r
}

func (h *harness) rawOnce(method, path, contentType, body string) response {
	h.Helper()
	hc, err := rest.HTTPClientFor(h.cfg)
	h.must(err)
	ctx, cancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(h.cfg.Host, "/")+path, strings.NewReader(body))
	h.must(err)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	h.must(err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	h.must(err)
	out := response{code: resp.StatusCode, header: resp.Header, body: b}
	_ = json.Unmarshal(bytes.TrimSpace(b), &out.status)
	return out
}

// hostsPath is the path of the hosts of the case's namespace.
func (h *harness) hostsPath() string {
	return "/apis/" + v1alpha1.GroupVersion.String() + "/namespaces/" + h.ns + "/meshihosts"
}

// account is a valid account.
func (h *harness) account(name string) *v1alpha1.MeshiAccount {
	return &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: name},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerRobot, CredentialsRef: v1alpha1.SecretReference{Name: name + "-credentials"},
		},
	}
}

// host is a valid host.
func (h *harness) host(name string) *v1alpha1.MeshiHost {
	return &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: name},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345678"},
	}
}

// created creates obj and returns it.
func created[T client.Object](h *harness, obj T) T {
	h.Helper()
	h.must(h.c.Create(h.ctx, obj))
	return obj
}
