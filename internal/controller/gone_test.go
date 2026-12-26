// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/testenv"
)

// TestSyncOfDeletedAccount deletes an account at three points of its sync.
// Every time the sync ends without an error, without an error in the log,
// without a warning event and without another sync. The database also takes
// no host for the account that is gone; in Kubernetes such a host goes
// with the garbage collector, which envtest does not have.
func TestSyncOfDeletedAccount(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// hook deletes the account, with remove, at a point of the sync
		hook func(remove func()) interceptor.Funcs
		// before: the account is gone when the sync starts, as a cache
		// that lags behind has it
		before bool
		// again: an account of the same name is made at once
		again bool
		// database: only the database refuses a host whose owner's uid is
		// gone
		database bool
	}{
		{name: "before its credentials are read", before: true},
		{name: "before its first host is created", hook: beforeHostCreate},
		{name: "and made again before its first host is created", hook: beforeHostCreate, again: true, database: true},
		{name: "before its status is written", hook: beforeAccountStatus},
		{name: "and made again before its status is written", hook: beforeAccountStatus, again: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.database && !testenv.OnDatabase() {
				t.Skip("only the database refuses a host whose owner's uid is gone")
			}
			ctx := context.Background()
			ns := s.namespace(t)
			// Paused, so that the suite's own manager leaves it alone; sync
			// itself does not ask.
			s.robotAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
			acct, err := s.getAccount(ns, "robot-main")
			if err != nil {
				t.Fatal(err)
			}
			remove := sync.OnceFunc(func() {
				if err := s.c.Delete(ctx, acct.DeepCopy()); err != nil {
					t.Errorf("deleting the account: %v", err)
				}
				if _, err := s.getAccount(ns, "robot-main"); !apierrors.IsNotFound(err) {
					t.Errorf("the account after its deletion: %v, want not found", err)
				}
				if tc.again {
					s.account(t, ns, "robot-main", acct.Spec.Type, acct.Spec.CredentialsRef.Name,
						func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
				}
			})
			var funcs interceptor.Funcs
			if tc.hook != nil {
				funcs = tc.hook(remove)
			}
			if tc.before {
				s.deleteSecret(t, ns, acct.Spec.CredentialsRef.Name)
				remove()
			}

			log := &errorLog{}
			recorder := events.NewFakeRecorder(100)
			r := s.directAccounts(t, funcs, recorder)
			res, err := r.sync(logf.IntoContext(ctx, funcr.New(log.add, funcr.Options{})), acct, time.Hour)
			remove() // fails the test when no hook did it
			if err != nil {
				t.Errorf("the sync of a deleted account: %v", err)
			}
			if tc.hook == nil || tc.database {
				if res != (ctrl.Result{}) {
					t.Errorf("the sync of a deleted account asks for another: %+v", res)
				}
			}
			if lines := log.all(); len(lines) > 0 {
				t.Errorf("the sync of a deleted account logged errors:\n%s", strings.Join(lines, "\n"))
			}
			close(recorder.Events)
			for e := range recorder.Events {
				if strings.HasPrefix(e, "Warning") {
					t.Errorf("the sync of a deleted account recorded %q", e)
				}
			}
			if testenv.OnDatabase() {
				if hosts, err := s.hosts(ns, "robot-main"); err != nil || len(hosts) > 0 {
					t.Errorf("a deleted account has %d hosts (%v), want none", len(hosts), err)
				}
			}
			if tc.again {
				now, err := s.getAccount(ns, "robot-main")
				if err != nil {
					t.Fatal(err)
				}
				if now.Status.LastSyncAttempt != nil {
					t.Errorf("the new account has the sync of the old one: %+v", now.Status)
				}
			}
		})
	}
}

// beforeHostCreate calls remove before the first host is created.
func beforeHostCreate(remove func()) interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*v1alpha1.MeshiHost); ok {
				remove()
			}
			return c.Create(ctx, obj, opts...)
		},
	}
}

// beforeAccountStatus calls remove before the account's status is
// written.
func beforeAccountStatus(remove func()) interceptor.Funcs {
	return interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if _, ok := obj.(*v1alpha1.MeshiAccount); ok {
				remove()
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}
}

// directAccounts is an account controller on the suite's store, without a
// cache and without a manager, for a test that calls it.
func (s *testSuite) directAccounts(t *testing.T, funcs interceptor.Funcs, recorder events.EventRecorder) *AccountReconciler {
	t.Helper()
	direct, err := client.NewWithWatch(s.env.Config, client.Options{Scheme: s.c.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	// The hosts of an account are found with an index of the manager's
	// cache, which a client without a cache does not have: they are picked
	// from all of the namespace here.
	funcs.List = func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		var o client.ListOptions
		o.ApplyOptions(opts)
		if err := c.List(ctx, list, client.InNamespace(o.Namespace)); err != nil {
			return err
		}
		hosts, ok := list.(*v1alpha1.MeshiHostList)
		if !ok || o.FieldSelector == nil {
			return nil
		}
		if account, ok := o.FieldSelector.RequiresExactMatch(IndexHostAccount); ok {
			hosts.Items = slices.DeleteFunc(hosts.Items, func(h v1alpha1.MeshiHost) bool { return h.Spec.AccountRef.Name != account })
		}
		return nil
	}
	c := interceptor.NewClient(direct, funcs)
	opts := Options{Cache: ispclient.New(c, ispclient.Options{})}.withDefaults(nil)
	return &AccountReconciler{Client: c, APIReader: c, Scheme: s.c.Scheme(), Recorder: recorder, Options: opts}
}

func (s *testSuite) deleteSecret(t *testing.T, ns, name string) {
	t.Helper()
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	if err := s.c.Delete(context.Background(), sec); err != nil {
		t.Fatalf("deleting secret %s: %v", name, err)
	}
}

// errorLog keeps the errors of a log.
type errorLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *errorLog) add(_, args string) {
	if strings.Contains(args, `"error"=`) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, args)
	}
}

func (l *errorLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines
}
