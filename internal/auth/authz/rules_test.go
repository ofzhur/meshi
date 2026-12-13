// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

func binding(name string, role Role, namespaces []string, subjects ...authv1alpha1.Subject) *Binding {
	return &Binding{Name: name, Role: role, Namespaces: namespaces, Subjects: subjects, Source: SourceRoleBinding}
}

func meshiUser(name string) authv1alpha1.MeshiUser {
	return authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: systemNS, UID: types.UID("uid-" + name)},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
	}
}

func externalUser(name, provider, sub, mail string) authv1alpha1.MeshiUser {
	u := meshiUser(name)
	u.Spec.Type = authv1alpha1.UserExternal
	u.Spec.External = &authv1alpha1.ExternalIdentity{Provider: provider, Subject: sub, Email: mail}
	return u
}

// withGrants is a principal with its grants from s.
func withGrants(s *Snapshot, p *Principal) *Principal {
	p.SetGrants(s.Grants(p, t0))
	return p
}

// wantRule checks err against a status and a code ("" for no error).
func wantRule(t *testing.T, what string, err error, status int, code string) *RuleError {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
		return nil
	}
	var re *RuleError
	var ae *AuthError
	if !errors.As(err, &re) || !errors.As(err, &ae) {
		t.Errorf("%s: %v, want %d %s", what, err, status, code)
		return nil
	}
	if ae.Status != status || ae.Code != code {
		t.Errorf("%s: %d %s (%s), want %d %s", what, ae.Status, ae.Code, ae.Message, status, code)
	}
	return re
}

func TestValidateBinding(t *testing.T) {
	ok := func() *Binding {
		return binding("team-a-ops", RoleOperator, []string{"team-a", "team-b"},
			userSubject("alice"), subject(authv1alpha1.SubjectGroup, "corp", "ops"),
			subject(authv1alpha1.SubjectEmail, "google", "a@example.com"), subject(authv1alpha1.SubjectSubject, "github", "123"))
	}
	if err := ValidateBinding(ok()); err != nil {
		t.Fatalf("valid binding refused: %v", err)
	}
	many := make([]string, 257)
	for i := range many {
		many[i] = "ns-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	for name, change := range map[string]func(b *Binding){
		"empty name":             func(b *Binding) { b.Name = "" },
		"name not DNS":           func(b *Binding) { b.Name = "Team A" },
		"unknown role":           func(b *Binding) { b.Role = "owner" },
		"no namespaces":          func(b *Binding) { b.Namespaces = nil },
		"too many namespaces":    func(b *Binding) { b.Namespaces = many },
		"star with names":        func(b *Binding) { b.Namespaces = []string{"*", "team-a"} },
		"namespace twice":        func(b *Binding) { b.Namespaces = []string{"team-a", "team-a"} },
		"namespace not a label":  func(b *Binding) { b.Namespaces = []string{"Team_A"} },
		"user-admin with names":  func(b *Binding) { b.Role, b.Namespaces = RoleUserAdmin, []string{"team-a"} },
		"no subjects":            func(b *Binding) { b.Subjects = nil },
		"user with provider":     func(b *Binding) { b.Subjects[0].Provider = "corp" },
		"group without provider": func(b *Binding) { b.Subjects[1].Provider = "" },
		"provider not a label":   func(b *Binding) { b.Subjects[1].Provider = "Corp" },
		"provider too long":      func(b *Binding) { b.Subjects[1].Provider = strings.Repeat("p", 33) },
		"unknown kind":           func(b *Binding) { b.Subjects[0].Kind = "Team" },
		"empty subject name":     func(b *Binding) { b.Subjects[2].Name = "" },
		"subject name too long":  func(b *Binding) { b.Subjects[3].Name = strings.Repeat("1", 513) },
		"email without @":        func(b *Binding) { b.Subjects[2].Name = "alice" },
		"user name not a user":   func(b *Binding) { b.Subjects[0].Name = "Alice Smith" },
		"description over 1024":  func(b *Binding) { b.Description = strings.Repeat("d", 1025) },
	} {
		b := ok()
		change(b)
		if err := ValidateBinding(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := ValidateBinding(binding("admins", RoleUserAdmin, []string{"*"}, userSubject("alice"))); err != nil {
		t.Errorf("user-admin in all namespaces refused: %v", err)
	}
}

// accessFixture: mgr holds user-admin and viewer in team-a; root holds
// admin and user-admin everywhere; bob is a viewer in team-a; carol's
// admin binding stays after carol was deleted; dave is an operator in
// team-c by the configuration.
func accessFixture() (*Snapshot, []authv1alpha1.MeshiUser) {
	s := NewSnapshot([]Binding{
		{Name: "config-ops", Role: RoleOperator, Namespaces: []string{"team-c"}, Subjects: []authv1alpha1.Subject{userSubject("dave")}, Source: SourceConfiguration},
		*binding("mgr-admin", RoleUserAdmin, []string{"*"}, userSubject("mgr")),
		*binding("mgr-viewer", RoleViewer, []string{"team-a"}, userSubject("mgr")),
		*binding("root-admin", RoleAdmin, []string{"*"}, userSubject("root")),
		*binding("root-users", RoleUserAdmin, []string{"*"}, userSubject("root")),
		*binding("bob-viewer", RoleViewer, []string{"team-a"}, userSubject("bob")),
		*binding("carol-admin", RoleAdmin, []string{"*"}, userSubject("carol")),
		*binding("corp-group", RoleViewer, []string{"team-a"}, subject(authv1alpha1.SubjectGroup, "corp", "Platform")),
	}, map[string]ProviderRules{"corp": {}})
	users := []authv1alpha1.MeshiUser{meshiUser("mgr"), meshiUser("root"), meshiUser("bob"), meshiUser("dave")}
	return s, users
}

func TestEscalation(t *testing.T) {
	s, users := accessFixture()
	mgr := withGrants(s, localUser("mgr"))
	root := withGrants(s, localUser("root"))
	for _, tc := range []struct {
		name   string
		caller *Principal
		after  *Binding
		code   string
		perm   Permission
		ns     string
	}{
		{"viewer where the caller reads", mgr, binding("b", RoleViewer, []string{"team-a"}, userSubject("bob")), "", "", ""},
		{"viewer elsewhere", mgr, binding("b", RoleViewer, []string{"team-b"}, userSubject("bob")), CodeEscalation, InventoryRead, "team-b"},
		{"viewer everywhere", mgr, binding("b", RoleViewer, []string{"*"}, userSubject("bob")), CodeEscalation, InventoryRead, "*"},
		{"operator where the caller reads", mgr, binding("b", RoleOperator, []string{"team-a"}, userSubject("bob")), CodeEscalation, HostsOperate, "team-a"},
		{"admin by a user-admin without admin", mgr, binding("b", RoleAdmin, []string{"*"}, userSubject("bob")), CodeEscalation, InventoryRead, "*"},
		{"user-admin by a user-admin", mgr, binding("b", RoleUserAdmin, []string{"*"}, userSubject("bob")), "", "", ""},
		{"admin by an admin and user-admin", root, binding("b", RoleAdmin, []string{"*"}, userSubject("bob")), "", "", ""},
		{"admin in one namespace by an admin of all", root, binding("b", RoleAdmin, []string{"team-z"}, userSubject("bob")), "", "", ""},
	} {
		err := s.CheckBindingChange(tc.caller, nil, tc.after, users, t0)
		re := wantRule(t, tc.name, err, http.StatusForbidden, tc.code)
		if re != nil && (re.Permission != tc.perm || re.Namespace != tc.ns) {
			t.Errorf("%s: lacks %s in %s, want %s in %s", tc.name, re.Permission, re.Namespace, tc.perm, tc.ns)
		}
	}
	// An update is checked as the binding would be.
	before := binding("bob-viewer", RoleViewer, []string{"team-a"}, userSubject("bob"))
	after := binding("bob-viewer", RoleViewer, []string{"team-a", "team-b"}, userSubject("bob"))
	wantRule(t, "update to a namespace the caller lacks", s.CheckBindingChange(mgr, before, after, users, t0), http.StatusForbidden, CodeEscalation)
	// ... and as it is: a binding that gives more than the caller holds
	// is not rewritten into one the caller could make.
	carolAdmin := binding("carol-admin", RoleAdmin, []string{"*"}, userSubject("carol"))
	re := wantRule(t, "rewrite an admin binding into a viewer one", s.CheckBindingChange(mgr, carolAdmin,
		binding("carol-admin", RoleViewer, []string{"team-a"}, userSubject("bob")), users, t0), http.StatusForbidden, CodeEscalation)
	if re != nil && (re.Permission != InventoryRead || re.Namespace != AllNamespaces) {
		t.Errorf("rewrite: lacks %s in %s, want inventory.read in *", re.Permission, re.Namespace)
	}
	wantRule(t, "rewrite an admin binding by an admin", s.CheckBindingChange(root, carolAdmin,
		binding("carol-admin", RoleViewer, []string{"team-a"}, userSubject("bob")), users, t0), 0, "")
	// Deleting a binding grants nothing.
	wantRule(t, "delete", s.CheckBindingChange(mgr, binding("carol-admin", RoleAdmin, []string{"*"}, userSubject("carol")), nil, users, t0), 0, "")
}

// TestSecondAccount: a user-admin without admin who makes a second local
// user gains nothing: the new user cannot be bound beyond what the
// user-admin holds, and as user-admin the second account cannot either.
func TestSecondAccount(t *testing.T) {
	s, users := accessFixture()
	mgr := withGrants(s, localUser("mgr"))
	if err := s.CheckUserCreation(mgr, "mgr2", t0); err != nil {
		t.Fatalf("creating a fresh user: %v", err)
	}
	users = append(users, meshiUser("mgr2"))
	wantRule(t, "bind admin to the second account", s.CheckBindingChange(mgr, nil, binding("mgr2-admin", RoleAdmin, []string{"*"}, userSubject("mgr2")), users, t0), http.StatusForbidden, CodeEscalation)
	// user-admin is allowed: the caller holds it. The second account then
	// tries itself.
	second := binding("mgr2-users", RoleUserAdmin, []string{"*"}, userSubject("mgr2"))
	wantRule(t, "bind user-admin to the second account", s.CheckBindingChange(mgr, nil, second, users, t0), 0, "")
	s2 := NewSnapshot(append(s.Bindings(), *second), s.Providers())
	mgr2 := withGrants(s2, localUser("mgr2"))
	wantRule(t, "the second account grants admin to the first", s2.CheckBindingChange(mgr2, nil, binding("mgr-admin2", RoleAdmin, []string{"*"}, userSubject("mgr")), users, t0), http.StatusForbidden, CodeEscalation)
	wantRule(t, "the second account grants itself", s2.CheckBindingChange(mgr2, nil, binding("x", RoleViewer, []string{"team-a"}, userSubject("mgr2")), users, t0), http.StatusForbidden, CodeSelfGrant)
}

// TestRecreatedUser: a user deleted while a binding still names it cannot
// be made again by someone who lacks what the binding gives.
func TestRecreatedUser(t *testing.T) {
	s, _ := accessFixture()
	mgr := withGrants(s, localUser("mgr"))
	re := wantRule(t, "re-create carol (admin)", s.CheckUserCreation(mgr, "carol", t0), http.StatusForbidden, CodeEscalation)
	if re != nil && re.Permission != InventoryRead {
		t.Errorf("lacks %s", re.Permission)
	}
	wantRule(t, "re-create bob (viewer in team-a)", s.CheckUserCreation(mgr, "bob", t0), 0, "")
	wantRule(t, "root re-creates carol", s.CheckUserCreation(withGrants(s, localUser("root")), "carol", t0), 0, "")
	// A configuration binding counts too.
	wantRule(t, "re-create dave (operator in team-c)", s.CheckUserCreation(mgr, "dave", t0), http.StatusForbidden, CodeEscalation)
}

func TestCredentialReset(t *testing.T) {
	s, _ := accessFixture()
	mgr := withGrants(s, localUser("mgr"))
	root := meshiUser("root")
	bob := meshiUser("bob")
	stranger := meshiUser("stranger")
	self := meshiUser("mgr")
	wantRule(t, "reset an admin", s.CheckCredentialReset(mgr, &root, t0), http.StatusForbidden, CodeEscalation)
	wantRule(t, "reset a viewer of team-a", s.CheckCredentialReset(mgr, &bob, t0), 0, "")
	wantRule(t, "reset a user without bindings", s.CheckCredentialReset(mgr, &stranger, t0), 0, "")
	wantRule(t, "reset oneself", s.CheckCredentialReset(mgr, &self, t0), http.StatusForbidden, CodeForbidden)
	wantRule(t, "no target", s.CheckCredentialReset(mgr, nil, t0), http.StatusUnprocessableEntity, codeInvalid)
	// The bootstrap user holds admin through its UID.
	boot := NewSnapshot(append(s.Bindings(), BootstrapBindings("alice", "uid-alice")...), nil)
	alice := meshiUser("alice")
	wantRule(t, "reset the bootstrap user", boot.CheckCredentialReset(withGrants(boot, localUser("mgr")), &alice, t0), http.StatusForbidden, CodeEscalation)
	wantRule(t, "root resets the bootstrap user", boot.CheckCredentialReset(withGrants(boot, localUser("root")), &alice, t0), 0, "")
}

func TestSelfGrant(t *testing.T) {
	s, users := accessFixture()
	// mgr is also a provider user here, with a group, an email and a
	// subject.
	mgr := localUser("mgr")
	mgr.Provider, mgr.Subject, mgr.Email, mgr.Groups = "corp", "sub-mgr", "mgr@example.com", []string{"Platform"}
	mgr = withGrants(s, mgr)
	for _, sub := range []authv1alpha1.Subject{
		userSubject("mgr"),
		subject(authv1alpha1.SubjectGroup, "corp", "Platform"),
		subject(authv1alpha1.SubjectEmail, "corp", "MGR@example.com"),
		subject(authv1alpha1.SubjectSubject, "corp", "sub-mgr"),
	} {
		b := binding("self", RoleViewer, []string{"team-a"}, userSubject("bob"), sub)
		wantRule(t, "create naming "+string(sub.Kind), s.CheckBindingChange(mgr, nil, b, users, t0), http.StatusForbidden, CodeSelfGrant)
		other := binding("self", RoleViewer, []string{"team-a"}, userSubject("bob"))
		wantRule(t, "remove oneself ("+string(sub.Kind)+")", s.CheckBindingChange(mgr, b, other, users, t0), http.StatusForbidden, CodeSelfGrant)
		wantRule(t, "delete naming "+string(sub.Kind), s.CheckBindingChange(mgr, b, nil, users, t0), http.StatusForbidden, CodeSelfGrant)
	}
	// Another provider's group of the same name does not name mgr.
	b := binding("x", RoleViewer, []string{"team-a"}, subject(authv1alpha1.SubjectGroup, "gitlab", "Platform"))
	wantRule(t, "another provider's group", s.CheckBindingChange(mgr, nil, b, users, t0), 0, "")
}

func TestLastUserAdmin(t *testing.T) {
	// mgr holds user-admin through a MeshiRoleBinding to its group, which
	// does not count: who is in a group is known only at sign-in.
	group := subject(authv1alpha1.SubjectGroup, "corp", "admins")
	bobAdmin := binding("bob-users", RoleUserAdmin, []string{"*"}, userSubject("bob"))
	base := []Binding{*binding("group-users", RoleUserAdmin, []string{"*"}, group), *bobAdmin}
	s := NewSnapshot(base, nil)
	mgr := withGrants(s, &Principal{Kind: KindUser, User: "mgr", UserUID: "uid-mgr", Provider: "corp", Groups: []string{"admins"}})
	users := []authv1alpha1.MeshiUser{meshiUser("bob"), externalUser("mgr", "corp", "s-mgr", "")}

	wantRule(t, "delete the last counted user-admin", s.CheckBindingChange(mgr, bobAdmin, nil, users, t0), http.StatusConflict, CodeLastUserAdmin)
	narrowed := binding("bob-users", RoleViewer, []string{"*"}, userSubject("bob"))
	wantRule(t, "change its role", s.CheckBindingChange(mgr, bobAdmin, narrowed, users, t0), http.StatusForbidden, CodeEscalation)
	expiring := *bobAdmin
	past := t0.Add(-time.Minute)
	expiring.ExpiresAt = &past
	wantRule(t, "let it expire", s.CheckBindingChange(mgr, bobAdmin, &expiring, users, t0), http.StatusConflict, CodeLastUserAdmin)

	// Disabling or deleting bob is the same change.
	disabled := []authv1alpha1.MeshiUser{meshiUser("bob"), users[1]}
	disabled[0].Spec.Disabled = true
	wantRule(t, "disable bob", s.CheckUserChange(users, disabled, t0), http.StatusConflict, CodeLastUserAdmin)
	wantRule(t, "delete bob", s.CheckUserChange(users, users[1:], t0), http.StatusConflict, CodeLastUserAdmin)
	deleting := []authv1alpha1.MeshiUser{meshiUser("bob"), users[1]}
	deleting[0].DeletionTimestamp = &metav1.Time{Time: t0}
	wantRule(t, "bob being deleted", s.CheckUserChange(users, deleting, t0), http.StatusConflict, CodeLastUserAdmin)
	wantRule(t, "a change that keeps bob", s.CheckUserChange(users, users, t0), 0, "")

	// Another enabled user-admin, by subject, keeps one.
	carol := externalUser("carol", "corp", "s-carol", "")
	more := append([]authv1alpha1.MeshiUser{carol}, users...)
	s2 := NewSnapshot(append(base, *binding("carol-users", RoleUserAdmin, []string{"*"}, subject(authv1alpha1.SubjectSubject, "corp", "s-carol"))), nil)
	wantRule(t, "delete with carol left", s2.CheckBindingChange(withGrants(s2, mgr), bobAdmin, nil, more, t0), 0, "")

	// By pinned email.
	erin := externalUser("erin", "google", "s-erin", "erin@example.com")
	s3 := NewSnapshot(append(base, *binding("erin-users", RoleUserAdmin, []string{"*"}, subject(authv1alpha1.SubjectEmail, "google", "Erin@example.com"))), nil)
	wantRule(t, "delete with erin left", s3.CheckBindingChange(withGrants(s3, mgr), bobAdmin, nil, append(users, erin), t0), 0, "")

	// A configuration binding to a group counts as present.
	s4 := NewSnapshot(append(base, Binding{Name: "cfg", Role: RoleUserAdmin, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{group}, Source: SourceConfiguration}), nil)
	wantRule(t, "delete with a configuration group binding", s4.CheckBindingChange(withGrants(s4, mgr), bobAdmin, nil, users, t0), 0, "")
	// A configuration binding to a user who does not exist does not.
	s5 := NewSnapshot(append(base, Binding{Name: "cfg", Role: RoleUserAdmin, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{userSubject("ghost")}, Source: SourceConfiguration}), nil)
	wantRule(t, "delete with a configuration binding to nobody", s5.CheckBindingChange(withGrants(s5, mgr), bobAdmin, nil, users, t0), http.StatusConflict, CodeLastUserAdmin)

	// The bootstrap user counts by UID, while enabled.
	s6 := NewSnapshot(append(base, BootstrapBindings("alice", "uid-alice")...), nil)
	withAlice := append([]authv1alpha1.MeshiUser{meshiUser("alice")}, users...)
	wantRule(t, "delete with the bootstrap user", s6.CheckBindingChange(withGrants(s6, mgr), bobAdmin, nil, withAlice, t0), 0, "")
	otherAlice := meshiUser("alice")
	otherAlice.UID = "uid-other"
	wantRule(t, "delete with another alice", s6.CheckBindingChange(withGrants(s6, mgr), bobAdmin, nil, append(users, otherAlice), t0), http.StatusConflict, CodeLastUserAdmin)

	// When no user-admin counted before, a change is not refused for it:
	// mgr, who holds user-admin through the group only, keeps working.
	disabledUsers := []authv1alpha1.MeshiUser{meshiUser("bob"), users[1]}
	disabledUsers[0].Spec.Disabled = true
	wantRule(t, "no counted user-admin before", s.CheckBindingChange(mgr, bobAdmin, nil, disabledUsers, t0), 0, "")
	wantRule(t, "an unrelated binding", s.CheckBindingChange(mgr, nil, binding("v", RoleUserAdmin, []string{"*"}, userSubject("zed")), users, t0), 0, "")
}

func TestChangeRefusals(t *testing.T) {
	s, users := accessFixture()
	mgr := withGrants(s, localUser("mgr"))
	cfg := s.Configuration("config-ops")[0]
	wantRule(t, "change a configuration binding", s.CheckBindingChange(mgr, &cfg, binding("config-ops", RoleViewer, []string{"team-a"}, userSubject("bob")), users, t0), http.StatusConflict, codeConflict)
	wantRule(t, "delete a configuration binding", s.CheckBindingChange(mgr, &cfg, nil, users, t0), http.StatusConflict, codeConflict)
	wantRule(t, "create under a configuration name", s.CheckBindingChange(mgr, nil, binding("config-ops", RoleViewer, []string{"team-a"}, userSubject("bob")), users, t0), http.StatusConflict, codeConflict)
	wantRule(t, "create bootstrap", s.CheckBindingChange(mgr, nil, binding(BootstrapBindingName, RoleViewer, []string{"team-a"}, userSubject("bob")), users, t0), http.StatusConflict, codeConflict)
	wantRule(t, "user-admin with namespaces", s.CheckBindingChange(mgr, nil, binding("x", RoleUserAdmin, []string{"team-a"}, userSubject("bob")), users, t0), http.StatusUnprocessableEntity, codeInvalid)
	wantRule(t, "rename", s.CheckBindingChange(mgr, binding("a", RoleViewer, []string{"team-a"}, userSubject("bob")), binding("b", RoleViewer, []string{"team-a"}, userSubject("bob")), users, t0), http.StatusUnprocessableEntity, codeInvalid)
	wantRule(t, "nothing", s.CheckBindingChange(mgr, nil, nil, users, t0), http.StatusUnprocessableEntity, codeInvalid)

	tok := NewTokenPrincipal(RoleAdmin)
	tok.SetGrants(FixedGrants(RoleAdmin))
	re := wantRule(t, "a shared token", s.CheckBindingChange(tok, nil, binding("x", RoleViewer, []string{"team-a"}, userSubject("bob")), users, t0), http.StatusForbidden, CodeForbidden)
	if re != nil && re.Permission != AccessManage {
		t.Errorf("permission %s", re.Permission)
	}
	wantRule(t, "a token creates a user", s.CheckUserCreation(tok, "x", t0), http.StatusForbidden, CodeForbidden)
	bob := withGrants(s, localUser("bob"))
	wantRule(t, "a viewer", s.CheckBindingChange(bob, nil, binding("x", RoleViewer, []string{"team-a"}, userSubject("dave")), users, t0), http.StatusForbidden, CodeForbidden)
	target := meshiUser("dave")
	wantRule(t, "a viewer resets", s.CheckCredentialReset(bob, &target, t0), http.StatusForbidden, CodeForbidden)
	wantRule(t, "nil caller", s.CheckBindingChange(nil, nil, binding("x", RoleViewer, []string{"team-a"}, userSubject("dave")), users, t0), http.StatusForbidden, CodeForbidden)
}

func TestPrincipalOfUser(t *testing.T) {
	u := externalUser("corp-alice", "corp", "tid/oid", "alice@example.com")
	p := PrincipalOfUser(&u)
	if p.Name != "user:corp-alice" || p.Kind != KindUser || p.UserUID != "uid-corp-alice" || p.Provider != "corp" || p.Subject != "tid/oid" || p.Email != "alice@example.com" {
		t.Errorf("external: %+v", p)
	}
	l := meshiUser("bob")
	if p := PrincipalOfUser(&l); p.Method != MethodLocal || p.Provider != "" || p.Subject != "" {
		t.Errorf("local: %+v", p)
	}
}

// TestAMRShowsMFA: the RFC 8176 rule of requireMFA.
func TestAMRShowsMFA(t *testing.T) {
	for _, tc := range []struct {
		amr  []string
		want bool
	}{
		{nil, false},
		{[]string{"mfa"}, true},
		{[]string{"pwd", "mfa"}, true},
		{[]string{"pwd"}, false},
		{[]string{"otp"}, false},
		{[]string{"hwk"}, false},
		{[]string{"pop"}, false},
		{[]string{"fpt"}, false},
		{[]string{"pwd", "otp"}, true},
		{[]string{"pwd", "hwk"}, true},
		{[]string{"pin", "swk"}, true},
		{[]string{"kba", "sms"}, true},
		{[]string{"pwd", "tel"}, true},
		{[]string{"pwd", "sc"}, true},
		{[]string{"hwk", "face"}, true},
		{[]string{"pwd", "iris"}, true},
		{[]string{"otp", "retina"}, true},
		{[]string{"pwd", "vbm"}, true},
		{[]string{"pwd", "pin"}, false}, // two of one type
		{[]string{"otp", "hwk", "sms"}, false},
		{[]string{"fpt", "face"}, false},
		{[]string{"pwd", "user"}, false},
		{[]string{"pwd", "geo"}, false},
		{[]string{"pwd", "rba"}, false},
		{[]string{"pwd", "mca"}, false},
		{[]string{"pwd", "wia"}, false},
		{[]string{"pwd", "unknown"}, false},
		{[]string{"user", "geo", "rba", "mca", "wia"}, false},
		{[]string{"PWD", "OTP"}, false}, // values are case-sensitive
		{[]string{"MFA"}, false},
	} {
		if got := AMRShowsMFA(tc.amr); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.amr, got, tc.want)
		}
	}
}
