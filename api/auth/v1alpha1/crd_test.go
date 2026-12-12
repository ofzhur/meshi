// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

// The CRDs' schemas and rules, on a real API server (envtest:
// KUBEBUILDER_ASSETS, e.g. bin/k8s/1.34.1); skipped without one.

// crdClient starts an API server with meshi's CRDs for one test, and
// returns a client and a fresh namespace.
func crdClient(t *testing.T) (client.Client, string) {
	t.Helper()
	switch {
	case testing.Short():
		t.Skip("envtest does not run with -short")
	case os.Getenv("KUBEBUILDER_ASSETS") == "":
		t.Skip("KUBEBUILDER_ASSETS is not set: this test needs kube-apiserver and etcd (make test sets it to bin/k8s/<version>)")
	}
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "bases")},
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
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-system-"}}
	if err := c.Create(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	return c, ns.Name
}

func localUser(ns, name string) *authv1alpha1.MeshiUser {
	return &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: authv1alpha1.MeshiUserSpec{
			Type:        authv1alpha1.UserLocal,
			DisplayName: "Alice Example",
			Email:       "alice@example.com",
		},
	}
}

func externalUser(ns, name string) *authv1alpha1.MeshiUser {
	return &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: authv1alpha1.MeshiUserSpec{
			Type:        authv1alpha1.UserExternal,
			DisplayName: "Bob Example",
			External: &authv1alpha1.ExternalIdentity{
				Provider: "corp",
				Subject:  "5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d/1b2c3d4e-0000-4000-8000-000000000001",
			},
		},
	}
}

func binding(ns, name, role string, namespaces []string, subjects ...authv1alpha1.Subject) *authv1alpha1.MeshiRoleBinding {
	return &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role:       role,
			Namespaces: namespaces,
			Subjects:   subjects,
		},
	}
}

var (
	userAlice = authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: "alice"}
	groupOps  = authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "corp", Name: "5f2e7a10-3c4b-4d5e-8f60-718293a4b5c6"}
)

func userSession(ns, name string) *authv1alpha1.MeshiSession {
	now := metav1.NewTime(time.Date(2026, 12, 12, 9, 14, 3, 0, time.UTC))
	return &authv1alpha1.MeshiSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: authv1alpha1.MeshiSessionSpec{
			Kind:                 authv1alpha1.SessionUser,
			User:                 &authv1alpha1.UserRef{Name: "alice", UID: "9a0c3e2b-4d5f-4a6b-8c7d-0e1f2a3b4c5d"},
			Method:               authv1alpha1.MethodLocal,
			MFA:                  true,
			AuthTime:             now,
			ExpiresAt:            metav1.NewTime(now.Add(8 * time.Hour)),
			IdleTimeout:          metav1.Duration{Duration: 15 * time.Minute},
			CredentialGeneration: 3,
			Verifier:             "3q2+7wAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			KeyID:                "k-01jdx0f8m3q6c2y9v7t5r1n4bz",
			MAC:                  "fJm2AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			Address:              "203.0.113.7",
		},
	}
}

func tokenSession(ns, name string) *authv1alpha1.MeshiSession {
	s := userSession(ns, name)
	s.Spec.Kind = authv1alpha1.SessionToken
	s.Spec.User = nil
	s.Spec.TokenRole = "viewer"
	s.Spec.TokenFingerprint = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	s.Spec.Method = authv1alpha1.MethodToken
	s.Spec.MFA = false
	return s
}

func TestAuthCRDs(t *testing.T) {
	c, ns := crdClient(t)
	ctx := context.Background()
	create := func(obj client.Object) error { return c.Create(ctx, obj) }
	dryRun := func(obj client.Object) error { return c.Create(ctx, obj, client.DryRunAll) }
	refused := func(what string, err error, want string) {
		t.Helper()
		switch {
		case err == nil:
			t.Errorf("%s: accepted", what)
		case want != "" && !strings.Contains(err.Error(), want):
			t.Errorf("%s: refused for another reason: %v", what, err)
		}
	}

	t.Run("users", func(t *testing.T) {
		alice := localUser(ns, "alice")
		if err := create(alice); err != nil {
			t.Fatalf("local user refused: %v", err)
		}
		bob := externalUser(ns, "corp-bob-example-com")
		bob.Spec.External.Email = "bob@example.com"
		if err := create(bob); err != nil {
			t.Fatalf("external user refused: %v", err)
		}

		u := externalUser(ns, "no-external")
		u.Spec.External = nil
		refused("External without external", dryRun(u), "external is set for External users only")
		u = localUser(ns, "local-with-external")
		u.Spec.External = externalUser(ns, "x").Spec.External
		refused("Local with external", dryRun(u), "external is set for External users only")
		u = localUser(ns, "bad-type")
		u.Spec.Type = "Robot"
		refused("unknown type", dryRun(u), "spec.type")
		u = externalUser(ns, "bad-provider")
		u.Spec.External.Provider = "Corp_IdP"
		refused("provider not a DNS label", dryRun(u), "spec.external.provider")

		changed := bob.DeepCopy()
		changed.Spec.External.Subject = "5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d/ffffffff-0000-4000-8000-000000000001"
		refused("a change to external.subject", c.Update(ctx, changed), "external is immutable")
		changed = bob.DeepCopy()
		changed.Spec.External.Email = "mallory@example.com"
		refused("a change to external.email", c.Update(ctx, changed), "external is immutable")
		changed = bob.DeepCopy()
		changed.Spec.Type = authv1alpha1.UserLocal
		changed.Spec.External = nil
		refused("External made Local", c.Update(ctx, changed), "type is immutable")
		changed = alice.DeepCopy()
		changed.Spec.Type = authv1alpha1.UserExternal
		changed.Spec.External = externalUser(ns, "x").Spec.External
		refused("Local made External", c.Update(ctx, changed), "type is immutable")

		// What may change: the display name, disabled; and the status.
		changed = bob.DeepCopy()
		changed.Spec.DisplayName = "Bob B. Example"
		changed.Spec.Disabled = true
		if err := c.Update(ctx, changed); err != nil {
			t.Errorf("display name and disabled refused: %v", err)
		}
		now := metav1.NewTime(time.Date(2026, 12, 12, 9, 14, 3, 0, time.UTC))
		alice.Status = authv1alpha1.MeshiUserStatus{
			State:                authv1alpha1.UserActive,
			Access:               "admin(*), user-admin(*)",
			LastSignIn:           &authv1alpha1.SignInRecord{Time: now, Method: authv1alpha1.MethodLocal, Address: "203.0.113.7"},
			Password:             &authv1alpha1.PasswordStatus{ChangedAt: &now},
			MFA:                  &authv1alpha1.MFAStatus{TOTP: true, EnrolledAt: &now, LastStep: 58349211, RecoveryCodesLeft: 9},
			CredentialGeneration: 3,
			ObservedResetID:      "2026-12-12-1",
		}
		if err := c.Status().Update(ctx, alice); err != nil {
			t.Errorf("user status refused: %v", err)
		}
		alice.Status.State = "Sleeping"
		refused("unknown state", c.Status().Update(ctx, alice), "status.state")
	})

	t.Run("bindings", func(t *testing.T) {
		for _, b := range []*authv1alpha1.MeshiRoleBinding{
			binding(ns, "team-a-operators", authv1alpha1.RoleOperator, []string{"team-a", "team-b"}, groupOps, userAlice),
			binding(ns, "platform-admins", authv1alpha1.RoleUserAdmin, []string{authv1alpha1.AllNamespaces}, groupOps),
			binding(ns, "viewers", authv1alpha1.RoleViewer, []string{"*"},
				authv1alpha1.Subject{Kind: authv1alpha1.SubjectEmail, Provider: "google", Name: "carol@example.com"},
				authv1alpha1.Subject{Kind: authv1alpha1.SubjectSubject, Provider: "github", Name: "583231"},
				authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "github", Name: "example/platform"},
				authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "keycloak", Name: "/meshi-users"}),
		} {
			b.Spec.Description = "Team A runs its own hosts."
			exp := metav1.NewTime(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC))
			b.Spec.ExpiresAt = &exp
			if err := create(b); err != nil {
				t.Errorf("binding %s refused: %v", b.Name, err)
			}
		}

		refused("user-admin with a namespace list",
			dryRun(binding(ns, "x", authv1alpha1.RoleUserAdmin, []string{"team-a"}, userAlice)), "user-admin applies to all namespaces")
		refused("user-admin with * and a name",
			dryRun(binding(ns, "x", authv1alpha1.RoleUserAdmin, []string{"*", "team-a"}, userAlice)), "")
		refused("* with a name",
			dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"*", "team-a"}, userAlice)), `"*" stands alone`)
		refused("Group without provider",
			dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"team-a"}, authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Name: "ops"})),
			"provider is set for Group, Email and Subject")
		refused("Email without provider",
			dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"team-a"}, authv1alpha1.Subject{Kind: authv1alpha1.SubjectEmail, Name: "a@example.com"})),
			"provider is set for Group, Email and Subject")
		refused("User with provider",
			dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"team-a"}, authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Provider: "corp", Name: "alice"})),
			"provider is set for Group, Email and Subject")
		refused("unknown role", dryRun(binding(ns, "x", "owner", []string{"team-a"}, userAlice)), "spec.role")
		refused("unknown subject kind",
			dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"team-a"}, authv1alpha1.Subject{Kind: "ServiceAccount", Name: "a"})), "kind")
		refused("no namespaces", dryRun(binding(ns, "x", authv1alpha1.RoleViewer, nil, userAlice)), "namespaces")
		refused("no subjects", dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"team-a"})), "subjects")
		refused("a namespace that is no DNS label", dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"Team_A"}, userAlice)), "namespaces")
		refused("a namespace twice", dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"team-a", "team-a"}, userAlice)), "Duplicate")
		refused("an empty subject name",
			dryRun(binding(ns, "x", authv1alpha1.RoleViewer, []string{"team-a"}, authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser})), "name")
	})

	t.Run("sessions", func(t *testing.T) {
		s := userSession(ns, "s-01jf3k9w2q8x7ah4m6bdt5r0zc")
		if err := create(s); err != nil {
			t.Fatalf("user session refused: %v", err)
		}
		if err := create(tokenSession(ns, "s-01jf3k9w2q8x7ah4m6bdt5r0zd")); err != nil {
			t.Fatalf("token session refused: %v", err)
		}
		gh := userSession(ns, "s-01jf3k9w2q8x7ah4m6bdt5r0ze")
		gh.Spec.Method = authv1alpha1.MethodGitHub
		gh.Spec.Provider = "github"
		gh.Spec.Groups = []string{"example", "example/platform"}
		if err := create(gh); err != nil {
			t.Fatalf("provider session refused: %v", err)
		}

		// Activity and test results go into the status.
		at := metav1.NewTime(s.Spec.AuthTime.Add(10 * time.Minute))
		s.Status = authv1alpha1.MeshiSessionStatus{
			LastActivityAt: &at,
			ActivityMAC:    "9xQ1AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			LastTest: &authv1alpha1.ProviderTestResult{
				At: at, Provider: "corp", Passed: true, Subject: "x/y", GroupsTotal: 2, Groups: []string{"a", "b"},
				AMR:         []string{"pwd", "mfa"},
				Checks:      []authv1alpha1.TestCheck{{Name: "issuer", Passed: true}},
				Matches:     []string{"team-a-operators"},
				Permissions: map[string][]string{"team-a": {"inventory.read", "hosts.operate"}},
			},
		}
		if err := c.Status().Update(ctx, s); err != nil {
			t.Fatalf("session status refused: %v", err)
		}

		// Any change of the spec is refused.
		for what, mutate := range map[string]func(*authv1alpha1.MeshiSessionSpec){
			"mac":         func(sp *authv1alpha1.MeshiSessionSpec) { sp.MAC = "forged" },
			"expiresAt":   func(sp *authv1alpha1.MeshiSessionSpec) { sp.ExpiresAt = metav1.NewTime(sp.ExpiresAt.Add(time.Hour)) },
			"groups":      func(sp *authv1alpha1.MeshiSessionSpec) { sp.Groups = []string{"admins"} },
			"mfa":         func(sp *authv1alpha1.MeshiSessionSpec) { sp.MFA = false },
			"user":        func(sp *authv1alpha1.MeshiSessionSpec) { sp.User = &authv1alpha1.UserRef{Name: "mallory", UID: "1"} },
			"idleTimeout": func(sp *authv1alpha1.MeshiSessionSpec) { sp.IdleTimeout = metav1.Duration{Duration: time.Hour} },
		} {
			var cur authv1alpha1.MeshiSession
			if err := c.Get(ctx, client.ObjectKeyFromObject(s), &cur); err != nil {
				t.Fatal(err)
			}
			mutate(&cur.Spec)
			refused("a change of the session's "+what, c.Update(ctx, &cur), "a session is immutable")
		}

		x := userSession(ns, "x")
		x.Spec.User = nil
		refused("User session without user", dryRun(x), "user is set for User sessions")
		x = userSession(ns, "x")
		x.Spec.TokenRole = "admin"
		refused("User session with tokenRole", dryRun(x), "user is set for User sessions")
		x = tokenSession(ns, "x")
		x.Spec.TokenRole = ""
		refused("Token session without tokenRole", dryRun(x), "user is set for User sessions")
		x = tokenSession(ns, "x")
		x.Spec.Method = authv1alpha1.MethodLocal
		refused("Token session with method local", dryRun(x), "have method token")
		x = userSession(ns, "x")
		x.Spec.Method = authv1alpha1.MethodToken
		refused("User session with method token", dryRun(x), "have method token")
		x = tokenSession(ns, "x")
		x.Spec.TokenRole = "user-admin"
		refused("Token session of user-admin", dryRun(x), "tokenRole")
		x = userSession(ns, "x")
		x.Spec.Verifier = ""
		refused("no verifier", dryRun(x), "verifier")
	})

	// The largest session the schema takes: its rules stay within the
	// API server's cost budget, on create and on a status update.
	t.Run("largest session", func(t *testing.T) {
		s := userSession(ns, "s-01jf3k9w2q8x7ah4m6bdt5r0zf")
		s.Spec.Method = authv1alpha1.MethodOIDC
		s.Spec.Provider = "corp"
		for i := range 1000 {
			s.Spec.Groups = append(s.Spec.Groups, fmt.Sprintf("%04d-%s", i, strings.Repeat("g", 507)))
		}
		if err := create(s); err != nil {
			t.Fatalf("a session with 1,000 groups of 512 characters refused: %v", err)
		}
		at := metav1.NewTime(s.Spec.AuthTime.Add(time.Minute))
		s.Status.LastActivityAt = &at
		if err := c.Status().Update(ctx, s); err != nil {
			t.Fatalf("status of the largest session refused: %v", err)
		}
		s.Spec.Groups = s.Spec.Groups[:999]
		refused("a change of the largest session's groups", c.Update(ctx, s), "a session is immutable")
		s = userSession(ns, "x")
		s.Spec.Groups = make([]string, 1001)
		for i := range s.Spec.Groups {
			s.Spec.Groups[i] = "g"
		}
		refused("1,001 groups", dryRun(s), "groups")
	})
}

func TestParseCredentialReset(t *testing.T) {
	r, err := authv1alpha1.ParseCredentialReset(`{"id":"2026-12-12-1","mfa":true,"reason":"lost phone, ticket 123"}`)
	if err != nil {
		t.Fatal(err)
	}
	if *r != (authv1alpha1.CredentialReset{ID: "2026-12-12-1", MFA: true, Reason: "lost phone, ticket 123"}) {
		t.Errorf("parsed %+v", r)
	}
	if again, err := authv1alpha1.ParseCredentialReset(r.String()); err != nil || *again != *r {
		t.Errorf("String does not parse back: %v, %+v", err, again)
	}
	for _, v := range []string{
		``,
		`{}`,
		`{"reason":"lost phone"}`,
		`{"id":"1","reason":"no"}`,
		`{"id":"1","reason":"` + strings.Repeat("x", 501) + `"}`,
		`{"id":"` + strings.Repeat("1", 129) + `","reason":"lost phone"}`,
		`{"id":"1","resetMFA":true,"reason":"lost phone"}`,
		`{"id":"1","reason":"lost phone"}{"id":"2"}`,
		`["id"]`,
	} {
		if _, err := authv1alpha1.ParseCredentialReset(v); err == nil {
			t.Errorf("ParseCredentialReset(%q) accepted", v)
		}
	}
	// Reasons count characters, not bytes.
	if _, err := authv1alpha1.ParseCredentialReset(`{"id":"1","reason":"` + strings.Repeat("ü", 500) + `"}`); err != nil {
		t.Errorf("500 characters refused: %v", err)
	}
}
