// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// sweeps has meshi look for claims that nobody cares for, and returns what node-1 says then.
func (b *bench) sweeps(t *testing.T) *metav1.Condition {
	t.Helper()
	c := &consumers{hosts: b.r.claims.hosts, claims: b.r.claims, objects: caches{b}, live: b.meshi, namespace: b.listed, log: b.logs.logger()}
	must(t, c.look(t.Context()))
	return meta.FindStatusCondition(b.host(t, "node-1").Status.Conditions, v1alpha1.ConditionConsumerFound)
}

// TestConsumerFound: a host whose machine is gone says so, with what a person can do, and
// nothing is done to its server. A host whose claim somebody cares for says nothing.
func TestConsumerFound(t *testing.T) {
	_, profiles := storage(t)
	gone := func(t *testing.T, b *bench, mm *v1alpha1.MeshiMachine, reason, words string) {
		t.Helper()
		for range 3 {
			c := b.sweeps(t)
			if c == nil || c.Status != metav1.ConditionFalse || c.Reason != reason || !strings.Contains(c.Message, words) ||
				!strings.Contains(c.Message, `patch meshihost node-1 --type merge -p '{"spec":{"giveBack":{"disks":"Erase","by":"<your name>","provisioned":true}}}'`) {
				t.Fatalf("the host says %+v", c)
			}
			b.look(t)
		}
		b.untouched(t, mm)
		events := b.audit.Named(audit.HostConsumerGone)
		if len(events) != 1 || events[0].Target.Name != "node-1" || events[0].Details["consumer"] != mm.Namespace+"/"+mm.Name {
			t.Errorf("the audit log has %+v", events)
		}
	}
	t.Run("all is well", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		if c := b.sweeps(t); c != nil {
			t.Errorf("a free host says %+v", c)
		}
		_, mm := b.worker(t, "first-workers-1", nil)
		for range 12 {
			b.look(t)
			if c := b.sweeps(t); c != nil {
				t.Fatalf("the host says %+v", c)
			}
		}
		b.until(t, b.runs(t, mm))
		if events := b.audit.Named(audit.HostConsumerGone); len(events) > 0 {
			t.Errorf("the audit log has %+v", events)
		}
	})
	t.Run("the machine is gone, and a person gives the server back", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		_, mm := b.ran(t, nil)
		b.torn(t, mm)
		gone(t, b, mm, v1alpha1.ReasonConsumerGone, "its machine "+b.listed+"/first-workers-1 is gone, and nothing was erased: the server may still run it")
		b.orders(t, "node-1")
		if c := b.sweeps(t); c != nil {
			t.Errorf("a host that is being given back says %+v", c)
		}
		b.until(t, b.given(t, "node-1"))
		if c := b.sweeps(t); c != nil {
			t.Errorf("a host that went back says %+v", c)
		}
	})
	t.Run("its Machine is gone, and both come back", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.torn(t, m)
		gone(t, b, mm, v1alpha1.ReasonConsumerGone, "is gone, and nothing was erased")
		b.restores(t, m, mm, true)
		b.look(t)
		if c := b.sweeps(t); c != nil {
			t.Errorf("the machine is back, and the host says %+v", c)
		}
	})
	t.Run("its claim ended meanwhile", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		_, mm := b.ran(t, nil)
		b.torn(t, mm)
		gone(t, b, mm, v1alpha1.ReasonConsumerGone, "is gone")
		change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Finalizers = nil, nil })
		if c := b.sweeps(t); c != nil {
			t.Errorf("a host that nobody has says %+v", c)
		}
	})
	t.Run("a second host names the machine", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-2", "2345679"))
		_, mm := b.ran(t, nil)
		if mm.Status.HostRef.Name != "node-1" {
			t.Fatalf("the machine has %+v", mm.Status.HostRef)
		}
		b.side.change(func(s *hostSide) { s.holds = true })
		change(t, b.apiServer, b.host(t, "node-2"), func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = refOf(mm) })
		if c := b.sweeps(t); c != nil {
			t.Errorf("the host of the machine says %+v", c)
		}
		c := meta.FindStatusCondition(b.host(t, "node-2").Status.Conditions, v1alpha1.ConditionConsumerFound)
		if c == nil || c.Reason != v1alpha1.ReasonConsumerElsewhere || !strings.Contains(c.Message, "has another host") {
			t.Errorf("the other host says %+v", c)
		}
	})
	t.Run("a machine of a namespace that is not listed", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		node := freeServer(t, "node-1", "2345678")
		node.host.Spec.ConsumerRef = &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: "clusters-other", Name: "other-1"}
		b.add(t, node)
		if c := b.sweeps(t); c != nil {
			t.Errorf("the host says %+v", c)
		}
	})
}

// TestTakenOffTheList: the servers of a namespace that is not listed any more run on, and
// nobody looks after its machines. One that is given back goes on, and a person can order
// that. Once the namespace is listed again all goes on as before.
func TestTakenOffTheList(t *testing.T) {
	_, profiles := storage(t)
	s := needAPIServer(t)
	r := &running{apiServer: s, stock: s.namespace(t, "inventory"), listed: s.namespace(t, "clusters")}
	other := s.namespace(t, "clusters-other")
	ctx := t.Context()
	r.add(t, freeServer(t, "node-1", "2345678"))
	r.add(t, freeServer(t, "node-2", "2345679"))
	hosts := r.hosts(t)
	r.ready(t, "first")
	first := running{apiServer: s, stock: r.stock, listed: r.listed}
	first.start(t, false, profiles, r.listed)
	m1, mm1 := r.worker(t, "first-workers-1", nil)
	r.says(t, mm1, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonInstalled)
	m2, mm2 := r.worker(t, "first-workers-2", nil)
	r.says(t, mm2, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonInstalled)
	first.ends(t)

	second := running{apiServer: s, stock: r.stock, listed: other}
	second.start(t, false, profiles, other)
	eventually(t, func() string {
		if lines := second.logs.with("not listed for clusters has servers"); len(lines) != 1 || !strings.Contains(lines[0], `"namespace"="`+r.listed+`" "servers"=2`) {
			return fmt.Sprintf("the log has %q", lines)
		}
		return ""
	})
	r.goes(t, m1, mm1)
	stays(t, func() string {
		if len(hosts.ordered()) > 0 || !r.now(t, mm1) {
			return "a machine of a namespace that is not listed went"
		}
		return ""
	})
	node := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: r.stock, Name: mm1.Status.HostRef.Name}}
	change(t, s, node, func(h *v1alpha1.MeshiHost) {
		h.Spec.GiveBack = &v1alpha1.HostGiveBack{Disks: v1alpha1.GiveBackErase, By: "anna", Provisioned: true}
	})
	eventually(t, func() string {
		if r.now(t, node); node.Spec.ConsumerRef != nil {
			return "the host did not go back"
		}
		return ""
	})
	for _, what := range second.asked.list() {
		if strings.HasSuffix(what, " "+r.listed) {
			t.Errorf("meshi asked for something in a namespace that is not listed: %s", what)
		}
	}
	second.ends(t)

	third := running{apiServer: s, stock: r.stock, listed: r.listed}
	third.start(t, false, profiles, r.listed)
	eventually(t, func() string {
		if r.now(t, mm1) {
			return fmt.Sprintf("the machine is still there: %+v", mm1.Status)
		}
		return ""
	})
	must(t, s.admin.Get(ctx, client.ObjectKeyFromObject(mm2), mm2))
	if orders := hosts.ordered(); len(orders) != 1 || !meta.IsStatusConditionTrue(mm2.Status.Conditions, v1alpha1.ConditionReady) {
		t.Errorf("the other machine is %+v, and the orders are %+v", mm2.Status, orders)
	}
	// and a claim that nobody cares for is told of by a meshi that runs, without being asked
	r.torn(t, mm2)
	r.torn(t, m2)
	node = &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: r.stock, Name: mm2.Status.HostRef.Name}}
	eventually(t, func() string {
		r.now(t, node)
		if c := meta.FindStatusCondition(node.Status.Conditions, v1alpha1.ConditionConsumerFound); c == nil || c.Reason != v1alpha1.ReasonConsumerGone {
			return fmt.Sprintf("the host says %+v", c)
		}
		return ""
	})
	third.ends(t)

	// nobody keeps it up to date where the namespace is not listed: so it goes
	fourth := running{apiServer: s, stock: r.stock, listed: other}
	fourth.start(t, false, profiles, other)
	eventually(t, func() string {
		r.now(t, node)
		if c := meta.FindStatusCondition(node.Status.Conditions, v1alpha1.ConditionConsumerFound); c != nil || node.Spec.ConsumerRef == nil {
			return fmt.Sprintf("the host says %+v, and its claim is %+v", c, node.Spec.ConsumerRef)
		}
		return ""
	})
	if orders := hosts.ordered(); len(orders) != 1 {
		t.Errorf("the orders are %+v", orders)
	}
}

// TestTwoManagers: two processes that both look after the same machines, as it can be for a
// moment when the leader changes, and a few servers for many machines. No machine gets two,
// and nothing is asked for twice under one name.
func TestTwoManagers(t *testing.T) {
	_, profiles := storage(t)
	s := needAPIServer(t)
	r := &running{apiServer: s, stock: s.namespace(t, "inventory"), listed: s.namespace(t, "clusters")}
	for i := range 4 {
		r.add(t, freeServer(t, fmt.Sprintf("node-%d", i), fmt.Sprintf("234567%d", i)))
	}
	r.ready(t, "first")
	hosts := r.hosts(t)
	var machines []*clusterv1.Machine
	var all []*v1alpha1.MeshiMachine
	for i := range 6 {
		m, mm := r.worker(t, fmt.Sprintf("first-workers-%d", i), nil)
		machines, all = append(machines, m), append(all, mm)
	}
	for range 2 {
		meshi := running{apiServer: s, stock: r.stock, listed: r.listed}
		meshi.start(t, false, profiles, r.listed)
	}
	// wait waits until so many machines run, each on the host that it says it has, and no other
	// host is claimed. (Both processes may have claimed one for the same machine, for as long
	// as it takes to see that and to take a claim back.)
	wait := func(want int) {
		t.Helper()
		eventually(t, func() string {
			var ran []*v1alpha1.MeshiMachine
			says := ""
			for _, mm := range all {
				if !r.now(t, mm) {
					continue
				}
				if v1alpha1.Provisioned(mm) {
					ran = append(ran, mm)
				} else if c := meta.FindStatusCondition(mm.Status.Conditions, v1alpha1.ConditionReady); c != nil {
					says += fmt.Sprintf("; %s: %s, %s", mm.Name, c.Reason, c.Message)
				}
			}
			var now v1alpha1.MeshiHostList
			must(t, s.admin.List(t.Context(), &now, client.InNamespace(r.stock)))
			claims := 0
			for i := range now.Items {
				if now.Items[i].Spec.ConsumerRef != nil {
					claims++
				}
			}
			for _, mm := range ran {
				if h := itsHost(naming(now.Items, mm), mm); h == nil || !isRef(mm, h) {
					t.Fatalf("%s runs on %+v, which does not name it", mm.Name, mm.Status.HostRef)
				}
			}
			if len(ran) != want || claims != want {
				return fmt.Sprintf("%d machines run, and %d hosts are claimed, want %d%s", len(ran), claims, want, says)
			}
			return ""
		})
	}
	wait(4)
	went := 0
	for i, mm := range all {
		if v1alpha1.Provisioned(mm) && went < 2 {
			went++
			r.goes(t, machines[i], mm)
		}
	}
	eventually(t, func() string {
		left := 0
		for _, mm := range all {
			if r.now(t, mm) {
				left++
			}
		}
		if left != 4 {
			return fmt.Sprintf("%d machines are there, want 4", left)
		}
		return ""
	})
	wait(4)
	seen := map[string]bool{}
	for _, id := range hosts.asked() {
		if seen[id] {
			t.Errorf("%s was asked for twice", id)
		}
		seen[id] = true
	}
	if orders := hosts.ordered(); len(orders) != 2 {
		t.Errorf("the orders are %+v", orders)
	}
}
