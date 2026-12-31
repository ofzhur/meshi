// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestAppendTerminal: the history keeps the last MaxTerminalHistory terminals, in
// their order, and nothing else goes for them.
func TestAppendTerminal(t *testing.T) {
	if MaxTerminalHistory != 20 {
		t.Errorf("the documents say 20 terminals, not %d", MaxTerminalHistory)
	}
	h := &MeshiHost{}
	at := func(minute int) metav1.Time {
		return metav1.NewTime(time.Date(2026, 12, 12, 9, minute, 0, 0, time.UTC))
	}
	AppendHistory(h, HistoryEntry{Time: at(0), Type: HistoryDiscovered})
	for i := range MaxTerminalHistory + 5 {
		before := h.DeepCopy()
		AppendTerminal(h, HistoryEntry{Time: at(i + 1), By: "user:alice", Message: "as root"})
		if i == 7 {
			AppendHistory(h, HistoryEntry{Time: at(i + 1), Type: HistoryInstalled})
		}
		// the host that somebody else reads is another one
		if n := len(before.Status.History); before.Status.History[n-1].Time.After(at(i).Time) {
			t.Fatalf("the copy changed: %+v", before.Status.History[n-1])
		}
	}
	var terminals []HistoryEntry
	others := 0
	for _, e := range h.Status.History {
		if e.Type == HistoryTerminal {
			terminals = append(terminals, e)
		} else {
			others++
		}
	}
	if len(terminals) != MaxTerminalHistory || others != 2 {
		t.Fatalf("%d terminals and %d others", len(terminals), others)
	}
	if first, last := terminals[0], terminals[len(terminals)-1]; !first.Time.Equal(ptr(at(6))) || !last.Time.Equal(ptr(at(MaxTerminalHistory+5))) || last.By != "user:alice" || last.Message != "as root" {
		t.Errorf("the terminals run from %+v to %+v", first, last)
	}
}

func ptr[T any](v T) *T { return &v }

// TestRunsWithoutSSH: only a Talos that meshi installed itself, and that nothing
// says is gone, counts as a server without SSH.
func TestRunsWithoutSSH(t *testing.T) {
	installed := func(system string, state InstallState) MeshiHost {
		return MeshiHost{Status: MeshiHostStatus{Installs: []HostInstall{{OperationID: "i1", System: system, State: state}}}}
	}
	talos := installed("Talos (v1.13.0)", InstallSucceeded)
	// then are Talos and what a later install made of it.
	then := func(in ...HostInstall) MeshiHost {
		h := talos.DeepCopy()
		h.Status.Installs = append(h.Status.Installs, in...)
		return *h
	}
	refused := HostInstall{OperationID: "i2", State: InstallFailed, OldSystem: true}
	withLogin := *talos.DeepCopy()
	withLogin.Spec.Login = &HostLogin{Auth: LoginAccountKey, User: "root", Port: 22}
	waiting := func(w HostWaiting) MeshiHost {
		h := talos.DeepCopy()
		h.Status.Waiting = &w
		return *h
	}
	for _, tt := range []struct {
		name string
		host MeshiHost
		want bool
	}{
		{"Talos", talos, true},
		{"Talos without a version", installed("Talos", InstallSucceeded), true},
		{"Debian", installed("Debian GNU/Linux 13", InstallSucceeded), false},
		{"a name that only begins so", installed("Talosian 1", InstallSucceeded), false},
		{"no system", installed("", InstallSucceeded), false},
		{"an install that failed", installed("Talos (v1.13.0)", InstallFailed), false},
		{"nothing installed", MeshiHost{}, false},
		{"an install over it that was refused", then(refused), true},
		{"one that failed while it wrote", then(HostInstall{OperationID: "i2", State: InstallFailed}), false},
		{"one refused after that", then(HostInstall{OperationID: "i2", State: InstallFailed}, refused), false},
		{"Debian over it", then(HostInstall{OperationID: "i2", State: InstallSucceeded, System: "Debian GNU/Linux 13", Admin: "ump"}), false},
		{"a login that somebody set since", withLogin, false},
		{"in the rescue system", waiting(HostWaiting{State: WaitingReady, Address: "192.0.2.17"}), false},
		{"in the rescue system, and it does not answer", waiting(HostWaiting{State: WaitingNoAnswer}), false},
		{"a rescue system answered last", waiting(HostWaiting{State: WaitingNotThere, Runs: WaitingRunsRescue}), false},
		{"nobody asked what runs there", waiting(HostWaiting{State: WaitingNotThere, Runs: WaitingRunsUnknown}), false},
		{"its own system runs again", waiting(HostWaiting{State: WaitingNotThere}), true},
		{"started from its disks, and nobody has seen it yet", waiting(HostWaiting{State: WaitingNotThere, Runs: WaitingRunsLeaving}), true},
	} {
		if got := RunsWithoutSSH(&tt.host); got != tt.want {
			t.Errorf("%s: %t", tt.name, got)
		}
	}
}
