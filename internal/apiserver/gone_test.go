// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testenv"
)

// TestWritesForDeletedAccount deletes an account after a request has read
// it and before the request writes an object that the account is to own.
// The database refuses such a write: the answer names the account that is
// gone, and nothing is left of the request. (Kubernetes takes the write,
// and its garbage collector deletes the object.)
func TestWritesForDeletedAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("it needs the database")
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, method, path string
		status             int
		code, message      string
	}{
		{"a new SSH key", http.MethodPost, "/api/v1/accounts/default/robot-main/ssh-key",
			http.StatusNotFound, CodeNotFound, "meshiaccount default/robot-main not found"},
		{"a restored host", http.MethodDelete, "/api/v1/hosts/default/robot-main-2345678/archive",
			http.StatusConflict, CodeConflict, "its account robot-main is gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := storeClient(t, &testenv.Environment{Store: testenv.Database(), CRDDirectoryPaths: []string{crdDir}, ErrorIfCRDPathMissing: true})
			acct := robotAccount(func(a *v1alpha1.MeshiAccount) {
				a.UID, a.CreationTimestamp = "", metav1.Time{}
				a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-ssh-password"}}
			})
			h := robotHost("2345678", archived("returned"))
			h.CreationTimestamp = metav1.Time{}
			for _, o := range []client.Object{acct, h} {
				if err := c.Create(ctx, o); err != nil {
					t.Fatal(err)
				}
			}
			deleted := false
			remove := func() {
				if !deleted {
					deleted = true
					if err := c.Delete(ctx, acct.DeepCopy()); err != nil {
						t.Errorf("deleting the account: %v", err)
					}
				}
			}
			racing := interceptor.NewClient(c, interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					remove()
					return c.Create(ctx, obj, opts...)
				},
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					remove()
					return c.Patch(ctx, obj, patch, opts...)
				},
			})
			tokens := t.TempDir()
			writeFile(t, filepath.Join(tokens, "admin"), adminToken)
			srv, err := New(Options{Client: racing, APIReader: liveReader{racing}, TokensDir: tokens, DefaultNamespace: ns, Version: "v0.1.0-test"})
			if err != nil {
				t.Fatal(err)
			}
			e := &testEnv{t: t, srv: srv, client: c, handler: srv.Handler(), dir: tokens}

			expectError(t, e.admin(tc.method, tc.path, nil), tc.status, tc.code, tc.message)
			if !deleted {
				t.Fatal("the request wrote nothing")
			}
			var secrets corev1.SecretList
			if err := c.List(ctx, &secrets); err != nil || len(secrets.Items) != 0 {
				t.Errorf("%d Secrets are left (%v), want none", len(secrets.Items), err)
			}
			if h := e.getHost(ns, h.Name); h.Spec.Archive == nil || len(h.OwnerReferences) != 0 {
				t.Errorf("the host: archive %+v, owners %+v; want it as it was", h.Spec.Archive, h.OwnerReferences)
			}
		})
	}
}
