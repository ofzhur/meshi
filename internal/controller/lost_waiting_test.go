// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The tests of a server that waits in the rescue system while the database loses its
// last changes: what the host says of it then, above all that nothing ran from its
// disks, and that nobody finds it read-only, restarted or moved who did not ask for
// that.

// lead has another meshi take the lead of a database that lost nothing.
func (d *rescueHost) lead() {
	d.t.Helper()
	lead := &fakeLead{since: d.clock.Now()}
	d.options = func(o *Options) { o.Lead = lead }
	d.restart()
}

// loseNow is lose, with nothing written since the states began.
func (d *rescueHost) loseNow() {
	d.t.Helper()
	d.lose(d.keepStates(), 0)
}

// askedNow has the request that waits on the host be one of now, after the loss: the
// helpers that ask go by the real clock, which is behind the test's.
func (d *rescueHost) askedNow() {
	d.t.Helper()
	req, err := v1alpha1.ParseOperationRequest(d.host().Annotations[v1alpha1.AnnotationOperation])
	if err != nil {
		d.t.Fatal(err)
	}
	req.RequestedAt = d.clock.Now()
	d.annotate(req.String())
}

// expectSaysNothing checks that the host does not say that the server waits in the
// rescue system, nor that nothing ran from its disks.
func (d *rescueHost) expectSaysNothing(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	if w := h.Status.Waiting; v1alpha1.WaitsInRescue(h) || v1alpha1.KeepsThere(h) || w.State != v1alpha1.WaitingNotThere || w.Clean != nil {
		d.t.Errorf("the host says %+v", w)
	}
}

// lateEntry keeps ump's entry script, which goes out to the rescue system that the
// server waits in, from running, as one that still downloads: run starts it, by a
// connection of nobody's.
func (d *rescueHost) lateEntry() (run func()) {
	d.t.Helper()
	var mu sync.Mutex
	var line string
	var script []byte
	late := true
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			mu.Lock()
			defer mu.Unlock()
			if late && strings.Contains(c.Line, "kexec-into-rescue.sh") {
				line = c.Line
				script, _ = io.ReadAll(c.Stdin)
				return -1, true
			}
			return exec(c)
		}
	})
	return func() {
		d.t.Helper()
		mu.Lock()
		late = false
		mu.Unlock()
		if line == "" {
			d.t.Fatal("no entry script went out")
		}
		signer, err := ssh.ParsePrivateKey([]byte(d.private))
		if err != nil {
			d.t.Fatal(err)
		}
		conn, err := d.srv.Dial(context.Background(), "tcp", d.address+":22")
		if err != nil {
			d.t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		c, chans, reqs, err := ssh.NewClientConn(conn, d.address+":22", &ssh.ClientConfig{
			User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, Timeout: waitTimeout,
			HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
				if !slices.ContainsFunc(d.srv.HostKeys(installtest.SystemRescue), func(k ssh.PublicKey) bool { return sameKey(k, key) }) {
					return errOtherKey
				}
				return nil
			},
		})
		if err != nil {
			d.t.Fatal(err)
		}
		session, err := ssh.NewClient(c, chans, reqs).NewSession()
		if err != nil {
			d.t.Fatal(err)
		}
		d.srv.Record(install.Checkpoint{Step: install.StepLoadImage, Started: true}) // (as was recorded, and lost)
		session.Stdin = bytes.NewReader(script)
		_ = session.Run(line) // (it ends with the system that it leaves)
		d.awaitShutdown()
		d.awaitBoot()
		d.expectServer(installtest.SystemImage)
	}
}

// TestLostJumpLate: the database loses the last records of an install that keeps the
// data on a server that waits, while ump's entry script still downloads there. Nobody
// says that the server waits on until that had its time. Where it jumps, the host
// says which system runs, and stays held, whether its record knows of the jump or
// not.
func TestLostJumpLate(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, back := range []int{1, 0} { // states of the end that are left, or none
			for _, jumps := range []time.Duration{0, resetTakes, backLimit - time.Minute} {
				t.Run(fmt.Sprintf("%s, a record is left %v, it jumps after %s", typ, back == 1, jumps), func(t *testing.T) {
					t.Parallel()
					d, decision, before := s.keepWaiting(t, typ)
					run := d.lateEntry()
					req := d.install(decision)
					states := d.keepStates()
					d.until("the jump", func(h *v1alpha1.MeshiHost) bool {
						cp := recordOf(h).Rescue
						return cp != nil && cp.Step == install.StepLoadImage && cp.Started
					})
					d.lose(states, back*(len(states.hosts)-1))
					lost := d.clock.Now()
					d.until("the time to jump", func(h *v1alpha1.MeshiHost) bool {
						d.expectSaysNothing(h)
						return d.clock.Now().Sub(lost) >= jumps
					})
					run()
					h := d.run("")
					op, w := h.Status.LastOperation, h.Status.Waiting
					if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "until then the host stays held") || !holdsFor(h, req.ID) || !v1alpha1.HalfWritten(h) {
						t.Errorf("ended %s: %s; the hold is %+v", op.State, op.Message, h.Spec.Hold)
					}
					if d.expectSaysNothing(h); w.Runs != v1alpha1.WaitingRunsRescue || w.ReadyAt != nil {
						t.Errorf("the host says %+v", w)
					}
					d.expectTruth(h)
					d.expectServer(installtest.SystemImage)
					d.expectDataKept(before)
					if sent := d.sent(0); len(sent) > 0 || len(d.srv.Entries()) != 1 {
						t.Errorf("the provider was asked for %q, and ump's entry script ran %d times", sent, len(d.srv.Entries()))
					}
				})
			}
		}
	}
}

// TestLostRelease: the disks that a lost install made read-only in the rescue system
// that the server waits in are given back there: again and again where that fails, and
// where it does not succeed the message says how they are.
func TestLostRelease(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, fails := range []int{3, 1 << 10} {
			t.Run(fmt.Sprintf("%s, it fails %d times", typ, fails), func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				was := d.host().Status.Waiting
				d.install(decision)
				states := d.keepStates()
				d.stopsAtJump()
				if !d.holds() {
					t.Fatal("the disks are not held as the server is to jump")
				}
				var mu sync.Mutex
				tries := 0
				d.srv.Configure(func(o *installtest.Options) {
					exec := o.Exec
					o.Exec = func(c *installtest.Command) (int, bool) {
						mu.Lock()
						defer mu.Unlock()
						if c.Line == inspect.ReleaseDisksCommand {
							if tries++; tries <= fails {
								return 1, true
							}
						}
						return exec(c)
					}
				})
				d.lose(states, len(states.hosts)-1)
				lost := d.clock.Now()
				h := d.run("")
				took := d.clock.Now().Sub(lost)
				d.expectWaitsOn(h, was)
				d.expectNotHeld(h)
				d.expectDataKept(before)
				const there = "; the server still waits in the rescue system, and nothing was written to its disks"
				const stay = "; they may be read-only there until it restarts"
				switch m := h.Status.LastOperation.Message; {
				case fails > 3 && (!strings.HasSuffix(m, there+stay) || !d.holds() || took < lostWatch(true) || took > lostWatch(true)+2*time.Minute):
					t.Errorf("after %s and %d tries: %s; the disks are held: %v", took, tries, m, d.holds())
				case fails == 3 && (!strings.HasSuffix(m, there) || d.holds() || took < backLimit || took > lostWatch(true)):
					t.Errorf("after %s and %d tries: %s; the disks are held: %v", took, tries, m, d.holds())
				}
				if len(d.sent(0)) > 0 {
					t.Errorf("the provider was asked for %q", d.sent(0))
				}
			})
		}
	}
}

// TestLostRequestReleases: the request of such an install went with the last changes,
// and nothing speaks of it any more. The new leader's first look at the server gives
// the disks back, once, and not while something else is asked for; that of the one after
// another loss does so again. Without a loss it does not touch them.
func TestLostRequestReleases(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name         string
		loses, asked bool
	}{{"nothing is lost", false, false}, {"the request is lost", true, false}, {"it is asked for again", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision, _ := s.keepWaiting(t, robotType)
			was, states := d.host().Status.Waiting, d.keepStates()
			d.install(decision)
			d.stopsAtJump()
			if d.lose(states, 0); !tc.loses {
				d.lead()
			}
			l, releases := d.loop(), func() int {
				return len(slices.DeleteFunc(slices.Clone(d.useCalls), func(c string) bool { return c != inspect.ReleaseDisksCommand }))
			}
			if op := d.host().Status.LastOperation; op == nil || op.Action != v1alpha1.ActionAcquireRescue || !d.holds() {
				t.Fatalf("after the loss the operation is %+v, the disks are held: %v", op, d.holds())
			}
			if tc.asked {
				// (between the loop's list and its look)
				ctx, acct := context.Background(), &v1alpha1.MeshiAccount{}
				if err := s.c.Get(ctx, types.NamespacedName{Namespace: d.key.Namespace, Name: "rescue"}, acct); err != nil {
					t.Fatal(err)
				}
				look := l.r.lookAt(ctx, d.host(), acct, true)
				defer look.close()
				l.turns = map[types.NamespacedName]*waitingTurn{d.key: {}}
				d.keepAgain(decision)
				if l.freeDisks(ctx, d.key, look); !d.holds() || releases() != 0 {
					t.Errorf("the disks of an install that is asked for were released %d times", releases())
				}
				d.removeRequest()
				if l.freeDisks(ctx, d.key, look); d.holds() || releases() != 1 {
					t.Errorf("once nothing is asked for the disks were released %d times, and are held: %v", releases(), d.holds())
				}
				return
			}
			want := map[bool]int{true: 1}[tc.loses]
			for i := range 3 {
				if n := l.due(t); n != 1 {
					t.Fatalf("the loop looked %d times", n)
				}
				if releases() != want || d.holds() == tc.loses {
					t.Errorf("after look %d the disks were released %d times, and are held: %v", i+1, releases(), d.holds())
				}
				d.clock.Add(waitingEvery)
			}
			d.expectWaitsOn(d.host(), was)
			if !tc.loses {
				return
			}
			// the next one that is lost so, in another loss, holds them again
			again, before := d.keepStates(), releases()
			d.stopped = false
			d.keepAgain(decision)
			d.askedNow()
			d.stopsAtJump()
			if d.lose(again, 0); !d.holds() {
				t.Fatal("the disks are not held as the server is to jump again")
			}
			if l = d.loop(); l.due(t) != 1 || releases() != before+1 || d.holds() {
				t.Errorf("after another loss the disks were released %d times, and are held: %v", releases()-before, d.holds())
			}
			d.expectWaitsOn(d.host(), was)
		})
	}
}

// TestLostInstallGoesOn: the database loses the end of an install that keeps the data
// on a server that waited, after the installer began to write. The next one with the
// same decision goes on in ump's rescue system, where what the installer saved of the
// old system lies: nothing starts the server. An installer that went on meanwhile, and
// was done, does not run again.
func TestLostInstallGoesOn(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, stop := range []string{"as the installer starts", "the end"} {
			t.Run(string(typ)+", "+stop, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				want := []string{"reboot"}
				if stop == "the end" {
					want = []string{"install", "reboot"}
					installerEnds(installtest.Fail)(d)
				}
				d.install(decision)
				states := d.keepStates()
				if stop == "the end" {
					d.run("")
				} else {
					d.stopEffect = "install 1"
					d.untilStopped()
				}
				at := len(states.hosts) - 1
				for ended(states.hosts[at], states.hosts[at].Status.LastOperation.ID) || states.hosts[at].Status.LastOperation.Cleanup != nil {
					at--
				}
				d.lose(states, at)
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "until then the host stays held") || !v1alpha1.HalfWritten(h) {
					t.Fatalf("ended %s: %s; the hold is %+v", op.State, op.Message, h.Spec.Hold)
				}
				d.expectTruth(h)
				if w := h.Status.Waiting; w.Runs != "" || !strings.HasSuffix(w.Message, ": its disks may be half-written") {
					t.Errorf("the host says %+v", w)
				}
				installerEnds(installtest.Succeed)(d)
				effects := d.srv.Effects()
				d.clock.Add(time.Minute)
				req := d.keepAgain(decision)
				d.askedNow()
				h = d.run("")
				d.expectKeptData(h, req, before)
				if got := d.srv.Effects()[len(effects):]; !slices.Equal(got, want) {
					t.Errorf("the server saw %q, want %q", got, want)
				}
			})
		}
	}
}

// TestLostWrittenForgotten: the database loses that the installer of an install that
// keeps the data was to begin, also what it was to write to, and it wrote. The host
// counts as one with half-written disks all the same: the next install does not start
// the server from them, whatever becomes of it. Where a record is left that says what
// the disks were, the next one with the same decision keeps the data; where none is, it
// finds that they changed, and writes nothing.
func TestLostWrittenForgotten(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, checked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the record has the disks %v", typ, checked), func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				installerEnds(installtest.Fail)(d)
				d.install(decision)
				states, at := d.keepStates(), 0
				d.run("")
				if checked {
					at = slices.IndexFunc(states.hosts, func(h *v1alpha1.MeshiHost) bool {
						cp := recordOf(h).Rescue
						return cp != nil && cp.Disks != nil
					})
				}
				if states.disks[at].Status.Written != nil {
					t.Fatalf("written is %+v", states.disks[at].Status.Written)
				}
				d.lose(states, at)
				h := d.run("")
				if kept := d.s.hostDisks(t, d.key); (kept.Status.Written != nil) != checked || !v1alpha1.HalfWritten(h) {
					t.Fatalf("written is %+v, the hold %+v", kept.Status.Written, h.Spec.Hold)
				}
				if !h.Status.Disks.Gate {
					t.Error("a release would have the server free for others, with its data")
				}
				installerEnds(installtest.Succeed)(d)
				next := func() v1alpha1.OperationRequest {
					t.Helper()
					d.srv.PowerOff()
					d.clock.Add(time.Minute)
					req := d.keepAgain(decision)
					d.askedNow()
					return req
				}
				next()
				if op := d.run("").Status.LastOperation; !strings.Contains(op.Message, "It is off, and the rescue system went with its power: install again") {
					t.Errorf("off: ended %s: %s", op.State, op.Message)
				}
				next()
				d.run(v1alpha1.StepCheckDisks)
				if checked {
					d.removeRequest()
				}
				h = d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "half-written") || !v1alpha1.HalfWritten(h) ||
					!checked && !strings.Contains(op.Message, "Nothing was written. ") {
					t.Errorf("ended %s: %s; the hold is %+v", op.State, op.Message, h.Spec.Hold)
				}
				if ran := d.srv.System(); onDisks(ran) || slices.Contains(d.restarted, "reset: "+installtest.SystemRunning) {
					t.Errorf("the server runs %s; it was asked %q", ran, d.restarted)
				}
				d.expectDataKept(before)
				if !checked {
					return
				}
				req := next()
				if h = d.run(""); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
					t.Fatalf("the last install ended %s: %s", h.Status.LastOperation.State, h.Status.LastOperation.Message)
				}
				d.expectInstalled(h, req)
				d.expectDataKept(before)
			})
		}
	}
}

// TestLostPowerOfWaiting: a power action on a server that waits in the rescue system,
// when the database lost what became of it. Whether it reached the provider or not,
// the host does not say any more that the server waits, nor that nothing ran from its
// disks, and meshi moves the server back only once somebody has looked. A server that
// answers in the rescue system is on, and switching it on did nothing.
func TestLostPowerOfWaiting(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, action := range []string{v1alpha1.ActionReset, v1alpha1.ActionReboot, v1alpha1.ActionPowerOff, v1alpha1.ActionPowerOffHard, v1alpha1.ActionPowerOn} {
			for _, carried := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, carried out %v", typ, action, carried), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ, account: waitThere})
					l := d.seenThere()
					was, effects := d.host().Status.Waiting, d.srv.Effects()
					req := d.ask(action, nil)
					states := d.keepStates()
					if carried {
						d.run("")
						d.awaitShutdown()
						d.awaitBoot()
						effects = d.srv.Effects()
					}
					n := len(d.sent(0))
					d.lose(states, 0)
					h := d.run("")
					if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, " may have reached the provider before that: check the server and ask again if it is still needed") {
						t.Fatalf("the operation: %+v", op)
					}
					if got := d.srv.Effects(); !slices.Equal(got, effects) || len(d.sent(n)) > 0 {
						t.Errorf("the server saw %q, and the provider was asked for %q", got[len(effects):], d.sent(n))
					}
					if action == v1alpha1.ActionPowerOn {
						d.expectWaitsOn(h, was)
						return
					}
					if d.expectSaysNothing(h); h.Status.Waiting.By != "admin" || !strings.Contains(h.Status.Waiting.Message, ", and nothing says that this went through: check again whether it still waits") {
						t.Errorf("the host says %+v", h.Status.Waiting)
					}
					d.expectTruth(h)
					l = d.loop()
					for range 3 {
						l.due(t)
						d.clock.Add(waitingEvery)
					}
					if h := d.host(); v1alpha1.OperationActive(h) || v1alpha1.WaitsInRescue(h) {
						t.Errorf("the operation is %+v, the host says %+v", h.Status.LastOperation, h.Status.Waiting)
					}
				})
			}
		}
	}
}

// TestLostSilent: a server that waited in the rescue system answers nothing for as long
// as meshi looks after a loss, so that nobody knows what it runs, and the host says so.
// Where it answers there again, one look has it wait as before. But nobody promises any
// more that nothing ran from its disks.
func TestLostSilent(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, action := range []string{v1alpha1.ActionAcquireRescue, v1alpha1.ActionInstall} {
			t.Run(string(typ)+", "+action, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				was, effects, silent := d.host().Status.Waiting, d.srv.Effects(), d.silence()
				if action == v1alpha1.ActionInstall {
					d.install(decision)
				} else {
					d.move(v1alpha1.ThenWait)
				}
				silent.Store(true)
				d.lose(d.keepStates(), 0)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.Action != action || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "answers nothing") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if d.expectSaysNothing(h); w.Runs != v1alpha1.WaitingRunsUnknown || w.HostKey != was.HostKey || !w.ReadyAt.Equal(was.ReadyAt) {
					t.Errorf("the host says %+v, before %+v", w, was)
				}
				silent.Store(false)
				d.ask(v1alpha1.ActionInspect, nil)
				d.askedNow()
				h = d.run("")
				if w := h.Status.Waiting; w.State != v1alpha1.WaitingReady || w.HostKey != was.HostKey || w.Clean != nil || v1alpha1.KeepsThere(h) {
					t.Errorf("after a look the host says %+v; %s", w, h.Status.LastOperation.Message)
				}
				if got := d.srv.Effects(); !slices.Equal(got, effects) {
					t.Errorf("the server saw %q, before %q", got, effects)
				}
				d.expectServer(installtest.SystemRescue)
				d.expectDataKept(before)
			})
		}
	}
}

// TestLostReturn: the database loses that a move back began which meshi had asked for
// by itself. It counts as one of the three within 24 hours, and none begins after it
// for that long, as others may be lost, or that somebody took the server. A server
// that somebody switched off since stays off.
func TestLostReturn(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, stop := range []string{"it was only asked for", "arm", "shutdown", "off", "reset"} {
			t.Run(string(typ)+", "+stop, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ, account: waitThere})
				d.waiting()
				states := d.keepStates()
				h, req := d.findsRestart(d.sees())
				d.expectReturn(h, req)
				asked := len(states.hosts) - 1
				switch stop {
				case "off":
					d.srv.PowerOff()
				case "arm":
					d.stopEffect = "arm 2"
					d.untilStopped()
				case "shutdown":
					d.stopRecord = func(cp *rescueAcquisition) bool { return cp.pressed() && cp.Shut.Accepted }
					d.untilStopped()
				case "reset":
					d.stopEffect = "reset 2 or power-on 2" // (it was moved there before, and restarted)
					d.untilStopped()
				}
				d.awaitShutdown()
				d.awaitBoot()
				ran, n := d.srv.System(), len(d.sent(0))
				if states.hosts[asked].Annotations[v1alpha1.AnnotationOperation] == "" {
					t.Fatalf("the state has no request: %+v", states.hosts[asked].Status.LastOperation)
				}
				d.lose(states, asked)
				h = d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				t.Logf("it ran %s, and runs %s: %s; %+v; sent %q", ran, d.srv.System(), op.Message, w, d.sent(n))
				if op.ID != req.ID || op.State != v1alpha1.OperationFailed || len(w.Returns) != 1 {
					t.Errorf("ended %s: %s; the moves back are %+v", op.State, op.Message, w.Returns)
				}
				d.expectSaysNothing(h)
				if sent := d.sent(n); len(sent) > 0 {
					t.Errorf("of a server that was %s the provider was asked for %q", ran, sent)
				}
				d.expectArmTold(&rescueRecord{}, false, op.Message)
			})
		}
	}
}

// TestLostReturnReplaced: the database loses that a move back of meshi's own began,
// which it had said to wait, and a person who sees it wait asks for something else in its
// place. The move ends first, with what it did to the server, and then the other one
// runs.
func TestLostReturnReplaced(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ, account: waitThere})
			d.waiting()
			states := d.keepStates()
			h, req := d.findsRestart(d.sees())
			d.expectReturn(h, req)
			asked := len(states.hosts) - 1
			states.pendingAt(asked, req)
			d.stopRecord = func(cp *rescueAcquisition) bool { return cp.pressed() && cp.Shut.Accepted }
			d.untilStopped()
			d.awaitShutdown()
			n := len(d.sent(0))
			d.lose(states, asked)
			hold := d.ask(v1alpha1.ActionHold, nil)
			d.askedNow()
			h = d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "; cleanup: done; the server is off, and meshi did not start it") || len(w.Returns) != 1 || !w.WentOff {
				t.Errorf("%s ended %s: %s; the host says %+v", op.Action, op.State, op.Message, w)
			}
			h = d.run("")
			if op := h.Status.LastOperation; op.ID != hold.ID || op.State != v1alpha1.OperationSucceeded || !v1alpha1.IsHeld(h) || h.Status.Power != v1alpha1.PowerOff {
				t.Errorf("%s ended %s: %s; the hold is %+v, the power is %s", op.Action, op.State, op.Message, h.Spec.Hold, h.Status.Power)
			}
			if sent := d.sent(n); len(sent) > 0 {
				t.Errorf("the provider was asked for %q", sent)
			}
		})
	}
}

// TestLostNoReturns: once the database lost its last changes, meshi moves no server
// back for 24 hours, also one that it has seen wait since, and says why. A person may
// have it moved at any time.
func TestLostNoReturns(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
	d.seenThere()
	d.loseNow()
	lost := d.r.Options.Lead.LostAt()
	l := d.sees()
	effects := d.srv.Effects()
	if _, req := d.findsRestart(l); req != nil {
		t.Fatalf("meshi asked for %+v", req)
	}
	d.expectStays(append(effects, "reset"), "; meshi does not move it back: "+lostText(lost, d.clock.Now())+", and with them perhaps what somebody decided about this server")
	d.move(v1alpha1.ThenWait)
	d.askedNow()
	if h := d.run(""); !v1alpha1.WaitsInRescue(h) {
		t.Fatalf("moved there by a person: %s; %+v", h.Status.LastOperation.Message, h.Status.Waiting)
	}
	l = d.sees()
	if _, req := d.findsRestart(l); req != nil {
		t.Fatalf("meshi asked for %+v", req)
	}
	d.move(v1alpha1.ThenWait)
	d.askedNow()
	d.run("")
	d.clock.Add(v1alpha1.ReturnsWithin + time.Minute)
	l = d.sees()
	d.expectReturn(d.findsRestart(l))
}

// TestLostReturnInLine: a move back waits for its turn, and another meshi takes the
// lead. It has not seen the server wait, and what the database lost may be that
// somebody took it: the move ends, before anything was touched, and the host says why.
func TestLostReturnInLine(t *testing.T) {
	s := needSuite(t)
	for _, loses := range []bool{false, true} {
		t.Run(fmt.Sprintf("the database lost changes %v", loses), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType, account: waitThere})
			l := d.seenThere()
			others := d.others(3)
			h, req := d.findsRestart(l)
			d.expectReturn(h, req)
			d.once()
			if op := d.host().Status.LastOperation; op.State != v1alpha1.OperationPending {
				t.Fatalf("the operation: %+v", op)
			}
			d.lead()
			if loses {
				d.loseNow()
			}
			d.ended(others[0])
			h = d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			d.expectSwitched()
			d.expectServer(installtest.SystemRunning)
			switch {
			case op.ID != req.ID || op.State != v1alpha1.OperationFailed:
				t.Errorf("ended %s: %s", op.State, op.Message)
			case !loses && (w.Message != ownRunsText+notBackText+"meshi has not seen it wait there since it started, and it may be in use again" || len(w.Returns) != 0):
				t.Errorf("the host says %+v", w)
			case loses && (!strings.Contains(op.Message, "interrupted: the database lost its last changes at ") || len(w.Returns) != 1):
				t.Errorf("ended: %s; the host says %+v", op.Message, w)
			}
			d.expectSaysNothing(h)
		})
	}
}

// TestLostLook: the loop had written that a server which waited runs its own system
// again, and the database lost that: the host says once more that it waits, and that
// nothing ran from its disks. The first look of the next leader corrects that. An
// install that keeps the data and is asked for before that goes by what the server
// shows, and shuts that system down.
func TestLostLook(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, looks := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the look comes first %v", typ, looks), func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				states := d.keepStates()
				l := d.loop()
				l.due(t)
				d.findsRestart(l)
				if h := d.host(); v1alpha1.WaitsInRescue(h) {
					t.Fatalf("before the loss the host says %+v", h.Status.Waiting)
				}
				at := len(states.hosts) - 1
				for !v1alpha1.WaitsInRescue(states.hosts[at]) {
					at--
				}
				d.lose(states, at)
				if h := d.host(); !v1alpha1.KeepsThere(h) {
					t.Fatalf("after the loss the host says %+v", h.Status.Waiting)
				}
				if looks {
					if n := d.loop().due(t); n != 1 {
						t.Fatalf("the loop looked %d times", n)
					}
					d.expectSaysNothing(d.host())
				}
				d.shutsDownToKeep(decision, func() *v1alpha1.MeshiHost {
					d.askedNow()
					return d.run("")
				})
				d.expectDataKept(before)
			})
		}
	}
}
