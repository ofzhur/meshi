// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	dto "github.com/prometheus/client_model/go"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/session/ulid"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

const ns = "meshi-system"

// t0 is the tests' "now".
var t0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

const (
	adminToken  = "MESHI-LEAK-admin-token-for-session-tests-0123456789"
	viewerToken = "MESHI-LEAK-viewer-token-for-session-tests-012345678"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 10})
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// tokenSource is a token.Source in memory.
type tokenSource struct {
	mu      sync.Mutex
	tokens  map[authz.Role]string
	version int
	away    bool // a source that cannot be read
}

func (s *tokenSource) setAway(away bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.away = away
}

func (s *tokenSource) set(role authz.Role, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value == "" {
		delete(s.tokens, role)
	} else {
		s.tokens[role] = value
	}
	s.version++
}

func (s *tokenSource) Read(_ context.Context, role authz.Role, known string) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.away {
		return nil, "", token.ErrUnavailable
	}
	v, ok := s.tokens[role]
	if !ok {
		return nil, "", fs.ErrNotExist
	}
	version := fmt.Sprint(s.version)
	if version == known {
		return nil, version, nil
	}
	return []byte(v), version, nil
}

func (s *tokenSource) Where(role authz.Role) string { return "memory/" + string(role) }
func (s *tokenSource) What() string                 { return "token" }

// env is one replica of meshi against a fake API server: its keyring on
// a memory secret store, its cache (the API server, minus the names in
// hidden), and the shared tokens.
type env struct {
	clock   *fakeClock
	secrets *memory.Store
	ring    *keyring.Keyring
	api     client.WithWatch
	tokens  *tokenSource
	store   *Store
	rec     *audit.MemoryRecorder
	logs    *logLines

	mu       sync.Mutex
	hidden   map[string]bool // names the cache does not show yet
	getErr   error           // makes the cache's Gets fail
	patchErr error           // makes the writes of a status fail
	absences [][2]time.Time  // when the database was away
	apiGets  atomic.Int32
	patches  atomic.Int32
}

func newScheme(t testing.TB) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func newEnv(t testing.TB) *env {
	t.Helper()
	e := &env{
		clock:   &fakeClock{now: t0},
		secrets: memory.New(secrets.Kubernetes),
		tokens:  &tokenSource{tokens: map[authz.Role]string{authz.RoleAdmin: adminToken, authz.RoleViewer: viewerToken}},
		hidden:  map[string]bool{},
	}
	e.api = fake.NewClientBuilder().WithScheme(newScheme(t)).
		WithStatusSubresource(&authv1alpha1.MeshiSession{}, &authv1alpha1.MeshiUser{}).
		WithIndex(&authv1alpha1.MeshiSession{}, HolderIndex, HolderValues).
		Build()
	e.ring = keyring.New(keyring.Options{Store: e.secrets, Now: e.clock.Now})
	if err := e.ring.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.store = e.replica(e.ring)
	return e
}

// replica is another replica's store on the same API server, with keys.
func (e *env) replica(keys Keys) *Store {
	cached := interceptor.NewClient(e.api, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			e.mu.Lock()
			hidden, err := e.hidden[key.Name], e.getErr
			e.mu.Unlock()
			if err != nil {
				return err
			}
			if hidden {
				return apierrors.NewNotFound(authv1alpha1.GroupVersion.WithResource("meshisessions").GroupResource(), key.Name)
			}
			return c.Get(ctx, key, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			e.patches.Add(1)
			e.mu.Lock()
			err := e.patchErr
			e.mu.Unlock()
			if err != nil {
				return err
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	live := interceptor.NewClient(e.api, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			e.apiGets.Add(1)
			return c.Get(ctx, key, obj, opts...)
		},
	})
	e.rec = &audit.MemoryRecorder{}
	e.logs = &logLines{}
	tokens := token.NewStore(token.Options{Source: e.tokens, CheckInterval: time.Nanosecond})
	return NewStore(Options{
		Namespace: ns, Client: cached, APIReader: live, Keys: keys, Tokens: tokens,
		Recorder: e.rec, Log: e.logs.logger(), Now: e.clock.Now,
		Absences: func() [][2]time.Time { return e.absences },
	})
}

func (e *env) hide(names ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range names {
		e.hidden[n] = true
	}
}

func (e *env) show() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hidden = map[string]bool{}
}

func (e *env) user(t testing.TB, name string, mutate ...func(*authv1alpha1.MeshiUser)) *authv1alpha1.MeshiUser {
	t.Helper()
	u := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, UID: types.UID("uid-" + name)},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal, DisplayName: strings.ToUpper(name)},
		Status:     authv1alpha1.MeshiUserStatus{State: authv1alpha1.UserActive, CredentialGeneration: 3},
	}
	for _, m := range mutate {
		m(u)
	}
	if err := e.api.Create(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func (e *env) getUser(t testing.TB, name string) *authv1alpha1.MeshiUser {
	t.Helper()
	u := &authv1alpha1.MeshiUser{}
	if err := e.api.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, u); err != nil {
		t.Fatal(err)
	}
	return u
}

func (e *env) updateUser(t testing.TB, name string, change func(*authv1alpha1.MeshiUser)) {
	t.Helper()
	u := e.getUser(t, name)
	change(u)
	status := *u.Status.DeepCopy()
	if err := e.api.Update(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	u.Status = status
	if err := e.api.Status().Update(context.Background(), u); err != nil {
		t.Fatal(err)
	}
}

func (e *env) userSession(t testing.TB, u *authv1alpha1.MeshiUser) (*Session, Cookie) {
	t.Helper()
	sess, c, err := e.store.Create(context.Background(), NewSession{
		User: u, Method: authv1alpha1.MethodLocal, MFA: true,
		Origin: token.Origin{Address: "203.0.113.7", RequestID: "req-1"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return sess, c
}

func (e *env) tokenSession(t testing.TB, role authz.Role, tok string) (*Session, Cookie) {
	t.Helper()
	sess, c, err := e.store.Create(context.Background(), NewSession{TokenRole: role, Token: tok, Method: authv1alpha1.MethodToken})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return sess, c
}

func (e *env) record(t testing.TB, name string) *authv1alpha1.MeshiSession {
	t.Helper()
	rec := &authv1alpha1.MeshiSession{}
	if err := e.api.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func (e *env) exists(name string) bool {
	err := e.api.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, &authv1alpha1.MeshiSession{})
	return err == nil
}

func (e *env) count(t testing.TB) int {
	t.Helper()
	var l authv1alpha1.MeshiSessionList
	if err := e.api.List(context.Background(), &l); err != nil {
		t.Fatal(err)
	}
	return len(l.Items)
}

func (e *env) check(c Cookie) (*Session, error) {
	return e.store.Check(context.Background(), c.Value(), CheckOptions{Origin: token.Origin{Address: "198.51.100.1"}})
}

func authErr(t testing.TB, err error) *authz.AuthError {
	t.Helper()
	var ae *authz.AuthError
	if !errors.As(err, &ae) {
		t.Fatalf("error %v (%T) is not an *authz.AuthError", err, err)
	}
	return ae
}

func wantValid(t testing.TB, sess *Session, err error) {
	t.Helper()
	if err != nil || sess == nil {
		t.Fatalf("Check = %v, want a valid session", err)
	}
}

func wantEnded(t testing.TB, err error, reason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("Check passed, want session_ended (%s)", reason)
	}
	ae := authErr(t, err)
	if ae.Status != http.StatusUnauthorized || ae.Code != authz.CodeSessionEnded || ae.Reason != reason {
		t.Fatalf("Check = %v, want 401 session_ended (%s)", err, reason)
	}
}

func wantInvalid(t testing.TB, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("Check passed, want invalid_session")
	}
	ae := authErr(t, err)
	if ae.Status != http.StatusUnauthorized || ae.Code != authz.CodeInvalidSession {
		t.Fatalf("Check = %v, want 401 invalid_session", err)
	}
}

func wantUnavailable(t testing.TB, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("passed, want 503 auth_unavailable")
	}
	ae := authErr(t, err)
	if ae.Status != http.StatusServiceUnavailable || ae.Code != authz.CodeAuthUnavailable || ae.RetryAfter != 30*time.Second {
		t.Fatalf("= %v, want 503 auth_unavailable with Retry-After 30s", err)
	}
}

func wantCode(t testing.TB, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("passed, want %d %s", status, code)
	}
	if ae := authErr(t, err); ae.Status != status || ae.Code != code {
		t.Fatalf("= %v, want %d %s", err, status, code)
	}
}

func gauge(t testing.TB, method string) float64 {
	t.Helper()
	var m dto.Metric
	if err := sessionsGauge.WithLabelValues(method).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetGauge().GetValue()
}

// --- cookies

func TestCookieNames(t *testing.T) {
	for _, tt := range []struct {
		base   string
		secure bool
		want   string
	}{
		{SessionCookie, true, "__Host-meshi-session"},
		{LoginCookie, true, "__Host-meshi-login"},
		{StepCookie, true, "__Host-meshi-step"},
		{SessionCookie, false, "meshi-session"},
		{LoginCookie, false, "meshi-login"},
		{StepCookie, false, "meshi-step"},
	} {
		if got := CookieName(tt.base, tt.secure); got != tt.want {
			t.Errorf("CookieName(%s, %v) = %s, want %s", tt.base, tt.secure, got, tt.want)
		}
	}
}

func TestCookieFormat(t *testing.T) {
	c, err := NewCookie(t0, nil)
	if err != nil {
		t.Fatal(err)
	}
	v := c.Value()
	parts := strings.Split(v, ".")
	if len(v) != 75 || len(parts) != 3 || parts[0] != "v1" || len(parts[1]) != 28 || len(parts[2]) != 43 {
		t.Fatalf("value %q is not v1.<28 characters>.<43 characters>", v)
	}
	if !strings.HasPrefix(c.Name, "s-") || c.Name != strings.ToLower(c.Name) || !ValidName(c.Name) || !c.Time().Equal(t0) {
		t.Errorf("name %s, time %s", c.Name, c.Time())
	}
	back, err := ParseCookie(v)
	if err != nil || back.Name != c.Name || back.Verifier() != c.Verifier() || back.Value() != v {
		t.Fatalf("ParseCookie(Value()) = %v, %v", back, err)
	}
	secret, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if len(secret) != SecretSize {
		t.Errorf("secret of %d bytes", len(secret))
	}
	if s := fmt.Sprintf("%v %+v %#v %s", c, c, c, c); strings.Contains(s, parts[2]) {
		t.Errorf("formatting a cookie shows its secret: %s", s)
	}
	other, _ := NewCookie(t0, nil)
	if other.Name == c.Name || other.Verifier() == c.Verifier() {
		t.Error("two cookies are the same")
	}
}

func TestParseCookieRefuses(t *testing.T) {
	c, _ := NewCookie(t0, nil)
	v := c.Value()
	name, secret := c.Name, v[len(v)-43:]
	for _, bad := range []string{
		"",
		v[:len(v)-1],
		v + "A",
		"v2" + v[2:],
		"v1:" + v[3:],
		"v1." + strings.ToUpper(name) + "." + secret,
		"v1.x-" + name[2:] + "." + secret,
		"v1." + name + "." + strings.Repeat("!", 43),
		"v1." + name + "." + secret[:42] + "=",
		"v1." + name + "x" + secret[1:],
		strings.Repeat(".", 75),
	} {
		if _, err := ParseCookie(bad); err == nil {
			t.Errorf("ParseCookie(%q) passed", bad)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("the error holds the secret: %v", err)
		}
	}
}

// --- sealing

type sealed struct {
	State    string `json:"state"`
	Verifier string `json:"verifier"`
}

func TestSealOpen(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	s := e.store.Sealer()
	in := sealed{State: "MESHI-LEAK-state", Verifier: "MESHI-LEAK-verifier"}
	name := CookieName(LoginCookie, true)
	v, err := s.Seal(keyring.LoginSeal, name, in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(v, in.State) || !strings.HasPrefix(v, "v1.k-") {
		t.Fatalf("sealed value %q", v)
	}
	var out sealed
	at, err := s.Open(ctx, keyring.LoginSeal, name, v, 0, &out)
	if err != nil || out != in || !at.Equal(t0) {
		t.Fatalf("Open = %+v at %s, %v", out, at, err)
	}
	again, _ := s.Seal(keyring.LoginSeal, name, in)
	if again == v {
		t.Error("two seals of the same content are equal: the nonce is not random")
	}

	// Another cookie's name, another purpose, another bit: refused.
	for what, open := range map[string]func() error{
		"another name": func() error {
			_, err := s.Open(ctx, keyring.LoginSeal, CookieName(StepCookie, true), v, 0, &out)
			return err
		},
		"another purpose": func() error { _, err := s.Open(ctx, keyring.StepSeal, name, v, 0, &out); return err },
		"a changed bit": func() error {
			b := []byte(v)
			b[len(b)-5] ^= 1
			if b[len(b)-5] == v[len(v)-5] {
				b[len(b)-5] = 'A'
			}
			_, err := s.Open(ctx, keyring.LoginSeal, name, string(b), 0, &out)
			return err
		},
		"cut": func() error { _, err := s.Open(ctx, keyring.LoginSeal, name, v[:len(v)-10], 0, &out); return err },
		"another key ID": func() error {
			u, _ := ulid.New(t0.Add(-time.Hour))
			w := "v1.k-" + u.String() + v[strings.LastIndex(v, "."):]
			_, err := s.Open(ctx, keyring.LoginSeal, name, w, 0, &out)
			return err
		},
		"too long": func() error {
			_, err := s.Open(ctx, keyring.LoginSeal, name, v+strings.Repeat("A", MaxSealedSize), 0, &out)
			return err
		},
		"not sealed": func() error { _, err := s.Open(ctx, keyring.LoginSeal, name, "v1.k-x.abc", 0, &out); return err },
	} {
		err := open()
		if !errors.Is(err, ErrSealedInvalid) {
			t.Errorf("%s: %v, want ErrSealedInvalid", what, err)
		}
	}

	// Age: valid until maxAge, then expired.
	e.clock.Add(SealedMaxAge - time.Second)
	if _, err := s.Open(ctx, keyring.LoginSeal, name, v, 0, &out); err != nil {
		t.Errorf("at 9:59: %v", err)
	}
	e.clock.Add(time.Second)
	if _, err := s.Open(ctx, keyring.LoginSeal, name, v, 0, &out); !errors.Is(err, ErrSealedExpired) {
		t.Errorf("at 10:00: %v, want ErrSealedExpired", err)
	}
	if _, err := s.Open(ctx, keyring.LoginSeal, name, v, time.Hour, &out); err != nil {
		t.Errorf("with a longer maxAge: %v", err)
	}

	// Sealed in the future: another replica's clock may be ahead a minute,
	// no more.
	ahead := NewSealer(e.ring, func() time.Time { return e.clock.Now().Add(2 * time.Minute) })
	future, _ := ahead.Seal(keyring.StepSeal, name, in)
	if _, err := s.Open(ctx, keyring.StepSeal, name, future, 0, &out); !errors.Is(err, ErrSealedInvalid) {
		t.Errorf("sealed 2 minutes ahead: %v", err)
	}

	if _, err := s.Seal(keyring.SessionMAC, name, in); err == nil {
		t.Error("Seal accepted the session-mac purpose")
	}
	if _, err := s.Open(ctx, keyring.TokenFingerprint, name, v, 0, &out); err == nil || errors.Is(err, ErrSealedInvalid) {
		t.Error("Open accepted the token-fingerprint purpose")
	}
	if _, err := s.Seal(keyring.LoginSeal, name, strings.Repeat("x", MaxSealedSize)); err == nil {
		t.Error("Seal made a cookie larger than a browser keeps")
	}
	if _, err := s.Seal(keyring.LoginSeal, name, func() {}); err == nil {
		t.Error("Seal accepted a value JSON cannot encode")
	}
}

func TestSealWithoutRing(t *testing.T) {
	e := newEnv(t)
	sealedValue, _ := e.store.Sealer().Seal(keyring.StepSeal, StepCookie, sealed{State: "x"})
	down := memory.New(secrets.Kubernetes)
	down.SetState(secrets.StateUnavailable)
	noRing := keyring.New(keyring.Options{Store: down, Now: e.clock.Now})
	_ = noRing.Load(context.Background())
	s := NewSealer(noRing, e.clock.Now)
	if _, err := s.Seal(keyring.StepSeal, StepCookie, sealed{}); !errors.Is(err, keyring.ErrUnavailable) {
		t.Errorf("Seal without a ring: %v", err)
	}
	var out sealed
	if _, err := s.Open(context.Background(), keyring.StepSeal, StepCookie, sealedValue, 0, &out); !errors.Is(err, keyring.ErrUnavailable) {
		t.Errorf("Open without a ring: %v", err)
	}
}

func TestSealAcrossRotation(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	other := keyring.New(keyring.Options{Store: e.secrets, Now: e.clock.Now})
	if err := other.Load(ctx); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(31 * 24 * time.Hour)
	if ok, err := e.ring.Rotator(0).Rotate(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e.clock.Add(keyring.ActivationDelay)
	v, err := e.store.Sealer().Seal(keyring.LoginSeal, LoginCookie, sealed{State: "s"})
	if err != nil {
		t.Fatal(err)
	}
	// The other replica has not read the new key yet: it reads it once.
	var out sealed
	if _, err := NewSealer(other, e.clock.Now).Open(ctx, keyring.LoginSeal, LoginCookie, v, 0, &out); err != nil || out.State != "s" {
		t.Fatalf("Open on the other replica = %v", err)
	}
}

// --- the record's MAC

func sampleSpec() authv1alpha1.MeshiSessionSpec {
	return authv1alpha1.MeshiSessionSpec{
		Kind:                 authv1alpha1.SessionUser,
		User:                 &authv1alpha1.UserRef{Name: "alice", UID: "uid-alice"},
		TokenRole:            "admin",
		TokenFingerprint:     "fp",
		Method:               authv1alpha1.MethodOIDC,
		Provider:             "corp",
		Groups:               []string{"a", "b"},
		MFA:                  true,
		AuthTime:             metav1.NewTime(t0),
		ExpiresAt:            metav1.NewTime(t0.Add(8 * time.Hour)),
		IdleTimeout:          metav1.Duration{Duration: 15 * time.Minute},
		CredentialGeneration: 3,
		Verifier:             "verifier",
		KeyID:                "k-01jf3k9w2q8x7ah4m6bdt5r0zc",
		MAC:                  "mac",
		Address:              "203.0.113.7",
	}
}

// changes returns, for each field of a session's spec but MAC, ways to
// change it. A field of a type it does not know fails the test: a new
// field must be added to RecordMAC and here.
func changes(t *testing.T) map[string]func(*authv1alpha1.MeshiSessionSpec) {
	t.Helper()
	out := map[string]func(*authv1alpha1.MeshiSessionSpec){}
	typ := reflect.TypeFor[authv1alpha1.MeshiSessionSpec]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Name == "MAC" {
			continue
		}
		switch f.Type {
		case reflect.TypeFor[string](), reflect.TypeFor[authv1alpha1.SessionKind]():
			out[f.Name] = func(s *authv1alpha1.MeshiSessionSpec) {
				v := reflect.ValueOf(s).Elem().Field(i)
				v.SetString(v.String() + "x")
			}
			out[f.Name+" emptied"] = func(s *authv1alpha1.MeshiSessionSpec) { reflect.ValueOf(s).Elem().Field(i).SetString("") }
		case reflect.TypeFor[bool]():
			out[f.Name] = func(s *authv1alpha1.MeshiSessionSpec) {
				v := reflect.ValueOf(s).Elem().Field(i)
				v.SetBool(!v.Bool())
			}
		case reflect.TypeFor[int64]():
			out[f.Name] = func(s *authv1alpha1.MeshiSessionSpec) {
				v := reflect.ValueOf(s).Elem().Field(i)
				v.SetInt(v.Int() + 1)
			}
		case reflect.TypeFor[[]string]():
			out[f.Name+" added"] = func(s *authv1alpha1.MeshiSessionSpec) {
				v := reflect.ValueOf(s).Elem().Field(i)
				v.Set(reflect.Append(v, reflect.ValueOf("c")))
			}
			out[f.Name+" changed"] = func(s *authv1alpha1.MeshiSessionSpec) {
				v := reflect.ValueOf(s).Elem().Field(i)
				n := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
				reflect.Copy(n, v)
				n.Index(0).SetString("a,b")
				n.Index(1).SetString("")
				v.Set(n)
			}
		case reflect.TypeFor[metav1.Time]():
			out[f.Name] = func(s *authv1alpha1.MeshiSessionSpec) {
				v := reflect.ValueOf(s).Elem().Field(i).Addr().Interface().(*metav1.Time)
				v.Time = v.Add(time.Second)
			}
		case reflect.TypeFor[metav1.Duration]():
			out[f.Name] = func(s *authv1alpha1.MeshiSessionSpec) {
				v := reflect.ValueOf(s).Elem().Field(i).Addr().Interface().(*metav1.Duration)
				v.Duration += time.Second
			}
		case reflect.TypeFor[*authv1alpha1.UserRef]():
			out[f.Name+".name"] = func(s *authv1alpha1.MeshiSessionSpec) {
				s.User = &authv1alpha1.UserRef{Name: s.User.Name + "x", UID: s.User.UID}
			}
			out[f.Name+".uid"] = func(s *authv1alpha1.MeshiSessionSpec) {
				s.User = &authv1alpha1.UserRef{Name: s.User.Name, UID: s.User.UID + "x"}
			}
			out[f.Name+" removed"] = func(s *authv1alpha1.MeshiSessionSpec) { s.User = nil }
			if n := reflect.TypeFor[authv1alpha1.UserRef]().NumField(); n != 2 {
				t.Fatalf("UserRef has %d fields: add the new ones to RecordMAC and this test", n)
			}
		default:
			t.Fatalf("spec.%s is a %s: add it to RecordMAC and this test", f.Name, f.Type)
		}
	}
	return out
}

func TestRecordMACCoversEveryField(t *testing.T) {
	key := bytes.Repeat([]byte{9}, 32)
	name := "s-01jf3k9w2q8x7ah4m6bdt5r0zc"
	spec := sampleSpec()
	base := RecordMAC(key, name, &spec)
	if base != RecordMAC(key, name, &spec) {
		t.Fatal("the MAC is not stable")
	}
	for what, change := range changes(t) {
		s := sampleSpec()
		change(&s)
		if RecordMAC(key, name, &s) == base {
			t.Errorf("changing %s keeps the MAC", what)
		}
	}
	s := sampleSpec()
	s.MAC = "another"
	if RecordMAC(key, name, &s) != base {
		t.Error("the MAC covers itself")
	}
	if RecordMAC(key, name+"x", &spec) == base || RecordMAC(bytes.Repeat([]byte{8}, 32), name, &spec) == base {
		t.Error("the MAC does not depend on the name or the key")
	}
	// Two lists that join to the same text differ.
	a, b := sampleSpec(), sampleSpec()
	a.Groups, b.Groups = []string{"ab", "c"}, []string{"a", "bc"}
	if RecordMAC(key, name, &a) == RecordMAC(key, name, &b) {
		t.Error("groups [ab c] and [a bc] have the same MAC")
	}
	// Times count in seconds, as the API server stores them.
	c := sampleSpec()
	c.AuthTime = metav1.NewTime(t0.Add(400 * time.Millisecond))
	if RecordMAC(key, name, &c) != base {
		t.Error("a time's fraction of a second changes the MAC")
	}
}

func TestChangedRecordIsRefused(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c, err := e.store.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodOIDC, Provider: "corp", Groups: []string{"g1", "g2"}, MFA: true})
	if err != nil {
		t.Fatal(err)
	}
	original := e.record(t, c.Name)
	for what, change := range changes(t) {
		spec := original.Spec.DeepCopy()
		change(spec)
		if reflect.DeepEqual(*spec, original.Spec) {
			continue // emptying a field a user session leaves empty
		}
		rec := e.record(t, c.Name)
		rec.Spec = *spec
		if err := e.api.Update(ctx, rec); err != nil {
			t.Fatal(err)
		}
		_, err := e.check(c)
		if err == nil {
			t.Errorf("changing %s: the session holds", what)
			continue
		}
		wantInvalid(t, err)
	}
	rec := e.record(t, c.Name)
	rec.Spec = original.Spec
	if err := e.api.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	sess, err := e.check(c)
	wantValid(t, sess, err)
	if n := len(e.rec.Named(audit.SessionMACInvalid)); n == 0 {
		t.Error("no session.mac_invalid event")
	}
	ev := e.rec.Named(audit.SessionMACInvalid)[0]
	if ev.Source.Address != "198.51.100.1" || ev.Target.Name != c.Name {
		t.Errorf("session.mac_invalid: %+v", ev)
	}
}

// A record that fails its MAC is recorded on every request, and logged
// at most once a minute, with the count of the lines held back.
func TestMACWarningOnceAMinute(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c, err := e.store.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodLocal})
	if err != nil {
		t.Fatal(err)
	}
	rec := e.record(t, c.Name)
	rec.Spec.Groups = []string{"admins"}
	if err := e.api.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	warnings := func() []string {
		var out []string
		for _, l := range e.logs.all() {
			if strings.Contains(l, "a session record fails its MAC") {
				out = append(out, l)
			}
		}
		return out
	}
	for range 5 {
		if _, err := e.check(c); err == nil {
			t.Fatal("a changed record passed")
		}
		e.clock.Add(10 * time.Second)
	}
	if n := len(e.rec.Named(audit.SessionMACInvalid)); n != 5 {
		t.Errorf("%d session.mac_invalid events, want one per request", n)
	}
	if w := warnings(); len(w) != 1 || !strings.Contains(w[0], `"skipped"=0`) {
		t.Fatalf("WARNING lines %q, want one", w)
	}
	e.clock.Add(20 * time.Second)
	if _, err := e.check(c); err == nil {
		t.Fatal("a changed record passed")
	}
	w := warnings()
	if len(w) != 2 || !strings.Contains(w[1], `"skipped"=4`) || !strings.Contains(w[1], c.Name) {
		t.Errorf("WARNING lines %q, want a second a minute later with skipped 4", w)
	}
}

// --- create

func TestCreateUserSession(t *testing.T) {
	e := newEnv(t)
	alice := e.user(t, "alice")
	sess, c, err := e.store.Create(context.Background(), NewSession{
		User: alice, Method: authv1alpha1.MethodOIDC, Provider: "corp", Groups: []string{"team-a", "team-b"}, MFA: true,
		AuthTime: t0.Add(-time.Minute + 300*time.Millisecond),
		Origin:   token.Origin{Address: "203.0.113.7", RequestID: "req-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := e.record(t, c.Name)
	spec := rec.Spec
	authTime := t0.Add(-time.Minute)
	if spec.Kind != authv1alpha1.SessionUser || spec.User.Name != "alice" || spec.User.UID != alice.UID ||
		spec.Method != "oidc" || spec.Provider != "corp" || !spec.MFA || spec.CredentialGeneration != 3 ||
		!spec.AuthTime.Equal(&metav1.Time{Time: authTime}) || !spec.ExpiresAt.Time.Equal(authTime.Add(8*time.Hour)) ||
		spec.IdleTimeout.Duration != 15*time.Minute || spec.Address != "203.0.113.7" ||
		spec.Verifier != c.Verifier() || spec.TokenRole != "" || spec.TokenFingerprint != "" {
		t.Fatalf("spec %+v", spec)
	}
	id, key, _ := e.ring.Signing(keyring.SessionMAC)
	if spec.KeyID != id || spec.MAC != RecordMAC(key, c.Name, &spec) {
		t.Error("the record is not signed with the signing key")
	}
	if sess.Name() != c.Name || sess.User == nil || !sess.ExpiresAt.Equal(authTime.Add(8*time.Hour)) {
		t.Errorf("session %+v", sess)
	}
	created := e.rec.Named(audit.SessionCreated)
	if len(created) != 1 {
		t.Fatalf("%d session.created events", len(created))
	}
	ev := created[0]
	if ev.Actor.Name != "user:alice" || ev.Actor.SessionID != c.Name || ev.Actor.Method != "oidc" || ev.Actor.Provider != "corp" ||
		ev.Source.Address != "203.0.113.7" || ev.RequestID != "req-1" || ev.Target.Kind != "MeshiSession" || ev.Target.Name != c.Name {
		t.Errorf("session.created %+v", ev)
	}
	checked, err := e.check(c)
	wantValid(t, checked, err)
}

func TestCreateRefuses(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	many := make([]string, MaxGroups+1)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	for what, in := range map[string]NewSession{
		"nobody":                 {Method: authv1alpha1.MethodLocal},
		"both":                   {User: alice, TokenRole: authz.RoleAdmin, Token: adminToken, Method: authv1alpha1.MethodToken},
		"user without UID":       {User: &authv1alpha1.MeshiUser{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, Method: authv1alpha1.MethodLocal},
		"user with method token": {User: alice, Method: authv1alpha1.MethodToken},
		"user without a method":  {User: alice},
		"unknown role":           {TokenRole: authz.RoleOperator, Token: adminToken, Method: authv1alpha1.MethodToken},
		"token without token":    {TokenRole: authz.RoleAdmin, Method: authv1alpha1.MethodToken},
		"token with method oidc": {TokenRole: authz.RoleAdmin, Token: adminToken, Method: authv1alpha1.MethodOIDC},
		"token with groups":      {TokenRole: authz.RoleAdmin, Token: adminToken, Method: authv1alpha1.MethodToken, Groups: []string{"g"}},
		"another role's token":   {TokenRole: authz.RoleAdmin, Token: viewerToken, Method: authv1alpha1.MethodToken},
		"a wrong token":          {TokenRole: authz.RoleViewer, Token: "MESHI-LEAK-wrong-token-0123456789abcdef", Method: authv1alpha1.MethodToken},
		"too many groups":        {User: alice, Method: authv1alpha1.MethodOIDC, Groups: many},
		"a long group":           {User: alice, Method: authv1alpha1.MethodOIDC, Groups: []string{strings.Repeat("g", MaxGroupLength+1)}},
	} {
		if _, _, err := e.store.Create(ctx, in); err == nil {
			t.Errorf("%s: Create passed", what)
		} else if strings.Contains(err.Error(), "MESHI-LEAK") {
			t.Errorf("%s: the error holds the token: %v", what, err)
		}
	}
	if _, _, err := e.store.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodOIDC, Groups: many}); !errors.Is(err, ErrTooManyGroups) {
		t.Errorf("too many groups: %v", err)
	}
	if n := e.count(t); n != 0 {
		t.Errorf("%d sessions written", n)
	}
	// A future sign-in time is now.
	sess, _, err := e.store.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodLocal, AuthTime: t0.Add(time.Hour)})
	if err != nil || !sess.Record.Spec.AuthTime.Time.Equal(t0) {
		t.Errorf("a future sign-in time: %v", err)
	}
}

func TestNoRingCreatesAndAcceptsNoSession(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)

	// A replica that started while the store did not answer.
	down := memory.New(secrets.Kubernetes)
	down.SetState(secrets.StateUnavailable)
	noRing := keyring.New(keyring.Options{Store: down, Now: e.clock.Now})
	_ = noRing.Load(ctx)
	b := e.replica(noRing)

	before := e.count(t)
	_, _, err := b.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodLocal})
	wantUnavailable(t, err)
	_, _, err = b.Create(ctx, NewSession{TokenRole: authz.RoleAdmin, Token: adminToken, Method: authv1alpha1.MethodToken})
	wantUnavailable(t, err)
	if e.count(t) != before {
		t.Error("a session was written without a ring")
	}
	_, err = b.Check(ctx, c.Value(), CheckOptions{})
	wantUnavailable(t, err)

	// A cookie that does not hold is still refused as such.
	forged, _ := NewCookie(t0, nil)
	forged.Name = c.Name
	_, err = b.Check(ctx, forged.Value(), CheckOptions{})
	wantInvalid(t, err)
}

func TestEviction(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.store.SetLimits(Limits{MaxPerUser: 2})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	_, bobCookie := e.userSession(t, bob)
	var cookies []Cookie
	for range 4 {
		e.clock.Add(time.Second)
		_, c := e.userSession(t, alice)
		cookies = append(cookies, c)
	}
	for i, c := range cookies {
		if want := i >= 2; e.exists(c.Name) != want {
			t.Errorf("session %d exists %v, want %v", i, !want, want)
		}
	}
	_, err := e.check(cookies[0])
	wantEnded(t, err, authz.ReasonRevoked)
	if sess, err := e.check(bobCookie); err != nil {
		t.Errorf("bob's session: %v", err)
	} else {
		wantValid(t, sess, err)
	}
	evicted := e.rec.Named(audit.SessionEnded)
	if len(evicted) != 2 || evicted[0].Target.Name != cookies[0].Name || evicted[1].Target.Name != cookies[1].Name ||
		evicted[0].Reason != authz.ReasonEvicted || evicted[0].Actor.Name != "user:alice" || evicted[0].Details["user"] != "alice" {
		t.Errorf("session.ended events %+v", evicted)
	}
	list, err := e.store.UserSessions(ctx, alice.UID)
	if err != nil || len(list) != 2 || list[0].Name != cookies[2].Name {
		t.Errorf("UserSessions = %v, %v", list, err)
	}

	// Token roles keep 50 sessions each.
	for range MaxTokenSessions + 1 {
		e.clock.Add(time.Second)
		e.tokenSession(t, authz.RoleViewer, viewerToken)
	}
	e.tokenSession(t, authz.RoleAdmin, adminToken)
	viewers, _ := e.store.TokenSessions(ctx, authz.RoleViewer)
	admins, _ := e.store.TokenSessions(ctx, authz.RoleAdmin)
	if len(viewers) != MaxTokenSessions || len(admins) != 1 {
		t.Errorf("%d viewer and %d admin token sessions", len(viewers), len(admins))
	}
}

func TestEndAndEndUser(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	s1, c1 := e.userSession(t, alice)
	_, c2 := e.userSession(t, alice)
	_, c3 := e.userSession(t, bob)
	by := audit.Actor{Name: "user:alice", Kind: "User", SessionID: c1.Name}
	if err := e.store.End(ctx, s1.Record, authz.ReasonSignedOut, by, token.Origin{Address: "203.0.113.9", RequestID: "req-9"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.check(c1)
	wantEnded(t, err, authz.ReasonRevoked)
	ended := e.rec.Named(audit.SessionEnded)
	if len(ended) != 1 || ended[0].Reason != authz.ReasonSignedOut || ended[0].Source.Address != "203.0.113.9" || ended[0].RequestID != "req-9" {
		t.Errorf("session.ended %+v", ended)
	}
	// Ending it again is no error and records nothing.
	if err := e.store.End(ctx, s1.Record, authz.ReasonSignedOut, by, token.Origin{}); err != nil || len(e.rec.Named(audit.SessionEnded)) != 1 {
		t.Errorf("End twice: %v", err)
	}
	n, err := e.store.EndUser(ctx, alice.UID, authz.ReasonUserDisabled, audit.SystemActor("users"), token.Origin{})
	if err != nil || n != 1 || e.exists(c2.Name) || !e.exists(c3.Name) {
		t.Errorf("EndUser = %d, %v", n, err)
	}
}

// --- check

func TestCheckUserSession(t *testing.T) {
	e := newEnv(t)
	alice := e.user(t, "alice", func(u *authv1alpha1.MeshiUser) {
		u.Spec.Type = authv1alpha1.UserExternal
		u.Spec.External = &authv1alpha1.ExternalIdentity{Provider: "corp", Subject: "sub-1", Email: "alice@example.com"}
	})
	_, c, err := e.store.Create(context.Background(), NewSession{
		User: alice, Method: authv1alpha1.MethodOIDC, Provider: "corp", Groups: []string{"g1"}, MFA: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Add(time.Minute)
	sess, err := e.check(c)
	wantValid(t, sess, err)
	p := sess.Principal()
	if p.Name != "user:alice" || p.Kind != authz.KindUser || p.User != "alice" || p.UserUID != alice.UID ||
		p.Method != authz.MethodOIDC || p.Provider != "corp" || p.Subject != "sub-1" || p.Email != "alice@example.com" ||
		len(p.Groups) != 1 || !p.MFA || !p.AuthTime.Equal(t0) || p.SessionID != c.Name || p.DisplayName != "ALICE" {
		t.Errorf("principal %+v", p)
	}
	if p.Grants().Roles != nil {
		t.Error("the principal has grants")
	}
	if !sess.IdleExpiresAt.Equal(t0.Add(15*time.Minute)) || !sess.ExpiresAt.Equal(t0.Add(8*time.Hour)) {
		t.Errorf("limits %s, %s", sess.IdleExpiresAt, sess.ExpiresAt)
	}
	// A new principal each time.
	p.Groups[0] = "changed"
	if sess.Principal().Groups[0] != "g1" {
		t.Error("principals share their groups")
	}
}

func TestCheckRefusesCookies(t *testing.T) {
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	for _, v := range []string{"", "garbage", c.Value()[:74], strings.Replace(c.Value(), "v1.", "v2.", 1)} {
		_, err := e.store.Check(context.Background(), v, CheckOptions{})
		wantInvalid(t, err)
	}
	// The right name with another secret.
	other, _ := NewCookie(t0, nil)
	forged := "v1." + c.Name + other.Value()[len("v1.")+len(c.Name):]
	_, err := e.store.Check(context.Background(), forged, CheckOptions{})
	wantInvalid(t, err)
	// A name nobody made: ended.
	_, err = e.check(other)
	wantEnded(t, err, authz.ReasonRevoked)
}

func TestIdleLimitAtItsEdges(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)

	// Activity 29 s after sign-in writes nothing: the stored time is not
	// more than 30 s old.
	e.clock.Add(29 * time.Second)
	sess, err := e.check(c)
	wantValid(t, sess, err)
	if err := e.store.Touch(ctx, sess); err != nil || e.patches.Load() != 0 {
		t.Fatalf("Touch at 0:29 = %v, %d writes", err, e.patches.Load())
	}
	// The session ends 15 minutes after sign-in, 14:31 after that action.
	e.clock.Add(15*time.Minute - 29*time.Second - time.Second)
	sess, err = e.check(c)
	wantValid(t, sess, err)
	if !sess.IdleExpiresAt.Equal(t0.Add(15 * time.Minute)) {
		t.Errorf("idle end %s", sess.IdleExpiresAt)
	}
	e.clock.Add(time.Second)
	_, err = e.check(c)
	wantEnded(t, err, authz.ReasonIdle)
	if ae := authErr(t, err); ae.Message != "You were signed out after 15 minutes without activity." {
		t.Errorf("message %q", ae.Message)
	}
}

func TestActivityWrites(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	start := e.clock.Now()
	for range 100 { // 16:40 of activity every 10 seconds
		e.clock.Add(10 * time.Second)
		sess, err := e.check(c)
		wantValid(t, sess, err)
		if err := e.store.Touch(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	// One write every 40 seconds (the first after 31 s or more): at most
	// every 30 seconds.
	if n := e.patches.Load(); n < 20 || n > 34 {
		t.Errorf("%d writes in 16:40", n)
	}
	rec := e.record(t, c.Name)
	at := rec.Status.LastActivityAt
	if at == nil || e.clock.Now().Sub(at.Time) > 40*time.Second || rec.Status.ActivityMAC == "" {
		t.Fatalf("status %+v", rec.Status)
	}
	_, key, _ := e.ring.Signing(keyring.ActivityMAC)
	if rec.Status.ActivityMAC != ActivityMAC(key, c.Name, at.Time) {
		t.Error("activityMAC does not hold")
	}
	// The session goes on past 15 minutes after sign-in, and ends 15
	// minutes after the last write.
	if !e.clock.Now().After(start.Add(15 * time.Minute)) {
		t.Fatal("the test did not pass 15 minutes")
	}
	e.clock.Add(at.Add(15*time.Minute - time.Second).Sub(e.clock.Now()))
	sess, err := e.check(c)
	wantValid(t, sess, err)
	e.clock.Add(time.Second)
	_, err = e.check(c)
	wantEnded(t, err, authz.ReasonIdle)
}

// TestActivityNotStored: while nothing can be stored, as with a full disk, a
// session goes on, and ends 15 minutes after the last activity that was
// stored, also when somebody works with it all the time. The documents tell
// people so (reference.md, "Health checks").
func TestActivityNotStored(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	e.patchErr = errors.New("the disk is full")
	for range 89 { // up to 14:50 of activity every 10 seconds
		e.clock.Add(10 * time.Second)
		sess, err := e.check(c)
		wantValid(t, sess, err)
		if err := e.store.Touch(ctx, sess); (err != nil) != (e.clock.Now().Sub(t0) > ActivityInterval) {
			t.Fatalf("Touch after %s: %v", e.clock.Now().Sub(t0), err)
		}
	}
	e.clock.Add(10 * time.Second)
	_, err := e.check(c)
	wantEnded(t, err, authz.ReasonIdle)
}

// TestIdleWithoutDatabase: a database that is away for longer than the idle limit
// signs nobody out, neither while it is away nor after it, and lets nobody in
// again who was signed out before.
func TestIdleWithoutDatabase(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	_, gone := e.userSession(t, bob)
	e.clock.Add(10 * time.Minute)
	_, c := e.userSession(t, alice)
	_, tok := e.tokenSession(t, authz.RoleAdmin, adminToken)
	_, passive := e.tokenSession(t, authz.RoleViewer, viewerToken)
	leader := e.store.Cleanup(0)
	works := func(what string) {
		t.Helper()
		for _, c := range []Cookie{c, tok} {
			sess, err := e.check(c)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if err := e.store.Touch(ctx, sess); (err != nil) != (e.patchErr != nil) {
				t.Fatalf("%s: Touch: %v", what, err)
			}
		}
	}
	e.clock.Add(6 * time.Minute) // bob's session is over, and nobody has cleaned it up
	works("before it")

	over := authz.ReasonIdle
	away := func(d time.Duration) {
		t.Helper()
		from := e.clock.Now()
		e.patchErr = errors.New("the database does not answer")
		e.absences = append(e.absences, [2]time.Time{})
		for e.clock.Now().Sub(from) < d {
			e.clock.Add(time.Minute)
			e.absences[len(e.absences)-1] = [2]time.Time{from, e.clock.Now()}
			works("without the database")
			_, err := e.check(gone)
			wantEnded(t, err, over)
		}
		e.patchErr = nil
	}
	away(40 * time.Minute)
	sess, err := e.check(passive)
	wantValid(t, sess, err)
	if n, err := leader.Run(ctx); n != 1 || err != nil || e.exists(gone.Name) {
		t.Errorf("the clean-up ended %d sessions (%v), want bob's", n, err)
	}
	over = authz.ReasonRevoked
	// The first activity after it is noted at once: a meshi that starts now does
	// not know that the database was away.
	e.clock.Add(time.Second)
	works("after it")
	if at := e.record(t, c.Name).Status.LastActivityAt; at == nil || !at.Time.Equal(e.clock.Now()) {
		t.Errorf("the noted activity is %v", at)
	}

	// It goes away once more.
	e.clock.Add(time.Minute)
	away(20 * time.Minute)
	for _, c := range []Cookie{c, tok, passive} {
		sess, err := e.check(c)
		wantValid(t, sess, err)
		if want := e.clock.Now().Add(15 * time.Minute); !sess.IdleExpiresAt.Equal(want) {
			t.Errorf("the session of %s ends at %s, want %s", sess.Principal().Name, sess.IdleExpiresAt, want)
		}
	}
	// From then on, whoever does nothing is signed out.
	e.clock.Add(15*time.Minute - time.Second)
	if n, err := leader.Run(ctx); n != 0 || err != nil {
		t.Errorf("the clean-up ended %d sessions (%v)", n, err)
	}
	e.clock.Add(time.Second)
	for _, c := range []Cookie{c, tok, passive} {
		_, err := e.check(c)
		wantEnded(t, err, authz.ReasonIdle)
	}
	if n, err := leader.Run(ctx); n != 3 || err != nil {
		t.Errorf("the clean-up ended %d sessions (%v), want 3", n, err)
	}

	// Once more for a moment, again and again: that keeps nobody who does nothing.
	_, c = e.userSession(t, alice)
	_, tok = e.tokenSession(t, authz.RoleAdmin, adminToken)
	moment := func() {
		t.Helper()
		from := e.clock.Now()
		e.clock.Add(10 * time.Second)
		e.absences = append(e.absences, [2]time.Time{from, e.clock.Now()})
	}
	for range 7 {
		e.clock.Add(118 * time.Second)
		moment()
	}
	// The last one was over 4 seconds before the end. Who was active in it has a
	// minute to have that noted.
	e.clock.Add(time.Minute - time.Second)
	works("after a moment without the database")
	e.clock.Add(15*time.Minute - time.Second)
	works("until the end")
	e.clock.Add(15*time.Minute - 5*time.Second)
	moment()
	e.clock.Add(time.Minute)
	for _, c := range []Cookie{c, tok} {
		_, err := e.check(c)
		wantEnded(t, err, authz.ReasonIdle)
	}

	// The absolute limit holds all the time.
	_, long := e.userSession(t, alice)
	from := e.clock.Now()
	e.clock.Add(8 * time.Hour)
	e.absences = append(e.absences, [2]time.Time{from, e.clock.Now()})
	_, err = e.check(long)
	wantEnded(t, err, authz.ReasonAbsolute)
}

func TestUntrustedActivityIsIgnored(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	// Someone with rights on MeshiSessions writes a later activity.
	e.clock.Add(14 * time.Minute)
	at := metav1.NewTime(e.clock.Now())
	for _, mac := range []string{"", "forged", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))} {
		rec := e.record(t, c.Name)
		rec.Status.LastActivityAt, rec.Status.ActivityMAC = &at, mac
		if err := e.api.Status().Update(ctx, rec); err != nil {
			t.Fatal(err)
		}
		sess, err := e.check(c)
		wantValid(t, sess, err)
		if !sess.LastActivity.Equal(t0) {
			t.Errorf("activity with MAC %q trusted: %s", mac, sess.LastActivity)
		}
	}
	e.clock.Add(time.Minute)
	_, err := e.check(c)
	wantEnded(t, err, authz.ReasonIdle)
}

func TestOwnActivityCountsBeforeTheCacheShowsIt(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	e.clock.Add(14 * time.Minute)
	sess, err := e.check(c)
	wantValid(t, sess, err)
	if err := e.store.Touch(ctx, sess); err != nil {
		t.Fatal(err)
	}
	// The cache still shows the record without the write.
	rec := e.record(t, c.Name)
	rec.Status = authv1alpha1.MeshiSessionStatus{}
	if err := e.api.Status().Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(2 * time.Minute)
	sess, err = e.check(c)
	wantValid(t, sess, err)
	if !sess.LastActivity.Equal(t0.Add(14 * time.Minute)) {
		t.Errorf("last activity %s", sess.LastActivity)
	}
	// Not a second write within 30 seconds of this replica's own.
	e.patches.Store(0)
	e.clock.Add(-2 * time.Minute)
	e.clock.Add(20 * time.Second)
	sess, _ = e.check(c)
	if err := e.store.Touch(ctx, sess); err != nil || e.patches.Load() != 0 {
		t.Errorf("Touch 20 s after this replica's write: %v, %d writes", err, e.patches.Load())
	}
	// Ending the session forgets it.
	if err := e.store.End(ctx, sess.Record, authz.ReasonSignedOut, audit.Actor{}, token.Origin{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.store.activity[c.Name]; ok {
		t.Error("an ended session's activity is remembered")
	}
}

func TestAbsoluteLimitAtItsEdge(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	for e.clock.Now().Before(t0.Add(8*time.Hour - 10*time.Minute)) {
		e.clock.Add(10 * time.Minute)
		sess, err := e.check(c)
		wantValid(t, sess, err)
		if err := e.store.Touch(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	e.clock.Add(t0.Add(8*time.Hour - time.Second).Sub(e.clock.Now()))
	sess, err := e.check(c)
	wantValid(t, sess, err)
	if !sess.IdleExpiresAt.Equal(t0.Add(8 * time.Hour)) {
		t.Errorf("the idle end %s is past the absolute end", sess.IdleExpiresAt)
	}
	e.clock.Add(time.Second)
	_, err = e.check(c)
	wantEnded(t, err, authz.ReasonAbsolute)
	if ae := authErr(t, err); ae.Message != "Your session ended 8 hours after sign-in. Sign in again." {
		t.Errorf("message %q", ae.Message)
	}
}

func TestUserChangesEndSessions(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		change func(t *testing.T, e *env)
		reason string
	}{
		{"deleted", func(t *testing.T, e *env) {
			if err := e.api.Delete(ctx, e.getUser(t, "alice")); err != nil {
				t.Fatal(err)
			}
		}, authz.ReasonUserDeleted},
		{"made again", func(t *testing.T, e *env) {
			if err := e.api.Delete(ctx, e.getUser(t, "alice")); err != nil {
				t.Fatal(err)
			}
			e.user(t, "alice", func(u *authv1alpha1.MeshiUser) { u.UID = "uid-alice-2" })
		}, authz.ReasonUserDeleted},
		{"being deleted", func(t *testing.T, e *env) {
			e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Finalizers = []string{authv1alpha1.FinalizerCredentials} })
			if err := e.api.Delete(ctx, e.getUser(t, "alice")); err != nil {
				t.Fatal(err)
			}
		}, authz.ReasonUserDeleted},
		{"disabled", func(t *testing.T, e *env) {
			e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Spec.Disabled = true })
		}, authz.ReasonUserDisabled},
		{"inactive", func(t *testing.T, e *env) {
			e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Status.State = authv1alpha1.UserInactive })
		}, authz.ReasonUserDisabled},
		{"credentials changed", func(t *testing.T, e *env) {
			e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Status.CredentialGeneration++ })
		}, authz.ReasonCredentialsChanged},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			_, c := e.userSession(t, e.user(t, "alice"))
			tt.change(t, e)
			_, err := e.check(c)
			wantEnded(t, err, tt.reason)
		})
	}
	// Locked and other states do not end a session: an attacker's
	// failures must not sign the real user out.
	e := newEnv(t)
	_, c := e.userSession(t, e.user(t, "alice"))
	e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) {
		u.Status.State = authv1alpha1.UserLocked
		u.Status.FailedAttempts = 10
		u.Status.LockedUntil = &metav1.Time{Time: t0.Add(time.Hour)}
	})
	sess, err := e.check(c)
	wantValid(t, sess, err)
}

// TestSecondFactorRequiredAgain: local.mfa.required on again ends the
// sessions of local users that began without a second factor, and no others.
func TestSecondFactorRequiredAgain(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	create := func(in NewSession) Cookie {
		t.Helper()
		in.AuthTime = e.clock.Now()
		_, c, err := e.store.Create(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	without := create(NewSession{User: e.user(t, "alice"), Method: authv1alpha1.MethodLocal})
	idle := create(NewSession{User: e.user(t, "olga"), Method: authv1alpha1.MethodLocal})
	with := create(NewSession{User: e.user(t, "bob"), Method: authv1alpha1.MethodLocal, MFA: true})
	provider := create(NewSession{User: e.user(t, "corp-1"), Method: authv1alpha1.MethodOIDC, Provider: "corp"})
	_, tok := e.tokenSession(t, authz.RoleAdmin, adminToken)
	all := []Cookie{without, idle, with, provider, tok}
	for _, required := range []bool{false, true, false, true} {
		e.store.SetLimits(Limits{MFARequired: required})
		for _, c := range all {
			sess, err := e.check(c)
			if required && (c.Name == without.Name || c.Name == idle.Name) {
				wantEnded(t, err, authz.ReasonMFARequired)
				continue
			}
			wantValid(t, sess, err)
		}
	}
	// Nobody asks with it again: the leader deletes the record.
	leader := e.store.Cleanup(0)
	if n, err := leader.Run(ctx); err != nil || n != 0 || !e.exists(without.Name) {
		t.Errorf("the clean-up ended %d sessions at once (%v)", n, err)
	}
	e.clock.Add(EndedKept)
	if n, err := leader.Run(ctx); err != nil || n != 2 || e.exists(without.Name) || e.exists(idle.Name) || !e.exists(with.Name) {
		t.Errorf("the clean-up ended %d sessions (%v)", n, err)
	}
	for _, ev := range e.rec.Named(audit.SessionEnded) {
		if ev.Reason != authz.ReasonMFARequired {
			t.Errorf("the audit log says %+v", ev)
		}
	}
	if m := EndedMessage(authz.ReasonMFARequired, nil); !strings.Contains(m, "second factor") {
		t.Errorf("the person reads %q", m)
	}
}

// TestSignedInUserNoMoreInactive: a sign-in that ended a user's inactivity
// goes on on a replica whose cache still shows them inactive.
func TestSignedInUserNoMoreInactive(t *testing.T) {
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	stale := interceptor.NewClient(e.api, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			err := c.Get(ctx, key, obj, opts...)
			if u, ok := obj.(*authv1alpha1.MeshiUser); ok && err == nil {
				u.Status.State = authv1alpha1.UserInactive
			}
			return err
		},
	})
	other := e.replica(e.ring)
	other.client = stale
	sess, err := other.Check(context.Background(), c.Value(), CheckOptions{})
	wantValid(t, sess, err)
	// The clean-up does not go by the cache alone either.
	if n, err := other.Cleanup(0).Run(context.Background()); err != nil || n != 0 {
		t.Errorf("the clean-up ended %d sessions (%v)", n, err)
	}
	// After a minute the cache is right.
	e.clock.Add(2 * time.Minute)
	_, err = other.Check(context.Background(), c.Value(), CheckOptions{})
	wantEnded(t, err, authz.ReasonUserDisabled)
}

// TestPageValue: the value of a session's page is the same on every replica,
// another one for every session, and nobody makes it from what the browser
// sends or the record holds.
func TestPageValue(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	sess, c := e.userSession(t, alice)
	second, c2 := e.userSession(t, alice)
	value := func(s *Store, sess *Session) string {
		t.Helper()
		v, err := s.PageValue(ctx, sess.Record)
		if err != nil || len(v) != 43 {
			t.Fatalf("the value has %d characters (%v)", len(v), err)
		}
		return v
	}
	one := value(e.store, sess)
	if other := value(e.replica(e.ring), sess); other != one {
		t.Error("another replica has another value")
	}
	if value(e.store, second) == one {
		t.Error("two sessions share a value")
	}
	for name, v := range map[string]string{"the cookie": c.Value(), "the other cookie": c2.Value(), "the verifier": sess.Record.Spec.Verifier, "the MAC": sess.Record.Spec.MAC, "nothing": ""} {
		if SamePageValue(v, one) || v != "" && strings.Contains(v, one) {
			t.Errorf("%s is the value", name)
		}
	}
	if !SamePageValue(one, one) || SamePageValue("", "") {
		t.Error("the comparison is wrong")
	}
	// A new key of the ring: the session keeps its key and its value.
	e.clock.Add(31 * 24 * time.Hour)
	if ok, err := e.ring.Rotator(0).Rotate(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e.clock.Add(keyring.ActivationDelay)
	if value(e.store, sess) != one {
		t.Error("a new key changes the value of a session that goes on")
	}
	// Without its key there is no value.
	rec := sess.Record.DeepCopy()
	rec.Spec.KeyID = keyring.IDPrefix + "00000000000000000000000000"
	if v, err := e.store.PageValue(ctx, rec); err == nil {
		t.Errorf("a value without a key: %q", v)
	}

	sealer := e.store.Sealer()
	step, err := sealer.Seal(keyring.StepSeal, "step", map[string]string{"k": "sign-in"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := sealer.PageValue(ctx, step)
	if err != nil || v == "" || strings.Contains(step, v) {
		t.Errorf("the value of a step is %q (%v)", v, err)
	}
	for _, bad := range []string{"", "v1", "v1.k", "v2" + step[2:], "v1." + keyring.IDPrefix + "00000000000000000000000000.AAAA"} {
		if v, err := sealer.PageValue(ctx, bad); !errors.Is(err, ErrSealedInvalid) {
			t.Errorf("the value of %q is %q (%v)", bad, v, err)
		}
	}
}

func TestTokenSessions(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	sess, c := e.tokenSession(t, authz.RoleAdmin, adminToken)
	rec := e.record(t, c.Name)
	_, fpKey, _ := e.ring.Signing(keyring.TokenFingerprint)
	if rec.Spec.Kind != authv1alpha1.SessionToken || rec.Spec.TokenRole != "admin" || rec.Spec.Method != "token" || rec.Spec.User != nil ||
		rec.Spec.TokenFingerprint != token.Fingerprint(fpKey, adminToken) {
		t.Fatalf("spec %+v", rec.Spec)
	}
	if sess.User != nil {
		t.Error("a token session has a user")
	}
	checked, err := e.check(c)
	wantValid(t, checked, err)
	p := checked.Principal()
	if p.Name != "token:admin" || p.Kind != authz.KindToken || p.TokenRole != authz.RoleAdmin || p.SessionID != c.Name ||
		p.Method != authz.MethodToken || !p.AuthTime.Equal(t0) {
		t.Errorf("principal %+v", p)
	}
	if ev := e.rec.Named(audit.SessionCreated); len(ev) != 1 || ev[0].Actor.Name != "token:admin" || ev[0].Actor.Kind != "Token" {
		t.Errorf("session.created %+v", ev)
	}

	// The viewer token changes: the admin session goes on.
	e.tokens.set(authz.RoleViewer, viewerToken+"-new")
	checked, err = e.check(c)
	wantValid(t, checked, err)
	// The admin token changes: the session ends.
	e.tokens.set(authz.RoleAdmin, adminToken+"-new")
	_, err = e.check(c)
	wantEnded(t, err, authz.ReasonTokenRotated)
	// And back: the old token holds again (the session was not deleted).
	e.tokens.set(authz.RoleAdmin, adminToken)
	checked, err = e.check(c)
	wantValid(t, checked, err)
	// A verifier of the same token in the file keeps the session.
	e.tokens.set(authz.RoleAdmin, token.Verifier(adminToken))
	checked, err = e.check(c)
	wantValid(t, checked, err)
	// The role turned off.
	e.tokens.set(authz.RoleAdmin, "")
	_, err = e.check(c)
	wantEnded(t, err, authz.ReasonTokenRotated)

	// Without a token store, no token session holds.
	e.tokens.set(authz.RoleAdmin, adminToken)
	noTokens := NewStore(Options{Namespace: ns, Client: e.api, Keys: e.ring, Now: e.clock.Now})
	_, err = noTokens.Check(ctx, c.Value(), CheckOptions{})
	wantEnded(t, err, authz.ReasonTokenRotated)
	if _, _, err := noTokens.Create(ctx, NewSession{TokenRole: authz.RoleAdmin, Token: adminToken, Method: authv1alpha1.MethodToken}); err == nil {
		t.Error("a token session without a token store")
	}
}

// TestTokenSessionsWithoutTokens: while the shared tokens cannot be read, no
// token session ends, whatever the token is by now.
func TestTokenSessionsWithoutTokens(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	_, c := e.tokenSession(t, authz.RoleAdmin, adminToken)
	const newer = adminToken + "-new"
	e.tokens.set(authz.RoleAdmin, newer)
	_, second := e.tokenSession(t, authz.RoleAdmin, newer)
	never := e.replica(e.ring)  // it has read no token yet
	e.store = e.replica(e.ring) // it reads now, and has the newer one
	sess, err := e.check(second)
	wantValid(t, sess, err)
	e.tokens.set(authz.RoleAdmin, adminToken)
	e.tokens.setAway(true)

	sess, err = e.check(second)
	wantValid(t, sess, err)
	_, err = e.check(c) // which another replica may know to be valid
	wantUnavailable(t, err)
	_, err = never.Check(ctx, second.Value(), CheckOptions{})
	wantUnavailable(t, err)
	for _, s := range []*Store{e.store, never} {
		if n, err := s.Cleanup(0).Run(ctx); n != 0 || err != nil {
			t.Errorf("the clean-up ended %d sessions, %v", n, err)
		}
	}
	before := e.count(t)
	_, _, err = e.store.Create(ctx, NewSession{TokenRole: authz.RoleAdmin, Token: adminToken, Method: authv1alpha1.MethodToken})
	wantCode(t, err, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	if n := e.count(t); n != before {
		t.Errorf("%d sessions, and %d before", n, before)
	}
	if ev := e.rec.Named(audit.SessionEnded); len(ev) != 0 {
		t.Errorf("session.ended %+v", ev)
	}

	e.tokens.setAway(false)
	sess, err = e.check(c)
	wantValid(t, sess, err)
	_, err = e.check(second)
	wantEnded(t, err, authz.ReasonTokenRotated)
}

func TestKeyRetiredEndsSessions(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.ring.SetLimits(time.Hour, time.Hour)
	e.store.SetLimits(Limits{IdleTimeout: 8 * time.Hour, AbsoluteTimeout: 24 * time.Hour})
	_, c := e.userSession(t, e.user(t, "alice"))
	rot := e.ring.Rotator(0)
	for range 2 {
		e.clock.Add(time.Hour)
		if ok, err := rot.Rotate(ctx); !ok || err != nil {
			t.Fatal(ok, err)
		}
		sess, err := e.check(c)
		wantValid(t, sess, err)
	}
	e.clock.Add(time.Hour)
	if ok, err := rot.Rotate(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	_, err := e.check(c)
	wantEnded(t, err, authz.ReasonKeyRetired)
	if n, err := e.store.Cleanup(0).Run(ctx); err != nil || n != 1 {
		t.Errorf("Cleanup = %d, %v", n, err)
	}
	if ev := e.rec.Named(audit.SessionEnded); len(ev) != 1 || ev[0].Reason != authz.ReasonKeyRetired || ev[0].Actor.Name != "meshi:sessions" {
		t.Errorf("session.ended %+v", ev)
	}
}

// TestNewRingDuringCleanup: the leader still has the ring that somebody
// deleted, and its clean-up learns of the new one from a session of another
// replica, when it has looked at some of the old sessions already. Those it
// ends the next time; none of them opens anything meanwhile. While the record
// is there the answer names the key, and without one it is revoked. The audit
// log has the right reason for each.
func TestNewRingDuringCleanup(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, before := e.userSession(t, alice)
	_, after := e.userSession(t, alice)
	if err := e.secrets.Destroy(ctx, secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring), secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(time.Second)
	newRing := keyring.New(keyring.Options{Store: e.secrets, Now: e.clock.Now})
	if err := newRing.Load(ctx); err != nil {
		t.Fatal(err)
	}
	_, fresh, err := e.replica(newRing).Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodLocal, MFA: true})
	if err != nil {
		t.Fatal(err)
	}

	e.store = e.replica(e.ring)
	order := []string{before.Name, fresh.Name, after.Name} // a cache lists in any order
	e.store.client = interceptor.NewClient(e.store.client.(client.WithWatch), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			if l, ok := list.(*authv1alpha1.MeshiSessionList); ok {
				slices.SortFunc(l.Items, func(a, b authv1alpha1.MeshiSession) int {
					return slices.Index(order, a.Name) - slices.Index(order, b.Name)
				})
			}
			return nil
		},
	})
	cleanup := e.store.Cleanup(0)
	for i, want := range []map[string]string{
		{before.Name: authz.ReasonKeyRetired, after.Name: authz.ReasonRevoked},
		{before.Name: authz.ReasonRevoked, after.Name: authz.ReasonRevoked},
	} {
		if n, err := cleanup.Run(ctx); err != nil || n != 1 {
			t.Errorf("clean-up %d = %d, %v; want 1 ended", i, n, err)
		}
		for _, c := range []Cookie{before, after} {
			_, err := e.check(c)
			wantEnded(t, err, want[c.Name])
		}
		sess, err := e.check(fresh)
		wantValid(t, sess, err)
		e.clock.Add(DefaultCleanupInterval)
	}
	got := map[string]string{}
	for _, ev := range e.rec.Named(audit.SessionEnded) {
		got[ev.Target.Name] = ev.Reason
	}
	if len(got) != 2 || got[before.Name] != authz.ReasonKeyRetired || got[after.Name] != authz.ReasonKeyRetired {
		t.Errorf("session.ended %v", got)
	}
}

func TestNewerKeyOnAnotherReplica(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	// Replica B read the ring before the leader (A) rotated.
	ringB := keyring.New(keyring.Options{Store: e.secrets, Now: e.clock.Now})
	if err := ringB.Load(ctx); err != nil {
		t.Fatal(err)
	}
	b := e.replica(ringB)
	e.clock.Add(31 * 24 * time.Hour)
	if ok, err := e.ring.Rotator(0).Rotate(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e.clock.Add(keyring.ActivationDelay)
	a := e.replica(e.ring)
	_, c, err := a.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodLocal})
	if err != nil {
		t.Fatal(err)
	}
	if len(ringB.Info()) != 1 {
		t.Fatal("B already knows the new key")
	}
	sess, err := b.Check(ctx, c.Value(), CheckOptions{})
	wantValid(t, sess, err)
	if len(ringB.Info()) != 2 {
		t.Error("B did not read the ring")
	}
}

func TestLiveReads(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)

	// Created a moment ago on another replica: this cache has neither the
	// session nor the user yet.
	e.hide(c.Name, "alice")
	e.clock.Add(59 * time.Second)
	sess, err := e.check(c)
	wantValid(t, sess, err)
	if n := e.apiGets.Load(); n != 2 {
		t.Errorf("%d live reads, want 2 (session and user)", n)
	}
	// Streams read the cache only.
	_, err = e.store.Check(ctx, c.Value(), CheckOptions{Cached: true})
	wantEnded(t, err, authz.ReasonRevoked)
	if n := e.apiGets.Load(); n != 2 {
		t.Errorf("a stream's check read live (%d reads)", n)
	}
	// 60 s after the name was made, no live read.
	e.clock.Add(time.Second)
	_, err = e.check(c)
	wantEnded(t, err, authz.ReasonRevoked)
	if n := e.apiGets.Load(); n != 2 {
		t.Errorf("an old name was read live (%d reads)", n)
	}
	e.show()
	sess, err = e.check(c)
	wantValid(t, sess, err)
	// A user the cache and the API server do not have.
	e.hide("alice")
	_, err = e.check(c)
	wantEnded(t, err, authz.ReasonUserDeleted)
}

func TestLiveReadLimit(t *testing.T) {
	e := newEnv(t)
	// Forged cookies with fresh names: each costs a live read, at most 20
	// a second. Past the limit the answer is 503, not session_ended.
	for i := range 2 * LiveReadsPerSecond {
		c, _ := NewCookie(e.clock.Now(), nil)
		_, err := e.check(c)
		if i < LiveReadsPerSecond {
			wantEnded(t, err, authz.ReasonRevoked)
			if !e.store.UnknownRecent(c.Value(), err) {
				t.Errorf("a forged cookie with a fresh name is not UnknownRecent")
			}
		} else {
			wantUnavailable(t, err)
		}
	}
	if n := e.apiGets.Load(); n != LiveReadsPerSecond {
		t.Errorf("%d live reads at once, want %d", n, LiveReadsPerSecond)
	}
	e.clock.Add(time.Second / LiveReadsPerSecond)
	c, _ := NewCookie(e.clock.Now(), nil)
	_, _ = e.check(c)
	if n := e.apiGets.Load(); n != LiveReadsPerSecond+1 {
		t.Errorf("%d live reads 50 ms later, want %d", n, LiveReadsPerSecond+1)
	}
	// A name made a minute in the future (another replica's clock) still
	// counts as fresh; two minutes do not.
	for d, want := range map[time.Duration]int32{59 * time.Second: 1, 2 * time.Minute: 0} {
		e.clock.Add(time.Second)
		before := e.apiGets.Load()
		c, _ := NewCookie(e.clock.Now().Add(d), nil)
		_, _ = e.check(c)
		if got := e.apiGets.Load() - before; got != want {
			t.Errorf("a name %s ahead: %d live reads, want %d", d, got, want)
		}
	}
	// An old name the cache does not have is not UnknownRecent.
	old, _ := NewCookie(e.clock.Now().Add(-2*time.Minute), nil)
	if _, err := e.check(old); e.store.UnknownRecent(old.Value(), err) {
		t.Error("an old name is UnknownRecent")
	}

	// A session another replica made a moment ago, while forged cookies
	// use up the limit, is not ended by them: 503 now, valid later.
	e.clock.Add(time.Second)
	for range LiveReadsPerSecond {
		c, _ := NewCookie(e.clock.Now(), nil)
		_, _ = e.check(c)
	}
	alice := e.user(t, "alice")
	_, real := e.userSession(t, alice)
	e.hide(real.Name)
	_, err := e.check(real)
	wantUnavailable(t, err)
	e.clock.Add(time.Second)
	sess, err := e.check(real)
	wantValid(t, sess, err)
}

func TestCacheErrorsAreUnavailable(t *testing.T) {
	e := newEnv(t)
	_, c := e.userSession(t, e.user(t, "alice"))
	e.mu.Lock()
	e.getErr = errors.New("the cache is not started")
	e.mu.Unlock()
	_, err := e.check(c)
	wantUnavailable(t, err)
}

// --- cleanup

func TestCleanup(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	names := []string{"alice", "bob", "carol", "dave", "erin"}
	cookies := map[string]Cookie{}
	for _, n := range names {
		_, cookies[n] = e.userSession(t, e.user(t, n))
	}
	_, tokCookie := e.tokenSession(t, authz.RoleAdmin, adminToken)
	_, viewerCookie := e.tokenSession(t, authz.RoleViewer, viewerToken)
	old, _, err := e.store.Create(ctx, NewSession{User: e.getUser(t, "alice"), Method: authv1alpha1.MethodLocal, AuthTime: t0.Add(-9 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	e.clock.Add(10 * time.Minute)
	for _, c := range []Cookie{cookies["alice"], cookies["bob"], cookies["carol"], cookies["dave"], tokCookie, viewerCookie} {
		sess, err := e.check(c)
		wantValid(t, sess, err)
		if err := e.store.Touch(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	e.updateUser(t, "bob", func(u *authv1alpha1.MeshiUser) { u.Spec.Disabled = true })
	e.updateUser(t, "carol", func(u *authv1alpha1.MeshiUser) { u.Status.CredentialGeneration++ })
	if err := e.api.Delete(ctx, e.getUser(t, "dave")); err != nil {
		t.Fatal(err)
	}
	e.tokens.set(authz.RoleAdmin, adminToken+"-rotated")
	e.clock.Add(6 * time.Minute) // erin idle for 16 minutes

	rec := e.record(t, cookies["alice"].Name)
	if err := e.store.SetLastTest(ctx, rec.Name, &authv1alpha1.ProviderTestResult{At: metav1.NewTime(e.clock.Now().Add(-LastTestTTL)), Provider: "corp"}); err != nil {
		t.Fatal(err)
	}

	cleanup := e.store.Cleanup(0)
	if !cleanup.NeedLeaderElection() {
		t.Error("the clean-up runs on every replica")
	}
	n, err := cleanup.Run(ctx)
	if err != nil || n != 5 || !e.exists(cookies["carol"].Name) {
		t.Fatalf("Run = %d, %v; want 5 ended, and the record of the changed credentials for a while", n, err)
	}
	e.clock.Add(EndedKept)
	for _, c := range []Cookie{cookies["alice"], viewerCookie} {
		sess, err := e.check(c)
		wantValid(t, sess, err)
		if err := e.store.Touch(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	if n, err = cleanup.Run(ctx); err != nil || n != 1 {
		t.Fatalf("Run = %d, %v; want 1 ended", n, err)
	}
	want := map[string]string{
		old.Name():            authz.ReasonAbsolute,
		cookies["bob"].Name:   authz.ReasonUserDisabled,
		cookies["carol"].Name: authz.ReasonCredentialsChanged,
		cookies["dave"].Name:  authz.ReasonUserDeleted,
		cookies["erin"].Name:  authz.ReasonIdle,
		tokCookie.Name:        authz.ReasonTokenRotated,
		cookies["alice"].Name: "",
		viewerCookie.Name:     "",
	}
	got := map[string]string{}
	for _, ev := range e.rec.Named(audit.SessionEnded) {
		got[ev.Target.Name] = ev.Reason
		if ev.Actor.Name != "meshi:sessions" || ev.Actor.Kind != audit.KindSystem {
			t.Errorf("actor %+v", ev.Actor)
		}
	}
	for name, reason := range want {
		if got[name] != reason || e.exists(name) != (reason == "") {
			t.Errorf("%s: ended %q (exists %v), want %q", name, got[name], e.exists(name), reason)
		}
	}
	if e.record(t, cookies["alice"].Name).Status.LastTest != nil {
		t.Error("an old test result was kept")
	}
	if gauge(t, "local") != 1 || gauge(t, "token") != 1 || gauge(t, "oidc") != 0 {
		t.Errorf("meshi_auth_sessions: local %v, token %v", gauge(t, "local"), gauge(t, "token"))
	}
	if n, err := cleanup.Run(ctx); err != nil || n != 0 {
		t.Errorf("a second Run = %d, %v", n, err)
	}
}

// TestEndedSessionSaysWhy: a page that asks some minutes after a reset still
// reads why its session ended, whatever the leader cleaned up meanwhile. The
// record that stays for it is no session: it takes nobody's place.
func TestEndedSessionSaysWhy(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.store.SetLimits(Limits{MaxPerUser: 2})
	leader := e.store.Cleanup(0)
	oldest, _, err := e.store.Create(ctx, NewSession{User: e.user(t, "alice"), Method: authv1alpha1.MethodLocal, AuthTime: t0.Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	_, page := e.userSession(t, e.getUser(t, "alice"))
	e.updateUser(t, "alice", func(u *authv1alpha1.MeshiUser) { u.Status.CredentialGeneration++ })
	// The session that a change of the password makes keeps the time of its
	// sign-in, and may so be the oldest one.
	renewed, renewedCookie, err := e.store.Create(ctx, NewSession{User: e.getUser(t, "alice"), Method: authv1alpha1.MethodLocal, AuthTime: t0.Add(-2 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if n, err := leader.Run(ctx); err != nil || n != 0 {
			t.Fatalf("Run = %d, %v", n, err)
		}
		_, err := e.check(page)
		wantEnded(t, err, authz.ReasonCredentialsChanged)
		if gauge(t, "local") != 1 {
			t.Errorf("%v sessions are counted", gauge(t, "local"))
		}
		e.clock.Add(time.Minute)
	}
	if _, _, err := e.store.Create(ctx, NewSession{User: e.getUser(t, "alice"), Method: authv1alpha1.MethodLocal}); err != nil {
		t.Fatal(err)
	}
	sess, err := e.check(renewedCookie)
	wantValid(t, sess, err)
	if !e.exists(renewed.Name()) || !e.exists(oldest.Name()) {
		t.Error("a new sign-in ended a session, though only one other goes on")
	}
	e.clock.Add(time.Minute)
	if n, err := leader.Run(ctx); err != nil || n != 2 || e.exists(page.Name) {
		t.Errorf("Run = %d, %v", n, err)
	}
	for _, ev := range e.rec.Named(audit.SessionEnded) {
		if ev.Reason != authz.ReasonCredentialsChanged {
			t.Errorf("the audit log says %+v", ev)
		}
	}
}

func TestCleanupWithoutRing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	_, c := e.userSession(t, alice)
	old, _, _ := e.store.Create(ctx, NewSession{User: alice, Method: authv1alpha1.MethodLocal, AuthTime: t0.Add(-9 * time.Hour)})
	down := memory.New(secrets.Kubernetes)
	down.SetState(secrets.StateUnavailable)
	noRing := keyring.New(keyring.Options{Store: down, Now: e.clock.Now})
	_ = noRing.Load(ctx)
	e.clock.Add(time.Hour) // idle, but without a ring that cannot be told
	n, err := e.replica(noRing).Cleanup(0).Run(ctx)
	if err != nil || n != 1 || e.exists(old.Name()) || !e.exists(c.Name) {
		t.Errorf("Run = %d, %v", n, err)
	}
}

func TestCleanupKeepsAUserMadeAMomentAgo(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	_, c := e.userSession(t, e.user(t, "alice"))
	e.hide("alice") // the leader's cache does not show the user yet
	if n, err := e.store.Cleanup(0).Run(ctx); err != nil || n != 0 || !e.exists(c.Name) {
		t.Errorf("Run = %d, %v", n, err)
	}
}

func TestCleanupRunnable(t *testing.T) {
	e := newEnv(t)
	_, c := e.userSession(t, e.user(t, "alice"))
	e.clock.Add(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.store.Cleanup(5 * time.Millisecond).Start(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for e.exists(c.Name) {
		if time.Now().After(deadline) {
			t.Fatal("the clean-up did not run")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// --- test sign-in results

func TestLastTest(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	_, c := e.userSession(t, e.user(t, "alice"))
	result := &authv1alpha1.ProviderTestResult{
		At: metav1.NewTime(t0), Provider: "corp", Passed: true, Subject: "sub-1", Groups: []string{"g1"},
		Checks: []authv1alpha1.TestCheck{{Name: "issuer", Passed: true}},
	}
	if err := e.store.SetLastTest(ctx, c.Name, result); err != nil {
		t.Fatal(err)
	}
	rec := e.record(t, c.Name)
	got := e.store.LastTest(rec)
	if got == nil || got.Subject != "sub-1" || got.Provider != "corp" {
		t.Fatalf("LastTest = %+v", got)
	}
	e.clock.Add(LastTestTTL)
	if e.store.LastTest(rec) != nil {
		t.Error("a result older than 15 minutes")
	}
	// The record's MAC does not cover the status: the session still holds.
	e.clock.Add(-LastTestTTL)
	sess, err := e.check(c)
	wantValid(t, sess, err)
	if err := e.store.SetLastTest(ctx, "s-01jf3k9w2q8x7ah4m6bdt5r0zc", result); err == nil {
		t.Error("SetLastTest on a session that does not exist")
	}

	// A new result replaces the old one: nothing of the old one stays.
	failed := &authv1alpha1.ProviderTestResult{
		At: metav1.NewTime(t0), Provider: "corp", Code: "no_access", Subject: "sub-1",
		Permissions: map[string][]string{"team-a": {"inventory.read"}},
	}
	if err := e.store.SetLastTest(ctx, c.Name, failed); err != nil {
		t.Fatal(err)
	}
	passed := &authv1alpha1.ProviderTestResult{
		At: metav1.NewTime(t0), Provider: "corp", Passed: true, Subject: "sub-2",
		Permissions: map[string][]string{"team-b": {"inventory.read"}},
	}
	if err := e.store.SetLastTest(ctx, c.Name, passed); err != nil {
		t.Fatal(err)
	}
	got = e.store.LastTest(e.record(t, c.Name))
	if got == nil || got.Code != "" || got.Subject != "sub-2" || len(got.Groups) != 0 || len(got.Checks) != 0 ||
		len(got.Permissions) != 1 || got.Permissions["team-b"] == nil {
		t.Errorf("the second result keeps the first one's fields: %+v", got)
	}
}

func TestLastTestIsCut(t *testing.T) {
	groups := make([]string, 100)
	for i := range groups {
		groups[i] = strings.Repeat("g", 200) + fmt.Sprint(i)
	}
	r := &authv1alpha1.ProviderTestResult{Provider: "corp", Groups: groups, GroupsTotal: 100}
	out := fitLastTest(r.DeepCopy())
	b, _ := json.Marshal(out)
	if out == nil || len(b) > MaxLastTestSize || len(out.Groups) == 0 || len(out.Groups) >= 100 || out.GroupsTotal != 100 {
		t.Fatalf("cut to %d bytes, %d groups", len(b), len(out.Groups))
	}
	if out.Warnings[len(out.Warnings)-1] != "the result was cut to fit 8 KiB" {
		t.Errorf("warnings %v", out.Warnings)
	}
	small := &authv1alpha1.ProviderTestResult{Provider: "corp"}
	if fitLastTest(small.DeepCopy()).Warnings != nil {
		t.Error("a small result was cut")
	}
	huge := &authv1alpha1.ProviderTestResult{Provider: "corp", Subject: strings.Repeat("s", MaxLastTestSize)}
	if fitLastTest(huge) != nil {
		t.Error("a result that cannot be cut was accepted")
	}
}

// --- indexes and helpers

func TestHolder(t *testing.T) {
	user := &authv1alpha1.MeshiSession{Spec: authv1alpha1.MeshiSessionSpec{Kind: authv1alpha1.SessionUser, User: &authv1alpha1.UserRef{Name: "a", UID: "u1"}}}
	tok := &authv1alpha1.MeshiSession{Spec: authv1alpha1.MeshiSessionSpec{Kind: authv1alpha1.SessionToken, TokenRole: "viewer"}}
	broken := &authv1alpha1.MeshiSession{Spec: authv1alpha1.MeshiSessionSpec{Kind: authv1alpha1.SessionUser}}
	if got := HolderValues(user); len(got) != 1 || got[0] != "user/u1" {
		t.Errorf("user: %v", got)
	}
	if got := HolderValues(tok); len(got) != 1 || got[0] != "token/viewer" {
		t.Errorf("token: %v", got)
	}
	if HolderValues(broken) != nil || HolderValues(&authv1alpha1.MeshiUser{}) != nil {
		t.Error("values for a session without holder, or another kind")
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Minute:               "1 minute",
		15 * time.Minute:          "15 minutes",
		time.Hour:                 "1 hour",
		8 * time.Hour:             "8 hours",
		90 * time.Minute:          "1 hour 30 minutes",
		2*time.Hour + time.Minute: "2 hours 1 minute",
		90 * time.Second:          "1m30s",
		0:                         "0s",
	} {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%s) = %q, want %q", d, got, want)
		}
	}
	for _, r := range []string{authz.ReasonIdle, authz.ReasonAbsolute, authz.ReasonSignedOut, authz.ReasonRevoked, authz.ReasonEvicted,
		authz.ReasonReplaced, authz.ReasonUserDisabled, authz.ReasonUserDeleted, authz.ReasonCredentialsChanged,
		authz.ReasonTokenRotated, authz.ReasonKeyRetired} {
		if EndedMessage(r, nil) == "" {
			t.Errorf("no message for %s", r)
		}
	}
}

func TestDefaultsAndLimits(t *testing.T) {
	s := NewStore(Options{Namespace: ns})
	if s.Limits() != DefaultLimits() || DefaultLimits().MaxPerUser != 5 {
		t.Errorf("limits %+v", s.Limits())
	}
	s.SetLimits(Limits{IdleTimeout: time.Minute})
	if l := s.Limits(); l.IdleTimeout != time.Minute || l.AbsoluteTimeout != 8*time.Hour || l.MaxPerUser != 5 {
		t.Errorf("limits %+v", l)
	}
}

// --- leaks

func TestNoSecretInLogsEventsRecordsOrErrors(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	alice := e.user(t, "alice")
	var texts []string
	note := func(err error) {
		if err != nil {
			texts = append(texts, err.Error())
		}
	}
	_, c1 := e.userSession(t, alice)
	_, c2 := e.tokenSession(t, authz.RoleAdmin, adminToken)
	_, _, err := e.store.Create(ctx, NewSession{TokenRole: authz.RoleViewer, Token: "MESHI-LEAK-not-the-token-0123456789abcdef", Method: authv1alpha1.MethodToken})
	note(err)
	_, err = e.store.Check(ctx, c1.Value()+"x", CheckOptions{})
	note(err)
	bad := e.record(t, c1.Name)
	bad.Spec.Address = "changed"
	_ = e.api.Update(ctx, bad)
	_, err = e.check(c1)
	note(err)
	e.tokens.set(authz.RoleAdmin, adminToken+"-rotated")
	_, err = e.check(c2)
	note(err)
	e.clock.Add(time.Hour)
	_, err = e.store.Cleanup(0).Run(ctx)
	note(err)
	sealedValue, _ := e.store.Sealer().Seal(keyring.StepSeal, StepCookie, sealed{State: "MESHI-LEAK-seed"})
	_, err = e.store.Sealer().Open(ctx, keyring.StepSeal, LoginCookie, sealedValue, 0, &sealed{})
	note(err)

	texts = append(texts, e.logs.all()...)
	for _, ev := range e.rec.Events() {
		j, _ := json.Marshal(ev)
		texts = append(texts, string(j))
	}
	var l authv1alpha1.MeshiSessionList
	_ = e.api.List(ctx, &l)
	j, _ := json.Marshal(l)
	texts = append(texts, string(j))

	for _, c := range []Cookie{c1, c2} {
		secret := c.Value()[len(c.Value())-43:]
		for _, text := range texts {
			if strings.Contains(text, secret) {
				t.Errorf("a cookie's secret in: %s", text)
			}
		}
	}
	for _, text := range texts {
		if strings.Contains(text, "MESHI-LEAK") {
			t.Errorf("a token or sealed value in: %s", text)
		}
	}
}

func TestActivityForLists(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	_, c := e.userSession(t, e.user(t, "alice"))
	rec := e.record(t, c.Name)
	last, idle := e.store.Activity(ctx, rec)
	if !last.Equal(t0) || !idle.Equal(t0.Add(15*time.Minute)) {
		t.Errorf("Activity = %s, %s", last, idle)
	}
	e.clock.Add(5 * time.Minute)
	sess, err := e.check(c)
	wantValid(t, sess, err)
	if err := e.store.Touch(ctx, sess); err != nil {
		t.Fatal(err)
	}
	// Another replica reads the write from the record.
	other := e.replica(e.ring)
	last, idle = other.Activity(ctx, e.record(t, c.Name))
	if !last.Equal(t0.Add(5*time.Minute)) || !idle.Equal(t0.Add(20*time.Minute)) {
		t.Errorf("Activity on another replica = %s, %s", last, idle)
	}
}

func TestOwnActivityIsBounded(t *testing.T) {
	e := newEnv(t)
	s := e.store
	now := e.clock.Now()
	for i := range maxActivityEntries {
		s.noteActivity(fmt.Sprint("s-", i), now, now)
	}
	s.noteActivity("s-full", now, now)
	if len(s.activity) != maxActivityEntries {
		t.Fatalf("%d entries", len(s.activity))
	}
	if _, ok := s.activity["s-full"]; ok {
		t.Error("an entry past the bound was kept")
	}
	// Old entries make room.
	later := now.Add(activityKeep + time.Second)
	s.noteActivity("s-later", later, later)
	if len(s.activity) != 1 || !s.activity["s-later"].Equal(later) {
		t.Errorf("%d entries after the old ones left", len(s.activity))
	}
}
