// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The tests of the clean shutdown before a server starts into the rescue
// system: what is asked of the provider and when, how the operation ends where
// the server does not go down, and that no server which ran stays off.

// What a request to the provider does to a server (switchedBy).
const (
	pressed     = "press" // its system is asked to shut down
	started     = "start"
	wasReset    = "reset"
	wasCut      = "cut" // off, at once
	wasRebooted = "reboot"
)

// switchedBy is what a request asks for that switches a server, "" for any
// other one. ran is what the server ran: Robot has one press for a server that
// is on and for one that is off.
func switchedBy(req *http.Request, ran string) string {
	if req.Method != http.MethodPost {
		return ""
	}
	if !strings.HasPrefix(req.URL.Path, "/reset/") {
		return map[string]string{"shutdown": pressed, "poweron": started, "reset": wasReset, "poweroff": wasCut, "reboot": wasRebooted}[req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]]
	}
	raw, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(raw))
	form, _ := url.ParseQuery(string(raw))
	switch kind := form.Get("type"); {
	case kind == "power" && ran == installtest.SystemOff:
		return started
	case kind == "power":
		return pressed
	case kind == "power_long":
		return wasCut
	case kind == "sw":
		return wasRebooted
	}
	return wasReset
}

// expectSwitched checks what the provider was asked to do with the server, in
// order, each with what the server ran then: "press: running".
func (d *rescueHost) expectSwitched(want ...string) {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Equal(d.switched, want) {
		d.t.Errorf("the provider was asked for %q, want %q", d.switched, want)
	}
}

// expectSpared checks that the system on the server's disks was only ever asked
// to shut down, and that once: never reset, never cut off. A server that was off
// was only ever started.
func (d *rescueHost) expectSpared() {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	presses := 0
	for _, s := range d.switched {
		switch what, ran, _ := strings.Cut(s, ": "); {
		case what == pressed && ran == installtest.SystemRunning:
			presses++
		case ran == installtest.SystemRunning, ran == installtest.SystemOff && what != started:
			d.t.Errorf("the provider was asked for a %s of a server that is %s: %q", what, ran, d.switched)
		}
	}
	if presses > 1 {
		d.t.Errorf("the server's system was asked to shut down %d times: %q", presses, d.switched)
	}
}

// expectNotSaid checks that no message and no line of the progress says that the
// server starts from its disks: that is said of one that answered.
func (d *rescueHost) expectNotSaid(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	d.mu.Lock()
	said := append([]string{h.Status.LastOperation.Message}, d.says...)
	d.mu.Unlock()
	for _, s := range said {
		if strings.Contains(s, "starts from its disks") {
			d.t.Errorf("meshi said %q of a server that did not answer", s)
		}
	}
}

// askedFor counts the requests of this method to the provider about the
// server's power.
func (d *rescueHost) askedFor(method string) int {
	path := fmt.Sprintf("%s /servers/%d", method, d.server)
	if d.robot != nil {
		path = fmt.Sprintf("%s /reset/%d", method, d.server)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if c == path || strings.HasSuffix(c, strings.TrimPrefix(path, method+" ")) && strings.HasPrefix(c, method+" ") {
			n++
		}
	}
	return n
}

// sincePress has the operation go on to its end, and calls do once the
// server's system was asked to shut down that long ago.
func (d *rescueHost) sincePress(wait time.Duration, do func()) *v1alpha1.MeshiHost {
	d.t.Helper()
	done := false
	h := d.until("", func(h *v1alpha1.MeshiHost) bool {
		if sh := recordOf(h).Shut; !done && sh != nil && sh.PressedAt != nil && passed(sh.PressedAt, wait, d.clock.Now()) {
			done = true
			do()
		}
		return false
	})
	if !done {
		d.t.Errorf("the operation ended before %s after the request to shut down: %s", wait, h.Status.LastOperation.Message)
	}
	return h
}

// decideErase has a person decide that what the last look found may be erased.
func (d *rescueHost) decideErase() {
	d.t.Helper()
	d.decideEraseOf(inspecttest.DisksOldSystem)
}

func (d *rescueHost) decideEraseOf(disks string) {
	d.t.Helper()
	survey, err := inspecttest.SurveyOf(disks)
	if err != nil {
		d.t.Fatal(err)
	}
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
	d.keepSurvey()
	d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
}

// blank has the last look have found empty disks.
func blank(h *v1alpha1.MeshiHost) {
	at := *h.Status.Inspection.LastInspected
	h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksBlank, Sentence: "all disks look empty", Count: 2, At: &at}
}

// thens are what becomes of a server that was moved.
var thens = []string{v1alpha1.ThenWait, v1alpha1.ThenBack}

// TestShutDown: a server whose system takes three minutes to shut down. It is
// asked once, with the provider's button, and started into the rescue system
// once the provider says that it is off: nothing is reset. While its system
// answers the provider is asked nothing.
func TestShutDown(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			t.Run(string(typ)+", then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.ignoreButton(true)
				req := d.move(then)
				d.run(v1alpha1.StepShutDown)
				d.expectEffects("arm")
				d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
				d.mu.Lock()
				before := d.requests
				d.mu.Unlock()
				h := d.sincePress(3*time.Minute, func() {
					d.mu.Lock()
					asked := slices.Clone(d.calls[len(d.calls)-(d.requests-before):])
					d.mu.Unlock()
					if len(asked) > 0 {
						t.Errorf("%d requests to the ISP while the server answered: %q", len(asked), asked)
					}
					d.srv.PowerOff()
				})
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				want := []string{"press: running", "start: off"}
				if then == v1alpha1.ThenBack {
					want = append(want, "reset: rescue")
					d.expectServer(installtest.SystemRunning)
				} else {
					d.expectServer(installtest.SystemRescue)
					if w := h.Status.Waiting; cleanWord(w.Clean) != "true" || !sameStrings(w.OwnKeys, d.ownKeys()) {
						t.Errorf("the host says %+v", w)
					}
				}
				d.expectSwitched(want...)
				d.expectSpared()
				e := d.audit.Events()[0]
				if e.Event != audit.OperationSucceeded || e.Details["operationID"] != req.ID || e.Details["then"] != then || e.Details["hard"] != "false" || e.Details["clean"] != "true" {
					t.Errorf("audit event %+v", e)
				}
				d.expectNoSecrets()
			})
		}
	}
}

// TestShutDownIgnored: a server whose system takes no notice of the request
// keeps running. The operation ends after 15 minutes and says what a person can
// do, and its cleanup watches the server until 30 minutes after the request. With
// the leave to reset it the next one goes through.
func TestShutDownIgnored(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			t.Run(string(typ)+", then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				before := d.host()
				d.ignoreButton(true)
				req := d.move(then)
				h := d.until("the cleanup", func(h *v1alpha1.MeshiHost) bool { return h.Status.LastOperation.Cleanup != nil })
				at := recordOf(h).Shut.PressedAt.Time
				const asked, advice = "node-1 was asked to shut down, and still ran 15 minutes later", ". Shut it down yourself and try again, or allow the reset"
				if says, want := h.Status.LastOperation.Cleanup.Message, asked+". It may still go down: meshi watches it until "+at.Add(watchLimit).UTC().Format("15:04")+
					" UTC and starts it again if it does"+advice; says != want {
					t.Errorf("while meshi watches the server the operation says %q, want %q", says, want)
				}
				if took := d.clock.Now().Sub(at); took < shutLimit || took > shutLimit+time.Minute {
					t.Errorf("the operation gave up %s after the request", took)
				}
				h = d.run("")
				if took := d.clock.Now().Sub(at); took < watchLimit || took > watchLimit+time.Minute {
					t.Errorf("the server was watched until %s after the request", took)
				}
				d.expectServer(installtest.SystemRunning)
				d.expectEffects("arm", "disarm")
				d.expectSwitched("press: running")
				d.expectEnd(h, req, v1alpha1.OperationFailed, asked+advice+"; cleanup: done; the server did not go off, and runs on: "+
					"meshi does not watch it any more, so whoever shuts it down now starts it as well, or tries again", audit.OperationFailed, "done")
				if e := d.audit.Events()[0]; e.Details["hard"] != "false" || e.Details["clean"] != "" {
					t.Errorf("audit details %+v", e.Details)
				}
				if h.Status.Waiting != nil || h.Status.Phase != before.Status.Phase || h.Status.Power != v1alpha1.PowerOn {
					t.Errorf("waiting %+v, phase %s, power %s", h.Status.Waiting, h.Status.Phase, h.Status.Power)
				}
				d.expectNotSaid(h)

				d.clock.Add(time.Minute)
				d.moveHard(then, true)
				if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Errorf("with the leave to reset it: %s: %s", op.State, op.Message)
				}
			})
		}
	}
}

// TestShutDownLate: the server goes off late. Within 15 minutes the operation
// goes on; after that its cleanup starts the server from its disks again, until
// 30 minutes after the request.
func TestShutDownLate(t *testing.T) {
	s := needSuite(t)
	for i, tc := range []struct {
		after time.Duration
		goes  bool
	}{{10 * time.Minute, true}, {shutLimit - rescueLook, true}, {20 * time.Minute, false}, {watchLimit - time.Minute, false}} {
		for _, then := range thens {
			typ := bothTypes[i%2]
			t.Run(fmt.Sprintf("%s after %s, then %s", typ, tc.after, then), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.ignoreButton(true)
				d.move(then)
				h := d.sincePress(tc.after, d.srv.PowerOff)
				op := h.Status.LastOperation
				d.expectSpared()
				if tc.goes {
					if op.State != v1alpha1.OperationSucceeded {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					return
				}
				d.expectServer(installtest.SystemRunning)
				d.expectSwitched("press: running", "start: off")
				d.expectEffects("arm", "disarm", "power-off", "power-on")
				if want := "node-1 was asked to shut down, and still ran 15 minutes later. Shut it down yourself and try again, or allow the reset; " +
					"cleanup: done; the server went off, and its own system runs again"; op.State != v1alpha1.OperationFailed || op.Message != want {
					t.Errorf("ended %s: %s; want %s", op.State, op.Message, want)
				}
				if h.Status.Waiting != nil || h.Status.Power != v1alpha1.PowerOn {
					t.Errorf("waiting %+v, power %s", h.Status.Waiting, h.Status.Power)
				}
			})
		}
	}
}

// TestShutDownLateSilent: a server that the cleanup starts again and that
// answers nothing then: nobody says that it starts from its disks. One that the
// provider calls off once more is started once more.
func TestShutDownLateSilent(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, off again: %t", typ, again), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				silent := d.silence()
				d.ignoreButton(true)
				d.move(v1alpha1.ThenBack)
				if again {
					d.afterEffect("power-on 1", d.srv.PowerOff)
				}
				h := d.sincePress(20*time.Minute, func() {
					silent.Store(true)
					d.srv.PowerOff()
				})
				want := []string{"press: running", "start: off"}
				if again {
					want = append(want, "start: off")
				}
				d.expectSwitched(want...)
				d.expectServer(installtest.SystemRunning)
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; the server was started from its disks, and does not answer yet") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectNotSaid(h)
			})
		}
	}
}

// mayBeReset are the ways in which a person lets a server be reset that does not
// shut down.
var mayBeReset = map[string]struct {
	hard   bool
	decide func(*rescueHost)
}{
	"with hard":                       {hard: true},
	"what the look found may go":      {decide: (*rescueHost).decideErase},
	"whatever is on its disks may go": {decide: func(d *rescueHost) { d.decideBlind(umpdisks.AllowAnything) }},
}

// decideBlind has a person decide without a look.
func (d *rescueHost) decideBlind(allow string) {
	d.t.Helper()
	made, plan := hostdisks.Make(nil, umpdisks.Wish{Way: umpdisks.WayErase, Allow: allow}, umpdisks.Machine{})
	if made == nil {
		d.t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(made)
	if err != nil {
		d.t.Fatal(err)
	}
	d.keepSurvey()
	now := d.clock.Now()
	d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
		k.Spec.Decision = &v1alpha1.DiskDecision{
			Text: text, Hash: made.Hash(), Source: v1alpha1.DecisionByPerson, By: "user:anna", At: metav1.NewTime(now), Expires: hostdisks.Expires(made, now),
		}
	})
}

// TestShutDownHard: a server that takes no notice is reset 5 minutes after the
// request where a person allowed that, or decided that everything on its disks
// may go. The host does not say that it was shut down cleanly.
func TestShutDownHard(t *testing.T) {
	s := needSuite(t)
	for name, may := range mayBeReset {
		for i, then := range thens {
			for _, silent := range []bool{false, true} {
				typ := bothTypes[i]
				t.Run(fmt.Sprintf("%s, %s, then %s, silent: %t", typ, name, then, silent), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					if may.decide != nil {
						may.decide(d)
					}
					quiet := d.silence()
					d.ignoreButton(true)
					d.moveHard(then, may.hard)
					h := d.until("the end of the shutdown", func(h *v1alpha1.MeshiHost) bool {
						sh := recordOf(h).Shut
						quiet.Store(silent && sh != nil && sh.PressedAt != nil && sh.Reset == "")
						return sh != nil && sh.Reset != ""
					})
					if took := d.clock.Now().Sub(recordOf(h).Shut.PressedAt.Time); took < hardAfter || took > hardAfter+time.Minute {
						t.Errorf("the server is reset %s after the request", took)
					}
					h = d.run("")
					op := h.Status.LastOperation
					if op.State != v1alpha1.OperationSucceeded {
						t.Fatalf("ended %s: %s", op.State, op.Message)
					}
					want := []string{"press: running", "reset: running"}
					if then == v1alpha1.ThenBack {
						want = append(want, "reset: rescue")
					} else if w := h.Status.Waiting; cleanWord(w.Clean) != "false" || !sameStrings(w.OwnKeys, d.ownKeys()) {
						t.Errorf("the host says %+v", w)
					}
					d.expectSwitched(want...)
					if e := d.audit.Events()[0]; e.Details["hard"] != fmt.Sprint(may.hard) || e.Details["clean"] != "false" {
						t.Errorf("audit details %+v", e.Details)
					}
				})
			}
		}
	}
}

// TestShutDownResetLost: a server that takes no notice may be reset, and meshi
// stops right before the reset goes out. Its system shuts down in the end, and
// somebody starts the server, into the rescue system that is armed. Nobody knows
// whether the reset cut that system off, so that meshi does not say it did.
func TestShutDownResetLost(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			d.withData()
			d.ignoreButton(true)
			d.stopRecord = func(cp *rescueAcquisition) bool {
				return cp.Rescue != nil && cp.Rescue.Phase == install.PhaseReset && cp.Rescue.Started
			}
			d.moveHard(v1alpha1.ThenWait, true)
			d.until("the stop", func(*v1alpha1.MeshiHost) bool { return d.stopped })
			d.srv.PowerOff()
			d.srv.PowerOn()
			d.awaitBoot()
			h := d.run("")
			d.expectSwitched("press: running")
			if op, w := h.Status.LastOperation, h.Status.Waiting; op.State != v1alpha1.OperationSucceeded || cleanWord(w.Clean) != "unknown" || !sameStrings(w.OwnKeys, d.ownKeys()) {
				t.Errorf("ended %s: %s; the host says %+v, clean: %s", op.State, op.Message, w, cleanWord(w.Clean))
			}
			if e := d.audit.Events()[0]; e.Details["clean"] != "" {
				t.Errorf("audit details %+v", e.Details)
			}
		})
	}
}

// TestShutDownNotHarmless: these decisions do not let the server's system be cut
// off: they are about disks without that system.
func TestShutDownNotHarmless(t *testing.T) {
	s := needSuite(t)
	for name, decide := range map[string]func(*rescueHost){
		"an old system may go": func(d *rescueHost) { d.decideBlind(umpdisks.AllowOldSystem) },
		"empty disks":          func(d *rescueHost) { d.decideBlind(umpdisks.AllowBlank) },
		"the disks look empty": func(d *rescueHost) { d.setStatus(blank) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: cloudType})
			decide(d)
			d.ignoreButton(true)
			d.move(v1alpha1.ThenWait)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "node-1 was asked to shut down, and still ran 15 minutes later. ") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectSwitched("press: running")
			d.expectServer(installtest.SystemRunning)
		})
	}
}

// TestShutDownDecisionRunsOut: a person decided that everything on the disks may
// go, and that decision would run out while the server shuts down. It holds on
// while the server is moved to wait in the rescue system, as it does there, so that
// the server may be reset. Where it goes back to its disks, the decision ends, and
// nothing cuts the system on them off.
func TestShutDownDecisionRunsOut(t *testing.T) {
	s := needSuite(t)
	for i, then := range thens {
		t.Run(then, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: bothTypes[i]})
			// (the look in the rescue system finds what was decided about)
			found := strings.Replace(inspecttest.DisksOldSystem, "mode\trunning\n", "mode\trescue\n", 1)
			d.disks = &found
			d.decideErase()
			d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision.Expires = ptrTime(d.clock.Now().Add(hardAfter / 2)) })
			d.ignoreButton(true)
			d.move(then)
			h := d.run("")
			op, free := h.Status.LastOperation, hostdisks.Free(h, d.s.hostDisks(t, d.key), d.clock.Now()).Reason
			if then == v1alpha1.ThenWait {
				d.expectSwitched("press: running", "reset: running")
				if op.State != v1alpha1.OperationSucceeded || free != v1alpha1.DisksFreeDecided {
					t.Errorf("ended %s: %s; the disks: %s", op.State, op.Message, free)
				}
				return
			}
			d.expectSwitched("press: running")
			d.expectServer(installtest.SystemRunning)
			if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "node-1 was asked to shut down, and still ran 15 minutes later. ") || free != v1alpha1.DisksFreeRunOut {
				t.Errorf("ended %s: %s; the disks: %s", op.State, op.Message, free)
			}
		})
	}
}

// TestLookDue: how often the provider is asked for the power of a server that
// answers nothing after it was asked to shut down: Hetzner Cloud every 30 seconds,
// and Robot, which counts the requests, only a few times so. Both are asked right at
// the end of each limit.
func TestLookDue(t *testing.T) {
	press := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		typ  v1alpha1.ProviderType
		want int
	}{{cloudType, 60}, {robotType, quickLooks + 6}} {
		trip := &rescueTrip{
			s:   &stepRun{account: &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Type: tt.typ}}},
			rec: &rescueRecord{Shut: &shutRecord{PressedAt: ptrTime(press)}},
		}
		looks := map[time.Duration]bool{}
		for after := powerLook; after <= watchLimit; after += 15 * time.Second {
			if now := press.Add(after); trip.lookDue(now) {
				looks[after] = true
				trip.rec.Shut.PowerAt = ptrTime(now)
				trip.rec.Shut.Looks++
			}
		}
		if len(looks) != tt.want || !looks[powerLook] || !looks[hardAfter] || !looks[shutLimit] || !looks[watchLimit] {
			t.Errorf("%s: %d looks: %v; want %d", tt.typ, len(looks), looks, tt.want)
		}
	}
}

// TestShutDownSilent: the server answers nothing any more after the request, and
// the provider says that it is on: it may still write. Nobody resets it, and the
// provider is asked for its power every 30 seconds at most. Once it goes off, it
// is started.
func TestShutDownSilent(t *testing.T) {
	s := needSuite(t)
	for i, off := range []time.Duration{0, 12 * time.Minute, 20 * time.Minute} {
		for _, then := range thens {
			typ := bothTypes[i%2]
			t.Run(fmt.Sprintf("%s, off after %s, then %s", typ, off, then), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.ignoreButton(true)
				quiet := d.silence()
				d.move(then)
				d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
				quiet.Store(true)
				at, asked := d.clock.Now(), d.askedFor(http.MethodGet)
				var h *v1alpha1.MeshiHost
				if off > 0 {
					h = d.sincePress(off, func() { d.srv.PowerOff(); quiet.Store(false) })
				} else {
					h = d.run("")
				}
				op := h.Status.LastOperation
				if n, most := d.askedFor(http.MethodGet)-asked, int(d.clock.Now().Sub(at)/powerLook)+8; n > most {
					t.Errorf("the provider was asked for the power %d times in %s", n, d.clock.Now().Sub(at))
				}
				d.expectSpared()
				switch {
				case off == 0:
					d.expectSwitched("press: running")
					if !strings.HasPrefix(op.Message, "node-1 was asked to shut down, and still ran 15 minutes later. ") || !strings.HasSuffix(op.Message, "; "+leftText(leftStays)) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					d.expectNotSaid(h)
				case off < shutLimit:
					if op.State != v1alpha1.OperationSucceeded {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
				default:
					d.expectSwitched("press: running", "start: off")
					d.expectServer(installtest.SystemRunning)
					if !strings.HasSuffix(op.Message, "; the server went off, and its own system runs again") {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
				}
			})
		}
	}
}

// TestShutDownPowerUnknown: Robot does not tell the power of some servers.
// Nobody could follow a shutdown there, and a server that went off by it would
// not come back with a reset: nothing is armed and nothing is sent, unless a
// person allowed the reset, or nothing runs there that it could cut off.
func TestShutDownPowerUnknown(t *testing.T) {
	s := needSuite(t)
	unknown := func(d *rescueHost) {
		d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = true })
	}
	const refused = "the provider does not say whether node-1 is on, so meshi cannot see whether its system shuts down: nothing was armed, and the server runs on. " +
		"Allow the reset, which loses what that system has not written yet, or decide first that everything on its disks may be erased"
	for _, then := range thens {
		t.Run("then "+then, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			unknown(d)
			req := d.move(then)
			h := d.run("")
			d.expectEnd(h, req, v1alpha1.OperationFailed, refused+"; cleanup: done", audit.OperationFailed, "done")
			d.expectEffects()
			d.expectSwitched()
			if e := d.audit.Events()[0]; e.Details["clean"] != "" {
				t.Errorf("audit details %+v", e.Details)
			}
		})
		for name, may := range mayBeReset {
			t.Run(name+", then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: robotType})
				unknown(d)
				if may.decide != nil {
					may.decide(d)
				}
				begun := d.clock.Now()
				d.moveHard(then, may.hard)
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				if took := d.clock.Now().Sub(begun); took > 3*time.Minute {
					t.Errorf("it took %s", took)
				}
				want := []string{"reset: running"}
				if then == v1alpha1.ThenBack {
					want = append(want, "reset: rescue")
				} else if w := h.Status.Waiting; cleanWord(w.Clean) != "false" || !sameStrings(w.OwnKeys, d.ownKeys()) {
					t.Errorf("the host says %+v", w)
				}
				d.expectSwitched(want...)
			})
		}
		t.Run("it waits in the rescue system, then "+then, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			d.waiting()
			unknown(d)
			d.move(then)
			if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
		})
	}
	t.Run("it is not told any more after the request", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		quiet := d.silence()
		d.ignoreButton(true)
		d.move(v1alpha1.ThenBack)
		h := d.sincePress(time.Minute, func() { quiet.Store(true); unknown(d) })
		if op := h.Status.LastOperation; !strings.HasPrefix(op.Message, "node-1 was asked to shut down, answered nothing 15 minutes later, and the provider did not say whether it was off. Shut it down yourself and ") ||
			!strings.HasSuffix(op.Message, "; cleanup: done; "+leftText(leftMaybeOff)) {
			t.Errorf("ended %s: %s", op.State, op.Message)
		}
		d.expectSwitched("press: running")
		d.expectNotSaid(h)
	})
}

// TestShutDownBlank: a server that answers nothing, and whose disks looked empty,
// has no system to shut down: it is reset at once, also where the provider does
// not tell its power. One that answers was installed since: its system is asked. So
// is one that answers nothing, where meshi's installer ran since: whether that
// install went through or not, a system may run there that lets nobody in.
func TestShutDownBlank(t *testing.T) {
	s := needSuite(t)
	installed := func(state v1alpha1.InstallState, after time.Duration) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			blank(h)
			h.Status.Installs = []v1alpha1.HostInstall{{
				OperationID: "op-1", Profile: installProfile, ProfileSource: v1alpha1.ProfilePublished, Hostname: "web-01",
				StartedAt: ptrTime(h.Status.Disks.At.Add(after)), State: state,
			}}
		}
	}
	for name, tc := range map[string]struct {
		host                    func(*v1alpha1.MeshiHost)
		answers, unknown, fails bool
		want                    []string
	}{
		"it answers nothing, and an install went through since":    {host: installed(v1alpha1.InstallSucceeded, time.Minute), want: []string{"press: running", "start: off"}},
		"it answers nothing, and an install failed since":          {host: installed(v1alpha1.InstallFailed, 0), want: []string{"press: running", "start: off"}},
		"it answers nothing, and an install failed before it":      {host: installed(v1alpha1.InstallFailed, -time.Minute), want: []string{"reset: running"}},
		"its power is not told, and an install went through since": {host: installed(v1alpha1.InstallSucceeded, time.Minute), unknown: true, fails: true},
		"it answers nothing":                            {want: []string{"reset: running"}},
		"it answers nothing, and its power is not told": {unknown: true, want: []string{"reset: running"}},
		"something answers":                             {answers: true, want: []string{"press: running", "start: off"}},
		"something answers, and its power is not told":  {answers: true, unknown: true, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if tc.host == nil {
				tc.host = blank
			}
			d := s.rescueHost(t, rescueSetup{typ: robotType, host: tc.host})
			quiet := d.silence()
			quiet.Store(!tc.answers)
			if tc.unknown {
				d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = true })
			}
			d.stopEffect, d.atEffect = "reset 1 or power-on 1", func() { quiet.Store(false) }
			d.move(v1alpha1.ThenWait)
			h := d.run("")
			if op := h.Status.LastOperation; (op.State == v1alpha1.OperationFailed) != tc.fails {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectSwitched(tc.want...)
			if w := h.Status.Waiting; w != nil && cleanWord(w.Clean) != map[bool]string{true: "true", false: "unknown"}[slices.Contains(tc.want, "press: running")] {
				t.Errorf("the host says %+v", w)
			}
		})
	}
}

// TestShutDownMeanwhile: somebody switches the server at its provider between the
// look at its power and the shutdown, or while meshi waits for it.
func TestShutDownMeanwhile(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			t.Run(string(typ)+", switched off, then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.move(then)
				d.run(v1alpha1.StepShutDown)
				d.srv.PowerOff()
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				d.mu.Lock()
				if d.switched[0] != "start: off" || slices.Contains(d.switched, "press: running") {
					t.Errorf("the provider was asked for %q", d.switched)
				}
				d.mu.Unlock()
				if then == v1alpha1.ThenWait {
					d.expectServer(installtest.SystemRescue)
					return
				}
				d.expectServer(installtest.SystemOff)
			})
			t.Run(string(typ)+", switched on, then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ, off: true})
				d.move(then)
				d.run(v1alpha1.StepShutDown)
				d.srv.PowerOn()
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				d.mu.Lock()
				if slices.ContainsFunc(d.switched, func(s string) bool { return strings.HasPrefix(s, "start") || strings.HasPrefix(s, "reset: running") }) {
					t.Errorf("the provider was asked for %q", d.switched)
				}
				d.mu.Unlock()
				if w := h.Status.Waiting; then == v1alpha1.ThenWait && w.Clean != nil {
					t.Errorf("the host says %+v: nobody saw the server off before that start", w)
				}
			})
			// (its next start is the armed rescue system's)
			t.Run(string(typ)+", restarted instead, then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.ignoreButton(true)
				d.move(then)
				h := d.sincePress(time.Minute, d.srv.Reset)
				op := h.Status.LastOperation
				if op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				want := []string{"press: running"}
				if then == v1alpha1.ThenBack {
					want = append(want, "reset: rescue")
				} else if w := h.Status.Waiting; cleanWord(w.Clean) != "unknown" || !sameStrings(w.OwnKeys, d.ownKeys()) {
					t.Errorf("the host says %+v", w)
				}
				d.expectSwitched(want...)
			})
		}
	}
	t.Run("restarted while the cleanup watches it", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		d.ignoreButton(true)
		d.move(v1alpha1.ThenWait)
		h := d.sincePress(20*time.Minute, d.srv.Reset)
		d.expectServer(installtest.SystemRunning)
		d.expectSwitched("press: running")
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || h.Status.Waiting != nil {
			t.Errorf("ended %s: %s; waiting %+v", op.State, op.Message, h.Status.Waiting)
		}
	})
	t.Run("the leave to reset it goes before the reset", func(t *testing.T) {
		t.Parallel()
		d := s.rescueHost(t, rescueSetup{typ: robotType})
		d.decideErase()
		d.ignoreButton(true)
		d.move(v1alpha1.ThenBack)
		d.run(v1alpha1.StepEnterRescue)
		d.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision = nil })
		h := d.run("")
		d.expectServer(installtest.SystemRunning)
		d.expectSwitched("press: running")
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "node-1 was asked to shut down, and still ran 15 minutes later. ") {
			t.Errorf("ended %s: %s", op.State, op.Message)
		}
	})
}

// itsLimit is the refusal that a provider goes on with: it takes no requests for
// an hour.
const itsLimit = "its rate limit"

// refusals are what a provider answers that does not do what it is asked.
var refusals = map[string]map[v1alpha1.ProviderType]fakeAnswer{
	"no":              {robotType: {http.StatusConflict, "CONFLICT"}, cloudType: {http.StatusUnprocessableEntity, "unsupported_error"}},
	itsLimit:          {robotType: {http.StatusForbidden, "RATE_LIMIT_EXCEEDED"}, cloudType: {http.StatusTooManyRequests, "rate_limit_exceeded"}},
	"a gateway's 502": {robotType: {http.StatusBadGateway, "ERROR"}, cloudType: {http.StatusBadGateway, "server_error"}},
}

// fakeAnswer is an error in place of what the provider would answer.
type fakeAnswer struct {
	status int
	code   string
}

// write sends it as this provider does.
func (a *fakeAnswer) write(w http.ResponseWriter, typ v1alpha1.ProviderType) {
	about := map[string]any{"code": a.code, "message": "not now"}
	if typ == robotType {
		about["status"] = a.status
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": about})
}

// refused is what the provider answers in place of doing what the next request
// asks for; nil where it does that. A refused request counts.
func (d *rescueHost) refused() *fakeAnswer {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refuses == nil {
		return nil
	}
	answer := d.refuses(d.requests + 1)
	if answer != nil {
		d.requests++
	}
	return answer
}

// TestShutDownRefused: the provider refuses each of the operation's requests,
// one after the other; its rate limit also all that come after that for an hour. A
// server that ran before runs in the end: its own system, or the rescue system
// where the operation went through all the same. Its system is never cut off.
func TestShutDownRefused(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			for name, answers := range refusals {
				t.Run(fmt.Sprintf("%s, then %s, %s", typ, then, name), func(t *testing.T) {
					t.Parallel()
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.move(then)
					d.run("")
					for n := 1; n <= d.requests; n++ {
						t.Run(fmt.Sprintf("from request %d", n), func(t *testing.T) {
							testShutDownRefused(t, s, typ, then, answers[typ], n, name == itsLimit)
						})
					}
				})
			}
		}
	}
}

func testShutDownRefused(t *testing.T, s *testSuite, typ v1alpha1.ProviderType, then string, answer fakeAnswer, from int, hour bool) {
	d := s.rescueHost(t, rescueSetup{typ: typ})
	var since time.Time
	d.refuses = func(n int) *fakeAnswer {
		if n == from {
			since = d.clock.Now()
		}
		if n < from || n > from && (!hour || d.clock.Now().Sub(since) > time.Hour) {
			return nil
		}
		return &answer
	}
	d.move(then)
	h := d.run("")
	op := h.Status.LastOperation
	d.expectSpared()
	if since.IsZero() {
		t.Fatal("that request did not come")
	}
	switch system := d.srv.System(); {
	case op.State == v1alpha1.OperationSucceeded && then == v1alpha1.ThenWait:
		d.expectServer(installtest.SystemRescue)
	case op.State == v1alpha1.OperationFailed && system == installtest.SystemRescue && strings.Contains(op.Message, "; cleanup"):
		// (it says so: nobody but the provider's reset takes it back)
		if !strings.Contains(op.Message, "cleanup: ") || strings.Contains(op.Message, "cleanup: done;") && !strings.Contains(op.Message, "look at it") {
			t.Errorf("the server runs the rescue system: %s: %s", op.State, op.Message)
		}
	default:
		d.expectServer(installtest.SystemRunning)
	}
	d.mu.Lock()
	pressedIt := slices.Contains(d.switched, "press: running")
	d.mu.Unlock()
	if !pressedIt && slices.Contains(d.srv.Effects(), "power-off") {
		t.Errorf("the server saw %q", d.srv.Effects())
	}
	if h.Status.Waiting != nil && op.State != v1alpha1.OperationSucceeded {
		t.Errorf("ended %s: %s; the host says %+v", op.State, op.Message, h.Status.Waiting)
	}
	if t.Failed() {
		t.Logf("ended %s: %s; the server saw %q; the provider was asked for %q", op.State, op.Message, d.srv.Effects(), d.switched)
	}
}

// TestShutDownStartOwed: the provider takes no start of the server that meshi
// had shut down, for hours. The operation stays open and says so, and starts the
// server from its disks as soon as the provider takes it; it gives up 6 hours
// after its cleanup began, and says that the server is off. Hetzner drops the
// armed rescue system an hour after the arming. Where one was still there, the
// server is reset back from it.
func TestShutDownStartOwed(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, hours := range []int{5, 9} {
			for name, answers := range refusals {
				t.Run(fmt.Sprintf("%s, %s for %d hours", typ, name, hours), func(t *testing.T) {
					t.Parallel()
					drops := typ == cloudType
					d := s.rescueHost(t, rescueSetup{typ: typ})
					d.move(v1alpha1.ThenWait)
					h := d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
					begun := d.clock.Now()
					answer := answers[typ]
					d.refuses = func(int) *fakeAnswer {
						if d.clock.Now().Sub(begun) < time.Duration(hours)*time.Hour {
							return &answer
						}
						return nil
					}
					said := false
					var cleaning time.Time
					h = d.until("", func(h *v1alpha1.MeshiHost) bool {
						if drops && d.clock.Now().Sub(begun) > time.Hour {
							d.srv.Disarm()
						}
						op := h.Status.LastOperation
						said = said || op.Progress == "it is off: the ISP takes no requests now; meshi starts it as soon as it does"
						if op.Cleanup != nil && cleaning.IsZero() {
							cleaning = d.clock.Now()
						}
						return false
					})
					op := h.Status.LastOperation
					if said != (name == itsLimit) {
						t.Errorf("the progress said that the ISP takes no requests: %t", said)
					}
					if ends := "acquire-rescue did not finish within 1h0m0s: the ISP takes no more requests for now, for its rate limit; "; strings.HasPrefix(op.Message, ends) != said {
						t.Errorf("ended: %s", op.Message)
					}
					d.expectSpared()
					if op.State != v1alpha1.OperationFailed || h.Status.Waiting != nil {
						t.Errorf("ended %s: %s; waiting %+v", op.State, op.Message, h.Status.Waiting)
					}
					took := d.clock.Now().Sub(begun)
					if hours < 6 {
						d.expectServer(installtest.SystemRunning)
						end := "; cleanup: done; the server went off, and its own system runs again"
						if !drops {
							end = "; cleanup: done"
						}
						if !strings.HasSuffix(op.Message, end) || took > 5*time.Hour+30*time.Minute {
							t.Errorf("ended after %s: %s", took, op.Message)
						}
						return
					}
					if got := d.srv.System(); got != installtest.SystemOff || h.Status.Power != v1alpha1.PowerOff {
						t.Errorf("the server runs %s, and the host's power is %s", got, h.Status.Power)
					}
					if !strings.Contains(op.Message, "the cleanup did not finish within 6h0m0s") || !strings.HasSuffix(op.Message, "; the server is off: switch it on, or try again") {
						t.Errorf("ended: %s", op.Message)
					}
					if took := d.clock.Now().Sub(cleaning); took < StartTimeout || took > StartTimeout+10*time.Minute {
						t.Errorf("the cleanup took %s", took)
					}
					if n := len(d.calls); n > 200 {
						t.Errorf("%d requests to the ISP", n)
					}
				})
			}
		}
	}
}

// TestShutDownSaysTheStart: the progress says that the server is reset where it is
// reset, and that it is switched on where it was off: after a shutdown, before the
// operation, and where meshi stopped as it asked for the start.
func TestShutDownSaysTheStart(t *testing.T) {
	const (
		late   = "the server did not shut down within 5 minutes; resetting it into the rescue system next"
		resets = "Resetting node-1 into the provider's rescue system."
		starts = "switching the server on, into the provider's rescue system"
		asked  = "the server may have been switched on already, which is not asked for again; waiting for the rescue system"
	)
	s := needSuite(t)
	for name, tc := range map[string]struct {
		setup func(*rescueHost)
		hard  bool
		want  []string
	}{
		"it shuts down":            {want: []string{starts}},
		"it was off":               {setup: func(d *rescueHost) { d.srv.PowerOff() }, want: []string{starts}},
		"meshi stops at the start": {setup: func(d *rescueHost) { d.stopEffect = "power-on 1" }, want: []string{starts, asked}},
		"it does not shut down":    {setup: func(d *rescueHost) { d.ignoreButton(true) }, hard: true, want: []string{late, resets}},
	} {
		for _, typ := range bothTypes {
			t.Run(string(typ)+", "+name, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				if tc.setup != nil {
					tc.setup(d)
				}
				d.moveHard(v1alpha1.ThenWait, tc.hard)
				if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("ended %s: %s", op.State, op.Message)
				}
				var said []string
				for _, line := range d.says {
					if line == starts || line == asked || strings.Contains(strings.ToLower(line), "reset") {
						said = append(said, line)
					}
				}
				if said = slices.Compact(said); !slices.Equal(said, tc.want) {
					t.Errorf("the progress says %q, want %q", said, tc.want)
				}
			})
		}
	}
}

// TestStartLine: what ump's library says of a reset is said of the start of a
// server that is off, or was; each other line, and that of a reset, stays.
func TestStartLine(t *testing.T) {
	const line = "Resetting web-01 into the provider's rescue system."
	trip := func(phase string, sh *shutRecord) *rescueTrip {
		return &rescueTrip{rec: &rescueRecord{Rescue: &install.Checkpoint{Phase: phase}, Shut: sh}}
	}
	down, off := &shutRecord{Down: true}, &rescueProvider{off: true}
	taken := &rescueProvider{off: true, startErr: fmt.Errorf("%w: no answer", provider.ErrActionAccepted)}
	for name, tc := range map[string]struct {
		trip *rescueTrip
		p    *rescueProvider
		want string
	}{
		"nothing was shut down":    {trip(install.PhaseReset, nil), &rescueProvider{}, line},
		"it runs":                  {trip(install.PhaseReset, &shutRecord{Reset: resetHard}), &rescueProvider{}, line},
		"it is off":                {trip(install.PhaseReset, down), off, "switching the server on, into the provider's rescue system"},
		"the answer is unclear":    {trip(install.PhaseReset, down), taken, "the provider took the start of the server, but following it failed (" + taken.startErr.Error() + "); waiting for the rescue system all the same"},
		"the start may be out":     {trip(install.PhaseReset, down), &rescueProvider{}, "the server may have been switched on already, which is not asked for again; waiting for the rescue system"},
		"it is waited for already": {trip(install.PhaseWait, down), off, line},
	} {
		if got := tc.trip.startLine(tc.p, line); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// TestShutDownStartFails: the provider answers each start of the server that meshi
// had shut down with an error of its own, and goes on saying that it is off. Such a
// start is asked for again too, for as long as the cleanup may take.
func TestShutDownStartFails(t *testing.T) {
	s := needSuite(t)
	for i, typ := range bothTypes {
		for _, hours := range []int{5, 9} {
			t.Run(fmt.Sprintf("%s, for %d hours", typ, hours), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.move(thens[i])
				d.until("the server is off", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).isOff() })
				begun, starts := d.clock.Now(), 0
				answer := refusals["a gateway's 502"][typ]
				d.refuses = func(int) *fakeAnswer {
					call := d.calls[len(d.calls)-1]
					if !strings.HasPrefix(call, "POST /reset/") && !strings.HasSuffix(call, "/actions/poweron") || d.clock.Now().Sub(begun) > time.Duration(hours)*time.Hour {
						return nil
					}
					starts++
					return &answer
				}
				h := d.run("")
				d.expectSpared()
				op, took, system, end := h.Status.LastOperation, d.clock.Now().Sub(begun), installtest.SystemRunning, "; cleanup: done; the server went off, and its own system runs again"
				if hours > 6 {
					system, end = installtest.SystemOff, "; the server is off: switch it on, or try again"
				}
				if got := d.srv.System(); got != system {
					t.Errorf("the server runs %s, want %s", got, system)
				}
				if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, end) || h.Status.Waiting != nil {
					t.Errorf("ended %s: %s; waiting %+v", op.State, op.Message, h.Status.Waiting)
				}
				if took < 5*time.Hour || took > StartTimeout+70*time.Minute || starts < 10 || len(d.calls) > 400 {
					t.Errorf("it took %s, with %d starts and %d requests to the ISP", took, starts, len(d.calls))
				}
			})
		}
	}
}

// TestShutDownStartLost: the answer to the start of the server gets lost, and it
// is still off. Somebody cancels, and the provider takes no requests for two
// hours. The cleanup does not end before the server was started, and never
// resets it.
func TestShutDownStartLost(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, then := range thens {
			t.Run(fmt.Sprintf("%s, then %s", typ, then), func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ})
				d.move(then)
				d.run(v1alpha1.StepEnterRescue)
				lost, limit := refusals["a gateway's 502"][typ], refusals[itsLimit][typ]
				var since time.Time
				d.refuses = func(int) *fakeAnswer {
					switch {
					case !since.IsZero() && d.clock.Now().Sub(since) < 2*time.Hour:
						return &limit
					case !since.IsZero() || !strings.HasPrefix(d.calls[len(d.calls)-1], http.MethodPost):
						return nil
					}
					since = d.clock.Now()
					return &lost
				}
				d.until("the start", func(*v1alpha1.MeshiHost) bool { return !since.IsZero() })
				d.removeRequest()
				h := d.until("", func(*v1alpha1.MeshiHost) bool {
					if d.clock.Now().Sub(since) > time.Hour {
						d.srv.Disarm() // as Hetzner does
					}
					return false
				})
				d.expectServer(installtest.SystemRunning)
				d.expectSwitched("press: running", "start: off")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done; the server went off, and its own system runs again") || h.Status.Waiting != nil {
					t.Errorf("ended %s: %s; waiting %+v", op.State, op.Message, h.Status.Waiting)
				}
				if took := d.clock.Now().Sub(since); took > 2*time.Hour+30*time.Minute {
					t.Errorf("it took %s", took)
				}
			})
		}
	}
}

// TestShutDownCancelled: somebody cancels while the server's system shuts down,
// or does not. The cleanup watches it: it runs on, or is started again.
func TestShutDownCancelled(t *testing.T) {
	s := needSuite(t)
	for i, tc := range []struct {
		name  string
		off   time.Duration
		left  string
		sends []string
	}{
		{"it does not go down", 0, leftStays, []string{"press: running"}},
		{"it goes down", 10 * time.Minute, leftUp, []string{"press: running", "start: off"}},
		{"it goes down late", 25 * time.Minute, leftUp, []string{"press: running", "start: off"}},
	} {
		for _, then := range thens {
			t.Run(tc.name+", then "+then, func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: bothTypes[i%2]})
				d.ignoreButton(true)
				req := d.moveHard(then, i == 0) // (the leave to reset it is not the cleanup's)
				d.until("the request to shut down", func(h *v1alpha1.MeshiHost) bool { return recordOf(h).pressed() })
				d.removeRequest()
				var h *v1alpha1.MeshiHost
				if tc.off > 0 {
					h = d.sincePress(tc.off, d.srv.PowerOff)
				} else {
					h = d.run("")
				}
				d.expectServer(installtest.SystemRunning)
				d.expectSwitched(tc.sends...)
				d.expectEnd(h, req, v1alpha1.OperationFailed, "cancelled: the request was removed while acquire-rescue ran; cleanup: done; "+leftText(tc.left), audit.OperationCancelled, "done")
			})
		}
	}
}

// TestShutDownRestarts stops meshi after each write of the operation's record and
// each request to the provider, for a server that takes no notice, for one that
// is reset for that, and for one that goes down late; a new host controller goes
// on each time. The server's system is asked to shut down once, or once more
// where nobody knows whether that went out and the server runs on; it is not cut
// off unless a person allowed it; and the server does not stay off.
func TestShutDownRestarts(t *testing.T) {
	s := needSuite(t)
	for i, tc := range []struct {
		name string
		hard bool
		off  time.Duration
	}{{"it takes no notice", false, 0}, {"it is reset", true, 0}, {"it goes down late", false, 17 * time.Minute}} {
		typ, then := bothTypes[i%2], thens[i%2]
		run := func(d *rescueHost) *v1alpha1.MeshiHost {
			d.ignoreButton(true)
			d.moveHard(then, tc.hard)
			var at time.Time
			return d.until("", func(h *v1alpha1.MeshiHost) bool {
				d.mu.Lock()
				asked := slices.Contains(d.switched, "press: running")
				d.mu.Unlock()
				switch {
				case tc.off == 0:
				case at.IsZero() && asked:
					at = d.clock.Now()
				case asked && d.srv.Count("power-off") == 0 && d.clock.Now().Sub(at) >= tc.off:
					d.srv.PowerOff()
				}
				return false
			})
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			run(d)
			stops := d.stops(1)
			for name := range stops {
				// (the looks at a server that is waited for are all the same)
				var n int
				if _, err := fmt.Sscanf(name, "after write %d", &n); err == nil && n > 12 && n%30 != 0 && n < d.writes-6 {
					delete(stops, name)
				}
			}
			for name, stop := range stops {
				t.Run(name, func(t *testing.T) {
					d := s.rescueHost(t, rescueSetup{typ: typ})
					stop(d)
					h := run(d)
					op := h.Status.LastOperation
					d.expectStopped()
					presses := 0
					for _, sent := range d.switched {
						switch {
						case sent == "press: running":
							presses++
						case sent == "reset: running" && !tc.hard, sent == "cut: running":
							t.Errorf("the provider was asked for %q", d.switched)
						}
					}
					if presses > 1 && !d.lostAnswer() && !(d.stoppedAt != nil && d.stoppedAt.pressed()) {
						t.Errorf("the provider was asked for %q", d.switched)
					}
					if op.State == v1alpha1.OperationSucceeded && then == v1alpha1.ThenWait {
						d.expectServer(installtest.SystemRescue)
						return
					}
					d.expectServer(installtest.SystemRunning)
					if op.State != v1alpha1.OperationSucceeded && h.Status.Waiting != nil {
						t.Errorf("the host says %+v", h.Status.Waiting)
					}
				})
			}
		})
	}
}

// TestShutDownOnAnOlderCRD: on a cluster whose MeshiHost CRD knows
// status.waiting, and not what this meshi keeps in it, the server does not stay:
// the cleanup starts it from its disks.
func TestShutDownOnAnOlderCRD(t *testing.T) {
	for _, field := range []string{"ownKeys", "clean"} {
		t.Run(field, func(t *testing.T) {
			old := needSuite(t).withOlderHosts(t, func(schema map[string]any) {
				waiting := schema["status"].(map[string]any)["properties"].(map[string]any)["waiting"].(map[string]any)["properties"].(map[string]any)
				if _, ok := waiting[field]; !ok {
					t.Fatalf("the CRD has no status.waiting.%s to take away", field)
				}
				delete(waiting, field)
			})
			d := old.rescueHost(t, rescueSetup{typ: robotType})
			d.move(v1alpha1.ThenWait)
			h := d.run("")
			d.expectAsBefore(false)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "is older than meshi and does not know status.waiting; upgrade meshi's CRDs") || h.Status.Waiting != nil {
				t.Errorf("ended %s: %s; waiting %+v", op.State, op.Message, h.Status.Waiting)
			}
		})
	}
}

// TestRescueSplit: how ump's library lets meshi stop between the arming of the
// rescue system and the reset, which it does not promise. Its record after the
// arming has the phase of the reset, which was not sent, and the library ends
// with the error of that record: nothing was sent. A second call with the
// checkpoint, as text, sends the reset, and arms nothing.
func TestRescueSplit(t *testing.T) {
	private, pub, err := sshkey.Generate("meshi-test", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := installtest.Start(installtest.Options{BootTime: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	isp := installtest.NewProvider(srv)
	entry := func(record func(install.Checkpoint) error) *install.RescueEntry {
		return &install.RescueEntry{
			Provider: isp, Machine: srv.Listed(), Signers: []ssh.Signer{signer}, Dial: srv.Dial,
			Keys:          []provider.PublicKey{{Name: "meshi", Data: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))}},
			RescueHostKey: ssh.InsecureIgnoreHostKey(),
			Record:        func(_ context.Context, cp install.Checkpoint) error { return record(cp) },
			Waits:         install.Waits{Rescue: 20 * time.Second, Poll: 5 * time.Millisecond},
		}
	}
	split := errors.New("stop here")
	var kept string
	first := entry(func(at install.Checkpoint) error {
		raw, err := json.Marshal(at)
		if err != nil {
			return err
		}
		kept = string(raw)
		if at.Phase == install.PhaseReset {
			if at.Started || at.Rescue == nil || !at.Rescue.Armed {
				t.Errorf("the record after the arming is %s", raw)
			}
			return split
		}
		return nil
	})
	cp, err := install.StartRescue(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := install.EnterRescue(t.Context(), first, &cp); !errors.Is(err, split) {
		t.Fatalf("ump's library ended with %v", err)
	}
	if !srv.Armed() || srv.System() != installtest.SystemRunning || !slices.Equal(srv.Effects(), []string{"arm"}) {
		t.Errorf("the server runs %s, armed: %t, and saw %q", srv.System(), srv.Armed(), srv.Effects())
	}
	if cp.Phase != install.PhaseReset || cp.Started {
		t.Errorf("the checkpoint is left as %+v", cp)
	}
	again := &install.Checkpoint{}
	if err := json.Unmarshal([]byte(kept), again); err != nil {
		t.Fatal(err)
	}
	srv.Record(*again)
	err = install.EnterRescue(t.Context(), entry(func(at install.Checkpoint) error { srv.Record(at); return nil }), again)
	if err != nil || srv.System() != installtest.SystemRescue || again.HostKeys.Rescue == "" {
		t.Fatalf("the second call: %v; the server runs %s", err, srv.System())
	}
	if got := srv.Effects(); !slices.Equal(got, []string{"arm", "reset"}) {
		t.Errorf("the server saw %q", got)
	}
}

// TestUIKnowsTheEnds: the UI tells the end of a server that did not go off by
// what this package says of it (LEFT, shutdownEnd and isWatched in
// ui/src/lib/shutdown.ts), and says what to do then.
func TestUIKnowsTheEnds(t *testing.T) {
	b, err := os.ReadFile("../../ui/src/lib/shutdown.ts")
	if err != nil {
		t.Fatal(err)
	}
	waited := func(left string) string {
		rec := &rescueRecord{Waited: &v1alpha1.HostWaiting{State: v1alpha1.WaitingNoAnswer}, ResetAt: ptrTime(time.Now()), Left: left}
		return rec.waitedNote()
	}
	said := map[string]bool{
		leftText(leftUp): false, leftText(leftQuiet): false, leftText(leftOff): false, leftText(leftStays): false, leftText(leftMaybeOff): false,
		leftText(leftSilent): false, leftText(leftOther): false, waited(leftRuns): false, waited(leftWaits): false, waited(leftRescue): false,
	}
	known := regexp.MustCompile(`(?m)^  \[(?:'([^']+)'|"([^"]+)"), (?:'\w+'|null)\],$`).FindAllSubmatch(b, -1)
	for _, m := range known {
		words, found := string(m[1])+string(m[2]), false
		for text := range said {
			if strings.HasPrefix(text, words) {
				said[text], found = true, true
			}
		}
		if !found {
			t.Errorf("the UI looks for %q, which nothing here says", words)
		}
	}
	for text, ok := range said {
		if !ok {
			t.Errorf("the UI does not know %q", text)
		}
	}

	host := &v1alpha1.MeshiHost{}
	host.Name = "node-1"
	trip := &rescueTrip{s: &stepRun{host: host}, rec: &rescueRecord{Shut: &shutRecord{PressedAt: ptrTime(time.Now())}}}
	tests := regexp.MustCompile(`if \(!?/(.+)/\.test\(message\)\) return`).FindAllSubmatch(b, -1)
	if len(tests) != 2 {
		t.Fatalf("ui/src/lib/shutdown.ts: shutdownEnd has %d tests of the message, want 2", len(tests))
	}
	stays := []error{trip.stillRuns(provider.PowerOn, nil), trip.stillRuns(provider.PowerUnknown, nil), trip.stillRuns(provider.PowerUnknown, errors.New("503"))}
	trip.rec.Shut.Answer = "the reset failed at Hetzner; try again or contact support (RESET_FAILED, HTTP 500)"
	stays = append(stays, trip.stillRuns(provider.PowerOn, nil), trip.stillRuns(provider.PowerUnknown, nil), trip.stillRuns(provider.PowerUnknown, errors.New("503")))
	for i, messages := range [][]error{{trip.cannotFollow(false, "nothing was armed"), trip.cannotFollow(true, "nothing was armed")}, stays} {
		ends := regexp.MustCompile(string(tests[i][1]))
		for _, message := range messages {
			if !ends.MatchString(message.Error()) {
				t.Errorf("the UI does not know %q", message)
			}
		}
	}
	watches := regexp.MustCompile(`op\.progress\.startsWith\('([^']+)'\)`).FindSubmatch(b)
	if watches == nil || !strings.HasPrefix(trip.rec.watching(), string(watches[1])) {
		t.Errorf("the UI looks for %q, and the cleanup says %q", watches, trip.rec.watching())
	}
}

// TestWatchOver: that meshi watches the server is said while it does, and not by
// the message of the operation, which has ended then. The rest of that stays, as
// what is said of a server that waited in the rescue system, which nobody watches.
func TestWatchOver(t *testing.T) {
	host := &v1alpha1.MeshiHost{}
	host.Name = "node-1"
	at := metav1.NewTime(time.Date(2026, 12, 12, 14, 2, 0, 0, time.UTC))
	for _, answer := range []string{"", "the reset failed at Hetzner; try again or contact support (RESET_FAILED, HTTP 500)"} {
		for _, ends := range []struct {
			state provider.PowerState
			err   error
			says  string
		}{
			{provider.PowerOn, nil, "still ran 15 minutes later"},
			{provider.PowerUnknown, nil, "answered nothing 15 minutes later, and the provider did not say whether it was off"},
			{provider.PowerUnknown, errors.New("503"), "answered nothing 15 minutes later, and whether it was off is not known (503)"},
		} {
			trip := &rescueTrip{s: &stepRun{host: host}, rec: &rescueRecord{Shut: &shutRecord{PressedAt: &at, Answer: answer}}}
			before := "node-1 was asked to shut down, "
			switch {
			case answer != "":
				before += "but the provider did not say that it took the request to shut down (" + answer + "): it "
			case ends.err == nil && ends.state == provider.PowerOn:
				before += "and "
			}
			before += ends.says + ". "
			const watched, advice = "It may still go down: meshi watches it until 14:32 UTC and starts it again if it does. ", "Shut it down yourself and try again, or allow the reset"
			says := trip.stillRuns(ends.state, ends.err).Error()
			if says != before+watched+advice {
				t.Errorf("while meshi watches: %q", says)
			}
			if over := watchOver(says); over != before+advice {
				t.Errorf("after it: %q", over)
			}
			trip.rec.Waited = &v1alpha1.HostWaiting{}
			says = trip.stillRuns(ends.state, ends.err).Error()
			if over := watchOver(says); says != before+"It may still go down. "+advice || over != says {
				t.Errorf("of one that waited: %q, and after it %q", says, over)
			}
		}
	}
	if says := "the rescue system did not come up"; watchOver(says) != says {
		t.Errorf("any other end: %q", watchOver(says))
	}
}
