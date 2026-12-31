// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"fmt"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// TestClosedNamespace: where meshi's rights are a Role in each listed namespace, one of them
// may lack it, for example since somebody deleted that namespace. meshi looks after the
// others from its start on, says once which one it may not read, and goes on there when it
// may, without a restart.
func TestClosedNamespace(t *testing.T) {
	_, profiles := storage(t)
	s := needAPIServer(t)
	r := &running{apiServer: s, stock: s.namespace(t, "inventory"), listed: s.namespace(t, "clusters"), closed: s.namespace(t, "clusters-closed")}
	cluster := func(ns, name string) *v1alpha1.MeshiCluster {
		mc := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
		must(t, s.admin.Create(t.Context(), mc))
		return mc
	}
	looked := func(mc *v1alpha1.MeshiCluster) {
		t.Helper()
		r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonWaitingForCluster)
	}
	said := func(text string, times int) {
		t.Helper()
		eventually(t, func() string {
			if lines := r.logs.with(text); len(lines) != times {
				return fmt.Sprintf("the log has %q, want %d of them", lines, times)
			}
			return ""
		})
	}
	const not, again = "meshi does not look after the clusters of a listed namespace", "meshi looks after the clusters of a listed namespace again"

	open, closed := cluster(r.listed, "first"), cluster(r.closed, "first")
	r.start(t, false, profiles, r.closed, r.listed)
	looked(open)
	said(not, 1)
	stays(t, func() string {
		must(t, s.admin.Get(t.Context(), client.ObjectKeyFromObject(closed), closed))
		if lines := r.logs.with(not); len(lines) != 1 || len(closed.Status.Conditions) > 0 {
			return fmt.Sprintf("a namespace that meshi may not read: %q, %+v", lines, closed.Status)
		}
		return ""
	})

	r.grant(t, r.user, false, "meshi-clusters", r.closed)
	looked(closed)
	said(again, 1)

	// the Role goes while meshi runs
	must(t, s.admin.DeleteAllOf(t.Context(), &rbacv1.RoleBinding{}, client.InNamespace(r.closed)))
	said(not, 2)
	looked(cluster(r.listed, "second"))
}
