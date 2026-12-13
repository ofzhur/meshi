// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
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
