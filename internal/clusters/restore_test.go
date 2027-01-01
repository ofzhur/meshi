// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// restores has the Machine and the MeshiMachine come back from a backup: new objects with
// new UIDs. Programs that restore drop a status (Velero), unless they write into etcd.
func (b *bench) restores(t *testing.T, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine, withStatus bool) (*clusterv1.Machine, *v1alpha1.MeshiMachine) {
	t.Helper()
	b.torn(t, mm)
	b.torn(t, m)
	m2, mm2 := m.DeepCopy(), mm.DeepCopy()
	m2.ObjectMeta = metav1.ObjectMeta{Namespace: m.Namespace, Name: m.Name, Labels: m.Labels, Finalizers: []string{clusterv1.MachineFinalizer}}
	must(t, b.admin.Create(t.Context(), m2))
	mm2.ObjectMeta = metav1.ObjectMeta{Namespace: mm.Namespace, Name: mm.Name, Labels: mm.Labels, Annotations: mm.Annotations, Finalizers: mm.Finalizers}
	must(t, b.admin.Create(t.Context(), mm2))
	b.link(t, m2, mm2)
	if withStatus {
		changeStatus(t, b.apiServer, mm2, func(now *v1alpha1.MeshiMachine) { now.Status = mm.Status })
	}
	return m2, mm2
}

// makesAnew has the object of node-1 be made anew by the next sync: a new object, without
// anything that was known of the old one but what the provider says.
func (b *bench) makesAnew(t *testing.T, changes func(*v1alpha1.MeshiHost)) *v1alpha1.MeshiHost {
	t.Helper()
	old := b.host(t, "node-1")
	b.torn(t, old.DeepCopy())
	return b.comesAnew(t, old, changes)
}

// comesAnew is the sync that makes the object of a host anew which went.
func (b *bench) comesAnew(t *testing.T, old *v1alpha1.MeshiHost, changes func(*v1alpha1.MeshiHost)) *v1alpha1.MeshiHost {
	t.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: old.Namespace, Name: old.Name, Labels: old.Labels}, Spec: v1alpha1.MeshiHostSpec{AccountRef: old.Spec.AccountRef, ServerID: old.Spec.ServerID}}
	if changes != nil {
		changes(h)
	}
	status := h.Status
	must(t, b.admin.Create(t.Context(), h))
	h.Status = status
	h.Status.Provider, h.Status.Addresses, h.Status.DetailsUpdated, h.Status.Conditions = old.Status.Provider, old.Status.Addresses, old.Status.DetailsUpdated, old.Status.Conditions
	h.Status.Phase = v1alpha1.ComputePhase(h)
	must(t, b.admin.Status().Update(t.Context(), h))
	return h
}

// tearsDown has a host of the inventory go, where it is there.
func (b *bench) tearsDown(t *testing.T, name string) {
	t.Helper()
	must(t, client.IgnoreNotFound(b.admin.Delete(context.Background(), &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: name}})))
}

// TestRestoredMachine: a machine that came back with another UID has its host again, and
// one whose server runs is reported and never installed.
func TestRestoredMachine(t *testing.T) {
	_, profiles := storage(t)
	for name, tc := range map[string]struct {
		withStatus bool
		// loses takes away what the objects may have lost as well.
		loses func(*testing.T, *bench, *v1alpha1.MeshiMachine)
	}{
		"with its status":    {withStatus: true},
		"without its status": {},
		"without its status, and the host without its record": {loses: func(t *testing.T, b *bench, _ *v1alpha1.MeshiMachine) {
			changeStatus(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Status.Installs = nil })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			before := *mm.Status.DeepCopy()
			if tc.loses != nil {
				tc.loses(t, b, mm)
			}
			// meshi also sees the objects before Cluster API has linked them
			m, mm = b.restores(t, m, mm, tc.withStatus)
			b.until(t, b.runs(t, mm))
			b.calm(t, b.runs(t, mm))
			b.untouched(t, mm)
			if h := b.host(t, "node-1"); h.Spec.ConsumerRef.UID != mm.UID {
				t.Errorf("the claim has another UID: %+v, want %s", h.Spec.ConsumerRef, mm.UID)
			}
			if mm.Spec.ProviderID != "meshi://hetzner-robot/2345678" || *mm.Status.HostRef != *before.HostRef || !slices.Equal(mm.Status.Addresses, before.Addresses) || mm.Status.FailureDomain != before.FailureDomain {
				t.Errorf("the restored machine: %q, %+v, and before %+v", mm.Spec.ProviderID, mm.Status, before)
			}
			b.goes(t, m, mm)
			b.until(t, b.gone(t, mm))
			b.until(t, b.given(t, "node-1"))
			if orders := b.side.ordered(); len(orders) != 1 || !orders[0].Provisioned {
				t.Errorf("the orders are %+v", orders)
			}
		})
	}
}

// TestRestoredInBetween: a machine that came back while its server was not ready yet goes
// on with the install, under names of its own.
func TestRestoredInBetween(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	b.add(t, freeServer(t, "node-1", "2345678"))
	b.side.fails = func(string) string { return "once" }
	m, mm := b.worker(t, "first-workers-1", nil)
	b.until(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling, "the next one is at"))
	old := attemptID(mm, 1)
	b.side.change(func(s *hostSide) { s.fails = nil })
	_, mm = b.restores(t, m, mm, false)
	b.until(t, b.runs(t, mm))
	if asked := b.side.asked(); !slices.Equal(asked, []string{old, attemptID(mm, 1)}) {
		t.Errorf("%q were asked for", asked)
	}
	if h := b.host(t, "node-1"); h.Spec.ConsumerRef.UID != mm.UID {
		t.Errorf("the claim is %+v", h.Spec.ConsumerRef)
	}
}

// TestRestoredWhileGivenBack: a machine that came back while its server is given back goes
// as it would have gone, and a give-back that was over before its time is none of its own.
func TestRestoredWhileGivenBack(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	b.side.stuck = true
	m, mm := b.ran(t, nil)
	b.goes(t, m, mm)
	b.until(t, func() string {
		if st := b.host(t, "node-1").Status.GiveBack; st == nil || st.State != v1alpha1.GiveBackWaiting {
			return "nothing waits"
		}
		return ""
	})
	uid := b.host(t, "node-1").Spec.ConsumerRef.UID
	_, mm = b.restores(t, m, mm, false)
	b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack))
	if h := b.host(t, "node-1"); h.Spec.ConsumerRef.UID != uid {
		t.Errorf("the claim changed while the host is given back: %+v", h.Spec.ConsumerRef)
	}
	must(t, b.admin.Delete(t.Context(), mm))
	b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack))
	b.side.change(func(s *hostSide) { s.stuck = false })
	b.until(t, b.gone(t, mm))
	b.until(t, b.given(t, "node-1"))

	// the next machine of this name has the same host, and the old give-back says nothing of it
	_, next := b.worker(t, "first-workers-2", nil)
	b.until(t, b.runs(t, next))
	if asked := b.side.asked(); len(asked) != 2 || len(b.side.ordered()) != 1 {
		t.Errorf("%q were asked for, and the orders are %+v", asked, b.side.ordered())
	}
}

// TestRestoredFromAnOlderBackup: the backup is older than the deletion of a machine. So the
// machine comes back, with the provider ID of its server, while that is given back or after
// it. Cluster API is not told that it runs, and it goes once it is deleted again: nothing of
// it is left on the server.
func TestRestoredFromAnOlderBackup(t *testing.T) {
	_, profiles := storage(t)
	const none, early, whole = "without its status", "with a status from before it was reported", "with its status"
	for _, status := range []string{none, early, whole} {
		for _, comes := range []string{"before the server is stopped", "while its disks are erased", "after the give-back"} {
			t.Run(comes+", "+status, func(t *testing.T) {
				t.Parallel()
				b := newBench(t, profiles)
				m, mm := b.ran(t, nil)
				backupOfM, backup, uid := m.DeepCopy(), mm.DeepCopy(), mm.UID
				stuck := comes == "before the server is stopped"
				b.side.stuck = stuck
				b.goes(t, m, mm)
				b.until(t, func() string {
					if st := b.host(t, "node-1").Status.GiveBack; st == nil || stuck && st.State != v1alpha1.GiveBackWaiting || !stuck && st.StoppedAt == nil {
						return fmt.Sprintf("the give-back is not as far: %+v", st)
					}
					return ""
				})
				switch comes {
				case "while its disks are erased":
					b.side.change(func(s *hostSide) { s.holds = true })
					b.until(t, b.gone(t, mm))
				case "after the give-back":
					b.until(t, b.gone(t, mm))
					b.until(t, b.given(t, "node-1"))
				}

				if status == early {
					backup.Status.Initialization, backup.Status.Addresses = nil, nil
				}
				m, mm = b.restores(t, backupOfM, backup, status != none)
				b.look(t)
				if comes != "after the give-back" {
					b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack, "the host node-1 is ", "delete "))
					if c := b.host(t, "node-1").Spec.ConsumerRef; c == nil || c.UID != uid {
						t.Errorf("the claim changed while the host is given back: %+v", c)
					}
				}
				b.calm(t, func() string {
					if b.now(t, mm); status != whole && (v1alpha1.Provisioned(mm) || len(mm.Status.Addresses) > 0) || status == none && mm.Status.HostRef != nil {
						return fmt.Sprintf("Cluster API is told that the machine runs: %+v", mm.Status)
					}
					return ""
				})
				b.side.change(func(s *hostSide) { s.stuck, s.holds = false, false })
				b.until(t, b.given(t, "node-1"))
				b.look(t)
				if status == none {
					b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID))
				} else {
					b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed, "takes no other host"))
				}
				for _, c := range mm.Status.Conditions {
					if strings.Contains(c.Message, "was stopped or erased") {
						t.Errorf("the server was stopped and erased, and the machine says %q", c.Message)
					}
				}
				b.goes(t, m, mm)
				b.until(t, b.gone(t, mm))
				if orders, asked := b.side.ordered(), b.side.asked(); len(orders) != 1 || len(asked) != 1 {
					t.Errorf("the orders are %+v, and %q were asked for", orders, asked)
				}
			})
		}
	}
}

// TestStoppedFor: whether what a give-back stopped was a machine's. The host names nobody
// any more.
func TestStoppedFor(t *testing.T) {
	const op = "machine-old-1"
	stop := lookedAt.Add(time.Hour)
	at := func(d time.Duration) *metav1.Time { return &metav1.Time{Time: stop.Add(d)} }
	by := requester(&v1alpha1.MeshiMachine{ObjectMeta: metav1.ObjectMeta{Namespace: "clusters", Name: "first-1"}})
	for name, tc := range map[string]struct {
		change func(*v1alpha1.MeshiHost, *v1alpha1.MeshiMachine)
		want   bool
	}{
		"its own":          {func(_ *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) { mm.UID, mm.Spec.ProviderID = "old", "" }, true},
		"a restored one's": {func(*v1alpha1.MeshiHost, *v1alpha1.MeshiMachine) {}, true},
		"a restored one's, by status": {func(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) {
			mm.Spec.ProviderID, mm.Status.HostRef = "", &v1alpha1.MachineHostRef{Namespace: h.Namespace, Name: h.Name}
		}, true},
		"no record of its install": {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiMachine) { h.Status.Installs = nil }, true},
		"somebody else installed since": {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiMachine) {
			h.Status.Installs = append(h.Status.Installs, v1alpha1.HostInstall{OperationID: "a", By: "user:anna", StartedAt: at(time.Hour)})
		}, true},
		"nothing says that it had the server": {func(_ *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = "" }, false},
		"it has another host": {func(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) {
			mm.Spec.ProviderID, mm.Status.HostRef = "meshi://hetzner-robot/2", &v1alpha1.MachineHostRef{Namespace: h.Namespace, Name: "node-2"}
		}, false},
		"another name":                   {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiMachine) { h.Status.GiveBack.Consumer.Name = "first-2" }, false},
		"not stopped":                    {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiMachine) { h.Status.GiveBack.StoppedAt = nil }, false},
		"installed under its name since": {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiMachine) { h.Status.Installs[0].StartedAt = at(time.Hour) }, false},
		"installed in the same second":   {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiMachine) { h.Status.Installs[0].StartedAt = at(0) }, false},
		"an install was asked for": {func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiMachine) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: op, Action: v1alpha1.ActionInstall, RequestedBy: by, State: v1alpha1.OperationPending}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := freeServer(t, "node-1", "1").host
			h.Status.GiveBack = v1alpha1.NewGiveBack(v1alpha1.HostConsumer{Namespace: "clusters", Name: "first-1", UID: "old"}, "")
			h.Status.GiveBack.State, h.Status.GiveBack.StoppedAt = v1alpha1.GiveBackEnded, at(0)
			h.Status.Installs = []v1alpha1.HostInstall{{OperationID: op, By: by, State: v1alpha1.InstallSucceeded, StartedAt: at(-time.Hour)}}
			// (a restored object is younger than all of that)
			mm := &v1alpha1.MeshiMachine{ObjectMeta: metav1.ObjectMeta{Namespace: "clusters", Name: "first-1", UID: "new", CreationTimestamp: *at(24 * time.Hour)}}
			mm.Spec.ProviderID = "meshi://hetzner-robot/1"
			tc.change(h, mm)
			if got := stoppedFor(h, mm); got != tc.want {
				t.Errorf("it says %v, want %v", got, tc.want)
			}
		})
	}
}

// holds is how a person leaves a host alone, and releases how they let meshi have it.
func (b *bench) holds(t *testing.T, name string) {
	t.Helper()
	change(t, b.apiServer, b.host(t, name), func(h *v1alpha1.MeshiHost) {
		h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, Note: "runs a cluster"}
	})
}

// claimedByHand is how a person gives node-1 to a machine. It takes a hold away with the
// same write, so that no other machine gets the host in between.
func (b *bench) claimedByHand(t *testing.T, mm *v1alpha1.MeshiMachine) {
	t.Helper()
	must(t, b.admin.Patch(t.Context(), b.host(t, "node-1"), client.RawPatch(types.MergePatchType, fmt.Appendf(nil,
		`{"spec":{"hold":null,"consumerRef":{"apiVersion":"infrastructure.cluster.x-k8s.io/v1alpha1","kind":"MeshiMachine","namespace":"%s","name":"%s"}}}`, mm.Namespace, mm.Name))))
}

func (b *bench) releases(t *testing.T, name string) {
	t.Helper()
	change(t, b.apiServer, b.host(t, name), func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
}

// TestHostMadeAnew: a machine that ran has its server again where the host object was made
// anew, if nobody else has it and nothing happened to it since. Where something keeps meshi
// from it for a while only, it has it after that.
func TestHostMadeAnew(t *testing.T) {
	_, profiles := storage(t)
	at := metav1.NewTime(lookedAt)
	t.Run("claimed again", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		h := b.makesAnew(t, nil)
		b.calm(t, b.runs(t, mm))
		if now := b.host(t, "node-1"); now.UID != h.UID || !names(now, mm) || len(now.Status.Installs) > 0 || now.Status.LastOperation != nil || now.Annotations[v1alpha1.AnnotationOperation] != "" {
			t.Errorf("the host: %+v", now)
		}
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 1 || !orders[0].Provisioned {
			t.Errorf("the orders are %+v", orders)
		}
	})
	t.Run("claimed again by one that is being deleted", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.makesAnew(t, nil)
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 1 || !orders[0].Provisioned {
			t.Errorf("the orders are %+v", orders)
		}
	})
	for name, changes := range map[string]func(*v1alpha1.MeshiHost){
		"somebody else has it": func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: "elsewhere", Name: "second-1"}
			h.Finalizers = []string{v1alpha1.FinalizerClaimed}
		},
		"an install holds it":  func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall} },
		"a give-back holds it": func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldGivenBack} },
		"something installed on it": func(h *v1alpha1.MeshiHost) {
			h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "a", Profile: "debian-13", ProfileSource: v1alpha1.ProfilePublished, Hostname: "node-1", State: v1alpha1.InstallSucceeded, StartedAt: &at}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			_, mm := b.ran(t, nil)
			b.side.change(func(s *hostSide) { s.holds = true })
			b.makesAnew(t, changes)
			b.look(t)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed))
			if h := b.host(t, "node-1"); names(h, mm) {
				t.Errorf("the host is claimed: %+v", h.Spec)
			}
			// (and that is for good, also where the host is made anew once more,)
			b.makesAnew(t, nil)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed))
			// but for a person who writes the claim
			b.side.change(func(s *hostSide) { s.holds = false })
			b.claimedByHand(t, mm)
			b.until(t, b.runs(t, mm))
			if h := b.host(t, "node-1"); *h.Spec.ConsumerRef != *refOf(mm) || len(b.side.asked()) != 1 {
				t.Errorf("the claim is %+v, and %q were asked for", h.Spec.ConsumerRef, b.side.asked())
			}
		})
	}
	for name, tc := range map[string]struct {
		words        string
		begins, ends func(*testing.T, *bench)
	}{
		"an operation runs on it": {"an operation runs on it: meshi claims it after that", func(t *testing.T, b *bench) {
			changeStatus(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) {
				h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a", Action: v1alpha1.ActionInspect, State: v1alpha1.OperationRunning, Step: "login"}
			})
		}, func(*testing.T, *bench) {}},
		"a person holds it": {"it is held: meshi claims it once it is released", func(t *testing.T, b *bench) { b.holds(t, "node-1") }, func(t *testing.T, b *bench) { b.releases(t, "node-1") }},
		"somebody decided about its disks": {"there is a decision about its disks", func(t *testing.T, b *bench) {
			s := freeServer(t, "node-1", "2345678")
			s.decide(t, v1alpha1.DecisionByPerson, true, disks.Wish{Way: disks.WayErase})
			change(t, b.apiServer, &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1"}}, func(d *v1alpha1.MeshiHostDisks) { d.Spec = s.kept.Spec })
		}, func(t *testing.T, b *bench) {
			change(t, b.apiServer, &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1"}}, func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = nil })
		}},
		"it is in the inventory twice": {"another host stands for the same server", func(t *testing.T, b *bench) {
			twin := b.host(t, "node-1")
			second := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "second"}, Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-two"}, ServerID: twin.Spec.ServerID}}
			must(t, b.admin.Create(t.Context(), second))
			second.Status.Provider, second.Status.DetailsUpdated = twin.Status.Provider, twin.Status.DetailsUpdated
			must(t, b.admin.Status().Update(t.Context(), second))
			t.Cleanup(func() { b.tearsDown(t, "second") }) // (a meshi that sees every namespace would find it in a later test)
		}, func(t *testing.T, b *bench) { b.tearsDown(t, "second") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			_, mm := b.ran(t, nil)
			b.side.change(func(s *hostSide) { s.holds = true })
			b.makesAnew(t, nil)
			tc.begins(t, b)
			b.look(t)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted, "was made anew, as node-1", tc.words))
			if h := b.host(t, "node-1"); names(h, mm) {
				t.Errorf("the host is claimed: %+v", h.Spec)
			}
			tc.ends(t, b)
			b.side.change(func(s *hostSide) { s.holds = false })
			b.until(t, b.runs(t, mm))
			if h := b.host(t, "node-1"); !names(h, mm) || len(b.side.asked()) != 1 {
				t.Errorf("the host is %+v, and %q were asked for", h.Spec, b.side.asked())
			}
		})
	}
	t.Run("it is held, and its machine came back too", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.makesAnew(t, nil)
		b.holds(t, "node-1")
		m, mm = b.restores(t, m, mm, true)
		b.look(t)
		held := b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted, "was made anew, as node-1", "it is held: meshi claims it once it is released")
		b.calm(t, held)
		must(t, b.admin.Delete(t.Context(), mm)) // (also one that somebody deletes waits for that)
		b.calm(t, held)
		b.releases(t, "node-1")
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonMachineNotDeleted))
		if h := b.host(t, "node-1"); !names(h, mm) || len(b.side.ordered()) > 0 || len(b.side.asked()) != 1 {
			t.Errorf("the host is %+v, the orders are %+v, and %q were asked for", h.Spec, b.side.ordered(), b.side.asked())
		}
		must(t, b.admin.Delete(t.Context(), m))
		b.drained(t, m, clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason)
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
	})
	t.Run("a person gave it back before", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.orders(t, "node-1")
		b.until(t, b.given(t, "node-1"))
		b.until(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed))
		b.makesAnew(t, nil)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed))
		b.goes(t, m, mm)
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed, "remove the finalizer"))
		if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil || len(b.side.ordered()) != 1 {
			t.Errorf("a server that a person gave back: %+v, and the orders are %+v", h.Spec, b.side.ordered())
		}
	})
	t.Run("it went while it was given back", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		_, mm := b.ran(t, nil)
		b.side.stuck = true
		b.orders(t, "node-1")
		b.until(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack))
		old := b.host(t, "node-1")
		b.torn(t, old.DeepCopy())
		b.look(t)
		gone := b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted, "was being given back when it went from the inventory", "nobody can see any more whether that ended")
		b.calm(t, func() string {
			if b.now(t, mm); !saysNot(mm, v1alpha1.ConditionReady, v1alpha1.ReasonGivingBack) {
				return fmt.Sprintf("the machine says %+v", mm.Status.Conditions)
			}
			return gone()
		})
		b.comesAnew(t, old, nil)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed))
		if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil {
			t.Errorf("the host is claimed: %+v", h.Spec)
		}
	})
	t.Run("nothing but the provider ID is left of the machine", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.makesAnew(t, nil)
		b.holds(t, "node-1") // (until somebody says whose it is)
		_, mm = b.restores(t, m, mm, false)
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID))
		if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil {
			t.Errorf("the host is claimed: %+v", h.Spec)
		}
		// a person who knows that it is right writes the claim
		b.claimedByHand(t, mm)
		b.until(t, b.runs(t, mm))
		if h := b.host(t, "node-1"); *h.Spec.ConsumerRef != *refOf(mm) || len(b.side.asked()) != 1 {
			t.Errorf("the claim is %+v, and %q were asked for", h.Spec.ConsumerRef, b.side.asked())
		}
	})
}
