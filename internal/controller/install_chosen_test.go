// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"slices"
	"strings"
	"testing"

	umpdisks "github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// archiveFS is the file system of the files that stay on sdb.
const archiveFS = "f1a2b3c4-5d6e-4f70-8192-a3b4c5d6e7f8"

// archiveSurvey is a machine with the old system on nvme0n1, nothing on
// sda, and files that must stay on sdb.
func archiveSurvey(s *umpdisks.Survey) *umpdisks.Survey {
	s.Disks = append(s.Disks, umpdisks.Disk{Key: "sdb", Name: "sdb", Model: "ST4000NM0035-1V4107", Size: 4000787030016, Kind: umpdisks.DiskHDD,
		IDs: []umpdisks.Identity{{Kind: umpdisks.IDNAA, Value: "5000c500a1b2c3e5"}, {Kind: umpdisks.IDSerialVPD, Value: "zc1fghij"}}})
	s.Things = append(s.Things, umpdisks.Thing{Key: "files", On: []string{"sdb"}, Kind: umpdisks.KindWholeDisk, Name: "sdb", Holds: "ext4",
		Label: "archive", Size: 4000787030016, Used: 812 << 30, Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: archiveFS}}})
	return s
}

// hasArchive says whether a look at the disks finds sdb's files.
func hasArchive(s *umpdisks.Survey) bool {
	return slices.ContainsFunc(s.Things, func(x umpdisks.Thing) bool {
		return x.Label == "archive" && slices.Contains(x.Contents, umpdisks.Identity{Kind: umpdisks.IDFS, Value: archiveFS})
	})
}

// TestInstallChosenDisks: an install that a person told which disks to
// write: the system goes on nvme0n1, sda is erased, and sdb with its files
// stays as it was; the look afterwards passed. Where sdb is gone by the
// look afterwards, the install has succeeded all the same, the look
// afterwards failed, and the message names what is missing.
func TestInstallChosenDisks(t *testing.T) {
	s := needSuite(t)
	for _, gone := range []bool{false, true} {
		name := "kept"
		if gone {
			name = "gone afterwards"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType})
			if err := d.srv.SetDisks(archiveSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
			survey := d.keepSurvey()
			uses := map[string]string{"nvme0n1": umpdisks.UseSystem, "sda": umpdisks.UseErase, "sdb": umpdisks.UseLeave}
			w := umpdisks.Wish{Way: umpdisks.WayDisks}
			names := map[string]string{}
			for _, disk := range survey.Disks {
				w.Disks = append(w.Disks, umpdisks.DiskWish{Key: disk.Key, Use: uses[disk.Name]})
				names[disk.Key] = disk.Name
			}
			decision := d.decideInstall(w)
			req := d.install(decision)
			h := d.run(v1alpha1.StepRunInstaller)
			kept := d.s.hostDisks(t, d.key)
			var written []string
			if kept.Status.Written != nil {
				for _, wd := range kept.Status.Written.Disks {
					written = append(written, names[wd.Key]+" "+wd.Use)
				}
			}
			slices.Sort(written)
			if want := []string{"nvme0n1 " + umpdisks.UseSystem, "sda " + umpdisks.UseErase}; !slices.Equal(written, want) {
				t.Errorf("the install is to write to %q, want %q", written, want)
			}
			if gone {
				h = d.run(v1alpha1.StepLookAfter)
				if err := d.srv.LoseDisk("sdb"); err != nil {
					t.Fatal(err)
				}
			}
			h = d.run("")
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			after := d.s.hostDisks(t, d.key).Status.Afterwards
			if after == nil || after.OperationID != req.ID {
				t.Fatalf("afterwards %+v", after)
			}
			if !gone {
				if !hasArchive(d.srv.Disks()) {
					t.Errorf("sdb's files are gone: %+v", d.srv.Disks().Things)
				}
				if after.Result != v1alpha1.AfterwardsPassed || len(after.Missing) > 0 || !strings.Contains(op.Message, "is installed as web-01") {
					t.Errorf("afterwards %+v: %s", after, op.Message)
				}
				return
			}
			if after.Result != v1alpha1.AfterwardsFailed || len(after.Missing) == 0 ||
				!strings.Contains(op.Message, "Installed, but not mounted or not there: ") || !strings.Contains(op.Message, "archive") {
				t.Errorf("afterwards %+v: %s", after, op.Message)
			}
			if in := v1alpha1.LatestInstall(h); in == nil || in.State != v1alpha1.InstallSucceeded || in.Way != umpdisks.WayDisks {
				t.Errorf("install %+v", in)
			}
		})
	}
}

// TestNameWritten: a disk the installer writes to takes the key and model
// of the decision's disk with an identity in common, else of the only one
// of its size and use; none where two fit.
func TestNameWritten(t *testing.T) {
	dec := &umpdisks.Decision{Write: []umpdisks.DiskRef{
		{Key: "d1", Model: "SAMSUNG MZVL2512HCJQ-00B00", Size: 512110190592, Use: umpdisks.UseSystem,
			IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialNVMe, Value: "s675nx0t123456"}}},
		{Key: "d2", Model: "ST4000NM0035-1V4107", Size: 4000787030016, Use: umpdisks.UseErase},
		{Key: "d3", Model: "ST4000NM0035-1V4107", Size: 4000787030016, Use: umpdisks.UseSystem},
		{Key: "d4", Model: "ST4000NM0035-1V4107", Size: 4000787030016, Use: umpdisks.UseSystem},
	}}
	w := &umpdisks.Written{Disks: []umpdisks.DiskRef{
		{Size: 512110190592, Use: umpdisks.UseSystem, IDs: []umpdisks.Identity{{Kind: umpdisks.IDSerialNVMe, Value: "S675NX0T123456"}}},
		{Size: 4000787030016, Use: umpdisks.UseErase},
		{Size: 4000787030016, Use: umpdisks.UseSystem},
	}}
	nameWritten(w, dec)
	var got []string
	for _, d := range w.Disks {
		got = append(got, d.Key+" "+d.Model)
	}
	if want := []string{"d1 SAMSUNG MZVL2512HCJQ-00B00", "d2 ST4000NM0035-1V4107", " "}; !slices.Equal(got, want) {
		t.Errorf("named %q, want %q", got, want)
	}
}
