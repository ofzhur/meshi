// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of what an install that keeps the data takes a server for, once
// somebody started it at its provider, or a look failed.

// dialer reaches the server; where the test says so, it answers instead.
type dialer = func(ctx context.Context, network, addr string) (net.Conn, error)

// through has the host controller reach the server through a dialer that
// wraps the way there.
func (d *rescueHost) through(wrap func(way dialer) dialer) {
	d.t.Helper()
	d.dial = wrap(d.srv.Dial)
	d.restart()
}

// hides has every connection to the server fail with err while hidden says so,
// which goes by the system that the server runs. That one can change while a
// connection is made, so it is asked before and after.
func (d *rescueHost) hides(hidden func() bool, err error) {
	d.t.Helper()
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if hidden() {
				return nil, dialError(network, err)
			}
			conn, failed := way(ctx, network, addr)
			if failed == nil && hidden() {
				_ = conn.Close()
				return nil, dialError(network, err)
			}
			return conn, failed
		}
	})
}

func dialError(network string, err error) error {
	return &net.OpError{Op: "dial", Net: network, Err: err}
}

// silence gives the way to the server a switch: while it is on, nothing
// answers there.
func (d *rescueHost) silence() *atomic.Bool {
	d.t.Helper()
	var silent atomic.Bool
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if silent.Load() {
				return nil, dialError(network, syscall.EHOSTUNREACH)
			}
			return way(ctx, network, addr)
		}
	})
	return &silent
}

// startFromDisks is what a person does at the provider who starts the server
// from its disks: the server boots, and its system runs.
func (d *rescueHost) startFromDisks(system string) {
	d.t.Helper()
	d.srv.PowerOff()
	d.srv.PowerOn()
	d.expectServer(system)
}

// expectNoHardCut checks that the provider was never asked to cut the power
// of a server whose system ran.
func (d *rescueHost) expectNoHardCut() {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.robot != nil && slices.Contains(d.robot.Resets(d.server), "power_long") || slices.Contains(d.restarted, "poweroff: "+installtest.SystemRunning) {
		d.t.Errorf("the power of a running system was cut: %q", d.restarted)
	}
}

// expectFailed checks the message of an install that failed: note is what it
// says after the cleanup, "" for nothing.
func (d *rescueHost) expectFailed(h *v1alpha1.MeshiHost, note string) {
	d.t.Helper()
	op := h.Status.LastOperation
	if op.State != v1alpha1.OperationFailed {
		d.t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	if _, got, _ := strings.Cut(op.Message, "; cleanup: done"); strings.TrimPrefix(got, "; ") != note {
		d.t.Errorf("after the cleanup the message says %q, want %q", got, note)
	}
}

// strangeKeys are what a host has recorded of a server that shows another host
// key: none, or the one that its system had before it was installed anew.
var strangeKeys = map[string]string{
	"no key":       "",
	"an older key": "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
}

// TestInstallKeepStrangeSystem: the server was off, and meshi does not know the
// host key of its system. While the install waits for a rescue system, somebody
// starts the server from its disks. Its old system lets the account's key in,
// and says that it runs from a disk; a recorded key that is not its own says
// nothing. Where the rescue system never answered, that system is left on, and
// the message says so. Where it did, somebody started the server since: its
// system is asked to shut down, and its power is not cut.
func TestInstallKeepStrangeSystem(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for name, recorded := range strangeKeys {
			for _, at := range []string{v1alpha1.StepEnterProviderRescue, v1alpha1.StepWaitImage} {
				t.Run(fmt.Sprintf("%s, %s, %s", typ, name, at), func(t *testing.T) {
					t.Parallel()
					d, decision := s.keepHost(t, rescueSetup{typ: typ, off: true, host: func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = recorded }}, nil)
					before := d.srv.Disks()
					d.install(decision)
					if at == v1alpha1.StepWaitImage {
						d.run(at)
					} else {
						// cancelled as it is started into the provider's
						d.stopEffect, d.atEffect = map[v1alpha1.ProviderType]string{robotType: "power-on 1", cloudType: "reset 1"}[typ], d.withdraw
						d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
					}
					d.startFromDisks(installtest.SystemRunning)
					d.restarted = nil
					h := d.run("")
					note, system, asked := "", installtest.SystemOff, 1
					if at == v1alpha1.StepEnterProviderRescue {
						note, system, asked = stillRuns, installtest.SystemRunning, 0
					}
					d.expectFailed(h, note)
					d.expectNoHardCut()
					d.expectServer(system)
					if len(d.restarted) != asked {
						t.Errorf("the provider was asked for %q", d.restarted)
					}
					d.expectNotHeld(h)
					if got := sameThings(before, d.srv.Disks(), keptVolumes); !slices.Equal(got, keptVolumes) {
						t.Errorf("unchanged are only %q", got)
					}
				})
			}
		}
	}
}

// TestInstallKeepCancelledUnproved: an install is cancelled before meshi has
// seen the host key of the rescue system that the server is in: the
// provider's, or ump's. It lets root in with the account's key, and is not
// the old system: the server starts that one again, at once. A rescue system
// that a person started there for themselves does not let meshi in: it is left,
// and the message says so.
func TestInstallKeepCancelledUnproved(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, tc := range []struct {
			name          string
			image, theirs bool
		}{
			{"the provider's", false, false},
			{"ump's", true, false},
			{"their own", true, true},
		} {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.keepHost(t, rescueSetup{typ: typ}, nil)
				before := d.srv.Disks()
				d.install(decision)
				if tc.image {
					d.run(v1alpha1.StepWaitImage)
					d.withdraw()
				} else {
					d.stopEffect, d.atEffect = "reset 1", d.withdraw
				}
				d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
				if tc.theirs {
					if _, err := d.srv.Arm(nil); err != nil {
						t.Fatal(err)
					}
					d.srv.PowerOff()
					d.srv.PowerOn()
				}
				for end := time.Now().Add(waitTimeout); d.srv.System() == installtest.SystemBooting && time.Now().Before(end); {
					time.Sleep(5 * time.Millisecond)
				}
				d.mu.Lock()
				d.restarted = nil
				d.mu.Unlock()
				start := d.clock.Now()
				h := d.run("")
				d.expectDataKept(before)
				d.expectNotHeld(h)
				if tc.theirs {
					d.expectFailed(h, inAnotherSystem)
					if got := d.srv.System(); got != installtest.SystemRescue || len(d.restarted) > 0 {
						t.Errorf("the server runs %s; the provider was asked for %q", got, d.restarted)
					}
					return
				}
				d.expectFailed(h, "")
				d.expectServer(installtest.SystemRunning)
				if took := d.clock.Now().Sub(start); took >= backLimit || len(d.restarted) != 1 {
					t.Errorf("after %s; the provider was asked for %q", took, d.restarted)
				}
			})
		}
	}
}

// TestInstallKeepOneLookFails: the old system has its SSH server on another
// port than 22, where a Git server answers. Somebody starts the server from
// its disks, and one look at its own port gets no answer: the key of the Git
// server does not say that this is a rescue system.
func TestInstallKeepOneLookFails(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, step := range []string{v1alpha1.StepEnterProviderRescue, v1alpha1.StepWaitImage} {
			t.Run(string(typ)+", "+step, func(t *testing.T) {
				t.Parallel()
				d, decision := s.keepHost(t, rescueSetup{
					typ:     typ,
					machine: func(o *installtest.Options) { o.RunningPort = 2222 },
					account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 },
				}, nil)
				before := d.srv.Disks()
				git := d.otherMachine().Dial
				var fails atomic.Bool
				d.through(func(way dialer) dialer {
					return func(ctx context.Context, network, addr string) (net.Conn, error) {
						if _, port, _ := net.SplitHostPort(addr); d.srv.System() == installtest.SystemRunning {
							if port == "22" {
								return git(ctx, network, addr)
							}
							if fails.CompareAndSwap(true, false) {
								return nil, dialError(network, syscall.EHOSTUNREACH)
							}
						}
						return way(ctx, network, addr)
					}
				})
				d.install(decision)
				if step == v1alpha1.StepEnterProviderRescue {
					d.stopEffect, d.atEffect = "reset 1", func() { d.srv.PowerOff(); d.srv.PowerOn() }
					d.until("the reset", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("power-on") > 0 })
				} else {
					d.run(step)
					d.srv.PowerOff()
					d.srv.PowerOn()
				}
				d.until("boot-back", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Step == v1alpha1.StepBootBack })
				d.clock.Add(resetTakes)
				fails.Store(true)
				h := d.run("")
				if fails.Load() {
					t.Error("no look at the old system's port")
				}
				d.expectFailed(h, "")
				d.expectServer(installtest.SystemRunning)
				d.expectDataKept(before)
				d.expectNotHeld(h)
			})
		}
	}
}

// TestInstallKeepRefuses: somebody starts the server from its disks while the
// install is in the rescue system, and the old system comes up without its
// SSH server. It refuses connections, so it runs: it is not reset, however
// long that goes on, and the message says that something runs there.
func TestInstallKeepRefuses(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
	before := d.srv.Disks()
	d.install(decision)
	d.run(v1alpha1.StepCheckDisks)
	d.startFromDisks(installtest.SystemRunning)
	d.through(func(dialer) dialer {
		return func(_ context.Context, network, _ string) (net.Conn, error) {
			return nil, dialError(network, syscall.ECONNREFUSED)
		}
	})
	start := d.clock.Now()
	h := d.run("")
	d.expectFailed(h, inAnotherSystem)
	if took := d.clock.Now().Sub(start); took < backLimit {
		t.Errorf("given up after %s", took)
	}
	d.expectServer(installtest.SystemRunning)
	d.expectDataKept(before)
	d.expectNotHeld(h)
}

// What the message adds of a server that was off before, and that is left on:
// its system runs, or may.
const (
	stillRuns = "the server was off before, and its system still runs: meshi does not cut its power; log in there and shut it down"
	mayRun    = "the server was off before, and is still on: its system may run, so meshi does not cut its power; look at it, and switch it off at its provider unless its system runs"
)

// TestInstallKeepStaysOn: the server was off before, and somebody starts it
// from its disks while the install is in the rescue system. Its old system is
// asked to shut down, and asked again where the provider did not take that:
// its power is never cut, also where meshi was stopped in between and away for
// longer than the system has. One that boots takes no notice, and is asked
// again once it answers. Where it stays on, the server is left on, and the
// message says so.
func TestInstallKeepStaysOn(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, tc := range []struct {
			name string
			// status is the provider's answer to the first request, 0 for its
			// usual one. cut says that this is the cut that meshi asks for
			// while the server is still in the rescue system.
			status int
			cut    bool
			// stays says that the system stays on; silent that it answers
			// nothing from its first request on; boots that it answers nothing
			// before that one, of which it takes no notice.
			stays, silent, boots bool
			// before and after say that meshi stops before the first request
			// goes out, or right after it.
			before, after bool
			// asked is how often the provider is asked for the shutdown.
			asked int
		}{
			{name: "it stays on", stays: true, asked: 1},
			{name: "it hangs", stays: true, silent: true, asked: 1},
			{name: "it still boots", boots: true, asked: 2},
			{name: "it never answers", stays: true, silent: true, boots: true, asked: 1},
			{name: "the request got lost", status: http.StatusBadGateway, asked: 2},
			{name: "the request was refused", status: http.StatusConflict, asked: 2},
			{name: "the cut in the rescue system got lost", status: http.StatusBadGateway, cut: true, asked: 1},
			{name: "meshi stops before the request", before: true, asked: 1},
			{name: "it stays on, and meshi stops after the request", stays: true, after: true, asked: 2},
		} {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.keepHost(t, rescueSetup{typ: typ, off: true}, nil)
				before := d.srv.Disks()
				d.install(decision)
				d.run(v1alpha1.StepCheckDisks)
				if tc.status != 0 {
					f := fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: tc.status, Times: 1}
					if typ == cloudType {
						f.Path = "/servers/*/actions/shutdown"
						if tc.cut {
							f.Path = "/servers/*/actions/poweroff"
						}
						d.cloud.Fail(f)
					} else {
						d.robot.Fail(f)
					}
				}
				if tc.cut {
					d.restarted = nil
					d.withdraw()
					d.until("the cut", func(*v1alpha1.MeshiHost) bool { return len(d.restarted) > 0 })
				}
				d.startFromDisks(installtest.SystemRunning)
				d.restarted = nil
				start := d.clock.Now()
				silent := d.silence()
				silent.Store(tc.boots)
				away := false
				if tc.before {
					d.stopRecord = func(cp *rescueAcquisition) bool {
						away = cp.Back != nil && cp.Back.Soft && cp.Back.SentAt != nil
						return away
					}
				}
				if tc.stays || tc.boots {
					// it takes the request, and is on again before the next look
					n := d.srv.Count("power-off") + 1
					d.stopEffect, d.atEffect = fmt.Sprintf("power-off %d", n), func() {
						d.srv.PowerOn()
						silent.Store(tc.silent)
						if tc.after {
							d.mu.Lock()
							d.stopped, d.stopEffect, d.atEffect = false, fmt.Sprintf("power-off %d", n+1), d.srv.PowerOn
							stop := d.cancel
							d.mu.Unlock()
							away = true
							stop()
						}
					}
				}
				if tc.before || tc.after {
					d.until("meshi's stop", func(*v1alpha1.MeshiHost) bool { return away })
					// it is up again by then
					d.expectServer(installtest.SystemRunning)
					d.clock.Add(backLimit + time.Minute)
				}
				h := d.run("")
				d.expectNoHardCut()
				note, system := "", installtest.SystemOff
				switch {
				case tc.silent:
					note, system = mayRun, installtest.SystemRunning
				case tc.stays:
					note, system = stillRuns, installtest.SystemRunning
				}
				d.expectFailed(h, note)
				d.expectServer(system)
				if took := d.clock.Now().Sub(start); len(d.restarted) != tc.asked || tc.stays && took < backLimit {
					t.Errorf("after %s; the provider was asked for %q", took, d.restarted)
				}
				if got := sameThings(before, d.srv.Disks(), keptVolumes); !slices.Equal(got, keptVolumes) {
					t.Errorf("unchanged are only %q", got)
				}
				d.expectNotHeld(h)
			})
		}
	}
}

// TestInstallKeepOffAgain: an install is cancelled in the rescue system, and
// the server was off before: its power is cut at once, for nothing there has
// the data mounted.
func TestInstallKeepOffAgain(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: typ, off: true}, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.run(v1alpha1.StepCheckDisks)
			d.withdraw()
			d.restarted = nil
			start := d.clock.Now()
			h := d.run("")
			d.expectFailed(h, "")
			d.expectServer(installtest.SystemOff)
			if took := d.clock.Now().Sub(start); took >= resetTakes || len(d.restarted) != 1 || typ == robotType && !slices.Contains(d.robot.Resets(d.server), "power_long") {
				t.Errorf("after %s, asked for %q", took, d.restarted)
			}
			d.expectDataKept(before)
			d.expectNotHeld(h)
		})
	}
}

// TestInstallKeepOffAgainLate: the same, cancelled as the server boots into the
// rescue system, which meshi has not seen yet: the server is asked to shut
// down, and takes no notice while it boots. Once the rescue system answers, it
// is asked again: Hetzner Cloud reports no host key of it, and it is not the
// recorded key, but the old system may have another one by now.
func TestInstallKeepOffAgainLate(t *testing.T) {
	s := needSuite(t)
	d, decision := s.keepHost(t, rescueSetup{typ: cloudType, off: true}, nil)
	before := d.srv.Disks()
	silent := d.silence()
	d.install(decision)
	d.stopEffect, d.atEffect = "reset 1", func() { silent.Store(true); d.withdraw() }
	d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
	d.restarted, d.stopped = nil, false
	d.stopEffect, d.atEffect = "power-off 1", func() {
		if _, err := d.srv.Arm([]string{d.pub.Line}); err != nil {
			t.Error(err)
		}
		d.srv.PowerOn()
		silent.Store(false)
	}
	h := d.run("")
	d.expectFailed(h, "")
	if got := d.srv.System(); got != installtest.SystemOff || len(d.restarted) != 2 || !strings.HasPrefix(d.restarted[0], "shutdown: ") || d.restarted[1] != "shutdown: "+installtest.SystemRescue {
		t.Errorf("the server is %s, the provider was asked for %q", got, d.restarted)
	}
	d.expectDataKept(before)
	d.expectNotHeld(h)
}

// TestInstallKeepOffDiffers: the server was off before, and what the decision
// keeps is not there any more. The message does not say that the server is off
// again where somebody started it meanwhile and its system stays on.
func TestInstallKeepOffDiffers(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, stays := range []bool{false, true} {
			t.Run(string(typ)+map[bool]string{false: ", off again", true: ", stays on"}[stays], func(t *testing.T) {
				t.Parallel()
				d, decision := s.keepHost(t, rescueSetup{typ: typ, off: true}, nil)
				d.install(decision)
				d.run(v1alpha1.StepCheckDisks)
				d.changeSurvey(func(s *umpdisks.Survey) {
					s.Things = slices.DeleteFunc(s.Things, func(t umpdisks.Thing) bool { return t.Name == "data/backup" })
				})
				note, system := "", installtest.SystemOff
				if stays {
					note, system = stillRuns, installtest.SystemRunning
					d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
					d.startFromDisks(system)
					// it takes the request, and is on again before the next look
					d.stopEffect, d.atEffect = fmt.Sprintf("power-off %d", d.srv.Count("power-off")+1), d.srv.PowerOn
				}
				h := d.run("")
				d.expectFailed(h, note)
				d.expectServer(system)
				if stays {
					d.expectNoHardCut()
				}
				const want = "Nothing was written. node-1 was off before, and is switched off again unless its system runs by then. Since anna decided: data/backup"
				if op := h.Status.LastOperation; !strings.HasPrefix(op.Message, want) {
					t.Errorf("the message: %s", op.Message)
				}
				d.expectNotHeld(h)
			})
		}
	}
}

// TestInstallKeepResumedSilent: an install goes on in the rescue system where
// an earlier one failed, and its installer fails as well. The server answers
// nothing at the end, and the message says so: this install neither shut it
// down nor reset it.
func TestInstallKeepResumedSilent(t *testing.T) {
	s := needSuite(t)
	d, decision, before := s.keepHalfWritten(t, rescueSetup{typ: robotType})
	silent, restarts := d.silence(), d.srv.Count("shutdown")+d.srv.Count("reset")
	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Fail })
	d.install(decision)
	d.run(v1alpha1.StepRunInstaller)
	d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
	silent.Store(true)
	h := d.run("")
	d.expectFailed(h, silentNote)
	if d.srv.Count("install") != 2 || d.srv.Count("shutdown")+d.srv.Count("reset") != restarts {
		t.Errorf("the server saw %q", d.srv.Effects())
	}
	d.expectDataKept(before)
}

// TestInstallKeepStartedWhileWriting: meshi records that it starts the
// installer, and stops. Before the installer runs, somebody starts the server
// from its disks: its old system runs, with nothing written. The message says
// neither that the old root is gone nor that the server is in the rescue
// system. The next install shuts that system down, which hangs, with the
// volumes mounted: the message does not say to cut its power at once. A login
// of the host's own stays for that: it is to the system that runs.
func TestInstallKeepStartedWhileWriting(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			// one of them has a login of its own, which is to that system
			login := typ == robotType
			d, decision := s.keepHost(t, rescueSetup{typ: typ, login: login}, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.stopRecord = func(cp *rescueAcquisition) bool {
				return cp.Rescue != nil && cp.Rescue.Step == install.StepRunInstaller && cp.Rescue.Started
			}
			d.until("the installer's record", func(*v1alpha1.MeshiHost) bool { return d.stopped })
			d.startFromDisks(installtest.SystemRunning)
			h := d.run("")
			d.expectFailed(h, newSystemNote+"; the server was started from its disks meanwhile, and its system runs")
			op := h.Status.LastOperation
			if !strings.HasPrefix(op.Message, "Writing may have begun: ") || !strings.Contains(op.Message, `. The old root may be gone. "system" (1 volume) and "data" (2 volumes) were not touched; cleanup: done; `) ||
				strings.Contains(op.Message, "waits in the rescue system") {
				t.Errorf("the message: %s", op.Message)
			}
			if n := d.srv.Count("install"); n > 0 {
				t.Errorf("%d installers ran", n)
			}
			d.expectServer(installtest.SystemRunning)
			d.expectDataKept(before)
			if same := sameThings(before, d.srv.Disks(), replacedVolumes); len(same) != len(replacedVolumes) {
				t.Errorf("of the old system only %q are as before", same)
			}
			d.expectLogin(login, login)
			d.restarted = nil
			d.srv.Configure(func(o *installtest.Options) { o.ShutdownTime = -1 })
			req := d.install(decision)
			h = d.run("")
			d.expectFailed(h, halfShutsDownLater)
			if op := h.Status.LastOperation; op.ID != req.ID || !strings.HasPrefix(op.Message, "node-1 did not shut down. Nothing was written, and it was not reset. ") {
				t.Errorf("again: %s", op.Message)
			}
			if got := d.srv.System(); got != installtest.SystemStopping || len(d.restarted) > 0 {
				t.Errorf("the server is %s; the provider was asked for %q", got, d.restarted)
			}
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepLooksFarApart: a look gets no answer, and meshi is away for
// longer than it waits for a silent server. Somebody starts the server
// meanwhile, and the next look comes while it boots: two looks are no unbroken
// silence, and the old system is not reset.
func TestInstallKeepLooksFarApart(t *testing.T) {
	s := needSuite(t)
	for _, down := range []bool{false, true} {
		t.Run(map[bool]string{false: "in the rescue system", true: "shut down"}[down], func(t *testing.T) {
			t.Parallel()
			// what was shut down answers on the port of the host's own login
			d, decision := s.keepHost(t, rescueSetup{typ: robotType, login: down}, nil)
			before := d.srv.Disks()
			var silent atomic.Bool
			var up atomic.Pointer[time.Time]
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					if at := up.Load(); silent.Load() || at != nil && d.clock.Now().Before(*at) {
						return nil, dialError(network, syscall.EHOSTUNREACH)
					}
					return way(ctx, network, addr)
				}
			})
			d.install(decision)
			if down {
				d.cancelledShutdown(nil)
				d.awaitShutdown()
			} else {
				d.run(v1alpha1.StepCheckDisks)
				d.withdraw()
				silent.Store(true)
			}
			d.until("a look without an answer", func(h *v1alpha1.MeshiHost) bool {
				rec, err := readInstallRecord(h.Status.LastOperation.Checkpoint)
				return err == nil && (rec.Quiet != nil || rec.Back != nil && rec.Back.Quiet != nil)
			})
			d.clock.Add(backLimit + time.Minute)
			d.startFromDisks(installtest.SystemRunning)
			at := d.clock.Now().Add(3 * rescueLook)
			up.Store(&at)
			silent.Store(false)
			d.restart()
			h := d.run("")
			d.expectFailed(h, "")
			d.expectServer(installtest.SystemRunning)
			d.expectDataKept(before)
			d.expectNotHeld(h)
		})
	}
}

// TestStretch: looks count as one stretch only while they come one after the
// other. Of the time before one that comes late, as meshi's workers were busy,
// only a part counts.
func TestStretch(t *testing.T) {
	now := time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)
	var st *stretch
	if st.lasted(0) {
		t.Error("no look at all lasted")
	}
	look := func(after time.Duration, same bool) *stretch {
		now = now.Add(after)
		st = st.next(same, now)
		return st
	}
	if look(0, true).lasted(time.Second) || !look(30*time.Second, true).lasted(30*time.Second) || !look(stretchGap, true).lasted(time.Minute) {
		t.Errorf("three looks: %+v", st)
	}
	if look(stretchAway+time.Second, true).lasted(time.Second) {
		t.Errorf("after a long gap: %+v", st)
	}
	if look(stretchAway, true); st.lasted(stretchGap+time.Second) || !st.lasted(stretchGap) {
		t.Errorf("after one late look: %+v", st)
	}
	if look(rescueLook, true); st.lasted(stretchGap+rescueLook+time.Second) || !st.lasted(stretchGap+rescueLook) {
		t.Errorf("after another one in time: %+v", st)
	}
	if look(stretchAway, true); st.lasted(backLimit) {
		t.Errorf("after two late looks: %+v", st)
	}
	look(stretchAway, true)
	if look(stretchAway, true); !st.lasted(backLimit) {
		t.Errorf("after four late looks: %+v", st)
	}
	if look(rescueLook, false) != nil || look(rescueLook, true).Since != metav1.NewTime(now) {
		t.Errorf("after an answer: %+v", st)
	}
}

// TestInstallKeepResetUnanswered: the server is shut down, and the provider's
// answer to the reset is a gateway's error: it was not carried out. After an
// install that wrote its system completely, the server starts that system
// again; after one that failed while it wrote, nothing starts it, and the
// message says that it may be shut down.
func TestInstallKeepResetUnanswered(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, half := range []bool{false, true} {
			t.Run(string(typ)+map[bool]string{false: ", written", true: ", half-written"}[half], func(t *testing.T) {
				t.Parallel()
				var d *rescueHost
				var decision *v1alpha1.DiskDecision
				if half {
					d, decision, _ = s.keepHalfWritten(t, rescueSetup{typ: typ})
					// the next attempt leaves the server in the provider's
					// rescue system, which is shut down as well
					d.srv.PowerOff()
					d.install(decision)
					d.run(v1alpha1.StepLoadImage)
					d.withdraw()
					d.run("")
				} else {
					d, decision, _ = s.keepWritten(t, rescueSetup{typ: typ})
				}
				before, resets := d.srv.Disks(), d.srv.Count("reset")
				d.install(decision)
				d.stopEffect, d.atEffect = "shutdown 2", func() {
					f := fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusGatewayTimeout, Times: 1}
					if typ == cloudType {
						f.Path = "/servers/*/actions/reset"
						d.cloud.Fail(f)
					} else {
						d.robot.Fail(f)
					}
				}
				h := d.run("")
				if !strings.Contains(h.Status.LastOperation.Message, "but the reset failed") {
					t.Errorf("ended: %s", h.Status.LastOperation.Message)
				}
				if half {
					d.expectFailed(h, newSystemNote+"; the server may be shut down: switch it off at its provider before you install again")
					if got := d.srv.System(); got != installtest.SystemHalted || d.srv.Count("reset") != resets {
						t.Errorf("the server runs %s and saw %q", got, d.srv.Effects())
					}
				} else {
					d.expectFailed(h, "")
					d.expectServer(installtest.SystemInstalled)
				}
				d.expectDataKept(before)
				d.expectHeldFor(h, v1alpha1.OperationRequest{ID: d.s.hostDisks(t, d.key).Status.Written.OperationID})
			})
		}
	}
}

// TestInstallKeepRebootedByOthers: the installer is done, and before the
// server restarts from ump's rescue system somebody starts it from its disks:
// the new system runs, with the kept volumes mounted, and is not reset. While
// it boots, or has no SSH server yet, the install waits. A rescue system that
// answers no more, for as long as a server may be silent, is reset.
func TestInstallKeepRebootedByOthers(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		typ  v1alpha1.ProviderType
		port int
		// started says that somebody starts the server; err is what its
		// connections end with for as long as lasts says.
		started bool
		err     error
		lasts   time.Duration
	}{
		{name: "it answers", typ: robotType, started: true},
		{name: "it answers, Hetzner Cloud", typ: cloudType, started: true},
		{name: "it answers, another port before", typ: robotType, port: 2222, started: true},
		{name: "it boots", typ: robotType, started: true, err: syscall.EHOSTUNREACH, lasts: 2 * time.Minute},
		{name: "it has no SSH server yet", typ: robotType, started: true, err: syscall.ECONNREFUSED, lasts: backLimit + time.Minute},
		{name: "the rescue system hangs", typ: robotType, err: syscall.EHOSTUNREACH, lasts: backLimit + time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			setup := rescueSetup{typ: tc.typ}
			if tc.port != 0 {
				setup.machine = func(o *installtest.Options) { o.RunningPort = tc.port }
				setup.account = func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = int32(tc.port) }
			}
			d, decision := s.keepHost(t, setup, nil)
			before := d.srv.Disks()
			req := d.install(decision)
			d.run(v1alpha1.StepReboot)
			if tc.started {
				d.startFromDisks(installtest.SystemInstalled)
			}
			until := d.clock.Now().Add(tc.lasts)
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					if d.clock.Now().Before(until) {
						return nil, dialError(network, tc.err)
					}
					return way(ctx, network, addr)
				}
			})
			d.restarted = nil
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectInstalled(h, req)
			d.expectDataKept(before)
			if want := !tc.started; (len(d.restarted) > 0) != want {
				t.Errorf("the provider was asked for %q", d.restarted)
			}
		})
	}
}

// TestInstallKeepStartedSince: the note about the server, at the end of the
// message, is of what a look finds there: somebody may have started it since
// its shutdown, into its old system or into the rescue system that was armed.
func TestInstallKeepStartedSince(t *testing.T) {
	s := needSuite(t)
	const inRescueNote = "it runs the rescue system: a reset starts it from its disks again"
	t.Run("after a shutdown that hung", func(t *testing.T) {
		t.Parallel()
		d, decision := s.keepHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.ShutdownTime = -1 }}, nil)
		d.install(decision)
		// ump disarms its rescue system as it gives the server up
		d.stopEffect, d.atEffect = "disarm 1", func() { d.startFromDisks(installtest.SystemRunning) }
		h := d.run("")
		d.expectFailed(h, "")
		if !strings.Contains(h.Status.LastOperation.Message, "did not shut down") {
			t.Errorf("ended: %s", h.Status.LastOperation.Message)
		}
		d.expectServer(installtest.SystemRunning)
	})
	t.Run("in the shutdown, into the rescue system", func(t *testing.T) {
		t.Parallel()
		// Hetzner Cloud reports no host key of it. The boot ends with the
		// connections that it refuses, not by its time: the install has to
		// meet one of them, which tells that the old system went, also where
		// it looks late
		d, decision := s.keepHost(t, rescueSetup{typ: cloudType, machine: func(o *installtest.Options) { o.BootTime = time.Minute }}, nil)
		d.install(decision)
		d.stopEffect, d.atEffect = "shutdown 1", d.srv.Reset
		h := d.run("")
		d.expectFailed(h, inRescueNote)
		if !strings.Contains(h.Status.LastOperation.Message, "another system answers there now") {
			t.Errorf("ended: %s", h.Status.LastOperation.Message)
		}
		d.expectServer(installtest.SystemRescue)
	})
	t.Run("once it was down, while meshi waits for that", func(t *testing.T) {
		t.Parallel()
		d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
		before := d.srv.Disks()
		d.install(decision)
		d.cancelledShutdown(nil)
		d.awaitShutdown()
		d.until("a look without an answer", func(h *v1alpha1.MeshiHost) bool {
			rec, err := readInstallRecord(h.Status.LastOperation.Checkpoint)
			return err == nil && rec.Quiet != nil
		})
		d.startFromDisks(installtest.SystemRunning)
		start := d.clock.Now()
		h := d.run("")
		d.expectFailed(h, "")
		if took := d.clock.Now().Sub(start); took >= backLimit {
			t.Errorf("the old system answered, and the install ended after %s", took)
		}
		d.expectServer(installtest.SystemRunning)
		d.expectDataKept(before)
	})
	for _, step := range []string{v1alpha1.StepLoadImage, v1alpha1.StepCheckDisks} {
		t.Run("after an install that wrote its system completely, at "+step, func(t *testing.T) {
			t.Parallel()
			d, decision, first := s.keepWritten(t, rescueSetup{typ: robotType})
			before := d.srv.Disks()
			d.install(decision)
			d.run(step)
			d.startFromDisks(installtest.SystemInstalled)
			h := d.run("")
			d.expectFailed(h, "")
			d.expectServer(installtest.SystemInstalled)
			d.expectHeldFor(h, first)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepWrittenInRescue: a message that says that the new system is
// written completely also says that the server is still in the rescue system,
// where it is: after an install that was cancelled before it restarted the
// server, and after another one with the same decision.
func TestInstallKeepWrittenInRescue(t *testing.T) {
	s := needSuite(t)
	const waits = writtenNote + "; the server stays in the rescue system: a reset starts the new system"
	for _, step := range []string{v1alpha1.StepBootFromDisks, v1alpha1.StepReboot, v1alpha1.StepVerify} {
		t.Run("cancelled at "+step, func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.run(step)
			d.withdraw()
			h := d.run("")
			if step == v1alpha1.StepVerify {
				d.expectFailed(h, writtenNote)
				d.expectServer(installtest.SystemInstalled)
			} else {
				d.expectFailed(h, waits)
				d.expectServer(installtest.SystemImage)
			}
			d.srv.PowerOff()
			d.install(decision)
			d.run(v1alpha1.StepLoadImage)
			d.withdraw()
			h = d.run("")
			d.expectFailed(h, waits)
			d.expectServer(installtest.SystemRescue)
			d.expectDataKept(before)
			d.srv.Reset()
			d.expectServer(installtest.SystemInstalled)
		})
	}
}

// TestInstallKeepRestartedLate: meshi stops as the shutdown goes out, and
// looks at the server again only once that is down. Nothing says that its
// system took the command: the server is not reset, and the message says that
// it may be shut down.
func TestInstallKeepRestartedLate(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: typ}, nil)
			before := d.srv.Disks()
			d.install(decision)
			d.stopEffect = "shutdown 1"
			d.until("the shutdown", func(*v1alpha1.MeshiHost) bool {
				if d.stopped {
					d.awaitShutdown()
				}
				return d.stopped
			})
			h := d.run("")
			if op := h.Status.LastOperation; !strings.Contains(op.Message, "does not answer any more, and nothing says that its system took the command to shut down") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectFailed(h, "the server may be shut down: look at it at its provider, and reset it there if nothing runs")
			d.expectServer(installtest.SystemHalted)
			d.expectEffects("arm", "shutdown", "disarm")
			d.expectDataKept(before)
			d.expectNotHeld(h)
		})
	}
}
