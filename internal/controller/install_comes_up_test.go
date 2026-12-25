// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of an install on a server that was left in the rescue system, where
// another system comes up, or that one again, before the install restarts it; and
// of what the host says after an install that jumped, or seemed to.

// reinstalled is what somebody does at the provider who installs another system
// on the server: the disks are the same ones, and the system shows host keys that
// nobody saw.
func (d *rescueHost) reinstalled() {
	d.t.Helper()
	disks := d.srv.Disks()
	d.rebuild()
	if err := d.srv.SetDisks(disks); err != nil {
		d.t.Fatal(err)
	}
	d.srv.Configure(func(o *installtest.Options) { o.ImageVersion, o.RunTime = DefaultRescueVersion, 50*time.Millisecond })
}

// takesNoSSH are the ways in which a system takes no SSH connection at the port
// where the rescue system would.
var takesNoSSH = map[string]func(*rescueHost){
	"refuses connections": func(d *rescueHost) {
		d.srv.Configure(func(o *installtest.Options) { o.RunningPort = 2222 })
	},
	"shows no host key": func(d *rescueHost) {
		srv := d.srv
		d.through(func(way dialer) dialer {
			return func(ctx context.Context, network, addr string) (net.Conn, error) {
				if srv.System() != installtest.SystemRunning {
					conn, err := way(ctx, network, addr)
					if err != nil || srv.System() != installtest.SystemRunning {
						return conn, err
					}
					_ = conn.Close() // it started since the question
				}
				here, there := net.Pipe()
				go func() {
					_, _ = there.Read(make([]byte, 1)) // (the client's first word)
					_ = there.Close()
				}()
				return here, nil
			}
		})
	},
}

// Why an install ends on a server whose system nobody knows.
const (
	strangerEnd = "Nothing was written and node-1 was not restarted. It is not in the rescue system any more: " + strangerText + ". Look at it, then install again"
	closedEnd   = "Nothing was written and node-1 was not restarted. The rescue system does not answer: a system runs there that takes no SSH connection, and nobody knows which. Look at it, then install again"
)

// expectLeftAlone checks that the install ended because of a system that nobody
// knows, which saw nothing of it, that nothing is armed and the host not held,
// and that the host says what runs there.
func (d *rescueHost) expectLeftAlone(h *v1alpha1.MeshiHost, end, said string, runs v1alpha1.WaitingRuns) {
	d.t.Helper()
	op, w := h.Status.LastOperation, h.Status.Waiting
	if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, end) || strings.Contains(op.Message, "stays in the rescue system") {
		d.t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	if w.State != v1alpha1.WaitingNotThere || w.Message != said || w.Runs != runs || w.By != "" {
		d.t.Errorf("the host says %+v", w)
	}
	if got := d.srv.Effects(); len(got) != 0 {
		d.t.Errorf("a system that nobody knows saw %q", got)
	}
	d.expectNotHeld(h)
	d.expectServer(installtest.SystemRunning)
}

// TestInstallStrangerComesUp: nothing answered in the rescue system for 2
// minutes, so that the install is to restart the server, and before it does a
// system comes up that nobody knows. The install ends at that step, also where the
// rescue system is armed already, which is disarmed then, and where meshi stops as
// it writes that down. One that takes no SSH connection is looked at for as long as
// in the check. Somebody who asks again knows, and the server is restarted then.
func TestInstallStrangerComesUp(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		// to brings the install to where the system comes up, and armed says that
		// the provider was asked to arm the rescue system by then.
		to    func(*rescueHost)
		armed bool
		// closed: that system takes no SSH connection.
		closed bool
	}{
		"before the look":       {to: func(d *rescueHost) { d.run(v1alpha1.StepLook) }},
		"before the arm":        {to: func(d *rescueHost) { d.run(v1alpha1.StepEnterProviderRescue) }},
		"as the arm goes out":   {to: stoppedAt(install.PhaseArm, true), armed: true},
		"after the arm":         {to: stoppedAt(install.PhaseReset, false), armed: true},
		"before the look, port": {to: func(d *rescueHost) { d.run(v1alpha1.StepLook) }, closed: true},
		"before the arm, port":  {to: func(d *rescueHost) { d.run(v1alpha1.StepEnterProviderRescue) }, closed: true},
		"after the arm, port":   {to: stoppedAt(install.PhaseReset, false), armed: true, closed: true},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				run := func(t *testing.T, stop int) *rescueHost {
					t.Helper()
					d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
					d.srv.Cut(24 * time.Hour)
					d.install(decision)
					tc.to(d)
					d.reinstalled()
					if tc.closed {
						takesNoSSH["refuses connections"](d)
					}
					before, came := d.writes, d.clock.Now()
					if d.stopped, d.stopRecord = false, nil; stop > 0 {
						d.stopWrite = before + stop
					}
					h := d.run("")
					d.writes -= before
					end, said, runs := strangerEnd, strangerText, v1alpha1.WaitingRuns("")
					if tc.closed {
						end, said, runs = closedEnd, closedText, v1alpha1.WaitingRunsUnknown
						if took := d.clock.Now().Sub(came); !tc.armed && took < thereSilent {
							t.Errorf("it ended after %s", took)
						}
					}
					d.expectLeftAlone(h, end, said, runs)
					if got := d.changes(); !tc.armed && len(got) != 0 || slices.ContainsFunc(got, func(ask string) bool { return strings.Contains(ask, "/reset") }) {
						t.Errorf("the ISP was asked %q", got)
					}
					return d
				}
				d := run(t, 0)
				for n := 1; n <= d.writes; n++ {
					t.Run(fmt.Sprintf("meshi stops after write %d", n), func(t *testing.T) {
						t.Parallel()
						if again := run(t, n); !again.stopped && n <= again.writes {
							t.Error("meshi did not stop")
						}
					})
				}
				d.clock.Add(time.Minute)
				d.installAgain()
				d.expectNewSystem(d.run(""), nil, afresh...)
			})
		}
	}
}

// TestInstallStrangerDisarms: the provider had armed the rescue system when meshi
// stopped, and a system comes up that nobody knows. The install ends, and the
// rescue system is disarmed: that system's next restart would start it.
func TestInstallStrangerDisarms(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		to     func(*rescueHost)
		closed bool
	}{
		"as the arm goes out": {to: stoppedAt(install.PhaseArm, true)},
		"after the arm":       {to: stoppedAt(install.PhaseReset, false)},
		"after the arm, port": {to: stoppedAt(install.PhaseReset, false), closed: true},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				d.srv.Cut(24 * time.Hour)
				d.install(decision)
				tc.to(d)
				d.reinstalled()
				// (what the provider armed holds for the server, whatever runs on it)
				d.srv.Record(install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseArm, Started: true, Rescue: &install.Rescue{Armed: true}})
				if _, err := d.srv.Arm(nil); err != nil {
					t.Fatal(err)
				}
				if tc.closed {
					takesNoSSH["refuses connections"](d)
				}
				d.stopped, d.stopRecord = false, nil
				h := d.run("")
				if h.Status.LastOperation.State != v1alpha1.OperationFailed || d.srv.Count("reset") != 0 {
					t.Errorf("ended %+v", h.Status.LastOperation)
				}
				if d.srv.Armed() {
					t.Errorf("the rescue system stays armed; the ISP was asked %q", d.changes())
				}
				d.expectServer(installtest.SystemRunning)
			})
		}
	}
}

// breaksOff is a connection that is lost with the client's write after so many.
type breaksOff struct {
	net.Conn
	left atomic.Int32
}

func (c *breaksOff) Write(b []byte) (int, error) {
	if c.left.Add(-1) < 0 {
		_ = c.Close()
		return 0, errors.New("connection reset by peer")
	}
	return c.Conn.Write(b)
}

// TestInstallRescueBreaksOff: the rescue system that the server waits in shows its
// host key, and each login breaks off after that. meshi knows which system runs
// there: it counts as one that does not answer, and the server is restarted into a
// fresh one after 2 minutes.
func TestInstallRescueBreaksOff(t *testing.T) {
	s := needSuite(t)
	for _, writes := range []int32{3, 4, 5} {
		t.Run(fmt.Sprintf("after %d writes", writes), func(t *testing.T) {
			t.Parallel()
			d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
			srv, before := d.srv, d.srv.Effects()
			arms := srv.Count("arm")
			d.through(func(way dialer) dialer {
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					conn, err := way(ctx, network, addr)
					if err != nil || srv.System() != installtest.SystemRescue || srv.Count("arm") > arms {
						return conn, err
					}
					c := &breaksOff{Conn: conn}
					c.left.Store(writes)
					return c, nil
				}
			})
			d.install(decision)
			d.expectNewSystem(d.run(""), before, afresh...)
		})
	}
}

// stoppedAt has the install go on until meshi stops with a record at this phase of
// ump's way into the provider's rescue system.
func stoppedAt(phase string, started bool) func(*rescueHost) {
	return func(d *rescueHost) {
		d.stopRecord = func(cp *rescueAcquisition) bool {
			return cp.Rescue != nil && cp.Rescue.Phase == phase && cp.Rescue.Started == started
		}
		d.until("the arm", func(*v1alpha1.MeshiHost) bool { return d.stopped })
	}
}

// TestInstallClosedSystem: a system runs on the server that takes no SSH
// connection, so that nobody knows which. That is no silence: the check looks for
// 2 minutes whether it comes up, and then the install ends, and restarts nothing,
// also where an operation before left the server in a rescue system that is not
// ready. Somebody who asks again knows, and the server is restarted then.
func TestInstallClosedSystem(t *testing.T) {
	s := needSuite(t)
	for name, close := range takesNoSSH {
		for _, left := range []bool{false, true} {
			for _, typ := range bothTypes {
				t.Run(fmt.Sprintf("%s, %s, left there: %t", typ, name, left), func(t *testing.T) {
					t.Parallel()
					d, _ := s.waitingInstallHost(t, typ, eraseWish, nil)
					if left {
						d.failsToMove(v1alpha1.ThenWait)
					}
					d.reinstalled()
					close(d)
					asked, start := len(d.changes()), d.clock.Now()
					d.installAgain()
					h, lines := d.follow(nil)
					d.expectLeftAlone(h, closedEnd, closedText, v1alpha1.WaitingRunsUnknown)
					if took := d.clock.Now().Sub(start); took < thereSilent || took > thereSilent+time.Minute {
						t.Errorf("it ended after %s", took)
					}
					if got := d.changes()[asked:]; len(got) != 0 {
						t.Errorf("the ISP was asked %q", got)
					}
					const says = "the rescue system does not answer, and a system runs there that takes no SSH connection; meshi looks again for 2 minutes"
					if got := lines[v1alpha1.StepCheck]; !slices.Contains(got, says) || slices.ContainsFunc(got, func(l string) bool { return strings.Contains(l, "nothing answers") }) {
						t.Errorf("the check says %q", got)
					}
					d.clock.Add(time.Minute)
					d.installAgain()
					d.expectNewSystem(d.run(""), nil, afresh...)
				})
			}
		}
	}
}

// TestInstallSaw: what the check makes of its looks, 10 seconds apart: s is one
// that nothing answered, c one that a system refused, k one that met a host key,
// and n one that did not get as far as the server.
func TestInstallSaw(t *testing.T) {
	of := map[rune]*waitingLook{
		's': {found: foundSilent}, 'c': {found: foundSilent, closed: true}, 'k': {found: foundThere}, 'n': {found: foundNothing},
	}
	run := func(what string, n int) string { return strings.Repeat(what, n) }
	for _, tc := range []struct {
		name, looks    string
		silent, closed bool
	}{
		{"nothing answers", run("s", 13), true, false},
		{"not for long", run("s", 12), false, false},
		{"a system refuses", run("c", 13), false, true},
		{"it does not for long", run("c", 12), false, false},
		{"it refuses, and drops some", run("ccs", 5), false, true},
		{"a refusal ends the silence", run("s", 12) + "c", false, false},
		{"it goes down, and comes up", run("c", 5) + run("s", 4) + run("c", 5), false, false},
		{"it is silent for a moment", run("c", 5) + run("s", 3) + run("c", 5), false, true},
		{"it goes down, and stays down", "c" + run("s", 13), true, false},
		{"it shows a host key", run("c", 12) + "k" + "c", false, false},
		{"meshi is offline in between", run("c", 6) + "n" + run("c", 6), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, now := &installRecord{}, time.Unix(1000, 0)
			for _, look := range tc.looks {
				rec.saw(of[look], now)
				now = now.Add(installLook)
			}
			if got := rec.Silent.lasted(thereSilent); got != tc.silent {
				t.Errorf("nothing answered for long enough: %t (%+v)", got, rec.Silent)
			}
			if got := rec.Closed.lasted(thereSilent); got != tc.closed {
				t.Errorf("a system took no connection for long enough: %t (%+v)", got, rec.Closed)
			}
		})
	}
}

// TestInstallStrangerAfterAFailure: an operation failed and left the server in a
// rescue system, and somebody put another system on it since. The install ends,
// and nothing restarts that system, whether it lets the account's key in or not.
// Whoever asks again gets the way of any other server.
func TestInstallStrangerAfterAFailure(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		letsIn bool
		said   string
		runs   v1alpha1.WaitingRuns
	}{
		"it refuses the login":         {false, unaskedText, v1alpha1.WaitingRunsUnknown},
		"it lets the account's key in": {true, strangerText, ""},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d, _ := s.waitingInstallHost(t, typ, eraseWish, nil)
				if w := d.failsToMove(v1alpha1.ThenWait).Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Runs != v1alpha1.WaitingRunsRescue {
					t.Fatalf("the host says %+v", w)
				}
				d.reinstalled()
				if tc.letsIn {
					key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
					if err != nil {
						t.Fatal(err)
					}
					d.srv.Allow(installtest.SystemRunning, "root", key)
				}
				asked := len(d.changes())
				d.installAgain()
				why, _ := strings.CutSuffix(tc.said, lookAtIt)
				d.expectLeftAlone(d.run(""), "Nothing was written and node-1 was not restarted. It is not in the rescue system any more: "+why+". Look at it, then install again", tc.said, tc.runs)
				if got := d.changes()[asked:]; len(got) != 0 {
					t.Errorf("the ISP was asked %q", got)
				}
				d.clock.Add(time.Minute)
				d.installAgain()
				d.expectNewSystem(d.run(""), nil, afresh...)
			})
		}
	}
}

// TestInstallAnswersBeforeTheRestart: nothing answered the check for 2 minutes,
// and the server answers in its rescue system again before the provider is asked
// for anything. The install goes on there.
func TestInstallAnswersBeforeTheRestart(t *testing.T) {
	s := needSuite(t)
	for _, step := range []string{v1alpha1.StepLook, v1alpha1.StepEnterProviderRescue} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", before "+step, func(t *testing.T) {
				t.Parallel()
				d, decision := s.waitingInstallHost(t, typ, eraseWish, nil)
				before, silent := d.srv.Effects(), d.silence()
				silent.Store(true)
				d.install(decision)
				h, lines := d.follow(func(h *v1alpha1.MeshiHost) {
					if h.Status.LastOperation.Step == step {
						silent.Store(false)
					}
				})
				d.expectNewSystem(h, before, fromThere...)
				if got := d.changes(); len(got) != 0 {
					t.Errorf("the ISP was asked %q", got)
				}
				if got := lines[v1alpha1.StepCheck]; !slices.Contains(got, "the server answers in the rescue system that it waits in; meshi checks where it is") {
					t.Errorf("the check says %q", got)
				}
			})
		}
	}
}

// TestInstallLateJump: the jump took although ump's checkpoint had gone back to
// load-image. An install that somebody cancels then says that a rescue system runs,
// and not the server's own. Whether that is ump's, nothing in the record says.
func TestInstallLateJump(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	d.install(decision)
	d.run(v1alpha1.StepWaitImage)
	d.setRecord(func(op *v1alpha1.OperationStatus) {
		rec, err := readInstallRecord(op.Checkpoint)
		if err != nil {
			t.Fatal(err)
		}
		rec.Rescue.Step, rec.Rescue.Started, rec.Rescue.Phase = install.StepLoadImage, false, ""
		op.Checkpoint, op.Step = rec.String(), v1alpha1.StepLoadImage
	})
	d.removeRequest()
	h := d.run("")
	if w := h.Status.Waiting; w.Message != "an install that admin asked for was cancelled, and "+leftInSome || w.Runs != v1alpha1.WaitingRunsRescue {
		t.Errorf("the host says %+v", w)
	}
	d.expectServer(installtest.SystemImage)
	d.expectTruth(h)
}

// TestInstallCancelledWhileItBoots: the download of ump's rescue system took
// longer than the cleanup waits for a server, and somebody cancels as the server
// jumps. The cleanup waits from its own start: the server answers a minute later,
// and the host says where it is.
func TestInstallCancelledWhileItBoots(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	silent := d.silence()
	d.stopEffect, d.atEffect = "entry 1", func() {
		d.clock.Add(backLimit + time.Minute)
		silent.Store(true)
		d.withdrawMeanwhile()
	}
	d.install(decision)
	var since time.Time
	h, _ := d.follow(func(h *v1alpha1.MeshiHost) {
		switch {
		case h.Status.LastOperation.Cleanup == nil:
		case since.IsZero():
			since = d.clock.Now()
		case d.clock.Now().Sub(since) >= time.Minute:
			silent.Store(false)
		}
	})
	if w := h.Status.Waiting; w.Message != "an install that admin asked for was cancelled, and "+leftInSome || w.Runs != v1alpha1.WaitingRunsRescue {
		t.Errorf("the host says %+v", w)
	}
	d.expectTruth(h)
}

// TestInstallReadyAfterSilence: the connection ended as ump's entry script ran,
// nothing jumped, and nothing answers any more until the install ends. The next
// look finds the server where it was made ready, and the host says that it is.
func TestInstallReadyAfterSilence(t *testing.T) {
	s := needSuite(t)
	d, decision := s.waitingInstallHost(t, robotType, eraseWish, nil)
	was, silent := d.host().Status.Waiting, d.silence()
	entryEnds(installtest.LoseConnection)(d)
	d.install(decision)
	h, _ := d.follow(func(*v1alpha1.MeshiHost) {
		if len(d.srv.Entries()) > 0 {
			silent.Store(true)
		}
	})
	if w := h.Status.Waiting; h.Status.LastOperation.State != v1alpha1.OperationFailed || w.Runs != v1alpha1.WaitingRunsUnknown {
		t.Fatalf("ended %s: %s; the host says %+v", h.Status.LastOperation.State, h.Status.LastOperation.Message, w)
	}
	silent.Store(false)
	d.clock.Add(time.Minute)
	d.readable()
	h = d.check(v1alpha1.ActionInspect)
	if w := h.Status.Waiting; w.State != v1alpha1.WaitingReady || w.ReadyAt == nil || w.HostKey != was.HostKey {
		t.Errorf("the host says %+v, before %+v", w, was)
	}
	d.expectTruth(h)
}

// TestInstallSaysWhy: the progress of an install that restarts a server which was
// in the rescue system begins with why, also where there is no other line yet.
func TestInstallSaysWhy(t *testing.T) {
	const why = "nothing answered"
	for _, tc := range []struct{ anew, line, want string }{
		{"", "arming", "arming"},
		{"", "", ""},
		{why, "arming", why + ": meshi restarts it into a fresh one; arming"},
		{why, "", why + ": meshi restarts it into a fresh one"},
	} {
		if got := (&installRecord{Anew: tc.anew}).says(tc.line); got != tc.want {
			t.Errorf("%q with %q: %q", tc.anew, tc.line, got)
		}
	}
}
