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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// This file holds how a server comes to wait in the ISP's rescue system
// (acquire-rescue with then=wait): the step stay, which closes that system for
// passwords and leaves the server there; and what an operation that restarts a
// server which waits there does with it. A cleanup never starts such a server
// from its disks: its old system stopped when it was moved there, and nobody
// asked for it since.

const (
	// stayLimit is how long one try of stay may take of its step's limit, and
	// stayTries for how long after its start the step tries again where the
	// server does not answer.
	stayLimit = 25 * time.Second
	stayTries = 2 * time.Minute
	// reloadTakes is how long the SSH service may take to read its new
	// configuration, and reloadLook how often it is asked meanwhile.
	reloadTakes = 10 * time.Second
	reloadLook  = time.Second
)

// stayCommand is the command line that stayScript, on its standard input, runs
// with; the argument names it in the server's process list.
const stayCommand = "sh -s -- stay"

// stayScript turns password logins off in the rescue system: the ISP's sets a
// password for root, and takes it over SSH. The first value that sshd reads of
// an option counts, so the file's name comes before those that are there.
// root's password is replaced by one that no password matches, which leaves
// logins with a key alone. All of it is in that system's memory, and goes with
// it: meshi asks what the system runs from before it sends this.
const stayScript = `set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
LC_ALL=C
export PATH LC_ALL
fail() { echo "$1" >&2; exit 1; }
[ "$(id -u)" = 0 ] || fail 'the login is not root'
mkdir -p /etc/ssh/sshd_config.d
printf '%s\n' 'PasswordAuthentication no' 'KbdInteractiveAuthentication no' >/etc/ssh/sshd_config.d/00-meshi.conf
sshd=$(command -v sshd) || fail 'there is no sshd'
"$sshd" -t || fail 'sshd does not take its configuration'
systemctl reload ssh 2>/dev/null || systemctl reload sshd || fail 'the SSH service was not reloaded'
says=$("$sshd" -T) || fail 'sshd does not say its configuration'
for option in passwordauthentication kbdinteractiveauthentication; do
  printf '%s\n' "$says" | grep -qix "$option no" || fail "sshd still has $option on"
done
usermod -p '*' root || fail 'the password of root was not removed'
`

// stay leaves the server in the rescue system that it is in: it turns password
// logins off there, logs in once more with the pinned key, and ends the
// operation with the write that says that the server waits. A server that
// would still take a password does not stay.
func stay(ctx context.Context, s *stepRun) stepOutcome {
	cp, trip, err := resumeRescue(s)
	if err != nil {
		return stepFailed(err)
	}
	signer, _, err := cp.key(ctx, s)
	if err != nil {
		return stepFailed(err)
	}
	key := parseHostKey(cp.Rescue.HostKeys.Rescue)
	switch {
	case cp.Hardware == nil || cp.Readings == nil:
		return stepFailed(errors.New("the operation's checkpoint holds no hardware"))
	case key == nil:
		return stepFailed(errors.New("the operation's checkpoint holds no host key of the rescue system"))
	case len(hostKeyLine(key)) > v1alpha1.MaxWaitingHostKey:
		return stepFailed(fmt.Errorf("the rescue system's host key is longer than the %d bytes that meshi keeps", v1alpha1.MaxWaitingHostKey))
	}
	if err := trip.save(ctx, "turning password logins off in the rescue system"); err != nil {
		return stepFailed(err)
	}
	try, cancel := context.WithTimeout(ctx, stayLimit)
	err = trip.closeForPasswords(try, key, signer)
	cancel()
	var away *awayError
	switch {
	case errors.As(err, &away):
		if !trip.showedNoKey(away.err) {
			trip.rec.Answered = nil
		}
		if !passed(ptrTime(s.startedAt()), stayTries, s.r.now()) {
			return trip.lookAgain("the rescue system does not answer: " + oneLine(away.Error()))
		}
		trip.answered(ctx, trip.rec.Answered)
		return stepFailed(quoting(err))
	case err != nil:
		return stepFailed(quoting(err))
	}
	now := s.r.now()
	message := "it waits in the rescue system"
	if cp.Power == v1alpha1.PowerOff {
		message += ", and stays on, although it was off before"
	}
	out := cp.acquired(s, outcome{message: message, mutate: func(h *v1alpha1.MeshiHost) {
		// (the last listing may be older and say that it is off: a power-on would
		// take it out of the rescue system then, for powerTakesOut)
		notePower(h, provider.PowerOn)
		op := h.Status.LastOperation
		ownKeys, clean := cp.shutKeys()
		next := &v1alpha1.HostWaiting{
			State: v1alpha1.WaitingReady, Message: readyText, By: op.RequestedBy, OperationID: op.ID,
			Address: trip.address(), HostKey: hostKeyLine(key), Key: cp.Key, OwnKeys: ownKeys, Clean: clean,
		}
		// (its own system may have run until the server was shut down; a decision
		// about the disks that held as the operation began holds on, as it does
		// while the move runs: hostdisks.Ends)
		from := metav1.NewTime(now)
		if op.StartedAt != nil {
			from = *op.StartedAt
		}
		next.SeenReady(h.Status.Waiting, from, metav1.NewTime(now))
		if trip.own() && cp.Shut != nil {
			next.OwnLogins = cp.Shut.OwnLogins
		}
		if was := h.Status.Waiting; was != nil && trip.returns() {
			next.Returns = was.Returns // (a person's move begins anew)
		}
		changeWaiting(h, next, op, now)
		if !trip.own() && cp.ranInBetween() {
			leaveNew(h, leftRanAgain+v1alpha1.PersonText(op.RequestedBy)+" moved it", now)
		}
	}})
	// A CRD older than meshi would drop status.waiting without a word, and the
	// server would wait there with nobody who knows.
	out.strict = "status.waiting"
	return stepDone(out)
}

// awayError is why a try of stay did not get as far as the rescue system, or
// lost it: the next one may.
type awayError struct{ err error }

func (e *awayError) Error() string { return e.err.Error() }
func (e *awayError) Unwrap() error { return e.err }

// errOtherKey is why stay does not go on with a server that restarted.
var errOtherKey = errors.New("the server does not show the host key of its rescue system any more")

// closeForPasswords turns password logins off in the rescue system that shows
// this host key, and makes sure of it with a login. The system says before what
// it runs from: nothing is sent to one that does not run from memory, as what
// is changed there would stay on a disk.
func (t *rescueTrip) closeForPasswords(ctx context.Context, key ssh.PublicKey, signer ssh.Signer) error {
	t.at = sightSilent
	other := false
	conn, err := install.Dial(ctx, install.Target{
		Address: net.JoinHostPort(t.address(), strconv.Itoa(rescuePort)), User: "root", Signers: []ssh.Signer{signer},
		HostKeyCallback: func(_ string, _ net.Addr, shown ssh.PublicKey) error {
			if other = !sameKey(key, shown); other {
				return errOtherKey
			}
			return nil
		},
		HostKeyAlgorithms: hostKeyAlgorithms(key.Type()), Dial: t.dial,
	})
	switch {
	case other:
		return errOtherKey
	case errors.Is(err, install.ErrAuth):
		return fmt.Errorf("logging in to the rescue system: %w", err)
	case err != nil:
		return &awayError{fmt.Errorf("logging in to the rescue system: %w", err)}
	}
	defer conn.Close()
	switch a, err := install.AskRoot(ctx, conn); {
	case err != nil:
		return &awayError{fmt.Errorf("asking the rescue system what it runs from: %w", err)}
	case a.Place != install.RootInMemory:
		return fmt.Errorf("the system that answers at %s (%s) does not say that it runs from memory (%s), so meshi changes nothing there, and the server cannot wait in it",
			t.address(), nonEmpty(a.System, "unknown system"), nonEmpty(a.On, "it does not say what it runs from"))
	}
	var said bytes.Buffer
	switch status, err := conn.Run(ctx, stayCommand, strings.NewReader(stayScript), nil, &limitedWriter{w: &said, left: maxOwnSays}); {
	case err != nil:
		return &awayError{fmt.Errorf("turning password logins off in the rescue system: %w", err)}
	case status != 0:
		return fmt.Errorf("password logins could not be turned off in the rescue system: %s", nonEmpty(oneLine(strings.TrimSpace(said.String())), fmt.Sprintf("exit status %d", status)))
	}
	return t.keyOnly(ctx, key, signer)
}

// limitedWriter keeps the first bytes that a server says, and drops the rest.
type limitedWriter struct {
	w    *bytes.Buffer
	left int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	keep := p[:min(len(p), l.left)]
	l.left -= len(keep)
	_, _ = l.w.Write(keep)
	return len(p), nil
}

// errTakesPasswords is why a server does not stay in a rescue system that did
// not close.
var errTakesPasswords = errors.New("the rescue system still takes passwords over SSH after they were turned off there, so the server cannot wait in it")

// keyOnly logs in to the rescue system with the account's key, and looks at the
// ways to log in that the service offers before it does: the configuration says
// what it will do, and only the service what it does. It takes a moment to
// read the new one, and may refuse connections meanwhile. No password is tried.
func (t *rescueTrip) keyOnly(ctx context.Context, key ssh.PublicKey, signer ssh.Signer) error {
	until := time.Now().Add(reloadTakes)
	for {
		offers, err := t.offers(ctx, key, signer)
		if err == nil {
			if !slices.ContainsFunc(offers, func(way string) bool { return way == "password" || way == "keyboard-interactive" }) {
				return nil
			}
			err = errTakesPasswords
		}
		if errors.Is(err, errOtherKey) || !time.Now().Before(until) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(reloadLook):
		}
	}
}

// offers logs in to the rescue system as root with the account's key, and
// returns the ways to log in that it offered to one that has none yet.
func (t *rescueTrip) offers(ctx context.Context, key ssh.PublicKey, signer ssh.Signer) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	addr := net.JoinHostPort(t.address(), strconv.Itoa(rescuePort))
	conn, err := t.dial(ctx, "tcp", addr)
	if err != nil {
		return nil, &awayError{fmt.Errorf("logging in to the rescue system once more: %w", err)}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	other, asked := false, false
	var ways []string
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
		User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyAlgorithms: hostKeyAlgorithms(key.Type()),
		HostKeyCallback: func(_ string, _ net.Addr, shown ssh.PublicKey) error {
			if other = !sameKey(key, shown); other {
				return errOtherKey
			}
			return nil
		},
		AuthCallback: func(c *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
			if !asked {
				asked, ways = true, c.AllowedMethods
			}
			return nil, nil
		},
	})
	switch {
	case other:
		_ = conn.Close()
		return nil, errOtherKey
	case err != nil:
		_ = conn.Close()
		return nil, &awayError{fmt.Errorf("logging in to the rescue system once more: %w", err)}
	}
	go ssh.DiscardRequests(reqs)
	go func() {
		for ch := range chans {
			_ = ch.Reject(ssh.Prohibited, "")
		}
	}()
	_ = c.Close()
	if !asked {
		return nil, errors.New("the rescue system lets anybody in as root without a key, so the server cannot wait in it")
	}
	return ways, nil
}

// staysThere says why a server of this provider cannot wait in its rescue
// system; nil when it can. What restarts a server as its rescue system is
// disarmed would take it out again.
func (t *rescueTrip) staysThere(ctx context.Context) error {
	p, err := t.provider(ctx)
	if err != nil {
		return err
	}
	if p.RescueReboots(ispclient.Machine(t.s.host)) {
		return errors.New("the provider restarts a server as its rescue system is disarmed, so that the server cannot wait there")
	}
	return nil
}

// lookWaited looks, before an operation restarts a server that was left in the
// rescue system, whether it is there still. waited is what status.waiting says
// then of a server that is there, ready or not, or that may be there and that
// nobody took out (v1alpha1.MayBeInRescue): a cleanup does not start that one
// from its disks, also not after the second operation in a row that failed. nil
// for any other, which goes back to its disks, or is switched off again, as
// ever: also for one that somebody asked to restart, unless it shows that it
// did not. power is what the provider tells of it: one that is off and answers
// nothing waits no more. note writes what was found to the host's status.
// Nothing is asked of a server that was never left there, and note is nil.
func (r *HostReconciler) lookWaited(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount, power v1alpha1.PowerState) (waited *v1alpha1.HostWaiting, note func(*v1alpha1.MeshiHost)) {
	if h.Status.Waiting == nil {
		return nil, nil
	}
	look := r.lookWaiting(ctx, h, acct)
	look.close()
	return r.waitedBy(h, look, power)
}

// waitedBy is lookWaited with the look that was had already; nil for a server
// that was never left there.
func (r *HostReconciler) waitedBy(h *v1alpha1.MeshiHost, look *waitingLook, power v1alpha1.PowerState) (waited *v1alpha1.HostWaiting, note func(*v1alpha1.MeshiHost)) {
	if look == nil {
		return nil, nil
	}
	if look.found == foundSilent && power == v1alpha1.PowerOff {
		look.isOff()
	}
	now := r.now()
	note = func(h *v1alpha1.MeshiHost) { look.apply(h, now) }
	after := h.DeepCopy()
	note(after)
	if look.stillThere() || v1alpha1.MayBeInRescue(after) {
		waited = after.Status.Waiting
	}
	return waited, note
}

// takesOut is what the record of a step's side effect writes to the host's
// status of a server that waits in the rescue system: that the operation takes
// it out, in the write before the reset or the shutdown that does, or before the
// jump of an install that starts there; and what it was, once the provider
// refused that, or nothing jumped. Until the operation ends, nobody knows which
// system runs. nil for a server that did not wait.
func (rec *rescueRecord) takesOut(s *stepRun) func(*v1alpha1.MeshiHost) {
	if rec.Waited == nil {
		return nil
	}
	now, message := s.r.now(), "it restarts into a fresh rescue system"
	if s.action == v1alpha1.ActionInstall {
		message = "an install runs"
	}
	message += ", asked for by " + v1alpha1.PersonText(s.op().RequestedBy)
	return func(h *v1alpha1.MeshiHost) {
		switch op := h.Status.LastOperation; {
		case h.Status.Waiting == nil:
		case rec.touched() && !tookOut(h, s.id):
			takenOut(h, op, message, v1alpha1.WaitingRunsUnknown, now)
		case !rec.touched() && tookOut(h, s.id):
			rec.stillWaits(h, op, now)
		}
	}
}

// stillWaits puts status.waiting back as it was before the operation, which did
// not restart the server.
func (rec *rescueRecord) stillWaits(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, now time.Time) {
	changeWaiting(h, rec.Waited, op, now)
	h.Status.Waiting.Since = rec.Waited.Since
}

// settled says, in the cleanup of an operation that restarted a server which
// waited in the rescue system, or asked it to shut down, once the server shows
// how the cleanup leaves it (rec.Left); until then out has the step look again.
// The rescue system stays armed for so long: a server that still starts, and
// finds it disarmed, would start from its disks. Nothing is sent to it. So it is
// after an install's jump out of the rescue system that the server waited in
// (jumped), where nothing is armed. Of a server that answers nothing the provider
// says whether it is on (dark).
func (t *rescueTrip) settled(ctx context.Context) (out stepOutcome, ok bool) {
	rec, now := t.rec, t.s.r.now()
	if rec.Waited == nil || !rec.touched() || rec.Left != "" {
		return stepOutcome{}, true
	}
	if rec.isOff() {
		rec.Left = leftOff
		return stepOutcome{}, true
	}
	since := t.leftSince()
	back := rec.Back != nil && rec.Back.SentAt != nil
	if back {
		// (a person had it started from its disks)
		since = rec.Back.SentAt
	}
	seen, key := t.look(ctx)
	over := passed(since, backLimit, now)
	switch {
	case seen == systemInRescue && (!back || passed(since, resetTakes, now)):
		rec.Left = leftRescue
		if line := hostKeyLine(key); line != rec.leftIn() {
			rec.LeftKey = line
		}
	case seen == systemDisks:
		rec.Left = leftRuns
	case seen == systemWaited && passed(since, resetTakes, now):
		rec.Left = leftWaits
	case !over:
		return t.lookAgain("waiting for the server to show which system it runs, before the rescue system is disarmed"), false
	case seen == systemUnknown:
		rec.Left = leftOther
	default:
		p, err := t.provider(ctx)
		if err != nil {
			return stepFailed(err), false
		}
		how, state, err := t.dark(ctx, p)
		if err != nil {
			return stepFailed(err), false
		}
		if rec.Left, t.told = how, state; how == leftOff && rec.Shut != nil && rec.ResetAt == nil {
			rec.Shut.Down = true // it went down after all
		}
	}
	return stepOutcome{}, true
}

// leftIn is the host key of the rescue system that the operation was seen to
// leave the server in, or that it saw there last; "" where it saw none.
func (rec *rescueRecord) leftIn() string {
	switch {
	case rec.LeftKey != "":
		return rec.LeftKey
	case rec.Rescue == nil:
		return ""
	}
	return nonEmpty(rec.Rescue.HostKeys.Image, rec.Rescue.HostKeys.Rescue)
}

// endWaited completes what takesOut wrote, as the operation ends: how it left a
// server that waited in the rescue system. went says that it did what it was
// to, and done what that is; wrote says what became of the disks where they may
// have been written, "" where not. key is the fingerprint of the account's key
// that the operation gave the rescue systems it started: a server that may be in
// one of them is known by that one's host key from now on, for the next look and
// the next operation. Nobody made it ready, so that it has no readyAt.
//
// Where nobody knows which system runs in the end, the server counts as one that
// is in the rescue system still, unless the operation sent the restart from its
// disks that somebody asked for (then=back): then that is what is open.
//
// A server that did not wait before the operation goes back to how it was, and
// status.waiting stays as it is, or absent (mayBeLeftThere), unless that does not
// hold any more: where it was
// open which system ran; after an install that wrote; after an operation that left
// the server off, which ran before (staysOff); and after an operation that
// failed, or was to start it from its disks, and left the server in a system that
// nobody knows (leftOpen, leftUnseen). That may be a rescue system, so that the
// account's password is held back there. The next operation that fails starts the
// server from its disks all the same, as any that was in use; but not one that was
// off: nobody asked for its own system. One that was asked to shut down and did not
// go off (leftStays) still runs what it ran.
//
// Whether the system on the disks shut down for the move that brought the server
// there (clean) holds on only where the server is in a rescue system in the end,
// and that system did not run in between (neverRan).
func (rec *rescueRecord) endWaited(h *v1alpha1.MeshiHost, op *v1alpha1.OperationStatus, went bool, done, wrote, key string, now time.Time) {
	w := h.Status.Waiting
	if w != nil && w.State == v1alpha1.WaitingReady && w.OperationID == op.ID {
		return // (stay wrote it, with this end)
	}
	started := false
	if w != nil && rec.Waited == nil && rec.touched() {
		// (one that went off there, and is not off again)
		started = w.WentOff && !(rec.Power == v1alpha1.PowerOff && rec.Left == "" && rec.wentBack())
		ranSince(w)
		w.WentOff = rec.offAgain() && rec.Shut != nil && rec.Shut.Before != nil
	}
	switch {
	case w == nil && !rec.mayBeLeftThere(went, wrote), rec.Waited == nil && rec.Left == leftStays:
		return
	case w == nil:
		w = &v1alpha1.HostWaiting{
			State: v1alpha1.WaitingNotThere, Since: metav1.NewTime(now), Address: nonEmpty(rec.Rescue.Address, h.Status.Addresses.IPv4), Key: key,
			By: cutBytes(op.RequestedBy, v1alpha1.MaxWaitingBy), OperationID: cutBytes(op.ID, v1alpha1.MaxWaitingOperationID),
		}
		if !rec.unplaced() && rec.Shut != nil {
			w.OwnKeys = rec.Shut.OwnKeys // (a look knows its own system by them)
		}
		h.Status.Waiting = w
	case rec.Waited == nil && rec.touched() && (w.Runs != "" || started && (!went || rec.Left != "") || op.Action == v1alpha1.ActionInstall && (went || wrote != "") || !went && rec.leftOpen() || went && rec.leftUnseen() || rec.staysOff()):
		w.State, w.Since = v1alpha1.WaitingNotThere, metav1.NewTime(now)
		w.By, w.OperationID = cutBytes(op.RequestedBy, v1alpha1.MaxWaitingBy), cutBytes(op.ID, v1alpha1.MaxWaitingOperationID)
	case rec.Waited == nil, !tookOut(h, op.ID):
		return
	}
	how := "failed"
	if cancelled(op) {
		how = "was cancelled"
	}
	failed := func(left string) string {
		return fmt.Sprintf("%s that %s asked for %s, and %s", restarts[op.Action], v1alpha1.PersonText(op.RequestedBy), how, left)
	}
	said, runs := "", v1alpha1.WaitingRuns("")
	open, since := v1alpha1.WaitingRunsUnknown, w.Since
	if rec.Power != v1alpha1.PowerOff {
		back := rec.Back != nil && rec.Back.SentAt != nil
		if back {
			since = *rec.Back.SentAt
		}
		if back || went || rec.Waited == nil {
			open = v1alpha1.WaitingRunsLeaving
		}
	}
	who := v1alpha1.PersonText(op.RequestedBy)
	switch {
	case went && rec.leftUnseen():
		// (then=back, which asks for the server's own system)
		said, runs = who+askedBack+", and nothing answers there: look at it at its provider, and check again", open
		if rec.Left == leftOther || rec.Left == leftOnUnseen {
			said = who + askedBack + ", and it runs a system that meshi does not know" + lookAtIt
		}
	case went && rec.Left == leftOff:
		said = who + askedBack + ", and " + offNow + ": switch it on"
	case went && op.Action == v1alpha1.ActionAcquireRescue && rec.Power == v1alpha1.PowerOff && rec.Left == "":
		said = who + " had it looked at in a fresh rescue system, and " + offNow + " again"
	case went:
		said = who + " " + done
	case rec.Waited != nil && (!rec.touched() || rec.Left == leftWaits):
		rec.stillWaits(h, op, now)
		return
	case wrote != "":
		said = failed(wrote)
	case rec.Left == leftRuns, rec.Left == leftUp:
		said = failed("its own system runs again")
	case rec.Left == leftOn:
		said = failed("it was off before, and its own system runs now")
	case rec.Left == "" && rec.wentBack() && rec.Power == v1alpha1.PowerOff:
		said = failed(offNow + " again")
	case rec.Left == "" && rec.wentBack():
		said = failed("it was started from its disks again")
	case rec.Left == leftRescue && !rec.leftInOwn():
		said, runs = failed("left it in a rescue system: "+notReadyThere), v1alpha1.WaitingRunsRescue
	case rec.Left == leftRescue && rec.jumped():
		said, runs = failed("left it in ump's rescue system: "+notReadyThere), v1alpha1.WaitingRunsRescue
	case rec.Left == leftRescue:
		said, runs = failed("left it in the rescue system that it had started: "+notReadyThere), v1alpha1.WaitingRunsRescue
	case rec.Left == leftOther:
		said, runs = failed("it runs a system that meshi does not know"+lookAtIt), open
	case rec.Left == leftOnUnseen:
		said, runs = failed("it was off before and is on now, with a system that meshi does not know"+lookAtIt), open
	case rec.Left == leftOff && rec.Waited != nil:
		said = failed(leftOffThere)
	case rec.staysOff():
		said = failed(offNow + ": switch it on, or try again")
	case rec.leftUnseen():
		said, runs = failed("nothing answers there: look at it at its provider, and check again"), open
	case rec.Left == leftQuiet:
		said = failed("it was started from its disks, and does not answer yet")
	default:
		said, runs = failed("nobody has seen since which system it runs: check again"), open
	}
	w.Message, w.Runs = cutBytes(said, v1alpha1.MaxWaitingMessage), runs
	if runs == v1alpha1.WaitingRunsLeaving {
		w.Since = since
	}
	if rec.Waited != nil {
		clean := rec.Waited.Clean
		if rec.Shut != nil {
			w.OwnKeys, clean = rec.shutKeys()
		}
		w.Clean, w.WentOff = nil, !went && rec.Left == leftOff
		if !went && wrote == "" && rec.neverRan() {
			w.Clean = clean
		}
	}
	if went && op.Action == v1alpha1.ActionInstall {
		w.OwnKeys, w.OwnLogins = nil, "" // that system is gone
	}
	if line := rec.leftIn(); runs != "" && line != "" && len(line) <= v1alpha1.MaxWaitingHostKey {
		w.Address, w.HostKey, w.Key, w.ReadyAt, w.ReadyFrom = nonEmpty(rec.Rescue.Address, w.Address), line, key, nil, nil
		if rec.jumped() && line == rec.Waited.HostKey {
			// nobody saw another: the one that was made ready, and that a decision
			// about the disks may hold for (hostdisks.Ends)
			w.ReadyAt, w.ReadyFrom = rec.Waited.ReadyAt.DeepCopy(), rec.Waited.ReadyFrom.DeepCopy()
		}
	}
}

// mayBeLeftThere says whether a server that never waited in the rescue system may
// be in one now, which lets the account's key in: the operation started it into
// that, or somebody else started it while that was armed, and nobody saw it leave.
// One that was asked to shut down, and that nobody is known to have started, is
// not there. An install that wrote, or may have, says itself what is to be done
// with the server.
func (rec *rescueRecord) mayBeLeftThere(went bool, wrote string) bool {
	switch {
	case rec.Rescue == nil || wrote != "":
		return false
	case rec.ResetAt == nil:
		return rec.pressed() && (rec.Left == leftOther || rec.Left == leftQuiet && rec.leftUnseen())
	}
	return rec.leftUnseen() || !went && (rec.leftOpen() || rec.Left == leftRescue)
}

// neverRan says of a server that waited in the rescue system whether it is in one
// in the end, and the system on its disks did not run since the operation began. An
// install that reset the server knows nothing of what ran before that, unless this
// was the rescue system that the server waited in: it has no shutRecord.
func (rec *rescueRecord) neverRan() bool {
	if rec.Own != nil || rec.Shut == nil && rec.ResetAt != nil && !rec.jumped() && !rec.ranThere() {
		return false
	}
	return rec.Left == leftRescue && rec.leftInOwn()
}

// leftInOwn says whether the rescue system that the server shows in the end
// (leftRescue) is one that this operation is known to have started: ump's library
// kept its host key, which it does for the provider's that let it in and for its own
// that has the word it was loaded with, or the provider reported that key as it
// armed the rescue system. Another one that runs from memory and lets the account's
// key in is most likely the same, where the operation ended before it answered. But
// somebody may have started the server from its disks meanwhile, and into a rescue
// system after that.
func (rec *rescueRecord) leftInOwn() bool {
	if rec.LeftKey == "" {
		return true
	}
	key := parseHostKey(rec.LeftKey)
	if key == nil || rec.Rescue == nil {
		return false
	}
	r := rec.Rescue.Rescue
	return r != nil && len(r.HostKeyFingerprints) > 0 && provider.CheckHostKey(r.HostKeyFingerprints, key) == nil
}

// ranInBetween says whether the system on the disks of a server that was made ready
// before may have run between that and the restart by this operation, which has a
// shutRecord. A server that answers nothing counts as one that hangs in its rescue
// system, unless it was off.
func (rec *rescueRecord) ranInBetween() bool {
	sh := rec.Shut
	return rec.Waited == nil || sh == nil || rec.pressed() || len(sh.OwnKeys) > 0 || rec.wasOff() && !rec.ranThere()
}

// ranThere says whether the server showed the rescue system that it waited in
// right before the operation armed a fresh one.
func (rec *rescueRecord) ranThere() bool {
	key := parseHostKey(rec.Rescue.HostKeys.Running)
	return key != nil && rec.waitedIn(key)
}

// offAgain says of a server that was off before the operation whether it is off
// again and the system on its disks did not run in between: the rescue system did,
// and what ran in the end was not asked to shut down.
func (rec *rescueRecord) offAgain() bool {
	return rec.Power == v1alpha1.PowerOff && rec.Left == "" && rec.wentBack() && rec.sawRescue() && rec.Own == nil && rec.Back.AskedAt == nil
}

// leftUnseen says whether the way back ended at a server of which nobody knows
// which system it runs: one that nobody could ask, or nothing that answers. One
// that was started from its disks and does not answer yet is none of them, unless
// somebody else started it: the rescue system may have been armed then.
func (rec *rescueRecord) leftUnseen() bool {
	switch rec.Left {
	case leftOther, leftOnUnseen, leftUnknown, leftMaybeOff, leftSilent:
		return true
	case leftQuiet:
		return rec.Back == nil || rec.Back.SentAt == nil
	}
	return false
}

// staysOff says of a server that did not wait before the operation whether it is off
// in the end although it was on: the provider did not take the start that meshi owes
// it, or it goes off each time that it starts.
func (rec *rescueRecord) staysOff() bool {
	return rec.Left == leftOff || rec.Left == "" && rec.owes() && rec.isOff()
}

// leftOpen says whether nobody knows which system the server runs that the
// operation restarted, or asked to shut down: leftUnseen, or the way back did not
// come to its end, so that nobody looked; not of one that is off, and that meshi
// could not start again.
func (rec *rescueRecord) leftOpen() bool {
	return rec.leftUnseen() || rec.Left == "" && !rec.wentBack() && !(rec.owes() && rec.isOff())
}

// wentBack says whether boot-back came to its end.
func (rec *rescueRecord) wentBack() bool { return rec.Back != nil && rec.Back.Done }

// waitedNote is what the message of a failed operation says of a server that
// waited in the rescue system before; "" for one that did not.
func (rec *rescueRecord) waitedNote() string {
	switch {
	case rec.Waited == nil:
		return ""
	case !rec.touched() && rec.Waited.State != v1alpha1.WaitingReady && rec.Waited.Runs != v1alpha1.WaitingRunsRescue:
		return "the server was not restarted"
	case !rec.touched():
		return "the server was not restarted, and stays in the rescue system"
	case rec.Left == leftWaits:
		return "the server still waits in the rescue system"
	case rec.Left == leftRescue && !rec.leftInOwn():
		return "the server was left in a rescue system, and not started from its disks"
	case rec.Left == leftRescue && rec.jumped():
		return "the server was left in ump's rescue system, and not started from its disks"
	case rec.Left == leftRescue:
		return "the server was left in the rescue system, and not started from its disks"
	case rec.Left == leftRuns:
		return "the server's own system runs"
	}
	return leftText(rec.Left)
}

// strictly is the patcher that has the API server refuse a field which the CRD
// in the cluster does not know, in place of dropping it.
func strictly(p patcher) patcher {
	p.c = client.WithFieldValidation(p.c, client.FieldValidation(metav1.FieldValidationStrict))
	return p
}

// oldCRD is why a write with strictly was refused.
func oldCRD(field string) string {
	return fmt.Sprintf("the MeshiHost CRD in the cluster (meshihosts.%s) is older than meshi and does not know %s; "+
		"upgrade meshi's CRDs (docs/install.md), then try again", v1alpha1.GroupVersion.Group, field)
}
