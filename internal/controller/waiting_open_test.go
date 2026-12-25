// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of a server that an operation, or a power action, left in a system
// that nobody knows: what the host says of it, what ends that, and that the
// account's password does not go there meanwhile.

// TestWaitingPowerOnDoesNothing: a server runs a rescue system that refuses the
// account's key, and the ISP says that it is on. Switching it on does nothing to
// it, and the host goes on saying what it said: the next operation that fails does
// not start its old system.
func TestWaitingPowerOnDoesNothing(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, known := range []bool{true, false} {
			for _, look := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, own key known %t, a look %t", typ, known, look), func(t *testing.T) {
					t.Parallel()
					setup := rescueSetup{typ: typ}
					if !known {
						setup.host = ownKeyUnknown
					}
					d := s.rescueHost(t, setup)
					d.readable()
					d.waiting()
					was := d.lockedOut(v1alpha1.ThenWait).Status.Waiting
					d.ask(v1alpha1.ActionPowerOn, nil)
					h := d.run("")
					if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || !reflect.DeepEqual(w, was) {
						t.Errorf("ended %s: %s; the host says %+v, before %+v", op.State, op.Message, w, was)
					}
					d.clock.Add(time.Hour)
					if look {
						d.check(v1alpha1.ActionInspect)
					}
					d.expectLeft(d.failsToMove(v1alpha1.ThenWait), installtest.SystemRescue, was)
				})
			}
		}
	}
}

// tookBack is what somebody did with a server that waited, so that it does not
// wait any more.
var tookBack = map[string]struct {
	take func(*rescueHost)
	// off says that it is off then; runs is what the host says.
	off  bool
	runs v1alpha1.WaitingRuns
}{
	"switched off":           {take: func(d *rescueHost) { d.ask(v1alpha1.ActionPowerOffHard, nil); d.run("") }, off: true},
	"started from its disks": {take: func(d *rescueHost) { d.move(v1alpha1.ThenBack); d.run("") }},
	"reset": {take: func(d *rescueHost) {
		d.ask(v1alpha1.ActionReset, nil)
		d.run("")
		d.clock.Add(backLimit)
		d.check(v1alpha1.ActionInspect)
	}},
	"rebooted, and nobody looked": {take: func(d *rescueHost) { d.ask(v1alpha1.ActionReboot, nil); d.run("") }, runs: v1alpha1.WaitingRunsLeaving},
}

// TestWaitingLeftOpen: a server that waited once and is in use again, or off, is
// moved, and the move fails. Where that leaves it in a system that nobody knows,
// the host says so, and which operation it was: no login goes there, and
// switching it on changes nothing. The next move that fails starts it from its
// disks, as any server that was in use, but not one that was off. A server that
// is as before keeps what was said of it, unless that was open.
func TestWaitingLeftOpen(t *testing.T) {
	s := needSuite(t)
	for name, before := range tookBack {
		for _, typ := range bothTypes {
			for how, fail := range map[string]func(*rescueHost){
				"refuses the login": func(d *rescueHost) { d.lockedOut(v1alpha1.ThenWait) },
				"answers nothing":   func(d *rescueHost) { d.leaveUnseen(); d.srv.Cut(0) },
			} {
				t.Run(fmt.Sprintf("%s, %s, and the rescue system %s", typ, name, how), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ, host: ownKeyUnknown})
					d.readable()
					d.waiting()
					d.forgetOwnKeys()
					before.take(d)
					d.clock.Add(time.Minute)
					was := d.host().Status.Waiting
					if was.State != v1alpha1.WaitingNotThere || was.Runs != before.runs {
						t.Fatalf("the host says %+v", was)
					}
					drain(d.events)
					fail(d)
					home := map[bool]string{true: installtest.SystemOff, false: installtest.SystemRunning}[before.off]
					isHome := func(h *v1alpha1.MeshiHost, says string) {
						t.Helper()
						d.expectServer(home)
						d.expectTruth(h)
						if w := h.Status.Waiting; w.Runs != "" || w.OperationID != h.Status.LastOperation.ID ||
							w.Message != "a restart into the rescue system that admin asked for failed, and it was started from its disks"+says {
							t.Errorf("the host says %+v", w)
						}
					}
					h := d.host()
					op, w := h.Status.LastOperation, h.Status.Waiting
					if typ != cloudType || how != "refuses the login" {
						// (its own system may have run where the rescue system let nobody in)
						if ranSince(was); before.runs == "" && !reflect.DeepEqual(w, was) {
							t.Errorf("ended %s: %s; the host says %+v, before %+v", op.State, op.Message, w, was)
						}
						if d.expectServer(home); before.runs != "" {
							isHome(h, map[bool]string{true: ", and does not answer yet", false: " again"}[how == "answers nothing"])
						}
						return
					}
					runs, says := v1alpha1.WaitingRunsLeaving, "it runs a system that meshi does not know: look at it, and check again"
					if before.off {
						runs, says = v1alpha1.WaitingRunsUnknown, "it was off before and is on now, with a system that meshi does not know: look at it, and check again"
					}
					if op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Runs != runs || w.By != "admin" || w.OperationID != op.ID || !w.Since.Equal(op.FinishedAt) ||
						w.Message != "a restart into the rescue system that admin asked for failed, and "+says {
						t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
					}
					if said := append(d.seen, drain(d.events)...); slices.ContainsFunc(said, func(e string) bool { return strings.Contains(e, " "+EventLeftRescue+" ") && strings.Contains(e, says) }) {
						t.Errorf("events %q", said)
					}
					d.expectServer(installtest.SystemRescue)
					d.expectTruth(h)

					logins := d.watchLogins()
					for range 2 {
						d.clock.Add(time.Hour)
						h = d.check(v1alpha1.ActionInspect)
						if op, now := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationFailed || now.Runs != runs || now.OperationID != w.OperationID || !strings.HasSuffix(now.Message, unaskedText) || !now.Since.Equal(&w.Since) {
							t.Errorf("a look ended %s: %s; the host says %+v", op.State, op.Message, now)
						}
					}
					if targets, _ := logins.seen(); len(targets) != 0 {
						t.Errorf("%d logins to a system that may be the rescue system", len(targets))
					}
					said := h.Status.Waiting
					d.ask(v1alpha1.ActionPowerOn, nil)
					if h = d.run(""); !reflect.DeepEqual(h.Status.Waiting, said) {
						t.Errorf("switched on, the host says %+v, before %+v", h.Status.Waiting, said)
					}
					d.clock.Add(time.Hour)
					h = d.failsToMove(v1alpha1.ThenBack)
					if before.off {
						d.expectLeft(h, installtest.SystemRescue, w)
						return
					}
					isHome(h, " again")
					d.check(v1alpha1.ActionInspect)
					if targets, _ := logins.seen(); len(targets) != 1 || targets[0].PasswordHeld != "" {
						t.Errorf("%d logins to its own system: %+v", len(targets), targets)
					}
				})
			}
		}
	}
}

// TestWaitingResetLostInUse: the rescue system refused the account's key on a
// server that was in use. It ignores the request to shut down, and the reset of the
// next operation, which a person allowed, does nothing. What answers is no proof
// that the server's own system runs, and nothing says so. One more operation that
// fails starts it from its disks.
func TestWaitingResetLostInUse(t *testing.T) {
	s := needSuite(t)
	for what, again := range map[string]func(*rescueHost){
		"a move":     func(d *rescueHost) { d.ignoreButton(true); d.moveHard(v1alpha1.ThenBack, true) },
		"an install": func(d *rescueHost) { d.installAgain() },
	} {
		for _, known := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, own key known %t", what, known), func(t *testing.T) {
				t.Parallel()
				d, _ := s.waitingInstallHost(t, cloudType, eraseWish, nil)
				if !known {
					d.setStatus(ownKeyUnknown)
				}
				d.move(v1alpha1.ThenBack)
				d.run("")
				d.clock.Add(time.Hour)
				d.lockedOut(v1alpha1.ThenWait)
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
				again(d)
				h := d.run("")
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
				d.ignoreButton(false)
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || strings.Contains(op.Message, startedOwn) || strings.Contains(op.Message, "own system") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsLeaving || w.OperationID != op.ID || !strings.HasSuffix(w.Message, " asked for failed, and it runs a system that meshi does not know"+lookAtIt) {
					t.Errorf("the host says %+v", w)
				}
				d.expectServer(installtest.SystemRescue)
				d.clock.Add(time.Minute)
				d.failsToMove(v1alpha1.ThenBack)
				d.expectServer(installtest.SystemRunning)
			})
		}
	}
}

// TestWaitingLeftOpenUnfinished: the ISP does not let the cleanup bring the server
// back, and somebody writes to the host as the operation ends. The host does not
// go on saying that somebody started the server from its disks.
func TestWaitingLeftOpenUnfinished(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		meanwhile func(*rescueHost)
		runs      v1alpha1.WaitingRuns
		says      string
		system    string
	}{
		"the cleanup does not finish": {func(d *rescueHost) {
			d.cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/*", Status: http.StatusBadGateway, Times: 1000})
		}, v1alpha1.WaitingRunsLeaving, "nobody has seen since which system it runs: check again", installtest.SystemRescue},
		"somebody else writes": {func(d *rescueHost) {
			// (the last write is the one without a checkpoint)
			d.atWrite = func(cp *rescueAcquisition) error {
				if op := d.host().Status.LastOperation; cp.Rescue != nil || op.Cleanup == nil {
					return nil
				}
				d.atWrite = nil
				return apierrors.NewConflict(schema.GroupResource{Resource: "meshihosts"}, d.key.Name, errors.New("somebody else wrote"))
			}
		}, "", "it was started from its disks again", installtest.SystemRunning},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType, host: ownKeyUnknown})
			d.waiting()
			d.forgetOwnKeys()
			d.ask(v1alpha1.ActionReboot, nil)
			d.run("")
			d.clock.Add(time.Minute)
			d.output, d.status = "", 1
			d.move(v1alpha1.ThenWait)
			d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
			tc.meanwhile(d)
			h := d.run("")
			d.cloud.ClearFailures()
			op, w := h.Status.LastOperation, h.Status.Waiting
			if d.atWrite != nil {
				t.Fatal("no write met another one")
			}
			if op.State != v1alpha1.OperationFailed || w.State != v1alpha1.WaitingNotThere || w.Runs != tc.runs || w.OperationID != op.ID || w.Message != "a restart into the rescue system that admin asked for failed, and "+tc.says {
				t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, w)
			}
			d.expectServer(tc.system)
			if tc.runs != "" && !d.inPinned(w) {
				t.Errorf("the host does not know the rescue system that runs: %+v", w)
			}
		})
	}
}

// How the account's password is handled in a look at a server that shows a host
// key which meshi sees first.
const (
	noLogin  = "no login"
	passHeld = "held back"
	passSent = "sent"
)

// TestWaitingHoldsPassword: the account may send its password to a host key that
// meshi sees first. It does not go to the system of a server that may still run
// the rescue system which it was left in. Once somebody has seen that another
// system runs, it does; and after a restart that somebody asked for, once that
// had its 5 minutes and a look found a system that nobody could ask. That holds
// also where the restart did nothing: the account allows it.
func TestWaitingHoldsPassword(t *testing.T) {
	s := needSuite(t)
	type look struct {
		// after is how long after what was before the look is.
		after time.Duration
		want  string
	}
	reboot := func(d *rescueHost) {
		d.ask(v1alpha1.ActionReboot, nil)
		d.run("")
		d.expectServer(installtest.SystemRunning)
	}
	cases := map[string]struct {
		leave func(*rescueHost)
		looks []look
	}{
		"another system": {(*rescueHost).restarts, []look{{0, passHeld}, {0, passSent}}},
		"rebooted":       {reboot, []look{{0, noLogin}, {time.Minute, noLogin}, {backLimit, passHeld}, {0, passSent}}},
		"rebooted, and the first look sees nothing": {func(d *rescueHost) { reboot(d); d.firstDialFails() },
			[]look{{0, passHeld}, {0, noLogin}, {backLimit, passHeld}, {0, passSent}}},
	}
	for _, action := range []string{v1alpha1.ActionReset, v1alpha1.ActionReboot} {
		for how, set := range map[string]func(*rescueHost){
			"refused": func(d *rescueHost) {
				d.cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/*", Status: http.StatusLocked, Code: "locked", Times: 1})
			},
			"ignored": func(d *rescueHost) { d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true }) },
		} {
			c := cases["rebooted"]
			c.leave = func(d *rescueHost) {
				d.lockedOut(v1alpha1.ThenWait)
				set(d)
				d.ask(action, nil)
				d.run("")
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
				d.expectServer(installtest.SystemRescue)
			}
			cases["in a rescue system that refuses the key, and a "+action+" is "+how] = c
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType, host: ownKeyUnknown, account: func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "rescue-password"}
			}})
			s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: ownPassword})
			d.readable()
			d.waiting()
			logins := d.watchLogins()
			tc.leave(d)
			got := d.refuser()
			const held = "the password was not sent: a password goes only to a recorded host key, and meshi has recorded none for this server " +
				"(the server may still run the rescue system that it was left in; check again once its own system runs)"
			for i, look := range tc.looks {
				d.clock.Add(look.after)
				before, _ := logins.seen()
				sent := got.Load()
				h := d.check(v1alpha1.ActionInspect)
				targets, _ := logins.seen()
				op, how := h.Status.LastOperation, noLogin
				if len(targets) > len(before) {
					last := targets[len(targets)-1]
					if how = passSent; last.PasswordHeld != "" {
						how = passHeld
					}
					if last.KnownHostKey != "" || !last.PasswordToNewHostKey {
						t.Errorf("look %d: a login to the host key %q", i, last.KnownHostKey)
					}
				}
				if how != look.want || op.State != v1alpha1.OperationFailed || strings.Contains(op.Message, held) != (how == passHeld) || (got.Load() > sent) != (how == passSent) {
					t.Errorf("look %d: %s, and the server got the password %d times; want %s; ended %s: %s; the host says %+v", i, how, got.Load()-sent, look.want, op.State, op.Message, h.Status.Waiting)
				}
			}
			d.expectNoSecrets()
		})
	}
}

// refuser puts a service before the server that shows a host key of its own and
// refuses every login, and counts the times that it is given the account's
// password.
func (d *rescueHost) refuser() *atomic.Int32 {
	d.t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		d.t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		d.t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = l.Close() })
	var got atomic.Int32
	no := errors.New("no")
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, no },
		PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if string(password) == ownPassword {
				got.Add(1)
			}
			return nil, no
		},
	}
	cfg.AddHostKey(signer)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _, _, _ = ssh.NewServerConn(c, cfg)
			}()
		}
	}()
	way := d.dial
	d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := way(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		_ = c.Close()
		return (&net.Dialer{}).DialContext(ctx, "tcp", l.Addr().String())
	}
	d.restart()
	return &got
}
