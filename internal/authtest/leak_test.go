// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/idp/githubtest"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/local/totp"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/session/ulid"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/testenv"
)

// leakConfig is auth.yaml of TestLeak: every sign-in method.
const leakConfig = `publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
local:
  enabled: true
  lockout: {attempts: 5, duration: 10m}
identityProviders:
  - id: corp
    displayName: Example Corp
    oidc: {issuer: %q, restrictedByProvider: true}
    clientID: %s
    clientSecretRef: {name: corp-oidc, key: clientSecret}
  - id: gh
    displayName: GitHub
    github: {url: %q, organizations: [%s]}
    clientID: %s
    clientSecretRef: {name: gh-oauth, key: clientSecret}
roleBindings:
  - name: corp-admins
    role: admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-admins}]
  - name: corp-user-admins
    role: user-admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-admins}]
  - name: gh-admins
    role: admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: gh, name: %s}]
  - name: local-viewers
    role: viewer
    namespaces: ["*"]
    subjects: [{kind: User, name: lena}, {kind: User, name: mona}, {kind: User, name: nora}, {kind: User, name: olive}, {kind: User, name: pia}]
`

// waitLog waits until a replica's log has text.
func (in *installation) waitLog(text string) {
	in.t.Helper()
	eventually(in.t, "the log line "+text, 30*time.Second, func() error {
		if !strings.Contains(in.logsOf(), text) {
			return fmt.Errorf("not in the logs")
		}
		return nil
	})
}

// failed checks that a is a refusal (4xx).
func failed(t testing.TB, a *answer) {
	t.Helper()
	if a.code < 400 || a.code >= 500 {
		t.Errorf("want a refusal: %v", a)
	}
}

// wrongPassword signs in with a wrong password on r: with MFA on, the
// password step answers the code step all the same (it does not say
// which factor was wrong), and the code step refuses.
func (b *browser) wrongPassword(r *replica, username, password string) {
	b.t.Helper()
	res := b.passwordStep(r, username, password)
	if res.code == http.StatusOK {
		expectNext(b.t, res, "mfa")
		res = b.post(r, "/api/v1/auth/login/mfa", map[string]string{"code": "000000"})
	}
	if res.code != http.StatusUnauthorized {
		b.t.Errorf("a wrong password: %v", res)
	}
}

// TestLeak goes through the whole sign-in surface with sentinel values
// (MESHI-LEAK), the fakes' token prefixes and every secret the test
// handles: shared tokens, local users with TOTP and recovery codes, OIDC
// and GitHub, failures, resets, rotations, CSRF refusals, a forged login
// cookie, the GitHub revocation that fails. The installation's leak
// check then searches the logs, the audit logs, the API's answers (but
// the one-time displays), the Kubernetes events, the metrics and the
// auth objects; this test checks that the paths it means to reach left
// their lines.
func TestLeak(t *testing.T) {
	needEnv(t)
	t.Parallel()
	ctx := context.Background()
	in := newInstallation(t, "leak", "leak-inv")
	in.metrics = true

	corpSecret := in.sentinel("client secret of corp", "corp-secret")
	corp := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), TokenPrefix: "MESHI-LEAK-corp-", ClientSecret: corpSecret})
	ghSecret := in.sentinel("client secret of gh", "gh-secret")
	gh := githubtest.Start(t, githubtest.Options{Users: githubtest.People(), TokenPrefix: "MESHI-LEAK-gh-", ClientSecret: ghSecret})
	t.Cleanup(func() {
		in.secret("a code or token of corp", corp.IssuedSecrets()...)
		in.secret("a code or token of gh", gh.IssuedSecrets()...)
	})
	in.createSecret("corp-oidc", map[string]string{"clientSecret": corpSecret})
	in.createSecret("gh-oauth", map[string]string{"clientSecret": ghSecret})
	in.writeConfig(fmt.Sprintf(leakConfig, corp.Issuer(), corp.ClientID(), gh.URL(), githubtest.PeopleOrg, gh.ClientID(),
		githubtest.PeopleOrg+"/"+githubtest.TeamAdmins))
	a := in.startReplica("a", nil)
	b := in.startReplica("b", nil)
	a.waitSessions()
	b.waitSessions()

	t.Log("shared tokens: a bearer token, a wrong one, a token session, a wrong token typed in, a rotated token")
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, "/api/v1/info", nil), http.StatusOK)
	failed(t, in.bearer(b, in.sentinel("wrong bearer token", "wrong-token"), http.MethodGet, "/api/v1/info", nil))
	viewerSession := in.browser("viewer token session")
	viewerSession.tokenSignIn(b, in.viewerToken)
	failed(t, in.browser("wrong token typed in").post(a, "/api/v1/auth/login/token", map[string]string{"token": in.sentinel("wrong token typed in", "wrong-token")}))
	adminSession := in.browser("admin token session")
	adminSession.tokenSignIn(a, in.adminToken)
	oldAdmin := in.adminToken
	in.adminToken = in.sentinel("rotated admin token", "token-admin")
	in.writeToken("admin", in.adminToken)
	eventually(t, "the session of the rotated token ended", 30*time.Second, func() error { return adminSession.ended(b, "token_rotated") })
	eventually(t, "the old token refused", 30*time.Second, func() error {
		if res := in.bearer(a, oldAdmin, http.MethodGet, "/api/v1/info", nil); res.code != http.StatusUnauthorized {
			return fmt.Errorf("%v", res)
		}
		return nil
	})
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, "/api/v1/info", nil), http.StatusOK)

	t.Log("OIDC: alice twice (her user's status is patched), carol without access, a forged state and code")
	alice := in.browser("alice")
	alice.mustProviderSignIn(a, b, "corp", corp.Authorize, "alice")
	alice.mustProviderSignIn(b, a, "corp", corp.Authorize, "alice")
	if res := in.browser("carol").providerSignIn(a, b, "corp", corp.Authorize, "carol"); signInError(res) != "no_access" {
		t.Errorf("carol: %v (Location %s)", res, res.loc)
	}
	forger := in.browser("forged callback")
	forger.startProvider(a, "corp")
	q := url.Values{"code": {in.sentinel("forged code", "code")}, "state": {in.sentinel("forged state", "state")}}
	if res := forger.callback(b, mustURL(t, in.publicURL+"/auth/callback/corp?"+q.Encode())); signInError(res) == "" {
		t.Errorf("a forged state: %v (Location %s)", res, res.loc)
	}

	t.Log("a login cookie with a key newer than the ring: the ERROR line, limited, without the cookie")
	future, err := ulid.New(time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	forgedLogin := "v1." + keyring.IDPrefix + future.String() + "." + base64.RawURLEncoding.EncodeToString([]byte(in.sentinel("forged login cookie", "login")))
	in.secret("forged login cookie", forgedLogin)
	fl := in.browser("forged login cookie")
	fl.setCookie(session.LoginCookie, forgedLogin)
	if res := fl.callback(a, mustURL(t, in.publicURL+"/auth/callback/corp?code=x&state=y")); signInError(res) != "auth_unavailable" {
		t.Errorf("a forged login cookie: %v (Location %s)", res, res.loc)
	}
	in.waitLog("the login cookie could not be opened")

	t.Log("GitHub: a sign-in whose token GitHub does not revoke")
	gh.SetFaults(githubtest.Faults{RevokeStatus: http.StatusInternalServerError})
	ghAlice := in.browser("github alice")
	ghAlice.mustProviderSignIn(b, a, "gh", gh.Authorize, "alice")
	in.waitLog("the GitHub token could not be revoked after the sign-in")
	gh.SetFaults(githubtest.Faults{})
	if res := in.browser("github dave").providerSignIn(a, a, "gh", gh.Authorize, "dave"); signInError(res) == "" {
		t.Errorf("dave of GitHub signed in: %v", res)
	}

	t.Log("CSRF refusals: no header, another site")
	trace := url.Values{"trace": {in.sentinel("query of a refused request", "query")}}.Encode()
	expectError(t, alice.do(a, call{method: http.MethodPost, path: "/api/v1/auth/logout?" + trace, noCSRF: true}), http.StatusForbidden, "csrf_header_missing", "")
	failed(t, alice.do(b, call{method: http.MethodPost, path: "/api/v1/users?" + trace, body: map[string]string{"name": "csrf"},
		header: map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}}))
	for _, reason := range []string{"csrf_header_missing", "forbidden"} {
		in.waitEvent("access.denied "+reason, isEvent(audit.AccessDenied, reason))
	}

	t.Log("local users: first sign-ins with TOTP enrolment, failures, a recovery code, own changes")
	users := map[string]*localUser{}
	for _, name := range []string{"lena", "mona", "nora", "olive", "pia"} {
		users[name] = alice.createUser(a, name)
		alice.seen(a, name, "with a password", func(u apiUser) bool { return u.PasswordMustChange })
	}
	lena := users["lena"]
	lenaB := in.browser("lena")
	lenaB.localSignIn(a, lena)
	in.browser("lena wrong password").wrongPassword(b, "lena", in.sentinel("wrong password", "password"))
	in.browser("unknown user").wrongPassword(a, in.sentinel("unknown user name", "user"), in.sentinel("password of nobody", "password"))
	wc := in.browser("lena wrong code")
	expectNext(t, wc.passwordStep(a, lena.name, lena.password), "mfa")
	failed(t, wc.post(b, "/api/v1/auth/login/mfa", map[string]string{"code": lena.wrongCode()}))
	wr := in.browser("lena wrong recovery code")
	expectNext(t, wr.passwordStep(b, lena.name, lena.password), "mfa")
	failed(t, wr.post(a, "/api/v1/auth/login/mfa", map[string]string{"recoveryCode": in.sentinel("wrong recovery code", "recovery")}))
	rc := in.browser("lena recovery code")
	expectNext(t, rc.passwordStep(b, lena.name, lena.password), "mfa")
	recovered := rc.do(a, call{method: http.MethodPost, path: "/api/v1/auth/login/mfa", body: map[string]string{"recoveryCode": lena.recovery[0]}, oneTime: true})
	expectNext(t, recovered, "done")
	var ticket struct{ NewAppTicket string }
	recovered.decode(t, &ticket)
	in.secret("lena's ticket for a new app", ticket.NewAppTicket)
	newApp := expect(t, rc.do(b, call{method: http.MethodPost, path: "/api/v1/session/mfa/totp/recovered", body: map[string]string{"ticket": ticket.NewAppTicket}, oneTime: true}), http.StatusOK)
	var pending struct{ Secret, OTPAuthURI string }
	newApp.decode(t, &pending)
	in.secret("lena's TOTP secret, not confirmed", pending.Secret, pending.OTPAuthURI)
	expectError(t, rc.post(a, "/api/v1/session/mfa/totp/recovered", map[string]string{"ticket": in.sentinel("wrong ticket", "ticket")}), http.StatusConflict, "conflict", "")
	in.waitEvent("auth.mfa.enrollment.started", isEvent(audit.MFAEnrollmentStarted, ""))
	in.waitEvent("auth.recovery_code.used", isEvent(audit.RecoveryCodeUsed, ""))
	failed(t, rc.post(b, "/api/v1/session/password", map[string]string{
		"currentPassword": in.sentinel("wrong current password", "password"), "newPassword": in.newPassword("refused new password"),
	}))
	code, step := lena.code()
	newPassword := in.newPassword("lena's own new password")
	expect(t, rc.post(b, "/api/v1/session/password", map[string]string{"currentPassword": lena.password, "newPassword": newPassword, "code": code}), http.StatusNoContent)
	lena.taken(step)
	lena.password = newPassword
	code, step = lena.code()
	renewed := expect(t, rc.do(a, call{method: http.MethodPost, path: "/api/v1/session/mfa/recovery-codes", body: map[string]string{"password": lena.password, "code": code}, oneTime: true}), http.StatusOK)
	lena.taken(step)
	var codes struct{ RecoveryCodes []string }
	renewed.decode(t, &codes)
	in.secret("renewed recovery code of lena", codes.RecoveryCodes...)

	t.Log("mona enrols a new authenticator from her session")
	mona := users["mona"]
	monaB := in.browser("mona")
	monaB.localSignIn(b, mona)
	code, step = mona.code()
	enrol := expect(t, monaB.do(a, call{method: http.MethodPost, path: "/api/v1/session/mfa/totp", body: map[string]string{"password": mona.password, "code": code}, oneTime: true}), http.StatusOK)
	mona.taken(step)
	var secret struct{ Secret, OTPAuthURI string }
	enrol.decode(t, &secret)
	in.secret("mona's new TOTP secret", secret.Secret, secret.OTPAuthURI)
	oldSeed := mona.seed
	if mona.seed, err = totp.DecodeSeed(secret.Secret); err != nil {
		t.Fatal(err)
	}
	code, step = mona.code()
	confirmed := expect(t, monaB.do(b, call{method: http.MethodPost, path: "/api/v1/session/mfa/totp/confirm", body: map[string]string{"code": code}, oneTime: true}), http.StatusOK)
	mona.taken(step)
	confirmed.decode(t, &codes)
	in.secret("mona's new recovery code", codes.RecoveryCodes...)
	if string(oldSeed) == string(mona.seed) {
		t.Error("mona's seed did not change")
	}

	t.Log("mona lets somebody in: refused without a ticket and with a wrong one, a wrong code, a secret in the wrong field, then a code and its ticket")
	alice.bind(b, "mona-user-admin", "user-admin", []string{"*"}, userSubject("mona"))
	eventually(t, "mona's role on both replicas", 10*time.Second, func() error {
		for _, r := range []*replica{a, b} {
			if s := monaB.session(r); !s.hasRole("user-admin") {
				return fmt.Errorf("replica %s: %+v", r.name, s.Roles)
			}
		}
		return nil
	})
	for _, wrong := range []string{"", in.sentinel("wrong ticket of a second factor", "factor")} {
		monaB.setFactor(wrong)
		expectError(t, monaB.do(a, call{method: http.MethodPost, path: "/api/v1/users", body: map[string]string{"name": "rosa"}, oneTime: true}),
			http.StatusForbidden, "second_factor_required", "code")
	}
	failed(t, monaB.post(a, "/api/v1/session/factor", map[string]string{"code": in.oneTimeCode("wrong code of mona", mona.wrongCode()), "for": "new-user"}))
	for _, field := range []string{"code", "for", "host"} {
		failed(t, monaB.post(b, "/api/v1/session/factor", map[string]string{field: in.sentinel("secret in the field "+field, "field")}))
	}
	code, step = mona.code()
	expect(t, monaB.post(b, "/api/v1/session/factor", map[string]string{"code": in.oneTimeCode("code of mona", code), "for": "new-user", "host": "leak-inv/host-1"}), http.StatusOK)
	mona.taken(step)
	if monaB.factorTicket() == "" {
		t.Fatal("no ticket for a code")
	}
	monaB.createUser(a, "rosa")
	for _, outcome := range []string{audit.Success, audit.Failure} {
		in.waitEvent("the code that mona typed for a new user, "+outcome, func(e audit.Event) bool {
			return (e.Event == audit.MFASuccess || e.Event == audit.MFAFailure) && e.Outcome == outcome && e.Details["for"] == "new-user" &&
				e.Actor.Name == "user:mona" && e.Actor.SessionID == monaB.sessionName()
		})
	}

	t.Log("resets by a user-admin: nora's password, then her MFA")
	nora := users["nora"]
	in.browser("nora").localSignIn(a, nora)
	reset := expect(t, alice.do(b, call{method: http.MethodPost, path: "/api/v1/users/nora/password-reset", body: map[string]string{"reason": "the leak test resets nora"}, oneTime: true}), http.StatusOK)
	var temp struct{ TemporaryPassword string }
	reset.decode(t, &temp)
	in.secret("temporary password of nora", temp.TemporaryPassword)
	nora.password = temp.TemporaryPassword
	alice.seen(b, "nora", "after the password reset", func(u apiUser) bool { return u.PasswordMustChange })
	in.browser("nora after the reset").localSignIn(b, nora)
	reset = expect(t, alice.do(a, call{method: http.MethodPost, path: "/api/v1/users/nora/mfa-reset", body: map[string]string{"reason": "the leak test resets nora's MFA"}, oneTime: true}), http.StatusOK)
	reset.decode(t, &temp)
	in.secret("temporary password of nora with a new second factor", temp.TemporaryPassword)
	nora.password = temp.TemporaryPassword
	alice.seen(a, "nora", "without MFA", func(u apiUser) bool { return !u.MFA })
	in.browser("nora after the MFA reset").localSignIn(a, nora)

	t.Log("a reset through the Kubernetes API (the credential-reset annotation)")
	olive := users["olive"]
	in.browser("olive").localSignIn(b, olive)
	var u authv1alpha1.MeshiUser
	if err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: "olive"}, &u); err != nil {
		t.Fatal(err)
	}
	orig := u.DeepCopy()
	resetValue, _ := json.Marshal(map[string]any{"id": "leak-1", "mfa": true, "reason": "the leak test resets olive"})
	if u.Annotations == nil {
		u.Annotations = map[string]string{}
	}
	u.Annotations[authv1alpha1.AnnotationCredentialReset] = string(resetValue)
	if err := testClient.Patch(ctx, &u, client.MergeFrom(orig), client.FieldOwner("kubectl-annotate")); err != nil {
		t.Fatal(err)
	}
	var resetSecret corev1.Secret
	eventually(t, "the reset Secret of olive", 30*time.Second, func() error {
		return testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: secrets.KubernetesSecretName(secrets.ResetItem(u.UID))}, &resetSecret)
	})
	olive.password = string(resetSecret.Data[local.KeyPassword])
	in.secret("temporary password of olive (annotation)", olive.password)
	eventually(t, "olive's reset done", 30*time.Second, func() error {
		var now authv1alpha1.MeshiUser
		if err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: "olive"}, &now); err != nil {
			return err
		}
		if _, ok := now.Annotations[authv1alpha1.AnnotationCredentialReset]; ok {
			return fmt.Errorf("the annotation is still there")
		}
		return nil
	})
	alice.seen(a, "olive", "after the reset", func(u apiUser) bool { return u.PasswordMustChange && !u.MFA })
	in.browser("olive after the reset").localSignIn(a, olive)

	t.Log("a lockout by wrong passwords, and the unlock")
	pia := in.browser("pia")
	for i := range 5 {
		pia.wrongPassword([]*replica{a, b}[i%2], "pia", in.sentinel("wrong password of pia", "password"))
	}
	in.waitEvent("auth.lockout", isEvent(audit.Lockout, ""))
	expect(t, alice.post(b, "/api/v1/users/pia/unlock", map[string]string{"reason": "the leak test unlocks pia"}), http.StatusNoContent)

	t.Log("the metrics of both replicas, then sign-outs")
	for _, r := range []*replica{a, b} {
		code, body, err := plainGet(r.metrics + "/metrics")
		if err != nil || code != http.StatusOK || !strings.Contains(body, "meshi_") {
			t.Errorf("the metrics of replica %s: %d %v", r.name, code, err)
		}
		in.record("the metrics of replica " + r.name + "\n" + body)
	}
	expect(t, alice.post(b, "/api/v1/auth/logout", nil), http.StatusOK)
	expect(t, rc.post(a, "/api/v1/auth/logout", nil), http.StatusOK)
	if err := lenaB.ended(b, ""); err != nil {
		t.Errorf("lena's first session after her password change: %v", err)
	}
}

// TestLeakSSHPassword plants an account's SSH password through the API
// (a wrong one first, then the right one, one the API refuses, then
// removed) and inspects a host with it on an SSH server that takes a
// password. The installation's leak check then searches the logs, the
// audit logs, the API's answers, the events, the account and the host
// (its conditions, last operation and history); this test checks that
// the audit log says who set, replaced and removed the password.
func TestLeakSSHPassword(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-ssh")
	inv := in.inv[0]

	right := in.sentinel("SSH password", "ssh-password")
	wrong := in.sentinel("wrong SSH password", "ssh-wrong")
	refused := in.sentinel("refused SSH password", "ssh-refused")
	token := in.sentinel("cloud token", "cloud-token")
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	sshd.SetPassword(right)
	sshd.SetMethods(inspecttest.MethodPassword, inspecttest.MethodKeyboardInteractive)
	in.fakeCloudWith(fakehetzner.NewCloud(token, []fakehetzner.CloudServer{{
		ID: 52000031, Name: "ssh-password", Type: "cpx31", Location: "nbg1", IPv4: sshd.Host, IPv6Net: "2001:db8:c2:4::/64", Image: "ubuntu-24.04",
	}}))
	a := in.startReplica("a", nil)
	account := "/api/v1/accounts/" + inv + "/ssh-cloud"
	host := "/api/v1/hosts/" + inv + "/" + v1alpha1.HostName("ssh-cloud", "52000031")

	t.Log("an account with a wrong password, allowed to the first host key")
	expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "ssh-cloud", "type": "hetzner-cloud", "credentials": map[string]string{"token": token},
		"inspection": map[string]any{"sshPrivateKey": nil, "password": wrong, "passwordToNewHostKey": true, "port": sshd.Port},
		// the hosts are Available without a login
		"acquisition": map[string]any{"enabled": false},
	}), http.StatusCreated)
	eventually(t, "the host refreshed, with its address", 30*time.Second, func() error {
		var h struct{ Phase, IPv4 string }
		got := in.bearer(a, in.adminToken, http.MethodGet, host, nil)
		if got.code != http.StatusOK {
			return fmt.Errorf("%v", got)
		}
		got.decode(t, &h)
		if h.Phase == "" || h.Phase == "Pending" || h.IPv4 == "" {
			return fmt.Errorf("phase %q, IPv4 %q", h.Phase, h.IPv4)
		}
		return nil
	})
	inspect := func(want string) string {
		t.Helper()
		var op struct{ Operation struct{ ID string } }
		// 409 while the operation before (the first refresh) is not done
		eventually(t, "the inspection asked for", 30*time.Second, func() error {
			got := in.bearer(a, in.adminToken, http.MethodPost, host+"/actions", map[string]string{"action": "inspect"})
			if got.code != http.StatusAccepted {
				return fmt.Errorf("%v", got)
			}
			got.decode(t, &op)
			return nil
		})
		var message string
		eventually(t, "the inspection "+op.Operation.ID, 30*time.Second, func() error {
			var h struct {
				LastOperation struct{ ID, State, Message string }
			}
			in.bearer(a, in.adminToken, http.MethodGet, host, nil).decode(t, &h)
			if h.LastOperation.ID != op.Operation.ID || (h.LastOperation.State != "Succeeded" && h.LastOperation.State != "Failed") {
				return fmt.Errorf("last operation %+v", h.LastOperation)
			}
			if h.LastOperation.State != want {
				t.Errorf("inspection %s, want %s: %s", h.LastOperation.State, want, in.mask(h.LastOperation.Message))
			}
			message = h.LastOperation.Message
			return nil
		})
		return message
	}
	if msg := inspect("Failed"); !strings.Contains(msg, "the server refused the password") {
		t.Errorf("a wrong password: %s", in.mask(msg))
	}

	t.Log("the right password, then one the API refuses, then none")
	expect(t, in.bearer(a, in.adminToken, http.MethodPatch, account, map[string]any{
		"inspection": map[string]any{"password": right, "passwordToNewHostKey": true, "port": sshd.Port},
	}), http.StatusOK)
	inspect("Succeeded")
	failed(t, in.bearer(a, in.adminToken, http.MethodPatch, account, map[string]any{
		"inspection": map[string]any{"password": refused + "\n", "port": sshd.Port},
	}))
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, account, nil), http.StatusOK)
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, "/api/v1/accounts", nil), http.StatusOK)
	expect(t, in.bearer(a, in.adminToken, http.MethodPatch, account, map[string]any{"inspection": nil}), http.StatusOK)

	for _, change := range []string{"set", "replaced", "removed"} {
		in.waitEvent("api.write with password "+change, func(e audit.Event) bool {
			named := e.Target != nil && e.Target.Name == "ssh-cloud" || e.Details["account"] == inv+"/ssh-cloud"
			return e.Event == audit.APIWrite && e.Details["password"] == change && e.Actor.Name == "token:admin" && named
		})
	}
	if got := sshd.Attempts(); len(got) < 2 {
		t.Errorf("the SSH server saw %d logins, want the wrong password and the right one", len(got))
	}
}

// TestLeakHostLogin gives a host a login of its own through the API: it
// reads the server's host key, sets a password that the API refuses, one
// while the secret store does not answer, a password, a private key, a
// password again, removes the login and sets it once more, and checks that
// the server saw no login of all that. Then it logs in with a wrong password
// and the right one, to a server that sends the password back as well, and
// with the key, which the server refuses first. The installation's leak check
// then searches the logs, the audit logs, the API's answers, the events, the
// host (its conditions, last operation and history) and what was on its
// disks, and this test the files of the database, where the login's Secret
// is encrypted; it also checks that the audit log says what happened to the
// login.
func TestLeakHostLogin(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-login")
	inv := in.inv[0]

	first := in.sentinel("the host's password", "host-password")
	second := in.sentinel("the host's second password", "host-password-2")
	refused := in.sentinel("a refused password of the host", "host-refused")
	unwritten := in.sentinel("a password of the host that is not written", "host-unwritten")
	for _, v := range []string{first, second, refused, unwritten} {
		// as a []byte in JSON or in a log line
		in.secret("a password of the host in base64", base64.StdEncoding.EncodeToString([]byte(v)))
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(block))

	token := in.sentinel("cloud token", "cloud-token")
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	sshd.SetPassword(first)
	in.fakeCloudWith(fakehetzner.NewCloud(token, []fakehetzner.CloudServer{{
		ID: 52000061, Name: "own-login", Type: "cpx31", Location: "nbg1", IPv4: "203.0.113.61", IPv6Net: "2001:db8:c2:6::/64", Image: "ubuntu-24.04",
	}}))
	a := in.startReplica("a", func(o *manager.Options) {
		*o = o.WithTesting(manager.Testing{
			SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: cheapHash,
			Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != "203.0.113.61:22" {
					return nil, fmt.Errorf("a test connects to %s", addr)
				}
				return new(net.Dialer).DialContext(ctx, network, fmt.Sprintf("%s:%d", sshd.Host, sshd.Port))
			},
		})
	})
	name := v1alpha1.HostName("own-login", "52000061")
	host := "/api/v1/hosts/" + inv + "/" + name

	expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "own-login", "type": "hetzner-cloud", "credentials": map[string]string{"token": token},
		// the hosts are Available without a login
		"acquisition": map[string]any{"enabled": false},
	}), http.StatusCreated)
	type hostLogin struct {
		Auth, User, HostKey string
		Port                int
	}
	detail := func(got *answer) (d struct {
		Phase, IPv4 string
		Login       *hostLogin
	}) {
		t.Helper()
		expect(t, got, http.StatusOK)
		got.decode(t, &d)
		return d
	}
	eventually(t, "the host refreshed, with its address", 30*time.Second, func() error {
		got := in.bearer(a, in.adminToken, http.MethodGet, host, nil)
		if got.code != http.StatusOK {
			return fmt.Errorf("%v", got)
		}
		if h := detail(got); h.Phase == "" || h.Phase == "Pending" || h.IPv4 == "" {
			return fmt.Errorf("phase %q, IPv4 %q", h.Phase, h.IPv4)
		}
		return nil
	})

	t.Log("the host key, a password that is refused and one that is not written")
	var shown struct{ Address, HostKey, Problem string }
	got := in.bearer(a, in.adminToken, http.MethodPost, host+"/login/host-key", nil)
	expect(t, got, http.StatusOK)
	got.decode(t, &shown)
	if shown.Address != "203.0.113.61" || shown.HostKey != sshd.HostKeyFingerprint() || shown.Problem != "" {
		t.Fatalf("the host key read: %+v, want %s", shown, sshd.HostKeyFingerprint())
	}
	password := func(value string) map[string]any {
		return map[string]any{"auth": "Password", "password": value, "hostKey": shown.HostKey}
	}
	// 409 while the first refresh is not done
	set := func(body map[string]any, want hostLogin) {
		t.Helper()
		var d struct{ Login *hostLogin }
		eventually(t, "the login set", 30*time.Second, func() error {
			got := in.bearer(a, in.adminToken, http.MethodPut, host+"/login", body)
			if got.code != http.StatusOK {
				return fmt.Errorf("%v", got)
			}
			got.decode(t, &d)
			return nil
		})
		if d.Login == nil || *d.Login != want {
			t.Errorf("the login is %+v, want %+v", d.Login, want)
		}
	}
	failed(t, in.bearer(a, in.adminToken, http.MethodPut, host+"/login", password(refused+"\n")))
	failed(t, in.bearer(a, in.adminToken, http.MethodPut, host+"/login", map[string]any{"auth": refused, "user": refused + " ", "hostKey": refused, "password": key, "sshPrivateKey": refused}))
	failed(t, in.bearer(a, in.viewerToken, http.MethodPut, host+"/login", password(refused)))
	a.wire.secretsDown.Store(true)
	if got := in.bearer(a, in.adminToken, http.MethodPut, host+"/login", password(unwritten)); got.code < 500 {
		t.Errorf("without the secret store: %v", got)
	}
	a.wire.secretsDown.Store(false)
	if d := detail(in.bearer(a, in.adminToken, http.MethodGet, host, nil)); d.Login != nil {
		t.Errorf("refused logins left %+v", d.Login)
	}

	t.Log("a password, a key, a password again, none, and a password in the end")
	set(password(first), hostLogin{Auth: "Password", User: "root", Port: 22, HostKey: shown.HostKey})
	set(map[string]any{"auth": "Key", "user": "debian", "port": 2222, "sshPrivateKey": key}, hostLogin{Auth: "Key", User: "debian", Port: 2222})
	pub := in.plantKey("the host's private key", v1alpha1.HostLoginSecretName(name))
	set(password(second), hostLogin{Auth: "Password", User: "root", Port: 22, HostKey: shown.HostKey})
	for range 2 {
		if d := detail(in.bearer(a, in.adminToken, http.MethodDelete, host+"/login", nil)); d.Login != nil {
			t.Errorf("the removed login is %+v", d.Login)
		}
	}
	set(password(first), hostLogin{Auth: "Password", User: "root", Port: 22, HostKey: shown.HostKey})
	detail(in.bearer(a, in.adminToken, http.MethodGet, host, nil))
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, "/api/v1/hosts", nil), http.StatusOK)

	for change, auth := range map[string]string{"set": "Password", "replaced": "Key", "removed": ""} {
		in.waitEvent("api.write with login "+change, func(e audit.Event) bool {
			return e.Event == audit.APIWrite && e.Details["login"] == change && e.Details["loginAuth"] == auth && e.Actor.Name == "token:admin" &&
				strings.HasSuffix(e.Details["path"], "/"+name+"/login")
		})
	}
	if got := sshd.Attempts(); len(got) != 0 {
		t.Errorf("the SSH server saw %d logins, want none: a login that is set starts nothing", len(got))
	}

	// run asks for an action, waits for its end, and returns its message;
	// want is its state, "" for any
	run := func(action, want string) string {
		t.Helper()
		var op struct{ Operation struct{ ID string } }
		eventually(t, "the "+action+" asked for", 30*time.Second, func() error {
			got := in.bearer(a, in.adminToken, http.MethodPost, host+"/actions", map[string]string{"action": action})
			if got.code != http.StatusAccepted {
				return fmt.Errorf("%v", got)
			}
			got.decode(t, &op)
			return nil
		})
		var h struct {
			LastOperation struct{ ID, State, Message string }
		}
		eventually(t, "the "+action+" "+op.Operation.ID, 30*time.Second, func() error {
			in.bearer(a, in.adminToken, http.MethodGet, host, nil).decode(t, &h)
			if h.LastOperation.ID != op.Operation.ID || (h.LastOperation.State != "Succeeded" && h.LastOperation.State != "Failed") {
				return fmt.Errorf("last operation %s", in.mask(fmt.Sprintf("%+v", h.LastOperation)))
			}
			return nil
		})
		if want != "" && h.LastOperation.State != want {
			t.Errorf("%s %s, want %s: %s", action, h.LastOperation.State, want, in.mask(h.LastOperation.Message))
		}
		return h.LastOperation.Message
	}
	t.Log("logins with a wrong password and with the right one, to a server that sends it back")
	sshd.SetPassword(second)
	for _, action := range []string{"inspect", "acquire"} {
		if msg := run(action, "Failed"); !strings.Contains(msg, "the server refused the password") {
			t.Errorf("%s with a wrong password: %s", action, in.mask(msg))
		}
	}
	sshd.SetPassword(first)
	sshd.SetDisks(inspecttest.DisksData)
	run("inspect", "Succeeded")
	sshd.SetDisks(inspecttest.DisksData + "\n" + first + "\n")
	run("inspect", "Succeeded")
	sshd.SetStderr(first + "\n")
	run("inspect", "")
	sshd.SetOutput(inspecttest.AMDRyzenNVMe+"\n"+first+"\n", 0)
	run("acquire", "")
	sshd.SetOutput("", 1)
	run("inspect", "Failed")
	sshd.SetStderr("")
	sshd.SetOutput(inspecttest.AMDRyzenNVMe, 0)

	t.Log("logins with the key, which the server refuses first")
	set(map[string]any{"auth": "Key", "sshPrivateKey": key}, hostLogin{Auth: "Key", User: "root", Port: 22})
	if msg := run("acquire", "Failed"); !strings.Contains(msg, "the server does not take the private key of this host's login for root") {
		t.Errorf("a key that the server refuses: %s", in.mask(msg))
	}
	sshd.Authorize(pub)
	run("inspect", "Succeeded")
	var h v1alpha1.MeshiHost
	if err := testClient.Get(t.Context(), client.ObjectKey{Namespace: inv, Name: name}, &h); err != nil {
		t.Fatal(err)
	}
	if i := h.Status.Inspection; i == nil || i.LoginHostKey != shown.HostKey || i.HostKey != "" {
		t.Errorf("the host's inspection is %+v, want the host key %s of its own login alone", i, shown.HostKey)
	}
	in.checkDatabase(v1alpha1.HostLoginSecretName(name))
}

// checkDatabase searches the files of the database, which has the Secret
// name ("" for any), for every secret value: the Secrets in it are encrypted.
// It does nothing with envtest.
func (in *installation) checkDatabase(name string) {
	in.t.Helper()
	files, err := testFiles()
	if err != nil || testenv.OnDatabase() != (len(files) > 0) {
		in.t.Fatalf("the files of the database: %v, %v", files, err)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	found := len(files) == 0 || name == ""
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			in.t.Fatal(err)
		}
		found = found || strings.Contains(string(data), name)
		for _, v := range in.secrets {
			if strings.Contains(string(data), v.value) {
				in.t.Errorf("%s is in the database's file %s", v.label, filepath.Base(f))
			}
		}
	}
	if !found {
		in.t.Errorf("no file of the database has the Secret %s", name)
	}
}

// plantKey reads a private key that meshi keeps back from the Secret name
// in the first inventory namespace and registers it, the whole PEM, its
// base64 body and each line of it, and the base64 of the whole PEM (a
// []byte in a log line or in JSON), as values that must not leak; it
// returns the public half.
func (in *installation) plantKey(label, name string) ssh.PublicKey {
	in.t.Helper()
	var sec corev1.Secret
	if err := testClient.Get(context.Background(), client.ObjectKey{Namespace: in.inv[0], Name: name}, &sec); err != nil {
		in.t.Fatal(err)
	}
	priv := string(sec.Data[v1alpha1.SSHPrivateKey])
	var body []string
	for _, l := range strings.Split(priv, "\n") {
		if l != "" && !strings.HasPrefix(l, "-----") {
			body = append(body, l)
		}
	}
	whole := []string{priv, strings.Join(body, ""), base64.StdEncoding.EncodeToString([]byte(priv)), base64.RawStdEncoding.EncodeToString([]byte(priv))}
	in.secret(label, append(whole, body...)...)
	signer, err := ssh.ParsePrivateKey([]byte(priv))
	if err != nil {
		in.t.Fatalf("the key does not parse: %v", err)
	}
	return signer.PublicKey()
}

// TestLeakGeneratedKey has meshi make an account's key through the API,
// reads its private half back from the Secret, and inspects a host with
// it; then asks for a new key, which the server refuses until it holds
// the new public key, and turns SSH off. The account keeps its key at the
// ISP. The installation's leak check then searches the logs, the audit
// logs, the API's answers, the events, the account and the host (its
// conditions, last operation and history), and what the ISP got, for
// every private key meshi made and for its base64 body, and for the ISP's
// token; this test checks that the answers, the account and the ISP have
// the public half and the audit log what happened to the key.
func TestLeakGeneratedKey(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-key")
	inv := in.inv[0]
	ctx := context.Background()

	token := in.sentinel("cloud token", "cloud-token")
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	cloud := fakehetzner.NewCloud(token, []fakehetzner.CloudServer{{
		ID: 52000041, Name: "ssh-key", Type: "cpx31", Location: "nbg1", IPv4: sshd.Host, IPv6Net: "2001:db8:c2:5::/64", Image: "ubuntu-24.04",
	}})
	var sent atomic.Int32
	in.providerURLs = map[v1alpha1.ProviderType]string{v1alpha1.ProviderHetznerCloud: in.recordRequests(cloud, func(req, body string) {
		if strings.HasPrefix(req, "POST ") && strings.Contains(body, "public_key") {
			sent.Add(1)
		}
	})}
	a := in.startReplica("a", nil)
	account := "/api/v1/accounts/" + inv + "/key-cloud"
	host := "/api/v1/hosts/" + inv + "/" + v1alpha1.HostName("key-cloud", "52000041")

	plant := func(label string) ssh.PublicKey {
		t.Helper()
		return in.plantKey(label, "key-cloud-ssh")
	}
	// shown is the public key an answer shows.
	shown := func(got *answer) string {
		t.Helper()
		var acct struct {
			SSH *struct {
				PublicKey, FingerprintSHA256 string
				Generated                    bool
			}
		}
		got.decode(t, &acct)
		if acct.SSH == nil || !acct.SSH.Generated {
			t.Fatalf("ssh %+v, want a generated key", acct.SSH)
		}
		return acct.SSH.PublicKey
	}
	line := func(pub ssh.PublicKey) string {
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " meshi:" + inv + "/key-cloud"
	}
	inspect := func(want string) string {
		t.Helper()
		var op struct{ Operation struct{ ID string } }
		// 409 while the operation before (the first refresh) is not done
		eventually(t, "the inspection asked for", 30*time.Second, func() error {
			got := in.bearer(a, in.adminToken, http.MethodPost, host+"/actions", map[string]string{"action": "inspect"})
			if got.code != http.StatusAccepted {
				return fmt.Errorf("%v", got)
			}
			got.decode(t, &op)
			return nil
		})
		var message string
		eventually(t, "the inspection "+op.Operation.ID, 30*time.Second, func() error {
			var h struct {
				LastOperation struct{ ID, State, Message string }
			}
			in.bearer(a, in.adminToken, http.MethodGet, host, nil).decode(t, &h)
			if h.LastOperation.ID != op.Operation.ID || (h.LastOperation.State != "Succeeded" && h.LastOperation.State != "Failed") {
				return fmt.Errorf("last operation %+v", h.LastOperation)
			}
			if h.LastOperation.State != want {
				t.Errorf("inspection %s, want %s: %s", h.LastOperation.State, want, in.mask(h.LastOperation.Message))
			}
			message = h.LastOperation.Message
			return nil
		})
		return message
	}

	// atISP waits until the ISP has the keys, the account shows the last one
	// there, and the audit log says who registered it.
	atISP := func(keys ...ssh.PublicKey) {
		t.Helper()
		name := func(pub ssh.PublicKey) string {
			return "meshi-" + inv + "-key-cloud-" + strings.ReplaceAll(ssh.FingerprintLegacyMD5(pub), ":", "")[:8]
		}
		last := name(keys[len(keys)-1])
		eventually(t, "the key at the ISP as "+last, 30*time.Second, func() error {
			got := in.bearer(a, in.adminToken, http.MethodGet, account, nil)
			var acct struct {
				SSH *struct {
					AtISP *struct{ Name, Message string }
				}
			}
			got.decode(t, &acct)
			if acct.SSH == nil || acct.SSH.AtISP == nil || acct.SSH.AtISP.Name != last || acct.SSH.AtISP.Message != "" {
				return fmt.Errorf("%v", got)
			}
			return nil
		})
		there := cloud.Keys()
		for _, pub := range keys {
			if there[ssh.FingerprintLegacyMD5(pub)] != name(pub) {
				t.Errorf("the keys at the ISP are %v, want %s", there, name(pub))
			}
		}
		in.waitEvent("account.key.registered "+last, func(e audit.Event) bool {
			return e.Event == audit.AccountKeyRegistered && e.Details["name"] == last && e.Actor.Name == "meshi:account-controller" &&
				e.Target != nil && e.Target.Name == "key-cloud"
		})
	}

	t.Log("an account whose key meshi makes")
	created := expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "key-cloud", "type": "hetzner-cloud", "credentials": map[string]string{"token": token},
		"inspection": map[string]any{"port": sshd.Port},
		// the host is Available without a login
		"acquisition": map[string]any{"enabled": false},
	}), http.StatusCreated)
	pub := plant("generated private key")
	if got := shown(created); got != line(pub) {
		t.Errorf("the answer shows %q, want %q", got, line(pub))
	}
	atISP(pub)
	sshd.Authorize(pub)
	eventually(t, "the host refreshed, with its address", 30*time.Second, func() error {
		var h struct{ Phase, IPv4 string }
		got := in.bearer(a, in.adminToken, http.MethodGet, host, nil)
		if got.code != http.StatusOK {
			return fmt.Errorf("%v", got)
		}
		got.decode(t, &h)
		if h.Phase == "" || h.Phase == "Pending" || h.IPv4 == "" {
			return fmt.Errorf("phase %q, IPv4 %q", h.Phase, h.IPv4)
		}
		return nil
	})
	inspect("Succeeded")

	t.Log("a new key, which the server does not hold yet")
	renewed := expect(t, in.bearer(a, in.adminToken, http.MethodPost, account+"/ssh-key", nil), http.StatusOK)
	pub2 := plant("new generated private key")
	if got := shown(renewed); got != line(pub2) || got == line(pub) {
		t.Errorf("the answer shows %q, want %q", got, line(pub2))
	}
	atISP(pub, pub2)
	if msg := inspect("Failed"); !strings.Contains(msg, "the server does not hold the account's key SHA256:") {
		t.Errorf("an old key on the server: %s", in.mask(msg))
	}
	sshd.Authorize(pub2)
	inspect("Succeeded")
	eventually(t, "the account's status.ssh shows the new key", 30*time.Second, func() error {
		var acct v1alpha1.MeshiAccount
		if err := testClient.Get(ctx, client.ObjectKey{Namespace: inv, Name: "key-cloud"}, &acct); err != nil {
			return err
		}
		if st := acct.Status.SSH; st == nil || st.PublicKey != line(pub2) || !st.Generated {
			return fmt.Errorf("status.ssh %+v", st)
		}
		return nil
	})
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, account, nil), http.StatusOK)
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, "/api/v1/accounts", nil), http.StatusOK)
	expect(t, in.bearer(a, in.adminToken, http.MethodGet, host, nil), http.StatusOK)

	if n := sent.Load(); n != 2 {
		t.Errorf("the ISP was sent %d keys, want the two of the account", n)
	}

	t.Log("SSH off: the key goes")
	expect(t, in.bearer(a, in.adminToken, http.MethodPatch, account, map[string]any{"inspection": nil}), http.StatusOK)
	eventually(t, "the key Secret deleted", 30*time.Second, func() error {
		var sec corev1.Secret
		if err := testClient.Get(ctx, client.ObjectKey{Namespace: inv, Name: "key-cloud-ssh"}, &sec); err == nil {
			return errors.New("still there")
		}
		return nil
	})
	for _, change := range []string{"generated", "rotated", "removed"} {
		in.waitEvent("api.write with sshKey "+change, func(e audit.Event) bool {
			named := e.Target != nil && e.Target.Name == "key-cloud" || e.Details["account"] == inv+"/key-cloud"
			return e.Event == audit.APIWrite && e.Details["sshKey"] == change && e.Actor.Name == "token:admin" && named
		})
	}
}

// TestLeakAcquisition has meshi log in by itself, with a password only,
// to servers that come to an account later: with a wrong password, with the right
// one, and to a server whose script fails and whose error output echoes
// the password. The installation's leak check then searches the logs, the
// audit logs, the API's answers, the events, the account and the hosts
// (their conditions, history and acquisition records) for both passwords.
func TestLeakAcquisition(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-acquire")
	inv := in.inv[0]

	right := in.sentinel("SSH password", "ssh-password")
	wrong := in.sentinel("wrong SSH password", "ssh-wrong")
	token := in.sentinel("cloud token", "cloud-token")
	sshd, err := inspecttest.Start(inspecttest.AcquireCloudVM)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	sshd.SetPassword(right)
	sshd.SetMethods(inspecttest.MethodPassword, inspecttest.MethodKeyboardInteractive)
	cloud := fakehetzner.NewCloud(token, nil)
	in.fakeCloudWith(cloud)
	a := in.startReplica("a", nil)
	account := "/api/v1/accounts/" + inv + "/acquire-cloud"

	type hostAnswer struct {
		Phase         string
		IPv4          string
		Acquisition   struct{ State, Message string }
		LastOperation struct{ Action, State, RequestedBy string }
	}
	// acquired adds a server to the account and waits until meshi acquired
	// it, or failed to, by itself; it returns what its host says.
	acquired := func(id int64, state string) hostAnswer {
		t.Helper()
		cloud.AddServer(fakehetzner.CloudServer{
			ID: id, Name: fmt.Sprintf("acquire-%d", id), Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12",
		})
		host := "/api/v1/hosts/" + inv + "/" + v1alpha1.HostName("acquire-cloud", fmt.Sprint(id))
		var h hostAnswer
		// one sync finds the server, one after its first refresh has it
		// acquired
		eventually(t, "the acquisition of server "+fmt.Sprint(id), time.Minute, func() error {
			got := in.bearer(a, in.adminToken, http.MethodGet, host, nil)
			h = hostAnswer{}
			if got.code == http.StatusOK {
				got.decode(t, &h)
			}
			if h.Acquisition.State == state && h.LastOperation.Action == "acquire" {
				return nil
			}
			if got.code != http.StatusOK || h.Acquisition.State == "waiting" {
				expect(t, in.bearer(a, in.adminToken, http.MethodPost, account+"/sync", nil), http.StatusAccepted)
			}
			return fmt.Errorf("%d: phase %q, acquisition %s, last operation %+v", got.code, h.Phase, in.mask(fmt.Sprint(h.Acquisition)), h.LastOperation)
		})
		if h.LastOperation.RequestedBy != "meshi" {
			t.Errorf("server %d: last operation %+v, want one of meshi's own", id, h.LastOperation)
		}
		return h
	}

	t.Log("a wrong password, allowed to the first host key")
	expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "acquire-cloud", "type": "hetzner-cloud", "credentials": map[string]string{"token": token},
		"inspection":  map[string]any{"sshPrivateKey": nil, "password": wrong, "passwordToNewHostKey": true, "port": sshd.Port},
		"acquisition": map[string]any{"enabled": true},
	}), http.StatusCreated)
	in.acquiresLater(a, account)
	if h := acquired(52000051, "failed"); h.Phase != "Pending" || !strings.Contains(h.Acquisition.Message, "the server refused the password") {
		t.Errorf("a wrong password: phase %s, %s", h.Phase, in.mask(h.Acquisition.Message))
	}

	t.Log("the right password")
	expect(t, in.bearer(a, in.adminToken, http.MethodPatch, account, map[string]any{
		"inspection": map[string]any{"password": right, "passwordToNewHostKey": true, "port": sshd.Port},
	}), http.StatusOK)
	// Pending: what is on its disks waits for a person's decision
	if h := acquired(52000052, "acquired"); h.Phase != "Pending" {
		t.Errorf("the right password: phase %s, %s", h.Phase, in.mask(h.Acquisition.Message))
	}

	t.Log("a script that fails, on a server that says the password")
	sshd.SetOutput("password: "+right+"\n", 3)
	sshd.SetStderr("sh: " + right + ": not found\n")
	if h := acquired(52000053, "failed"); h.Phase != "Pending" {
		t.Errorf("a failing script: phase %s, %s", h.Phase, in.mask(h.Acquisition.Message))
	}
	for _, path := range []string{account, "/api/v1/accounts", "/api/v1/hosts", "/api/v1/summary"} {
		expect(t, in.bearer(a, in.adminToken, http.MethodGet, path, nil), http.StatusOK)
	}
	in.waitEvent("operation.failed of an acquire", func(e audit.Event) bool {
		return e.Event == audit.OperationFailed && e.Details["action"] == "acquire"
	})
}

// TestLeakAcquireRescue acquires a Hetzner Cloud server through its rescue
// system with a key meshi made, once with success and once where the
// script fails. Hetzner Cloud answers the arming of a rescue system with
// its root password: the installation's leak check then searches the logs,
// the audit logs, the API's answers, the events, the account and the host
// (its conditions, checkpoints, last operation and history) for both
// passwords and the private key.
func TestLeakAcquireRescue(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-rescue")
	inv := in.inv[0]

	const id, address = 52000061, "198.51.100.61"
	token := in.sentinel("cloud token", "cloud-token")
	cloud := fakehetzner.NewCloud(token, []fakehetzner.CloudServer{{
		ID: id, Name: "rescue", Type: "cx22", Location: "nbg1", IPv4: address, Image: "debian-12",
	}})
	cloud.SetActionDuration(0)
	var broken atomic.Bool
	srv, err := installtest.Start(installtest.Options{
		Address: address, BootTime: 20 * time.Millisecond,
		Exec: func(c *installtest.Command) (int, bool) {
			if c.Line == inspect.LookCommand {
				script, _ := io.ReadAll(c.Stdin)
				_, _ = io.WriteString(c.Stdout, inspecttest.DisksAnswer(inspecttest.DisksEmpty, string(script)))
				return 0, true
			}
			if c.Line != inspect.AcquireCommand {
				return 0, false
			}
			_, _ = io.Copy(io.Discard, c.Stdin)
			if broken.Load() {
				_, _ = io.WriteString(c.Stderr, "sh: not found\n")
				return 127, true
			}
			_, _ = io.WriteString(c.Stdout, inspecttest.AcquireCloudVM)
			return 0, true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	if err := cloud.SetMachine(id, srv); err != nil {
		t.Fatal(err)
	}
	// before the leak check, which a cleanup registered earlier runs
	t.Cleanup(func() { in.secret("root password of a rescue system", cloud.RescuePasswords()...) })
	in.fakeCloudWith(cloud)
	a := in.startReplica("a", func(o *manager.Options) {
		*o = o.WithTesting(manager.Testing{
			SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: cheapHash, Dial: srv.Dial,
		})
	})
	account := "/api/v1/accounts/" + inv + "/rescue-cloud"
	name := v1alpha1.HostName("rescue-cloud", fmt.Sprint(id))
	host := "/api/v1/hosts/" + inv + "/" + name

	expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "rescue-cloud", "type": "hetzner-cloud", "credentials": map[string]string{"token": token},
		"inspection": map[string]any{"passwordToNewHostKey": true},
		// the host is Available without a login
		"acquisition": map[string]any{"enabled": false},
	}), http.StatusCreated)
	in.plantKey("generated private key", "rescue-cloud-ssh")

	acquire := func(want string) {
		t.Helper()
		var op struct{ Operation struct{ ID string } }
		// refused until the host is listed and its first refresh is done
		eventually(t, "the acquisition asked for", 30*time.Second, func() error {
			got := in.bearer(a, in.adminToken, http.MethodPost, host+"/actions", map[string]string{"action": "acquire-rescue", "confirm": name})
			if got.code != http.StatusAccepted {
				return fmt.Errorf("%v", got)
			}
			got.decode(t, &op)
			return nil
		})
		// meshi looks at the server every few seconds
		eventually(t, "the acquisition "+op.Operation.ID, 5*time.Minute, func() error {
			var h struct {
				LastOperation struct{ ID, State, Step, Message string }
			}
			in.bearer(a, in.adminToken, http.MethodGet, host, nil).decode(t, &h)
			if h.LastOperation.ID != op.Operation.ID || (h.LastOperation.State != "Succeeded" && h.LastOperation.State != "Failed") {
				return fmt.Errorf("last operation %+v", h.LastOperation)
			}
			if h.LastOperation.State != want {
				t.Errorf("acquisition %s, want %s: %s", h.LastOperation.State, want, in.mask(h.LastOperation.Message))
			}
			return nil
		})
	}
	acquire("Succeeded")
	broken.Store(true)
	acquire("Failed")

	if got := cloud.RescuePasswords(); len(got) != 2 {
		t.Errorf("the fake Cloud gave %d rescue passwords, want one for each acquisition", len(got))
	}
	if got := srv.System(); got != installtest.SystemRunning || srv.Armed() {
		t.Errorf("the server runs %s, its rescue system armed: %v", got, srv.Armed())
	}
	for _, path := range []string{account, "/api/v1/accounts", host, host + "/disks", "/api/v1/hosts", "/api/v1/summary"} {
		expect(t, in.bearer(a, in.adminToken, http.MethodGet, path, nil), http.StatusOK)
	}
	in.waitEvent("operation.failed of an acquire-rescue", func(e audit.Event) bool {
		return e.Event == audit.OperationFailed && e.Details["action"] == "acquire-rescue"
	})
}
