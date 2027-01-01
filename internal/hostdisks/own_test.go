// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"testing"

	"github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// TestErasesOthers: a cluster takes the server's own disks and no others, whatever somebody
// decided about these.
func TestErasesOthers(t *testing.T) {
	disk := func(name, kind string, readOnly bool) disks.Disk {
		return disks.Disk{Key: "disk-" + name, Name: name, Kind: kind, Size: 512 << 30, Word: disks.Blank, ReadOnly: readOnly, IDs: []disks.Identity{{Kind: disks.IDSerialUdev, Value: "SERIAL-" + name}}}
	}
	look := func(second disks.Disk) *disks.Survey {
		return &disks.Survey{Format: disks.Format, From: "rescue", Root: true, Disks: []disks.Disk{disk("sda", disks.DiskSSD, false), second}}
	}
	both := disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: "disk-sda", Use: disks.UseSystem}, {Key: "disk-sdb", Use: disks.UseErase}}}
	one := disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: "disk-sda", Use: disks.UseSystem}, {Key: "disk-sdb", Use: disks.UseLeave}}}
	for name, tc := range map[string]struct {
		second disks.Disk
		wish   disks.Wish
		want   bool
	}{
		"the server's own":                   {second: disk("sdb", disks.DiskHDD, false), wish: both},
		"everything, with a volume beside":   {second: disk("sdb", disks.DiskVolume, false), wish: disks.Wish{Way: disks.WayErase}},
		"a volume":                           {second: disk("sdb", disks.DiskVolume, false), wish: both, want: true},
		"a volume that is left alone":        {second: disk("sdb", disks.DiskVolume, false), wish: one},
		"a volume, asked for with all disks": {second: disk("sdb", disks.DiskVolume, false), wish: disks.Wish{Way: disks.WayErase, Volumes: []string{"disk-sdb"}}, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := look(tc.second)
			if got := ErasesOthers(s, decided(t, s, tc.wish)); got != tc.want {
				t.Errorf("ErasesOthers is %v", got)
			}
		})
	}

	// a disk that changed since the decision counts as what it is now
	dec := decided(t, look(disk("sdb", disks.DiskSSD, false)), both)
	for _, now := range []disks.Disk{disk("sdb", disks.DiskUSB, false), disk("sdb", disks.DiskSSD, true)} {
		if ServersOwn(&now) {
			t.Errorf("a disk of the kind %s (read-only: %v) is the server's own", now.Kind, now.ReadOnly)
		}
	}
	if ErasesOthers(nil, dec) || ErasesOthers(look(disk("sdb", disks.DiskSSD, false)), nil) {
		t.Error("without a look or a decision something is erased that is not the server's own")
	}
}

// TestForEmpty: only the decision that an install of the same person or machine made for
// empty disks is its own.
func TestForEmpty(t *testing.T) {
	const by = "machine:clusters/first-1"
	empty := &disks.Survey{Format: disks.Format, From: "rescue", Root: true, Disks: []disks.Disk{{Key: "disk-sda", Name: "sda", Kind: disks.DiskSSD, Size: 512 << 30, Word: disks.Blank}}}
	kept := func(s *disks.Survey, w disks.Wish, change func(*v1alpha1.DiskDecision)) *v1alpha1.DiskDecision {
		dec, plan := Make(s, w, disks.Machine{})
		if dec == nil {
			t.Fatalf("no decision: %+v", plan.Problems)
		}
		text, err := Text(dec)
		if err != nil {
			t.Fatal(err)
		}
		out := &v1alpha1.DiskDecision{Text: text, Hash: dec.Hash(), Source: v1alpha1.DecisionByPerson, By: by}
		if change != nil {
			change(out)
		}
		return out
	}
	blank, erase := disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank}, disks.Wish{Way: disks.WayErase}
	for name, tc := range map[string]struct {
		kept *v1alpha1.DiskDecision
		want bool
	}{
		"none":                       {},
		"its own":                    {kept: kept(nil, blank, nil), want: true},
		"that of another machine":    {kept: kept(nil, blank, func(d *v1alpha1.DiskDecision) { d.By = "machine:clusters/first-2" })},
		"that of the account's rule": {kept: kept(nil, blank, func(d *v1alpha1.DiskDecision) { d.Source = v1alpha1.DecisionByPolicy })},
		"one about what is there":    {kept: kept(empty, erase, func(d *v1alpha1.DiskDecision) { d.Survey = "5a0c" })},
		"one that nobody can read":   {kept: kept(nil, blank, func(d *v1alpha1.DiskDecision) { d.Hash = "0000" })},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ForEmpty(tc.kept, by); got != tc.want {
				t.Errorf("ForEmpty is %v", got)
			}
		})
	}
}
