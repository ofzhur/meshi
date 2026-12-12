// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

// TestAgainstAPIServer runs the store against a real kube-apiserver
// (KUBEBUILDER_ASSETS, e.g. bin/k8s/1.34.1) with meshi's CRDs: the
// records pass the CRD's validation, the status writes reach the status
// subresource, and the holder index works in a controller-runtime cache.
// It is skipped with -short or without KUBEBUILDER_ASSETS.
func TestAgainstAPIServer(t *testing.T) {
	if testing.Short() {
		t.Skip("envtest does not run with -short")
	}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set: envtest needs kube-apiserver and etcd")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	scheme := newScheme(t)
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = testEnv.Stop() }()

	direct, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	if err := direct.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	informers, err := cache.New(cfg, cache.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	if err := AddIndexes(ctx, informers); err != nil {
		t.Fatal(err)
	}
	go func() { _ = informers.Start(ctx) }()
	cached, err := client.New(cfg, client.Options{Scheme: scheme, Cache: &client.CacheOptions{Reader: informers}})
	if err != nil {
		t.Fatal(err)
	}

	ring := keyring.New(keyring.Options{Store: memory.New(secrets.Kubernetes)})
	if err := ring.Load(ctx); err != nil {
		t.Fatal(err)
	}
	tokens := &tokenSource{tokens: map[authz.Role]string{authz.RoleAdmin: adminToken}}
	rec := &audit.MemoryRecorder{}
	store := NewStore(Options{
		Namespace: ns, Client: cached, APIReader: direct, Keys: ring,
		Tokens:   token.NewStore(token.Options{Source: tokens, CheckInterval: time.Nanosecond}),
		Recorder: rec,
	})

	eventually := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: not within 20 s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	alice := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Name: "alice", Namespace: ns},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal, DisplayName: "Alice"},
	}
	if err := direct.Create(ctx, alice); err != nil {
		t.Fatal(err)
	}
	alice.Status = authv1alpha1.MeshiUserStatus{State: authv1alpha1.UserActive, CredentialGeneration: 1}
	if err := direct.Status().Update(ctx, alice); err != nil {
		t.Fatal(err)
	}

	// A user's session, with groups, an address and a provider: the CRD
	// accepts the record.
	sess, c, err := store.Create(ctx, NewSession{
		User: alice, Method: authv1alpha1.MethodOIDC, Provider: "corp", Groups: []string{"team-a"}, MFA: true,
		Origin: token.Origin{Address: "2001:db8::7"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// The API server set the creation time.
	stored := &authv1alpha1.MeshiSession{}
	if err := direct.Get(ctx, client.ObjectKey{Namespace: ns, Name: c.Name}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.CreationTimestamp.IsZero() || stored.Spec.MAC != sess.Record.Spec.MAC {
		t.Fatalf("stored record %+v", stored.ObjectMeta)
	}
	// It holds at once (live read), and from the cache once it shows it.
	got, err := store.Check(ctx, c.Value(), CheckOptions{})
	wantValid(t, got, err)
	eventually("the cache shows the session", func() bool {
		s, err := store.Check(ctx, c.Value(), CheckOptions{Cached: true})
		return err == nil && s != nil
	})

	// The spec is immutable.
	changed := stored.DeepCopy()
	changed.Spec.MFA = false
	if err := direct.Update(ctx, changed); err == nil {
		t.Error("the API server accepted a change of a session's spec")
	}

	// Activity reaches the status subresource and reads back with its MAC.
	got.LastActivity = got.LastActivity.Add(-time.Minute)
	if err := store.Touch(ctx, got); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	if err := direct.Get(ctx, client.ObjectKey{Namespace: ns, Name: c.Name}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status.LastActivityAt == nil || stored.Status.ActivityMAC == "" {
		t.Fatalf("status %+v", stored.Status)
	}
	other := NewStore(Options{Namespace: ns, Client: cached, Keys: ring})
	if last, _ := other.Activity(ctx, stored); !last.Equal(stored.Status.LastActivityAt.Time) {
		t.Errorf("another replica does not trust the activity: %s", last)
	}

	// A test sign-in's result, and its removal.
	result := &authv1alpha1.ProviderTestResult{At: metav1.Now(), Provider: "corp", Passed: true, Subject: "sub-1", Groups: []string{"g"}}
	if err := store.SetLastTest(ctx, c.Name, result); err != nil {
		t.Fatalf("SetLastTest: %v", err)
	}
	if err := direct.Get(ctx, client.ObjectKey{Namespace: ns, Name: c.Name}, stored); err != nil {
		t.Fatal(err)
	}
	if lt := store.LastTest(stored); lt == nil || lt.Subject != "sub-1" {
		t.Fatalf("LastTest = %+v", lt)
	}
	if err := store.patchStatus(ctx, c.Name, map[string]any{"lastTest": nil}); err != nil {
		t.Fatal(err)
	}

	// A token session, and the holder index in the cache.
	_, tc, err := store.Create(ctx, NewSession{TokenRole: authz.RoleAdmin, Token: adminToken, Method: authv1alpha1.MethodToken})
	if err != nil {
		t.Fatalf("Create a token session: %v", err)
	}
	if _, err := store.Check(ctx, tc.Value(), CheckOptions{}); err != nil {
		t.Fatalf("Check a token session: %v", err)
	}
	_, c2, err := store.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodLocal})
	if err != nil {
		t.Fatal(err)
	}
	eventually("the index lists alice's sessions", func() bool {
		l, err := store.UserSessions(ctx, alice.UID)
		return err == nil && len(l) == 2
	})
	if l, err := store.TokenSessions(ctx, authz.RoleAdmin); err != nil || len(l) != 1 || l[0].Name != tc.Name {
		t.Errorf("TokenSessions = %v, %v", l, err)
	}

	// The token changes; the leader's clean-up ends that session.
	tokens.set(authz.RoleAdmin, adminToken+"-rotated")
	if n, err := store.Cleanup(0).Run(ctx); err != nil || n != 1 {
		t.Errorf("Cleanup = %d, %v", n, err)
	}

	// Disabling a user ends their sessions.
	n, err := store.EndUser(ctx, alice.UID, authz.ReasonUserDisabled, audit.SystemActor("users"), token.Origin{})
	if err != nil || n != 2 {
		t.Fatalf("EndUser = %d, %v", n, err)
	}
	eventually("the cache drops the sessions", func() bool {
		_, err1 := store.Check(ctx, c.Value(), CheckOptions{Cached: true})
		_, err2 := store.Check(ctx, c2.Value(), CheckOptions{Cached: true})
		return err1 != nil && err2 != nil
	})
	_, err = store.Check(ctx, c.Value(), CheckOptions{})
	wantEnded(t, err, authz.ReasonRevoked)
	if ended := rec.Named(audit.SessionEnded); len(ended) != 3 {
		t.Errorf("%d session.ended events, want 3", len(ended))
	}
}
