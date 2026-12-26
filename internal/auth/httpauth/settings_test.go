// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

const settingsPath = "/api/v1/auth/settings"

// way is the way of the kind, and of the provider when one is named.
func (s SignInSettings) way(t *testing.T, kind, provider string) SignInWay {
	t.Helper()
	i := slices.IndexFunc(s.Ways, func(w SignInWay) bool { return w.Kind == kind && w.Provider == provider })
	if i < 0 {
		t.Fatalf("no way %s %s in %+v", kind, provider, s.Ways)
	}
	return s.Ways[i]
}

// TestSettingsOfLocalUsers: whether local users need a second factor, and where
// somebody has turned it off: as far as the server knows, and no further.
func TestSettingsOfLocalUsers(t *testing.T) {
	yes, no := true, false
	h := newAdminHarness(t)
	root := h.person("root")
	for _, c := range []struct {
		name     string
		required *bool
		builtIn  bool
		want     SignInWay
	}{
		{"required", &yes, false, SignInWay{Kind: WayLocal, SecondFactor: SecondFactorRequired, AskedAgain: FactorByCode}},
		{"not said", nil, false, SignInWay{Kind: WayLocal, SecondFactor: SecondFactorRequired, AskedAgain: FactorByCode}},
		{"off in auth.yaml", &no, false, SignInWay{Kind: WayLocal, SecondFactor: SecondFactorOptional, TurnedOff: OffInFile, AskedAgain: FactorByCode, NotAsked: FactorNoApp}},
		{"required, without a file", &yes, true, SignInWay{Kind: WayLocal, SecondFactor: SecondFactorRequired, AskedAgain: FactorByCode}},
		{"off with the flag", &no, true, SignInWay{Kind: WayLocal, SecondFactor: SecondFactorOptional, TurnedOff: OffByFlag, AskedAgain: FactorByCode, NotAsked: FactorNoApp}},
	} {
		h.cfg.File.Local.MFA.Required, h.cfg.BuiltIn = c.required, c.builtIn
		if got := decode[SignInSettings](t, root.get(settingsPath)).way(t, WayLocal, ""); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	h.cfg.File.Local.Enabled = false
	for _, w := range decode[SignInSettings](t, root.get(settingsPath)).Ways {
		if w.Kind == WayLocal {
			t.Errorf("local users are off, and the settings say %+v", w)
		}
	}
}

// TestSettingsSayWhoIsAskedAgain: for each provider the settings say what the
// question itself does with somebody who has signed in there.
func TestSettingsSayWhoIsAskedAgain(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*config.ResolvedProvider)
		want   SignInWay
	}{
		{"GitHub", func(p *config.ResolvedProvider) { p.Preset = config.PresetGitHub },
			SignInWay{SecondFactor: SecondFactorUnseen, NotAsked: FactorProvider}},
		{"Google with maxAuthAge", func(p *config.ResolvedProvider) { p.Preset, p.MaxAuthAge = config.PresetGoogle, 12*time.Hour },
			SignInWay{SecondFactor: SecondFactorUnseen, MaxAuthAge: "12h", NotAsked: FactorProvider}},
		{"nothing set", func(*config.ResolvedProvider) {},
			SignInWay{SecondFactor: SecondFactorOptional, NotAsked: FactorNoMaxAuthAge}},
		{"a second factor demanded, and no maxAuthAge", func(p *config.ResolvedProvider) { p.RequireMFA = true },
			SignInWay{SecondFactor: SecondFactorRequired, NotAsked: FactorNoMaxAuthAge}},
		{"maxAuthAge alone", func(p *config.ResolvedProvider) { p.MaxAuthAge = 15 * time.Minute },
			SignInWay{SecondFactor: SecondFactorOptional, MaxAuthAge: "15m", AskedAgain: FactorBySignIn, NotAsked: FactorNotShown}},
		{"both", func(p *config.ResolvedProvider) { p.RequireMFA, p.MaxAuthAge = true, 15*time.Minute },
			SignInWay{SecondFactor: SecondFactorRequired, MaxAuthAge: "15m", AskedAgain: FactorBySignIn}},
		{"a level demanded, and a long maxAuthAge", func(p *config.ResolvedProvider) { p.RequireACR, p.MaxAuthAge = []string{"phr"}, 12*time.Hour },
			SignInWay{SecondFactor: SecondFactorRequired, MaxAuthAge: "12h", AnswersUnasked: true, AskedAgain: FactorBySignIn}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newAdminHarness(t)
			c.change(&h.cfg.Providers[0])
			alice := h.corpAdmin()
			got := decode[SignInSettings](t, alice.get(settingsPath)).way(t, WayProvider, "corp")
			c.want.Kind, c.want.Provider, c.want.DisplayName = WayProvider, "corp", "Example Corp"
			if got != c.want {
				t.Errorf("%+v, want %+v", got, c.want)
			}
			// alice has shown a second factor, more than a minute ago.
			h.clock.Add(2 * time.Minute)
			e := errorOf(t, alice.post(factorPath, map[string]string{}), http.StatusForbidden, authz.CodeSecondFactorUnavailable)
			want := got.AskedAgain
			if want == "" {
				want = got.NotAsked
			}
			if e.Reason != want {
				t.Errorf("the settings say %+v, and the question %+v", got, e)
			}
		})
	}
}

// TestSettingsOfTokens: the shared tokens are a way only where there is one,
// and codeValidFor is what auth.yaml says.
func TestSettingsOfTokens(t *testing.T) {
	h := newAdminHarness(t)
	root := h.person("root")
	h.cfg.File.Sessions.CodeValidFor.Duration = 45 * time.Minute
	got := decode[SignInSettings](t, root.get(settingsPath))
	if got.CodeValidForMinutes != 45 || got.UnaskedRefused {
		t.Errorf("%+v", got)
	}
	if w := got.way(t, WayToken, ""); w != (SignInWay{Kind: WayToken, SecondFactor: SecondFactorNone, NotAsked: FactorSharedToken}) {
		t.Errorf("%+v", w)
	}
	h.svc.terminals = func() bool { return true }
	if !decode[SignInSettings](t, root.get(settingsPath)).UnaskedRefused {
		t.Error("while there are terminals, whoever cannot be asked is refused, and the settings do not say so")
	}
	h.source.tokens = nil
	h.clock.Add(time.Minute)
	for _, w := range decode[SignInSettings](t, root.get(settingsPath)).Ways {
		if w.Kind == WayToken {
			t.Errorf("no token is set, and the settings say %+v", w)
		}
	}
}

// TestSettingsForUserAdminsOnly: where a second factor is missing is for nobody
// who may not read who has access: not before a sign-in, with a shared token,
// as viewer or operator, or as admin of one namespace.
func TestSettingsForUserAdminsOnly(t *testing.T) {
	h := newAdminHarness(t)
	h.bind("all-of-one", authz.RoleAdmin, []string{"team-a"}, userSubject("anna"))
	h.bind("operators", authz.RoleOperator, []string{"*"}, userSubject("otto"))
	if rr := h.browser().get(settingsPath); rr.Code != http.StatusUnauthorized {
		t.Errorf("nobody: %d %s", rr.Code, rr.Body.String())
	}
	for who, b := range map[string]*browser{
		"the admin token": h.bearer(adminToken), "a viewer": h.person("vera"), "an operator": h.person("otto"), "an admin of one namespace": h.person("anna"),
	} {
		for _, path := range []string{settingsPath, "/api/v1/users"} {
			if rr := b.get(path); rr.Code != http.StatusForbidden {
				t.Errorf("%s as %s: %d %s", path, who, rr.Code, rr.Body.String())
			}
		}
	}
	// The answer that everybody gets has nothing of it.
	var answer map[string]any
	if err := json.Unmarshal(h.browser().get("/api/v1/auth/methods").Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	for key := range answer {
		if !slices.Contains([]string{"sessions", "publicURL", "tokens", "tokenSessions", "pageValue", "local", "identityProviders", "identityProvidersAt"}, key) {
			t.Errorf("the sign-in page tells everybody %q", key)
		}
	}
}

// TestOnlyManagerIsTold: the one person who can manage access hears that they
// are, and nobody else does, nor they once there is a second one.
func TestOnlyManagerIsTold(t *testing.T) {
	h := newAdminHarness(t)
	h.withoutUserAdmins()
	h.bind("ua-root", authz.RoleUserAdmin, []string{"*"}, userSubject("root"))
	root := h.person("root")
	list := func(b *browser) (bool, string) {
		rr := b.get("/api/v1/users")
		return decode[UserList](t, rr).OnlyManager, rr.Body.String()
	}
	if only, body := list(root); !only {
		t.Errorf("root is alone: %s", body)
	}
	h.localUser("olga", passwordOf("olga"))
	if only, _ := list(root); !only {
		t.Error("a user without a role is a second manager")
	}
	h.bind("ua-olga", authz.RoleUserAdmin, []string{"*"}, userSubject("olga"))
	for who, b := range map[string]*browser{"root": root, "olga": h.person("olga")} {
		if _, body := list(b); strings.Contains(body, "onlyManager") {
			t.Errorf("%s of two: %s", who, body)
		}
	}
	// olga cannot sign in any more: root is alone again.
	decode[User](t, root.patch("/api/v1/users/olga", map[string]any{"disabled": true, "reason": "left the team"}))
	if only, body := list(root); !only {
		t.Errorf("beside somebody who is disabled: %s", body)
	}
	// Whoever is in the group can manage access, and meshi does not know who.
	h.bind("ua-group", authz.RoleUserAdmin, []string{"*"}, authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "corp", Name: "meshi-admins"})
	if only, body := list(root); only {
		t.Errorf("beside a group: %s", body)
	}
}
