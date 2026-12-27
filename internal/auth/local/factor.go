// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// A signed-in person proves again that they have their app, before they let
// somebody in or give a right. A code counts here as at a sign-in: it works
// once, a wrong one counts towards the lock and the throttle, and a locked
// user's is not taken. Three things differ. Who asks is known, so that the audit
// log names them and their session; a code that was used already is told apart,
// as whoever just signed in with it types it again; and a session takes only so
// many wrong codes in all. The lock alone does not hold whoever has the session
// of a user-admin: they unlock the user between two guesses, and nobody asks
// them for anything.

// factorTOTP is the detail "factor" in the audit log of a code of the app.
const factorTOTP = "totp"

// ReasonTooManyCodes is the reason of a 403 second_factor_unavailable, and of
// auth.mfa.failure: the session had as many wrong codes as lock an account. A
// 409 of a new app has it when its set-up had newAppCodes codes.
const ReasonTooManyCodes = "too_many_codes"

// sessionLife is longer than any session: a wrong code counts for as long as
// the session it was typed in.
const sessionLife = 25 * time.Hour

// sessionCodes counts the wrong codes of each session, in memory. Each replica
// counts for itself, so a session has attempts tries at each of them.
type sessionCodes struct {
	attempts int
	wrong    *ratelimit.Window
}

func newSessionCodes(attempts int, now func() time.Time) *sessionCodes {
	return &sessionCodes{attempts: attempts, wrong: ratelimit.NewWindow(attempts, sessionLife, ratelimit.DefaultMaxKeys, now)}
}

var (
	// errCodeUsed is a 409: nothing is wrong with the session or the app, and
	// the next code works.
	errCodeUsed = &authz.AuthError{
		Status:  http.StatusConflict,
		Code:    authz.CodeCodeUsed,
		Message: "This code was used already. Wait for the next one.",
	}
	errCodeForm = errInvalidRequest("code: type the 6 digits that your authenticator app shows now; a recovery code does not count here")
	errNoApp    = &authz.AuthError{
		Status:  http.StatusConflict,
		Code:    "conflict",
		Message: "Your account has no authenticator app any more. Reload the page.",
	}
)

// ProveInput is a signed-in person's code: POST /api/v1/session/factor
// with a code.
type ProveInput struct {
	// Principal is the session's.
	Principal *authz.Principal
	// Code is a code of the app. A recovery code does not count.
	Code   string
	Origin token.Origin
	// Details say in the audit log what the code was asked for.
	Details map[string]string
}

// HasApp says whether u has an authenticator app, from the credentials: the
// status may lag behind them.
func (s *Service) HasApp(ctx context.Context, u *authv1alpha1.MeshiUser, origin token.Origin) (bool, error) {
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		return false, nil
	case err != nil:
		return false, s.storeError(ctx, err, u, origin)
	}
	return c.hasTOTP(), nil
}

// ProveApp takes a code of a signed-in local user's app, and returns the user
// as written. The errors: 401 invalid_credentials for a wrong code, and for
// any code while the user is locked; 403 second_factor_unavailable
// (ReasonTooManyCodes) for any code of a session that had too many wrong ones;
// 409 code_used; 422 for what is no code; 429 and 503. Every attempt takes at
// least MinAnswerTime.
func (s *Service) ProveApp(ctx context.Context, in ProveInput) (*authv1alpha1.MeshiUser, error) {
	set := s.Settings()
	code, ok := totp.NormalizeCode(in.Code)
	if !ok {
		return nil, errCodeForm
	}
	if err := s.checkThrottle(ctx, in.Origin); err != nil {
		return nil, err
	}
	u, err := s.ownUser(ctx, in.Principal)
	if err != nil {
		return nil, err
	}
	// As the password at a sign-in, or many codes sent at once would all be
	// checked before the first of them is counted.
	if err := s.oncePerSecond("code/"+string(u.UID), "too many codes at once"); err != nil {
		return nil, err
	}
	start := s.now()
	defer s.floor(ctx, start)
	if locked(u, s.now()) {
		return nil, s.codeRefused(ctx, in, u, reasonLocked, s.codeInvalid(set))
	}
	codes := s.codes.Load()
	if !codes.wrong.Check(in.Principal.SessionID).Allowed {
		return nil, s.codeRefused(ctx, in, u, ReasonTooManyCodes, errTooManyCodes(codes.attempts))
	}
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		return nil, errNoApp
	case err != nil:
		return nil, s.storeError(ctx, err, u, in.Origin)
	case !c.hasTOTP():
		return nil, errNoApp
	}
	f, err := s.checkTOTP(ctx, factor{user: u, creds: c}, code)
	switch {
	case errors.Is(err, errStepInvalid):
		return nil, errChanged
	case err != nil:
		return nil, err
	case !f.ok && f.reason == reasonCodeUsed:
		return nil, s.codeRefused(ctx, in, u, reasonCodeUsed, errCodeUsed)
	case !f.ok:
		if f.reason != reasonLocked {
			codes.wrong.Add(in.Principal.SessionID)
			s.countFailure(ctx, f.user, set, in.Origin)
		}
		return nil, s.codeRefused(ctx, in, u, f.reason, s.codeInvalid(set))
	case f.user.Status.CredentialGeneration != u.Status.CredentialGeneration:
		// The password or the app changed between the check and the write.
		return nil, errChanged
	}
	s.record(ctx, s.codeEvent(in, f.user, audit.MFASuccess, audit.Success))
	return f.user, nil
}

// codeInvalid is the answer to a code that was not taken: the same for a wrong
// one and for a locked user.
func (s *Service) codeInvalid(set Settings) *authz.AuthError {
	return &authz.AuthError{
		Status: http.StatusUnauthorized,
		Code:   authz.CodeInvalidCredentials,
		Message: fmt.Sprintf("The code was not accepted. Type the one that your app shows now. After %d failed attempts an account is locked for %s, and no code is accepted meanwhile.",
			set.LockoutAttempts, humanDuration(set.LockoutDuration)),
	}
}

// errTooManyCodes is the answer to any code of a session that had attempts wrong
// ones.
func errTooManyCodes(attempts int) *authz.AuthError {
	return &authz.AuthError{
		Status: http.StatusForbidden,
		Code:   authz.CodeSecondFactorUnavailable,
		Reason: ReasonTooManyCodes,
		Message: fmt.Sprintf("meshi got %d wrong codes in this session, and takes no code in it any more. Sign in again: the code of the sign-in counts.",
			attempts),
	}
}

// codeRefused records a code that was not taken, counts it for the throttle of
// the address, and returns the answer: answer, or the throttle's 429.
func (s *Service) codeRefused(ctx context.Context, in ProveInput, u *authv1alpha1.MeshiUser, reason string, answer error) error {
	e := s.codeEvent(in, u, audit.MFAFailure, audit.Failure)
	e.Reason = reason
	s.record(ctx, e)
	if err := s.fail(ctx, in.Origin); err != nil {
		return err
	}
	return answer
}

// codeEvent is the audit event of a signed-in person's code: it names the
// person, their session and what the code was asked for.
func (s *Service) codeEvent(in ProveInput, u *authv1alpha1.MeshiUser, event, outcome string) audit.Event {
	details := map[string]string{"factor": factorTOTP}
	for k, v := range in.Details {
		details[k] = v
	}
	return audit.Event{
		Event: event, Outcome: outcome, Actor: audit.ActorOf(in.Principal),
		Source: in.Origin.Source(), RequestID: in.Origin.RequestID, Target: s.userTarget(u.Name), Details: details,
	}
}
