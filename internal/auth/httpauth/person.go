// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// errPersonsOnly is the answer to a shared token that asks for what is for
// people alone.
var errPersonsOnly = &authz.AuthError{
	Status:  http.StatusForbidden,
	Code:    authz.CodeForbidden,
	Message: "Terminals are for people who signed in with an account of their own. A shared token opens none.",
}

// personSession is the session of a signed-in person for a terminal
// (authz.PersonSession). It keeps the request that began the terminal: its
// cookie, and where it came from.
type personSession struct {
	s    *Service
	r    *http.Request
	name string

	mu   sync.Mutex
	sess *session.Session
	p    *authz.Principal
}

var (
	_ authz.PersonSessions = (*Service)(nil)
	_ authz.PersonSession  = (*personSession)(nil)
)

// PersonSession implements authz.PersonSessions.
func (s *Service) PersonSession(r *http.Request) (authz.PersonSession, error) {
	if token.HasAuthorization(r) {
		// a wrong token is refused, counted and held back as everywhere
		p, err := s.authn.Authenticate(r)
		if err != nil {
			return nil, err
		}
		return nil, &authz.PersonsOnlyError{Principal: p, Err: errPersonsOnly}
	}
	sess, err := s.checkSessionCookie(r, s.config(), false)
	switch {
	case err != nil:
		return nil, err
	case sess == nil:
		return nil, authz.ErrNoCredentials
	case sess.User == nil:
		return nil, &authz.PersonsOnlyError{Principal: sess.Principal(), Err: errPersonsOnly}
	}
	p := sess.Principal()
	p.SetGrants(s.grantsOf(p))
	return &personSession{s: s, r: r, name: sess.Name(), sess: sess, p: p}, nil
}

func (ps *personSession) current() (*session.Session, *authz.Principal) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.sess, ps.p
}

func (ps *personSession) Principal() *authz.Principal {
	_, p := ps.current()
	return p
}

func (ps *personSession) EndsAt() time.Time {
	sess, _ := ps.current()
	return sess.ExpiresAt
}

func (ps *personSession) IdleTimeout() time.Duration {
	sess, _ := ps.current()
	return sess.Record.Spec.IdleTimeout.Duration
}

func (ps *personSession) CheckPage(ctx context.Context, value string) error {
	sess, _ := ps.current()
	return ps.s.checkPageValue(ps.r.WithContext(ctx), ps.s.config(), sess.Record, value, false)
}

func (ps *personSession) Check(ctx context.Context, live bool) error {
	s := ps.s
	c := s.config()
	value := ""
	if sessionsHere(ps.r, c) {
		value = cookieValue(ps.r, c, session.SessionCookie)
	}
	if value == "" {
		return invalidSession("meshi takes no sessions at this address any more")
	}
	sess, err := s.sessions.Check(ctx, value, session.CheckOptions{Origin: s.origin(ps.r), Cached: !live, Live: live})
	if err != nil {
		return err
	}
	if sess.Name() != ps.name || sess.User == nil {
		return invalidSession("the session cookie names another session")
	}
	p := sess.Principal()
	grants := s.grantsOf(p)
	if live && s.bindings != nil {
		if grants, err = s.bindings.GrantsFrom(ctx, s.reader, p); err != nil {
			return unavailable(err)
		}
	}
	p.SetGrants(grants)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.sess, ps.p = sess, p
	return nil
}

func (ps *personSession) CheckFactor(ctx context.Context, ticket string) (authz.FactorProof, error) {
	_, p := ps.current()
	c := ps.s.config()
	t, err := ps.s.checkTicket(ps.r.WithContext(ctx), c, p, ticket)
	var ae *authz.AuthError
	if errors.As(err, &ae) {
		return authz.FactorProof{}, terminalRefusal(ae, func(way string) string {
			return fmt.Sprintf("A terminal needs %s from the last %d minutes.", proofText(c, p, way), codeMinutes(c))
		})
	}
	if err != nil {
		return authz.FactorProof{}, err
	}
	return authz.FactorProof{Kind: t.Proof, At: time.Unix(t.At, 0).UTC()}, nil
}

// terminalRefusal is a refusal of checkTicket in the words of a terminal: what is
// missing, where the ticket is, and who opens one instead, where the person's
// provider does not show their second factor.
func terminalRefusal(ae *authz.AuthError, needs func(way string) string) error {
	out := *ae
	switch {
	case ae.Code == authz.CodeSecondFactorRequired:
		out.Message = needs(ae.Reason)
	case ae.Code != authz.CodeSecondFactorUnavailable:
		return ae
	case ae.Reason == FactorProvider, ae.Reason == FactorNotShown:
		out.Message += " For a terminal, sign in as a local user with an authenticator app."
	}
	return &out
}

// Touch works on a copy: writing may take its time, and nobody waits for it who
// asks about the session meanwhile.
func (ps *personSession) Touch(ctx context.Context) error {
	sess, _ := ps.current()
	touched := *sess
	touched.Record = sess.Record.DeepCopy()
	if err := ps.s.sessions.Touch(ctx, &touched); err != nil {
		return err
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.sess == sess {
		ps.sess = &touched
	}
	return nil
}
