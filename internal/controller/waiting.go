// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"hash/fnv"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds what meshi knows of a server that waits in the ISP's
// rescue system (status.waiting, docs/hosts.md): one look that says whether
// it is still there, the writes of what a look or an operation says of it,
// and the loop that looks at every such server from time to time. The loop
// has workers of its own, sends nothing to the ISP and changes nothing on a
// server. How a server comes to wait there is stay.go's.

// Event reasons of a server that waits in the rescue system, named after the
// types of its history entries.
const (
	EventInRescue   = v1alpha1.HistoryInRescue
	EventLeftRescue = v1alpha1.HistoryLeftRescue
)

const (
	// waitingEvery is how often the loop looks at a server that waits.
	waitingEvery = 10 * time.Minute
	// waitingWorkers is how many servers the loop looks at at once.
	waitingWorkers = 4
	// waitingLimit is how long one look at a server may take.
	waitingLimit = 15 * time.Second
	// waitingList is how often the loop reads which hosts there are.
	waitingList = time.Minute
	// waitingIdle is how soon a worker that found nothing to do looks again.
	waitingIdle = 5 * time.Second
	// waitingTries looks in a row without an answer, within waitingWithin,
	// make a server one that does not answer; waitingAgain is the time
	// between them.
	waitingTries  = 3
	waitingWithin = 5 * time.Minute
	waitingAgain  = time.Minute
	// readyWrite is how old status.waiting.readyAt grows before a look that
	// changes nothing else writes it anew.
	readyWrite = 30 * time.Minute
	// waitingRepeat is how long an entry of the history about the waiting is
	// not repeated: a server that comes and goes with a bad network would
	// fill the history within a day.
	waitingRepeat = 24 * time.Hour
)

// What status.waiting says of a server.
const (
	readyText       = "ready in the rescue system"
	readyAgainText  = "it answers again: ready in the rescue system"
	readyFoundText  = "a check found it ready in the rescue system"
	silentText      = "nothing answers there: it may be off, or out of meshi's reach"
	ownRunsText     = "it restarted: its own system runs again"
	strangerText    = "it runs a system that meshi did not see before"
	refusedText     = "it still runs that rescue system, which refuses the account's key now"
	otherKeyText    = "the account has another key now: the rescue system there lets the old one in until the server restarts"
	noPinnedKeyText = "meshi has no record of the rescue system that it was left in"
	wasOffText      = "it was off: the rescue system went with its power"
	leftThereText   = "it is in the rescue system that an operation left it in: " + notReadyThere
	// notReadyThere is what a person does with a server in a rescue system that
	// nobody made ready.
	notReadyThere = "make it ready again, or start it from its disks"
	// checkAgain ends what is said where the server may wait there still.
	checkAgain = "check again whether it still waits"
	// lookAtIt ends what is said of a system that nobody could ask what it runs
	// from: it refuses the login, or gives no answer to that.
	lookAtIt    = ": look at it, and check again"
	unaskedText = "it runs a system that meshi does not know and that does not let meshi in" + lookAtIt
	unsureText  = "it runs a system that meshi does not know and that did not say what it runs from" + lookAtIt
	// closedText is said of one that shows no host key.
	closedText = "a system runs there that takes no SSH connection, and nobody knows which" + lookAtIt
	// earlyText is said of one that answers while a restart may be under way.
	earlyText = "a system that meshi does not know answers there: check again in 5 minutes"
	// offNow is in each message that holds only as long as the server is off
	// (saysOff), and startedText follows it.
	offNow      = "it is off"
	startedText = "it was switched on since: it starts from its disks"
	// leftOffThere ends what is said where an operation left the server off.
	leftOffThere = offNow + ": switch it on, or have it wait there again"
)

// waitingFound is what a look at a server that was left in the rescue system
// came to.
type waitingFound int

const (
	// foundNothing: the look did not get as far as the server, or the
	// account's key could not be read; it says nothing of the server.
	foundNothing waitingFound = iota
	// foundSilent: nothing answered, or what did showed no host key.
	foundSilent
	// foundThere: a rescue system that it was left in let meshi in.
	foundThere
	// foundLocked: that rescue system runs, and meshi does not get in.
	foundLocked
	// foundKeyless: that rescue system runs, and the account's Secret holds
	// no key that meshi could log in with now.
	foundKeyless
	// foundUnasked: a system runs there that meshi does not know, and that nobody
	// could ask what it runs from, where an operation may have left the server in
	// a rescue system that it did not see.
	foundUnasked
	// foundOther: another system runs there.
	foundOther
)

// waitingLook is one look at a server that was left in the rescue system.
type waitingLook struct {
	// at is what the host's status.waiting said when the look began.
	at    *v1alpha1.HostWaiting
	found waitingFound
	// why says what was found, for foundLocked, foundKeyless, foundUnasked and
	// foundOther, and what kept meshi from looking for foundNothing.
	why string
	// closed says, with foundSilent, that something runs there all the same: it
	// refused the connection, or took it and showed no host key.
	closed bool
	// fresh is, with foundThere, the host key of a rescue system that an
	// operation left the server in without having seen it, and freshKey the
	// fingerprint of the account's key that it lets in; "" for the one that
	// status.waiting is about.
	fresh, freshKey string
	// power is what the provider said of the server's power, where it was asked
	// (readServer); "" else. off says that it was off (isOff).
	power provider.PowerState
	off   bool
	// conn is the login of foundThere; close ends it.
	conn *install.Client
}

func (l *waitingLook) close() {
	if l != nil && l.conn != nil {
		_ = l.conn.Close()
		l.conn = nil
	}
}

// stillThere says whether the server runs the rescue system that it was left
// in, whoever gets in there.
func (l *waitingLook) stillThere() bool {
	return l != nil && (l.found == foundThere || l.found == foundLocked || l.found == foundKeyless)
}

// lookWaiting looks whether a server still runs the rescue system that it was
// left in: one login there as root, with the account's key only, and only to
// the host key of that system. It asks for nothing else, and no password goes
// anywhere. A server that shows another key is asked for one of each type,
// without a login, to tell its own system from an unknown one. An unknown one
// is asked what it runs from where the server may run a rescue system that no
// operation saw (askUnseen). The host must have a status.waiting.
func (r *HostReconciler) lookWaiting(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) *waitingLook {
	w := h.Status.Waiting
	look := &waitingLook{at: w.DeepCopy()}
	pinned := parseHostKey(w.HostKey)
	if pinned == nil || w.Address == "" {
		look.found, look.why = foundOther, noPinnedKeyText
		return look
	}
	whole := ctx
	ctx, cancel := context.WithTimeout(ctx, waitingLimit)
	defer cancel()
	log := logf.FromContext(ctx)

	signer, info, err := sshkey.Load(ctx, r.APIReader, acct)
	mine, noKey := signer, ""
	locked, lockedWhy := foundLocked, refusedText
	switch {
	case err == nil && info.Public.SHA256 != w.Key:
		signer, lockedWhy = nil, otherKeyText
	case err != nil:
		if noKey = keyProblem(acct, err); noKey == "" {
			look.why = "the account's key could not be read: " + oneLine(err.Error())
			log.Info("no look at the server in the rescue system", "why", look.why)
			return look
		}
		signer, locked, lockedWhy = nil, foundKeyless, "meshi cannot log in to that rescue system any more: "+noKey
	}

	t := &rescueTrip{s: &stepRun{r: r, host: h, account: acct}, rec: &rescueRecord{Rescue: &install.Checkpoint{Address: w.Address}}}
	var shown ssh.PublicKey
	if signer == nil {
		shown = t.hostKeyAt(ctx, rescuePort, pinned.Type())
	} else {
		look.conn, err = install.Dial(ctx, install.Target{
			Address: net.JoinHostPort(w.Address, strconv.Itoa(rescuePort)), User: "root", Signers: []ssh.Signer{signer},
			HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
				if shown = key; !sameKey(pinned, key) {
					return errHostKeyRead
				}
				return nil
			},
			HostKeyAlgorithms: hostKeyAlgorithms(pinned.Type()), Timeout: waitingLimit,
			Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, scanTimeout)
				defer cancel()
				return t.dial(ctx, network, addr)
			},
		})
	}
	switch {
	case look.conn != nil:
		look.found = foundThere
		return look
	case shown != nil && !sameKey(pinned, shown):
		look.found, look.why = foundOther, strangerText
		switch {
		case t.isOwn(ctx, rescuePort, shown):
			look.why = ownRunsText
		case t.otherPortAnswers(ctx, look):
			// (its own system may have another service at the rescue systems' port)
		case w.State == v1alpha1.WaitingNotThere && mayRunThere(w):
			look.found, look.why = foundUnasked, "it runs a system that meshi does not know, and meshi cannot log in there: "+noKey+lookAtIt
			if mine != nil {
				t.askUnseen(ctx, look, shown, mine, info.Public.SHA256)
			}
			if look.found != foundUnasked || w.Runs != v1alpha1.WaitingRunsLeaving {
				break
			}
			// Somebody asked for the server's own system: it counts as that one once
			// the restart is over. An operation that failed asked for none.
			if power, _ := askedFor(h, w); power != "" && passed(&w.Since, backLimit, r.now()) {
				look.found, look.why = foundOther, strangerText
			} else if power != "" {
				look.why = earlyText
			}
		}
	case shown != nil && (signer == nil || errors.Is(err, install.ErrAuth)):
		look.found, look.why = locked, lockedWhy
	default:
		if shown == nil && t.otherPortAnswers(ctx, look) {
			return look
		}
		if whole.Err() == nil && t.at != sightUnsure {
			// (the pinned key was seen where the connection broke off after it)
			look.found, look.closed = foundSilent, shown == nil && t.at != sightSilent
		} else {
			look.why = "the failure is on meshi's own side"
			if err != nil {
				look.why = oneLine(err.Error())
			}
		}
	}
	if err != nil {
		log.V(1).Info("the server did not let meshi in to the rescue system that it was left in", "error", oneLine(err.Error()))
	}
	return look
}

// askUnseen asks a system that shows a host key which nobody knows what it runs
// from, and says so in look. One that runs from memory is a rescue system that
// an operation left the server in, and which did not answer then: the look keeps
// the login, and finds the server there. It is not the server's own, and what it
// shows is not to be recorded as such. One that runs from a disk is another
// system. Of any other, nobody knows whether it is a rescue system
// (foundUnasked): it does not let meshi in, neither as root nor as the user that
// the server's own system lets in, or it gives no answer. key is the fingerprint
// of the signer.
func (t *rescueTrip) askUnseen(ctx context.Context, look *waitingLook, shown ssh.PublicKey, signer ssh.Signer, key string) {
	look.found, look.why = foundUnasked, unaskedText
	users := []string{"root"}
	if own := v1alpha1.LoginUser(t.s.host, t.s.account); own != "root" {
		users = append(users, own)
	}
	for _, user := range users {
		conn, err := install.Dial(ctx, install.Target{
			Address: net.JoinHostPort(t.address(), strconv.Itoa(rescuePort)), User: user, Signers: []ssh.Signer{signer},
			HostKeyCallback: ssh.FixedHostKey(shown), HostKeyAlgorithms: hostKeyAlgorithms(shown.Type()), Dial: t.dial,
		})
		if errors.Is(err, install.ErrAuth) {
			continue
		}
		if err != nil {
			look.why = unsureText
			return
		}
		a, err := install.AskRoot(ctx, conn)
		switch {
		case err == nil && a.Place == install.RootInMemory && user == "root":
			look.conn, look.found, look.why, look.fresh, look.freshKey = conn, foundThere, "", hostKeyLine(shown), key
			return
		case err == nil && a.Place == install.RootInMemory:
			look.why = "it runs a system that meshi does not know, from memory, and that does not let meshi in as root" + lookAtIt
		case err == nil && (a.Place == install.RootOnDisk || a.Kernel == "FreeBSD"):
			// (no rescue system of a provider is a FreeBSD)
			look.found, look.why = foundOther, strangerText
		default:
			look.why = unsureText
		}
		_ = conn.Close()
		return
	}
}

// otherPortAnswers says whether a system answers at the port of the server's
// own one, where that is not the port of the rescue systems: none of them
// answers there. look says which.
func (t *rescueTrip) otherPortAnswers(ctx context.Context, look *waitingLook) bool {
	port := v1alpha1.LoginPort(t.s.host, t.s.account)
	if port == rescuePort {
		return false
	}
	shown := t.hostKeyAt(ctx, port)
	if shown == nil {
		return false
	}
	look.found, look.why = foundOther, strangerText
	if t.isOwn(ctx, port, shown) {
		look.why = ownRunsText
	}
	return true
}

// isOwn says whether the system that shows this host key at a port is the
// server's own: that key, or another one that it shows, is known of that, from a
// login or from before it was shut down for the move (status.waiting.ownKeys).
func (t *rescueTrip) isOwn(ctx context.Context, port int, shown ssh.PublicKey) bool {
	known := v1alpha1.HostKeys(t.s.host)
	if w := t.s.host.Status.Waiting; w != nil {
		known = append(known, w.OwnKeys...)
	}
	isKnown := func(key ssh.PublicKey) bool { return slices.Contains(known, ssh.FingerprintSHA256(key)) }
	if len(known) == 0 {
		return false
	}
	if isKnown(shown) {
		return true
	}
	keys, _ := t.hostKeysAt(ctx, port, shown)
	return slices.ContainsFunc(keys, isKnown)
}

// keyProblem is what is wrong with an account's key by an error of
// sshkey.Load; "" for one that says nothing of the key.
func keyProblem(acct *v1alpha1.MeshiAccount, err error) string {
	in := acct.Spec.Inspection
	if in == nil || in.SSHKeyRef == nil {
		return "the account has no SSH key"
	}
	return sshkey.Problem(err, in.SSHKeyRef.Name)
}

// isOff has a look that nothing answered say that the server was off, which the
// provider told.
func (l *waitingLook) isOff() { l.found, l.why, l.off = foundOther, wasOffText, true }

// mayRunThere says whether the server may still run a rescue system, as far as
// status.waiting says: it waits there, or it is not there and nobody has seen
// that another system runs (runs).
func mayRunThere(w *v1alpha1.HostWaiting) bool {
	return w != nil && (w.State == v1alpha1.WaitingReady || w.State == v1alpha1.WaitingNoAnswer ||
		w.State == v1alpha1.WaitingNotThere && w.Runs != "")
}

// ownRuns ends what is open of a server that may still run a rescue system: a
// login to it saw that its own system runs.
func ownRuns(h *v1alpha1.MeshiHost, now time.Time) {
	if w := h.Status.Waiting; w != nil {
		(&waitingLook{at: w, found: foundOther, why: ownRunsText}).apply(h, now)
	}
}

// ranSince says that the system on the server's disks may have run since the
// move into the rescue system: how it shut down for that says nothing of it now.
func ranSince(w *v1alpha1.HostWaiting) { w.Clean, w.WentOff = nil, false }

// saysOff says whether what the host says holds only as long as its server is off.
func saysOff(w *v1alpha1.HostWaiting) bool {
	return w.State == v1alpha1.WaitingNotThere && w.Runs == "" && strings.Contains(w.Message, offNow)
}

// powerSays is what the provider's word on the power says of the system on the
// disks of a server that was left in the rescue system. One that is off is not
// there any more, and nobody knows what ran right before it went off. One that went
// off there and is on was started by somebody, and not through meshi; and the host
// does not go on saying that a server is off which is on.
func powerSays(h *v1alpha1.MeshiHost, power v1alpha1.PowerState) {
	w := h.Status.Waiting
	switch {
	case w == nil:
		return
	case power == v1alpha1.PowerOff:
		w.Clean = nil
	case power == v1alpha1.PowerOn && w.WentOff:
		ranSince(w)
	}
	if power == v1alpha1.PowerOn && saysOff(w) {
		w.Message = startedText
	}
}

// loggedIn completes a look that nothing answered by what the login to the
// server's own system after it came to: that system answers, or something else
// does, so that the look says nothing any more.
func (l *waitingLook) loggedIn(in *login, err error) {
	switch {
	case err == nil && in.hostKey != "":
		l.found, l.why, l.off = foundOther, ownRunsText, false
	case err == nil, errors.Is(err, inspect.ErrLoginRefused), errors.Is(err, inspect.ErrHostKeyMismatch):
		l.found, l.why = foundNothing, "another system answered after the look"
	}
}

// apply writes what a look found to the host's status, where that still
// speaks of the same rescue system. A look that found it there, or another
// system, or that meshi does not get in, says so whatever was said before;
// but where a person took the server out, and nothing left that open, what
// was said of that stays while another system runs, unless that is that the
// server is off (saysOff). Where it is open whether the server started from its
// disks (WaitingRunsLeaving), a look that finds another system ends that, and so
// does one that finds nothing once a restart that somebody asked for is over: the
// rescue system would answer. After an
// operation that failed nothing ends it, as nobody asked for another system: the
// way there may be broken for a moment. Before that, one that finds the
// rescue system after a power action ends nothing: it answers until it goes down;
// but a server that was off as somebody switched it on would not show it again.
// One that finds a system which nobody could ask ends nothing either
// (lookWaiting says when that one counts as another). A rescue system that
// nobody made ready (without a ReadyAt) is not Ready because it lets meshi in: it
// may take passwords still. Only stay makes one ready. Where another system runs,
// or may, that may be the one on the disks (ranSince); and of a server that is off,
// nobody knows what ran before it went off.
func (l *waitingLook) apply(h *v1alpha1.MeshiHost, now time.Time) {
	w := h.Status.Waiting
	if l == nil || !l.of(w) {
		return
	}
	next := w.DeepCopy()
	found := func(state v1alpha1.WaitingState, message string, runs v1alpha1.WaitingRuns) {
		// who had moved it there, or took it out, was written over
		next.State, next.Message, next.Runs, next.By, next.OperationID, next.WentOff = state, message, runs, "", "", false
	}
	leaving, over := w.State == v1alpha1.WaitingNotThere && w.Runs == v1alpha1.WaitingRunsLeaving, passed(&w.Since, backLimit, now)
	power, asked := askedFor(h, w)
	switch {
	case leaving && !over && l.stillThere() && power != "" && power != v1alpha1.ActionPowerOn:
		next.Message = asked + ", and the rescue system still answers there: check again in 5 minutes"
	case l.found == foundThere && (l.fresh != "" || w.ReadyAt == nil):
		if l.fresh != "" {
			next.HostKey, next.Key, next.ReadyAt = l.fresh, l.freshKey, nil
		} else if w.Runs == v1alpha1.WaitingRunsRescue && w.By != "" {
			return // the operation that left it there said so
		}
		found(v1alpha1.WaitingNotThere, leftThereText, v1alpha1.WaitingRunsRescue)
	case l.found == foundThere:
		next.ReadyAt = ptrTime(now)
		switch w.State {
		case v1alpha1.WaitingReady:
		case v1alpha1.WaitingNoAnswer:
			next.State, next.Message = v1alpha1.WaitingReady, readyAgainText
		default:
			found(v1alpha1.WaitingReady, readyFoundText, "")
		}
	case l.found == foundLocked, l.found == foundKeyless:
		found(v1alpha1.WaitingNotThere, l.why, v1alpha1.WaitingRunsRescue)
	case l.found == foundUnasked && leaving:
		next.Message = asked + ", and " + l.why
	case l.found == foundUnasked && w.Runs == v1alpha1.WaitingRunsUnknown:
		next.Message = l.why
		ranSince(next)
	case l.found == foundUnasked:
		found(v1alpha1.WaitingNotThere, l.why, v1alpha1.WaitingRunsUnknown)
		ranSince(next)
	case l.found == foundOther && leaving:
		next.Message, next.Runs, next.WentOff = l.why, "", l.off
	case l.found == foundSilent && leaving && over && power != "":
		next.Message, next.Runs = asked+", and nothing answers in the rescue system any more", ""
	case l.found == foundOther && w.By != "" && !mayRunThere(w) && (l.off || !saysOff(w)):
		if l.off || !w.WentOff {
			return
		}
		ranSince(next)
	case l.found == foundOther:
		found(v1alpha1.WaitingNotThere, l.why, "")
		ranSince(next)
		next.WentOff = l.off
	default:
		return
	}
	changeWaiting(h, next, nil, now)
}

// restarts are the operations of several steps that restart a server, in a
// sentence.
var restarts = map[string]string{
	v1alpha1.ActionAcquireRescue: "a restart into the rescue system",
	v1alpha1.ActionInstall:       "an install",
}

// askedBack is what somebody asked for with then=back, in a sentence, where nobody
// has seen that it came to that.
const askedBack = " asked to start it from its disks"

// askedFor is what somebody asked for whose operation status.waiting names, in a
// sentence, by the history's entry of it. power is a power action's name, and ""
// for an operation of several steps, and where the history does not hold the entry
// any more.
func askedFor(h *v1alpha1.MeshiHost, w *v1alpha1.HostWaiting) (power, sentence string) {
	who := v1alpha1.PersonText(w.By)
	for _, e := range slices.Backward(h.Status.History) {
		if w.OperationID == "" || e.OperationID != w.OperationID {
			continue
		}
		if words, ok := powerWords[e.Action]; ok {
			return e.Action, who + " asked to " + words.asked
		}
		if e.Action == v1alpha1.ActionAcquireRescue && e.State == string(v1alpha1.OperationSucceeded) {
			return "", who + askedBack
		}
		if what := restarts[e.Action]; what != "" {
			return "", what + " that " + who + " asked for did not go through"
		}
	}
	return "", who + " asked for a restart"
}

// of says whether w speaks of the rescue system that was looked at.
func (l *waitingLook) of(w *v1alpha1.HostWaiting) bool {
	return w != nil && w.HostKey == l.at.HostKey && w.Address == l.at.Address
}

// changeWaiting gives a host another status.waiting. A change of the state, a
// server that was in the rescue system, or may have been, and is not any more,
// as far as anybody knows, and an operation that takes the server out set since,
// and add an entry to the history, which names op where that moved the server;
// nil for a change that nobody asked for.
//
// It runs inside patchStatus's mutate, which may run again on a fresh copy:
// it decides from the host it is given only.
func changeWaiting(h *v1alpha1.MeshiHost, next *v1alpha1.HostWaiting, op *v1alpha1.OperationStatus, now time.Time) {
	was := h.Status.Waiting
	next = next.DeepCopy()
	next.Message = cutBytes(next.Message, v1alpha1.MaxWaitingMessage)
	next.By = cutBytes(next.By, v1alpha1.MaxWaitingBy)
	next.OperationID = cutBytes(next.OperationID, v1alpha1.MaxWaitingOperationID)
	changed := was == nil || was.State != next.State || op != nil && was.OperationID != next.OperationID ||
		next.State == v1alpha1.WaitingNotThere && next.Runs != was.Runs && next.Runs != v1alpha1.WaitingRunsRescue &&
			(was.Runs == v1alpha1.WaitingRunsRescue || was.Runs == v1alpha1.WaitingRunsUnknown)
	if changed {
		next.Since = metav1.NewTime(now)
	}
	h.Status.Waiting = next
	if !changed {
		return
	}
	e := v1alpha1.HistoryEntry{Time: next.Since, Type: v1alpha1.HistoryInRescue, Message: next.Message}
	if next.State == v1alpha1.WaitingNotThere {
		e.Type = v1alpha1.HistoryLeftRescue
	}
	if op != nil {
		e.OperationID, e.By = truncate(op.ID, maxHistoryOperation), truncate(op.RequestedBy, maxHistoryBy)
	}
	seedHistory(h)
	if !repeatsWaiting(h.Status.History, e) {
		v1alpha1.AppendHistory(h, e)
	}
}

// repeatsWaiting says whether the history ends with entries about the waiting
// only, among which one of the last day says what e does.
func repeatsWaiting(hist []v1alpha1.HistoryEntry, e v1alpha1.HistoryEntry) bool {
	for _, was := range slices.Backward(hist) {
		if was.Type != v1alpha1.HistoryInRescue && was.Type != v1alpha1.HistoryLeftRescue || e.Time.Sub(was.Time.Time) >= waitingRepeat {
			return false
		}
		if was.Type == e.Type && was.Message == e.Message && was.OperationID == e.OperationID {
			return true
		}
	}
	return false
}

// tellWaiting records the event of a write that changed whether the host's
// server waits in the rescue system, or that takes one out which may have been
// there still; was is what status.waiting said before. One operation takes a
// server out once, however often it writes, and one that failed and left it in a
// system that nobody knows does not.
func (r *HostReconciler) tellWaiting(h *v1alpha1.MeshiHost, was *v1alpha1.HostWaiting) {
	w, op := h.Status.Waiting, h.Status.LastOperation
	if w == nil || was != nil && was.State == w.State &&
		(!mayRunThere(was) || was.Since.Equal(&w.Since) || w.OperationID != "" && w.OperationID == was.OperationID ||
			w.Runs != "" && op != nil && op.State == v1alpha1.OperationFailed) {
		return
	}
	typ, reason := corev1.EventTypeNormal, EventInRescue
	switch {
	case w.State == v1alpha1.WaitingNoAnswer:
		typ = corev1.EventTypeWarning
	case w.State == v1alpha1.WaitingNotThere && w.By == "":
		// nobody asked for it
		typ, reason = corev1.EventTypeWarning, EventLeftRescue
	case w.State == v1alpha1.WaitingNotThere:
		reason = EventLeftRescue
	}
	r.event(h, nil, typ, reason, "Rescue", "%s", w.Message)
}

// takenOut says that somebody's operation takes the server out of the rescue
// system: what is written before anything goes out, so that an answer that
// gets lost leaves no server that looks as if it waited there. runs is what is
// known of the system that it runs until somebody has seen it: "" for one that is
// off. How the system on its disks shut down is not known from then on: nobody
// looked right before whether the server is in the rescue system still.
func takenOut(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, message string, runs v1alpha1.WaitingRuns, now time.Time) {
	next := h.Status.Waiting.DeepCopy()
	next.State, next.Message, next.Runs, next.WentOff = v1alpha1.WaitingNotThere, message, runs, runs == ""
	next.By, next.OperationID, next.Clean = op.RequestedBy, op.ID, nil
	changeWaiting(h, next, op, now)
}

// tookOut says whether the operation id took the server out of the rescue
// system, as status.waiting says it.
func tookOut(h *v1alpha1.MeshiHost, id string) bool {
	w := h.Status.Waiting
	return w != nil && w.State == v1alpha1.WaitingNotThere && w.OperationID != "" && w.OperationID == cutBytes(id, v1alpha1.MaxWaitingOperationID)
}

// powerWords are what a power action does to a server, in a sentence: as
// somebody asks for it, and once the ISP took it. done is "" where the ISP's
// word does not say what became of the server: the system that runs may ignore
// the request. runs is what is known of the system there until somebody has
// seen it.
var powerWords = map[string]struct {
	asked, done string
	runs        v1alpha1.WaitingRuns
}{
	v1alpha1.ActionReset:        {"reset it", "reset it: it starts from its disks", v1alpha1.WaitingRunsLeaving},
	v1alpha1.ActionReboot:       {"reboot it", "", v1alpha1.WaitingRunsLeaving},
	v1alpha1.ActionPowerOff:     {"switch it off", "", v1alpha1.WaitingRunsUnknown},
	v1alpha1.ActionPowerOffHard: {"switch it off", "", v1alpha1.WaitingRunsUnknown},
	v1alpha1.ActionPowerOn:      {"switch it on", "switched it on, and it starts from its disks if it was off: " + checkAgain, v1alpha1.WaitingRunsLeaving},
}

// powerTakesOut writes, with the start of a power action, that the server
// leaves the rescue system, and by whom: of any server that may still run one
// (mayRunThere). The system that starts from its disks then may be in somebody's
// use, so that meshi logs in there only when somebody asks for that (arrival).
// Switching on does nothing to a server that is on (onAlready). One that was off
// runs no rescue system any more, as that went with its power: switched on, it
// starts from its disks. So does one that went off there, and says so (WentOff).
func powerTakesOut(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
	words, power := powerWords[op.Action]
	if !power {
		return
	}
	asked, w := v1alpha1.PersonText(op.RequestedBy)+" asked to "+words.asked, h.Status.Waiting
	switch {
	case tookOut(h, op.ID):
		// it waited for the ISP, and is asked for now
		w.Message, w.Since = cutBytes(asked, v1alpha1.MaxWaitingMessage), metav1.NewTime(now)
	case w != nil && w.WentOff && words.runs != v1alpha1.WaitingRunsUnknown:
		// (it left the rescue system before: no entry of the history says so again)
		w.Message, w.Since = cutBytes(asked, v1alpha1.MaxWaitingMessage), metav1.NewTime(now)
		w.By, w.OperationID = cutBytes(op.RequestedBy, v1alpha1.MaxWaitingBy), cutBytes(op.ID, v1alpha1.MaxWaitingOperationID)
		acquisitionRecord(h).Arrival = v1alpha1.ArrivalBefore
	case !mayRunThere(w):
	case op.Action == v1alpha1.ActionPowerOn && onAlready(h):
	default:
		runs := words.runs
		if op.Action == v1alpha1.ActionPowerOn && h.Status.Power == v1alpha1.PowerOff {
			runs = ""
		}
		takenOut(h, op, asked, runs, now)
		acquisitionRecord(h).Arrival = v1alpha1.ArrivalBefore
	}
}

// onAlready says whether a server that may still run a rescue system is on: one
// that is in it, ready there or not, unless the provider said since that it is
// off; and one that an operation left in a system that nobody knows, where the
// provider says that it is on. After a power action that is open: the server may
// be going down.
func onAlready(h *v1alpha1.MeshiHost) bool {
	switch w := h.Status.Waiting; {
	case w.State == v1alpha1.WaitingReady, w.Runs == v1alpha1.WaitingRunsRescue:
		return h.Status.Power != v1alpha1.PowerOff
	case w.State == v1alpha1.WaitingNotThere:
		power, _ := askedFor(h, w)
		return h.Status.Power == v1alpha1.PowerOn && power == ""
	}
	return false
}

// powerTookOut completes what powerTakesOut wrote, once the action ended or
// has to wait: a refused one, or one of which nobody knows whether it went
// through, may have left the server where it was, and so may one that the system
// there can ignore. Only a look tells, or the power that the provider told right
// after a switch-off.
func powerTookOut(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus) {
	words, power := powerWords[op.Action]
	if !power || !tookOut(h, op.ID) {
		return
	}
	w, who := h.Status.Waiting, v1alpha1.PersonText(op.RequestedBy)
	// (a server that is asked to start runs no rescue system before that only where
	// it was off)
	wasOff := words.runs != v1alpha1.WaitingRunsUnknown && w.Runs == ""
	const went = "; it was off, and the rescue system went with its power"
	said := who + " " + words.done
	switch {
	case op.State == v1alpha1.OperationPending:
		said = who + " asked to " + words.asked + ", and the ISP has not taken that yet"
	case op.State == v1alpha1.OperationFailed && wasOff:
		said = who + " asked to " + words.asked + ", and nothing says that this went through" + went
	case op.State == v1alpha1.OperationFailed:
		said = who + " asked to " + words.asked + ", and nothing says that this went through: " + checkAgain
	case words.runs == v1alpha1.WaitingRunsUnknown && h.Status.Power == v1alpha1.PowerOff:
		said, w.Runs, w.WentOff = who+" switched it off", "", true
	case wasOff && op.Action == v1alpha1.ActionPowerOn:
		said = who + " switched it on: it starts from its disks"
	case wasOff && words.done == "":
		said = who + " asked to " + words.asked + ", and the ISP took that" + went
	case words.done == "":
		said = who + " asked to " + words.asked + ", and the ISP took that: " + checkAgain
	}
	if wasOff && op.State == v1alpha1.OperationSucceeded {
		w.WentOff = false
	}
	w.Message = cutBytes(said, v1alpha1.MaxWaitingMessage)
}

// waitingLoop looks at the servers that wait in the rescue system, each one
// every waitingEvery, at times spread by their names, and at all of them as it
// starts. It holds what it needs for that in memory only.
type waitingLoop struct {
	r *HostReconciler

	mu     sync.Mutex
	turns  map[types.NamespacedName]*waitingTurn
	listed time.Time
}

// waitingTurn is when the loop looks at a host next.
type waitingTurn struct {
	due time.Time
	// tries are the looks in a row that nothing answered, or that found no
	// key to log in with, within waitingWithin.
	tries []time.Time
	busy  bool
}

// NeedLeaderElection has the loop run in the leader only.
func (l *waitingLoop) NeedLeaderElection() bool { return true }

// Start runs the loop's workers until ctx is over.
func (l *waitingLoop) Start(ctx context.Context) error {
	ctx = logf.IntoContext(ctx, logf.FromContext(ctx).WithName("waiting"))
	var wg sync.WaitGroup
	for range waitingWorkers {
		wg.Go(func() {
			for ctx.Err() == nil {
				if l.step(ctx) {
					continue
				}
				select {
				case <-ctx.Done():
				case <-time.After(waitingIdle):
				}
			}
		})
	}
	wg.Wait()
	return nil
}

// step looks at one host that is due; false when none is.
func (l *waitingLoop) step(ctx context.Context) bool {
	key, ok := l.take(ctx)
	if ok {
		l.check(ctx, key)
	}
	return ok
}

// take gives a worker the host that is due longest, first of all one that did
// not answer the last look: whether it is one that does not answer is decided
// within waitingWithin.
func (l *waitingLoop) take(ctx context.Context) (types.NamespacedName, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.r.now()
	if l.listed.IsZero() || !now.Before(l.listed.Add(waitingList)) {
		l.list(ctx, now)
	}
	var next types.NamespacedName
	var best *waitingTurn
	for key, turn := range l.turns {
		if turn.busy || turn.due.After(now) {
			continue
		}
		if best == nil || len(turn.tries) > 0 && len(best.tries) == 0 ||
			(len(turn.tries) > 0) == (len(best.tries) > 0) && turn.due.Before(best.due) {
			next, best = key, turn
		}
	}
	if best == nil {
		return types.NamespacedName{}, false
	}
	best.busy = true
	return next, true
}

// list reads which hosts wait. Those of the first list are due at once: nobody
// looked at them while meshi was away. One that began to wait since has just
// let meshi in.
func (l *waitingLoop) list(ctx context.Context, now time.Time) {
	var hosts v1alpha1.MeshiHostList
	if err := l.r.List(ctx, &hosts, client.UnsafeDisableDeepCopy); err != nil {
		if ctx.Err() == nil {
			logf.FromContext(ctx).Error(err, "listing the hosts that wait in the rescue system failed")
		}
		return
	}
	first := l.turns == nil
	if first {
		l.turns = map[types.NamespacedName]*waitingTurn{}
	}
	l.listed = now
	wait := map[types.NamespacedName]bool{}
	for i := range hosts.Items {
		h := &hosts.Items[i]
		if !v1alpha1.WaitsInRescue(h) {
			continue
		}
		key := client.ObjectKeyFromObject(h)
		wait[key] = true
		if l.turns[key] == nil {
			l.turns[key] = &waitingTurn{due: now}
			if !first {
				l.turns[key].due = waitingSlot(key, now)
			}
		}
	}
	for key, turn := range l.turns {
		if !wait[key] && !turn.busy {
			delete(l.turns, key)
		}
	}
}

// waitingSlot is the host's next regular turn after now.
func waitingSlot(key types.NamespacedName, now time.Time) time.Time {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(key.String()))
	at := now.Truncate(waitingEvery).Add(time.Duration(sum.Sum32()%uint32(waitingEvery/time.Second)) * time.Second)
	if !at.After(now) {
		at = at.Add(waitingEvery)
	}
	return at
}

// check looks at one host's server and writes what changed. A host with an
// operation under way is left to that, one of a paused account, an archived
// one and one that the account does not list any more are not asked.
func (l *waitingLoop) check(ctx context.Context, key types.NamespacedName) {
	r := l.r
	ctx = logf.IntoContext(ctx, logf.FromContext(ctx).WithValues("meshihost", key))
	var h v1alpha1.MeshiHost
	if err := r.Get(ctx, key, &h); err != nil {
		l.later(key, waitingAgain)
		return
	}
	var acct v1alpha1.MeshiAccount
	err := r.Get(ctx, types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}, &acct)
	if err != nil || acct.Spec.Paused || !loopLooks(&h) {
		l.later(key, waitingAgain)
		return
	}
	look := r.lookWaiting(ctx, &h, &acct)
	look.close()
	if ctx.Err() != nil {
		l.later(key, waitingAgain)
		return
	}
	now := r.now()
	silent := l.end(key, look, now)
	if err := r.writeWaiting(ctx, &h, look, silent, now); err != nil && !apierrors.IsNotFound(err) && ctx.Err() == nil {
		logf.FromContext(ctx).Error(err, "writing whether the server waits in the rescue system failed")
		l.later(key, waitingAgain)
	}
}

// loopLooks says whether the loop looks at a host's server, but for its
// account.
func loopLooks(h *v1alpha1.MeshiHost) bool {
	return v1alpha1.WaitsInRescue(h) && !v1alpha1.OperationActive(h) && !isArchived(h) && h.Status.Phase != v1alpha1.HostMissing
}

// later puts a host's turn off, without a look at its server.
func (l *waitingLoop) later(key types.NamespacedName, d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if turn := l.turns[key]; turn != nil {
		turn.busy, turn.due = false, l.r.now().Add(d)
	}
}

// end ends a host's turn after a look and says when the next one is. It says
// whether this look is the one after which the server counts as one that does
// not answer, or whose key is gone.
func (l *waitingLoop) end(key types.NamespacedName, look *waitingLook, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	turn := l.turns[key]
	if turn == nil {
		return false
	}
	turn.busy, turn.due = false, waitingSlot(key, now)
	switch {
	case look.found == foundNothing:
		// (the tries before it still count)
		return false
	case look.found != foundSilent && look.found != foundKeyless:
		turn.tries = nil
		return false
	case look.found == foundSilent && look.at.State == v1alpha1.WaitingNoAnswer:
		turn.tries = nil
		return false
	}
	turn.tries = slices.DeleteFunc(append(turn.tries, now), func(at time.Time) bool { return now.Sub(at) > waitingWithin })
	if len(turn.tries) < waitingTries {
		turn.due = now.Add(waitingAgain)
		return false
	}
	turn.tries = nil
	return true
}

// writeWaiting writes what a look of the loop found, where the host is still
// as the loop looks at one: an operation that began meanwhile says itself what
// becomes of the server. last says that it is the last of the tries that a
// look without an answer, or without a key, needs.
func (r *HostReconciler) writeWaiting(ctx context.Context, h *v1alpha1.MeshiHost, look *waitingLook, last bool, now time.Time) error {
	var was *v1alpha1.HostWaiting
	err := patchStatus(ctx, r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		w := h.Status.Waiting
		was = w.DeepCopy()
		if !loopLooks(h) || !look.of(w) {
			return
		}
		switch look.found {
		case foundThere:
			if w.State == v1alpha1.WaitingReady && w.ReadyAt != nil && now.Before(w.ReadyAt.Add(readyWrite)) {
				return
			}
		case foundSilent:
			if last && w.State == v1alpha1.WaitingReady {
				next := w.DeepCopy()
				next.State, next.Message = v1alpha1.WaitingNoAnswer, silentText
				changeWaiting(h, next, nil, now)
			}
			return
		case foundKeyless:
			if !last {
				return
			}
		}
		look.apply(h, now)
	})
	if err != nil {
		return err
	}
	if w := h.Status.Waiting; w != nil && was != nil && was.State != w.State {
		logf.FromContext(ctx).Info("whether the server waits in the rescue system changed", "from", was.State, "to", w.State, "message", w.Message)
	}
	r.tellWaiting(h, was)
	return nil
}
