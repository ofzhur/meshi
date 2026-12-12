// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

func TestFinishSubject(t *testing.T) {
	trusted := &config.ResolvedProvider{EmailVerified: true}
	cases := []struct {
		name    string
		subject string
		ok      bool
	}{
		{"opaque", "248289761001", true},
		{"fullwidth kept as it is", "ａｄｍｉｎ", true},
		{"case kept", "AbC/def", true},
		{"spaces kept", " x ", true},
		{"at the limit", strings.Repeat("s", idp.MaxSubjectLength), true},
		{"missing", "", false},
		{"too long", strings.Repeat("s", idp.MaxSubjectLength+1), false},
		{"not UTF-8", "a\xffb", false},
	}
	for _, tc := range cases {
		id := &idp.Identity{Subject: tc.subject, Groups: []string{"g"}}
		e := id.Finish(trusted)
		switch {
		case tc.ok && e != nil:
			t.Errorf("%s: refused: %v", tc.name, e)
		case tc.ok && id.Subject != tc.subject:
			t.Errorf("%s: subject %q changed to %q", tc.name, tc.subject, id.Subject)
		case !tc.ok && (e == nil || e.Code != authz.SignInInvalidToken || e.Check != "subject"):
			t.Errorf("%s: error %v", tc.name, e)
		}
	}
}

func TestFinishStrings(t *testing.T) {
	id := &idp.Identity{
		Subject:       "s",
		Username:      "  ａｌｉｃｅ ",
		DisplayName:   "Ａｌｉｃｅ " + strings.Repeat("x", 300),
		Email:         "ＡＬＩＣＥ@example.com",
		EmailVerified: true,
		Groups:        []string{"ｍｅｓｈｉ-users", "meshi-users", "", strings.Repeat("g", idp.MaxGroupLength+1), "Team ①"},
		ClaimNames:    []string{"sub", "email", "sub", "bad\nname", strings.Repeat("c", 300)},
	}
	if e := id.Finish(&config.ResolvedProvider{EmailVerified: true}); e != nil {
		t.Fatal(e)
	}
	if id.Username != "alice" {
		t.Errorf("user name %q", id.Username)
	}
	if !strings.HasPrefix(id.DisplayName, "Alice x") || len([]rune(id.DisplayName)) != idp.MaxDisplayNameLength {
		t.Errorf("display name of %d characters", len([]rune(id.DisplayName)))
	}
	if id.Email != "ALICE@example.com" || id.VerifiedEmail != id.Email {
		t.Errorf("email %q, verified %q", id.Email, id.VerifiedEmail)
	}
	if !slices.Equal(id.Groups, []string{"meshi-users", "Team 1"}) {
		t.Errorf("groups %q", id.Groups)
	}
	if len(id.Warnings) != 1 || !strings.Contains(id.Warnings[0], "group name of 513 bytes") {
		t.Errorf("warnings %q", id.Warnings)
	}
	if len(id.ClaimNames) != 4 || id.ClaimNames[0] != "bad name" || !slices.IsSorted(id.ClaimNames) || len(id.ClaimNames[1]) != idp.MaxClaimNameLength {
		t.Errorf("claim names %q", id.ClaimNames)
	}
}

func TestFinishEmail(t *testing.T) {
	trusted := &config.ResolvedProvider{EmailVerified: true}
	ignored := &config.ResolvedProvider{}
	cases := []struct {
		name     string
		p        *config.ResolvedProvider
		email    string
		verified bool
		want     string // VerifiedEmail
		warning  string
	}{
		{"trusted and verified", trusted, "a@example.com", true, "a@example.com", ""},
		{"trusted, not verified", trusted, "a@example.com", false, "", "did not verify the email"},
		{"verification not used", ignored, "a@example.com", true, "", ""},
		{"verification not used, not verified", ignored, "a@example.com", false, "", ""},
		{"no email", trusted, "", true, "", ""},
		{"too long", trusted, strings.Repeat("a", 250) + "@example.com", true, "", "more than 254"},
	}
	for _, tc := range cases {
		id := &idp.Identity{Subject: "s", Email: tc.email, EmailVerified: tc.verified}
		if e := id.Finish(tc.p); e != nil {
			t.Fatal(e)
		}
		if id.VerifiedEmail != tc.want {
			t.Errorf("%s: verified email %q", tc.name, id.VerifiedEmail)
		}
		if tc.warning == "" && len(id.Warnings) != 0 || tc.warning != "" && (len(id.Warnings) != 1 || !strings.Contains(id.Warnings[0], tc.warning)) {
			t.Errorf("%s: warnings %q", tc.name, id.Warnings)
		}
		if strings.Contains(strings.Join(id.Warnings, " "), "@") {
			t.Errorf("%s: a warning names the email", tc.name)
		}
		if id.Email == "" && id.EmailVerified {
			t.Errorf("%s: no email, but verified", tc.name)
		}
	}
}

func TestFinishTooManyGroups(t *testing.T) {
	groups := make([]string, idp.MaxGroups+1)
	for i := range groups {
		groups[i] = fmt.Sprintf("g%d", i)
	}
	id := &idp.Identity{Subject: "s", Groups: groups[:idp.MaxGroups]}
	if e := id.Finish(nil); e != nil {
		t.Errorf("%d groups refused: %v", idp.MaxGroups, e)
	}
	id = &idp.Identity{Subject: "s", Groups: groups}
	e := id.Finish(nil)
	if e == nil || e.Code != authz.SignInTooManyGroups || e.Check != "groups" || id.Passed() {
		t.Errorf("%d groups: %v", len(groups), e)
	}
	// Repeats count once.
	id = &idp.Identity{Subject: "s", Groups: append(slices.Clone(groups[:idp.MaxGroups]), groups[:10]...)}
	if e := id.Finish(nil); e != nil {
		t.Errorf("repeated groups counted twice: %v", e)
	}
}

// TestFinishManyShortNames: a provider's answer may hold a megabyte of
// short group and claim names, some 200,000. Finish takes them in linear
// time; a search of the list for each would take minutes of CPU.
func TestFinishManyShortNames(t *testing.T) {
	const n = 200_000
	names := make([]string, n)
	for i := range names {
		names[i] = strconv.Itoa(i)
	}
	id := &idp.Identity{Subject: "s", Groups: names, ClaimNames: slices.Clone(names)}
	done := make(chan *idp.Error, 1)
	go func() { done <- id.Finish(nil) }()
	select {
	case e := <-done:
		if e == nil || e.Code != authz.SignInTooManyGroups {
			t.Errorf("%d groups: %v", n, e)
		}
		if !strings.Contains(e.Message, strconv.Itoa(n)+" groups") {
			t.Errorf("message %q does not count every group", e.Message)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Finish of %d groups and claim names takes more than 10 seconds", n)
	}
}

func TestChecksAndWarnings(t *testing.T) {
	id := &idp.Identity{}
	id.Pass("token", strings.Repeat("d", 600))
	if !id.Passed() || len(id.Checks[0].Detail) != idp.MaxCheckDetail {
		t.Errorf("checks %+v", id.Checks)
	}
	e := id.Fail(authz.SignInRestricted, "teams", "not in a team")
	if e.Code != authz.SignInRestricted || e.Check != "teams" || e.Message != "not in a team" || id.Passed() {
		t.Errorf("Fail: %+v", e)
	}
	id.FailWith(&idp.Error{Code: authz.SignInProviderError, Check: "user", Message: "GET /user: GitHub answered 404"})
	if c := id.Checks[2]; c.Name != "user" || c.Passed || c.Detail != "GET /user: GitHub answered 404" {
		t.Errorf("FailWith: %+v", c)
	}
	for i := range idp.MaxWarnings + 5 {
		id.Warn("warning %d", i)
		id.Warn("warning %d", i)
	}
	if len(id.Warnings) != idp.MaxWarnings {
		t.Errorf("%d warnings", len(id.Warnings))
	}
}
