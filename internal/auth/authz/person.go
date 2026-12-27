// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"context"
	"net/http"
	"time"
)

// PersonSessions finds the session of a signed-in person for what lasts longer
// than the request that begins it: a terminal on a host.
type PersonSessions interface {
	// PersonSession is the session whose cookie r carries. It is a person's: a
	// request with a shared token, or with the session of one, is a
	// *PersonsOnlyError, and one without a session ErrNoCredentials. A page
	// cannot send the value of its page with the handshake of a WebSocket, so
	// that is for CheckPage. The other errors are those of
	// Authenticator.Authenticate.
	PersonSession(r *http.Request) (PersonSession, error)
}

// PersonsOnlyError is the 403 for a shared token that asks for what is for people
// alone, with the token's principal.
type PersonsOnlyError struct {
	Principal *Principal
	Err       *AuthError
}

func (e *PersonsOnlyError) Error() string { return e.Err.Error() }
func (e *PersonsOnlyError) Unwrap() error { return e.Err }

// PersonSession is the session of a signed-in person that something belongs to
// and ends with. It is safe for concurrent use. Its errors are *AuthErrors: a 401
// for a session that ended, a 503 for one that cannot be checked now.
type PersonSession interface {
	// Principal is the person, with what they hold as it was found last.
	Principal() *Principal
	// EndsAt is when the session ends, whatever the person does.
	EndsAt() time.Time
	// IdleTimeout is how long the session goes on without activity.
	IdleTimeout() time.Duration
	// CheckPage refuses the cookie without the value of its page, where the
	// session needs one, as a request is refused.
	CheckPage(ctx context.Context, value string) error
	// Check looks at the session, its user and the role bindings again: in the
	// cache, or, with live, past it.
	Check(ctx context.Context, live bool) error
	// CheckFactor is when and how the person proved their second factor, by the
	// ticket they got for it. It refuses a ticket that does not hold of this
	// session with a 403 second_factor_required or second_factor_unavailable.
	CheckFactor(ctx context.Context, ticket string) (FactorProof, error)
	// Touch notes that the session is in use.
	Touch(ctx context.Context) error
}

// FactorProof is how a person proved their second factor (code or sign_in), and
// when.
type FactorProof struct {
	Kind string
	At   time.Time
}
