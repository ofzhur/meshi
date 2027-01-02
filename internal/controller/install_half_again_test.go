// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of an install again on a server that still runs the rescue system in which an
// earlier one failed while it wrote. meshi never saw a system of the server's own, as of
// one that came blank or in the rescue system: so it takes that rescue system for it, which
// lets the look before the restart in. Where meshi knows the server's own host key, that
// system refuses the login (TestInstallAfterHalfWritten).

// halfHost is such a server, for the machine of a cluster that has claimed it, or for a
// person: then machine is nil.
type halfHost struct {
	*rescueHost
	machine  *clusterHost
	decision *v1alpha1.DiskDecision
}

// halfHost makes one where nothing was installed yet: on empty disks that nobody decided
// about, on those that a person decided to erase, or on one of two.
func (s *testSuite) halfHost(t *testing.T, machine bool, on string) *halfHost {
	t.Helper()
	wish, ok := map[string]*umpdisks.Wish{"empty disks": nil, "disks to erase": &eraseWish, "one disk": &firstDisk}[on]
	if !ok {
		t.Fatalf("no host with %s", on)
	}
	setup, d := rescueSetup{typ: robotType, host: ownKeyUnknown}, &halfHost{}
	if machine {
		d.machine, d.decision = s.clusterHost(t, setup, wish)
		d.rescueHost = d.machine.rescueHost
	} else {
		d.rescueHost = s.installHost(t, setup)
		if wish == nil {
			if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
		}
		if d.keepSurvey(); wish != nil {
			d.decision = d.decideInstall(d.wishFor(*wish))
		}
	}
	d.saysInMemory()
	return d
}

// saysInMemory has the ISP's rescue system answer a login that takes it for the server's own
// system, as ump's does (installHost).
func (d *rescueHost) saysInMemory() {
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			switch {
			case c.System != installtest.SystemRescue:
			case c.Line == inspect.LookCommand:
				inspecttest.LookInMemory(c)
				return 0, false
			case c.Line == inspect.Command:
				_, _ = io.Copy(io.Discard, c.Stdin)
				_, _ = io.WriteString(c.Stdout, inspecttest.InMemory(d.output))
				return 0, true
			}
			return exec(c)
		}
	})
}

// asks requests the install, and again with the decision that the first one went by.
func (d *halfHost) asks() v1alpha1.OperationRequest {
	d.t.Helper()
	if d.machine != nil {
		return d.machine.tries(d.decision)
	}
	if k := d.s.hostDisks(d.t, d.key); k.Spec.Decision != nil {
		d.decision = k.Spec.Decision
	}
	return d.install(d.decision)
}

// note is what a message says where the disks may be half-written.
func (d *halfHost) note() string {
	if d.machine != nil {
		return "the disks may be half-written: its cluster installs again, or release it once the claim is gone"
	}
	return halfNote
}

// fails has an install fail once its installer began to write. The next one's goes through.
func (d *halfHost) fails() v1alpha1.OperationRequest {
	d.t.Helper()
	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Fail })
	wrote := d.srv.Count("install")
	req := d.asks()
	h := d.run("")
	op := h.Status.LastOperation
	if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "Writing had begun: ") || !strings.HasSuffix(op.Message, d.note()) || d.srv.Count("install") != wrote+1 {
		d.t.Fatalf("install %d ended %s at %s: %s", wrote+1, op.State, op.Step, op.Message)
	}
	d.expectServer(installtest.SystemImage)
	if hold := h.Spec.Hold; !v1alpha1.HalfWritten(h) || hold.OperationID != req.ID {
		d.t.Errorf("hold %+v, installs %+v", h.Spec.Hold, h.Status.Installs)
	}
	d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
	d.clock.Add(time.Minute)
	d.once()
	return req
}

// goesThrough has an install go through. Its look before the restart finds the disks as
// decided, and what meshi keeps of it names no system on a server that has none.
func (d *halfHost) goesThrough() {
	d.t.Helper()
	req := d.asks()
	h := d.until("the restart", func(h *v1alpha1.MeshiHost) bool {
		return h.Status.LastOperation.Step == v1alpha1.StepEnterProviderRescue
	})
	kept := d.s.hostDisks(d.t, d.key).Status
	survey, ok := hostdisks.Decode(kept.Survey)
	if !ok || kept.Survey.OperationID != req.ID || slices.ContainsFunc(survey.Systems, func(y umpdisks.System) bool { return y.Running }) ||
		kept.LastCheck == nil || kept.LastCheck.OperationID != req.ID || kept.LastCheck.Result != v1alpha1.DiskCheckSame {
		d.t.Errorf("before the restart meshi keeps %+v, and the check %+v", kept.Survey, kept.LastCheck)
	}
	if on := h.Status.Disks; on.Decision != v1alpha1.DecisionDecided || strings.Contains(on.Sentence, "Debian 13") {
		d.t.Errorf("before the restart the host says %+v", on)
	}
	h = d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		d.t.Fatalf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	d.expectServer(installtest.SystemInstalled)
	if kept := d.s.hostDisks(d.t, d.key); kept.Spec.Decision != nil || kept.Status.Written != nil {
		d.t.Errorf("after the install: decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
	}
}

// inspects has somebody look at the server.
func (d *halfHost) inspects() {
	d.t.Helper()
	d.ask(v1alpha1.ActionInspect, nil)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "the server runs from memory, as a rescue system does") {
		d.t.Errorf("the inspection ended %s: %s", op.State, op.Message)
	}
	d.clock.Add(time.Second)
}

// rescuedAgain is what somebody does at the ISP with a server whose disks are half-written:
// it is reset into the ISP's rescue system, with the account's key.
func (d *rescueHost) rescuedAgain() {
	d.t.Helper()
	d.srv.Record(install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseArm, Started: true, Rescue: &install.Rescue{Armed: true}})
	if _, err := d.srv.Arm([]string{d.pub.Line}); err != nil {
		d.t.Fatal(err)
	}
	d.srv.Reset()
	d.expectServer(installtest.SystemRescue)
}

// setDisks changes what is on the server's disks.
func (d *rescueHost) setDisks(change func(*umpdisks.Survey)) {
	d.t.Helper()
	survey := d.srv.Disks()
	change(survey)
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
}

// onDisk puts a file system on a partition of a disk, which has the table of somebody who
// made it by hand.
func onDisk(survey *umpdisks.Survey, disk *umpdisks.Disk) {
	disk.Table, disk.Samples, disk.Word = "6c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e", "", ""
	underTable(survey, disk)
}

// underTable puts it there, and the disk keeps its table.
func underTable(survey *umpdisks.Survey, disk *umpdisks.Disk) {
	survey.Things = append(survey.Things, umpdisks.Thing{
		Key: "by-hand", On: []string{disk.Key}, Kind: umpdisks.KindPartition, Name: disk.Name + "p9", Holds: "ext4", Label: "mail",
		Start: 200 << 30, Size: 20 << 30, Used: 9 << 30,
		Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "2e4f6a8b-0c1d-4e2f-8a3b-4c5d6e7f8091"}},
		Place:    []umpdisks.Identity{{Kind: umpdisks.IDPartition, Value: "8f7e6d5c-4b3a-4291-8e0f-1a2b3c4d5e6f"}},
	})
}

// mounts has somebody mount a partition in the rescue system that runs, until unmount.
func (d *rescueHost) mounts(partition string) (unmount func()) {
	var was func(*installtest.Command) (int, bool)
	d.srv.Configure(func(o *installtest.Options) {
		was = o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line == inspect.LookCommand && (c.System == installtest.SystemImage || c.System == installtest.SystemRescue) {
				c.Stdout = mounting{c.Stdout, partition}
			}
			return was(c)
		}
	})
	return func() { d.srv.Configure(func(o *installtest.Options) { o.Exec = was }) }
}

// mounting puts the mount into the answer to a look, which the Machine writes at once.
type mounting struct {
	io.Writer
	partition string
}

var mountsSection = regexp.MustCompile(`(?m)^[0-9a-f]+ mounts\n`)

func (w mounting) Write(answer []byte) (int, error) {
	text := string(answer)
	if dev := regexp.MustCompile(`(?m)^dev\t` + w.partition + `\tdev=(\S+)`).FindStringSubmatch(text); dev != nil {
		text = mountsSection.ReplaceAllString(text, "${0}mount\t"+dev[1]+"\text4\t/\t/mnt\t/dev/"+w.partition+"\t-\n")
	}
	_, err := io.WriteString(w.Writer, text)
	return len(answer), err
}

// cutOff leaves of what is on the written disk what an installer leaves that was killed while
// it wrote an image: no partition table, and bytes that nobody can tell.
func cutOff(survey *umpdisks.Survey) {
	disk := &survey.Disks[0]
	disk.Table, disk.Samples, disk.Word = "", "", ""
	survey.Things = slices.DeleteFunc(survey.Things, func(x umpdisks.Thing) bool { return slices.Contains(x.On, disk.Key) })
	survey.Things = append(survey.Things, umpdisks.Thing{Key: "bytes", On: []string{disk.Key}, Kind: umpdisks.KindWholeDisk, Name: disk.Name, Holds: umpdisks.HoldsBytes, Size: disk.Size, Used: -1})
}

// TestInstallHalfAgain: an install fails while it writes, once, twice or three times, for a
// person and for the machine of a cluster. The next one goes through with the same decision,
// whatever that allows. Of a machine's third one the host says what it says of the first: the
// machine gives up (internal/clusters).
func TestInstallHalfAgain(t *testing.T) {
	s := needSuite(t)
	for _, machine := range []bool{false, true} {
		for _, on := range []string{"empty disks", "disks to erase", "one disk"} {
			for n := 1; n <= 3; n++ {
				if n == 3 && !machine {
					continue // (nothing counts a person's)
				}
				t.Run(fmt.Sprintf("%s, %s, failed %d times", whose(machine), on, n), func(t *testing.T) {
					t.Parallel()
					d := s.halfHost(t, machine, on)
					for i := range n {
						if req := d.fails(); machine {
							d.machine.expectHalf(d.host(), req)
						}
						if i == 0 {
							d.setDisks(cutOff)
						}
					}
					if n < 3 {
						d.goesThrough()
					}
				})
			}
		}
	}
}

func whose(machine bool) string {
	if machine {
		return "a machine"
	}
	return "a person"
}

// TestInstallHalfAgainElsewhere: the rescue system that runs as the install is asked for again
// is not the one in which the installer failed: the new system was written, and nobody started
// it; another install ended before it wrote, in the ISP's rescue system or in ump's; or
// somebody started the ISP's.
func TestInstallHalfAgainElsewhere(t *testing.T) {
	s := needSuite(t)
	// ended is an install that somebody withdraws at a step.
	ended := func(d *halfHost, step, system string) {
		d.asks()
		d.run(step)
		d.withdraw()
		if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed || !v1alpha1.HalfWritten(d.host()) {
			d.t.Errorf("ended %s: %s", op.State, op.Message)
		}
		d.expectServer(system)
		d.clock.Add(time.Minute)
		d.once()
	}
	for _, machine := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			meets func(d *halfHost)
		}{
			{"the new system was not started", func(d *halfHost) { ended(d, v1alpha1.StepBootFromDisks, installtest.SystemImage) }},
			{"another one ended in the ISP's rescue system", func(d *halfHost) {
				d.fails()
				ended(d, v1alpha1.StepLoadImage, installtest.SystemRescue)
			}},
			{"another one ended in ump's", func(d *halfHost) {
				d.fails()
				ended(d, v1alpha1.StepCheckDisks, installtest.SystemImage)
			}},
			{"somebody started the ISP's", func(d *halfHost) {
				d.fails()
				d.rescuedAgain()
			}},
		} {
			t.Run(whose(machine)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d := s.halfHost(t, machine, "disks to erase")
				tc.meets(d)
				d.goesThrough()
			})
		}
	}
}

// TestInstallHalfAgainChanged: between the two installs somebody changed the disks, or the
// server, or uses a disk. The look before the restart refuses it, and somebody who works in
// that rescue system keeps it. Where nobody lets meshi in there, the look in the rescue
// system that the second install starts refuses the same, but for what was mounted: a
// restart ends that. Nothing is written. Once everything is as the first install left it,
// and somebody looked, the decision holds again.
func TestInstallHalfAgainChanged(t *testing.T) {
	s := needSuite(t)
	const inUmps, inISPs, later = "in ump's rescue system", "in the ISP's", "after the restart"
	for _, machine := range []bool{false, true} {
		for _, in := range []string{inUmps, inISPs, later} {
			for _, tc := range []struct {
				name   string
				change func(*umpdisks.Survey)
			}{
				{"a partition table written by hand", func(survey *umpdisks.Survey) { onDisk(survey, &survey.Disks[0]) }},
				{"a partition made by hand and mounted", func(survey *umpdisks.Survey) { underTable(survey, &survey.Disks[0]) }},
				{"a disk exchanged", func(survey *umpdisks.Survey) {
					disk := &survey.Disks[0]
					survey.Things = slices.DeleteFunc(survey.Things, func(x umpdisks.Thing) bool { return slices.Contains(x.On, disk.Key) })
					disk.IDs = []umpdisks.Identity{{Kind: umpdisks.IDEUI, Value: "0025388b01b2c3ff"}, {Kind: umpdisks.IDSerialNVMe, Value: "s675nx0t999999"}}
					onDisk(survey, disk)
				}},
				{"a disk put in", func(survey *umpdisks.Survey) { archiveSurvey(survey) }},
				{"another mainboard", func(survey *umpdisks.Survey) {
					survey.Machine.Serial, survey.Machine.UUID = "YLXB009999", "0b1c2d3e-4f5a-4b6c-8d7e-8f9a0b1c2d3e"
				}},
			} {
				mounted := tc.name == "a partition made by hand and mounted"
				switch {
				case tc.name == "a disk put in" && !machine:
					continue // (the decision lists the disks, and leaves another one alone)
				case mounted && in == later:
					continue
				}
				t.Run(strings.Join([]string{whose(machine), tc.name, in}, ", "), func(t *testing.T) {
					t.Parallel()
					on := "disks to erase"
					if machine {
						on = "empty disks"
					}
					d := s.halfHost(t, machine, on)
					first := d.fails()
					left, unmount := d.srv.Disks(), func() {}
					switch in {
					case inISPs:
						d.rescuedAgain()
					case later:
						// (meshi knows the server's own system, and this one is not it)
						d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = d.runningKey() })
					}
					d.setDisks(tc.change)
					if mounted {
						unmount = d.mounts(left.Disks[0].Name + "p9")
					}
					before, effects, system := d.srv.Disks(), d.srv.Effects(), d.srv.System()
					d.asks()
					h := d.run("")
					op, says := h.Status.LastOperation, "Nothing was written and node-1 was not restarted. Since "
					if in == later {
						says = "Nothing was written. node-1 stays in ump's rescue system. Since "
					} else {
						d.expectEffects(effects...)
						d.expectServer(system)
					}
					if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, says) || !strings.HasSuffix(op.Message, d.note()) {
						t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
					}
					after := d.srv.Disks()
					before.Boot, after.Boot = "", ""
					if d.srv.Count("install") != 1 || !reflect.DeepEqual(after, before) {
						t.Errorf("the server saw %q, its disks were %+v\nand are %+v", d.srv.Effects(), before, after)
					}
					if hold := h.Spec.Hold; !v1alpha1.HalfWritten(h) || hold.OperationID != first.ID {
						t.Errorf("hold %+v", hold)
					}
					d.expectVerdict(v1alpha1.DecisionChanged, v1alpha1.DisksFreeChanged, "the disks changed since ")

					if err := d.srv.SetDisks(left); err != nil {
						t.Fatal(err)
					}
					unmount()
					d.setStatus(ownKeyUnknown)
					d.inspects()
					d.expectVerdict(v1alpha1.DecisionDecided, v1alpha1.DisksFreeDecided, "decided by ")
					d.goesThrough()
				})
			}
		}
	}
}

// TestInspectHalfWritten: somebody looks at the server between two installs, as a person does
// who wants to know why the first one failed. What that one wrote is no change of the disks,
// nor is the rescue system that it left: the decision holds, and the next install goes through.
// A disk with another partition table is one.
func TestInspectHalfWritten(t *testing.T) {
	s := needSuite(t)
	for _, machine := range []bool{false, true} {
		for _, on := range []string{"empty disks", "disks to erase", "one disk"} {
			t.Run(whose(machine)+", "+on, func(t *testing.T) {
				t.Parallel()
				d := s.halfHost(t, machine, on)
				d.fails()
				left := d.srv.Disks()
				d.inspects()
				d.expectVerdict(v1alpha1.DecisionDecided, v1alpha1.DisksFreeDecided, "decided by ")

				d.setDisks(func(survey *umpdisks.Survey) { onDisk(survey, &survey.Disks[0]) })
				d.inspects()
				d.expectVerdict(v1alpha1.DecisionChanged, v1alpha1.DisksFreeChanged, "the disks changed since ")
				effects := d.srv.Effects()
				d.asks()
				if op := d.run("").Status.LastOperation; !failedInCheck(op) || !strings.Contains(op.Message, "the disks changed since ") {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				d.expectEffects(effects...)

				if err := d.srv.SetDisks(left); err != nil {
					t.Fatal(err)
				}
				d.inspects()
				d.goesThrough()
			})
		}
	}
}

// TestLooksAtHalfWritten: what a look at a server with half-written disks makes of the
// decision, by the system that it was made in.
func TestLooksAtHalfWritten(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType, host: ownKeyUnknown, machine: func(o *installtest.Options) { o.Install = installtest.Fail }})
	survey := d.keepSurvey()
	wish := umpdisks.Wish{Way: umpdisks.WayDisks}
	for _, disk := range survey.Disks {
		wish.Disks = append(wish.Disks, umpdisks.DiskWish{Key: disk.Key, Use: map[string]string{"nvme0n1": umpdisks.UseLeave, "sda": umpdisks.UseSystem}[disk.Name]})
	}
	d.install(d.decideInstall(wish))
	if op := d.run("").Status.LastOperation; !strings.Contains(op.Message, halfNote) {
		t.Fatalf("ended %s: %s", op.State, op.Message)
	}
	// on finds what lies on a disk.
	on := func(survey *umpdisks.Survey, disk string) *umpdisks.Thing {
		key := survey.Disks[slices.IndexFunc(survey.Disks, func(x umpdisks.Disk) bool { return x.Name == disk })].Key
		return &survey.Things[slices.IndexFunc(survey.Things, func(x umpdisks.Thing) bool { return slices.Contains(x.On, key) && x.Holds == "ext4" })]
	}
	runs := func(root string) []umpdisks.System {
		return []umpdisks.System{{ID: "debian", Name: "Debian 13", Version: "13", Running: true, Root: root}}
	}
	for _, tc := range []struct {
		name  string
		look  func(*umpdisks.Survey)
		holds bool
	}{
		{"in the rescue system that it was left in", func(survey *umpdisks.Survey) { survey.InMemory, survey.Systems = true, runs("") }, true},
		{"there, and somebody mounted what was written", func(survey *umpdisks.Survey) {
			survey.InMemory, survey.Systems = true, runs("")
			on(survey, "sda").Mounted = true
		}, false},
		{"in a system that does not say what it runs from", func(survey *umpdisks.Survey) { survey.Systems = runs("") }, false},
		{"in the system on the disk that was left alone", func(survey *umpdisks.Survey) { survey.Systems = runs(on(survey, "nvme0n1").Key) }, true},
		{"in a system on the disk that was written", func(survey *umpdisks.Survey) { survey.Systems = runs(on(survey, "sda").Key) }, false},
	} {
		survey := d.srv.Disks()
		survey.From = umpdisks.FromRunning
		tc.look(survey)
		h := d.host()
		d.clock.Add(time.Minute)
		news := d.r.keepLook(context.Background(), d.r.patcher(), h, "look-between", &inspect.Look{Survey: survey}, "")
		d.setStatus(func(h *v1alpha1.MeshiHost) { news.apply(h, d.clock.Now()) })
		t.Log(tc.name)
		if tc.holds {
			d.expectVerdict(v1alpha1.DecisionDecided, v1alpha1.DisksFreeDecided, "decided by anna")
		} else {
			d.expectVerdict(v1alpha1.DecisionChanged, v1alpha1.DisksFreeChanged, "the disks changed since anna decided: ")
		}
	}
}

// TestInstallSomebodysRescue: no install wrote to the disks, and somebody started the ISP's
// rescue system on a server whose own host key meshi does not know. What is on the disks by now
// is compared there, and ends the install before the restart.
func TestInstallSomebodysRescue(t *testing.T) {
	s := needSuite(t)
	d := s.installHost(t, rescueSetup{typ: robotType, host: ownKeyUnknown})
	d.saysInMemory()
	d.keepSurvey()
	decision := d.decideInstall(eraseWish)
	d.rescuedByHand()
	d.setDisks(func(survey *umpdisks.Survey) { onDisk(survey, &survey.Disks[0]) })
	effects := d.srv.Effects()
	d.install(decision)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "Nothing was written and node-1 was not restarted. Since anna decided: ") {
		t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
	}
	d.expectEffects(effects...)
	d.expectNotHeld(h)
	d.expectServer(installtest.SystemRescue)
}
