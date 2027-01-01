// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds the steps of give-back (docs/design.md, "Giving a claimed host
// back"). A try goes one of three ways. Where a record says what the cluster took and
// the order is to erase, the server starts into the ISP's rescue system, its disks are
// compared with what the cluster left, and erased there; then it waits in that system,
// as after an acquire-rescue, whose steps do that. Where the disks are to be kept, or
// nobody knows any more which ones the cluster took, the server is switched off. Where
// nothing was written, neither happens. The last step ends the claim (give_back.go).
//
// The erase itself runs in the rescue system, for hours perhaps: a step starts it, and
// then asks how far it is, once a minute.

const (
	// buttonTakes is how long the server's system has to shut down after its power
	// button was pressed, before it is switched off hard; and offTakes how long
	// meshi waits after that for the ISP to say that the server is off.
	buttonTakes = 15 * time.Minute
	offTakes    = 5 * time.Minute
	// offLook is how often meshi asks whether the server is off after it was asked
	// to go off hard, and slowOffLook how often else, and of an ISP that counts the
	// requests.
	offLook     = 15 * time.Second
	slowOffLook = time.Minute
	// eraseLook is how often meshi asks how far the erase is, once nothing starts
	// from the disks any more. Before that it asks as often as any step looks at a
	// server (rescueLook).
	eraseLook = time.Minute
	// eraseSilent is how long the server may answer nothing before nothing starts
	// from its disks any more, and eraseGone how long after that: the erase goes on
	// in the server without meshi.
	eraseSilent = 5 * time.Minute
	eraseGone   = 15 * time.Minute
	// stopTakes is how long meshi tries to end an erase before it has the server
	// switched off, and disarmTakes how long it tries to disarm the rescue system
	// before the claim ends all the same.
	stopTakes   = 2 * time.Minute
	disarmTakes = 5 * time.Minute
)

// giveBackCode is give-back's code. enter-rescue and switch-off resume from their own
// records; any other step may run again: what it writes it writes once more, and ump's
// library knows how far its erase is.
var giveBackCode = actionCode{
	steps: map[string]stepCode{
		v1alpha1.StepCheck:       {resume: resumeRepeat, run: giveBackCheck},
		v1alpha1.StepEnterRescue: {resume: resumeOwn, run: giveBackEnter},
		v1alpha1.StepCompare:     {resume: resumeRepeat, run: giveBackCompare},
		v1alpha1.StepUnbootable:  {resume: resumeRepeat, run: giveBackErase},
		v1alpha1.StepErase:       {resume: resumeRepeat, run: giveBackErase},
		v1alpha1.StepCollect:     {resume: resumeRepeat, run: giveBackCollect},
		v1alpha1.StepLeaveRescue: {resume: resumeRepeat, run: giveBackLeave},
		v1alpha1.StepStay:        {resume: resumeRepeat, run: giveBackStay},
		v1alpha1.StepSwitchOff:   {resume: resumeOwn, run: giveBackOff},
		v1alpha1.StepEnd:         {resume: resumeRepeat, run: giveBackEnd},
	},
	cleanupSteps: map[string]stepCode{
		v1alpha1.StepSwitchOff: {
			resume: resumeOwn, run: giveBackStop,
			leaves: "the cluster's system may still run on the server, or an erase of its disks",
		},
		v1alpha1.StepLeaveRescue: {
			resume: resumeRepeat, run: giveBackLeave,
			leaves: "the rescue system may still be armed, and the server may still run it",
		},
	},
	cleanup: func(op *v1alpha1.OperationStatus) []string {
		cp, err := readRescueAcquisition(op.Checkpoint)
		if err != nil {
			// steps that cannot read it either say so
			return []string{v1alpha1.StepSwitchOff, v1alpha1.StepLeaveRescue}
		}
		g := cp.Give
		if g == nil || g.Others {
			return nil
		}
		var steps []string
		if g.Way == wayErase && (g.End == nil || g.End.Erased) {
			steps = append(steps, v1alpha1.StepSwitchOff)
		}
		if len(cp.rescueRecord.cleanup()) > 0 {
			steps = append(steps, v1alpha1.StepLeaveRescue)
		}
		return steps
	},
	ends: &actionEnds{
		note: func(op *v1alpha1.OperationStatus) string {
			cp, err := readRescueAcquisition(op.Checkpoint)
			if err != nil {
				return ""
			}
			return cp.gaveBackNote()
		},
		record: func(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
			cp, err := readRescueAcquisition(op.Checkpoint)
			if err != nil || cp.Give == nil {
				giveBackEnded(h, op, "", now)
				return
			}
			cp.gaveBackWaiting(h, op, now)
			giveBackEnded(h, op, cp.gaveBackNote(), now)
		},
		systemGone: func(op *v1alpha1.OperationStatus) bool {
			cp, err := readRescueAcquisition(op.Checkpoint)
			return err == nil && cp.Give != nil && (cp.Give.Cut || cp.Give.End != nil && cp.Give.End.Erased)
		},
		audit: func(op *v1alpha1.OperationStatus) map[string]string {
			if cp, err := readRescueAcquisition(op.Checkpoint); err == nil && cp.Give != nil {
				return map[string]string{"consumer": consumerText(cp.Give.Consumer), "way": string(cp.Give.Way)}
			}
			return nil
		},
	},
}

// giveBackRecord is the part of a give-back in its checkpoint, beside that of the way
// through the rescue system. It holds no secret.
type giveBackRecord struct {
	// Consumer has the claim, By is the name under which it asked for installs, and
	// Way what this try does.
	Consumer v1alpha1.HostConsumer `json:"consumer"`
	By       string                `json:"by,omitempty"`
	Way      giveBackWay           `json:"way"`
	// Others says that a system may run on the server that lets meshi in and is not
	// the cluster's: nobody has asked it yet, or what it said is not known.
	// Whatever happens, the server is left as it is.
	Others bool `json:"others,omitempty"`
	// Disks are the record's disks as compare found them, and Compared that they
	// hold what the cluster left.
	Disks    giveBackDisks `json:"disks,omitempty"`
	Compared bool          `json:"compared,omitempty"`
	// Began says that an erase may run in the server, and Cut that ump said that no
	// system starts from the disks which it erases.
	Began bool `json:"began,omitempty"`
	Cut   bool `json:"cut,omitempty"`
	// Quiet is since when ump could not be asked how far the erase is, or have it
	// ended.
	Quiet *stretch `json:"quiet,omitempty"`
	// Off is the record of the switch-off, and Restarted says that the ISP restarted
	// the server as its rescue system was disarmed.
	Off       *giveBackSwitch `json:"off,omitempty"`
	Restarted bool            `json:"restarted,omitempty"`
	// End is how the claim is to end, once that is known; Note is what else a person
	// must know.
	End  *giveBackEnding `json:"end,omitempty"`
	Note string          `json:"note,omitempty"`
}

// giveBackSwitch is the record of a switch-off.
type giveBackSwitch struct {
	// AskedAt is when the power button was pressed, and NoButton says that the ISP
	// refused to.
	AskedAt  *metav1.Time `json:"askedAt,omitempty"`
	NoButton bool         `json:"noButton,omitempty"`
	// HardFrom is when the server was first to be switched off hard, SentAt when that
	// was last sent, and Taken that the ISP took it.
	HardFrom *metav1.Time `json:"hardFrom,omitempty"`
	SentAt   *metav1.Time `json:"sentAt,omitempty"`
	Taken    bool         `json:"taken,omitempty"`
	// Failed is what the ISP said last in place of an answer.
	Failed string `json:"failed,omitempty"`
	// Off says that the ISP says that the server is off.
	Off bool `json:"off,omitempty"`
}

// giveBackEnding is how a claim is to end.
type giveBackEnding struct {
	// Erased says that the disks were erased, and GaveUp that a person gave up.
	Erased bool `json:"erased,omitempty"`
	GaveUp bool `json:"gaveUp,omitempty"`
	// Why has the host held, with this in the note; "" where nothing is to be said of
	// its disks. Says is what became of them.
	Why  string `json:"why,omitempty"`
	Says string `json:"says,omitempty"`
	// Hold is the whole note, once Ready: with what whoever ordered the give-back
	// wants to have there.
	Hold  string `json:"hold,omitempty"`
	Ready bool   `json:"ready,omitempty"`
}

// stopped says whether nothing of the cluster runs on the server, or starts there by
// itself: this try saw its disks erased so far.
func (g *giveBackRecord) stopped() bool { return g.Cut && g.Disks.stops() }

// erased is the end after an erase.
func (g *giveBackRecord) erased() {
	g.Began = false
	g.End = &giveBackEnding{Erased: true, Says: "its disks were erased, and read back empty"}
	if left := g.Disks.remains(); left != "" {
		g.End.Says = "the disks that are there were erased, and read back empty; " + left
		g.End.Why = left + ": may hold the secrets of " + consumerText(g.Consumer)
	}
	g.Disks.over()
}

// spared is the end where nothing was erased, for this reason.
func (g *giveBackRecord) spared(why string) {
	g.End = &giveBackEnding{Why: why + ": nothing was erased", Says: why + ": nothing was erased"}
}

// giveBackRun is a run of a step of a give-back.
type giveBackRun struct {
	s    *stepRun
	cp   *rescueAcquisition
	g    *giveBackRecord
	trip *rescueTrip
}

// resumeGiveBack reads the checkpoint of a step after check.
func resumeGiveBack(s *stepRun) (*giveBackRun, error) {
	cp, err := readRescueAcquisition(s.checkpoint())
	if err != nil {
		return nil, err
	}
	if cp.Give == nil {
		return nil, errors.New("the operation's checkpoint does not say how far it went")
	}
	return newGiveBackRun(s, cp), nil
}

// newGiveBackRun is a run of a step with the record cp. Each record before a side effect,
// and each line between the two, asks whether the order that this try goes by is there
// still: from the moment that somebody took the claim away, or another machine has the
// host, nothing more is done to the server.
func newGiveBackRun(s *stepRun, cp *rescueAcquisition) *giveBackRun {
	r := &giveBackRun{s: s, cp: cp, g: cp.Give, trip: cp.trip(s)}
	s.strict = true
	s.guard = func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount) error {
		if !orderedFor(h, r.g.Consumer) {
			return errOrderGone
		}
		return nil
	}
	return r
}

// orderedFor says whether a host is to be given back by this object.
func orderedFor(h *v1alpha1.MeshiHost, consumer v1alpha1.HostConsumer) bool {
	return v1alpha1.GivingBack(h) && v1alpha1.ConsumerOf(h).Same(consumer)
}

// ordered says whether the order that this try goes by is there still.
func (r *giveBackRun) ordered() bool { return orderedFor(r.s.host, r.g.Consumer) }

// turns says whether a step on the way to an erase does not run any more, and what
// comes then: the order is gone, or a person gave up.
func (r *giveBackRun) turns() (out stepOutcome, yes bool) {
	switch {
	case !r.ordered():
		return stepFailed(errOrderGone), true
	case r.s.host.Spec.GiveBack.GiveUp && r.g.Way != wayNothing:
		return r.next(v1alpha1.StepSwitchOff, "a person gave up; making sure of the server"), true
	}
	return stepOutcome{}, false
}

// next goes on to a step.
func (r *giveBackRun) next(step, progress string) stepOutcome {
	return stepNext(step).with(r.cp.String(), progress)
}

// notes adds something that a person must know.
func (r *giveBackRun) notes(what string, err error) {
	r.g.Note = truncate(joinNotes(r.g.Note, what+": "+oneLine(err.Error())), 512)
}

// goesOver says of an error that it is no end of what a step does: another process has
// the operation, it was withdrawn, or the ISP takes no requests for now.
func goesOver(err error) bool {
	return errors.Is(err, errTaken) || errors.Is(err, errGaveUp) || isCheckpointError(err) || refusedForRateLimit(err)
}

// giveBackCheck finds out what is to be done with the server, and reads what the later
// steps need. Where the record says what the cluster took, and a system runs there that
// lets meshi in, its disks are compared with what the cluster left before anything
// restarts the server or switches it off: it may be somebody else's by now. Nothing is
// changed.
func giveBackCheck(ctx context.Context, s *stepRun) stepOutcome {
	h, acct := s.host, s.account
	switch {
	case !v1alpha1.GivingBack(h):
		return stepFailed(errOrderGone)
	case v1alpha1.ComputePhase(h) == v1alpha1.HostMissing:
		return stepFailed(fmt.Errorf("account %s does not list server %s", acct.Name, h.Spec.ServerID))
	}
	d, err := s.r.hostDisks(ctx, h)
	if err != nil {
		return stepFailed(err)
	}
	g := &giveBackRecord{Consumer: *v1alpha1.ConsumerOf(h), By: v1alpha1.ConsumerRequester(h), Way: giveBackWayOf(h, d)}
	cp := &rescueAcquisition{Give: g}
	r := newGiveBackRun(s, cp)
	switch {
	case g.Way == wayNothing:
		return r.nothing(ctx)
	case g.Way == wayUnknown || h.Spec.GiveBack.GiveUp:
		// (whoever gave up may take that back, and nobody asked what runs there)
		g.Others = g.Way != wayUnknown
		return r.next(v1alpha1.StepSwitchOff, "switching the server off next")
	}
	g.Others = true
	if err := s.record(ctx, cp.String(), "looking at the server"); err != nil {
		return stepFailed(err)
	}
	var notes []func(*v1alpha1.MeshiHost)
	var unready error
	if g.Way == wayErase {
		note, err := r.prepare(ctx)
		if err != nil && (goesOver(err) || ctx.Err() != nil) {
			return stepFailed(err)
		}
		notes, unready = append(notes, note), err
	}
	if cp.Waited == nil && cp.Power != v1alpha1.PowerOff {
		read, err := r.running(ctx)
		if err != nil {
			return stepFailed(err)
		}
		notes = append(notes, read)
	}
	g.Others = false
	var out stepOutcome
	switch {
	case g.End != nil:
		out = r.next(v1alpha1.StepEnd, "")
	case unready != nil:
		// (nobody else's system runs there: what is left is the cluster's, and it is
		// switched off until the next try)
		if err := s.record(ctx, cp.String(), ""); err != nil {
			return stepFailed(err)
		}
		return stepFailed(unready)
	case g.Way == wayErase:
		out = r.next(v1alpha1.StepEnterRescue, "starting the server into the rescue system next")
	default:
		out = r.next(v1alpha1.StepSwitchOff, "switching the server off next")
	}
	out.mutate = func(h *v1alpha1.MeshiHost) {
		for _, note := range notes {
			if note != nil {
				note(h)
			}
		}
	}
	return out
}

// prepare reads what the way through the rescue system needs. note writes what was found
// to the host's status; nil for nothing.
func (r *giveBackRun) prepare(ctx context.Context) (note func(*v1alpha1.MeshiHost), err error) {
	s := r.s
	if problem := v1alpha1.RescueProblem(s.host, s.account); problem != "" {
		return nil, errors.New(strings.Replace(problem, v1alpha1.ActionAcquireRescue+" needs", "the way into the rescue system needs", 1))
	}
	signer, info, err := sshkey.Load(ctx, s.r.APIReader, s.account)
	if err != nil {
		return nil, err
	}
	r.cp.Key = info.Public.SHA256
	if err := r.trip.begin(ctx, signer, info.Public); err != nil {
		return nil, err
	}
	r.cp.Waited, note = s.r.lookWaited(ctx, s.host, s.account, r.cp.Power)
	return note, nil
}

// nothing is check for a server that the cluster wrote nothing to: its claim ends. Where
// an install left the server in a rescue system that nobody made ready, it goes through
// the ISP's first, and waits there.
func (r *giveBackRun) nothing(ctx context.Context) stepOutcome {
	r.g.End = &giveBackEnding{Says: nothingWritten}
	end := func() stepOutcome { return r.next(v1alpha1.StepEnd, "") }
	if !leftByInstall(r.s.host) {
		return end()
	}
	if err := r.trip.staysThere(ctx); err != nil {
		return end() // (it may not stay in the ISP's, and stays where it is)
	}
	note, err := r.prepare(ctx)
	switch {
	case err != nil && goesOver(err):
		return stepFailed(err)
	case err != nil:
		r.notes("the server stays in the rescue system that the install left it in", err)
		r.cp.rescueRecord = rescueRecord{}
		return end()
	}
	out := r.next(v1alpha1.StepEnterRescue, "starting the server into the rescue system next")
	out.mutate = note
	return out
}

// surveyOf reads the look that this operation stored just now, and the object that it is
// in; why says why there is none.
func surveyOf(news *diskNews, id string) (survey *umpdisks.Survey, d *v1alpha1.MeshiHostDisks, why string) {
	switch {
	case news == nil:
		return nil, nil, "what it found could not be stored"
	case news.summary == nil || news.disks == nil:
		return nil, nil, "it found nothing"
	case news.summary.Reason != "":
		return nil, nil, news.summary.Reason
	}
	kept := news.disks.Status.Survey
	survey, ok := hostdisks.Decode(kept)
	if !ok || kept.OperationID != cutBytes(id, maxDisksOperationID) {
		return nil, nil, "what it found could not be read"
	}
	return survey, news.disks, ""
}

// running logs in to the system that runs on the server, where that lets meshi in, and
// compares its disks with what the cluster left. A system that lets nobody in is the
// cluster's as a rule, and a rescue system is looked at once it was started anew. Where
// meshi could not ask, or did not get an answer, the try ends, and the server goes on as
// it is. read writes what was found to the host's status; nil for nothing.
func (r *giveBackRun) running(ctx context.Context) (read func(*v1alpha1.MeshiHost), err error) {
	s, g := r.s, r.g
	if s.host.Spec.Login == nil && v1alpha1.NoLogin(s.host, s.account) != "" {
		return nil, nil // (Talos has no SSH, or there is nothing that could let meshi in)
	}
	s.progress(ctx, "looking whether the system that runs lets meshi in")
	in, err := s.r.logIn(ctx, s.host, s.account, inspect.ModeInspect, requestOf(s.op()), s.disks())
	switch {
	case s.taken:
		return nil, errTaken
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case inspect.LetIn(err):
		return nil, errNotRead(oneLine(err.Error()))
	case err != nil && !asked(s.host, err):
		return nil, fmt.Errorf("nobody could ask the system that runs on the server whose it is, so meshi does nothing to the server: %w", err)
	case err != nil:
		logf.FromContext(ctx).Info("the system that runs on the server does not let meshi in", "error", oneLine(err.Error()))
		return nil, nil
	}
	// (the first look that found nothing of the cluster's says so before an erase does)
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil {
		return nil, err
	}
	claimed := claimedBy(s.host, d).DeepCopy()
	if claimed == nil {
		return nil, errNoClaim
	}
	if in.readings.InMemory || in.readings.InMemoryUnknown && claimed.Erase != "" {
		return in.record, nil
	}
	s.progress(ctx, "comparing the disks with what the cluster left on them")
	survey, _, why := surveyOf(in.disks, s.id)
	if why != "" {
		return nil, errNotRead("the look at its disks failed: " + why)
	}
	claimed.Erase = "" // (what an erase left starts no system)
	if ok, why := lookFor(s.host, d, claimed, survey).stillCluster(s.host, d); !ok {
		g.spared(why)
	}
	return in.record, nil
}

// errNotRead is why a try ends whose server runs a system that lets meshi in and does not
// say what is on its disks.
func errNotRead(why string) error {
	return fmt.Errorf("the system that runs on the server lets meshi in, and may be somebody else's; what is there could not be read (%s), so meshi does nothing to the server", why)
}

// asked says of a login that failed whether the system on the server refused it, or
// nothing answered there: then that one lets nobody in. Else meshi had nothing to ask it
// with; but without a login of the host's own, only the account's key could have let
// meshi in, and nobody gets in where that account has none.
func asked(h *v1alpha1.MeshiHost, err error) bool {
	return errors.As(err, new(*loginError)) ||
		h.Spec.Login == nil && (errors.Is(err, sshkey.ErrNoKeyRef) || errors.Is(err, sshkey.ErrNoKey) || errors.Is(err, sshkey.ErrUnusable))
}

// giveBackEnter starts the server into the ISP's rescue system.
func giveBackEnter(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	if err != nil {
		return stepFailed(err)
	}
	if r.cp.Rescue == nil {
		return stepFailed(errors.New("the operation's checkpoint does not say how the server starts into the rescue system"))
	}
	if out, turns := r.turns(); turns {
		return out
	}
	signer, pub, err := r.cp.key(ctx, s)
	if err != nil {
		return stepFailed(err)
	}
	r.trip.off = r.cp.Power == v1alpha1.PowerOff
	out, in := r.trip.enter(ctx, signer, pub)
	switch {
	case in && r.g.Way == wayNothing:
		return r.next(v1alpha1.StepCollect, "")
	case in:
		return r.next(v1alpha1.StepCompare, "")
	case out.err != nil && r.g.Way == wayNothing && !goesOver(out.err):
		r.notes("the server was not made ready in the rescue system", out.err)
		return r.next(v1alpha1.StepLeaveRescue, "")
	}
	return out
}

// giveBackCompare looks at the disks in the rescue system, and says which ones are
// erased. Where they do not hold what the cluster left, nothing is written, and the
// host is held for a person.
func giveBackCompare(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	if err != nil {
		return stepFailed(err)
	}
	if out, turns := r.turns(); turns {
		return out
	}
	s.progress(ctx, "comparing the disks with what the cluster left on them")
	if r.cp.Rescue == nil {
		return stepFailed(errors.New("the operation's checkpoint holds no rescue system"))
	}
	c, err := r.cp.logIn(ctx, s, r.trip)
	if err != nil {
		return stepFailed(err)
	}
	defer c.Close()
	look := s.r.surveyInRescue(ctx, s.host, s.account, c, false)
	r.cp.Answered = c.until(s.r.now())
	news := s.r.keepLook(ctx, s.disks(), s.host, s.id, look, "")
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil {
		return stepFailed(err)
	}
	claimed, g := claimedBy(s.host, d), r.g
	if claimed == nil {
		return stepFailed(errNoClaim)
	}
	refs := refsOf(claimed)
	var out stepOutcome
	switch {
	case look.Survey == nil && claimed.Erase == "":
		return stepFailed(fmt.Errorf("the look at the disks in the rescue system failed: %s", look.Reason))
	case look.Survey == nil:
		// a disk that is about to die may be why: an erase of these disks had begun
		// with the leave of an earlier look, and ump looks at each of them itself
		g.Disks = recorded(refs)
	default:
		there := lookFor(s.host, d, claimed, look.Survey)
		if ok, why := there.stillCluster(s.host, d); !ok {
			g.spared(why)
			out = r.next(v1alpha1.StepCollect, why)
			break
		}
		g.Disks = there.disks()
	}
	if g.End == nil {
		g.Compared = true
		out = r.next(v1alpha1.StepUnbootable, "")
		if len(g.Disks.job(refs)) == 0 {
			out = r.none()
		}
	}
	now := s.r.now()
	out.mutate = func(h *v1alpha1.MeshiHost) { news.apply(h, now) }
	return out
}

// none is what comes where nothing is left to be erased: the disks are empty, or meshi
// does not write to those that are not.
func (r *giveBackRun) none() stepOutcome {
	if left := r.g.Disks.remains(); left != "" {
		r.g.spared(left)
		r.g.End.Why = left + ": may hold the secrets of " + consumerText(r.g.Consumer)
	} else {
		r.g.erased()
		r.g.End.Says = "its disks are empty"
	}
	return r.next(v1alpha1.StepCollect, "")
}

// giveBackErase starts the erase, or asks how far the one that runs is (install.Erase):
// the code of unbootable, which goes on to erase once no system starts from the disks
// any more, and of erase, which goes on once they are erased and read back empty.
func giveBackErase(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	if err != nil {
		return stepFailed(err)
	}
	if out, turns := r.turns(); turns {
		return out
	}
	g, trip := r.g, r.trip
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil {
		return stepFailed(err)
	}
	claimed := claimedBy(s.host, d)
	switch {
	case claimed == nil:
		return stepFailed(errNoClaim)
	case !g.Compared || r.cp.Rescue == nil || !erases(s.host, g.Consumer):
		return stepFailed(errors.New("the disks were not compared with what the cluster left, or are not to be erased"))
	}
	refs := refsOf(claimed)
	job := g.Disks.job(refs)
	if len(job) == 0 {
		return r.none()
	}
	signer, pub, err := r.cp.key(ctx, s)
	if err != nil {
		return stepFailed(err)
	}
	p, err := trip.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	if !g.Began {
		g.Began = true
		if err := trip.save(ctx, "erasing the cluster's disks"); err != nil {
			return stepFailed(err)
		}
	}
	st, err := install.Erase(ctx, trip.entryWith(ctx, p, signer, pub), r.cp.Rescue, install.EraseJob{
		Disks: job, Record: claimed.Erase, Save: s.r.eraseSaves(s, g.Consumer),
	})
	if s.taken {
		return stepFailed(errTaken)
	}
	cut, left := g.stopped(), g.Disks.take(refs, st)
	g.Cut = g.Cut || st.Unbootable
	now := s.r.now()
	says := g.says(st, now)
	switch {
	case goesOver(err):
		return stepFailed(err)
	case errors.Is(err, errNoOrder), errors.Is(err, errOrderGone), left && !goesOn(err):
		// (the next run reads what is different now)
		out := stepAgain(stepRequeue).with(r.cp.String(), "")
		out.mutate = says
		return out
	case err == nil && st.Finished:
		g.erased()
		out := r.next(v1alpha1.StepCollect, "the disks are erased, and read back empty")
		out.mutate = says
		return out
	case err == nil:
		g.Quiet = nil
	default:
		silent := eraseSilent
		if g.stopped() {
			silent = eraseGone
		}
		if g.Quiet = g.Quiet.next(true, now); !goesOn(err) || g.Quiet.lasted(silent) || ctx.Err() != nil {
			// (what is known by now stays, also where the operation ends)
			if err := s.recordWith(ctx, r.cp.String(), "", says); err != nil && ctx.Err() == nil {
				return stepFailed(err)
			}
			return stepFailed(quoting(err))
		}
	}
	line := nonEmpty(g.Disks.far(), "erasing the cluster's disks")
	if err != nil {
		line = "how far the erase is cannot be asked now: " + oneLine(err.Error())
	}
	line = joinNotes(line, g.Disks.holds())
	if s.step == v1alpha1.StepUnbootable && g.Cut {
		out := r.next(v1alpha1.StepErase, line)
		out.mutate = says
		return out
	}
	again := rescueLook
	if cut && g.stopped() {
		again = eraseLook
	}
	out := stepAgain(again).with(r.cp.String(), line)
	out.mutate = says
	return out
}

// goesOn says of an error of an erase whether it may go away by itself, as that of a
// connection does. Any other ends the try: ump refused to write, a disk could not be
// erased, the rescue system does not know the key any more, or the record of the erase
// cannot be kept.
func goesOn(err error) bool {
	return err != nil && !errors.Is(err, install.ErrRefused) && !errors.Is(err, install.ErrFailed) && !errors.Is(err, install.ErrAuth) &&
		!errors.Is(err, install.ErrOwnSystem) && !errors.Is(err, errOldDisksCRD) && !errors.Is(err, errNoClaim)
}

// says is how far an erase is, as the write of a step's end puts it into the host's
// status.
func (g *giveBackRecord) says(st install.EraseState, now time.Time) func(*v1alpha1.MeshiHost) {
	consumer, stopped, holds := g.Consumer, g.stopped(), g.Disks.holds()
	// (until then nothing was written to a disk)
	began := st.Unbootable || st.Done > 0 || slices.ContainsFunc(st.Disks, func(d install.ErasedDisk) bool {
		return d.Phase != "" && d.Phase != install.EraseWaiting && d.Phase != install.EraseFailed
	})
	return func(h *v1alpha1.MeshiHost) {
		to := h.Status.GiveBack
		if to == nil || to.State == v1alpha1.GiveBackEnded || !to.Consumer.Same(consumer) {
			return
		}
		if st.Total > 0 && (began || to.Total > 0) {
			to.Done, to.Total = st.Done, st.Total
		}
		to.Message = cutBytes(holds, v1alpha1.MaxGiveBackMessage)
		if stopped {
			to.Stopped(now)
			to.State = v1alpha1.GiveBackErasing
		}
	}
}

// giveBackCollect reads the hardware and looks at the disks in the rescue system
// (collectInRescue). After an erase that look has to go through, and to find the disks
// empty: it is what says that the host is free. Else the claim ends without it.
func giveBackCollect(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	if err != nil {
		return stepFailed(err)
	}
	if r.g.End == nil {
		return stepFailed(errors.New("the operation's checkpoint does not say what became of the disks"))
	}
	out, news := collected(ctx, s)
	if out.err != nil {
		if goesOver(out.err) || r.g.End.Erased {
			return out
		}
		r.notes("the server could not be read in the rescue system", out.err)
		return r.next(v1alpha1.StepLeaveRescue, "")
	}
	if !r.g.End.Erased {
		return out
	}
	survey, d, why := surveyOf(news, s.id)
	if why != "" {
		return stepFailed(fmt.Errorf("the look at the disks after their erase failed: %s", why))
	}
	if claimed := claimedBy(s.host, d); claimed != nil {
		if name := lookFor(s.host, d, claimed, survey).notEmptied(r.g.Disks); name != "" {
			return stepFailed(fmt.Errorf("disk %s was erased, and the look after that finds something on it", name))
		}
	}
	return out
}

// giveBackLeave disarms the ISP's rescue system, which neither resets the server nor
// switches it; as a cleanup step too. An ISP that restarts a server for that is not
// asked to while something may start from its disks.
func giveBackLeave(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	if err != nil {
		return stepFailed(err)
	}
	g, trip := r.g, r.trip
	p, err := trip.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	reboots, erased := p.RescueReboots(ispclient.Machine(s.host)), g.End != nil && g.End.Erased
	const staysArmed = "the rescue system stays armed: disarming it would start the server from its disks"
	if s.cleaning {
		// (and nobody restarts a server that is another one's by now)
		if reboots && (!g.stopped() || !r.ordered()) {
			logf.FromContext(ctx).Info(staysArmed)
			return stepDone(outcome{message: staysArmed})
		}
		return leaveRescue(ctx, s)
	}
	next := v1alpha1.StepEnd
	if r.cp.Hardware != nil && r.cp.Readings != nil && r.cp.sawRescue() && !reboots {
		next = v1alpha1.StepStay
	}
	if r.cp.Rescue == nil || reboots && !erased {
		return r.next(next, "")
	}
	if err := trip.save(ctx, "disarming the rescue system"); err != nil {
		return stepFailed(err)
	}
	switch err := trip.leave(ctx); {
	case err == nil:
		g.Restarted = reboots
	case goesOver(err):
		return stepFailed(err)
	case !passed(ptrTime(s.startedAt()), disarmTakes, s.r.now()):
		return trip.lookAgain("the rescue system is not disarmed yet: " + oneLine(err.Error()))
	default:
		r.notes("the rescue system may still be armed", err)
	}
	return r.next(next, "")
}

// giveBackStay leaves the server in the rescue system, as an acquire-rescue does. Where
// it cannot stay there, the host is given back all the same.
func giveBackStay(ctx context.Context, s *stepRun) stepOutcome {
	out := stay(ctx, s)
	r, err := resumeGiveBack(s)
	switch {
	case err != nil:
		return stepFailed(err)
	case out.done != nil:
		next, mutate := stepNext(v1alpha1.StepEnd), out.done.mutate
		next.mutate = func(h *v1alpha1.MeshiHost) {
			was := h.Status.Acquisition
			mutate(h)
			if was == nil && reflect.DeepEqual(h.Status.Acquisition, &v1alpha1.HostAcquisition{}) {
				h.Status.Acquisition = nil // (nobody acquired it)
			}
		}
		return next
	case out.err == nil || goesOver(out.err):
		return out
	case s.startedAt().IsZero() || !passed(ptrTime(s.startedAt()), stayTries, s.r.now()):
		// (a write of meshi's that failed, the first one too, goes through a moment later)
		return r.trip.lookAgain("the server is not ready in the rescue system yet: " + oneLine(out.err.Error()))
	}
	r.notes("the server is not ready in the rescue system", out.err)
	return r.next(v1alpha1.StepEnd, "")
}

// goesOff switches the server off: with its power button first where soft is set, and
// hard once that did not help within buttonTakes, or at once. off says that the ISP says
// that it is off; over, where it does not within offTakes, what it says. Else out is how
// the run ended. What is sent is recorded before, and nothing is sent to a server that
// is off. The power button would switch such a one on: where the ISP does not say whether
// it is on, meshi has it pressed only if something answers at the server's address.
func (r *giveBackRun) goesOff(ctx context.Context, soft bool) (off bool, over string, out stepOutcome) {
	s, trip, now := r.s, r.trip, r.s.r.now()
	if r.g.Off == nil {
		r.g.Off = &giveBackSwitch{}
	}
	sw, m := r.g.Off, ispclient.Machine(s.host)
	p, err := trip.provider(ctx)
	if err != nil {
		return false, oneLine(err.Error()), stepOutcome{}
	}
	state, err := trip.power(ctx, p)
	switch {
	case err != nil && goesOver(err):
		return false, "", stepFailed(err)
	case err != nil:
		sw.Failed, state = cutBytes(oneLine(err.Error()), 512), provider.PowerUnknown
	case state == provider.PowerOff:
		sw.Off = true
		return true, "", stepOutcome{}
	}
	if state == provider.PowerUnknown && sw.AskedAt == nil {
		// (a try before this one pressed it, and that did not help)
		tried := s.host.Status.GiveBack != nil && s.host.Status.GiveBack.Tries > 0
		soft = soft && !tried && trip.sight(ctx).seen >= sightRefused
	}
	soft = soft && !sw.NoButton
	switch {
	case soft && sw.AskedAt == nil:
		if err := s.record(ctx, r.pressed(now), "pressing the server's power button"); err != nil {
			return false, "", stepFailed(err)
		}
		err := p.PowerOff(ctx, m, false)
		switch {
		case refusedForRateLimit(err):
			sw.AskedAt = nil
			return false, "", r.notSent(ctx, err)
		case refusedByProvider(err):
			sw.Failed, sw.NoButton = cutBytes(oneLine(err.Error()), 512), true
			return false, "", stepAgain(stepRequeue).with(r.cp.String(), "the ISP does not press the power button: "+sw.Failed)
		}
		return false, "", stepAgain(slowOffLook).with(r.cp.String(), "pressed the server's power button; waiting for it to go off")
	case soft && !passed(sw.AskedAt, buttonTakes, now):
		return false, "", stepAgain(slowOffLook).with(r.cp.String(), "")
	case sw.HardFrom != nil && passed(sw.HardFrom, offTakes, now):
		return false, r.stillOn(state), stepOutcome{}
	case sw.HardFrom == nil || !sw.Taken && passed(sw.SentAt, slowOffLook, now):
		first := sw.HardFrom == nil
		if first {
			sw.HardFrom = ptrTime(now)
		}
		sw.SentAt = ptrTime(now)
		if err := s.record(ctx, r.cp.String(), "switching the server off hard"); err != nil {
			return false, "", stepFailed(err)
		}
		if !r.ordered() {
			return false, "", stepAgain(stepRequeue).with(r.cp.String(), "") // (the next run of a cleanup sees that)
		}
		err := p.PowerOff(ctx, m, true)
		switch {
		case refusedForRateLimit(err):
			if sw.SentAt = nil; first {
				sw.HardFrom = nil
			}
			return false, "", r.notSent(ctx, err)
		case err != nil && !errors.Is(err, provider.ErrActionAccepted):
			sw.Failed = cutBytes(oneLine(err.Error()), 512)
		default:
			sw.Taken = true
		}
	}
	look := offLook
	if trip.counts() {
		look = slowOffLook
	}
	return false, "", stepAgain(look).with(r.cp.String(), "waiting for the ISP to say that the server is off")
}

// pressed is the checkpoint with the press of the power button in it.
func (r *giveBackRun) pressed(now time.Time) string {
	r.g.Off.AskedAt = ptrTime(now)
	return r.cp.String()
}

// notSent takes back what was recorded of a request that the ISP refused for its rate
// limit, which the operation waits for.
func (r *giveBackRun) notSent(ctx context.Context, err error) stepOutcome {
	if rerr := r.s.record(ctx, r.cp.String(), ""); rerr != nil {
		return stepFailed(rerr)
	}
	return stepFailed(err)
}

// stillOn is what the ISP says of a server that it was to switch off.
func (r *giveBackRun) stillOn(state provider.PowerState) string {
	sw := r.g.Off
	switch {
	case !sw.Taken && sw.Failed != "":
		return "its provider did not switch it off: " + sw.Failed
	case state == provider.PowerOn:
		return fmt.Sprintf("its provider says that it is still on, %s after it was to switch it off", offTakes)
	}
	return joinNotes("its provider does not say whether it is off", sw.Failed)
}

// isOff writes that the server is off, and that the cluster's system has stopped with
// that.
func (r *giveBackRun) isOff() func(*v1alpha1.MeshiHost) {
	consumer, now := r.g.Consumer, r.s.r.now()
	return func(h *v1alpha1.MeshiHost) {
		notePower(h, provider.PowerOff)
		if st := h.Status.GiveBack; st != nil && st.State != v1alpha1.GiveBackEnded && st.Consumer.Same(consumer) {
			st.Stopped(now)
		}
	}
}

// giveBackOff switches the server off where its disks are kept, or nobody knows which
// ones the cluster took; and where a person gave up it ends the erase that runs, or
// switches the server off, and says so where neither is sure.
func giveBackOff(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	switch {
	case err != nil:
		return stepFailed(err)
	case !r.ordered():
		return stepFailed(errOrderGone)
	case s.host.Spec.GiveBack.GiveUp:
		return r.givesUp(ctx)
	case r.g.Way == wayErase, r.g.Others:
		return stepFailed(errors.New("a person gave up, and took that back"))
	}
	off, over, out := r.goesOff(ctx, true)
	switch {
	case over != "":
		return stepFailed(errors.New("the server was not switched off: " + over))
	case !off:
		return out
	}
	x := consumerText(r.g.Consumer)
	why := "its disks were kept: the old node of " + x + " runs again when the server starts from them"
	switch st := s.host.Status.GiveBack; {
	case r.g.Way == wayUnknown && st != nil && st.Total > 0:
		why = "nobody knows any more which of its disks " + x + " took, and an erase of them had begun (" + nonEmpty(percentText(st), "0 % is done") + "): what is left may hold its secrets"
	case r.g.Way == wayUnknown:
		why = "nobody knows any more which of its disks " + x + " took, so nothing was erased: they may hold its secrets, and its old node may run again when the server starts from them"
	}
	r.g.End = &giveBackEnding{Why: why, Says: "the server was switched off; " + why}
	out = r.next(v1alpha1.StepEnd, "the server is off")
	out.mutate = r.isOff()
	return out
}

// givesUp is switch-off after a person gave up.
func (r *giveBackRun) givesUp(ctx context.Context) stepOutcome {
	s, g, st := r.s, r.g, r.s.host.Status.GiveBack
	far, done := nonEmpty(g.Disks.far(), percentText(st)), st != nil && st.Total > 0 && st.Done >= st.Total
	end := func(step, sure, also string) stepOutcome {
		says := notErased(g.Consumer, done, far, sure)
		g.End = &giveBackEnding{GaveUp: true, Why: says, Says: joinNotes(says, also)}
		return r.next(step, "")
	}
	if g.Off == nil && r.cp.sawRescue() {
		if g.Began {
			ended, out, err := r.endErase(ctx)
			switch {
			case err != nil && goesOver(err):
				return stepFailed(err)
			case !ended && err == nil:
				return out
			}
		}
		if !g.Began {
			return end(v1alpha1.StepCollect, "", "")
		}
	}
	off, over, out := r.goesOff(ctx, false)
	switch {
	case over != "":
		erasing := g.Began
		if d, err := s.r.hostDisks(ctx, s.host); err != nil {
			return stepFailed(err)
		} else if c := claimedBy(s.host, d); c != nil && c.Erase != "" {
			erasing = true
		}
		return end(v1alpha1.StepEnd, stillThere(st, erasing), over)
	case !off:
		return out
	}
	out = end(v1alpha1.StepEnd, "", "the server was switched off")
	out.mutate = r.isOff()
	return out
}

// endErase ends the erase that runs in the rescue system (install.StopErase), so that
// nothing writes to the disks any more: ended says that this is sure. Where it is not,
// out has the step try again, and err says that it tried for long enough.
func (r *giveBackRun) endErase(ctx context.Context) (ended bool, out stepOutcome, err error) {
	signer, pub, err := r.cp.key(ctx, r.s)
	if err != nil {
		return false, stepOutcome{}, err
	}
	p, err := r.trip.provider(ctx)
	if err != nil {
		return false, stepOutcome{}, err
	}
	switch err := r.s.still(ctx); {
	case errors.Is(err, errTaken):
		return false, stepOutcome{}, err
	case err != nil:
		return false, r.trip.lookAgain("ending the erase: " + oneLine(err.Error())), nil
	}
	err = install.StopErase(ctx, r.trip.entryWith(ctx, p, signer, pub), r.cp.Rescue)
	if err == nil {
		r.g.Began, r.g.Quiet = false, nil
		return true, stepOutcome{}, nil
	}
	if r.g.Quiet = r.g.Quiet.next(true, r.s.r.now()); r.g.Quiet.lasted(stopTakes) || ctx.Err() != nil {
		return false, stepOutcome{}, err
	}
	return false, r.trip.lookAgain("ending the erase: " + oneLine(err.Error())), nil
}

// giveBackStop is the cleanup of a try to erase: it ends the erase that runs. Where
// nothing starts from the disks any more, the server stays in the rescue system for the
// next try; else it is switched off, as the cluster's system would start again.
func giveBackStop(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	if err != nil {
		return stepFailed(err)
	}
	g := r.g
	done := func(message string, mutate func(*v1alpha1.MeshiHost)) stepOutcome {
		return stepDone(outcome{message: message, mutate: mutate}).with(r.cp.String(), "")
	}
	if g.Began && g.Off == nil && r.cp.sawRescue() {
		ended, out, err := r.endErase(ctx)
		switch {
		case err != nil && goesOver(err):
			return stepFailed(err)
		case !ended && err == nil:
			return out
		}
	}
	switch {
	case !r.ordered():
		// (somebody took the claim away: the server is not meshi's to switch)
		r.cp.Left = leftUnknown
		if g.Began {
			g.Note = joinNotes(g.Note, mayStillErase)
		}
		return done("the claim is gone", nil)
	case g.Off == nil && !g.Began && g.stopped() && r.cp.sawRescue():
		r.cp.Left = leftRescue
		return done("nothing starts from the disks any more", nil)
	}
	off, over, out := r.goesOff(ctx, false)
	switch {
	case off:
		r.cp.Left = leftOff
		return done("the server is off", r.isOff())
	case over != "":
		r.cp.Left = leftUnknown
		r.notes("the server was not switched off", errors.New(over))
		return done("the server was not switched off", nil)
	}
	return out
}

// giveBackEnd ends the claim (endClaim). It goes on until that went through: what comes
// before it is over, and nothing of it is done twice.
func giveBackEnd(ctx context.Context, s *stepRun) stepOutcome {
	r, err := resumeGiveBack(s)
	if err != nil {
		return stepFailed(err)
	}
	g, h := r.g, s.host
	if g.End == nil {
		return stepFailed(errors.New("the operation's checkpoint does not say how the claim ends"))
	}
	now := s.r.now()
	if !g.End.Ready {
		if !r.ordered() {
			return stepFailed(errOrderGone)
		}
		g.End.Hold, g.End.Ready = holdNote(h.Spec.GiveBack, g.End.Why), true
		if err := s.recordWith(ctx, r.cp.String(), "ending the claim", func(h *v1alpha1.MeshiHost) {
			if st := h.Status.GiveBack; st != nil && st.State != v1alpha1.GiveBackEnded && st.Consumer.Same(g.Consumer) {
				st.Stopped(now)
			}
		}); err != nil {
			return stepFailed(err)
		}
		h = s.host
	}
	e := &claimEnd{
		consumer: g.Consumer, by: g.By, erased: g.End.Erased, hold: g.End.Hold, gaveUp: g.End.GaveUp, says: g.End.Says,
		request: requestOf(s.op()), mine: s.holds, disks: s.disks(),
	}
	d, err := s.r.endClaim(ctx, h, e)
	switch {
	case s.taken || errors.Is(err, errTaken):
		return stepFailed(errTaken)
	case err != nil:
		return stepAgain(rescueLook).withProgress("ending the claim failed, and is tried again: "+oneLine(quiet(err).Error()), nil)
	}
	out := outcome{
		message: joinNotes(e.text(), g.Note),
		mutate:  func(h *v1alpha1.MeshiHost) { e.endStatus(h, d, g.Way != wayNothing, now) },
	}
	if r.cp.Hardware != nil {
		out.arch = r.cp.Hardware.Arch
	}
	return stepDone(out)
}

// gaveBackNote is what a person must know of a try that failed, beside why: what its
// cleanup came to is among that.
func (cp *rescueAcquisition) gaveBackNote() string {
	switch {
	case cp.Give == nil:
		return ""
	case cp.Left == leftOff:
		return joinNotes(cp.Give.Note, "the server is off")
	case cp.Left == leftRescue:
		return joinNotes(cp.Give.Note, "the server stays in the rescue system")
	}
	return cp.Give.Note
}

// gaveBackWaiting writes how the operation leaves the server, as it ends, where stay did
// not have it wait: the next one looks there for it.
func (cp *rescueAcquisition) gaveBackWaiting(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
	w, g := h.Status.Waiting, cp.Give
	if w != nil && w.State == v1alpha1.WaitingReady && w.OperationID == cutBytes(op.ID, v1alpha1.MaxWaitingOperationID) {
		return // (stay wrote it)
	}
	restarted := cp.Rescue != nil && cp.ResetAt != nil
	said, runs := "", v1alpha1.WaitingRuns("")
	switch {
	case g.Off != nil && g.Off.Off:
		if w == nil || !mayRunThere(w) {
			return
		}
		said = "a give-back switched it off"
	case !restarted && (g.Off == nil || w == nil || !mayRunThere(w)):
		return
	case g.Restarted:
		said = "the ISP restarted it as its rescue system was disarmed, and its disks are empty"
	case g.Off == nil && cp.sawRescue():
		said, runs = "a give-back left it in the rescue system: "+notReadyThere, v1alpha1.WaitingRunsRescue
	default:
		said, runs = "a give-back restarted it or had it switched off, and nobody has seen since which system it runs: "+checkAgain, v1alpha1.WaitingRunsUnknown
	}
	next := w.DeepCopy()
	if next == nil {
		next = &v1alpha1.HostWaiting{Key: cp.Key}
	}
	next.State, next.Message, next.Runs, next.By, next.OperationID = v1alpha1.WaitingNotThere, said, runs, op.RequestedBy, op.ID
	next.OwnKeys, next.OwnLogins, next.Clean, next.WentOff = nil, "", nil, false
	if restarted {
		next.Address = nonEmpty(cp.Rescue.Address, h.Status.Addresses.IPv4)
	}
	if line := cp.leftIn(); runs != "" && line != "" && len(line) <= v1alpha1.MaxWaitingHostKey {
		next.HostKey, next.Key, next.ReadyAt, next.ReadyFrom = line, cp.Key, nil, nil
	}
	changeWaiting(h, next, op, now)
}
