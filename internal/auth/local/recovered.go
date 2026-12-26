// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"net/http"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// Whoever signs in with a recovery code may have lost their phone. The way to
// a new app asks for the password and a code, and the code just used is gone:
// with the last one there would be no way at all. So such a sign-in gives a
// ticket with which its session sets up a new app at once. The ticket is
// sealed like a step cookie and bound to the user, their credentials as they
// are at the end of the sign-in, and the session. It goes to the page and into
// no cookie, so that a session that is taken is not enough. It works for
// StepLifetime, and until the credentials change: the new app itself ends it.

// NewAppTicket is the ticket of the complete sign-in in, which used a recovery
// code, for the session made of it.
func (s *Service) NewAppTicket(in *SignIn, session string) (string, error) {
	if !in.Recovered || in.version == "" || session == "" {
		return "", errors.New("local: only a sign-in with a recovery code gives a ticket for a new app")
	}
	return s.seal(&stepState{
		Kind: kindNewApp, Step: NextMFAEnrollment, Name: in.User.Name, UID: in.User.UID,
		Gen: in.User.Status.CredentialGeneration, Version: in.version, Session: session, Started: s.now().Unix(),
	})
}

// afterRecoveryCode is the detail "after" in the audit log of an app that is
// set up after a sign-in with a recovery code.
const afterRecoveryCode = "recovery_code"

// RecoveredInput is the request of a person who signed in with a recovery code
// for a new authenticator: POST /api/v1/session/mfa/totp/recovered.
type RecoveredInput struct {
	// Principal is the session's.
	Principal *authz.Principal
	// Ticket is from NewAppTicket.
	Ticket string
	Origin token.Origin
}

// errNewApp: the ticket does not let the session set up an app. The session
// stays, and the account menu has the way with the password and a code.
var errNewApp = &authz.AuthError{
	Status:  http.StatusConflict,
	Code:    "conflict",
	Message: "The time to set up a new app without a code is over, or your account changed meanwhile. Use \"Move to a new authenticator app\" in the account menu.",
}

// StartRecoveredTOTP is StartOwnTOTP with a ticket in place of the password
// and a code. ConfirmOwnTOTP takes the first code of the new app.
func (s *Service) StartRecoveredTOTP(ctx context.Context, in RecoveredInput) (*Enrollment, error) {
	set := s.Settings()
	if !set.Enabled {
		return nil, errLocalOff
	}
	u, err := s.ownUser(ctx, in.Principal)
	if err != nil {
		return nil, err
	}
	started := audit.Event{
		Event: audit.MFAEnrollmentStarted, Outcome: audit.Success, Actor: audit.ActorOf(in.Principal),
		Source: in.Origin.Source(), RequestID: in.Origin.RequestID, Target: s.userTarget(u.Name),
		Details: map[string]string{"after": afterRecoveryCode},
	}
	st, err := s.openNewApp(ctx, in, u)
	if err != nil {
		if errors.Is(err, errNewApp) {
			started.Outcome, started.Reason = audit.Failure, reasonTicket
			s.record(ctx, started)
		}
		return nil, err
	}
	e, err := s.newEnrollment(&stepState{
		Kind: kindAccount, Step: NextMFAEnrollment, Name: u.Name, UID: u.UID,
		Gen: st.Gen, Version: st.Version, Recovery: 1, Started: s.now().Unix(),
	}, u, set)
	if err != nil {
		return nil, err
	}
	s.record(ctx, started)
	return e, nil
}

// openNewApp opens the ticket of in for u, as read past the cache: errNewApp
// when it is not one of u's session, or the credentials changed since.
func (s *Service) openNewApp(ctx context.Context, in RecoveredInput, u *authv1alpha1.MeshiUser) (*stepState, error) {
	st, err := s.openStep(ctx, in.Ticket, kindNewApp, NextMFAEnrollment)
	switch {
	case err != nil && unavailableError(err) != nil:
		return nil, err
	case err != nil || st.UID != u.UID || st.Gen != u.Status.CredentialGeneration || st.Session != in.Principal.SessionID:
		return nil, errNewApp
	}
	c, err := s.readCredentials(ctx, u)
	switch {
	case errors.Is(err, errNoSecret):
		return nil, errNewApp
	case err != nil:
		return nil, s.storeError(ctx, err, u, in.Origin)
	case c.meta.Version != st.Version:
		return nil, errNewApp
	}
	return st, nil
}
