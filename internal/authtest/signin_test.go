// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/secrets"
)

// authorizer approves a sign-in at a fake provider as the person name
// and returns the callback URL (on publicURL).
type authorizer func(ctx context.Context, authURL, name string) (*url.URL, error)

// startProvider starts a sign-in with provider id on r and returns the
// provider's URL the browser is sent to.
func (b *browser) startProvider(r *replica, id string) string {
	b.t.Helper()
	a := b.get(r, "/auth/login/"+id)
	if a.code != http.StatusFound || strings.HasPrefix(a.loc, "/") {
		b.t.Fatalf("starting the sign-in with %s: %v (Location %s)", id, a, a.loc)
	}
	return a.loc
}

// callback is the provider's redirect back, sent to r as the cross-site
// navigation it is: with the Lax login cookie only.
func (b *browser) callback(r *replica, cb *url.URL) *answer {
	b.t.Helper()
	return b.do(r, call{
		method: http.MethodGet, path: r.api + cb.RequestURI(),
		only: []string{session.LoginCookie}, header: map[string]string{"Sec-Fetch-Site": "cross-site"},
	})
}

// providerSignIn signs name in with provider id: the start on start, the
// approval at the fake, the callback on back. It returns the callback's
// answer.
func (b *browser) providerSignIn(start, back *replica, id string, authorize authorizer, name string) *answer {
	b.t.Helper()
	loc := b.startProvider(start, id)
	cb, err := authorize(context.Background(), loc, name)
	if err != nil {
		b.t.Fatalf("approving %s at %s: %v", name, id, err)
	}
	return b.callback(back, cb)
}

// signedIn checks that a callback's answer ended in a session.
func signedIn(a *answer) error {
	if a.code != http.StatusFound || strings.Contains(a.loc, "signin_error") {
		return fmt.Errorf("the sign-in failed: %v (Location %s)", a, a.loc)
	}
	return nil
}

// signInError is the code of a failed callback's redirect ("" for none).
func signInError(a *answer) string {
	u, err := url.Parse(a.loc)
	if err != nil {
		return ""
	}
	return u.Query().Get("signin_error")
}

// mustProviderSignIn signs name in and fails the test unless a session
// came of it.
func (b *browser) mustProviderSignIn(start, back *replica, id string, authorize authorizer, name string) {
	b.t.Helper()
	if err := signedIn(b.providerSignIn(start, back, id, authorize, name)); err != nil {
		b.t.Fatal(err)
	}
}

// tokenSignIn types a shared token into the sign-in page on r.
func (b *browser) tokenSignIn(r *replica, token string) {
	b.t.Helper()
	expect(b.t, b.post(r, "/api/v1/auth/login/token", map[string]string{"token": token}), http.StatusOK)
}

// localUser is a local user as the person knows it: the password, the
// TOTP seed and the recovery codes.
type localUser struct {
	name     string
	password string
	seed     []byte
	recovery []string

	mu sync.Mutex
	// last is the step of the last code meshi took.
	last int64
}

// code is a TOTP code meshi takes now, and its step: the earliest step
// of meshi's window later than the last code taken. It waits for the
// next step when the window has none. The step before the current one
// is used only with 5 seconds left in the current step, so that the
// window does not move on before meshi checks it.
func (u *localUser) code() (string, int64) {
	for {
		u.mu.Lock()
		last := u.last
		u.mu.Unlock()
		now := time.Now()
		cur := totp.StepAt(now)
		left := time.Unix((cur+1)*30, 0).Sub(now)
		for _, s := range []int64{cur - 1, cur, cur + 1} {
			if s == cur-1 && left < 5*time.Second {
				continue
			}
			if s > last {
				return totp.CodeAt(u.seed, s), s
			}
		}
		time.Sleep(left + 100*time.Millisecond)
	}
}

// taken records that meshi took the code of step.
func (u *localUser) taken(step int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if step > u.last {
		u.last = step
	}
}

// wrongCode is a code no step of meshi's window has.
func (u *localUser) wrongCode() string {
	cur := totp.StepAt(time.Now())
	for s := cur + 100; ; s++ {
		c := totp.CodeAt(u.seed, s)
		clash := false
		for w := cur - 2; w <= cur+3; w++ {
			if totp.CodeAt(u.seed, w) == c {
				clash = true
			}
		}
		if !clash {
			return c
		}
	}
}

// signInStep is the answer of a sign-in step.
type signInStep struct {
	Next          string
	RecoveryCodes []string
}

// passwordStep sends the password step to r. The per-name limit (one
// attempt a second on each replica) answers 429: it tries again.
func (b *browser) passwordStep(r *replica, username, password string) *answer {
	b.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		a := b.post(r, "/api/v1/auth/login/password", map[string]string{"username": username, "password": password})
		if a.code != http.StatusTooManyRequests || time.Now().After(deadline) {
			return a
		}
		time.Sleep(time.Second)
	}
}

// localSignIn signs u in on r through every step meshi asks for: the
// code, the TOTP enrolment, the password change.
func (b *browser) localSignIn(r *replica, u *localUser) {
	b.t.Helper()
	a := expect(b.t, b.passwordStep(r, u.name, u.password), http.StatusOK)
	b.finishLocal(r, u, a)
}

// finishLocal goes through the steps after a's.
func (b *browser) finishLocal(r *replica, u *localUser, a *answer) {
	b.t.Helper()
	for range 5 {
		var st signInStep
		a.decode(b.t, &st)
		switch st.Next {
		case "done":
			return
		case "mfa":
			code, step := u.code()
			a = expect(b.t, b.post(r, "/api/v1/auth/login/mfa", map[string]string{"code": code}), http.StatusOK)
			u.taken(step)
		case "mfa-enrollment":
			e := expect(b.t, b.do(r, call{method: http.MethodPost, path: "/api/v1/auth/login/mfa-enrollment", body: struct{}{}, oneTime: true}), http.StatusOK)
			var out struct{ Secret, OTPAuthURI string }
			e.decode(b.t, &out)
			b.in.secret("TOTP secret of "+u.name, out.Secret)
			b.in.secret("otpauth URI of "+u.name, out.OTPAuthURI)
			seed, err := totp.DecodeSeed(out.Secret)
			if err != nil {
				b.t.Fatal(err)
			}
			// The last step taken stays: meshi takes only later steps
			// of the user, whatever the seed.
			u.seed = seed
			code, step := u.code()
			a = expect(b.t, b.do(r, call{method: http.MethodPost, path: "/api/v1/auth/login/mfa-enrollment/confirm", body: map[string]string{"code": code}, oneTime: true}), http.StatusOK)
			u.taken(step)
			var done signInStep
			a.decode(b.t, &done)
			b.in.secret("recovery code of "+u.name, done.RecoveryCodes...)
			u.recovery = done.RecoveryCodes
		case "password-change":
			pw := b.in.newPassword("password of " + u.name)
			a = expect(b.t, b.post(r, "/api/v1/auth/login/password-change", map[string]string{"newPassword": pw}), http.StatusOK)
			u.password = pw
		default:
			b.t.Fatalf("an unknown step: %v", a)
		}
	}
	b.t.Fatalf("the sign-in of %s did not end: %v", u.name, a)
}

// createUser creates a local user through the API as admin on r; the
// temporary password is the user's.
func (b *browser) createUser(r *replica, name string) *localUser {
	b.t.Helper()
	a := expect(b.t, b.do(r, call{method: http.MethodPost, path: "/api/v1/users", body: map[string]string{"name": name}, oneTime: true}), http.StatusCreated)
	var out struct{ TemporaryPassword string }
	a.decode(b.t, &out)
	b.in.secret("temporary password of "+name, out.TemporaryPassword)
	return &localUser{name: name, password: out.TemporaryPassword}
}

// bind creates a role binding through the API as admin on r.
func (b *browser) bind(r *replica, name, role string, namespaces []string, subjects ...map[string]string) {
	b.t.Helper()
	expect(b.t, b.post(r, "/api/v1/rolebindings", map[string]any{
		"name": name, "role": role, "namespaces": namespaces, "subjects": subjects,
	}), http.StatusCreated)
}

// userSubject is a binding's subject for the MeshiUser name.
func userSubject(name string) map[string]string {
	return map[string]string{"kind": "User", "name": name}
}

// bootstrapUser waits for the bootstrap user's Secret and returns the
// user with its one-time password.
func (in *installation) bootstrapUser() *localUser {
	in.t.Helper()
	var boot corev1.Secret
	eventually(in.t, "the bootstrap Secret", time.Minute, func() error {
		return in.client.Get(context.Background(), client.ObjectKey{Namespace: in.ns, Name: secrets.KubernetesSecretName(secrets.ItemBootstrap)}, &boot)
	})
	u := &localUser{name: string(boot.Data[local.KeyUsername]), password: string(boot.Data[local.KeyPassword])}
	in.secret("bootstrap password", u.password)
	if u.name == "" || u.password == "" {
		in.t.Fatal("the bootstrap Secret has no user name or password")
	}
	return u
}

// apiUser is a user as GET /api/v1/users/{name} shows it.
type apiUser struct {
	MFA                bool
	PasswordMustChange bool
	LockedUntil        *time.Time
}

// seen waits until replica r shows the user name as want has it (GET
// /api/v1/users/{name} with the browser's session, from r's cache). A
// local sign-in reads the user from the cache: one that starts before
// the cache has a reset fails at its next step, as the account changed
// meanwhile, and one that starts before it has the first password fails
// like one with a wrong password. On SQLite the replica that wrote need
// not be waited for (TestLateFeed).
func (b *browser) seen(r *replica, name, what string, want func(apiUser) bool) {
	b.t.Helper()
	eventually(b.t, "replica "+r.name+" sees "+name+" "+what, 10*time.Second, func() error {
		a := b.get(r, "/api/v1/users/"+name)
		var u apiUser
		if a.code != http.StatusOK || json.Unmarshal([]byte(a.body), &u) != nil || !want(u) {
			return fmt.Errorf("%v", a)
		}
		return nil
	})
}
