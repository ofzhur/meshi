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

// TestNothingToLose: only a decision that a person made about what is there, or
// about whatever may be there, lets everything go; and only as long as it holds.
func TestNothingToLose(t *testing.T) {
	at := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	now := at.Add(time.Hour)
	data, old, empty := survey(t, inspecttest.DisksData), survey(t, inspecttest.DisksOldSystem), survey(t, inspecttest.DisksEmpty)
	erase := disks.Wish{Way: disks.WayErase}
	allows := func(allow string) disks.Wish { return disks.Wish{Way: disks.WayErase, Allow: allow} }
	changed := func(dec *v1alpha1.DiskDecision) *v1alpha1.DiskCheck {
		return &v1alpha1.DiskCheck{
			At: metav1.NewTime(at.Add(time.Minute)), Result: v1alpha1.DiskCheckDifferent, Decision: dec.Hash, Survey: strings.Repeat("2", 64),
			Differences: []string{"data/mail (40 GB) is new. It would be lost"},
		}
	}
	// a decision that leaves a volume with data, as one does with a volume of the
	// provider that nobody ticked
	leaves := func() *v1alpha1.DiskDecision {
		d := decided(t, data, erase)
		d.Stays = append(d.Stays, d.Gone[len(d.Gone)-1])
		if !holdsData(d.Stays[len(d.Stays)-1]) {
			t.Fatalf("%+v holds no data", d.Stays)
		}
		text, err := Text(d)
		if err != nil {
			t.Fatal(err)
		}
		return &v1alpha1.DiskDecision{Text: text, Hash: d.Hash(), By: "user:anna", At: metav1.NewTime(at)}
	}()
	lvm := lvmServer(t)
	wrote := metav1.NewTime(at.Add(time.Minute))
	broken := kept(t, data, erase, at, false)
	broken.Hash = strings.Repeat("0", 64)
	for name, tc := range map[string]struct {
		looked   *disks.Survey
		decision *v1alpha1.DiskDecision
		check    bool
		now      time.Time
		installs []v1alpha1.HostInstall
		want     bool
	}{
		"nobody decided about data":        {looked: data, now: now},
		"nobody decided about empty disks": {looked: empty, now: now},
		"nobody looked, nobody decided":    {now: now},
		"what the look found":              {looked: data, decision: kept(t, data, erase, at, false), now: now, want: true},
		"what the look found, freed":       {looked: data, decision: kept(t, data, erase, at, true), now: now, want: true},
		"an old system that the look found": {
			looked: old, decision: kept(t, old, erase, at, false), now: now, want: true,
		},
		"it changed since":                    {looked: data, decision: kept(t, data, erase, at, false), check: true, now: now},
		"it ran out":                          {looked: data, decision: kept(t, data, erase, at, false), now: at.Add(31 * 24 * time.Hour)},
		"cannot be read":                      {looked: data, decision: broken, now: now},
		"it leaves a volume with data":        {looked: data, decision: leaves, now: now},
		"empty disks":                         {looked: empty, decision: kept(t, empty, erase, at, false), now: now},
		"keep":                                {looked: lvm, decision: kept(t, lvm, disks.Wish{Way: disks.WayKeep}, at, false), now: now},
		"whatever is there":                   {looked: data, decision: kept(t, nil, allows(disks.AllowAnything), at, false), now: now, want: true},
		"whatever is there, nobody looked":    {decision: kept(t, nil, allows(disks.AllowAnything), at, false), now: now, want: true},
		"whatever is there, ran out":          {looked: data, decision: kept(t, nil, allows(disks.AllowAnything), at, false), now: at.Add(31 * 24 * time.Hour)},
		"only an old system":                  {looked: old, decision: kept(t, nil, allows(disks.AllowOldSystem), at, false), now: now},
		"only empty disks":                    {looked: empty, decision: kept(t, nil, allows(disks.AllowBlank), at, false), now: now},
		"only empty disks, and nobody looked": {decision: kept(t, nil, allows(disks.AllowBlank), at, false), now: now},
		"installed since the look": {
			looked: data, decision: kept(t, data, erase, at, false), now: now,
			installs: []v1alpha1.HostInstall{{OperationID: "op-1", State: v1alpha1.InstallSucceeded, StartedAt: &wrote}},
		},
	} {
		h, d := &v1alpha1.MeshiHost{}, &v1alpha1.MeshiHostDisks{}
		h.Status.Installs = tc.installs
		d.Spec.Decision = tc.decision
		if tc.looked != nil {
			sv, err := Encode(tc.looked, at, "0123456789abcdef")
			if err != nil {
				t.Fatal(err)
			}
			d.Status.Survey, h.Status.Disks = sv, Summary(tc.looked, at)
		}
		if tc.check {
			d.Status.LastCheck = changed(tc.decision)
		}
		if got := NothingToLose(h, d, tc.now); got != tc.want {
			t.Errorf("%s: %v, want %v (%+v)", name, got, tc.want, Free(h, d, tc.now))
		}
	}
	if NothingToLose(&v1alpha1.MeshiHost{}, nil, now) {
		t.Error("nothing is kept of the disks, and nothing is to lose")
	}
}
