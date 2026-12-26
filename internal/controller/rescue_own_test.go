// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The tests of a server that starts its own system from its disks in place of
// the rescue system that meshi armed: meshi sends it nothing more, says on the
// host what happened, and the next operation can start.

// ownWay is an operation that takes a server into its provider's rescue system.
type ownWay string

const (
	ownAcquire ownWay = "acquire-rescue"
	ownErase   ownWay = "an install that erases"
	ownKeep    ownWay = "an install that keeps the data"
)

var ownWays = []ownWay{ownAcquire, ownErase, ownKeep}

// step is where that operation waits for the rescue system.
func (way ownWay) step() string {
	if way == ownAcquire {
		return v1alpha1.StepEnterRescue
	}
	return v1alpha1.StepEnterProviderRescue
}

// began is the first step of that operation on the way there.
func (way ownWay) began() string {
	if way == ownAcquire {
		return v1alpha1.StepArmRescue
	}
	return way.step()
}

// restart is what a message calls what brought the server there: an
// acquire-rescue starts one that is off by then.
func (way ownWay) restart() string {
	if way == ownAcquire {
		return "start"
	}
	return "reset"
}

// ownSetup is a server whose firmware starts its disks although the rescue
// system is armed.
type ownSetup struct {
	way ownWay
	typ v1alpha1.ProviderType
	off bool
	// recorded: a login saw the host key of its system. refuses: that system
	// does not let the account's key in.
	recorded, refuses bool
}

// asked is how often the provider is asked to restart or switch the server on the
// way there: one that is on is shut down first by an acquire-rescue. (An install
// that keeps the data has the server's own system do that.)
func (o ownSetup) asked() int {
	if o.way == ownAcquire && !o.off {
		return 2
	}
	return 1
}

func (o ownSetup) String() string {
	name := string(o.way) + ", " + string(o.typ) + map[bool]string{false: ", on", true: ", off"}[o.off]
	if o.recorded {
		name += ", a known host key"
	}
	if o.refuses {
		name += ", no login"
	}
	return name
}

// ownHost makes the host with that server; ask asks for the operation.
func (s *testSuite) ownHost(t *testing.T, o ownSetup) (d *rescueHost, ask func() v1alpha1.OperationRequest) {
	t.Helper()
	setup := rescueSetup{
		typ: o.typ, off: o.off, refuses: o.refuses,
		machine: func(opts *installtest.Options) { opts.RescueDoesNotStart = true },
		host: func(h *v1alpha1.MeshiHost) {
			if !o.recorded {
				h.Status.Inspection.HostKey = ""
			}
		},
	}
	switch o.way {
	case ownErase:
		d = s.installHost(t, setup)
		d.keepSurvey()
		decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
		return d, func() v1alpha1.OperationRequest { return d.install(decision) }
	case ownKeep:
		d, decision := s.keepHost(t, setup, nil)
		return d, func() v1alpha1.OperationRequest { return d.install(decision) }
	}
	d = s.rescueHost(t, setup)
	if !o.refuses {
		d.letIn()
	}
	return d, func() v1alpha1.OperationRequest { return d.request(false) }
}

// ownText is what the operation says of a server that runs its own system
// again: says is what that system says of itself, "" where its host key told.
func ownText(o ownSetup, says string) string {
	text := "node-1 started from its own disks again, not into the rescue system"
	if !o.off && o.way != ownAcquire {
		text += ", or the reset did not restart it"
	}
	text += ": " + says
	if says == "" {
		text += "its own system answers there"
	}
	text += ". Nothing was written or changed there, and it runs on. Look at its console at the provider"
	if o.typ == robotType {
		text += ": its firmware has to try the network before the disks"
	}
	return text + ". Then try again"
}

// ownSays is what the server's own system says of itself where meshi asks it.
func (d *rescueHost) ownSays() string {
	return "the system that answers at " + d.address + " (Ubuntu 24.04.3 LTS) runs from a disk (ext4 on /dev/sda1)"
}

// ownNote is what the message of an operation adds that ended before it could
// say so itself.
const ownNote = "the server started from its own disks again, not into the rescue system, and nothing was changed there"

// expectOwn checks that the server runs the system of its own, which nobody
// touched since the reset into the rescue system: nothing went out after it
// but the disarm, its disks are as they were, and the host is as before.
func (d *rescueHost) expectOwn(o ownSetup, before *v1alpha1.MeshiHost, disks *umpdisks.Survey) *v1alpha1.MeshiHost {
	d.t.Helper()
	d.expectOld(false, disks)
	want := []string{"arm", "reset", "disarm"}
	switch {
	case o.way == ownAcquire && !o.off:
		want = []string{"arm", "power-off", "power-on", "disarm"}
	case o.way == ownAcquire, o.off && o.typ == robotType:
		// (Robot switches a server on with its power button)
		want[1] = "power-on"
	}
	if o.way == ownKeep && !o.off {
		want = slices.Insert(want, 1, "shutdown")
	}
	d.expectEffects(want...)
	d.mu.Lock()
	if len(d.restarted) != o.asked() {
		d.t.Errorf("the provider was asked to restart or switch the server: %q", d.restarted)
	}
	d.mu.Unlock()
	if len(d.srv.Entries()) > 0 || len(d.commands) > 0 {
		d.t.Errorf("something ran on the server: ump's rescue system %q, commands %q", d.srv.Entries(), d.commands)
	}
	h := d.host()
	d.expectNotHeld(h)
	// (the look before an install that keeps the data may have found that data)
	if h.Status.Phase != before.Status.Phase && !v1alpha1.DisksGated(h) || !slices.Equal(mustJSON(d.t, h.Spec.Login), mustJSON(d.t, before.Spec.Login)) ||
		!slices.Equal(v1alpha1.HostKeys(h), v1alpha1.HostKeys(before)) {
		d.t.Errorf("the host is %s with the login %+v and the host keys %q, before %s, %+v, %q",
			h.Status.Phase, h.Spec.Login, v1alpha1.HostKeys(h), before.Status.Phase, before.Spec.Login, v1alpha1.HostKeys(before))
	}
	if o.recorded {
		d.expectLogin(true, true)
	}
	d.expectNowhere(ownPassword)
	d.expectKeysListed()
	d.expectNoSecrets()
	return h
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// expectGoesThrough has the firmware start the rescue system from now on, asks
// for the operation again, and checks that it goes through.
func (d *rescueHost) expectGoesThrough(ask func() v1alpha1.OperationRequest) {
	d.t.Helper()
	d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
	req := ask()
	h := d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		d.t.Errorf("the next one ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	if h.Status.LastOperation.Action == v1alpha1.ActionInstall {
		d.expectInstalled(h, req)
	}
	if p := d.srv.Problems(); len(p) > 0 {
		d.t.Errorf("side effects without their record before them: %q", p)
	}
}

// resetInto has the operation go on until the server was restarted for the
// rescue system.
func (d *rescueHost) resetInto() {
	d.t.Helper()
	d.until("the reset", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("reset")+d.srv.Count("power-on") > 0 })
}

// TestOwnSystem: a server whose firmware starts its disks although the rescue
// system is armed, for each operation that takes it there, on Robot and on
// Hetzner Cloud, on or off before, with a host key that is known or not, and
// with a login or without. The operation ends within minutes where meshi can
// tell, and says what happened; the server runs on, also one that was off
// before, which the message says; and the next operation goes through.
func TestOwnSystem(t *testing.T) {
	s := needSuite(t)
	for _, way := range ownWays {
		for _, typ := range bothTypes {
			for _, off := range []bool{false, true} {
				for _, recorded := range []bool{false, true} {
					for _, refuses := range []bool{false, true} {
						o := ownSetup{way, typ, off, recorded, refuses}
						if refuses && !off && way == ownKeep {
							continue // it could not shut the server down
						}
						t.Run(o.String(), func(t *testing.T) {
							t.Parallel()
							testOwnSystem(t, s, o)
						})
					}
				}
			}
		}
	}
}

func testOwnSystem(t *testing.T, s *testSuite, o ownSetup) {
	d, ask := s.ownHost(t, o)
	if o.recorded {
		d.ownLogin()
	}
	before, disks := d.host(), d.srv.Disks()
	ask()
	d.resetInto()
	reset := d.clock.Now()
	h := d.run("")
	took := d.clock.Now().Sub(reset)
	op := h.Status.LastOperation
	// the server's own system had a key before the reset, where it was on
	told := !o.off || o.recorded || !o.refuses
	want, note := "", ""
	switch {
	case !told:
		want, note = o.way.step()+" of "+d.action+" failed: the rescue system did not let meshi in within 15m0s of the server's "+o.way.restart()+": ", mayRun
	case o.off && !o.recorded:
		want, note = ownText(o, d.ownSays()), stillRuns
	default:
		want = ownText(o, "")
		if o.off {
			note = stillRuns
		}
	}
	if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, want) || told && !strings.HasPrefix(op.Message, want+"; cleanup: done") {
		t.Errorf("ended %s at %s: %s\nwant %s", op.State, op.Step, op.Message, want)
	}
	d.expectFailed(h, note)
	if strings.Contains(op.Message, "Checkpoint") || strings.Contains(op.Message, "install:") {
		t.Errorf("the message has ump's words for programs: %s", op.Message)
	}
	if told && took > 4*time.Minute || !told && took < rescueAnswers {
		t.Errorf("ended %s after the reset", took)
	}
	d.expectOwn(o, before, disks)
	if o.way == ownKeep && o.refuses {
		return // that system cannot be shut down
	}
	d.expectGoesThrough(ask)
}

// TestOwnSystemRestarts stops meshi right after every write of the operation's
// record from the step on that enters the rescue system, and right after every
// side effect, where the server starts its own system again: a new host
// controller goes on each time, and sends that system nothing. (Right after the
// reset the time jumps to where that system counts: the looks until then are
// all the same.)
func TestOwnSystemRestarts(t *testing.T) {
	s := needSuite(t)
	for _, way := range ownWays {
		for _, typ := range bothTypes {
			for _, off := range []bool{false, true} {
				if way != ownAcquire && (typ == robotType) == off {
					continue // both providers have their turn all the same
				}
				o := ownSetup{way: way, typ: typ, off: off}
				t.Run(o.String(), func(t *testing.T) {
					t.Parallel()
					testOwnSystemRestarts(t, s, o)
				})
			}
		}
	}
}

func testOwnSystemRestarts(t *testing.T, s *testSuite, o ownSetup) {
	run := func(d *rescueHost, ask func() v1alpha1.OperationRequest) *v1alpha1.MeshiHost {
		ask()
		d.until("", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("reset")+d.srv.Count("power-on") > 0 })
		d.clock.Add(resetTakes)
		return d.run("")
	}
	d, ask := s.ownHost(t, o)
	run(d, ask)
	writes, effects := d.writes, d.srv.Effects()
	if writes < 8 || len(effects) < 3 {
		t.Fatalf("%d writes, side effects %q: nothing to stop at", writes, effects)
	}
	first := slices.Index(d.writeSteps, o.way.began()) + 1
	check := func(t *testing.T, d *rescueHost, ask func() v1alpha1.OperationRequest) {
		t.Helper()
		disks := d.srv.Disks()
		h := run(d, ask)
		if !d.stopped && d.writes >= d.stopWrite {
			t.Error("meshi was not stopped")
		}
		op := h.Status.LastOperation
		if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "; cleanup: done") {
			t.Errorf("ended %s: %s", op.State, op.Message)
		}
		d.expectNotHeld(h)
		// where it stopped between the record of a request and the request,
		// meshi cannot know whether that went out: the server may run what it
		// ran before, or be down, and is started from its disks then
		system := d.srv.System()
		d.expectOld(o.off && system == installtest.SystemOff, disks)
		// an arm that may have gone out before the shutdown is sent again
		if n := d.srv.Count("arm"); n > 1 && (o.way != ownKeep || o.off || n > 2) {
			t.Errorf("armed %d times", n)
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		own := 0
		for _, r := range d.restarted {
			if strings.HasSuffix(r, ": "+installtest.SystemRunning) {
				own++
			}
		}
		// the reset into the rescue system is the only one that its own system
		// sees, or the request to shut down; one that keeps the data shut it down
		// before
		if want := map[bool]int{true: 1}[!o.off && o.way != ownKeep]; own > want {
			t.Errorf("the server's own system was restarted or switched off: %q", d.restarted)
		}
		if strings.Contains(op.Message, startedOwn) && len(d.restarted) > o.asked() {
			t.Errorf("the provider was asked for %q; the message says %s", d.restarted, op.Message)
		}
	}
	for n := first; n <= writes; n++ {
		t.Run(fmt.Sprintf("after write %d", n), func(t *testing.T) {
			d, ask := s.ownHost(t, o)
			d.stopWrite = n
			check(t, d, ask)
		})
	}
	seen := map[string]int{}
	for _, e := range effects {
		seen[e]++
		stop := fmt.Sprintf("%s %d", e, seen[e])
		t.Run("at "+stop, func(t *testing.T) {
			d, ask := s.ownHost(t, o)
			d.stopEffect = stop
			if e == "shutdown" {
				// on a slow machine it would be down before the next host
				// controller looks, which cannot tell that from a way there
				// that is gone, and rightly leaves the server as it is
				d.downOnceSeen()
			}
			check(t, d, ask)
		})
	}
}

// TestOwnSystemCancelled: a person cancels the operation while the server runs
// its own system again: right after the reset, before meshi looked, or once one
// look found that system. The server is left as it runs, the rescue system is
// disarmed, and the message says what runs there.
func TestOwnSystemCancelled(t *testing.T) {
	s := needSuite(t)
	const reset, found = "right after the reset", "once one look found it"
	for _, way := range ownWays {
		for _, typ := range bothTypes {
			for _, off := range []bool{false, true} {
				for _, refuses := range []bool{false, true} {
					o := ownSetup{way: way, typ: typ, off: off, refuses: refuses}
					for _, at := range []string{reset, found} {
						if refuses && (!off || at == found) {
							continue // its host key tells; nobody finds it
						}
						t.Run(o.String()+", "+at, func(t *testing.T) {
							t.Parallel()
							d, ask := s.ownHost(t, o)
							before, disks := d.host(), d.srv.Disks()
							ask()
							if at == found {
								d.until("a look that finds its own system", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).Own != nil })
							} else {
								d.resetInto()
							}
							d.withdraw()
							start := d.clock.Now()
							h := d.run("")
							op, note := h.Status.LastOperation, ""
							if at == found {
								note = ownNote
							}
							if off {
								left := stillRuns
								if refuses {
									left = mayRun
								}
								note = strings.TrimPrefix(note+"; "+left, "; ")
							}
							d.expectFailed(h, note)
							if !strings.HasPrefix(op.Message, "cancelled") {
								t.Errorf("ended: %s", op.Message)
							}
							if took := d.clock.Now().Sub(start); took > backLimit+time.Minute {
								t.Errorf("ended after %s", took)
							}
							d.expectOwn(o, before, disks)
						})
					}
				}
			}
		}
	}
}

// TestOwnSystemThenRescue: the server ran its own system for a while, and
// somebody restarts it, so that the armed rescue system starts after all: while
// the operation still waits for it, which goes on then and goes through; or
// while it cleans up, where nobody disarmed it yet: the server starts from its
// disks again, or is switched off as it was before. One that answers nothing
// any more is left as it is, and the message says so.
func TestOwnSystemThenRescue(t *testing.T) {
	s := needSuite(t)
	for _, way := range ownWays {
		for _, typ := range bothTypes {
			for _, off := range []bool{false, true} {
				o := ownSetup{way: way, typ: typ, off: off}
				restart := func(d *rescueHost) {
					d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
					d.srv.Reset()
				}
				t.Run(o.String()+", in time", func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, o)
					ask()
					d.until("a look that finds its own system", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).Own != nil })
					restart(d)
					h := d.run("")
					if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || strings.Contains(op.Message, startedOwn) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
				})
				t.Run(o.String()+", in the cleanup", func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, o)
					disks := d.srv.Disks()
					ask()
					d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
					restart(d)
					h := d.run("")
					d.expectFailed(h, "")
					d.expectOld(off, disks)
					d.expectNotHeld(h)
				})
				t.Run(o.String()+", and answers no more", func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, o)
					silent := d.silence()
					before, disks := d.host(), d.srv.Disks()
					ask()
					d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
					silent.Store(true)
					start := d.clock.Now()
					h := d.run("")
					note := map[bool]string{false: leftText(leftSilent), true: mayRun}[off]
					d.expectFailed(h, note)
					if took := d.clock.Now().Sub(start); took < backLimit || took > backLimit+time.Minute {
						t.Errorf("ended after %s", took)
					}
					d.expectOwn(o, before, disks)
				})
			}
		}
	}
}

// ownRecord has the host's record as a meshi left it that took the server's own
// system for the rescue system: its host key is the rescue system's, and nothing
// says that the system was asked what it runs from.
func (d *rescueHost) ownRecord() {
	d.t.Helper()
	own := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(d.srv.HostKeys(installtest.SystemRunning)[0])))
	d.setRecord(func(op *v1alpha1.OperationStatus) {
		var cp map[string]any
		if err := json.Unmarshal([]byte(op.Checkpoint), &cp); err != nil {
			d.t.Fatal(err)
		}
		delete(cp, "asked")
		delete(cp, "shut")
		rescue := cp["rescue"].(map[string]any)
		rescue["host_keys"] = map[string]any{"rescue": own}
		// Hetzner Cloud reports no host key
		if r, ok := rescue["rescue"].(map[string]any); ok {
			delete(r, "host_key_fingerprints")
		}
		op.Checkpoint = string(mustJSON(d.t, cp))
	})
}

// TestOwnSystemOldRecord: meshi was updated while an operation went on that had
// taken the server's own system for the rescue system: that one is asked before
// anything is read or loaded there, and before it is reset or switched off, also
// where meshi stopped right after ump's record that the server is in the rescue
// system. A meshi that asked it before says so in that record already.
func TestOwnSystemOldRecord(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		way  ownWay
		step string
	}{
		{ownAcquire, v1alpha1.StepEnterRescue},
		{ownAcquire, v1alpha1.StepCollect},
		{ownAcquire, v1alpha1.StepBootBack},
		{ownErase, v1alpha1.StepLoadImage},
		{ownKeep, v1alpha1.StepLoadImage},
	} {
		for _, off := range []bool{false, true} {
			for _, cancel := range []bool{false, true} {
				o := ownSetup{way: tc.way, typ: cloudType, off: off}
				name := o.String() + ", " + tc.step
				if cancel {
					name += ", cancelled"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, o)
					d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
					disks := d.srv.Disks()
					ask()
					if tc.step == v1alpha1.StepEnterRescue {
						d.stopRecord = func(cp *rescueAcquisition) bool { return cp.Rescue != nil && cp.Rescue.Step == install.StepInRescue }
						d.until("ump's record", func(*v1alpha1.MeshiHost) bool { return d.stopped })
					} else {
						d.run(tc.step)
					}
					if cp := recordOf(d.host()); !cp.Asked || cp.Rescue.HostKeys.Rescue == "" {
						t.Errorf("the record does not say that the system was asked: %+v", cp.rescueRecord)
					}
					d.startFromDisks(installtest.SystemRunning)
					d.ownRecord()
					d.mu.Lock()
					d.restarted, d.commands = nil, nil
					d.mu.Unlock()
					if cancel {
						d.withdraw()
					}
					h := d.run("")
					op := h.Status.LastOperation
					d.expectOld(false, disks)
					d.expectNotHeld(h)
					if len(d.restarted) > 0 || len(d.commands) > 0 || len(d.srv.Entries()) > 0 {
						t.Errorf("the provider was asked for %q; on the server ran %q, entries %q", d.restarted, d.commands, d.srv.Entries())
					}
					note, says := map[bool]string{true: stillRuns}[off], ownText(o, d.ownSays())
					if o.way == ownAcquire && !off {
						// (that meshi shut nothing down, and reset the server)
						says = strings.Replace(says, "rescue system: ", "rescue system, or the reset did not restart it: ", 1)
					}
					switch {
					case tc.step == v1alpha1.StepBootBack && !cancel:
						if op.State != v1alpha1.OperationSucceeded || off && !strings.HasSuffix(op.Message, "; "+stillRuns) {
							t.Errorf("ended %s: %s", op.State, op.Message)
						}
						return
					case !cancel && !strings.HasPrefix(op.Message, says+"; cleanup: done"):
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					d.expectFailed(h, note)
				})
			}
		}
	}
}

// TestRescueCannotTell: a rescue system that cannot tell what it runs from
// counts as the rescue system: each operation goes through in it, and where it
// is cancelled before meshi got in there, the server starts from its disks
// again, or is switched off as it was before.
func TestRescueCannotTell(t *testing.T) {
	s := needSuite(t)
	for _, way := range ownWays {
		for _, typ := range bothTypes {
			for _, off := range []bool{false, true} {
				for _, cancel := range []bool{false, true} {
					o := ownSetup{way: way, typ: typ, off: off, recorded: true}
					t.Run(o.String()+map[bool]string{true: ", cancelled"}[cancel], func(t *testing.T) {
						t.Parallel()
						d, ask := s.ownHost(t, o)
						d.srv.Configure(func(o *installtest.Options) {
							o.RescueDoesNotStart, o.RescueRoot = false, installtest.RootUnknown
						})
						disks := d.srv.Disks()
						ask()
						if cancel {
							d.resetInto()
							d.withdraw()
						}
						h := d.run("")
						if cancel {
							d.expectFailed(h, "")
							d.expectOld(off, disks)
							d.expectNotHeld(h)
							return
						}
						if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
							t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
						}
					})
				}
			}
		}
	}
}

// TestLoadImageNotSaid: before an install loads ump's rescue system, the system
// that is to do it is asked again what it runs from. Where it does not say, as
// where the connection is lost in between, meshi asks a few times, and the
// install goes on once it says it; where it never does, the install ends, and
// the server starts from its disks again.
func TestLoadImageNotSaid(t *testing.T) {
	s := needSuite(t)
	for _, fails := range []int32{2, 1000} {
		t.Run(fmt.Sprintf("%d times", fails), func(t *testing.T) {
			t.Parallel()
			var left atomic.Int32
			d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) {
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					if c.System == installtest.SystemRescue && strings.Contains(c.Line, "root_on 0") && left.Add(-1) >= 0 {
						return 1, true
					}
					return exec(c)
				}
			}})
			before := d.keepSurvey()
			d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
			d.run(v1alpha1.StepLoadImage)
			left.Store(fails)
			h := d.run("")
			op := h.Status.LastOperation
			if fails < maxDrops {
				if op.State != v1alpha1.OperationSucceeded {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				return
			}
			if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "did not say what it runs from") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectOld(false, before)
			d.expectNotHeld(h)
		})
	}
}

// TestOwnSystemFreeBSD: the server's own system is FreeBSD, which ump's library
// tells by its kernel, at once: the operation waits until the reset had its
// time all the same, and ends as with any other system.
func TestOwnSystemFreeBSD(t *testing.T) {
	s := needSuite(t)
	for _, way := range []ownWay{ownAcquire, ownErase} {
		o := ownSetup{way: way, typ: cloudType, off: true}
		t.Run(o.String(), func(t *testing.T) {
			t.Parallel()
			d, ask := s.ownHost(t, o)
			d.srv.Configure(func(o *installtest.Options) {
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					if c.System == installtest.SystemRunning && strings.Contains(c.Line, "root_on 0") {
						head, _, _ := strings.Cut(strings.TrimPrefix(c.Line, "echo "), ";")
						_, _ = io.WriteString(c.Stdout, head+"\n0\nFreeBSD 14.3-RELEASE\nFreeBSD\n")
						return 0, true
					}
					return exec(c)
				}
			})
			before, disks := d.host(), d.srv.Disks()
			ask()
			h := d.run("")
			d.expectFailed(h, stillRuns)
			if op := h.Status.LastOperation; !strings.HasPrefix(op.Message, ownText(o, "FreeBSD answers there, and the provider's rescue system is no FreeBSD")+"; cleanup: done") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectOwn(o, before, disks)
		})
	}
}

// TestRescueFromDisk: a provider whose rescue system runs from a disk of its own
// says whether that one runs: its answer tells it from the server's own system,
// and where the provider does not answer, nothing does. Where such a provider
// restarts a server as it disarms its rescue system, it is not asked to for one
// that runs its own system.
func TestRescueFromDisk(t *testing.T) {
	private, pub, err := sshkey.Generate("meshi-test", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name          string
		rescue, fails bool
		want          rescueSystem
	}{
		{"its own system", false, false, systemDisks},
		{"the rescue system", true, false, systemInRescue},
		{"the provider does not answer", true, true, systemUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, err := installtest.Start(installtest.Options{Address: lookAddress, RescueRoot: installtest.RootOnDisk, BootTime: time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			srv.Allow(installtest.SystemRunning, "root", pub)
			if _, err := srv.Arm([]string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))}); err != nil {
				t.Fatal(err)
			}
			system := installtest.SystemRunning
			if tc.rescue {
				system = installtest.SystemRescue
				srv.Reset()
				eventually(t, "the rescue system", func() error {
					if got := srv.System(); got != system {
						return fmt.Errorf("the server runs %s", got)
					}
					return nil
				})
			}
			acct, cache := robotAccount(t, 1)
			a, err := cache.Get(ctx, acct)
			if err != nil {
				t.Fatal(err)
			}
			isp := installtest.NewProvider(srv)
			isp.ArmReboots = true
			a.Provider = isp
			trip := func(own *ownSystem) *rescueTrip {
				tr := lookTrip(acct, cache, srv.Dial, signer)
				tr.rec.Own = own
				return tr
			}
			if tc.fails {
				for range 5 {
					isp.Fail("InDiskRescue", errors.New("no answer"))
				}
			}
			tr := trip(nil)
			if got := tr.asks(ctx, srv.HostKeys(system)[0]); got != tc.want || (tr.says != "") != (tc.want == systemDisks) {
				t.Errorf("the server runs %v and says %q, want %v", got, tr.says, tc.want)
			}
			if !slices.Contains(isp.Calls(), "InDiskRescue") {
				t.Errorf("the provider was asked for %q", isp.Calls())
			}
			if tc.want == systemDisks {
				if err := trip(&ownSystem{}).leave(ctx); err != nil || slices.Contains(isp.Calls(), "DisableRescue") || srv.Count("reset") > 0 {
					t.Errorf("leaving it: %v; the provider was asked for %q, the server saw %q", err, isp.Calls(), srv.Effects())
				}
			}
		})
	}
}

// lookAddress is where the server of a lookTrip answers.
const lookAddress = "192.0.2.11"

// lookTrip is the way of a server that was reset into the rescue system, for a
// look at it without an operation around it.
func lookTrip(acct *v1alpha1.MeshiAccount, cache *ispclient.Cache, dial dialer, signer ssh.Signer) *rescueTrip {
	return &rescueTrip{
		s: &stepRun{
			r: &HostReconciler{Options: Options{Dial: dial, Cache: cache}}, account: acct,
			host: &v1alpha1.MeshiHost{Spec: v1alpha1.MeshiHostSpec{ServerID: "2345678"}, Status: v1alpha1.MeshiHostStatus{Addresses: v1alpha1.HostAddresses{IPv4: lookAddress}}},
		},
		rec: &rescueRecord{Rescue: &install.Checkpoint{
			Format: install.CheckpointFormat, Step: install.StepEnterProviderRescue, Phase: install.PhaseWait, Started: true,
			Rescue: &install.Rescue{Armed: true},
		}},
		checkpoint: func() string { return "" },
		signer:     func(context.Context) (ssh.Signer, error) { return signer, nil },
	}
}

// farConn is a connection to a server that is a round trip away: what answers a
// write comes after it.
type farConn struct {
	net.Conn
	trip  time.Duration
	mu    sync.Mutex
	wrote time.Time
}

func (c *farConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.wrote = time.Now()
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *farConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	at := c.wrote
	c.wrote = time.Time{}
	c.mu.Unlock()
	if !at.IsZero() {
		time.Sleep(time.Until(at.Add(c.trip)))
	}
	return n, err
}

// TestAsks: the question what a system runs from takes one login, also at a
// server that is a quarter of a second away, so that no login there takes less
// than a second. A system that never answers is not known, and meshi waits for
// it no longer than askTimeout: ump's library would for half a minute.
func TestAsks(t *testing.T) {
	was := askTimeout
	defer func() { askTimeout = was }()
	private, pub, err := sshkey.Generate("meshi-test", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	acct, cache := robotAccount(t, 1)
	for _, tc := range []struct {
		name  string
		trip  time.Duration
		hangs bool
		want  rescueSystem
	}{
		{"far away", 250 * time.Millisecond, false, systemDisks},
		{"never answers", 0, true, systemUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ended := make(chan struct{})
			defer close(ended)
			opts := installtest.Options{Address: lookAddress}
			if tc.hangs {
				askTimeout = time.Second
				opts.Exec = func(*installtest.Command) (int, bool) { <-ended; return 1, true }
			}
			srv, err := installtest.Start(opts)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			srv.Allow(installtest.SystemRunning, "root", pub)
			dials := 0
			tr := lookTrip(acct, cache, func(ctx context.Context, network, addr string) (net.Conn, error) {
				dials++
				c, err := srv.Dial(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				time.Sleep(tc.trip)
				return &farConn{Conn: c, trip: tc.trip}, nil
			}, signer)
			asked := time.Now()
			got := tr.asks(context.Background(), srv.HostKeys(installtest.SystemRunning)[0])
			if took := time.Since(asked); tc.hangs && took > 25*time.Second {
				t.Errorf("meshi waited %s for an answer, and not %s", took, askTimeout)
			}
			if got != tc.want || strings.HasSuffix(tr.says, " runs from a disk (ext4 on /dev/sda1)") != (tc.want == systemDisks) || dials != 1 {
				t.Errorf("the server runs %v and says %q after %d connections, want %v", got, tr.says, dials, tc.want)
			}
		})
	}
}

// TestOwnSystemToldOnce: ump's library asked the system that answers, which runs
// from a disk, and meshi's own look right after it is refused: that answer counts.
// A wait that ended without one tells nothing.
func TestOwnSystemToldOnce(t *testing.T) {
	tr := lookTrip(&v1alpha1.MeshiAccount{}, nil, func(_ context.Context, network, _ string) (net.Conn, error) {
		return nil, dialError(network, syscall.ECONNREFUSED)
	}, nil)
	tr.s.r.Options.Clock = systemClock{}
	tr.rec.ResetAt = ptrTime(time.Now().Add(-resetTakes))
	ctx := context.Background()
	if _, own := tr.ownRuns(ctx, install.ErrWaited); own || tr.rec.Own != nil {
		t.Error("a refused connection counts as the server's own system")
	}
	told := fmt.Errorf("%w: %w", install.ErrWaited, install.ErrOwnSystem)
	if out, own := tr.ownRuns(ctx, told); !own || out.err != nil || tr.rec.Own == nil {
		t.Errorf("the first answer: %v, ended with %v", own, out.err)
	}
	if out, own := tr.ownRuns(ctx, told); !own || out.err == nil || !strings.Contains(out.err.Error(), startedOwn) {
		t.Errorf("the second answer: %v, ended with %v", own, out.err)
	}
}

// dropped is a connection that the server took and closed before it showed a
// host key, as OpenSSH does for an address whose logins it refused too often.
func dropped() net.Conn {
	ours, theirs := net.Pipe()
	go func() {
		_, _ = theirs.Read(make([]byte, 64)) // the client's version
		_ = theirs.Close()
	}()
	return ours
}

// strangerWay is what another system than the one that ran before does with
// meshi, once the reset started it from the server's disks.
type strangerWay string

const (
	strangerLetsIn  strangerWay = "it lets meshi in"
	strangerRefuses strangerWay = "it refuses the key"
	// strangerSilent: it answers nothing for one look in between.
	strangerSilent strangerWay = "it refuses the key, and answers nothing for a while"
	strangerDrops  strangerWay = "it drops the connections"
	// strangerOld: the server answered nothing before the operation, and the
	// host key that a login saw is that of an older system.
	strangerOld strangerWay = "it refuses the key, and nothing answered before"
)

// TestOwnSystemStranger: the reset into the rescue system starts another system
// from the server's disks than the one that ran before, with a host key that
// nobody knows. One that lets meshi in says what it runs from. One that does not
// may be the rescue system for all that meshi can see: it is not reset and not
// switched off, and the message says that somebody has to look at it.
func TestOwnSystemStranger(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		way      ownWay
		off      bool
		stranger strangerWay
	}{
		{ownAcquire, false, strangerLetsIn},
		{ownAcquire, false, strangerRefuses},
		{ownAcquire, false, strangerSilent},
		{ownAcquire, false, strangerDrops},
		{ownAcquire, false, strangerOld},
		{ownAcquire, true, strangerDrops},
		{ownErase, false, strangerLetsIn},
		{ownErase, false, strangerRefuses},
		{ownErase, false, strangerDrops},
		{ownKeep, false, strangerLetsIn},
		{ownKeep, false, strangerRefuses},
	} {
		for _, typ := range bothTypes {
			o := ownSetup{way: tc.way, typ: typ, off: tc.off, recorded: tc.stranger == strangerOld, refuses: tc.stranger == strangerOld}
			t.Run(o.String()+", "+string(tc.stranger), func(t *testing.T) {
				t.Parallel()
				d, ask := s.ownHost(t, o)
				other := d.otherMachine()
				if tc.stranger == strangerLetsIn {
					key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
					if err != nil {
						t.Fatal(err)
					}
					other.Allow(installtest.SystemRunning, "root", key)
				}
				var silent atomic.Bool
				d.through(func(way dialer) dialer {
					return func(ctx context.Context, network, addr string) (net.Conn, error) {
						switch {
						case d.srv.Count("reset")+d.srv.Count("power-on") == 0 && tc.stranger != strangerOld:
							return way(ctx, network, addr)
						case d.srv.Count("reset")+d.srv.Count("power-on") == 0 || silent.Load():
							return nil, dialError(network, syscall.EHOSTUNREACH)
						case tc.stranger == strangerDrops:
							return dropped(), nil
						}
						return other.Dial(ctx, network, addr)
					}
				})
				disks := d.srv.Disks()
				ask()
				if tc.stranger != strangerLetsIn {
					// the wait for the rescue system goes by at once: each look
					// takes connections, of which a system has only so many
					d.resetInto()
					d.clock.Add(rescueAnswers)
				}
				if tc.stranger == strangerSilent {
					d.until("a look back that does not tell", func(h *v1alpha1.MeshiHost) bool {
						back := recordOf(h).Back
						return back != nil && back.Unsure != nil
					})
					silent.Store(true)
					d.clock.Add(d.once().RequeueAfter)
					silent.Store(false)
				} else {
					d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
				}
				start := d.clock.Now()
				h := d.run("")
				op, took := h.Status.LastOperation, d.clock.Now().Sub(start)
				if tc.stranger == strangerLetsIn {
					if want := ownText(o, d.ownSays()) + "; cleanup: done"; op.Message != want {
						t.Errorf("ended %s: %s\nwant %s", op.State, op.Message, want)
					}
				} else {
					if want := o.way.step() + " of " + d.action + " failed: the rescue system did not let meshi in within 15m0s of the server's " + o.way.restart() + ": "; !strings.HasPrefix(op.Message, want) {
						t.Errorf("ended %s: %s\nwant %s", op.State, op.Message, want)
					}
					d.expectFailed(h, map[bool]string{false: inAnotherSystem, true: mayRun}[o.off])
					if took < backLimit || took > backLimit+2*time.Minute {
						t.Errorf("the cleanup took %s", took)
					}
				}
				d.expectOld(false, disks)
				d.expectNotHeld(h)
				d.mu.Lock()
				defer d.mu.Unlock()
				if len(d.restarted) != o.asked() || len(d.commands) > 0 || len(d.srv.Entries()) > 0 {
					t.Errorf("the provider was asked for %q; on the server ran %q, entries %q", d.restarted, d.commands, d.srv.Entries())
				}
			})
		}
	}
}

// TestOwnSystemUnseen: after the reset another system than the rescue system
// runs, and refuses the account's key, or nothing gets through to it, as where a
// firewall limits the connections. Then some looks at it bring nothing. It is
// not reset and not switched off, unless nothing at all answers for as long as
// backLimit; the message says that somebody has to look at it.
func TestOwnSystemUnseen(t *testing.T) {
	s := needSuite(t)
	const refused, silent, noWay = syscall.ECONNREFUSED, syscall.EHOSTUNREACH, syscall.ENETUNREACH
	for i, tc := range []struct {
		name string
		// looks: what the first looks of the cleanup come to, nil for one that
		// finds the system. always: what each connection after the reset does.
		looks  []error
		always error
	}{
		{"refused once", []error{refused}, nil},
		{"silent once", []error{silent}, nil},
		{"no way there twice", []error{nil, nil, noWay, noWay}, nil},
		{"no way there, then silent", []error{nil, nil, noWay, silent}, nil},
		{"always refused", nil, refused},
		{"never a way there", nil, noWay},
		{"always silent", nil, silent},
	} {
		for j, o := range []ownSetup{{way: ownAcquire}, {way: ownAcquire, off: true}, {way: ownErase}, {way: ownKeep}, {way: ownKeep, off: true}} {
			o.typ = bothTypes[(i+j)%2]
			t.Run(tc.name+", "+o.String(), func(t *testing.T) {
				t.Parallel()
				d, ask := s.ownHost(t, o)
				other := d.otherMachine()
				var now atomic.Pointer[error]
				d.through(func(way dialer) dialer {
					return func(ctx context.Context, network, addr string) (net.Conn, error) {
						if d.srv.Count("reset")+d.srv.Count("power-on") == 0 {
							return way(ctx, network, addr)
						}
						if err := now.Load(); err != nil && *err != nil {
							return nil, dialError(network, *err)
						}
						return other.Dial(ctx, network, addr)
					}
				})
				disks := d.srv.Disks()
				ask()
				d.resetInto()
				now.Store(&tc.always)
				d.clock.Add(d.once().RequeueAfter)
				d.clock.Add(rescueAnswers)
				d.until("boot-back", func(h *v1alpha1.MeshiHost) bool {
					op := h.Status.LastOperation
					return op.Cleanup != nil && op.Step == v1alpha1.StepBootBack
				})
				start := d.clock.Now()
				for _, err := range tc.looks {
					now.Store(&err)
					d.clock.Add(d.once().RequeueAfter)
				}
				now.Store(&tc.always)
				if tc.always == silent {
					d.until("a request to the provider", func(*v1alpha1.MeshiHost) bool { return len(d.restarted) > o.asked() })
				} else {
					d.expectFailed(d.run(""), map[bool]string{false: inAnotherSystem, true: mayRun}[o.off])
					if len(d.restarted) != o.asked() {
						t.Errorf("the provider was asked for %q", d.restarted)
					}
					d.expectOld(false, disks)
				}
				if took := d.clock.Now().Sub(start); took < backLimit || took > backLimit+2*time.Minute {
					t.Errorf("it took %s", took)
				}
			})
		}
	}
}

// TestRescueHangs: the rescue system let meshi in and said that it runs from
// memory; then it hangs, and shows no host key any more. The server is reset
// back to its disks once the reset into the rescue system is backLimit ago; one
// that was off before is switched off at once. One that answers nothing at all
// may have restarted. Once that has lasted for backLimit an install resets it; an
// acquire-rescue asks it to shut down, and starts it. One that was off is asked to
// shut down by both.
func TestRescueHangs(t *testing.T) {
	s := needSuite(t)
	for i, how := range []struct {
		name string
		err  error // nil: it takes connections
	}{
		{"it takes connections", nil},
		{"it refuses connections", syscall.ECONNREFUSED},
		{"it answers nothing", syscall.EHOSTUNREACH},
	} {
		for j, tc := range []struct {
			way ownWay
			at  string
		}{
			{ownAcquire, v1alpha1.StepCollect},
			{ownAcquire, v1alpha1.StepBootBack},
			{ownErase, v1alpha1.StepLoadImage},
		} {
			for _, off := range []bool{false, true} {
				o := ownSetup{way: tc.way, typ: bothTypes[(i+j)%2], off: off}
				t.Run(how.name+", "+o.String()+", "+tc.at, func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, o)
					d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
					var hangs, noWay atomic.Bool
					d.through(func(way dialer) dialer {
						return func(ctx context.Context, network, addr string) (net.Conn, error) {
							switch {
							case noWay.Load():
								return nil, dialError(network, syscall.ENETUNREACH)
							case !hangs.Load() || len(d.restarted) > o.asked():
								return way(ctx, network, addr)
							case how.err != nil:
								return nil, dialError(network, how.err)
							}
							return dropped(), nil
						}
					})
					disks := d.srv.Disks()
					ask()
					reset := recordOf(d.run(tc.at)).ResetAt.Time
					hangs.Store(true)
					if tc.at != v1alpha1.StepBootBack {
						d.run(v1alpha1.StepBootBack)
					}
					for !off && d.clock.Now().Before(reset.Add(backLimit)) {
						d.clock.Add(d.once().RequeueAfter)
					}
					silent := how.err == syscall.EHOSTUNREACH
					if !silent || !off {
						// a look that finds no way there from here says nothing of it
						noWay.Store(true)
						d.clock.Add(d.once().RequeueAfter)
						noWay.Store(false)
					}
					if len(d.restarted) != o.asked() {
						t.Errorf("the provider was asked for %q too early", d.restarted)
					}
					silence := d.clock.Now()
					h := d.run("")
					took, want := d.clock.Now().Sub(reset), backLimit+3*time.Minute
					if silent {
						want += backLimit
						if waited := d.clock.Now().Sub(silence); waited < backLimit {
							t.Errorf("the provider was asked for %q after %s of silence", d.restarted, waited)
						}
						if d.robot != nil && slices.Contains(d.robot.Resets(d.server), "power_long") || slices.Contains(d.restarted, "poweroff: "+installtest.SystemRescue) {
							t.Errorf("the power was cut before the server was asked to shut down: %q", d.restarted)
						}
					}
					if took > want {
						t.Errorf("it took %s", took)
					}
					asked := o.asked() + 1
					if silent && !off && tc.way == ownAcquire {
						asked++
					}
					if op := h.Status.LastOperation; strings.Contains(op.Message, "look at it") || len(d.restarted) != asked {
						t.Errorf("ended %s: %s; the provider was asked for %q", op.State, op.Message, d.restarted)
					}
					d.expectOld(off, disks)
					d.expectNotHeld(h)
				})
			}
		}
	}
}

// TestRescueNoWay: the rescue system let meshi in, and then meshi has no way to
// the server for longer than backLimit. Nothing is asked of the provider
// meanwhile. Once the way is back, a server that was on before is reset back to
// its disks, and one that somebody restarted into its own system meanwhile is
// left alone.
func TestRescueNoWay(t *testing.T) {
	s := needSuite(t)
	for i, tc := range []struct {
		way ownWay
		at  string
	}{
		{ownAcquire, v1alpha1.StepBootBack},
		{ownErase, v1alpha1.StepLoadImage},
	} {
		for j, restarted := range []bool{false, true} {
			o := ownSetup{way: tc.way, typ: bothTypes[(i+j)%2], recorded: true}
			t.Run(fmt.Sprintf("%s, restarted meanwhile: %t", o, restarted), func(t *testing.T) {
				t.Parallel()
				d, ask := s.ownHost(t, o)
				d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
				var noWay atomic.Bool
				d.through(func(way dialer) dialer {
					return func(ctx context.Context, network, addr string) (net.Conn, error) {
						if noWay.Load() {
							return nil, dialError(network, syscall.ENETUNREACH)
						}
						return way(ctx, network, addr)
					}
				})
				disks := d.srv.Disks()
				ask()
				d.run(tc.at)
				if tc.at != v1alpha1.StepBootBack {
					d.withdraw()
					d.run(v1alpha1.StepBootBack)
				}
				noWay.Store(true)
				if restarted {
					d.srv.Reset()
				}
				for back := d.clock.Now().Add(backLimit + 5*time.Minute); d.clock.Now().Before(back); {
					next := d.once().RequeueAfter
					if next == 0 {
						t.Fatalf("it ended while meshi had no way there: %s", d.op().Message)
					}
					d.clock.Add(next)
				}
				if len(d.restarted) != o.asked() {
					t.Errorf("the provider was asked for %q while meshi had no way there", d.restarted)
				}
				noWay.Store(false)
				h, want := d.run(""), o.asked()+1
				if restarted {
					want--
				}
				if op := h.Status.LastOperation; strings.Contains(op.Message, "look at it") || len(d.restarted) != want {
					t.Errorf("ended %s: %s; the provider was asked for %q", op.State, op.Message, d.restarted)
				}
				d.expectOld(false, disks)
				d.expectNotHeld(h)
			})
		}
	}
}

// lastLook is what the first look at a server brings, and what the later ones do:
// an error of the dial, errDrops or errShows.
type lastLook struct {
	name        string
	first, then error
}

var (
	errDrops = errors.New("the server takes the connection, and shows no host key")
	errShows = errors.New("the server shows its host key")
)

// TestOwnSystemAfterRescue: the rescue system let meshi in and said that it runs
// from memory. Then the server restarts, and its own system runs from its disks:
// the jump into ump's rescue system ended that way, meshi was away, or the system
// went down below meshi's login there. The first look of the way back brings no
// host key, or none does. That says nothing of the rescue system: the server is
// not reset, and its power is not cut. One that was off is asked to shut down.
func TestOwnSystemAfterRescue(t *testing.T) {
	s := needSuite(t)
	const refused, silent = syscall.ECONNREFUSED, syscall.EHOSTUNREACH
	looks := []lastLook{
		{"refused once", refused, errShows}, {"silent once", silent, errShows}, {"dropped once", errDrops, errShows},
		{"always refused", refused, refused}, {"always dropped", errDrops, errDrops},
		{"silent once, then refused", silent, refused},
	}
	// The rescue system answered only just: a look sees that the server restarts,
	// as it answers nothing for a while first.
	const justNow = "it restarts right after meshi read the hardware"
	// restart has the server start its own system; from there on the looks count.
	for _, tc := range []struct {
		name string
		way  ownWay
		to   func(d *rescueHost, restart func())
	}{
		{"the jump ends in a restart", ownErase, func(d *rescueHost, restart func()) {
			d.run(v1alpha1.StepWaitImage)
			restart()
		}},
		{"the jump ends in a restart, and it is cancelled", ownErase, func(d *rescueHost, restart func()) {
			d.run(v1alpha1.StepWaitImage)
			restart()
			d.withdraw()
		}},
		{"meshi was away before the image was loaded", ownErase, func(d *rescueHost, restart func()) {
			d.run(v1alpha1.StepLoadImage)
			restart()
			d.clock.Add(20 * time.Minute)
			d.withdraw()
			d.restart()
		}},
		{"loading the image finds it", ownErase, func(d *rescueHost, restart func()) {
			d.run(v1alpha1.StepLoadImage)
			restart()
		}},
		{"collect finds it", ownAcquire, func(d *rescueHost, restart func()) {
			d.run(v1alpha1.StepCollect)
			restart()
		}},
		{"meshi was away at the way back", ownAcquire, func(d *rescueHost, restart func()) {
			d.run(v1alpha1.StepBootBack)
			restart()
			d.clock.Add(20 * time.Minute)
			d.restart()
		}},
		{justNow, ownAcquire, func(d *rescueHost, restart func()) {
			d.run(v1alpha1.StepBootBack)
			restart()
		}},
		{"it went down while meshi looked at the disks", ownAcquire, func(d *rescueHost, restart func()) {
			d.srv.Configure(func(o *installtest.Options) {
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					if c.Line == inspect.LookCommand {
						restart()
						return 1, true
					}
					return exec(c)
				}
			})
		}},
	} {
		for i, look := range looks {
			if tc.name == justNow && look.first != silent {
				continue
			}
			for _, off := range []bool{false, true} {
				o := ownSetup{way: tc.way, typ: bothTypes[i%2], off: off, recorded: true}
				t.Run(tc.name+", "+look.name+", "+o.String(), func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, o)
					d.srv.Configure(func(o *installtest.Options) {
						o.RescueDoesNotStart, o.BootTime = false, time.Millisecond
					})
					var end atomic.Value
					end.Store(lastLook{then: errShows})
					d.through(func(way dialer) dialer {
						return func(ctx context.Context, network, addr string) (net.Conn, error) {
							switch err := end.Load().(lastLook).then; err {
							case errShows:
								return way(ctx, network, addr)
							case errDrops:
								return dropped(), nil
							default:
								return nil, dialError(network, err)
							}
						}
					})
					disks := d.srv.Disks()
					ask()
					var effects atomic.Int32
					tc.to(d, func() {
						d.srv.PowerOff()
						d.srv.PowerOn()
						effects.Store(int32(len(d.srv.Effects())))
						d.expectServer(installtest.SystemRunning) // it refuses connections until then
					})
					if op := d.host().Status.LastOperation; op == nil || op.Step != v1alpha1.StepBootBack {
						d.run(v1alpha1.StepBootBack)
					}
					end.Store(lastLook{then: look.first})
					d.clock.Add(d.once().RequeueAfter)
					end.Store(look)
					h := d.run("")
					op := h.Status.LastOperation
					seen := slices.DeleteFunc(d.srv.Effects()[effects.Load():], func(e string) bool { return e == "disarm" })
					want := map[bool][]string{true: {"power-off"}}[off]
					if !slices.Equal(seen, want) {
						t.Errorf("the server saw %q, want %q; the provider was asked for %q", seen, want, d.restarted)
					}
					d.expectNoHardCut()
					d.expectOld(off, disks)
					d.expectNotHeld(h)
					if left := strings.Contains(op.Message, inAnotherSystem); left != (look.then != errShows && !off) || !strings.Contains(op.Message, "; cleanup: done") && op.State == v1alpha1.OperationFailed {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
				})
			}
		}
	}
}

// TestBackLate: a server answers nothing after the reset into the rescue system,
// or refuses connections, and the operation is cancelled. meshi's workers are
// busy with other hosts, so that each look comes later than it was asked for. One
// that answers nothing is reset back to its disks all the same, or shut down and
// started for an acquire-rescue, and one that refuses connections is left, within
// the time that a cleanup has.
func TestBackLate(t *testing.T) {
	s := needSuite(t)
	for _, late := range []time.Duration{time.Minute, 3 * time.Minute} {
		for i, way := range ownWays {
			for _, looks := range []error{syscall.EHOSTUNREACH, syscall.ECONNREFUSED} {
				o := ownSetup{way: way, typ: bothTypes[i%2], recorded: true}
				t.Run(o.String()+", late by "+late.String()+", "+looks.Error(), func(t *testing.T) {
					t.Parallel()
					d, ask := s.ownHost(t, o)
					d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
					d.through(func(way dialer) dialer {
						return func(ctx context.Context, network, addr string) (net.Conn, error) {
							if d.srv.Count("reset")+d.srv.Count("power-on") == 1 {
								return nil, dialError(network, looks)
							}
							return way(ctx, network, addr)
						}
					})
					disks := d.srv.Disks()
					ask()
					d.resetInto()
					d.withdraw()
					start := d.clock.Now()
					h := d.until("", func(*v1alpha1.MeshiHost) bool {
						d.awaitBoot()
						d.clock.Add(late)
						return false
					})
					took := d.clock.Now().Sub(start)
					d.expectNotHeld(h)
					if took >= CleanupTimeout {
						t.Errorf("it took %s", took)
					}
					if looks == syscall.ECONNREFUSED {
						d.expectFailed(h, inAnotherSystem)
						d.expectServer(installtest.SystemRescue)
						return
					}
					d.expectFailed(h, map[bool]string{true: leftText(leftUp)}[way == ownAcquire])
					d.expectOld(false, disks)
				})
			}
		}
	}
}

// TestFewConnections: a system that refuses the account's key counts the
// connections, and may take no more of them. Once meshi has seen its host keys,
// each try to log in takes one, and a look two: its host key, and the question
// what it runs from.
func TestFewConnections(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, ask := s.ownHost(t, ownSetup{way: ownAcquire, typ: typ, recorded: true})
			other := d.otherMachine()
			var dials atomic.Int32
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					if d.srv.Count("power-on") == 0 {
						return way(ctx, network, addr)
					}
					dials.Add(1)
					return other.Dial(ctx, network, addr)
				}
			})
			ask()
			d.resetInto()
			d.clock.Add(resetTakes)
			d.clock.Add(d.once().RequeueAfter)
			dials.Store(0)
			d.once()
			// ump's library tries once at the start, after each pause, and at the end
			tries := int32(rescueWaits.Rescue/(2*rescueWaits.Poll)) + 2
			if got := dials.Load(); got < 3 || got > tries+2 {
				t.Errorf("%d connections in one run of the step, want at most %d", got, tries+2)
			}
			d.clock.Add(rescueAnswers)
			d.run(v1alpha1.StepBootBack)
			dials.Store(0)
			d.once()
			if got := dials.Load(); got != 2 {
				t.Errorf("%d connections in one look of the cleanup, want 2", got)
			}
		})
	}
}

// TestInstallStranger: an install that erases is cancelled while ump's rescue
// system starts, and another system answers than the one that ran before, with a
// host key that nobody knows: somebody started the server from its disks. It
// refuses the account's key, which ump's rescue system was given, and later
// takes connections and shows no key: it is left as it runs, and the message
// says so. One of a server that was off is asked to shut down, and its power is
// not cut.
func TestInstallStranger(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, off := range []bool{false, true} {
			o := ownSetup{way: ownErase, typ: typ, off: off}
			t.Run(o.String(), func(t *testing.T) {
				t.Parallel()
				d, ask := s.ownHost(t, o)
				d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
				var started, drops atomic.Bool
				other := d.otherMachine()
				d.through(func(way dialer) dialer {
					return func(ctx context.Context, network, addr string) (net.Conn, error) {
						switch {
						case !started.Load():
							return way(ctx, network, addr)
						case drops.Load():
							return dropped(), nil
						}
						return other.Dial(ctx, network, addr)
					}
				})
				ask()
				d.run(v1alpha1.StepWaitImage)
				d.startFromDisks(installtest.SystemRunning)
				started.Store(true)
				d.withdraw()
				d.mu.Lock()
				d.restarted = nil
				d.mu.Unlock()
				d.until("boot-back", func(h *v1alpha1.MeshiHost) bool {
					op := h.Status.LastOperation
					return op.Cleanup != nil && op.Step == v1alpha1.StepBootBack
				})
				d.clock.Add(d.once().RequeueAfter)
				drops.Store(true)
				h := d.run("")
				d.expectNotHeld(h)
				if !off {
					d.expectFailed(h, inAnotherSystem)
					d.expectServer(installtest.SystemRunning)
					if len(d.restarted) > 0 {
						t.Errorf("the provider was asked for %q", d.restarted)
					}
					return
				}
				d.expectFailed(h, "")
				d.expectServer(installtest.SystemOff)
				// (Robot has one address for its power button and for the cut)
				if len(d.restarted) != 1 || typ == cloudType && d.restarted[0] != "shutdown: "+installtest.SystemRunning {
					t.Errorf("the provider was asked for %q", d.restarted)
				}
			})
		}
	}
}

// TestOwnSystemNotTold: as TestOwnSystemOldRecord, with a system that lets meshi
// in and does not say what it runs from: nothing is read there, and it is
// neither reset nor switched off.
func TestOwnSystemNotTold(t *testing.T) {
	s := needSuite(t)
	for _, off := range []bool{false, true} {
		o := ownSetup{way: ownAcquire, typ: cloudType, off: off}
		t.Run(o.String(), func(t *testing.T) {
			t.Parallel()
			d, ask := s.ownHost(t, o)
			var read atomic.Int32
			d.srv.Configure(func(o *installtest.Options) {
				o.RescueDoesNotStart = false
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					switch {
					case c.System != installtest.SystemRunning:
						return exec(c)
					case c.Line == inspect.AcquireCommand:
						read.Add(1)
						_, _ = io.Copy(io.Discard, c.Stdin)
						_, _ = io.WriteString(c.Stdout, inspecttest.AcquireCloudVM)
						return 0, true
					}
					return 1, true
				}
			})
			ask()
			d.run(v1alpha1.StepCollect)
			d.startFromDisks(installtest.SystemRunning)
			d.ownRecord()
			d.mu.Lock()
			d.restarted = nil
			d.mu.Unlock()
			h := d.run("")
			if op := h.Status.LastOperation; !strings.HasPrefix(op.Message, "collect of acquire-rescue failed: "+errNotTold.Error()+"; cleanup: done") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectFailed(h, map[bool]string{false: inAnotherSystem, true: mayRun}[off])
			d.expectServer(installtest.SystemRunning)
			if read.Load() > 0 || len(d.restarted) > 0 {
				t.Errorf("read %d times; the provider was asked for %q", read.Load(), d.restarted)
			}
		})
	}
}

// TestRescueBackNotTaken: an operation is cancelled before the rescue system let
// meshi in, and the server does not leave it for its disks. Where the provider
// reported its host keys, it is the rescue system for sure, and is reset again
// after a while. Else a reset that the provider took is the only one, and the
// message says that somebody has to look at the server. So it does where the
// account has another key by then, so that nobody can ask what runs there.
func TestRescueBackNotTaken(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		typ  v1alpha1.ProviderType
		// changed: the account has another key.
		changed bool
		asked   int
	}{
		{"the provider reported its host keys", robotType, false, 4},
		{"the provider reported no host key", cloudType, false, 3},
		{"another key", cloudType, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := s.ownHost(t, ownSetup{way: ownAcquire, typ: tc.typ})
			d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
			disks := d.srv.Disks()
			d.stopEffect, d.atEffect = "power-on 1", d.withdraw
			d.request(false)
			d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
			d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
			if tc.changed {
				d.setKey(d.key.Namespace, false)
			}
			start := d.clock.Now()
			if tc.typ == robotType {
				d.until("the reset back", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("reset") > 0 })
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
			}
			h := d.run("")
			if took := d.clock.Now().Sub(start); took < backLimit || took > backLimit+2*time.Minute {
				t.Errorf("the cleanup took %s", took)
			}
			if tc.typ == robotType {
				d.expectFailed(h, "")
				d.expectOld(false, disks)
			} else {
				d.expectFailed(h, inAnotherSystem)
				d.expectServer(installtest.SystemRescue)
			}
			if len(d.restarted) != tc.asked {
				t.Errorf("the provider was asked for %q", d.restarted)
			}
		})
	}
}
