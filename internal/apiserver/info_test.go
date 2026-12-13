// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

func TestInfo(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.DefaultNamespace = "meshi-system" }}, inventory()...)
	rec := e.admin(http.MethodGet, "/api/v1/info", nil)
	expectStatus(t, rec, http.StatusOK)
	info := decode[Info](t, rec)
	want := Info{Version: "v0.1.0-test", Role: "admin", AuthMode: "token", DefaultNamespace: "meshi-system", Namespaces: []string{"default", "meshi-system", "team-b"}}
	if info.Version != want.Version || info.Role != want.Role || info.AuthMode != want.AuthMode || info.DefaultNamespace != want.DefaultNamespace ||
		strings.Join(info.Namespaces, ",") != strings.Join(want.Namespaces, ",") || info.ReadOnly {
		t.Errorf("info %+v, want %+v", info, want)
	}
	// An empty cluster still has the default namespace.
	e = newEnv(t)
	if info := decode[Info](t, e.admin(http.MethodGet, "/api/v1/info", nil)); len(info.Namespaces) != 1 || info.Namespaces[0] != "default" {
		t.Errorf("namespaces %v, want [default]", info.Namespaces)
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
	if len(s.Hosts.ByPhase) != 5 {
		t.Errorf("byPhase %v, want all 5 phases", s.Hosts.ByPhase)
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
	if s.Accounts != (AccountCounts{Total: 3, Ready: 2, Failing: 1}) {
		t.Errorf("accounts %+v, want 3 total, 2 ready, 1 failing", s.Accounts)
	}

	rec = e.admin(http.MethodGet, "/api/v1/summary?namespace=team-b", nil)
	s = decode[Summary](t, rec)
	if s.Hosts.Total != 1 || s.Hosts.ByPhase["Claimed"] != 1 || s.Accounts.Total != 1 || s.Capacity.Cores != 4 {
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
	if !strings.Contains(rec.Body.String(), `"byPhase":{"Available":0,"Claimed":0,"Maintenance":0,"Missing":0,"Pending":0}`) ||
		!strings.Contains(rec.Body.String(), `"byPower":{"off":0,"on":0,"unknown":0}`) ||
		!strings.Contains(rec.Body.String(), `"byProvider":{}`) {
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
