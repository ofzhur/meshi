// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package githubtest

import (
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"slices"
	"strings"
)

// Membership states of User.Orgs, as GET /user/memberships/orgs/{org}
// says them.
const (
	Active  = "active"
	Pending = "pending"
)

// User is a GitHub account.
type User struct {
	// Login is the account's name as GitHub spells it. The picker page,
	// AutoApprove and Authorize find accounts by it, without case.
	Login string
	// ID is the numeric user ID; zero: one derived from Login, the same in
	// every run.
	ID int64
	// Name is the profile's name; empty: null.
	Name string
	// Email is the public profile email GET /user shows; empty: null.
	Email string
	// Emails are what GET /user/emails lists, to a token with user:email
	// or user.
	Emails []Email
	// Orgs are the account's organization memberships: the organization's
	// login and Active or Pending.
	Orgs map[string]string
	// Teams are the account's teams, "org/team-slug". GET /user/teams
	// lists those of organizations where the membership is active.
	Teams []string
}

// clone copies the user's slices and map.
func (u User) clone() User {
	u.Emails = slices.Clone(u.Emails)
	u.Orgs = maps.Clone(u.Orgs)
	u.Teams = slices.Clone(u.Teams)
	return u
}

// Email is an address of GET /user/emails.
type Email struct {
	Email    string
	Primary  bool
	Verified bool
	// Visibility is public, private, or empty (null).
	Visibility string
}

// Org is an organization. One with only its login is made for each
// organization a user names that Options.Orgs does not.
type Org struct {
	// Login is the organization's name as GitHub spells it; the API
	// finds it without case.
	Login string
	// ID is the numeric ID; zero: one derived from Login.
	ID int64
	// Restricted says that the organization has OAuth App access
	// restrictions on and has not approved the app: its members'
	// membership answers 403 with GitHub's restriction message, and
	// GET /user/teams leaves its teams out.
	Restricted bool
	// SAML says that the organization enforces SAML single sign-on and
	// tokens are not authorized for it: its members' membership answers
	// 403 with X-GitHub-SSO: required; url=..., and GET /user/teams leaves
	// its teams out and says X-GitHub-SSO: partial-results;
	// organizations=<id>.
	SAML bool
}

// Team is a team. One named after its slug is made for each team a user
// names that Options.Teams does not.
type Team struct {
	// Org is the organization's login.
	Org string
	// Slug is the team's slug.
	Slug string
	// Name is the team's name; empty: the slug.
	Name string
	// ID is the numeric ID; zero: one derived from Org and Slug.
	ID int64
	// Parent is the parent team's slug; empty: none.
	Parent string
}

// The organization and teams of People.
const (
	PeopleOrg   = "example-org"
	TeamAdmins  = "meshi-admins"
	TeamViewers = "meshi-viewers"
)

// People are the accounts of the dev server and the end-to-end tests, in
// the organization PeopleOrg:
//
//   - alice: active member, team meshi-admins, public email;
//   - bob: active member, team meshi-viewers;
//   - carol: active member in no team, for a person without a binding;
//   - dave: not a member;
//   - erin: invited, membership pending.
//
// Each has a primary verified email; their IDs are fixed.
func People() []User {
	people := []User{
		{Login: "alice", ID: 1001, Name: "Alice Example", Email: "alice@example.com", Orgs: map[string]string{PeopleOrg: Active}, Teams: []string{PeopleOrg + "/" + TeamAdmins}},
		{Login: "bob", ID: 1002, Name: "Bob Example", Orgs: map[string]string{PeopleOrg: Active}, Teams: []string{PeopleOrg + "/" + TeamViewers}},
		{Login: "carol", ID: 1003, Name: "Carol Example", Orgs: map[string]string{PeopleOrg: Active}},
		{Login: "dave", ID: 1004, Name: "Dave Outside"},
		{Login: "erin", ID: 1005, Name: "Erin Invited", Orgs: map[string]string{PeopleOrg: Pending}},
	}
	for i := range people {
		domain := "example.com"
		if people[i].Login == "dave" {
			domain = "example.net"
		}
		people[i].Emails = []Email{{Email: people[i].Login + "@" + domain, Primary: true, Verified: true, Visibility: "private"}}
	}
	return people
}

// derivedID is a stable ID from a name, below 100 million.
func derivedID(kind, name string) int64 {
	sum := sha256.Sum256([]byte("githubtest " + kind + "\x00" + strings.ToLower(name)))
	return 10000000 + int64(binary.BigEndian.Uint32(sum[:4])%90000000)
}
