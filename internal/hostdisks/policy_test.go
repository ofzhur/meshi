// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestDecisionOfTheRule: the decision of the account's rule for new servers frees
// what the look found, only while the server is a new one, until a look finds more,
// and never lets meshi cut a running system off.
func TestDecisionOfTheRule(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	now := at.Add(time.Hour)
	old := survey(t, inspecttest.DisksOldSystem)
	sv, err := Encode(old, at, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	rule := kept(t, old, disks.Wish{Way: disks.WayErase, Allow: disks.AllowListed}, at, true)
	rule.Survey, rule.Source, rule.Policy, rule.By, rule.Expires = sv.Hash, v1alpha1.DecisionByPolicy, v1alpha1.PolicyNewServers, v1alpha1.RequestedByMeshi, nil
	more := &v1alpha1.DiskCheck{
		At: metav1.NewTime(at.Add(time.Minute)), Result: v1alpha1.DiskCheckDifferent, Decision: rule.Hash, Survey: strings.Repeat("2", 64),
		Differences: []string{"data/mail (40 GB) is new. It would be lost"},
	}
	arrived := func(arrival string) *v1alpha1.MeshiHost {
		return &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Disks: Summary(old, at), Acquisition: &v1alpha1.HostAcquisition{Arrival: arrival}}}
	}
	for name, tc := range map[string]struct {
		host   *v1alpha1.MeshiHost
		check  *v1alpha1.DiskCheck
		now    time.Time
		void   bool
		reason string
		state  v1alpha1.DisksDecisionState
	}{
		"a new server":               {host: arrived(v1alpha1.ArrivalNew), now: now, reason: v1alpha1.DisksFreePolicy, state: v1alpha1.DecisionFree},
		"a new server, a year later": {host: arrived(v1alpha1.ArrivalNew), now: at.AddDate(1, 0, 0), reason: v1alpha1.DisksFreePolicy, state: v1alpha1.DecisionFree},
		"a look found more":          {host: arrived(v1alpha1.ArrivalNew), check: more, now: now, reason: v1alpha1.DisksFreeChanged, state: v1alpha1.DecisionChanged},
		"it is somebody's":           {host: arrived(v1alpha1.ArrivalBefore), now: now, void: true, reason: v1alpha1.DisksFreeUndecided, state: v1alpha1.DecisionNone},
		"nobody says":                {host: &v1alpha1.MeshiHost{}, now: now, void: true, reason: v1alpha1.DisksFreeUndecided, state: v1alpha1.DecisionNone},
	} {
		d := &v1alpha1.MeshiHostDisks{
			Spec:   v1alpha1.MeshiHostDisksSpec{Decision: rule.DeepCopy()},
			Status: v1alpha1.MeshiHostDisksStatus{Survey: sv, LastCheck: tc.check},
		}
		if got := Void(tc.host, d.Spec.Decision); got != tc.void {
			t.Errorf("%s: void %t", name, got)
		}
		v := Free(tc.host, d, tc.now)
		if v.Reason != tc.reason || v.State != tc.state || (v.Status == metav1.ConditionTrue) != (tc.state == v1alpha1.DecisionFree) {
			t.Errorf("%s: %+v, want %s, %s", name, v, tc.reason, tc.state)
		}
		if NothingToLose(tc.host, d, tc.now) {
			t.Errorf("%s: the rule lets meshi cut the running system off", name)
		}
	}
	person := kept(t, old, disks.Wish{Way: disks.WayErase}, at, true)
	if Void(arrived(v1alpha1.ArrivalBefore), person) || Void(arrived(v1alpha1.ArrivalBefore), nil) {
		t.Error("a person's decision, or none, is the rule's")
	}
}

// TestUndecided: what a host says of its disks once the rule's decision is void.
func TestUndecided(t *testing.T) {
	for word, want := range map[v1alpha1.DisksWord]string{
		v1alpha1.DisksOldSystem: v1alpha1.DisksFreeUndecided, v1alpha1.DisksHasData: v1alpha1.DisksFreeUndecided,
		v1alpha1.DisksCannotTell: v1alpha1.DisksFreeUndecided, v1alpha1.DisksBlank: v1alpha1.DisksFreeBlank,
		v1alpha1.DisksNotLooked: v1alpha1.DisksFreeNotLooked,
	} {
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Disks: &v1alpha1.HostDisks{Word: word}}}
		if v := Undecided(h); v.Reason != want || v.State != v1alpha1.DecisionNone {
			t.Errorf("%s: %+v, want %s", word, v, want)
		}
	}
	if v := Undecided(&v1alpha1.MeshiHost{}); v.Reason != v1alpha1.DisksFreeNotLooked {
		t.Errorf("a host without a look: %+v", v)
	}
}

// TestDecisionTakenFromTheRule: the machine of a cluster made the rule's decision its own.
// Still nobody decided: it holds for an install only while the server is in the rescue
// system, and never lets meshi cut a running system off, until an installer started with it
// and the system that the rule went by is gone. What a person decided, and what an install
// decided about empty disks, is none of that.
func TestDecisionTakenFromTheRule(t *testing.T) {
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	now := at.Add(time.Hour)
	old := survey(t, inspecttest.DisksOldSystem)
	sv, err := Encode(old, at, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	decision := func(source v1alpha1.DecisionSource, by, look, usedBy string) *v1alpha1.DiskDecision {
		k := kept(t, old, disks.Wish{Way: disks.WayErase, Allow: disks.AllowListed}, at, false)
		k.Survey, k.Source, k.By, k.UsedBy, k.Expires = look, source, by, usedBy, nil
		if source == v1alpha1.DecisionByPolicy {
			k.Policy, k.Free = v1alpha1.PolicyNewServers, true
		}
		return k
	}
	const machine = "machine:clusters/worker-1"
	taken := func(usedBy string) *v1alpha1.DiskDecision {
		return decision(v1alpha1.DecisionByPerson, machine, sv.Hash, usedBy)
	}
	ran := v1alpha1.HostInstall{OperationID: "op-1", State: v1alpha1.InstallFailed, By: machine}
	keptOld := ran
	keptOld.OldSystem = true
	for name, tc := range map[string]struct {
		dec      *v1alpha1.DiskDecision
		installs []v1alpha1.HostInstall
		rule     bool
	}{
		"the rule's":                           {dec: decision(v1alpha1.DecisionByPolicy, v1alpha1.RequestedByMeshi, sv.Hash, ""), rule: true},
		"the machine's":                        {dec: taken(""), rule: true},
		"marked, and no installer started":     {dec: taken("op-1"), rule: true},
		"another installer started":            {dec: taken("op-2"), installs: []v1alpha1.HostInstall{ran}, rule: true},
		"an installer started with it":         {dec: taken("op-1"), installs: []v1alpha1.HostInstall{ran}},
		"the old system started again after":   {dec: taken("op-1"), installs: []v1alpha1.HostInstall{keptOld}, rule: true},
		"a person's":                           {dec: decision(v1alpha1.DecisionByPerson, "user:anna", sv.Hash, "")},
		"the machine's about empty disks":      {dec: decision(v1alpha1.DecisionByPerson, machine, "", "")},
		"a person's whose name says a machine": {dec: decision(v1alpha1.DecisionByPerson, "user:"+machine, sv.Hash, "")},
		"nobody's":                             {},
	} {
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{
			Disks: Summary(old, at), Acquisition: &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalNew}, Installs: tc.installs,
		}}
		d := &v1alpha1.MeshiHostDisks{Spec: v1alpha1.MeshiHostDisksSpec{Decision: tc.dec}, Status: v1alpha1.MeshiHostDisksStatus{Survey: sv}}
		if got := ByRule(h, tc.dec); got != tc.rule {
			t.Errorf("%s: by the rule %t", name, got)
		}
		if want := tc.dec != nil && tc.dec.Survey != "" && !tc.rule; NothingToLose(h, d, now) != want {
			t.Errorf("%s: a running system may be cut off: %t", name, !want)
		}
		own := tc.rule && tc.dec.Source == v1alpha1.DecisionByPerson
		for where, w := range map[string]struct {
			waiting   *v1alpha1.HostWaiting
			elsewhere bool
		}{
			"nowhere known":                    {nil, tc.rule},
			"ready in the rescue system":       {&v1alpha1.HostWaiting{State: v1alpha1.WaitingReady}, false},
			"silent there":                     {&v1alpha1.HostWaiting{State: v1alpha1.WaitingNoAnswer}, false},
			"in a rescue system, but not that": {&v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere, Runs: v1alpha1.WaitingRunsRescue}, tc.rule && !own},
			"nobody knows":                     {&v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere, Runs: v1alpha1.WaitingRunsUnknown}, tc.rule},
			"its own system":                   {&v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere}, tc.rule},
		} {
			if h.Status.Waiting = w.waiting; Elsewhere(h, tc.dec) != w.elsewhere {
				t.Errorf("%s, %s: elsewhere %t", name, where, !w.elsewhere)
			}
		}
	}
}
