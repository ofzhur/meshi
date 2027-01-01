// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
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
			strings.HasPrefix(resource, "/") && verb != "get" || strings.HasPrefix(resource, "cluster.x-k8s.io/") && !slices.Contains([]string{"get", "list", "watch"}, verb) {
			t.Errorf("meshi may %s", what)
		}
	}
}

// TestNamespaceRight: a Role in a listed namespace lets meshi read the object of that
// namespace, and of no other one. In neither way meshi may list them.
func TestNamespaceRight(t *testing.T) {
	s := needAPIServer(t)
	for _, everywhere := range []bool{false, true} {
		t.Run(fmt.Sprintf("everywhere %v", everywhere), func(t *testing.T) {
			listed, other := s.namespace(t, "clusters"), s.namespace(t, "other")
			user := fmt.Sprintf("meshi-%d", s.users.Add(1))
			cfg, err := s.env.AddUser(user)
			must(t, err)
			s.grant(t, user, everywhere, "meshi-clusters", listed)
			c, err := client.New(cfg, client.Options{Scheme: s.scheme})
			must(t, err)
			read := func(name string) error { return c.Get(t.Context(), client.ObjectKey{Name: name}, &corev1.Namespace{}) }
			eventually(t, func() string { // (the API server takes a moment to see a new role)
				if err := read(listed); err != nil {
					return err.Error()
				}
				return ""
			})
			if err := read(other); everywhere && err != nil || !everywhere && !apierrors.IsForbidden(err) {
				t.Errorf("reading a namespace that is not listed: %v", err)
			}
			if err := c.List(t.Context(), &corev1.NamespaceList{}); !apierrors.IsForbidden(err) {
				t.Errorf("listing the namespaces: %v", err)
			}
		})
	}
}
