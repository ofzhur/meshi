// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// This file holds which disks a give-back erases, and what they have to hold for
// that (docs/hosts.md, "What is erased"). The record, status.claimed of the
// MeshiHostDisks, names the disks; the look of the step compare finds them, by
// their serial numbers, WWIDs and sizes, and says whether the cluster's system is
// still on them (claimedLook). A server number says nothing about that: somebody may
// have restored or installed another system meanwhile.

// giveBackDisk is a disk of the record, as the look of a try found it: a part of
// the operation's checkpoint.
type giveBackDisk struct {
	// Key stands for the disk in the erase, in each try the same, and Name for a
	// person: its serial number, else its model and size.
	Key  string `json:"key"`
	Name string `json:"name"`
	// System says that the cluster's system was installed on it.
	System bool `json:"system,omitempty"`
	// Table is the partition table that a disk without a serial number has, where that
	// is the one of the record, or one that the cluster's installs made: nothing else
	// tells it from another disk.
	Table string `json:"table,omitempty"`
	// Missing says that it was not found, and LeftOut why one that was found is not
	// erased. Again says that it is another entry's disk.
	Missing bool   `json:"missing,omitempty"`
	LeftOut string `json:"leftOut,omitempty"`
	Again   bool   `json:"again,omitempty"`
	// Phase, Done and Total are how far its erase is, as ump said last, and Reason
	// what stands in its way.
	Phase  install.ErasePhase `json:"phase,omitempty"`
	Done   int64              `json:"done,omitempty"`
	Total  int64              `json:"total,omitempty"`
	Reason string             `json:"reason,omitempty"`
}

// giveBackDisks are the disks of a record, in its order.
type giveBackDisks []giveBackDisk

// diskKey is the form of a disk's key that ump takes (install.EraseJob).
var diskKey = regexp.MustCompile(`^[0-9A-Za-z._-]{1,56}$`)

// smallestDisk is the size of the smallest disk that ump erases.
const smallestDisk = 16 << 20

// refsOf are the disks of the record as ump takes them, each with a key of its own.
// The key is the same in every try: nothing but an install changes the record, and
// none runs any more.
func refsOf(c *v1alpha1.DisksClaimed) []umpdisks.DiskRef {
	refs, had := writtenOf(&v1alpha1.DisksWritten{Disks: c.Disks}).Disks, map[string]bool{}
	for i := range refs {
		if key := refs[i].Key; !diskKey.MatchString(key) || had[key] {
			refs[i].Key = "disk." + strconv.Itoa(i)
		}
		had[refs[i].Key] = true
	}
	return refs
}

// ownIDs says whether a disk has an identity of its own, beside what is written on it
// and the number of its namespace, which nearly every one has the same.
func ownIDs(ids []umpdisks.Identity) bool {
	return slices.ContainsFunc(ids, func(id umpdisks.Identity) bool { return slices.Contains(diskKinds, id.Kind) && id.Value != "" })
}

// claimedDisks finds the disks of the record in a look, nil for each that is not
// there: by what identifies them, whatever the kernel calls them now. One without a
// serial number is the one with a partition table that the cluster's installs made, or
// else the only one of its size that has none either.
func claimedDisks(refs []umpdisks.DiskRef, tables []string, survey *umpdisks.Survey) []*umpdisks.Disk {
	found, taken := make([]*umpdisks.Disk, len(refs)), map[string]bool{}
	for i := range refs {
		if !ownIDs(refs[i].IDs) {
			continue
		}
		want := umpdisks.Disk{IDs: refs[i].IDs, Size: refs[i].Size}
		var hits []*umpdisks.Disk
		for j := range survey.Disks {
			if same, _ := want.Same(&survey.Disks[j]); same {
				hits = append(hits, &survey.Disks[j])
			}
		}
		if len(hits) == 1 { // (nothing tells two of them from each other)
			found[i], taken[hits[0].Name] = hits[0], true
		}
	}
	for _, sure := range []bool{true, false} {
		for i := range refs {
			if found[i] != nil || ownIDs(refs[i].IDs) {
				continue
			}
			alike := 0
			for j := range refs {
				if refs[j].Size == refs[i].Size && found[j] == nil && !ownIDs(refs[j].IDs) {
					alike++
				}
			}
			var may []*umpdisks.Disk
			for j := range survey.Disks {
				d := &survey.Disks[j]
				if d.Size == refs[i].Size && !ownIDs(d.IDs) && !taken[d.Name] && (!sure || refs[i].Use == umpdisks.UseSystem && madeBy(tables, d.Table)) {
					may = append(may, d)
				}
			}
			if len(may) == 1 && (sure || alike == 1) {
				found[i], taken[may[0].Name] = may[0], true
			}
		}
	}
	return found
}

// madeBy says whether a partition table is one of those that installs made.
func madeBy(tables []string, table string) bool {
	return table != "" && slices.ContainsFunc(tables, func(t string) bool { return strings.EqualFold(t, table) })
}

// refName names a disk of the record for a person.
func refName(ref umpdisks.DiskRef) string {
	name := surveyDiskName(umpdisks.Disk{IDs: ref.IDs, Model: ref.Model})
	for _, id := range ref.IDs {
		if name == "" && slices.Contains(diskKinds, id.Kind) {
			name = id.Value
		}
	}
	size := hostdisks.Size(ref.Size)
	if name == "" {
		return "a disk of " + size
	}
	if !ownIDs(ref.IDs) {
		name += " (" + size + ")"
	}
	return cutBytes(oneLine(name), 64)
}

// recorded are the disks of the record where no look says which of them are there.
func recorded(refs []umpdisks.DiskRef) giveBackDisks {
	out := make(giveBackDisks, len(refs))
	for i, ref := range refs {
		out[i] = giveBackDisk{Key: ref.Key, Name: refName(ref), System: ref.Use == umpdisks.UseSystem}
		if ref.Size < smallestDisk {
			out[i].LeftOut = tooSmall
		}
	}
	return out
}

// claimedLook is what a look found of the disks of a record.
type claimedLook struct {
	claimed *v1alpha1.DisksClaimed
	survey  *umpdisks.Survey
	// refs are the disks of the record, and found those of the look, nil for each that
	// is not there.
	refs  []umpdisks.DiskRef
	found []*umpdisks.Disk
	// wrote says that an installer of the machine, or the cluster's system, may have
	// written to the disks, which a partition table of its installs proves as well; and
	// half is what an install that did not go through was writing to, nil without one.
	wrote bool
	half  *umpdisks.Written
}

// lookFor finds the disks of the record in a look at the server of h; d is the host's
// MeshiHostDisks.
func lookFor(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, claimed *v1alpha1.DisksClaimed, survey *umpdisks.Survey) *claimedLook {
	refs, by := refsOf(claimed), cutBytes(v1alpha1.ConsumerRequester(h), 256)
	l := &claimedLook{claimed: claimed, survey: survey, refs: refs, found: claimedDisks(refs, claimed.Tables, survey)}
	l.wrote = h.Spec.GiveBack != nil && h.Spec.GiveBack.Provisioned
	for i := range h.Status.Installs {
		in := &h.Status.Installs[i]
		if by == "" || in.By != by {
			continue
		}
		l.wrote = l.wrote || in.State == v1alpha1.InstallSucceeded
		if w := d.Status.Written; w != nil && w.OperationID == in.OperationID {
			l.half = writtenOf(w)
		}
	}
	if w := d.Status.Written; w != nil && w.OperationID != "" && w.OperationID == claimed.OperationID {
		l.half = writtenOf(w)
	}
	l.wrote = l.wrote || l.half != nil ||
		slices.ContainsFunc(l.found, func(disk *umpdisks.Disk) bool { return disk != nil && madeBy(claimed.Tables, disk.Table) })
	return l
}

// disks is which disks of the record are erased, and why the others are not: erased are
// the server's own that ump writes to.
func (l *claimedLook) disks() giveBackDisks {
	out, had, began := make(giveBackDisks, len(l.refs)), map[string]bool{}, l.claimed.Erase != ""
	for i, ref := range l.refs {
		d, disk := &out[i], l.found[i]
		*d = giveBackDisk{Key: ref.Key, Name: refName(ref), System: ref.Use == umpdisks.UseSystem}
		switch {
		case disk == nil:
			d.Missing = true
			continue
		case had[disk.Name]:
			d.Again = true
			continue
		case disk.ReadOnly:
			d.LeftOut = "it is read-only"
		case !serversOwn(disk):
			d.LeftOut = "it is no disk of the server's own any more"
		case disk.Unusable != "":
			d.LeftOut = "it is part of a " + oneLine(cutBytes(disk.Unusable, 64)) + ", which meshi does not write to"
		case ref.Size < smallestDisk:
			d.LeftOut = tooSmall
		case ownIDs(ref.IDs) || ownIDs(disk.IDs):
		case madeBy(l.claimed.Tables, disk.Table) || sameTable(ref, disk):
			d.Table = disk.Table
		case began && disk.Table == "" && !named(l.survey, disk):
			// (ump's record of that erase says whether it is the one)
		case disk.Word == umpdisks.Blank:
			d.LeftOut = onlyLooks
		default:
			// (another one of its size may have come in its place)
			d.LeftOut = untold
		}
		if d.LeftOut != "" && disk.Word == umpdisks.Blank && (!l.wrote || d.LeftOut == tooSmall) {
			d.LeftOut = looksEmpty
		}
		had[disk.Name] = true
	}
	return out
}

// sameTable says whether a disk has the partition table that the record has of it: that
// of before the machine's first install.
func sameTable(ref umpdisks.DiskRef, disk *umpdisks.Disk) bool {
	return disk.Table != "" && strings.EqualFold(disk.Table, ref.Table)
}

// named says whether a look shows something with a name on a disk: a partition, a file
// system, LVM, a RAID, a container, a pool. An installer that was cut off leaves none of
// these without its partition table, and an erase that began leaves none either, since
// it writes over the beginning and the end of a disk first.
func named(survey *umpdisks.Survey, disk *umpdisks.Disk) bool {
	return survey.TooMany > 0 || slices.ContainsFunc(survey.Things, func(t umpdisks.Thing) bool {
		return slices.Contains(t.On, disk.Key) && t.Role != umpdisks.RoleEmpty && (t.Kind != umpdisks.KindWholeDisk || t.Holds != umpdisks.HoldsBytes)
	})
}

// What giveBackDisk.LeftOut says. looksEmpty is of a disk that ump cannot erase, and that
// the cluster wrote nothing to; onlyLooks of one that it may have written to, and that
// nothing shows but samples of it; and untold of one of which nobody can say which one
// it is.
const (
	looksEmpty = "empty"
	onlyLooks  = "it looks empty, but has no serial number, so it was not overwritten"
	tooSmall   = "it is too small to be a disk"
	untold     = "it has no serial number, and nothing tells which one it is"
)

// job are the disks that are erased, as ump takes them. One that the look did not find
// is not among them: it is not here, or nothing tells it from another one.
func (l giveBackDisks) job(refs []umpdisks.DiskRef) []umpdisks.DiskRef {
	var out []umpdisks.DiskRef
	for i, d := range l {
		if i < len(refs) && d.Key == refs[i].Key && d.LeftOut == "" && !d.Again && !d.Missing {
			ref := refs[i]
			if d.Table != "" {
				ref.Table = d.Table
			}
			out = append(out, ref)
		}
	}
	return out
}

// take keeps what ump says of the erase. left says that a disk was left out for it: one
// that has no serial number, and that ump does not find again by its own record of the
// erase. Nobody writes to it then, and it is named in the end.
func (l giveBackDisks) take(refs []umpdisks.DiskRef, st install.EraseState) (left bool) {
	for _, e := range st.Disks {
		i := slices.IndexFunc(l, func(d giveBackDisk) bool { return d.Key == e.Key })
		if i < 0 {
			continue
		}
		l[i].Missing, l[i].Phase, l[i].Done, l[i].Total, l[i].Reason = e.Missing, e.Phase, e.Done, e.Total, cutBytes(oneLine(e.Reason), 200)
		if e.Phase == install.EraseFailed && e.Path == "" && i < len(refs) && !ownIDs(refs[i].IDs) {
			l[i].LeftOut, left = untold, true
		}
	}
	return left
}

// over takes the numbers of an erase that went through off the list: what is left of it
// is which disks it did not reach.
func (l giveBackDisks) over() {
	for i := range l {
		l[i].Phase, l[i].Done, l[i].Total, l[i].Reason = "", 0, 0, ""
	}
}

// stops says whether no system can start from the record's disks once ump says that
// those it erases are unbootable: one that is missing may come back, and one that is
// left out is as it was.
func (l giveBackDisks) stops() bool {
	return !slices.ContainsFunc(l, func(d giveBackDisk) bool {
		return !d.Again && (d.System && d.Missing || d.LeftOut != "" && d.LeftOut != looksEmpty && d.LeftOut != onlyLooks)
	})
}

// remains says which disks the erase did not reach: those that are missing, and those
// that were left out; "" for none.
func (l giveBackDisks) remains() string {
	var missing, others []string
	for _, d := range l {
		switch {
		case d.Again:
		case d.Missing:
			missing = append(missing, d.Name)
		case d.LeftOut != "" && d.LeftOut != looksEmpty:
			others = append(others, d.Name+" ("+d.LeftOut+")")
		}
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "not in the server any more, and not erased: "+strings.Join(missing, ", "))
	}
	if len(others) > 0 {
		parts = append(parts, "not erased: "+strings.Join(others, ", "))
	}
	return strings.Join(parts, "; ")
}

// far says how far the erase is, disk by disk: "1 of 2 disks is done, S1 to 31 %"; ""
// where none began.
func (l giveBackDisks) far() string {
	all, done, began := 0, 0, false
	var parts []string
	for _, d := range l {
		if d.Missing || d.Again || d.LeftOut != "" {
			continue
		}
		all++
		began = began || d.Phase != "" && d.Phase != install.EraseWaiting
		switch {
		case d.Phase == install.EraseDone:
			done++
		case d.Total > 0:
			parts = append(parts, fmt.Sprintf("%s to %d %%", d.Name, int(min(float64(d.Done)/float64(d.Total), 1)*100)))
		}
	}
	if !began {
		return ""
	}
	verb := "are"
	if done == 1 {
		verb = "is"
	}
	return strings.Join(append([]string{fmt.Sprintf("%d of %d disks %s done", done, all, verb)}, parts...), ", ")
}

// holds says what stands in the way of a disk that ump could not erase; "" for nothing.
func (l giveBackDisks) holds() string {
	var parts []string
	for _, d := range l {
		if !d.Missing && !d.Again && d.LeftOut == "" && d.Phase == install.EraseFailed && d.Reason != "" {
			parts = append(parts, d.Name+": "+d.Reason)
		}
	}
	return strings.Join(parts, "; ")
}

// stillCluster says whether the disks of the record still hold what the cluster left
// there, so that they may be erased, and else why not. One of these has to be so: an
// erase of them had begun, with the leave of an earlier look; the disk with the
// cluster's system has a partition table that its installs made; all of them are empty;
// or an install did not go through, and nothing is there but what it left, or what it was
// to write over (installCovers). A disk with the cluster's system that has another
// partition table, or none and something with a name on it, is somebody else's now,
// whatever speaks for the others, and also after an erase began; only such an install
// explains it. So is a server with an operating system on it that is not the cluster's
// (otherSystem).
func (l *claimedLook) stillCluster(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) (ok bool, why string) {
	consumer, began := consumerText(l.claimed.Consumer), l.claimed.Erase != ""
	here, blank, proven, anew, gone := 0, 0, false, false, ""
	for i, disk := range l.found {
		if disk == nil {
			gone = nonEmpty(gone, refName(l.refs[i]))
			continue
		}
		here++
		empty := disk.Word == umpdisks.Blank
		if empty {
			blank++
		}
		if l.refs[i].Use != umpdisks.UseSystem {
			continue
		}
		switch {
		case madeBy(l.claimed.Tables, disk.Table):
			proven = true
		case disk.Table != "", !empty && (!began || named(l.survey, disk)):
			anew = true
		}
	}
	covers := l.installCovers(h, d)
	switch {
	case here == 0:
		return false, "none of the disks that " + consumer + " took is in the server"
	case !anew && (began || proven), blank == len(l.found), covers:
		if other := l.otherSystem(covers); other != "" {
			return false, elseThere(l.claimed.Consumer) + " (" + other + ")"
		}
		return true, ""
	case gone != "" && !anew && blank == here:
		return false, "a disk that " + consumer + " took is not in the server any more (" + gone + ")"
	}
	return false, elseThere(l.claimed.Consumer)
}

// elseThere is why nothing is erased on a server with another system.
func elseThere(c v1alpha1.HostConsumer) string {
	return "there is something else on it than " + consumerText(c) + " left"
}

// otherSystem names an operating system on the server that is not the cluster's, and
// where it is; "" for none. The cluster's own is on a disk with a partition table that
// its installs made; where its install did not go through and covers the disks (covers),
// the one from before may be there still. The system that runs on the server has to be on
// these disks alone: one that runs from another place is somebody else's, and a restart
// would stop it.
func (l *claimedLook) otherSystem(covers bool) string {
	own, took := map[string]bool{}, map[string]bool{}
	for _, disk := range l.found {
		if disk != nil {
			own[disk.Key], took[disk.Key] = covers || madeBy(l.claimed.Tables, disk.Table), true
		}
	}
	for _, sys := range l.survey.Systems {
		name, on := nonEmpty(cutBytes(oneLine(sys.Name), 64), "another system"), disksUnder(l.survey, sys.Root)
		for _, disk := range on {
			if !own[disk.Key] && (sys.Running || took[disk.Key]) {
				return name + " on " + cutBytes(oneLine(surveyDiskName(*disk)), 64)
			}
		}
		if sys.Running && len(on) == 0 {
			return name + ", which runs on it, and not from a disk that meshi knows"
		}
	}
	return ""
}

// disksUnder are the disks that a thing of a look lies on, through volumes, arrays and
// containers.
func disksUnder(survey *umpdisks.Survey, thing string) []*umpdisks.Disk {
	var out []*umpdisks.Disk
	seen := map[string]bool{}
	for on := []string{thing}; len(on) > 0; on = on[1:] {
		key := on[0]
		if seen[key] {
			continue
		}
		seen[key] = true
		if i := slices.IndexFunc(survey.Disks, func(d umpdisks.Disk) bool { return d.Key == key }); i >= 0 {
			out = append(out, &survey.Disks[i])
		} else if i := slices.IndexFunc(survey.Things, func(t umpdisks.Thing) bool { return t.Key == key }); i >= 0 {
			on = append(on, survey.Things[i].On...)
		}
	}
	return out
}

// installCovers says whether the last install of the machine that has the claim did not
// go through, and a look shows nothing but what that one wrote, or was to write over: the
// decision which it went by covers what is there, and that is what was there before it.
// The decision alone does not say so: one that was made without a look allows whatever
// somebody put there since. So a disk has the partition table of the record, or one that
// the installs made, or nothing with a name on it. That of the record counts only while no
// installer may have written: one wipes all the disks that the decision erases before it
// writes its first partition table, so whoever put an old one back, on whichever of them,
// did so later. An installer that was cut off in the middle of that wipe leaves the same:
// nobody can tell the two apart, and the disks stay. The decision is the machine's own, or
// a person's that the install took; not one that keeps something.
func (l *claimedLook) installCovers(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) bool {
	by := cutBytes(v1alpha1.ConsumerRequester(h), 256)
	dec := d.Spec.Decision
	if dec == nil || by == "" {
		return false
	}
	var last *v1alpha1.HostInstall
	for i := range h.Status.Installs {
		if h.Status.Installs[i].By == by {
			last = &h.Status.Installs[i]
		}
	}
	if last != nil && last.State == v1alpha1.InstallSucceeded || dec.By != cutBytes(by, v1alpha1.MaxDecisionBy) && (last == nil || dec.UsedBy != last.OperationID) {
		return false
	}
	decision, err := hostdisks.ReadDecision(dec)
	if err != nil || hostdisks.KeepsData(decision) {
		return false
	}
	for i, disk := range l.found {
		switch {
		case disk == nil, disk.Word == umpdisks.Blank, madeBy(l.claimed.Tables, disk.Table):
		case disk.Table != "":
			if l.wrote || !sameTable(l.refs[i], disk) {
				return false
			}
		case l.half != nil && !named(l.survey, disk):
		case l.wrote || l.refs[i].Table != "" || decision.Allow != umpdisks.AllowListed:
			return false
		}
	}
	return len(decision.Check(l.survey, l.half)) == 0
}

// notEmptied names a disk of the record that is not empty in the look after its erase;
// "" for none. erased are the disks as the erase left them.
func (l *claimedLook) notEmptied(erased giveBackDisks) string {
	for i, d := range erased {
		if i < len(l.found) && l.found[i] != nil && d.LeftOut == "" && !d.Again && !d.Missing && l.found[i].Word != umpdisks.Blank {
			return refName(l.refs[i])
		}
	}
	return ""
}

// The writes of the erase's record that did not come about.
var (
	errNoOrder = errors.New("the order to erase the disks is gone, or a person gave up")
	errNoClaim = errors.New("the record of the disks that the cluster took is gone")
)

// errOldDisksCRD is why nothing is erased with a CRD that would drop the record of it.
var errOldDisksCRD = fmt.Errorf("the MeshiHostDisks CRD in the cluster (meshihostdisks.%s) is older than meshi and does not know status.claimed.erase; "+
	"upgrade meshi's CRDs (docs/install.md)", v1alpha1.GroupVersion.Group)

// eraseSaves is what ump calls to keep the record of the erase, in status.claimed.erase:
// right before the first write to a disk, and whenever the erase came further. Nothing
// is written to a disk where this fails, so it says no where the order, the claim or the
// record of the disks is not there any more, and it looks at the host itself for that
// before each try of the write, and once more after it. The write is strict: a CRD
// older than meshi would drop the record without a word, and after a restart nobody
// could tell where the secrets were.
func (r *HostReconciler) eraseSaves(s *stepRun, consumer v1alpha1.HostConsumer) func(ctx context.Context, record string) error {
	return func(ctx context.Context, record string) error {
		if len(record) > v1alpha1.MaxClaimedErase {
			return fmt.Errorf("it is longer than the %d bytes that meshi keeps", v1alpha1.MaxClaimedErase)
		}
		d, err := r.hostDisks(ctx, s.host)
		switch {
		case err != nil:
			return err
		case d == nil:
			return errNoClaim
		}
		p, key := strictly(r.patcher()), client.ObjectKeyFromObject(s.host)
		stands := func(ctx context.Context) error {
			switch h, err := r.freshHost(ctx, key); {
			case err != nil:
				return err
			case !s.holds(h):
				s.lost()
				return errTaken
			case !s.wanted(h):
				return errGaveUp
			case !erases(h, consumer):
				return errNoOrder
			}
			return nil
		}
		p.before = stands
		gone := false
		err = patchStatus(ctx, p, d, func(d *v1alpha1.MeshiHostDisks) {
			c := d.Status.Claimed
			if gone = c == nil || !c.Consumer.Same(consumer); !gone {
				c.Erase = record
			}
		})
		switch {
		case unknownField(err):
			return errOldDisksCRD
		case err != nil:
			return quiet(err)
		case gone:
			return errNoClaim
		}
		// (whoever took the order back while that was written is heard too)
		return stands(ctx)
	}
}

// erases says whether the host is to be given back by this object, with its disks
// erased, and nobody gave up.
func erases(h *v1alpha1.MeshiHost, consumer v1alpha1.HostConsumer) bool {
	return v1alpha1.GivingBack(h) && v1alpha1.ConsumerOf(h).Same(consumer) && h.Spec.GiveBack.Disks == v1alpha1.GiveBackErase && !h.Spec.GiveBack.GiveUp
}
