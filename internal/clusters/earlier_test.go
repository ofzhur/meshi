// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of a host that is claimed for another object of a machine's name.

// another is a free server with an address of its own.
func another(t *testing.T, name, id, address string) *server {
	t.Helper()
	s := freeServer(t, name, id)
	s.host.Status.Addresses.IPv4 = address
	return s
}

// TestNameOfOneThatIsGivenBack: a new machine has the name of one whose server is still
// being given back. That is not its server: it is not reported with it, not installed on it,
// and takes a free one once the give-back has ended, or goes.
func TestNameOfOneThatIsGivenBack(t *testing.T) {
	_, profiles := storage(t)
	for name, tc := range map[string]struct {
		keep, fails, stuck bool
		// goes has the new machine go as well, before the give-back has ended.
		goes bool
	}{
		"the disks are erased":                       {},
		"the disks stay as they are":                 {keep: true},
		"every install of the first failed":          {fails: true},
		"the server cannot be stopped":               {stuck: true},
		"the disks are erased, and the second goes":  {goes: true},
		"every install failed, and the second goes":  {fails: true, goes: true},
		"the server stays as it is, the second goes": {stuck: true, goes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			b.add(t, freeServer(t, "node-1", "2345678"))
			if tc.fails {
				b.side.fails = func(string) string { return "no" }
			}
			m, mm := b.worker(t, "first-workers-1", func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
				if tc.keep {
					mm.Spec.DisksOnReturn = v1alpha1.DisksKeep
				}
			})
			if tc.fails {
				b.until(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonGaveUp))
			} else {
				b.until(t, b.runs(t, mm))
			}
			first := b.side.asked()
			b.add(t, another(t, "node-2", "2345679", "192.0.2.18")) // free all the while
			b.goes(t, m, mm)
			if tc.stuck {
				b.side.stuck = true
				b.until(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack, "To give up on the server"))
				b.torn(t, mm) // (a person takes its finalizer off)
			} else {
				b.until(t, func() string {
					if st := b.host(t, "node-1").Status.GiveBack; st == nil || st.StoppedAt == nil {
						return "it was not stopped"
					}
					return ""
				})
				b.side.change(func(s *hostSide) { s.holds, s.fails = true, nil }) // (an erase takes hours)
				b.until(t, b.gone(t, mm))
			}
			b.torn(t, m) // (Cluster API lets it go)

			m2, mm2 := b.worker(t, "first-workers-1", nil)
			b.look(t)
			words := []string{"the host node-1 was the one of an earlier machine of this name, and is being given back", "takes a free host after that"}
			if tc.stuck {
				words = append(words, `patch meshihost node-1 --type merge -p '{"spec":{"giveBack":{"giveUp":true}}}'`)
			}
			b.calm(t, b.saysNow(t, mm2, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine, words...))
			if mm2.Status.HostRef != nil || mm2.Spec.ProviderID != "" || v1alpha1.Provisioned(mm2) || b.host(t, "node-1").Spec.ConsumerRef.UID != mm.UID {
				t.Errorf("the second machine has the server of the first: %q, %+v", mm2.Spec.ProviderID, mm2.Status)
			}
			if tc.goes {
				b.goes(t, m2, mm2)
				if tc.stuck {
					b.look(t)
					b.calm(t, b.saysNow(t, mm2, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack, "To give up on the server"))
					b.side.change(func(s *hostSide) { s.stuck = false })
				}
				b.until(t, b.gone(t, mm2))
			}
			b.side.change(func(s *hostSide) { s.holds, s.stuck = false, false })
			b.until(t, b.given(t, "node-1"))
			if !tc.goes {
				b.until(t, b.runs(t, mm2))
				want := "node-2"
				if !tc.keep && !tc.fails && mm2.Status.HostRef.Name == "node-1" {
					want = "node-1" // (erased, it is as free as the other one)
				}
				if mm2.Status.HostRef.Name != want || b.host(t, want).Spec.ConsumerRef.UID != mm2.UID {
					t.Errorf("the second machine has %+v, want %s", mm2.Status.HostRef, want)
				}
				if asked := b.side.asked(); !slices.Equal(asked, append(slices.Clone(first), attemptID(mm2, 1))) {
					t.Errorf("%q were asked for", asked)
				}
				b.goes(t, m2, mm2)
				b.until(t, b.gone(t, mm2))
				b.until(t, b.given(t, want))
			}
			want := 2
			if tc.goes {
				want = 1
			}
			if orders := b.side.ordered(); len(orders) != want {
				t.Errorf("the orders are %+v, want %d", orders, want)
			}
		})
	}
}

// TestNameOfOneThatRan: a machine was torn away with its cluster, and another one has its
// name. Whether that is the same one after a restore only a person can say where it came
// back without its provider ID. Until then the server is nobody's, and nothing is done to it.
func TestNameOfOneThatRan(t *testing.T) {
	_, profiles := storage(t)
	again := func(t *testing.T) (*bench, *v1alpha1.MeshiMachine, *clusterv1.Machine, *v1alpha1.MeshiMachine) {
		t.Helper()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.torn(t, mm)
		b.torn(t, m)
		b.torn(t, &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: b.listed, Name: "first"}})
		b.torn(t, b.first)
		b.look(t)
		b.first = b.ready(t, "first")
		b.add(t, another(t, "node-2", "2345679", "192.0.2.18"))
		// a look that somebody had meshi take meanwhile makes no free server of it
		changeStatus(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) {
			at := metav1.NewTime(b.clock.Now())
			h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Gate: true, At: &at}
		})
		m2, mm2 := b.worker(t, "first-workers-1", nil)
		b.look(t)
		b.calm(t, b.saysNow(t, mm2, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine,
			"the host node-1 is claimed for an earlier machine of this name, and was installed for it",
			"kubectl -n "+b.listed+` patch meshimachine first-workers-1 --type merge -p '{"spec":{"providerID":"meshi://hetzner-robot/2345678"}}'`,
			`patch meshihost node-1 --type merge -p '{"spec":{"giveBack":{"disks":"Erase"`))
		if mm2.Status.HostRef != nil || mm2.Spec.ProviderID != "" || v1alpha1.Provisioned(mm2) || b.host(t, "node-1").Spec.ConsumerRef.UID != mm.UID {
			t.Errorf("the machine has the server of another one: %q, %+v", mm2.Spec.ProviderID, mm2.Status)
		}
		b.untouched(t, mm2)
		if c := b.sweeps(t); c == nil || c.Reason != v1alpha1.ReasonConsumerGone || !strings.Contains(c.Message, "another one has its name") {
			t.Errorf("the host says %+v", c)
		}
		return b, mm, m2, mm2
	}
	t.Run("it is the same machine", func(t *testing.T) {
		t.Parallel()
		b, _, m, mm := again(t)
		change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = "meshi://hetzner-robot/2345678" })
		b.until(t, b.runs(t, mm))
		b.calm(t, b.runs(t, mm))
		b.untouched(t, mm)
		if c := b.sweeps(t); c != nil || b.host(t, "node-1").Spec.ConsumerRef.UID != mm.UID {
			t.Errorf("the host says %+v, and its claim is %+v", c, b.host(t, "node-1").Spec.ConsumerRef)
		}
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 1 || !orders[0].Provisioned {
			t.Errorf("the orders are %+v", orders)
		}
	})
	t.Run("it is another one", func(t *testing.T) {
		t.Parallel()
		b, _, _, mm := again(t)
		b.orders(t, "node-1")
		b.until(t, b.runs(t, mm))
		if asked := b.side.asked(); len(asked) != 2 || asked[1] != attemptID(mm, 1) {
			t.Errorf("%q were asked for", asked)
		}
	})
	t.Run("and it goes", func(t *testing.T) {
		t.Parallel()
		b, _, m, mm := again(t)
		b.goes(t, m, mm)
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine, "remove the finalizer "+v1alpha1.FinalizerMachine))
		b.untouched(t, mm)
		b.orders(t, "node-1")
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 1 || orders[0].By != "anna" {
			t.Errorf("the orders are %+v", orders)
		}
	})
}

// TestNameOfOneThatIsInstalled: the install of a machine that was torn away goes on. What
// comes out of it is not the next machine's, and where it fails that one goes on with the
// server.
func TestNameOfOneThatIsInstalled(t *testing.T) {
	_, profiles := storage(t)
	for name, fails := range map[string]bool{"it goes through": false, "it fails": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			b.add(t, freeServer(t, "node-1", "2345678"))
			m, mm := b.worker(t, "first-workers-1", nil)
			b.until(t, func() string {
				if op := b.host(t, "node-1").Status.LastOperation; op == nil || op.State != v1alpha1.OperationRunning {
					return "no install runs"
				}
				return ""
			})
			b.side.change(func(s *hostSide) {
				s.holds = true
				if fails {
					s.fails = func(string) string { return "once" }
				}
			})
			b.torn(t, mm)
			b.torn(t, m)
			_, mm2 := b.worker(t, "first-workers-1", nil)
			b.look(t)
			b.calm(t, b.saysNow(t, mm2, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine, "its install still runs"))
			b.side.change(func(s *hostSide) { s.holds = false })
			if !fails {
				b.until(t, b.saysNow(t, mm2, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine, "was installed for it"))
				b.calm(t, func() string { return "" })
				b.untouched(t, mm2)
				return
			}
			b.until(t, func() string {
				if op := b.host(t, "node-1").Status.LastOperation; !ended(op.State) {
					return "the install runs"
				}
				return ""
			})
			b.side.change(func(s *hostSide) { s.fails = nil })
			b.until(t, b.runs(t, mm2))
			if asked := b.side.asked(); !slices.Equal(asked, []string{attemptID(mm, 1), attemptID(mm2, 1)}) {
				t.Errorf("%q were asked for", asked)
			}
		})
	}
}

// TestRestoredBeforeTheSync: everything comes back from a backup without a status, as
// Velero does it, and the machines are looked at before the first sync of the account has
// said which server a host is. Nothing is written until then, and then the machine runs.
func TestRestoredBeforeTheSync(t *testing.T) {
	_, profiles := storage(t)
	for name, providerID := range map[string]string{"the host is its server": "", "the host is another server": "meshi://hetzner-robot/2345670"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			old := b.host(t, "node-1")
			b.torn(t, old)
			if providerID != "" {
				mm.Spec.ProviderID = providerID
			}
			_, mm = b.restores(t, m, mm, false)
			h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: old.Namespace, Name: old.Name, Labels: old.Labels, Finalizers: old.Finalizers}, Spec: old.Spec}
			must(t, b.admin.Create(t.Context(), h))
			b.look(t)
			writes := len(b.writes)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine, "its account has not said yet which server it is"))
			if mm.Status.HostRef != nil || len(b.writes) != writes || b.host(t, "node-1").Spec.ConsumerRef.UID != old.Spec.ConsumerRef.UID {
				t.Errorf("meshi wrote %q, and the machine is %+v", b.writes[writes:], mm.Status)
			}
			changeStatus(t, b.apiServer, h, func(h *v1alpha1.MeshiHost) {
				h.Status.Provider, h.Status.Addresses, h.Status.DetailsUpdated, h.Status.Conditions = old.Status.Provider, old.Status.Addresses, old.Status.DetailsUpdated, old.Status.Conditions
			})
			if providerID != "" {
				b.until(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID))
				if c := b.sweeps(t); c == nil || c.Reason != v1alpha1.ReasonConsumerElsewhere {
					t.Errorf("the host says %+v", c)
				}
				return
			}
			b.until(t, b.runs(t, mm))
			b.calm(t, b.runs(t, mm))
			if h := b.host(t, "node-1"); h.Spec.ConsumerRef.UID != mm.UID || h.Status.LastOperation != nil || len(b.side.ordered()) > 0 || len(b.side.asked()) != 1 {
				t.Errorf("the host is %+v, %+v", h.Spec, h.Status.LastOperation)
			}
		})
	}
}

// TestSecondHost: another host names a machine than the one that it has. Its server is not
// the machine's: the machine does not take it when its own host goes from the inventory, and
// nobody gives it back for the machine, or lets the machine go for it.
func TestSecondHost(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	m, mm := b.ran(t, nil)
	b.add(t, another(t, "node-2", "2345679", "192.0.2.18"))
	change(t, b.apiServer, b.host(t, "node-2"), func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = refOf(mm)
		controllerutil.AddFinalizer(h, v1alpha1.FinalizerClaimed)
	})
	b.twoNamed = true
	b.calm(t, b.runs(t, mm))
	if mm.Status.HostRef.Name != "node-1" {
		t.Errorf("the machine has %+v", mm.Status.HostRef)
	}
	b.torn(t, b.host(t, "node-1"))
	b.look(t)
	b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted))
	c := &consumers{hosts: b.r.claims.hosts, claims: b.r.claims, objects: caches{b}, live: b.meshi, namespace: b.listed, log: b.logs.logger()}
	must(t, c.look(t.Context()))
	if c := meta.FindStatusCondition(b.host(t, "node-2").Status.Conditions, v1alpha1.ConditionConsumerFound); c == nil || c.Reason != v1alpha1.ReasonConsumerElsewhere {
		t.Errorf("the other host says %+v", c)
	}
	b.goes(t, m, mm)
	b.look(t)
	waits := b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted, "remove the finalizer")
	b.calm(t, waits)
	if orders := b.side.ordered(); len(orders) > 0 || mm.Status.HostRef.Name != "node-1" {
		t.Errorf("the orders are %+v, and the machine has %+v", orders, mm.Status.HostRef)
	}
	// a person gives the other one back, and that says nothing of the machine's own server
	b.orders(t, "node-2")
	b.until(t, b.given(t, "node-2"))
	b.calm(t, waits)
}

// TestOwn: which of several hosts that name a machine is its own.
func TestOwn(t *testing.T) {
	mm := &v1alpha1.MeshiMachine{ObjectMeta: metav1.ObjectMeta{Namespace: "clusters", Name: "first-1", UID: "new"}}
	host := func(name, id, uid string) *v1alpha1.MeshiHost {
		h := freeServer(t, name, id).host
		h.Spec.ConsumerRef = &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: "clusters", Name: "first-1", UID: "old"}
		if uid != "" {
			h.Spec.ConsumerRef = refOf(mm)
		}
		return h
	}
	a, b, c := host("node-1", "1", ""), host("node-2", "2", ""), host("node-3", "3", "new")
	all := []*v1alpha1.MeshiHost{a, b, c}
	for name, tc := range map[string]struct {
		change func(*v1alpha1.MeshiMachine)
		of     []*v1alpha1.MeshiHost
		want   *v1alpha1.MeshiHost
	}{
		"none":                            {func(*v1alpha1.MeshiMachine) {}, nil, nil},
		"the one that was claimed for it": {func(*v1alpha1.MeshiMachine) {}, all, c},
		"the first":                       {func(*v1alpha1.MeshiMachine) {}, all[:2], a},
		"the server of its provider ID":   {func(mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = "meshi://hetzner-robot/2" }, all[:2], b},
		"none has the server":             {func(mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = "meshi://hetzner-robot/4" }, all[:2], nil},
		"the one that it says": {func(mm *v1alpha1.MeshiMachine) {
			mm.Status.HostRef = &v1alpha1.MachineHostRef{Namespace: stock, Name: "node-2"}
		}, all, b},
		"none of them is the one it says": {func(mm *v1alpha1.MeshiMachine) {
			mm.Status.HostRef = &v1alpha1.MachineHostRef{Namespace: stock, Name: "node-4"}
		}, all, nil},
		"its server, under another name": {func(mm *v1alpha1.MeshiMachine) {
			mm.Status.HostRef, mm.Spec.ProviderID = &v1alpha1.MachineHostRef{Namespace: stock, Name: "node-4"}, "meshi://hetzner-robot/2"
			mm.Status.Initialization = &v1alpha1.MachineInitialization{Provisioned: true}
		}, all, b},
	} {
		t.Run(name, func(t *testing.T) {
			mm := mm.DeepCopy()
			tc.change(mm)
			if got := itsHost(tc.of, mm); got != tc.want {
				t.Errorf("%+v, want %+v", got, tc.want)
			}
		})
	}
}
