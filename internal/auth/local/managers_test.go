// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

const day = 24 * time.Hour

// managers are settings with 90 days, and role bindings: managers of access
// by name and by a group of the provider corp, some of them expired.
func managers(t *testing.T) (Settings, *authz.Snapshot) {
	t.Helper()
	set := SettingsFrom(mustConfig(t, authYAML("mfa: {required: false}", "users: {inactiveAfter: 2160h}\n")))
	set.providers = map[string]authz.ProviderRules{"corp": {}}
	user := func(name string) authv1alpha1.Subject {
		return authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: name}
	}
	group := func(name string) authv1alpha1.Subject {
		return authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "corp", Name: name}
	}
	over := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	all := []string{authz.AllNamespaces}
	return set, authz.NewSnapshot([]authz.Binding{
		{Name: "admins", Role: authz.RoleUserAdmin, Namespaces: all, Subjects: []authv1alpha1.Subject{user("admin"), user("olga"), user("corp-1")}},
		{Name: "group", Role: authz.RoleUserAdmin, Namespaces: all, Subjects: []authv1alpha1.Subject{group("managers")}},
		{Name: "over", Role: authz.RoleUserAdmin, Namespaces: all, ExpiresAt: &over, Subjects: []authv1alpha1.Subject{user("elsa"), group("former")}},
		{Name: "viewers", Role: authz.RoleViewer, Namespaces: all, Subjects: []authv1alpha1.Subject{user("victor"), group("everybody")}},
	}, set.providers)
}

// TestLastManagerStaysActive: whoever can manage access as the last one stays
// active after users.inactiveAfter, and is no exception as soon as somebody
// else can.
func TestLastManagerStaysActive(t *testing.T) {
	set, snap := managers(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	user := func(name string, daysAgo int, change func(u *authv1alpha1.MeshiUser)) authv1alpha1.MeshiUser {
		then := metav1.NewTime(now.Add(-time.Duration(daysAgo) * day))
		u := authv1alpha1.MeshiUser{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS, UID: types.UID(name + "-uid"), CreationTimestamp: metav1.NewTime(now.Add(-1000 * day))},
			Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
			Status: authv1alpha1.MeshiUserStatus{
				LastSignIn: &authv1alpha1.SignInRecord{Time: then},
				Password:   &authv1alpha1.PasswordStatus{ChangedAt: &then},
			},
		}
		if change != nil {
			change(&u)
		}
		return u
	}
	external := func(groups string) func(u *authv1alpha1.MeshiUser) {
		return func(u *authv1alpha1.MeshiUser) {
			u.Spec = authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserExternal, External: &authv1alpha1.ExternalIdentity{Provider: "corp", Subject: "4711"}}
			u.Status.Password = nil
			if groups != "" {
				u.Annotations = map[string]string{authv1alpha1.AnnotationSignInGroups: groups}
			}
		}
	}
	admin := user("admin", 100, nil)
	for _, c := range []struct {
		name  string
		u     authv1alpha1.MeshiUser
		more  []authv1alpha1.MeshiUser
		stays bool
	}{
		{"alone", admin, nil, true},
		{"not overdue", user("victor", 89, nil), nil, true},
		{"overdue, and no manager", user("victor", 90, nil), nil, false},
		{"a manager whose role has expired", user("elsa", 100, nil), nil, false},
		{"beside a viewer", admin, []authv1alpha1.MeshiUser{user("victor", 1, nil)}, true},
		{"beside a manager", admin, []authv1alpha1.MeshiUser{user("olga", 1, nil)}, false},
		{"beside a manager whose role has expired", admin, []authv1alpha1.MeshiUser{user("elsa", 1, nil)}, true},
		{"beside a disabled manager", admin, []authv1alpha1.MeshiUser{user("olga", 1, func(u *authv1alpha1.MeshiUser) { u.Spec.Disabled = true })}, true},
		{"beside a manager who is being deleted", admin, []authv1alpha1.MeshiUser{user("olga", 1, func(u *authv1alpha1.MeshiUser) { u.DeletionTimestamp = &metav1.Time{Time: now} })}, true},
		{"beside a manager without a password", admin, []authv1alpha1.MeshiUser{user("olga", 1, func(u *authv1alpha1.MeshiUser) { u.Status.Password = nil })}, true},
		{"beside a manager whose one-time password ran out", admin, []authv1alpha1.MeshiUser{user("olga", 1, func(u *authv1alpha1.MeshiUser) {
			u.Status.Password.MustChange, u.Status.Password.ExpiresAt = true, &metav1.Time{Time: now.Add(-time.Minute)}
		})}, true},
		{"beside a locked manager", admin, []authv1alpha1.MeshiUser{user("olga", 1, func(u *authv1alpha1.MeshiUser) { u.Status.LockedUntil = &metav1.Time{Time: now.Add(time.Hour)} })}, false},
		{"beside a manager who is overdue for longer", admin, []authv1alpha1.MeshiUser{user("olga", 200, nil)}, true},
		{"beside a manager who is overdue for less long", admin, []authv1alpha1.MeshiUser{user("olga", 95, nil)}, false},
		{"beside one who is overdue as long, later in the alphabet", admin, []authv1alpha1.MeshiUser{user("olga", 100, nil)}, true},
		{"beside one who is overdue as long, earlier in the alphabet", user("olga", 100, nil), []authv1alpha1.MeshiUser{admin}, false},
		{"beside a manager by name from the provider", admin, []authv1alpha1.MeshiUser{user("corp-1", 1, external("[]"))}, false},
		{"beside a manager by their group", admin, []authv1alpha1.MeshiUser{user("corp-2", 1, external(`["managers"]`))}, false},
		{"beside one of another group", admin, []authv1alpha1.MeshiUser{user("corp-2", 1, external(`["everybody"]`))}, true},
		{"beside one of a group whose role has expired", admin, []authv1alpha1.MeshiUser{user("corp-2", 1, external(`["former"]`))}, true},
		{"beside one whose groups nobody knows", admin, []authv1alpha1.MeshiUser{user("corp-2", 1, external(""))}, false},
		{"beside one whose groups nobody can read", admin, []authv1alpha1.MeshiUser{user("corp-2", 1, external("managers"))}, false},
		{"beside one whose provider is gone", admin, []authv1alpha1.MeshiUser{user("other-1", 1, func(u *authv1alpha1.MeshiUser) {
			external(`["managers"]`)(u)
			u.Spec.External.Provider = "other"
		})}, true},
		{"a manager by their group", user("corp-2", 100, external(`["managers"]`)), nil, true},
		{"one of another group", user("corp-2", 100, external(`["everybody"]`)), nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			asked := false
			users := func(context.Context) ([]authv1alpha1.MeshiUser, error) {
				asked = true
				return append([]authv1alpha1.MeshiUser{c.u}, c.more...), nil
			}
			inactive, err := set.Inactive(t.Context(), &c.u, nil, snap, users, now)
			if err != nil || inactive == c.stays {
				t.Errorf("inactive is %v (%v)", inactive, err)
			}
			if asked && !Overdue(&c.u, set.InactiveAfter, now) {
				t.Error("the users are listed for a user who is not overdue")
			}
		})
	}

	// The groups of a sign-in now count, not those of the last one.
	u := user("corp-2", 100, external(`["everybody"]`))
	none := func(context.Context) ([]authv1alpha1.MeshiUser, error) { return nil, nil }
	if inactive, err := set.Inactive(t.Context(), &u, []string{"managers"}, snap, none, now); err != nil || inactive {
		t.Errorf("a sign-in with the group: %v %v", inactive, err)
	}
	if inactive, err := set.Inactive(t.Context(), &u, []string{}, snap, none, now); err != nil || !inactive {
		t.Errorf("a sign-in without a group: %v %v", inactive, err)
	}
	// Nobody guesses when the users cannot be read.
	broken := errors.New("no users now")
	if _, err := set.Inactive(t.Context(), &admin, nil, snap, func(context.Context) ([]authv1alpha1.MeshiUser, error) { return nil, broken }, now); !errors.Is(err, broken) {
		t.Errorf("without the users: %v", err)
	}
}

// TestOnlyManager: whoever is alone hears it, and nobody who may not be: with a
// group that manages access, somebody whom meshi has not seen can be in it.
func TestOnlyManager(t *testing.T) {
	set, _ := managers(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	then := metav1.NewTime(now.Add(-day))
	user := func(name string, change func(u *authv1alpha1.MeshiUser)) authv1alpha1.MeshiUser {
		u := authv1alpha1.MeshiUser{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS, UID: types.UID(name + "-uid"), CreationTimestamp: metav1.NewTime(now.Add(-1000 * day))},
			Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
			Status:     authv1alpha1.MeshiUserStatus{LastSignIn: &authv1alpha1.SignInRecord{Time: then}, Password: &authv1alpha1.PasswordStatus{ChangedAt: &then}},
		}
		if change != nil {
			change(&u)
		}
		return u
	}
	corp := func(subject, email, groups string) func(u *authv1alpha1.MeshiUser) {
		return func(u *authv1alpha1.MeshiUser) {
			u.Spec = authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserExternal, External: &authv1alpha1.ExternalIdentity{Provider: "corp", Subject: subject, Email: email}}
			u.Status.Password = nil
			u.Annotations = map[string]string{authv1alpha1.AnnotationSignInGroups: groups}
		}
	}
	named := func(name string) authv1alpha1.Subject {
		return authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: name}
	}
	at := func(kind authv1alpha1.SubjectKind, provider, name string) authv1alpha1.Subject {
		return authv1alpha1.Subject{Kind: kind, Provider: provider, Name: name}
	}
	over := now.Add(-time.Hour)
	admin := user("admin", nil)
	for _, c := range []struct {
		name string
		u    authv1alpha1.MeshiUser
		// groups are those of u's session.
		groups []string
		more   []authv1alpha1.MeshiUser
		also   []authv1alpha1.Subject
		until  *time.Time
		only   bool
	}{
		{name: "alone", u: admin, only: true},
		{name: "beside a viewer", u: admin, more: []authv1alpha1.MeshiUser{user("victor", nil)}, only: true},
		{name: "no manager", u: user("victor", nil)},
		{name: "beside a manager", u: admin, more: []authv1alpha1.MeshiUser{user("olga", nil)}, also: []authv1alpha1.Subject{named("olga")}},
		{name: "beside a manager with a one-time password", u: admin, also: []authv1alpha1.Subject{named("olga")}, more: []authv1alpha1.MeshiUser{user("olga", func(u *authv1alpha1.MeshiUser) {
			u.Status.LastSignIn, u.CreationTimestamp = nil, then
			u.Status.Password.MustChange, u.Status.Password.ExpiresAt = true, &metav1.Time{Time: now.Add(time.Hour)}
		})}},
		{name: "beside a name without a user", u: admin, also: []authv1alpha1.Subject{named("olga")}, only: true},
		{name: "beside a disabled manager", u: admin, also: []authv1alpha1.Subject{named("olga")}, only: true,
			more: []authv1alpha1.MeshiUser{user("olga", func(u *authv1alpha1.MeshiUser) { u.Spec.Disabled = true })}},
		{name: "beside an inactive manager", u: admin, also: []authv1alpha1.Subject{named("olga")}, only: true,
			more: []authv1alpha1.MeshiUser{user("olga", func(u *authv1alpha1.MeshiUser) { u.Status.LastSignIn.Time = metav1.NewTime(now.Add(-91 * day)) })}},
		{name: "beside a manager whose role has expired", u: admin, more: []authv1alpha1.MeshiUser{user("olga", nil)}, also: []authv1alpha1.Subject{named("olga")}, until: &over, only: true},
		{name: "beside a group that manages", u: admin, also: []authv1alpha1.Subject{at(authv1alpha1.SubjectGroup, "corp", "managers")}},
		{name: "beside a group whose role has expired", u: admin, also: []authv1alpha1.Subject{at(authv1alpha1.SubjectGroup, "corp", "managers")}, until: &over, only: true},
		{name: "beside a group of a provider that is gone", u: admin, also: []authv1alpha1.Subject{at(authv1alpha1.SubjectGroup, "other", "managers")}, only: true},
		{name: "beside an email that nobody has used", u: admin, also: []authv1alpha1.Subject{at(authv1alpha1.SubjectEmail, "corp", "olga@example.com")}},
		{name: "beside a subject that nobody has used", u: admin, also: []authv1alpha1.Subject{at(authv1alpha1.SubjectSubject, "corp", "4711")}},
		{name: "beside a subject who is disabled", u: admin, also: []authv1alpha1.Subject{at(authv1alpha1.SubjectSubject, "corp", "4711")}, only: true, more: []authv1alpha1.MeshiUser{user("corp-1", func(u *authv1alpha1.MeshiUser) {
			corp("4711", "", "[]")(u)
			u.Spec.Disabled = true
		})}},
		{name: "by their own subject", u: user("corp-1", corp("4711", "", "[]")), also: []authv1alpha1.Subject{at(authv1alpha1.SubjectSubject, "corp", "4711")}, only: true},
		{name: "by their own email", u: user("corp-1", corp("4711", "olga@example.com", "[]")), also: []authv1alpha1.Subject{at(authv1alpha1.SubjectEmail, "corp", "Olga@example.com")}, only: true},
		{name: "by a group of theirs", u: user("corp-1", corp("4711", "", `["managers"]`)), groups: []string{"managers"}, also: []authv1alpha1.Subject{at(authv1alpha1.SubjectGroup, "corp", "managers")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			all := []string{authz.AllNamespaces}
			snap := authz.NewSnapshot([]authz.Binding{
				{Name: "admin", Role: authz.RoleUserAdmin, Namespaces: all, Subjects: []authv1alpha1.Subject{named("admin")}},
				{Name: "also", Role: authz.RoleUserAdmin, Namespaces: all, Subjects: c.also, ExpiresAt: c.until},
				{Name: "viewers", Role: authz.RoleViewer, Namespaces: all, Subjects: []authv1alpha1.Subject{named("victor"), at(authv1alpha1.SubjectGroup, "corp", "everybody")}},
			}, set.providers)
			users := append([]authv1alpha1.MeshiUser{c.u}, c.more...)
			if only := set.OnlyManager(&c.u, c.groups, snap, users, now); only != c.only {
				t.Errorf("the only one: %v, want %v", only, c.only)
			}
			if set.OnlyManager(&c.u, c.groups, nil, users, now) {
				t.Error("without bindings somebody manages access")
			}
		})
	}
}

func TestSignInGroups(t *testing.T) {
	_, snap := managers(t)
	for _, c := range []struct {
		groups []string
		want   string
	}{
		{nil, `[]`},
		{[]string{"payroll", "board"}, `[]`},
		{[]string{"payroll", "managers", "everybody", "managers", "former"}, `["everybody","former","managers"]`},
	} {
		if got := SignInGroups(snap, "corp", c.groups); got != c.want {
			t.Errorf("of %v: %s, want %s", c.groups, got, c.want)
		}
	}
	if got := SignInGroups(nil, "corp", []string{"managers"}); got != `[]` {
		t.Errorf("without bindings: %s", got)
	}
}

// TestLastManagerSignsIn: the sign-in, the daily check and the state all make
// the same exception.
func TestLastManagerSignsIn(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}", adminBinding+"users: {inactiveAfter: 2160h}\n"))
	long := e.clock.Now().Add(-200 * day)
	admin := e.addUser("admin", userSpec{created: long, changedAt: long})
	e.addUser("victor", userSpec{created: long, changedAt: long, state: authv1alpha1.UserActive})
	if err := e.svc.CheckInactivity(e.ctx); err != nil {
		t.Fatal(err)
	}
	if a, v := e.user("admin").Status.State, e.user("victor").Status.State; a != authv1alpha1.UserActive || v != authv1alpha1.UserInactive {
		t.Errorf("the states are %s and %s", a, v)
	}
	if !strings.Contains(e.logs.String(), "nobody else can manage access") {
		t.Error("the log does not say why the last manager stays active")
	}
	e.login(admin)

	// What an older meshi wrote does not keep them out either.
	e = newEnv(t, authYAML("mfa: {required: false}", adminBinding+"users: {inactiveAfter: 2160h}\n"))
	admin = e.addUser("admin", userSpec{created: long, changedAt: long, state: authv1alpha1.UserInactive})
	e.login(admin)
	if s := e.user("admin").Status.State; s != authv1alpha1.UserActive {
		t.Errorf("after the sign-in the state is %s", s)
	}

	// While the users cannot be read, nobody is told that they are inactive.
	e = newEnv(t, authYAML("mfa: {required: false}", adminBinding+"users: {inactiveAfter: 2160h}\n"))
	admin = e.addUser("admin", userSpec{created: long, changedAt: long})
	e.svc.api = unlisted{Reader: e.svc.api}
	_, err := e.password("admin", admin.password)
	wantAuthError(t, err, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
}

// unlisted lists no users.
type unlisted struct{ client.Reader }

func (u unlisted) List(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
	if _, ok := l.(*authv1alpha1.MeshiUserList); ok {
		return errors.New("no list now")
	}
	return u.Reader.List(ctx, l, opts...)
}

// TestResetWakesInactive: whoever runs meshi can let an inactive user in with
// a new password in one step, by the command and by the annotation.
func TestResetWakesInactive(t *testing.T) {
	yaml := authYAML("mfa: {required: false}", "users: {inactiveAfter: 2160h}\n")
	boot := func() (*testEnv, *testUser) {
		e := newEnv(t, yaml)
		long := e.clock.Now().Add(-200 * day)
		alice := e.addUser("alice", userSpec{created: long, changedAt: long})
		if s := e.user("alice").Status.State; s != authv1alpha1.UserInactive {
			t.Fatalf("alice is %s", s)
		}
		_, err := e.password("alice", alice.password)
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeUserInactive)
		return e, alice
	}
	reactivated := func(e *testEnv, actor, reason string) {
		t.Helper()
		if ev := e.rec.Named(audit.UserReactivated); len(ev) != 1 || ev[0].Actor.Name != actor || ev[0].Reason != reason || ev[0].Target.Name != "alice" {
			t.Errorf("the audit log says %+v", ev)
		}
	}
	t.Run("by the command", func(t *testing.T) {
		e, alice := boot()
		p, err := e.svc.OperatorReset(e.ctx, OperatorChange{Name: "alice", Reason: "back from leave", Actor: jane}, false)
		if err != nil {
			t.Fatal(err)
		}
		e.secret(p.Password)
		if !p.Reactivated {
			t.Error("the command does not say that alice was inactive")
		}
		alice.password = p.Password
		e.login(alice)
		reactivated(e, jane.Name, "back from leave")
		if p, err = e.svc.OperatorReset(e.ctx, OperatorChange{Name: "alice", Reason: "again", Actor: jane}, false); err != nil || p.Reactivated {
			t.Errorf("an active user is woken: %v", err)
		}
		e.secret(p.Password)
	})
	t.Run("by the annotation", func(t *testing.T) {
		e, alice := boot()
		u := e.user("alice")
		u.Annotations = map[string]string{authv1alpha1.AnnotationCredentialReset: `{"id":"r1","reason":"back from leave"}`}
		if err := e.c.Update(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "alice"}}); err != nil {
			t.Fatal(err)
		}
		_, data, err := e.store.Get(e.ctx, e.svc.resetRef(alice.uid), "")
		if err != nil {
			t.Fatal(err)
		}
		alice.password = string(data[KeyPassword])
		e.secret(alice.password)
		e.login(alice)
		reactivated(e, "kubernetes:unknown", "back from leave")
	})
	t.Run("not by the UI", func(t *testing.T) {
		e, _ := boot()
		e.cfg = mustConfig(t, authYAML("mfa: {required: false}", adminBinding+"users: {inactiveAfter: 2160h}\n"))
		e.authz.SetConfiguration(e.cfg.Bindings(), e.cfg.ProviderRules())
		e.addUser("admin", userSpec{})
		p, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "alice", Reason: "ticket 5", Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		e.secret(p.Password)
		if s := e.user("alice").Status.State; p.Reactivated || s != authv1alpha1.UserInactive {
			t.Errorf("alice is %s", s)
		}
	})
}
