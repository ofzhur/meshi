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
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// This file holds how meshi moves a server back by itself that waited in the
// ISP's rescue system, restarted, and runs its old system again (docs/design.md,
// "Back after a restart"): when it does, and what keeps it from that. Nobody
// asked for this restart, so that everything here says no where anything is
// open: the server runs on then, and a person decides.
//
// The rules are asked four times: in the look of the loop that finds the restart
// (writeWaiting), on the copy of the host that the request is written to
// (askReturn), on the copy that the move's start is written to (startSteps),
// and with each record of the move until the server was asked to shut down
// (ownGuard). Right before that, and before a reset, the server has to show
// a host key of the very system that was shut down for the rescue system
// (runsTheSame). The moves of new servers, which nobody asks for either, go the
// same way (ownMoveStays, new_servers.go).

const (
	returnWithin = v1alpha1.ReturnSeen
	// returnLook is how soon a move back that had its turn looks again at a server
	// that answered nothing.
	returnLook = time.Minute
)

// Of a server that restarted, after ownRunsText.
const (
	notBackText       = "; meshi does not move it back: "
	backFailedText    = "; meshi did not get it back into the rescue system: the host's history says why"
	backCancelledText = "; somebody cancelled the move back that meshi had asked for"
)

// inUseAgain ends what is said where nobody knows what became of the server
// since meshi saw it wait.
const inUseAgain = ", and it may be in use again"

// returnNotes is what this meshi has seen itself of the servers that wait, in
// memory. The hosts say when a server was last found waiting (status.waiting.
// readyAt), but not that this still means anything: a database that was put
// back, or copied to another machine, and a cluster that was restored say so
// too, and so does the clock's word after it was set. So meshi moves back only a
// server that it found waiting since it started, and that nobody took out of its
// hands since.
type returnNotes struct {
	mu sync.Mutex
	of map[types.NamespacedName]*returnNote
}

// returnNote is that of one host.
type returnNote struct {
	account types.NamespacedName
	// seen is when the server was found ready in the rescue system that shows
	// hostKey; zero since gone, which says what happened then, at goneAt.
	seen    time.Time
	hostKey string
	gone    string
	goneAt  time.Time
	// asked is the ID of the move back that this meshi asked for since.
	asked string
	// logins is status.waiting.ownLogins with those of meshi's since, of a new server
	// that restarted.
	logins string
	// began are the moves back that this meshi began, which status.waiting.returns
	// has too: these go by the time that passed, whatever the clock is set to.
	began []time.Time
}

// saw notes that a look which began at from found the host's server ready in
// the rescue system. One that began before the server was taken out of meshi's
// hands says nothing.
func (c *returnNotes) saw(h *v1alpha1.MeshiHost, from, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.of[client.ObjectKeyFromObject(h)]; n == nil || !from.Before(n.goneAt) {
		c.ready(h, now)
	}
}

// sawIdle notes that a look found the host's server ready there while it was not
// meshi's to move back, since what.
func (c *returnNotes) sawIdle(h *v1alpha1.MeshiHost, what string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := client.ObjectKeyFromObject(h)
	n := c.of[key]
	if n == nil {
		n = &returnNote{account: accountOf(h), gone: what}
		c.set(key, n)
	}
	n.forget(what, now)
}

// moved notes that a move made the server ready there.
func (c *returnNotes) moved(h *v1alpha1.MeshiHost, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ready(h, now)
}

func (c *returnNotes) ready(h *v1alpha1.MeshiHost, now time.Time) {
	key := client.ObjectKeyFromObject(h)
	next := &returnNote{account: accountOf(h), seen: now, hostKey: h.Status.Waiting.HostKey}
	if n := c.of[key]; n != nil && len(h.Status.Waiting.Returns) > 0 {
		next.began = n.began
	}
	c.set(key, next)
}

func (c *returnNotes) set(key types.NamespacedName, n *returnNote) {
	if c.of == nil {
		c.of = map[types.NamespacedName]*returnNote{}
	}
	c.of[key] = n
}

// forget has a server count as one that this meshi has not seen wait, since what.
func (c *returnNotes) forget(key types.NamespacedName, what string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.of[key]; n != nil {
		n.forget(what, now)
	}
}

func (n *returnNote) forget(what string, now time.Time) {
	n.goneAt = now
	if !n.seen.IsZero() {
		n.seen, n.gone, n.asked = time.Time{}, what, ""
	}
}

// forgetAll is forget for the hosts of an account.
func (c *returnNotes) forgetAll(account types.NamespacedName, what string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.of {
		if n.account == account {
			n.forget(what, now)
		}
	}
}

// drop ends the note of a host that is gone.
func (c *returnNotes) drop(key types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.of, key)
}

// asks notes the ID of the move back that meshi asks for; "" where the request
// was not written.
func (c *returnNotes) asks(key types.NamespacedName, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.of[key]; n != nil {
		n.asked = id
	}
}

// ownLogins stands for the logins that the log of a new server's old system has, as far
// as meshi knows them as its own; "" where it knows none.
func (c *returnNotes) ownLogins(h *v1alpha1.MeshiHost) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.of[client.ObjectKeyFromObject(h)]; n != nil && n.logins != "" {
		return n.logins
	}
	return h.Status.Waiting.OwnLogins
}

// loggedIn notes them after another login of meshi's.
func (c *returnNotes) loggedIn(key types.NamespacedName, logins string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.of[key]; n != nil {
		n.logins = logins
	}
}

// begins notes that a move back began.
func (c *returnNotes) begins(key types.NamespacedName, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.of[key]; n != nil {
		n.began = append(slices.DeleteFunc(n.began, func(at time.Time) bool { return now.Sub(at) >= v1alpha1.ReturnsWithin }), now)
	}
}

// recent is how many moves back of a host this meshi began less than
// v1alpha1.ReturnsWithin ago.
func (c *returnNotes) recent(key types.NamespacedName, now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.of[key]
	if n == nil {
		return 0
	}
	return len(slices.DeleteFunc(slices.Clone(n.began), func(at time.Time) bool { return now.Sub(at) >= v1alpha1.ReturnsWithin }))
}

// unseen says why it does not count that the host says when its server was last
// found waiting; "" where this meshi saw that itself. id is that of the move back
// which is under way or asked for, and "" before there is one.
func (c *returnNotes) unseen(h *v1alpha1.MeshiHost, id string, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	const notSince = "meshi has not seen it wait there since "
	switch n := c.of[client.ObjectKeyFromObject(h)]; {
	case n == nil:
		return notSince + "it started" + inUseAgain
	case n.seen.IsZero():
		return notSince + n.gone + inUseAgain
	case n.hostKey != h.Status.Waiting.HostKey:
		return notSince + "somebody moved it" + inUseAgain
	case now.Before(n.seen), now.Sub(n.seen) > returnWithin:
		return "meshi last saw it wait there " + v1alpha1.AgoText(n.seen, now) + inUseAgain
	case id != "" && n.asked != id:
		return "it was not meshi that asked for this move"
	case id == "" && n.asked != "":
		// (it was withdrawn before the host controller had recorded it)
		return "somebody withdrew the move back that it had asked for"
	}
	return ""
}

// notMeshis says why a server is not meshi's to restart by itself, as its host
// and its account are now; "" where it is. It says it as something that was so: the
// host goes on saying it when that is over, as meshi has to see the server wait
// again then. acct is nil where it is gone.
func notMeshis(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) string {
	if why := accountForbids(acct); why != "" {
		return why
	}
	return hostForbids(h)
}

// ownMoveStays says why meshi does not make a move that nobody asked for, or not any
// more: the one that is for reason (v1alpha1.ReasonRestarted, ReasonNewServer) of a
// host as it is now, with its account; "" where it does. id is that of the move that
// is asked for, or runs, and "" before there is one. All that starts such a move, or
// goes on with one, asks here.
func (r *HostReconciler) ownMoveStays(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, reason, id string, now time.Time) string {
	if why := notMeshis(h, acct); why != "" {
		return why
	}
	if why := v1alpha1.RescueProblem(h, acct); why != "" {
		return why
	}
	if reason == v1alpha1.ReasonNewServer {
		return r.newStays(h, acct, id, now)
	}
	return r.returnStays(h, id, now)
}

func accountForbids(acct *v1alpha1.MeshiAccount) string {
	switch {
	case acct == nil || !acct.DeletionTimestamp.IsZero():
		return "its account was deleted"
	case acct.Spec.Paused:
		return "the account was paused"
	case !v1alpha1.RescueRequired(acct):
		return "the account did not have its servers wait in the rescue system"
	}
	return ""
}

func hostForbids(h *v1alpha1.MeshiHost) string {
	switch c := h.Spec.ConsumerRef; {
	case isArchived(h):
		return "its host was archived"
	case !h.DeletionTimestamp.IsZero():
		return "its host was deleted"
	case meta.IsStatusConditionFalse(h.Status.Conditions, v1alpha1.ConditionListed):
		return "the ISP's account did not list it"
	case c != nil:
		return fmt.Sprintf("its host was claimed by %s %s/%s", c.Kind, c.Namespace, c.Name)
	case v1alpha1.IsHeld(h) && h.Spec.Hold.Reason == v1alpha1.HoldInUse:
		return v1alpha1.PersonText(h.Spec.Hold.By) + " had left it alone"
	case v1alpha1.IsHeld(h):
		return "its host was held by " + v1alpha1.PersonText(h.Spec.Hold.By)
	case h.Spec.Maintenance:
		return "its host was in maintenance"
	case saysKept(h):
		return keptText
	}
	return ""
}

// keptText is why a server whose data a person decided to keep is not moved back:
// its own system runs again with data that somebody wants, and a move could find
// somebody at work there. The install that keeps the data can start from that system
// as it is, and shuts it down cleanly itself. A person may move the server.
const keptText = "its data was to be kept"

// saysKept says whether a host says that its server's data is to be kept, also
// where that decision ran out since, or no longer fits the disks.
func saysKept(h *v1alpha1.MeshiHost) bool {
	d, free := h.Status.Disks, v1alpha1.DisksFreeCondition(h)
	return d != nil && d.Way == v1alpha1.DisksWayKeep || free != nil && free.Reason == v1alpha1.DisksFreeKeepsData
}

// kept is what hostForbids says of the decision about a server's disks, by that
// decision itself: a host does not follow it while a move waits, or is under way.
func (r *HostReconciler) kept(ctx context.Context, h *v1alpha1.MeshiHost) (string, error) {
	d, err := r.hostDisks(ctx, h)
	if err != nil || d == nil || !hostdisks.KeptForOwn(d.Spec.Decision) {
		return "", err
	}
	return keptText, nil
}

// longAgo says why a server may be in use again since it was last found waiting;
// "" where it was a short while ago, and this meshi saw it (unseen). For as long as
// moves back are counted, none begins after the database lost its last changes: some
// that began may be among them, and that a person had claimed the server, held it or
// decided about its disks. The host does not say so any more, and that person may not
// have seen that yet.
func (r *HostReconciler) longAgo(h *v1alpha1.MeshiHost, id string, now time.Time) string {
	switch w := h.Status.Waiting; {
	case w == nil || w.ReadyAt == nil:
		return "nothing says when meshi last saw it wait there" + inUseAgain
	case now.Before(w.ReadyAt.Time):
		return "the clock was set back since meshi last saw it wait there" + inUseAgain
	case now.Sub(w.ReadyAt.Time) > returnWithin:
		return "meshi last saw it wait there " + v1alpha1.AgoText(w.ReadyAt.Time, now) + inUseAgain
	}
	if at, lost := r.Options.lostChanges(now.Add(-v1alpha1.ReturnsWithin)); lost {
		return lostText(at, now) + ", and with them perhaps what somebody decided about this server"
	}
	return r.Options.returns.unseen(h, id, now)
}

// notBack says why meshi does not move a server back whose old system runs again;
// "" where it does (ownMoveStays). That the old system runs is the look's to say
// (waitingLook.old).
func (r *HostReconciler) notBack(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, id string, now time.Time) string {
	return r.ownMoveStays(h, acct, v1alpha1.ReasonRestarted, id, now)
}

// returnStays is what ownMoveStays says of a move back, besides what holds for each
// move of meshi's own.
func (r *HostReconciler) returnStays(h *v1alpha1.MeshiHost, id string, now time.Time) string {
	if why := r.longAgo(h, id, now); why != "" {
		return why
	}
	if max(h.Status.Waiting.RecentReturns(now), r.Options.returns.recent(client.ObjectKeyFromObject(h), now)) >= v1alpha1.MaxReturns {
		return fmt.Sprintf("it did so %d times within %d hours, and the server goes on restarting", v1alpha1.MaxReturns, int(v1alpha1.ReturnsWithin/time.Hour))
	}
	return ""
}

// notOldText is why a server that its own system runs on is not moved back where
// that did not show a host key of the one that was shut down.
const notOldText = "it did not see this system's host keys as it shut the server down for the rescue system"

// judge is what the host says, after ownRunsText, of a server that waited in the
// rescue system and runs its old system again, as a look of the loop just found:
// why meshi does not move it back. "" where it does, and where that is no question:
// the account never asked for it, or a move is asked for already.
func (r *HostReconciler) judge(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, look *waitingLook, now time.Time) string {
	if acct == nil || !v1alpha1.RescueRequired(acct) || v1alpha1.OperationActive(h) {
		return ""
	}
	why := r.notBack(h, acct, "", now)
	if why == "" && !look.old {
		why = notOldText
	}
	if why == "" {
		return ""
	}
	return notBackText + why
}

// ownRunsAgain says whether status.waiting says that the server restarted, and
// nothing yet of what becomes of it: nobody asked for that restart, and nobody for
// anything since.
func ownRunsAgain(w *v1alpha1.HostWaiting) bool {
	return w != nil && w.State == v1alpha1.WaitingNotThere && w.Runs == "" && w.By == "" && w.Message == ownRunsText
}

// toJudge says whether the loop looks at a server that restarted, as nobody has
// decided yet whether meshi moves it back: something else than the loop found it,
// as an inspection, or the request could not be written. The host says then why
// meshi does not move it, or meshi does.
func (r *HostReconciler) toJudge(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) bool {
	return acct != nil && v1alpha1.RescueRequired(acct) && v1alpha1.ReturnOpen(h, r.now())
}

// askReturn asks for the move back of a server whose old system runs again, as
// the loop just found and wrote. A person who asked for anything meanwhile, or
// took the server out of meshi's hands, wins: the request is written to a copy of
// the host that has neither.
func (r *HostReconciler) askReturn(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, now time.Time) error {
	key, notes := client.ObjectKeyFromObject(h), r.Options.returns
	req := operationRequest(v1alpha1.ActionAcquireRescue, now)
	req.Params, req.Reason = map[string]string{v1alpha1.ParamThen: v1alpha1.ThenWait}, v1alpha1.ReasonRestarted
	// (the host's reconciler may run it before this returns)
	notes.asks(key, req.ID)
	why := ""
	added, err := requestWhile(ctx, r.patcher(), h, req, func(h *v1alpha1.MeshiHost) bool {
		if why = ""; !ownRunsAgain(h.Status.Waiting) || v1alpha1.OperationActive(h) {
			return false
		}
		why = r.notBack(h, acct, req.ID, now)
		return why == ""
	})
	if !added {
		notes.asks(key, "")
	}
	switch {
	case err != nil:
		return err
	case added:
		logf.FromContext(ctx).Info("the server waited in the rescue system, restarted, and its old system runs: meshi moves it back", "operation", req.ID)
		return nil
	}
	notes.forget(key, "somebody asked for something else", now)
	if why == "" {
		return nil
	}
	phases := phasesOf(r.Client, h)
	return patchStatus(ctx, phases.with(r.patcher()), h, func(h *v1alpha1.MeshiHost) {
		if v1alpha1.OperationActive(h) {
			return // (that says what becomes of the server)
		}
		staysOut(h, notBackText+why)
		phases.setPhase(h, now)
	})
}

// staysOut writes what became of the move back of a server whose old system runs
// again.
func staysOut(h *v1alpha1.MeshiHost, what string) {
	if w := h.Status.Waiting; w != nil && w.State == v1alpha1.WaitingNotThere && w.Runs == "" && strings.HasPrefix(w.Message, ownRunsText) {
		w.Message = cutBytes(ownRunsText+what, v1alpha1.MaxWaitingMessage)
	}
}

// beginReturn makes sure, right before a move back that has its turn starts,
// that the server runs its old system still, and nothing else. nil: it does. Any
// other ends the move, before anything was touched; one that answers nothing now
// is looked at again, for as long as it may be moved at all (longAgo).
func (r *HostReconciler) beginReturn(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest, w writer) *outcome {
	switch twin, err := r.twin(ctx, h, acct); {
	case err != nil:
		return &outcome{message: "whether another account has the server too could not be read: " + oneLine(err.Error()), wait: returnLook}
	case twin != nil:
		return &outcome{err: fmt.Errorf("account %s has the same server, as host %s, and it may be in use there", twin.Spec.AccountRef.Name, twin.Name)}
	}
	look := r.lookWaiting(ctx, h, acct)
	look.close()
	now := r.now()
	switch look.found {
	case foundOther:
		if look.old && v1alpha1.CameNew(h) {
			return r.beginNewAgain(ctx, h, acct, opReq, w)
		}
		if look.old {
			return nil
		}
		why := look.why
		if why == ownRunsText {
			why = notOldText
		}
		return &outcome{err: errors.New(why), mutate: func(h *v1alpha1.MeshiHost) { look.apply(h, now) }}
	case foundSilent, foundNothing:
		return &outcome{message: "the server answers nothing now, and meshi moves back only one that shows its own system: it looks again", wait: returnLook}
	}
	return &outcome{err: errors.New("it does not run its own system any more"), mutate: func(h *v1alpha1.MeshiHost) { look.apply(h, now) }}
}

// beginNewAgain is beginReturn for a new server, whose disks the account's rule still
// lets be erased: that holds only as long as nobody uses its old system, which has to
// prove that as it did before the first move (proves). One that does not is a person's.
func (r *HostReconciler) beginNewAgain(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest, w writer) *outcome {
	out, in := r.proves(ctx, h, acct, opReq.ID, h.Status.Waiting.OwnKeys, w)
	if out == nil {
		out = r.keepProof(ctx, h, in, w)
	}
	if out == nil {
		return nil
	}
	if out.err == nil {
		out.mutate = nil
		return out
	}
	found, why, now := out.mutate, out.err.Error(), r.now()
	out.mutate = func(h *v1alpha1.MeshiHost) {
		if found != nil {
			found(h)
		}
		leaveNew(h, why, now)
	}
	return out
}

// begin makes sure, right before a move of meshi's own that has its turn starts, that
// the server is still as it was as meshi asked for the move: beginReturn, or
// beginNew. What it finds it writes with w.
func (r *HostReconciler) begin(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest, w writer) *outcome {
	if opReq.Reason == v1alpha1.ReasonNewServer {
		return r.beginNew(ctx, h, acct, opReq, w)
	}
	return r.beginReturn(ctx, h, acct, opReq, w)
}

// ownDecision says why the decision about a server's disks keeps meshi from a move of
// its own, by that decision itself: kept, or ruleHolds.
func (r *HostReconciler) ownDecision(ctx context.Context, h *v1alpha1.MeshiHost, reason string) (string, error) {
	if reason == v1alpha1.ReasonNewServer {
		return r.ruleHolds(ctx, h)
	}
	return r.kept(ctx, h)
}

// putsOff ends a move of meshi's own that does not begin now, as out says (begin), or
// has it look at its server again, without a turn until that answers. Another process
// may have had the move meanwhile: decided is the record that this one went by.
func (r *HostReconciler) putsOff(ctx context.Context, h *v1alpha1.MeshiHost, value string, opReq *v1alpha1.OperationRequest, decided *v1alpha1.OperationStatus, out outcome) (ctrl.Result, error) {
	if errors.Is(out.err, errTaken) {
		return r.standAside(ctx, h), nil
	}
	out.over = decided
	if out.err != nil {
		r.Options.moves.answers(opReq.ID)
		return r.endOwn(ctx, h, value, opReq, out)
	}
	r.Options.moves.putOff(opReq.ID, r.now())
	return r.wait(ctx, h, opReq, out)
}

// twin is the host of the same server in another account of the namespace, nil
// where there is none: the same account of an ISP can be there twice. What somebody
// did with the server there, its host here does not say.
func (r *HostReconciler) twin(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) (*v1alpha1.MeshiHost, error) {
	var hosts v1alpha1.MeshiHostList
	// read only
	if err := r.List(ctx, &hosts, client.InNamespace(h.Namespace), client.UnsafeDisableDeepCopy); err != nil {
		return nil, err
	}
	for i := range hosts.Items {
		o := &hosts.Items[i]
		if o.Spec.ServerID != h.Spec.ServerID || o.Spec.AccountRef.Name == acct.Name {
			continue
		}
		var other v1alpha1.MeshiAccount
		switch err := r.Get(ctx, accountOf(o), &other); {
		case apierrors.IsNotFound(err):
			// (what is left of an account that was removed)
		case err != nil:
			return nil, err
		case other.Spec.Type == acct.Spec.Type:
			return o, nil
		}
	}
	return nil, nil
}

// endOwn ends a move of meshi's own that did not begin: out says why. Nothing was sent
// to the ISP.
func (r *HostReconciler) endOwn(ctx context.Context, h *v1alpha1.MeshiHost, value string, opReq *v1alpha1.OperationRequest, out outcome) (ctrl.Result, error) {
	why, before := out.err.Error(), out.mutate
	if opReq.Reason == v1alpha1.ReasonNewServer {
		out.err = errors.New("meshi does not move " + v1alpha1.Title(h) + " by itself: " + why)
		out.mutate = func(h *v1alpha1.MeshiHost) {
			if before != nil {
				before(h)
			}
			leaveNew(h, why, r.now())
		}
		return r.finish(ctx, h, value, opReq, nil, out)
	}
	r.Options.returns.forget(client.ObjectKeyFromObject(h), "its last move back did not begin", r.now())
	out.err = errors.New("meshi does not move " + v1alpha1.Title(h) + " back: " + why)
	out.mutate = func(h *v1alpha1.MeshiHost) {
		if before != nil {
			before(h)
		}
		if ownRunsAgain(h.Status.Waiting) {
			staysOut(h, notBackText+why)
		}
	}
	return r.finish(ctx, h, value, opReq, nil, out)
}

// ownGuard refuses the records of a move of meshi's own, on the copy of the host that
// they are written to, once it is not meshi's to make any more: until the server
// was asked to shut down that is whatever keeps meshi from such a move
// (ownMoveStays); from then on, until the server starts into the rescue system, that
// somebody took it out of meshi's hands. The operation ends then, and its cleanup
// starts the server's own system again where that went down.
func (r *HostReconciler) ownGuard(ctx context.Context, reason, id string) func(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) error {
	return func(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) error {
		cp, err := readRescueAcquisition(h.Status.LastOperation.Checkpoint)
		if err != nil || cp.ResetAt != nil {
			return err
		}
		now, what := r.now(), "the move back of "+v1alpha1.Title(h)
		why := notMeshis(h, acct)
		if reason == v1alpha1.ReasonNewServer {
			what = "moving " + v1alpha1.Title(h) + " by itself"
			if why == "" && !v1alpha1.AsksForNewServers(acct) {
				why = leftOffAgain
			}
			if why == "" && !cp.pressed() {
				why = r.newStays(h, acct, id, now)
			}
		} else if why == "" && !cp.pressed() {
			why = r.longAgo(h, id, now)
		}
		if why == "" {
			if why, err = r.ownDecision(ctx, h, reason); err != nil {
				return err
			}
		}
		if why != "" {
			return &endMessage{text: "meshi stopped " + what + ": " + why}
		}
		return nil
	}
}

// returns says whether the operation is a move back, which nobody asked for.
func (t *rescueTrip) returns() bool {
	op := t.s.op()
	return op != nil && v1alpha1.IsReturn(op.Action, op.RequestedBy, op.Reason)
}

// isOffText is why a move of meshi's own does not start a server that is off.
func (t *rescueTrip) isOffText() error {
	return &endMessage{text: v1alpha1.Title(t.s.host) + " is off, and meshi starts no server by itself that somebody may have switched off"}
}

// runsTheSame makes sure, right before a move of meshi's own asks the server's system
// to shut down, or a move back resets the server, that this is the very system that
// was shut down for the rescue system, or that proved that the server is new
// (stillNew): keys and runs are what lookRunning found. nil for any other operation.
func (t *rescueTrip) runsTheSame(keys []string, runs runningSystem) error {
	switch {
	case !t.own():
		return nil
	case t.takesNew():
		return t.stillNew(keys, runs)
	}
	if old := t.rec.before(); old != nil && runs == runsSystem && slices.ContainsFunc(keys, func(fp string) bool { return slices.Contains(old.OwnKeys, fp) }) {
		return nil
	}
	what := "shows another system now than the one that was shut down for the rescue system"
	if len(keys) == 0 {
		what = "does not show now which system it runs"
	}
	return &endMessage{text: v1alpha1.Title(t.s.host) + " " + what + ", and meshi moves back no other: it runs on"}
}

// mayCutOld says whether a move of meshi's own may ask the server once more to shut
// down, or a move back reset it: it still shows its old system (runsTheSame), and this
// meshi saw it wait (longAgo). Always for any other operation.
func (t *rescueTrip) mayCutOld(ctx context.Context) error {
	if !t.own() {
		return nil
	}
	if err := t.runsTheSame(t.lookRunning(ctx)); err != nil || t.takesNew() {
		return err
	}
	if why := t.s.r.longAgo(t.s.host, t.s.id, t.s.r.now()); why != "" {
		return &endMessage{text: "meshi does not reset " + v1alpha1.Title(t.s.host) + ": " + why}
	}
	return nil
}

// somebodysRescue says of a move of meshi's own whose server runs a rescue system that shows
// this key whether that may be another one than the one that the move armed, or
// started, at at: the provider reported another host key, or none, and it is long
// ago. Whoever started that one uses it.
func (t *rescueTrip) somebodysRescue(key ssh.PublicKey, at *metav1.Time) bool {
	return t.own() && !t.reported(key) && passed(at, returnWithin, t.s.r.now())
}

// returnEnded writes what became of a server whose move back did not go through,
// where its old system runs on, or again. NotThere is the end of it for meshi: a
// person decides.
func returnEnded(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus) {
	if !v1alpha1.IsReturn(op.Action, op.RequestedBy, op.Reason) || op.State != v1alpha1.OperationFailed {
		return
	}
	what := backFailedText
	if cancelled(op) {
		what = backCancelledText
	}
	staysOut(h, what)
}

// returnTaken writes, once somebody withdrew a request of a person, why meshi does
// not move the server back that restarted before that: as they asked for something, it
// may be in use again. The loop would say so with its next look, and the host would
// promise until then that meshi may move it back.
func (r *HostReconciler) returnTaken(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, op *v1alpha1.OperationStatus, now time.Time) {
	info, _ := lookupAction(op.Action)
	if v1alpha1.IsOwnMove(op.Action, op.RequestedBy) || !takesServer(info, op.Action) || acct == nil || !v1alpha1.RescueRequired(acct) || !ownRunsAgain(h.Status.Waiting) {
		return
	}
	if why := r.notBack(h, acct, "", now); why != "" {
		staysOut(h, notBackText+why)
	}
}

// takesServer says whether an operation does something to a server, after which
// its old system may be in somebody's use.
func takesServer(info v1alpha1.ActionInfo, action string) bool {
	return info.MultiStep() || v1alpha1.IsPowerAction(action)
}

// mindReturns forgets that this meshi saw a server wait which was taken out of its
// hands since, as its host says now. (What the account says: AccountReconciler, and
// the loop's list.)
func (r *HostReconciler) mindReturns(h *v1alpha1.MeshiHost) {
	if why := hostForbids(h); why != "" {
		r.Options.returns.forget(client.ObjectKeyFromObject(h), why, r.now())
	}
}

// mindLeft forgets that this meshi saw a server wait of which a look found since
// that it left the rescue system for something else than its old system, or that it
// is not ready there: somebody started another one, or switched it off, or changed
// the account's key. That the old one runs again later is no restart then that
// nobody asked for.
func (r *HostReconciler) mindLeft(h *v1alpha1.MeshiHost) {
	if w := h.Status.Waiting; w != nil && w.State == v1alpha1.WaitingNotThere && w.By == "" && (w.Runs != "" || !strings.HasPrefix(w.Message, ownRunsText)) {
		r.Options.returns.forget(client.ObjectKeyFromObject(h), "a look found it out of there, or not ready", r.now())
	}
}
