// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// The tests of an acquire-rescue that leaves the server in the rescue system
// (then=wait), and of what it and then=back do with one that waits there.

// move asks for an acquire-rescue that leaves the server there, or not.
func (d *rescueHost) move(then string) v1alpha1.OperationRequest {
	d.t.Helper()
	return d.moveHard(then, d.hard)
}

// moveHard is move, and allows the reset of a server that does not shut down
// where hard is set.
func (d *rescueHost) moveHard(then string, hard bool) v1alpha1.OperationRequest {
	d.t.Helper()
	params := map[string]string{v1alpha1.ParamThen: then}
	if hard {
		params[v1alpha1.ParamHard] = "true"
	}
	d.action = v1alpha1.ActionAcquireRescue
	return d.ask(v1alpha1.ActionAcquireRescue, params)
}

// powerings is how often the server restarted, started or went off.
func (d *rescueHost) powerings() int {
	return d.srv.Count("reset") + d.srv.Count("power-on") + d.srv.Count("power-off")
}

// goesDownLate has a system that is slow to shut down (slow) be off, once that
// time passed.
func (d *rescueHost) goesDownLate() {
	d.mu.Lock()
	due, before := !d.downAt.IsZero() && !d.clock.Now().Before(d.downAt), d.powered
	if due {
		d.downAt = time.Time{}
	}
	d.mu.Unlock()
	if due && d.powerings() == before {
		d.srv.PowerOff()
	}
}

// ignoreButton has the server's system ignore the provider's request to shut
// down, or not.
func (d *rescueHost) ignoreButton(ignores bool) {
	d.t.Helper()
	var err error
	if d.typ == cloudType {
		err = d.cloud.IgnoreButton(int64(d.server), ignores)
	} else {
		err = d.robot.IgnoreButton(d.server, ignores)
	}
	if err != nil {
		d.t.Fatal(err)
	}
}

// ownKeys are the fingerprints of the host keys of the system on the server's
// disks.
func (d *rescueHost) ownKeys() []string {
	var out []string
	for _, k := range d.srv.HostKeys(installtest.SystemRunning) {
		out = append(out, ssh.FingerprintSHA256(k))
	}
	return out
}

// sameStrings says whether both hold the same, in any order.
func sameStrings(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// waiting has the server wait in the rescue system, and forgets what that took:
// what the test counts begins after it.
func (d *rescueHost) waiting() *v1alpha1.MeshiHost {
	d.t.Helper()
	d.move(v1alpha1.ThenWait)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) {
		d.t.Fatalf("the server does not wait: %s: %s; %+v", op.State, op.Message, h.Status.Waiting)
	}
	d.expectTruth(h)
	d.seen = append(d.seen, drain(d.events)...)
	d.audit = &audit.MemoryRecorder{}
	d.mu.Lock()
	d.writes, d.requests, d.stays, d.cleanupWrite, d.commands, d.writeSteps, d.restarted = 0, 0, 0, 0, nil, nil, nil
	d.calls, d.switched, d.says = nil, nil, nil
	d.mu.Unlock()
	d.restart()
	d.clock.Add(time.Minute)
	return h
}

// inPinned says whether the server runs the rescue system that status.waiting
// is about.
func (d *rescueHost) inPinned(w *v1alpha1.HostWaiting) bool {
	pinned := parseHostKey(w.HostKey)
	return pinned != nil && d.srv.System() == installtest.SystemRescue &&
		slices.ContainsFunc(d.srv.HostKeys(installtest.SystemRescue), func(k ssh.PublicKey) bool { return sameKey(k, pinned) })
}

// expectTruth checks that what the host says of its server in the rescue system
// is so: one that waits is there, one that runs a rescue system all the same
// shows the host key that is recorded, without a word that it was ready, and one
// that left it is where the message says. Where nobody knows, a rescue system
// runs only on a server that the host does not call its own system's.
func (d *rescueHost) expectTruth(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	for end := time.Now().Add(waitTimeout); d.srv.System() == installtest.SystemBooting && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	w, runs := h.Status.Waiting, d.srv.System()
	switch {
	case w == nil:
	case v1alpha1.WaitsInRescue(h):
		if !d.inPinned(w) && (w.State != v1alpha1.WaitingNoAnswer || runs != installtest.SystemOff) {
			d.t.Errorf("the host says %s, %q, and the server runs %s", w.State, w.Message, runs)
		}
	case w.Runs == v1alpha1.WaitingRunsRescue:
		pinned := parseHostKey(w.HostKey)
		if runs != installtest.SystemRescue && runs != installtest.SystemImage ||
			!slices.ContainsFunc(d.srv.HostKeys(runs), func(k ssh.PublicKey) bool { return pinned != nil && sameKey(k, pinned) }) {
			d.t.Errorf("the host says that the server runs the rescue system with the key %q, %q, and it runs %s", w.HostKey, w.Message, runs)
		}
	case strings.Contains(w.Message, "left it in the rescue system"), strings.Contains(w.Message, "left it in ump's rescue system"):
		d.t.Errorf("the host says %q, and not that a rescue system runs there still", w.Message)
	case strings.Contains(w.Message, "own system runs"), strings.Contains(w.Message, "started it from its disks"):
		if runs != installtest.SystemRunning {
			d.t.Errorf("the host says %q, and the server runs %s", w.Message, runs)
		}
	case runs == installtest.SystemRescue || runs == installtest.SystemImage:
		// (a rescue system that somebody else started is one that meshi did
		// not see before)
		if w.Runs == "" && !strings.Contains(w.Message, "half-written") && w.Message != strangerText {
			d.t.Errorf("the host says %q, and the server runs %s", w.Message, runs)
		}
	}
	if p := d.srv.Problems(); len(p) > 0 {
		d.t.Errorf("side effects without their record before them: %q", p)
	}
}

// cleanWord is what is said of how a system shut down, in a word.
func cleanWord(clean *bool) string {
	if clean == nil {
		return "unknown"
	}
	return strconv.FormatBool(*clean)
}

// waitingHistory are the entries about the waiting, "type: message".
func waitingHistory(h *v1alpha1.MeshiHost) []string {
	var out []string
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryInRescue || e.Type == v1alpha1.HistoryLeftRescue {
			out = append(out, e.Type+": "+e.Message)
		}
	}
	return out
}

// TestAcquireRescueStays: an acquire-rescue with then=wait leaves the server in
// the rescue system, with password logins off, and says so on the host, in its
// history, as an event and in the audit log. What was read is as after any
// other, nothing else of the host changes, and the rescue system is not armed
// any more.
func TestAcquireRescueStays(t *testing.T) {
	s := needSuite(t)
	rescueCases(t, func(t *testing.T, setup rescueSetup) {
		d := s.rescueHost(t, setup)
		before := d.host()
		req := d.move(v1alpha1.ThenWait)
		if h := d.run(v1alpha1.StepStay); h.Status.Waiting != nil || d.stays != 0 {
			t.Errorf("before its last step: %+v, %d scripts", h.Status.Waiting, d.stays)
		}
		h := d.run("")
		now := d.clock.Now()
		effects, message := []string{"arm", "power-off", "power-on"}, "it waits in the rescue system"
		if setup.off {
			effects, message = []string{"arm", "power-on"}, message+", and stays on, although it was off before"
		}
		d.expectServer(installtest.SystemRescue)
		d.expectEffects(effects...)
		d.expectTruth(h)
		if d.stays != 1 {
			t.Errorf("passwords were turned off %d times", d.stays)
		}
		d.expectEnd(h, req, v1alpha1.OperationSucceeded, "acquired through the rescue system: "+hardwareSummary(h.Status.Hardware)+"; "+message, audit.OperationSucceeded, "none")
		clean, said := "true", "true"
		if setup.off {
			clean, said = "unknown", "" // nobody knows how it went off
		}
		if e := d.audit.Events()[0]; e.Details["then"] != v1alpha1.ThenWait || e.Details["hard"] != "false" || e.Details["clean"] != said || e.Details["params"] != `{"then":"wait"}` {
			t.Errorf("audit details %+v", e.Details)
		}
		w := h.Status.Waiting
		if w == nil {
			t.Fatal("the host does not say that it waits")
		}
		want := v1alpha1.HostWaiting{
			State: v1alpha1.WaitingReady, Since: metav1.NewTime(now), Message: "ready in the rescue system", By: "admin", OperationID: req.ID,
			Address: d.address, HostKey: w.HostKey, Key: d.pub.SHA256, ReadyAt: ptrTime(now),
		}
		if got := *w; !got.Since.Equal(&want.Since) || !got.ReadyAt.Equal(want.ReadyAt) || got.State != want.State || got.Message != want.Message || got.By != want.By ||
			got.OperationID != want.OperationID || got.Address != want.Address || got.Key != want.Key {
			t.Errorf("status.waiting is %+v, want %+v", got, want)
		}
		if own := d.ownKeys(); cleanWord(w.Clean) != clean || setup.off && w.OwnKeys != nil || !setup.off && !sameStrings(w.OwnKeys, own) {
			t.Errorf("status.waiting says clean: %s, and the host keys %q of the old system, which has %q", cleanWord(w.Clean), w.OwnKeys, own)
		}
		if got := waitingHistory(h); !slices.Equal(got, []string{"InRescue: ready in the rescue system"}) {
			t.Errorf("history %q", got)
		}
		if n := len(h.Status.History); h.Status.History[n-2].By != "admin" || h.Status.History[n-2].OperationID != req.ID {
			t.Errorf("history %+v", h.Status.History)
		}
		if !hasEvent(d.seen, "Normal "+EventInRescue+" ready in the rescue system") {
			t.Errorf("events %q", d.seen)
		}
		if h.Status.Phase != before.Status.Phase || h.Status.Power != v1alpha1.PowerOn || h.Status.Inspection.HostKey != before.Status.Inspection.HostKey || h.Spec.Hold != nil {
			t.Errorf("phase %s, power %s, inspection %+v, hold %+v", h.Status.Phase, h.Status.Power, h.Status.Inspection, h.Spec.Hold)
		}
		for _, c := range h.Status.Conditions {
			if !slices.ContainsFunc(before.Status.Conditions, func(b metav1.Condition) bool { return b.Type == c.Type }) &&
				c.Type != v1alpha1.ConditionInspected && c.Type != v1alpha1.ConditionDisksFree {
				t.Errorf("a new condition %+v", c)
			}
		}
		if h.Status.Disks == nil {
			t.Error("nothing is known of the disks")
		}
		d.expectNoSecrets()
		d.expectKeysListed()
	})
}

// TestAcquireRescueBackSays: without then, and with then=back, the server goes
// back as ever: nothing is run there for it to stay, nothing is written that
// says so, and the audit event tells the one from the other by its params only.
func TestAcquireRescueBackSays(t *testing.T) {
	s := needSuite(t)
	for name, params := range map[string]map[string]string{"absent": nil, "back": {v1alpha1.ParamThen: v1alpha1.ThenBack}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.ask(v1alpha1.ActionAcquireRescue, params)
			h := d.run("")
			d.expectAsBefore(false)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Step != v1alpha1.StepBootBack || slices.Contains(op.Started, v1alpha1.StepStay) {
				t.Errorf("ended %+v", op)
			}
			if h.Status.Waiting != nil || d.stays != 0 || waitingHistory(h) != nil {
				t.Errorf("waiting %+v, %d scripts, history %q", h.Status.Waiting, d.stays, waitingHistory(h))
			}
			if e := d.audit.Events()[0]; e.Details["then"] != v1alpha1.ThenBack {
				t.Errorf("audit details %+v", e.Details)
			}
		})
	}
}

// stops are where a run of an operation may be stopped: after each write of the
// host's status, at each side effect on the server, and after each request that
// the ISP carried out. first is the first write to stop after.
func (d *rescueHost) stops(first int) map[string]func(*rescueHost) {
	out := map[string]func(*rescueHost){}
	for n := first; n <= d.writes; n++ {
		out[fmt.Sprintf("after write %d", n)] = func(d *rescueHost) { d.stopWrite = n }
	}
	for n := 1; n <= d.requests; n++ {
		out[fmt.Sprintf("after request %d", n)] = func(d *rescueHost) { d.stopRequest = n }
	}
	return out
}

// lostAnswer says whether meshi stopped where it cannot know what it sent: an
// arm or a reset may have gone out, and is not sent again.
func (d *rescueHost) lostAnswer() bool {
	if d.stopRequest > 0 {
		return true
	}
	cp := d.stoppedAt
	return cp != nil && cp.Rescue != nil && cp.Rescue.Phase == install.PhaseReset && cp.Rescue.Started
}

// expectStopped checks that meshi stopped where it was to. A run whose server
// booted faster than the first one's takes fewer looks at it, and may have
// ended before that.
func (d *rescueHost) expectStopped() {
	d.t.Helper()
	if !d.stopped && d.stopWrite <= d.writes && d.stopRequest <= d.requests {
		d.t.Errorf("meshi did not stop: %d writes, %d requests", d.writes, d.requests)
	}
}

// TestAcquireRescueStayRestarts stops meshi after each write and each request of
// an acquire-rescue with then=wait; a new host controller goes on each time. The
// server ends in the rescue system, and the host says so, or it ends as it was,
// and the host says nothing: never one without the other. Nothing is sent a
// second time.
func TestAcquireRescueStayRestarts(t *testing.T) {
	s := needSuite(t)
	rescueCases(t, func(t *testing.T, setup rescueSetup) {
		d := s.rescueHost(t, setup)
		d.move(v1alpha1.ThenWait)
		d.run("")
		stops := d.stops(1)
		if len(stops) < 14 {
			t.Fatalf("%d places to stop at", len(stops))
		}
		for name, stop := range stops {
			t.Run(name, func(t *testing.T) {
				d := s.rescueHost(t, setup)
				stop(d)
				d.move(v1alpha1.ThenWait)
				h := d.run("")
				d.expectStopped()
				op := h.Status.LastOperation
				d.expectTruth(h)
				if d.stopRequest == 0 {
					// (the account's own sync lists a key whose registration
					// nobody saw the answer of)
					d.expectKeysListed()
				}
				if op.State == v1alpha1.OperationSucceeded {
					d.expectServer(installtest.SystemRescue)
					if h.Status.Waiting == nil || h.Status.Waiting.State != v1alpha1.WaitingReady || d.srv.Count("arm") != 1 || d.srv.Count("reset")+d.srv.Count("power-on") != 1 {
						t.Errorf("waiting %+v, the server saw %q", h.Status.Waiting, d.srv.Effects())
					}
					return
				}
				if !d.lostAnswer() {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectAsBefore(setup.off)
				if h.Status.Waiting != nil {
					t.Errorf("the host says %+v", h.Status.Waiting)
				}
			})
		}
	})
}

// TestAcquireRescueStayCancelled: cancelled at any step, also at the last, the
// server goes back as it was, and the host does not say that it waits. Another
// account key at the last step ends it the same way.
func TestAcquireRescueStayCancelled(t *testing.T) {
	s := needSuite(t)
	const newKey = "another key"
	rescueCases(t, func(t *testing.T, setup rescueSetup) {
		for _, at := range []string{v1alpha1.StepArmRescue, v1alpha1.StepShutDown, v1alpha1.StepEnterRescue, v1alpha1.StepCollect, v1alpha1.StepLeaveRescue, v1alpha1.StepStay, newKey} {
			t.Run("at "+at, func(t *testing.T) {
				d := s.rescueHost(t, setup)
				req := d.move(v1alpha1.ThenWait)
				msg, event := "cancelled: the request was removed while acquire-rescue ran", audit.OperationCancelled
				if at == newKey {
					d.run(v1alpha1.StepStay)
					d.setKey(d.key.Namespace, false)
					msg, event = "stay of acquire-rescue failed: the account's key changed during the operation", audit.OperationFailed
				} else {
					d.run(at)
					d.removeRequest()
				}
				h := d.run("")
				d.expectAsBefore(setup.off)
				msg += "; cleanup: done"
				if at == v1alpha1.StepEnterRescue && !setup.off {
					msg += "; the server went off, and its own system runs again"
				}
				d.expectEnd(h, req, v1alpha1.OperationFailed, msg, event, "done")
				if h.Status.Waiting != nil || d.stays != 0 {
					t.Errorf("waiting %+v, %d scripts", h.Status.Waiting, d.stays)
				}
			})
		}
	})
}

// TestAcquireRescueStayOnAnOlderCRD: on a cluster whose MeshiHost CRD predates
// status.waiting the server does not stay: nobody would know that it waits.
func TestAcquireRescueStayOnAnOlderCRD(t *testing.T) {
	old := needSuite(t).withOlderHosts(t, func(schema map[string]any) {
		status := schema["status"].(map[string]any)["properties"].(map[string]any)
		if _, ok := status["waiting"]; !ok {
			t.Fatal("the CRD has no status.waiting to take away")
		}
		delete(status, "waiting")
	})
	for _, off := range []bool{false, true} {
		t.Run(map[bool]string{false: "on", true: "off"}[off], func(t *testing.T) {
			d := old.rescueHost(t, rescueSetup{typ: robotType, off: off})
			req := d.move(v1alpha1.ThenWait)
			h := d.run("")
			d.expectAsBefore(off)
			d.expectEnd(h, req, v1alpha1.OperationFailed, "the MeshiHost CRD in the cluster (meshihosts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know status.waiting; "+
				"upgrade meshi's CRDs (docs/install.md), then try again; cleanup: done", audit.OperationFailed, "done")
			if h.Status.Waiting != nil || d.stays != 1 {
				t.Errorf("waiting %+v, %d scripts", h.Status.Waiting, d.stays)
			}
		})
	}
}

// passwordGate stands before the rescue system as the SSH server of the
// provider's does: it lets root in with the key that armed it, and with the
// password that the provider gave out too, until it is closed. It has a host key
// of its own, as Hetzner Cloud reports none.
type passwordGate struct {
	d        *rescueHost
	listener net.Listener
	signer   ssh.Signer

	mu sync.Mutex
	// closed: it takes no password any more. tried counts the passwords, and
	// users are those who logged in, with how.
	closed bool
	tried  int
	users  []string
}

// passwords puts a gate before the server's rescue system.
func (d *rescueHost) passwords() *passwordGate {
	d.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = l.Close() })
	g := &passwordGate{d: d, listener: l}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		d.t.Fatal(err)
	}
	if g.signer, err = ssh.NewSignerFromKey(key); err != nil {
		d.t.Fatal(err)
	}
	d.through(func(way dialer) dialer {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			up, err := way(ctx, network, addr)
			if err != nil || d.srv.System() != installtest.SystemRescue {
				return up, err
			}
			down, err := (&net.Dialer{}).DialContext(ctx, "tcp", l.Addr().String())
			if err != nil {
				return nil, err
			}
			served, err := l.Accept()
			if err != nil {
				return nil, err
			}
			go g.serve(served, up)
			return down, nil
		}
	})
	return g
}

func (g *passwordGate) set(closed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = closed
}

func (g *passwordGate) serve(down, up net.Conn) {
	defer down.Close()
	defer up.Close()
	account, err := ssh.ParsePrivateKey([]byte(g.d.private))
	if err != nil {
		g.d.t.Error(err)
		return
	}
	logged := func(c ssh.ConnMetadata, how string) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.users = append(g.users, c.User()+" by "+how)
	}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if c.User() != "root" || !sameKey(k, account.PublicKey()) {
			return nil, errors.New("another key")
		}
		return nil, nil
	}}
	g.mu.Lock()
	if !g.closed {
		cfg.PasswordCallback = func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			g.mu.Lock()
			g.tried++
			g.mu.Unlock()
			if given := g.d.cloud.RescuePasswords(); c.User() != "root" || len(given) == 0 || string(password) != given[len(given)-1] {
				return nil, errors.New("another password")
			}
			logged(c, "password")
			return nil, nil
		}
	}
	g.mu.Unlock()
	cfg.AddHostKey(g.signer)
	server, chans, reqs, err := ssh.NewServerConn(down, cfg)
	if err != nil {
		return
	}
	defer server.Close()
	go ssh.DiscardRequests(reqs)
	c, theirs, asked, err := ssh.NewClientConn(up, up.RemoteAddr().String(), &ssh.ClientConfig{
		User: server.User(), Auth: []ssh.AuthMethod{ssh.PublicKeys(account)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		return
	}
	behind := ssh.NewClient(c, theirs, asked)
	defer behind.Close()
	for ch := range chans {
		if out, in, err := behind.OpenChannel(ch.ChannelType(), ch.ExtraData()); err != nil {
			_ = ch.Reject(ssh.ConnectionFailed, err.Error())
		} else if near, from, err := ch.Accept(); err == nil {
			go joinChannels(near, from, out, in)
		}
	}
}

// joinChannels has a channel of a client run through to the system behind the
// gate, and closes it once that system ended it.
func joinChannels(near ssh.Channel, asked <-chan *ssh.Request, far ssh.Channel, says <-chan *ssh.Request) {
	forward := func(to ssh.Channel, reqs <-chan *ssh.Request) {
		for r := range reqs {
			ok, _ := to.SendRequest(r.Type, r.WantReply, r.Payload)
			if r.WantReply {
				_ = r.Reply(ok, nil)
			}
		}
	}
	go forward(far, asked)
	go func() {
		_, _ = io.Copy(far, near)
		_ = far.CloseWrite()
	}()
	var ended sync.WaitGroup
	ended.Go(func() { _, _ = io.Copy(near, far) })
	ended.Go(func() { _, _ = io.Copy(near.Stderr(), far.Stderr()) })
	ended.Go(func() { forward(near, says) })
	ended.Wait()
	_ = near.Close()
}

// tryPassword logs in to the server's rescue system as root with the password
// that the provider gave out last, as whoever read it could.
func (d *rescueHost) tryPassword() error {
	d.t.Helper()
	given := d.cloud.RescuePasswords()
	if len(given) == 0 {
		d.t.Fatal("the provider gave no password out")
	}
	conn, err := d.dial(context.Background(), "tcp", net.JoinHostPort(d.address, "22"))
	if err != nil {
		d.t.Fatal(err)
	}
	defer conn.Close()
	c, _, _, err := ssh.NewClientConn(conn, d.address, &ssh.ClientConfig{
		User: "root", Auth: []ssh.AuthMethod{ssh.Password(given[len(given)-1])}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err == nil {
		_ = c.Close()
	}
	return err
}

// TestStayClosesPasswords: the rescue system that a server waits in takes no
// password any more, also none that the provider gave out with it; one that
// still would, or that could not be closed, is no place to wait: the server goes
// back to its disks. meshi itself tries no password, and the one that the
// provider gave out is nowhere.
func TestStayClosesPasswords(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// answer is what the script does; stays says that the server waits.
		answer  func(*passwordGate, *installtest.Command) (int, bool)
		stays   bool
		message string
	}{
		{"closed", func(g *passwordGate, _ *installtest.Command) (int, bool) { g.set(true); return 0, true }, true, ""},
		{
			"says that it is closed", func(*passwordGate, *installtest.Command) (int, bool) { return 0, true }, false,
			"stay of acquire-rescue failed: the rescue system still takes passwords over SSH after they were turned off there, so the server cannot wait in it",
		},
		{
			"cannot be closed", func(_ *passwordGate, c *installtest.Command) (int, bool) {
				_, _ = io.WriteString(c.Stderr, "sshd still has passwordauthentication on\n")
				return 1, true
			}, false,
			"stay of acquire-rescue failed: password logins could not be turned off in the rescue system: sshd still has passwordauthentication on",
		},
		{
			"fails without a word", func(*passwordGate, *installtest.Command) (int, bool) { return 127, true }, false,
			"stay of acquire-rescue failed: password logins could not be turned off in the rescue system: exit status 127",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			g := d.passwords()
			d.stay = func(c *installtest.Command) (int, bool) { return tc.answer(g, c) }
			d.move(v1alpha1.ThenWait)
			d.run(v1alpha1.StepStay)
			if err := d.tryPassword(); err != nil {
				t.Fatalf("the rescue system takes no password before the server is to stay: %v", err)
			}
			tried := g.tried
			h := d.run("")
			op := h.Status.LastOperation
			d.expectNoSecrets()
			if g.tried != tried || slices.ContainsFunc(g.users[1:], func(u string) bool { return u != "root by password" && u != "root by key" }) {
				t.Errorf("meshi tried %d passwords; logins %q", g.tried-tried, g.users)
			}
			if tc.stays {
				if op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) || d.srv.System() != installtest.SystemRescue {
					t.Fatalf("ended %s: %s; the server runs %s", op.State, op.Message, d.srv.System())
				}
				if err := d.tryPassword(); err == nil {
					t.Error("the rescue system still lets root in with the provider's password")
				}
				return
			}
			if op.State != v1alpha1.OperationFailed || op.Message != tc.message+"; cleanup: done" || h.Status.Waiting != nil {
				t.Errorf("ended %s: %s; waiting %+v", op.State, op.Message, h.Status.Waiting)
			}
			d.expectAsBefore(false)
		})
	}
}

// TestStayChangesNoDisk: the script that turns passwords off runs only in a
// system that says that it runs from memory. In one on a disk, and in one that
// cannot tell, nothing is changed, and the server does not wait there.
func TestStayChangesNoDisk(t *testing.T) {
	s := needSuite(t)
	for name, root := range map[string]installtest.Root{"on a disk": installtest.RootOnDisk, "cannot tell": installtest.RootUnknown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.move(v1alpha1.ThenWait)
			d.run(v1alpha1.StepStay)
			d.srv.Configure(func(o *installtest.Options) { o.RescueRoot = root })
			h := d.run("")
			op := h.Status.LastOperation
			if d.stays != 0 || h.Status.Waiting != nil {
				t.Errorf("%d scripts, waiting %+v", d.stays, h.Status.Waiting)
			}
			if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "stay of acquire-rescue failed: the system that answers at "+d.address) ||
				!strings.Contains(op.Message, "so meshi changes nothing there, and the server cannot wait in it") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectAsBefore(false)
		})
	}
}

// TestStayWhileItRestarts: somebody restarts the server at its provider while it
// is to stay. meshi changes nothing in the system that runs then, and does not
// say that the server waits.
func TestStayWhileItRestarts(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	d.letIn()
	d.move(v1alpha1.ThenWait)
	d.run(v1alpha1.StepStay)
	d.srv.Reset()
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "stay of acquire-rescue failed: the server does not show the host key of its rescue system any more") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	if d.stays != 0 || h.Status.Waiting != nil {
		t.Errorf("%d scripts, waiting %+v", d.stays, h.Status.Waiting)
	}
	d.expectServer(installtest.SystemRunning)
	if n := d.srv.Count("reset"); n != 1 {
		t.Errorf("%d resets, beside the one that was somebody else's", n-1)
	}
}

// TestStayAsksAgain: a connection that ends while the server is to stay is no
// reason to take it back; the script may run twice.
func TestStayAsksAgain(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	d.stay = func(*installtest.Command) (int, bool) { return map[bool]int{true: -1, false: 0}[d.stays == 1], true }
	d.move(v1alpha1.ThenWait)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !v1alpha1.WaitsInRescue(h) || d.stays != 2 {
		t.Errorf("ended %s: %s; waiting %+v, %d scripts", op.State, op.Message, h.Status.Waiting, d.stays)
	}
	d.expectServer(installtest.SystemRescue)
}

// moveAgain are the ways in which moving a server that waits in the rescue
// system goes wrong. left is what its host says of it then: "" where it still
// waits there.
var moveAgain = []struct {
	name string
	// then is the then of the operation, for both where it is empty.
	then string
	// at is the step before which fail is called; "" as the operation is asked
	// for.
	at      string
	fail    func(*rescueHost)
	message string
	left    string
	// resets are those on the way to and from the rescue system. The server has
	// no system to shut down.
	resets int
}{
	{
		name: "the ISP refuses the arm", at: v1alpha1.StepArmRescue,
		fail: func(d *rescueHost) { d.refuse("/boot/", "/rescue") }, message: "arm-rescue of acquire-rescue failed: ",
	},
	{
		name: "the ISP refuses the reset", at: v1alpha1.StepEnterRescue,
		fail: func(d *rescueHost) { d.refuse("/reset/", "") }, message: "enter-rescue of acquire-rescue failed: ",
	},
	{
		name: "the reset does nothing",
		fail: func(d *rescueHost) {
			d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
		},
		message: "node-1 still runs the rescue system that it waited in: the reset did not restart it. Look at it at its provider, then try again", resets: 1,
	},
	{
		name: "it starts from its disks",
		fail: func(d *rescueHost) {
			d.srv.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = true })
		},
		message: "node-1 started from its own disks again, not into the rescue system", left: "failed, and its own system runs again", resets: 1,
	},
	{
		name:    "nothing answers after the reset",
		fail:    func(d *rescueHost) { d.stopEffect, d.atEffect = "reset 1", func() { d.srv.Cut(24 * time.Hour) } },
		message: "enter-rescue of acquire-rescue failed: the rescue system did not let meshi in within 15m0s", left: "failed, and nothing answers there: look at it at its provider, and check again", resets: 1,
	},
	{
		name: "the hardware cannot be read", fail: func(d *rescueHost) { d.output, d.status = "", 1 },
		message: "collect of acquire-rescue failed: ", left: "failed, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
	{
		name: "passwords cannot be turned off", then: v1alpha1.ThenWait,
		fail:    func(d *rescueHost) { d.stay = func(*installtest.Command) (int, bool) { return 1, true } },
		message: "stay of acquire-rescue failed: ", left: "failed, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
	{
		name: "the ISP refuses the reset back", then: v1alpha1.ThenBack, at: v1alpha1.StepBootBack,
		fail: func(d *rescueHost) { d.refuse("/reset/", "") }, message: "boot-back of acquire-rescue failed: resetting the server back to its disks failed: ",
		left: "failed, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
	{
		name: "the account has another key", at: v1alpha1.StepCollect, fail: func(d *rescueHost) { d.setKey(d.key.Namespace, false) },
		message: "collect of acquire-rescue failed: the account's key changed during the operation",
		left:    "failed, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
	{name: "cancelled before the arm", at: v1alpha1.StepArmRescue, fail: (*rescueHost).removeRequestOf, message: "cancelled: "},
	{name: "cancelled before the shutdown", at: v1alpha1.StepShutDown, fail: (*rescueHost).removeRequestOf, message: "cancelled: "},
	{name: "cancelled before the reset", at: v1alpha1.StepEnterRescue, fail: (*rescueHost).removeRequestOf, message: "cancelled: "},
	{
		name: "cancelled as it is armed", fail: func(d *rescueHost) { d.stopEffect, d.atEffect = "arm 2", d.withdraw }, message: "cancelled: ",
	},
	{
		name: "cancelled after the reset", fail: func(d *rescueHost) { d.stopEffect, d.atEffect = "reset 1", d.withdraw }, message: "cancelled: ",
		left: "was cancelled, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
	{
		name: "cancelled in the new one", at: v1alpha1.StepCollect, fail: (*rescueHost).removeRequestOf, message: "cancelled: ",
		left: "was cancelled, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
	{
		name: "cancelled before it stays", then: v1alpha1.ThenWait, at: v1alpha1.StepStay, fail: (*rescueHost).removeRequestOf, message: "cancelled: ",
		left: "was cancelled, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
	{
		name: "archived in the new one", at: v1alpha1.StepCollect, fail: func(d *rescueHost) { d.archive() }, message: "archived: ",
		left: "failed, and left it in the rescue system that it had started: make it ready again, or start it from its disks", resets: 1,
	},
}

// removeRequestOf is removeRequest, for a table of ways to fail.
func (d *rescueHost) removeRequestOf() { d.removeRequest() }

// refuse has the ISP refuse the next request to this path of the server.
func (d *rescueHost) refuse(before, after string) {
	d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: before + strconv.Itoa(d.server) + after, Status: http.StatusConflict, Code: "RESET_FAILED", Times: 1})
}

// TestWaitingMovedAgainFails: however a second move of a server that waits in
// the rescue system goes wrong, meshi never starts it from its disks: its old
// system stopped when it was moved there first. The host says where the server
// is, and that it waits only where it does.
func TestWaitingMovedAgainFails(t *testing.T) {
	s := needSuite(t)
	for _, tc := range moveAgain {
		for _, then := range []string{v1alpha1.ThenWait, v1alpha1.ThenBack} {
			if tc.then != "" && tc.then != then {
				continue
			}
			t.Run(tc.name+", then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType})
				before := d.waiting()
				if tc.at == "" {
					tc.fail(d)
				}
				d.move(then)
				if tc.at != "" {
					d.run(tc.at)
					tc.fail(d)
				}
				h := d.run("")
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, tc.message) {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if d.srv.Count("reset") != tc.resets || d.srv.Count("power-off") != 1 || d.srv.Count("power-on") != 1 {
					t.Errorf("the server saw %q", d.srv.Effects())
				}
				d.expectTruth(h)
				if d.srv.Armed() {
					t.Errorf("the rescue system is armed still (%v)", d.srv.Effects())
				}
				w := h.Status.Waiting
				if tc.left == "" {
					if was := before.Status.Waiting; w.State != v1alpha1.WaitingReady || w.HostKey != was.HostKey || !w.Since.Equal(&was.Since) || w.OperationID != was.OperationID || !d.inPinned(w) {
						t.Errorf("the host says %+v, before %+v; the server runs %s", w, was, d.srv.System())
					}
					return
				}
				runs := v1alpha1.WaitingRunsRescue
				switch tc.name {
				case "it starts from its disks":
					runs = ""
				case "nothing answers after the reset":
					runs = v1alpha1.WaitingRunsUnknown
				}
				if want := "a restart into the rescue system that admin asked for " + tc.left; w.State != v1alpha1.WaitingNotThere || w.Message != want || w.Runs != runs || w.OperationID != op.ID || w.By != "admin" {
					t.Errorf("the host says %+v, want %q and %q", w, want, runs)
				}
				if hist := waitingHistory(h); len(hist) != 2 || hist[1] != "LeftRescue: it restarts into a fresh rescue system, asked for by admin" {
					t.Errorf("history %q", hist)
				}
			})
		}
	}
}

// TestWaitingMovedAgain: a server that waits is moved to a fresh rescue system,
// or started from its disks, and the host says so from the write before the
// reset on.
func TestWaitingMovedAgain(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range []string{v1alpha1.ThenWait, v1alpha1.ThenBack} {
			t.Run(string(typ)+", then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				was := d.waiting().Status.Waiting
				req := d.move(then)
				d.stopEffect, d.atEffect = "reset 1", func() {
					w := d.host().Status.Waiting
					if w.State != v1alpha1.WaitingNotThere || w.Message != "it restarts into a fresh rescue system, asked for by admin" || w.Runs != v1alpha1.WaitingRunsUnknown || w.OperationID != req.ID {
						t.Errorf("at the reset the host says %+v", w)
					}
				}
				h := d.run("")
				w, op := h.Status.Waiting, h.Status.LastOperation
				if op.State != v1alpha1.OperationSucceeded || !d.stopped {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				d.expectTruth(h)
				if then == v1alpha1.ThenBack {
					d.expectServer(installtest.SystemRunning)
					if w.State != v1alpha1.WaitingNotThere || w.Message != "admin started it from its disks" || w.Runs != "" || w.By != "admin" || w.OperationID != req.ID {
						t.Errorf("the host says %+v", w)
					}
					return
				}
				d.expectServer(installtest.SystemRescue)
				if w.State != v1alpha1.WaitingReady || w.HostKey == was.HostKey || w.OperationID != req.ID || !w.Since.After(was.Since.Time) ||
					cleanWord(w.Clean) != "true" || len(w.OwnKeys) == 0 || !slices.Equal(w.OwnKeys, was.OwnKeys) {
					t.Errorf("the host says %+v, before %+v", w, was)
				}
				if want := []string{"InRescue: ready in the rescue system", "LeftRescue: it restarts into a fresh rescue system, asked for by admin", "InRescue: ready in the rescue system"}; !slices.Equal(waitingHistory(h), want) {
					t.Errorf("history %q", waitingHistory(h))
				}
			})
		}
	}
}

// TestWaitingMovedAgainRestarts stops meshi after each write and each request of
// a second move. The server is never reset more often than the operation needs,
// a failed one leaves it in no system on its disks, and the host says what
// holds.
func TestWaitingMovedAgainRestarts(t *testing.T) {
	s := needSuite(t)
	for _, then := range []string{v1alpha1.ThenWait, v1alpha1.ThenBack} {
		t.Run("then "+then, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.waiting()
			d.move(then)
			d.run("")
			for name, stop := range d.stops(1) {
				t.Run(name, func(t *testing.T) {
					d := s.rescueHost(t, rescueSetup{typ: robotType})
					d.waiting()
					stop(d)
					d.move(then)
					h := d.run("")
					op := h.Status.LastOperation
					d.expectTruth(h)
					resets := d.srv.Count("reset")
					switch {
					case !d.stopped:
						d.expectStopped()
					case op.State == v1alpha1.OperationSucceeded && then == v1alpha1.ThenWait:
						if resets != 1 || h.Status.Waiting.State != v1alpha1.WaitingReady || h.Status.Waiting.OperationID != op.ID {
							t.Errorf("the server saw %q; waiting %+v", d.srv.Effects(), h.Status.Waiting)
						}
					case op.State == v1alpha1.OperationSucceeded:
						d.expectServer(installtest.SystemRunning)
						if resets != 2 || h.Status.Waiting.Message != "admin started it from its disks" {
							t.Errorf("the server saw %q; waiting %+v", d.srv.Effects(), h.Status.Waiting)
						}
					case !d.lostAnswer():
						t.Errorf("ended %s: %s", op.State, op.Message)
					case resets > 1 || d.srv.System() != installtest.SystemRescue:
						t.Errorf("the server saw %q, and runs %s", d.srv.Effects(), d.srv.System())
					}
				})
			}
		})
	}
}

// TestWaitingSwitchedOff: a server that waited, and that somebody switched off
// at its provider since, waits no more: the operation that moves it again brings
// it back to that, off, when it fails.
func TestWaitingSwitchedOff(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	d.waiting()
	d.srv.PowerOff()
	d.output, d.status = "", 1
	d.move(v1alpha1.ThenWait)
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	d.expectServer(installtest.SystemOff)
	if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != "it was off: the rescue system went with its power" || w.By != "" {
		t.Errorf("the host says %+v", w)
	}
}

// TestStayScript runs the script with stand-ins for what it calls: it writes the
// file that sshd reads first, has the service read it, asks sshd what holds, and
// takes root's password away last. It stops at the first of these that fails.
func TestStayScript(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	const says = "passwordauthentication no\nkbdinteractiveauthentication no\npubkeyauthentication yes\n"
	stub := func(name, body string) string {
		return "#!/bin/sh\necho \"" + name + " $*\" >>\"$LOG\"\n" + body
	}
	for _, tc := range []struct {
		name string
		// programs replaces the stand-ins of these names; "" takes one away.
		programs map[string]string
		stderr   string
		calls    []string
	}{
		{"all of it", nil, "", []string{"id -u", "sshd -t", "systemctl reload ssh", "sshd -T", "usermod -p * root"}},
		{
			"the unit is sshd", map[string]string{"systemctl": "[ \"$2\" = sshd ]\n"}, "",
			[]string{"id -u", "sshd -t", "systemctl reload ssh", "systemctl reload sshd", "sshd -T", "usermod -p * root"},
		},
		{"not root", map[string]string{"id": "echo 1000\n"}, "the login is not root", []string{"id -u"}},
		{"no sshd", map[string]string{"sshd": ""}, "there is no sshd", []string{"id -u"}},
		{"a bad configuration", map[string]string{"sshd": "[ \"$1\" != -t ]\n"}, "sshd does not take its configuration", []string{"id -u", "sshd -t"}},
		{
			"no service", map[string]string{"systemctl": "exit 1\n"}, "the SSH service was not reloaded",
			[]string{"id -u", "sshd -t", "systemctl reload ssh", "systemctl reload sshd"},
		},
		{
			"passwords stay on", map[string]string{"sshd": "[ \"$1\" = -t ] || printf 'passwordauthentication yes\\nkbdinteractiveauthentication no\\n'\n"},
			"sshd still has passwordauthentication on", []string{"id -u", "sshd -t", "systemctl reload ssh", "sshd -T"},
		},
		{
			"challenges stay on", map[string]string{"sshd": "[ \"$1\" = -t ] || printf 'passwordauthentication no\\nkbdinteractiveauthentication yes\\n'\n"},
			"sshd still has kbdinteractiveauthentication on", []string{"id -u", "sshd -t", "systemctl reload ssh", "sshd -T"},
		},
		{
			"the password stays", map[string]string{"usermod": "exit 1\n"}, "the password of root was not removed",
			[]string{"id -u", "sshd -t", "systemctl reload ssh", "sshd -T", "usermod -p * root"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin, etc, log := filepath.Join(dir, "bin"), filepath.Join(dir, "etc-ssh"), filepath.Join(dir, "log")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			programs := map[string]string{"id": "echo 0\n", "sshd": "[ \"$1\" = -t ] || printf '" + strings.ReplaceAll(says, "\n", `\n`) + "'\n", "systemctl": "", "usermod": ""}
			for name, body := range tc.programs {
				programs[name] = body
			}
			for name, body := range programs {
				if gone, ok := tc.programs[name]; ok && gone == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(bin, name), []byte(stub(name, body)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.Replace(stayScript, "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "PATH="+bin+":/usr/bin:/bin", 1)
			script = strings.ReplaceAll(script, "/etc/ssh/", etc+"/")
			if strings.Contains(script, "/etc/ssh/") || !strings.Contains(script, bin) {
				t.Fatal("the script is not the one that this test knows")
			}
			if tc.name == "no sshd" {
				// (a machine that runs the tests may have one)
				script = strings.Replace(script, ":/usr/bin:/bin", ":"+filepath.Join(dir, "few"), 1)
				few := filepath.Join(dir, "few")
				if err := os.Mkdir(few, 0o755); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"mkdir", "sh"} {
					at, err := exec.LookPath(name)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(at, filepath.Join(few, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			var stderr bytes.Buffer
			cmd := exec.CommandContext(t.Context(), "sh", "-s", "--", "stay")
			cmd.Env, cmd.Stdin, cmd.Stderr = append(os.Environ(), "LOG="+log), strings.NewReader(script), &stderr
			err := cmd.Run()
			if (err == nil) != (tc.stderr == "") || strings.TrimSpace(stderr.String()) != tc.stderr {
				t.Errorf("it ended %v, %q", err, stderr.String())
			}
			calls, _ := os.ReadFile(log)
			if got := strings.Split(strings.TrimSpace(string(calls)), "\n"); !slices.Equal(got, tc.calls) {
				t.Errorf("it called %q, want %q", got, tc.calls)
			}
			conf, err := os.ReadFile(filepath.Join(etc, "sshd_config.d", "00-meshi.conf"))
			if tc.name == "not root" {
				if err == nil {
					t.Errorf("it wrote %q", conf)
				}
			} else if string(conf) != "PasswordAuthentication no\nKbdInteractiveAuthentication no\n" {
				t.Errorf("it wrote %q (%v)", conf, err)
			}
		})
	}
	if lines := strings.Split(stayScript, "\n"); slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "/dev/") && !strings.Contains(l, "/dev/null") || strings.Contains(l, "mount") || strings.Contains(l, "chroot")
	}) {
		t.Error("the script names a disk or a mount")
	}
}
