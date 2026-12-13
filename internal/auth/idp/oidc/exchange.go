// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidc

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

// Exchange implements idp.Provider: it redeems the code with the PKCE
// verifier and makes every check of design section 5.2.
//
// The checks of the provider's answer come first, and the first that
// fails ends the exchange (invalid_token): the ID token through go-oidc,
// the nonce, azp, iat, the subject, userinfo's sub, and the iss and aud
// of a signed userinfo answer. The checks of the
// person follow, each recorded, and the first that fails is the error:
// auth_time (auth_too_old), amr and acr (mfa_required), Google's domains
// (restricted) and email_verified (email_unverified), Entra's tenant
// (restricted), the group overage and the number of groups
// (too_many_groups), and the restrictions.
func (p *Provider) Exchange(ctx context.Context, code, verifier, nonce string) (*idp.Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, idp.ExchangeTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, oauth2.HTTPClient, p.client)
	id := &idp.Identity{Provider: p.p.ID, Method: authz.MethodOIDC}

	tctx, tcancel := context.WithTimeout(ctx, idp.TokenTimeout)
	tok, err := p.oauth2Config().Exchange(tctx, code, oauth2.VerifierOption(verifier))
	tcancel()
	if err != nil {
		return id, id.FailWith(idp.TokenError(err))
	}
	id.Pass("token", "the code was redeemed with the PKCE verifier")

	idc, e := p.verify(ctx, id, tok, nonce)
	if e != nil {
		return id, e
	}

	var ui claims
	if need, groups := p.needUserinfo(idc); need {
		ui, e = p.readUserinfo(ctx, id, tok.AccessToken, idc, groups)
		if e != nil {
			return id, e
		}
	}
	c := p.merge(idc, ui)
	p.mapClaims(id, idc, c)
	e = id.Finish(&p.p)
	if e != nil && e.Check == "subject" {
		return id, e
	}
	if err := p.personChecks(id, idc, e); err != nil {
		return id, err
	}
	return id, nil
}

// verify checks the ID token: go-oidc's checks, then the nonce, azp and
// iat. It returns the token's claims.
func (p *Provider) verify(ctx context.Context, id *idp.Identity, tok *oauth2.Token, nonce string) (claims, *idp.Error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, id.Fail(authz.SignInInvalidToken, "id_token", "the token endpoint's answer has no ID token")
	}
	t, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, id.Fail(authz.SignInInvalidToken, "id_token", verifyText(err))
	}
	id.Pass("id_token", "signature, issuer, audience, expiry and not-before hold")

	var c claims
	if err := t.Claims(&c); err != nil || c == nil {
		return nil, id.Fail(authz.SignInInvalidToken, "id_token", "the ID token's claims are not a JSON object")
	}

	if nonce == "" || subtle.ConstantTimeCompare([]byte(t.Nonce), []byte(nonce)) != 1 {
		detail := "the ID token's nonce is not the sign-in's"
		if t.Nonce == "" {
			detail = "the ID token has no nonce"
		}
		return nil, id.Fail(authz.SignInInvalidToken, "nonce", detail)
	}
	id.Pass("nonce", "the ID token's nonce is the sign-in's")

	azp, hasAZP := c.str("azp")
	switch {
	case hasAZP && azp != p.p.ClientID:
		return nil, id.Fail(authz.SignInInvalidToken, "azp", fmt.Sprintf("azp %q is not meshi's client ID", idp.Clip(idp.Printable(azp), 128)))
	case !hasAZP && len(t.Audience) > 1:
		return nil, id.Fail(authz.SignInInvalidToken, "azp", fmt.Sprintf("the ID token has %d audiences and no azp", len(t.Audience)))
	case hasAZP:
		id.Pass("azp", "azp is meshi's client ID")
	default:
		id.Pass("azp", "one audience, no azp")
	}

	now := p.now()
	if !t.IssuedAt.IsZero() && t.IssuedAt.After(now.Add(MaxClockSkew)) {
		return nil, id.Fail(authz.SignInInvalidToken, "iat", fmt.Sprintf("iat is %s in the future, more than %s", t.IssuedAt.Sub(now).Round(time.Second), MaxClockSkew))
	}
	id.Pass("iat", "iat is not in the future")
	return c, nil
}

// verifyText describes a failed verification without the token.
func verifyText(err error) string {
	var exp *gooidc.TokenExpiredError
	if errors.As(err, &exp) {
		return fmt.Sprintf("the ID token expired at %s", exp.Expiry.UTC().Format(time.RFC3339))
	}
	return idp.Clip(idp.Printable(strings.TrimPrefix(err.Error(), "oidc: ")), idp.MaxErrorDetail)
}

// needUserinfo says whether the sign-in reads userinfo: for the groups
// (gitlab, oidc with groupsFromUserinfo), or for an email the ID token
// lacks. groups says that the groups need it, so that it must answer.
func (p *Provider) needUserinfo(idc claims) (need, groups bool) {
	groups = p.p.GroupsFromUserinfo && p.p.GroupsClaim != ""
	email := p.p.EmailClaim != "" && !idc.has(p.p.EmailClaim)
	return groups || email, groups
}

// readUserinfo reads userinfo with the access token and checks that its
// sub is the ID token's. When only the email needs it, a userinfo that
// does not answer is a warning; when the groups need it, an error.
func (p *Provider) readUserinfo(ctx context.Context, id *idp.Identity, accessToken string, idc claims, groups bool) (claims, *idp.Error) {
	if p.userinfo == "" {
		if groups {
			return nil, id.Fail(authz.SignInProviderError, "userinfo", "the groups come from userinfo, and the discovery document names no userinfo endpoint")
		}
		return nil, nil
	}
	ui, e := p.fetchUserinfo(ctx, accessToken)
	if e != nil {
		if !groups {
			id.Warn("userinfo could not be read (%s): the email is unknown", e.Message)
			return nil, nil
		}
		return nil, id.FailWith(e)
	}
	sub, _ := idc.str("sub")
	usub, ok := ui.str("sub")
	if !ok || subtle.ConstantTimeCompare([]byte(usub), []byte(sub)) != 1 {
		return nil, id.Fail(authz.SignInInvalidToken, "userinfo", "userinfo's sub is not the ID token's")
	}
	id.Pass("userinfo", "userinfo's sub is the ID token's")
	return ui, nil
}

// fetchUserinfo reads userinfo: JSON, or a JWT signed with the
// provider's keys.
func (p *Provider) fetchUserinfo(ctx context.Context, accessToken string) (claims, *idp.Error) {
	fail := func(code, msg string, status int) *idp.Error {
		return &idp.Error{Code: code, Check: "userinfo", Message: msg, Status: status}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.userinfo, nil)
	if err != nil {
		return nil, fail(authz.SignInProviderError, "the userinfo endpoint is not a URL", 0)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fail(authz.SignInProviderUnavailable, idp.TransportError("userinfo", err), 0)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, idp.MaxResponseSize+1))
	switch {
	case resp.StatusCode >= 500:
		return nil, fail(authz.SignInProviderUnavailable, fmt.Sprintf("userinfo answered %d", resp.StatusCode), resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, fail(authz.SignInProviderError, fmt.Sprintf("userinfo answered %d", resp.StatusCode), resp.StatusCode)
	case err != nil:
		return nil, fail(authz.SignInProviderUnavailable, idp.TransportError("userinfo", err), resp.StatusCode)
	case len(body) > idp.MaxResponseSize:
		return nil, fail(authz.SignInProviderError, fmt.Sprintf("userinfo's answer is larger than %d bytes", idp.MaxResponseSize), resp.StatusCode)
	}
	signed := false
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == "application/jwt" {
		payload, err := p.keys.VerifySignature(ctx, strings.TrimSpace(string(body)))
		if err != nil {
			return nil, fail(authz.SignInInvalidToken, "userinfo's JWT is not signed with the provider's keys", resp.StatusCode)
		}
		body, signed = payload, true
	}
	c, err := parseClaims(body)
	if err != nil {
		return nil, fail(authz.SignInProviderError, "userinfo's answer is not a JSON object", resp.StatusCode)
	}
	if signed {
		if msg := p.checkSignedUserinfo(c); msg != "" {
			return nil, fail(authz.SignInInvalidToken, msg, resp.StatusCode)
		}
	}
	return c, nil
}

// checkSignedUserinfo checks the iss and aud of a signed userinfo answer
// (OpenID Connect Core 5.3.2): iss, when it is there, is the issuer
// exactly; aud, when it is there, names meshi's client ID. A claim that
// is missing is accepted. It returns what is wrong, or "".
func (p *Provider) checkSignedUserinfo(c claims) string {
	if c.has("iss") {
		iss, ok := c.str("iss")
		if !ok {
			return "userinfo's JWT has an iss that is not a string"
		}
		if iss != p.p.Issuer {
			return fmt.Sprintf("userinfo's JWT has iss %q, not the issuer", idp.Clip(idp.Printable(iss), 128))
		}
	}
	if c.has("aud") && !slices.Contains(c.strs("aud"), p.p.ClientID) {
		return "userinfo's JWT has an aud without meshi's client ID"
	}
	return ""
}

// merge is the ID token's claims with userinfo's for what the ID token
// lacks; the groups from userinfo when they come from there, and the
// email with its email_verified from userinfo when the ID token has none.
func (p *Provider) merge(idc, ui claims) claims {
	if ui == nil {
		return idc
	}
	c := claims{}
	for k, v := range ui {
		c[k] = v
	}
	for k, v := range idc {
		c[k] = v
	}
	if g := p.p.GroupsClaim; g != "" && p.p.GroupsFromUserinfo {
		if v, ok := ui[g]; ok {
			c[g] = v
		} else {
			delete(c, g)
		}
	}
	if e := p.p.EmailClaim; e != "" && !idc.has(e) {
		for _, k := range []string{e, "email_verified"} {
			if v, ok := ui[k]; ok {
				c[k] = v
			} else {
				delete(c, k)
			}
		}
	}
	return c
}

// mapClaims fills the identity from the claims by the preset's mapping:
// the subject (sub, or tid/oid), the user name, display name, email,
// groups and app roles, amr, acr and auth_time. idc are the ID token's
// own claims, c with userinfo's.
func (p *Provider) mapClaims(id *idp.Identity, idc, c claims) {
	switch p.p.Subject {
	case config.SubjectEntra:
		tid, _ := idc.str("tid")
		oid, _ := idc.str("oid")
		if tid != "" && oid != "" {
			id.Subject = tid + "/" + oid
		}
	default:
		id.Subject, _ = idc.str("sub")
	}
	id.Username = c.first(p.p.UsernameClaims)
	id.DisplayName = c.first(p.p.DisplayNameClaims)
	if p.p.EmailClaim != "" {
		id.Email, _ = c.str(p.p.EmailClaim)
		id.EmailVerified = c.boolean("email_verified")
	}
	if p.p.GroupsClaim != "" {
		id.Groups = append(id.Groups, c.strs(p.p.GroupsClaim)...)
	}
	if p.p.RolesClaim != "" {
		for _, r := range c.strs(p.p.RolesClaim) {
			if r != "" {
				id.Groups = append(id.Groups, "role:"+r)
			}
		}
	}
	id.AMR = idc.strs("amr")
	id.ACR, _ = idc.str("acr")
	id.AuthTime, _ = idc.unix("auth_time")
	id.ClaimNames = c.names()
}

// personChecks makes the checks of the person, records each, and returns
// the first that fails; first is a failure already recorded (too many
// groups), which comes after the others.
func (p *Provider) personChecks(id *idp.Identity, idc claims, first *idp.Error) error {
	var errs []*idp.Error
	add := func(e *idp.Error) {
		if e != nil {
			errs = append(errs, e)
		}
	}
	add(p.checkAuthTime(id))
	add(idp.CheckMFA(&p.p, id))
	switch p.p.Preset {
	case config.PresetGoogle:
		add(p.checkGoogle(id, idc))
	case config.PresetEntra:
		add(p.checkEntraTenant(id, idc))
	}
	add(p.checkOverage(id, idc))
	add(first)
	add(idp.CheckRestrictions(&p.p, id))
	if len(errs) == 0 {
		return nil
	}
	return errs[0]
}

// checkAuthTime checks auth_time against maxAuthAge.
func (p *Provider) checkAuthTime(id *idp.Identity) *idp.Error {
	if p.p.MaxAuthAge <= 0 {
		return nil
	}
	if id.AuthTime.IsZero() {
		return id.Fail(authz.SignInAuthTooOld, "auth_time", fmt.Sprintf("the ID token has no auth_time, and maxAuthAge is %s", p.p.MaxAuthAge))
	}
	age := p.now().Sub(id.AuthTime)
	if age > p.p.MaxAuthAge {
		return id.Fail(authz.SignInAuthTooOld, "auth_time", fmt.Sprintf("the person signed in at the provider %s ago, more than maxAuthAge %s", age.Round(time.Second), p.p.MaxAuthAge))
	}
	id.Pass("auth_time", fmt.Sprintf("signed in at the provider %s ago, within maxAuthAge %s", max(age, 0).Round(time.Second), p.p.MaxAuthAge))
	return nil
}

// checkGoogle checks Google's hd against domains and email_verified.
func (p *Provider) checkGoogle(id *idp.Identity, idc claims) *idp.Error {
	var first *idp.Error
	hd, _ := idc.str("hd")
	switch {
	case hd == "":
		first = id.Fail(authz.SignInRestricted, "domains", fmt.Sprintf("the account has no hd (not a Google Workspace account); domains is %s", idp.List(p.p.Domains)))
	case !idp.ContainsFold(p.p.Domains, hd):
		first = id.Fail(authz.SignInRestricted, "domains", fmt.Sprintf("hd %s is not in domains %s", idp.Clip(idp.Printable(hd), 253), idp.List(p.p.Domains)))
	default:
		id.Pass("domains", fmt.Sprintf("hd %s in domains %s", hd, idp.List(p.p.Domains)))
	}
	switch {
	case id.Email == "":
		if first == nil {
			first = id.Fail(authz.SignInEmailUnverified, "email_verified", "Google sent no email")
		}
	case !id.EmailVerified:
		e := id.Fail(authz.SignInEmailUnverified, "email_verified", "Google did not verify the email")
		if first == nil {
			first = e
		}
	default:
		id.Pass("email_verified", "Google verified the email")
	}
	return first
}

// entraConsumerTenant is the tenant of personal Microsoft accounts.
const entraConsumerTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

// checkEntraTenant checks that tid is the configured tenant. The issuer,
// which names the tenant, go-oidc checked already.
func (p *Provider) checkEntraTenant(id *idp.Identity, idc claims) *idp.Error {
	tid, _ := idc.str("tid")
	switch {
	case tid == "":
		return id.Fail(authz.SignInRestricted, "tenant", "the ID token has no tid")
	case strings.EqualFold(tid, entraConsumerTenant):
		return id.Fail(authz.SignInRestricted, "tenant", "tid is the tenant of personal Microsoft accounts, not "+p.p.TenantID)
	case !strings.EqualFold(tid, p.p.TenantID):
		return id.Fail(authz.SignInRestricted, "tenant", fmt.Sprintf("tid %s is not the tenant %s", idp.Clip(idp.Printable(tid), 64), p.p.TenantID))
	}
	id.Pass("tenant", "tid is the tenant "+p.p.TenantID)
	return nil
}

// checkOverage refuses a sign-in whose groups claim is replaced by a
// distributed claim (Entra sends _claim_names instead of groups past 200
// groups), when groups are used: meshi does not call Microsoft Graph.
// Without groups in use (Entra's groupsFrom: roles) the marker is a
// warning.
func (p *Provider) checkOverage(id *idp.Identity, idc claims) *idp.Error {
	names, ok := idc.object("_claim_names")
	if !ok {
		return nil
	}
	marker := names.has("groups") || (p.p.GroupsClaim != "" && names.has(p.p.GroupsClaim))
	if !marker {
		return nil
	}
	if p.p.GroupsClaim == "" {
		id.Warn("the provider sent a group overage marker in place of groups; meshi ignores it, as it uses app roles only")
		return nil
	}
	return id.Fail(authz.SignInTooManyGroups, "groups",
		"the provider sent a group overage marker (more groups than fit in the token) in place of groups; meshi does not read them from Microsoft Graph: emit only the groups assigned to the application, or use app roles")
}
