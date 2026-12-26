// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/auth/session/ulid"
)

// accessConfig is auth.yaml of TestAccess: local users without MFA (the
// bootstrap user is the first user-admin) and an OIDC provider whose
// groups give roles in the team's namespace.
const accessConfig = `publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
local:
  enabled: true
  bootstrap: {username: admin}
  mfa: {required: false}
identityProviders:
  - id: corp
    displayName: Example Corp
    oidc: {issuer: %[1]q, restrictedByProvider: true}
    clientID: %[2]s
    clientSecretRef: {name: corp-oidc, key: clientSecret}
roleBindings:
  - name: corp-viewers-team
    role: viewer
    namespaces: [%[3]s]
    subjects: [{kind: Group, provider: corp, name: meshi-viewers}]
  - name: corp-operators-team
    role: operator
    namespaces: [%[3]s]
    subjects: [{kind: Group, provider: corp, name: meshi-operators}]
`

// streamed is an event of the event stream: its kind and namespace.
type streamed struct {
	kind, namespace string
}

// stream opens the event stream on r with the browser's cookies. The
// events come on the channel, the first being "ready"; stop ends it.
func (b *browser) stream(r *replica) (<-chan streamed, func()) {
	b.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.api+"/api/v1/events", nil)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, ck := range b.jar.Cookies(req.URL) {
		req.AddCookie(ck)
	}
	req.Header.Set(httpauth.PageHeader, b.pageValue())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		b.t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		b.t.Fatalf("the event stream of %s: %d", b.name, resp.StatusCode)
	}
	out := make(chan streamed, 1024)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		kind := ""
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				kind = strings.TrimPrefix(line, "event: ")
				if kind == "ready" {
					out <- streamed{kind: "ready"}
				}
			case strings.HasPrefix(line, "data: ") && kind != "ready":
				var ev struct {
					Object struct{ Namespace string }
				}
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev)
				b.in.record("event stream of " + b.name + " " + line)
				out <- streamed{kind: kind, namespace: ev.Object.Namespace}
			}
		}
	}()
	return out, func() {
		cancel()
		wg.Wait()
	}
}

// touchAccount changes an account's labels, which every replica's event
// stream sends.
func touchAccount(t testing.TB, ns, name string, n int) {
	t.Helper()
	var acct v1alpha1.MeshiAccount
	if err := testClient.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, &acct); err != nil {
		t.Fatal(err)
	}
	orig := acct.DeepCopy()
	if acct.Labels == nil {
		acct.Labels = map[string]string{}
	}
	acct.Labels["authtest-touch"] = fmt.Sprint(n)
	if err := testClient.Patch(context.Background(), &acct, client.MergeFrom(orig)); err != nil {
		t.Fatal(err)
	}
}

// itemsOf are the namespace/name of a list answer's items.
func itemsOf(t testing.TB, a *answer) []string {
	t.Helper()
	var list struct {
		Items []struct{ Namespace, Name string }
	}
	a.decode(t, &list)
	out := []string{}
	for _, it := range list.Items {
		out = append(out, it.Namespace+"/"+it.Name)
	}
	return out
}

// TestAccess runs the rules of access through the real binary: what a
// user-admin may grant and reset, re-created users, the shared admin
// token on the administration routes, a person who sees one namespace,
// session records written through the Kubernetes API, bindings written
// with kubectl that name an unknown provider or expire, and provider
// groups that change between sign-ins.
func TestAccess(t *testing.T) {
	needEnv(t)
	t.Parallel()
	ctx := context.Background()
	in := newInstallation(t, "access", "access-team", "access-hidden")
	team, hidden := in.inv[0], in.inv[1]
	cloudToken := in.sentinel("token of the fake cloud", "cloud")
	in.fakeCloud(cloudToken)
	in.createAccount(team, "cloud", cloudToken)
	in.createAccount(hidden, "hidden-cloud", cloudToken)

	corpSecret := in.sentinel("client secret of corp", "corp-secret")
	corp := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), TokenPrefix: "MESHI-LEAK-corp-", ClientSecret: corpSecret})
	t.Cleanup(func() { in.secret("a code or token of corp", corp.IssuedSecrets()...) })
	in.createSecret("corp-oidc", map[string]string{"clientSecret": corpSecret})
	in.writeConfig(fmt.Sprintf(accessConfig, corp.Issuer(), corp.ClientID(), team))
	r := in.startReplica("a", nil)
	r.waitSessions()

	// The hosts of both accounts, synced from the fake cloud.
	hostsIn := map[string][]string{}
	eventually(t, "the hosts of both accounts", time.Minute, func() error {
		for _, ns := range in.inv {
			a := in.bearer(r, in.adminToken, http.MethodGet, "/api/v1/hosts?namespace="+ns, nil)
			if a.code != http.StatusOK {
				return fmt.Errorf("%v", a)
			}
			hostsIn[ns] = itemsOf(t, a)
			if len(hostsIn[ns]) == 0 {
				return fmt.Errorf("no host in %s yet", ns)
			}
		}
		return nil
	})

	t.Log("the bootstrap user makes uma (user-admin only), olga (admin) and vic (viewer of the team)")
	root := in.browser("admin")
	rootUser := in.bootstrapUser()
	root.localSignIn(r, rootUser)
	people := map[string]*browser{}
	users := map[string]*localUser{}
	for _, p := range []struct {
		name, role string
		namespaces []string
	}{
		{"uma", "user-admin", []string{"*"}},
		{"olga", "admin", []string{"*"}},
		{"vic", "viewer", []string{team}},
	} {
		users[p.name] = root.createUser(r, p.name)
		root.bind(r, p.name+"-"+p.role, p.role, p.namespaces, userSubject(p.name))
		root.seen(r, p.name, "with a password", func(u apiUser) bool { return u.PasswordMustChange })
		people[p.name] = in.browser(p.name)
		people[p.name].localSignIn(r, users[p.name])
	}
	uma, olga, vic := people["uma"], people["olga"], people["vic"]

	t.Log("a user-admin without admin neither rewrites nor creates an admin binding, nor names herself")
	cur := expect(t, uma.get(r, "/api/v1/rolebindings/olga-admin"), http.StatusOK)
	var rb struct{ ResourceVersion string }
	cur.decode(t, &rb)
	expectError(t, uma.do(r, call{method: http.MethodPut, path: "/api/v1/rolebindings/olga-admin", body: map[string]any{
		"role": "viewer", "namespaces": []string{"*"}, "subjects": []map[string]string{userSubject("olga")}, "resourceVersion": rb.ResourceVersion,
	}}), http.StatusForbidden, "escalation", "")
	expectError(t, uma.post(r, "/api/v1/rolebindings", map[string]any{
		"name": "vic-admin", "role": "admin", "namespaces": []string{team}, "subjects": []map[string]string{userSubject("vic")},
	}), http.StatusForbidden, "escalation", "")
	expectError(t, uma.post(r, "/api/v1/rolebindings", map[string]any{
		"name": "vic-more", "role": "viewer", "namespaces": []string{hidden}, "subjects": []map[string]string{userSubject("vic")},
	}), http.StatusForbidden, "escalation", "")
	expectError(t, uma.post(r, "/api/v1/rolebindings", map[string]any{
		"name": "uma-admin", "role": "admin", "namespaces": []string{"*"}, "subjects": []map[string]string{userSubject("uma")},
	}), http.StatusForbidden, "self_grant", "")
	if n := in.countEvents(func(e audit.Event) bool { return e.Event == audit.BindingCreated && e.Actor.Name == "user:uma" }); n != 0 {
		t.Errorf("%d bindings created by uma", n)
	}

	t.Log("resets of an administrator: refused to a user-admin without admin, done by one with it")
	expectError(t, uma.post(r, "/api/v1/users/olga/password-reset", map[string]string{"reason": "the test tries"}), http.StatusForbidden, "escalation", "")
	expectError(t, uma.post(r, "/api/v1/users/olga/mfa-reset", map[string]string{"reason": "the test tries"}), http.StatusForbidden, "escalation", "")
	reset := expect(t, root.do(r, call{method: http.MethodPost, path: "/api/v1/users/olga/password-reset", body: map[string]string{"reason": "the test resets olga"}, oneTime: true}), http.StatusOK)
	var temp struct{ TemporaryPassword string }
	reset.decode(t, &temp)
	in.secret("temporary password of olga", temp.TemporaryPassword)
	eventually(t, "olga's session ended", 10*time.Second, func() error { return olga.ended(r, "credentials_changed") })
	users["olga"].password = temp.TemporaryPassword
	root.seen(r, "olga", "after the reset", func(u apiUser) bool { return u.PasswordMustChange })
	olga = in.browser("olga again")
	olga.localSignIn(r, users["olga"])

	t.Log("a deleted administrator's name: a user-admin without admin cannot make it again; one with admin can, and the old sessions stay ended")
	expect(t, uma.do(r, call{method: http.MethodDelete, path: "/api/v1/users/olga?reason=the+test+deletes+olga"}), http.StatusNoContent)
	eventually(t, "olga's session ended", 10*time.Second, func() error { return olga.ended(r, "user_deleted") })
	eventually(t, "olga gone", 30*time.Second, func() error {
		err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: "olga"}, &authv1alpha1.MeshiUser{})
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("olga is still there (%v)", err)
		}
		if a := root.get(r, "/api/v1/users/olga"); a.code != http.StatusNotFound {
			return fmt.Errorf("%v", a)
		}
		return nil
	})
	expectError(t, uma.do(r, call{method: http.MethodPost, path: "/api/v1/users", body: map[string]string{"name": "olga"}, oneTime: true}),
		http.StatusForbidden, "escalation", "")
	newOlga := root.createUser(r, "olga")
	if err := olga.ended(r, "user_deleted"); err != nil {
		t.Errorf("olga's session after her name was made again: %v", err)
	}
	root.seen(r, "olga", "made again", func(u apiUser) bool { return u.PasswordMustChange })
	in.browser("the new olga").localSignIn(r, newOlga)

	t.Log("the shared admin token: no users, bindings or sign-outs, neither as a bearer token nor as a session")
	vicSession := vic.sessionName()
	tokenSession := in.browser("admin token session")
	tokenSession.tokenSignIn(r, in.adminToken)
	bearerCall := func(method, path string, body any) *answer {
		return in.bearer(r, in.adminToken, method, path, body)
	}
	sessionCall := func(method, path string, body any) *answer {
		return tokenSession.do(r, call{method: method, path: path, body: body})
	}
	for name, send := range map[string]func(string, string, any) *answer{"bearer": bearerCall, "session": sessionCall} {
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, "/api/v1/users", nil},
			{http.MethodPost, "/api/v1/users", map[string]string{"name": "tokenmade"}},
			{http.MethodDelete, "/api/v1/users/vic?reason=the+token+tries", nil},
			{http.MethodGet, "/api/v1/rolebindings", nil},
			{http.MethodPost, "/api/v1/rolebindings", map[string]any{"name": "token-made", "role": "viewer", "namespaces": []string{team}, "subjects": []map[string]string{userSubject("vic")}}},
			{http.MethodDelete, "/api/v1/rolebindings/vic-viewer", nil},
			{http.MethodPost, "/api/v1/users/vic/sign-out", map[string]string{"reason": "the token tries"}},
			{http.MethodPost, "/api/v1/users/vic/password-reset", map[string]string{"reason": "the token tries"}},
		} {
			if a := send(c.method, c.path, c.body); a.code != http.StatusForbidden {
				t.Errorf("the admin token (%s): want 403: %v", name, a)
			}
		}
		// Another's session is not there for whoever may not end it.
		if a := send(http.MethodDelete, "/api/v1/sessions/"+vicSession, nil); a.code != http.StatusNotFound {
			t.Errorf("the admin token (%s) ends vic's session: %v", name, a)
		}
		if a := send(http.MethodGet, "/api/v1/sessions", nil); a.code != http.StatusOK || strings.Contains(a.body, vicSession) {
			t.Errorf("the admin token's sessions (%s): %v", name, a)
		}
	}
	if err := vic.works(r); err != nil {
		t.Errorf("vic after the token's tries: %v", err)
	}

	t.Log("a viewer of one namespace sees nothing of another")
	for _, kind := range []string{"accounts", "hosts"} {
		for _, q := range []string{"", "?namespace=" + hidden} {
			a := expect(t, vic.get(r, "/api/v1/"+kind+q), http.StatusOK)
			for _, item := range itemsOf(t, a) {
				if !strings.HasPrefix(item, team+"/") {
					t.Errorf("vic's %s%s: %s", kind, q, item)
				}
			}
		}
		a := expect(t, vic.get(r, "/api/v1/"+kind+"?namespace="+team), http.StatusOK)
		if len(itemsOf(t, a)) == 0 {
			t.Errorf("vic's %s in %s: none", kind, team)
		}
	}
	hiddenHost := hostsIn[hidden][0]
	expect(t, vic.get(r, "/api/v1/hosts/"+hiddenHost), http.StatusNotFound)
	expect(t, vic.get(r, "/api/v1/accounts/"+hidden+"/hidden-cloud"), http.StatusNotFound)
	expect(t, vic.get(r, "/api/v1/hosts/"+hostsIn[team][0]), http.StatusOK)
	type summary struct {
		Hosts    struct{ Total int }
		Accounts struct{ Total int }
	}
	var vicSum, teamSum, allSum summary
	expect(t, vic.get(r, "/api/v1/summary"), http.StatusOK).decode(t, &vicSum)
	expect(t, in.bearer(r, in.adminToken, http.MethodGet, "/api/v1/summary?namespace="+team, nil), http.StatusOK).decode(t, &teamSum)
	expect(t, in.bearer(r, in.adminToken, http.MethodGet, "/api/v1/summary", nil), http.StatusOK).decode(t, &allSum)
	if vicSum != teamSum || vicSum.Accounts.Total != 1 || allSum.Hosts.Total <= vicSum.Hosts.Total {
		t.Errorf("vic's summary %+v; the team's %+v; all %+v", vicSum, teamSum, allSum)
	}
	var info struct{ Namespaces []string }
	expect(t, vic.get(r, "/api/v1/info"), http.StatusOK).decode(t, &info)
	if !slices.Equal(info.Namespaces, []string{team}) {
		t.Errorf("vic's namespaces: %v", info.Namespaces)
	}
	expect(t, vic.post(r, "/api/v1/accounts/"+hidden+"/hidden-cloud/sync", nil), http.StatusNotFound)
	expect(t, vic.post(r, "/api/v1/accounts/"+team+"/cloud/sync", nil), http.StatusForbidden)
	for _, ns := range []string{hidden, team} {
		a := vic.post(r, "/api/v1/accounts", map[string]any{
			"namespace": ns, "name": "vic-made", "type": "hetzner-cloud", "credentials": map[string]string{"token": cloudToken},
		})
		if a.code != http.StatusForbidden && a.code != http.StatusNotFound {
			t.Errorf("vic creates an account in %s: %v", ns, a)
		}
	}
	events, stop := vic.stream(r)
	select {
	case e := <-events:
		if e.kind != "ready" {
			t.Fatalf("the stream began with %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the event stream sent no ready")
	}
	var seen []streamed
	deadline := time.After(20 * time.Second)
	for n := 0; !slices.ContainsFunc(seen, func(e streamed) bool { return e.namespace == team }); n++ {
		touchAccount(t, hidden, "hidden-cloud", n)
		touchAccount(t, team, "cloud", n)
		select {
		case e := <-events:
			seen = append(seen, e)
		case <-deadline:
			t.Fatalf("no event of %s in vic's stream: %+v", team, seen)
		case <-time.After(time.Second):
		}
	}
	touchAccount(t, hidden, "hidden-cloud", 1000)
	drain := time.After(2 * time.Second)
	for done := false; !done; {
		select {
		case e := <-events:
			seen = append(seen, e)
		case <-drain:
			done = true
		}
	}
	stop()
	for _, e := range seen {
		if e.namespace != team {
			t.Errorf("vic's stream sent an event of %q (%s)", e.namespace, e.kind)
		}
	}

	t.Log("a session record changed, re-created or copied through the Kubernetes API is refused")
	recKey := client.ObjectKey{Namespace: in.ns, Name: vic.sessionName()}
	var rec authv1alpha1.MeshiSession
	if err := testClient.Get(ctx, recKey, &rec); err != nil {
		t.Fatal(err)
	}
	var rootRec authv1alpha1.MeshiSession
	if err := testClient.Get(ctx, client.ObjectKey{Namespace: in.ns, Name: root.sessionName()}, &rootRec); err != nil {
		t.Fatal(err)
	}
	changed := rec.DeepCopy()
	changed.Spec.User = rootRec.Spec.User.DeepCopy()
	if err := testClient.Update(ctx, changed); err == nil {
		t.Fatal("the API server took a change of a session's spec")
	}
	if err := testClient.Delete(ctx, &rec); err != nil {
		t.Fatal(err)
	}
	forged := &authv1alpha1.MeshiSession{ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: rec.Name}, Spec: rec.Spec}
	forged.Spec.User = rootRec.Spec.User.DeepCopy()
	if err := testClient.Create(ctx, forged); err != nil {
		t.Fatal(err)
	}
	eventually(t, "vic's re-created record refused", 10*time.Second, func() error { return vic.refused(r, "invalid_session") })
	in.waitEvent("session.mac_invalid", func(e audit.Event) bool {
		return e.Event == audit.SessionMACInvalid && e.Target != nil && e.Target.Name == rec.Name
	})
	if !strings.Contains(r.logs.String(), "a session record fails its MAC") {
		t.Error("no WARNING line for the forged record")
	}
	id, err := ulid.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	copyName := session.NamePrefix + id.String()
	copied := &authv1alpha1.MeshiSession{ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: copyName}, Spec: rootRec.Spec}
	if err := testClient.Create(ctx, copied); err != nil {
		t.Fatal(err)
	}
	rootCookie := root.cookie(session.SessionCookie)
	thief := in.browser("copied record")
	thief.setCookie(session.SessionCookie, "v1."+copyName+rootCookie[strings.LastIndexByte(rootCookie, '.'):])
	eventually(t, "the copied record refused", 10*time.Second, func() error { return thief.refused(r, "invalid_session") })
	// The real cookie, as another program of the machine may get it: it
	// opens nothing without the value of the admin's page.
	thief.setCookie(session.SessionCookie, rootCookie)
	if err := thief.refused(r, "page_value_required"); err != nil {
		t.Error(err)
	}
	if err := root.works(r); err != nil {
		t.Errorf("the admin's own session: %v", err)
	}
	vic = in.browser("vic again")
	vic.localSignIn(r, users["vic"])

	t.Log("a binding written with kubectl that names an unknown provider grants nothing and warns")
	nope := &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: "nope-viewers"},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role: "viewer", Namespaces: []string{team},
			Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectGroup, Provider: "nope", Name: "nope-group"}},
		},
	}
	if err := testClient.Create(ctx, nope, client.FieldOwner("kubectl-create")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the warning of nope-viewers", 10*time.Second, func() error {
		a := root.get(r, "/api/v1/rolebindings/nope-viewers")
		if a.code != http.StatusOK || !strings.Contains(a.body, "provider nope is not configured") {
			return fmt.Errorf("%v", a)
		}
		return nil
	})
	corp.SetIdentity(oidctest.Identity{Name: "nina", Groups: []string{"nope-group"}})
	if res := in.browser("nina").providerSignIn(r, r, "corp", corp.Authorize, "nina"); signInError(res) != "no_access" {
		t.Errorf("nina in nope-group: %v (Location %s)", res, res.loc)
	}

	t.Log("an expired binding gives nothing; one that expires during a session stops giving at once")
	expired := metav1.NewTime(time.Now().Add(-time.Hour))
	if err := testClient.Create(ctx, &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: "vic-operator-expired"},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role: "operator", Namespaces: []string{team}, ExpiresAt: &expired,
			Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: "vic"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the expired binding listed as expired", 10*time.Second, func() error {
		a := root.get(r, "/api/v1/rolebindings/vic-operator-expired")
		var out struct{ Expired bool }
		if a.code != http.StatusOK || json.Unmarshal([]byte(a.body), &out) != nil || !out.Expired {
			return fmt.Errorf("%v", a)
		}
		return nil
	})
	if vic.session(r).can("hosts.operate", team) {
		t.Error("an expired binding gives vic hosts.operate")
	}
	brief := metav1.NewTime(time.Now().Add(10 * time.Second))
	if err := testClient.Create(ctx, &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: "vic-operator-brief"},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role: "operator", Namespaces: []string{team}, ExpiresAt: &brief,
			Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: "vic"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "vic operates until the binding expires", 8*time.Second, func() error {
		if !vic.session(r).can("hosts.operate", team) {
			return fmt.Errorf("vic cannot operate")
		}
		return nil
	})
	time.Sleep(time.Until(brief.Time))
	eventually(t, "vic stops operating when the binding expires", 2*time.Second, func() error {
		if vic.session(r).can("hosts.operate", team) {
			return fmt.Errorf("vic still operates")
		}
		return nil
	})

	t.Log("provider groups that change between sign-ins: the new session has the new groups, the old one keeps its own until it ends")
	corp.SetIdentity(oidctest.Identity{Name: "gwen", Groups: []string{oidctest.GroupViewers}})
	g1 := in.browser("gwen viewer")
	g1.mustProviderSignIn(r, r, "corp", corp.Authorize, "gwen")
	gwenUser := g1.session(r).Principal.User
	corp.SetIdentity(oidctest.Identity{Name: "gwen", Groups: []string{oidctest.GroupViewers, "meshi-operators"}})
	g2 := in.browser("gwen operator")
	g2.mustProviderSignIn(r, r, "corp", corp.Authorize, "gwen")
	if !g2.session(r).can("hosts.operate", team) {
		t.Error("gwen's session after the upgrade cannot operate")
	}
	if g1.session(r).can("hosts.operate", team) {
		t.Error("gwen's earlier session took the new group")
	}
	corp.SetIdentity(oidctest.Identity{Name: "gwen", Groups: []string{oidctest.GroupUsers}})
	if res := in.browser("gwen without groups").providerSignIn(r, r, "corp", corp.Authorize, "gwen"); signInError(res) != "no_access" {
		t.Errorf("gwen without a bound group: %v (Location %s)", res, res.loc)
	}
	if !g2.session(r).can("hosts.operate", team) || !g1.session(r).can("inventory.read", team) {
		t.Error("gwen's earlier sessions lost their groups at a later sign-in")
	}
	expect(t, root.post(r, "/api/v1/users/"+gwenUser+"/sign-out", map[string]string{"reason": "the test signs gwen out"}), http.StatusNoContent)
	for _, g := range []*browser{g1, g2} {
		eventually(t, "gwen signed out", 10*time.Second, func() error { return g.ended(r, "") })
	}
}
