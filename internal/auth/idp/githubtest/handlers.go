// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package githubtest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// docsURL is where GitHub's error answers point.
const docsURL = "https://docs.github.com/rest"

// Scopes that let a token read an endpoint, as X-Accepted-OAuth-Scopes
// names them.
var (
	scopesEmails     = []string{"user", "user:email"}
	scopesMembership = []string{"admin:org", "read:org", "write:org"}
	scopesTeams      = []string{"admin:org", "read:org", "repo", "user", "write:org"}
)

// webRoutes adds the OAuth endpoints of the web host.
func (s *Server) webRoutes(mux *http.ServeMux) {
	mux.Handle("GET /login/oauth/authorize", s.endpoint(EndpointAuthorize, s.authorize))
	mux.Handle("POST /login/oauth/authorize", s.endpoint(EndpointAuthorize, s.approve))
	mux.Handle("POST /login/oauth/access_token", s.endpoint(EndpointToken, s.token))
}

// apiRoutes adds the REST API's endpoints below prefix.
func (s *Server) apiRoutes(mux *http.ServeMux, prefix string) {
	mux.Handle("GET "+prefix+"/user", s.endpoint(EndpointUser, s.authed(nil, s.getUser)))
	mux.Handle("GET "+prefix+"/user/emails", s.endpoint(EndpointEmails, s.authed(scopesEmails, s.getEmails)))
	mux.Handle("GET "+prefix+"/user/memberships/orgs/{org}", s.endpoint(EndpointMembership, s.authed(scopesMembership, s.getMembership)))
	mux.Handle("GET "+prefix+"/user/teams", s.endpoint(EndpointTeams, s.authed(scopesTeams, s.getTeams)))
	mux.Handle("DELETE "+prefix+"/applications/{client_id}/token", s.endpoint(EndpointRevoke, s.revoke))
}

// endpoint counts and records the requests of ep and applies its Delay
// and Fail faults before h.
func (s *Server) endpoint(ep Endpoint, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[ep]++
		if ep != EndpointAuthorize && ep != EndpointToken {
			s.requests[ep] = append(s.requests[ep], cloneValues(r.URL.Query()))
		}
		delay, status := s.faults.Delay[ep], s.faults.Fail[ep]
		s.requestID++
		id := s.requestID
		s.mu.Unlock()
		w.Header().Set("X-GitHub-Request-Id", fmt.Sprintf("FAKE:%04X:%06X", id%0x10000, id))
		wait(r, delay)
		if status != 0 {
			apiError(w, status, http.StatusText(status))
			return
		}
		h(w, r)
	})
}

// authorize serves GET /login/oauth/authorize: it validates the request,
// then approves it at once (AutoApprove) or shows the picker page.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	s.authReqs = append(s.authReqs, cloneValues(q))
	f, auto := s.faults.clone(), s.autoApprove
	s.mu.Unlock()

	if q.Get("client_id") != s.opts.ClientID {
		renderMessage(w, http.StatusNotFound, "Not Found", "No OAuth App has this client_id.")
		return
	}
	state := q.Get("state")
	redirectURI := q.Get("redirect_uri")
	switch {
	case redirectURI == "" && len(s.opts.RedirectURIs) > 0:
		redirectURI = s.opts.RedirectURIs[0]
	case redirectURI == "":
		renderMessage(w, http.StatusBadRequest, "Redirect URI missing", "The request has no redirect_uri and the app has no callback URL.")
		return
	case !absolute(redirectURI):
		renderMessage(w, http.StatusBadRequest, "Bad redirect URI", "The redirect_uri is not an absolute URL.")
		return
	case len(s.opts.RedirectURIs) > 0 && !slices.Contains(s.opts.RedirectURIs, redirectURI):
		s.redirectError(w, r, s.opts.RedirectURIs[0], state, "redirect_uri_mismatch", "The redirect_uri MUST match the registered callback URL for this application.")
		return
	}
	fail := func(code, desc string) { s.redirectError(w, r, redirectURI, state, code, desc) }

	challenge := q.Get("code_challenge")
	if f.IgnorePKCE {
		challenge = ""
	} else {
		switch {
		case challenge == "" && !s.opts.PKCEOptional:
			fail("invalid_request", "code_challenge is required by this fake")
			return
		case challenge != "" && q.Get("code_challenge_method") != "S256":
			fail("invalid_request", "code_challenge_method must be S256; plain is not supported")
			return
		case challenge != "" && len(challenge) != 43:
			fail("invalid_request", "code_challenge must be a 43 character SHA-256 hash")
			return
		}
	}
	if f.AuthorizeError != "" {
		fail(f.AuthorizeError, "The user has denied your application access.")
		return
	}
	req := &authRequest{
		redirectURI: redirectURI,
		state:       state,
		scopes:      parseScopes(q.Get("scope")),
		challenge:   challenge,
		created:     s.now(),
	}
	if auto != "" {
		s.issueCode(w, r, req, auto)
		return
	}

	id := randomString(32)
	s.mu.Lock()
	s.expire()
	s.pending[id] = req
	people := make([]pickerPerson, len(s.users))
	for i, u := range s.users {
		people[i] = pickerPerson{Name: u.Login, Detail: detail(u)}
	}
	s.mu.Unlock()
	renderPicker(w, pickerData{
		Title:   s.opts.Name,
		Client:  s.opts.ClientID,
		Scope:   strings.Join(req.scopes, " "),
		Action:  "/login/oauth/authorize",
		Request: id,
		People:  people,
	})
}

// detail describes an account on the picker page.
func detail(u User) string {
	var parts []string
	if u.Name != "" {
		parts = append(parts, u.Name)
	}
	orgs := make([]string, 0, len(u.Orgs))
	for org, state := range u.Orgs {
		if state == Active {
			orgs = append(orgs, org)
		} else {
			orgs = append(orgs, org+" ("+state+")")
		}
	}
	slices.Sort(orgs)
	if len(orgs) > 0 {
		parts = append(parts, "organizations: "+strings.Join(orgs, ", "))
	}
	if n := len(u.Teams); n > 0 {
		t := u.Teams
		if n > 5 {
			t = append(slices.Clone(t[:5]), fmt.Sprintf("and %d more", n-5))
		}
		parts = append(parts, "teams: "+strings.Join(t, ", "))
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
		s.redirectError(w, r, req.redirectURI, req.state, "access_denied", "The user has denied your application access.")
		return
	}
	s.issueCode(w, r, req, r.PostForm.Get("user"))
}

// issueCode approves req as the account login and redirects back with a
// code.
func (s *Server) issueCode(w http.ResponseWriter, r *http.Request, req *authRequest, login string) {
	s.mu.Lock()
	s.expire()
	u, ok := s.user(login)
	if !ok {
		s.mu.Unlock()
		renderMessage(w, http.StatusBadRequest, "Unknown account", "No account of that login can sign in at this fake.")
		return
	}
	code := randomCode(s.opts.TokenPrefix)
	s.codes[code] = &grant{authRequest: *req, login: u.Login, expires: s.now().Add(CodeLifetime)}
	s.issued = append(s.issued, code)
	s.mu.Unlock()
	params := url.Values{"code": {code}}
	if req.state != "" {
		params.Set("state", req.state)
	}
	redirect(w, r, req.redirectURI, params)
}

// redirectError redirects back with an OAuth error.
func (s *Server) redirectError(w http.ResponseWriter, r *http.Request, redirectURI, state, code, desc string) {
	params := url.Values{
		"error":             {code},
		"error_description": {desc},
		"error_uri":         {"https://docs.github.com/apps/managing-oauth-apps/troubleshooting-authorization-request-errors/#" + strings.ReplaceAll(code, "_", "-")},
	}
	if state != "" {
		params.Set("state", state)
	}
	redirect(w, r, redirectURI, params)
}

// absolute says whether uri is an absolute URL without a fragment.
func absolute(uri string) bool {
	u, err := url.Parse(uri)
	return err == nil && u.IsAbs() && u.Host != "" && u.Fragment == ""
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

// token serves POST /login/oauth/access_token. GitHub answers errors with
// status 200 and the error in the body, form-encoded unless the client
// accepts JSON.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenAnswer(w, r, map[string]string{"error": "invalid_request", "error_description": "The form could not be read."})
		return
	}
	form := r.PostForm
	fail := func(code, desc string) {
		tokenAnswer(w, r, map[string]string{
			"error":             code,
			"error_description": desc,
			"error_uri":         "https://docs.github.com/apps/managing-oauth-apps/troubleshooting-oauth-app-access-token-request-errors/#" + strings.ReplaceAll(code, "_", "-"),
		})
	}
	clientID, secret, basic := r.BasicAuth()
	if basic {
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
		fail("incorrect_client_credentials", "The client_id and/or client_secret passed are incorrect.")
		return
	}

	s.mu.Lock()
	f := s.faults.clone()
	code := form.Get("code")
	g, ok := s.codes[code]
	delete(s.codes, code) // a code is redeemed once, right or wrong
	s.mu.Unlock()

	if f.TokenError != "" {
		fail(f.TokenError, "The fake refuses this request.")
		return
	}
	switch {
	case !ok || s.now().After(g.expires):
		fail("bad_verification_code", "The code passed is incorrect or expired.")
		return
	case form.Get("redirect_uri") != "" && form.Get("redirect_uri") != g.redirectURI:
		fail("redirect_uri_mismatch", "The redirect_uri MUST match the registered callback URL for this application.")
		return
	case g.challenge != "" && !f.IgnorePKCE && !pkceMatches(form.Get("code_verifier"), g.challenge):
		fail("bad_verification_code", "The code_verifier does not match the code_challenge.")
		return
	}

	tok := randomCode(s.opts.TokenPrefix)
	s.mu.Lock()
	g.expires = s.now().Add(TokenLifetime)
	s.tokens[tok] = g
	s.issued = append(s.issued, tok)
	s.mu.Unlock()
	tokenAnswer(w, r, map[string]string{
		"access_token": tok,
		"scope":        strings.Join(g.scopes, ","),
		"token_type":   "bearer",
	})
}

// tokenAnswer writes a token endpoint answer with status 200: JSON when
// the client accepts it, else form-encoded.
func tokenAnswer(w http.ResponseWriter, r *http.Request, values map[string]string) {
	w.Header().Set("Cache-Control", "no-store")
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(values)
		return
	}
	form := url.Values{}
	for k, v := range values {
		form.Set(k, v)
	}
	w.Header().Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, form.Encode())
}

// pkceMatches checks a verifier against an S256 challenge.
func pkceMatches(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// apiHandler serves a REST API request of the account u with the token's
// grant g.
type apiHandler func(w http.ResponseWriter, r *http.Request, g *grant, u User)

// authed authenticates a REST API request with its token, counts it against
// the rate limit, sets GitHub's headers and checks that the token has one
// of scopes (nil: any token).
func (s *Server) authed(scopes []string, h apiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-GitHub-Media-Type", "github.v3; format=json")
		if s.opts.Layout == LayoutServer {
			hd.Set("X-GitHub-Enterprise-Version", EnterpriseVersion)
		}
		if v := r.Header.Get("X-GitHub-Api-Version"); v != "" {
			hd.Set("X-GitHub-Api-Version-Selected", v)
		}
		scheme, tok, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if tok == "" || !strings.EqualFold(scheme, "Bearer") && !strings.EqualFold(scheme, "token") {
			apiError(w, http.StatusUnauthorized, "Requires authentication")
			return
		}
		s.mu.Lock()
		now := s.now()
		g, ok := s.tokens[tok]
		var u User
		if ok {
			u, ok = s.user(g.login)
		}
		if !ok || g.revoked || now.After(g.expires) {
			s.mu.Unlock()
			apiError(w, http.StatusUnauthorized, "Bad credentials")
			return
		}
		g.uses++
		uses := g.uses
		limit := s.faults.RateLimit
		u = u.clone()
		s.mu.Unlock()

		reset := now.Truncate(time.Hour).Add(time.Hour)
		remaining := max(RateLimit-uses, 0)
		if limit == RateLimitPrimary || uses > RateLimit {
			remaining = 0
		}
		hd.Set("X-OAuth-Scopes", strings.Join(g.scopes, ", "))
		hd.Set("X-Accepted-OAuth-Scopes", strings.Join(scopes, ", "))
		hd.Set("X-RateLimit-Limit", strconv.Itoa(RateLimit))
		hd.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
		hd.Set("X-RateLimit-Used", strconv.Itoa(min(uses, RateLimit)))
		hd.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		hd.Set("X-RateLimit-Resource", "core")
		switch {
		case limit == RateLimitSecondary:
			hd.Set("Retry-After", "60")
			apiError(w, http.StatusForbidden, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.")
			return
		case remaining == 0:
			apiError(w, http.StatusForbidden, fmt.Sprintf("API rate limit exceeded for user ID %d.", u.ID))
			return
		}
		if scopes != nil && !slices.ContainsFunc(g.scopes, func(sc string) bool { return slices.Contains(scopes, sc) }) {
			// GitHub hides what a token may not read.
			apiError(w, http.StatusNotFound, "Not Found")
			return
		}
		h(w, r, g, u)
	}
}

// getUser serves GET /user.
func (s *Server) getUser(w http.ResponseWriter, _ *http.Request, _ *grant, u User) {
	writeJSON(w, http.StatusOK, s.userJSON(u, true))
}

// userJSON is an account as the API shows it; full adds the profile.
func (s *Server) userJSON(u User, full bool) map[string]any {
	j := map[string]any{
		"login":               u.Login,
		"id":                  u.ID,
		"node_id":             nodeID("U_", u.ID),
		"avatar_url":          s.url + "/avatars/u/" + strconv.FormatInt(u.ID, 10),
		"gravatar_id":         "",
		"url":                 s.apiURL + "/users/" + u.Login,
		"html_url":            s.url + "/" + u.Login,
		"organizations_url":   s.apiURL + "/users/" + u.Login + "/orgs",
		"type":                "User",
		"user_view_type":      "public",
		"site_admin":          false,
		"followers_url":       s.apiURL + "/users/" + u.Login + "/followers",
		"subscriptions_url":   s.apiURL + "/users/" + u.Login + "/subscriptions",
		"repos_url":           s.apiURL + "/users/" + u.Login + "/repos",
		"received_events_url": s.apiURL + "/users/" + u.Login + "/received_events",
	}
	if !full {
		return j
	}
	j["name"] = nullable(u.Name)
	j["email"] = nullable(u.Email)
	j["company"] = nil
	j["blog"] = ""
	j["location"] = nil
	j["hireable"] = nil
	j["bio"] = nil
	j["twitter_username"] = nil
	j["notification_email"] = nullable(u.Email)
	j["public_repos"] = 0
	j["public_gists"] = 0
	j["followers"] = 0
	j["following"] = 0
	j["created_at"] = "2020-01-01T00:00:00Z"
	j["updated_at"] = "2026-01-01T00:00:00Z"
	return j
}

// getEmails serves GET /user/emails.
func (s *Server) getEmails(w http.ResponseWriter, _ *http.Request, _ *grant, u User) {
	out := make([]map[string]any, len(u.Emails))
	for i, e := range u.Emails {
		out[i] = map[string]any{"email": e.Email, "primary": e.Primary, "verified": e.Verified, "visibility": nullable(e.Visibility)}
	}
	writeJSON(w, http.StatusOK, out)
}

// getMembership serves GET /user/memberships/orgs/{org}: 404 when the
// account is not a member, 403 when the organization restricts OAuth Apps
// or enforces SAML single sign-on.
func (s *Server) getMembership(w http.ResponseWriter, r *http.Request, _ *grant, u User) {
	s.mu.Lock()
	o, ok := s.org(r.PathValue("org"))
	s.mu.Unlock()
	state := ""
	if ok {
		for login, st := range u.Orgs {
			if strings.EqualFold(login, o.Login) {
				state = st
			}
		}
	}
	switch {
	case state == "":
		apiError(w, http.StatusNotFound, "Not Found")
	case o.Restricted:
		apiError(w, http.StatusForbidden, "Although you appear to have the correct authorization credentials, the `"+o.Login+"` organization has enabled OAuth App access restrictions, meaning that data access to third-parties is limited. For more information on these restrictions, including how to enable this app, visit https://docs.github.com/articles/restricting-access-to-your-organization-s-data/")
	case o.SAML:
		w.Header().Set("X-GitHub-SSO", "required; url="+s.url+"/orgs/"+o.Login+"/sso?authorization_request="+randomString(20))
		apiError(w, http.StatusForbidden, "Resource protected by organization SAML enforcement. You must grant your OAuth token access to this organization.")
	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"url":              s.apiURL + "/orgs/" + o.Login + "/memberships/" + u.Login,
			"state":            state,
			"role":             "member",
			"organization_url": s.apiURL + "/orgs/" + o.Login,
			"organization":     s.orgJSON(o),
			"user":             s.userJSON(u, false),
		})
	}
}

// orgJSON is an organization as the API shows it in other objects.
func (s *Server) orgJSON(o Org) map[string]any {
	return map[string]any{
		"login":       o.Login,
		"id":          o.ID,
		"node_id":     nodeID("O_", o.ID),
		"url":         s.apiURL + "/orgs/" + o.Login,
		"repos_url":   s.apiURL + "/orgs/" + o.Login + "/repos",
		"members_url": s.apiURL + "/orgs/" + o.Login + "/members{/member}",
		"avatar_url":  s.url + "/avatars/o/" + strconv.FormatInt(o.ID, 10),
		"description": "",
	}
}

// getTeams serves GET /user/teams: the account's teams in organizations
// where it is an active member, without those of restricting
// organizations and those that enforce SAML single sign-on, a page at a
// time (per_page up to 100, default 30) with a Link header.
func (s *Server) getTeams(w http.ResponseWriter, r *http.Request, _ *grant, u User) {
	q := r.URL.Query()
	perPage, err := strconv.Atoi(q.Get("per_page"))
	if err != nil || perPage < 1 {
		perPage = 30
	}
	perPage = min(perPage, 100)
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}

	var teams []map[string]any
	var ssoOrgs []string
	s.mu.Lock()
	for _, ref := range u.Teams {
		orgLogin, slug, _ := strings.Cut(ref, "/")
		o, ok := s.org(orgLogin)
		if !ok || !activeIn(u, o.Login) || o.Restricted {
			continue
		}
		if o.SAML {
			if id := strconv.FormatInt(o.ID, 10); !slices.Contains(ssoOrgs, id) {
				ssoOrgs = append(ssoOrgs, id)
			}
			continue
		}
		t, ok := s.team(orgLogin, slug)
		if !ok {
			continue
		}
		teams = append(teams, s.teamJSON(t, o))
	}
	s.mu.Unlock()
	if len(ssoOrgs) > 0 {
		w.Header().Set("X-GitHub-SSO", "partial-results; organizations="+strings.Join(ssoOrgs, ","))
	}

	last := max((len(teams)+perPage-1)/perPage, 1)
	link := func(p int, rel string) string {
		return fmt.Sprintf(`<%s/user/teams?per_page=%d&page=%d>; rel="%s"`, s.apiURL, perPage, p, rel)
	}
	var links []string
	if page > 1 {
		links = append(links, link(page-1, "prev"))
	}
	if page < last {
		links = append(links, link(page+1, "next"), link(last, "last"))
	}
	if page > 1 {
		links = append(links, link(1, "first"))
	}
	if len(links) > 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
	from := min((page-1)*perPage, len(teams))
	to := min(from+perPage, len(teams))
	out := teams[from:to]
	if out == nil {
		out = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, out)
}

// activeIn says whether u is an active member of the organization.
func activeIn(u User, org string) bool {
	for login, st := range u.Orgs {
		if strings.EqualFold(login, org) && st == Active {
			return true
		}
	}
	return false
}

// teamJSON is a team of GET /user/teams; the caller holds mu.
func (s *Server) teamJSON(t Team, o Org) map[string]any {
	j := map[string]any{
		"id":                   t.ID,
		"node_id":              nodeID("T_", t.ID),
		"url":                  s.apiURL + "/teams/" + strconv.FormatInt(t.ID, 10),
		"html_url":             s.url + "/orgs/" + o.Login + "/teams/" + t.Slug,
		"name":                 t.Name,
		"slug":                 t.Slug,
		"description":          "",
		"privacy":              "closed",
		"notification_setting": "notifications_enabled",
		"permission":           "pull",
		"members_url":          s.apiURL + "/teams/" + strconv.FormatInt(t.ID, 10) + "/members{/member}",
		"repositories_url":     s.apiURL + "/teams/" + strconv.FormatInt(t.ID, 10) + "/repos",
		"parent":               nil,
		"members_count":        1,
		"repos_count":          0,
		"created_at":           "2020-01-01T00:00:00Z",
		"updated_at":           "2026-01-01T00:00:00Z",
		"organization":         s.orgJSON(o),
	}
	if t.Parent != "" {
		if p, ok := s.team(t.Org, t.Parent); ok {
			j["parent"] = map[string]any{"id": p.ID, "node_id": nodeID("T_", p.ID), "name": p.Name, "slug": p.Slug}
		}
	}
	return j
}

// revoke serves DELETE /applications/{client_id}/token: the app, with its
// client ID and secret as basic authentication, revokes a token.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	id, secret, ok := r.BasicAuth()
	if !ok || r.PathValue("client_id") != s.opts.ClientID || id != s.opts.ClientID {
		apiError(w, http.StatusNotFound, "Not Found")
		return
	}
	if subtle.ConstantTimeCompare([]byte(secret), []byte(s.opts.ClientSecret)) != 1 {
		apiError(w, http.StatusUnauthorized, "Bad credentials")
		return
	}
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil || body.AccessToken == "" {
		apiError(w, http.StatusUnprocessableEntity, "Invalid request.\n\n\"access_token\" wasn't supplied.")
		return
	}
	s.mu.Lock()
	status := s.faults.RevokeStatus
	g, found := s.tokens[body.AccessToken]
	if found && status == 0 {
		g.revoked = true
	}
	s.mu.Unlock()
	switch {
	case status != 0:
		apiError(w, status, http.StatusText(status))
	case !found:
		apiError(w, http.StatusNotFound, "Not Found")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// apiError answers with GitHub's error body.
func apiError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"message": message, "documentation_url": docsURL, "status": strconv.Itoa(status)})
}

// writeJSON answers with v as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// parseScopes splits a scope parameter at spaces and commas, as GitHub
// does, without repeats.
func parseScopes(s string) []string {
	var out []string
	for _, sc := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' }) {
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	return out
}

// nullable is s, or nil (JSON null) when empty.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nodeID is a GraphQL node ID of the kind's prefix.
func nodeID(prefix string, id int64) string {
	return prefix + base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

// alphanumerics are the characters of GitHub's tokens.
const alphanumerics = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// randomCode is prefix and 36 random alphanumerics, the form of GitHub's
// tokens.
func randomCode(prefix string) string { return prefix + randomString(36) }

// randomString is n random alphanumerics.
func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphanumerics[int(b[i])%len(alphanumerics)]
	}
	return string(b)
}
