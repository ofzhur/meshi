// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidctest

import (
	"slices"
	"time"
)

// mintIDToken makes and signs the ID token of g with the faults f; the
// caller holds mu.
func (s *Server) mintIDToken(g *grant, accessToken string, f Faults) (string, error) {
	now := s.now()
	id := g.identity
	c := s.identityClaims(g, false)
	c["iss"] = s.issuer
	c["sub"] = id.Subject
	c["aud"] = s.opts.ClientID
	c["iat"] = now.Unix()
	c["exp"] = now.Add(TokenLifetime).Unix()
	c["auth_time"] = g.authTime.Unix()
	if g.nonce != "" {
		c["nonce"] = g.nonce
	}
	if accessToken != "" {
		c["at_hash"] = atHash(accessToken)
	}
	if len(id.AMR) > 0 {
		c["amr"] = slices.Clone(id.AMR)
	}
	if id.ACR != "" {
		c["acr"] = id.ACR
	}
	switch s.opts.Preset {
	case Google:
		c["azp"] = s.opts.ClientID
	case Entra:
		c["ver"] = "2.0"
		c["nbf"] = now.Unix()
	case Keycloak:
		c["azp"] = s.opts.ClientID
		c["typ"] = "ID"
		if id.ACR == "" {
			c["acr"] = "1"
		}
	case Okta:
		c["ver"] = 1
	}
	merge(c, id.Claims)
	for _, name := range s.opts.UserinfoOnly {
		delete(c, name)
	}

	if f.Issuer != "" {
		c["iss"] = f.Issuer
	}
	switch {
	case f.Audience == nil:
	case len(f.Audience) == 0:
		delete(c, "aud")
	case len(f.Audience) == 1:
		c["aud"] = f.Audience[0]
	default:
		c["aud"] = slices.Clone(f.Audience)
	}
	if f.AuthorizedParty != "" {
		c["azp"] = f.AuthorizedParty
	}
	if f.OmitAuthorizedParty {
		delete(c, "azp")
	}
	if f.Expired {
		c["exp"] = now.Add(-time.Minute).Unix()
		c["iat"] = now.Add(-time.Minute - TokenLifetime).Unix()
	}
	if f.NotBeforeIn != 0 {
		c["nbf"] = now.Add(f.NotBeforeIn).Unix()
	}
	if f.IssuedAtIn != 0 {
		c["iat"] = now.Add(f.IssuedAtIn).Unix()
	}
	if f.Nonce != "" {
		c["nonce"] = f.Nonce
	}
	if f.OmitNonce {
		delete(c, "nonce")
	}
	if f.OmitAuthTime {
		delete(c, "auth_time")
	}
	merge(c, f.Claims)

	key := s.keys[len(s.keys)-1]
	if f.UnpublishedKey {
		if s.spare == nil {
			k, err := newSigningKey(s.opts.KeyAlgorithm)
			if err != nil {
				return "", err
			}
			s.spare = k
		}
		key = s.spare
	}
	return key.sign(c, f.Algorithm)
}

// identityClaims are the claims of g's identity that the scopes allow, in
// the preset's form, for the ID token or (userinfo) for userinfo. The
// identity's own Claims are merged by the caller.
func (s *Server) identityClaims(g *grant, userinfo bool) map[string]any {
	id := g.identity
	c := map[string]any{}
	profile := slices.Contains(g.scopes, "profile")
	email := slices.Contains(g.scopes, "email")
	if profile {
		if s.opts.Preset != Google {
			c["preferred_username"] = id.Name
			if s.opts.Preset == Entra && id.Email != "" {
				c["preferred_username"] = id.Email
			}
		}
		if id.DisplayName != "" {
			c["name"] = id.DisplayName
		}
		if s.opts.Preset == GitLab {
			c["nickname"] = id.Name
		}
		if s.opts.Preset == Entra && !userinfo {
			// Entra sends tid and oid with the profile scope.
			c["tid"] = s.opts.TenantID
			c["oid"] = objectIDFor(id.Name)
		}
	}
	if email && id.Email != "" {
		c["email"] = id.Email
		c["email_verified"] = id.EmailVerified
	}

	groups := slices.Clone(id.Groups)
	switch s.opts.Preset {
	case Google:
	case Entra:
		if userinfo {
			break
		}
		if len(groups) > EntraOverageLimit || id.GroupOverage {
			c["_claim_names"] = map[string]any{"groups": "src1"}
			c["_claim_sources"] = map[string]any{"src1": map[string]any{
				"endpoint": "https://graph.microsoft.com/v1.0/users/" + objectIDFor(id.Name) + "/getMemberObjects",
			}}
		} else if len(groups) > 0 {
			c["groups"] = groups
		}
		if len(id.Roles) > 0 {
			c["roles"] = slices.Clone(id.Roles)
		}
	case GitLab:
		if len(groups) > 0 {
			if userinfo {
				c["groups"] = groups
			} else {
				c["groups_direct"] = groups
			}
		}
	case Okta:
		if len(groups) > 0 && slices.Contains(g.scopes, "groups") {
			c["groups"] = groups
		}
	default:
		if len(groups) > 0 {
			c["groups"] = groups
		}
	}
	return c
}

// merge sets src's claims in dst; a nil value removes the claim.
func merge(dst, src map[string]any) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
		} else {
			dst[k] = v
		}
	}
}
