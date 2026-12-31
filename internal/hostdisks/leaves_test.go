// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"testing"

	"github.com/ofzhur/ump/pkg/disks"
)

// TestLeavesData: what an install leaves on a server counts, on each kind of disk that it
// does not write to, and what nobody can tell counts as something.
func TestLeavesData(t *testing.T) {
	disk := func(name, kind, word string, change ...func(*disks.Disk)) disks.Disk {
		d := disks.Disk{Key: "disk-" + name, Name: name, Kind: kind, Size: 512 << 30, Word: word, IDs: []disks.Identity{{Kind: disks.IDSerialUdev, Value: "SERIAL-" + name}}}
		for _, f := range change {
			f(&d)
		}
		return d
	}
	readOnly := func(d *disks.Disk) { d.ReadOnly = true }
	unusable := func(d *disks.Disk) { d.Unusable = "multipath" }
	look := func(all ...disks.Disk) *disks.Survey {
		s := &disks.Survey{Format: disks.Format, From: "rescue", Root: true, Disks: all}
		for i, d := range all {
			if d.Word != disks.Blank {
				s.Things = append(s.Things, disks.Thing{Key: "t" + d.Name, On: []string{d.Key}, Kind: disks.KindWholeDisk, Name: d.Name, Holds: "ext4", Role: disks.RoleData, Size: 1 << 30, Used: 40 << 20,
					Contents: []disks.Identity{{Kind: disks.IDFS, Value: "3f2504e0-4f89-41d3-9a0c-0305e82c330" + string(rune('0'+i))}}})
			}
		}
		return s
	}
	some := disk("sda", disks.DiskSSD, disks.HasData)
	with := func(s *disks.Survey, change func(*disks.Survey)) *disks.Survey { change(s); return s }
	astray := func(role string) func(*disks.Survey) {
		return func(s *disks.Survey) {
			s.Things = append(s.Things, disks.Thing{Key: "t8", Kind: disks.KindVolume, Name: "data/pg", Holds: "ext4", Role: role, Size: 1 << 30, Used: -1})
			s.Things = append(s.Things, disks.Thing{Key: "t9", On: []string{"t8"}, Kind: disks.KindContainer, Name: "inner", Role: disks.RoleEmpty, Used: -1})
		}
	}
	all := disks.Wish{Way: disks.WayErase}
	for name, tc := range map[string]struct {
		look *disks.Survey
		wish *disks.Wish // nil: nobody decided, as the disks look empty
		want bool
	}{
		"empty disks":                             {look: look(disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskHDD, disks.Blank))},
		"no look":                                 {want: true},
		"more than a look lists":                  {look: with(look(disk("sda", disks.DiskSSD, disks.Blank)), func(s *disks.Survey) { s.TooMany = 600 }), want: true},
		"an empty volume":                         {look: look(disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskVolume, disks.Blank))},
		"a volume with data":                      {look: look(disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskVolume, disks.HasData)), want: true},
		"a volume that nobody could read":         {look: look(disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskVolume, disks.CannotTell)), want: true},
		"a volume with an old system":             {look: look(disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskVolume, disks.OldSystem)), want: true},
		"a USB disk with data":                    {look: look(disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskUSB, disks.HasData)), want: true},
		"a read-only disk with data":              {look: look(disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskSSD, disks.HasData, readOnly)), want: true},
		"a disk that ump does not install on":     {look: look(disk("sda", disks.DiskSSD, disks.Blank, unusable)), want: true},
		"everything is erased":                    {look: look(some, disk("sdb", disks.DiskSSD, disks.HasData)), wish: &all},
		"everything, and the volume stays":        {look: look(some, disk("sdb", disks.DiskVolume, disks.HasData)), wish: &all, want: true},
		"everything, and the volume as well":      {look: look(some, disk("sdb", disks.DiskVolume, disks.HasData)), wish: &disks.Wish{Way: disks.WayErase, Volumes: []string{"disk-sdb"}}},
		"one disk, and the other is empty":        {look: look(some, disk("sdb", disks.DiskSSD, disks.Blank)), wish: &disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: "disk-sda", Use: disks.UseSystem}, {Key: "disk-sdb", Use: disks.UseLeave}}}},
		"one disk, and the other has data":        {look: look(some, disk("sdb", disks.DiskSSD, disks.HasData)), wish: &disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: "disk-sda", Use: disks.UseSystem}, {Key: "disk-sdb", Use: disks.UseLeave}}}, want: true},
		"one disk, and the other is erased":       {look: look(some, disk("sdb", disks.DiskSSD, disks.HasData)), wish: &disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: "disk-sda", Use: disks.UseSystem}, {Key: "disk-sdb", Use: disks.UseErase}}}},
		"something on no disk, all are erased":    {look: with(look(some), astray(disks.RoleData)), wish: &all},
		"something on no disk, one stays":         {look: with(look(some, disk("sdb", disks.DiskVolume, disks.Blank)), astray(disks.RoleClosed)), wish: &all, want: true},
		"an empty thing on no disk, one stays":    {look: with(look(some, disk("sdb", disks.DiskVolume, disks.Blank)), astray(disks.RoleEmpty)), wish: &all},
		"without a look, and the disks are empty": {look: look(disk("sda", disks.DiskSSD, disks.Blank)), wish: &disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank}},
	} {
		t.Run(name, func(t *testing.T) {
			var dec *disks.Decision
			if tc.wish != nil {
				of := tc.look
				if tc.wish.Allow != "" {
					of = nil
				}
				d, plan := Make(of, *tc.wish, disks.Machine{UUID: tc.look.Machine.UUID})
				if d == nil {
					t.Fatalf("no decision: %+v", plan.Problems)
				}
				dec = d
			}
			if got := LeavesData(tc.look, dec); got != tc.want {
				t.Errorf("LeavesData is %v", got)
			}
		})
	}

	// a decision about other disks than those of the look fits nothing there
	dec := decided(t, look(disk("sdc", disks.DiskSSD, disks.HasData)), all)
	if !LeavesData(look(disk("sda", disks.DiskSSD, disks.Blank)), dec) {
		t.Error("a decision about another disk leaves nothing")
	}
}
