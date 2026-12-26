// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"net/http"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/session"
)

// Session is who is signed in and what they may do (GET
// /api/v1/session, and the answer of a token sign-in).
type Session struct {
	Principal PrincipalInfo `json:"principal"`
	// Session is the request's session; null for bearer tokens.
	Session *SessionInfo `json:"session"`
	// Permissions are by namespace, "*" for all.
	Permissions map[string][]string `json:"permissions"`
	// Roles are the roles held, where, and the bindings that give them.
	Roles []authz.RoleGrant `json:"roles"`
}

// PrincipalInfo is a principal as the UI shows it.
type PrincipalInfo struct {
	// Name is "user:alice", "token:admin", "proxy:alice@example.com" or
	// "anonymous".
	Name string `json:"name"`
	Kind string `json:"kind"`
	// User is the MeshiUser's name (kind User).
	User        string `json:"user,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Method      string `json:"method"`
	// Provider is the identity provider's ID (methods oidc and github).
	Provider string `json:"provider,omitempty"`
	// Groups are the provider's groups at sign-in.
	Groups []string `json:"groups,omitempty"`
	// MFA says that a second factor was used at sign-in.
	MFA bool `json:"mfa"`
	// AuthTime is when the person signed in; absent for bearer tokens.
	AuthTime *time.Time `json:"authTime,omitempty"`
}

// SessionInfo is a sign-in session as the UI lists it.
type SessionInfo struct {
	Name     string `json:"name"`
	User     string `json:"user,omitempty"`
	Method   string `json:"method"`
	Provider string `json:"provider,omitempty"`
	// CreatedAt is when the session was made.
	CreatedAt time.Time `json:"createdAt"`
	// LastActivityAt is the last activity meshi trusts.
	LastActivityAt time.Time `json:"lastActivityAt"`
	// IdleExpiresAt is when the session ends without activity.
	IdleExpiresAt time.Time `json:"idleExpiresAt"`
	// ExpiresAt is the absolute end.
	ExpiresAt time.Time `json:"expiresAt"`
	// Address is the source address of the sign-in.
	Address string `json:"address"`
	// Current says that this is the session of the request that asked.
	Current bool `json:"current"`
}

// PrincipalInfoOf is p as the UI shows it.
func PrincipalInfoOf(p *authz.Principal) PrincipalInfo {
	out := PrincipalInfo{
		Name:        p.Name,
		Kind:        string(p.Kind),
		User:        p.User,
		DisplayName: p.DisplayName,
		Method:      string(p.Method),
		Provider:    p.Provider,
		Groups:      slices.Clone(p.Groups),
		MFA:         p.MFA,
	}
	if !p.AuthTime.IsZero() {
		t := p.AuthTime.UTC()
		out.AuthTime = &t
	}
	return out
}

// SessionOf is the Session answer of p, its grants as set, and info.
func SessionOf(p *authz.Principal, info *SessionInfo) Session {
	g := p.Grants()
	perms := map[string][]string{}
	for ns, ps := range g.Permissions() {
		names := make([]string, len(ps))
		for i, perm := range ps {
			names[i] = string(perm)
		}
		perms[ns] = names
	}
	roles := g.Roles
	if roles == nil {
		roles = []authz.RoleGrant{}
	}
	return Session{Principal: PrincipalInfoOf(p), Session: info, Permissions: perms, Roles: roles}
}

// SessionInfoOf is rec as the UI lists it; current marks the session of
// the request.
func (s *Service) SessionInfoOf(ctx context.Context, rec *authv1alpha1.MeshiSession, current bool) SessionInfo {
	last, idle := s.sessions.Activity(ctx, rec)
	created := rec.CreationTimestamp.Time
	if created.IsZero() {
		created = rec.Spec.AuthTime.Time
	}
	out := SessionInfo{
		Name:           rec.Name,
		Method:         rec.Spec.Method,
		Provider:       rec.Spec.Provider,
		CreatedAt:      created.UTC(),
		LastActivityAt: last.UTC(),
		IdleExpiresAt:  idle.UTC(),
		ExpiresAt:      rec.Spec.ExpiresAt.UTC(),
		Address:        rec.Spec.Address,
		Current:        current,
	}
	if rec.Spec.User != nil {
		out.User = rec.Spec.User.Name
	}
	return out
}

// sessionRecord reads the record of the session name: from the cache,
// else from the API server (a session made a moment ago on another
// replica); nil when there is none.
func (s *Service) sessionRecord(ctx context.Context, name string) (*authv1alpha1.MeshiSession, error) {
	rec := &authv1alpha1.MeshiSession{}
	key := client.ObjectKey{Namespace: s.ns, Name: name}
	err := s.client.Get(ctx, key, rec)
	if apierrors.IsNotFound(err) {
		err = s.reader.Get(ctx, key, rec)
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return rec, nil
}

// handleSession answers GET /api/v1/session: the request's principal,
// its grants, and its session, if it has one.
func (s *Service) handleSession(w http.ResponseWriter, r *http.Request) error {
	p, ok := authz.FromContext(r.Context())
	if !ok {
		return authz.ErrNoCredentials
	}
	var info *SessionInfo
	if p.SessionID != "" {
		rec, err := s.sessionRecord(r.Context(), p.SessionID)
		if err != nil {
			return err
		}
		if rec == nil {
			return &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeSessionEnded, Reason: authz.ReasonRevoked, Message: "The session was ended."}
		}
		i := s.SessionInfoOf(r.Context(), rec, true)
		info = &i
	}
	writeJSON(w, http.StatusOK, SessionOf(p, info))
	return nil
}

// handleActivity answers POST /api/v1/session/activity: the request
// itself was the activity (the authenticator records it for every unsafe
// request with a session).
func (s *Service) handleActivity(w http.ResponseWriter, r *http.Request) error {
	p, ok := authz.FromContext(r.Context())
	if !ok {
		return authz.ErrNoCredentials
	}
	if p.SessionID == "" {
		return errNotFound("this request has no session; bearer tokens have no activity to record")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ownPasswordRequest is POST /api/v1/session/password.
type ownPasswordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
	Code            string `json:"code,omitempty"`
}

// handleOwnPassword answers POST /api/v1/session/password: a local user
// changes their password. The credential generation goes up, which ends
// every session of the user; the person gets a new session in place of
// the request's.
func (s *Service) handleOwnPassword(w http.ResponseWriter, r *http.Request) error {
	p, err := s.ownPrincipal(r)
	if err != nil {
		return err
	}
	var in ownPasswordRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	u, err := s.local.ChangeOwnPassword(r.Context(), local.OwnPasswordInput{
		Principal: p, Current: in.CurrentPassword, NewPassword: in.NewPassword, Code: in.Code, Origin: s.origin(r),
	})
	if err != nil {
		return err
	}
	if _, err := s.renewSession(w, r, p, u, p.MFA); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ownFactorsRequest is POST /api/v1/session/mfa/totp and
// /api/v1/session/mfa/recovery-codes.
type ownFactorsRequest struct {
	Password string `json:"password"`
	Code     string `json:"code,omitempty"`
}

// TOTPEnrollment is a new TOTP secret, to confirm with a code.
type TOTPEnrollment struct {
	// Secret is the seed in base32, to type in.
	Secret string `json:"secret"`
	// OTPAuthURI is the otpauth:// URI for the QR code.
	OTPAuthURI string `json:"otpauthURI"`
}

// RecoveryCodes are new recovery codes, shown once.
type RecoveryCodes struct {
	RecoveryCodes []string `json:"recoveryCodes"`
	// Factor comes with the codes of a new authenticator: its first code is a
	// proof that the person has it.
	Factor *FactorTicket `json:"factor,omitempty"`
}

// handleOwnTOTP answers POST /api/v1/session/mfa/totp: after the
// password (and a code when the user has TOTP already), a new secret;
// the step cookie holds it until the confirmation.
func (s *Service) handleOwnTOTP(w http.ResponseWriter, r *http.Request) error {
	p, err := s.ownPrincipal(r)
	if err != nil {
		return err
	}
	var in ownFactorsRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	e, err := s.local.StartOwnTOTP(r.Context(), local.OwnFactorsInput{Principal: p, Password: in.Password, Code: in.Code, Origin: s.origin(r)})
	if err != nil {
		return err
	}
	setStepCookie(w, s.config(), e.Step)
	writeJSON(w, http.StatusOK, TOTPEnrollment{Secret: e.Secret, OTPAuthURI: e.URI})
	return nil
}

// newAppRequest is POST /api/v1/session/mfa/totp/recovered.
type newAppRequest struct {
	Ticket string `json:"ticket"`
}

// handleRecoveredTOTP answers POST /api/v1/session/mfa/totp/recovered: a new
// secret as handleOwnTOTP gives, with the ticket of a sign-in with a recovery
// code in place of the password and a code.
func (s *Service) handleRecoveredTOTP(w http.ResponseWriter, r *http.Request) error {
	p, err := s.ownPrincipal(r)
	if err != nil {
		return err
	}
	var in newAppRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	e, err := s.local.StartRecoveredTOTP(r.Context(), local.RecoveredInput{Principal: p, Ticket: in.Ticket, Origin: s.origin(r)})
	if err != nil {
		return err
	}
	setStepCookie(w, s.config(), e.Step)
	writeJSON(w, http.StatusOK, TOTPEnrollment{Secret: e.Secret, OTPAuthURI: e.URI})
	return nil
}

// codeRequest is a request with one code.
type codeRequest struct {
	Code string `json:"code"`
}

// handleOwnTOTPConfirm answers POST /api/v1/session/mfa/totp/confirm:
// the first code of the new authenticator. The credential generation goes
// up; the person gets a new session, with MFA.
func (s *Service) handleOwnTOTPConfirm(w http.ResponseWriter, r *http.Request) error {
	p, err := s.ownPrincipal(r)
	if err != nil {
		return err
	}
	var in codeRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	c := s.config()
	done, err := s.local.ConfirmOwnTOTP(r.Context(), local.OwnConfirmInput{
		Principal: p, Step: cookieValue(r, c, session.StepCookie), Code: in.Code, Origin: s.origin(r),
	})
	if err != nil {
		return err
	}
	clearCookie(w, c, session.StepCookie)
	sess, err := s.renewSession(w, r, p, done.User, true)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, RecoveryCodes{
		RecoveryCodes: done.RecoveryCodes, Factor: s.ticketFor(c, sess.Name(), done.User, s.now()),
	})
	return nil
}

// handleRecoveryCodes answers POST /api/v1/session/mfa/recovery-codes:
// new recovery codes after the password and a code.
func (s *Service) handleRecoveryCodes(w http.ResponseWriter, r *http.Request) error {
	p, err := s.ownPrincipal(r)
	if err != nil {
		return err
	}
	var in ownFactorsRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	codes, err := s.local.RenewRecoveryCodes(r.Context(), local.OwnFactorsInput{Principal: p, Password: in.Password, Code: in.Code, Origin: s.origin(r)})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, RecoveryCodes{RecoveryCodes: codes})
	return nil
}

// ownPrincipal is the principal of a self-service request: a session of
// a local user, with local users on.
func (s *Service) ownPrincipal(r *http.Request) (*authz.Principal, error) {
	p, ok := authz.FromContext(r.Context())
	if !ok {
		return nil, authz.ErrNoCredentials
	}
	if err := s.localOn(r); err != nil {
		return nil, err
	}
	if p.SessionID == "" || p.Kind != authz.KindUser || p.Method != authz.MethodLocal {
		return nil, errForbidden("", "only a local user signed in to meshi can change their own password and second factor")
	}
	return p, nil
}

// renewSession gives the person of p a new session for u after a change
// of their credentials, which ended every session of u: the request's
// record is deleted (reason replaced) and a session with the same sign-in
// time (so the same absolute end) is made, its cookie set.
func (s *Service) renewSession(w http.ResponseWriter, r *http.Request, p *authz.Principal, u *authv1alpha1.MeshiUser, mfa bool) (*session.Session, error) {
	ctx := r.Context()
	o := s.origin(r)
	if rec, err := s.sessionRecord(ctx, p.SessionID); err == nil && rec != nil {
		if err := s.sessions.End(ctx, rec, authz.ReasonReplaced, audit.ActorOf(p), o); err != nil {
			s.log.Error(err, "the session of a changed credential could not be ended", "session", p.SessionID)
		}
	}
	sess, cookie, err := s.sessions.Create(ctx, session.NewSession{
		User: u, Method: authv1alpha1.MethodLocal, MFA: mfa, AuthTime: p.AuthTime, Origin: o,
	})
	if err != nil {
		return nil, unavailable(err)
	}
	if err := s.giveSession(w, r, s.config(), sess, cookie); err != nil {
		return nil, err
	}
	return sess, nil
}

// giveSession answers with a new session's cookie, and with the value for its
// page when it needs one.
func (s *Service) giveSession(w http.ResponseWriter, r *http.Request, c *config.Config, sess *session.Session, cookie session.Cookie) error {
	page, err := s.sessionPage(r.Context(), c, sess.Record)
	if err != nil {
		return unavailable(err)
	}
	if page != "" {
		w.Header().Set(PageHeader, page)
	}
	setSessionCookie(w, c, cookie.Value())
	return nil
}

// startSession ends the request's own session, if any (a sign-in from
// the same browser replaces it), makes the session of a sign-in and sets
// its cookie.
func (s *Service) startSession(w http.ResponseWriter, r *http.Request, c *config.Config, in session.NewSession) (*session.Session, error) {
	ctx := r.Context()
	s.endRequestSession(ctx, r, c)
	sess, cookie, err := s.sessions.Create(ctx, in)
	if err != nil {
		return nil, unavailable(err)
	}
	if err := s.giveSession(w, r, c, sess, cookie); err != nil {
		return nil, err
	}
	return sess, nil
}
