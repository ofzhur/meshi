// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of the list of an account's servers, which says which one may be new
// (known_servers.go).

// lists adds servers to the ISP's account, and has it listed now.
func (g *arrivalGate) lists(ids ...int) {
	g.t.Helper()
	for _, id := range ids {
		g.cloud.AddServer(gateServer(id))
	}
	g.sync()
}

// after has some time go by.
func (g *arrivalGate) after(d time.Duration) *arrivalGate {
	g.clock.Add(d)
	return g
}

// TestKnownServers: which server that comes to an account is new, by what this meshi
// listed before. A wrong "new" may restart a server that somebody uses.
func TestKnownServers(t *testing.T) {
	const minute = time.Minute
	setSpec := func(g *arrivalGate, change func(*v1alpha1.MeshiAccountSpec)) {
		g.changeAccount(change)
		g.sync()
	}
	for _, tc := range []struct {
		name string
		// open: the list is not closed as this begins; it was never listed then.
		open bool
		// before has things happen before the server comes, a minute after that.
		before func(*arrivalGate)
		// why it is not new; "" where it is, and "-" where it was there before, as any
		// other server.
		why string
	}{
		{name: "it comes after the list was closed", before: func(*arrivalGate) {}},
		{name: "as the account is listed first", open: true, before: func(*arrivalGate) {}, why: "-"},
		{name: "after the first listing", open: true, before: func(g *arrivalGate) { g.sync() }, why: leftOpenList},
		{name: "after two listings within 9 minutes", open: true, before: func(g *arrivalGate) {
			g.sync()
			g.after(9 * minute).sync()
		}, why: leftOpenList},
		{name: "after two listings that differ", open: true, before: func(g *arrivalGate) {
			g.sync()
			g.after(20 * minute).lists(7)
			g.after(9 * minute).sync()
		}, why: leftOpenList},
		{name: "after two listings with other numbers", open: true, before: func(g *arrivalGate) {
			g.sync()
			g.cloud.RemoveServer(there)
			g.after(20 * minute).lists(7)
		}, why: leftOpenList},
		{name: "after two listings that differed first", open: true, before: func(g *arrivalGate) {
			g.sync()
			g.after(minute).lists(7)
			g.after(10 * minute).sync()
		}},
		{name: "after two empty listings", open: true, before: func(g *arrivalGate) {
			g.cloud.RemoveServer(there)
			g.sync()
			g.after(20 * minute).sync()
		}, why: leftOpenList},
		{name: "after an empty listing between two others", open: true, before: func(g *arrivalGate) {
			g.sync()
			g.cloud.RemoveServer(there)
			g.after(6 * minute).sync()
			g.after(6 * minute).lists(there)
		}, why: leftOpenList},
		{name: "after syncs that failed", open: true, before: func(g *arrivalGate) {
			g.sync()
			g.cloud.Fail(fakehetzner.Failure{Path: "/servers", Status: http.StatusServiceUnavailable})
			g.after(20 * minute).sync()
			g.cloud.ClearFailures()
		}, why: leftOpenList},
		{name: "it was gone for a while", before: func(g *arrivalGate) {
			g.lists(comes)
			g.cloud.RemoveServer(comes)
			g.after(minute).sync()
			g.delete(comes)
		}, why: "-"},
		{name: "it was there before the list was closed, and gone as it was", open: true, before: func(g *arrivalGate) {
			g.lists(comes)
			g.cloud.RemoveServer(comes)
			g.after(minute).sync()
			g.after(10 * minute).sync()
			g.delete(comes)
		}, why: "-"},
		{name: "it had a host before the setting", open: true, before: func(g *arrivalGate) {
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
			g.lists(comes)
			g.cloud.RemoveServer(comes)
			g.sync()
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
			g.after(10 * minute).sync()
		}, why: "-"},
		{name: "somebody made its host by hand", before: func(g *arrivalGate) {
			g.create(&v1alpha1.MeshiHost{
				ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: cloudHost(comes)},
				Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "cloud-main"}, ServerID: "2"},
			})
		}, why: leftHost},
		{name: "another account has it", before: func(g *arrivalGate) { g.theirs("another-team", "theirs", "") }, why: leftTwin},
		{name: "another account of the same ISP has it", before: func(g *arrivalGate) { g.theirs("another-team", "theirs", "hetzner-cloud") }, why: leftTwin},
		{name: "an account of another ISP has its number", before: func(g *arrivalGate) { g.theirs("another-team", "theirs", "hetzner-robot") }},
		{name: "other credentials", before: func(g *arrivalGate) {
			g.otherCredentials()
			g.after(minute).sync()
		}, why: leftOpenList},
		{name: "other credentials, and listed for long since", before: func(g *arrivalGate) {
			g.otherCredentials()
			g.after(minute).closes()
		}},
		{name: "the setting was off for a moment", before: func(g *arrivalGate) {
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
		}, why: leftOpenList},
		{name: "the setting was off for a moment, and nobody synced", before: func(g *arrivalGate) {
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
		}},
		{name: "the acquisition was off", before: func(g *arrivalGate) {
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition.Enabled = false })
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition.Enabled = true })
		}, why: leftOpenList},
		{name: "the account was paused", before: func(g *arrivalGate) {
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
			g.after(time.Hour).changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false })
		}, why: leftUnlisted},
		{name: "the account was paused, and listed since", before: func(g *arrivalGate) {
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
			g.after(time.Hour)
			setSpec(g, func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false })
		}},
		{name: "another meshi listed the account", before: (*arrivalGate).restart, why: leftUnlisted},
		{name: "meshi restarted, and has listed the account since", before: func(g *arrivalGate) {
			g.restart()
			g.sync()
		}},
		{name: "nobody could list the account for a week", before: func(g *arrivalGate) { g.after(7 * 24 * time.Hour) }, why: leftLongAgo},
		{name: "nobody could list the account for a weekend", before: func(g *arrivalGate) { g.after(3 * 24 * time.Hour) }},
		{name: "the clock was set back", before: func(g *arrivalGate) { g.after(-time.Hour) }, why: leftClock},
		{name: "25 came at once", before: func(g *arrivalGate) { g.many(100, 24) }},
		{name: "26 came at once", before: func(g *arrivalGate) { g.many(100, 25) }, why: leftAtOnce(26)},
		{name: "the list is full with it", before: func(g *arrivalGate) { g.knows(v1alpha1.MaxKnownServers - 1) }},
		{name: "the list has no room for it", before: func(g *arrivalGate) { g.knows(v1alpha1.MaxKnownServers) }, why: fullText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := openArrivals(t)
			if !tc.open {
				g.closes()
			}
			g.after(minute)
			tc.before(g)
			g.after(minute).lists(comes)
			h := g.host(comes)
			switch left := v1alpha1.ArrivalLeft(h); {
			case tc.why == "" && (!v1alpha1.CameNew(h) || left != ""):
				t.Errorf("it is not new: %+v", h.Status.Acquisition)
			case tc.why == "-" && (!v1alpha1.WasThereBefore(h) || left != ""):
				t.Errorf("it was not there before: %+v", h.Status.Acquisition)
			case tc.why != "" && tc.why != "-" && (!v1alpha1.WasThereBefore(h) || left != tc.why):
				t.Errorf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), left, tc.why)
			}
			known := v1alpha1.KnownOf(g.account())
			if known == nil || !slices.Contains(known.IDs, "2") && tc.why != fullText || !slices.IsSorted(known.IDs) || len(known.IDs) > v1alpha1.MaxKnownServers {
				t.Errorf("the list: %+v", known)
			}
			if (known.Message != "") != (tc.why == fullText) {
				t.Errorf("the account says %q", known.Message)
			}
			// one listing more says nothing else of it
			was := h.Status.Acquisition.Arrival
			g.after(DefaultSyncInterval).sync()
			if h = g.host(comes); h.Status.Acquisition.Arrival != was || v1alpha1.ArrivalLeft(h) != "" && v1alpha1.ArrivalLeft(h) != tc.why {
				t.Errorf("a sync later: %+v", h.Status.Acquisition)
			}
			for _, h := range g.hostList() {
				if h.Spec.ServerID == "1" && v1alpha1.CameNew(&h) {
					t.Error("the first server is a new one")
				}
			}
		})
	}
}

// delete deletes a host, as somebody does with kubectl.
func (g *arrivalGate) delete(id int) {
	g.t.Helper()
	if err := g.c.Delete(context.Background(), g.host(id)); err != nil {
		g.t.Fatal(err)
	}
	g.once(id)
}

// theirs makes a host of the same number of another account.
func (g *arrivalGate) theirs(namespace, account string, typ v1alpha1.ProviderType) {
	g.t.Helper()
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: account + "-2"},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: account}, ServerID: "2"},
	}
	g.create(h)
	h.Status.Provider.Type = typ
	if err := g.c.Status().Update(context.Background(), h); err != nil {
		g.t.Fatal(err)
	}
}

// otherCredentials changes the account's credentials, to a token of the same project.
func (g *arrivalGate) otherCredentials() {
	g.t.Helper()
	var secret corev1.Secret
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: "cloud-credentials"}, &secret); err != nil {
		g.t.Fatal(err)
	}
	g.cloud.SetToken("another-token-meshitest")
	secret.Data["token"] = []byte("another-token-meshitest")
	if err := g.c.Update(context.Background(), &secret); err != nil {
		g.t.Fatal(err)
	}
}

// many adds servers that no sync has listed yet.
func (g *arrivalGate) many(from, n int) {
	for id := from; id < from+n; id++ {
		g.cloud.AddServer(gateServer(id))
	}
}

// knows fills the list up to n servers.
func (g *arrivalGate) knows(n int) {
	g.t.Helper()
	acct := g.account()
	known := acct.Status.Acquisition.Known
	for i := 0; len(known.IDs) < n; i++ {
		known.IDs = append(known.IDs, fmt.Sprintf("9%07d", i))
	}
	slices.Sort(known.IDs)
	if err := g.c.Status().Update(context.Background(), acct); err != nil {
		g.t.Fatal(err)
	}
}

// TestKnownServersOnly: the numbers are only ever added to, also where the listings
// are short. A server that the ISP does not list for a while keeps what it is.
func TestKnownServersOnly(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	g.lists(comes, next)
	if !v1alpha1.CameNew(g.host(comes)) {
		t.Fatalf("arrival %+v", g.host(comes).Status.Acquisition)
	}
	g.cloud.RemoveServer(comes)
	g.after(time.Minute).sync()
	if h := g.host(comes); v1alpha1.CameNew(h) || v1alpha1.ArrivalLeft(h) != "the ISP's account did not list it" {
		t.Errorf("one that the ISP does not list: %+v", h.Status.Acquisition)
	}
	if known := v1alpha1.KnownOf(g.account()); !slices.Equal(known.IDs, []string{"1", "2", "3"}) {
		t.Errorf("the list %q", known.IDs)
	}
	g.after(time.Minute).lists(comes)
	if h := g.host(comes); v1alpha1.CameNew(h) {
		t.Error("it is new again")
	}
}

// TestKnownServersFirst: the list is written before any host hears of the listing. A
// meshi that ends in between leaves the server to a person, and none is new whose list
// could not be written.
func TestKnownServersFirst(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	g.after(time.Minute)
	g.cloud.AddServer(gateServer(comes))
	g.failStatus = cloudHost(comes)
	g.sync()
	if known := v1alpha1.KnownOf(g.account()); !slices.Contains(known.IDs, "2") {
		t.Errorf("the list %+v", known)
	}
	g.failStatus = ""
	// this meshi goes on: it saw the server come
	g.after(time.Minute).sync()
	if h := g.host(comes); !v1alpha1.CameNew(h) {
		t.Errorf("arrival %+v", h.Status.Acquisition)
	}

	g.after(time.Minute)
	g.cloud.AddServer(gateServer(next))
	g.failStatus = cloudHost(next)
	g.sync()
	g.failStatus = ""
	g.restart()
	g.after(time.Minute).sync()
	if h := g.host(next); v1alpha1.CameNew(h) || !v1alpha1.WasThereBefore(h) {
		t.Errorf("another meshi goes on: %+v", h.Status.Acquisition)
	}
}

// TestKnownServersOffByDefault: an account without the setting has no list, and
// nothing of a server that comes changes with this meshi: it is logged in to, and
// waits for a person who moves it.
func TestKnownServersOffByDefault(t *testing.T) {
	t.Parallel()
	g := openArrivals(t)
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = requires(true) })
	g.sync()
	g.after(v1alpha1.KnownClosesAfter).sync()
	a := g.arrives(comes)
	g.sync()
	h := g.quiets(comes)
	if a.srv.Count("arm") > 0 || h.Status.Acquisition.Arrival != "" || acquiredReason(h) != v1alpha1.AcquiredAcquired || g.decision(comes) != nil || len(ownMoves(h)) > 0 {
		t.Errorf("arrival %q, acquired %q, the server saw %q", h.Status.Acquisition.Arrival, acquiredReason(h), a.srv.Effects())
	}
	if v1alpha1.KnownOf(g.account()) != nil {
		t.Error("the account has a list")
	}
	// turned on now, it was there before, whatever its system proves
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
	g.sync()
	for range 4 {
		h = g.quiets(comes)
	}
	if !v1alpha1.WasThereBefore(h) || v1alpha1.ArrivalLeft(h) != "" || len(a.srv.Effects()) > 0 {
		t.Errorf("once the setting is on: %+v, the server saw %q", h.Status.Acquisition, a.srv.Effects())
	}
}

// TestCloses: what the row of listings counts that closes the list.
func TestCloses(t *testing.T) {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	type listing struct {
		after   time.Duration
		ids     string
		partial bool
	}
	for _, tc := range []struct {
		name     string
		listings []listing
		closed   bool
	}{
		{"once", []listing{{0, "1 2", false}}, false},
		{"twice, 10 minutes apart", []listing{{0, "1 2", false}, {10 * time.Minute, "1 2", false}}, true},
		{"twice, a second less", []listing{{0, "1 2", false}, {10*time.Minute - time.Second, "1 2", false}}, false},
		{"three times within 10 minutes", []listing{{0, "1 2", false}, {5 * time.Minute, "1 2", false}, {10 * time.Minute, "1 2", false}}, true},
		{"one was not complete", []listing{{0, "1 2", false}, {5 * time.Minute, "1", true}, {10 * time.Minute, "1 2", false}}, false},
		{"the last one was not complete", []listing{{0, "1 2", false}, {20 * time.Minute, "1 2", true}}, false},
		{"both empty", []listing{{0, "", false}, {20 * time.Minute, "", false}}, false},
		{"the clock was set back", []listing{{time.Hour, "1", false}, {0, "1", false}, {5 * time.Minute, "1", false}}, false},
		{"the clock was set back, and it goes on", []listing{{time.Hour, "1", false}, {0, "1", false}, {10 * time.Minute, "1", false}}, true},
		{"one is gone", []listing{{0, "1 2", false}, {20 * time.Minute, "1", false}}, false},
	} {
		known := &v1alpha1.KnownServers{}
		for _, l := range tc.listings {
			ids := map[string]bool{}
			for _, id := range strings.Fields(l.ids) {
				ids[id] = true
			}
			closes(known, ids, at.Add(l.after), !l.partial)
		}
		if (known.ClosedAt != nil) != tc.closed {
			t.Errorf("%s: %+v", tc.name, known)
		}
		if known.ClosedAt != nil && (known.Listing != "" || known.SeenAt != nil) {
			t.Errorf("%s: a closed list keeps its row: %+v", tc.name, known)
		}
	}
}

// TestNotFresh: what a listing says of the servers that the list lacks, besides what
// TestKnownServers has.
func TestNotFresh(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	closed := &v1alpha1.KnownServers{ClosedAt: ptrTime(now.Add(-24 * time.Hour))}
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, tc := range []struct {
		name     string
		last     *metav1.Time
		known    *v1alpha1.KnownServers
		before   time.Time
		complete bool
		n, all   int
		want     string
	}{
		{"new", ptrTime(ago(time.Minute)), closed, ago(time.Minute), true, 1, 10, ""},
		{"not complete", ptrTime(ago(time.Minute)), closed, ago(time.Minute), false, 1, 10, leftPartial},
		{"no sync went through", nil, closed, ago(time.Minute), true, 1, 10, leftLongAgo},
		{"the last good sync is long ago", ptrTime(ago(8 * 24 * time.Hour)), closed, ago(time.Minute), true, 1, 10, leftLongAgo},
		{"this meshi's listing is long ago", ptrTime(ago(time.Minute)), closed, ago(8 * 24 * time.Hour), true, 1, 10, leftLongAgo},
		{"closed in the future", ptrTime(ago(time.Minute)), &v1alpha1.KnownServers{ClosedAt: ptrTime(now.Add(time.Hour))}, ago(time.Minute), true, 1, 10, leftClock},
		{"2000 servers", ptrTime(ago(time.Minute)), closed, ago(time.Minute), true, 25, 2000, ""},
		{"2001 servers", ptrTime(ago(time.Minute)), closed, ago(time.Minute), true, 1, 2001, fullText},
	} {
		if got := notFresh(tc.last, tc.known, tc.before, now, tc.complete, tc.n, tc.all); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestKeptIDs: the list has room for so many numbers, none of them long, and never
// loses one.
func TestKeptIDs(t *testing.T) {
	all := map[string]bool{"3": true, strings.Repeat("9", v1alpha1.MaxKnownID): true, strings.Repeat("9", v1alpha1.MaxKnownID+1): true}
	got := keptIDs([]string{"1", "2"}, all)
	if want := []string{"1", "2", "3", strings.Repeat("9", v1alpha1.MaxKnownID)}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	full := map[string]bool{}
	for i := range v1alpha1.MaxKnownServers + 10 {
		full[fmt.Sprintf("%08d", i)] = true
	}
	had := []string{"a", "b"}
	if got = keptIDs(had, full); len(got) != v1alpha1.MaxKnownServers || !slices.Contains(got, "a") || !slices.Contains(got, "b") {
		t.Errorf("%d numbers", len(got))
	}
	if !maps.Equal(all, map[string]bool{"3": true, strings.Repeat("9", v1alpha1.MaxKnownID): true, strings.Repeat("9", v1alpha1.MaxKnownID+1): true}) || !slices.Equal(had, []string{"a", "b"}) {
		t.Error("it changes what it was given")
	}
}
