// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// This file holds what the way through the rescue system (rescue.go) does
// where the reset into it starts the server's own system from its disks
// again: how meshi tells, when the step says so, and how the cleanup leaves
// such a server, which it neither resets nor switches off. Somebody may work
// with that system, and its file systems are mounted.

// ownSystem is the record of a server that runs its own system again after
// the reset into the rescue system. It stays until the rescue system answers.
type ownSystem struct {
	// Says is what that system says of itself and of the disk it runs from
	// (asks); "" where a host key or a port told that it is the server's own.
	Says string `json:"says,omitempty"`
	// Waited says that it is not the server's own system but the rescue system
	// that the server waited in before: the reset did not restart it.
	Waited bool `json:"waited,omitempty"`
}

// askTimeout is how long the question what a system runs from may take, with the
// login before it (rescueTrip.asks). Two looks that find the rescue system still
// have to lie less than answerHolds apart, with this in between.
var askTimeout = 15 * time.Second

// startedOwn is what a message says of such a server, whatever is around it.
const startedOwn = "started from its own disks"

// asks says which system shows this host key at the rescue systems' port, by
// what it runs from: it logs in there as root with the account's key and asks
// what ump's library asks before it takes a system for the provider's rescue
// system (install.AskRoot). Nothing is changed there. A system on a disk is the
// server's own (systemDisks), and t.says is what it says of itself, unless the
// provider says that its rescue system runs from a disk there. One that runs
// from memory, or cannot tell, counts as a rescue system (systemInRescue, and
// t.offDisk), as it does for ump's library.
// systemUnknown: it did not let meshi in or did not answer, or the provider did
// not say whether its rescue system runs from a disk.
func (t *rescueTrip) asks(ctx context.Context, key ssh.PublicKey) rescueSystem {
	log := logf.FromContext(ctx)
	signer, err := t.signer(ctx)
	if err != nil {
		t.noKey = errors.Is(err, errKeyChanged)
		log.Info("no key to ask the system with that answers", "error", err.Error())
		return systemUnknown
	}
	a, err := t.askRoot(ctx, key, signer)
	switch {
	case err != nil:
		log.Info("the system that answers did not say what it runs from", "error", oneLine(err.Error()))
		return systemUnknown
	case a.Kernel == "FreeBSD":
		// (it cannot tell)
		t.says = "FreeBSD answers there, and the provider's rescue system is no FreeBSD"
		return systemDisks
	case a.Place == install.RootOnDisk:
		inRescue := false
		p, err := t.provider(ctx)
		if err == nil {
			inRescue, err = p.InDiskRescue(ctx, ispclient.Machine(t.s.host))
		}
		if err != nil {
			log.Info("the provider did not say whether its rescue system runs from a disk there", "error", oneLine(err.Error()))
			return systemUnknown
		}
		t.offDisk = inRescue
	default:
		t.offDisk = true
	}
	if t.offDisk {
		return systemInRescue
	}
	t.says = fmt.Sprintf("the system that answers at %s (%s) runs from a disk (%s)", t.address(), nonEmpty(a.System, "unknown system"), a.On)
	return systemDisks
}

// askRoot asks the system that shows this host key what its / is on.
func (t *rescueTrip) askRoot(ctx context.Context, key ssh.PublicKey, signer ssh.Signer) (install.RootAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	c, err := install.Dial(ctx, install.Target{
		Address: net.JoinHostPort(t.address(), strconv.Itoa(rescuePort)), User: "root", Signers: []ssh.Signer{signer},
		HostKeyCallback: ssh.FixedHostKey(key), HostKeyAlgorithms: hostKeyAlgorithms(key.Type()), Dial: t.s.r.Options.Dial,
	})
	if err != nil {
		return install.RootAnswer{}, err
	}
	defer c.Close()
	return install.AskRoot(ctx, c)
}

// waited says whether an error of ump's library is that of a server which was
// reset and in which the rescue system did not answer yet. (FreeBSD ends its
// wait at once.)
func waited(err error) bool {
	return errors.Is(err, install.ErrWaited) || errors.Is(err, install.ErrOwnSystem)
}

// ownRuns looks, after a wait of ump's library in vain (err), whether the
// server runs its own system in place of the rescue system. own false: it does
// not, or not for sure, and the step goes on to wait. The system that ran
// before may answer until the reset took (resetTakes); one of a server that was
// off was started by it. One look is recorded, so that a cleanup that begins
// right after it knows, and a second one ends the step: there is nothing to
// wait for, and somebody may want that system. Where it answers no more, the
// step waits as long as it does for a silent server.
func (t *rescueTrip) ownRuns(ctx context.Context, err error) (out stepOutcome, own bool) {
	now := t.s.r.now()
	if !waited(err) || !t.rec.wasOff() && !passed(t.rec.ResetAt, resetTakes, now) {
		return stepOutcome{}, false
	}
	seen, _ := t.look(ctx)
	own = seen == systemDisks || seen == systemWaited || seen != systemInRescue && errors.Is(err, install.ErrOwnSystem)
	switch {
	case !own && (t.rec.Own == nil || !passed(t.rec.ResetAt, rescueAnswers, now)):
		return stepOutcome{}, false
	case t.rec.Own != nil:
		if own {
			t.rec.Own.Waited = seen == systemWaited
		}
		return stepFailed(t.ownError(err)), true
	}
	t.rec.Own = &ownSystem{Says: truncate(t.says, maxOwnSays), Waited: seen == systemWaited}
	if t.rec.Own.Waited {
		return t.lookAgain("the reset did not restart the server; meshi looks once more"), true
	}
	return t.lookAgain("the server " + startedOwn + " again, not into the rescue system; meshi looks once more"), true
}

// maxOwnSays is how much of what a system says of itself is kept.
const maxOwnSays = 512

// ownError is the end of an operation whose server runs its own system again
// after the reset (Own): what happened, that nothing was changed, and what a
// person does. A give-back has the server switched off after that, which its end says,
// and tries again by itself.
func (t *rescueTrip) ownError(err error) error {
	if t.rec.Own.Waited {
		return &endMessage{err: err, text: v1alpha1.Title(t.s.host) + " still runs the rescue system that it waited in: the reset did not restart it. Look at it at its provider, then try again"}
	}
	var b strings.Builder
	b.WriteString(v1alpha1.Title(t.s.host) + " " + startedOwn + " again, not into the rescue system")
	if !t.rec.wasOff() {
		b.WriteString(", or the reset did not restart it")
	}
	b.WriteString(": " + nonEmpty(t.rec.Own.Says, "its own system answers there"))
	gives := t.s.action == v1alpha1.ActionGiveBack
	if gives {
		b.WriteString(". Nothing was written there. Look at its console at the provider")
	} else {
		b.WriteString(". Nothing was written or changed there, and it runs on. Look at its console at the provider")
	}
	if t.s.account.Spec.Type == v1alpha1.ProviderHetznerRobot {
		b.WriteString(": its firmware has to try the network before the disks")
	}
	if !gives {
		b.WriteString(". Then try again")
	}
	return &endMessage{text: b.String(), err: err}
}

// recordOwn records in a step that ends now that the server runs its own
// system, as the last look found, for the cleanup, and returns the end.
func (t *rescueTrip) recordOwn(ctx context.Context, err error) error {
	t.rec.Own = &ownSystem{Says: truncate(t.says, maxOwnSays)}
	if rerr := t.save(ctx, ""); rerr != nil {
		return rerr
	}
	return t.ownError(err)
}

// leaveOwn is bootBack for a server that was seen to run its own system after
// the reset into the rescue system, seen is what a look finds now: nothing is
// sent to it. A server that was off is on now, which the operation says. Where
// the look does not find that system, somebody may restart the server, into the
// armed rescue system too: meshi looks for backLimit, asks the provider then
// whether it is on, and says that a person has to look. One that went off so late
// after meshi asked its system to (lateDown) is started again.
func (t *rescueTrip) leaveOwn(ctx context.Context, p *rescueProvider, seen rescueSystem) stepOutcome {
	off, back, now := t.rec.Power == v1alpha1.PowerOff, t.rec.Back, t.s.r.now()
	back.Unsure = back.Unsure.next(seen != systemDisks, now)
	waits := seen != systemDisks && !back.Unsure.lasted(backLimit)
	var state provider.PowerState
	if off && (!waits || t.offDue(now)) {
		var err error
		if state, err = t.askPower(ctx, p); err != nil {
			return stepFailed(err)
		}
		if state == provider.PowerOff {
			return t.leaves("", state)
		}
	}
	switch {
	case seen == systemDisks:
		return t.foundOwn(state)
	case waits:
		return t.lookAgain("waiting for the server to show which system it runs")
	case off:
		return t.leaves(leftOnUnseen, state)
	case seen == systemUnknown:
		return t.leaves(leftOther, state)
	}
	how, state, err := t.dark(ctx, p)
	switch {
	case err != nil:
		return stepFailed(err)
	case how == leftOff && t.rec.lateDown():
		t.rec.Shut.OffAgain = true
		return t.powerOn(ctx, p)
	}
	return t.leaves(how, state)
}

// lateDown says of a server that is off, and that was reset into the rescue system
// as its system had not shut down, whether it may have gone off as meshi had asked
// it to: the reset did not restart it then.
func (rec *rescueRecord) lateDown() bool {
	return rec.Waited == nil && rec.pressed() && !rec.Shut.Down && !rec.Shut.Restarted
}

// dark asks the provider for the power of a server that answers nothing and is
// left as it is, and says how that is: on, off, or nobody knows. An error is the
// provider's rate limit, which passes.
func (t *rescueTrip) dark(ctx context.Context, p *rescueProvider) (how string, state provider.PowerState, err error) {
	state, err = t.power(ctx, p)
	switch {
	case refusedForRateLimit(err):
		return "", state, err
	case err != nil:
		logf.FromContext(ctx).Info("the provider did not say whether the server is on", "error", oneLine(err.Error()))
		state = "" // (it told none)
	case state == provider.PowerOn:
		return leftSilent, state, nil
	case state == provider.PowerOff:
		return leftOff, state, nil
	}
	if t.rec.Shut != nil {
		return leftMaybeOff, state, nil
	}
	return leftUnknown, state, nil
}

// leaveUnsure is what the way back does with a server that was off and shows a
// system that nobody knows, where the rescue system never let meshi in: that
// one takes the account's key, so that this is most likely the server's own.
// Nothing is sent to it. It is left on once it showed that for backLimit, or
// where a request went out before that it did not take.
func (t *rescueTrip) leaveUnsure(state provider.PowerState) stepOutcome {
	if back := t.rec.Back; back.SentAt == nil && !back.Unsure.lasted(backLimit) {
		return t.lookAgain("waiting for the server to show which system it runs")
	}
	return t.leaves(leftOnUnseen, state)
}

// foundOwn ends bootBack with a server that runs its own system in place of the
// rescue system; state is as with leaves.
func (t *rescueTrip) foundOwn(state provider.PowerState) stepOutcome {
	if t.rec.Power == v1alpha1.PowerOff {
		return t.leaves(leftOn, state)
	}
	return t.leaves(leftRuns, state)
}

// leaves ends bootBack with a server that is left as it is; state is the power
// that the provider told, "" where it was not asked.
func (t *rescueTrip) leaves(how string, state provider.PowerState) stepOutcome {
	t.rec.Left = how
	done := outcome{message: nonEmpty(leftText(how), "the server was left as it is")}
	if sh := t.rec.Shut; sh != nil && sh.Silent {
		done.message = joinNotes(done.message, sh.notTaken())
	}
	if state != "" {
		done.mutate = func(h *v1alpha1.MeshiHost) { notePower(h, state) }
	}
	return stepDone(done).with(t.checkpoint(), "")
}

// noteTold writes the power that the provider told settled to the host's status.
func (t *rescueTrip) noteTold(h *v1alpha1.MeshiHost) {
	if t.told != "" {
		notePower(h, t.told)
	}
}

// leftText is what a message says of a server that boot-back left in another
// state than it had before; "" for one of which there is nothing to say.
func leftText(how string) string {
	switch how {
	case leftOther:
		return "it runs a system that meshi does not know, which may be the provider's rescue system: look at it, and reset it if it is"
	case leftOn:
		return "the server was off before, and its system still runs: meshi does not cut its power; log in there and shut it down"
	case leftOnUnseen:
		return "the server was off before, and is still on: its system may run, so meshi does not cut its power; look at it, and switch it off at its provider unless its system runs"
	case leftUnknown:
		return "the server may be shut down: look at it at its provider, and reset it there if nothing runs"
	case leftMaybeOff:
		return "the server may be off: look at it at its provider, and switch it on there if it is"
	case leftSilent:
		return "the server is on and answers nothing, and its own system may run there, so meshi does not reset it: look at it at its provider, and reset it there if nothing runs"
	case leftWaits:
		return "the server still waits in the rescue system"
	case leftStays:
		return "the server did not go off, and runs on: meshi does not watch it any more, so whoever shuts it down now starts it as well, or tries again"
	case leftUp:
		return "the server went off, and its own system runs again"
	case leftQuiet:
		return "the server was started from its disks, and does not answer yet"
	case leftOff:
		return "the server is off: switch it on, or try again"
	}
	return ""
}

// rescueNote is what the message of a failed operation on this way adds: that
// the server started from its own disks, where the message does not say it, as
// after a cancel; and what note says.
func rescueNote(note func(*v1alpha1.OperationStatus) string) func(*v1alpha1.OperationStatus) string {
	return func(op *v1alpha1.OperationStatus) string {
		var rec rescueRecord
		var says []string
		if err := json.Unmarshal([]byte(op.Checkpoint), &rec); err == nil && rec.Own != nil && !rec.Own.Waited &&
			(op.Cleanup == nil || !strings.Contains(op.Cleanup.Message, startedOwn)) {
			says = append(says, "the server "+startedOwn+" again, not into the rescue system, and nothing was changed there")
		}
		return joinNotes(append(says, note(op))...)
	}
}

// joinNotes is what a message adds of these: those that say something.
func joinNotes(notes ...string) string {
	return strings.Join(slices.DeleteFunc(notes, func(n string) bool { return n == "" }), "; ")
}
