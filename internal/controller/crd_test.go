// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// dryRun creates obj with a server-side dry run: the API server checks it
// against the CRD's schema and rules and stores nothing, so the manager's
// informers never see an object their types cannot decode.
func (s *testSuite) dryRun(obj map[string]any) error {
	u := &unstructured.Unstructured{Object: obj}
	return s.c.Create(context.Background(), u, client.DryRunAll)
}

func accountObject(ns, name string, spec map[string]any) map[string]any {
	obj := map[string]any{
		"apiVersion": v1alpha1.GroupVersion.String(),
		"kind":       "MeshiAccount",
		"metadata":   map[string]any{"namespace": ns, "name": name},
	}
	if spec != nil {
		obj["spec"] = spec
	}
	return obj
}

func accountSpec(mutate func(map[string]any)) map[string]any {
	spec := map[string]any{"type": "hetzner-robot", "credentialsRef": map[string]any{"name": "robot-main-credentials"}}
	if mutate != nil {
		mutate(spec)
	}
	return spec
}

// TestAccountSyncIntervalValidation: the API server takes only what
// metav1.Duration decodes (a Go duration) and nothing under a minute. A
// value the typed informers cannot decode would stop meshi from seeing
// any account.
func TestAccountSyncIntervalValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	for _, v := range []string{"1m", "90s", "1h30m", "1.5h", "1h0m0s", "15m0s"} {
		err := s.dryRun(accountObject(ns, "robot-main", accountSpec(func(spec map[string]any) { spec["syncInterval"] = v })))
		if err != nil {
			t.Errorf("syncInterval %q refused: %v", v, err)
		}
	}
	for _, v := range []string{"1d", "2w", "3 days", "2 weeks", "-5m", "30s", "0s", "", "soon"} {
		err := s.dryRun(accountObject(ns, "robot-main", accountSpec(func(spec map[string]any) { spec["syncInterval"] = v })))
		if err == nil {
			t.Errorf("syncInterval %q accepted", v)
		}
	}
}

// TestAccountHostLabelsValidation: hostLabels takes valid label keys only,
// no key under meshi's domain, and values of at most 63 characters. (A
// pattern on the values would go over the API server's cost budget for
// rules, map values having no length limit; the API and the sync worker
// check them.)
func TestAccountHostLabelsValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	for _, labels := range []map[string]any{
		{"env": "prod"},
		{"example.com/env": "prod", "notmeshi.zhurko.de/x": "y", "team": ""},
		{"a.b-c.d/Some_Name.1": "Value_1.x-y"},
	} {
		err := s.dryRun(accountObject(ns, "robot-main", accountSpec(func(spec map[string]any) { spec["hostLabels"] = labels })))
		if err != nil {
			t.Errorf("hostLabels %v refused: %v", labels, err)
		}
	}
	tooMany := map[string]any{}
	for i := range 65 {
		tooMany[fmt.Sprintf("label-%d", i)] = "x"
	}
	for _, labels := range []map[string]any{
		{v1alpha1.LabelAccount: "hijack"},
		{"x.meshi.zhurko.de/foo": "bar"},
		{v1alpha1.Domain: "x"},
		{"bad key": "v"},
		{"/env": "v"},
		{"Example.com/env": "v"},
		{"env": "0123456789012345678901234567890123456789012345678901234567890123"},
		tooMany,
	} {
		err := s.dryRun(accountObject(ns, "robot-main", accountSpec(func(spec map[string]any) { spec["hostLabels"] = labels })))
		if err == nil {
			t.Errorf("hostLabels %v accepted", labels)
		}
	}
}

// TestAccountRescueValidation: an account requires that its servers wait in
// the rescue system only while acquisition is on; the question may be open.
func TestAccountRescueValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	for _, tt := range []struct {
		acquisition map[string]any
		why         string
	}{
		{map[string]any{"enabled": true, "rescue": map[string]any{"required": true, "trustFirstHostKey": true}}, ""},
		{map[string]any{"enabled": true, "rescue": map[string]any{"trustFirstHostKey": true}}, ""},
		{map[string]any{"enabled": true, "rescue": map[string]any{}}, ""},
		{map[string]any{"enabled": false, "rescue": map[string]any{"required": false}}, ""},
		{map[string]any{"rescue": map[string]any{"trustFirstHostKey": true}}, ""},
		{map[string]any{"rescue": map[string]any{"required": true}}, "rescue.required needs enabled: a host is acquired before it is Available"},
		{map[string]any{"enabled": false, "rescue": map[string]any{"required": true}}, "rescue.required needs enabled: a host is acquired before it is Available"},
		{map[string]any{"enabled": true, "rescue": map[string]any{"required": "yes"}}, "required"},
	} {
		err := s.dryRun(accountObject(ns, "robot-main", accountSpec(func(spec map[string]any) { spec["acquisition"] = tt.acquisition })))
		if tt.why == "" && err != nil {
			t.Errorf("acquisition %v refused: %v", tt.acquisition, err)
		}
		if tt.why != "" && (err == nil || !strings.Contains(err.Error(), tt.why)) {
			t.Errorf("acquisition %v: %v, want %q", tt.acquisition, err, tt.why)
		}
	}
}

// TestSpecRequired: neither kind is taken without a spec.
func TestSpecRequired(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	if err := s.dryRun(accountObject(ns, "robot-main", nil)); err == nil {
		t.Error("a MeshiAccount without a spec was accepted")
	}
	host := map[string]any{
		"apiVersion": v1alpha1.GroupVersion.String(),
		"kind":       "MeshiHost",
		"metadata":   map[string]any{"namespace": ns, "name": "robot-main-2345601"},
	}
	if err := s.dryRun(host); err == nil {
		t.Error("a MeshiHost without a spec was accepted")
	}
	host["spec"] = map[string]any{"accountRef": map[string]any{"name": "robot-main"}, "serverID": "2345601"}
	if err := s.dryRun(host); err != nil {
		t.Errorf("a MeshiHost with a spec was refused: %v", err)
	}
}

// TestHostPriceAndSinceValidation: spec.price takes a decimal string, a
// three-letter currency and month or hour, all three; spec.since takes a
// date. kubectl writes these, so the CRD checks them: an unquoted amount
// in YAML is a number and is refused, and a date and time without a
// zone, which a date-time field would take and metav1.Time could not
// decode, is no date.
func TestHostPriceAndSinceValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	host := func(spec map[string]any) map[string]any {
		base := map[string]any{"accountRef": map[string]any{"name": "robot-main"}, "serverID": "2345601"}
		for k, v := range spec {
			base[k] = v
		}
		return map[string]any{
			"apiVersion": v1alpha1.GroupVersion.String(),
			"kind":       "MeshiHost",
			"metadata":   map[string]any{"namespace": ns, "name": "robot-main-2345601"},
			"spec":       base,
		}
	}
	price := func(amount any, currency, period string) map[string]any {
		return map[string]any{"price": map[string]any{"amount": amount, "currency": currency, "period": period}}
	}
	for _, spec := range []map[string]any{
		price("39.00", "EUR", "month"),
		price("0", "USD", "hour"),
		price("0.000001", "EUR", "hour"),
		price("999999999.999999", "EUR", "month"),
		{"since": "2024-02-29"},
		{"since": "2024-03-01", "price": map[string]any{"amount": "49.5", "currency": "EUR", "period": "month"}},
	} {
		if err := s.dryRun(host(spec)); err != nil {
			t.Errorf("spec %v refused: %v", spec, err)
		}
	}
	for _, spec := range []map[string]any{
		price(39.9, "EUR", "month"), // unquoted in YAML: a number
		price(39, "EUR", "month"),
		price("39,90", "EUR", "month"),
		price("-1", "EUR", "month"),
		price("1234567890", "EUR", "month"),
		price("1.1234567", "EUR", "month"),
		price("39.00", "eur", "month"),
		price("39.00", "EURO", "month"),
		price("39.00", "EUR", "week"),
		{"price": map[string]any{"amount": "39.00", "currency": "EUR"}},
		{"price": map[string]any{"amount": "39.00", "period": "month"}},
		{"price": map[string]any{"currency": "EUR", "period": "month"}},
		{"since": "2024-03-01T00:00:00"},
		{"since": "2024-03-01T00:00:00Z"},
		{"since": "2023-02-29"},
		{"since": "01.03.2024"},
		{"since": "2024-3-1"},
		{"since": 20240301},
	} {
		if err := s.dryRun(host(spec)); err == nil {
			t.Errorf("spec %v accepted", spec)
		}
	}
}

// TestHostServerNameSelectable: the CRD lets field selectors take a
// host's server name (kubectl get mhost --field-selector
// status.provider.serverName=web-1), which may repeat across accounts,
// and no other status field.
func TestHostServerNameSelectable(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	server := func(id int64, name string) fakehetzner.CloudServer {
		return fakehetzner.CloudServer{ID: id, Name: name, Type: "cx22", Location: "fsn1", IPv4: "198.51.100.40", IPv6Net: "2001:db8:c3:1::/64", Image: "debian-12"}
	}
	s.cloudAccount(t, ns, "cloud-main", []fakehetzner.CloudServer{server(52000101, "web-1"), server(52000102, "db-1")}, nil)
	s.cloudAccount(t, ns, "cloud-b", []fakehetzner.CloudServer{server(52000201, "web-1")}, nil)

	byServerName := func(name string) ([]string, error) {
		var list v1alpha1.MeshiHostList
		if err := s.c.List(context.Background(), &list, client.InNamespace(ns), client.MatchingFields{"status.provider.serverName": name}); err != nil {
			return nil, err
		}
		var names []string
		for _, h := range list.Items {
			names = append(names, h.Name)
		}
		slices.Sort(names)
		return names, nil
	}
	// The names that match first: once they have, all three hosts exist.
	for _, want := range []struct {
		name  string
		hosts []string
	}{
		{"web-1", []string{v1alpha1.HostName("cloud-b", "52000201"), v1alpha1.HostName("cloud-main", "52000101")}},
		{"db-1", []string{v1alpha1.HostName("cloud-main", "52000102")}},
	} {
		eventually(t, "hosts of server name "+want.name, func() error {
			got, err := byServerName(want.name)
			if err != nil {
				return err
			}
			if !slices.Equal(got, want.hosts) {
				return fmt.Errorf("hosts %v, want %v", got, want.hosts)
			}
			return nil
		})
	}
	// A name no server has finds none of them.
	if got, err := byServerName("web-2"); err != nil || len(got) != 0 {
		t.Errorf("hosts of server name web-2: %v, %v, want none", got, err)
	}

	var list v1alpha1.MeshiHostList
	err := s.c.List(context.Background(), &list, client.InNamespace(ns), client.MatchingFields{"status.phase": "Available"})
	if err == nil || !strings.Contains(err.Error(), "field label not supported") {
		t.Errorf("a field selector on status.phase: %v, want field label not supported", err)
	}
}

// TestHostArchiveValidation: spec.archive's limits, and an archived host
// cannot be claimed.
func TestHostArchiveValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	host := func(spec map[string]any) map[string]any {
		base := map[string]any{"accountRef": map[string]any{"name": "robot-main"}, "serverID": "2345601"}
		for k, v := range spec {
			base[k] = v
		}
		return map[string]any{
			"apiVersion": v1alpha1.GroupVersion.String(),
			"kind":       "MeshiHost",
			"metadata":   map[string]any{"namespace": ns, "name": "robot-main-2345601"},
			"spec":       base,
		}
	}
	archive := func(mutate func(map[string]any)) map[string]any {
		a := map[string]any{"archivedAt": "2026-12-15T10:00:00Z"}
		if mutate != nil {
			mutate(a)
		}
		return map[string]any{"archive": a}
	}
	for _, spec := range []map[string]any{
		archive(nil),
		archive(func(a map[string]any) {
			a["reason"] = strings.Repeat("r", 1024)
			a["archivedBy"] = "token:admin"
			a["price"] = map[string]any{"amount": "39.9000", "currency": "EUR", "period": "month"}
			a["priceSource"] = "provider"
			a["since"] = "2024-03-01"
			a["sinceSource"] = "manual"
		}),
	} {
		if err := s.dryRun(host(spec)); err != nil {
			t.Errorf("spec %.200v refused: %v", spec, err)
		}
	}
	for _, spec := range []map[string]any{
		{"archive": map[string]any{"reason": "no time"}},
		archive(func(a map[string]any) { a["reason"] = strings.Repeat("r", 1025) }),
		archive(func(a map[string]any) { a["priceSource"] = "isp" }),
		archive(func(a map[string]any) { a["sinceSource"] = "creation" }),
		archive(func(a map[string]any) { a["since"] = "2024-03-01T00:00:00Z" }),
	} {
		if err := s.dryRun(host(spec)); err == nil {
			t.Errorf("spec %.200v accepted", spec)
		}
	}
	claimed := archive(nil)
	claimed["consumerRef"] = map[string]any{"kind": "MeshiMachine", "name": "m-1"}
	if err := s.dryRun(host(claimed)); err == nil || !strings.Contains(err.Error(), "an archived host cannot be claimed") {
		t.Errorf("an archived, claimed host: %v", err)
	}
}

// TestHostHoldValidation: spec.hold's limits; a held host can be neither
// claimed nor archived.
func TestHostHoldValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	host := func(hold map[string]any, more ...map[string]any) map[string]any {
		spec := map[string]any{"accountRef": map[string]any{"name": "robot-main"}, "serverID": "2345601", "hold": hold}
		for _, m := range more {
			for k, v := range m {
				spec[k] = v
			}
		}
		return map[string]any{
			"apiVersion": v1alpha1.GroupVersion.String(),
			"kind":       "MeshiHost",
			"metadata":   map[string]any{"namespace": ns, "name": "robot-main-2345601"},
			"spec":       spec,
		}
	}
	hold := func(k string, v any) map[string]any { return map[string]any{"reason": "InUse", k: v} }
	for _, h := range []map[string]any{
		{"reason": "InUse"},
		{"reason": "Install"},
		// a later release's reason passes: the CRD lists none
		{"reason": strings.Repeat("R", 32)},
		{"reason": "InUse", "operationID": strings.Repeat("a", 64), "by": strings.Repeat("ü", 256), "at": "2026-12-17T10:00:00Z", "note": strings.Repeat("ü", 256)},
		hold("note", ""),
		hold("note", `runs "the old shop"`),
	} {
		if err := s.dryRun(host(h)); err != nil {
			t.Errorf("hold %.200v refused: %v", h, err)
		}
	}
	for _, h := range []map[string]any{
		{},
		{"note": "no reason"},
		{"reason": ""},
		{"reason": "inUse"},
		{"reason": "In use"},
		{"reason": strings.Repeat("R", 33)},
		hold("operationID", strings.Repeat("a", 65)),
		hold("by", strings.Repeat("b", 257)),
		hold("at", "yesterday"),
		hold("note", strings.Repeat("n", 257)),
		hold("note", "two\nlines"),
		hold("note", "an escape \x1b[31m"),
		hold("note", "a C1 control \u0085"),
	} {
		if err := s.dryRun(host(h)); err == nil {
			t.Errorf("hold %.200q accepted", h)
		}
	}
	inUse := map[string]any{"reason": "InUse"}
	if err := s.dryRun(host(inUse, map[string]any{"maintenance": true})); err != nil {
		t.Errorf("a held host in maintenance: %v", err)
	}
	if err := s.dryRun(host(inUse, map[string]any{"consumerRef": map[string]any{"kind": "MeshiMachine", "name": "m-1"}})); err == nil ||
		!strings.Contains(err.Error(), "a claimed host cannot be held, but for an install") {
		t.Errorf("a held, claimed host: %v", err)
	}
	// (as a backup of Kubernetes puts it back)
	if err := s.dryRun(host(map[string]any{"reason": "Install"}, map[string]any{"consumerRef": map[string]any{"kind": "MeshiMachine", "name": "m-1"}})); err != nil {
		t.Errorf("a claimed host, held for its install: %v", err)
	}
	if err := s.dryRun(host(inUse, map[string]any{"archive": map[string]any{"archivedAt": "2026-12-15T10:00:00Z"}})); err == nil ||
		!strings.Contains(err.Error(), "a held host cannot be archived; release it first") {
		t.Errorf("a held, archived host: %v", err)
	}
}

// TestHostLoginValidation: spec.login's defaults and limits, and that a
// password cannot be asked for without the host key it goes to.
func TestHostLoginValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	const hostKey = "SHA256:n4bQgYhMfWWaL+qgxVrQFaO/TxsrC4Is0V1sFbDwCgg"
	host := func(login map[string]any) map[string]any {
		return map[string]any{
			"apiVersion": v1alpha1.GroupVersion.String(),
			"kind":       "MeshiHost",
			"metadata":   map[string]any{"namespace": ns, "name": "robot-main-2345601"},
			"spec":       map[string]any{"accountRef": map[string]any{"name": "robot-main"}, "serverID": "2345601", "login": login},
		}
	}
	password := func(hostKey any) map[string]any { return map[string]any{"auth": "Password", "hostKey": hostKey} }

	stored := &unstructured.Unstructured{Object: host(map[string]any{})}
	if err := s.c.Create(context.Background(), stored, client.DryRunAll); err != nil {
		t.Fatalf("an empty login refused: %v", err)
	}
	got, _, err := unstructured.NestedMap(stored.Object, "spec", "login")
	if err != nil || len(got) != 3 || got["user"] != "root" || got["port"] != int64(22) || got["auth"] != "AccountKey" {
		t.Errorf("an empty login is stored as %v (%v)", got, err)
	}

	for _, l := range []map[string]any{
		{"user": "debian", "port": 2222},
		{"auth": "Key"},
		{"auth": "Key", "hostKey": hostKey},
		{"auth": "AccountKey", "hostKey": ""},
		password(hostKey),
		{"user": "a", "port": 1},
		{"user": strings.Repeat("ü", 64), "port": 65535},
		{"user": `CORP\admin+x@example.com`},
	} {
		if err := s.dryRun(host(l)); err != nil {
			t.Errorf("login %.200v refused: %v", l, err)
		}
	}
	for _, l := range []map[string]any{
		{"user": ""},
		{"user": strings.Repeat("u", 65)},
		{"user": "two words"},
		{"user": "root "},
		{"user": "a\ttab"},
		{"user": "two\nlines"},
		{"user": "a wide\u2003space"},
		{"user": "no\u00a0break"},
		{"user": "an escape\x1b"},
		{"user": "a C1 control\u0085"},
		{"port": 0},
		{"port": -1},
		{"port": 65536},
		{"port": "22"},
		{"auth": ""},
		{"auth": "password"},
		{"auth": "None"},
		{"auth": "Key", "hostKey": strings.TrimPrefix(hostKey, "SHA256:")},
		{"auth": "Key", "hostKey": hostKey + "="},
		{"auth": "Key", "hostKey": hostKey[:len(hostKey)-1]},
		{"auth": "Key", "hostKey": " " + hostKey},
		{"auth": "Key", "hostKey": hostKey + "\n"},
		{"auth": "Key", "hostKey": strings.ToLower(hostKey)},
		{"auth": "Key", "hostKey": "MD5:16:27:ac:a5:76:28:2d:36:63:1b:56:4d:eb:df:a6:48"},
	} {
		if err := s.dryRun(host(l)); err == nil {
			t.Errorf("login %.200q accepted", l)
		}
	}
	for _, l := range []map[string]any{{"auth": "Password"}, password("")} {
		if err := s.dryRun(host(l)); err == nil || !strings.Contains(err.Error(), "a password needs hostKey: it goes only to a host key that somebody confirmed") {
			t.Errorf("login %v: %v", l, err)
		}
	}
}

// TestHostHistoryValidation: status.phase and the history's types are
// checked for their form, not against a list, so that a later release's
// phases and entries pass an older CRD; the history holds 100 entries.
func TestHostHistoryValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	ctx := context.Background()
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-2345601"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345601"},
	}
	if err := s.c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	status := func(st map[string]any) error {
		data, err := json.Marshal(map[string]any{"status": st})
		if err != nil {
			t.Fatal(err)
		}
		return s.c.Status().Patch(ctx, h.DeepCopy(), client.RawPatch(types.MergePatchType, data), client.DryRunAll)
	}
	entry := func(typ string) map[string]any { return map[string]any{"time": "2026-12-15T10:00:00Z", "type": typ} }
	entries := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = entry("Operation")
		}
		return out
	}
	for _, st := range []map[string]any{
		{"phase": "Archived"},
		{"phase": "Retired"},
		{"history": entries(100)},
		{"history": []any{entry("Discovered"), entry("Installed"), map[string]any{
			"time": "2026-12-15T10:00:00Z", "type": "Archived", "by": "token:admin", "message": strings.Repeat("m", 1024),
		}}},
	} {
		if err := status(st); err != nil {
			t.Errorf("status %.200v refused: %v", st, err)
		}
	}
	for _, st := range []map[string]any{
		{"phase": "archived"},
		{"phase": "Retired soon"},
		{"history": entries(101)},
		{"history": []any{entry("bad type")}},
		{"history": []any{map[string]any{"type": "Discovered"}}},
		{"history": []any{map[string]any{"time": "2026-12-15T10:00:00Z", "type": "Archived", "message": strings.Repeat("m", 1025)}}},
	} {
		if err := status(st); err == nil {
			t.Errorf("status %.200v accepted", st)
		}
	}
}

// TestHostWaitingValidation: what status.waiting takes. A later release's state
// or word for the system that runs passes; the limits are the ones that meshi cuts its texts to, and the host key
// is one line.
func TestHostWaitingValidation(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	ctx := context.Background()
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-2345601"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-main"}, ServerID: "2345601"},
	}
	if err := s.c.Create(ctx, h); err != nil {
		t.Fatal(err)
	}
	waiting := func(k string, v any) map[string]any {
		w := map[string]any{"state": "Ready", "since": "2026-12-23T18:40:12Z"}
		if w[k] = v; v == nil {
			delete(w, k)
		}
		return w
	}
	try := func(w map[string]any) error {
		data, err := json.Marshal(map[string]any{"status": map[string]any{"waiting": w}})
		if err != nil {
			t.Fatal(err)
		}
		return s.c.Status().Patch(ctx, h.DeepCopy(), client.RawPatch(types.MergePatchType, data), client.DryRunAll)
	}
	for _, w := range []map[string]any{
		waiting("state", "Ready"),
		waiting("state", "NoAnswer"),
		waiting("state", "NotThere"),
		waiting("state", "Moving"),
		waiting("runs", "Rescue"),
		waiting("runs", "Unknown"),
		waiting("runs", "Leaving"),
		waiting("runs", "Moving"),
		waiting("message", strings.Repeat("m", v1alpha1.MaxWaitingMessage)),
		waiting("by", strings.Repeat("b", v1alpha1.MaxWaitingBy)),
		waiting("operationID", strings.Repeat("a", v1alpha1.MaxWaitingOperationID)),
		waiting("hostKey", "ssh-ed25519 "+strings.Repeat("A", v1alpha1.MaxWaitingHostKey-len("ssh-ed25519 "))),
		waiting("key", "SHA256:"+strings.Repeat("A", 43)),
		waiting("readyAt", "2026-12-23T19:10:12Z"),
	} {
		if err := try(w); err != nil {
			t.Errorf("waiting %.200v refused: %v", w, err)
		}
	}
	for _, w := range []map[string]any{
		waiting("state", nil),
		waiting("state", ""),
		waiting("state", "ready"),
		waiting("state", "Not there"),
		waiting("state", strings.Repeat("R", 33)),
		waiting("runs", ""),
		waiting("runs", "rescue"),
		waiting("runs", "Not known"),
		waiting("runs", strings.Repeat("R", 33)),
		waiting("runs", true),
		waiting("since", nil),
		waiting("since", "yesterday"),
		waiting("message", strings.Repeat("m", v1alpha1.MaxWaitingMessage+1)),
		waiting("by", strings.Repeat("b", v1alpha1.MaxWaitingBy+1)),
		waiting("operationID", strings.Repeat("a", v1alpha1.MaxWaitingOperationID+1)),
		waiting("address", strings.Repeat("1", 65)),
		waiting("hostKey", strings.Repeat("A", v1alpha1.MaxWaitingHostKey+1)),
		waiting("hostKey", "ssh-ed25519 AAAA\nssh-ed25519 BBBB"),
		waiting("key", strings.Repeat("A", 65)),
		waiting("readyAt", "soon"),
	} {
		if err := try(w); err == nil {
			t.Errorf("waiting %.200v accepted", w)
		}
	}
}
