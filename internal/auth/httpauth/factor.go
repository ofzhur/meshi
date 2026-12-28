// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
)

// Asking again. A session that is stolen, or a copied cookie, must not be
// enough to let somebody in or to give a right. So a person proves for that
// that they have their second factor now, and gets a ticket for it, which holds
// for sessions.codeValidFor. The page keeps the ticket in its memory and sends
// it in FactorHeader; it is in no cookie, address, storage, log or event.
//
// The ticket is sealed with the keyring under a purpose of its own, so nothing
// is stored and every replica can check it. It names the session, the user and
// their credential generation: it ends with each of them, and with a change of
// the password or the app. It goes on while the account is locked, or whoever
// types wrong passwords could close an administrator's work.

// FactorHeader is the request header with the ticket. It is the additional data
// of its seal too.
const FactorHeader = "X-Meshi-Factor"

// How a person proves their second factor again: the reason of a 403
// second_factor_required.
const (
	// FactorByCode: a code of the app they set up in meshi.
	FactorByCode = "code"
	// FactorBySignIn: another sign-in at their identity provider. As the
	// reason of second_factor_unavailable: the sign-in is too long ago.
	FactorBySignIn = "sign_in"
)

// Why a person cannot: the reason of a 403 second_factor_unavailable.
const (
	// FactorSharedToken: a shared token is no person.
	FactorSharedToken = "shared_token"
	// FactorNotSignedIn: nobody signed in (auth mode none).
	FactorNotSignedIn = "not_signed_in"
	// FactorNoApp: a local user without an authenticator app.
	FactorNoApp = "no_app"
	// FactorProvider: GitHub and Google do not tell.
	FactorProvider = "provider"
	// FactorNoMaxAuthAge: without the provider's maxAuthAge a sign-in may be
	// answered from the provider's own session, without a question.
	FactorNoMaxAuthAge = "no_max_auth_age"
	// FactorLongMaxAuthAge: the provider's maxAuthAge is longer than a proof
	// counts, so a sign-in may be answered from one that is older. It is a
	// reason only while there are terminals: until then such a sign-in counts.
	FactorLongMaxAuthAge = "long_max_auth_age"
	// FactorNotShown: the provider showed no second factor at this sign-in.
	FactorNotShown = "not_shown"
	// FactorProviderGone: the provider showed one, and is not in auth.yaml any
	// more, so nobody can sign in there again. The one reason for which a
	// change of access is refused (accessProof).
	FactorProviderGone = "provider_gone"
	// FactorTooManyCodes: this session had too many wrong codes, and gets no
	// ticket any more. Another sign-in does.
	FactorTooManyCodes = local.ReasonTooManyCodes
)

// Kinds of proof a ticket is for.
const (
	proofCode   = "code"
	proofSignIn = "sign_in"
)

// signInWindow is how long after a sign-in at a provider the page gets its
// ticket. A cookie that is copied and used within it gets one too.
const signInWindow = time.Minute

// factorSkew is how far ahead another replica's clock may be.
const factorSkew = time.Minute

// factorTicket is what a ticket holds, sealed.
type factorTicket struct {
	Session string    `json:"s"`
	User    string    `json:"u"`
	UID     types.UID `json:"i"`
	// Generation is the user's credential generation.
	Generation int64  `json:"g"`
	Proof      string `json:"p"`
	// At is when the person proved it, and Until when the ticket ends, in Unix
	// seconds.
	At    int64 `json:"t"`
	Until int64 `json:"e"`
}

// FactorTicket is a ticket as the page gets it.
type FactorTicket struct {
	// Ticket goes into FactorHeader.
	Ticket string `json:"ticket"`
	// ValidUntil is when it ends at the latest.
	ValidUntil time.Time `json:"validUntil"`
}

// newTicket seals a ticket for the session named name of u, who gave proof at
// at.
func (s *Service) newTicket(c *config.Config, name string, u *authv1alpha1.MeshiUser, proof string, at time.Time) (*FactorTicket, error) {
	if name == "" || u == nil || u.UID == "" {
		return nil, errors.New("httpauth: a ticket needs a session and its user")
	}
	until := at.Add(c.File.Sessions.CodeValidFor.Duration).Truncate(time.Second).UTC()
	v, err := s.sessions.Sealer().Seal(keyring.FactorSeal, FactorHeader, factorTicket{
		Session: name, User: u.Name, UID: u.UID, Generation: u.Status.CredentialGeneration,
		Proof: proof, At: at.Unix(), Until: until.Unix(),
	})
	if err != nil {
		return nil, unavailable(err)
	}
	return &FactorTicket{Ticket: v, ValidUntil: until}, nil
}

// ticketHolds is the ticket in value when it is one of p's session and of u as
// read now, and still counts; else nil. Lowering sessions.codeValidFor counts at
// once, and raising it does not bring an old ticket back. The error is a keyring
// that cannot be read: nothing is let through then.
func (s *Service) ticketHolds(ctx context.Context, c *config.Config, value string, p *authz.Principal, u *authv1alpha1.MeshiUser) (*factorTicket, error) {
	if value == "" || p.SessionID == "" || u == nil {
		return nil, nil
	}
	validFor := c.File.Sessions.CodeValidFor.Duration
	var t factorTicket
	if _, err := s.sessions.Sealer().Open(ctx, keyring.FactorSeal, FactorHeader, value, validFor, &t); err != nil {
		if errors.Is(err, keyring.ErrUnavailable) {
			return nil, keyring.ErrUnavailable
		}
		return nil, nil
	}
	now, at := s.now(), time.Unix(t.At, 0)
	switch {
	case t.Session != p.SessionID || t.User != u.Name || t.UID != u.UID || t.Generation != u.Status.CredentialGeneration:
		return nil, nil
	case at.After(now.Add(factorSkew)) || !now.Before(at.Add(validFor)) || !now.Before(time.Unix(t.Until, 0)):
		return nil, nil
	}
	return &t, nil
}

// signedInUser is the user of p's session, read past the cache: a ticket must
// not outlive a change that this replica has not seen yet. nil for who is no
// user. A user who is gone, made anew or disabled is a session that ended.
func (s *Service) signedInUser(ctx context.Context, p *authz.Principal) (*authv1alpha1.MeshiUser, error) {
	if p.Kind != authz.KindUser || p.SessionID == "" || p.User == "" {
		return nil, nil
	}
	u, err := s.liveUser(ctx, p.User)
	if err != nil {
		return nil, err
	}
	reason := ""
	switch {
	case u == nil || u.UID != p.UserUID || !u.DeletionTimestamp.IsZero():
		reason = authz.ReasonUserDeleted
	case u.Spec.Disabled:
		reason = authz.ReasonUserDisabled
	default:
		return u, nil
	}
	return nil, &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodeSessionEnded, Reason: reason, Message: "Your session was ended. Sign in again."}
}

// factorWay says how the person of p, whose user is u, can prove their second
// factor again (FactorByCode or FactorBySignIn), or why they cannot. It is the
// one place that knows, with providerFactor.
func (s *Service) factorWay(r *http.Request, c *config.Config, p *authz.Principal, u *authv1alpha1.MeshiUser) (way, why string, err error) {
	switch {
	case p.Kind == authz.KindToken:
		return "", FactorSharedToken, nil
	case u == nil:
		return "", FactorNotSignedIn, nil
	case p.Method == authz.MethodLocal:
		has := false
		if s.local != nil {
			if has, err = s.local.HasApp(r.Context(), u, s.origin(r)); err != nil {
				return "", "", err
			}
		}
		if !has {
			return "", FactorNoApp, nil
		}
		return FactorByCode, "", nil
	}
	rp, ok := c.Provider(p.Provider)
	switch {
	case !ok && p.MFA:
		return "", FactorProviderGone, nil
	case !ok:
		return "", FactorProvider, nil
	}
	if way, why = s.providerFactor(c, rp); why == "" && !p.MFA {
		return "", FactorNotShown, nil
	}
	return way, why, nil
}

// providerFactor says how whoever signed in at rp can prove their second factor
// again, or why nobody there can, whatever their sign-in was. A sign-in that may
// be answered from an older one counts as long as meshi gives no terminals.
func (s *Service) providerFactor(c *config.Config, rp *config.ResolvedProvider) (way, why string) {
	switch {
	case rp.Preset == config.PresetGitHub || rp.Preset == config.PresetGoogle:
		return "", FactorProvider
	case rp.MaxAuthAge <= 0:
		return "", FactorNoMaxAuthAge
	case s.terminals() && c.AnswersUnasked(rp):
		return "", FactorLongMaxAuthAge
	}
	return FactorBySignIn, ""
}

// CheckFactor is nil when r carries a ticket of p that holds. Else it is the
// 403 second_factor_required whose reason says how p gets one, or the 403
// second_factor_unavailable whose reason says why p gets none; or a 401 for a
// session that ended meanwhile, or a 503.
func (s *Service) CheckFactor(r *http.Request, p *authz.Principal) error {
	_, err := s.checkTicket(r, s.config(), p, r.Header.Get(FactorHeader))
	return err
}

// checkTicket is CheckFactor for a ticket that came with r in whatever way, and
// gives back the ticket that holds. While there are terminals, the ticket for a
// sign-in at a provider that nobody can be asked at any more holds no longer:
// so turning terminals on, or a change of the provider in auth.yaml, counts at
// once, and not when the last ticket runs out.
func (s *Service) checkTicket(r *http.Request, c *config.Config, p *authz.Principal, value string) (*factorTicket, error) {
	ctx := r.Context()
	u, err := s.signedInUser(ctx, p)
	if err != nil {
		return nil, err
	}
	t, err := s.ticketHolds(ctx, c, value, p, u)
	if err != nil || t != nil && (t.Proof != proofSignIn || !s.terminals()) {
		return t, err
	}
	way, why, err := s.factorWay(r, c, p, u)
	switch {
	case err != nil:
		return nil, err
	case why != "":
		return nil, errFactorUnavailable(c, p, why)
	case t != nil:
		return t, nil
	}
	return nil, errFactorRequired(c, p, way)
}

// accessProof is asked last before what lets somebody in or gives them a right
// is written: a role binding that is made or changed, a user who is made,
// enabled or reactivated, a password or a second factor that is reset, and a
// user of a provider who is kept out and is deleted. Whoever can prove their
// second factor again has to. Whoever cannot goes on without: there is no other
// way for them, and the change is worth no more than what they can do already.
// While there are terminals it is worth more, a root shell on every host, and
// they are refused. So is, at any time, whoever could until their provider was
// taken out of auth.yaml: that may have been done because somebody else has it.
func (s *Service) accessProof(r *http.Request, p *authz.Principal) error {
	err := s.CheckFactor(r, p)
	var ae *authz.AuthError
	if !errors.As(err, &ae) || ae.Code != authz.CodeSecondFactorUnavailable {
		return err
	}
	refused := *ae
	switch {
	case ae.Reason == FactorProviderGone:
		refused.Message = "Nothing was changed. This needs your second factor again. " + ae.Message
		return &refused
	case !s.terminals():
		return nil
	}
	refused.Message = "Nothing was changed. While meshi gives terminals on hosts, this needs a second factor that meshi can check. " + ae.Message +
		" Whoever runs meshi can give access in auth.yaml, with kubectl or with meshi's commands."
	return &refused
}

// proofOf is accessProof for the local package, which asks it before it writes.
func (s *Service) proofOf(r *http.Request, p *authz.Principal) func(context.Context) error {
	return func(context.Context) error { return s.accessProof(r, p) }
}

// providerName is how people know the identity provider of p.
func providerName(c *config.Config, p *authz.Principal) string {
	if rp, ok := c.Provider(p.Provider); ok && rp.DisplayName != "" {
		return rp.DisplayName
	}
	return "your identity provider"
}

func errFactorRequired(c *config.Config, p *authz.Principal, way string) *authz.AuthError {
	return &authz.AuthError{
		Status: http.StatusForbidden, Code: authz.CodeSecondFactorRequired, Reason: way,
		Message: fmt.Sprintf("Nothing was changed. This needs %s from the last %d minutes. If the page does not ask for it, reload the page and try again.",
			proofText(c, p, way), codeMinutes(c)),
	}
}

// proofText is what p does to prove their second factor again.
func proofText(c *config.Config, p *authz.Principal, way string) string {
	if way == FactorBySignIn {
		return "a sign-in with " + providerName(c, p)
	}
	return "a code from your authenticator app"
}

// codeMinutes is sessions.codeValidFor in minutes.
func codeMinutes(c *config.Config) int {
	return int(c.File.Sessions.CodeValidFor.Duration / time.Minute)
}

func errFactorUnavailable(c *config.Config, p *authz.Principal, why string) *authz.AuthError {
	msg := ""
	switch why {
	case FactorBySignIn:
		msg = "Your sign-in is more than a minute ago. Sign in again with " + providerName(c, p) + "."
	case FactorSharedToken:
		msg = "A shared token has no second factor. Sign in with an account of your own."
	case FactorNoApp:
		msg = "You have no authenticator app in meshi. Set one up in the account menu, under two-factor authentication."
	case FactorProvider:
		msg = "meshi cannot learn from " + providerName(c, p) + " whether you used a second factor there."
	case FactorNoMaxAuthAge:
		msg = "meshi cannot learn when you last signed in at " + providerName(c, p) + ": its maxAuthAge is not set in auth.yaml."
	case FactorLongMaxAuthAge:
		msg = fmt.Sprintf("%s may answer meshi from a sign-in that is older than the %d minutes for which a second factor counts, without asking you: its maxAuthAge in auth.yaml is longer.",
			providerName(c, p), codeMinutes(c))
	case FactorProviderGone:
		msg = "The identity provider you signed in with is not in auth.yaml any more, so meshi cannot ask it for your second factor. Sign in again in another way."
	case FactorNotShown:
		msg = providerName(c, p) + " did not tell meshi of a second factor at your sign-in."
	default:
		msg = "Nobody is signed in with this request, so there is no second factor to check."
	}
	return &authz.AuthError{Status: http.StatusForbidden, Code: authz.CodeSecondFactorUnavailable, Reason: why, Message: msg}
}

const factorPath = "/api/v1/session/factor"

// factorRequest is POST /api/v1/session/factor.
type factorRequest struct {
	// Code is a code of the person's app; empty for who signed in at a
	// provider a moment ago.
	Code string `json:"code,omitempty"`
	// For and Host say in the audit log what the proof is for: a word, and a
	// host as namespace/name. They change nothing else.
	For  string `json:"for,omitempty"`
	Host string `json:"host,omitempty"`
}

// purposeForm is the form of factorRequest.For.
var purposeForm = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

// details are what the audit log says of the request. The errors do not repeat
// a value: it may be a code in the wrong field.
func (in *factorRequest) details() (map[string]string, error) {
	d := map[string]string{}
	if in.For != "" {
		if !purposeForm.MatchString(in.For) {
			return nil, errInvalid("for: a word of at most 40 lower-case letters, digits and '-', which begins with a letter")
		}
		d["for"] = in.For
	}
	if in.Host != "" {
		ns, name, ok := strings.Cut(in.Host, "/")
		if !ok || len(validation.IsDNS1123Label(ns)) > 0 || len(validation.IsDNS1123Subdomain(name)) > 0 {
			return nil, errInvalid("host: a host as namespace/name")
		}
		d["host"] = in.Host
	}
	return d, nil
}

// handleFactor answers POST /api/v1/session/factor: a ticket (200) for a code
// of a local user's app, or without a code in the first minute after a sign-in
// at a provider that shows a second factor and has maxAuthAge. A code counts as
// at a sign-in: 401 invalid_credentials, 409 code_used, 429. Whoever cannot
// prove a second factor, or had too many wrong codes in this session, gets 403
// second_factor_unavailable with the reason. It
// records auth.mfa.success and auth.mfa.failure with the person, the session
// and what for.
func (s *Service) handleFactor(w http.ResponseWriter, r *http.Request) error {
	p, err := caller(r)
	if err != nil {
		return err
	}
	var in factorRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	details, err := in.details()
	if err != nil {
		return err
	}
	ctx, c, o := r.Context(), s.config(), s.origin(r)
	u, err := s.signedInUser(ctx, p)
	if err != nil {
		return err
	}
	way, why, err := s.factorWay(r, c, p, u)
	if err != nil {
		return err
	}
	if why != "" {
		return errFactorUnavailable(c, p, why)
	}
	proof, at := proofCode, time.Time{}
	if way == FactorBySignIn {
		if in.Code != "" {
			return errInvalid("code: %s checks your second factor, not meshi; send none", providerName(c, p))
		}
		if age := s.now().Sub(p.AuthTime); age > signInWindow || age < -factorSkew {
			return errFactorUnavailable(c, p, FactorBySignIn)
		}
		proof, at = proofSignIn, p.AuthTime
	} else {
		if u, err = s.local.ProveApp(ctx, local.ProveInput{Principal: p, Code: in.Code, Origin: o, Details: details}); err != nil {
			return err
		}
		at = s.now()
	}
	t, err := s.newTicket(c, p.SessionID, u, proof, at)
	if err != nil {
		return err
	}
	if proof == proofSignIn {
		details["factor"], details["provider"] = "provider", p.Provider
		s.record(r, p, audit.MFASuccess, &audit.Target{Kind: "MeshiUser", Namespace: s.ns, Name: u.Name}, "", details)
	}
	writeJSON(w, http.StatusOK, t)
	return nil
}

// ticketFor is newTicket for an answer that is worth giving without a ticket
// too: nil when it cannot be sealed, and the page asks for a code when it needs
// one.
func (s *Service) ticketFor(c *config.Config, name string, u *authv1alpha1.MeshiUser, at time.Time) *FactorTicket {
	t, err := s.newTicket(c, name, u, proofCode, at)
	if err != nil {
		s.log.Error(err, "a code was taken, but its ticket could not be sealed; the page asks for another code", "session", name)
		return nil
	}
	return t
}
