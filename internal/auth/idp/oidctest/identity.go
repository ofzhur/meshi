// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidctest

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Preset makes the fake look like one provider: where its issuer and
// endpoints are, and which claims its ID tokens and userinfo carry.
type Preset string

// The presets. Each imitates what the provider sends with the scopes
// openid, profile and email (and groups for Okta).
const (
	// Generic is a plain provider (Dex, Authentik, Zitadel): the issuer
	// at the root; preferred_username, name, email, email_verified, and
	// groups in the ID token and in userinfo.
	Generic Preset = "oidc"
	// Google is Google: the issuer at the root; azp always; hd (from the
	// identity's Claims), email and email_verified; no groups; no
	// end_session_endpoint.
	Google Preset = "google"
	// Entra is Microsoft Entra ID: the issuer <url>/<tenant>/v2.0; ver,
	// tid and oid (with the profile scope), preferred_username, nbf;
	// groups as object IDs and app roles in roles; above 200 groups, or
	// with GroupOverage, the overage marker (_claim_names and
	// _claim_sources) in place of groups. Its userinfo has no groups.
	Entra Preset = "entra"
	// Keycloak is a Keycloak realm: the issuer <url>/realms/<realm>; azp,
	// typ, acr (default "1"), and groups as the Group Membership mapper
	// sends them (full paths, /meshi-users, as the identity gives them).
	Keycloak Preset = "keycloak"
	// Okta is an Okta custom authorization server: the issuer
	// <url>/oauth2/default; ver, auth_time, amr, and groups only when the
	// groups scope is asked for.
	Okta Preset = "okta"
	// GitLab is GitLab: the issuer at the root; nickname, groups_direct in
	// the ID token and groups in userinfo; no end_session_endpoint.
	GitLab Preset = "gitlab"
	// Auth0 is Auth0: the issuer with a trailing slash, the rest as
	// Generic.
	Auth0 Preset = "auth0"
)

// Presets are every preset, for tables.
var Presets = []Preset{Generic, Google, Entra, Keycloak, Okta, GitLab, Auth0}

// DefaultTenantID is the Entra preset's tenant when Options.TenantID is
// empty: a made-up GUID.
const DefaultTenantID = "7f3c2a1e-5b4d-4e6f-8a9b-0c1d2e3f4a5b"

// EntraConsumerTenant is the tenant of personal Microsoft accounts, whose
// tid a token of such an account carries; meshi refuses it.
const EntraConsumerTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

// DefaultRealm is the Keycloak preset's realm when Options.Realm is
// empty.
const DefaultRealm = "meshi"

// Identity is a person the fake signs in.
type Identity struct {
	// Name picks the identity on the picker page, in AutoApprove and in
	// Authorize. It is the preferred_username unless Claims (or, for
	// Entra, Email) gives one, and GitLab's nickname.
	Name string
	// Subject is the sub claim; empty: one derived from the preset and
	// Name, in the provider's format, the same in every run.
	Subject string
	// DisplayName is the name claim; empty: none.
	DisplayName string
	// Email is the email claim; empty: none.
	Email string
	// EmailVerified is email_verified, sent with Email. Claims can remove
	// it ("email_verified": nil).
	EmailVerified bool
	// Groups are the groups claim (Entra: object IDs; Keycloak: full
	// paths, as /meshi-users; GitLab: full paths).
	Groups []string
	// Roles are Entra's app roles (the roles claim).
	Roles []string
	// AMR is the amr claim (RFC 8176 values); empty: none.
	AMR []string
	// ACR is the acr claim; empty: none (Keycloak: "1").
	ACR string
	// AuthAge is how long before the approval the person signed in at the
	// provider: auth_time is the approval's time minus AuthAge. The fake
	// does not sign the person in again for max_age, so an AuthAge above
	// max_age plays a provider that ignores it.
	AuthAge time.Duration
	// GroupOverage makes the Entra preset send the overage marker in place
	// of groups, whatever their number.
	GroupOverage bool
	// Claims are more claims for the ID token and userinfo (hd, tid, oid,
	// anything), set after the others: they override them, and a nil value
	// removes a claim.
	Claims map[string]any
}

// clone copies the identity's slices and map.
func (id Identity) clone() Identity {
	id.Groups = slices.Clone(id.Groups)
	id.Roles = slices.Clone(id.Roles)
	id.AMR = slices.Clone(id.AMR)
	id.Claims = maps.Clone(id.Claims)
	return id
}

// The groups of People, as the Generic, Okta, GitLab and Auth0 presets
// send them. Keycloak sends them as full paths ("/" + the name), Entra as
// the object IDs below.
const (
	// GroupUsers holds alice, bob and carol: the group allowedGroups
	// names.
	GroupUsers = "meshi-users"
	// GroupAdmins holds alice.
	GroupAdmins = "meshi-admins"
	// GroupViewers holds bob.
	GroupViewers = "meshi-viewers"
)

// The Entra preset's object IDs of the groups of People.
const (
	EntraGroupUsers   = "3d0e6f5a-1c2b-4a8d-9e7f-6b5a4c3d2e1f"
	EntraGroupAdmins  = "8b7c6d5e-4f3a-4b2c-8d1e-0f9a8b7c6d5e"
	EntraGroupViewers = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
)

// The domains of People: alice, bob and carol are at ExampleDomain; dave
// is outside it (Google: a gmail.com account without hd).
const (
	ExampleDomain = "example.com"
	OtherDomain   = "example.net"
)

// People are the people of the dev server and the end-to-end tests, in
// the preset's form:
//
//   - alice: in meshi-users and meshi-admins; amr pwd and otp (Entra: pwd
//     and mfa), which counts as MFA;
//   - bob: in meshi-users and meshi-viewers; amr pwd;
//   - carol: in meshi-users only, for a person without a binding;
//   - dave: in no group, with an email outside ExampleDomain; for Google
//     an account without hd.
//
// Emails are verified; Google's people of ExampleDomain carry hd. Their
// subjects come from the preset and the name, the same in every run.
func People(p Preset) []Identity {
	group := func(name string) string {
		switch p {
		case Keycloak:
			return "/" + name
		case Entra:
			return map[string]string{GroupUsers: EntraGroupUsers, GroupAdmins: EntraGroupAdmins, GroupViewers: EntraGroupViewers}[name]
		}
		return name
	}
	mfa := []string{"pwd", "otp"}
	if p == Entra {
		mfa = []string{"pwd", "mfa"}
	}
	people := []Identity{
		{Name: "alice", DisplayName: "Alice Example", Email: "alice@" + ExampleDomain, Groups: []string{group(GroupUsers), group(GroupAdmins)}, AMR: mfa},
		{Name: "bob", DisplayName: "Bob Example", Email: "bob@" + ExampleDomain, Groups: []string{group(GroupUsers), group(GroupViewers)}, AMR: []string{"pwd"}},
		{Name: "carol", DisplayName: "Carol Example", Email: "carol@" + ExampleDomain, Groups: []string{group(GroupUsers)}, AMR: []string{"pwd"}},
		{Name: "dave", DisplayName: "Dave Outside", Email: "dave@" + OtherDomain, AMR: []string{"pwd"}},
	}
	for i := range people {
		people[i].EmailVerified = true
		switch p {
		case Google:
			// Google sends neither groups nor amr.
			people[i].Groups = nil
			people[i].AMR = nil
			if people[i].Name == "dave" {
				people[i].Email = "dave@gmail.com"
			} else {
				people[i].Claims = map[string]any{"hd": ExampleDomain}
			}
		}
		people[i].Subject = subjectFor(p, people[i].Name)
	}
	return people
}

// subjectFor derives a stable subject in the provider's format from the
// preset and a name.
func subjectFor(p Preset, name string) string {
	sum := sha256.Sum256([]byte("oidctest subject\x00" + string(p) + "\x00" + name))
	switch p {
	case Google:
		// 21 digits.
		return fmt.Sprintf("1%020d", binary.BigEndian.Uint64(sum[:8])%100000000000000000)
	case Entra:
		// Entra's sub is pairwise per application: 43 base64url
		// characters.
		return b64(sum[:32])[:43]
	case Okta:
		const alphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
		var b strings.Builder
		b.WriteString("00u")
		for _, c := range sum[:17] {
			b.WriteByte(alphabet[int(c)%len(alphabet)])
		}
		return b.String()
	case GitLab:
		return fmt.Sprintf("%d", 1000+binary.BigEndian.Uint32(sum[:4])%9000000)
	}
	return guid(sum[:16])
}

// objectIDFor derives a stable Entra object ID from a name.
func objectIDFor(name string) string {
	sum := sha256.Sum256([]byte("oidctest oid\x00" + name))
	return guid(sum[:16])
}

// guid formats 16 bytes as a version 4 GUID.
func guid(b []byte) string {
	u := make([]byte, 16)
	copy(u, b)
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	h := hex.EncodeToString(u)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
