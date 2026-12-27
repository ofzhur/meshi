// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// staleReplica is a replica whose cache still holds the users given to
// hold as they were: a sign-in on another replica changed them a moment
// ago (a TOTP enrolment, a password change), and the watch has not
// brought the change yet.
func (e *env) staleReplica(t *testing.T) (*Store, func(*authv1alpha1.MeshiUser)) {
	t.Helper()
	var mu sync.Mutex
	held := map[string]*authv1alpha1.MeshiUser{}
	cached := interceptor.NewClient(e.api, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			mu.Lock()
			h := held[key.Name]
			mu.Unlock()
			if u, ok := obj.(*authv1alpha1.MeshiUser); ok && h != nil {
				h.DeepCopyInto(u)
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	live := interceptor.NewClient(e.api, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			e.apiGets.Add(1)
			return c.Get(ctx, key, obj, opts...)
		},
	})
	tokens := token.NewStore(token.Options{Source: e.tokens, CheckInterval: time.Nanosecond})
	s := NewStore(Options{
		Namespace: ns, Client: cached, APIReader: live, Keys: e.ring, Tokens: tokens,
		Recorder: &audit.MemoryRecorder{}, Log: e.logs.logger(), Now: e.clock.Now,
	})
	return s, func(u *authv1alpha1.MeshiUser) {
		mu.Lock()
		defer mu.Unlock()
		held[u.Name] = u.DeepCopy()
	}
}

// A session made at the end of a sign-in that raised the user's
// credential generation, checked at once on a replica whose cache has
// the user from before: the user is read past the cache, as a user the
// cache does not have at all would be, and the session holds. Past the
// live-read window the cache counts again.
func TestFreshSessionWithStaleUser(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.user(t, "alice")
	b, hold := e.staleReplica(t)
	hold(e.getUser(t, "alice"))

	// Replica A: the enrolment raises the generation, then the session.
	e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Status.CredentialGeneration++ })
	_, c := e.userSession(t, e.getUser(t, "alice"))

	e.clock.Add(time.Second)
	sess, err := b.Check(ctx, c.Value(), CheckOptions{Origin: token.Origin{Address: "198.51.100.1"}})
	wantValid(t, sess, err)
	if sess.User.Status.CredentialGeneration != e.getUser(t, "alice").Status.CredentialGeneration {
		t.Errorf("the session's user has generation %d", sess.User.Status.CredentialGeneration)
	}
	// Streams read the cache only.
	_, err = b.Check(ctx, c.Value(), CheckOptions{Cached: true})
	wantEnded(t, err, authz.ReasonCredentialsChanged)

	// A generation above the session's still ends it, live or not.
	e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Status.CredentialGeneration++ })
	_, err = b.Check(ctx, c.Value(), CheckOptions{})
	wantEnded(t, err, authz.ReasonCredentialsChanged)

	// Past the live-read window the cache counts: no live read.
	_, c2 := e.userSession(t, e.getUser(t, "alice"))
	behind := e.getUser(t, "alice")
	behind.Status.CredentialGeneration--
	hold(behind)
	e.clock.Add(LiveReadWindow)
	reads := e.apiGets.Load()
	_, err = b.Check(ctx, c2.Value(), CheckOptions{})
	wantEnded(t, err, authz.ReasonCredentialsChanged)
	if n := e.apiGets.Load(); n != reads {
		t.Errorf("%d live reads for an old session", n-reads)
	}
}

// TestLiveCheck: a check past the cache sees what the cache does not show yet, of
// the session and of its user, however old the session is and however many live
// reads others had; a cache that has nothing does not matter to it.
func TestLiveCheck(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.user(t, "alice")
	b, hold := e.staleReplica(t)
	_, c := e.userSession(t, e.getUser(t, "alice"))
	e.clock.Add(LiveReadWindow + time.Second)
	hold(e.getUser(t, "alice"))
	live := CheckOptions{Cached: true, Live: true}
	reads := e.apiGets.Load()
	for range 100 {
		sess, err := b.Check(ctx, c.Value(), live)
		wantValid(t, sess, err)
	}
	if n := e.apiGets.Load() - reads; n != 200 {
		t.Errorf("%d reads past the cache for 100 checks, want the session and the user each time", n)
	}
	e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Status.CredentialGeneration++ })
	sess, err := b.Check(ctx, c.Value(), CheckOptions{Cached: true})
	wantValid(t, sess, err)
	_, err = b.Check(ctx, c.Value(), live)
	wantEnded(t, err, authz.ReasonCredentialsChanged)
}

// TestLiveCheckUnavailable: where nothing past the cache answers, the check says
// that it cannot tell, and does not take the cache's word.
func TestLiveCheckUnavailable(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.user(t, "alice")
	_, c := e.userSession(t, e.getUser(t, "alice"))
	broken := interceptor.NewClient(e.api, interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("no way to the API server")
		},
	})
	s := NewStore(Options{
		Namespace: ns, Client: e.api, APIReader: broken, Keys: e.ring, Tokens: token.NewStore(token.Options{Source: e.tokens}),
		Recorder: &audit.MemoryRecorder{}, Log: e.logs.logger(), Now: e.clock.Now,
	})
	sess, err := s.Check(ctx, c.Value(), CheckOptions{Cached: true})
	wantValid(t, sess, err)
	_, err = s.Check(ctx, c.Value(), CheckOptions{Live: true})
	var ae *authz.AuthError
	if !errors.As(err, &ae) || ae.Status != http.StatusServiceUnavailable {
		t.Errorf("got %v", err)
	}
}
