// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// flat is what rules allow: "get cluster.x-k8s.io/machines" and so on.
func flat(t *testing.T, rules []rbacv1.PolicyRule) []string {
	t.Helper()
	out := map[string]bool{}
	for _, r := range rules {
		if len(r.ResourceNames)+len(r.NonResourceURLs) > 0 {
			t.Errorf("a rule for single names: %+v", r)
		}
		for _, group := range r.APIGroups {
			for _, resource := range r.Resources {
				for _, verb := range r.Verbs {
					out[verb+" "+group+"/"+resource] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// TestChartRights: the chart gives what config/rbac says, in both of its forms, as both use
// the one template; and that is no more than a cluster needs.
func TestChartRights(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("..", "..", "charts", "meshi", "templates", "_helpers.tpl"))
	must(t, err)
	_, after, ok := strings.Cut(string(text), `{{- define "meshi.clusterRules" -}}`)
	block, _, ends := strings.Cut(after, "{{- end }}")
	if !ok || !ends {
		t.Fatal(`the chart has no template "meshi.clusterRules"`)
	}
	var chart []rbacv1.PolicyRule
	must(t, yaml.UnmarshalStrict([]byte(block), &chart))
	got, want := flat(t, chart), flat(t, rules(t, "meshi-clusters"))
	if !slices.Equal(got, want) {
		t.Errorf("the chart gives %q, config/rbac has %q", got, want)
	}
	for _, what := range got {
		verb, resource, _ := strings.Cut(what, " ")
		if verb == "create" || strings.HasPrefix(verb, "delete") || verb == "*" || strings.Contains(resource, "*") ||
			resource == "/secrets" && verb != "get" || strings.HasPrefix(resource, "cluster.x-k8s.io/") && !slices.Contains([]string{"get", "list", "watch"}, verb) {
			t.Errorf("meshi may %s", what)
		}
	}
}
