// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"errors"
	"net/http"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// Authenticator finds the principal of a request in auth mode token, in
// the order of design section 2.4:
//
//  1. An Authorization header, of any scheme, means a bearer token: a
//     shared token's principal, or a 401 invalid_token, or a 503 while
//     nobody can tell (the token authenticator decides). A cookie on the
//     same request is ignored.
//  2. Otherwise, on the host of publicURL, the session cookie: the
//     session's principal, or the session check's 401, 429 or 503. With an
//     http publicURL a local user's session needs its page's value too
//     (PageHeader).
//  3. Otherwise authz.ErrNoCredentials: a 401 unauthorized.
//
// Auth mode none does not use it: the API server finds that principal
// itself. It is an authz.Rechecker for event streams too.
type Authenticator struct {
	s *Service
}

var (
	_ authz.Authenticator = (*Authenticator)(nil)
	_ authz.Rechecker     = (*Authenticator)(nil)
)

// Authenticate implements authz.Authenticator. The principal comes
// without grants (the API server gives them); a session's has its
// SessionID. An unsafe request with a session (POST, PUT, PATCH,
// DELETE) is activity: the session's idle limit starts again. The one for a
// ticket is none: a page sends it by itself too, to learn what to ask for.
func (a *Authenticator) Authenticate(r *http.Request) (*authz.Principal, error) {
	s := a.s
	if token.HasAuthorization(r) {
		p, err := s.tokens.Authenticate(r)
		var ae *authz.AuthError
		if errors.As(err, &ae) && ae.Code != authz.CodeUnauthorized && ae.Code != authz.CodeAuthUnavailable {
			failures.WithLabelValues(string(authz.MethodToken), ae.Code).Inc()
		}
		return p, err
	}
	c := s.config()
	sess, err := s.checkSessionCookie(r, c, false)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, authz.ErrNoCredentials
	}
	if err := s.checkPage(r, c, sess.Record, false); err != nil {
		return nil, err
	}
	if !safeMethod(r.Method) && r.URL.Path != factorPath {
		if err := s.sessions.Touch(r.Context(), sess); err != nil {
			s.log.Error(err, "the activity of a session could not be recorded", "session", sess.Name())
		}
	}
	return sess.Principal(), nil
}

// Recheck implements authz.Rechecker for an event stream before each
// write: a bearer token's principal through the token authenticator, a
// session's with the cookie and its page's value again, from the cache only.
// It counts no failure and is no activity.
func (a *Authenticator) Recheck(r *http.Request, p *authz.Principal) error {
	s := a.s
	if p == nil || p.SessionID == "" {
		return s.tokens.Recheck(r, p)
	}
	c := s.config()
	value := ""
	if !token.HasAuthorization(r) && sessionsHere(r, c) {
		value = cookieValue(r, c, session.SessionCookie)
	}
	if value == "" {
		return invalidSession("the request has no session cookie any more")
	}
	sess, err := s.sessions.Check(r.Context(), value, session.CheckOptions{Origin: s.origin(r), Cached: true})
	if err != nil {
		return err
	}
	if sess.Name() != p.SessionID {
		return invalidSession("the session cookie names another session")
	}
	return s.checkPage(r, c, sess.Record, true)
}

// checkSessionCookie checks r's session cookie, and not the value of its
// page: enough to end the session, or to let the browser start a test
// sign-in. nil, nil when sessions are off, r is for another host than
// publicURL's, or r has no session cookie. A cookie that fails as
// invalid_session is recorded as auth.session.failure (the first 10 per
// address and minute one by one) and counts for the address's throttle,
// which answers 429 past its limit. A session that ended is no failure: it
// is the 401 with its reason.
func (s *Service) checkSessionCookie(r *http.Request, c *config.Config, cached bool) (*session.Session, error) {
	if !sessionsHere(r, c) {
		return nil, nil
	}
	value := cookieValue(r, c, session.SessionCookie)
	if value == "" {
		return nil, nil
	}
	o := s.origin(r)
	sess, err := s.sessions.Check(r.Context(), value, session.CheckOptions{Origin: o, Cached: cached})
	if err == nil {
		return sess, nil
	}
	// A cookie that is not valid fails, and so does one with a recent
	// name that no record has: it cost a live read (design section 8.4).
	var ae *authz.AuthError
	if errors.As(err, &ae) && (ae.Code == authz.CodeInvalidSession || s.sessions.UnknownRecent(value, err)) {
		failures.WithLabelValues(MethodSession, ae.Code).Inc()
		s.sessionFailures.Record(r.Context(), o.Address, audit.Event{
			Event:     audit.SessionFailure,
			Outcome:   audit.Failure,
			Actor:     audit.ActorOf(nil),
			Source:    o.Source(),
			RequestID: o.RequestID,
			Reason:    ae.Code,
		})
		if s.throttle != nil {
			if terr := s.throttle.Fail(r.Context(), o); terr != nil {
				return nil, terr
			}
		}
	}
	return nil, err
}

// endRequestSession ends the session of r's session cookie, if r has a
// valid one: a new sign-in from the same browser replaces it (reason
// replaced), recorded as the old session's own act. A cookie that fails
// the check ends nothing.
func (s *Service) endRequestSession(ctx context.Context, r *http.Request, c *config.Config) {
	if token.HasAuthorization(r) || !sessionsHere(r, c) {
		return
	}
	value := cookieValue(r, c, session.SessionCookie)
	if value == "" {
		return
	}
	o := s.origin(r)
	old, err := s.sessions.Check(ctx, value, session.CheckOptions{Origin: o})
	if err != nil {
		return
	}
	if err := s.sessions.End(ctx, old.Record, authz.ReasonReplaced, audit.ActorOf(old.Principal()), o); err != nil {
		s.log.Error(err, "the session a new sign-in replaces could not be ended", "session", old.Name())
	}
}

// invalidSession is a 401 invalid_session with message.
func invalidSession(message string) *authz.AuthError {
	return &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeInvalidSession, Message: message}
}

// safeMethod says whether a method only reads.
func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}
