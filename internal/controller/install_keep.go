// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshlogin"
)

// This file holds what an install does otherwise where its decision keeps
// the data and replaces the system alone (docs/hosts.md, "Keeping the
// data"). The volumes that are to stay are mounted while the old system
// runs, so ump's library shuts it down before the provider resets the
// server, and nothing here resets a system that runs and did not take the
// shutdown. The installer says what it would write before it does, which is
// compared with the decision. An install that failed while it wrote goes on
// from what the installer saved of the old system, while the server still
// runs the same rescue system.

const (
	// keepEnterLimit is how long a run of enter-provider-rescue may take
	// with the shutdown in it: the way in, up to a minute; installWaits'
	// Shutdown and Quiet, seven; another Quiet and a minute where the rescue
	// system has to be armed again; the reset and a first look at what it
	// starts, two; and before all that another Shutdown, where meshi was
	// restarted and the system that it shut down still answers. The
	// installer's plan, up to three minutes, comes to check-disks, and to
	// run-installer where the disks are looked at again: keepCheckLimit and
	// keepRunLimit.
	keepEnterLimit = 18 * time.Minute
	keepCheckLimit = 6 * time.Minute
	keepRunLimit   = 8 * time.Minute
	// keepWindow is how long enter-provider-rescue goes on without a reset:
	// the shutdown, and a way to the server that is gone for a while.
	keepWindow = 20 * time.Minute
	// goOnWait is how long look waits for the rescue system that an earlier
	// attempt left, before it takes the server for one that has it no more.
	goOnWait = 2 * time.Minute
	// downQuiet is how long nothing may answer before a system that took the
	// shutdown counts as down: for the reset into the rescue system, and for
	// the one back to it. Silence is all that shows from outside. The network
	// may go while services still stop, and the volumes are unmounted after
	// those. systemd gives a service 90 seconds to stop, unless its unit says
	// otherwise, and then kills it: a silence that is to mean down is longer
	// than that. A system whose services have more time may still run then, and
	// nothing shows it.
	downQuiet = 2 * time.Minute
)

// keepLimit is a step's limit for an install that keeps the data; the
// table's for another.
func keepLimit(limit time.Duration) func(*v1alpha1.OperationStatus) time.Duration {
	return func(op *v1alpha1.OperationStatus) time.Duration {
		if rec, err := readInstallRecord(op.Checkpoint); err == nil && rec.keeps() {
			return limit
		}
		return 0
	}
}

// keeps says whether the install keeps the data and replaces the system
// alone.
func (rec *installRecord) keeps() bool { return rec.Way == umpdisks.WayKeep }

// noteShutdown keeps ShutAt in step with ump's checkpoint, which says
// whether the running system may have been told to shut down.
func (rec *installRecord) noteShutdown(now time.Time) {
	cp := rec.Rescue
	if !rec.keeps() || cp.Step != install.StepEnterProviderRescue || cp.Rescue != nil && cp.Rescue.Down {
		return
	}
	switch {
	case cp.Phase != install.PhaseShutdown || !cp.Started:
		rec.Told = rec.Told || rec.ShutAt != nil
		rec.ShutAt = nil
	case rec.ShutAt == nil:
		rec.ShutAt = ptrTime(now)
	}
}

// keepCleanup is rescueRecord.cleanup for an install that keeps the data: a
// server whose system was shut down, or told to, is started again also
// where no reset went out. One whose system did not shut down is not: ump
// takes the shutdown back then (ErrRefused), and the system runs on. Nor is one
// that waited in the rescue system: nobody asked for its old system.
func (rec *installRecord) keepCleanup() []string {
	switch {
	case rec.Rescue == nil && rec.Held:
		// (check was to look again where the server is: its disks may be
		// read-only there)
		return []string{v1alpha1.StepLeaveRescue}
	case rec.Rescue == nil || rec.Rescue.Rescue == nil:
		return nil
	case rec.Waited != nil && !rec.Held:
		return rec.rescueRecord.cleanup()
	case rec.Waited != nil:
		// (its disks may be read-only where it waits)
	case rec.ResetAt != nil || rec.ShutAt != nil:
		return []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack}
	}
	return []string{v1alpha1.StepLeaveRescue}
}

// lookToKeep is look for an install that keeps the data. The server must be
// off, or let meshi in as somebody who can shut it down: without that,
// nothing is restarted, for a reset would cut the volumes that are to stay
// off. The power is read again: check read it a while ago. Where an earlier
// attempt with the decision failed while it wrote, and the server still
// runs its rescue system, the install goes on there. ump's library logs in
// to shut the server down with the account's key only, so the look does too,
// also where the host has a login of its own: that one says who logs in, on
// which port and to which host key. No password goes out, and the server may
// know two of them (passwords). The port of this look is the one that counts
// from here on (installRecord.Port). One that runs from memory is no system
// that could be shut down for its data: somebody may have started a rescue system
// at the ISP, the server may have been left in one that nobody saw
// (v1alpha1.WaitingRunsUnknown), or a restart that somebody asked for did nothing
// (v1alpha1.WaitingRunsLeaving). Where that restart was a moment ago (startsNow), the
// look waits for the server's own system: whoever is told to start the server and to
// install then may ask for both at once.
func (run *installRun) lookToKeep(ctx context.Context, use *diskUse) stepOutcome {
	s, rec, r := run.s, run.rec, run.s.r
	title := v1alpha1.Title(s.host)
	p, err := run.trip.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	m := ispclient.Machine(s.host)
	state, err := p.PowerState(ctx, m)
	if err != nil {
		return stepFailed(run.trip.failed(fmt.Errorf("reading the power of server %s failed: %w", m.ID, err)))
	}
	rec.Power, rec.Port = v1alpha1.PowerState(state), v1alpha1.LoginPort(s.host, s.account)
	next := func(progress string) stepOutcome {
		rec.WaitSince = nil
		return stepNext(v1alpha1.StepEnterProviderRescue).with(rec.String(), rec.says(progress))
	}
	if rec.Power == v1alpha1.PowerOff {
		return next("the server is off: there is no system to shut down, and its disks are looked at in the rescue system")
	}
	if out, ok := run.goOn(ctx, use); ok {
		return out
	}
	if look := run.lookAtWritten(ctx); look != nil {
		if use.half != nil {
			return stepFailed(run.writtenAlready(ctx, use, look.Survey))
		}
		return run.lookedToKeep(ctx, use, look, "")
	}
	var res *inspect.Result
	target, err := r.logins().OwnSystem(s.host, s.account)
	if err == nil {
		target.Signer = run.signer
		target.OtherPasswords, err = r.logins().Passwords(ctx, s.host, s.account)
	}
	if err == nil {
		res, err = r.Options.Inspect(ctx, target)
	}
	again := func(why string) stepOutcome {
		return stepAgain(installLook).with(rec.String(), stillStarts(s.host, why))
	}
	const unseen = "Nothing was written and %s was not restarted. Its disks could not be looked at before the shutdown: %s"
	switch {
	case err != nil && rec.Earlier:
		// the old system is gone, or half gone: what runs there is what an
		// earlier install left, and ump's library looks at it before the
		// reset
		return next("no look before the restart: an earlier install wrote to the disks, which are looked at in the rescue system")
	case errors.As(err, new(*sshlogin.UnknownPassword)), errors.Is(err, inspect.ErrPasswordInAnswer):
		return stepFailed(&endMessage{err: err, text: fmt.Sprintf(unseen, title, oneLine(err.Error()))})
	case err != nil && !errors.Is(err, inspect.ErrLoginRefused) && startsNow(s.host, r.now()):
		return again("its own system does not answer yet")
	case err != nil:
		// (the move there needs no login: the ISP's button shuts the server down)
		why := " (" + oneLine(err.Error()) + "): "
		if errors.Is(err, inspect.ErrLoginRefused) {
			why = ": meshi shuts it down with the account's key only. Put that key on the server, "
		}
		return stepFailed(&endMessage{err: err, text: fmt.Sprintf(
			"%s lets nobody in, so it cannot be shut down cleanly%shave it wait in the rescue system first, without a reset, and install there, or choose another way", title, why)})
	case res.Readings.InMemory && !rec.Earlier && !mayRunThere(s.host.Status.Waiting):
		// (somebody started a rescue system there, and not through meshi)
		return stepFailed(rec.unknownThere(s.host))
	case res.Disks == nil || res.Disks.Survey == nil:
		why := "the look failed"
		if res.Disks != nil {
			why = res.Disks.Reason
		}
		if rec.Earlier {
			return next(fmt.Sprintf("no look before the restart (%s): the disks are looked at in the rescue system", why))
		}
		return stepFailed(&endMessage{text: fmt.Sprintf(unseen, title, why)})
	}
	if w := s.host.Status.Waiting; mayRunThere(w) {
		pinned, answers := run.trip.showsPinned(ctx, w)
		switch {
		case !rec.Earlier && (res.Readings.InMemory || pinned) && startsNow(s.host, r.now()):
			return again("the rescue system still answers there")
		case res.Readings.InMemory, pinned:
			return stepFailed(rec.unknownThere(s.host))
		case !answers:
			return stepFailed(&endMessage{text: fmt.Sprintf(unseen, title, "nothing answered there right after the look, and the server may be in the rescue system")})
		}
	}
	if key := res.HostKey; key != "" && !slices.Contains(rec.Keys, key) {
		// none was recorded: the system that shows this one is as decided
		rec.Keys = append(rec.Keys, key)
	}
	out := run.lookedToKeep(ctx, use, res.Disks, machineUUID(&res.Hardware))
	if was := out.mutate; was != nil && !res.Readings.InMemoryUnknown {
		now := r.now()
		out.mutate = func(h *v1alpha1.MeshiHost) {
			was(h)
			ownRuns(h, now)
		}
	}
	return out
}

// showsPinned says whether the server shows the host key of the rescue system that
// it waited in: it still runs there, whatever that system says of itself. It is
// asked for a key of that type, as a login may have shown one of another. Where the
// login went to another port, no rescue system answered it. answers is false where
// nothing answered.
func (t *rescueTrip) showsPinned(ctx context.Context, w *v1alpha1.HostWaiting) (pinned, answers bool) {
	key := parseHostKey(w.HostKey)
	if key == nil || v1alpha1.LoginPort(t.s.host, t.s.account) != rescuePort {
		return false, true
	}
	for range pinnedTries {
		if shown := t.hostKeyAt(ctx, rescuePort, key.Type()); shown != nil {
			return sameKey(key, shown), true
		}
	}
	return false, false
}

// pinnedTries is how often showsPinned asks a server that let meshi in just now.
const pinnedTries = 3

// unknownThere is the end of an install that keeps the data on a server that is in
// a rescue system, where nobody knows how its old system ended.
func (rec *installRecord) unknownThere(h *v1alpha1.MeshiHost) error {
	why := "nobody knows whether its old system was shut down cleanly: " + v1alpha1.ThenInstall
	if rec.Earlier {
		why = v1alpha1.ThenOffAndInstall
	}
	return &endMessage{text: fmt.Sprintf("Nothing was written and %s was not restarted. It is in a rescue system, and %s", v1alpha1.Title(h), why)}
}

// lookedToKeep keeps a look at the system that the server runs and compares
// it with the decision: the server is shut down next, or left alone where
// something is not as decided. uuid is the machine's, as that login read it.
func (run *installRun) lookedToKeep(ctx context.Context, use *diskUse, look *inspect.Look, uuid string) stepOutcome {
	s, rec, r := run.s, run.rec, run.s.r
	news := r.keepLook(ctx, s.disks(), s.host, s.id, look, uuid)
	now := r.now()
	if diffs := hostdisks.Differences(use.decision.Check(look.Survey, use.half)); len(diffs) > 0 {
		r.noteNews(ctx, s, news)
		return stepFailed(notAsDecided(s.host, use, diffs))
	}
	rec.WaitSince = nil
	out := stepNext(v1alpha1.StepEnterProviderRescue).with(rec.String(), rec.says("the disks are as decided; arming the rescue system and shutting the server down next"))
	out.mutate = func(h *v1alpha1.MeshiHost) { news.apply(h, now) }
	return out
}

// lookAtWritten looks at the disks in the system that an earlier install
// wrote completely, where the server runs it; nil where there is none, or it
// does not let meshi in or look.
func (run *installRun) lookAtWritten(ctx context.Context) *inspect.Look {
	prev := run.rec.Prev
	if prev == nil {
		return nil
	}
	look := run.lookIn(ctx, run.trip.address(), prev.Admin, prev.HostKey)
	if look.Survey == nil {
		logf.FromContext(ctx).Info("no look at the system the last install wrote", "reason", look.Reason)
		return nil
	}
	return look
}

// writtenAlready is the end of an install whose decision an earlier one
// wrote by, completely: that one's system runs on the server, in place of
// the one that the decision is about. The look at it is kept, so that a
// person can decide about it.
func (run *installRun) writtenAlready(ctx context.Context, use *diskUse, survey *umpdisks.Survey) error {
	s := run.s
	found := umpdisks.Difference{Code: umpdisks.DiffPlan, Text: hostdisks.ReplacedSystem + use.decision.Keep.Root.Name + ", which the last install wrote, and the decision is about the one before it"}
	s.r.noteNews(ctx, s, s.r.keepCheck(ctx, s, survey, use, []umpdisks.Difference{found}, ""))
	return run.replaced(ctx, use, nil, fmt.Sprintf("Nothing was written and %s was not restarted. The system that the last install wrote runs there", v1alpha1.Title(s.host)), "release the host")
}

// replaced is the end of an install that finds a new system in place of the
// one that its decision is about, as an earlier install, or this one, wrote
// it: begin says what happened to the server, and keep what a person does who
// wants that system.
func (run *installRun) replaced(ctx context.Context, use *diskUse, err error, begin, keep string) error {
	s, rec := run.s, run.rec
	rec.Replaced = true
	if rerr := s.record(ctx, rec.String(), ""); rerr != nil {
		logf.FromContext(ctx).Info("recording that the old system is replaced already failed", "error", rerr.Error())
	}
	return &endMessage{err: err, text: fmt.Sprintf("%s, in place of the one that %s decided about: to replace it too, decide about the disks of %s again, as they are now; to keep it, %s",
		begin, v1alpha1.PersonText(use.kept.By), v1alpha1.Title(s.host), keep)}
}

// savedRun is what an install that keeps the data leaves for the next one
// where it wrote and did not go through (status.written.run). It holds no
// secret.
type savedRun struct {
	// Spec is the SHA256 of the specification the installer had: another
	// one does not follow its run.
	Spec string `json:"spec,omitempty"`
	// Admin is the administrator of the system that it wrote, or was to.
	Admin string `json:"admin,omitempty"`
	// Rescue is ump's checkpoint, at the step where it ended: the
	// installer's, or one after it.
	Rescue json.RawMessage `json:"rescue,omitempty"`
	// Keys are the fingerprints of the host keys of the rescue systems that
	// the installs since then left the server in, which wrote nothing.
	Keys []string `json:"keys,omitempty"`
}

// maxSavedKeys is how many host keys savedRun keeps, the newest ones.
const maxSavedKeys = 8

// readSavedRun reads a status.written.run, with ump's checkpoint; both are
// empty for a text that is none.
func readSavedRun(text string) (savedRun, *install.Checkpoint) {
	var kept savedRun
	if text == "" || json.Unmarshal([]byte(text), &kept) != nil {
		return savedRun{}, nil
	}
	if cp, err := install.ParseCheckpoint(kept.Rescue); err == nil {
		return kept, &cp
	}
	return kept, nil
}

// withKeys is a status.written.run with these host keys beside its own; the
// text as it is where there are none, or it would grow too long.
func withKeys(text string, keys []string) string {
	kept, _ := readSavedRun(text)
	for _, key := range keys {
		if !slices.Contains(kept.Keys, key) {
			kept.Keys = append(kept.Keys, key)
		}
	}
	kept.Keys = kept.Keys[max(0, len(kept.Keys)-maxSavedKeys):]
	raw, err := json.Marshal(kept)
	if len(keys) == 0 || err != nil || len(raw) > v1alpha1.MaxWrittenRun {
		return text
	}
	return string(raw)
}

// writtenSystem is a system that an earlier install wrote completely, and
// that nobody saw run: who meshi logs in as there, on port 22, and its host
// key as the installer recorded it.
type writtenSystem struct {
	Admin   string `json:"admin"`
	HostKey string `json:"hostKey,omitempty"`
}

// knowServer writes down what tells this server, for an install that keeps
// the data: the fingerprints of the host keys that may answer at its address
// before the shutdown, and the system that an earlier install (left, its
// status.written.run) put there. Those are the keys that logins recorded, and
// the keys of the systems that this earlier install started, or installed, on
// this very server. One that somebody confirmed for the host's own login and
// that no login saw is not among them: it may be another machine's, which
// would take the shutdown, and the server would be reset while it runs. The
// look at a server that is on sees it, and adds it (lookToKeep).
func (rec *installRecord) knowServer(h *v1alpha1.MeshiHost, left string) {
	rec.Keys, rec.Prev = v1alpha1.SeenHostKeys(h), nil
	kept, cp := readSavedRun(left)
	rec.Keys = append(rec.Keys, kept.Keys...)
	if cp == nil || cp.Server != ispclient.Machine(h).Ref() {
		return
	}
	lines := []string{cp.HostKeys.Rescue, cp.HostKeys.Image, cp.HostKeys.System}
	if cp.Recorded != nil {
		lines = append(lines, cp.Recorded.HostKeys...)
	}
	for _, line := range lines {
		if key := parseHostKey(line); key != nil && !slices.Contains(rec.Keys, ssh.FingerprintSHA256(key)) {
			rec.Keys = append(rec.Keys, ssh.FingerprintSHA256(key))
		}
	}
	if afterInstaller(cp.Step) && kept.Admin != "" {
		rec.Prev = &writtenSystem{Admin: kept.Admin, HostKey: cp.HostKeys.System}
	}
}

// knows says whether a host key is one of the server's (knowServer).
func (rec *installRecord) knows(key ssh.PublicKey) bool {
	return slices.ContainsFunc(rec.Keys, func(print string) bool {
		hash, _, err := provider.ParseFingerprint(print)
		return err == nil && provider.HostKeyFingerprint{Fingerprint: print, Hash: hash}.Matches(key)
	})
}

// checkRunning is ump's check of the host key of the system that is to be
// shut down: another machine that answers at the server's address could take
// the shutdown in its place, and the provider then reset the server while
// it runs. meshi knows no key of a server that was off when it was to be
// looked at and that nobody logged in to before; nor does it know the rescue
// system that an earlier install left the server in before it answered. Such
// a server is refused, and not trusted: once it is off, there is nothing to
// shut down.
func (rec *installRecord) checkRunning(_ string, _ net.Addr, key ssh.PublicKey) error {
	switch {
	case rec.knows(key):
		return nil
	case len(rec.Keys) == 0:
		return errors.New("meshi knows no host key of the server")
	}
	return errors.New("the server's is another one")
}

// keptBy is how many volumes and partitions with data a decision leaves as
// they are, for the record of the install.
func keptBy(d *umpdisks.Decision) int32 {
	return int32(min(len(hostdisks.Kept(d)), math.MaxInt32))
}

// afterInstaller says whether ump's checkpoint is past its installer: the new
// system is written completely, and was not seen to run yet.
func afterInstaller(step install.Step) bool {
	switch step {
	case install.StepBootFromDisks, install.StepReboot, install.StepVerify:
		return true
	}
	return false
}

// installerDone is afterInstaller of the record, also once leave-rescue moved
// ump's checkpoint to its end.
func (rec *installRecord) installerDone() bool {
	return !rec.Unwritten && !rec.verified() && (rec.Rescue != nil && afterInstaller(rec.Rescue.Step) || afterInstaller(rec.LeftFrom))
}

// shownKeys are the fingerprints of the host keys of the rescue systems that
// this install may leave the server in.
func (rec *installRecord) shownKeys() []string {
	cp := rec.Rescue
	if cp == nil || rec.ResetAt == nil {
		return nil
	}
	var out []string
	if cp.Rescue != nil {
		for _, print := range cp.Rescue.HostKeyFingerprints {
			if print.Hash != "" {
				out = append(out, print.Fingerprint)
			}
		}
	}
	for _, line := range []string{cp.HostKeys.Rescue, cp.HostKeys.Image} {
		if key := parseHostKey(line); key != nil {
			out = append(out, ssh.FingerprintSHA256(key))
		}
	}
	return out
}

// saveRun writes ump's checkpoint of an install that keeps the data and may
// have written to status.written.run, before the cleanup moves it to its
// end: what the installer saved of the old system may be in the memory of
// the rescue system alone, and only an install that goes on there finds it.
// Once the installer was done, the next install finds its system there.
func (r *HostReconciler) saveRun(ctx context.Context, s *stepRun, rec *installRecord) error {
	raw, err := json.Marshal(rec.Rescue)
	if err != nil {
		return fmt.Errorf("writing down how far the installer came: %w", err)
	}
	text, err := json.Marshal(savedRun{Spec: rec.Spec, Admin: rec.Admin, Rescue: raw})
	if err != nil {
		return fmt.Errorf("writing down how far the installer came: %w", err)
	}
	if len(text) > v1alpha1.MaxWrittenRun {
		// ump's checkpoint has 12 KiB at most: the next install then looks
		// for the old system anew
		logf.FromContext(ctx).Info("how far the installer came is too long to keep", "bytes", len(text))
		return nil
	}
	d, err := r.hostDisks(ctx, s.host)
	if err != nil {
		return err
	}
	if d == nil {
		return nil
	}
	err = patchStatus(ctx, s.disks(), d, func(d *v1alpha1.MeshiHostDisks) {
		if w := d.Status.Written; w != nil && w.OperationID == cutBytes(s.id, 64) {
			w.Run = string(text)
		}
	})
	if err != nil {
		return fmt.Errorf("keeping how far the installer came failed: %w", err)
	}
	return nil
}

// goOn has the install go on in the rescue system where an earlier attempt
// with the same decision failed while it wrote: with ump's checkpoint of
// then, at the installer. ok is false where there is none, or the server
// runs that system no more, and the install takes the way of any other. A
// server that does not answer may have trouble with its network: a new way
// in would restart it, and lose what the installer saved, so that goOn asks
// again for goOnWait.
func (run *installRun) goOn(ctx context.Context, use *diskUse) (out stepOutcome, ok bool) {
	s, rec := run.s, run.rec
	cp := run.saved(use.run)
	if cp == nil {
		return stepOutcome{}, false
	}
	there, err := run.runsStill(ctx, cp)
	if err != nil {
		if rec.WaitSince == nil {
			rec.WaitSince = ptrTime(s.r.now())
		}
		if passed(rec.WaitSince, goOnWait, s.r.now()) {
			return stepOutcome{}, false
		}
		return stepAgain(installLook).with(rec.String(), "waiting for the rescue system the last install left: "+oneLine(err.Error())), true
	}
	if !there {
		return stepOutcome{}, false
	}
	rec.Rescue, rec.Resumed, rec.WaitSince = cp, true, nil
	return stepNext(v1alpha1.StepTakeDecision).with(rec.String(), "the server still runs the rescue system the last install left: this one goes on there"), true
}

// saved is ump's checkpoint of an earlier attempt, from
// status.written.run; nil where it is of no use to this install. A run of
// the installer with another specification is not followed: the installer
// runs again.
func (run *installRun) saved(text string) *install.Checkpoint {
	kept, cp := readSavedRun(text)
	m := ispclient.Machine(run.s.host)
	switch {
	case cp == nil, cp.Step != install.StepRunInstaller, cp.Server != m.Ref(), cp.HostKeys.Image == "", cp.Address != run.s.host.Status.Addresses.IPv4:
		return nil
	case kept.Spec != run.rec.Spec && cp.Disks == nil:
		// the installer was done, with another system
		return nil
	case kept.Spec != run.rec.Spec:
		cp.Run = nil
	}
	if cp.Rescue != nil {
		// the cleanup of that install disarmed it: what is armed now is
		// somebody else's
		cp.Rescue.Armed = false
	}
	return cp
}

// runsStill says whether the server runs ump's rescue system of a
// checkpoint: it shows the host key the checkpoint pinned, and lets the
// account's key in. An error says that it did not answer.
func (run *installRun) runsStill(ctx context.Context, cp *install.Checkpoint) (bool, error) {
	key := parseHostKey(cp.HostKeys.Image)
	if key == nil {
		return false, nil
	}
	other := false
	c, err := install.Dial(ctx, install.Target{
		Address: net.JoinHostPort(cp.Address, strconv.Itoa(rescuePort)), User: "root", Signers: []ssh.Signer{run.signer},
		HostKeyCallback: func(_ string, _ net.Addr, shown ssh.PublicKey) error {
			if other = !sameKey(key, shown); other {
				return errOtherSystem
			}
			return nil
		},
		HostKeyAlgorithms: hostKeyAlgorithms(key.Type()),
		Dial:              run.s.r.Options.Dial,
	})
	switch {
	case err == nil:
		_ = c.Close()
		return true, nil
	case other, errors.Is(err, install.ErrAuth):
		return false, nil
	}
	return false, err
}

// keepDown writes what a call of ump's enter-provider-rescue learned of the
// shutdown to the operation's checkpoint: that the system took it, and that
// it is down. ump could not record it where the request was removed
// meanwhile, or the hold, and the cleanup decides by it whether the server
// is started again.
func (run *installRun) keepDown(ctx context.Context) {
	s, seen := run.s, run.rec.Rescue.Rescue
	if !run.rec.keeps() || seen == nil || !seen.Halted && !seen.Down {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keysTimeout)
	defer cancel()
	_, err := s.write(ctx, s.r.patcher(), s.host.DeepCopy(), func(h *v1alpha1.MeshiHost) {
		op := h.Status.LastOperation
		rec, err := readInstallRecord(op.Checkpoint)
		if err != nil || rec.ShutAt == nil || rec.Rescue == nil || rec.Rescue.Rescue == nil {
			return
		}
		known := rec.Rescue.Rescue
		if known.Halted == (known.Halted || seen.Halted) && known.Down == (known.Down || seen.Down) {
			return
		}
		known.Halted, known.Down = known.Halted || seen.Halted, known.Down || seen.Down
		op.Checkpoint = rec.String()
	})
	if err != nil {
		logf.FromContext(ctx).Info("recording that the server shut down failed", "error", err.Error())
	}
}

// lookKeeper keeps what ump's library finds of the disks in its rescue
// system as it comes: the look, and with the way keep the installer's plan,
// each with its comparison with the decision.
type lookKeeper struct {
	run *installRun
	use *diskUse
	// survey and plan are the last ones; read is the plan as ump reads it,
	// nil where it does not.
	survey *umpdisks.Survey
	plan   string
	read   *umpdisks.KeepPlan
	// news is what the host's status is to say of the last look.
	news *diskNews
}

// into has an installation report to the keeper.
func (k *lookKeeper) into(ctx context.Context, in *install.Installation) {
	in.Surveyed = func(survey *umpdisks.Survey) {
		k.survey = survey
		if k.run.s.forMachine() {
			k.run.rec.Look = survey.Hash()
		}
		k.keep(ctx)
	}
	in.Planned = func(text []byte) {
		k.run.notePlan(ctx, text)
		k.plan = cutBytes(strings.ToValidUTF8(string(text), "?"), v1alpha1.MaxDiskPlan)
		if read, err := umpdisks.ParseKeepPlan(text); err == nil && read.Refused == "" {
			k.read = &read
		}
		k.keep(ctx)
	}
}

// keep compares the look with the decision, as ump does right after, and
// keeps both. A plan is compared with a look that saw everything only: where
// arrays or volume groups were not started, ump looks again.
func (k *lookKeeper) keep(ctx context.Context) {
	if k.survey == nil {
		return
	}
	dec := k.use.decision
	diffs := dec.Check(k.survey, k.run.wrote(k.use.half))
	unseen := slices.ContainsFunc(k.survey.Things, func(t umpdisks.Thing) bool { return t.Inactive })
	if len(diffs) == 0 && k.read != nil && !unseen {
		diffs = dec.Covers(k.survey, *k.read)
	}
	k.news = k.run.s.r.keepCheck(ctx, k.run.s, k.survey, k.use, diffs, k.plan)
}

// wrote is what may be half-written on the disks, for a comparison: what an
// earlier install with the decision wrote to, and what this one did where
// its installer runs again.
func (run *installRun) wrote(half *umpdisks.Written) *umpdisks.Written {
	cp := run.rec.Rescue
	if !cp.Wrote {
		return half
	}
	own := cp.Written()
	if half == nil || own == nil {
		if own == nil {
			return half
		}
		return own
	}
	out := &umpdisks.Written{Disks: slices.Clone(half.Disks), Tables: append(slices.Clone(half.Tables), own.Tables...), Places: append(slices.Clone(half.Places), own.Places...)}
	for _, d := range own.Disks {
		if !slices.ContainsFunc(half.Disks, func(o umpdisks.DiskRef) bool { return o.Size == d.Size && sharesIdentity(o.IDs, d.IDs) }) {
			out.Disks = append(out.Disks, d)
		}
	}
	return out
}

// keptDiffer is the end of an install that keeps the data and whose disks,
// or whose installer's plan, are not as decided. Where an earlier install
// wrote, and what the installer saved of the old system is gone with the
// rescue system it was in, no other attempt with this decision gets
// further; nor where that install wrote its system completely. The message
// says what a person can do.
func (run *installRun) keptDiffer(ctx context.Context, changed *install.DisksChanged, use *diskUse) error {
	s, rec := run.s, run.rec
	nothing := "Nothing was written. " + unwrittenEnd(s.host, rec)
	if rec.mayHaveWritten() {
		nothing = "Nothing more was written. " + v1alpha1.Title(s.host) + " stays in ump's rescue system"
	}
	found := func(begins string) int {
		return slices.IndexFunc(changed.Differences, func(d umpdisks.Difference) bool {
			return d.Code == umpdisks.DiffPlan && strings.HasPrefix(d.Text, begins)
		})
	}
	wrote := rec.Earlier || rec.mayHaveWritten()
	if wrote && found(hostdisks.ReplacedSystem) >= 0 {
		return run.replaced(ctx, use, changed, nothing+". The system that the last install wrote is on "+use.decision.Keep.Root.Name, "release the host and reset it")
	}
	i := found(hostdisks.NoOldSystem)
	if i < 0 || !wrote {
		return &endMessage{err: changed, text: fmt.Sprintf("%s. Since %s decided: %s",
			nothing, v1alpha1.PersonText(use.kept.By), changedText(hostdisks.Differences(changed.Differences)))}
	}
	rec.Lost = true
	if err := s.record(ctx, rec.String(), ""); err != nil {
		logf.FromContext(ctx).Info("recording that the installer finds no old system failed", "error", err.Error())
	}
	return &endMessage{err: changed, text: fmt.Sprintf("%s. The installer finds no old system on %s any more: what it saved of it went with the rescue system it was in. "+
		"%sNo install with this decision gets further: use ump's command line (--keep-data --root), or decide disk by disk and leave them as they are%s",
		nothing, strings.TrimPrefix(hostdisks.WhatChanged(changed.Differences[i].Text), hostdisks.NoOldSystem), untouched(use.decision), erasedElse(use.decision))}
}

// erasedElse names what another decision, disk by disk, cannot leave alone:
// what is on the old system's own disk; "" for nothing.
func erasedElse(d *umpdisks.Decision) string {
	names, many := hostdisks.KeptBeside(d)
	switch {
	case names == "":
		return ""
	case many:
		return ", which erases " + names + ": they are on the old system's disk"
	}
	return ", which erases " + names + ": it is on the old system's disk"
}

// untouched says what an install that failed left alone, with a blank after
// it; "" where the decision keeps nothing.
func untouched(d *umpdisks.Decision) string {
	names, many := hostdisks.KeptNames(d)
	switch {
	case names == "":
		return ""
	case many:
		return names + " were not touched. "
	}
	return names + " was not touched. "
}

// keepFailed is the end of an install that keeps the data and whose
// installer failed once it may have written: the old root is gone, or moved
// aside, and everything else is as it was. Where nothing says that the
// installer wrote, it may never have run: its start is recorded before it
// goes out. Where the server is then is the note's, once the cleanup looked
// (leftNote).
func (run *installRun) keepFailed(err error) error {
	begun, root := "Writing had begun: ", "The old root is gone. "
	if !run.rec.Rescue.Wrote {
		begun, root = "Writing may have begun: ", "The old root may be gone. "
	}
	kept := ""
	if d := run.decision; d != nil {
		if d.Keep != nil && d.Keep.KeepRoot {
			root = "The old system may be moved aside already. "
		}
		kept = untouched(d)
	}
	return &endMessage{text: begun + writeFailure(err) + ". " + strings.TrimSuffix(root+kept, ". "), err: err}
}

// notShut is the end of an install whose server was not shut down, and so
// was not reset either: its system did not go down or let nobody in to do
// it (ErrRefused), or there was no way to the server from here for as long
// as the step waits. ump's words are kept but for the system that took too
// long. The error wraps nothing: a rate limit that ump met as it disarmed
// the rescue system again is the cleanup's, and does not begin the step
// anew.
func notShut(h *v1alpha1.MeshiHost, err error) error {
	msg := oneLine(err.Error())
	if strings.Contains(msg, " did not shut down within ") && errors.Is(err, install.ErrRefused) {
		return &endMessage{text: v1alpha1.Title(h) + " did not shut down. Nothing was written, and it was not reset. " +
			"Stop what hangs there, or look through the rescue system"}
	}
	return errors.New(strings.TrimSuffix(msg, "; calling again goes on from here"))
}

// How the cleanup leaves a server whose system was told to shut down, or
// that was reset (installRecord.Left).
const (
	// leftRuns: the system on its disks runs, or starts.
	leftRuns = "runs"
	// leftHangs: its system took the shutdown and still runs.
	leftHangs = "hangs"
	// leftRescue: it runs the rescue system.
	leftRescue = "rescue"
	// leftOther: it runs a system that meshi does not know.
	leftOther = "other"
	// leftOn: the server was off before, and the system on its disks runs;
	// leftOnUnseen: nothing says what runs there (switchOffKept).
	leftOn       = "on"
	leftOnUnseen = "on-unseen"
	// leftUnknown: nothing says whether it runs.
	leftUnknown = "unknown"
	// leftWaits: it runs the rescue system that it waited in before the
	// operation, which no reset restarted.
	leftWaits = "waits"
)

// leftAs is how a cleanup without boot-back leaves the server, by one look at
// it: somebody may have started it since the install last saw it, into the
// rescue system that was armed for it too. "" where nothing answers and the
// install neither told its system to shut down nor reset it, nor may have
// written: one that goes on where an earlier one failed does none of the first
// two.
func (rec *installRecord) leftAs(ctx context.Context, t *rescueTrip) string {
	hangs := rec.ResetAt == nil && halted(rec.Rescue)
	switch seen, _ := t.look(ctx); {
	case seen == systemDisks:
		return leftRuns
	case seen == systemInRescue:
		return leftRescue
	case rec.ResetAt == nil && rec.ShutAt == nil && !rec.Told && !hangs && !rec.mayHaveWritten():
		return ""
	case seen == systemUnknown && !(hangs && rec.shutPort(t.s) != rescuePort):
		return leftOther
	case hangs:
		// its SSH server is gone; it may be down by now, or not yet. Another
		// program of that system may still answer at the rescue system's port.
		return leftHangs
	}
	return leftUnknown
}

// shutPort is the SSH port of the system that is to be shut down.
func (rec *installRecord) shutPort(s *stepRun) int {
	if rec.Prev != nil {
		return rescuePort // that of a system an installer wrote
	}
	return rec.trip(s).ownPort()
}

// inRescue says whether the cleanup left the server in the rescue system: it
// was seen there; or it answered nothing while ump's starts; or, where nobody
// came to look, the rescue system answered and nothing restarted the server
// since.
func (rec *installRecord) inRescue() bool {
	if rec.Left != "" && rec.Left != leftUnknown {
		return rec.Left == leftRescue
	}
	if rec.ResetAt == nil || !rec.sawRescue() || rec.shutWritten() {
		return false
	}
	at, started := rec.Rescue.Step, rec.Rescue.Started
	if rec.LeftFrom != "" {
		at, started = rec.LeftFrom, rec.LeftStarted
	}
	switch at {
	case install.StepWaitImage:
		return true
	case install.StepLoadImage:
		return rec.Left == "" || started
	case install.StepReboot, install.StepVerify:
		return false
	}
	return rec.Left == ""
}

// rebootInstalled is ump's reboot from its rescue system into the new system.
// Somebody may have started that one already, with the kept volumes mounted.
// ump's library leaves a server alone that shows the host key of the new
// system or of the old one, but has the provider reset one that did not
// answer for a minute (installWaits.Down), and a system may take longer to
// start. So meshi looks first: where the server shows another key, the reboot
// counts as gone out, and verify looks at what runs there. One that answers
// nothing for backLimit is ump's rescue system that hangs, which the provider
// resets; one that refuses connections for so long runs something, and is left
// to verify.
func rebootInstalled(ctx context.Context, s *stepRun) stepOutcome {
	run, out, ok := beginInstall(ctx, s, true)
	if !ok {
		return out
	}
	if out, ok := run.resumed(v1alpha1.StepReboot); ok {
		return out
	}
	rec, now := run.rec, s.r.now()
	if image := parseHostKey(rec.Rescue.HostKeys.Image); rec.keeps() && !rec.Rescue.Started && image != nil {
		if rec.WaitSince == nil {
			rec.WaitSince = ptrTime(now)
		}
		key := run.trip.hostKeyAt(ctx, rescuePort, image.Type())
		silent := key == nil && run.trip.sight(ctx).seen == sightSilent
		rec.Quiet = rec.Quiet.next(silent, now)
		switch {
		case key != nil:
			rec.Rescue.Started = !sameKey(key, image)
		case rec.Quiet.lasted(backLimit):
		case !silent && passed(rec.WaitSince, backLimit, now):
			rec.Rescue.Started = true
		default:
			return stepAgain(installLook).with(rec.String(), "waiting for the rescue system to answer, to restart the server from it")
		}
		rec.Quiet = nil
	}
	return run.call(ctx, v1alpha1.StepReboot, install.Reboot)
}

// startAgain starts a server again whose system this install shut down, or
// may have told to, and which it did not reset into the rescue system. It
// looks at the server and at its power first. A server that is off is
// switched on; one that took the shutdown and answers nothing for downQuiet
// is down, with its power on, and is reset. Somebody may have started the
// server meanwhile. Its old system runs where that one's host key answers
// again after its SSH server was gone. It may also run the rescue system that
// was armed for it: where the provider reported that system's host keys, and
// the server shows one of them, the old system is down as well, and the way
// back is that of a server that was reset into it (bootBack). A system that
// still runs is left alone, also one that hangs in its shutdown, and so are a
// server that shows any other host key and one of which nobody can say
// whether it is down: the install's message says so. A run that ended in
// between, with a restart of meshi too, goes on from the record.
func startAgain(ctx context.Context, s *stepRun, rec *installRecord) stepOutcome {
	t, now := rec.trip(s), s.r.now()
	if rec.Back == nil {
		rec.Back = &rescueBack{}
	}
	if rec.BackSince == nil {
		rec.BackSince = ptrTime(now)
	}
	p, err := t.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	m := ispclient.Machine(s.host)
	state, err := p.PowerState(ctx, m)
	if err != nil {
		return stepFailed(t.failed(fmt.Errorf("reading the power of server %s failed: %w", m.ID, err)))
	}
	back, shut := rec.Back, rec.Rescue.Rescue
	seen := t.sight(ctx)
	port := rec.shutPort(s)
	if slices.Contains(seen.refused, port) && back.SentAt == nil && !shut.Halted {
		// its SSH server ended, and its kernel still runs; a port that
		// nothing listened on before says nothing
		shut.Halted = true
	}
	rec.Gone = rec.Gone || seen.seen == sightSilent || slices.Contains(seen.refused, port)
	var runs answer
	if seen.seen == sightOpen {
		runs = rec.answers(ctx, t, seen)
	}
	rec.Quiet = rec.Quiet.next(seen.seen == sightSilent, now)
	if runs.system == systemInRescue {
		rec.ResetAt, rec.Rescue.HostKeys.Rescue, rec.Asked = ptrTime(now), hostKeyLine(runs.key), true
		return t.bootBack(ctx)
	}
	end := func(left string) stepOutcome {
		rec.Left = left
		return stepDone(outcome{message: "the server was not reset"}).with(rec.String(), "")
	}
	over := passed(rec.BackSince, backLimit, now)
	off := state == provider.PowerOff
	switch {
	case back.SentAt != nil && runs.system == systemDisks:
		return end(leftRuns)
	case back.SentAt != nil && !(off && passed(back.SentAt, resetTakes, now)):
		switch {
		case back.Accepted && passed(back.SentAt, resetTakes, now):
			return end(leftRuns)
		case passed(back.SentAt, backLimit, now):
			return end(leftUnknown)
		}
		return t.lookAgain("waiting for the server to start its old system")
	case off && passed(rec.BackSince, 2*backLimit, now):
		return end(leftUnknown)
	case off:
		return t.send(ctx, "switching the server on again", func(ctx context.Context) error { return p.PowerOn(ctx, m) })
	case runs.system == systemDisks && (shut.Down || !shut.Halted && passed(rec.BackSince, resetTakes, now) || rec.Gone && passed(rec.ShutAt, resetTakes, now)):
		return end(leftRuns)
	case seen.seen == sightSilent && (shut.Halted || shut.Down):
		if !rec.Quiet.lasted(downQuiet) {
			// one that somebody starts answers nothing either while it boots
			return t.lookAgain("the server shut down; waiting whether it is down, to start its old system again: do not start it meanwhile")
		}
		return t.send(ctx, "starting the server from its disks", func(ctx context.Context) error { return p.Reboot(ctx, m, provider.RebootHard) })
	case over && (runs.system == systemDisks || seen.seen == sightRefused):
		return end(leftHangs)
	case over && seen.seen == sightOpen:
		return end(leftOther)
	case over:
		return end(leftUnknown)
	}
	return t.lookAgain("waiting whether the server shuts down, to start its old system again")
}

// An answer is which system takes connections at a server that was told to
// shut down; key is the host key that the provider reported for its rescue
// system, where that is what answers.
type answer struct {
	system rescueSystem
	key    ssh.PublicKey
}

// answers says which system takes connections at the server's SSH ports: the
// old one (systemDisks), by its host key, also one that somebody confirmed
// and no login saw, or since no rescue system answers on its port; the
// provider's rescue system, by the keys that the provider reported as it
// armed it; or another one (systemUnknown). Where the provider reports none
// (Hetzner Cloud), its rescue system is unknown too, whatever the account
// says of a new host key: the old system may hang with its volumes mounted
// while something else answers at the address, and somebody may have
// installed another one there.
func (rec *installRecord) answers(ctx context.Context, t *rescueTrip, seen view) answer {
	port := t.ownPort()
	if port != rescuePort && slices.Contains(seen.open, port) {
		return answer{system: systemDisks}
	}
	cp := rec.Rescue
	running, known := parseHostKey(cp.HostKeys.Running), v1alpha1.HostKeys(t.s.host)
	keys, _ := t.hostKeys(ctx, nil)
	for _, key := range keys {
		switch {
		case running != nil && sameKey(running, key), rec.knows(key), slices.Contains(known, ssh.FingerprintSHA256(key)):
			return answer{system: systemDisks}
		case provider.CheckHostKey(cp.Rescue.HostKeyFingerprints, key) == nil:
			return answer{system: systemInRescue, key: key}
		}
	}
	return answer{system: systemUnknown}
}

// A sight is what connections to the SSH ports of the system on a server's
// disks come to, as ump's library reads it while that system shuts down; of
// two ports the highest one counts.
type sight int

const (
	// sightSilent: nothing answers.
	sightSilent sight = iota
	// sightUnsure: no connection got as far as the server.
	sightUnsure
	// sightRefused: a kernel runs there, and refuses the connection.
	sightRefused
	// sightOpen: an SSH port takes connections.
	sightOpen
)

// view is one look at these ports: open and refused are those that did.
type view struct {
	seen          sight
	open, refused []int
}

// dial opens a connection to the server, and keeps in t.at what it came to.
func (t *rescueTrip) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	dial := t.s.r.Options.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	c, err := dial(ctx, network, addr)
	t.at = max(t.at, sightOf(err, t.address()))
	return c, err
}

// sight looks at the server's SSH ports: that of the system on its disks,
// and 22.
func (t *rescueTrip) sight(ctx context.Context) view {
	addr := t.address()
	var v view
	for _, port := range slices.Compact([]int{t.ownPort(), rescuePort}) {
		dctx, cancel := context.WithTimeout(ctx, scanTimeout)
		c, err := t.dial(dctx, "tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
		if err == nil {
			_ = c.Close()
		}
		cancel()
		seen := sightOf(err, addr)
		switch seen {
		case sightOpen:
			v.open = append(v.open, port)
		case sightRefused:
			v.refused = append(v.refused, port)
		}
		v.seen = max(v.seen, seen)
	}
	return v
}

// sightOf reads the error of a connection to the server at addr. An error
// that names another address, or a name without one, is of a host on the way
// there.
func sightOf(err error, addr string) sight {
	var ne net.Error
	switch {
	case err == nil:
		return sightOpen
	case errors.As(err, new(*net.DNSError)) || ofAnother(err, addr):
		return sightUnsure
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout(),
		errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.EHOSTDOWN):
		return sightSilent
	case errors.Is(err, syscall.ECONNREFUSED):
		return sightRefused
	}
	return sightUnsure
}

// ofAnother says whether the error of a connection to addr names another
// address.
func ofAnother(err error, addr string) bool {
	want, perr := netip.ParseAddr(addr)
	var op *net.OpError
	for ; perr == nil && errors.As(err, &op); err = op.Err {
		if op.Addr == nil {
			continue
		}
		if got, aerr := netip.ParseAddrPort(op.Addr.String()); aerr == nil && got.Addr().Unmap() != want.Unmap() {
			return true
		}
	}
	return false
}

// stillGoesDown is what a note says of a system that took the shutdown and did
// not go down. The person who reads it waits as long as meshi does (downText).
const stillGoesDown = "its system took the shutdown and may still go down"

var downText = fmt.Sprintf("nothing has answered there for %d minutes", downQuiet/time.Minute)

// keepNote is what a failed install that keeps the data adds to its message
// of the server: that it is not running as before, where meshi knows, or
// that nobody can say. A halted server has its power on at its provider, and
// only a reset starts it.
func (rec *installRecord) keepNote() string {
	later := stillGoesDown + ": once " + downText + ", reset it"
	switch cp := rec.Rescue; {
	case rec.Left == leftRuns:
		return ""
	case rec.Left == leftHangs:
		return later
	case rec.Left == leftRescue:
		return "it runs the rescue system: a reset starts it from its disks again"
	case leftText(rec.Left) != "":
		return leftText(rec.Left)
	case rec.ResetAt == nil && (rec.ShutAt != nil || rec.Told && !halted(cp)):
		// the cleanup did not come to look
		return leftText(leftUnknown)
	case rec.ResetAt == nil && halted(cp):
		return later
	}
	return ""
}

// leftNote is what a note about a new system that this install may have
// half-written adds of the server: what the cleanup saw there, for somebody
// may have started it from its disks since.
func (rec *installRecord) leftNote() string {
	switch rec.Left {
	case leftRescue:
		return "; the server stays in the rescue system"
	case leftRuns:
		return "; the server was started from its disks meanwhile, and its system runs"
	case leftOther:
		return "; the server runs a system that meshi does not know: look at it"
	case leftUnknown:
		return "; the server does not answer: look at it at its provider"
	}
	return ""
}

// halted says whether the server's system took the shutdown, and was not
// down when ump's library last looked.
func halted(cp *install.Checkpoint) bool {
	return cp != nil && cp.Rescue != nil && cp.Rescue.Halted && !cp.Rescue.Down
}

// downNote is what a note about half-written disks adds where this install
// shut the server down, or may have, and did not see it in the rescue system
// since: a reset that the provider did not answer may not have gone out.
// meshi starts nothing from such disks, and an install refuses a server that
// is on and answers nothing. The way on is not keepNote's: a reset would
// start what is half-written. A system that still runs has the volumes that
// stay mounted: its power is not to be cut.
func (rec *installRecord) downNote() string {
	hangs := halted(rec.Rescue)
	switch told := rec.ShutAt != nil || rec.Told || hangs; {
	case rec.Left == leftOn, rec.Left == leftOnUnseen:
		return "; " + leftText(rec.Left)
	case !told, rec.sawRescue(), rec.Left == leftRuns:
		return ""
	case rec.Left == leftHangs, rec.Left == "" && rec.ResetAt == nil && hangs:
		return "; " + stillGoesDown + ": switch it off at its provider only once " + downText + ", then install again"
	case rec.Left == leftOther:
		return "; the server runs a system that meshi does not know: look at it before you install again"
	}
	return "; the server may be shut down: switch it off at its provider before you install again"
}

// asideFolder is where the installer moved the old system's files, from its
// record of the new system (aside, "DEVICE:PLACE DEVICE:PLACE"): the folder
// /old-root-DATE, or for a root that is a btrfs subvolume the subvolume
// NAME-old-DATE; "" where it says none.
func asideFolder(aside string) string {
	for _, one := range strings.Fields(aside) {
		_, place, _ := strings.Cut(one, ":")
		if strings.HasPrefix(place, "/old-root-") || !strings.HasPrefix(place, "/") && strings.Contains(place, "-old-") {
			return place
		}
	}
	return ""
}
