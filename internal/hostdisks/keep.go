// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ofzhur/ump/pkg/disks"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file says of a decision what it keeps: ump lists it, and meshi
// counts and names it for the records and messages of an install that
// replaces the system and keeps the data (docs/hosts.md, "Keeping the
// data").

// wayKeep is what the way keep is called.
const wayKeep = "keep the data, replace the system"

// KeepsData says whether a decision leaves data on a disk that it writes
// to: the way keep, or any other that lists something known as staying
// there. Such a server is not for others: whoever installs it next has to
// know what is to stay.
func KeepsData(d *disks.Decision) bool {
	if d.Way == disks.WayKeep {
		return true
	}
	return slices.ContainsFunc(d.Stays, func(it disks.Item) bool { return holdsData(it) && onWritten(d, it) })
}

// KeptForOwn is KeepsData of a decision as a MeshiHostDisks keeps it; false
// for none, and for one that cannot be read.
func KeptForOwn(kept *v1alpha1.DiskDecision) bool {
	if kept == nil {
		return false
	}
	d, err := ReadDecision(kept)
	return err == nil && KeepsData(d)
}

// Unfinished is what an install wrote to by the host's decision, the way
// keep, where it did not go through (status.written): the next one with that
// decision takes it for its own and goes on. nil for none. The decision may
// have been saved again since, or taken back and made again, which takes the
// install's mark off it; the install's entry has its hash.
//
// Such a decision holds until that system is written: nobody can make it
// again from a look, for the old system is gone, or half gone. What was to be
// lost is lost already, and the install compares what is to stay before it
// writes.
func Unfinished(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) *v1alpha1.DisksWritten {
	if d == nil || d.Spec.Decision == nil || d.Status.Written == nil {
		return nil
	}
	w := d.Status.Written
	in := v1alpha1.InstallOf(h, w.OperationID)
	if in == nil || in.Way != v1alpha1.DisksWayKeep || in.State == v1alpha1.InstallSucceeded || in.Decision != d.Spec.Decision.Hash {
		return nil
	}
	return w
}

// LeftBy is Unfinished for a decision of any way: what an install wrote to by the
// host's decision, which has its mark, where it did not go through. The next install
// with that decision goes on with it, so what was written is nothing that somebody
// put there since. nil for none.
func LeftBy(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) *v1alpha1.DisksWritten {
	if d != nil && wroteBy(h, d, d.Spec.Decision) {
		return d.Status.Written
	}
	return Unfinished(h, d)
}

// HalfWritten says whether an earlier install may have left the host's disks
// half-written: status.written names one that did not go through, whatever
// decision it wrote by, or the host is held for one (a database that lost its last
// changes may have lost what the installer was to write to). What an install that did
// go through wrote is the system that runs.
func HalfWritten(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
	if v1alpha1.HalfWritten(h) {
		return true
	}
	if d == nil || d.Status.Written == nil || d.Status.Written.OperationID == "" {
		return false
	}
	in := v1alpha1.InstallOf(h, d.Status.Written.OperationID)
	return in == nil || in.State != v1alpha1.InstallSucceeded
}

// installedWith says whether an install went through that made of the host's
// decision one for itself alone: one of the way keep, which is about the system that
// it replaced, or one that a cluster's machine asked for, whose system is on the disks.
func installedWith(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision) bool {
	if kept == nil || kept.UsedBy == "" {
		return false
	}
	in := v1alpha1.InstallOf(h, kept.UsedBy)
	return in != nil && in.State == v1alpha1.InstallSucceeded && (in.Way == v1alpha1.DisksWayKeep || v1alpha1.ForMachine(in.By))
}

// StaleLook says whether an install wrote to the host's disks after the
// look that meshi keeps of them, and has not looked since: a decision that
// keeps the data and is made from it would be about a system that is gone.
// The look in the rescue system comes right before the installer starts, and
// may bear the same second.
func StaleLook(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
	if d == nil || d.Status.Survey == nil {
		return false
	}
	return slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool { return wroteSince(d, in) })
}

// wroteSince is StaleLook for one install; d has a look.
func wroteSince(d *v1alpha1.MeshiHostDisks, in v1alpha1.HostInstall) bool {
	wrote := in.State == v1alpha1.InstallSucceeded || d.Status.Written != nil && d.Status.Written.OperationID == in.OperationID
	return wrote && in.StartedAt != nil && !in.StartedAt.Before(&d.Status.Survey.At)
}

// WrittenOver says whether the look that meshi keeps found empty disks, and an
// install wrote to them since (StaleLook): nothing of what it says is so any
// more. One that found something still says what somebody has to decide about.
// An install that still runs does not count: status.written has what it is to
// write to before it writes, and goes again where it did not.
func WrittenOver(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
	if d == nil || d.Status.Survey == nil {
		return false
	}
	op := h.Status.LastOperation
	if !slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool {
		runs := in.State == v1alpha1.InstallRunning && op != nil && op.ID == in.OperationID && op.State == v1alpha1.OperationRunning
		return wroteSince(d, in) && !runs
	}) {
		return false
	}
	s, ok := Decode(d.Status.Survey)
	return ok && s.Word() == disks.Blank
}

// InstalledSince says whether an installer started on the server after the look
// that status.disks tells of, however that install ended: what was found there may
// be gone, and a system may run that no look saw. (StaleLook tells the installs
// that wrote for sure.)
func InstalledSince(h *v1alpha1.MeshiHost) bool {
	d := h.Status.Disks
	return d != nil && slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool {
		return in.StartedAt != nil && (d.At == nil || !in.StartedAt.Before(d.At))
	})
}

// noMounts is why a look cannot be used to keep the data (withoutMounts).
const noMounts = "this look does not say where the old system mounts its volumes: look at the server again. If the new look does not say it either, the system's /etc/fstab names none: choose disk by disk"

// withoutMounts says whether a decision that keeps the data is about a system
// of which the look says nothing of what it mounts. Looks that v0.1.0-rc.4 of
// meshi or an older one kept have no such lines, and are like any other else.
// A decision made from one would format no separate /boot and mount nothing,
// and the installer's plan would show that only once the server was shut down.
func withoutMounts(s *disks.Survey, d *disks.Decision) bool {
	return d.Keep != nil && slices.ContainsFunc(s.Systems, func(y disks.System) bool {
		return len(y.Mounts) == 0 && slices.ContainsFunc(s.Things, func(t disks.Thing) bool {
			return t.Key == y.Root && slices.ContainsFunc(append(slices.Clone(t.Contents), t.Place...), func(id disks.Identity) bool { return knownBy(d.Keep.Root, id) })
		})
	})
}

// How the differences begin that end every install with a decision of the way
// keep which wrote before: ump's, where the installer finds nothing of the
// old system any more, or another system in its place.
const (
	NoOldSystem    = "the installer finds no old system on "
	ReplacedSystem = "the installer would replace the system on "
)

// overAndDone says whether a check found that the system a decision is about
// is gone for good. Any other difference may pass, as that of a disk that was
// missing once.
func overAndDone(check *v1alpha1.DiskCheck) bool {
	return check != nil && slices.ContainsFunc(check.Differences, func(text string) bool {
		return strings.HasPrefix(text, NoOldSystem) || strings.HasPrefix(text, ReplacedSystem)
	})
}

// onWritten says whether an item lies on a disk that the decision writes
// to, or a part of it does.
func onWritten(d *disks.Decision, it disks.Item) bool {
	return slices.ContainsFunc(it.Disks, func(key string) bool {
		return slices.ContainsFunc(d.Write, func(w disks.DiskRef) bool { return w.Key == key })
	})
}

// holdsData says whether an item is a volume or partition of its own with
// something on it: not one that carries others, swap, an empty one, or what
// a machine starts from.
func holdsData(it disks.Item) bool {
	switch it.Role {
	case disks.RoleCarrier, disks.RoleSwap, disks.RoleEmpty, disks.RoleBoot:
		return false
	}
	return true
}

// Kept are the volumes and partitions with data that a decision leaves as
// they are; not the old root, whose files the way keep may keep in a folder.
// A btrfs of which the old root is one subvolume counts for the others.
func Kept(d *disks.Decision) []disks.Item {
	var out []disks.Item
	for _, it := range d.Stays {
		if holdsData(it) && !(d.Keep != nil && it.At == "/" && len(MountsOf(d, it)) == 0) {
			out = append(out, it)
		}
	}
	return out
}

// sameThing says whether two items are one thing: the same contents and
// place.
func sameThing(a, b disks.Item) bool {
	return slices.Equal(a.Contents, b.Contents) && slices.Equal(a.Place, b.Place) && a.Name == b.Name
}

// MountsOf are the places where the new system mounts something of
// Decision.Stays, with the way keep; none with another way (d may be nil).
func MountsOf(d *disks.Decision, it disks.Item) []disks.Mount {
	if d == nil || d.Keep == nil {
		return nil
	}
	var out []disks.Mount
	for _, m := range d.Keep.Mounts {
		if knownBy(it, m.ID) {
			out = append(out, m)
		}
	}
	return out
}

// NotUnmounted names the file systems, of those with these UUIDs, that the old
// system of a decision of the way keep had mounted (mounted: its root, and what
// the new system mounts again), and those that it had not (others). Each has its
// name and place in the decision, or else what the map says of it.
func NotUnmounted(d *disks.Decision, uuids map[string]string) (mounted, others []string) {
	if d == nil || d.Keep == nil {
		return nil, slices.Sorted(maps.Values(uuids))
	}
	left := maps.Clone(uuids)
	note := func(it disks.Item, at string) {
		for _, id := range it.Contents {
			uuid := strings.ToLower(id.Value)
			if _, ok := left[uuid]; ok && id.Kind == disks.IDFS {
				mounted = append(mounted, fmt.Sprintf("%s (%s)", it.Name, at))
				delete(left, uuid)
			}
		}
	}
	note(d.Keep.Root, "/")
	for _, m := range d.Keep.Mounts {
		for _, it := range d.Stays {
			if knownBy(it, m.ID) {
				at := m.Was
				if at == "" {
					at = m.At
				}
				note(it, at)
			}
		}
	}
	return mounted, slices.Sorted(maps.Values(left))
}

// knownBy says whether an item has an identity.
func knownBy(it disks.Item, id disks.Identity) bool {
	return slices.Contains(it.Contents, id) || slices.Contains(it.Place, id)
}

// espAt is where a new system has the EFI system partition.
const espAt = "/boot/efi"

// formats are the file systems that ump's installer makes.
var formats = []string{"ext2", "ext3", "ext4", "xfs", "btrfs", "vfat"}

// CanFormat says whether a wish of the way keep may name something that
// stays as to be formatted (disks.KeepWish.Format), as far as an item
// tells: ump has the last word, in the plan. That is a volume or partition
// which the new system mounts in one place, that lies on no other volume of
// the same file system, and that anybody can look into.
func CanFormat(d *disks.Decision, it disks.Item) bool {
	mounts := MountsOf(d, it)
	if len(mounts) != 1 || mounts[0].At == espAt || sameThing(it, d.Keep.Root) || it.Closed || it.Kind == disks.KindContainer || !slices.Contains(formats, it.Holds) {
		return false
	}
	same := 0
	for _, o := range d.Stays {
		if knownBy(o, mounts[0].ID) {
			same++
		}
	}
	return same == 1
}

// KeyOf is the key of an item's thing in the survey that the decision is
// made from; "" where the survey has more than one such thing.
func KeyOf(s *disks.Survey, it disks.Item) string {
	key := ""
	for i := range s.Things {
		t := &s.Things[i]
		if t.Kind != it.Kind || !slices.Equal(t.Contents, it.Contents) || !slices.Equal(t.Place, it.Place) || max(0, t.Size) != it.Size {
			continue
		}
		if key != "" {
			return ""
		}
		key = t.Key
	}
	return key
}

// maxKeptNames is how many volume groups, partitions and disks KeptNames
// names.
const maxKeptNames = 4

// KeptNames names what a decision keeps, for a sentence: the volume groups
// with the number of their volumes, everything else by its own name
// ("data" (5 volumes) and sdb1 on ZC1ABCDE). many says that it is more than
// one; the text is empty where nothing is kept.
func KeptNames(d *disks.Decision) (text string, many bool) { return namesOf(Kept(d)) }

// KeptBeside is KeptNames for what is kept on a disk that the decision
// writes to, beside the old system: an installation that takes the whole
// disk would erase it.
func KeptBeside(d *disks.Decision) (text string, many bool) {
	return namesOf(slices.DeleteFunc(Kept(d), func(it disks.Item) bool { return !onWritten(d, it) }))
}

func namesOf(items []disks.Item) (text string, many bool) {
	volumes := map[string]int{}
	var names []string
	for _, it := range items {
		group, _, ok := strings.Cut(it.Name, "/")
		if it.Kind != disks.KindVolume || !ok {
			names = append(names, it.Name)
			continue
		}
		if volumes[group] == 0 {
			names = append(names, group+"/")
		}
		volumes[group]++
	}
	for i, name := range names {
		if group, ok := strings.CutSuffix(name, "/"); ok {
			unit := "volumes"
			if volumes[group] == 1 {
				unit = "volume"
			}
			names[i] = fmt.Sprintf("%q (%d %s)", group, volumes[group], unit)
		}
	}
	if more := len(names) - maxKeptNames; more > 0 {
		names = append(names[:maxKeptNames:maxKeptNames], fmt.Sprintf("%d more", more))
	}
	switch n := len(names); n {
	case 0:
		return "", false
	case 1:
		return names[0], false
	default:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1], true
	}
}
