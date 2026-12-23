// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// inventory is a mixed inventory for the list tests.
func inventory() []client.Object {
	return []client.Object{
		robotAccount(),
		cloudAccount("default", "cloud-main"),
		cloudAccount("team-b", "cloud-b"),
		robotHost("2345678"),
		robotHost("2345679", func(h *v1alpha1.MeshiHost) {
			h.Spec.Maintenance = true
			h.Spec.Description = "Disk 2 replaced"
			h.Status.Addresses.IPv4 = "192.0.2.18"
			h.Status.Provider.Location = "hel1-dc2"
		}),
		robotHost("2345680", func(h *v1alpha1.MeshiHost) {
			h.Status.Conditions = []metav1.Condition{condition(v1alpha1.ConditionListed, metav1.ConditionFalse, "NotListed", "")}
			h.Status.Power = ""
			h.Status.Hardware.CPU.Model = "Intel Xeon E-2276G"
		}),
		cloudHost("default", "cloud-main", "4711"),
		cloudHost("team-b", "cloud-b", "4712", func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{APIVersion: "infrastructure.cluster.x-k8s.io/v1alpha1", Kind: "MeshiMachine", Name: "md-0-abc"}
		}),
		bareHost("default", "cloud-main", "4713"),
	}
}

func TestListHosts(t *testing.T) {
	e := newEnv(t, inventory()...)
	tests := []struct {
		query string
		want  []string
	}{
		{"", []string{"default/cloud-main-4713", "default/cloud-main-4711", "default/robot-main-2345678", "default/robot-main-2345679", "default/robot-main-2345680", "team-b/cloud-b-4712"}},
		{"namespace=team-b", []string{"team-b/cloud-b-4712"}},
		{"account=robot-main", []string{"default/robot-main-2345678", "default/robot-main-2345679", "default/robot-main-2345680"}},
		{"phase=Available", []string{"default/cloud-main-4711", "default/robot-main-2345678"}},
		{"phase=Maintenance,Missing", []string{"default/robot-main-2345679", "default/robot-main-2345680"}},
		{"phase=Pending", []string{"default/cloud-main-4713"}},
		{"phase=Claimed", []string{"team-b/cloud-b-4712"}},
		{"phase=Available,,Claimed", []string{"default/cloud-main-4711", "default/robot-main-2345678", "team-b/cloud-b-4712"}},
		{"provider=hetzner-cloud", []string{"default/cloud-main-4711", "team-b/cloud-b-4712"}},
		{"provider=hetzner-robot,hetzner-cloud&namespace=team-b", []string{"team-b/cloud-b-4712"}},
		{"location=hel1-dc2,nbg1", []string{"default/cloud-main-4711", "default/robot-main-2345679", "team-b/cloud-b-4712"}},
		{"power=unknown", []string{"default/cloud-main-4713", "default/robot-main-2345680"}},
		{"power=on&phase=Available", []string{"default/robot-main-2345678"}},
		{"q=192.0.2.18", []string{"default/robot-main-2345679"}},
		{"q=XEON", []string{"default/robot-main-2345680"}},
		{"q=disk+2", []string{"default/robot-main-2345679"}},
		{"q=edge-47", []string{"default/cloud-main-4711", "team-b/cloud-b-4712"}},
		{"q=2001:DB8:20", []string{"default/cloud-main-4711", "team-b/cloud-b-4712"}},
		{"q=cax21", []string{"default/cloud-main-4711", "team-b/cloud-b-4712"}},
		{"q=4713", []string{"default/cloud-main-4713"}},
		{"q=nothing-matches", nil},
		{"selector=role%3Dworker", []string{"default/robot-main-2345678", "default/robot-main-2345679", "default/robot-main-2345680"}},
		{"selector=env!%3Ddev", []string{"default/cloud-main-4713", "default/robot-main-2345678", "default/robot-main-2345679", "default/robot-main-2345680"}},
		{"selector=meshi.zhurko.de/provider%3Dhetzner-cloud,env%3Ddev", []string{"default/cloud-main-4711", "team-b/cloud-b-4712"}},
		{"selector=role+in+(worker),!env&q=2345680", []string{"default/robot-main-2345680"}},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			e.t = t
			rec := e.admin(http.MethodGet, "/api/v1/hosts?"+tt.query, nil)
			expectStatus(t, rec, http.StatusOK)
			list := decode[HostList](t, rec)
			var got []string
			for _, h := range list.Items {
				got = append(got, h.Namespace+"/"+h.Name)
			}
			if strings.Join(got, " ") != strings.Join(tt.want, " ") {
				t.Errorf("hosts %v, want %v", got, tt.want)
			}
			if list.Total != len(tt.want) {
				t.Errorf("total %d, want %d", list.Total, len(tt.want))
			}
			if len(tt.want) == 0 && !strings.Contains(rec.Body.String(), `"items":[]`) {
				t.Errorf("no hosts: %s, want items []", rec.Body.String())
			}
		})
	}
	e.t = t
	rec := e.admin(http.MethodGet, "/api/v1/hosts?selector=role%3D%3D%3Dx", nil)
	expectError(t, rec, http.StatusBadRequest, CodeBadRequest, "is not a label selector")
}

// TestListHostsOrder: hosts come by namespace, then by the name the UI
// shows (the server's, ignoring case, else the object's), then by the
// object's name, so two servers of one name keep their order.
func TestListHostsOrder(t *testing.T) {
	named := func(name string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) { h.Status.Provider.ServerName = name }
	}
	e := newEnv(t,
		robotHost("1", named("Web-2")),
		cloudHost("default", "cloud-main", "2", named("web-1")),
		cloudHost("default", "cloud-b", "3", named("web-1")),
		// A name that is a number sorts as any other name.
		cloudHost("default", "cloud-c", "4", named("4")),
		bareHost("default", "a-acct", "5"),
		cloudHost("team-b", "cloud-b", "6", named("aaa")),
	)
	rec := e.admin(http.MethodGet, "/api/v1/hosts", nil)
	expectStatus(t, rec, http.StatusOK)
	var got []string
	for _, h := range decode[HostList](t, rec).Items {
		got = append(got, h.Namespace+"/"+h.Name+" "+h.Title())
	}
	want := []string{
		"default/cloud-c-4 4",
		"default/a-acct-5 a-acct-5",
		"default/cloud-b-3 web-1",
		"default/cloud-main-2 web-1",
		"default/robot-main-1 Web-2",
		"team-b/cloud-b-6 aaa",
	}
	if !slices.Equal(got, want) {
		t.Errorf("order\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestHostDTO(t *testing.T) {
	e := newEnv(t, inventory()...)
	rec := e.admin(http.MethodGet, "/api/v1/hosts?q=2345678", nil)
	expectStatus(t, rec, http.StatusOK)
	h := decode[HostList](t, rec).Items[0]
	want := Host{
		Namespace: "default", Name: "robot-main-2345678", Account: "robot-main", Provider: "hetzner-robot",
		ServerID: "2345678", ServerName: "worker-2345678", Kind: "bare-metal", Product: "AX41-NVMe",
		Location: "fsn1-dc14", ProviderStatus: "running", Arch: "amd64", IPv4: "192.0.2.17", IPv6: "2001:db8:10:7::/64",
		Power: "on", Phase: "Available",
	}
	if h.Namespace != want.Namespace || h.Name != want.Name || h.Account != want.Account || h.Provider != want.Provider ||
		h.ServerID != want.ServerID || h.ServerName != want.ServerName || h.Kind != want.Kind || h.Product != want.Product ||
		h.Location != want.Location || h.ProviderStatus != want.ProviderStatus || h.Arch != want.Arch || h.IPv4 != want.IPv4 ||
		h.IPv6 != want.IPv6 || h.Power != want.Power || h.Phase != want.Phase {
		t.Errorf("host %+v\nwant %+v", h, want)
	}
	if h.Hardware == nil || h.Hardware.MemoryBytes != 68719476736 || len(h.Hardware.Disks) != 2 || h.Hardware.Disks[0].SizeBytes != 549755813888 || h.Hardware.CPU.Threads != 12 || h.Hardware.Source != "catalog" {
		t.Errorf("hardware %+v", h.Hardware)
	}
	if h.Price == nil || *h.Price != (Price{Amount: 39, Currency: "EUR", Period: "month", Source: "provider"}) || h.ProviderPrice == nil || *h.ProviderPrice != *h.Price {
		t.Errorf("price %+v, providerPrice %+v", h.Price, h.ProviderPrice)
	}
	if h.Since == nil || *h.Since != "2026-12-11" || h.SinceSource != "firstSeen" {
		t.Errorf("since %v %q, want firstSeen's date", h.Since, h.SinceSource)
	}
	if h.Labels["role"] != "worker" || h.FirstSeen == nil || !h.CreatedAt.Equal(t0.Add(-24*time.Hour)) {
		t.Errorf("host %+v", h)
	}
	if len(h.Conditions) != 1 || h.Conditions[0].Type != "Listed" || h.Conditions[0].Status != "True" || h.Conditions[0].LastTransitionTime == nil {
		t.Errorf("conditions %+v", h.Conditions)
	}
	if !strings.Contains(rec.Body.String(), `"collectedAt":"2026-12-12T10:00:00Z"`) || !strings.Contains(rec.Body.String(), `"nics":[]`) {
		t.Errorf("hardware JSON %s", rec.Body.String())
	}

	// A host nothing is known of yet: nulls and empties.
	rec = e.admin(http.MethodGet, "/api/v1/hosts?q=4713", nil)
	expectStatus(t, rec, http.StatusOK)
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	b := raw.Items[0]
	for key, want := range map[string]string{
		"hardware": "null", "price": "null", "providerPrice": "null", "consumer": "null", "lastOperation": "null",
		"since": "null", "sinceSource": `""`, "firstSeen": "null", "lastSeen": "null", "detailsUpdated": "null",
		"labels": "{}", "conditions": "[]", "serverName": `""`, "ipv4": `""`, "provider": `""`,
		"power": `"unknown"`, "phase": `"Pending"`, "maintenance": "false", "createdAt": `"2026-12-11T10:00:00Z"`,
		"removedAt": "null", "archive": "null", "historyAt": "null", "disks": "null",
	} {
		if got := string(b[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}

	// The consumer.
	rec = e.admin(http.MethodGet, "/api/v1/hosts?phase=Claimed", nil)
	if c := decode[HostList](t, rec).Items[0].Consumer; c == nil || *c != (Consumer{APIVersion: "infrastructure.cluster.x-k8s.io/v1alpha1", Kind: "MeshiMachine", Namespace: "team-b", Name: "md-0-abc"}) {
		t.Errorf("consumer %+v", c)
	}
}

func TestGetHost(t *testing.T) {
	e := newEnv(t, append(inventory(), robotHost("2345681", func(h *v1alpha1.MeshiHost) {
		h.Spec.AccountRef.Name = "gone"
		h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: "SHA256:examplefingerprint", LastInspected: mtime(t0)}
		h.Status.LastOperation = &v1alpha1.OperationStatus{
			ID: "6f1c0f3e9b2a4d1e", Action: "reboot", State: v1alpha1.OperationSucceeded, RequestedBy: "admin",
			RequestedAt: mtime(t0), StartedAt: mtime(t0.Add(time.Second)), FinishedAt: mtime(t0.Add(4 * time.Second)),
		}
	}))...)
	rec := e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", nil)
	expectStatus(t, rec, http.StatusOK)
	d := decode[HostDetail](t, rec)
	if d.Name != "robot-main-2345678" || len(d.Details) != 2 || d.Details[0].Fields[0] != (DetailField{Key: "paid_until", Label: "Paid until", Value: "2027-01-01"}) {
		t.Errorf("detail %+v", d)
	}
	if strings.Join(d.AccountCapabilities, ",") != strings.Join(allCapabilities, ",") || d.InspectionConfigured {
		t.Errorf("account part: %v %v", d.AccountCapabilities, d.InspectionConfigured)
	}
	if !strings.Contains(rec.Body.String(), `"inspection":null`) || !strings.Contains(rec.Body.String(), `{"name":"Empty","fields":[]}`) {
		t.Errorf("detail JSON %s", rec.Body.String())
	}

	// A host whose account is gone; one with an inspection and an operation.
	rec = e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-2345681", nil)
	expectStatus(t, rec, http.StatusOK)
	d = decode[HostDetail](t, rec)
	if d.AccountCapabilities == nil || len(d.AccountCapabilities) != 0 || d.InspectionConfigured {
		t.Errorf("account part %v %v, want [] false", d.AccountCapabilities, d.InspectionConfigured)
	}
	if d.Inspection == nil || d.Inspection.HostKey != "SHA256:examplefingerprint" || d.Inspection.LastInspected == nil {
		t.Errorf("inspection %+v", d.Inspection)
	}
	if op := d.LastOperation; op == nil || op.ID != "6f1c0f3e9b2a4d1e" || op.State != "Succeeded" || op.FinishedAt == nil || !op.FinishedAt.Equal(t0.Add(4*time.Second)) {
		t.Errorf("lastOperation %+v", d.LastOperation)
	}

	rec = e.admin(http.MethodGet, "/api/v1/hosts/default/nope", nil)
	expectError(t, rec, http.StatusNotFound, CodeNotFound, "meshihost default/nope not found")
}

func TestPatchHost(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678", func(h *v1alpha1.MeshiHost) { h.Labels["old"] = "x" }))
	path := "/api/v1/hosts/default/robot-main-2345678"
	rec := e.admin(http.MethodPatch, path, `{"maintenance": true, "description": "disk 2 replaced", "labels": {"role": "db", "old": null, "zone": "a"}}`)
	expectStatus(t, rec, http.StatusOK)
	d := decode[HostDetail](t, rec)
	if !d.Maintenance || d.Phase != "Maintenance" || d.Description != "disk 2 replaced" || d.Labels["role"] != "db" || d.Labels["zone"] != "a" {
		t.Errorf("answer %+v", d.Host)
	}
	if _, ok := d.Labels["old"]; ok {
		t.Error("label old was not removed")
	}
	if d.Labels[v1alpha1.LabelAccount] != "robot-main" || len(d.AccountCapabilities) == 0 {
		t.Errorf("labels %v capabilities %v: system labels must stay", d.Labels, d.AccountCapabilities)
	}
	h := e.getHost("default", "robot-main-2345678")
	if !h.Spec.Maintenance || h.Spec.Description != "disk 2 replaced" || h.Labels["role"] != "db" || h.Labels["old"] != "" {
		t.Errorf("stored host %+v %v", h.Spec, h.Labels)
	}

	rec = e.admin(http.MethodPatch, path, `{"maintenance": false, "description": null}`)
	expectStatus(t, rec, http.StatusOK)
	if d := decode[HostDetail](t, rec); d.Maintenance || d.Description != "" || d.Phase != "Available" || d.Labels["role"] != "db" {
		t.Errorf("answer %+v", d.Host)
	}
	// An empty patch changes nothing.
	rec = e.admin(http.MethodPatch, path, `{}`)
	expectStatus(t, rec, http.StatusOK)
	// The limit is in characters, as Kubernetes counts them, not bytes.
	desc := strings.Repeat("ü", 1024)
	rec = e.admin(http.MethodPatch, path, map[string]any{"description": desc})
	expectStatus(t, rec, http.StatusOK)
	if h := e.getHost("default", "robot-main-2345678"); h.Spec.Description != desc {
		t.Errorf("stored description of %d bytes, want %d", len(h.Spec.Description), len(desc))
	}

	for _, tt := range []struct {
		body   string
		status int
		code   string
		part   string
	}{
		{`{"labels": {"meshi.zhurko.de/account": "other"}}`, http.StatusUnprocessableEntity, CodeInvalid, "labels: key \"meshi.zhurko.de/account\" is meshi's own"},
		{`{"labels": {"meshi.zhurko.de/kind": null}}`, http.StatusUnprocessableEntity, CodeInvalid, "meshi's own"},
		{`{"labels": {"sub.meshi.zhurko.de/x": "y"}}`, http.StatusUnprocessableEntity, CodeInvalid, "meshi's own"},
		{`{"labels": {"bad key!": "y"}}`, http.StatusUnprocessableEntity, CodeInvalid, "labels: key \"bad key!\""},
		{`{"labels": {"ok": "bad value!"}}`, http.StatusUnprocessableEntity, CodeInvalid, "labels: value of \"ok\""},
		{`{"labels": {"ok": "` + strings.Repeat("v", 64) + `"}}`, http.StatusUnprocessableEntity, CodeInvalid, "labels: value of \"ok\""},
		{`{"maintenance": null}`, http.StatusUnprocessableEntity, CodeInvalid, "maintenance"},
		{`{"description": "` + strings.Repeat("d", 1025) + `"}`, http.StatusUnprocessableEntity, CodeInvalid, "description: must be at most 1024 characters, not 1025"},
		{`{"description": "` + strings.Repeat("ü", 1025) + `"}`, http.StatusUnprocessableEntity, CodeInvalid, "description: must be at most 1024 characters, not 1025"},
		{`{"phase": "Available"}`, http.StatusBadRequest, CodeBadRequest, `unknown field "phase"`},
		{`{"labels": ["a"]}`, http.StatusBadRequest, CodeBadRequest, "labels"},
		{`not json`, http.StatusBadRequest, CodeBadRequest, "malformed JSON"},
	} {
		rec := e.admin(http.MethodPatch, path, tt.body)
		expectError(t, rec, tt.status, tt.code, tt.part)
	}
	rec = e.admin(http.MethodPatch, "/api/v1/hosts/default/nope", `{"maintenance": true}`)
	expectError(t, rec, http.StatusNotFound, CodeNotFound, "meshihost default/nope not found")
}

// TestPatchHostPriceAndSince: a price and a date set by hand win over
// the ISP's price and firstSeen, null removes them, and what the CRD
// would refuse is a 422 naming the field.
func TestPatchHostPriceAndSince(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("2345678", func(h *v1alpha1.MeshiHost) { h.Spec.Description = "rack 4" }))
	path := "/api/v1/hosts/default/robot-main-2345678"
	isp := Price{Amount: 39, Currency: "EUR", Period: "month", Source: "provider"}

	rec := e.admin(http.MethodPatch, path, `{"price": {"amount": 49.5, "currency": "EUR", "period": "month"}, "since": "2024-03-01"}`)
	expectStatus(t, rec, http.StatusOK)
	d := decode[HostDetail](t, rec)
	if d.Price == nil || *d.Price != (Price{Amount: 49.5, Currency: "EUR", Period: "month", Source: "manual"}) || d.ProviderPrice == nil || *d.ProviderPrice != isp {
		t.Errorf("price %+v, providerPrice %+v", d.Price, d.ProviderPrice)
	}
	if d.Since == nil || *d.Since != "2024-03-01" || d.SinceSource != "manual" {
		t.Errorf("since %v %q", d.Since, d.SinceSource)
	}
	h := e.getHost("default", "robot-main-2345678")
	if h.Spec.Price == nil || *h.Spec.Price != (v1alpha1.PriceSpec{Amount: "49.50", Currency: "EUR", Period: "month"}) || h.Spec.Since != "2024-03-01" {
		t.Errorf("stored price %+v, since %q", h.Spec.Price, h.Spec.Since)
	}
	// What the patch does not name stays.
	if h.Spec.Description != "rack 4" || h.Labels["role"] != "worker" || h.Status.Price == nil || h.Status.Price.Amount != "39.00" {
		t.Errorf("stored host %+v %v %+v", h.Spec, h.Labels, h.Status.Price)
	}
	if got := e.logs.all(); !slices.ContainsFunc(got, func(l string) bool {
		return strings.Contains(l, "host price or date changed") && strings.Contains(l, "49.50 EUR/month") && strings.Contains(l, "2024-03-01") && strings.Contains(l, "token:admin")
	}) {
		t.Errorf("log %q, want the change by token:admin", got)
	}

	// By the hour, and the date alone.
	rec = e.admin(http.MethodPatch, path, `{"price": {"amount": 0.0119, "currency": "USD", "period": "hour"}}`)
	expectStatus(t, rec, http.StatusOK)
	if d := decode[HostDetail](t, rec); d.Price == nil || *d.Price != (Price{Amount: 0.0119, Currency: "USD", Period: "hour", Source: "manual"}) || d.Since == nil || *d.Since != "2024-03-01" {
		t.Errorf("price %+v, since %v", d.Price, d.Since)
	}
	if p := e.getHost("default", "robot-main-2345678").Spec.Price; p == nil || p.Amount != "0.0119" {
		t.Errorf("stored price %+v", p)
	}
	// Today, wherever it is today already (UTC+14), is not the future.
	rec = e.admin(http.MethodPatch, path, `{"since": "2026-12-13"}`)
	expectStatus(t, rec, http.StatusOK)

	// null removes them: the ISP's price and firstSeen's date count again.
	rec = e.admin(http.MethodPatch, path, `{"price": null, "since": null}`)
	expectStatus(t, rec, http.StatusOK)
	d = decode[HostDetail](t, rec)
	if d.Price == nil || *d.Price != isp || d.Since == nil || *d.Since != "2026-12-11" || d.SinceSource != "firstSeen" {
		t.Errorf("price %+v, since %v %q after removing them", d.Price, d.Since, d.SinceSource)
	}
	if h := e.getHost("default", "robot-main-2345678"); h.Spec.Price != nil || h.Spec.Since != "" || h.Spec.Description != "rack 4" {
		t.Errorf("stored spec %+v", h.Spec)
	}
	// Removing what is not there is fine.
	rec = e.admin(http.MethodPatch, path, `{"price": null}`)
	expectStatus(t, rec, http.StatusOK)

	for _, tt := range []struct {
		body   string
		status int
		parts  []string
	}{
		{`{"price": {"amount": -1, "currency": "EUR", "period": "month"}}`, 422, []string{"price.amount: must not be negative"}},
		{`{"price": {"amount": 1e9, "currency": "EUR", "period": "month"}}`, 422, []string{"price.amount: must be less than 1000000000"}},
		{`{"price": {"amount": 1.1234567, "currency": "EUR", "period": "month"}}`, 422, []string{"price.amount: must have at most 6 decimals, not 1.1234567"}},
		{`{"price": {"currency": "EUR", "period": "month"}}`, 422, []string{"price.amount: is required"}},
		{`{"price": {"amount": null, "currency": "EUR", "period": "month"}}`, 422, []string{"price.amount: is required"}},
		{`{"price": {"amount": 1, "currency": "eur", "period": "month"}}`, 422, []string{`price.currency: must be three capital letters (EUR, USD), not "eur"`}},
		{`{"price": {"amount": 1, "currency": "EURO", "period": "month"}}`, 422, []string{"price.currency"}},
		{`{"price": {"amount": 1, "currency": "", "period": "month"}}`, 422, []string{"price.currency: is required"}},
		{`{"price": {"amount": 1, "period": "month"}}`, 422, []string{"price.currency: is required"}},
		{`{"price": {"amount": 1, "currency": "EUR", "period": "week"}}`, 422, []string{`price.period: must be month or hour, not "week"`}},
		{`{"price": {"amount": 1, "currency": "EUR"}}`, 422, []string{"price.period"}},
		{`{"price": {"amount": -1, "currency": "x", "period": "day"}}`, 422, []string{"price.amount", "price.currency", "price.period"}},
		{`{"price": {"amount": 1, "currency": "EUR", "period": "month", "source": "manual"}}`, 400, []string{`unknown field "source"`}},
		{`{"price": {"amount": "39.90", "currency": "EUR", "period": "month"}}`, 400, []string{"amount"}},
		{`{"price": "39.90"}`, 400, nil},
		{`{"since": "2024-13-01"}`, 422, []string{`since: must be a date, YYYY-MM-DD, not "2024-13-01"`}},
		{`{"since": "2023-02-29"}`, 422, []string{"since: must be a date"}},
		{`{"since": "01.03.2024"}`, 422, []string{"since: must be a date"}},
		{`{"since": "2024-3-1"}`, 422, []string{"since: must be a date"}},
		{`{"since": "2024-03-01T00:00:00Z"}`, 422, []string{"since: must be a date"}},
		{`{"since": ""}`, 422, []string{"since: must be a date"}},
		{`{"since": "2026-12-14"}`, 422, []string{"since: must not be after today, not 2026-12-14"}},
		{`{"since": 20240301}`, 400, nil},
	} {
		rec := e.admin(http.MethodPatch, path, tt.body)
		code := CodeInvalid
		if tt.status == http.StatusBadRequest {
			code = CodeBadRequest
		}
		expectError(t, rec, tt.status, code, tt.parts...)
	}
	// Nothing refused was stored.
	if h := e.getHost("default", "robot-main-2345678"); h.Spec.Price != nil || h.Spec.Since != "" {
		t.Errorf("stored spec %+v after refusals", h.Spec)
	}
}

// Setting a price and a date needs hosts.update, as labels do: an
// operator may, a viewer may not.
func TestPatchHostPriceNeedsHostsUpdate(t *testing.T) {
	ts := newTestSessions()
	ts.add("s-otto", "otto", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"default"}})
	ts.add("s-vera", "vera", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"default"}})
	e := newEnvWith(t, envConfig{opts: withSessions(ts)}, robotAccount(), robotHost("2345678"))
	path := "/api/v1/hosts/default/robot-main-2345678"
	body := map[string]any{"price": map[string]any{"amount": 49, "currency": "EUR", "period": "month"}, "since": "2024-03-01"}

	rec := e.as("s-vera", http.MethodPatch, path, body)
	expectError(t, rec, http.StatusForbidden, CodeForbidden, "hosts.update")
	// The shared viewer token, too.
	ev := newEnv(t, robotAccount(), robotHost("2345678"))
	rec = ev.do(http.MethodPatch, path, viewerToken, body)
	expectError(t, rec, http.StatusForbidden, CodeForbidden, "hosts.update")
	if h := e.getHost("default", "robot-main-2345678"); h.Spec.Price != nil || h.Spec.Since != "" {
		t.Fatalf("a refused patch stored %+v", h.Spec)
	}
	rec = e.as("s-otto", http.MethodPatch, path, body)
	expectStatus(t, rec, http.StatusOK)
	if h := e.getHost("default", "robot-main-2345678"); h.Spec.Price == nil || h.Spec.Price.Amount != "49.00" || h.Spec.Since != "2024-03-01" {
		t.Errorf("stored %+v", h.Spec)
	}
}

func TestDeleteHost(t *testing.T) {
	claimed := robotHost("2345679", func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
	})
	e := newEnv(t, robotAccount(), robotHost("2345678"), claimed)
	rec := e.admin(http.MethodDelete, "/api/v1/hosts/default/robot-main-2345678", nil)
	expectStatus(t, rec, http.StatusNoContent)
	rec = e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", nil)
	expectStatus(t, rec, http.StatusNotFound)
	rec = e.admin(http.MethodDelete, "/api/v1/hosts/default/robot-main-2345678", nil)
	expectError(t, rec, http.StatusNotFound, CodeNotFound)
	rec = e.admin(http.MethodDelete, "/api/v1/hosts/default/robot-main-2345679", nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "is claimed by meshimachine default/md-0-abc")
	e.getHost("default", "robot-main-2345679")
}

func TestDeleteHostClaimedMeanwhile(t *testing.T) {
	// The host is claimed between the read and the delete: the delete's
	// precondition fails and the fresh read refuses it.
	claimedOnce := false
	funcs := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if h, ok := obj.(*v1alpha1.MeshiHost); ok && !claimedOnce {
			claimedOnce = true
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(h), fresh); err != nil {
				return err
			}
			fresh.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-xyz"}
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
		}
		return c.Delete(ctx, obj, opts...)
	}}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("2345678"))
	rec := e.admin(http.MethodDelete, "/api/v1/hosts/default/robot-main-2345678", nil)
	expectError(t, rec, http.StatusConflict, CodeConflict, "claimed by meshimachine default/md-0-xyz")
	e.getHost("default", "robot-main-2345678")
}

var operationID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestActions(t *testing.T) {
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "default", Name: "md-0-abc"}
	}
	pending := func(h *v1alpha1.MeshiHost) {
		h.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{ID: "0123456789abcdef", Action: "refresh", RequestedAt: t0}.String()}
	}
	withInspection := func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
	}
	tests := []struct {
		name    string
		account *v1alpha1.MeshiAccount
		host    *v1alpha1.MeshiHost
		body    any
		token   string
		status  int
		code    string
		part    string
	}{
		{"reboot", robotAccount(), robotHost("1"), map[string]any{"action": "reboot"}, adminToken, http.StatusAccepted, "", ""},
		{"refresh", robotAccount(), robotHost("1"), map[string]any{"action": "refresh"}, adminToken, http.StatusAccepted, "", ""},
		{"unknown action", robotAccount(), robotHost("1"), map[string]any{"action": "reinstall"}, adminToken, http.StatusUnprocessableEntity, CodeInvalid, "action: must be one of refresh, inspect"},
		{"no action", robotAccount(), robotHost("1"), map[string]any{}, adminToken, http.StatusUnprocessableEntity, CodeInvalid, "action"},
		{"unknown field", robotAccount(), robotHost("1"), map[string]any{"action": "reboot", "now": true}, adminToken, http.StatusBadRequest, CodeBadRequest, `unknown field "now"`},
		{"pending request", robotAccount(), robotHost("1", pending), map[string]any{"action": "reboot"}, adminToken, http.StatusConflict, CodeConflict, "a refresh request (id 0123456789abcdef) that is not done yet"},
		{"claimed power", robotAccount(), robotHost("1", claimed), map[string]any{"action": "power-off"}, adminToken, http.StatusConflict, CodeConflict, "claimed by meshimachine default/md-0-abc; power-off needs force"},
		{"claimed power forced", robotAccount(), robotHost("1", claimed), map[string]any{"action": "reset", "force": true}, adminToken, http.StatusAccepted, "", ""},
		{"claimed refresh", robotAccount(), robotHost("1", claimed), map[string]any{"action": "refresh"}, adminToken, http.StatusAccepted, "", ""},
		{"inspect without inspection", robotAccount(), robotHost("1"), map[string]any{"action": "inspect"}, adminToken, http.StatusUnprocessableEntity, CodeInvalid, "inspect needs something to log in with: the account has no inspection settings (a key or a password for SSH), and the host has no login of its own"},
		{"inspect", robotAccount(withInspection), robotHost("1"), map[string]any{"action": "inspect"}, adminToken, http.StatusAccepted, "", ""},
		{"power not a capability", robotAccount(func(a *v1alpha1.MeshiAccount) { a.Status.Capabilities = []string{"inventory", "describe"} }), robotHost("1"), map[string]any{"action": "power-on"}, adminToken, http.StatusUnprocessableEntity, CodeInvalid, "needs the power capability"},
		{"describe not a capability", robotAccount(func(a *v1alpha1.MeshiAccount) { a.Status.Capabilities = []string{"inventory", "power"} }), robotHost("1"), map[string]any{"action": "refresh"}, adminToken, http.StatusUnprocessableEntity, CodeInvalid, "needs the describe capability"},
		{"never synced", robotAccount(func(a *v1alpha1.MeshiAccount) { a.Status = v1alpha1.MeshiAccountStatus{} }), robotHost("1"), map[string]any{"action": "power-off-hard"}, adminToken, http.StatusAccepted, "", ""},
		{"paused", robotAccount(func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true }), robotHost("1"), map[string]any{"action": "reboot"}, adminToken, http.StatusConflict, CodeConflict, "meshiaccount default/robot-main is paused"},
		{"account gone", nil, robotHost("1"), map[string]any{"action": "reboot"}, adminToken, http.StatusConflict, CodeConflict, "meshiaccount default/robot-main of meshihost default/robot-main-1 is not there"},
		{"no host", robotAccount(), nil, map[string]any{"action": "reboot"}, adminToken, http.StatusNotFound, CodeNotFound, "meshihost default/robot-main-1 not found"},
		{"viewer", robotAccount(), robotHost("1"), map[string]any{"action": "reboot"}, viewerToken, http.StatusForbidden, CodeForbidden, "viewer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var objs []client.Object
			if tt.account != nil {
				objs = append(objs, tt.account)
			}
			if tt.host != nil {
				objs = append(objs, tt.host)
			}
			e := newEnv(t, objs...)
			rec := e.do(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", tt.token, tt.body)
			if tt.code != "" {
				expectError(t, rec, tt.status, tt.code, tt.part)
				if tt.host != nil {
					h := e.getHost("default", "robot-main-1")
					if h.Annotations[v1alpha1.AnnotationOperation] != tt.host.Annotations[v1alpha1.AnnotationOperation] {
						t.Error("a refused action changed the operation annotation")
					}
				}
				return
			}
			expectStatus(t, rec, tt.status)
			op := decode[OperationAnswer](t, rec).Operation
			body := tt.body.(map[string]any)
			if !operationID.MatchString(op.ID) || op.Action != body["action"] || op.State != "Pending" || op.RequestedBy != "token:admin" ||
				op.RequestedAt == nil || !op.RequestedAt.Equal(t0) || op.StartedAt != nil || op.FinishedAt != nil || op.Message != "" {
				t.Errorf("operation %+v", op)
			}
			if !strings.Contains(rec.Body.String(), `"startedAt":null`) {
				t.Errorf("answer %s, want startedAt null", rec.Body.String())
			}
			h := e.getHost("default", "robot-main-1")
			req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation])
			if err != nil {
				t.Fatalf("annotation: %v", err)
			}
			force, _ := body["force"].(bool)
			if req.ID != op.ID || req.Action != op.Action || req.RequestedBy != "token:admin" || !req.RequestedAt.Equal(t0) || req.Force != force {
				t.Errorf("request %+v, operation %+v", req, op)
			}
		})
	}
}

func TestActionIDsDiffer(t *testing.T) {
	e := newEnv(t, robotAccount(), robotHost("1"), robotHost("2"))
	a := decode[OperationAnswer](t, e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", map[string]any{"action": "refresh"}))
	b := decode[OperationAnswer](t, e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-2/actions", map[string]any{"action": "refresh"}))
	if a.Operation.ID == b.Operation.ID {
		t.Errorf("two operations with the ID %s", a.Operation.ID)
	}
	// The first is pending now.
	rec := e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", map[string]any{"action": "reboot"})
	expectError(t, rec, http.StatusConflict, CodeConflict, "not done yet")
}

func TestActionRaceEndsInConflict(t *testing.T) {
	// Another request writes its operation between this one's read and
	// write: the optimistic lock fails, the fresh read sees the request.
	raced := false
	funcs := interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if h, ok := obj.(*v1alpha1.MeshiHost); ok && !raced {
			raced = true
			fresh := &v1alpha1.MeshiHost{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(h), fresh); err != nil {
				return err
			}
			fresh.Annotations = map[string]string{v1alpha1.AnnotationOperation: v1alpha1.OperationRequest{ID: "aaaaaaaaaaaaaaaa", Action: "reset", RequestedAt: t0}.String()}
			if err := c.Update(ctx, fresh); err != nil {
				return err
			}
		}
		return c.Patch(ctx, obj, patch, opts...)
	}}
	e := newEnvWith(t, envConfig{interceptors: &funcs}, robotAccount(), robotHost("1"))
	rec := e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", map[string]any{"action": "reboot"})
	expectError(t, rec, http.StatusConflict, CodeConflict, "a reset request (id aaaaaaaaaaaaaaaa)")
	if v := e.getHost("default", "robot-main-1").Annotations[v1alpha1.AnnotationOperation]; !strings.Contains(v, "aaaaaaaaaaaaaaaa") {
		t.Errorf("annotation %q, want the other request's", v)
	}
}

// TestRequestedOperationShows: from the moment the API wrote a request,
// the host shows it as its lastOperation as the answer had it, in the
// detail, the list and the event stream, while the status keeps the
// operation before until the host controller takes the request up.
func TestRequestedOperationShows(t *testing.T) {
	previous := &v1alpha1.OperationStatus{
		ID: "1111111111111111", Action: "refresh", State: v1alpha1.OperationSucceeded, RequestedBy: "meshi",
		RequestedAt: mtime(t0.Add(-time.Hour)), StartedAt: mtime(t0.Add(-time.Hour)), FinishedAt: mtime(t0.Add(-time.Hour)),
	}
	e := newEnv(t, robotAccount(), robotHost("1", func(h *v1alpha1.MeshiHost) { h.Status.LastOperation = previous }))
	rec := e.admin(http.MethodPost, "/api/v1/hosts/default/robot-main-1/actions", map[string]any{"action": "reboot"})
	expectStatus(t, rec, http.StatusAccepted)
	answer := decode[OperationAnswer](t, rec).Operation
	want, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}

	rec = e.admin(http.MethodGet, "/api/v1/hosts/default/robot-main-1", nil)
	expectStatus(t, rec, http.StatusOK)
	if got, _ := json.Marshal(decode[HostDetail](t, rec).LastOperation); string(got) != string(want) {
		t.Errorf("detail's lastOperation %s, want the answer's %s", got, want)
	}
	rec = e.admin(http.MethodGet, "/api/v1/hosts?q=robot-main-1", nil)
	expectStatus(t, rec, http.StatusOK)
	if items := decode[HostList](t, rec).Items; len(items) != 1 {
		t.Fatalf("list %+v", items)
	} else if got, _ := json.Marshal(items[0].LastOperation); string(got) != string(want) {
		t.Errorf("list's lastOperation %s, want the answer's %s", got, want)
	}
	h := e.getHost("default", "robot-main-1")
	if h.Status.LastOperation == nil || h.Status.LastOperation.ID != previous.ID {
		t.Errorf("status.lastOperation %+v, want the previous one", h.Status.LastOperation)
	}
	data, ok := e.srv.encodeEvent(t.Context(), Event{Type: EventModified, Object: h})
	if !ok || !strings.Contains(string(data), `"lastOperation":`+string(want)) {
		t.Errorf("event %s, want lastOperation %s", data, want)
	}
}

// force needs hosts.force besides the route's hosts.operate: an operator
// cannot force an action, whatever the action and whether the host is
// claimed; an admin can. The operation names who asked.
func TestForceNeedsHostsForce(t *testing.T) {
	claimed := func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "team-a", Name: "md-0-abc"}
	}
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-a"}})
	ts.add("s-bob", "bob", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{"team-a"}})
	host := cloudHost("team-a", "cloud-a", "1", claimed)
	path := "/api/v1/hosts/team-a/" + host.Name + "/actions"
	for _, tt := range []struct {
		name, session string
		body          map[string]any
		status        int
		code          string
	}{
		{"operator forces power", "s-alice", map[string]any{"action": "reset", "force": true}, http.StatusForbidden, CodeForbidden},
		{"operator forces refresh", "s-alice", map[string]any{"action": "refresh", "force": true}, http.StatusForbidden, CodeForbidden},
		{"operator without force", "s-alice", map[string]any{"action": "refresh"}, http.StatusAccepted, ""},
		{"operator, claimed power", "s-alice", map[string]any{"action": "reset"}, http.StatusConflict, CodeConflict},
		{"admin forces power", "s-bob", map[string]any{"action": "reset", "force": true}, http.StatusAccepted, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnvWith(t, envConfig{opts: withSessions(ts)}, cloudAccount("team-a", "cloud-a"), host.DeepCopy())
			rec := e.as(tt.session, http.MethodPost, path, tt.body)
			if tt.code != "" {
				expectError(t, rec, tt.status, tt.code)
				if tt.code == CodeForbidden {
					d := decode[errorBody](t, rec).Error
					if d.Permission != string(authz.HostsForce) || d.Namespace != "team-a" {
						t.Errorf("permission %q namespace %q, want hosts.force team-a", d.Permission, d.Namespace)
					}
					denied := e.audit.Named(audit.AccessDenied)
					if len(denied) != 1 || denied[0].Details["permission"] != string(authz.HostsForce) {
						t.Errorf("access.denied events %+v, want one of hosts.force", denied)
					}
				}
				if a := e.getHost("team-a", host.Name).Annotations[v1alpha1.AnnotationOperation]; a != "" {
					t.Errorf("a refused action left the request %s", a)
				}
				return
			}
			expectStatus(t, rec, tt.status)
			op := decode[OperationAnswer](t, rec).Operation
			want := map[string]string{"s-alice": "user:alice", "s-bob": "user:bob"}[tt.session]
			if op.RequestedBy != want {
				t.Errorf("requestedBy %q, want %q", op.RequestedBy, want)
			}
		})
	}
}
