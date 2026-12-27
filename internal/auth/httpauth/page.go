// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// PageHeader carries the page value of a local user's session, with an http
// publicURL: a browser sends a cookie of http://localhost:8080 to every other
// program of the machine that it opens under that name, on any port. So meshi
// gives a value beside the cookie, in this header of the answer that sets it,
// and the page keeps it where only pages of the same address and port read it.
// A request with the cookie of a local user's session, or of a step of a local
// sign-in, needs it in the same header; with the cookie alone one can end the
// session, and nothing else. With https the cookie goes to meshi alone, and
// there is no value.
const PageHeader = "X-Meshi-Page"

// errPageRequired is the 401 of a cookie without the value of its page.
var errPageRequired = &authz.AuthError{
	Status:  http.StatusUnauthorized,
	Code:    authz.CodePageValueRequired,
	Message: "On an http address meshi answers only the page on which you signed in. Reload this page, and sign in again.",
}

// pageNeeded says whether the cookies of local users need a page value.
func pageNeeded(c *config.Config) bool {
	return c.SessionsEnabled() && !SecurePublicURL(c.File.PublicURL)
}

// sessionPage is the page value of the session of rec, "" when it needs none.
func (s *Service) sessionPage(ctx context.Context, c *config.Config, rec *authv1alpha1.MeshiSession) (string, error) {
	if rec.Spec.Method != authv1alpha1.MethodLocal || !pageNeeded(c) {
		return "", nil
	}
	return s.sessions.PageValue(ctx, rec)
}

// checkPage refuses a request that brings a session's cookie without the page
// value the session needs. quiet neither records nor counts the refusal.
func (s *Service) checkPage(r *http.Request, c *config.Config, rec *authv1alpha1.MeshiSession, quiet bool) error {
	return s.checkPageValue(r, c, rec, r.Header.Get(PageHeader), quiet)
}

// checkPageValue is checkPage for a value that came another way than in
// PageHeader: a page cannot set a header of the handshake of a WebSocket.
func (s *Service) checkPageValue(r *http.Request, c *config.Config, rec *authv1alpha1.MeshiSession, value string, quiet bool) error {
	want, err := s.sessionPage(r.Context(), c, rec)
	if err != nil || want == "" || session.SamePageValue(value, want) {
		return err
	}
	if quiet {
		return errPageRequired
	}
	details := map[string]string{}
	if rec.Spec.User != nil {
		details["user"] = rec.Spec.User.Name
	}
	return s.pageRefused(r, rec.Name, value, details)
}

// pageRefused records a cookie without its page value, as
// auth.session.failure, and returns the answer. A wrong value counts for the
// address's throttle, once a minute: a page that another tab signed out sends
// its old one with several requests at once. got is the value that came, "" for
// none.
func (s *Service) pageRefused(r *http.Request, name, got string, details map[string]string) error {
	o := s.origin(r)
	failures.WithLabelValues(MethodSession, authz.CodePageValueRequired).Inc()
	e := audit.Event{
		Event:     audit.SessionFailure,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(nil),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Reason:    authz.CodePageValueRequired,
		Details:   details,
	}
	if name != "" {
		e.Target = &audit.Target{Kind: "MeshiSession", Namespace: s.ns, Name: name}
	}
	s.sessionFailures.Record(r.Context(), o.Address, e)
	if got == "" || s.throttle == nil {
		return errPageRequired
	}
	sum := sha256.Sum256([]byte(name + "\x00" + got))
	if s.wrongPages.Allow(hex.EncodeToString(sum[:])).Allowed {
		if err := s.throttle.Fail(r.Context(), o); err != nil {
			return err
		}
	}
	return errPageRequired
}

// setLoginStep sets the step cookie of a local sign-in, and gives the page the
// value for the next step.
func (s *Service) setLoginStep(w http.ResponseWriter, r *http.Request, c *config.Config, value string) error {
	if pageNeeded(c) {
		page, err := s.sessions.Sealer().PageValue(r.Context(), value)
		if err != nil {
			return unavailable(err)
		}
		w.Header().Set(PageHeader, page)
	}
	setStepCookie(w, c, value)
	return nil
}

// loginStep is the step cookie of r, a step of a local sign-in, once its page
// value is right. A cookie that is not meshi's goes on to the step, which
// refuses it.
func (s *Service) loginStep(r *http.Request, c *config.Config) (string, error) {
	value := cookieValue(r, c, session.StepCookie)
	if value == "" || !pageNeeded(c) {
		return value, nil
	}
	want, err := s.sessions.Sealer().PageValue(r.Context(), value)
	switch {
	case errors.Is(err, session.ErrSealedInvalid):
		return value, nil
	case err != nil:
		return "", unavailable(err)
	case session.SamePageValue(r.Header.Get(PageHeader), want):
		return value, nil
	}
	return "", s.pageRefused(r, "", r.Header.Get(PageHeader), map[string]string{"step": "sign-in"})
}
