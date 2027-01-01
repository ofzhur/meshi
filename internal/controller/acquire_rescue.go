// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// This file holds acquire-rescue (docs/design.md, "Acquisition through the
// rescue system"): the acquisition of a host whose system does not let
// meshi in, or that runs none. A person asks for it, and meshi itself for a server
// that restarted and for a new one (returns.go, new_servers.go). The way
// into the rescue system and back is rescue.go's, and how the server stays
// there, where it is to, stay.go's.

// acquireRescueCode is acquire-rescue's code. arm-rescue, shut-down,
// enter-rescue and boot-back resume from their own records: what may have gone
// out to the provider is recorded before it does, and is not sent again unless
// the server shows that it did nothing.
var acquireRescueCode = actionCode{
	steps: map[string]stepCode{
		v1alpha1.StepCheck:       {resume: resumeRepeat, run: checkRescue},
		v1alpha1.StepArmRescue:   {resume: resumeOwn, run: armRescue},
		v1alpha1.StepShutDown:    {resume: resumeOwn, run: shutDown, limit: shutDownLimit},
		v1alpha1.StepEnterRescue: {resume: resumeOwn, run: enterRescue},
		v1alpha1.StepCollect:     {resume: resumeRepeat, run: collectInRescue},
		v1alpha1.StepLeaveRescue: {resume: resumeRepeat, run: leaveRescue},
		v1alpha1.StepStay:        {resume: resumeRepeat, run: stay},
		v1alpha1.StepBootBack:    {resume: resumeOwn, run: bootBack},
	},
	cleanupSteps: map[string]stepCode{
		v1alpha1.StepLeaveRescue: {
			resume: resumeRepeat, run: leaveRescue,
			leaves: "the rescue system may still be armed, and the server may still run it",
		},
		v1alpha1.StepBootBack: {
			resume: resumeOwn, run: bootBack,
			leaves: "the server may still run the rescue system, be off, or be on although it was off",
		},
	},
	cleanup: func(op *v1alpha1.OperationStatus) []string {
		cp, err := readRescueAcquisition(op.Checkpoint)
		if err != nil {
			// steps that cannot read it either say so
			return []string{v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack}
		}
		return cp.cleanup()
	},
	owes: startOwed,
	ends: &actionEnds{
		note: rescueNote(func(op *v1alpha1.OperationStatus) string {
			cp, err := readRescueAcquisition(op.Checkpoint)
			if err != nil {
				return ""
			}
			if cp.Lost.ends() {
				return cp.lostNote(op.Action)
			}
			if cp.owes() && cp.isOff() {
				return leftText(leftOff)
			}
			left := nonEmpty(cp.waitedNote(), leftText(cp.Left))
			if cp.owes() && !cp.wentBack() {
				left = startOwedText
			}
			if cp.Shut == nil || !cp.pressed() || op.Cleanup != nil && strings.Contains(op.Cleanup.Message, cp.Shut.Answer) {
				return left
			}
			return joinNotes(left, cp.Shut.notTaken())
		}),
		over: watchOver,
		record: func(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
			if cp, err := readRescueAcquisition(op.Checkpoint); err == nil {
				if cp.Lost.ends() {
					cp.endLostWaiting(h, op, cp.Key, false, now)
					return
				}
				if cp.owes() && cp.isOff() {
					notePower(h, provider.PowerOff) // (the note says so)
				}
				cp.endWaited(h, op, op.State == v1alpha1.OperationSucceeded, "started it from its disks", "", cp.Key, now)
			}
			returnEnded(h, op)
		},
		audit: func(op *v1alpha1.OperationStatus) map[string]string {
			details := map[string]string{v1alpha1.ParamThen: thenOf(op), v1alpha1.ParamHard: strconv.FormatBool(hardOf(op))}
			if cp, err := readRescueAcquisition(op.Checkpoint); err == nil && cp.Shut != nil && cp.ResetAt != nil {
				if clean := cp.Shut.ended(); clean != nil {
					details["clean"] = strconv.FormatBool(*clean)
				}
			}
			return details
		},
	},
}

// shutDownLimit leaves time for the login of a new server that meshi moves by itself
// (provesStill).
func shutDownLimit(op *v1alpha1.OperationStatus) time.Duration {
	if !v1alpha1.IsOwnMove(op.Action, op.RequestedBy) {
		return 0
	}
	info, _ := lookupAction(op.Action)
	step, _ := info.Step(op.Step)
	return step.Timeout() + proofLimit
}

// thenOf is where an acquire-rescue is to leave the server: wait or back.
func thenOf(op *v1alpha1.OperationStatus) string {
	return nonEmpty(op.Params[v1alpha1.ParamThen], v1alpha1.ThenBack)
}

// checkpointReserve is how much of a checkpoint what the server says of
// its hardware leaves free, for what the steps after it record.
const checkpointReserve = 2 << 10

// rescueAcquisition is acquire-rescue's checkpoint. It holds no secret.
type rescueAcquisition struct {
	// Key is the SHA256 fingerprint of the account's key as check read it:
	// the rescue system is armed with that key, and no other logs in.
	Key string `json:"key,omitempty"`
	rescueRecord
	// Expected is the hardware the provider names, where check asked for
	// it (no refresh had written it to status.acquisition).
	Expected *v1alpha1.HostHardware `json:"expected,omitempty"`
	// Hardware and Readings are what collect read.
	Hardware *v1alpha1.HostHardware `json:"hardware,omitempty"`
	Readings *inspect.Readings      `json:"readings,omitempty"`
	// Give is the part of a give-back, which goes the same way (give_back_steps.go);
	// nil for an acquisition.
	Give *giveBackRecord `json:"give,omitempty"`
}

// readRescueAcquisition reads a checkpoint; "" is an empty one.
func readRescueAcquisition(raw string) (*rescueAcquisition, error) {
	cp := &rescueAcquisition{}
	if raw == "" {
		return cp, nil
	}
	if err := json.Unmarshal([]byte(raw), cp); err != nil {
		return nil, fmt.Errorf("the operation's checkpoint cannot be read: %w", err)
	}
	return cp, nil
}

func (cp *rescueAcquisition) String() string {
	raw, _ := json.Marshal(cp) // plain data, which always encodes
	return string(raw)
}

// trip is the part of a step's run that is about the rescue system.
func (cp *rescueAcquisition) trip(s *stepRun) *rescueTrip {
	return &rescueTrip{
		s: s, rec: &cp.rescueRecord, checkpoint: cp.String, rearm: cp.Give != nil,
		signer: func(ctx context.Context) (ssh.Signer, error) {
			signer, _, err := cp.key(ctx, s)
			return signer, err
		},
	}
}

// resumeRescue reads the checkpoint of a step after check.
func resumeRescue(s *stepRun) (*rescueAcquisition, *rescueTrip, error) {
	cp, err := readRescueAcquisition(s.checkpoint())
	if err != nil {
		return nil, nil, err
	}
	if cp.Rescue == nil {
		return nil, nil, errors.New("the operation's checkpoint does not say how far it went")
	}
	return cp, cp.trip(s), nil
}

// errKeyChanged is why a step does not go on with another key than the
// rescue system was armed with.
var errKeyChanged = errors.New("the account's key changed during the operation")

// errNotTold is why nothing is read on a server that does not show whether it
// runs the rescue system.
var errNotTold = errors.New("whether the server runs the rescue system or its own cannot be told, so meshi read nothing there")

// key reads the account's key again, and refuses another than check read.
func (cp *rescueAcquisition) key(ctx context.Context, s *stepRun) (ssh.Signer, sshkey.Public, error) {
	signer, info, err := sshkey.Load(ctx, s.r.APIReader, s.account)
	switch {
	case err != nil:
		return nil, sshkey.Public{}, err
	case info.Public.SHA256 != cp.Key:
		return nil, sshkey.Public{}, errKeyChanged
	}
	return signer, info.Public, nil
}

// checkRescue refuses what cannot work, as the API does before the
// request, and reads what the later steps need: the account's key, the
// server's power, and the hardware the provider names where no refresh
// recorded it. A server whose shutdown nobody could follow is refused here, too
// (mayShutDown). Nothing is changed.
func checkRescue(ctx context.Context, s *stepRun) stepOutcome {
	h, acct := s.host, s.account
	if v1alpha1.ComputePhase(h) == v1alpha1.HostMissing {
		return stepFailed(fmt.Errorf("account %s does not list server %s", acct.Name, h.Spec.ServerID))
	}
	if problem := v1alpha1.RescueProblem(h, acct); problem != "" {
		return stepFailed(errors.New(problem))
	}
	cp := &rescueAcquisition{}
	trip := cp.trip(s)
	if trip.returns() && (h.Status.Waiting == nil || len(h.Status.Waiting.Returns) == 0) {
		// startSteps wrote it, and the CRD dropped it: nobody would count the moves
		return stepFailed(errors.New(oldCRD("status.waiting.returns")))
	}
	signer, info, err := sshkey.Load(ctx, s.r.APIReader, acct)
	if err != nil {
		return stepFailed(err)
	}
	cp.Key = info.Public.SHA256
	if thenOf(s.op()) == v1alpha1.ThenWait {
		if err := trip.staysThere(ctx); err != nil {
			return stepFailed(err)
		}
	}
	if err := trip.begin(ctx, signer, info.Public); err != nil {
		return stepFailed(err)
	}
	if trip.own() && cp.Power == v1alpha1.PowerOff {
		return stepFailed(trip.isOffText())
	}
	waited, note := s.r.lookWaited(ctx, h, acct, cp.Power)
	cp.Waited = waited
	if rec := h.Status.Acquisition; rec == nil || rec.Expected == nil {
		if cp.Expected, err = s.r.askExpected(ctx, h, acct); err != nil {
			return stepFailed(err)
		}
	}
	cp.Shut = &shutRecord{}
	off := cp.Power == v1alpha1.PowerOff
	switch w := h.Status.Waiting; {
	case waited != nil || w == nil:
	case off && !w.WentOff && !mayRunThere(w):
		cp.Shut.OwnKeys = w.OwnKeys // it ran since, and shows nothing now
	default:
		cp.Shut.Before = &oldSystem{OwnKeys: w.OwnKeys}
	}
	if err := trip.mayShutDown(ctx); err != nil {
		return stepFailed(err)
	}
	out := stepNext(v1alpha1.StepArmRescue).with(cp.String(), "the power is "+string(cp.Power)+"; arming the rescue system next")
	out.mutate = note
	return out
}

func enterRescue(ctx context.Context, s *stepRun) stepOutcome {
	cp, trip, err := resumeRescue(s)
	if err != nil {
		return stepFailed(err)
	}
	signer, pub, err := cp.key(ctx, s)
	if err != nil {
		return stepFailed(err)
	}
	if out, ready := trip.toRescue(ctx, signer, pub); !ready {
		return out
	}
	if out, in := trip.enter(ctx, signer, pub); !in {
		return out
	}
	return stepNext(v1alpha1.StepCollect).with(cp.String(), "")
}

// logIn logs in to the rescue system as root, with the account's key only and to
// the host key the entry pinned only.
func (cp *rescueAcquisition) logIn(ctx context.Context, s *stepRun, trip *rescueTrip) (*rescueSession, error) {
	signer, _, err := cp.key(ctx, s)
	if err != nil {
		return nil, err
	}
	if !cp.Asked {
		// a meshi before this one took it for the rescue system
		switch seen, _ := trip.look(ctx); seen {
		case systemInRescue:
			cp.Asked, cp.Answered = true, ptrTime(s.r.now())
		case systemDisks:
			return nil, trip.recordOwn(ctx, errOtherSystem)
		default:
			return nil, errNotTold
		}
	}
	target, err := cp.Rescue.RescueTarget(signer)
	if err != nil {
		return nil, err
	}
	trip.at, target.Dial = sightSilent, trip.dial
	conn, err := install.Dial(ctx, target)
	if err != nil {
		if !trip.showedNoKey(err) {
			trip.answered(ctx, nil)
		}
		return nil, fmt.Errorf("logging in to the rescue system: %w", quoting(err))
	}
	return &rescueSession{Session: conn, close: conn.Close}, nil
}

// collectInRescue logs in to the rescue system (logIn), reads the hardware
// as acquire does on the running system, and looks at the disks. This is
// the one look that starts arrays and volume groups: meshi started the
// rescue system itself, so nothing on the disks is in use. What it found is
// the host's at once, however the operation ends.
func collectInRescue(ctx context.Context, s *stepRun) stepOutcome {
	out, _ := collected(ctx, s)
	return out
}

// collected is collectInRescue, with what the look found of the disks; nil where it
// did not come to that.
func collected(ctx context.Context, s *stepRun) (stepOutcome, *diskNews) {
	cp, trip, err := resumeRescue(s)
	if err != nil {
		return stepFailed(err), nil
	}
	s.progress(ctx, "reading the hardware in the rescue system")
	c, err := cp.logIn(ctx, s, trip)
	if err != nil {
		return stepFailed(err), nil
	}
	defer c.Close()
	res, err := inspect.Collect(ctx, c, inspect.ModeAcquire)
	if err != nil {
		trip.answered(ctx, c.until(s.r.now()))
		return stepFailed(quoting(err)), nil
	}
	hw := res.Hardware.DeepCopy()
	hw.Source, hw.CollectedAt = v1alpha1.HardwareSourceSSH, ptrTime(s.r.now())
	cp.Hardware, cp.Readings = hw, &res.Readings
	if size, most := len(cp.String()), MaxCheckpoint-checkpointReserve; size > most {
		return stepFailed(fmt.Errorf("the server's answer describes more hardware than meshi keeps while an operation runs (%d bytes, at most %d)", size, most)), nil
	}
	s.progress(ctx, "looking at the disks in the rescue system")
	disks := s.r.lookInRescue(ctx, s.disks(), s.host, s.account, s.id, c, machineUUID(hw), false)
	now := s.r.now()
	cp.Answered = c.until(now)
	out := stepNext(v1alpha1.StepLeaveRescue).with(cp.String(), "read the hardware: "+oneLine(hardwareSummary(hw)))
	out.mutate = func(h *v1alpha1.MeshiHost) { disks.apply(h, now) }
	return out, disks
}

// quoting is an error that may quote the server, on one line.
func quoting(err error) error {
	return &loginError{err: err, msg: oneLine(err.Error())}
}

func leaveRescue(ctx context.Context, s *stepRun) stepOutcome {
	cp, trip, err := resumeRescue(s)
	if err != nil {
		return stepFailed(err)
	}
	if cp.Lost.ends() {
		cp.Key = lostKey(ctx, s, cp.Key)
		return trip.lostLeave(ctx, false)
	}
	if s.cleaning {
		if out, ok := trip.settled(ctx); !ok {
			return out
		}
	}
	if err := trip.leave(ctx); err != nil && !trip.disarmed(ctx, err) {
		return stepFailed(err)
	}
	switch {
	case s.cleaning:
		return stepDone(outcome{message: "the rescue system is not armed any more", mutate: trip.noteTold}).with(cp.String(), "")
	case thenOf(s.op()) == v1alpha1.ThenWait:
		return stepNext(v1alpha1.StepStay).with(cp.String(), "")
	}
	return stepNext(v1alpha1.StepBootBack).with(cp.String(), "")
}

// bootBack brings the server back; as the last forward step it ends the
// operation with what collect read.
func bootBack(ctx context.Context, s *stepRun) stepOutcome {
	cp, trip, err := resumeRescue(s)
	if err != nil {
		return stepFailed(err)
	}
	if cp.Lost.ends() {
		return trip.lostBack(ctx)
	}
	out := trip.bootBack(ctx)
	if out.done == nil || s.cleaning {
		return out
	}
	if cp.Hardware == nil || cp.Readings == nil {
		return stepFailed(errors.New("the operation's checkpoint holds no hardware"))
	}
	// (endWaited reads in the checkpoint how it left the server)
	return stepDone(cp.acquired(s, *out.done)).with(cp.String(), "")
}

// acquired is the outcome of an acquire-rescue that went through: what an
// acquire records of the same readings, and how the server was brought
// back. The host keys recorded of the server's own system stay: the rescue
// system has another, for that one boot.
func (cp *rescueAcquisition) acquired(s *stepRun, back outcome) outcome {
	facts := acquisitionFacts{hw: cp.Hardware, readings: *cp.Readings, expected: cp.Expected}
	if rec := s.host.Status.Acquisition; rec != nil && rec.Expected != nil {
		facts.expected = rec.Expected
	}
	summary := oneLine(hardwareSummary(cp.Hardware))
	checks := checkAcquisition(facts)
	msg := fmt.Sprintf("acquired through the rescue system: %s; %s", summary, back.message)
	if ruledOut, why := verdict(checks); ruledOut {
		msg = fmt.Sprintf("ruled out through the rescue system: %s (%s); %s", why, summary, back.message)
	}
	return outcome{
		message: msg,
		arch:    cp.Hardware.Arch,
		checks:  checks,
		mutate: func(h *v1alpha1.MeshiHost) {
			if back.mutate != nil {
				back.mutate(h)
			}
			in := login{hw: cp.Hardware, summary: summary, at: cp.Hardware.CollectedAt.Time}
			in.record(h)
			if rec := acquisitionRecord(h); cp.Expected != nil && rec.Expected == nil {
				rec.Expected = cp.Expected.DeepCopy()
			}
		},
	}
}
