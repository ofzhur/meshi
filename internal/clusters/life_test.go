// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// life takes a worker from its first look to its last: it gets a host, runs, and gives the
// host back. It returns how the host was while the machine ran.
func (b *bench) life(t *testing.T) (ran *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) {
	t.Helper()
	b.add(t, freeServer(t, "node-1", "2345678"))
	m, mm := b.worker(t, "first-workers-1", nil)
	b.until(t, b.runs(t, mm))
	ran = b.host(t, "node-1")
	if c := ran.Spec.ConsumerRef; c == nil || *c != (corev1.ObjectReference{APIVersion: "infrastructure.cluster.x-k8s.io/v1alpha1", Kind: "MeshiMachine", Namespace: b.listed, Name: mm.Name, UID: mm.UID}) {
		t.Errorf("the claim is %+v", c)
	}
	if mm.Spec.ProviderID != "meshi://hetzner-robot/2345678" || mm.Status.FailureDomain != "fsn1" || mm.Status.HostRef == nil || *mm.Status.HostRef != (v1alpha1.MachineHostRef{Namespace: b.stock, Name: "node-1"}) ||
		!slices.Equal(mm.Status.Addresses, []v1alpha1.MachineAddress{{Type: "ExternalIP", Address: "192.0.2.17"}}) || !v1alpha1.Provisioned(mm) {
		t.Errorf("Cluster API is told %q, %+v", mm.Spec.ProviderID, mm.Status)
	}
	for _, kind := range []string{v1alpha1.ConditionHostClaimed, v1alpha1.ConditionInstalled, v1alpha1.ConditionReady} {
		if !meta.IsStatusConditionTrue(mm.Status.Conditions, kind) {
			t.Errorf("a machine that runs: %s is %+v", kind, meta.FindStatusCondition(mm.Status.Conditions, kind))
		}
	}
	b.goes(t, m, mm)
	b.until(t, b.gone(t, mm))
	b.until(t, b.given(t, "node-1"))
	return ran, mm
}

// TestLife: what a machine writes, in this order and nothing else, and what its host and
// the audit log say of it.
func TestLife(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	ran, mm := b.life(t)
	want := []string{
		"patch MeshiMachine",        // the finalizer and block-move
		"patch MeshiHost",           // the claim
		"patch MeshiMachine/status", // which host it has
		"patch MeshiMachine/status", // the first attempt is counted
		"patch MeshiHost",           // the request
		"create Secret",             // the machine configuration
		"patch MeshiMachine/status", // the install runs
		"patch MeshiMachine",        // the provider ID
		"patch MeshiMachine/status", // it is provisioned
		"patch MeshiHost",           // the order to give it back
		"patch MeshiMachine/status", // it is given back
		"patch MeshiMachine",        // the finalizer goes
	}
	if !slices.Equal(b.writes, want) {
		t.Errorf("meshi wrote %q, want %q", b.writes, want)
	}
	id := "machine-" + string(mm.UID) + "-1"
	if reqs := b.side.requests; len(reqs) != 1 || reqs[0].ID != id || reqs[0].Action != v1alpha1.ActionInstall || reqs[0].RequestedBy != "machine:"+b.listed+"/"+mm.Name || reqs[0].Force ||
		fmt.Sprint(reqs[0].Params) != "map[hostname:first-workers-1 profile:talos-1.15 profileSource:published]" {
		t.Errorf("the requests are %+v", reqs)
	}
	if orders := b.side.ordered(); len(orders) != 1 || orders[0].Disks != v1alpha1.GiveBackErase || !orders[0].Provisioned || orders[0].ThenHold != "" || orders[0].GiveUp || orders[0].By != "machine:"+b.listed+"/"+mm.Name || orders[0].At == nil {
		t.Errorf("the orders are %+v", orders)
	}
	if len(ran.Status.Installs) != 1 || ran.Spec.Hold != nil || ran.Spec.GiveBack != nil {
		t.Errorf("the host while the machine ran: %+v", ran)
	}
	claimed := b.audit.Named(audit.HostClaimed)
	if len(claimed) != 1 || len(b.audit.Events()) != 1 || claimed[0].Target.Name != "node-1" || claimed[0].Target.Namespace != b.stock || fmt.Sprint(claimed[0].Details) != "map[consumer:"+b.listed+"/"+mm.Name+"]" {
		t.Errorf("the audit log has %+v", b.audit.Events())
	}
	for _, step := range []string{`"a machine has a host"`, `"asked for the install of a machine"`, `"a machine runs"`, `"ordered to give the host of a machine back"`, `"a machine goes"`} {
		if lines := b.logs.with(step); len(lines) != 1 {
			t.Errorf("the log has %q of %s", lines, step)
		}
	}
	// no Secret of the install is left, and nobody made the host's objects say a secret
	var secrets corev1.SecretList
	must(t, b.admin.List(t.Context(), &secrets, client.InNamespace(b.stock)))
	if len(secrets.Items) > 0 {
		t.Errorf("left over: %+v", secrets.Items)
	}
	if text := fmt.Sprintf("%+v %+v", ran, b.audit.Events()); strings.Contains(text, installtest.PlantedToken) {
		t.Errorf("a secret is in %s", text)
	}
}

// TestLifeCut has each single write of a machine's life go wrong in each way, and meshi
// stop after each of them. The machine runs and goes all the same, on one host, with one
// install that went through, and the host is free in the end.
func TestLifeCut(t *testing.T) {
	_, profiles := storage(t)
	clean := newBench(t, profiles)
	clean.life(t)
	for _, how := range []string{cutConflict, cutRefused, cutLost, cutStopped} {
		for at := 1; at <= len(clean.writes); at++ {
			t.Run(fmt.Sprintf("write %d, %s: %s", at, clean.writes[at-1], how), func(t *testing.T) {
				t.Parallel()
				aCut(t, profiles, &cut{at: at, how: how})
			})
		}
	}
}

func aCut(t *testing.T, profiles *osprofile.Cache, c *cut) {
	b := newBench(t, profiles)
	b.cut = c
	ran, mm := b.life(t)
	if c.hit == "" {
		t.Error("nothing went wrong")
	}
	succeeded := 0
	for _, in := range ran.Status.Installs {
		if in.State == v1alpha1.InstallSucceeded {
			succeeded++
		}
	}
	attempt := int32(1)
	if c.at == 4 && (c.how == cutLost || c.how == cutStopped) {
		attempt = 2 // (the first was counted, and nobody knows whether it was asked for)
	}
	if asked := b.side.asked(); succeeded != 1 || !slices.Equal(asked, []string{attemptID(mm, attempt)}) {
		t.Errorf("%d installs went through, and %q were asked for", succeeded, asked)
	}
	if orders := b.side.ordered(); len(orders) != 1 || orders[0].Disks != v1alpha1.GiveBackErase || !orders[0].Provisioned {
		t.Errorf("the orders are %+v", orders)
	}
}

// TestLifeWithSlowCaches: nothing is done twice where the caches are one look behind all
// the time.
func TestLifeWithSlowCaches(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	b.lags = true
	_, mm := b.life(t)
	if asked := b.side.asked(); !slices.Equal(asked, []string{attemptID(mm, 1)}) {
		t.Errorf("%q were asked for", asked)
	}
	if orders := b.side.ordered(); len(orders) != 1 {
		t.Errorf("the orders are %+v", orders)
	}
}

// TestTwoMachinesOneHost: one of them gets it, and the other one says what it waits for and
// takes the same server once it came back.
func TestTwoMachinesOneHost(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	b.add(t, freeServer(t, "node-1", "2345678"))
	m1, mm1 := b.worker(t, "first-workers-1", nil)
	_, mm2 := b.worker(t, "first-workers-2", nil)
	b.until(t, b.runs(t, mm1))
	b.calm(t, b.saysNow(t, mm2, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonNoHost, "1 host has these labels: 1 claimed"))
	if mm2.Status.HostRef != nil || mm2.Status.Install != nil || mm2.Spec.ProviderID != "" {
		t.Errorf("a machine without a host: %+v", mm2.Status)
	}
	// one that never had a host goes at once, whatever its Machine is
	_, mm3 := b.worker(t, "first-workers-3", nil)
	b.until(t, b.saysNow(t, mm3, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonNoHost))
	must(t, b.admin.Delete(t.Context(), mm3))
	b.until(t, b.gone(t, mm3))

	b.goes(t, m1, mm1)
	b.until(t, b.runs(t, mm2))
	h := b.host(t, "node-1")
	if h.Spec.ConsumerRef.UID != mm2.UID || len(h.Status.Installs) != 2 {
		t.Errorf("the host of the second machine: %+v, %+v", h.Spec, h.Status.Installs)
	}
	if b.now(t, mm1) {
		t.Errorf("the first machine is still there: %+v", mm1)
	}
}

// TestSecondOfAName: a machine ran on a server and went, and another one of its name has the
// server now. It is installed for itself, goes with a give-back of its own, and what ended
// for the first is no end of its own.
func TestSecondOfAName(t *testing.T) {
	_, profiles := storage(t)
	second := func(t *testing.T) (*bench, *clusterv1.Machine, *v1alpha1.MeshiMachine) {
		t.Helper()
		b := newBench(t, profiles)
		m, mm := b.ran(t, nil)
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
		b.torn(t, m)
		m, mm = b.worker(t, "first-workers-1", nil)
		b.until(t, b.runs(t, mm))
		return b, m, mm
	}
	t.Run("its life", func(t *testing.T) {
		t.Parallel()
		b, m, mm := second(t)
		if asked := b.side.asked(); len(asked) != 2 || asked[1] != attemptID(mm, 1) {
			t.Errorf("%q were asked for", asked)
		}
		b.goes(t, m, mm)
		b.until(t, b.gone(t, mm))
		if orders := b.side.ordered(); len(orders) != 2 {
			t.Errorf("the orders are %+v", orders)
		}
	})
	t.Run("its claim is gone", func(t *testing.T) {
		t.Parallel()
		b, m, mm := second(t)
		change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef, h.Spec.Hold = nil, &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse}
			controllerutil.RemoveFinalizer(h, v1alpha1.FinalizerClaimed)
		})
		b.goes(t, m, mm)
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotClaimed, "may still run"))
	})
}

// TestNoSecondHost: a machine that had a host gets no second one, also where the cache does
// not show yet that it had one.
func TestNoSecondHost(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	_, mm := b.worker(t, "first-workers-1", nil)
	b.until(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonNoHost))
	b.add(t, freeServer(t, "node-1", "2345678"))
	b.add(t, freeServer(t, "node-2", "2345679"))
	before, err := b.snapshot(t.Context())
	must(t, err)
	b.look(t)
	if b.now(t, mm); mm.Status.HostRef == nil || mm.Status.HostRef.Name != "node-1" {
		t.Fatalf("the machine has %+v", mm.Status.HostRef)
	}
	change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef, h.Spec.Hold = nil, &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse}
		delete(h.Annotations, v1alpha1.AnnotationOperation)
		controllerutil.RemoveFinalizer(h, v1alpha1.FinalizerClaimed)
	})
	b.cached, b.stale = before, 1
	b.look(t)
	if c := b.host(t, "node-2").Spec.ConsumerRef; c != nil {
		t.Errorf("a machine that had node-1 claims node-2 too: %+v", c)
	}
}

// afterDisks calls seen after each look at what is kept of a host's disks, before the
// caller has it.
type afterDisks struct {
	client.Reader
	seen func()
}

func (a afterDisks) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	err := a.Reader.Get(ctx, key, o, opts...)
	if _, ok := o.(*v1alpha1.MeshiHostDisks); ok {
		a.seen()
	}
	return err
}

// TestDecisionReplacedBeforeTheClaim: a person decides anew, for an install of their own,
// between the last look at the decision and the claim. The machine does not take the host.
func TestDecisionReplacedBeforeTheClaim(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	b.add(t, freed(t, "node-1", "2345678"))
	own := freeServer(t, "node-1", "2345678")
	own.look(t, disk("nvme0n1", disks.DiskNVMe, disks.HasData))
	own.decide(t, v1alpha1.DecisionByPerson, false, disks.Wish{Way: disks.WayErase})
	looks := 0
	b.r.claims.inventory.live = afterDisks{b.r.claims.inventory.live, func() {
		if looks++; looks != 2 { // (the second is the last one before the claim)
			return
		}
		if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil {
			t.Errorf("the host is claimed already: %+v", h.Spec)
		}
		change(t, b.apiServer, &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: "node-1"}}, func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = own.kept.Spec.Decision })
	}}
	_, mm := b.worker(t, "first-workers-1", nil)
	b.look(t)
	b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonNoHost, "1 whose disks are not free"))
	if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil || controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) || len(b.side.asked()) > 0 || mm.Status.HostRef != nil {
		t.Errorf("the host is %+v, and %q were asked for", h.Spec, b.side.asked())
	}
}

// TestClaimBetweenProcesses: two processes that both take themselves for the leader. One of
// them looks at the hosts, then the other one claims, and the first goes on with what it
// saw: it takes its claim back before anybody was asked for anything.
func TestClaimBetweenProcesses(t *testing.T) {
	_, profiles := storage(t)
	b := newBench(t, profiles)
	b.add(t, freeServer(t, "node-1", "2345678"))
	b.add(t, freeServer(t, "node-2", "2345679"))
	m, mm := b.worker(t, "first-workers-1", nil)
	b.side.change(func(s *hostSide) { s.holds = true })
	b.look(t) // (the finalizer, and the claim of the first process)
	must(t, b.admin.Get(t.Context(), client.ObjectKeyFromObject(mm), mm))
	change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Finalizers, h.Annotations = nil, nil, nil })
	changeStatus(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Status = v1alpha1.MeshiMachineStatus{} })

	one, two := b.r.claims, b.r.claims
	selector, err := hostSelector(&mm.Spec.HostSelector)
	must(t, err)
	w := want{selector: selector, installs: anywhere}
	// the second process reads the hosts, and the first one claims before it goes on; and the
	// host's side writes to a host as soon as it sees a claim
	lists := 0
	two.inventory.live = afterList{two.inventory.live, func() {
		switch lists++; lists {
		case 1:
			got, err := one.take(t.Context(), mm, w)
			if err != nil || got.host == nil || got.host.Name != "node-1" {
				t.Errorf("the first process: %v, %v", got, err)
			}
		case 2:
			if h := b.host(t, "node-2"); !names(h, mm) {
				t.Errorf("the second process claimed nothing: %+v", h.Spec)
			}
			changeStatus(t, b.apiServer, b.host(t, "node-2"), func(h *v1alpha1.MeshiHost) { h.Status.Phase = v1alpha1.HostClaimed })
		}
	}}
	two.one = &sync.Mutex{}
	got, err := two.take(t.Context(), mm, w)
	if !errors.Is(err, errTwice) || got.host != nil {
		t.Errorf("the second process: %v, %v", got, err)
	}
	if h1, h2 := b.host(t, "node-1"), b.host(t, "node-2"); !names(h1, mm) || h2.Spec.ConsumerRef != nil || len(h2.Finalizers) > 0 {
		t.Errorf("the claims are %+v and %+v, %v", h1.Spec.ConsumerRef, h2.Spec.ConsumerRef, h2.Finalizers)
	}
	changeStatus(t, b.apiServer, b.host(t, "node-2"), func(h *v1alpha1.MeshiHost) { h.Status.Phase = v1alpha1.HostAvailable })
	if got, err = two.take(t.Context(), mm, w); err != nil || got.host == nil || got.host.Name != "node-1" {
		t.Errorf("the second process finds the claim of the first: %v, %v", got, err)
	}

	// one that the machine says it has is not taken back any more
	changeStatus(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) {
		mm.Status.HostRef = &v1alpha1.MachineHostRef{Namespace: b.stock, Name: "node-1"}
	})
	if err := two.back(t.Context(), mm, b.host(t, "node-1")); !errors.Is(err, errFaster) || !names(b.host(t, "node-1"), mm) {
		t.Errorf("the host of a machine was taken from it: %v", err)
	}
	changeStatus(t, b.apiServer, mm, func(mm *v1alpha1.MeshiMachine) { mm.Status.HostRef = nil })

	// a machine that somebody deleted meanwhile gets none
	change(t, b.apiServer, b.host(t, "node-1"), func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Finalizers = nil, nil })
	b.goes(t, m, mm)
	if _, err := one.take(t.Context(), mm, w); !errors.Is(err, errFaster) {
		t.Errorf("a machine that is being deleted: %v", err)
	}
	if h := b.host(t, "node-1"); h.Spec.ConsumerRef != nil {
		t.Errorf("a machine that is being deleted has the host: %+v", h.Spec)
	}
}

// afterList calls seen after each list, before the caller has it.
type afterList struct {
	client.Reader
	seen func()
}

func (a afterList) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	err := a.Reader.List(ctx, list, opts...)
	a.seen()
	return err
}
