// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// This file holds the acquisition of hosts (docs/design.md,
// "Acquisition"): who writes the Acquired condition and the record
// status.acquisition, what an acquire checks and what an accept does.
// acquire_rescue.go holds the steps of an acquire-rescue, which writes and
// checks the same.
// acquisition_queue.go holds the queue of the acquisitions meshi asks
// for by itself.

// The longest messages the record of an acquisition keeps, in bytes (the
// CRD's limits).
const (
	maxAcquisitionMessage = 1024
	maxAcquisitionBy      = 256
	maxAcquisitionID      = 64
)

// skipped is what the message of an acquire or an inspection of meshi's
// own that did not run any more starts with; the history leaves those out.
const skipped = "skipped: "

// msgNotRequired is the Acquired condition's message while the account's
// acquisition is off.
const msgNotRequired = "the account's acquisition is off"

// setAcquired writes a host's Acquired condition: False for the reasons
// that keep it from being Available, True for the others.
func setAcquired(h *v1alpha1.MeshiHost, reason, message string, now time.Time) {
	status := metav1.ConditionTrue
	switch reason {
	case v1alpha1.AcquiredWaiting, v1alpha1.AcquiredInProgress, v1alpha1.AcquiredFailed, v1alpha1.AcquiredRuledOut:
		status = metav1.ConditionFalse
	}
	setCondition(&h.Status.Conditions, v1alpha1.ConditionAcquired, status, reason, message, h.Generation, now)
}

// acquiredReason is the reason of a host's Acquired condition; "" without
// one.
func acquiredReason(h *v1alpha1.MeshiHost) string {
	if c := v1alpha1.AcquiredCondition(h); c != nil {
		return c.Reason
	}
	return ""
}

// unacquired says whether a host has no acquisition of any kind: no
// Acquired condition, or one that says acquisition is off.
func unacquired(h *v1alpha1.MeshiHost) bool {
	r := acquiredReason(h)
	return r == "" || r == v1alpha1.AcquiredNotRequired
}

// acquisitionRecord is a host's status.acquisition, made when it has
// none.
func acquisitionRecord(h *v1alpha1.MeshiHost) *v1alpha1.HostAcquisition {
	if h.Status.Acquisition == nil {
		h.Status.Acquisition = &v1alpha1.HostAcquisition{}
	}
	return h.Status.Acquisition
}

// syncAcquired brings a listed host's Acquired condition in line with its
// account's setting, as a sync does; the host's Listed condition must be
// this listing's.
//
//   - Acquisition off: NotRequired, whatever it was; the record stays.
//   - On for the first time (no sync has finished with it on yet,
//     status.acquisition.enabledSince of the account): the server was there
//     before (noteArrival). A host without an acquisition that is Available
//     stays so (Grandfathered); any other waits for one. Whether its server
//     waits in the rescue system is another question (syncInRescue): it
//     needs no acquisition then either.
//   - On since: a host without an acquisition waits for one.
//
// A host that waits gets the message that says what for; every other
// reason stays. A host an acquire-rescue is acquiring keeps its condition,
// whatever the setting: the operation's end writes what it is then
// (endAcquisition).
func syncAcquired(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opts Options, now time.Time) {
	noteArrival(h, acct, now)
	if v1alpha1.StepsActive(h) && acquiredReason(h) == v1alpha1.AcquiredInProgress {
		return
	}
	if !v1alpha1.AcquisitionEnabled(acct) {
		setAcquired(h, v1alpha1.AcquiredNotRequired, msgNotRequired, now)
		return
	}
	switch {
	case unacquired(h) && !switchedOn(acct) && v1alpha1.PhaseWithoutRescue(h) == v1alpha1.HostAvailable:
		msg := "the host was Available when the account's acquisition was turned on"
		rec := acquisitionRecord(h)
		if rec.Result == v1alpha1.AcquisitionRuledOut {
			msg += "; ruled out before: " + rec.Message
		}
		rec.GrandfatheredAt = ptrTime(now)
		setAcquired(h, v1alpha1.AcquiredGrandfathered, msg, now)
	case unacquired(h), acquiredReason(h) == v1alpha1.AcquiredWaiting:
		setWaiting(h, acct, opts, now)
	}
}

// setWaiting has a host wait for its acquisition, with the message that
// says what for.
func setWaiting(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opts Options, now time.Time) {
	msg := waitsFor(h, acct)
	if msg == "" {
		msg = fmt.Sprintf("meshi logs in to it by itself, at most %d hosts of the account at a time", opts.MaxAutomaticOperationsPerAccount)
	}
	setAcquired(h, v1alpha1.AcquiredWaiting, msg, now)
}

// waitsFor says what keeps meshi from acquiring a host by itself: that its
// server was there before (beforeWaits), what the host is, what its own login
// or the account's SSH settings lack, what is not known of the server; ""
// when nothing does. It holds no time and no count, so that a host that keeps
// waiting for the same thing is not written again.
func waitsFor(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) string {
	in, own := acct.Spec.Inspection, h.Spec.Login != nil
	switch {
	case v1alpha1.WasThereBefore(h):
		return beforeWaits(h, acct)
	case isArchived(h):
		return "the host is archived: meshi acquires it once it is restored"
	case v1alpha1.ComputePhase(h) == v1alpha1.HostMissing:
		return "the account does not list the server: meshi acquires it once it is listed again"
	case h.Spec.ConsumerRef != nil:
		return "the host is claimed: meshi acquires it once the cluster gives it back"
	case v1alpha1.IsHeld(h):
		return heldWaits(h)
	case h.Spec.Maintenance:
		return "the host is in maintenance: meshi acquires it once it is out of it"
	case (own || v1alpha1.RunsWithoutSSH(h)) && v1alpha1.NoLogin(h, acct) != "":
		return v1alpha1.NoLogin(h, acct)
	case !own && v1alpha1.NoLogin(h, acct) != "":
		return waitsForSettings
	case h.Status.DetailsUpdated == nil:
		return waitsForDetails
	case h.Status.Addresses.IPv4 == "":
		return waitsForAddress
	case h.Status.Power == v1alpha1.PowerOff && v1alpha1.CameNew(h):
		return "the server is off: meshi looks whether it is a new one once it is switched on at the ISP"
	case h.Status.Power == v1alpha1.PowerOff:
		return "the server is off: meshi acquires it once it is on"
	case h.Status.Power != v1alpha1.PowerOn && !triesUnknownPower(h, acct):
		return "the power is unknown: ask for acquire"
	case !own && in.SSHKeyRef == nil && !in.PasswordToNewHostKey && v1alpha1.KnownHostKey(h) == "":
		return waitsForHostKey
	case !switchedOn(acct):
		return waitsForSync
	case v1alpha1.AsksForNewServers(acct) && !v1alpha1.CameNew(h):
		return waitsForNews
	}
	return ""
}

// statusReady is the status that a listing has of a Hetzner Robot server
// that was handed over and whose power Robot did not tell; it says "running"
// or "off" otherwise. A server that is still being made has another one ("in
// process"), and so have one that is cancelled and one of Hetzner Cloud on
// its way from one state to the next.
const statusReady = "ready"

// triesUnknownPower says whether meshi acquires a host whose power is not
// known by itself all the same: one that its ISP handed over (statusReady),
// where the account has a key or the host a login of its own, and where such a
// try gives nothing away. A key does not, and the password of a host's own
// login goes to its confirmed host key only. But with PasswordToNewHostKey, a
// server without a recorded host key that refuses the account's key gets the
// account's password, whoever answers there. That, and an account with a
// password alone, is for a person to ask. A server that is off fails the try:
// that says more than a host that waits for a word that may never come.
func triesUnknownPower(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) bool {
	if h.Status.Provider.Status != statusReady {
		return false
	}
	if h.Spec.Login != nil {
		return true
	}
	in := acct.Spec.Inspection
	return in != nil && in.SSHKeyRef != nil && (in.PasswordRef == nil || !in.PasswordToNewHostKey || v1alpha1.KnownHostKey(h) != "")
}

// notDue says why meshi's own acquire of a host is not due, or no longer;
// "" when it is. An acquire that runs again after a restart (InProgress)
// is.
func notDue(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, now time.Time) string {
	if !v1alpha1.AcquisitionEnabled(acct) {
		return msgNotRequired
	}
	switch acquiredReason(h) {
	case v1alpha1.AcquiredWaiting, v1alpha1.AcquiredInProgress:
	case v1alpha1.AcquiredFailed:
		if rec := h.Status.Acquisition; rec != nil && rec.FailedAt != nil && now.Sub(rec.FailedAt.Time) < AcquisitionRetry {
			return "its last acquisition failed less than an hour ago"
		}
	default:
		return v1alpha1.AcquisitionState(h)
	}
	return waitsFor(h, acct)
}

// acquisitionDue says whether meshi asks for an acquire of a host by
// itself: notDue has nothing against it, its account is not paused, and
// no operation of it is requested or under way.
func acquisitionDue(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, now time.Time) bool {
	return !acct.Spec.Paused && !v1alpha1.OperationActive(h) && notDue(h, acct, now) == ""
}

// startAcquisition marks a host that waits for its acquisition, failed
// it or is ruled out as being acquired, by action (acquire or
// acquire-rescue). An Available host stays Available while a person's
// acquisition of it runs.
func startAcquisition(h *v1alpha1.MeshiHost, action string, now time.Time) {
	if !v1alpha1.AwaitsAcquisition(h) {
		return
	}
	msg := "meshi logs in to the server and reads its hardware"
	if action == v1alpha1.ActionAcquireRescue {
		msg = "meshi restarts the server into the provider's rescue system and reads its hardware there"
	}
	setAcquired(h, v1alpha1.AcquiredInProgress, msg, now)
}

// endAcquisition records how an acquire or acquire-rescue that ran ended:
// op is its record,
// checks what it checked when it went through. With the account's
// acquisition on, a host is Acquired or RuledOut as the checks say; an
// acquire that failed says nothing of the host, so it leaves one that is
// not kept from being Available as it is. With it off (turned off
// meanwhile too) only the record is written, and a host that waited is
// free. A host nothing keeps from being Available stays as it is then:
// were it NotRequired, and acquisition turned on again before a sync saw
// it off, that sync would have an Available host wait. An acquisition
// that ends well with the account's acquisition on, whose look at the
// disks went through, and that takes the host out of waiting sets the
// gate of status.disks; a person's acquire of a host that is acquired,
// grandfathered or accepted already does not.
func endAcquisition(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, checks []v1alpha1.AcquisitionCheck, enabled bool, now time.Time) {
	awaited := v1alpha1.AwaitsAcquisition(h)
	rec := acquisitionRecord(h)
	reason, msg := v1alpha1.AcquiredFailed, op.Message
	if op.State == v1alpha1.OperationSucceeded {
		var ruledOut bool
		ruledOut, msg = verdict(checks)
		rec.Checks = checks
		if ruledOut {
			rec.Result, reason = v1alpha1.AcquisitionRuledOut, v1alpha1.AcquiredRuledOut
		} else {
			rec.Result, reason = v1alpha1.AcquisitionAcquired, v1alpha1.AcquiredAcquired
			rec.AcquiredAt = ptrTime(now)
		}
	} else {
		rec.Result = v1alpha1.AcquisitionFailed
		rec.FailedAt = ptrTime(now)
	}
	msg = cutBytes(msg, maxAcquisitionMessage)
	rec.Message = msg
	rec.OperationID = cutBytes(op.ID, maxAcquisitionID)
	rec.Via = v1alpha1.AcquiredViaRunning
	if op.Action == v1alpha1.ActionAcquireRescue {
		rec.Via = v1alpha1.AcquiredViaRescue
	}
	rec.By = cutBytes(op.RequestedBy, maxAcquisitionBy)
	rec.At = ptrTime(now)
	switch {
	case !enabled:
		if v1alpha1.AwaitsAcquisition(h) {
			setAcquired(h, v1alpha1.AcquiredNotRequired, msgNotRequired, now)
		}
	case reason != v1alpha1.AcquiredFailed || v1alpha1.AwaitsAcquisition(h):
		setAcquired(h, reason, msg, now)
	}
	if enabled && awaited && reason == v1alpha1.AcquiredAcquired && lookedDuring(h, op) {
		// from now on the host waits for a decision about what is on its
		// disks, whenever there is something (ComputePhase)
		h.Status.Disks.Gate = true
	}
}

// lookedDuring says whether the host's status.disks is of a look that went
// through while the operation ran.
func lookedDuring(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus) bool {
	d := h.Status.Disks
	return d != nil && d.Reason == "" && d.Word != v1alpha1.DisksNotLooked && d.At != nil && op.StartedAt != nil && !d.At.Before(op.StartedAt)
}

// endLostAcquisition ends an acquisition nobody will: the host says one
// is in progress, and its last operation is none that could end it (its
// request was replaced by another's while meshi was stopped). setPhase
// calls it, so every write of a host's status does.
func endLostAcquisition(h *v1alpha1.MeshiHost, now time.Time) {
	if acquiredReason(h) != v1alpha1.AcquiredInProgress {
		return
	}
	if op := h.Status.LastOperation; op != nil && !isFinal(op.State) &&
		(op.Action == v1alpha1.ActionAcquire || op.Action == v1alpha1.ActionAcquireRescue) {
		return
	}
	rec := acquisitionRecord(h)
	rec.Result, rec.Message = v1alpha1.AcquisitionFailed, "interrupted: another operation replaced the acquisition; how it went is unknown"
	rec.At, rec.FailedAt = ptrTime(now), ptrTime(now)
	rec.OperationID, rec.Via, rec.By = "", "", ""
	setAcquired(h, v1alpha1.AcquiredFailed, rec.Message, now)
}

// acquisitionEnabled reads a host's account from the cache again and says
// whether its acquisition is on now: it may have been turned off while an
// acquire ran. Without its account (nil then) the host stays as it is.
func (r *HostReconciler) acquisitionEnabled(ctx context.Context, h *v1alpha1.MeshiHost) (*v1alpha1.MeshiAccount, bool, error) {
	var acct v1alpha1.MeshiAccount
	key := types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
	err := r.Get(ctx, key, &acct)
	switch {
	case apierrors.IsNotFound(err):
		return nil, v1alpha1.AwaitsAcquisition(h), nil
	case err != nil:
		return nil, false, fmt.Errorf("reading meshiaccount %s: %w", key, err)
	}
	return &acct, v1alpha1.AcquisitionEnabled(&acct), nil
}

// waitingAccount is the account of a host that waits for its acquisition,
// from the cache; nil for any other host, and where the account is gone or
// its acquisition off.
func (r *HostReconciler) waitingAccount(ctx context.Context, h *v1alpha1.MeshiHost) (*v1alpha1.MeshiAccount, error) {
	if acquiredReason(h) != v1alpha1.AcquiredWaiting {
		return nil, nil
	}
	var acct v1alpha1.MeshiAccount
	key := types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
	switch err := r.Get(ctx, key, &acct); {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading meshiaccount %s: %w", key, err)
	case !v1alpha1.AcquisitionEnabled(&acct):
		return nil, nil
	}
	return &acct, nil
}

// msgPaused is why meshi's own acquire of a paused account's host is no
// longer due.
const msgPaused = "the account is paused"

// skipAcquire ends meshi's own acquire of a host that is no longer due:
// it logs in to nothing. A host whose acquire was under way when meshi
// stopped waits again.
func (r *HostReconciler) skipAcquire(acct *v1alpha1.MeshiAccount, why string) outcome {
	return outcome{message: skipped + why, mutate: func(h *v1alpha1.MeshiHost) {
		if acquiredReason(h) != v1alpha1.AcquiredInProgress {
			return
		}
		if v1alpha1.AcquisitionEnabled(acct) {
			setWaiting(h, acct, r.Options, r.now())
		} else {
			setAcquired(h, v1alpha1.AcquiredNotRequired, msgNotRequired, r.now())
		}
	}}
}

// runAcquire logs in to the server over SSH, as an inspection does, reads
// its hardware and the health of its disks, and checks them against what
// the provider says the server has. finish writes the record and the
// condition from the checks (endAcquisition).
func (r *HostReconciler) runAcquire(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	in, look, err := r.readServer(ctx, h, acct, inspect.ModeAcquire, opReq)
	if err != nil {
		return look.with(r, r.acquiredNew(ctx, h, acct, opReq, nil, r.loginFailed(err)))
	}
	facts := acquisitionFacts{hw: in.hw, readings: in.readings}
	if rec := h.Status.Acquisition; rec != nil {
		facts.expected = rec.Expected
	}
	var asked *v1alpha1.HostHardware
	if facts.expected == nil {
		if asked, err = r.askExpected(ctx, h, acct); err != nil {
			// the login went through: what it read is worth keeping
			out := failed(err)
			if isRateLimited(err) {
				out = rateLimited("reading the hardware", err)
			}
			out.mutate = in.record
			return look.with(r, out)
		}
		facts.expected = asked
	}
	checks := checkAcquisition(facts)
	ruledOut, why := verdict(checks)
	msg := fmt.Sprintf("acquired%s: %s; %s", in.where(), in.summary, why)
	if ruledOut {
		msg = fmt.Sprintf("ruled out%s: %s (%s)", in.where(), why, in.summary)
	}
	msg += in.note
	return look.with(r, r.acquiredNew(ctx, h, acct, opReq, in, outcome{
		message: msg,
		arch:    in.hw.Arch,
		checks:  checks,
		mutate: func(h *v1alpha1.MeshiHost) {
			in.record(h)
			if rec := acquisitionRecord(h); asked != nil {
				rec.Expected = asked.DeepCopy()
			}
		},
	}))
}

// askExpected asks the provider what hardware the server has, for a host
// no refresh has written it for; nil and nil when the provider does not
// say. The provider's rate limit comes back as it is: the operation runs
// again later.
func (r *HostReconciler) askExpected(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) (*v1alpha1.HostHardware, error) {
	a, err := r.Options.Cache.Get(ctx, acct)
	if err != nil {
		return nil, fmt.Errorf("the provider of account %s cannot be built: %w", acct.Name, err)
	}
	reporter, ok := a.Provider.(provider.HardwareReporter)
	if !ok {
		return nil, nil
	}
	var hw *provider.Hardware
	err = a.Do(ctx, func(ctx context.Context) error {
		var err error
		hw, err = reporter.Hardware(ctx, ispclient.Machine(h))
		return err
	})
	switch {
	case errors.Is(err, provider.ErrHardwareUnknown):
		return nil, nil
	case isRateLimited(err):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("reading the hardware of server %s from the provider failed: %w", h.Spec.ServerID, err)
	}
	return expectedHardware(hardwareFromProvider(hw, r.now())), nil
}

// expectedHardware is the part of the provider's hardware an acquisition
// compares with.
func expectedHardware(hw *v1alpha1.HostHardware) *v1alpha1.HostHardware {
	out := hw.DeepCopy()
	return &v1alpha1.HostHardware{Source: out.Source, Memory: out.Memory, Disks: out.Disks, CollectedAt: out.CollectedAt}
}

// refusedKey is the error of an acquire or an inspection whose key the server
// refused (inspect.ErrKeyRefused), where there is no password to try: the
// person who reads it has to put the account's key on the server, or to give
// the host's own login one that the server takes.
func refusedKey(err error, h *v1alpha1.MeshiHost, signer ssh.Signer, user string, mode inspect.Mode) error {
	if l := h.Spec.Login; l != nil && v1alpha1.LoginAuth(l) == v1alpha1.LoginKey {
		return &loginError{err: err, msg: fmt.Sprintf(
			"the server does not take the private key of this host's login for %s: set the login again", user)}
	}
	others := "acquire it through the rescue system, or accept the host"
	if mode == inspect.ModeInspect {
		others = "enter this server's own login, or look at it through the rescue system (acquire-rescue), which restarts it"
	}
	return &loginError{err: err, msg: fmt.Sprintf(
		"the server does not hold the account's key %s: add the account's public key (on the account's card) to %s's authorized_keys, %s",
		ssh.FingerprintSHA256(signer.PublicKey()), user, others)}
}

// loginError is a login's error with a message of its own.
type loginError struct {
	err error
	msg string
}

func (e *loginError) Error() string { return e.msg }
func (e *loginError) Unwrap() error { return e.err }

// runAccept takes a host that waits for its acquisition, failed it or is
// ruled out as it is, for the reason its note gives. It asks neither the
// server nor the provider anything.
func (r *HostReconciler) runAccept(_ context.Context, h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiAccount, opReq *v1alpha1.OperationRequest) outcome {
	if !v1alpha1.Acceptable(h) {
		return failed(fmt.Errorf("the host needs no accept: %s", v1alpha1.AcquisitionState(h)))
	}
	note := opReq.Params[v1alpha1.ParamNote]
	msg := "accepted: " + note
	now := r.now()
	return outcome{message: msg, mutate: func(h *v1alpha1.MeshiHost) {
		if !v1alpha1.Acceptable(h) {
			// its account's acquisition was turned off meanwhile
			return
		}
		acquisitionRecord(h).Override = &v1alpha1.AcquisitionOverride{
			By: cutBytes(opReq.RequestedBy, maxAcquisitionBy), At: metav1.NewTime(now), Note: note,
		}
		setAcquired(h, v1alpha1.AcquiredOverridden, fmt.Sprintf("accepted by %s: %s", requester(opReq), note), now)
	}}
}

// acquisitionFacts are what an acquisition's checks read: the hardware
// the login found and what it was read from, and the hardware the
// provider names (nil when it names none).
type acquisitionFacts struct {
	hw       *v1alpha1.HostHardware
	readings inspect.Readings
	expected *v1alpha1.HostHardware
}

// acquisitionChecks are the checks of an acquisition, in the order the
// record keeps them. A host is ruled out only by a check that failed: a
// check that cannot tell says notChecked.
var acquisitionChecks = []func(acquisitionFacts) v1alpha1.AcquisitionCheck{checkDiskHealth, checkDiskCount, checkMemory}

// checkAcquisition runs the checks.
func checkAcquisition(facts acquisitionFacts) []v1alpha1.AcquisitionCheck {
	checks := make([]v1alpha1.AcquisitionCheck, 0, len(acquisitionChecks))
	for _, check := range acquisitionChecks {
		c := check(facts)
		c.Message = cutBytes(oneLine(c.Message), maxAcquisitionMessage)
		checks = append(checks, c)
	}
	return checks
}

// verdict says whether the checks rule a host out, and why: the messages
// of those that failed; without one, what could not be checked.
func verdict(checks []v1alpha1.AcquisitionCheck) (ruledOut bool, message string) {
	var failed, open []string
	for _, c := range checks {
		switch c.Result {
		case v1alpha1.CheckFailed:
			failed = append(failed, c.Message)
		case v1alpha1.CheckNotChecked:
			open = append(open, fmt.Sprintf("%s (%s)", checkTitle(c.Name), c.Message))
		}
	}
	switch {
	case len(failed) > 0:
		return true, strings.Join(failed, "; ")
	case len(open) > 0:
		return false, "no check failed; not checked: " + strings.Join(open, ", ")
	}
	return false, "every check passed"
}

// checkTitle is a check's name in messages.
func checkTitle(name string) string {
	switch name {
	case v1alpha1.CheckDiskHealth:
		return "the disks' health"
	case v1alpha1.CheckDiskCount:
		return "the number of disks"
	case v1alpha1.CheckMemory:
		return "the memory"
	}
	return name
}

// Why a check says nothing.
const (
	noRoot             = "the login user is not root"
	noExpectedHardware = "the provider names no hardware"
	noDisksRead        = "the server's disks could not be read"
)

// checkDiskHealth fails for a disk whose own health check says it fails.
// A disk that does not say is named, and rules nothing out.
func checkDiskHealth(f acquisitionFacts) v1alpha1.AcquisitionCheck {
	c := v1alpha1.AcquisitionCheck{Name: v1alpha1.CheckDiskHealth, Result: v1alpha1.CheckNotChecked}
	if !f.readings.Root {
		c.Message = noRoot
		return c
	}
	var bad, unknown []string
	for _, d := range f.hw.Disks {
		switch d.Health {
		case v1alpha1.DiskHealthOK:
		case v1alpha1.DiskHealthFailed:
			bad = append(bad, fmt.Sprintf("disk %s fails its health check: %s", diskName(d), d.HealthMessage))
		default:
			unknown = append(unknown, diskName(d)+withReason(d.HealthMessage))
		}
	}
	switch {
	case len(bad) > 0:
		c.Result, c.Message = v1alpha1.CheckFailed, strings.Join(bad, "; ")
	case len(f.hw.Disks) == 0 && f.readings.DisksRead:
		c.Message = "the server shows no disks"
	case len(f.hw.Disks) == 0:
		c.Message = noDisksRead
	case len(unknown) == len(f.hw.Disks):
		c.Message = "no disk says how it is: " + strings.Join(unknown, ", ")
	case len(unknown) > 0:
		c.Result = v1alpha1.CheckPassed
		c.Message = "no disk fails its health check; not checked: " + strings.Join(unknown, ", ")
	default:
		c.Result, c.Message = v1alpha1.CheckPassed, "no disk fails its health check"
	}
	return c
}

func diskName(d v1alpha1.HostDisk) string {
	if d.Name == "" {
		return "(no name)"
	}
	return d.Name
}

func withReason(why string) string {
	if why == "" {
		return ""
	}
	return " (" + why + ")"
}

// checkDiskCount fails for fewer disks than the provider names. More are
// fine: a cloud volume, a disk added later.
func checkDiskCount(f acquisitionFacts) v1alpha1.AcquisitionCheck {
	c := v1alpha1.AcquisitionCheck{Name: v1alpha1.CheckDiskCount, Result: v1alpha1.CheckNotChecked}
	switch {
	case f.expected == nil:
		c.Message = noExpectedHardware
		return c
	case len(f.expected.Disks) == 0:
		c.Message = "the provider names no disks"
		return c
	case !f.readings.DisksRead:
		c.Message = noDisksRead
		return c
	}
	found, expected := len(f.hw.Disks), len(f.expected.Disks)
	c.Result = v1alpha1.CheckPassed
	if found < expected {
		c.Result = v1alpha1.CheckFailed
	}
	c.Message = fmt.Sprintf("the server has %s, the provider names %d", disks(found), expected)
	return c
}

func disks(n int) string {
	if n == 1 {
		return "1 disk"
	}
	return fmt.Sprintf("%d disks", n)
}

// memoryShare is how much of the memory the provider names the server
// must have, in percent: the firmware and the kernel keep some of it.
const memoryShare = 95

// checkMemory compares the server's memory with the provider's. lsmem
// counts the installed memory, so too little of it fails; /proc/meminfo's
// MemTotal leaves out what the kernel keeps for itself (a small server
// lacks more than a twentieth), so too little there says nothing.
func checkMemory(f acquisitionFacts) v1alpha1.AcquisitionCheck {
	c := v1alpha1.AcquisitionCheck{Name: v1alpha1.CheckMemory, Result: v1alpha1.CheckNotChecked}
	switch {
	case f.expected == nil:
		c.Message = noExpectedHardware
		return c
	case f.expected.Memory == nil:
		c.Message = "the provider names no memory"
		return c
	case f.hw.Memory == nil || f.readings.MemoryFrom == "":
		c.Message = "the server's memory could not be read"
		return c
	}
	found, expected := f.hw.Memory.Value(), f.expected.Memory.Value()
	enough := float64(found)*100 >= float64(expected)*memoryShare
	figures := fmt.Sprintf("%s of %s", provider.Bytes(found), provider.Bytes(expected))
	switch {
	case enough:
		c.Result, c.Message = v1alpha1.CheckPassed, "the server has "+figures+" of memory"
	case f.readings.MemoryFrom == inspect.MemoryFromLsmem:
		c.Result, c.Message = v1alpha1.CheckFailed, "the server has "+figures+" of memory"
	default:
		c.Message = "lsmem missing, MemTotal " + figures
	}
	return c
}
