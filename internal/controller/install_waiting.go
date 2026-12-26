// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds how an install that erases starts on a server that waits
// ready in the ISP's rescue system (docs/hosts.md, "A server that waits in the
// rescue system"), and what one that keeps the data shares with it
// (install_keep_waiting.go): it goes on in the system that is there. Nothing is armed and
// nothing restarts the server, and the ISP is not asked: the first thing that
// takes the server out of that system is its jump into ump's, which
// rescueRecord.ResetAt stands for here. check decides whether the server is
// there, by a login to the pinned host key. Where it is not any more, the
// install arms the rescue system and resets the server, as on any other, but not
// where a system runs that nobody knows: the person asked for an install on a
// server that waits, and somebody else may use this one. One may come up at any
// time, so that each step before the reset looks for it.

const (
	// thereSilent is how long nothing may answer in the rescue system that a
	// server waits in before it is restarted into a fresh one, and how long meshi
	// tries to look at it where it cannot from here.
	thereSilent = 2 * time.Minute
	// closedGap is the silence that ends a stretch of refused connections: a
	// server that restarts refuses them as it goes down and as it comes up.
	closedGap = 30 * time.Second
	// maxReturns is how often a step that did not find the server in that rescue
	// system any more may have check look again.
	maxReturns = 3
)

// startsThere says whether the way through the rescue system began in the one
// that the server waited in: ump's checkpoint holds that one's host key as the
// rescue system's. One that a reset started has another.
func (rec *rescueRecord) startsThere() bool {
	return rec.Waited != nil && rec.Rescue != nil && rec.Rescue.HostKeys.Rescue != "" && rec.Rescue.HostKeys.Rescue == rec.Waited.HostKey
}

// jumped says whether the server may have left the rescue system that the
// install started in, for ump's.
func (rec *rescueRecord) jumped() bool { return rec.startsThere() && rec.ResetAt != nil }

// noteJump keeps ResetAt in step with ump's checkpoint for an install that
// started in the rescue system that the server waited in: when the jump into
// ump's was recorded, right before it could go out. undone says that ump's
// load-image saw that nothing jumped. Once a jump may have gone out, nothing
// else takes that back, also not the end of a wait after which the old system
// still answers: the server is not looked for there again, nor reset.
func (rec *installRecord) noteJump(now time.Time, undone bool) {
	switch {
	case !rec.startsThere():
	case rec.imageMayRun():
		if rec.ResetAt == nil {
			rec.ResetAt = ptrTime(now)
		}
	case undone:
		rec.ResetAt = nil
	}
}

// notLoaded says whether an error of ump's load-image is one of its entry
// script, which ended without a jump.
func notLoaded(err error) bool {
	return errors.Is(err, install.ErrFetch) || errors.Is(err, install.ErrNoMemory) || errors.Is(err, install.ErrFailed)
}

// leftSince is from when on the cleanup of an operation waits for the server to
// show which system it runs: from the reset, or the request to shut down; and
// where an install jumped, from the cleanup's start, as the record before the jump
// is as old as the download of ump's rescue system took.
func (t *rescueTrip) leftSince() *metav1.Time {
	since := t.rec.touchedAt()
	if op := t.s.op(); t.rec.jumped() && op != nil && op.Cleanup != nil && op.Cleanup.StartedAt != nil && since.Before(op.Cleanup.StartedAt) {
		since = op.Cleanup.StartedAt
	}
	return since
}

// lookThere looks whether a server that was left in the rescue system still
// waits there, ready, for an install that erases. Where it does, the record
// gets the checkpoint from which ump's load-image goes on in that system (cp is
// that of a way through the ISP), and look is nil. Else look is what was found,
// and the install goes the way through the ISP. ok false: the step ends with
// out: it looks again, or a system runs there that nobody knows.
func (run *installRun) lookThere(ctx context.Context, cp install.Checkpoint) (look *waitingLook, out stepOutcome, ok bool) {
	s, rec, r := run.s, run.rec, run.s.r
	// (a step after this one may have come back, and this one runs again)
	rec.rescueRecord, rec.Anew = rescueRecord{}, ""
	if rec.Stranger != "" {
		return nil, stepFailed(strangerThere(s.host, rec.Stranger)), false
	}
	h := s.host
	waits, still := v1alpha1.WaitsInRescue(h), v1alpha1.StillInRescue(h)
	look = r.lookWaiting(ctx, h, s.account)
	look.close()
	now := r.now()
	note := func(h *v1alpha1.MeshiHost) { look.apply(h, now) }
	after := h.DeepCopy()
	note(after)
	w := after.Status.Waiting

	rec.saw(look, now)
	switch {
	case look.found == foundThere && w.State == v1alpha1.WaitingReady:
		if err := run.beginThere(ctx, cp, w, note); err != nil {
			return nil, stepFailed(err), false
		}
		return nil, stepOutcome{}, true
	case still && look.closed && !rec.Closed.lasted(thereSilent):
		return nil, stepAgain(installLook).with(rec.String(), fmt.Sprintf(
			"the rescue system does not answer, and a system runs there that takes no SSH connection; meshi looks again for %d minutes", thereSilent/time.Minute)), false
	case still && (look.closed || look.stranger()):
		return nil, run.endsThere(ctx, look), false
	case waits && look.found == foundSilent && !rec.Silent.lasted(thereSilent):
		return nil, stepAgain(installLook).with(rec.String(), fmt.Sprintf(
			"nothing answers in the rescue system that the server waits in; meshi looks again for %d minutes", thereSilent/time.Minute)), false
	case waits && look.found == foundNothing && !rec.Blind.lasted(thereSilent):
		return nil, stepAgain(installLook).with(rec.String(), "meshi could not look at the server in the rescue system ("+look.why+"); it looks again"), false
	case waits && look.found == foundNothing:
		return nil, stepFailed(fmt.Errorf("meshi could not look at the server in the rescue system that it waits in: %s; the server was not restarted", look.why)), false
	}
	if rec.Anew = anewText(look, w, waits, still); rec.Anew != "" {
		logf.FromContext(ctx).Info("the install does not start in the rescue system that the server was left in", "why", rec.Anew)
	}
	return look, stepOutcome{}, true
}

// beginThere records that the install goes on in the rescue system that the
// server waits in, as w says, with the checkpoint from which ump's load-image
// does; note is what the look at it found.
func (run *installRun) beginThere(ctx context.Context, cp install.Checkpoint, w *v1alpha1.HostWaiting, note func(*v1alpha1.MeshiHost)) error {
	rec := run.rec
	cp.Step, cp.User, cp.Address = install.StepLoadImage, "root", w.Address
	cp.HostKeys.Rescue, cp.Rescue = w.HostKey, &install.Rescue{}
	rec.Rescue, rec.Waited, rec.Power, rec.Asked = &cp, w, v1alpha1.PowerOn, true
	return run.s.recordWith(ctx, rec.String(), "", note)
}

// saw keeps how long check has found nothing that answers there, a system that
// takes no SSH connection, or no way to look at the server. A system that starts
// takes none for a moment, and a server that is silent for longer than
// closedGap after one starts another.
func (rec *installRecord) saw(look *waitingLook, now time.Time) {
	rec.Silent = rec.Silent.next(look.found == foundSilent && !look.closed, now)
	rec.Blind = rec.Blind.next(look.found == foundNothing, now)
	switch {
	case look.closed:
		rec.Closed = rec.Closed.next(true, now)
	case look.found != foundSilent && look.found != foundNothing, rec.Silent.lasted(closedGap):
		rec.Closed = nil
	}
}

// stranger says whether a system showed its host key that nobody knows.
func (l *waitingLook) stranger() bool {
	return l.found == foundUnasked || l.found == foundOther && l.why == strangerText
}

// endsThere ends the install on a server that runs a system which nobody knows:
// it is not restarted. That is recorded with what the host says from now on, so
// that a step which runs again ends as well: it would take the server for one
// that did not wait.
func (run *installRun) endsThere(ctx context.Context, look *waitingLook) stepOutcome {
	s, rec, now := run.s, run.rec, run.s.r.now()
	if look.closed {
		look.found, look.why = foundUnasked, closedText
	}
	rec.Stranger = look.why
	if err := s.recordWith(ctx, rec.String(), "", func(h *v1alpha1.MeshiHost) { look.apply(h, now) }); err != nil {
		return stepFailed(err)
	}
	return stepFailed(strangerThere(s.host, rec.Stranger))
}

// strangerThere is why an install ends on a server that was left in the rescue
// system, and runs a system there now that nobody knows.
func strangerThere(h *v1alpha1.MeshiHost, why string) error {
	is := "It is not in the rescue system any more"
	if why == closedText {
		is = "The rescue system does not answer"
	}
	why, _ = strings.CutSuffix(why, lookAtIt)
	return &endMessage{text: fmt.Sprintf("Nothing was written and %s was not restarted. %s: %s. Look at it, then install again", v1alpha1.Title(h), is, why)}
}

// anewText is why an install restarts a server into a fresh rescue system that
// was in one, or may have been, as the look found; "" for a server that the host
// says left it. w is what the host says since the look.
func anewText(look *waitingLook, w *v1alpha1.HostWaiting, waits, still bool) string {
	switch {
	case look.found == foundSilent && waits:
		return fmt.Sprintf("nothing has answered for %d minutes in the rescue system that the server waited in", thereSilent/time.Minute)
	case look.found == foundOther && still:
		return "the server is not in the rescue system any more (" + look.why + ")"
	case look.found == foundLocked, look.found == foundKeyless:
		return "the server does not wait ready any more (" + look.why + ")"
	case look.found == foundThere && !w.MadeReady():
		return "nobody made the rescue system ready that the server is in, and it may take passwords"
	case look.found == foundThere:
		return "somebody asked for a restart of the server a moment ago"
	}
	return ""
}

// says is a progress line, before which stands why the server does not go on in
// the rescue system that it was in, up to the restart.
func (rec *installRecord) says(progress string) string {
	if rec.Anew == "" {
		return progress
	}
	why := rec.Anew + ": meshi restarts it into a fresh one"
	if rec.keeps() {
		why = rec.Anew + ": meshi shuts it down first, as on any server that runs"
	}
	if progress == "" {
		return why
	}
	return why + "; " + progress
}

// goesBack says whether look has to give the server back to check: an install
// that starts in the rescue system that the server waits in did not find it
// there, or one that was to restart it found that it is there again.
func (rec *installRecord) goesBack(look *waitingLook, h *v1alpha1.MeshiHost, now time.Time) bool {
	if rec.startsThere() {
		return look.found != foundThere
	}
	after := h.DeepCopy()
	look.apply(after, now)
	return look.found == foundThere && after.Status.Waiting.State == v1alpha1.WaitingReady
}

// cameUp says whether a look between check and the reset ends the step, with
// out, as the server does something else by now. check decides again where it
// answers in the rescue system that it waits in, where an install that starts
// there does not find it, and where a system runs that takes no SSH connection,
// or none yet. One that shows a host key which nobody knows ends the install.
// Once the provider may have armed the rescue system, check cannot decide again,
// as only the cleanup disarms it: a system that takes no connection ends the
// install then too.
func (run *installRun) cameUp(ctx context.Context, look *waitingLook) (out stepOutcome, ends bool) {
	s, rec := run.s, run.rec
	asked := rec.Rescue.Phase != ""
	switch {
	case !asked && rec.goesBack(look, s.host, s.r.now()):
		why := "the server answers in the rescue system that it waits in"
		if look.found != foundThere {
			why = "the rescue system that the server waits in did not let meshi in"
		}
		return run.checkAgain(why), true
	case !v1alpha1.StillInRescue(s.host):
	case look.closed && !asked:
		return run.checkAgain("a system runs on the server that takes no SSH connection"), true
	case look.closed, look.stranger():
		return run.endsThere(ctx, look), true
	}
	return stepOutcome{}, false
}

// beforeArm looks once more at a server that is still in a rescue system as far
// as the host says, right before the provider is asked to arm a fresh one, and
// again before the reset where meshi stopped in between. Where the server's own system
// runs by then, the decision of the account's rule for new servers does not hold any
// more (hostdisks.Elsewhere).
func (run *installRun) beforeArm(ctx context.Context) (out stepOutcome, ends bool) {
	if run.rec.Waited == nil || run.rec.ResetAt != nil || !v1alpha1.StillInRescue(run.s.host) {
		return stepOutcome{}, false
	}
	look := run.s.r.lookWaiting(ctx, run.s.host, run.s.account)
	look.close()
	if run.rec.Rule && look.found == foundOther && !look.stranger() {
		now := run.s.r.now()
		if err := run.s.recordWith(ctx, run.rec.String(), "", func(h *v1alpha1.MeshiHost) { look.apply(h, now) }); err != nil {
			return stepFailed(err), true
		}
		return stepFailed(errors.New(v1alpha1.RuleElsewhereText(run.s.host))), true
	}
	return run.cameUp(ctx, look)
}

// checkAgain has check look again where the server is, before anything took it
// out of the rescue system. A server that is there for one look and not for the
// next ends the install: it waits on.
func (run *installRun) checkAgain(why string) stepOutcome {
	rec := run.rec
	if rec.Returns++; rec.Returns > maxReturns {
		return stepFailed(fmt.Errorf("the rescue system that the server waits in answers one time and not the next (%s); nothing was written", why))
	}
	rec.rescueRecord, rec.Anew, rec.Drops, rec.WaitSince = rescueRecord{}, "", 0, nil
	rec.Silent, rec.Closed, rec.Blind = nil, nil, nil // (the server did something else meanwhile)
	return stepNext(v1alpha1.StepCheck).with(rec.String(), why+"; meshi checks where it is")
}

// loadThere is load-image in the rescue system that the server waited in. Where
// it does not get in there, and nothing can have jumped, check decides again: the
// server may have restarted since. Once a jump may have gone out it never does:
// what runs then may be ump's rescue system.
func (run *installRun) loadThere(ctx context.Context) stepOutcome {
	out := run.call(ctx, v1alpha1.StepLoadImage, install.LoadImage)
	if out.next != "" || run.rec.jumped() || run.rec.Rescue.Started || ctx.Err() != nil || errors.Is(out.err, errGaveUp) {
		return out
	}
	reached := run.trip.at == sightOpen
	if run.rec.Held {
		// (where nobody could tell, the next hold follows, or the cleanup)
		if err := run.s.releaseDisks(ctx); errors.Is(err, errTaken) {
			return stepFailed(err)
		}
	}
	look := run.s.r.lookWaiting(ctx, run.s.host, run.s.account)
	look.close()
	if look.found == foundThere && reached {
		return out
	}
	return run.checkAgain("the rescue system that the server waits in did not let meshi in")
}
