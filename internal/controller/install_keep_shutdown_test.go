// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// cancelledShutdown has the install go on until its shutdown goes out, where
// a person cancels it; meanwhile, when not nil, is called there as well.
func (d *rescueHost) cancelledShutdown(meanwhile func()) {
	d.t.Helper()
	n := d.srv.Count("shutdown") + 1
	d.stopEffect = fmt.Sprintf("shutdown %d", n)
	d.atEffect = func() {
		d.atEffect = nil
		if meanwhile != nil {
			meanwhile()
		}
		d.withdraw()
	}
	d.until("the shutdown", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("shutdown") >= n })
	d.stopped, d.stopEffect = false, ""
}

// otherMachine is a machine that answers at the server's address with host
// keys of its own.
func (d *rescueHost) otherMachine() *installtest.Machine {
	d.t.Helper()
	other, err := installtest.Start(installtest.Options{Address: d.address})
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = other.Close() })
	return other
}

// rebuild has another machine take the server's place at its provider, as
// one does that somebody rebuilt there: it answers at the address, and the
// provider's restarts reach it.
func (d *rescueHost) rebuild() {
	d.t.Helper()
	other := d.otherMachine()
	var err error
	if d.typ == cloudType {
		err = d.cloud.SetMachine(int64(d.server), other)
	} else {
		err = d.robot.SetMachine(d.server, other)
	}
	if err != nil {
		d.t.Fatal(err)
	}
	d.mu.Lock()
	d.srv = other
	d.mu.Unlock()
	d.dial = other.Dial
	d.restart()
}

// hostWaits are the waits of an install as meshi runs, before the tests make
// them short.
var hostWaits = installWaits

// TestKeepWaits: a server that answers nothing counts as down only once it was
// silent for longer than systemd gives a service to stop (90 seconds, unless
// its unit says otherwise): its network may be gone first, and its volumes are
// unmounted last. What contains that wait has the time for it.
func TestKeepWaits(t *testing.T) {
	const service = 90 * time.Second
	info, ok := v1alpha1.LookupAction(v1alpha1.ActionInstall)
	if !ok {
		t.Fatal("no install")
	}
	w := hostWaits
	for _, tc := range []struct {
		name          string
		short, longer time.Duration
	}{
		{"a service's stop, the silence before the reset into the rescue system", service, w.Quiet},
		{"a service's stop, the silence before the reset back", service, downQuiet},
		{"what counts of the gap between two looks, the silence they are to show", stretchGap, downQuiet},
		{"what counts of the gap between two looks, the longest gap", stretchGap, stretchAway},
		{"the longest gap between two looks, a wait for the provider's rate limit", stretchAway, RateLimitDelay},
		{"the wait for a look, one that tries both ports and asks the system what it runs from, the time that an answer of the rescue system holds",
			rescueLook + 2*scanTimeout + askTimeout, answerHolds},
		{"the silence, the time for the shutdown", w.Quiet, w.Shutdown},
		{"a system that still answers after a restart of meshi, the way in, the shutdown, another arm, the reset and a look, a run of the step",
			w.Shutdown + w.Down + w.Shutdown + w.Quiet + w.Quiet + w.Down + w.Down + w.Rescue, keepEnterLimit},
		{"a run of the step, the step's time without a reset", keepEnterLimit, keepWindow},
		{"the step with a last run and its wait for the rescue system, the install", keepWindow + keepEnterLimit + waitWindow, info.Deadline},
		{"a server that goes down late, and its start, the cleanup", backLimit + downQuiet + resetTakes, CleanupTimeout},
	} {
		if tc.short >= tc.longer {
			t.Errorf("%s: %s is not shorter than %s", tc.name, tc.short, tc.longer)
		}
	}
}

// TestInstallKeepNetworkFirst: an install is cancelled as its shutdown goes
// out. The old system takes its network down before its services have stopped:
// the server answers nothing, and its volumes are still mounted. It is reset
// back only once that has lasted longer than a service may take to stop.
func TestInstallKeepNetworkFirst(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			const service = 90 * time.Second
			d, decision := s.keepHost(t, rescueSetup{typ: typ}, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.cancelledShutdown(nil)
			d.awaitShutdown()
			var reset time.Time
			d.stopEffect, d.atEffect = "reset 1", func() { reset = d.clock.Now() }
			silent := d.clock.Now()
			h := d.run("")
			if took := reset.Sub(silent); d.srv.Count("reset") != 1 || took <= service || took >= backLimit {
				t.Errorf("reset after %s, the server saw %q", took, d.srv.Effects())
			}
			d.expectFailed(h, "")
			d.expectServer(installtest.SystemRunning)
			d.expectDataKept(before)
			d.expectNotHeld(h)
		})
	}
}

// TestInstallKeepShutdownProgress: while the server goes down, the operation
// says what meshi waits for: that nothing answers there for a while.
func TestInstallKeepShutdownProgress(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	d.install(decision)
	d.stopRecord = func(cp *rescueAcquisition) bool {
		return cp.Rescue != nil && cp.Rescue.Rescue != nil && cp.Rescue.Rescue.Halted
	}
	h := d.until("the shutdown", func(*v1alpha1.MeshiHost) bool { return d.stopped })
	if got, want := h.Status.LastOperation.Progress, "the server shuts down: it is reset once it has answered nothing for "+installWaits.Quiet.String(); got != want {
		t.Errorf("progress %q, want %q", got, want)
	}
}

// inAnotherSystem is what the message says of a server that runs a system
// which is neither its old one nor proved to be the provider's rescue
// system.
const inAnotherSystem = "it runs a system that meshi does not know, which may be the provider's rescue system: look at it, and reset it if it is"

// TestInstallKeepStartedByOthers: an install is cancelled as its shutdown
// goes out, and somebody starts the server at its provider while meshi's
// rescue system is armed: the server runs that one. Where the provider
// reported its host keys, meshi knows it by them, and starts the old system
// again. Hetzner Cloud reports none, and nothing proves what answers there:
// the server is left, and the message says so. So it is with a rescue
// system that they armed themselves.
func TestInstallKeepStartedByOthers(t *testing.T) {
	s := needSuite(t)
	reset := func(d *rescueHost) { d.srv.Reset() }
	offAndOn := func(d *rescueHost) { d.srv.PowerOff(); d.srv.PowerOn() }
	theirs := func(d *rescueHost) {
		if _, err := d.srv.Arm(nil); err != nil {
			d.t.Error(err)
		}
		d.srv.Reset()
	}
	for _, tc := range []struct {
		name  string
		typ   v1alpha1.ProviderType
		start func(*rescueHost)
		// left says that the server stays where it is.
		left bool
	}{
		{name: "reset", typ: robotType, start: reset},
		{name: "off and on", typ: robotType, start: offAndOn},
		{name: "reset, Hetzner Cloud", typ: cloudType, start: reset, left: true},
		{name: "a rescue system of theirs", typ: robotType, start: theirs, left: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: tc.typ}, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.cancelledShutdown(nil)
			d.awaitShutdown()
			tc.start(d)
			effects := d.srv.Effects()
			h := d.run("")
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, wayBack) {
				t.Errorf("ended %s at %s, cleanup %+v: %s", op.State, op.Step, op.Cleanup, op.Message)
			}
			if strings.Contains(op.Message, inAnotherSystem) != tc.left || !tc.left && strings.Contains(op.Message, "reset it") {
				t.Errorf("the message: %s", op.Message)
			}
			if tc.left {
				d.expectServer(installtest.SystemRescue)
				d.expectEffects(effects...)
			} else {
				d.expectServer(installtest.SystemRunning)
				d.expectEffects(append(effects, "reset")...)
			}
			d.expectDataKept(before)
			d.expectNotHeld(h)
		})
	}
}

// TestInstallKeepRebuilt: an install is cancelled as its shutdown goes out,
// and somebody rebuilds the server at its provider: once it is down, or once
// meshi's own reset back to its old system went out. The system that answers
// shows a host key that meshi never saw. It runs, and nothing says that it is
// a rescue system: it is not reset, whatever the account says of a new host
// key.
func TestInstallKeepRebuilt(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, reset := range []bool{false, true} {
			t.Run(string(typ)+map[bool]string{false: ", once it is down", true: ", after meshi's reset"}[reset], func(t *testing.T) {
				t.Parallel()
				d, decision := s.keepHost(t, rescueSetup{typ: typ}, nil)
				before, srv := d.srv.Disks(), d.srv
				d.install(decision)
				d.cancelledShutdown(nil)
				d.awaitShutdown()
				if reset {
					d.until("meshi's reset", func(*v1alpha1.MeshiHost) bool { return srv.Count("reset") > 0 })
				}
				d.expectDataKept(before)
				d.rebuild()
				h := d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "; cleanup: done") || strings.Contains(op.Message, inAnotherSystem) == reset {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectNoneCut()
				d.expectServer(installtest.SystemRunning)
				d.expectNotHeld(h)
			})
		}
	}
}

// TestInstallKeepOtherPortAnswers: the old system took the shutdown and
// hangs in it, with its volumes mounted. Its own SSH server is gone, and
// something else still answers on port 22, with a host key that meshi never
// saw: a Git server in a container. That is no rescue system: the server is
// not reset.
func TestInstallKeepOtherPortAnswers(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			// the port is the account's, or the one of the host's own login
			d, decision := s.keepHost(t, rescueSetup{
				typ: typ, login: typ == cloudType,
				machine: func(o *installtest.Options) { o.RunningPort, o.ShutdownTime = 2222, -1 },
				account: func(a *v1alpha1.MeshiAccount) {
					if typ == robotType {
						a.Spec.Inspection.Port = 2222
					}
				},
			}, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.cancelledShutdown(nil)
			srv, git := d.srv.Dial, d.otherMachine().Dial
			d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if _, port, _ := net.SplitHostPort(addr); port == "22" {
					return git(ctx, network, addr)
				}
				return srv(ctx, network, addr)
			}
			d.restart()
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, inAnotherSystem) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectServer(installtest.SystemStopping)
			d.expectEffects("arm", "shutdown", "disarm")
			d.expectDataKept(before)
			d.expectNotHeld(h)
		})
	}
}

// TestInstallKeepStartedMeanwhile: a person restarts the server at its
// provider while an install that keeps the data is in the rescue system. The
// old system boots from the disks, and mounts what is to stay. The install
// has lost its rescue system, and the looks of boot-back get no answer as
// long as that system has no SSH server yet. Silence that short does not say
// that the server is still in the rescue system: it is not reset, and one
// that was off before is asked to shut down, with its power never cut.
func TestInstallKeepStartedMeanwhile(t *testing.T) {
	s := needSuite(t)
	for _, off := range []bool{false, true} {
		for _, step := range []string{v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks} {
			t.Run(step+map[bool]string{false: ", on before", true: ", off before"}[off], func(t *testing.T) {
				t.Parallel()
				d, decision := s.keepHost(t, rescueSetup{typ: robotType, off: off}, nil)
				before := d.srv.Disks()
				d.install(decision)
				d.run(step)
				d.clock.Add(backLimit + time.Minute)
				d.srv.PowerOff()
				d.srv.PowerOn()
				d.expectServer(installtest.SystemRunning)
				effects := d.srv.Effects()
				answers := d.clock.Now().Add(4 * rescueLook)
				d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if d.clock.Now().Before(answers) {
						return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.EHOSTUNREACH}
					}
					return d.srv.Dial(ctx, network, addr)
				}
				d.restart()
				h := d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, wayBack) || !strings.HasSuffix(op.Message, "; cleanup: done") {
					t.Errorf("ended %s at %s, cleanup %+v: %s", op.State, op.Step, op.Cleanup, op.Message)
				}
				d.expectNotHeld(h)
				if !off {
					d.expectServer(installtest.SystemRunning)
					d.expectEffects(effects...)
					d.expectDataKept(before)
					return
				}
				d.expectServer(installtest.SystemOff)
				d.expectEffects(append(effects, "power-off")...)
				// the first press switched the server on, the second asks its
				// system to shut down; a long one would cut the power
				if got := d.robot.Resets(d.server); !slices.Equal(got, []string{"power", "power"}) {
					t.Errorf("the provider was asked for %q", got)
				}
			})
		}
	}
}

// TestInstallKeepSilentInRescue: an install is cancelled in the rescue
// system, and from then on the server answers nothing. It is reset back to
// its disks once it was silent for backLimit, however long ago the reset into
// the rescue system was.
func TestInstallKeepSilentInRescue(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	d.install(decision)
	d.run(v1alpha1.StepCheckDisks)
	d.withdraw()
	d.clock.Add(backLimit + time.Minute)
	d.dial = func(_ context.Context, network, _ string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.EHOSTUNREACH}
	}
	d.restart()
	silent := d.clock.Now()
	var reset time.Time
	d.stopEffect, d.atEffect = "reset 2", func() { reset = d.clock.Now() }
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if took := reset.Sub(silent); d.srv.Count("reset") != 2 || took < backLimit || took > 2*backLimit {
		t.Errorf("reset after %s, the server saw %q", took, d.srv.Effects())
	}
	d.expectServer(installtest.SystemRunning)
	d.expectDataKept(before)
	d.expectNotHeld(h)
}

// TestInstallKeepRestartsInstead: a system that restarts instead of halting
// comes up in the rescue system that is armed for it: the install goes on
// there, with no reset by its provider.
func TestInstallKeepRestartsInstead(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	req := d.install(decision)
	d.stopEffect, d.atEffect = "shutdown 1", d.srv.Reset
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	d.expectEffects("arm", "shutdown", "reset", "entry", "install", "reboot")
	if len(d.restarted) > 0 {
		t.Errorf("the provider was asked for %q", d.restarted)
	}
	d.expectInstalled(h, req)
	d.expectDataKept(before)
}

// TestInstallKeepResetRefused: a cancelled install whose server went down,
// and whose provider refuses the reset that would start the old system
// again. The message says that the server may be shut down, and what to do.
func TestInstallKeepResetRefused(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	d.install(decision)
	d.cancelledShutdown(func() {
		d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusConflict, Code: "RESET_MANUAL_ACTIVE"})
	})
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server may be shut down: look at it at its provider, and reset it there if nothing runs") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.System(); got != installtest.SystemHalted || d.srv.Count("reset") > 0 {
		t.Errorf("the server runs %s and saw %q", got, d.srv.Effects())
	}
	d.expectDataKept(before)
}

// TestInstallKeepOtherMachine: another machine answers at the server's
// address once its disks were looked at, and lets the account's key in. It
// shows another host key: it takes no shutdown, and the server, which still
// runs, is not reset.
func TestInstallKeepOtherMachine(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	other := d.otherMachine()
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
	if err != nil {
		t.Fatal(err)
	}
	other.Allow(installtest.SystemRunning, "root", key)
	d.install(decision)
	d.run(v1alpha1.StepEnterProviderRescue)
	d.dial = other.Dial
	d.restart()
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server's is another one") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if other.Count("shutdown") > 0 || len(d.restarted) > 0 {
		t.Errorf("the other machine saw %q; the provider was asked for %q", other.Effects(), d.restarted)
	}
	d.expectServer(installtest.SystemRunning)
	d.expectDataKept(before)
	d.expectNotHeld(h)
}

// TestInstallKeepNoHostKey: a server that was off when the install looked,
// and that somebody switched on before the shutdown. meshi never saw a host
// key of it, so it trusts none: the server is neither shut down nor reset.
func TestInstallKeepNoHostKey(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType, off: true, host: func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" }}, nil)
	before := d.srv.Disks()
	d.install(decision)
	d.run(v1alpha1.StepEnterProviderRescue)
	d.srv.PowerOn()
	d.expectServer(installtest.SystemRunning)
	h := d.run("")
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "meshi knows no host key of the server") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if d.srv.Count("shutdown") > 0 || len(d.restarted) > 0 {
		t.Errorf("the server saw %q; the provider was asked for %q", d.srv.Effects(), d.restarted)
	}
	d.expectServer(installtest.SystemRunning)
	d.expectDataKept(before)
	d.expectNotHeld(h)
}

// TestInstallKeepOtherPort: meshi stops before its shutdown goes out, and the
// install is cancelled. From then on the way to the server is gone, and
// only port 22, where nothing ever listened on this server, refused a
// connection once. That does not say that its SSH server ended: the system
// runs, and is not reset.
func TestInstallKeepOtherPort(t *testing.T) {
	s := needSuite(t)
	for name, login := range map[string]bool{"silent": false, "port 22 refuses once": false, "port 22 refuses once, a login of its own": true} {
		refuses := name != "silent"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setup := rescueSetup{typ: robotType, login: login}
			if !login {
				setup.machine = func(o *installtest.Options) { o.RunningPort = 2222 }
				setup.account = func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 }
			}
			d, decision := s.keepHost(t, setup, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.stopRecord = func(cp *rescueAcquisition) bool {
				return cp.Rescue != nil && cp.Rescue.Phase == install.PhaseShutdown && cp.Rescue.Started
			}
			d.until("the shutdown", func(*v1alpha1.MeshiHost) bool { return d.stopped })
			if n := d.srv.Count("shutdown"); n > 0 {
				t.Fatalf("%d shutdowns went out", n)
			}
			d.withdraw()
			var refused atomic.Bool
			d.dial = func(_ context.Context, network, addr string) (net.Conn, error) {
				if _, port, _ := net.SplitHostPort(addr); refuses && port == "22" && refused.CompareAndSwap(false, true) {
					return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
				}
				return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrDeadlineExceeded}
			}
			d.restart()
			h := d.run("")
			if refused.Load() != refuses {
				t.Errorf("port 22 refused: %v", refused.Load())
			}
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server may be shut down: look at it at its provider") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if len(d.restarted) > 0 {
				t.Errorf("the provider was asked for %q", d.restarted)
			}
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepPortChanged: the old system answers on port 2222 only, and a
// firewall drops what comes to port 22. Its port changes in meshi while an
// install that keeps the data is under way: somebody removes the host's own
// login past the API, or gives the account another port. Silence on port 22
// does not say that the system is down: the install goes by the port that it
// looked on. A system that runs or hangs in its shutdown is not reset,
// whether the install was cancelled, meshi came back or somebody started the
// server; one that is down is started again.
func TestInstallKeepPortChanged(t *testing.T) {
	s := needSuite(t)
	changes := map[string]struct {
		setup  rescueSetup
		change func(*rescueHost)
	}{
		"the login is removed": {rescueSetup{login: true}, func(d *rescueHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = nil })
		}},
		"the account's port": {
			rescueSetup{
				account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 },
				machine: func(o *installtest.Options) { o.RunningPort = 2222 },
			},
			func(d *rescueHost) {
				d.s.changeAccount(d.t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 22 })
			},
		},
	}
	for _, tc := range []struct {
		name string
		// there takes the install to where the port changes, and has it
		// change.
		there func(d *rescueHost, change func())
		// down says that the system goes down after that.
		down bool
		// system is what the server runs in the end, restarted what the
		// provider was asked for, and note what the message ends with.
		system, note string
		restarted    []string
	}{
		{
			name: "cancelled", there: func(d *rescueHost, change func()) {
				d.cancelledShutdown(nil)
				change()
			},
			system: installtest.SystemStopping, note: shutsDownLater,
		},
		{
			name: "cancelled, and it goes down", there: func(d *rescueHost, change func()) {
				d.cancelledShutdown(nil)
				change()
			},
			down: true, system: installtest.SystemRunning, restarted: []string{"reset: " + installtest.SystemHalted},
		},
		{
			name: "cancelled, and somebody starts it", there: func(d *rescueHost, change func()) {
				d.cancelledShutdown(nil)
				d.run(v1alpha1.StepBootBack)
				change()
				d.once() // its SSH server is gone
				d.startFromDisks(installtest.SystemRunning)
			},
			system: installtest.SystemRunning,
		},
		{
			name: "meshi restarts", there: func(d *rescueHost, change func()) {
				d.stopRecord = func(cp *rescueAcquisition) bool { return halted(cp.Rescue) }
				d.until("the record that it shuts down", func(*v1alpha1.MeshiHost) bool { return d.stopped })
				d.stopped, d.stopRecord = false, nil
				change()
			},
			system: installtest.SystemStopping, note: shutsDownLater,
		},
		{
			name: "somebody starts it out of the rescue system", there: func(d *rescueHost, change func()) {
				d.srv.Configure(func(o *installtest.Options) { o.ShutdownTime = 0 })
				d.run(v1alpha1.StepLoadImage)
				change()
				d.startFromDisks(installtest.SystemRunning)
			},
			system: installtest.SystemRunning, restarted: []string{"reset: " + installtest.SystemHalted},
		},
	} {
		for name, by := range changes {
			for _, typ := range bothTypes {
				t.Run(fmt.Sprintf("%s/%s/%s", tc.name, name, typ), func(t *testing.T) {
					t.Parallel()
					setup := by.setup
					setup.typ = typ
					d, decision := s.keepHost(t, setup, nil)
					d.srv.Configure(func(o *installtest.Options) { o.ShutdownTime = -1 })
					var goesDown atomic.Bool
					d.through(func(way dialer) dialer {
						return func(ctx context.Context, network, addr string) (net.Conn, error) {
							_, port, _ := net.SplitHostPort(addr)
							runs := d.srv.System()
							if port == "22" && (runs == installtest.SystemRunning || runs == installtest.SystemStopping) {
								return nil, dialError(network, syscall.EHOSTUNREACH)
							}
							c, err := way(ctx, network, addr)
							if goesDown.Load() && runs == installtest.SystemStopping && errors.Is(err, syscall.ECONNREFUSED) {
								d.srv.Configure(func(o *installtest.Options) { o.ShutdownTime = 0 })
							}
							return c, err
						}
					})
					before := d.srv.Disks()
					d.install(decision)
					tc.there(d, func() { by.change(d) })
					goesDown.Store(tc.down)
					h := d.run("")
					d.expectFailed(h, tc.note)
					d.expectServer(tc.system)
					if !slices.Equal(d.restarted, tc.restarted) {
						t.Errorf("the provider was asked for %q, want %q", d.restarted, tc.restarted)
					}
					d.expectDataKept(before)
					d.expectNotHeld(h)
				})
			}
		}
	}
}
