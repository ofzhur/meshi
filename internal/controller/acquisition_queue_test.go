// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// laggingClient reads the hosts from a copy of them when it has one, as
// the manager's client reads a cache that is behind; it writes as the
// client does.
type laggingClient struct {
	client.Client
	hosts *v1alpha1.MeshiHostList
}

func (l *laggingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	h, ok := obj.(*v1alpha1.MeshiHost)
	if !ok || l.hosts == nil {
		return l.Client.Get(ctx, key, obj, opts...)
	}
	for i := range l.hosts.Items {
		if client.ObjectKeyFromObject(&l.hosts.Items[i]) == key {
			l.hosts.Items[i].DeepCopyInto(h)
			return nil
		}
	}
	return l.Client.Get(ctx, key, obj, opts...)
}

func (l *laggingClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	hosts, ok := list.(*v1alpha1.MeshiHostList)
	if !ok || l.hosts == nil {
		return l.Client.List(ctx, list, opts...)
	}
	l.hosts.DeepCopyInto(hosts)
	return nil
}

// behind has the controllers read every host as it is now, whatever is
// written from here on, until caughtUp.
func (g *gate) behind() {
	g.t.Helper()
	var list v1alpha1.MeshiHostList
	if err := g.c.List(context.Background(), &list); err != nil {
		g.t.Fatal(err)
	}
	g.cached.hosts = &list
}

func (g *gate) caughtUp() { g.cached.hosts = nil }

// otherNamespace holds the accounts addAccount makes.
const otherNamespace = "other"

// otherHost is the name of a host addAccount makes.
func otherHost(account string, n int) string { return fmt.Sprintf("%s-%03d", account, n) }

// addAccount makes an account like cloud-main in another namespace, with
// n hosts like the host 101, which waits for its acquisition and is due;
// the first is the one seen longest ago.
func (g *gate) addAccount(name string, n int) *v1alpha1.MeshiAccount {
	g.t.Helper()
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: otherNamespace, Name: name}, Spec: *g.account().Spec.DeepCopy()}
	g.create(acct)
	acct.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{EnabledSince: ptrTime(g.clock.Now())}
	if err := g.c.Status().Update(context.Background(), acct); err != nil {
		g.t.Fatal(err)
	}
	var key corev1.Secret
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: otherNamespace, Name: "inspection-key"}, &key); err != nil {
		if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: "inspection-key"}, &key); err != nil {
			g.t.Fatal(err)
		}
		g.create(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: otherNamespace, Name: "inspection-key"}, Data: key.Data})
	}
	like := g.host(101)
	for i := range n {
		h := &v1alpha1.MeshiHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: otherNamespace, Name: otherHost(name, i)},
			Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: name}, ServerID: fmt.Sprint(i)},
		}
		g.create(h)
		like.Status.DeepCopyInto(&h.Status)
		h.Status.LastOperation = nil
		h.Status.FirstSeen = ptrTime(g.clock.Now().Add(-48*time.Hour + time.Duration(i)*time.Minute))
		if err := g.c.Status().Update(context.Background(), h); err != nil {
			g.t.Fatal(err)
		}
	}
	return acct
}

// underWay are the hosts with an operation of meshi's queue, by the name
// of their account.
func (g *gate) underWay() map[string][]string {
	g.t.Helper()
	var list v1alpha1.MeshiHostList
	if err := g.c.List(context.Background(), &list); err != nil {
		g.t.Fatal(err)
	}
	out := map[string][]string{}
	for i := range list.Items {
		if _, ok := queuedOn(&list.Items[i]); ok {
			out[list.Items[i].Spec.AccountRef.Name] = append(out[list.Items[i].Spec.AccountRef.Name], list.Items[i].Name)
		}
	}
	return out
}

func count(hosts map[string][]string) int {
	n := 0
	for _, names := range hosts {
		n += len(names)
	}
	return n
}

// reconcile has the host controller look at a host of any namespace.
func (g *gate) reconcile(namespace, name string) {
	g.t.Helper()
	if _, err := g.hosts.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: namespace, Name: name}}); err != nil {
		g.t.Fatalf("reconciling %s/%s: %v", namespace, name, err)
	}
}

func namespaceOf(account string) string {
	if account == "cloud-main" {
		return gateNamespace
	}
	return otherNamespace
}

// admit has the queue admit, as a sync of cloud-main does with the hosts
// it has just written.
func (g *gate) admit(known ...*v1alpha1.MeshiHost) {
	g.t.Helper()
	own := types.NamespacedName{Namespace: gateNamespace, Name: "cloud-main"}
	if err := g.accounts.Options.queue.admit(context.Background(), g.accounts.patcher(), g.accounts.Options, own, known, g.clock.Now()); err != nil {
		g.t.Fatal(err)
	}
}

// TestQueueBehindTheCache: several acquisitions that end while the cache
// shows none of the ends make room for as many: no account's queue stops
// with nothing under way.
func TestQueueBehindTheCache(t *testing.T) {
	ids := []int{101, 102, 103, 104, 105, 106}
	g := newGate(t, ids, nil, nil)
	g.cameLater()
	g.discover(ids...)
	g.addAccount("a", 6)
	g.admit()
	first := g.underWay()
	if len(first["cloud-main"])+len(first["a"]) != 3 || len(first["cloud-main"]) == 0 || len(first["a"]) == 0 {
		t.Fatalf("under way %v, want three, of both accounts", first)
	}
	g.behind()
	for account, names := range first {
		for _, name := range names {
			g.reconcile(namespaceOf(account), name)
		}
	}
	second := g.underWay()
	if count(second) != 3 || len(second["cloud-main"]) > 2 || len(second["a"]) > 2 {
		t.Errorf("under way %v after every one of %v ended, want three others", second, first)
	}
	// and so on until every host had its acquisition, with no sync
	for round := 0; count(g.underWay()) > 0; round++ {
		if round > 12 {
			t.Fatal("the queue does not end")
		}
		g.caughtUp()
		g.behind()
		for account, names := range g.underWay() {
			for _, name := range names {
				g.reconcile(namespaceOf(account), name)
			}
		}
	}
	if len(g.asked) != 12 {
		t.Errorf("%d logins, want one per host", len(g.asked))
	}
	for _, id := range ids {
		g.want(id, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	}
}

// TestQueueBounds: admissions that read the same copies of the hosts, none
// with another's request, keep the bounds: two hosts of an account, three
// in all.
func TestQueueBounds(t *testing.T) {
	ids := []int{101, 102, 103, 104, 105, 106}
	g := newGate(t, ids, nil, nil)
	g.cameLater()
	g.discover(ids...)
	known := make([]*v1alpha1.MeshiHost, 0, len(ids))
	for _, id := range ids {
		known = append(known, g.host(id))
	}
	g.behind()
	for range 3 {
		// the copies of a sync that took long
		g.admit(known...)
		if got := g.requestedOf(ids...); len(got) != 2 {
			t.Fatalf("requested of %v, want two", got)
		}
	}
	g.caughtUp()
	g.addAccount("a", 4)
	g.behind()
	for range 3 {
		g.admit(known...)
		if got := g.underWay(); len(got["cloud-main"]) != 2 || len(got["a"]) != 1 {
			t.Fatalf("under way %v, want two and one", got)
		}
	}
	// Not even where the cache shows none of the hosts as due, so that
	// nothing of theirs is written again.
	for id := 101; id <= 106; id++ {
		g.changeHost(id, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
	}
	for n := range 4 {
		h := &v1alpha1.MeshiHost{}
		if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: otherNamespace, Name: otherHost("a", n)}, h); err != nil {
			t.Fatal(err)
		}
		delete(h.Annotations, v1alpha1.AnnotationOperation)
		if err := g.c.Update(context.Background(), h); err != nil {
			t.Fatal(err)
		}
	}
	g.caughtUp()
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff })
	g.setHost(102, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff })
	g.behind()
	for _, id := range []int{101, 102} {
		g.setHost(id, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOn })
	}
	g.admit(g.host(101), g.host(102))
	before := g.underWay()
	g.admit()
	if after := g.underWay(); count(before) != 3 || count(after) != 3 {
		t.Errorf("under way %v, then %v, want three", before, after)
	}

	// After a restart the queue remembers nothing: the cache tells it.
	g.caughtUp()
	restarted := &acquisitionQueue{}
	g.accounts.Options.queue, g.hosts.Options.queue = restarted, restarted
	g.admit()
	if got := count(g.underWay()); got != 3 {
		t.Errorf("%d under way after a restart, want 3", got)
	}
}

// TestQueueOfAPausedAccount: the requests of accounts that are paused
// hold no place: meshi's own end without a login, the places go to other
// accounts, and the sync after the account is resumed asks again. A
// person's acquire waits, as every operation does.
func TestQueueOfAPausedAccount(t *testing.T) {
	ids := []int{101, 102, 103}
	g := newGate(t, ids, nil, nil)
	g.cameLater()
	g.discover(ids...)
	g.sync()
	if got := g.requestedOf(ids...); !slices.Equal(got, []int{101, 102}) {
		t.Fatalf("requested of %v", got)
	}
	// 102's was under way when meshi stopped
	g.setHost(102, func(h *v1alpha1.MeshiHost) {
		req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation])
		if err != nil {
			t.Fatal(err)
		}
		startAcquisition(h, v1alpha1.ActionAcquire, g.clock.Now())
		h.Status.LastOperation = operationStatus(req, v1alpha1.OperationRunning, "", ptrTime(g.clock.Now()), nil)
	})
	g.ask(103, v1alpha1.ActionAcquire, nil)
	g.addAccount("a", 3)
	entries := len(g.host(101).Status.History)
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
	for _, id := range ids {
		g.run(id)
	}
	for _, id := range []int{101, 102} {
		h := g.want(id, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "skipped: the account is paused" || g.requested(id) != "" {
			t.Errorf("%s: last operation %+v, requested %q", h.Name, op, g.requested(id))
		}
		if len(h.Status.History) != entries || h.Status.Acquisition.Result != "" {
			t.Errorf("%s: history %+v, record %+v", h.Name, h.Status.History, h.Status.Acquisition)
		}
	}
	if op := g.host(103).Status.LastOperation; g.requested(103) != "acquire by ops" || op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "is paused") {
		t.Errorf("a person's acquire: requested %q, %+v", g.requested(103), op)
	}
	if got := g.underWay(); len(got["a"]) != 2 || len(got["cloud-main"]) != 0 {
		t.Errorf("under way %v, want two of the other account", got)
	}
	if len(g.asked) != 0 {
		t.Errorf("logins to %v", g.asked)
	}

	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false })
	g.sync()
	if got := g.underWay()["cloud-main"]; !slices.Equal(got, []string{cloudHost(101)}) {
		t.Errorf("under way of the resumed account: %v, want the first", got)
	}
}

// TestQueueTurns: accounts with more servers that never answer than meshi
// can try in an hour keep no other account out, nor each other.
func TestQueueTurns(t *testing.T) {
	t.Parallel()
	g := newGate(t, []int{101}, nil, nil)
	g.cameLater()
	g.discover(101)
	g.inspect = func(context.Context, inspect.Target) (*inspect.Result, error) {
		return nil, errors.New("connecting: i/o timeout")
	}
	accounts := []string{"a", "b", "c", "d"}
	for _, name := range accounts {
		// a login takes two minutes: an hour is too short for all of them
		g.addAccount(name, 10)
	}
	// cloud-main's server is off, so that the others take every place
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff })
	g.admit()
	tries := map[string]int{}
	// step ends the login that started first
	var order []string
	step := func() {
		t.Helper()
		now := g.underWay()
		if n := count(now); n != 3 {
			t.Fatalf("under way %v, want three", now)
		}
		for account, names := range now {
			if len(names) > 2 {
				t.Fatalf("under way %v, want at most two of an account", now)
			}
			for _, name := range names {
				if !slices.Contains(order, account+"/"+name) {
					order = append(order, account+"/"+name)
				}
			}
		}
		account, name, _ := strings.Cut(order[0], "/")
		order = order[1:]
		g.clock.Add(127 * time.Second)
		g.reconcile(namespaceOf(account), name)
		tries[account]++
	}
	for range 6 {
		step()
	}
	// The server is on: the next place is its host's, although the others
	// have hosts left that were seen long before it.
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOn })
	step()
	if g.requested(101) != "acquire by meshi" {
		t.Fatalf("under way %v, want the host of the account that had no turn yet", g.underWay())
	}
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff })
	for range 42 {
		step()
	}
	for _, name := range accounts {
		if tries[name] < 11 {
			t.Errorf("logins by account %v, want about 12 each", tries)
		}
	}
}

// TestQueueOrder: within an account the hosts that had no acquisition yet
// go first, the one seen longest ago before the others; of those whose
// last one failed, the one that failed longest ago.
func TestQueueOrder(t *testing.T) {
	ids := []int{101, 102, 103, 104}
	g := newGate(t, ids, nil, func(o *Options) { o.MaxAutomaticOperationsPerAccount = 1 })
	g.cameLater()
	g.discover(ids...)
	failed := func(id int, ago time.Duration) {
		g.setHost(id, func(h *v1alpha1.MeshiHost) {
			h.Status.FirstSeen = ptrTime(g.clock.Now().Add(-100 * time.Hour))
			h.Status.Acquisition.FailedAt = ptrTime(g.clock.Now().Add(-ago))
			setAcquired(h, v1alpha1.AcquiredFailed, "connecting: i/o timeout", g.clock.Now())
		})
	}
	failed(101, 2*time.Hour)
	failed(102, 3*time.Hour)
	g.setHost(104, func(h *v1alpha1.MeshiHost) { h.Status.FirstSeen = ptrTime(g.clock.Now().Add(-time.Hour)) })
	// 103 waited before too, and failed long ago: it has its turn as a host
	// that waits
	g.setHost(103, func(h *v1alpha1.MeshiHost) {
		h.Status.Acquisition.FailedAt = ptrTime(g.clock.Now().Add(-200 * time.Hour))
	})
	g.sync()
	var order []int
	for range ids {
		got := g.requestedOf(ids...)
		if len(got) != 1 {
			t.Fatalf("requested of %v", got)
		}
		order = append(order, got[0])
		g.run(got[0])
	}
	if want := []int{104, 103, 102, 101}; !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}
}

// TestQueueLeft: a request that goes without having run leaves its place
// to the next host at once: withdrawn, replaced by a person's, or gone
// with its host.
func TestQueueLeft(t *testing.T) {
	ids := []int{101, 102, 103, 104, 105}
	g := newGate(t, ids, nil, func(o *Options) { o.MaxAutomaticOperationsPerAccount = 1 })
	g.cameLater()
	g.discover(ids...)
	g.sync()
	want := func(id int) {
		t.Helper()
		if got := g.underWay()["cloud-main"]; !slices.Equal(got, []string{cloudHost(id)}) {
			t.Fatalf("under way %v, want %d", got, id)
		}
	}
	want(101)
	// withdrawn, and the host's power is unknown meanwhile
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerUnknown })
	g.changeHost(101, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
	g.run(101)
	want(102)
	// replaced
	g.ask(102, v1alpha1.ActionAcquire, nil)
	g.run(102)
	g.want(102, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	want(103)
	// deleted
	if err := g.c.Delete(context.Background(), g.host(103)); err != nil {
		t.Fatal(err)
	}
	g.run(103)
	want(104)
	// deleted while it ran
	g.inspect = func(context.Context, inspect.Target) (*inspect.Result, error) {
		if err := g.c.Delete(context.Background(), g.host(104)); err != nil {
			t.Error(err)
		}
		g.inspect = nil
		return healthy(), nil
	}
	g.run(104)
	want(105)
	// a reconcile of a host that holds no place admits nobody
	g.run(102)
	want(105)
}

// TestQueueGoesOnAfterAnError: a host that cannot be written keeps no
// other account waiting, and only its own account's sync says so.
func TestQueueGoesOnAfterAnError(t *testing.T) {
	g := newGate(t, []int{101}, nil, func(o *Options) { o.MaxConcurrentOperations = 2 })
	g.cameLater()
	g.discover(101)
	g.addAccount("a", 2)
	g.failPatch = otherHost("a", 0)
	// both accounts wait for their first turn: the one whose host was seen
	// first has it
	g.sync()
	if got := g.underWay(); len(got["cloud-main"]) != 1 || len(got["a"]) != 0 {
		t.Errorf("under way %v", got)
	}
	if acct := g.account(); acct.Status.LastSyncError != "" {
		t.Errorf("the sync says %q of another account's host", acct.Status.LastSyncError)
	}
	// its own
	own := types.NamespacedName{Namespace: otherNamespace, Name: "a"}
	g.run(101)
	err := g.accounts.Options.queue.admit(context.Background(), g.accounts.patcher(), g.accounts.Options, own, nil, g.clock.Now())
	if err == nil || !strings.Contains(err.Error(), otherHost("a", 0)) {
		t.Errorf("error %v", err)
	}
}

// lossyClient writes the requests as its client does, and the answers of
// the first ones are lost: lost of them, and as many reads of a host.
type lossyClient struct {
	client.Client
	lost, reads int
}

var errLostAnswer = errors.New("http2: client connection lost")

func (l *lossyClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	h, ok := obj.(*v1alpha1.MeshiHost)
	if !ok || l.lost == 0 || h.Annotations[v1alpha1.AnnotationOperation] == "" {
		return l.Client.Patch(ctx, obj, patch, opts...)
	}
	l.lost--
	// the caller's object hears nothing of the answer either
	if err := l.Client.Patch(ctx, h.DeepCopy(), patch, opts...); err != nil {
		return err
	}
	return errLostAnswer
}

func (l *lossyClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*v1alpha1.MeshiHost); ok && l.reads > 0 {
		l.reads--
		return errLostAnswer
	}
	return l.Client.Get(ctx, key, obj, opts...)
}

// TestQueueLostAnswer: a request that is on its host although writing it
// gave an error counts as any other: in the bounds, and as the turn of its
// account.
func TestQueueLostAnswer(t *testing.T) {
	own := types.NamespacedName{Namespace: gateNamespace, Name: "cloud-main"}
	ids := []int{101, 102, 103}
	for _, lost := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d lost", lost), func(t *testing.T) {
			g := newGate(t, ids, nil, nil)
			g.cameLater()
			g.discover(ids...)
			g.addAccount("a", 3)
			g.addAccount("b", 3)
			g.accounts.Client = &lossyClient{Client: g.accounts.Client, lost: lost}
			for range 2 {
				g.admit()
				if got := g.underWay(); len(got["cloud-main"]) != 1 || len(got["a"]) != 1 || len(got["b"]) != 1 {
					t.Fatalf("under way %v, want one of each account", got)
				}
			}
		})
	}
	t.Run("the account's turn", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, func(o *Options) { o.MaxConcurrentOperations = 2 })
		g.cameLater()
		g.discover(101)
		g.addAccount("a", 2)
		g.accounts.Client = &lossyClient{Client: g.accounts.Client, lost: 1}
		g.admit()
		if got := g.underWay(); count(got) != 1 || len(got["a"]) != 1 {
			t.Fatalf("under way %v, want the host seen longest ago", got)
		}
		g.reconcile(otherNamespace, otherHost("a", 0))
		if got := g.underWay(); count(got) != 1 || len(got["cloud-main"]) != 1 {
			t.Errorf("under way %v, want the host of the account that had no turn yet", got)
		}
	})
	t.Run("the host cannot be read either", func(t *testing.T) {
		g := newGate(t, ids, nil, nil)
		g.cameLater()
		g.discover(ids...)
		g.addAccount("a", 3)
		g.addAccount("b", 3)
		// The sync has just seen that the server is on, and the cache shows
		// neither that nor the request.
		power := func(state v1alpha1.PowerState) {
			g.setHost(101, func(h *v1alpha1.MeshiHost) {
				h.Status.Power, h.Status.FirstSeen = state, ptrTime(g.clock.Now().Add(-100*time.Hour))
			})
		}
		power(v1alpha1.PowerOff)
		g.behind()
		power(v1alpha1.PowerOn)
		g.accounts.Client = &lossyClient{Client: g.accounts.Client, lost: 1}
		g.accounts.APIReader = &lossyClient{Client: g.c, reads: 1}
		known := []*v1alpha1.MeshiHost{g.host(101)}
		err := g.accounts.Options.queue.admit(context.Background(), g.accounts.patcher(), g.accounts.Options, own, known, g.clock.Now())
		if !errors.Is(err, errLostAnswer) || strings.Contains(err.Error(), "\n") {
			t.Errorf("error %v", err)
		}
		if got := g.requested(101); got != "acquire by meshi" || count(g.underWay()) != 1 {
			t.Fatalf("requested %q, under way %v, want the one whose answer was lost", got, g.underWay())
		}
		// the API server answers again: the next admission finds it there
		g.admit()
		if got := g.underWay(); len(got["cloud-main"]) != 1 || len(got["a"]) != 1 || len(got["b"]) != 1 {
			t.Errorf("under way %v, want one of each account", got)
		}
	})
}

// syncUntilAcquiring syncs an account until meshi asked for the
// acquisition of one of its hosts. One sync is enough but when the cache
// still shows the hosts' first refreshes.
func (s *testSuite) syncUntilAcquiring(t *testing.T, ns, account string) {
	t.Helper()
	eventually(t, "an acquisition of a host of "+account, func() error {
		s.syncAndWait(t, ns, account)
		hosts, err := s.hosts(ns, account)
		if err != nil {
			return err
		}
		for i := range hosts {
			op := hosts[i].Status.LastOperation
			if _, ok := queuedOn(&hosts[i]); ok || op != nil && op.Action == v1alpha1.ActionAcquire {
				return nil
			}
		}
		return errors.New("none was asked for")
	})
}

// TestQueueOnServer: the queue over a real cache: the acquisitions of two
// accounts take the same time, so that they end together; once the first
// of them is asked for, every host has its login without another sync,
// and never more are under way than the bounds say.
func TestQueueOnServer(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	const perAccount = 12
	var mu sync.Mutex
	running, highest, logins := map[string]int{}, map[string]int{}, map[string]int{}
	opts := Options{
		DefaultSyncInterval: time.Hour,
		Inspect: func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
			enter := func(by int) {
				mu.Lock()
				defer mu.Unlock()
				// the login user says which account's host it is
				for _, k := range []string{target.User, "all"} {
					running[k] += by
					highest[k] = max(highest[k], running[k])
				}
				if by > 0 {
					logins[target.Address]++
				}
			}
			enter(1)
			defer enter(-1)
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return healthy(), nil
		},
	}
	skip := true
	mgr, err := ctrl.NewManager(s.env.Config, ctrl.Options{
		Scheme:                 s.env.Scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Controller:             config.Controller{SkipNameValidation: &skip},
		Cache:                  cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Setup(mgr, opts); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	sshd := startSSH(t, "")
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	accounts := map[string]string{"cloud-one": "root", "cloud-two": "inspector"}
	all := 0
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		servers := make([]fakehetzner.CloudServer, 0, perAccount)
		for range perAccount {
			all++
			servers = append(servers, gateServer(100+all))
		}
		s.cloudAccountLater(t, ns, name, servers, func(a *v1alpha1.MeshiAccount) {
			a.Labels = map[string]string{labelDirect: "true"}
			a.Spec.HostLabels = map[string]string{labelDirect: "true"}
			a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: accounts[name], Port: 22}
		})
	}
	for name := range accounts {
		for _, h := range s.waitSettled(t, ns, name, perAccount) {
			s.waitAddress(t, ns, h.Name)
		}
	}
	for name := range accounts {
		s.syncUntilAcquiring(t, ns, name)
	}
	for name := range accounts {
		eventually(t, "the hosts of "+name+" acquired without another sync", func() error {
			hosts, err := s.hosts(ns, name)
			if err != nil {
				return err
			}
			var left []string
			for i := range hosts {
				if acquiredReason(&hosts[i]) != v1alpha1.AcquiredAcquired {
					left = append(left, hosts[i].Name)
				}
			}
			if len(left) > 0 {
				return fmt.Errorf("%d still wait: %v", len(left), left)
			}
			return nil
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logins) != all {
		t.Errorf("logins to %d servers, want %d", len(logins), all)
	}
	for address, n := range logins {
		if n != 1 {
			t.Errorf("%d logins to %s", n, address)
		}
	}
	if highest["root"] > 2 || highest["inspector"] > 2 || highest["all"] > 3 {
		t.Errorf("at most %v at once, want 2 of an account and 3 in all", highest)
	}
}

// TestAcquireHugeAnswer: a server that answers with more than a
// Kubernetes object holds fails its acquisition after one login, as any
// other that cannot be read, and leaves its place to the next.
func TestAcquireHugeAnswer(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	before, after, ok := strings.Cut(inspecttest.AcquireCloudVM, `"serial":`)
	if !ok {
		t.Fatal("the recording has no serial number")
	}
	end := strings.IndexAny(after, ",}\n")
	sshd := startSSH(t, before+`"serial": "`+strings.Repeat("A", 2<<20)+`"`+after[end:])
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	ids := []int{53000031, 53000032, 53000033}
	servers := make([]fakehetzner.CloudServer, 0, len(ids))
	for _, id := range ids {
		servers = append(servers, fakehetzner.CloudServer{ID: int64(id), Name: fmt.Sprintf("node-%d", id), Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"})
	}
	s.cloudAccountLater(t, ns, "cloud-main", servers, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port)}
	})
	s.waitSettled(t, ns, "cloud-main", len(ids))
	for _, id := range ids {
		s.waitAddress(t, ns, cloudHost(id))
	}
	s.syncUntilAcquiring(t, ns, "cloud-main")
	for _, id := range ids {
		h := s.waitHost(t, ns, cloudHost(id), "its acquisition failed", func(h *v1alpha1.MeshiHost) error {
			if acquiredReason(h) != v1alpha1.AcquiredFailed || h.Annotations[v1alpha1.AnnotationOperation] != "" {
				return fmt.Errorf("condition %+v, last operation %+v", v1alpha1.AcquiredCondition(h), h.Status.LastOperation)
			}
			return nil
		})
		if op := h.Status.LastOperation; !strings.Contains(op.Message, "describes more hardware than meshi keeps") || strings.Contains(op.Message, "AAAA") ||
			h.Status.Acquisition.FailedAt == nil || h.Status.Hardware.Source == v1alpha1.HardwareSourceSSH {
			t.Errorf("%s: last operation %+v, record %+v", h.Name, op, h.Status.Acquisition)
		}
	}
	if n := len(sshd.Commands()); n != len(ids) {
		t.Errorf("%d logins to %d hosts", n, len(ids))
	}
}
