// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/secrets"
)

// goneOwner is a secret store that takes no secret for an owner that is
// gone, as meshi's database does: the user is deleted just before its
// secret is created.
type goneOwner struct {
	secrets.Store
	remove func()
}

func (s *goneOwner) Create(_ context.Context, _ secrets.Ref, _ map[string][]byte, owner secrets.Owner) (secrets.Meta, error) {
	s.remove()
	return secrets.Meta{}, fmt.Errorf("creating the secret of %s %s: %w", owner.Kind, owner.Name, secrets.ErrNotFound)
}

// TestResetOfDeletedUser: a user goes while its new credentials are
// written. A user-admin gets the answer of a user that is not there, and
// the controller has nothing left to do. The secret store is not reported
// as one that does not answer.
func TestResetOfDeletedUser(t *testing.T) {
	newGoneEnv := func(t *testing.T) *testEnv {
		e := newEnv(t, authYAML("mfa: {required: false}", adminBinding))
		e.addUser("admin", userSpec{})
		e.addUser("alice", userSpec{noPassword: true})
		e.svc.store = &goneOwner{Store: e.store, remove: func() {
			u := e.user("alice")
			u.Finalizers = nil
			if err := e.c.Update(e.ctx, u); err != nil {
				t.Fatal(err)
			}
			if err := e.c.Delete(e.ctx, u); err != nil {
				t.Fatal(err)
			}
		}}
		t.Cleanup(func() {
			if ev := e.rec.Named(audit.Unavailable); len(ev) != 0 {
				t.Errorf("the secret store is reported as not answering: %+v", ev)
			}
		})
		return e
	}

	t.Run("a password reset", func(t *testing.T) {
		e := newGoneEnv(t)
		_, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "alice", Reason: "lost password", Origin: origin})
		wantAuthError(t, err, http.StatusNotFound, errNoUser("alice").Code)
	})
	t.Run("an MFA reset", func(t *testing.T) {
		e := newGoneEnv(t)
		_, err := e.svc.ResetMFA(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "alice", Reason: "lost phone", Origin: origin})
		wantAuthError(t, err, http.StatusNotFound, errNoUser("alice").Code)
	})
	t.Run("a reset through the annotation", func(t *testing.T) {
		e := newGoneEnv(t)
		u := e.user("alice")
		u.Annotations = map[string]string{authv1alpha1.AnnotationCredentialReset: `{"id":"r1","mfa":true,"reason":"lost phone"}`}
		if err := e.c.Update(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "alice"}}); err != nil {
			t.Errorf("the reset of a deleted user: %v", err)
		}
	})
	t.Run("the secret with the temporary password", func(t *testing.T) {
		e := newGoneEnv(t)
		if err := e.svc.writeResetSecret(e.ctx, e.user("alice"), e.newPassword(), e.clock.Now()); err != errUserChanged {
			t.Errorf("writing the secret of a deleted user: %v, want %v", err, errUserChanged)
		}
	})
}
