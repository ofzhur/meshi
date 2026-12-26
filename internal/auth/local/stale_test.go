// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// staleCache is the cache of a replica that has not seen the last
// writes to some users yet: Get gives the copy it holds for them. Reads
// past the cache (the API reader) see the writes.
type staleCache struct {
	client.Client
	mu   sync.Mutex
	held map[string]*authv1alpha1.MeshiUser
}

func (c *staleCache) hold(u *authv1alpha1.MeshiUser) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil {
		c.held = map[string]*authv1alpha1.MeshiUser{}
	}
	c.held[u.Name] = u.DeepCopy()
}

func (c *staleCache) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if u, ok := obj.(*authv1alpha1.MeshiUser); ok {
		c.mu.Lock()
		h := c.held[key.Name]
		c.mu.Unlock()
		if h != nil {
			h.DeepCopyInto(u)
			return nil
		}
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// staleReplica is a second replica on e's objects whose cache holds the
// users as they were when hold was called.
func (e *testEnv) staleReplica() (*Service, *staleCache) {
	e.t.Helper()
	cache := &staleCache{Client: e.c}
	sealer := session.NewSealer(testKeys{}, e.clock.Now)
	s, err := New(Options{
		Namespace: testNS,
		Client:    cache,
		APIReader: e.c,
		Secrets:   e.store,
		Sealer:    StepCookie(sealer, func() string { return "__Host-meshi-step" }),
		Throttle:  e.thr,
		Bindings:  e.authz,
		NameKey:   audit.NameKeyFunc(func() ([]byte, bool) { return []byte("audit-name-key"), true }),
		Recorder:  e.rec,
		Log:       e.logs.logger(),
		Now:       e.clock.Now,
		Sleep:     e.clock.Sleep,
		Hash:      password.Options{Argon2: &password.Argon2Params{Memory: 8, Time: 1, Threads: 1}},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := s.SetConfig(e.cfg); err != nil {
		e.t.Fatal(err)
	}
	return s, cache
}

// The password step on a replica whose cache is behind a reset, a
// disable or a lockout made on another replica: the sign-in goes on with
// the user as the API server has it, never as the cache had it.
func TestPasswordStepWithStaleCache(t *testing.T) {
	t.Run("reset: the temporary password must be changed", func(t *testing.T) {
		e := newEnv(t, authYAML("mfa: {required: false}", adminBinding))
		e.addUser("admin", userSpec{})
		e.addUser("alice", userSpec{})
		b, cache := e.staleReplica()
		cache.hold(e.user("alice"))

		tp, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "alice", Reason: "ticket 7", Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		e.secret(tp.Password)
		e.clock.Add(1e9)
		res, err := b.Password(e.ctx, PasswordInput{Username: "alice", Password: tp.Password, Origin: origin})
		if err != nil {
			t.Fatalf("password step with the temporary password: %v", err)
		}
		if res.Next != NextPasswordChange {
			t.Fatalf("next %q after a temporary password, want %q (signed in: %v)", res.Next, NextPasswordChange, res.SignIn != nil)
		}
		// The change goes on on the same replica, which reads the user
		// past its cache for every later step.
		res, err = b.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: e.newPassword(), Origin: origin})
		if err != nil || res.Next != NextDone {
			t.Fatalf("password change: %+v %v", res, err)
		}
		if u := e.user("alice"); res.SignIn.User.Status.CredentialGeneration != u.Status.CredentialGeneration || u.Status.Password.MustChange {
			t.Errorf("after the change: session generation %d, user %+v", res.SignIn.User.Status.CredentialGeneration, u.Status)
		}
	})

	t.Run("disabled: no sign-in", func(t *testing.T) {
		e := newEnv(t, authYAML("mfa: {required: false}", ""))
		alice := e.addUser("alice", userSpec{})
		b, cache := e.staleReplica()
		cache.hold(e.user("alice"))

		u := e.user("alice")
		u.Spec.Disabled = true
		if err := e.c.Update(e.ctx, u); err != nil {
			t.Fatal(err)
		}
		e.clock.Add(1e9)
		res, err := b.Password(e.ctx, PasswordInput{Username: "alice", Password: alice.password, Origin: origin})
		if err == nil {
			t.Fatalf("a disabled user passed the password step: %+v (signed in: %v)", res, res.SignIn != nil)
		}
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeUserDisabled)
		if n := len(e.rec.Named(audit.LoginSuccess)); n != 0 {
			t.Errorf("%d auth.login.success events for a disabled user", n)
		}
	})

	t.Run("locked: no sign-in", func(t *testing.T) {
		e := newEnv(t, authYAML("mfa: {required: false}\nlockout: {attempts: 3, duration: 30m}", ""))
		alice := e.addUser("alice", userSpec{})
		b, cache := e.staleReplica()
		cache.hold(e.user("alice"))

		for range 3 {
			_, _ = e.password("alice", "wrong-password-"+alice.name)
		}
		if !locked(e.user("alice"), e.clock.Now()) {
			t.Fatal("alice is not locked")
		}
		e.clock.Add(1e9)
		res, err := b.Password(e.ctx, PasswordInput{Username: "alice", Password: alice.password, Origin: origin})
		if err == nil {
			t.Fatalf("a locked user passed the password step: %+v", res)
		}
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
		if n := len(e.rec.Named(audit.LoginSuccess)); n != 0 {
			t.Errorf("%d auth.login.success events for a locked user", n)
		}
	})
}

// A reset or a disable between the factors' checks and the write that
// ends the sign-in: the write is a check-and-set, and the sign-in starts
// again (401 invalid_session) rather than ending with a session of the
// generation before the reset, or of a disabled user.
func TestChangedDuringTheSignIn(t *testing.T) {
	for _, change := range []string{"reset", "disable"} {
		t.Run(change, func(t *testing.T) {
			var uids atomic.Int64
			var changeFirst atomic.Bool
			c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithStatusSubresource(&authv1alpha1.MeshiUser{}).
				WithInterceptorFuncs(interceptor.Funcs{
					Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if obj.GetUID() == "" {
							obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uids.Add(1))))
						}
						return c.Create(ctx, obj, opts...)
					},
					// Another replica writes the user just before this
					// status write.
					SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
						if changeFirst.CompareAndSwap(true, false) {
							u := &authv1alpha1.MeshiUser{}
							if err := c.Get(ctx, client.ObjectKeyFromObject(obj), u); err != nil {
								return err
							}
							if change == "reset" {
								u.Status.CredentialGeneration++
								if err := c.Status().Update(ctx, u); err != nil {
									return err
								}
							} else {
								u.Spec.Disabled = true
								if err := c.Update(ctx, u); err != nil {
									return err
								}
							}
						}
						return c.SubResource(sub).Update(ctx, obj, opts...)
					},
				}).Build()
			e := newEnvWith(t, authYAML("mfa: {required: false}", ""), c)
			alice := e.addUser("alice", userSpec{})
			changeFirst.Store(true)
			res, err := e.password("alice", alice.password)
			if err == nil {
				t.Fatalf("the sign-in ended across a %s: %+v", change, res)
			}
			wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
			if n := len(e.rec.Named(audit.LoginSuccess)); n != 0 {
				t.Errorf("%d auth.login.success events", n)
			}
			if u := e.user("alice"); u.Status.LastSignIn != nil {
				t.Errorf("the sign-in was recorded: %+v", u.Status.LastSignIn)
			}
		})
	}
}

// liveHook is an API reader that runs before once, just before its
// first read of a user: another replica writes the user then.
type liveHook struct {
	client.Reader
	once   sync.Once
	before func()
}

func (h *liveHook) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*authv1alpha1.MeshiUser); ok {
		h.once.Do(h.before)
	}
	return h.Reader.Get(ctx, key, obj, opts...)
}

// A new password between the password's check and the read of the user
// past the cache: the step must not carry the generation of the new
// password for a check of the old one. The sign-in starts again (401
// invalid_session), as when the change comes after.
func TestNewPasswordDuringThePasswordCheck(t *testing.T) {
	t.Run("reset of a user with TOTP", func(t *testing.T) {
		e := newEnv(t, authYAML("mfa: {required: false}", adminBinding))
		e.addUser("admin", userSpec{})
		alice := e.addUser("alice", userSpec{totp: true})
		b, _ := e.staleReplica()
		b.api = &liveHook{Reader: e.c, before: func() {
			tp, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "alice", Reason: "ticket 7", Origin: origin})
			if err != nil {
				t.Error(err)
				return
			}
			e.secret(tp.Password)
		}}
		e.clock.Add(1e9)
		res, err := b.Password(e.ctx, PasswordInput{Username: "alice", Password: alice.password, Origin: origin})
		if err == nil {
			next := res.Next
			if res, err := b.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(alice.seed), Origin: origin}); err == nil {
				next = res.Next
			}
			t.Fatalf("the password from before the reset went on, then the code: %q", next)
		}
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	})

	t.Run("own change of a user without TOTP", func(t *testing.T) {
		e := newEnv(t, authYAML("mfa: {required: false}", ""))
		alice := e.addUser("alice", userSpec{})
		b, _ := e.staleReplica()
		b.api = &liveHook{Reader: e.c, before: func() {
			p := &authz.Principal{Name: "user:alice", Kind: authz.KindUser, User: "alice", UserUID: alice.uid, Method: authz.MethodLocal}
			if _, err := e.svc.ChangeOwnPassword(e.ctx, OwnPasswordInput{Principal: p, Current: alice.password, NewPassword: e.newPassword(), Origin: origin}); err != nil {
				t.Error(err)
			}
		}}
		e.clock.Add(1e9)
		res, err := b.Password(e.ctx, PasswordInput{Username: "alice", Password: alice.password, Origin: origin})
		if err == nil {
			t.Fatalf("the password from before the change gave %q (session: %v)", res.Next, res.SignIn != nil)
		}
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
		if n := len(e.rec.Named(audit.LoginSuccess)); n != 0 {
			t.Errorf("%d auth.login.success events", n)
		}
	})
}

// raisingClient is the API server of the tests: once raise is set, the
// next status write of a user comes after another replica raised the
// user's credential generation.
func raisingClient(t *testing.T, raise *atomic.Bool) client.Client {
	var uids atomic.Int64
	return fake.NewClientBuilder().WithScheme(newScheme(t)).WithStatusSubresource(&authv1alpha1.MeshiUser{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetUID() == "" {
					obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uids.Add(1))))
				}
				return c.Create(ctx, obj, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				if raise.CompareAndSwap(true, false) {
					u := &authv1alpha1.MeshiUser{}
					if err := c.Get(ctx, client.ObjectKeyFromObject(obj), u); err != nil {
						return err
					}
					u.Status.CredentialGeneration++
					if err := c.Status().Update(ctx, u); err != nil {
						return err
					}
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).Build()
}

// A new credential generation (another replica's reset or password
// change) just before a step writes the user: the step must not take
// the new generation for the sign-in it checked before. The sign-in
// starts again (401 invalid_session).
func TestChangedDuringALaterStep(t *testing.T) {
	for _, step := range []string{"totp", "recovery", "password change", "enrolment"} {
		t.Run(step, func(t *testing.T) {
			var raise atomic.Bool
			mfa := "mfa: {required: false}"
			if step == "enrolment" {
				mfa = "mfa: {required: true}"
			}
			e := newEnvWith(t, authYAML(mfa, ""), raisingClient(t, &raise))
			alice := e.addUser("alice", userSpec{totp: step == "totp" || step == "recovery", temporary: step == "password change"})
			res := e.mustPassword("alice", alice.password)
			var err error
			switch step {
			case "totp", "recovery":
				in := MFAInput{Step: res.Step, Origin: origin}
				if step == "totp" {
					in.Code = e.code(alice.seed)
				} else {
					in.RecoveryCode = alice.codes[0]
				}
				raise.Store(true)
				res, err = e.svc.MFA(e.ctx, in)
			case "password change":
				raise.Store(true)
				res, err = e.svc.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: e.newPassword(), Origin: origin})
			case "enrolment":
				en, eerr := e.svc.StartEnrollment(e.ctx, StepInput{Step: res.Step, Origin: origin})
				if eerr != nil {
					t.Fatal(eerr)
				}
				e.secret(en.Secret)
				seed, derr := totp.DecodeSeed(en.Secret)
				if derr != nil {
					t.Fatal(derr)
				}
				raise.Store(true)
				res, err = e.svc.ConfirmEnrollment(e.ctx, CodeInput{Step: en.Step, Code: e.code(seed), Origin: origin})
			}
			if err == nil {
				t.Fatalf("the sign-in ended across a new generation: next %q", res.Next)
			}
			wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
			if n := len(e.rec.Named(audit.LoginSuccess)); n != 0 {
				t.Errorf("%d auth.login.success events", n)
			}
		})
	}
}

// The database loses the reset of a password (docs/design.md, "After a
// failover"), and somebody does it again: the user has the generation of
// the lost one then. Whoever had passed the password step with the lost
// temporary password starts again (401 invalid_session) at the code step,
// which takes nothing: the same code works with the password that counts.
func TestStepOfALostPassword(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", adminBinding))
	e.addUser("admin", userSpec{})
	alice := e.addUser("alice", userSpec{totp: true})
	reset := func() string {
		tp, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "alice", Reason: "ticket 7", Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		e.secret(tp.Password)
		return tp.Password
	}
	before, data := e.user("alice"), e.credentials(alice.uid)
	step := e.mustPassword("alice", reset())
	if step.Next != NextMFA {
		t.Fatalf("next %q", step.Next)
	}
	gen := e.user("alice").Status.CredentialGeneration

	u, ref := e.user("alice"), e.svc.credentialsRef(alice.uid)
	u.Status = before.Status
	if err := e.c.Status().Update(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	meta, err := e.store.Head(e.ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Update(e.ctx, ref, data, e.svc.ownerOf(u), meta.Version); err != nil {
		t.Fatal(err)
	}
	again := reset()
	if got := e.user("alice").Status.CredentialGeneration; got != gen {
		t.Fatalf("generation %d after the second reset, %d after the lost one", got, gen)
	}

	code := e.code(alice.seed)
	for _, in := range []MFAInput{{Code: code}, {RecoveryCode: alice.codes[0]}} {
		in.Step, in.Origin = step.Step, origin
		res, err := e.svc.MFA(e.ctx, in)
		if err == nil {
			t.Fatalf("the step of the lost password went on: next %q", res.Next)
		}
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	}
	if st := e.user("alice").Status; st.FailedAttempts != 0 || st.MFA.RecoveryCodesLeft != before.Status.MFA.RecoveryCodesLeft {
		t.Errorf("the refused codes counted: %+v", st)
	}
	res, err := e.svc.MFA(e.ctx, MFAInput{Step: e.mustPassword("alice", again).Step, Code: code, Origin: origin})
	if err != nil || res.Next != NextPasswordChange {
		t.Fatalf("with the password that counts: %+v, %v", res, err)
	}
}
