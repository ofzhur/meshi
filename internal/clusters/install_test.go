// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// freed is a server with data on its disk that a person freed.
func freed(t *testing.T, name, id string) *server {
	t.Helper()
	s := freeServer(t, name, id)
	s.look(t, disk("nvme0n1", disks.DiskNVMe, disks.HasData))
	s.decide(t, v1alpha1.DecisionByPerson, true, disks.Wish{Way: disks.WayErase})
	return s
}

// TestThreeAttempts: an install that fails is tried again on the same server after 1 and
// after 5 minutes, each time under a name of its own and with the same decision, and then
// never again. The broken server is held when it comes back, and another machine takes
// another one.
func TestThreeAttempts(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	node := freed(t, "node-1", "2345678")
	b.add(t, node)
	b.add(t, freed(t, "node-2", "2345679"))
	b.side.fails = func(id string) string { return "the server did not start\nafter " + id }
	m, mm := b.worker(t, "first-workers-1", nil)
	b.until(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling, "install 1 of 3 on the host node-1 failed, and the host says why; the next one is at "))
	b.until(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonGaveUp, "3 installs failed; the host node-1 says why", "Delete the Machine"))
	b.clock.add(24 * time.Hour)
	b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGaveUp))

	reqs := b.side.requests
	if len(reqs) != 3 {
		t.Fatalf("the requests are %+v", reqs)
	}
	for i, req := range reqs {
		if req.ID != attemptID(mm, int32(i+1)) || req.Params[v1alpha1.ParamDecision] != node.kept.Spec.Decision.Hash {
			t.Errorf("the request %d is %+v", i+1, req)
		}
	}
	for i, least := range installAgain {
		if after := reqs[i+1].RequestedAt.Sub(reqs[i].RequestedAt); after < least || after > least+2*time.Minute {
			t.Errorf("the attempt %d came %s after the one before, want %s after it failed", i+2, after, least)
		}
	}
	if mm.Status.Install.Attempts != 3 || mm.Status.Install.OperationID != attemptID(mm, 3) || v1alpha1.Provisioned(mm) || mm.Spec.ProviderID != "" || mm.Status.HostRef.Name != "node-1" {
		t.Errorf("a machine that gave up: %q, %+v", mm.Spec.ProviderID, mm.Status)
	}
	if h := b.host(t, "node-2"); h.Spec.ConsumerRef != nil || h.Status.LastOperation != nil {
		t.Errorf("the other server was touched: %+v", h)
	}
	if lines := b.logs.with(`"an install for a machine failed"`); len(lines) != 2 {
		t.Errorf("the log has %q", lines)
	}
	if lines := b.logs.with(`"an install for a machine failed, and it was the last attempt"`); len(lines) != 1 {
		t.Errorf("the log has %q", lines)
	}

	b.goes(t, m, mm)
	b.side.change(func(s *hostSide) { s.fails = nil })
	_, next := b.worker(t, "first-workers-2", nil)
	b.until(t, b.gone(t, mm))
	b.until(t, b.runs(t, next))
	b.until(t, b.given(t, "node-1"))
	if orders := b.side.ordered(); len(orders) != 1 || orders[0].Provisioned || orders[0].Disks != v1alpha1.GiveBackErase ||
		orders[0].ThenHold != "3 installs for the machine "+b.listed+"/first-workers-1 failed; the last one: "+hostsWords+": the server did not start after "+attemptID(mm, 3) {
		t.Errorf("the orders are %+v", orders)
	}
	if h := b.host(t, "node-1"); h.Spec.Hold == nil || h.Spec.Hold.Reason != v1alpha1.HoldGivenBack || h.Spec.Hold.Note == "" {
		t.Errorf("the broken server is %+v", h.Spec)
	}
	if next.Status.HostRef.Name != "node-2" {
		t.Errorf("the next machine has %+v", next.Status.HostRef)
	}
}

// TestHowAnInstallEnded: what came after an install in the host's last operation does not
// hide how it ended.
func TestHowAnInstallEnded(t *testing.T) {
	_, profiles := storage(t)
	refresh := func(t *testing.T, b *bench) {
		changeStatus(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a-refresh", Action: v1alpha1.ActionRefresh, State: v1alpha1.OperationSucceeded, RequestedBy: "user:anna"}
		})
	}
	// endsFirst has the host controller end the install, and a refresh follow it, before the
	// machine looks again
	endsFirst := func(t *testing.T, b *bench) *v1alpha1.MeshiMachine {
		t.Helper()
		_, mm := b.worker(t, "first-workers-1", nil)
		b.until(t, func() string {
			if h := b.host(t, "node-1"); h.Status.LastOperation == nil || ended(h.Status.LastOperation.State) {
				return "no install runs"
			}
			return ""
		})
		for !ended(b.host(t, "node-1").Status.LastOperation.State) {
			must(t, b.side.serve(t.Context()))
		}
		refresh(t, b)
		return mm
	}
	t.Run("it went through", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		mm := endsFirst(t, b)
		b.until(t, b.runs(t, mm))
		b.calm(t, b.runs(t, mm))
		if asked := b.side.asked(); len(asked) != 1 {
			t.Errorf("%q were asked for", asked)
		}
	})
	t.Run("it failed", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		b.side.fails = func(id string) string {
			if strings.HasSuffix(id, "-1") {
				return "once"
			}
			return ""
		}
		mm := endsFirst(t, b)
		b.until(t, b.runs(t, mm))
		if asked := b.side.asked(); !slices.Equal(asked, []string{attemptID(mm, 1), attemptID(mm, 2)}) {
			t.Errorf("%q were asked for", asked)
		}
	})
	t.Run("nobody knows of it", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		_, mm := b.worker(t, "first-workers-1", nil)
		b.side.change(func(s *hostSide) { s.holds = true })
		b.until(t, func() string {
			if requests(b.host(t, "node-1")) == "" {
				return "nothing was asked for"
			}
			return ""
		})
		// a person takes the request away with kubectl
		change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
		b.side.change(func(s *hostSide) { s.holds = false })
		b.until(t, b.runs(t, mm))
		if asked := b.side.asked(); !slices.Equal(asked, []string{attemptID(mm, 2)}) {
			t.Errorf("%q were asked for", asked)
		}
	})
	t.Run("another operation runs first", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		b.cut = &cut{at: 3, how: cutStopped} // (it has the host, and asked for nothing)
		_, mm := b.worker(t, "first-workers-1", nil)
		b.side.change(func(s *hostSide) { s.holds = true })
		b.look(t)
		changeStatus(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a-look", Action: v1alpha1.ActionInspect, State: v1alpha1.OperationRunning, Step: "login", RequestedBy: "user:anna"}
		})
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling, "another operation runs on the host node-1"))
		if mm.Status.Install != nil {
			t.Errorf("an attempt was counted: %+v", mm.Status.Install)
		}
		b.side.change(func(s *hostSide) { s.holds = false })
		b.until(t, b.runs(t, mm))
		if asked := b.side.asked(); !slices.Equal(asked, []string{attemptID(mm, 1)}) {
			t.Errorf("%q were asked for", asked)
		}
	})
}

// TestGivenBackBeforeTheInstall: a person orders a host back whose install has not gone
// through. Nothing more is asked of it.
func TestGivenBackBeforeTheInstall(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	b.add(t, freeServer(t, "node-1", "2345678"))
	_, mm := b.worker(t, "first-workers-1", nil)
	b.side.fails = func(string) string { return "no" }
	b.until(t, func() string {
		if len(b.side.asked()) == 0 {
			return "no install was asked for"
		}
		return ""
	})
	b.side.stuck = true
	b.orders(t, "node-1")
	b.until(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonGivingBack))
	for range 40 { // (longer than the pause between two attempts)
		b.look(t)
	}
	if asked := b.side.asked(); len(asked) != 1 || b.host(t, "node-1").Annotations[v1alpha1.AnnotationOperation] != "" {
		t.Errorf("%q were asked for while the host is given back", asked)
	}
}

// TestWhatOnlyAPersonCanLift: a host on which no install goes now costs no attempt. The
// machine says what it is, and goes on once that is over.
func TestWhatOnlyAPersonCanLift(t *testing.T) {
	_, profiles := storage(t)
	for name, tc := range map[string]struct {
		breaks, mends func(*testing.T, *bench)
		reason        string
		words         []string
	}{
		"the decision about its disks is gone": {
			breaks: func(t *testing.T, b *bench) {
				change(t, b.apiServer, &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1"}}, func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = nil })
			},
			reason: v1alpha1.ReasonHostRefuses, words: []string{"no decision about its disks holds any more", "Delete the Machine: the host is given back, a person decides about it"},
		},
		"its disks are not as decided": {
			breaks: func(t *testing.T, b *bench) { b.looked(t, v1alpha1.DiskCheckDifferent) }, mends: func(t *testing.T, b *bench) { b.looked(t, v1alpha1.DiskCheckSame) },
			reason: v1alpha1.ReasonHostRefuses, words: []string{"no decision about its disks holds any more"},
		},
		"its account is paused": {
			breaks: func(t *testing.T, b *bench) { b.pausesAccount(t, true) }, mends: func(t *testing.T, b *bench) { b.pausesAccount(t, false) },
			reason: v1alpha1.ReasonHostRefuses, words: []string{"no install on the host node-1 now: it is one of a paused account", "counts no attempt"},
		},
		"it is in maintenance": {
			breaks: func(t *testing.T, b *bench) {
				change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
			},
			mends: func(t *testing.T, b *bench) {
				change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false })
			},
			reason: v1alpha1.ReasonHostRefuses, words: []string{"in maintenance"},
		},
		"its provider lost it": {
			breaks: func(t *testing.T, b *bench) { b.lists(t, metav1.ConditionFalse) }, mends: func(t *testing.T, b *bench) { b.lists(t, metav1.ConditionTrue) },
			reason: v1alpha1.ReasonHostRefuses, words: []string{"missing at the provider"},
		},
		"somebody made the Secret by hand": {
			breaks: func(t *testing.T, b *bench) {
				must(t, b.admin.Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1-install"}}))
			},
			mends: func(t *testing.T, b *bench) {
				must(t, b.admin.Delete(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1-install"}}))
			},
			reason: v1alpha1.ReasonHostRefuses, words: []string{"the Secret node-1-install in the inventory was not made by meshi", "delete it"},
		},
		"its machine configuration is wrong by now": {
			breaks: func(t *testing.T, b *bench) { b.gives(t, "kind: Config\n") }, mends: func(t *testing.T, b *bench) { b.gives(t, machineConfig(t, "worker")) },
			reason: v1alpha1.ReasonWrongConfig,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			b.add(t, freed(t, "node-1", "2345678"))
			b.side.fails = func(string) string { return "once" }
			m, mm := b.worker(t, "first-workers-1", nil)
			b.until(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling, "the next one is at"))
			tc.breaks(t, b)
			b.look(t)
			b.clock.add(24 * time.Hour)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, tc.reason, tc.words...))
			if mm.Status.Install.Attempts != 1 || len(b.side.asked()) != 1 {
				t.Errorf("attempts were counted: %+v, %q", mm.Status.Install, b.side.asked())
			}
			b.side.change(func(s *hostSide) { s.fails = nil })
			if tc.mends != nil {
				tc.mends(t, b)
				b.until(t, b.runs(t, mm))
				if asked := b.side.asked(); !slices.Equal(asked, []string{attemptID(mm, 1), attemptID(mm, 2)}) {
					t.Errorf("%q were asked for", asked)
				}
				return
			}
			b.goes(t, m, mm)
			b.until(t, b.gone(t, mm))
			if orders := b.side.ordered(); len(orders) != 1 || orders[0].ThenHold != "" {
				t.Errorf("the orders are %+v", orders)
			}
		})
	}
}

func (b *bench) pausesAccount(t *testing.T, paused bool) {
	t.Helper()
	change(t, b.apiServer, &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: account}}, func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = paused })
}

// looked has a look at the disks of node-1 find this of the decision about them.
func (b *bench) looked(t *testing.T, result v1alpha1.DiskCheckResult) {
	t.Helper()
	changeStatus(t, b.apiServer, &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1"}}, func(d *v1alpha1.MeshiHostDisks) {
		d.Status.LastCheck = &v1alpha1.DiskCheck{OperationID: "look", At: d.Spec.Decision.At, Survey: d.Status.Survey.Hash, Decision: d.Spec.Decision.Hash, Result: result}
		if result == v1alpha1.DiskCheckDifferent {
			d.Status.LastCheck.Differences = []string{"nvme0n1p9 (ext4, 20 GB) is new. It would be lost"}
		}
	})
}

// lists has the provider list the server of node-1, or not.
func (b *bench) lists(t *testing.T, status metav1.ConditionStatus) {
	t.Helper()
	changeStatus(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) {
		meta.SetStatusCondition(&h.Status.Conditions, metav1.Condition{Type: v1alpha1.ConditionListed, Status: status, Reason: "Test"})
	})
}

// gives has the bootstrap Secret of the workers have this value.
func (b *bench) gives(t *testing.T, value string) {
	t.Helper()
	change(t, b.apiServer, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: b.listed, Name: secretName}}, func(s *corev1.Secret) { s.Data[bootstrapValue] = []byte(value) })
}

// TestForeignProviderID: a provider ID that somebody else wrote gets a machine no host, and
// one that came after the claim no install; where the install had gone through by then, the
// machine is not ready.
func TestForeignProviderID(t *testing.T) {
	_, profiles := storage(t)
	writes := func(t *testing.T, b *bench, mm *v1alpha1.MeshiMachine) {
		change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = "meshi://hetzner-robot/2345679" })
	}
	t.Run("before the claim", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		// also the one of the very server that it would get
		_, mm := b.worker(t, "first-workers-1", func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			mm.Spec.ProviderID = "meshi://hetzner-robot/2345678"
		})
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID, "Delete its Machine"))
		if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil {
			t.Errorf("the host is claimed: %+v", h.Spec)
		}
	})
	t.Run("the finalizer stays until a person takes it off", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		m, mm := b.worker(t, "first-workers-1", func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			mm.Spec.ProviderID = "meshi://hetzner-robot/2345678"
		})
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID, "stays then until you remove its finalizer "+v1alpha1.FinalizerMachine))
		b.goes(t, m, mm)
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID, "no host is claimed for it, and nothing is stopped or erased", "remove the finalizer "+v1alpha1.FinalizerMachine))
	})
	t.Run("that of its own server, before it says which host it has", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		b.cut = &cut{at: 2, how: cutStopped} // (the claim is written, and nothing else)
		_, mm := b.worker(t, "first-workers-1", nil)
		b.look(t)
		if b.now(t, mm); mm.Status.HostRef != nil || !names(b.host(t, "node-1"), mm) {
			t.Fatalf("the machine says %+v", mm.Status.HostRef)
		}
		change(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = "meshi://hetzner-robot/2345678" })
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID, "nothing is installed"))
		if v1alpha1.Provisioned(mm) || mm.Status.HostRef == nil || len(b.side.asked()) > 0 {
			t.Errorf("the machine is %+v, and %q were asked for", mm.Status, b.side.asked())
		}
	})
	t.Run("before the install", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		b.cut = &cut{at: 3, how: cutStopped}
		_, mm := b.worker(t, "first-workers-1", nil)
		b.look(t)
		writes(t, b, mm)
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID, "nothing is installed"))
		if asked := b.side.asked(); len(asked) > 0 {
			t.Errorf("%q were asked for", asked)
		}
	})
	t.Run("during the install", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, profiles)
		b.add(t, freeServer(t, "node-1", "2345678"))
		_, mm := b.worker(t, "first-workers-1", nil)
		b.until(t, func() string {
			if len(b.side.asked()) == 0 {
				return "nothing was asked for"
			}
			return ""
		})
		writes(t, b, mm)
		b.until(t, b.saysNow(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionTrue, v1alpha1.ReasonInstalled))
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonForeignProviderID, "would never find the node"))
		if v1alpha1.Provisioned(mm) {
			t.Errorf("the machine is reported: %+v", mm.Status)
		}
	})
}

// TestDecisionFor: with which decision about the disks an install is asked for, and when
// with none because the host would refuse it.
func TestDecisionFor(t *testing.T) {
	const by = "machine:clusters-first/first-workers-1"
	blank := func(t *testing.T, s *server) { s.look(t, disk("sda", disks.DiskSSD, disks.Blank)) }
	data := func(t *testing.T, s *server) { s.look(t, disk("sda", disks.DiskSSD, disks.HasData)) }
	erase := disks.Wish{Way: disks.WayErase}
	// own is what the install makes of a decision before it starts: the machine's.
	own := func(s *server) {
		d := s.kept.Spec.Decision
		d.Source, d.By, d.Free, d.Policy = v1alpha1.DecisionByPerson, by, false, ""
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, *server)
		hash   bool // with the hash of the decision that is stored
		no     bool
	}{
		"empty disks": {change: blank},
		"empty disks, decided by an earlier attempt": {change: func(t *testing.T, s *server) {
			blank(t, s)
			s.decide(t, v1alpha1.DecisionByPerson, false, disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank})
			own(s)
		}},
		"empty disks that an install wrote to since": {change: func(t *testing.T, s *server) {
			blank(t, s)
			at := metav1.NewTime(lookedAt.Add(time.Minute))
			s.host.Status.Installs = []v1alpha1.HostInstall{{OperationID: "a", State: v1alpha1.InstallSucceeded, StartedAt: &at}}
		}, no: true},
		"data, and nobody decided": {change: data, no: true},
		"data that a person freed": {change: func(t *testing.T, s *server) { data(t, s); s.decide(t, v1alpha1.DecisionByPerson, true, erase) }, hash: true},
		"data that the rule freed, where the server waits": {change: func(t *testing.T, s *server) {
			data(t, s)
			s.decide(t, v1alpha1.DecisionByPolicy, true, erase)
			s.host.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalNew}
		}, hash: true},
		"the rule's, and the server is no new one any more": {change: func(t *testing.T, s *server) {
			data(t, s)
			s.decide(t, v1alpha1.DecisionByPolicy, true, erase)
		}, no: true},
		"the rule's, which an earlier attempt made the machine's": {change: func(t *testing.T, s *server) {
			data(t, s)
			s.decide(t, v1alpha1.DecisionByPolicy, true, erase)
			own(s)
			s.host.Status.Waiting = nil
		}, hash: true},
		"one that ran out": {change: func(t *testing.T, s *server) {
			data(t, s)
			s.decide(t, v1alpha1.DecisionByPerson, true, erase)
			s.host.Status.Waiting = nil
			d := s.kept.Spec.Decision
			at := metav1.NewTime(lookedAt.Add(-31 * 24 * time.Hour))
			end := metav1.NewTime(at.Add(v1alpha1.DecisionLife))
			d.At, d.Expires = at, &end
		}, no: true},
		"one that nobody can read": {change: func(t *testing.T, s *server) {
			data(t, s)
			s.decide(t, v1alpha1.DecisionByPerson, true, erase)
			s.kept.Spec.Decision.Text = "{"
		}, no: true},
		"one that leaves data": {change: func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.HasData), disk("sdb", disks.DiskSSD, disks.HasData))
			s.decide(t, v1alpha1.DecisionByPerson, true, disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: diskKey("sda"), Use: disks.UseSystem}, {Key: diskKey("sdb"), Use: disks.UseLeave}}})
		}, no: true},
		"nobody looked": {change: func(_ *testing.T, s *server) { s.kept, s.host.Status.Disks = nil, nil }, no: true},
		"data that a person decided about for an install of their own": {change: func(t *testing.T, s *server) {
			data(t, s)
			s.decide(t, v1alpha1.DecisionByPerson, false, erase)
		}, no: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := freeServer(t, "node-1", "2345678")
			tc.change(t, s)
			hash, ok := decisionFor(s.host, s.kept, by, lookedAt.Add(time.Hour))
			want := ""
			if tc.hash {
				want = s.kept.Spec.Decision.Hash
			}
			if ok == tc.no || hash != want {
				t.Errorf("%q, %v, want %q, %v (%s)", hash, ok, want, !tc.no, fmt.Sprint(hostdisks.Free(s.host, s.kept, lookedAt.Add(time.Hour))))
			}
		})
	}
}
