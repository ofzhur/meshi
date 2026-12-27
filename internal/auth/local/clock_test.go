// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
)

// codeOf is the code that an app whose clock is off by off shows now.
func (e *testEnv) codeOf(seed []byte, off time.Duration) string {
	c := totp.CodeAt(seed, totp.StepAt(e.clock.Now().Add(off)))
	e.secret(c)
	return c
}

// TestClockApart: whoever sets up an app on a phone whose clock is wrong reads
// by how much, and what the server's clock has. The code is not taken for it.
func TestClockApart(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	bob := e.addUser("bob", userSpec{temporary: true})
	res := e.mustPassword("bob", bob.password)
	en, err := e.svc.StartEnrollment(e.ctx, StepInput{Step: res.Step, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	e.secret(en.Secret)
	seed, err := totp.DecodeSeed(en.Secret)
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Add(time.Date(2026, 12, 1, 10, 4, 10, 0, time.UTC).Sub(e.clock.Now()))
	for _, tc := range []struct {
		off    time.Duration
		reason string
		says   []string
	}{
		{-4 * time.Minute, ReasonClock, []string{"was right 4 minutes ago", "about 4 minutes apart", "The server has 10:04:10 UTC."}},
		{4 * time.Minute, ReasonClock, []string{"is right in 4 minutes", "about 4 minutes apart"}},
		{-time.Minute, ReasonClock, []string{"was right a minute ago", "about a minute apart"}},
		{90 * time.Second, ReasonClock, []string{"is right in 2 minutes"}},
		{-10 * time.Minute, ReasonClock, []string{"was right 10 minutes ago"}},
		{-11 * time.Minute, "", []string{"Check that the time of your phone is right"}},
		{11 * time.Minute, "", []string{"Check that the time of your phone is right"}},
	} {
		_, err := e.svc.ConfirmEnrollment(e.ctx, CodeInput{Step: en.Step, Code: e.codeOf(seed, tc.off), Origin: origin})
		ae := wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
		if ae.Reason != tc.reason {
			t.Errorf("a clock off by %s: the reason %q, want %q", tc.off, ae.Reason, tc.reason)
		}
		for _, s := range tc.says {
			if !strings.Contains(ae.Message, s) {
				t.Errorf("a clock off by %s: %q does not say %q", tc.off, ae.Message, s)
			}
		}
	}
	if u := e.user("bob"); u.Status.MFA != nil || u.Status.FailedAttempts != 0 {
		t.Errorf("a code of another time set something: %+v", u.Status)
	}
	if res, err = e.svc.ConfirmEnrollment(e.ctx, CodeInput{Step: en.Step, Code: e.codeOf(seed, 0), Origin: origin}); err != nil || len(res.RecoveryCodes) == 0 {
		t.Errorf("the code of the right time: %+v %v", res, err)
	}
}

// TestClockApartOnlyWithANewApp: with a new app after a recovery code, and from
// the account menu, it says so too. At a sign-in, and where meshi asks again
// for the factor, a code of another time is as wrong as any: there the person
// may be somebody who guesses.
func TestClockApartOnlyWithANewApp(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	p := e.alicesSession(alice)
	menu, err := e.svc.StartOwnTOTP(e.ctx, OwnFactorsInput{Principal: p, Password: alice.password, Code: alice.codes[0], Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	signedIn := e.recoveredSignIn(alice, alice.codes[1])
	after, err := e.svc.StartRecoveredTOTP(e.ctx, RecoveredInput{Principal: p, Ticket: e.ticket(signedIn, sessionOfAlice), Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	for from, en := range map[string]*Enrollment{"the account menu": menu, "a recovery code": after} {
		e.secret(en.Secret)
		seed, err := totp.DecodeSeed(en.Secret)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: en.Step, Code: e.codeOf(seed, -5*time.Minute), Origin: origin})
		if ae := wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials); ae.Reason != ReasonClock || !strings.Contains(ae.Message, "5 minutes") {
			t.Errorf("a new app from %s: %v", from, ae)
		}
	}

	wrong := func(what string, err error) {
		t.Helper()
		ae := wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
		if ae.Reason == ReasonClock || strings.Contains(ae.Message, "UTC") || strings.Contains(ae.Message, "apart") {
			t.Errorf("%s says how far a code is off: %v", what, ae)
		}
	}
	res := e.mustPassword("alice", alice.password)
	_, err = e.svc.MFA(e.ctx, MFAInput{Step: res.Step, Code: e.codeOf(alice.seed, -5*time.Minute), Origin: origin})
	wrong("a sign-in", err)
	_, err = e.svc.ProveApp(e.ctx, ProveInput{Principal: p, Code: e.codeOf(alice.seed, -5*time.Minute), Origin: origin})
	wrong("asking again", err)
	_, err = e.svc.StartOwnTOTP(e.ctx, OwnFactorsInput{Principal: p, Password: alice.password, Code: e.codeOf(alice.seed, -5*time.Minute), Origin: origin})
	wrong("the code of the old app", err)
	if n := e.user("alice").Status.FailedAttempts; n != 3 {
		t.Errorf("%d failed attempts are counted, want 3", n)
	}
}
