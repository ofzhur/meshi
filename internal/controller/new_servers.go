// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds how meshi moves a new server into the ISP's rescue system by
// itself (docs/design.md, "New servers"), where the account has it do so
// (rescue.newServers). The list of the account's servers says which one may be new
// (known_servers.go). The login of its acquisition proves it: the account's key let
// meshi in as root, the system there was made since meshi listed the account
// without the server, nothing shows that anybody used it, and there is no more than
// such a system on its disks. The rule decides then that this may be erased, and
// meshi asks for the move, which goes the way of any other.
//
// Nobody asked for that restart, so that every other answer leaves the server as
// it runs, to a person, for good (leaveNew). The rules are asked for the request,
// for the start, and with each record of the move until the server was asked to
// shut down, as for a move back (returns.go, ownMoveStays). meshi resets no such
// server: a system that does not shut down may be somebody's by then, and the
// rule's decision, which knows only what was on the disks, does not say
// otherwise (hostdisks.NothingToLose).

// Event reasons of new servers.
const (
	EventNewServer     = "NewServer"
	EventNewServerLeft = "NewServerLeft"
)

const (
	// clockOff is how far the clock of a new server may be from meshi's.
	clockOff = 10 * time.Minute
	// newLoginLimit is how much longer an acquisition of a new server may take: for
	// the question how old its system is, and for closing the rescue system that it
	// waits in.
	newLoginLimit = inspect.AgeTimeout + stayLimit + 2*scanTimeout
	// proofLimit is how long the login may take that has a new server prove once more
	// that it is one.
	proofLimit = inspect.Timeout + inspectSecretsAllowance + inspect.AgeTimeout
	// proofHolds is how old that proof may be when the request to shut down goes out,
	// from the question that the server answered (inspect.Age.Asked).
	proofHolds = 10 * time.Second
)

// What the history says of a new server.
const (
	newCameText = "a new server: meshi moves it to the rescue system by itself, once its system proves that it is new"
	newLeftText = "a new server that meshi leaves to a person: "
)

// Why meshi leaves a new server to a person.
const (
	leftKeyRefused  = "it does not take the account's key"
	leftHostKey     = "it shows another host key than meshi saw there before"
	leftOwnLogin    = "it has a login of its own"
	leftPassword    = "it did not let meshi in with the account's key alone"
	leftNoRoot      = "the account's key does not let meshi in as root"
	leftUnsure      = "its system does not say what it runs from"
	leftLogins      = "its log has a login that meshi does not know as one of its own"
	leftNoLog       = "its log does not say who has logged in to it since it started"
	leftInRescue    = "somebody started a rescue system on it"
	leftClockOff    = "its clock is more than 10 minutes off"
	leftOtherKey    = "the host key that it shows is none of its system's"
	leftOld         = "its system was there before meshi listed the account without the server"
	leftNotRead     = "meshi could not read its disks"
	leftData        = "there is more on its disks than a fresh system"
	leftCannotTell  = "meshi cannot tell what is on its disks"
	leftEmpty       = "its disks look empty although a system runs on it"
	leftRescueFull  = "it waits in the ISP's rescue system, and its disks are not empty"
	leftRuledOut    = "its hardware is not what the ISP names, or a disk fails"
	leftOtherSystem = "it shows another system now than the one that proved that it is new"
	leftLookedAt    = "its disks were read again before meshi had decided about them"
	leftWithdrawn   = "somebody withdrew the move that meshi had asked for"
	leftReplaced    = "somebody withdrew the move that meshi had asked for, or asked for something else in its place"
	leftCancelled   = "somebody cancelled the move that meshi had asked for"
	leftMoveFailed  = "its move to the rescue system did not go through"
	leftTime        = "meshi did not get it into the rescue system within a day"
	leftFuture      = "the clock was set back since it came"
	leftNoAnswer    = "it answered nothing for 2 hours after it had proved that it is new"
	leftNotThere    = "it waits in the rescue system no more"
	leftTakenBack   = "somebody took the decision about its disks back"
	leftOffAgain    = "the account did not have meshi take its new servers any more"
	leftAnewOn      = "it was there as the account's acquisition was turned on again"
	leftNoRule      = "what is on its disks was not the rule's to erase any more"
	leftRanAgain    = "its old system may have run again before " // (and who had it moved after that)
)

// noteNew adds an entry about a new server to its host's history.
func noteNew(h *v1alpha1.MeshiHost, what string, now time.Time) {
	seedHistory(h)
	v1alpha1.AppendHistory(h, v1alpha1.HistoryEntry{Time: metav1.NewTime(now), Type: v1alpha1.HistoryNewServer, Message: truncate(what, maxHistoryMessage)})
}

// leaveNew leaves a new server to a person, for good: why says so. The decision of
// the account's rule ends with it, on the host at once (hostdisks.Void). It writes
// nothing on any other host.
func leaveNew(h *v1alpha1.MeshiHost, why string, now time.Time) {
	if v1alpha1.CameNew(h) {
		leaveTo(h, why, now)
	}
}

func leaveTo(h *v1alpha1.MeshiHost, why string, now time.Time) {
	rec := acquisitionRecord(h)
	rec.Arrival, rec.ArrivalMessage = v1alpha1.ArrivalBefore, cutBytes(oneLine(why), v1alpha1.MaxArrivalMessage)
	noteNew(h, newLeftText+rec.ArrivalMessage, now)
	endRule(h, now)
}

// newNoMore ends that a server is a new one as an install begins to write to it.
func newNoMore(h *v1alpha1.MeshiHost, now time.Time) {
	if v1alpha1.CameNew(h) {
		h.Status.Acquisition.Arrival = v1alpha1.ArrivalBefore
		endRule(h, now)
	}
}

// endRule has a host say that nobody decided about its disks, where the account's
// rule did.
func endRule(h *v1alpha1.MeshiHost, now time.Time) {
	c := v1alpha1.DisksFreeCondition(h)
	if c == nil || c.Reason != v1alpha1.DisksFreePolicy {
		return
	}
	v := hostdisks.Undecided(h)
	setCondition(&h.Status.Conditions, v1alpha1.ConditionDisksFree, v.Status, v.Reason, v.Message, h.Generation, now)
	if d := h.Status.Disks; d != nil {
		d.Decision, d.Way, d.By, d.DecidedAt = "", "", "", nil
	}
}

// leaveDecided leaves a new server to a person where somebody decided about its
// disks, or took the rule's decision back, or a look found what that does not
// cover. d is the host's MeshiHostDisks, nil without one.
func leaveDecided(h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, now time.Time) {
	if !v1alpha1.CameNew(h) {
		return
	}
	var kept *v1alpha1.DiskDecision
	if d != nil {
		kept = d.Spec.Decision
	}
	switch was := h.Status.Disks; {
	case kept == nil && was != nil && was.DecidedAt != nil:
		leaveNew(h, leftTakenBack, now)
	case kept == nil:
	case !v1alpha1.DecidedByRule(kept):
		leaveNew(h, v1alpha1.PersonText(kept.By)+" decided about its disks", now)
	default:
		switch v := hostdisks.Free(h, d, now); {
		case v.State == v1alpha1.DecisionChanged && d.Status.LastCheck != nil:
			leaveNew(h, "a look found what a fresh system does not have: "+changedText(d.Status.LastCheck.Differences), now)
		case v.State != v1alpha1.DecisionFree:
			leaveNew(h, leftNoRule, now)
		}
	}
}

// arrivalOver says why a new server is somebody's, or a person's to look at, as its
// host and its account are now; "" while it is a new one, and for any other host.
// Every write of a host's status asks it (phaseWriter.setPhase). acct is nil where
// it is gone.
//
// A server that waits in the rescue system stays a new one until somebody takes it
// out of there or keeps it: the decision that its old system may go holds for so
// long, whatever becomes of the setting. One that restarted by itself is moved back
// (ReturnOpen), where the account still has its servers wait there, once its log says
// that nobody has used it. A person's move asks no log, and the server is none any
// more where that finds its old system running (stay).
func arrivalOver(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, now time.Time) string {
	if !v1alpha1.CameNew(h) {
		return ""
	}
	if w := h.Status.Waiting; w != nil {
		switch {
		case isArchived(h):
			return "its host was archived"
		case v1alpha1.IsHeld(h) && h.Spec.Hold.Reason != v1alpha1.HoldInstall:
			return hostForbids(h)
		case w.State == v1alpha1.WaitingNotThere && !v1alpha1.OperationActive(h) && !v1alpha1.StepsActive(h) &&
			!(acct != nil && v1alpha1.RescueRequired(acct) && v1alpha1.ReturnOpen(h, now)):
			return leftNotThere
		}
		return ""
	}
	if why := notMeshis(h, acct); why != "" {
		return why
	}
	op, first := h.Status.LastOperation, h.Status.FirstSeen
	switch {
	case !v1alpha1.AsksForNewServers(acct):
		return leftOffAgain
	case h.Spec.Login != nil:
		return leftOwnLogin
	case op != nil && v1alpha1.IsNewServerMove(op.Action, op.RequestedBy, op.Reason):
		ended := op.State == v1alpha1.OperationFailed || op.Cleanup != nil
		switch {
		case ended && cancelled(op) && op.StartedAt != nil:
			return leftCancelled
		case ended && cancelled(op):
			return leftWithdrawn
		case ended:
			return leftMoveFailed
		case v1alpha1.StepsActive(h):
			return "" // (the time below is not for a move that began)
		}
	case op != nil && op.RequestedBy != RequestedBy && usesServer(op.Action):
		return askedForText(op)
	}
	switch {
	case len(h.Status.Installs) > 0:
		return "meshi installed it"
	case first == nil:
	case now.Before(first.Truncate(time.Second)):
		return leftFuture
	case now.Sub(first.Time) > newHolds:
		return leftTime
	}
	return ""
}

func askedForText(op *v1alpha1.OperationStatus) string {
	return v1alpha1.PersonText(op.RequestedBy) + " asked for " + op.Action
}

// usesServer says whether a person who asks for an action uses the server, or has
// plans for it: for any but the ones that only read.
func usesServer(action string) bool {
	return action != v1alpha1.ActionRefresh && action != v1alpha1.ActionInspect && action != v1alpha1.ActionAcquire
}

// provesNew says why the login of an acquisition does not prove that a server is
// new; "" where it does. n is what this meshi saw of it as it came, and closed when
// the list of the account's servers was closed. The answer counts from the time at which
// the server was asked: whatever meshi did since took its time.
func provesNew(h *v1alpha1.MeshiHost, n newcomer, closed *metav1.Time, in *login) string {
	if closed == nil {
		return leftOpenList
	}
	if why := notByKey(h, in); why != "" {
		return why
	}
	if in.readings.InMemory {
		return handedOver(in)
	}
	if why := unused(in); why != "" {
		return why
	}
	// (what was made since then was made while the account did not have the server)
	since := min(in.age.Asked.Sub(n.without), in.age.Asked.Sub(closed.Time))
	if in.age.Made > since || in.age.Uptime > since {
		return leftOld
	}
	return onlyItsSystem(in)
}

// notByKey says why a login is not the one that proves something of a new server: with
// the account's key alone, as root.
func notByKey(h *v1alpha1.MeshiHost, in *login) string {
	switch {
	case in.own || h.Spec.Login != nil:
		return leftOwnLogin
	case !in.byKey:
		return leftPassword
	case !in.readings.Root:
		return leftNoRoot
	}
	return ""
}

// unused says why a system that runs from a server's disks does not show that nobody
// has used it; "" where it does.
func unused(in *login) string {
	switch a := in.age; {
	case in.readings.InMemoryUnknown:
		return leftUnsure
	case a == nil:
		return "its system did not say how old it is"
	case a.Problem != "":
		return a.Problem
	case a.Used != "":
		return a.Used
	case in.others:
		return leftLogins
	case a.Clock.Sub(a.Asked).Abs() > clockOff:
		return leftClockOff
	case !slices.Contains(a.HostKeys, in.shown):
		return leftOtherKey
	}
	return ""
}

// onlyItsSystem says why there is not one system on a server's disks and nothing else;
// "" where there is.
func onlyItsSystem(in *login) string {
	switch in.word() {
	case v1alpha1.DisksOldSystem:
		return ""
	case v1alpha1.DisksBlank:
		return leftEmpty
	case v1alpha1.DisksHasData:
		return leftData
	case v1alpha1.DisksCannotTell:
		return leftCannotTell
	}
	return leftNotRead
}

// handedOver is provesNew for a server that runs from memory: in the ISP's rescue
// system, as one does that was ordered without a system. It says nothing of its
// age, and nothing is restarted: it is ready where its disks are empty and nobody
// works there.
func handedOver(in *login) string {
	switch a := in.age; {
	case a == nil || !a.Answered:
		return "its system did not say whether anybody uses it"
	case a.Used != "":
		return a.Used
	case !a.Tells():
		return leftNoLog
	case in.others:
		return leftLogins
	}
	switch in.word() {
	case v1alpha1.DisksBlank:
		return ""
	case v1alpha1.DisksNotLooked:
		return leftNotRead
	}
	return leftRescueFull
}

// word is what the login's look at the disks found; NotLooked where it did not go
// through.
func (l *login) word() v1alpha1.DisksWord {
	if l.disks == nil || l.disks.summary == nil || l.disks.summary.Reason != "" || l.survey() == "" {
		return v1alpha1.DisksNotLooked
	}
	return l.disks.summary.Word
}

// survey is the hash of what that look found; "" without one.
func (l *login) survey() string {
	if l.disks == nil || l.disks.disks == nil || l.disks.disks.Status.Survey == nil {
		return ""
	}
	return l.disks.disks.Status.Survey.Hash
}

// refusesNew says of an error of a login why a new server is a person's then; ""
// for one after which meshi tries again, as where nothing answered.
func refusesNew(err error) string {
	switch {
	case errors.Is(err, inspect.ErrHostKeyMismatch):
		return leftHostKey
	case errors.Is(err, inspect.ErrLoginRefused), errors.Is(err, inspect.ErrPasswordNeedsHostKey), errors.Is(err, inspect.ErrPasswordInAnswer):
		return leftKeyRefused
	}
	return ""
}

// acquiredNew adds to out, how the acquisition of a server went, what it says of a
// new one: that it proved that it is new, or why it is left to a person. One that
// waits in the ISP's rescue system already, and has nothing on its disks, is made
// ready there. in is nil where the login failed (out.err).
func (r *HostReconciler) acquiredNew(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest, in *login, out outcome) outcome {
	if !v1alpha1.CameNew(h) || h.Status.Waiting != nil {
		return out
	}
	key, notes := client.ObjectKeyFromObject(h), r.Options.newcomers
	n, seen := notes.of(h)
	why, now := "", r.now()
	var waits *v1alpha1.HostWaiting
	switch {
	case in == nil:
		why = refusesNew(out.err)
	case !seen:
		why = r.Options.leftAnew(h, now)
	default:
		if why = provesNew(h, n, closedAt(acct), in); why == "" {
			why = v1alpha1.RescueProblem(h, acct)
		}
		if out, _ := verdict(out.checks); why == "" && out {
			why = leftRuledOut
		}
		if why == "" && in.readings.InMemory {
			var err error
			waits, err = r.waitsAlready(ctx, h, acct, opReq, in)
			var away *awayError
			switch {
			case errors.Is(err, errTaken):
				out.err = err // (nobody hears of it: finish)
			case errors.As(err, &away):
				out.err = fmt.Errorf("the server waits in the ISP's rescue system, and meshi could not turn password logins off there: %w", err)
			case err != nil:
				why = "it waits in the ISP's rescue system, and password logins could not be turned off there: " + oneLine(err.Error())
			}
		}
	}
	found := out.mutate
	out.mutate = func(h *v1alpha1.MeshiHost) {
		if found != nil {
			found(h)
		}
		switch {
		case why != "":
			leaveNew(h, why, now)
		case waits != nil && h.Status.Waiting == nil && v1alpha1.CameNew(h):
			changeWaiting(h, waits, h.Status.LastOperation, now)
		}
	}
	switch {
	case why != "":
		logf.FromContext(ctx).Info("the new server is left to a person", "why", why)
	case waits != nil:
		out.message += "; it waits in the ISP's rescue system already, and its disks are empty: it is ready there"
		out.via = v1alpha1.AcquiredViaRescue
	case in != nil && out.err == nil:
		notes.change(key, func(n *newcomer) { n.hostKeys, n.survey = in.age.HostKeys, in.survey() })
	}
	return out
}

// closedAt is when the list of an account's servers was closed; nil while it is
// open.
func closedAt(acct *v1alpha1.MeshiAccount) *metav1.Time {
	if known := v1alpha1.KnownOf(acct); known != nil {
		return known.ClosedAt
	}
	return nil
}

// waitsAlready makes a server ready that waits in the ISP's rescue system since it
// was handed over, as the step stay does with one that meshi moved there: password
// logins go off, and the host key that the login of the acquisition saw is the one
// that it is known by. An awayError says that it did not answer.
func (r *HostReconciler) waitsAlready(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest, in *login) (*v1alpha1.HostWaiting, error) {
	signer, info, err := sshkey.Load(ctx, r.APIReader, acct)
	if err != nil {
		return nil, err
	}
	t := &rescueTrip{
		s:   &stepRun{r: r, host: h, account: acct, id: opReq.ID, action: opReq.Action, step: opReq.Action},
		rec: &rescueRecord{Rescue: &install.Checkpoint{}},
	}
	if err := t.staysThere(ctx); err != nil {
		return nil, err
	}
	keys, _ := t.hostKeys(ctx, nil)
	at := slices.IndexFunc(keys, func(key ssh.PublicKey) bool { return ssh.FingerprintSHA256(key) == in.shown })
	switch {
	case len(keys) == 0:
		return nil, &awayError{errors.New("nothing answered at port 22")}
	case at < 0:
		return nil, errOtherKey
	}
	line := hostKeyLine(keys[at])
	if len(line) > v1alpha1.MaxWaitingHostKey {
		return nil, fmt.Errorf("its host key is longer than the %d bytes that meshi keeps", v1alpha1.MaxWaitingHostKey)
	}
	// The login took a while since the acquisition was recorded, and who has the server
	// by now may use a password there.
	if err := r.disksOf(h, opReq.ID).before(ctx); errors.Is(err, errTaken) {
		return nil, err
	} else if err != nil {
		return nil, &awayError{err}
	}
	try, cancel := context.WithTimeout(ctx, stayLimit)
	defer cancel()
	if err := t.closeForPasswords(try, keys[at], signer); err != nil {
		return nil, err
	}
	now := metav1.NewTime(r.now())
	w := &v1alpha1.HostWaiting{
		State: v1alpha1.WaitingReady, Message: readyText, By: RequestedBy, OperationID: opReq.ID,
		Address: t.address(), HostKey: line, Key: info.Public.SHA256,
	}
	w.SeenReady(nil, now, now)
	return w, nil
}

// syncNew goes on with a new server that no operation is asked for on, or takes
// away what the account's rule had decided about the disks of one that is new no
// more: d is the host's MeshiHostDisks, nil without one. It returns when to look
// again, 0 where nothing changes with time.
func (r *HostReconciler) syncNew(ctx context.Context, h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) (time.Duration, error) {
	if d != nil && hostdisks.Void(h, d.Spec.Decision) {
		return 0, r.dropRule(ctx, h, d)
	}
	if !v1alpha1.CameNew(h) || h.Status.Waiting != nil || h.Status.FirstSeen == nil || v1alpha1.OperationActive(h) {
		return 0, nil
	}
	again := max(h.Status.FirstSeen.Add(newHolds).Sub(r.now()), 0) + time.Second
	n, seen := r.Options.newcomers.of(h)
	switch {
	case !seen, len(n.hostKeys) == 0, acquiredReason(h) != v1alpha1.AcquiredAcquired:
		return again, nil // (a sync says what becomes of the first)
	case n.asked != "":
		// Before the host said that it waits for the move, or by a request that only
		// reads: who took it away may have meant to stop it.
		return 0, r.leave(ctx, h, d, leftReplaced)
	}
	var acct v1alpha1.MeshiAccount
	if err := r.Get(ctx, accountOf(h), &acct); err != nil {
		return again, client.IgnoreNotFound(err)
	}
	switch {
	case d == nil || d.Status.Survey == nil:
		return 0, r.leave(ctx, h, d, leftNotRead)
	case d.Spec.Decision != nil:
		return again, r.askNew(ctx, h, d, &acct)
	case n.decided:
		// Before the host said that the rule had decided. The cache may be behind.
		switch now, err := r.hostDisks(ctx, h); {
		case err != nil:
			return again, err
		case now == nil || now.Spec.Decision == nil:
			return 0, r.leave(ctx, h, d, leftTakenBack)
		}
		return again, nil
	case d.Status.Survey.Hash != n.survey:
		return 0, r.leave(ctx, h, d, leftLookedAt)
	}
	why, err := r.decideByRule(ctx, h, d)
	if err == nil && why != "" {
		return 0, r.leave(ctx, h, d, why)
	}
	return again, err // (the decision brings a look of its own: disksChanged)
}

// leave is leaveNew as a write of its own, on a host that no operation has begun on
// since it was decided.
func (r *HostReconciler) leave(ctx context.Context, h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, why string) error {
	w := r.over(h, h.Status.LastOperation)
	switch err := r.writeFound(ctx, h, w, func(h *v1alpha1.MeshiHost, now time.Time) { leaveNew(h, why, now) }); {
	case apierrors.IsNotFound(err), errors.Is(err, errTaken):
		return nil // (that write brings the host here again)
	case err != nil:
		return err
	}
	logf.FromContext(ctx).Info("the new server is left to a person", "why", why)
	if d != nil && hostdisks.Void(h, d.Spec.Decision) {
		return r.dropRule(ctx, h, d)
	}
	return nil
}

// decideByRule writes the decision of the account's rule for new servers: what the
// look of the acquisition found may be erased, a system and nothing else. Whoever
// took the server meanwhile, as a cluster that claimed its host, decided, looked
// again, or asked for something, wins, and so does another process that has the host.
// why says that no such decision can be made.
func (r *HostReconciler) decideByRule(ctx context.Context, h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) (why string, err error) {
	survey, ok := hostdisks.Decode(d.Status.Survey)
	if !ok || survey.Word() != umpdisks.OldSystem {
		return leftNotRead, nil
	}
	decision, _ := hostdisks.Make(survey, umpdisks.Wish{Way: umpdisks.WayErase, Allow: umpdisks.AllowListed}, umpdisks.Machine{})
	if decision == nil || decision.Loses() {
		return leftData, nil
	}
	text, err := hostdisks.Text(decision)
	if err != nil {
		return "", err
	}
	kept := &v1alpha1.DiskDecision{
		Text: text, Hash: decision.Hash(), Survey: d.Status.Survey.Hash, Free: true,
		Source: v1alpha1.DecisionByPolicy, Policy: v1alpha1.PolicyNewServers, By: RequestedBy, At: metav1.NewTime(r.now()),
	}
	key, notes, wrote := client.ObjectKeyFromObject(h), r.Options.newcomers, false
	was := h.Status.LastOperation.DeepCopy()
	p := r.disksPatcher(h, func(h *v1alpha1.MeshiHost) bool {
		return v1alpha1.CameNew(h) && hostForbids(h) == "" && !v1alpha1.OperationActive(h) && sameRecord(h.Status.LastOperation, was)
	})
	look := p.before
	p.before = func(ctx context.Context) error {
		wrote = false // (a write before this one was refused: a conflict)
		return look(ctx)
	}
	notes.decides(key, true)
	err = patchMeta(ctx, p, d, true, func(d *v1alpha1.MeshiHostDisks) {
		if wrote = d.Spec.Decision == nil && d.Status.Survey != nil && d.Status.Survey.Hash == kept.Survey; wrote {
			d.Spec.Decision = kept.DeepCopy()
		}
	})
	if refused := apierrors.APIStatus(nil); !wrote || errors.As(err, &refused) && refused.Status().Code < http.StatusInternalServerError {
		notes.decides(key, false) // (of any other error, nobody knows whether it was written)
	}
	switch {
	case apierrors.IsNotFound(err), errors.Is(err, errTaken):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("writing the decision of the account's rule for new servers failed: %w", err)
	case wrote:
		r.auditRule(ctx, h, audit.DisksDecided, kept)
		logf.FromContext(ctx).Info("the new server has nothing but a fresh system on its disks: the account's rule decided that it may be erased", "decision", kept.Hash)
	}
	return "", nil
}

// dropRule takes the decision of the account's rule away from a server that is new
// no more. One that an install used stays, as it says what that wrote by
// (install_disks.go); it frees nothing any more.
func (r *HostReconciler) dropRule(ctx context.Context, h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) error {
	var gone *v1alpha1.DiskDecision
	err := patchMeta(ctx, r.patcher(), d, true, func(d *v1alpha1.MeshiHostDisks) {
		if gone = nil; hostdisks.Void(h, d.Spec.Decision) && d.Spec.Decision.UsedBy == "" {
			gone, d.Spec.Decision = d.Spec.Decision, nil
		}
	})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("taking the decision of the account's rule for new servers back failed: %w", err)
	case gone != nil:
		r.auditRule(ctx, h, audit.DisksDecisionRemoved, gone)
	}
	return nil
}

// auditRule records a decision of the account's rule for new servers, or that it
// ended, with the details of a person's.
func (r *HostReconciler) auditRule(ctx context.Context, h *v1alpha1.MeshiHost, event string, kept *v1alpha1.DiskDecision) {
	details := hostdisks.AuditDetails(kept)
	details["reason"], details["requestedBy"] = v1alpha1.ReasonNewServer, RequestedBy
	r.Options.Audit.Record(ctx, audit.Event{
		Event:   event,
		Outcome: audit.Success,
		Actor:   audit.SystemActor(auditActor),
		Target:  &audit.Target{Kind: "MeshiHost", Namespace: h.Namespace, Name: h.Name},
		Details: details,
	})
}

// askNew asks for the move of a new server whose old system the rule may erase. A
// person who asked for anything meanwhile wins, as in askReturn.
func (r *HostReconciler) askNew(ctx context.Context, h *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks, acct *v1alpha1.MeshiAccount) error {
	key, notes, now := client.ObjectKeyFromObject(h), r.Options.newcomers, r.now()
	req := operationRequest(v1alpha1.ActionAcquireRescue, now)
	req.Params, req.Reason = map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}, v1alpha1.ReasonNewServer
	// (the host's reconciler may run it before this returns)
	notes.asks(key, req.ID)
	why := ""
	added, err := requestWhile(ctx, r.patcher(), h, req, func(h *v1alpha1.MeshiHost) bool {
		if why = ""; v1alpha1.OperationActive(h) {
			return false
		}
		why = r.ownMoveStays(h, acct, req.Reason, req.ID, now)
		return why == ""
	})
	if added && err == nil {
		logf.FromContext(ctx).Info("a new server: meshi moves it to the rescue system", "operation", req.ID)
		return nil
	}
	if !added {
		notes.asks(key, "")
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	case why != "":
		return r.leave(ctx, h, d, why)
	}
	return nil
}

// newStays says why meshi does not move a new server by itself, besides what holds
// for each move of its own (ownMoveStays); "" where it does. id is that of the move,
// and "" before there is one.
func (r *HostReconciler) newStays(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, id string, now time.Time) string {
	free := v1alpha1.DisksFreeCondition(h)
	switch {
	case !v1alpha1.AsksForNewServers(acct):
		return leftOffAgain
	case !v1alpha1.CameNew(h):
		return nonEmpty(v1alpha1.ArrivalLeft(h), "it was none of the new servers any more")
	case h.Spec.Login != nil:
		return leftOwnLogin
	case h.Status.Waiting != nil:
		return "it was moved to the rescue system before"
	case free == nil || free.Reason != v1alpha1.DisksFreePolicy:
		return leftNoRule
	}
	return r.Options.unproven(h, id, now)
}

// asks notes the ID of the move that meshi asks for; "" where the request was not
// written.
func (c *newcomers) asks(key types.NamespacedName, id string) {
	c.change(key, func(n *newcomer) { n.asked = id })
}

// decides notes whether this meshi wrote the decision of the account's rule. One that is
// not there any more then, somebody took back.
func (c *newcomers) decides(key types.NamespacedName, wrote bool) {
	c.change(key, func(n *newcomer) { n.decided = wrote })
}

// unproven says why meshi does not know, now, that a server is new; "" where this
// meshi saw that itself. id is as in newStays.
func (o Options) unproven(h *v1alpha1.MeshiHost, id string, now time.Time) string {
	n, seen := o.newcomers.of(h)
	switch {
	case !seen:
		return o.leftAnew(h, now)
	case len(n.hostKeys) == 0:
		return "it had not proved that it is new"
	case now.Before(n.came):
		return leftFuture
	case now.Sub(n.came) > newHolds:
		return leftTime
	case id != "" && n.asked != id:
		return "it was not meshi that asked for this move"
	case id == "" && n.asked != "":
		return leftReplaced
	}
	return ""
}

// ruleHolds says why the decision of the account's rule does not let meshi move a
// new server any more, by that decision itself: a host does not follow it while a
// move waits, or is under way.
func (r *HostReconciler) ruleHolds(ctx context.Context, h *v1alpha1.MeshiHost) (string, error) {
	d, err := r.hostDisks(ctx, h)
	switch {
	case err != nil:
		return "", err
	case d != nil && d.Spec.Decision != nil && !v1alpha1.DecidedByRule(d.Spec.Decision):
		return v1alpha1.PersonText(d.Spec.Decision.By) + " decided about its disks", nil
	case hostdisks.Free(h, d, r.now()).Reason != v1alpha1.DisksFreePolicy:
		return nonEmpty(v1alpha1.ArrivalLeft(h), leftNoRule), nil
	}
	return "", nil
}

// beginNew makes sure, right before a move of a new server that has its turn
// starts, that the server still is one: it logs in once more, and looks at the disks
// again. nil: it is, and its host has what was found. Any other ends the move, before
// anything was touched; one that answers nothing now is looked at again, for
// returnWithin.
func (r *HostReconciler) beginNew(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest, w writer) *outcome {
	key, notes, start := client.ObjectKeyFromObject(h), r.Options.newcomers, r.now()
	n, seen := notes.of(h)
	if !seen {
		return &outcome{err: errors.New(r.Options.leftAnew(h, start))}
	}
	out, in := r.proves(ctx, h, acct, opReq.ID, n.hostKeys, w)
	now := r.now()
	switch {
	case out != nil && out.err == nil && !n.silent.IsZero() && now.Sub(n.silent) > returnWithin:
		return &outcome{err: errors.New(leftNoAnswer), mutate: out.mutate}
	case out != nil && out.err == nil:
		notes.change(key, func(n *newcomer) {
			if n.silent.IsZero() {
				n.silent = start
			}
		})
		out.mutate = nil
		return out
	}
	notes.change(key, func(n *newcomer) { n.silent = time.Time{} })
	if out != nil {
		return out
	}
	return r.keepProof(ctx, h, in, w)
}

// proves has a new server prove once more that nobody has used it, right before a move
// of meshi's own has its turn, and right before its system is asked to shut down: it
// logs in, and looks at the disks again. keys are the host keys of the system that
// proved it first, or that was shut down for the rescue system. out is nil where the
// login proves it, which says all that was found then. Else out.err is why it does not,
// and out.mutate what the host says of that; or the server did not let meshi in, which
// may pass (out.wait). The operation id need not run yet: w writes what the look found
// (writer).
func (r *HostReconciler) proves(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, id string, keys []string, w writer) (out *outcome, in *login) {
	switch twin, err := r.sameServer(ctx, h, acct); {
	case err != nil:
		return &outcome{message: "whether another account has the server too could not be read: " + oneLine(err.Error()), wait: returnLook}, nil
	case twin:
		return &outcome{err: errors.New(leftTwin)}, nil
	}
	loginCtx, cancel := context.WithTimeout(ctx, proofLimit)
	defer cancel()
	in, err := r.logIn(loginCtx, h, acct, inspect.ModeInspect, &v1alpha1.OperationRequest{ID: id}, w.disks)
	switch why := refusesNew(err); {
	case err != nil && why != "":
		return &outcome{err: errors.New(why), mutate: r.loginFailed(err).mutate}, nil
	case err != nil:
		return &outcome{
			message: "the server does not let meshi in now, and meshi restarts only one that proves that it is new: it looks again",
			mutate:  r.loginFailed(err).mutate, wait: returnLook,
		}, nil
	}
	if why := r.disproves(h, acct, in, keys); why != "" {
		return &outcome{err: errors.New(why), mutate: in.record}, nil
	}
	return nil, in
}

// disproves says why the login of proves does not show that a server is still new, or,
// of one that waited in the rescue system, that nobody has used its old system since it
// was new; "" where it does.
func (r *HostReconciler) disproves(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, in *login, keys []string) string {
	why := notByKey(h, in)
	switch {
	case why != "":
		return why
	case in.readings.InMemory:
		return leftInRescue
	case h.Status.Waiting != nil:
		why = nonEmpty(unused(in), onlyItsSystem(in))
	default:
		n, seen := r.Options.newcomers.of(h)
		if !seen {
			return r.Options.leftAnew(h, r.now())
		}
		why = provesNew(h, n, closedAt(acct), in)
	}
	if why == "" && !slices.Contains(keys, in.shown) {
		why = leftOtherSystem
	}
	return why
}

// keepProof writes what the login of proves found to the host. nil where the rule's
// decision covers that; any other ends the move, or leaves it to the process that has
// it by now (errTaken).
func (r *HostReconciler) keepProof(ctx context.Context, h *v1alpha1.MeshiHost, in *login, w writer) *outcome {
	err := r.writeFound(ctx, h, w, func(h *v1alpha1.MeshiHost, _ time.Time) { in.record(h) })
	if errors.Is(err, errTaken) {
		return &outcome{err: err}
	}
	if err != nil {
		return &outcome{message: "what the last look before the move found could not be written: " + oneLine(err.Error()), wait: returnLook}
	}
	if why := noRule(h); why != "" {
		return &outcome{err: errors.New(why)}
	}
	return nil
}

// writeFound writes what was found of a new server to its host, with w: errTaken where
// another process has it.
func (r *HostReconciler) writeFound(ctx context.Context, h *v1alpha1.MeshiHost, w writer, found func(h *v1alpha1.MeshiHost, now time.Time)) error {
	now := r.now()
	var change phaseChange
	phases := phasesOf(r.Client, h)
	held, err := w.host(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		found(h, now)
		change = phases.setPhase(h, now)
	})
	if err != nil {
		return err
	}
	if !held {
		return errTaken
	}
	recordPhaseEvent(r.Recorder, h, change)
	return nil
}

// noRule says why the decision of the account's rule does not cover what a new server
// has on its disks; "" where it does.
func noRule(h *v1alpha1.MeshiHost) string {
	if c := v1alpha1.DisksFreeCondition(h); !v1alpha1.CameNew(h) || c == nil || c.Reason != v1alpha1.DisksFreePolicy {
		return nonEmpty(v1alpha1.ArrivalLeft(h), leftNoRule)
	}
	return ""
}

// provesStill has a new server prove once more, right before a move of meshi's own asks
// its system to shut down, that nobody has used it: an ISP that refuses requests for
// their number keeps a move waiting for up to an hour since it began. ok false: out is
// how the run of the step ended. The server is a person's then, unless it does not let
// meshi in for now.
func (t *rescueTrip) provesStill(ctx context.Context) (out stepOutcome, ok bool) {
	h, r := t.s.host, t.s.r
	if !t.own() || !v1alpha1.CameNew(h) {
		return stepOutcome{}, true
	}
	var keys []string
	if old := t.rec.before(); old != nil {
		keys = old.OwnKeys
	} else if n, seen := r.Options.newcomers.of(h); seen {
		keys = n.hostKeys
	}
	w := t.s.writer()
	not, in := r.proves(ctx, h, t.s.account, t.s.id, keys, w)
	if not == nil {
		t.proven, t.rec.Shut.OwnLogins = &in.age.Asked, in.logins
		not = r.keepProof(ctx, h, in, w)
	}
	switch {
	case not == nil:
		return stepOutcome{}, true
	case t.s.taken:
		return stepFailed(errTaken), false
	case not.err == nil:
		out = stepAgain(slowLook).with(t.checkpoint(), not.message)
		out.mutate = not.mutate
		return out, false
	}
	why := not.err.Error()
	err := r.writeFound(ctx, h, w, func(h *v1alpha1.MeshiHost, now time.Time) {
		if not.mutate != nil {
			not.mutate(h)
		}
		leaveNew(h, why, now)
	})
	if err != nil {
		return stepFailed(err), false
	}
	return stepFailed(&endMessage{text: "meshi does not shut " + v1alpha1.Title(h) + " down by itself: " + why + "; it runs on"}), false
}

// provenNow says whether what provesStill found still counts as the request to shut down
// goes out; always for a server that it does not ask. Where the machine that meshi runs on
// was suspended since then, the clock that Go measures a time with stood still. The time
// of day (Round) went on, but somebody may have set that back. So both have to say so.
func (t *rescueTrip) provenNow() bool {
	if t.proven == nil {
		return true
	}
	now := t.s.r.now()
	byDay := now.Round(0).Sub(*t.proven)
	return now.Sub(*t.proven) <= proofHolds && byDay <= proofHolds && byDay >= 0
}

// sameServer says whether another account that this meshi has, in any namespace,
// has the same server of the same ISP.
func (r *HostReconciler) sameServer(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) (bool, error) {
	var hosts v1alpha1.MeshiHostList
	// read only
	if err := r.List(ctx, &hosts, client.UnsafeDisableDeepCopy); err != nil {
		return false, err
	}
	for i := range hosts.Items {
		o := &hosts.Items[i]
		if o.Spec.ServerID == h.Spec.ServerID && accountOf(o) != accountOf(h) && sameISP(o, acct) {
			return true, nil
		}
	}
	return false, nil
}

// takesNew says whether the operation is a move of a new server, which nobody asked
// for.
func (t *rescueTrip) takesNew() bool {
	op := t.s.op()
	return op != nil && v1alpha1.IsNewServerMove(op.Action, op.RequestedBy, op.Reason)
}

// own says whether nobody asked for the operation: a move back, or one of a new
// server.
func (t *rescueTrip) own() bool {
	op := t.s.op()
	return op != nil && v1alpha1.IsOwnMove(op.Action, op.RequestedBy)
}

// stillNew makes sure, right before a new server is asked to shut down, that it
// shows the very system that proved that it is new: keys and runs are what
// lookRunning found.
func (t *rescueTrip) stillNew(keys []string, runs runningSystem) error {
	n, seen := t.s.r.Options.newcomers.of(t.s.host)
	if seen && runs == runsSystem && slices.ContainsFunc(keys, func(fp string) bool { return slices.Contains(n.hostKeys, fp) }) {
		return nil
	}
	what := "shows another system now than the one that proved that it is new"
	if len(keys) == 0 {
		what = "does not show now which system it runs"
	}
	return &endMessage{text: v1alpha1.Title(t.s.host) + " " + what + ", and meshi shuts down no other by itself: it runs on"}
}
