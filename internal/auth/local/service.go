// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package local signs in meshi's local users: people whose password and
// TOTP seed meshi keeps itself, for installations without an identity
// provider and for break-glass access.
//
// A sign-in goes through steps: the password, then the TOTP code or a
// recovery code, then TOTP enrolment and a password change where they
// are due. The state between steps is sealed into the step cookie, so a
// request that is not signed in writes nothing on the server but a
// failure count. A failed sign-in never says which factor was wrong, or
// whether the user name exists: an unknown name, a provider user, a
// locked user and a user without credentials are checked against a dummy
// hash, without reading a secret; with MFA required a wrong password
// still leads to the code step; and no answer of the password and code
// steps comes sooner than MinAnswerTime after the request.
//
// The package also keeps the lockout (one counter in the user's status
// for passwords, TOTP codes and recovery codes), the resets by a
// user-admin and through the credential-reset annotation, the bootstrap
// user and the inactivity check. A local user's credentials are in the
// secret of secrets.UserItem, owned by the MeshiUser.
package local

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/text/unicode/norm"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
)

// The steps of a sign-in: the "next" of the API's answers.
const (
	// NextDone: the sign-in is complete; make the session.
	NextDone = "done"
	// NextMFA: send the TOTP code or a recovery code.
	NextMFA = "mfa"
	// NextMFAEnrollment: enrol a TOTP authenticator (MFA is required and
	// the user has none).
	NextMFAEnrollment = "mfa-enrollment"
	// NextPasswordChange: choose a new password (the password is
	// temporary, or older than password.maxAge).
	NextPasswordChange = "password-change"
)

const (
	// MinAnswerTime is the earliest the password and code steps answer
	// after the request, so that the time of an answer does not tell
	// whether the user name exists or which factor was wrong. Under load
	// a hash can take longer; the floor hides the common case.
	MinAnswerTime = 300 * time.Millisecond
	// StepLifetime is how long a step cookie works: the time from the
	// password to the session.
	StepLifetime = 10 * time.Minute
	// BootstrapLifetime is how long the bootstrap user's one-time
	// password works.
	BootstrapLifetime = 24 * time.Hour
	// CreatedByMeshi is status.createdBy of the users meshi made itself:
	// the bootstrap user, and provider users. The implicit bootstrap
	// binding names the UID of the local user of the bootstrap name that
	// meshi made, so a user of the same name made by someone else, or
	// made again, gets nothing from it.
	CreatedByMeshi = "meshi"
)

// Keys of the bootstrap secret (secrets.ItemBootstrap) and of the secret
// of a reset through the credential-reset annotation (secrets.ResetItem).
const (
	KeyUsername  = "username"
	KeyPassword  = "password"
	KeyExpiresAt = "expiresAt"
	// KeyUID is the UID of the user the password is for.
	KeyUID = "uid"
)

// Reasons of failed sign-ins in the audit log (auth.login.failure,
// auth.mfa.failure). They are never in an answer.
const (
	reasonUnknownUser   = "unknown_user"
	reasonExternalUser  = "external_user"
	reasonLocked        = "locked"
	reasonNoCredentials = "no_credentials"
	reasonExpired       = "temporary_password_expired"
	reasonWrongPassword = "wrong_password"
	reasonTooLong       = "password_too_long"
	reasonWrongCode     = "wrong_code"
	reasonCodeUsed      = "code_used"
	reasonWrongRecovery = "wrong_recovery_code"
	// reasonTicket: the ticket for a new app does not fit the session, or its
	// time is over (auth.mfa.enrollment.started).
	reasonTicket = "ticket_invalid"
)

// maxWriteAttempts bounds the writes of a status or a secret that other
// writes keep moving.
const maxWriteAttempts = 5

// unavailableLogInterval is how often, at most, an unanswered secret
// store is logged and recorded as auth.unavailable.
const unavailableLogInterval = time.Minute

// kindMeshiUser is the kind of users in audit targets.
const kindMeshiUser = "MeshiUser"

// Settings are the parts of auth.yaml that local users follow, with
// their defaults filled in.
type Settings struct {
	// Enabled turns local users on (local.enabled).
	Enabled bool
	// MFARequired asks every local user for TOTP.
	MFARequired bool
	// Policy is the policy of new passwords.
	Policy password.Policy
	// MaxAge makes a password expire; 0 never.
	MaxAge time.Duration
	// TemporaryLifetime is how long a temporary password works.
	TemporaryLifetime time.Duration
	// LockoutAttempts failures lock a user for LockoutDuration.
	LockoutAttempts int
	LockoutDuration time.Duration
	// InactiveAfter refuses users who have not signed in for that long;
	// 0 never.
	InactiveAfter time.Duration
	// HashAlgorithm of new hashes: argon2id or pbkdf2-sha256.
	HashAlgorithm string
	// Bootstrap is local.bootstrap.username.
	Bootstrap string
	// BuiltIn says that there is no auth.yaml: these are the settings that
	// meshi has built in (config.BuiltIn).
	BuiltIn bool
	// Issuer is the issuer an authenticator app shows: "meshi
	// (meshi.example.com)".
	Issuer string

	// bindings and providers are auth.yaml's, for the bootstrap's check
	// that no other binding gives access.manage.
	bindings  []authz.Binding
	providers map[string]authz.ProviderRules
}

// SettingsFrom takes the settings of a loaded auth.yaml.
func SettingsFrom(c *config.Config) Settings {
	if c == nil {
		c = config.Default()
	}
	f := c.File
	l := f.Local
	return Settings{
		Enabled:           l.Enabled,
		MFARequired:       c.MFARequired(),
		Policy:            password.PolicyFrom(l.Password),
		MaxAge:            l.Password.MaxAge.Duration,
		TemporaryLifetime: l.Password.TemporaryLifetime.Duration,
		LockoutAttempts:   int(l.Lockout.Attempts),
		LockoutDuration:   l.Lockout.Duration.Duration,
		InactiveAfter:     f.Users.InactiveAfter.Duration,
		HashAlgorithm:     l.Hash.Algorithm,
		Bootstrap:         l.Bootstrap.Username,
		BuiltIn:           c.BuiltIn,
		Issuer:            issuer(f.PublicURL),
		bindings:          c.Bindings(),
		providers:         c.ProviderRules(),
	}
}

// bootstrapName is what the messages call the setting Bootstrap.
func (s Settings) bootstrapName() string {
	if s.BuiltIn {
		return "the setting that meshi has built in"
	}
	return "local.bootstrap.username"
}

// issuer is the issuer of TOTP authenticators: "meshi", and the host of
// the public URL in brackets, so that two installations are told apart
// in the app.
func issuer(publicURL string) string {
	if u, err := url.Parse(publicURL); err == nil && u.Host != "" {
		return "meshi (" + u.Host + ")"
	}
	return "meshi"
}

// Bindings are the role bindings, as *authz.BindingAuthorizer keeps
// them.
type Bindings interface {
	// Snapshot returns the bindings now.
	Snapshot() *authz.Snapshot
	// SetBootstrap gives the bootstrap user of that UID its implicit
	// binding; an empty uid takes it away.
	SetBootstrap(username string, uid types.UID)
}

// Throttle counts failed authentications per source address, as
// *token.Throttle does: Check refuses an address past its limit, Fail
// counts a failure and refuses past the limit. Both answer a 429
// *authz.AuthError.
type Throttle interface {
	Check(ctx context.Context, o token.Origin) error
	Fail(ctx context.Context, o token.Origin) error
}

// Options configure a Service.
type Options struct {
	// Namespace is meshi's own namespace (--system-namespace), where the
	// MeshiUsers are. Required.
	Namespace string
	// Client reads MeshiUsers from the manager's cache and writes them.
	// Required.
	Client client.Client
	// APIReader reads MeshiUsers and MeshiRoleBindings past the cache:
	// the later steps of a sign-in, retries after a conflict, and the
	// bootstrap's check of a fresh installation. Nil reads through
	// Client.
	APIReader client.Reader
	// Secrets holds the users' credentials. Required.
	Secrets secrets.Store
	// Backend is the backend of the credentials; secrets.Kubernetes when
	// empty.
	Backend secrets.Backend
	// Sealer seals the step cookie. Required for sign-ins.
	Sealer StepSealer
	// Throttle is the shared throttle of failed authentications per
	// source address; nil throttles nothing.
	Throttle Throttle
	// Bindings are the role bindings: the escalation check of resets,
	// and the bootstrap user's implicit binding. Required for resets,
	// user creation and the bootstrap.
	Bindings Bindings
	// NameKey keys the hash of unknown user names in the audit log (the
	// keyring); nil records them as "hmac:unavailable".
	NameKey audit.NameKey
	// Alone says that no other process works on these users, so that nobody
	// is still at one that is half made.
	Alone bool
	// Recorder receives the audit events of local users; nil records
	// nothing.
	Recorder audit.Recorder
	// Log receives lines about local users (names, never secrets).
	Log logr.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Sleep waits for the answer floor; nil waits for real. Tests give a
	// fake that moves their clock.
	Sleep func(ctx context.Context, d time.Duration) error
	// MinAnswerTime replaces the floor of the password and code steps;
	// 0 is MinAnswerTime, negative is none.
	MinAnswerTime time.Duration
	// Hash configures the hasher; its Algorithm is replaced by
	// local.hash.algorithm. Tests set fast parameters here.
	Hash password.Options
}

// Service signs in local users and keeps their credentials. It is safe
// for concurrent use; one per replica.
type Service struct {
	ns        string
	client    client.Client
	api       client.Reader
	store     secrets.Store
	backend   secrets.Backend
	sealer    StepSealer
	throttle  Throttle
	bindings  Bindings
	names     *audit.NameHasher
	rec       audit.Recorder
	log       logr.Logger
	now       func() time.Time
	sleep     func(ctx context.Context, d time.Duration) error
	minAnswer time.Duration
	hashOpts  password.Options
	alone     bool

	settings atomic.Pointer[Settings]
	hasher   atomic.Pointer[password.Hasher]
	hasherMu sync.Mutex
	perUser  *ratelimit.Bucket
	codes    atomic.Pointer[sessionCodes]
	newApps  *ratelimit.Window // the codes of each set-up of a new app

	unavailableMu sync.Mutex
	unavailableAt time.Time

	// changed wakes the bootstrapper when the configuration changes.
	changed chan struct{}
	boot    bootstrapState
	cleanedResets
}

// New makes a service with the default settings (local users off) until
// SetConfig gives auth.yaml's.
func New(opts Options) (*Service, error) {
	switch {
	case opts.Namespace == "":
		return nil, errors.New("local: the namespace is required")
	case opts.Client == nil:
		return nil, errors.New("local: the client is required")
	case opts.Secrets == nil:
		return nil, errors.New("local: the secret store is required")
	}
	s := &Service{
		ns: opts.Namespace, client: opts.Client, api: opts.APIReader, store: opts.Secrets, backend: opts.Backend,
		sealer: opts.Sealer, throttle: opts.Throttle, bindings: opts.Bindings, rec: opts.Recorder, log: opts.Log,
		now: opts.Now, sleep: opts.Sleep, minAnswer: opts.MinAnswerTime, hashOpts: opts.Hash,
		alone:   opts.Alone,
		changed: make(chan struct{}, 1),
	}
	s.cleaned = map[types.UID]string{}
	if s.api == nil {
		s.api = s.client
	}
	if s.backend == "" {
		s.backend = secrets.Kubernetes
	}
	if s.rec == nil {
		s.rec = audit.NopRecorder{}
	}
	if s.log.GetSink() == nil {
		s.log = logr.Discard()
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.sleep == nil {
		s.sleep = sleepContext
	}
	switch {
	case s.minAnswer == 0:
		s.minAnswer = MinAnswerTime
	case s.minAnswer < 0:
		s.minAnswer = 0
	}
	if opts.NameKey != nil {
		s.names = audit.NewNameHasher(opts.NameKey)
	}
	s.perUser = ratelimit.NewBucket(time.Second, 1, ratelimit.DefaultMaxKeys, s.now)
	s.newApps = ratelimit.NewWindow(newAppCodes, StepLifetime, ratelimit.DefaultMaxKeys, s.now)
	set := SettingsFrom(nil)
	if err := s.apply(set); err != nil {
		return nil, err
	}
	return s, nil
}

// SetConfig takes the settings of auth.yaml, at start and after every
// change. A new hash algorithm applies to new hashes; existing ones are
// checked as they are and replaced at the next sign-in.
func (s *Service) SetConfig(c *config.Config) error {
	err := s.apply(SettingsFrom(c))
	select {
	case s.changed <- struct{}{}:
	default:
	}
	return err
}

func (s *Service) apply(set Settings) error {
	s.hasherMu.Lock()
	defer s.hasherMu.Unlock()
	if h := s.hasher.Load(); h == nil || h.Algorithm() != algorithmOf(set.HashAlgorithm) {
		o := s.hashOpts
		o.Algorithm = set.HashAlgorithm
		nh, err := password.NewHasher(o)
		if err != nil {
			return fmt.Errorf("local: %w", err)
		}
		s.hasher.Store(nh)
	}
	if c := s.codes.Load(); c == nil || c.attempts != set.LockoutAttempts {
		s.codes.Store(newSessionCodes(set.LockoutAttempts, s.now))
	}
	s.settings.Store(&set)
	return nil
}

func algorithmOf(a string) string {
	if a == "" {
		return password.Argon2id
	}
	return a
}

// Settings returns the settings in use.
func (s *Service) Settings() Settings { return *s.settings.Load() }

// Hasher returns the password hasher, whose slots every hash of local
// users shares.
func (s *Service) Hasher() *password.Hasher { return s.hasher.Load() }

// sleepContext waits for d or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// floor waits until MinAnswerTime has passed since start.
func (s *Service) floor(ctx context.Context, start time.Time) {
	if d := s.minAnswer - s.now().Sub(start); d > 0 {
		_ = s.sleep(ctx, d)
	}
}

// Errors of the API. They are *authz.AuthError values: what the API
// answers, never with a password, code or name in them.
var (
	errLocalOff = &authz.AuthError{Status: http.StatusNotFound, Code: "not_found", Message: "local users are off"}
	// errStepInvalid: the step cookie is missing, expired, of another
	// step, or the user's credentials changed since the password step.
	// It is invalid_session, not invalid_credentials: the cookie is what
	// failed, whatever the factors were, and the UI starts the sign-in
	// again. A step marked failed is a valid cookie and answers
	// invalid_credentials.
	errStepInvalid = &authz.AuthError{
		Status:  http.StatusUnauthorized,
		Code:    authz.CodeInvalidSession,
		Message: "The sign-in expired or the account changed meanwhile. Sign in again.",
	}
	errDisabled = &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeUserDisabled, Message: "Your account is disabled."}
	errInactive = &authz.AuthError{
		Status:  http.StatusUnauthorized,
		Code:    authz.CodeUserInactive,
		Message: "Your account is inactive: nobody signed in with it for a long time. Ask a user administrator to reactivate it.",
	}
	errBusy = &authz.AuthError{
		Status:     http.StatusServiceUnavailable,
		Code:       authz.CodeAuthUnavailable,
		Message:    "Too many sign-ins at once; try again in a moment.",
		RetryAfter: password.RetryAfter,
	}
	errStoreUnavailable = &authz.AuthError{
		Status:     http.StatusServiceUnavailable,
		Code:       authz.CodeAuthUnavailable,
		Message:    "The secret store does not answer; try again.",
		RetryAfter: authz.UnavailableRetryAfter,
	}
	errWriteFailed = &authz.AuthError{
		Status:     http.StatusServiceUnavailable,
		Code:       authz.CodeAuthUnavailable,
		Message:    "meshi cannot read or write the user's state now; try again.",
		RetryAfter: authz.UnavailableRetryAfter,
	}
	errNotLocalPrincipal = &authz.AuthError{
		Status:  http.StatusForbidden,
		Code:    authz.CodeForbidden,
		Message: "only local users have a password and an authenticator in meshi",
	}
	errChanged = &authz.AuthError{Status: http.StatusConflict, Code: "conflict", Message: "the user's credentials changed meanwhile; try again"}
)

// errInvalidRequest is a 422 for a request without what it needs.
func errInvalidRequest(msg string) *authz.AuthError {
	return &authz.AuthError{Status: http.StatusUnprocessableEntity, Code: "invalid", Message: msg}
}

// errNoUser is the 404 of a user-admin's request for a user that is not
// there.
func errNoUser(name string) *authz.AuthError {
	return &authz.AuthError{Status: http.StatusNotFound, Code: "not_found", Message: fmt.Sprintf("no user %s", name)}
}

// errUnfinished: whatever is done to this user goes with them.
func errUnfinished(name string) *authz.AuthError {
	return &authz.AuthError{Status: http.StatusConflict, Code: "conflict", Message: fmt.Sprintf("meshi has begun to make %s, its first administrator, and has not finished: it does that within a minute while it runs", name)}
}

// invalid is the answer of a failed sign-in: it never says which factor
// was wrong, or whether the user exists. code says that the answer
// follows the code step.
func (s *Service) invalid(set Settings, code bool) *authz.AuthError {
	what := "user name and password"
	if code {
		what = "user name, password and code"
	}
	return &authz.AuthError{
		Status: http.StatusUnauthorized,
		Code:   authz.CodeInvalidCredentials,
		Message: fmt.Sprintf("Sign-in failed. Check your %s. After %d failed attempts an account is locked for %s.",
			what, set.LockoutAttempts, humanDuration(set.LockoutDuration)),
	}
}

// humanDuration writes a lockout's duration for people: "30 minutes",
// "1 hour", "90 minutes".
func humanDuration(d time.Duration) string {
	unit, n := "minute", int64(d/time.Minute)
	if d >= time.Hour && d%time.Hour == 0 {
		unit, n = "hour", int64(d/time.Hour)
	}
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// hashError is the answer when a hash could not run: no slot within the
// wait, or the request ended. No failure is counted.
func hashError(err error) error {
	if errors.Is(err, password.ErrBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errBusy
	}
	return fmt.Errorf("local: %w", err)
}

// storeError logs an unanswered secret store (once a minute, with an
// auth.unavailable event) and returns the 503 to answer. No failure is
// counted.
func (s *Service) storeError(ctx context.Context, err error, u *authv1alpha1.MeshiUser, origin token.Origin) error {
	if errors.Is(err, context.Canceled) {
		// The request ended; the store may be fine.
		return errStoreUnavailable
	}
	now := s.now()
	s.unavailableMu.Lock()
	report := s.unavailableAt.IsZero() || now.Sub(s.unavailableAt) >= unavailableLogInterval
	if report {
		s.unavailableAt = now
	}
	s.unavailableMu.Unlock()
	if report {
		s.log.Error(err, "the secret store does not answer; local sign-ins get 503 until it does", "user", u.Name)
		s.record(ctx, audit.Event{
			Event:     audit.Unavailable,
			Outcome:   audit.Failure,
			Actor:     audit.SystemActor("local"),
			Source:    origin.Source(),
			RequestID: origin.RequestID,
			Target:    s.userTarget(u.Name),
			Reason:    "credentials_unreadable",
		})
	}
	return errStoreUnavailable
}

// record records an audit event with the time of the service's clock.
func (s *Service) record(ctx context.Context, e audit.Event) {
	if e.Time.IsZero() {
		e.Time = s.now().UTC()
	}
	s.rec.Record(ctx, e)
}

func (s *Service) userTarget(name string) *audit.Target {
	return &audit.Target{Kind: kindMeshiUser, Namespace: s.ns, Name: name}
}

// userActor is the actor of a local user acting on their own account.
func userActor(name string) audit.Actor {
	return audit.Actor{Name: authz.UserName(name), Kind: string(authz.KindUser), Method: authv1alpha1.MethodLocal}
}

// signInActor is the actor of a sign-in attempt: nobody yet.
func signInActor() audit.Actor {
	a := audit.ActorOf(nil)
	a.Method = authv1alpha1.MethodLocal
	return a
}

// hashedName is how an unknown user name is recorded: a keyed hash.
func (s *Service) hashedName(name string) string {
	return s.names.Hash(name)
}

// normalizeName is a user name as typed, as meshi looks it up: spaces
// around it dropped, NFKC, lower case. Users are DNS-1123 labels.
func normalizeName(typed string) string {
	return strings.ToLower(norm.NFKC.String(strings.TrimSpace(typed)))
}

// validName says whether name can be a local user's: a DNS-1123 label of
// at most 63 characters.
func validName(name string) bool {
	return len(validation.IsDNS1123Label(name)) == 0
}

// cachedUser reads a user from the cache; nil when there is none.
func (s *Service) cachedUser(ctx context.Context, name string) (*authv1alpha1.MeshiUser, error) {
	var u authv1alpha1.MeshiUser
	if err := s.client.Get(ctx, client.ObjectKey{Namespace: s.ns, Name: name}, &u); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &u, nil
}

// liveUser reads a user past the cache; nil when there is none.
func (s *Service) liveUser(ctx context.Context, name string) (*authv1alpha1.MeshiUser, error) {
	var u authv1alpha1.MeshiUser
	if err := s.api.Get(ctx, client.ObjectKey{Namespace: s.ns, Name: name}, &u); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &u, nil
}

// errNoChange from a change function: there is nothing to write.
var errNoChange = errors.New("local: nothing to change")

// errLockedNow from a change function: other attempts locked the user
// since it was read. The attempt fails, without a count.
var errLockedNow = errors.New("local: the user was locked meanwhile")

// errUserChanged: the user was deleted, or deleted and made again,
// while meshi wrote its status or its credentials.
var errUserChanged = errors.New("local: the user was deleted or made again meanwhile")

// writeStatus applies change to a copy of u and writes the status with
// u's resourceVersion. When another write came first, it reads the user
// again past the cache and applies change again, a few times. change
// returns errNoChange when there is nothing to write (writeStatus then
// returns the user as read, and errNoChange), or another error to stop.
// The state is computed again with every write.
func (s *Service) writeStatus(ctx context.Context, u *authv1alpha1.MeshiUser, change func(*authv1alpha1.MeshiUser) error) (*authv1alpha1.MeshiUser, error) {
	cur := u
	for attempt := 1; ; attempt++ {
		next := cur.DeepCopy()
		if err := change(next); err != nil {
			return cur, err
		}
		next.Status.State = s.stateOf(ctx, next, s.now())
		err := s.client.Status().Update(ctx, next)
		if err == nil {
			return next, nil
		}
		if !apierrors.IsConflict(err) || attempt == maxWriteAttempts {
			return cur, fmt.Errorf("local: writing the status of user %s: %w", u.Name, err)
		}
		fresh, rerr := s.liveUser(ctx, u.Name)
		switch {
		case rerr != nil:
			return cur, fmt.Errorf("local: reading user %s: %w", u.Name, rerr)
		case fresh == nil || fresh.UID != u.UID:
			return cur, errUserChanged
		}
		cur = fresh
	}
}

// stateOf is the state a user's status shows, from its fields: disabled,
// inactive, locked, without credentials, with a temporary password, or
// active. When nobody can tell whether the user is inactive, it stays what
// it was.
func (s *Service) stateOf(ctx context.Context, u *authv1alpha1.MeshiUser, now time.Time) authv1alpha1.UserState {
	if u.Spec.Disabled {
		return authv1alpha1.UserDisabled
	}
	inactive, err := s.inactive(ctx, u, now)
	if err != nil {
		s.log.Error(err, "meshi cannot tell now whether a user is inactive", "user", u.Name)
		inactive = u.Status.State == authv1alpha1.UserInactive
	}
	switch {
	case inactive:
		return authv1alpha1.UserInactive
	case u.Spec.Type != authv1alpha1.UserLocal:
		return authv1alpha1.UserActive
	case locked(u, now):
		return authv1alpha1.UserLocked
	case !hasPassword(u):
		return authv1alpha1.UserNoCredentials
	case u.Status.Password.MustChange:
		return authv1alpha1.UserPendingPasswordChange
	}
	return authv1alpha1.UserActive
}

// hasPassword says whether meshi set a password for u: its status
// records when.
func hasPassword(u *authv1alpha1.MeshiUser) bool {
	return u.Status.Password != nil && u.Status.Password.ChangedAt != nil
}

// temporary says whether u's password is temporary (made by a reset, a
// creation or the bootstrap).
func temporary(u *authv1alpha1.MeshiUser) bool {
	return u.Status.Password != nil && u.Status.Password.MustChange
}

// temporaryExpired says whether u's temporary password stopped working.
func temporaryExpired(u *authv1alpha1.MeshiUser, now time.Time) bool {
	p := u.Status.Password
	return p != nil && p.MustChange && p.ExpiresAt != nil && !now.Before(p.ExpiresAt.Time)
}

// mustChange says whether u must choose a new password before the
// session: a temporary password, or one older than maxAge.
func mustChange(u *authv1alpha1.MeshiUser, maxAge time.Duration, now time.Time) bool {
	p := u.Status.Password
	switch {
	case p == nil:
		return false
	case p.MustChange:
		return true
	case maxAge > 0 && p.ChangedAt != nil:
		return !now.Before(p.ChangedAt.Add(maxAge))
	}
	return false
}

// refuseState refuses a disabled or inactive user, once every factor the
// user has was right.
func (s *Service) refuseState(ctx context.Context, u *authv1alpha1.MeshiUser, now time.Time) error {
	if u.Spec.Disabled {
		return errDisabled
	}
	inactive, err := s.inactive(ctx, u, now)
	switch {
	case err != nil:
		s.log.Error(err, "meshi cannot tell now whether a user is inactive", "user", u.Name)
		return errWriteFailed
	case inactive:
		return errInactive
	}
	return nil
}

// credentials are a local user's secret: password hash, history, TOTP
// seed and recovery codes, and the version they were read at.
type credentials struct {
	meta secrets.Meta
	data map[string][]byte
}

func (c *credentials) password() string { return string(c.data[password.Key]) }

func (c *credentials) history() []string { return password.ParseHistory(c.data[password.HistoryKey]) }

func (c *credentials) hasTOTP() bool { return len(c.data[totp.Key]) > 0 }

// errNoSecret: the user has no credentials secret.
var errNoSecret = errors.New("local: the user has no credentials")

// credentialsRef is the ref of a user's credentials.
func (s *Service) credentialsRef(uid types.UID) secrets.Ref {
	return secrets.SystemManagedRef(s.backend, secrets.UserItem(uid))
}

// resetRef is the ref of the temporary password of a reset through the
// annotation.
func (s *Service) resetRef(uid types.UID) secrets.Ref {
	return secrets.SystemManagedRef(s.backend, secrets.ResetItem(uid))
}

// ownerOf owns a user's items: the MeshiUser, so that they go with it.
func (s *Service) ownerOf(u *authv1alpha1.MeshiUser) secrets.Owner {
	return secrets.UserOwner(s.ns, u.Name, u.UID)
}

// readCredentials reads u's secret: errNoSecret when there is none, the
// store's error when it does not answer.
func (s *Service) readCredentials(ctx context.Context, u *authv1alpha1.MeshiUser) (*credentials, error) {
	meta, data, err := s.store.Get(ctx, s.credentialsRef(u.UID), "")
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		return nil, errNoSecret
	case err != nil:
		return nil, err
	}
	if data == nil {
		data = map[string][]byte{}
	}
	return &credentials{meta: meta, data: data}, nil
}

// changeCredentials applies change to u's credentials and writes them:
// Update on the version read, or Create when there are none. When
// another write came first, it reads them again and applies change
// again, a few times. A user that is gone gets no credentials
// (errUserChanged).
func (s *Service) changeCredentials(ctx context.Context, u *authv1alpha1.MeshiUser, change func(data map[string][]byte)) (*credentials, error) {
	ref, owner := s.credentialsRef(u.UID), s.ownerOf(u)
	for attempt := 1; ; attempt++ {
		c, err := s.readCredentials(ctx, u)
		if err != nil && !errors.Is(err, errNoSecret) {
			return nil, err
		}
		data := map[string][]byte{}
		if c != nil {
			data = maps.Clone(c.data)
		}
		change(data)
		var meta secrets.Meta
		if c == nil {
			meta, err = s.store.Create(ctx, ref, data, owner)
		} else {
			meta, err = s.store.Update(ctx, ref, data, owner, c.meta.Version)
		}
		if err == nil {
			return &credentials{meta: meta, data: data}, nil
		}
		if c == nil && errors.Is(err, secrets.ErrNotFound) {
			return nil, errUserChanged
		}
		if (!errors.Is(err, secrets.ErrConflict) && !errors.Is(err, secrets.ErrExists)) || attempt == maxWriteAttempts {
			return nil, err
		}
	}
}

// dropResetSecret removes the temporary password of a reset through the
// annotation, once it no longer works. It is gone already when there is
// none.
func (s *Service) dropResetSecret(ctx context.Context, u *authv1alpha1.MeshiUser) {
	if err := s.store.Destroy(ctx, s.resetRef(u.UID), s.ownerOf(u)); err != nil {
		s.log.Error(err, "the temporary password of a reset could not be removed; meshi tries again later", "user", u.Name)
	}
}

// requireReason checks the reason a person gave for a change of someone
// else's account: 3 to 500 characters.
func requireReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if n := len([]rune(r)); n < authv1alpha1.MinReasonLength || n > authv1alpha1.MaxReasonLength {
		return "", errInvalidRequest(fmt.Sprintf("a reason of %d to %d characters is required", authv1alpha1.MinReasonLength, authv1alpha1.MaxReasonLength))
	}
	return r, nil
}

// requireManager refuses a caller that may not change other people's
// accounts: only a signed-in person with access.manage may.
func requireManager(caller *authz.Principal) error {
	if caller == nil || caller.Kind != authz.KindUser || !caller.Can(authz.AccessManage, authz.AllNamespaces) {
		return &authz.AuthError{
			Status:  http.StatusForbidden,
			Code:    authz.CodeForbidden,
			Message: "changing access needs access.manage (role user-admin), as a signed-in person",
		}
	}
	return nil
}

// adminUser reads the local user a user-admin's request names, past the
// cache.
func (s *Service) adminUser(ctx context.Context, name string, localOnly bool) (*authv1alpha1.MeshiUser, error) {
	u, err := s.liveUser(ctx, name)
	switch {
	case err != nil:
		return nil, fmt.Errorf("local: reading user %s: %w", name, err)
	case u == nil || !u.DeletionTimestamp.IsZero():
		return nil, errNoUser(name)
	case localOnly && u.Spec.Type != authv1alpha1.UserLocal:
		return nil, errInvalidRequest(fmt.Sprintf("%s is a provider user: its credentials are the provider's", name))
	case unfinished(u):
		return nil, errUnfinished(name)
	}
	return u, nil
}
