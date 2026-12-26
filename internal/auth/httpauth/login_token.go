// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"errors"
	"net/http"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// tokenLoginRequest is POST /api/v1/auth/login/token.
type tokenLoginRequest struct {
	Token string `json:"token"`
}

// handleTokenLogin answers POST /api/v1/auth/login/token: a shared token
// typed into the sign-in page becomes a session of its role, with the
// limits of every session, and the UI forgets the token. 404 on another
// host than publicURL's or with tokens.uiSignIn false (bearer tokens work
// either way). A wrong token is a 401 invalid_token that counts for the
// address's throttle, as a wrong bearer token does.
func (s *Service) handleTokenLogin(w http.ResponseWriter, r *http.Request) error {
	c := s.config()
	switch {
	case !sessionsHere(r, c):
		return s.errSessionsOff()
	case !tokenSessionsHere(r, c):
		return errNotFound("a shared token becomes a session at %s only; send it as a bearer token here", publicURLOf(c))
	}
	if !c.UISignIn() {
		return errNotFound("signing in with a shared token is off (tokens.uiSignIn: false); send it as a bearer token")
	}
	var in tokenLoginRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	o := s.origin(r)
	if s.throttle != nil {
		if err := s.throttle.Check(ctx, o); err != nil {
			countSignIn(authz.MethodToken, "", authz.CodeTooManyFailures)
			return err
		}
	}
	role, ok, err := s.tokens.Store().Authenticate(ctx, in.Token)
	if err != nil {
		countSignIn(authz.MethodToken, "", errorCode(err))
		return err
	}
	if !ok {
		countSignIn(authz.MethodToken, "", authz.CodeInvalidToken)
		s.recordLogin(r, audit.Actor{}, authz.MethodToken, "", authz.CodeInvalidToken, nil)
		s.log.Info("token sign-in refused", "address", o.Address, "requestID", o.RequestID)
		if s.throttle != nil {
			if err := s.throttle.Fail(ctx, o); err != nil {
				return err
			}
		}
		return &authz.AuthError{
			Status:  http.StatusUnauthorized,
			Code:    authz.CodeInvalidToken,
			Message: "Sign-in failed. The token is not one of meshi's shared tokens.",
		}
	}
	sess, err := s.startSession(w, r, c, session.NewSession{
		TokenRole: role, Token: in.Token, Method: authv1alpha1.MethodToken, Origin: o,
	})
	if err != nil {
		countSignIn(authz.MethodToken, "", errorCode(err))
		return err
	}
	p := sess.Principal()
	p.SetGrants(s.grantsOf(p))
	countSignIn(authz.MethodToken, "", "")
	actor := audit.ActorOf(p)
	s.recordLogin(r, actor, authz.MethodToken, "", "", map[string]string{"role": string(role)})
	s.rec.Record(ctx, audit.Event{
		Event:     audit.TokenSession,
		Outcome:   audit.Success,
		Actor:     actor,
		Source:    o.Source(),
		RequestID: o.RequestID,
		Target:    &audit.Target{Kind: "MeshiSession", Namespace: s.ns, Name: sess.Name()},
		Details:   map[string]string{"role": string(role)},
	})
	s.log.Info("signed in with a shared token", "principal", p.Name, "session", sess.Name(), "address", o.Address, "requestID", o.RequestID)
	info := s.SessionInfoOf(ctx, sess.Record, true)
	writeJSON(w, http.StatusOK, SessionOf(p, &info))
	return nil
}

// recordLogin records auth.login.success (code "") or auth.login.failure
// with the code as reason.
func (s *Service) recordLogin(r *http.Request, actor audit.Actor, method authz.Method, provider, code string, details map[string]string) {
	o := s.origin(r)
	e := audit.Event{
		Event:     audit.LoginSuccess,
		Outcome:   audit.Success,
		Actor:     actor,
		Source:    o.Source(),
		RequestID: o.RequestID,
		Reason:    code,
		Details:   map[string]string{"method": string(method)},
	}
	if code != "" {
		e.Event, e.Outcome = audit.LoginFailure, audit.Failure
	}
	if e.Actor.Name == "" {
		e.Actor = audit.ActorOf(nil)
	}
	if provider != "" {
		e.Details["provider"] = provider
	}
	for k, v := range details {
		e.Details[k] = v
	}
	s.rec.Record(r.Context(), e)
}

// errorCode is the code err answers with: an *authz.AuthError's, or
// internal.
func errorCode(err error) string {
	var ae *authz.AuthError
	if errors.As(err, &ae) && ae.Code != "" {
		return ae.Code
	}
	return codeInternal
}
