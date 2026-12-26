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
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds how acquire-rescue has the system that a server runs shut
// down before the server starts into the rescue system (docs/design.md,
// "Acquisition through the rescue system"): the steps arm-rescue and
// shut-down, what enter-rescue makes sure of before the start, and the cleanup
// of a server that was asked to shut down and was not started since. meshi
// presses the button that the provider has for a server, which needs no login.
// Only the provider's word that the server is off counts: a system that answers
// no more may still write.

const (
	// powerLook is how often, at most, a step that waits for a server to go
	// down asks the provider for its power. Robot counts the requests
	// (v1alpha1.MovesAnHour), and most servers are off soon: it is asked quickLooks
	// times so after the request to shut down, and every slowLook since the request
	// from then on (seldom). The limits below are multiples of slowLook, so that
	// each has a look of its own.
	powerLook  = 30 * time.Second
	quickLooks = 6
	startLooks = 3
	slowLook   = 5 * time.Minute
	// hardAfter is how long a system that may be cut off has to shut down, and
	// shutLimit how long any other has before the operation ends.
	hardAfter = 5 * time.Minute
	shutLimit = 15 * time.Minute
	// watchLimit is for how long after the press the cleanup watches a server
	// that did not go down: it may do so late, and meshi starts it again then.
	watchLimit = 30 * time.Minute
	// armingHolds is how old an armed rescue system may be when the server
	// starts: Hetzner drops one that nobody used for an hour. armingGone is when
	// it did so for sure.
	armingHolds = 45 * time.Minute
	armingGone  = 65 * time.Minute
	// armingAsk is how old it may be before the provider is asked whether it is
	// armed still: a start that nobody at meshi saw uses it up.
	armingAsk = 5 * time.Minute
	// moreStarts is how often, at most, a server is started once more that the
	// provider took the start of and goes on calling off (unanswered).
	moreStarts = 2
)

// errArmed ends ump's way into the rescue system between the arming and the
// reset (arm).
var errArmed = errors.New("the rescue system is armed")

// Why a server that runs may be reset (shutRecord.Reset).
const (
	// resetNothing: it runs a rescue system, or nothing that answers from disks
	// that were empty.
	resetNothing = "nothing"
	// resetFree: a person decided that everything on its disks may go.
	resetFree = "free"
	// resetHard: whoever asked for the operation allowed it (ParamHard).
	resetHard = "hard"
)

// How the cleanup leaves a server whose system was asked to shut down
// (rescueRecord.Left), beside what install_keep.go has.
const (
	// leftStays: it did not go down until watchLimit after the press.
	leftStays = "stays"
	// leftUp: it went off, and its own system answers again.
	leftUp = "up"
	// leftQuiet: it was started, and nothing answered since.
	leftQuiet = "quiet"
	// leftOff: it is off.
	leftOff = "off"
	// leftSilent: it is on, answers nothing since it was started, and did not go
	// off either.
	leftSilent = "silent"
	// leftMaybeOff: nothing says whether it is on. It is leftUnknown for an action
	// that has a shutRecord.
	leftMaybeOff = "maybe-off"
)

// shutRecord is what an operation records of the shutdown of the system that
// the server ran, in its checkpoint. An action that has none, as an install, has
// no such record.
type shutRecord struct {
	// ArmedAt is when the rescue system was armed.
	ArmedAt *metav1.Time `json:"armedAt,omitempty"`
	// OwnKeys are the SHA256 fingerprints of the host keys that the system which
	// the server ran showed right before it was asked to shut down: the one on
	// its disks. Unplaced says that this may have been a rescue system: the
	// server was in one, or may have been, and nothing told what runs there. Other
	// says that it showed another host key than the one that a login of meshi's saw,
	// and nothing told what it runs from: somebody may have started a rescue system.
	// OwnLogins stands for the logins that the log of a new server's system had then,
	// all of them meshi's own (inspect.Age.Others).
	OwnKeys   []string `json:"ownKeys,omitempty"`
	Unplaced  bool     `json:"unplaced,omitempty"`
	Other     bool     `json:"other,omitempty"`
	OwnLogins string   `json:"ownLogins,omitempty"`
	// PressedAt is when the request to shut down was recorded, right before it
	// went out; nil while none may have, and after the provider refused it.
	// Accepted says that the provider took it: without it, it may have gone out,
	// and Answer is what the provider said last. Again says that it was sent a
	// second time for that.
	PressedAt *metav1.Time `json:"pressedAt,omitempty"`
	Accepted  bool         `json:"accepted,omitempty"`
	Answer    string       `json:"answer,omitempty"`
	Again     bool         `json:"again,omitempty"`
	// PowerAt is when the provider was last asked for the power, and Looks how often
	// since PressedAt; a start that meshi asked for counts as startLooks of them, and
	// that many are left once a server that was off is switched off again.
	PowerAt *metav1.Time `json:"powerAt,omitempty"`
	Looks   int          `json:"looks,omitempty"`
	// Starts is how often the start into the rescue system was asked for again that
	// the provider did not say it took, and that did not happen (toRescue).
	Starts int `json:"starts,omitempty"`
	// Down says that the provider said that the server is off, since the rescue
	// system was armed. Restarted says that the server started then or before,
	// and not by meshi: that start used the armed rescue system up.
	Down      bool `json:"down,omitempty"`
	Restarted bool `json:"restarted,omitempty"`
	// Taken says that the server was started into the rescue system or reset:
	// the provider took the request, or the server is on since. OffAgain says
	// that the provider called it off after that, or after it was started from
	// its disks.
	Taken    bool `json:"taken,omitempty"`
	OffAgain bool `json:"offAgain,omitempty"`
	// UnknownAt is since when, before the request, the provider does not say
	// whether the server is on, which it said at the check.
	UnknownAt *metav1.Time `json:"unknownAt,omitempty"`
	// Silent says that the server answered nothing after its start, and that what
	// runs there was asked to shut down: PressedAt and what follows it are of that
	// request then.
	Silent bool `json:"silent,omitempty"`
	// Reset is why the server may be reset although it runs; "" when it may not.
	Reset string `json:"reset,omitempty"`
	// Clean says whether the system on the server's disks shut down before meshi
	// started the server into the rescue system: the provider said that it was off
	// after it was asked to. false where it was reset, or its power cut, while it
	// ran, and nil where nobody knows, as of a server that was off before. How it
	// ended is ended, as a request may not have gone out.
	Clean *bool `json:"clean,omitempty"`
	// Before is what status.waiting said of the system on the disks of a server
	// that was left in the rescue system once; nil for any other, and where that
	// system ran since and the server is off (before).
	Before *oldSystem `json:"before,omitempty"`
}

// oldSystem is what status.waiting says of the system on a server's disks: the
// fingerprints of its host keys.
type oldSystem struct {
	OwnKeys []string `json:"ownKeys,omitempty"`
}

// pressed says whether the server's system may have been asked to shut down.
func (rec *rescueRecord) pressed() bool { return rec.Shut != nil && rec.Shut.PressedAt != nil }

// touched says whether the operation may have restarted the server, or asked
// its system to shut down; or whether it found one off that waited in the rescue
// system, and is not there any more.
func (rec *rescueRecord) touched() bool {
	return rec.ResetAt != nil || rec.pressed() || rec.Waited != nil && rec.isOff()
}

// touchedAt is when it last did.
func (rec *rescueRecord) touchedAt() *metav1.Time {
	if rec.ResetAt == nil && rec.pressed() {
		return rec.Shut.PressedAt
	}
	return rec.ResetAt
}

// wasOff says whether the start into the rescue system was one of a server that
// was off: a system from its disks that answers since was started by it.
func (rec *rescueRecord) wasOff() bool {
	return rec.Power == v1alpha1.PowerOff || rec.Shut != nil && rec.Shut.Down
}

// startWord is what a message calls what brought the server into the rescue
// system.
func (rec *rescueRecord) startWord() string {
	if rec.Shut != nil && (rec.Shut.Down || rec.Shut.Restarted) {
		return "start"
	}
	return "reset"
}

// owes says whether the operation still owes the server a start: meshi asked
// its system to shut down, and nothing says yet how it was brought back. A server
// that waited in the rescue system is owed none: its own system was not running.
// Nor is one that the provider took the start of, or that let meshi into the
// rescue system, unless the provider called it off since, or it was asked to
// shut down once more.
func (rec *rescueRecord) owes() bool {
	if !rec.pressed() || rec.Waited != nil || rec.Left != "" {
		return false
	}
	return rec.Shut.OffAgain || rec.Shut.Silent || !rec.sawRescue() && (!rec.Shut.Taken || rec.Shut.Restarted)
}

// isOff says whether the server is off as far as the operation knows: also after
// a start that the provider did not say it took, where it had called the server off
// after one before.
func (rec *rescueRecord) isOff() bool {
	sh, back := rec.Shut, rec.Back
	if sh == nil || back != nil && back.SentAt != nil && (back.Accepted || !sh.OffAgain || back.AskedAt == nil) {
		return false
	}
	return !sh.Restarted && (sh.OffAgain || sh.Down && rec.ResetAt == nil)
}

// ownKeys are the fingerprints that are known of the host keys of the system on
// the server's disks: those that a login saw or somebody confirmed, and those
// that it showed before it was shut down, for this operation or for the one
// that left the server waiting.
func (t *rescueTrip) ownKeys() []string {
	known := v1alpha1.HostKeys(t.s.host)
	if t.rec.Shut == nil {
		return known
	}
	if !t.rec.unplaced() {
		known = append(known, t.rec.Shut.OwnKeys...)
	}
	if old := t.rec.before(); old != nil {
		known = append(known, old.OwnKeys...)
	}
	return known
}

// unplaced says whether the system that the server ran as it was asked to shut
// down may be a rescue system that runs on: its host keys tell nothing then. Once
// that system went, they are those of the system on the disks: each start of a
// rescue system makes new ones.
func (rec *rescueRecord) unplaced() bool {
	sh := rec.Shut
	return sh != nil && sh.Unplaced && !sh.Down && !sh.OffAgain && !sh.Restarted && !rec.sawRescue()
}

// ranBefore says whether a host key is one that this system showed.
func (rec *rescueRecord) ranBefore(key ssh.PublicKey) bool {
	return rec.Shut != nil && slices.Contains(rec.Shut.OwnKeys, ssh.FingerprintSHA256(key))
}

// ranAsArmed says whether one of these fingerprints is that of the host key that
// the server showed right before the rescue system was armed.
func (rec *rescueRecord) ranAsArmed(keys []string) bool {
	key := parseHostKey(rec.Rescue.HostKeys.Running)
	return key != nil && slices.Contains(keys, ssh.FingerprintSHA256(key))
}

// before is what status.waiting said of the system on the server's disks as the
// operation began, of a server that waited in the rescue system then or was left
// there once (Before); nil for any other.
func (rec *rescueRecord) before() *oldSystem {
	switch {
	case rec.Waited != nil:
		return &oldSystem{OwnKeys: rec.Waited.OwnKeys}
	case rec.Shut != nil:
		return rec.Shut.Before
	}
	return nil
}

// ended is how the system on the server's disks ended before the server started into
// the rescue system (Clean). Of a reset that the provider did not say it took, nobody
// knows whether that cut the system off: it may have shut down in the end. Nor does
// anybody know it where nobody could place the one that was shut down or reset.
func (sh *shutRecord) ended() *bool {
	if sh.Unplaced || sh.Other || sh.Clean != nil && !*sh.Clean && !sh.Taken {
		return nil
	}
	return sh.Clean
}

// shutKeys are what status.waiting keeps of the old system: its host keys, and
// whether it shut down. The host keys that the move wrote which brought the server
// there (before) stay where this operation found no system to shut down, and whether
// it shut down for that move does where the server still showed the rescue system
// that it waited in then (ranThere), and was reset out of a rescue system or
// restarted into the armed one: each start of one makes another key, and the arming
// is good for one start, so that nothing else ran since. Where the operation asked a
// system to shut down that showed no host key, or that nobody could place, nobody
// knows whether that was the old one. The keys of one that nobody could place count
// once it went.
func (rec *rescueRecord) shutKeys() (keys []string, clean *bool) {
	sh, old := rec.Shut, rec.before()
	switch {
	case sh == nil:
		return nil, nil
	case old == nil || len(sh.OwnKeys) > 0 && !sh.Unplaced:
		return sh.OwnKeys, sh.ended()
	case !rec.pressed() && (sh.Reset == "" || sh.Reset == resetNothing):
		if rec.Waited != nil && rec.ranThere() && !sh.Down && (sh.Reset == resetNothing || sh.Restarted) {
			clean = rec.Waited.Clean
		}
		return old.OwnKeys, clean
	}
	keys = old.OwnKeys
	if !rec.unplaced() {
		keys = slices.Clone(sh.OwnKeys)
		for _, fp := range old.OwnKeys {
			if !slices.Contains(keys, fp) && len(keys) < v1alpha1.MaxOwnKeys {
				keys = append(keys, fp)
			}
		}
	}
	return keys, nil
}

// hardOf says whether whoever asked for the operation allowed the reset of a
// server that runs.
func hardOf(op *v1alpha1.OperationStatus) bool { return op.Params[v1alpha1.ParamHard] == "true" }

// mayReset is why the server may be reset although a system runs there; "" when
// it may not. What a person decided about the disks is read each time: they may
// have changed their mind since the operation began. A new server that meshi moves by
// itself never may be: nobody said so (new_servers.go).
func (t *rescueTrip) mayReset(ctx context.Context) (string, error) {
	if t.takesNew() {
		return "", nil
	}
	if hardOf(t.s.op()) {
		return resetHard, nil
	}
	d, err := t.s.r.hostDisks(ctx, t.s.host)
	if err != nil {
		return "", err
	}
	if hostdisks.NothingToLose(t.s.host, d, t.s.r.now()) {
		return resetFree, nil
	}
	return "", nil
}

// mayShutDown refuses, before anything is armed, a server whose shutdown
// nobody could follow: one of which the provider does not say whether it is on,
// and one that the provider restarts as it arms the rescue system. It is reset
// only where nothing runs there, or where it may be.
func (t *rescueTrip) mayShutDown(ctx context.Context) error {
	p, err := t.provider(ctx)
	if err != nil {
		return err
	}
	reboots := p.RescueReboots(ispclient.Machine(t.s.host))
	if t.rec.Power == v1alpha1.PowerOff || t.rec.Power == v1alpha1.PowerOn && !reboots {
		return nil
	}
	if why, err := t.mayReset(ctx); err != nil || why != "" {
		return err
	}
	if _, runs := t.lookRunning(ctx); runs == runsNothing || runs == runsArmed {
		return nil
	}
	return t.cannotFollow(reboots, "nothing was armed, and the server runs on")
}

// cannotFollow is why the system of a server is not asked to shut down.
func (t *rescueTrip) cannotFollow(reboots bool, left string) error {
	title := v1alpha1.Title(t.s.host)
	why := "the provider does not say whether " + title + " is on, so meshi cannot see whether its system shuts down"
	if reboots {
		why = "the provider restarts " + title + " as it arms the rescue system, so its system cannot be shut down first"
	}
	return &endMessage{text: why + ": " + left + ". Allow the reset, which loses what that system has not written yet, or decide first that everything on its disks may be erased"}
}

// runningSystem is what lookRunning finds on a server.
type runningSystem int

const (
	// runsSystem: a system of its own, or one that answers nothing.
	runsSystem runningSystem = iota
	// runsUnplaced: one that meshi cannot place, or that answers nothing, on a server
	// that was left in the rescue system once: that one, or its own. It counts as its
	// own, but for its host keys and for how that ended (shutRecord.Unplaced).
	runsUnplaced
	// runsOther: one that shows another host key than its own system did as meshi
	// logged in, and does not say what it runs from. It counts as its own, but for how
	// that ended (shutRecord.Other).
	runsOther
	// runsNothing: nothing that a reset could cut off.
	runsNothing
	// runsArmed: the rescue system that this operation armed. The server
	// restarted since, and that start used the arming up.
	runsArmed
)

// lookRunning looks at the system that the server runs before it is asked to
// shut down, or reset: keys are the fingerprints of the host keys that a system of
// its own, or one that nobody can place, shows, without a login, at the rescue
// systems' port and at that of the server's own login. Nothing is there which a
// reset could cut off where the server shows the rescue system that it waited in,
// or lets the account's key in and runs from memory; or where it answers nothing,
// and its disks were empty at the last look.
func (t *rescueTrip) lookRunning(ctx context.Context) (keys []string, runs runningSystem) {
	t.at = sightSilent
	known := v1alpha1.HostKeys(t.s.host)
	if old := t.rec.before(); old != nil {
		known = append(known, old.OwnKeys...)
	}
	isKnown := func(key ssh.PublicKey) bool { return slices.Contains(known, ssh.FingerprintSHA256(key)) }
	shown, _ := t.hostKeys(ctx, nil)
	placed := slices.ContainsFunc(shown, isKnown)
	switch {
	case slices.ContainsFunc(shown, t.rec.waitedIn):
		return nil, runsNothing
	case slices.ContainsFunc(shown, t.reported):
		return nil, runsArmed
	case len(shown) > 0 && !placed:
		switch from := t.runsFrom(ctx, shown[0]); {
		case from == install.RootInMemory && t.startedSince(shown):
			return nil, runsArmed
		case from == install.RootInMemory:
			return nil, runsNothing
		case from == install.RootOnDisk:
			placed = true
		}
	}
	if port := t.ownPort(); port != rescuePort {
		own, _ := t.hostKeysAt(ctx, port, nil)
		// (no rescue system answers there, but one that has its SSH at that port as well,
		// as Hetzner Cloud's at port 222: that one shows the same key at both)
		placed = placed || slices.ContainsFunc(own, func(key ssh.PublicKey) bool {
			return !slices.ContainsFunc(shown, func(at ssh.PublicKey) bool { return sameKey(at, key) })
		})
		shown = append(shown, own...)
	}
	if len(shown) == 0 && t.at == sightSilent && emptyDisks(t.s.host) {
		return nil, runsNothing
	}
	for _, key := range shown {
		if fp := ssh.FingerprintSHA256(key); !slices.Contains(keys, fp) && len(keys) < v1alpha1.MaxOwnKeys {
			keys = append(keys, fp)
		}
	}
	switch {
	case placed:
	case t.rec.before() != nil:
		return keys, runsUnplaced
	case len(keys) > 0 && seenOwnKey(t.s.host):
		return keys, runsOther
	}
	return keys, runsSystem
}

// startedSince says of a rescue system that shows these host keys whether the
// server started it since this operation armed one. The provider would have
// reported its key where it reports any (reported), and ump's library read a key
// of the system that ran right before the arming.
func (t *rescueTrip) startedSince(shown []ssh.PublicKey) bool {
	r, ran := t.rec.Rescue.Rescue, parseHostKey(t.rec.Rescue.HostKeys.Running)
	return r != nil && r.Armed && len(r.HostKeyFingerprints) == 0 &&
		!slices.ContainsFunc(shown, func(key ssh.PublicKey) bool { return ran != nil && sameKey(ran, key) })
}

// emptyDisks says whether the server's disks were empty at the last look, and no
// installer of meshi's ran since, so that nothing starts from them.
func emptyDisks(h *v1alpha1.MeshiHost) bool {
	d := h.Status.Disks
	return d != nil && d.Word == v1alpha1.DisksBlank && !hostdisks.InstalledSince(h)
}

// mayCut says whether a server that answers nothing after it was started into
// the rescue system may be reset, or its power cut, without a shutdown. Its own
// system may have started there in place of that one, where meshi does not reach
// it: a firewall may let nobody in. So it may be where the rescue system did let
// meshi in before: a power cut, or somebody at the provider, restarts the server
// from its disks. That needs what a reset before the start needs. Disks that were
// empty at the last look count where no system answered since: this operation
// found none, or the server was off.
func (t *rescueTrip) mayCut(ctx context.Context) (bool, error) {
	rec := t.rec
	if rec.Shut == nil || emptyDisks(t.s.host) && (rec.Shut.Reset == resetNothing || rec.Power == v1alpha1.PowerOff) {
		return true, nil
	}
	why, err := t.mayReset(ctx)
	return why != "", err
}

// runsFrom says what the system that shows this host key at the rescue systems'
// port runs from, which it says itself where it lets the account's key in. A
// FreeBSD is no rescue system of a provider; a system on a disk may be one, and
// counts as unknown where the provider does not say that it is none.
func (t *rescueTrip) runsFrom(ctx context.Context, key ssh.PublicKey) install.RootPlace {
	signer, err := t.signer(ctx)
	if err != nil {
		return install.RootUnknown
	}
	a, err := t.askRoot(ctx, key, signer)
	switch {
	case err != nil:
		return install.RootUnknown
	case a.Kernel == "FreeBSD":
		return install.RootOnDisk
	case a.Place != install.RootOnDisk:
		return a.Place
	}
	p, err := t.provider(ctx)
	if err != nil {
		return install.RootUnknown
	}
	if in, err := p.InDiskRescue(ctx, ispclient.Machine(t.s.host)); err != nil || in {
		return install.RootUnknown
	}
	return install.RootOnDisk
}

// inMemory says whether that system says that it runs from memory.
func (t *rescueTrip) inMemory(ctx context.Context, key ssh.PublicKey) bool {
	return t.runsFrom(ctx, key) == install.RootInMemory
}

// armRescue is the step arm-rescue.
func armRescue(ctx context.Context, s *stepRun) stepOutcome {
	cp, trip, err := resumeRescue(s)
	if err != nil {
		return stepFailed(err)
	}
	signer, pub, err := cp.key(ctx, s)
	if err != nil {
		return stepFailed(err)
	}
	if out, armed := trip.arm(ctx, signer, pub); !armed {
		return out
	}
	return stepNext(v1alpha1.StepShutDown).with(cp.String(), "the rescue system is armed for the next start; shutting the server down next")
}

// arm has ump's library arm the rescue system, and stops it there: the library
// records its checkpoint between the arming and the reset, and ends with the
// error of that record. A call with this checkpoint goes on with the reset
// (enter). armed false: out is how the run ended.
func (t *rescueTrip) arm(ctx context.Context, signer ssh.Signer, pub sshkey.Public) (out stepOutcome, armed bool) {
	cp, sh := t.rec.Rescue, t.rec.Shut
	if cp.Phase == install.PhaseReset || cp.Phase == install.PhaseWait {
		return stepOutcome{}, true // a run before this one did
	}
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err), false
	}
	e := t.entryWith(ctx, p, signer, pub)
	save := e.Record
	e.Record = func(ctx context.Context, at install.Checkpoint) error {
		// (PhaseWait: the provider restarted the server as it armed)
		armed := at.Phase == install.PhaseReset || at.Phase == install.PhaseWait
		if armed {
			sh.ArmedAt = ptrTime(t.s.r.now())
		}
		if err := save(ctx, at); err != nil || !armed {
			return err
		}
		return errArmed
	}
	err = install.EnterRescue(ctx, e, cp)
	t.recordKeys(ctx, pub)
	switch {
	case errors.Is(err, errArmed):
		return stepOutcome{}, true
	case err == nil:
		return stepFailed(errors.New("the rescue system was entered as it was armed")), false
	}
	return stepFailed(t.failed(err)), false
}

// shutDown is the step shut-down.
func shutDown(ctx context.Context, s *stepRun) stepOutcome {
	cp, trip, err := resumeRescue(s)
	if err != nil {
		return stepFailed(err)
	}
	return trip.shutDown(ctx, func(ctx context.Context) (ssh.Signer, sshkey.Public, error) { return cp.key(ctx, s) })
}

// accountKey reads the account's key, for a rescue system that is armed again.
type accountKey func(context.Context) (ssh.Signer, sshkey.Public, error)

// armedStill makes sure, right before the server is asked to shut down and right
// before it is started into the rescue system, that this is armed: a start that
// meshi did not see uses the arming up, and somebody may disarm it. The server
// would go down for nothing then, and start from its disks again. The provider is
// asked where the arming is older than armingAsk. One that is gone, or about to
// run out, is made again. ok false: out is how the run ended.
func (t *rescueTrip) armedStill(ctx context.Context, p *rescueProvider, key accountKey) (out stepOutcome, ok bool) {
	sh, cp, now := t.rec.Shut, t.rec.Rescue, t.s.r.now()
	armed := cp.Phase == install.PhaseReset && !passed(sh.ArmedAt, armingHolds, now)
	if armed && passed(sh.ArmedAt, armingAsk, now) {
		var err error
		if armed, err = p.RescueEnabled(ctx, ispclient.Machine(t.s.host)); err != nil {
			return stepFailed(t.failed(fmt.Errorf("whether the rescue system is armed still could not be read: %w", err))), false
		}
	}
	if armed {
		return stepOutcome{}, true
	}
	signer, pub, err := key(ctx)
	if err != nil {
		return stepFailed(err), false
	}
	cp.Phase, cp.Started = install.PhaseArm, false
	return t.arm(ctx, signer, pub)
}

// shutDown asks the system that the server runs to shut down, once, and looks
// again until the provider says that the server is off. One that may be reset is
// waited for for hardAfter, any other for shutLimit: the operation ends then, and
// its cleanup watches the server for a while.
func (t *rescueTrip) shutDown(ctx context.Context, key accountKey) stepOutcome {
	if t.rec.ResetAt != nil {
		return t.toStart("") // the provider restarted it as it armed
	}
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	if t.rec.pressed() {
		return t.goesDown(ctx, p, key)
	}
	return t.press(ctx, p, key)
}

// toStart ends shut-down: the server starts into the rescue system next.
func (t *rescueTrip) toStart(progress string) stepOutcome {
	return stepNext(v1alpha1.StepEnterRescue).with(t.checkpoint(), progress)
}

// press looks at what the server runs, and asks that to shut down where there
// is something to shut down. Where the provider said at the check that the server
// is on, and does not say so now, it is asked again for hardAfter: the server may
// be going down.
func (t *rescueTrip) press(ctx context.Context, p *rescueProvider, key accountKey) stepOutcome {
	rec, sh, now := t.rec, t.rec.Shut, t.s.r.now()
	if sh.UnknownAt != nil && !passed(sh.PowerAt, powerLook, now) {
		return t.lookAgain("")
	}
	state, err := t.askPower(ctx, p)
	switch {
	case err != nil:
		return stepFailed(err)
	case state == provider.PowerOff && t.own():
		return stepFailed(t.isOffText())
	case state == provider.PowerOff:
		// one that somebody switched off since the check stays off in a cleanup, and
		// nobody knows how it went off
		rec.Power, sh.Down = v1alpha1.PowerOff, true
		return t.toStart("the server is off; starting it into the rescue system next")
	case state == provider.PowerOn && rec.Power == v1alpha1.PowerOff:
		sh.Clean = nil // (its own system may have run)
		if err := t.restarted(ctx); err != nil {
			return stepFailed(err)
		}
		return t.toStart("somebody started the server; waiting for the rescue system next")
	}
	keys, runs := t.lookRunning(ctx)
	switch {
	case runs == runsArmed:
		if err := t.restarted(ctx); err != nil {
			return stepFailed(err)
		}
		if t.own() && v1alpha1.CameNew(t.s.host) {
			return stepFailed(&endMessage{text: "somebody restarted " + v1alpha1.Title(t.s.host) + " after it had proved that it is new, and may have used it: meshi leaves it to a person"})
		}
		return t.toStart("the server restarted into the rescue system by itself")
	case t.runsTheSame(keys, runs) != nil:
		return stepFailed(t.runsTheSame(keys, runs))
	case runs == runsNothing:
		sh.Reset = resetNothing
		return t.toStart("there is no system to shut down; restarting the server into the rescue system next")
	case rec.Waited != nil && len(keys) > 0 && !rec.ranAsArmed(keys):
		// it restarted since the check, and may have used the arming up before
		rec.Rescue.Phase = install.PhaseArm
	}
	sh.OwnKeys, sh.Unplaced, sh.Other = keys, runs == runsUnplaced, runs == runsOther
	if state != provider.PowerOn {
		if sh.UnknownAt == nil {
			sh.UnknownAt = ptrTime(now)
		}
		if rec.Power == v1alpha1.PowerOn && !passed(sh.UnknownAt, hardAfter, now) {
			return t.lookAgain("the provider does not say whether the server is on; asking it again")
		}
		switch why, err := t.mayReset(ctx); {
		case err != nil:
			return stepFailed(err)
		case why == "":
			return stepFailed(t.cannotFollow(false, "it was not asked to, and runs on"))
		default:
			sh.Reset = why
		}
		return t.toStart("the provider does not say whether the server is on; resetting it into the rescue system next")
	}
	if out, ok := t.armedStill(ctx, p, key); !ok {
		return out
	}
	return t.askDown(ctx, p)
}

// restarted records that somebody started the server, which used the armed rescue
// system up: nothing is sent to it, and enter waits for what it started. The
// operation counts as one that restarted the server from here on, so that its cleanup
// brings it back.
func (t *rescueTrip) restarted(ctx context.Context) error {
	sh, cp := t.rec.Shut, t.rec.Rescue
	sh.Restarted, sh.Taken = true, true
	cp.Phase, cp.Started = install.PhaseWait, true
	t.rec.noteReset(t.s.r.now())
	return t.save(ctx, "somebody started the server; waiting for the rescue system")
}

// askDown presses the server's button at the provider. The record says so
// before. A provider that refuses it did nothing; one that answers with an error
// of its own may have pressed it, and the server shows whether it did. A new server
// that meshi moves by itself proves first that it still is one (provesStill), and once
// more where the press comes too long after that (provenNow): it had to wait for its
// turn, or meshi stood still.
func (t *rescueTrip) askDown(ctx context.Context, p *rescueProvider) stepOutcome {
	if out, ok := t.provesStill(ctx); !ok {
		return out
	}
	sh := t.rec.Shut
	was, before := *sh, sh.PressedAt
	sh.Again = before != nil
	sh.PressedAt, sh.Accepted, sh.PowerAt, sh.Looks = ptrTime(t.s.r.now()), false, nil, 0
	if err := t.save(ctx, "asking the server's system to shut down"); err != nil {
		return stepFailed(err)
	}
	err := p.AskOff(ctx, ispclient.Machine(t.s.host), t.provenNow)
	switch {
	case errors.Is(err, errNotNow):
		*sh = was
		return stepAgain(slowLook).with(t.checkpoint(), "the request to shut down could not go out right after the server had proved that nobody uses it, and somebody may do so by now: it has to prove that again")
	case err == nil || errors.Is(err, provider.ErrActionAccepted):
		sh.Accepted, sh.Answer = true, ""
		return t.lookAgain("the server's system was asked to shut down; waiting until the provider says that the server is off")
	case !refusedByProvider(err) || failedAtProvider(err):
		sh.Answer = truncate(oneLine(err.Error()), maxOwnSays)
		return t.lookAgain(fmt.Sprintf("the provider did not say whether it took the request to shut down (%s); meshi looks at the server", oneLine(err.Error())))
	}
	if sh.PressedAt = before; before != nil {
		sh.Answer = truncate(oneLine(err.Error()), maxOwnSays)
		return t.lookAgain("the provider refused the second request to shut down; meshi looks at the server")
	}
	return stepFailed(errors.Join(t.failed(fmt.Errorf("asking the server to shut down failed: %w", err)), t.save(ctx, "")))
}

// lookDue says whether the provider is to be asked again whether a server that
// was asked to shut down is off (powerLook).
func (t *rescueTrip) lookDue(now time.Time) bool {
	sh := t.rec.Shut
	switch {
	case sh.PowerAt == nil || !t.seldom():
		return passed(sh.PowerAt, powerLook, now)
	case sh.PressedAt == nil:
		return passed(sh.PowerAt, slowLook, now)
	}
	return now.Sub(sh.PressedAt.Time)/slowLook > sh.PowerAt.Sub(sh.PressedAt.Time)/slowLook
}

// seldom says whether the provider is asked for the server's power, or for its
// start, less often from now on: it was asked a few times, and it is Robot
// (counts).
func (t *rescueTrip) seldom() bool { return t.rec.Shut.Looks >= quickLooks && t.counts() }

// counts says whether the provider is one that shuts all of an account's requests
// out for a while when it had too many of them in an hour: Robot.
func (t *rescueTrip) counts() bool { return t.s.account.Spec.Type == v1alpha1.ProviderHetznerRobot }

// offDue says whether the way back of a server that was off before asks for its
// power although it waits, for the server to show what it runs or to go off. Where
// the provider counts the requests (counts), it asks every slowLook until it sent
// something, and as a shutdown does after that. What it sends goes by a power that
// was asked for right before, also where none was due.
func (t *rescueTrip) offDue(now time.Time) bool {
	switch {
	case t.rec.Shut == nil || !t.counts():
		return true
	case t.rec.Back.SentAt == nil:
		return passed(t.rec.Shut.PowerAt, slowLook, now)
	}
	return t.lookDue(now)
}

// askPower is power, and records when the provider was asked.
func (t *rescueTrip) askPower(ctx context.Context, p *rescueProvider) (provider.PowerState, error) {
	if sh := t.rec.Shut; sh != nil {
		sh.PowerAt = ptrTime(t.s.r.now())
		sh.Looks++
	}
	return t.power(ctx, p)
}

// goesDown looks at a server that was asked to shut down. While SSH answers
// there it is on, and the provider is not asked. A system that nobody knows, and
// that says that it runs from memory, is the armed rescue system: the server
// restarted by itself. The request goes out a second time only where the provider
// did not say that it took the first and the server runs on.
func (t *rescueTrip) goesDown(ctx context.Context, p *rescueProvider, key accountKey) stepOutcome {
	sh, now := t.rec.Shut, t.s.r.now()
	state, waits := provider.PowerOn, "the server still answers; waiting for its system to shut down"
	answers, inRescue := t.answers(ctx)
	if inRescue {
		sh.Restarted = true
		return t.toStart("the server restarted into the rescue system by itself")
	}
	var why error
	if !answers {
		if !t.lookDue(now) {
			return t.lookAgain("")
		}
		state, why = t.askPower(ctx, p)
		switch {
		case refusedForRateLimit(why):
			return stepFailed(why)
		case why != nil:
			state, waits = provider.PowerUnknown, "the server answers nothing, and "+oneLine(why.Error())
		case state == provider.PowerOff:
			sh.Down, sh.Clean = true, new(true)
			return t.toStart("the server is off; starting it into the rescue system next")
		default:
			waits = "the server answers nothing; waiting until the provider says that it is off"
		}
	}
	if !sh.Accepted && !sh.Again && state == provider.PowerOn && passed(sh.PressedAt, resetTakes, now) && t.mayCutOld(ctx) == nil {
		if out, ok := t.armedStill(ctx, p, key); !ok {
			return out
		}
		return t.askDown(ctx, p)
	}
	if passed(sh.PressedAt, hardAfter, now) {
		may, err := t.mayReset(ctx)
		if err != nil {
			logf.FromContext(ctx).Info("whether the server may be reset could not be read", "error", err.Error())
		}
		if may != "" && t.mayCutOld(ctx) == nil {
			sh.Reset = may
			return t.toStart(fmt.Sprintf("the server did not shut down within %d minutes; resetting it into the rescue system next", int(hardAfter.Minutes())))
		}
	}
	if passed(sh.PressedAt, shutLimit, now) {
		return stepFailed(t.stillRuns(state, why))
	}
	return t.lookAgain(waits)
}

// answers says whether a system shows a host key at one of the server's ports,
// and whether that is a rescue system: one that shows none of the keys that are
// known of the server's own or of the system that was asked to shut down, and
// that the provider reported or that says itself that it runs from memory.
func (t *rescueTrip) answers(ctx context.Context) (answers, inRescue bool) {
	t.at = sightSilent
	if key := t.hostKeyAt(ctx, rescuePort); key != nil {
		if !t.otherSystem(key) || t.rec.waitedIn(key) {
			return true, false
		}
		return true, t.reported(key) || t.inMemory(ctx, key)
	}
	port := t.ownPort()
	return port != rescuePort && t.hostKeyAt(ctx, port) != nil, false
}

// otherSystem says of the host key that the server shows after its system was asked
// to shut down whether another one shows it, which started since: it is neither the
// server's own as far as meshi knows, nor that of the system that was asked. key is
// nil where the server shows none.
func (t *rescueTrip) otherSystem(key ssh.PublicKey) bool {
	return key != nil && !slices.Contains(t.ownKeys(), ssh.FingerprintSHA256(key)) && !t.rec.ranBefore(key)
}

// watchedUntil is until when the cleanup watches a server that was asked to
// shut down, as a message says it.
func (rec *rescueRecord) watchedUntil() string {
	return rec.Shut.PressedAt.Add(watchLimit).UTC().Format("15:04") + " UTC"
}

// notTaken is what the provider said to the request to shut down that it did not
// say it took, in a sentence; "" where it took it, or where the server went off or
// was reset since.
func (sh *shutRecord) notTaken() string {
	if sh.Answer == "" || sh.Accepted || sh.Down || sh.OffAgain || sh.Taken && !sh.Silent {
		return ""
	}
	return "the provider did not say that it took the request to shut down (" + sh.Answer + ")"
}

// stillRuns is the end of the forward steps of an operation whose server did not
// shut down. That meshi watches it holds until the cleanup ends (watchOver).
func (t *rescueTrip) stillRuns(state provider.PowerState, err error) error {
	text, and := v1alpha1.Title(t.s.host)+" was asked to shut down, ", "and "
	if no := t.rec.Shut.notTaken(); no != "" {
		text, and = text+"but "+no+": it ", ""
	}
	late := fmt.Sprintf(" %d minutes later", int(shutLimit.Minutes()))
	switch {
	case state == provider.PowerOn:
		text += and + "still ran" + late
	case err != nil:
		text += "answered nothing" + late + ", and whether it was off is not known (" + oneLine(err.Error()) + ")"
	default:
		text += "answered nothing" + late + ", and the provider did not say whether it was off"
	}
	text += mayGoDown
	if t.rec.Waited == nil {
		text += watchesIt + t.rec.watchedUntil() + " and starts it again if it does"
	}
	return &endMessage{text: text + stillAdvice, err: err}
}

// The end of stillRuns.
const (
	mayGoDown   = ". It may still go down"
	watchesIt   = ": meshi watches it until "
	stillAdvice = ". Shut it down yourself and try again, or allow the reset"
)

// watchOver is what stillRuns said once the operation ended: nobody watches the
// server any more. Any other text is as it was.
func watchOver(said string) string {
	before, after, watched := strings.Cut(said, mayGoDown+watchesIt)
	_, advice, whole := strings.Cut(after, stillAdvice)
	if !watched || !whole {
		return said
	}
	return before + stillAdvice + advice
}

// toRescue makes sure, right before ump's library starts the server into the
// armed rescue system (enter), of how: a server that is off is switched on
// (t.off), as a reset does nothing to one at some providers. One that is on
// although it was off was started by somebody, which used the armed rescue system
// up: nothing is sent to it, and enter waits for what it started. One that runs is
// reset where it may be, else it goes back to shut-down; where that is because
// nothing ran there, meshi looks once more. An arming that is gone, or about to
// run out, is made again first (armedStill). ready false: out is how the run
// ended.
func (t *rescueTrip) toRescue(ctx context.Context, signer ssh.Signer, pub sshkey.Public) (out stepOutcome, ready bool) {
	rec, sh, cp := t.rec, t.rec.Shut, t.rec.Rescue
	if sh == nil || rec.ResetAt != nil && !(sh.Down && cp.Phase == install.PhaseReset) {
		return stepOutcome{}, true // (an operation of a meshi before this one shut nothing down)
	}
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err), false
	}
	if !sh.Restarted {
		const waits = "waiting for the provider to say whether the server started"
		if !t.startDue(t.s.r.now()) {
			return t.lookAgain(waits), false
		}
		state, err := t.askPower(ctx, p)
		switch {
		case err != nil:
			return stepFailed(err), false
		case state == provider.PowerOff && rec.ResetAt != nil:
			// meshi stopped as it started the server, or got no answer: the
			// server shows whether that went out (unanswered says why so late)
			if !passed(rec.ResetAt, t.startWait(), t.s.r.now()) {
				return t.lookAgain(waits), false
			}
			rec.ResetAt, cp.Started = nil, false
			sh.Starts++
		case rec.ResetAt != nil:
			sh.Taken = sh.Taken || state == provider.PowerOn
			return stepOutcome{}, true
		case state == provider.PowerOff:
		case sh.Down && state == provider.PowerOn:
			sh.Restarted = true
		case sh.Down:
			return t.lookAgain("the provider does not say whether the server, which was off, is on now"), false
		case sh.Reset == resetNothing:
			switch _, runs := t.lookRunning(ctx); runs {
			case runsArmed:
				sh.Restarted = true
			case runsSystem, runsUnplaced, runsOther:
				// one that waited in the rescue system restarted, perhaps into the
				// armed one first
				sh.Reset, cp.Phase = "", install.PhaseArm
				return stepNext(v1alpha1.StepShutDown).with(t.checkpoint(), "a system runs on the server now; asking it to shut down first"), false
			}
		default:
			if sh.Reset, err = t.stillMay(ctx, sh.Reset); err != nil {
				return stepFailed(err), false
			}
			if sh.Reset == "" {
				return stepNext(v1alpha1.StepShutDown).with(t.checkpoint(), "the server runs, and may not be reset any more"), false
			}
			if err := t.mayCutOld(ctx); err != nil {
				return stepFailed(err), false
			}
		}
		switch t.off = state == provider.PowerOff; {
		case t.off && rec.pressed():
			sh.Clean = new(true)
		case !t.off && !sh.Restarted && sh.Reset != resetNothing && (state == provider.PowerOn || len(sh.OwnKeys) > 0):
			sh.Clean = new(false)
			if t.otherSystem(t.hostKeyAt(ctx, rescuePort)) {
				sh.Clean = nil // (somebody started that one, perhaps after a shutdown)
			}
		}
		sh.Down = sh.Down || t.off
	}
	if sh.Restarted {
		if err := t.restarted(ctx); err != nil {
			return stepFailed(err), false
		}
		return stepOutcome{}, true
	}
	if t.off && cp.Rescue != nil {
		cp.Rescue.WasUp = false // there is no system left that has to go down first
	}
	return t.armedStill(ctx, p, func(context.Context) (ssh.Signer, sshkey.Public, error) { return signer, pub, nil })
}

// startWait is how long after a start that the provider did not say it took the
// next one goes out, where it still calls the server off. Each takes a few requests,
// so that one which counts them (counts) is given twice the time from the second
// on.
func (t *rescueTrip) startWait() time.Duration {
	if t.rec.Shut.Starts > 0 && t.counts() {
		return 2 * backLimit
	}
	return backLimit
}

// startDue says whether the provider is asked now whether such a server is on. One
// that counts the requests is asked a few times after the first start, every
// powerLook, and else only where the next start is due.
func (t *rescueTrip) startDue(now time.Time) bool {
	sh, sent := t.rec.Shut, t.rec.ResetAt
	if sent == nil || !t.counts() || passed(sent, t.startWait(), now) {
		return true
	}
	return sh.Starts == 0 && !passed(sent, resetTakes+powerLook, now) && passed(sh.PowerAt, powerLook, now)
}

// stillMay is why, which allowed the reset of the server, as long as it holds.
func (t *rescueTrip) stillMay(ctx context.Context, why string) (string, error) {
	if why == resetFree {
		return t.mayReset(ctx)
	}
	return why, nil
}

// startFailed is err where the start of a server that was off is what failed:
// ump's library calls it a reset.
func (t *rescueTrip) startFailed(p *rescueProvider, err error) error {
	if p.startErr == nil || !errors.Is(err, p.startErr) || errors.Is(err, errGaveUp) || isCheckpointError(err) {
		return err
	}
	return fmt.Errorf("the server is off, and starting it into the rescue system failed: %w", p.startErr)
}

// startLine is line, which ump's library says as it enters the rescue system,
// but for a server that is off, or was: the library calls the start of one a
// reset.
func (t *rescueTrip) startLine(p *rescueProvider, line string) string {
	switch {
	case t.rec.Rescue.Phase != install.PhaseReset || t.rec.startWord() != "start":
		return line
	case p.startErr != nil:
		return fmt.Sprintf("the provider took the start of the server, but following it failed (%v); waiting for the rescue system all the same", p.startErr)
	case p.off:
		return "switching the server on, into the provider's rescue system"
	}
	return "the server may have been switched on already, which is not asked for again; waiting for the rescue system"
}

// watch is bootBack for a server whose system was asked to shut down, and which
// was not started into the rescue system since, or answered nothing after that
// (Silent). It runs on where it does not go down until watchLimit after the
// press; once the provider says that it is off, it is started from its disks. One
// that restarted into the rescue system, which was armed for a while, is reset
// back (bootDisks). A system that is none of the server's own as far as meshi knows,
// and that nobody can ask, may be that one: it did not go on running, and the message
// does not say so.
func (t *rescueTrip) watch(ctx context.Context, p *rescueProvider) stepOutcome {
	rec, sh, back, now := t.rec, t.rec.Shut, t.rec.Back, t.s.r.now()
	seen, key := t.look(ctx)
	other := t.otherSystem(key)
	if other && (t.reported(key) || t.inMemory(ctx, key)) {
		if t.somebodysRescue(key, sh.PressedAt) {
			return t.leaves(leftOther, provider.PowerOn)
		}
		sh.Restarted, sh.OffAgain, sh.Silent, rec.ResetAt = true, false, false, ptrTime(now)
		back.SentAt, back.Accepted, back.HostKey = nil, false, ""
		return t.bootDisks(ctx, p)
	}
	over := passed(sh.PressedAt, watchLimit, now)
	switch {
	case key != nil && (sh.Down || back.SentAt != nil) && seen == systemDisks:
		return t.leaves(leftUp, provider.PowerOn)
	case key != nil && (sh.Down || back.SentAt != nil), other && over:
		return t.leaves(leftOther, provider.PowerOn)
	case key != nil && over:
		return t.leaves(leftStays, provider.PowerOn)
	case key != nil:
		return t.lookAgain(rec.watching())
	case back.SentAt != nil && !passed(back.SentAt, resetTakes, now):
		return t.lookAgain("waiting for the server to start from its disks")
	case back.SentAt != nil:
		return t.unanswered(ctx, p)
	case !t.lookDue(now):
		return t.lookAgain(rec.watching())
	}
	state, err := t.askPower(ctx, p)
	switch {
	case err != nil:
		return stepFailed(err)
	case state == provider.PowerOff:
		sh.Down, sh.OffAgain = true, sh.OffAgain || sh.Silent
		return t.powerOn(ctx, p)
	case state == provider.PowerOn && sh.Down:
		// somebody started it
		return t.leaves(leftQuiet, state)
	case state == provider.PowerOn && sh.Silent && !sh.Accepted && !sh.Again && passed(sh.PressedAt, resetTakes, now):
		return t.askDown(ctx, p)
	case state == provider.PowerOn && over && sh.Silent:
		return t.leaves(leftSilent, state)
	case state == provider.PowerOn && over:
		return t.leaves(leftStays, state)
	case over:
		return t.leaves(leftMaybeOff, state)
	}
	return t.lookAgain(rec.watching())
}

// watching is the progress line of watch.
func (rec *rescueRecord) watching() string {
	return "the server was asked to shut down: meshi watches it until " + rec.watchedUntil() + ", and starts it again if it goes off"
}

// powerOn switches a server on, which starts it from its disks. Robot is asked
// less often after two tries for a start that it goes on refusing (seldom), as each
// takes startLooks requests.
func (t *rescueTrip) powerOn(ctx context.Context, p *rescueProvider) stepOutcome {
	t.rec.Shut.Looks += startLooks
	out := t.send(ctx, "starting the server from its disks", func(ctx context.Context) error {
		return p.PowerOn(ctx, ispclient.Machine(t.s.host))
	})
	if out.err != nil && t.seldom() {
		out.after = slowLook
	}
	return out
}

// wake brings a server back to its disks that answered nothing for backLimit.
// One that was asked to shut down for this operation may be off, where the answer
// to its start got lost: a reset does nothing to it at some providers, so that it
// is switched on. One that is on is reset only where that may cut off what runs
// there (mayCut). Else that is asked to shut down once more, and watch starts the
// server once it is off. A move that nobody asked for does neither: somebody may have
// started the server since, and use it.
func (t *rescueTrip) wake(ctx context.Context, p *rescueProvider, reset func() stepOutcome) stepOutcome {
	sh, now := t.rec.Shut, t.s.r.now()
	if sh == nil {
		return reset()
	}
	if !passed(sh.PowerAt, powerLook, now) {
		return t.lookAgain("")
	}
	state, err := t.askPower(ctx, p)
	switch {
	case refusedForRateLimit(err):
		return stepFailed(err)
	case err == nil && state == provider.PowerOff:
		sh.OffAgain, sh.Restarted = true, false
		return t.powerOn(ctx, p)
	}
	var may bool
	var merr error
	if !t.own() {
		may, merr = t.mayCut(ctx)
	}
	switch {
	case may:
		return reset()
	case err != nil || merr != nil:
		return stepFailed(errors.Join(err, merr))
	case state == provider.PowerOn && t.own():
		return t.leaves(leftSilent, state)
	case state == provider.PowerOn:
		sh.PressedAt, sh.Answer, sh.Down, sh.Silent = nil, "", false, true
		return t.askDown(ctx, p)
	case !t.rec.Back.Quiet.lasted(2 * backLimit):
		return t.lookAgain("the server answers nothing, and the provider does not say whether it is on")
	}
	return t.leaves(leftMaybeOff, state)
}

// unanswered is what the way back does with a server that was started from its
// disks and answers nothing resetTakes later. The provider is asked for its power
// backLimit after the start, not sooner: its word may be older than the start, and
// at Robot the start of a server that is on is a press of its button, which shuts
// it down. One that the provider calls off then is started again: also where the
// provider did not say that it took the reset, as the server may go down since it
// was asked to. Where the provider does not take the start, that goes on for as
// long as the cleanup may take. Where it takes it, meshi waits twice as long each
// time, for a word that is older still, and leaves the server off after moreStarts
// more. A message says that the server starts from its disks only where it
// answered, and that it was started only where the provider says that it is on, or
// something there refuses a connection or takes one: at some providers a reset that
// was taken does nothing to a server that is off.
func (t *rescueTrip) unanswered(ctx context.Context, p *rescueProvider) stepOutcome {
	sh, back := t.rec.Shut, t.rec.Back
	// (watch starts the server, and bootDisks resets it)
	starts := sh.OffAgain || sh.Silent || t.rec.ResetAt == nil
	if !passed(back.SentAt, backLimit<<back.Again, t.s.r.now()) {
		if starts && !back.Accepted && back.AskedAt != nil {
			return stepFailed(errors.New("the server is off, and the provider does not say that it takes the start"))
		}
		return t.lookAgain("waiting for the server to answer")
	}
	state, err := t.askPower(ctx, p)
	switch {
	case refusedForRateLimit(err):
		return stepFailed(err)
	case err != nil:
		logf.FromContext(ctx).Info("the provider did not say whether the server that was started is on", "error", oneLine(err.Error()))
		state = "" // (it told none)
	case state == provider.PowerOff && back.Accepted && back.Again >= moreStarts:
		return t.leaves(leftOff, state)
	case state == provider.PowerOff:
		if back.AskedAt == nil {
			back.AskedAt = back.SentAt
		}
		if back.Accepted {
			back.Again++
		}
		sh.OffAgain, sh.Restarted = true, false
		return t.powerOn(ctx, p)
	}
	switch {
	case !back.Accepted && !starts:
		return stepFailed(t.notShown())
	case state != provider.PowerOn && t.at != sightRefused && t.at != sightOpen:
		return t.leaves(leftMaybeOff, state)
	}
	return t.leaves(leftQuiet, state)
}

// startOwedText is what a message says of a server that is owed a start as the
// cleanup ends before it is done: nobody has seen how the server is.
const startOwedText = "meshi asked the server to shut down, and it may be off: look at it at its provider, and switch it on there if it is"

// startOwed says of an operation's record whether its cleanup has to go on
// until the server was started again, and whether the operation waits for the
// provider to take the start of a server that is off.
func startOwed(op *v1alpha1.OperationStatus) (owed, off bool) {
	cp, err := readRescueAcquisition(op.Checkpoint)
	if err != nil {
		return false, false
	}
	if cp.Lost.ends() {
		return lostOwed(op), false
	}
	owed = cp.owes()
	return owed, cp.isOff() && (owed || op.Cleanup == nil)
}

// onlyWatched says of an acquire-rescue whether its cleanup only watches a server
// that runs on: its system was asked to shut down and did not, and it was not
// started since (watch). That takes up to a quarter of an hour, and hardly a request
// at the provider.
func onlyWatched(op *v1alpha1.OperationStatus) bool {
	if op.Cleanup == nil {
		return false
	}
	cp, err := readRescueAcquisition(op.Checkpoint)
	if err == nil && cp.Lost.ends() {
		return true
	}
	return err == nil && cp.pressed() && cp.ResetAt == nil && !cp.isOff() && (cp.Back == nil || cp.Back.SentAt == nil)
}

// disarmed ends leave-rescue where the provider does not take the disarming and
// the server is owed a start, once the armed rescue system ran out: the start
// does not wait for it any longer.
func (t *rescueTrip) disarmed(ctx context.Context, err error) bool {
	if sh := t.rec.Shut; !t.s.cleaning || sh == nil || !t.rec.owes() || !passed(sh.ArmedAt, armingGone, t.s.r.now()) {
		return false
	}
	logf.FromContext(ctx).Info("the rescue system was not disarmed; it ran out by now, and the server is owed a start", "error", oneLine(err.Error()))
	return true
}
