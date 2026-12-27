// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// secretEnv is an authenticator on the Secret of a database that a test can
// take away.
type secretEnv struct {
	t      *testing.T
	client client.WithWatch
	source Secret
	clock  *fakeClock
	logs   *logLines
	rec    *audit.MemoryRecorder
	store  *Store
	auth   *Authenticator

	mu      sync.Mutex
	reads   int
	creates int
	before  func(ctx context.Context) error // what happens to a read
}

func newSecretEnv(t *testing.T, data map[string]string) *secretEnv {
	t.Helper()
	e := &secretEnv{t: t, clock: newClock(), logs: &logLines{}, rec: &audit.MemoryRecorder{}}
	e.client = fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			e.mu.Lock()
			e.reads++
			before := e.before
			e.mu.Unlock()
			if before != nil {
				if err := before(ctx); err != nil {
					return err
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			e.mu.Lock()
			e.creates++
			e.mu.Unlock()
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	e.source = Secret{Reader: e.client, Namespace: "meshi"}
	if data != nil {
		e.create(data)
	}
	e.restart()
	return e
}

// restart is another meshi on the same database.
func (e *secretEnv) restart() {
	e.store = NewStore(Options{Source: e.source, Now: e.clock.Now, Log: e.logs.logger(), Recorder: e.rec})
	e.auth = NewAuthenticator(AuthenticatorOptions{
		Store: e.store, Recorder: e.rec, Log: e.logs.logger(), Now: e.clock.Now,
		Throttle: NewThrottle(ThrottleOptions{Now: e.clock.Now, Recorder: e.rec, Log: e.logs.logger()}),
	})
}

func (e *secretEnv) create(data map[string]string) {
	e.t.Helper()
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "meshi", Name: "meshi-api-tokens"}, Data: map[string][]byte{}}
	for k, v := range data {
		sec.Data[k] = []byte(v)
	}
	if err := e.client.Create(context.Background(), sec); err != nil {
		e.t.Fatal(err)
	}
}

// change changes the Secret, as another meshi or a command does.
func (e *secretEnv) change(fn func(data map[string][]byte)) {
	e.t.Helper()
	e.away(nil)
	sec := e.secret()
	fn(sec.Data)
	if err := e.client.Update(context.Background(), sec); err != nil {
		e.t.Fatal(err)
	}
}

func (e *secretEnv) secret() *corev1.Secret {
	e.t.Helper()
	sec := &corev1.Secret{}
	if err := e.client.Get(context.Background(), e.source.Key(), sec); err != nil {
		e.t.Fatal(err)
	}
	return sec
}

// away has every read do fn; nil is a database that answers.
func (e *secretEnv) away(fn func(ctx context.Context) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.before = fn
}

// down is the answer of a database that is away.
func down(context.Context) error {
	return apierrors.NewServiceUnavailable("the database does not answer")
}

// sealedAway is the answer of a database that is there, about a Secret whose key
// this meshi does not have.
func sealedAway(context.Context) error {
	return inprocess.Unreadable(http.StatusServiceUnavailable, "the key of a secret has not reached this meshi yet")
}

// ask asks with a bearer token, as role or for the error's code.
func (e *secretEnv) ask(token string) string {
	p, err := e.auth.Authenticate(request("192.0.2.10", "Bearer "+token))
	if err != nil {
		return asAuthError(e.t, err).Code
	}
	return string(p.TokenRole)
}

func (e *secretEnv) want(what string, tokens map[string]string) {
	e.t.Helper()
	for token, want := range tokens {
		if got := e.ask(token); got != want {
			e.t.Errorf("%s: a token is %s, want %s", what, got, want)
		}
	}
}

// TestSecretRead: a role has no token only when the database says so, and no
// error holds one.
func TestSecretRead(t *testing.T) {
	long := strings.Repeat("a", MaxFileSize+1)
	for _, c := range []struct {
		name       string
		data       map[string]string
		before     func(context.Context) error
		value      string
		notExist   bool
		away       bool
		unreadable bool
		otherError string
	}{
		{name: "a token", data: map[string]string{"admin": adminToken}, value: adminToken},
		{name: "an empty one", data: map[string]string{"admin": ""}},
		{name: "none", data: map[string]string{"viewer": viewerToken}, notExist: true},
		{name: "no Secret", notExist: true},
		{name: "too long", data: map[string]string{"admin": long}, otherError: "the key admin of the Secret meshi/meshi-api-tokens holds more than 4096 bytes"},
		{name: "the database is away", data: map[string]string{"admin": adminToken}, before: down, away: true},
		{name: "a Secret that cannot be opened", data: map[string]string{"admin": adminToken}, before: sealedAway, away: true, unreadable: true},
		{name: "another error", data: map[string]string{"admin": adminToken}, away: true,
			before: func(context.Context) error { return apierrors.NewInternalError(errors.New("the database failed")) }},
		{name: "no answer in time", data: map[string]string{"admin": adminToken}, away: true,
			before: func(context.Context) error { return context.DeadlineExceeded }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSecretEnv(t, c.data)
			e.away(c.before)
			value, version, err := e.source.Read(context.Background(), authz.RoleAdmin, "")
			if string(value) != c.value || (err == nil) != (version != "") {
				t.Errorf("Read: %q, version %q, %v", value, version, err)
			}
			if got := errors.Is(err, fs.ErrNotExist); got != c.notExist {
				t.Errorf("it is not there: %t (%v)", got, err)
			}
			if got := errors.Is(err, ErrUnavailable); got != c.away {
				t.Errorf("it cannot be read now: %t (%v)", got, err)
			}
			if got := errors.Is(err, errUnreadable); got != c.unreadable {
				t.Errorf("it is there and cannot be read: %t (%v)", got, err)
			}
			if c.otherError != "" && (err == nil || err.Error() != c.otherError) {
				t.Errorf("the error is %v, want %s", err, c.otherError)
			}
			if err != nil && !strings.Contains(err.Error(), "the Secret meshi/meshi-api-tokens") {
				t.Errorf("the error does not say where: %v", err)
			}
		})
	}
}

// TestSecretMake: the Secret is made with the name and the form of the
// chart's, once, and one that is there stays as somebody has left it.
func TestSecretMake(t *testing.T) {
	ctx := context.Background()
	e := newSecretEnv(t, nil)
	var made [8]bool
	var all sync.WaitGroup
	for i := range made {
		all.Go(func() {
			var err error
			if made[i], err = e.source.Make(ctx, e.client); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	n := 0
	for _, m := range made {
		if m {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d of %d starts at once made the tokens, want 1", n, len(made))
	}
	sec := e.secret()
	form := regexp.MustCompile(`^[A-Za-z0-9]{48}$`)
	if !form.Match(sec.Data["admin"]) || !form.Match(sec.Data["viewer"]) || string(sec.Data["admin"]) == string(sec.Data["viewer"]) || len(sec.Data) != 2 {
		t.Errorf("the tokens have another form: %d keys, %d and %d characters", len(sec.Data), len(sec.Data["admin"]), len(sec.Data["viewer"]))
	}
	if sec.Type != corev1.SecretTypeOpaque || sec.Labels["meshi.zhurko.de/system-secret"] != "true" || sec.Annotations["meshi.zhurko.de/system-item"] != "api/tokens" {
		t.Errorf("the Secret is %s with %v and %v", sec.Type, sec.Labels, sec.Annotations)
	}
	e.want("the new tokens", map[string]string{string(sec.Data["admin"]): "admin", string(sec.Data["viewer"]): "viewer"})

	// Another start makes it between the look and the write.
	e.away(func(context.Context) error { return apierrors.NewNotFound(corev1.Resource("secrets"), sec.Name) })
	if made, err := e.source.Make(ctx, e.client); made || err != nil {
		t.Errorf("beside another start: %t, %v", made, err)
	}
	e.away(nil)
	if after := e.secret(); after.ResourceVersion != sec.ResourceVersion {
		t.Error("the tokens of the other start are gone")
	}

	// Roles that are off stay off, and nothing is written for it.
	e.change(func(data map[string][]byte) { delete(data, "admin"); data["viewer"] = nil })
	e.creates = 0
	if made, err := e.source.Make(ctx, e.client); made || err != nil {
		t.Errorf("with a Secret without tokens: %t, %v", made, err)
	}
	if e.creates != 0 {
		t.Error("a Secret that is there costs a write at each start")
	}
	if sec := e.secret(); len(sec.Data["admin"])+len(sec.Data["viewer"]) != 0 {
		t.Error("the roles have tokens again")
	}

	e.away(down)
	if made, err := e.source.Make(ctx, e.client); made || !apierrors.IsServiceUnavailable(err) || e.creates != 0 {
		t.Errorf("without the database: %t, %v, %d writes", made, err, e.creates)
	}
}

// TestSecretAway: while the database is away, the tokens that were read last
// stay valid, nobody is refused as wrong who may be right, and nothing is
// recorded. What has changed meanwhile counts as soon as it is back.
func TestSecretAway(t *testing.T) {
	const newer = "newer-admin-token-for-tests-0123456789abcdef"
	e := newSecretEnv(t, map[string]string{"admin": adminToken, "viewer": viewerToken})
	good := map[string]string{adminToken: "admin", viewerToken: "viewer"}
	e.want("at the start", good)
	r := request("192.0.2.10", "Bearer "+adminToken)
	p, err := e.auth.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	events := len(e.rec.Events())

	e.change(func(data map[string][]byte) { data["admin"] = []byte(newer); delete(data, "viewer") })
	e.away(down)
	for range 200 { // a quarter of an hour, and more failures than the throttle lets through
		e.clock.Add(DefaultCheckInterval)
		e.want("without the database", good)
		e.want("without the database", map[string]string{newer: authz.CodeAuthUnavailable})
		if err := e.auth.Recheck(r, p); err != nil {
			t.Fatalf("a stream without the database: %v", err)
		}
	}
	if n := len(e.rec.Events()); n != events {
		t.Errorf("the audit log has %d events of it: %+v", n-events, e.rec.Events()[events:])
	}
	if roles, err := e.store.Enabled(context.Background()); len(roles) != 2 || err != nil {
		t.Errorf("roles %v, %v", roles, err)
	}
	if n := len(e.logs.containing("cannot be read now; those that were read last stay valid")); n != 1 {
		t.Errorf("the log says it %d times:\n%s", n, strings.Join(e.logs.all(), "\n"))
	}

	// A stream whose token is not the one that was read last ends as one that
	// begins does.
	if err := e.auth.Recheck(request("192.0.2.10", "Bearer "+newer), p); err == nil || asAuthError(t, err).Code != authz.CodeAuthUnavailable {
		t.Errorf("a stream of a newer token without the database: %v", err)
	}

	e.away(nil)
	e.clock.Add(DefaultCheckInterval)
	e.want("with the database again", map[string]string{newer: "admin", adminToken: authz.CodeInvalidToken, viewerToken: authz.CodeInvalidToken})
	if err := e.auth.Recheck(r, p); err == nil || asAuthError(t, err).Status != http.StatusUnauthorized {
		t.Errorf("a stream of the old token goes on: %v", err)
	}
	if n := len(e.logs.containing("can be read again")); n != 1 {
		t.Errorf("the log says %d times that it is back", n)
	}
	for _, line := range e.logs.all() {
		for _, secret := range []string{adminToken, viewerToken, newer} {
			if strings.Contains(line, secret) {
				t.Errorf("a line of the log has a token: %s", line)
			}
		}
	}
}

// TestSecretNeverRead: a meshi that has not read the tokens yet answers 503,
// and does not say that there are none.
func TestSecretNeverRead(t *testing.T) {
	ctx := context.Background()
	e := newSecretEnv(t, map[string]string{"admin": adminToken})
	e.away(down)
	for range 100 {
		e.clock.Add(DefaultCheckInterval)
		e.want("never read", map[string]string{adminToken: authz.CodeAuthUnavailable, "not-a-token-of-any-role-000000000000": authz.CodeAuthUnavailable})
	}
	_, err := e.auth.Authenticate(request("192.0.2.10", "Bearer "+adminToken))
	if ae := asAuthError(t, err); ae.Status != http.StatusServiceUnavailable || ae.RetryAfter != DefaultCheckInterval || strings.Contains(ae.Message, "database") {
		t.Errorf("the answer is %+v", ae)
	}
	if roles, err := e.store.Enabled(ctx); len(roles) != 0 || !errors.Is(err, ErrUnavailable) {
		t.Errorf("roles %v, %v", roles, err)
	}
	if got := e.store.State(ctx, authz.RoleAdmin); got != StateUnread {
		t.Errorf("the state is %q", got)
	}
	if ev := e.rec.Events(); len(ev) != 0 {
		t.Errorf("the audit log has %+v", ev)
	}
	if lines := e.logs.all(); len(lines) != 1 {
		t.Errorf("the log has\n%s", strings.Join(lines, "\n"))
	}
	// What is no token at any time is refused as always.
	if _, err := e.auth.Authenticate(request("192.0.2.10", "Basic "+adminToken)); asAuthError(t, err).Code != authz.CodeInvalidToken {
		t.Errorf("another scheme: %v", err)
	}

	e.away(nil)
	e.clock.Add(DefaultCheckInterval)
	e.want("read", map[string]string{adminToken: "admin", viewerToken: authz.CodeInvalidToken})
}

// TestSecretDeleted: a database that answers that the Secret is gone turns
// the roles off, as a file that is gone does.
func TestSecretDeleted(t *testing.T) {
	e := newSecretEnv(t, map[string]string{"admin": adminToken, "viewer": viewerToken})
	e.want("at the start", map[string]string{adminToken: "admin"})
	if err := e.client.Delete(context.Background(), e.secret()); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(DefaultCheckInterval)
	e.want("without the Secret", map[string]string{adminToken: authz.CodeInvalidToken, viewerToken: authz.CodeInvalidToken})
	if n := len(e.logs.containing(`token not found; the role is off`)); n != 2 {
		t.Errorf("the log says it %d times:\n%s", n, strings.Join(e.logs.all(), "\n"))
	}
}

// TestSecretReadOutlivesRequest: whoever breaks off a request does not keep
// the store from reading, and with that an old token alive.
func TestSecretReadOutlivesRequest(t *testing.T) {
	e := newSecretEnv(t, map[string]string{"admin": adminToken})
	e.want("at the start", map[string]string{adminToken: "admin"})
	e.change(func(data map[string][]byte) { delete(data, "admin") })
	e.away(func(ctx context.Context) error { return ctx.Err() })
	e.clock.Add(DefaultCheckInterval)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok, err := e.store.Authenticate(gone, adminToken); ok || err != nil {
		t.Errorf("a request that was broken off kept the old token: %t, %v", ok, err)
	}
}

// TestSecretHangs: a database that says nothing holds up one request in a
// while, for seconds, and no other.
func TestSecretHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newSecretEnv(t, map[string]string{"admin": adminToken})
		e.clock = nil
		e.store = NewStore(Options{Source: e.source})
		e.auth = NewAuthenticator(AuthenticatorOptions{Store: e.store})
		e.want("at the start", map[string]string{adminToken: "admin"})
		e.away(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
		var held int
		var longest time.Duration
		start := time.Now()
		for time.Since(start) < time.Minute {
			began := time.Now()
			e.want("while the database hangs", map[string]string{adminToken: "admin"})
			if took := time.Since(began); took > 0 {
				held++
				longest = max(longest, took)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if longest > secretTimeout || held > int(time.Minute/(DefaultCheckInterval+secretTimeout))+1 {
			t.Errorf("%d requests waited in a minute, %s at most", held, longest)
		}
	})
}

// TestSecretAfterIdle: when nobody has asked for a while, the tokens of then
// do not count for those that come while the first one reads.
func TestSecretAfterIdle(t *testing.T) {
	e := newSecretEnv(t, map[string]string{"admin": adminToken})
	e.want("at the start", map[string]string{adminToken: "admin"})
	e.change(func(data map[string][]byte) { delete(data, "admin") })
	e.clock.Add(time.Hour)
	reading, goOn := make(chan struct{}, 100), make(chan struct{})
	e.away(func(context.Context) error { reading <- struct{}{}; <-goOn; return nil })
	answers := make(chan string, 10)
	ask := func() { answers <- e.ask(adminToken) }
	go ask()
	<-reading
	for range cap(answers) - 1 {
		go ask()
	}
	select {
	case got := <-answers:
		t.Errorf("a request did not wait for the tokens of now: %s", got)
		answers <- got
	case <-time.After(100 * time.Millisecond):
	}
	close(goOn)
	for range cap(answers) {
		if got := <-answers; got != authz.CodeInvalidToken {
			t.Errorf("a token that was taken away an hour ago is %s", got)
		}
	}
}

// TestSecretUnasked: the tokens are read also while nobody asks for them. When
// the database goes away then, those count that it had, and not the ones of the
// last request, days ago.
func TestSecretUnasked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const newer = "newer-admin-token-for-tests-0123456789abcdef"
		e := newSecretEnv(t, map[string]string{"admin": adminToken, "viewer": viewerToken})
		e.store = NewStore(Options{Source: e.source, Log: e.logs.logger(), Recorder: e.rec})
		e.auth = NewAuthenticator(AuthenticatorOptions{Store: e.store, Recorder: e.rec})
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan error)
		go func() { ended <- e.auth.Start(ctx) }()
		e.want("at the start", map[string]string{adminToken: "admin", viewerToken: "viewer"})
		time.Sleep(time.Hour)
		e.change(func(data map[string][]byte) { data["admin"] = []byte(newer); delete(data, "viewer") })
		time.Sleep(2 * DefaultCheckInterval)
		e.away(down)
		time.Sleep(time.Hour)
		e.want("without the database", map[string]string{newer: "admin", adminToken: authz.CodeAuthUnavailable, viewerToken: authz.CodeAuthUnavailable})
		// Two reads each time, which nobody else has asked for.
		e.mu.Lock()
		reads := e.reads
		e.mu.Unlock()
		if want := 2 * int(time.Hour/DefaultCheckInterval); reads < want || reads > 2*want+10 {
			t.Errorf("%d reads in two hours, of which the database was there for one", reads)
		}
		stop()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	})
}

// TestSecretGap: a meshi that has not looked for a while, as on a machine that
// slept, does not know whether the tokens were still valid when the database went
// away. Until it can read them, it lets nobody in, and refuses nobody.
func TestSecretGap(t *testing.T) {
	ctx := context.Background()
	const newer = "newer-admin-token-for-tests-0123456789abcdef"
	for _, gap := range []time.Duration{2 * DefaultCheckInterval, maxGap * DefaultCheckInterval, 48 * time.Hour} {
		t.Run(gap.String(), func(t *testing.T) {
			e := newSecretEnv(t, map[string]string{"admin": adminToken, "viewer": viewerToken})
			e.want("at the start", map[string]string{adminToken: "admin", viewerToken: "viewer"})
			events := len(e.rec.Events())
			e.change(func(data map[string][]byte) { data["admin"] = []byte(newer) })
			e.away(down)
			e.clock.Add(gap)
			lost := gap >= maxGap*DefaultCheckInterval
			want := map[string]string{adminToken: "admin", viewerToken: "viewer", newer: authz.CodeAuthUnavailable}
			enabled, state, gauge, says := 2, StateOK, 1.0, "those that were read last stay valid"
			if lost {
				want[adminToken], want[viewerToken] = authz.CodeAuthUnavailable, authz.CodeAuthUnavailable
				enabled, state, gauge, says = 0, StateUnread, 0, "until they can be read, nobody can use one"
			}
			for range 100 {
				e.want("without the database", want)
				e.clock.Add(DefaultCheckInterval)
			}
			if roles, err := e.store.Enabled(ctx); len(roles) != enabled || errors.Is(err, ErrUnavailable) != lost {
				t.Errorf("roles %v, %v", roles, err)
			}
			if got := e.store.State(ctx, authz.RoleViewer); got != state {
				t.Errorf("the state is %q, want %q", got, state)
			}
			if ok, err := e.store.HasFingerprint(ctx, authz.RoleViewer, []byte("k"), Fingerprint([]byte("k"), viewerToken)); ok == lost || errors.Is(err, ErrUnavailable) != lost {
				t.Errorf("the fingerprint of the viewer's token: %t, %v", ok, err)
			}
			if got := gaugeValue(t, tokenFiles, "viewer", string(StateOK)); got != gauge {
				t.Errorf("the metric says %v, want %v", got, gauge)
			}
			if n := len(e.logs.containing("the shared tokens cannot be read now")); n != 1 || len(e.logs.containing(says)) != 1 {
				t.Errorf("the log says it %d times:\n%s", n, strings.Join(e.logs.all(), "\n"))
			}
			if n := len(e.rec.Events()); n != events {
				t.Errorf("the audit log has %+v", e.rec.Events()[events:])
			}

			e.away(nil)
			e.clock.Add(DefaultCheckInterval)
			e.want("with the database again", map[string]string{newer: "admin", viewerToken: "viewer"})
			if got := gaugeValue(t, tokenFiles, "viewer", string(StateOK)); got != 1 {
				t.Errorf("with the database again the metric says %v", got)
			}
			// Only the one that has changed is news.
			if ev := e.rec.Events()[events:]; len(ev) != 1 || ev[0].Target.Name != "admin" {
				t.Errorf("the audit log has %+v", ev)
			}
			e.want("with the database again", map[string]string{adminToken: authz.CodeInvalidToken})
		})
	}
}

// TestSecretUnreadable: the database is there, and this meshi cannot open the
// Secret. That may stay so for days, in which others see a token change. So no
// token counts here, and none is wrong, whether the database was away before or
// not.
func TestSecretUnreadable(t *testing.T) {
	for _, before := range []bool{false, true} {
		e := newSecretEnv(t, map[string]string{"admin": adminToken, "viewer": viewerToken})
		e.want("at the start", map[string]string{adminToken: "admin", viewerToken: "viewer"})
		events := len(e.rec.Events())
		if before {
			e.away(down)
			e.clock.Add(DefaultCheckInterval)
			e.want("without the database", map[string]string{adminToken: "admin"})
		}
		none := map[string]string{adminToken: authz.CodeAuthUnavailable, viewerToken: authz.CodeAuthUnavailable}
		e.away(sealedAway)
		for range 50 {
			e.clock.Add(DefaultCheckInterval)
			e.want("with a Secret that cannot be opened", none)
		}
		if lines := e.logs.containing("until they can be read, nobody can use one"); len(lines) != 1 || !strings.Contains(lines[0], "the key of a secret has not reached this meshi yet") {
			t.Errorf("the log says it %d times:\n%s", len(lines), strings.Join(e.logs.all(), "\n"))
		}
		// What was forgotten does not come back with an outage.
		e.away(down)
		e.clock.Add(DefaultCheckInterval)
		e.want("without the database after it", none)
		if n := len(e.rec.Events()); n != events {
			t.Errorf("the audit log has %+v", e.rec.Events()[events:])
		}
		e.away(nil)
		e.clock.Add(DefaultCheckInterval)
		e.want("once it can be opened", map[string]string{adminToken: "admin", viewerToken: "viewer"})
	}
}

// TestSecretChangedElsewhere: a token that another meshi takes already is no
// wrong one here, nor is a session wrong that was made with it. Whoever comes
// with wrong ones costs one look in a second.
func TestSecretChangedElsewhere(t *testing.T) {
	const newer = "newer-admin-token-for-tests-0123456789abcdef"
	const wrong = "not-a-token-of-any-role-000000000000"
	ctx, key := context.Background(), []byte("k")
	e := newSecretEnv(t, map[string]string{"admin": adminToken, "viewer": viewerToken})
	e.want("at the start", map[string]string{adminToken: "admin"})
	e.change(func(data map[string][]byte) { data["admin"] = []byte(newer) })
	e.clock.Add(RereadInterval)
	e.want("a second after it has changed", map[string]string{newer: "admin"})
	if n := len(e.rec.Named(audit.TokenFailure)); n != 0 {
		t.Errorf("%d tokens were refused", n)
	}
	e.change(func(data map[string][]byte) { data["admin"] = []byte(adminToken) })
	e.clock.Add(RereadInterval)
	if ok, err := e.store.HasFingerprint(ctx, authz.RoleAdmin, key, Fingerprint(key, adminToken)); !ok || err != nil {
		t.Errorf("a session of the changed token: %t, %v", ok, err)
	}
	if err := e.auth.Recheck(request("192.0.2.10", "Bearer "+newer), authz.NewTokenPrincipal(authz.RoleAdmin)); err == nil {
		t.Error("a stream of the token of before goes on")
	}

	before := e.reads
	const seconds = 20
	for range seconds {
		for i := range 5 {
			if role, ok, err := e.store.Lookup(ctx, wrong); ok || err != nil {
				t.Fatalf("a wrong token is %q (%v)", role, err)
			}
			if ok, err := e.store.HasFingerprint(ctx, authz.RoleViewer, key, fmt.Sprint(i)); ok || err != nil {
				t.Fatalf("a wrong fingerprint: %t, %v", ok, err)
			}
			e.clock.Add(RereadInterval / 5)
		}
	}
	if n := e.reads - before; n > 2*(seconds+1) { // one for each role
		t.Errorf("wrong tokens made meshi read %d times in %d seconds", n, seconds)
	}
	// Nor do they make it ask a database that is away.
	e.away(down)
	e.clock.Add(DefaultCheckInterval)
	before = e.reads
	for range 4 {
		e.want("a wrong token without the database", map[string]string{wrong: authz.CodeAuthUnavailable})
		e.clock.Add(RereadInterval)
	}
	if n := e.reads - before; n != 1 {
		t.Errorf("without the database, wrong tokens made meshi read %d times", n)
	}
}

// TestSecretCommands: what the commands show and replace. The other role keeps
// its token, and no error has one in it.
func TestSecretCommands(t *testing.T) {
	ctx := context.Background()
	verifier := VerifierPrefix + strings.Repeat("0a", 32)
	for _, c := range []struct {
		name   string
		data   map[string]string
		before func(context.Context) error
		has    bool
		shown  string // or a part of the error
		had    bool
	}{
		{name: "no Secret", shown: "the role admin has no token: there is none in the key admin of the Secret meshi/meshi-api-tokens"},
		{name: "no key", data: map[string]string{"viewer": viewerToken}, shown: "the role admin has no token"},
		{name: "an empty one", data: map[string]string{"admin": " \n", "viewer": viewerToken}, shown: "the role admin has no token"},
		{name: "too short", data: map[string]string{"admin": "tiny!", "viewer": viewerToken}, has: true, had: true, shown: "holds 5 characters, which is too short for a token: the role admin is off"},
		{name: "a digest", data: map[string]string{"admin": verifier, "viewer": viewerToken}, has: true, had: true, shown: "holds only the SHA-256 of the token"},
		{name: "a token", data: map[string]string{"admin": adminToken + "\n", "viewer": viewerToken}, has: true, had: true, shown: adminToken},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSecretEnv(t, c.data)
			if has, err := e.source.Has(ctx, authz.RoleAdmin); has != c.has || err != nil {
				t.Errorf("Has: %t, %v", has, err)
			}
			shown, err := e.source.Show(ctx, authz.RoleAdmin)
			if err != nil {
				if shown != "" || strings.Contains(err.Error(), verifier) || strings.Contains(err.Error(), "tiny!") {
					t.Errorf("Show: %q, %v", shown, err)
				}
				shown = err.Error()
			}
			if !strings.Contains(shown, c.shown) || err == nil && shown != c.shown {
				t.Errorf("Show: %q, want %q", shown, c.shown)
			}
			had, err := e.source.Replace(ctx, e.client, authz.RoleAdmin)
			if had != c.had || err != nil {
				t.Fatalf("Replace: %t, %v", had, err)
			}
			next, err := e.source.Show(ctx, authz.RoleAdmin)
			if err != nil || len(next) != secretTokenLength || next == c.shown {
				t.Errorf("after Replace: %d characters, %v", len(next), err)
			}
			if got := string(e.secret().Data["viewer"]); got != c.data["viewer"] {
				t.Error("the other role has another token")
			}
			if again, err := e.source.Replace(ctx, e.client, authz.RoleAdmin); !again || err != nil {
				t.Errorf("another Replace: %t, %v", again, err)
			}
		})
	}
}

// TestSecretReplaceBeside: a write of another meshi between the look and the
// write costs no token, a Secret that nobody can open makes room for a new one,
// and a database that is away keeps everything.
func TestSecretReplaceBeside(t *testing.T) {
	ctx := context.Background()
	const newer = "newer-viewer-token-for-tests-0123456789abcdef"
	e := newSecretEnv(t, map[string]string{"admin": adminToken, "viewer": viewerToken})
	writes := 0
	beside := interceptor.NewClient(e.client, interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if writes++; writes == 1 {
				e.change(func(data map[string][]byte) { data["viewer"] = []byte(newer) })
			}
			return c.Update(ctx, obj, opts...)
		},
	})
	if had, err := e.source.Replace(ctx, beside, authz.RoleAdmin); !had || err != nil || writes != 2 {
		t.Fatalf("beside another write: %t, %v, %d writes", had, err, writes)
	}
	if sec := e.secret(); string(sec.Data["viewer"]) != newer || string(sec.Data["admin"]) == adminToken {
		t.Error("the write of the other meshi is lost, or that of this one")
	}

	before := e.secret().ResourceVersion
	e.away(down)
	if _, err := e.source.Replace(ctx, e.client, authz.RoleAdmin); !apierrors.IsServiceUnavailable(err) {
		t.Errorf("without the database: %v", err)
	}
	if _, err := e.source.Has(ctx, authz.RoleAdmin); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Has without the database: %v", err)
	}
	e.away(nil)
	if after := e.secret().ResourceVersion; after != before {
		t.Error("without the database something has changed")
	}

	e.away(sealedAway)
	if had, err := e.source.Replace(ctx, e.client, authz.RoleAdmin); !had || err != nil {
		t.Errorf("with a Secret that cannot be opened: %t, %v", had, err)
	}
	e.away(nil)
	if sec := e.secret(); len(sec.Data) != 1 || len(sec.Data["admin"]) != secretTokenLength {
		t.Errorf("the new Secret has %d keys", len(sec.Data))
	}
}
