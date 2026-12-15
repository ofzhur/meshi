// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// archiveHost archives a host as the API does: spec.archive set and the
// account's owner reference removed in one write. Its refresh request,
// which the harness has no host controller to run, goes too.
func archiveHost(t *testing.T, c client.Client, name, reason string) {
	t.Helper()
	ctx := context.Background()
	var h v1alpha1.MeshiHost
	if err := c.Get(ctx, types.NamespacedName{Namespace: "inventory", Name: name}, &h); err != nil {
		t.Fatal(err)
	}
	h.Spec.Archive = v1alpha1.NewArchive(&h, reason, "token:admin", time.Now().Truncate(time.Second))
	h.OwnerReferences = slices.DeleteFunc(h.OwnerReferences, v1alpha1.IsAccountOwner)
	delete(h.Annotations, v1alpha1.AnnotationOperation)
	if err := c.Update(ctx, &h); err != nil {
		t.Fatal(err)
	}
}

func (h *syncHarness) host(t *testing.T, name string) *v1alpha1.MeshiHost {
	t.Helper()
	var host v1alpha1.MeshiHost
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: h.key.Namespace, Name: name}, &host); err != nil {
		t.Fatal(err)
	}
	return &host
}

// drain returns the events recorded so far.
func drain(rec *events.FakeRecorder) []string {
	var got []string
	for {
		select {
		case e := <-rec.Events:
			got = append(got, e)
		default:
			return got
		}
	}
}

func hasEvent(evs []string, prefix string) bool {
	return slices.ContainsFunc(evs, func(e string) bool { return strings.HasPrefix(e, prefix) })
}

// TestSyncArchivedHost: the sync keeps recording what the listing says
// of an archived host, but never owns it again, asks for no refresh, and
// a listing without it is no warning; listed again, it stays archived.
func TestSyncArchivedHost(t *testing.T) {
	h := newSyncHarness(t, interceptor.Funcs{})
	rec := events.NewFakeRecorder(100)
	h.r.Recorder = rec
	h.reconcile(t)
	legacy := robotHost(fakehetzner.RobotLegacy)
	if got := historyTypes(h.host(t, legacy)); got != "Discovered" {
		t.Errorf("history of a new host: %s", got)
	}
	archiveHost(t, h.c, legacy, "cancelled at Hetzner")
	archivedAt := h.host(t, legacy).Spec.Archive.ArchivedAt
	drain(rec)

	h.r.Options.Clock = shiftedClock(2 * time.Hour)
	h.reconcile(t)
	got := h.host(t, legacy)
	if len(got.OwnerReferences) != 0 {
		t.Errorf("the archived host is owned again: %+v", got.OwnerReferences)
	}
	if v, ok := got.Annotations[v1alpha1.AnnotationOperation]; ok {
		t.Errorf("the sync asked for an operation on the archived host: %s", v)
	}
	if got.Status.Phase != v1alpha1.HostArchived || got.Status.Provider.Status != "cancelled" ||
		got.Status.LastSeen == nil || !got.Status.LastSeen.After(time.Now().Add(time.Hour)) {
		t.Errorf("status %s, provider %q, last seen %v", got.Status.Phase, got.Status.Provider.Status, got.Status.LastSeen)
	}
	if err := cond(got.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionTrue, ReasonListed); err != nil {
		t.Error(err)
	}
	if hist := got.Status.History; historyTypes(got) != "Discovered,Archived" ||
		hist[1].By != "token:admin" || hist[1].Message != "cancelled at Hetzner" || !hist[1].Time.Equal(&archivedAt) {
		t.Errorf("history %+v", hist)
	}
	evs := drain(rec)
	if !hasEvent(evs, "Normal Archived archived by token:admin: cancelled at Hetzner") {
		t.Errorf("events %q lack Archived", evs)
	}
	// the other hosts keep their owner
	for _, host := range h.hosts(t) {
		if host.Name != legacy && metav1.GetControllerOf(&host) == nil {
			t.Errorf("host %s lost its owner", host.Name)
		}
	}

	// the listing no longer has it, nor another server
	server, _ := h.robot.Server(fakehetzner.RobotLegacy)
	h.robot.RemoveServer(fakehetzner.RobotLegacy)
	h.robot.RemoveServer(fakehetzner.RobotCI)
	h.r.Options.Clock = shiftedClock(4 * time.Hour)
	h.reconcile(t)
	got = h.host(t, legacy)
	if err := cond(got.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionFalse, ReasonNotListed); err != nil {
		t.Error(err)
	}
	if got.Status.Phase != v1alpha1.HostArchived || historyTypes(got) != "Discovered,Archived,Missing" {
		t.Errorf("phase %s, history %s", got.Status.Phase, historyTypes(got))
	}
	evs = drain(rec)
	// one warning for the CI server, none for the archived one
	if !hasEvent(evs, "Warning HostsMissing 1 servers are no longer listed") {
		t.Errorf("events %q: want HostsMissing for one server", evs)
	}
	if n := len(slices.DeleteFunc(slices.Clone(evs), func(e string) bool { return !strings.HasPrefix(e, "Warning NotListed") })); n != 1 {
		t.Errorf("%d NotListed events, want 1 (the CI server): %q", n, evs)
	}
	if ci := h.host(t, robotHost(fakehetzner.RobotCI)); ci.Status.Phase != v1alpha1.HostMissing {
		t.Errorf("the CI host is %s", ci.Status.Phase)
	}

	// listed again: it stays archived, without an owner; a person restores it
	h.robot.AddServer(server)
	h.r.Options.Clock = shiftedClock(6 * time.Hour)
	h.reconcile(t)
	got = h.host(t, legacy)
	if got.Status.Phase != v1alpha1.HostArchived || len(got.OwnerReferences) != 0 || got.Annotations[v1alpha1.AnnotationOperation] != "" {
		t.Errorf("phase %s, owners %+v, annotations %v", got.Status.Phase, got.OwnerReferences, got.Annotations)
	}
	hist := got.Status.History
	if historyTypes(got) != "Discovered,Archived,Missing,Listed" || hist[3].Phase != v1alpha1.HostArchived {
		t.Errorf("history %+v", hist)
	}
	if err := cond(got.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionTrue, ReasonListed); err != nil {
		t.Error(err)
	}
	if evs := drain(rec); hasEvent(evs, "Normal Archived") || hasEvent(evs, "Warning NotListed") {
		t.Errorf("events %q", evs)
	}
}

// TestSyncHostArchivedDuringSync: a host without an owner that a person
// archives while a sync runs is not owned again by that sync's write,
// which is locked to the copy the sync read.
func TestSyncHostArchivedDuringSync(t *testing.T) {
	legacy := robotHost(fakehetzner.RobotLegacy)
	var armed atomic.Bool
	h := newSyncHarness(t, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if obj.GetName() == legacy && armed.CompareAndSwap(true, false) {
				archiveHost(t, c, legacy, "")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	h.reconcile(t)
	// a host without an owner (its account's owner reference removed)
	host := h.host(t, legacy)
	host.OwnerReferences = nil
	if err := h.c.Update(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	h.r.Options.Clock = shiftedClock(2 * time.Hour)
	h.reconcile(t)
	if armed.Load() {
		t.Fatal("the host was not patched")
	}
	got := h.host(t, legacy)
	if got.Spec.Archive == nil || len(got.OwnerReferences) != 0 || got.Status.Phase != v1alpha1.HostArchived {
		t.Errorf("archive %+v, owners %+v, phase %s", got.Spec.Archive, got.OwnerReferences, got.Status.Phase)
	}
	// a host without an owner that is not archived gets its account back
	ci := h.host(t, robotHost(fakehetzner.RobotCI))
	ci.OwnerReferences = nil
	if err := h.c.Update(context.Background(), ci); err != nil {
		t.Fatal(err)
	}
	h.r.Options.Clock = shiftedClock(4 * time.Hour)
	h.reconcile(t)
	if owner := metav1.GetControllerOf(h.host(t, ci.Name)); owner == nil || owner.Name != "robot-main" {
		t.Errorf("owner %+v", owner)
	}
}

// TestSyncReaddedAccount: an account deleted and added again under the
// same name finds the archived hosts it left (archived hosts have no
// owner, so they outlive it) and leaves them archived.
func TestSyncReaddedAccount(t *testing.T) {
	h := newSyncHarness(t, interceptor.Funcs{})
	h.reconcile(t)
	legacy := robotHost(fakehetzner.RobotLegacy)
	archiveHost(t, h.c, legacy, "returned")
	ctx := context.Background()

	// the account goes, and with it (garbage collection) the hosts it owns
	acct := h.account(t)
	if err := h.c.Delete(ctx, acct); err != nil {
		t.Fatal(err)
	}
	for _, host := range h.hosts(t) {
		if accountOwned(&host) {
			if err := h.c.Delete(ctx, &host); err != nil {
				t.Fatal(err)
			}
		}
	}
	if hosts := h.hosts(t); len(hosts) != 1 || hosts[0].Name != legacy {
		t.Fatalf("%d hosts left", len(hosts))
	}

	// the same name again, a new object
	again := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: acct.Namespace, Name: acct.Name, UID: "8f2c1d4e-0000-4000-8000-000000000002", Generation: 1},
		Spec:       acct.Spec,
	}
	if err := h.c.Create(ctx, again); err != nil {
		t.Fatal(err)
	}
	h.r.Options.Clock = shiftedClock(2 * time.Hour)
	h.reconcile(t)
	hosts := h.hosts(t)
	if len(hosts) != 10 {
		t.Fatalf("%d hosts, want 10", len(hosts))
	}
	for _, host := range hosts {
		owner := metav1.GetControllerOf(&host)
		switch {
		case host.Name == legacy:
			if owner != nil || host.Status.Phase != v1alpha1.HostArchived || host.Spec.Archive.Reason != "returned" {
				t.Errorf("the archived host: owner %+v, phase %s", owner, host.Status.Phase)
			}
		case owner == nil || owner.UID != again.UID:
			t.Errorf("host %s: owner %+v, want the new account", host.Name, owner)
		}
	}
}

// TestArchivedHost runs the controllers on a host archived with kubectl:
// the host controller removes its account's owner reference and runs no
// operation on it; the sync records the listing without owning it again;
// restored, it is Missing or Available as the listing says.
func TestArchivedHost(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	ctx := context.Background()
	robot := s.robotAccount(t, ns, "robot-main", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	name := robotHost(fakehetzner.RobotLegacy)
	key := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}

	at := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	patch := fmt.Sprintf(`{"spec":{"archive":{"reason":"returned","archivedBy":"kubectl","archivedAt":%q}}}`, at)
	if err := s.c.Patch(ctx, key.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		t.Fatal(err)
	}
	h := s.waitHost(t, ns, name, "archived, without an owner", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostArchived {
			return fmt.Errorf("phase %s", h.Status.Phase)
		}
		if accountOwned(h) {
			return fmt.Errorf("owners %+v", h.OwnerReferences)
		}
		return nil
	})
	if hist := h.Status.History; len(hist) < 2 || hist[0].Type != v1alpha1.HistoryDiscovered ||
		hist[len(hist)-1].Type != v1alpha1.HistoryArchived || hist[len(hist)-1].By != "kubectl" || hist[len(hist)-1].Message != "returned" {
		t.Errorf("history %+v", hist)
	}
	if e := s.waitEvent(t, ns, name, EventArchived); e.Note != "archived by kubectl: returned" {
		t.Errorf("event %q", e.Note)
	}

	// a sync records the listing, and neither owns nor refreshes the host
	lastOp, lastSeen := h.Status.LastOperation.DeepCopy(), h.Status.LastSeen
	s.syncAndWait(t, ns, "robot-main")
	h, _ = s.getHost(ns, name)
	if accountOwned(h) || h.Annotations[v1alpha1.AnnotationOperation] != "" || h.Status.LastOperation.ID != lastOp.ID {
		t.Errorf("after a sync: owners %+v, annotations %v, last operation %+v", h.OwnerReferences, h.Annotations, h.Status.LastOperation)
	}
	if !h.Status.LastSeen.After(lastSeen.Time) && !h.Status.LastSeen.Equal(lastSeen) {
		t.Errorf("last seen %s, before %s", h.Status.LastSeen, lastSeen)
	}

	// an operation asked for anyway fails, and nothing reaches the provider
	req := s.requestOperation(t, ns, name, v1alpha1.ActionPowerOff, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the host is archived") {
		t.Errorf("operation on an archived host: %+v", op)
	}
	if srv, _ := robot.Server(fakehetzner.RobotLegacy); srv.Power == "shut off" {
		t.Error("the archived server was switched off")
	}
	if e := h.Status.History[len(h.Status.History)-1]; e.Type != v1alpha1.HistoryOperation || e.Action != v1alpha1.ActionPowerOff ||
		e.State != string(v1alpha1.OperationFailed) || e.By != "admin" || e.OperationID != req.ID {
		t.Errorf("history entry %+v", e)
	}

	// the listing loses it: no warning, it stays archived
	robot.RemoveServer(fakehetzner.RobotLegacy)
	s.syncAndWait(t, ns, "robot-main")
	h, _ = s.getHost(ns, name)
	if err := cond(h.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionFalse, ReasonNotListed); err != nil || h.Status.Phase != v1alpha1.HostArchived {
		t.Errorf("phase %s: %v", h.Status.Phase, err)
	}
	if e := h.Status.History[len(h.Status.History)-1]; e.Type != v1alpha1.HistoryMissing {
		t.Errorf("history entry %+v", e)
	}
	var list eventsv1.EventList
	if err := s.c.List(ctx, &list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	for _, e := range list.Items {
		if e.Reason == ReasonNotListed || e.Reason == "HostsMissing" {
			t.Errorf("event %s of %s: %s", e.Reason, e.Regarding.Name, e.Note)
		}
	}

	// restored as the API does, with its owner back: Missing
	acct, err := s.getAccount(ns, "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := json.Marshal(metav1.NewControllerRef(acct, v1alpha1.GroupVersion.WithKind("MeshiAccount")))
	if err != nil {
		t.Fatal(err)
	}
	patch = fmt.Sprintf(`{"spec":{"archive":null},"metadata":{"ownerReferences":[%s]}}`, owner)
	if err := s.c.Patch(ctx, key.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		t.Fatal(err)
	}
	h = s.waitHost(t, ns, name, "restored", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostMissing {
			return fmt.Errorf("phase %s", h.Status.Phase)
		}
		return nil
	})
	if e := h.Status.History[len(h.Status.History)-1]; e.Type != v1alpha1.HistoryRestored || e.Phase != v1alpha1.HostMissing {
		t.Errorf("history entry %+v", e)
	}
	s.waitEvent(t, ns, name, EventRestored)
	// the next sync keeps its owner
	s.syncAndWait(t, ns, "robot-main")
	if h, _ = s.getHost(ns, name); metav1.GetControllerOf(h) == nil || metav1.GetControllerOf(h).UID != acct.UID {
		t.Errorf("owners %+v", h.OwnerReferences)
	}
}
