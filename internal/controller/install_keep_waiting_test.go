// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"io"
	"net/http"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of an install that keeps the data on a server that waits in the
// rescue system (install_keep_waiting.go).

// keepWaiting is a waitingInstallHost with the disks of a keepHost, and the
// decision to keep the data.
func (s *testSuite) keepWaiting(t *testing.T, typ v1alpha1.ProviderType) (*rescueHost, *v1alpha1.DiskDecision, *umpdisks.Survey) {
	t.Helper()
	d, decision := s.waitingInstallHost(t, typ, umpdisks.Wish{Way: umpdisks.WayKeep}, installtest.LVMSurvey())
	if w := d.host().Status.Waiting; !v1alpha1.KeepsThere(d.host()) || !sameStrings(w.OwnKeys, d.ownKeys()) {
		t.Fatalf("before it the host says %+v", w)
	}
	return d, decision, d.srv.Disks()
}

// keepAgain asks for an install with the same decision to keep the data again.
func (d *rescueHost) keepAgain(decision *v1alpha1.DiskDecision) v1alpha1.OperationRequest {
	d.t.Helper()
	d.action = v1alpha1.ActionInstall
	return d.install(decision)
}

// setClean has the host say of how the old system ended what a move wrote that
// reset it (false), or that saw nothing of it (nil).
func (d *rescueHost) setClean(clean *bool) {
	d.t.Helper()
	d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Waiting.Clean = clean })
}

// inUseAt has the rescue system say, to the command lines of this kind, that the
// disks are in use so.
func (d *rescueHost) inUseAt(command string, uses ...[]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.uses = func(line string) [][]string {
		if line == command {
			return uses
		}
		return nil
	}
}

// expectStillWaits checks that the install ended with nothing written and
// nothing restarted, that the ISP was asked for no change, that the server waits
// as before, and that nothing is left of the hold on its disks there.
func (d *rescueHost) expectStillWaits(h *v1alpha1.MeshiHost, was *v1alpha1.HostWaiting, before *umpdisks.Survey, effects []string) {
	d.t.Helper()
	d.expectWaitsOn(h, was)
	d.expectDataKept(before)
	d.expectNotHeld(h)
	if got := d.srv.Effects(); !slices.Equal(got, effects) || len(d.changes()) != 0 {
		d.t.Errorf("the server saw %q, before %q; the ISP was asked %q", got, effects, d.changes())
	}
	if d.holds() {
		d.t.Errorf("the rescue system writes to no disk any more (%q)", d.useCalls)
	}
}

// endedInCheck says whether an install ended in check with a message for a person:
// its cleanup gives the hold back, and nothing else.
func endedInCheck(op *v1alpha1.OperationStatus) bool {
	return op.State == v1alpha1.OperationFailed && op.Cleanup != nil && slices.Equal(op.Cleanup.Steps, []string{v1alpha1.StepRestoreHold})
}

// expectKeptData checks that the install went through and kept the data.
func (d *rescueHost) expectKeptData(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest, before *umpdisks.Survey) {
	d.t.Helper()
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		d.t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	d.expectInstalled(h, req)
	d.expectDataKept(before)
	if got := sameThings(before, d.srv.Disks(), replacedVolumes); len(got) > 0 {
		d.t.Errorf("not formatted: %q", got)
	}
	if in := v1alpha1.LatestInstall(h); in == nil || in.Way != umpdisks.WayKeep || in.Kept != 3 {
		d.t.Errorf("install %+v", in)
	}
}

// TestInstallKeepOnWaiting: an install that keeps the data goes on in the rescue
// system that the server waits in. Its old system shut down before the server was
// moved there: nothing is shut down, armed or restarted, and the ISP is asked
// nothing until the new system is to start. The disks are looked at there twice:
// with the question whether they are in use, and once more right before the jump,
// from when on that system writes to none of them.
func TestInstallKeepOnWaiting(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, typ)
			was, effects := d.host().Status.Waiting, d.srv.Effects()
			req := d.install(decision)
			h := d.run(v1alpha1.StepLook)
			if got := h.Status.LastOperation.Progress; got != "the server waits in the rescue system: looking at its disks there next" {
				t.Errorf("after the check: %s", got)
			}
			h = d.run(v1alpha1.StepLoadImage)
			if got := h.Status.LastOperation.Progress; got != "the disks are as decided, and not in use; loading ump's rescue system from the one that the server waits in next" {
				t.Errorf("after the look: %s", got)
			}
			d.expectWaitsOn(h, was)
			if !slices.Equal(d.useCalls, []string{inspect.DiskUseCommand}) {
				t.Errorf("the look asked %q", d.useCalls)
			}
			held := false
			d.stopEffect, d.atEffect = "entry 1", func() { held = slices.Equal(d.useCalls, []string{inspect.DiskUseCommand, inspect.HoldDisksCommand}) }
			d.run(v1alpha1.StepTakeDecision)
			if !d.stopped || !held {
				t.Errorf("before the jump it was asked %q", d.useCalls)
			}
			d.expectDataKept(before)
			if c := d.s.hostDisks(t, d.key).Status.LastCheck; c == nil || c.OperationID != req.ID || c.Result != v1alpha1.DiskCheckSame || !strings.Contains(c.Plan, `"entries"`) {
				t.Errorf("the check before the first write: %+v", c)
			}
			d.run(v1alpha1.StepBootFromDisks)
			if d.requests != 0 {
				t.Errorf("up to the end of the installer the ISP was asked %q", d.calls)
			}
			h = d.run("")
			d.expectKeptData(h, req, before)
			if msg := h.Status.LastOperation.Message; strings.Contains(msg, "Warning") {
				t.Errorf("the message: %s", msg)
			}
			d.expectNewSystem(h, effects, fromThere...)
			if got := d.changes(); len(got) != 0 || slices.Contains(d.useCalls, inspect.ReleaseDisksCommand) {
				t.Errorf("the ISP was asked %q; the rescue system %q", got, d.useCalls)
			}
			d.expectNoSecrets()
		})
	}
}

// TestInstallKeepNotShutDown: an install that keeps the data does not start in
// the rescue system where the old system was reset, where nobody knows how it
// ended, or where the system that the server is in is not ready. Nothing happens
// to the server, and the message says what a person does. That way works: started
// from its disks, the server is shut down by the install, and its data is kept.
func TestInstallKeepNotShutDown(t *testing.T) {
	s := needSuite(t)
	const cannot = "Nothing was written and node-1 was not restarted. It is in the rescue system, and an install that keeps its data cannot start there: "
	for _, tc := range []struct {
		name  string
		clean func(*rescueHost)
		says  string
	}{
		{"reset", func(d *rescueHost) { d.setClean(new(false)) },
			"its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: "},
		{"nobody knows", func(d *rescueHost) { d.setClean(nil) },
			"nobody knows whether its old system was shut down cleanly: "},
		{"not ready", func(d *rescueHost) {
			d.failsToMove(v1alpha1.ThenWait)
			d.action = v1alpha1.ActionInstall
		}, "the rescue system that it is in is not ready for an install: have it wait there again, then install; or "},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				tc.clean(d)
				was, effects := d.host().Status.Waiting, d.srv.Effects()
				d.install(decision)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if !endedInCheck(op) || !strings.HasPrefix(op.Message, cannot+tc.says+v1alpha1.ThenInstall) {
					t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
				}
				if got := d.srv.Effects(); !slices.Equal(got, effects) || w.State != was.State || w.Runs != was.Runs || w.Message != was.Message || cleanWord(w.Clean) != cleanWord(was.Clean) {
					t.Errorf("the server saw %q; the host says %+v", got, w)
				}
				d.expectDataKept(before)
				d.expectNotHeld(h)

				d.clock.Add(time.Minute)
				d.move(v1alpha1.ThenBack)
				if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("starting it from its disks ended %s: %s", op.State, op.Message)
				}
				d.expectServer(installtest.SystemRunning)
				effects = d.srv.Effects()
				d.clock.Add(time.Minute)
				req := d.keepAgain(decision)
				h = d.run("")
				d.expectKeptData(h, req, before)
				if got, want := d.srv.Effects()[len(effects):], []string{"arm", "shutdown", "reset", "entry", "install", "reboot"}; !slices.Equal(got, want) {
					t.Errorf("the install then: the server saw %q, want %q", got, want)
				}
				d.expectNoHardCut()
			})
		}
	}
}

// TestInstallKeepInUse: somebody uses the disks in the rescue system that the
// server waits in: what writes there would end without a word as the server jumps.
// The install ends, at its look or right before the jump, with nothing written,
// and says what is where; the server waits on, and what uses the disks goes on.
// Once nothing does, the install goes through.
func TestInstallKeepInUse(t *testing.T) {
	s := needSuite(t)
	const starts = "Nothing was written and node-1 was not restarted. Its disks are in use in the rescue system that it waits in: "
	const ends = ". Unmount or stop that there, or let it finish, then install again"
	mounted := []string{inspect.UseMount, "/dev/mapper/data-pg", "ext4", "/mnt"}
	for _, tc := range []struct {
		name, at string
		uses     [][]string
		says     string
	}{
		{"mounted, at the look", inspect.DiskUseCommand, [][]string{mounted}, starts + "/dev/mapper/data-pg is mounted at /mnt (ext4)" + ends},
		{"mounted, before the jump", inspect.HoldDisksCommand, [][]string{mounted}, starts + "/dev/mapper/data-pg is mounted at /mnt (ext4)" + ends},
		{"much of it", inspect.DiskUseCommand, [][]string{
			mounted, {inspect.UseSync, "/dev/md0", "resync"}, {inspect.UseOpen, "/dev/sda", "dd", "4711"}, {inspect.UseSwap, "/dev/sdb2"}, {inspect.UseWrite, "/dev/md1"},
		}, starts + "/dev/mapper/data-pg is mounted at /mnt (ext4); /dev/md0 is being worked on (resync); dd (process 4711) has /dev/sda open for writing (and 2 more)" + ends},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				was, effects := d.host().Status.Waiting, d.srv.Effects()
				d.inUseAt(tc.at, tc.uses...)
				d.install(decision)
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, tc.says) || len(d.srv.Entries()) != 0 {
					t.Errorf("ended %s at %s: %s; ump's entry script ran %d times", op.State, op.Step, op.Message, len(d.srv.Entries()))
				}
				d.expectStillWaits(h, was, before, effects)

				d.inUseAt("")
				d.clock.Add(time.Minute)
				req := d.keepAgain(decision)
				h = d.run("")
				d.expectKeptData(h, req, before)
				d.expectNewSystem(h, effects, fromThere...)
			})
		}
	}
}

// TestInstallKeepMountedUnseen: a disk is mounted in a rescue system that does not
// show where its own root writes to, as Hetzner Cloud's: ump's look at the disks
// refuses there. The install says what is mounted, or, where nothing writes to it,
// that this may be why; and it goes through once it is unmounted.
func TestInstallKeepMountedUnseen(t *testing.T) {
	s := needSuite(t)
	const marker = "0123456789abcdef0123456789abcdef"
	const says = "Nothing was written and node-1 was not restarted. "
	for name, tc := range map[string]struct {
		uses [][]string
		says string
	}{
		"for writing": {[][]string{{inspect.UseMount, "/dev/mapper/data-pg", "ext4", "/mnt"}},
			"Its disks are in use in the rescue system that it waits in: /dev/mapper/data-pg is mounted at /mnt (ext4). Unmount or stop that there, or let it finish, then install again"},
		"only for reading": {nil, "Its disks could not be looked at in the rescue system that it waits in: " + inspect.NotInMemory},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, cloudType)
			was, effects := d.host().Status.Waiting, d.srv.Effects()
			var mounted atomic.Bool
			mounted.Store(true)
			d.srv.Configure(func(o *installtest.Options) {
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					if c.Line == inspect.LookCommand && c.System == installtest.SystemRescue && mounted.Load() {
						script, _ := io.ReadAll(c.Stdin)
						_, _ = io.WriteString(c.Stdout, inspecttest.DisksAnswer(marker+" about\nrefused not-in-memory\n"+marker+" end ok\n", string(script)))
						return 1, true
					}
					return exec(c)
				}
			})
			d.inUseAt(inspect.DiskUseCommand, tc.uses...)
			d.install(decision)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, says+tc.says) || len(d.srv.Entries()) != 0 {
				t.Errorf("ended %s at %s: %s; ump's entry script ran %d times", op.State, op.Step, op.Message, len(d.srv.Entries()))
			}
			d.expectStillWaits(h, was, before, effects)

			mounted.Store(false)
			d.inUseAt("")
			d.clock.Add(time.Minute)
			req := d.keepAgain(decision)
			h = d.run("")
			d.expectKeptData(h, req, before)
			d.expectNewSystem(h, effects, fromThere...)
		})
	}
}

// TestInstallKeepUseUnknown: a rescue system that does not say whether its disks
// are in use, at the look or before the jump: nobody knows, and the install ends
// there. Where only the connection ended, meshi asks again.
func TestInstallKeepUseUnknown(t *testing.T) {
	s := needSuite(t)
	for _, at := range []string{inspect.DiskUseCommand, inspect.HoldDisksCommand} {
		t.Run("no answer to "+at, func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, robotType)
			was, effects := d.host().Status.Waiting, d.srv.Effects()
			d.srv.Configure(func(o *installtest.Options) {
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					if c.Line == at {
						_, _ = io.Copy(io.Discard, c.Stdin)
						_, _ = io.WriteString(c.Stdout, "sh: Input/output error\n")
						return 1, true
					}
					return exec(c)
				}
			})
			d.install(decision)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || len(d.srv.Entries()) != 0 ||
				!strings.HasPrefix(op.Message, "Nothing was written and node-1 was not restarted. Meshi could not tell whether its disks are in use in the rescue system that it waits in: ") {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectStillWaits(h, was, before, effects)
		})
		t.Run("the connection ends at "+at, func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, robotType)
			effects, left := d.srv.Effects(), 2
			d.srv.Configure(func(o *installtest.Options) {
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					if c.Line == at && left > 0 {
						left--
						d.srv.Cut(0)
						return 0, true
					}
					return exec(c)
				}
			})
			req := d.install(decision)
			h := d.run("")
			d.expectKeptData(h, req, before)
			d.expectNewSystem(h, effects, fromThere...)
			if left != 0 {
				t.Errorf("the connection did not end %d times", left)
			}
		})
	}
}

// uncleanOf is a file system that a look finds not unmounted cleanly: the one of
// this name, as the rescue system names its device.
func uncleanOf(t *testing.T, s *umpdisks.Survey, name string) []string {
	t.Helper()
	thing := thingNamed(s, name)
	if thing == nil {
		t.Fatalf("nothing is named %s", name)
	}
	for _, id := range thing.Contents {
		if id.Kind == umpdisks.IDFS {
			return []string{"unclean", "/dev/mapper/" + strings.ReplaceAll(name, "/", "-"), strings.ReplaceAll(id.Value, "-", "")}
		}
	}
	t.Fatalf("%s has no file system: %+v", name, thing)
	return nil
}

// TestInstallKeepUnclean: the host says that the old system shut down cleanly, and
// the disks say another thing. Where that is a file system which the old system
// had mounted, the install ends before the jump, and the host does not say so any
// more; started from its disks and installed then, the data is kept. Another file
// system does not end the install, and the person reads of it in the end.
func TestInstallKeepUnclean(t *testing.T) {
	s := needSuite(t)
	for _, name := range []string{"system/root", "data/pg"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, robotType)
			effects := d.srv.Effects()
			d.inUseAt(inspect.DiskUseCommand, uncleanOf(t, before, name))
			d.install(decision)
			h := d.run("")
			op, w := h.Status.LastOperation, h.Status.Waiting
			at := map[string]string{"system/root": "/", "data/pg": "/var/lib/postgresql"}[name]
			if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, fmt.Sprintf(
				"Nothing was written and node-1 was not restarted. Its old system did not unmount %s (%s) cleanly before it was moved to the rescue system: %s", name, at, v1alpha1.ThenInstall)) {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if w.State != v1alpha1.WaitingReady || cleanWord(w.Clean) != "false" || !slices.Equal(d.srv.Effects(), effects) || d.holds() {
				t.Errorf("the server saw %q; the host says %+v", d.srv.Effects(), w)
			}
			d.expectDataKept(before)
			d.expectNotHeld(h)
			d.expectVerdict(v1alpha1.DecisionDecided, v1alpha1.DisksFreeKeepsData, "its data is to be kept, and an install cannot start in the rescue system: its old system was not shut down cleanly")

			d.clock.Add(time.Minute)
			d.move(v1alpha1.ThenBack)
			d.run("")
			d.inUseAt("")
			d.clock.Add(time.Minute)
			req := d.keepAgain(decision)
			d.expectKeptData(d.run(""), req, before)
		})
	}
	t.Run("one that the old system did not mount", func(t *testing.T) {
		t.Parallel()
		d, decision, before := s.keepWaiting(t, robotType)
		effects := d.srv.Effects()
		d.inUseAt(inspect.DiskUseCommand, []string{"unclean", "/dev/sdz1", strings.Repeat("ab", 16)})
		req := d.install(decision)
		h, lines := d.follow(nil)
		d.expectKeptData(h, req, before)
		d.expectNewSystem(h, effects, fromThere...)
		const warns = "/dev/sdz1 was not unmounted cleanly, and stays as it is"
		if !strings.HasSuffix(h.Status.LastOperation.Message, ". Warning: "+warns) || !slices.Contains(lines[v1alpha1.StepLoadImage], "warning: "+warns) {
			t.Errorf("the message: %s; the progress %q", h.Status.LastOperation.Message, lines[v1alpha1.StepLoadImage])
		}
	})
}

// warnsOfRoot has ump's installer warn in its plan that the old root was not
// unmounted cleanly, as it does where the journal holds something.
func warnsOfRoot(d *rescueHost) {
	d.srv.Configure(func(o *installtest.Options) {
		o.Plan = func(plan map[string]any) {
			plan["warnings"] = []any{"the time on this server is wrong", uncleanWarning}
		}
	})
}

const uncleanWarning = "/dev/system/root was not unmounted cleanly: the journal holds changes that the survey does not show"

// warnsAndFormatsMore has it plan another thing than was decided besides.
func warnsAndFormatsMore(d *rescueHost) {
	d.srv.Configure(func(o *installtest.Options) {
		o.Plan = func(plan map[string]any) {
			plan["warnings"] = []any{uncleanWarning}
			plan["format"] = append(plan["format"].([]any), map[string]any{
				"device": "/dev/data/pg", "filesystem": "ext4", "mountpoint": "/var/lib/postgresql", "how": "mkfs", "subvolume": "", "was": "xfs", "label": "", "size_mb": 1000 << 10,
				"uuid": "00000000-0000-4000-8000-000000000001",
			})
		}
	})
}

// uncleanSaid is what the message of an install that started in the rescue system
// says of such a root, once.
const uncleanSaid = "ts old system did not shut down cleanly before it was moved to the rescue system (" + uncleanWarning + "): " + v1alpha1.ThenInstall

// expectUncleanSaid checks of a server that such an install left in ump's rescue
// system: the message says why where the host says that the old system did not shut
// down cleanly, and only there.
func expectUncleanSaid(t *testing.T, h *v1alpha1.MeshiHost) {
	t.Helper()
	msg, w, times := h.Status.LastOperation.Message, h.Status.Waiting, 0
	if cleanWord(w.Clean) == "false" {
		times = 1
	}
	if w.Runs == v1alpha1.WaitingRunsRescue && (strings.Count(msg, uncleanSaid) != times || times == 1 && strings.Contains(msg, asItWas)) {
		t.Errorf("the host says clean %s, and the message: %s", cleanWord(w.Clean), msg)
	}
}

// TestInstallKeepUncleanNote: the installer finds the same, and the install ends for
// another reason: its plan is not as decided, or somebody cancels the install, right
// before that is recorded or later. The host says from then on that the old system
// did not shut down cleanly, and the message says why, and what a person does.
func TestInstallKeepUncleanNote(t *testing.T) {
	s := needSuite(t)
	// cancelsAt has somebody cancel it before the n-th write of a record that says so
	cancelsAt := func(n int, warns func(*rescueHost)) func(*rescueHost) {
		return func(d *rescueHost) {
			warns(d)
			d.atWrite = func(rec *rescueAcquisition) error {
				if rec.Waited == nil || cleanWord(rec.Waited.Clean) != "false" {
					return nil
				}
				if n--; n == 0 {
					d.withdrawMeanwhile()
				}
				return nil
			}
		}
	}
	const differs = "Nothing was written. node-1 stays in ump's rescue system. Since anna decided: the installer would format /dev/data/pg"
	for name, tc := range map[string]struct {
		meets func(*rescueHost)
		later bool // it is cancelled before the decision is taken
		says  string
	}{
		"the plan is another one":                           {warnsAndFormatsMore, false, differs},
		"the same, and it is cancelled as that is recorded": {cancelsAt(1, warnsAndFormatsMore), false, differs},
		"it is cancelled as that is recorded":               {cancelsAt(1, warnsOfRoot), false, "cancelled: "},
		"it is cancelled as the step ends":                  {cancelsAt(2, warnsOfRoot), false, "cancelled: "},
		"it is cancelled before the decision is taken":      {warnsOfRoot, true, "cancelled: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, robotType)
			effects := d.srv.Effects()
			tc.meets(d)
			d.install(decision)
			if tc.later {
				d.run(v1alpha1.StepTakeDecision)
				d.removeRequest()
			}
			h := d.run("")
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, tc.says) || !strings.HasSuffix(op.Message, "; cleanup: done"+inImageNote+"; nothing was written; i"+uncleanSaid) {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if w := h.Status.Waiting; w.Runs != v1alpha1.WaitingRunsRescue || cleanWord(w.Clean) != "false" {
				t.Errorf("the host says %+v", w)
			}
			expectUncleanSaid(t, h)
			d.expectEffects(append(effects, "entry")...)
			d.expectDataKept(before)
			d.expectNotHeld(h)
			d.expectTruth(h)
		})
	}
}

// TestInstallKeepUncleanPlan: the installer finds that the old root was not
// unmounted cleanly, which nothing showed before. An install that started in the
// rescue system ends before it writes, as the host said another thing, and the
// server stays in ump's rescue system. One on a server that ran, or that was off,
// goes on as ever, and the person reads the warning, in the progress and in the
// end.
func TestInstallKeepUncleanPlan(t *testing.T) {
	s := needSuite(t)
	t.Run("from the rescue system", func(t *testing.T) {
		for n := 0; n <= 2; n++ {
			t.Run(fmt.Sprintf("meshi stops at %d", n), func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, robotType)
				effects := d.srv.Effects()
				warnsOfRoot(d)
				d.install(decision)
				d.run(v1alpha1.StepTakeDecision)
				if n > 0 {
					d.stopWrite = d.writes + n
				}
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "Nothing was written. ") || !strings.Contains(op.Message, uncleanWarning) || !strings.Contains(op.Message, v1alpha1.ThenInstall) {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				if w.Runs != v1alpha1.WaitingRunsRescue || cleanWord(w.Clean) != "false" || d.srv.System() != installtest.SystemImage {
					t.Errorf("the server runs %s; the host says %+v", d.srv.System(), w)
				}
				d.expectEffects(append(effects, "entry")...)
				d.expectDataKept(before)
				d.expectNotHeld(h)
				d.expectTruth(h)
				expectUncleanSaid(t, h)
				if problem := v1alpha1.WaitingKeepProblem(h, false); !strings.Contains(problem, "was not shut down cleanly") {
					t.Errorf("an install again: %q", problem)
				}
			})
		}
	})
	for _, off := range []bool{false, true} {
		t.Run(map[bool]string{false: "from its own system", true: "off"}[off], func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType, off: off}, nil)
			before := d.srv.Disks()
			warnsOfRoot(d)
			req := d.install(decision)
			h, lines := d.follow(nil)
			d.expectKeptData(h, req, before)
			if !strings.HasSuffix(h.Status.LastOperation.Message, ". Warning: "+uncleanWarning) {
				t.Errorf("the message: %s", h.Status.LastOperation.Message)
			}
			if got := lines[v1alpha1.StepTakeDecision]; !slices.Contains(got, "warning: "+uncleanWarning) {
				t.Errorf("before the decision is taken it says %q", got)
			}
		})
	}
}

// TestInstallKeepOwnAgain: the server's own system runs again, with the data
// mounted. The install goes the way of one for a server that runs: it logs in,
// looks, and shuts it down before the reset; and the progress says why. That
// holds wherever the server left the rescue system before the jump, and wherever
// meshi stops.
func TestInstallKeepOwnAgain(t *testing.T) {
	s := needSuite(t)
	shut := []string{"arm", "shutdown", "reset", "entry", "install", "reboot"}
	for _, at := range []string{"", v1alpha1.StepLook, v1alpha1.StepLoadImage} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", before "+nonEmpty(at, v1alpha1.StepCheck), func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				leave := func() []string {
					// (somebody restarts it: no record of meshi's says so before)
					d.srv.Record(install.Checkpoint{Step: install.StepDone})
					d.restarts()
					return d.srv.Effects()
				}
				var effects []string
				if at == "" {
					effects = leave()
				}
				req := d.install(decision)
				if at != "" {
					d.run(at)
					effects = leave()
				}
				h, lines := d.follow(nil)
				d.expectKeptData(h, req, before)
				if got := d.srv.Effects()[len(effects):]; !slices.Equal(got, shut) {
					t.Errorf("the server saw %q, want %q", got, shut)
				}
				d.expectNoHardCut()
				for _, step := range []string{v1alpha1.StepLook, v1alpha1.StepEnterProviderRescue} {
					got := lines[step]
					if len(got) == 0 || !strings.HasPrefix(got[len(got)-1], "its own system runs again: meshi shuts it down first, as on any server that runs; ") {
						t.Errorf("%s says %q", step, got)
					}
				}
				if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Clean != nil {
					t.Errorf("the host says %+v", w)
				}
			})
		}
	}
}

// keepEndsThere are the ways in which an install that keeps the data ends before
// the jump on a server that was left in the rescue system: nothing restarts it.
var keepEndsThere = []struct {
	name string
	// meanwhile is what happened since the server waits.
	meanwhile func(*rescueHost)
	// says begins what the message says after that nothing was written.
	says string
	// state, runs and clean are what the host says then.
	state v1alpha1.WaitingState
	runs  v1alpha1.WaitingRuns
	clean string
	// looks is how long the check looks before that, and power says that the ISP
	// is asked whether the server is on.
	looks time.Duration
	power bool
}{
	{
		name: "nothing answers", meanwhile: func(d *rescueHost) { d.srv.Cut(24 * time.Hour) },
		says:  "Nothing has answered for 2 minutes in the rescue system that it was in. Look at it at its provider. Install again once the rescue system answers, or " + v1alpha1.ThenInstall,
		state: v1alpha1.WaitingNoAnswer, clean: "true", looks: thereSilent, power: true,
	},
	{
		name: "it is off", meanwhile: func(d *rescueHost) { d.srv.PowerOff() },
		says:  "It is off: the rescue system went with its power, and nobody knows what ran there before.",
		state: v1alpha1.WaitingNotThere, clean: "unknown", looks: thereSilent, power: true,
	},
	{
		name: "a system that nobody knows", meanwhile: (*rescueHost).reinstalled,
		says:  "It is not in the rescue system any more: " + strangerText + ". Look at it, then install again",
		state: v1alpha1.WaitingNotThere, clean: "unknown",
	},
	{
		name: "a system that takes no SSH connection", meanwhile: func(d *rescueHost) { d.counted(func() error { return syscall.ECONNREFUSED }) },
		says:  "The rescue system does not answer: ",
		state: v1alpha1.WaitingNotThere, runs: v1alpha1.WaitingRunsUnknown, clean: "unknown", looks: thereSilent,
	},
	{
		name: "the account has another key", meanwhile: func(d *rescueHost) { d.setKey(d.key.Namespace, false) },
		says:  "It does not wait ready any more: " + otherKeyText,
		state: v1alpha1.WaitingNotThere, runs: v1alpha1.WaitingRunsRescue, clean: "true",
	},
	{
		name: "meshi has no network", meanwhile: func(d *rescueHost) { d.counted(func() error { return syscall.ENETUNREACH }) },
		says:  "Meshi could not look at it in the rescue system that it is in: ",
		state: v1alpha1.WaitingReady, clean: "true", looks: thereSilent,
	},
}

// TestInstallKeepEndsThere: nothing answers in the rescue system that the server
// waits in, or something else does than its own system. The install ends, and
// nothing resets the server or asks the ISP for it: what runs there may be a
// system with the data mounted. The message says what a person can do. It is the
// same where meshi stops in between.
func TestInstallKeepEndsThere(t *testing.T) {
	s := needSuite(t)
	run := func(t *testing.T, typ v1alpha1.ProviderType, n, stop int) *rescueHost {
		t.Helper()
		tc := keepEndsThere[n]
		d, decision, before := s.keepWaiting(t, typ)
		tc.meanwhile(d)
		effects, start := d.srv.Effects(), d.clock.Now()
		d.stopWrite = stop
		d.install(decision)
		checked := time.Duration(0)
		h := d.until("", func(*v1alpha1.MeshiHost) bool {
			checked = d.clock.Now().Sub(start)
			return false
		})
		op, w := h.Status.LastOperation, h.Status.Waiting
		if !endedInCheck(op) || !strings.HasPrefix(op.Message, "Nothing was written and node-1 was not restarted. "+tc.says) {
			t.Errorf("ended %s at %s, cleanup %+v: %s", op.State, op.Step, op.Cleanup, op.Message)
		}
		if w.State != tc.state || w.Runs != tc.runs || cleanWord(w.Clean) != tc.clean {
			t.Errorf("the host says %+v", w)
		}
		if checked < tc.looks || checked > tc.looks+time.Minute {
			t.Errorf("it ended after %s, want %s", checked, tc.looks)
		}
		if got := d.srv.Effects(); !slices.Equal(got, effects) || len(d.changes()) != 0 || !tc.power && d.requests != 0 {
			t.Errorf("the server saw %q; the ISP was asked %q", got, d.calls)
		}
		d.expectDataKept(before)
		d.expectNotHeld(h)
		return d
	}
	for n, tc := range keepEndsThere {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d := run(t, typ, n, 0)
				if typ != robotType {
					return
				}
				for stop := 1; stop <= d.writes; stop++ {
					t.Run(fmt.Sprintf("meshi stops after write %d", stop), func(t *testing.T) {
						t.Parallel()
						run(t, typ, n, stop)
					})
				}
			})
		}
	}
}

// TestInstallKeepOffThere: a server that waited in the rescue system is off at
// the ISP. The first install ends and says so, as nobody knows what ran there. A
// second one, which somebody asks for who knows that, finds nothing to shut down;
// and one for a server that somebody switched on shuts it down.
func TestInstallKeepOffThere(t *testing.T) {
	s := needSuite(t)
	for name, on := range map[string]bool{"install again": false, "switched on before": true} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				d.srv.PowerOff()
				d.install(decision)
				d.run("")
				want := []string{"arm", "power-on", "entry", "install", "reboot"}
				if typ == cloudType {
					want[1] = "reset"
				}
				if on {
					d.srv.PowerOn()
					d.expectServer(installtest.SystemRunning)
					want = []string{"arm", "shutdown", "reset", "entry", "install", "reboot"}
				}
				effects := d.srv.Effects()
				d.clock.Add(time.Minute)
				req := d.keepAgain(decision)
				h := d.run("")
				d.expectKeptData(h, req, before)
				if got := d.srv.Effects()[len(effects):]; !slices.Equal(got, want) {
					t.Errorf("the server saw %q, want %q", got, want)
				}
				d.expectNoHardCut()
			})
		}
	}
}

// keepFails are the ways in which an install that keeps the data ends without a
// new system, once it started in the rescue system that the server waits in.
var keepFails = []struct {
	name string
	at   string
	fail func(*rescueHost)
	// left is what the host says, "" where the server waits on; runs is the
	// system that runs then, and note is in the message.
	left, runs, note string
}{
	{"cancelled in the check", v1alpha1.StepCheck, (*rescueHost).removeRequestOf, "", installtest.SystemRescue, ""},
	{"cancelled before the look", v1alpha1.StepLook, (*rescueHost).removeRequestOf, "", installtest.SystemRescue, staysThereNote},
	{"cancelled before the jump", v1alpha1.StepLoadImage, (*rescueHost).removeRequestOf, "", installtest.SystemRescue, staysThereNote},
	{"ump's entry script cannot be fetched", v1alpha1.StepLoadImage, entryEnds(installtest.FetchFail), "", installtest.SystemRescue, staysThereNote},
	{"too little memory", v1alpha1.StepLoadImage, entryEnds(installtest.Refuse), "", installtest.SystemRescue, staysThereNote},
	{"ump's entry script fails", v1alpha1.StepLoadImage, entryEnds(installtest.Fail), "", installtest.SystemRescue, staysThereNote},
	{"the connection ends each time", v1alpha1.StepLoadImage, entryEnds(installtest.LoseConnection), "", installtest.SystemRescue, "; the server still waits in the rescue system"},
	{"cancelled as it jumps", v1alpha1.StepLoadImage, func(d *rescueHost) {
		var once sync.Once
		d.srv.Configure(func(o *installtest.Options) {
			before := o.Effect
			o.Effect = func(name string) {
				if before(name); name == "entry" {
					once.Do(d.withdrawMeanwhile)
				}
			}
		})
	}, "was cancelled, and " + leftInSome, installtest.SystemImage, inSomeNote + "; " + mayHaveRun},
	{"cancelled in ump's rescue system", v1alpha1.StepCheckDisks, (*rescueHost).removeRequestOf, "was cancelled, and " + leftInImage, installtest.SystemImage, inImageNote + "; " + asItWas},
	{"cancelled before the decision is taken", v1alpha1.StepTakeDecision, (*rescueHost).removeRequestOf, "was cancelled, and " + leftInImage, installtest.SystemImage, inImageNote + "; " + asItWas},
	{"another machine", v1alpha1.StepCheckDisks, (*rescueHost).otherServer, "failed, and " + leftInImage, installtest.SystemImage, inImageNote + "; " + asItWas},
	{"the installer refuses", v1alpha1.StepRunInstaller, installerEnds(installtest.Refuse), "failed, and " + leftInImage, installtest.SystemImage, inImageNote + "; " + asItWas},
	{"the installer fails", v1alpha1.StepRunInstaller, installerEnds(installtest.Fail), "failed, and its disks may be half-written", installtest.SystemImage, staysNote},
}

// TestInstallKeepOnWaitingFails: an install that keeps the data fails, or
// somebody cancels it, on a server that waited in the rescue system. Before the
// jump the server waits on as before, and its disks are not held there any more.
// After it the old system and its data are as they were, nothing starts the
// server, and a person starts it from its disks, or has it wait again: then the
// next install starts there. That is only so where meshi saw ump's rescue system
// answer; else the server has to start from its disks. Where the installer began to write, the server
// stays where what it saved of the old system is, and the next one goes on there.
func TestInstallKeepOnWaitingFails(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, tc := range keepFails {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				was, effects := d.host().Status.Waiting, d.srv.Effects()
				d.install(decision)
				d.run(tc.at)
				tc.fail(d)
				h := d.run("")
				op, w := h.Status.LastOperation, h.Status.Waiting
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.note) || strings.Contains(op.Message, startedOwn) {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				if got := d.srv.System(); got != tc.runs || d.srv.Count("reset") != 0 || d.srv.Count("arm") != 1 || d.requests != 0 {
					t.Errorf("the server runs %s (%q); the ISP was asked %q", got, d.srv.Effects(), d.calls)
				}
				d.expectTruth(h)
				d.expectDataKept(before)
				d.srv.Configure(func(o *installtest.Options) { o.Entry, o.Install = installtest.Succeed, installtest.Succeed })
				if tc.left == "" {
					d.expectStillWaits(h, was, before, effects)
				} else if w.State != v1alpha1.WaitingNotThere || !strings.HasSuffix(w.Message, tc.left) {
					t.Errorf("the host says %+v", w)
				}
				if tc.name == "another machine" {
					return
				}
				want := fromThere
				switch written := tc.name == "the installer fails"; {
				case written:
					if h.Spec.Hold == nil || h.Spec.Hold.Reason != v1alpha1.HoldInstall || !v1alpha1.HalfWritten(h) {
						t.Errorf("the hold is %+v", h.Spec.Hold)
					}
					want = []string{"install", "reboot"}
				case tc.left != "":
					d.expectNotHeld(h)
					clean := map[bool]string{true: "true", false: "unknown"}[strings.HasSuffix(tc.left, leftInImage)]
					if got := sameThings(before, d.srv.Disks(), replacedVolumes); !slices.Equal(got, replacedVolumes) || cleanWord(w.Clean) != clean {
						t.Errorf("unchanged are only %q; the host says %+v", got, w)
					}
					if clean != "true" {
						d.refusesToKeep(decision)
						d.keepsFromDisks(decision)
						return
					}
					d.clock.Add(time.Minute)
					d.move(v1alpha1.ThenWait)
					if h = d.run(""); !v1alpha1.KeepsThere(h) {
						t.Fatalf("moved there again: %s: %+v", h.Status.LastOperation.Message, h.Status.Waiting)
					}
				}
				effects = d.srv.Effects()
				d.clock.Add(time.Minute)
				req := d.keepAgain(decision)
				h = d.run("")
				d.expectKeptData(h, req, before)
				if got := d.srv.Effects()[len(effects):]; !slices.Equal(got, want) {
					t.Errorf("the install again: the server saw %q, want %q", got, want)
				}
			})
		}
	}
}

// TestInstallKeepThenFromDisks: after an install that ended in ump's rescue system
// with nothing written, the server starts from its disks as before, and an install
// then shuts it down.
func TestInstallKeepThenFromDisks(t *testing.T) {
	s := needSuite(t)
	d, decision, before := s.keepWaiting(t, robotType)
	d.install(decision)
	d.run(v1alpha1.StepCheckDisks)
	d.removeRequest()
	d.run("")
	d.clock.Add(time.Minute)
	d.move(v1alpha1.ThenBack)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	d.expectServer(installtest.SystemRunning)
	effects := d.srv.Effects()
	d.clock.Add(time.Minute)
	req := d.keepAgain(decision)
	d.expectKeptData(d.run(""), req, before)
	if got, want := d.srv.Effects()[len(effects):], []string{"arm", "shutdown", "reset", "entry", "install", "reboot"}; !slices.Equal(got, want) {
		t.Errorf("the server saw %q, want %q", got, want)
	}
}

// TestInstallKeepWaitingRestarts stops meshi after each write and each request of
// an install that keeps the data and starts in the rescue system: the next one
// goes on. ump's entry script goes out again only where nobody knows whether it
// did, the disks are asked for before each time, and nothing shuts down or resets
// the server.
func TestInstallKeepWaitingRestarts(t *testing.T) {
	s := needSuite(t)
	d, decision, before := s.keepWaiting(t, robotType)
	req := d.install(decision)
	d.expectKeptData(d.run(""), req, before)
	stops := d.stops(1)
	if len(stops) < 14 {
		t.Fatalf("%d places to stop at", len(stops))
	}
	stops["as it jumps"] = func(d *rescueHost) { d.stopEffect = "entry 1" }
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, robotType)
			effects := d.srv.Effects()
			stop(d)
			req := d.install(decision)
			h := d.run("")
			d.expectStopped()
			d.expectKeptData(h, req, before)
			d.expectNewSystem(h, effects, fromThere...)
			if holds := slices.DeleteFunc(slices.Clone(d.useCalls), func(c string) bool { return c != inspect.HoldDisksCommand }); len(holds) < len(d.srv.Entries()) {
				t.Errorf("ump's entry script ran %d times, and the disks were asked for %d times before", len(d.srv.Entries()), len(holds))
			}
			if got := d.changes(); len(got) != 0 {
				t.Errorf("the ISP was asked %q", got)
			}
		})
	}
}

// TestInstallKeepCancelRestarts cancels an install that keeps the data at each
// write up to the installer, and stops meshi right then: the server is where it
// was, or in ump's rescue system, and its disks are as before.
func TestInstallKeepCancelRestarts(t *testing.T) {
	s := needSuite(t)
	d, decision, _ := s.keepWaiting(t, robotType)
	d.install(decision)
	d.run(v1alpha1.StepRunInstaller)
	writes := d.writes
	for n := 1; n <= writes; n++ {
		t.Run(fmt.Sprintf("at write %d", n), func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, robotType)
			was, effects := d.host().Status.Waiting, d.srv.Effects()
			d.stopWrite = n
			d.install(decision)
			h := d.until("", func(*v1alpha1.MeshiHost) bool {
				if d.stopped && d.host().Annotations[v1alpha1.AnnotationOperation] != "" && d.srv.Count("install") == 0 {
					d.removeRequest()
				}
				return false
			})
			op := h.Status.LastOperation
			switch d.srv.System() {
			case installtest.SystemRescue:
				d.expectStillWaits(h, was, before, effects)
			case installtest.SystemImage:
				if !v1alpha1.StillInRescue(h) || d.holds() {
					t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, h.Status.Waiting)
				}
				d.expectNotHeld(h)
			default:
				t.Errorf("ended %s: %s; the server runs %s", op.State, op.Message, d.srv.System())
			}
			if op.State != v1alpha1.OperationFailed || d.srv.Count("install") != 0 || d.srv.Count("reset") != 0 {
				t.Errorf("ended %s: %s; the server saw %q", op.State, op.Message, d.srv.Effects())
			}
			d.expectDataKept(before)
			d.expectTruth(h)
		})
	}
}

// TestInstallKeepWrittenLeft: the installer began to write, and what it saved of
// the old system lies in the memory of ump's rescue system. Once somebody released
// the host and took the server out of that and into the ISP's, no install that
// keeps the data starts there, and nobody is told to start the server from its
// disks. Switched off, the next one goes on, where the installer finds what it
// saved on the old root.
func TestInstallKeepWrittenLeft(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, typ)
			installerEnds(installtest.Fail)(d)
			d.install(decision)
			d.run("")
			installerEnds(installtest.Succeed)(d)
			d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
			d.clock.Add(time.Minute)
			d.move(v1alpha1.ThenWait)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) {
				t.Fatalf("moved there again: %s: %s; %+v", op.State, op.Message, h.Status.Waiting)
			}
			d.expectVerdict(v1alpha1.DecisionDecided, v1alpha1.DisksFreeKeepsData, "an earlier install may have left its disks half-written")
			d.readsThere()
			effects := d.srv.Effects()
			refused := func(when string) {
				t.Helper()
				d.clock.Add(time.Minute)
				d.keepAgain(decision)
				op := d.run("").Status.LastOperation
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, v1alpha1.ThenOffAndInstall) || strings.Contains(op.Message, "start it from its disks") {
					t.Errorf("%s: ended %s: %s", when, op.State, op.Message)
				}
				d.expectEffects(effects...)
				d.expectDataKept(before)
			}
			refused("it waits")
			d.srv.Cut(24 * time.Hour)
			refused("nothing answers")
			d.srv.Cut(0)
			if typ == cloudType {
				d.rebootRefused()
				refused("a restart was refused")
				d.srv.PowerOff()
			} else {
				// (the host says that it waits there)
				d.srv.PowerOff()
				d.clock.Add(time.Minute)
				d.keepAgain(decision)
				if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "It is off, and the rescue system went with its power: install again") {
					t.Errorf("off: ended %s: %s", op.State, op.Message)
				}
			}
			d.clock.Add(time.Minute)
			req := d.keepAgain(decision)
			h = d.run("")
			d.expectInstalled(h, req)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepWaitingDisksChanged: the disks are not as decided any more, or
// the installer would do another thing with them. Seen in the rescue system that
// the server waits in, nothing is loaded, and the server waits on. Seen after the
// jump, it stays in ump's rescue system. Nothing restarts it, and nothing is
// written.
func TestInstallKeepWaitingDisksChanged(t *testing.T) {
	s := needSuite(t)
	drop := func(d *rescueHost) {
		d.changeSurvey(func(s *umpdisks.Survey) {
			s.Things = slices.DeleteFunc(s.Things, func(t umpdisks.Thing) bool { return t.Name == "data/backup" })
		})
	}
	const jumped = "Nothing was written. node-1 stays in ump's rescue system. Since anna decided: "
	for _, tc := range []struct {
		name, at string
		change   func(*rescueHost)
		says     string
	}{
		{"before the install", "", drop, "Nothing was written and node-1 was not restarted. Since anna decided: data/backup"},
		{"before the look", v1alpha1.StepLook, drop, "Nothing was written and node-1 was not restarted. Since anna decided: data/backup"},
		{"after the jump", v1alpha1.StepCheckDisks, drop, jumped + "data/backup"},
		{"an installer that would format a volume", "", func(d *rescueHost) {
			d.srv.Configure(func(o *installtest.Options) {
				o.Plan = func(plan map[string]any) {
					plan["format"] = append(plan["format"].([]any), map[string]any{
						"device": "/dev/data/pg", "filesystem": "ext4", "mountpoint": "/var/lib/postgresql", "how": "mkfs", "subvolume": "", "was": "xfs", "label": "", "size_mb": 1000 << 10,
						"uuid": "00000000-0000-4000-8000-000000000001",
					})
				}
			})
		}, jumped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision, _ := s.keepWaiting(t, robotType)
			was, effects := d.host().Status.Waiting, d.srv.Effects()
			if tc.at == "" {
				tc.change(d)
			}
			d.install(decision)
			if tc.at != "" {
				d.run(tc.at)
				tc.change(d)
			}
			before := d.srv.Disks()
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, tc.says) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if !strings.HasPrefix(tc.says, jumped) {
				d.expectStillWaits(h, was, before, effects)
				return
			}
			d.expectEffects(append(effects, "entry")...)
			d.expectDataKept(before)
			d.expectNotHeld(h)
			d.expectTruth(h)
			if !strings.HasSuffix(h.Status.LastOperation.Message, asItWas) || !v1alpha1.StillInRescue(h) || cleanWord(h.Status.Waiting.Clean) != "true" {
				t.Errorf("ended: %s; the host says %+v", h.Status.LastOperation.Message, h.Status.Waiting)
			}
		})
	}
}

// TestInstallKeepWaitingRequired: in an account that requires its servers to wait
// in the rescue system, a decision that keeps the data leaves a host Available
// where the install can start there, and Pending with what to do where it cannot:
// the old system did not shut down, or nobody knows.
func TestInstallKeepWaitingRequired(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name   string
		clean  *bool
		phase  v1alpha1.HostPhase
		reason string
	}{
		{"shut down", new(true), v1alpha1.HostAvailable, "its data is to be kept: it can be installed from the rescue system that it waits in, not claimed"},
		{"reset", new(false), v1alpha1.HostPending, "its data is to be kept, and an install cannot start in the rescue system: its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: " + v1alpha1.ThenInstall},
		{"nobody knows", nil, v1alpha1.HostPending, "its data is to be kept, and an install cannot start in the rescue system: nobody knows whether its old system was shut down cleanly: " + v1alpha1.ThenInstall},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision, before := s.keepWaiting(t, robotType)
			d.s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = requires(true) })
			d.setClean(tc.clean)
			d.once()
			h := d.host()
			if h.Status.Phase != tc.phase {
				t.Errorf("the host is %s: %+v", h.Status.Phase, h.Status.Conditions)
			}
			expectFree(t, h, metav1.ConditionFalse, v1alpha1.DisksFreeKeepsData, tc.reason, v1alpha1.DecisionDecided)
			if tc.phase != v1alpha1.HostAvailable {
				return
			}
			req := d.keepAgain(decision)
			d.expectKeptData(d.run(""), req, before)
		})
	}
}

// TestInstallKeepDecidedThere: the look that the decision comes from is one in the
// rescue system: nothing but that is needed for a person to decide there.
func TestInstallKeepDecidedThere(t *testing.T) {
	s := needSuite(t)
	d, _ := s.waitingInstallHost(t, robotType, umpdisks.Wish{Way: umpdisks.WayErase}, installtest.LVMSurvey())
	kept := d.s.hostDisks(t, d.key)
	survey, ok := hostdisks.Decode(kept.Status.Survey)
	if !ok {
		t.Fatal("the look cannot be read")
	}
	if kept.Status.Survey.From != v1alpha1.DisksFromRescue {
		t.Errorf("the look is from %s", kept.Status.Survey.From)
	}
	if decision, plan := hostdisks.Make(survey, umpdisks.Wish{Way: umpdisks.WayKeep}, umpdisks.Machine{}); decision == nil {
		t.Errorf("nobody can decide to keep the data: %+v", plan.Problems)
	}
}

// readsThere has the rescue system answer a login that takes it for the server's
// own system: an inspection, and a look at the disks that are there.
func (d *rescueHost) readsThere() {
	d.readable()
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line == inspect.LookCommand {
				c.Line = umpdisks.Command
				return 0, false
			}
			return exec(c)
		}
	})
}

// rebootRefused has somebody ask for a restart of a server that waits, which the
// ISP does not take: nobody knows any more whether the server is there.
func (d *rescueHost) rebootRefused() {
	d.t.Helper()
	fail := fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusBadGateway, Times: 1}
	if d.typ == cloudType {
		fail.Path = "/servers/*/actions/re*"
		d.cloud.Fail(fail)
	} else {
		d.robot.Fail(fail)
	}
	d.clock.Add(time.Minute)
	d.ask(v1alpha1.ActionReboot, nil)
	if w := d.run("").Status.Waiting; w.Runs != v1alpha1.WaitingRunsLeaving || w.Clean != nil {
		d.t.Fatalf("after the restart that was refused the host says %+v", w)
	}
	d.expectServer(installtest.SystemRescue)
}

// TestInstallKeepLeaving: somebody asked for a restart that the ISP refused, and
// the server still runs the rescue system. Nobody knows any more how its old system
// ended: it may run at any moment. An install that keeps the data does not take the
// rescue system for that one, whether its host key was recorded or not, and halts
// and resets nothing.
func TestInstallKeepLeaving(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, known := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, its own host key is recorded: %t", typ, known), func(t *testing.T) {
				t.Parallel()
				d, decision, before := s.keepWaiting(t, typ)
				d.readsThere()
				if !known {
					d.setStatus(ownKeyUnknown)
				}
				d.rebootRefused()
				effects := d.srv.Effects()
				d.clock.Add(time.Minute)
				d.keepAgain(decision)
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(strings.Split(op.Message, "; cleanup")[0], v1alpha1.ThenInstall) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectEffects(effects...)
				d.expectDataKept(before)
				d.expectNotHeld(h)
			})
		}
	}
}
