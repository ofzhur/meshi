// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds a server's way into its provider's rescue system and
// back, for the steps of any action that takes it: entering with the
// account's key (ump's install.EnterRescue), leaving (disarming, which
// ump's install.LeaveRescue does), and starting the server from its disks
// again or switching it off again. It knows no action: a step gives it
// the part of its checkpoint that is about the rescue system
// (rescueRecord) and how to write the whole.

const (
	// rescueLook is how soon a step that waits for the server looks
	// again.
	rescueLook = 10 * time.Second
	// rescueAnswers is how long after its reset a server may take to
	// answer from the rescue system.
	rescueAnswers = 15 * time.Minute
	// resetTakes is how long after a reset or a switch-off a server may
	// still look as before it: the system that ran still answers, or the
	// provider still tells the old power.
	resetTakes = 90 * time.Second
	// backLimit is how long the server has to leave the rescue system
	// after the provider took the reset or the switch-off, or to show that
	// it did where the provider did not say; how long the system on its
	// disks has to shut down; and how long a server that answers nothing
	// is waited for after its reset into the rescue system before it is
	// reset back.
	backLimit = 5 * time.Minute
	// rescuePort is the SSH port of the providers' rescue systems.
	rescuePort = 22
	// scanTimeout is how long reading a host key may take.
	scanTimeout = 5 * time.Second
	// keysTimeout is how long writing down the keys at the ISP may take.
	keysTimeout = 10 * time.Second
)

// rescueWaits are how long one run of a step waits for the server; it
// looks again after rescueLook.
var rescueWaits = install.Waits{Rescue: 30 * time.Second, Down: 60 * time.Second, Poll: 5 * time.Second}

// errRescueArmed is why a step does not enter a rescue system that was
// armed before.
var errRescueArmed = errors.New("a rescue system is armed already; meshi leaves it: disarm it at the ISP or wait for whoever armed it")

// errArmUnknown is why a step does not go on after a restart of meshi that
// came while the arm was under way: it arms no second time, and the rescue
// system that is armed now tells nothing more.
var errArmUnknown = errors.New("meshi stopped while it armed the rescue system, and does not arm it a second time: ask for the operation again")

// errOtherSystem is why a step does not go on with a server that did not
// boot the rescue system.
var errOtherSystem = errors.New("after its reset the server runs another system than the provider's rescue system")

// errReadToken is what Hetzner Cloud's 403 says of a rescue boot.
var errReadToken = errors.New("the account's Hetzner Cloud token has Read permission only: a rescue boot needs a Read & Write token")

// rescueRecord is what an operation records of its way through the
// rescue system, in its checkpoint. It holds no secret.
type rescueRecord struct {
	// Power is the server's power at the provider before: a server that
	// was off is switched off again, any other starts from its disks.
	Power v1alpha1.PowerState `json:"power,omitempty"`
	// ResetAt is when the reset into the rescue system was recorded,
	// right before it went out; nil while none may have, and after the
	// provider refused it.
	ResetAt *metav1.Time `json:"resetAt,omitempty"`
	// Rescue is the checkpoint of ump's library.
	Rescue *install.Checkpoint `json:"rescue,omitempty"`
	// Back is the way back: bootBack's record.
	Back *rescueBack `json:"back,omitempty"`
}

// rescueBack is bootBack's record of the reset back to the disks, or of
// the switch-off.
type rescueBack struct {
	// SentAt is when the last one was recorded, right before it went out;
	// nil before, and after the provider refused it. Accepted says that
	// the provider took it: without it, it may have gone out. Soft says
	// that it asked the server's own system to shut down.
	SentAt   *metav1.Time `json:"sentAt,omitempty"`
	Accepted bool         `json:"accepted,omitempty"`
	Soft     bool         `json:"soft,omitempty"`
	// AskedAt is when the server's own system was first asked to shut
	// down. It stays when the provider refuses the request, except for its
	// rate limit: nobody asked the system then, and the wait is as long as
	// the time it has.
	AskedAt *metav1.Time `json:"askedAt,omitempty"`
	// HostKey is the host key the rescue system showed, where the way into
	// it pinned none (it never let meshi in).
	HostKey string `json:"hostKey,omitempty"`
	// Quiet is how long the server has answered nothing, and Unsure how long
	// it has answered without showing which system it runs, where the data on
	// its disks is to stay (rescueTrip.keep); nil while neither holds. For a
	// server that is to be off, Quiet says that nothing answered at the look
	// before the last request.
	Quiet  *stretch `json:"quiet,omitempty"`
	Unsure *stretch `json:"unsure,omitempty"`
}

// A stretch is the time over which each look at a server came to the same.
// Looks that lie far apart say nothing of the time between them: the server
// may have been started, or been in reach, while meshi was away or waited for
// the provider's rate limit.
type stretch struct {
	Since metav1.Time `json:"since"`
	Last  metav1.Time `json:"last"`
}

// stretchGap is how far apart two looks may lie. It is less than any stretch
// that something is done after (downQuiet, backLimit), so that two looks alone
// never make one.
const stretchGap = 45 * time.Second

// next is the stretch after a look now that came to the same, or did not.
func (st *stretch) next(same bool, now time.Time) *stretch {
	switch {
	case !same:
		return nil
	case st == nil || now.After(st.Last.Add(stretchGap)):
		return &stretch{Since: metav1.NewTime(now), Last: metav1.NewTime(now)}
	}
	return &stretch{Since: st.Since, Last: metav1.NewTime(now)}
}

// lasted says whether the stretch, which the last look is a part of, is as
// long as d.
func (st *stretch) lasted(d time.Duration) bool {
	return st != nil && !st.Last.Time.Before(st.Since.Add(d))
}

// cleanup says what is left to undo, as the cleanup steps that do it:
// nothing while no arm of this operation may have gone out, so that a
// rescue system someone else armed stays armed; the arm, while no reset
// may have; else both.
func (rec *rescueRecord) cleanup() []string {
	switch {
	case rec.Rescue == nil || rec.Rescue.Rescue == nil:
		return nil
	case rec.ResetAt != nil:
		return []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack}
	case rec.Rescue.Rescue.Armed:
		return []string{v1alpha1.StepLeaveRescue}
	}
	return nil
}

// noteReset keeps ResetAt in step with ump's checkpoint, which says
// whether the reset may have gone out.
func (rec *rescueRecord) noteReset(now time.Time) {
	cp := rec.Rescue
	if cp.Step != install.StepEnterProviderRescue {
		return
	}
	switch {
	case cp.Phase != install.PhaseWait && (cp.Phase != install.PhaseReset || !cp.Started):
		rec.ResetAt = nil
	case rec.ResetAt == nil:
		rec.ResetAt = ptrTime(now)
	}
}

// rescueTrip is a run of a step on the way through the rescue system.
type rescueTrip struct {
	s   *stepRun
	rec *rescueRecord
	// checkpoint is the operation's whole checkpoint, with rec in it.
	checkpoint func() string
	// image, where it is set, says whether ump's rescue system may run on
	// the server, which an install loads from the provider's; nil for an
	// action that never loads it.
	image func() bool
	// keep is set where data on the server's disks is to stay. Somebody may
	// have started the server from them meanwhile, and that system has the
	// data mounted: neither a look without an answer nor a host key that meshi
	// does not know is then a reason to cut it off.
	keep *keptDisks
}

// keptDisks is what the way back needs to know where data on the server's
// disks is to stay.
type keptDisks struct {
	// knows says whether a host key is one that the server showed before.
	knows func(ssh.PublicKey) bool
	// port is the SSH port that the operation recorded of the system on the
	// disks (installRecord.Port); 0 for none.
	port int
	// signer is the account's key, which the rescue systems were given.
	signer func(context.Context) (ssh.Signer, error)
	// left writes to the operation's record how the server is left (leftOther
	// and the like); "" where nothing is to be said of it.
	left func(how string)
}

// ownPort is the SSH port of the system on the server's disks. Where data on
// them is to stay it is the one that the install looked on: somebody may
// remove the host's own login meanwhile, or change its port or the account's,
// and silence on another port does not say that the system is down.
func (t *rescueTrip) ownPort() int {
	if t.keep != nil && t.keep.port != 0 {
		return t.keep.port
	}
	return v1alpha1.LoginPort(t.s.host, t.s.account)
}

// save records the checkpoint, before a side effect.
func (t *rescueTrip) save(ctx context.Context, progress string) error {
	return t.s.record(ctx, t.checkpoint(), progress)
}

// lookAgain ends the run of the step: the server needs more time.
func (t *rescueTrip) lookAgain(progress string) stepOutcome {
	return stepAgain(rescueLook).with(t.checkpoint(), progress)
}

func (t *rescueTrip) provider(ctx context.Context) (*rescueProvider, error) {
	a, err := t.s.provider(ctx)
	if err != nil {
		return nil, err
	}
	return newRescueProvider(a)
}

// entry is what ump's library is given to leave the rescue system, and
// with the account's key (enter) to enter it.
func (t *rescueTrip) entry(ctx context.Context, p *rescueProvider) *install.RescueEntry {
	s := t.s
	return &install.RescueEntry{
		Provider: p, Machine: ispclient.Machine(s.host),
		Dial: s.r.Options.Dial, RunningPort: t.ownPort(), Waits: rescueWaits,
		ArmedBefore: install.RefuseArmed,
		Record: func(ctx context.Context, _ install.Checkpoint) error {
			t.rec.noteReset(s.r.now())
			return t.save(ctx, "")
		},
		Progress: func(_ install.Step, line string) { s.progress(ctx, oneLine(line)) },
	}
}

// entryWith is the entry with the account's key. Where the provider
// reports no host key of its rescue system (Hetzner Cloud), the first one
// it shows is trusted if the account says so
// (spec.inspection.passwordToNewHostKey), unless the server turns out to
// run the system on its disks (notDisks); without that setting, ump
// refuses the entry before it arms anything.
func (t *rescueTrip) entryWith(ctx context.Context, p *rescueProvider, signer ssh.Signer, pub sshkey.Public) *install.RescueEntry {
	e := t.entry(ctx, p)
	e.Signers = []ssh.Signer{signer}
	e.Keys = []provider.PublicKey{{Name: keyName(t.s.account), Data: pub.Line}}
	if in := t.s.account.Spec.Inspection; in != nil && in.PasswordToNewHostKey && !p.ReportsRescueHostKeys(e.Machine) {
		e.RescueHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) error { return t.notDisks(ctx, key) }
	}
	return e
}

// notDisks refuses a host key the server showed at the rescue system's
// port when the server is known to run the system on its disks: one of its
// keys is one that a login recorded, or that somebody confirmed for the host's
// own login. ump's library refuses the key it read before the reset itself; a
// server that was off showed none. The known key may be of another type than
// the one shown, so that the server is asked for one of each, and is not
// trusted while it does not answer that.
func (t *rescueTrip) notDisks(ctx context.Context, shown ssh.PublicKey) error {
	known := v1alpha1.HostKeys(t.s.host)
	switch {
	case len(known) == 0:
		return nil
	case slices.Contains(known, ssh.FingerprintSHA256(shown)):
		return errOtherSystem
	}
	for _, typ := range hostKeyTypes(nil, nil, true) {
		key := t.hostKeyAt(ctx, t.address(), rescuePort, typ)
		switch {
		case key == nil:
			return errors.New("the server shows no host key to compare with the recorded one")
		case slices.Contains(known, ssh.FingerprintSHA256(key)):
			return errOtherSystem
		}
	}
	return nil
}

// address is where the server answers.
func (t *rescueTrip) address() string {
	if addr := t.rec.Rescue.Address; addr != "" {
		return addr
	}
	return t.s.host.Status.Addresses.IPv4
}

// begin makes the record of a way into the rescue system: the power the
// server has now, and ump's first checkpoint, which says that the entry
// can work. Nothing is armed.
func (t *rescueTrip) begin(ctx context.Context, signer ssh.Signer, pub sshkey.Public) error {
	p, err := t.provider(ctx)
	if err != nil {
		return err
	}
	e := t.entryWith(ctx, p, signer, pub)
	cp, err := install.StartRescue(e)
	if err != nil {
		return err
	}
	state, err := p.PowerState(ctx, e.Machine)
	if err != nil {
		return t.failed(fmt.Errorf("reading the power of server %s failed: %w", e.Machine.ID, err))
	}
	*t.rec = rescueRecord{Power: v1alpha1.PowerState(state), Rescue: &cp}
	return nil
}

// enter arms the rescue system with the account's key and resets the
// server into it (install.EnterRescue), which sends neither twice. in
// says that the server is there and let meshi in; otherwise out is how the
// run ended: a look again until rescueAnswers after the reset, or an
// error.
func (t *rescueTrip) enter(ctx context.Context, signer ssh.Signer, pub sshkey.Public) (out stepOutcome, in bool) {
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err), false
	}
	err = install.EnterRescue(ctx, t.entryWith(ctx, p, signer, pub), t.rec.Rescue)
	t.recordKeys(ctx, pub)
	switch {
	case err == nil:
		return stepOutcome{}, true
	case errors.Is(err, install.ErrWaited) && !errors.Is(err, errOtherSystem) && !passed(t.rec.ResetAt, rescueAnswers, t.s.r.now()):
		return t.lookAgain("the rescue system does not let meshi in yet: " + oneLine(lastSeen(err).Error())), false
	}
	return stepFailed(t.failed(err)), false
}

// leave disarms the rescue system where this operation's arm may still be
// there (install.LeaveRescue); it neither resets nor switches the server.
func (t *rescueTrip) leave(ctx context.Context) error {
	p, err := t.provider(ctx)
	if err != nil {
		return err
	}
	return t.failed(install.LeaveRescue(ctx, t.entry(ctx, p), t.rec.Rescue))
}

// bootBack brings the server back to how it was before the rescue system:
// off, or started from its disks. It looks at the server first, records
// what it sends before it goes out, and is done once the rescue system is
// gone; a run that ended in between, with a restart of meshi too, goes on
// from the record. A server no reset into the rescue system was recorded
// for is left as it is.
func (t *rescueTrip) bootBack(ctx context.Context) stepOutcome {
	if t.rec.Back == nil {
		t.rec.Back = &rescueBack{}
	}
	if t.rec.ResetAt == nil && t.rec.Back.SentAt == nil {
		return stepDone(outcome{message: "the server was not reset"})
	}
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	if t.rec.Power == v1alpha1.PowerOff {
		return t.switchOff(ctx, p)
	}
	return t.bootDisks(ctx, p)
}

// switchOff switches the server off, hard in the rescue system, which
// keeps nothing on the disks. A server that never let meshi in there, or
// shows another system since, may have started from its disks instead: it
// is asked to shut down first, and switched off hard where it is still on
// after backLimit, also where the provider refused to ask it. Where the data
// on its disks is to stay, it is not (switchOffKept). The power the provider
// tells may lag behind the reset that switched the server on, so that off
// counts at once only for a server that was seen in the rescue system.
func (t *rescueTrip) switchOff(ctx context.Context, p *rescueProvider) stepOutcome {
	m := ispclient.Machine(t.s.host)
	state, err := p.PowerState(ctx, m)
	if err != nil {
		return stepFailed(t.failed(fmt.Errorf("reading the power of server %s failed: %w", m.ID, err)))
	}
	if state == provider.PowerOff {
		if t.rec.Rescue.HostKeys.Rescue == "" && !passed(t.rec.ResetAt, resetTakes, t.s.r.now()) {
			return t.lookAgain("waiting until the power the provider tells is newer than the reset")
		}
		done := stepDone(outcome{message: "the server is switched off again", mutate: func(h *v1alpha1.MeshiHost) { notePower(h, state) }})
		if t.keep != nil {
			t.keep.left("")
			done = done.with(t.checkpoint(), "")
		}
		return done
	}
	if t.keep != nil {
		return t.switchOffKept(ctx, p, state)
	}
	back := t.rec.Back
	switch back.next(t.s.r.now(), t.s.cleaning) {
	case sendIt:
		if back.SentAt == nil && back.AskedAt == nil && t.mayRunDisks(ctx) {
			back.AskedAt = ptrTime(t.s.r.now())
		}
		what := "switching the server off again"
		if back.Soft = !passed(back.AskedAt, backLimit, t.s.r.now()); back.Soft {
			what = "shutting the server down again"
		}
		return t.send(ctx, what, func(ctx context.Context) error { return p.PowerOff(ctx, m, !back.Soft) })
	case giveUp:
		return stepFailed(fmt.Errorf("the provider took the switch-off of server %s, and its power still reads %s after %s", m.ID, state, backLimit))
	}
	return t.lookAgain("waiting until the server is off")
}

// switchOffKept is switchOff for a server that is on, where the data on its
// disks is to stay: a system that was started from them has that data mounted.
// So the power is cut only where a look right before finds the server in the
// rescue system. Any other is asked to shut down, and asked again where the
// provider refused that or did not say that it took it, or where nothing
// answered at the request and something does now: a system that boots takes no
// notice. One that is still on backLimit after the provider took it is left
// on, and the operation says so, as it does where the cleanup's time ends
// before.
func (t *rescueTrip) switchOffKept(ctx context.Context, p *rescueProvider, state provider.PowerState) stepOutcome {
	m, back := ispclient.Machine(t.s.host), t.rec.Back
	if back.next(t.s.r.now(), t.s.cleaning) == lookOn {
		return t.lookAgain("waiting until the server is off")
	}
	seen, _ := t.look(ctx)
	booted := back.Quiet != nil && seen != systemNone
	back.Quiet = back.Quiet.next(seen == systemNone, t.s.r.now())
	switch {
	case seen == systemInRescue:
		t.keep.left("")
		back.Soft = false
		return t.send(ctx, "switching the server off again", func(ctx context.Context) error { return p.PowerOff(ctx, m, true) })
	case seen == systemDisks:
		t.keep.left(leftOn)
	default:
		t.keep.left(leftOnUnseen)
	}
	if back.Soft && back.Accepted && !booted {
		return stepDone(outcome{message: "the server was not switched off", mutate: func(h *v1alpha1.MeshiHost) { notePower(h, state) }}).with(t.checkpoint(), "")
	}
	back.Soft = true
	return t.send(ctx, "shutting the server down again", func(ctx context.Context) error { return p.PowerOff(ctx, m, false) })
}

// mayRunDisks says whether the server may run the system on its disks.
func (t *rescueTrip) mayRunDisks(ctx context.Context) bool {
	if t.rec.Rescue.HostKeys.Rescue == "" {
		return true
	}
	seen, _ := t.look(ctx)
	return seen == systemDisks
}

// bootDisks resets the server back to its disks, once, when the rescue
// system answers; not when the system on its disks does, which counts only
// once the reset into the rescue system had its time, unless the server
// was seen there. A server that answers nothing may still be on its way
// into the rescue system: it is reset backLimit after the reset into it.
// Where data on its disks is to stay, it may as well be on its way back to
// them, or out of reach for a moment: it is reset once it answered nothing
// for backLimit, and a refused connection is an answer. One that answers for
// so long and does not show which system it runs is left alone then, and the
// operation says so. One that did not show all the host keys it was asked for
// may run either system: meshi looks again. After the reset back, a server
// that answers nothing counts as started from its disks where the provider
// took that reset. Where the provider did not say so, it may run the rescue
// system still, and nothing but its own answer tells: a person has to look
// when none comes.
func (t *rescueTrip) bootDisks(ctx context.Context, p *rescueProvider) stepOutcome {
	m := ispclient.Machine(t.s.host)
	back, now := t.rec.Back, t.s.r.now()
	done := stepDone(outcome{message: "the server starts from its disks"})
	reset := func() stepOutcome {
		return t.send(ctx, "resetting the server back to its disks", func(ctx context.Context) error {
			return p.Reboot(ctx, m, provider.RebootHard)
		})
	}
	seen, key := t.look(ctx)
	down := passed(t.rec.ResetAt, backLimit, now)
	if t.keep != nil {
		at := sightSilent
		if seen == systemNone {
			at = t.sight(ctx).seen
		}
		back.Quiet = back.Quiet.next(seen == systemNone && at == sightSilent, now)
		back.Unsure = back.Unsure.next(seen == systemUnknown || at == sightRefused || at == sightOpen, now)
		down = back.Quiet.lasted(backLimit)
	}
	switch {
	case seen == systemDisks:
		if back.SentAt == nil && t.rec.Rescue.HostKeys.Rescue == "" && !passed(t.rec.ResetAt, resetTakes, now) {
			return t.lookAgain("waiting until the reset into the rescue system took effect")
		}
		return done
	case (seen == systemNone || seen == systemUnknown) && back.SentAt != nil:
		switch {
		case back.Accepted && passed(back.SentAt, resetTakes, now):
			return done
		case !back.Accepted && passed(back.SentAt, backLimit, now):
			return stepFailed(fmt.Errorf("the provider did not say whether it took the reset of server %s back to its disks, and the server does not show which system it runs: it may still be the rescue system", m.ID))
		}
		return t.lookAgain("waiting for the server to start from its disks")
	case t.keep != nil && back.Unsure.lasted(backLimit):
		t.keep.left(leftOther)
		return stepDone(outcome{message: "the server was not reset back"}).with(t.checkpoint(), "")
	case seen == systemUnknown:
		return t.lookAgain("waiting for the server to show its host keys")
	case seen == systemNone:
		if down {
			return reset()
		}
		return t.lookAgain("waiting for the server to answer, to reset it back to its disks")
	}
	if t.rec.Rescue.HostKeys.Rescue == "" {
		// Nothing proves that this is the rescue system, and not a system
		// on the server's disks meshi has no host key of: a reset the
		// provider took is the only one.
		back.HostKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		if back.Accepted {
			return t.lookAgain("the server still shows the host key it had before the reset back to its disks")
		}
	}
	switch back.next(now, t.s.cleaning) {
	case sendIt:
		return reset()
	case giveUp:
		return stepFailed(fmt.Errorf("the provider took the reset of server %s back to its disks, and the rescue system still answers after %s", m.ID, backLimit))
	}
	return t.lookAgain("waiting for the rescue system to go down")
}

// backMove is what bootBack does with a server that is still as the
// rescue system left it.
type backMove int

const (
	// lookOn: what was sent needs time.
	lookOn backMove = iota
	// sendIt: nothing was sent yet; or it may not have gone out, and the
	// server shows after resetTakes that it did not; or the system on the
	// disks did not shut down within backLimit; or, in a cleanup, what was
	// sent did nothing within backLimit.
	sendIt
	// giveUp: it did nothing within backLimit.
	giveUp
)

func (b *rescueBack) next(now time.Time, cleaning bool) backMove {
	switch {
	case b.SentAt == nil:
		return sendIt
	case b.Soft:
		if passed(b.SentAt, backLimit, now) {
			return sendIt
		}
		return lookOn
	case !b.Accepted && passed(b.SentAt, resetTakes, now):
		return sendIt
	case b.Accepted && passed(b.SentAt, backLimit, now):
		if cleaning {
			return sendIt
		}
		return giveUp
	}
	return lookOn
}

// send records that call goes out, makes it, and has the step look again
// at what it did. Only what the provider refused did not happen: it fails
// the step (or waits, for a rate limit). A request without an answer may
// have gone out, and the server shows it.
func (t *rescueTrip) send(ctx context.Context, what string, call func(context.Context) error) stepOutcome {
	back := t.rec.Back
	back.SentAt, back.Accepted = ptrTime(t.s.r.now()), false
	if err := t.save(ctx, what); err != nil {
		return stepFailed(err)
	}
	err := call(ctx)
	switch {
	case err == nil || errors.Is(err, provider.ErrActionAccepted):
		back.Accepted = true
		return t.lookAgain("")
	case refusedByProvider(err):
		back.SentAt = nil
		if back.Soft && isRateLimited(err) {
			back.AskedAt = nil
		}
		return stepFailed(errors.Join(t.failed(fmt.Errorf("%s failed: %w", what, err)), t.save(ctx, "")))
	}
	return t.lookAgain(fmt.Sprintf("%s: the provider did not say whether it took the request (%s); meshi looks at the server", what, oneLine(err.Error())))
}

// rescueSystem is which system a server shows, by its host keys.
type rescueSystem int

const (
	// systemNone: nothing answers.
	systemNone rescueSystem = iota
	// systemDisks: the system on the server's disks.
	systemDisks
	// systemInRescue: the rescue system; or, where its host key is not
	// known, a system that shows another key than the ones known of the
	// system on the disks.
	systemInRescue
	// systemUnknown: a system meshi knows no host key of, after a reset
	// back to the disks the provider did not say it took; or one that
	// showed a key meshi does not know and then no other, so that a known
	// one may be among those it did not show; or, where data on the
	// disks is to stay, any that nothing proves to be the rescue system.
	systemUnknown
)

// look says which system the server shows, and the host key it showed. It
// logs in to nothing, but for a rescue system that has to be proved
// (stranger). The host keys known of the system on the disks
// (v1alpha1.HostKeys) are fingerprints of keys of any type, so that a server
// which shows neither system's key is asked for one of each type; one that a
// person confirmed and no login saw is among them: a match says that this is
// that system, and only that it does not match says nothing. ump's rescue
// system, which an install loads from the provider's, counts as a rescue
// system: it runs from memory as well.
func (t *rescueTrip) look(ctx context.Context) (rescueSystem, ssh.PublicKey) {
	cp, back, addr := t.rec.Rescue, t.rec.Back, t.address()
	if back == nil {
		back = &rescueBack{}
	}
	running, known := parseHostKey(cp.HostKeys.Running), v1alpha1.HostKeys(t.s.host)
	rescue, image := parseHostKey(cp.HostKeys.Rescue), parseHostKey(cp.HostKeys.Image)
	if rescue == nil {
		rescue = parseHostKey(back.HostKey)
	}
	types := hostKeyTypes(rescue, running, len(known) > 0)
	if image != nil && !slices.Contains(types, image.Type()) {
		types = append(types, image.Type())
	}
	var shown ssh.PublicKey
	partial := false // it showed a key, and no connection came up for the next
	for _, port := range slices.Compact([]int{t.ownPort(), rescuePort}) {
		for _, typ := range types {
			key := t.hostKeyAt(ctx, addr, port, typ)
			if key == nil {
				partial = shown != nil
				break
			}
			switch {
			case running != nil && sameKey(running, key), slices.Contains(known, ssh.FingerprintSHA256(key)):
				return systemDisks, key
			case rescue != nil && sameKey(rescue, key), image != nil && sameKey(image, key):
				return systemInRescue, key
			case port != rescuePort:
				// no rescue system answers there
				return systemDisks, key
			case shown == nil:
				shown = key
			}
		}
	}
	switch {
	case shown == nil:
		return systemNone, nil
	case t.keep != nil && (!back.Accepted || t.rec.Power == v1alpha1.PowerOff):
		// (a server that was off is switched off: that starts no system; and
		// no look before the install says that its system still has the
		// recorded key)
		notOld := running != nil || seenOwnKey(t.s.host) && t.rec.Power != v1alpha1.PowerOff
		return t.stranger(ctx, shown, !partial && notOld, rescue == nil, image == nil), shown
	case image == nil && !back.Accepted && t.image != nil && t.image():
		// ump's rescue system, whose host key nothing proved: until a
		// reset back took, nothing else shows a key meshi does not know
		return systemInRescue, shown
	case rescue != nil || back.Accepted:
		return systemDisks, shown
	case partial && running == nil && len(known) > 0:
		return systemUnknown, shown
	case back.SentAt == nil || running != nil:
		return systemInRescue, shown
	}
	return systemUnknown, shown
}

// stranger says which system shows a host key that meshi does not know, where
// data on the disks is to stay: it may be the old system, started from them
// again, or another program at the rescue system's port, and a reset would cut
// off what has the data mounted. It is the provider's rescue system where the
// provider reported that key. Else it is one of the two rescue systems where
// meshi has not seen its key yet, and it lets root in with the account's key,
// which both were given: noRescue and noImage say that no key is known of the
// provider's and of ump's. The old system may let root in with it as well, so
// that this proves nothing unless meshi knows the key that the old system had
// when the install began and this one is not it (notOld).
func (t *rescueTrip) stranger(ctx context.Context, key ssh.PublicKey, notOld, noRescue, noImage bool) rescueSystem {
	var reported []provider.HostKeyFingerprint
	if r := t.rec.Rescue.Rescue; r != nil {
		reported = r.HostKeyFingerprints
	}
	switch {
	case len(reported) > 0 && provider.CheckHostKey(reported, key) == nil:
		return systemInRescue
	case t.keep.knows(key):
		return systemDisks
	case notOld && (noRescue && len(reported) == 0 || noImage && t.image != nil && t.image()) && t.letsRootIn(ctx, key):
		return systemInRescue
	}
	return systemUnknown
}

// letsRootIn says whether the system that shows this host key at the rescue
// systems' port lets root in with the account's key. Nothing runs there.
func (t *rescueTrip) letsRootIn(ctx context.Context, key ssh.PublicKey) bool {
	signer, err := t.keep.signer(ctx)
	if err != nil {
		logf.FromContext(ctx).Info("no key to tell the rescue system by", "error", err.Error())
		return false
	}
	c, err := install.Dial(ctx, install.Target{
		Address: net.JoinHostPort(t.address(), strconv.Itoa(rescuePort)), User: "root", Signers: []ssh.Signer{signer},
		HostKeyCallback:   ssh.FixedHostKey(key),
		HostKeyAlgorithms: hostKeyAlgorithms(key.Type()),
		Timeout:           scanTimeout,
		KeepAlive:         -1,
		Dial:              t.s.r.Options.Dial,
	})
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// errHostKeyRead ends a connection once it showed its host key.
var errHostKeyRead = errors.New("the host key is read")

// hostKeyAt reads the host key a server shows at an address and port,
// asking for one of type typ first; nil when nothing answers there.
func (t *rescueTrip) hostKeyAt(ctx context.Context, addr string, port int, typ string) ssh.PublicKey {
	var key ssh.PublicKey
	c, err := install.Dial(ctx, install.Target{
		Address: net.JoinHostPort(addr, strconv.Itoa(port)),
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			key = k
			return errHostKeyRead
		},
		HostKeyAlgorithms: hostKeyAlgorithms(typ),
		Timeout:           scanTimeout,
		KeepAlive:         -1,
		Dial:              t.s.r.Options.Dial,
	})
	if err == nil {
		_ = c.Close()
	}
	return key
}

// hostKeyTypes are the types of host key a server is asked for, one after
// the other: those of the keys known, and one of each where a key of the
// system on its disks is known by its fingerprint only (byFingerprint). An
// ECDSA key has a type for each curve.
func hostKeyTypes(rescue, running ssh.PublicKey, byFingerprint bool) []string {
	var types []string
	add := func(typ string) {
		if !slices.Contains(types, typ) {
			types = append(types, typ)
		}
	}
	for _, key := range []ssh.PublicKey{rescue, running} {
		if key != nil {
			add(key.Type())
		}
	}
	if byFingerprint || len(types) == 0 {
		add(ssh.KeyAlgoED25519)
	}
	if byFingerprint {
		add(ssh.KeyAlgoECDSA256)
		add(ssh.KeyAlgoECDSA384)
		add(ssh.KeyAlgoECDSA521)
		add(ssh.KeyAlgoRSA)
	}
	return types
}

// hostKeyAlgorithms are the host key algorithms asked for, those of typ
// before the others: a server shows one of its keys only, the first type
// asked for that it has.
func hostKeyAlgorithms(typ string) []string {
	all := []string{
		ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256,
	}
	of := []string{typ}
	if typ == ssh.KeyAlgoRSA {
		of = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return append(of, slices.DeleteFunc(all, func(a string) bool { return slices.Contains(of, a) })...)
}

func sameKey(a, b ssh.PublicKey) bool { return bytes.Equal(a.Marshal(), b.Marshal()) }

// parseHostKey reads a host key as a checkpoint and a host's status keep
// it; nil for none.
func parseHostKey(line string) ssh.PublicKey {
	if line == "" {
		return nil
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil
	}
	return key
}

// passed says whether d has passed since at; true without a time.
func passed(at *metav1.Time, d time.Duration, now time.Time) bool {
	return at == nil || !now.Before(at.Add(d))
}

// failed puts the errors of the provider and of ump's library that a
// person has to act on in meshi's words. The others stay as they are: a
// rate limit among them, for which the operation waits.
func (t *rescueTrip) failed(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, install.ErrArmedBefore):
		return errRescueArmed
	case errors.Is(err, errOtherSystem):
		return errOtherSystem
	case errors.Is(err, install.ErrWaited) && errors.Is(err, install.ErrLookAtServer):
		return fmt.Errorf("the server still runs the system it ran before, %s after its reset into the rescue system", rescueAnswers)
	case errors.Is(err, install.ErrWaited):
		return quoting(fmt.Errorf("the rescue system did not let meshi in within %s of the server's reset: %w", rescueAnswers, lastSeen(err)))
	case errors.Is(err, install.ErrLookAtServer) && t.rec.Rescue.Phase == install.PhaseArm:
		return errArmUnknown
	case errors.Is(err, install.ErrLookAtServer):
		return errOtherSystem
	case t.s.account.Spec.Type == v1alpha1.ProviderHetznerCloud && isForbidden(err):
		return errReadToken
	}
	return err
}

// lastSeen is what ump's library met last when its wait for the rescue
// system ran out, without its own words about the length of one run.
func lastSeen(err error) error {
	if many, ok := err.(interface{ Unwrap() []error }); ok {
		if errs := many.Unwrap(); len(errs) > 0 {
			return errs[len(errs)-1]
		}
	}
	return err
}

// isForbidden says whether a provider refused a request for what the
// credentials may do. A limit of the account, which Hetzner Cloud answers
// with the same status, is none.
func isForbidden(err error) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden &&
		!isRateLimited(err) && apiErr.Code != "resource_limit_exceeded"
}

// refusedByProvider says whether an error is the provider's refusal of a
// request, which then did nothing: an answer with an error status, but not
// a gateway's, behind which the request may have been carried out, and
// not one about an action it took before.
func refusedByProvider(err error) bool {
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || errors.Is(err, provider.ErrActionAccepted) {
		return false
	}
	return apiErr.Status >= 400 && apiErr.Status != http.StatusBadGateway && apiErr.Status != http.StatusGatewayTimeout
}

// keyName is the name meshi gives an account's key at the ISP.
func keyName(acct *v1alpha1.MeshiAccount) string {
	return "meshi-" + acct.Namespace + "-" + acct.Name
}

// recordKeys writes the keys the way into the rescue system registered at
// the ISP to the account's status.keysAtISP, those it does not list yet;
// the operation goes on when that fails, and its next call tries again.
// The oldest entries go beyond v1alpha1.MaxKeysAtISP.
//
// It writes also when the step's time ran out, or meshi stops: a later way
// in finds the key at the ISP and does not say who registered it.
func (t *rescueTrip) recordKeys(ctx context.Context, pub sshkey.Public) {
	if t.rec.Rescue.Rescue == nil || len(t.rec.Rescue.Rescue.RegisteredKeys) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keysTimeout)
	defer cancel()
	r, acct := t.s.r, t.s.account.DeepCopy()
	now := r.now()
	err := patchStatus(ctx, r.patcher(), acct, func(acct *v1alpha1.MeshiAccount) {
		keys := acct.Status.KeysAtISP
		for _, md5 := range t.rec.Rescue.Rescue.RegisteredKeys {
			if slices.ContainsFunc(keys, func(k v1alpha1.KeyAtISP) bool { return k.FingerprintMD5 == md5 }) {
				continue
			}
			key := v1alpha1.KeyAtISP{FingerprintMD5: md5, Name: keyName(acct), RegisteredAt: ptrTime(now)}
			if md5 == pub.MD5 {
				key.FingerprintSHA256 = pub.SHA256
			}
			keys = append(slices.Clone(keys), key)
		}
		if n := len(keys) - v1alpha1.MaxKeysAtISP; n > 0 {
			keys = slices.Clone(keys[n:])
		}
		acct.Status.KeysAtISP = keys
	})
	if err != nil {
		logf.FromContext(ctx).Error(err, "recording the keys registered at the ISP failed", "keys", t.rec.Rescue.Rescue.RegisteredKeys)
	}
}
