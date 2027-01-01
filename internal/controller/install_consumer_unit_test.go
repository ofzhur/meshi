// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// twoDisks is a look at a server whose first disk the installer writes to. The second
// one is of a kind, and has a word and things of its own.
func twoDisks(kind, word string, things ...umpdisks.Thing) (*umpdisks.Survey, *install.CheckedDisks) {
	survey := &umpdisks.Survey{
		Format: umpdisks.Format, From: umpdisks.FromRescue, Root: true, Boot: "b1",
		Disks: []umpdisks.Disk{
			{Key: "d1", Name: "nvme0n1", Kind: umpdisks.DiskNVMe, Size: 1 << 40, Word: umpdisks.HasData, IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialNVMe, Value: "S675NX0T123456"}}},
			{Key: "d2", Name: "sda", Kind: kind, Size: 1 << 39, Word: word, IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialVPD, Value: "V1G0AAAA"}}},
		},
		Things: things,
	}
	return survey, &install.CheckedDisks{BootID: "b1", Targets: []install.CheckedDisk{{Path: "/dev/nvme0n1", Use: umpdisks.UseSystem}}}
}

// TestNotEmpty: whatever is on a disk that the installer leaves alone counts, on every
// kind of disk, and so does what nobody can tell; what is on one that it writes to does
// not.
func TestNotEmpty(t *testing.T) {
	data := umpdisks.Thing{Key: "t1", On: []string{"d2"}, Kind: umpdisks.KindWholeDisk, Name: "sda", Holds: "ext4", Label: "customers", Size: 1 << 39, Used: 1 << 30, Role: umpdisks.RoleData}
	own := umpdisks.Thing{Key: "t2", On: []string{"d1"}, Kind: umpdisks.KindPartition, Name: "nvme0n1p1", Holds: "xfs", Size: 1 << 39, Used: 1 << 30, Role: umpdisks.RoleData}
	for _, kind := range []string{umpdisks.DiskSSD, umpdisks.DiskVolume, umpdisks.DiskUSB, umpdisks.DiskRAID} {
		if got := notEmpty(twoDisks(kind, umpdisks.Blank, own)); got != "" {
			t.Errorf("%s, empty: %q", kind, got)
		}
		if got := notEmpty(twoDisks(kind, umpdisks.HasData, own, data)); !strings.HasPrefix(got, "sda, ") || !strings.Contains(got, `holds ext4 "customers"`) {
			t.Errorf("%s, with data: %q", kind, got)
		}
		for _, word := range []string{umpdisks.CannotTell, umpdisks.NotLooked, umpdisks.OldSystem, umpdisks.HasData, ""} {
			if got := notEmpty(twoDisks(kind, word)); got != "V1G0AAAA does not look empty" {
				t.Errorf("%s, %q: %q", kind, word, got)
			}
		}
	}

	survey, checked := twoDisks(umpdisks.DiskSSD, umpdisks.Blank)
	survey.Disks[1].ReadOnly, survey.Disks[1].Word = true, umpdisks.CannotTell
	if got := notEmpty(survey, checked); got == "" {
		t.Error("a read-only disk that nobody can tell anything of looks empty")
	}
	survey, checked = twoDisks(umpdisks.DiskSSD, umpdisks.Blank)
	survey.TooMany = 600
	if got := notEmpty(survey, checked); got != "600 things: too many to list" {
		t.Errorf("too many things: %q", got)
	}

	// what lies on none of the disks: on nothing, on one that is not there, in a circle
	for name, on := range map[string][]string{"nothing": nil, "another disk": {"d9"}, "a circle": {"t4"}} {
		away := []umpdisks.Thing{
			{Key: "t3", On: on, Kind: umpdisks.KindArray, Name: "md0", Holds: "ext4", Role: umpdisks.RoleData},
			{Key: "t4", On: []string{"t3"}, Kind: umpdisks.KindVolume, Name: "data/pg", Holds: "ext4", Role: umpdisks.RoleData},
		}
		if got := notEmpty(twoDisks(umpdisks.DiskSSD, umpdisks.Blank, away...)); got != `nobody can tell on which disk "md0" is` {
			t.Errorf("%s: %q", name, got)
		}
		// (where no disk is left alone, it goes with all the others)
		survey, checked := twoDisks(umpdisks.DiskSSD, umpdisks.HasData, away...)
		checked.Targets = append(checked.Targets, install.CheckedDisk{Path: "/dev/sda", Use: umpdisks.UseErase})
		if got := notEmpty(survey, checked); got != "" {
			t.Errorf("%s, with every disk erased: %q", name, got)
		}
		away[0].Role, away[1].Role = umpdisks.RoleEmpty, umpdisks.RoleEmpty
		if got := notEmpty(twoDisks(umpdisks.DiskSSD, umpdisks.Blank, away...)); got != "" {
			t.Errorf("%s, empty: %q", name, got)
		}
	}
	above := umpdisks.Thing{Key: "t5", On: []string{"d9", "t2"}, Kind: umpdisks.KindVolume, Name: "data/vm", Holds: "ext4", Role: umpdisks.RoleData}
	if got := notEmpty(twoDisks(umpdisks.DiskSSD, umpdisks.Blank, own, above)); got != "" {
		t.Errorf("a volume on the disk that is written to: %q", got)
	}
}

// TestNotOwn: a disk that the installer writes to is the server's own, or the install for a
// cluster ends. One that it leaves alone is none of its business here.
func TestNotOwn(t *testing.T) {
	for kind, own := range map[string]bool{
		umpdisks.DiskNVMe: true, umpdisks.DiskSSD: true, umpdisks.DiskHDD: true, umpdisks.DiskRAID: true, umpdisks.DiskVirtual: true,
		umpdisks.DiskVolume: false, umpdisks.DiskUSB: false,
	} {
		for _, use := range []string{"", umpdisks.UseSystem, umpdisks.UseErase} {
			survey, checked := twoDisks(kind, umpdisks.HasData)
			if use != "" {
				checked.Targets = append(checked.Targets, install.CheckedDisk{Path: "/dev/sda", Use: use})
			}
			want := ""
			if use != "" && !own {
				want = "V1G0AAAA"
			}
			if got := notOwn(survey, checked); got != want {
				t.Errorf("%s, %q: %q, want %q", kind, use, got, want)
			}
			if survey.Disks[1].ReadOnly = true; notOwn(survey, checked) != map[bool]string{true: "V1G0AAAA"}[use != ""] {
				t.Errorf("%s, %q, read-only: %q", kind, use, notOwn(survey, checked))
			}
		}
	}
}

// TestAddClaimed: what a machine's installs take is added up and never taken away, and the
// record of another machine gives way. More than the record can hold is an error.
func TestAddClaimed(t *testing.T) {
	disk := func(key string, size int64, use string, ids ...string) v1alpha1.WrittenDisk {
		d := v1alpha1.WrittenDisk{Key: key, Size: size, Use: use}
		for _, id := range ids {
			d.IDs = append(d.IDs, v1alpha1.DiskIdentity{Kind: umpdisks.IDSerialVPD, Value: id})
		}
		return d
	}
	took := func(name, uid, op string, minute int, tables []string, disks ...v1alpha1.WrittenDisk) *v1alpha1.DisksClaimed {
		return &v1alpha1.DisksClaimed{
			Consumer:    v1alpha1.HostConsumer{Namespace: "clusters", Name: name, UID: types.UID("uid-" + uid)},
			OperationID: op, At: metav1.NewTime(time.Date(2026, 12, 17, 10, minute, 0, 0, time.UTC)), Tables: tables, Disks: disks,
		}
	}
	add := func(was, adds *v1alpha1.DisksClaimed) *v1alpha1.DisksClaimed {
		t.Helper()
		before := was.DeepCopy()
		got, err := addClaimed(was, adds)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%+v", was) != fmt.Sprintf("%+v", before) {
			t.Error("it changed what was there")
		}
		return got
	}
	first := took("worker-1", "a", "op-1", 0, []string{"T1"}, disk("d1", 100, "system", "S1"), disk("d2", 200, "", "S2"))
	if got := add(nil, first); fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", first) || got == first {
		t.Errorf("the first: %+v", got)
	}

	// The second attempt found the first disk under another key, the second one gone,
	// and a third one; and the machine was restored from a backup.
	got := add(first, took("worker-1", "b", "op-2", 5, []string{"T2", "T1"}, disk("d1-other", 100, "erase", "s1", "S1-long"), disk("d3", 200, "system", "S3")))
	if len(got.Disks) != 3 || got.Disks[0].Key != "d1" || got.Disks[0].Use != "erase" || len(got.Disks[0].IDs) != 3 || got.Disks[1].Use != "" || got.Disks[2].Key != "d3" {
		t.Errorf("disks %+v", got.Disks)
	}
	if !slices.Equal(got.Tables, []string{"T1", "T2"}) || got.OperationID != "op-2" || got.At.Minute() != 5 || got.Consumer.UID != "uid-b" {
		t.Errorf("after the second attempt: %+v", got)
	}
	// The same attempt once more, which found the use of no disk, changes nothing.
	again := add(got, took("worker-1", "b", "op-2", 7, []string{"T2"}, disk("d1", 100, "", "S1")))
	if fmt.Sprintf("%+v", again) != fmt.Sprintf("%+v", got) {
		t.Errorf("the same attempt again: %+v\nwant %+v", again, got)
	}

	// Two disks of one model have the number of their namespace in common, and each keeps its
	// entry: over the same two again, in whatever order, and where one was replaced. The names
	// that they have in the kernel, and their partition tables, change with each start.
	nvme := func(key, serial, table, use string) v1alpha1.WrittenDisk {
		return v1alpha1.WrittenDisk{Key: key, Size: 512, Use: use, Table: table, IDs: []v1alpha1.DiskIdentity{
			{Kind: umpdisks.IDSerialNVMe, Value: serial}, {Kind: umpdisks.IDNamespace, Value: "1"}, {Kind: umpdisks.IDTable, Value: table},
		}}
	}
	uses := func(c *v1alpha1.DisksClaimed) (out []string) {
		for _, d := range c.Disks {
			out = append(out, strings.Join(idsOf(d, umpdisks.IDSerialNVMe), "+")+" "+d.Use)
		}
		return out
	}
	pair := add(nil, took("worker-1", "a", "op-1", 0, nil, nvme("k1", "S1", "t1", "system"), nvme("k2", "S2", "t2", "erase")))
	for name, tc := range map[string]struct {
		adds []v1alpha1.WrittenDisk
		want []string
	}{
		"the same":                         {[]v1alpha1.WrittenDisk{nvme("k1", "S1", "t3", "system"), nvme("k2", "S2", "t4", "erase")}, []string{"s1 system", "s2 erase"}},
		"in the other order":               {[]v1alpha1.WrittenDisk{nvme("k2", "S2", "t4", "erase"), nvme("k1", "S1", "t3", "system")}, []string{"s1 system", "s2 erase"}},
		"the second one replaced":          {[]v1alpha1.WrittenDisk{nvme("k1", "S1", "t3", "system"), nvme("k3", "S3", "t4", "erase")}, []string{"s1 system", "s2 erase", "s3 erase"}},
		"the system's replaced":            {[]v1alpha1.WrittenDisk{nvme("k3", "S3", "t3", "system"), nvme("k2", "S2", "t4", "erase")}, []string{"s1 system", "s2 erase", "s3 system"}},
		"one replaced, with a cloned disk": {[]v1alpha1.WrittenDisk{nvme("k1", "S1", "t1", "system"), nvme("k3", "S3", "t1", "erase")}, []string{"s1 system", "s2 erase", "s3 erase"}},
	} {
		if got := uses(add(pair, took("worker-1", "a", "op-2", 5, nil, tc.adds...))); !slices.Equal(got, tc.want) {
			t.Errorf("two equal disks, %s: %q, want %q", name, got, tc.want)
		}
	}
	// Two that nothing tells apart are two all the same, over any number of attempts.
	alike := []v1alpha1.WrittenDisk{disk("k1", 512, "system", "S1"), disk("k1-2", 512, "erase", "S1")}
	twins := add(nil, took("worker-1", "a", "op-1", 0, nil, alike...))
	for range 2 {
		if twins = add(twins, took("worker-1", "a", "op-2", 5, nil, alike...)); len(twins.Disks) != 2 || twins.Disks[0].Use != "system" || twins.Disks[1].Use != "erase" {
			t.Errorf("two disks with one serial number: %+v", twins.Disks)
		}
	}

	other := took("worker-2", "c", "op-3", 9, []string{"T3"}, disk("d1", 100, "system", "S1"))
	if got := add(got, other); fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", other) {
		t.Errorf("another machine's: %+v", got)
	}

	var many []v1alpha1.WrittenDisk
	for i := range v1alpha1.MaxWrittenDisks {
		many = append(many, disk(fmt.Sprintf("m%d", i), int64(1000+i), ""))
	}
	if _, err := addClaimed(first, took("worker-1", "a", "op-4", 0, nil, many...)); err == nil || err.Error() != "the installs for clusters/worker-1 found 66 disks and made 1 partition tables, more than meshi keeps" {
		t.Errorf("66 disks: %v", err)
	}
	var tables []string
	for i := range v1alpha1.MaxClaimedTables {
		tables = append(tables, fmt.Sprintf("G%d", i))
	}
	if _, err := addClaimed(first, took("worker-1", "a", "op-4", 0, tables)); err == nil {
		t.Error("257 partition tables are kept")
	}
}

// TestSameWritten: a disk is the same one with the same size and one name in common, where
// no other name contradicts that. The number of a namespace and a partition table are no
// names: two disks may have the same.
func TestSameWritten(t *testing.T) {
	id := func(kind, value string) []v1alpha1.DiskIdentity {
		return []v1alpha1.DiskIdentity{{Kind: kind, Value: value}}
	}
	ids := func(pairs ...string) (out []v1alpha1.DiskIdentity) {
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, id(pairs[i], pairs[i+1])...)
		}
		return out
	}
	a := v1alpha1.WrittenDisk{Key: "d1", Size: 100, IDs: id("serial-vpd", "S1")}
	for name, tc := range map[string]struct {
		b    v1alpha1.WrittenDisk
		want bool
	}{
		"the same key":          {v1alpha1.WrittenDisk{Key: "d1", Size: 100}, true},
		"the same serial":       {v1alpha1.WrittenDisk{Key: "d2", Size: 100, IDs: id("serial-vpd", "s1")}, true},
		"another size":          {v1alpha1.WrittenDisk{Key: "d1", Size: 101, IDs: id("serial-vpd", "S1")}, false},
		"another kind of name":  {v1alpha1.WrittenDisk{Key: "d2", Size: 100, IDs: id("wwid-naa", "S1")}, false},
		"another serial number": {v1alpha1.WrittenDisk{Key: "d2", Size: 100, IDs: id("serial-vpd", "S2")}, false},
	} {
		if got := sameWritten(a, tc.b); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	for name, tc := range map[string]struct {
		a, b []v1alpha1.DiskIdentity
		want bool
	}{
		"one namespace, two serial numbers":    {ids("serial-nvme", "S1", "nsid", "1"), ids("serial-nvme", "S2", "nsid", "1"), false},
		"one namespace, one serial number":     {ids("serial-nvme", "S1", "nsid", "1"), ids("serial-nvme", "S1", "nsid", "1"), true},
		"two namespaces of one disk":           {ids("serial-nvme", "S1", "nsid", "1"), ids("serial-nvme", "S1", "nsid", "2"), false},
		"the namespace alone":                  {ids("nsid", "1"), ids("nsid", "1"), false},
		"the partition table alone":            {ids("table", "T1"), ids("table", "T1"), false},
		"another partition table":              {ids("serial-nvme", "S1", "table", "T1"), ids("serial-nvme", "S1", "table", "T2"), true},
		"a cloned disk":                        {ids("serial-nvme", "S1", "table", "T1"), ids("serial-nvme", "S2", "table", "T1"), false},
		"one WWID, two serial numbers":         {ids("wwid-eui", "E1", "serial-nvme", "S1"), ids("wwid-eui", "E1", "serial-nvme", "S2"), false},
		"one serial number, two WWIDs":         {ids("wwid-naa", "N1", "serial-vpd", "S1"), ids("wwid-naa", "N2", "serial-vpd", "S1"), false},
		"a WWID that only one of them has":     {ids("wwid-naa", "N1", "serial-vpd", "S1"), ids("serial-vpd", "S1"), true},
		"two serial numbers, one of them same": {ids("serial-vpd", "S0", "serial-vpd", "S1"), ids("serial-vpd", "s1"), true},
	} {
		x, y := v1alpha1.WrittenDisk{Key: "d1", Size: 100, IDs: tc.a}, v1alpha1.WrittenDisk{Key: "d2", Size: 100, IDs: tc.b}
		if got := sameWritten(x, y); got != tc.want || sameWritten(y, x) != tc.want {
			t.Errorf("%s: %v, the other way round %v", name, got, sameWritten(y, x))
		}
	}
	if x, y := (v1alpha1.WrittenDisk{Key: "d1", Size: 100, IDs: ids("serial-vpd", "S1")}), (v1alpha1.WrittenDisk{Key: "d1", Size: 100, IDs: ids("serial-vpd", "S2")}); sameWritten(x, y) {
		t.Error("two serial numbers under one key are one disk")
	}
	empty := v1alpha1.WrittenDisk{Key: "d3", Size: 100, IDs: id("serial-vpd", "")}
	if sameWritten(empty, v1alpha1.WrittenDisk{Key: "d4", Size: 100, IDs: id("serial-vpd", "")}) {
		t.Error("two disks without a serial number are one")
	}
}

// TestGoesOnText: no message of an install for a cluster tells a person to install again
// or to release the host while it is claimed, and the UI still knows its words.
func TestGoesOnText(t *testing.T) {
	const its = "its cluster installs again, or release it once the claim is gone"
	for said, want := range map[string]string{
		"the disks may be half-written: install again, or release":                                                                           "the disks may be half-written: " + its,
		"the disks may be half-written since an earlier install: install again, or release":                                                  "the disks may be half-written since an earlier install: " + its,
		"the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release":            "the new system is written completely, but meshi did not see it run: look at it with talosctl; " + its,
		"the server stays in the rescue system: install again, or release the host and reset it":                                             "the server stays in the rescue system: its cluster installs again, or release the host once the claim is gone, and reset it",
		"the installer may have written to its disks: look at the server, then install again, or release it; until then the host stays held": "the installer may have written to its disks: look at the server; " + its + "; until then the host stays held",
		"nothing was written": "nothing was written",
	} {
		if got := goesOnText.Replace(said); got != want {
			t.Errorf("%s\ngot  %s\nwant %s", said, got, want)
		}
	}
}
