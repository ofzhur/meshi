// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// This file is the API of the decision about a server's disks
// (docs/hosts.md, "What happens to a server's disks"): the plan that says
// what a wish would do, and the decision that a person saves or takes
// back. ump makes, words and hashes it; the API makes it again from the
// stored survey and takes it only when it is the one the person saw. It
// starts nothing.

// maxWish is the largest body of a plan or a decision, in bytes.
const maxWish = 32 << 10

// planTime is how long a plan may take; planSlots how many are made at
// once in this process. Others wait for a slot within planTime.
const (
	planTime  = 5 * time.Second
	planSlots = 4
)

// plans are the slots of the plans being made.
var plans = make(chan struct{}, planSlots)

// DiskWish is ump's wish (pkg/disks): what a person asks for. Everything
// else of a decision comes from the survey.
type DiskWish struct {
	// Way is erase, disks or keep.
	Way string `json:"way"`
	// Allow is listed (or empty) for a server that was looked at;
	// ifBlank, ifOldSystem or anything for one that nobody looked at.
	Allow string `json:"allow"`
	// Disks are for the way disks: each disk of the survey once.
	Disks []DiskWishDisk `json:"disks"`
	// Volumes are for the way erase: the keys of the provider's volumes
	// that are to be erased as well.
	Volumes []string `json:"volumes"`
	// Keep is for the way keep; null for the one old system that is
	// there, with nothing more formatted.
	Keep *DiskWishKeep `json:"keep"`
}

// DiskWishKeep is what a person asks for with the way keep: which old
// system is replaced, and what goes besides its root.
type DiskWishKeep struct {
	// Root is the key of the thing with the old root; "" for the one old
	// system that the survey shows.
	Root string `json:"root"`
	// KeepRoot keeps the old system's files as well, in a folder of the
	// new one.
	KeepRoot bool `json:"keepRoot"`
	// Format are the keys of further volumes and partitions of the old
	// system to format.
	Format []string `json:"format"`
}

// DiskWishDisk is the use of one disk: system, erase or leave.
type DiskWishDisk struct {
	Key string `json:"key"`
	Use string `json:"use"`
}

// planRequest is the body of POST .../disks/plan.
type planRequest struct {
	DiskWish
	// Free asks whether the decision with free would need the host's
	// name (needsName).
	Free bool `json:"free"`
	// Profile and ProfileSource name the OS profile that is to be
	// installed, where that is known: the plan then says when its system
	// cannot be installed so. ProfileSource is published (or empty) or own.
	Profile       string `json:"profile"`
	ProfileSource string `json:"profileSource"`
}

// decisionRequest is the body of PUT .../disks/decision. A list of what
// is lost is no field: the server makes it.
type decisionRequest struct {
	DiskWish
	// Hash is that of the decision the person saw (the plan's).
	Hash string `json:"hash"`
	// ResourceVersion is that of the MeshiHostDisks the plan was made
	// from; "" when there was none.
	ResourceVersion string `json:"resourceVersion"`
	// Free lets others use the server without another question.
	Free bool   `json:"free"`
	Note string `json:"note"`
	// Confirm is the host's object name, where the decision needs it
	// (needsName).
	Confirm string `json:"confirm"`
}

// ump is the wish as ump takes it.
func (w DiskWish) ump() disks.Wish {
	out := disks.Wish{Way: w.Way, Allow: w.Allow, Volumes: w.Volumes}
	for _, d := range w.Disks {
		out.Disks = append(out.Disks, disks.DiskWish{Key: d.Key, Use: d.Use})
	}
	if k := w.Keep; k != nil {
		out.Keep = &disks.KeepWish{Root: k.Root, KeepRoot: k.KeepRoot, Format: k.Format}
	}
	return out
}

// blind says whether the wish is for a server that nobody looked at.
func (w DiskWish) blind() bool {
	return w.Allow != "" && w.Allow != disks.AllowListed
}

// DiskPlan is the answer of POST .../disks/plan: ump's plan, with what the
// decision would be.
type DiskPlan struct {
	// ResourceVersion is that of the MeshiHostDisks the plan was made
	// from, for the decision; "" without one.
	ResourceVersion string `json:"resourceVersion"`
	// Disks say what happens to each disk.
	Disks    []PlanDisk    `json:"disks"`
	Gone     []DiskItem    `json:"gone"`
	Stays    []DiskItem    `json:"stays"`
	Problems []PlanProblem `json:"problems"`
	Warnings []SurveyNote  `json:"warnings"`
	// Hash is the decision's; "" where there are problems.
	Hash string `json:"hash"`
	// Loses says whether anything known is lost (ump's Loses).
	Loses bool `json:"loses"`
	// Lost is how much is lost, as far as that is known.
	Lost DiskLoss `json:"lost"`
	// Kept is how many volumes and partitions with data stay.
	Kept int `json:"kept"`
	// Expires is when the decision would run out if it were saved now;
	// null when it would not: it loses nothing known, or the server waits in
	// the rescue system.
	Expires *time.Time `json:"expires"`
	// NeedsName says that saving it needs the host's name typed.
	NeedsName bool `json:"needsName"`
	// NothingToLose says that everything on the disks may go once it is saved,
	// as HostDisks.NothingToLose does of the decision that is kept.
	NothingToLose bool `json:"nothingToLose"`
}

// PlanDisk is a disk of the survey and what happens to it.
type PlanDisk struct {
	Key  string `json:"key"`
	Use  string `json:"use"`
	Text string `json:"text"`
}

// PlanProblem is why a wish cannot be fulfilled: the field of the wish
// (disks[2].use) and the disk's key, where it is about one.
type PlanProblem struct {
	Field string `json:"field"`
	Key   string `json:"key"`
	Text  string `json:"text"`
}

// DiskItem is a thing of the survey that a decision lists as gone or as
// staying.
type DiskItem struct {
	// Key is the thing's key in the survey, in a plan; "" in a decision,
	// whose survey may be another by now.
	Key  string `json:"key"`
	Kind string `json:"kind"`
	Role string `json:"role"`
	// System says that it belongs to a system.
	System bool   `json:"system"`
	Name   string `json:"name"`
	// Disks are the keys of the disks that it lies on; none where nobody
	// can tell them, and such a thing is listed as gone.
	Disks []string `json:"disks"`
	// At is, with the way keep, where the old system has what goes: "/"
	// for its root.
	At string `json:"at"`
	// Mounts are, with the way keep, where the new system mounts what
	// stays.
	Mounts []DiskMount `json:"mounts"`
	// CanErase says, in a plan of the way keep, that the wish may name what
	// stays as to be formatted (keep.format).
	CanErase bool   `json:"canErase"`
	Text     string `json:"text"`
	Holds    string `json:"holds"`
	// Closed says that nobody could look into it.
	Closed bool  `json:"closed"`
	Size   int64 `json:"size"`
	// Used is -1 when it is not known.
	Used    int64 `json:"used"`
	Mounted bool  `json:"mounted"`
	// Folders are the known data folders on a system's root.
	Folders []string `json:"folders"`
	// Count is how many things it stands for, when there were too many
	// to list.
	Count int `json:"count"`
}

// DiskMount is where the new system mounts something that stays.
type DiskMount struct {
	At string `json:"at"`
	// Was is where the old system had it, where that was another place.
	Was string `json:"was"`
	// Needs is unlock when somebody has to give the passphrase first; ""
	// otherwise.
	Needs string `json:"needs"`
}

// DiskLoss is what a decision loses: how many things, how many bytes they
// hold as far as that is known.
type DiskLoss struct {
	Count int   `json:"count"`
	Used  int64 `json:"used"`
}

// DiskDecision is a decision about a server's disks as the API shows it.
type DiskDecision struct {
	// Way is erase, disks or keep; Allow listed, or for one without a look
	// ifBlank, ifOldSystem or anything.
	Way   string `json:"way"`
	Allow string `json:"allow"`
	// Free says that others may use the server without another question.
	Free bool `json:"free"`
	// Source is Person, Same, Policy or Release.
	Source string     `json:"source"`
	Like   string     `json:"like"`
	Policy string     `json:"policy"`
	By     string     `json:"by"`
	At     *time.Time `json:"at"`
	// Expires is when it runs out, or did; null when it does not, as while
	// the server waits in the rescue system.
	Expires *time.Time `json:"expires"`
	Note    string     `json:"note"`
	// Disks are the disks that may be written to, with their use.
	Disks []PlanDisk `json:"disks"`
	Gone  []DiskItem `json:"gone"`
	Stays []DiskItem `json:"stays"`
	// UsedBy is the operation that began to write with it.
	UsedBy string `json:"usedBy"`
	Hash   string `json:"hash"`
	// Survey is the hash of the survey it was made from; "" without a
	// look.
	Survey string `json:"survey"`
	// Words say what it does, in a line.
	Words string   `json:"words"`
	Loses bool     `json:"loses"`
	Lost  DiskLoss `json:"lost"`
	// Kept is how many volumes and partitions with data stay; KeepRoot
	// says, with the way keep, that the old system's files stay too.
	Kept     int  `json:"kept"`
	KeepRoot bool `json:"keepRoot"`
	// Problem says why it cannot be read; "" when it can, and the lists
	// are empty then.
	Problem string `json:"problem"`
}

// DiskCheck is the last comparison of a look with the decision, or with
// the look before.
type DiskCheck struct {
	OperationID string     `json:"operationID"`
	At          *time.Time `json:"at"`
	// Result is Same, Different or Refused.
	Result string `json:"result"`
	// Decision is the hash of the decision it was compared with; "" when
	// it was compared with the look before.
	Decision    string   `json:"decision"`
	Survey      string   `json:"survey"`
	Differences []string `json:"differences"`
	// Plan is what ump's installer said it would write, as its JSON, where
	// the decision keeps the data; "" otherwise, and for who may not
	// install: it may name folders.
	Plan string `json:"plan"`
}

// DisksFree is the host's condition DisksFree as it is now: the
// controller writes it to the host, and the API judges it again on every
// read, by the clock.
type DisksFree struct {
	// Status is True, False or Unknown.
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// newDiskItems converts the items of a decision or a plan. survey is the
// one a plan is made from; nil for a decision that is kept.
func newDiskItems(items []disks.Item, survey *disks.Survey) []DiskItem {
	out := make([]DiskItem, 0, len(items))
	for _, it := range items {
		x := DiskItem{
			Kind: it.Kind, Role: it.Role, System: it.System, Name: it.Name, Disks: strs(it.Disks), At: it.At, Mounts: []DiskMount{}, Text: it.Text,
			Holds: it.Holds, Closed: it.Closed, Size: it.Size, Used: it.Used, Mounted: it.Mounted, Folders: strs(it.Folders), Count: it.Count,
		}
		if survey != nil {
			x.Key = hostdisks.KeyOf(survey, it)
		}
		out = append(out, x)
	}
	return out
}

// newStays converts what stays with a decision (nil for a plan that made
// none), with where the new system mounts it.
func newStays(items []disks.Item, d *disks.Decision, survey *disks.Survey) []DiskItem {
	out := newDiskItems(items, survey)
	for i, it := range items {
		for _, m := range hostdisks.MountsOf(d, it) {
			out[i].Mounts = append(out[i].Mounts, DiskMount{At: m.At, Was: m.Was, Needs: m.Needs})
		}
		out[i].CanErase = out[i].Key != "" && hostdisks.CanFormat(d, it)
	}
	return out
}

// newDiskLoss is what a decision loses.
func newDiskLoss(d *disks.Decision) DiskLoss {
	l := hostdisks.LossOf(d)
	return DiskLoss{Count: l.Count, Used: l.Used}
}

// newDiskPlan converts ump's plan from a survey (nil without a look) and
// the decision it made (nil where it has problems).
func newDiskPlan(rv string, survey *disks.Survey, d *disks.Decision, p *disks.Plan, free bool, now time.Time) DiskPlan {
	out := DiskPlan{
		ResourceVersion: rv, Disks: make([]PlanDisk, 0, len(p.Disks)), Gone: newDiskItems(p.Gone, survey), Stays: newStays(p.Stays, d, survey),
		Problems: make([]PlanProblem, 0, len(p.Problems)), Warnings: make([]SurveyNote, 0, len(p.Warnings)),
	}
	for _, x := range p.Disks {
		out.Disks = append(out.Disks, PlanDisk(x))
	}
	for _, x := range p.Problems {
		out.Problems = append(out.Problems, PlanProblem(x))
	}
	for _, x := range p.Warnings {
		out.Warnings = append(out.Warnings, SurveyNote(x))
	}
	if d != nil {
		out.Hash, out.Loses, out.Lost, out.Kept = d.Hash(), d.Loses(), newDiskLoss(d), len(hostdisks.Kept(d))
		out.Expires = timePtr(hostdisks.Expires(d, now))
		out.NeedsName = hostdisks.NeedsName(d, free)
	}
	return out
}

// newDiskDecision converts a stored decision about a host's disks.
func newDiskDecision(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision, now time.Time) *DiskDecision {
	out := &DiskDecision{
		Free: kept.Free, Source: string(kept.Source), Like: kept.Like, Policy: kept.Policy, By: kept.By, At: timePtr(&kept.At),
		Expires: timePtr(hostdisks.Ends(h, kept, now)), Note: kept.Note, UsedBy: kept.UsedBy, Hash: kept.Hash, Survey: kept.Survey,
		Disks: []PlanDisk{}, Gone: []DiskItem{}, Stays: []DiskItem{},
	}
	d, err := hostdisks.ReadDecision(kept)
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	out.Way, out.Allow, out.Words, out.Loses, out.Lost = d.Way, d.Allow, hostdisks.Describe(d), d.Loses(), newDiskLoss(d)
	out.Gone, out.Stays, out.Kept = newDiskItems(d.Gone, nil), newStays(d.Stays, d, nil), len(hostdisks.Kept(d))
	out.KeepRoot = d.Keep != nil && d.Keep.KeepRoot
	for _, w := range d.Write {
		out.Disks = append(out.Disks, PlanDisk{Key: w.Key, Use: w.Use})
	}
	return out
}

// newDiskCheck converts status.lastCheck, with the installer's plan for who
// may see the names of all folders; nil without one.
func newDiskCheck(c *v1alpha1.DiskCheck, plan bool) *DiskCheck {
	if c == nil {
		return nil
	}
	out := &DiskCheck{
		OperationID: c.OperationID, At: timePtr(&c.At), Result: string(c.Result), Decision: c.Decision, Survey: c.Survey,
		Differences: strs(c.Differences),
	}
	if plan {
		out.Plan = c.Plan
	}
	return out
}

// disksFree is the host's condition DisksFree as it is at now.
func disksFree(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, now time.Time) *DisksFree {
	v := hostdisks.Free(h, d, now)
	return &DisksFree{Status: string(v.Status), Reason: v.Reason, Message: v.Message}
}

// mayInstall says whether the request's principal may install in ns, and
// so decide about the disks and read the names of all folders.
func mayInstall(r *http.Request, ns string) bool {
	p, _ := authz.FromContext(r.Context())
	return p.Can(authz.HostsInstall, ns)
}

// disksAnswer is the answer of GET .../disks for a host and what is kept
// of its disks (nil without an object): the survey, without the names of
// folders for whoever may not install, the decision, the last check and
// the condition.
func (s *Server) disksAnswer(r *http.Request, h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks) HostDisks {
	now := s.now()
	out := HostDisks{Host: h.Name}
	if d := h.Status.Disks; d != nil {
		out.Reason = d.Reason
	}
	if kept != nil {
		out.ResourceVersion = kept.ResourceVersion
		if hostdisks.WrittenOver(h, kept) {
			out.Reason = cmp.Or(out.Reason, hostdisks.WrittenSince)
		} else if survey, ok := hostdisks.Decode(kept.Status.Survey); ok {
			if !mayInstall(r, h.Namespace) {
				hostdisks.DropFolders(survey)
			}
			out.Survey = newDiskSurvey(kept.Status.Survey, survey, now)
		} else if kept.Status.Survey != nil && out.Reason == "" {
			out.Reason = notReadable
		}
		// (one of the account's rule that is void is about to go: nobody decided)
		if kept.Spec.Decision != nil && !hostdisks.Void(h, kept.Spec.Decision) {
			out.Decision = newDiskDecision(h, kept.Spec.Decision, now)
		}
		out.LastCheck = newDiskCheck(kept.Status.LastCheck, mayInstall(r, h.Namespace))
		out.Written = newDisksWritten(kept.Status.Written)
		out.Afterwards = newDisksAfterwards(kept.Status.Afterwards)
	}
	out.Condition = disksFree(h, kept, now)
	out.NothingToLose = hostdisks.NothingToLose(h, kept, now)
	return out
}

// handleDisksPlan answers what a wish would do to a server's disks: ump's
// plan from the stored survey, and the hash of the decision. It stores
// nothing and reaches no server, so it is no write for the audit log.
func (s *Server) handleDisksPlan(w http.ResponseWriter, r *http.Request) error {
	setAuditSkipped(w)
	var in planRequest
	if err := decodeBodyUpTo(w, r, &in, maxWish); err != nil {
		return err
	}
	h, err := s.getHost(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	kept, err := s.getHostDisks(r.Context(), h)
	if err != nil {
		return err
	}
	needs, err := s.planNeeds(r.Context(), h.Namespace, in.Profile, in.ProfileSource)
	if err != nil {
		return err
	}
	survey, rv := storedSurvey(h, kept)
	if survey == nil && !in.blind() {
		p := DiskPlan{
			ResourceVersion: rv, Disks: []PlanDisk{}, Gone: []DiskItem{}, Stays: []DiskItem{}, Warnings: []SurveyNote{},
			Problems: []PlanProblem{{Field: "allow", Text: nobodyLooked(h, kept)}},
		}
		writeJSON(w, http.StatusOK, p)
		return nil
	}
	var answer DiskPlan
	err = makePlan(r.Context(), func() {
		d, p := hostdisks.MakeFor(survey, in.ump(), hostdisks.MachineOf(h), needs)
		now := s.now()
		answer = newDiskPlan(rv, survey, d, p, in.Free, now)
		if d != nil {
			// (not while the server waits in the rescue system)
			answer.Expires = timePtr(hostdisks.Ends(h, &v1alpha1.DiskDecision{Expires: hostdisks.Expires(d, now)}, now))
			answer.NothingToLose = nothingToLoseWith(h, kept, d, now)
		}
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, answer)
	return nil
}

// nothingToLoseWith is hostdisks.NothingToLose as it would be with the
// decision d about a host's disks, of which kept is what meshi has (nil without
// anything).
func nothingToLoseWith(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks, d *disks.Decision, now time.Time) bool {
	text, err := hostdisks.Text(d)
	if err != nil {
		return false // it cannot be saved either
	}
	then := &v1alpha1.MeshiHostDisks{}
	if kept != nil {
		then = kept.DeepCopy()
	}
	then.Spec.Decision = &v1alpha1.DiskDecision{Text: text, Hash: d.Hash(), At: metav1.NewTime(now), Expires: hostdisks.Expires(d, now)}
	if survey := then.Status.Survey; survey != nil && d.Allow == disks.AllowListed {
		then.Spec.Decision.Survey = survey.Hash
	}
	return hostdisks.NothingToLose(h, then, now)
}

// makePlan runs run, which makes a decision, in one of the slots, within
// planTime. A decision that takes longer keeps its slot until it is done,
// so that no more than planSlots are made at once.
func makePlan(ctx context.Context, run func()) error {
	ctx, cancel := context.WithTimeout(ctx, planTime)
	defer cancel()
	select {
	case plans <- struct{}{}:
	case <-ctx.Done():
		return errUnavailableNow("too many plans are being made at once: try again")
	}
	done := make(chan struct{})
	go func() {
		defer func() { <-plans }()
		defer close(done)
		run()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return errUnavailableNow("the plan took longer than %s: try again", planTime)
	}
}

// errUnavailableNow is a 503 that may be asked again at once.
func errUnavailableNow(format string, args ...any) *apiError {
	e := newError(http.StatusServiceUnavailable, CodeUnavailable, format, args...)
	e.RetryAfter = time.Second
	return e
}

// storedSurvey is the survey that kept holds, and kept's resourceVersion;
// nil and "" without one. One of empty disks that an install wrote to since
// (hostdisks.WrittenOver) is not given: no decision is made from it.
func storedSurvey(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks) (*disks.Survey, string) {
	if kept == nil {
		return nil, ""
	}
	if hostdisks.WrittenOver(h, kept) {
		return nil, kept.ResourceVersion
	}
	s, _ := hostdisks.Decode(kept.Status.Survey)
	return s, kept.ResourceVersion
}

// notForOthers is the refusal to give a server to others whose data
// somebody decided to keep.
const notForOthers = "a server whose data is kept is not for others"

// nobodyLooked is the refusal of a decision from a look that there is
// not (storedSurvey).
func nobodyLooked(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks) string {
	if hostdisks.WrittenOver(h, kept) {
		return v1alpha1.WrittenText(h)
	}
	return fmt.Sprintf("nobody has looked at the disks of %s: look at it first, or decide without looking", v1alpha1.Title(h))
}

// checkDecisionHost refuses a decision, or taking one back, on a host
// whose disks are not the person's to decide about now. An install under
// way allows both until it took the decision (checkDecisionTaken).
func (s *Server) checkDecisionHost(h *v1alpha1.MeshiHost) error {
	switch {
	case h.Spec.Archive != nil:
		return errConflict("%s is archived: restore it first", v1alpha1.Title(h))
	case h.Spec.ConsumerRef != nil:
		return errConflict("%s", v1alpha1.ClaimedRefusal(h))
	case underWay(h) != "" && !installUnderWay(h):
		return errConflict("an operation is under way on %s: cancel it first", v1alpha1.Title(h))
	}
	return nil
}

// stillUnclaimed reads the host past the cache right before a decision about
// its disks is written, or taken back: what is on them is the cluster's once one
// claimed the host. The claim stands on the host and the decision on another
// object, so the write of the one cannot be locked to the other.
func (s *Server) stillUnclaimed(ctx context.Context, h *v1alpha1.MeshiHost) error {
	fresh, err := s.freshHost(ctx, h.Namespace, h.Name)
	if err != nil {
		return err
	}
	if why := v1alpha1.ClaimedRefusal(fresh); why != "" {
		return errConflict("%s", why)
	}
	return nil
}

// checkNote checks the note of a decision and returns it trimmed.
func checkNote(v string) (string, error) {
	note := strings.TrimSpace(v)
	switch {
	case len(note) > v1alpha1.MaxDecisionNote:
		return "", errInvalid("note: is longer than %d bytes", v1alpha1.MaxDecisionNote)
	case strings.ContainsFunc(note, unicode.IsControl):
		return "", errInvalid("note: holds a control character")
	}
	return note, nil
}

// handleSaveDecision saves a person's decision about a server's disks: the
// API makes it again from the stored survey and takes it only when its
// hash is the one the person saw, on the MeshiHostDisks the person saw.
func (s *Server) handleSaveDecision(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in decisionRequest
	if err := decodeBodyUpTo(w, r, &in, maxWish); err != nil {
		return err
	}
	setAuditDetails(w, map[string]string{"way": in.Way, "allow": cmp.Or(in.Allow, disks.AllowListed), "free": strconv.FormatBool(in.Free)})
	note, err := checkNote(in.Note)
	if err != nil {
		return err
	}
	h, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	if err := s.checkDecisionHost(h); err != nil {
		return err
	}
	if v1alpha1.LeftAlone(h) {
		return errConflict("%s", v1alpha1.HeldRefusal(h, s.now()))
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	kept, err := s.getHostDisks(ctx, h)
	if err != nil {
		return err
	}
	if err := checkDecisionTaken(h, kept); err != nil {
		return err
	}
	survey, rv := storedSurvey(h, kept)
	var d *disks.Decision
	var plan *disks.Plan
	if survey != nil || in.blind() {
		if err := makePlan(ctx, func() { d, plan = hostdisks.Make(survey, in.ump(), hostdisks.MachineOf(h)) }); err != nil {
			return err
		}
	}
	if in.ResourceVersion != rv {
		return s.seenOther(h, kept, true, d, in.Hash)
	}
	switch {
	case survey == nil && !in.blind():
		return errConflict("%s", nobodyLooked(h, kept))
	case d == nil:
		p := plan.Problems[0]
		if p.Field != "" {
			return errInvalid("%s: %s", p.Field, p.Text)
		}
		return errInvalid("%s", p.Text)
	case d.Hash() != in.Hash:
		return errInvalid("hash: this is not the decision that the plan showed: ask for the plan again")
	case in.Free && hostdisks.KeepsData(d):
		return errInvalid("free: %s", notForOthers)
	case d.Way == disks.WayKeep && hostdisks.StaleLook(h, kept) && !goesOn(h, kept, d.Hash()):
		return errConflict("%s", staleLook(h, kept))
	case hostdisks.NeedsName(d, in.Free) && in.Confirm != h.Name:
		return errInvalid("confirm: type the host's name to confirm (%s)", h.Name)
	}
	text, err := hostdisks.Text(d)
	if err != nil {
		return errInvalid("%s", err.Error())
	}
	now := s.now()
	decision := &v1alpha1.DiskDecision{
		Text: text, Hash: d.Hash(), Free: in.Free, Source: v1alpha1.DecisionByPerson, By: cutText(principalOf(r), v1alpha1.MaxDecisionBy),
		At: metav1.NewTime(now.UTC().Truncate(time.Second)), Note: note,
	}
	decision.Expires = hostdisks.Expires(d, decision.At.Time)
	if survey != nil {
		decision.Survey = kept.Status.Survey.Hash
	}
	if err := s.stillUnclaimed(ctx, h); err != nil {
		return err
	}
	saved, err := s.writeDecision(ctx, h, kept, decision)
	if err != nil {
		if apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
			fresh, ferr := s.getHostDisks(ctx, h)
			if ferr != nil {
				return ferr
			}
			var again *disks.Decision
			if s2, _ := storedSurvey(h, fresh); s2 != nil || in.blind() {
				again, _ = hostdisks.Make(s2, in.ump(), hostdisks.MachineOf(h))
			}
			return s.seenOther(h, fresh, true, again, in.Hash)
		}
		return err
	}
	s.recordDecision(r, h, audit.DisksDecided, decision)
	s.opts.Log.Info("decision about the disks saved", "host", ns+"/"+name, "by", decision.By, "way", d.Way, "free", decision.Free, "hash", decision.Hash)
	writeJSON(w, http.StatusOK, s.disksAnswer(r, h, saved))
	return nil
}

// goesOn says whether the decision with this hash is the one of an install
// that wrote and did not go through: saved again, it is for the next one, as
// before.
func goesOn(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks, hash string) bool {
	again := kept.DeepCopy()
	again.Spec.Decision = &v1alpha1.DiskDecision{Hash: hash}
	return hostdisks.Unfinished(h, again) != nil
}

// staleLook is the refusal to keep the data of a server by a look that is
// older than what an install wrote there since: the old system that it found
// is gone.
func staleLook(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks) string {
	title := v1alpha1.Title(h)
	if w := kept.Status.Written; w != nil {
		if in := v1alpha1.InstallOf(h, w.OperationID); in != nil && in.State != v1alpha1.InstallSucceeded {
			return fmt.Sprintf("an install wrote to the disks of %s after this look: install again as it was decided then, or look at the server first", title)
		}
	}
	return fmt.Sprintf("an install wrote to the disks of %s after this look: look at the server first", title)
}

// writeDecision writes a decision to the host's MeshiHostDisks, locked to
// the copy that was read; one is made when there is none (a decision
// without a look).
func (s *Server) writeDecision(ctx context.Context, h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks, decision *v1alpha1.DiskDecision) (*v1alpha1.MeshiHostDisks, error) {
	if kept == nil {
		d := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: h.Namespace, Name: h.Name}}
		if err := controllerutil.SetControllerReference(h, d, s.opts.Client.Scheme()); err != nil {
			return nil, fmt.Errorf("making meshihostdisks %s/%s the host's: %w", h.Namespace, h.Name, err)
		}
		d.Spec.Decision = decision
		if err := s.opts.Client.Create(ctx, d); err != nil {
			return nil, err
		}
		return d, nil
	}
	orig := kept.DeepCopy()
	kept.Spec.Decision = decision
	if err := s.opts.Client.Patch(ctx, kept, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{})); err != nil {
		return nil, err
	}
	return kept, nil
}

// seenOther is the 409 of a person who saw another copy of what is kept
// than there is now (fresh): the look since, else the decision since,
// else whatever changed. With looked, d is the decision of the person's
// wish from fresh's survey (nil where none can be made), and hash the one
// the person saw: another one says that a look came since.
func (s *Server) seenOther(h *v1alpha1.MeshiHost, fresh *v1alpha1.MeshiHostDisks, looked bool, d *disks.Decision, hash string) error {
	title := v1alpha1.Title(h)
	if looked && (d == nil || d.Hash() != hash) {
		what := "what it found is not what you saw"
		if fresh != nil && fresh.Status.LastCheck != nil && fresh.Status.Survey != nil && fresh.Status.LastCheck.Survey == fresh.Status.Survey.Hash &&
			len(fresh.Status.LastCheck.Differences) > 0 {
			what = hostdisks.WhatChanged(fresh.Status.LastCheck.Differences[0])
		}
		if fresh != nil && fresh.Status.Survey != nil && !hostdisks.WrittenOver(h, fresh) {
			return errConflict("%s was looked at again since you opened this: %s", title, what)
		}
	}
	if fresh != nil && fresh.Spec.Decision != nil {
		kept := fresh.Spec.Decision
		words := "a decision that cannot be read"
		if dec, err := hostdisks.ReadDecision(kept); err == nil {
			words = hostdisks.Way(dec)
		}
		return errConflict("%s decided about %s %s: %s. Look at it again", v1alpha1.PersonText(kept.By), title, v1alpha1.AgoText(kept.At.Time, s.now()), words)
	}
	return errConflict("what is known of the disks of %s changed since you opened this. Look at it again", title)
}

// handleRemoveDecision takes a decision about a server's disks back: the
// server waits for a decision again. resourceVersion (a query parameter)
// is that of the MeshiHostDisks the person saw.
func (s *Server) handleRemoveDecision(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	rv := r.URL.Query().Get("resourceVersion")
	if rv == "" {
		return errInvalid("resourceVersion: give the resourceVersion of what you saw (GET .../disks)")
	}
	h, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	if err := s.checkDecisionHost(h); err != nil {
		return err
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	kept, err := s.getHostDisks(ctx, h)
	if err != nil {
		return err
	}
	if kept == nil || kept.Spec.Decision == nil {
		return errNotFound("nobody decided what happens to the disks of %s", v1alpha1.Title(h))
	}
	if err := checkDecisionTaken(h, kept); err != nil {
		return err
	}
	if kept.ResourceVersion != rv {
		return s.seenOther(h, kept, false, nil, "")
	}
	if err := s.stillUnclaimed(ctx, h); err != nil {
		return err
	}
	gone := kept.Spec.Decision.DeepCopy()
	setAuditDetails(w, map[string]string{"hash": gone.Hash})
	orig := kept.DeepCopy()
	kept.Spec.Decision = nil
	if err := s.opts.Client.Patch(ctx, kept, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) {
			fresh, ferr := s.getHostDisks(ctx, h)
			if ferr != nil {
				return ferr
			}
			return s.seenOther(h, fresh, false, nil, "")
		}
		if apierrors.IsNotFound(err) {
			return errNotFound("nobody decided what happens to the disks of %s", v1alpha1.Title(h))
		}
		return fmt.Errorf("taking back the decision about the disks of %s: %w", hostRef(ns, name), err)
	}
	s.recordDecision(r, h, audit.DisksDecisionRemoved, gone)
	s.opts.Log.Info("decision about the disks taken back", "host", ns+"/"+name, "by", principalOf(r), "hash", gone.Hash)
	writeJSON(w, http.StatusOK, s.disksAnswer(r, h, kept))
	return nil
}

// recordDecision writes the audit event of a decision saved or taken
// back (hostdisks.AuditDetails): never a folder's name.
func (s *Server) recordDecision(r *http.Request, h *v1alpha1.MeshiHost, event string, kept *v1alpha1.DiskDecision) {
	p, _ := authz.FromContext(r.Context())
	s.recorder.Record(r.Context(), audit.Event{
		Time: s.now(), Event: event, Outcome: audit.Success, Actor: audit.ActorOf(p), Source: RequestOrigin(r).Source(),
		RequestID: requestID(r), Target: &audit.Target{Kind: "MeshiHost", Namespace: h.Namespace, Name: h.Name}, Details: hostdisks.AuditDetails(kept),
	})
}

// cutText cuts a text to at most n bytes, on a character's border.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// checkReleaseFree refuses a release with disks=free that cannot be done:
// the decision it writes erases what the last look found, so a host
// without a look has none, nor has one whose empty disks an install wrote to
// since (hostdisks.WrittenOver); one whose data somebody decided to keep is not
// for others until that decision is taken back, and where something known is
// lost the host's name is typed (confirm). Nor are the disks of a claimed host
// anybody's to free, whatever is on them.
func (s *Server) checkReleaseFree(ctx context.Context, h *v1alpha1.MeshiHost, confirm string) error {
	if why := v1alpha1.ClaimedRefusal(h); why != "" {
		return errConflict("%s", why)
	}
	kept, err := s.getHostDisks(ctx, h)
	if err != nil {
		return err
	}
	if kept != nil && hostdisks.KeptForOwn(kept.Spec.Decision) {
		return errInvalid("params.%s: %s: take the decision about the disks of %s back first, or release it with disks=%s", v1alpha1.ParamDisks, notForOthers,
			v1alpha1.Title(h), v1alpha1.ReleaseAsk)
	}
	if hostdisks.WrittenOver(h, kept) {
		return errConflict("%s", v1alpha1.WrittenReleaseText(h))
	}
	survey, _ := storedSurvey(h, kept)
	if survey == nil {
		return errConflict("nobody has looked at the disks of %s: look at it first, or release it with disks=%s", v1alpha1.Title(h), v1alpha1.ReleaseAsk)
	}
	d, plan := hostdisks.Make(survey, disks.Wish{Way: disks.WayErase, Allow: disks.AllowListed}, disks.Machine{})
	switch {
	case d == nil:
		return errConflict("the disks of %s cannot all be erased: %s", v1alpha1.Title(h), plan.Problems[0].Text)
	case hostdisks.NeedsName(d, true) && confirm != h.Name:
		return errInvalid("confirm: type the host's name to confirm (%s): %s", h.Name, hostdisks.Describe(d))
	}
	return nil
}
