// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// HasAuthorization says whether r carries an Authorization header, of any
// scheme, even an empty one. Such a request is a bearer token's or a 401:
// a cookie on it is not read, and in auth mode token it needs no
// X-Meshi-CSRF header.
func HasAuthorization(r *http.Request) bool {
	return len(r.Header.Values("Authorization")) > 0
}

// BearerToken returns the token of an "Authorization: Bearer <token>"
// header (the scheme in any case); "" for another scheme, an empty token,
// several Authorization headers, or none.
func BearerToken(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, token, ok := strings.Cut(strings.TrimSpace(values[0]), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// FailuresPerMinute is how many failed bearer tokens per source address
// and minute are logged and recorded one by one; the rest of the minute
// make one line, and one auth.token.failure event, with their count.
const FailuresPerMinute = audit.DefaultAggregateLimit

// AuthenticatorOptions configure an Authenticator.
type AuthenticatorOptions struct {
	// Store holds the tokens; required.
	Store *Store
	// Throttle counts failed tokens per source address; nil throttles
	// nothing.
	Throttle *Throttle
	// Origin says where a request came from; nil is PeerOrigin. meshi's
	// API server passes apiserver.RequestOrigin.
	Origin func(*http.Request) Origin
	// Recorder receives auth.token.failure; nil records nothing.
	Recorder audit.Recorder
	// Log receives the lines of failed tokens; never a token.
	Log logr.Logger
	// Now is the clock of the failure log's minutes; nil is time.Now.
	Now func() time.Time
}

// Authenticator authenticates requests with a shared token: an
// authz.Authenticator for the principals token:admin and token:viewer,
// and an authz.Rechecker for their event streams.
type Authenticator struct {
	store    *Store
	throttle *Throttle
	origin   func(*http.Request) Origin
	failures *audit.Aggregator
}

var (
	_ authz.Authenticator = (*Authenticator)(nil)
	_ authz.Rechecker     = (*Authenticator)(nil)
)

// NewAuthenticator makes an authenticator.
func NewAuthenticator(opts AuthenticatorOptions) *Authenticator {
	if opts.Store == nil {
		opts.Store = NewStore(Options{})
	}
	if opts.Origin == nil {
		opts.Origin = PeerOrigin
	}
	if opts.Recorder == nil {
		opts.Recorder = audit.NopRecorder{}
	}
	log := opts.Log
	if log.GetSink() == nil {
		log = logr.Discard()
	}
	rec := opts.Recorder
	a := &Authenticator{store: opts.Store, throttle: opts.Throttle, origin: opts.Origin}
	a.failures = audit.NewAggregator(audit.RecorderFunc(func(ctx context.Context, e audit.Event) {
		if n := e.Details["count"]; n != "" {
			log.Info("more bearer tokens refused", "address", aggregateAddress(e), "count", n, "window", e.Details["window"])
		} else {
			log.Info("bearer token refused", "address", e.Source.Address, "requestID", e.RequestID)
		}
		rec.Record(ctx, e)
	}), audit.AggregatorOptions{Limit: FailuresPerMinute, Window: time.Minute, Now: opts.Now})
	return a
}

// Authenticate implements authz.Authenticator. A request without an
// Authorization header gets authz.ErrNoCredentials. A valid bearer token
// gives its role's principal, without grants, and is never throttled.
// Anything else in the header (another scheme, an empty or unknown token,
// a role that is off) is a 401 invalid_token: logged and recorded as
// auth.token.failure, the first 10 per source address and minute one by
// one, then one line and one event with the count, and counted for the
// address's throttle. Past the throttle's limit, the answer is a 429
// too_many_failures instead. A token that may be a good one, as the tokens
// cannot be read now, is no failure: ErrUnavailable.
func (a *Authenticator) Authenticate(r *http.Request) (*authz.Principal, error) {
	if !HasAuthorization(r) {
		return nil, authz.ErrNoCredentials
	}
	role, ok, err := a.store.Authenticate(r.Context(), BearerToken(r))
	switch {
	case ok:
		return authz.NewTokenPrincipal(role), nil
	case err != nil:
		return nil, err
	}
	o := a.origin(r)
	a.failures.Record(r.Context(), o.Address, audit.Event{
		Event:     audit.TokenFailure,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(nil),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Reason:    authz.CodeInvalidToken,
	})
	if a.throttle != nil {
		if err := a.throttle.Fail(r.Context(), o); err != nil {
			return nil, err
		}
	}
	return nil, &authz.AuthError{
		Status:  http.StatusUnauthorized,
		Code:    authz.CodeInvalidToken,
		Message: "the token is not valid; send a shared token as Authorization: Bearer <token>",
	}
}

// Recheck implements authz.Rechecker for bearer tokens: the request's
// token must still be the token of its principal's role. It counts no
// use and no failure. A principal of a session (or not a token's) is not
// this authenticator's to check: nil.
func (a *Authenticator) Recheck(r *http.Request, p *authz.Principal) error {
	if p == nil || p.Kind != authz.KindToken || p.SessionID != "" {
		return nil
	}
	role, ok, err := a.store.Lookup(r.Context(), BearerToken(r))
	if err != nil {
		return err
	}
	if !ok || role != p.TokenRole {
		return &authz.AuthError{
			Status:  http.StatusUnauthorized,
			Code:    authz.CodeInvalidToken,
			Message: "the token was changed or its role turned off",
		}
	}
	return nil
}

// Store returns the authenticator's token store.
func (a *Authenticator) Store() *Store { return a.store }

// Start records the counts of failed tokens past the first 10 of each
// address and minute, every minute until ctx ends, and runs the store. It is a
// manager runnable on every replica.
func (a *Authenticator) Start(ctx context.Context) error {
	var store sync.WaitGroup
	defer store.Wait()
	store.Go(func() { _ = a.store.Start(ctx) }) // it returns no error
	return a.failures.Start(ctx)
}

// NeedLeaderElection is false: every replica logs its own requests, and reads
// the tokens for itself.
func (a *Authenticator) NeedLeaderElection() bool { return false }
