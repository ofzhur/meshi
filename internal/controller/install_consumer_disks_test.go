// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of what an install for a cluster leaves known of a server's disks: that
// nobody else gets them, which of them the cluster took, and that a volume of the
// provider is none of them.

// disksPatch is a write of the host's MeshiHostDisks: of its status, or of its spec; do
// writes it.
type disksPatch struct {
	status bool
	data   string
	do     func() error
}

// disksPatches has each write of the host's MeshiHostDisks go through write.
func (d *clusterHost) disksPatches(write func(disksPatch) error) {
	through := func(obj client.Object, status bool, patch client.Patch, do func() error) error {
		if _, ok := obj.(*v1alpha1.MeshiHostDisks); !ok {
			return do()
		}
		data, err := patch.Data(obj)
		if err != nil {
			return err
		}
		return write(disksPatch{status: status, data: string(data), do: do})
	}
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			return through(obj, false, patch, func() error { return c.Patch(ctx, obj, patch, opts...) })
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			return through(obj, true, patch, func() error { return c.SubResource(sub).Patch(ctx, obj, patch, opts...) })
		},
	})
	d.restart()
}

// freeAsHoldGoes counts the writes that took a hold off the host, and those of them
// before which the host said that its disks are free.
func (d *clusterHost) freeAsHoldGoes() (gone, free *int) {
	gone, free = new(int), new(int)
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if data, err := patch.Data(obj); err == nil && strings.Contains(string(data), `"hold":null`) {
				if *gone++; !v1alpha1.DisksGated(d.host()) {
					*free++
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	d.restart()
	return gone, free
}

// TestInstallForClusterFreed: a person had said of the server's disks that they may be
// erased, from a look or without one, and freed it for others. A cluster claimed it, and
// its Talos runs there: however the install ends from then on, that decision frees the
// host for nobody. Once the claim ends the host waits for another one, and a second
// machine that installs with the one that it finds is refused.
func TestInstallForClusterFreed(t *testing.T) {
	s := needSuite(t)
	down := apierrors.NewInternalError(errors.New("the store is down"))
	const lookLost, decisionLost = "what is kept of the disks is not written", "the decision is not taken away"
	for _, blind := range []bool{false, true} {
		for _, how := range []string{"it goes through", "withdrawn", "too late", lookLost, lookLost + ", or so it seems", decisionLost, decisionLost + ", or so it seems"} {
			t.Run(fmt.Sprintf("without a look %v, %s", blind, how), func(t *testing.T) {
				t.Parallel()
				d, decision := s.clusterHost(t, rescueSetup{typ: robotType}, &eraseWish)
				d.claimed("")
				if blind {
					d.decideBlind(umpdisks.AllowAnything)
					decision = d.kept().Spec.Decision
				}
				d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision.Free = true })
				d.once()
				if h := d.host(); h.Status.Phase != v1alpha1.HostAvailable || v1alpha1.DisksFreeCondition(h).Reason != v1alpha1.DisksFreeFreed {
					t.Fatalf("before the claim: %s, %+v", h.Status.Phase, v1alpha1.DisksFreeCondition(h))
				}
				d.claimed("worker-1")
				req := d.tries(decision)
				d.run(v1alpha1.StepLookAfter)
				gone, free := d.freeAsHoldGoes()
				left, failed := true, 0
				switch how {
				case "it goes through":
					left = false
				case "withdrawn":
					d.withdraw()
				case "too late":
					info, _ := v1alpha1.LookupAction(v1alpha1.ActionInstall)
					d.clock.Add(info.Deadline)
				default:
					what, seems := strings.CutSuffix(how, ", or so it seems")
					left = what == lookLost || !seems
					d.disksPatches(func(p disksPatch) error {
						if p.status != (what == lookLost) || p.status && !strings.Contains(p.data, `"afterwards":`) {
							return p.do()
						}
						if failed++; seems {
							if err := p.do(); err != nil {
								return err
							}
						}
						return down
					})
				}
				h := d.run("")
				op := h.Status.LastOperation
				t.Logf("%s: %s", op.State, op.Message)
				if op.ID != req.ID || (op.State == v1alpha1.OperationSucceeded) != (how != "withdrawn" && how != "too late") {
					t.Errorf("%s ended %s: %s", op.ID, op.State, op.Message)
				}
				if in := v1alpha1.InstallOf(h, req.ID); in == nil || in.State != v1alpha1.InstallSucceeded {
					t.Errorf("install %+v", in)
				}
				if dec := d.kept().Spec.Decision; (dec != nil) != left || (failed > 0) != strings.Contains(how, "is not") {
					t.Errorf("the decision is %+v, %d writes failed", dec, failed)
				}
				d.once()
				if h = d.host(); h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostClaimed || *gone != 1 || *free != 0 {
					t.Errorf("hold %+v, %s; %d writes took one away, %d while the disks were free", h.Spec.Hold, h.Status.Phase, *gone, *free)
				}

				d.claimed("")
				for _, wait := range []time.Duration{0, time.Minute, 24 * time.Hour} {
					d.clock.Add(wait)
					d.once()
					if h = d.host(); h.Status.Phase != v1alpha1.HostPending || !v1alpha1.DisksGated(h) || h.Spec.Hold != nil {
						t.Errorf("%s after the claim: %s, hold %+v, %+v", wait, h.Status.Phase, h.Spec.Hold, v1alpha1.DisksFreeCondition(h))
					}
				}
				if c := v1alpha1.DisksFreeCondition(h); left && (c.Reason != v1alpha1.DisksFreeChanged || c.Message != "node-1 was installed with this decision already: look at it and decide again") {
					t.Errorf("the condition is %+v", c)
				}

				effects, table := d.srv.Effects(), d.srv.Disks().Disks[0].Table
				d.claimed("worker-2")
				second := d.asksAs("machine:clusters/worker-2", decision, false)
				d.stores(second.ID)
				h = d.run("")
				if op = h.Status.LastOperation; op.ID != second.ID || op.State != v1alpha1.OperationFailed || left && !strings.Contains(op.Message, "was installed with this decision already") {
					t.Errorf("the second machine's %s ended %s: %s", op.ID, op.State, op.Message)
				}
				d.expectEffects(effects...)
				d.expectServer(installtest.SystemInstalled)
				if now := d.srv.Disks().Disks[0].Table; now != table {
					t.Errorf("the partition table was %s, and is %s", table, now)
				}
			})
		}
	}
}

// equalNVMe are disks of one model and size, each the first namespace of its controller,
// as ump reads them from a server that has two of them.
func equalNVMe(s *umpdisks.Survey, serials ...string) *umpdisks.Survey {
	out := &umpdisks.Survey{Machine: s.Machine, Firmware: s.Firmware, Arch: s.Arch}
	for i, serial := range serials {
		out.Disks = append(out.Disks, umpdisks.Disk{
			Key: fmt.Sprintf("d%d", i+1), Name: fmt.Sprintf("nvme%dn1", i), Model: "SAMSUNG MZVL2512HCJQ-00B00", Size: 512110190592, Kind: umpdisks.DiskNVMe,
			IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialNVMe, Value: serial}, {Kind: umpdisks.IDNamespace, Value: "1"}},
		})
	}
	return out
}

// hasDisks gives the server disks, on which nobody decided.
func (d *clusterHost) hasDisks(survey *umpdisks.Survey) {
	d.t.Helper()
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
	d.keepSurvey()
}

// expectSerials checks that the record of what the cluster took has one entry for each of
// these serial numbers, and which is the system's; the others are only erased.
func (d *clusterHost) expectSerials(system string, serials ...string) {
	d.t.Helper()
	c := d.kept().Status.Claimed
	if c == nil {
		d.t.Fatal("nothing says what the cluster took")
	}
	var got []string
	for _, w := range c.Disks {
		has := idsOf(w, umpdisks.IDSerialNVMe)
		got = append(got, has...)
		if len(has) != 1 || (w.Use == umpdisks.UseSystem) != (has[0] == system) {
			d.t.Errorf("an entry with the serial numbers %q for %q", has, w.Use)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, serials) {
		d.t.Errorf("the record has the disks %q, want %q", got, serials)
	}
}

// TestInstallForClusterEqualDisks: a server has two NVMe disks of one model, which have
// the number of their namespace in common. Each has an entry of its own in the record of
// what the cluster takes, over a second attempt, over a stop after each write of what is
// kept of the disks, and where one was replaced: then the record has all three, and still
// says which one the system was on.
func TestInstallForClusterEqualDisks(t *testing.T) {
	s := needSuite(t)
	const one, two, three = "s4gena0m100001", "s4gena0m100002", "s4gena0m100003"
	starts := func(t *testing.T) *clusterHost {
		d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
		d.hasDisks(equalNVMe(d.srv.Disks(), one, two))
		d.diskWrites = 0
		return d
	}
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("a second attempt, one replaced %v", replaced), func(t *testing.T) {
			t.Parallel()
			d := starts(t)
			d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Fail })
			req := d.tries(nil)
			d.expectHalf(d.run(""), req)
			d.expectSerials(one, one, two)
			all, tables := []string{one, two}, d.kept().Status.Claimed.Tables
			if replaced {
				survey := equalNVMe(d.srv.Disks(), one, three)
				if err := d.srv.SetDisks(survey); err != nil {
					t.Fatal(err)
				}
				all = append(all, three)
			}
			d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
			d.clock.Add(time.Minute)
			d.once()
			req = d.tries(nil)
			if op := d.run("").Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("the second attempt ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			d.expectSerials(one, all...)
			c := d.kept().Status.Claimed
			gone := slices.ContainsFunc(tables, func(id string) bool { return !slices.Contains(c.Tables, id) })
			if c.OperationID != req.ID || len(tables) == 0 || gone {
				t.Errorf("the record is of %s, with the partition tables %q, want %q among them", c.OperationID, c.Tables, tables)
			}
			if !replaced {
				d.expectTook(req.ID)
			}
		})
	}
	first := starts(t)
	req := first.tries(nil)
	first.expectCluster(first.run(""), req)
	first.expectSerials(one, one, two)
	if first.diskWrites < 4 {
		t.Fatalf("%d writes of the disks: nothing to stop at", first.diskWrites)
	}
	for n := 1; n <= first.diskWrites; n++ {
		t.Run(fmt.Sprintf("a stop after disk write %d", n), func(t *testing.T) {
			t.Parallel()
			d := starts(t)
			d.stopDiskWrite = n
			req := d.tries(nil)
			h := d.run("")
			d.once() // (a meshi that starts looks at every host)
			if h = d.host(); h.Status.LastOperation.State != v1alpha1.OperationSucceeded || !d.stopped {
				t.Fatalf("stopped %v, ended %s: %s", d.stopped, h.Status.LastOperation.State, h.Status.LastOperation.Message)
			}
			d.expectCluster(h, req)
			d.expectSerials(one, one, two)
		})
	}
}

// TestInstallForClusterVolume: a person's decision has the install write to a volume of
// the provider, for the system or only to erase it. That is never a cluster's: its install
// ends before anything is written, and the record of what it took does not come up. The
// same decision holds for a person's install.
func TestInstallForClusterVolume(t *testing.T) {
	s := needSuite(t)
	const serial = "104233445"
	for _, way := range []string{umpdisks.WayDisks, umpdisks.WayErase} {
		for _, person := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, for a person %v", way, person), func(t *testing.T) {
				t.Parallel()
				d, _ := s.clusterHost(t, rescueSetup{typ: cloudType}, nil)
				survey := d.srv.Disks()
				survey.Disks = append(survey.Disks, umpdisks.Disk{
					Key: "vol", Name: "sdx", Model: "Volume", Size: 40 << 30, Kind: umpdisks.DiskVolume, IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialVPD, Value: serial}},
				})
				d.hasDisks(survey)
				wish := umpdisks.Wish{Way: way}
				for _, disk := range d.srv.Disks().Disks {
					volume := disk.Kind == umpdisks.DiskVolume
					switch {
					case way == umpdisks.WayErase && volume:
						wish.Volumes = append(wish.Volumes, disk.Key)
					case way == umpdisks.WayErase:
					case volume:
						wish.Disks = append(wish.Disks, umpdisks.DiskWish{Key: disk.Key, Use: umpdisks.UseSystem})
					default:
						wish.Disks = append(wish.Disks, umpdisks.DiskWish{Key: disk.Key, Use: umpdisks.UseErase})
					}
				}
				before, decision := d.srv.Disks(), d.decideInstall(wish)
				if person {
					d.claimed("")
					req := d.installs(decision)
					if op := d.run("").Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
						t.Errorf("a person's install ended %s: %s", op.State, op.Message)
					}
					return
				}
				req := d.tries(decision)
				h := d.run("")
				d.expectUntouched(h, req, before, "Nothing was written. node-1 starts its old system again. The decision erases "+serial+", which is not the server's own disk: a cluster takes no volume of the provider")
				if c := d.kept().Status.Claimed; c != nil {
					t.Errorf("the cluster took %+v", c)
				}
				d.expectNowhere()
			})
		}
	}
}
