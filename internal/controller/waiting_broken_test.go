// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/elliptic"
	"fmt"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of a server in the rescue system whose way there is broken for a
// while.

// What the way to a server does with a connection.
const (
	wayOpen int32 = iota
	// waySilent: nothing answers.
	waySilent
	// wayNoKey: something takes it and closes it, before a host key.
	wayNoKey
	// wayStranger: another system takes it, with a host key that nobody knows.
	wayStranger
)

// ways has the way to the server, as it is, do what the value says with every
// connection from then on.
func (d *rescueHost) ways() *atomic.Int32 {
	d.t.Helper()
	var how atomic.Int32
	way := d.dial
	_, stranger := serverWithCurve(d.t, elliptic.P256())
	d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch how.Load() {
		case waySilent:
			return nil, dialError(network, syscall.EHOSTUNREACH)
		case wayNoKey:
			here, there := net.Pipe()
			_ = there.Close()
			return here, nil
		case wayStranger:
			return stranger(ctx, network, addr)
		}
		return way(ctx, network, addr)
	}
	d.restart()
	return &how
}

// TestWaitingHeldThroughSilence: a move of a server that is in use failed in a
// rescue system that refuses the key. The way there is broken as somebody checks,
// however long after. Nobody asked for a restart, so that this ends nothing: the
// next check sends no password to that rescue system.
func TestWaitingHeldThroughSilence(t *testing.T) {
	s := needSuite(t)
	for name, how := range map[string]int32{"nothing answers": waySilent, "no host key": wayNoKey} {
		for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
			t.Run(name+", "+action, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: cloudType, host: ownKeyUnknown, account: func(a *v1alpha1.MeshiAccount) {
					a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "rescue-password"}
				}})
				s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: ownPassword})
				d.readable()
				d.waiting()
				d.move(v1alpha1.ThenBack)
				d.run("")
				d.clock.Add(time.Hour)
				d.lockedOut(v1alpha1.ThenWait)
				d.expectServer(installtest.SystemRescue)
				was := d.host().Status.Waiting
				if was.Runs != v1alpha1.WaitingRunsLeaving {
					t.Fatalf("the host says %+v", was)
				}
				passwords := d.refuser()
				way := d.ways()
				d.clock.Add(24 * time.Hour)
				way.Store(how)
				w := d.check(action).Status.Waiting
				if w.Runs != was.Runs || w.Message != was.Message || !w.Since.Equal(&was.Since) {
					t.Errorf("the host says %+v, before %+v", w, was)
				}
				way.Store(wayOpen)
				for range 2 {
					d.clock.Add(time.Hour)
					d.check(action)
				}
				if n := passwords.Load(); n != 0 {
					t.Errorf("the rescue system got the password %d times", n)
				}
			})
		}
	}
}

// TestWaitingBackHangs: a server is to start from its disks, and its rescue system
// takes connections and shows no host key as meshi looks for it. meshi sends it no
// reset, as its own system may run, and the host does not say that it started from
// its disks.
func TestWaitingBackHangs(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, waits := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, waits %t", typ, waits), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.readable()
				d.waiting()
				if !waits {
					d.move(v1alpha1.ThenBack)
					d.run("")
					d.clock.Add(time.Hour)
				}
				way := d.ways()
				req := d.move(v1alpha1.ThenBack)
				d.run(v1alpha1.StepBootBack)
				d.clock.Add(3 * time.Minute)
				way.Store(wayNoKey)
				h := d.run("")
				d.expectServer(installtest.SystemRescue)
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsLeaving || w.By != "admin" || w.OperationID != req.ID ||
					w.Message != "admin asked to start it from its disks, and it runs a system that meshi does not know: look at it, and check again" {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
				}
				d.clock.Add(time.Hour)
				d.check(v1alpha1.ActionInspect)
				if now := d.host().Status.Waiting; now.Runs != w.Runs || now.Message != w.Message {
					t.Errorf("the host says %+v, before %+v", now, w)
				}
				way.Store(wayOpen)
				if now := d.check(v1alpha1.ActionInspect).Status.Waiting; now.Runs != v1alpha1.WaitingRunsRescue || now.Message != leftThereText {
					t.Errorf("the host says %+v", now)
				}
			})
		}
	}
}

// TestWaitingBackOff: a server that went off after somebody asked for that is
// looked at in a rescue system, and is off again then. The host says that the
// rescue system went as it was off, and not that it started from its disks.
func TestWaitingBackOff(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.waiting()
			d.goesDownUnseen()
			d.move(v1alpha1.ThenBack)
			h := d.run("")
			d.expectServer(installtest.SystemOff)
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationSucceeded || w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Message != wasOffText || w.By != "" || !w.WentOff {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
		})
	}
}

// TestWaitingBackOffAnswered: the ISP said that the server is off, and the rescue
// system answered all the same. The operation takes it out of there and leaves it
// off, as the ISP said it was: the host says that.
func TestWaitingBackOffAnswered(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	at := metav1.NewTime(now.Add(-time.Minute))
	op := &v1alpha1.OperationStatus{ID: "op-1", Action: v1alpha1.ActionAcquireRescue, RequestedBy: "anna", State: v1alpha1.OperationSucceeded}
	h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{LastOperation: op, Waiting: &v1alpha1.HostWaiting{
		State: v1alpha1.WaitingNotThere, Runs: v1alpha1.WaitingRunsUnknown, By: "anna", OperationID: op.ID, Since: at,
	}}}
	rec := rescueRecord{
		Power: v1alpha1.PowerOff, ResetAt: &at, Back: &rescueBack{SentAt: &at, Done: true},
		Waited: &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Runs: v1alpha1.WaitingRunsRescue},
	}
	rec.endWaited(h, op, true, "started it from its disks", "", "", now)
	if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != "" || w.Message != "anna had it looked at in a fresh rescue system, and it is off again" {
		t.Errorf("the host says %+v", w)
	}
}

// TestWaitingInUseThenSilent: a move restarts a server that is in use, its own
// system runs again in place of the rescue system, and answers no more then. The
// host says that nothing answers there, and the next move that fails still leaves
// the server's own system running.
func TestWaitingInUseThenSilent(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.readable()
			d.waiting()
			d.move(v1alpha1.ThenBack)
			d.run("")
			d.clock.Add(time.Hour)
			way := d.ways()
			d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = true })
			req := d.move(v1alpha1.ThenWait)
			d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
			way.Store(waySilent)
			h := d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsLeaving || w.OperationID != req.ID ||
				w.Message != "a restart into the rescue system that admin asked for failed, and nothing answers there: look at it at its provider, and check again" {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
			way.Store(wayOpen)
			d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
			d.failsToMove(v1alpha1.ThenWait)
			d.expectServer(installtest.SystemRunning)
		})
	}
}
