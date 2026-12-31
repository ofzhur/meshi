// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// The tests of new servers that meshi moves into the ISP's rescue system by itself
// (new_servers.go), from the sync that lists a server first to the server that waits,
// or runs on for a person. The servers are installtest.Machines behind the fake
// Hetzner Cloud of a gate, so that every one of these runs without a store; what
// depends on one is in new_servers_store_test.go.

// The servers of an arrivalGate.
const (
	there = 1 // was there before the setting
	comes = 2 // comes once the list is closed
	next  = 3
)

// arrivalGate is a gate whose account has meshi take its new servers, and whose
// servers run a system that meshi logs in to.
type arrivalGate struct {
	*gate
	key ssh.PublicKey

	mu       sync.Mutex
	arrivals map[int]*arrival
	// between is called before each look of the host controller in follow.
	between func()
	// lost is the error of a write that got no answer; nil where none may.
	lost error
	// syncs is how many syncs with nothing to do are the end of quiets once meshi has
	// nothing left to decide, and looked is called after each look of a host controller,
	// with that one, where they are set. in is the controller whose look goes on.
	syncs  int
	looked func(*HostReconciler)
	in     *HostReconciler
}

// arrival is a server that came.
type arrival struct {
	id  int
	srv *installtest.Machine
	// age is what its own system says of its age, and rescueAge what the rescue
	// system says that it was handed over in.
	age, rescueAge inspecttest.Age
	// log and rescueLog are what the logs of the two have of the logins over SSH:
	// each of meshi's, and what a test adds.
	log, rescueLog inspecttest.SSHLog
	// dials is asked for each connection to it; an error is what comes of that.
	dials func(port string) error
	// refuses: its own system does not let the account's key in.
	refuses bool
	// looks counts the looks at its disks, and atLook is called at each, before the
	// answer.
	looks  int
	atLook func(n int)
	// atAge is called as its own system is asked how old it is, before the answer.
	atAge func()
	// unsure has its system not know what it runs from, unreadable answer no look at
	// its disks, staysOpen not turn password logins off, and fails say that a disk
	// fails.
	unsure, unreadable, staysOpen, fails bool
	// busy, when set, says whether its own system answers a login with nothing for now.
	busy func() bool
	// instead is another server that answers at its address.
	instead dialer
	// closed counts how often it was told to turn password logins off.
	closed int
}

// takesNewServers is the setting.
func takesNewServers(on bool) *v1alpha1.AcquisitionSpec {
	spec := requires(true)
	spec.Rescue.NewServers = on
	return spec
}

// newArrivals makes a gate with one server that was there before, whose list of
// known servers is closed.
func newArrivals(t *testing.T) *arrivalGate {
	t.Helper()
	g := openArrivals(t)
	g.closes()
	return g
}

// openArrivals is newArrivals before the first sync.
func openArrivals(t *testing.T) *arrivalGate {
	t.Helper()
	g := &arrivalGate{arrivals: map[int]*arrival{}}
	g.gate = newGate(t, []int{there}, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = takesNewServers(true)
	}, func(o *Options) { o.Inspect, o.Dial = inspect.Run, g.dial })
	var secret corev1.Secret
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: "inspection-key"}, &secret); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(secret.Data[v1alpha1.SSHPrivateKey])
	if err != nil {
		t.Fatal(err)
	}
	g.key = signer.PublicKey()
	return g
}

// closes has the list closed: two syncs that find the same servers, 10 minutes apart.
func (g *arrivalGate) closes() {
	g.t.Helper()
	g.sync()
	g.clock.Add(v1alpha1.KnownClosesAfter)
	g.sync()
	if closedAt(g.account()) == nil {
		g.t.Fatalf("the list is open: %+v", v1alpha1.KnownOf(g.account()))
	}
}

// dial connects to the server with the address.
func (g *arrivalGate) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, _ := net.SplitHostPort(addr)
	g.mu.Lock()
	var to *arrival
	for _, a := range g.arrivals {
		if a.srv.Address() == host {
			to = a
		}
	}
	g.mu.Unlock()
	if to == nil {
		return nil, dialError(network, syscall.EHOSTUNREACH)
	}
	if to.instead != nil {
		return to.instead(ctx, network, addr)
	}
	if to.dials != nil {
		if err := to.dials(port); err != nil {
			return nil, dialError(network, err)
		}
	}
	return to.srv.Dial(ctx, network, addr)
}

// freshDisks are those of a new server: one system, and nothing else.
func freshDisks() *umpdisks.Survey { return installtest.DefaultSurvey() }

// arrives has a new server come to the account: one with the account's key and a
// fresh system on its disks, made now, a minute after the last sync. change makes it
// another one. No sync has listed it yet.
func (g *arrivalGate) arrives(id int, change ...func(*arrival, *installtest.Options)) *arrival {
	g.t.Helper()
	g.clock.Add(time.Minute)
	a := &arrival{id: id, age: inspecttest.Age{Made: g.clock.Now()}}
	opts := installtest.Options{Address: gateServer(id).IPv4, BootTime: 20 * time.Millisecond}
	opts.Exec = func(c *installtest.Command) (int, bool) { return g.answers(a, c) }
	for _, c := range change {
		c(a, &opts)
	}
	var err error
	if a.srv, err = installtest.Start(opts); err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { _ = a.srv.Close() })
	g.disks(a, freshDisks())
	if !a.refuses {
		a.srv.Allow(installtest.SystemRunning, "root", g.key)
	}
	g.cloud.AddServer(gateServer(id))
	if err := g.cloud.SetMachine(int64(id), a.srv); err != nil {
		g.t.Fatal(err)
	}
	g.mu.Lock()
	g.arrivals[id] = a
	g.mu.Unlock()
	return a
}

func (g *arrivalGate) disks(a *arrival, s *umpdisks.Survey) {
	g.t.Helper()
	if err := a.srv.SetDisks(s); err != nil {
		g.t.Fatal(err)
	}
}

// answers are what the systems of a server say to meshi's scripts.
func (g *arrivalGate) answers(a *arrival, c *installtest.Command) (int, bool) {
	say := func(text string) (int, bool) {
		_, _ = io.Copy(io.Discard, c.Stdin)
		_, _ = io.WriteString(c.Stdout, text)
		return 0, true
	}
	log := &a.log
	if c.System != installtest.SystemRunning {
		log = &a.rescueLog
	}
	if a.busy != nil && a.busy() && c.System == installtest.SystemRunning {
		return 1, true
	}
	if c.Line != inspect.LookCommand && c.Line != inspect.AgeCommand {
		// (these two come with a login that asked something else before)
		log.Meshi(g.clock.Now())
	}
	switch c.Line {
	case inspect.Command, inspect.AcquireCommand:
		switch {
		case c.System != installtest.SystemRunning:
			return say(inspecttest.AcquireCloudRescue)
		case a.unsure:
			return say(inspecttest.AcquireCloudUnsure)
		case a.fails:
			return say(inspecttest.AcquireFailingDisks)
		}
		return say(inspecttest.AcquireCloudDisk)
	case inspect.AgeCommand:
		if a.atAge != nil && c.System == installtest.SystemRunning {
			a.atAge()
		}
		age := a.age
		if c.System != installtest.SystemRunning {
			age = a.rescueAge
		}
		age.Log = log
		return say(age.Answer(g.clock.Now(), a.srv.HostKeys(c.System)...))
	case inspect.LookCommand:
		// the machine answers ump's script itself
		a.looks++
		if a.atLook != nil {
			a.atLook(a.looks)
		}
		if a.unreadable {
			return 1, true
		}
		c.Line = umpdisks.Command
	case stayCommand:
		if a.closed++; a.staysOpen {
			return 1, true
		}
		return say("")
	}
	return 0, false
}

// once has the host controller look at a host once.
func (g *arrivalGate) once(id int) ctrl.Result {
	g.t.Helper()
	if g.between != nil {
		g.between()
	}
	hosts, was := g.hosts, g.in
	g.in = hosts
	defer func() { g.in = was }()
	res, err := hosts.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(id)}})
	if g.looked != nil {
		g.looked(hosts)
	}
	if err != nil && (g.lost == nil || !errors.Is(err, g.lost)) {
		g.t.Fatalf("reconciling %s: %v", cloudHost(id), err)
	}
	return res
}

// step has the host controller look at a host once, and the clock go on by what it
// asked for; where nothing is under way, by the time of a sync, which follows. It says
// whether something was.
func (g *arrivalGate) step(id int) bool {
	g.t.Helper()
	a := g.arrivals[id]
	if a != nil && a.srv.System() == installtest.SystemStopping {
		time.Sleep(5 * time.Millisecond)
	}
	res, h := g.once(id), g.host(id)
	if v1alpha1.OperationActive(h) || v1alpha1.StepsActive(h) {
		if res.RequeueAfter > 0 {
			g.clock.Add(min(res.RequeueAfter, 10*time.Minute))
		}
		// (a wait of 15 minutes for a system that does not come goes by faster)
		if op := h.Status.LastOperation; a != nil && op.Step == v1alpha1.StepEnterRescue && a.srv.System() == installtest.SystemRunning {
			g.clock.Add(2 * time.Minute)
		}
		return true
	}
	return false
}

// until has both controllers go on until a host is where the test wants it.
func (g *arrivalGate) until(id int, what string, there func(*v1alpha1.MeshiHost) bool) *v1alpha1.MeshiHost {
	g.t.Helper()
	for range 300 {
		if h := g.host(id); there(h) {
			return h
		}
		if !g.step(id) && !there(g.host(id)) {
			g.clock.Add(DefaultSyncInterval)
			g.sync()
		}
	}
	h := g.host(id)
	g.t.Fatalf("%s did not get to %s: %+v, %+v, operation %+v", h.Name, what, h.Status.Acquisition, h.Status.Waiting, h.Status.LastOperation)
	return nil
}

// quiets has both controllers go on until nothing is left to do for a host, three
// syncs long, or g.syncs where meshi has nothing left to decide.
func (g *arrivalGate) quiets(id int) *v1alpha1.MeshiHost {
	g.t.Helper()
	idle := 0
	for range 300 {
		if g.step(id) {
			idle = 0
			continue
		}
		h := g.host(id)
		settled := v1alpha1.WaitsInRescue(h) || !v1alpha1.CameNew(h) && !v1alpha1.DecidedByRule(g.decision(id))
		if idle++; idle > 3 || g.syncs > 0 && idle > g.syncs && settled {
			return h
		}
		g.clock.Add(DefaultSyncInterval)
		g.sync()
	}
	h := g.host(id)
	g.t.Fatalf("%s does not come to rest: operation %+v", h.Name, h.Status.LastOperation)
	return nil
}

// ownMoves are the moves that meshi asked for of a host, as its history has them.
func ownMoves(h *v1alpha1.MeshiHost) (out []string) {
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryOperation && e.Action == v1alpha1.ActionAcquireRescue && e.By == RequestedBy {
			out = append(out, e.State)
		}
	}
	return out
}

func (g *arrivalGate) decision(id int) *v1alpha1.DiskDecision {
	g.t.Helper()
	var d v1alpha1.MeshiHostDisks
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(id)}, &d); err != nil {
		return nil
	}
	return d.Spec.Decision
}

// expectLeft checks that a server that came runs its own system, that nobody asked
// it for anything else, and that its host leaves it to a person and says why.
func (g *arrivalGate) expectLeft(id int, why string) *v1alpha1.MeshiHost {
	g.t.Helper()
	h, a := g.host(id), g.arrivals[id]
	if v1alpha1.CameNew(h) || !v1alpha1.WasThereBefore(h) || v1alpha1.ArrivalLeft(h) != why {
		g.t.Errorf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), v1alpha1.ArrivalLeft(h), why)
	}
	if effects := a.srv.Effects(); len(effects) > 0 || a.srv.Armed() {
		g.t.Errorf("the server saw %q, its rescue system armed: %t", effects, a.srv.Armed())
	}
	if req := v1alpha1.MoveAsked(h); req != nil {
		g.t.Errorf("a move is asked for: %+v", req)
	}
	if dec := g.decision(id); v1alpha1.DecidedByRule(dec) {
		g.t.Errorf("the rule's decision is there still: %+v", dec)
	}
	if h.Status.Phase == v1alpha1.HostAvailable || v1alpha1.WaitsInRescue(h) {
		g.t.Errorf("it is %s, and waits: %+v", h.Status.Phase, h.Status.Waiting)
	}
	if last := h.Status.History; !slices.ContainsFunc(last, func(e v1alpha1.HistoryEntry) bool {
		return e.Type == v1alpha1.HistoryNewServer && e.Message == newLeftText+why
	}) {
		g.t.Errorf("the history does not say why: %+v", last)
	}
	return h
}

// expectWaits checks that a server that came waits in the rescue system, and may be
// erased by the rule's decision, or as nothing is on its disks.
func (g *arrivalGate) expectWaits(id int, free string) *v1alpha1.MeshiHost {
	g.t.Helper()
	h, a := g.host(id), g.arrivals[id]
	if !v1alpha1.CameNew(h) || !v1alpha1.WaitsInRescue(h) || h.Status.Phase != v1alpha1.HostAvailable {
		g.t.Fatalf("%s, arrival %+v, waiting %+v, operation %+v", h.Status.Phase, h.Status.Acquisition, h.Status.Waiting, h.Status.LastOperation)
	}
	if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Reason != free || c.Status != metav1.ConditionTrue {
		g.t.Errorf("the disks: %+v, want %s", c, free)
	}
	if got := a.srv.System(); got != installtest.SystemRescue {
		g.t.Errorf("the server runs %s", got)
	}
	// (nobody saw how the system of one ended that came there)
	clean := map[bool]string{true: "true", false: "unknown"}[len(ownMoves(h)) > 0]
	if got := cleanWord(h.Status.Waiting.Clean); got != clean {
		g.t.Errorf("the host says that its own system shut down cleanly: %s, want %s", got, clean)
	}
	return h
}

// told are the messages of the events since the last call.
func (g *arrivalGate) told() []string { return drain(g.events) }

// TestNewServer: a server that comes to the account once the list of its servers is
// closed proves that it is new, and meshi moves it into the rescue system by itself:
// its own system shuts down, and nothing resets it. It is ready for an install there,
// by the rule's decision, which covers what was found on it. The host's page, its
// history, the events and the audit log say each of that. The server that was there
// before is left alone.
func TestNewServer(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	a := g.arrives(comes)
	g.clock.Add(5 * time.Minute)
	came := g.clock.Now()
	g.told()
	g.sync()

	h := g.host(comes)
	if !v1alpha1.CameNew(h) || h.Status.Acquisition.ArrivalMessage != "" {
		t.Fatalf("arrival %+v", h.Status.Acquisition)
	}
	if state, why := v1alpha1.RescueState(h); state != v1alpha1.InRescueNotThere || why != "a new server: meshi moves it there by itself" {
		t.Errorf("the host says %s, %q", state, why)
	}
	if said := g.told(); !slices.Contains(said, "Normal NewServer "+newCameText) {
		t.Errorf("events %q", said)
	}
	if known := v1alpha1.KnownOf(g.account()); !slices.Equal(known.IDs, []string{"1", "2"}) || known.Message != "" {
		t.Errorf("the list %+v", known)
	}

	h = g.until(comes, "the request of the move", func(h *v1alpha1.MeshiHost) bool { return v1alpha1.MoveAsked(h) != nil })
	req := v1alpha1.MoveAsked(h)
	if req.RequestedBy != "meshi" || req.Reason != "new server" || len(req.Params) != 1 || req.Params[v1alpha1.ParamThen] != v1alpha1.ThenWait || req.Force {
		t.Errorf("the request %+v", req)
	}
	if state, why := v1alpha1.RescueState(h); state != v1alpha1.InRescueMoving || why != "a new server: meshi moves it there by itself, and the move waits for its turn" {
		t.Errorf("the host says %s, %q", state, why)
	}
	if h.Status.Phase == v1alpha1.HostAvailable {
		t.Error("it is Available before it waits")
	}
	dec := g.decision(comes)
	if !v1alpha1.DecidedByRule(dec) || dec.By != "meshi" || !dec.Free || dec.Expires != nil || dec.UsedBy != "" {
		t.Fatalf("the decision %+v", dec)
	}
	if read, err := hostdisks.ReadDecision(dec); err != nil || read.Way != umpdisks.WayErase || read.Allow != umpdisks.AllowListed || len(read.Check(a.srv.Disks(), nil)) > 0 {
		t.Errorf("the decision says %+v, %v", read, err)
	}

	h = g.until(comes, "the shutdown", v1alpha1.StepsActive)
	if state, why := v1alpha1.RescueState(h); state != v1alpha1.InRescueMoving || why != "a new server: meshi restarts it into the rescue system" {
		t.Errorf("the host says %s, %q", state, why)
	}
	if a.looks != 2 {
		t.Errorf("%d looks at the disks before the move began, want one with the login and one right before", a.looks)
	}
	h = g.quiets(comes)
	g.expectWaits(comes, v1alpha1.DisksFreePolicy)
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationSucceeded || op.ID != req.ID || op.Reason != "new server" || op.RequestedBy != "meshi" {
		t.Errorf("the operation %+v", op)
	}
	// (a cold start, as the fake reports the shutdown)
	if effects := a.srv.Effects(); !slices.Equal(effects, []string{"arm", "power-off", "power-on"}) {
		t.Errorf("the server saw %q", effects)
	}
	if got := operationsOf(h); !slices.Equal(got, []string{"acquire Succeeded", "acquire-rescue Succeeded"}) {
		t.Errorf("operations %q", got)
	}
	if c := v1alpha1.DisksFreeCondition(h); !strings.HasPrefix(c.Message, "free by the account's rule for new servers") {
		t.Errorf("the disks: %q", c.Message)
	}
	for event, want := range map[string]map[string]string{
		audit.OperationSucceeded: {"requestedBy": "meshi", "reason": "new server", "operationID": req.ID},
		audit.DisksDecided:       {"requestedBy": "meshi", "reason": "new server", "source": "Policy", "way": "erase", "allow": "listed", "hash": dec.Hash},
	} {
		if !slices.ContainsFunc(g.audit.Named(event), func(e audit.Event) bool {
			for k, v := range want {
				if e.Details[k] != v {
					return false
				}
			}
			return e.Actor.Name == "meshi:host-controller" && e.Target.Name == cloudHost(comes)
		}) {
			t.Errorf("no %s with %v in the audit log: %+v", event, want, g.audit.Named(event))
		}
	}

	// the days go by: it waits, whatever becomes of the setting, and is new still
	g.clock.Add(48 * time.Hour)
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
	g.sync()
	g.quiets(comes)
	if h = g.host(comes); !v1alpha1.CameNew(h) || !v1alpha1.DecidedByRule(g.decision(comes)) {
		t.Errorf("two days later: %+v", h.Status.Acquisition)
	}
	if v1alpha1.KnownOf(g.account()) != nil {
		t.Error("the list stayed as the setting was turned off")
	}

	before := g.quiets(there)
	if !v1alpha1.WasThereBefore(before) || v1alpha1.ArrivalLeft(before) != "" || len(operationsOf(before)) > 0 {
		t.Errorf("the server that was there before: %+v, %q", before.Status.Acquisition, operationsOf(before))
	}
	if first := h.Status.FirstSeen; !first.Time.Equal(came) {
		t.Errorf("first seen %v, want %v", first, came)
	}
}

// aged changes what the server's system says of its age.
func aged(change func(*inspecttest.Age)) func(*arrival, *installtest.Options) {
	return func(a *arrival, _ *installtest.Options) { change(&a.age) }
}

// byInstaller has the system be one that the ISP's installer made in the rescue system,
// half a minute before its first start.
func byInstaller(a *inspecttest.Age) {
	last := a.Started
	*a = inspecttest.Installed(a.Made.Add(-40*time.Second), a.Made.Add(-10*time.Second))
	if !last.IsZero() {
		a.Started = last // (not its first one any more)
	}
}

// TestNewServerLeft: whatever a server that comes does not prove leaves it to a
// person: it runs on, with nothing asked of the ISP that switches it, and meshi does
// not log in to it again.
func TestNewServerLeft(t *testing.T) {
	stranger, _ := serverWithCurve(t, elliptic.P256())
	for _, tc := range []struct {
		name  string
		comes func(*arrival, *installtest.Options)
		// then changes the server once it is there, before the sync that lists it.
		then func(*arrivalGate, *arrival)
		// host changes the host before its first login.
		host func(*v1alpha1.MeshiHost)
		why  string
	}{
		{name: "it was there before", comes: aged(func(a *inspecttest.Age) { a.Made = a.Made.Add(-time.Hour) }), why: leftOld},
		{name: "it runs for longer than the list is closed", comes: aged(func(a *inspecttest.Age) { a.Started = a.Made.Add(-time.Hour) }), why: leftOld},
		{name: "ump installed it", comes: aged(func(a *inspecttest.Age) { a.Ump = true }), why: "ump installed its system"},
		{name: "somebody logged in", comes: aged(func(a *inspecttest.Age) { a.Used = []string{"login"} }), why: "somebody has logged in to it"},
		{name: "its SSH service listens on a second port", comes: aged(func(a *inspecttest.Age) { a.SSHPorts = []int{222} }), why: "a service answers on its TCP port 222"},
		{name: "a service answers", comes: aged(func(a *inspecttest.Age) { a.Ports = []int{443} }), why: "a service answers on its TCP port 443"},
		{name: "its clock is wrong", comes: aged(func(a *inspecttest.Age) { a.ClockOff = -11 * time.Minute }), why: leftClockOff},
		{name: "its clock is a little off", comes: aged(func(a *inspecttest.Age) { a.ClockOff = 5 * time.Minute })},
		{name: "the ISP's installer made its system", comes: aged(byInstaller)},
		{name: "the ISP's installer made its system, with a log in memory", comes: aged(func(a *inspecttest.Age) {
			byInstaller(a)
			a.Journals, a.Journal = time.Time{}, time.Time{}
		}), why: "its log does not say who has logged in to it since it was made"},
		{name: "it says nothing of its age", comes: aged(func(a *inspecttest.Age) { a.Silent = true }), why: "its system did not say how old it is"},
		{name: "its host keys are others than it shows", comes: aged(func(a *inspecttest.Age) { a.Keys = []ssh.PublicKey{stranger} }), why: leftOtherKey},
		{name: "the key is not that of root", comes: aged(func(a *inspecttest.Age) { a.User = true }), why: "only root sees how old its system is"},
		{name: "it does not take the key", comes: func(a *arrival, _ *installtest.Options) { a.refuses = true }, why: leftKeyRefused},
		{name: "data on its disks", then: func(g *arrivalGate, a *arrival) { g.disks(a, installtest.LVMSurvey()) }, why: leftData},
		{name: "empty disks", then: func(g *arrivalGate, a *arrival) { g.disks(a, blankSurvey(freshDisks())) }, why: leftEmpty},
		{name: "bytes on its disks that nobody can read", then: func(g *arrivalGate, a *arrival) { g.disks(a, withUnknown(freshDisks())) }, why: leftCannotTell},
		{name: "it does not know what it runs from", comes: func(a *arrival, _ *installtest.Options) { a.unsure = true }, why: leftUnsure},
		{name: "one of its disks fails", comes: func(a *arrival, _ *installtest.Options) { a.fails = true }, why: leftRuledOut},
		{name: "its disks do not answer", comes: func(a *arrival, _ *installtest.Options) { a.unreadable = true }, why: leftNotRead},
		{name: "it has a login of its own", host: func(h *v1alpha1.MeshiHost) { h.Spec.Login = &v1alpha1.HostLogin{User: "root"} }, why: leftOwnLogin},
		{name: "it goes into maintenance", host: func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }, why: "its host was in maintenance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			var change []func(*arrival, *installtest.Options)
			if tc.comes != nil {
				change = append(change, tc.comes)
			}
			a := g.arrives(comes, change...)
			if tc.then != nil {
				tc.then(g, a)
			}
			g.clock.Add(5 * time.Minute)
			g.sync()
			if tc.host != nil {
				g.changeHost(comes, tc.host)
			}
			h := g.quiets(comes)
			if tc.why == "" {
				g.expectWaits(comes, v1alpha1.DisksFreePolicy)
				return
			}
			g.expectLeft(comes, tc.why)
			if moves := ownMoves(h); len(moves) > 0 {
				t.Errorf("moves of meshi's own: %q", moves)
			}
			// it stays a person's: no later sync, and no other day, has meshi log in again
			done := operationsOf(h)
			for range 4 {
				g.clock.Add(26 * time.Hour)
				g.sync()
				h = g.quiets(comes)
			}
			g.expectLeft(comes, tc.why)
			if got := slices.DeleteFunc(operationsOf(h)[len(done):], func(o string) bool { return strings.HasPrefix(o, "refresh ") }); len(got) > 0 {
				t.Errorf("later: %q", got)
			}
		})
	}
}

// withUnknown adds bytes to the second disk that nothing knows.
func withUnknown(s *umpdisks.Survey) *umpdisks.Survey {
	d := &s.Disks[1]
	s.Things = append(s.Things, umpdisks.Thing{Key: "unknown", Kind: umpdisks.KindWholeDisk, Name: d.Name, Holds: umpdisks.HoldsBytes, On: []string{d.Key}, Size: d.Size, Used: -1})
	return s
}

// decides has a person decide about a host's disks, from what the last look found.
func (g *arrivalGate) decides(id int) {
	g.t.Helper()
	g.changeDisks(id, func(d *v1alpha1.MeshiHostDisks) {
		survey, ok := hostdisks.Decode(d.Status.Survey)
		if !ok {
			g.t.Fatal("no survey to decide from")
		}
		dec, plan := hostdisks.Make(survey, umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowListed}, umpdisks.Machine{})
		if dec == nil {
			g.t.Fatalf("no decision: %+v", plan.Problems)
		}
		text, err := hostdisks.Text(dec)
		if err != nil {
			g.t.Fatal(err)
		}
		now := g.clock.Now()
		d.Spec.Decision = &v1alpha1.DiskDecision{
			Text: text, Hash: dec.Hash(), Source: v1alpha1.DecisionByPerson, By: "user:anna", At: metav1.NewTime(now), Expires: hostdisks.Expires(dec, now), Survey: d.Status.Survey.Hash,
		}
	})
}

func (g *arrivalGate) changeDisks(id int, change func(*v1alpha1.MeshiHostDisks)) {
	g.t.Helper()
	var d v1alpha1.MeshiHostDisks
	if err := g.c.Get(context.Background(), types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(id)}, &d); err != nil {
		g.t.Fatal(err)
	}
	change(&d)
	if err := g.c.Update(context.Background(), &d); err != nil {
		g.t.Fatal(err)
	}
}

// others are further hosts of the account whose servers are being moved.
func (g *arrivalGate) others(ids ...int) {
	g.t.Helper()
	for _, id := range ids {
		h := &v1alpha1.MeshiHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: cloudHost(id)},
			Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "cloud-main"}, ServerID: strconv.Itoa(id)},
		}
		g.create(h)
		g.setHost(id, func(h *v1alpha1.MeshiHost) {
			moves(v1alpha1.OperationRunning, g.clock.Now(), false)(h)
			h.Status.LastOperation.Step = v1alpha1.StepEnterRescue
		})
	}
}

// ended has the moves of the others end.
func (g *arrivalGate) ended(ids ...int) {
	g.t.Helper()
	for _, id := range ids {
		g.setHost(id, func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation.State, h.Status.LastOperation.Step = v1alpha1.OperationSucceeded, ""
		})
	}
}

// withdraw takes the request away that a host has, as a person who cancels does.
func (g *arrivalGate) withdraw(id int) {
	g.t.Helper()
	g.changeHost(id, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
}

// arrivalTakings are what somebody can do with a new server, or its account, before
// meshi has moved it: it is theirs then, for good.
var arrivalTakings = []struct {
	name     string
	do, undo func(*arrivalGate)
	why      string
	// asked: only once the rule decided, and moves only where a move is asked for, or
	// under way. looked: only once meshi has looked at the server's disks.
	asked, moves, looked bool
}{
	{name: "somebody leaves it alone", do: func(g *arrivalGate) {
		g.changeHost(comes, func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", Note: "runs the old shop"}
		})
	}, undo: func(g *arrivalGate) { g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil }) }, why: "bob had left it alone"},
	{name: "a cluster claims it", do: func(g *arrivalGate) {
		g.changeHost(comes, func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
		})
	}, undo: func(g *arrivalGate) { g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = nil }) }, why: "its host was claimed by MeshiMachine clusters/worker-1"},
	{name: "it goes into maintenance", do: func(g *arrivalGate) {
		g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
	}, undo: func(g *arrivalGate) { g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false }) }, why: "its host was in maintenance"},
	{name: "its host is archived", do: func(g *arrivalGate) {
		g.changeHost(comes, func(h *v1alpha1.MeshiHost) {
			h.Spec.Archive = &v1alpha1.HostArchive{ArchivedBy: "user:bob", ArchivedAt: metav1.NewTime(g.clock.Now())}
		})
	}, undo: func(g *arrivalGate) { g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Archive = nil }) }, why: "archived"},
	{name: "it gets a login of its own", do: func(g *arrivalGate) {
		g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Login = &v1alpha1.HostLogin{User: "root"} })
	}, undo: func(g *arrivalGate) { g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Login = nil }) }, why: leftOwnLogin},
	{name: "the account is paused", do: func(g *arrivalGate) {
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
	}, undo: func(g *arrivalGate) { g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false }) }, why: "the account was paused"},
	{name: "the setting is turned off", do: func(g *arrivalGate) {
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(false) })
	}, undo: func(g *arrivalGate) {
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
	}, why: leftOffAgain},
	{name: "the rescue system is required no more", do: func(g *arrivalGate) {
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = requires(false) })
	}, undo: func(g *arrivalGate) {
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = takesNewServers(true) })
	}, why: "the account did not have its servers wait in the rescue system"},
	{name: "a person decides about its disks", do: func(g *arrivalGate) { g.decides(comes) }, undo: func(*arrivalGate) {}, why: "anna decided about its disks", looked: true},
	{name: "a person takes the rule's decision back", do: func(g *arrivalGate) {
		g.changeDisks(comes, func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = nil })
	}, undo: func(*arrivalGate) {}, why: "", asked: true},
	{name: "a person cancels the move", do: func(g *arrivalGate) { g.withdraw(comes) }, undo: func(*arrivalGate) {}, why: "", asked: true, moves: true},
}

// TestNewServerTaken: somebody takes a new server, or its account, out of meshi's
// hands, at each moment until it starts into the rescue system. It runs its own system
// on, or again where that was shut down already, is a person's from then on, and stays
// that once everything is as it was before.
func TestNewServerTaken(t *testing.T) {
	const (
		sees     = "before meshi logs in"
		proved   = "once it proved that it is new"
		decided  = "once the rule decided"
		waits    = "while the move waits"
		begins   = "as the move begins"
		press    = "right before the shutdown"
		pressed_ = "as it shuts down"
	)
	for _, when := range []string{sees, proved, decided, waits, begins, press, pressed_} {
		for _, tc := range arrivalTakings {
			if tc.looked && when == sees || tc.asked && (when == sees || when == proved) || tc.moves && when == decided {
				continue
			}
			t.Run(tc.name+" "+when, func(t *testing.T) {
				t.Parallel()
				g := newArrivals(t)
				a := g.arrives(comes)
				if when == waits {
					g.others(11, 12, 13)
				}
				g.sync()
				var effects []string
				pressed := func(h *v1alpha1.MeshiHost) bool {
					sh := recordOf(h).Shut
					return sh != nil && sh.PressedAt != nil
				}
				switch when {
				case sees:
					g.until(comes, "its details", func(h *v1alpha1.MeshiHost) bool { return h.Status.DetailsUpdated != nil })
				case proved:
					g.until(comes, "its acquisition", func(h *v1alpha1.MeshiHost) bool { return acquiredReason(h) == v1alpha1.AcquiredAcquired })
				case decided:
					// (the host does not say so yet)
					g.until(comes, "the rule's decision", func(*v1alpha1.MeshiHost) bool { return g.decision(comes) != nil })
				case waits:
					g.until(comes, "the move that waits", func(h *v1alpha1.MeshiHost) bool {
						return h.Status.LastOperation != nil && h.Status.LastOperation.Action == v1alpha1.ActionAcquireRescue && h.Status.LastOperation.State == v1alpha1.OperationPending
					})
				case begins:
					a.atLook = func(n int) {
						if n == 2 {
							tc.do(g)
						}
					}
					g.until(comes, "the look before the move", func(*v1alpha1.MeshiHost) bool { return a.looks > 1 })
				case press:
					g.until(comes, "the shutdown", func(h *v1alpha1.MeshiHost) bool {
						return h.Status.LastOperation != nil && h.Status.LastOperation.Step == v1alpha1.StepShutDown && !pressed(h)
					})
				case pressed_:
					g.until(comes, "the request to shut down", pressed)
					effects = []string{"arm", "power-off"}
				}
				if when != begins {
					tc.do(g)
				}
				h := g.quiets(comes)
				if len(effects) > 0 {
					if got := a.srv.Effects(); !slices.Equal(got[:2], effects) || got[len(got)-1] != "power-on" || slices.Contains(got, "reset") {
						t.Errorf("the server saw %q", got)
					}
				} else if got := a.srv.Effects(); slices.ContainsFunc(got, func(e string) bool { return when != press || e != "arm" && e != "disarm" }) {
					t.Errorf("the server saw %q", got)
				}
				expectOwnSystem(t, a)
				// (a move that began, and that something other than the host ended, is named so)
				if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left == "" || !strings.Contains(left, tc.why) && (left != leftMoveFailed || when != press && when != pressed_) {
					t.Errorf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), v1alpha1.ArrivalLeft(h), tc.why)
				}
				if op := h.Status.LastOperation; op.Action == v1alpha1.ActionAcquireRescue && (op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.why)) {
					t.Errorf("the move ended %s: %q", op.State, op.Message)
				}
				if v1alpha1.DecidedByRule(g.decision(comes)) {
					t.Errorf("the rule's decision is there still")
				}
				moved := len(ownMoves(h))
				tc.undo(g)
				if when == waits {
					g.ended(11, 12, 13)
				}
				for range 3 {
					h = g.quiets(comes)
					g.clock.Add(3 * time.Hour)
				}
				if v1alpha1.CameNew(h) || v1alpha1.MoveAsked(h) != nil || len(ownMoves(h)) != moved {
					t.Errorf("later: new %t, asked for %+v, moves %q", v1alpha1.CameNew(h), v1alpha1.MoveAsked(h), ownMoves(h))
				}
				expectOwnSystem(t, a)
			})
		}
	}
}

// TestNewServerTakenAsTheRuleDecides: somebody takes a new server right before one of
// meshi's looks past the cache at its host, up to the one right before the account's rule
// decides about its disks. That decision, which has others erase them, is never written.
func TestNewServerTakenAsTheRuleDecides(t *testing.T) {
	undecided := func(g *arrivalGate) bool { return len(g.audit.Named(audit.DisksDecided)) == 0 }
	looks, alone := 0, newArrivals(t)
	alone.arrives(comes)
	alone.pausedAtLook(func(n int) {
		if undecided(alone) {
			looks = n
		}
	})
	alone.sync()
	alone.quiets(comes)
	alone.expectWaits(comes, v1alpha1.DisksFreePolicy)
	if looks == 0 || undecided(alone) {
		t.Fatalf("%d looks before the rule decided", looks)
	}
	tested := 0
	for _, tc := range arrivalTakings {
		if !slices.Contains([]string{"somebody leaves it alone", "a cluster claims it", "it goes into maintenance", "its host is archived"}, tc.name) {
			continue // (what the host does not say, or what is not there yet)
		}
		tested++
		for n := 1; n <= looks; n++ {
			t.Run(fmt.Sprintf("%s before look %d", tc.name, n), func(t *testing.T) {
				t.Parallel()
				g, taken := newArrivals(t), false
				g.arrives(comes)
				g.pausedAtLook(func(at int) {
					if at == n {
						taken = true
						tc.do(g)
					}
				})
				g.sync()
				h := g.quiets(comes)
				if left := v1alpha1.ArrivalLeft(h); !taken || v1alpha1.CameNew(h) || !strings.Contains(left, tc.why) {
					t.Errorf("taken: %t, new: %t, left as %q, want %q", taken, v1alpha1.CameNew(h), left, tc.why)
				}
				if got := g.audit.Named(audit.DisksDecided); len(got) > 0 || g.decision(comes) != nil {
					t.Errorf("the rule decided all the same: %+v, now %+v", got, g.decision(comes))
				}
				if got := ownMoves(h); len(got) > 0 || len(g.arrivals[comes].srv.Effects()) > 0 {
					t.Errorf("moves %q, the server saw %q", got, g.arrivals[comes].srv.Effects())
				}
				expectOwnSystem(t, g.arrivals[comes])
			})
		}
	}
	if tested != 4 {
		t.Errorf("%d ways to take it, want 4", tested)
	}
}

// expectOwnSystem checks that a server runs the system on its disks, or starts it, and
// that its rescue system is not armed.
func expectOwnSystem(t *testing.T, a *arrival) {
	t.Helper()
	for end := time.Now().Add(waitTimeout); a.srv.System() == installtest.SystemBooting && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if got := a.srv.System(); got != installtest.SystemRunning || a.srv.Armed() {
		t.Errorf("the server runs %s, its rescue system armed: %t", got, a.srv.Armed())
	}
}

// fails has the ISP refuse to arm the rescue system of a server.
func (g *arrivalGate) fails(id int, times int) {
	g.cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: fmt.Sprintf("/servers/%d/actions/enable_rescue", id), Status: http.StatusInternalServerError, Code: "server_error", Times: times})
}

// TestNewServerMoveFails: the move of a new server that does not go through has the
// server run its fresh system on, or again, and meshi does not try that server again.
// The account's next new server waits for an hour, wherever meshi restarts in between.
func TestNewServerMoveFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		// fail has the move of the server fail.
		fail    func(*arrivalGate, *arrival)
		effects []string
		// says is what the operation says.
		says string
	}{
		{
			name: "the ISP does not arm the rescue system", fail: func(g *arrivalGate, _ *arrival) { g.fails(comes, 50) },
			says: "arm-rescue of acquire-rescue failed",
		},
		{
			name: "its system does not shut down", fail: func(g *arrivalGate, a *arrival) {
				if err := g.cloud.IgnoreButton(comes, true); err != nil {
					g.t.Fatal(err)
				}
			}, effects: []string{"arm", "disarm"}, says: "still ran 15 minutes later",
		},
		{
			name: "its disks start and not the rescue system", fail: func(g *arrivalGate, a *arrival) {
				a.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = true })
			}, effects: []string{"arm", "power-off", "power-on", "disarm"}, says: "started from its own disks again",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.arrives(comes)
			g.sync()
			tc.fail(g, a)
			h := g.until(comes, "the end of the move", func(h *v1alpha1.MeshiHost) bool { return len(ownMoves(h)) > 0 })
			failed := g.clock.Now()
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.says) || v1alpha1.ArrivalLeft(h) != leftMoveFailed {
				t.Errorf("left as %q, and the operation: %q", v1alpha1.ArrivalLeft(h), op.Message)
			}
			if got := a.srv.Effects(); !slices.Equal(got, tc.effects) {
				t.Errorf("the server saw %q, want %q", got, tc.effects)
			}
			a.srv.Configure(func(o *installtest.Options) { o.ShutdownTime, o.RescueDoesNotStart = 0, false })
			_ = g.cloud.IgnoreButton(comes, false)
			g.cloud.ClearFailures()

			b := g.arrives(next)
			g.sync()
			h = g.until(next, "the move that waits", func(h *v1alpha1.MeshiHost) bool {
				op := h.Status.LastOperation
				return op != nil && op.Action == v1alpha1.ActionAcquireRescue
			})
			if want := newPauseText(failed.Add(newPause)); !strings.HasSuffix(h.Status.LastOperation.Message, want) || h.Status.LastOperation.StartedAt != nil {
				t.Errorf("the next one says %q, want %q", h.Status.LastOperation.Message, want)
			}
			if len(b.srv.Effects()) > 0 || g.clock.Now().Sub(failed) > newPause {
				t.Fatalf("the next one saw %q after %s", b.srv.Effects(), g.clock.Now().Sub(failed))
			}
			g.quiets(next)
			g.expectWaits(next, v1alpha1.DisksFreePolicy)
			if at := g.host(next).Status.LastOperation.StartedAt; at.Sub(failed) < newPause {
				t.Errorf("the next one began %s after the failure", at.Sub(failed))
			}

			g.clock.Add(24 * time.Hour)
			if h = g.quiets(comes); len(ownMoves(h)) != 1 || v1alpha1.CameNew(h) || v1alpha1.DecidedByRule(g.decision(comes)) {
				t.Errorf("the first one a day later: %+v, moves %q", h.Status.Acquisition, ownMoves(h))
			}
			// a person can move it there still
			g.ask(comes, v1alpha1.ActionAcquireRescue, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait})
			if h = g.quiets(comes); !v1alpha1.WaitsInRescue(h) || v1alpha1.CameNew(h) {
				t.Errorf("a person's move: %+v, %+v", h.Status.LastOperation, h.Status.Waiting)
			}
		})
	}
}

// TestNewServerNeverReset: nothing has meshi reset a new server by itself, whatever
// its host or its disks say.
func TestNewServerNeverReset(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	a := g.arrives(comes)
	g.sync()
	if err := g.cloud.IgnoreButton(comes, true); err != nil {
		t.Fatal(err)
	}
	g.quiets(comes)
	if got := a.srv.Effects(); !slices.Equal(got, []string{"arm", "disarm"}) {
		t.Errorf("the server saw %q", got)
	}
	expectOwnSystem(t, a)
}

// TestNewServersInLine: new servers are moved one at a time, behind whatever people
// ask for.
func TestNewServersInLine(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	a, b := g.arrives(comes), g.arrives(next)
	p := g.arrives(4, func(a *arrival, _ *installtest.Options) { a.age.Used = []string{"login"} })
	g.sync()
	asked := func(h *v1alpha1.MeshiHost) bool {
		return v1alpha1.MoveAsked(h) != nil && h.Status.LastOperation != nil && h.Status.LastOperation.Action == v1alpha1.ActionAcquireRescue
	}
	g.others(11, 12, 13)
	g.until(comes, "the first move", asked)
	g.until(next, "the second move", asked)
	g.quiets(4)
	g.ask(4, v1alpha1.ActionAcquireRescue, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait})
	g.once(4)
	line := v1alpha1.MovesInLine(g.hostList(), gateNamespace, "cloud-main")
	var stand []string
	for _, h := range line {
		stand = append(stand, h.Name)
	}
	if !slices.Equal(stand, []string{cloudHost(4), cloudHost(comes), cloudHost(next)}) {
		t.Fatalf("the line: %v", stand)
	}
	g.ended(11, 12, 13)
	g.once(next)
	if op := g.host(next).Status.LastOperation; op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "at a time by itself") {
		t.Errorf("the second one: %+v", op)
	}
	g.quiets(4)
	g.quiets(comes)
	g.expectWaits(comes, v1alpha1.DisksFreePolicy)
	g.quiets(next)
	g.expectWaits(next, v1alpha1.DisksFreePolicy)
	first, second, person := g.host(comes).Status.LastOperation, g.host(next).Status.LastOperation, g.host(4).Status.LastOperation
	if second.StartedAt.Before(first.FinishedAt) || first.StartedAt.Before(person.StartedAt) {
		t.Errorf("the person's from %s, the first from %s to %s, the second from %s", person.StartedAt, first.StartedAt, first.FinishedAt, second.StartedAt)
	}
	for _, a := range []*arrival{a, b, p} {
		if got := a.srv.System(); got != installtest.SystemRescue {
			t.Errorf("server %d runs %s", a.id, got)
		}
	}
}

func (g *arrivalGate) hostList() []v1alpha1.MeshiHost {
	g.t.Helper()
	var list v1alpha1.MeshiHostList
	if err := g.c.List(context.Background(), &list); err != nil {
		g.t.Fatal(err)
	}
	return list.Items
}

// restart has another meshi go on, which knows only what the store says.
func (g *arrivalGate) restart() {
	g.t.Helper()
	o := g.hosts.Options
	o.returns, o.newcomers, o.moves, o.queue, o.loads, o.cleanups, o.asides = nil, nil, nil, nil, nil, nil, nil
	o = o.withDefaults(nil)
	g.accounts = &AccountReconciler{Client: g.cached, APIReader: g.c, Scheme: g.accounts.Scheme, Recorder: g.events, Options: o}
	g.hosts = &HostReconciler{Client: g.cached, APIReader: g.c, Scheme: g.hosts.Scheme, Recorder: g.events, Options: o}
}

// TestNewServerMeshiRestarts: another meshi goes on with the store of this one: after a
// restart, an update, or a backup that was put back. It has not seen the server come,
// and does not know what became of it since: it leaves it to a person, unless it is
// down for the rescue system, or there, already.
func TestNewServerMeshiRestarts(t *testing.T) {
	op := func(h *v1alpha1.MeshiHost) *v1alpha1.OperationStatus {
		if h.Status.LastOperation == nil {
			return &v1alpha1.OperationStatus{}
		}
		return h.Status.LastOperation
	}
	for _, tc := range []struct {
		name string
		at   func(*v1alpha1.MeshiHost) bool
		// waits: it ends in the rescue system.
		waits bool
	}{
		{name: "before the first look at it", at: func(*v1alpha1.MeshiHost) bool { return true }},
		{name: "once it proved that it is new", at: func(h *v1alpha1.MeshiHost) bool { return acquiredReason(h) == v1alpha1.AcquiredAcquired }},
		{name: "once the move is asked for", at: func(h *v1alpha1.MeshiHost) bool { return v1alpha1.MoveAsked(h) != nil }},
		{name: "as the move arms the rescue system", at: func(h *v1alpha1.MeshiHost) bool { return op(h).Step == v1alpha1.StepArmRescue }},
		{name: "right before the shutdown", at: func(h *v1alpha1.MeshiHost) bool { return op(h).Step == v1alpha1.StepShutDown }},
		{name: "as it shuts down", waits: true, at: func(h *v1alpha1.MeshiHost) bool { sh := recordOf(h).Shut; return sh != nil && sh.PressedAt != nil }},
		{name: "as it starts into the rescue system", waits: true, at: func(h *v1alpha1.MeshiHost) bool { return op(h).Step == v1alpha1.StepEnterRescue }},
		{name: "while it is read there", waits: true, at: func(h *v1alpha1.MeshiHost) bool { return op(h).Step == v1alpha1.StepCollect }},
		{name: "while it waits there", waits: true, at: v1alpha1.WaitsInRescue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.arrives(comes)
			g.sync()
			g.until(comes, tc.name, tc.at)
			// (one that lost the lead, where there are several: its database lost nothing)
			g.hosts.Options.Lead = &fakeLead{since: g.clock.Now()}
			g.restart()
			g.sync()
			h := g.quiets(comes)
			if tc.waits {
				g.expectWaits(comes, v1alpha1.DisksFreePolicy)
				return
			}
			if left := v1alpha1.ArrivalLeft(h); left != leftAnew && left != leftMoveFailed || v1alpha1.CameNew(h) || h.Status.Waiting != nil {
				t.Errorf("new %t, left as %q, waiting %+v", v1alpha1.CameNew(h), left, h.Status.Waiting)
			}
			if got := a.srv.Effects(); slices.ContainsFunc(got, func(e string) bool { return e != "arm" && e != "disarm" }) {
				t.Errorf("the server saw %q", got)
			}
			expectOwnSystem(t, a)
			// and the account's next one is new again, once meshi listed the account
			g.clock.Add(newPause)
			b := g.arrives(next)
			g.sync()
			g.quiets(next)
			g.expectWaits(next, v1alpha1.DisksFreePolicy)
			if b.srv.Count("reset") > 0 {
				t.Errorf("the next one saw %q", b.srv.Effects())
			}
		})
	}
}

// handedOver has a server run the ISP's rescue system as it comes, with the account's
// key and nothing on its disks.
func (g *arrivalGate) handedOver(id int, change ...func(*arrival, *installtest.Options)) *arrival {
	g.t.Helper()
	a := g.arrives(id, change...)
	g.disks(a, blankSurvey(freshDisks()))
	if _, err := a.srv.Arm([]string{string(ssh.MarshalAuthorizedKey(g.key))}); err != nil {
		g.t.Fatal(err)
	}
	a.srv.Reset()
	for end := time.Now().Add(waitTimeout); a.srv.System() != installtest.SystemRescue; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			g.t.Fatalf("the server runs %s", a.srv.System())
		}
	}
	a.rescueAge = inspecttest.RescueSystem(g.clock.Now().Add(-time.Minute))
	return a
}

// TestNewServerHandedOver: a server that is ordered without a system comes in the ISP's
// rescue system. One with nothing on its disks is ready there at once: nothing restarts
// it, password logins go off, and its host key is the one that meshi knows it by.
// Anything on its disks, or a sign of somebody who works there, leaves it to a person.
func TestNewServerHandedOver(t *testing.T) {
	for _, tc := range []struct {
		name  string
		comes func(*arrival, *installtest.Options)
		then  func(*arrivalGate, *arrival)
		why   string
	}{
		{name: "with nothing on its disks"},
		{name: "with a system on its disks", then: func(g *arrivalGate, a *arrival) { g.disks(a, freshDisks()) }, why: leftRescueFull},
		{name: "with data on its disks", then: func(g *arrivalGate, a *arrival) { g.disks(a, installtest.LVMSurvey()) }, why: leftRescueFull},
		{name: "somebody is logged in", then: func(_ *arrivalGate, a *arrival) { a.rescueAge.Used = []string{"login"} }, why: "somebody has logged in to it"},
		{name: "a tool works there", then: func(g *arrivalGate, a *arrival) { a.rescueLog.Login(g.clock.Now(), "198.51.100.7 50122") }, why: leftLogins},
		{name: "a service answers there", then: func(_ *arrivalGate, a *arrival) { a.rescueAge.Ports = []int{8080} }, why: "a service answers on its TCP port 8080"},
		{name: "its log begins later than it", then: func(g *arrivalGate, a *arrival) {
			a.rescueAge.Started, a.rescueAge.LogFrom = g.clock.Now().Add(-time.Hour), g.clock.Now()
		}, why: leftNoLog},
		{name: "it says nothing", then: func(_ *arrivalGate, a *arrival) { a.rescueAge.Silent = true }, why: "its system did not say whether anybody uses it"},
		{name: "password logins stay on", comes: func(a *arrival, _ *installtest.Options) { a.staysOpen = true }, why: "it waits in the ISP's rescue system, and password logins could not be turned off there: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			var change []func(*arrival, *installtest.Options)
			if tc.comes != nil {
				change = append(change, tc.comes)
			}
			a := g.handedOver(comes, change...)
			if tc.then != nil {
				tc.then(g, a)
			}
			effects := a.srv.Effects()
			g.sync()
			h := g.quiets(comes)
			if got := a.srv.Effects(); !slices.Equal(got, effects) || a.srv.System() != installtest.SystemRescue {
				t.Errorf("the server runs %s, and saw %q, before %q", a.srv.System(), got, effects)
			}
			if moves := ownMoves(h); len(moves) > 0 {
				t.Errorf("moves %q", moves)
			}
			if tc.why != "" {
				if left := v1alpha1.ArrivalLeft(h); !strings.HasPrefix(left, tc.why) || h.Status.Waiting != nil || h.Status.Phase == v1alpha1.HostAvailable || g.decision(comes) != nil {
					t.Errorf("%s, left as %q, waiting %+v, decision %+v", h.Status.Phase, left, h.Status.Waiting, g.decision(comes))
				}
				return
			}
			g.expectWaits(comes, v1alpha1.DisksFreeBlank)
			w := h.Status.Waiting
			if w.By != "meshi" || w.Message != "ready in the rescue system" || w.Address != a.srv.Address() || w.Key == "" || w.ReadyAt == nil ||
				!slices.ContainsFunc(a.srv.HostKeys(installtest.SystemRescue), func(key ssh.PublicKey) bool { return w.HostKey == hostKeyLine(key) }) {
				t.Errorf("waiting %+v", w)
			}
			if a.closed != 1 || g.decision(comes) != nil {
				t.Errorf("password logins turned off %d times, decision %+v", a.closed, g.decision(comes))
			}
			if op := h.Status.LastOperation; op.Action != v1alpha1.ActionAcquire || !strings.HasSuffix(op.Message, "it waits in the ISP's rescue system already, and its disks are empty: it is ready there") || h.Status.Acquisition.Via != v1alpha1.AcquiredViaRescue {
				t.Errorf("the operation %+v", op)
			}
			if in := h.Status.Inspection; in != nil && in.HostKey != "" {
				t.Errorf("the host key of the rescue system is kept as the server's own: %+v", in)
			}
		})
	}
}

// changedSince are what may become of a new server between the login that proved that it
// is new and its turn for the move.
var changedSince = []struct {
	name string
	do   func(*arrivalGate, *arrival)
	why  string
}{
	{"somebody logs in", func(_ *arrivalGate, a *arrival) { a.age.Used = []string{"login"} }, "somebody has logged in to it"},
	{"a tool logs in, without a terminal", func(g *arrivalGate, a *arrival) { a.log.Login(g.clock.Now(), "198.51.100.7 50122") }, leftLogins},
	{"somebody starts a service", func(_ *arrivalGate, a *arrival) { a.age.Ports = []int{5432} }, "a service answers on its TCP port 5432"},
	{"somebody puts data on it", func(g *arrivalGate, a *arrival) { g.disks(a, installtest.LVMSurvey()) }, "a look found what a fresh system does not have: "},
	{"somebody adds a volume", func(g *arrivalGate, a *arrival) {
		s := a.srv.Disks()
		d := &s.Disks[1]
		d.Word = ""
		s.Things = append(s.Things, umpdisks.Thing{Key: "new", Kind: umpdisks.KindWholeDisk, Name: d.Name, Holds: "ext4", On: []string{d.Key}, Size: d.Size, Used: 5 << 30,
			Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "245cb61a-d33c-4314-92c9-dd406ec640c9"}}})
		g.disks(a, s)
	}, "a look found what a fresh system does not have: "},
	{"it shows another host key", func(g *arrivalGate, a *arrival) { _, a.instead = serverWithCurve(g.t, elliptic.P256()) }, leftHostKey},
	{"somebody rebuilds it", func(g *arrivalGate, a *arrival) { a.age.Keys = []ssh.PublicKey{otherKey(g.t)} }, leftOtherKey},
	{"another account gets the same server", func(g *arrivalGate, _ *arrival) {
		g.create(&v1alpha1.MeshiHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: "another-team", Name: "theirs-2"},
			Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "theirs"}, ServerID: "2"},
		})
	}, leftTwin},
	{"it is switched off", func(_ *arrivalGate, a *arrival) { a.srv.PowerOff() }, ""},
}

func otherKey(t *testing.T) ssh.PublicKey {
	key, _ := serverWithCurve(t, elliptic.P256())
	return key
}

// TestNewServerChanged: while the move of a new server waits, somebody uses the server.
// meshi logs in once more right before the move, and leaves it to them.
func TestNewServerChanged(t *testing.T) {
	for _, tc := range changedSince {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.arrives(comes)
			g.others(11, 12, 13)
			g.sync()
			g.until(comes, "the move that waits", waitsForTurn)
			tc.do(g, a)
			g.ended(11, 12, 13)
			h := g.quiets(comes)
			if got := a.srv.Effects(); slices.ContainsFunc(got, func(e string) bool { return e != "power-off" }) || len(ownMoves(h)) != 1 || ownMoves(h)[0] != "Failed" {
				t.Errorf("the server saw %q, moves %q", got, ownMoves(h))
			}
			if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left == "" || !strings.HasPrefix(left, tc.why) {
				t.Errorf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), left, tc.why)
			}
			if v1alpha1.DecidedByRule(g.decision(comes)) || v1alpha1.WaitsInRescue(h) {
				t.Errorf("the rule's decision is there still, or it waits: %+v", h.Status.Waiting)
			}
			// it ended before it began: the next new server need not wait
			g.arrives(next)
			g.sync()
			from := g.clock.Now()
			g.until(next, "its place in the rescue system", v1alpha1.WaitsInRescue)
			if took := g.clock.Now().Sub(from); took >= newPause {
				t.Errorf("the next one took %s", took)
			}
		})
	}
}

// atStep says whether a host's move is at that step.
func atStep(step string) func(*v1alpha1.MeshiHost) bool {
	return func(h *v1alpha1.MeshiHost) bool {
		op := h.Status.LastOperation
		return op != nil && op.Action == v1alpha1.ActionAcquireRescue && op.State == v1alpha1.OperationRunning && op.Step == step
	}
}

// onlyArms says whether the ISP's rescue system was armed and disarmed, and nothing was
// done to the server.
func onlyArms(effects []string) bool {
	return !slices.ContainsFunc(effects, func(e string) bool { return e != "arm" && e != "disarm" })
}

// TestNewServerUsedMeanwhile: the ISP refuses a request of the move for its limit, once
// or for the better part of an hour, and somebody begins to use the server meanwhile.
// meshi makes sure of it once more right before the shutdown, and leaves it to them. One
// that nobody uses is moved in the end.
func TestNewServerUsedMeanwhile(t *testing.T) {
	const server = "/servers/2"
	type use = struct {
		name string
		do   func(*arrivalGate, *arrival)
		why  string
	}
	nobody := use{name: "nobody uses it", do: func(*arrivalGate, *arrival) {}}
	for _, at := range []struct{ step, path string }{
		{v1alpha1.StepArmRescue, server + "/actions/enable_rescue"},
		{v1alpha1.StepShutDown, server},
		{v1alpha1.StepArmRescue, server + "/actions/shutdown"},
	} {
		for times, uses := range map[int][]use{1: {nobody, changedSince[1]}, 3: append([]use{nobody}, changedSince...), 9: {nobody, changedSince[1]}} {
			for _, tc := range uses {
				t.Run(fmt.Sprintf("%s, %d times refused %s", tc.name, times, at.path), func(t *testing.T) {
					t.Parallel()
					g := newArrivals(t)
					a := g.arrives(comes)
					g.sync()
					g.until(comes, at.step, atStep(at.step))
					g.cloud.RateLimit(at.path, times)
					g.until(comes, "the first refusal", func(h *v1alpha1.MeshiHost) bool {
						return strings.Contains(h.Status.LastOperation.Progress, "rate limit")
					})
					before := a.srv.Count("power-off")
					tc.do(g, a)
					if tc.why == "" {
						before = a.srv.Count("power-off") // (switched off by somebody)
					}
					h := g.quiets(comes)
					if tc.name == nobody.name {
						g.expectWaits(comes, v1alpha1.DisksFreePolicy)
						return
					}
					if got := a.srv.Effects(); a.srv.Count("power-off") != before || slices.Contains(got, "reset") || a.srv.Armed() {
						t.Errorf("the server saw %q, its rescue system armed: %t", got, a.srv.Armed())
					}
					left := v1alpha1.ArrivalLeft(h)
					if moves := ownMoves(h); v1alpha1.CameNew(h) || !strings.HasPrefix(left, tc.why) && left != leftMoveFailed || !slices.Equal(moves, []string{"Failed"}) {
						t.Errorf("new: %t, left as %q, want %q, moves %q: %s", v1alpha1.CameNew(h), left, tc.why, moves, h.Status.LastOperation.Message)
					}
					if v1alpha1.DecidedByRule(g.decision(comes)) || h.Status.Waiting != nil {
						t.Errorf("the rule's decision is there still, or it waits: %+v", h.Status.Waiting)
					}
				})
			}
		}
	}
}

// TestNewServerPressWaits: other requests of the account keep the one to shut down waiting
// after a new server has proved that nobody uses it, and somebody begins to use it then.
// meshi asks the server again before the request goes out: also for the move back of one
// that restarted.
func TestNewServerPressWaits(t *testing.T) {
	uses := append(slices.Clone(changedSince[:3]), changedSince[0])
	uses[3].name, uses[3].do, uses[3].why = "nobody uses it", func(*arrivalGate, *arrival) {}, ""
	for _, back := range []bool{false, true} {
		for _, tc := range uses {
			t.Run(fmt.Sprintf("%s, a move back: %t", tc.name, back), func(t *testing.T) {
				t.Parallel()
				g := newArrivals(t)
				a := g.arrives(comes)
				g.sync()
				if back {
					g.quiets(comes)
					g.expectWaits(comes, v1alpha1.DisksFreePolicy)
					l := g.loop()
					l.due(t)
					a.srv.Reset()
					expectOwnSystem(t, a)
					a.age.Started = g.clock.Now()
					g.clock.Add(waitingEvery)
					l.due(t)
				}
				g.until(comes, "the shutdown", atStep(v1alpha1.StepShutDown))
				isp, err := g.hosts.Options.Cache.Get(t.Context(), g.account())
				if err != nil {
					t.Fatal(err)
				}
				pressed, before, waited := a.srv.Count("power-off"), 0, make(chan error, 1)
				a.atAge = func() {
					a.atAge = nil
					held, free := make(chan struct{}), make(chan struct{})
					for range ispclient.DefaultConcurrency {
						go func() {
							_ = isp.Do(context.Background(), func(context.Context) error { held <- struct{}{}; <-free; return nil })
						}()
					}
					for range ispclient.DefaultConcurrency {
						<-held
					}
					go func() {
						defer close(free)
						// (the record says so right before the request goes out)
						for end := time.Now().Add(waitTimeout); !strings.HasPrefix(g.host(comes).Status.LastOperation.Progress, "asking the server's system to shut down"); time.Sleep(5 * time.Millisecond) {
							if time.Now().After(end) {
								waited <- errors.New("no request to shut down waits")
								return
							}
						}
						before = a.srv.Count("power-off")
						g.clock.Add(proofHolds + time.Second)
						tc.do(g, a)
						waited <- nil
					}()
				}
				g.once(comes)
				if err := <-waited; err != nil || before != pressed {
					t.Fatalf("%v; %d requests to shut down before that, and %d as it waited", err, pressed, before)
				}
				if got := a.srv.Count("power-off"); got != pressed {
					t.Errorf("the request to shut down went out %s after the server had proved that nobody uses it", proofHolds+time.Second)
				}
				h := g.quiets(comes)
				if tc.why == "" {
					g.expectWaits(comes, v1alpha1.DisksFreePolicy)
					return
				}
				if left := v1alpha1.ArrivalLeft(h); a.srv.Count("power-off") != pressed || v1alpha1.CameNew(h) || left != tc.why {
					t.Errorf("new: %t, left as %q, want %q, and the server saw %q", v1alpha1.CameNew(h), left, tc.why, a.srv.Effects())
				}
				expectOwnSystem(t, a)
			})
		}
	}
}

// TestNewServerProofGrowsOld: meshi sleeps after a new server has proved for the last time
// that nobody uses it, before the request to shut down goes out: as the answer has come,
// before a look at the store, or before a write. Somebody logs in to the server meanwhile.
// Whatever meshi slept through, it asks the server again, also before a move back.
func TestNewServerProofGrowsOld(t *testing.T) {
	for _, way := range newServerWays[:2] {
		t.Run(way.name, func(t *testing.T) {
			// run has meshi sleep for d at the moment n since the question q how old the
			// system is, and says how many there were before the server was asked to shut
			// down.
			run := func(t *testing.T, q, n int, d time.Duration) (g *arrivalGate, questions, moments int) {
				g = way.starts(t)
				a := g.arrivals[comes]
				var mu sync.Mutex
				pressed, slept := a.srv.Count("power-off"), false
				a.atAge = func() {
					mu.Lock()
					defer mu.Unlock()
					if a.srv.Count("power-off") == pressed {
						questions, moments = questions+1, 0
					}
				}
				moment := func() {
					mu.Lock()
					defer mu.Unlock()
					if slept || questions == 0 || a.srv.Count("power-off") > pressed {
						return
					}
					if moments++; questions == q && moments == n {
						slept = true
						g.clock.Add(d)
						a.log.Login(g.clock.Now(), "198.51.100.7 50122")
					}
				}
				g.hosts.Options.Inspect = func(ctx context.Context, target inspect.Target) (*inspect.Result, error) {
					res, err := inspect.Run(ctx, target)
					moment()
					return res, err
				}
				g.pausedAtLook(func(int) { moment() })
				g.pausedBefore(func(int, client.Object) { moment() })
				if way.goes(g); slept != (n > 0) {
					t.Fatalf("slept: %t", slept)
				}
				if got := a.srv.Count("power-off"); slept && got != pressed {
					t.Errorf("the server was asked to shut down after somebody had logged in to it: it saw %q", a.srv.Effects())
				}
				return g, questions, moments
			}
			alone, q, moments := run(t, 0, 0, 0)
			alone.expectWaits(comes, v1alpha1.DisksFreePolicy)
			if moments < 4 { // the answer, and the writes of the disks, of the host and of the step
				t.Fatalf("%d moments between the last proof and the shutdown", moments)
			}
			for n := 1; n <= moments; n++ {
				for _, d := range []time.Duration{proofHolds + time.Second, clockOff + time.Minute} {
					t.Run(fmt.Sprintf("%s at moment %d", d, n), func(t *testing.T) {
						t.Parallel()
						g, _, _ := run(t, q, n, d)
						h, a := g.host(comes), g.arrivals[comes]
						if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || !strings.HasPrefix(left, leftLogins) {
							t.Errorf("new: %t, left as %q, want %q: %s", v1alpha1.CameNew(h), left, leftLogins, h.Status.LastOperation.Message)
						}
						expectOwnSystem(t, a)
					})
				}
			}
		})
	}
}

// TestNewServerRestartedMeanwhile: somebody uses a new server and restarts it while the
// ISP refuses a request of the move, so that the armed rescue system starts there. meshi
// starts its own system again, and leaves it to them.
func TestNewServerRestartedMeanwhile(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	a := g.arrives(comes)
	g.sync()
	g.until(comes, "the shutdown", atStep(v1alpha1.StepShutDown))
	g.cloud.RateLimit("/servers/2", 2)
	g.once(comes)
	a.log.Login(g.clock.Now(), "198.51.100.7 50122")
	a.srv.Reset()
	for end := time.Now().Add(waitTimeout); a.srv.System() != installtest.SystemRescue; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the server runs %s", a.srv.System())
		}
	}
	h := g.quiets(comes)
	expectOwnSystem(t, a)
	if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left != leftMoveFailed || a.srv.Count("power-off") > 0 || h.Status.Waiting != nil {
		t.Errorf("new: %t, left as %q, waiting %+v, and the server saw %q: %s", v1alpha1.CameNew(h), left, h.Status.Waiting, a.srv.Effects(), h.Status.LastOperation.Message)
	}
}

// TestNewServerLoginTakesTime: a new server that shows its host key, and does not let
// meshi in right before the shutdown, is not shut down: meshi looks again until the move
// has had its hour.
func TestNewServerLoginTakesTime(t *testing.T) {
	for _, in := range []time.Duration{20 * time.Minute, 2 * time.Hour} {
		t.Run(in.String(), func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.arrives(comes)
			g.sync()
			g.until(comes, "the shutdown", atStep(v1alpha1.StepShutDown))
			from := g.clock.Now()
			a.busy = func() bool { return g.clock.Now().Sub(from) < in }
			h := g.quiets(comes)
			if in < time.Hour {
				g.expectWaits(comes, v1alpha1.DisksFreePolicy)
				return
			}
			if got := a.srv.Effects(); !onlyArms(got) || v1alpha1.CameNew(h) || !strings.Contains(h.Status.LastOperation.Message, "did not finish within") {
				t.Errorf("new: %t, and the server saw %q: %s", v1alpha1.CameNew(h), got, h.Status.LastOperation.Message)
			}
			expectOwnSystem(t, a)
		})
	}
}

// TestNewServerUsedBeforeItsReturn: a new server that waited in the rescue system
// restarts, and somebody uses its old system: before meshi looks, while the move back
// waits for its turn, or while the ISP refuses a request of it. meshi leaves it to them.
// One that nobody uses goes back, and is a new one still, also where another meshi goes
// on.
func TestNewServerUsedBeforeItsReturn(t *testing.T) {
	const (
		looks = "before meshi looks"
		waits = "while the move back waits"
		press = "right before the shutdown"
	)
	uses := append(slices.Clone(changedSince[:len(changedSince)-1]), changedSince[0], changedSince[0], changedSince[0], changedSince[0]) // (none of a server that is off)
	n := len(uses)
	uses[n-4].name, uses[n-4].do, uses[n-4].why = "nobody uses it, and the ISP's installer made it", func(_ *arrivalGate, a *arrival) { byInstaller(&a.age) }, ""
	uses[n-3].name, uses[n-3].do, uses[n-3].why = "nobody uses it", func(*arrivalGate, *arrival) {}, ""
	uses[n-2].name, uses[n-2].do, uses[n-2].why = "its log went with the restart", func(g *arrivalGate, a *arrival) { a.age.LogFrom = a.age.Started }, "its log does not say who has logged in to it since it was made"
	uses[n-1].name, uses[n-1].do, uses[n-1].why = "nothing says which logins were meshi's", func(g *arrivalGate, _ *arrival) {
		g.setHost(comes, func(h *v1alpha1.MeshiHost) { h.Status.Waiting.OwnLogins = "" })
		g.hosts.Options.returns.loggedIn(types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(comes)}, "")
	}, leftLogins
	for _, when := range []string{looks, waits, press} {
		for _, tc := range uses {
			t.Run(tc.name+" "+when, func(t *testing.T) {
				t.Parallel()
				g := newArrivals(t)
				a := g.arrives(comes)
				g.sync()
				g.quiets(comes)
				g.expectWaits(comes, v1alpha1.DisksFreePolicy)
				if when == looks {
					g.restart()
				}
				l := g.loop()
				l.due(t)
				a.srv.Reset()
				expectOwnSystem(t, a)
				a.age.Started = g.clock.Now()
				before := len(a.srv.Effects())
				g.clock.Add(waitingEvery)
				if when == looks {
					tc.do(g, a)
				} else {
					g.others(11, 12, 13)
				}
				l.due(t)
				switch when {
				case waits:
					g.until(comes, "the move back that waits", waitsForTurn)
					tc.do(g, a)
				case press:
					g.ended(11, 12, 13)
					g.until(comes, "the shutdown", atStep(v1alpha1.StepShutDown))
					g.cloud.RateLimit("/servers/2/actions/shutdown", 3)
					g.until(comes, "the first refusal", func(h *v1alpha1.MeshiHost) bool {
						return strings.Contains(h.Status.LastOperation.Progress, "rate limit")
					})
					tc.do(g, a)
				}
				if when == waits {
					g.ended(11, 12, 13)
				}
				h := g.quiets(comes)
				if tc.why == "" {
					if g.expectWaits(comes, v1alpha1.DisksFreePolicy); len(ownMoves(h)) != 2 {
						t.Errorf("moves %q", ownMoves(h))
					}
					return
				}
				if got := a.srv.Effects()[before:]; when != press && len(got) > 0 || !onlyArms(got) {
					t.Errorf("the server saw %q", got)
				}
				expectOwnSystem(t, a)
				if v1alpha1.CameNew(h) || v1alpha1.DecidedByRule(g.decision(comes)) || v1alpha1.DisksFreeCondition(h).Reason == v1alpha1.DisksFreePolicy || h.Status.Phase == v1alpha1.HostAvailable {
					t.Errorf("%s, new: %t, disks %+v", h.Status.Phase, v1alpha1.CameNew(h), v1alpha1.DisksFreeCondition(h))
				}
				if left := v1alpha1.ArrivalLeft(h); !strings.HasPrefix(left, tc.why) && left != leftNotThere {
					t.Errorf("left as %q, want %q; waiting %+v, operation %+v", left, tc.why, h.Status.Waiting, h.Status.LastOperation)
				}
				moved := len(ownMoves(h))
				for range 3 {
					g.clock.Add(time.Hour)
					l.due(t)
					h = g.quiets(comes)
				}
				if len(ownMoves(h)) != moved {
					t.Errorf("later: moves %q", ownMoves(h))
				}
			})
		}
	}
}

// waitsForTurn says whether a host's move waits for its turn.
func waitsForTurn(h *v1alpha1.MeshiHost) bool {
	op := h.Status.LastOperation
	return op != nil && op.Action == v1alpha1.ActionAcquireRescue && op.State == v1alpha1.OperationPending
}

// TestNewServerSilent: a new server that answers nothing as its turn comes is looked at
// again, for two hours: meshi restarts none that it does not see as it was.
func TestNewServerSilent(t *testing.T) {
	for _, answers := range []bool{true, false} {
		t.Run(fmt.Sprintf("it answers again: %t", answers), func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.arrives(comes)
			g.others(11, 12, 13)
			g.sync()
			g.until(comes, "the move that waits", waitsForTurn)
			g.ended(11, 12, 13)
			silent := true
			a.dials = func(string) error {
				if silent {
					return syscall.ETIMEDOUT
				}
				return nil
			}
			for range 5 {
				if res := g.once(comes); res.RequeueAfter != returnLook {
					t.Errorf("it looks again after %s", res.RequeueAfter)
				}
				if op := g.host(comes).Status.LastOperation; op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "does not let meshi in now") {
					t.Fatalf("the operation %+v", op)
				}
				g.clock.Add(returnLook)
			}
			// it takes nobody's place meanwhile
			b := g.arrives(next)
			g.sync()
			g.quiets(next)
			g.expectWaits(next, v1alpha1.DisksFreePolicy)
			if len(b.srv.Effects()) == 0 || len(a.srv.Effects()) > 0 {
				t.Errorf("the servers saw %q and %q", a.srv.Effects(), b.srv.Effects())
			}
			silent = !answers
			h := g.quiets(comes)
			if answers {
				g.expectWaits(comes, v1alpha1.DisksFreePolicy)
				return
			}
			if left := v1alpha1.ArrivalLeft(h); left != leftNoAnswer || len(a.srv.Effects()) > 0 {
				t.Errorf("left as %q, and the server saw %q", left, a.srv.Effects())
			}
		})
	}
}

// TestNewServerNoAnswer: a server that answers nothing at first is logged in to again
// for a day, as any other that came. It is new still if it answers then: a server that
// is being made takes its time.
func TestNewServerNoAnswer(t *testing.T) {
	for _, after := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		t.Run(after.String(), func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.arrives(comes)
			from := g.clock.Now()
			a.dials = func(string) error {
				if g.clock.Now().Sub(from) < after {
					return syscall.ECONNREFUSED
				}
				return nil
			}
			g.sync()
			for g.clock.Now().Sub(from) < 30*time.Hour {
				g.quiets(comes)
			}
			if after < newHolds {
				g.expectWaits(comes, v1alpha1.DisksFreePolicy)
				return
			}
			g.expectLeft(comes, leftTime)
		})
	}
}

// loop is the loop that looks at the servers that wait, of this meshi.
func (g *arrivalGate) loop() *waitingLoop { return &waitingLoop{r: g.hosts} }

// TestNewServerInUse: a new server that waits in the rescue system stays one, and what
// the rule decided about its disks holds, until somebody takes it out of there, keeps
// it, or decides themselves, or until more is found on its disks. A restart that nobody
// asked for has meshi move it back, and it is new still. Where a person has it moved
// after that, nobody has asked its log.
func TestNewServerInUse(t *testing.T) {
	const again = leftRanAgain + "ops moved it"
	waits := map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}
	for _, tc := range []struct {
		name string
		do   func(*arrivalGate, *arrival)
		why  string // "" where it stays a new one
	}{
		{"maintenance", func(g *arrivalGate, _ *arrival) {
			g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
		}, ""},
		{"the account is paused", func(g *arrivalGate, _ *arrival) {
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
		}, ""},
		{"meshi restarts", func(g *arrivalGate, _ *arrival) { g.restart() }, ""},
		{"it restarts, and meshi moves it back", func(g *arrivalGate, a *arrival) {
			l := g.loop()
			l.due(g.t)
			a.srv.Reset()
			expectOwnSystem(g.t, a)
			g.clock.Add(waitingEvery)
			if l.due(g.t); v1alpha1.MoveAsked(g.host(comes)) == nil {
				g.t.Fatalf("nobody moves it back: %+v", g.host(comes).Status.Waiting)
			}
		}, ""},
		{"somebody has it moved again", func(g *arrivalGate, _ *arrival) { g.ask(comes, v1alpha1.ActionAcquireRescue, waits) }, ""},
		{"it restarts, and somebody has it moved before meshi looks", func(g *arrivalGate, a *arrival) {
			a.srv.Reset()
			expectOwnSystem(g.t, a)
			g.ask(comes, v1alpha1.ActionAcquireRescue, waits)
		}, again},
		{"it restarts, and somebody has it moved in meshi's place", func(g *arrivalGate, a *arrival) {
			l := g.loop()
			l.due(g.t)
			a.srv.Reset()
			expectOwnSystem(g.t, a)
			g.clock.Add(waitingEvery)
			if l.due(g.t); v1alpha1.MoveAsked(g.host(comes)) == nil {
				g.t.Fatalf("nobody moves it back: %+v", g.host(comes).Status.Waiting)
			}
			g.ask(comes, v1alpha1.ActionAcquireRescue, waits)
		}, again},
		{"it goes off, and somebody has it moved", func(g *arrivalGate, a *arrival) {
			a.srv.PowerOff()
			g.ask(comes, v1alpha1.ActionAcquireRescue, waits)
		}, again},
		{"somebody leaves it alone", func(g *arrivalGate, _ *arrival) { arrivalTakings[0].do(g) }, arrivalTakings[0].why},
		{"its host is archived", func(g *arrivalGate, _ *arrival) {
			g.changeHost(comes, func(h *v1alpha1.MeshiHost) {
				h.Spec.Archive = &v1alpha1.HostArchive{ArchivedBy: "user:bob", ArchivedAt: metav1.NewTime(g.clock.Now())}
			})
		}, "its host was archived"},
		{"somebody restarts it", func(g *arrivalGate, _ *arrival) { g.ask(comes, v1alpha1.ActionReboot, nil) }, "ops asked for reboot"},
		{"somebody switches it off", func(g *arrivalGate, _ *arrival) { g.ask(comes, v1alpha1.ActionPowerOff, nil) }, "ops asked for power-off"},
		{"somebody sends it back to its disks", func(g *arrivalGate, _ *arrival) {
			g.ask(comes, v1alpha1.ActionAcquireRescue, map[string]string{v1alpha1.ParamThen: v1alpha1.ThenBack})
		}, "it waits in the rescue system no more"},
		{"somebody decides about its disks", func(g *arrivalGate, _ *arrival) { g.decides(comes) }, "anna decided about its disks"},
		{"somebody takes the decision back", func(g *arrivalGate, _ *arrival) {
			g.changeDisks(comes, func(d *v1alpha1.MeshiHostDisks) { d.Spec.Decision = nil })
		}, "somebody took the decision about its disks back"},
		{"somebody puts data on it, and a look finds that", func(g *arrivalGate, a *arrival) {
			g.disks(a, installtest.LVMSurvey())
			g.ask(comes, v1alpha1.ActionInspect, nil)
		}, "a look found what a fresh system does not have: "},
		{"meshi restarts, and then the server, and it is moved back", func(g *arrivalGate, a *arrival) {
			g.restart()
			g.loop().due(g.t)
			a.srv.Reset()
			expectOwnSystem(g.t, a)
			g.clock.Add(waitingEvery)
			if g.loop().due(g.t); v1alpha1.MoveAsked(g.host(comes)) == nil {
				g.t.Fatalf("nobody moves it back: %+v", g.host(comes).Status.Waiting)
			}
		}, ""},
		{"it restarts, and the account has its servers wait there no more", func(g *arrivalGate, a *arrival) {
			l := g.loop()
			l.due(g.t)
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = requires(false) })
			g.sync()
			a.srv.Reset()
			expectOwnSystem(g.t, a)
			g.clock.Add(waitingEvery)
			l.due(g.t)
			if h := g.host(comes); v1alpha1.CameNew(h) || h.Status.Phase == v1alpha1.HostAvailable {
				g.t.Errorf("%s, and new: %t, as its old system runs", h.Status.Phase, v1alpha1.CameNew(h))
			}
		}, leftNotThere},
		{"it restarts after meshi slept for long", func(g *arrivalGate, a *arrival) {
			l := g.loop()
			l.due(g.t)
			a.srv.Reset()
			expectOwnSystem(g.t, a)
			g.clock.Add(5 * time.Hour)
			l.due(g.t)
		}, leftNotThere},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			a := g.arrives(comes)
			g.sync()
			g.quiets(comes)
			g.expectWaits(comes, v1alpha1.DisksFreePolicy)
			g.told()
			tc.do(g, a)
			h := g.quiets(comes)
			if tc.why == "" {
				if !v1alpha1.CameNew(h) || !v1alpha1.WaitsInRescue(h) || !v1alpha1.DecidedByRule(g.decision(comes)) || v1alpha1.DisksFreeCondition(h).Reason != v1alpha1.DisksFreePolicy {
					t.Errorf("arrival %+v, waiting %+v, disks %+v", h.Status.Acquisition, h.Status.Waiting, v1alpha1.DisksFreeCondition(h))
				}
				return
			}
			if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || !strings.HasPrefix(left, tc.why) {
				t.Errorf("new: %t, left as %q, want %q", v1alpha1.CameNew(h), left, tc.why)
			}
			if v1alpha1.DecidedByRule(g.decision(comes)) || v1alpha1.DisksFreeCondition(h).Reason == v1alpha1.DisksFreePolicy {
				t.Errorf("the rule's decision holds still: %+v", v1alpha1.DisksFreeCondition(h))
			}
			if said := g.told(); !slices.ContainsFunc(said, func(e string) bool { return strings.HasPrefix(e, "Normal NewServerLeft "+newLeftText+tc.why) }) {
				t.Errorf("events %q", said)
			}
			if removed := g.audit.Named(audit.DisksDecisionRemoved); !strings.Contains(tc.name, "decision back") && !strings.Contains(tc.name, "decides") &&
				(len(removed) != 1 || removed[0].Details["source"] != "Policy" || removed[0].Details["requestedBy"] != "meshi") {
				t.Errorf("the audit log says of the end of the decision: %+v", removed)
			}
			moved := len(ownMoves(h))
			for range 3 {
				g.clock.Add(3 * time.Hour)
				h = g.quiets(comes)
			}
			if v1alpha1.CameNew(h) || len(ownMoves(h)) != moved {
				t.Errorf("later: %+v, moves %q", h.Status.Acquisition, ownMoves(h))
			}
		})
	}
}

// TestInstallByTheRule: what the rule decided holds for an install while the server
// waits in the rescue system. Once it restarted, its own system runs, and nobody has
// seen what became of it: an install then needs a person's decision, also before meshi
// moved it back.
func TestInstallByTheRule(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	a := g.arrives(comes)
	g.sync()
	g.quiets(comes)
	g.expectWaits(comes, v1alpha1.DisksFreePolicy)
	hash := g.decision(comes).Hash
	asks := func(params map[string]string, state v1alpha1.WaitingState) error {
		t.Helper()
		h := g.host(comes)
		if state != "" {
			h.Status.Waiting.State = state
		}
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "install-1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, RequestedBy: "user:anna", Params: params}
		use, err := g.hosts.decisionForInstall(t.Context(), &stepRun{r: g.hosts, host: h, account: g.account(), id: "install-1", action: v1alpha1.ActionInstall, step: v1alpha1.StepCheck})
		if (use == nil) != (err != nil) {
			t.Fatalf("%+v, %v", use, err)
		}
		return err
	}
	with := map[string]string{v1alpha1.ParamDecision: hash}
	for _, state := range []v1alpha1.WaitingState{"", v1alpha1.WaitingNoAnswer} {
		if err := asks(with, state); err != nil {
			t.Errorf("as it waits (%s): %v", state, err)
		}
	}

	l := g.loop()
	l.due(t)
	a.srv.Reset()
	expectOwnSystem(t, a)
	g.clock.Add(waitingEvery)
	l.due(t)
	h := g.host(comes)
	if !v1alpha1.CameNew(h) || v1alpha1.MoveAsked(h) == nil || !v1alpha1.DecidedByRule(g.decision(comes)) {
		t.Fatalf("arrival %+v, waiting %+v", h.Status.Acquisition, h.Status.Waiting)
	}
	for _, params := range []map[string]string{with, nil} {
		if err := asks(params, ""); err == nil || err.Error() != v1alpha1.RuleElsewhereText(h) {
			t.Errorf("an install with %v as its own system runs: %v", params, err)
		}
	}
	g.quiets(comes)
	g.expectWaits(comes, v1alpha1.DisksFreePolicy)
	if err := asks(with, ""); err != nil {
		t.Errorf("once it waits again: %v", err)
	}
}

// TestNewServerLeavesNoSecret: nothing that meshi writes about a new server holds a
// secret, or what its system answered.
func TestNewServerLeavesNoSecret(t *testing.T) {
	t.Parallel()
	g := newArrivals(t)
	g.arrives(comes)
	g.sync()
	h := g.quiets(comes)
	g.expectWaits(comes, v1alpha1.DisksFreePolicy)
	var secret corev1.Secret
	if err := g.c.Get(t.Context(), types.NamespacedName{Namespace: gateNamespace, Name: "inspection-key"}, &secret); err != nil {
		t.Fatal(err)
	}
	private := strings.TrimSpace(strings.Split(string(secret.Data[v1alpha1.SSHPrivateKey]), "\n")[2])
	raw, err := json.Marshal([]any{h, g.account(), g.decision(comes), g.audit.Events(), g.told()})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append(g.cloud.RescuePasswords(), "cloud-token-meshitest", private) {
		if len(s) < 8 || strings.Contains(string(raw), s) {
			t.Errorf("a secret of %d characters shows in what meshi wrote", len(s))
		}
	}
	if len(g.cloud.RescuePasswords()) == 0 {
		t.Error("the fake made no password for the rescue system")
	}
}
