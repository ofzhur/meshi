// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
)

// This file holds what an install does with the decision about the disks
// (docs/hosts.md, "What happens to a server's disks"): check finds the one
// the person saw, or makes one for a server that looks empty; look and
// check-disks compare it with the disks before anything is written;
// take-decision marks it as this install's, from where nobody takes it
// back; look-after compares it with the new system's disks and removes
// it. The checkpoint keeps its hash only.

// diskUse is the decision about the disks an install's step writes by.
type diskUse struct {
	// kept is the decision as the host's MeshiHostDisks keeps it, and
	// decision what it says.
	kept     *v1alpha1.DiskDecision
	decision *umpdisks.Decision
	// half is what an earlier install with the decision wrote, where it
	// may have written; nil for none.
	half *umpdisks.Written
	// run is how far that install came (status.written.run), for one that
	// goes on in its rescue system; "" for none.
	run string
	// left is the run of the last install that wrote and did not go through,
	// whatever decision it had: what it left the server running.
	left string
	// made says that check made the decision: the server looks empty, and
	// nobody decided about it.
	made bool
	// earlier says that an earlier install may have left the disks
	// half-written: the host's MeshiHostDisks has its status.written,
	// whatever decision it wrote by.
	earlier bool
}

// decisionForInstall finds the decision the install writes by: the one
// the person saw (the param decision), which must not have run out or be
// changed, nor be used by another operation that runs; without the param,
// on a server whose disks look empty, one that writes only while they are,
// which check makes. The MeshiHostDisks is read past the cache.
func (r *HostReconciler) decisionForInstall(ctx context.Context, s *stepRun) (*diskUse, error) {
	h, now := s.host, r.now()
	d, err := r.hostDisks(ctx, h)
	if err != nil {
		return nil, err
	}
	use, err := r.decisionFound(h, d, s, now)
	if w := writtenBy(d); use != nil && w != "" && w != cutBytes(s.id, 64) && !installSucceeded(h, w) {
		use.earlier, use.left = true, d.Status.Written.Run
	}
	return use, err
}

// writtenBy is the operation the status.written of a MeshiHostDisks
// names; "" for none.
func writtenBy(d *v1alpha1.MeshiHostDisks) string {
	if d == nil || d.Status.Written == nil {
		return ""
	}
	return d.Status.Written.OperationID
}

// installSucceeded says whether the host's status.installs has the
// operation's install, and it went through. What such an install wrote is
// the new system, not half-written disks: look-after removes its
// status.written and its decision, and where that did not happen (it was
// cancelled there, or the writes failed), what it left counts as
// nothing's.
func installSucceeded(h *v1alpha1.MeshiHost, id string) bool {
	in := v1alpha1.InstallOf(h, id)
	return in != nil && in.State == v1alpha1.InstallSucceeded
}

// decisionFound is decisionForInstall's decision, of the MeshiHostDisks
// it read. That of the account's rule for new servers holds only where the
// server waits in the rescue system as the install begins. Where a cluster's machine
// made that decision its own, what the host says of the server does not refuse the
// next install of that machine: it may be from an attempt during which nothing
// answered, and nobody can decide about a claimed host. check looks at the server
// then, and refuses the install after that look (checkInstall).
func (r *HostReconciler) decisionFound(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, s *stepRun, now time.Time) (*diskUse, error) {
	want, by := s.params()[v1alpha1.ParamDecision], s.op().RequestedBy
	var kept *v1alpha1.DiskDecision
	if d != nil {
		kept = d.Spec.Decision
	}
	looks := s.forMachine() && v1alpha1.TakenFromRule(kept)
	if !looks && hostdisks.Elsewhere(h, kept) && !hostdisks.Void(h, kept) && (want == "" || want == kept.Hash) {
		return nil, errors.New(v1alpha1.RuleElsewhereText(h))
	}
	if want == "" {
		v := hostdisks.Free(h, d, now)
		switch {
		case kept != nil && madeFor(kept, by):
			// made by an earlier run of this step
		case kept != nil:
			return nil, errors.New(v1alpha1.DecidedText(h, kept, now))
		case hostdisks.WrittenOver(h, d):
			return nil, errors.New(v1alpha1.WrittenText(h))
		case v.Reason != v1alpha1.DisksFreeBlank:
			return nil, errors.New(v1alpha1.UndecidedText(h))
		default:
			return r.makeDecision(h, d, by)
		}
	}
	switch {
	case kept == nil:
		return nil, fmt.Errorf("the decision about the disks of %s was taken back: nothing was written", v1alpha1.Title(h))
	case want != "" && kept.Hash != want:
		return nil, errors.New(v1alpha1.DecidedOtherText(h, kept, now))
	}
	return useDecision(h, d, s.id, now)
}

// madeFor says whether a decision is one check makes for a server that
// looks empty, on the request of by.
func madeFor(kept *v1alpha1.DiskDecision, by string) bool {
	return hostdisks.ForEmpty(kept, cutBytes(by, v1alpha1.MaxDecisionBy))
}

// makeDecision is the decision check makes for a server that looks empty:
// erase, and only while the disks are blank, for the machine the last
// look saw.
func (r *HostReconciler) makeDecision(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, by string) (*diskUse, error) {
	m := hostdisks.MachineOf(h)
	if d != nil {
		if s, ok := hostdisks.Decode(d.Status.Survey); ok && s.Machine != (umpdisks.Machine{}) {
			m = s.Machine
		}
	}
	dec, plan := hostdisks.Make(nil, umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowBlank}, m)
	if dec == nil {
		why := "ump made none"
		if len(plan.Problems) > 0 {
			why = plan.Problems[0].Text
		}
		return nil, fmt.Errorf("no decision to install on the empty disks of %s can be made: %s", v1alpha1.Title(h), why)
	}
	text, err := hostdisks.Text(dec)
	if err != nil {
		return nil, err
	}
	kept := &v1alpha1.DiskDecision{
		Text: text, Hash: dec.Hash(), Source: v1alpha1.DecisionByPerson,
		By: cutBytes(by, v1alpha1.MaxDecisionBy), At: metav1.NewTime(r.now()), Expires: hostdisks.Expires(dec, r.now()),
	}
	return &diskUse{kept: kept, decision: dec, made: true}, nil
}

// useDecision reads a stored decision for an install: it must not have run
// out, a later look must not have found it changed, and no other
// operation may use it now. One that an install which ended used counts
// again, and what that install wrote (status.written) is its half, unless
// that install went through: its new system is on the disks then, which
// is compared with the decision as anything else is. A decision of the way
// keep is refused then, and counts until then whatever a look found
// (hostdisks.Free).
func useDecision(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, id string, now time.Time) (*diskUse, error) {
	kept := d.Spec.Decision
	if hostdisks.Void(h, kept) {
		return nil, errors.New(v1alpha1.UndecidedText(h))
	}
	dec, err := hostdisks.ReadDecision(kept)
	if err != nil {
		return nil, fmt.Errorf("the decision about the disks of %s cannot be read: %w", v1alpha1.Title(h), err)
	}
	switch v := hostdisks.Free(h, d, now); v.State {
	case v1alpha1.DecisionRunOut, v1alpha1.DecisionChanged:
		return nil, errors.New(v.Message)
	}
	if used := kept.UsedBy; used != "" && used != id && runs(h, used) {
		return nil, fmt.Errorf("the decision about the disks of %s is used by operation %s, which runs", v1alpha1.Title(h), used)
	}
	use := &diskUse{kept: kept, decision: dec}
	if w := hostdisks.LeftBy(h, d); w != nil && w.OperationID != id {
		use.half, use.run = writtenOf(w), w.Run
	}
	return use, nil
}

// runs says whether the operation id runs on the host.
func runs(h *v1alpha1.MeshiHost, id string) bool {
	op := h.Status.LastOperation
	return op != nil && op.ID == id && op.State == v1alpha1.OperationRunning
}

// writeMadeDecision writes the decision check made, while the host's
// MeshiHostDisks has none: one that somebody wrote meanwhile is theirs.
func (r *HostReconciler) writeMadeDecision(ctx context.Context, s *stepRun, use *diskUse) error {
	d, err := r.ensureDisks(ctx, s.host)
	if err != nil {
		return err
	}
	other := ""
	err = patchMeta(ctx, s.disks(), d, true, func(d *v1alpha1.MeshiHostDisks) {
		switch cur := d.Spec.Decision; {
		case cur == nil:
			d.Spec.Decision, other = use.kept.DeepCopy(), ""
		case cur.Hash == use.kept.Hash && madeFor(cur, s.op().RequestedBy):
			other = ""
		default:
			other = v1alpha1.PersonText(cur.By)
		}
	})
	switch {
	case err != nil:
		return fmt.Errorf("writing the decision about the disks failed: %w", err)
	case other != "":
		return fmt.Errorf("%s decided about %s while the install began: install with that decision", other, v1alpha1.Title(s.host))
	}
	logf.FromContext(ctx).Info("decided to install on the empty disks only while they are empty", "decision", use.kept.Hash)
	return nil
}

// installDecision is the decision a step up to check-disks writes by: the
// one check found, as it is now. One that was taken back, changed, or ran
// out meanwhile ends the install, with nothing written.
func (r *HostReconciler) installDecision(ctx context.Context, s *stepRun, rec *installRecord) (*diskUse, error) {
	d, err := r.hostDisks(ctx, s.host)
	if err != nil {
		return nil, err
	}
	title := v1alpha1.Title(s.host)
	switch {
	case d == nil || d.Spec.Decision == nil:
		return nil, fmt.Errorf("the decision about the disks of %s was taken back: nothing was written", title)
	case d.Spec.Decision.Hash != rec.Decision:
		return nil, fmt.Errorf("%s: nothing was written", v1alpha1.DecidedOtherText(s.host, d.Spec.Decision, r.now()))
	}
	use, err := useDecision(s.host, d, s.id, r.now())
	if err != nil {
		return nil, fmt.Errorf("%w: nothing was written", err)
	}
	if !rec.Half {
		use.half, use.run = nil, ""
	}
	return use, nil
}

// takenDecision is the decision run-installer writes by: the one this
// install took. Without it (somebody removed it with kubectl) the
// installer does not start.
func (r *HostReconciler) takenDecision(ctx context.Context, s *stepRun, rec *installRecord) (*diskUse, error) {
	d, err := r.hostDisks(ctx, s.host)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Spec.Decision == nil || d.Spec.Decision.Hash != rec.Decision || d.Spec.Decision.UsedBy != s.id {
		return nil, fmt.Errorf("the decision about the disks of %s was taken back during the install", v1alpha1.Title(s.host))
	}
	if s.forMachine() && !claimed(d, s.id) {
		return nil, fmt.Errorf("the record of the disks of %s that the cluster takes was removed during the install", v1alpha1.Title(s.host))
	}
	dec, err := hostdisks.ReadDecision(d.Spec.Decision)
	if err != nil {
		return nil, fmt.Errorf("the decision about the disks of %s cannot be read: %w", v1alpha1.Title(s.host), err)
	}
	use := &diskUse{kept: d.Spec.Decision, decision: dec}
	if rec.keeps() && rec.Half && rec.PrevWritten != nil {
		// the disks are compared again where the installer runs again
		use.half = writtenOf(rec.PrevWritten)
	}
	return use, nil
}

// changedText says what a comparison with the decision found, in a line:
// the first difference, and how many more there are.
func changedText(diffs []string) string {
	if len(diffs) == 0 {
		return "the disks are not as decided"
	}
	what := hostdisks.WhatChanged(diffs[0])
	if n := len(diffs) - 1; n > 0 {
		what += fmt.Sprintf(" (and %d more)", n)
	}
	return what
}

// lookBefore looks at the disks in the system the server runs, before it
// is restarted, and compares them with the decision: what nobody agreed to
// lose ends the install, and the server is not restarted. A server that is
// off, lets nobody in, or not as root goes on: the look in ump's rescue
// system counts. Where an earlier install with the decision failed while it wrote,
// the rescue system that the server still runs is left out of the look
// (withoutRescue). One that waits in the rescue system is looked at there; where it
// is not, check decides again, and a system that nobody knows ends the install
// (install_waiting.go).
func lookBefore(ctx context.Context, s *stepRun) stepOutcome {
	run, out, ok := beginInstall(ctx, s, true)
	if !ok {
		return out
	}
	rec, r := run.rec, s.r
	use, err := r.installDecision(ctx, s, rec)
	if err != nil {
		return stepFailed(err)
	}
	switch {
	case rec.keeps() && rec.startsThere():
		return run.lookToKeepThere(ctx, use)
	case rec.keeps():
		return run.lookToKeep(ctx, use)
	}
	next := func(progress string) stepOutcome {
		if rec.startsThere() {
			return stepNext(v1alpha1.StepLoadImage).with(rec.String(), progress)
		}
		return stepNext(v1alpha1.StepEnterProviderRescue).with(rec.String(), rec.says(progress))
	}
	if rec.Power == v1alpha1.PowerOff {
		return next("the server is off: its disks are looked at in the rescue system")
	}
	var res *inspect.Result
	if rec.Waited != nil {
		there := r.lookWaiting(ctx, s.host, s.account)
		defer there.close()
		if out, ends := run.cameUp(ctx, there); ends {
			return out
		}
		if there.found != foundThere {
			return next("the rescue system that the server waits in did not let meshi in: the disks are looked at after the restart")
		}
		res = &inspect.Result{Disks: r.surveyInRescue(ctx, s.host, s.account, there.conn, false)}
	} else {
		target, err := r.loginTarget(ctx, s.host, s.account, inspect.ModeInspect)
		if err != nil {
			return next("no look before the restart: the disks are looked at in the rescue system")
		}
		if res, err = r.Options.Inspect(ctx, target); err != nil {
			logf.FromContext(ctx).Info("no look at the disks before the restart", "loginRefused", errors.Is(err, inspect.ErrLoginRefused))
			return next("the running system did not let meshi in: the disks are looked at in the rescue system")
		}
	}
	switch {
	case res.Disks == nil || res.Disks.Survey == nil:
		why := "the look failed"
		if res.Disks != nil {
			why = res.Disks.Reason
		}
		if rec.startsThere() {
			return next(fmt.Sprintf("no look in the rescue system that the server waits in (%s): the disks are looked at in ump's", why))
		}
		return next(fmt.Sprintf("no look before the restart (%s): the disks are looked at in the rescue system", why))
	}
	if use.half != nil {
		// else what the earlier install wrote would be new, and the host would say that
		// the server has that system. What somebody mounted there still counts:
		// check-disks looks after a restart, and sees no mount any more
		res.Disks.Survey = withoutRescue(res.Disks.Survey)
	}
	news := r.keepLook(ctx, s.disks(), s.host, s.id, res.Disks, machineUUID(&res.Hardware))
	now := r.now()
	if diffs := hostdisks.Differences(use.decision.Check(res.Disks.Survey, use.half)); len(diffs) > 0 {
		r.noteNews(ctx, s, news)
		return stepFailed(&endMessage{text: fmt.Sprintf("Nothing was written and %s was not restarted. Since %s decided: %s",
			v1alpha1.Title(s.host), v1alpha1.PersonText(use.kept.By), changedText(diffs))})
	}
	progress := "the disks are as decided; arming the rescue system next"
	if rec.startsThere() {
		progress = "the disks are as decided; loading ump's rescue system from the one that the server waits in next"
	}
	out = next(progress)
	out.mutate = func(h *v1alpha1.MeshiHost) { news.apply(h, now) }
	return out
}

// noteNews writes what a look found to the host's status, where the step
// ends the operation (whose end writes no step's findings).
func (r *HostReconciler) noteNews(ctx context.Context, s *stepRun, news *diskNews) {
	if news == nil {
		return
	}
	now := r.now()
	_, err := s.write(ctx, r.patcher(), s.host, func(h *v1alpha1.MeshiHost) { news.apply(h, now) })
	if err != nil && ctx.Err() == nil {
		logf.FromContext(ctx).Error(quiet(err), "writing what the look at the disks found failed")
	}
}

// checkDisks looks at the disks in ump's rescue system and compares them
// with the decision (ump's CheckDisks). What it found is kept, with the
// comparison, before the step passes or fails: the host's MeshiHostDisks
// says what stood in the way.
func checkDisks(ctx context.Context, s *stepRun) stepOutcome {
	run, out, ok := beginInstall(ctx, s, true)
	if !ok {
		return out
	}
	if out, ok := run.resumed(v1alpha1.StepCheckDisks); ok {
		return out
	}
	r, rec := s.r, run.rec
	use, err := r.installDecision(ctx, s, rec)
	if err != nil {
		return stepFailed(err)
	}
	run.decision, run.half = use.decision, use.half
	p, err := run.trip.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	in := run.installation(ctx, p)
	keeper := &lookKeeper{run: run, use: use}
	keeper.into(ctx, in)
	before := rec.Rescue.Step
	cp := *rec.Rescue
	err = install.CheckDisks(ctx, in, &cp)
	rec.keep(cp, r.now())
	var changed *install.DisksChanged
	if errors.As(err, &changed) {
		r.noteNews(ctx, s, keeper.news)
		if rec.keeps() {
			return stepFailed(run.keptDiffer(ctx, changed, use))
		}
		return stepFailed(&endMessage{err: err, text: fmt.Sprintf("Nothing was written. %s. Since %s decided: %s",
			unwrittenEnd(s.host, rec), v1alpha1.PersonText(use.kept.By), changedText(hostdisks.Differences(changed.Differences)))})
	}
	out = run.after(ctx, v1alpha1.StepCheckDisks, before, err)
	if out.next == v1alpha1.StepTakeDecision && rec.Warned != "" {
		out.progress = rec.warning()
	}
	return run.withNews(ctx, out, keeper.news)
}

// unwrittenEnd says where the cleanup of an install that wrote nothing
// leaves the server: as it was before the install, on or off; in ump's
// rescue system where an earlier install may have half-written its disks,
// which nothing starts, and where it waited in the rescue system before. One
// that was off, and whose data is to stay, is left on where its system runs by
// then (switchOffKept).
func unwrittenEnd(h *v1alpha1.MeshiHost, rec *installRecord) string {
	switch {
	case rec.Earlier, rec.Waited != nil:
		return v1alpha1.Title(h) + " stays in ump's rescue system"
	case rec.Power == v1alpha1.PowerOff && rec.keeps():
		return v1alpha1.Title(h) + " was off before, and is switched off again unless its system runs by then"
	case rec.Power == v1alpha1.PowerOff:
		return v1alpha1.Title(h) + " is switched off again"
	}
	return v1alpha1.Title(h) + " starts its old system again"
}

// keepCheck keeps a look in ump's rescue system, the installer's plan where
// there is one, and what the comparison with the decision found: the survey
// and status.lastCheck of the host's MeshiHostDisks, in one write. What the
// host's status is to say of it is returned; nil when it could not be kept.
func (r *HostReconciler) keepCheck(ctx context.Context, s *stepRun, survey *umpdisks.Survey, use *diskUse, found []umpdisks.Difference, plan string) *diskNews {
	at, opID := r.now(), cutBytes(s.id, maxDisksOperationID)
	kept, err := hostdisks.Encode(survey, at, opID)
	if err != nil {
		logf.FromContext(ctx).Error(quiet(err), "keeping what is on the disks failed")
		return nil
	}
	d, err := r.ensureDisks(ctx, s.host)
	if err != nil {
		logf.FromContext(ctx).Error(quiet(err), "keeping what is on the disks failed")
		return nil
	}
	diffs := hostdisks.Differences(found)
	check := &v1alpha1.DiskCheck{OperationID: opID, At: kept.At, Survey: kept.Hash, Decision: use.kept.Hash, Result: v1alpha1.DiskCheckSame, Plan: plan}
	if len(diffs) > 0 {
		check.Result, check.Differences = v1alpha1.DiskCheckDifferent, diffs
	}
	news := &diskNews{summary: hostdisks.Summary(survey, at)}
	err = patchStatus(ctx, s.disks(), d, func(d *v1alpha1.MeshiHostDisks) {
		d.Status.Survey, d.Status.LastCheck = kept.DeepCopy(), check.DeepCopy()
	})
	if errors.Is(err, errTaken) {
		return nil
	}
	if err != nil {
		logf.FromContext(ctx).Error(quiet(err), "keeping what is on the disks failed")
		return nil
	}
	news.disks = d
	if len(diffs) > 0 {
		news.changed = slices.Clone(diffs)
	}
	return news
}

// takeDecision marks the decision as this install's (spec.decision.usedBy),
// in one write locked to a fresh copy that still has it, and writes what
// the installer writes to (status.written). From here on the API takes it
// back no more. An earlier install's mark and status.written are recorded
// before, for restore-hold to put back where this install writes nothing. An
// install for a cluster writes what the cluster takes before all that (claimDisks),
// and has the host wait for a decision whatever becomes of its claim.
func takeDecision(ctx context.Context, s *stepRun) stepOutcome {
	run, out, ok := beginInstall(ctx, s, true)
	if !ok {
		return out
	}
	r, rec := s.r, run.rec
	if err := run.uncleanInPlan(); err != nil {
		return stepFailed(err)
	}
	if _, err := r.installDecision(ctx, s, rec); err != nil {
		return stepFailed(err)
	}
	d, err := r.hostDisks(ctx, s.host)
	if err != nil {
		return stepFailed(err)
	}
	if d == nil || d.Spec.Decision == nil {
		return stepFailed(fmt.Errorf("the decision about the disks of %s was taken back: nothing was written", v1alpha1.Title(s.host)))
	}
	if used := d.Spec.Decision.UsedBy; used != s.id {
		rec.PrevUsedBy = used
	}
	if w := d.Status.Written; w == nil || w.OperationID != cutBytes(s.id, 64) {
		rec.PrevWritten = w.DeepCopy()
	}
	if err := s.record(ctx, rec.String(), "taking the decision about the disks"); err != nil {
		return stepFailed(err)
	}
	if s.forMachine() {
		if err := rec.claimDisks(ctx, s, d); err != nil {
			return stepFailed(err)
		}
	}
	gone := false
	err = patchMeta(ctx, s.disks(), d, true, func(d *v1alpha1.MeshiHostDisks) {
		dec := d.Spec.Decision
		// another mark than the one recorded would not come back
		if gone = dec == nil || dec.Hash != rec.Decision || dec.UsedBy != s.id && dec.UsedBy != rec.PrevUsedBy ||
			dec.UsedBy != "" && dec.UsedBy != s.id && runs(s.host, dec.UsedBy); !gone {
			dec.UsedBy = s.id
		}
	})
	switch {
	case apierrors.IsNotFound(err), err == nil && gone:
		return stepFailed(fmt.Errorf("the decision about the disks of %s was taken back: nothing was written", v1alpha1.Title(s.host)))
	case err != nil:
		return stepFailed(fmt.Errorf("taking the decision about the disks failed: %w", err))
	}
	if err := r.takeDisks(ctx, s, d, rec); err != nil {
		return stepFailed(err)
	}
	return s.toInstaller(rec)
}

// decisionTaken says whether take-decision went through: the decision is
// this install's. What it writes to is written again where it is not.
func decisionTaken(ctx context.Context, s *stepRun) (stepOutcome, checkVerdict) {
	rec, err := readInstallRecord(s.checkpoint())
	if err != nil {
		return stepOutcome{}, checkUnknown
	}
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil || d == nil || d.Spec.Decision == nil || d.Spec.Decision.UsedBy != s.id || s.forMachine() && !claimed(d, s.id) {
		return stepOutcome{}, checkNotDone
	}
	if w := d.Status.Written; w == nil || w.OperationID != s.id {
		if err := s.r.takeDisks(ctx, s, d, rec); err != nil {
			return stepFailed(err), checkDone
		}
	}
	return s.toInstaller(rec), checkDone
}

// toInstaller goes on to the installer with a decision that is this install's: what is on
// the disks is that of no new server any more, and where it is to be a cluster's, nobody
// else gets the host without a decision about them.
func (s *stepRun) toInstaller(rec *installRecord) stepOutcome {
	out := stepNext(v1alpha1.StepRunInstaller).with(rec.String(), "the decision about the disks is the install's now")
	forMachine := s.forMachine()
	out.mutate = func(h *v1alpha1.MeshiHost) {
		newNoMore(h, s.r.now())
		if forMachine {
			gateDisks(h)
		}
	}
	return out
}

// writes is what the installer writes to, from ump's checkpoint; nil where that
// does not say it.
func (rec *installRecord) writes() *umpdisks.Written {
	w := rec.Rescue.Written()
	if w == nil && rec.Resumed && rec.PrevWritten != nil {
		// the installer of the earlier install was done, and only its record
		// is still to be read
		w = writtenOf(rec.PrevWritten)
	}
	return w
}

// takeDisks is writeWritten for an install that is about to write.
func (r *HostReconciler) takeDisks(ctx context.Context, s *stepRun, d *v1alpha1.MeshiHostDisks, rec *installRecord) error {
	w := rec.writes()
	if w == nil {
		return errors.New("ump's checkpoint does not say which disks the installer writes to")
	}
	return r.writeWritten(ctx, s, d, rec, w)
}

// writeWritten writes what the installer writes to (w) to the
// MeshiHostDisks's status.written.
func (r *HostReconciler) writeWritten(ctx context.Context, s *stepRun, d *v1alpha1.MeshiHostDisks, rec *installRecord, w *umpdisks.Written) error {
	if kept := d.Spec.Decision; kept != nil && kept.Hash == rec.Decision {
		if dec, err := hostdisks.ReadDecision(kept); err == nil {
			nameWritten(w, dec)
		}
	}
	written := keptWritten(w, s.id, r.now())
	err := patchStatus(ctx, s.disks(), d, func(d *v1alpha1.MeshiHostDisks) { d.Status.Written = written.DeepCopy() })
	if err != nil {
		return fmt.Errorf("recording which disks the installer writes to failed: %w", err)
	}
	return nil
}

// nameWritten gives the disks an installer writes to the keys and models
// they have in the decision, which ump's checkpoint leaves out: those of the
// disk of the decision with an identity in common, else of the only one of
// the same size and use. ump compares a half-written install by
// identities and sizes; the keys are for people and clients.
func nameWritten(w *umpdisks.Written, dec *umpdisks.Decision) {
	for i := range w.Disks {
		wd := &w.Disks[i]
		j := slices.IndexFunc(dec.Write, func(ref umpdisks.DiskRef) bool { return sharesIdentity(wd.IDs, ref.IDs) })
		if j < 0 {
			var same []int
			for k, ref := range dec.Write {
				if ref.Size == wd.Size && ref.Use == wd.Use {
					same = append(same, k)
				}
			}
			if len(same) == 1 {
				j = same[0]
			}
		}
		if j >= 0 {
			if wd.Key == "" {
				wd.Key = dec.Write[j].Key
			}
			if wd.Model == "" {
				wd.Model = dec.Write[j].Model
			}
		}
	}
}

// sharesIdentity says whether two disks have an identity in common; serial
// numbers are compared without case.
func sharesIdentity(a, b []umpdisks.Identity) bool {
	for _, x := range a {
		for _, y := range b {
			if x.Value != "" && x.Kind == y.Kind && strings.EqualFold(x.Value, y.Value) {
				return true
			}
		}
	}
	return false
}

// keptWritten is what an installer writes to as a MeshiHostDisks keeps it.
func keptWritten(w *umpdisks.Written, id string, at time.Time) *v1alpha1.DisksWritten {
	out := &v1alpha1.DisksWritten{OperationID: cutBytes(id, 64), At: metav1.NewTime(at), Disks: []v1alpha1.WrittenDisk{}}
	for _, disk := range w.Disks {
		if len(out.Disks) == v1alpha1.MaxWrittenDisks {
			break
		}
		kd := v1alpha1.WrittenDisk{Key: cutBytes(disk.Key, 64), Table: cutBytes(disk.Table, 36), Model: cutRunes(disk.Model, 256), Size: disk.Size, Use: cutBytes(disk.Use, 16)}
		for _, id := range disk.IDs {
			if len(kd.IDs) == v1alpha1.MaxDiskIDs {
				break
			}
			kd.IDs = append(kd.IDs, v1alpha1.DiskIdentity{Kind: cutBytes(id.Kind, 32), Value: cutRunes(id.Value, 256)})
		}
		out.Disks = append(out.Disks, kd)
	}
	for _, t := range w.Tables {
		if len(out.Tables) < v1alpha1.MaxWrittenDisks {
			out.Tables = append(out.Tables, cutBytes(t, 36))
		}
	}
	for _, p := range w.Places {
		if len(out.Places) < v1alpha1.MaxWrittenPlaces {
			out.Places = append(out.Places, v1alpha1.DiskIdentity{Kind: cutBytes(p.Kind, 32), Value: cutRunes(p.Value, 256)})
		}
	}
	return out
}

// writtenOf is what a MeshiHostDisks keeps of what an installer wrote to,
// as ump takes it.
func writtenOf(w *v1alpha1.DisksWritten) *umpdisks.Written {
	out := &umpdisks.Written{Disks: []umpdisks.DiskRef{}, Tables: slices.Clone(w.Tables)}
	if out.Tables == nil {
		out.Tables = []string{}
	}
	for _, d := range w.Disks {
		ref := umpdisks.DiskRef{Key: d.Key, IDs: []umpdisks.Identity{}, Table: d.Table, Model: d.Model, Size: d.Size, Use: d.Use}
		for _, id := range d.IDs {
			ref.IDs = append(ref.IDs, umpdisks.Identity{Kind: id.Kind, Value: id.Value})
		}
		out.Disks = append(out.Disks, ref)
	}
	for _, p := range w.Places {
		out.Places = append(out.Places, umpdisks.Identity{Kind: p.Kind, Value: p.Value})
	}
	return out
}

// untakeDecision takes back what an install that wrote nothing marked on
// the decision: usedBy and status.written of this operation. Those of an
// earlier install that take-decision found (rec) come back: what it may
// have half-written stays known.
func (r *HostReconciler) untakeDecision(ctx context.Context, s *stepRun, rec *installRecord) error {
	id := s.id
	d, err := r.hostDisks(ctx, s.host)
	if err != nil || d == nil {
		return err
	}
	err = patchMeta(ctx, s.disks(), d, true, func(d *v1alpha1.MeshiHostDisks) {
		if dec := d.Spec.Decision; dec != nil && dec.UsedBy == id {
			dec.UsedBy = rec.PrevUsedBy
		}
	})
	if err != nil {
		return client.IgnoreNotFound(fmt.Errorf("taking back the install's mark on the decision about the disks failed: %w", err))
	}
	err = patchStatus(ctx, s.disks(), d, func(d *v1alpha1.MeshiHostDisks) {
		if w := d.Status.Written; w != nil && w.OperationID == cutBytes(id, 64) {
			d.Status.Written = rec.PrevWritten.DeepCopy()
		}
		if w := d.Status.Written; w != nil && rec.keeps() && rec.Earlier {
			// the server stays in this install's rescue system
			w.Run = withKeys(w.Run, rec.shownKeys())
		}
	})
	if err != nil {
		return client.IgnoreNotFound(fmt.Errorf("taking back which disks the install was to write to failed: %w", err))
	}
	return nil
}

// lookAfter looks at the disks in the new system, through its
// administrator, and compares them with the decision (ump's After): what
// was to stay must be there. Nobody can look into Talos. The install has
// succeeded whatever happens here: its message says what is missing, or that
// nobody could look and why. Then the decision it used goes, and
// status.written with it. A run after a restart that finds what an earlier run
// kept ends with that, and looks no second time.
func lookAfter(ctx context.Context, s *stepRun) stepOutcome {
	rec, err := readInstallRecord(s.checkpoint())
	switch {
	case err != nil:
		return stepFailed(err)
	case rec.Rescue == nil || rec.Rescue.System == nil || rec.Rescue.System.Admin == "" && !rec.isTalos():
		return stepFailed(errors.New("ump's checkpoint does not say which system was installed"))
	}
	r, now, id := s.r, s.r.now(), cutBytes(s.id, 64)
	run := &installRun{s: s, rec: rec, trip: rec.trip(s)}
	after := &v1alpha1.DisksAfterwards{OperationID: id, At: metav1.NewTime(now), Result: v1alpha1.AfterwardsNotLooked}
	d, err := r.hostDisks(ctx, s.host)
	switch {
	case err != nil:
		logf.FromContext(ctx).Error(quiet(err), "reading the host's disks after the install failed")
		return stepDone(run.installed(after, "what meshi keeps of its disks could not be read", nil, now))
	case d != nil && d.Status.Afterwards != nil && d.Status.Afterwards.OperationID == id:
		// an earlier run kept what it found, and meshi stopped before the
		// install's end was written
		kept := d.Status.Afterwards.DeepCopy()
		return stepDone(run.installed(kept, rec.AfterWhy, r.keepAfterwards(ctx, s, rec, nil, kept), now))
	}
	why := ""
	if rec.isTalos() {
		why = noTalosLook
	} else if !holdsFor(s.host, s.id) {
		why = errHoldGone(s.host).Error()
	} else if run.signer, _, err = rec.key(ctx, s); err != nil {
		why = oneLine(err.Error())
	}
	var look *inspect.Look
	if why == "" {
		look = run.lookInSystem(ctx)
		why = look.Reason
	}
	var dec *umpdisks.Decision
	if d != nil && d.Spec.Decision != nil && d.Spec.Decision.Hash == rec.Decision {
		dec, _ = hostdisks.ReadDecision(d.Spec.Decision)
	}
	var kept *v1alpha1.DiskSurvey
	switch {
	case look == nil || look.Survey == nil:
	case dec == nil:
		why = "the decision about the disks was removed meanwhile"
	default:
		missing := hostdisks.Differences(dec.After(look.Survey))
		after.Result = v1alpha1.AfterwardsPassed
		if len(missing) > 0 {
			after.Result, after.Missing = v1alpha1.AfterwardsFailed, missing
		}
	}
	if look != nil && look.Survey != nil {
		if kept, err = hostdisks.Encode(look.Survey, now, cutBytes(s.id, maxDisksOperationID)); err != nil {
			kept = nil
		}
	}
	if after.Result == v1alpha1.AfterwardsNotLooked {
		// for a run after a restart, which finds status.afterwards only
		rec.AfterWhy = cutRunes(nonEmpty(why, "the look failed"), 256)
		if err := s.record(ctx, rec.String(), ""); err != nil {
			if errors.Is(err, errGaveUp) {
				return stepFailed(err)
			}
			logf.FromContext(ctx).Info("recording why nobody could look at the disks failed", "error", err.Error())
		}
	}
	news := r.keepAfterwards(ctx, s, rec, kept, after)
	if news != nil && kept != nil {
		news.summary = hostdisks.Summary(look.Survey, now)
	}
	return stepDone(run.installed(after, why, news, now))
}

// lookInSystem looks at the disks of the new system: as its administrator,
// to the host key the install pinned.
func (run *installRun) lookInSystem(ctx context.Context) *inspect.Look {
	cp := run.rec.Rescue
	return run.lookIn(ctx, cp.Address, cp.System.Admin, cp.HostKeys.System)
}

// lookIn looks at the disks in a system that an install wrote: as admin, on
// port 22, with the account's key only, to the host key that the installer
// recorded.
func (run *installRun) lookIn(ctx context.Context, address, admin, hostKey string) *inspect.Look {
	key := parseHostKey(hostKey)
	if key == nil {
		return &inspect.Look{Reason: "ump's checkpoint has no host key of the new system"}
	}
	c, err := install.Dial(ctx, install.Target{
		Address: net.JoinHostPort(address, "22"), User: admin, Signers: []ssh.Signer{run.signer},
		HostKeyCallback: func(_ string, _ net.Addr, shown ssh.PublicKey) error {
			if !sameKey(key, shown) {
				return errors.New("the server shows another host key than the new system had")
			}
			return nil
		},
		HostKeyAlgorithms: hostKeyAlgorithms(key.Type()),
		Dial:              run.s.r.Options.Dial,
	})
	if err != nil {
		return &inspect.Look{Reason: "the new system did not let " + admin + " in"}
	}
	defer c.Close()
	lookCtx, cancel := ctx, context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		lookCtx, cancel = context.WithDeadline(ctx, deadline.Add(-storeAllowance))
	}
	defer cancel()
	return inspect.LookAtDisks(lookCtx, c, umpdisks.Options{}, "")
}

// keepAfterwards keeps the look after the install in the host's
// MeshiHostDisks (status.survey where there is one, status.afterwards),
// takes status.written of this install away, and then the decision the
// install used. With Talos the look before the install goes: it is of a system
// that is gone, and no other look follows. It returns what the host's status is
// to say of the disks; nil where that could not be kept, which the log says: the
// install has succeeded all the same.
func (r *HostReconciler) keepAfterwards(ctx context.Context, s *stepRun, rec *installRecord, kept *v1alpha1.DiskSurvey, after *v1alpha1.DisksAfterwards) *diskNews {
	log := logf.FromContext(ctx)
	d, err := r.ensureDisks(ctx, s.host)
	if err != nil {
		log.Error(quiet(err), "keeping the look after the install failed")
		return nil
	}
	id := cutBytes(s.id, 64)
	err = patchStatus(ctx, s.disks(), d, func(d *v1alpha1.MeshiHostDisks) {
		if kept != nil || rec.isTalos() {
			d.Status.Survey, d.Status.LastCheck = kept.DeepCopy(), nil
		}
		d.Status.Afterwards = after.DeepCopy()
		if w := d.Status.Written; w != nil && w.OperationID == id {
			d.Status.Written = nil
		}
	})
	if errors.Is(err, errTaken) {
		return nil
	}
	if err != nil {
		log.Error(quiet(err), "keeping the look after the install failed")
		return nil
	}
	err = patchMeta(ctx, s.disks(), d, true, func(d *v1alpha1.MeshiHostDisks) {
		if dec := d.Spec.Decision; dec != nil && dec.Hash == rec.Decision && (dec.UsedBy == s.id || dec.UsedBy == "") {
			d.Spec.Decision = nil
		}
	})
	if err != nil && !errors.Is(err, errTaken) {
		log.Error(quiet(err), "removing the decision the install used failed")
	}
	news := &diskNews{disks: d}
	if rec.isTalos() {
		news.summary = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Reason: noTalosLook}
	}
	return news
}

// newSystem is what an install's record says of the system it installed.
type newSystem struct {
	// name is what the system says it is, admin who meshi logs in as,
	// imageVersion the version of the OS image, and hostKey the SHA256 of
	// the host key the installer recorded that a later login meets
	// (loginHostKey); "" where nothing recorded one.
	name, admin, imageVersion, hostKey string
	// keptRoot is the folder the old system's files are in; "" where the
	// decision did not keep them.
	keptRoot string
	// noSSH says that nobody can log in there: Talos.
	noSSH bool
}

// newSystem is the system the record says was installed, named os where
// it did not say its name.
func (rec *installRecord) newSystem(os string) newSystem {
	sys := newSystem{name: os, keptRoot: rec.KeptRoot, noSSH: rec.isTalos()}
	cp := rec.Rescue
	if cp == nil || cp.System == nil {
		return sys
	}
	sys.name, sys.admin = nonEmpty(cp.System.Name, os), cp.System.Admin
	if cp.Recorded != nil {
		if key := loginHostKey(cp.Recorded.HostKeys); key != nil {
			sys.hostKey = ssh.FingerprintSHA256(key)
		}
	}
	if cp.System.Facts != nil {
		sys.imageVersion = cp.System.Facts["image_version"]
	} else if cp.Recorded != nil {
		sys.imageVersion = cp.Recorded.Facts["image_version"]
	}
	return sys
}

// loginKeyOrder is the order in which a login of meshi's inspection takes
// a server's host keys: it leaves the algorithms to x/crypto's default,
// which asks for ECDSA, then RSA, then Ed25519.
var loginKeyOrder = []string{ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA, ssh.KeyAlgoED25519}

// loginHostKey is the host key of those an installer recorded that the
// new system shows to an inspection or an acquire: the one inspections
// pin. ump pins the first recorded, Ed25519, for its own logins, which ask
// for that type; an inspection would meet the ECDSA key and refuse it as
// another. nil where none can be read.
func loginHostKey(lines []string) ssh.PublicKey {
	rank := func(key ssh.PublicKey) int {
		if i := slices.Index(loginKeyOrder, key.Type()); i >= 0 {
			return i
		}
		return len(loginKeyOrder)
	}
	var best ssh.PublicKey
	for _, line := range lines {
		if key := parseHostKey(line); key != nil && (best == nil || rank(key) < rank(best)) {
			best = key
		}
	}
	return best
}

// markInstalled completes the install's entry in status.installs with the
// new system, Succeeded; gives inspections the new system's host key, or
// none for the next one to take on first use, and drops the one that the
// host's own login saw of the old system; and adds the history entry.
// An entry that ended already is left as it is, so that this happens once.
func markInstalled(h *v1alpha1.MeshiHost, id, by string, params map[string]string, sys newSystem, msg string, now time.Time) {
	i := slices.IndexFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool { return in.OperationID == cutBytes(id, 64) })
	if i >= 0 && h.Status.Installs[i].State != v1alpha1.InstallRunning {
		return
	}
	if i >= 0 {
		in := &h.Status.Installs[i]
		in.System, in.Admin, in.ImageVersion = cutRunes(sys.name, 256), cutBytes(sys.admin, 64), cutBytes(sys.imageVersion, 64)
		in.KeptRoot = sys.keptRoot
		in.State, in.FinishedAt, in.Message = v1alpha1.InstallSucceeded, ptrTime(now), cutRunes(msg, 1024)
	}
	if h.Status.Inspection == nil {
		h.Status.Inspection = &v1alpha1.InspectionStatus{}
	}
	h.Status.Inspection.HostKey, h.Status.Inspection.LoginHostKey = sys.hostKey, ""
	keyText := "host key taken on first use"
	switch {
	case sys.noSSH:
		keyText = "no SSH"
	case sys.hostKey != "":
		keyText = "host key " + sys.hostKey
	}
	entry := fmt.Sprintf("%s as %s, profile %s; %s", sys.name, params[v1alpha1.ParamHostname], profileRef(params), keyText)
	seedHistory(h)
	v1alpha1.AppendHistory(h, v1alpha1.HistoryEntry{
		Time: metav1.NewTime(now), Type: v1alpha1.HistoryInstalled, OperationID: cutBytes(id, maxHistoryOperation),
		By: truncate(by, maxHistoryBy), Message: truncate(entry, maxHistoryMessage),
	})
}

// installed is the outcome of an install that went through: the
// install's entry completed, the new system's host key, the history, and
// what the look afterwards found. The host is held until someone releases
// it, unless somebody removed the hold meanwhile; that of a cluster only where the
// claim ended (heldText).
func (run *installRun) installed(after *v1alpha1.DisksAfterwards, why string, news *diskNews, now time.Time) outcome {
	s := run.s
	params := s.params()
	sys, hostname := run.rec.newSystem(run.spec0()), params[v1alpha1.ParamHostname]
	held := heldText(s.host, s.op())
	msg := fmt.Sprintf("%s is installed as %s. %s", sys.name, hostname, held)
	switch {
	case run.rec.isTalos():
		if msg = run.rec.talosInstalled(sys.name, hostname); held != "" {
			msg += ". " + held
		}
	case after.Result == v1alpha1.AfterwardsFailed:
		msg = notAsBefore(after.Missing)
	case after.Result == v1alpha1.AfterwardsNotLooked:
		msg = fmt.Sprintf("%s is installed as %s, but nobody could look at its disks afterwards (%s). %s", sys.name, hostname, nonEmpty(why, "the look failed"), held)
	}
	if run.rec.Warned != "" {
		msg += ". Warning: " + run.rec.Warned
	}
	by := s.op().RequestedBy
	return outcome{message: msg, mutate: func(h *v1alpha1.MeshiHost) {
		markInstalled(h, s.id, by, params, sys, msg, now)
		switch {
		case news == nil:
		case news.summary != nil:
			news.apply(h, now)
		default:
			noteDisks(h, news.disks, now, nil)
		}
	}}
}

// notAsBefore says what the look after an install found missing: the places
// where nothing is mounted, each with what is there and unchanged, where
// that is all; else every one of ump's sentences.
func notAsBefore(missing []string) string {
	names, places := make([]string, 0, len(missing)), make([]string, 0, len(missing))
	for _, m := range missing {
		what := hostdisks.WhatChanged(m)
		names = append(names, what)
		if name, at, ok := strings.Cut(what, " is there and unchanged, but not mounted at "); ok {
			places = append(places, at+" is not mounted: "+name+" is there and unchanged")
		}
	}
	if len(places) < len(names) {
		return "Installed, but not mounted or not there: " + strings.Join(names, "; ")
	}
	return "Installed, but " + strings.Join(places, "; ")
}

// spec0 is the OS of the specification, for an install whose new system
// did not say its name.
func (run *installRun) spec0() string {
	if run.spec != nil {
		return run.spec.OS
	}
	return run.s.params()[v1alpha1.ParamProfile]
}

// oldSystemDisk names the disk the system the server ran before is on, as
// the look in ump's rescue system found it, of those the install did not
// write to (status.written, which stays until look-after): by its serial
// number, else its model; "" when that is not known.
func (r *HostReconciler) oldSystemDisk(ctx context.Context, h *v1alpha1.MeshiHost) string {
	d, err := r.hostDisks(ctx, h)
	if err != nil || d == nil {
		return ""
	}
	survey, ok := hostdisks.Decode(d.Status.Survey)
	if !ok {
		return ""
	}
	var written []umpdisks.DiskRef
	if d.Status.Written != nil {
		written = writtenOf(d.Status.Written).Disks
	}
	wrote := func(disk umpdisks.Disk) bool {
		return slices.ContainsFunc(written, func(w umpdisks.DiskRef) bool { return w.Size == disk.Size && sharesIdentity(w.IDs, disk.IDs) })
	}
	things := map[string]umpdisks.Thing{}
	for _, t := range survey.Things {
		things[t.Key] = t
	}
	disks := map[string]umpdisks.Disk{}
	for _, disk := range survey.Disks {
		disks[disk.Key] = disk
	}
	for _, sys := range survey.Systems {
		seen := map[string]bool{}
		queue := []string{sys.Root}
		for len(queue) > 0 {
			key := queue[0]
			queue = queue[1:]
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			if disk, ok := disks[key]; ok {
				if !wrote(disk) {
					return surveyDiskName(disk)
				}
				continue
			}
			queue = append(queue, things[key].On...)
		}
	}
	return ""
}

// surveyDiskName names a disk for a person: its serial number, else its model,
// else its kernel's name.
func surveyDiskName(d umpdisks.Disk) string {
	for _, id := range d.IDs {
		if strings.HasPrefix(id.Kind, "serial-") && id.Value != "" {
			return strings.ToUpper(id.Value)
		}
	}
	return nonEmpty(d.Model, d.Name)
}
