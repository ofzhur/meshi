// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file is the way between ump's decisions about a server's disks and
// what meshi keeps of one (docs/hosts.md, "What happens to a server's
// disks"): ump makes, checks and hashes a decision and words what it does;
// meshi stores it, judges from it whether the disks are free, and says so.

// Make is the decision of a wish about the server a survey is of: ump's
// Decide; without a survey (nobody looked) ump's Blind, for the machine
// that the provider or an earlier login named. It returns no decision
// where the wish cannot be fulfilled, and the plan says why.
func Make(s *disks.Survey, w disks.Wish, m disks.Machine) (*disks.Decision, *disks.Plan) {
	return MakeFor(s, w, m, disks.Needs{})
}

// MakeFor is Make for a system that is to be installed: where that cannot
// be installed in the way that is wished (only some systems keep the data),
// the plan says so. The decision is the same as without it.
func MakeFor(s *disks.Survey, w disks.Wish, m disks.Machine, n disks.Needs) (*disks.Decision, *disks.Plan) {
	empty := &disks.Plan{Disks: []disks.PlanDisk{}, Gone: []disks.Item{}, Stays: []disks.Item{}, Problems: []disks.Problem{}, Warnings: []disks.Note{}}
	if s != nil {
		d, plan := s.DecideFor(w, n)
		if d == nil || !withoutMounts(s, d) {
			return d, plan
		}
		empty.Problems = append(empty.Problems, disks.Problem{Field: "way", Text: noMounts})
		return nil, empty
	}
	switch w.Allow {
	case "", disks.AllowListed:
		empty.Problems = append(empty.Problems, disks.Problem{Field: "allow", Text: "nobody has looked at the disks: say what may be on them (ifBlank, ifOldSystem or anything)"})
		return nil, empty
	}
	d, err := disks.Blind(w, m)
	if err != nil {
		field := ""
		if f, _, ok := strings.Cut(strings.TrimPrefix(err.Error(), "disks: "), ":"); ok && !strings.Contains(f, " ") {
			field = f
		}
		empty.Problems = append(empty.Problems, disks.Problem{Field: field, Text: strings.TrimPrefix(err.Error(), "disks: ")})
		return nil, empty
	}
	return d, empty
}

// MachineOf is the machine of a host as its firmware said it at the last
// login: what a decision without a look belongs to.
func MachineOf(h *v1alpha1.MeshiHost) disks.Machine {
	if h.Status.Hardware == nil || h.Status.Hardware.DMI == nil {
		return disks.Machine{}
	}
	dmi := h.Status.Hardware.DMI
	return disks.Machine{Vendor: dmi.SystemVendor, Product: dmi.SystemProduct, Serial: dmi.SystemSerial, UUID: dmi.SystemUUID}
}

// Text is a decision as a MeshiHostDisks keeps it.
func Text(d *disks.Decision) (string, error) {
	text, err := json.Marshal(d)
	if err != nil {
		return "", fmt.Errorf("writing the decision: %w", err)
	}
	if len(text) > v1alpha1.MaxDiskDecision {
		return "", fmt.Errorf("the decision has %d bytes, at most %d are kept", len(text), v1alpha1.MaxDiskDecision)
	}
	return string(text), nil
}

// ReadDecision reads a stored decision: ump's, of a format this meshi
// knows, with the hash that it has, and with the survey it was made from
// where it lists what is lost. The error says what is wrong, never what
// the text holds.
func ReadDecision(kept *v1alpha1.DiskDecision) (*disks.Decision, error) {
	d, err := disks.ParseDecision([]byte(kept.Text))
	if err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "disks: "))
	}
	switch {
	case d.Hash() != kept.Hash:
		return nil, errors.New("its hash is not that of its text")
	case d.Allow == disks.AllowListed && kept.Survey == "":
		return nil, errors.New("it lists what is lost and names no survey it was made from")
	case d.Allow != disks.AllowListed && kept.Survey != "":
		return nil, errors.New("it was made without a look and names a survey")
	}
	return d, nil
}

// Expires is when a decision made at at runs out: DecisionLife later where
// it loses something known (ump's Loses); nil where it does not.
func Expires(d *disks.Decision, at time.Time) *metav1.Time {
	if !d.Loses() {
		return nil
	}
	t := metav1.NewTime(at.Add(v1alpha1.DecisionLife))
	return &t
}

// NeedsName says whether saving a decision needs the host's name typed:
// when it frees the server for others and something known is lost, or
// nobody looked at the server; and for a decision without a look that
// allows whatever is on the disks.
func NeedsName(d *disks.Decision, free bool) bool {
	blind := d.Allow != disks.AllowListed
	return free && (d.Loses() || blind) || d.Allow == disks.AllowAnything
}

// Verdict is what a host's DisksFree condition and its status.disks say of
// its disks and the decision about them.
type Verdict struct {
	Status  metav1.ConditionStatus
	Reason  string
	Message string
	// State is where the decision is; None without one, and for one that
	// cannot be read (Problem says why).
	State   v1alpha1.DisksDecisionState
	Problem string
	// Way, By and At are the decision's; empty without one.
	Way string
	By  string
	At  *metav1.Time
	// Expires is when the decision runs out; nil when it does not, or has.
	Expires *time.Time
	// Again is when to judge at the latest once more: when it runs out, or
	// would if meshi did not find the server ready in the rescue system again
	// until then. nil when time changes nothing.
	Again *time.Time
	// Words say what the decision does (Describe); empty without one.
	Words string
}

// WrittenSince is why a look that found empty disks counts as none (WrittenOver).
const WrittenSince = "an install wrote to its disks since meshi last looked at them"

// Free judges a host's disks by what meshi keeps of them, at now: the
// condition DisksFree and where the decision is. d is the host's
// MeshiHostDisks, nil without one. A decision made from a look holds only
// while meshi has a look; one made without a look holds without. The
// host's status.disks says what the stored survey's word is, when it is of
// that survey; otherwise the survey is read.
//
// A decision of the way keep that an install used is for that install alone:
// once it went through, the decision is about a system that is gone; until
// then neither its age nor what a look finds takes it back (Unfinished).
// Nor does the age of any decision while meshi sees the server ready in the
// ISP's rescue system (Ends). Any decision that a cluster's machine used is for its
// install alone too: the cluster's system is on the disks then, and frees them for
// nobody, whether or not the install could take the decision away.
//
// The decision of the account's rule for new servers counts only while the
// server is a new one (Void): without that, nobody decided.
//
// A look that found empty disks counts as none once an install wrote to them
// (WrittenOver): it frees them for nobody, neither by itself nor by a decision that
// was made from it. The decision that this install wrote by holds as before, for the
// next install goes on with it.
func Free(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, now time.Time) Verdict {
	looked, word := false, disks.NotLooked
	var kept *v1alpha1.DiskDecision
	var check *v1alpha1.DiskCheck
	if d != nil {
		kept, check = d.Spec.Decision, d.Status.LastCheck
		if sv := d.Status.Survey; sv != nil && sv.Format == disks.Format {
			if sum := h.Status.Disks; sum != nil && sum.At != nil && sum.At.Equal(&sv.At) && sum.Word != v1alpha1.DisksNotLooked {
				looked, word = true, WordOf(sum.Word)
			} else if s, ok := Decode(sv); ok {
				looked, word = true, s.Word()
			}
		}
	}
	if Void(h, kept) {
		kept = nil
	}
	over := WrittenOver(h, d)
	if over && !wroteBy(h, d, kept) {
		looked, word = false, disks.NotLooked
	}
	var next *time.Time
	switch {
	case kept == nil:
	case Unfinished(h, d) != nil:
		if kept = kept.DeepCopy(); !overAndDone(check) {
			check = nil
		}
		kept.Expires = nil
	default:
		next = again(h, kept, now)
		end := Ends(h, kept, now)
		kept = kept.DeepCopy()
		kept.Expires = end
	}
	v := judge(looked, word, kept, check, now)
	v.Again = next
	if over && v.Reason == v1alpha1.DisksFreeNotLooked {
		v.Message = WrittenSince
	}
	if v.Reason == v1alpha1.DisksFreeKeepsData && v.Way == disks.WayKeep && v1alpha1.StillInRescue(h) {
		v.Message = "its data is to be kept: it can be installed from the rescue system that it waits in, not claimed"
		if why := v1alpha1.WaitingKeepWhy(h, HalfWritten(h, d)); why != "" {
			v.Message = "its data is to be kept, and an install cannot start in the rescue system: " + why
		}
	}
	if v.Way != "" && installedWith(h, kept) {
		v.State, v.Status, v.Reason = v1alpha1.DecisionChanged, metav1.ConditionFalse, v1alpha1.DisksFreeChanged
		v.Message = v1alpha1.Title(h) + " was installed with this decision already: look at it and decide again"
	}
	return v
}

// wroteBy says whether kept is the decision by which an install wrote to the host's
// disks that did not go through (status.written): the next one goes on with it.
func wroteBy(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, kept *v1alpha1.DiskDecision) bool {
	w := d.Status.Written
	if kept == nil || w == nil || w.OperationID == "" || w.OperationID != kept.UsedBy {
		return false
	}
	if in := v1alpha1.InstallOf(h, w.OperationID); in != nil && in.State == v1alpha1.InstallSucceeded {
		return false
	}
	_, err := ReadDecision(kept)
	return err == nil
}

// Void says of a stored decision whether it is that of the account's rule for new
// servers, and the server is none any more: somebody took it, or it could not prove
// that it is one. A person decides then.
func Void(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision) bool {
	return kept != nil && kept.Source == v1alpha1.DecisionByPolicy && !v1alpha1.CameNew(h)
}

// ByRule says of a stored decision whether nobody but the account's rule for new
// servers decided: it is the rule's, or a cluster's machine made it its own and what the
// rule went by is still there. That is gone once an installer started with the decision,
// but where the server started its old system again after it.
func ByRule(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision) bool {
	if !v1alpha1.TakenFromRule(kept) {
		return kept != nil && kept.Source == v1alpha1.DecisionByPolicy
	}
	in := v1alpha1.InstallOf(h, kept.UsedBy)
	return in == nil || in.OldSystem
}

// Elsewhere says of a stored decision whether it is that of the account's rule for
// new servers (ByRule), and the server does not wait in the rescue system: what ran on
// it since is not in the look that the rule went by, and nobody saw that before an
// install. A person decides then. With a decision that a cluster's machine made its
// own, a server that is in a rescue system without being ready there counts as one that
// waits: an earlier install of that machine left it there.
func Elsewhere(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision) bool {
	return ByRule(h, kept) && !v1alpha1.WaitsInRescue(h) && !(v1alpha1.TakenFromRule(kept) && v1alpha1.StillInRescue(h))
}

// Undecided is what a host's condition DisksFree says where nobody decided, by the
// word that its status.disks has.
func Undecided(h *v1alpha1.MeshiHost) Verdict {
	d := h.Status.Disks
	if d == nil || d.Word == v1alpha1.DisksNotLooked {
		return judge(false, disks.NotLooked, nil, nil, time.Time{})
	}
	return judge(true, WordOf(d.Word), nil, nil, time.Time{})
}

// judge is Free with what it read.
func judge(looked bool, word string, kept *v1alpha1.DiskDecision, check *v1alpha1.DiskCheck, now time.Time) Verdict {
	v := Verdict{State: v1alpha1.DecisionNone}
	set := func(status metav1.ConditionStatus, reason, message string) Verdict {
		v.Status, v.Reason, v.Message = status, reason, message
		return v
	}
	undecided := func() Verdict {
		if !looked {
			return set(metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, "meshi has not read its disks")
		}
		if word == disks.Blank {
			return set(metav1.ConditionTrue, v1alpha1.DisksFreeBlank, "its disks look empty")
		}
		msg := "there is something on its disks: decide what happens to it"
		if v.Problem != "" {
			msg += " (the decision about them cannot be read: " + v.Problem + ")"
		}
		return set(metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, msg)
	}
	if kept == nil {
		return undecided()
	}
	dec, err := ReadDecision(kept)
	if err != nil {
		v.Problem = err.Error()
		return undecided()
	}
	who := v1alpha1.PersonText(kept.By)
	at := kept.At.DeepCopy()
	v.Way, v.By, v.At, v.Words = dec.Way, kept.By, at, Describe(dec)
	v.State = v1alpha1.DecisionDecided
	keeps := KeepsData(dec)
	if kept.Free && !keeps {
		v.State = v1alpha1.DecisionFree
	}
	runOut := kept.Expires != nil && !now.Before(kept.Expires.Time)
	if kept.Expires != nil && !runOut {
		v.Expires = &kept.Expires.Time
	}
	switch {
	case dec.Allow == disks.AllowListed && !looked:
		return set(metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, "meshi has not read its disks")
	case check != nil && check.Result != v1alpha1.DiskCheckSame && check.Decision == kept.Hash && (check.Survey != kept.Survey || !check.At.Before(&kept.At)):
		// a check of this decision against a survey other than the one it
		// was made from came after it, whatever the clocks of the replica
		// that saved it and of the one that looked say; one of that very
		// survey counts only when it is not older than the decision (a
		// renew decides from it again)
		v.State = v1alpha1.DecisionChanged
		what := "a look found what the decision does not cover"
		if len(check.Differences) > 0 {
			what = WhatChanged(check.Differences[0])
			if n := len(check.Differences) - 1; n > 0 {
				what += fmt.Sprintf(" (and %d more)", n)
			}
		}
		return set(metav1.ConditionFalse, v1alpha1.DisksFreeChanged, fmt.Sprintf("the disks changed since %s decided: %s", who, what))
	case runOut:
		v.State = v1alpha1.DecisionRunOut
		return set(metav1.ConditionFalse, v1alpha1.DisksFreeRunOut, "the decision is older than 30 days")
	case keeps:
		// also where somebody wrote free beside it with kubectl
		return set(metav1.ConditionFalse, v1alpha1.DisksFreeKeepsData, "its data is to be kept: it can be installed, not claimed")
	case kept.Free && v1alpha1.DecidedByRule(kept):
		return set(metav1.ConditionTrue, v1alpha1.DisksFreePolicy, "free by the account's rule for new servers: what the last look found may be erased")
	case kept.Free:
		return set(metav1.ConditionTrue, v1alpha1.DisksFreeFreed, fmt.Sprintf("%s said on %s that its disks may be erased", who, v1alpha1.DayText(kept.At.Time, now)))
	}
	return set(metav1.ConditionFalse, v1alpha1.DisksFreeDecided, fmt.Sprintf("decided by %s: ready to install", who))
}

// Differences are the words of differences as a check keeps them: at most
// v1alpha1.MaxDiskDifferences of at most v1alpha1.MaxDiskDifference
// characters.
func Differences(diffs []disks.Difference) []string {
	out := make([]string, 0, min(len(diffs), v1alpha1.MaxDiskDifferences))
	for _, d := range diffs {
		if len(out) == v1alpha1.MaxDiskDifferences {
			break
		}
		out = append(out, cutTo(d.Text, v1alpha1.MaxDiskDifference))
	}
	return out
}

// WhatChanged is the first sentence of a difference that a check found,
// without its full stop: what changed ("data/mail (40 GB) is new"),
// without what that means for the decision.
func WhatChanged(difference string) string {
	what, _, _ := strings.Cut(difference, ". ")
	return strings.TrimSuffix(what, ".")
}

// Compare is a look compared with the one before it: what ump's Check says
// of a decision that erases everything the earlier look found. It says what
// came or grew since; nil when the earlier look cannot be decided about.
func Compare(before, now *disks.Survey) []disks.Difference {
	d, _ := before.Decide(disks.Wish{Way: disks.WayErase})
	if d == nil {
		return nil
	}
	return d.Check(now, nil)
}

// Loss is what a decision loses, for records: how many things and how
// many bytes they hold, as far as that is known, and their names, at most
// maxNames and then how many more. Never a folder's name.
type Loss struct {
	Count int
	Used  int64
	Names []string
}

// maxNames is how many names of what is lost a record keeps.
const maxNames = 20

// LossOf is what a decision loses: the things it lists as gone, without
// those that carry others (partitions of arrays and volume groups) and
// without swap and empty ones.
func LossOf(d *disks.Decision) Loss {
	var out Loss
	for _, it := range d.Gone {
		if it.Count > 0 {
			out.Count += it.Count
			continue
		}
		switch it.Role {
		case disks.RoleCarrier, disks.RoleSwap, disks.RoleEmpty:
			continue
		}
		out.Count++
		if it.Used > 0 {
			out.Used += it.Used
		}
		if len(out.Names) < maxNames {
			out.Names = append(out.Names, it.Name)
		}
	}
	if more := out.Count - len(out.Names); more > 0 && len(out.Names) > 0 {
		out.Names = append(out.Names, "and "+strconv.Itoa(more)+" more")
	}
	return out
}

// AuditDetails are the details of an audit event of a stored decision,
// saved or taken back: its source, free and hash, and when it can be read
// its way and what it loses: how many things, how much they hold, and up
// to 20 of their names. Never a folder's name: those are only in the
// survey.
func AuditDetails(kept *v1alpha1.DiskDecision) map[string]string {
	details := map[string]string{"source": string(kept.Source), "free": strconv.FormatBool(kept.Free), "hash": kept.Hash}
	d, err := ReadDecision(kept)
	if err != nil {
		return details
	}
	l := LossOf(d)
	details["way"], details["allow"] = d.Way, d.Allow
	details["lost"], details["lostUsed"] = strconv.Itoa(l.Count), strconv.FormatInt(l.Used, 10)
	if len(l.Names) > 0 {
		details["lostNames"] = strings.Join(l.Names, ", ")
	}
	return details
}

// Way says how a decision writes, in a few words: "erase everything",
// "disk by disk", "keep the data, replace the system", or for one without
// a look what it allows. The UI says it so as well.
func Way(d *disks.Decision) string {
	switch {
	case d.Allow == disks.AllowBlank:
		return "without a look, only if it is blank"
	case d.Allow == disks.AllowOldSystem:
		return "without a look, only if it is blank or has an old system and nothing else"
	case d.Allow == disks.AllowAnything:
		return "without a look, whatever is on it may be lost"
	case d.Way == disks.WayErase:
		return "erase everything"
	case d.Way == disks.WayKeep:
		return wayKeep
	}
	return "disk by disk"
}

// Describe says in a line what a decision does: its way and what is
// lost.
func Describe(d *disks.Decision) string {
	way := "disk by disk"
	switch {
	case d.Allow == disks.AllowBlank:
		return "without a look: only if it is blank"
	case d.Allow == disks.AllowOldSystem:
		return "without a look: only if it is blank or has an old system and nothing else"
	case d.Allow == disks.AllowAnything:
		return "without a look: whatever is on it may be lost"
	case d.Way == disks.WayErase:
		way = "erase everything"
	case d.Way == disks.WayKeep:
		way = wayKeep
	}
	l := LossOf(d)
	switch {
	case l.Count == 0:
		return way + ": nothing is lost"
	case !d.Loses():
		return way + ": an old system is lost, " + Size(l.Used) + " used"
	case l.Used > 0:
		return fmt.Sprintf("%s: %d things are lost, about %s used", way, l.Count, Size(l.Used))
	}
	return fmt.Sprintf("%s: %d things are lost", way, l.Count)
}

// Size is a number of bytes as disks are sold: 3.1 GB, 740 GB.
func Size(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(max(0, n), 10) + " B"
	}
	v, unit := float64(n), -1
	for v >= 999.5 && unit < 5 {
		v /= 1000
		unit++
	}
	prec := 0
	if v < 9.95 {
		prec = 1
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', prec, 64), ".0") + " " + string("KMGTPE"[unit]) + "B"
}

// cutTo cuts a text to at most n characters.
func cutTo(text string, n int) string {
	r := []rune(text)
	if len(r) <= n {
		return text
	}
	return string(r[:n-3]) + "..."
}
