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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of the erase itself: how long it takes, what may go wrong with it, and what
// the disks have to be for it.

// erasing has the give-back go on until ump says that nothing starts from the disks any
// more, and the erase runs.
func (d *takenHost) erasing() *v1alpha1.MeshiHost {
	d.t.Helper()
	return d.goesOn("the erase", func(h *v1alpha1.MeshiHost) bool {
		st, op := h.Status.GiveBack, h.Status.LastOperation
		return st != nil && st.State == v1alpha1.GiveBackErasing && op.Step == v1alpha1.StepErase && op.Cleanup == nil && !isFinal(op.State)
	})
}

// erases sets how the rescue system erases from now on.
func (d *takenHost) erasesAs(change func(*installtest.EraseAnswer)) {
	d.srv.Configure(func(o *installtest.Options) {
		o.Erase = installtest.EraseAnswer{}
		if change != nil {
			change(&o.Erase)
		}
	})
}

// record is what is kept of the erase.
func (d *takenHost) record() string {
	d.t.Helper()
	if c := d.kept().Status.Claimed; c != nil {
		return c.Erase
	}
	return ""
}

// TestGiveBackErasing: the erase takes a while. meshi looks at it once a minute, with the
// record that it kept last, and says how far it is; none of its looks waits for it. Since
// the first one that found the disks unbootable, the cluster's system has stopped.
func TestGiveBackErasing(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: typ})
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = 5 })
			d.orders(v1alpha1.GiveBackErase, nil)
			h := d.at(v1alpha1.StepUnbootable)
			if st := h.Status.GiveBack; st.State != v1alpha1.GiveBackStopping || st.StoppedAt != nil || d.srv.Count("erase") != 0 || d.record() != "" {
				t.Errorf("before the erase: %+v, %d erases, record %q", st, d.srv.Count("erase"), d.record())
			}
			h = d.erasing()
			since := h.Status.GiveBack.StoppedAt
			if since == nil || d.record() == "" || h.Status.Phase != v1alpha1.HostClaimed {
				t.Fatalf("while it erases the host is %s, stopped at %v, with the record %q", h.Status.Phase, since, d.record())
			}
			for _, disk := range d.srv.Disks().Disks {
				if disk.Table != "" {
					t.Errorf("%s has still a partition table", disk.Name)
				}
			}
			var far []int
			for looks := 0; h.Status.LastOperation.Step == v1alpha1.StepErase; looks++ {
				if looks > 10 {
					t.Fatalf("the erase does not end: %s", d.state(h))
				}
				st := h.Status.GiveBack
				n, ok := st.Percent()
				if !ok || st.State != v1alpha1.GiveBackErasing || !st.StoppedAt.Equal(since) || !strings.Contains(h.Status.LastOperation.Progress, "0 of 2 disks are done") {
					t.Errorf("look %d: %+v, progress %q", looks, st, h.Status.LastOperation.Progress)
				}
				if says := v1alpha1.GiveBackSays(h); says != fmt.Sprintf("its disks are being erased, %d %%", n) {
					t.Errorf("look %d says: %s", looks, says)
				}
				far = append(far, n)
				res := d.once()
				if h = d.host(); h.Status.LastOperation.Step == v1alpha1.StepErase && res.RequeueAfter != eraseLook {
					t.Errorf("the next look comes after %s", res.RequeueAfter)
				}
				d.clock.Add(res.RequeueAfter)
			}
			if !slices.IsSorted(far) || len(far) < 3 || far[0] == far[len(far)-1] {
				t.Errorf("the looks found %d %%", far)
			}
			h = d.given()
			d.expectFree(h)
			if n := d.srv.Count("erase"); n != 1 || !h.Status.GiveBack.StoppedAt.Equal(since) || h.Status.GiveBack.Tries != 0 {
				t.Errorf("%d erases, %+v, stopped at %s first", n, h.Status.GiveBack, since)
			}
		})
	}
}

// TestGiveBackRefused: ump refuses to erase. Nothing was written, so the server is
// switched off, as the cluster's system would start again. meshi tries again after 1, 5
// and 15 minutes, and then every hour, without end; once nothing stands in the way any
// more, the host is free.
func TestGiveBackRefused(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.erasesAs(func(e *installtest.EraseAnswer) { e.Refuse = "something has mounted nvme0n1" })
	d.orders(v1alpha1.GiveBackErase, nil)
	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour, time.Hour} {
		h := d.waits(int32(i + 1))
		st := h.Status.GiveBack
		if st.Tries != int32(i+1) || !strings.Contains(st.Message, "something has mounted nvme0n1") || strings.Contains(st.Message, "failed: failed") || st.NextAt == nil {
			t.Fatalf("after try %d: %+v", i+1, st)
		}
		if got := st.NextAt.Sub(h.Status.LastOperation.FinishedAt.Time); got != wait {
			t.Errorf("after try %d meshi waits %s, want %s", i+1, got, wait)
		}
		if st.StoppedAt == nil || h.Status.Power != v1alpha1.PowerOff {
			t.Errorf("after try %d the server is %s, stopped at %v", i+1, h.Status.Power, st.StoppedAt)
		}
		d.expectServer(installtest.SystemOff)
		if says := v1alpha1.GiveBackSays(h); !strings.HasPrefix(says, "the last try failed, and the next one is at "+st.NextAt.UTC().Format("15:04 MST")+": ") {
			t.Errorf("the host says: %s", says)
		}
	}
	d.expectNoneErased()
	d.erasesAs(nil)
	h := d.given()
	d.expectFree(h)
	if n := h.Status.GiveBack.Tries; n != 6 {
		t.Errorf("%d tries failed, want 6", n)
	}
}

// TestGiveBackDiskFails: a disk cannot be erased. The host says which one and why, stays
// claimed, and waits in the rescue system, as nothing starts from its disks any more; the
// next try goes on from the record, and does not erase again what is erased.
func TestGiveBackDiskFails(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	const why = "a write to block 4711 failed"
	d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks, e.Fail = 1, map[string]string{"sda": why} })
	d.orders(v1alpha1.GiveBackErase, nil)
	d.erasing()
	h := d.waits(1)
	st := h.Status.GiveBack
	if !strings.Contains(st.Message, why) || st.StoppedAt == nil || h.Spec.ConsumerRef == nil {
		t.Errorf("a disk failed: %+v", st)
	}
	d.expectServer(installtest.SystemRescue)
	if w := h.Status.Waiting; w != nil && w.State == v1alpha1.WaitingReady {
		t.Errorf("the host waits for an install: %+v", w)
	}
	record := d.record()
	if record == "" || !strings.Contains(record, `"done"`) {
		t.Errorf("the record of the erase: %s", record)
	}
	d.waits(3)
	d.erasesAs(nil)
	d.expectFree(d.given())
}

// TestGiveBackHangs: a disk does not come to the end of its erase. After 72 hours the try
// ends: the erase is ended, and the server waits in the rescue system for the next one,
// or is switched off hard where the erase cannot be ended.
func TestGiveBackHangs(t *testing.T) {
	s := needSuite(t)
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprintf("a write that does not end %v", stuck), func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks, e.Stuck = -1, stuck })
			d.orders(v1alpha1.GiveBackErase, nil)
			h := d.erasing()
			for range 20 {
				d.clock.Add(d.once().RequeueAfter)
			}
			if h = d.host(); h.Status.GiveBack.State != v1alpha1.GiveBackErasing || h.Status.GiveBack.Tries != 0 {
				t.Fatalf("after 20 looks: %s", d.state(h))
			}
			d.clock.Add(72 * time.Hour)
			h = d.waits(1)
			if op := h.Status.LastOperation; !strings.Contains(h.Status.GiveBack.Message, "72h") || op.State != v1alpha1.OperationFailed {
				t.Errorf("after 72 hours: %+v, %s", h.Status.GiveBack, op.Message)
			}
			system := installtest.SystemRescue
			if stuck {
				system = installtest.SystemOff
			}
			d.expectServer(system)
			if n := d.srv.Count("power-off"); (n == 1) != stuck {
				t.Errorf("the server was switched off %d times", n)
			}
			d.erasesAs(nil)
			d.expectFree(d.given())
		})
	}
}

// TestGiveBackRestart: the server restarts in the middle of the erase. Nothing starts from
// its disks; meshi waits a while whether it answers again, has it switched off, and the
// next try goes on from the record.
func TestGiveBackRestart(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: typ})
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = 3 })
			d.orders(v1alpha1.GiveBackErase, nil)
			since := d.erasing().Status.GiveBack.StoppedAt
			record := d.record()
			d.srv.Reset()
			h := d.waits(1)
			if st := h.Status.GiveBack; !st.StoppedAt.Equal(since) || h.Status.Power != v1alpha1.PowerOff {
				t.Errorf("after the restart: %+v, power %s", st, h.Status.Power)
			}
			if now := d.record(); now == "" || record == "" {
				t.Errorf("the record %q is %q now", record, now)
			}
			d.expectFree(d.given())
			if n := d.srv.Count("erase"); n != 2 {
				t.Errorf("%d erases", n)
			}
		})
	}
	t.Run("the network is away for a moment", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = 3 })
		d.orders(v1alpha1.GiveBackErase, nil)
		d.erasing()
		d.srv.Cut(time.Hour)
		for range 10 {
			d.clock.Add(d.once().RequeueAfter)
		}
		h := d.host()
		if op := h.Status.LastOperation; op.Step != v1alpha1.StepErase || op.Cleanup != nil || !strings.Contains(op.Progress, "how far the erase is cannot be asked now") {
			t.Errorf("while the server does not answer: %s", d.state(h))
		}
		d.srv.Cut(0)
		h = d.given()
		d.expectFree(h)
		if n := d.srv.Count("erase"); n != 1 || h.Status.GiveBack.Tries != 0 {
			t.Errorf("%d erases, %d tries failed", n, h.Status.GiveBack.Tries)
		}
	})
}

// TestGiveBackOtherHardware: the server got a new mainboard, and its kernel names the
// disks otherwise. They are the cluster's all the same, by their serial numbers. A disk
// that is not there any more is named, and the others are erased where the one with the
// cluster's system says that they are the cluster's.
func TestGiveBackOtherHardware(t *testing.T) {
	s := needSuite(t)
	t.Run("a new mainboard", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		survey := d.srv.Disks()
		survey.Machine = umpdisks.Machine{Vendor: "ASUS", Product: "PRIME B650", Serial: "NEW0815", UUID: "0a1b2c3d-0000-4000-8000-000000000001"}
		if err := d.srv.SetDisks(survey); err != nil {
			t.Fatal(err)
		}
		d.orders(v1alpha1.GiveBackErase, nil)
		d.expectFree(d.given())
	})
	t.Run("a data disk is gone", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		serial := refName(refsOf(d.kept().Status.Claimed)[1])
		if err := d.srv.LoseDisk("sda"); err != nil {
			t.Fatal(err)
		}
		d.orders(v1alpha1.GiveBackErase, nil)
		h := d.given()
		note := "not in the server any more, and not erased: " + serial
		d.expectEnded(h, "the disks that are there were erased, and read back empty; "+note)
		d.expectHeldBack(h, note+": may hold the secrets of clusters/worker-1")
		if disks := d.srv.Disks().Disks; len(disks) != 1 || disks[0].Word != umpdisks.Blank || d.srv.Count("erase") != 1 {
			t.Errorf("%d erases, and the disks are %+v", d.srv.Count("erase"), disks)
		}
	})
	t.Run("the system's disk is gone", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		serial := refName(refsOf(d.kept().Status.Claimed)[0])
		if err := d.srv.LoseDisk("nvme0n1"); err != nil {
			t.Fatal(err)
		}
		d.left = d.srv.Disks()
		d.orders(v1alpha1.GiveBackErase, nil)
		note := "a disk that clusters/worker-1 took is not in the server any more (" + serial + "): nothing was erased"
		d.expectKept(d.given(), note, note)
	})
	t.Run("all of them are others", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		if err := d.srv.SetDisks(equalNVMe(d.srv.Disks(), "s4gena0m100001", "s4gena0m100002")); err != nil {
			t.Fatal(err)
		}
		d.left = d.srv.Disks()
		d.orders(v1alpha1.GiveBackErase, nil)
		const note = "none of the disks that clusters/worker-1 took is in the server: nothing was erased"
		d.expectKept(d.given(), note, note)
	})
	t.Run("a disk that came later", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		survey := d.srv.Disks()
		survey.Disks = append(survey.Disks, umpdisks.Disk{
			Key: "late", Name: "sdb", Model: "ST4000NM000A-2HZ100", Size: 4000787030016, Kind: umpdisks.DiskHDD, IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialVPD, Value: "zc1later"}},
		})
		survey.Things = append(survey.Things, umpdisks.Thing{
			Key: "late-data", On: []string{"late"}, Kind: umpdisks.KindWholeDisk, Name: "sdb", Holds: umpdisks.HoldsBytes, Size: 4000787030016, Used: -1, Written: -1, Role: umpdisks.RoleClosed,
		})
		if err := d.srv.SetDisks(survey); err != nil {
			t.Fatal(err)
		}
		d.orders(v1alpha1.GiveBackErase, nil)
		h := d.given()
		d.expectEnded(h, "its disks were erased, and read back empty")
		if c := v1alpha1.DisksFreeCondition(h); h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostPending || c == nil || c.Status == metav1.ConditionTrue {
			t.Errorf("the host is %s, held: %+v, DisksFree: %+v", h.Status.Phase, h.Spec.Hold, c)
		}
		for _, disk := range d.srv.Disks().Disks {
			if (disk.Word == umpdisks.Blank) != (disk.Name != "sdb") {
				t.Errorf("disk %s is %s", disk.Name, disk.Word)
			}
		}
	})
	t.Run("a disk goes during the erase", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = 2 })
		serial := refName(refsOf(d.kept().Status.Claimed)[1])
		d.orders(v1alpha1.GiveBackErase, nil)
		d.erasing()
		if err := d.srv.LoseDisk("sda"); err != nil {
			t.Fatal(err)
		}
		h := d.given()
		d.expectEnded(h, "the disks that are there were erased, and read back empty")
		d.expectHeldBack(h, serial)
	})
}

// TestGiveBackRecordNotKept: the record of the erase cannot be kept, so that nothing is
// written to a disk: the API server does not take it, its CRD is older than meshi, or the
// record of the disks, the order or the claim went right before.
func TestGiveBackRecordNotKept(t *testing.T) {
	s := needSuite(t)
	// erased is whether a write of the MeshiHostDisks has a record of an erase
	erased := func(obj client.Object) bool {
		k, ok := obj.(*v1alpha1.MeshiHostDisks)
		return ok && k.Status.Claimed != nil && k.Status.Claimed.Erase != ""
	}
	before := func(d *takenHost, do func() error) {
		d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if erased(obj) {
					if err := do(); err != nil {
						return err
					}
				}
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		})
		d.restart()
	}
	t.Run("the API server does not take it", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		fails := true
		before(d, func() error {
			if fails {
				return apierrors.NewInternalError(errors.New("etcd is full"))
			}
			return nil
		})
		d.orders(v1alpha1.GiveBackErase, nil)
		if st := d.waits(1).Status.GiveBack; !strings.Contains(st.Message, "the record of the erase of node-1's disks cannot be saved") {
			t.Errorf("status.giveBack %+v", st)
		}
		d.expectNoneErased()
		d.expectServer(installtest.SystemOff)
		fails = false
		d.expectFree(d.given())
	})
	t.Run("an older CRD", func(t *testing.T) {
		t.Parallel()
		old := s.withOlderCRD(t, "meshihostdisks", func(schema map[string]any) {
			claimed := schema["status"].(map[string]any)["properties"].(map[string]any)["claimed"].(map[string]any)["properties"].(map[string]any)
			if _, ok := claimed["erase"]; !ok {
				t.Fatal("the CRD has no status.claimed.erase to take away")
			}
			delete(claimed, "erase")
		})
		old.storage = s.storage
		d := old.takenHost(t, rescueSetup{typ: robotType})
		d.orders(v1alpha1.GiveBackErase, nil)
		if st := d.waits(1).Status.GiveBack; !strings.Contains(st.Message, "is older than meshi and does not know status.claimed.erase; upgrade meshi's CRDs") {
			t.Errorf("status.giveBack %+v", st)
		}
		d.expectNoneErased()
	})
	for name, tc := range map[string]struct {
		do    func(*takenHost)
		note  string
		claim bool // the claim goes with it
	}{
		"the record is gone": {do: (*takenHost).noRecord, note: "nobody knows any more which of its disks clusters/worker-1 took"},
		"a person gives up":  {do: (*takenHost).givesUp, note: "not erased: may hold the secrets of clusters/worker-1"},
		"the claim is gone": {do: func(d *takenHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil })
		}, claim: true},
		"another machine has it": {do: func(d *takenHost) {
			d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil })
			d.claimed("worker-2")
		}, claim: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			did := false
			before(d, func() error {
				if !did {
					did = true
					tc.do(d)
				}
				return nil
			})
			d.orders(v1alpha1.GiveBackErase, nil)
			h := d.given()
			d.expectNoneErased()
			if !did {
				t.Error("nobody was to keep a record")
			}
			if !tc.claim {
				d.expectHeldBack(h, tc.note)
				return
			}
			if st := h.Status.GiveBack; !strings.HasPrefix(st.Message, "the claim was taken away by hand during the give-back") || h.Spec.Hold != nil {
				t.Errorf("status.giveBack %+v, hold %+v", st, h.Spec.Hold)
			}
			if name == "another machine has it" && h.Spec.ConsumerRef == nil {
				t.Error("the other machine's claim is gone")
			}
		})
	}
}

// TestGiveBackWithdrawn: somebody takes the claim away with kubectl in the middle of the
// erase. meshi ends the erase, or says that it may still run there, and does no more to
// the server, which stays in the rescue system. The record of the disks stays.
func TestGiveBackWithdrawn(t *testing.T) {
	s := needSuite(t)
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprintf("a write that does not end %v", stuck), func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks, e.Stuck = -1, stuck })
			d.orders(v1alpha1.GiveBackErase, nil)
			d.erasing()
			d.once()
			did := len(d.srv.Effects())
			d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil })
			h := d.given()
			if st := h.Status.GiveBack; st.Message != "the claim was taken away by hand during the give-back: its disks were erased in part, and may hold the secrets of clusters/worker-1" {
				t.Errorf("status.giveBack %+v", st)
			}
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationFailed || strings.Contains(op.Message, mayStillErase) != stuck || strings.Contains(strings.Join(d.says, "\n"), "ending the erase: ") != stuck {
				t.Errorf("the operation ended %s: %s", op.State, op.Message)
			}
			d.expectServer(installtest.SystemRescue)
			if now := d.srv.Effects()[did:]; slices.Contains(now, "erase") || slices.Contains(now, "power-off") || slices.Contains(now, "reset") {
				t.Errorf("the server saw %q since", now)
			}
			if d.kept().Status.Claimed == nil || h.Spec.Hold != nil || len(h.Finalizers) > 0 {
				t.Errorf("the record %+v, held %+v, %q", d.kept().Status.Claimed, h.Spec.Hold, h.Finalizers)
			}
		})
	}
}

// TestNothingErasedWithoutAll: disks are erased only where the host has the order to, a
// record of what the machine that has its claim took, and disks that still hold what the
// cluster left there; whatever else is there, and however often meshi looks.
func TestNothingErasedWithoutAll(t *testing.T) {
	s := needSuite(t)
	orders := map[string]func(*takenHost){
		"no order": func(*takenHost) {},
		"keep":     func(d *takenHost) { d.orders(v1alpha1.GiveBackKeep, nil) },
		"erase":    func(d *takenHost) { d.orders(v1alpha1.GiveBackErase, nil) },
		"erase, and given up": func(d *takenHost) {
			d.orders(v1alpha1.GiveBackErase, func(o *v1alpha1.HostGiveBack) { o.GiveUp = true })
		},
	}
	records := map[string]func(*takenHost){
		"no record":         (*takenHost).noRecord,
		"another machine's": func(d *takenHost) { d.takes(d.left, func(c *v1alpha1.DisksClaimed) { c.Consumer.Name = "worker-7" }) },
		"another cluster's": func(d *takenHost) {
			d.takes(d.left, func(c *v1alpha1.DisksClaimed) { c.Consumer.Namespace = "others" })
		},
		"the machine's": func(*takenHost) {},
	}
	on := map[string]func(*umpdisks.Survey) *umpdisks.Survey{
		"the cluster's": func(s *umpdisks.Survey) *umpdisks.Survey { return s },
		"another system": func(s *umpdisks.Survey) *umpdisks.Survey {
			s.Disks[0].Table = "5e0c6b5b-5a0f-4d0b-8f8e-3f2d1c0b9a87"
			return s
		},
		"other disks": func(s *umpdisks.Survey) *umpdisks.Survey { return equalNVMe(s, "s4gena0m100001", "s4gena0m100002") },
	}
	for order, give := range orders {
		for record, know := range records {
			for disks, put := range on {
				t.Run(order+", "+record+", "+disks, func(t *testing.T) {
					t.Parallel()
					d := s.takenHost(t, rescueSetup{typ: robotType})
					know(d)
					if err := d.srv.SetDisks(put(d.srv.Disks())); err != nil {
						t.Fatal(err)
					}
					d.left = d.srv.Disks()
					give(d)
					if order == "no order" {
						for range 5 {
							d.clock.Add(max(d.once().RequeueAfter, time.Hour))
						}
						if h := d.host(); h.Spec.ConsumerRef == nil || h.Status.GiveBack != nil || len(d.did()) > 0 {
							t.Errorf("without an order: %s", d.state(h))
						}
					} else {
						d.given()
					}
					if order == "erase" && record == "the machine's" && disks == "the cluster's" {
						d.expectFree(d.host())
						return
					}
					d.expectNoneErased()
				})
			}
		}
	}
}
