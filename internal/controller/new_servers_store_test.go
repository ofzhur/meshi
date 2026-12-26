// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of new servers that need a store, on Hetzner Robot and Hetzner Cloud: the
// list in an account's status, the hosts that a sync makes, and an install by the
// decision of the account's rule. What meshi decides at each moment is in
// new_servers_test.go.

// newNumbers are the numbers of the servers that come. Each is one of its own: another
// test's account with the same server makes it one that another account has.
var newNumbers atomic.Int64

// arrivingHost is an installHost whose server comes to an account that has meshi take
// its new servers, and whose list of known servers is closed.
type arrivingHost struct {
	*rescueHost
	account types.NamespacedName
	// age is what the server's own system says of its age, and log and rescueLog what
	// its log, and that of the rescue system, have of the logins over SSH: each of
	// meshi's, and what a test adds.
	age            inspecttest.Age
	log, rescueLog inspecttest.SSHLog
	// near are the namespaces whose hosts this meshi finds (nearby): the account's own
	// first.
	near []string
}

// arriving is how a server comes.
type arriving struct {
	typ v1alpha1.ProviderType
	// handedOver: in the ISP's rescue system, and refuses: with a system of its own
	// that does not take the account's key.
	handedOver, refuses bool
	// disks are what is on them; nil: a fresh system, or, handed over, nothing.
	disks *umpdisks.Survey
	// open: before the list of the account's servers was closed.
	open bool
	// ready is called before the account's first sync.
	ready func(*arrivingHost)
}

// arrivingServer has a server come to an account a minute after a sync that did not
// have it. The next sync finds it.
func (s *testSuite) arrivingServer(t *testing.T, how arriving) *arrivingHost {
	t.Helper()
	n, typ := &arrivingHost{}, how.typ
	running, rescue := inspecttest.AcquireCloudDisk, inspecttest.AcquireCloudRescue
	if typ == robotType {
		running, rescue = inspecttest.OnDisk(inspecttest.AcquireAMDRyzenNVMe), inspecttest.InMemory(inspecttest.AcquireAMDRyzenNVMe)
	}
	say := func(c *installtest.Command, text string) (int, bool) {
		_, _ = io.Copy(io.Discard, c.Stdin)
		_, _ = io.WriteString(c.Stdout, text)
		return 0, true
	}
	n.rescueHost = s.installHost(t, rescueSetup{typ: typ, refuses: how.refuses, account: func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = takesNewServers(true)
		a.Spec.HostLabels = map[string]string{labelDirect: "true"}
	}, machine: func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			inRescue, log := c.System == installtest.SystemRescue, &n.log
			if inRescue {
				log = &n.rescueLog
			}
			if c.Line != inspect.LookCommand && c.Line != inspect.AgeCommand {
				// (these two come with a login that asked something else before)
				log.Meshi(n.clock.Now())
			}
			switch c.Line {
			case inspect.LookCommand:
				// the machine answers ump's script itself
				c.Line = umpdisks.Command
				return 0, false
			case inspect.AgeCommand:
				age := n.age
				if inRescue {
					age = inspecttest.RescueSystem(age.Made.Add(-time.Minute))
				}
				age.Log = log
				return say(c, age.Answer(n.clock.Now(), n.srv.HostKeys(c.System)...))
			case inspect.Command, inspect.AcquireCommand:
				if inRescue {
					return say(c, rescue)
				}
				return say(c, running)
			}
			return exec(c)
		}
	}})
	n.account = types.NamespacedName{Namespace: n.key.Namespace, Name: "rescue"}
	n.near = []string{n.key.Namespace}
	n.c = n.nearby(n.c)
	n.restart()

	// the server of the installHost is none that the account has yet
	h := n.host()
	if err := s.c.Delete(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	eventually(t, h.Name+" gone", func() error {
		if _, err := s.getHost(h.Namespace, h.Name); !apierrors.IsNotFound(err) {
			return fmt.Errorf("it is there still: %v", err)
		}
		return nil
	})
	if how.ready != nil {
		how.ready(n)
	}
	lists := func() {
		if n.sync(); !how.open {
			n.clock.Add(v1alpha1.KnownClosesAfter)
			n.sync()
		}
	}
	number := int(700_000 + newNumbers.Add(1))
	if typ == robotType {
		was, _ := n.robot.Server(n.server)
		n.robot.RemoveServer(n.server)
		lists()
		was.Number, was.Name = number, "node-new"
		n.robot.AddServer(was)
		if err := n.robot.SetMachine(number, n.srv); err != nil {
			t.Fatal(err)
		}
	} else {
		was, _ := n.cloud.Server(int64(n.server))
		n.cloud.RemoveServer(int64(n.server))
		lists()
		was.ID, was.Name = int64(number), "node-new"
		n.cloud.AddServer(was)
		if err := n.cloud.SetMachine(int64(number), n.srv); err != nil {
			t.Fatal(err)
		}
	}
	n.server, n.key.Name = number, v1alpha1.HostName("rescue", strconv.Itoa(number))
	n.clock.Add(time.Minute)
	n.age = inspecttest.Age{Made: n.clock.Now()}
	survey := how.disks
	switch {
	case survey != nil:
	case how.handedOver:
		survey = blankSurvey(installtest.DefaultSurvey())
	default:
		survey = installtest.DefaultSurvey()
	}
	if err := n.srv.SetDisks(survey); err != nil {
		t.Fatal(err)
	}
	if how.handedOver {
		if _, err := n.srv.Arm([]string{n.pub.Line}); err != nil {
			t.Fatal(err)
		}
		n.srv.Reset()
		for end := time.Now().Add(waitTimeout); n.srv.System() != installtest.SystemRescue; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the server runs %s", n.srv.System())
			}
		}
	}
	if known := v1alpha1.KnownOf(n.accountNow()); known == nil || (known.ClosedAt == nil) != how.open {
		t.Fatalf("the list is to be open: %t, and is %+v", how.open, known)
	}
	return n
}

// nearby is a client that finds what is in the test's own namespaces (near) where a
// controller lists all of them. The manager has the hosts and the accounts in its
// cache; here the store would read those of every other test for each sync and each
// turn of an acquisition, which takes the longer the more tests there are.
func (n *arrivingHost) nearby(c client.Client) client.Client {
	return interceptor.NewClient(c.(client.WithWatch), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			var o client.ListOptions
			if o.ApplyOptions(opts); o.Namespace != "" {
				return c.List(ctx, list, opts...)
			}
			if err := c.List(ctx, list, append(slices.Clone(opts), client.InNamespace(n.near[0]))...); err != nil {
				return err
			}
			hosts, ok := list.(*v1alpha1.MeshiHostList)
			if !ok {
				return nil
			}
			for _, namespace := range n.near[1:] {
				var more v1alpha1.MeshiHostList
				if err := c.List(ctx, &more, append(slices.Clone(opts), client.InNamespace(namespace))...); err != nil {
					return err
				}
				hosts.Items = append(hosts.Items, more.Items...)
			}
			return nil
		},
	})
}

func (n *arrivingHost) accountNow() *v1alpha1.MeshiAccount {
	n.t.Helper()
	a, err := n.s.getAccount(n.account.Namespace, n.account.Name)
	if err != nil {
		n.t.Fatal(err)
	}
	return a
}

// sync has the account controller of this meshi list the account.
func (n *arrivingHost) sync() {
	n.t.Helper()
	n.s.changeAccount(n.t, n.account.Namespace, n.account.Name, func(a *v1alpha1.MeshiAccount) {
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[v1alpha1.AnnotationSyncRequested] = newOperationID()
	})
	accounts := n.s.directAccounts(n.t, interceptor.Funcs{}, n.events)
	accounts.Client, accounts.Options = n.nearby(accounts.Client), n.r.Options
	if _, err := accounts.Reconcile(context.Background(), ctrl.Request{NamespacedName: n.account}); err != nil {
		n.t.Fatalf("syncing: %v", err)
	}
}

// goes has both controllers go on until the host is where the test wants it.
func (n *arrivingHost) goes(what string, there func(*v1alpha1.MeshiHost) bool) *v1alpha1.MeshiHost {
	n.t.Helper()
	for range 300 {
		h := n.host()
		if there(h) {
			return h
		}
		if n.srv.System() == installtest.SystemStopping {
			n.awaitShutdown()
		}
		n.awaitBoot()
		asked := v1alpha1.OperationActive(n.host())
		switch res := n.once(); {
		case there(n.host()):
		case v1alpha1.OperationActive(n.host()):
			// (a request that was just written brings the host here again at once)
			if asked {
				n.clock.Add(res.RequeueAfter)
			}
		default:
			n.clock.Add(DefaultSyncInterval)
			n.sync()
		}
	}
	h := n.host()
	n.t.Fatalf("%s did not get to %s: %+v, %+v, operation %+v", h.Name, what, h.Status.Acquisition, h.Status.Waiting, h.Status.LastOperation)
	return nil
}

// rests has them go on until nothing is left to do for the host, three syncs long.
func (n *arrivingHost) rests() *v1alpha1.MeshiHost {
	n.t.Helper()
	for idle := 0; idle < 3; {
		h := n.goes("an end of what runs", func(h *v1alpha1.MeshiHost) bool { return !v1alpha1.OperationActive(h) && !v1alpha1.StepsActive(h) })
		seen := h.ResourceVersion
		n.once()
		n.clock.Add(DefaultSyncInterval)
		n.sync()
		n.once()
		if now := n.host(); v1alpha1.OperationActive(now) || now.Status.Acquisition != nil && h.Status.Acquisition != nil && now.Status.Acquisition.Arrival != h.Status.Acquisition.Arrival {
			idle = 0
		} else if idle++; now.ResourceVersion == seen {
			return now
		}
	}
	return n.host()
}

// TestNewServerInstalled: a new server on Hetzner Robot and Hetzner Cloud, from the sync
// that lists it to an install that a person asks for: the decision that this starts with
// is the rule's. As the install begins to write, the server is no new one any more, and
// the rule's decision frees nothing again.
func TestNewServerInstalled(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			n := s.arrivingServer(t, arriving{typ: typ})
			n.sync()
			h := n.host()
			if !v1alpha1.CameNew(h) || h.Labels[labelDirect] != "true" {
				t.Fatalf("arrival %+v, labels %v", h.Status.Acquisition, h.Labels)
			}
			hosts, err := s.hosts(n.account.Namespace, n.account.Name)
			if err != nil {
				t.Fatal(err)
			}
			known := v1alpha1.KnownOf(n.accountNow())
			for i := range hosts {
				if o := &hosts[i]; o.Name != h.Name && (!v1alpha1.WasThereBefore(o) || v1alpha1.ArrivalLeft(o) != "") {
					t.Errorf("%s: %+v", o.Name, o.Status.Acquisition)
				}
				if !slices.Contains(known.IDs, hosts[i].Spec.ServerID) {
					t.Errorf("the list lacks %s: %v", hosts[i].Spec.ServerID, known.IDs)
				}
			}
			if len(known.IDs) != len(hosts) || len(hosts) < 2 {
				t.Errorf("the list has %d servers, and the account %d hosts", len(known.IDs), len(hosts))
			}

			h = n.goes("its place in the rescue system", v1alpha1.WaitsInRescue)
			if h.Status.Phase != v1alpha1.HostAvailable || !v1alpha1.CameNew(h) || v1alpha1.DisksFreeCondition(h).Reason != v1alpha1.DisksFreePolicy {
				t.Fatalf("%s, arrival %+v, disks %+v", h.Status.Phase, h.Status.Acquisition, v1alpha1.DisksFreeCondition(h))
			}
			n.expectServer(installtest.SystemRescue)
			if got := n.srv.Effects(); slices.Contains(got, "reset") {
				t.Errorf("the server saw %q", got)
			}
			decision := s.hostDisks(t, n.key).Spec.Decision
			if !v1alpha1.DecidedByRule(decision) || !decision.Free || decision.Expires != nil {
				t.Fatalf("the decision %+v", decision)
			}

			n.clock.Add(40 * 24 * time.Hour)
			n.install(decision)
			writes := false
			for range 300 {
				n.once()
				h = n.host()
				op := h.Status.LastOperation
				if op.Action != v1alpha1.ActionInstall {
					continue
				}
				if h.Status.Disks != nil && len(h.Status.Installs) > 0 {
					writes = true
				}
				if writes && v1alpha1.CameNew(h) {
					t.Fatalf("it is new although an install wrote to it, at %s", op.Step)
				}
				if isFinal(op.State) {
					break
				}
				n.clock.Add(min(n.again, time.Minute))
			}
			op := h.Status.LastOperation
			if op.Action != v1alpha1.ActionInstall || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("the install ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			n.expectServer(installtest.SystemInstalled)
			if v1alpha1.CameNew(h) || v1alpha1.DisksFreeCondition(h) != nil && v1alpha1.DisksFreeCondition(h).Reason == v1alpha1.DisksFreePolicy {
				t.Errorf("arrival %+v, disks %+v", h.Status.Acquisition, v1alpha1.DisksFreeCondition(h))
			}
			h = n.rests()
			if v1alpha1.CameNew(h) || len(ownMoves(h)) != 1 || n.srv.System() != installtest.SystemInstalled {
				t.Errorf("later: arrival %+v, moves %q, the server runs %s", h.Status.Acquisition, ownMoves(h), n.srv.System())
			}
		})
	}
}

// TestNewServerInstalledTooLate: a new server restarted a moment ago, and its host says
// still that it waits in the rescue system. An install by the rule's decision ends as it
// finds the old system there, in its check, or later where that takes a while to answer:
// nobody has seen what it has done since. The server is not reset, and nothing is written.
func TestNewServerInstalledTooLate(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, step := range []string{v1alpha1.StepCheck, v1alpha1.StepEnterProviderRescue} {
			t.Run(string(typ)+", at "+step, func(t *testing.T) {
				t.Parallel()
				n := s.arrivingServer(t, arriving{typ: typ})
				n.sync()
				n.goes("its place in the rescue system", v1alpha1.WaitsInRescue)
				way := n.ways()
				decision := s.hostDisks(t, n.key).Spec.Decision
				n.srv.Reset()
				n.expectServer(installtest.SystemRunning)
				before := n.srv.Effects()
				if step != v1alpha1.StepCheck {
					way.Store(waySilent)
				}
				n.install(decision)
				if step != v1alpha1.StepCheck {
					h := n.goes("the step after the check", func(h *v1alpha1.MeshiHost) bool {
						op := h.Status.LastOperation
						return op != nil && op.Action == v1alpha1.ActionInstall && op.Step == step
					})
					if got := h.Status.LastOperation.Progress; !v1alpha1.WaitsInRescue(h) || !strings.HasPrefix(got, "nothing has answered for 2 minutes") {
						t.Errorf("after the check: %s; the host says %+v", got, h.Status.Waiting)
					}
					way.Store(wayOpen)
				}
				h := n.goes("the end of the install", func(h *v1alpha1.MeshiHost) bool {
					op := h.Status.LastOperation
					return op != nil && op.Action == v1alpha1.ActionInstall && isFinal(op.State)
				})
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, step+" of install failed: "+v1alpha1.RuleElsewhereText(h)) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if v1alpha1.WaitsInRescue(h) || h.Status.Phase == v1alpha1.HostAvailable || v1alpha1.IsHeld(h) || len(h.Status.Installs) > 0 {
					t.Errorf("%s, waiting %+v, hold %+v, installs %+v", h.Status.Phase, h.Status.Waiting, h.Spec.Hold, h.Status.Installs)
				}
				if got := n.srv.Effects(); !slices.Equal(got, before) {
					t.Errorf("the server saw %q, before %q", got, before)
				}
				n.expectServer(installtest.SystemRunning)
			})
		}
	}
}

// TestNewServerInstalledAfresh: the account has another key since a new server was moved
// into the rescue system, which does not let that in. Nothing has run from its disks
// since: an install by the rule's decision restarts it into a fresh rescue system, as any
// other install does there, and goes through.
func TestNewServerInstalledAfresh(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			n := s.arrivingServer(t, arriving{typ: typ})
			n.sync()
			n.goes("its place in the rescue system", v1alpha1.WaitsInRescue)
			decision, effects := s.hostDisks(t, n.key).Spec.Decision, n.srv.Effects()
			n.setKey(n.key.Namespace, false)
			n.install(decision)
			h := n.run("")
			if op := h.Status.LastOperation; op.Action != v1alpha1.ActionInstall || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("%s ended %s at %s: %s", op.Action, op.State, op.Step, op.Message)
			}
			if got := n.srv.Effects()[len(effects):]; !slices.Equal(got, afresh) {
				t.Errorf("the server saw %q, want %q", got, afresh)
			}
			n.expectServer(installtest.SystemInstalled)
		})
	}
}

// keepsData is somebody who puts data on the server, has it looked at, and decides that
// it is to be kept.
func (n *arrivingHost) keepsData() *v1alpha1.DiskDecision {
	n.t.Helper()
	if err := n.srv.SetDisks(installtest.LVMSurvey()); err != nil {
		n.t.Fatal(err)
	}
	n.keepSurvey()
	return n.decideInstall(umpdisks.Wish{Way: umpdisks.WayKeep})
}

// TestNewServerWhoseDataIsKept: a person decides that the data of a new server is to be
// kept, at each moment of its way. It is no new one from then on: nothing moves it by
// itself any more, a move that has not shut its system down ends, and the rule's decision
// is gone. Whether an install that keeps the data starts in the rescue system goes by how
// the server's own system ended before it came there last, whoever moved it.
func TestNewServerWhoseDataIsKept(t *testing.T) {
	s := needSuite(t)
	waits := func(n *arrivingHost) {
		n.t.Helper()
		if h := n.goes("its place in the rescue system", v1alpha1.WaitsInRescue); !v1alpha1.CameNew(h) || cleanWord(h.Status.Waiting.Clean) != "true" {
			n.t.Fatalf("arrival %+v, waiting %+v", h.Status.Acquisition, h.Status.Waiting)
		}
	}
	restarts := func(n *arrivingHost, l *waitingLoop) *v1alpha1.OperationRequest {
		n.t.Helper()
		n.age.Started = n.clock.Now()
		h, req := n.findsRestart(l)
		if clean := h.Status.Waiting.Clean; clean != nil {
			n.t.Errorf("its own system runs, and the host says that it shut down: %t", *clean)
		}
		return req
	}
	fromDisks := append([]string{"arm", "shutdown", "reset"}, fromThere...)
	for _, tc := range []struct {
		name string
		do   func(n *arrivingHost) *v1alpha1.DiskDecision
		// moves is how often meshi moved it, there says that it waits in the rescue
		// system in the end, and saw is what it sees of the install.
		moves int
		there bool
		saw   []string
	}{
		{"before its move begins", func(n *arrivingHost) *v1alpha1.DiskDecision {
			n.goes("the request of its move", func(h *v1alpha1.MeshiHost) bool { return v1alpha1.MoveAsked(h) != nil })
			return n.keepsData()
		}, 1, false, fromDisks},
		{"right before its system is asked to shut down", func(n *arrivingHost) (out *v1alpha1.DiskDecision) {
			n.goes("the request of its move", func(h *v1alpha1.MeshiHost) bool { return v1alpha1.MoveAsked(h) != nil })
			n.afterEffect("arm 1", func() { out = n.keepsData() })
			n.goes("the end of the move", func(h *v1alpha1.MeshiHost) bool { return !v1alpha1.CameNew(h) && !v1alpha1.OperationActive(h) })
			return out
		}, 1, false, fromDisks},
		{"as it waits", func(n *arrivingHost) *v1alpha1.DiskDecision {
			waits(n)
			return n.keepsData()
		}, 1, true, fromThere},
		{"as it waits, and it restarts then", func(n *arrivingHost) *v1alpha1.DiskDecision {
			waits(n)
			l := n.sees()
			decision := n.keepsData()
			n.once()
			if req := restarts(n, l); req != nil {
				n.t.Errorf("meshi moves it back: %+v", req)
			}
			return decision
		}, 1, false, fromDisks},
		{"while meshi moves it back", func(n *arrivingHost) *v1alpha1.DiskDecision {
			waits(n)
			if restarts(n, n.sees()) == nil {
				n.t.Fatalf("nobody moves it back: %+v", n.host().Status.Waiting)
			}
			return n.keepsData()
		}, 2, false, fromDisks},
		{"after meshi moved it back", func(n *arrivingHost) *v1alpha1.DiskDecision {
			waits(n)
			if restarts(n, n.sees()) == nil {
				n.t.Fatalf("nobody moves it back: %+v", n.host().Status.Waiting)
			}
			waits(n)
			return n.keepsData()
		}, 2, true, fromThere},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				n := s.arrivingServer(t, arriving{typ: typ})
				n.sync()
				decision := tc.do(n)
				before := n.srv.Disks()
				h := n.rests()
				free, kept := v1alpha1.DisksFreeCondition(h), s.hostDisks(t, n.key).Spec.Decision
				const why = "anna decided about its disks"
				// (a move that is under way says it as it ends)
				said := v1alpha1.ArrivalLeft(h) == why || v1alpha1.ArrivalLeft(h) == leftMoveFailed && strings.Contains(h.Status.LastOperation.Message, "by itself: "+why)
				if v1alpha1.CameNew(h) || !said || kept == nil || kept.Hash != decision.Hash || free == nil || free.Reason != v1alpha1.DisksFreeKeepsData {
					t.Errorf("new: %t, left as %q, disks %+v; the operation: %s", v1alpha1.CameNew(h), v1alpha1.ArrivalLeft(h), free, h.Status.LastOperation.Message)
				}
				if got := len(ownMoves(h)); got != tc.moves || v1alpha1.WaitsInRescue(h) != tc.there || v1alpha1.KeepsThere(h) != tc.there {
					t.Errorf("meshi moved it %d times, waiting %+v", got, h.Status.Waiting)
				}
				if want := map[bool]string{true: installtest.SystemRescue, false: installtest.SystemRunning}[tc.there]; n.srv.System() != want {
					t.Errorf("the server runs %s, want %s", n.srv.System(), want)
				}
				if why := v1alpha1.WaitingKeepProblem(h, false); why != "" {
					t.Errorf("no install that keeps the data can start: %s", why)
				}
				effects := n.srv.Effects()
				n.mu.Lock()
				n.restarted = nil // (the ISP's button is no shutdown of an install's: expectNoneCut)
				n.mu.Unlock()
				req := n.keepAgain(decision)
				h = n.run("")
				n.expectKeptData(h, req, before)
				if h.Status.Waiting != nil {
					n.expectNewSystem(h, effects, tc.saw...)
				} else if got := n.srv.Effects()[len(effects):]; !slices.Equal(got, tc.saw) {
					t.Errorf("the server saw %q, want %q", got, tc.saw)
				}
			})
		}
	}
}

// TestNewServerOnServerLeft: what somebody does while meshi moves a new server, through
// the store, is what counts: the move ends, the server runs its own system, and it is
// theirs.
func TestNewServerOnServerLeft(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		do   func(*arrivingHost)
		why  string
	}{
		{"somebody leaves it alone", func(n *arrivingHost) {
			s.changeHost(t, n.key.Namespace, n.key.Name, func(h *v1alpha1.MeshiHost) {
				h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", Note: "runs the old shop", At: ptrTime(n.clock.Now())}
			})
		}, "bob had left it alone"},
		{"the setting is turned off", func(n *arrivingHost) {
			s.changeAccount(t, n.account.Namespace, n.account.Name, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(false) })
		}, leftOffAgain},
		{"a cluster claims it", func(n *arrivingHost) {
			if err := n.claim(""); err != nil {
				t.Error(err)
			}
		}, "its host was claimed by MeshiMachine clusters/worker-1"},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				n := s.arrivingServer(t, arriving{typ: typ})
				n.sync()
				n.goes("the request of its move", func(h *v1alpha1.MeshiHost) bool { return v1alpha1.MoveAsked(h) != nil })
				// as the ISP arms its rescue system, the last request before the shutdown
				n.afterEffect("arm 1", func() { tc.do(n) })
				h := n.goes("the end of the move", func(h *v1alpha1.MeshiHost) bool {
					return len(ownMoves(h)) > 0 && !v1alpha1.StepsActive(h) && !v1alpha1.OperationActive(h)
				})
				if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left != tc.why && left != leftMoveFailed || !strings.Contains(h.Status.LastOperation.Message, tc.why) {
					t.Errorf("new: %t, left as %q, and the move ended: %s", v1alpha1.CameNew(h), left, h.Status.LastOperation.Message)
				}
				n.expectServer(installtest.SystemRunning)
				if got := n.asked(); len(got) > 0 {
					t.Errorf("the ISP was asked for %q", got)
				}
				if d := s.hostDisks(t, n.key); v1alpha1.DecidedByRule(d.Spec.Decision) {
					n.once() // (the host's next look takes it away)
					if d := s.hostDisks(t, n.key); v1alpha1.DecidedByRule(d.Spec.Decision) {
						t.Errorf("the rule's decision is there still: %+v", d.Spec.Decision)
					}
				}
			})
		}
	}
}

// TestNewServerUsedOnServer: the ISP refuses the request to shut a new server down, for
// the number of requests, and somebody begins to use the server until it takes one. meshi
// asks for no other, on Hetzner Robot and Hetzner Cloud. One that nobody uses is moved.
func TestNewServerUsedOnServer(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, used := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, used %t", typ, used), func(t *testing.T) {
				t.Parallel()
				n := s.arrivingServer(t, arriving{typ: typ})
				n.sync()
				n.afterEffect("arm 1", func() {
					if typ == robotType {
						n.robot.RateLimit("/reset/*", 2)
					} else {
						n.cloud.RateLimit("/servers/*/actions/shutdown", 2)
					}
				})
				n.goes("the first refusal", func(h *v1alpha1.MeshiHost) bool {
					op := h.Status.LastOperation
					return op != nil && op.Step == v1alpha1.StepShutDown && strings.Contains(op.Progress, "rate limit")
				})
				if used {
					n.log.Login(n.clock.Now(), "198.51.100.7 50122")
				}
				if !used {
					n.goes("its place in the rescue system", v1alpha1.WaitsInRescue)
					n.expectServer(installtest.SystemRescue)
					return
				}
				h := n.goes("the end of the move", func(h *v1alpha1.MeshiHost) bool { return !v1alpha1.StepsActive(h) && !v1alpha1.OperationActive(h) })
				if left := v1alpha1.ArrivalLeft(h); v1alpha1.CameNew(h) || left != leftLogins || h.Status.Waiting != nil || !strings.Contains(h.Status.LastOperation.Message, leftLogins+"; it runs on") {
					t.Errorf("new: %t, left as %q, waiting %+v, and the move ended: %s", v1alpha1.CameNew(h), left, h.Status.Waiting, h.Status.LastOperation.Message)
				}
				n.expectServer(installtest.SystemRunning)
				if got := n.srv.Effects(); !onlyArms(got) {
					t.Errorf("the server saw %q", got)
				}
				if h = n.rests(); len(ownMoves(h)) != 1 || n.srv.System() != installtest.SystemRunning {
					t.Errorf("later: moves %q, the server runs %s", ownMoves(h), n.srv.System())
				}
			})
		}
	}
}

// TestNewServerHandedOverOnServer: a server that is ordered without a system on Hetzner
// Robot waits in the rescue system as it comes: it is ready there, and nothing restarts
// it.
func TestNewServerHandedOverOnServer(t *testing.T) {
	t.Parallel()
	n := needSuite(t).arrivingServer(t, arriving{typ: robotType, handedOver: true})
	before := len(n.srv.Effects())
	n.sync()
	h := n.goes("its place in the rescue system", v1alpha1.WaitsInRescue)
	h = n.rests()
	if !v1alpha1.WaitsInRescue(h) || h.Status.Phase != v1alpha1.HostAvailable || !v1alpha1.CameNew(h) || len(ownMoves(h)) > 0 {
		t.Errorf("%s, arrival %+v, waiting %+v", h.Status.Phase, h.Status.Acquisition, h.Status.Waiting)
	}
	if got := n.srv.Effects()[before:]; len(got) > 0 || len(n.asked()) > 0 {
		t.Errorf("the server saw %q, and the ISP was asked for %q", got, n.asked())
	}
	if n.stays != 1 {
		t.Errorf("password logins were turned off %d times", n.stays)
	}
}

// TestKnownServersInStore: the CRD takes the setting only together with
// rescue.required, and keeps a list of as many servers as there may be, with the longest
// numbers.
func TestKnownServersInStore(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	yes, no := true, false
	account := func(name string, rescue *v1alpha1.RescueSpec) *v1alpha1.MeshiAccount {
		return &v1alpha1.MeshiAccount{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{labelDirect: "true"}},
			Spec: v1alpha1.MeshiAccountSpec{Type: robotType, CredentialsRef: v1alpha1.SecretReference{Name: "none"}, Paused: true,
				Acquisition: &v1alpha1.AcquisitionSpec{Enabled: true, Rescue: rescue}},
		}
	}
	const refused = "rescue.newServers needs rescue.required"
	for name, tc := range map[string]struct {
		rescue *v1alpha1.RescueSpec
		ok     bool
	}{
		"required":     {&v1alpha1.RescueSpec{Required: &yes, NewServers: true}, true},
		"off":          {&v1alpha1.RescueSpec{Required: &no}, true},
		"unsaid":       {&v1alpha1.RescueSpec{NewServers: true}, false},
		"not-required": {&v1alpha1.RescueSpec{Required: &no, NewServers: true}, false},
	} {
		err := s.c.Create(context.Background(), account("rule-"+name, tc.rescue))
		if (err == nil) != tc.ok || err != nil && !strings.Contains(err.Error(), refused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	a := s.mustAccount(t, ns, "rule-required")
	a.Spec.Acquisition.Rescue.Required = nil
	if err := s.c.Update(context.Background(), a); err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("required taken away under newServers: %v", err)
	}

	known := &v1alpha1.KnownServers{Secret: strings.Repeat("u", 128), ClosedAt: ptrTime(time.Now()), Message: strings.Repeat("ü", 512)}
	for i := range v1alpha1.MaxKnownServers {
		known.IDs = append(known.IDs, fmt.Sprintf("%0*d", v1alpha1.MaxKnownID, i))
	}
	accounts := s.directAccounts(t, interceptor.Funcs{}, events.NewFakeRecorder(1000))
	if err := accounts.writeKnown(context.Background(), s.mustAccount(t, ns, "rule-required"), nil, known); err != nil {
		t.Fatalf("a full list: %v", err)
	}
	got := v1alpha1.KnownOf(s.mustAccount(t, ns, "rule-required"))
	if got == nil || !slices.Equal(got.IDs, known.IDs) {
		t.Errorf("a full list was not kept: %+v", got)
	}
	known.IDs = append(known.IDs, "one-more")
	if err := accounts.writeKnown(context.Background(), s.mustAccount(t, ns, "rule-required"), got, known); err == nil || errors.Is(err, errListMoved) {
		t.Error("the CRD keeps more servers than the list may have")
	}
}

func (s *testSuite) mustAccount(t *testing.T, ns, name string) *v1alpha1.MeshiAccount {
	t.Helper()
	a, err := s.getAccount(ns, name)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestKnownServersOnAnOlderCRD: a cluster whose MeshiAccount CRD does not know the list
// drops it without a word, and every server would be one that the account did not have:
// the sync fails and names the CRD, and no host hears of the listing.
func TestKnownServersOnAnOlderCRD(t *testing.T) {
	old := needSuite(t).withOlderCRD(t, "meshiaccounts", func(schema map[string]any) {
		status := schema["status"].(map[string]any)["properties"].(map[string]any)
		acquisition := status["acquisition"].(map[string]any)["properties"].(map[string]any)
		if _, ok := acquisition["known"]; !ok {
			t.Fatal("the CRD has no status.acquisition.known to take away")
		}
		delete(acquisition, "known")
	})
	ns := old.namespace(t)
	old.secret(t, ns, "cloud-credentials", map[string]string{"token": stepsSecret, "url": newServer(t, fakehetzner.NewDefaultCloud(stepsSecret))})
	old.account(t, ns, "cloud-main", cloudType, "cloud-credentials", func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(true) })
	key := types.NamespacedName{Namespace: ns, Name: "cloud-main"}
	for _, on := range []bool{true, false} {
		if !on {
			old.changeAccount(t, ns, "cloud-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(false) })
		}
		_, err := old.directAccounts(t, interceptor.Funcs{}, events.NewFakeRecorder(1000)).Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
		a := old.mustAccount(t, ns, "cloud-main")
		hosts, listErr := old.hosts(ns, "cloud-main")
		if listErr != nil {
			t.Fatal(listErr)
		}
		c := meta.FindStatusCondition(a.Status.Conditions, v1alpha1.ConditionSynced)
		if on && (len(hosts) > 0 || c == nil || c.Status == metav1.ConditionTrue || !strings.Contains(c.Message, "does not know status.acquisition.known") && !errors.Is(err, errKnownUnknown)) {
			t.Errorf("the setting on: %d hosts, %v, condition %+v", len(hosts), err, c)
		}
		if !on && (err != nil || len(hosts) == 0) {
			t.Errorf("the setting off: %d hosts, %v, condition %+v", len(hosts), err, c)
		}
	}
}
