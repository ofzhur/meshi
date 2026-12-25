// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import "testing"

// TestWaitsInRescue: a server waits in the rescue system while nothing says
// that it left; one that is not ready there is in it still. One may be in it
// where nobody knows which system it runs, unless somebody asked for its own. An
// install that keeps the data is refused while the server is there and nobody says
// how its old system shut down, and a state or a word of a later meshi stands in
// nobody's way. None of them has a word in
// the phase of a host whose account does not require the rescue system.
func TestWaitsInRescue(t *testing.T) {
	const keeps = " in the rescue system, and an install that keeps its data cannot start there: nobody knows whether its old system was shut down cleanly: " + ThenInstall
	for _, tt := range []struct {
		name              string
		w                 *HostWaiting
		waits, still, may bool
		problem           string
	}{
		{"never", nil, false, false, false, ""},
		{"ready", &HostWaiting{State: WaitingReady}, true, true, true, "web-01 waits" + keeps},
		{"no answer", &HostWaiting{State: WaitingNoAnswer}, true, true, true, "web-01 waits" + keeps},
		{"not there", &HostWaiting{State: WaitingNotThere}, false, false, false, ""},
		{"not ready there", &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsRescue}, false, true, true, "web-01 is still" + keeps},
		{"nobody knows", &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsUnknown}, false, false, true, ""},
		{"somebody restarts it", &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsLeaving}, false, false, false, ""},
		{"a later word", &HostWaiting{State: WaitingNotThere, Runs: "Moving"}, false, false, false, ""},
		{"a later state", &HostWaiting{State: "Moving"}, false, false, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &MeshiHost{}
			h.Name, h.Status.Provider.ServerName = "one-1", "web-01"
			phase := ComputePhase(h)
			h.Status.Waiting = tt.w
			if got := WaitsInRescue(h); got != tt.waits {
				t.Errorf("WaitsInRescue = %v", got)
			}
			if got := StillInRescue(h); got != tt.still {
				t.Errorf("StillInRescue = %v", got)
			}
			if got := MayBeInRescue(h); got != tt.may {
				t.Errorf("MayBeInRescue = %v", got)
			}
			if got := WaitingKeepProblem(h, false); got != tt.problem {
				t.Errorf("WaitingKeepProblem = %q, want %q", got, tt.problem)
			}
			if got := ComputePhase(h); got != phase {
				t.Errorf("the phase becomes %s from %s", got, phase)
			}
		})
	}
}

// TestKeepsThere: an install that keeps the data starts in the rescue system
// where the server waits there and its old system is known to have shut down
// before. Else what is said of it says why, and what a person does; and disks that
// an install may have left half-written are never to start the server.
func TestKeepsThere(t *testing.T) {
	const (
		cannot  = "web-01 waits in the rescue system, and an install that keeps its data cannot start there: "
		unready = "web-01 is still in the rescue system, and an install that keeps its data cannot start there: "
		reset   = "its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: "
		again   = "the rescue system that it is in is not ready for an install: have it wait there again, then install; or "
		half    = "an earlier install may have left its disks half-written, and what the installer saved of its old system is not in the rescue system that it is in: switch it off, then install again"
	)
	for _, tt := range []struct {
		name    string
		w       *HostWaiting
		half    bool
		there   bool
		problem string
	}{
		{"never", nil, false, false, ""},
		{"ready, and shut down", &HostWaiting{State: WaitingReady, Clean: new(true)}, false, true, ""},
		{"no answer for a moment", &HostWaiting{State: WaitingNoAnswer, Clean: new(true)}, false, true, ""},
		{"ready, and reset", &HostWaiting{State: WaitingReady, Clean: new(false)}, false, false, cannot + reset + ThenInstall},
		{"not ready there", &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsRescue, Clean: new(true)}, false, false, unready + again + ThenInstall},
		{"not ready there, and reset", &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsRescue, Clean: new(false)}, false, false, unready + reset + ThenInstall},
		{"it left", &HostWaiting{State: WaitingNotThere, Clean: new(true)}, false, false, ""},
		{"half-written", &HostWaiting{State: WaitingReady, Clean: new(true)}, true, true, cannot + half},
		{"half-written, and reset", &HostWaiting{State: WaitingReady, Clean: new(false)}, true, false, cannot + half},
		{"half-written, and it left", &HostWaiting{State: WaitingNotThere}, true, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &MeshiHost{}
			h.Name, h.Status.Provider.ServerName, h.Status.Waiting = "one-1", "web-01", tt.w
			if got := KeepsThere(h); got != tt.there {
				t.Errorf("KeepsThere = %v", got)
			}
			if got := WaitingKeepProblem(h, tt.half); got != tt.problem {
				t.Errorf("WaitingKeepProblem = %q, want %q", got, tt.problem)
			}
		})
	}
}
