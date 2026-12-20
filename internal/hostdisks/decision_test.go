// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// kept is a decision as a MeshiHostDisks keeps it, made by anna at at.
func kept(t *testing.T, s *disks.Survey, w disks.Wish, at time.Time, free bool) *v1alpha1.DiskDecision {
	t.Helper()
	d, plan := Make(s, w, disks.Machine{UUID: "3f2504e0-4f89-41d3-9a0c-0305e82c3301"})
	if d == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := Text(d)
	if err != nil {
		t.Fatal(err)
	}
	out := &v1alpha1.DiskDecision{Text: text, Hash: d.Hash(), Free: free, Source: v1alpha1.DecisionByPerson, By: "user:anna", At: metav1.NewTime(at), Expires: Expires(d, at)}
	if s != nil {
		out.Survey = s.Hash()
	}
	return out
}

// TestMakeAndRead: a decision made from a look and one made without are
// kept as text and read back; a kept decision that is not what it says
// cannot be read, and the error does not repeat what it holds.
func TestMakeAndRead(t *testing.T) {
	at := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	data := survey(t, inspecttest.DisksData)
	k := kept(t, data, disks.Wish{Way: disks.WayErase}, at, false)
	d, err := ReadDecision(k)
	if err != nil || d.Way != disks.WayErase || d.Allow != disks.AllowListed {
		t.Fatalf("%+v, %v", d, err)
	}
	if k.Expires == nil || !k.Expires.Time.Equal(at.Add(30*24*time.Hour)) {
		t.Errorf("a decision that loses data runs out after 30 days: %v", k.Expires)
	}
	if old := kept(t, survey(t, inspecttest.DisksOldSystem), disks.Wish{Way: disks.WayErase}, at, false); old.Expires != nil {
		t.Errorf("a decision that loses an old system runs out: %v", old.Expires)
	}
	blind := kept(t, nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank}, at, false)
	if d, err := ReadDecision(blind); err != nil || d.Allow != disks.AllowBlank || blind.Expires != nil {
		t.Errorf("without a look: %+v, %v", d, err)
	}

	for name, tc := range map[string]struct {
		change func(*v1alpha1.DiskDecision)
		want   string
	}{
		"no JSON":           {func(k *v1alpha1.DiskDecision) { k.Text = `{"secret-label": 1` }, "no JSON"},
		"another hash":      {func(k *v1alpha1.DiskDecision) { k.Hash = strings.Repeat("0", 64) }, "its hash is not that of its text"},
		"listed, no survey": {func(k *v1alpha1.DiskDecision) { k.Survey = "" }, "names no survey"},
		"another format": {func(k *v1alpha1.DiskDecision) {
			k.Text = strings.Replace(k.Text, `"format":1`, `"format":9`, 1)
		}, "format"},
	} {
		c := k.DeepCopy()
		tc.change(c)
		_, err := ReadDecision(c)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret-label") || strings.Contains(err.Error(), "pgdata") {
			t.Errorf("%s: %v", name, err)
		}
	}
	b := blind.DeepCopy()
	b.Survey = data.Hash()
	if _, err := ReadDecision(b); err == nil || !strings.Contains(err.Error(), "without a look") {
		t.Errorf("a decision without a look that names a survey: %v", err)
	}
}

// TestMakeWithoutLook: without a look the wish must say what may be on
// the disks; what ump refuses comes back as a problem of its field.
func TestMakeWithoutLook(t *testing.T) {
	for name, tc := range map[string]struct {
		w             disks.Wish
		field, inText string
	}{
		"listed":       {disks.Wish{Way: disks.WayErase}, "allow", "nobody has looked"},
		"listed again": {disks.Wish{Way: disks.WayErase, Allow: disks.AllowListed}, "allow", "ifBlank, ifOldSystem or anything"},
		"other way":    {disks.Wish{Way: "wipe", Allow: disks.AllowBlank}, "way", "way"},
	} {
		d, plan := Make(nil, tc.w, disks.Machine{})
		if d != nil || len(plan.Problems) != 1 || plan.Problems[0].Field != tc.field || !strings.Contains(plan.Problems[0].Text, tc.inText) {
			t.Errorf("%s: %+v, %+v", name, d, plan.Problems)
		}
		if plan.Gone == nil || plan.Stays == nil || plan.Disks == nil || plan.Warnings == nil {
			t.Errorf("%s: the plan has null lists: %+v", name, plan)
		}
	}
	for _, allow := range []string{disks.AllowBlank, disks.AllowOldSystem, disks.AllowAnything} {
		d, plan := Make(nil, disks.Wish{Way: disks.WayErase, Allow: allow}, disks.Machine{UUID: "3f2504e0-4f89-41d3-9a0c-0305e82c3301"})
		if d == nil || len(plan.Problems) != 0 || d.Allow != allow || d.Machine.UUID == "" {
			t.Errorf("%s: %+v, %+v", allow, d, plan.Problems)
		}
	}
}

// TestNeedsName: the typed name is asked where the server is freed for
// others and something known is lost or nothing was seen, and for a
// decision without a look that takes whatever is on the disks.
func TestNeedsName(t *testing.T) {
	data, old := survey(t, inspecttest.DisksData), survey(t, inspecttest.DisksOldSystem)
	decide := func(s *disks.Survey, w disks.Wish) *disks.Decision {
		d, plan := Make(s, w, disks.Machine{})
		if d == nil {
			t.Fatalf("%+v", plan.Problems)
		}
		return d
	}
	erase := disks.Wish{Way: disks.WayErase}
	for name, tc := range map[string]struct {
		d          *disks.Decision
		free, want bool
	}{
		"data":                 {decide(data, erase), false, false},
		"data, free":           {decide(data, erase), true, true},
		"old system, free":     {decide(old, erase), true, false},
		"blank, no look":       {decide(nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank}), false, false},
		"blank, no look, free": {decide(nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank}), true, true},
		"anything":             {decide(nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowAnything}), false, true},
	} {
		if got := NeedsName(tc.d, tc.free); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// TestJudge: what DisksFree says, for every reason, and which comes first.
func TestJudge(t *testing.T) {
	at := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	now := at.Add(time.Hour)
	data := survey(t, inspecttest.DisksData)
	erase := disks.Wish{Way: disks.WayErase}
	decided := kept(t, data, erase, at, false)
	free := kept(t, data, erase, at, true)
	blind := kept(t, nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowOldSystem}, at, false)
	broken := decided.DeepCopy()
	broken.Hash = strings.Repeat("0", 64)
	changed := &v1alpha1.DiskCheck{
		At: metav1.NewTime(at.Add(time.Minute)), Result: v1alpha1.DiskCheckDifferent, Decision: decided.Hash, Survey: strings.Repeat("2", 64),
		Differences: []string{"data/mail (40 GB) is new. It would be lost", "data/pg grew"},
	}
	// a check of the survey the decision was made from, older than it
	before := changed.DeepCopy()
	before.At, before.Survey = metav1.NewTime(at.Add(-time.Minute)), decided.Survey
	// a later look by a clock behind the one of the replica that saved
	// the decision
	behind := changed.DeepCopy()
	behind.At = metav1.NewTime(at.Add(-time.Second))
	other := changed.DeepCopy()
	other.Decision = strings.Repeat("1", 64)
	same := changed.DeepCopy()
	same.Result, same.Differences = v1alpha1.DiskCheckSame, nil

	for name, tc := range map[string]struct {
		looked bool
		word   string
		kept   *v1alpha1.DiskDecision
		check  *v1alpha1.DiskCheck
		now    time.Time
		status metav1.ConditionStatus
		reason string
		msg    string
		state  v1alpha1.DisksDecisionState
	}{
		"not looked":         {false, disks.NotLooked, nil, nil, now, metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, "meshi has not read its disks", v1alpha1.DecisionNone},
		"blank":              {true, disks.Blank, nil, nil, now, metav1.ConditionTrue, v1alpha1.DisksFreeBlank, "its disks look empty", v1alpha1.DecisionNone},
		"data":               {true, disks.HasData, nil, nil, now, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "there is something on its disks: decide what happens to it", v1alpha1.DecisionNone},
		"old system":         {true, disks.OldSystem, nil, nil, now, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "there is something on its disks: decide what happens to it", v1alpha1.DecisionNone},
		"decided":            {true, disks.HasData, decided, nil, now, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna: ready to install", v1alpha1.DecisionDecided},
		"decided, same":      {true, disks.HasData, decided, same, now, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna: ready to install", v1alpha1.DecisionDecided},
		"freed":              {true, disks.HasData, free, nil, now, metav1.ConditionTrue, v1alpha1.DisksFreeFreed, "anna said on 17 Dec that its disks may be erased", v1alpha1.DecisionFree},
		"freed last year":    {true, disks.HasData, kept(t, data, erase, at.AddDate(0, 0, -10), true), nil, time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC), metav1.ConditionTrue, v1alpha1.DisksFreeFreed, "anna said on 7 Dec 2026 that its disks may be erased", v1alpha1.DecisionFree},
		"changed":            {true, disks.HasData, decided, changed, now, metav1.ConditionFalse, v1alpha1.DisksFreeChanged, "the disks changed since anna decided: data/mail (40 GB) is new (and 1 more)", v1alpha1.DecisionChanged},
		"changed, run out":   {true, disks.HasData, decided, changed, at.Add(31 * 24 * time.Hour), metav1.ConditionFalse, v1alpha1.DisksFreeChanged, "the disks changed since anna decided", v1alpha1.DecisionChanged},
		"check before":       {true, disks.HasData, decided, before, now, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided},
		"clock behind":       {true, disks.HasData, free, behind, now, metav1.ConditionFalse, v1alpha1.DisksFreeChanged, "the disks changed since anna decided: data/mail (40 GB) is new", v1alpha1.DecisionChanged},
		"check of another":   {true, disks.HasData, decided, other, now, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided},
		"run out":            {true, disks.HasData, decided, nil, at.Add(30 * 24 * time.Hour), metav1.ConditionFalse, v1alpha1.DisksFreeRunOut, "the decision is older than 30 days", v1alpha1.DecisionRunOut},
		"a second before":    {true, disks.HasData, decided, nil, at.Add(30*24*time.Hour - time.Second), metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided},
		"free, run out":      {true, disks.HasData, free, nil, at.Add(30 * 24 * time.Hour), metav1.ConditionFalse, v1alpha1.DisksFreeRunOut, "older than 30 days", v1alpha1.DecisionRunOut},
		"listed, no look":    {false, disks.NotLooked, decided, nil, now, metav1.ConditionUnknown, v1alpha1.DisksFreeNotLooked, "meshi has not read its disks", v1alpha1.DecisionDecided},
		"blind":              {false, disks.NotLooked, blind, nil, now, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna: ready to install", v1alpha1.DecisionDecided},
		"blind, looked":      {true, disks.HasData, blind, nil, now, metav1.ConditionFalse, v1alpha1.DisksFreeDecided, "decided by anna", v1alpha1.DecisionDecided},
		"cannot be read":     {true, disks.HasData, broken, nil, now, metav1.ConditionFalse, v1alpha1.DisksFreeUndecided, "decide what happens to it (the decision about them cannot be read: its hash is not that of its text)", v1alpha1.DecisionNone},
		"blank, cannot read": {true, disks.Blank, broken, nil, now, metav1.ConditionTrue, v1alpha1.DisksFreeBlank, "its disks look empty", v1alpha1.DecisionNone},
	} {
		v := judge(tc.looked, tc.word, tc.kept, tc.check, tc.now)
		if v.Status != tc.status || v.Reason != tc.reason || !strings.Contains(v.Message, tc.msg) || v.State != tc.state {
			t.Errorf("%s: %+v", name, v)
		}
		if tc.state == v1alpha1.DecisionNone {
			if v.At != nil || v.By != "" || v.Way != "" || v.Expires != nil {
				t.Errorf("%s: a decision is named: %+v", name, v)
			}
			continue
		}
		if v.At == nil || !v.At.Equal(&tc.kept.At) || v.By != "user:anna" || v.Way != disks.WayErase || v.Words == "" {
			t.Errorf("%s: %+v", name, v)
		}
		if runs := tc.kept.Expires != nil && tc.now.Before(tc.kept.Expires.Time); runs != (v.Expires != nil) {
			t.Errorf("%s: expires %v", name, v.Expires)
		}
	}
}

// TestFreeReadsSurvey: Free takes the word from the host's summary when it
// is of the kept survey, and reads the survey when it is not.
func TestFreeReadsSurvey(t *testing.T) {
	at := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	s := survey(t, inspecttest.DisksEmpty)
	sv, err := Encode(s, at, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	d := &v1alpha1.MeshiHostDisks{Status: v1alpha1.MeshiHostDisksStatus{Survey: sv}}
	h := &v1alpha1.MeshiHost{}
	if v := Free(h, d, at); v.Reason != v1alpha1.DisksFreeBlank {
		t.Errorf("without a summary: %+v", v)
	}
	sum := Summary(s, at)
	sum.Word = v1alpha1.DisksHasData
	h.Status.Disks = sum
	if v := Free(h, d, at); v.Reason != v1alpha1.DisksFreeUndecided {
		t.Errorf("the summary of this survey says has-data: %+v", v)
	}
	sum.At = &metav1.Time{Time: at.Add(-time.Hour)}
	if v := Free(h, d, at); v.Reason != v1alpha1.DisksFreeBlank {
		t.Errorf("the summary of another survey: %+v", v)
	}
	if v := Free(h, nil, at); v.Reason != v1alpha1.DisksFreeNotLooked {
		t.Errorf("without MeshiHostDisks: %+v", v)
	}
	d.Status.Survey.Format = 9
	if v := Free(&v1alpha1.MeshiHost{}, d, at); v.Reason != v1alpha1.DisksFreeNotLooked {
		t.Errorf("a survey of another format: %+v", v)
	}
}

// TestLossAndWords: what a decision loses, in records and in words: at
// most 20 names and then how many more, no carriers, swap or empty
// things, never a folder.
func TestLossAndWords(t *testing.T) {
	d, _ := Make(survey(t, inspecttest.DisksData), disks.Wish{Way: disks.WayErase}, disks.Machine{})
	l := LossOf(d)
	if l.Count != 7 || l.Used <= 0 || len(l.Names) != 7 || l.Names[0] != "data/pg" {
		t.Errorf("loss %+v", l)
	}
	for _, n := range l.Names {
		if strings.HasPrefix(n, "/") {
			t.Errorf("a folder is named: %q", n)
		}
	}
	if got := Describe(d); got != "erase everything: 7 things are lost, about 772 GB used" {
		t.Errorf("words %q", got)
	}
	old, _ := Make(survey(t, inspecttest.DisksOldSystem), disks.Wish{Way: disks.WayErase}, disks.Machine{})
	if got := Describe(old); got != "erase everything: an old system is lost, 3.1 GB used" {
		t.Errorf("words %q", got)
	}
	blank, _ := Make(survey(t, inspecttest.DisksEmpty), disks.Wish{Way: disks.WayErase}, disks.Machine{})
	if got := Describe(blank); got != "erase everything: nothing is lost" {
		t.Errorf("words %q", got)
	}
	for allow, want := range map[string][2]string{
		disks.AllowBlank:     {"without a look: only if it is blank", "without a look, only if it is blank"},
		disks.AllowOldSystem: {"without a look: only if it is blank or has an old system and nothing else", "without a look, only if it is blank or has an old system and nothing else"},
		disks.AllowAnything:  {"without a look: whatever is on it may be lost", "without a look, whatever is on it may be lost"},
	} {
		b, _ := Make(nil, disks.Wish{Way: disks.WayErase, Allow: allow}, disks.Machine{})
		if got, way := Describe(b), Way(b); got != want[0] || way != want[1] {
			t.Errorf("%s: %q, way %q", allow, got, way)
		}
	}
	if way := Way(old); way != "erase everything" {
		t.Errorf("way %q", way)
	}
	if way := Way(&disks.Decision{Way: disks.WayDisks, Allow: disks.AllowListed}); way != "disk by disk" {
		t.Errorf("way %q", way)
	}

	many := &disks.Decision{Way: disks.WayErase, Allow: disks.AllowListed}
	for i := range 25 {
		many.Gone = append(many.Gone, disks.Item{Name: fmt.Sprintf("data/v%d", i), Role: disks.RoleData, Used: 1000})
	}
	many.Gone = append(many.Gone, disks.Item{Name: "md0", Role: disks.RoleCarrier}, disks.Item{Name: "swap", Role: disks.RoleSwap}, disks.Item{Name: "more", Count: 3})
	l = LossOf(many)
	if l.Count != 28 || l.Used != 25000 || len(l.Names) != 21 || l.Names[20] != "and 8 more" {
		t.Errorf("loss %+v", l)
	}
}

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 B", 999: "999 B", 1000: "1 KB", 3_100_000_256: "3.1 GB", 40_000_000_000: "40 GB",
		740_000_000_000: "740 GB", 999_600_000_000: "1 TB", 4_000_787_030_016: "4 TB", -5: "0 B",
	} {
		if got := Size(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}

// TestDifferences: what a check keeps of the differences, and what the
// condition says of one.
func TestDifferences(t *testing.T) {
	var diffs []disks.Difference
	for i := range 40 {
		diffs = append(diffs, disks.Difference{Text: fmt.Sprintf("%d %s", i, strings.Repeat("x", 300))})
	}
	got := Differences(diffs)
	if len(got) != v1alpha1.MaxDiskDifferences {
		t.Fatalf("%d differences kept", len(got))
	}
	for _, d := range got {
		if n := len([]rune(d)); n > v1alpha1.MaxDiskDifference || !strings.HasSuffix(d, "...") {
			t.Errorf("a difference of %d characters", n)
		}
	}
	if got := Differences(nil); got == nil || len(got) != 0 {
		t.Errorf("no differences: %#v", got)
	}

	data, mail := survey(t, inspecttest.DisksData), survey(t, inspecttest.DisksDataMail)
	changed := Compare(data, mail)
	if len(changed) != 1 || WhatChanged(changed[0].Text) != "data/mail (40 GB) is new" {
		t.Errorf("compared with the look before: %+v", changed)
	}
	if back := Compare(mail, data); len(back) != 0 {
		t.Errorf("less is no difference: %+v", back)
	}
	if got := WhatChanged("the machine is another one."); got != "the machine is another one" {
		t.Errorf("%q", got)
	}
}
