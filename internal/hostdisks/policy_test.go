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
