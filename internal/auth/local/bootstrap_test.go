// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// TestBootstrapHalfMade: a store that fails while the bootstrap user is made
// must not leave one that nobody can sign in as, and because of which meshi
// makes no other.
func TestBootstrapHalfMade(t *testing.T) {
	const yaml = "bootstrap: {username: admin}\nmfa: {required: false}"
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "admin"}}
	unknown := inprocess.Unknown("no answer")
	// failing are the writes of users that the store fails, from the first one
	// after it was set.
	type failing struct {
		create error // after the user is stored
		lost   error // before the user is stored
		inHand error // as lost, and the next write finds the user stored
		rest   error // every other write, which is not stored
	}
	setup := func(t *testing.T) (*testEnv, *failing) {
		f := &failing{}
		e := newEnv(t, authYAML(yaml, ""))
		isUser := func(obj client.Object) bool { _, ok := obj.(*authv1alpha1.MeshiUser); return ok }
		var late client.Object
		e.svc.client = interceptor.NewClient(e.c.(client.WithWatch), interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if late != nil {
					if err := c.Create(ctx, late); err != nil {
						return err
					}
					late = nil
				}
				if isUser(obj) && f.inHand != nil {
					late = obj.DeepCopyObject().(client.Object)
					return f.inHand
				}
				if isUser(obj) && f.lost != nil {
					return f.lost
				}
				if err := c.Create(ctx, obj, opts...); err != nil || !isUser(obj) {
					return err
				}
				return f.create
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if isUser(obj) && f.rest != nil {
					return f.rest
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if isUser(obj) && f.rest != nil {
					return f.rest
				}
				return c.Delete(ctx, obj, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				if isUser(obj) && f.rest != nil {
					return f.rest
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if isUser(obj) && f.rest != nil {
					return f.rest
				}
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		})
		return e, f
	}
	// recovers checks that the next checks end with a bootstrap user that
	// somebody can sign in as.
	recovers := func(t *testing.T, e *testEnv, before types.UID) {
		t.Helper()
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Reconcile(e.ctx, req); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		u := e.user("admin")
		if u.UID == before || !e.svc.isBootstrapUser(u, e.svc.Settings()) {
			t.Fatalf("the user is %s with %+v, want a new one", u.UID, u.Status)
		}
		_, data, err := e.store.Get(e.ctx, e.svc.bootstrapRef(), "")
		if err != nil || string(data[KeyUID]) != string(u.UID) {
			t.Fatalf("the bootstrap secret is for %q: %v", data[KeyUID], err)
		}
		temp := string(data[KeyPassword])
		e.secret(temp)
		if r := e.mustPassword("admin", temp); r.Next != NextPasswordChange {
			t.Errorf("signing in with the one-time password: %+v", r)
		}
		// whole: the next check leaves it
		if err := e.svc.SyncBootstrap(e.ctx); err != nil || e.user("admin").UID != u.UID {
			t.Errorf("the next check: %v", err)
		}
	}

	t.Run("no answer to the write of the user", func(t *testing.T) {
		e, f := setup(t)
		f.create = unknown
		if err := e.svc.SyncBootstrap(e.ctx); !inprocess.IsUnknown(err) {
			t.Fatalf("err %v", err)
		}
		f.create = nil
		recovers(t, e, e.user("admin").UID)
	})
	t.Run("the user is stored only when meshi tries again", func(t *testing.T) {
		e, f := setup(t)
		f.inHand = unknown
		if err := e.svc.SyncBootstrap(e.ctx); !inprocess.IsUnknown(err) {
			t.Fatalf("err %v", err)
		}
		f.inHand = nil
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		recovers(t, e, e.user("admin").UID)
	})
	t.Run("the store fails from there on", func(t *testing.T) {
		e, f := setup(t)
		f.rest = apierrors.NewServiceUnavailable("away")
		if err := e.svc.SyncBootstrap(e.ctx); err == nil {
			t.Fatal("no error")
		}
		f.rest = nil
		recovers(t, e, e.user("admin").UID)
	})
	t.Run("somebody gave it a password since", func(t *testing.T) {
		e, f := setup(t)
		f.create = unknown
		if err := e.svc.SyncBootstrap(e.ctx); err == nil {
			t.Fatal("no error")
		}
		f.create = nil
		u := e.user("admin")
		temporaryStatus(u, e.clock.Now(), 0, false)
		if err := e.c.Status().Update(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		if now := e.user("admin"); now.UID != u.UID || !now.DeletionTimestamp.IsZero() {
			t.Errorf("the user was deleted: %+v", now.ObjectMeta)
		}
	})
	t.Run("a user of the name that somebody else made since", func(t *testing.T) {
		for name, user := range map[string]*authv1alpha1.MeshiUser{
			// as another replica makes it, or a person with kubectl
			"another replica": {ObjectMeta: metav1.ObjectMeta{
				Finalizers:  []string{authv1alpha1.FinalizerCredentials},
				Annotations: map[string]string{AnnotationBootstrapAttempt: "of the other one"},
			}},
			"a person": {},
		} {
			t.Run(name, func(t *testing.T) {
				e, f := setup(t)
				f.lost = unknown
				if err := e.svc.SyncBootstrap(e.ctx); !inprocess.IsUnknown(err) {
					t.Fatalf("err %v", err)
				}
				f.lost = nil
				u := user.DeepCopy()
				u.Namespace, u.Name, u.Spec.Type = testNS, "admin", authv1alpha1.UserLocal
				if err := e.c.Create(e.ctx, u); err != nil {
					t.Fatal(err)
				}
				if err := e.svc.SyncBootstrap(e.ctx); err != nil {
					t.Fatal(err)
				}
				if now := e.user("admin"); now.UID != u.UID || !now.DeletionTimestamp.IsZero() {
					t.Errorf("the user was deleted: %+v", now.ObjectMeta)
				}
			})
		}
	})
	t.Run("a user of somebody else", func(t *testing.T) {
		e, f := setup(t)
		f.create = unknown
		if err := e.svc.SyncBootstrap(e.ctx); err == nil {
			t.Fatal("no error")
		}
		f.create = nil
		u := e.user("admin")
		u.Spec.DisplayName = "Alice"
		if err := e.c.Update(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		if now := e.user("admin"); now.UID != u.UID || !now.DeletionTimestamp.IsZero() {
			t.Errorf("the user was deleted: %+v", now.ObjectMeta)
		}
	})
}
