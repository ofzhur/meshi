// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"slices"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

const (
	tableA = "a1b2c3d4-0000-4000-8000-00000000000a"
	tableB = "a1b2c3d4-0000-4000-8000-00000000000b"
)

// numbered is a disk with a serial number, and unnumbered one that has none.
func numbered(name, serial, table string, size int64) umpdisks.Disk {
	return umpdisks.Disk{
		Key: name, Name: name, Kind: umpdisks.DiskSSD, Size: size, Table: table, Word: wordOf(table),
		IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialVPD, Value: serial}},
	}
}

func unnumbered(name, table string, size int64) umpdisks.Disk {
	return umpdisks.Disk{Key: name, Name: name, Kind: umpdisks.DiskVirtual, Size: size, Table: table, Word: wordOf(table)}
}

func wordOf(table string) string {
	if table == "" {
		return umpdisks.Blank
	}
	return umpdisks.HasData
}

// tookAll is the record of a machine that took these disks, with its system on the first.
func tookAll(tables []string, disks ...umpdisks.Disk) *v1alpha1.DisksClaimed {
	w := &umpdisks.Written{Tables: tables}
	for i, d := range disks {
		use := umpdisks.UseErase
		if i == 0 {
			use = umpdisks.UseSystem
		}
		w.Disks = append(w.Disks, umpdisks.DiskRef{Key: d.Key, IDs: d.IDs, Table: d.Table, Model: d.Model, Size: d.Size, Use: use})
	}
	kept := keptWritten(w, takenID, time.Now())
	return &v1alpha1.DisksClaimed{Consumer: v1alpha1.HostConsumer{Namespace: "clusters", Name: "worker-1"}, OperationID: takenID, Disks: kept.Disks, Tables: kept.Tables}
}

// TestClaimedDisks: a disk of the record is found again by its serial number, whatever the
// kernel calls it and whatever is on it. One without a serial number is found by the
// partition table that the cluster's installs made, or as the only one of its size;
// nothing else says which one it is, and then nobody writes to it.
func TestClaimedDisks(t *testing.T) {
	const tb = int64(1) << 40
	for name, tc := range map[string]struct {
		took, there []umpdisks.Disk
		want        []string
	}{
		"other names": {
			took:  []umpdisks.Disk{numbered("sda", "S1", tableA, tb), numbered("sdb", "S2", "", tb)},
			there: []umpdisks.Disk{numbered("sda", "S2", "", tb), numbered("sdb", "S1", tableA, tb)}, want: []string{"sdb", "sda"},
		},
		"other tables": {
			took:  []umpdisks.Disk{numbered("sda", "S1", tableA, tb)},
			there: []umpdisks.Disk{numbered("sda", "S1", tableB, tb)}, want: []string{"sda"},
		},
		"another disk in its place": {
			took:  []umpdisks.Disk{numbered("sda", "S1", tableA, tb)},
			there: []umpdisks.Disk{numbered("sda", "S9", tableA, tb)}, want: []string{""},
		},
		"another size": {
			took:  []umpdisks.Disk{numbered("sda", "S1", tableA, tb)},
			there: []umpdisks.Disk{numbered("sda", "S1", tableA, 2*tb)}, want: []string{""},
		},
		"two with the same number": {
			took:  []umpdisks.Disk{numbered("sda", "S1", tableA, tb)},
			there: []umpdisks.Disk{numbered("sda", "S1", tableA, tb), numbered("sdb", "S1", "", tb)}, want: []string{""},
		},
		"no number, by the table": {
			took:  []umpdisks.Disk{unnumbered("vda", tableA, tb), unnumbered("vdb", "", tb)},
			there: []umpdisks.Disk{unnumbered("vda", "", tb), unnumbered("vdb", tableA, tb)}, want: []string{"vdb", "vda"},
		},
		"no number, the only one of its size": {
			took:  []umpdisks.Disk{unnumbered("vda", tableA, tb)},
			there: []umpdisks.Disk{unnumbered("vda", tableB, tb)}, want: []string{"vda"},
		},
		"no number, and two of its size": {
			took:  []umpdisks.Disk{unnumbered("vda", tableA, tb)},
			there: []umpdisks.Disk{unnumbered("vda", tableB, tb), unnumbered("vdb", "", tb)}, want: []string{""},
		},
		"no number, and two data disks alike": {
			took:  []umpdisks.Disk{unnumbered("vda", tableA, tb), unnumbered("vdb", "", tb), unnumbered("vdc", "", tb)},
			there: []umpdisks.Disk{unnumbered("vda", tableA, tb), unnumbered("vdb", "", tb), unnumbered("vdc", "", tb)}, want: []string{"vda", "", ""},
		},
		"a number where there was none": {
			took:  []umpdisks.Disk{unnumbered("vda", tableA, tb)},
			there: []umpdisks.Disk{numbered("sda", "S1", tableA, tb)}, want: []string{""},
		},
	} {
		c := tookAll([]string{tableA}, tc.took...)
		found := claimedDisks(refsOf(c), c.Tables, &umpdisks.Survey{Disks: tc.there})
		got := make([]string, len(found))
		for i, d := range found {
			if d != nil {
				got[i] = d.Name
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: found %q, want %q", name, got, tc.want)
		}
	}
}

// TestRefsOf: every disk of a record has a key that ump takes, its own, and the same in
// every try.
func TestRefsOf(t *testing.T) {
	c := tookAll(nil, numbered("d1", "S1", tableA, 1<<40), numbered("d1", "S2", "", 1<<40), numbered("a b/c", "S3", "", 1<<40), numbered("", "S4", "", 1<<40))
	refs := refsOf(c)
	var keys []string
	for _, r := range refs {
		keys = append(keys, r.Key)
	}
	if want := []string{"d1", "disk.1", "disk.2", "disk.3"}; !slices.Equal(keys, want) {
		t.Errorf("the keys are %q, want %q", keys, want)
	}
	if again := refsOf(c); !slices.EqualFunc(refs, again, func(a, b umpdisks.DiskRef) bool { return a.Key == b.Key }) {
		t.Errorf("the keys are %+v the next time", again)
	}
}

// lookOf is a look at these disks for the record c.
func lookOf(c *v1alpha1.DisksClaimed, disks ...umpdisks.Disk) *claimedLook {
	return lookFor(&v1alpha1.MeshiHost{}, &v1alpha1.MeshiHostDisks{}, c, &umpdisks.Survey{Disks: disks})
}

// TestErasedDisks: which disks of the record are erased. What meshi does not write to is
// named in the end, but for what is empty and had nothing of the cluster's. A disk
// without a serial number has to have the partition table of the record: another one of its
// size may have come in its place.
func TestErasedDisks(t *testing.T) {
	disk := func(change func(*umpdisks.Disk)) umpdisks.Disk {
		d := numbered("sdb", "S2", "", 1<<40)
		d.Word = umpdisks.HasData
		if change != nil {
			change(&d)
		}
		return d
	}
	bare := func(table, word string) umpdisks.Disk {
		d := unnumbered("vdb", table, 1<<40)
		d.Word = word
		return d
	}
	const nameless = "a disk of 1.1 TB"
	for name, tc := range map[string]struct {
		took    *umpdisks.Disk // as the record has it; nil for as it is now
		disk    umpdisks.Disk
		gone    bool
		began   bool // an erase did
		wrote   bool // the cluster's system ran there
		erased  bool
		remains string
		runs    bool // a system may start from it still, once the others are erased
	}{
		"a disk with data":     {disk: disk(nil), erased: true},
		"an empty one":         {disk: disk(func(d *umpdisks.Disk) { d.Word = umpdisks.Blank }), erased: true},
		"one that is gone":     {disk: disk(nil), gone: true, remains: "not in the server any more, and not erased: S2"},
		"a read-only one":      {disk: disk(func(d *umpdisks.Disk) { d.ReadOnly = true }), remains: "not erased: S2 (it is read-only)", runs: true},
		"a USB disk":           {disk: disk(func(d *umpdisks.Disk) { d.Kind = umpdisks.DiskUSB }), remains: "not erased: S2 (it is no disk of the server's own any more)", runs: true},
		"a provider's volume":  {disk: disk(func(d *umpdisks.Disk) { d.Kind = umpdisks.DiskVolume }), remains: "not erased: S2 (it is no disk of the server's own any more)", runs: true},
		"a part of something":  {disk: disk(func(d *umpdisks.Disk) { d.Unusable = "multipath device" }), remains: "not erased: S2 (it is part of a multipath device, which meshi does not write to)", runs: true},
		"an empty volume":      {disk: disk(func(d *umpdisks.Disk) { d.Kind, d.Word = umpdisks.DiskVolume, umpdisks.Blank })},
		"no number, and empty": {disk: bare("", umpdisks.Blank)},
		"an empty read-only one that the cluster had": {
			disk: disk(func(d *umpdisks.Disk) { d.ReadOnly, d.Word = true, umpdisks.Blank }), wrote: true, remains: "not erased: S2 (it is read-only)", runs: true,
		},
		"no number, and empty, and the cluster had it": {
			disk: bare("", umpdisks.Blank), wrote: true, remains: "not erased: " + nameless + " (it looks empty, but has no serial number, so it was not overwritten)",
		},
		"no number, and empty by an erase that began":       {disk: bare("", umpdisks.Blank), began: true, wrote: true, erased: true},
		"no number, with the record's table":                {disk: bare(tableB, umpdisks.HasData), erased: true},
		"no number, with a table that the install made":     {took: new(umpdisks.Disk), disk: bare(tableA, umpdisks.HasData), erased: true},
		"no number, with another table":                     {took: new(umpdisks.Disk), disk: bare(tableB, umpdisks.HasData), remains: "not erased: " + nameless + " (" + untold + ")", runs: true},
		"no number, with another table, and an erase began": {took: new(umpdisks.Disk), disk: bare(tableB, umpdisks.HasData), began: true, remains: "not erased: " + nameless + " (" + untold + ")", runs: true},
		"no number and no table, with data":                 {disk: bare("", umpdisks.HasData), remains: "not erased: " + nameless + " (" + untold + ")", runs: true},
	} {
		first := numbered("sda", "S1", tableA, 1<<40)
		took := tc.disk
		if tc.took != nil {
			took.Table = tc.took.Table
		}
		c := tookAll([]string{tableA}, first, took)
		if tc.began {
			c.Erase = "{}"
		}
		look := lookOf(c, first, tc.disk)
		look.wrote = tc.wrote
		if look.found[1] = &tc.disk; tc.gone {
			look.found[1] = nil
		}
		l := look.disks()
		job := l.job(look.refs)
		if erased := len(job) == 2; erased != tc.erased || job[0].Key != look.refs[0].Key {
			t.Errorf("%s: %+v are erased", name, job)
		}
		if got := l.remains(); got != tc.remains {
			t.Errorf("%s: remains %q, want %q", name, got, tc.remains)
		}
		if l.stops() == tc.runs {
			t.Errorf("%s: a system may still start %v", name, !tc.runs)
		}
	}

	// the same disk twice in the record, and the one with the system missing
	one := numbered("sda", "S1", tableA, 1<<40)
	twice := lookOf(tookAll([]string{tableA}, one, one), one)
	if l := twice.disks(); len(l.job(twice.refs)) != 1 || l.remains() != "" || !l.stops() {
		t.Errorf("one disk twice: %+v", l)
	}
	gone := lookOf(tookAll([]string{tableA}, one))
	if l := gone.disks(); l.stops() || len(l.job(gone.refs)) != 0 {
		t.Errorf("the disk with the system is missing: %+v", l)
	}
	small := numbered("mmcblk0boot0", "S1", "", 4<<20)
	tiny := lookOf(tookAll(nil, small), small)
	tiny.wrote = true
	if l := tiny.disks(); l[0].LeftOut != looksEmpty {
		t.Errorf("a very small, empty disk: %+v", l)
	}
}

// TestErasedRecord: the next install of the same machine takes the record of an erase away
// that had begun before it: that one says nothing of what the install writes.
func TestErasedRecord(t *testing.T) {
	disk := numbered("sda", "S1", tableA, 1<<40)
	was := tookAll([]string{tableA}, disk)
	was.Erase = "{}"
	adds := tookAll([]string{tableB}, disk)
	for id, want := range map[string]string{was.OperationID: "{}", was.OperationID + "-2": ""} {
		adds.OperationID = id
		if got, err := addClaimed(was, adds); err != nil || got.Erase != want {
			t.Errorf("the record %q is %+v, %v after %s", was.Erase, got, err, id)
		}
	}
}

// TestFar: how far an erase is, as people read it.
func TestFar(t *testing.T) {
	l := giveBackDisks{
		{Key: "d1", Name: "S1", System: true}, {Key: "d2", Name: "S2"}, {Key: "d3", Name: "S3", Missing: true}, {Key: "d4", Name: "S4", LeftOut: "it is read-only"},
	}
	if got := l.far(); got != "" {
		t.Errorf("before an erase: %q", got)
	}
	l.take(nil, install.EraseState{Disks: []install.ErasedDisk{{Key: "d1", Phase: install.EraseDone, Done: 100, Total: 100}, {Key: "d2", Phase: install.EraseZeros, Done: 319, Total: 1000}}})
	if got, want := l.far(), "1 of 2 disks is done, S2 to 31 %"; got != want {
		t.Errorf("in the middle: %q, want %q", got, want)
	}
	l.take(nil, install.EraseState{Disks: []install.ErasedDisk{{Key: "d2", Phase: install.EraseFailed, Done: 319, Total: 1000, Reason: "a write\nfailed"}}})
	if got, want := l.holds(), "S2: a write failed"; got != want {
		t.Errorf("a disk failed: %q, want %q", got, want)
	}
	l.take(nil, install.EraseState{Disks: []install.ErasedDisk{{Key: "d2", Phase: install.EraseDone, Done: 1000, Total: 1000}}})
	if got, want := l.far(), "2 of 2 disks are done"; got != want || l.holds() != "" {
		t.Errorf("all of it: %q and %q, want %q", got, l.holds(), want)
	}
}

// system is a system on a disk, on a partition of it; runs says that it is the one that
// answers.
func system(survey *umpdisks.Survey, name string, disk umpdisks.Disk, runs bool) {
	key := fmt.Sprintf("t%d", len(survey.Things)+1)
	survey.Things = append(survey.Things, umpdisks.Thing{Key: key, On: []string{disk.Key}, Kind: umpdisks.KindPartition, Name: disk.Name + "1", Holds: "ext4", Role: umpdisks.RoleSystem, Size: 1 << 39, Used: 1 << 30, Written: -1,
		Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "e1b2c3d4-0000-4000-8000-00000000000" + key[1:]}}})
	survey.Systems = append(survey.Systems, umpdisks.System{Name: name, Root: key, Running: runs, Mounts: []umpdisks.SystemMount{{Thing: key, At: "/"}}})
}

// TestStillCluster: what has to speak for it that the disks hold what the cluster left.
// Another partition table on the disk with the cluster's system speaks against
// everything, and so does a system that the cluster did not leave. Where an install did not
// go through, what is there has to be what it left, or what was there before it, as long
// as it wrote nothing: an installer wipes all the disks first, so an old system that is on
// any of them after that came back later. A decision that allows anything says nothing of
// what came after it.
func TestStillCluster(t *testing.T) {
	const tb = int64(1) << 40
	const elsewise = "there is something else on it than clusters/worker-1 left"
	const tableOld, tableNew = "a1b2c3d4-0000-4000-8000-0000000000dd", "a1b2c3d4-0000-4000-8000-0000000000ee"
	sys, data := numbered("sda", "S1", tableA, tb), numbered("sdb", "S2", "", tb)
	sys.Key, data.Key = "d0000000001", "d0000000002"
	with := func(d umpdisks.Disk, table, word string) umpdisks.Disk { d.Table, d.Word = table, word; return d }
	empty, old, other := with(sys, "", umpdisks.Blank), with(sys, tableOld, umpdisks.HasData), with(sys, tableNew, umpdisks.HasData)
	cut, old2 := with(sys, "", umpdisks.CannotTell), with(data, tableOld, umpdisks.OldSystem)
	on := func(name string, disk umpdisks.Disk, runs bool) func(*umpdisks.Survey) {
		return func(s *umpdisks.Survey) { system(s, name, disk, runs) }
	}
	lvm := func(s *umpdisks.Survey) {
		s.Things = append(s.Things, umpdisks.Thing{Key: "t1", On: []string{sys.Key}, Kind: umpdisks.KindWholeDisk, Name: "sda", Holds: "LVM2_member", Role: umpdisks.RoleCarrier, Used: -1, Written: -1})
	}
	// failed is an install of the machine that did not go through, and whose decision
	// was made from a look at disks with the old system, or without a look (allow)
	type failed struct {
		allow string // "" for the decision that lists what goes
		by    string // who decided; the machine itself for ""
		used  string // the operation that used the decision; the last install for ""
		wrote bool   // an installer may have written
		ended bool   // it did go through
		keeps bool   // the decision keeps the data
	}
	for name, tc := range map[string]struct {
		there  []umpdisks.Disk
		has    func(*umpdisks.Survey) // what else the look shows
		second bool                   // the old system was on the second disk, and nothing on the first
		erase  string                 // the record of an erase that began
		failed *failed
		why    string // why nothing is erased; "" where the disks are
	}{
		"as it left them":                                 {there: []umpdisks.Disk{sys, data}, has: on("Talos", sys, false)},
		"with data on the second one":                     {there: []umpdisks.Disk{sys, with(data, tableB, umpdisks.HasData)}},
		"another table":                                   {there: []umpdisks.Disk{other, data}, why: elsewise},
		"another table, and an erase had begun":           {there: []umpdisks.Disk{other, data}, erase: "{}", why: elsewise},
		"the table from before the install":               {there: []umpdisks.Disk{old, data}, why: elsewise},
		"no table any more":                               {there: []umpdisks.Disk{cut, data}, why: elsewise},
		"no table, as an erase had begun":                 {there: []umpdisks.Disk{cut, data}, erase: "{}"},
		"no table, as an erase had begun, and partitions": {there: []umpdisks.Disk{cut, data}, erase: "{}", has: on("Debian 13", sys, false), why: elsewise},
		"no table, as an erase had begun, and LVM":        {there: []umpdisks.Disk{cut, data}, erase: "{}", has: lvm, why: elsewise},
		"no table, as an erase had begun, and too much to list": {
			there: []umpdisks.Disk{cut, data}, erase: "{}", has: func(s *umpdisks.Survey) { s.TooMany = 900 }, why: elsewise,
		},
		"all empty":                          {there: []umpdisks.Disk{empty, data}},
		"the system's one is empty":          {there: []umpdisks.Disk{empty, with(data, tableB, umpdisks.HasData)}, why: elsewise},
		"the second one is gone":             {there: []umpdisks.Disk{sys}},
		"the system's one is gone":           {there: []umpdisks.Disk{data}, why: "a disk that clusters/worker-1 took is not in the server any more (S1)"},
		"the system's one is gone, and data": {there: []umpdisks.Disk{with(data, tableB, umpdisks.HasData)}, why: elsewise},
		"none is there":                      {there: []umpdisks.Disk{numbered("sda", "S9", tableA, tb)}, why: "none of the disks that clusters/worker-1 took is in the server"},

		"another system on the second disk":    {there: []umpdisks.Disk{sys, with(data, tableB, umpdisks.OldSystem)}, has: on("Debian 13", data, false), why: elsewise + " (Debian 13 on S2)"},
		"another system runs from a new disk":  {there: []umpdisks.Disk{sys, data, numbered("sdc", "S3", tableB, tb)}, has: on("Debian 13", numbered("sdc", "S3", tableB, tb), true), why: elsewise + " (Debian 13 on S3)"},
		"another system stands on a new disk":  {there: []umpdisks.Disk{sys, data, numbered("sdc", "S3", tableB, tb)}, has: on("Debian 13", numbered("sdc", "S3", tableB, tb), false)},
		"the cluster's own runs":               {there: []umpdisks.Disk{sys, data}, has: on("Ubuntu 24.04", sys, true)},
		"a system runs, and nobody knows from": {there: []umpdisks.Disk{sys, data}, has: func(s *umpdisks.Survey) { s.Systems = []umpdisks.System{{Name: "NixOS 25.11", Running: true}} }, why: elsewise + " (NixOS 25.11, which runs on it, and not from a disk that meshi knows)"},

		"an install wrote nothing":                                 {there: []umpdisks.Disk{old, data}, failed: &failed{}, has: on("Debian 12", sys, false)},
		"an install wrote nothing, and the old system runs":        {there: []umpdisks.Disk{old, data}, failed: &failed{}, has: on("Debian 12", sys, true)},
		"an install wrote nothing, by a person's decision":         {there: []umpdisks.Disk{old, data}, failed: &failed{by: "user:anna"}},
		"an install wrote nothing, and anything was allowed":       {there: []umpdisks.Disk{old, data}, failed: &failed{allow: umpdisks.AllowAnything}},
		"an install wrote nothing, and another system came":        {there: []umpdisks.Disk{other, data}, failed: &failed{}, why: elsewise},
		"an install wrote nothing, anything allowed, another came": {there: []umpdisks.Disk{other, data}, failed: &failed{allow: umpdisks.AllowAnything}, why: elsewise},
		"an install wrote nothing, anything allowed, LVM came":     {there: []umpdisks.Disk{cut, data}, failed: &failed{allow: umpdisks.AllowAnything}, has: lvm, why: elsewise},
		"an install was cut off":                                   {there: []umpdisks.Disk{cut, data}, failed: &failed{wrote: true}},
		"an install was cut off, and LVM came":                     {there: []umpdisks.Disk{cut, data}, failed: &failed{wrote: true, allow: umpdisks.AllowAnything}, has: lvm, why: elsewise},
		"an install wrote, and another system came":                {there: []umpdisks.Disk{other, data}, failed: &failed{wrote: true}, why: elsewise},
		"an install wrote, anything allowed, another came":         {there: []umpdisks.Disk{other, data}, failed: &failed{wrote: true, allow: umpdisks.AllowAnything}, why: elsewise},
		"an install wrote, an old system allowed, another came":    {there: []umpdisks.Disk{with(sys, tableNew, umpdisks.OldSystem), data}, failed: &failed{wrote: true, allow: umpdisks.AllowOldSystem}, why: elsewise},
		"an install wrote, and the old system came back":           {there: []umpdisks.Disk{old, data}, failed: &failed{wrote: true}, why: elsewise},
		"an install wrote, and the second disk has data":           {there: []umpdisks.Disk{sys, with(data, tableB, umpdisks.HasData)}, failed: &failed{wrote: true}},
		"a decision about the next install":                        {there: []umpdisks.Disk{old, data}, failed: &failed{by: "user:anna", used: "another"}, why: elsewise},
		"a decision that keeps the data":                           {there: []umpdisks.Disk{old, data}, failed: &failed{keeps: true}, has: on("Debian 12", sys, false), why: elsewise},
		"the install went through":                                 {there: []umpdisks.Disk{old, data}, failed: &failed{ended: true}, why: elsewise},

		"an install wrote nothing, and the old system is on the second disk": {there: []umpdisks.Disk{empty, old2}, second: true, failed: &failed{}, has: on("Debian 12", data, false)},
		"an install wrote, and wiped the old system on the second disk":      {there: []umpdisks.Disk{sys, data}, second: true, failed: &failed{wrote: true}},
		"an install wrote, and the old system came back on the second disk": {
			there: []umpdisks.Disk{sys, old2}, second: true, failed: &failed{wrote: true}, has: on("Debian 12", data, false), why: elsewise + " (Debian 12 on S2)",
		},
		"an install wrote, and the old system came back on the second disk, and runs": {
			there: []umpdisks.Disk{sys, old2}, second: true, failed: &failed{wrote: true}, has: on("Debian 12", data, true), why: elsewise + " (Debian 12 on S2)",
		},
		"an install wrote, an old system allowed, and it came back on the second disk": {
			there: []umpdisks.Disk{sys, old2}, second: true, failed: &failed{wrote: true, allow: umpdisks.AllowOldSystem}, has: on("Debian 12", data, false), why: elsewise + " (Debian 12 on S2)",
		},
		"an install wrote, anything allowed, and the old system came back on the second disk": {
			there: []umpdisks.Disk{sys, old2}, second: true, failed: &failed{wrote: true, allow: umpdisks.AllowAnything}, has: on("Debian 12", data, false), why: elsewise + " (Debian 12 on S2)",
		},
		"an install wrote, which its table alone says, and the old system came back on the second disk": {
			there: []umpdisks.Disk{sys, old2}, second: true, failed: &failed{}, has: on("Debian 12", data, false), why: elsewise + " (Debian 12 on S2)",
		},
		"an install was cut off before its table, and the old system came back on the second disk": {
			there: []umpdisks.Disk{cut, old2}, second: true, failed: &failed{wrote: true}, has: on("Debian 12", data, false), why: elsewise,
		},
		"an install was cut off before its table, and the first disk looks empty": {
			there: []umpdisks.Disk{empty, old2}, second: true, failed: &failed{wrote: true, allow: umpdisks.AllowAnything}, has: on("Debian 12", data, false), why: elsewise,
		},
	} {
		look := func(disks []umpdisks.Disk, has func(*umpdisks.Survey)) *umpdisks.Survey {
			s := &umpdisks.Survey{Format: umpdisks.Format, From: umpdisks.FromRescue, Root: true, Boot: "b1", Disks: disks}
			if has != nil {
				has(s)
			}
			return s
		}
		survey := look(tc.there, tc.has)
		h := &v1alpha1.MeshiHost{}
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
		d := &v1alpha1.MeshiHostDisks{}
		was, before := []umpdisks.Disk{old, data}, on("Debian 12", sys, false)
		if tc.second {
			was, before = []umpdisks.Disk{empty, old2}, on("Debian 12", data, false)
		}
		c := tookAll([]string{tableA}, was...)
		c.Erase = tc.erase
		if f := tc.failed; f != nil {
			d.Spec.Decision = decided(t, look(was, before), f.allow, f.keeps)
			d.Spec.Decision.By, d.Spec.Decision.UsedBy = nonEmpty(f.by, byMachine), nonEmpty(f.used, takenID)
			state := v1alpha1.InstallFailed
			if f.ended {
				state = v1alpha1.InstallSucceeded
			}
			if h.Status.Installs = []v1alpha1.HostInstall{{OperationID: takenID, By: byMachine, State: state}}; f.wrote {
				d.Status.Written = &v1alpha1.DisksWritten{OperationID: takenID, Disks: c.Disks, Tables: c.Tables}
			}
		}
		d.Status.Claimed = c
		ok, why := lookFor(h, d, c, survey).stillCluster(h, d)
		if ok != (tc.why == "") || why != tc.why {
			t.Errorf("%s: %v, %q, want %q", name, ok, why, tc.why)
		}
	}
}

// decided is a decision to erase the disks of a look, or one that keeps the data there;
// allow is what one that is made without a look allows.
func decided(t *testing.T, survey *umpdisks.Survey, allow string, keeps bool) *v1alpha1.DiskDecision {
	t.Helper()
	wish := umpdisks.Wish{Way: umpdisks.WayErase}
	if keeps {
		wish.Way = umpdisks.WayKeep
	}
	kept := &v1alpha1.DiskDecision{Source: v1alpha1.DecisionByPerson, At: metav1.Now(), Survey: "look"}
	if wish.Allow = allow; allow != "" {
		survey, kept.Survey = nil, ""
	}
	decision, plan := hostdisks.Make(survey, wish, umpdisks.Machine{})
	if decision == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(decision)
	if err != nil {
		t.Fatal(err)
	}
	kept.Text, kept.Hash = text, decision.Hash()
	if _, err := hostdisks.ReadDecision(kept); err != nil {
		t.Fatal(err)
	}
	return kept
}
