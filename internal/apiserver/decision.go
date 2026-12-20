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
	// Way is erase or disks.
	Way string `json:"way"`
	// Allow is listed (or empty) for a server that was looked at;
	// ifBlank, ifOldSystem or anything for one that nobody looked at.
	Allow string `json:"allow"`
	// Disks are for the way disks: each disk of the survey once.
	Disks []DiskWishDisk `json:"disks"`
	// Volumes are for the way erase: the keys of the provider's volumes
	// that are to be erased as well.
	Volumes []string `json:"volumes"`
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
	// Expires is when the decision would run out if it were saved now;
	// null when it would not.
	Expires *time.Time `json:"expires"`
	// NeedsName says that saving it needs the host's name typed.
	NeedsName bool `json:"needsName"`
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
	Kind string `json:"kind"`
	Role string `json:"role"`
	// System says that it belongs to a system.
	System bool     `json:"system"`
	Name   string   `json:"name"`
	Disks  []string `json:"disks"`
	Text   string   `json:"text"`
	Holds  string   `json:"holds"`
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

// DiskLoss is what a decision loses: how many things, how many bytes they
// hold as far as that is known.
type DiskLoss struct {
	Count int   `json:"count"`
	Used  int64 `json:"used"`
}

// DiskDecision is a decision about a server's disks as the API shows it.
type DiskDecision struct {
	// Way is erase or disks; Allow listed, or for one without a look
	// ifBlank, ifOldSystem or anything.
	Way   string `json:"way"`
	Allow string `json:"allow"`
	// Free says that others may use the server without another question.
	Free bool `json:"free"`
	// Source is Person, Same, Policy or Release.
	Source  string     `json:"source"`
	Like    string     `json:"like"`
	Policy  string     `json:"policy"`
	By      string     `json:"by"`
	At      *time.Time `json:"at"`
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

// newDiskItems converts the items of a decision or a plan.
func newDiskItems(items []disks.Item) []DiskItem {
	out := make([]DiskItem, 0, len(items))
	for _, it := range items {
		out = append(out, DiskItem{
			Kind: it.Kind, Role: it.Role, System: it.System, Name: it.Name, Disks: strs(it.Disks), Text: it.Text, Holds: it.Holds,
			Closed: it.Closed, Size: it.Size, Used: it.Used, Mounted: it.Mounted, Folders: strs(it.Folders), Count: it.Count,
		})
	}
	return out
}

// newDiskLoss is what a decision loses.
func newDiskLoss(d *disks.Decision) DiskLoss {
	l := hostdisks.LossOf(d)
	return DiskLoss{Count: l.Count, Used: l.Used}
}

// newDiskPlan converts ump's plan and the decision it made (nil where it
// has problems).
func newDiskPlan(rv string, d *disks.Decision, p *disks.Plan, free bool, now time.Time) DiskPlan {
	out := DiskPlan{
		ResourceVersion: rv, Disks: make([]PlanDisk, 0, len(p.Disks)), Gone: newDiskItems(p.Gone), Stays: newDiskItems(p.Stays),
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
		out.Hash, out.Loses, out.Lost = d.Hash(), d.Loses(), newDiskLoss(d)
		out.Expires = timePtr(hostdisks.Expires(d, now))
		out.NeedsName = hostdisks.NeedsName(d, free)
	}
	return out
}

// newDiskDecision converts a stored decision.
func newDiskDecision(kept *v1alpha1.DiskDecision) *DiskDecision {
	out := &DiskDecision{
		Free: kept.Free, Source: string(kept.Source), Like: kept.Like, Policy: kept.Policy, By: kept.By, At: timePtr(&kept.At),
		Expires: timePtr(kept.Expires), Note: kept.Note, UsedBy: kept.UsedBy, Hash: kept.Hash, Survey: kept.Survey,
		Disks: []PlanDisk{}, Gone: []DiskItem{}, Stays: []DiskItem{},
	}
	d, err := hostdisks.ReadDecision(kept)
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	out.Way, out.Allow, out.Words, out.Loses, out.Lost = d.Way, d.Allow, hostdisks.Describe(d), d.Loses(), newDiskLoss(d)
	out.Gone, out.Stays = newDiskItems(d.Gone), newDiskItems(d.Stays)
	for _, w := range d.Write {
		out.Disks = append(out.Disks, PlanDisk{Key: w.Key, Use: w.Use})
	}
	return out
}

// newDiskCheck converts status.lastCheck; nil without one.
func newDiskCheck(c *v1alpha1.DiskCheck) *DiskCheck {
	if c == nil {
		return nil
	}
	return &DiskCheck{
		OperationID: c.OperationID, At: timePtr(&c.At), Result: string(c.Result), Decision: c.Decision, Survey: c.Survey,
		Differences: strs(c.Differences),
	}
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
		if survey, ok := hostdisks.Decode(kept.Status.Survey); ok {
			if !mayInstall(r, h.Namespace) {
				hostdisks.DropFolders(survey)
			}
			out.Survey = newDiskSurvey(kept.Status.Survey, survey, now)
		} else if kept.Status.Survey != nil && out.Reason == "" {
			out.Reason = notReadable
		}
		if kept.Spec.Decision != nil {
			out.Decision = newDiskDecision(kept.Spec.Decision)
		}
		out.LastCheck = newDiskCheck(kept.Status.LastCheck)
	}
	out.Condition = disksFree(h, kept, now)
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
	survey, rv := storedSurvey(kept)
	if survey == nil && !in.blind() {
		p := DiskPlan{
			ResourceVersion: rv, Disks: []PlanDisk{}, Gone: []DiskItem{}, Stays: []DiskItem{}, Warnings: []SurveyNote{},
			Problems: []PlanProblem{{Field: "allow", Text: nobodyLooked(h)}},
		}
		writeJSON(w, http.StatusOK, p)
		return nil
	}
	var answer DiskPlan
	err = makePlan(r.Context(), func() {
		d, p := hostdisks.Make(survey, in.ump(), hostdisks.MachineOf(h))
		answer = newDiskPlan(rv, d, p, in.Free, s.now())
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, answer)
	return nil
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
// nil and "" without one.
func storedSurvey(kept *v1alpha1.MeshiHostDisks) (*disks.Survey, string) {
	if kept == nil {
		return nil, ""
	}
	s, _ := hostdisks.Decode(kept.Status.Survey)
	return s, kept.ResourceVersion
}

// nobodyLooked is the refusal of a decision from a look that there is
// not.
func nobodyLooked(h *v1alpha1.MeshiHost) string {
	return fmt.Sprintf("nobody has looked at the disks of %s: look at it first, or decide without looking", v1alpha1.Title(h))
}

// checkDecisionHost refuses a decision, or taking one back, on a host
// whose disks are not the person's to decide about now.
func (s *Server) checkDecisionHost(h *v1alpha1.MeshiHost) error {
	now := s.now()
	switch {
	case h.Spec.Archive != nil:
		return errConflict("%s is archived: restore it first", v1alpha1.Title(h))
	case h.Spec.ConsumerRef != nil:
		return errConflict("%s", v1alpha1.HoldProblem(h, now))
	case underWay(h) != "":
		return errConflict("an operation is under way on %s: cancel it first", v1alpha1.Title(h))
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
	survey, rv := storedSurvey(kept)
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
		return errConflict("%s", nobodyLooked(h))
	case d == nil:
		p := plan.Problems[0]
		if p.Field != "" {
			return errInvalid("%s: %s", p.Field, p.Text)
		}
		return errInvalid("%s", p.Text)
	case d.Hash() != in.Hash:
		return errInvalid("hash: this is not the decision that the plan showed: ask for the plan again")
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
	saved, err := s.writeDecision(ctx, h, kept, decision)
	if err != nil {
		if apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
			fresh, ferr := s.getHostDisks(ctx, h)
			if ferr != nil {
				return ferr
			}
			var again *disks.Decision
			if s2, _ := storedSurvey(fresh); s2 != nil || in.blind() {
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
		if fresh != nil && fresh.Status.Survey != nil {
			return errConflict("%s was looked at again since you opened this: %s", title, what)
		}
	}
	if fresh != nil && fresh.Spec.Decision != nil {
		kept := fresh.Spec.Decision
		words := "a decision that cannot be read"
		if dec, err := hostdisks.ReadDecision(kept); err == nil {
			words = hostdisks.Way(dec)
		}
		return errConflict("%s decided about %s %s: %s. Look at it again", v1alpha1.PersonText(kept.By), title, agoText(kept.At.Time, s.now()), words)
	}
	return errConflict("what is known of the disks of %s changed since you opened this. Look at it again", title)
}

// agoText says how long ago something happened, in a sentence: "2
// minutes ago", "on 17 Dec".
func agoText(at, now time.Time) string {
	d := now.Sub(at)
	switch {
	case d < time.Minute:
		return "just now"
	case d < 2*time.Minute:
		return "a minute ago"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d/time.Minute))
	case d < 2*time.Hour:
		return "an hour ago"
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d/time.Hour))
	}
	return "on " + v1alpha1.DayText(at, now)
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
	if kept.ResourceVersion != rv {
		return s.seenOther(h, kept, false, nil, "")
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
// without a look has none, and where something known is lost the host's
// name is typed (confirm).
func (s *Server) checkReleaseFree(ctx context.Context, h *v1alpha1.MeshiHost, confirm string) error {
	kept, err := s.getHostDisks(ctx, h)
	if err != nil {
		return err
	}
	survey, _ := storedSurvey(kept)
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
