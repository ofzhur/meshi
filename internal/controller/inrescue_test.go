// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// The tests of an account's setting that its servers wait in the rescue system
// (spec.acquisition.rescue.required): the condition InRescue and the phase.
// waiting_walks_test.go has the setting change while servers wait, fail and
// restart.

// requires is the setting, with what a Hetzner Cloud account needs for it.
func requires(required bool) *v1alpha1.AcquisitionSpec {
	return &v1alpha1.AcquisitionSpec{Enabled: true, Rescue: &v1alpha1.RescueSpec{Required: &required, TrustFirstHostKey: true}}
}

// The servers of a requiredGate, by what their hosts say of the rescue system.
const (
	neverMoved = 101
	readyThere = 102
	silent     = 103
	leftIt     = 104
	noAddress  = 105
)

var requiredIDs = []int{neverMoved, readyThere, silent, leftIt, noAddress}

// requiredGate is an account with one host for each thing that status.waiting
// can say, and one whose server has no IPv4 address; their details are read, and
// their disks look empty. They wait for an acquisition where acquired is false.
func requiredGate(t *testing.T, acquisition *v1alpha1.AcquisitionSpec, acquired bool) *gate {
	t.Helper()
	g := newGate(t, requiredIDs[:4], func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = acquisition }, nil)
	server := gateServer(noAddress)
	server.IPv4, server.IPv6Net = "", "2001:db8:c2:5::/64"
	g.cloud.AddServer(server)
	g.discover(requiredIDs...)
	at := metav1.NewTime(g.clock.Now())
	for id, w := range map[int]*v1alpha1.HostWaiting{
		readyThere: {State: v1alpha1.WaitingReady, Message: "ready in the rescue system", ReadyAt: &at},
		silent:     {State: v1alpha1.WaitingNoAnswer, Message: silentText, ReadyAt: &at},
		leftIt:     {State: v1alpha1.WaitingNotThere, Message: "it restarted: its own system runs again", ReadyAt: &at},
	} {
		w.Since, w.OperationID = at, "m1"
		g.setHost(id, func(h *v1alpha1.MeshiHost) { h.Status.Waiting = w })
	}
	for _, id := range requiredIDs {
		g.disks(id, inspecttest.DisksEmpty)
		if acquired {
			g.ask(id, v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: "it is ours"})
			g.run(id)
		}
		g.run(id)
	}
	return g
}

// disks keeps a recorded look at a server's disks, without a decision.
func (g *gate) disks(id int, recording string) *v1alpha1.MeshiHostDisks {
	g.t.Helper()
	survey, err := inspecttest.SurveyOf(recording)
	if err != nil {
		g.t.Fatal(err)
	}
	kept, err := hostdisks.Encode(survey, g.clock.Now(), "look")
	if err != nil {
		g.t.Fatal(err)
	}
	ctx, d := context.Background(), &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: gateNamespace, Name: cloudHost(id)}}
	if err := g.c.Get(ctx, client.ObjectKeyFromObject(d), d); apierrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(g.host(id), d, g.c.Scheme()); err != nil {
			g.t.Fatal(err)
		}
		g.create(d)
	} else if err != nil {
		g.t.Fatal(err)
	}
	d.Status.Survey = kept
	if err := g.c.Status().Update(ctx, d); err != nil {
		g.t.Fatal(err)
	}
	return d
}

// decides writes a person's decision that everything on a server's disks may
// go, for others too or not.
func (g *gate) decides(id int, free bool) {
	g.t.Helper()
	ctx, d := context.Background(), &v1alpha1.MeshiHostDisks{}
	if err := g.c.Get(ctx, types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(id)}, d); err != nil {
		g.t.Fatal(err)
	}
	survey, ok := hostdisks.Decode(d.Status.Survey)
	if !ok {
		g.t.Fatal("no survey to decide from")
	}
	decision, plan := hostdisks.Make(survey, eraseWish, umpdisks.Machine{})
	if decision == nil {
		g.t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(decision)
	if err != nil {
		g.t.Fatal(err)
	}
	now := g.clock.Now()
	d.Spec.Decision = &v1alpha1.DiskDecision{Text: text, Hash: decision.Hash(), Free: free, Source: v1alpha1.DecisionByPerson, By: "user:anna",
		At: metav1.NewTime(now), Expires: hostdisks.Expires(decision, now), Survey: d.Status.Survey.Hash}
	if err := g.c.Update(ctx, d); err != nil {
		g.t.Fatal(err)
	}
}

// setRequired changes the account's setting, and has the host controller look
// at each host, as the manager does then.
func (g *gate) setRequired(on bool) {
	g.t.Helper()
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = requires(on) })
	for _, id := range requiredIDs {
		g.run(id)
	}
}

// inRescueSays are the reason and the message of the condition of each host of
// a requiredGate.
var inRescueSays = map[int][2]string{
	neverMoved: {v1alpha1.InRescueNotThere, "nobody moved it to the rescue system yet"},
	readyThere: {v1alpha1.InRescueReady, "ready in the rescue system"},
	silent:     {v1alpha1.InRescueNoAnswer, silentText},
	leftIt:     {v1alpha1.InRescueNotThere, "it restarted: its own system runs again"},
	noAddress: {v1alpha1.InRescueNotThere,
		"it has no IPv4 address, so it cannot wait in the rescue system: leave it alone, or do not require the rescue system of the account's servers (acquisition.rescue.required)"},
}

// expectInRescue checks what a host says of the rescue system, and that it is
// in this phase.
func (g *gate) expectInRescue(id int, phase v1alpha1.HostPhase) {
	g.t.Helper()
	g.expectSays(id, phase, inRescueSays[id][0], inRescueSays[id][1])
}

// expectSays is expectInRescue for another reason and message.
func (g *gate) expectSays(id int, phase v1alpha1.HostPhase, reason, message string) {
	g.t.Helper()
	h := g.host(id)
	c := v1alpha1.InRescueCondition(h)
	if c == nil || c.Reason != reason || c.Message != message || (c.Status == metav1.ConditionTrue) != (reason == v1alpha1.InRescueReady) {
		g.t.Errorf("%s: the condition %+v, want %s, %q", h.Name, c, reason, message)
	}
	if h.Status.Phase != phase {
		g.t.Errorf("%s (%s): %s, want %s; %+v", h.Name, reason, h.Status.Phase, phase, h.Status.Conditions)
	}
}

// availableAfter counts the entries of a host's history from n on that say that
// it was Available.
func availableAfter(h *v1alpha1.MeshiHost, n int) int {
	entries := 0
	for i, e := range h.Status.History {
		if i >= n && e.Phase == v1alpha1.HostAvailable {
			entries++
		}
	}
	return entries
}

// looks has a look of the loop find the server of readyThere where it waited, as
// soon as the loop looks at it again.
func (g *gate) looks() {
	g.t.Helper()
	h := g.host(readyThere)
	if !g.hosts.loopLooks(h, nil) {
		g.t.Fatalf("the loop does not look at %s, %s", h.Name, h.Status.Phase)
	}
	if _, err := g.hosts.writeWaiting(context.Background(), h, &waitingLook{at: h.Status.Waiting.DeepCopy(), found: foundThere}, false, g.clock.Now()); err != nil {
		g.t.Fatal(err)
	}
}

// TestRequiredEveryWay: where an account requires that its servers wait in the
// rescue system, each way that makes a host Available without that makes it so
// only where its server waits there and let meshi in; and there it does. A server
// that meshi did not look at while its host was archived or Missing has to let it
// in again first: its own system may have run.
func TestRequiredEveryWay(t *testing.T) {
	each := func(do func(g *gate, id int)) func(*gate) {
		return func(g *gate) {
			for _, id := range requiredIDs {
				do(g, id)
			}
		}
	}
	change := func(mutate func(*v1alpha1.MeshiHost)) func(*gate) {
		return each(func(g *gate, id int) { g.changeHost(id, mutate); g.run(id) })
	}
	ask := func(action string, params map[string]string) func(*gate) {
		return each(func(g *gate, id int) { g.ask(id, action, params); g.run(id) })
	}
	var servers []fakehetzner.CloudServer
	for _, tc := range []struct {
		name string
		// off: the account does not require it at first; waits: its hosts wait
		// for an acquisition at first.
		off, waits bool
		// before brings the hosts into a phase that is not Available, phase, and
		// then ends that.
		before func(*gate)
		phase  v1alpha1.HostPhase
		then   func(*gate)
		// unseen is what the host says of a server that waited, until meshi looked
		// at it again; "" where it does not have to.
		unseen string
	}{
		{name: "an accept", waits: true, phase: v1alpha1.HostPending, then: ask(v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: "it is ours"})},
		{name: "a release", before: ask(v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: "it is ours"}), phase: v1alpha1.HostHeld, then: ask(v1alpha1.ActionRelease, nil)},
		{name: "a hold that kubectl ends", before: ask(v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: "it is ours"}), phase: v1alpha1.HostHeld,
			then: change(func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })},
		{name: "the end of the maintenance", before: change(func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }), phase: v1alpha1.HostMaintenance,
			then: change(func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false })},
		{name: "a restore", before: change(func(h *v1alpha1.MeshiHost) {
			h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare", ArchivedBy: "ops", ArchivedAt: metav1.Now()}
		}), phase: v1alpha1.HostArchived, then: change(func(h *v1alpha1.MeshiHost) { h.Spec.Archive = nil }), unseen: "meshi has not looked at it since its host was archived"},
		{name: "a restore of a host that the version before archived", before: each(func(g *gate, id int) {
			g.changeHost(id, func(h *v1alpha1.MeshiHost) {
				h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare", ArchivedBy: "ops", ArchivedAt: metav1.Now()}
			})
			g.run(id)
			if id == readyThere {
				g.setHost(id, func(h *v1alpha1.MeshiHost) {
					h.Status.Waiting.State, h.Status.Waiting.Message = v1alpha1.WaitingReady, "ready in the rescue system"
				})
			}
		}), phase: v1alpha1.HostArchived, then: change(func(h *v1alpha1.MeshiHost) { h.Spec.Archive = nil }), unseen: "meshi has not looked at it since its host was archived"},
		{name: "a server that is listed again", before: func(g *gate) {
			servers = nil
			for _, id := range requiredIDs {
				server, _ := g.cloud.Server(int64(id))
				servers = append(servers, server)
				g.cloud.RemoveServer(int64(id))
			}
			g.sync()
		}, phase: v1alpha1.HostMissing, then: func(g *gate) {
			for _, server := range servers {
				g.cloud.AddServer(server)
			}
			g.sync()
		}, unseen: "meshi has not looked at it since the ISP's account did not list it"},
		{name: "a claim that is gone", before: change(func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}
		}),
			phase: v1alpha1.HostClaimed, then: change(func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = nil })},
		{name: "a decision that frees the disks", before: each(func(g *gate, id int) { g.disks(id, inspecttest.DisksData); g.run(id) }), phase: v1alpha1.HostPending,
			then: each(func(g *gate, id int) { g.decides(id, true); g.run(id) })},
		{name: "a decision for an install of one's own", before: each(func(g *gate, id int) { g.disks(id, inspecttest.DisksData); g.run(id) }), phase: v1alpha1.HostPending,
			then: each(func(g *gate, id int) { g.decides(id, false); g.run(id) })},
		{name: "a refresh that reads the details", before: each(func(g *gate, id int) {
			g.setHost(id, func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = nil })
			g.changeHost(id, func(h *v1alpha1.MeshiHost) { h.Labels["example.com/any"] = "x" })
			g.run(id)
		}), phase: v1alpha1.HostPending, then: ask(v1alpha1.ActionRefresh, nil)},
		{name: "an update of a meshi that knew no condition", before: each(func(g *gate, id int) {
			g.setHost(id, func(h *v1alpha1.MeshiHost) {
				h.Status.Conditions = slices.DeleteFunc(h.Status.Conditions, func(c metav1.Condition) bool { return c.Type == v1alpha1.ConditionInRescue })
				h.Status.Phase = v1alpha1.HostPending
			})
		}), phase: v1alpha1.HostPending, then: each((*gate).run)},
		{name: "a sync", then: (*gate).sync},
		{name: "the setting itself", off: true, then: func(g *gate) { g.setRequired(true) }},
		{name: "the setting, and a sync that is first", off: true, then: func(g *gate) {
			g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = requires(true) })
			g.sync()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := requiredGate(t, requires(!tc.off), !tc.waits)
			if tc.before != nil {
				tc.before(g)
			}
			seen := map[int]int{}
			for _, id := range requiredIDs {
				h := g.host(id)
				seen[id] = len(h.Status.History)
				if tc.phase != "" && h.Status.Phase != tc.phase {
					t.Fatalf("%s: %s before, want %s", h.Name, h.Status.Phase, tc.phase)
				}
			}
			tc.then(g)
			says := inRescueSays[readyThere][1]
			if tc.unseen != "" {
				h := g.host(readyThere)
				c := v1alpha1.InRescueCondition(h)
				if h.Status.Phase != v1alpha1.HostPending || c == nil || c.Reason != v1alpha1.InRescueNoAnswer || c.Message != tc.unseen || availableAfter(h, seen[readyThere]) != 0 {
					t.Errorf("nobody looked at the server, and its host is %s: %+v", h.Status.Phase, c)
				}
				g.looks()
				says = "a check found it ready in the rescue system"
			}
			for _, id := range requiredIDs {
				if id == readyThere {
					g.expectSays(id, v1alpha1.HostAvailable, v1alpha1.InRescueReady, says)
					continue
				}
				g.expectInRescue(id, v1alpha1.HostPending)
				if n := availableAfter(g.host(id), seen[id]); n != 0 {
					t.Errorf("%s was Available in between: %+v", cloudHost(id), g.host(id).Status.History)
				}
			}
			// nobody asked for a restart
			for _, action := range []string{"reset", "reboot", "enable_rescue", "poweroff", "shutdown", "poweron"} {
				for _, id := range requiredIDs {
					if n := g.cloud.Requests("/servers/" + strconv.Itoa(id) + "/actions/" + action); n != 0 {
						t.Errorf("%d requests to %s server %d", n, action, id)
					}
				}
			}
		})
	}
}

// TestRestoredAndSilent: a server that waited, and answers nothing once its host
// is restored, is silent from the first look on. The loop looks only after the
// host's phase is written, so that it cannot say Ready before that.
func TestRestoredAndSilent(t *testing.T) {
	g := requiredGate(t, requires(true), true)
	g.changeHost(readyThere, func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{ArchivedAt: metav1.Now()} })
	g.run(readyThere)
	g.changeHost(readyThere, func(h *v1alpha1.MeshiHost) { h.Spec.Archive = nil })
	if g.hosts.loopLooks(g.host(readyThere), nil) {
		t.Error("the loop looks at a host that still says that it is archived")
	}
	g.run(readyThere)
	h := g.host(readyThere)
	entries := len(h.Status.History)
	if _, err := g.hosts.writeWaiting(context.Background(), h, &waitingLook{at: h.Status.Waiting.DeepCopy(), found: foundSilent}, false, g.clock.Now()); err != nil {
		t.Fatal(err)
	}
	g.expectSays(readyThere, v1alpha1.HostPending, v1alpha1.InRescueNoAnswer, silentText)
	if n := len(g.host(readyThere).Status.History); n != entries {
		t.Errorf("%d entries more in the history", n-entries)
	}
}

// TestRequiredNotYet: a server that waits ready is not Available while something
// else keeps it: nobody accepted it, or nobody decided about its disks.
func TestRequiredNotYet(t *testing.T) {
	g := requiredGate(t, requires(true), false)
	g.expectInRescue(readyThere, v1alpha1.HostPending)
	g.ask(readyThere, v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: "it is ours"})
	g.run(readyThere)
	g.expectInRescue(readyThere, v1alpha1.HostAvailable)
	// status.disks.gate is not set here: without the setting, an undecided
	// server that was there before stays Available
	g.disks(readyThere, inspecttest.DisksData)
	g.run(readyThere)
	g.expectInRescue(readyThere, v1alpha1.HostPending)
	g.setRequired(false)
	if h := g.host(readyThere); h.Status.Phase != v1alpha1.HostAvailable || v1alpha1.InRescueCondition(h) != nil {
		t.Errorf("without the setting: %s, %+v", h.Status.Phase, v1alpha1.InRescueCondition(h))
	}
}

// TestRequiredWithAcquisition: the setting and acquisition are turned on in one
// go, and the hosts say where their servers are before a sync has seen either.
// The hosts that were Available need no acquisition then, as without the
// setting: what keeps them Pending is that their servers do not wait.
func TestRequiredWithAcquisition(t *testing.T) {
	g := requiredGate(t, nil, false)
	for _, id := range requiredIDs {
		if h := g.host(id); h.Status.Phase != v1alpha1.HostAvailable {
			t.Fatalf("%s: %s", h.Name, h.Status.Phase)
		}
	}
	g.setRequired(true)
	g.sync()
	for _, id := range requiredIDs {
		phase := v1alpha1.HostPending
		if id == readyThere {
			phase = v1alpha1.HostAvailable
		}
		g.expectInRescue(id, phase)
		g.want(id, phase, v1alpha1.AcquiredGrandfathered)
	}
	if asked := g.requestedOf(requiredIDs...); len(asked) != 0 {
		t.Errorf("operations were asked for on %v", asked)
	}
}

// TestRequiredLostWrite: a write of a host's status that lost against another
// one goes by the setting as it is when it is made again; and one for which the
// account cannot be read is not made at all.
func TestRequiredLostWrite(t *testing.T) {
	g := requiredGate(t, requires(false), true)
	g.changeHost(neverMoved, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
	g.run(neverMoved)
	g.changeHost(neverMoved, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false })
	lost := false
	inner := g.hosts.Client
	g.hosts.Client = &subPatcher{Client: inner, patch: func(do func() error) error {
		if lost {
			return do()
		}
		lost = true
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Acquisition = requires(true) })
		return apierrors.NewConflict(schema.GroupResource{Resource: "meshihosts"}, cloudHost(neverMoved), errors.New("somebody else wrote it"))
	}}
	g.run(neverMoved)
	if !lost {
		t.Fatal("the write did not lose")
	}
	g.expectInRescue(neverMoved, v1alpha1.HostPending)
	if h := g.host(neverMoved); availableAfter(h, len(h.Status.History)-1) != 0 {
		t.Errorf("it was Available: %+v", h.Status.History)
	}

	g.changeHost(silent, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
	before := g.host(silent).ResourceVersion
	g.hosts.Client = &subPatcher{Client: inner, account: errors.New("the API server did not answer"), patch: func(do func() error) error { return do() }}
	_, err := g.hosts.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(silent)}})
	if err == nil || !strings.Contains(err.Error(), "reading meshiaccount "+gateNamespace+"/cloud-main: the API server did not answer") {
		t.Errorf("an account that cannot be read: %v", err)
	}
	if h := g.host(silent); h.ResourceVersion != before {
		t.Errorf("the host was written: %s", h.Status.Phase)
	}
}

// subPatcher is a client whose status patches of hosts go through patch, and
// whose reads of an account fail where account is set.
type subPatcher struct {
	client.Client
	patch   func(do func() error) error
	account error
}

func (c *subPatcher) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*v1alpha1.MeshiAccount); ok && c.account != nil {
		return c.account
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *subPatcher) Status() client.SubResourceWriter {
	return &subPatchWriter{SubResourceWriter: c.Client.Status(), patch: c.patch}
}

type subPatchWriter struct {
	client.SubResourceWriter
	patch func(do func() error) error
}

func (w *subPatchWriter) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	if _, ok := obj.(*v1alpha1.MeshiHost); !ok {
		return w.SubResourceWriter.Patch(ctx, obj, patch, opts...)
	}
	return w.patch(func() error { return w.SubResourceWriter.Patch(ctx, obj, patch, opts...) })
}

// TestSyncInRescue: an account that is gone, or that does not require the
// rescue system: a host keeps the condition that it has in the first case, and
// loses it in the second.
func TestSyncInRescue(t *testing.T) {
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	yes := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Acquisition: requires(true)}}
	h := &v1alpha1.MeshiHost{}
	for _, acct := range []*v1alpha1.MeshiAccount{nil, {}, {Spec: v1alpha1.MeshiAccountSpec{Acquisition: requires(false)}}} {
		if syncInRescue(h, acct, now); len(h.Status.Conditions) != 0 {
			t.Errorf("a condition of an account that does not require it: %+v", h.Status.Conditions)
		}
	}
	h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Message: "ready in the rescue system"}
	syncInRescue(h, yes, now)
	if c := v1alpha1.InRescueCondition(h); c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1alpha1.InRescueReady || !c.LastTransitionTime.Time.Equal(now) {
		t.Fatalf("ready: %+v", c)
	}
	// the account goes, and so does the server: nobody says that it need not wait
	h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere, Message: "it restarted: its own system runs again"}
	syncInRescue(h, nil, now.Add(time.Hour))
	if c := v1alpha1.InRescueCondition(h); c == nil || c.Status != metav1.ConditionFalse || c.Reason != v1alpha1.InRescueNotThere || !c.LastTransitionTime.Time.Equal(now.Add(time.Hour)) {
		t.Errorf("the account is gone: %+v", c)
	}
	if syncInRescue(h, &v1alpha1.MeshiAccount{}, now); v1alpha1.InRescueCondition(h) != nil {
		t.Error("the condition stays without the setting")
	}
}

// TestLeftByAMove: how a move that failed leaves a server whose system it shut
// down, and what the host of an account that requires the rescue system says of it
// then. One that was never started into that system is not there and lets nobody
// in, also where it is off, or may be; one that may be there does not count as
// Ready, and counts where the account's key changes.
func TestLeftByAMove(t *testing.T) {
	const old, now = "SHA256:old", "SHA256:new"
	at := metav1.NewTime(time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC))
	const gone, open, still, ready = "is not there", "may be there", "is there", "waits there"
	shut := func(changes ...func(*rescueRecord)) *rescueRecord {
		rec := &rescueRecord{Power: v1alpha1.PowerOn, Rescue: &install.Checkpoint{Address: "192.0.2.11"}, Shut: &shutRecord{ArmedAt: &at, PressedAt: &at, Accepted: true}}
		for _, change := range changes {
			change(rec)
		}
		return rec
	}
	left := func(how string) func(*rescueRecord) { return func(rec *rescueRecord) { rec.Left = how } }
	down := func(rec *rescueRecord) { rec.Shut.Down = true }
	started := func(rec *rescueRecord) { rec.ResetAt, rec.Shut.Down, rec.Shut.Taken = &at, true, true }
	seen := func(rec *rescueRecord) {
		rec.Rescue.HostKeys.Rescue, rec.LeftKey = "ssh-ed25519 AAAA", "ssh-ed25519 AAAA"
	}
	back := func(rec *rescueRecord) { rec.Back = &rescueBack{SentAt: &at, Accepted: true, Done: true} }
	// it waited ready before, so that nothing was shut down
	waited := func(changes ...func(*rescueRecord)) *rescueRecord {
		rec := shut(changes...)
		rec.Waited = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Message: readyText, Address: "192.0.2.11", HostKey: "ssh-ed25519 BBBB", Key: old, ReadyAt: &at, Since: at}
		rec.Shut = &shutRecord{ArmedAt: &at, Reset: resetNothing}
		return rec
	}
	for name, tc := range map[string]struct {
		rec  *rescueRecord
		want string
	}{
		"it runs on": {shut(left(leftStays)), gone},
		"it went off, and its own system runs again":   {shut(down, back, left(leftUp)), gone},
		"it was started from its disks, and is silent": {shut(down, back, left(leftQuiet)), gone},
		"it is off": {shut(down, left(leftOff)), gone},
		"it is off, and the ISP did not take the start":    {shut(down), gone},
		"it may be off, and nobody started it":             {shut(left(leftMaybeOff)), gone},
		"it was started, and may be off":                   {shut(started, left(leftMaybeOff)), open},
		"it was started, and answers nothing":              {shut(started, left(leftSilent)), open},
		"it was started, and shows a system nobody knows":  {shut(started, left(leftOther)), open},
		"it was started, and nobody came to look":          {shut(started), open},
		"it was started, and its own system runs":          {shut(started, left(leftRuns)), gone},
		"it is in the rescue system":                       {shut(started, seen, left(leftRescue)), still},
		"it waited, and nothing was sent":                  {waited(), ready},
		"it waited, and the reset did nothing":             {waited(started, left(leftWaits)), ready},
		"it waited, and is off":                            {waited(started, left(leftOff)), gone},
		"it waited, and may be off":                        {waited(started, left(leftMaybeOff)), open},
		"it waited, and answers nothing":                   {waited(started, left(leftSilent)), open},
		"it waited, and shows a system nobody knows":       {waited(started, left(leftOther)), open},
		"it waited, and its own system runs":               {waited(started, left(leftRuns)), gone},
		"it waited, and is in the rescue system once more": {waited(started, seen, left(leftRescue)), still},
	} {
		t.Run(name, func(t *testing.T) {
			acct := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Acquisition: requires(true)}}
			op := &v1alpha1.OperationStatus{ID: "0123456789abcdef", Action: v1alpha1.ActionAcquireRescue, State: v1alpha1.OperationFailed,
				RequestedBy: "user:anna", Params: map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}}
			h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{DetailsUpdated: &at, LastOperation: op, Conditions: []metav1.Condition{
				{Type: v1alpha1.ConditionDisksFree, Status: metav1.ConditionTrue, Reason: v1alpha1.DisksFreeBlank}}}}
			h.Status.Addresses.IPv4 = "192.0.2.11"
			if tc.rec.Waited != nil {
				h.Status.Waiting = tc.rec.Waited.DeepCopy()
				if tc.rec.touched() {
					takenOut(h, op, "it restarts into a fresh rescue system", v1alpha1.WaitingRunsUnknown, at.Time)
				}
			}
			tc.rec.endWaited(h, op, false, "", "", old, at.Add(time.Hour))
			syncInRescue(h, acct, at.Add(time.Hour))

			state, why := v1alpha1.RescueState(h)
			if phase := v1alpha1.ComputePhase(h); (state == v1alpha1.InRescueReady) != (tc.want == ready) || (phase == v1alpha1.HostAvailable) != (tc.want == ready) {
				t.Errorf("it %s, and the host is %s, %s: %s", tc.want, phase, state, why)
			}
			// what holds up a change of the key, and what the account lists after it
			if got := v1alpha1.StillInRescue(h); got != (tc.want == ready || tc.want == still) {
				t.Errorf("it %s, and counts as one that is there: %t (%+v)", tc.want, got, h.Status.Waiting)
			}
			if got := v1alpha1.OpenToOldKey(h, now); got != (tc.want != gone) {
				t.Errorf("it %s, and counts as open to the old key: %t (%+v)", tc.want, got, h.Status.Waiting)
			}
			if tc.want == gone && v1alpha1.MayBeInRescue(h) {
				t.Errorf("it is not there, and may be: %+v", h.Status.Waiting)
			}
			if w := h.Status.Waiting; tc.want != ready && w != nil && (w.State != v1alpha1.WaitingNotThere || tc.want != gone && (w.ReadyAt != nil && tc.rec.LeftKey != "" || w.By != "user:anna")) {
				t.Errorf("the host says %+v", w)
			}
		})
	}
}

// TestRequiredFlaps: a server that answers now and then changes its host's phase
// each time, and the history says so once a day.
func TestRequiredFlaps(t *testing.T) {
	g := requiredGate(t, requires(true), true)
	entries := len(g.host(readyThere).Status.History)
	for i := range 20 {
		state, message := v1alpha1.WaitingNoAnswer, silentText
		if i%2 == 1 {
			state, message = v1alpha1.WaitingReady, "ready in the rescue system"
		}
		g.clock.Add(10 * time.Minute)
		phases := phasesOf(g.c, g.host(readyThere))
		h := g.host(readyThere)
		if err := patchStatus(context.Background(), phases.with(g.hosts.patcher()), h, func(h *v1alpha1.MeshiHost) {
			next := h.Status.Waiting.DeepCopy()
			next.State, next.Message = state, message
			changeWaiting(h, next, nil, g.clock.Now())
			phases.setPhase(h, g.clock.Now())
		}); err != nil {
			t.Fatal(err)
		}
		want := v1alpha1.HostPending
		if state == v1alpha1.WaitingReady {
			want = v1alpha1.HostAvailable
		}
		if h := g.host(readyThere); h.Status.Phase != want {
			t.Fatalf("%s: %s", state, h.Status.Phase)
		}
	}
	if n := len(g.host(readyThere).Status.History) - entries; n > 4 {
		t.Errorf("%d entries of 20 changes within a few hours: %+v", n, g.host(readyThere).Status.History[entries:])
	}
}

// waitsAs is what status.waiting of a server says, as the version before wrote
// it.
func waitsAs(state v1alpha1.WaitingState, runs v1alpha1.WaitingRuns, message string, at metav1.Time) *v1alpha1.HostWaiting {
	return &v1alpha1.HostWaiting{State: state, Runs: runs, Message: message, Since: at, ReadyAt: &at, OperationID: "0123456789abcdef", By: "user:alice"}
}

// TestRequiredUpdate: the version before wrote these hosts, in every phase.
// This one changes none of them, starts nothing, logs in to nobody, and its sync
// asks the ISP for as much as before: the list, and each server once. So it is
// whatever the account says of its acquisition, as long as nobody answered
// whether its servers are to wait.
func TestRequiredUpdate(t *testing.T) {
	s := needSuite(t)
	for name, acquisition := range map[string]*v1alpha1.AcquisitionSpec{
		"without acquisition": nil,
		"with acquisition":    {Enabled: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ns := context.Background(), s.namespace(t)
			direct := map[string]string{labelDirect: "true"}
			robot := s.robotAccount(t, ns, "before", func(a *v1alpha1.MeshiAccount) {
				a.Labels, a.Spec.HostLabels, a.Spec.Acquisition = direct, direct, acquisition
				a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "before-ssh"}}
			})
			s.newKey(t, ns, "before")
			accounts := s.directAccounts(t, interceptor.Funcs{}, nil)
			opts := accounts.Options
			hosts := &HostReconciler{Client: accounts.Client, APIReader: accounts.APIReader, Scheme: accounts.Scheme, Options: opts}
			sync := func() {
				t.Helper()
				s.requestSync(t, ns, "before")
				if _, err := accounts.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "before"}}); err != nil {
					t.Fatal(err)
				}
			}
			run := func() []v1alpha1.MeshiHost {
				t.Helper()
				list, err := s.hosts(ns, "before")
				if err != nil {
					t.Fatal(err)
				}
				for i := range list {
					if _, err := hosts.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&list[i])}); err != nil {
						t.Fatal(err)
					}
				}
				if list, err = s.hosts(ns, "before"); err != nil {
					t.Fatal(err)
				}
				return list
			}
			sync()
			list := run()
			at := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
			// what each host was; the rest are Available, or wait for an
			// acquisition
			was := []struct {
				spec   func(*v1alpha1.MeshiHost)
				status func(*v1alpha1.MeshiHost)
			}{
				{spec: func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }},
				{spec: func(h *v1alpha1.MeshiHost) {
					h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", At: &at}
				}},
				{spec: func(h *v1alpha1.MeshiHost) {
					h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}
				}},
				{spec: func(h *v1alpha1.MeshiHost) {
					h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare", ArchivedBy: "ops", ArchivedAt: at}
				}},
				{status: func(h *v1alpha1.MeshiHost) {
					h.Status.Waiting = waitsAs(v1alpha1.WaitingReady, "", "ready in the rescue system", at)
				}},
				{status: func(h *v1alpha1.MeshiHost) { h.Status.Waiting = waitsAs(v1alpha1.WaitingNoAnswer, "", silentText, at) }},
				{status: func(h *v1alpha1.MeshiHost) {
					h.Status.Waiting = waitsAs(v1alpha1.WaitingNotThere, v1alpha1.WaitingRunsRescue, "the move failed, and left it in the rescue system", at)
				}},
			}
			if len(list) < len(was)+2 {
				t.Fatalf("%d hosts, want at least %d", len(list), len(was)+2)
			}
			for i, w := range was {
				key := client.ObjectKeyFromObject(&list[i])
				if w.spec != nil {
					s.changeHost(t, key.Namespace, key.Name, w.spec)
				}
				if w.status != nil {
					h, err := s.getHost(key.Namespace, key.Name)
					if err != nil {
						t.Fatal(err)
					}
					w.status(h)
					if err := s.c.Status().Update(ctx, h); err != nil {
						t.Fatal(err)
					}
				}
			}
			run()
			sync()
			before := run()

			// the new meshi starts, and syncs once
			hosts.Options.moves, hosts.Options.Cache = &moveQueue{}, ispclient.New(accounts.Client, ispclient.Options{})
			robot.ResetRequests()
			after := run()
			if n := robot.TotalRequests(); n != 0 {
				t.Errorf("the hosts took %d requests to the ISP", n)
			}
			phases := map[v1alpha1.HostPhase]bool{}
			for i := range after {
				if after[i].ResourceVersion != before[i].ResourceVersion {
					t.Errorf("%s was written: %+v, before %+v", after[i].Name, after[i].Status, before[i].Status)
				}
				phases[after[i].Status.Phase] = true
			}
			for _, phase := range []v1alpha1.HostPhase{v1alpha1.HostMaintenance, v1alpha1.HostHeld, v1alpha1.HostClaimed, v1alpha1.HostArchived} {
				if !phases[phase] {
					t.Errorf("no host is %s", phase)
				}
			}
			sync()
			listed := 0
			for i := range after {
				if after[i].Spec.Archive == nil {
					listed++
				}
			}
			if n, most := robot.TotalRequests(), len(after)+1; n > most || n < listed {
				t.Errorf("a sync of %d servers took %d requests to the ISP, want %d", len(after), n, most)
			}
			for i, h := range run() {
				now, then := statusBut(t, &h), statusBut(t, &before[i])
				if now != then {
					t.Errorf("%s after a sync:\n%s\nbefore:\n%s", h.Name, now, then)
				}
				if v1alpha1.InRescueCondition(&h) != nil || h.Annotations[v1alpha1.AnnotationOperation] != "" {
					t.Errorf("%s has %+v, %v", h.Name, v1alpha1.InRescueCondition(&h), h.Annotations)
				}
			}
			for _, server := range robot.Servers() {
				if resets := robot.Resets(server.Number); len(resets) != 0 || robot.RescueActive(server.Number) {
					t.Errorf("server %d was reset: %v, its rescue system is active: %t", server.Number, resets, robot.RescueActive(server.Number))
				}
			}
		})
	}
}

// statusBut is what a host's status says but for when its server was listed
// last.
func statusBut(t *testing.T, h *v1alpha1.MeshiHost) string {
	t.Helper()
	h = h.DeepCopy()
	h.Status.LastSeen, h.Status.DetailsUpdated = nil, nil
	out, err := json.MarshalIndent(h.Status, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestRequiredSwitch: an account that asks for servers that wait in the rescue
// system. Its hosts say so at once, also where the account is paused and no sync
// runs; no server is restarted, nobody logs in anywhere, and the ISP is asked
// nothing. Turned off again, each host is as it was.
func TestRequiredSwitch(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := s.robotAccount(t, ns, "switch", func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "switch-ssh"}}
	})
	s.newKey(t, ns, "switch")
	list := s.waitSettled(t, ns, "switch", len(robot.Servers()))
	s.syncAndWait(t, ns, "switch")
	at := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	waits, held := list[0].Name, list[1].Name
	s.changeHost(t, ns, held, func(h *v1alpha1.MeshiHost) {
		h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", At: &at}
	})
	s.waitHost(t, ns, held, "held", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostHeld {
			return errors.New(string(h.Status.Phase))
		}
		return nil
	})
	survey, err := inspecttest.SurveyOf(inspecttest.DisksEmpty)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := hostdisks.Encode(survey, at.Time, "look")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h, err := s.getHost(ns, waits)
	if err != nil {
		t.Fatal(err)
	}
	d := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: waits}}
	if err := controllerutil.SetControllerReference(h, d, s.c.Scheme()); err != nil {
		t.Fatal(err)
	}
	if err := s.c.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	d.Status.Survey = kept
	if err := s.c.Status().Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(h.DeepCopy())
	h.Status.Waiting = waitsAs(v1alpha1.WaitingReady, "", "ready in the rescue system", at)
	if err := s.c.Status().Patch(ctx, h, patch); err != nil {
		t.Fatal(err)
	}
	// (a write of a status alone brings no look at the host)
	s.changeHost(t, ns, waits, func(h *v1alpha1.MeshiHost) { h.Annotations = map[string]string{"example.com/look": "now"} })
	s.waitHost(t, ns, waits, "blank disks", func(h *v1alpha1.MeshiHost) error {
		if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Reason != v1alpha1.DisksFreeBlank {
			return errors.New("the disks are not looked at yet")
		}
		return nil
	})
	s.changeAccount(t, ns, "switch", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	before, err := s.hosts(ns, "switch")
	if err != nil {
		t.Fatal(err)
	}
	robot.ResetRequests()

	s.changeAccount(t, ns, "switch", func(a *v1alpha1.MeshiAccount) {
		on := true
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true, Rescue: &v1alpha1.RescueSpec{Required: &on}}
	})
	for _, was := range before {
		phase, reason := v1alpha1.HostPending, v1alpha1.InRescueNotThere
		switch was.Name {
		case waits:
			phase, reason = v1alpha1.HostAvailable, v1alpha1.InRescueReady
		case held:
			phase = v1alpha1.HostHeld
		}
		s.waitHost(t, ns, was.Name, "says whether its server waits", func(h *v1alpha1.MeshiHost) error {
			if err := cond(h.Status.Conditions, v1alpha1.ConditionInRescue, map[bool]metav1.ConditionStatus{true: metav1.ConditionTrue, false: metav1.ConditionFalse}[was.Name == waits], reason); err != nil {
				return err
			}
			if h.Status.Phase != phase {
				return errors.New(string(h.Status.Phase))
			}
			return nil
		})
	}

	s.changeAccount(t, ns, "switch", func(a *v1alpha1.MeshiAccount) {
		off := false
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Rescue: &v1alpha1.RescueSpec{Required: &off}}
	})
	for _, was := range before {
		h := s.waitHost(t, ns, was.Name, "as it was", func(h *v1alpha1.MeshiHost) error {
			if v1alpha1.InRescueCondition(h) != nil || h.Status.Phase != was.Status.Phase {
				return errors.New(string(h.Status.Phase))
			}
			return nil
		})
		if h.Status.LastOperation != nil && (was.Status.LastOperation == nil || h.Status.LastOperation.ID != was.Status.LastOperation.ID) || h.Annotations[v1alpha1.AnnotationOperation] != "" {
			t.Errorf("%s has an operation: %+v, %v", h.Name, h.Status.LastOperation, h.Annotations)
		}
	}
	if n := robot.TotalRequests(); n != 0 {
		t.Errorf("the setting took %d requests to the ISP", n)
	}
}
