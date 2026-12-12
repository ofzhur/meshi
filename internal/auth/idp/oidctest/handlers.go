// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidctest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// routes is the fake's handler.
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	p := s.paths
	mux.Handle("GET "+p.discovery, s.endpoint(EndpointDiscovery, s.discovery))
	mux.Handle("GET "+p.keys, s.endpoint(EndpointKeys, s.jwks))
	mux.Handle("GET "+p.authorize, s.endpoint(EndpointAuthorize, s.authorize))
	mux.Handle("POST "+p.authorize, s.endpoint(EndpointAuthorize, s.approve))
	mux.Handle("POST "+p.token, s.endpoint(EndpointToken, s.token))
	mux.Handle("GET "+p.userinfo, s.endpoint(EndpointUserinfo, s.userinfo))
	mux.Handle("POST "+p.userinfo, s.endpoint(EndpointUserinfo, s.userinfo))
	if p.endSession != "" {
		mux.Handle("GET "+p.endSession, s.endpoint(EndpointEndSession, s.endSession))
		mux.Handle("POST "+p.endSession, s.endpoint(EndpointEndSession, s.endSession))
	}
	return mux
}

// endpoint counts the requests of ep and applies its Delay and Fail
// faults before h.
func (s *Server) endpoint(ep Endpoint, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[ep]++
		delay, status := s.faults.Delay[ep], s.faults.Fail[ep]
		s.mu.Unlock()
		wait(r, delay)
		if status != 0 {
			oauthError(w, status, "server_error", "the fake provider fails this endpoint ("+string(ep)+")")
			return
		}
		h(w, r)
	})
}

// discovery serves the OpenID Provider metadata.
func (s *Server) discovery(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	f := s.faults.clone()
	alg := s.keys[len(s.keys)-1].alg
	s.mu.Unlock()
	issuer := s.issuer
	if f.DiscoveryIssuer != "" {
		issuer = f.DiscoveryIssuer
	}
	scopes := []string{"openid", "profile", "email", "offline_access"}
	claims := []string{"iss", "sub", "aud", "exp", "iat", "auth_time", "nonce", "acr", "amr", "azp", "at_hash", "name", "email", "email_verified"}
	subjectTypes := []string{"public"}
	switch s.opts.Preset {
	case Entra:
		claims = append(claims, "tid", "oid", "preferred_username", "ver", "groups", "roles")
		subjectTypes = []string{"pairwise"}
	case Google:
		claims = append(claims, "hd", "picture")
	case GitLab:
		claims = append(claims, "nickname", "preferred_username", "groups", "groups_direct")
	case Okta:
		scopes = append(scopes, "groups")
		claims = append(claims, "preferred_username", "groups", "ver")
	default:
		claims = append(claims, "preferred_username", "groups")
	}
	doc := map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                s.url + s.paths.authorize,
		"token_endpoint":                        s.url + s.paths.token,
		"userinfo_endpoint":                     s.url + s.paths.userinfo,
		"jwks_uri":                              s.url + s.paths.keys,
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query"},
		"grant_types_supported":                 []string{"authorization_code"},
		"subject_types_supported":               subjectTypes,
		"id_token_signing_alg_values_supported": []string{alg},
		"scopes_supported":                      scopes,
		"claims_supported":                      claims,
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"code_challenge_methods_supported":      []string{"S256"},
	}
	if s.paths.endSession != "" {
		doc["end_session_endpoint"] = s.url + s.paths.endSession
	}
	if s.opts.ISSParameter {
		doc["authorization_response_iss_parameter_supported"] = true
	}
	if f.CodeChallengeMethods != nil {
		doc["code_challenge_methods_supported"] = f.CodeChallengeMethods
	}
	if f.OmitCodeChallengeMethods {
		delete(doc, "code_challenge_methods_supported")
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	writeJSON(w, http.StatusOK, doc)
}

// jwks serves the published keys.
func (s *Server) jwks(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	keys := make([]map[string]any, len(s.keys))
	for i, k := range s.keys {
		keys[i] = k.published()
	}
	s.mu.Unlock()
	w.Header().Set("Cache-Control", "public, max-age=3600")
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

// authorize serves the authorization endpoint: it validates the request,
// then approves it at once (AutoApprove) or shows the picker page.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	s.authReqs = append(s.authReqs, cloneValues(q))
	s.mu.Unlock()

	if q.Get("client_id") != s.opts.ClientID {
		renderMessage(w, http.StatusBadRequest, "Unknown client", "The client_id is not one this provider knows.")
		return
	}
	redirectURI := q.Get("redirect_uri")
	if !s.redirectAllowed(redirectURI, s.opts.RedirectURIs) {
		renderMessage(w, http.StatusBadRequest, "Unknown redirect URI", "The redirect_uri is not registered for this client.")
		return
	}
	state := q.Get("state")
	fail := func(code, desc string) { s.redirectError(w, r, redirectURI, state, code, desc) }

	scopes := strings.Fields(q.Get("scope"))
	switch {
	case q.Get("response_type") != "code":
		fail("unsupported_response_type", "only the authorization code flow (response_type=code) is supported")
		return
	case q.Get("response_mode") != "" && q.Get("response_mode") != "query":
		fail("invalid_request", "only response_mode=query is supported")
		return
	case !slices.Contains(scopes, "openid"):
		fail("invalid_scope", "the openid scope is required")
		return
	}
	challenge := q.Get("code_challenge")
	switch {
	case challenge == "" && !s.opts.PKCEOptional:
		fail("invalid_request", "code_challenge is required")
		return
	case challenge != "" && q.Get("code_challenge_method") != "S256":
		fail("invalid_request", "code_challenge_method must be S256")
		return
	case challenge != "" && (len(challenge) != 43 || strings.Trim(challenge, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != ""):
		fail("invalid_request", "code_challenge is not a base64url SHA-256")
		return
	}

	s.mu.Lock()
	authErr, auto := s.faults.AuthorizeError, s.autoApprove
	s.mu.Unlock()
	if authErr != "" {
		fail(authErr, "the fake provider refuses this request")
		return
	}
	req := &authRequest{
		redirectURI: redirectURI,
		state:       state,
		nonce:       q.Get("nonce"),
		scopes:      scopes,
		challenge:   challenge,
		created:     s.now(),
	}
	if auto != "" {
		s.issueCode(w, r, req, auto)
		return
	}
	if slices.Contains(strings.Fields(q.Get("prompt")), "none") {
		fail("login_required", "nobody is signed in at the fake provider")
		return
	}

	id := randomToken("")
	s.mu.Lock()
	s.expire()
	s.pending[id] = req
	people := make([]pickerPerson, len(s.identities))
	for i, idn := range s.identities {
		people[i] = pickerPerson{Name: idn.Name, Detail: detail(idn)}
	}
	s.mu.Unlock()
	renderPicker(w, pickerData{
		Title:   s.opts.Name,
		Client:  s.opts.ClientID,
		Scope:   strings.Join(scopes, " "),
		Action:  s.paths.authorize,
		Request: id,
		People:  people,
	})
}

// detail describes an identity on the picker page.
func detail(id Identity) string {
	var parts []string
	for _, p := range []string{id.DisplayName, id.Email} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(id.Groups) > 0 {
		g := id.Groups
		if len(g) > 5 {
			g = append(slices.Clone(g[:5]), fmt.Sprintf("and %d more", len(id.Groups)-5))
		}
		parts = append(parts, "groups: "+strings.Join(g, ", "))
	}
	return strings.Join(parts, " · ")
}

// expire drops picker requests older than a code's lifetime, and
// expired codes and tokens, so that a dev server's fake does not grow; the
// caller holds mu.
func (s *Server) expire() {
	now := s.now()
	cut := now.Add(-CodeLifetime)
	for id, req := range s.pending {
		if req.created.Before(cut) {
			delete(s.pending, id)
		}
	}
	for code, g := range s.codes {
		if now.After(g.expires) {
			delete(s.codes, code)
		}
	}
	for tok, g := range s.tokens {
		if now.After(g.expires) {
			delete(s.tokens, tok)
		}
	}
}

// approve serves the picker page's form.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		renderMessage(w, http.StatusBadRequest, "Bad request", "The form could not be read.")
		return
	}
	s.mu.Lock()
	s.expire()
	req, ok := s.pending[r.PostForm.Get("request")]
	delete(s.pending, r.PostForm.Get("request"))
	s.mu.Unlock()
	if !ok {
		renderMessage(w, http.StatusBadRequest, "Sign-in expired", "This sign-in is unknown or older than 10 minutes. Start again from the application.")
		return
	}
	if r.PostForm.Get("cancel") != "" {
		s.redirectError(w, r, req.redirectURI, req.state, "access_denied", "the person cancelled the sign-in")
		return
	}
	s.issueCode(w, r, req, r.PostForm.Get("user"))
}

// issueCode approves req as the identity name and redirects back with a
// code.
func (s *Server) issueCode(w http.ResponseWriter, r *http.Request, req *authRequest, name string) {
	s.mu.Lock()
	s.expire()
	id, ok := s.identity(name)
	if !ok {
		s.mu.Unlock()
		renderMessage(w, http.StatusBadRequest, "Unknown person", "Nobody of that name can sign in at this provider.")
		return
	}
	now := s.now()
	code := randomToken(s.opts.TokenPrefix)
	s.codes[code] = &grant{authRequest: *req, identity: id.clone(), authTime: now.Add(-id.AuthAge), expires: now.Add(CodeLifetime)}
	s.issued = append(s.issued, code)
	f := s.faults
	s.mu.Unlock()

	params := url.Values{"code": {code}}
	if req.state != "" {
		params.Set("state", req.state)
	}
	switch {
	case f.ISS != "":
		params.Set("iss", f.ISS)
	case s.opts.ISSParameter && !f.OmitISS:
		params.Set("iss", s.issuer)
	}
	redirect(w, r, req.redirectURI, params)
}

// redirectError redirects back with an OAuth error.
func (s *Server) redirectError(w http.ResponseWriter, r *http.Request, redirectURI, state, code, desc string) {
	params := url.Values{"error": {code}, "error_description": {desc}}
	if state != "" {
		params.Set("state", state)
	}
	s.mu.Lock()
	f := s.faults
	s.mu.Unlock()
	switch {
	case f.ISS != "":
		params.Set("iss", f.ISS)
	case s.opts.ISSParameter && !f.OmitISS:
		params.Set("iss", s.issuer)
	}
	redirect(w, r, redirectURI, params)
}

// redirectAllowed says whether uri may be redirected to: an absolute URI,
// and one of registered when there are any.
func (s *Server) redirectAllowed(uri string, registered []string) bool {
	u, err := url.Parse(uri)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Fragment != "" {
		return false
	}
	return len(registered) == 0 || slices.Contains(registered, uri)
}

// redirect sends the browser to uri with params added to its query.
func redirect(w http.ResponseWriter, r *http.Request, uri string, params url.Values) {
	u, err := url.Parse(uri)
	if err != nil {
		renderMessage(w, http.StatusBadRequest, "Bad redirect URI", "The redirect URI could not be read.")
		return
	}
	q := u.Query()
	for k, vs := range params {
		q[k] = vs
	}
	u.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// token serves the token endpoint: the authorization code grant.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the form could not be read")
		return
	}
	form := r.PostForm
	clientID, secret, basic := r.BasicAuth()
	if basic {
		// RFC 6749 2.3.1: both are form-encoded in the header.
		if v, err := url.QueryUnescape(clientID); err == nil {
			clientID = v
		}
		if v, err := url.QueryUnescape(secret); err == nil {
			secret = v
		}
	} else {
		clientID, secret = form.Get("client_id"), form.Get("client_secret")
	}
	if subtle.ConstantTimeCompare([]byte(clientID), []byte(s.opts.ClientID)) != 1 ||
		subtle.ConstantTimeCompare([]byte(secret), []byte(s.opts.ClientSecret)) != 1 {
		if basic {
			w.Header().Set("WWW-Authenticate", `Basic realm="oidctest"`)
		}
		oauthError(w, http.StatusUnauthorized, "invalid_client", "the client ID or secret is wrong")
		return
	}
	if form.Get("grant_type") != "authorization_code" {
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code is supported")
		return
	}

	s.mu.Lock()
	f := s.faults.clone()
	code := form.Get("code")
	g, ok := s.codes[code]
	delete(s.codes, code) // a code is redeemed once, right or wrong
	s.mu.Unlock()

	if f.TokenError != "" {
		status := http.StatusBadRequest
		switch f.TokenError {
		case "invalid_client":
			status = http.StatusUnauthorized
		case "server_error":
			status = http.StatusInternalServerError
		case "temporarily_unavailable":
			status = http.StatusServiceUnavailable
		}
		oauthError(w, status, f.TokenError, "the fake provider refuses this request")
		return
	}
	switch {
	case !ok || s.now().After(g.expires):
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the code is unknown, used or expired")
		return
	case form.Get("redirect_uri") != g.redirectURI:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri differs from the authorization request's")
		return
	case g.challenge != "" && !pkceMatches(form.Get("code_verifier"), g.challenge):
		oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match code_challenge")
		return
	}

	at := randomToken(s.opts.TokenPrefix)
	s.mu.Lock()
	g.expires = s.now().Add(TokenLifetime)
	s.tokens[at] = g
	s.issued = append(s.issued, at)
	var idToken string
	var err error
	if !f.OmitIDToken {
		idToken, err = s.mintIDToken(g, at, f)
		if err == nil {
			s.issued = append(s.issued, idToken)
		}
	}
	s.mu.Unlock()
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "minting the ID token failed")
		return
	}
	resp := map[string]any{
		"access_token": at,
		"token_type":   "Bearer",
		"expires_in":   int(TokenLifetime / time.Second),
		"scope":        strings.Join(g.scopes, " "),
	}
	if idToken != "" {
		resp["id_token"] = idToken
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, resp)
}

// pkceMatches checks a verifier against an S256 challenge.
func pkceMatches(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(b64(sum[:])), []byte(challenge)) == 1
}

// userinfo serves the userinfo endpoint for a bearer access token.
func (s *Server) userinfo(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	scheme, tok, _ := strings.Cut(auth, " ")
	if !strings.EqualFold(scheme, "Bearer") || tok == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="oidctest"`)
		oauthError(w, http.StatusUnauthorized, "invalid_request", "a bearer access token is required")
		return
	}
	s.mu.Lock()
	g, ok := s.tokens[tok]
	f := s.faults.clone()
	s.mu.Unlock()
	if !ok || s.now().After(g.expires) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="oidctest", error="invalid_token"`)
		oauthError(w, http.StatusUnauthorized, "invalid_token", "the access token is unknown or expired")
		return
	}
	c := s.identityClaims(g, true)
	c["sub"] = g.identity.Subject
	merge(c, g.identity.Claims)
	if f.UserinfoSubject != "" {
		c["sub"] = f.UserinfoSubject
	}
	merge(c, f.UserinfoClaims)
	writeJSON(w, http.StatusOK, c)
}

// endSession serves RP-initiated logout: it records the request and
// redirects to post_logout_redirect_uri, or shows that the person is
// signed out.
func (s *Server) endSession(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		renderMessage(w, http.StatusBadRequest, "Bad request", "The request could not be read.")
		return
	}
	s.mu.Lock()
	s.logouts = append(s.logouts, cloneValues(r.Form))
	s.mu.Unlock()
	if c := r.Form.Get("client_id"); c != "" && c != s.opts.ClientID {
		renderMessage(w, http.StatusBadRequest, "Unknown client", "The client_id is not one this provider knows.")
		return
	}
	uri := r.Form.Get("post_logout_redirect_uri")
	if uri == "" {
		renderMessage(w, http.StatusOK, "Signed out", "You are signed out of the fake provider.")
		return
	}
	if !s.redirectAllowed(uri, s.opts.PostLogoutRedirectURIs) {
		renderMessage(w, http.StatusBadRequest, "Unknown redirect URI", "The post_logout_redirect_uri is not registered for this client.")
		return
	}
	params := url.Values{}
	if st := r.Form.Get("state"); st != "" {
		params.Set("state", st)
	}
	redirect(w, r, uri, params)
}

// oauthError answers with an OAuth error body.
func oauthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

// writeJSON answers with v as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// randomToken is prefix and 32 random bytes in base64url.
func randomToken(prefix string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return prefix + b64(b)
}

// cloneValues copies url.Values.
func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vs := range v {
		out[k] = slices.Clone(vs)
	}
	return out
}
