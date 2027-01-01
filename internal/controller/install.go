// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/machineconfig"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds install (docs/design.md, "OS installs"): a person asks
// for it on one host, and ump's installation library (pkg/install) does
// the work, one of its steps per step of the operation. The disks are
// looked at twice more than the person did: in the system that runs,
// before the server is restarted, and in ump's rescue system right before
// the first write; what nobody agreed to lose stops the installation with
// nothing written. The host is held from the first step on (spec.hold,
// reason Install) until somebody releases it. The way into the provider's
// rescue system and back is rescue.go's; the decision about the disks is
// install_disks.go's.

// installCode is install's code. The steps that call ump's library resume
// from ump's checkpoint (Own): what may have gone out is recorded before it
// does, and ump sends nothing twice. take-decision and restore-hold say by
// a look at the objects whether they went through.
var installCode = actionCode{
	steps: map[string]stepCode{
		v1alpha1.StepHold:                {resume: resumeCheck, run: takeHold, check: holdTaken},
		v1alpha1.StepCheck:               {resume: resumeRepeat, run: checkInstall},
		v1alpha1.StepLook:                {resume: resumeRepeat, limit: keepLookLimit, run: lookBefore},
		v1alpha1.StepEnterProviderRescue: {resume: resumeOwn, limit: keepLimit(keepEnterLimit), run: umpStep(v1alpha1.StepEnterProviderRescue, install.EnterProviderRescue)},
		v1alpha1.StepLoadImage:           {resume: resumeOwn, run: loadImage},
		v1alpha1.StepWaitImage:           {resume: resumeOwn, run: umpStep(v1alpha1.StepWaitImage, install.WaitImage)},
		v1alpha1.StepCheckDisks:          {resume: resumeRepeat, limit: keepLimit(keepCheckLimit), run: checkDisks},
		v1alpha1.StepTakeDecision:        {resume: resumeCheck, run: takeDecision, check: decisionTaken},
		v1alpha1.StepRunInstaller:        {resume: resumeOwn, limit: keepLimit(keepRunLimit), run: runInstaller},
		v1alpha1.StepBootFromDisks:       {resume: resumeOwn, run: umpStep(v1alpha1.StepBootFromDisks, install.BootFromDisks)},
		v1alpha1.StepReboot:              {resume: resumeOwn, run: rebootInstalled},
		v1alpha1.StepVerify:              {resume: resumeOwn, run: umpStep(v1alpha1.StepVerify, install.Verify)},
		v1alpha1.StepLookAfter:           {resume: resumeRepeat, run: lookAfter},
	},
	cleanupSteps: map[string]stepCode{
		v1alpha1.StepLeaveRescue: {
			resume: resumeRepeat, run: leaveInstall,
			leaves: "the rescue system may still be armed, and the server may still run it",
		},
		v1alpha1.StepBootBack: {
			resume: resumeOwn, run: bootBackInstall,
			leaves: "the server may still run a rescue system, or be on although it was off",
		},
		v1alpha1.StepRestoreHold: {
			resume: resumeCheck, run: restoreHold, check: holdRestored,
			leaves: "the host may still be held for the install, and its decision about the disks marked as used by it",
		},
	},
	cleanup: func(op *v1alpha1.OperationStatus) []string {
		rec, err := readInstallRecord(op.Checkpoint)
		if err != nil {
			// nothing that may start half-written disks: the step says
			// that it cannot read the record, and the server stays as it is
			return []string{v1alpha1.StepLeaveRescue}
		}
		return rec.cleanup(slices.Contains(op.Started, v1alpha1.StepHold))
	},
	owes: func(op *v1alpha1.OperationStatus) (owed, off bool) { return lostOwed(op), false },
	ends: &actionEnds{note: rescueNote(installNote), record: endInstall, audit: installAudit, systemGone: oldSystemGone},
}

// installLook is how soon a step that waits for the server looks again;
// run-installer, which follows the installer, looks again after
// installerLook.
const (
	installLook   = 10 * time.Second
	installerLook = 15 * time.Second
	// storageLook is how soon a step whose profile or storage cannot be
	// read looks again, and storageTries how often check does.
	storageLook  = time.Minute
	storageTries = 3
	// waitWindow is how long enter-provider-rescue, wait-image and verify
	// wait for the server, from the start of their wait.
	waitWindow = 15 * time.Minute
	// maxBacks is how often ump may send its checkpoint back to an earlier
	// step (the jump or the reboot did not take), maxDrops how often a
	// step's connection may end before it fails.
	maxBacks = 2
	maxDrops = 3
	// maxWarnings is how many of the provider's warnings check keeps for
	// the message of a failed fetch.
	maxWarnings = 4
)

// installWaits are how long one call of ump's step waits for the server;
// the step looks again after installLook. Installer stays under
// run-installer's limit: one call follows the installer for so long.
// Shutdown and Quiet are no waits to cut into calls: a system that is not
// down by then stays.
var installWaits = install.Waits{
	Rescue: 30 * time.Second, Down: 60 * time.Second, Image: 30 * time.Second, System: 30 * time.Second,
	Shutdown: 5 * time.Minute, Quiet: downQuiet,
	Installer: 45 * time.Second, Poll: 5 * time.Second,
}

// installRecord is install's checkpoint. It holds hashes and ump's
// checkpoint, never a secret, a survey or a decision's text.
type installRecord struct {
	// Key is the SHA256 fingerprint of the account's key as check read it:
	// the rescue systems are armed with it, and the new system's
	// administrator gets it.
	Key string `json:"key,omitempty"`
	// Spec is the SHA256 of the specification check resolved, with the
	// hostname: a profile that changes meanwhile is not installed.
	Spec string `json:"spec,omitempty"`
	rescueRecord
	// PrevHold is the hold the host had before this operation took it (a
	// reinstall's); nil for none.
	PrevHold *v1alpha1.HostHold `json:"prevHold,omitempty"`
	// WaitSince is when the step that waits for the server began to wait.
	WaitSince *metav1.Time `json:"waitSince,omitempty"`
	// Backs is how often ump sent its checkpoint back to an earlier step,
	// Drops how often the connection of the step under way ended, Tries
	// how often check found ump's storage unreadable.
	Backs int `json:"backs,omitempty"`
	Drops int `json:"drops,omitempty"`
	Tries int `json:"tries,omitempty"`
	// Decision is the hash of the decision about the disks the install
	// writes by; Made says that check made it (a server that looks empty),
	// Half that an earlier install with it may have written
	// (status.written), and Rule that it is the account's rule for new servers
	// that decided (hostdisks.ByRule).
	Decision string `json:"decision,omitempty"`
	Made     bool   `json:"made,omitempty"`
	Half     bool   `json:"half,omitempty"`
	Rule     bool   `json:"rule,omitempty"`
	// Way, LostCount and LostUsed are the decision's way, and how many
	// things it loses and how much they hold, for the audit event.
	Way string `json:"way,omitempty"`
	// Look is the hash of the last look at the disks in ump's rescue system, of
	// an install for a cluster (claimLook).
	Look      string `json:"look,omitempty"`
	LostCount int    `json:"lostCount,omitempty"`
	LostUsed  int64  `json:"lostUsed,omitempty"`
	// Warnings are what the provider said stands in the way, for the
	// message of a failed fetch.
	Warnings []string `json:"warnings,omitempty"`
	// Unwritten says that nothing was written when leave-rescue began,
	// which moves ump's checkpoint to its end: the server may start from
	// its disks. LeftFrom and LeftStarted are where ump's checkpoint was
	// then.
	Unwritten   bool         `json:"unwritten,omitempty"`
	LeftFrom    install.Step `json:"leftFrom,omitempty"`
	LeftStarted bool         `json:"leftStarted,omitempty"`
	// Earlier says that an earlier install may have left the disks
	// half-written: check found its status.written on the host's
	// MeshiHostDisks. The server is then never started from its disks,
	// also where this install writes nothing, but for shutWritten.
	Earlier bool `json:"earlier,omitempty"`
	// PrevUsedBy and PrevWritten are the earlier install's mark on the
	// decision about the disks and its status.written, as take-decision
	// found them before it marked the decision as this install's;
	// restore-hold puts them back.
	PrevUsedBy  string                 `json:"prevUsedBy,omitempty"`
	PrevWritten *v1alpha1.DisksWritten `json:"prevWritten,omitempty"`
	// OldSystem says that verify found the system the server ran before
	// started again, from a disk the installer left alone: nothing is
	// half-written.
	OldSystem bool `json:"oldSystem,omitempty"`
	// AfterWhy is why nobody could look at the disks after the install,
	// recorded before look-after keeps what it found, for a look-after
	// that runs again.
	AfterWhy string `json:"afterWhy,omitempty"`

	// Silent, Closed and Blind are, of an install that is to start in the rescue
	// system that the server waits in (install_waiting.go), how long nothing has
	// answered check there, how long a system has run there that takes no SSH
	// connection, and how long meshi could not look; Returns is how often a later
	// step had check look again. Anew is why the server is restarted into a fresh
	// rescue system although it was in one, and Stranger what is known of the
	// system that runs there and that nobody knows, which ends the install.
	Silent   *stretch `json:"silent,omitempty"`
	Closed   *stretch `json:"closed,omitempty"`
	Blind    *stretch `json:"blind,omitempty"`
	Returns  int      `json:"returns,omitempty"`
	Anew     string   `json:"anew,omitempty"`
	Stranger string   `json:"stranger,omitempty"`

	// The rest is of an install that keeps the data (install_keep.go).

	// Ended, Held, Warned and Unclean are of install_keep_waiting.go. Ended is
	// why check ended the install on a server that was left in the rescue system.
	// Held says that the disks may be read-only in the rescue system that the
	// server waits in (holdDisks). Warned are the warnings for the message of the
	// install's end, and Unclean says that the installer's plan has one: the old
	// root was not unmounted cleanly.
	Ended   string `json:"ended,omitempty"`
	Held    bool   `json:"held,omitempty"`
	Warned  string `json:"warned,omitempty"`
	Unclean bool   `json:"unclean,omitempty"`

	// Kept is how many volumes and partitions with data the decision leaves
	// as they are, and Admin the administrator of the new system.
	Kept  int32  `json:"kept,omitempty"`
	Admin string `json:"admin,omitempty"`
	// Keys are the fingerprints of the host keys that tell the server before
	// its shutdown, and Prev the system that an earlier install wrote there
	// completely (knowServer).
	Keys []string       `json:"keys,omitempty"`
	Prev *writtenSystem `json:"prev,omitempty"`
	// Port is the SSH port of the server's own system, as look found it in
	// the host's login or the account's settings: that system stays on it,
	// whatever becomes of those (rescueTrip.ownPort).
	Port int `json:"port,omitempty"`
	// ShutAt is when the shutdown of the running system was recorded, right
	// before it went out; nil while none may have, and once ump took it
	// back: the system did not shut down. Told says that ump took one back,
	// which it does as well where it cannot say whether the system took it.
	ShutAt *metav1.Time `json:"shutAt,omitempty"`
	Told   bool         `json:"told,omitempty"`
	// Resumed says that Rescue is ump's checkpoint of an earlier install
	// with the decision, in whose rescue system this one goes on; Began
	// that this one came to its installer.
	Resumed bool `json:"resumed,omitempty"`
	Began   bool `json:"began,omitempty"`
	// Lost says that the installer no longer knows the system it is to
	// replace, Replaced that a new one is in its place already: no install
	// with the decision gets further.
	Lost     bool `json:"lost,omitempty"`
	Replaced bool `json:"replaced,omitempty"`
	// KeptRoot is where the installer moved the old system's files.
	KeptRoot string `json:"keptRoot,omitempty"`
	// BackSince is when boot-back first looked at a server that was shut
	// down and not reset, Quiet how long nothing has answered there, and Gone
	// that its SSH server was seen to be gone: what shows its key again was
	// started since.
	BackSince *metav1.Time `json:"backSince,omitempty"`
	Quiet     *stretch     `json:"quiet,omitempty"`
	Gone      bool         `json:"gone,omitempty"`
}

// readInstallRecord reads a checkpoint; "" is an empty one.
func readInstallRecord(raw string) (*installRecord, error) {
	rec := &installRecord{}
	if raw == "" {
		return rec, nil
	}
	if err := json.Unmarshal([]byte(raw), rec); err != nil {
		return nil, fmt.Errorf("the operation's checkpoint cannot be read: %w", err)
	}
	return rec, nil
}

func (rec *installRecord) String() string {
	raw, _ := json.Marshal(rec) // plain data, which always encodes
	return string(raw)
}

// cleanup says what is left to undo, from the record: nothing without a
// hold of this operation, or once the new system answered; the hold alone
// while no arm may have gone out; the arm and the hold while no reset may
// have; and the way back to the old system too, but only while nothing
// may have been written, by this install or an earlier one, or where that
// one wrote its system completely and this one shut it down (shutWritten).
// Once something may have been, the server stays in ump's rescue system and
// the host stays held: nothing boots half-written disks.
func (rec *installRecord) cleanup(held bool) []string {
	switch {
	case rec.verified():
		return nil
	case rec.mayHaveWritten():
		return []string{v1alpha1.StepLeaveRescue}
	}
	steps := rec.rescueRecord.cleanup()
	if rec.keeps() {
		steps = rec.keepCleanup()
	}
	if rec.Earlier && !rec.shutWritten() {
		steps = slices.DeleteFunc(steps, func(step string) bool { return step == v1alpha1.StepBootBack })
	}
	if held {
		steps = append(steps, v1alpha1.StepRestoreHold)
	}
	return steps
}

// mayHaveWritten says whether the record says that the disks may have been
// written by this install. One that goes on where an earlier one failed has
// that one's checkpoint, and wrote nothing before it came to its installer.
func (rec *installRecord) mayHaveWritten() bool {
	return !rec.Unwritten && rec.Rescue != nil && rec.Rescue.MayHaveWritten() && (!rec.Resumed || rec.Began)
}

// shutWritten says whether this install shut down a system that an earlier
// one wrote completely (Prev), or may have, and did not see the server in the
// rescue system since: no reset went out, or nothing says that it did.
// Nothing on the disks is half-written then, and only a start brings the
// server back: startAgain and bootBack have its way back, also once that one
// left the rescue system that somebody else started (BackSince).
func (rec *installRecord) shutWritten() bool {
	return rec.Prev != nil && rec.ShutAt != nil && (rec.ResetAt == nil || rec.BackSince != nil || !rec.sawRescue())
}

// verified says whether the new system answered: ump's checkpoint is at its
// end with the system its verify found.
func (rec *installRecord) verified() bool {
	return !rec.Unwritten && rec.Rescue != nil && rec.Rescue.Step == install.StepDone && rec.Rescue.System != nil
}

// oldSystemGone says whether an install took the system away that the server
// ran before: the new one answered, or the disks may have been written and
// nothing says that the old one runs again. It does where verify found it,
// started from a disk that was left alone, and where the server was started
// from its disks before the installer was done, which may not have run at all:
// what runs from them then is the old system (leftRuns).
func oldSystemGone(op *v1alpha1.OperationStatus) bool {
	rec, err := readInstallRecord(op.Checkpoint)
	if err != nil {
		return false
	}
	return rec.verified() || rec.mayHaveWritten() && !rec.oldSystemRuns()
}

// oldSystemRuns says whether the system that the server ran before was seen
// there again, although the disks may have been written.
func (rec *installRecord) oldSystemRuns() bool {
	return rec.OldSystem || rec.Left == leftRuns && !rec.installerDone()
}

// oldSystemStays says whether the record proves that the server runs what it
// ran before this install, or has it on its disks as it was: nothing was
// written, or that system runs again. A record that the database lost changes
// of proves nothing.
func (rec *installRecord) oldSystemStays() bool {
	return rec.Rescue != nil && !rec.rescueRecord.Lost.ends() && (!rec.mayHaveWritten() || rec.oldSystemRuns())
}

// imageMayRun says whether ump's rescue system may run on the server: this
// install jumped into it, or may have. leave-rescue moves ump's checkpoint
// to its end; where it was before is kept (LeftFrom).
func (rec *installRecord) imageMayRun() bool {
	cp := rec.Rescue
	if cp == nil {
		return false
	}
	step, started := cp.Step, cp.Started
	if step == install.StepDone && rec.LeftFrom != "" {
		step, started = rec.LeftFrom, rec.LeftStarted
	}
	switch step {
	case "", install.StepEnterProviderRescue, install.StepInRescue:
		return false
	case install.StepLoadImage:
		return started
	}
	return true
}

// trip is the way through the rescue system of a step with this record.
func (rec *installRecord) trip(s *stepRun) *rescueTrip {
	t := &rescueTrip{
		s: s, rec: &rec.rescueRecord, checkpoint: rec.String,
		image: func() bool { return rec.imageMayRun() || rec.jumped() },
		signer: func(ctx context.Context) (ssh.Signer, error) {
			signer, _, err := rec.key(ctx, s)
			return signer, err
		},
	}
	if rec.keeps() {
		t.keep = &keptDisks{knows: rec.knows, port: rec.Port, wrote: rec.mayHaveWritten}
	}
	return t
}

// keep takes ump's checkpoint into the record, with the facts of the new
// system cut to its image's version: nothing reads the rest, and a profile
// may put anything there.
func (rec *installRecord) keep(cp install.Checkpoint, now time.Time) {
	if !rec.sawRescue() && cp.HostKeys.Rescue != "" {
		// ump asks a system what it runs from before it keeps its key
		rec.Asked, rec.Answered, rec.Own = true, ptrTime(now), nil
	}
	if rec.keeps() && cp.Recorded != nil {
		if folder := asideFolder(cp.Recorded.Facts["aside"]); folder != "" {
			rec.KeptRoot = cutRunes(folder, 256)
		}
	}
	cut := func(facts map[string]string) map[string]string {
		if v, ok := facts["image_version"]; ok {
			return map[string]string{"image_version": v}
		}
		return nil
	}
	if cp.System != nil {
		sys := *cp.System
		sys.Facts = cut(sys.Facts)
		cp.System = &sys
	}
	if cp.Recorded != nil {
		r := *cp.Recorded
		r.Facts = cut(r.Facts)
		cp.Recorded = &r
	}
	rec.Rescue = &cp
}

// key reads the account's key again, and refuses another than check read.
func (rec *installRecord) key(ctx context.Context, s *stepRun) (ssh.Signer, sshkey.Public, error) {
	signer, info, err := sshkey.Load(ctx, s.r.APIReader, s.account)
	switch {
	case err != nil:
		return nil, sshkey.Public{}, err
	case info.Public.SHA256 != rec.Key:
		return nil, sshkey.Public{}, errKeyChanged
	}
	return signer, info.Public, nil
}

// endMessage is the whole message of a step that ended its operation, in
// place of the stepper's "<step> of <action> failed: …".
type endMessage struct {
	text string
	err  error
}

func (e *endMessage) Error() string { return e.text }
func (e *endMessage) Unwrap() error { return e.err }

// holdGone is why an install does not go on once its hold was removed, or the
// claim of the machine that asked for it ended (installStands).
type holdGone struct{ text string }

func (e *holdGone) Error() string { return e.text }

func errHoldGone(h *v1alpha1.MeshiHost) error {
	return &holdGone{text: fmt.Sprintf("the hold on %s was removed during the install", v1alpha1.Title(h))}
}

// holdsFor says whether the host is held for this operation's install.
func holdsFor(h *v1alpha1.MeshiHost, id string) bool {
	hold := h.Spec.Hold
	return hold != nil && hold.Reason == v1alpha1.HoldInstall && hold.OperationID == cutBytes(id, v1alpha1.MaxHoldOperationID)
}

// heldHalfWritten says whether the hold that an install found on the host was that of
// an earlier one which may have left the disks half-written. status.written says so as
// well, unless the database lost that with its last changes (endLostInstall).
func heldHalfWritten(h *v1alpha1.MeshiHost, before *v1alpha1.HostHold) bool {
	was := h.DeepCopy()
	was.Spec.Hold = before
	return v1alpha1.HalfWritten(was)
}

// takeHold holds the host for the install: no cluster claims it, and
// meshi starts nothing on it by itself. A host a cluster claimed, that is
// archived, or that somebody left alone is refused, on the copy the write
// is locked to; a hold of an earlier install is replaced, and the record
// keeps it for the cleanup. An install that the machine of a cluster asked for
// is refused on every host but the one that it claimed, and its hold stands
// beside the claim.
func takeHold(ctx context.Context, s *stepRun) stepOutcome {
	h := s.host
	rec, err := readInstallRecord(s.checkpoint())
	if err != nil {
		return stepFailed(err)
	}
	if !holdsFor(h, s.id) {
		rec.PrevHold = h.Spec.Hold.DeepCopy()
	}
	if err := s.record(ctx, rec.String(), "holding the host for the install"); err != nil {
		return stepFailed(err)
	}
	now := s.r.now()
	op := s.op()
	hold := v1alpha1.HostHold{
		Reason:      v1alpha1.HoldInstall,
		OperationID: cutBytes(s.id, v1alpha1.MaxHoldOperationID),
		By:          cutBytes(op.RequestedBy, v1alpha1.MaxHoldBy),
		At:          ptrTime(now),
	}
	// Strict: a CRD older than meshi would drop spec.hold without a word.
	p := s.r.patcher()
	p.c = client.WithFieldValidation(p.c, client.FieldValidation(metav1.FieldValidationStrict))
	refused, taken := "", false
	err = changeHold(ctx, p, h, func(h *v1alpha1.MeshiHost) {
		refused, taken = "", !s.holds(h)
		switch c := h.Spec.ConsumerRef; {
		case taken:
		case isArchived(h):
			refused = fmt.Sprintf("%s was archived before the install began", v1alpha1.Title(h))
		case s.forMachine() && !v1alpha1.AskedByConsumer(h, op.RequestedBy):
			refused = v1alpha1.NotConsumerText(h, op.RequestedBy)
		case c != nil && !s.forMachine():
			refused = fmt.Sprintf("%s was claimed by %s %s before the install began", v1alpha1.Title(h), strings.ToLower(c.Kind), c.Name)
		case v1alpha1.LeftAlone(h):
			refused = v1alpha1.HeldRefusal(h, now)
		case holdsFor(h, s.id):
		default:
			h.Spec.Hold = hold.DeepCopy()
		}
	})
	switch {
	case unknownField(err):
		return stepFailed(fmt.Errorf("the MeshiHost CRD in the cluster (meshihosts.%s) is older than meshi and does not know spec.hold; "+
			"upgrade meshi's CRDs (docs/install.md), then try again", v1alpha1.GroupVersion.Group))
	case apierrors.IsInvalid(err) && s.forMachine():
		return stepFailed(fmt.Errorf("the MeshiHost CRD in the cluster (meshihosts.%s) takes no hold beside a claim: it may be older than meshi; "+
			"upgrade meshi's CRDs (docs/install.md), then try again: %w", v1alpha1.GroupVersion.Group, err))
	case err != nil:
		return stepFailed(fmt.Errorf("holding the host failed: %w", err))
	case taken:
		return stepFailed(errTaken)
	case refused != "":
		return stepFailed(errors.New(refused))
	}
	return stepNext(v1alpha1.StepCheck).with(rec.String(), "held for the install")
}

// holdTaken says whether hold went through: the host is held for this
// operation.
func holdTaken(_ context.Context, s *stepRun) (stepOutcome, checkVerdict) {
	if holdsFor(s.host, s.id) {
		return stepNext(v1alpha1.StepCheck).with(s.checkpoint(), "held for the install"), checkDone
	}
	return stepOutcome{}, checkNotDone
}

// installRun is a run of one of install's steps after check: the record,
// the account's key as check read it, the specification resolved again,
// and the decision about the disks the step gives ump.
type installRun struct {
	s      *stepRun
	rec    *installRecord
	trip   *rescueTrip
	signer ssh.Signer
	pub    sshkey.Public
	spec   *profile.Spec
	// decision and half are the decision about the disks and what an
	// earlier install with it wrote; nil where the step needs none.
	decision *umpdisks.Decision
	half     *umpdisks.Written
	// use is the decision as the host's MeshiHostDisks keeps it, for
	// run-installer with the way keep, which looks at the disks again where
	// an installer ran before.
	use *diskUse
	// config is the machine configuration of an install of Talos, until its
	// installer is done (takeConfig). It is never recorded or printed.
	config install.MachineConfig

	mu sync.Mutex
	// last is ump's last progress line, "<step>: <line>".
	last string
}

// beginInstall reads what a step after check needs: the record, the
// host held for this operation and, for a cluster's install, still claimed by
// the machine that asked for it, the account's key as check read it and,
// with spec, the profile resolved again as check resolved it, and the machine
// configuration of an install of Talos. A profile that cannot be read now has
// the step look again after storageLook. ok false: the step ends with out.
func beginInstall(ctx context.Context, s *stepRun, spec bool) (run *installRun, out stepOutcome, ok bool) {
	rec, err := readInstallRecord(s.checkpoint())
	if err != nil {
		return nil, stepFailed(err), false
	}
	if rec.Rescue == nil {
		return nil, stepFailed(errors.New("the operation's checkpoint does not say how far it went")), false
	}
	if rec.Stranger != "" {
		return nil, stepFailed(strangerThere(s.host, rec.Stranger)), false
	}
	if err := installStands(s.host, s.op()); err != nil {
		return nil, stepFailed(err), false
	}
	s.guard = func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount) error {
		return installStands(h, h.Status.LastOperation)
	}
	run = &installRun{s: s, rec: rec, trip: rec.trip(s)}
	if run.signer, run.pub, err = rec.key(ctx, s); err != nil {
		return nil, stepFailed(err), false
	}
	if !spec {
		return run, stepOutcome{}, true
	}
	resolved, hash, err := resolveInstall(ctx, s, run.pub.Line)
	switch {
	case unreadableProfile(err):
		return nil, stepAgain(storageLook).with(rec.String(), fmt.Sprintf("the profile cannot be read now (%s); meshi looks again in %s", oneLine(err.Error()), storageLook)), false
	case err != nil:
		return nil, stepFailed(err), false
	case hash != rec.Spec:
		return nil, stepFailed(fmt.Errorf("the profile %s changed during the installation; install again", profileRef(s.params()))), false
	}
	run.spec = resolved
	if out, ok := run.takeConfig(ctx); !ok {
		return nil, out, false
	}
	return run, stepOutcome{}, true
}

// profileRef names an install's profile: "published/ubuntu-24.04".
func profileRef(params map[string]string) string {
	return v1alpha1.ProfileSourceOf(params) + "/" + params[v1alpha1.ParamProfile]
}

// unreadableProfile says whether a profile could not be read for a reason
// that may pass: ump's storage does not answer.
func unreadableProfile(err error) bool {
	return errors.Is(err, osprofile.ErrStorage) || errors.Is(err, osprofile.ErrEntries)
}

// loadProfile reads the install's profile: a published one from ump's
// storage, or a MeshiOSProfile in the host's namespace.
func (r *HostReconciler) loadProfile(ctx context.Context, h *v1alpha1.MeshiHost, params map[string]string) (*profile.Profile, error) {
	name := params[v1alpha1.ParamProfile]
	if v1alpha1.ProfileSourceOf(params) == v1alpha1.ProfilePublished {
		f, err := r.Options.Profiles.Profile(ctx, name)
		if err != nil {
			return nil, err
		}
		return f.Profile, nil
	}
	var own v1alpha1.MeshiOSProfile
	key := types.NamespacedName{Namespace: h.Namespace, Name: name}
	if err := r.APIReader.Get(ctx, key, &own); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("the profile %s/%s is not there: namespace %s has no MeshiOSProfile %s", v1alpha1.ProfileOwn, name, h.Namespace, name)
		}
		return nil, fmt.Errorf("reading meshiosprofile %s: %w", key, err)
	}
	return osprofile.Parse(name, own.Spec.YAML)
}

// resolveInstall resolves the install's profile with the account's public
// key line for ump, and sets the hostname: the specification the
// installation gets, and its SHA256.
func resolveInstall(ctx context.Context, s *stepRun, pubLine string) (*profile.Spec, string, error) {
	params := s.params()
	p, err := s.r.loadProfile(ctx, s.host, params)
	if err != nil {
		return nil, "", err
	}
	spec, err := osprofile.Resolve(ctx, s.r.Options.Profiles, p, pubLine)
	if err != nil {
		return nil, "", err
	}
	// the resolved specification shares the cache's entries; its own
	// fields are its own
	out := *spec
	out.Hostname = params[v1alpha1.ParamHostname]
	raw, err := json.Marshal(&out)
	if err != nil {
		return nil, "", fmt.Errorf("the profile %s cannot be written down: %w", profileRef(params), err)
	}
	sum := sha256.Sum256(raw)
	return &out, hex.EncodeToString(sum[:]), nil
}

// note keeps ump's last progress line.
func (run *installRun) note(step install.Step, line string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.last = oneLine(string(step) + ": " + line)
}

// lastLine is ump's last progress line; "" for none.
func (run *installRun) lastLine() string {
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.last
}

// save records ump's checkpoint, before a side effect, with ump's last
// progress line; while a system that took the shutdown goes down, with what
// is waited for then, which ump's line does not say. Before the restart of a
// server that was in a rescue system, the line says why (says).
func (run *installRun) save(ctx context.Context, cp install.Checkpoint) error {
	run.rec.keep(cp, run.s.r.now())
	run.rec.noteReset(run.s.r.now())
	run.rec.noteShutdown(run.s.r.now())
	run.rec.noteJump(run.s.r.now(), run.s.step == v1alpha1.StepLoadImage)
	line := run.lastLine()
	if run.s.step == v1alpha1.StepEnterProviderRescue {
		line = run.rec.says(line)
	}
	if run.rec.ShutAt != nil && halted(run.rec.Rescue) {
		line = fmt.Sprintf("the server shuts down: it is reset once it has answered nothing for %s", installWaits.Quiet)
	}
	return run.s.recordWith(ctx, run.rec.String(), line, run.rec.takesOut(run.s))
}

// installation is what ump's library gets for a step: the account's
// provider through meshi's wrapper, the server, the specification, the
// decision about the disks, the machine configuration of Talos, the ID that its
// node gets where a cluster's machine asked for it, ump's storage and rescue
// image, the account's key, and the record callback.
func (run *installRun) installation(ctx context.Context, p *rescueProvider) *install.Installation {
	s := run.s
	in := &install.Installation{
		Provider: p.forInstall(), Machine: ispclient.Machine(s.host), Spec: run.spec,
		Disks: run.decision, Half: run.half,
		MachineConfig: run.config, NetworkFromConfig: s.params()[v1alpha1.ParamNetworkFromConfig] == "true",
		Storage: s.r.Options.Profiles.URL(), RescueVersion: s.r.Options.RescueVersion,
		Signers:            []ssh.Signer{run.signer},
		Keys:               []provider.PublicKey{{Name: keyName(s.account, run.pub.MD5), Data: run.pub.Line}},
		RequireProvedImage: true, DetachedOnly: true,
		Progress: run.note,
		Record:   func(ctx context.Context, cp install.Checkpoint) error { return run.save(ctx, cp) },
		Dial:     s.r.Options.Dial, RunningPort: run.trip.runningPort(), Waits: installWaits,
	}
	if s.forMachine() {
		in.ProviderID = v1alpha1.ProviderID(s.account.Spec.Type, s.host.Spec.ServerID)
	}
	if rec := run.rec; rec.keeps() {
		in.RunningUser, in.RunningHostKey = v1alpha1.LoginUser(s.host, s.account), rec.checkRunning
		if rec.Prev != nil {
			in.RunningUser, in.RunningPort = rec.Prev.Admin, 22
		}
	}
	if v1alpha1.TrustsFirstHostKey(s.account) && !p.ReportsRescueHostKeys(in.Machine) {
		in.RescueHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) error { return run.trip.notDisks(ctx, key) }
	}
	return in
}

// checkInstall refuses what cannot work, as the API does before the
// request, and reads what the later steps need: the account's key, the
// profile resolved, the decision about the disks, the machine configuration of
// Talos, the server's power, what the provider says stands in the way, and
// whether ump's storage has an installer that compares the disks once more
// before it writes. On a server that looks empty and that nobody decided about,
// it writes the decision that the install may write only while the server is
// blank; that of the account's rule for new servers becomes the cluster's machine's
// own, where one asked for the install (ownRule). Nothing is changed at the ISP or on
// the server.
func checkInstall(ctx context.Context, s *stepRun) stepOutcome {
	h, acct, params := s.host, s.account, s.params()
	if err := installStands(h, s.op()); err != nil {
		return stepFailed(err)
	}
	if v1alpha1.ComputePhase(h) == v1alpha1.HostMissing {
		return stepFailed(fmt.Errorf("account %s does not list server %s", acct.Name, h.Spec.ServerID))
	}
	if problem := v1alpha1.InstallProblem(h, acct); problem != "" {
		return stepFailed(errors.New(problem))
	}
	rec, err := readInstallRecord(s.checkpoint())
	if err != nil {
		return stepFailed(err)
	}
	signer, info, err := sshkey.Load(ctx, s.r.APIReader, acct)
	if err != nil {
		return stepFailed(err)
	}
	rec.Key = info.Public.SHA256
	storageDown := func(err error) stepOutcome {
		if rec.Tries++; rec.Tries >= storageTries {
			return stepFailed(fmt.Errorf("ump's storage could not be read %d times: %w", rec.Tries, err))
		}
		return stepAgain(storageLook).with(rec.String(), fmt.Sprintf("ump's storage cannot be read now (%s); meshi looks again in %s", oneLine(err.Error()), storageLook))
	}
	spec, hash, err := resolveInstall(ctx, s, info.Public.Line)
	switch {
	case unreadableProfile(err):
		return storageDown(err)
	case err != nil:
		return stepFailed(err)
	}
	rec.Spec = hash
	if s.forMachine() && profile.Family(spec.OS) != "talos" {
		return stepFailed(fmt.Errorf("the profile %s installs %s, and meshi installs nothing but Talos for a cluster", profileRef(params), spec.OS))
	}
	if err := s.r.checkArch(ctx, h, params); err != nil {
		return stepFailed(err)
	}
	use, err := s.r.decisionForInstall(ctx, s)
	if err != nil {
		return stepFailed(err)
	}
	rec.Decision, rec.Made, rec.Half, rec.Way = use.decision.Hash(), use.made, use.half != nil, use.decision.Way
	rec.Earlier = use.earlier || use.half != nil || heldHalfWritten(h, rec.PrevHold)
	rec.Rule = hostdisks.ByRule(h, use.kept)
	loss := hostdisks.LossOf(use.decision)
	rec.LostCount, rec.LostUsed = loss.Count, loss.Used
	if rec.keeps() {
		rec.Kept, rec.Admin = keptBy(use.decision), spec.Admin()
		rec.knowServer(h, use.left)
	}
	config, out, ok := rec.configForCheck(ctx, s, spec)
	if !ok {
		return out
	}

	run := &installRun{s: s, rec: rec, trip: rec.trip(s), signer: signer, pub: info.Public, spec: spec, decision: use.decision, half: use.half, config: config}
	p, err := run.trip.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	in := run.installation(ctx, p)
	cp, err := install.Start(in)
	switch {
	case err != nil && config != nil:
		return stepFailed(&loginError{err: err, msg: oneLine(machineconfig.Words(err))})
	case err != nil:
		return stepFailed(quoting(err))
	}
	progress := "the server waits in the rescue system: looking at its disks there next"
	var there *waitingLook
	if h.Status.Waiting != nil {
		out, ok := stepOutcome{}, true
		switch {
		case !rec.keeps():
			there, out, ok = run.lookThere(ctx, cp)
		case v1alpha1.StillInRescue(h) || rec.Stranger != "" || rec.Ended != "":
			there, out, ok = run.lookThereToKeep(ctx, p, cp)
		}
		if !ok {
			return out
		}
	}
	if !rec.startsThere() {
		out, ok := stepOutcome{}, false
		if progress, out, ok = run.askProvider(ctx, p, in, cp, there); !ok {
			return out
		}
		if rec.Rule && !v1alpha1.StillInRescue(s.host) {
			// (this look did not find it there, whatever the host said before)
			return stepFailed(errors.New(v1alpha1.RuleElsewhereText(s.host)))
		}
	}
	if err := in.CheckStorage(ctx); err != nil {
		switch {
		case errors.Is(err, install.ErrNotInStorage):
			// (no newer installer is a help)
			return stepFailed(quoting(err))
		case errors.Is(err, install.ErrNotCovered):
			// ump says it in the same words, and what to publish
			why := strings.TrimPrefix(oneLine(err.Error()), "the installer in the storage is too old for this: ")
			return stepFailed(fmt.Errorf("the installer in ump's storage is too old for this: %w", &loginError{err: err, msg: why}))
		case errors.Is(err, install.ErrStorage):
			return storageDown(err)
		}
		return stepFailed(quoting(err))
	}
	rec.Tries = 0
	switch {
	case use.made:
		if err := s.r.writeMadeDecision(ctx, s, use); err != nil {
			return stepFailed(err)
		}
	case s.forMachine() && v1alpha1.DecidedByRule(use.kept):
		if err := s.r.ownRule(ctx, s, use); err != nil {
			return stepFailed(err)
		}
	}
	return stepNext(v1alpha1.StepLook).with(rec.String(), progress)
}

// askProvider begins the way through the provider's rescue system: it reads
// the server's power and what the provider says stands in the way, and whether
// a server that was left in the rescue system is there still. there is the look
// that said so already; nil for none. progress says what was found; ok false:
// check ends with out.
func (run *installRun) askProvider(ctx context.Context, p *rescueProvider, in *install.Installation, cp install.Checkpoint, there *waitingLook) (progress string, out stepOutcome, ok bool) {
	s, rec := run.s, run.rec
	state, err := p.PowerState(ctx, in.Machine)
	if err != nil {
		return "", stepFailed(run.trip.failed(fmt.Errorf("reading the power of server %s failed: %w", in.Machine.ID, err))), false
	}
	rec.Power, rec.Rescue, rec.ResetAt, rec.Back = v1alpha1.PowerState(state), &cp, nil, nil
	if there == nil && s.host.Status.Waiting != nil {
		there = s.r.lookWaiting(ctx, s.host, s.account)
		there.close()
	}
	if waited, note := s.r.waitedBy(s.host, there, rec.Power); note != nil {
		rec.Waited = waited
		if err := s.recordWith(ctx, rec.String(), "", note); err != nil {
			return "", stepFailed(err), false
		}
		if rec.keeps() {
			if problem := v1alpha1.WaitingKeepProblem(s.host, rec.Earlier); problem != "" {
				return "", stepFailed(errors.New(problem)), false
			}
			// it goes on with the system on the disks only, once that let it in
			rec.Waited = nil
			switch {
			case !there.stillThere():
			case !rec.Earlier && startsNow(s.host, s.r.now()):
				return "", stepAgain(installLook).with(rec.String(), stillStarts(s.host, "the rescue system still answers there")), false
			default:
				// (somebody asked for a restart, and nobody saw one)
				return "", stepFailed(rec.unknownThere(s.host)), false
			}
		}
	}
	progress = fmt.Sprintf("the power is %s; looking at the disks before the restart next", state)
	warnings, err := install.Warnings(ctx, in)
	if err != nil {
		logf.FromContext(ctx).Info("the provider did not say what stands in the way of the install", "error", err.Error())
	}
	rec.Warnings = nil
	for _, w := range warnings {
		if len(rec.Warnings) < maxWarnings {
			rec.Warnings = append(rec.Warnings, truncate(oneLine(w), 256))
		}
	}
	if len(rec.Warnings) > 0 {
		progress = "warning: " + strings.Join(rec.Warnings, "; ")
	}
	return rec.says(progress), stepOutcome{}, true
}

// checkArch refuses a profile whose architectures lack the server's: the
// one a login read, else the provider's. An unknown one passes, and so
// does a profile whose architectures nobody lists.
func (r *HostReconciler) checkArch(ctx context.Context, h *v1alpha1.MeshiHost, params map[string]string) error {
	arch := h.Status.Provider.Arch
	if hw := h.Status.Hardware; hw != nil && hw.Arch != "" {
		arch = hw.Arch
	}
	if arch == "" {
		return nil
	}
	var archs []string
	if v1alpha1.ProfileSourceOf(params) == v1alpha1.ProfilePublished {
		if e, ok := r.Options.Profiles.Catalogue(ctx).Lookup(params[v1alpha1.ParamProfile]); ok {
			archs = e.Archs
		}
	} else if p, err := r.loadProfile(ctx, h, params); err == nil {
		archs = osprofile.Summarize(ctx, r.Options.Profiles, p).Archs
	}
	if len(archs) > 0 && !slices.Contains(archs, arch) {
		return fmt.Errorf("the profile %s is for %s, and %s is %s", profileRef(params), strings.Join(archs, ", "), v1alpha1.Title(h), arch)
	}
	return nil
}

// umpStep is a step that calls ump's step function of the same name.
func umpStep(step string, call func(context.Context, *install.Installation, *install.Checkpoint) error) func(context.Context, *stepRun) stepOutcome {
	return func(ctx context.Context, s *stepRun) stepOutcome {
		run, out, ok := beginInstall(ctx, s, true)
		if !ok {
			return out
		}
		if out, ok := run.resumed(step); ok {
			return out
		}
		if step == v1alpha1.StepEnterProviderRescue {
			if out, ends := run.beforeArm(ctx); ends {
				return out
			}
		}
		if step == v1alpha1.StepEnterProviderRescue || step == v1alpha1.StepWaitImage {
			if err := run.withDecision(ctx); err != nil {
				return stepFailed(err)
			}
		}
		return run.call(ctx, step, call)
	}
}

// withDecision gives the run the decision about the disks, as it is now:
// ump's steps up to its installer take none other.
func (run *installRun) withDecision(ctx context.Context) error {
	use, err := run.s.r.installDecision(ctx, run.s, run.rec)
	if err != nil {
		return err
	}
	run.decision, run.half = use.decision, use.half
	return nil
}

// call runs ump's step function for the step, and says how the step
// ended (after).
func (run *installRun) call(ctx context.Context, step string, call func(context.Context, *install.Installation, *install.Checkpoint) error) stepOutcome {
	p, err := run.trip.provider(ctx)
	if err != nil {
		return stepFailed(err)
	}
	in := run.installation(ctx, p)
	before := run.rec.Rescue.Step
	entering, reset := step == v1alpha1.StepEnterProviderRescue, run.rec.ResetAt != nil
	if entering && reset {
		in.Waits.Poll *= 2 // (as rescueTrip.enter)
	}
	if run.rec.WaitSince == nil && (step == v1alpha1.StepWaitImage || step == v1alpha1.StepVerify || entering && run.rec.keeps()) {
		run.rec.WaitSince = ptrTime(run.s.r.now())
	}
	if step == v1alpha1.StepVerify && run.rec.isTalos() {
		in.Waits.System = run.rec.talosLook(run.s.r.now())
	}
	var keeper *lookKeeper
	if run.use != nil {
		keeper = &lookKeeper{run: run, use: run.use}
		keeper.into(ctx, in)
	}
	if step == v1alpha1.StepLoadImage {
		in.Dial = run.trip.dial
	}
	var guard *diskGuard
	if step == v1alpha1.StepLoadImage && run.rec.keeps() && run.rec.startsThere() {
		guard = run.holdDisks(in)
	}
	cp := *run.rec.Rescue
	err = call(ctx, in, &cp)
	if step == v1alpha1.StepVerify && errors.Is(err, install.ErrUnconfirmed) && run.waitOver(step) {
		// a worker of Talos that waits for its cluster is no failure
		err = install.AcceptUnconfirmed(ctx, in, &cp)
	}
	if guard != nil && guard.ended != nil {
		cp = *run.rec.Rescue // (nothing went out)
	}
	run.rec.keep(cp, run.s.r.now())
	run.rec.noteReset(run.s.r.now())
	run.rec.noteShutdown(run.s.r.now())
	run.rec.noteJump(run.s.r.now(), notLoaded(err))
	if step == v1alpha1.StepLoadImage && err != nil && run.rec.Answered != nil && !run.trip.showedNoKey(err) {
		run.trip.answered(ctx, nil)
	}
	if entering {
		run.trip.recordKeys(ctx, run.pub)
		if err != nil {
			run.keepDown(ctx)
		}
		if err != nil && reset {
			if out, own := run.trip.ownRuns(ctx, err); own {
				return out
			}
		}
	}
	out := run.after(ctx, step, before, err)
	if guard != nil && errors.As(guard.ended, new(*endMessage)) {
		out = stepFailed(guard.ended)
	}
	if keeper != nil {
		out = run.withNews(ctx, out, keeper.news)
	}
	return out
}

// withNews has a step's end say what a look at the disks found: in the
// write of its end, or before it, where the step ends the operation.
func (run *installRun) withNews(ctx context.Context, out stepOutcome, news *diskNews) stepOutcome {
	r := run.s.r
	switch {
	case news == nil:
	case out.err != nil:
		r.noteNews(ctx, run.s, news)
	default:
		now := r.now()
		out.mutate = func(h *v1alpha1.MeshiHost) { news.apply(h, now) }
	}
	return out
}

// resumed goes on with the step ump's checkpoint is at, where that is
// another than the step under way: ump recorded the end of its step, and
// meshi stopped before it recorded the next one. Calling ump's step again
// would be refused, as its checkpoint has moved on. ok is false while the
// checkpoint is where the step expects it.
func (run *installRun) resumed(step string) (stepOutcome, bool) {
	at := run.rec.Rescue.Step
	next := umpToStep[at]
	if step == v1alpha1.StepCheckDisks && at == install.StepRunInstaller {
		next = v1alpha1.StepTakeDecision
	}
	if next == "" || next == step {
		return stepOutcome{}, false
	}
	run.rec.WaitSince, run.rec.Drops = nil, 0
	return stepNext(next).with(run.rec.String(), nonEmpty(run.lastLine(), step+" is done")), true
}

// umpToStep is install's step for each of ump's steps; ump's run-installer
// follows check-disks only after take-decision.
var umpToStep = map[install.Step]string{
	install.StepEnterProviderRescue: v1alpha1.StepEnterProviderRescue,
	install.StepLoadImage:           v1alpha1.StepLoadImage,
	install.StepWaitImage:           v1alpha1.StepWaitImage,
	install.StepCheckDisks:          v1alpha1.StepCheckDisks,
	install.StepRunInstaller:        v1alpha1.StepRunInstaller,
	install.StepBootFromDisks:       v1alpha1.StepBootFromDisks,
	install.StepReboot:              v1alpha1.StepReboot,
	install.StepVerify:              v1alpha1.StepVerify,
	install.StepDone:                v1alpha1.StepLookAfter,
}

// after says how a call of ump's step ended: on to the step ump's
// checkpoint is at now (back, at most maxBacks times); a look again while
// the server needs time, within the step's window; a failure.
func (run *installRun) after(ctx context.Context, step string, before install.Step, err error) stepOutcome {
	rec, s := run.rec, run.s
	cp := rec.Rescue
	moved := cp.Step != before
	next := umpToStep[cp.Step]
	if step == v1alpha1.StepCheckDisks && cp.Step == install.StepRunInstaller {
		next = v1alpha1.StepTakeDecision
	}
	again := func(after time.Duration, why string) stepOutcome {
		if step == v1alpha1.StepEnterProviderRescue {
			why = rec.says(why)
		}
		return stepAgain(after).with(rec.String(), oneLine(why))
	}
	var changed *install.DisksChanged
	switch {
	case err != nil && errors.Is(err, errGaveUp):
		return stepFailed(err)
	case err != nil && run.use != nil && errors.As(err, &changed):
		return stepFailed(run.keptDiffer(ctx, changed, run.use))
	case err != nil && step == v1alpha1.StepEnterProviderRescue && rec.keeps() && errors.Is(err, install.ErrRefused):
		return stepFailed(notShut(s.host, err))
	case err != nil && errors.Is(err, install.ErrOldSystem):
		// the installer is done, and nothing is half-written: the end's
		// message says so, from the record
		rec.OldSystem = true
		if rerr := s.record(ctx, rec.String(), ""); rerr != nil {
			logf.FromContext(ctx).Info("recording that the old system started failed", "error", rerr.Error())
		}
		return stepFailed(&endMessage{text: run.oldSystem(ctx), err: err})
	case err != nil && moved && errors.Is(err, install.ErrWaited) && next != "":
		// the jump or the reboot did not take: ump goes back
		if rec.Backs++; rec.Backs > maxBacks {
			return stepFailed(run.failed(step, err))
		}
		rec.WaitSince, rec.Drops = nil, 0
		return stepNext(next).with(rec.String(), oneLine(err.Error()))
	case step == v1alpha1.StepLoadImage && errors.Is(err, install.ErrOwnSystem):
		// the system that a meshi before this one took for the rescue system;
		// a look brings what it says of itself
		_, _ = run.trip.look(ctx)
		return stepFailed(run.trip.recordOwn(ctx, err))
	case err != nil && (waited(err) || errors.Is(err, install.ErrStillRunning)):
		if run.waitOver(step) {
			if step == v1alpha1.StepEnterProviderRescue && rec.keeps() && rec.ResetAt == nil {
				return stepFailed(notShut(s.host, err))
			}
			return stepFailed(run.failed(step, err))
		}
		if step == v1alpha1.StepRunInstaller {
			return again(installerLook, nonEmpty(run.lastLine(), "the installer runs"))
		}
		if step == v1alpha1.StepVerify && rec.isTalos() {
			return again(installLook, rec.talosWaits())
		}
		return again(installLook, "waiting for the server: "+lastSeen(err).Error())
	case err != nil && (errors.Is(err, install.ErrConnectionLost) || step == v1alpha1.StepLoadImage && errors.Is(err, install.ErrNoAnswer)):
		if rec.Drops++; rec.Drops > maxDrops {
			return stepFailed(run.failed(step, err))
		}
		if !errors.Is(err, install.ErrConnectionLost) {
			return again(installLook, "the rescue system did not say what it runs from; meshi asks again")
		}
		return again(installLook, "the connection to the server ended; meshi looks again")
	case err != nil:
		return stepFailed(run.failed(step, err))
	case !moved || next == "":
		return stepFailed(fmt.Errorf("ump's step %s ended at step %s", before, cp.Step))
	}
	rec.WaitSince, rec.Drops = nil, 0
	return stepNext(next).with(rec.String(), nonEmpty(run.lastLine(), s.step+" is done"))
}

// waitOver says whether the step waited for the server as long as it may:
// enter-provider-rescue from the reset on, and with a shutdown before it from
// its first run while there is none; wait-image and verify from their first
// run; run-installer follows the installer until the operation's deadline.
func (run *installRun) waitOver(step string) bool {
	now := run.s.r.now()
	switch step {
	case v1alpha1.StepEnterProviderRescue:
		if run.rec.ResetAt == nil && run.rec.keeps() {
			return passed(run.rec.WaitSince, keepWindow, now)
		}
		return run.rec.ResetAt != nil && passed(run.rec.ResetAt, waitWindow, now)
	case v1alpha1.StepWaitImage, v1alpha1.StepVerify:
		return passed(run.rec.WaitSince, waitWindow, now)
	case v1alpha1.StepRunInstaller:
		return false
	}
	return true
}

// failed puts ump's errors that a person acts on in meshi's words; the
// rest keep ump's message, on one line. That a machine configuration may be
// left in the rescue system stays at the end.
func (run *installRun) failed(step string, err error) error {
	err, left := cutConfigLeft(err)
	return withConfigLeft(run.words(step, err), left)
}

// words is failed for an error without configLeft.
func (run *installRun) words(step string, err error) error {
	s, version := run.s, run.s.r.Options.RescueVersion
	var gone *holdGone
	switch {
	case errors.As(err, &gone):
		return gone
	case step == v1alpha1.StepVerify && run.rec.isTalos() && run.rec.Rescue.Step == install.StepVerify:
		return talosUnseen(err, run.rec.talosLook(s.r.now()))
	case step == v1alpha1.StepEnterProviderRescue && waited(err):
		return run.trip.failed(err)
	case step == v1alpha1.StepWaitImage && errors.Is(err, install.ErrNoHostKey):
		return fmt.Errorf("the storage's entry script does not prove its rescue system: publish ump's scripts of v0.11 or newer: %w", quoting(err))
	case errors.Is(err, install.ErrLookAtServer) && !errors.Is(err, install.ErrWaited):
		return fmt.Errorf("%w; look at the server, then install again", quoting(err))
	case s.account.Spec.Type == v1alpha1.ProviderHetznerCloud && isForbidden(err):
		return errReadToken
	case run.rec.keeps() && !run.rec.Earlier && !run.rec.mayHaveWritten() && umpPlanned.MatchString(oneLine(err.Error())):
		// ump says that the server stays in its rescue system here as well
		msg := umpPlanned.ReplaceAllString(oneLine(err.Error()), "")
		if errors.Is(err, install.ErrFetch) && len(run.rec.Warnings) > 0 {
			msg += "; the provider said before: " + strings.Join(run.rec.Warnings, "; ")
		}
		return &loginError{err: err, msg: msg + "; nothing was written: " + unwrittenEnd(s.host, run.rec)}
	case errors.Is(err, install.ErrFetch) && len(run.rec.Warnings) > 0:
		return fmt.Errorf("%w; the provider said before: %s", quoting(err), strings.Join(run.rec.Warnings, "; "))
	case step == v1alpha1.StepRunInstaller && errors.Is(err, install.ErrNotCovered) && !wrongConfig(err):
		return fmt.Errorf("%w; meshi loads the rescue image of --ump-rescue-version (%s)", quoting(err), version)
	case step == v1alpha1.StepWaitImage && !errors.Is(err, install.ErrWaited) && !wrongConfig(err):
		return fmt.Errorf("%w (--ump-rescue-version %s)", quoting(err), version)
	case step == v1alpha1.StepRunInstaller && run.rec.mayHaveWritten() && run.rec.keeps():
		return run.keepFailed(err)
	case step == v1alpha1.StepRunInstaller && run.rec.mayHaveWritten():
		return &endMessage{text: "Writing had begun: " + writeFailure(err) + ". The old system is gone. It waits in the rescue system", err: err}
	case step == v1alpha1.StepRunInstaller && errors.Is(err, install.ErrRefused):
		// ump says that the server stays in its rescue system; the cleanup
		// takes it back, as nothing was written
		msg := strings.TrimSuffix(oneLine(err.Error()), umpStays)
		return &loginError{err: err, msg: msg + "; nothing was written: " + unwrittenEnd(s.host, run.rec)}
	}
	return quoting(err)
}

// umpStays ends ump's message of an installer that ended: where the
// server is then, before meshi's cleanup.
const umpStays = "; the server stays in UMP's rescue system"

// umpPlanned ends ump's message of an installer that made no plan of what it
// would write.
var umpPlanned = regexp.MustCompile(`; planning wrote nothing to the disks of .+, which stays in UMP's rescue system$`)

// failure is ump's reason for an installer that failed after writing had
// begun: the installer's last line where ump's message has it.
var failure = regexp.MustCompile(`\(exit status \d+\): (.+?)(; the disks may be half-written|; the old system may be gone or moved aside, .+?)?; the server stays in UMP's rescue system$`)

// writeFailure is what failed while the installer wrote, in a few words.
func writeFailure(err error) string {
	msg := oneLine(err.Error())
	if m := failure.FindStringSubmatch(msg); m != nil {
		return strings.TrimSuffix(m[1], ".")
	}
	return strings.TrimSuffix(msg, ".")
}

// oldSystem is the message of an install whose server started the system
// it ran before: from which disk, where the look in the rescue system says.
func (run *installRun) oldSystem(ctx context.Context) string {
	from := ""
	if disk := run.s.r.oldSystemDisk(ctx, run.s.host); disk != "" {
		from = " from " + disk
	}
	return fmt.Sprintf("The new system is installed, but %s started the old one%s. Nothing is lost", v1alpha1.Title(run.s.host), from)
}

// loadImage loads ump's rescue image, one install at a time: a server
// fetches it for minutes, and a worker waits for that.
func loadImage(ctx context.Context, s *stepRun) stepOutcome {
	run, out, ok := beginInstall(ctx, s, true)
	if !ok {
		return out
	}
	if out, ok := run.resumed(v1alpha1.StepLoadImage); ok {
		return out
	}
	if err := run.withDecision(ctx); err != nil {
		return stepFailed(err)
	}
	slot := s.r.Options.loads
	if !slot.take(s.id) {
		return stepAgain(installLook).with(run.rec.String(), "another install loads ump's rescue image now; this one waits")
	}
	defer slot.give(s.id)
	if run.rec.startsThere() && !run.rec.jumped() {
		return run.loadThere(ctx)
	}
	return run.call(ctx, v1alpha1.StepLoadImage, install.LoadImage)
}

// loadSlot lets one install at a time load ump's rescue image.
type loadSlot struct {
	mu     sync.Mutex
	holder string
}

// take takes the slot for the operation id; false while another has it.
func (l *loadSlot) take(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder != "" && l.holder != id {
		return false
	}
	l.holder = id
	return true
}

// give gives the slot back.
func (l *loadSlot) give(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder == id {
		l.holder = ""
	}
}

// runInstaller starts ump's installer, detached, and follows it for a
// while each run. The host's status.installs gets the install's entry in
// the record before the start. Without the decision this install took
// (somebody removed it with kubectl), nothing is started.
func runInstaller(ctx context.Context, s *stepRun) stepOutcome {
	run, out, ok := beginInstall(ctx, s, true)
	if !ok {
		return out
	}
	if out, ok := run.resumed(v1alpha1.StepRunInstaller); ok {
		return out
	}
	if !run.rec.recordUnread() {
		use, err := s.r.takenDecision(ctx, s, run.rec)
		if err != nil {
			return stepFailed(err)
		}
		run.decision, run.half = use.decision, use.half
		if run.rec.keeps() {
			run.use = use
		}
	}
	if !hasInstall(s.host, s.id) {
		run.rec.Began = run.rec.keeps()
		if err := s.recordWith(ctx, run.rec.String(), "starting the installer", run.addInstall); err != nil {
			return stepFailed(err)
		}
	}
	return run.call(ctx, v1alpha1.StepRunInstaller, install.RunInstaller)
}

// recordUnread says whether the installer is done and its record of the new
// system alone is still to be read: that takes neither the decision about the
// disks nor a machine configuration.
func (rec *installRecord) recordUnread() bool {
	cp := rec.Rescue
	return cp.Step == install.StepRunInstaller && cp.Started && cp.Run != nil && cp.Run.RecordUnread
}

// hasInstall says whether the host's status.installs has the operation's
// entry.
func hasInstall(h *v1alpha1.MeshiHost, id string) bool {
	return slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool { return in.OperationID == cutBytes(id, 64) })
}

// addInstall adds the install's entry to the host's status.installs,
// Running (appendInstall).
func (run *installRun) addInstall(h *v1alpha1.MeshiHost) {
	s := run.s
	id := cutBytes(s.id, 64)
	if hasInstall(h, id) {
		return
	}
	params, op := s.params(), s.op()
	in := v1alpha1.HostInstall{
		OperationID:   id,
		Profile:       params[v1alpha1.ParamProfile],
		ProfileSource: v1alpha1.ProfileSourceOf(params),
		Hostname:      params[v1alpha1.ParamHostname],
		RescueVersion: cutBytes(run.rec.Rescue.ImageVersion, 64),
		Way:           run.rec.Way,
		Kept:          run.rec.Kept,
		Decision:      run.rec.Decision,
		By:            cutBytes(op.RequestedBy, 256),
		StartedAt:     ptrTime(s.r.now()),
		State:         v1alpha1.InstallRunning,
	}
	appendInstall(h, in)
}

// appendInstall adds an install to the host's. Beyond MaxInstalls the oldest
// go, but not the one whose system the server runs: any number of installs
// after it may leave that system there.
func appendInstall(h *v1alpha1.MeshiHost, in v1alpha1.HostInstall) {
	runs, more := v1alpha1.SystemInstall(h), len(h.Status.Installs)+1-v1alpha1.MaxInstalls
	installs := make([]v1alpha1.HostInstall, 0, len(h.Status.Installs)+1)
	for i := range h.Status.Installs {
		if old := &h.Status.Installs[i]; more > 0 && old != runs {
			more--
		} else {
			installs = append(installs, *old)
		}
	}
	h.Status.Installs = append(installs, in)
}

// leaveInstall disarms the provider's rescue system where this install's
// arm may still be there, and takes back that the disks are read-only on a
// server that waits on (releaseDisks); it neither resets nor switches the
// server.
func leaveInstall(ctx context.Context, s *stepRun) stepOutcome {
	rec, err := readInstallRecord(s.checkpoint())
	if err != nil {
		return stepFailed(err)
	}
	switch {
	case rec.Rescue != nil:
	case rec.Held:
		// it ended in check, which was to look again: nothing is armed
		if err := s.releaseDisks(ctx); err != nil {
			return stepFailed(err)
		}
		return stepDone(outcome{message: "the rescue system is not armed"})
	default:
		return stepFailed(errors.New("the operation's checkpoint does not say how far it went"))
	}
	// the next install that keeps the data goes on from there (goOn)
	if at := rec.Rescue.Step; rec.keeps() && rec.mayHaveWritten() && (at == install.StepRunInstaller || afterInstaller(at)) {
		if err := s.r.saveRun(ctx, s, rec); err != nil {
			return stepFailed(err)
		}
	}
	if rec.rescueRecord.Lost.ends() {
		if err := rec.holdLost(ctx, s); err != nil {
			return stepFailed(err)
		}
		if err := rec.knowDisks(ctx, s); err != nil {
			return stepFailed(err)
		}
		if err := rec.writeLost(ctx, s); err != nil {
			return stepFailed(err)
		}
		if err := rec.claimLost(ctx, s); err != nil {
			return stepFailed(err)
		}
		rec.Key = lostKey(ctx, s, rec.Key)
		return rec.trip(s).lostLeave(ctx, rec.Earlier)
	}
	if cp := rec.Rescue; cp.Step != install.StepDone {
		// recorded with ump's next record, which moves its checkpoint to
		// its end, where it says that anything may have been written and
		// that ump's rescue system may run
		wrote := rec.mayHaveWritten()
		rec.LeftFrom, rec.LeftStarted, rec.Unwritten = cp.Step, cp.Started, !wrote
	}
	t := rec.trip(s)
	if !rec.mayHaveWritten() {
		if out, ok := t.settled(ctx); !ok {
			return out
		}
	}
	if err := t.leave(ctx); err != nil {
		return stepFailed(err)
	}
	switch waits := rec.Waited != nil && !rec.mayHaveWritten(); {
	case rec.Held && waits && (rec.Left == leftWaits || !rec.touched()):
		if err := s.releaseDisks(ctx); err != nil {
			return stepFailed(err)
		}
	case waits:
	case (rec.keeps() || rec.isTalos() && rec.installerDone()) && !slices.Contains(rec.cleanup(true), v1alpha1.StepBootBack):
		// nothing looks at the server after this step
		rec.Left = rec.leftAs(ctx, t)
	}
	return stepDone(outcome{message: "the rescue system is not armed any more", mutate: t.noteTold}).with(rec.String(), "")
}

// bootBackInstall brings the server back to its old system, or switches it
// off again, as acquire-rescue does: only for a record that says that
// nothing was written, by this install or an earlier one, or that this one
// shut down what an earlier one wrote completely.
func bootBackInstall(ctx context.Context, s *stepRun) stepOutcome {
	rec, err := readInstallRecord(s.checkpoint())
	if err != nil {
		return stepFailed(err)
	}
	if rec.Rescue == nil {
		return stepFailed(errors.New("the operation's checkpoint does not say how far it went"))
	}
	if rec.rescueRecord.Lost.ends() {
		return rec.trip(s).lostBack(ctx)
	}
	if rec.mayHaveWritten() || rec.Earlier && !rec.shutWritten() {
		return stepFailed(errors.New("the disks may be half-written, and meshi starts no server from them"))
	}
	if rec.ShutAt != nil && rec.ResetAt == nil {
		return startAgain(ctx, s, rec)
	}
	return rec.trip(s).bootBack(ctx)
}

// restoreHold puts back the hold the host had before the install, or
// removes the install's, only while the host is held for this operation;
// and takes back what the install marked on the decision about the disks:
// usedBy and status.written of this operation, in place of which those of
// an earlier install come back. It runs only where this install wrote
// nothing: where the answer to the record of the installer's start was lost, the
// cleanup was chosen without that, and all of it stays.
func restoreHold(ctx context.Context, s *stepRun) stepOutcome {
	rec, err := readInstallRecord(s.checkpoint())
	if err != nil {
		return stepFailed(err)
	}
	if !rec.stayedThere() && (rec.rescueRecord.Lost.ends() || rec.mayHaveWritten()) {
		return stepDone(outcome{message: "the host stays held: the installer may have written to its disks"})
	}
	if err := s.r.untakeDecision(ctx, s, rec); err != nil {
		return stepFailed(err)
	}
	h := s.host
	err = changeHold(ctx, s.r.patcher(), h, func(h *v1alpha1.MeshiHost) {
		if holdsFor(h, s.id) {
			h.Spec.Hold = rec.PrevHold.DeepCopy()
		}
	})
	if err != nil {
		return stepFailed(fmt.Errorf("putting the hold back failed: %w", err))
	}
	if rec.PrevHold != nil {
		return stepDone(outcome{message: "the hold is as it was before"})
	}
	return stepDone(outcome{message: "the host is not held any more"})
}

// holdRestored says whether restore-hold went through: the host is not
// held for this operation, and nothing of it is marked on the decision.
func holdRestored(ctx context.Context, s *stepRun) (stepOutcome, checkVerdict) {
	if holdsFor(s.host, s.id) {
		return stepOutcome{}, checkNotDone
	}
	d, err := s.r.hostDisks(ctx, s.host)
	if err != nil {
		return stepOutcome{}, checkNotDone
	}
	if d != nil && (d.Spec.Decision != nil && d.Spec.Decision.UsedBy == s.id || d.Status.Written != nil && d.Status.Written.OperationID == s.id) {
		return stepOutcome{}, checkNotDone
	}
	return stepDone(outcome{message: "the hold is as it was before"}), checkDone
}

// installNote is what a failed install's message adds: where the disks may
// be half-written, by this install or an earlier one, the server stays in
// ump's rescue system and the host held. Nothing is half-written once the
// new system answered, or where the server started the old one again
// after the installer was done. Where the data was to be kept, the new
// system alone is half-written, or written completely where the installer
// was done: another install with that decision finds it in the old one's
// place, and does not replace it. One with a decision about it does; where
// that one ends before it writes, the server stays in the rescue system it
// was reset into. Either is said only while the server is there (inRescue):
// somebody may have started it from its disks. Talos is written completely as
// well once its installer was done. A server whose system was told to shut down
// may not run as before (keepNote, downNote). A warning about the old system
// comes with it once something may have been written.
func installNote(op *v1alpha1.OperationStatus) string {
	rec, err := readInstallRecord(op.Checkpoint)
	said := ""
	if op.Cleanup != nil {
		said = op.Cleanup.Message
	}
	note := rec.endNote(op.Action, err, said)
	if v1alpha1.ForMachine(op.RequestedBy) {
		note = goesOnText.Replace(note)
	}
	if err == nil && (rec.verified() || rec.mayHaveWritten()) {
		return joinNotes(note, rec.warning())
	}
	return note
}

// endNote is installNote without the warning, for an operation of this action; err
// says that the record could not be read, and said is the message so far.
func (rec *installRecord) endNote(action string, err error, said string) string {
	// an earlier install wrote its system completely, and this one nothing
	written := err == nil && rec.Prev != nil && !rec.mayHaveWritten()
	switch {
	case err != nil, rec.verified(), rec.OldSystem:
		return ""
	case rec.stayedThere() && rec.Earlier:
		return joinNotes(rec.lostNote(action), "the disks may be half-written since an earlier install: install again, or release")
	case rec.rescueRecord.Lost.ends():
		return rec.lostNote(action)
	case rec.Lost:
		return "the new system may be half-written: decide about its disks again, disk by disk, or release"
	case rec.Replaced:
		// the message says it
		return ""
	case rec.isTalos() && rec.installerDone():
		note := "the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release"
		if rec.inRescue() {
			note += "; the server stays in the rescue system: a reset starts the new system"
		}
		return note
	case rec.keeps() && (rec.installerDone() || rec.Half && written):
		note := "the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release"
		if rec.inRescue() {
			return note + "; the server stays in the rescue system: a reset starts the new system"
		}
		if more := rec.keepNote(); written && more != "" {
			note += "; " + more
		}
		return note
	case written && rec.inRescue():
		return "the server stays in the rescue system: install again, or release the host and reset it"
	case written:
		return rec.keepNote()
	case rec.keeps() && rec.mayHaveWritten():
		return "the new system may be half-written: install again, or release" + rec.leftNote()
	case rec.keeps() && rec.Half:
		return "the new system may be half-written: install again, or release" + rec.downNote()
	case rec.mayHaveWritten(), rec.Earlier:
		return "the disks may be half-written: install again, or release" + rec.downNote()
	case rec.Stranger != "":
		// the message says it
		return ""
	case rec.Waited != nil && rec.keeps() && rec.Left == leftRescue:
		return joinNotes(rec.waitedNote(), rec.asItWasNote(said))
	case rec.Waited != nil:
		return rec.waitedNote()
	}
	return rec.keepNote()
}

// endInstall completes the install's entry in status.installs, where it
// has one, as the operation ends: an install that ends before the
// installer ran has none. One whose new system answered is installed,
// also where its operation ended otherwise (a cancel or the deadline
// during look-after). A host whose data an install kept waits for a person
// from then on, as one that meshi acquired does; so does one with Talos, whose
// disk holds the keys of a cluster.
func endInstall(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
	rec, err := readInstallRecord(op.Checkpoint)
	lost := err == nil && !rec.verified() && rec.rescueRecord.Lost.ends()
	switch wrote := err == nil && (rec.verified() || rec.mayHaveWritten() || lost && !rec.stayedThere()); {
	case !wrote:
	case v1alpha1.ForMachine(op.RequestedBy):
		// (take-decision did so, unless the database lost that)
		gateDisks(h)
	case (rec.keeps() || rec.isTalos()) && h.Status.Disks != nil:
		// the data, and what Talos keeps, outlasts the decision, which goes
		// once the install went through, or with a release: somebody has to free
		// the disks before the server is for others (v1alpha1.DisksGated)
		h.Status.Disks.Gate = true
	}
	if err == nil && rec.verified() {
		sys := rec.newSystem(op.Params[v1alpha1.ParamProfile])
		msg := fmt.Sprintf("%s is installed as %s, but nobody could look at its disks afterwards: %s", sys.name, op.Params[v1alpha1.ParamHostname], op.Message)
		if rec.isTalos() {
			msg = rec.talosInstalled(sys.name, op.Params[v1alpha1.ParamHostname]) + ". " + op.Message
		}
		markInstalled(h, op.ID, op.RequestedBy, op.Params, sys, msg, now)
	}
	if lost {
		rec.endLostInstall(h, op, now)
	} else if err == nil {
		wrote := ""
		switch {
		case rec.OldSystem:
			rec.Left = leftRuns
		case rec.installerDone():
			wrote = "nobody saw the new system run: look at it"
		case rec.mayHaveWritten(), rec.Earlier:
			wrote = "its disks may be half-written"
		}
		rec.endWaited(h, op, rec.verified(), "installed "+op.Params[v1alpha1.ParamProfile]+" on it", wrote, rec.Key, now)
	}
	id := cutBytes(op.ID, 64)
	for i := range h.Status.Installs {
		in := &h.Status.Installs[i]
		if in.OperationID != id || in.State != v1alpha1.InstallRunning {
			continue
		}
		in.State = v1alpha1.InstallFailed
		if op.State == v1alpha1.OperationSucceeded {
			in.State = v1alpha1.InstallSucceeded
		}
		in.OldSystem = in.State == v1alpha1.InstallFailed && err == nil && rec.oldSystemStays()
		in.FinishedAt, in.Message = ptrTime(now), cutRunes(op.Message, 1024)
	}
}

// installAudit are the details the audit event of an install adds: the
// decision about the disks it wrote by, its way, and how many things it
// loses and how much they hold.
func installAudit(op *v1alpha1.OperationStatus) map[string]string {
	rec, err := readInstallRecord(op.Checkpoint)
	if err != nil || rec.Decision == "" {
		return nil
	}
	return map[string]string{
		"decision": rec.Decision, "way": rec.Way,
		"lost": fmt.Sprint(rec.LostCount), "lostUsed": fmt.Sprint(rec.LostUsed),
	}
}

// CheckRescueVersion checks a version of ump's rescue image
// (--ump-rescue-version): letters, digits, dots, hyphens and underscores,
// at most 64.
func CheckRescueVersion(v string) error {
	if !rescueVersion.MatchString(v) || v == "." || v == ".." {
		return fmt.Errorf("%q: letters, digits, dots, hyphens and underscores only, at most 64", truncate(v, 64))
	}
	return nil
}

// rescueVersion is the form of a version of ump's rescue image.
var rescueVersion = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// nonEmpty is s, or def where it is empty.
func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
