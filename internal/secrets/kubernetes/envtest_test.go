// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package kubernetes_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/secrets"
	kstore "github.com/ofzhur/meshi/internal/secrets/kubernetes"
	"github.com/ofzhur/meshi/internal/secrets/secretstest"
	"github.com/ofzhur/meshi/internal/testenv"
)

// The envtest cases run the store against a real kube-apiserver and etcd,
// or meshi's database (internal/testenv). With Kubernetes it is a user
// that may get, create, update, patch and delete Secrets, and nothing
// else: no list, no watch.

var (
	suite      *envSuite
	skipReason string
)

type envSuite struct {
	env    *testenv.Environment
	scheme *runtime.Scheme
	admin  client.Client // creates namespaces and writes Secrets as people do
	// store is the Secret rights the chart's Role <fullname>-auth gives:
	// get, create, update, patch, delete; no list, no watch. The
	// database knows no rights.
	store *rest.Config
	// nobody may do nothing.
	nobody *rest.Config
	mapper meta.RESTMapper
}

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	if skipReason = testenv.SkipReason(); skipReason == "" {
		s, err := startSuite()
		if err != nil {
			fmt.Fprintln(os.Stderr, "starting the suite:", err)
			return 1
		}
		suite = s
		defer func() { _ = s.env.Stop() }()
	}
	return m.Run()
}

func startSuite() (*envSuite, error) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.AddToScheme, authv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			return nil, err
		}
	}
	env := &testenv.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "..", "..", "config", "crd", "bases")}, Scheme: scheme}
	cfg, err := env.Start()
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*envSuite, error) {
		_ = env.Stop()
		return nil, err
	}
	s := &envSuite{env: env, scheme: scheme}
	if s.admin, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		return fail(err)
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	s.mapper = mapper
	if env.Store != testenv.Kubernetes {
		s.store, s.nobody = cfg, testenv.Forbidden(cfg)
		return s, nil
	}
	if err := s.addUsers(); err != nil {
		return fail(err)
	}
	return s, nil
}

// addUsers makes the two users and gives the store's its rights.
func (s *envSuite) addUsers() error {
	ctx := context.Background()
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "meshi-secrets"},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{""}, Resources: []string{"secrets"},
			Verbs: []string{"get", "create", "update", "patch", "delete"},
		}},
	}
	binding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "meshi-secrets"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: "meshi-store"}},
	}
	for _, o := range []client.Object{role, binding} {
		if err := s.admin.Create(ctx, o); err != nil {
			return err
		}
	}
	for name, dst := range map[string]**rest.Config{"meshi-store": &s.store, "nobody": &s.nobody} {
		cfg, err := s.env.AddUser(name)
		if err != nil {
			return err
		}
		*dst = cfg
	}
	return nil
}

func needEnvtest(t *testing.T) {
	t.Helper()
	if suite == nil {
		t.Skip(skipReason)
	}
}

// client returns a client without a cache, as the API reader is.
func (s *envSuite) client(t *testing.T, cfg *rest.Config) client.WithWatch {
	t.Helper()
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: s.scheme, Mapper: s.mapper})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// noListOrWatch fails the test if the store lists or watches; the user's
// rights refuse both too.
func noListOrWatch(t *testing.T, c client.WithWatch) client.WithWatch {
	return interceptor.NewClient(c, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			t.Errorf("the store listed %T", list)
			return c.List(ctx, list, opts...)
		},
	})
}

// namespace makes a namespace for one case.
func (s *envSuite) namespace(t *testing.T, prefix string) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: prefix + "-"}}
	if err := testenv.CreateNamespace(context.Background(), s.admin, ns); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.admin.Delete(context.Background(), ns) })
	return ns.Name
}

// makeOwner makes an account or a user and returns its UID.
func (s *envSuite) makeOwner(t *testing.T, kind, namespace, name string) types.UID {
	t.Helper()
	meta := metav1.ObjectMeta{Namespace: namespace, Name: name}
	var o client.Object
	switch kind {
	case kstore.OwnerKindAccount:
		o = &v1alpha1.MeshiAccount{ObjectMeta: meta, Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerRobot, CredentialsRef: v1alpha1.SecretReference{Name: name + "-credentials"},
		}}
	case secrets.OwnerKindMeshiUser:
		o = &authv1alpha1.MeshiUser{ObjectMeta: meta, Spec: authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal}}
	default:
		t.Fatalf("an owner of the kind %s", kind)
	}
	if err := s.admin.Create(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	return o.GetUID()
}

func (s *envSuite) newStore(t *testing.T, c client.WithWatch, sys string) *kstore.Store {
	t.Helper()
	st, err := kstore.New(kstore.Options{Reader: c, Writer: c, SystemNamespace: sys, Log: logr.Discard()})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestContractEnvtest(t *testing.T) {
	needEnvtest(t)
	secretstest.Run(t, func(t *testing.T) secretstest.Harness {
		team, sys := suite.namespace(t, "team"), suite.namespace(t, "meshi")
		c := noListOrWatch(t, suite.client(t, suite.store))
		h := secretstest.Harness{
			Store:           suite.newStore(t, c, sys),
			Backend:         secrets.Kubernetes,
			Namespace:       team,
			SystemNamespace: sys,
			Put: func(t *testing.T, ref secrets.Ref, data map[string][]byte) {
				put(t, suite.admin, refKey(ref, sys), data)
			},
			Fail: func(t *testing.T, cause error) secrets.Store {
				if errors.Is(cause, secrets.ErrForbidden) {
					return suite.newStore(t, suite.client(t, suite.nobody), sys)
				}
				return suite.newStore(t, suite.client(t, testenv.Unreachable(suite.store)), sys)
			},
		}
		if suite.env.Store != testenv.Kubernetes {
			h.MakeOwner = suite.makeOwner
		}
		return h
	})
}

// TestEnvtestPreconditions: the API server, or the database, itself refuses an update or a
// delete whose version moved after the store's read.
func TestEnvtestPreconditions(t *testing.T) {
	needEnvtest(t)
	ctx := t.Context()
	sys := suite.namespace(t, "meshi")
	base := suite.client(t, suite.store)
	ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemBootstrap)
	key := types.NamespacedName{Namespace: sys, Name: ref.Name}
	// touch changes the Secret's version between the store's read and
	// its write.
	touch := func() {
		var sec corev1.Secret
		if err := suite.admin.Get(ctx, key, &sec); err != nil {
			t.Fatal(err)
		}
		sec.Annotations["touched"] = time.Now().String()
		if err := suite.admin.Update(ctx, &sec); err != nil {
			t.Fatal(err)
		}
	}
	c := interceptor.NewClient(base, interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			touch()
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			touch()
			return c.Delete(ctx, obj, opts...)
		},
	})
	s := suite.newStore(t, c, sys)
	plain := suite.newStore(t, base, sys)
	m, err := plain.Create(ctx, ref, map[string][]byte{"password": []byte("p")}, secrets.AuthOwner)
	if err != nil {
		t.Fatal(err)
	}
	if m.UpdatedAt.IsZero() || time.Since(m.UpdatedAt) > time.Minute {
		t.Errorf("UpdatedAt from the managed fields: %v", m.UpdatedAt)
	}
	_, err = s.Update(ctx, ref, map[string][]byte{"password": []byte("q")}, secrets.AuthOwner, m.Version)
	wantCause(t, "Update with a version that moved", err, secrets.ErrConflict)
	m, err = plain.Head(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	wantCause(t, "Delete with a version that moved", s.Delete(ctx, ref, secrets.AuthOwner, m.Version), secrets.ErrConflict)
	if _, err := plain.Head(ctx, ref); err != nil {
		t.Errorf("the Secret is gone after a refused Delete: %v", err)
	}
	// Without a version, Update reads again and goes through.
	if _, err := s.Update(ctx, ref, map[string][]byte{"password": []byte("q")}, secrets.AuthOwner, ""); !errors.Is(err, secrets.ErrConflict) {
		// Every attempt is touched, so the last conflict stands.
		t.Errorf("Update without a version that is touched every time: %v, want ErrConflict", err)
	}
	if _, err := plain.Update(ctx, ref, map[string][]byte{"password": []byte("q")}, secrets.AuthOwner, ""); err != nil {
		t.Errorf("Update without a version: %v", err)
	}
}

// TestEnvtestTwoReplicas: two replicas consume the bootstrap password
// once.
func TestEnvtestTwoReplicas(t *testing.T) {
	needEnvtest(t)
	ctx := t.Context()
	sys := suite.namespace(t, "meshi")
	a := suite.newStore(t, suite.client(t, suite.store), sys)
	b := suite.newStore(t, suite.client(t, suite.store), sys)
	ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemBootstrap)
	if _, err := a.Create(ctx, ref, map[string][]byte{"password": []byte("p")}, secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}
	_, err := b.Create(ctx, ref, map[string][]byte{"password": []byte("p")}, secrets.AuthOwner)
	wantCause(t, "Create on the second replica", err, secrets.ErrExists)
	m, _, err := b.Get(ctx, ref, "")
	if err != nil {
		t.Fatalf("Get on the second replica after ErrExists: %v", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		s := a
		if i%2 == 1 {
			s = b
		}
		wg.Go(func() { errs[i] = s.Delete(ctx, ref, secrets.AuthOwner, m.Version) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, secrets.ErrNotFound) && !errors.Is(err, secrets.ErrConflict):
			t.Errorf("Delete: %v", err)
		}
	}
	if won != 1 {
		t.Errorf("%d deletes went through, want 1", won)
	}
}
