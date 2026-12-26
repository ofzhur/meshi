// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/local/recovery"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
)

const sessionOfAlice = "s-01JABCDEFGHJKMNPQRSTVWXYZ0"

// recoveredSignIn signs in with a recovery code.
func (e *testEnv) recoveredSignIn(tu *testUser, code string) *Result {
	e.t.Helper()
	res := e.mustPassword(tu.name, tu.password)
	res, err := e.svc.MFA(e.ctx, MFAInput{Step: res.Step, RecoveryCode: code, Origin: origin})
	if err != nil || res.Next != NextDone {
		e.t.Fatalf("the sign-in with a recovery code: %+v %v", res, err)
	}
	return res
}

// ticket is the way to a new app after a sign-in with a recovery code.
func (e *testEnv) ticket(res *Result, session string) string {
	e.t.Helper()
	v, err := e.svc.NewAppTicket(res.SignIn, session)
	if err != nil {
		e.t.Fatal(err)
	}
	e.secret(v)
	return v
}

func (e *testEnv) alicesSession(tu *testUser) *authz.Principal {
	return &authz.Principal{Name: "user:alice", Kind: authz.KindUser, User: "alice", UserUID: tu.uid, SessionID: sessionOfAlice, Method: authz.MethodLocal}
}

// TestLastRecoveryCodeGivesANewApp: the last recovery code is enough for a
// person without their phone: it signs in, and the same sign-in sets up a new
// app, with new recovery codes.
func TestLastRecoveryCodeGivesANewApp(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	for i, code := range alice.codes {
		res := e.recoveredSignIn(alice, code)
		if left := recovery.Count - 1 - i; *res.RecoveryCodesLeft != left {
			t.Fatalf("%d codes are left, want %d", *res.RecoveryCodesLeft, left)
		}
		if i < recovery.Count-1 {
			continue
		}
		p := e.alicesSession(alice)
		in := RecoveredInput{Principal: p, Ticket: e.ticket(res, sessionOfAlice), Origin: origin}
		en, err := e.svc.StartRecoveredTOTP(e.ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		e.secret(en.Secret)
		// Until a code of the new app comes, nothing has changed, and the
		// QR code may be asked for again.
		if en, err = e.svc.StartRecoveredTOTP(e.ctx, in); err != nil {
			t.Fatal(err)
		}
		e.secret(en.Secret)
		seed, err := totp.DecodeSeed(en.Secret)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: en.Step, Code: "000000", Origin: origin})
		wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidCredentials)
		gen := e.user("alice").Status.CredentialGeneration
		own, err := e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: en.Step, Code: e.code(seed), Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		e.secret(own.RecoveryCodes...)
		if len(own.RecoveryCodes) != recovery.Count || own.User.Status.CredentialGeneration != gen+1 {
			t.Errorf("the new app: %d codes, %+v", len(own.RecoveryCodes), own.User.Status)
		}
		alice.seed = seed
		// The ticket went with it.
		_, err = e.svc.StartRecoveredTOTP(e.ctx, in)
		wantAuthError(t, err, http.StatusConflict, "conflict")
	}
	if res := e.login(alice); !res.SignIn.MFA || res.SignIn.Recovered {
		t.Errorf("the sign-in with the new app: %+v", res.SignIn)
	}
	started := e.rec.Named(audit.MFAEnrollmentStarted)
	if len(started) != 3 || started[0].Outcome != audit.Success || started[0].Actor.Name != "user:alice" || started[0].Details["after"] != "recovery_code" ||
		started[2].Outcome != audit.Failure || started[2].Reason != reasonTicket {
		t.Errorf("the audit log says %+v", started)
	}
	if done := e.rec.Named(audit.MFAEnrolled); len(done) != 1 || done[0].Details["after"] != "recovery_code" {
		t.Errorf("the audit log says %+v", done)
	}
}

// TestNewAppTicket: the ticket is worth nothing but what it is for.
func TestNewAppTicket(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	bob := e.addUser("bob", userSpec{totp: true})
	alices := e.alicesSession(alice)
	refused := func(name string, p *authz.Principal, ticket string) {
		t.Helper()
		_, err := e.svc.StartRecoveredTOTP(e.ctx, RecoveredInput{Principal: p, Ticket: ticket, Origin: origin})
		ae := authError(t, err)
		if ae.Status != http.StatusConflict || ae.Code != "conflict" {
			t.Errorf("%s: %+v", name, ae)
		}
	}

	// A sign-in with the app gives none.
	if _, err := e.svc.NewAppTicket(e.login(alice).SignIn, sessionOfAlice); err == nil {
		t.Error("a sign-in with a code of the app gives a ticket")
	}
	ticket := e.ticket(e.recoveredSignIn(alice, alice.codes[0]), sessionOfAlice)
	refused("none", alices, "")
	refused("made up", alices, "v1."+testKeyID+".AAAA")
	other := *alices
	other.SessionID = "s-01JABCDEFGHJKMNPQRSTVWXYZ1"
	refused("in another session of the same user", &other, ticket)
	refused("in a session of somebody else", &authz.Principal{Name: "user:bob", Kind: authz.KindUser, User: "bob", UserUID: bob.uid, SessionID: sessionOfAlice, Method: authz.MethodLocal}, ticket)
	// It is no step of a sign-in and no pending app, and those are no ticket.
	_, err := e.svc.MFA(e.ctx, MFAInput{Step: ticket, Code: "123456", Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	_, err = e.svc.StartEnrollment(e.ctx, StepInput{Step: ticket, Origin: origin})
	wantAuthError(t, err, http.StatusUnauthorized, authz.CodeInvalidSession)
	_, err = e.svc.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: alices, Step: ticket, Code: "123456", Origin: origin})
	wantAuthError(t, err, http.StatusConflict, "conflict")
	step := e.mustPassword("alice", alice.password).Step
	refused("the step of a sign-in", alices, step)

	// It ends with its time, and with a change of the credentials: another
	// recovery code, new codes, a new password, a reset.
	if _, err := e.svc.StartRecoveredTOTP(e.ctx, RecoveredInput{Principal: alices, Ticket: ticket, Origin: origin}); err != nil {
		t.Errorf("a good ticket: %v", err)
	}
	e.clock.Add(StepLifetime)
	refused("after its time", alices, ticket)
	ticket = e.ticket(e.recoveredSignIn(alice, alice.codes[1]), sessionOfAlice)
	e.recoveredSignIn(alice, alice.codes[2])
	refused("after another sign-in with a recovery code", alices, ticket)
	ticket = e.ticket(e.recoveredSignIn(alice, alice.codes[3]), sessionOfAlice)
	p, err := e.svc.OperatorReset(e.ctx, OperatorChange{Name: "alice", Reason: "a call from the bank", Actor: jane}, false)
	if err != nil {
		t.Fatal(err)
	}
	e.secret(p.Password)
	refused("after a reset", alices, ticket)

	// A user made again under the same name.
	gone := *alices
	gone.UserUID = "another-uid"
	if _, err := e.svc.StartRecoveredTOTP(e.ctx, RecoveredInput{Principal: &gone, Ticket: ticket, Origin: origin}); err == nil {
		t.Error("a user made again under the same name has a way to an app")
	}
}

// TestTwoNewAppsAtOnce: of two pages that set up an app with one ticket, one
// wins.
func TestTwoNewAppsAtOnce(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true})
	p := e.alicesSession(alice)
	ticket := e.ticket(e.recoveredSignIn(alice, alice.codes[0]), sessionOfAlice)
	var steps, codes []string
	for range 4 {
		en, err := e.svc.StartRecoveredTOTP(e.ctx, RecoveredInput{Principal: p, Ticket: ticket, Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		seed, err := totp.DecodeSeed(en.Secret)
		if err != nil {
			t.Fatal(err)
		}
		code := totp.CodeAt(seed, totp.StepAt(e.clock.Now()))
		steps, codes = append(steps, en.Step), append(codes, code)
		e.secret(en.Secret, code)
	}
	var wg sync.WaitGroup
	var won atomic.Int32
	for i := range steps {
		s := e.newService(e.authz)
		wg.Go(func() {
			if _, err := s.ConfirmOwnTOTP(e.ctx, OwnConfirmInput{Principal: p, Step: steps[i], Code: codes[i], Origin: origin}); err == nil {
				won.Add(1)
			} else if ae := authError(t, err); ae.Status != http.StatusConflict {
				t.Errorf("the other: %+v", ae)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Errorf("%d apps were set up", won.Load())
	}
}

// TestRecoveredSignInWithMoreSteps: when the password has to be changed as
// well, the way to a new app comes at the end of the sign-in.
func TestRecoveredSignInWithMoreSteps(t *testing.T) {
	e := newEnv(t, authYAML("mfa: {required: true}", ""))
	alice := e.addUser("alice", userSpec{totp: true, temporary: true})
	res := e.mustPassword("alice", alice.password)
	res, err := e.svc.MFA(e.ctx, MFAInput{Step: res.Step, RecoveryCode: alice.codes[0], Origin: origin})
	if err != nil || res.Next != NextPasswordChange {
		t.Fatalf("%+v %v", res, err)
	}
	if res, err = e.svc.ChangePassword(e.ctx, PasswordChangeInput{Step: res.Step, NewPassword: e.newPassword(), Origin: origin}); err != nil || res.Next != NextDone {
		t.Fatalf("%+v %v", res, err)
	}
	e.clock.Add(time.Second)
	if _, err := e.svc.StartRecoveredTOTP(e.ctx, RecoveredInput{Principal: e.alicesSession(alice), Ticket: e.ticket(res, sessionOfAlice), Origin: origin}); err != nil {
		t.Errorf("after a new password: %v", err)
	}
}
