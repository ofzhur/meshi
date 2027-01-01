// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

const (
	lookFirst = "this server was there before: look at it, then take it or leave it alone"
	lookedAt  = "this server was there before, and has been looked at: take it or leave it alone"
)

// auto has the account ask for inspections by itself.
func auto(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Auto = true }

// arrivals are what the hosts say of when their servers came.
func (g *gate) arrivals(ids ...int) []string {
	g.t.Helper()
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		a := ""
		if rec := g.host(id).Status.Acquisition; rec != nil {
			a = rec.Arrival
		}
		out = append(out, a)
	}
	return out
}

// untouched lets days pass, with a sync and a look at each host every half
// an hour, and fails when meshi asked for anything by itself, or logged in.
func (g *gate) untouched(ids ...int) {
	g.t.Helper()
	logins := len(g.asked)
	for range 48 {
		g.clock.Add(30*time.Minute + time.Second)
		g.sync()
		for _, id := range ids {
			if got := g.requested(id); got != "" {
				g.t.Errorf("%s: requested %q", cloudHost(id), got)
			}
			g.run(id)
		}
	}
	if len(g.asked) != logins {
		g.t.Errorf("meshi logged in to %v by itself", g.asked[logins:])
	}
}

// eventsOf are the events recorded so far that hold a text, and forgets all.
func (g *gate) eventsOf(text string) []string {
	var out []string
	for {
		select {
		case e := <-g.events.Events:
			if strings.Contains(e, text) {
				out = append(out, e)
			}
		default:
			return out
		}
	}
}

// TestOldServers: meshi logs in to none of the servers that are there when
// an account is added, whatever its settings say: it waits for a person, who
// looks, and takes the server or leaves it alone. A server that comes later
// it acquires by itself.
func TestOldServers(t *testing.T) {
	t.Parallel()
	const looked, taken, held, left = 101, 102, 103, 104
	ids := []int{looked, taken, held, left}
	g := newGate(t, ids, auto, nil)
	g.sync()
	if got := g.arrivals(ids...); !slices.Equal(got, []string{"Before", "Before", "Before", "Before"}) {
		t.Fatalf("arrivals %v", got)
	}
	g.want(left, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "the server's details are not read yet")
	if got := g.eventsOf(EventHostsLeft); len(got) != 1 || !strings.Contains(got[0], "4 servers were there before the account's acquisition was turned on: meshi logs in to none of them by itself") {
		t.Errorf("events %q", got)
	}
	for _, id := range ids {
		g.run(id) // the first refresh, which asks the ISP only
		if h := g.want(id, v1alpha1.HostPending, v1alpha1.AcquiredWaiting); v1alpha1.AcquiredCondition(h).Message != lookFirst {
			t.Errorf("%s: %q", h.Name, v1alpha1.AcquiredCondition(h).Message)
		}
	}
	g.untouched(ids...)
	if got := g.eventsOf(EventHostsLeft); got != nil {
		t.Errorf("later syncs say it again: %q", got)
	}

	// A look says what the person can do now, in the same write, and takes
	// nothing.
	g.ask(looked, v1alpha1.ActionInspect, nil)
	g.run(looked)
	h := g.want(looked, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
	if c := v1alpha1.AcquiredCondition(h); c.Message != lookedAt || !v1alpha1.LookedAt(h) || h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("condition %+v, last operation %+v", c, h.Status.LastOperation)
	}
	g.untouched(ids...)

	// Taken, with a look before or without one.
	for _, id := range []int{looked, taken} {
		g.ask(id, v1alpha1.ActionAcquire, nil)
		g.run(id)
		g.want(id, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired, "every check passed")
	}

	// Left alone, and given back: it waits for a person as before.
	g.ask(held, v1alpha1.ActionHold, map[string]string{v1alpha1.ParamNote: "runs the old shop"})
	g.run(held)
	g.run(held) // the hold changed the host
	g.want(held, v1alpha1.HostHeld, v1alpha1.AcquiredWaiting, "the server is left alone, as it is in use: it waits until it is released")
	g.untouched(ids...)
	g.ask(held, v1alpha1.ActionRelease, nil)
	g.run(held)
	g.run(held)
	if h := g.want(held, v1alpha1.HostPending, v1alpha1.AcquiredWaiting); v1alpha1.AcquiredCondition(h).Message != lookFirst {
		t.Errorf("released: %+v", v1alpha1.AcquiredCondition(h))
	}

	const later = 105
	g.cloud.AddServer(gateServer(later))
	g.discover(later)
	g.sync()
	if got := append(g.arrivals(append(ids, later)...), g.requested(later)); !slices.Equal(got, []string{"Before", "Before", "Before", "Before", "", "acquire by meshi"}) {
		t.Fatalf("with a new server: %q", got)
	}
	g.run(later)
	g.want(later, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	g.untouched(append(ids, later)...)
	g.want(left, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst)
}

// TestOldServerWaits: what such a host says it waits for, which is also what
// a person does with it next.
func TestOldServerWaits(t *testing.T) {
	password := func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection.SSHKeyRef, a.Spec.Inspection.PasswordRef = nil, &v1alpha1.SecretReference{Name: "inspection-password"}
	}
	seen := func(h *v1alpha1.MeshiHost) {
		h.Status.Hardware = &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceSSH}
	}
	for _, tc := range []struct {
		name string
		acct func(*v1alpha1.MeshiAccount)
		host func(*v1alpha1.MeshiHost)
		want string
	}{
		{name: "nobody looked", want: lookFirst},
		{name: "hardware from the ISP", host: func(h *v1alpha1.MeshiHost) {
			h.Status.Hardware = &v1alpha1.HostHardware{Source: v1alpha1.HardwareSourceCatalog}
		}, want: lookFirst},
		{name: "looked at", host: seen, want: lookedAt},
		{name: "in maintenance", host: func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }, want: lookFirst},
		{name: "power unknown", host: func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerUnknown }, want: lookFirst},
		{name: "off", host: func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff }, want: lookFirst + "; the server is off: switch it on first"},
		{name: "no settings", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil },
			want: lookFirst + "; the account has no SSH settings: give it a key or a password, enter this server's own login, or accept the host"},
		{name: "no settings any more", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, host: seen,
			want: lookedAt + "; the account has no SSH settings: give it a key or a password, enter this server's own login, or accept the host"},
		{name: "a login of its own, no settings", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil },
			host: func(h *v1alpha1.MeshiHost) {
				h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: "SHA256:test"}
			}, want: lookFirst},
		{name: "a login of its own without a key", acct: password, host: func(h *v1alpha1.MeshiHost) { h.Spec.Login = &v1alpha1.HostLogin{User: "debian"} },
			want: lookFirst + "; the host's login uses the account's key, and the account has none"},
		{name: "a password, no recorded key", acct: password,
			want: lookFirst + "; a password goes only to a recorded host key: give the account a key, enter this server's own login, or set spec.inspection.passwordToNewHostKey"},
		{name: "Talos that meshi installed", host: runsTalos, want: lookFirst + "; " + noSSH},
		{name: "Talos that meshi installed, no settings", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, host: runsTalos, want: lookFirst + "; " + noSSH},
		{name: "no address", host: func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "" }, want: lookFirst + "; no IPv4 address: accept the host"},
		{name: "no address and no settings", acct: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil },
			host: func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "" }, want: lookFirst + "; no IPv4 address: accept the host"},
		{name: "no details", host: func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = nil }, want: "the server's details are not read yet"},
		{name: "claimed", host: func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = &corev1.ObjectReference{Name: "m"} }, want: "the host is claimed: it waits until the cluster gives it back"},
		{name: "left alone", host: func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} },
			want: "the server is left alone, as it is in use: it waits until it is released"},
		{name: "archived", host: func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare"} }, want: "the host is archived: it waits until it is restored"},
		{name: "missing", host: func(h *v1alpha1.MeshiHost) { h.Status.Conditions[0].Status = metav1.ConditionFalse },
			want: "the account does not list the server: it waits until it is listed again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
			acct := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{
				Acquisition: &v1alpha1.AcquisitionSpec{Enabled: true},
				Inspection:  &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, Auto: true},
			}}
			if tc.acct != nil {
				tc.acct(acct)
			}
			h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{
				Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed}},
				Power:      v1alpha1.PowerOn, DetailsUpdated: ptrTime(now), Addresses: v1alpha1.HostAddresses{IPv4: "192.0.2.11"}, Phase: v1alpha1.HostPending,
				Acquisition: &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore},
			}}
			if tc.host != nil {
				tc.host(h)
			}
			acct.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{EnabledSince: ptrTime(now)}
			opts := Options{}.withDefaults(nil)
			syncAcquired(h, acct, opts, now)
			c := v1alpha1.AcquiredCondition(h)
			if c == nil || c.Reason != v1alpha1.AcquiredWaiting || c.Message != tc.want {
				t.Fatalf("condition %+v, want %q", c, tc.want)
			}
			if acquisitionDue(h, acct, now) || inspectionDue(h, now) {
				t.Error("meshi logs in by itself")
			}
			// neither when the acquisition is off
			acct.Spec.Acquisition, acct.Status.Acquisition = nil, nil
			syncAcquired(h, acct, opts, now)
			if due := inspectionDue(h, now); due || v1alpha1.AcquiredCondition(h).Reason != v1alpha1.AcquiredNotRequired || !v1alpha1.WasThereBefore(h) {
				t.Errorf("acquisition off: inspection due %v, status %+v", due, h.Status)
			}
		})
	}
}

// TestOldServersKeyRefused: a look that the server refuses names the ways
// on, and none of them is meshi's own: it does not come back by itself.
func TestOldServersKeyRefused(t *testing.T) {
	t.Parallel()
	mine, other := startSSH(t, ""), startSSH(t, inspecttest.AcquireAMDRyzenNVMe)
	g := newGate(t, nil, auto, nil)
	server := gateServer(101)
	server.IPv4 = other.Host
	g.cloud.AddServer(server)
	g.discover(101)
	g.logsInTo(mine)
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Inspection.Port = int32(other.Port) })
	key := "the server does not hold the account's key " + sshFingerprint(mine) + ": add the account's public key (on the account's card) to root's authorized_keys, "
	want := key + "enter this server's own login, or look at it through the rescue system (acquire-rescue), which restarts it"
	g.ask(101, v1alpha1.ActionInspect, nil)
	g.run(101)
	h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || op.Message != want || h.Status.Inspection.LastError != want || v1alpha1.LookedAt(h) {
		t.Errorf("last operation %+v, inspection %+v", op, h.Status.Inspection)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonLoginRefused); err != nil {
		t.Error(err)
	}
	seen := len(other.Attempts())
	g.untouched(101)

	// Nor does meshi try the acquisition again that a person asked for.
	g.ask(101, v1alpha1.ActionAcquire, nil)
	g.run(101)
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredFailed, key+"acquire it through the rescue system, or accept the host")
	now := len(other.Attempts())
	if now == seen {
		t.Error("the acquisition did not ask the server")
	}
	g.untouched(101)
	if got := len(other.Attempts()); got != now {
		t.Errorf("%d logins that nobody asked for", got-now)
	}

	// With the key on the server, the same request goes through. The host no
	// longer says why the acquisition failed, as that is over, and waits for
	// the person again. The record keeps it.
	other.Authorize(mine.ClientSigner.PublicKey())
	g.ask(101, v1alpha1.ActionInspect, nil)
	g.run(101)
	h = g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting)
	if c := v1alpha1.AcquiredCondition(h); c.Message != lookedAt || !v1alpha1.LookedAt(h) || meta.IsStatusConditionFalse(h.Status.Conditions, v1alpha1.ConditionInspected) {
		t.Errorf("condition %+v, last operation %+v", c, h.Status.LastOperation)
	}
	if rec := h.Status.Acquisition; rec.Result != v1alpha1.AcquisitionFailed || rec.FailedAt == nil || !strings.HasPrefix(rec.Message, key) {
		t.Errorf("record %+v", rec)
	}
	g.untouched(101)
}

// TestArrivalLookAfterFailure: a look has only a host wait again whose server
// was there before, and only while the account's acquisition is on.
func TestArrivalLookAfterFailure(t *testing.T) {
	for _, tc := range []struct {
		name, arrival, reason string
		off                   bool
		want                  string
	}{
		{name: "there before", arrival: v1alpha1.ArrivalBefore, reason: v1alpha1.AcquiredFailed, want: v1alpha1.AcquiredWaiting},
		{name: "came later", reason: v1alpha1.AcquiredFailed, want: v1alpha1.AcquiredFailed},
		{name: "ruled out", arrival: v1alpha1.ArrivalBefore, reason: v1alpha1.AcquiredRuledOut, want: v1alpha1.AcquiredRuledOut},
		{name: "acquired", arrival: v1alpha1.ArrivalBefore, reason: v1alpha1.AcquiredAcquired, want: v1alpha1.AcquiredAcquired},
		{name: "acquisition off", arrival: v1alpha1.ArrivalBefore, reason: v1alpha1.AcquiredFailed, off: true, want: v1alpha1.AcquiredFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGate(t, []int{101}, nil, nil)
			g.cameLater()
			g.discover(101)
			g.setHost(101, func(h *v1alpha1.MeshiHost) {
				acquisitionRecord(h).Arrival = tc.arrival
				setAcquired(h, tc.reason, "as it was", g.clock.Now())
			})
			if tc.off {
				g.setAcquisition(false)
			}
			g.ask(101, v1alpha1.ActionInspect, nil)
			g.run(101)
			h := g.host(101)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || acquiredReason(h) != tc.want {
				t.Errorf("condition %+v, want %s; last operation %+v", v1alpha1.AcquiredCondition(h), tc.want, op)
			}
		})
	}
}

// TestOldServerAccepted: a host taken without a look stays one that a person
// looks at first.
func TestOldServerAccepted(t *testing.T) {
	t.Parallel()
	g := newGate(t, []int{101}, auto, nil)
	g.discover(101)
	g.ask(101, v1alpha1.ActionAccept, map[string]string{v1alpha1.ParamNote: "known"})
	g.run(101)
	g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredOverridden, "accepted by ops: known")
	g.untouched(101)
}

// TestAccountFromBeforeTheUpdate: an account whose acquisition an earlier
// meshi turned on goes on as it did: its hosts have no arrival, Available
// ones stay so, and the others meshi acquires by itself.
func TestAccountFromBeforeTheUpdate(t *testing.T) {
	ids := []int{101, 102, 103}
	g := newGate(t, ids, auto, nil)
	g.cameLater()
	g.discover(ids...)
	g.sync()
	g.run(101)
	g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	g.setHost(102, func(h *v1alpha1.MeshiHost) {
		setAcquired(h, v1alpha1.AcquiredGrandfathered, "the host was Available when the account's acquisition was turned on", g.clock.Now())
		h.Status.Phase = v1alpha1.HostAvailable
	})
	g.changeHost(102, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
	g.clock.Add(time.Minute)
	g.sync()
	if got := g.arrivals(ids...); !slices.Equal(got, []string{"", "", ""}) {
		t.Errorf("arrivals %v", got)
	}
	if a, b := g.requested(102), g.requested(103); a != "inspect by meshi" || b != "acquire by meshi" {
		t.Errorf("requested %q and %q", a, b)
	}
	g.run(102)
	g.run(103)
	g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	g.want(102, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
	g.want(103, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	if len(g.asked) != 3 || len(g.eventsOf(EventHostsLeft)) != 0 {
		t.Errorf("logged in to %v", g.asked)
	}
}

// TestArrivalSwitch: turned on, the acquisition marks every host, whatever it
// is, and takes nothing from one that was in the pool; the mark stays when it
// is turned off. Turned on again it counts the servers that came meanwhile.
func TestArrivalSwitch(t *testing.T) {
	t.Parallel()
	const available, claimed, maintenance, archived, held, missing, later = 101, 102, 103, 104, 105, 106, 107
	ids := []int{available, claimed, maintenance, archived, held, missing}
	g := newGate(t, ids, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(ids...)
	if got := g.arrivals(ids...); slices.Contains(got, v1alpha1.ArrivalBefore) {
		t.Fatalf("arrivals without acquisition: %v", got)
	}
	g.changeHost(claimed, func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "m"}
	})
	g.changeHost(maintenance, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true })
	g.changeHost(archived, func(h *v1alpha1.MeshiHost) {
		h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare", ArchivedBy: "ops", ArchivedAt: metav1.NewTime(g.clock.Now())}
	})
	g.changeHost(held, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} })
	server, _ := g.cloud.Server(missing)
	g.cloud.RemoveServer(missing)
	g.sync()

	// The automatic inspections come with the acquisition: they start on no
	// server that nobody has looked at.
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Inspection.Auto = true })
	g.setAcquisition(true)
	// a sync that does not reach every host has the next one mark them all
	g.failStatus = cloudHost(available)
	g.sync()
	if got := g.arrivals(available, maintenance); !slices.Equal(got, []string{"", "Before"}) {
		t.Errorf("arrivals after a failed write: %q", got)
	}
	g.failStatus = ""
	g.sync()
	if got := g.arrivals(ids...); slices.Contains(got, "") {
		t.Fatalf("arrivals %q, want all marked", got)
	}
	g.want(available, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
	g.want(claimed, v1alpha1.HostClaimed, v1alpha1.AcquiredWaiting, "the host is claimed: it waits until the cluster gives it back")
	g.want(maintenance, v1alpha1.HostMaintenance, v1alpha1.AcquiredWaiting, lookFirst)
	g.want(archived, v1alpha1.HostArchived, v1alpha1.AcquiredWaiting, "the host is archived: it waits until it is restored")
	g.want(held, v1alpha1.HostHeld, v1alpha1.AcquiredWaiting, "it waits until it is released")
	g.want(missing, v1alpha1.HostMissing, v1alpha1.AcquiredNotRequired)
	g.untouched(ids...)

	// Listed again, restored, released, out of maintenance: a person looks
	// first.
	g.cloud.AddServer(server)
	g.changeHost(claimed, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = nil })
	g.changeHost(maintenance, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false })
	g.changeHost(archived, func(h *v1alpha1.MeshiHost) { h.Spec.Archive = nil })
	g.changeHost(held, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
	g.untouched(ids...)
	for _, id := range ids[1:] {
		g.want(id, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst)
	}

	// Off: every host is free, and the servers are still ones that nobody
	// looked at. One that a person looked at, or that comes, is as any other.
	g.setAcquisition(false)
	g.untouched(ids...)
	g.want(maintenance, v1alpha1.HostAvailable, v1alpha1.AcquiredNotRequired)
	g.cloud.AddServer(gateServer(later))
	g.discover(later)
	g.sync()
	if got := g.requestedOf(append(ids, later)...); !slices.Equal(got, []int{later}) {
		t.Errorf("requested of %v", got)
	}
	g.run(later)
	g.want(later, v1alpha1.HostAvailable, v1alpha1.AcquiredNotRequired)
	if got := g.arrivals(later); got[0] != "" {
		t.Errorf("a server that came with acquisition off: %q", got)
	}

	// On again: the one that came meanwhile was there before, too, and stays
	// Available as the others.
	g.setAcquisition(true)
	g.sync()
	if got := g.arrivals(append(ids, later)...); slices.Contains(got, "") {
		t.Errorf("arrivals %q", got)
	}
	for _, id := range append(ids, later) {
		g.want(id, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
	}
}

// TestArrivalOfAcquired: a host that meshi acquired stays acquired when the
// account's acquisition is turned off and on.
func TestArrivalOfAcquired(t *testing.T) {
	g := newGate(t, []int{101}, nil, nil)
	g.cameLater()
	g.discover(101)
	g.sync()
	g.run(101)
	g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	g.setAcquisition(false)
	g.sync()
	g.setAcquisition(true)
	g.sync()
	h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
	if rec := h.Status.Acquisition; rec.Arrival != v1alpha1.ArrivalBefore || rec.Result != v1alpha1.AcquisitionAcquired {
		t.Errorf("record %+v", rec)
	}
}

// TestArrivalPausedAccount: a paused account marks nothing, and nothing is
// logged in to; the first sync once it is resumed finds the servers there.
func TestArrivalPausedAccount(t *testing.T) {
	t.Parallel()
	g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(101)
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused, s.Inspection.Auto = true, true })
	g.setAcquisition(true)
	g.sync()
	if got := g.arrivals(101); got[0] != "" || g.account().Status.Acquisition != nil {
		t.Errorf("a paused account marked its host: %q, %+v", got, g.account().Status.Acquisition)
	}
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated, h.Status.Phase = nil, v1alpha1.HostPending })
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false })
	g.discover(101)
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst)
	g.untouched(101)
	// paused again, a person's request waits as any other's
	g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
	g.ask(101, v1alpha1.ActionInspect, nil)
	g.run(101)
	if op := g.host(101).Status.LastOperation; op.Action != v1alpha1.ActionInspect || op.State != v1alpha1.OperationPending || len(g.asked) != 0 {
		t.Errorf("last operation %+v, logged in to %v", op, g.asked)
	}
}

// TestArrivalAccountAddedAgain: an account that was deleted with its hosts
// and added again finds its servers there, also those that meshi acquired
// before, and an archived host that it kept.
func TestArrivalAccountAddedAgain(t *testing.T) {
	t.Parallel()
	ids := []int{101, 102}
	g := newGate(t, ids, auto, nil)
	g.cameLater()
	g.discover(ids...)
	g.sync()
	g.run(101)
	g.run(102)
	g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredAcquired)
	g.changeHost(102, func(h *v1alpha1.MeshiHost) {
		h.Spec.Archive = &v1alpha1.HostArchive{Reason: "spare", ArchivedBy: "ops", ArchivedAt: metav1.NewTime(g.clock.Now())}
	})
	g.run(102) // it no longer belongs to its account
	acct := g.account()
	for _, o := range []client.Object{g.host(101), acct} {
		if err := g.c.Delete(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.accounts.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(acct)}); err != nil {
		t.Fatal(err)
	}
	g.create(&v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: acct.Namespace, Name: acct.Name}, Spec: acct.Spec})
	g.discover(101)
	if got := g.arrivals(ids...); !slices.Equal(got, []string{"Before", "Before"}) {
		t.Errorf("arrivals %q", got)
	}
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst)
	g.want(102, v1alpha1.HostArchived, v1alpha1.AcquiredAcquired)
	g.untouched(ids...)
}

// TestArrivalAccountReplaced: an account that is deleted and made again at
// once (kubectl replace --force), whose first sync comes before Kubernetes has
// deleted the hosts of the old one: it does not take them for its own, and
// marks its own once it could make them.
func TestArrivalAccountReplaced(t *testing.T) {
	t.Parallel()
	ids := []int{101, 102}
	g := newGate(t, ids, auto, nil)
	g.discover(ids...)
	old := g.account()
	if err := g.c.Delete(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	g.create(&v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: old.Namespace, Name: old.Name}, Spec: old.Spec})
	was := g.host(101).DeepCopy()
	g.sync()
	acct := g.account()
	want := "meshihost " + gateNamespace + "/" + cloudHost(101) + " still belongs to the account cloud-main that was deleted: it goes with that one, and a sync makes it anew"
	if c := meta.FindStatusCondition(acct.Status.Conditions, v1alpha1.ConditionSynced); c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, want) || acct.Status.Acquisition != nil {
		t.Errorf("Synced %+v, acquisition %+v", c, acct.Status.Acquisition)
	}
	if h := g.host(101); h.ResourceVersion != was.ResourceVersion {
		t.Errorf("the sync wrote a host of the old account: %+v", h.Status)
	}

	// The garbage collector deletes one host, and then the other: the cache
	// still shows both the first time.
	g.behind()
	for _, id := range ids {
		if err := g.c.Delete(context.Background(), g.host(id)); err != nil {
			t.Fatal(err)
		}
		g.sync()
		g.caughtUp()
	}
	if acct := g.account(); acct.Status.Acquisition == nil || acct.Status.Acquisition.EnabledSince == nil {
		t.Errorf("status %+v", acct.Status)
	}
	for _, id := range ids {
		g.run(id)
		if h := g.want(id, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst); metav1.GetControllerOf(h).UID != acct.UID || !v1alpha1.WasThereBefore(h) {
			t.Errorf("%s: owner %+v, record %+v", h.Name, metav1.GetControllerOf(h), h.Status.Acquisition)
		}
	}
	g.untouched(ids...)
}

// TestArrivalAccountReplacedClaimed: a host that a cluster has outlives its account, and
// an account of the same name that is made then says what it waits for. The others are
// its own.
func TestArrivalAccountReplacedClaimed(t *testing.T) {
	t.Parallel()
	ids := []int{101, 102}
	g := newGate(t, ids, auto, nil)
	g.discover(ids...)
	g.changeHost(101, func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
	})
	g.run(101) // (it gets the finalizer of a claim)
	old := g.account()
	for _, o := range []client.Object{old, g.host(102), g.host(101)} {
		if err := g.c.Delete(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	g.create(&v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: old.Namespace, Name: old.Name}, Spec: old.Spec})
	was := g.host(101).DeepCopy()
	g.sync()
	acct := g.account()
	want := "meshihost " + gateNamespace + "/" + cloudHost(101) + " still belongs to the account cloud-main that was deleted: a cluster has it, and it goes once it was given back, and a sync makes it anew"
	if c := meta.FindStatusCondition(acct.Status.Conditions, v1alpha1.ConditionSynced); c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, want) {
		t.Errorf("Synced %+v", c)
	}
	if h := g.host(101); h.ResourceVersion != was.ResourceVersion || h.DeletionTimestamp.IsZero() {
		t.Errorf("the claimed host: deleted %v, %+v", h.DeletionTimestamp, h.Status)
	}
	if h := g.host(102); metav1.GetControllerOf(h).UID != acct.UID {
		t.Errorf("the other host belongs to %+v", metav1.GetControllerOf(h))
	}
	g.run(102)
	g.untouched(ids...)
}

// TestArrivalAccountReplacedDuringSync: the last sync of an account that is
// deleted and made again while it runs writes nothing to the new account,
// which then has a first sync of its own.
func TestArrivalAccountReplacedDuringSync(t *testing.T) {
	t.Parallel()
	ids := []int{101, 102}
	g := newGate(t, ids, auto, nil)
	g.discover(ids...)
	old := g.account()
	// The sync has something to write: its time.
	g.clock.Add(time.Minute)
	g.behind()
	for _, o := range []client.Object{g.host(101), g.host(102), g.account()} {
		if err := g.c.Delete(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	g.create(&v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: old.Namespace, Name: old.Name}, Spec: old.Spec})
	if _, err := g.accounts.sync(context.Background(), old, time.Hour); err != nil {
		t.Errorf("the sync of the old account: %v", err)
	}
	if st := g.account().Status; !reflect.DeepEqual(st, v1alpha1.MeshiAccountStatus{}) {
		t.Errorf("the new account has the status of the old one: %+v", st)
	}
	g.caughtUp()
	g.discover(ids...)
	if got := g.arrivals(ids...); !slices.Equal(got, []string{"Before", "Before"}) {
		t.Errorf("arrivals %q", got)
	}
	g.untouched(ids...)
}

// TestArrivalPartialListing: a listing that left out kinds of servers says
// nothing of the hosts it does not have, but that they are there: one that was
// Available stays so, also once a later listing has it. Later ones mark
// nothing.
func TestArrivalPartialListing(t *testing.T) {
	g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = nil }, nil)
	g.discover(101)
	g.setAcquisition(true)
	sync := func() {
		t.Helper()
		if hosts, created, missing, errs := g.accounts.syncHosts(context.Background(), g.account(), nil, g.clock.Now(), false, nil); len(hosts) != 1 || created+missing != 0 || errs != nil {
			t.Fatalf("%d hosts, %d created, %d missing, %v", len(hosts), created, missing, errs)
		}
	}
	g.cameLater()
	sync()
	if got := g.arrivals(101); got[0] != "" {
		t.Errorf("arrival %q after the first sync", got[0])
	}
	acct := g.account()
	acct.Status.Acquisition = nil
	if err := g.c.Status().Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	g.failStatus = cloudHost(101)
	if _, _, _, errs := g.accounts.syncHosts(context.Background(), g.account(), nil, g.clock.Now(), false, nil); len(errs) != 1 {
		t.Errorf("a mark that could not be written: %v", errs)
	}
	g.failStatus = ""
	sync()
	h := g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
	if !v1alpha1.WasThereBefore(h) || !meta.IsStatusConditionTrue(h.Status.Conditions, v1alpha1.ConditionListed) {
		t.Errorf("status %+v", h.Status)
	}
	g.cameLater()
	g.sync()
	g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
	if len(g.asked) != 0 {
		t.Errorf("logged in to %v", g.asked)
	}
}

// TestArrivalRequestedBefore: an inspection or an acquisition that meshi
// asked for by itself before the server was marked does not log in to it any
// more, and one that somebody asked for does.
func TestArrivalRequestedBefore(t *testing.T) {
	t.Parallel()
	t.Run("an inspection", func(t *testing.T) {
		g := newGate(t, []int{101, 102}, func(a *v1alpha1.MeshiAccount) {
			a.Spec.Acquisition = nil
			auto(a)
		}, nil)
		g.discover(101, 102)
		g.sync()
		if got := g.requestedOf(101, 102); !slices.Equal(got, []int{101, 102}) {
			t.Fatalf("requested of %v", got)
		}
		g.setHost(102, func(h *v1alpha1.MeshiHost) { h.Status.Phase, h.Status.DetailsUpdated = v1alpha1.HostPending, nil })
		g.setAcquisition(true)
		g.sync()
		g.setHost(102, func(h *v1alpha1.MeshiHost) { h.Status.DetailsUpdated = ptrTime(g.clock.Now()) })
		g.run(101)
		g.run(102)
		for _, id := range []int{101, 102} {
			h := g.host(id)
			if op := h.Status.LastOperation; op.Action != v1alpha1.ActionInspect || op.State != v1alpha1.OperationSucceeded || op.Message != skipped+lookFirst {
				t.Errorf("%s: last operation %+v", h.Name, op)
			}
		}
		if len(g.asked) != 0 {
			t.Errorf("logged in to %v", g.asked)
		}
	})
	t.Run("an inspection that waited, before the sync", func(t *testing.T) {
		// The change of the account wakes the hosts whose operation waits,
		// and the sync asks the ISP first.
		g := newGate(t, []int{101, 102, 103}, func(a *v1alpha1.MeshiAccount) {
			a.Spec.Acquisition = nil
			auto(a)
		}, nil)
		ids := []int{101, 102, 103}
		g.discover(ids...)
		g.sync()
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = true })
		for _, id := range ids {
			g.run(id)
		}
		g.ask(102, v1alpha1.ActionInspect, nil)
		g.setHost(103, func(h *v1alpha1.MeshiHost) { h.Status.Hardware.Source = v1alpha1.HardwareSourceSSH })
		g.changeAccount(func(s *v1alpha1.MeshiAccountSpec) { s.Paused = false })
		g.setAcquisition(true)
		for _, id := range ids {
			g.run(id)
		}
		// what somebody asked for runs, and so does the one on a server that
		// was looked at
		if op := g.host(101).Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != skipped+"no sync has gone through since the account's acquisition was turned on" {
			t.Errorf("last operation %+v", op)
		}
		if want := []string{gateServer(102).IPv4, gateServer(103).IPv4}; !slices.Equal(g.asked, want) {
			t.Errorf("logged in to %v, want %v", g.asked, want)
		}
		g.sync()
		g.want(101, v1alpha1.HostAvailable, v1alpha1.AcquiredGrandfathered)
		g.untouched(ids...)
	})
	t.Run("an acquisition", func(t *testing.T) {
		g := newGate(t, []int{101}, nil, nil)
		g.cameLater()
		g.discover(101)
		g.sync()
		if got := g.requested(101); got != "acquire by meshi" {
			t.Fatalf("requested %q", got)
		}
		g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Acquisition.Arrival = v1alpha1.ArrivalBefore })
		g.run(101)
		g.run(101)
		h := g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst)
		if op := h.Status.LastOperation; op.Message != skipped+lookFirst || len(g.asked) != 0 {
			t.Errorf("last operation %+v, logged in to %v", op, g.asked)
		}
	})
	t.Run("a host that no sync has marked yet", func(t *testing.T) {
		// an earlier meshi knew no mark, its first sync with acquisition on
		// did not write every host, and another account's sync has the queue
		// look
		g := newGate(t, []int{101, 102}, nil, nil)
		g.failStatus = cloudHost(102)
		g.discover(101)
		g.failStatus = ""
		g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Acquisition.Arrival = "" })
		h := g.host(101)
		if g.account().Status.Acquisition != nil || h.Status.Power != v1alpha1.PowerOn || h.Status.Addresses.IPv4 == "" || h.Status.DetailsUpdated == nil {
			t.Fatalf("account %+v, host %+v", g.account().Status, h.Status)
		}
		g.admit()
		g.run(101)
		if got := g.requested(101); got != "" || len(g.asked) != 0 {
			t.Errorf("requested %q, logged in to %v", got, g.asked)
		}
		g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "no sync has gone through since the account's acquisition was turned on")
		g.untouched(101)
		g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, lookFirst)
	})
}

// TestArrivalOnServer: through the suite's manager, on a server that takes
// the account's key and on one that takes a login of its own only: meshi logs
// in to neither until somebody asks, and to a server that comes later by
// itself.
func TestArrivalOnServer(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd := startSSH(t, inspecttest.AcquireCloudVM)
	sshd.SetDisks(inspecttest.DisksEmptyRunning)
	stranger := startSSH(t, inspecttest.AcquireCloudVM)
	stranger.SetPassword(ownPassword)
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	server := func(id int64) fakehetzner.CloudServer {
		return fakehetzner.CloudServer{ID: id, Name: fmt.Sprintf("node-%d", id), Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"}
	}
	const known, own, later = 53000051, 53000052, 53000053
	cloud := s.cloudAccount(t, ns, "cloud-main", []fakehetzner.CloudServer{server(known), server(own)}, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port), Auto: true}
	})
	s.waitSettled(t, ns, "cloud-main", 2)
	waits := func(id int, reason, message string) *v1alpha1.MeshiHost {
		t.Helper()
		return s.waitHost(t, ns, cloudHost(id), message, func(h *v1alpha1.MeshiHost) error {
			if c := v1alpha1.AcquiredCondition(h); c == nil || c.Reason != reason || c.Message != message || !v1alpha1.WasThereBefore(h) || h.Status.Phase != v1alpha1.HostPending {
				return fmt.Errorf("phase %s, condition %+v, record %+v", h.Status.Phase, c, h.Status.Acquisition)
			}
			return nil
		})
	}
	waits(known, v1alpha1.AcquiredWaiting, lookFirst)
	waits(own, v1alpha1.AcquiredWaiting, lookFirst)
	if e := s.waitEvent(t, ns, "cloud-main", EventHostsLeft); e.Type != corev1.EventTypeNormal || !strings.HasPrefix(e.Note, "2 servers were there before") {
		t.Errorf("event %+v", e)
	}
	for range 3 {
		s.syncAndWait(t, ns, "cloud-main")
	}

	// the server with a login of its own refuses the account's key
	s.changeHost(t, ns, cloudHost(own), func(h *v1alpha1.MeshiHost) { h.Spec.Login = &v1alpha1.HostLogin{Port: int32(stranger.Port)} })
	h := s.waitOperation(t, ns, cloudHost(own), s.requestOperation(t, ns, cloudHost(own), v1alpha1.ActionInspect, false))
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "enter this server's own login, or look at it through the rescue system (acquire-rescue), which restarts it") {
		t.Errorf("last operation %+v", op)
	}
	s.giveLogin(t, types.NamespacedName{Namespace: ns, Name: cloudHost(own)},
		v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, Port: int32(stranger.Port), HostKey: stranger.HostKeyFingerprint()}, ownPassword)
	for range 2 {
		s.syncAndWait(t, ns, "cloud-main")
	}
	if a, b := attempts(sshd, 0), attempts(stranger, 0); a != "" || strings.Contains(b, "password") {
		t.Errorf("the servers saw %q and %q", a, b)
	}
	s.waitOperation(t, ns, cloudHost(own), s.requestOperation(t, ns, cloudHost(own), v1alpha1.ActionInspect, false))
	waits(own, v1alpha1.AcquiredWaiting, lookedAt)
	h = s.waitOperation(t, ns, cloudHost(known), s.requestOperation(t, ns, cloudHost(known), v1alpha1.ActionAcquire, false))
	if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredAcquired {
		t.Errorf("phase %s, condition %+v, last operation %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h), h.Status.LastOperation)
	}

	cloud.AddServer(server(later))
	s.syncAndWait(t, ns, "cloud-main")
	s.waitAddress(t, ns, cloudHost(later))
	eventually(t, "the later server acquired", func() error {
		s.syncAndWait(t, ns, "cloud-main")
		h, err := s.getHost(ns, cloudHost(later))
		if err != nil {
			return err
		}
		if acquiredReason(h) != v1alpha1.AcquiredAcquired || v1alpha1.WasThereBefore(h) || h.Status.LastOperation.RequestedBy != RequestedBy {
			return fmt.Errorf("condition %+v, record %+v, last operation %+v", v1alpha1.AcquiredCondition(h), h.Status.Acquisition, h.Status.LastOperation)
		}
		return nil
	})
	waits(own, v1alpha1.AcquiredWaiting, lookedAt)
	s.noSecretIn(t, ns, cloudHost(own), ownPassword)
}

// TestArrivalInRescue: a person looks at a server that was there before
// through the rescue system, and takes it with that; the operation's steps
// keep the mark, and nothing else logs in to it.
func TestArrivalInRescue(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			d := s.rescueHost(t, rescueSetup{typ: typ,
				account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true} },
				host: func(h *v1alpha1.MeshiHost) {
					h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore}
					setAcquired(h, v1alpha1.AcquiredWaiting, lookFirst, time.Now())
					h.Status.Phase = v1alpha1.HostPending
				},
			})
			req := d.request(false)
			h := d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("last operation %+v", op)
			}
			if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredAcquired || !v1alpha1.WasThereBefore(h) || !v1alpha1.LookedAt(h) {
				t.Errorf("phase %s, record %+v", h.Status.Phase, h.Status.Acquisition)
			}
		})
	}
}

// TestArrivalRescueCancelled: a person who cancels an acquisition through the
// rescue system has the host wait as before, for a person. What a cleanup that
// did not finish left behind it says instead, why the acquisition failed where
// nobody cancelled it, and so does a host whose server came later.
func TestArrivalRescueCancelled(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name, arrival string
		late, fails   bool
		reason        string
		message       string
	}{
		{name: "there before", arrival: v1alpha1.ArrivalBefore, reason: v1alpha1.AcquiredWaiting, message: lookFirst},
		{name: "cleanup not finished", arrival: v1alpha1.ArrivalBefore, late: true, reason: v1alpha1.AcquiredFailed, message: "cleanup did not finish"},
		{name: "not cancelled", arrival: v1alpha1.ArrivalBefore, fails: true, reason: v1alpha1.AcquiredFailed, message: "it ended with exit status 1"},
		{name: "came later", reason: v1alpha1.AcquiredFailed, message: "cancelled: the request was removed while acquire-rescue ran"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := s.rescueHost(t, rescueSetup{typ: robotType,
				account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true} },
				host: func(h *v1alpha1.MeshiHost) {
					h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: tc.arrival}
					setAcquired(h, v1alpha1.AcquiredWaiting, "waits", time.Now())
					h.Status.Phase = v1alpha1.HostPending
				},
			})
			if tc.fails {
				d.output, d.status = "", 1
			}
			d.request(false)
			ends := "cancelled: "
			if tc.fails {
				ends = "collect of acquire-rescue failed: "
			} else {
				d.run(v1alpha1.StepCollect)
				d.removeRequest()
			}
			if tc.late {
				d.once()
				if op := d.op(); op.Cleanup == nil {
					t.Fatalf("no cleanup: %+v", op)
				}
				d.clock.Add(CleanupTimeout + time.Minute)
			}
			h := d.run("")
			c := v1alpha1.AcquiredCondition(h)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, ends) || c.Reason != tc.reason || !strings.Contains(c.Message, tc.message) {
				t.Errorf("condition %+v, last operation %+v", c, op)
			}
			if rec := h.Status.Acquisition; h.Status.Phase != v1alpha1.HostPending || rec.Result != v1alpha1.AcquisitionFailed || !strings.HasPrefix(rec.Message, ends) {
				t.Errorf("phase %s, record %+v", h.Status.Phase, rec)
			}
		})
	}
}

// TestArrivalInstall: a server that was there before, looked at, decided
// about and taken gets an operating system as any other.
func TestArrivalInstall(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType,
		account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true} },
		host: func(h *v1alpha1.MeshiHost) {
			h.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalBefore}
			setAcquired(h, v1alpha1.AcquiredAcquired, "every check passed", time.Now())
		},
	})
	d.keepSurvey()
	d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("last operation %+v", op)
	}
	if !v1alpha1.WasThereBefore(h) || acquiredReason(h) != v1alpha1.AcquiredAcquired {
		t.Errorf("record %+v, condition %+v", h.Status.Acquisition, v1alpha1.AcquiredCondition(h))
	}
}

// TestArrivalOnAnOlderCRD: on a cluster whose MeshiHost CRD predates
// status.acquisition.arrival, turning the acquisition on fails with the CRD's
// name, and nothing is logged in to. An account whose acquisition was on
// before goes on.
func TestArrivalOnAnOlderCRD(t *testing.T) {
	old := needSuite(t).withOlderHosts(t, func(schema map[string]any) {
		acquisition := schema["status"].(map[string]any)["properties"].(map[string]any)["acquisition"].(map[string]any)["properties"].(map[string]any)
		if _, ok := acquisition["arrival"]; !ok {
			t.Fatal("the CRD has no status.acquisition.arrival to take away")
		}
		delete(acquisition, "arrival")
	})
	ns := old.namespace(t)
	sshd := startSSH(t, inspecttest.AcquireCloudVM)
	old.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	servers := []fakehetzner.CloudServer{
		{ID: 53000061, Name: "node-1", Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"},
		{ID: 53000062, Name: "node-2", Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"},
	}
	old.cloudAccount(t, ns, "cloud-main", servers, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port), Auto: true}
	})
	r := old.directAccounts(t, interceptor.Funcs{}, events.NewFakeRecorder(100))
	key := types.NamespacedName{Namespace: ns, Name: "cloud-main"}
	sync := func() *v1alpha1.MeshiAccount {
		t.Helper()
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
		acct, err := old.getAccount(ns, key.Name)
		if err != nil {
			t.Fatal(err)
		}
		return acct
	}
	acct := sync()
	c := meta.FindStatusCondition(acct.Status.Conditions, v1alpha1.ConditionSynced)
	want := "updating the hosts failed: the MeshiHost CRD in the cluster (meshihosts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know status.acquisition.arrival"
	if c == nil || c.Status != metav1.ConditionFalse || !strings.HasPrefix(c.Message, want) || strings.Count(c.Message, "is older than meshi") != 1 || acct.Status.Acquisition != nil {
		t.Errorf("Synced %+v, acquisition %+v", c, acct.Status.Acquisition)
	}
	acct.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{EnabledSince: ptrTime(time.Now())}
	if err := old.c.Status().Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	old.requestSync(t, ns, key.Name)
	if c := meta.FindStatusCondition(sync().Status.Conditions, v1alpha1.ConditionSynced); c.Status != metav1.ConditionTrue {
		t.Errorf("Synced %+v of an account whose acquisition was on before", c)
	}
	if got := attempts(sshd, 0); got != "" {
		t.Errorf("the server saw %q", got)
	}
}

// TestArrivalError: which refusals are the CRD's.
func TestArrivalError(t *testing.T) {
	refused := errors.New("the API server did not answer")
	if err := arrivalError(refused); !errors.Is(err, refused) || errors.Is(err, errArrivalUnknown) {
		t.Errorf("got %v", err)
	}
	if err := arrivalError(nil); err != nil {
		t.Errorf("got %v", err)
	}
}
