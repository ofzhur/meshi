// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/auth/session"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/testenv"
)

// lateConfig is auth.yaml of TestLateFeed: local users without a second
// factor.
const lateConfig = `publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
local:
  enabled: true
  bootstrap: {username: admin}
  mfa: {required: false}
`

// TestLateFeed runs meshi on its database with a cache that is always
// behind. What a person does holds at once nevertheless, in the process
// that did it: no step here is tried again (but a password, which meshi
// takes once a second).
func TestLateFeed(t *testing.T) {
	if testing.Short() {
		t.Skip("runs meshi's manager")
	}
	for _, delay := range []time.Duration{20 * time.Millisecond, 100 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			in := newLateInstallation(t, delay)
			in.writeConfig(lateConfig)
			r := in.startReplica("a", nil)
			r.waitSessions()
			root := in.browser("admin")
			root.localSignIn(r, in.bootstrapUser())
			for i := range 2 {
				testOwnWrites(t, r, root, fmt.Sprintf("nina-%d", i))
			}
		})
	}
}

// newLateInstallation is an installation on a database of its own, whose
// watches are late by delay.
func newLateInstallation(t *testing.T, delay time.Duration) *installation {
	t.Helper()
	scheme, err := manager.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	env := &testenv.Environment{
		CRDDirectoryPaths: []string{filepath.Join("..", "..", "config", "crd", "bases")}, Scheme: scheme,
		Store: testenv.Database(), FeedDelay: delay,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stopping the store: %v", err)
		}
	})
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return newInstallationOn(t, cfg, c, "late")
}

// testOwnWrites takes one person from the creation to the deletion.
func testOwnWrites(t *testing.T, r *replica, root *browser, name string) {
	t.Helper()
	now := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	// A person who was just created signs in.
	user := root.createUser(r, name)
	root.bind(r, name, "viewer", []string{"*"}, userSubject(name))
	person := root.in.browser(name)
	person.localSignIn(r, user)
	now("the session just made", person.works(r))

	// A role that was just edited holds.
	for _, role := range []string{"admin", "operator", "viewer"} {
		var b struct{ ResourceVersion string }
		expect(t, root.get(r, "/api/v1/rolebindings/"+name), http.StatusOK).decode(t, &b)
		expect(t, root.do(r, call{method: http.MethodPut, path: "/api/v1/rolebindings/" + name, body: map[string]any{
			"role": role, "namespaces": []string{"*"}, "subjects": []map[string]string{userSubject(name)}, "resourceVersion": b.ResourceVersion,
		}}), http.StatusOK)
		if s := person.session(r); !s.hasRole(role) || len(s.Roles) != 1 {
			t.Errorf("after the edit to %s the roles are %+v", role, s.Roles)
		}
	}

	// A session that was just ended is refused: by the person, then by the
	// administrator.
	cookie := person.cookie(session.SessionCookie)
	expect(t, person.post(r, "/api/v1/auth/logout", nil), http.StatusOK)
	person.setCookie(session.SessionCookie, cookie)
	now("after the sign-out", person.ended(r, ""))
	person = root.in.browser(name + " again")
	person.localSignIn(r, user)
	now("the second session", person.works(r))
	expect(t, root.do(r, call{method: http.MethodDelete, path: "/api/v1/sessions/" + person.sessionName()}), http.StatusNoContent)
	now("after the administrator ended it", person.ended(r, ""))

	// And so is one of a person who was just deleted.
	person = root.in.browser(name + " at last")
	person.localSignIn(r, user)
	expect(t, root.do(r, call{method: http.MethodDelete, path: "/api/v1/users/" + name + "?reason=the+test+deletes+" + name}), http.StatusNoContent)
	now("after the deletion", person.ended(r, ""))
}
