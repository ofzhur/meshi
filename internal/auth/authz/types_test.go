// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestRoleTable(t *testing.T) {
	want := map[Role][]Permission{
		RoleViewer:    {InventoryRead},
		RoleOperator:  {InventoryRead, HostsOperate, HostsUpdate, AccountsSync, HostsInstall},
		RoleAdmin:     {InventoryRead, HostsOperate, HostsUpdate, AccountsSync, HostsInstall, HostsForce, HostsShell, HostsDelete, AccountsWrite},
		RoleUserAdmin: {AccessRead, AccessManage},
	}
	roles := Roles()
	if len(roles) != len(want) {
		t.Fatalf("%d roles, want %d", len(roles), len(want))
	}
	for _, d := range roles {
		if !slices.Equal(d.Permissions, want[d.Name]) {
			t.Errorf("%s: %v, want %v", d.Name, d.Permissions, want[d.Name])
		}
		if !d.Name.Valid() || !slices.Equal(d.Name.Permissions(), want[d.Name]) {
			t.Errorf("%s: Valid or Permissions disagree with Roles", d.Name)
		}
		if d.AllNamespacesOnly != (d.Name == RoleUserAdmin) || d.Name.AllNamespacesOnly() != d.AllNamespacesOnly {
			t.Errorf("%s: AllNamespacesOnly = %v", d.Name, d.AllNamespacesOnly)
		}
	}
	// No inventory role holds an access permission, and the user-admin
	// holds no inventory permission.
	for _, r := range []Role{RoleViewer, RoleOperator, RoleAdmin} {
		if r.Has(AccessRead) || r.Has(AccessManage) {
			t.Errorf("%s holds an access permission", r)
		}
	}
	if RoleUserAdmin.Has(InventoryRead) {
		t.Error("user-admin holds inventory.read")
	}
	// Roles returns a copy.
	roles[0].Permissions[0] = AccessManage
	if RoleViewer.Has(AccessManage) {
		t.Error("changing Roles' result changed the table")
	}
	if Role("owner").Valid() || Role("owner").Has(InventoryRead) || Role("owner").Permissions() != nil {
		t.Error("an unknown role holds something")
	}
	for _, p := range Permissions {
		if !p.Valid() {
			t.Errorf("%s is not Valid", p)
		}
	}
	if Public.Valid() || Authenticated.Valid() {
		t.Error("a route marker is a permission")
	}
}

func TestGrantsCan(t *testing.T) {
	g := Grants{Roles: []RoleGrant{
		{Role: RoleOperator, Namespaces: []string{"team-a"}, Bindings: []string{"team-a-operators"}},
		{Role: RoleViewer, Namespaces: []string{"team-b", "team-a"}, Bindings: []string{"viewers"}},
	}}
	for _, tc := range []struct {
		perm Permission
		ns   string
		want bool
	}{
		{InventoryRead, "team-a", true},
		{InventoryRead, "team-b", true},
		{InventoryRead, "team-c", false},
		{InventoryRead, "", false},
		{InventoryRead, AllNamespaces, false},
		{HostsOperate, "team-a", true},
		{HostsOperate, "team-b", false},
		{HostsForce, "team-a", false},
		{HostsShell, "team-a", false},
		{AccessRead, "", false},
		{Authenticated, "", true},
		{Public, "team-c", true},
	} {
		if got := g.Can(tc.perm, tc.ns); got != tc.want {
			t.Errorf("Can(%s, %q) = %v, want %v", tc.perm, tc.ns, got, tc.want)
		}
	}
	all, names := g.Namespaces(InventoryRead)
	if all || !slices.Equal(names, []string{"team-a", "team-b"}) {
		t.Errorf("Namespaces(inventory.read) = %v, %v", all, names)
	}
	if all, names := g.Namespaces(HostsDelete); all || names != nil {
		t.Errorf("Namespaces(hosts.delete) = %v, %v", all, names)
	}
	perms := g.Permissions()
	if !slices.Equal(perms["team-a"], []Permission{InventoryRead, HostsOperate, HostsUpdate, AccountsSync, HostsInstall}) ||
		!slices.Equal(perms["team-b"], []Permission{InventoryRead}) || len(perms) != 2 {
		t.Errorf("Permissions() = %v", perms)
	}
}

func TestGrantsAllNamespaces(t *testing.T) {
	g := Grants{Roles: []RoleGrant{
		{Role: RoleAdmin, Namespaces: []string{AllNamespaces}},
		{Role: RoleUserAdmin, Namespaces: []string{AllNamespaces}},
	}}
	for _, p := range Permissions {
		for _, ns := range []string{"", AllNamespaces, "team-a"} {
			if !g.Can(p, ns) {
				t.Errorf("Can(%s, %q) = false with admin and user-admin in all namespaces", p, ns)
			}
		}
	}
	if all, _ := g.Namespaces(HostsOperate); !all {
		t.Error("Namespaces(hosts.operate) is not all")
	}
	if perms := g.Permissions(); len(perms) != 1 || !slices.Equal(perms[AllNamespaces], Permissions) {
		t.Errorf("Permissions() = %v", perms)
	}

	// user-admin given for a namespace list (refused by the CRD and the
	// configuration) grants nothing.
	bad := Grants{Roles: []RoleGrant{{Role: RoleUserAdmin, Namespaces: []string{"team-a"}}}}
	if bad.Can(AccessManage, "team-a") || bad.Can(AccessManage, "") {
		t.Error("user-admin for a namespace list grants access.manage")
	}
	if all, names := bad.Namespaces(AccessRead); all || names != nil {
		t.Errorf("user-admin for a namespace list: Namespaces = %v, %v", all, names)
	}
}

func TestFixedGrants(t *testing.T) {
	admin := FixedGrants(RoleAdmin)
	viewer := FixedGrants(RoleViewer)
	if !admin.Can(AccountsWrite, "team-a") || !admin.Can(HostsForce, "") || admin.Can(AccessRead, "") || admin.Can(AccessManage, "") {
		t.Error("the admin token's grants are wrong")
	}
	if !viewer.Can(InventoryRead, "team-a") || viewer.Can(HostsOperate, "team-a") || viewer.Can(AccessRead, "") {
		t.Error("the viewer token's grants are wrong")
	}
	if (Grants{}).Can(InventoryRead, "team-a") {
		t.Error("the zero Grants hold something")
	}
}

func TestPrincipal(t *testing.T) {
	var none *Principal
	if none.Can(Authenticated, "") || none.Can(InventoryRead, "a") {
		t.Error("a nil principal holds something")
	}
	if all, names := none.Namespaces(InventoryRead); all || names != nil {
		t.Error("a nil principal has namespaces")
	}
	if len(none.Grants().Roles) != 0 {
		t.Error("a nil principal has grants")
	}

	p := NewTokenPrincipal(RoleViewer)
	if p.Name != "token:viewer" || p.Kind != KindToken || p.Method != MethodToken || p.TokenRole != RoleViewer {
		t.Errorf("NewTokenPrincipal = %+v", p)
	}
	if p.Can(InventoryRead, "a") {
		t.Error("a principal holds grants before SetGrants")
	}
	p.SetGrants(FixedGrants(p.TokenRole))
	if !p.Can(InventoryRead, "a") || p.Can(HostsOperate, "a") {
		t.Error("SetGrants did not take")
	}

	ctx := WithPrincipal(context.Background(), p)
	if got, ok := FromContext(ctx); !ok || got != p {
		t.Errorf("FromContext = %v, %v", got, ok)
	}
	if _, ok := FromContext(context.Background()); ok {
		t.Error("FromContext found a principal in an empty context")
	}
	if _, ok := FromContext(WithPrincipal(context.Background(), nil)); ok {
		t.Error("FromContext took a nil principal")
	}

	for got, want := range map[string]string{
		UserName("alice"):              "user:alice",
		TokenName(RoleAdmin):           "token:admin",
		ProxyName("alice@example.com"): "proxy:alice@example.com",
		NameAnonymous:                  "anonymous",
		string(MethodLocal):            "local",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestAuthenticatorAndAuthorizerFuncs(t *testing.T) {
	var authn Authenticator = AuthenticatorFunc(func(r *http.Request) (*Principal, error) {
		if r.Header.Get("Authorization") == "" {
			return nil, ErrNoCredentials
		}
		return NewTokenPrincipal(RoleAdmin), nil
	})
	var authz Authorizer = AuthorizerFunc(func(p *Principal) Grants {
		if p.Kind == KindToken {
			return FixedGrants(p.TokenRole)
		}
		return Grants{}
	})
	r := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	if _, err := authn.Authenticate(r); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("no credentials: %v", err)
	}
	r.Header.Set("Authorization", "Bearer x")
	p, err := authn.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	p.SetGrants(authz.Grants(p))
	if !p.Can(HostsDelete, "team-a") {
		t.Error("the admin token cannot delete hosts")
	}
}

func TestAuthError(t *testing.T) {
	e := &AuthError{Status: http.StatusUnauthorized, Code: CodeSessionEnded, Reason: ReasonIdle, Message: "You were signed out after 15 minutes without activity."}
	if got, want := e.Error(), "401 session_ended (idle): You were signed out after 15 minutes without activity."; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if got := (&AuthError{Status: 503, Code: CodeAuthUnavailable, RetryAfter: UnavailableRetryAfter}).Error(); got != "503 auth_unavailable" {
		t.Errorf("Error() = %q", got)
	}
	var ae *AuthError
	if !errors.As(fmt.Errorf("authenticating: %w", e), &ae) || ae.Reason != ReasonIdle {
		t.Error("errors.As does not find the *AuthError")
	}
	if errors.Is(e, ErrNoCredentials) {
		t.Error("another 401 is ErrNoCredentials")
	}
	if ErrNoCredentials.Status != http.StatusUnauthorized || ErrNoCredentials.Code != CodeUnauthorized {
		t.Errorf("ErrNoCredentials = %+v", ErrNoCredentials)
	}
	if UnavailableRetryAfter != 30*time.Second {
		t.Errorf("UnavailableRetryAfter = %v", UnavailableRetryAfter)
	}
	if len(SignInErrors) != 14 || slices.Contains(SignInErrors, "") {
		t.Errorf("SignInErrors = %v", SignInErrors)
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"alice":          "alice",
		"ﬁnance":         "finance", // ligature
		"ＡＤＭＩＮＳ":         "ADMINS",  // full width
		"équipe":        "équipe",  // combining accent composed
		"platform/infra": "platform/infra",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}
