// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/recovery"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
)

// StepSealer seals the state of an unfinished sign-in into the value of
// the step cookie, and opens it again. StepCookie makes one from
// session.Sealer.
type StepSealer interface {
	// Seal returns the cookie's value that holds v, as JSON.
	Seal(v any) (string, error)
	// Open reads a value Seal made, at most StepLifetime old, into v. An
	// *authz.AuthError with status 503 (no keyring) is passed on; any
	// other error means the value is not a step cookie meshi sealed.
	Open(ctx context.Context, value string, v any) error
}

// Sealer seals and opens the login and step cookies, as *session.Sealer
// does.
type Sealer interface {
	Seal(purpose keyring.Purpose, name string, v any) (string, error)
	Open(ctx context.Context, purpose keyring.Purpose, name, value string, maxAge time.Duration, v any) (time.Time, error)
}

// StepCookie is the StepSealer of the step cookie: s with the subkey for
// keyring.StepSeal, the cookie's name as name returns it at each call
// (__Host-meshi-step, or meshi-step with an http publicURL) as
// additional data, and StepLifetime.
func StepCookie(s Sealer, name func() string) StepSealer { return stepCookie{s: s, name: name} }

type stepCookie struct {
	s    Sealer
	name func() string
}

func (c stepCookie) Seal(v any) (string, error) { return c.s.Seal(keyring.StepSeal, c.name(), v) }

func (c stepCookie) Open(ctx context.Context, value string, v any) error {
	_, err := c.s.Open(ctx, keyring.StepSeal, c.name(), value, StepLifetime, v)
	return err
}

// Kinds of step cookies.
const (
	// kindSignIn: a sign-in, between the password and the session.
	kindSignIn = "signin"
	// kindAccount: a TOTP enrolment of a signed-in user, between the
	// request for a seed and its confirmation.
	kindAccount = "account"
	// kindNewApp is not a cookie's: the ticket of a sign-in with a recovery
	// code (NewAppTicket).
	kindNewApp = "newapp"
)

// stepSize is the length of every step's JSON: shorter ones are padded,
// so that the cookie's length does not tell a known user from an unknown
// one, or a right password from a wrong one.
const stepSize = 384

// stepState is what the step cookie holds, sealed. Flags are 0 or 1, not
// booleans, so that they keep their length.
type stepState struct {
	Kind string `json:"k"`
	// Step is the step the cookie allows: NextMFA, NextMFAEnrollment or
	// NextPasswordChange.
	Step string `json:"s"`
	// Name, UID and Gen are the user's name, UID and credential
	// generation at the password step; a step for another UID or
	// generation is refused.
	Name string    `json:"n"`
	UID  types.UID `json:"u"`
	Gen  int64     `json:"g"`
	// Version is the version of the user's credentials this sign-in last
	// read or wrote: a code counts only with it, and an enrolment or a
	// password change writes only on it, so that of two sign-ins at once
	// only one changes the credentials.
	Version string `json:"v"`
	// Failed is 1 when the password step failed: the code step then
	// fails without checking or counting anything.
	Failed int `json:"f"`
	// MFA is 1 once a second factor was passed in this sign-in.
	MFA int `json:"m"`
	// Recovery is 1 when that was a recovery code.
	Recovery int `json:"r"`
	// Proved is when a code of the app was taken in this sign-in, in Unix
	// seconds; 0 when none was.
	Proved int64 `json:"o"`
	// Session is the session a ticket is for.
	Session string `json:"i,omitempty"`
	// Seed is the pending TOTP seed of an enrolment, in base32.
	Seed string `json:"t"`
	// Started is when the sign-in began, in Unix seconds.
	Started int64  `json:"a"`
	Pad     string `json:"p"`
}

// seal seals st into a step cookie's value, padded to stepSize.
func (s *Service) seal(st *stepState) (string, error) {
	if s.sealer == nil {
		return "", errors.New("local: no step sealer is configured")
	}
	st.Pad = ""
	b, err := json.Marshal(st)
	if err != nil {
		return "", fmt.Errorf("local: encoding the step: %w", err)
	}
	if n := len(b); n < stepSize {
		st.Pad = strings.Repeat("0", stepSize-n)
	}
	v, err := s.sealer.Seal(st)
	if err != nil {
		if ae := unavailableError(err); ae != nil {
			return "", ae
		}
		return "", fmt.Errorf("local: sealing the step: %w", err)
	}
	return v, nil
}

// unavailableError returns err when it is a 503 *authz.AuthError (no
// keyring), else nil.
func unavailableError(err error) error {
	var ae *authz.AuthError
	if errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable {
		return err
	}
	return nil
}

// openStep opens a step cookie of kind for step: errStepInvalid when it
// is missing, not meshi's, expired, or for another step; the 503 of a
// missing keyring as it is.
func (s *Service) openStep(ctx context.Context, value, kind, step string) (*stepState, error) {
	if value == "" || s.sealer == nil {
		return nil, errStepInvalid
	}
	var st stepState
	if err := s.sealer.Open(ctx, value, &st); err != nil {
		if ae := unavailableError(err); ae != nil {
			return nil, ae
		}
		return nil, errStepInvalid
	}
	now := s.now()
	started := time.Unix(st.Started, 0)
	if st.Kind != kind || st.Step != step || !now.Before(started.Add(StepLifetime)) || started.After(now.Add(time.Minute)) {
		return nil, errStepInvalid
	}
	return &st, nil
}

// stepUser reads the user of a step past the cache: errStepInvalid when
// it is gone, made again, no longer local, or its credentials changed
// since the step began.
func (s *Service) stepUser(ctx context.Context, st *stepState) (*authv1alpha1.MeshiUser, error) {
	u, err := s.liveUser(ctx, st.Name)
	switch {
	case err != nil:
		s.log.Error(err, "a user could not be read", "user", st.Name)
		return nil, errWriteFailed
	case u == nil || u.UID != st.UID || u.Status.CredentialGeneration != st.Gen ||
		u.Spec.Type != authv1alpha1.UserLocal || !u.DeletionTimestamp.IsZero():
		return nil, errStepInvalid
	}
	return u, nil
}

// stepResult seals st and answers its step.
func (s *Service) stepResult(st *stepState, res *Result) (*Result, error) {
	v, err := s.seal(st)
	if err != nil {
		return nil, err
	}
	res.Next, res.Step = st.Step, v
	return res, nil
}

// PasswordInput is the first step of a sign-in:
// POST /api/v1/auth/login/password.
type PasswordInput struct {
	Username string
	Password string
	// Origin is where the request came from: the throttle's key and the
	// audit's source.
	Origin token.Origin
}

// MFAInput is the code step: POST /api/v1/auth/login/mfa. Exactly one
// of Code and RecoveryCode is set.
type MFAInput struct {
	// Step is the step cookie's value.
	Step         string
	Code         string
	RecoveryCode string
	Origin       token.Origin
}

// StepInput is a step that needs only the step cookie:
// POST /api/v1/auth/login/mfa-enrollment.
type StepInput struct {
	Step   string
	Origin token.Origin
}

// CodeInput confirms a TOTP enrolment with a code:
// POST /api/v1/auth/login/mfa-enrollment/confirm.
type CodeInput struct {
	Step   string
	Code   string
	Origin token.Origin
}

// PasswordChangeInput is the password change of a sign-in:
// POST /api/v1/auth/login/password-change.
type PasswordChangeInput struct {
	Step        string
	NewPassword string
	Origin      token.Origin
}

// Result is the answer of a sign-in step.
type Result struct {
	// Next is the next step: NextDone, NextMFA, NextMFAEnrollment or
	// NextPasswordChange.
	Next string
	// Step is the step cookie's new value; "" with NextDone, which
	// clears the cookie.
	Step string
	// RecoveryCodes are new recovery codes after a TOTP enrolment: shown
	// once, never stored in clear.
	RecoveryCodes []string
	// RecoveryCodesLeft is set after a sign-in with a recovery code.
	RecoveryCodesLeft *int
	// SignIn is set with NextDone: what the new session records.
	SignIn *SignIn
}

// SignIn is a complete sign-in. The caller makes the session (method
// local) from it and sets the session cookie; the audit event
// auth.login.success is recorded already.
type SignIn struct {
	// User is the user as written at the end of the sign-in, with the
	// credential generation the session records.
	User *authv1alpha1.MeshiUser
	// MFA says whether a second factor was used.
	MFA bool
	// AuthTime is when the sign-in completed.
	AuthTime time.Time
	// Recovered says that the second factor was a recovery code: the person
	// may have lost their phone, and may set up a new app (NewAppTicket).
	Recovered bool
	// ProvedAt is when a code of the app was taken in this sign-in; zero when
	// none was part of it, as with a recovery code.
	ProvedAt time.Time
	// version is that of the user's credentials at the end of the sign-in.
	version string
}

// Enrollment is a new TOTP seed, to confirm with a code from the
// authenticator app.
type Enrollment struct {
	// Secret is the seed in base32, to type in; shown once.
	Secret string
	// URI is the otpauth URI the QR code shows.
	URI string
	// Step is the step cookie's new value, which holds the seed until
	// the code confirms it.
	Step string
}

// Password checks a user name and password, the first step of a
// sign-in. Every attempt takes at least MinAnswerTime, and the answer is
// the same for a wrong password, an unknown name, a provider user, a
// locked user and a user without credentials: with MFA required
// {next: mfa} and a step cookie marked failed (the code step then
// refuses), without it 401 invalid_credentials. Throttled requests get
// 429 too_many_failures at once, checking nothing; a secret store that
// does not answer, or no free hash slot, gives 503 auth_unavailable and
// counts no failure.
func (s *Service) Password(ctx context.Context, in PasswordInput) (*Result, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	name := normalizeName(in.Username)
	if err := s.checkThrottle(ctx, in.Origin); err != nil {
		return nil, err
	}
	if err := s.limitName(name); err != nil {
		return nil, err
	}
	start := s.now()
	defer s.floor(ctx, start)
	return s.password(ctx, set, name, in)
}

func (s *Service) password(ctx context.Context, set Settings, name string, in PasswordInput) (*Result, error) {
	now := s.now()
	h := s.Hasher()
	var u *authv1alpha1.MeshiUser
	if validName(name) {
		var err error
		if u, err = s.cachedUser(ctx, name); err != nil {
			s.log.Error(err, "a user could not be read", "user", name)
			return nil, errWriteFailed
		}
	}
	reason := ""
	switch {
	case u == nil || !u.DeletionTimestamp.IsZero():
		u, reason = nil, reasonUnknownUser
	case u.Spec.Type != authv1alpha1.UserLocal:
		reason = reasonExternalUser
	case locked(u, now):
		reason = reasonLocked
	case !hasPassword(u):
		reason = reasonNoCredentials
	case temporaryExpired(u, now):
		reason = reasonExpired
	}
	if tooLong(in.Password, set.Policy.MaxLength) {
		// No password this long can be set: it is a wrong one, refused
		// without a hash.
		if reason == "" {
			reason = reasonTooLong
			s.countFailure(ctx, u, set, in.Origin)
		}
		return s.passwordFailed(ctx, set, in.Origin, name, u, reason)
	}
	if reason != "" {
		if err := h.VerifyDummy(ctx, in.Password); err != nil {
			return nil, hashError(err)
		}
		return s.passwordFailed(ctx, set, in.Origin, name, u, reason)
	}
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		if err := h.VerifyDummy(ctx, in.Password); err != nil {
			return nil, hashError(err)
		}
		return s.passwordFailed(ctx, set, in.Origin, name, u, reasonNoCredentials)
	case err != nil:
		return nil, s.storeError(ctx, err, u, in.Origin)
	}
	ok, rehash, err := h.Verify(ctx, c.password(), in.Password)
	switch {
	case errors.Is(err, password.ErrMalformed):
		// Nobody can sign in with it: it counts as a wrong password, and a
		// user-admin resets it.
		s.log.Error(err, "the stored password hash of a local user is malformed; reset the user's password", "user", u.Name)
	case err != nil:
		return nil, hashError(err)
	}
	if !ok {
		s.countFailure(ctx, u, set, in.Origin)
		return s.passwordFailed(ctx, set, in.Origin, name, u, reasonWrongPassword)
	}
	// The cache may be behind what another replica wrote: a reset, a
	// lockout, a disable. Once the password is right, the sign-in goes on
	// with the user as the API server has it, whose credential generation
	// the step and the session record.
	live, err := s.liveUser(ctx, u.Name)
	switch {
	case err != nil:
		s.log.Error(err, "a user could not be read", "user", u.Name)
		return nil, errWriteFailed
	case live == nil || live.UID != u.UID || live.Spec.Type != authv1alpha1.UserLocal || !live.DeletionTimestamp.IsZero():
		return s.passwordFailed(ctx, set, in.Origin, name, nil, reasonUnknownUser)
	case locked(live, now):
		return s.passwordFailed(ctx, set, in.Origin, name, live, reasonLocked)
	case temporaryExpired(live, now):
		return s.passwordFailed(ctx, set, in.Origin, name, live, reasonExpired)
	}
	if live.Status.CredentialGeneration != u.Status.CredentialGeneration {
		// The generation moved since the cache's copy, maybe after the
		// credentials were read: the step records it only for the
		// credentials the password was checked against.
		again, err := s.readCredentials(ctx, live)
		switch {
		case errors.Is(err, errNoSecret):
			return nil, errStepInvalid
		case err != nil:
			return nil, s.storeError(ctx, err, live, in.Origin)
		case again.meta.Version != c.meta.Version:
			return nil, errStepInvalid
		}
	}
	u = live
	if rehash {
		c = s.rehash(ctx, u, c, in.Password)
	}
	st := &stepState{Kind: kindSignIn, Name: u.Name, UID: u.UID, Gen: u.Status.CredentialGeneration, Version: c.meta.Version, Started: now.Unix()}
	if c.hasTOTP() {
		st.Step = NextMFA
		return s.stepResult(st, &Result{})
	}
	return s.advance(ctx, set, in.Origin, u, c, st, &Result{})
}

// tooLong says whether a password is longer than any the policy lets a
// user choose (max characters after NFKC), without normalising a huge
// input.
func tooLong(pw string, limit int) bool {
	if limit <= 0 {
		return false
	}
	if len(pw) > 16*limit {
		return true
	}
	return utf8.RuneCountInString(password.Normalize(pw)) > limit
}

// passwordFailed answers a failed password step: it counts the failure
// for the source address, records it, and answers as every failed
// password step does.
func (s *Service) passwordFailed(ctx context.Context, set Settings, origin token.Origin, name string, u *authv1alpha1.MeshiUser, reason string) (*Result, error) {
	target := s.hashedName(name)
	if u != nil {
		target = u.Name
	}
	s.recordFailure(ctx, audit.LoginFailure, origin, target, reason)
	if err := s.fail(ctx, origin); err != nil {
		return nil, err
	}
	if !set.MFARequired {
		return nil, s.invalid(set, false)
	}
	return s.stepResult(&stepState{Kind: kindSignIn, Step: NextMFA, Failed: 1, Started: s.now().Unix()}, &Result{})
}

// rehash replaces a hash with other parameters or another algorithm by
// one of the current kind, once the password was right. A failure keeps
// the old hash for the next sign-in.
func (s *Service) rehash(ctx context.Context, u *authv1alpha1.MeshiUser, c *credentials, pw string) *credentials {
	hash, err := s.Hasher().Hash(ctx, pw)
	if err != nil {
		return c
	}
	data := maps.Clone(c.data)
	data[password.Key] = []byte(hash)
	meta, err := s.store.Update(ctx, s.credentialsRef(u.UID), data, s.ownerOf(u), c.meta.Version)
	if err != nil {
		s.log.Info("the password hash of a local user was not replaced; meshi tries again at the next sign-in", "user", u.Name, "error", err.Error())
		return c
	}
	return &credentials{meta: meta, data: data}
}

// advance goes to the next step once every factor the user has was
// right: TOTP enrolment, the password change, or the end of the sign-in.
// A disabled or inactive user is refused here, and only here.
func (s *Service) advance(ctx context.Context, set Settings, origin token.Origin, u *authv1alpha1.MeshiUser, c *credentials, st *stepState, res *Result) (*Result, error) {
	now := s.now()
	if err := s.refuseState(ctx, u, now); err != nil {
		if unavailableError(err) == nil {
			s.recordFailure(ctx, audit.LoginFailure, origin, u.Name, err.(*authz.AuthError).Code)
		}
		return nil, err
	}
	switch {
	case set.MFARequired && !c.hasTOTP():
		st.Step = NextMFAEnrollment
	case mustChange(u, set.MaxAge, now):
		st.Step = NextPasswordChange
	default:
		return s.complete(ctx, set, origin, u, c, st, res)
	}
	st.Seed, st.Gen, st.Version = "", u.Status.CredentialGeneration, c.meta.Version
	return s.stepResult(st, res)
}

// complete ends a sign-in: the failure counter goes back to 0 and the
// sign-in is recorded in the user's status and the audit log. The write
// is a check-and-set on the user as the factors' checks read it: when
// attempts that ran at the same time locked the user since, the sign-in
// fails as a locked user's does; when a reset or a disable came since,
// the sign-in starts again.
func (s *Service) complete(ctx context.Context, set Settings, origin token.Origin, u *authv1alpha1.MeshiUser, c *credentials, st *stepState, res *Result) (*Result, error) {
	now, mfa := s.now(), st.MFA == 1
	at := metav1.NewTime(now)
	done, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		switch {
		case locked(n, now):
			return errLockedNow
		case n.Status.CredentialGeneration != u.Status.CredentialGeneration || n.Spec.Disabled:
			return errUserChanged
		}
		n.Status.FailedAttempts = 0
		n.Status.LastSignIn = &authv1alpha1.SignInRecord{Time: at, Method: authv1alpha1.MethodLocal, Address: audit.Truncate(origin.Address, 64)}
		return nil
	})
	switch {
	case errors.Is(err, errLockedNow):
		event := audit.LoginFailure
		if mfa {
			event = audit.MFAFailure
		}
		s.recordFailure(ctx, event, origin, u.Name, reasonLocked)
		if err := s.fail(ctx, origin); err != nil {
			return nil, err
		}
		return nil, s.invalid(set, mfa || set.MFARequired)
	case errors.Is(err, errUserChanged):
		return nil, errStepInvalid
	case err != nil:
		s.log.Error(err, "the sign-in of a local user could not be recorded", "user", u.Name)
		return nil, errWriteFailed
	}
	s.record(ctx, audit.Event{
		Event:     audit.LoginSuccess,
		Outcome:   audit.Success,
		Actor:     userActor(u.Name),
		Source:    origin.Source(),
		RequestID: origin.RequestID,
		Target:    s.userTarget(u.Name),
		Details:   map[string]string{"method": authv1alpha1.MethodLocal, "mfa": strconv.FormatBool(mfa)},
	})
	res.Next, res.Step = NextDone, ""
	res.SignIn = &SignIn{User: done, MFA: mfa, AuthTime: now, Recovered: st.Recovery == 1, version: c.meta.Version}
	if st.Proved != 0 {
		res.SignIn.ProvedAt = time.Unix(st.Proved, 0).UTC()
	}
	return res, nil
}

// MFA checks the TOTP code or a recovery code, the code step of a
// sign-in. A step cookie marked failed is refused without a check (the
// failure was counted at the password step); a wrong code counts one
// failure. Every attempt takes at least MinAnswerTime.
func (s *Service) MFA(ctx context.Context, in MFAInput) (*Result, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	code, rc := strings.TrimSpace(in.Code), strings.TrimSpace(in.RecoveryCode)
	if (code == "") == (rc == "") {
		return nil, errInvalidRequest("send a code or a recovery code")
	}
	if err := s.checkThrottle(ctx, in.Origin); err != nil {
		return nil, err
	}
	start := s.now()
	defer s.floor(ctx, start)
	st, err := s.openStep(ctx, in.Step, kindSignIn, NextMFA)
	if err != nil {
		return nil, err
	}
	h := s.Hasher()
	if st.Failed != 0 {
		if rc != "" {
			if err := h.VerifyDummy(ctx, rc); err != nil {
				return nil, hashError(err)
			}
		}
		return nil, s.invalid(set, true)
	}
	u, err := s.stepUser(ctx, st)
	if err != nil {
		return nil, err
	}
	if locked(u, s.now()) {
		if rc != "" {
			if err := h.VerifyDummy(ctx, rc); err != nil {
				return nil, hashError(err)
			}
		}
		s.recordFailure(ctx, audit.MFAFailure, in.Origin, u.Name, reasonLocked)
		if err := s.fail(ctx, in.Origin); err != nil {
			return nil, err
		}
		return nil, s.invalid(set, true)
	}
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		return nil, errStepInvalid
	case err != nil:
		return nil, s.storeError(ctx, err, u, in.Origin)
	case c.meta.Version != st.Version:
		// The generation alone (stepUser) does not say that the password still
		// counts: it is a number that comes again once a database has lost its
		// last changes.
		return nil, errStepInvalid
	}
	f, err := s.secondFactor(ctx, u, c, code, rc, in.Origin)
	if err != nil {
		return nil, err
	}
	if !f.ok {
		return nil, s.factorFailed(ctx, set, f.user, in.Origin, f.reason, s.invalid(set, true))
	}
	if f.user.Status.CredentialGeneration != st.Gen {
		// The code's write read the user again after another replica
		// raised the generation: the sign-in starts again.
		return nil, errStepInvalid
	}
	st.MFA = 1
	res := &Result{}
	if f.recovery {
		left := f.left
		res.RecoveryCodesLeft = &left
		st.Recovery = 1
	} else {
		st.Proved = s.now().Unix()
	}
	return s.advance(ctx, set, in.Origin, f.user, f.creds, st, res)
}

// factor is the outcome of a second factor's check.
type factor struct {
	ok       bool
	reason   string
	recovery bool
	// left is the number of recovery codes left after one was used.
	left int
	// user and creds are as written by the check: the TOTP step, or the
	// recovery code used.
	user  *authv1alpha1.MeshiUser
	creds *credentials
}

// errReplay: the TOTP code's step was used already.
var errReplay = errors.New("local: the code was used already")

// secondFactor checks a TOTP code (code) or a recovery code (rc) of u.
// ok false is a wrong or used code, not counted yet. A TOTP code is taken
// only for a step later than the last one accepted, written with the
// user's resourceVersion, so that one code works once across replicas; a
// recovery code is marked used with a check-and-set write of the
// credentials.
func (s *Service) secondFactor(ctx context.Context, u *authv1alpha1.MeshiUser, c *credentials, code, rc string, origin token.Origin) (factor, error) {
	f := factor{user: u, creds: c}
	if code == "" {
		return s.checkRecovery(ctx, f, rc, origin)
	}
	f, err := s.checkTOTP(ctx, f, code)
	if err == nil && f.ok {
		s.record(ctx, audit.Event{
			Event: audit.MFASuccess, Outcome: audit.Success, Actor: userActor(f.user.Name),
			Source: origin.Source(), RequestID: origin.RequestID, Target: s.userTarget(f.user.Name),
			Details: map[string]string{"factor": factorTOTP},
		})
	}
	return f, err
}

func lastStep(u *authv1alpha1.MeshiUser) int64 {
	if u.Status.MFA == nil {
		return 0
	}
	return u.Status.MFA.LastStep
}

// checkTOTP checks a TOTP code of f.user and writes its step. It records
// nothing.
func (s *Service) checkTOTP(ctx context.Context, f factor, code string) (factor, error) {
	f.reason = reasonWrongCode
	seed, err := totp.DecodeSeed(string(f.creds.data[totp.Key]))
	if err != nil {
		s.log.Error(err, "the stored TOTP seed of a local user is malformed; reset the user's MFA", "user", f.user.Name)
		return f, nil
	}
	stepNo, ok := totp.Verify(seed, code, s.now(), lastStep(f.user))
	if !ok {
		if _, used := totp.Verify(seed, code, s.now(), 0); used {
			f.reason = reasonCodeUsed
		}
		return f, nil
	}
	now := s.now()
	u, err := s.writeStatus(ctx, f.user, func(n *authv1alpha1.MeshiUser) error {
		if locked(n, now) {
			return errLockedNow
		}
		if lastStep(n) >= stepNo {
			return errReplay
		}
		if n.Status.MFA == nil {
			n.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true}
		}
		n.Status.MFA.LastStep = stepNo
		return nil
	})
	switch {
	case errors.Is(err, errReplay):
		f.reason = reasonCodeUsed
		return f, nil
	case errors.Is(err, errLockedNow):
		// Counted as nothing: a locked user's failures are not.
		f.reason = reasonLocked
		return f, nil
	case errors.Is(err, errUserChanged):
		return f, errStepInvalid
	case err != nil:
		s.log.Error(err, "the TOTP step of a local user could not be written", "user", f.user.Name)
		return f, errWriteFailed
	}
	f.ok, f.user = true, u
	return f, nil
}

// versionStore passes reads and writes on to a store and keeps the
// version and data of its last successful Update, which
// recovery.Consume does not return.
type versionStore struct {
	secrets.Store
	meta secrets.Meta
	data map[string][]byte
}

func (v *versionStore) Update(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner, ifVersion string) (secrets.Meta, error) {
	m, err := v.Store.Update(ctx, ref, data, owner, ifVersion)
	if err == nil {
		v.meta, v.data = m, maps.Clone(data)
	}
	return m, err
}

func (s *Service) checkRecovery(ctx context.Context, f factor, rc string, origin token.Origin) (factor, error) {
	f.reason, f.recovery = reasonWrongRecovery, true
	vs := &versionStore{Store: s.store}
	left, err := recovery.Consume(ctx, vs, s.credentialsRef(f.user.UID), s.ownerOf(f.user), s.Hasher(), rc, s.now())
	switch {
	case errors.Is(err, recovery.ErrInvalidCode):
		return f, nil
	case errors.Is(err, recovery.ErrMalformed):
		s.log.Error(err, "the stored recovery codes of a local user are malformed; renew them or reset the user's MFA", "user", f.user.Name)
		return f, nil
	case errors.Is(err, password.ErrBusy), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return f, hashError(err)
	case errors.Is(err, secrets.ErrNotFound):
		return f, errStepInvalid
	case err != nil:
		return f, s.storeError(ctx, err, f.user, origin)
	}
	f.ok, f.left, f.creds = true, left, &credentials{meta: vs.meta, data: vs.data}
	u, err := s.writeStatus(ctx, f.user, func(n *authv1alpha1.MeshiUser) error {
		if n.Status.MFA == nil {
			n.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true}
		}
		n.Status.MFA.RecoveryCodesLeft = int32(left)
		return nil
	})
	if err != nil {
		// The code is used; only the count in the status lags.
		s.log.Error(err, "the count of recovery codes of a local user could not be written", "user", f.user.Name)
	} else {
		f.user = u
	}
	s.record(ctx, audit.Event{
		Event: audit.RecoveryCodeUsed, Outcome: audit.Success, Actor: userActor(f.user.Name),
		Source: origin.Source(), RequestID: origin.RequestID, Target: s.userTarget(f.user.Name),
		Details: map[string]string{"left": strconv.Itoa(left)},
	})
	return f, nil
}

// factorFailed counts a wrong code or password of a known user, records
// it, and returns the answer: answer, or the throttle's 429.
func (s *Service) factorFailed(ctx context.Context, set Settings, u *authv1alpha1.MeshiUser, origin token.Origin, reason string, answer error) error {
	s.countFailure(ctx, u, set, origin)
	s.recordFailure(ctx, audit.MFAFailure, origin, u.Name, reason)
	if err := s.fail(ctx, origin); err != nil {
		return err
	}
	return answer
}

// StartEnrollment makes a TOTP seed for a user who must enrol one
// (step mfa-enrollment). The seed stays in the step cookie until
// ConfirmEnrollment; an abandoned enrolment writes nothing.
func (s *Service) StartEnrollment(ctx context.Context, in StepInput) (*Enrollment, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	st, err := s.openStep(ctx, in.Step, kindSignIn, NextMFAEnrollment)
	if err != nil {
		return nil, err
	}
	u, err := s.stepUser(ctx, st)
	if err != nil {
		return nil, err
	}
	if err := s.refuseState(ctx, u, s.now()); err != nil {
		return nil, err
	}
	return s.newEnrollment(st, u, set)
}

func (s *Service) newEnrollment(st *stepState, u *authv1alpha1.MeshiUser, set Settings) (*Enrollment, error) {
	seed := totp.NewSeed()
	st.Seed = totp.EncodeSeed(seed)
	v, err := s.seal(st)
	if err != nil {
		return nil, err
	}
	return &Enrollment{Secret: st.Seed, URI: totp.URI(set.Issuer, u.Name, seed), Step: v}, nil
}

// errEnrollmentCode: the code does not match the pending seed.
var errEnrollmentCode = &authz.AuthError{
	Status:  http.StatusUnauthorized,
	Code:    authz.CodeInvalidCredentials,
	Message: "The code does not match. Check that the time of your phone is right, and type the code your app shows now.",
}

// ReasonClock is the reason of a 401 invalid_credentials for the first code of
// a new app that is right for another time.
const ReasonClock = "clock"

// enrollmentCode is the answer to a first code of a new app that is wrong now.
// When it is right for a time near now, one of the two clocks is probably
// wrong, and the answer says by how much and what this server's clock has. It
// says it as a condition: the person may have typed slowly, and a few codes are
// right by chance. Only here, where the page shows the seed: at a sign-in it
// would tell somebody who guesses how close they were. Who has the cookies
// alone does not see the seed, and learns here that a guess is right soon: so
// ConfirmOwnTOTP takes newAppCodes codes and no more.
func enrollmentCode(seed []byte, code string, now time.Time) *authz.AuthError {
	off, ok := totp.OffBy(seed, code, now)
	if !ok {
		return errEnrollmentCode
	}
	apart := "a minute"
	if m := (off.Abs() + 30*time.Second) / time.Minute; m > 1 {
		apart = fmt.Sprintf("%d minutes", m)
	}
	right := "was right " + apart + " ago"
	if off > 0 {
		right = "is right in " + apart
	}
	return &authz.AuthError{
		Status: errEnrollmentCode.Status, Code: errEnrollmentCode.Code, Reason: ReasonClock,
		Message: fmt.Sprintf("The code does not match now: it %s. If your app shows it at this moment, your phone and this server are about %s apart. The server has %s UTC. Set the clock that is wrong, then type the code your app shows.",
			right, apart, now.UTC().Format(time.TimeOnly)),
	}
}

// ConfirmEnrollment confirms the pending TOTP seed with a code and
// writes it, with 10 new recovery codes, shown once in the result. The
// credential generation goes up. A wrong code is not counted: the user
// passed the password already.
func (s *Service) ConfirmEnrollment(ctx context.Context, in CodeInput) (*Result, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	st, err := s.openStep(ctx, in.Step, kindSignIn, NextMFAEnrollment)
	if err != nil {
		return nil, err
	}
	if st.Seed == "" {
		return nil, errInvalidRequest("ask for a TOTP secret first")
	}
	u, err := s.stepUser(ctx, st)
	if err != nil {
		return nil, err
	}
	if err := s.refuseState(ctx, u, s.now()); err != nil {
		return nil, err
	}
	u, c, codes, err := s.enroll(ctx, u, st, in.Code, in.Origin, errStepInvalid)
	if err != nil {
		return nil, err
	}
	st.MFA, st.Proved = 1, s.now().Unix()
	return s.advance(ctx, set, in.Origin, u, c, st, &Result{RecoveryCodes: codes})
}

// enroll confirms st's pending seed with a code and writes it with new
// recovery codes, on the credentials' version of the step (stale when it
// moved). It records the confirmed step as the last one used, and raises
// the credential generation.
func (s *Service) enroll(ctx context.Context, u *authv1alpha1.MeshiUser, st *stepState, code string, origin token.Origin, stale error) (*authv1alpha1.MeshiUser, *credentials, []string, error) {
	seed, err := totp.DecodeSeed(st.Seed)
	if err != nil {
		return nil, nil, nil, stale
	}
	now := s.now()
	stepNo, ok := totp.Verify(seed, code, now, 0)
	if !ok {
		return nil, nil, nil, enrollmentCode(seed, code, now)
	}
	codes, set, err := recovery.Generate(ctx, s.Hasher())
	if err != nil {
		return nil, nil, nil, hashError(err)
	}
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		return nil, nil, nil, stale
	case err != nil:
		return nil, nil, nil, s.storeError(ctx, err, u, origin)
	case c.meta.Version != st.Version:
		return nil, nil, nil, stale
	}
	data := maps.Clone(c.data)
	data[totp.Key] = []byte(st.Seed)
	data[recovery.Key] = set.Encode()
	meta, err := s.store.Update(ctx, s.credentialsRef(u.UID), data, s.ownerOf(u), c.meta.Version)
	switch {
	case errors.Is(err, secrets.ErrConflict):
		return nil, nil, nil, stale
	case err != nil:
		return nil, nil, nil, s.storeError(ctx, err, u, origin)
	}
	enrolled := metav1.NewTime(now)
	u2, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		if n.Status.CredentialGeneration != u.Status.CredentialGeneration {
			// A reset came after the enrolment's write: it holds.
			return errUserChanged
		}
		n.Status.CredentialGeneration++
		n.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true, EnrolledAt: &enrolled, LastStep: stepNo, RecoveryCodesLeft: int32(recovery.Count)}
		return nil
	})
	if errors.Is(err, errUserChanged) {
		return nil, nil, nil, stale
	}
	if err != nil {
		s.log.Error(err, "the TOTP enrolment of a local user is written, but not its status", "user", u.Name)
		return nil, nil, nil, errWriteFailed
	}
	var details map[string]string
	if st.Recovery == 1 {
		details = map[string]string{"after": afterRecoveryCode}
	}
	s.record(ctx, audit.Event{
		Event: audit.MFAEnrolled, Outcome: audit.Success, Actor: userActor(u.Name),
		Source: origin.Source(), RequestID: origin.RequestID, Target: s.userTarget(u.Name), Details: details,
	})
	return u2, &credentials{meta: meta, data: data}, codes, nil
}

// ChangePassword sets the new password a sign-in asks for (step
// password-change): a temporary password, or one older than maxAge. The
// policy's violations are a *PolicyError (422 password_policy). The
// credential generation goes up, and the sign-in is complete.
func (s *Service) ChangePassword(ctx context.Context, in PasswordChangeInput) (*Result, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	st, err := s.openStep(ctx, in.Step, kindSignIn, NextPasswordChange)
	if err != nil {
		return nil, err
	}
	u, err := s.stepUser(ctx, st)
	if err != nil {
		return nil, err
	}
	if err := s.refuseState(ctx, u, s.now()); err != nil {
		return nil, err
	}
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		return nil, errStepInvalid
	case err != nil:
		return nil, s.storeError(ctx, err, u, in.Origin)
	case c.meta.Version != st.Version:
		return nil, errStepInvalid
	}
	u, c, err = s.setPassword(ctx, set, u, c, in.NewPassword, userActor(u.Name), in.Origin, errStepInvalid)
	if err != nil {
		return nil, err
	}
	return s.advance(ctx, set, in.Origin, u, c, st, &Result{})
}

// The self-service of a signed-in local user, from a session.

// OwnFactorsInput is a signed-in local user's request that needs the
// password, and a code when the user has TOTP: a new authenticator
// (POST /api/v1/session/mfa/totp), new recovery codes
// (POST /api/v1/session/mfa/recovery-codes).
type OwnFactorsInput struct {
	// Principal is the session's.
	Principal *authz.Principal
	Password  string
	// Code is a TOTP code or a recovery code.
	Code   string
	Origin token.Origin
}

// OwnConfirmInput confirms a signed-in user's new authenticator:
// POST /api/v1/session/mfa/totp/confirm.
type OwnConfirmInput struct {
	Principal *authz.Principal
	// Step is the step cookie's value that StartOwnTOTP set.
	Step   string
	Code   string
	Origin token.Origin
}

// OwnEnrollment is a confirmed authenticator of a signed-in user.
type OwnEnrollment struct {
	// User is the user as written: its credential generation went up, so
	// every session of the user ended, the caller's too. The caller
	// makes a new session for the person from it.
	User *authv1alpha1.MeshiUser
	// RecoveryCodes are the new codes: shown once.
	RecoveryCodes []string
}

// errAccountStep: the set-up of an authenticator expired, or the account
// changed meanwhile. A 409, not a 401: the session that asked is still
// valid, and the person starts the set-up again.
var errAccountStep = &authz.AuthError{
	Status:  http.StatusConflict,
	Code:    "conflict",
	Message: "The set-up expired or your account changed meanwhile. Start again.",
}

// ownUser reads the local user of a session's principal, past the
// cache.
func (s *Service) ownUser(ctx context.Context, p *authz.Principal) (*authv1alpha1.MeshiUser, error) {
	if p == nil || p.Kind != authz.KindUser || p.Method != authz.MethodLocal || p.User == "" {
		return nil, errNotLocalPrincipal
	}
	u, err := s.liveUser(ctx, p.User)
	switch {
	case err != nil:
		s.log.Error(err, "a user could not be read", "user", p.User)
		return nil, errWriteFailed
	case u == nil || u.UID != p.UserUID || u.Spec.Type != authv1alpha1.UserLocal || !u.DeletionTimestamp.IsZero():
		return nil, errNotLocalPrincipal
	}
	return u, nil
}

// ownInvalid is the answer to a signed-in user's wrong password or code.
func (s *Service) ownInvalid(set Settings) *authz.AuthError {
	return &authz.AuthError{
		Status: http.StatusUnauthorized,
		Code:   authz.CodeInvalidCredentials,
		Message: fmt.Sprintf("The password or the code is not right. After %d failed attempts an account is locked for %s.",
			set.LockoutAttempts, humanDuration(set.LockoutDuration)),
	}
}

// checkOwnFactors checks a signed-in user's password and, when the user
// has TOTP, the code (a TOTP code or a recovery code). Failures count as
// at sign-in. It returns the user and credentials after the check's
// writes.
func (s *Service) checkOwnFactors(ctx context.Context, set Settings, u *authv1alpha1.MeshiUser, pw, code string, origin token.Origin) (*authv1alpha1.MeshiUser, *credentials, error) {
	h := s.Hasher()
	if locked(u, s.now()) {
		if err := h.VerifyDummy(ctx, pw); err != nil {
			return nil, nil, hashError(err)
		}
		s.recordFailure(ctx, audit.LoginFailure, origin, u.Name, reasonLocked)
		if err := s.fail(ctx, origin); err != nil {
			return nil, nil, err
		}
		return nil, nil, s.ownInvalid(set)
	}
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		return nil, nil, s.ownInvalid(set)
	case err != nil:
		return nil, nil, s.storeError(ctx, err, u, origin)
	}
	ok := false
	if !tooLong(pw, set.Policy.MaxLength) {
		ok, _, err = h.Verify(ctx, c.password(), pw)
		switch {
		case errors.Is(err, password.ErrMalformed):
			s.log.Error(err, "the stored password hash of a local user is malformed; reset the user's password", "user", u.Name)
		case err != nil:
			return nil, nil, hashError(err)
		}
	}
	if !ok {
		s.countFailure(ctx, u, set, origin)
		s.recordFailure(ctx, audit.LoginFailure, origin, u.Name, reasonWrongPassword)
		if err := s.fail(ctx, origin); err != nil {
			return nil, nil, err
		}
		return nil, nil, s.ownInvalid(set)
	}
	if !c.hasTOTP() {
		return u, c, nil
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, nil, errInvalidRequest("send a code from your authenticator app, or a recovery code")
	}
	tc, rc := code, ""
	if _, isTOTP := totp.NormalizeCode(code); !isTOTP {
		tc, rc = "", code
	}
	f, err := s.secondFactor(ctx, u, c, tc, rc, origin)
	if err != nil {
		if errors.Is(err, errStepInvalid) {
			return nil, nil, errChanged
		}
		return nil, nil, err
	}
	if !f.ok {
		return nil, nil, s.factorFailed(ctx, set, f.user, origin, f.reason, s.ownInvalid(set))
	}
	return f.user, f.creds, nil
}

// StartOwnTOTP makes a new TOTP seed for a signed-in local user, after
// the password and, when the user has TOTP already, a code. The seed
// stays in the step cookie until ConfirmOwnTOTP.
func (s *Service) StartOwnTOTP(ctx context.Context, in OwnFactorsInput) (*Enrollment, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	if err := s.checkThrottle(ctx, in.Origin); err != nil {
		return nil, err
	}
	u, err := s.ownUser(ctx, in.Principal)
	if err != nil {
		return nil, err
	}
	u, c, err := s.checkOwnFactors(ctx, set, u, in.Password, in.Code, in.Origin)
	if err != nil {
		return nil, err
	}
	st := &stepState{
		Kind: kindAccount, Step: NextMFAEnrollment, Name: u.Name, UID: u.UID,
		Gen: u.Status.CredentialGeneration, Version: c.meta.Version, Started: s.now().Unix(),
	}
	return s.newEnrollment(st, u, set)
}

// newAppCodes is how many codes meshi takes in one set-up of a new app of a
// signed-in user, right or wrong. The cookies of the session and of the step
// are enough to send one, and they do not show the seed: whoever has a copy of
// them could try codes until one is right, and the app that they have never
// seen gives them recovery codes and a new session. The person starts again
// with their password, or with the ticket of a recovery code. Each replica
// counts for itself. A sign-in needs no such limit: its cookie alone gets a new
// seed there (StartEnrollment), so nobody has to guess.
const newAppCodes = 10

// errNewAppCodes: the set-up had newAppCodes codes.
var errNewAppCodes = &authz.AuthError{
	Status:  http.StatusConflict,
	Code:    "conflict",
	Reason:  ReasonTooManyCodes,
	Message: fmt.Sprintf("meshi takes no more than %d codes in one set-up of an app. Nothing was changed. Start again.", newAppCodes),
}

// newAppKey is what the codes of st's set-up are counted under: its seed, which
// is new in each, and only as a hash.
func newAppKey(st *stepState) string {
	sum := sha256.Sum256([]byte(st.Seed))
	return hex.EncodeToString(sum[:])
}

// ConfirmOwnTOTP confirms a signed-in user's new seed with a code and
// writes it with 10 new recovery codes. The credential generation goes
// up: every session of the user ends, and the caller makes a new one for
// the person.
func (s *Service) ConfirmOwnTOTP(ctx context.Context, in OwnConfirmInput) (*OwnEnrollment, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	u, err := s.ownUser(ctx, in.Principal)
	if err != nil {
		return nil, err
	}
	st, err := s.openStep(ctx, in.Step, kindAccount, NextMFAEnrollment)
	switch {
	case err != nil && unavailableError(err) != nil:
		return nil, err
	case err != nil || st.Seed == "" || st.UID != u.UID || st.Gen != u.Status.CredentialGeneration:
		return nil, errAccountStep
	}
	// Counted before the code is looked at: of many at once no more are checked.
	if !s.newApps.Allow(newAppKey(st)).Allowed {
		return nil, errNewAppCodes
	}
	u, _, codes, err := s.enroll(ctx, u, st, in.Code, in.Origin, errAccountStep)
	if err != nil {
		return nil, err
	}
	return &OwnEnrollment{User: u, RecoveryCodes: codes}, nil
}

// RenewRecoveryCodes replaces a signed-in user's recovery codes with 10
// new ones, after the password and a TOTP code or a recovery code. The
// old codes stop working; the sessions go on.
func (s *Service) RenewRecoveryCodes(ctx context.Context, in OwnFactorsInput) ([]string, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	if err := s.checkThrottle(ctx, in.Origin); err != nil {
		return nil, err
	}
	u, err := s.ownUser(ctx, in.Principal)
	if err != nil {
		return nil, err
	}
	if u.Status.MFA == nil || !u.Status.MFA.TOTP {
		return nil, errInvalidRequest("set up two-factor authentication first")
	}
	u, c, err := s.checkOwnFactors(ctx, set, u, in.Password, in.Code, in.Origin)
	if err != nil {
		return nil, err
	}
	if !c.hasTOTP() {
		return nil, errInvalidRequest("set up two-factor authentication first")
	}
	codes, rs, err := recovery.Generate(ctx, s.Hasher())
	if err != nil {
		return nil, hashError(err)
	}
	data := maps.Clone(c.data)
	data[recovery.Key] = rs.Encode()
	if _, err := s.store.Update(ctx, s.credentialsRef(u.UID), data, s.ownerOf(u), c.meta.Version); err != nil {
		if errors.Is(err, secrets.ErrConflict) {
			return nil, errChanged
		}
		return nil, s.storeError(ctx, err, u, in.Origin)
	}
	if _, err := s.writeStatus(ctx, u, func(n *authv1alpha1.MeshiUser) error {
		if n.Status.MFA == nil {
			n.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true}
		}
		n.Status.MFA.RecoveryCodesLeft = int32(recovery.Count)
		return nil
	}); err != nil {
		s.log.Error(err, "the count of recovery codes of a local user could not be written", "user", u.Name)
	}
	s.record(ctx, audit.Event{
		Event: audit.RecoveryCodesRenewed, Outcome: audit.Success, Actor: userActor(u.Name),
		Source: in.Origin.Source(), RequestID: in.Origin.RequestID, Target: s.userTarget(u.Name),
	})
	return codes, nil
}

// checkThrottle asks the throttle whether the source address may try to
// authenticate.
func (s *Service) checkThrottle(ctx context.Context, o token.Origin) error {
	if s.throttle == nil {
		return nil
	}
	return s.throttle.Check(ctx, o)
}

// fail counts a failed authentication of the source address: nil, or
// the 429 to answer instead.
func (s *Service) fail(ctx context.Context, o token.Origin) error {
	if s.throttle == nil {
		return nil
	}
	return s.throttle.Fail(ctx, o)
}

// limitName allows 1 password attempt a second per user name, known or
// not, so that the throttle says nothing about the name.
func (s *Service) limitName(name string) error {
	key := name
	if len(key) > 64 {
		sum := sha256.Sum256([]byte(key))
		key = hex.EncodeToString(sum[:])
	}
	return s.oncePerSecond(key, "too many sign-in attempts for this user name")
}

// oncePerSecond allows one attempt a second per key; what says of what there
// were too many.
func (s *Service) oncePerSecond(key, what string) error {
	res := s.perUser.Allow(key)
	if res.Allowed {
		return nil
	}
	token.CountThrottled(token.ThrottleUser)
	return &authz.AuthError{
		Status:     http.StatusTooManyRequests,
		Code:       authz.CodeTooManyFailures,
		Message:    fmt.Sprintf("%s; try again in %d seconds", what, ratelimit.RetryAfterSeconds(res.RetryAfter)),
		RetryAfter: res.RetryAfter,
	}
}

// recordFailure records a failed step of a local sign-in. target is the
// user's name, or the keyed hash of a name that is no user's.
func (s *Service) recordFailure(ctx context.Context, event string, origin token.Origin, target, reason string) {
	s.record(ctx, audit.Event{
		Event:     event,
		Outcome:   audit.Failure,
		Actor:     signInActor(),
		Source:    origin.Source(),
		RequestID: origin.RequestID,
		Target:    s.userTarget(target),
		Reason:    reason,
		Details:   map[string]string{"method": authv1alpha1.MethodLocal},
	})
}
