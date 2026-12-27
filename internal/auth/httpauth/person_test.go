// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/token"
)

const shellPath = "/api/v1/hosts/team-a/robot-main-2345678/terminal"

// handshake is a request of b as a browser sends it for a WebSocket: with its
// cookies, and with nothing that a page would add.
func (b *browser) handshake() *http.Request {
	req := httptest.NewRequest(http.MethodGet, b.scheme+"://"+b.host+shellPath, nil)
	req.RemoteAddr = "192.0.2.10:40000"
	for k, vs := range b.header {
		req.Header[k] = vs
	}
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	return req
}

// personSession is the session of b for a terminal.
func (b *browser) personSession() authz.PersonSession {
	b.h.t.Helper()
	ps, err := b.h.svc.PersonSession(b.handshake())
	if err != nil {
		b.h.t.Fatal(err)
	}
	return ps
}

// authError is err as an *authz.AuthError with this status and code.
func authError(t *testing.T, err error, status int, code string) *authz.AuthError {
	t.Helper()
	var ae *authz.AuthError
	if !errors.As(err, &ae) || ae.Status != status || ae.Code != code {
		t.Fatalf("got %v, want %d %s", err, status, code)
	}
	return ae
}

// TestPersonSession: the session of a signed-in person, and of nobody else, with
// what it holds and when it ends.
func TestPersonSession(t *testing.T) {
	h := newAdminHarness(t)
	root := h.administrator()
	ps := root.personSession()
	if p := ps.Principal(); p.Name != "user:root" || p.SessionID != root.sessionName() || !p.Can(authz.HostsShell, "team-a") || !p.Can(authz.HostsShell, "*") {
		t.Errorf("the principal is %+v", p)
	}
	if end := h.sessionRecords()[0].Spec.ExpiresAt.Time; !ps.EndsAt().Equal(end) || ps.IdleTimeout() != 15*time.Minute {
		t.Errorf("it ends at %s after %s idle, want %s", ps.EndsAt(), ps.IdleTimeout(), end)
	}
	if err := ps.CheckPage(t.Context(), ""); err != nil {
		t.Errorf("an https address needs no value of the page: %v", err)
	}

	tab := h.browser()
	signedInWithToken(t, tab, adminToken)
	both := h.administratorAgain()
	both.header.Set("Authorization", "Bearer "+adminToken)
	for name, tc := range map[string]struct {
		b      *browser
		status int
		code   string
		who    string
	}{
		"nobody":                          {h.browser(), 401, authz.CodeUnauthorized, ""},
		"a shared token":                  {h.bearer(adminToken), 403, authz.CodeForbidden, "token:admin"},
		"the session of a shared token":   {tab, 403, authz.CodeForbidden, "token:admin"},
		"a session beside a shared token": {both, 403, authz.CodeForbidden, "token:admin"},
	} {
		_, err := h.svc.PersonSession(tc.b.handshake())
		t.Run(name, func(t *testing.T) {
			authError(t, err, tc.status, tc.code)
			var only *authz.PersonsOnlyError
			if errors.As(err, &only) != (tc.who != "") || only != nil && only.Principal.Name != tc.who {
				t.Errorf("the refusal is of %+v, want %q", only, tc.who)
			}
		})
	}

	// a wrong token is one here too: refused, counted and held back
	wrong := h.bearer("nobody")
	for i := range 40 {
		_, err := h.svc.PersonSession(wrong.handshake())
		if i < 29 {
			authError(t, err, 401, authz.CodeInvalidToken)
		}
	}
	_, err := h.svc.PersonSession(wrong.handshake())
	authError(t, err, 429, authz.CodeTooManyFailures)
	if n := len(h.events(audit.TokenFailure)); n != token.FailuresPerMinute {
		t.Errorf("41 wrong tokens are %d events, want %d", n, token.FailuresPerMinute)
	}
}

// administratorAgain is root in another browser.
func (h *harness) administratorAgain() *browser {
	h.t.Helper()
	h.clock.Add(time.Second)
	return h.signIn("root")
}

// TestPersonSessionCheck: a session that ended, a user who is out and a right that
// is gone are seen at the next look; what this replica has not been told of, at the
// next one past the cache.
func TestPersonSessionCheck(t *testing.T) {
	ctx := t.Context()
	shell := func(ps authz.PersonSession) bool { return ps.Principal().Can(authz.HostsShell, "team-a") }
	t.Run("a role binding that is gone", func(t *testing.T) {
		h := newAdminHarness(t)
		ps := h.administrator().personSession()
		if err := h.api.Delete(ctx, h.binding("root-admin")); err != nil {
			t.Fatal(err)
		}
		if err := ps.Check(ctx, false); err != nil || !shell(ps) {
			t.Errorf("in the cache: %v, may: %t", err, shell(ps))
		}
		if err := ps.Check(ctx, true); err != nil || shell(ps) {
			t.Errorf("past the cache: %v, may: %t", err, shell(ps))
		}
		h.authz.DeleteRoleBinding("root-admin")
		if err := ps.Check(ctx, false); err != nil || shell(ps) {
			t.Errorf("in the cache, once it is told: %v, may: %t", err, shell(ps))
		}
	})
	t.Run("a user disabled elsewhere", func(t *testing.T) {
		h := newAdminHarness(t)
		ps := h.administrator().personSession()
		u := h.user("root")
		u.Spec.Disabled = true
		if err := h.api.Update(ctx, u); err != nil {
			t.Fatal(err)
		}
		authError(t, ps.Check(ctx, true), http.StatusUnauthorized, authz.CodeSessionEnded)
	})
	t.Run("a session ended elsewhere", func(t *testing.T) {
		h := newAdminHarness(t)
		b := h.administrator()
		ps := b.personSession()
		// a cache that nobody has told of the end
		held := h.sessionRecord(b.sessionName())
		cache := interceptor.NewClient(h.api, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if rec, ok := obj.(*authv1alpha1.MeshiSession); ok && key.Name == held.Name {
				held.DeepCopyInto(rec)
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		}})
		h.svc.sessions = session.NewStore(session.Options{Namespace: testNS, Client: cache, APIReader: h.api, Keys: h.ring, Recorder: h.rec, Log: h.logs.logger(), Now: h.clock.Now})
		if err := h.api.Delete(ctx, held.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		if err := ps.Check(ctx, false); err != nil {
			t.Errorf("in the cache: %v", err)
		}
		authError(t, ps.Check(ctx, true), http.StatusUnauthorized, authz.CodeSessionEnded)
	})
	t.Run("signed out", func(t *testing.T) {
		h := newAdminHarness(t)
		b := h.administrator()
		ps := b.personSession()
		expectStatus(t, b.post("/api/v1/auth/logout", nil), http.StatusOK)
		for _, live := range []bool{false, true} {
			authError(t, ps.Check(ctx, live), http.StatusUnauthorized, authz.CodeSessionEnded)
		}
	})
	t.Run("idle, and kept in use", func(t *testing.T) {
		h := newAdminHarness(t)
		h.administrator()
		used, unused := h.administratorAgain().personSession(), h.administratorAgain().personSession()
		for range 4 {
			h.clock.Add(5 * time.Minute)
			if err := used.Touch(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if err := used.Check(ctx, true); err != nil {
			t.Errorf("a session that a terminal kept in use: %v", err)
		}
		authError(t, unused.Check(ctx, true), http.StatusUnauthorized, authz.CodeSessionEnded)
	})
	t.Run("another session in the cookie", func(t *testing.T) {
		h := newAdminHarness(t)
		h.administrator()
		ps, other := h.administratorAgain().personSession(), h.administratorAgain()
		// as when publicURL changes its scheme, and with it the cookie's name
		ps.(*personSession).name = other.sessionName()
		if err := ps.Check(ctx, false); err == nil {
			t.Error("the terminal goes on with another session than its own")
		}
	})
	t.Run("no address for sessions any more", func(t *testing.T) {
		h := newAdminHarness(t)
		ps := h.administrator().personSession()
		c := *h.cfg
		c.File.PublicURL = ""
		h.svc.SetConfig(&c)
		if err := ps.Check(ctx, false); err == nil {
			t.Error("the session goes on without publicURL")
		}
	})
}

// TestPersonSessionPage: on an http address the cookie alone, with which a browser
// opens a WebSocket, is not enough: the value of the page comes in the first
// message.
func TestPersonSessionPage(t *testing.T) {
	h := newHarness(t, options{publicURL: publicHTTP})
	h.localUser("root", rootPassword)
	b := h.browser()
	b.signIn("root", rootPassword)
	h.clock.Add(time.Second)
	other := h.browser()
	other.signIn("root", rootPassword)
	ps := b.personSession()
	if err := ps.CheckPage(t.Context(), b.page); err != nil {
		t.Errorf("with the value: %v", err)
	}
	for name, value := range map[string]string{"none": "", "the one of another session": other.page} {
		h.clock.Add(time.Minute)
		before := len(h.events(audit.SessionFailure))
		authError(t, ps.CheckPage(t.Context(), value), http.StatusUnauthorized, authz.CodePageValueRequired)
		if ev := h.events(audit.SessionFailure); len(ev) != before+1 || ev[before].Reason != authz.CodePageValueRequired || ev[before].Source.Address != "192.0.2.10" {
			t.Errorf("%s: the audit log says %+v", name, ev)
		}
	}
}

// TestTerminalFactor: a terminal wants a ticket of this very session, however the
// person signed in, and says how they get one.
func TestTerminalFactor(t *testing.T) {
	ctx := t.Context()
	h, b, seed, _ := newFactorHarness(t)
	h.svc.terminals = func() bool { return true }
	ps := b.personSession()
	refused := func(name, ticket, says string) {
		t.Helper()
		_, err := ps.CheckFactor(ctx, ticket)
		if ae := authError(t, err, http.StatusForbidden, authz.CodeSecondFactorRequired); ae.Reason != FactorByCode || ae.Message != says {
			t.Errorf("%s: %+v", name, ae)
		}
	}
	const needs = "A terminal needs a code from your authenticator app from the last 15 minutes."
	refused("none", "", needs)
	k := b.ticket(seed)
	other, _ := h.signInWithCode("root", map[string]string{"code": h.code(seed)})
	refused("one of another session", other.ticket(seed).Ticket, needs)
	proof, err := ps.CheckFactor(ctx, k.Ticket)
	if err != nil || proof.Kind != "code" || !proof.At.Add(15*time.Minute).Equal(k.ValidUntil) {
		t.Errorf("a good one: %+v, %v", proof, err)
	}
	// one that another replica gave
	elsewhere := decode[FactorTicket](t, b.via(h.replica(), factorPath, map[string]string{"code": h.code(seed)}))
	if _, err := ps.CheckFactor(ctx, elsewhere.Ticket); err != nil {
		t.Errorf("one from another replica: %v", err)
	}
	u := h.user("root")
	until := metav1.NewTime(h.clock.Now().Add(30 * time.Minute))
	u.Status.LockedUntil = &until
	if err := h.api.Status().Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.CheckFactor(ctx, k.Ticket); err != nil {
		t.Errorf("a good one of a locked user: %v", err)
	}
	b.pass(15 * time.Minute)
	refused("one that ran out", k.Ticket, needs)

	// nobody comes by a terminal without it, also where the sign-in needs none
	no := false
	c := *h.cfg
	c.File.Local.MFA.Required = &no
	h.svc.SetConfig(&c)
	refused("none, and no factor at the sign-in", "", needs)
	nina := h.person("nina")
	_, err = nina.personSession().CheckFactor(ctx, "")
	if ae := authError(t, err, http.StatusForbidden, authz.CodeSecondFactorUnavailable); ae.Reason != FactorNoApp || !strings.Contains(ae.Message, "account menu") {
		t.Errorf("without an app: %+v", ae)
	}
}

// TestTerminalFactorOfAProvider: a provider that shows a second factor, and that
// meshi can ask again, opens a terminal; one that may answer from an older sign-in
// does not, and neither do GitHub and Google, whose people learn another way.
func TestTerminalFactorOfAProvider(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		change func(*config.ResolvedProvider)
		why    string // "" for a ticket
		says   string
	}{
		{"as long as a code", func(p *config.ResolvedProvider) { p.MaxAuthAge = 15 * time.Minute }, "", ""},
		{"longer than a code", func(p *config.ResolvedProvider) { p.MaxAuthAge = 16 * time.Minute }, FactorLongMaxAuthAge, "older than the 15 minutes"},
		{"not set", func(*config.ResolvedProvider) {}, FactorNoMaxAuthAge, "maxAuthAge is not set"},
		{"GitHub", func(p *config.ResolvedProvider) { p.Preset, p.MaxAuthAge = config.PresetGitHub, 15*time.Minute }, FactorProvider, "For a terminal, sign in as a local user with an authenticator app."},
		{"Google", func(p *config.ResolvedProvider) { p.Preset, p.MaxAuthAge = config.PresetGoogle, 15*time.Minute }, FactorProvider, "For a terminal, sign in as a local user with an authenticator app."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAdminHarness(t)
			h.svc.terminals = func() bool { return true }
			tc.change(&h.cfg.Providers[0])
			b := h.corpAdmin()
			ps := b.personSession()
			if tc.why != "" {
				_, err := ps.CheckFactor(ctx, "")
				if ae := authError(t, err, http.StatusForbidden, authz.CodeSecondFactorUnavailable); ae.Reason != tc.why || !strings.Contains(ae.Message, tc.says) {
					t.Errorf("%+v", ae)
				}
				// and the route gives none either
				if e := errorOf(t, b.post(factorPath, map[string]string{}), http.StatusForbidden, authz.CodeSecondFactorUnavailable); e.Reason != tc.why {
					t.Errorf("the route says %+v", e)
				}
				return
			}
			_, err := ps.CheckFactor(ctx, "")
			if ae := authError(t, err, http.StatusForbidden, authz.CodeSecondFactorRequired); ae.Message != "A terminal needs a sign-in with Example Corp from the last 15 minutes." {
				t.Errorf("%+v", ae)
			}
			k := decode[FactorTicket](t, b.post(factorPath, map[string]string{"for": "terminal"}))
			if proof, err := ps.CheckFactor(ctx, k.Ticket); err != nil || proof.Kind != "sign_in" {
				t.Errorf("%+v, %v", proof, err)
			}
		})
	}
}

// TestLongMaxAuthAgeWithTerminals: a sign-in that a provider may answer from an
// older one counts for a change of access until meshi gives terminals; from then on
// it does not, nor does a ticket from before, and the settings say why.
func TestLongMaxAuthAgeWithTerminals(t *testing.T) {
	h := newAdminHarness(t)
	h.cfg.Providers[0].MaxAuthAge = 12 * time.Hour
	terminals := false
	h.svc.terminals = func() bool { return terminals }
	h.localUser("nina", passwordOf("nina"))
	b := h.corpAdmin()
	reset := func() *httptest.ResponseRecorder {
		return b.post("/api/v1/users/nina/password-reset", map[string]string{"reason": "a test of the factor"})
	}
	b.factor = decode[FactorTicket](t, b.post(factorPath, map[string]string{})).Ticket
	expectStatus(t, reset(), http.StatusOK)

	terminals = true
	if e := errorOf(t, reset(), http.StatusForbidden, authz.CodeSecondFactorUnavailable); e.Reason != FactorLongMaxAuthAge || !strings.Contains(e.Message, "Nothing was changed.") {
		t.Errorf("%+v", e)
	}
	want := SignInWay{Kind: WayProvider, Provider: "corp", DisplayName: "Example Corp", SecondFactor: SecondFactorOptional, MaxAuthAge: "12h", AnswersUnasked: true, NotAsked: FactorLongMaxAuthAge}
	if got := decode[SignInSettings](t, b.get(settingsPath)).way(t, WayProvider, "corp"); got != want {
		t.Errorf("the settings say %+v, want %+v", got, want)
	}
	// whoever proves it with a code is not touched by that
	root := h.administrator()
	seed, _ := root.newApp("root")
	root.factor = root.ticket(seed).Ticket
	expectStatus(t, root.post("/api/v1/users", map[string]string{"name": "one"}), http.StatusCreated)

	terminals = false
	expectStatus(t, reset(), http.StatusOK)
}

// TestTerminalSettings: the settings say what auth.yaml has of terminals.
func TestTerminalSettings(t *testing.T) {
	h := newAdminHarness(t)
	root := h.person("root")
	if got := decode[SignInSettings](t, root.get(settingsPath)).Terminal; got != (TerminalSettings{MaxDuration: "1h", IdleTimeout: "15m"}) {
		t.Errorf("by default: %+v", got)
	}
	h.cfg.File.Terminal = config.TerminalConfig{Enabled: true, MaxDuration: metav1.Duration{Duration: 90 * time.Minute}, IdleTimeout: metav1.Duration{Duration: time.Hour}}
	if got := decode[SignInSettings](t, root.get(settingsPath)).Terminal; got != (TerminalSettings{Enabled: true, MaxDuration: "1h30m", IdleTimeout: "1h"}) {
		t.Errorf("%+v", got)
	}
}
