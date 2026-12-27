// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
)

const systemNS = "meshi-system"

var t0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// fakeClock is a clock tests move by hand.
type fakeClock struct{ ns atomic.Int64 }

func newFakeClock(t time.Time) *fakeClock {
	c := &fakeClock{}
	c.ns.Store(t.UnixNano())
	return c
}

func (c *fakeClock) Now() time.Time  { return time.Unix(0, c.ns.Load()).UTC() }
func (c *fakeClock) Set(t time.Time) { c.ns.Store(t.UnixNano()) }

func subject(kind authv1alpha1.SubjectKind, provider, name string) authv1alpha1.Subject {
	return authv1alpha1.Subject{Kind: kind, Provider: provider, Name: name}
}

func userSubject(name string) authv1alpha1.Subject {
	return subject(authv1alpha1.SubjectUser, "", name)
}

func mrb(name string, role Role, namespaces []string, subjects ...authv1alpha1.Subject) *authv1alpha1.MeshiRoleBinding {
	return &authv1alpha1.MeshiRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: systemNS, ResourceVersion: "1"},
		Spec: authv1alpha1.MeshiRoleBindingSpec{
			Role:       string(role),
			Namespaces: namespaces,
			Subjects:   subjects,
		},
	}
}

func localUser(name string) *Principal {
	return &Principal{Name: UserName(name), Kind: KindUser, User: name, UserUID: types.UID("uid-" + name), Method: MethodLocal}
}

// TestRolePermissionNamespaceTable: every role, given in one namespace
// and in all, against every permission in that namespace, another one
// and all of them.
func TestRolePermissionNamespaceTable(t *testing.T) {
	for _, d := range Roles() {
		for _, given := range [][]string{{"team-a"}, {AllNamespaces}} {
			if d.AllNamespacesOnly && !slices.Equal(given, []string{AllNamespaces}) {
				continue
			}
			a := NewBindingAuthorizer(systemNS, nil)
			a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*mrb("b", d.Name, given, userSubject("u"))})
			p := localUser("u")
			p.SetGrants(a.Grants(p))
			for _, perm := range Permissions {
				for _, ns := range []string{"team-a", "team-b", AllNamespaces} {
					want := d.Name.Has(perm) && (given[0] == AllNamespaces || ns == "team-a")
					if got := p.Can(perm, ns); got != want {
						t.Errorf("%s in %v: Can(%s, %s) = %v, want %v", d.Name, given, perm, ns, got, want)
					}
				}
				all, names := p.Namespaces(perm)
				switch {
				case !d.Name.Has(perm):
					if all || names != nil {
						t.Errorf("%s in %v: Namespaces(%s) = %v %v", d.Name, given, perm, all, names)
					}
				case given[0] == AllNamespaces:
					if !all {
						t.Errorf("%s in %v: Namespaces(%s) not all", d.Name, given, perm)
					}
				default:
					if all || !slices.Equal(names, []string{"team-a"}) {
						t.Errorf("%s in %v: Namespaces(%s) = %v %v", d.Name, given, perm, all, names)
					}
				}
			}
		}
	}
}

func TestGrantsMerged(t *testing.T) {
	a := NewBindingAuthorizer(systemNS, nil)
	a.SetConfiguration([]Binding{{
		Name: "platform", Role: RoleViewer, Namespaces: []string{"team-c"},
		Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectGroup, "corp", "platform")},
	}}, nil)
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{
		*mrb("team-a-ops", RoleOperator, []string{"team-a"}, userSubject("alice")),
		*mrb("viewers", RoleViewer, []string{"team-b", "team-a"}, subject(authv1alpha1.SubjectSubject, "corp", "s-1")),
		*mrb("all-viewers", RoleViewer, []string{AllNamespaces}, userSubject("bob")),
	})
	alice := &Principal{Kind: KindUser, User: "alice", Provider: "corp", Subject: "s-1", Groups: []string{"platform"}}
	want := Grants{Roles: []RoleGrant{
		{Role: RoleViewer, Namespaces: []string{"team-a", "team-b", "team-c"}, Bindings: []string{"platform", "viewers"}},
		{Role: RoleOperator, Namespaces: []string{"team-a"}, Bindings: []string{"team-a-ops"}},
	}}
	if got := a.Grants(alice); !reflect.DeepEqual(got, want) {
		t.Errorf("Grants = %+v\nwant %+v", got, want)
	}
	if got := a.Grants(&Principal{Kind: KindUser, User: "bob"}); !reflect.DeepEqual(got.Roles, []RoleGrant{{Role: RoleViewer, Namespaces: []string{"*"}, Bindings: []string{"all-viewers"}}}) {
		t.Errorf("bob = %+v", got)
	}
	if got := a.Grants(&Principal{Kind: KindUser, User: "carol"}); got.Roles != nil {
		t.Errorf("carol, named by nothing, holds %+v", got)
	}
	if got := a.Snapshot().Matching(alice, t0); len(got) != 3 || got[0].Name != "platform" || got[0].Source != SourceConfiguration {
		t.Errorf("Matching = %+v", got)
	}
}

func TestTokenAndOtherPrincipals(t *testing.T) {
	a := NewBindingAuthorizer(systemNS, nil)
	// A binding naming "admin" as a user does not reach the token.
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*mrb("x", RoleUserAdmin, []string{AllNamespaces}, userSubject("admin"))})
	for _, tc := range []struct {
		p    *Principal
		want Grants
	}{
		{NewTokenPrincipal(RoleAdmin), FixedGrants(RoleAdmin)},
		{NewTokenPrincipal(RoleViewer), FixedGrants(RoleViewer)},
		{NewTokenPrincipal(RoleUserAdmin), Grants{}},
		{NewTokenPrincipal(RoleOperator), Grants{}},
		{&Principal{Kind: KindProxy, Name: ProxyName("admin"), User: "admin"}, Grants{}},
		{&Principal{Kind: KindAnonymous, Name: NameAnonymous}, Grants{}},
		{nil, Grants{}},
	} {
		if got := a.Grants(tc.p); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%+v: %+v, want %+v", tc.p, got, tc.want)
		}
	}
	tok := NewTokenPrincipal(RoleAdmin)
	tok.SetGrants(a.Grants(tok))
	if tok.Can(AccessRead, "") || tok.Can(AccessManage, "") {
		t.Error("the admin token holds an access permission")
	}
}

func TestExpiry(t *testing.T) {
	clock := newFakeClock(t0)
	a := NewBindingAuthorizer(systemNS, clock.Now)
	b := mrb("temp", RoleAdmin, []string{"team-a"}, userSubject("alice"))
	b.Spec.ExpiresAt = &metav1.Time{Time: t0.Add(time.Hour)}
	past := mrb("old", RoleViewer, []string{"team-b"}, userSubject("alice"))
	past.Spec.ExpiresAt = &metav1.Time{Time: t0.Add(-time.Second)}
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*b, *past})
	alice := localUser("alice")
	if g := a.Grants(alice); !g.Can(HostsDelete, "team-a") || g.Can(InventoryRead, "team-b") {
		t.Errorf("before expiry: %+v", g)
	}
	clock.Set(t0.Add(time.Hour)) // expiresAt itself is past
	if g := a.Grants(alice); g.Roles != nil {
		t.Errorf("at expiry: %+v", g)
	}
	// An expired binding is still listed.
	if bs := a.Snapshot().Bindings(); len(bs) != 2 || !bs[1].Expired(clock.Now()) {
		t.Errorf("bindings = %+v", bs)
	}
	// And it still names its user: it may be renewed.
	if s := a.Snapshot(); !s.NamesUser("alice") || s.NamesUser("bob") {
		t.Errorf("NamesUser(alice) = %v, NamesUser(bob) = %v", s.NamesUser("alice"), s.NamesUser("bob"))
	}
}

func TestSubjectMatching(t *testing.T) {
	rules := map[string]ProviderRules{"github": {GroupsIgnoreCase: true}, "corp": {}}
	s := NewSnapshot([]Binding{
		{Name: "gh", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectGroup, "github", "Example/Platform")}},
		{Name: "corp-group", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectGroup, "corp", "Admins")}},
		{Name: "email", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectEmail, "google", "Alice@Example.com")}},
		{Name: "subject", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectSubject, "corp", "tid-1/oid-1")}},
		{Name: "nfkc", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectGroup, "corp", "ｐｌａｔｆｏｒｍ")}},
		{Name: "admin-subject", Role: RoleAdmin, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectSubject, "corp", "admin")}},
		{Name: "fullwidth-subject", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{subject(authv1alpha1.SubjectSubject, "corp", "ａｄｍｉｎ")}},
		{Name: "user", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{userSubject("alice")}},
	}, rules)
	for _, tc := range []struct {
		name string
		p    *Principal
		want []string
	}{
		{"github groups without case", &Principal{Kind: KindUser, Provider: "github", Groups: []string{"example/platform"}}, []string{"gh"}},
		{"github groups other provider", &Principal{Kind: KindUser, Provider: "gitlab", Groups: []string{"Example/Platform"}}, nil},
		{"other groups with case", &Principal{Kind: KindUser, Provider: "corp", Groups: []string{"admins"}}, nil},
		{"other groups exact", &Principal{Kind: KindUser, Provider: "corp", Groups: []string{"Admins"}}, []string{"corp-group"}},
		{"group NFKC", &Principal{Kind: KindUser, Provider: "corp", Groups: []string{"platform"}}, []string{"nfkc"}},
		{"email without case", &Principal{Kind: KindUser, Provider: "google", Email: "alice@EXAMPLE.com"}, []string{"email"}},
		{"email NFKC", &Principal{Kind: KindUser, Provider: "google", Email: "ａlice@example.com"}, []string{"email"}},
		{"unverified email (empty)", &Principal{Kind: KindUser, Provider: "google"}, nil},
		{"email of another provider", &Principal{Kind: KindUser, Provider: "corp", Email: "alice@example.com"}, nil},
		{"subject", &Principal{Kind: KindUser, Provider: "corp", Subject: "tid-1/oid-1"}, []string{"subject"}},
		{"subject is exact", &Principal{Kind: KindUser, Provider: "corp", Subject: "TID-1/oid-1"}, nil},
		{"subject of another provider", &Principal{Kind: KindUser, Provider: "github", Subject: "tid-1/oid-1"}, nil},
		// A subject is opaque: no NFKC, so a person who may choose their
		// subject cannot take another's by writing it in fullwidth.
		{"subject not NFKC", &Principal{Kind: KindUser, Provider: "corp", Subject: "ａｄｍｉｎ"}, []string{"fullwidth-subject"}},
		{"subject not NFKC, ASCII", &Principal{Kind: KindUser, Provider: "corp", Subject: "admin"}, []string{"admin-subject"}},
		{"user by name", &Principal{Kind: KindUser, User: "alice"}, []string{"user"}},
		{"user of another kind", &Principal{Kind: KindProxy, User: "alice"}, nil},
		{"a provider user before the MeshiUser exists", &Principal{Kind: KindUser, Provider: "corp", Subject: "tid-1/oid-1", Groups: []string{"Admins"}}, []string{"corp-group", "subject"}},
	} {
		var got []string
		for _, b := range s.Matching(tc.p, t0) {
			got = append(got, b.Name)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
		// The index and Matches agree.
		for _, b := range s.Bindings() {
			if s.Matches(&b, tc.p) != slices.Contains(tc.want, b.Name) {
				t.Errorf("%s: Matches(%s) disagrees with Matching", tc.name, b.Name)
			}
		}
	}
}

// TestUserAdminNamespaceList: a user-admin binding with a namespace list,
// which the CRD and the API refuse, gives nothing.
func TestUserAdminNamespaceList(t *testing.T) {
	s := NewSnapshot([]Binding{{Name: "x", Role: RoleUserAdmin, Namespaces: []string{"team-a"}, Subjects: []authv1alpha1.Subject{userSubject("alice")}}}, nil)
	if g := s.Grants(localUser("alice"), t0); g.Roles != nil {
		t.Errorf("grants = %+v", g)
	}
	if s.AnyBindingGives(AccessManage, t0) {
		t.Error("AnyBindingGives counts it")
	}
}

func TestBootstrap(t *testing.T) {
	a := NewBindingAuthorizer(systemNS, nil)
	a.SetBootstrap("alice", "uid-1")
	first := &Principal{Kind: KindUser, User: "alice", UserUID: "uid-1"}
	g := a.Grants(first)
	if !g.Can(AccessManage, "") || !g.Can(HostsDelete, "team-a") || len(g.Roles) != 2 || g.Roles[0].Bindings[0] != BootstrapBindingName {
		t.Errorf("bootstrap user holds %+v", g)
	}
	// A user of the same name made again, or by someone else.
	if g := a.Grants(&Principal{Kind: KindUser, User: "alice", UserUID: "uid-2"}); g.Roles != nil {
		t.Errorf("another alice holds %+v", g)
	}
	if !a.Snapshot().Reserved(BootstrapBindingName) || len(a.Snapshot().Configuration(BootstrapBindingName)) != 2 {
		t.Error("bootstrap bindings not listed as configuration")
	}
	if a.Snapshot().AnyBindingGives(AccessManage, t0) {
		t.Error("the bootstrap binding counts as another binding")
	}
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*mrb("admins", RoleUserAdmin, []string{AllNamespaces}, userSubject("bob"))})
	if !a.Snapshot().AnyBindingGives(AccessManage, t0) {
		t.Error("a user-admin binding is not seen")
	}
	a.SetBootstrap("alice", "")
	if g := a.Grants(first); g.Roles != nil {
		t.Errorf("after the value is removed: %+v", g)
	}
	// The name stays reserved.
	if !a.Snapshot().Reserved(BootstrapBindingName) {
		t.Error("bootstrap is not reserved")
	}
}

func TestConfigurationAndObjects(t *testing.T) {
	a := NewBindingAuthorizer(systemNS, nil)
	a.SetConfiguration([]Binding{{Name: "platform-admins", Role: RoleAdmin, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{userSubject("alice")}, Source: SourceRoleBinding}}, nil)
	other := mrb("elsewhere", RoleAdmin, []string{"*"}, userSubject("bob"))
	other.Namespace = "team-a"
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*mrb("b2", RoleViewer, []string{"*"}, userSubject("bob")), *mrb("a1", RoleViewer, []string{"*"}, userSubject("bob")), *other})
	bs := a.Snapshot().Bindings()
	var names []string
	for _, b := range bs {
		names = append(names, b.Name+"/"+b.Source)
	}
	if !slices.Equal(names, []string{"platform-admins/configuration", "a1/rolebinding", "b2/rolebinding"}) {
		t.Errorf("bindings = %v", names)
	}
	if !a.Snapshot().Reserved("platform-admins") || a.Snapshot().Reserved("a1") {
		t.Error("Reserved is wrong")
	}
	a.UpsertRoleBinding(other) // another namespace: ignored
	if g := a.Grants(&Principal{Kind: KindUser, User: "bob"}); g.Can(HostsDelete, "team-a") {
		t.Error("a binding outside meshi's namespace applies")
	}
	// Bindings returns copies.
	bs[0].Namespaces[0] = "team-z"
	if a.Snapshot().Bindings()[0].Namespaces[0] != "*" {
		t.Error("Bindings shares its slices")
	}
	if !slices.Equal(a.RoleBindingNames(), []string{"a1", "b2"}) {
		t.Errorf("RoleBindingNames = %v", a.RoleBindingNames())
	}
	// A binding's spec round-trips.
	exp := metav1.NewTime(t0)
	obj := mrb("x", RoleOperator, []string{"team-a"}, userSubject("alice"))
	obj.Spec.Description = "d"
	obj.Spec.ExpiresAt = &exp
	b := BindingFromObject(obj)
	if spec := b.Spec(); !reflect.DeepEqual(spec, obj.Spec) {
		t.Errorf("Spec = %+v, want %+v", spec, obj.Spec)
	}
}

func TestEventHandler(t *testing.T) {
	a := NewBindingAuthorizer(systemNS, nil)
	h := a.EventHandler()
	alice := localUser("alice")
	b := mrb("ops", RoleOperator, []string{"team-a"}, userSubject("alice"))
	h.OnAdd(b, true)
	if !a.Grants(alice).Can(HostsOperate, "team-a") {
		t.Fatal("added binding not applied")
	}
	changed := b.DeepCopy()
	changed.Spec.Role = string(RoleViewer)
	h.OnUpdate(b, changed)
	if g := a.Grants(alice); g.Can(HostsOperate, "team-a") || !g.Can(InventoryRead, "team-a") {
		t.Errorf("updated binding: %+v", g)
	}
	h.OnDelete(toolscache.DeletedFinalStateUnknown{Key: systemNS + "/ops", Obj: changed})
	if g := a.Grants(alice); g.Roles != nil {
		t.Errorf("after delete: %+v", g)
	}
	h.OnAdd("not a binding", false) // ignored
}

func TestSync(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	other := mrb("elsewhere", RoleAdmin, []string{"*"}, userSubject("alice"))
	other.Namespace = "team-a"
	other.ResourceVersion = ""
	mine := mrb("ops", RoleOperator, []string{"team-a"}, userSubject("alice"))
	mine.ResourceVersion = ""
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mine, other).Build()
	a := NewBindingAuthorizer(systemNS, nil)
	if err := a.Sync(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if g := a.Grants(localUser("alice")); !g.Can(HostsOperate, "team-a") || g.Can(HostsDelete, "team-a") {
		t.Errorf("after Sync: %+v", g)
	}
}

// TestGrantsFrom: grants from the bindings that are there now, whatever the
// authorizer was given; those of auth.yaml count as before, and it keeps what it
// had.
func TestGrantsFrom(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := authv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	object := func(b *authv1alpha1.MeshiRoleBinding) *authv1alpha1.MeshiRoleBinding {
		b.ResourceVersion = ""
		return b
	}
	elsewhere := object(mrb("elsewhere", RoleAdmin, []string{"*"}, userSubject("alice")))
	elsewhere.Namespace = "team-a"
	expired := object(mrb("expired", RoleAdmin, []string{"team-c"}, userSubject("alice")))
	expired.Spec.ExpiresAt = &metav1.Time{Time: t0.Add(-time.Minute)}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(object(mrb("now", RoleAdmin, []string{"team-b"}, userSubject("alice"))), elsewhere, expired).Build()
	a := NewBindingAuthorizer(systemNS, newFakeClock(t0).Now)
	a.SetConfiguration([]Binding{{Name: "readers", Role: RoleViewer, Namespaces: []string{"*"}, Subjects: []authv1alpha1.Subject{userSubject("alice")}, Source: SourceRoleBinding}}, nil)
	a.SetRoleBindings([]authv1alpha1.MeshiRoleBinding{*mrb("before", RoleAdmin, []string{"team-a"}, userSubject("alice"))})
	alice := localUser("alice")
	for range 2 {
		g, err := a.GrantsFrom(context.Background(), c, alice)
		if err != nil {
			t.Fatal(err)
		}
		if g.Can(HostsShell, "team-a") || !g.Can(HostsShell, "team-b") || g.Can(HostsShell, "team-c") || !g.Can(InventoryRead, "team-a") {
			t.Errorf("the grants are %+v", g)
		}
		if g := a.Grants(alice); !g.Can(HostsShell, "team-a") || g.Can(HostsShell, "team-b") {
			t.Errorf("the authorizer holds %+v", g)
		}
	}
	broken := interceptor.NewClient(c, interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
		return errors.New("no way to the API server")
	}})
	if g, err := a.GrantsFrom(context.Background(), broken, alice); err == nil || g.Can(InventoryRead, "team-a") {
		t.Errorf("without the bindings: %+v, %v", g, err)
	}
}

// TestConcurrentSwap: requests read the snapshot while bindings change
// (run with -race).
func TestConcurrentSwap(t *testing.T) {
	a := NewBindingAuthorizer(systemNS, nil)
	alice := localUser("alice")
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					g := a.Grants(alice)
					if len(g.Roles) > 1 {
						t.Error("more than one role")
						return
					}
				}
			}
		}()
	}
	for i := range 200 {
		a.UpsertRoleBinding(mrb("ops", RoleOperator, []string{fmt.Sprintf("team-%d", i)}, userSubject("alice")))
		if i%10 == 0 {
			a.SetConfiguration(nil, map[string]ProviderRules{"github": {GroupsIgnoreCase: true}})
		}
	}
	a.DeleteRoleBinding("ops")
	a.DeleteRoleBinding("ops")
	close(stop)
	wg.Wait()
	if g := a.Grants(alice); g.Roles != nil {
		t.Errorf("after delete: %+v", g)
	}
}
