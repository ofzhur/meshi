// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
)

const (
	newAppPath     = "/api/v1/session/mfa/totp"
	recoveredPath  = "/api/v1/session/mfa/totp/recovered"
	newAppCodePath = "/api/v1/session/mfa/totp/confirm"
)

// copyOf is another browser with what b has: the cookies, and the value of its
// page.
func copyOf(b *browser) *browser {
	c := *b
	c.cookies = maps.Clone(b.cookies)
	return &c
}

// seedOf is the seed of a set-up that has begun.
func (h *harness) seedOf(enr TOTPEnrollment) []byte {
	h.t.Helper()
	h.secret(enr.Secret)
	seed, err := totp.DecodeSeed(enr.Secret)
	if err != nil {
		h.t.Fatal(err)
	}
	return seed
}

// TestNewAppIsNotGuessed: whoever has a copy of the cookies while a person sets
// up a new app does not see its secret. They try some codes, and then meshi
// takes none in this set-up, the right one neither. The person starts again.
func TestNewAppIsNotGuessed(t *testing.T) {
	code := func(c string) map[string]string { return map[string]string{"code": c} }
	tooMany := func(t *testing.T, b *browser, c string) {
		t.Helper()
		e := errorOf(t, b.post(newAppCodePath, code(c)), http.StatusConflict, "conflict")
		if e.Reason != local.ReasonTooManyCodes || !strings.Contains(e.Message, "no more than 10 codes") || !strings.Contains(e.Message, "Start again") {
			t.Errorf("%+v", e)
		}
	}

	t.Run("from the account menu", func(t *testing.T) {
		h, b, old, codes := newFactorHarness(t)
		begin := func(c string) []byte {
			t.Helper()
			return h.seedOf(decode[TOTPEnrollment](t, b.post(newAppPath, map[string]string{"password": passwordOf("root"), "code": c})))
		}
		seed := begin(codes[0])
		thief := copyOf(b)
		// A code that is right four minutes from now: they learn when.
		soon := totp.CodeAt(seed, totp.StepAt(h.clock.Now().Add(4*time.Minute)))
		h.secret(soon)
		e := errorOf(t, thief.post(newAppCodePath, code(soon)), http.StatusUnauthorized, authz.CodeInvalidCredentials)
		if e.Reason != local.ReasonClock {
			t.Errorf("%+v", e)
		}
		for _, c := range h.wrongCodes(seed, 9) {
			expectError(t, thief.post(newAppCodePath, code(c)), http.StatusUnauthorized, authz.CodeInvalidCredentials)
		}
		h.clock.Add(4 * time.Minute)
		tooMany(t, thief, soon)
		tooMany(t, b, h.code(seed))
		if u := h.user("root"); u.Status.FailedAttempts != 0 || u.Status.MFA.RecoveryCodesLeft != 9 {
			t.Errorf("the set-up changed the user: %+v", u.Status)
		}
		// The old app is the one that counts, and another set-up has its own codes.
		h.clock.Add(time.Minute)
		seed = begin(h.code(old))
		for _, c := range h.wrongCodes(seed, 9) {
			expectError(t, b.post(newAppCodePath, code(c)), http.StatusUnauthorized, authz.CodeInvalidCredentials)
		}
		done := decode[RecoveryCodes](t, b.post(newAppCodePath, code(h.code(seed))))
		h.secret(done.RecoveryCodes...)
		if len(done.RecoveryCodes) != 10 {
			t.Errorf("%d recovery codes", len(done.RecoveryCodes))
		}
	})

	t.Run("after the last recovery code", func(t *testing.T) {
		h, _, _, codes := newFactorHarness(t)
		b, step := h.signInWithCode("root", map[string]string{"recoveryCode": codes[0]})
		h.secret(step.NewAppTicket)
		ticket := map[string]string{"ticket": step.NewAppTicket}
		seed := h.seedOf(decode[TOTPEnrollment](t, b.post(recoveredPath, ticket)))
		for _, c := range h.wrongCodes(seed, 10) {
			expectError(t, b.post(newAppCodePath, code(c)), http.StatusUnauthorized, authz.CodeInvalidCredentials)
		}
		tooMany(t, b, h.code(seed))
		// The ticket is as good as before: there may be no other way.
		seed = h.seedOf(decode[TOTPEnrollment](t, b.post(recoveredPath, ticket)))
		done := decode[RecoveryCodes](t, b.post(newAppCodePath, code(h.code(seed))))
		h.secret(done.RecoveryCodes...)
	})

	t.Run("many at once", func(t *testing.T) {
		h, b, _, codes := newFactorHarness(t)
		seed := h.seedOf(decode[TOTPEnrollment](t, b.post(newAppPath, map[string]string{"password": passwordOf("root"), "code": codes[0]})))
		wrong := h.wrongCodes(seed, 30)
		got := b.atOnceTo(newAppCodePath, 30, func(i int) any { return code(wrong[i]) })
		if got[http.StatusUnauthorized] != 10 || got[http.StatusConflict] != 20 {
			t.Errorf("30 codes at once: %v", got)
		}
	})
}
