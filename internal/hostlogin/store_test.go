// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostlogin_test

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostlogin"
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
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "hostlogin-"}}
	if err := testenv.CreateNamespace(t.Context(), store, ns); err != nil {
		t.Fatal(err)
	}
	return ns.Name
}

// newHost makes a host with a login, owned by owner when there is one.
func newHost(t *testing.T, ns, name string, login *v1alpha1.HostLogin, owner client.Object) *v1alpha1.MeshiHost {
	t.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: v1alpha1.MeshiHostSpec{
		AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345678", Login: login,
	}}
	if owner != nil {
		if err := controllerutil.SetControllerReference(owner, h, store.Scheme()); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Create(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	return h
}

func read(t *testing.T, h *v1alpha1.MeshiHost) *corev1.Secret {
	t.Helper()
	sec, err := hostlogin.Read(t.Context(), store, h)
	if err != nil {
		t.Fatal(err)
	}
	return sec
}

// data is what a Secret holds, in a line.
func data(sec *corev1.Secret) string {
	if sec == nil {
		return "none"
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(sec.Data)) {
		out = append(out, k+"="+string(sec.Data[k]))
	}
	return strings.Join(out, ", ")
}

// TestStorePut: the Secret follows the login from kind to kind, and only a
// login with a password or a key of its own has one.
func TestStorePut(t *testing.T) {
	ns := newNamespace(t)
	hostKey := "SHA256:" + strings.Repeat("k", 43)
	h := newHost(t, ns, "robot-main-2345678", &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: hostKey}, nil)
	if l := h.Spec.Login; l.User != "root" || l.Port != 22 {
		t.Errorf("the defaults of a login: %+v", l)
	}
	for _, step := range []struct {
		login      v1alpha1.HostLogin
		credential string
		want       string
	}{
		{v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: "root", Port: 22, HostKey: hostKey}, "one", "login=Password root 22 " + hostKey + ", password=one"},
		{v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: "root", Port: 2222, HostKey: hostKey}, "two", "login=Password root 2222 " + hostKey + ", password=two"},
		{v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "debian", Port: 22}, "a key", "login=Key debian 22, ssh-privatekey=a key"},
		{v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey, User: "debian", Port: 22}, "", "none"},
		{v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey, User: "root", Port: 22}, "", "none"},
		{v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: "root", Port: 22, HostKey: hostKey}, "three", "login=Password root 22 " + hostKey + ", password=three"},
	} {
		h.Spec.Login = &step.login
		if err := hostlogin.Put(t.Context(), store, h, read(t, h), []byte(step.credential)); err != nil {
			t.Fatalf("%+v: %v", step.login, err)
		}
		sec := read(t, h)
		if got := data(sec); got != step.want {
			t.Errorf("%+v: %s, want %s", step.login, got, step.want)
		}
		if sec != nil && (!hostlogin.Managed(sec, h) || sec.Type != corev1.SecretTypeOpaque || metav1.GetControllerOf(sec) != nil) {
			t.Errorf("%+v: type %s, labels %v, owners %+v", step.login, sec.Type, sec.Labels, sec.OwnerReferences)
		}
	}
}

// TestStorePutChanged: a Secret that is another one than before the host was
// written is not touched, whoever changed it.
func TestStorePutChanged(t *testing.T) {
	ns := newNamespace(t)
	login := &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "root", Port: 22}
	h := newHost(t, ns, "robot-main-2345678", login, nil)
	put := func(have *corev1.Secret, key string) error {
		return hostlogin.Put(t.Context(), store, h, have, []byte(key))
	}

	if err := put(nil, "the first"); err != nil {
		t.Fatal(err)
	}
	first := read(t, h)
	if err := put(nil, "made at once"); !apierrors.IsAlreadyExists(err) {
		t.Errorf("another request made it: %v", err)
	}
	if err := put(first, "the second"); err != nil {
		t.Fatal(err)
	}
	if err := put(first, "at once"); !apierrors.IsConflict(err) {
		t.Errorf("another request wrote it: %v", err)
	}
	if err := hostlogin.Delete(t.Context(), store, first); !apierrors.IsConflict(err) {
		t.Errorf("deleting one that was written since: %v", err)
	}
	second := read(t, h)
	if got := data(second); got != "login=Key root 22, ssh-privatekey=the second" {
		t.Errorf("%s", got)
	}

	if err := hostlogin.Delete(t.Context(), store, second); err != nil {
		t.Fatal(err)
	}
	if err := hostlogin.Delete(t.Context(), store, second); err != nil {
		t.Errorf("deleting one that is gone: %v", err)
	}
	if err := put(second, "gone"); !apierrors.IsNotFound(err) {
		t.Errorf("one that was deleted since: %v", err)
	}
	if got := data(read(t, h)); got != "none" {
		t.Errorf("a refused request left %s", got)
	}

	// one of the same name that somebody made since then
	theirs := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-2345678-login"}, Data: map[string][]byte{"password": []byte("their own")}}
	if err := store.Create(t.Context(), theirs); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"delete": hostlogin.Delete(t.Context(), store, second), "update": put(second, "x"),
	} {
		if !apierrors.IsConflict(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := put(read(t, h), "x"); !errors.Is(err, hostlogin.ErrNotManaged) {
		t.Errorf("over one made by hand: %v", err)
	}
	if got := data(read(t, h)); got != "password=their own" {
		t.Errorf("the Secret made by hand has %s", got)
	}
}

// TestStoreHostGone: the Secret goes with its host, and with the account
// the host goes with. The kube-apiserver of the tests has no garbage
// collector: there it stays, and is a leftover for the next host of the
// name, which gets its own.
func TestStoreHostGone(t *testing.T) {
	ns := newNamespace(t)
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main"}, Spec: v1alpha1.MeshiAccountSpec{
		Type: v1alpha1.ProviderHetznerRobot, CredentialsRef: v1alpha1.SecretReference{Name: "robot-main-credentials"},
	}}
	if err := store.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	login := func() *v1alpha1.HostLogin {
		return &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "root", Port: 22}
	}
	h := newHost(t, ns, "robot-main-2345678", login(), acct)
	if err := hostlogin.Put(t.Context(), store, h, nil, []byte("of the first host")); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	h = newHost(t, ns, "robot-main-2345678", login(), acct)
	left := read(t, h)
	if testenv.OnDatabase() != (left == nil) || left != nil && !hostlogin.Leftover(left, h) {
		t.Fatalf("after the host was deleted: %s", data(left))
	}
	if err := hostlogin.Put(t.Context(), store, h, left, []byte("of the second host")); err != nil {
		t.Fatal(err)
	}
	if sec := read(t, h); !hostlogin.Managed(sec, h) || string(sec.Data["ssh-privatekey"]) != "of the second host" {
		t.Errorf("the second host's: %s", data(sec))
	}
	if err := store.Delete(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	if sec := read(t, h); testenv.OnDatabase() && sec != nil {
		t.Error("the Secret stayed after its host's account was deleted")
	}
}

// TestStoreTidy: a host's Secret goes once its login is gone, and stays
// while it has one.
func TestStoreTidy(t *testing.T) {
	ns := newNamespace(t)
	h := newHost(t, ns, "robot-main-2345678", &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "root", Port: 22}, nil)
	if err := hostlogin.Put(t.Context(), store, h, nil, []byte("a key")); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		login *v1alpha1.HostLogin
		want  string
	}{
		{h.Spec.Login, "login=Key root 22, ssh-privatekey=a key"},
		{nil, "none"},
		{nil, "none"},
	} {
		h.Spec.Login = step.login
		if err := store.Update(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		if err := hostlogin.Tidy(t.Context(), store, store, h); err != nil {
			t.Fatal(err)
		}
		if got := data(read(t, h)); got != step.want {
			t.Errorf("login %+v: the Secret has %s, want %s", step.login, got, step.want)
		}
	}
}
