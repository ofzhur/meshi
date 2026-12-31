// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
)

// TestRescueServers: the servers are no others of the fakes.
func TestRescueServers(t *testing.T) {
	seen := map[any]bool{}
	others, _ := fakehetzner.DefaultRobot()
	for _, s := range others {
		seen[s.Number], seen[s.Name], seen[s.IPv4], seen[s.IPv6Net] = true, true, true, true
	}
	for _, s := range append(existingServers(), takeoverServers()...) {
		seen[s.number], seen[s.name], seen[s.ipv4], seen[s.ipv6Net] = true, true, true, true
	}
	documentation := netip.MustParsePrefix("192.0.2.0/24")
	for _, s := range rescueServers() {
		if seen[s.number] || seen[s.name] || seen[s.ipv4] || seen[s.ipv6Net] {
			t.Errorf("%s has something of another server", s.name)
		}
		seen[s.number], seen[s.name], seen[s.ipv4], seen[s.ipv6Net] = true, true, true, true
		if a, err := netip.ParseAddr(s.ipv4); err != nil || !documentation.Contains(a) {
			t.Errorf("%s: %s is no address of the documentation", s.name, s.ipv4)
		}
	}
}

// TestRescueServersOneMachine: an inspection and a look see the same machine,
// so that an install goes on with a decision that somebody made without a look.
func TestRescueServersOneMachine(t *testing.T) {
	s := startTestSSH(t)
	for _, srv := range rescueServers() {
		hw, err := inspect.Parse(srv.facts)
		if err != nil {
			t.Fatal(err)
		}
		looked := s.machines[netip.MustParseAddr(srv.ipv4)].Disks().Machine
		if hw.DMI == nil || hw.DMI.SystemUUID == "" || looked.UUID != hw.DMI.SystemUUID || looked.Serial != hw.DMI.SystemSerial {
			t.Errorf("%s: a look sees %+v, and an inspection %+v", srv.name, looked, hw.DMI)
		}
	}
}

// TestServeRescue: in the running dev server an acquisition through the rescue
// system shuts the first server of rescue-demo down, and leaves it there. An
// inspection says that it is ready there, and a reset starts it from its disks.
// An install starts from there, without another restart before the new system.
// Talos goes on it afterwards with the file that the banner names, which nobody
// but its owner can read. The second one runs on when its button is pressed.
func TestServeRescue(t *testing.T) {
	d := startDevserver(t)
	b := newBrowser(t, d.base)
	b.token = d.cfg.token
	type detail struct {
		hostDetail
		Power  string                `json:"power"`
		Rescue *apiserver.HostRescue `json:"rescue"`
		Disks  *struct {
			Word string `json:"word"`
			From string `json:"from"`
		} `json:"disks"`
		Installs []struct {
			System  string `json:"system"`
			Message string `json:"message"`
		} `json:"installs"`
		SSH *apiserver.HostSSH `json:"ssh"`
	}
	for _, srv := range rescueServers() {
		path := fmt.Sprintf("/api/v1/hosts/%s/%s-%d", namespace, rescueAccount, srv.number)
		machine := d.ssh.machines[netip.MustParseAddr(srv.ipv4)]
		is := func(what string, holds func(detail) bool) (h detail) {
			t.Helper()
			waitFor(t, srv.name+" "+what, 3*time.Minute, func() error {
				h = detail{}
				code, _, out := b.do(http.MethodGet, path, nil)
				if code != http.StatusOK {
					return fmt.Errorf("%d %s", code, out)
				}
				if err := json.Unmarshal([]byte(out), &h); err != nil {
					return err
				}
				if !holds(h) {
					return fmt.Errorf("%s", out)
				}
				return nil
			})
			return h
		}
		// do asks for an operation, and waits until it went through.
		do := func(body map[string]any) detail {
			t.Helper()
			code, _, out := b.do(http.MethodPost, path+"/actions", body)
			var asked apiserver.OperationAnswer
			if code != http.StatusAccepted || json.Unmarshal([]byte(out), &asked) != nil {
				t.Fatalf("%v: %d %s", body, code, out)
			}
			h := is(fmt.Sprint(body), func(h detail) bool {
				op := h.LastOperation
				return op != nil && op.ID == asked.Operation.ID && op.State != "Pending" && op.State != "Running"
			})
			if h.LastOperation.State != "Succeeded" {
				t.Fatalf("%v ended %+v", body, h.LastOperation)
			}
			return h
		}

		if h := is("is Available", func(h detail) bool { return h.Phase == v1alpha1.HostAvailable }); h.Rescue != nil {
			t.Errorf("%s at first: %+v", srv.name, h.Rescue)
		}
		if srv.ignoresButton {
			do(map[string]any{"action": v1alpha1.ActionPowerOff})
			if h := do(map[string]any{"action": v1alpha1.ActionRefresh}); h.Power != string(v1alpha1.PowerOn) || machine.System() != installtest.SystemRunning {
				t.Errorf("%s was asked to shut down: its power is %s, and it runs %s", srv.name, h.Power, machine.System())
			}
			continue
		}
		name := v1alpha1.HostName(rescueAccount, fmt.Sprint(srv.number))
		h := do(map[string]any{"action": v1alpha1.ActionAcquireRescue, "confirm": name, "params": map[string]string{"then": "wait"}})
		if h.Rescue == nil || h.Rescue.State != string(v1alpha1.WaitingReady) || h.Disks == nil || h.Disks.Word != "old-system" || h.Disks.From != "rescue" || machine.System() != installtest.SystemRescue {
			t.Errorf("%s was left in the rescue system: %+v, its disks %+v, and it runs %s", srv.name, h.Rescue, h.Disks, machine.System())
		} else if h.Rescue.Clean == nil || !*h.Rescue.Clean {
			t.Errorf("%s was not shut down before: %+v", srv.name, h.Rescue)
		}
		h = do(map[string]any{"action": v1alpha1.ActionInspect})
		if h.Rescue == nil || h.Rescue.State != string(v1alpha1.WaitingReady) || machine.System() != installtest.SystemRescue {
			t.Errorf("%s after a check: %+v, and it runs %s", srv.name, h.Rescue, machine.System())
		}
		h = do(map[string]any{"action": v1alpha1.ActionReset})
		if h.Rescue == nil || h.Rescue.State != string(v1alpha1.WaitingNotThere) {
			t.Errorf("%s after a reset: %+v", srv.name, h.Rescue)
		}
		waitFor(t, srv.name+" runs its own system", time.Minute, func() error {
			if s := machine.System(); s != installtest.SystemRunning {
				return fmt.Errorf("it runs %s", s)
			}
			return nil
		})

		// decide erases everything there, and answers the decision's hash.
		decide := func() string {
			t.Helper()
			var plan struct {
				Hash            string `json:"hash"`
				ResourceVersion string `json:"resourceVersion"`
			}
			wish := map[string]any{"way": "erase"}
			if code, _, out := b.do(http.MethodPost, path+"/disks/plan", wish); code != http.StatusOK || json.Unmarshal([]byte(out), &plan) != nil || plan.Hash == "" {
				t.Fatalf("the plan for %s: %d %s", srv.name, code, out)
			}
			wish["hash"], wish["resourceVersion"] = plan.Hash, plan.ResourceVersion
			if code, _, out := b.do(http.MethodPut, path+"/disks/decision", wish); code != http.StatusOK {
				t.Fatalf("deciding about %s: %d %s", srv.name, code, out)
			}
			return plan.Hash
		}

		do(map[string]any{"action": v1alpha1.ActionAcquireRescue, "confirm": name, "params": map[string]string{"then": "wait"}})
		decision := decide()
		before := len(machine.Effects())
		h = do(map[string]any{"action": v1alpha1.ActionInstall, "confirm": name,
			"params": map[string]string{"profile": "ubuntu-24.04", "hostname": srv.name, "decision": decision}})
		if h.Phase != v1alpha1.HostHeld || h.Rescue == nil || h.Rescue.State != string(v1alpha1.WaitingNotThere) {
			t.Errorf("%s after an install: %s, %+v", srv.name, h.Phase, h.Rescue)
		}
		if got, want := machine.Effects()[before:], []string{"entry", "install", "reboot"}; !slices.Equal(got, want) {
			t.Errorf("the install did %q to %s, want %q", got, srv.name, want)
		}

		file, err := os.ReadFile(d.ssh.talosFile)
		if err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(d.ssh.talosFile); err != nil {
			t.Error(err)
		} else if st.Mode().Perm() != 0o600 {
			t.Errorf("the machine configuration can be read by others: %s", st.Mode())
		}
		h = do(map[string]any{"action": v1alpha1.ActionInstall, "confirm": name, "machineConfig": string(file),
			"params": map[string]string{"profile": "talos-1.15", "hostname": srv.name, "decision": decide()}})
		last := h.Installs[len(h.Installs)-1]
		if want := "Talos (v1.15.0) is installed as " + srv.name + ". Held until someone releases it"; last.System != "Talos (v1.15.0)" || last.Message != want {
			t.Errorf("%s after an install of Talos: %+v, want %q", srv.name, last, want)
		}
		if h.SSH == nil || h.SSH.TerminalProblem != "no-ssh" {
			t.Errorf("the way to %s over SSH: %+v", srv.name, h.SSH)
		}
		if strings.Contains(d.stderr.String()+d.stdout.String(), installtest.PlantedToken) {
			t.Error("the dev server prints a secret of the machine configuration")
		}
	}
}
