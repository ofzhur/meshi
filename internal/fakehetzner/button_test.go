// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
)

// TestRobotButton: what Robot's requests do to a server that is off, with a
// Machine behind it and without one: a software and a hardware reset do
// nothing, a press of the power button switches it on, and that start uses the
// armed rescue system up. ump's library asks for the power before it sends one
// of them, so that these are sent as they are.
func TestRobotButton(t *testing.T) {
	for _, withMachine := range []bool{false, true} {
		t.Run(map[bool]string{false: "without a machine", true: "with a machine"}[withMachine], func(t *testing.T) {
			b := bootables(t)[0]
			r := NewDefaultRobot("u", "p")
			b.p = robotProvider(t, r, "u", "p")
			b.booted = func() string { return r.Booted(RobotWorker2) }
			b.armed = func() bool { return r.RescueActive(RobotWorker2) }
			if withMachine {
				m, err := installtest.Start(installtest.Options{Address: b.m.IPv4, BootTime: 10 * time.Millisecond})
				if err != nil {
					t.Fatal(err)
				}
				defer m.Close()
				if err := r.SetMachine(RobotWorker2, m); err != nil {
					t.Fatal(err)
				}
			}
			srv := httptest.NewServer(r)
			defer srv.Close()
			post := func(typ string) {
				t.Helper()
				req, _ := http.NewRequest(http.MethodPost, srv.URL+"/reset/"+strconv.Itoa(RobotWorker2), strings.NewReader(url.Values{"type": {typ}}.Encode()))
				req.SetBasicAuth("u", "p")
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("%s: %d", typ, resp.StatusCode)
				}
			}
			post("power")
			b.expect(t, "a press", BootedOff, false)
			if _, err := b.p.(provider.Rescue).EnableRescue(context.Background(), b.m, provider.RescueOptions{Keys: []provider.PublicKey{testKey(t)}}); err != nil {
				t.Fatal(err)
			}
			for _, typ := range []string{"sw", "hw"} {
				post(typ)
				b.expect(t, "a reset of a server that is off", BootedOff, true)
			}
			post("power")
			b.expect(t, "a press on a server that is off", BootedRescue, false)
			post("hw")
			b.expect(t, "the next reset", BootedDisks, false)
		})
	}
}

// buttoned is a Machine whose system hears the button, and runs on.
type buttoned struct {
	Machine
	presses int
}

func (b *buttoned) PressButton() { b.presses++ }

// TestButtonOfTheSystem: a short press reaches the system of a Machine that
// hears it, while the machine is on; switching it on is not its business.
func TestButtonOfTheSystem(t *testing.T) {
	r := NewDefaultRobot("u", "p")
	m, err := installtest.Start(installtest.Options{Address: "192.0.2.1", BootTime: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	b := &buttoned{Machine: m}
	if err := r.SetMachine(RobotWorker2, b); err != nil {
		t.Fatal(err)
	}
	pw, server := robotProvider(t, r, "u", "p").(provider.Power), provider.Machine{ID: strconv.Itoa(RobotWorker2)}
	for _, step := range []struct {
		name    string
		do      func() error
		presses int
		power   provider.PowerState
	}{
		{"a press", func() error { return pw.PowerOff(context.Background(), server, false) }, 1, provider.PowerOn},
		{"a long one", func() error { return pw.PowerOff(context.Background(), server, true) }, 1, provider.PowerOff},
		{"a press on a server that is off", func() error { return pw.PowerOn(context.Background(), server) }, 1, provider.PowerOn},
	} {
		if err := step.do(); err != nil {
			t.Fatal(step.name, err)
		}
		if power := m.Power(); b.presses != step.presses || power != step.power {
			t.Errorf("%s: its system heard %d presses, and it is %s", step.name, b.presses, power)
		}
	}
}

// TestIgnoredButton: a server whose system ignores the request to shut down
// runs on, though the ISP took it, and starts all the same once it is off; and
// Robot does not tell the power of every server.
func TestIgnoredButton(t *testing.T) {
	ctx := context.Background()
	r, c := NewDefaultRobot("u", "p"), NewDefaultCloud("tok")
	c.SetActionDuration(0)
	for _, tc := range []struct {
		name    string
		p       provider.Provider
		id      string
		ignores func(bool) error
	}{
		{"robot", robotProvider(t, r, "u", "p"), strconv.Itoa(RobotWorker2), func(on bool) error { return r.IgnoreButton(RobotWorker2, on) }},
		{"cloud", cloudProvider(t, c, "tok"), strconv.Itoa(CloudWebFSN), func(on bool) error { return c.IgnoreButton(CloudWebFSN, on) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pw, m := tc.p.(provider.Power), provider.Machine{ID: tc.id}
			for _, want := range []struct {
				ignores, hard bool
				power         provider.PowerState
			}{{true, false, provider.PowerOn}, {true, true, provider.PowerOff}, {false, false, provider.PowerOff}} {
				if err := tc.ignores(want.ignores); err != nil {
					t.Fatal(err)
				}
				if err := pw.PowerOff(ctx, m, want.hard); err != nil {
					t.Fatal(err)
				}
				if got, err := pw.PowerState(ctx, m); err != nil || got != want.power {
					t.Errorf("ignores %v, hard %v: %s, %v", want.ignores, want.hard, got, err)
				}
				if err := pw.PowerOn(ctx, m); err != nil {
					t.Fatal(err)
				}
				if got, err := pw.PowerState(ctx, m); err != nil || got != provider.PowerOn {
					t.Errorf("switched on: %s, %v", got, err)
				}
			}
		})
	}
	if r.IgnoreButton(1, true) == nil || c.IgnoreButton(1, true) == nil {
		t.Error("an unknown server's button went through")
	}

	s, _ := r.Server(RobotWorker2)
	s.NoStatus = true
	r.AddServer(s)
	if got, err := robotProvider(t, r, "u", "p").(provider.Power).PowerState(ctx, provider.Machine{ID: strconv.Itoa(RobotWorker2)}); err != nil || got != provider.PowerUnknown {
		t.Errorf("a server without a status: %s, %v", got, err)
	}
}
