// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

const (
	namesAdmin  = "bootstrap: {username: admin}\nmfa: {required: false}"
	namesRoot   = "bootstrap: {username: root}\nmfa: {required: false}"
	namesNobody = "mfa: {required: false}"
)

// syncBootstrap runs a check of the bootstrap user, with the role bindings
// that the authorizer sees by then.
func (e *testEnv) syncBootstrap() {
	e.t.Helper()
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		e.t.Fatal(err)
	}
	if err := e.authz.Sync(e.ctx, e.c); err != nil {
		e.t.Fatal(err)
	}
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

// restart is a start of meshi with an auth.yaml whose local settings are
// yaml, and with more: a new authorizer and a new service on the same data.
func (e *testEnv) restart(yaml, more string) {
	e.t.Helper()
	e.cfg = mustConfig(e.t, authYAML(yaml, more))
	e.authz = authz.NewBindingAuthorizer(testNS, e.clock.Now)
	e.authz.SetConfiguration(e.cfg.Bindings(), e.cfg.ProviderRules())
	if err := e.authz.Sync(e.ctx, e.c); err != nil {
		e.t.Fatal(err)
	}
	e.svc = e.newService(e.authz)
	e.syncBootstrap()
}

// roles are the roles that a sign-in of the user has now.
func (e *testEnv) roles(name string, uid types.UID) string {
	p := &authz.Principal{Name: "user:" + name, Kind: authz.KindUser, User: name, UserUID: uid, Method: authz.MethodLocal}
	var out []string
	for _, r := range e.authz.Snapshot().Grants(p, e.clock.Now()).Roles {
		out = append(out, string(r.Role))
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), " ")
}

func (e *testEnv) wantRoles(when, name, want string) {
	e.t.Helper()
	if got := e.roles(name, e.user(name).UID); got != want {
		e.t.Errorf("%s: %s has the roles %q, want %q", when, name, got, want)
	}
}

func (e *testEnv) roleBindings() map[string]*authv1alpha1.MeshiRoleBinding {
	e.t.Helper()
	var l authv1alpha1.MeshiRoleBindingList
	if err := e.c.List(e.ctx, &l, client.InNamespace(testNS)); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]*authv1alpha1.MeshiRoleBinding{}
	for i := range l.Items {
		out[l.Items[i].Name] = &l.Items[i]
	}
	return out
}

func (e *testEnv) wantBindings(when string, names ...string) {
	e.t.Helper()
	have := e.roleBindings()
	var got []string
	for n := range have {
		got = append(got, n)
	}
	slices.Sort(got)
	if !slices.Equal(got, names) {
		e.t.Errorf("%s: the role bindings are %v, want %v", when, got, names)
	}
}

const (
	adminRole     = "first-administrator-admin"
	userAdminRole = "first-administrator-user-admin"
	bothRoles     = "admin user-admin"
)

// TestFirstAdministratorKeepsTheirRights: the user meshi makes from the
// settings gets role bindings of their own, which stay whatever the file says
// afterwards.
func TestFirstAdministratorKeepsTheirRights(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	if err := e.svc.SyncBootstrap(e.ctx); err != nil {
		t.Fatal(err)
	}
	// Before the authorizer has seen the bindings.
	e.wantRoles("at once", "admin", bothRoles)
	if got := e.roles("admin", "another-uid"); got != "" {
		t.Errorf("until then, the name alone gives %q", got)
	}
	e.syncBootstrap()
	e.wantBindings("made", adminRole, userAdminRole)
	for _, rb := range e.roleBindings() {
		if !slices.Equal(rb.Spec.Namespaces, []string{authz.AllNamespaces}) || rb.Spec.ExpiresAt != nil ||
			!slices.Equal(rb.Spec.Subjects, []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: "admin"}}) {
			t.Errorf("the binding %s is %+v", rb.Name, rb.Spec)
		}
	}
	for _, b := range e.authz.Snapshot().Bindings() {
		if b.Name == authz.BootstrapBindingName {
			t.Error("the name in the file still gives rights")
		}
	}
	if ev := e.rec.Named(audit.BindingCreated); len(ev) != 2 || ev[0].Actor != audit.SystemActor("bootstrap") || ev[0].Target.Kind != "MeshiRoleBinding" ||
		!strings.Contains(ev[0].Details["after"], `"role"`) {
		t.Errorf("the audit log says %+v", ev)
	}

	for _, c := range []struct{ when, yaml, more string }{
		{"after a restart", namesAdmin, ""},
		{"with a second administrator", namesAdmin, strings.Replace(adminBinding, "name: admin}", "name: olga}", 1)},
		{"with another name in the file", namesRoot, ""},
		{"without a name in the file", namesNobody, ""},
		{"with the first name again", namesAdmin, ""},
	} {
		before := len(e.logs.String())
		e.restart(c.yaml, c.more)
		e.wantRoles(c.when, "admin", bothRoles)
		e.wantBindings(c.when, adminRole, userAdminRole)
		if warned := strings.Contains(e.logs.String()[before:], "WARNING"); warned != (c.yaml == namesRoot) {
			t.Errorf("%s, a warning: %v\n%s", c.when, warned, e.logs.String()[before:])
		}
	}
	// The new name made no user, and gives nobody a right.
	var root authv1alpha1.MeshiUser
	if err := e.c.Get(e.ctx, client.ObjectKey{Namespace: testNS, Name: "root"}, &root); err == nil {
		t.Error("another name in the file made a second administrator")
	}
	if n := len(e.rec.Named(audit.BindingCreated)); n != 2 {
		t.Errorf("%d bindings were made", n)
	}
}

// TestRoleTakenAwayStaysAway: a role of the first administrator that somebody
// takes away does not come back by itself.
func TestRoleTakenAwayStaysAway(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	e.syncBootstrap()
	if err := e.c.Delete(e.ctx, e.roleBindings()[adminRole]); err != nil {
		t.Fatal(err)
	}
	e.syncBootstrap()
	e.wantRoles("after the deletion", "admin", "user-admin")
	for _, yaml := range []string{namesAdmin, namesNobody, namesAdmin} {
		e.restart(yaml, "")
		e.wantRoles("after a restart", "admin", "user-admin")
	}
	if err := e.c.Delete(e.ctx, e.roleBindings()[userAdminRole]); err != nil {
		t.Fatal(err)
	}
	e.restart(namesAdmin, "")
	e.wantRoles("after both are gone", "admin", "")
	e.wantBindings("after both are gone")

	// A backup that is restored into another cluster: every object has
	// another UID there, and the rights are those of the backup.
	backup := e.user("admin")
	e = newEnv(t, authYAML(namesAdmin, ""))
	restored := &authv1alpha1.MeshiUser{
		ObjectMeta: metav1.ObjectMeta{Name: "admin", Namespace: testNS, UID: "restored-uid", Annotations: backup.Annotations}, Spec: backup.Spec,
	}
	if err := e.c.Create(e.ctx, restored); err != nil {
		t.Fatal(err)
	}
	restored.Status = backup.Status
	if err := e.c.Status().Update(e.ctx, restored); err != nil {
		t.Fatal(err)
	}
	e.restart(namesAdmin, "")
	e.wantRoles("after a restored backup", "admin", "")
}

// TestRoleTakenAwayGivesNoWayIn: while the file names the first administrator,
// a replica of v0.1.0-rc.5 gives them both roles whatever became of the
// bindings. So a user-admin who may not grant admin does not get into the
// account by taking that role away first.
func TestRoleTakenAwayGivesNoWayIn(t *testing.T) {
	const others = `roleBindings:
  - {name: managers, role: user-admin, namespaces: ["*"], subjects: [{kind: User, name: mallory}, {kind: User, name: root}]}
  - {name: admins, role: admin, namespaces: ["*"], subjects: [{kind: User, name: root}]}
`
	e := newEnv(t, authYAML(namesAdmin, others))
	e.addUser("admin", userSpec{createdBy: CreatedByMeshi})
	e.syncBootstrap()
	e.wantRoles("before", "admin", bothRoles)
	if err := e.c.Delete(e.ctx, e.roleBindings()[adminRole]); err != nil {
		t.Fatal(err)
	}
	e.syncBootstrap()
	e.wantRoles("after the deletion", "admin", "user-admin")
	reset := func(by string) error {
		in := ResetInput{Caller: e.manager(by), Name: "admin", Reason: "lost phone", Origin: origin}
		_, err := e.svc.ResetPassword(e.ctx, in)
		if _, mfa := e.svc.ResetMFA(e.ctx, in); (mfa == nil) != (err == nil) {
			t.Errorf("%s: the password %v, the second factor %v", by, err, mfa)
		}
		return err
	}
	wantAuthError(t, reset("mallory"), http.StatusForbidden, authz.CodeEscalation)
	if err := reset("root"); err != nil {
		t.Errorf("whoever holds both roles: %v", err)
	}
	// Without the name in the file the user is one like all others.
	e.restart(namesNobody, others)
	if err := reset("mallory"); err != nil {
		t.Errorf("without the name: %v", err)
	}
}

// TestAdministratorOfAnOlderMeshi: whoever an older meshi made from the
// settings has their rights by the name in the file. They keep them after the
// update, also when the file changes later.
func TestAdministratorOfAnOlderMeshi(t *testing.T) {
	older := func(yaml string) *testEnv {
		e := newEnv(t, authYAML(yaml, ""))
		e.addUser("admin", userSpec{createdBy: CreatedByMeshi})
		e.addUser("root", userSpec{createdBy: "user:admin"})
		return e
	}
	t.Run("the update, then another name", func(t *testing.T) {
		e := older(namesAdmin)
		e.syncBootstrap()
		e.wantRoles("after the update", "admin", bothRoles)
		for _, yaml := range []string{namesRoot, namesNobody} {
			e.restart(yaml, "")
			e.wantRoles("after another name", "admin", bothRoles)
			e.wantRoles("after another name", "root", "")
		}
	})
	t.Run("the name was taken out before", func(t *testing.T) {
		for _, yaml := range []string{namesNobody, namesRoot} {
			e := older(yaml)
			e.syncBootstrap()
			e.wantRoles("after the update", "admin", "")
			e.wantRoles("after the update", "root", "")
			e.wantBindings("after the update")
		}
	})
	t.Run("the name changes with the update", func(t *testing.T) {
		e := older(namesNobody)
		e.syncBootstrap()
		e.wantRoles("after both", "admin", "")
		// The way back: one start with the old name.
		e.restart(namesAdmin, "")
		e.wantRoles("with the old name", "admin", bothRoles)
		e.restart(namesNobody, "")
		e.wantRoles("after it", "admin", bothRoles)
	})
	t.Run("while local users are off", func(t *testing.T) {
		e := older(namesAdmin)
		if err := e.svc.SetConfig(mustConfig(t, header)); err != nil {
			t.Fatal(err)
		}
		e.syncBootstrap()
		e.wantBindings("while local users are off")
	})
}

// TestFirstAdministratorByReplicas: several replicas at once make the
// bindings once, and a late one does not bring back what was taken away
// meanwhile.
func TestFirstAdministratorByReplicas(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	e.addUser("admin", userSpec{createdBy: CreatedByMeshi})
	early := e.user("admin")
	var wg sync.WaitGroup
	for range 6 {
		a := authz.NewBindingAuthorizer(testNS, e.clock.Now)
		s := e.newService(a)
		wg.Go(func() {
			if err := s.SyncBootstrap(e.ctx); err != nil {
				t.Error(err)
			}
			p := authz.PrincipalOfUser(early)
			if !a.Snapshot().Grants(p, e.clock.Now()).Can(authz.AccessManage, authz.AllNamespaces) {
				if err := a.Sync(e.ctx, e.c); err != nil || !a.Snapshot().Grants(p, e.clock.Now()).Can(authz.AccessManage, authz.AllNamespaces) {
					t.Errorf("a replica gives the administrator nothing (%v)", err)
				}
			}
		})
	}
	wg.Wait()
	e.wantBindings("made by six replicas", adminRole, userAdminRole)
	// logged is what the audit log says of the bindings that are there.
	logged := func() int { return len(e.rec.Named(audit.BindingCreated)) - len(e.rec.Named(audit.BindingDeleted)) }
	if n := logged(); n != 2 {
		t.Errorf("the audit log has %d bindings", n)
	}
	mark := e.user("admin").Annotations[authv1alpha1.AnnotationFirstAdministrator]
	for name, rb := range e.roleBindings() {
		if !strings.Contains(mark, string(rb.UID)) {
			t.Errorf("the user is not marked with %s", name)
		}
	}

	// A replica that read the user before all that, and writes only now.
	e.syncBootstrap()
	if err := e.c.Delete(e.ctx, e.roleBindings()[adminRole]); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.giveBindings(e.ctx, early); !errors.Is(err, errBindingsGiven) {
		t.Errorf("the late replica: %v", err)
	}
	e.wantBindings("after the late replica", userAdminRole)
	if n := logged(); n != 2 {
		t.Errorf("the audit log has %d bindings after the late replica, beside the one somebody else deleted", n)
	}
}

// TestFirstAdministratorDeleted: the bindings go with the user, so that
// somebody made later under the same name has no rights.
func TestFirstAdministratorDeleted(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	e.addUser("olga", userSpec{external: true})
	e.syncBootstrap()
	// Olga shares one of the two by now.
	shared := e.roleBindings()[adminRole]
	shared.Spec.Subjects = append(shared.Spec.Subjects, authv1alpha1.Subject{Kind: authv1alpha1.SubjectUser, Name: "olga"})
	if err := e.c.Update(e.ctx, shared); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Delete(e.ctx, e.user("admin")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "admin"}}); err != nil {
		t.Fatal(err)
	}
	e.wantBindings("after the deletion", adminRole)
	if ev := e.rec.Named(audit.BindingDeleted); len(ev) != 1 || ev[0].Target.Name != userAdminRole || ev[0].Actor != audit.SystemActor("bootstrap") {
		t.Errorf("the audit log says %+v", ev)
	}
	if err := e.authz.Sync(e.ctx, e.c); err != nil {
		t.Fatal(err)
	}
	e.addUser("admin", userSpec{createdBy: "user:olga"})
	if got := e.roles("admin", "admin-uid"); strings.Contains(got, "user-admin") {
		t.Errorf("a new user of that name has %q", got)
	}

	// Alone, the administrator leaves a fresh installation behind, and the
	// next start makes one again.
	e = newEnv(t, authYAML(namesAdmin, ""))
	e.syncBootstrap()
	first := e.user("admin").UID
	if err := e.c.Delete(e.ctx, e.user("admin")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: "admin"}}); err != nil {
		t.Fatal(err)
	}
	e.restart(namesAdmin, "")
	if again := e.user("admin").UID; again == first {
		t.Error("the user is the same")
	}
	e.wantRoles("made again", "admin", bothRoles)
	e.wantBindings("made again", adminRole, userAdminRole)
}

// TestAdministratorBindingNamesTaken: a binding that somebody else made, or
// that is in auth.yaml, under the name of meshi's own stays as it is.
func TestAdministratorBindingNamesTaken(t *testing.T) {
	// The reserved name gives a viewer something, which is no obstacle to a
	// fresh installation.
	reserved := "roleBindings:\n  - {name: " + adminRole + ", role: viewer, namespaces: [\"*\"], subjects: [{kind: User, name: victor}]}\n"
	e := newEnv(t, authYAML(namesAdmin, reserved))
	foreign := &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: userAdminRole, Namespace: testNS},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role: "viewer", Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{{Kind: authv1alpha1.SubjectUser, Name: "victor"}},
		},
	}
	if err := e.c.Create(e.ctx, foreign); err != nil {
		t.Fatal(err)
	}
	e.syncBootstrap()
	e.wantRoles("with other names", "admin", bothRoles)
	if n := len(e.roleBindings()); n != 3 {
		t.Errorf("%d role bindings", n)
	}
	if got := e.roleBindings()[userAdminRole]; got.Spec.Role != "viewer" || got.Annotations != nil {
		t.Errorf("somebody's binding is %+v", got)
	}
	e.restart(namesNobody, reserved)
	e.wantRoles("later", "admin", bothRoles)
}

// TestBootstrapperWaitsForBindings: after the first check a replica looks
// again soon, and not only after BootstrapInterval, so that the rights by the
// name in the file end quickly.
func TestBootstrapperWaitsForBindings(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	waits, err := e.svc.syncBootstrap(e.ctx)
	if err != nil || waits != waitsForBindings {
		t.Fatalf("waits %v, %v", waits, err)
	}
	if err := e.authz.Sync(e.ctx, e.c); err != nil {
		t.Fatal(err)
	}
	if waits, err = e.svc.syncBootstrap(e.ctx); err != nil || waits != waitsForNothing {
		t.Errorf("after the authorizer has them: waits %v, %v", waits, err)
	}
	if bindingsInterval >= BootstrapInterval || bindingsInterval < time.Second {
		t.Errorf("the check is every %s", bindingsInterval)
	}
}

// failing refuses one kind of write.
type failing struct {
	client.Client
	err error
}

func (f failing) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if rb, ok := obj.(*authv1alpha1.MeshiRoleBinding); ok && rb.Name == adminRole {
		return f.err
	}
	return f.Client.Create(ctx, obj, opts...)
}

// TestAdministratorBindingsCannotBeWritten: nobody is locked out while a
// binding cannot be made, and the next check goes on where this one ended.
func TestAdministratorBindingsCannotBeWritten(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	good := e.svc.client
	e.svc.client = failing{Client: good, err: errors.New("the store is full")}
	if err := e.svc.SyncBootstrap(e.ctx); err == nil || !strings.Contains(err.Error(), "the store is full") {
		t.Errorf("the check says %v", err)
	}
	e.wantRoles("without its bindings", "admin", bothRoles)
	e.svc.client = good
	e.syncBootstrap()
	e.wantBindings("after the second try", adminRole, userAdminRole)
	e.wantRoles("after the second try", "admin", bothRoles)
	if n := len(e.rec.Named(audit.BindingCreated)); n != 2 {
		t.Errorf("%d bindings in the audit log", n)
	}
}
