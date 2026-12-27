// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/idp/githubtest"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/local"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/secrets"
)

// together runs fns at once and waits for them all.
func together(fns ...func()) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, f := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			f()
		}()
	}
	close(start)
	wg.Wait()
}

// burst sends n GETs of path to r at once with the browser's cookies and
// counts the answers by status and error code ("200", "503
// auth_unavailable").
func (b *browser) burst(r *replica, n int, path string) map[string]int {
	cookies := b.jar.Cookies(mustURL(b.t, r.api))
	c := &http.Client{Timeout: time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: n}}
	defer c.CloseIdleConnections()
	var mu sync.Mutex
	counts := map[string]int{}
	fns := make([]func(), n)
	for i := range fns {
		fns[i] = func() {
			key := ""
			req, _ := http.NewRequest(http.MethodGet, r.api+path, nil)
			for _, ck := range cookies {
				req.AddCookie(ck)
			}
			resp, err := c.Do(req)
			if err != nil {
				key = "error " + err.Error()
			} else {
				data, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				a := &answer{code: resp.StatusCode, body: string(data)}
				code, _ := a.apiError()
				key = strings.TrimSpace(fmt.Sprintf("%d %s", resp.StatusCode, code))
			}
			mu.Lock()
			counts[key]++
			mu.Unlock()
		}
	}
	together(fns...)
	return counts
}

// keyRetired checks that the browser's session has ended on r because its key
// left the keyring. r says so while the session has a record. The leader's
// clean-up deletes that every minute (docs/design.md, "Sessions across
// replicas"), and then the answer is revoked, whatever ended the session
// (docs/reference.md, "Session end reasons"): that counts only when the record
// is gone, and the audit log has the key as the reason, once.
func (b *browser) keyRetired(r *replica) error {
	b.t.Helper()
	a := b.get(r, "/api/v1/session")
	code, why := a.apiError()
	if a.code != http.StatusUnauthorized || code != "session_ended" || (why != "key_retired" && why != "revoked") {
		return fmt.Errorf("want 401 session_ended key_retired, got %v", a)
	}
	if why == "key_retired" {
		return nil
	}
	name := b.sessionName()
	if err := testClient.Get(context.Background(), client.ObjectKey{Namespace: b.in.ns, Name: name}, &authv1alpha1.MeshiSession{}); !apierrors.IsNotFound(err) {
		return fmt.Errorf("want 401 session_ended key_retired, as the session has its record (%v), got %v", err, a)
	}
	ended := func(e audit.Event) bool {
		return e.Event == audit.SessionEnded && e.Reason == "key_retired" && e.Target != nil && e.Target.Name == name
	}
	b.in.waitEvent("session.ended key_retired of "+b.name, ended)
	if n := b.in.countEvents(ended); n != 1 {
		return fmt.Errorf("%d session.ended events, want 1", n)
	}
	return nil
}

// sessionsOf is the number of sessions of the MeshiUser name.
func (in *installation) sessionsOf(name string) int {
	in.t.Helper()
	var list authv1alpha1.MeshiSessionList
	if err := in.client.List(context.Background(), &list, client.InNamespace(in.ns)); err != nil {
		in.t.Fatal(err)
	}
	n := 0
	for _, s := range list.Items {
		if s.Spec.User != nil && s.Spec.User.Name == name {
			n++
		}
	}
	return n
}

// replicasConfig is auth.yaml of TestReplicas: local users with a
// lockout after 3 failures, an OIDC provider and GitHub.
const replicasConfig = `publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
local:
  enabled: true
  lockout: {attempts: 3, duration: 10m}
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
  - name: corp-viewers
    role: viewer
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-viewers}]
  - name: gh-admins
    role: admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: gh, name: %s}]
`

// TestReplicas runs two replicas of one installation, each with its own
// cache and API server, and checks that what one does the other sees:
// sessions, sign-out, the step and login cookies, TOTP codes, lockouts,
// eviction, bindings written with kubectl, GitHub, the activity and the
// keyring.
func TestReplicas(t *testing.T) {
	needEnv(t)
	t.Parallel()
	ctx := context.Background()
	in := newInstallation(t, "replicas", "replicas-inv")
	inv := in.inv[0]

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
	in.writeConfig(fmt.Sprintf(replicasConfig, corp.Issuer(), corp.ClientID(), gh.URL(), githubtest.PeopleOrg, gh.ClientID(),
		githubtest.PeopleOrg+"/"+githubtest.TeamAdmins))
	a := in.startReplica("a", nil)
	b := in.startReplica("b", nil)
	a.waitSessions()
	b.waitSessions()
	both := []*replica{a, b}
	// viewer adds a person of corp in meshi-viewers.
	viewer := func(name string) {
		corp.SetIdentity(oidctest.Identity{Name: name, Groups: []string{oidctest.GroupUsers, oidctest.GroupViewers}})
	}

	// The session whose activity is checked at the end (after 30s).
	viewer("ivy")
	ivy := in.browser("ivy")
	ivy.mustProviderSignIn(a, a, "corp", corp.Authorize, "ivy")
	ivySince := time.Now()

	t.Log("a session made on a works on b at once, by a live read; past the live-read limit b answers 503, not 401")
	b.wire.hold()
	tok := in.browser("token session")
	tok.tokenSignIn(a, in.adminToken)
	if err := tok.works(b); err != nil {
		t.Fatalf("a session made a moment ago on a, on b: %v", err)
	}
	counts := tok.burst(b, 150, "/api/v1/provider-types")
	if counts["200"] == 0 || counts["503 auth_unavailable"] == 0 || counts["200"]+counts["503 auth_unavailable"] != 150 {
		t.Errorf("150 requests at once on b with a session its cache does not hold: %v", counts)
	}
	b.wire.release()
	eventually(t, "b's cache holds the session", 30*time.Second, func() error {
		if c := tok.burst(b, 40, "/api/v1/provider-types"); c["200"] != 40 {
			return fmt.Errorf("%v", c)
		}
		return nil
	})

	t.Log("a sign-out on a holds on b within 2 seconds")
	viewer("sam")
	sam := in.browser("sam")
	sam.mustProviderSignIn(a, a, "corp", corp.Authorize, "sam")
	eventually(t, "sam's session on b", 10*time.Second, func() error { return sam.works(b) })
	cookie := sam.cookie(session.SessionCookie)
	expect(t, sam.post(a, "/api/v1/auth/logout", nil), http.StatusOK)
	sam.setCookie(session.SessionCookie, cookie)
	// Each replica sees it in its own cache, and b's may be ahead of a's.
	for _, r := range both {
		eventually(t, "sam's session ended on "+r.name, 2*time.Second, func() error { return sam.ended(r, "") })
	}

	t.Log("a local user, made by alice (user-admin) with her session started on a and finished on b")
	admin := in.browser("alice")
	admin.mustProviderSignIn(a, b, "corp", corp.Authorize, "alice")
	lena := admin.createUser(a, "lena")
	admin.bind(b, "lena-viewer", "viewer", []string{"*"}, userSubject("lena"))
	admin.seen(a, "lena", "with a password", func(u apiUser) bool { return u.PasswordMustChange })
	first := in.browser("lena first")
	first.localSignIn(a, lena)

	t.Log("a step cookie made on a is taken on b")
	step := in.browser("lena step")
	ans := expect(t, step.passwordStep(a, lena.name, lena.password), http.StatusOK)
	step.finishLocal(b, lena, ans)
	for _, r := range both {
		if err := step.works(r); err != nil {
			t.Error(err)
		}
	}

	t.Log("one TOTP code, sent to a and b at once, signs in once")
	x, y := in.browser("lena x"), in.browser("lena y")
	expectNext(t, x.passwordStep(a, lena.name, lena.password), "mfa")
	expectNext(t, y.passwordStep(b, lena.name, lena.password), "mfa")
	code, codeStep := lena.code()
	var ax, ay *answer
	together(
		func() { ax = x.post(a, "/api/v1/auth/login/mfa", map[string]string{"code": code}) },
		func() { ay = y.post(b, "/api/v1/auth/login/mfa", map[string]string{"code": code}) },
	)
	lena.taken(codeStep)
	if (ax.code == http.StatusOK) == (ay.code == http.StatusOK) || (ax.code != http.StatusUnauthorized && ay.code != http.StatusUnauthorized) {
		t.Errorf("one code twice: one sign-in and one 401 expected:\n%v\n%v", ax, ay)
	}
	in.waitEvent("auth.mfa.failure code_used", func(e audit.Event) bool {
		return e.Event == audit.MFAFailure && e.Reason == "code_used" && e.Target != nil && e.Target.Name == "lena"
	})

	t.Log("wrong codes on a and b at once lock lena once; codes sent after the lock sign nobody in")
	sessionsBefore := in.sessionsOf("lena")
	type pending struct {
		b *browser
		r *replica
	}
	var wrong, right []pending
	for i := range 8 {
		p := pending{in.browser(fmt.Sprintf("lena attempt %d", i)), both[i%2]}
		expectNext(t, p.b.passwordStep(p.r, lena.name, lena.password), "mfa")
		if i < 6 {
			wrong = append(wrong, p)
		} else {
			right = append(right, p)
		}
	}
	bad := lena.wrongCode()
	results := make([]*answer, len(wrong))
	var fns []func()
	for i, p := range wrong {
		fns = append(fns, func() { results[i] = p.b.post(p.r, "/api/v1/auth/login/mfa", map[string]string{"code": bad}) })
	}
	together(fns...)
	for _, res := range results {
		if res.code != http.StatusUnauthorized {
			t.Errorf("a wrong code: %v", res)
		}
	}
	eventually(t, "lena locked", 10*time.Second, func() error {
		var u authv1alpha1.MeshiUser
		if err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: "lena"}, &u); err != nil {
			return err
		}
		if u.Status.LockedUntil == nil || !u.Status.LockedUntil.After(time.Now()) {
			return fmt.Errorf("not locked: %+v", u.Status)
		}
		return nil
	})
	in.waitEvent("auth.lockout of lena", func(e audit.Event) bool {
		return e.Event == audit.Lockout && e.Target != nil && e.Target.Name == "lena"
	})
	code, _ = lena.code()
	results = make([]*answer, len(right))
	fns = nil
	for i, p := range right {
		fns = append(fns, func() { results[i] = p.b.post(p.r, "/api/v1/auth/login/mfa", map[string]string{"code": code}) })
	}
	together(fns...)
	for _, res := range results {
		if res.code != http.StatusUnauthorized {
			t.Errorf("the right code of a locked user: %v", res)
		}
	}
	if n := in.countEvents(func(e audit.Event) bool {
		return e.Event == audit.Lockout && e.Target != nil && e.Target.Name == "lena"
	}); n != 1 {
		t.Errorf("%d auth.lockout events for lena, want 1", n)
	}
	if n := in.sessionsOf("lena"); n != sessionsBefore {
		t.Errorf("lena has %d sessions, %d before the lock", n, sessionsBefore)
	}
	expect(t, admin.post(a, "/api/v1/users/lena/unlock", map[string]string{"reason": "the test unlocks lena"}), http.StatusNoContent)
	admin.seen(b, "lena", "unlocked", func(u apiUser) bool { return u.LockedUntil == nil })
	unlocked := in.browser("lena unlocked")
	unlocked.localSignIn(b, lena)

	t.Log("the ticket of a sign-in on b lets lena in on a; one code sent to a and b at once gives one ticket, and it holds on both")
	admin.bind(a, "lena-user-admin", "user-admin", []string{"*"}, userSubject("lena"))
	eventually(t, "lena's role on both replicas", 10*time.Second, func() error {
		for _, r := range both {
			if s := unlocked.session(r); !s.hasRole("user-admin") {
				return fmt.Errorf("replica %s: %+v", r.name, s.Roles)
			}
		}
		return nil
	})
	unlocked.createUser(a, "petra")
	unlocked.setFactor("")
	code, codeStep = lena.code()
	together(
		func() { ax = unlocked.post(a, "/api/v1/session/factor", map[string]string{"code": code}) },
		func() { ay = unlocked.post(b, "/api/v1/session/factor", map[string]string{"code": code}) },
	)
	lena.taken(codeStep)
	if ay.code == http.StatusOK {
		ax, ay = ay, ax
	}
	expect(t, ax, http.StatusOK)
	expectError(t, ay, http.StatusConflict, "code_used", "")
	for i, r := range both {
		unlocked.createUser(r, fmt.Sprintf("petra-%d", i))
	}

	t.Log("a ticket is of its session: another session of lena's cannot use it")
	other := in.browser("lena, another session")
	other.localSignIn(a, lena)
	other.setFactor(unlocked.factorTicket())
	for _, r := range both {
		expectError(t, other.post(r, "/api/v1/users", map[string]string{"name": "petra-3"}), http.StatusForbidden, "second_factor_required", "code")
	}

	t.Log("the sixth session of evan ends the oldest, on both replicas")
	viewer("evan")
	var evan []*browser
	for i := range 6 {
		e := in.browser(fmt.Sprintf("evan %d", i))
		e.mustProviderSignIn(both[i%2], both[(i+1)%2], "corp", corp.Authorize, "evan")
		evan = append(evan, e)
	}
	evanUser := evan[5].session(a).Principal.User
	eventually(t, "evan's oldest session ended", 10*time.Second, func() error {
		for _, r := range both {
			if err := evan[0].ended(r, ""); err != nil {
				return err
			}
		}
		return nil
	})
	for _, e := range evan[1:] {
		for _, r := range both {
			if err := e.works(r); err != nil {
				t.Error(err)
			}
		}
	}
	if n := in.sessionsOf(evanUser); n != 5 {
		t.Errorf("evan has %d sessions, want 5", n)
	}
	in.waitEvent("session.ended evicted", isEvent(audit.SessionEnded, "evicted"))

	t.Log("a binding written with kubectl holds on both replicas and is in the audit log")
	viewer("kim")
	kim := in.browser("kim")
	kim.mustProviderSignIn(b, b, "corp", corp.Authorize, "kim")
	kimUser := kim.session(b).Principal.User
	can := func(perm string, want bool) {
		t.Helper()
		eventually(t, fmt.Sprintf("kim's %s in %s is %v", perm, inv, want), 10*time.Second, func() error {
			for _, r := range both {
				if got := kim.session(r).can(perm, inv); got != want {
					return fmt.Errorf("replica %s: %v", r.name, got)
				}
			}
			return nil
		})
	}
	can("hosts.operate", false)
	rb := &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: "kim-operator"},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role: "operator", Namespaces: []string{inv},
			Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: kimUser}},
		},
	}
	if err := testClient.Create(ctx, rb, client.FieldOwner("kubectl-create")); err != nil {
		t.Fatal(err)
	}
	can("hosts.operate", true)
	can("hosts.delete", false)
	rb.Spec.Role = "admin"
	if err := testClient.Update(ctx, rb, client.FieldOwner("kubectl-edit")); err != nil {
		t.Fatal(err)
	}
	can("hosts.delete", true)
	if err := testClient.Delete(ctx, rb); err != nil {
		t.Fatal(err)
	}
	can("hosts.operate", false)
	for _, actor := range []string{"kubernetes:kubectl-create", "kubernetes:kubectl-edit", "kubernetes:unknown"} {
		in.waitEvent("auth.external-change by "+actor, func(e audit.Event) bool {
			return e.Event == audit.ExternalChange && e.Actor.Name == actor && e.Target != nil && e.Target.Name == "kim-operator"
		})
	}

	t.Log("a provider sign-in started on a with a session and called back on b ends the old session")
	viewer("rita")
	rita := in.browser("rita")
	rita.mustProviderSignIn(a, a, "corp", corp.Authorize, "rita")
	oldCookie, oldName := rita.cookie(session.SessionCookie), rita.sessionName()
	rita.mustProviderSignIn(a, b, "corp", corp.Authorize, "rita")
	if rita.sessionName() == oldName {
		t.Fatal("the second sign-in kept the old session")
	}
	old := in.browser("rita's old cookie")
	old.setCookie(session.SessionCookie, oldCookie)
	eventually(t, "rita's old session ended", 10*time.Second, func() error {
		for _, r := range both {
			if err := old.ended(r, ""); err != nil {
				return err
			}
			if err := rita.works(r); err != nil {
				return err
			}
		}
		return nil
	})
	in.waitEvent("session.ended replaced", func(e audit.Event) bool {
		return e.Event == audit.SessionEnded && e.Reason == "replaced" && e.Target != nil && e.Target.Name == oldName
	})

	t.Log("GitHub: a member of the admins' team signs in (start on a, callback on b); the token is revoked; a pending invitation and a non-member do not")
	ghAlice := in.browser("github alice")
	ghAlice.mustProviderSignIn(a, b, "gh", gh.Authorize, "alice")
	s := ghAlice.session(a)
	if s.Principal.Method != "github" || !s.hasRole("admin") {
		t.Errorf("alice of GitHub: %+v", s)
	}
	if err := ghAlice.works(b); err != nil {
		t.Error(err)
	}
	eventually(t, "GitHub's token revoked", 10*time.Second, func() error {
		if n := gh.ActiveTokens(); n != 0 {
			return fmt.Errorf("%d tokens active", n)
		}
		return nil
	})
	for _, who := range []string{"erin", "dave"} {
		res := in.browser("github "+who).providerSignIn(b, a, "gh", gh.Authorize, who)
		if signInError(res) == "" {
			t.Errorf("%s of GitHub signed in: %v (Location %s)", who, res, res.loc)
		}
	}

	t.Log("the activity written by a is what b reports; a forged time is not")
	time.Sleep(time.Until(ivySince.Add(session.ActivityInterval + 2*time.Second)))
	expect(t, ivy.post(a, "/api/v1/session/activity", nil), http.StatusNoContent)
	var rec authv1alpha1.MeshiSession
	eventually(t, "ivy's activity in her record", 10*time.Second, func() error {
		if err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: ivy.sessionName()}, &rec); err != nil {
			return err
		}
		if rec.Status.LastActivityAt == nil {
			return fmt.Errorf("no lastActivityAt")
		}
		return nil
	})
	written := rec.Status.LastActivityAt.Time
	eventually(t, "b reports ivy's activity", 10*time.Second, func() error {
		got := ivy.session(b).Session
		if !got.LastActivityAt.Equal(written) || !got.LastActivityAt.After(got.CreatedAt) {
			return fmt.Errorf("b: last activity %s, created %s, written %s", got.LastActivityAt, got.CreatedAt, written)
		}
		return nil
	})
	forged := rec.DeepCopy()
	forged.Status.LastActivityAt = &metav1.Time{Time: time.Now().Add(time.Hour).Truncate(time.Second)}
	if err := testClient.Status().Patch(ctx, forged, client.MergeFrom(&rec)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "b ignores a forged activity", 10*time.Second, func() error {
		got := ivy.session(b).Session
		if !got.LastActivityAt.Equal(got.CreatedAt) {
			return fmt.Errorf("b: last activity %s, created %s", got.LastActivityAt, got.CreatedAt)
		}
		return nil
	})

	t.Log("a deleted keyring: one new ring for every replica; every old session ends")
	oldA, oldB := in.browser("old session of a"), in.browser("old session of b")
	oldA.tokenSignIn(a, in.viewerToken)
	oldB.tokenSignIn(b, in.viewerToken)
	if err := testClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: secrets.KubernetesSecretName(secrets.ItemKeyring)}}); err != nil {
		t.Fatal(err)
	}
	c := in.startReplica("c", nil)
	c.waitSessions()
	all := []*replica{a, b, c}
	fresh := in.browser("new session of c")
	eventually(t, "a session made on c", 30*time.Second, func() error {
		res := fresh.post(c, "/api/v1/auth/login/token", map[string]string{"token": in.viewerToken})
		if res.code != http.StatusOK {
			return fmt.Errorf("%v", res)
		}
		return nil
	})
	for _, r := range all {
		if err := fresh.works(r); err != nil {
			t.Errorf("a session of the new ring: %v", err)
		}
	}
	// Every replica has the new ring now, as it took a session of it: an old
	// session opens nothing from here on. Waiting for that would hide one that
	// works until the leader's clean-up deletes it.
	for _, br := range []*browser{oldA, oldB, ivy, admin, rita} {
		for _, r := range all {
			if err := br.keyRetired(r); err != nil {
				t.Errorf("%s: %v", br.name, err)
			}
		}
	}
	var ring corev1.Secret
	if err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: secrets.KubernetesSecretName(secrets.ItemKeyring)}, &ring); err != nil {
		t.Fatal(err)
	}
	var keys []json.RawMessage
	if err := json.Unmarshal(ring.Data[keyring.DataKey], &keys); err != nil || len(keys) != 1 {
		t.Errorf("the new ring has %d keys (%v), want 1", len(keys), err)
	}
	time.Sleep(time.Second)
	if n := in.countEvents(isEvent(audit.KeyringCreated, "")); n != 2 {
		t.Errorf("%d keyring.created events, want 2 (the first ring and the one after the deletion)", n)
	}
}

// expectNext fails the test unless a is a sign-in step with next.
func expectNext(t testing.TB, a *answer, next string) {
	t.Helper()
	var st signInStep
	if a.code != http.StatusOK || json.Unmarshal([]byte(a.body), &st) != nil || st.Next != next {
		t.Fatalf("want the step %s: %v", next, a)
	}
}

// TestBootstrapOnce: the bootstrap user's one-time password, taken on
// two replicas at once, makes one password; the bootstrap Secret goes,
// once.
func TestBootstrapOnce(t *testing.T) {
	needEnv(t)
	t.Parallel()
	ctx := context.Background()
	in := newInstallation(t, "bootstrap")
	in.writeConfig(`publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
local:
  enabled: true
  bootstrap: {username: admin}
  mfa: {required: false}
`)
	a := in.startReplica("a", nil)
	b := in.startReplica("b", nil)
	a.waitSessions()
	b.waitSessions()
	bootName := secrets.KubernetesSecretName(secrets.ItemBootstrap)
	var boot corev1.Secret
	eventually(t, "the bootstrap Secret", time.Minute, func() error {
		return testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: bootName}, &boot)
	})
	user, temp := string(boot.Data[local.KeyUsername]), string(boot.Data[local.KeyPassword])
	in.secret("bootstrap password", temp)
	if user != "admin" || temp == "" {
		t.Fatalf("the bootstrap Secret names %q", user)
	}

	pa, pb := in.browser("admin on a"), in.browser("admin on b")
	expectNext(t, pa.passwordStep(a, user, temp), "password-change")
	expectNext(t, pb.passwordStep(b, user, temp), "password-change")
	newA, newB := in.newPassword("new password set on a"), in.newPassword("new password set on b")
	var ra, rb *answer
	together(
		func() { ra = pa.post(a, "/api/v1/auth/login/password-change", map[string]string{"newPassword": newA}) },
		func() { rb = pb.post(b, "/api/v1/auth/login/password-change", map[string]string{"newPassword": newB}) },
	)
	var won string
	var winner, other *replica
	switch {
	case ra.code == http.StatusOK && rb.code != http.StatusOK:
		won, winner, other = newA, a, b
	case rb.code == http.StatusOK && ra.code != http.StatusOK:
		won, winner, other = newB, b, a
	default:
		t.Fatalf("two password changes with one bootstrap password: one must win:\n%v\n%v", ra, rb)
	}
	t.Logf("replica %s set the password", winner.name)
	eventually(t, "the bootstrap Secret gone", 30*time.Second, func() error {
		err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: bootName}, &corev1.Secret{})
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("still there (%v)", err)
		}
		return nil
	})
	in.waitEvent("bootstrap.used", isEvent(audit.BootstrapUsed, ""))
	time.Sleep(time.Second)
	for _, ev := range []string{audit.BootstrapCreated, audit.BootstrapUsed} {
		if n := in.countEvents(isEvent(ev, "")); n != 1 {
			t.Errorf("%d %s events, want 1", n, ev)
		}
	}
	for _, r := range []*replica{a, b} {
		res := in.browser("the one-time password again").passwordStep(r, user, temp)
		if res.code != http.StatusUnauthorized {
			t.Errorf("the one-time password after its use: %v", res)
		}
	}
	again := in.browser("admin again")
	again.localSignIn(other, &localUser{name: user, password: won})
	for _, r := range []*replica{a, b} {
		if err := again.works(r); err != nil {
			t.Error(err)
		}
	}

	t.Log("the first administrator has role bindings of their own, made once")
	var bindings authv1alpha1.MeshiRoleBindingList
	if err := testClient.List(ctx, &bindings, client.InNamespace(in.ns)); err != nil || len(bindings.Items) != 2 {
		t.Errorf("%d role bindings (%v)", len(bindings.Items), err)
	}
	if n := in.countEvents(isEvent(audit.BindingCreated, "")) - in.countEvents(isEvent(audit.BindingDeleted, "")); n != 2 {
		t.Errorf("the audit log has %d role bindings", n)
	}
	if n := in.countEvents(isEvent(audit.ExternalChange, "")); n != 0 {
		t.Errorf("%d of meshi's own changes count as made around it", n)
	}

	t.Log("another name in the file takes nothing away, and mfa.required ends the session without a second factor")
	in.writeConfig(`publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
local:
  enabled: true
  bootstrap: {username: root}
  mfa: {required: false}
`)
	for _, r := range []*replica{a, b} {
		eventually(t, "the new auth.yaml on "+r.name, time.Minute, func() error {
			if !strings.Contains(r.logs.String(), "this is not a fresh installation") {
				return errors.New("nothing about the new name in the log")
			}
			return nil
		})
		if s := again.session(r); !s.hasRole("user-admin") || !s.hasRole("admin") {
			t.Errorf("on %s the roles are %+v", r.name, s.Roles)
		}
	}
	in.writeConfig(`publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
local:
  enabled: true
`)
	for _, r := range []*replica{a, b} {
		eventually(t, "the session without a second factor ended on "+r.name, time.Minute, func() error { return again.ended(r, "mfa_required") })
	}
	admin := &localUser{name: user, password: won}
	again.localSignIn(a, admin)
	if s := again.session(b); !s.Principal.MFA || !s.hasRole("user-admin") || !s.hasRole("admin") {
		t.Errorf("after the set-up of an app: %+v %+v", s.Principal, s.Roles)
	}
}

// TestStoreDown: a replica that starts while the secret store does not
// answer serves the shared tokens and answers sessions with 503 while
// the other replica serves them, and serves them once the store answers.
func TestStoreDown(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "storedown")
	in.writeConfig("publicURL: {{publicURL}}\nthrottle: {failuresPerAddress: 1000}\n")
	a := in.startReplica("a", nil)
	a.waitSessions()
	s := in.browser("token session")
	s.tokenSignIn(a, in.adminToken)

	b := in.startReplica("b", nil, func(r *replica) { r.wire.secretsDown.Store(true) })
	b.waitSessions()
	expect(t, in.bearer(b, in.adminToken, http.MethodGet, "/api/v1/info", nil), http.StatusOK)
	res := s.get(b, "/api/v1/session")
	expectError(t, res, http.StatusServiceUnavailable, "auth_unavailable", "")
	if res.hdr.Get("Retry-After") == "" {
		t.Errorf("a 503 without Retry-After: %v", res)
	}
	expectError(t, in.browser("token sign-in on b").post(b, "/api/v1/auth/login/token", map[string]string{"token": in.viewerToken}),
		http.StatusServiceUnavailable, "auth_unavailable", "")
	if err := s.works(a); err != nil {
		t.Errorf("replica a while b cannot read the store: %v", err)
	}
	eventually(t, "b's log and audit log", 10*time.Second, func() error {
		if !strings.Contains(b.logs.String(), "cannot read the keyring") {
			return fmt.Errorf("no ERROR line about the keyring")
		}
		for _, e := range b.auditEvents() {
			if e.Event == audit.Unavailable {
				return nil
			}
		}
		return fmt.Errorf("no auth.unavailable")
	})

	b.wire.secretsDown.Store(false)
	// Each 503 is held back to one ERROR line a minute; polling once a
	// second is enough.
	eventuallyEvery(t, "b serves the session once the store answers", time.Minute, time.Second, func() error { return s.works(b) })
	fresh := in.browser("token sign-in on b, later")
	fresh.tokenSignIn(b, in.viewerToken)
	if err := fresh.works(a); err != nil {
		t.Error(err)
	}
}

// TestPublicURLAtRuntime: publicURL written into auth.yaml while two
// replicas run, whose namespace is not one they watch, turns sign-in
// sessions on in both, with one keyring.
func TestPublicURLAtRuntime(t *testing.T) {
	needEnv(t)
	t.Parallel()
	ctx := context.Background()
	in := newInstallation(t, "late", "late-inv")
	in.writeConfig("throttle: {failuresPerAddress: 1000}\n")
	a := in.startReplica("a", nil)
	b := in.startReplica("b", nil)
	for _, r := range []*replica{a, b} {
		if on, err := r.sessionsOn(); err != nil || on {
			t.Errorf("replica %s without publicURL: sessions %v (%v)", r.name, on, err)
		}
		expect(t, in.bearer(r, in.adminToken, http.MethodGet, "/api/v1/info", nil), http.StatusOK)
		expect(t, in.bearer(r, in.viewerToken, http.MethodGet, "/api/v1/accounts?namespace="+in.inv[0], nil), http.StatusOK)
	}
	err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: secrets.KubernetesSecretName(secrets.ItemKeyring)}, &corev1.Secret{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("a keyring without publicURL (%v)", err)
	}

	in.writeConfig("publicURL: {{publicURL}}\nthrottle: {failuresPerAddress: 1000}\n")
	a.waitSessions()
	b.waitSessions()
	x := in.browser("token session")
	x.tokenSignIn(a, in.adminToken)
	if err := x.works(b); err != nil {
		t.Error(err)
	}
	y := in.browser("token session on b")
	y.tokenSignIn(b, in.viewerToken)
	if err := y.works(a); err != nil {
		t.Error(err)
	}
	time.Sleep(time.Second)
	if n := in.countEvents(isEvent(audit.KeyringCreated, "")); n != 1 {
		t.Errorf("%d keyring.created events, want 1", n)
	}
	expect(t, in.bearer(a, in.viewerToken, http.MethodGet, "/api/v1/accounts?namespace="+in.inv[0], nil), http.StatusOK)
}
