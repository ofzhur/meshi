// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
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
	// again. A look takes up to two connections of a system that nobody
	// knows, which may limit them (rescueWaits).
	rescueLook = 15 * time.Second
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
	// answerHolds is how soon after the rescue system answered a look has to
	// come to find that one still (lookBack). A server that restarts into
	// another system answers nothing for a while first, which looks that come
	// so soon after one another see.
	answerHolds = 45 * time.Second
	// scanTimeout is how long reading a host key may take.
	scanTimeout = 5 * time.Second
	// keysTimeout is how long writing down the keys at the ISP may take.
	keysTimeout = 10 * time.Second
)

// rescueWaits are how long one run of a step waits for the server; it
// looks again after rescueLook. A run that began after the reset asks half as
// often (enter): what answers may be the server's own system, which counts the
// logins that it refuses, and a firewall there the connections. ufw's limit,
// for one, refuses the sixth within 30 seconds.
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

// errOtherStart is errOtherSystem of a server that was off as meshi started it.
var errOtherStart = errors.New("after its start the server runs another system than the provider's rescue system")

// errOldRescue is why a server that waited in the rescue system is not taken
// for one that the reset started again.
var errOldRescue = errors.New("the server still runs the rescue system that it waited in")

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
	// provider refused it. For an install that starts in the rescue system
	// that the server waited in, it is when the jump out of that was
	// recorded (installRecord.noteJump): nothing resets that server.
	ResetAt *metav1.Time `json:"resetAt,omitempty"`
	// Rescue is the checkpoint of ump's library.
	Rescue *install.Checkpoint `json:"rescue,omitempty"`
	// Asked says that the system whose host key Rescue holds as the rescue
	// system's was asked what it runs from before. A meshi whose ump did not
	// ask (before v0.13) may have kept the key of the server's own system.
	Asked bool `json:"asked,omitempty"`
	// Answered is when the provider's rescue system, which said what it runs
	// from, last answered, as far as the looks at the server go on from there
	// (lookBack): a server that shows no host key by then still runs it. nil
	// where another system may run: it was seen, a connection to the rescue
	// system was lost, or the server answered nothing for a moment.
	Answered *metav1.Time `json:"answered,omitempty"`
	// Shown are the host keys that the system showed which the server ran last
	// at the rescue systems' port, one of each type, and NotAsked are the types
	// that it was not asked for yet (hostKeys).
	Shown    []string `json:"shown,omitempty"`
	NotAsked []string `json:"notAsked,omitempty"`
	// Own is there once the server was seen to run its own system again after
	// the reset, and not the rescue system.
	Own *ownSystem `json:"own,omitempty"`
	// Waited is what status.waiting said, right before, of a server that waited
	// in the rescue system or is still there: a cleanup does not start it from
	// its disks. nil for any other.
	Waited *v1alpha1.HostWaiting `json:"waited,omitempty"`
	// Shut is the record of the shutdown of the system that the server ran
	// before; nil for an action that asks for none in this way.
	Shut *shutRecord `json:"shut,omitempty"`
	// Lost is there once the database may have lost what the operation did last
	// (lost.go): the rest of the record says how the server was before.
	Lost *lostRecord `json:"lostChanges,omitempty"`
	// Back is the way back: bootBack's record.
	Back *rescueBack `json:"back,omitempty"`
	// Left is how the cleanup left the server (leftRuns and the like), for
	// the message; "" where nothing is to be said of it, or the cleanup did
	// not come to it. LeftKey is, with leftRescue, the host key that the rescue
	// system showed then, where nothing else here holds it (leftIn).
	Left    string `json:"left,omitempty"`
	LeftKey string `json:"leftKey,omitempty"`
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
	// Again is how often the server was started once more although the provider
	// had taken the start or the reset before, as it called the server off
	// (unanswered).
	Again int `json:"again,omitempty"`
	// Done says that bootBack came to its end: what the server was left as is in
	// Left, "" for as it was before.
	Done bool `json:"done,omitempty"`
	// HostKey is the host key the rescue system showed, where the way into
	// it pinned none (it never let meshi in).
	HostKey string `json:"hostKey,omitempty"`
	// Quiet is how long the server has answered nothing, and Unsure how long
	// nothing has shown which system it runs, though it answers, or meshi could
	// not look (lookBack); nil while the last look said something else.
	Quiet  *stretch `json:"quiet,omitempty"`
	Unsure *stretch `json:"unsure,omitempty"`
}

// A stretch is the time over which each look at a server came to the same.
// Looks that lie far apart say little of the time between them: the server may
// have been started, or been in reach. So of the time before a look that comes
// late only stretchGap counts (Since moves on by the rest), and a look after
// more than stretchAway begins a new stretch.
type stretch struct {
	Since metav1.Time `json:"since"`
	Last  metav1.Time `json:"last"`
}

const (
	// stretchGap is how much of the time between two looks counts. It is less
	// than any stretch that something is done after, so that two looks alone
	// never make one: downQuiet takes three, and backLimit five.
	stretchGap = 75 * time.Second
	// stretchAway is how far apart two looks of a stretch may lie. They lie
	// further apart than meshi asks for (rescueLook) while its workers are busy
	// with other hosts: with the four of the default, by about ten seconds for
	// each host that waits for its server too. meshi was away for longer than
	// that, or waited for the provider's rate limit (RateLimitDelay).
	stretchAway = 4 * time.Minute
)

// next is the stretch after a look now that came to the same, or did not.
func (st *stretch) next(same bool, now time.Time) *stretch {
	at := metav1.NewTime(now)
	switch {
	case !same:
		return nil
	case st == nil || now.After(st.Last.Add(stretchAway)):
		return &stretch{Since: at, Last: at}
	}
	since := st.Since
	if late := now.Sub(st.Last.Add(stretchGap)); late > 0 {
		since = metav1.NewTime(since.Add(late))
	}
	return &stretch{Since: since, Last: at}
}

// lasted says whether the stretch, which the last look is a part of, is as
// long as d.
func (st *stretch) lasted(d time.Duration) bool {
	return st != nil && !st.Last.Time.Before(st.Since.Add(d))
}

// cleanup says what is left to undo, as the cleanup steps that do it:
// nothing while no arm of this operation may have gone out, so that a
// rescue system someone else armed stays armed; the arm, while no reset
// may have, nor a request to shut down; else both. A server that waited in the
// rescue system is not started from its disks: its old system stopped when it
// was moved there.
func (rec *rescueRecord) cleanup() []string {
	switch {
	case rec.Rescue == nil || rec.Rescue.Rescue == nil:
		return nil
	case rec.touched() && rec.Waited != nil:
		return []string{v1alpha1.StepLeaveRescue}
	case rec.touched():
		return []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack}
	case rec.Rescue.Rescue.Armed:
		return []string{v1alpha1.StepLeaveRescue}
	}
	return nil
}

// waitedIn says whether a host key is that of the rescue system in which the
// server waited before the operation.
func (rec *rescueRecord) waitedIn(key ssh.PublicKey) bool {
	if rec.Waited == nil {
		return false
	}
	pinned := parseHostKey(rec.Waited.HostKey)
	return pinned != nil && sameKey(pinned, key)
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
	// signer is the account's key, which the rescue systems were given.
	signer func(context.Context) (ssh.Signer, error)
	// image, where it is set, says whether ump's rescue system may run on
	// the server, which an install loads from the provider's; nil for an
	// action that never loads it.
	image func() bool
	// keep is set where data on the server's disks is to stay. Somebody may
	// have started the server from them meanwhile, and that system has the
	// data mounted: neither a look without an answer nor a host key that meshi
	// does not know is then a reason to cut it off.
	keep *keptDisks
	// rearm says that a rescue system which was armed before is armed anew: the
	// server is claimed, and nobody else starts it (give-back).
	rearm bool
	// off says that the server is off as it is started into the rescue system
	// (toRescue), and told is the power that the provider told of one that settled
	// leaves as it is; "" where it was not asked, or did not say.
	off  bool
	told provider.PowerState
	// says is what the system that the last look found on the server's disks
	// says of itself (asks); "" where a host key or a port told. offDisk is set
	// where that look asked a system which runs from no disk, or cannot tell,
	// and noKey where it could ask none, as the account has another key by now.
	// at is what its connections came to.
	says    string
	offDisk bool
	noKey   bool
	at      sight
	// proven is when a new server that meshi moves by itself was asked last, in this run
	// of the step, and proved that nobody uses it (provesStill); nil for any other server.
	proven *time.Time
}

// keptDisks is what the way back needs to know where data on the server's
// disks is to stay.
type keptDisks struct {
	// knows says whether a host key is one that the server showed before.
	knows func(ssh.PublicKey) bool
	// port is the SSH port that the operation recorded of the system on the
	// disks (installRecord.Port); 0 for none.
	port int
	// wrote says whether the disks may have been written: a system that runs
	// from them may then be the new one.
	wrote func() bool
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

// save records the checkpoint, before a side effect. The write that says that a
// server which waits in the rescue system is reset says that it leaves it, too
// (takesOut).
func (t *rescueTrip) save(ctx context.Context, progress string) error {
	return t.s.recordWith(ctx, t.checkpoint(), progress, t.rec.takesOut(t.s))
}

// runningPort is the SSH port of the system that the server runs before its
// reset: that of the rescue system where it waits in one.
func (t *rescueTrip) runningPort() int {
	if t.rec.Waited != nil {
		return rescuePort
	}
	return t.ownPort()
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
	s, before := t.s, install.RefuseArmed
	if t.rearm {
		before = install.ReplaceArmed
	}
	return &install.RescueEntry{
		Provider: p, Machine: ispclient.Machine(s.host),
		Dial: s.r.Options.Dial, RunningPort: t.runningPort(), Waits: rescueWaits,
		ArmedBefore: before,
		Record: func(ctx context.Context, _ install.Checkpoint) error {
			t.rec.noteReset(s.r.now())
			return t.save(ctx, "")
		},
		Progress: func(_ install.Step, line string) { s.progress(ctx, oneLine(line)) },
	}
}

// entryWith is the entry with the account's key. Where the provider
// reports no host key of its rescue system (Hetzner Cloud), the first one
// it shows is trusted if the account says so (TrustsFirstHostKey), unless
// the server turns out to run the system on its disks (notDisks); without
// that setting, ump refuses the entry before it arms anything.
func (t *rescueTrip) entryWith(ctx context.Context, p *rescueProvider, signer ssh.Signer, pub sshkey.Public) *install.RescueEntry {
	e := t.entry(ctx, p)
	e.Signers = []ssh.Signer{signer}
	e.Keys = []provider.PublicKey{{Name: keyName(t.s.account, pub.MD5), Data: pub.Line}}
	if v1alpha1.TrustsFirstHostKey(t.s.account) && !p.ReportsRescueHostKeys(e.Machine) {
		e.RescueHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) error { return t.notDisks(ctx, key) }
	}
	return e
}

// notDisks refuses a host key the server showed at the rescue system's
// port when the server is known to run the system on its disks: one of its
// keys is one that a login recorded, or that somebody confirmed for the host's
// own login, or that it showed before it was shut down. ump's library refuses
// the key it read before the reset itself; a server that was off showed none.
// The known key may be of another type than the one shown, so that the server is
// asked for one of each, once, and is not trusted while it does not answer that.
// The rescue system that a server waited in before the reset is not the one that
// the reset starts either.
func (t *rescueTrip) notDisks(ctx context.Context, shown ssh.PublicKey) error {
	known := t.ownKeys()
	isKnown := func(key ssh.PublicKey) bool { return slices.Contains(known, ssh.FingerprintSHA256(key)) }
	switch {
	case t.rec.waitedIn(shown):
		return errOldRescue
	case len(known) == 0:
		return nil
	case isKnown(shown):
		return errOtherSystem
	}
	keys, all := t.hostKeys(ctx, shown)
	switch {
	case slices.ContainsFunc(keys, isKnown):
		return errOtherSystem
	case !all:
		return errors.New("the server shows no host key to compare with the recorded one")
	}
	return nil
}

// address is where the server answers: as the provider said when it armed the
// rescue system, and before that as it lists the server.
func (t *rescueTrip) address() string {
	if t.rec.Rescue != nil && t.rec.Rescue.Address != "" {
		return t.rec.Rescue.Address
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

// enter arms the rescue system with the account's key, where arm did not do
// that before, and resets the server into it, or switches on one that is off
// (install.EnterRescue), which sends neither twice. in says that the server is
// there and let meshi in; otherwise out is how the run ended: a look again until
// rescueAnswers after the reset, or an error, which comes sooner where the server
// runs its own system again (ownRuns; a run that sent the reset leaves that to
// the next one).
func (t *rescueTrip) enter(ctx context.Context, signer ssh.Signer, pub sshkey.Public) (out stepOutcome, in bool) {
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err), false
	}
	p.off = t.off
	reset := t.rec.ResetAt != nil
	e := t.entryWith(ctx, p, signer, pub)
	if reset {
		e.Waits.Poll *= 2
	}
	say := e.Progress
	e.Progress = func(step install.Step, line string) { say(step, t.startLine(p, line)) }
	if record := e.Record; !t.rec.sawRescue() {
		// ump asks a system what it runs from before it keeps its key; one that
		// is there already may be from a meshi whose ump did not ask
		e.Record = func(ctx context.Context, cp install.Checkpoint) error {
			if t.rec.Asked = cp.HostKeys.Rescue != ""; t.rec.Asked {
				t.rec.Answered = ptrTime(t.s.r.now())
			}
			return record(ctx, cp)
		}
	}
	err = install.EnterRescue(ctx, e, t.rec.Rescue)
	t.recordKeys(ctx, pub)
	if p.taken && t.rec.Shut != nil {
		t.rec.Shut.Taken = true
	}
	if err == nil {
		t.rec.Own = nil
		return stepOutcome{}, true
	}
	if err := p.startErr; err != nil && !refusedByProvider(err) && !errors.Is(err, provider.ErrActionAccepted) {
		return t.lookAgain("the provider did not say whether it took the start of the server (" + oneLine(err.Error()) + "); meshi looks at it"), false
	}
	if reset {
		if out, own := t.ownRuns(ctx, err); own {
			return out, false
		}
	}
	if waited(err) && !passed(t.rec.ResetAt, rescueAnswers, t.s.r.now()) {
		return t.lookAgain("the rescue system does not let meshi in yet: " + oneLine(lastSeen(err).Error())), false
	}
	return stepFailed(t.failed(t.startFailed(p, err))), false
}

// leave disarms the rescue system where this operation's arm may still be
// there (install.LeaveRescue); it neither resets nor switches the server. A
// provider that restarts a server as it disarms it (RescueReboots) is not asked
// to for one that runs its own system.
func (t *rescueTrip) leave(ctx context.Context) error {
	p, err := t.provider(ctx)
	if err != nil {
		return err
	}
	if t.rec.Own != nil && p.RescueReboots(ispclient.Machine(t.s.host)) {
		logf.FromContext(ctx).Info("the rescue system stays armed: disarming it would restart the server, which runs its own system")
		return nil
	}
	if t.rec.Waited != nil && t.s.cleaning && p.RescueReboots(ispclient.Machine(t.s.host)) {
		logf.FromContext(ctx).Info("the rescue system stays armed: disarming it would restart the server, which waited there, from its disks")
		return nil
	}
	return t.failed(install.LeaveRescue(ctx, t.entry(ctx, p), t.rec.Rescue))
}

// bootBack brings the server back to how it was before the rescue system:
// off, or started from its disks. It looks at the server first, records
// what it sends before it goes out, and is done once the rescue system is
// gone; a run that ended in between, with a restart of meshi too, goes on
// from the record. A server no reset into the rescue system was recorded
// for is left as it is, unless its system was asked to shut down (watch), and so
// is one that was seen to run its own system after that reset (Own), unless it
// shows the rescue system by now: that was armed for a while, and somebody may
// have restarted the server.
func (t *rescueTrip) bootBack(ctx context.Context) stepOutcome {
	if t.rec.Back == nil {
		t.rec.Back = &rescueBack{}
	}
	if !t.rec.touched() && t.rec.Back.SentAt == nil {
		return stepDone(outcome{message: "the server was not reset"})
	}
	out := t.wayBack(ctx)
	if out.done != nil {
		t.rec.Back.Done = true
		out = out.with(t.checkpoint(), "")
	}
	return out
}

// wayBack is bootBack for a server that was reset into the rescue system.
func (t *rescueTrip) wayBack(ctx context.Context) stepOutcome {
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	if t.rec.pressed() && (t.rec.ResetAt == nil || t.rec.Shut.OffAgain || t.rec.Shut.Silent) {
		return t.watch(ctx, p)
	}
	if t.rec.Own != nil {
		if seen, _ := t.look(ctx); seen != systemInRescue && !t.offDisk {
			return t.leaveOwn(ctx, p, seen)
		}
		t.rec.Own = nil
	}
	if t.rec.Power == v1alpha1.PowerOff {
		return t.switchOff(ctx, p)
	}
	return t.bootDisks(ctx, p)
}

// power is the power that the provider tells of the server.
func (t *rescueTrip) power(ctx context.Context, p *rescueProvider) (provider.PowerState, error) {
	m := ispclient.Machine(t.s.host)
	state, err := p.PowerState(ctx, m)
	if err != nil {
		return state, t.failed(fmt.Errorf("reading the power of server %s failed: %w", m.ID, err))
	}
	return state, nil
}

// sawRescue says whether the provider's rescue system let meshi in, and
// provedRescue whether it was also asked what it runs from.
func (rec *rescueRecord) sawRescue() bool {
	return rec.Rescue != nil && rec.Rescue.HostKeys.Rescue != ""
}

func (rec *rescueRecord) provedRescue() bool { return rec.sawRescue() && rec.Asked }

// lookBack is look for the way back, where a server that shows no host key may
// run its own system. That one is not to be cut off, so that only a server that
// answers nothing for backLimit counts as one that runs nothing (Quiet). One
// that refuses connections, or takes them and shows no key, runs something: a
// firewall may limit the connections, and OpenSSH drops those of an address
// whose logins it refused too often. It is systemUnknown, as is one that meshi
// cannot look at from here (sightUnsure).
//
// But where the provider's rescue system answered within answerHolds before
// (Answered), the server did not start another one meanwhile: it is that one,
// which hangs, and stays it while look after look comes that soon and finds the
// same. It counts as such backLimit after the reset into it, or at once for a
// server that is to be switched off. Silence may be a restart, and ends that; so
// does ump's rescue system, once it may have been started. (Where the data on
// the disks is to stay it may be mounted by then: that needs proof.)
//
// A server that let meshi in there, and that is to be reset back to its disks,
// is waited for while meshi has no way to it, however long that takes (the
// cleanup's time ends it): left alone, it would stay in the rescue system.
// Nothing is sent to it meanwhile, and the first look that gets through counts.
func (t *rescueTrip) lookBack(ctx context.Context) (rescueSystem, ssh.PublicKey) {
	rec, back, now := t.rec, t.rec.Back, t.s.r.now()
	still := t.keep == nil && back.SentAt == nil && (t.image == nil || !t.image()) && !passed(rec.Answered, answerHolds, now)
	seen, key := t.look(ctx)
	switch {
	case key != nil || t.at == sightSilent:
	case still && t.at == sightUnsure:
		return systemNone, nil
	case still:
		rec.Answered = ptrTime(now)
		if rec.Power != v1alpha1.PowerOff && !passed(rec.ResetAt, backLimit, now) {
			return systemNone, nil
		}
		return systemInRescue, nil
	case t.at == sightUnsure && t.keep == nil && back.SentAt == nil && rec.provedRescue() && rec.Power != v1alpha1.PowerOff:
		rec.Answered, back.Quiet, back.Unsure = nil, nil, nil
		return systemNone, nil
	default:
		seen = systemUnknown
	}
	if seen != systemInRescue {
		rec.Answered = nil
	}
	back.Quiet = back.Quiet.next(seen == systemNone, now)
	back.Unsure = back.Unsure.next(seen == systemUnknown, now)
	return seen, key
}

// switchOff switches the server off, hard where the look right before finds it in
// the rescue system, which keeps nothing on the disks. Any other may have started
// from its disks: it never let meshi in there, or somebody started it since, also
// after a switch-off went out. Where its own system answers in place of the rescue
// system, or one that nobody can place (leaveUnsure), it is left on, and the
// operation says so. Any other is asked to shut down first, one that answers nothing
// once that lasted for backLimit, also where the provider refused to ask it. After
// another backLimit one that answers nothing is switched off hard where that cuts
// off nothing (mayCut), and left on where its own system may run there; one that
// shows its own system then, or one that nobody can place, is left on too. Where the
// data on its disks is to stay, the power is cut in the rescue system only
// (switchOffKept). The power the provider tells may lag behind the reset that
// switched the server on, so that off counts at once only for a server that was seen
// in the rescue system. A provider that counts the requests is not asked for it on
// each look (offDue), nor so soon again for a switch-off that it refused, or did not
// say it took.
func (t *rescueTrip) switchOff(ctx context.Context, p *rescueProvider) stepOutcome {
	m, back, now := ispclient.Machine(t.s.host), t.rec.Back, t.s.r.now()
	seen, looked, next := systemNone, false, back.next(now, t.s.cleaning)
	counts := t.rec.Shut != nil && t.counts()
	if counts && next == sendIt && !passed(back.SentAt, backLimit, now) {
		next = lookOn // (it did not say that it took that, and is given longer)
	}
	if t.keep == nil && !t.offDue(now) {
		switch next {
		case lookOn:
			return t.lookAgain(untilOff)
		case sendIt:
			seen, _ = t.lookBack(ctx)
			looked = true
			if waits := t.waitsToSwitch(seen); waits != "" {
				return t.lookAgain(waits)
			}
		}
	}
	state, err := t.askPower(ctx, p)
	if err != nil {
		return stepFailed(err)
	}
	if state == provider.PowerOff {
		if !t.rec.provedRescue() && !passed(t.rec.ResetAt, resetTakes, t.s.r.now()) {
			return t.lookAgain("waiting until the power the provider tells is newer than the reset")
		}
		t.rec.Left = ""
		return stepDone(outcome{message: "the server is switched off again", mutate: func(h *v1alpha1.MeshiHost) { notePower(h, state) }}).with(t.checkpoint(), "")
	}
	if t.keep != nil {
		return t.switchOffKept(ctx, p, state)
	}
	switch next {
	case sendIt:
		if !looked {
			seen, _ = t.lookBack(ctx)
		}
		if waits := t.waitsToSwitch(seen); waits != "" {
			return t.lookAgain(waits)
		}
		asked := back.AskedAt != nil && passed(back.AskedAt, backLimit, now)
		hard := seen == systemInRescue
		switch {
		case hard:
		case seen == systemDisks && !t.rec.provedRescue():
			return t.foundOwn(state)
		case seen == systemUnknown && !t.rec.provedRescue():
			return t.leaveUnsure(state)
		case seen == systemDisks && asked:
			return t.leaves(leftOn, state)
		case seen == systemUnknown && asked:
			return t.leaves(leftOnUnseen, state)
		case seen == systemNone && asked:
			if hard, err = t.mayCut(ctx); err != nil {
				return stepFailed(err)
			}
			if !hard {
				return t.leaves(leftOnUnseen, state)
			}
		case back.AskedAt == nil:
			back.AskedAt = ptrTime(now)
		}
		if sh := t.rec.Shut; sh != nil && (back.SentAt == nil || back.Soft && hard) {
			sh.Looks = quickLooks - startLooks // (it goes off soon, if it does)
		}
		what := "switching the server off again"
		if back.Soft = !hard; back.Soft {
			what = "shutting the server down again"
		}
		out := t.send(ctx, what, func(ctx context.Context) error { return p.PowerOff(ctx, m, hard) })
		if out.err != nil && counts {
			out.after = slowLook
		}
		return out
	case giveUp:
		return stepFailed(fmt.Errorf("the provider took the switch-off of server %s, and its power still reads %s after %s", m.ID, state, backLimit))
	}
	return t.lookAgain(untilOff)
}

// untilOff is the progress line of a server that was asked to go off, or was
// switched off.
const untilOff = "waiting until the server is off"

// waitsToSwitch says what switchOff waits for before it sends something to a server
// that shows this system, or leaves it as it is; "" for nothing.
func (t *rescueTrip) waitsToSwitch(seen rescueSystem) string {
	back := t.rec.Back
	switch {
	case seen == systemUnknown && !t.rec.provedRescue() && back.SentAt == nil && !back.Unsure.lasted(backLimit):
		return "waiting for the server to show which system it runs"
	case seen == systemNone && back.AskedAt == nil && !back.Quiet.lasted(backLimit):
		return "waiting for the server to answer, to switch it off again"
	}
	return ""
}

// switchOffKept is switchOff for a server that is on, where the data on its
// disks is to stay: a system that was started from them has that data mounted.
// So the power is cut only where a look right before finds the server in the
// rescue system. Any other is asked to shut down, but not the server's own
// system that answers in place of the rescue system, or what may be that
// (leaveUnsure), and one that answers nothing and never let meshi in only once
// that lasted for backLimit. It is asked again where the provider refused that
// or did not say that it took it, or where nothing told at the request what the
// server runs and something does now: a system that boots takes no notice. One
// that is still on backLimit after the provider took it is left on, and the
// operation says so, as it does where the cleanup's time ends before.
func (t *rescueTrip) switchOffKept(ctx context.Context, p *rescueProvider, state provider.PowerState) stepOutcome {
	m, back := ispclient.Machine(t.s.host), t.rec.Back
	if back.next(t.s.r.now(), t.s.cleaning) == lookOn {
		return t.lookAgain(untilOff)
	}
	quiet, unsure := back.Quiet != nil, back.Unsure != nil
	seen, _ := t.lookBack(ctx)
	booted := quiet && seen != systemNone || unsure && seen == systemDisks
	switch {
	case seen == systemInRescue:
		t.rec.Left = ""
		back.Soft = false
		return t.send(ctx, "switching the server off again", func(ctx context.Context) error { return p.PowerOff(ctx, m, true) })
	case seen == systemDisks && !t.rec.provedRescue():
		return t.foundOwn(state)
	case seen == systemUnknown && !t.rec.provedRescue() && !t.offDisk:
		return t.leaveUnsure(state)
	case seen == systemNone && !t.rec.provedRescue() && back.SentAt == nil && !back.Quiet.lasted(backLimit):
		return t.lookAgain("waiting for the server to answer, to switch it off again")
	case seen == systemDisks:
		t.rec.Left = leftOn
	default:
		t.rec.Left = leftOnUnseen
	}
	if back.Soft && back.Accepted && !booted {
		return t.leaves(t.rec.Left, state)
	}
	back.Soft = true
	return t.send(ctx, "shutting the server down again", func(ctx context.Context) error { return p.PowerOff(ctx, m, false) })
}

// bootDisks resets the server back to its disks, once, when the rescue
// system answers; not when the system on its disks does, which counts only
// once the reset into the rescue system had its time, unless the server
// was seen there. One that answers nothing for backLimit is reset as well: it
// may hang on its way into the rescue system, or in it (lookBack). Any server
// that does not show for so long which system it runs is left alone then, and
// the operation says so. After the reset back, a server that shows nothing
// counts as started from its disks where the provider took that reset; one that
// was shut down for this operation has some more time to answer, and a message
// says whether it did (unanswered). Where the provider did not say so, it may
// run the rescue system still, and nothing but its own answer tells: a person has
// to look when none comes. One that shows the same key as before that reset for
// backLimit is reset again only where that is a rescue system's for sure, and
// else left alone. So is one that runs a rescue system which nobody knows, long
// after a move back that nobody asked for: somebody else may have started that.
func (t *rescueTrip) bootDisks(ctx context.Context, p *rescueProvider) stepOutcome {
	m := ispclient.Machine(t.s.host)
	back, now := t.rec.Back, t.s.r.now()
	done := stepDone(outcome{message: "the server starts from its disks"})
	reset := func() stepOutcome {
		return t.send(ctx, "resetting the server back to its disks", func(ctx context.Context) error {
			return p.Reboot(ctx, m, provider.RebootHard)
		})
	}
	seen, key := t.lookBack(ctx)
	switch {
	case seen == systemDisks && back.SentAt == nil && !t.rec.provedRescue():
		if !passed(t.rec.ResetAt, resetTakes, now) {
			return t.lookAgain("waiting until the reset into the rescue system took effect")
		}
		return t.foundOwn("")
	case seen == systemDisks:
		return done
	case (seen == systemNone || seen == systemUnknown) && back.SentAt != nil:
		switch {
		case passed(back.SentAt, resetTakes, now) && t.rec.Shut != nil:
			return t.unanswered(ctx, p)
		case back.Accepted && passed(back.SentAt, resetTakes, now):
			return done
		case !back.Accepted && passed(back.SentAt, backLimit, now):
			return stepFailed(t.notShown())
		}
		return t.lookAgain("waiting for the server to start from its disks")
	case back.Unsure.lasted(backLimit):
		return t.leaves(leftOther, "")
	case seen == systemUnknown:
		return t.lookAgain("waiting for the server to show its host keys")
	case back.Quiet.lasted(backLimit):
		return t.wake(ctx, p, reset)
	case seen == systemNone:
		return t.lookAgain("waiting for the server to answer, to reset it back to its disks")
	}
	if !t.rec.sawRescue() {
		if back.SentAt == nil && t.somebodysRescue(key, t.rec.ResetAt) {
			return t.leaves(leftOther, "")
		}
		// Where the provider did not report this host key, a system that runs
		// from memory or cannot tell what it runs from is all that this is
		// known to be: a reset the provider took is the only one.
		back.HostKey = hostKeyLine(key)
		switch {
		case !back.Accepted || t.reported(key):
		case passed(back.SentAt, backLimit, now):
			return t.leaves(leftOther, "")
		default:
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

// notShown is the end of a step after which nobody knows whether the provider took
// the reset back to the disks.
func (t *rescueTrip) notShown() error {
	return fmt.Errorf("the provider did not say whether it took the reset of server %s back to its disks, and the server does not show which system it runs: it may still be the rescue system", ispclient.Machine(t.s.host).ID)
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
	// known, a system that does not run from a disk, or cannot tell (asks).
	systemInRescue
	// systemUnknown: a system meshi knows no host key of, and that nobody
	// could ask what it runs from; or one that takes connections and shows no
	// host key; or, where data on the disks is to stay, any that nothing proves
	// to be one of the two others.
	systemUnknown
	// systemWaited: the rescue system that the server waited in before the
	// operation (Waited): no reset restarted it.
	systemWaited
)

// look says which system the server shows, and the host key it showed. The
// host keys known of the system on the disks (ownKeys) are
// fingerprints of keys of any type, so that a server which shows neither
// system's key is asked for one of each type; one that a person confirmed and
// no login saw is among them: a match says that this is that system, and only
// that it does not match says nothing. A key that says nothing has meshi log in
// and ask what the system runs from (stranger), as one does that was kept as
// the rescue system's and nobody asked (Asked). ump's rescue system, which an
// install loads from the provider's, counts as a rescue system: it runs from
// memory as well.
func (t *rescueTrip) look(ctx context.Context) (rescueSystem, ssh.PublicKey) {
	cp, back := t.rec.Rescue, t.rec.Back
	if back == nil {
		back = &rescueBack{}
	}
	t.says, t.offDisk, t.noKey, t.at = "", false, false, sightSilent
	if port := t.ownPort(); port != rescuePort {
		if key := t.hostKeyAt(ctx, port); key != nil {
			return systemDisks, key // no rescue system answers there
		}
	}
	running, known := parseHostKey(cp.HostKeys.Running), t.ownKeys()
	rescue, image := parseHostKey(cp.HostKeys.Rescue), parseHostKey(cp.HostKeys.Image)
	pinned := rescue != nil
	if !pinned {
		rescue = parseHostKey(back.HostKey)
	}
	if !pinned && (t.rec.Waited != nil || t.keep == nil && mayRunThere(t.s.host.Status.Waiting)) {
		// What ran before the reset is no proof of the server's own system where
		// that may have been a rescue system: one that an operation started and
		// nobody could log in to, or one that ran on although somebody asked for a
		// restart. A reset that did nothing leaves it there. (Each start of a
		// rescue system makes a new key: once this operation's was seen, what
		// shows the key from before runs from the disks.)
		running = nil
	}
	keys, all := t.hostKeys(ctx, nil)
	for _, key := range keys {
		switch {
		case t.rec.waitedIn(key):
			// (ump's checkpoint has it as the key of the system that ran before)
			return systemWaited, key
		case running != nil && sameKey(running, key), slices.Contains(known, ssh.FingerprintSHA256(key)):
			return systemDisks, key
		case t.rec.ResetAt == nil && t.rec.unplaced() && t.rec.ranBefore(key):
			// it still runs what it ran, and nobody could ask that before
			return systemUnknown, key
		case image != nil && sameKey(image, key):
			return systemInRescue, key
		case rescue != nil && sameKey(rescue, key):
			if pinned && !t.rec.Asked && !t.reported(key) {
				return t.asks(ctx, key), key
			}
			return systemInRescue, key
		}
	}
	loaded := image == nil && t.image != nil && t.image() // ump's may run, and meshi has not seen its key
	if len(keys) == 0 {
		if t.at == sightOpen {
			// OpenSSH drops the connections of an address whose logins it
			// refused too often: a system that lets nobody in is not down
			return systemUnknown, nil
		}
		return systemNone, nil
	}
	shown := keys[0]
	switch {
	case t.keep != nil && (!back.Accepted || t.rec.Power == v1alpha1.PowerOff):
		// (a server that was off is switched off: that starts no system; and
		// no look before the install says that its system still has the
		// recorded key; the host keys that it showed before it was shut down for
		// the move are its own)
		notOld := all && (running != nil || seenOwnKey(t.s.host) && t.rec.Power != v1alpha1.PowerOff || t.rec.Waited != nil && len(t.rec.Waited.OwnKeys) > 0)
		return t.strangerKept(ctx, shown, notOld, rescue == nil, loaded), shown
	case back.Accepted, rescue != nil && !loaded:
		return systemDisks, shown
	}
	// A server that was off may have got another system since the key of its
	// own was recorded, and one that was reset back without an answer of the
	// provider's runs its own by now, perhaps.
	notOld := running != nil || all && seenOwnKey(t.s.host) && t.rec.Power != v1alpha1.PowerOff && back.SentAt == nil
	return t.stranger(ctx, shown, loaded && notOld), shown
}

// reported says whether a host key is one that the provider reported of its
// rescue system.
func (t *rescueTrip) reported(key ssh.PublicKey) bool {
	r := t.rec.Rescue.Rescue
	return r != nil && len(r.HostKeyFingerprints) > 0 && provider.CheckHostKey(r.HostKeyFingerprints, key) == nil
}

// stranger says which system shows a host key that meshi does not know: a
// rescue system whose key it has not seen yet, the server's own system, started
// from its disks, or another program at the rescue system's port. It is the
// provider's rescue system where the provider reported that key. Else the
// system says itself what it runs from (asks). One that nobody can ask counts
// as neither, also where the server's own system is known to have another key:
// a rescue system lets the account's key in, and the reset may have started
// another system from the disks than the one that ran before. But where meshi
// got into the provider's rescue system, started ump's from there (image), and
// has no key any more to ask with, this is that one.
func (t *rescueTrip) stranger(ctx context.Context, key ssh.PublicKey, image bool) rescueSystem {
	if t.reported(key) {
		return systemInRescue
	}
	seen := t.asks(ctx, key)
	if seen == systemUnknown && t.noKey && image {
		return systemInRescue
	}
	return seen
}

// strangerKept is stranger where data on the disks is to stay. A system that
// cannot tell what it runs from may be the old one, which has the data mounted,
// and a reset would cut it off. So it is one of the two rescue systems only
// where meshi has not seen that one's key yet (noRescue: the provider's, which
// the provider would have reported where it does; loaded: ump's), and where the
// key that the old system had when the install began is known, and this is not
// it (notOld). Once the disks may have been written, a system on them is not
// the old one for sure.
func (t *rescueTrip) strangerKept(ctx context.Context, key ssh.PublicKey, notOld, noRescue, loaded bool) rescueSystem {
	switch {
	case t.reported(key):
		return systemInRescue
	case t.keep.knows(key):
		return systemDisks
	}
	switch t.asks(ctx, key) {
	case systemDisks:
		if !t.keep.wrote() {
			return systemDisks
		}
	case systemInRescue:
		r := t.rec.Rescue.Rescue
		if notOld && (noRescue && (r == nil || len(r.HostKeyFingerprints) == 0) || loaded) {
			return systemInRescue
		}
	}
	return systemUnknown
}

// errHostKeyRead ends a connection once it showed its host key.
var errHostKeyRead = errors.New("the host key is read")

// hostKeys are the host keys that the server shows at the rescue systems' port,
// one of each type; all is false while it may have another one. shown is a key
// that it showed just now, or nil. A server shows one key at a connection, and
// each of these connections ends without a login, which a system may count. So
// a system is asked once for each type, also over several looks where it does
// not take the connections, and is known again by any key that it showed.
func (t *rescueTrip) hostKeys(ctx context.Context, shown ssh.PublicKey) (keys []ssh.PublicKey, all bool) {
	return t.hostKeysAt(ctx, rescuePort, shown)
}

// hostKeysAt is hostKeys at another port.
func (t *rescueTrip) hostKeysAt(ctx context.Context, port int, shown ssh.PublicKey) (keys []ssh.PublicKey, all bool) {
	rec := t.rec
	if shown == nil {
		if shown = t.hostKeyAt(ctx, port); shown == nil {
			return nil, false
		}
	}
	if line := hostKeyLine(shown); !slices.Contains(rec.Shown, line) {
		rec.Shown = []string{line}
		rec.NotAsked = slices.DeleteFunc(slices.Clone(hostKeyTypes), func(typ string) bool { return typ == shown.Type() })
	}
	for len(rec.NotAsked) > 0 {
		key := t.hostKeyAt(ctx, port, rec.NotAsked...)
		if key == nil {
			break
		}
		if at := slices.Index(rec.NotAsked, key.Type()); at < 0 {
			rec.NotAsked = nil // it has none of them
		} else {
			rec.Shown, rec.NotAsked = append(rec.Shown, hostKeyLine(key)), rec.NotAsked[at+1:]
		}
	}
	for _, line := range rec.Shown {
		keys = append(keys, parseHostKey(line))
	}
	if len(strings.Join(rec.Shown, "")) > maxShown {
		rec.Shown = nil
	}
	return keys, len(rec.NotAsked) == 0
}

// maxShown is how much of a checkpoint the host keys that a server showed may
// take: enough for one of each type that a server usually has, with an RSA key
// of 4096 bits.
const maxShown = 1 << 10

// hostKeyAt reads the host key that the server shows at a port, asking for one
// of these types first; nil when nothing answers there.
func (t *rescueTrip) hostKeyAt(ctx context.Context, port int, types ...string) ssh.PublicKey {
	var key ssh.PublicKey
	c, err := install.Dial(ctx, install.Target{
		Address: net.JoinHostPort(t.address(), strconv.Itoa(port)),
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			key = k
			return errHostKeyRead
		},
		HostKeyAlgorithms: hostKeyAlgorithms(types...),
		Timeout:           scanTimeout,
		KeepAlive:         -1,
		Dial:              t.dial,
	})
	if err == nil {
		_ = c.Close()
	}
	return key
}

// hostKeyTypes are the types of host key that a server is asked for: a host key
// may be known by its fingerprint only. An ECDSA key has a type for each curve.
var hostKeyTypes = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA}

// hostKeyAlgorithms are the host key algorithms asked for, those of these types
// before the others: a server shows one of its keys only, the first type
// asked for that it has.
func hostKeyAlgorithms(types ...string) []string {
	var of []string
	for _, typ := range append(slices.Clone(types), hostKeyTypes...) {
		algorithms := []string{typ}
		if typ == ssh.KeyAlgoRSA {
			algorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
		}
		if !slices.Contains(of, algorithms[0]) {
			of = append(of, algorithms...)
		}
	}
	return of
}

func sameKey(a, b ssh.PublicKey) bool { return bytes.Equal(a.Marshal(), b.Marshal()) }

// hostKeyLine is a host key as a checkpoint keeps it.
func hostKeyLine(key ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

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

// answered records until when the provider's rescue system answered in a login
// that ended, for a cleanup that begins right after it; nil: another system may
// run by now.
func (t *rescueTrip) answered(ctx context.Context, until *metav1.Time) {
	t.rec.Answered = until
	if err := t.save(ctx, ""); err != nil {
		logf.FromContext(ctx).Info("recording when the rescue system last answered failed", "error", err.Error())
	}
}

// showedNoKey says whether a login through dial failed as with a system that hangs:
// the server refused the connection, or took it and showed no host key. After
// any other end, such as another host key than the rescue system's, or silence,
// another system may run there.
func (t *rescueTrip) showedNoKey(err error) bool {
	return t.at == sightRefused || t.at == sightOpen &&
		(sightOf(err, t.address()) == sightSilent || errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET))
}

// rescueSession is a login to the provider's rescue system that keeps whether
// its connection was lost.
type rescueSession struct {
	inspect.Session
	lost bool
	// close ends the login (rescueAcquisition.logIn); nil for one that somebody else
	// ends.
	close func() error
}

// Close ends the login.
func (c *rescueSession) Close() {
	if c.close != nil {
		_ = c.close()
	}
}

func (c *rescueSession) Run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	status, err := c.Session.Run(ctx, command, stdin, stdout, stderr)
	c.lost = c.lost || errors.Is(err, install.ErrConnectionLost)
	return status, err
}

// until is when the system there last answered: now, as ump's library ends a
// connection that is not answered; nil where it was lost, as in a restart.
func (c *rescueSession) until(now time.Time) *metav1.Time {
	if c.lost {
		return nil
	}
	return ptrTime(now)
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
	case errors.Is(err, errOtherSystem) && t.rec.startWord() == "start":
		return errOtherStart
	case errors.Is(err, errOtherSystem):
		return errOtherSystem
	case waited(err):
		lost := ""
		if cp := t.rec.Rescue; errors.Is(err, install.ErrWaited) && errors.Is(err, install.ErrLookAtServer) && cp.Rescue != nil && cp.Rescue.Down {
			lost = "; the server was shut down for that reset, which may not have gone out: look at the server"
		}
		return quoting(fmt.Errorf("the rescue system did not let meshi in within %s of the server's %s: %w%s", rescueAnswers, t.rec.startWord(), lastSeen(err), lost))
	case errors.Is(err, install.ErrLookAtServer):
		return errArmUnknown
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

// failedAtProvider says whether an error is an answer that the provider failed
// itself (a status of 5xx): it does not say that it did nothing.
func failedAtProvider(err error) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) && apiErr.Status >= http.StatusInternalServerError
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
		for _, md5 := range t.rec.Rescue.Rescue.RegisteredKeys {
			key := v1alpha1.KeyAtISP{FingerprintMD5: md5, Name: keyName(acct, md5), RegisteredAt: ptrTime(now)}
			if md5 == pub.MD5 {
				key.FingerprintSHA256 = pub.SHA256
			}
			acct.Status.KeysAtISP = addKeyAtISP(acct.Status.KeysAtISP, key)
		}
	})
	if err != nil {
		logf.FromContext(ctx).Error(err, "recording the keys registered at the ISP failed", "keys", t.rec.Rescue.Rescue.RegisteredKeys)
	}
}
