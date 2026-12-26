// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/token"
)

func TestInfo(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.DefaultNamespace = "meshi-system" }}, inventory()...)
	rec := e.admin(http.MethodGet, "/api/v1/info", nil)
	expectStatus(t, rec, http.StatusOK)
	info := decode[Info](t, rec)
	want := Info{Version: "v0.1.0-test", Role: "admin", AuthMode: "token", DefaultNamespace: "meshi-system", Namespaces: []string{"default", "meshi-system", "team-b"}}
	if info.Version != want.Version || info.Role != want.Role || info.AuthMode != want.AuthMode || info.DefaultNamespace != want.DefaultNamespace ||
		strings.Join(info.Namespaces, ",") != strings.Join(want.Namespaces, ",") || info.ReadOnly || !info.MultiNamespace {
		t.Errorf("info %+v, want %+v and multiNamespace (accounts in default and team-b)", info, want)
	}
	if p := info.Principal; p.Name != "token:admin" || p.Kind != "Token" || p.Method != "token" || p.User != "" || p.AuthTime != nil {
		t.Errorf("principal %+v, want the admin token", p)
	}
	if a := info.Auth; a.Sessions || strings.Join(a.Methods, ",") != "token" || a.BelowFloor != nil {
		t.Errorf("auth %+v, want tokens only", a)
	}
	// An empty cluster still has the default namespace.
	e = newEnv(t)
	if info := decode[Info](t, e.admin(http.MethodGet, "/api/v1/info", nil)); len(info.Namespaces) != 1 || info.Namespaces[0] != "default" || info.MultiNamespace {
		t.Errorf("namespaces %v multiNamespace %v, want [default] and false", info.Namespaces, info.MultiNamespace)
	}
}

func TestProviderTypes(t *testing.T) {
	e := newEnv(t)
	rec := e.do(http.MethodGet, "/api/v1/provider-types", viewerToken, nil)
	expectStatus(t, rec, http.StatusOK)
	types := decode[[]ProviderType](t, rec)
	if len(types) != 2 || types[0].Name != "hetzner-robot" || types[1].Name != "hetzner-cloud" {
		t.Fatalf("types %+v, want hetzner-robot and hetzner-cloud in order", types)
	}
	robot, cloud := types[0], types[1]
	if robot.Kind != "bare-metal" || cloud.Kind != "cloud" || robot.Description == "" {
		t.Errorf("types %+v", types)
	}
	keys := func(pt ProviderType) string {
		var k []string
		for _, f := range pt.Fields {
			k = append(k, f.Key)
		}
		return strings.Join(k, ",")
	}
	if keys(robot) != "login,password" || keys(cloud) != "token" {
		t.Errorf("fields %q and %q; the hidden url must be left out", keys(robot), keys(cloud))
	}
	if !robot.Fields[1].Secret || !robot.Fields[1].Required || robot.Fields[0].Secret || !cloud.Fields[0].Secret {
		t.Errorf("field flags %+v %+v", robot.Fields, cloud.Fields)
	}
	if !strings.Contains(rec.Body.String(), `"choices":[]`) || strings.Contains(rec.Body.String(), "null") {
		t.Errorf("fields must have choices [] and no nulls: %s", rec.Body.String())
	}
}

func TestSummary(t *testing.T) {
	objs := inventory()
	// A paused account (not failing) and a failing one.
	objs[1] = cloudAccount("default", "cloud-main", func(a *v1alpha1.MeshiAccount) {
		a.Spec.Paused = true
		a.Status.Conditions = []metav1.Condition{
			condition(v1alpha1.ConditionReady, metav1.ConditionTrue, "ProviderBuilt", ""),
			condition(v1alpha1.ConditionSynced, metav1.ConditionFalse, "Paused", ""),
		}
	})
	objs[2] = cloudAccount("team-b", "cloud-b", func(a *v1alpha1.MeshiAccount) {
		a.Status.Conditions = []metav1.Condition{
			condition(v1alpha1.ConditionReady, metav1.ConditionTrue, "ProviderBuilt", ""),
			condition(v1alpha1.ConditionSynced, metav1.ConditionFalse, "ListFailed", "HTTP 429"),
		}
	})
	e := newEnv(t, objs...)
	rec := e.admin(http.MethodGet, "/api/v1/summary", nil)
	expectStatus(t, rec, http.StatusOK)
	s := decode[Summary](t, rec)

	if s.Hosts.Total != 6 {
		t.Errorf("total %d, want 6", s.Hosts.Total)
	}
	wantPhase := map[string]int{"Available": 2, "Pending": 1, "Maintenance": 1, "Claimed": 1, "Missing": 1}
	for k, v := range wantPhase {
		if s.Hosts.ByPhase[k] != v {
			t.Errorf("byPhase %v, want %v", s.Hosts.ByPhase, wantPhase)
			break
		}
	}
	if _, ok := s.Hosts.ByPhase["Held"]; !ok || len(s.Hosts.ByPhase) != 6 {
		t.Errorf("byPhase %v, want all 6 phases", s.Hosts.ByPhase)
	}
	if s.Hosts.ByPower["on"] != 2 || s.Hosts.ByPower["off"] != 2 || s.Hosts.ByPower["unknown"] != 2 || len(s.Hosts.ByPower) != 3 {
		t.Errorf("byPower %v", s.Hosts.ByPower)
	}
	if s.Hosts.ByProvider["hetzner-robot"] != 3 || s.Hosts.ByProvider["hetzner-cloud"] != 2 || len(s.Hosts.ByProvider) != 2 {
		t.Errorf("byProvider %v (the bare host has no provider yet)", s.Hosts.ByProvider)
	}
	if s.Hosts.ByLocation["fsn1-dc14"] != 2 || s.Hosts.ByLocation["hel1-dc2"] != 1 || s.Hosts.ByLocation["nbg1"] != 2 {
		t.Errorf("byLocation %v", s.Hosts.ByLocation)
	}

	// Capacity: 2 Robot hosts (the third is Missing) and 2 Cloud ones.
	gi := func(s string) int64 { q := resource.MustParse(s); return q.Value() }
	want := Capacity{
		Cores:       2*6 + 2*4,
		Threads:     2*12 + 2*4, // a cloud server's threads are its vCPUs
		MemoryBytes: 2*gi("64Gi") + 2*gi("8Gi"),
		DiskBytes:   2*2*gi("512Gi") + 2*gi("80Gi"),
	}
	if s.Capacity != want {
		t.Errorf("capacity %+v, want %+v", s.Capacity, want)
	}
	// 2 x 39 EUR a month, 2 x 0.012 EUR an hour x 730.
	if len(s.MonthlyCost) != 1 || s.MonthlyCost[0].Currency != "EUR" || s.MonthlyCost[0].Amount != 95.52 {
		t.Errorf("monthlyCost %+v, want EUR 95.52", s.MonthlyCost)
	}
	// The bare host has no price yet; the Missing one does not count.
	if s.Hosts.Unpriced != 1 {
		t.Errorf("unpriced %d, want 1", s.Hosts.Unpriced)
	}
	if s.Accounts != (AccountCounts{Total: 3, Ready: 2, Failing: 1}) {
		t.Errorf("accounts %+v, want 3 total, 2 ready, 1 failing", s.Accounts)
	}

	rec = e.admin(http.MethodGet, "/api/v1/summary?namespace=team-b", nil)
	s = decode[Summary](t, rec)
	if s.Hosts.Total != 1 || s.Hosts.ByPhase["Claimed"] != 1 || s.Hosts.Unpriced != 0 || s.Accounts.Total != 1 || s.Capacity.Cores != 4 {
		t.Errorf("team-b summary %+v", s)
	}

	// Nothing at all: zeros, every key, empty lists.
	e = newEnv(t)
	rec = e.admin(http.MethodGet, "/api/v1/summary", nil)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["monthlyCost"]) != "[]" {
		t.Errorf("monthlyCost %s, want []", raw["monthlyCost"])
	}
	if !strings.Contains(rec.Body.String(), `"byPhase":{"Available":0,"Claimed":0,"Held":0,"Maintenance":0,"Missing":0,"Pending":0}`) ||
		!strings.Contains(rec.Body.String(), `"byPower":{"off":0,"on":0,"unknown":0}`) ||
		!strings.Contains(rec.Body.String(), `"byProvider":{}`) || !strings.Contains(rec.Body.String(), `"unpriced":0`) {
		t.Errorf("empty summary %s", rec.Body.String())
	}
}

func TestSummaryCurrencies(t *testing.T) {
	usd := robotHost("9", func(h *v1alpha1.MeshiHost) {
		h.Status.Price = &v1alpha1.Price{Amount: "10.5", Currency: "USD", Period: "month"}
	})
	bad := robotHost("8", func(h *v1alpha1.MeshiHost) {
		h.Status.Price = &v1alpha1.Price{Amount: "n/a", Currency: "EUR", Period: "month"}
	})
	s := summarize([]v1alpha1.MeshiHost{*robotHost("1"), *usd, *bad}, nil)
	if len(s.MonthlyCost) != 2 || s.MonthlyCost[0] != (Cost{Currency: "EUR", Amount: 39}) || s.MonthlyCost[1] != (Cost{Currency: "USD", Amount: 10.5}) {
		t.Errorf("monthlyCost %+v, want EUR 39 and USD 10.5 in order", s.MonthlyCost)
	}
}

// TestSummaryEffectivePrice: the monthly cost sums each host's price set
// by hand where there is one, else the ISP's; Missing hosts count in
// neither the cost nor unpriced, even with a price set by hand.
func TestSummaryEffectivePrice(t *testing.T) {
	yours := func(amount, currency, period string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			h.Spec.Price = &v1alpha1.PriceSpec{Amount: amount, Currency: currency, Period: period}
		}
	}
	noISPPrice := func(h *v1alpha1.MeshiHost) { h.Status.Price = nil }
	missing := func(h *v1alpha1.MeshiHost) {
		h.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionListed, metav1.ConditionFalse, "NotListed", "")}
	}
	hosts := []v1alpha1.MeshiHost{
		// A Robot host: the ISP states no price, yours counts.
		*robotHost("1", noISPPrice, yours("49.00", "EUR", "month")),
		// A Robot host without any price.
		*robotHost("2", noISPPrice),
		// A Cloud host: yours replaces the ISP's 0.012 an hour.
		*cloudHost("default", "cloud-main", "4711", yours("10.00", "EUR", "month")),
		// Yours by the hour: x 730.
		*cloudHost("default", "cloud-main", "4712", yours("0.02", "EUR", "hour")),
		// Yours in another currency.
		*robotHost("3", noISPPrice, yours("12.50", "USD", "month")),
		// Missing: neither its price nor its lack of one counts.
		*robotHost("4", missing, yours("1000.00", "EUR", "month")),
		*robotHost("5", missing, noISPPrice),
	}
	s := summarize(hosts, nil)
	// 49 + 10 + 0.02 x 730 EUR; 12.50 USD.
	want := []Cost{{Currency: "EUR", Amount: 73.6}, {Currency: "USD", Amount: 12.5}}
	if !slices.Equal(s.MonthlyCost, want) {
		t.Errorf("monthlyCost %+v, want %+v", s.MonthlyCost, want)
	}
	if s.Hosts.Unpriced != 1 || s.Hosts.Total != 7 || s.Hosts.ByPhase["Missing"] != 2 {
		t.Errorf("unpriced %d, total %d, missing %d; want 1, 7, 2", s.Hosts.Unpriced, s.Hosts.Total, s.Hosts.ByPhase["Missing"])
	}
}

// Info for principals with roles in some namespaces: the namespaces they
// read, their highest role, and readOnly without any write permission.
func TestInfoPerPrincipal(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice",
		authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}},
		authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-b", "team-z"}})
	ts.add("s-vera", "vera", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-b"}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}})
	ts.add("s-root", "root",
		authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{authz.AllNamespaces}},
		authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{"team-b"}})
	ts.add("s-nobody", "nobody")
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		withSessions(ts)(o)
		o.WatchNamespaces = []string{"default", "team-a", "team-b"}
	}}, inventory()...)
	for _, tt := range []struct {
		session, role string
		namespaces    []string
		readOnly      bool
	}{
		{"s-alice", "operator", []string{"team-a", "team-b"}, false},
		{"s-vera", "viewer", []string{"team-b"}, true},
		{"s-carol", "user-admin", nil, false},
		{"s-root", "admin", []string{"default", "team-b"}, false},
		{"s-nobody", "", nil, true},
	} {
		rec := e.as(tt.session, http.MethodGet, "/api/v1/info", nil)
		expectStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"namespaces":[`) {
			t.Errorf("%s: namespaces are not a list: %s", tt.session, rec.Body.String())
		}
		info := decode[Info](t, rec)
		// Three watched namespaces: namespaces are shown to everyone.
		if info.Role != tt.role || info.ReadOnly != tt.readOnly || strings.Join(info.Namespaces, ",") != strings.Join(tt.namespaces, ",") || !info.MultiNamespace {
			t.Errorf("%s: role %q readOnly %v namespaces %v multiNamespace %v, want %q %v %v true", tt.session, info.Role, info.ReadOnly, info.Namespaces, info.MultiNamespace, tt.role, tt.readOnly, tt.namespaces)
		}
		user := strings.TrimPrefix(tt.session, "s-")
		if p := info.Principal; p.Name != "user:"+user || p.Kind != "User" || p.User != user || p.Method != "local" {
			t.Errorf("%s: principal %+v", tt.session, p)
		}
	}
}

// Info's multiNamespace: the flag, several watched namespaces, or
// accounts, hosts and OS profiles in several of the namespaces the caller
// reads. The namespaces a caller may not read do not count, also for a user-admin
// without inventory.read; what the caller may read alone does not count
// either.
func TestInfoMultiNamespace(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-admin", "root", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{authz.AllNamespaces}})
	ts.add("s-all", "vera", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{authz.AllNamespaces}})
	ts.add("s-a", "anna", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}})
	ts.add("s-both", "bert", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"default", "team-a"}})
	ts.add("s-access", "carol", authz.RoleGrant{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}})
	one := func() []client.Object { return []client.Object{robotAccount(), robotHost("2345678")} }
	two := func() []client.Object {
		return append(one(), cloudAccount("team-a", "cloud-a"), cloudHost("team-a", "cloud-a", "4711"))
	}
	// A host whose account is gone keeps its namespace in use.
	leftover := func() []client.Object { return append(one(), cloudHost("team-b", "cloud-gone", "4712")) }
	// Profiles of one name in two namespaces: only the namespaces tell
	// them apart.
	profiles := func() []client.Object {
		return append(one(), ownProfile("default", "web"), ownProfile("team-a", "web"))
	}
	callers := []string{"s-admin", "s-all", "s-a", "s-both", "s-access"}
	for _, tt := range []struct {
		name string
		opts func(*Options)
		objs []client.Object
		// want per caller, in the order of callers.
		want []bool
	}{
		{"nothing yet", nil, nil, []bool{false, false, false, false, false}},
		{"one namespace", nil, one(), []bool{false, false, false, false, false}},
		{"an account in team-a too", nil, two(), []bool{true, true, false, true, false}},
		{"a host in team-b too", nil, leftover(), []bool{true, true, false, false, false}},
		{"an OS profile in team-a too", nil, profiles(), []bool{true, true, false, true, false}},
		{"--multi-namespace", func(o *Options) { o.MultiNamespace = true }, one(), []bool{true, true, true, true, true}},
		{"two watched namespaces", func(o *Options) { o.WatchNamespaces = []string{"default", "team-a"} }, one(), []bool{true, true, true, true, true}},
		// team-a is not watched: its account does not count.
		{"one watched namespace", func(o *Options) { o.WatchNamespaces = []string{"default"} }, two(), []bool{false, false, false, false, false}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: func(o *Options) {
				withSessions(ts)(o)
				if tt.opts != nil {
					tt.opts(o)
				}
			}}, tt.objs...)
			for i, caller := range callers {
				rec := e.as(caller, http.MethodGet, "/api/v1/info", nil)
				expectStatus(t, rec, http.StatusOK)
				if !strings.Contains(rec.Body.String(), `"multiNamespace":`) {
					t.Errorf("%s: no multiNamespace: %s", caller, rec.Body.String())
				}
				if got := decode[Info](t, rec).MultiNamespace; got != tt.want[i] {
					t.Errorf("%s: multiNamespace %v, want %v", caller, got, tt.want[i])
				}
			}
		})
	}
}

// Detection logs once when what meshi keeps turns to be in several
// namespaces, naming them, and once when they are in one again.
func TestInfoLogsNamespacesInUse(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678"))
	several := func() []string {
		var out []string
		for _, l := range e.logs.all() {
			if strings.Contains(l, "namespace") && strings.Contains(l, "the UI") {
				out = append(out, l)
			}
		}
		return out
	}
	info := func() Info {
		t.Helper()
		rec := e.admin(http.MethodGet, "/api/v1/info", nil)
		expectStatus(t, rec, http.StatusOK)
		return decode[Info](t, rec)
	}
	if info().MultiNamespace || len(several()) != 0 {
		t.Fatalf("one namespace: multiNamespace on, or logged %v", several())
	}
	acct := cloudAccount("team-a", "cloud-a")
	if err := e.client.Create(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if !info().MultiNamespace {
			t.Fatal("an account in team-a: want multiNamespace")
		}
	}
	lines := several()
	if len(lines) != 1 || !strings.Contains(lines[0], "several namespaces") || !strings.Contains(lines[0], `"default"`) || !strings.Contains(lines[0], `"team-a"`) {
		t.Fatalf("want one line naming default and team-a, got %q", lines)
	}
	if err := e.client.Delete(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	if info().MultiNamespace {
		t.Fatal("the account in team-a deleted: want multiNamespace off")
	}
	info()
	lines = several()
	if len(lines) != 2 || !strings.Contains(lines[1], "one namespace again") {
		t.Fatalf("want a second line for one namespace again, got %q", lines)
	}

	// With the flag the UI does not change: nothing to log.
	e = newEnvWith(t, envConfig{opts: func(o *Options) { o.MultiNamespace = true }}, robotAccount(), cloudAccount("team-a", "cloud-a"))
	if !info().MultiNamespace || len(several()) != 0 {
		t.Errorf("with --multi-namespace: want multiNamespace and no line, got %q", several())
	}
}

// An Info request that read the cache before a second namespace got an
// account, and would log after one that read it later, waits for its
// turn instead: the change is logged once, and never as "in one
// namespace again".
func TestInfoLogsNamespacesInUseInCacheOrder(t *testing.T) {
	var (
		armed  atomic.Bool
		listed = make(chan struct{})
		resume = make(chan struct{})
	)
	// The first Info request waits once it has read the hosts; the
	// others go on.
	list := func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if err := c.List(ctx, list, opts...); err != nil {
			return err
		}
		if _, ok := list.(*v1alpha1.MeshiHostList); ok && armed.CompareAndSwap(true, false) {
			close(listed)
			<-resume
		}
		return nil
	}
	e := newEnvWith(t, envConfig{interceptors: &interceptor.Funcs{List: list}}, robotAccount(), robotHost("2345678"))
	info := func(done chan<- int) {
		done <- e.admin(http.MethodGet, "/api/v1/info", nil).Code
	}
	armed.Store(true)
	first, second := make(chan int, 1), make(chan int, 1)
	go info(first)
	<-listed
	if err := e.client.Create(context.Background(), cloudAccount("team-a", "cloud-a")); err != nil {
		t.Fatal(err)
	}
	go info(second)
	// The second request waits for the first; give it the time to log
	// ahead of it if it did not.
	var codes []int
	select {
	case code := <-second:
		codes = append(codes, code)
	case <-time.After(200 * time.Millisecond):
	}
	close(resume)
	codes = append(codes, <-first)
	if len(codes) == 1 {
		codes = append(codes, <-second)
	}
	for _, code := range codes {
		if code != http.StatusOK {
			t.Errorf("status %d, want 200", code)
		}
	}
	var lines []string
	for _, l := range e.logs.all() {
		if strings.Contains(l, "namespace") && strings.Contains(l, "the UI") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "several namespaces") {
		t.Errorf("want one line for several namespaces, got %q", lines)
	}
}

// noTokens is a source of tokens that is "away", or in which they are "missing".
type noTokens string

func (s noTokens) Read(context.Context, authz.Role, string) ([]byte, string, error) {
	if s == "away" {
		return nil, "", token.ErrUnavailable
	}
	return nil, "", fs.ErrNotExist
}
func (noTokens) Where(role authz.Role) string { return string(role) }
func (noTokens) What() string                 { return "token" }

// Info's auth: the sign-in methods, sessions on publicURL's host only,
// and the settings below their floor for principals with access.read.
func TestInfoAuth(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{authz.AllNamespaces}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleUserAdmin, Namespaces: []string{authz.AllNamespaces}})
	conf := parseConfig(t, "publicURL: https://meshi.example.com\n")
	conf.File.Local.Enabled = true
	conf.Providers = []config.ResolvedProvider{{ID: "corp", Preset: config.PresetOIDC}, {ID: "gh", Preset: config.PresetGitHub}}
	conf.BelowFloor = []config.BelowFloor{{Setting: "local.lockout.attempts", Value: "20", Floor: "10", Source: "PCI DSS 8.3.4"}}
	cfg := &testConfig{conf: conf}
	routes := []Route{{Method: http.MethodGet, Path: "/api/v1/session", Permission: authz.Authenticated, Handler: okHandler}}
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		withSessions(ts)(o)
		o.AuthConfig = cfg
		o.AuthRoutes = routes
	}})
	info := func(session, host string) Info {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/info", nil)
		r.Host = host
		r.Header.Set(sessionHeader, session)
		rec := serve(e, r)
		expectStatus(t, rec, http.StatusOK)
		return decode[Info](t, rec)
	}

	a := info("s-alice", "meshi.example.com").Auth
	if !a.Sessions || strings.Join(a.Methods, ",") != "token,local,oidc,github" || a.BelowFloor != nil {
		t.Errorf("auth for an admin %+v, want sessions, every method, no belowFloor", a)
	}
	a = info("s-carol", "meshi.example.com:443").Auth
	if !a.Sessions || len(a.BelowFloor) != 1 || a.BelowFloor[0] != conf.BelowFloor[0] {
		t.Errorf("auth for a user-admin %+v, want the setting below its floor", a)
	}
	// Another host has no sessions: tokens only.
	a = info("s-alice", "meshi.internal.example").Auth
	if a.Sessions || strings.Join(a.Methods, ",") != "token" {
		t.Errorf("auth on another host %+v, want tokens only", a)
	}

	// Without the sign-in routes there are no sessions either.
	e = newEnvWith(t, envConfig{opts: func(o *Options) {
		withSessions(ts)(o)
		o.AuthConfig = cfg
	}})
	if a := info("s-alice", "meshi.example.com").Auth; a.Sessions || strings.Join(a.Methods, ",") != "token" {
		t.Errorf("auth without the sign-in routes %+v, want tokens only", a)
	}

	// Tokens that nobody can read now, or that are nowhere.
	for _, tt := range []struct{ source, want string }{{"away", "token"}, {"missing", ""}} {
		e = newEnvWith(t, envConfig{opts: func(o *Options) {
			withSessions(ts)(o)
			o.TokensDir, o.TokenFiles = "", noTokens(tt.source)
		}})
		if a := info("s-alice", "meshi.example.com").Auth; strings.Join(a.Methods, ",") != tt.want {
			t.Errorf("the methods with tokens that are %s are %q, want %q", tt.source, a.Methods, tt.want)
		}
	}

	// Auth mode none: the proxy in front signs people in.
	e = newEnvWith(t, envConfig{opts: func(o *Options) { o.AuthMode = AuthModeNone; o.TokensDir = "" }})
	rec := e.do(http.MethodGet, "/api/v1/info", "", nil)
	expectStatus(t, rec, http.StatusOK)
	got := decode[Info](t, rec)
	if got.Auth.Sessions || strings.Join(got.Auth.Methods, ",") != "none" || got.Principal.Name != "anonymous" || got.Principal.Kind != "Anonymous" {
		t.Errorf("auth mode none: auth %+v principal %+v", got.Auth, got.Principal)
	}
}
