// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/secrets"
)

// killed is a meshi that is killed after some writes: every later one fails,
// also those with which it would clean up.
type killed struct{ left int }

var errKilled = errors.New("meshi was killed")

func (k *killed) write() error {
	if k.left--; k.left < 0 {
		return errKilled
	}
	return nil
}

type killedClient struct {
	client.Client
	*killed
}

func (c killedClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if err := c.write(); err != nil {
		return err
	}
	return c.Client.Create(ctx, obj, opts...)
}

func (c killedClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if err := c.write(); err != nil {
		return err
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func (c killedClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	if err := c.write(); err != nil {
		return err
	}
	return c.Client.Delete(ctx, obj, opts...)
}

func (c killedClient) Status() client.SubResourceWriter {
	return killedStatus{c.Client.Status(), c.killed}
}

type killedStatus struct {
	client.SubResourceWriter
	*killed
}

func (c killedStatus) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	if err := c.write(); err != nil {
		return err
	}
	return c.SubResourceWriter.Update(ctx, obj, opts...)
}

type killedStore struct {
	secrets.Store
	*killed
}

func (s killedStore) Create(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner) (secrets.Meta, error) {
	if err := s.write(); err != nil {
		return secrets.Meta{}, err
	}
	return s.Store.Create(ctx, ref, data, owner)
}

func (s killedStore) Update(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner, version string) (secrets.Meta, error) {
	if err := s.write(); err != nil {
		return secrets.Meta{}, err
	}
	return s.Store.Update(ctx, ref, data, owner, version)
}

// startKilled is a first start of meshi that ends after so many writes.
func (e *testEnv) startKilled(writes int) error {
	k := &killed{left: writes}
	s := e.newService(e.authz)
	s.client, s.store = killedClient{e.c, k}, killedStore{e.store, k}
	return s.SyncBootstrap(e.ctx)
}

// reconcile runs the controller of the credentials once for the user.
func (e *testEnv) reconcile(name string) {
	e.t.Helper()
	if _, err := e.svc.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNS, Name: name}}); err != nil {
		e.t.Fatal(err)
	}
}

// signsInFirst signs in with the one-time password as meshi user
// initial-password prints it.
func (e *testEnv) signsInFirst(name string) {
	e.t.Helper()
	p, err := e.svc.InitialPassword(e.ctx)
	if err != nil {
		e.t.Fatalf("no one-time password: %v", err)
	}
	e.secret(p.Password)
	if p.Username != name {
		e.t.Errorf("the one-time password is that of %s", p.Username)
	}
	e.login(&testUser{name: name, uid: e.user(name).UID, password: p.Password})
	if err := e.authz.Sync(e.ctx, e.c); err != nil {
		e.t.Fatal(err)
	}
	e.wantRoles("signed in", name, bothRoles)
	e.wantBindings("signed in", adminRole, userAdminRole)
}

// TestKilledWhileItMakesTheAdministrator: whenever the first start ends, the
// next one ends with a first administrator who can sign in, and has their
// rights once.
func TestKilledWhileItMakesTheAdministrator(t *testing.T) {
	whole := false
	for writes := 0; !whole; writes++ {
		if writes > 20 {
			t.Fatal("no first start comes to its end")
		}
		e := newEnv(t, authYAML(namesAdmin, ""))
		err := e.startKilled(writes)
		if whole = err == nil; !whole && !errors.Is(err, errKilled) {
			t.Fatalf("after %d writes: %v", writes, err)
		}
		e.svc = e.newService(e.authz)
		e.svc.alone = true
		for range 3 { // the user goes, and comes anew
			e.syncBootstrap()
			e.reconcile("admin")
		}
		if u := e.user("admin"); u.Annotations[authv1alpha1.AnnotationUnfinished] != "" || unfinished(u) {
			t.Errorf("after %d writes: the user is still marked as unfinished", writes)
		}
		e.signsInFirst("admin")
	}
}

// TestAnotherReplicaMakesTheAdministrator: a replica leaves alone what another
// one is about to finish, and tells nobody meanwhile that there is no
// administrator. When the other one is gone, it makes the user itself.
func TestAnotherReplicaMakesTheAdministrator(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	if err := e.startKilled(2); !errors.Is(err, errKilled) {
		t.Fatal(err)
	}
	first := e.user("admin").UID
	sync := func() waiting {
		t.Helper()
		waits, err := e.svc.syncBootstrap(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return waits
	}
	for range 3 {
		if waits := sync(); waits != waitsForUser || !e.user("admin").DeletionTimestamp.IsZero() {
			t.Fatalf("waits for %d, and the user is deleted at %v", waits, e.user("admin").DeletionTimestamp)
		}
		if e.givesAdministrator("admin") {
			t.Error("the unfinished user has rights")
		}
		e.clock.Add(unfinishedWait/3 - time.Second)
	}
	if _, err := e.svc.InitialPassword(e.ctx); err == nil || !strings.Contains(err.Error(), "meshi has not made admin") {
		t.Errorf("the command for the one-time password: %v", err)
	}
	// Whatever somebody does to the user now would go with them.
	if _, err := e.svc.OperatorReset(e.ctx, OperatorChange{Name: "admin", Reason: "no password"}, false); !apiConflict(err) {
		t.Errorf("a reset: %v", err)
	}
	e.clock.Add(time.Minute)
	if waits := sync(); waits != waitsForUser {
		t.Errorf("waits for %d", waits)
	}
	e.reconcile("admin")
	e.syncBootstrap()
	if e.user("admin").UID == first {
		t.Error("the user is still the one nobody can sign in as")
	}
	if n := len(e.rec.Named(audit.BootstrapCreated)); n != 1 {
		t.Errorf("the audit log has %d first administrators", n)
	}
	e.signsInFirst("admin")
}

// TestAnotherReplicaIsFirst: of two replicas that find no first administrator in
// the same moment, the one that comes second waits for the user of the first, and
// does not say before that it has looked.
func TestAnotherReplicaIsFirst(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	e.svc.client = overtaken{Client: e.c, first: func() {
		if err := e.startKilled(100); err != nil {
			t.Error(err)
		}
	}}
	if waits, err := e.svc.syncBootstrap(e.ctx); err != nil || waits != waitsForUser {
		t.Errorf("waits for %d (%v)", waits, err)
	}
	if waits, err := e.svc.syncBootstrap(e.ctx); err != nil || waits == waitsForUser {
		t.Errorf("then waits for %d (%v)", waits, err)
	}
	if n := len(e.rec.Named(audit.BootstrapCreated)); n != 1 {
		t.Errorf("the audit log has %d first administrators", n)
	}
	e.signsInFirst("admin")
}

// overtaken has another replica make the user right before it does.
type overtaken struct {
	client.Client
	first func()
}

func (c overtaken) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if _, ok := obj.(*authv1alpha1.MeshiUser); ok {
		c.first()
	}
	return c.Client.Create(ctx, obj, opts...)
}

func apiConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "has not finished")
}

// givesAdministrator says whether anybody signed in as name could manage
// access.
func (e *testEnv) givesAdministrator(name string) bool { return e.roles(name, e.user(name).UID) != "" }

// TestMeshiStopsWhileItMakesTheAdministrator: told to stop in the middle, as
// with Ctrl-C, meshi writes the rest first.
func TestMeshiStopsWhileItMakesTheAdministrator(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	ctx, cancel := context.WithCancel(e.ctx)
	e.svc.client = stopping{Client: e.c, stop: cancel}
	_ = e.svc.SyncBootstrap(ctx)
	if ctx.Err() == nil {
		t.Fatal("nobody told it to stop")
	}
	if unfinished(e.user("admin")) {
		t.Error("the user is unfinished")
	}
	e.svc = e.newService(e.authz)
	e.syncBootstrap()
	e.signsInFirst("admin")
}

// stopping calls stop once a user is made, and refuses every write with a
// context that has ended, as a real client does.
type stopping struct {
	client.Client
	stop func()
}

func (s stopping) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err := s.Client.Create(ctx, obj, opts...)
	if _, ok := obj.(*authv1alpha1.MeshiUser); ok {
		s.stop()
	}
	return err
}

func (s stopping) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.Client.Patch(ctx, obj, patch, opts...)
}

func (s stopping) Status() client.SubResourceWriter {
	return stoppingStatus{s.Client.Status()}
}

type stoppingStatus struct{ client.SubResourceWriter }

func (s stoppingStatus) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.SubResourceWriter.Update(ctx, obj, opts...)
}

// TestUnfinishedOfAnotherName: one who was left half made under the name that
// auth.yaml had before does not keep the first administrator from being made.
func TestUnfinishedOfAnotherName(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	if err := e.startKilled(1); !errors.Is(err, errKilled) {
		t.Fatal(err)
	}
	e.restart(namesRoot, "")
	e.signsInFirst("root")
}

// TestFinishedMarkLeftOver: a user who has a password of their own stays,
// whatever annotation is on them.
func TestFinishedMarkLeftOver(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	e.syncBootstrap()
	e.signsInFirst("admin")
	u := e.user("admin")
	u.Annotations[authv1alpha1.AnnotationUnfinished] = ""
	if err := e.c.Update(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	e.svc.alone = true
	e.syncBootstrap()
	if now := e.user("admin"); now.UID != u.UID || !now.DeletionTimestamp.IsZero() {
		t.Fatal("the user is gone")
	}
	if _, ok := e.user("admin").Annotations[authv1alpha1.AnnotationUnfinished]; ok {
		t.Error("the annotation stays")
	}
}

// TestBuiltInSettingsInMessages: where there is no auth.yaml, nobody is told
// to look at a setting of it.
func TestBuiltInSettingsInMessages(t *testing.T) {
	e := newEnv(t, authYAML(namesAdmin, ""))
	e.addUser("alice", userSpec{createdBy: CreatedByMeshi})
	e.restart(namesAlice, "") // which gives alice their role for good
	before := len(e.logs.String())
	e.withoutFile()
	_, err := e.svc.InitialPassword(e.ctx)
	text := e.logs.String()[before:]
	if err == nil {
		t.Fatal("there is a one-time password")
	}
	for _, s := range []string{text, err.Error()} {
		if strings.Contains(s, "local.") || strings.Contains(s, "auth.yaml") {
			t.Errorf("it says %s", s)
		}
	}
	if !strings.Contains(text, "names a first administrator, but this is not a fresh installation") {
		t.Errorf("the log says %s", text)
	}
}

const namesAlice = "bootstrap: {username: alice}\nmfa: {required: false}"

// withoutFile is a start of meshi without an auth.yaml, with the settings that
// it has built in.
func (e *testEnv) withoutFile() {
	e.t.Helper()
	e.cfg = mustConfig(e.t, authYAML(namesAdmin, ""))
	e.cfg.BuiltIn = true
	e.authz = authz.NewBindingAuthorizer(testNS, e.clock.Now)
	e.authz.SetConfiguration(e.cfg.Bindings(), e.cfg.ProviderRules())
	e.svc = e.newService(e.authz)
	e.syncBootstrap()
}

// TestLostAccess: an older meshi gave its first administrator the role through
// auth.yaml alone. Who starts this one without that file learns that nobody can
// manage access and what to do, and that helps.
func TestLostAccess(t *testing.T) {
	lost := func(e *testEnv) bool {
		t.Helper()
		before := len(e.logs.String())
		e.withoutFile()
		text, err := e.svc.LostAccess(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if logged := strings.Contains(e.logs.String()[before:], "No user here can manage access"); logged != (text != "") {
			t.Errorf("the command says %q, and the log\n%s", text, e.logs.String()[before:])
		}
		if text != "" && (!strings.Contains(text, "start this version once with it (--auth-config, and no --sign-in)") || !strings.Contains(text, "local.bootstrap.username")) {
			t.Errorf("it says %q", text)
		}
		return text != ""
	}
	for name, others := range map[string]func(e *testEnv){
		"alone":               func(*testEnv) {},
		"beside a user admin": func(e *testEnv) { e.addUser("admin", userSpec{createdBy: "user:alice"}) },
		"with a provider":     func(e *testEnv) { e.addUser("corp-4711", userSpec{external: true}) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, authYAML(namesAlice, ""))
			e.addUser("alice", userSpec{createdBy: CreatedByMeshi})
			others(e)
			if !lost(e) {
				t.Error("nobody says that no user can manage access")
			}
			e.restart(namesAlice, "")
			if lost(e) {
				t.Error("one start with the file does not help")
			}
			e.wantRoles("after it", "alice", bothRoles)
		})
	}
	t.Run("a new installation", func(t *testing.T) {
		e := newEnv(t, authYAML(namesAdmin, ""))
		e.cfg.BuiltIn = true
		e.svc = e.newService(e.authz)
		if text, err := e.svc.LostAccess(e.ctx); err != nil || text != "" {
			t.Errorf("before there is a user: %q (%v)", text, err)
		}
		if lost(e) {
			t.Error("the first administrator cannot manage access")
		}
	})
	t.Run("an auth.yaml", func(t *testing.T) {
		e := newEnv(t, authYAML(namesNobody, ""))
		e.addUser("alice", userSpec{})
		if text, err := e.svc.LostAccess(e.ctx); err != nil || text != "" {
			t.Errorf("it says %q (%v)", text, err)
		}
	})
}
