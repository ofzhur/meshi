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

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// This file holds what an install for a cluster has of its own (docs/hosts.md,
// "Installing a claimed host"). The machine that claimed the host asks for it,
// under a name that the API gives to nobody, and it runs only while that claim
// stands. Its hold stands beside the claim, and goes once the install went
// through. No person decides beside it: so a disk that it leaves alone has to
// look empty, and what the cluster takes is written down before anything is
// written to the disks, for whoever clears them later.

// forMachine says whether a machine of a cluster asked for the operation of the
// step.
func (s *stepRun) forMachine() bool { return v1alpha1.ForMachine(s.op().RequestedBy) }

// installStands says why an install does not go on: somebody removed its hold, or
// the claim of the machine that asked for it ended, or is another one's now. nil
// while it may.
func installStands(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus) error {
	switch {
	case !holdsFor(h, op.ID):
		return errHoldGone(h)
	case v1alpha1.ForMachine(op.RequestedBy) && !v1alpha1.AskedByConsumer(h, op.RequestedBy):
		return &holdGone{text: "the claim of " + op.RequestedBy + " on " + v1alpha1.Title(h) + " ended during the install"}
	}
	return nil
}

// heldText is what the message of an install that went through says of the host:
// that of a cluster is held no more once its operation has ended (endHold), and
// says nothing.
func heldText(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus) string {
	const held = "Held until someone releases it"
	switch {
	case v1alpha1.AskedByConsumer(h, op.RequestedBy):
		return ""
	case !holdsFor(h, op.ID):
		return "The hold was removed during the install"
	case v1alpha1.ForMachine(op.RequestedBy):
		return "The claim of " + op.RequestedBy + " ended during the install. " + held
	}
	return held
}

// goesOnText says how it goes on after an install for a cluster that may have
// written, in place of what a person does after one of their own: a claimed host is
// neither installed nor released by anybody.
var goesOnText = strings.NewReplacer(
	"look at it with talosctl, install again, or release", "look at it with talosctl; "+clusterAgain,
	"look at the server, then install again, or release it", "look at the server; "+clusterAgain,
	"install again, or release the host and reset it", "its cluster installs again, or release the host once the claim is gone, and reset it",
	"install again, or release it", clusterAgain,
	"install again, or release", clusterAgain,
)

const clusterAgain = "its cluster installs again, or release it once the claim is gone"

// ownRule makes the decision of the account's rule for new servers that of the
// machine which asked for the install, with the same text and hash. The rule's
// holds only while the server is a new one, which ends as the installer starts:
// the machine's next install could not go on with it. That the rule had decided is
// still to be seen (v1alpha1.TakenFromRule): neither this install, where check runs
// again, nor a later one goes by it on a server that runs its old system again
// (hostdisks.Elsewhere).
func (r *HostReconciler) ownRule(ctx context.Context, s *stepRun, use *diskUse) error {
	d, err := r.hostDisks(ctx, s.host)
	if err != nil {
		return err
	}
	by, gone := cutBytes(s.op().RequestedBy, v1alpha1.MaxDecisionBy), false
	if d != nil {
		err = patchMeta(ctx, s.disks(), d, true, func(d *v1alpha1.MeshiHostDisks) {
			dec := d.Spec.Decision
			if gone = dec == nil || dec.Hash != use.kept.Hash || !v1alpha1.DecidedByRule(dec) && !v1alpha1.TakenFromRule(dec); gone {
				return
			}
			dec.Source, dec.By, dec.Policy, dec.Free = v1alpha1.DecisionByPerson, by, "", false
		})
	}
	switch {
	case err != nil:
		return fmt.Errorf("taking over the decision of the account's rule failed: %w", err)
	case d == nil, gone:
		return fmt.Errorf("the decision about the disks of %s was taken back: nothing was written", v1alpha1.Title(s.host))
	}
	return nil
}

// claimLook is the look at the disks that check-disks compared with the decision,
// as the host's MeshiHostDisks keeps it, and what ump's checkpoint says of the same
// one. The hash tells it from an earlier one, where the last could not be kept.
func (rec *installRecord) claimLook(s *stepRun, d *v1alpha1.MeshiHostDisks) (*umpdisks.Survey, *install.CheckedDisks, error) {
	checked, kept := rec.Rescue.Disks, d.Status.Survey
	survey, ok := hostdisks.Decode(kept)
	if !ok || checked == nil || rec.Look == "" || kept.Hash != rec.Look || survey.Boot != checked.BootID {
		return nil, nil, fmt.Errorf("what the last look found on the disks of %s could not be kept", v1alpha1.Title(s.host))
	}
	return survey, checked, nil
}

// useOf is what the installer does with a disk of that look: system or erase; ""
// for one that it leaves alone. The kernel's names are good for one boot, which is
// that of both.
func useOf(checked *install.CheckedDisks, disk *umpdisks.Disk) string {
	i := slices.IndexFunc(checked.Targets, func(t install.CheckedDisk) bool { return t.Path == "/dev/"+disk.Name })
	if i < 0 {
		return ""
	}
	return checked.Targets[i].Use
}

// serversOwn says whether a disk is the server's own: a volume of the provider, a USB
// disk and a read-only one are never a cluster's.
func serversOwn(disk *umpdisks.Disk) bool {
	return !disk.ReadOnly && disk.Kind != umpdisks.DiskVolume && disk.Kind != umpdisks.DiskUSB
}

// notOwn names the first disk that the installer writes to and that is none of the
// server's own: a person's decision may choose a volume of the provider. Nobody would
// clear that once the cluster gives the server back. "" where there is none.
func notOwn(survey *umpdisks.Survey, checked *install.CheckedDisks) string {
	i := slices.IndexFunc(survey.Disks, func(d umpdisks.Disk) bool { return useOf(checked, &d) != "" && !serversOwn(&d) })
	if i < 0 {
		return ""
	}
	return surveyDiskName(survey.Disks[i])
}

// notEmpty says what is on the first disk that the installer leaves alone and that
// does not look empty: volumes of the provider, USB disks and read-only ones count
// here too. What nobody can tell counts as data. "" where there is none.
func notEmpty(survey *umpdisks.Survey, checked *install.CheckedDisks) string {
	if survey.TooMany > 0 {
		return survey.Sentence()
	}
	on := map[string][]string{}
	for i := range survey.Things {
		on[survey.Things[i].Key] = survey.Things[i].On
	}
	for i := range survey.Disks {
		disk := &survey.Disks[i]
		on[disk.Key] = nil
		if useOf(checked, disk) != "" || disk.Word == umpdisks.Blank {
			continue
		}
		if says := survey.DiskSentence(disk.Key); says != "" {
			return says
		}
		return surveyDiskName(*disk) + " does not look empty"
	}
	for i := range survey.Things {
		if t := &survey.Things[i]; t.Role != umpdisks.RoleEmpty && !onDisk(survey, on, t.Key, map[string]bool{}) {
			return fmt.Sprintf("nobody can tell on which disk %q is", t.Name)
		}
	}
	return ""
}

// onDisk says whether a disk of the look is below a thing; on is what each lies on.
func onDisk(survey *umpdisks.Survey, on map[string][]string, key string, seen map[string]bool) bool {
	if slices.ContainsFunc(survey.Disks, func(d umpdisks.Disk) bool { return d.Key == key }) {
		return true
	}
	if seen[key] {
		return false
	}
	seen[key] = true
	return slices.ContainsFunc(on[key], func(k string) bool { return onDisk(survey, on, k, seen) })
}

// claims is what the machine takes with this install: the server's own disks
// (serversOwn), and the partition tables that the installer makes.
func (rec *installRecord) claims(s *stepRun, survey *umpdisks.Survey, checked *install.CheckedDisks) (*v1alpha1.DisksClaimed, error) {
	w, consumer := rec.writes(), v1alpha1.ConsumerOf(s.host)
	if w == nil || consumer == nil {
		return nil, errors.New("ump's checkpoint does not say which disks the installer writes to")
	}
	own := &umpdisks.Written{Tables: w.Tables}
	for i := range survey.Disks {
		disk := &survey.Disks[i]
		if !serversOwn(disk) {
			continue
		}
		own.Disks = append(own.Disks, umpdisks.DiskRef{Key: disk.Key, IDs: disk.IDs, Table: disk.Table, Model: disk.Model, Size: disk.Size, Use: useOf(checked, disk)})
	}
	kept := keptWritten(own, s.id, s.r.now())
	return &v1alpha1.DisksClaimed{Consumer: *consumer, OperationID: kept.OperationID, At: kept.At, Disks: kept.Disks, Tables: kept.Tables}, nil
}

// addClaimed is what the host's MeshiHostDisks says that its cluster took, with what
// this install adds: nothing of what an earlier one of the same machine wrote goes, and
// every disk of this one's look has an entry of its own. A record of another machine
// gives way.
func addClaimed(was, adds *v1alpha1.DisksClaimed) (*v1alpha1.DisksClaimed, error) {
	if was == nil || !was.Consumer.Same(adds.Consumer) {
		return adds.DeepCopy(), nil
	}
	out := was.DeepCopy()
	if out.OperationID != adds.OperationID {
		out.At = adds.At
	}
	out.Consumer, out.OperationID = adds.Consumer, adds.OperationID
	had := map[int]bool{} // the entries of this look's disks so far
	for _, disk := range adds.Disks {
		i := 0
		for i < len(out.Disks) && (had[i] || !sameWritten(out.Disks[i], disk)) {
			i++
		}
		had[i] = true
		if i == len(out.Disks) {
			out.Disks = append(out.Disks, *disk.DeepCopy())
			continue
		}
		known := &out.Disks[i]
		for _, id := range disk.IDs {
			if !slices.Contains(known.IDs, id) && len(known.IDs) < v1alpha1.MaxDiskIDs {
				known.IDs = append(known.IDs, id)
			}
		}
		if disk.Use != "" {
			known.Use = disk.Use
		}
	}
	for _, table := range adds.Tables {
		if !slices.Contains(out.Tables, table) {
			out.Tables = append(out.Tables, table)
		}
	}
	if len(out.Disks) > v1alpha1.MaxWrittenDisks || len(out.Tables) > v1alpha1.MaxClaimedTables {
		return nil, fmt.Errorf("the installs for %s/%s found %d disks and made %d partition tables, more than meshi keeps",
			out.Consumer.Namespace, out.Consumer.Name, len(out.Disks), len(out.Tables))
	}
	return out, nil
}

// diskKinds are the identities by which one disk is told from another. The namespace of
// an NVMe disk is not among them, as nearly every one has the same; nor is its partition
// table, which an installer makes anew.
var diskKinds = []string{
	umpdisks.IDNAA, umpdisks.IDNGUID, umpdisks.IDUUID, umpdisks.IDEUI,
	umpdisks.IDSerialVPD, umpdisks.IDSerialNVMe, umpdisks.IDSerialUdev,
}

// sameWritten says whether two references are of one disk, much as ump does: of one
// size, with no identity that contradicts, the namespace included, and with the same key
// or a serial number or WWID in common. In doubt they are two: a disk that is listed
// twice does no harm, and one that is not listed hides what the cluster left on it.
func sameWritten(a, b v1alpha1.WrittenDisk) bool {
	if a.Size != b.Size {
		return false
	}
	same := a.Key != "" && a.Key == b.Key
	for _, kind := range append([]string{umpdisks.IDNamespace}, diskKinds...) {
		x, y := idsOf(a, kind), idsOf(b, kind)
		if len(x) == 0 || len(y) == 0 {
			continue
		}
		if !slices.ContainsFunc(x, func(v string) bool { return slices.Contains(y, v) }) {
			return false
		}
		same = same || kind != umpdisks.IDNamespace
	}
	return same
}

// idsOf are the values that a reference has of a kind of identity, in lower case.
func idsOf(d v1alpha1.WrittenDisk, kind string) []string {
	var out []string
	for _, id := range d.IDs {
		if id.Kind == kind && id.Value != "" {
			out = append(out, strings.ToLower(id.Value))
		}
	}
	return out
}

// claimDisks looks once more through what check-disks found, before the install
// marks the decision about the disks as its own: it writes to the server's own disks
// only, and one that it leaves alone has to look empty. Then it writes what the cluster
// takes to the MeshiHostDisks's status.claimed. Where any of that fails, the install
// ends, and nothing was written.
func (rec *installRecord) claimDisks(ctx context.Context, s *stepRun, d *v1alpha1.MeshiHostDisks) error {
	survey, checked, err := rec.claimLook(s, d)
	if err != nil {
		return fmt.Errorf("%w: nothing was written", err)
	}
	if disk := notOwn(survey, checked); disk != "" {
		return &endMessage{text: fmt.Sprintf("Nothing was written. %s. The decision erases %s, which is not the server's own disk: a cluster takes no volume of the provider", unwrittenEnd(s.host, rec), disk)}
	}
	if what := notEmpty(survey, checked); what != "" {
		return &endMessage{text: fmt.Sprintf("Nothing was written. %s. The install leaves a disk alone that does not look empty: %s", unwrittenEnd(s.host, rec), what)}
	}
	if err := rec.writeClaimed(ctx, s, d, survey, checked); err != nil {
		return fmt.Errorf("%w: nothing was written", err)
	}
	return nil
}

// writeClaimed writes status.claimed. The write is strict: a CRD older than meshi
// would drop the field without a word.
func (rec *installRecord) writeClaimed(ctx context.Context, s *stepRun, d *v1alpha1.MeshiHostDisks, survey *umpdisks.Survey, checked *install.CheckedDisks) error {
	adds, err := rec.claims(s, survey, checked)
	if err != nil {
		return err
	}
	var full error
	err = patchStatus(ctx, strictly(s.disks()), d, func(d *v1alpha1.MeshiHostDisks) {
		var out *v1alpha1.DisksClaimed
		if out, full = addClaimed(d.Status.Claimed, adds); full == nil {
			d.Status.Claimed = out
		}
	})
	switch {
	case unknownField(err):
		return fmt.Errorf("the MeshiHostDisks CRD in the cluster (meshihostdisks.%s) is older than meshi and does not know status.claimed; "+
			"upgrade meshi's CRDs (docs/install.md), then try again", v1alpha1.GroupVersion.Group)
	case err != nil:
		return fmt.Errorf("recording which disks the cluster takes failed: %w", err)
	case full != nil:
		return full
	}
	return nil
}

// claimed says whether status.claimed has what this install adds.
func claimed(d *v1alpha1.MeshiHostDisks, id string) bool {
	return d.Status.Claimed != nil && d.Status.Claimed.OperationID == cutBytes(id, 64)
}

// claimLost writes status.claimed for a lost install whose machine still has the
// host, where that write itself was lost and the record still has what it was made
// from. Without either, the hold of the install is all that says that the cluster's
// system may be on the disks.
func (rec *installRecord) claimLost(ctx context.Context, s *stepRun) error {
	if !v1alpha1.AskedByConsumer(s.host, s.op().RequestedBy) {
		return nil
	}
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil || d == nil || claimed(d, s.id) || rec.writes() == nil {
		return err
	}
	survey, checked, err := rec.claimLook(s, d)
	if err != nil {
		return nil // (nobody knows the disks any more)
	}
	return rec.writeClaimed(ctx, s, d, survey, checked)
}

// gateDisks keeps the host Pending until somebody decided about its disks, whatever
// becomes of the claim: a cluster's system is on them, or was about to be.
func gateDisks(h *v1alpha1.MeshiHost) {
	if h.Status.Disks == nil {
		h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked}
	}
	h.Status.Disks.Gate = true
}

// holdOver says whether the host is held for an install that went through and that
// the machine which has the claim asked for: the claim keeps the host now. While the host
// still says from before the install that its disks are free, the hold stays: once the
// claim ends, nothing else would keep others from it.
func holdOver(h *v1alpha1.MeshiHost) bool {
	hold := h.Spec.Hold
	if hold == nil || hold.Reason != v1alpha1.HoldInstall || hold.OperationID == "" || v1alpha1.StepsActive(h) {
		return false
	}
	if free := v1alpha1.DisksFreeCondition(h); free != nil && free.Status == metav1.ConditionTrue {
		return false
	}
	by, in := v1alpha1.ConsumerRequester(h), v1alpha1.InstallOf(h, hold.OperationID)
	return by != "" && in != nil && in.State == v1alpha1.InstallSucceeded && in.By == cutBytes(by, 256)
}

// endHold removes the hold of an install that went through for the cluster which
// has the host. It runs after every operation and whenever the host is synced, so that
// it does not matter where meshi stopped.
func (r *HostReconciler) endHold(ctx context.Context, h *v1alpha1.MeshiHost) error {
	if !holdOver(h) {
		return nil
	}
	err := changeHold(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if holdOver(h) {
			h.Spec.Hold = nil
		}
	})
	if err != nil {
		return fmt.Errorf("removing the hold of the cluster's install failed: %w", err)
	}
	return nil
}
