// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

const factorPath = "/api/v1/session/factor"

// newFactorHarness is an admin harness with the user root, a user-admin of
// auth.yaml, who has an app. It returns a browser that root signed in with the
// password alone at a time when no app was there, the seed, and the recovery
// codes: a session without a ticket.
func newFactorHarness(t *testing.T) (*harness, *browser, []byte, []string) {
	t.Helper()
	h := newAdminHarness(t)
	b := h.administrator()
	seed, codes := b.newApp("root")
	b.factor = ""
	return h, b, seed, codes
}

// administrator signs root in, who may give any role.
func (h *harness) administrator() *browser {
	h.t.Helper()
	b := h.person("root")
	h.bind("root-admin", authz.RoleAdmin, []string{"*"}, userSubject("root"))
	return b
}

// pass lets d go by while b's session is used.
func (b *browser) pass(d time.Duration) {
	b.h.t.Helper()
	for ; d > 0; d -= 10 * time.Minute {
		b.h.clock.Add(min(d, 10*time.Minute))
		expectStatus(b.h.t, b.post("/api/v1/session/activity", nil), http.StatusNoContent)
	}
}

// newApp sets up an app in b's session of the user name, which has none.
func (b *browser) newApp(name string) ([]byte, []string) {
	b.h.t.Helper()
	enr := decode[TOTPEnrollment](b.h.t, b.post("/api/v1/session/mfa/totp", map[string]string{"password": passwordOf(name)}))
	b.h.secret(enr.Secret)
	seed, err := totp.DecodeSeed(enr.Secret)
	if err != nil {
		b.h.t.Fatal(err)
	}
	done := decode[RecoveryCodes](b.h.t, b.post("/api/v1/session/mfa/totp/confirm", map[string]string{"code": b.h.code(seed)}))
	b.h.secret(done.RecoveryCodes...)
	if done.Factor == nil || done.Factor.Ticket == "" {
		b.h.t.Fatal("the first code of a new app gave no ticket")
	}
	b.factor = done.Factor.Ticket
	return seed, done.RecoveryCodes
}

// signInWithCode signs name in, in a new browser, with the password and a code.
func (h *harness) signInWithCode(name string, code map[string]string) (*browser, SignInStep) {
	h.t.Helper()
	b := h.browser()
	h.clock.Add(time.Second)
	if step := decode[SignInStep](h.t, b.post("/api/v1/auth/login/password", map[string]string{"username": name, "password": passwordOf(name)})); step.Next != "mfa" {
		h.t.Fatalf("the sign-in of %s goes on with %q", name, step.Next)
	}
	return b, decode[SignInStep](h.t, b.post("/api/v1/auth/login/mfa", code))
}

// ticket asks for a ticket with a code of seed.
func (b *browser) ticket(seed []byte) FactorTicket {
	b.h.t.Helper()
	return decode[FactorTicket](b.h.t, b.post(factorPath, map[string]string{"code": b.h.code(seed), "for": "test"}))
}

// wrongCode is a code that seed does not give now.
func (h *harness) wrongCode(seed []byte) string { return h.wrongCodes(seed, 1)[0] }

// wrongCodes are n codes that seed does not give now.
func (h *harness) wrongCodes(seed []byte, n int) []string {
	now := totp.StepAt(h.clock.Now())
	var valid, out []string
	for i := int64(-2); i <= 2; i++ {
		valid = append(valid, totp.CodeAt(seed, now+i))
	}
	for i := 0; len(out) < n; i++ {
		if c := fmt.Sprintf("%06d", i*111); !slices.Contains(valid, c) {
			out = append(out, c)
		}
	}
	return out
}

// accessChange is a change of who gets in or what they may do.
type accessChange struct {
	name string
	// route is its entry in AdminRoutes.
	route string
	// do sends it.
	do func(b *browser) *httptest.ResponseRecorder
	// status is that of a success.
	status int
	// asks says whether it wants the second factor again.
	asks bool
}

// accessChanges are every administration request that writes, on the objects of
// prepareChanges.
func accessChanges(h *harness) []accessChange {
	reason := map[string]any{"reason": "a test of the factor"}
	binding := func(role string) map[string]any {
		return map[string]any{"role": role, "namespaces": []string{"team-a"}, "subjects": []map[string]string{{"kind": "User", "name": "nina"}}}
	}
	return []accessChange{
		{"making a role binding", "POST /api/v1/rolebindings", func(b *browser) *httptest.ResponseRecorder {
			body := binding("viewer")
			body["name"] = "new-binding"
			return b.post("/api/v1/rolebindings", body)
		}, 201, true},
		{"making a role binding of a group", "POST /api/v1/rolebindings", func(b *browser) *httptest.ResponseRecorder {
			return b.post("/api/v1/rolebindings", map[string]any{"name": "group-binding", "role": "viewer", "namespaces": []string{"team-a"},
				"subjects": []map[string]string{{"kind": "Group", "provider": "corp", "name": "everybody"}}})
		}, 201, true},
		{"changing a role binding", "PUT /api/v1/rolebindings/{name}", func(b *browser) *httptest.ResponseRecorder {
			body := binding("operator")
			body["resourceVersion"] = h.binding("kept").ResourceVersion
			return b.put("/api/v1/rolebindings/kept", body)
		}, 200, true},
		{"deleting a role binding", "DELETE /api/v1/rolebindings/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.del("/api/v1/rolebindings/gone")
		}, 204, false},
		{"making a user", "POST /api/v1/users", func(b *browser) *httptest.ResponseRecorder {
			return b.post("/api/v1/users", map[string]string{"name": "newcomer"})
		}, 201, true},
		{"enabling a user", "PATCH /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.patch("/api/v1/users/disabled", map[string]any{"disabled": false, "reason": "back again"})
		}, 200, true},
		{"disabling a user", "PATCH /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.patch("/api/v1/users/oscar", map[string]any{"disabled": true, "reason": "left the team"})
		}, 200, false},
		{"renaming a user", "PATCH /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.patch("/api/v1/users/nina", map[string]any{"displayName": "Nina Example", "email": "nina@example.com"})
		}, 200, false},
		{"resetting a password", "POST /api/v1/users/{name}/password-reset", func(b *browser) *httptest.ResponseRecorder {
			return b.post("/api/v1/users/nina/password-reset", reason)
		}, 200, true},
		{"resetting a second factor", "POST /api/v1/users/{name}/mfa-reset", func(b *browser) *httptest.ResponseRecorder {
			return b.post("/api/v1/users/nina/mfa-reset", reason)
		}, 200, true},
		{"reactivating a user", "POST /api/v1/users/{name}/reactivate", func(b *browser) *httptest.ResponseRecorder {
			return b.post("/api/v1/users/sleepy/reactivate", reason)
		}, 204, true},
		{"unlocking a user", "POST /api/v1/users/{name}/unlock", func(b *browser) *httptest.ResponseRecorder {
			return b.post("/api/v1/users/nina/unlock", reason)
		}, 204, false},
		{"signing a user out", "POST /api/v1/users/{name}/sign-out", func(b *browser) *httptest.ResponseRecorder {
			return b.post("/api/v1/users/nina/sign-out", reason)
		}, 204, false},
		{"deleting a user", "DELETE /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.del("/api/v1/users/leaver?reason=left+the+team")
		}, 204, false},
		{"deleting a disabled local user", "DELETE /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.del("/api/v1/users/shut?reason=left+the+team")
		}, 204, false},
		{"deleting a user of a provider", "DELETE /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.del("/api/v1/users/corp-active?reason=left+the+team")
		}, 204, false},
		// The provider signs them in again as a new user, whom nothing keeps out.
		{"deleting a disabled user of a provider", "DELETE /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.del("/api/v1/users/corp-disabled?reason=left+the+team")
		}, 204, true},
		{"deleting an inactive user of a provider", "DELETE /api/v1/users/{name}", func(b *browser) *httptest.ResponseRecorder {
			return b.del("/api/v1/users/corp-sleepy?reason=left+the+team")
		}, 204, true},
		{"ending a session", "DELETE /api/v1/sessions/{name}", func(b *browser) *httptest.ResponseRecorder {
			for _, s := range h.sessionRecords() {
				if s.Spec.User != nil && s.Spec.User.Name == "vera" {
					return b.del("/api/v1/sessions/" + s.Name)
				}
			}
			h.t.Fatal("no session of vera")
			return nil
		}, 204, false},
	}
}

// prepareChanges makes what accessChanges change.
func (h *harness) prepareChanges() {
	h.t.Helper()
	for _, name := range []string{"nina", "oscar", "leaver", "disabled", "shut", "sleepy"} {
		h.localUser(name, passwordOf(name))
	}
	for _, name := range []string{"active", "disabled", "sleepy"} {
		u := &authv1alpha1.MeshiUser{
			ObjectMeta: metav1.ObjectMeta{Name: "corp-" + name, Namespace: testNS},
			Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserExternal, External: &authv1alpha1.ExternalIdentity{Provider: "corp", Subject: "sub-" + name}},
		}
		if name == "sleepy" {
			u.CreationTimestamp = metav1.NewTime(h.clock.Now().Add(-91 * 24 * time.Hour))
		}
		if err := h.api.Create(h.ctx, u); err != nil {
			h.t.Fatal(err)
		}
	}
	for _, name := range []string{"disabled", "shut", "corp-disabled"} {
		u := h.user(name)
		u.Spec.Disabled = true
		if err := h.api.Update(h.ctx, u); err != nil {
			h.t.Fatal(err)
		}
	}
	u := h.user("sleepy")
	u.Status.State = authv1alpha1.UserInactive
	if err := h.api.Status().Update(h.ctx, u); err != nil {
		h.t.Fatal(err)
	}
	h.person("vera")
	h.bind("kept", authz.RoleViewer, []string{"team-a"}, userSubject("nina"))
	h.bind("gone", authz.RoleViewer, []string{"team-a"}, userSubject("nina"))
}

// changed are the events of changes.
func (h *harness) changed() int {
	n := 0
	for _, name := range []string{
		audit.BindingCreated, audit.BindingUpdated, audit.BindingDeleted, audit.UserCreated, audit.UserUpdated, audit.UserEnabled,
		audit.UserDisabled, audit.UserDeleted, audit.UserReactivated, audit.PasswordReset, audit.MFAReset,
	} {
		n += len(h.events(name))
	}
	return n
}

// TestWhatAsksAgain: whatever lets somebody in or gives a right wants the
// second factor again, nothing else does, and no route that writes is left out
// here.
func TestWhatAsksAgain(t *testing.T) {
	h, root, seed, _ := newFactorHarness(t)
	h.prepareChanges()
	changes := accessChanges(h)
	for _, r := range h.svc.AdminRoutes() {
		route := r.Method + " " + r.Path
		if r.Method != http.MethodGet && !slices.ContainsFunc(changes, func(c accessChange) bool { return c.route == route }) {
			t.Errorf("%s writes, and nobody decided here whether it asks for the second factor", route)
		}
	}
	for _, c := range changes {
		if !c.asks {
			expectStatus(t, c.do(root), c.status)
			continue
		}
		before := h.changed()
		e := errorOf(t, c.do(root), http.StatusForbidden, authz.CodeSecondFactorRequired)
		if e.Reason != FactorByCode || !strings.Contains(e.Message, "Nothing was changed.") || !strings.Contains(e.Message, "authenticator app") ||
			!strings.Contains(e.Message, "15 minutes") || !strings.Contains(e.Message, "reload the page") {
			t.Errorf("%s: %+v", c.name, e)
		}
		if ev := h.lastEvent(audit.AccessDenied); ev.Reason != authz.CodeSecondFactorRequired || ev.Actor.Name != "user:root" || ev.Actor.SessionID == "" {
			t.Errorf("%s: access.denied %+v", c.name, ev)
		}
		if h.changed() != before {
			t.Errorf("%s: something was changed without the factor", c.name)
		}
	}
	if h.user("newcomer") != nil || !h.user("disabled").Spec.Disabled {
		t.Error("a user was made or enabled without the factor")
	}
	root.factor = root.ticket(seed).Ticket
	for _, c := range changes {
		if c.asks {
			if rr := c.do(root); rr.Code != c.status {
				t.Errorf("%s with a ticket: %d %s", c.name, rr.Code, rr.Body.String())
			}
		}
	}
}

// TestAsksLast: nobody types a code for what is refused anyway, or changes
// nothing.
func TestAsksLast(t *testing.T) {
	h, root, _, _ := newFactorHarness(t)
	h.localUser("nina", passwordOf("nina"))
	h.bind("kept", authz.RoleViewer, []string{"team-a"}, userSubject("nina"))
	kept := h.binding("kept")
	reason := map[string]any{"reason": "a test of the factor"}
	same := map[string]any{"role": "viewer", "namespaces": []string{"team-a"}, "subjects": []map[string]string{{"kind": "User", "name": "nina"}},
		"resourceVersion": kept.ResourceVersion}
	expectStatus(t, root.put("/api/v1/rolebindings/kept", same), http.StatusOK)
	expectStatus(t, root.patch("/api/v1/users/nina", map[string]any{"disabled": false, "reason": "nothing to do"}), http.StatusOK)
	for name, tc := range map[string]struct {
		rr     *httptest.ResponseRecorder
		status int
		code   string
	}{
		"a binding of oneself": {root.post("/api/v1/rolebindings", map[string]any{"name": "mine", "role": "viewer", "namespaces": []string{"team-a"},
			"subjects": []map[string]string{{"kind": "User", "name": "root"}}}), 403, authz.CodeSelfGrant},
		"a binding of nobody": {root.post("/api/v1/rolebindings", map[string]any{"name": "x", "role": "viewer", "namespaces": []string{"team-a"},
			"subjects": []map[string]string{{"kind": "User", "name": "nobody"}}}), 422, authz.CodeUnknownUser},
		"an older version": {root.put("/api/v1/rolebindings/kept", map[string]any{"role": "operator", "namespaces": []string{"team-a"},
			"subjects": []map[string]string{{"kind": "User", "name": "nina"}}, "resourceVersion": "999"}), 409, codeConflict},
		"a name that is none":  {root.post("/api/v1/users", map[string]string{"name": "Not_A_Name"}), 422, codeInvalid},
		"a user who is not":    {root.post("/api/v1/users/nobody/password-reset", reason), 404, codeNotFound},
		"one's own password":   {root.post("/api/v1/users/root/password-reset", reason), 403, authz.CodeForbidden},
		"a reset, no reason":   {root.post("/api/v1/users/nina/mfa-reset", map[string]string{}), 422, codeInvalid},
		"enabling, no reason":  {root.patch("/api/v1/users/nina", map[string]any{"disabled": false}), 422, codeInvalid},
		"reactivating, nobody": {root.post("/api/v1/users/nobody/reactivate", reason), 404, codeNotFound},
	} {
		if e := (apiError{}); tc.rr.Code != tc.status {
			t.Errorf("%s: %d %s", name, tc.rr.Code, tc.rr.Body.String())
		} else if e = expectError(t, tc.rr, tc.status, tc.code); e.Error.Reason == FactorByCode {
			t.Errorf("%s: %+v", name, e)
		}
	}
}

// corpAdmin signs alice in at the provider corp, where she shows a second
// factor, as a user-admin.
func (h *harness) corpAdmin() *browser {
	h.t.Helper()
	b := h.browser()
	redirect(h.t, b.providerSignIn("corp", "alice", ""))
	if s := decode[Session](h.t, b.get("/api/v1/session")); !s.Principal.MFA || !slices.Contains(s.Permissions["*"], string(authz.AccessManage)) {
		h.t.Fatalf("alice is %+v with %v", s.Principal, s.Permissions)
	}
	return b
}

// TestWhoCannotProveIt: whoever has no way to a ticket goes on as before, and
// reads why there is none. While meshi gives terminals they are refused, and
// whoever has a way is asked in both.
func TestWhoCannotProveIt(t *testing.T) {
	corp := func(change func(*config.ResolvedProvider)) func(*harness) *browser {
		return func(h *harness) *browser {
			change(&h.cfg.Providers[0])
			return h.corpAdmin()
		}
	}
	for _, tc := range []struct {
		name string
		who  func(*harness) *browser
		why  string
		says string
	}{
		{"a local user without an app", (*harness).administrator, FactorNoApp, "account menu"},
		{"Google", corp(func(p *config.ResolvedProvider) { p.Preset, p.MaxAuthAge = config.PresetGoogle, time.Hour }), FactorProvider, "Example Corp"},
		{"GitHub", corp(func(p *config.ResolvedProvider) { p.Preset, p.MaxAuthAge = config.PresetGitHub, time.Hour }), FactorProvider, "Example Corp"},
		{"a provider without maxAuthAge", corp(func(*config.ResolvedProvider) {}), FactorNoMaxAuthAge, "maxAuthAge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAdminHarness(t)
			terminals := false
			h.svc.terminals = func() bool { return terminals }
			h.prepareChanges()
			b := tc.who(h)
			e := errorOf(t, b.post(factorPath, map[string]string{}), http.StatusForbidden, authz.CodeSecondFactorUnavailable)
			if e.Reason != tc.why || !strings.Contains(e.Message, tc.says) {
				t.Errorf("the route says %+v", e)
			}
			terminals = true
			for _, c := range accessChanges(h) {
				if !c.asks {
					continue
				}
				e := errorOf(t, c.do(b), http.StatusForbidden, authz.CodeSecondFactorUnavailable)
				if e.Reason != tc.why || !strings.Contains(e.Message, tc.says) || !strings.Contains(e.Message, "Nothing was changed.") || !strings.Contains(e.Message, "terminals") {
					t.Errorf("%s while there are terminals: %+v", c.name, e)
				}
			}
			terminals = false
			for _, c := range accessChanges(h) {
				if rr := c.do(b); rr.Code != c.status {
					t.Errorf("%s: %d %s", c.name, rr.Code, rr.Body.String())
				}
			}
			if n := len(h.events(audit.MFAFailure)); n != 0 {
				t.Errorf("%d auth.mfa.failure events of who has no second factor", n)
			}
		})
	}
	t.Run("no second factor shown", func(t *testing.T) {
		h := newAdminHarness(t)
		h.cfg.Providers[0].MaxAuthAge = time.Hour
		b := h.browser()
		redirect(t, b.providerSignIn("corp", "bob", ""))
		if e := errorOf(t, b.post(factorPath, map[string]string{}), http.StatusForbidden, authz.CodeSecondFactorUnavailable); e.Reason != FactorNotShown {
			t.Errorf("%+v", e)
		}
	})
	// Whoever was asked before their provider was taken out of auth.yaml is not
	// free of the question by it: the provider may be out because somebody else
	// has it.
	t.Run("a provider that is gone", func(t *testing.T) {
		h := newAdminHarness(t)
		h.cfg.Providers[0].MaxAuthAge = 15 * time.Minute
		h.prepareChanges()
		alice, bob := h.corpAdmin(), h.browser()
		redirect(t, bob.providerSignIn("corp", "bob", ""))
		h.bind("bob-admin", authz.RoleAdmin, []string{"*"}, userSubject("corp-bob"))
		h.bind("bob-user-admin", authz.RoleUserAdmin, []string{"*"}, userSubject("corp-bob"))
		h.cfg.Providers = h.cfg.Providers[1:]
		for _, c := range accessChanges(h) {
			if !c.asks {
				continue
			}
			before := h.changed()
			e := errorOf(t, c.do(alice), http.StatusForbidden, authz.CodeSecondFactorUnavailable)
			if e.Reason != FactorProviderGone || !strings.Contains(e.Message, "Nothing was changed.") || !strings.Contains(e.Message, "auth.yaml") || strings.Contains(e.Message, "terminals") {
				t.Errorf("%s: %+v", c.name, e)
			}
			if h.changed() != before {
				t.Errorf("%s: something was changed", c.name)
			}
		}
		if e := errorOf(t, alice.post(factorPath, map[string]string{}), http.StatusForbidden, authz.CodeSecondFactorUnavailable); e.Reason != FactorProviderGone {
			t.Errorf("the route says %+v", e)
		}
		// Bob showed no second factor, and was not asked before either.
		for _, c := range accessChanges(h) {
			if rr := c.do(bob); rr.Code != c.status {
				t.Errorf("%s by who was never asked: %d %s", c.name, rr.Code, rr.Body.String())
			}
		}
	})
	t.Run("shared tokens", func(t *testing.T) {
		h := newAdminHarness(t)
		tab := h.browser()
		signedInWithToken(t, tab, adminToken)
		for _, b := range []*browser{tab, h.bearer(adminToken)} {
			if e := errorOf(t, b.post(factorPath, map[string]string{}), http.StatusForbidden, authz.CodeSecondFactorUnavailable); e.Reason != FactorSharedToken {
				t.Errorf("%+v", e)
			}
		}
	})
	t.Run("nobody", func(t *testing.T) {
		h := newAdminHarness(t)
		errorOf(t, h.browser().post(factorPath, map[string]string{}), http.StatusUnauthorized, authz.CodeUnauthorized)
	})
}

// TestTicketOfASignIn: a sign-in with a code gives a ticket with its last
// answer, one with a recovery code does not, and the new app after it does.
func TestTicketOfASignIn(t *testing.T) {
	h, _, seed, codes := newFactorHarness(t)
	h.localUser("nina", passwordOf("nina"))
	newUser := func(b *browser, name string) *httptest.ResponseRecorder {
		return b.post("/api/v1/users", map[string]string{"name": name})
	}

	b, step := h.signInWithCode("root", map[string]string{"code": h.code(seed)})
	if step.Next != "done" || step.Factor == nil {
		t.Fatalf("a sign-in with a code: %q, a ticket: %v", step.Next, step.Factor != nil)
	}
	if want := h.clock.Now().Add(15 * time.Minute); !step.Factor.ValidUntil.Equal(want) {
		t.Errorf("it counts until %s, want %s", step.Factor.ValidUntil, want)
	}
	expectError(t, newUser(b, "one"), http.StatusForbidden, authz.CodeSecondFactorRequired)
	b.factor = step.Factor.Ticket
	expectStatus(t, newUser(b, "one"), http.StatusCreated)

	lost, step := h.signInWithCode("root", map[string]string{"recoveryCode": codes[0]})
	if step.Next != "done" || step.Factor != nil || step.NewAppTicket == "" {
		t.Fatalf("a sign-in with a recovery code: %q, a ticket: %v", step.Next, step.Factor != nil)
	}
	expectError(t, newUser(lost, "two"), http.StatusForbidden, authz.CodeSecondFactorRequired)
	// The ticket for a new app is none for anything else.
	lost.factor = step.NewAppTicket
	expectError(t, newUser(lost, "two"), http.StatusForbidden, authz.CodeSecondFactorRequired)
	// Neither does a recovery code count here, and it stays unused.
	h.clock.Add(time.Second)
	if e := errorOf(t, lost.post(factorPath, map[string]string{"code": codes[1]}), http.StatusUnprocessableEntity, codeInvalid); !strings.Contains(e.Message, "recovery code") {
		t.Errorf("%+v", e)
	}
	enr := decode[TOTPEnrollment](t, lost.post("/api/v1/session/mfa/totp/recovered", map[string]string{"ticket": step.NewAppTicket}))
	h.secret(enr.Secret)
	seed2, err := totp.DecodeSeed(enr.Secret)
	if err != nil {
		t.Fatal(err)
	}
	done := decode[RecoveryCodes](t, lost.post("/api/v1/session/mfa/totp/confirm", map[string]string{"code": h.code(seed2)}))
	h.secret(done.RecoveryCodes...)
	if done.Factor == nil {
		t.Fatal("the first code of the new app gave no ticket")
	}
	lost.factor = done.Factor.Ticket
	expectStatus(t, newUser(lost, "two"), http.StatusCreated)

	// Without an app there is no ticket.
	nina := h.browser()
	if step := decode[SignInStep](t, nina.post("/api/v1/auth/login/password", map[string]string{"username": "nina", "password": passwordOf("nina")})); step.Factor != nil {
		t.Error("a sign-in with a password alone gave a ticket")
	}
}

// TestTicketCountsFromTheCode: a sign-in that asks for a new password after the
// code counts from the code.
func TestTicketCountsFromTheCode(t *testing.T) {
	h, _, seed, _ := newFactorHarness(t)
	u := h.user("root")
	u.Status.Password.MustChange = true
	if err := h.api.Status().Update(h.ctx, u); err != nil {
		t.Fatal(err)
	}
	b, step := h.signInWithCode("root", map[string]string{"code": h.code(seed)})
	if step.Next != "password-change" || step.Factor != nil {
		t.Fatalf("next %q, a ticket: %v", step.Next, step.Factor != nil)
	}
	at := h.clock.Now()
	h.clock.Add(5 * time.Minute)
	h.secret("Plum-lantern-Quartz-4821")
	step = decode[SignInStep](t, b.post("/api/v1/auth/login/password-change", map[string]string{"newPassword": "Plum-lantern-Quartz-4821"}))
	if step.Next != "done" || step.Factor == nil || !step.Factor.ValidUntil.Equal(at.Add(15*time.Minute)) {
		t.Fatalf("%+v, the code was at %s", step, at)
	}
	b.factor = step.Factor.Ticket
	expectStatus(t, b.post("/api/v1/users", map[string]string{"name": "one"}), http.StatusCreated)
}

// TestTicketHolds: what a ticket is good for, and what ends it.
func TestTicketHolds(t *testing.T) {
	// asks says whether root is asked for a code although the request has the
	// ticket.
	asks := func(t *testing.T, b *browser, ticket string, name string) bool {
		t.Helper()
		b.factor = ticket
		rr := b.post("/api/v1/users", map[string]string{"name": name})
		if rr.Code == http.StatusCreated {
			return false
		}
		expectError(t, rr, http.StatusForbidden, authz.CodeSecondFactorRequired)
		return true
	}
	t.Run("time", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed)
		if !k.ValidUntil.Equal(h.clock.Now().Add(15 * time.Minute)) {
			t.Errorf("valid until %s", k.ValidUntil)
		}
		b.pass(15*time.Minute - time.Second)
		if asks(t, b, k.Ticket, "one") {
			t.Error("asked a second before the end")
		}
		h.clock.Add(time.Second)
		if !asks(t, b, k.Ticket, "two") {
			t.Error("a ticket that ran out counted")
		}
	})
	t.Run("the setting", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		set := func(d time.Duration) {
			c := *h.cfg
			c.File.Sessions.CodeValidFor = metav1.Duration{Duration: d}
			h.svc.SetConfig(&c)
		}
		short := b.ticket(seed).Ticket
		set(time.Hour)
		long := b.ticket(seed)
		if !long.ValidUntil.Equal(h.clock.Now().Add(time.Hour)) {
			t.Errorf("valid until %s", long.ValidUntil)
		}
		b.pass(16 * time.Minute)
		if !asks(t, b, short, "one") {
			t.Error("raising the setting brought an old ticket back")
		}
		if asks(t, b, long.Ticket, "one") {
			t.Error("a ticket for an hour ran out after 16 minutes")
		}
		set(15 * time.Minute)
		if !asks(t, b, long.Ticket, "two") {
			t.Error("lowering the setting left an old ticket")
		}
	})
	t.Run("another session", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed).Ticket
		other, _ := h.signInWithCode("root", map[string]string{"code": h.code(seed)})
		if !asks(t, other, k, "one") {
			t.Error("a ticket counted in another session of the same person")
		}
		if asks(t, b, k, "one") {
			t.Error("a ticket did not count in its own session")
		}
	})
	t.Run("another user", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed).Ticket
		h.bind("second-admin", authz.RoleUserAdmin, []string{"*"}, userSubject("ada"))
		ada := h.person("ada")
		ada.newApp("ada")
		if !asks(t, ada, k, "one") {
			t.Error("a ticket counted for another user")
		}
	})
	t.Run("the account is locked", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed).Ticket
		u := h.user("root")
		until := metav1.NewTime(h.clock.Now().Add(30 * time.Minute))
		u.Status.LockedUntil = &until
		if err := h.api.Status().Update(h.ctx, u); err != nil {
			t.Fatal(err)
		}
		if asks(t, b, k, "one") {
			t.Error("a lock ended the ticket: whoever types wrong passwords closes an administrator's work")
		}
		e := errorOf(t, b.post(factorPath, map[string]string{"code": h.code(seed)}), http.StatusUnauthorized, authz.CodeInvalidCredentials)
		if !strings.Contains(e.Message, "no code is accepted meanwhile") {
			t.Errorf("a code while locked: %+v", e)
		}
		if ev := h.lastEvent(audit.MFAFailure); ev.Reason != "locked" || ev.Actor.Name != "user:root" {
			t.Errorf("%+v", ev)
		}
	})
	t.Run("a new password", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed).Ticket
		h.secret("Plum-lantern-Quartz-4821")
		expectStatus(t, b.post("/api/v1/session/password", map[string]string{
			"currentPassword": passwordOf("root"), "newPassword": "Plum-lantern-Quartz-4821", "code": h.code(seed),
		}), http.StatusNoContent)
		if !asks(t, b, k, "one") {
			t.Error("a ticket from before a new password counted")
		}
	})
	t.Run("a new app", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed).Ticket
		enr := decode[TOTPEnrollment](t, b.post("/api/v1/session/mfa/totp", map[string]string{"password": passwordOf("root"), "code": h.code(seed)}))
		h.secret(enr.Secret)
		seed2, err := totp.DecodeSeed(enr.Secret)
		if err != nil {
			t.Fatal(err)
		}
		done := decode[RecoveryCodes](t, b.post("/api/v1/session/mfa/totp/confirm", map[string]string{"code": h.code(seed2)}))
		h.secret(done.RecoveryCodes...)
		if !asks(t, b, k, "one") {
			t.Error("a ticket from before a new app counted")
		}
		if asks(t, b, done.Factor.Ticket, "one") {
			t.Error("the ticket of the new app did not count")
		}
	})
	// What the page's session cannot show: each field of the ticket is
	// checked for itself, against the user as they are now.
	t.Run("each field", func(t *testing.T) {
		h, b, _, _ := newFactorHarness(t)
		u, now := h.user("root"), h.clock.Now()
		good := factorTicket{Session: b.sessionName(), User: "root", UID: u.UID, Generation: u.Status.CredentialGeneration, Proof: proofCode,
			At: now.Unix(), Until: now.Add(15 * time.Minute).Unix()}
		seal := func(s *session.Sealer, purpose keyring.Purpose, name string, k factorTicket) string {
			v, err := s.Seal(purpose, name, k)
			if err != nil {
				t.Fatal(err)
			}
			h.secret(v)
			return v
		}
		if asks(t, b, seal(h.sessions.Sealer(), keyring.FactorSeal, FactorHeader, good), "good") {
			t.Fatal("the ticket all others differ from does not count")
		}
		// sealerFrom is that of another meshi, whose key is from at.
		sealerFrom := func(at time.Time) *session.Sealer {
			ring := keyring.New(keyring.Options{Store: memory.New(secrets.Kubernetes), Now: func() time.Time { return at }})
			if err := ring.Load(h.ctx); err != nil {
				t.Fatal(err)
			}
			return session.NewSealer(ring, h.clock.Now)
		}
		with := func(change func(*factorTicket)) string {
			k := good
			change(&k)
			return seal(h.sessions.Sealer(), keyring.FactorSeal, FactorHeader, k)
		}
		for name, v := range map[string]string{
			"nothing":              "",
			"no ticket":            "v1.k-x.abc",
			"another session":      with(func(k *factorTicket) { k.Session = "s-01hzzzzzzzzzzzzzzzzzzzzzzz" }),
			"no session":           with(func(k *factorTicket) { k.Session = "" }),
			"another name":         with(func(k *factorTicket) { k.User = "vera" }),
			"a user made again":    with(func(k *factorTicket) { k.UID = types.UID("another") }),
			"an older generation":  with(func(k *factorTicket) { k.Generation-- }),
			"a proof long ago":     with(func(k *factorTicket) { k.At = now.Add(-15 * time.Minute).Unix() }),
			"a proof to come":      with(func(k *factorTicket) { k.At = now.Add(2 * time.Minute).Unix() }),
			"an end that is past":  with(func(k *factorTicket) { k.Until = now.Unix() }),
			"another key":          seal(sealerFrom(now.Add(-time.Hour)), keyring.FactorSeal, FactorHeader, good),
			"another purpose":      seal(h.sessions.Sealer(), keyring.StepSeal, FactorHeader, good),
			"another name of seal": seal(h.sessions.Sealer(), keyring.FactorSeal, "X-Meshi-Page", good),
		} {
			if !asks(t, b, v, "never") {
				t.Errorf("%s: it counted", name)
			}
		}
		// A key that is newer than all of the ring may be one that another
		// replica just made: meshi cannot tell now, and lets nobody through.
		b.factor = seal(sealerFrom(now.Add(time.Hour)), keyring.FactorSeal, FactorHeader, good)
		expectError(t, b.post("/api/v1/users", map[string]string{"name": "never"}), http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	})
	// A replica that has not seen a change yet still takes the session, and
	// must not take the ticket.
	t.Run("a cache that is behind", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed).Ticket
		stale := &staleUsers{Client: h.api, held: map[string]*authv1alpha1.MeshiUser{"root": h.user("root")}}
		h.svc.client = stale
		u := h.user("root")
		principal := func() *authz.Principal {
			return &authz.Principal{Name: "user:root", Kind: authz.KindUser, Method: authz.MethodLocal, User: "root", UserUID: stale.held["root"].UID, SessionID: b.sessionName()}
		}
		p := principal()
		req := httptest.NewRequest(http.MethodPost, publicHTTPS+"/api/v1/users", nil)
		req.Header.Set(FactorHeader, k)
		if err := h.svc.CheckFactor(req, p); err != nil {
			t.Fatalf("before the change: %v", err)
		}
		u.Status.CredentialGeneration++
		if err := h.api.Status().Update(h.ctx, u); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.CheckFactor(req, p); err == nil {
			t.Error("a ticket counted after the credentials changed elsewhere")
		}
		u.Spec.Disabled = true
		if err := h.api.Update(h.ctx, u); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.CheckFactor(req, p); errorCode(err) != authz.CodeSessionEnded {
			t.Errorf("a user disabled elsewhere: %v", err)
		}
	})
	t.Run("no keyring", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		k := b.ticket(seed).Ticket
		p := &authz.Principal{Kind: authz.KindUser, Method: authz.MethodLocal, User: "root", UserUID: h.user("root").UID, SessionID: b.sessionName()}
		h.svc.sessions = session.NewStore(session.Options{Namespace: testNS, Client: h.api, APIReader: h.api,
			Keys: keyring.New(keyring.Options{Store: h.store, Now: h.clock.Now}), Now: h.clock.Now})
		req := httptest.NewRequest(http.MethodPost, publicHTTPS+"/api/v1/users", nil)
		req.Header.Set(FactorHeader, k)
		if err := h.svc.CheckFactor(req, p); errorCode(err) != authz.CodeAuthUnavailable {
			t.Errorf("without a keyring: %v", err)
		}
	})
}

// TestGuessingACode: a code is no easier to guess here than at the sign-in.
func TestGuessingACode(t *testing.T) {
	t.Run("the lock", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		used := h.code(seed)
		decode[FactorTicket](t, b.post(factorPath, map[string]string{"code": used}))
		for i := 1; i <= 10; i++ {
			h.clock.Add(time.Second)
			e := errorOf(t, b.post(factorPath, map[string]string{"code": h.wrongCode(seed), "for": "new-user"}), http.StatusUnauthorized, authz.CodeInvalidCredentials)
			if !strings.Contains(e.Message, "10 failed attempts") || !strings.Contains(e.Message, "30 minutes") {
				t.Errorf("wrong code %d: %+v", i, e)
			}
		}
		if !local.Locked(h.user("root"), h.clock.Now()) {
			t.Fatal("10 wrong codes did not lock the account")
		}
		// No code is looked at now: one that was used already gets the same
		// answer as a right one.
		h.clock.Add(time.Second)
		for _, code := range []string{used, h.code(seed)} {
			expectError(t, b.post(factorPath, map[string]string{"code": code}), http.StatusUnauthorized, authz.CodeInvalidCredentials)
			if ev := h.lastEvent(audit.MFAFailure); ev.Reason != "locked" {
				t.Errorf("%+v", ev)
			}
			h.clock.Add(time.Second)
		}
		// The session goes on, and so does what never asks.
		expectStatus(t, b.get("/api/v1/users"), http.StatusOK)
		h.clock.Add(31 * time.Minute)
		b, _ = h.signInWithCode("root", map[string]string{"code": h.code(seed)})
		b.factor = b.ticket(seed).Ticket
		expectStatus(t, b.post("/api/v1/users", map[string]string{"name": "one"}), http.StatusCreated)
	})
	// A user-admin unlocks whom they like without a question, themselves too.
	// So the lock alone would not stop whoever has nothing but their session.
	t.Run("who unlocks themselves", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		// What the person types right, or a second time, counts for nothing.
		for range 12 {
			code := map[string]string{"code": h.code(seed)}
			decode[FactorTicket](t, b.post(factorPath, code))
			b.pass(time.Second)
			expectError(t, b.post(factorPath, code), http.StatusConflict, authz.CodeCodeUsed)
			b.pass(time.Minute)
		}
		beside, _ := h.signInWithCode("root", map[string]string{"code": h.code(seed)})
		wrong := func() (n int) {
			for _, ev := range h.events(audit.MFAFailure) {
				if ev.Reason == "wrong_code" {
					n++
				}
			}
			return n
		}
		for i := 1; i <= 36; i++ {
			b.pass(30 * time.Second)
			beside.pass(time.Second)
			want := http.StatusUnauthorized
			if i > 10 {
				want = http.StatusForbidden
			}
			expectStatus(t, b.post(factorPath, map[string]string{"code": h.wrongCode(seed)}), want)
			if i%9 == 0 {
				expectStatus(t, b.post("/api/v1/users/root/unlock", map[string]string{"reason": "it was me"}), http.StatusNoContent)
			}
		}
		if n := wrong(); n != 10 || local.Locked(h.user("root"), h.clock.Now()) {
			t.Fatalf("%d wrong codes of one session were looked at, want 10", n)
		}
		// The right one is not looked at any more, and lets nobody in.
		b.pass(30 * time.Second)
		e := errorOf(t, b.post(factorPath, map[string]string{"code": h.code(seed)}), http.StatusForbidden, authz.CodeSecondFactorUnavailable)
		if e.Reason != FactorTooManyCodes || !strings.Contains(e.Message, "10 wrong codes") || !strings.Contains(e.Message, "Sign in again") {
			t.Errorf("%+v", e)
		}
		if ev := h.lastEvent(audit.MFAFailure); ev.Reason != "too_many_codes" || ev.Actor.SessionID != b.sessionName() {
			t.Errorf("%+v", ev)
		}
		// Another change of auth.yaml forgets nothing of it.
		if err := h.local.SetConfig(h.cfg); err != nil {
			t.Fatal(err)
		}
		b.pass(30 * time.Second)
		expectError(t, b.post(factorPath, map[string]string{"code": h.code(seed)}), http.StatusForbidden, authz.CodeSecondFactorUnavailable)
		expectError(t, b.post("/api/v1/users", map[string]string{"name": "one"}), http.StatusForbidden, authz.CodeSecondFactorRequired)
		// The session goes on, and the person proves it in another one of theirs,
		// or in a new one.
		expectStatus(t, b.get("/api/v1/users"), http.StatusOK)
		beside.ticket(seed)
		again, step := h.signInWithCode("root", map[string]string{"code": h.code(seed)})
		again.factor = step.Factor.Ticket
		expectStatus(t, again.post("/api/v1/users", map[string]string{"name": "one"}), http.StatusCreated)
	})
	t.Run("the throttle", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		code := ""
		for i := 0; i < 40 && code != authz.CodeTooManyFailures; i++ {
			h.clock.Add(2 * time.Second)
			rr := b.post(factorPath, map[string]string{"code": h.wrongCode(seed)})
			if rr.Code == http.StatusTooManyRequests {
				code = authz.CodeTooManyFailures
				if rr.Header().Get("Retry-After") == "" {
					t.Error("429 without Retry-After")
				}
			}
		}
		if code == "" {
			t.Fatal("40 wrong codes in a row from one address were all checked")
		}
		h.clock.Add(2 * time.Second)
		expectError(t, b.post(factorPath, map[string]string{"code": h.code(seed)}), http.StatusTooManyRequests, authz.CodeTooManyFailures)
	})
	t.Run("many at once", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		wrong := h.wrongCodes(seed, 20)
		h.clock.Add(time.Second)
		codes := b.atOnce(20, func(i int) any { return map[string]string{"code": wrong[i]} })
		if codes[http.StatusUnauthorized] != 1 || codes[http.StatusTooManyRequests] != 19 {
			t.Errorf("20 codes at once: %v", codes)
		}
	})
	t.Run("one code, once", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		code := map[string]string{"code": h.code(seed)}
		decode[FactorTicket](t, b.post(factorPath, code))
		h.clock.Add(time.Second)
		e := errorOf(t, b.post(factorPath, code), http.StatusConflict, authz.CodeCodeUsed)
		if e.Message != "This code was used already. Wait for the next one." {
			t.Errorf("%+v", e)
		}
		if n := h.user("root").Status.FailedAttempts; n != 0 {
			t.Errorf("a code that was used already counts towards the lock: %d", n)
		}
		if ev := h.lastEvent(audit.MFAFailure); ev.Reason != "code_used" {
			t.Errorf("%+v", ev)
		}
		// Nor does the code of the sign-in work again here, or the other way
		// round.
		in := h.code(seed)
		b2, _ := h.signInWithCode("root", map[string]string{"code": in})
		expectError(t, b2.post(factorPath, map[string]string{"code": in}), http.StatusConflict, authz.CodeCodeUsed)
		h.clock.Add(time.Second)
		here := h.code(seed)
		decode[FactorTicket](t, b2.post(factorPath, map[string]string{"code": here}))
		b3 := h.browser()
		h.clock.Add(time.Second)
		decode[SignInStep](t, b3.post("/api/v1/auth/login/password", map[string]string{"username": "root", "password": passwordOf("root")}))
		expectError(t, b3.post("/api/v1/auth/login/mfa", map[string]string{"code": here}), http.StatusUnauthorized, authz.CodeInvalidCredentials)
	})
	t.Run("two replicas at once", func(t *testing.T) {
		h, b, seed, _ := newFactorHarness(t)
		other := h.replica()
		for i := 0; i < 5; i++ {
			code := map[string]string{"code": h.code(seed)}
			var wg sync.WaitGroup
			got := make([]int, 2)
			for n, handler := range []http.Handler{h.handler, other} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					got[n] = b.via(handler, factorPath, code).Code
				}()
			}
			wg.Wait()
			slices.Sort(got)
			if !slices.Equal(got, []int{http.StatusOK, http.StatusConflict}) {
				t.Errorf("one code at two replicas at once: %v", got)
			}
		}
		// A ticket of one counts at the other.
		b.factor = b.ticket(seed).Ticket
		if rr := b.via(other, "/api/v1/users", map[string]string{"name": "one"}); rr.Code != http.StatusCreated {
			t.Errorf("a ticket of another replica: %d %s", rr.Code, rr.Body.String())
		}
	})
}

// via sends a POST of b to another replica.
func (b *browser) via(handler http.Handler, target string, body any) *httptest.ResponseRecorder {
	c := *b
	c.handler = handler
	return c.post(target, body)
}

// atOnce sends n requests for a ticket at once, and counts the answers.
func (b *browser) atOnce(n int, body func(i int) any) map[int]int {
	return b.atOnceTo(factorPath, n, body)
}

func (b *browser) atOnceTo(target string, n int, body func(i int) any) map[int]int {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = map[int]int{}
	)
	for i := range n {
		c := *b
		c.cookies = map[string]string{}
		for k, v := range b.cookies {
			c.cookies[k] = v
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := c.post(target, body(i))
			mu.Lock()
			defer mu.Unlock()
			out[rr.Code]++
		}()
	}
	wg.Wait()
	return out
}

// replica is the handler of another replica on the same objects and secrets.
func (h *harness) replica() http.Handler {
	h.t.Helper()
	ring := keyring.New(keyring.Options{Store: h.store, Now: h.clock.Now})
	if err := ring.Load(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	sessions := session.NewStore(session.Options{Namespace: testNS, Client: h.api, APIReader: h.api, Keys: ring, Recorder: h.rec, Log: h.logs.logger(), Now: h.clock.Now})
	throttle := token.NewThrottle(token.ThrottleOptions{Limit: 30, Now: h.clock.Now, Recorder: h.rec, Log: h.logs.logger()})
	ls, err := local.New(local.Options{
		Namespace: testNS, Client: h.api, APIReader: h.api, Secrets: h.store,
		Sealer:   local.StepCookie(sessions.Sealer(), func() string { return CookieName(session.StepCookie, h.cfg) }),
		Throttle: throttle, Bindings: h.authz, NameKey: ring, Recorder: h.rec, Log: h.logs.logger(),
		Now: h.clock.Now, Sleep: h.clock.Sleep, MinAnswerTime: -1,
		Hash: password.Options{Argon2: &password.Argon2Params{Memory: 8, Time: 1, Threads: 1}},
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := ls.SetConfig(h.cfg); err != nil {
		h.t.Fatal(err)
	}
	svc, err := New(Options{
		Namespace: testNS, Client: h.api, APIReader: h.api, Sessions: sessions, Tokens: h.tokens, Throttle: throttle,
		Bindings: h.authz, Providers: h.provs, Local: ls, NameKey: ring, Recorder: h.rec, Origin: apiserver.RequestOrigin,
		Log: h.logs.logger(), Now: h.clock.Now,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	svc.SetConfig(h.cfg)
	var routes []apiserver.Route
	for _, r := range append(svc.Routes(), svc.AdminRoutes()...) {
		routes = append(routes, apiserver.Route(r))
	}
	srv, err := apiserver.New(apiserver.Options{
		Client: h.api, Tokens: h.tokens, Throttle: throttle, Authenticator: svc.Authenticator(),
		Authorizer: h.authz, AuthRoutes: routes, AuthConfig: configSource{h.cfg}, Recorder: h.rec, Log: h.logs.logger(),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return srv.Handler()
}

// TestTicketOfAProvider: a person from a provider that shows a second factor
// and has maxAuthAge gets a ticket in the first minute after the sign-in, and
// is sent to another sign-in later.
func TestTicketOfAProvider(t *testing.T) {
	h := newAdminHarness(t)
	h.cfg.Providers[0].MaxAuthAge = 15 * time.Minute
	h.localUser("nina", passwordOf("nina"))
	b := h.corpAdmin()
	signedIn := h.clock.Now()
	reset := func() *httptest.ResponseRecorder {
		return b.post("/api/v1/users/nina/password-reset", map[string]string{"reason": "a test of the factor"})
	}
	e := errorOf(t, reset(), http.StatusForbidden, authz.CodeSecondFactorRequired)
	if e.Reason != FactorBySignIn || !strings.Contains(e.Message, "a sign-in with Example Corp") {
		t.Errorf("%+v", e)
	}
	// meshi has no app of theirs: a code is no proof, and is not taken for one.
	expectError(t, b.post(factorPath, map[string]string{"code": "123456"}), http.StatusUnprocessableEntity, codeInvalid)

	h.clock.Add(60 * time.Second)
	k := decode[FactorTicket](t, b.post(factorPath, map[string]string{"for": "sign-in"}))
	if !k.ValidUntil.Equal(signedIn.Add(15 * time.Minute)) {
		t.Errorf("valid until %s, signed in at %s: it counts from the sign-in", k.ValidUntil, signedIn)
	}
	ev := h.lastEvent(audit.MFASuccess)
	if ev.Actor.Name != "user:corp-alice" || ev.Actor.SessionID != b.sessionName() || ev.Details["factor"] != "provider" ||
		ev.Details["provider"] != "corp" || ev.Details["for"] != "sign-in" || ev.Target.Name != "corp-alice" {
		t.Errorf("%+v", ev)
	}
	b.factor = k.Ticket
	expectStatus(t, reset(), http.StatusOK)

	h.clock.Add(time.Second)
	e = errorOf(t, b.post(factorPath, map[string]string{}), http.StatusForbidden, authz.CodeSecondFactorUnavailable)
	if e.Reason != FactorBySignIn || !strings.Contains(e.Message, "Sign in again with Example Corp") {
		t.Errorf("a minute later: %+v", e)
	}
	h.clock.Add(14 * time.Minute)
	expectError(t, reset(), http.StatusForbidden, authz.CodeSecondFactorRequired)

	// Another sign-in from the same browser.
	redirect(t, b.providerSignIn("corp", "alice", ""))
	b.factor = decode[FactorTicket](t, b.post(factorPath, map[string]string{})).Ticket
	expectStatus(t, reset(), http.StatusOK)
}

// TestFactorForAndHost: what the proof is for goes to the audit log, in a form
// that cannot carry anything else, and an error does not repeat it.
func TestFactorForAndHost(t *testing.T) {
	h, b, seed, _ := newFactorHarness(t)
	decode[FactorTicket](t, b.post(factorPath, map[string]string{"code": h.code(seed), "for": "terminal", "host": "lab/web-1.example"}))
	ev := h.lastEvent(audit.MFASuccess)
	if ev.Actor.Name != "user:root" || ev.Actor.Method != "local" || ev.Actor.SessionID != b.sessionName() || ev.Target.Name != "root" ||
		ev.Details["for"] != "terminal" || ev.Details["host"] != "lab/web-1.example" || ev.Details["factor"] != "totp" || len(ev.Details) != 3 || ev.Source.Address == "" || ev.RequestID == "" {
		t.Errorf("%+v", ev)
	}
	h.clock.Add(time.Second)
	expectError(t, b.post(factorPath, map[string]string{"code": h.wrongCode(seed), "for": "terminal", "host": "lab/web-1"}), http.StatusUnauthorized, authz.CodeInvalidCredentials)
	ev = h.lastEvent(audit.MFAFailure)
	if ev.Actor.Name != "user:root" || ev.Actor.SessionID != b.sessionName() || ev.Reason != "wrong_code" || ev.Details["for"] != "terminal" || ev.Details["host"] != "lab/web-1" || len(ev.Details) != 3 {
		t.Errorf("%+v", ev)
	}
	n, wrong := len(h.rec.Events()), h.wrongCode(seed)
	for name, body := range map[string]map[string]string{
		"a code in the wrong field": {"code": wrong, "for": "654321"},
		"a line break":              {"code": wrong, "for": "a\nb"},
		"capitals":                  {"code": wrong, "for": "Terminal"},
		"too long":                  {"code": wrong, "for": strings.Repeat("a", 41)},
		"a host without a place":    {"code": wrong, "host": "web-1"},
		"a host with two":           {"code": wrong, "host": "lab/web-1/x"},
		"a host that is none":       {"code": wrong, "host": "lab/web 1"},
		"a long host":               {"code": wrong, "host": "lab/" + strings.Repeat("a", 254)},
		"a code with a letter":      {"code": "65432x"},
		"no code":                   {},
	} {
		h.clock.Add(time.Second)
		rr := b.post(factorPath, body)
		expectError(t, rr, http.StatusUnprocessableEntity, codeInvalid)
		for _, v := range body {
			if strings.Contains(rr.Body.String(), v) {
				t.Errorf("%s: the answer repeats the value: %s", name, rr.Body.String())
			}
		}
	}
	expectError(t, b.post(factorPath, map[string]string{"code": "123456", "ticket": "x"}), http.StatusBadRequest, codeBadRequest)
	if got := len(h.rec.Events()); got != n || h.user("root").Status.FailedAttempts != 1 {
		t.Errorf("%d events for requests without a form, %d failures", got-n, h.user("root").Status.FailedAttempts)
	}
}

// TestFactorWithoutTheStore: while the credentials cannot be read nobody is let
// through, and nobody is told that they have no app.
func TestFactorWithoutTheStore(t *testing.T) {
	h, b, seed, _ := newFactorHarness(t)
	h.store.Inject(memory.Fault{Err: secrets.ErrUnavailable})
	expectError(t, b.post("/api/v1/users", map[string]string{"name": "one"}), http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	expectError(t, b.post(factorPath, map[string]string{"code": h.code(seed)}), http.StatusServiceUnavailable, authz.CodeAuthUnavailable)
	if h.user("one") != nil {
		t.Error("a user was made")
	}
}

// TestTicketOverHTTP: with an http publicURL a cookie alone gives no ticket,
// and uses none.
func TestTicketOverHTTP(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTP})
	b := h.person("root")
	seed, _ := b.newApp("root")
	stolen := h.browser()
	stolen.cookies, stolen.factor = b.cookies, b.factor
	expectError(t, stolen.post(factorPath, map[string]string{"code": h.code(seed)}), http.StatusUnauthorized, authz.CodePageValueRequired)
	b.ticket(seed)
}
