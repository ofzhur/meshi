// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package idp_test

import (
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/idp"
)

func TestCheckMFA(t *testing.T) {
	requireMFA := &config.ResolvedProvider{RequireMFA: true}
	requireACR := &config.ResolvedProvider{RequireACR: []string{"gold", "urn:mace:incommon:iap:silver"}}
	both := &config.ResolvedProvider{RequireMFA: true, RequireACR: []string{"gold"}}
	none := &config.ResolvedProvider{}
	cases := []struct {
		name   string
		p      *config.ResolvedProvider
		amr    []string
		acr    string
		mfa    bool
		failed string // the check of the error; "" none
		checks int
	}{
		{"mfa", requireMFA, []string{"mfa"}, "", true, "", 1},
		{"pwd and otp", requireMFA, []string{"pwd", "otp"}, "", true, "", 1},
		{"pwd and hwk", requireMFA, []string{"pwd", "hwk"}, "", true, "", 1},
		{"pwd only", requireMFA, []string{"pwd"}, "", false, "amr", 1},
		{"otp and sms: one kind", requireMFA, []string{"otp", "sms"}, "", false, "amr", 1},
		{"no amr", requireMFA, nil, "", false, "amr", 1},
		{"acr listed", requireACR, nil, "gold", true, "", 1},
		{"acr URN listed", requireACR, []string{"pwd"}, "urn:mace:incommon:iap:silver", true, "", 1},
		{"acr not listed", requireACR, []string{"mfa"}, "bronze", true, "acr", 1},
		{"no acr", requireACR, nil, "", false, "acr", 1},
		{"both, amr fails", both, []string{"pwd"}, "gold", true, "amr", 2},
		{"both, acr fails", both, []string{"mfa"}, "", true, "acr", 2},
		{"nothing required", none, []string{"pwd"}, "", false, "", 0},
		{"nothing required, MFA shown", none, []string{"mfa"}, "", true, "", 0},
	}
	for _, tc := range cases {
		id := &idp.Identity{AMR: tc.amr, ACR: tc.acr}
		e := idp.CheckMFA(tc.p, id)
		if id.MFA != tc.mfa {
			t.Errorf("%s: MFA %v", tc.name, id.MFA)
		}
		switch {
		case tc.failed == "" && e != nil:
			t.Errorf("%s: refused: %v", tc.name, e)
		case tc.failed != "" && (e == nil || e.Code != authz.SignInMFARequired || e.Check != tc.failed):
			t.Errorf("%s: error %v, want mfa_required at %s", tc.name, e, tc.failed)
		}
		if len(id.Checks) != tc.checks {
			t.Errorf("%s: checks %+v", tc.name, id.Checks)
		}
	}

	id := &idp.Identity{AMR: []string{"a\nb", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m"}}
	e := idp.CheckMFA(requireMFA, id)
	if e == nil || strings.Contains(e.Message, "\n") || !strings.Contains(e.Message, "and 2 more]") {
		t.Errorf("detail %q", e.Message)
	}
}
