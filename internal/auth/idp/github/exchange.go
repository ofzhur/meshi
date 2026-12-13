// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

// Exchange implements idp.Provider: it redeems the code with the PKCE
// verifier, reads the person, their email (with user:email), their
// memberships of the allowed organizations and, when needed, their teams,
// and revokes the token in the background (revokeLater). GitHub has no
// ID token; the nonce is not used.
//
// A GitHub that does not answer, answers 5xx or reports its rate limit
// is provider_unavailable; a refused token or another answer meshi
// cannot use is provider_error. A person who is no active member of an
// allowed organization, whose organization restricts OAuth Apps or
// enforces SAML single sign-on for the token, or who is in none of the
// allowed teams is restricted.
func (p *Provider) Exchange(ctx context.Context, code, verifier, _ string) (*idp.Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, idp.ExchangeTimeout)
	defer cancel()
	id := &idp.Identity{Provider: p.p.ID, Method: authz.MethodGitHub}

	tctx, tcancel := context.WithTimeout(context.WithValue(ctx, oauth2.HTTPClient, p.client), idp.TokenTimeout)
	tok, err := p.oauth2Config().Exchange(tctx, code, oauth2.VerifierOption(verifier))
	tcancel()
	if err != nil {
		return id, id.FailWith(idp.TokenError(err))
	}
	id.Pass("token", "the code was redeemed with the PKCE verifier")
	at := tok.AccessToken
	defer p.revokeLater(ctx, at)

	if e := p.readUser(ctx, id, at); e != nil {
		return id, e
	}
	if p.hasScope("user:email", "user") {
		p.readEmails(ctx, id, at)
	}
	orgs, orgErr := p.checkOrganizations(ctx, id, at)
	if orgErr != nil && orgErr.Code != authz.SignInRestricted {
		return id, orgErr
	}
	id.Groups = append(id.Groups, orgs...)
	if len(orgs) > 0 && (len(p.p.Teams) > 0 || p.readTeams == nil || p.readTeams()) {
		teams, e := p.readTeamsOf(ctx, id, at, orgs)
		if e != nil {
			return id, e
		}
		id.Groups = append(id.Groups, teams...)
	}

	finishErr := id.Finish(&p.p)
	if finishErr != nil && finishErr.Check == "subject" {
		return id, finishErr
	}
	restrictErr := idp.CheckRestrictions(&p.p, id)
	for _, e := range []*idp.Error{orgErr, finishErr, restrictErr} {
		if e != nil {
			return id, e
		}
	}
	return id, nil
}

// user is what meshi reads of GET /user.
type user struct {
	ID    int64   `json:"id"`
	Login string  `json:"login"`
	Name  *string `json:"name"`
	Email *string `json:"email"`
}

// readUser reads GET /user: the subject (the numeric ID), the login and
// the name, and the public email.
func (p *Provider) readUser(ctx context.Context, id *idp.Identity, at string) *idp.Error {
	a, e := p.get(ctx, at, p.api+"/user", "user")
	if e != nil {
		return id.FailWith(e)
	}
	if a.status != http.StatusOK {
		return id.FailWith(a.error("GET /user", "user"))
	}
	var u user
	if err := json.Unmarshal(a.body, &u); err != nil {
		return id.Fail(authz.SignInProviderError, "user", "GET /user's answer is not the JSON meshi expects")
	}
	if u.ID <= 0 {
		return id.Fail(authz.SignInInvalidToken, "subject", "GET /user names no user ID")
	}
	id.Subject = strconv.FormatInt(u.ID, 10)
	id.Username = u.Login
	id.DisplayName = u.Login
	id.ClaimNames = append(id.ClaimNames, "id", "login")
	if u.Name != nil && strings.TrimSpace(*u.Name) != "" {
		id.DisplayName = *u.Name
		id.ClaimNames = append(id.ClaimNames, "name")
	}
	if u.Email != nil && *u.Email != "" {
		id.Email = *u.Email
		id.ClaimNames = append(id.ClaimNames, "email")
	}
	id.Pass("user", fmt.Sprintf("user ID %d", u.ID))
	return nil
}

// readEmails reads GET /user/emails and takes the primary verified email,
// for display. A failure is a warning: the email is not needed.
func (p *Provider) readEmails(ctx context.Context, id *idp.Identity, at string) {
	a, e := p.get(ctx, at, p.api+"/user/emails", "emails")
	if e == nil && a.status != http.StatusOK {
		e = a.error("GET /user/emails", "emails")
	}
	if e != nil {
		id.Warn("the emails could not be read: %s", e.Message)
		return
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal(a.body, &emails); err != nil {
		id.Warn("GET /user/emails's answer is not the JSON meshi expects")
		return
	}
	for _, m := range emails {
		if m.Primary && m.Verified && m.Email != "" {
			id.Email, id.EmailVerified = m.Email, true
			return
		}
	}
	id.Email, id.EmailVerified = "", false
	id.Warn("GitHub lists no verified primary email")
}

// membership is what meshi reads of GET /user/memberships/orgs/{org}.
type membership struct {
	State        string `json:"state"`
	Organization struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"organization"`
}

// checkOrganizations reads the person's membership of each allowed
// organization. It returns the organizations of an active membership, as
// GitHub spells them, and records one check; the error is restricted
// when there is none, or provider_* when GitHub's answer ends the
// sign-in.
func (p *Provider) checkOrganizations(ctx context.Context, id *idp.Identity, at string) ([]string, *idp.Error) {
	var active, notes []string
	for _, org := range p.p.Organizations {
		a, e := p.get(ctx, at, p.api+"/user/memberships/orgs/"+url.PathEscape(org), "organizations")
		if e != nil {
			return nil, id.FailWith(e)
		}
		switch {
		case a.status == http.StatusOK:
			var m membership
			if err := json.Unmarshal(a.body, &m); err != nil {
				return nil, id.Fail(authz.SignInProviderError, "organizations", fmt.Sprintf("the membership of %s is not the JSON meshi expects", org))
			}
			login := m.Organization.Login
			if login == "" {
				login = org
			}
			if m.State == "active" {
				active = append(active, login)
				notes = append(notes, fmt.Sprintf("%s (ID %d): active", login, m.Organization.ID))
			} else {
				notes = append(notes, fmt.Sprintf("%s (ID %d): membership %s, not active", login, m.Organization.ID, idp.Clip(idp.Printable(m.State), 32)))
			}
		case a.status == http.StatusNotFound:
			notes = append(notes, org+": not a member")
		case a.status == http.StatusForbidden && !a.rateLimited():
			if a.header.Get("X-GitHub-SSO") != "" {
				notes = append(notes, org+": the organization enforces SAML single sign-on; authorize meshi's OAuth App for it at GitHub, then sign in again")
			} else {
				notes = append(notes, org+": the organization restricts OAuth Apps; an organization owner must approve meshi's OAuth App")
			}
		default:
			return nil, id.FailWith(a.error("the membership of "+org, "organizations"))
		}
	}
	detail := strings.Join(notes, "; ")
	if len(active) == 0 {
		return nil, id.Fail(authz.SignInRestricted, "organizations", "no active membership of an allowed organization: "+detail)
	}
	id.Pass("organizations", detail)
	return active, nil
}

// team is what meshi reads of an entry of GET /user/teams.
type team struct {
	Slug         string `json:"slug"`
	Organization struct {
		Login string `json:"login"`
	} `json:"organization"`
}

// readTeamsOf reads the person's teams, at most TeamsPages pages, and
// returns those of the organizations in orgs as "org/team-slug".
func (p *Provider) readTeamsOf(ctx context.Context, id *idp.Identity, at string, orgs []string) ([]string, *idp.Error) {
	var out []string
	next := fmt.Sprintf("%s/user/teams?per_page=%d", p.api, TeamsPerPage)
	pages, read := 0, 0
	for ; next != "" && pages < TeamsPages; pages++ {
		a, e := p.get(ctx, at, next, "teams")
		if e != nil {
			return nil, id.FailWith(e)
		}
		if a.status != http.StatusOK {
			return nil, id.FailWith(a.error("GET /user/teams", "teams"))
		}
		var page []team
		if err := json.Unmarshal(a.body, &page); err != nil {
			return nil, id.Fail(authz.SignInProviderError, "teams", "GET /user/teams's answer is not the JSON meshi expects")
		}
		read += len(page)
		for _, t := range page {
			if t.Slug != "" && idp.ContainsFold(orgs, t.Organization.Login) {
				out = append(out, t.Organization.Login+"/"+t.Slug)
			}
		}
		if strings.HasPrefix(a.header.Get("X-GitHub-SSO"), "partial-results") {
			id.Warn("GitHub left out the teams of organizations that enforce SAML single sign-on for this token")
		}
		next = nextLink(a.header.Get("Link"))
		if next != "" && !strings.HasPrefix(next, p.api+"/") {
			id.Warn("GitHub's next page of teams is on another host; meshi read no further")
			next = ""
		}
	}
	if next != "" {
		id.Warn("the person is in more than %d teams; meshi read the first %d", TeamsPages*TeamsPerPage, read)
	}
	return out, nil
}

// nextLink is the URL of rel="next" in a Link header; "" without one.
func nextLink(header string) string {
	for part := range strings.SplitSeq(header, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if !ok {
			continue
		}
		target = strings.TrimSpace(target)
		if !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
			continue
		}
		for param := range strings.SplitSeq(params, ";") {
			k, v, _ := strings.Cut(strings.TrimSpace(param), "=")
			if strings.EqualFold(strings.TrimSpace(k), "rel") && hasField(strings.Trim(strings.TrimSpace(v), `"`), "next") {
				return target[1 : len(target)-1]
			}
		}
	}
	return ""
}

// hasField says whether the space-separated list s holds f.
func hasField(s, f string) bool {
	for x := range strings.FieldsSeq(s) {
		if strings.EqualFold(x, f) {
			return true
		}
	}
	return false
}

// answer is an answer of GitHub's REST API.
type answer struct {
	status int
	header http.Header
	body   []byte
	now    time.Time
}

// get makes a GET request of the REST API with the access token. The
// error is set only when GitHub gave no answer meshi could read.
func (p *Provider) get(ctx context.Context, at, where, check string) (*answer, *idp.Error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, where, nil)
	if err != nil {
		return nil, &idp.Error{Code: authz.SignInProviderError, Check: check, Message: "the API URL is not a URL"}
	}
	req.Header.Set("Authorization", "Bearer "+at)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", APIVersion)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, &idp.Error{Code: authz.SignInProviderUnavailable, Check: check, Message: idp.TransportError("GitHub's API", err)}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, idp.MaxResponseSize+1))
	if err != nil {
		return nil, &idp.Error{Code: authz.SignInProviderUnavailable, Check: check, Message: idp.TransportError("GitHub's API", err), Status: resp.StatusCode}
	}
	if len(body) > idp.MaxResponseSize {
		return nil, &idp.Error{Code: authz.SignInProviderError, Check: check, Message: fmt.Sprintf("GitHub's answer is larger than %d bytes", idp.MaxResponseSize), Status: resp.StatusCode}
	}
	return &answer{status: resp.StatusCode, header: resp.Header, body: body, now: p.now()}, nil
}

// rateLimited says whether the answer reports GitHub's primary or
// secondary rate limit.
func (a *answer) rateLimited() bool {
	if a.status != http.StatusForbidden && a.status != http.StatusTooManyRequests {
		return false
	}
	return a.header.Get("X-RateLimit-Remaining") == "0" || a.header.Get("Retry-After") != ""
}

// error is the error of an answer meshi cannot use: what names the
// request.
func (a *answer) error(what, check string) *idp.Error {
	e := &idp.Error{Code: authz.SignInProviderError, Check: check, Status: a.status}
	switch {
	case a.rateLimited():
		e.Code = authz.SignInProviderUnavailable
		e.Message = "GitHub's API rate limit is reached"
		if wait := a.retryAfter(); wait > 0 {
			e.Message += fmt.Sprintf("; try again in %s", wait)
		}
	case a.status == http.StatusUnauthorized:
		e.Message = what + ": GitHub refused the access token (401)"
	case a.status >= 500:
		e.Code = authz.SignInProviderUnavailable
		e.Message = fmt.Sprintf("%s: GitHub answered %d", what, a.status)
	default:
		e.Message = fmt.Sprintf("%s: GitHub answered %d", what, a.status)
	}
	return e
}

// retryAfter is how long GitHub asks to wait: Retry-After, or until
// X-RateLimit-Reset.
func (a *answer) retryAfter() time.Duration {
	if s, err := strconv.Atoi(a.header.Get("Retry-After")); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if s, err := strconv.ParseInt(a.header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		if d := time.Unix(s, 0).Sub(a.now); d > 0 {
			return d.Round(time.Second)
		}
	}
	return 0
}

// revokeLater revokes the access token in the background, so that a
// GitHub that is slow to answer the revocation does not hold up the
// sign-in. With MaxPendingRevocations already running, it revokes before
// it returns. Each revocation takes at most RevokeTimeout.
func (p *Provider) revokeLater(ctx context.Context, at string) {
	select {
	case p.revoking <- struct{}{}:
		p.pending.Add(1)
		go func() {
			defer func() {
				<-p.revoking
				p.pending.Done()
			}()
			p.revoke(ctx, at)
		}()
	default:
		p.revoke(ctx, at)
	}
}

// WaitRevocations waits until the revocations running in the background
// have ended.
func (p *Provider) WaitRevocations() { p.pending.Wait() }

// revoke revokes the access token (DELETE
// /applications/{client_id}/token with the app's credentials) once the
// sign-in has read what it needs, whether it succeeded or not. A failure
// is logged, without the token, and ignored.
func (p *Provider) revoke(ctx context.Context, at string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RevokeTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"access_token": at})
	where := p.api + "/applications/" + url.PathEscape(p.p.ClientID) + "/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, where, bytes.NewReader(body))
	if err != nil {
		p.log.Info("the GitHub token could not be revoked after the sign-in: the API URL is not a URL")
		return
	}
	req.SetBasicAuth(p.p.ClientID, p.secret())
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", APIVersion)
	resp, err := p.client.Do(req)
	if err != nil {
		p.log.Info("the GitHub token could not be revoked after the sign-in", "reason", idp.TransportError("GitHub's API", err))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, idp.MaxResponseSize))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		p.log.Info("the GitHub token could not be revoked after the sign-in", "status", resp.StatusCode)
	}
}
