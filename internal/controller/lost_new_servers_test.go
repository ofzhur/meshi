// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// The tests of new servers where several meshis have one database: what the next
// leader does with them after the database lost its last changes, and that nothing
// goes out to a server, or to its ISP, from one that leads no more.

// arrivalStore is what the store of an arrivalGate held at a moment.
type arrivalStore struct {
	account *v1alpha1.MeshiAccount
	hosts   []v1alpha1.MeshiHost
	disks   []v1alpha1.MeshiHostDisks
}

func (g *arrivalGate) store() *arrivalStore {
	g.t.Helper()
	var hosts v1alpha1.MeshiHostList
	var disks v1alpha1.MeshiHostDisksList
	for _, list := range []client.ObjectList{&hosts, &disks} {
		if err := g.c.List(context.Background(), list); err != nil {
			g.t.Fatal(err)
		}
	}
	return &arrivalStore{g.account(), hosts.Items, disks.Items}
}

// without is the store without a host.
func (s arrivalStore) without(id int) *arrivalStore {
	s.hosts = slices.DeleteFunc(slices.Clone(s.hosts), func(h v1alpha1.MeshiHost) bool { return h.Name == cloudHost(id) })
	s.disks = slices.DeleteFunc(slices.Clone(s.disks), func(d v1alpha1.MeshiHostDisks) bool { return d.Name == cloudHost(id) })
	return &s
}

// loses has the database lose what was written since it held was, and another meshi
// take the lead. It returns when that was.
func (g *arrivalGate) loses(was *arrivalStore) (lost time.Time) {
	g.t.Helper()
	ctx := context.Background()
	put := func(now client.Object, copyTo func()) {
		copyTo()
		err := g.c.Update(ctx, now)
		if err == nil {
			copyTo()
			err = g.c.Status().Update(ctx, now)
		}
		if err != nil {
			g.t.Fatalf("putting %s back: %v", now.GetName(), err)
		}
	}
	now := g.store()
	put(now.account, func() {
		now.account.Annotations = was.account.Annotations
		now.account.Spec, now.account.Status = was.account.Spec, was.account.Status
	})
	for i := range now.hosts {
		h := &now.hosts[i]
		at := slices.IndexFunc(was.hosts, func(o v1alpha1.MeshiHost) bool { return o.Name == h.Name })
		if at < 0 {
			if err := g.c.Delete(ctx, h); err != nil {
				g.t.Fatal(err)
			}
			continue
		}
		old := was.hosts[at].DeepCopy()
		put(h, func() { h.Annotations, h.Spec, h.Status = old.Annotations, old.Spec, old.Status })
	}
	for i := range now.disks {
		d := &now.disks[i]
		at := slices.IndexFunc(was.disks, func(o v1alpha1.MeshiHostDisks) bool { return o.Name == d.Name })
		if at < 0 {
			if err := g.c.Delete(ctx, d); err != nil {
				g.t.Fatal(err)
			}
			continue
		}
		old := was.disks[at].DeepCopy()
		put(d, func() { d.Spec, d.Status = old.Spec, old.Status })
	}
	lost = g.clock.Now().Add(123 * time.Microsecond)
	g.clock.Add(95 * time.Second)
	g.hosts.Options.Lead = &fakeLead{lost, g.clock.Now()}
	g.restart()
	return lost
}

// expectNobodys checks that a server that came is left to a person for good: on no other
// day does meshi move it or log in to it, and nothing is done to it.
func (g *arrivalGate) expectNobodys(id int, why string) {
	g.t.Helper()
	done := func(h *v1alpha1.MeshiHost) []string {
		return slices.DeleteFunc(operationsOf(h), func(o string) bool { return strings.HasPrefix(o, v1alpha1.ActionRefresh+" ") })
	}
	a := g.arrivals[id]
	effects, before := a.srv.Effects(), done(g.host(id))
	for range 3 {
		h := g.host(id)
		if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || !v1alpha1.WasThereBefore(h) || left != why {
			g.t.Fatalf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), left, why)
		}
		if got := a.srv.Effects(); !slices.Equal(got, effects) {
			g.t.Fatalf("the server saw %q, before %q", got, effects)
		}
		if got := done(h); !slices.Equal(got, before) || v1alpha1.MoveAsked(h) != nil {
			g.t.Fatalf("operations %q, before %q, and asked for is %+v", got, before, v1alpha1.MoveAsked(h))
		}
		if h.Status.Phase == v1alpha1.HostAvailable || v1alpha1.WaitsInRescue(h) || v1alpha1.DecidedByRule(g.decision(id)) {
			g.t.Fatalf("it is %s, waits: %+v, the decision %+v", h.Status.Phase, h.Status.Waiting, g.decision(id))
		}
		g.clock.Add(25 * time.Hour)
		g.sync()
		g.quiets(id)
	}
}

// moveAt says how far the move of a new server is.
var moveAt = map[string]func(*v1alpha1.MeshiHost) bool{
	"asked for": func(h *v1alpha1.MeshiHost) bool { return v1alpha1.MoveAsked(h) != nil },
	"arms":      atStep(v1alpha1.StepArmRescue),
	"armed":     atStep(v1alpha1.StepShutDown),
	"shuts down": func(h *v1alpha1.MeshiHost) bool {
		return atStep(v1alpha1.StepShutDown)(h) && recordOf(h).pressed()
	},
	"starts": atStep(v1alpha1.StepEnterRescue),
	"read":   atStep(v1alpha1.StepCollect),
	"waits":  v1alpha1.WaitsInRescue,
}

// TestLostNewServer: the database loses its last changes, and with them perhaps what
// meshi or somebody did with a server that came shortly before. The next leader leaves
// it to a person, wherever the server is by then, and says why. What came while the
// database lost it was not there for anybody who looks at the host. That is so also where
// the account has other credentials by the first sync that goes through, or does not have
// meshi take its new servers then: what comes after that sync is as with any account.
func TestLostNewServer(t *testing.T) {
	seen := func(*v1alpha1.MeshiHost) bool { return true }
	other := func(g *arrivalGate) {
		g.cloud.SetToken("another-token-meshitest")
		g.sync() // (which fails, as it has the old one)
		if synced := g.account().Status.LastSyncTime; synced.After(g.hosts.Options.Lead.LostAt()) {
			g.t.Fatalf("a sync went through at %s", synced)
		}
		g.otherCredentials()
	}
	has := func(acquisition *v1alpha1.AcquisitionSpec) func(*arrivalGate) {
		return func(g *arrivalGate) {
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = acquisition })
		}
	}
	for _, tc := range []struct {
		name string
		// keeps is when the last state is from that the database has; nil: from before
		// a sync saw the server.
		keeps func(*v1alpha1.MeshiHost) bool
		// noHost: it has the number of the server, and not its host.
		noHost bool
		// offBefore: the account did not have meshi take its new servers then.
		offBefore bool
		// goes is how far meshi went with it, and then what somebody does before the
		// first sync after the loss.
		goes func(*v1alpha1.MeshiHost) bool
		then func(*arrivalGate)
	}{
		{name: "before the first look at it", keeps: seen, goes: seen},
		{name: "once it proved that it is new", keeps: func(h *v1alpha1.MeshiHost) bool { return acquiredReason(h) == v1alpha1.AcquiredAcquired }, goes: moveAt["waits"]},
		{name: "nothing speaks of it, and nothing was done", goes: seen},
		{name: "nothing speaks of it, and it shuts down", goes: moveAt["shuts down"]},
		{name: "nothing speaks of it, and it waits", goes: moveAt["waits"]},
		{name: "its host is lost, and nothing was done", keeps: seen, noHost: true, goes: seen},
		{name: "its host is lost, and it waits", keeps: seen, noHost: true, goes: moveAt["waits"]},
		{name: "other credentials, and it shuts down", goes: moveAt["shuts down"], then: other},
		{name: "other credentials, and it waits", goes: moveAt["waits"], then: other},
		{name: "other credentials, its host is lost, and it waits", keeps: seen, noHost: true, goes: moveAt["waits"], then: other},
		{name: "the setting is off, and it shuts down", goes: moveAt["shuts down"], then: has(takesNewServers(false))},
		{name: "the setting is off, and it waits", goes: moveAt["waits"], then: has(takesNewServers(false))},
		{name: "the setting is off, its host is lost, and it waits", keeps: seen, noHost: true, goes: moveAt["waits"], then: has(takesNewServers(false))},
		{name: "the setting was off before, and it shuts down", offBefore: true, goes: moveAt["shuts down"]},
		{name: "the setting was off before, and it waits", offBefore: true, goes: moveAt["waits"]},
		{name: "the rescue system is required no more, and it waits", goes: moveAt["waits"], then: has(requires(false))},
		{name: "the acquisition is off, and it waits", goes: moveAt["waits"], then: has(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := openArrivals(t)
			was := (*arrivalStore)(nil)
			if tc.offBefore {
				has(takesNewServers(false))(g)
				g.sync()
				was = g.store()
				has(takesNewServers(true))(g)
			}
			if g.closes(); was == nil {
				was = g.store()
			}
			a := g.arrives(comes)
			g.sync()
			if tc.keeps != nil {
				g.until(comes, "the last state that is there", tc.keeps)
				if was = g.store(); tc.noHost {
					was = was.without(comes)
				}
			}
			g.until(comes, "the loss", tc.goes)
			effects := a.srv.Effects()
			lost := g.loses(was)
			if tc.then != nil {
				tc.then(g)
			}
			g.sync()
			want := lostText(lost, g.clock.Now()) + lostNewMove
			h := g.quiets(comes)
			if got := a.srv.Effects(); !slices.Equal(got, effects) {
				t.Errorf("after the loss the server saw %q, before %q", got, effects)
			}
			if !slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool {
				return e.Type == v1alpha1.HistoryNewServer && e.Message == newLeftText+want
			}) {
				t.Errorf("the history does not say why: %+v", h.Status.History)
			}
			if left := v1alpha1.ArrivalLeft(g.host(there)); left != "" {
				t.Errorf("the server that was there before is left as %q", left)
			}
			acct := g.account()
			if v1alpha1.AcquisitionEnabled(acct) {
				g.expectNobodys(comes, want)
			} else if v1alpha1.ArrivalLeft(h) != want {
				t.Errorf("left as %q, want %q", v1alpha1.ArrivalLeft(h), want)
			}
			if !v1alpha1.AsksForNewServers(acct) {
				g.arrives(next)
				g.sync()
				if h = g.quiets(next); v1alpha1.WasThereBefore(h) || v1alpha1.CameNew(h) || len(g.arrivals[next].srv.Effects()) > 0 {
					t.Errorf("one that comes later: %+v, the server saw %q", h.Status.Acquisition, g.arrivals[next].srv.Effects())
				}
			}
		})
	}
}

// TestLostNewServerSaysSo: what else ends that a server is a new one may be there before the
// next leader looks for the first time: a day that is over, where the state is a backup's,
// or what somebody did meanwhile with the server, or its account. The server may be in the
// rescue system by then, or off. Its host says so all the same, whichever controller looks
// first, and nothing is done to the server.
func TestLostNewServerSaysSo(t *testing.T) {
	type change struct {
		name                 string
		old                  time.Duration
		do                   func(*arrivalGate)
		asked, moves, looked bool
	}
	changes := []change{{name: "nothing happens"}, {name: "the state is 30 hours old", old: 30 * time.Hour}}
	for _, tc := range arrivalTakings {
		changes = append(changes, change{name: tc.name, do: tc.do, asked: tc.asked, moves: tc.moves, looked: tc.looked})
	}
	const sees, proved, decided = "from before meshi logs in", "from once it proved that it is new", "from once the rule decided"
	for _, keeps := range []string{sees, proved, decided} {
		for _, tc := range changes {
			if tc.looked && keeps == sees || tc.asked && keeps != decided || tc.moves {
				continue
			}
			for _, goes := range []string{"shuts down", "waits"} {
				for _, first := range []string{"the host", "the account"} {
					t.Run(fmt.Sprintf("the state is %s, the server %s, %s, %s goes first", keeps, goes, tc.name, first), func(t *testing.T) {
						t.Parallel()
						g := newArrivals(t)
						a := g.arrives(comes)
						g.sync()
						g.until(comes, keeps, func(h *v1alpha1.MeshiHost) bool {
							return keeps == sees || keeps == proved && acquiredReason(h) == v1alpha1.AcquiredAcquired || keeps == decided && g.decision(comes) != nil
						})
						was := g.store()
						g.until(comes, goes, moveAt[goes])
						for a.srv.System() == installtest.SystemStopping {
							time.Sleep(time.Millisecond)
						}
						effects, ran := a.srv.Effects(), a.srv.System()
						g.clock.Add(tc.old)
						lost := g.loses(was)
						if h := g.host(comes); !v1alpha1.CameNew(h) || h.Status.Waiting != nil || v1alpha1.MoveAsked(h) != nil {
							t.Fatalf("the state has %+v, %+v, %+v", h.Status.Acquisition, h.Status.Waiting, v1alpha1.MoveAsked(h))
						}
						if tc.do != nil {
							tc.do(g)
						}
						want := lostText(lost, g.clock.Now()) + lostNewMove
						if first == "the account" {
							g.sync()
						}
						for range 4 { // (an operation may wait for as long as the account is paused)
							g.once(comes)
							g.clock.Add(DefaultSyncInterval)
							g.sync()
						}
						h := g.host(comes)
						if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left != want {
							t.Errorf("the server runs %s; new: %t, left as %q, want %q", ran, v1alpha1.CameNew(h), left, want)
						}
						if !slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool {
							return e.Type == v1alpha1.HistoryNewServer && e.Message == newLeftText+want
						}) || !slices.ContainsFunc(g.told(), func(e string) bool { return strings.Contains(e, newLeftText+want) }) {
							t.Errorf("the history, or the events, do not say why: %+v", h.Status.History)
						}
						if c := v1alpha1.AcquiredCondition(h); c != nil && strings.Contains(c.Message, "by itself") {
							t.Errorf("it waits for its acquisition: %s", c.Message)
						}
						if got := a.srv.Effects(); !slices.Equal(got, effects) || len(ownMoves(h)) > 0 || v1alpha1.DecidedByRule(g.decision(comes)) {
							t.Errorf("the server saw %q, before %q; moves %q, the decision %+v", got, effects, ownMoves(h), g.decision(comes))
						}
					})
				}
			}
		}
	}
}

// TestLostNewServerAsked: somebody asked for something that has to wait, as the account is
// paused. The host says why its server is left to a person as long as that waits, also
// where it says what its acquisition waits for.
func TestLostNewServerAsked(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	g.arrives(comes)
	g.sync()
	g.until(comes, "its details", func(h *v1alpha1.MeshiHost) bool { return h.Status.DetailsUpdated != nil })
	lost := g.loses(g.store())
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
	g.ask(comes, v1alpha1.ActionReboot, nil)
	g.once(comes)
	h, want := g.host(comes), lostText(lost, g.clock.Now())+lostNewMove
	if op := h.Status.LastOperation; op == nil || op.Action != v1alpha1.ActionReboot || op.State != v1alpha1.OperationPending {
		t.Fatalf("the reboot does not wait: %+v", op)
	}
	if c := v1alpha1.AcquiredCondition(h); v1alpha1.ArrivalLeft(h) != want || acquiredReason(h) != v1alpha1.AcquiredWaiting || !strings.Contains(c.Message, want) {
		t.Errorf("left as %q, want %q; its acquisition: %+v", v1alpha1.ArrivalLeft(h), want, c)
	}
}

// TestNotLostNewServer: where the database lost nothing, a host says what ended that its
// server is a new one, also to a meshi that has just taken the lead.
func TestNotLostNewServer(t *testing.T) {
	for _, tc := range arrivalTakings {
		if tc.asked {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			g.arrives(comes)
			g.sync()
			g.until(comes, "its acquisition", func(h *v1alpha1.MeshiHost) bool { return acquiredReason(h) == v1alpha1.AcquiredAcquired })
			g.hosts.Options.Lead = &fakeLead{since: g.clock.Now()}
			g.restart()
			tc.do(g)
			g.once(comes)
			if h := g.host(comes); v1alpha1.CameNew(h) || !strings.Contains(v1alpha1.ArrivalLeft(h), tc.why) {
				t.Errorf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), v1alpha1.ArrivalLeft(h), tc.why)
			}
		})
	}
}

// TestLostNewServers: for a day after the database lost its last changes meshi takes no
// new server by itself, also none that comes later: that it was not to do so any more may
// be among them. The account says so once its list is closed, the host of each server
// says why, and a person can move it. After that day everything is as it was.
func TestLostNewServers(t *testing.T) {
	message := func(g *arrivalGate) string { return v1alpha1.KnownOf(g.account()).Message }
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("the list was open: %v", open), func(t *testing.T) {
			t.Parallel()
			g := openArrivals(t)
			g.sync()
			was := g.store()
			g.clock.Add(v1alpha1.KnownClosesAfter)
			g.sync()
			if !open {
				was = g.store()
			}
			if message(g) != "" {
				t.Fatalf("before the loss the account says %q", message(g))
			}
			lost := g.loses(was)
			g.sync()
			if got := closedAt(g.account()); open && (got == nil || message(g) == "") {
				t.Fatalf("the list closed at %v; the account says %q", got, message(g))
			}
			says := lostText(lost, g.clock.Now()) + lostTaking
			if got := message(g); got != says {
				t.Errorf("the account says %q, want %q", got, says)
			}
			a := g.arrives(comes)
			g.sync()
			g.quiets(comes)
			g.expectLeft(comes, lostText(lost, g.clock.Now())+lostSetting)
			if known := v1alpha1.KnownOf(g.account()); !slices.Equal(known.IDs, []string{"1", "2"}) {
				t.Errorf("the list is %q", known.IDs)
			}
			g.ask(comes, v1alpha1.ActionAcquireRescue, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait})
			if h := g.quiets(comes); !v1alpha1.WaitsInRescue(h) || a.srv.System() != installtest.SystemRescue {
				t.Errorf("a person's move: %+v, %+v", h.Status.LastOperation, h.Status.Waiting)
			}

			g.clock.Add(lost.Add(v1alpha1.ReturnsWithin).Sub(g.clock.Now()))
			g.sync()
			if message(g) == "" {
				t.Error("the account says nothing as the day ends")
			}
			g.clock.Add(v1alpha1.LostClocks + time.Second)
			g.sync()
			if got := message(g); got != "" {
				t.Errorf("a day later the account says %q", got)
			}
			g.arrives(next)
			g.sync()
			g.quiets(next)
			g.expectWaits(next, v1alpha1.DisksFreePolicy)
			if h := g.host(comes); v1alpha1.CameNew(h) || len(ownMoves(h)) > 0 {
				t.Errorf("the one before: %+v, moves %q", h.Status.Acquisition, ownMoves(h))
			}
		})
	}
}

// TestLostBeforeAccount: an account that was added after the loss has lost nothing, nor
// has one whose list is not closed anything to say of it.
func TestLostBeforeAccount(t *testing.T) {
	t.Parallel()
	lost := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name             string
		created, synced  time.Duration
		now              time.Duration
		takes, noSyncYet bool
	}{
		{name: "no sync since", created: -time.Hour, synced: -time.Minute, now: 2 * time.Minute, takes: true, noSyncYet: true},
		{name: "no sync ever", created: -time.Hour, now: 2 * time.Minute, takes: true, noSyncYet: true},
		{name: "a sync since", created: -time.Hour, synced: 3 * time.Minute, now: 23 * time.Hour, takes: true},
		{name: "a day later", created: -time.Hour, synced: 3 * time.Minute, now: 24*time.Hour + 2*time.Minute},
		{name: "a day later, and no sync since", created: -time.Hour, synced: -time.Minute, now: 25 * time.Hour, noSyncYet: true},
		{name: "added after it", created: 2 * time.Minute, now: 3 * time.Minute},
	} {
		acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(lost.Add(tc.created))}}
		if tc.synced != 0 {
			acct.Status.LastSyncTime = ptrTime(lost.Add(tc.synced))
		}
		for _, lead := range []Lead{&fakeLead{lost, lost.Add(95 * time.Second)}, &fakeLead{since: lost}, nil} {
			o, loses := Options{Lead: lead}, lead != nil && !lead.LostAt().IsZero()
			at, takes := o.lostTakes(acct, lost.Add(tc.now))
			if takes != (tc.takes && loses) || takes && !at.Equal(lost) {
				t.Errorf("%s, with %+v: lost for the new servers: %v, %s", tc.name, lead, takes, at)
			}
			if at, not := o.lostSync(acct); not != (tc.noSyncYet && loses) || not && !at.Equal(lost) {
				t.Errorf("%s, with %+v: no sync since: %v, %s", tc.name, lead, not, at)
			}
		}
	}
}

// TestLostNewServerMove: the database loses the last records of a move that meshi asked
// for by itself. It ends, and is never asked for again: nothing is sent that switches the
// server off or restarts it, and one that meshi had shut down stays off where nobody
// knows that it was meshi. The host says how the server is, and that a person decides now.
func TestLostNewServerMove(t *testing.T) {
	states := []string{"asked for", "arms", "armed", "shuts down", "starts", "read", "waits"}
	for i, keeps := range states {
		for _, goes := range states[i:] {
			if keeps == "waits" {
				continue
			}
			t.Run(fmt.Sprintf("the record %s, the server %s", keeps, goes), func(t *testing.T) {
				t.Parallel()
				g := newArrivals(t)
				a := g.arrives(comes)
				g.sync()
				h := g.until(comes, keeps, moveAt[keeps])
				was, id := g.store(), requestID(h.Annotations[v1alpha1.AnnotationOperation])
				g.until(comes, goes, moveAt[goes])
				for a.srv.System() == installtest.SystemStopping || a.srv.System() == installtest.SystemBooting {
					time.Sleep(time.Millisecond)
				}
				before, ran := a.srv.Effects(), a.srv.System()
				g.loses(was)
				h = g.quiets(comes)
				op, w, sent := h.Status.LastOperation, h.Status.Waiting, a.srv.Effects()[len(before):]
				t.Logf("the server ran %s, and runs %s after %q; %s: %+v", ran, a.srv.System(), sent, op.Message, w)
				if op.ID != id || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "interrupted: the database lost its last changes at ") {
					t.Errorf("%s ended %s: %s", op.ID, op.State, op.Message)
				}
				if slices.ContainsFunc(sent, func(e string) bool { return e != "disarm" && e != "power-on" }) || slices.Contains(sent, "power-on") && ran != installtest.SystemOff {
					t.Errorf("of a server that ran %s it was sent %q", ran, sent)
				}
				if got := ownMoves(h); !slices.Equal(got, []string{string(v1alpha1.OperationFailed)}) {
					t.Errorf("moves %q", got)
				}
				switch sys := a.srv.System(); {
				case sys == installtest.SystemRescue && (w == nil || w.Runs != v1alpha1.WaitingRunsRescue || w.State != v1alpha1.WaitingNotThere),
					sys == installtest.SystemRunning && w != nil && w.Runs != "",
					(sys == installtest.SystemOff) != (h.Status.Power == v1alpha1.PowerOff),
					sys == installtest.SystemOff && !strings.Contains(op.Message, "the server is off"):
					t.Errorf("the server runs %s; the host has power %s, waiting %+v: %s", sys, h.Status.Power, w, op.Message)
				}
				g.expectNobodys(comes, leftMoveFailed)
			})
		}
	}
}

// TestLostInstallByTheRule: the database loses the last records of an install that goes by
// what the account's rule decided about a new server. Where that server still waits, with
// nothing written, it is a new one as before. Else its disks may be half-written, the rule
// says nothing of them any more, and a person decides.
func TestLostInstallByTheRule(t *testing.T) {
	s := needSuite(t)
	for _, jumps := range []bool{false, true} {
		for _, record := range []bool{false, true} {
			t.Run(fmt.Sprintf("it jumped: %v, with a record: %v", jumps, record), func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallSetup(t, rescueSetup{typ: cloudType, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(true) }}, eraseWish, nil)
				d.setStatus(func(h *v1alpha1.MeshiHost) { acquisitionRecord(h).Arrival = v1alpha1.ArrivalNew })
				d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
					k.Spec.Decision.Source, k.Spec.Decision.Policy, k.Spec.Decision.By = v1alpha1.DecisionByPolicy, v1alpha1.PolicyNewServers, RequestedBy
					k.Spec.Decision.Free, k.Spec.Decision.Expires = true, nil
				})
				d.once()
				if h := d.host(); !v1alpha1.CameNew(h) || v1alpha1.DisksFreeCondition(h).Reason != v1alpha1.DisksFreePolicy {
					t.Fatalf("before the install: %+v, %+v", h.Status.Acquisition, v1alpha1.DisksFreeCondition(h))
				}
				d.install(decision)
				states := d.keepStates()
				if d.stopsAtJump(); jumps {
					d.stopped, d.stopRecord, d.stopEffect = false, nil, "install 1"
					d.untilStopped()
				}
				d.awaitShutdown()
				d.awaitBoot()
				at := 0
				if record {
					at = len(states.hosts) - 1
				}
				d.lose(states, at)
				h := d.run("")
				free := v1alpha1.DisksFreeCondition(h)
				t.Logf("%s; %+v; %+v", h.Status.LastOperation.Message, h.Status.Waiting, free)
				if v1alpha1.CameNew(h) == jumps || (free.Reason == v1alpha1.DisksFreePolicy) == jumps || v1alpha1.HalfWritten(h) != jumps || v1alpha1.WaitsInRescue(h) == jumps {
					t.Errorf("new: %v, the disks %+v, half-written: %v, waiting %+v", v1alpha1.CameNew(h), free, v1alpha1.HalfWritten(h), h.Status.Waiting)
				}
				d.once()
				if h = d.host(); v1alpha1.CameNew(h) == jumps || v1alpha1.MoveAsked(h) != nil {
					t.Errorf("later: %+v, asked for %+v", h.Status.Acquisition, v1alpha1.MoveAsked(h))
				}
			})
		}
	}
}

// TestNextLeaderNewServer: a process sleeps while a new server proves that nobody uses it,
// before the move begins or right before the shutdown. The next one has not seen the
// server come, leaves it to a person, and dies before it takes the request away. The
// first one begins no move by that request, and shuts nothing down. (Where the next one
// does not die, and at every other moment: TestTakenNewServer.)
func TestNextLeaderNewServer(t *testing.T) {
	for look, when := range map[int]string{2: "before the move begins", 3: "right before the shutdown"} {
		for _, writing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, as it writes: %v", when, writing), func(t *testing.T) {
				t.Parallel()
				g := newArrivals(t)
				a := g.arrives(comes)
				g.sync()
				h := g.until(comes, "the request of the move", moveAt["asked for"])
				request, first := h.Annotations[v1alpha1.AnnotationOperation], g.hosts
				var after *v1alpha1.MeshiHost
				sleeps := func() {
					if g.hosts != first || after != nil || a.looks < look {
						return
					}
					g.another(func() {
						for range 20 {
							if g.step(comes); !v1alpha1.OperationActive(g.host(comes)) {
								break
							}
						}
					})
					after = g.host(comes)
					g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Annotations = map[string]string{v1alpha1.AnnotationOperation: request} })
				}
				if writing {
					g.writes(func(obj client.Object, write func() error) error {
						if isHost(obj, comes) {
							sleeps()
						}
						return write()
					})
				} else {
					a.atLook = func(int) { sleeps() }
				}
				h = g.quiets(comes)
				if after == nil || v1alpha1.OperationActive(after) {
					t.Fatalf("no other process ended the move: %+v", after)
				}
				if got := ownMoves(h); !slices.Equal(got, []string{string(v1alpha1.OperationFailed)}) || h.Status.LastOperation.Message != after.Status.LastOperation.Message {
					t.Errorf("moves %q: %q, after the other process %q", got, h.Status.LastOperation.Message, after.Status.LastOperation.Message)
				}
				if got := a.srv.Effects(); !onlyArms(got) || look == 2 && len(got) > 0 {
					t.Errorf("the server saw %q", got)
				}
				expectOwnSystem(t, a)
				g.expectNobodys(comes, v1alpha1.ArrivalLeft(after))
			})
		}
	}
}

// errLeadOver is what the watchdog says once a process leads no more.
var errLeadOver = errors.New("this process does not lead any more")

// watched has the controllers of a gate ask a watchdog as the leader's do: before each
// request to the ISP, each connection to a server, and each packet on it. It says no from
// the n-th question on, and the store takes nothing from them any more then. asked counts
// the questions.
func (g *arrivalGate) watched(n int64) (asked *atomic.Int64, over func() bool) {
	g.t.Helper()
	asked = &atomic.Int64{}
	over = func() bool { return asked.Load() >= n }
	check := func() error {
		if asked.Add(1) >= n {
			return errLeadOver
		}
		return nil
	}
	refuse := func() error {
		if over() {
			return errLeadOver
		}
		return nil
	}
	fenced := interceptor.NewClient(g.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if err := refuse(); err != nil {
				return err
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if err := refuse(); err != nil {
				return err
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	o := g.hosts.Options
	o.Cache = ispclient.New(g.c, ispclient.Options{Check: check})
	o.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := check(); err != nil {
			return nil, err
		}
		c, err := g.dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return askingConn{c, check}, nil
	}
	g.hosts = &HostReconciler{Client: fenced, APIReader: g.c, Scheme: g.hosts.Scheme, Recorder: g.events, Options: o}
	return asked, over
}

type askingConn struct {
	net.Conn
	check func() error
}

func (c askingConn) Write(b []byte) (int, error) {
	if err := c.check(); err != nil {
		_ = c.Close() // (as the process ends: it waits for no answer)
		return 0, err
	}
	return c.Conn.Write(b)
}

// TestNewServerLeadEnds: the lead ends at any moment between the login with which a new
// server proves once more that nobody uses it and the answer to the request that shuts it
// down. Nothing goes out after that, to the server or to the ISP, so that the server goes
// down only where that request went out before. The next leader takes it to the rescue
// system then, and leaves it to a person where it runs on.
func TestNewServerLeadEnds(t *testing.T) {
	const never = 1 << 40
	begin := func(t *testing.T, n int64) (g *arrivalGate, a *arrival, asked *atomic.Int64, over func() bool, options Options) {
		g = newArrivals(t)
		a = g.arrives(comes)
		g.sync()
		g.until(comes, "the shutdown", moveAt["armed"])
		options = g.hosts.Options
		asked, over = g.watched(n)
		return g, a, asked, over, options
	}
	look := func(g *arrivalGate) error {
		_, err := g.hosts.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(comes)}})
		return err
	}
	g, a, asked, _, _ := begin(t, never)
	if err := look(g); err != nil {
		t.Fatal(err)
	}
	if got := a.srv.Count("power-off"); got != 1 {
		t.Fatalf("%d requests to shut down", got)
	}
	questions := asked.Load()
	if questions < 20 {
		t.Fatalf("the watchdog was asked %d times", questions)
	}
	t.Logf("%d questions", questions)
	for n := int64(1); n <= questions; n++ {
		t.Run(fmt.Sprintf("question %d", n), func(t *testing.T) {
			t.Parallel()
			g, a, _, over, options := begin(t, n)
			requests := g.cloud.TotalRequests()
			err := look(g)
			if !over() {
				t.Skip("it was not asked so often") // (packets come together, or do not)
			}
			sent, down := g.cloud.TotalRequests(), a.srv.Count("power-off")
			for range 3 {
				g.clock.Add(time.Minute)
				_ = look(g)
			}
			if g.cloud.TotalRequests() != sent || a.srv.Count("power-off") != down {
				t.Errorf("after the end of the lead %d requests went out", g.cloud.TotalRequests()-sent)
			}
			t.Logf("%v; %d requests to the ISP, %d to shut down", err, sent-requests, down)

			g.hosts.Options = options
			g.clock.Add(StartTimeout)
			g.restart()
			g.sync()
			h := g.quiets(comes)
			if down > 0 {
				g.expectWaits(comes, v1alpha1.DisksFreePolicy)
			} else {
				if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left != leftAnew && left != leftMoveFailed {
					t.Errorf("new: %t, left as %q: %s", v1alpha1.CameNew(h), left, h.Status.LastOperation.Message)
				}
				expectOwnSystem(t, a)
			}
			if got := a.srv.Effects(); a.srv.Count("power-off") != down || a.srv.Count("reset") > 0 {
				t.Errorf("the server saw %q", got)
			}
		})
	}
}
