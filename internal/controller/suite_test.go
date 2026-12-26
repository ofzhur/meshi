// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/ofzhur/ump/pkg/install"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/resourceversion"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
	"github.com/ofzhur/meshi/internal/testenv"
)

// The suite runs the reconcilers in a manager against a real
// kube-apiserver and etcd, or the database (internal/testenv), and fake
// Hetzner APIs. Set MESHI_TEST_LOG=1 to see the controllers' logs.

var (
	// suite is the running environment; nil when skipped (skipReason).
	suite      *testSuite
	skipReason string
)

type testSuite struct {
	env    *testenv.Environment
	c      client.Client // reads and writes the store directly
	cached client.Reader // what the suite's controllers read from; nil without any
	cancel context.CancelFunc
	done   chan error
	// audit holds the audit events of the suite's manager.
	audit *audit.MemoryRecorder
	// storage is the fake ump storage the suite's manager reads.
	storage *httptest.Server
}

// labelDirect marks the hosts, the accounts and the OS profiles the
// suite's manager does not see (its cache leaves them out): a test drives
// a controller of its own on them, called directly (directHost,
// directProfiles), or a manager of its own.
const labelDirect = "meshi-test/direct"

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	// test-steps, the action of several steps of the tests, before the
	// manager reads the table
	registerTestSteps()
	// set-rdns waits for Hetzner Cloud's change a short while only; set
	// before the controllers run
	ptrSettle, ptrPoll = 3*time.Second, 200*time.Millisecond
	// so does acquire-rescue for a server; each try takes connections, of
	// which a system has only so many
	rescueWaits = install.Waits{Rescue: 100 * time.Millisecond, Down: 100 * time.Millisecond, Poll: 20 * time.Millisecond}
	installWaits = install.Waits{
		Rescue: 100 * time.Millisecond, Down: 100 * time.Millisecond, Image: 100 * time.Millisecond, System: 100 * time.Millisecond,
		Installer: 100 * time.Millisecond, Poll: 10 * time.Millisecond, Shutdown: 5 * time.Second, Quiet: 25 * time.Millisecond,
	}
	if skipReason = testenv.SkipReason(); skipReason == "" {
		s, err := startSuite()
		if err != nil {
			fmt.Fprintln(os.Stderr, "starting the suite:", err)
			return 1
		}
		suite = s
		defer s.stop()
	}
	return m.Run()
}

func startSuite() (*testSuite, error) {
	log := logr.Discard()
	if os.Getenv("MESHI_TEST_LOG") != "" {
		log = funcr.New(func(prefix, args string) { fmt.Fprintln(os.Stderr, prefix, args) }, funcr.Options{Verbosity: 1})
	}
	ctrl.SetLogger(log)

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	env := &testenv.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := env.Start()
	if err != nil {
		return nil, err
	}
	s := &testSuite{env: env, done: make(chan error, 1), audit: &audit.MemoryRecorder{}}
	fail := func(err error) (*testSuite, error) {
		_ = env.Stop()
		return nil, err
	}
	if s.c, err = client.NewWithWatch(cfg, client.Options{Scheme: scheme}); err != nil {
		return fail(err)
	}
	skip := true
	notDirect, err := labels.Parse("!" + labelDirect)
	if err != nil {
		return fail(err)
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Logger:                 log,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Controller:             config.Controller{SkipNameValidation: &skip},
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&v1alpha1.MeshiHost{}:      {Label: notDirect},
			&v1alpha1.MeshiAccount{}:   {Label: notDirect},
			&v1alpha1.MeshiOSProfile{}: {Label: notDirect},
		}},
	})
	if err != nil {
		return fail(err)
	}
	storage := httptest.NewServer(osprofiletest.New())
	s.storage = storage
	profiles := osprofile.New(osprofile.Options{URL: storage.URL})
	s.cached = mgr.GetCache()
	if err := Setup(mgr, Options{DefaultSyncInterval: time.Hour, MaxConcurrentOperations: 6, Audit: s.audit, Profiles: profiles}); err != nil {
		storage.Close()
		return fail(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() { s.done <- mgr.Start(ctx) }()
	return s, nil
}

func (s *testSuite) stop() {
	s.cancel()
	select {
	case err := <-s.done:
		if err != nil {
			fmt.Fprintln(os.Stderr, "the manager stopped:", err)
		}
	case <-time.After(30 * time.Second):
		fmt.Fprintln(os.Stderr, "the manager did not stop in time")
	}
	s.storage.Close()
	if err := s.env.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, "stopping the store:", err)
	}
}

// needSuite skips a test without the suite.
func needSuite(t *testing.T) *testSuite {
	t.Helper()
	if suite == nil {
		t.Skip(skipReason)
	}
	return suite
}

const waitTimeout = 30 * time.Second

// eventually calls check until it returns nil, and fails the test with
// its last error when that does not happen within waitTimeout.
func eventually(t *testing.T, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// namespace creates a namespace for one test.
func (s *testSuite) namespace(t *testing.T) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := testenv.CreateNamespace(context.Background(), s.c, ns); err != nil {
		t.Fatalf("creating a namespace: %v", err)
	}
	return ns.Name
}

func (s *testSuite) secret(t *testing.T, ns, name string, data map[string]string) {
	t.Helper()
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, StringData: data}
	if err := s.c.Create(context.Background(), sec); err != nil {
		t.Fatalf("creating secret %s: %v", name, err)
	}
}

func (s *testSuite) updateSecret(t *testing.T, ns, name string, data map[string]string) {
	t.Helper()
	s.changeSecret(t, ns, name, func(sec *corev1.Secret) {
		sec.Data = nil
		sec.StringData = data
	})
}

// account creates a MeshiAccount with a sync interval of an hour, so
// that only the test asks for syncs.
func (s *testSuite) account(t *testing.T, ns, name string, typ v1alpha1.ProviderType, secret string, mutate func(*v1alpha1.MeshiAccount)) *v1alpha1.MeshiAccount {
	t.Helper()
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.MeshiAccountSpec{
			Type:           typ,
			CredentialsRef: v1alpha1.SecretReference{Name: secret},
			SyncInterval:   &metav1.Duration{Duration: time.Hour},
		},
	}
	if mutate != nil {
		mutate(acct)
	}
	if err := s.c.Create(context.Background(), acct); err != nil {
		t.Fatalf("creating meshiaccount %s: %v", name, err)
	}
	s.waitCached(t, acct.DeepCopy())
	return acct
}

// newServer serves h over HTTP for the length of the test and returns
// its URL.
func newServer(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// robotAccount starts a fake Robot with the default fleet and creates an
// account of it.
func (s *testSuite) robotAccount(t *testing.T, ns, name string, mutate func(*v1alpha1.MeshiAccount)) *fakehetzner.Robot {
	t.Helper()
	robot := fakehetzner.NewDefaultRobot("#ws+meshitest", "robot-password")
	s.secret(t, ns, name+"-credentials", map[string]string{"login": "#ws+meshitest", "password": "robot-password", "url": newServer(t, robot)})
	s.account(t, ns, name, "hetzner-robot", name+"-credentials", mutate)
	return robot
}

// cloudAccount starts a fake Cloud project with servers (the default
// project when nil) and creates an account of it.
func (s *testSuite) cloudAccount(t *testing.T, ns, name string, servers []fakehetzner.CloudServer, mutate func(*v1alpha1.MeshiAccount)) *fakehetzner.Cloud {
	t.Helper()
	if servers == nil {
		servers = fakehetzner.DefaultCloud()
	}
	cloud := fakehetzner.NewCloud("cloud-token-meshitest", servers)
	cloud.SetActionDuration(0)
	s.secret(t, ns, name+"-credentials", map[string]string{"token": "cloud-token-meshitest", "url": newServer(t, cloud)})
	s.account(t, ns, name, "hetzner-cloud", name+"-credentials", mutate)
	return cloud
}

// cloudAccountLater makes a Cloud account with acquisition whose servers
// come after its first sync: meshi acquires them by itself.
func (s *testSuite) cloudAccountLater(t *testing.T, ns, name string, servers []fakehetzner.CloudServer, mutate func(*v1alpha1.MeshiAccount)) *fakehetzner.Cloud {
	t.Helper()
	cloud := s.cloudAccount(t, ns, name, []fakehetzner.CloudServer{}, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true}
		if mutate != nil {
			mutate(a)
		}
	})
	s.waitAccount(t, ns, name, "acquisition on", func(a *v1alpha1.MeshiAccount) error {
		if a.Status.Acquisition == nil || a.Status.Acquisition.EnabledSince == nil {
			return errors.New("no sync has gone through")
		}
		return nil
	})
	for _, server := range servers {
		cloud.AddServer(server)
	}
	s.syncAndWait(t, ns, name)
	return cloud
}

func (s *testSuite) getAccount(ns, name string) (*v1alpha1.MeshiAccount, error) {
	var acct v1alpha1.MeshiAccount
	err := s.c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, &acct)
	return &acct, err
}

func (s *testSuite) getHost(ns, name string) (*v1alpha1.MeshiHost, error) {
	var h v1alpha1.MeshiHost
	err := s.c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, &h)
	return &h, err
}

// change reads obj, changes it and writes it, and returns it as written. The
// suite's controllers may write the object in between: then it does so again,
// on a fresh copy.
func change[T client.Object](t *testing.T, c client.Client, obj T, mutate func(T)) T {
	t.Helper()
	key := client.ObjectKeyFromObject(obj)
	var fresh T
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		fresh = obj.DeepCopyObject().(T)
		if err := c.Get(context.Background(), key, fresh); err != nil {
			return err
		}
		mutate(fresh)
		return c.Update(context.Background(), fresh)
	}); err != nil {
		t.Fatalf("changing %T %s: %v", obj, key, err)
	}
	return fresh
}

// waitCached waits until the cache that the suite's controllers read from has
// obj as it was written, or as somebody wrote it since. They read the account
// of an operation from there: one that is asked for right after a change of the
// account would run with the account as it was before. Nothing waits for an
// object that the cache leaves out (labelDirect), or that is gone again.
func (s *testSuite) waitCached(t *testing.T, obj client.Object) {
	t.Helper()
	if _, direct := obj.GetLabels()[labelDirect]; direct || s.cached == nil {
		return
	}
	ctx, key, written := context.Background(), client.ObjectKeyFromObject(obj), obj.GetResourceVersion()
	eventually(t, fmt.Sprintf("%T %s in the controllers' cache", obj, key), func() error {
		cached := obj.DeepCopyObject().(client.Object)
		err := s.cached.Get(ctx, key, cached)
		if apierrors.IsNotFound(err) && apierrors.IsNotFound(s.c.Get(ctx, key, cached)) {
			return nil
		}
		if err != nil {
			return err
		}
		order, err := resourceversion.CompareResourceVersion(cached.GetResourceVersion(), written)
		if err == nil && order < 0 {
			err = fmt.Errorf("resource version %s, written is %s", cached.GetResourceVersion(), written)
		}
		return err
	})
}

func (s *testSuite) changeAccount(t *testing.T, ns, name string, mutate func(*v1alpha1.MeshiAccount)) {
	t.Helper()
	s.waitCached(t, change(t, s.c, &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}, mutate))
}

func (s *testSuite) changeHost(t *testing.T, ns, name string, mutate func(*v1alpha1.MeshiHost)) {
	t.Helper()
	s.waitCached(t, change(t, s.c, &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}, mutate))
}

// changeSecret needs no wait: the controllers read Secrets from the store, and
// have none of them in their cache.
func (s *testSuite) changeSecret(t *testing.T, ns, name string, mutate func(*corev1.Secret)) {
	t.Helper()
	change(t, s.c, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}, mutate)
}

// waitAccount waits until check accepts the account.
func (s *testSuite) waitAccount(t *testing.T, ns, name, what string, check func(*v1alpha1.MeshiAccount) error) *v1alpha1.MeshiAccount {
	t.Helper()
	var acct *v1alpha1.MeshiAccount
	eventually(t, "account "+name+": "+what, func() error {
		var err error
		if acct, err = s.getAccount(ns, name); err != nil {
			return err
		}
		return check(acct)
	})
	return acct
}

// waitHost waits until check accepts the host.
func (s *testSuite) waitHost(t *testing.T, ns, name, what string, check func(*v1alpha1.MeshiHost) error) *v1alpha1.MeshiHost {
	t.Helper()
	var h *v1alpha1.MeshiHost
	eventually(t, "host "+name+": "+what, func() error {
		var err error
		if h, err = s.getHost(ns, name); err != nil {
			return err
		}
		return check(h)
	})
	return h
}

// hosts lists the hosts of an account.
func (s *testSuite) hosts(ns, account string) ([]v1alpha1.MeshiHost, error) {
	var list v1alpha1.MeshiHostList
	err := s.c.List(context.Background(), &list, client.InNamespace(ns), client.MatchingLabels{v1alpha1.LabelAccount: account})
	return list.Items, err
}

// waitSettled waits until the account has n hosts and every one ran its
// operations (no request pending).
func (s *testSuite) waitSettled(t *testing.T, ns, account string, n int) []v1alpha1.MeshiHost {
	t.Helper()
	var hosts []v1alpha1.MeshiHost
	eventually(t, "hosts of "+account+" settled", func() error {
		var err error
		if hosts, err = s.hosts(ns, account); err != nil {
			return err
		}
		if len(hosts) != n {
			return fmt.Errorf("%d hosts, want %d", len(hosts), n)
		}
		for _, h := range hosts {
			if v := h.Annotations[v1alpha1.AnnotationOperation]; v != "" {
				return fmt.Errorf("host %s has a pending operation %s", h.Name, v)
			}
			if h.Status.DetailsUpdated == nil {
				return fmt.Errorf("host %s was not refreshed yet", h.Name)
			}
		}
		return nil
	})
	return hosts
}

// requestSync sets the account's sync-requested annotation and returns
// its value.
func (s *testSuite) requestSync(t *testing.T, ns, name string) string {
	t.Helper()
	value := time.Now().UTC().Format(time.RFC3339Nano)
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, v1alpha1.AnnotationSyncRequested, value)
	if err := s.c.Patch(context.Background(), acct, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		t.Fatalf("requesting a sync of %s: %v", name, err)
	}
	return value
}

// syncAndWait requests a sync and waits until the account answered it.
func (s *testSuite) syncAndWait(t *testing.T, ns, name string) *v1alpha1.MeshiAccount {
	t.Helper()
	value := s.requestSync(t, ns, name)
	return s.waitAccount(t, ns, name, "sync "+value+" answered", func(a *v1alpha1.MeshiAccount) error {
		if a.Status.LastSyncRequest != value {
			return fmt.Errorf("lastSyncRequest %q", a.Status.LastSyncRequest)
		}
		return nil
	})
}

// requestOperation asks for an operation on a host the way the API does
// and returns the request.
func (s *testSuite) requestOperation(t *testing.T, ns, host, action string, force bool) v1alpha1.OperationRequest {
	t.Helper()
	req := v1alpha1.OperationRequest{ID: newOperationID(), Action: action, RequestedBy: "admin", RequestedAt: time.Now().UTC(), Force: force}
	s.annotateOperation(t, ns, host, req.String())
	return req
}

// requestOperationWith asks for an operation with parameters.
func (s *testSuite) requestOperationWith(t *testing.T, ns, host, action string, params map[string]string) v1alpha1.OperationRequest {
	t.Helper()
	req := v1alpha1.OperationRequest{ID: newOperationID(), Action: action, RequestedBy: "admin", RequestedAt: time.Now().UTC(), Params: params}
	s.annotateOperation(t, ns, host, req.String())
	return req
}

func (s *testSuite) annotateOperation(t *testing.T, ns, host, value string) {
	t.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: host}}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, v1alpha1.AnnotationOperation, value)
	if err := s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		t.Fatalf("annotating host %s: %v", host, err)
	}
}

// waitOperation waits until the host's last operation is req's in a
// final state and its annotation is gone.
func (s *testSuite) waitOperation(t *testing.T, ns, host string, req v1alpha1.OperationRequest) *v1alpha1.MeshiHost {
	t.Helper()
	return s.waitHost(t, ns, host, req.Action+" finished", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		switch {
		case op == nil || op.ID != req.ID:
			return fmt.Errorf("last operation %+v", op)
		case !isFinal(op.State):
			return fmt.Errorf("operation %s", op.State)
		case h.Annotations[v1alpha1.AnnotationOperation] != "":
			return errors.New("the request is still there")
		}
		return nil
	})
}

// waitEvent waits for an event of reason about an object.
func (s *testSuite) waitEvent(t *testing.T, ns, regarding, reason string) eventsv1.Event {
	t.Helper()
	var found eventsv1.Event
	eventually(t, "event "+reason+" of "+regarding, func() error {
		var list eventsv1.EventList
		if err := s.c.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
			return err
		}
		var seen []string
		for _, e := range list.Items {
			if e.Regarding.Name == regarding && e.Reason == reason {
				found = e
				return nil
			}
			seen = append(seen, e.Regarding.Name+"/"+e.Reason)
		}
		return fmt.Errorf("events: %s", strings.Join(seen, ", "))
	})
	return found
}
