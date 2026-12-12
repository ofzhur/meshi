// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package kubernetes_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/secrets"
	kstore "github.com/ofzhur/meshi/internal/secrets/kubernetes"
	"github.com/ofzhur/meshi/internal/secrets/secretstest"
)

const (
	teamNS = "team-a"
	sysNS  = "meshi-system"
)

var secretsGR = schema.GroupResource{Resource: "secrets"}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// fakeClient is a fake API server that fails the test when anything
// lists or watches Secrets, and counts the GETs.
type fakeClient struct {
	client.WithWatch
	gets atomic.Int64
}

func newFake(t *testing.T, objs ...client.Object) *fakeClient {
	t.Helper()
	f := &fakeClient{}
	base := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	f.WithWatch = interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			f.gets.Add(1)
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			t.Errorf("the store listed %T", list)
			return errors.New("no lists")
		},
		Watch: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) (watch.Interface, error) {
			t.Errorf("the store watched %T", list)
			return nil, errors.New("no watches")
		},
	})
	return f
}

func newStore(t *testing.T, c client.WithWatch, ns string, log logr.Logger) *kstore.Store {
	t.Helper()
	s, err := kstore.New(kstore.Options{Reader: c, Writer: c, SystemNamespace: ns, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// put writes a Secret as people do: without meshi's labels, annotations
// or owners.
func put(t *testing.T, c client.Client, key types.NamespacedName, data map[string][]byte) {
	t.Helper()
	ctx := context.Background()
	var sec corev1.Secret
	err := c.Get(ctx, key, &sec)
	if apierrors.IsNotFound(err) {
		sec = corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}, Data: data}
		if err := c.Create(ctx, &sec); err != nil {
			t.Fatalf("creating Secret %s: %v", key, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("reading Secret %s: %v", key, err)
	}
	sec.Labels, sec.Annotations, sec.OwnerReferences, sec.Data = nil, nil, nil, data
	if err := c.Update(ctx, &sec); err != nil {
		t.Fatalf("updating Secret %s: %v", key, err)
	}
}

func refKey(ref secrets.Ref, sys string) types.NamespacedName {
	if ref.System {
		return types.NamespacedName{Namespace: sys, Name: ref.Name}
	}
	return types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}
}

// failing is a client whose every call fails with err.
func failing(c client.WithWatch, err error) client.WithWatch {
	return interceptor.NewClient(c, interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return err
		},
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return err },
		Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error { return err },
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return err
		},
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error { return err },
	})
}

// refused is what a connection to an API server that is down gives.
var refused = errors.New(`Get "https://10.96.0.1:443/api/v1/namespaces/meshi-system/secrets/meshi-auth-keyring": dial tcp 10.96.0.1:443: connect: connection refused`)

func TestContractFakeClient(t *testing.T) {
	secretstest.Run(t, func(t *testing.T) secretstest.Harness {
		c := newFake(t)
		return secretstest.Harness{
			Store:           newStore(t, c, sysNS, logr.Discard()),
			Backend:         secrets.Kubernetes,
			Namespace:       teamNS,
			SystemNamespace: sysNS,
			Put: func(t *testing.T, ref secrets.Ref, data map[string][]byte) {
				put(t, c, refKey(ref, sysNS), data)
			},
			Fail: func(t *testing.T, cause error) secrets.Store {
				err := refused
				if errors.Is(cause, secrets.ErrForbidden) {
					err = apierrors.NewForbidden(secretsGR, "x", errors.New(`User "system:serviceaccount:meshi-system:meshi" cannot get resource "secrets"`))
				}
				return newStore(t, failing(c, err), sysNS, logr.Discard())
			},
		}
	})
}

func TestNew(t *testing.T) {
	c := newFake(t)
	for _, o := range []kstore.Options{
		{Writer: c, SystemNamespace: sysNS},
		{Reader: c, SystemNamespace: sysNS},
		{Reader: c, Writer: c},
		{Reader: c, Writer: c, SystemNamespace: "Meshi_System"},
	} {
		if _, err := kstore.New(o); err == nil {
			t.Errorf("New(%+v) took the options", o)
		}
	}
	s := newStore(t, c, sysNS, logr.Discard())
	if s.SystemNamespace() != sysNS {
		t.Errorf("SystemNamespace: %q", s.SystemNamespace())
	}
}

var (
	account = secrets.Owner{Kind: kstore.OwnerKindAccount, Namespace: teamNS, Name: "robot-main", UID: "1d0e3f4a-0000-4000-8000-000000000001"}
	userUID = types.UID("1d0e3f4a-0000-4000-8000-0000000000a1")
	alice   = secrets.UserOwner(sysNS, "alice", userUID)
	data    = map[string][]byte{"token": []byte("MESHI-LEAK-kubernetes-test-value")}
)

func getSecret(t *testing.T, c client.Client, ns, name string) *corev1.Secret {
	t.Helper()
	var sec corev1.Secret
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, &sec); err != nil {
		t.Fatalf("reading Secret %s/%s: %v", ns, name, err)
	}
	return &sec
}

// TestMarks: the labels, annotations and owner references the store
// writes, and that an update keeps them.
func TestMarks(t *testing.T) {
	ctx := t.Context()
	c := newFake(t)
	s := newStore(t, c, sysNS, logr.Discard())

	keyring := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)
	if _, err := s.Create(ctx, keyring, data, secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}
	sec := getSecret(t, c, sysNS, "meshi-auth-keyring")
	if sec.Labels[secrets.LabelSystemSecret] != "true" || sec.Annotations[secrets.AnnotationSystemItem] != secrets.ItemKeyring ||
		len(sec.Labels) != 1 || len(sec.Annotations) != 1 || len(sec.OwnerReferences) != 0 || sec.Type != corev1.SecretTypeOpaque {
		t.Errorf("keyring Secret: type %s, labels %v, annotations %v, owners %v", sec.Type, sec.Labels, sec.Annotations, sec.OwnerReferences)
	}

	userRef := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem(userUID))
	if _, err := s.Create(ctx, userRef, data, alice); err != nil {
		t.Fatal(err)
	}
	sec = getSecret(t, c, sysNS, "meshi-auth-users-"+string(userUID))
	want := metav1.OwnerReference{APIVersion: "auth.meshi.zhurko.de/v1alpha1", Kind: "MeshiUser", Name: "alice", UID: userUID}
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0] != want || sec.Annotations[secrets.AnnotationSystemItem] != secrets.UserItem(userUID) {
		t.Errorf("user Secret: owners %+v, annotations %v", sec.OwnerReferences, sec.Annotations)
	}
	if _, ok := sec.Labels[v1alpha1.LabelManagedBy]; ok {
		t.Errorf("a system Secret carries the account label: %v", sec.Labels)
	}

	acctRef := secrets.Ref{Backend: secrets.Kubernetes, Namespace: teamNS, Name: "robot-main-credentials"}
	if _, err := s.Create(ctx, acctRef, data, account); err != nil {
		t.Fatal(err)
	}
	sec = getSecret(t, c, teamNS, "robot-main-credentials")
	want = metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiAccount", Name: "robot-main", UID: account.UID}
	if sec.Labels[v1alpha1.LabelManagedBy] != "meshi" || sec.Labels[v1alpha1.LabelAccount] != "robot-main" || len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0] != want {
		t.Errorf("account Secret: labels %v, owners %+v", sec.Labels, sec.OwnerReferences)
	}
	if _, ok := sec.Labels[secrets.LabelSystemSecret]; ok {
		t.Errorf("an account's Secret carries the system label")
	}

	// An update replaces the data and keeps the marks.
	for _, ref := range []secrets.Ref{keyring, userRef, acctRef} {
		before := getSecret(t, c, refKey(ref, sysNS).Namespace, ref.Name)
		o := map[string]secrets.Owner{keyring.Name: secrets.AuthOwner, userRef.Name: alice, acctRef.Name: account}[ref.Name]
		if _, err := s.Update(ctx, ref, map[string][]byte{"other": []byte("x")}, o, before.ResourceVersion); err != nil {
			t.Fatalf("Update %s: %v", ref.Name, err)
		}
		after := getSecret(t, c, refKey(ref, sysNS).Namespace, ref.Name)
		if fmt.Sprint(after.Labels, after.Annotations, after.OwnerReferences, after.Type) != fmt.Sprint(before.Labels, before.Annotations, before.OwnerReferences, before.Type) {
			t.Errorf("Update %s changed the marks: %v %v %v", ref.Name, after.Labels, after.Annotations, after.OwnerReferences)
		}
		if len(after.Data) != 1 || string(after.Data["other"]) != "x" {
			t.Errorf("Update %s: data keys %d", ref.Name, len(after.Data))
		}
	}
}

// TestSystemAndAccountSecretsApart: with meshi's namespace also an
// accounts' namespace, a system Secret is never an account's, and an
// account's Secret is never a SystemRef's.
func TestSystemAndAccountSecretsApart(t *testing.T) {
	ctx := t.Context()
	c := newFake(t)
	s := newStore(t, c, teamNS, logr.Discard())

	keyring := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)
	km, err := s.Create(ctx, keyring, data, secrets.AuthOwner)
	if err != nil {
		t.Fatal(err)
	}
	asAccount := secrets.Ref{Backend: secrets.Kubernetes, Namespace: teamNS, Name: keyring.Name}
	_, _, err = s.Get(ctx, asAccount, "")
	wantCause(t, "Get of the keyring as an account's Secret", err, secrets.ErrForbidden)
	_, err = s.Head(ctx, asAccount)
	wantCause(t, "Head of the keyring as an account's Secret", err, secrets.ErrForbidden)
	_, _, err = s.Keys(ctx, asAccount)
	wantCause(t, "Keys of the keyring as an account's Secret", err, secrets.ErrForbidden)
	owner := secrets.Owner{Kind: kstore.OwnerKindAccount, Namespace: teamNS, Name: "robot-main"}
	_, err = s.Update(ctx, asAccount, map[string][]byte{"token": []byte("x")}, owner, "")
	wantCause(t, "Update of the keyring as an account's Secret", err, secrets.ErrForbidden)
	wantCause(t, "Destroy of the keyring as an account's Secret", s.Destroy(ctx, asAccount, owner), secrets.ErrForbidden)
	wantCause(t, "Delete of the keyring as an account's Secret", s.Delete(ctx, asAccount, owner, km.Version), secrets.ErrForbidden)
	wantCause(t, "Bind of the keyring as an account's Secret", s.Bind(ctx, asAccount, secrets.Owner{Kind: kstore.OwnerKindAccount, Name: "robot-main", UID: "u"}), secrets.ErrForbidden)
	_, err = s.Create(ctx, asAccount, map[string][]byte{"token": []byte("x")}, owner)
	wantCause(t, "Create over the keyring as an account's Secret", err, secrets.ErrExists)
	if _, got, err := s.Get(ctx, keyring, ""); err != nil || string(got["token"]) != string(data["token"]) {
		t.Errorf("the keyring changed: %v", err)
	}

	// The reverse: an account's Secret in meshi's namespace is not a
	// Secret people wrote for meshi, nor any system item.
	acct := secrets.Ref{Backend: secrets.Kubernetes, Namespace: teamNS, Name: "robot-main-credentials"}
	if _, err := s.Create(ctx, acct, data, owner); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Get(ctx, secrets.SystemRef(secrets.Kubernetes, acct.Name), "")
	wantCause(t, "Get of an account's Secret through a SystemRef", err, secrets.ErrForbidden)

	// A Secret with the account label alone, any value, also.
	put(t, c, types.NamespacedName{Namespace: teamNS, Name: "labelled"}, data)
	sec := getSecret(t, c, teamNS, "labelled")
	sec.Labels = map[string]string{v1alpha1.LabelManagedBy: "someone"}
	if err := c.Update(ctx, sec); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Get(ctx, secrets.SystemRef(secrets.Kubernetes, "labelled"), "")
	wantCause(t, "Get of a Secret with the account label through a SystemRef", err, secrets.ErrForbidden)
}

// TestSystemSecretNotWritten: a Secret of a system item's name is used
// only with both marks for that item; otherwise it is refused, with one
// ERROR line per version that names it.
func TestSystemSecretNotWritten(t *testing.T) {
	ctx := t.Context()
	var (
		mu    sync.Mutex
		lines []string
	)
	log := funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, prefix+" "+args)
	}, funcr.Options{})
	logged := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(lines)
	}
	for _, tc := range []struct {
		name        string
		labels      map[string]string
		annotations map[string]string
	}{
		{"no marks", nil, nil},
		{"label only", map[string]string{secrets.LabelSystemSecret: "true"}, nil},
		{"annotation only", nil, map[string]string{secrets.AnnotationSystemItem: secrets.ItemKeyring}},
		{"label false", map[string]string{secrets.LabelSystemSecret: "false"}, map[string]string{secrets.AnnotationSystemItem: secrets.ItemKeyring}},
		{"another item", map[string]string{secrets.LabelSystemSecret: "true"}, map[string]string{secrets.AnnotationSystemItem: secrets.ItemBootstrap}},
		{"account label too", map[string]string{secrets.LabelSystemSecret: "true", v1alpha1.LabelManagedBy: "meshi"}, map[string]string{secrets.AnnotationSystemItem: secrets.ItemKeyring}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			lines = nil
			mu.Unlock()
			sec := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: sysNS, Name: "meshi-auth-keyring", Labels: tc.labels, Annotations: tc.annotations},
				Data:       data,
			}
			c := newFake(t, sec)
			s := newStore(t, c, sysNS, log)
			ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)
			for range 3 {
				_, got, err := s.ReadIfChanged(ctx, ref, "")
				wantCause(t, "ReadIfChanged", err, secrets.ErrForbidden)
				if got != nil {
					t.Errorf("ReadIfChanged returned the values")
				}
			}
			_, err := s.Create(ctx, ref, map[string][]byte{"keys": []byte("x")}, secrets.AuthOwner)
			wantCause(t, "Create", err, secrets.ErrExists)
			_, err = s.Update(ctx, ref, map[string][]byte{"keys": []byte("x")}, secrets.AuthOwner, "")
			wantCause(t, "Update", err, secrets.ErrNotManaged)
			if got := getSecret(t, c, sysNS, "meshi-auth-keyring"); string(got.Data["token"]) != string(data["token"]) || len(got.Data) != 1 {
				t.Errorf("the Secret was overwritten")
			}
			got := logged()
			if len(got) != 1 || !strings.Contains(got[0], "meshi-system/meshi-auth-keyring") || !strings.Contains(got[0], `"error"`) {
				t.Errorf("log: %q, want one ERROR line that names the Secret", got)
			}
			for _, l := range got {
				if strings.Contains(l, string(data["token"])) {
					t.Errorf("the log line holds the value")
				}
			}
			// A new version of the Secret is logged again.
			sec = getSecret(t, c, sysNS, "meshi-auth-keyring")
			sec.Data = map[string][]byte{"token": []byte("y")}
			if err := c.Update(ctx, sec); err != nil {
				t.Fatal(err)
			}
			_, _ = s.Head(ctx, ref)
			if got := logged(); len(got) != 2 {
				t.Errorf("log after a change: %q, want a second line", got)
			}
		})
	}
}

// TestAccountManagedCheck is the managed check of an account's Secret:
// the managed-by label, the account label naming the account, and the
// account's UID in the owner reference when there is one.
func TestAccountManagedCheck(t *testing.T) {
	ctx := t.Context()
	ref := secrets.Ref{Backend: secrets.Kubernetes, Namespace: teamNS, Name: "creds"}
	ownerRef := func(kind, name string, uid types.UID) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: kind, Name: name, UID: uid}}
	}
	labels := map[string]string{v1alpha1.LabelManagedBy: "meshi", v1alpha1.LabelAccount: "robot-main"}
	for _, tc := range []struct {
		name    string
		labels  map[string]string
		owners  []metav1.OwnerReference
		managed bool
		owner   *secrets.Owner
	}{
		{"labels and the account's owner reference", labels, ownerRef("MeshiAccount", "robot-main", account.UID), true, &account},
		{"labels without owner references", labels, nil, true, &secrets.Owner{Kind: "MeshiAccount", Namespace: teamNS, Name: "robot-main"}},
		{"no labels", nil, ownerRef("MeshiAccount", "robot-main", account.UID), false, nil},
		{"managed-by of another tool", map[string]string{v1alpha1.LabelManagedBy: "helm", v1alpha1.LabelAccount: "robot-main"}, nil, false, nil},
		{"no account label", map[string]string{v1alpha1.LabelManagedBy: "meshi"}, nil, false, nil},
		{"the account label names another account", map[string]string{v1alpha1.LabelManagedBy: "meshi", v1alpha1.LabelAccount: "robot-other"}, nil, false,
			&secrets.Owner{Kind: "MeshiAccount", Namespace: teamNS, Name: "robot-other"}},
		{"the owner reference has another UID", labels, ownerRef("MeshiAccount", "robot-main", "other-uid"), false,
			&secrets.Owner{Kind: "MeshiAccount", Namespace: teamNS, Name: "robot-main", UID: "other-uid"}},
		{"the owner reference names another account", labels, ownerRef("MeshiAccount", "robot-other", account.UID), false,
			&secrets.Owner{Kind: "MeshiAccount", Namespace: teamNS, Name: "robot-other", UID: account.UID}},
		{"another object owns it", labels, []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "x", UID: "cm"}}, false,
			&secrets.Owner{Kind: "MeshiAccount", Namespace: teamNS, Name: "robot-main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFake(t, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: teamNS, Name: "creds", Labels: tc.labels, OwnerReferences: tc.owners},
				Data:       data,
			})
			s := newStore(t, c, sysNS, logr.Discard())
			m, err := s.Head(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(m.Owner) != fmt.Sprint(tc.owner) {
				t.Errorf("Meta.Owner: %+v, want %+v", m.Owner, tc.owner)
			}
			_, err = s.Update(ctx, ref, map[string][]byte{"token": []byte("x")}, account, "")
			if tc.managed && err != nil {
				t.Errorf("Update: %v", err)
			}
			if !tc.managed {
				wantCause(t, "Update", err, secrets.ErrNotManaged)
				wantCause(t, "Destroy", s.Destroy(ctx, ref, account), secrets.ErrNotManaged)
				wantCause(t, "Delete", s.Delete(ctx, ref, account, m.Version), secrets.ErrNotManaged)
			}
		})
	}
}

// TestBindAfterMove: an account created again (a move, a restore) has a
// new UID; its Secret refuses it until Bind records it.
func TestBindAfterMove(t *testing.T) {
	ctx := t.Context()
	c := newFake(t)
	s := newStore(t, c, sysNS, logr.Discard())
	ref := secrets.Ref{Backend: secrets.Kubernetes, Namespace: teamNS, Name: "creds"}
	m, err := s.Create(ctx, ref, data, account)
	if err != nil {
		t.Fatal(err)
	}
	moved := account
	moved.UID = "1d0e3f4a-0000-4000-8000-000000000002"
	_, err = s.Update(ctx, ref, data, moved, m.Version)
	wantCause(t, "Update by the account with its new UID", err, secrets.ErrNotManaged)
	if err := s.Bind(ctx, ref, moved); err != nil {
		t.Fatal(err)
	}
	sec := getSecret(t, c, teamNS, "creds")
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != moved.UID {
		t.Errorf("owners after Bind: %+v", sec.OwnerReferences)
	}
	if _, err := s.Update(ctx, ref, data, moved, ""); err != nil {
		t.Errorf("Update after Bind: %v", err)
	}
	_, err = s.Update(ctx, ref, data, account, "")
	wantCause(t, "Update by the old UID after Bind", err, secrets.ErrNotManaged)

	// The same for a user's credentials.
	userRef := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem(userUID))
	if _, err := s.Create(ctx, userRef, data, alice); err != nil {
		t.Fatal(err)
	}
	restored := secrets.UserOwner(sysNS, "alice", "1d0e3f4a-0000-4000-8000-0000000000a2")
	if err := s.Bind(ctx, userRef, restored); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Head(ctx, userRef); err != nil || m.Owner == nil || *m.Owner != restored {
		t.Errorf("Head after Bind: %+v, %v", m.Owner, err)
	}
	if err := s.Bind(ctx, secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring), secrets.Owner{Kind: secrets.OwnerKindSystem, Name: "auth", UID: "u"}); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Bind of a missing keyring: %v", err)
	}
}

// TestDeletePreconditions: Delete and Destroy send the UID and the
// version as preconditions of the DELETE.
func TestDeletePreconditions(t *testing.T) {
	ctx := t.Context()
	base := newFake(t)
	var got []client.Preconditions
	c := interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			var o client.DeleteOptions
			o.ApplyOptions(opts)
			if o.Preconditions != nil {
				got = append(got, client.Preconditions(*o.Preconditions))
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	s := newStore(t, c, sysNS, logr.Discard())
	ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemBootstrap)
	for _, destroy := range []bool{false, true} {
		m, err := s.Create(ctx, ref, data, secrets.AuthOwner)
		if err != nil {
			t.Fatal(err)
		}
		sec := getSecret(t, base, sysNS, ref.Name)
		got = nil
		if destroy {
			err = s.Destroy(ctx, ref, secrets.AuthOwner)
		} else {
			err = s.Delete(ctx, ref, secrets.AuthOwner, m.Version)
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].UID == nil || *got[0].UID != sec.UID || got[0].ResourceVersion == nil || *got[0].ResourceVersion != m.Version {
			t.Errorf("destroy %v: preconditions %+v, want UID %s and version %s", destroy, got, sec.UID, m.Version)
		}
	}
}

// TestErrors maps the API server's answers and the transport's errors to
// the causes of package secrets, and the state Status reports.
func TestErrors(t *testing.T) {
	ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)
	invalid := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "meshi-auth-keyring", field.ErrorList{
		field.Invalid(field.NewPath("data", "keys"), string(data["token"]), "the value quoted back"),
	})
	internal := apierrors.NewInternalError(fmt.Errorf("storage failed for %s", data["token"]))
	for _, tc := range []struct {
		name  string
		err   error
		cause error
		state string
	}{
		{"forbidden", apierrors.NewForbidden(secretsGR, ref.Name, errors.New("no rights")), secrets.ErrForbidden, secrets.StateAvailable},
		{"unauthorized", apierrors.NewUnauthorized("token expired"), secrets.ErrAuth, secrets.StateAuthFailed},
		{"invalid", invalid, secrets.ErrInvalid, secrets.StateAvailable},
		{"bad request", apierrors.NewBadRequest("bad"), secrets.ErrInvalid, secrets.StateAvailable},
		{"service unavailable", apierrors.NewServiceUnavailable("etcd"), secrets.ErrUnavailable, secrets.StateUnavailable},
		{"too many requests", apierrors.NewTooManyRequests("slow down", 1), secrets.ErrUnavailable, secrets.StateUnavailable},
		{"timeout", apierrors.NewTimeoutError("slow", 1), secrets.ErrUnavailable, secrets.StateUnavailable},
		{"internal error", internal, secrets.ErrUnavailable, secrets.StateUnavailable},
		{"connection refused", refused, secrets.ErrUnavailable, secrets.StateUnavailable},
		{"conflict", apierrors.NewConflict(secretsGR, ref.Name, errors.New("changed")), secrets.ErrConflict, secrets.StateAvailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			base := newFake(t)
			ok := newStore(t, base, sysNS, logr.Discard())
			if _, err := ok.Create(ctx, ref, data, secrets.AuthOwner); err != nil {
				t.Fatal(err)
			}
			var fail atomic.Bool
			fail.Store(true)
			c := interceptor.NewClient(base, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if fail.Load() {
						return tc.err
					}
					return c.Get(ctx, key, obj, opts...)
				},
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					return tc.err
				},
			})
			s := newStore(t, c, sysNS, logr.Discard())
			_, _, err := s.Get(ctx, ref, "")
			wantCause(t, "Get", err, tc.cause)
			if st := s.Status()[0]; st.State != tc.state || st.Backend != secrets.Kubernetes {
				t.Errorf("Status after Get: %+v, want %s", st, tc.state)
			}
			fail.Store(false)
			_, err = s.Update(ctx, ref, data, secrets.AuthOwner, "")
			if !errors.Is(err, tc.cause) {
				t.Errorf("Update: %v, want %v", err, tc.cause)
			}
			for _, e := range []error{err} {
				if e != nil && strings.Contains(e.Error(), string(data["token"])) {
					t.Errorf("Update's error holds the value: %v", e)
				}
			}
			if tc.state == secrets.StateAvailable {
				return
			}
			// A GET that is answered makes the store available again.
			if _, err := s.Head(ctx, ref); err != nil {
				t.Fatal(err)
			}
			if st := s.Status()[0]; st.State != secrets.StateAvailable || st.Message != "" {
				t.Errorf("Status after an answer: %+v", st)
			}
		})
	}

	// A caller that gives up says nothing about the API server.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := interceptor.NewClient(newFake(t), interceptor.Funcs{
		Get: func(ctx context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
			return ctx.Err()
		},
	})
	s := newStore(t, c, sysNS, logr.Discard())
	_, err := s.Head(ctx, ref)
	if !errors.Is(err, secrets.ErrUnavailable) || !errors.Is(err, context.Canceled) {
		t.Errorf("Head with a cancelled context: %v", err)
	}
	if st := s.Status()[0]; st.State != secrets.StateAvailable {
		t.Errorf("Status after a cancelled call: %+v", st)
	}
}

func TestLocationAndOwners(t *testing.T) {
	ctx := t.Context()
	c := newFake(t)
	s := newStore(t, c, sysNS, logr.Discard())
	_, _, err := s.Get(ctx, secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring), "")
	var se *secrets.Error
	if !errors.As(err, &se) || se.Location != "secret meshi-system/meshi-auth-keyring" ||
		err.Error() != "secrets: get secret meshi-system/meshi-auth-keyring: not found" {
		t.Errorf("error of a missing keyring: %v", err)
	}
	m, err := s.Create(ctx, secrets.Ref{Backend: secrets.Kubernetes, Namespace: teamNS, Name: "creds"}, data, account)
	if err != nil || m.Location != "secret team-a/creds" {
		t.Errorf("Create: %+v, %v", m, err)
	}

	userRef := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem(userUID))
	for _, o := range []secrets.Owner{
		secrets.UserOwner("team-a", "alice", userUID),
		secrets.UserOwner(sysNS, "alice", ""),
		{Kind: secrets.OwnerKindSystem, Name: "vault"},
		{Kind: kstore.OwnerKindAccount, Name: "robot-main", UID: "u"},
	} {
		_, err := s.Create(ctx, userRef, data, o)
		wantCause(t, fmt.Sprintf("Create of a user's credentials for %+v", o), err, secrets.ErrInvalid)
	}
	_, err = s.Create(ctx, secrets.Ref{Backend: secrets.Kubernetes, Namespace: teamNS, Name: "x"}, data, secrets.Owner{Kind: kstore.OwnerKindAccount, Namespace: "team-b", Name: "robot-main"})
	wantCause(t, "Create of an account's Secret for an owner in another namespace", err, secrets.ErrInvalid)

	// An owner given without its namespace is taken in the Secret's.
	userOwner := alice
	userOwner.Namespace = ""
	m, err = s.Create(ctx, userRef, data, userOwner)
	if err != nil || m.Owner == nil || *m.Owner != alice {
		t.Errorf("Create of a user's credentials without the owner's namespace: %+v, %v", m.Owner, err)
	}
}

func wantCause(t *testing.T, what string, err, cause error) {
	t.Helper()
	if !errors.Is(err, cause) {
		t.Errorf("%s: %v, want %v", what, err, cause)
	}
	var se *secrets.Error
	if err != nil && !errors.As(err, &se) {
		t.Errorf("%s: %T is not a *secrets.Error", what, err)
	}
}
