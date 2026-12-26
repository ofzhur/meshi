// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/controllers"
)

// newAdminHarness is a harness whose API server mounts AdminRoutes with
// Routes, with publicURL set.
func newAdminHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, options{publicURL: publicHTTPS})
	var routes []apiserver.Route
	for _, r := range append(h.svc.Routes(), h.svc.AdminRoutes()...) {
		routes = append(routes, apiserver.Route(r))
	}
	srv, err := apiserver.New(apiserver.Options{
		Client: h.api, Tokens: h.tokens, Throttle: h.throttle, Authenticator: h.svc.Authenticator(),
		Authorizer: h.authz, AuthRoutes: routes, AuthConfig: configSource{h.cfg}, Recorder: h.rec, Log: h.logs.logger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = srv.Handler()
	return h
}

// passwordOf is the test password of a local user.
func passwordOf(name string) string { return strings.ToUpper(name[:1]) + name[1:] + "-pass-0123456789" }

// person makes the local user name and signs them in, in a new browser.
func (h *harness) person(name string) *browser {
	h.t.Helper()
	if h.user(name) == nil {
		h.localUser(name, passwordOf(name))
	}
	return h.signIn(name)
}

// signIn signs the local user name in, in a new browser.
func (h *harness) signIn(name string) *browser {
	h.t.Helper()
	b := h.browser()
	step := decode[SignInStep](h.t, b.post("/api/v1/auth/login/password", map[string]string{"username": name, "password": passwordOf(name)}))
	if step.Next != "done" {
		h.t.Fatalf("the sign-in of %s goes on with %q", name, step.Next)
	}
	return b
}

// bearer is a client that sends tok as a bearer token.
func (h *harness) bearer(tok string) *browser {
	b := h.browser()
	b.header.Set("Authorization", "Bearer "+tok)
	return b
}

func userSubject(name string) authv1alpha1.Subject {
	return authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: name}
}

// bind makes a MeshiRoleBinding as kubectl would, and gives it to the
// authorizer, as its informer would.
func (h *harness) bind(name string, role authz.Role, namespaces []string, subjects ...authv1alpha1.Subject) *authv1alpha1.MeshiRoleBinding {
	h.t.Helper()
	obj := &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: name},
		Spec:       authv1alpha1.MeshiRoleBindingSpec{Role: string(role), Namespaces: namespaces, Subjects: subjects},
	}
	if err := h.api.Create(h.ctx, obj, client.FieldOwner("kubectl-create")); err != nil {
		h.t.Fatal(err)
	}
	h.authz.UpsertRoleBinding(obj)
	return obj
}

// sessionName is the name of b's session.
func (b *browser) sessionName() string {
	b.h.t.Helper()
	s := decode[Session](b.h.t, b.get("/api/v1/session"))
	if s.Session == nil {
		b.h.t.Fatal("no session")
	}
	return s.Session.Name
}

func (b *browser) patch(target string, body any) *httptest.ResponseRecorder {
	return b.do(http.MethodPatch, target, body)
}

func (b *browser) put(target string, body any) *httptest.ResponseRecorder {
	return b.do(http.MethodPut, target, body)
}

func (b *browser) del(target string) *httptest.ResponseRecorder {
	return b.do(http.MethodDelete, target, nil)
}

// errorOf decodes an error answer with every field.
func errorOf(t *testing.T, rr *httptest.ResponseRecorder, status int, code string) errorDetail {
	t.Helper()
	expectError(t, rr, status, code)
	var body errorBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Error
}

// expectStatus checks an answer's status.
func expectStatus(t *testing.T, rr *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rr.Code != status {
		t.Fatalf("status %d, want %d: %s", rr.Code, status, rr.Body.String())
	}
}

// decodeStatus decodes an answer of the status.
func decodeStatus[T any](t *testing.T, rr *httptest.ResponseRecorder, status int) T {
	t.Helper()
	expectStatus(t, rr, status)
	var v T
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %s: %v", rr.Body.String(), err)
	}
	return v
}

// lastEvent is the last event of a name; it fails without one.
func (h *harness) lastEvent(name string) audit.Event {
	h.t.Helper()
	evs := h.events(name)
	if len(evs) == 0 {
		h.t.Fatalf("no %s event", name)
	}
	return evs[len(evs)-1]
}

// TestAdminPermissions sends every administration request as nobody, a
// shared token, a viewer and a user-admin: access.read and access.manage
// hold for user-admins only, never for tokens, and every 403 is an
// access.denied event.
func TestAdminPermissions(t *testing.T) {
	h := newAdminHarness(t)
	root := h.person("root") // user-admin (auth.yaml)
	vera := h.person("vera") // viewer (auth.yaml)
	h.localUser("target", passwordOf("target"))
	token := h.bearer(adminToken)
	nobody := h.browser()

	empty := map[string]string{}
	routes := []struct {
		method, path string
		body         any
		perm         authz.Permission
		// root is the status of root's request (a user-admin), which
		// passes the permission check.
		root int
	}{
		{http.MethodGet, "/api/v1/users", nil, authz.AccessRead, 200},
		{http.MethodPost, "/api/v1/users", empty, authz.AccessManage, 422},
		{http.MethodGet, "/api/v1/users/target", nil, authz.AccessRead, 200},
		{http.MethodPatch, "/api/v1/users/target", empty, authz.AccessManage, 200},
		{http.MethodDelete, "/api/v1/users/target", nil, authz.AccessManage, 422},
		{http.MethodPost, "/api/v1/users/target/password-reset", empty, authz.AccessManage, 422},
		{http.MethodPost, "/api/v1/users/target/mfa-reset", empty, authz.AccessManage, 422},
		{http.MethodPost, "/api/v1/users/target/unlock", empty, authz.AccessManage, 422},
		{http.MethodPost, "/api/v1/users/target/reactivate", empty, authz.AccessManage, 422},
		{http.MethodPost, "/api/v1/users/target/sign-out", empty, authz.AccessManage, 422},
		{http.MethodGet, "/api/v1/rolebindings", nil, authz.AccessRead, 200},
		{http.MethodPost, "/api/v1/rolebindings", empty, authz.AccessManage, 422},
		{http.MethodGet, "/api/v1/rolebindings/viewers", nil, authz.AccessRead, 200},
		{http.MethodPut, "/api/v1/rolebindings/viewers", empty, authz.AccessManage, 422},
		{http.MethodDelete, "/api/v1/rolebindings/viewers", nil, authz.AccessManage, 409},
		{http.MethodGet, "/api/v1/identity-providers", nil, authz.AccessRead, 200},
		{http.MethodGet, "/api/v1/identity-providers/corp/test", nil, authz.AccessManage, 404},
		{http.MethodGet, "/api/v1/auth/settings", nil, authz.AccessRead, 200},
		{http.MethodGet, "/api/v1/roles", nil, authz.Authenticated, 200},
		{http.MethodGet, "/api/v1/sessions", nil, authz.Authenticated, 200},
		{http.MethodDelete, "/api/v1/sessions/nope", nil, authz.Authenticated, 404},
	}
	denied := 0
	for _, rt := range routes {
		name := rt.method + " " + rt.path
		if rr := nobody.do(rt.method, rt.path, rt.body); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: %d %s", name, rr.Code, rr.Body.String())
		}
		for who, b := range map[string]*browser{"the admin token": token, "a viewer": vera} {
			rr := b.do(rt.method, rt.path, rt.body)
			switch rt.perm {
			case authz.AccessRead, authz.AccessManage:
				denied++
				var e apiError
				_ = json.Unmarshal(rr.Body.Bytes(), &e)
				if rr.Code != http.StatusForbidden || e.Error.Code != authz.CodeForbidden || e.Error.Permission != string(rt.perm) {
					t.Errorf("%s as %s: %d %s", name, who, rr.Code, rr.Body.String())
				}
			default:
				if rr.Code != rt.root {
					t.Errorf("%s as %s: %d %s", name, who, rr.Code, rr.Body.String())
				}
			}
		}
		if rr := root.do(rt.method, rt.path, rt.body); rr.Code != rt.root {
			t.Errorf("%s as a user-admin: %d, want %d: %s", name, rr.Code, rt.root, rr.Body.String())
		}
	}
	evs := h.events(audit.AccessDenied)
	if len(evs) != denied {
		t.Errorf("%d access.denied events, want %d", len(evs), denied)
	}
	for _, ev := range evs {
		if ev.Details["permission"] == "" || ev.Details["path"] == "" || ev.Outcome != audit.Failure {
			t.Errorf("access.denied %+v", ev)
		}
	}
	// Nothing changed: no event of a change.
	for _, name := range []string{audit.UserCreated, audit.UserUpdated, audit.UserDeleted, audit.BindingCreated, audit.BindingDeleted, audit.PasswordReset} {
		if n := len(h.events(name)); n != 0 {
			t.Errorf("%d %s events", n, name)
		}
	}
}

func TestAdminUsers(t *testing.T) {
	h := newAdminHarness(t)
	root := h.person("root")

	// A new local user: its temporary password, shown once.
	created := decodeStatus[UserCreated](t, root.post("/api/v1/users",
		map[string]string{"name": "nina", "displayName": "Nina", "email": "nina@example.com"}), http.StatusCreated)
	h.secret(created.TemporaryPassword)
	u := created.User
	if u.Name != "nina" || u.Type != "Local" || u.State != "PendingPasswordChange" || !u.PasswordMustChange ||
		u.CreatedBy != "user:root" || u.Email != "nina@example.com" || u.Roles == nil || u.LastSignIn != nil || u.ResourceVersion == "" {
		t.Errorf("new user %+v", u)
	}
	if len(created.TemporaryPassword) < 16 || !created.ExpiresAt.After(h.clock.Now()) {
		t.Errorf("temporary password of %d characters, expiring %s", len(created.TemporaryPassword), created.ExpiresAt)
	}
	if ev := h.lastEvent(audit.UserCreated); ev.Actor.Name != "user:root" || ev.Target.Name != "nina" {
		t.Errorf("user.created %+v", ev)
	}
	if n := len(h.events(audit.UserCreated)); n != 1 {
		t.Errorf("%d user.created events: local records its own, once", n)
	}
	errorOf(t, root.post("/api/v1/users", map[string]string{"name": "nina"}), http.StatusConflict, codeConflict)
	errorOf(t, root.post("/api/v1/users", map[string]string{"name": "Nina_2"}), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.post("/api/v1/users", map[string]string{"name": "nora", "displayName": strings.Repeat("n", 129)}), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.post("/api/v1/users", map[string]string{"name": "nora", "email": "nora"}), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.post("/api/v1/users", map[string]string{"name": "nora", "password": "x"}), http.StatusBadRequest, codeBadRequest)

	// The list, by name, with what bindings give.
	list := decode[UserList](t, root.get("/api/v1/users"))
	var names []string
	for _, x := range list.Items {
		names = append(names, x.Name)
	}
	if !slices.Equal(names, []string{"nina", "root"}) {
		t.Errorf("users %v", names)
	}
	if r := list.Items[1]; r.State != "Active" || len(r.Roles) != 1 || r.Roles[0].Role != authz.RoleUserAdmin ||
		!slices.Equal(r.Roles[0].Bindings, []string{"user-admins"}) {
		t.Errorf("root %+v", r)
	}
	if got := decode[User](t, root.get("/api/v1/users/nina")); got.Name != "nina" || got.DisplayName != "Nina" {
		t.Errorf("GET nina %+v", got)
	}
	errorOf(t, root.get("/api/v1/users/nobody"), http.StatusNotFound, codeNotFound)

	// Changes, with the fields before and after.
	got := decode[User](t, root.patch("/api/v1/users/nina", map[string]any{"displayName": "Nina Example", "reason": "typo fixed"}))
	if got.DisplayName != "Nina Example" {
		t.Errorf("patched %+v", got)
	}
	ev := h.lastEvent(audit.UserUpdated)
	if ev.Reason != "typo fixed" || ev.Details["fields"] != "displayName" || ev.Details["before"] != `{"displayName":"Nina"}` ||
		ev.Details["after"] != `{"displayName":"Nina Example"}` || ev.Actor.Name != "user:root" {
		t.Errorf("user.updated %+v", ev)
	}
	errorOf(t, root.patch("/api/v1/users/nina", map[string]any{"displayName": "N", "reason": "x"}), http.StatusUnprocessableEntity, codeInvalid)
	// Disabling and enabling need a reason, as a reset does; the user
	// stays as it is.
	errorOf(t, root.patch("/api/v1/users/nina", map[string]any{"disabled": true}), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.patch("/api/v1/users/nina", map[string]any{"disabled": true, "reason": "  "}), http.StatusUnprocessableEntity, codeInvalid)
	if u := h.user("nina"); u.Spec.Disabled {
		t.Error("nina was disabled without a reason")
	}
	got = decode[User](t, root.patch("/api/v1/users/nina", map[string]any{"disabled": true, "reason": "left the team"}))
	if !got.Disabled || got.State != "Disabled" {
		t.Errorf("disabled %+v", got)
	}
	if ev := h.lastEvent(audit.UserDisabled); ev.Reason != "left the team" || ev.Target.Name != "nina" {
		t.Errorf("user.disabled %+v", ev)
	}
	errorOf(t, root.patch("/api/v1/users/nina", map[string]any{"disabled": false}), http.StatusUnprocessableEntity, codeInvalid)
	got = decode[User](t, root.patch("/api/v1/users/nina", map[string]any{"disabled": false, "reason": "back from leave"}))
	if got.Disabled {
		t.Errorf("enabled %+v", got)
	}
	if n := len(h.events(audit.UserEnabled)); n != 1 {
		t.Errorf("%d user.enabled events", n)
	}
	// Nothing to change: no event.
	before := len(h.rec.Events())
	decode[User](t, root.patch("/api/v1/users/nina", map[string]any{"displayName": "Nina Example"}))
	if len(h.rec.Events()) != before {
		t.Errorf("an event for a change of nothing")
	}

	// A provider user's email is the provider's.
	ext := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: "corp-erin"},
		Spec: authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserExternal, DisplayName: "Erin",
			External: &authv1alpha1.ExternalIdentity{Provider: "corp", Subject: "erin-subject", Email: "erin@example.com"}},
	}
	if err := h.api.Create(h.ctx, ext); err != nil {
		t.Fatal(err)
	}
	if got := decode[User](t, root.get("/api/v1/users/corp-erin")); got.Provider != "corp" || got.Subject != "erin-subject" || got.Email != "erin@example.com" {
		t.Errorf("provider user %+v", got)
	}
	errorOf(t, root.patch("/api/v1/users/corp-erin", map[string]any{"email": "x@example.com"}), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.post("/api/v1/users/corp-erin/password-reset", map[string]any{"reason": "forgot it"}), http.StatusUnprocessableEntity, codeInvalid)

	// Deleting needs a reason; it marks the user as deleted by meshi.
	errorOf(t, root.del("/api/v1/users/nina"), http.StatusUnprocessableEntity, codeInvalid)
	expectStatus(t, root.del("/api/v1/users/nina?reason=left+the+team"), http.StatusNoContent)
	if ev := h.lastEvent(audit.UserDeleted); ev.Reason != "left the team" || ev.Target.Name != "nina" || ev.Details["type"] != "Local" {
		t.Errorf("user.deleted %+v", ev)
	}
	// local's finalizer holds the user until its credentials are gone.
	if gone := h.user("nina"); gone == nil || gone.DeletionTimestamp == nil || gone.Annotations[controllers.AnnotationDeletedBy] != "user:root" {
		t.Errorf("nina after the delete: %+v", gone)
	}
	errorOf(t, root.get("/api/v1/users/nina"), http.StatusNotFound, codeNotFound)
	errorOf(t, root.del("/api/v1/users/nina?reason=again"), http.StatusNotFound, codeNotFound)
	for _, x := range decode[UserList](t, root.get("/api/v1/users")).Items {
		if x.Name == "nina" {
			t.Errorf("the list shows a deleted user")
		}
	}
}

// TestDeleteUserMeanwhile: meshi itself writes to a user at any time (the
// access summary what the user may do, within ten seconds of a change of
// roles; a sign-in when it was), and that alone refuses no deletion. One
// that somebody changes all the time is refused in the end, and one that
// was made again under the name is not deleted.
func TestDeleteUserMeanwhile(t *testing.T) {
	const path = "/api/v1/users/nina?reason=left+the+team"
	// times is a write to the user's status, n times.
	times := func(h *harness, n int) func(client.Client, client.ObjectKey) error {
		return func(c client.Client, key client.ObjectKey) error {
			if n == 0 {
				return nil
			}
			n--
			u := &authv1alpha1.MeshiUser{}
			if err := c.Get(h.ctx, key, u); err != nil {
				return err
			}
			u.Status.Access = fmt.Sprintf("written meanwhile, %d to go", n)
			return c.Status().Update(h.ctx, u)
		}
	}
	setup := func(t *testing.T) (*harness, *browser) {
		h := newAdminHarness(t)
		root := h.person("root")
		h.person("nina")
		return h, root
	}
	expectDeleted := func(t *testing.T, h *harness) {
		t.Helper()
		if u := h.user("nina"); u == nil || u.DeletionTimestamp == nil || u.Annotations[controllers.AnnotationDeletedBy] != "user:root" {
			t.Errorf("nina after the delete: %+v", u)
		}
		if n := len(h.events(audit.UserDeleted)); n != 1 {
			t.Errorf("%d user.deleted events", n)
		}
	}

	t.Run("before it is marked", func(t *testing.T) {
		h, root := setup(t)
		h.beforePatch = times(h, 1)
		expectStatus(t, root.del(path), http.StatusNoContent)
		expectDeleted(t, h)
	})
	t.Run("before it is deleted", func(t *testing.T) {
		h, root := setup(t)
		h.beforeDelete = times(h, 1)
		expectStatus(t, root.del(path), http.StatusNoContent)
		expectDeleted(t, h)
	})
	t.Run("all the time", func(t *testing.T) {
		h, root := setup(t)
		h.beforePatch = times(h, 1000)
		errorOf(t, root.del(path), http.StatusConflict, codeConflict)
		if u := h.user("nina"); u == nil || u.DeletionTimestamp != nil || len(h.events(audit.UserDeleted)) != 0 {
			t.Errorf("nina after the refused delete: %+v", u)
		}
	})
	t.Run("made again", func(t *testing.T) {
		h, root := setup(t)
		h.beforePatch = func(c client.Client, key client.ObjectKey) error {
			h.beforePatch = nil
			u := &authv1alpha1.MeshiUser{}
			if err := c.Get(h.ctx, key, u); err != nil {
				return err
			}
			u.Finalizers = nil
			if err := c.Update(h.ctx, u); err != nil {
				return err
			}
			if err := c.Delete(h.ctx, u); err != nil {
				return err
			}
			// from h.api, which gives it a UID of its own
			return h.api.Create(h.ctx, &authv1alpha1.MeshiUser{
				ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name},
				Spec:       authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal, DisplayName: "Another Nina"},
			})
		}
		// the first attempt patches a user that is gone or another one
		errorOf(t, root.del(path), http.StatusConflict, codeConflict)
		if u := h.user("nina"); u == nil || u.DeletionTimestamp != nil || u.Spec.DisplayName != "Another Nina" {
			t.Errorf("the other nina after the delete: %+v", u)
		}
	})
}

func TestAdminUserActions(t *testing.T) {
	h := newAdminHarness(t)
	root := h.person("root") // user-admin, nothing else
	vera := h.person("vera") // viewer
	uma := h.person("uma")   // user-admin and admin
	h.bind("uma-admin", authz.RoleAdmin, []string{"*"}, userSubject("uma"))
	h.bind("uma-user-admin", authz.RoleUserAdmin, []string{"*"}, userSubject("uma"))

	// Every session of a user ends.
	expectStatus(t, root.post("/api/v1/users/vera/sign-out", map[string]string{"reason": "laptop lost"}), http.StatusNoContent)
	e := errorOf(t, vera.get("/api/v1/session"), http.StatusUnauthorized, authz.CodeSessionEnded)
	if e.Reason != authz.ReasonRevoked {
		t.Errorf("vera's session: %+v", e)
	}
	if ev := h.lastEvent(audit.SessionEnded); ev.Reason != authz.ReasonRevoked || ev.Actor.Name != "user:root" {
		t.Errorf("session.ended %+v", ev)
	}
	if ev := h.lastEvent(audit.UserUpdated); ev.Reason != "laptop lost" || ev.Details["change"] != "signed-out" || ev.Details["sessions"] != "1" {
		t.Errorf("user.updated %+v", ev)
	}
	errorOf(t, root.post("/api/v1/users/vera/sign-out", map[string]string{"reason": "x"}), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.post("/api/v1/users/nobody/sign-out", map[string]string{"reason": "laptop lost"}), http.StatusNotFound, codeNotFound)

	// A lockout ends.
	locked := h.user("vera")
	until := metav1.NewTime(h.clock.Now().Add(time.Hour))
	locked.Status.LockedUntil, locked.Status.FailedAttempts = &until, 10
	if err := h.api.Status().Update(h.ctx, locked); err != nil {
		t.Fatal(err)
	}
	if got := decode[User](t, root.get("/api/v1/users/vera")); got.State != "Locked" || got.LockedUntil == nil {
		t.Errorf("locked user %+v", got)
	}
	expectStatus(t, root.post("/api/v1/users/vera/unlock", map[string]string{"reason": "called the help desk"}), http.StatusNoContent)
	if ev := h.lastEvent(audit.Unlock); ev.Reason != "called the help desk" || ev.Actor.Name != "user:root" {
		t.Errorf("auth.unlock %+v", ev)
	}
	if got := decode[User](t, root.get("/api/v1/users/vera")); got.State != "Active" || got.LockedUntil != nil {
		t.Errorf("unlocked user %+v", got)
	}
	expectStatus(t, root.post("/api/v1/users/vera/reactivate", map[string]string{"reason": "back from leave"}), http.StatusNoContent)

	// Resets: of someone else, who holds nothing the caller lacks.
	tp := decode[TemporaryPassword](t, uma.post("/api/v1/users/vera/password-reset", map[string]any{"reason": "forgot it", "resetMFA": true}))
	h.secret(tp.TemporaryPassword)
	if tp.TemporaryPassword == "" || !tp.ExpiresAt.After(h.clock.Now()) {
		t.Errorf("reset %+v", tp.ExpiresAt)
	}
	if ev := h.lastEvent(audit.PasswordReset); ev.Reason != "forgot it" || ev.Target.Name != "vera" {
		t.Errorf("auth.password.reset %+v", ev)
	}
	if got := decode[User](t, root.get("/api/v1/users/vera")); got.State != "PendingPasswordChange" || !got.PasswordMustChange {
		t.Errorf("reset user %+v", got)
	}
	// The second factor alone gives a one-time password as well.
	again := decode[TemporaryPassword](t, uma.post("/api/v1/users/vera/mfa-reset", map[string]string{"reason": "new phone"}))
	h.secret(again.TemporaryPassword)
	if again.TemporaryPassword == "" || again.TemporaryPassword == tp.TemporaryPassword || !again.ExpiresAt.After(h.clock.Now()) {
		t.Errorf("reset of the second factor until %v", again.ExpiresAt)
	}
	for _, name := range []string{audit.MFAReset, audit.PasswordReset} {
		if ev := h.lastEvent(name); ev.Reason != "new phone" || ev.Actor.Name != "user:uma" {
			t.Errorf("%s %+v", name, ev)
		}
	}
	h.clock.Add(time.Second)
	expectError(t, h.browser().post("/api/v1/auth/login/password", map[string]string{"username": "vera", "password": tp.TemporaryPassword}), http.StatusUnauthorized, authz.CodeInvalidCredentials)

	// Not of oneself.
	deniedBefore := len(h.events(audit.AccessDenied))
	errorOf(t, uma.post("/api/v1/users/uma/password-reset", map[string]string{"reason": "forgot it"}), http.StatusForbidden, authz.CodeForbidden)
	errorOf(t, uma.post("/api/v1/users/uma/mfa-reset", map[string]string{"reason": "new phone"}), http.StatusForbidden, authz.CodeForbidden)
	// Not of someone who holds more: root, a user-admin without admin,
	// cannot reach uma's admin or even vera's viewer through a reset.
	esc := errorOf(t, root.post("/api/v1/users/uma/password-reset", map[string]string{"reason": "forgot it"}), http.StatusForbidden, authz.CodeEscalation)
	if esc.Permission != string(authz.InventoryRead) || esc.Namespace != authz.AllNamespaces {
		t.Errorf("escalation %+v", esc)
	}
	errorOf(t, root.post("/api/v1/users/vera/mfa-reset", map[string]string{"reason": "new phone"}), http.StatusForbidden, authz.CodeEscalation)
	evs := h.events(audit.AccessDenied)[deniedBefore:]
	if len(evs) != 4 {
		t.Fatalf("access.denied events %+v", evs)
	}
	if ev := evs[2]; ev.Reason != authz.CodeEscalation || ev.Details["permission"] != string(authz.InventoryRead) || ev.Details["namespace"] != "*" ||
		ev.Target == nil || ev.Target.Kind != "MeshiUser" || ev.Target.Name != "uma" || ev.Details["path"] != "/api/v1/users/uma/password-reset" {
		t.Errorf("access.denied of an escalation %+v", ev)
	}
	if n := len(h.events(audit.PasswordReset)); n != 2 {
		t.Errorf("%d auth.password.reset events", n)
	}
}

func TestAdminBindingRules(t *testing.T) {
	h := newAdminHarness(t)
	root := h.person("root") // user-admin, nothing else
	h.localUser("vera", passwordOf("vera"))
	uma := h.person("uma")
	h.bind("uma-admin", authz.RoleAdmin, []string{"*"}, userSubject("uma"))
	h.bind("uma-user-admin", authz.RoleUserAdmin, []string{"*"}, userSubject("uma"))

	spec := func(name string, role authz.Role, namespaces []string, users ...string) map[string]any {
		var subjects []map[string]string
		for _, u := range users {
			subjects = append(subjects, map[string]string{"kind": "User", "name": u})
		}
		m := map[string]any{"role": role, "namespaces": namespaces, "subjects": subjects}
		if name != "" {
			m["name"] = name
		}
		return m
	}

	// A user-admin gives what they hold.
	b := decodeStatus[RoleBinding](t, root.post("/api/v1/rolebindings", spec("vera-ua", authz.RoleUserAdmin, []string{"*"}, "vera")), http.StatusCreated)
	if b.Name != "vera-ua" || b.Source != SourceAPI || len(b.Warnings) != 0 || b.ResourceVersion == "" || b.Expired {
		t.Errorf("created %+v", b)
	}
	ev := h.lastEvent(audit.BindingCreated)
	if ev.Actor.Name != "user:root" || ev.Target.Name != "vera-ua" || !strings.Contains(ev.Details["after"], `"role":"user-admin"`) {
		t.Errorf("binding.created %+v", ev)
	}
	if obj := h.binding("vera-ua"); obj == nil || obj.Spec.Role != string(authz.RoleUserAdmin) {
		t.Fatalf("stored %+v", obj)
	}
	if g := h.authz.Grants(authz.PrincipalOfUser(h.user("vera"))); !g.Can(authz.AccessManage, "*") {
		t.Errorf("the binding does not apply at once: %+v", g)
	}

	// Escalation: root lacks admin.
	e := errorOf(t, root.post("/api/v1/rolebindings", spec("vera-admin", authz.RoleAdmin, []string{"*"}, "vera")), http.StatusForbidden, authz.CodeEscalation)
	if e.Permission != string(authz.InventoryRead) || e.Namespace != "*" {
		t.Errorf("escalation %+v", e)
	}
	errorOf(t, root.post("/api/v1/rolebindings", spec("vera-viewer", authz.RoleViewer, []string{"team-a"}, "vera")), http.StatusForbidden, authz.CodeEscalation)
	if ev := h.lastEvent(audit.AccessDenied); ev.Target.Kind != "MeshiRoleBinding" || ev.Reason != authz.CodeEscalation || ev.Details["namespace"] != "team-a" {
		t.Errorf("access.denied %+v", ev)
	}
	// The second account: a user-admin makes another account and binds
	// it; it gets no more than the user-admin holds.
	h.secret(decodeStatus[UserCreated](t, root.post("/api/v1/users", map[string]string{"name": "root2"}), http.StatusCreated).TemporaryPassword)
	errorOf(t, root.post("/api/v1/rolebindings", spec("root2-admin", authz.RoleAdmin, []string{"*"}, "root2")), http.StatusForbidden, authz.CodeEscalation)
	// Self-grant: a binding that names the caller.
	errorOf(t, root.post("/api/v1/rolebindings", spec("root-ua", authz.RoleUserAdmin, []string{"*"}, "root")), http.StatusForbidden, authz.CodeSelfGrant)
	errorOf(t, root.post("/api/v1/rolebindings", spec("both", authz.RoleUserAdmin, []string{"*"}, "vera", "root")), http.StatusForbidden, authz.CodeSelfGrant)
	// user-admin in all namespaces only; the shape.
	errorOf(t, root.post("/api/v1/rolebindings", spec("vera-ua2", authz.RoleUserAdmin, []string{"team-a"}, "vera")), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.post("/api/v1/rolebindings", spec("Bad Name", authz.RoleUserAdmin, []string{"*"}, "vera")), http.StatusUnprocessableEntity, codeInvalid)
	errorOf(t, root.post("/api/v1/rolebindings", map[string]any{"name": "g", "role": "user-admin", "namespaces": []string{"*"},
		"subjects": []map[string]string{{"kind": "Group", "name": "ops"}}}), http.StatusUnprocessableEntity, codeInvalid)
	// A user that does not exist.
	e = errorOf(t, root.post("/api/v1/rolebindings", spec("ghost-ua", authz.RoleUserAdmin, []string{"*"}, "ghost")), http.StatusUnprocessableEntity, authz.CodeUnknownUser)
	if !strings.Contains(e.Message, "ghost") {
		t.Errorf("unknown_user %+v", e)
	}
	// Names of the configuration.
	errorOf(t, root.post("/api/v1/rolebindings", spec("user-admins", authz.RoleUserAdmin, []string{"*"}, "vera")), http.StatusConflict, codeConflict)
	errorOf(t, root.post("/api/v1/rolebindings", spec(authz.BootstrapBindingName, authz.RoleUserAdmin, []string{"*"}, "vera")), http.StatusConflict, codeConflict)
	errorOf(t, root.post("/api/v1/rolebindings", spec("vera-ua", authz.RoleUserAdmin, []string{"*"}, "vera")), http.StatusConflict, codeConflict)
	if n := len(h.events(audit.BindingCreated)); n != 1 {
		t.Errorf("%d binding.created events", n)
	}

	// A user-admin who holds admin may make another admin.
	decodeStatus[RoleBinding](t, uma.post("/api/v1/rolebindings", spec("vera-admin", authz.RoleAdmin, []string{"*"}, "vera")), http.StatusCreated)
	// Creating a user whom a binding already names needs what the binding
	// gives.
	h.bind("ghost-admin", authz.RoleAdmin, []string{"*"}, userSubject("ghost"))
	errorOf(t, root.post("/api/v1/users", map[string]string{"name": "ghost"}), http.StatusForbidden, authz.CodeEscalation)
	h.secret(decodeStatus[UserCreated](t, uma.post("/api/v1/users", map[string]string{"name": "ghost"}), http.StatusCreated).TemporaryPassword)

	// Changes at the version read.
	cur := decode[RoleBinding](t, root.get("/api/v1/rolebindings/vera-ua"))
	if !strings.Contains(cur.YAML, "kind: MeshiRoleBinding") || !strings.Contains(cur.YAML, "name: vera-ua") || !strings.Contains(cur.YAML, "namespace: "+testNS) {
		t.Errorf("manifest:\n%s", cur.YAML)
	}
	update := spec("", authz.RoleUserAdmin, []string{"*"}, "vera", "root2")
	update["description"] = "on call"
	update["resourceVersion"] = "999"
	errorOf(t, root.put("/api/v1/rolebindings/vera-ua", update), http.StatusConflict, codeConflict)
	delete(update, "resourceVersion")
	errorOf(t, root.put("/api/v1/rolebindings/vera-ua", update), http.StatusUnprocessableEntity, codeInvalid)
	update["resourceVersion"] = cur.ResourceVersion
	update["name"] = "other"
	errorOf(t, root.put("/api/v1/rolebindings/vera-ua", update), http.StatusUnprocessableEntity, codeInvalid)
	delete(update, "name")
	got := decode[RoleBinding](t, root.put("/api/v1/rolebindings/vera-ua", update))
	if got.Description != "on call" || len(got.Subjects) != 2 || got.ResourceVersion == cur.ResourceVersion {
		t.Errorf("updated %+v", got)
	}
	ev = h.lastEvent(audit.BindingUpdated)
	if !strings.Contains(ev.Details["before"], `"name":"vera"}]`) || !strings.Contains(ev.Details["after"], `"root2"`) ||
		!strings.Contains(ev.Details["after"], `"description":"on call"`) {
		t.Errorf("binding.updated %+v", ev)
	}
	// The same spec again: nothing written.
	update["resourceVersion"] = got.ResourceVersion
	if again := decode[RoleBinding](t, root.put("/api/v1/rolebindings/vera-ua", update)); again.ResourceVersion != got.ResourceVersion {
		t.Errorf("a change of nothing was written")
	}
	if n := len(h.events(audit.BindingUpdated)); n != 1 {
		t.Errorf("%d binding.updated events", n)
	}
	// A change that names the caller, or gives what the caller lacks.
	bad := spec("", authz.RoleUserAdmin, []string{"*"}, "vera", "root")
	bad["resourceVersion"] = got.ResourceVersion
	errorOf(t, root.put("/api/v1/rolebindings/vera-ua", bad), http.StatusForbidden, authz.CodeSelfGrant)
	bad = spec("", authz.RoleAdmin, []string{"*"}, "vera")
	bad["resourceVersion"] = got.ResourceVersion
	errorOf(t, root.put("/api/v1/rolebindings/vera-ua", bad), http.StatusForbidden, authz.CodeEscalation)
	// A binding that gives what the caller lacks is not rewritten into one
	// the caller could make (vera-admin by uma: admin in all namespaces).
	va := decode[RoleBinding](t, root.get("/api/v1/rolebindings/vera-admin"))
	rewrite := spec("", authz.RoleUserAdmin, []string{"*"}, "root2")
	rewrite["resourceVersion"] = va.ResourceVersion
	e = errorOf(t, root.put("/api/v1/rolebindings/vera-admin", rewrite), http.StatusForbidden, authz.CodeEscalation)
	if e.Permission != string(authz.InventoryRead) || e.Namespace != "*" {
		t.Errorf("rewrite: %+v", e)
	}
	if obj := h.binding("vera-admin"); obj == nil || obj.Spec.Role != string(authz.RoleAdmin) {
		t.Errorf("vera-admin was rewritten: %+v", obj)
	}
	// A binding that names the caller cannot be changed or deleted by them.
	errorOf(t, uma.del("/api/v1/rolebindings/uma-admin"), http.StatusForbidden, authz.CodeSelfGrant)
	// Bindings of the configuration are read-only.
	update["resourceVersion"] = "1"
	errorOf(t, root.put("/api/v1/rolebindings/viewers", update), http.StatusConflict, codeConflict)
	errorOf(t, root.del("/api/v1/rolebindings/viewers"), http.StatusConflict, codeConflict)
	errorOf(t, root.put("/api/v1/rolebindings/nothing", update), http.StatusNotFound, codeNotFound)
	errorOf(t, root.del("/api/v1/rolebindings/nothing"), http.StatusNotFound, codeNotFound)

	// Deleting.
	expectStatus(t, root.del("/api/v1/rolebindings/vera-ua"), http.StatusNoContent)
	ev = h.lastEvent(audit.BindingDeleted)
	if ev.Target.Name != "vera-ua" || !strings.Contains(ev.Details["before"], `"description":"on call"`) {
		t.Errorf("binding.deleted %+v", ev)
	}
	if h.binding("vera-ua") != nil {
		t.Errorf("the binding is still there")
	}
	if g := h.authz.Grants(authz.PrincipalOfUser(h.user("vera"))); g.Can(authz.AccessManage, "*") {
		t.Errorf("the deletion does not apply at once")
	}
	errorOf(t, root.get("/api/v1/rolebindings/vera-ua"), http.StatusNotFound, codeNotFound)
}

// binding reads a MeshiRoleBinding; nil when there is none.
func (h *harness) binding(name string) *authv1alpha1.MeshiRoleBinding {
	h.t.Helper()
	obj := &authv1alpha1.MeshiRoleBinding{}
	if err := h.api.Get(h.ctx, client.ObjectKey{Namespace: testNS, Name: name}, obj); err != nil {
		return nil
	}
	return obj
}

// withoutUserAdmins replaces the bindings of auth.yaml with those but
// user-admins: no group of the configuration holds access.manage.
func (h *harness) withoutUserAdmins() {
	var bs []authz.Binding
	for _, b := range h.cfg.Bindings() {
		if b.Name != "user-admins" {
			bs = append(bs, b)
		}
	}
	h.authz.SetConfiguration(bs, h.cfg.ProviderRules())
}

// TestAdminLastUserAdmin: the last enabled user with access.manage
// stays, through a binding's deletion, a user's disabling and deletion.
func TestAdminLastUserAdmin(t *testing.T) {
	h := newAdminHarness(t)
	h.withoutUserAdmins()
	// alice holds user-admin through a group, which does not count:
	// who is in the group is known only at sign-in.
	h.bind("ua-groups", authz.RoleUserAdmin, []string{"*"}, authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "corp", Name: "meshi-admins"})
	h.localUser("root", passwordOf("root"))
	h.bind("ua-root", authz.RoleUserAdmin, []string{"*"}, userSubject("root"))
	alice := h.browser()
	redirect(t, alice.providerSignIn("corp", "alice", ""))

	errorOf(t, alice.del("/api/v1/rolebindings/ua-root"), http.StatusConflict, authz.CodeLastUserAdmin)
	errorOf(t, alice.patch("/api/v1/users/root", map[string]any{"disabled": true, "reason": "left the team"}), http.StatusConflict, authz.CodeLastUserAdmin)
	errorOf(t, alice.del("/api/v1/users/root?reason=left+the+team"), http.StatusConflict, authz.CodeLastUserAdmin)
	if u := h.user("root"); u == nil || u.Spec.Disabled || u.DeletionTimestamp != nil {
		t.Fatalf("root after the refusals: %+v", u)
	}
	// Another user-admin first; then root may go.
	h.localUser("vera", passwordOf("vera"))
	decodeStatus[RoleBinding](t, alice.post("/api/v1/rolebindings", map[string]any{
		"name": "ua-vera", "role": "user-admin", "namespaces": []string{"*"}, "subjects": []map[string]string{{"kind": "User", "name": "vera"}},
	}), http.StatusCreated)
	got := decode[User](t, alice.patch("/api/v1/users/root", map[string]any{"disabled": true, "reason": "left the team"}))
	if got.State != "Disabled" {
		t.Errorf("root %+v", got)
	}
	// vera is the last now.
	errorOf(t, alice.patch("/api/v1/users/vera", map[string]any{"disabled": true, "reason": "left the team"}), http.StatusConflict, authz.CodeLastUserAdmin)
	expectStatus(t, alice.del("/api/v1/rolebindings/ua-root"), http.StatusNoContent)
}

// TestAdminLastUserAdminMeanwhile: root and vera are the user-admins, and
// while alice disables or deletes root, vera stops being one and root
// changes. The attempt after that looks at the users and at the role
// bindings again, and is refused.
func TestAdminLastUserAdminMeanwhile(t *testing.T) {
	meanwhile := map[string]func(t *testing.T, h *harness, c client.Client) error{
		"vera is disabled": func(_ *testing.T, h *harness, c client.Client) error {
			vera := &authv1alpha1.MeshiUser{}
			if err := c.Get(h.ctx, client.ObjectKey{Namespace: testNS, Name: "vera"}, vera); err != nil {
				return err
			}
			vera.Spec.Disabled = true
			return c.Update(h.ctx, vera)
		},
		"vera's binding goes": func(t *testing.T, h *harness, _ client.Client) error {
			expectStatus(t, h.signIn("root").del("/api/v1/rolebindings/ua-vera"), http.StatusNoContent)
			return nil
		},
	}
	change := map[string]func(b *browser) *httptest.ResponseRecorder{
		"disable": func(b *browser) *httptest.ResponseRecorder {
			return b.patch("/api/v1/users/root", map[string]any{"disabled": true, "reason": "left the team"})
		},
		"delete": func(b *browser) *httptest.ResponseRecorder {
			return b.del("/api/v1/users/root?reason=left+the+team")
		},
	}
	for what, ask := range change {
		for name, happens := range meanwhile {
			t.Run(what+" while "+name, func(t *testing.T) {
				h := newAdminHarness(t)
				h.withoutUserAdmins()
				// alice's group does not count, see TestAdminLastUserAdmin
				h.bind("ua-groups", authz.RoleUserAdmin, []string{"*"}, authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "corp", Name: "meshi-admins"})
				for _, n := range []string{"root", "vera"} {
					h.localUser(n, passwordOf(n))
					h.bind("ua-"+n, authz.RoleUserAdmin, []string{"*"}, userSubject(n))
				}
				alice := h.browser()
				redirect(t, alice.providerSignIn("corp", "alice", ""))
				h.beforePatch = func(c client.Client, key client.ObjectKey) error {
					h.beforePatch = nil
					if err := happens(t, h, c); err != nil {
						return err
					}
					root := &authv1alpha1.MeshiUser{}
					if err := c.Get(h.ctx, key, root); err != nil {
						return err
					}
					root.Status.Access = "written meanwhile"
					return c.Status().Update(h.ctx, root)
				}
				errorOf(t, ask(alice), http.StatusConflict, authz.CodeLastUserAdmin)
				if u := h.user("root"); u == nil || u.Spec.Disabled || u.DeletionTimestamp != nil {
					t.Errorf("root after the refusal: %+v", u)
				}
			})
		}
	}
}

func TestAdminBindingList(t *testing.T) {
	h := newAdminHarness(t)
	root := h.person("root")
	h.bind("ghost-viewer", authz.RoleViewer, []string{"team-a"}, userSubject("ghost"),
		authv1alpha1.Subject{Kind: authv1alpha1.SubjectGroup, Provider: "nope", Name: "admins"})
	h.bind("viewers", authz.RoleViewer, []string{"team-b"}, userSubject("root"))
	expired := h.bind("old", authz.RoleViewer, []string{"*"}, userSubject("root"))
	past := metav1.NewTime(h.clock.Now().Add(-time.Hour))
	expired.Spec.ExpiresAt = &past
	if err := h.api.Update(h.ctx, expired); err != nil {
		t.Fatal(err)
	}
	h.authz.UpsertRoleBinding(expired)
	h.authz.SetBootstrap("root", h.user("root").UID)

	list := decode[RoleBindingList](t, root.get("/api/v1/rolebindings"))
	var rows []string
	for _, b := range list.Items {
		rows = append(rows, b.Source+"/"+b.Name)
	}
	want := []string{
		"configuration/corp-admins", "configuration/user-admins", "configuration/viewers",
		"configuration/bootstrap", "configuration/bootstrap",
		"kubernetes/ghost-viewer", "kubernetes/old", "kubernetes/viewers",
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("bindings %v, want %v", rows, want)
	}
	byRow := func(i int) RoleBinding { return list.Items[i] }
	// vera, named by viewers of auth.yaml, does not exist.
	if w := byRow(2).Warnings; !slices.Equal(w, []string{"no user vera"}) {
		t.Errorf("viewers of auth.yaml: warnings %v", w)
	}
	if b := byRow(3); b.Role != "user-admin" || len(b.Warnings) != 0 || b.Description == "" {
		t.Errorf("bootstrap %+v", b)
	}
	if w := byRow(5).Warnings; !slices.Equal(w, []string{"no user ghost", "provider nope is not configured"}) {
		t.Errorf("ghost-viewer: warnings %v", w)
	}
	if b := byRow(6); !b.Expired || b.ExpiresAt == nil {
		t.Errorf("old %+v", b)
	}
	if w := byRow(7).Warnings; !slices.Equal(w, []string{"a binding of the configuration has the same name; both apply"}) {
		t.Errorf("viewers object: warnings %v", w)
	}
	for _, b := range list.Items {
		if b.YAML != "" || b.Subjects == nil || b.Namespaces == nil || b.Warnings == nil {
			t.Errorf("list item %+v", b)
		}
	}

	// One binding: the object first, else the configuration's, with the
	// manifest.
	if b := decode[RoleBinding](t, root.get("/api/v1/rolebindings/viewers")); b.Source != SourceKubernetes || !strings.Contains(b.YAML, "- team-b") {
		t.Errorf("GET viewers %+v", b)
	}
	b := decode[RoleBinding](t, root.get("/api/v1/rolebindings/corp-admins"))
	if b.Source != SourceConfiguration || !strings.Contains(b.YAML, "apiVersion: auth.meshi.zhurko.de/v1alpha1") ||
		!strings.Contains(b.YAML, "provider: corp") || !strings.Contains(b.YAML, "role: admin") {
		t.Errorf("GET corp-admins %+v\n%s", b, b.YAML)
	}
	errorOf(t, root.get("/api/v1/rolebindings/nothing"), http.StatusNotFound, codeNotFound)
}

func TestBindingSource(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC))
	later := metav1.NewTime(at.Add(time.Minute))
	obj := &authv1alpha1.MeshiRoleBinding{}
	if got := bindingSource(obj); got != SourceKubernetes {
		t.Errorf("no managedFields: %s", got)
	}
	obj.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: controllers.FieldManager, Operation: metav1.ManagedFieldsOperationUpdate, Time: &at}}
	if got := bindingSource(obj); got != SourceAPI {
		t.Errorf("written by meshi: %s", got)
	}
	obj.ManagedFields = append(obj.ManagedFields, metav1.ManagedFieldsEntry{Manager: "kubectl-edit", Operation: metav1.ManagedFieldsOperationUpdate, Time: &later})
	if got := bindingSource(obj); got != SourceKubernetes {
		t.Errorf("edited with kubectl: %s", got)
	}
	obj.ManagedFields = append(obj.ManagedFields, metav1.ManagedFieldsEntry{Manager: controllers.FieldManager, Operation: metav1.ManagedFieldsOperationUpdate,
		Time: &later, Subresource: "status"})
	if got := bindingSource(obj); got != SourceKubernetes {
		t.Errorf("a status write counts: %s", got)
	}
}

func TestAdminSessions(t *testing.T) {
	h := newAdminHarness(t)
	root1 := h.person("root")
	h.clock.Add(time.Second)
	root2 := h.signIn("root")
	h.clock.Add(time.Second)
	vera := h.person("vera")
	r1, r2, v := root1.sessionName(), root2.sessionName(), vera.sessionName()

	names := func(l SessionList) []string {
		var out []string
		for _, s := range l.Items {
			out = append(out, s.Name)
		}
		return out
	}
	// access.read: every session, the request's first, then the newest.
	all := decode[SessionList](t, root1.get("/api/v1/sessions"))
	if got := names(all); !slices.Equal(got, []string{r1, v, r2}) {
		t.Errorf("root's list %v, want %v", got, []string{r1, v, r2})
	}
	if !all.Items[0].Current || all.Items[1].Current || all.Items[0].User != "root" || all.Items[0].Method != "local" {
		t.Errorf("root's list %+v", all.Items)
	}
	if got := names(decode[SessionList](t, root1.get("/api/v1/sessions?user=vera"))); !slices.Equal(got, []string{v}) {
		t.Errorf("?user=vera %v", got)
	}
	// Others: their own.
	if got := names(decode[SessionList](t, vera.get("/api/v1/sessions"))); !slices.Equal(got, []string{v}) {
		t.Errorf("vera's list %v", got)
	}
	if got := names(decode[SessionList](t, vera.get("/api/v1/sessions?user=root"))); len(got) != 0 {
		t.Errorf("vera's list of root's %v", got)
	}
	if got := decode[SessionList](t, h.bearer(adminToken).get("/api/v1/sessions")); len(got.Items) != 0 {
		t.Errorf("a bearer token's list %v", names(got))
	}
	// A shared token's session sees only itself.
	t1, t2 := h.browser(), h.browser()
	signedInWithToken(t, t1, viewerToken)
	signedInWithToken(t, t2, viewerToken)
	n1, n2 := t1.sessionName(), t2.sessionName()
	if got := names(decode[SessionList](t, t1.get("/api/v1/sessions"))); !slices.Equal(got, []string{n1}) {
		t.Errorf("token session's list %v", got)
	}
	errorOf(t, t1.del("/api/v1/sessions/"+n2), http.StatusNotFound, codeNotFound)
	// vera cannot see or end root's.
	errorOf(t, vera.del("/api/v1/sessions/"+r2), http.StatusNotFound, codeNotFound)

	// One's own other session.
	expectStatus(t, root1.del("/api/v1/sessions/"+r2), http.StatusNoContent)
	if ev := h.lastEvent(audit.SessionEnded); ev.Reason != authz.ReasonRevoked || ev.Target.Name != r2 || ev.Actor.Name != "user:root" {
		t.Errorf("session.ended %+v", ev)
	}
	errorOf(t, root2.get("/api/v1/session"), http.StatusUnauthorized, authz.CodeSessionEnded)
	// Someone else's, with access.manage.
	expectStatus(t, root1.del("/api/v1/sessions/"+n2), http.StatusNoContent)
	errorOf(t, t2.get("/api/v1/session"), http.StatusUnauthorized, authz.CodeSessionEnded)
	// A disabled user's sessions are not listed, before the clean-up.
	u := h.user("vera")
	u.Spec.Disabled = true
	if err := h.api.Update(h.ctx, u); err != nil {
		t.Fatal(err)
	}
	if got := names(decode[SessionList](t, root1.get("/api/v1/sessions"))); !slices.Equal(got, []string{r1, n1}) {
		t.Errorf("root's list after vera was disabled %v", got)
	}
	// The request's own: signed out, the cookie cleared.
	expectStatus(t, root1.del("/api/v1/sessions/"+r1), http.StatusNoContent)
	if ev := h.lastEvent(audit.SessionEnded); ev.Reason != authz.ReasonSignedOut || ev.Target.Name != r1 {
		t.Errorf("session.ended %+v", ev)
	}
	if root1.sessionCookie() != "" {
		t.Errorf("the session cookie stays")
	}
	errorOf(t, root1.del("/api/v1/sessions/"+r1), http.StatusUnauthorized, authz.CodeUnauthorized)
}

// TestListWithoutEndedSessions: a session that ended as a second factor is
// required now is in nobody's list, though its record is there for a while.
func TestListWithoutEndedSessions(t *testing.T) {
	h := newAdminHarness(t)
	vera := h.person("vera").sessionName()
	alice := h.browser()
	redirect(t, alice.providerSignIn("corp", "alice", ""))
	for _, required := range []bool{false, true} {
		cfg := *h.cfg
		cfg.File.Local.MFA.Required = &required
		h.svc.SetConfig(&cfg)
		listed := slices.ContainsFunc(decode[SessionList](t, alice.get("/api/v1/sessions")).Items, func(s SessionInfo) bool { return s.Name == vera })
		if listed == required {
			t.Errorf("a second factor required: %v, vera's session listed: %v", required, listed)
		}
	}
}

func TestAdminProviders(t *testing.T) {
	h := newAdminHarness(t)
	alice := h.browser()
	redirect(t, alice.providerSignIn("corp", "alice", "")) // user-admin through the group
	h.provs.down["strict"] = true

	list := decode[ProviderList](t, alice.get("/api/v1/identity-providers"))
	if len(list.Items) != 2 {
		t.Fatalf("providers %+v", list.Items)
	}
	corp, strict := list.Items[0], list.Items[1]
	if corp.ID != "corp" || corp.DisplayName != "Example Corp" || corp.Type != config.PresetOIDC || !corp.Ready || corp.Reason != "" ||
		corp.CallbackURL != publicHTTPS+"/auth/callback/corp" || !slices.Equal(corp.Restrictions, []string{"restrictedByProvider: true"}) ||
		corp.ClientSecretExpires != nil || corp.ClientSecretWarning != "" || corp.LastSignIn == nil {
		t.Errorf("corp %+v", corp)
	}
	if strict.ID != "strict" || strict.Ready || strict.LastSignIn != nil ||
		!slices.Equal(strict.Restrictions, []string{"allowedGroups: meshi-users", "requireMFA: true"}) {
		t.Errorf("strict %+v", strict)
	}
}

func TestRestrictionsAndSecretWarning(t *testing.T) {
	rp := &config.ResolvedProvider{
		Domains: []string{"example.com", "example.org"}, TenantID: "t-1", Organizations: []string{"acme"}, Teams: []string{"acme/ops"},
		AllowedGroups: []string{"a"}, AllowedEmailDomains: []string{"example.com"}, RestrictedByProvider: true, RequireMFA: true,
		RequireACR: []string{"phr"}, MaxAuthAge: 12 * time.Hour,
	}
	want := []string{
		"domains: example.com, example.org", "tenantID: t-1", "organizations: acme", "teams: acme/ops", "allowedGroups: a",
		"allowedEmailDomains: example.com", "restrictedByProvider: true", "requireMFA: true", "requireACR: phr", "maxAuthAge: 12h",
	}
	if got := restrictionsOf(rp); !slices.Equal(got, want) {
		t.Errorf("restrictions %v", got)
	}
	if got := restrictionsOf(&config.ResolvedProvider{}); got == nil || len(got) != 0 {
		t.Errorf("no restrictions: %#v", got)
	}
	if got := durationText(90 * time.Minute); got != "1h30m" {
		t.Errorf("durationText = %q", got)
	}

	expires := time.Date(2027, 6, 30, 23, 59, 59, 0, time.UTC)
	for _, c := range []struct {
		now  time.Time
		want string
	}{
		{time.Date(2027, 5, 1, 9, 0, 0, 0, time.UTC), ""},
		{time.Date(2027, 5, 31, 9, 0, 0, 0, time.UTC), "expires in 30 days (2027-06-30)"},
		{time.Date(2027, 6, 18, 9, 0, 0, 0, time.UTC), "expires in 12 days (2027-06-30)"},
		{time.Date(2027, 6, 29, 23, 0, 0, 0, time.UTC), "expires tomorrow (2027-06-30)"},
		{time.Date(2027, 6, 30, 9, 0, 0, 0, time.UTC), "expires today"},
		{time.Date(2027, 7, 1, 0, 0, 0, 0, time.UTC), "expired on 2027-06-30"},
	} {
		if got := secretWarning(expires, c.now); got != c.want {
			t.Errorf("at %s: %q, want %q", c.now, got, c.want)
		}
	}
}

func TestAdminProviderTest(t *testing.T) {
	h := newAdminHarness(t)
	alice := h.browser()
	redirect(t, alice.providerSignIn("corp", "alice", "")) // user-admin through the group
	errorOf(t, alice.get("/api/v1/identity-providers/corp/test"), http.StatusNotFound, codeNotFound)

	loc := redirect(t, alice.get("/auth/login/corp?test=1"))
	h.secret(loc.Query().Get("state"), loc.Query().Get("nonce"))
	cb, err := h.corp.Authorize(h.ctx, loc.String(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	redirect(t, alice.get(cb.RequestURI()))
	res := decode[authv1alpha1.ProviderTestResult](t, alice.get("/api/v1/identity-providers/corp/test"))
	if res.Provider != "corp" || !res.Passed || res.Username != "bob" || !slices.Equal(res.Matches, []string{"viewers"}) {
		t.Errorf("test result %+v", res)
	}
	errorOf(t, alice.get("/api/v1/identity-providers/strict/test"), http.StatusNotFound, codeNotFound)
	// Another session of a user-admin holds none.
	other := h.browser()
	redirect(t, other.providerSignIn("corp", "alice", ""))
	errorOf(t, other.get("/api/v1/identity-providers/corp/test"), http.StatusNotFound, codeNotFound)
	// A user-admin no more: access.manage is checked again.
	h.withoutUserAdmins()
	errorOf(t, alice.get("/api/v1/identity-providers/corp/test"), http.StatusForbidden, authz.CodeForbidden)
}

func TestAdminRoles(t *testing.T) {
	h := newAdminHarness(t)
	got := decode[RoleList](t, h.bearer(viewerToken).get("/api/v1/roles"))
	var names []authz.Role
	for _, r := range got.Items {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []authz.Role{authz.RoleViewer, authz.RoleOperator, authz.RoleAdmin, authz.RoleUserAdmin}) || !got.Items[3].AllNamespacesOnly {
		t.Errorf("roles %+v", got.Items)
	}
}

// TestAdminWithoutLocalUsers: with local users off, the endpoints of
// local users answer 404; the others work.
func TestAdminWithoutLocalUsers(t *testing.T) {
	h := newAdminHarness(t)
	alice := h.browser()
	redirect(t, alice.providerSignIn("corp", "alice", ""))
	h.svc.local = nil
	errorOf(t, alice.post("/api/v1/users", map[string]string{"name": "nina"}), http.StatusNotFound, codeNotFound)
	errorOf(t, alice.post("/api/v1/users/corp-alice/unlock", map[string]string{"reason": "called"}), http.StatusNotFound, codeNotFound)
	if got := decode[UserList](t, alice.get("/api/v1/users")); len(got.Items) != 1 || got.Items[0].Type != "External" || got.Items[0].Provider != "corp" {
		t.Errorf("users %+v", got.Items)
	}
}
