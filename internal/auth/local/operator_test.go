// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

var jane = audit.OSActor("jane", "")

// TestInitialPassword: the one-time password is given for as long as it
// works, and no longer; then the answer says why, and whose it was.
func TestInitialPassword(t *testing.T) {
	yaml := authYAML("bootstrap: {username: admin}\nmfa: {required: false}", "")
	none := func(e *testEnv, username, why string) {
		t.Helper()
		p, err := e.svc.InitialPassword(e.ctx)
		var ne *NoInitialPasswordError
		if !errors.As(err, &ne) || ne.Username != username || !strings.Contains(err.Error(), why) {
			t.Errorf("want none of %q, as %q: %+v %v", username, why, p, err)
		}
	}
	boot := func() (*testEnv, *InitialPassword) {
		t.Helper()
		e := newEnv(t, yaml)
		none(e, "", "meshi has not made admin")
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		p, err := e.svc.InitialPassword(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		e.secret(p.Password)
		if p.Username != "admin" || !p.ExpiresAt.Equal(e.clock.Now().Add(BootstrapLifetime)) {
			t.Errorf("it is for %s until %v", p.Username, p.ExpiresAt)
		}
		return e, p
	}
	config := func(e *testEnv, local string) {
		t.Helper()
		if err := e.svc.SetConfig(mustConfig(t, authYAML(local, ""))); err != nil {
			t.Fatal(err)
		}
	}
	e, p := boot()
	// Whatever name the file has by then.
	config(e, "bootstrap: {username: root}")
	if again, err := e.svc.InitialPassword(e.ctx); err != nil || again.Username != "admin" || again.Password != p.Password {
		t.Errorf("after another name in the file: %v", err)
	}
	config(e, "mfa: {required: false}")
	e.login(&testUser{name: "admin", uid: e.user("admin").UID, password: p.Password})
	none(e, "admin", "admin has used it")
	e, _ = boot()
	e.clock.Add(BootstrapLifetime + time.Second)
	none(e, "admin", "that of admin ran out at 2026-12-0")
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	none(e, "admin", "that of admin ran out at 2026-12-0")
	// A reset gives another one, and leaves the Secret of the first.
	e, _ = boot()
	e.clock.Add(time.Minute)
	reset, err := e.svc.OperatorReset(e.ctx, OperatorChange{Name: "admin", Reason: "lost it", Actor: jane}, false)
	if err != nil {
		t.Fatal(err)
	}
	e.secret(reset.Password)
	none(e, "admin", "admin got another one by a reset")
	e = newEnv(t, authYAML("mfa: {required: false}", ""))
	e.addUser("alice", userSpec{createdBy: "user:bob"})
	none(e, "", "auth.yaml names none")
}

// TestOperatorReset: the operator needs no role, and does what a user-admin
// does: a lockout ends, and the second factor stays unless it is asked for.
func TestOperatorReset(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}", ""))
	alice := e.addUser("alice", userSpec{totp: true, locked: true})
	e.addUser("corp-1", userSpec{external: true})
	generation := e.user("alice").Status.CredentialGeneration
	reset := func(name, reason string, mfa bool) (*TemporaryPassword, error) {
		p, err := e.svc.OperatorReset(e.ctx, OperatorChange{Name: name, Reason: reason, Actor: jane}, mfa)
		if err == nil {
			e.secret(p.Password)
		}
		return p, err
	}
	p, err := reset("alice", "lost phone", false)
	if err != nil {
		t.Fatal(err)
	}
	if u := e.user("alice"); !u.Status.MFA.TOTP || u.Status.LockedUntil != nil || !u.Status.Password.MustChange || u.Status.CredentialGeneration != generation+1 {
		t.Errorf("alice is %+v", u.Status)
	}
	if r := e.mustPassword("alice", p.Password); r.Next != NextMFA {
		t.Errorf("the next step is %s", r.Next)
	}
	if p, err = reset("alice", "lost phone", true); err != nil {
		t.Fatal(err)
	}
	if u := e.user("alice"); u.Status.MFA != nil {
		t.Errorf("the second factor is still %+v", u.Status.MFA)
	}
	alice.password = p.Password
	e.login(alice)
	for _, name := range []string{audit.PasswordReset, audit.MFAReset} {
		if events := e.rec.Named(name); len(events) == 0 || events[0].Actor != jane || events[0].Reason != "lost phone" {
			t.Errorf("%s: %+v", name, events)
		}
	}
	_, err = reset("bob", "lost phone", false)
	wantAuthError(t, err, http.StatusNotFound, "not_found")
	_, err = reset("corp-1", "lost phone", false)
	wantAuthError(t, err, http.StatusUnprocessableEntity, "invalid")
	_, err = reset("alice", "", false)
	wantAuthError(t, err, http.StatusUnprocessableEntity, "invalid")
	for name, ok := range map[string]bool{"alice": true, "bob": false, "corp-1": false} {
		if err := e.svc.CheckOperatorReset(e.ctx, name); (err == nil) != ok {
			t.Errorf("the check of %s: %v", name, err)
		}
	}
	if err := e.svc.SetConfig(mustConfig(t, header)); err != nil {
		t.Fatal(err)
	}
	if _, err := reset("alice", "lost phone", false); !errors.Is(err, errLocalOff) {
		t.Errorf("with local users off: %v", err)
	}
}

// TestOperatorEnable: whatever kept a user out that an administrator can
// undo is undone, and the rest is said.
func TestOperatorEnable(t *testing.T) {
	e := newEnv(t, strings.Replace(authYAML("mfa: {required: false}", ""), "local:", "users: {inactiveAfter: 720h}\nlocal:", 1))
	long := e.clock.Now().Add(-2000 * time.Hour)
	e.addUser("active", userSpec{})
	e.addUser("disabled", userSpec{disabled: true})
	e.addUser("inactive", userSpec{created: long, changedAt: long})
	e.addUser("both", userSpec{created: long, disabled: true, external: true})
	e.addUser("locked", userSpec{disabled: true, locked: true})
	e.addUser("empty", userSpec{disabled: true, noPassword: true})
	for _, c := range []struct {
		name string
		was  []authv1alpha1.UserState
		now  authv1alpha1.UserState
	}{
		{"active", nil, authv1alpha1.UserActive},
		{"disabled", []authv1alpha1.UserState{authv1alpha1.UserDisabled}, authv1alpha1.UserActive},
		{"inactive", []authv1alpha1.UserState{authv1alpha1.UserInactive}, authv1alpha1.UserActive},
		{"both", []authv1alpha1.UserState{authv1alpha1.UserDisabled, authv1alpha1.UserInactive}, authv1alpha1.UserActive},
		{"locked", []authv1alpha1.UserState{authv1alpha1.UserDisabled}, authv1alpha1.UserLocked},
		{"empty", []authv1alpha1.UserState{authv1alpha1.UserDisabled}, authv1alpha1.UserNoCredentials},
	} {
		before := len(e.rec.Events())
		was, now, err := e.svc.OperatorEnable(e.ctx, OperatorChange{Name: c.name, Reason: "back again", Actor: jane})
		if err != nil || !slices.Equal(was, c.was) || now != c.now {
			t.Errorf("%s was %v and is %s (%v), want %v and %s", c.name, was, now, err, c.was, c.now)
		}
		if n := len(e.rec.Events()) - before; n != len(c.was) {
			t.Errorf("%s has %d lines in the audit log, want %d", c.name, n, len(c.was))
		}
		if u := e.user(c.name); u.Spec.Disabled || u.Status.State == authv1alpha1.UserInactive {
			t.Errorf("%s is %+v %+v", c.name, u.Spec, u.Status)
		}
	}
	_, _, err := e.svc.OperatorEnable(e.ctx, OperatorChange{Name: "nobody", Reason: "back again", Actor: jane})
	wantAuthError(t, err, http.StatusNotFound, "not_found")

	users, err := e.svc.Users(e.ctx)
	if err != nil || len(users) != 6 || users[0].User.Name != "active" || users[0].State != authv1alpha1.UserActive || len(users[0].Roles) != 0 {
		t.Errorf("the users are %+v (%v)", users, err)
	}
}

// TestBootstrapChecked: the answer is yes only once the bootstrap user's
// password is there, and no again after new settings.
func TestBootstrapChecked(t *testing.T) {
	e := newEnv(t, authYAML("bootstrap: {username: admin}\nmfa: {required: false}", ""))
	if e.svc.BootstrapChecked() {
		t.Error("it is checked before anything runs")
	}
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = e.svc.Bootstrapper(0).Start(ctx)
	}()
	for end := time.Now().Add(30 * time.Second); !e.svc.BootstrapChecked(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it is never checked")
		}
	}
	p, err := e.svc.InitialPassword(e.ctx)
	if err != nil {
		t.Fatalf("checked, and without a password: %v", err)
	}
	e.secret(p.Password)
	cancel()
	<-done
	if err := e.svc.SetConfig(nil); err != nil {
		t.Fatal(err)
	}
	if e.svc.BootstrapChecked() {
		t.Error("it is checked for settings that nobody has looked at")
	}
}
