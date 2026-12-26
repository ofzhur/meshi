// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/oauth2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// Indexes of MeshiUsers in the manager's cache, which AddIndexes adds.
const (
	// ExternalIndex holds a provider user's "<provider>/<subject>".
	ExternalIndex = authv1alpha1.Group + "/external"
	// PinnedEmailIndex holds a provider user's "<provider>/<pinned
	// email>", the email in lower case.
	PinnedEmailIndex = authv1alpha1.Group + "/pinned-email"
)

// ExternalValues are the values of ExternalIndex for obj.
func ExternalValues(obj client.Object) []string {
	u, ok := obj.(*authv1alpha1.MeshiUser)
	if !ok || u.Spec.External == nil || u.Spec.External.Subject == "" {
		return nil
	}
	return []string{externalKey(u.Spec.External.Provider, u.Spec.External.Subject)}
}

// PinnedEmailValues are the values of PinnedEmailIndex for obj.
func PinnedEmailValues(obj client.Object) []string {
	u, ok := obj.(*authv1alpha1.MeshiUser)
	if !ok || u.Spec.External == nil || u.Spec.External.Email == "" {
		return nil
	}
	return []string{emailKey(u.Spec.External.Provider, u.Spec.External.Email)}
}

// AddIndexes adds the MeshiUser indexes the provider sign-in looks users
// up by to the manager's cache: by (provider, subject) and by pinned
// email. Call it, with session.AddIndexes, before the manager starts.
func AddIndexes(ctx context.Context, indexer client.FieldIndexer) error {
	if err := indexer.IndexField(ctx, &authv1alpha1.MeshiUser{}, ExternalIndex, ExternalValues); err != nil {
		return err
	}
	return indexer.IndexField(ctx, &authv1alpha1.MeshiUser{}, PinnedEmailIndex, PinnedEmailValues)
}

func externalKey(provider, subject string) string { return provider + "/" + subject }

func emailKey(provider, email string) string {
	return provider + "/" + strings.ToLower(authz.Normalize(email))
}

// ProviderStartsPerMinute is how many provider sign-ins one source
// address may start in a minute.
const ProviderStartsPerMinute = 30

// startThrottle limits the provider sign-ins an address starts (an IPv6
// address with its /64, token.ThrottleKey): a start sets a login cookie
// and sends the browser to the provider, and costs the provider a
// request.
type startThrottle struct {
	window   *ratelimit.Window
	refusals *audit.Aggregator
}

func newStartThrottle(rec audit.Recorder, log logr.Logger, now func() time.Time) *startThrottle {
	return &startThrottle{
		window: ratelimit.NewWindow(ProviderStartsPerMinute, time.Minute, 0, now),
		refusals: audit.NewAggregator(audit.RecorderFunc(func(ctx context.Context, e audit.Event) {
			if n := e.Details["count"]; n != "" {
				log.Info("more provider sign-ins refused by the throttle of starts", "address", aggregateAddress(e), "count", n, "window", e.Details["window"])
			} else {
				log.Info("too many provider sign-ins started from an address; it is refused for a while", "address", e.Source.Address, "requestID", e.RequestID)
			}
			rec.Record(ctx, e)
		}), audit.AggregatorOptions{Limit: 1, Window: time.Minute, Now: now}),
	}
}

// allow counts a start of o's address: nil within the limit, else a
// too_many_failures error (the start redirects to the sign-in page with
// that code).
func (t *startThrottle) allow(ctx context.Context, o token.Origin) error {
	key := token.ThrottleKey(o.Address)
	res := t.window.Allow(key)
	if res.Allowed {
		return nil
	}
	token.CountThrottled(token.ThrottleProviderStart)
	retry := fmt.Sprintf("%ds", ratelimit.RetryAfterSeconds(res.RetryAfter))
	t.refusals.Record(ctx, key, audit.Event{
		Event:     audit.Throttled,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(nil),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Reason:    authz.CodeTooManyFailures,
		Details:   map[string]string{"kind": token.ThrottleProviderStart, "retryAfter": retry},
	})
	return &authz.AuthError{
		Status:     http.StatusTooManyRequests,
		Code:       authz.CodeTooManyFailures,
		Message:    "too many sign-ins started from this address; try again in " + retry,
		RetryAfter: res.RetryAfter,
	}
}

// loginState is the sealed login cookie of a provider sign-in: what the
// callback checks and needs. The browser keeps it, so a sign-in that
// never ends writes nothing on the server.
type loginState struct {
	V        int    `json:"v"`
	Provider string `json:"provider"`
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Return   string `json:"return"`
	Test     bool   `json:"test,omitempty"`
	// TesterSession is the session of the user-admin who tests the
	// provider: the result goes into its status.
	TesterSession string `json:"testerSession,omitempty"`
	// Replaces is the session the browser had at the start, which the
	// new session replaces. The callback cannot read it: the provider's
	// redirect is a cross-site navigation, and the session cookie is
	// SameSite=Strict.
	Replaces string `json:"replaces,omitempty"`
	Created  int64  `json:"created"`
}

// loginStateVersion is loginState's V.
const loginStateVersion = 1

// handleLoginStart answers GET /auth/login/{provider}?return=&test=
// (design section 5.3): it checks where the start comes from, seals the
// sign-in's state, nonce and PKCE verifier into the login cookie, and
// sends the browser to the provider.
func (s *Service) handleLoginStart(w http.ResponseWriter, r *http.Request) {
	c := s.config()
	id := r.PathValue("provider")
	if !c.SessionsEnabled() {
		s.writeError(w, r, s.errSessionsOff())
		return
	}
	if !onPublicHost(r, c) {
		// Sessions live on publicURL's host: start there.
		http.Redirect(w, r, publicURLOf(c)+r.URL.RequestURI(), http.StatusFound)
		return
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		// Another site started it: a silent sign-in at the provider would
		// make a session without the person's action. The sign-in page
		// lets them start it.
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	q := r.URL.Query()
	st := loginState{V: loginStateVersion, Provider: id, Return: ReturnPath(q.Get("return")), Created: s.now().Unix()}
	ctx := r.Context()
	o := s.origin(r)
	if q.Get("test") == "1" {
		tester, err := s.checkSessionCookie(r, c, false)
		var ae *authz.AuthError
		if errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable {
			s.redirectSignInError(w, r, authz.CodeAuthUnavailable)
			return
		}
		if err != nil || tester == nil || !s.grantsOf(tester.Principal()).Can(authz.AccessManage, authz.AllNamespaces) {
			s.writeError(w, r, errForbidden(authz.AccessManage, "a test sign-in needs a session with the permission %s", authz.AccessManage))
			return
		}
		st.Test, st.TesterSession, st.Return = true, tester.Name(), ""
	} else if old, err := s.checkSessionCookie(r, c, false); err == nil && old != nil {
		// A cookie that does not hold replaces nothing, and does not stop
		// the sign-in.
		st.Replaces = old.Name()
	}
	prov, err := s.provider(id)
	if err != nil {
		s.log.Info("provider sign-in not started", "provider", id, "reason", err.Error(), "address", o.Address, "requestID", o.RequestID)
		s.redirectSignInError(w, r, authz.SignInProviderUnavailable)
		return
	}
	if err := s.starts.allow(ctx, o); err != nil {
		// A browser navigation from a button: the sign-in page shows a
		// sentence for the code, not the JSON of a 429.
		s.redirectSignInError(w, r, authz.CodeTooManyFailures)
		return
	}
	st.State, st.Nonce, st.Verifier = oauth2.GenerateVerifier(), oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	sealed, err := s.sessions.Sealer().Seal(keyring.LoginSeal, CookieName(session.LoginCookie, c), st)
	if err != nil {
		s.log.Error(err, "the login cookie could not be sealed", "provider", id, "requestID", o.RequestID)
		s.redirectSignInError(w, r, authz.CodeAuthUnavailable)
		return
	}
	var opts idp.AuthOptions
	if st.Test {
		// The user-admin signs in as the person to check, not as
		// themselves.
		opts.Prompt = "login"
		if rp, ok := c.Provider(id); ok && rp.Preset == config.PresetGitHub {
			opts.Prompt = "select_account"
		}
	}
	setLoginCookie(w, c, sealed)
	http.Redirect(w, r, prov.AuthCodeURL(st.State, st.Nonce, st.Verifier, opts), http.StatusFound)
}

// provider is the ready provider of id.
func (s *Service) provider(id string) (idp.Provider, error) {
	if s.providers == nil {
		return nil, idp.ErrUnknownProvider
	}
	return s.providers.Provider(id)
}

// handleCallback answers GET /auth/callback/{provider}, the provider's
// redirect back (design section 5.3). It never logs the query, the code,
// the state, the nonce, the verifier or a token.
func (s *Service) handleCallback(w http.ResponseWriter, r *http.Request) {
	c := s.config()
	id := r.PathValue("provider")
	if !c.SessionsEnabled() {
		s.writeError(w, r, s.errSessionsOff())
		return
	}
	if !onPublicHost(r, c) {
		s.writeError(w, r, &httpError{status: http.StatusMisdirectedRequest, code: authz.CodeMisdirectedHost,
			message: "the provider sent the browser to another host than publicURL's; check the provider's redirect URI"})
		return
	}
	method := methodOf(c, id)
	raw := cookieValue(r, c, session.LoginCookie)
	clearCookie(w, c, session.LoginCookie)
	if raw == "" {
		s.failSignIn(w, r, method, id, &idp.Error{Code: authz.SignInLoginExpired, Check: "login_cookie", Message: "the request has no login cookie: it expired, or the sign-in started in another browser"})
		return
	}
	ctx := r.Context()
	var st loginState
	_, err := s.sessions.Sealer().Open(ctx, keyring.LoginSeal, CookieName(session.LoginCookie, c), raw, session.SealedMaxAge, &st)
	switch {
	case errors.Is(err, session.ErrSealedExpired):
		s.failSignIn(w, r, method, id, &idp.Error{Code: authz.SignInLoginExpired, Check: "login_cookie", Message: "the login cookie is older than 10 minutes"})
		return
	case errors.Is(err, session.ErrSealedInvalid):
		s.failSignIn(w, r, method, id, &idp.Error{Code: authz.SignInStateMismatch, Check: "login_cookie", Message: "the login cookie is not one meshi sealed, or its key left the keyring"})
		return
	case err != nil:
		// A forged cookie with a key ID newer than the ring ends here
		// too, so the line is limited to one a minute.
		if ok, held := s.unopened.Allow(s.now()); ok {
			s.log.Error(err, "the login cookie could not be opened", "provider", id, "requestID", s.origin(r).RequestID, "skipped", held)
		}
		s.redirectSignInError(w, r, authz.CodeAuthUnavailable)
		return
	}
	q := r.URL.Query()
	if st.V != loginStateVersion || st.Provider != id || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		s.failSignIn(w, r, method, id, &idp.Error{Code: authz.SignInStateMismatch, Check: "state", Message: "the answer's state is not the one of this browser's sign-in with this provider"})
		return
	}
	prov, err := s.provider(id)
	if err != nil {
		s.failSignIn(w, r, method, id, &idp.Error{Code: authz.SignInProviderUnavailable, Check: "provider", Message: err.Error()})
		return
	}
	if err := prov.CheckResponseIssuer(q); err != nil {
		s.failSignIn(w, r, method, id, asIdpError(err, authz.SignInStateMismatch))
		return
	}
	if e := idp.AuthorizationError(q); e != nil {
		s.failSignIn(w, r, method, id, e)
		return
	}
	code := q.Get("code")
	if code == "" {
		s.failSignIn(w, r, method, id, &idp.Error{Code: authz.SignInProviderError, Check: "code", Message: "the answer has neither a code nor an error"})
		return
	}
	identity, err := prov.Exchange(ctx, code, st.Verifier, st.Nonce)
	if st.Test {
		s.finishTest(w, r, c, &st, identity, err)
		return
	}
	if err != nil {
		e := asIdpError(err, authz.SignInProviderError)
		if identity != nil && identity.Subject != "" {
			s.failSignIn(w, r, method, id, e, "subject", s.hasher.HashSubject(identity.Subject))
		} else {
			s.failSignIn(w, r, method, id, e)
		}
		return
	}
	s.finishSignIn(w, r, c, &st, identity)
}

// methodOf is the sign-in method of the provider id: github or oidc.
func methodOf(c *config.Config, id string) authz.Method {
	if rp, ok := c.Provider(id); ok && rp.Preset == config.PresetGitHub {
		return authz.MethodGitHub
	}
	return authz.MethodOIDC
}

// asIdpError is err as an *idp.Error, with code when it is none.
func asIdpError(err error, code string) *idp.Error {
	var e *idp.Error
	if errors.As(err, &e) {
		if e.Code == "" {
			c := *e
			c.Code = code
			return &c
		}
		return e
	}
	return &idp.Error{Code: code, Message: err.Error()}
}

// failSignIn ends a refused provider sign-in: a log line and
// auth.login.failure with the code, the failed check and the details in
// more (name, value, ...), the count, and the redirect to the sign-in
// page with the code and the request's ID.
func (s *Service) failSignIn(w http.ResponseWriter, r *http.Request, method authz.Method, provider string, e *idp.Error, more ...string) {
	o := s.origin(r)
	s.log.Info("provider sign-in refused", "provider", provider, "code", e.Code, "check", e.Check, "message", e.Message,
		"providerError", e.ProviderError, "providerStatus", e.Status, "address", o.Address, "requestID", o.RequestID)
	details := map[string]string{}
	for i := 0; i+1 < len(more); i += 2 {
		details[more[i]] = more[i+1]
	}
	if e.Check != "" {
		details["check"] = e.Check
	}
	if e.ProviderError != "" {
		details["providerError"] = e.ProviderError
	}
	s.recordLogin(r, audit.Actor{}, method, provider, e.Code, details)
	countSignIn(method, provider, e.Code)
	s.redirectSignInError(w, r, e.Code)
}

// redirectSignInError sends the browser to the sign-in page with the
// code and the request's ID as reference: /?signin_error=<code>&ref=<id>.
// The URL carries no name, email or provider text.
func (s *Service) redirectSignInError(w http.ResponseWriter, r *http.Request, code string) {
	v := url.Values{"signin_error": {code}}
	if id := s.origin(r).RequestID; id != "" {
		v.Set("ref", id)
	}
	http.Redirect(w, r, "/?"+v.Encode(), http.StatusFound)
}

// finishSignIn ends a provider sign-in whose checks passed: it finds or
// makes the MeshiUser (design section 5.4), checks it, replaces the
// browser's own session, makes the session, records the sign-in in the
// user's status, and sends the browser to the return path.
func (s *Service) finishSignIn(w http.ResponseWriter, r *http.Request, c *config.Config, st *loginState, id *idp.Identity) {
	ctx := r.Context()
	o := s.origin(r)
	method := id.Method
	if method == "" {
		method = methodOf(c, st.Provider)
	}
	u, refusal, err := s.providerUser(ctx, r, c, id)
	if err != nil {
		s.log.Error(err, "the user of a provider sign-in could not be read or made", "provider", id.Provider, "requestID", o.RequestID)
		countSignIn(method, id.Provider, codeInternal)
		s.redirectSignInError(w, r, authz.CodeAuthUnavailable)
		return
	}
	if refusal != nil {
		s.failSignIn(w, r, method, id.Provider, refusal, "subject", s.hasher.HashSubject(id.Subject))
		return
	}
	s.endReplaced(ctx, st.Replaces, o)
	sess, err := s.startSession(w, r, c, session.NewSession{
		User: u, Method: string(method), Provider: id.Provider, Groups: id.Groups, MFA: id.MFA, Origin: o,
	})
	switch {
	case errors.Is(err, session.ErrTooManyGroups):
		s.failSignIn(w, r, method, id.Provider, &idp.Error{Code: authz.SignInTooManyGroups, Check: "groups", Message: err.Error()})
		return
	case err != nil:
		s.log.Error(err, "the session of a provider sign-in could not be made", "provider", id.Provider, "requestID", o.RequestID)
		countSignIn(method, id.Provider, errorCode(err))
		s.redirectSignInError(w, r, authz.CodeAuthUnavailable)
		return
	}
	s.recordSignIn(ctx, u, method, id, o)
	p := sess.Principal()
	countSignIn(method, id.Provider, "")
	s.recordLogin(r, audit.ActorOf(p), method, id.Provider, "", nil)
	s.log.Info("signed in", "principal", p.Name, "method", method, "provider", id.Provider, "session", sess.Name(), "address", o.Address, "requestID", o.RequestID)
	http.Redirect(w, r, ReturnPath(st.Return), http.StatusFound)
}

// endReplaced ends the session the browser had when it started a
// provider sign-in (reason replaced), as the old session's own act. The
// login cookie names it: the callback does not get the session cookie.
// A session that ended meanwhile is no error.
func (s *Service) endReplaced(ctx context.Context, name string, o token.Origin) {
	if name == "" {
		return
	}
	rec, err := s.sessionRecord(ctx, name)
	if err == nil && rec != nil {
		err = s.sessions.End(ctx, rec, authz.ReasonReplaced, sessionActor(rec), o)
	}
	if err != nil {
		s.log.Error(err, "the session a new sign-in replaces could not be ended", "session", name)
	}
}

// sessionActor is the actor of a session's own act, from its record.
func sessionActor(rec *authv1alpha1.MeshiSession) audit.Actor {
	a := audit.Actor{Method: rec.Spec.Method, Provider: rec.Spec.Provider, SessionID: rec.Name}
	switch {
	case rec.Spec.User != nil:
		a.Name, a.Kind = authz.UserName(rec.Spec.User.Name), string(authz.KindUser)
	case rec.Spec.TokenRole != "":
		a.Name, a.Kind = authz.TokenName(authz.Role(rec.Spec.TokenRole)), string(authz.KindToken)
	}
	return a
}

// identityPrincipal is who the provider says the person is, before a
// MeshiUser exists: for the bindings that may name them.
func identityPrincipal(id *idp.Identity) *authz.Principal {
	return &authz.Principal{
		Name:     authz.UserName(id.Username),
		Kind:     authz.KindUser,
		Method:   id.Method,
		Provider: id.Provider,
		Subject:  id.Subject,
		Email:    id.VerifiedEmail,
		Groups:   id.Groups,
	}
}

// userPrincipal is u's principal with the groups of this sign-in, as its
// session will give it.
func userPrincipal(u *authv1alpha1.MeshiUser, id *idp.Identity) *authz.Principal {
	p := authz.PrincipalOfUser(u)
	p.Method = id.Method
	p.Groups = id.Groups
	return p
}

// providerUser finds the MeshiUser of (provider, subject), or makes it at
// the first sign-in when a binding of kind Group, Email or Subject names
// the person, and checks that it may sign in. refusal is the sign-in
// error when it may not: no_access (no binding names the person, and
// nothing is written), identity_conflict (another subject of the
// provider holds the pinned email), user_disabled, user_inactive. err is
// a failure to read or write. The user the cache finds is read past the
// cache, which may be behind a disable or a delete made elsewhere; one
// that is gone there is made again, as at a first sign-in.
func (s *Service) providerUser(ctx context.Context, r *http.Request, c *config.Config, id *idp.Identity) (*authv1alpha1.MeshiUser, *idp.Error, error) {
	now := s.now()
	snap := s.snapshot()
	users, err := s.usersBy(ctx, ExternalIndex, externalKey(id.Provider, id.Subject))
	if err != nil {
		return nil, nil, err
	}
	var u *authv1alpha1.MeshiUser
	if len(users) > 0 {
		if u, err = s.ownProviderUser(ctx, users[0].Name, id); err != nil {
			return nil, nil, err
		}
	}
	if u == nil {
		if snap == nil || len(snap.Matching(identityPrincipal(id), now)) == 0 {
			return nil, s.noAccess(id), nil
		}
		pinned := ""
		if id.VerifiedEmail != "" && len(snap.Matching(&authz.Principal{Kind: authz.KindUser, Provider: id.Provider, Email: id.VerifiedEmail}, now)) > 0 {
			pinned = id.VerifiedEmail
		}
		if pinned != "" {
			holders, err := s.usersBy(ctx, PinnedEmailIndex, emailKey(id.Provider, pinned))
			if err != nil {
				return nil, nil, err
			}
			for i := range holders {
				if h := holders[i].Spec.External; h != nil && h.Subject != id.Subject {
					return nil, s.identityConflict(r, id, &holders[i]), nil
				}
			}
		}
		if u, err = s.createProviderUser(ctx, r, snap, id, pinned); err != nil {
			return nil, nil, err
		}
	}
	inactive := false
	if !u.Spec.Disabled {
		if inactive, err = s.inactive(ctx, u, id.Groups, snap, now, s.liveUsers); err != nil {
			return nil, nil, err
		}
	}
	switch {
	case u.Spec.Disabled:
		return nil, &idp.Error{Code: authz.SignInUserDisabled, Check: "user", Message: "the user " + u.Name + " is disabled"}, nil
	case !u.DeletionTimestamp.IsZero():
		return nil, &idp.Error{Code: authz.SignInUserDisabled, Check: "user", Message: "the user " + u.Name + " is being deleted"}, nil
	case inactive:
		return nil, &idp.Error{Code: authz.SignInUserInactive, Check: "user", Message: "the user " + u.Name + " has not signed in for too long; a user-admin can reactivate it"}, nil
	case snap == nil || len(snap.Matching(userPrincipal(u, id), now)) == 0:
		return nil, s.noAccess(id), nil
	}
	base := u.DeepCopy()
	if dn := idp.Clip(id.DisplayName, maxDisplayName); dn != "" {
		u.Spec.DisplayName = dn
	}
	groups := local.SignInGroups(snap, id.Provider, id.Groups)
	if u.Annotations == nil {
		u.Annotations = map[string]string{}
	}
	u.Annotations[authv1alpha1.AnnotationSignInGroups] = groups
	if u.Spec.DisplayName != base.Spec.DisplayName || base.Annotations[authv1alpha1.AnnotationSignInGroups] != groups {
		if err := s.client.Patch(ctx, u, client.MergeFrom(base)); err != nil {
			// The name is for display, and the groups for whoever looks for
			// the last person who can manage access; the sign-in goes on.
			s.log.Error(err, "the display name and the groups of a provider user could not be updated", "user", u.Name)
			u = base
		}
	}
	return u, nil, nil
}

// Limits of the MeshiUser fields a provider sign-in writes.
const (
	maxDisplayName = 128
	maxUsername    = 512
	maxClaims      = 128
	maxClaimName   = 256
	maxUserName    = 63
)

// noAccess is the refusal of a person no binding names; the audit event
// names the provider and a keyed hash of the subject.
func (s *Service) noAccess(id *idp.Identity) *idp.Error {
	return &idp.Error{
		Code:    authz.SignInNoAccess,
		Check:   "bindings",
		Message: fmt.Sprintf("no role binding names the person (subject %s)", s.hasher.HashSubject(id.Subject)),
	}
}

// identityConflict records auth.identity_conflict: the verified email
// that an Email binding matches is pinned on holder, another subject of
// the provider.
func (s *Service) identityConflict(r *http.Request, id *idp.Identity, holder *authv1alpha1.MeshiUser) *idp.Error {
	o := s.origin(r)
	s.rec.Record(r.Context(), audit.Event{
		Event:     audit.IdentityConflict,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(nil),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Target:    &audit.Target{Kind: "MeshiUser", Namespace: s.ns, Name: holder.Name},
		Reason:    authz.SignInIdentityConflict,
		Details:   map[string]string{"provider": id.Provider, "subject": s.hasher.HashSubject(id.Subject)},
	})
	return &idp.Error{
		Code:    authz.SignInIdentityConflict,
		Check:   "email",
		Message: "the user " + holder.Name + " of this provider holds the same pinned email with another subject; delete that user, or bind by Subject",
	}
}

// usersBy lists the MeshiUsers of an index value, oldest first.
func (s *Service) usersBy(ctx context.Context, index, value string) ([]authv1alpha1.MeshiUser, error) {
	var l authv1alpha1.MeshiUserList
	if err := s.client.List(ctx, &l, client.InNamespace(s.ns), client.MatchingFields{index: value}); err != nil {
		return nil, err
	}
	slices.SortFunc(l.Items, func(a, b authv1alpha1.MeshiUser) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return l.Items, nil
}

// createProviderUser makes the MeshiUser of a provider's person: type
// External, named "<provider>-<user name>" (with "-<hash>" of the subject
// when the name is taken, or named by a binding's User subject), the
// subject, and the pinned email. When another replica made the user a
// moment ago, that user is returned.
//
// A name that a User subject names is never taken: that binding was
// written for someone else (a user deleted since, or not made yet), and
// the person signing in would get its role. Bindings of kind User name
// provider users only once they exist (design section 5.4).
func (s *Service) createProviderUser(ctx context.Context, r *http.Request, snap *authz.Snapshot, id *idp.Identity, pinned string) (*authv1alpha1.MeshiUser, error) {
	for _, name := range userNameCandidates(id.Provider, id.Username, id.Subject) {
		if snap != nil && snap.NamesUser(name) {
			// Unless it is this person's own user, which the cache does
			// not show yet.
			if own, err := s.ownProviderUser(ctx, name, id); err != nil || own != nil {
				return own, err
			}
			continue
		}
		u := &authv1alpha1.MeshiUser{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.ns, Annotations: map[string]string{
				authv1alpha1.AnnotationSignInGroups: local.SignInGroups(snap, id.Provider, id.Groups),
			}},
			Spec: authv1alpha1.MeshiUserSpec{
				Type:        authv1alpha1.UserExternal,
				DisplayName: idp.Clip(id.DisplayName, maxDisplayName),
				External:    &authv1alpha1.ExternalIdentity{Provider: id.Provider, Subject: id.Subject, Email: pinned},
			},
		}
		err := s.client.Create(ctx, u)
		if apierrors.IsAlreadyExists(err) {
			if own, err := s.ownProviderUser(ctx, name, id); err != nil || own != nil {
				return own, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		// A merge patch: the access summary may write the new user's
		// status first.
		base := u.DeepCopy()
		u.Status.State = authv1alpha1.UserActive
		u.Status.Username = idp.Clip(id.Username, maxUsername)
		u.Status.CreatedBy = local.CreatedByMeshi
		if err := s.client.Status().Patch(ctx, u, client.MergeFrom(base)); err != nil {
			s.log.Error(err, "the status of a new provider user could not be written", "user", u.Name)
		}
		o := s.origin(r)
		s.rec.Record(ctx, audit.Event{
			Event:     audit.UserCreated,
			Outcome:   audit.Success,
			Actor:     audit.SystemActor(local.CreatedByMeshi),
			Source:    o.Source(),
			RequestID: o.RequestID,
			Target:    &audit.Target{Kind: "MeshiUser", Namespace: s.ns, Name: u.Name},
			Details:   map[string]string{"type": string(authv1alpha1.UserExternal), "provider": id.Provider, "pinnedEmail": fmt.Sprint(pinned != "")},
		})
		s.log.Info("provider user made at its first sign-in", "user", u.Name, "provider", id.Provider, "requestID", o.RequestID)
		return u, nil
	}
	return nil, fmt.Errorf("httpauth: no free name for a user of provider %s", id.Provider)
}

// ownProviderUser reads the MeshiUser name past the cache: the user when
// it is the provider user of id's (provider, subject), made a moment ago
// on another replica; nil when there is none or it is someone else's.
func (s *Service) ownProviderUser(ctx context.Context, name string, id *idp.Identity) (*authv1alpha1.MeshiUser, error) {
	u := &authv1alpha1.MeshiUser{}
	if err := s.reader.Get(ctx, client.ObjectKey{Namespace: s.ns, Name: name}, u); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if e := u.Spec.External; e != nil && e.Provider == id.Provider && e.Subject == id.Subject {
		return u, nil
	}
	return nil, nil
}

// recordSignIn writes the sign-in into the user's status: the time, the
// method, the provider, the address and the names of the claims the
// provider sent; and the provider's user name. A failure is logged: the
// person is signed in.
func (s *Service) recordSignIn(ctx context.Context, u *authv1alpha1.MeshiUser, method authz.Method, id *idp.Identity, o token.Origin) {
	base := u.DeepCopy()
	claims := make([]string, 0, min(len(id.ClaimNames), maxClaims))
	for _, n := range id.ClaimNames {
		if len(claims) == maxClaims {
			break
		}
		claims = append(claims, idp.Clip(n, maxClaimName))
	}
	u.Status.LastSignIn = &authv1alpha1.SignInRecord{
		Time:     metav1.NewTime(s.now().UTC().Truncate(time.Second)),
		Method:   string(method),
		Provider: id.Provider,
		Address:  o.Address,
		Claims:   claims,
	}
	if id.Username != "" {
		u.Status.Username = idp.Clip(id.Username, maxUsername)
	}
	if u.Status.State == "" || u.Status.State == authv1alpha1.UserInactive {
		u.Status.State = authv1alpha1.UserActive
	}
	if err := s.client.Status().Patch(ctx, u, client.MergeFrom(base)); err != nil {
		s.log.Error(err, "the sign-in could not be recorded in the user's status", "user", u.Name)
	}
}

// userNameCandidates are the names a new provider user may get, in
// order: "<provider>-<user name>" as a DNS label (lower case, runs of
// other characters as one "-", at most 63 characters), then with 4 and
// 8 hex digits of the subject's hash.
func userNameCandidates(provider, username, subject string) []string {
	var b strings.Builder
	dash := true
	for _, c := range strings.ToLower(username) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
			dash = false
		case !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "user"
	}
	name := provider + "-" + base
	sum := sha256.Sum256([]byte(provider + "\x00" + subject))
	h := hex.EncodeToString(sum[:])
	out := []string{trimName(name, maxUserName)}
	for _, n := range []int{4, 8} {
		out = append(out, trimName(name, maxUserName-n-1)+"-"+h[:n])
	}
	return out
}

// trimName cuts name to n bytes and drops a trailing "-".
func trimName(name string, n int) string {
	if len(name) > n {
		name = name[:n]
	}
	return strings.TrimRight(name, "-")
}

// finishTest ends a test sign-in (design section 5.6): every check ran,
// but no user and no session is made and the tester's session cookie is
// not touched. The result goes into the tester's session; the browser
// goes back to the provider's page.
func (s *Service) finishTest(w http.ResponseWriter, r *http.Request, c *config.Config, st *loginState, id *idp.Identity, exchangeErr error) {
	ctx := r.Context()
	o := s.origin(r)
	res := s.testResult(ctx, c, st.Provider, id, exchangeErr)
	actor := audit.Actor{SessionID: st.TesterSession}
	if rec, err := s.sessionRecord(ctx, st.TesterSession); err == nil && rec != nil && rec.Spec.User != nil {
		actor = sessionActor(rec)
	}
	if err := s.sessions.SetLastTest(ctx, st.TesterSession, res); err != nil {
		s.log.Error(err, "the result of a test sign-in could not be written into the tester's session", "provider", st.Provider, "session", st.TesterSession)
	}
	outcome := audit.Success
	if !res.Passed {
		outcome = audit.Failure
	}
	details := map[string]string{"provider": st.Provider, "method": string(methodOf(c, st.Provider))}
	if res.Subject != "" {
		details["subject"] = s.hasher.HashSubject(res.Subject)
	}
	s.rec.Record(ctx, audit.Event{
		Event:     audit.ProviderTested,
		Outcome:   outcome,
		Actor:     actor,
		Source:    o.Source(),
		RequestID: o.RequestID,
		Target:    &audit.Target{Kind: "Provider", Name: st.Provider},
		Reason:    res.Code,
		Details:   details,
	})
	s.log.Info("test sign-in", "provider", st.Provider, "passed", res.Passed, "code", res.Code, "tester", actor.Name, "requestID", o.RequestID)
	http.Redirect(w, r, "/admin/identity-providers/"+url.PathEscape(st.Provider), http.StatusFound)
}

// testResult is what a test sign-in found: the identity, the checks, the
// bindings that would match and what they would give.
func (s *Service) testResult(ctx context.Context, c *config.Config, provider string, id *idp.Identity, exchangeErr error) *authv1alpha1.ProviderTestResult {
	now := s.now()
	res := &authv1alpha1.ProviderTestResult{At: metav1.NewTime(now.UTC()), Provider: provider}
	if exchangeErr == nil && id == nil {
		exchangeErr = &idp.Error{Code: authz.SignInProviderError, Check: "exchange", Message: "the provider gave no identity"}
	}
	if id != nil {
		res.Subject = id.Subject
		res.DisplayName = id.DisplayName
		res.Username = id.Username
		res.Email = id.Email
		res.EmailVerified = id.EmailVerified
		res.GroupsTotal = int32(len(id.Groups))
		res.Groups = slices.Clone(id.Groups[:min(len(id.Groups), 100)])
		res.MFA = id.MFA
		res.AMR = slices.Clone(id.AMR)
		res.ACR = id.ACR
		for _, ch := range id.Checks {
			res.Checks = append(res.Checks, authv1alpha1.TestCheck{Name: ch.Name, Passed: ch.Passed, Detail: ch.Detail})
		}
		res.Warnings = slices.Clone(id.Warnings)
	}
	if exchangeErr != nil {
		e := asIdpError(exchangeErr, authz.SignInProviderError)
		res.Code = e.Code
		if len(res.Checks) == 0 || res.Checks[len(res.Checks)-1].Passed {
			name := e.Check
			if name == "" {
				name = "exchange"
			}
			res.Checks = append(res.Checks, authv1alpha1.TestCheck{Name: name, Passed: false, Detail: e.Message})
		}
		return clipTestResult(res)
	}
	// The bindings: those that would match the person, the user's own
	// when the user exists already.
	var p *authz.Principal
	var u *authv1alpha1.MeshiUser
	if users, err := s.usersBy(ctx, ExternalIndex, externalKey(id.Provider, id.Subject)); err == nil && len(users) > 0 {
		u = &users[0]
		p = userPrincipal(u, id)
	} else {
		p = identityPrincipal(id)
	}
	var matches []authz.Binding
	snap := s.snapshot()
	inactive := false
	if u != nil && !u.Spec.Disabled {
		var err error
		if inactive, err = s.inactive(ctx, u, id.Groups, snap, now, s.liveUsers); err != nil {
			s.log.Error(err, "meshi cannot tell now whether a user is inactive", "user", u.Name)
		}
	}
	if snap != nil {
		matches = snap.Matching(p, now)
		perms := map[string][]string{}
		for ns, ps := range snap.Grants(p, now).Permissions() {
			for _, perm := range ps {
				perms[ns] = append(perms[ns], string(perm))
			}
		}
		if len(perms) > 0 {
			res.Permissions = perms
		}
	}
	for _, b := range matches {
		res.Matches = append(res.Matches, b.Name)
	}
	bindings := authv1alpha1.TestCheck{Name: "bindings", Passed: len(matches) > 0, Detail: fmt.Sprintf("%d role bindings name the person", len(matches))}
	res.Checks = append(res.Checks, bindings)
	switch {
	case !bindings.Passed:
		res.Code = authz.SignInNoAccess
	case u != nil && u.Spec.Disabled:
		res.Code = authz.SignInUserDisabled
		res.Checks = append(res.Checks, authv1alpha1.TestCheck{Name: "user", Detail: "the user " + u.Name + " is disabled"})
	case inactive:
		res.Code = authz.SignInUserInactive
		res.Checks = append(res.Checks, authv1alpha1.TestCheck{Name: "user", Detail: "the user " + u.Name + " is inactive"})
	}
	res.Passed = res.Code == ""
	return clipTestResult(res)
}

// clipTestResult keeps a test result within the limits of the API:
// 64 checks, 256 matches, 32 warnings, and the strings' lengths.
func clipTestResult(res *authv1alpha1.ProviderTestResult) *authv1alpha1.ProviderTestResult {
	res.Subject = idp.Clip(res.Subject, 512)
	res.DisplayName = idp.Clip(res.DisplayName, 256)
	res.Username = idp.Clip(res.Username, 512)
	res.Email = idp.Clip(res.Email, 254)
	res.ACR = idp.Clip(res.ACR, 256)
	if len(res.Checks) > 64 {
		res.Checks = res.Checks[:64]
	}
	for i := range res.Checks {
		res.Checks[i].Name = idp.Clip(res.Checks[i].Name, 64)
		res.Checks[i].Detail = idp.Clip(res.Checks[i].Detail, 512)
	}
	if len(res.Matches) > 256 {
		res.Matches = res.Matches[:256]
	}
	if len(res.AMR) > 32 {
		res.AMR = res.AMR[:32]
	}
	for i := range res.AMR {
		res.AMR[i] = idp.Clip(res.AMR[i], 64)
	}
	for i := range res.Groups {
		res.Groups[i] = idp.Clip(res.Groups[i], 512)
	}
	if len(res.Warnings) > 32 {
		res.Warnings = res.Warnings[:32]
	}
	for i := range res.Warnings {
		res.Warnings[i] = idp.Clip(res.Warnings[i], 512)
	}
	return res
}
