// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"errors"
	"net/http"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// The local sign-in steps (design section 6.5). The local service checks
// the password and the codes, keeps the step in the sealed step cookie,
// and records the audit events of each step itself (auth.login.success
// included); these handlers read and set the cookies, make the session
// at the end and count the sign-ins.

// passwordLoginRequest is POST /api/v1/auth/login/password.
type passwordLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// mfaLoginRequest is POST /api/v1/auth/login/mfa: a code from the
// authenticator app, or a recovery code.
type mfaLoginRequest struct {
	Code         string `json:"code,omitempty"`
	RecoveryCode string `json:"recoveryCode,omitempty"`
}

// passwordChangeRequest is POST /api/v1/auth/login/password-change.
type passwordChangeRequest struct {
	NewPassword string `json:"newPassword"`
}

// SignInStep is the answer of a sign-in step: what comes next.
type SignInStep struct {
	// Next is done, mfa, mfa-enrollment or password-change.
	Next string `json:"next"`
	// RecoveryCodesLeft is set after a sign-in with a recovery code.
	RecoveryCodesLeft *int `json:"recoveryCodesLeft,omitempty"`
	// RecoveryCodes are new recovery codes after a TOTP enrolment, shown
	// once.
	RecoveryCodes []string `json:"recoveryCodes,omitempty"`
}

// handlePasswordLogin answers POST /api/v1/auth/login/password, the
// first step: 200 {"next"}, 401 invalid_credentials, 429 or 503.
func (s *Service) handlePasswordLogin(w http.ResponseWriter, r *http.Request) error {
	if err := s.localOn(r); err != nil {
		return err
	}
	var in passwordLoginRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	res, err := s.local.Password(r.Context(), local.PasswordInput{Username: in.Username, Password: in.Password, Origin: s.origin(r)})
	return s.answerStep(w, r, res, err)
}

// handleMFALogin answers POST /api/v1/auth/login/mfa, the code step.
func (s *Service) handleMFALogin(w http.ResponseWriter, r *http.Request) error {
	if err := s.localOn(r); err != nil {
		return err
	}
	var in mfaLoginRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	if (in.Code == "") == (in.RecoveryCode == "") {
		return errBadRequest("send either code or recoveryCode")
	}
	res, err := s.local.MFA(r.Context(), local.MFAInput{
		Step: cookieValue(r, s.config(), session.StepCookie), Code: in.Code, RecoveryCode: in.RecoveryCode, Origin: s.origin(r),
	})
	return s.answerStep(w, r, res, err)
}

// handleEnrollmentStart answers POST /api/v1/auth/login/mfa-enrollment:
// a new TOTP secret for a user who must enrol one; the step cookie keeps
// it until the confirmation. The request has no body.
func (s *Service) handleEnrollmentStart(w http.ResponseWriter, r *http.Request) error {
	if err := s.localOn(r); err != nil {
		return err
	}
	c := s.config()
	e, err := s.local.StartEnrollment(r.Context(), local.StepInput{Step: cookieValue(r, c, session.StepCookie), Origin: s.origin(r)})
	if err != nil {
		return err
	}
	setStepCookie(w, c, e.Step)
	writeJSON(w, http.StatusOK, TOTPEnrollment{Secret: e.Secret, OTPAuthURI: e.URI})
	return nil
}

// handleEnrollmentConfirm answers POST
// /api/v1/auth/login/mfa-enrollment/confirm: the first code of the new
// authenticator, and the recovery codes, shown once.
func (s *Service) handleEnrollmentConfirm(w http.ResponseWriter, r *http.Request) error {
	if err := s.localOn(r); err != nil {
		return err
	}
	var in codeRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	res, err := s.local.ConfirmEnrollment(r.Context(), local.CodeInput{
		Step: cookieValue(r, s.config(), session.StepCookie), Code: in.Code, Origin: s.origin(r),
	})
	return s.answerStep(w, r, res, err)
}

// handlePasswordChangeLogin answers POST
// /api/v1/auth/login/password-change: a new password in place of a
// temporary or expired one; 422 password_policy with the rules it breaks.
func (s *Service) handlePasswordChangeLogin(w http.ResponseWriter, r *http.Request) error {
	if err := s.localOn(r); err != nil {
		return err
	}
	var in passwordChangeRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	res, err := s.local.ChangePassword(r.Context(), local.PasswordChangeInput{
		Step: cookieValue(r, s.config(), session.StepCookie), NewPassword: in.NewPassword, Origin: s.origin(r),
	})
	return s.answerStep(w, r, res, err)
}

// answerStep answers a local step's result. With NextDone it makes the
// session (method local) and sets its cookie, in place of the request's
// own session, and clears the step cookie; otherwise it sets the step
// cookie to the next step's.
func (s *Service) answerStep(w http.ResponseWriter, r *http.Request, res *local.Result, err error) error {
	if err != nil {
		if code := errorCode(err); code != authz.CodeAuthUnavailable && code != codeInternal {
			countSignIn(authz.MethodLocal, "", code)
		}
		return err
	}
	c := s.config()
	out := SignInStep{Next: res.Next, RecoveryCodesLeft: res.RecoveryCodesLeft, RecoveryCodes: res.RecoveryCodes}
	if res.Step == "" {
		clearCookie(w, c, session.StepCookie)
	} else {
		setStepCookie(w, c, res.Step)
	}
	if res.Next != local.NextDone {
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	in := res.SignIn
	if in == nil || in.User == nil {
		return errors.New("httpauth: a finished local sign-in has no user")
	}
	sess, err := s.startSession(w, r, c, session.NewSession{
		User: in.User, Method: authv1alpha1.MethodLocal, MFA: in.MFA, AuthTime: in.AuthTime, Origin: s.origin(r),
	})
	if err != nil {
		countSignIn(authz.MethodLocal, "", errorCode(err))
		return err
	}
	countSignIn(authz.MethodLocal, "", "")
	o := s.origin(r)
	s.log.Info("signed in", "principal", authz.UserName(in.User.Name), "method", authz.MethodLocal, "session", sess.Name(), "address", o.Address, "requestID", o.RequestID)
	writeJSON(w, http.StatusOK, out)
	return nil
}
