// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// Session is a session that passed Check: its record, its user, and its
// limits.
type Session struct {
	// Record is the MeshiSession, a copy.
	Record *authv1alpha1.MeshiSession
	// User is the MeshiUser of a User session, a copy; nil for a Token
	// session.
	User *authv1alpha1.MeshiUser
	// LastActivity is the last activity meshi trusts: the stored one
	// with a valid MAC, or this replica's last write, or the creation. The end
	// of a time without the database counts too.
	LastActivity time.Time
	// IdleExpiresAt is when the session ends without activity.
	IdleExpiresAt time.Time
	// ExpiresAt is the absolute end.
	ExpiresAt time.Time
}

// Name is the session's name.
func (s *Session) Name() string { return s.Record.Name }

func (s *Session) fill() {
	s.ExpiresAt = s.Record.Spec.ExpiresAt.Time
	s.IdleExpiresAt = s.LastActivity.Add(s.Record.Spec.IdleTimeout.Duration)
	if s.IdleExpiresAt.After(s.ExpiresAt) {
		s.IdleExpiresAt = s.ExpiresAt
	}
}

// Principal is who the session is, without grants: a new principal on
// every call, for the request pipeline to give grants.
func (s *Session) Principal() *authz.Principal {
	spec := &s.Record.Spec
	var p *authz.Principal
	if spec.Kind == authv1alpha1.SessionToken {
		p = authz.NewTokenPrincipal(authz.Role(spec.TokenRole))
	} else {
		p = authz.PrincipalOfUser(s.User)
		p.Method = authz.Method(spec.Method)
		if spec.Provider != "" {
			p.Provider = spec.Provider
		}
		p.Groups = slices.Clone(spec.Groups)
		p.MFA = spec.MFA
	}
	p.AuthTime = spec.AuthTime.Time
	p.SessionID = s.Record.Name
	return p
}

// LiveReadWindow is how old, at most, a session's name may be for a
// live read when the cache does not hold the record: it was created a
// moment ago on another replica.
const LiveReadWindow = 60 * time.Second

// CheckOptions configure Check.
type CheckOptions struct {
	// Origin is where the request came from, for session.mac_invalid.
	Origin token.Origin
	// Cached reads the cache only, without live reads: for event streams,
	// which check their session before every write.
	Cached bool
	// Live reads the record and the user past the cache, whatever it holds: for
	// what must not go on with a change that this replica has not seen, such as
	// a terminal. The session was checked before, so that a forged cookie causes
	// no live read; the live-read limit does not count these.
	Live bool
}

// Check checks a session cookie's value, as every request with the
// cookie on publicURL's host does:
//
//   - the value parses as "v1.<name>.<secret>" (else 401 invalid_session);
//   - the record is in the cache, or, for a name under 60 seconds old,
//     on the API server (else 401 session_ended, revoked; past the
//     live-read limit 503 auth_unavailable, since the record may be one
//     another replica made a moment ago);
//   - the secret's SHA-256 is the record's verifier (else 401
//     invalid_session);
//   - the record's key is in the ring (no ring, or a newer key that
//     cannot be read: 503 auth_unavailable; a retired key: 401
//     session_ended, key_retired) and the record's MAC holds (else 401
//     invalid_session and session.mac_invalid);
//   - neither the absolute nor the idle limit has passed (401
//     session_ended, absolute or idle);
//   - the user exists with the UID of the record, is enabled and active,
//     and has the credential generation of the record (401 session_ended,
//     user_deleted, user_disabled or credentials_changed), and a local
//     user's session began with a second factor when one is required
//     (mfa_required); for a name under 60 seconds old, a user the cache
//     lacks or holds as it was before the sign-in (another UID, a lower
//     generation, inactive) is read on the API server, within the
//     live-read limit; a token session's token has the fingerprint of the
//     record (401 session_ended, token_rotated).
//
// Every error is an *authz.AuthError. What cannot be checked now (no
// ring, a cache that does not answer, shared tokens that cannot be read) is
// 503 auth_unavailable, never 401.
func (s *Store) Check(ctx context.Context, value string, opts CheckOptions) (*Session, error) {
	c, err := ParseCookie(value)
	if err != nil {
		return nil, invalidSession()
	}
	now := s.now()
	fresh := isFresh(c.Time(), now)
	rec, err := s.getSession(ctx, c.Name, opts.source(fresh))
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(c.Verifier()), []byte(rec.Spec.Verifier)) != 1 {
		return nil, invalidSession()
	}
	macKey, err := s.keys.Key(ctx, rec.Spec.KeyID, keyring.SessionMAC)
	if err != nil {
		return nil, keyError(err)
	}
	if !macEqual(rec.Spec.MAC, RecordMAC(macKey, rec.Name, &rec.Spec)) {
		// A forged or copied record can be sent on every request: the
		// line is limited to one a minute, the audit event is not.
		if ok, held := s.macWarnings.Allow(now); ok {
			s.log.Info("WARNING: a session record fails its MAC; it was not written by meshi", "session", rec.Name, "skipped", held)
		}
		s.rec.Record(ctx, audit.Event{
			Event: audit.SessionMACInvalid, Outcome: audit.Failure,
			Actor:  audit.Actor{Name: authz.NameAnonymous, Kind: string(authz.KindAnonymous)},
			Source: opts.Origin.Source(), RequestID: opts.Origin.RequestID,
			Target: s.target(rec.Name),
		})
		return nil, invalidSession()
	}
	sess := &Session{Record: rec, LastActivity: s.lastActivity(ctx, rec)}
	sess.fill()
	if !now.Before(sess.ExpiresAt) {
		return nil, ended(authz.ReasonAbsolute, rec)
	}
	if !now.Before(sess.LastActivity.Add(rec.Spec.IdleTimeout.Duration)) {
		return nil, ended(authz.ReasonIdle, rec)
	}
	if rec.Spec.Kind == authv1alpha1.SessionToken {
		if err := s.checkToken(ctx, rec); err != nil {
			return nil, err
		}
		return sess, nil
	}
	user, err := s.getUser(ctx, rec, opts.source(fresh))
	if err != nil {
		return nil, err
	}
	if reason := s.userReason(rec, user); reason != "" {
		return nil, ended(reason, rec)
	}
	sess.User = user
	return sess, nil
}

// UnknownRecent says whether err, the error of Check for value, is for a
// cookie whose name is under 60 seconds old and that no record has. Such
// a cookie costs a live read and is forged, almost always: it counts as
// a failure for the address's throttle, as an invalid one does.
func (s *Store) UnknownRecent(value string, err error) bool {
	var ae *authz.AuthError
	if !errors.As(err, &ae) || ae.Code != authz.CodeSessionEnded || ae.Reason != authz.ReasonRevoked {
		return false
	}
	c, perr := ParseCookie(value)
	return perr == nil && isFresh(c.Time(), s.now())
}

// isFresh says whether a session's name was made within LiveReadWindow
// of now (either way: replicas' clocks differ a little).
func isFresh(made, now time.Time) bool {
	age := now.Sub(made)
	return age < LiveReadWindow && age > -LiveReadWindow
}

// source is where Check reads a record and its user.
type source int

const (
	// fromCache: the cache alone.
	fromCache source = iota
	// fromBoth: the cache, and the API server for what it does not have yet.
	fromBoth
	// fromAPI: the API server alone.
	fromAPI
)

// source is where the options have the record of a session read, which is
// fresh when its name was made a moment ago.
func (o CheckOptions) source(fresh bool) source {
	switch {
	case o.Live:
		return fromAPI
	case fresh && !o.Cached:
		return fromBoth
	}
	return fromCache
}

// getSession reads a record from the cache; when it is not there and
// from is both, from the API server within the live-read limit. Past the limit
// it is 503 auth_unavailable, not 401: forged cookies with recent names
// must not end the sessions other replicas just made.
func (s *Store) getSession(ctx context.Context, name string, from source) (*authv1alpha1.MeshiSession, error) {
	rec := &authv1alpha1.MeshiSession{}
	key := client.ObjectKey{Namespace: s.ns, Name: name}
	live := from == fromBoth
	first, where := s.first(from)
	err := first.Get(ctx, key, rec)
	if err == nil {
		return rec, nil
	}
	if !apierrors.IsNotFound(err) {
		s.log.Error(err, "cannot read a session from "+where, "session", name)
		return nil, unavailable()
	}
	if live && s.api != nil {
		if !s.live.allow() {
			return nil, unavailable()
		}
		rec = &authv1alpha1.MeshiSession{}
		err = s.api.Get(ctx, key, rec)
		switch {
		case err == nil:
			return rec, nil
		case !apierrors.IsNotFound(err):
			s.log.Error(err, "cannot read a session from the API server", "session", name)
			return nil, unavailable()
		}
	}
	return nil, ended(authz.ReasonRevoked, nil)
}

// first is what a check with that source reads first, and its name for the log.
func (s *Store) first(from source) (client.Reader, string) {
	if from == fromAPI && s.api != nil {
		return s.api, "the API server"
	}
	return s.client, "the cache"
}

// getUser reads a session's user from the cache; when it is not there,
// or is there as it was before the sign-in (another UID, a lower
// credential generation, inactive: the sign-in on another replica made the
// user, raised its generation or ended its inactivity a moment ago), and
// live, from the API server within the live-read limit. A user that is gone
// is session_ended, user_deleted.
func (s *Store) getUser(ctx context.Context, rec *authv1alpha1.MeshiSession, from source) (*authv1alpha1.MeshiUser, error) {
	ref := rec.Spec.User
	if ref == nil {
		return nil, invalidSession()
	}
	u := &authv1alpha1.MeshiUser{}
	key := client.ObjectKey{Namespace: s.ns, Name: ref.Name}
	live := from == fromBoth
	first, where := s.first(from)
	err := first.Get(ctx, key, u)
	if err == nil {
		if !live || s.api == nil || (u.UID == ref.UID && u.Status.CredentialGeneration >= rec.Spec.CredentialGeneration && u.Status.State != authv1alpha1.UserInactive) {
			return u, nil
		}
	} else if !apierrors.IsNotFound(err) {
		s.log.Error(err, "cannot read a user from "+where, "user", ref.Name)
		return nil, unavailable()
	}
	if live && s.api != nil {
		if !s.live.allow() {
			return nil, unavailable()
		}
		u = &authv1alpha1.MeshiUser{}
		err = s.api.Get(ctx, key, u)
		switch {
		case err == nil:
			return u, nil
		case !apierrors.IsNotFound(err):
			s.log.Error(err, "cannot read a user from the API server", "user", ref.Name)
			return nil, unavailable()
		}
	}
	return nil, ended(authz.ReasonUserDeleted, rec)
}

// userReason is why a user's session ends, "" when it does not: the user
// is another one now (deleted and made again), being deleted, disabled
// or inactive, their credentials changed, or a local user's session began
// without the second factor that is required now.
func (s *Store) userReason(rec *authv1alpha1.MeshiSession, u *authv1alpha1.MeshiUser) string {
	switch {
	case rec.Spec.User == nil || u.UID != rec.Spec.User.UID || u.DeletionTimestamp != nil:
		return authz.ReasonUserDeleted
	case u.Spec.Disabled || u.Status.State == authv1alpha1.UserDisabled || u.Status.State == authv1alpha1.UserInactive:
		return authz.ReasonUserDisabled
	case u.Status.CredentialGeneration != rec.Spec.CredentialGeneration:
		return authz.ReasonCredentialsChanged
	case rec.Spec.Method == authv1alpha1.MethodLocal && !rec.Spec.MFA && s.Limits().MFARequired:
		return authz.ReasonMFARequired
	}
	return ""
}

// checkToken checks that a token session's role still has the token the
// session was made with.
func (s *Store) checkToken(ctx context.Context, rec *authv1alpha1.MeshiSession) error {
	key, err := s.keys.Key(ctx, rec.Spec.KeyID, keyring.TokenFingerprint)
	if err != nil {
		return keyError(err)
	}
	current, err := s.tokenCurrent(ctx, authz.Role(rec.Spec.TokenRole), key, rec.Spec.TokenFingerprint)
	switch {
	case err != nil:
		return unavailable()
	case !current:
		return ended(authz.ReasonTokenRotated, rec)
	}
	return nil
}

// keyError maps a keyring error to the answer of a session check.
func keyError(err error) error {
	var ae *authz.AuthError
	switch {
	case errors.Is(err, keyring.ErrKeyRetired):
		return ended(authz.ReasonKeyRetired, nil)
	case errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable:
		return unavailable()
	default:
		return invalidSession()
	}
}

func invalidSession() *authz.AuthError {
	return &authz.AuthError{
		Status:  http.StatusUnauthorized,
		Code:    authz.CodeInvalidSession,
		Message: "The session is not valid. Sign in again.",
	}
}

func unavailable() *authz.AuthError {
	return &authz.AuthError{
		Status:     http.StatusServiceUnavailable,
		Code:       authz.CodeAuthUnavailable,
		Message:    "Sessions cannot be checked now; try again.",
		RetryAfter: authz.UnavailableRetryAfter,
	}
}

// ended is 401 session_ended with reason and a sentence for people; rec,
// when known, gives the limits the sentence names.
func ended(reason string, rec *authv1alpha1.MeshiSession) *authz.AuthError {
	return &authz.AuthError{
		Status:  http.StatusUnauthorized,
		Code:    authz.CodeSessionEnded,
		Reason:  reason,
		Message: EndedMessage(reason, rec),
	}
}

// EndedMessage is the sentence for people of a session that ended for
// reason; rec, when not nil, gives the limits it names.
func EndedMessage(reason string, rec *authv1alpha1.MeshiSession) string {
	switch reason {
	case authz.ReasonIdle:
		if rec != nil {
			return fmt.Sprintf("You were signed out after %s without activity.", humanDuration(rec.Spec.IdleTimeout.Duration))
		}
		return "You were signed out after a time without activity."
	case authz.ReasonAbsolute:
		if rec != nil {
			return fmt.Sprintf("Your session ended %s after sign-in. Sign in again.", humanDuration(rec.Spec.ExpiresAt.Sub(rec.Spec.AuthTime.Time)))
		}
		return "Your session ended. Sign in again."
	case authz.ReasonSignedOut:
		return "You signed out."
	case authz.ReasonEvicted:
		return "Your session was ended by a newer sign-in. Sign in again."
	case authz.ReasonReplaced:
		return "Your session was replaced by a new sign-in."
	case authz.ReasonUserDisabled:
		return "Your account is disabled."
	case authz.ReasonUserDeleted:
		return "Your account was deleted."
	case authz.ReasonCredentialsChanged:
		return "Your credentials changed. Sign in again."
	case authz.ReasonMFARequired:
		return "Signing in now needs a second factor. Sign in again to set it up."
	case authz.ReasonTokenRotated:
		return "The token of your session was changed. Sign in again."
	case authz.ReasonKeyRetired:
		return keyring.ErrKeyRetired.Message
	default:
		return "Your session was ended. Sign in again."
	}
}

// humanDuration writes d as people say it: "15 minutes", "8 hours",
// "1 hour 30 minutes".
func humanDuration(d time.Duration) string {
	unit := func(n int64, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch h, m := int64(d/time.Hour), int64(d%time.Hour/time.Minute); {
	case d%time.Minute != 0 || d <= 0:
		return d.String()
	case h == 0:
		return unit(m, "minute")
	case m == 0:
		return unit(h, "hour")
	default:
		return unit(h, "hour") + " " + unit(m, "minute")
	}
}
