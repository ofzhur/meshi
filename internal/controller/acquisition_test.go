// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
)

const gateNamespace = "meshi-test"

// gate is an account of a fake Cloud project with both controllers,
// which the test calls itself, over an in-memory client: nothing runs
// but what it calls, and the clock stands still until it moves it.
type gate struct {
	t        *testing.T
	c        client.Client
	clock    *testClock
	audit    *audit.MemoryRecorder
	events   *events.FakeRecorder
	cloud    *fakehetzner.Cloud
	accounts *AccountReconciler
	hosts    *HostReconciler
	// cached is what the controllers read their hosts from: c, or a copy of
	// them that is behind (behind).
	cached *laggingClient
	// failStatus has the status writes of a host fail: its name.
	failStatus string
	// failPatch has the other writes of a host fail: its name.
	failPatch string
	// failSecrets has the deletes of Secrets fail.
	failSecrets bool
	// asked are the addresses the inspections logged in to.
	asked []string
	// inspect answers an inspection or an acquisition; nil: the reading of
	// a healthy server.
	inspect func(context.Context, inspect.Target) (*inspect.Result, error)
}

// gateServer is a Cloud server of 2 GB and one disk with an address of
// its own.
func gateServer(id int) fakehetzner.CloudServer {
	return fakehetzner.CloudServer{
		ID: int64(id), Name: fmt.Sprintf("node-%d", id), Type: "cpx11", Location: "nbg1",
		IPv4: fmt.Sprintf("192.0.2.%d", id%250+1), Image: "debian-12",
	}
}

// newGate makes the account cloud-main with the servers of ids; mutate
// changes it before it is created, opts the controllers' options. Each gate
// has a store and a clock of its own: a test that lets days pass runs beside
// others (t.Parallel).
func newGate(t *testing.T, ids []int, mutate func(*v1alpha1.MeshiAccount), opts func(*Options)) *gate {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	g := &gate{
		t: t, clock: &testClock{now: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)},
		audit: &audit.MemoryRecorder{}, events: events.NewFakeRecorder(10000),
	}
	servers := make([]fakehetzner.CloudServer, 0, len(ids))
	for _, id := range ids {
		servers = append(servers, gateServer(id))
	}
	g.cloud = fakehetzner.NewCloud("cloud-token-meshitest", servers)
	g.cloud.SetActionDuration(0)
	uid := 0
	g.c = fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.MeshiHost{}, &v1alpha1.MeshiAccount{}, &v1alpha1.MeshiHostDisks{}).
		WithIndex(&v1alpha1.MeshiHost{}, IndexHostAccount, func(o client.Object) []string {
			return []string{o.(*v1alpha1.MeshiHost).Spec.AccountRef.Name}
		}).
		WithInterceptorFuncs(interceptor.Funcs{
			// the API server gives every object a UID; the fake does not
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				uid++
				obj.SetUID(types.UID(fmt.Sprintf("uid-%d", uid)))
				return c.Create(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*v1alpha1.MeshiHost); ok && g.failPatch == obj.GetName() {
					return errors.New("the API server did not answer")
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*corev1.Secret); ok && g.failSecrets {
					return errors.New("the API server did not answer")
				}
				return c.Delete(ctx, obj, opts...)
			},
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if _, ok := obj.(*v1alpha1.MeshiHost); ok && g.failStatus == obj.GetName() {
					return errors.New("the API server did not answer")
				}
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	g.create(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: "cloud-credentials"},
		Data:       map[string][]byte{"token": []byte("cloud-token-meshitest"), "url": []byte(newServer(t, g.cloud))},
	})
	sshd, err := inspecttest.Start("")
	if err != nil {
		t.Fatal(err)
	}
	_ = sshd.Close()
	g.create(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: "inspection-key"},
		Data:       map[string][]byte{v1alpha1.SSHPrivateKey: sshd.ClientKeyPEM},
	})
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: "cloud-main"},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: "hetzner-cloud", CredentialsRef: v1alpha1.SecretReference{Name: "cloud-credentials"},
			Inspection:  &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: 22},
			Acquisition: &v1alpha1.AcquisitionSpec{Enabled: true},
		},
	}
	if mutate != nil {
		mutate(acct)
	}
	g.create(acct)
	o := Options{
		Clock: g.clock, Audit: g.audit, Cache: ispclient.New(g.c, ispclient.Options{}),
		Inspect: func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
			g.asked = append(g.asked, target.Address)
			if g.inspect != nil {
				return g.inspect(ctx, target)
			}
			return healthy(), nil
		},
	}
	if opts != nil {
		opts(&o)
	}
	o = o.withDefaults(nil)
	g.cached = &laggingClient{Client: g.c}
	g.accounts = &AccountReconciler{Client: g.cached, APIReader: g.c, Scheme: scheme, Recorder: g.events, Options: o}
	g.hosts = &HostReconciler{Client: g.cached, APIReader: g.c, Scheme: scheme, Recorder: g.events, Options: o}
	return g
}

// healthy is what a login finds on a server with nothing wrong.
func healthy() *inspect.Result {
	return &inspect.Result{
		Hardware: v1alpha1.HostHardware{
			Arch: "amd64", CPU: v1alpha1.HostCPU{Cores: 2, Threads: 2}, Memory: resource.NewQuantity(2<<30, resource.BinarySI),
			Disks: []v1alpha1.HostDisk{{Name: "sda", Size: resource.MustParse("40G"), Type: "ssd", Health: v1alpha1.DiskHealthOK}},
		},
		HostKey:  "SHA256:test",
		Readings: inspect.Readings{Root: true, MemoryFrom: inspect.MemoryFromLsmem, DisksRead: true},
	}
}

func (g *gate) create(o client.Object) {
	g.t.Helper()
	if err := g.c.Create(context.Background(), o); err != nil {
		g.t.Fatalf("creating %s: %v", o.GetName(), err)
	}
}

func (g *gate) account() *v1alpha1.MeshiAccount {
	g.t.Helper()
	acct := &v1alpha1.MeshiAccount{}
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: "cloud-main"}, acct); err != nil {
		g.t.Fatal(err)
	}
	return acct
}

// changeAccount changes the account's spec.
func (g *gate) changeAccount(mutate func(*v1alpha1.MeshiAccountSpec)) {
	g.t.Helper()
	acct := g.account()
	mutate(&acct.Spec)
	if err := g.c.Update(context.Background(), acct); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gate) setAcquisition(on bool) {
	g.t.Helper()
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: on} })
}

// cameLater has the account's servers be ones that came after its
// acquisition was turned on, as a sync that found none of them leaves it:
// meshi acquires them by itself. Without it they were there before
// (arrival_test.go).
func (g *gate) cameLater() {
	g.t.Helper()
	acct := g.account()
	acct.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{EnabledSince: ptrTime(g.clock.Now())}
	if err := g.c.Status().Update(context.Background(), acct); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gate) host(id int) *v1alpha1.MeshiHost {
	g.t.Helper()
	h := &v1alpha1.MeshiHost{}
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(id)}, h); err != nil {
		g.t.Fatal(err)
	}
	return h
}

// changeHost changes a host's spec and metadata, setHost its status.
func (g *gate) changeHost(id int, mutate func(*v1alpha1.MeshiHost)) {
	g.t.Helper()
	h := g.host(id)
	mutate(h)
	if err := g.c.Update(context.Background(), h); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gate) setHost(id int, mutate func(*v1alpha1.MeshiHost)) {
	g.t.Helper()
	h := g.host(id)
	mutate(h)
	if err := g.c.Status().Update(context.Background(), h); err != nil {
		g.t.Fatal(err)
	}
}

// sync has the account synced now, as a person's "Sync now" does.
func (g *gate) sync() {
	g.t.Helper()
	acct := g.account()
	if acct.Annotations == nil {
		acct.Annotations = map[string]string{}
	}
	acct.Annotations[v1alpha1.AnnotationSyncRequested] = newOperationID()
	if err := g.c.Update(context.Background(), acct); err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.accounts.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(acct)}); err != nil {
		g.t.Fatalf("syncing: %v", err)
	}
}

// run has the host controller look at a host once.
func (g *gate) run(id int) {
	g.t.Helper()
	if _, err := g.hosts.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(id)}}); err != nil {
		g.t.Fatalf("reconciling %s: %v", cloudHost(id), err)
	}
}

// discover syncs the account and runs the hosts' first refreshes.
func (g *gate) discover(ids ...int) {
	g.t.Helper()
	g.sync()
	for _, id := range ids {
		g.run(id)
	}
}

// ask puts a person's request on a host.
func (g *gate) ask(id int, action string, params map[string]string) v1alpha1.OperationRequest {
	g.t.Helper()
	req := v1alpha1.OperationRequest{ID: newOperationID(), Action: action, RequestedBy: "ops", RequestedAt: g.clock.Now(), Params: params}
	g.changeHost(id, func(h *v1alpha1.MeshiHost) {
		if h.Annotations == nil {
			h.Annotations = map[string]string{}
		}
		h.Annotations[v1alpha1.AnnotationOperation] = req.String()
	})
	return req
}

// requested is the operation requested of a host, with who asked for it;
// "" without one.
func (g *gate) requested(id int) string {
	g.t.Helper()
	value := g.host(id).Annotations[v1alpha1.AnnotationOperation]
	if value == "" {
		return ""
	}
	req, err := v1alpha1.ParseOperationRequest(value)
	if err != nil {
		g.t.Fatal(err)
	}
	return req.Action + " by " + req.RequestedBy
}

// requestedOf are the hosts an operation is requested of.
func (g *gate) requestedOf(ids ...int) []int {
	g.t.Helper()
	var out []int
	for _, id := range ids {
		if g.requested(id) != "" {
			out = append(out, id)
		}
	}
	return out
}

// want checks a host's phase and the reason of its Acquired condition
// ("" for none), and that the message has every part.
func (g *gate) want(id int, phase v1alpha1.HostPhase, reason string, parts ...string) *v1alpha1.MeshiHost {
	g.t.Helper()
	h := g.host(id)
	if h.Status.Phase != phase || acquiredReason(h) != reason {
		g.t.Errorf("%s: phase %s, acquired %q (%+v), want %s, %q", h.Name, h.Status.Phase, acquiredReason(h), v1alpha1.AcquiredCondition(h), phase, reason)
	}
	if c := v1alpha1.AcquiredCondition(h); c != nil {
		waits := slices.Contains([]string{v1alpha1.AcquiredWaiting, v1alpha1.AcquiredInProgress, v1alpha1.AcquiredFailed, v1alpha1.AcquiredRuledOut}, reason)
		if waits != (c.Status == metav1.ConditionFalse) {
			g.t.Errorf("%s: acquired %s is %s", h.Name, c.Reason, c.Status)
		}
		for _, p := range parts {
			if !strings.Contains(c.Message, p) {
				g.t.Errorf("%s: message %q, want %q in it", h.Name, c.Message, p)
			}
		}
	}
	return h
}

// operationsOf are the actions of the operations a host's history keeps,
// with how they ended.
func operationsOf(h *v1alpha1.MeshiHost) []string {
	var out []string
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryOperation {
			out = append(out, e.Action+" "+e.State)
		}
	}
	return out
}

// TestAcquireNewHosts: hosts that come to an account with acquisition wait
// from their first refresh on, never Available before; meshi acquires them
// by itself, at most two at a time, the next as soon as one ended, and they
// are Available once they pass.
func TestAcquireNewHosts(t *testing.T) {
	ids := []int{101, 102, 103}
	g := newGate(t, ids, nil, nil)
	g.cameLater()
	g.sync()
	for _, id := range ids {
		if h := g.want(id, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "details are not read yet"); g.requested(id) != "refresh by meshi" {
			t.Errorf("%s: requested %q", h.Name, g.requested(id))
		}
		g.run(id)
		h := g.want(id, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "meshi logs in to it by itself, at most 2 hosts of the account at a time")
		rec := h.Status.Acquisition
		if rec == nil || rec.Expected == nil || rec.Expected.Source != v1alpha1.HardwareSourceAPI || rec.Expected.Memory.Value() != 2<<30 || len(rec.Expected.Disks) != 1 ||
			rec.Expected.CPU != (v1alpha1.HostCPU{}) {
			t.Errorf("%s: expected hardware %+v", h.Name, rec)
		}
	}
	if acct := g.account(); acct.Status.Acquisition == nil || acct.Status.Acquisition.EnabledSince == nil {
		t.Errorf("account status %+v", acct.Status.Acquisition)
	}

	g.clock.Add(time.Minute)
	g.sync()
	if got := g.requestedOf(ids...); !slices.Equal(got, []int{101, 102}) {
		t.Fatalf("acquisitions requested of %v, want the first two", got)
	}
	g.run(101)
	h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired, "every check passed")
	rec := h.Status.Acquisition
	if rec.Result != v1alpha1.AcquisitionAcquired || rec.By != RequestedBy || rec.OperationID != h.Status.LastOperation.ID || rec.AcquiredAt == nil || rec.At == nil || rec.FailedAt != nil || len(rec.Checks) != 3 {
		t.Errorf("record %+v", rec)
	}
	if h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH || h.Status.Inspection == nil || h.Status.Inspection.HostKey != "SHA256:test" {
		t.Errorf("hardware %+v, inspection %+v", h.Status.Hardware, h.Status.Inspection)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionTrue, ReasonInspected); err != nil {
		t.Error(err)
	}
	// the host controller asked for the next one, without a sync
	if got := g.requested(103); got != "acquire by meshi" {
		t.Errorf("the next host: requested %q", got)
	}
	g.run(102)
	g.run(103)
	for _, id := range ids {
		h := g.want(id, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
		if ops := operationsOf(h); !slices.Equal(ops, []string{"acquire Succeeded"}) {
			t.Errorf("%s: operations in the history %v", h.Name, ops)
		}
		for _, e := range h.Status.History {
			if e.Type == v1alpha1.HistoryPhase && e.Phase != v1alpha1.HostAvailable {
				t.Errorf("%s: history entry %+v", h.Name, e)
			}
		}
	}

	// a refresh over what SSH read keeps the hardware and records the
	// provider's word
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Acquisition.Expected = nil })
	g.ask(101, v1alpha1.ActionRefresh, nil)
	g.run(101)
	h = g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	if h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH || h.Status.Acquisition.Expected == nil || h.Status.Acquisition.Expected.Source != v1alpha1.HardwareSourceAPI {
		t.Errorf("after a refresh: hardware %+v, expected %+v", h.Status.Hardware, h.Status.Acquisition.Expected)
	}
}

// TestFirstRefreshBeforeSync: the first refresh of a host may end before
// the sync that created it writes its status, and the other way round: it
// is never Available in between.
func TestFirstRefreshBeforeSync(t *testing.T) {
	g := newGate(t, []int{101}, nil, nil)
	g.failStatus = cloudHost(101)
	g.sync() // the host is created, its status not written
	g.failStatus = ""
	if h := g.host(101); h.Status.Phase != "" || g.requested(101) != "refresh by meshi" {
		t.Fatalf("phase %q, requested %q", h.Status.Phase, g.requested(101))
	}
	if acct := g.account(); acct.Status.Acquisition != nil {
		t.Errorf("a sync with a failed host has the account's acquisition on since %+v", acct.Status.Acquisition)
	}
	g.run(101)
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
	g.sync()
	h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
	for _, e := range h.Status.History {
		if e.Phase == v1alpha1.HostAvailable {
			t.Errorf("the host was Available: %+v", h.Status.History)
		}
	}
	if acct := g.account(); acct.Status.Acquisition == nil || acct.Status.Acquisition.EnabledSince == nil {
		t.Error("the next sync did not finish turning acquisition on")
	}
}

// TestAcquisitionUpgrade: hosts an older meshi wrote, of an account
// without the field, keep their phase, and their history gets no entry.
func TestAcquisitionUpgrade(t *testing.T) {
	g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(101, 102)
	g.changeHost(102, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
	g.run(102)
	for _, id := range []int{101, 102} {
		g.setHost(id, func(h *v1alpha1.MeshiHost) {
			h.Status.Acquisition = nil
			h.Status.Conditions = slices.DeleteFunc(h.Status.Conditions, func(c metav1.Condition) bool { return c.Type == v1alpha1.ConditionAcquired })
		})
	}
	before := []int{len(g.host(101).Status.History), len(g.host(102).Status.History)}
	g.run(101)
	g.want(101, v1alpha1.HostAvailable, "")
	g.sync()
	for i, id := range []int{101, 102} {
		h := g.want(id, []v1alpha1.HostPhase{v1alpha1.HostAvailable, v1alpha1.HostMaintenance}[i], v1alpha1.AcquiredNotRequired)
		if len(h.Status.History) != before[i] || g.requested(id) != "" {
			t.Errorf("%s: history %+v, requested %q", h.Name, h.Status.History, g.requested(id))
		}
	}
	if acct := g.account(); acct.Status.Acquisition != nil {
		t.Errorf("account status %+v", acct.Status.Acquisition)
	}
}

// TestAcquisitionSwitch: turning acquisition on leaves the Available
// hosts Available and has the others wait; a sync that did not reach
// every host does not count as the switch; turning it off frees every
// host and keeps the records; a host that went missing meanwhile waits
// once it is listed again.
func TestAcquisitionSwitch(t *testing.T) {
	const available, claimed, maintenance, archived, pending, missing = 101, 102, 103, 104, 105, 106
	ids := []int{available, claimed, maintenance, archived, pending, missing}
	g := newGate(t, ids, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(ids...)
	for _, id := range ids {
		g.want(id, v1alpha1.HostAvailable, v1alpha1.AcquiredNotRequired, "the account's acquisition is off")
	}
	g.changeHost(claimed, func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}
	})
	g.changeHost(maintenance, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
	g.changeHost(archived, func(h *v1alpha1.MeshiHost) {
		h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare", ArchivedBy: "ops", ArchivedAt: metav1.NewTime(g.clock.Now())}
	})
	g.setHost(pending, func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = nil; h.Status.Phase = v1alpha1.HostPending })
	server, _ := g.cloud.Server(missing)
	g.cloud.RemoveServer(missing)
	g.sync()
	g.want(missing, v1alpha1.HostMissing, v1alpha1.AcquiredNotRequired)

	// A sync that cannot write one host: not turned on yet.
	g.setAcquisition(true)
	g.failStatus = cloudHost(available)
	g.sync()
	if acct := g.account(); acct.Status.Acquisition != nil {
		t.Fatalf("acquisition on since %+v after a failed host", acct.Status.Acquisition)
	}
	g.failStatus = ""
	g.clock.Add(time.Minute)
	g.sync()
	since := g.account().Status.Acquisition
	if since == nil || since.EnabledSince == nil || !since.EnabledSince.Time.Equal(g.clock.Now()) {
		t.Fatalf("account status %+v", since)
	}
	h := g.want(available, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered, "was Available when")
	if rec := h.Status.Acquisition; rec == nil || rec.GrandfatheredAt == nil || rec.Result != "" {
		t.Errorf("record %+v", rec)
	}
	g.want(claimed, v1alpha1.HostClaimed, v1alpha1.AcquiredWaiting, "until the cluster gives it back")
	g.want(maintenance, v1alpha1.HostMaintenance, v1alpha1.AcquiredWaiting, "this server was there before")
	g.want(archived, v1alpha1.HostArchived, v1alpha1.AcquiredWaiting, "until it is restored")
	g.want(pending, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "details are not read yet")
	g.want(missing, v1alpha1.HostMissing, v1alpha1.AcquiredNotRequired)
	if got := g.requestedOf(claimed, maintenance, archived, missing, available); got != nil {
		t.Errorf("requests on hosts that are not due: %v", got)
	}

	// Listed again, after the switch: it waits.
	g.cloud.AddServer(server)
	g.sync()
	g.want(missing, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
	g.clock.Add(time.Hour)
	g.sync()
	if since := g.account().Status.Acquisition; !since.EnabledSince.Time.Before(g.clock.Now()) {
		t.Errorf("a later sync moved enabledSince to %v", since.EnabledSince)
	}

	// Ruled out, then off: free, the record kept; on again: it stays
	// Available, and says what was found.
	g.inspect = func(context.Context, inspect.Target) (*inspect.Result, error) {
		res := healthy()
		res.Hardware.Disks = nil
		return res, nil
	}
	g.ask(available, v1alpha1.ActionAcquire, nil)
	g.run(available)
	h = g.want(available, v1alpha1.HostPending, v1alpha1.AcquiredRuledOut, "the server has 0 disks, the provider names 1")
	ruledOut := h.Status.Acquisition.DeepCopy()
	g.setAcquisition(false)
	g.sync()
	for _, id := range []int{available, missing} {
		g.want(id, v1alpha1.HostAvailable, v1alpha1.AcquiredNotRequired)
	}
	if g.account().Status.Acquisition != nil {
		t.Errorf("account status %+v with acquisition off", g.account().Status.Acquisition)
	}
	if rec := g.host(available).Status.Acquisition; rec == nil || rec.Result != v1alpha1.AcquisitionRuledOut || rec.Message != ruledOut.Message || rec.GrandfatheredAt == nil {
		t.Errorf("the record after turning acquisition off: %+v", rec)
	}
	g.setAcquisition(true)
	g.sync()
	g.want(available, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered, "was Available when", "ruled out before: the server has 0 disks, the provider names 1")
}

// noSSH is what a host says that meshi installed Talos on, wherever it would log in.
const noSSH = "Talos has no SSH: acquire-rescue restarts the server into the rescue system and looks at it there; " +
	"if another system runs on it by now, set a login of its own"

// runsTalos has meshi have installed Talos on the host's server.
func runsTalos(h *v1alpha1.MeshiHost) {
	h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "i1", System: "Talos (v1.13.0)", State: v1alpha1.InstallSucceeded}}
}

// TestWaitingMessages: what a host waits for, in the words its condition
// says, and that meshi asks for nothing while it does.
func TestWaitingMessages(t *testing.T) {
	password := func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection.SSHKeyRef, a.Spec.Inspection.PasswordRef = nil, &v1alpha1.SecretReference{Name: "inspection-password"}
	}
	keyAndPassword := func(toNewKey bool) func(*v1alpha1.MeshiAccount) {
		return func(a *v1alpha1.MeshiAccount) {
			a.Spec.Inspection.PasswordRef, a.Spec.Inspection.PasswordToNewHostKey = &v1alpha1.SecretReference{Name: "inspection-password"}, toNewKey
		}
	}
	own := func(l v1alpha1.HostLogin) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) { h.Spec.Login = &l }
	}
	powerless := func(status string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) { h.Status.Power, h.Status.Provider.Status = v1alpha1.PowerUnknown, status }
	}
	for _, tc := range []struct {
		name  string
		acct  func(*v1alpha1.MeshiAccount)
		host  func(*v1alpha1.MeshiHost)
		want  string
		phase v1alpha1.HostPhase
	}{
		{name: "due"},
		{name: "no settings", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, want: "the account has no SSH settings: give it a key or a password, enter this server's own login, or accept the host"},
		{name: "settings without a key", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = &v1alpha1.InspectionSpec{User: "root"} }, want: "the account has no SSH settings"},
		{name: "no details", host: func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = nil }, want: "details are not read yet"},
		{name: "no address", host: func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "" }, want: "no IPv4 address: accept the host"},
		{name: "off", host: func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff }, want: "the server is off: meshi acquires it once it is on"},
		{name: "off, and a new server", host: func(h *v1alpha1.MeshiHost) {
			h.Status.Power, h.Status.Acquisition = v1alpha1.PowerOff, &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalNew}
		}, want: "the server is off: meshi looks whether it is a new one once it is switched on at the ISP"},
		{name: "power unknown", host: func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerUnknown }, want: "the power is unknown: ask for acquire"},
		{name: "power unknown, handed over", host: powerless("ready")},
		{name: "power unknown, being made", host: powerless("in process"), want: "the power is unknown: ask for acquire"},
		{name: "power unknown, cancelled", host: powerless("cancelled"), want: "the power is unknown: ask for acquire"},
		{name: "power unknown, on its way", host: powerless("starting"), want: "the power is unknown: ask for acquire"},
		{name: "power unknown, a password", acct: func(a *v1alpha1.MeshiAccount) { password(a); a.Spec.Inspection.PasswordToNewHostKey = true },
			host: powerless("ready"), want: "the power is unknown: ask for acquire"},
		{name: "power unknown, a key, and a password to a new key", acct: keyAndPassword(true), host: powerless("ready"), want: "the power is unknown: ask for acquire"},
		{name: "power unknown, a key, and a password to a new key, a recorded key", acct: keyAndPassword(true), host: func(h *v1alpha1.MeshiHost) {
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: "SHA256:test"}
			powerless("ready")(h)
		}},
		{name: "power unknown, a key, and a password to a recorded key", acct: keyAndPassword(false), host: powerless("ready")},
		{name: "power unknown, a key, and a password to a new key, a key of its own", acct: keyAndPassword(true), host: func(h *v1alpha1.MeshiHost) {
			own(v1alpha1.HostLogin{Auth: v1alpha1.LoginKey})(h)
			powerless("ready")(h)
		}},
		{name: "power unknown, a password of its own", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, host: func(h *v1alpha1.MeshiHost) {
			own(v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: "SHA256:test"})(h)
			powerless("ready")(h)
		}},
		{name: "power unknown, there before", host: func(h *v1alpha1.MeshiHost) {
			h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore}
			powerless("ready")(h)
		}, want: lookFirst},
		{name: "claimed", host: func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = &corev1.ObjectReference{Name: "m"} }, want: "the host is claimed: meshi acquires it once the cluster gives it back", phase: v1alpha1.HostClaimed},
		{name: "left alone", host: func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold, h.Spec.Maintenance = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse}, true
		}, want: "the server is left alone, as it is in use: it waits until it is released", phase: v1alpha1.HostHeld},
		{name: "held after an install", host: func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall} },
			want: "held after an install: it waits until it is released", phase: v1alpha1.HostHeld},
		{name: "held for a reason of a later release", host: func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: "Audit"} },
			want: "the host is held: it waits until it is released", phase: v1alpha1.HostHeld},
		{name: "maintenance", host: func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }, want: "once it is out of it", phase: v1alpha1.HostMaintenance},
		{name: "archived", host: func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare"} }, want: "once it is restored", phase: v1alpha1.HostArchived},
		{name: "missing", host: func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse }, want: "once it is listed again", phase: v1alpha1.HostMissing},
		{name: "a password, no recorded key", acct: password,
			want: "a password goes only to a recorded host key: give the account a key, enter this server's own login, or set spec.inspection.passwordToNewHostKey"},
		{name: "a password, a recorded key", acct: password, host: func(h *v1alpha1.MeshiHost) { h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: "SHA256:test"} }},
		{name: "a password to a new key", acct: func(a *v1alpha1.MeshiAccount) { password(a); a.Spec.Inspection.PasswordToNewHostKey = true }},
		{name: "a password of its own, no settings", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil },
			host: own(v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: "SHA256:test"})},
		{name: "a password of its own, no recorded key for the account's", acct: password, host: own(v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: "SHA256:test"})},
		{name: "a key of its own", acct: password, host: own(v1alpha1.HostLogin{Auth: v1alpha1.LoginKey})},
		{name: "the account's key for another user", host: own(v1alpha1.HostLogin{User: "debian"})},
		{name: "the account's key, and it has none", acct: password, host: own(v1alpha1.HostLogin{User: "debian"}),
			want: "the host's login uses the account's key, and the account has none"},
		{name: "a password of its own, off", host: func(h *v1alpha1.MeshiHost) {
			own(v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: "SHA256:test"})(h)
			h.Status.Power = v1alpha1.PowerOff
		}, want: "the server is off: meshi acquires it once it is on"},
		{name: "Talos that meshi installed", host: runsTalos, want: noSSH},
		{name: "Talos that meshi installed, no settings", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, host: runsTalos, want: noSSH},
		{name: "Talos before, a login of its own", host: func(h *v1alpha1.MeshiHost) {
			runsTalos(h)
			own(v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey})(h)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
			acct := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{
				Acquisition: &v1alpha1.AcquisitionSpec{Enabled: true},
				Inspection:  &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}},
			}}
			if tc.acct != nil {
				tc.acct(acct)
			}
			h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{
				Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed}},
				Power:      v1alpha1.PowerOn, DetailsUpdated: ptrTime(now), Addresses: v1alpha1.HostAddresses{IPv4: "192.0.2.11"},
			}}
			if tc.host != nil {
				tc.host(h)
			}
			acct.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{EnabledSince: ptrTime(now)}
			opts := Options{}.withDefaults(nil)
			syncAcquired(h, acct, opts, now)
			c := v1alpha1.AcquiredCondition(h)
			if c == nil || c.Reason != v1alpha1.AcquiredWaiting || c.Status != metav1.ConditionFalse {
				t.Fatalf("condition %+v", c)
			}
			want := tc.want
			if want == "" {
				want = "meshi logs in to it by itself, at most 2 hosts of the account at a time"
			}
			if !strings.Contains(c.Message, want) {
				t.Errorf("message %q, want %q", c.Message, want)
			}
			if due := acquisitionDue(h, acct, now); due != (tc.want == "") {
				t.Errorf("due %v with %q", due, c.Message)
			}
			phase := tc.phase
			if phase == "" {
				phase = v1alpha1.HostPending
			}
			if got := v1alpha1.ComputePhase(h); got != phase {
				t.Errorf("phase %s, want %s", got, phase)
			}
			// a paused account's hosts wait without being asked for
			acct.Spec.Paused = true
			if acquisitionDue(h, acct, now) {
				t.Error("due while the account is paused")
			}
			// the same state again changes nothing
			before := h.DeepCopy()
			syncAcquired(h, acct, opts, now.Add(time.Hour))
			if got, was := v1alpha1.AcquiredCondition(h), v1alpha1.AcquiredCondition(before); *got != *was {
				t.Errorf("condition %+v, was %+v", got, was)
			}
		})
	}
}

// TestAcquisitionQueue: the bounds per account and over all accounts, the
// oldest hosts first, and that a host that waits for its turn takes a
// person's request.
func TestAcquisitionQueue(t *testing.T) {
	ids := []int{101, 102, 103, 104, 105}
	g := newGate(t, ids, nil, func(o *Options) { o.MaxAutomaticOperationsPerAccount = 2 })
	g.cameLater()
	g.discover(ids...)
	seen := func(id int, ago time.Duration) {
		g.setHost(id, func(h *v1alpha1.MeshiHost) { h.Status.FirstSeen = ptrTime(g.clock.Now().Add(-ago)) })
	}
	for i, id := range ids {
		seen(id, time.Duration(i+1)*time.Hour) // the last is the oldest
	}
	seen(101, 4*time.Hour) // as old as 104: the name decides
	g.sync()
	if got := g.requestedOf(ids...); !slices.Equal(got, []int{101, 105}) {
		t.Fatalf("requested of %v, want the oldest, then the first name", got)
	}
	// another sync asks for nothing more
	g.sync()
	if got := g.requestedOf(ids...); len(got) != 2 {
		t.Errorf("requested of %v after another sync", got)
	}
	// nothing is in the way of a person's operation on a host that waits
	if v1alpha1.OperationActive(g.host(102)) {
		t.Error("a host that waits for its turn has an operation")
	}
	g.ask(102, v1alpha1.ActionRefresh, nil)
	g.run(102)
	g.want(102, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)

	// One that ended makes room for one.
	g.run(105)
	if got := g.requestedOf(ids...); !slices.Equal(got, []int{101, 104}) {
		t.Errorf("after the first: requested of %v", got)
	}

	// A person's acquire counts for nothing in the queue.
	g.ask(103, v1alpha1.ActionAcquire, nil)
	g.run(103)
	g.want(103, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	if got := g.requestedOf(ids...); !slices.Equal(got, []int{101, 104}) {
		t.Errorf("after a person's acquire: requested of %v", got)
	}
	for g.requestedOf(ids...) != nil {
		for _, id := range g.requestedOf(ids...) {
			g.run(id)
		}
	}
	for _, id := range ids {
		g.want(id, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	}
}

// TestAcquisitionQueueOfAllAccounts: all accounts together leave a worker
// of the host controller free.
func TestAcquisitionQueueOfAllAccounts(t *testing.T) {
	ids := []int{101, 102, 103}
	g := newGate(t, ids, nil, func(o *Options) { o.MaxAutomaticOperationsPerAccount, o.MaxConcurrentOperations = 3, 3 })
	g.cameLater()
	g.discover(ids...)
	// a host of another account, being acquired
	other := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: "robot-main-1"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "cloud-main"}, ServerID: "1"},
	}
	req := operationRequest(v1alpha1.ActionAcquire, g.clock.Now())
	other.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
	g.create(other)
	g.sync()
	if got := g.requestedOf(ids...); !slices.Equal(got, []int{101}) {
		t.Errorf("requested of %v, want one: two in all, one worker free", got)
	}
	for _, tc := range []struct{ workers, want int }{{1, 1}, {2, 1}, {4, 3}} {
		if got := (Options{MaxConcurrentOperations: tc.workers}).maxAutomaticOperations(); got != tc.want {
			t.Errorf("%d workers: %d automatic operations, want %d", tc.workers, got, tc.want)
		}
	}
}

// TestAcquisitionRetry: a failed acquisition is asked for again an hour
// after it failed, whatever runs on the host in between, and a host that
// keeps failing gets one history entry and one audit event, not one an
// hour.
func TestAcquisitionRetry(t *testing.T) {
	t.Parallel()
	g := newGate(t, []int{101}, nil, nil)
	g.cameLater()
	g.discover(101)
	g.inspect = func(context.Context, inspect.Target) (*inspect.Result, error) {
		return nil, errors.New("dialing 192.0.2.102: connection refused")
	}
	g.sync()
	g.run(101)
	h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed, "connection refused")
	if rec := h.Status.Acquisition; rec.Result != v1alpha1.AcquisitionFailed || rec.FailedAt == nil || rec.Expected == nil || rec.Checks != nil {
		t.Errorf("record %+v", rec)
	}
	g.clock.Add(30 * time.Minute)
	g.ask(101, v1alpha1.ActionRefresh, nil)
	g.run(101)
	g.clock.Add(29 * time.Minute)
	g.sync()
	if got := g.requested(101); got != "" {
		t.Errorf("requested %q 59 minutes after the failure", got)
	}
	g.clock.Add(2 * time.Minute)
	g.sync()
	if got := g.requested(101); got != "acquire by meshi" {
		t.Fatalf("requested %q an hour after the failure", got)
	}
	g.run(101)
	for range 46 {
		g.clock.Add(time.Hour + time.Minute)
		g.sync()
		if g.requested(101) == "" {
			t.Fatal("no acquisition an hour after the last")
		}
		g.run(101)
	}
	if len(g.asked) != 48 {
		t.Errorf("%d logins, want 48", len(g.asked))
	}
	h = g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed)
	failures := 0
	for _, op := range operationsOf(h) {
		if op == "acquire Failed" {
			failures++
		}
	}
	// the refresh between the first two is a person's, so the second
	// failure is told again
	if failures != 2 {
		t.Errorf("%d failed acquisitions in the history, want 2: %v", failures, operationsOf(h))
	}
	if got := len(g.audit.Events()); got != 3 {
		t.Errorf("%d audit events, want 3: %+v", got, g.audit.Events())
	}
}
