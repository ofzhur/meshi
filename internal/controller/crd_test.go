// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
