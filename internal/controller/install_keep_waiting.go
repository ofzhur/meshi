// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// This file holds how an install that keeps the data starts on a server that
// waits in the ISP's rescue system (docs/hosts.md, "Keeping the data"). Its old
// system shut down before it was moved there (status.waiting.clean), so that there
// is nothing to shut down: the disks are looked at there, and ump's rescue system
// is loaded from there, as for an install that erases (install_waiting.go). What
// differs is the way out where that does not go: nothing here restarts the
// server. Its own system may run again, with the data mounted; then the install
// goes the way of one for a server that runs, and shuts it down. In every other
// case it ends, and says what a person does.
//
// The jump into ump's rescue system ends the one that the server waits in without
// a shutdown. Somebody may have logged in there and mounted a volume, or may
// repair a file system. So meshi asks before whether the disks are in use for
// writing, and has that system's kernel refuse from then on what would write to
// them: ump's rescue system is downloaded for a minute or more before the jump.

// anewOwnRuns is why an install that was to start in the rescue system shuts
// the server down.
const anewOwnRuns = "its own system runs again"

// keepThereLimit is how long look may take in the rescue system that the server
// waits in: it asks whether the disks are in use there, before it looks at them.
const keepThereLimit = 3 * time.Minute

// keepLookLimit is look's limit where the install keeps the data and starts in
// that system; the table's for another.
func keepLookLimit(op *v1alpha1.OperationStatus) time.Duration {
	if rec, err := readInstallRecord(op.Checkpoint); err == nil && rec.keeps() && rec.startsThere() {
		return keepThereLimit
	}
	return 0
}

// lookThereToKeep is lookThere for an install that keeps the data. Where the
// server waits ready and its old system is known to have shut down before, the
// record gets the checkpoint from which ump's load-image goes on there. Where its
// own system runs again, look says so, and the install goes the way of one for a
// server that runs. Else the step ends with out: it looks again for thereSilent
// where that may pass, and then the install ends with nothing restarted. A server
// that answers nothing is asked for at the ISP once: that it is off, and why
// nobody knows what ran there before.
func (run *installRun) lookThereToKeep(ctx context.Context, p *rescueProvider, cp install.Checkpoint) (look *waitingLook, out stepOutcome, ok bool) {
	s, rec, r := run.s, run.rec, run.s.r
	rec.rescueRecord, rec.Anew = rescueRecord{}, ""
	switch {
	case rec.Stranger != "":
		return nil, stepFailed(strangerThere(s.host, rec.Stranger)), false
	case rec.Ended != "":
		return nil, stepFailed(&endMessage{text: rec.Ended}), false
	}
	look = r.lookWaiting(ctx, s.host, s.account)
	look.close()
	now := r.now()
	note := func(h *v1alpha1.MeshiHost) { look.apply(h, now) }
	after := s.host.DeepCopy()
	note(after)
	rec.saw(look, now)
	again := func(why string) (*waitingLook, stepOutcome, bool) {
		return nil, stepAgain(installLook).with(rec.String(), why), false
	}
	const minutes = thereSilent / time.Minute
	switch {
	case look.found == foundOther && look.why == ownRunsText:
		rec.Anew = anewOwnRuns
		logf.FromContext(ctx).Info("the install does not start in the rescue system that the server was left in", "why", rec.Anew)
		return look, stepOutcome{}, true
	case look.found == foundThere && v1alpha1.WaitingKeepWhy(after, rec.Earlier) == "" && v1alpha1.KeepsThere(after):
		for _, key := range after.Status.Waiting.OwnKeys {
			if !slices.Contains(rec.Keys, key) {
				rec.Keys = append(rec.Keys, key) // (its own system may run again later)
			}
		}
		rec.Port = v1alpha1.LoginPort(s.host, s.account)
		if err := run.beginThere(ctx, cp, after.Status.Waiting, note); err != nil {
			return nil, stepFailed(err), false
		}
		return nil, stepOutcome{}, true
	case look.closed && !rec.Closed.lasted(thereSilent):
		return again(fmt.Sprintf("the rescue system does not answer, and a system runs there that takes no SSH connection; meshi looks again for %d minutes", minutes))
	case look.closed || look.stranger():
		return nil, run.endsThere(ctx, look), false
	case look.found == foundSilent && !rec.Silent.lasted(thereSilent):
		return again(fmt.Sprintf("nothing answers in the rescue system that the server is in; meshi looks again for %d minutes", minutes))
	case look.found == foundNothing && !rec.Blind.lasted(thereSilent):
		return again("meshi could not look at the server in the rescue system (" + look.why + "); it looks again")
	}
	why, note := run.whyNotFromThere(ctx, p, look, after)
	return nil, run.endsHere(ctx, why, note), false
}

// whyNotFromThere says why an install that keeps the data ends in check on a server
// that was left in the rescue system, and what a person does then; after is the host
// as the look has it. note writes that.
func (run *installRun) whyNotFromThere(ctx context.Context, p *rescueProvider, look *waitingLook, after *v1alpha1.MeshiHost) (why string, note func(*v1alpha1.MeshiHost)) {
	const half = " The server is not to start from its disks: " + v1alpha1.ThenOffAndInstall
	s, earlier, now := run.s, run.rec.Earlier, run.s.r.now()
	note = func(h *v1alpha1.MeshiHost) { look.apply(h, now) }
	switch look.found {
	case foundThere:
		return "It is in the rescue system, and an install that keeps its data cannot start there: " + v1alpha1.WaitingKeepWhy(after, earlier), note
	case foundNothing:
		return "Meshi could not look at it in the rescue system that it is in: " + look.why, note
	case foundSilent:
		state, err := p.PowerState(ctx, ispclient.Machine(s.host))
		if err != nil {
			logf.FromContext(ctx).Info("the provider did not say whether a server that answers nothing is on", "error", oneLine(err.Error()))
		}
		if state == provider.PowerOff {
			look.isOff()
			if earlier {
				return "It is off, and the rescue system went with its power: install again", note
			}
			return "It is off: the rescue system went with its power, and nobody knows what ran there before. Where nothing did since it was moved there, install again: there is nothing to shut down on a server that is off. Else switch it on, so that it starts from its disks, then install", note
		}
		then := " Install again once the rescue system answers, or " + v1alpha1.ThenInstall
		if earlier {
			then = half
		}
		return fmt.Sprintf("Nothing has answered for %d minutes in the rescue system that it was in. Look at it at its provider.%s", thereSilent/time.Minute, then), func(h *v1alpha1.MeshiHost) {
			if w := h.Status.Waiting; look.of(w) && w.State == v1alpha1.WaitingReady {
				goesSilent(h, now) // (three looks of the loop take no longer)
			}
		}
	}
	switch why = "It does not wait ready any more: " + look.why; {
	case !v1alpha1.StillInRescue(after):
		return why, note
	case earlier:
		return why + "." + half, note
	}
	return why + ". Have it wait there again, then install; or " + v1alpha1.ThenInstall, note
}

// endsHere ends the install in check, with nothing restarted. That is recorded
// with what the host says from now on, so that a step which runs again ends as
// well: it would take the server for one that did not wait.
func (run *installRun) endsHere(ctx context.Context, why string, note func(*v1alpha1.MeshiHost)) stepOutcome {
	s, rec := run.s, run.rec
	rec.Ended = fmt.Sprintf("Nothing was written and %s was not restarted. %s", v1alpha1.Title(s.host), why)
	if err := s.recordWith(ctx, rec.String(), "", note); err != nil {
		return stepFailed(err)
	}
	return stepFailed(&endMessage{text: rec.Ended})
}

// lookToKeepThere is look for an install that keeps the data and starts in the
// rescue system that the server waits in: the disks have to be as decided, not in
// use there, and unmounted cleanly as far as the old system had them. Without a
// look nothing jumps. Where the server is not there any more, check decides again.
func (run *installRun) lookToKeepThere(ctx context.Context, use *diskUse) stepOutcome {
	s, rec, r := run.s, run.rec, run.s.r
	there := r.lookWaiting(ctx, s.host, s.account)
	defer there.close()
	if out, ends := run.cameUp(ctx, there); ends {
		return out
	}
	ends := func(format string, args ...any) error {
		return &endMessage{text: fmt.Sprintf("Nothing was written and %s was not restarted. ", v1alpha1.Title(s.host)) + fmt.Sprintf(format, args...)}
	}
	// (before the look, which starts arrays and volume groups and stops them again)
	used, err := run.diskUse(ctx, there, nil)
	switch {
	case errors.Is(err, install.ErrConnectionLost):
		return run.checkAgain("the connection to the rescue system that the server waits in ended")
	case err != nil:
		return stepFailed(useUnknown(s.host, err))
	}
	look := r.surveyInRescue(ctx, s.host, s.account, there.conn, false)
	switch {
	case look.Survey == nil && len(used.By) > 0:
		// (a mounted disk may be all that the look failed for: inspect.NotInMemory)
		return stepFailed(inUse(s.host, used.By))
	case look.Survey == nil:
		return stepFailed(ends("Its disks could not be looked at in the rescue system that it waits in: %s", look.Reason))
	}
	news := r.keepLook(ctx, s.disks(), s.host, s.id, look, "")
	now := r.now()
	unclean, others := hostdisks.NotUnmounted(use.decision, uuidsOf(used.Unclean))
	switch diffs := hostdisks.Differences(use.decision.Check(look.Survey, use.half)); {
	case len(diffs) > 0:
		err = notAsDecided(s.host, use, diffs)
	case len(used.By) > 0:
		err = inUse(s.host, used.By)
	case len(unclean) > 0:
		// (what the host says of its old system does not hold)
		switch held, err := s.write(ctx, r.patcher(), s.host, func(h *v1alpha1.MeshiHost) { notClean(h, there.at) }); {
		case err != nil:
			logf.FromContext(ctx).Info("writing that the old system did not shut down cleanly failed; meshi looks again", "error", err.Error())
			return stepAgain(installLook)
		case !held:
			return stepFailed(errTaken)
		}
		err = ends("Its old system did not unmount %s cleanly before it was moved to the rescue system: %s", nameList(unclean), v1alpha1.ThenInstall)
	}
	if err != nil {
		r.noteNews(ctx, s, news)
		return stepFailed(err)
	}
	if len(others) > 0 {
		// nothing mounted it as the old system went down, and the new one does not
		// either: starting the old one again would not change that
		rec.warn(fmt.Sprintf("%s was not unmounted cleanly, and stays as it is", nameList(others)))
	}
	rec.WaitSince = nil
	out := stepNext(v1alpha1.StepLoadImage).with(rec.String(), nonEmpty(rec.warning(), "the disks are as decided, and not in use; loading ump's rescue system from the one that the server waits in next"))
	out.mutate = func(h *v1alpha1.MeshiHost) { news.apply(h, now) }
	return out
}

// diskUse asks the rescue system that the server waits in, over the login of a
// look, whether the server's disks are in use for writing (inspect.LookAtDiskUse).
// With note it holds the disks too, right after note: nothing is read in between
// that may take long.
func (run *installRun) diskUse(ctx context.Context, there *waitingLook, note func() error) (*inspect.DisksUsed, error) {
	s := run.s
	if !there.letIn() {
		return nil, fmt.Errorf("%w: the rescue system that the server waits in did not let meshi in", install.ErrConnectionLost)
	}
	passwords, err := s.r.logins().Passwords(ctx, s.host, s.account)
	if err != nil {
		return nil, err
	}
	if note != nil {
		if err := note(); err != nil {
			return nil, err
		}
	}
	return inspect.LookAtDiskUse(ctx, there.conn, note != nil, passwords...)
}

// uuidsOf are the UUIDs of file systems, each with the device that it is on.
func uuidsOf(found []inspect.Unclean) map[string]string {
	out := map[string]string{}
	for _, u := range found {
		out[strings.ToLower(u.UUID)] = u.Device
	}
	return out
}

// notClean writes that the system on the server's disks did not shut down
// cleanly, where status.waiting still speaks of the rescue system of was.
func notClean(h *v1alpha1.MeshiHost, was *v1alpha1.HostWaiting) {
	if w := h.Status.Waiting; w != nil && was != nil && w.HostKey == was.HostKey && v1alpha1.StillInRescue(h) {
		w.Clean = new(false)
	}
}

// maxUsed is how many uses of the disks a message names.
const maxUsed = 3

// inUse is the end of an install whose server's disks are in use for writing in
// the rescue system that it waits in.
func inUse(h *v1alpha1.MeshiHost, by []inspect.DiskUse) error {
	var names []string
	seen := map[string]bool{}
	for _, use := range by {
		if !seen[use.Device] && len(names) < maxUsed { // (a disk is mounted at many places at times)
			names = append(names, use.String())
		}
		seen[use.Device] = true
	}
	what := strings.Join(names, "; ")
	if more := len(by) - len(names); more > 0 {
		what += fmt.Sprintf(" (and %d more)", more)
	}
	return &endMessage{text: fmt.Sprintf("Nothing was written and %s was not restarted. Its disks are in use in the rescue system that it waits in: %s. "+
		"Unmount or stop that there, or let it finish, then install again", v1alpha1.Title(h), what)}
}

// useUnknown is the end of an install where nobody can say whether the server's
// disks are in use.
func useUnknown(h *v1alpha1.MeshiHost, err error) error {
	return &endMessage{err: err, text: fmt.Sprintf("Nothing was written and %s was not restarted. Meshi could not tell whether its disks are in use in the rescue system that it waits in: %s",
		v1alpha1.Title(h), oneLine(err.Error()))}
}

// nameList names things in a sentence, the first few of many.
func nameList(names []string) string {
	if more := len(names) - maxUsed; more > 0 {
		names = append(slices.Clone(names[:maxUsed]), fmt.Sprintf("%d more", more))
	}
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return strings.Join(names, "")
}

// diskGuard is what holdDisks came to in a call of ump's load-image.
type diskGuard struct {
	// ended is why nothing went out; nil where the disks are held.
	ended error
}

// holdDisks has a call of ump's load-image, for an install that keeps the data
// and starts in the rescue system that the server waits in, make sure right
// before its entry script goes out that the server's disks are not in use for
// writing there, and has that system's kernel refuse from then on what would
// write to them (hold). It runs in ump's record of that, before meshi's own: a
// jump is recorded only once it may go out.
func (run *installRun) holdDisks(in *install.Installation) *diskGuard {
	guard, record := &diskGuard{}, in.Record
	in.Record = func(ctx context.Context, cp install.Checkpoint) error {
		if guard.ended = nil; cp.Step == install.StepLoadImage && cp.Started {
			if guard.ended = run.hold(ctx); guard.ended != nil {
				return guard.ended
			}
		}
		return record(ctx, cp)
	}
	return guard
}

// hold is holdDisks's command. It goes out right after a record of its own
// (noteHold): a process that was paused could make the disks of a server
// read-only that waits on, after another one ended the install.
func (run *installRun) hold(ctx context.Context) error {
	there := run.s.r.lookWaiting(ctx, run.s.host, run.s.account)
	defer there.close()
	var noted error
	used, err := run.diskUse(ctx, there, func() error {
		noted = run.noteHold(ctx)
		return noted
	})
	switch {
	case noted != nil, errors.Is(err, install.ErrConnectionLost):
		return err
	case err != nil:
		return useUnknown(run.s.host, err)
	case len(used.By) > 0:
		return inUse(run.s.host, used.By)
	}
	return nil
}

// noteHold records, before the disks of a server may be held, that they may be:
// the cleanup has to take that back where the server waits on. Where the record
// says so already, this changes nothing there, and sees all the same whether this
// process still has the install.
func (run *installRun) noteHold(ctx context.Context) error {
	progress := ""
	if !run.rec.Held {
		run.rec.Held, progress = true, "looking whether the disks are in use in the rescue system that the server waits in"
	}
	return run.s.record(ctx, run.rec.String(), progress)
}

// releaseDisks takes back what holdDisks did, on a server that waits on. Where
// that system does not answer now, its disks stay read-only there, which harms
// nothing on them: it ends with that system. An error says that the command did not
// go out, as another process has the install (errTaken), or as nobody could tell:
// that one may hold the disks for a jump of its own.
func (s *stepRun) releaseDisks(ctx context.Context) error {
	_, err := s.releaseOn(ctx, s.host)
	return err
}

// releaseOn is releaseDisks where h says how the server waited, and says whether its
// disks can be written to again.
func (s *stepRun) releaseOn(ctx context.Context, h *v1alpha1.MeshiHost) (bool, error) {
	there := s.r.lookWaiting(ctx, h, s.account)
	defer there.close()
	err := errOtherKey
	if there.letIn() {
		if err := s.still(ctx); err != nil {
			return false, err
		}
		err = inspect.ReleaseDisks(ctx, there.conn)
	}
	if err != nil {
		logf.FromContext(ctx).Info("the disks stay read-only in the rescue system that the server waits in", "error", oneLine(err.Error()))
	}
	return err == nil, nil
}

// maxWarned is how long the warnings are that an install keeps for its message.
const maxWarned = 512

// warn keeps a warning for the end of an install that keeps the data: a person
// has to read it, however the install ends.
func (rec *installRecord) warn(text string) {
	if text = oneLine(text); strings.Contains(rec.Warned, text) {
		return
	}
	if rec.Warned != "" {
		text = rec.Warned + "; " + text
	}
	rec.Warned = cutRunes(text, maxWarned)
}

// warning is what warn kept, as a progress line says it; "" for nothing.
func (rec *installRecord) warning() string {
	if rec.Warned == "" {
		return ""
	}
	return "warning: " + rec.Warned
}

// notCleanly is what ump's installer says of an old root in its plan's warnings
// whose journal holds what the look at the disks does not show. ump's look says
// nothing of that, and its library passes such a plan.
const notCleanly = " was not unmounted cleanly"

// notePlan keeps from the installer's plan that the old root was not unmounted
// cleanly. Where the server waited, the host said otherwise, and says from the
// record at the end how it is. So it is recorded before the comparison is kept:
// once that says that the disks changed, no step looks at a plan again.
func (run *installRun) notePlan(ctx context.Context, plan []byte) {
	rec := run.rec
	var says struct {
		Warnings []string `json:"warnings"`
	}
	if json.Unmarshal(plan, &says) != nil {
		return
	}
	known := rec.Unclean
	for _, warning := range says.Warnings {
		if strings.Contains(warning, notCleanly) {
			rec.Unclean = true
			rec.warn(warning)
		}
	}
	if known || !rec.Unclean || rec.Waited == nil {
		return
	}
	rec.Waited = rec.Waited.DeepCopy()
	rec.Waited.Clean = new(false)
	// (also where somebody cancels the install right now, as in keepDown)
	s, written := run.s, run.s.host.DeepCopy()
	held, err := s.write(ctx, s.r.patcher(), written, func(h *v1alpha1.MeshiHost) { h.Status.LastOperation.Checkpoint = rec.String() })
	switch {
	case err != nil:
		logf.FromContext(ctx).Info("recording that the old system did not shut down cleanly failed", "error", err.Error())
	case held:
		s.host = written
	}
}

// uncleanInPlan ends, before anything is written, an install that started in the
// rescue system that the server waited in, where the installer found that the old
// root was not unmounted cleanly: the old system did not shut down as the host
// said, so that it has to run once more. nil for any other: an install that shut
// the old system down itself, or found the server off, goes on, and its message
// says it.
func (run *installRun) uncleanInPlan() error {
	s, rec := run.s, run.rec
	if !rec.Unclean || rec.Waited == nil {
		return nil
	}
	return &endMessage{text: fmt.Sprintf("Nothing was written. %s. Its %s", unwrittenEnd(s.host, rec), rec.uncleanText())}
}

// notShutCleanly begins what is said of an old system that did not shut down as
// the host said (uncleanText), up to why.
const notShutCleanly = "old system did not shut down cleanly before it was moved to the rescue system"

// uncleanText says why the old system has to run once more, and what a person does.
func (rec *installRecord) uncleanText() string {
	return fmt.Sprintf("%s (%s): %s", notShutCleanly, rec.Warned, v1alpha1.ThenInstall)
}

// asItWas is what the message of an install that keeps the data adds where it
// left the server in ump's rescue system and wrote nothing, and mayHaveRun where the
// rescue system there may be another one (rescueRecord.leftInOwn).
const (
	asItWas    = "its old system and its data are as they were: start it from its disks, or have it wait in the rescue system again"
	mayHaveRun = "nobody saw whether that is ump's, or whether its old system ran before it: " + v1alpha1.ThenInstall
)

// asItWasNote is one of them; or, where the installer found that the old system did
// not shut down cleanly, that: the install may have ended for another reason, and
// the host says it from now on. said is the message so far; "" where that says it
// itself (uncleanInPlan).
func (rec *installRecord) asItWasNote(said string) string {
	switch {
	case !rec.neverRan():
		return mayHaveRun
	case rec.Unclean && !strings.Contains(said, notShutCleanly):
		return "nothing was written; its " + rec.uncleanText()
	case rec.Waited.Clean == nil || !*rec.Waited.Clean:
		return ""
	}
	return asItWas
}

// startsNow says whether the server was to leave the rescue system for the system
// on its disks a moment ago, as status.waiting has it: somebody started or reset it,
// or the end of an operation did. That system may not answer yet.
func startsNow(h *v1alpha1.MeshiHost, now time.Time) bool {
	w := h.Status.Waiting
	if w == nil || w.State != v1alpha1.WaitingNotThere || passed(&w.Since, backLimit, now) {
		return false
	}
	power, _ := askedFor(h, w)
	return w.Runs == v1alpha1.WaitingRunsLeaving || w.Runs == "" && power == v1alpha1.ActionPowerOn
}

// stillStarts is the progress of an install that waits for such a server.
func stillStarts(h *v1alpha1.MeshiHost, why string) string {
	return fmt.Sprintf("%s, and the server was to start from its disks a moment ago (%s); meshi looks again until %d minutes after that", why, h.Status.Waiting.Message, backLimit/time.Minute)
}

// notAsDecided is the end of an install whose server's disks are not as decided,
// before anything restarted it.
func notAsDecided(h *v1alpha1.MeshiHost, use *diskUse, diffs []string) error {
	return &endMessage{text: fmt.Sprintf("Nothing was written and %s was not restarted. Since %s decided: %s",
		v1alpha1.Title(h), v1alpha1.PersonText(use.kept.By), changedText(diffs))}
}
