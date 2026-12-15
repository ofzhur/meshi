// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/recovery"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

const testNS = "meshi-system"

// The seams with the other packages: the step cookie seals with
// session.Sealer, the throttle is token.Throttle, the bindings are the
// authorizer's.
var (
	_ Sealer   = (*session.Sealer)(nil)
	_ Throttle = (*token.Throttle)(nil)
	_ Bindings = (*authz.BindingAuthorizer)(nil)
)

var origin = token.Origin{Address: "192.0.2.10", RequestID: "req-test"}

// testKeys is a keyring of one fixed key.
type testKeys struct{}

var testKey = bytes.Repeat([]byte{7}, 32)

const testKeyID = keyring.IDPrefix + "00000000000000000000000000"

func (testKeys) Signing(keyring.Purpose) (string, []byte, error) { return testKeyID, testKey, nil }

func (testKeys) Key(_ context.Context, id string, _ keyring.Purpose) ([]byte, error) {
	if id != testKeyID {
		return nil, errors.New("no such key")
	}
	return testKey, nil
}

// testClock is the clock of a test; Sleep moves it.
type testClock struct {
	mu    sync.Mutex
	t     time.Time
	slept time.Duration
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *testClock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	c.slept += d
	return nil
}

func (c *testClock) Slept() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.slept
}

// testThrottle counts the throttle's calls and refuses nothing.
type testThrottle struct{ checks, fails atomic.Int64 }

func (t *testThrottle) Check(context.Context, token.Origin) error { t.checks.Add(1); return nil }
func (t *testThrottle) Fail(context.Context, token.Origin) error  { t.fails.Add(1); return nil }

// logBuffer keeps every log line of a test.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.b.WriteString(prefix + " " + args + "\n")
	}, funcr.Options{Verbosity: 10})
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

const header = "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: https://meshi.example.com\n"

// adminBinding makes the user admin a user-admin.
const adminBinding = "roleBindings:\n  - {name: admins, role: user-admin, namespaces: [\"*\"], subjects: [{kind: User, name: admin}]}\n"

// authYAML is an auth.yaml with local users on, the local settings in
// local (one per line), and more at the top level.
func authYAML(local, more string) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString(more)
	b.WriteString("local:\n  enabled: true\n")
	for line := range strings.Lines(local) {
		b.WriteString("  " + line)
	}
	if local != "" && !strings.HasSuffix(local, "\n") {
		b.WriteString("\n")
	}
	return b.String()
}

type testEnv struct {
	t     *testing.T
	ctx   context.Context
	c     client.Client
	store *memory.Store
	clock *testClock
	rec   *audit.MemoryRecorder
	thr   *testThrottle
	authz *authz.BindingAuthorizer
	logs  *logBuffer
	cfg   *config.Config
	svc   *Service
	// secrets are values that must never be in logs or audit events.
	secrets []string
	n       int
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func newEnv(t *testing.T, yaml string) *testEnv {
	t.Helper()
	var uids atomic.Int64
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithStatusSubresource(&authv1alpha1.MeshiUser{}).
		WithInterceptorFuncs(interceptor.Funcs{
			// The API server gives every object a UID; the fake does not.
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetUID() == "" {
					obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uids.Add(1))))
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	return newEnvWith(t, yaml, c)
}

func newEnvWith(t *testing.T, yaml string, c client.Client) *testEnv {
	t.Helper()
	e := &testEnv{
		t:     t,
		ctx:   context.Background(),
		c:     c,
		store: memory.New(secrets.Kubernetes),
		clock: &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
		rec:   &audit.MemoryRecorder{},
		thr:   &testThrottle{},
		logs:  &logBuffer{},
	}
	e.store.SetClock(e.clock.Now)
	e.authz = authz.NewBindingAuthorizer(testNS, e.clock.Now)
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("auth.yaml: %v\n%s", err, yaml)
	}
	e.cfg = cfg
	e.authz.SetConfiguration(cfg.Bindings(), cfg.ProviderRules())
	e.svc = e.newService(e.authz)
	t.Cleanup(e.checkNoLeaks)
	return e
}

// newService is one replica: its own service on the shared client and
// store.
func (e *testEnv) newService(b Bindings) *Service {
	e.t.Helper()
	sealer := session.NewSealer(testKeys{}, e.clock.Now)
	s, err := New(Options{
		Namespace: testNS,
		Client:    e.c,
		Secrets:   e.store,
		Sealer:    StepCookie(sealer, func() string { return "__Host-meshi-step" }),
		Throttle:  e.thr,
		Bindings:  b,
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
	return s
}

// checkNoLeaks fails the test when a password, seed or code is in a log
// line or an audit event.
func (e *testEnv) checkNoLeaks() {
	events, err := json.Marshal(e.rec.Events())
	if err != nil {
		e.t.Fatal(err)
	}
	logs := e.logs.String()
	for _, s := range e.secrets {
		if s == "" {
			continue
		}
		if strings.Contains(logs, s) {
			e.t.Errorf("a secret value is in the logs")
		}
		if bytes.Contains(events, []byte(s)) {
			e.t.Errorf("a secret value is in an audit event")
		}
	}
}

func (e *testEnv) secret(values ...string) { e.secrets = append(e.secrets, values...) }

// newPassword is a password the policy takes.
func (e *testEnv) newPassword() string {
	e.n++
	p := fmt.Sprintf("Plum-%d-lantern-Quartz", e.n)
	e.secret(p)
	return p
}

type userSpec struct {
	external, disabled, temporary, noPassword, totp, locked bool
	changedAt, created, expires                             time.Time
	createdBy                                               string
	// state replaces the state the fields give.
	state authv1alpha1.UserState
}

type testUser struct {
	name     string
	uid      types.UID
	password string
	seed     []byte
	codes    []string
}

func (e *testEnv) addUser(name string, s userSpec) *testUser {
	e.t.Helper()
	now := e.clock.Now()
	if s.created.IsZero() {
		s.created = now
	}
	u := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS, UID: types.UID(name + "-uid"), CreationTimestamp: metav1.NewTime(s.created)},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal, Disabled: s.disabled},
	}
	if s.external {
		u.Spec.Type = authv1alpha1.UserExternal
		u.Spec.External = &authv1alpha1.ExternalIdentity{Provider: "corp", Subject: name}
	} else {
		u.Finalizers = []string{authv1alpha1.FinalizerCredentials}
	}
	if err := e.c.Create(e.ctx, u); err != nil {
		e.t.Fatal(err)
	}
	tu := &testUser{name: name, uid: u.UID, password: "Fig-7-orchard-" + name}
	e.secret(tu.password)
	if !s.external && !s.noPassword {
		hash, err := e.svc.Hasher().Hash(e.ctx, tu.password)
		if err != nil {
			e.t.Fatal(err)
		}
		data := map[string][]byte{password.Key: []byte(hash)}
		if s.totp {
			tu.seed = totp.NewSeed()
			data[totp.Key] = []byte(totp.EncodeSeed(tu.seed))
			codes, set, err := recovery.Generate(e.ctx, e.svc.Hasher())
			if err != nil {
				e.t.Fatal(err)
			}
			tu.codes = codes
			data[recovery.Key] = set.Encode()
			e.secret(totp.EncodeSeed(tu.seed))
			e.secret(codes...)
			u.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true, RecoveryCodesLeft: recovery.Count}
		}
		if _, err := e.store.Create(e.ctx, e.svc.credentialsRef(u.UID), data, e.svc.ownerOf(u)); err != nil {
			e.t.Fatal(err)
		}
		changed := s.changedAt
		if changed.IsZero() {
			changed = now
		}
		p := &authv1alpha1.PasswordStatus{ChangedAt: &metav1.Time{Time: changed}, MustChange: s.temporary}
		if s.temporary {
			exp := s.expires
			if exp.IsZero() {
				exp = now.Add(24 * time.Hour)
			}
			p.ExpiresAt = &metav1.Time{Time: exp}
		}
		u.Status.Password = p
	}
	if s.locked {
		until := metav1.NewTime(now.Add(time.Hour))
		u.Status.LockedUntil = &until
	}
	u.Status.CreatedBy = s.createdBy
	u.Status.State = e.svc.stateOf(u, now)
	if s.state != "" {
		u.Status.State = s.state
	}
	if err := e.c.Status().Update(e.ctx, u); err != nil {
		e.t.Fatal(err)
	}
	return tu
}

func (e *testEnv) user(name string) *authv1alpha1.MeshiUser {
	e.t.Helper()
	var u authv1alpha1.MeshiUser
	if err := e.c.Get(e.ctx, client.ObjectKey{Namespace: testNS, Name: name}, &u); err != nil {
		e.t.Fatal(err)
	}
	return &u
}

func (e *testEnv) credentials(uid types.UID) map[string][]byte {
	e.t.Helper()
	_, data, err := e.store.Get(e.ctx, e.svc.credentialsRef(uid), "")
	if err != nil {
		e.t.Fatal(err)
	}
	return data
}

// password runs the password step a second after the last one, past
// the limit per user name.
func (e *testEnv) password(name, pw string) (*Result, error) {
	e.clock.Add(time.Second)
	return e.svc.Password(e.ctx, PasswordInput{Username: name, Password: pw, Origin: origin})
}

func (e *testEnv) mustPassword(name, pw string) *Result {
	e.t.Helper()
	res, err := e.password(name, pw)
	if err != nil {
		e.t.Fatalf("password step of %s: %v", name, err)
	}
	return res
}

// code is the TOTP code of the next step, so that no code is used twice.
func (e *testEnv) code(seed []byte) string {
	e.clock.Add(totp.Period)
	c := totp.CodeAt(seed, totp.StepAt(e.clock.Now()))
	e.secret(c)
	return c
}

// login runs a sign-in to its end: the password, the code, the TOTP
// enrolment and the password change as they come.
func (e *testEnv) login(tu *testUser) *Result {
	e.t.Helper()
	res := e.mustPassword(tu.name, tu.password)
	var err error
	for steps := 0; res.Next != NextDone; steps++ {
		if steps > 4 {
			e.t.Fatalf("sign-in of %s does not end: %s", tu.name, res.Next)
		}
		switch res.Next {
		case NextMFA:
			res, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(tu.seed), Origin: origin})
		case NextMFAEnrollment:
			var en *Enrollment
			if en, err = e.svc.StartEnrollment(e.ctx, StepInput{Step: res.Step, Origin: origin}); err != nil {
				break
			}
			e.secret(en.Secret)
			if tu.seed, err = totp.DecodeSeed(en.Secret); err != nil {
				break
			}
			res, err = e.svc.ConfirmEnrollment(e.ctx, CodeInput{Step: en.Step, Code: e.code(tu.seed), Origin: origin})
			if err == nil {
				tu.codes = res.RecoveryCodes
				e.secret(tu.codes...)
			}
		case NextPasswordChange:
			pw := e.newPassword()
			res, err = e.svc.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: pw, Origin: origin})
			if err == nil {
				tu.password = pw
			}
		default:
			e.t.Fatalf("unknown step %q", res.Next)
		}
		if err != nil {
			e.t.Fatalf("sign-in of %s: %v", tu.name, err)
		}
	}
	return res
}

func authError(t *testing.T, err error) *authz.AuthError {
	t.Helper()
	var ae *authz.AuthError
	if !errors.As(err, &ae) {
		t.Fatalf("want an *authz.AuthError, got %v", err)
	}
	return ae
}

func wantAuthError(t *testing.T, err error, status int, code string) *authz.AuthError {
	t.Helper()
	ae := authError(t, err)
	if ae.Status != status || ae.Code != code {
		t.Fatalf("want %d %s, got %d %s (%s)", status, code, ae.Status, ae.Code, ae.Message)
	}
	return ae
}

// manager is a user-admin's principal, with its grants.
func (e *testEnv) manager(name string) *authz.Principal {
	p := &authz.Principal{Name: authz.UserName(name), Kind: authz.KindUser, User: name, UserUID: types.UID(name + "-uid"), Method: authz.MethodLocal}
	p.SetGrants(e.authz.Snapshot().Grants(p, e.clock.Now()))
	return p
}

func TestSignInSteps(t *testing.T) {
	cases := []struct {
		name  string
		local string
		user  userSpec
		// steps are the steps after the password, in order.
		steps []string
		mfa   bool
	}{
		{name: "password only", local: "mfa: {required: false}", steps: nil},
		{name: "TOTP", local: "mfa: {required: true}", user: userSpec{totp: true}, steps: []string{NextMFA}, mfa: true},
		{name: "TOTP not required but enrolled", local: "mfa: {required: false}", user: userSpec{totp: true}, steps: []string{NextMFA}, mfa: true},
		{name: "enrolment", local: "mfa: {required: true}", steps: []string{NextMFAEnrollment}, mfa: true},
		{
			name: "reset that kept TOTP: the code before the change", local: "mfa: {required: true}",
			user: userSpec{totp: true, temporary: true}, steps: []string{NextMFA, NextPasswordChange}, mfa: true,
		},
		{
			name: "temporary without TOTP: enrolment before the change", local: "mfa: {required: true}",
			user: userSpec{temporary: true}, steps: []string{NextMFAEnrollment, NextPasswordChange}, mfa: true,
		},
		{
			name: "password older than maxAge", local: "mfa: {required: false}\npassword: {maxAge: 720h}",
			user: userSpec{changedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}, steps: []string{NextPasswordChange},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, authYAML(tc.local, ""))
			tu := e.addUser("alice", tc.user)
			gen := e.user("alice").Status.CredentialGeneration
			res := e.mustPassword("alice", tu.password)
			var seen []string
			for res.Next != NextDone && len(seen) < 5 {
				seen = append(seen, res.Next)
				if res.Step == "" {
					t.Fatalf("step %s without a step cookie", res.Next)
				}
				var err error
				switch res.Next {
				case NextMFA:
					res, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(tu.seed), Origin: origin})
				case NextMFAEnrollment:
					en, err2 := e.svc.StartEnrollment(e.ctx, StepInput{Step: res.Step, Origin: origin})
					if err2 != nil {
						t.Fatal(err2)
					}
					e.secret(en.Secret)
					if !strings.HasPrefix(en.URI, "otpauth://totp/meshi%20%28meshi.example.com%29:alice?secret=") {
						t.Errorf("URI %s", en.URI)
					}
					tu.seed, _ = totp.DecodeSeed(en.Secret)
					res, err = e.svc.ConfirmEnrollment(e.ctx, CodeInput{Step: en.Step, Code: e.code(tu.seed), Origin: origin})
					if err == nil && len(res.RecoveryCodes) != recovery.Count {
						t.Errorf("%d recovery codes", len(res.RecoveryCodes))
					}
					e.secret(res.RecoveryCodes...)
				case NextPasswordChange:
					res, err = e.svc.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: e.newPassword(), Origin: origin})
				}
				if err != nil {
					t.Fatalf("after %v: %v", seen, err)
				}
			}
			if strings.Join(seen, ",") != strings.Join(tc.steps, ",") {
				t.Fatalf("steps %v, want %v", seen, tc.steps)
			}
			if res.SignIn == nil || res.Step != "" {
				t.Fatalf("done without a sign-in: %+v", res)
			}
			u := e.user("alice")
			if res.SignIn.MFA != tc.mfa || res.SignIn.User.Status.CredentialGeneration != u.Status.CredentialGeneration {
				t.Errorf("sign-in %+v, user generation %d", res.SignIn, u.Status.CredentialGeneration)
			}
			if u.Status.LastSignIn == nil || u.Status.LastSignIn.Method != authv1alpha1.MethodLocal || u.Status.LastSignIn.Address != origin.Address {
				t.Errorf("last sign-in %+v", u.Status.LastSignIn)
			}
			if u.Status.State != authv1alpha1.UserActive || u.Status.FailedAttempts != 0 {
				t.Errorf("state %s, failed attempts %d", u.Status.State, u.Status.FailedAttempts)
			}
			changes := 0
			for _, s := range tc.steps {
				if s == NextMFAEnrollment || s == NextPasswordChange {
					changes++
				}
			}
			if got := u.Status.CredentialGeneration - gen; got != int64(changes) {
				t.Errorf("the credential generation went up by %d, want %d", got, changes)
			}
			if n := len(e.rec.Named(audit.LoginSuccess)); n != 1 {
				t.Errorf("%d auth.login.success events", n)
			}
		})
	}
}

func TestDisabledAndInactiveOnlyAfterEveryFactor(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", "users: {inactiveAfter: 168h}\n"))
	dis := e.addUser("dora", userSpec{totp: true, disabled: true})
	old := e.addUser("olaf", userSpec{totp: true, created: e.clock.Now().Add(-30 * 24 * time.Hour)})

	// A wrong password: the generic answer, as for anybody.
	res := e.mustPassword("dora", "wrong-password-1")
	_, err := e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: "123456", Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)

	// Every factor right: then the state.
	res = e.mustPassword("dora", dis.password)
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(dis.seed), Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeUserDisabled)

	res = e.mustPassword("olaf", old.password)
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(old.seed), Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeUserInactive)
}

func TestUniformAnswers(t *testing.T) {
	for _, required := range []bool{true, false} {
		t.Run(fmt.Sprintf("mfa required %v", required), func(t *testing.T) {
			e := newEnv(t, authYAML(fmt.Sprintf("mfa: {required: %v}", required), ""))
			alice := e.addUser("alice", userSpec{totp: true})
			e.addUser("bob", userSpec{external: true})
			carol := e.addUser("carol", userSpec{locked: true})
			e.addUser("dave", userSpec{noPassword: true})
			erin := e.addUser("erin", userSpec{temporary: true, expires: e.clock.Now().Add(-time.Minute)})

			attempts := []struct{ name, pw string }{
				{"alice", "wrong-password-1"},
				{"nobody", "wrong-password-2"},
				{"bob", "wrong-password-3"},
				{"carol", carol.password},
				{"dave", "wrong-password-4"},
				{"erin", erin.password},
				{"Not A Name!", "wrong-password-5"},
			}
			var length int
			var message string
			for _, a := range attempts {
				before := len(e.store.Calls())
				versions := map[string]string{}
				for _, n := range []string{"alice", "bob", "carol", "dave", "erin"} {
					versions[n] = e.user(n).ResourceVersion
				}
				res, err := e.password(a.name, a.pw)
				if !required {
					ae := wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
					if message == "" {
						message = ae.Message
					}
					if ae.Message != message || strings.Contains(ae.Message, "code") {
						t.Errorf("%s: message %q", a.name, ae.Message)
					}
				} else {
					if err != nil || res.Next != NextMFA {
						t.Fatalf("%s: %+v, %v", a.name, res, err)
					}
					if length == 0 {
						length = len(res.Step)
					}
					if len(res.Step) != length {
						t.Errorf("%s: step cookie of %d bytes, others %d", a.name, len(res.Step), length)
					}
					_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: "123456", Origin: origin})
					ae := wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
					if message == "" {
						message = ae.Message
					}
					if ae.Message != message {
						t.Errorf("%s: message %q, others %q", a.name, ae.Message, message)
					}
				}
				for _, c := range e.store.Calls()[before:] {
					if c.Op == secrets.OpGet && a.name != "alice" {
						t.Errorf("%s: the credentials were read (%s)", a.name, c.Ref.Name)
					}
					if c.Op != secrets.OpGet {
						t.Errorf("%s: a secret was written (%s %s)", a.name, c.Op, c.Ref.Name)
					}
				}
				for n, v := range versions {
					if n != a.name || n != "alice" {
						if got := e.user(n).ResourceVersion; got != v {
							t.Errorf("%s: user %s was written", a.name, n)
						}
					}
				}
			}
			if required {
				// A right password leads to a cookie of the same length.
				res := e.mustPassword("alice", alice.password)
				if len(res.Step) != length {
					t.Errorf("the cookie of a right password has %d bytes, of a wrong one %d", len(res.Step), length)
				}
			}
			if !strings.Contains(message, "After 10 failed attempts an account is locked for 30 minutes.") {
				t.Errorf("message %q", message)
			}
			// One failure counted, for the one wrong password of a real user.
			if got := e.user("alice").Status.FailedAttempts; got != 1 {
				t.Errorf("alice has %d failed attempts, want 1", got)
			}
			if got := e.thr.fails.Load(); got != int64(len(attempts)) {
				t.Errorf("the throttle counted %d failures, want %d", got, len(attempts))
			}
			for _, ev := range e.rec.Named(audit.LoginFailure) {
				if ev.Target == nil || ev.Target.Name == "nobody" {
					t.Errorf("an unknown name is recorded in clear: %+v", ev.Target)
				}
			}
		})
	}
}

func TestAnswerFloor(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	for _, a := range []struct{ name, pw string }{{"alice", alice.password}, {"alice", "wrong-password"}, {"nobody", "x"}} {
		before := e.clock.Slept()
		res, err := e.password(a.name, a.pw)
		if err != nil {
			t.Fatal(err)
		}
		if d := e.clock.Slept() - before; d != MinAnswerTime {
			t.Errorf("%s: the password step waited %s, want %s", a.name, d, MinAnswerTime)
		}
		before = e.clock.Slept()
		_, _ = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: "000000", Origin: origin})
		if d := e.clock.Slept() - before; d != MinAnswerTime {
			t.Errorf("%s: the code step waited %s, want %s", a.name, d, MinAnswerTime)
		}
	}
}

func TestLimitPerUserName(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}", ""))
	e.addUser("alice", userSpec{})
	_, _ = e.password("alice", "x")
	_, err := e.svc.Password(e.ctx, PasswordInput{Username: " ALICE ", Password: "y", Origin: origin})
	ae := wantAuthError(t, err, http.StatusTooManyRequests, authz.CodeTooManyFailures)
	if ae.RetryAfter <= 0 {
		t.Errorf("no Retry-After")
	}
	// Unknown names are limited the same way.
	_, _ = e.password("nobody", "x")
	_, err = e.svc.Password(e.ctx, PasswordInput{Username: "nobody", Password: "y", Origin: origin})
	wantAuthError(t, err, http.StatusTooManyRequests, authz.CodeTooManyFailures)
}

func TestLockout(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}\nlockout: {attempts: 3, duration: 30m}", ""))
	alice := e.addUser("alice", userSpec{})
	for i := 1; i <= 2; i++ {
		_, err := e.password("alice", "wrong-password")
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
		if got := e.user("alice").Status.FailedAttempts; got != int32(i) {
			t.Fatalf("after %d failures the counter is %d", i, got)
		}
	}
	_, err := e.password("alice", "wrong-password")
	ae := wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	if !strings.Contains(ae.Message, "After 3 failed attempts an account is locked for 30 minutes.") {
		t.Errorf("message %q", ae.Message)
	}
	u := e.user("alice")
	if u.Status.LockedUntil == nil || !u.Status.LockedUntil.Time.Equal(e.clock.Now().Add(30*time.Minute).Truncate(time.Second)) ||
		u.Status.FailedAttempts != 0 || u.Status.State != authv1alpha1.UserLocked {
		t.Fatalf("after the third failure: %+v", u.Status)
	}
	if n := len(e.rec.Named(audit.Lockout)); n != 1 {
		t.Errorf("%d auth.lockout events", n)
	}

	// While locked: the right password fails, and nothing is read or
	// written.
	rv := u.ResourceVersion
	before := len(e.store.Calls())
	_, err = e.password("alice", alice.password)
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	_, err = e.password("alice", "wrong-password")
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	if e.user("alice").ResourceVersion != rv || len(e.store.Calls()) != before {
		t.Errorf("a locked user's attempts wrote or read something")
	}

	e.clock.Add(31 * time.Minute)
	if res := e.login(alice); res.Next != NextDone {
		t.Fatal(res.Next)
	}
	if u := e.user("alice"); u.Status.FailedAttempts != 0 || u.Status.State != authv1alpha1.UserActive {
		t.Errorf("after the lockout: %+v", u.Status)
	}
}

func TestCounterNotResetByThePasswordAlone(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}\nlockout: {attempts: 3, duration: 30m}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	res := e.mustPassword("alice", "wrong-password")
	_, err := e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(alice.seed), Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	// The right password and a wrong code: 2.
	res = e.mustPassword("alice", alice.password)
	if got := e.user("alice").Status.FailedAttempts; got != 1 {
		t.Fatalf("the right password changed the counter to %d", got)
	}
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: "000000", Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	if got := e.user("alice").Status.FailedAttempts; got != 2 {
		t.Fatalf("counter %d, want 2", got)
	}
	e.login(alice)
	if got := e.user("alice").Status.FailedAttempts; got != 0 {
		t.Errorf("a complete sign-in left the counter at %d", got)
	}
}

// TestLockedDuringTheCheck: attempts at the same time read the user
// before any of them is counted. An attempt with the right factors does
// not finish its sign-in when the others locked the user meanwhile: the
// status write of the sign-in sees the lock.
func TestLockedDuringTheCheck(t *testing.T) {
	var uids atomic.Int64
	var lockFirst atomic.Bool
	var clock *testClock
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithStatusSubresource(&authv1alpha1.MeshiUser{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetUID() == "" {
					obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uids.Add(1))))
				}
				return c.Create(ctx, obj, opts...)
			},
			// The failures of other attempts lock the user just before
			// this status write.
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				if lockFirst.CompareAndSwap(true, false) {
					u := &authv1alpha1.MeshiUser{}
					if err := c.Get(ctx, client.ObjectKeyFromObject(obj), u); err != nil {
						return err
					}
					until := metav1.NewTime(clock.Now().Add(30 * time.Minute))
					u.Status.LockedUntil, u.Status.FailedAttempts, u.Status.State = &until, 0, authv1alpha1.UserLocked
					if err := c.Status().Update(ctx, u); err != nil {
						return err
					}
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).Build()

	for _, mfa := range []bool{true, false} {
		t.Run(fmt.Sprintf("mfa=%v", mfa), func(t *testing.T) {
			e := newEnvWith(t, authYAML(fmt.Sprintf("mfa: {required: %v}\nlockout: {attempts: 3, duration: 30m}", mfa), ""), c)
			clock = e.clock
			name := fmt.Sprintf("user-%v", mfa)
			tu := e.addUser(name, userSpec{totp: mfa})
			var err error
			if mfa {
				res := e.mustPassword(name, tu.password)
				code := e.code(tu.seed)
				lockFirst.Store(true)
				_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: code, Origin: origin})
			} else {
				lockFirst.Store(true)
				_, err = e.password(name, tu.password)
			}
			wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
			if u := e.user(name); u.Status.LastSignIn != nil || !Locked(u, e.clock.Now()) {
				t.Errorf("a locked user signed in: %+v", u.Status)
			}
			if n := len(e.rec.Named(audit.LoginSuccess)); n != 0 {
				t.Errorf("%d auth.login.success events", n)
			}
		})
	}
}

func TestTOTPCodeWorksOnce(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	code := e.code(alice.seed)
	res := e.mustPassword("alice", alice.password)
	if _, err := e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: code, Origin: origin}); err != nil {
		t.Fatal(err)
	}
	res = e.mustPassword("alice", alice.password)
	_, err := e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: code, Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	if got := e.user("alice").Status.FailedAttempts; got != 1 {
		t.Errorf("a replayed code counted %d failures", got)
	}
	fails := e.rec.Named(audit.MFAFailure)
	if len(fails) != 1 || fails[0].Reason != "code_used" {
		t.Errorf("events %+v", fails)
	}
}

func TestRecoveryCodeWorksOnce(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	rc := alice.codes[3]
	res := e.mustPassword("alice", alice.password)
	res, err := e.svc.MFA(e.ctx, MFAInput{Step: res.Step, RecoveryCode: rc, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	if res.Next != NextDone || res.RecoveryCodesLeft == nil || *res.RecoveryCodesLeft != recovery.Count-1 {
		t.Fatalf("result %+v", res)
	}
	if got := e.user("alice").Status.MFA.RecoveryCodesLeft; got != recovery.Count-1 {
		t.Errorf("status says %d codes left", got)
	}
	if n := len(e.rec.Named(audit.RecoveryCodeUsed)); n != 1 {
		t.Errorf("%d auth.recovery_code.used events", n)
	}
	res = e.mustPassword("alice", alice.password)
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, RecoveryCode: rc, Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	if got := e.user("alice").Status.FailedAttempts; got != 1 {
		t.Errorf("a used recovery code counted %d failures", got)
	}
	// Both, or neither: 422.
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: "123456", RecoveryCode: rc, Origin: origin})
	wantAuthError(t, err, http.StatusUnprocessableEntity, "invalid")
}

func TestStepCookie(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	res := e.mustPassword("alice", alice.password)

	// Another step's cookie, a forged one, a missing one, and one past
	// its lifetime: invalid_session, which the UI answers by starting the
	// sign-in again; never invalid_credentials, which it shows as a wrong
	// password or code.
	_, err := e.svc.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: e.newPassword(), Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step + "x", Code: "123456", Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	_, err = e.svc.MFA(e.ctx, MFAInput{Code: "123456", Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	e.clock.Add(StepLifetime)
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(alice.seed), Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)

	// A reset between the steps ends the sign-in.
	res = e.mustPassword("alice", alice.password)
	e.addUser("admin", userSpec{})
	e.authz.SetConfiguration(mustConfig(t, authYAML("", adminBinding)).Bindings(), nil)
	if _, err := e.svc.ResetMFA(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "alice", Reason: "lost phone"}); err == nil {
		_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(alice.seed), Origin: origin})
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	} else {
		t.Fatal(err)
	}
}

func mustConfig(t *testing.T, yaml string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAdminResets(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", adminBinding))
	e.addUser("admin", userSpec{totp: true})
	alice := e.addUser("alice", userSpec{totp: true})
	viewer := &authz.Principal{Name: "user:victor", Kind: authz.KindUser, User: "victor", UserUID: "victor-uid", Method: authz.MethodLocal}
	admin := e.manager("admin")

	_, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: admin, Name: "alice", Reason: "x"})
	wantAuthError(t, err, http.StatusUnprocessableEntity, "invalid")
	_, err = e.svc.ResetPassword(e.ctx, ResetInput{Caller: viewer, Name: "alice", Reason: "ticket 1"})
	wantAuthError(t, err, http.StatusForbidden, authz.CodeForbidden)
	_, err = e.svc.ResetPassword(e.ctx, ResetInput{Caller: admin, Name: "admin", Reason: "ticket 1"})
	if err == nil {
		t.Fatal("a user-admin reset their own password")
	}
	_, err = e.svc.ResetPassword(e.ctx, ResetInput{Caller: admin, Name: "nobody", Reason: "ticket 1"})
	wantAuthError(t, err, http.StatusNotFound, "not_found")

	// Lock alice, then reset: the TOTP stays, the lockout goes.
	oldPassword := alice.password
	for range 10 {
		_, _ = e.password("alice", "wrong-password")
	}
	if !locked(e.user("alice"), e.clock.Now()) {
		t.Fatal("alice is not locked")
	}
	gen := e.user("alice").Status.CredentialGeneration
	tp, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: admin, Name: "alice", Reason: "ticket 2", Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(tp.Password)
	u := e.user("alice")
	if len(tp.Password) != password.TemporaryLength || !tp.ExpiresAt.Equal(e.clock.Now().Add(24*time.Hour)) ||
		u.Status.CredentialGeneration != gen+1 || locked(u, e.clock.Now()) || !u.Status.Password.MustChange ||
		u.Status.State != authv1alpha1.UserPendingPasswordChange || u.Status.MFA == nil {
		t.Fatalf("after the reset: %+v, %+v", tp, u.Status)
	}
	ev := e.rec.Named(audit.PasswordReset)
	if len(ev) != 1 || ev[0].Reason != "ticket 2" || ev[0].Actor.Name != "user:admin" {
		t.Errorf("events %+v", ev)
	}

	// The old password is in the history: the change refuses it.
	alice.password = tp.Password
	res := e.mustPassword("alice", alice.password)
	if res.Next != NextMFA {
		t.Fatalf("a reset that kept TOTP skipped the code: %s", res.Next)
	}
	res, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.code(alice.seed), Origin: origin})
	if err != nil || res.Next != NextPasswordChange {
		t.Fatalf("%+v %v", res, err)
	}
	for _, bad := range []string{oldPassword, tp.Password, "short1", "alice-Plum-2-lantern"} {
		_, err = e.svc.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: bad, Origin: origin})
		ae := wantAuthError(t, err, http.StatusUnprocessableEntity, authz.CodePasswordPolicy)
		var pe *PolicyError
		if !errors.As(err, &pe) || len(pe.Violations) == 0 {
			t.Fatalf("no violations: %v", err)
		}
		if strings.Contains(ae.Message, bad) {
			t.Errorf("the message repeats the password")
		}
	}
	res, err = e.svc.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: e.newPassword(), Origin: origin})
	if err != nil || res.Next != NextDone {
		t.Fatalf("%+v %v", res, err)
	}
	if hist := password.ParseHistory(e.credentials(alice.uid)[password.HistoryKey]); len(hist) != 1 {
		t.Errorf("history of %d, want the password before the reset only", len(hist))
	}

	// With resetMFA: enrolment again.
	tp, err = e.svc.ResetPassword(e.ctx, ResetInput{Caller: admin, Name: "alice", Reason: "lost phone", ResetMFA: true})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(tp.Password)
	if data := e.credentials(alice.uid); data[totp.Key] != nil || data[recovery.Key] != nil {
		t.Errorf("the reset kept the TOTP seed")
	}
	alice.password = tp.Password
	if res := e.mustPassword("alice", alice.password); res.Next != NextMFAEnrollment {
		t.Errorf("after resetMFA: %s", res.Next)
	}
	if len(e.rec.Named(audit.MFAReset)) != 1 {
		t.Errorf("no auth.mfa.reset")
	}

	// MFA reset alone.
	e.login(alice)
	gen = e.user("alice").Status.CredentialGeneration
	u, err = e.svc.ResetMFA(e.ctx, ResetInput{Caller: admin, Name: "alice", Reason: "new phone"})
	if err != nil {
		t.Fatal(err)
	}
	if u.Status.MFA != nil || u.Status.CredentialGeneration != gen+1 || e.credentials(alice.uid)[totp.Key] != nil {
		t.Errorf("after the MFA reset: %+v", u.Status)
	}
}

func TestEscalationThroughReset(t *testing.T) {
	// The user-admin may not reset an admin: the admin holds hosts.write,
	// which the user-admin lacks.
	more := adminBinding + "  - {name: ops, role: admin, namespaces: [\"*\"], subjects: [{kind: User, name: olga}]}\n"
	e := newEnv(t, authYAML("mfa: {required: false}", more))
	e.addUser("admin", userSpec{})
	e.addUser("olga", userSpec{})
	_, err := e.svc.ResetPassword(e.ctx, ResetInput{Caller: e.manager("admin"), Name: "olga", Reason: "ticket 3"})
	ae := authError(t, err)
	if ae.Status != http.StatusForbidden {
		t.Fatalf("got %d %s", ae.Status, ae.Code)
	}
}

func TestUnlockAndCreate(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}\nlockout: {attempts: 2, duration: 1h}", adminBinding))
	e.addUser("admin", userSpec{})
	alice := e.addUser("alice", userSpec{})
	_, _ = e.password("alice", "wrong-password")
	_, _ = e.password("alice", "wrong-password")
	if !locked(e.user("alice"), e.clock.Now()) {
		t.Fatal("not locked")
	}
	u, err := e.svc.Unlock(e.ctx, UnlockInput{Caller: e.manager("admin"), Name: "alice", Reason: "called the desk"})
	if err != nil || u.Status.LockedUntil != nil {
		t.Fatalf("%v %+v", err, u)
	}
	if len(e.rec.Named(audit.Unlock)) != 1 {
		t.Errorf("no auth.unlock")
	}
	e.login(alice)

	tp, err := e.svc.CreateUser(e.ctx, NewUserInput{Caller: e.manager("admin"), Name: "bruno", DisplayName: "Bruno", Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(tp.Password)
	if tp.User.Status.CreatedBy != "user:admin" || !tp.User.Status.Password.MustChange || tp.User.Finalizers[0] != authv1alpha1.FinalizerCredentials {
		t.Errorf("new user %+v", tp.User)
	}
	bruno := &testUser{name: "bruno", uid: tp.User.UID, password: tp.Password}
	if res := e.login(bruno); res.SignIn == nil {
		t.Fatal("bruno cannot sign in")
	}
	_, err = e.svc.CreateUser(e.ctx, NewUserInput{Caller: e.manager("admin"), Name: "bruno"})
	wantAuthError(t, err, http.StatusConflict, "conflict")
	_, err = e.svc.CreateUser(e.ctx, NewUserInput{Caller: e.manager("admin"), Name: "Bad_Name"})
	wantAuthError(t, err, http.StatusUnprocessableEntity, "invalid")
}

func TestSelfService(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	p := &authz.Principal{Name: "user:alice", Kind: authz.KindUser, User: "alice", UserUID: alice.uid, Method: authz.MethodLocal}

	_, err := e.svc.ChangeOwnPassword(e.ctx, OwnPasswordInput{Principal: p, Current: alice.password, NewPassword: e.newPassword(), Origin: origin})
	wantAuthError(t, err, http.StatusUnprocessableEntity, "invalid")
	_, err = e.svc.ChangeOwnPassword(e.ctx, OwnPasswordInput{Principal: p, Current: "wrong-password", NewPassword: e.newPassword(), Code: "123456", Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	if e.user("alice").Status.FailedAttempts != 1 {
		t.Errorf("a wrong current password was not counted")
	}
	gen := e.user("alice").Status.CredentialGeneration
	pw := e.newPassword()
	u, err := e.svc.ChangeOwnPassword(e.ctx, OwnPasswordInput{Principal: p, Current: alice.password, NewPassword: pw, Code: e.code(alice.seed), Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	alice.password = pw
	if u.Status.CredentialGeneration != gen+1 {
		t.Errorf("the generation did not go up")
	}

	// A provider user has no password here.
	ext := &authz.Principal{Name: "user:bob", Kind: authz.KindUser, User: "bob", Provider: "corp"}
	_, err = e.svc.ChangeOwnPassword(e.ctx, OwnPasswordInput{Principal: ext, Current: "x", NewPassword: "y"})
	wantAuthError(t, err, http.StatusForbidden, authz.CodeForbidden)

	// A new authenticator: password and a recovery code, then the new code.
	en, err := e.svc.StartOwnTOTP(e.ctx, OwnFactorsInput{Principal: p, Password: alice.password, Code: alice.codes[0], Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(en.Secret)
	seed, _ := totp.DecodeSeed(en.Secret)
	_, err = e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: en.Step, Code: "000000", Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	own, err := e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: en.Step, Code: e.code(seed), Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(own.RecoveryCodes...)
	alice.seed, alice.codes = seed, own.RecoveryCodes
	if len(own.RecoveryCodes) != recovery.Count || own.User.Status.CredentialGeneration != gen+2 {
		t.Errorf("enrolment %+v", own.User.Status)
	}
	// The same step cookie does not work twice: a 409, which leaves the
	// session that asked alone.
	_, err = e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: en.Step, Code: e.code(seed), Origin: origin})
	wantAuthError(t, err, http.StatusConflict, "conflict")
	// A step whose seed cannot be read (a forged one): the same 409, not
	// the 401 of a sign-in, which would end the session.
	en2, err := e.svc.StartOwnTOTP(e.ctx, OwnFactorsInput{Principal: p, Password: alice.password, Code: own.RecoveryCodes[2], Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(en2.Secret)
	st, err := e.svc.openStep(e.ctx, en2.Step, kindAccount, NextMFAEnrollment)
	if err != nil {
		t.Fatal(err)
	}
	st.Seed = "not base32!"
	forged, err := e.svc.seal(st)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: forged, Code: "123456", Origin: origin})
	wantAuthError(t, err, http.StatusConflict, "conflict")

	codes, err := e.svc.RenewRecoveryCodes(e.ctx, OwnFactorsInput{Principal: p, Password: alice.password, Code: e.code(alice.seed), Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(codes...)
	if len(codes) != recovery.Count || e.user("alice").Status.CredentialGeneration != gen+2 {
		t.Errorf("renewal: %d codes", len(codes))
	}
	res := e.mustPassword("alice", alice.password)
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, RecoveryCode: own.RecoveryCodes[1], Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	res = e.mustPassword("alice", alice.password)
	if _, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, RecoveryCode: codes[1], Origin: origin}); err != nil {
		t.Errorf("a renewed code: %v", err)
	}
}

func TestAnnotationReset(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true, locked: true})
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "alice"}}
	annotate := func(value string) {
		t.Helper()
		u := e.user("alice")
		if u.Annotations == nil {
			u.Annotations = map[string]string{}
		}
		u.Annotations[authv1alpha1.AnnotationCredentialReset] = value
		if err := e.c.Update(e.ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	reconcileOnce := func() ctrl.Result {
		t.Helper()
		res, err := e.svc.Reconcile(e.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	annotate(`{"id":"r1","mfa":true,"reason":"lost phone, ticket 123"}`)
	gen := e.user("alice").Status.CredentialGeneration
	reconcileOnce()
	u := e.user("alice")
	if _, ok := u.Annotations[authv1alpha1.AnnotationCredentialReset]; ok {
		t.Error("the annotation stays")
	}
	c := apimeta.FindStatusCondition(u.Status.Conditions, ConditionCredentialReset)
	if u.Status.ObservedResetID != "r1" || u.Status.CredentialGeneration != gen+1 || u.Status.MFA != nil ||
		locked(u, e.clock.Now()) || c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "meshi-auth-resets-alice-uid") {
		t.Fatalf("after the reset: %+v", u.Status)
	}
	_, data, err := e.store.Get(e.ctx, e.svc.resetRef(alice.uid), "")
	if err != nil {
		t.Fatal(err)
	}
	temp := string(data[KeyPassword])
	e.secret(temp)
	if string(data[KeyUsername]) != "alice" || string(data[KeyUID]) != string(alice.uid) || len(temp) != password.TemporaryLength ||
		string(data[KeyExpiresAt]) != e.clock.Now().Add(24*time.Hour).UTC().Format(time.RFC3339) {
		t.Errorf("reset secret keys %v", len(data))
	}
	ev := e.rec.Named(audit.PasswordReset)
	if len(ev) != 1 || ev[0].Actor.Kind != audit.KindKubernetes || !strings.HasPrefix(ev[0].Actor.Name, "kubernetes:") || ev[0].Reason != "lost phone, ticket 123" {
		t.Errorf("events %+v", ev)
	}

	// The same ID again: the annotation goes, nothing else happens.
	annotate(`{"id":"r1","mfa":true,"reason":"lost phone, ticket 123"}`)
	reconcileOnce()
	if u := e.user("alice"); u.Status.CredentialGeneration != gen+1 || u.Annotations[authv1alpha1.AnnotationCredentialReset] != "" {
		t.Errorf("an ID was handled twice")
	}

	// Not valid: a condition, and the annotation stays for a fix.
	annotate(`{"id":"r2","mfaa":true,"reason":"typo"}`)
	reconcileOnce()
	u = e.user("alice")
	if c := apimeta.FindStatusCondition(u.Status.Conditions, ConditionCredentialReset); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "Invalid" {
		t.Errorf("condition %+v", c)
	}
	if u.Annotations[authv1alpha1.AnnotationCredentialReset] == "" {
		t.Errorf("a broken annotation was removed")
	}
	u.Annotations = nil
	if err := e.c.Update(e.ctx, u); err != nil {
		t.Fatal(err)
	}

	// The sign-in with the temporary password ends with a change; the
	// reset secret then goes.
	alice.password = temp
	e.login(alice)
	if _, _, err := e.store.Get(e.ctx, e.svc.resetRef(alice.uid), ""); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the reset secret stays after the change: %v", err)
	}

	// An unused temporary password: its secret goes when it expires.
	annotate(`{"id":"r3","reason":"forgot it"}`)
	reconcileOnce()
	_, data, _ = e.store.Get(e.ctx, e.svc.resetRef(alice.uid), "")
	e.secret(string(data[KeyPassword]))
	if res := reconcileOnce(); res.RequeueAfter <= 0 || res.RequeueAfter > 24*time.Hour+time.Second {
		t.Errorf("requeue after %s", res.RequeueAfter)
	}
	e.clock.Add(25 * time.Hour)
	reconcileOnce()
	if _, _, err := e.store.Get(e.ctx, e.svc.resetRef(alice.uid), ""); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the expired reset secret stays: %v", err)
	}
}

func TestKubernetesActor(t *testing.T) {
	u := &authv1alpha1.MeshiUser{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{
		{Manager: "meshi", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:type":{}}}`)}},
		{Manager: "kubectl-annotate", Time: &metav1.Time{Time: time.Unix(100, 0)},
			FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:metadata":{"f:annotations":{".":{},"f:auth.meshi.zhurko.de/credential-reset":{}}}}`)}},
		{Manager: "broken", FieldsV1: &metav1.FieldsV1{Raw: []byte(`not json`)}},
	}}}
	if a := kubernetesActor(u); a.Name != "kubernetes:kubectl-annotate" || a.Kind != audit.KindKubernetes {
		t.Errorf("actor %+v", a)
	}
	if a := kubernetesActor(&authv1alpha1.MeshiUser{}); a.Name != "kubernetes:unknown" {
		t.Errorf("actor %+v", a)
	}
}

func TestFinalizer(t *testing.T) {
	e := newEnv(t, authYAML("", ""))
	alice := e.addUser("alice", userSpec{})
	u := e.user("alice")
	u.Finalizers = nil
	if err := e.c.Update(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "alice"}}
	if _, err := e.svc.Reconcile(e.ctx, req); err != nil {
		t.Fatal(err)
	}
	if u := e.user("alice"); len(u.Finalizers) != 1 {
		t.Fatalf("finalizers %v", u.Finalizers)
	}
	if err := e.c.Delete(e.ctx, e.user("alice")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reconcile(e.ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.store.Get(e.ctx, e.svc.credentialsRef(alice.uid), ""); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the credentials stay: %v", err)
	}
	var gone authv1alpha1.MeshiUser
	if err := e.c.Get(e.ctx, req.NamespacedName, &gone); err == nil {
		t.Errorf("the user stays: %v", gone.Finalizers)
	}
}

func TestBootstrap(t *testing.T) {
	e := newEnv(t, authYAML("bootstrap: {username: admin}\nmfa: {required: false}", ""))
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	u := e.user("admin")
	if u.Status.CreatedBy != CreatedByMeshi || u.Spec.Type != authv1alpha1.UserLocal || !u.Status.Password.MustChange {
		t.Fatalf("bootstrap user %+v", u.Status)
	}
	_, data, err := e.store.Get(e.ctx, e.svc.bootstrapRef(), "")
	if err != nil {
		t.Fatal(err)
	}
	temp := string(data[KeyPassword])
	e.secret(temp)
	if string(data[KeyUsername]) != "admin" || string(data[KeyUID]) != string(u.UID) ||
		string(data[KeyExpiresAt]) != e.clock.Now().Add(BootstrapLifetime).UTC().Format(time.RFC3339) {
		t.Errorf("bootstrap secret: %d keys", len(data))
	}
	canManage := func(a *authz.BindingAuthorizer, uid types.UID) bool {
		p := &authz.Principal{Name: "user:admin", Kind: authz.KindUser, User: "admin", UserUID: uid, Method: authz.MethodLocal}
		return a.Snapshot().Grants(p, e.clock.Now()).Can(authz.AccessManage, authz.AllNamespaces)
	}
	if !canManage(e.authz, u.UID) || canManage(e.authz, "another-uid") {
		t.Error("the bootstrap binding is not for the UID alone")
	}
	if len(e.rec.Named(audit.BootstrapCreated)) != 1 {
		t.Error("no bootstrap.created")
	}

	// A second replica gives the binding in its own authorizer, and makes
	// nothing.
	other := authz.NewBindingAuthorizer(testNS, e.clock.Now)
	replica := e.newService(other)
	if err := replica.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	if !canManage(other, u.UID) || len(e.rec.Named(audit.BootstrapCreated)) != 1 {
		t.Error("the second replica did not take the bootstrap user as it is")
	}

	// Two sign-ins at once with the one-time password: one changes it,
	// the secret goes once.
	admin := &testUser{name: "admin", uid: u.UID, password: temp}
	r1 := e.mustPassword("admin", temp)
	e.clock.Add(time.Second)
	r2, err := replica.Password(e.ctx, PasswordInput{Username: "admin", Password: temp, Origin: origin})
	if err != nil || r1.Next != NextPasswordChange || r2.Next != NextPasswordChange {
		t.Fatalf("%+v %+v %v", r1, r2, err)
	}
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i, pair := range []struct {
		s    *Service
		step string
	}{{e.svc, r1.Step}, {replica, r2.Step}} {
		pw := e.newPassword()
		wg.Go(func() {
			res, err := pair.s.ChangePassword(e.ctx, PasswordChangeInput{Step: pair.step, NewPassword: pw, Origin: origin})
			if err == nil && res.Next == NextDone {
				ok.Add(1)
				admin.password = pw
				return
			}
			if ae := authError(t, err); ae.Code != authz.CodeInvalidSession {
				t.Errorf("sign-in %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d sign-ins changed the one-time password", ok.Load())
	}
	if _, _, err := e.store.Get(e.ctx, e.svc.bootstrapRef(), ""); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the bootstrap secret stays: %v", err)
	}
	if n := len(e.rec.Named(audit.BootstrapUsed)); n != 1 {
		t.Errorf("%d bootstrap.used events", n)
	}
	// The binding stays while the name is set.
	if err := e.svc.SyncBootstrap(e.ctx); err != nil || !canManage(e.authz, u.UID) {
		t.Errorf("after the change: %v", err)
	}
	e.login(admin)

	// Another binding that gives access.manage: a WARNING.
	cfg := mustConfig(t, authYAML("bootstrap: {username: admin}\nmfa: {required: false}", adminBinding))
	e.authz.SetConfiguration(cfg.Bindings(), cfg.ProviderRules())
	if err := e.svc.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.logs.String(), "WARNING: local.bootstrap.username is set while another binding gives access.manage") {
		t.Error("no WARNING")
	}

	// The name removed: the binding goes.
	cfg = mustConfig(t, authYAML("mfa: {required: false}", ""))
	if err := e.svc.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.authz.SetConfiguration(cfg.Bindings(), cfg.ProviderRules())
	if canManage(e.authz, u.UID) {
		t.Error("the bootstrap binding stays without local.bootstrap.username")
	}
}

func TestBootstrapOnlyWhenFresh(t *testing.T) {
	t.Run("a local user exists", func(t *testing.T) {
		e := newEnv(t, authYAML("bootstrap: {username: admin}", ""))
		e.addUser("alice", userSpec{})
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		var u authv1alpha1.MeshiUser
		if err := e.c.Get(e.ctx, client.ObjectKey{Namespace: testNS, Name: "admin"}, &u); err == nil {
			t.Error("a bootstrap user was made on an installation with users")
		}
	})
	t.Run("a binding gives access.manage", func(t *testing.T) {
		e := newEnv(t, authYAML("bootstrap: {username: admin}", adminBinding))
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		var u authv1alpha1.MeshiUser
		if err := e.c.Get(e.ctx, client.ObjectKey{Namespace: testNS, Name: "admin"}, &u); err == nil {
			t.Error("a bootstrap user was made while a binding gives access.manage")
		}
	})
	t.Run("a user of the name made by someone else", func(t *testing.T) {
		e := newEnv(t, authYAML("bootstrap: {username: admin}", ""))
		e.addUser("admin", userSpec{createdBy: "user:mallory"})
		if err := e.svc.SyncBootstrap(e.ctx); err != nil {
			t.Fatal(err)
		}
		p := &authz.Principal{Name: "user:admin", Kind: authz.KindUser, User: "admin", UserUID: "admin-uid", Method: authz.MethodLocal}
		if e.authz.Snapshot().Grants(p, e.clock.Now()).Can(authz.AccessManage, authz.AllNamespaces) {
			t.Error("a user made by someone else got the bootstrap binding")
		}
		if _, err := e.store.Head(e.ctx, e.svc.bootstrapRef()); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("a bootstrap secret was written: %v", err)
		}
	})
}

func TestBootstrapExpires(t *testing.T) {
	e := newEnv(t, authYAML("bootstrap: {username: admin}\nmfa: {required: false}", ""))
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	_, data, err := e.store.Get(e.ctx, e.svc.bootstrapRef(), "")
	if err != nil {
		t.Fatal(err)
	}
	e.secret(string(data[KeyPassword]))
	e.clock.Add(BootstrapLifetime + time.Minute)
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Head(e.ctx, e.svc.bootstrapRef()); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the expired bootstrap secret stays: %v", err)
	}
	if len(e.rec.Named(audit.BootstrapExpired)) != 1 {
		t.Error("no bootstrap.expired")
	}
	_, err = e.password("admin", string(data[KeyPassword]))
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
}

func TestInactivity(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}", adminBinding+"users: {inactiveAfter: 168h}\n"))
	e.addUser("admin", userSpec{})
	// Olaf was active when meshi last wrote his state.
	olaf := e.addUser("olaf", userSpec{created: e.clock.Now().Add(-8 * 24 * time.Hour), state: authv1alpha1.UserActive})
	e.addUser("fresh", userSpec{})
	if err := e.svc.CheckInactivity(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CheckInactivity(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.user("olaf").Status.State != authv1alpha1.UserInactive || e.user("fresh").Status.State != authv1alpha1.UserActive {
		t.Errorf("states %s %s", e.user("olaf").Status.State, e.user("fresh").Status.State)
	}
	if ev := e.rec.Named(audit.UserDeactivated); len(ev) != 1 || ev[0].Target.Name != "olaf" {
		t.Errorf("events %+v", ev)
	}
	_, err := e.password("olaf", olaf.password)
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeUserInactive)
	_, err = e.password("olaf", "wrong-password")
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)

	if _, err := e.svc.Reactivate(e.ctx, ReactivateInput{Caller: e.manager("admin"), Name: "olaf", Reason: "back from leave"}); err != nil {
		t.Fatal(err)
	}
	if len(e.rec.Named(audit.UserReactivated)) != 1 {
		t.Error("no user.reactivated")
	}
	e.login(olaf)
	if e.user("olaf").Status.State != authv1alpha1.UserActive {
		t.Errorf("state %s", e.user("olaf").Status.State)
	}
}

func TestUnavailable(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}", ""))
	alice := e.addUser("alice", userSpec{})
	remove := e.store.Inject(memory.Fault{Ops: []string{secrets.OpGet}, Err: secrets.ErrUnavailable})
	_, err := e.password("alice", alice.password)
	ae := wantAuthError(t, err, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	if ae.RetryAfter != authz.UnavailableRetryAfter {
		t.Errorf("Retry-After %s", ae.RetryAfter)
	}
	remove()
	if e.user("alice").Status.FailedAttempts != 0 {
		t.Error("a store that does not answer counted a failure")
	}
	if len(e.rec.Named(audit.Unavailable)) != 1 {
		t.Error("no auth.unavailable")
	}
	// No keyring: the step cannot be sealed.
	e.svc.sealer = StepCookie(session.NewSealer(noKeys{}, e.clock.Now), func() string { return "s" })
	mfa := newEnv(t, authYAML("mfa: {required: true}", ""))
	mfa.svc.sealer = e.svc.sealer
	_, err = mfa.password("nobody", "x")
	wantAuthError(t, err, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	// Local users off: 404.
	off := newEnv(t, header)
	_, err = off.password("alice", "x")
	wantAuthError(t, err, http.StatusNotFound, "not_found")
}

// noKeys is a keyring that cannot be read.
type noKeys struct{}

func (noKeys) Signing(keyring.Purpose) (string, []byte, error) {
	return "", nil, keyring.ErrUnavailable
}
func (noKeys) Key(context.Context, string, keyring.Purpose) ([]byte, error) {
	return nil, keyring.ErrUnavailable
}

func TestPasswordTooLongIsRefusedWithoutAHash(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}\npassword: {maxLength: 64}", ""))
	e.addUser("alice", userSpec{})
	before := len(e.store.Calls())
	_, err := e.password("alice", strings.Repeat("a", 65))
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
	if len(e.store.Calls()) != before {
		t.Error("an over-long password read the credentials")
	}
	if e.user("alice").Status.FailedAttempts != 1 {
		t.Error("an over-long password was not counted")
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{30 * time.Minute: "30 minutes", time.Hour: "1 hour", 90 * time.Minute: "90 minutes", time.Minute: "1 minute", 24 * time.Hour: "24 hours"} {
		if got := humanDuration(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

// TestAgainstAPIServer runs the service against a real kube-apiserver
// (KUBEBUILDER_ASSETS, e.g. bin/k8s/1.34.1) with meshi's CRDs: the
// status writes pass the CRD's validation, replicas count failures with
// check-and-set writes, and the annotation reset names the real field
// manager. It is skipped with -short or without KUBEBUILDER_ASSETS.
func TestAgainstAPIServer(t *testing.T) {
	if testing.Short() {
		t.Skip("envtest does not run with -short")
	}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set: envtest needs kube-apiserver and etcd")
	}
	scheme := newScheme(t)
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		Scheme:                scheme,
	}
	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = testEnv.Stop() }()
	direct, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := direct.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNS}}); err != nil {
		t.Fatal(err)
	}

	e := newEnvWith(t, authYAML("mfa: {required: true}\nlockout: {attempts: 10, duration: 30m}", adminBinding), direct)
	// The API server's clock is real; so is this test's.
	e.clock.t = time.Now().UTC()
	admin := e.manager("admin")
	if err := direct.Create(ctx, &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: "admin"},
		Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal},
	}); err != nil {
		t.Fatal(err)
	}
	admin.UserUID = e.user("admin").UID

	tp, err := e.svc.CreateUser(ctx, NewUserInput{Caller: admin, Name: "alice", DisplayName: "Alice", Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(tp.Password)
	alice := &testUser{name: "alice", uid: tp.User.UID, password: tp.Password}
	if res := e.login(alice); res.SignIn == nil || !res.SignIn.MFA {
		t.Fatalf("sign-in %+v", res)
	}

	// Four replicas count a failure each at once: four.
	var wg sync.WaitGroup
	for range 4 {
		s := e.newService(e.authz)
		wg.Go(func() {
			_, err := s.Password(ctx, PasswordInput{Username: "alice", Password: "wrong-password", Origin: origin})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := e.user("alice").Status.FailedAttempts; got != 4 {
		t.Errorf("four replicas counted %d failures", got)
	}

	// The annotation reset names the field manager that set it.
	u := e.user("alice")
	patch := client.MergeFrom(u.DeepCopy())
	u.Annotations = map[string]string{authv1alpha1.AnnotationCredentialReset: `{"id":"e1","mfa":true,"reason":"lost phone"}`}
	if err := direct.Patch(ctx, u, patch, client.FieldOwner("kubectl-annotate")); err != nil {
		t.Fatal(err)
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "alice"}}
	if _, err := e.svc.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if ev := e.rec.Named(audit.PasswordReset); len(ev) != 1 || ev[0].Actor.Name != "kubernetes:kubectl-annotate" {
		t.Errorf("events %+v", ev)
	}
	u = e.user("alice")
	if u.Status.ObservedResetID != "e1" || u.Annotations[authv1alpha1.AnnotationCredentialReset] != "" || u.Status.FailedAttempts != 0 {
		t.Errorf("after the reset: %+v", u.Status)
	}
	_, data, err := e.store.Get(ctx, e.svc.resetRef(alice.uid), "")
	if err != nil {
		t.Fatal(err)
	}
	e.secret(string(data[KeyPassword]))

	// Deletion: the finalizer destroys the credentials first.
	if err := direct.Delete(ctx, u); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Head(ctx, e.svc.credentialsRef(alice.uid)); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the credentials stay: %v", err)
	}
	var gone authv1alpha1.MeshiUser
	if err := direct.Get(ctx, req.NamespacedName, &gone); err == nil {
		t.Errorf("the user stays")
	}
}

func TestRehashAfterAlgorithmChange(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}", ""))
	alice := e.addUser("alice", userSpec{})
	old, err := password.NewHasher(password.Options{Algorithm: password.PBKDF2SHA256, PBKDF2: &password.PBKDF2Params{Iterations: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	hash, err := old.Hash(e.ctx, alice.password)
	if err != nil {
		t.Fatal(err)
	}
	meta, data, err := e.store.Get(e.ctx, e.svc.credentialsRef(alice.uid), "")
	if err != nil {
		t.Fatal(err)
	}
	data[password.Key] = []byte(hash)
	if _, err := e.store.Update(e.ctx, e.svc.credentialsRef(alice.uid), data, e.svc.ownerOf(e.user("alice")), meta.Version); err != nil {
		t.Fatal(err)
	}
	e.login(alice)
	if got := string(e.credentials(alice.uid)[password.Key]); !strings.HasPrefix(got, "$"+password.Argon2id+"$") {
		t.Errorf("the hash was not replaced: %.20s", got)
	}
	e.login(alice)
}

func TestFailedStepHoldsNoUser(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	e.addUser("alice", userSpec{totp: true})
	res := e.mustPassword("alice", "wrong-password")
	var st stepState
	if err := e.svc.sealer.Open(e.ctx, res.Step, &st); err != nil {
		t.Fatal(err)
	}
	if st.Failed != 1 || st.Name != "" || st.UID != "" || st.Step != NextMFA {
		t.Errorf("failed step %+v", st)
	}
}

func TestNoHashSlotCountsNothing(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: false}", ""))
	alice := e.addUser("alice", userSpec{})
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	for _, name := range []string{"alice", "nobody"} {
		e.clock.Add(time.Second)
		_, err := e.svc.Password(ctx, PasswordInput{Username: name, Password: alice.password, Origin: origin})
		ae := wantAuthError(t, err, http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
		if ae.RetryAfter <= 0 {
			t.Errorf("no Retry-After")
		}
	}
	if e.user("alice").Status.FailedAttempts != 0 || e.thr.fails.Load() != 0 || len(e.rec.Named(audit.Unavailable)) != 0 {
		t.Error("a request without a hash counted a failure")
	}
}

func TestRunnables(t *testing.T) {
	e := newEnv(t, authYAML("bootstrap: {username: admin}\nmfa: {required: false}", "users: {inactiveAfter: 168h}\n"))
	boot, inact := e.svc.Bootstrapper(0), e.svc.InactivityCheck(0)
	if boot.NeedLeaderElection() || !inact.NeedLeaderElection() {
		t.Error("the bootstrapper runs on every replica, the inactivity check on the leader")
	}
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = boot.Start(ctx)
	}()
	// The user comes first, the bootstrap secret once the password is
	// hashed: the bootstrapper stops only when both are there.
	deadline := time.Now().Add(30 * time.Second)
	var data map[string][]byte
	for {
		var u authv1alpha1.MeshiUser
		if err := e.c.Get(e.ctx, client.ObjectKey{Namespace: testNS, Name: "admin"}, &u); err == nil {
			if _, d, err := e.store.Get(e.ctx, e.svc.bootstrapRef(), ""); err == nil {
				data = d
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the bootstrapper made no user, or no bootstrap secret")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	e.secret(string(data[KeyPassword]))
	ctx, cancel = context.WithCancel(e.ctx)
	cancel()
	if err := inact.Start(ctx); err != nil {
		t.Fatal(err)
	}
}

// A user whose creation fails partway is deleted again, marked with
// the caller's name first: the auth controllers do not record meshi's own
// clean-up as a deletion made with kubectl.
func TestAbandonedUserMarked(t *testing.T) {
	var uids atomic.Int64
	var failStatus atomic.Bool
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithStatusSubresource(&authv1alpha1.MeshiUser{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetUID() == "" {
					obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uids.Add(1))))
				}
				return c.Create(ctx, obj, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				if failStatus.Load() {
					return errors.New("the API server did not answer")
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).Build()
	e := newEnvWith(t, authYAML("mfa: {required: false}", adminBinding), c)
	e.addUser("admin", userSpec{})
	failStatus.Store(true)
	if _, err := e.svc.CreateUser(e.ctx, NewUserInput{Caller: e.manager("admin"), Name: "bruno", Origin: origin}); err == nil {
		t.Fatal("the user was made although its status could not be written")
	}
	var u authv1alpha1.MeshiUser
	if err := c.Get(e.ctx, client.ObjectKey{Namespace: testNS, Name: "bruno"}, &u); err != nil {
		t.Fatalf("the user (held by its finalizer) cannot be read: %v", err)
	}
	if u.DeletionTimestamp.IsZero() || u.Annotations[controllers.AnnotationDeletedBy] != "user:admin" {
		t.Errorf("abandoned user: deletion %v, annotations %v; want deleted and marked by user:admin", u.DeletionTimestamp, u.Annotations)
	}
}
