// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import "testing"

// TestWaitsInRescue: a server waits in the rescue system while nothing says
// that it left; one that is not ready there is in it still. One may be in it
// where nobody knows which system it runs, unless somebody asked for its own. An
// install that keeps the data is refused while the server is there, and a state
// or a word of a later meshi stands in nobody's way. None of them has a word in
// the phase of a host whose account does not require the rescue system.
func TestWaitsInRescue(t *testing.T) {
	const keeps = " in the rescue system, and an install that keeps the data starts from the system on its disks: start it from its disks first"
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
			if got := WaitingKeepProblem(h); got != tt.problem {
				t.Errorf("WaitingKeepProblem = %q, want %q", got, tt.problem)
			}
			if got := ComputePhase(h); got != phase {
				t.Errorf("the phase becomes %s from %s", got, phase)
			}
		})
	}
}
