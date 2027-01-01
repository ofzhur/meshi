// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostdisks

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// lvmServer is a look at installtest's server whose data can be kept: a
// root and /home in the volume group "system", and the group "data" with
// two volumes on two other disks.
func lvmServer(t *testing.T) *disks.Survey {
	t.Helper()
	m, err := installtest.Start(installtest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.SetDisks(installtest.LVMSurvey()); err != nil {
		t.Fatal(err)
	}
	return m.Disks()
}

// decided is the decision of a wish; the test fails without one.
func decided(t *testing.T, s *disks.Survey, w disks.Wish) *disks.Decision {
	t.Helper()
	d, plan := Make(s, w, disks.Machine{})
	if d == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	return d
}

// TestKept: what the way keep leaves, counted and named: not what carries
// the volumes, not the boot partitions, and not the old root where its
// files are kept in a folder.
func TestKept(t *testing.T) {
	s := lvmServer(t)
	for _, tc := range []struct {
		name          string
		wish          disks.KeepWish
		kept          int
		names, beside string
	}{
		{name: "everything", kept: 3, names: `"system" (1 volume) and "data" (2 volumes)`, beside: `"system" (1 volume)`},
		{name: "the old root's files as well", wish: disks.KeepWish{KeepRoot: true}, kept: 3, names: `"system" (1 volume) and "data" (2 volumes)`, beside: `"system" (1 volume)`},
		{name: "without /home", wish: disks.KeepWish{Format: []string{thing(t, s, "system/home")}}, kept: 2, names: `"data" (2 volumes)`},
	} {
		d := decided(t, s, disks.Wish{Way: disks.WayKeep, Keep: &tc.wish})
		if n := len(Kept(d)); n != tc.kept {
			t.Errorf("%s: %d kept: %+v", tc.name, n, Kept(d))
		}
		if names, many := KeptNames(d); names != tc.names || many != strings.Contains(tc.names, " and ") {
			t.Errorf("%s: %s, many %v", tc.name, names, many)
		}
		if names, _ := KeptBeside(d); names != tc.beside {
			t.Errorf("%s: beside the old system %q", tc.name, names)
		}
		if Way(d) != "keep the data, replace the system" || !strings.HasPrefix(Describe(d), Way(d)) {
			t.Errorf("%s: %q, %q", tc.name, Way(d), Describe(d))
		}
	}
}

// TestKeptBtrfs: an old root that is one subvolume of a btrfs with others:
// the file system stays for those, with the old root's files kept or not,
// and counts once.
func TestKeptBtrfs(t *testing.T) {
	s := survey(t, inspecttest.DisksOldSystem)
	old := &s.Systems[0]
	i := slices.IndexFunc(s.Things, func(th disks.Thing) bool { return th.Key == old.Root })
	root := &s.Things[i]
	root.Holds, root.At, root.Folders, old.Subvol = "btrfs", []string{"/", "/home"}, nil, "@"
	for i := range old.Mounts {
		if m := &old.Mounts[i]; m.At == "/" {
			m.Type, m.Subvol = "btrfs", "@"
		}
	}
	old.Mounts = append(old.Mounts, disks.SystemMount{At: "/home", Type: "btrfs", Subvol: "@home", Thing: old.Root})
	const name = "nvme0n1p3 on S4GENA0M200001"
	for _, keepRoot := range []bool{false, true} {
		d := decided(t, s, disks.Wish{Way: disks.WayKeep, Keep: &disks.KeepWish{KeepRoot: keepRoot}})
		if kept := Kept(d); len(kept) != 1 || kept[0].Name != name {
			t.Errorf("the old root's files kept: %v: %+v", keepRoot, kept)
		}
		names, _ := KeptNames(d)
		if beside, _ := KeptBeside(d); names != name || beside != name {
			t.Errorf("the old root's files kept: %v: %q, beside the old system %q", keepRoot, names, beside)
		}
	}
	// without another subvolume in use the root is all there is
	old.Mounts, root.At = old.Mounts[:len(old.Mounts)-1], []string{"/"}
	if kept := Kept(decided(t, s, disks.Wish{Way: disks.WayKeep, Keep: &disks.KeepWish{KeepRoot: true}})); len(kept) != 0 {
		t.Errorf("a root alone: %+v", kept)
	}
}

func thing(t *testing.T, s *disks.Survey, name string) string {
	t.Helper()
	for _, th := range s.Things {
		if th.Name == name {
			return th.Key
		}
	}
	t.Fatalf("no %s", name)
	return ""
}

// TestKeepWithoutMounts: a look that says nothing of what the old system
// mounts, as meshi's older ones do, is no ground to keep the data; it is for
// everything else, and where another system than the one that goes has none.
func TestKeepWithoutMounts(t *testing.T) {
	s, keep := lvmServer(t), disks.Wish{Way: disks.WayKeep}
	s.Systems[0].Mounts = nil
	d, plan := Make(s, keep, disks.Machine{})
	if d != nil || len(plan.Problems) != 1 || plan.Problems[0].Field != "way" || !strings.Contains(plan.Problems[0].Text, "look at the server again") {
		t.Errorf("decision %v, problems %+v", d != nil, plan.Problems)
	}
	decided(t, s, disks.Wish{Way: disks.WayErase})

	s = lvmServer(t)
	other := thing(t, s, "data/backup")
	s.Systems = append(s.Systems, disks.System{Name: "Debian 11", ID: "debian", Version: "11", Root: other})
	keep.Keep = &disks.KeepWish{Root: s.Systems[0].Root}
	decided(t, s, keep)
	keep.Keep = &disks.KeepWish{Root: other}
	if d, _ := Make(s, keep, disks.Machine{}); d != nil {
		t.Error("the system without any can be replaced")
	}
}

// TestNamesOf: a few names, and how many more.
func TestNamesOf(t *testing.T) {
	item := func(kind, name string) disks.Item { return disks.Item{Kind: kind, Name: name} }
	for _, tc := range []struct {
		items []disks.Item
		want  string
		many  bool
	}{
		{nil, "", false},
		{[]disks.Item{item(disks.KindPartition, "sdb1")}, "sdb1", false},
		{[]disks.Item{item(disks.KindVolume, "data/a"), item(disks.KindPartition, "sdb1"), item(disks.KindVolume, "data/b")}, `"data" (2 volumes) and sdb1`, true},
		{
			[]disks.Item{item(disks.KindPartition, "a"), item(disks.KindPartition, "b"), item(disks.KindPartition, "c"), item(disks.KindPartition, "d"), item(disks.KindPartition, "e"), item(disks.KindPartition, "f")},
			"a, b, c, d and 2 more", true,
		},
	} {
		if got, many := namesOf(tc.items); got != tc.want || many != tc.many {
			t.Errorf("%q, %v; want %q", got, many, tc.want)
		}
	}
}

// TestJudgeKeepsData: a server whose data is kept is never free for
// others, whatever stands beside the decision; it runs out, and changes,
// like another one. A decision that leaves whole disks alone keeps nothing
// on a disk it writes to.
func TestJudgeKeepsData(t *testing.T) {
	s, now := lvmServer(t), time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	keep := disks.Wish{Way: disks.WayKeep}
	for _, free := range []bool{false, true} {
		k := kept(t, s, keep, now, free)
		v := judge(true, s.Word(), k, nil, now)
		if v.Status != metav1.ConditionFalse || v.Reason != v1alpha1.DisksFreeKeepsData || v.Message != "its data is to be kept: it can be installed, not claimed" || v.State != v1alpha1.DecisionDecided || v.Way != disks.WayKeep {
			t.Errorf("free %v: %+v", free, v)
		}
	}
	k := kept(t, s, keep, now, false)
	check := &v1alpha1.DiskCheck{Result: v1alpha1.DiskCheckDifferent, Decision: k.Hash, Survey: "another", At: metav1.NewTime(now.Add(time.Minute)), Differences: []string{"data/backup was to stay, and it is not there"}}
	if v := judge(true, s.Word(), k, check, now); v.Reason != v1alpha1.DisksFreeChanged || v.State != v1alpha1.DecisionChanged {
		t.Errorf("changed: %+v", v)
	}
	expires := metav1.NewTime(now.Add(-time.Minute))
	k.Expires = &expires
	if v := judge(true, s.Word(), k, nil, now); v.Reason != v1alpha1.DisksFreeRunOut {
		t.Errorf("run out: %+v", v)
	}
	wish := disks.Wish{Way: disks.WayDisks}
	for _, d := range s.Disks {
		use := disks.UseLeave
		if d.Name == "nvme0n1" {
			use = disks.UseSystem
		}
		wish.Disks = append(wish.Disks, disks.DiskWish{Key: d.Key, Use: use})
	}
	if v := judge(true, s.Word(), kept(t, s, wish, now, false), nil, now); v.Reason != v1alpha1.DisksFreeDecided {
		t.Errorf("disk by disk: %+v", v)
	}
	if v := judge(true, s.Word(), kept(t, s, wish, now, true), nil, now); v.Reason != v1alpha1.DisksFreeFreed {
		t.Errorf("disk by disk, free: %+v", v)
	}
}

// TestMakeFor: some systems cannot replace another one in its partitions:
// the plan says so, in ump's words, and there is no decision.
func TestMakeFor(t *testing.T) {
	s := lvmServer(t)
	keep := disks.Wish{Way: disks.WayKeep}
	for _, tc := range []struct {
		needs disks.Needs
		want  string
	}{
		{disks.Needs{}, ""},
		{disks.Needs{OS: "debian-13", Family: "image"}, ""},
		{disks.Needs{OS: "nixos-25.11", Family: "nixos"}, "NixOS cannot be put into existing partitions yet: choose disk by disk"},
		{disks.Needs{OS: "talos-1.12", Family: "talos"}, "Talos cannot be put into existing partitions yet: choose disk by disk"},
	} {
		d, plan := MakeFor(s, keep, disks.Machine{}, tc.needs)
		text := ""
		for _, p := range plan.Problems {
			text += p.Text
		}
		if text != tc.want || (d != nil) != (tc.want == "") {
			t.Errorf("%+v: %+v, %q", tc.needs, d, text)
		}
	}
	old := survey(t, inspecttest.DisksOldSystem)
	if d := decided(t, old, keep); len(Kept(d)) != 0 {
		t.Errorf("an old system with nothing beside it: %+v", Kept(d))
	}
	if names, _ := KeptNames(decided(t, old, keep)); names != "" {
		t.Errorf("names %q", names)
	}
}

// TestCanFormat: what stays may be named as to be formatted where ump
// takes it, and only there: on the plain server, with volumes that are
// locked, mounted twice or hold what nobody makes, and on a btrfs over two
// disks. Each item is found again in the survey.
func TestCanFormat(t *testing.T) {
	mounted := func(s *disks.Survey, name string) *disks.Thing {
		for i := range s.Things {
			if s.Things[i].Name == name {
				return &s.Things[i]
			}
		}
		t.Fatalf("no %s", name)
		return nil
	}
	for name, change := range map[string]func(*disks.Survey){
		"plain": func(*disks.Survey) {},
		"locked": func(s *disks.Survey) {
			mounted(s, "data/pg").Holds, mounted(s, "data/pg").Role = "crypto_LUKS", disks.RoleClosed
		},
		"zfs": func(s *disks.Survey) { mounted(s, "data/pg").Holds = "zfs_member" },
		"twice": func(s *disks.Survey) {
			pg := mounted(s, "data/pg")
			s.Systems[0].Mounts = append(s.Systems[0].Mounts, disks.SystemMount{At: "/srv/pg", Type: "xfs", Thing: pg.Key})
		},
		"/var": func(s *disks.Survey) {
			home := mounted(s, "system/home")
			for i := range s.Systems[0].Mounts {
				if m := &s.Systems[0].Mounts[i]; m.Thing == home.Key {
					m.At = "/var"
				}
			}
			home.At = []string{"/var"}
		},
		"btrfs over two": func(s *disks.Survey) {
			pg, backup := mounted(s, "data/pg"), mounted(s, "data/backup")
			pg.Holds, backup.Holds, s.Systems[0].Mounts[3].Type = "btrfs", "btrfs", "btrfs"
			for _, id := range pg.Contents {
				if id.Kind == disks.IDFS {
					backup.Contents = append(slices.DeleteFunc(backup.Contents, func(i disks.Identity) bool { return i.Kind == disks.IDFS }), id)
				}
			}
		},
	} {
		s := lvmServer(t)
		change(s)
		d := decided(t, s, disks.Wish{Way: disks.WayKeep})
		can := 0
		for _, it := range append(slices.Clone(d.Stays), d.Gone...) {
			key := KeyOf(s, it)
			if key == "" {
				t.Errorf("%s: %s is not found in its survey", name, it.Name)
				continue
			}
			if !slices.ContainsFunc(d.Stays, func(o disks.Item) bool { return sameThing(o, it) }) {
				continue
			}
			with, plan := Make(s, disks.Wish{Way: disks.WayKeep, Keep: &disks.KeepWish{Format: []string{key}}}, disks.Machine{})
			if got := CanFormat(d, it); got != (with != nil) {
				t.Errorf("%s: %s can be formatted: %v, ump: %+v", name, it.Name, got, plan.Problems)
			} else if got {
				can++
			}
		}
		if can == 0 {
			t.Errorf("%s: nothing can be formatted", name)
		}
	}

	// two things that nothing tells apart are neither of them
	s := lvmServer(t)
	d := decided(t, s, disks.Wish{Way: disks.WayKeep})
	twin := s.Things[len(s.Things)-1]
	twin.Key = "t99"
	s.Things = append(s.Things, twin)
	if key := KeyOf(s, d.Stays[len(d.Stays)-1]); key != "" {
		t.Errorf("a thing that is there twice has the key %s", key)
	}
	erase := decided(t, lvmServer(t), disks.Wish{Way: disks.WayErase})
	for _, it := range erase.Gone {
		if len(MountsOf(erase, it)) != 0 {
			t.Errorf("%s has mounts with another way", it.Name)
		}
	}
	if MountsOf(nil, disks.Item{}) != nil {
		t.Error("mounts without a decision")
	}
}

// installedHost is a host with one install, which keeps the data and has
// this decision.
func installedHost(state v1alpha1.InstallState, decision string, started time.Time) *v1alpha1.MeshiHost {
	at := metav1.NewTime(started)
	h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Provider: v1alpha1.ProviderInfo{ServerName: "node-1"}}}
	h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "op-1", Way: v1alpha1.DisksWayKeep, State: state, Decision: decision, StartedAt: &at}}
	return h
}

// TestFreeUnfinished: the decision of an install that keeps the data, wrote
// and did not go through holds for the next one: no look in between takes it
// back, nor its age, and it need not have that install's mark any more. Once
// the installer found that the system is gone which it is about, it is good
// for nothing.
func TestFreeUnfinished(t *testing.T) {
	s, now := lvmServer(t), time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	encoded, err := Encode(s, now, "op-1")
	if err != nil {
		t.Fatal(err)
	}
	was := metav1.NewTime(now.Add(-time.Minute))
	differs := func(text string) *v1alpha1.DiskCheck {
		return &v1alpha1.DiskCheck{Result: v1alpha1.DiskCheckDifferent, Survey: "another", At: metav1.NewTime(now), Differences: []string{text}}
	}
	missing := differs("data/backup was to stay, and it is not there")
	for _, tc := range []struct {
		name string
		// change is what is otherwise than after an install that failed
		// while it wrote.
		change func(*v1alpha1.MeshiHost, *v1alpha1.MeshiHostDisks)
		check  *v1alpha1.DiskCheck
		state  v1alpha1.DisksDecisionState
	}{
		{name: "nothing looked", state: v1alpha1.DecisionDecided},
		{name: "a look found something gone", check: missing, state: v1alpha1.DecisionDecided},
		{name: "saved again", check: missing, state: v1alpha1.DecisionDecided,
			change: func(_ *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) { d.Spec.Decision.UsedBy = "" }},
		{name: "the installer finds no old system", check: differs(NoOldSystem + "system/root"), state: v1alpha1.DecisionChanged},
		{name: "the installer finds another system", check: differs(ReplacedSystem + "system/root, and the decision is about another"), state: v1alpha1.DecisionChanged},
		{name: "another decision wrote", check: missing, state: v1alpha1.DecisionChanged,
			change: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiHostDisks) { h.Status.Installs[0].Decision = "another" }},
		{name: "another way wrote", check: missing, state: v1alpha1.DecisionChanged,
			change: func(h *v1alpha1.MeshiHost, _ *v1alpha1.MeshiHostDisks) {
				h.Status.Installs[0].Way = disks.WayErase
			}},
		{name: "nothing was written", check: missing, state: v1alpha1.DecisionChanged,
			change: func(_ *v1alpha1.MeshiHost, d *v1alpha1.MeshiHostDisks) { d.Status.Written = nil }},
	} {
		k := kept(t, s, disks.Wish{Way: disks.WayKeep}, now.Add(-time.Hour), false)
		k.UsedBy, k.Expires = "op-1", &was
		h := installedHost(v1alpha1.InstallFailed, k.Hash, now)
		d := &v1alpha1.MeshiHostDisks{Spec: v1alpha1.MeshiHostDisksSpec{Decision: k}}
		d.Status.Survey, d.Status.Written = encoded, &v1alpha1.DisksWritten{OperationID: "op-1"}
		if tc.check != nil {
			check := *tc.check
			check.Decision = k.Hash
			d.Status.LastCheck = &check
		}
		if tc.change != nil {
			tc.change(h, d)
		}
		v := Free(h, d, now)
		if v.State != tc.state || v.Status != metav1.ConditionFalse || (Unfinished(h, d) != nil) != (tc.state == v1alpha1.DecisionDecided || overAndDone(tc.check)) {
			t.Errorf("%s: %+v, want %s", tc.name, v, tc.state)
		}
		if tc.state == v1alpha1.DecisionDecided && (v.Reason != v1alpha1.DisksFreeKeepsData || v.Expires != nil) {
			t.Errorf("%s: %+v", tc.name, v)
		}
		if k.Expires == nil {
			t.Errorf("%s: the stored decision was changed", tc.name)
		}
	}
}

// TestFreeUsed: a decision that keeps the data and that an install went
// through with is about a system that is gone. One of another way is not
// the kind that anybody looks at again.
func TestFreeUsed(t *testing.T) {
	s, now := lvmServer(t), time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	encoded, err := Encode(s, now, "op-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, usedBy string
		state        v1alpha1.InstallState
		want         v1alpha1.DisksDecisionState
	}{
		{"went through", "op-1", v1alpha1.InstallSucceeded, v1alpha1.DecisionChanged},
		{"failed", "op-1", v1alpha1.InstallFailed, v1alpha1.DecisionDecided},
		{"made since", "", v1alpha1.InstallSucceeded, v1alpha1.DecisionDecided},
	} {
		k := kept(t, s, disks.Wish{Way: disks.WayKeep}, now, false)
		k.UsedBy = tc.usedBy
		d := &v1alpha1.MeshiHostDisks{Spec: v1alpha1.MeshiHostDisksSpec{Decision: k}, Status: v1alpha1.MeshiHostDisksStatus{Survey: encoded}}
		v := Free(installedHost(tc.state, k.Hash, now), d, now)
		used := v.Reason == v1alpha1.DisksFreeChanged && v.Message == "node-1 was installed with this decision already: look at it and decide again"
		if v.State != tc.want || used != (tc.want == v1alpha1.DecisionChanged) {
			t.Errorf("%s: %+v", tc.name, v)
		}
	}
}

// TestFreeUsedByMachine: any decision with which the install of a cluster's machine went
// through frees the disks for nobody any more, however free a person had made them, with
// a look or without one: the cluster's system is on them. That of a person's own install
// stays as it is, for the host is held then.
func TestFreeUsedByMachine(t *testing.T) {
	now := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	old := survey(t, inspecttest.DisksOldSystem)
	encoded, err := Encode(old, now, "op-0")
	if err != nil {
		t.Fatal(err)
	}
	for _, wish := range []disks.Wish{{Way: disks.WayErase}, {Way: disks.WayErase, Allow: disks.AllowAnything}} {
		for _, looked := range []bool{false, true} {
			for _, tc := range []struct {
				name, by, usedBy string
				state            v1alpha1.InstallState
				used             bool
			}{
				{"went through", "machine:clusters/worker-1", "op-1", v1alpha1.InstallSucceeded, true},
				{"failed", "machine:clusters/worker-1", "op-1", v1alpha1.InstallFailed, false},
				{"runs", "machine:clusters/worker-1", "op-1", v1alpha1.InstallRunning, false},
				{"made since", "machine:clusters/worker-1", "", v1alpha1.InstallSucceeded, false},
				{"a person's", "user:anna", "op-1", v1alpha1.InstallSucceeded, false},
			} {
				from := old
				if wish.Allow != "" {
					from = nil
				}
				k := kept(t, from, wish, now, true)
				k.UsedBy = tc.usedBy
				h := installedHost(tc.state, k.Hash, now)
				h.Status.Installs[0].Way, h.Status.Installs[0].By = disks.WayErase, tc.by
				d := &v1alpha1.MeshiHostDisks{Spec: v1alpha1.MeshiHostDisksSpec{Decision: k}}
				if looked {
					d.Status.Survey = encoded
				}
				v := Free(h, d, now)
				free := !tc.used && (looked || from == nil)
				if (v.Status == metav1.ConditionTrue) != free || (v.State == v1alpha1.DecisionChanged) != tc.used {
					t.Errorf("%s, %q, a look %t: %+v", tc.name, wish.Allow, looked, v)
				}
				if tc.used && (v.Reason != v1alpha1.DisksFreeChanged || v.Message != "node-1 was installed with this decision already: look at it and decide again") {
					t.Errorf("%s, %q, a look %t: %s: %s", tc.name, wish.Allow, looked, v.Reason, v.Message)
				}
				if tc.used && NothingToLose(h, d, now) {
					t.Errorf("%s, %q: the cluster's system may be cut off", tc.name, wish.Allow)
				}
			}
		}
	}
}

// TestStaleLook: a look is older than what is on the disks where an install
// that wrote started after it, or in the same second.
func TestStaleLook(t *testing.T) {
	now := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	wrote := &v1alpha1.DisksWritten{OperationID: "op-1"}
	for _, tc := range []struct {
		name    string
		state   v1alpha1.InstallState
		started time.Time
		written *v1alpha1.DisksWritten
		want    bool
	}{
		{"installed since", v1alpha1.InstallSucceeded, now.Add(time.Minute), nil, true},
		{"wrote since", v1alpha1.InstallFailed, now.Add(time.Minute), wrote, true},
		{"wrote in that second", v1alpha1.InstallFailed, now, wrote, true},
		{"looked at again", v1alpha1.InstallFailed, now.Add(-time.Minute), wrote, false},
		{"failed before it wrote", v1alpha1.InstallFailed, now.Add(time.Minute), nil, false},
		{"another one wrote", v1alpha1.InstallFailed, now.Add(time.Minute), &v1alpha1.DisksWritten{OperationID: "op-0"}, false},
	} {
		d := &v1alpha1.MeshiHostDisks{Status: v1alpha1.MeshiHostDisksStatus{Survey: &v1alpha1.DiskSurvey{At: metav1.NewTime(now)}, Written: tc.written}}
		if got := StaleLook(installedHost(tc.state, "", tc.started), d); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	h := installedHost(v1alpha1.InstallSucceeded, "", now)
	if StaleLook(h, nil) || StaleLook(h, &v1alpha1.MeshiHostDisks{}) {
		t.Error("a look that is not there is stale")
	}
}

// TestFreeWritten: a look that found empty disks counts as none once an install
// wrote to them, with no decision and with one that somebody made from it, before the
// install or after. Only the decision that this install wrote by holds as before,
// until the install went through. A look that found something still says so, and an
// install that runs has not written for sure.
func TestFreeWritten(t *testing.T) {
	now := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	wrote := &v1alpha1.DisksWritten{OperationID: "op-1"}
	blank, data := survey(t, inspecttest.DisksEmpty), survey(t, inspecttest.DisksData)
	by := func(id string, k *v1alpha1.DiskDecision) *v1alpha1.DiskDecision {
		k = k.DeepCopy()
		k.UsedBy = id
		return k
	}
	ifBlank := kept(t, nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowBlank}, now, false)
	anything := kept(t, nil, disks.Wish{Way: disks.WayErase, Allow: disks.AllowAnything}, now, false)
	listed, free := kept(t, blank, disks.Wish{Way: disks.WayErase}, now, false), kept(t, blank, disks.Wish{Way: disks.WayErase}, now, true)
	unread := by("op-1", ifBlank)
	unread.Hash = strings.Repeat("0", len(unread.Hash))
	const (
		before, since = -time.Minute, time.Minute
		failed, went  = v1alpha1.InstallFailed, v1alpha1.InstallSucceeded
		running       = v1alpha1.InstallRunning
		empty, none   = v1alpha1.DisksFreeBlank, v1alpha1.DisksFreeNotLooked
		decided, some = v1alpha1.DisksFreeDecided, v1alpha1.DisksFreeUndecided
	)
	for _, tc := range []struct {
		name     string
		survey   *disks.Survey
		state    v1alpha1.InstallState
		started  time.Duration // after the look
		written  *v1alpha1.DisksWritten
		decision *v1alpha1.DiskDecision
		op       string // the operation that runs
		reason   string
		over     bool
	}{
		{"no install", blank, "", 0, nil, nil, "", empty, false},
		{"one that wrote and failed", blank, failed, since, wrote, nil, "", none, true},
		{"one that went through", blank, went, since, nil, nil, "", none, true},
		{"one that wrote nothing", blank, failed, since, nil, nil, "", empty, false},
		{"one before the look", blank, failed, before, wrote, nil, "", empty, false},
		{"one that runs", blank, running, since, wrote, nil, "op-1", empty, false},
		{"one that went through, and its operation still runs", blank, went, since, wrote, nil, "op-1", none, true},
		{"one that runs, as its entry says, and another operation does", blank, running, since, wrote, nil, "op-2", none, true},

		{"its own decision", blank, failed, since, wrote, by("op-1", ifBlank), "", decided, true},
		{"its own decision, from the look", blank, failed, since, wrote, by("op-1", listed), "", decided, true},
		{"its own decision, and it went through", blank, went, since, wrote, by("op-1", listed), "", none, true},
		{"its own decision, which nobody can read", blank, failed, since, wrote, unread, "", none, true},

		{"another decision for empty disks", blank, failed, since, wrote, ifBlank, "", decided, true},
		{"one for anything", blank, failed, since, wrote, anything, "", decided, true},
		{"one for anything, and nothing was written", blank, failed, since, nil, anything, "", decided, false},
		{"one from the look", blank, failed, since, wrote, listed, "", none, true},
		{"one from the look, and nothing was written", blank, failed, since, nil, listed, "", decided, false},
		{"free for others", blank, failed, since, wrote, free, "", none, true},
		{"free for others, and it went through", blank, went, since, nil, free, "", none, true},

		{"there was something", data, failed, since, wrote, nil, "", some, false},
		{"there was something, and it went through", data, went, since, nil, nil, "", some, false},
	} {
		h := &v1alpha1.MeshiHost{}
		if tc.state != "" {
			h = installedHost(tc.state, "", now.Add(tc.started))
			h.Status.Installs[0].Way = disks.WayErase
		}
		if tc.op != "" {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: tc.op, State: v1alpha1.OperationRunning}
		}
		encoded, err := Encode(tc.survey, now, "op-0")
		if err != nil {
			t.Fatal(err)
		}
		d := &v1alpha1.MeshiHostDisks{Spec: v1alpha1.MeshiHostDisksSpec{Decision: tc.decision}, Status: v1alpha1.MeshiHostDisksStatus{Survey: encoded, Written: tc.written}}
		v := Free(h, d, now)
		if unknown := tc.reason == none; v.Reason != tc.reason || (v.Status == metav1.ConditionUnknown) != unknown || (v.Message == WrittenSince) != unknown {
			t.Errorf("%s: %+v, want %s", tc.name, v, tc.reason)
		}
		if (v.Problem != "") != (tc.decision == unread) {
			t.Errorf("%s: the problem of its decision: %q", tc.name, v.Problem)
		}
		if got := WrittenOver(h, d); got != tc.over {
			t.Errorf("%s: written over: %v", tc.name, got)
		}
		// a survey that this meshi cannot read says nothing either way
		d.Status.Survey.Format = 9
		if WrittenOver(h, d) || Free(h, d, now).Message == WrittenSince {
			t.Errorf("%s: a survey of another format counts as one of empty disks", tc.name)
		}
	}
	if WrittenOver(installedHost(v1alpha1.InstallSucceeded, "", now), nil) {
		t.Error("written over without a look")
	}
}

// TestFreeWaiting: what the disks' condition says of a decision that keeps the
// data, while the server waits in the rescue system: whether the install can start
// there, and what a person does where it cannot.
func TestFreeWaiting(t *testing.T) {
	s, now := lvmServer(t), time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	encoded, err := Encode(s, now, "op-1")
	if err != nil {
		t.Fatal(err)
	}
	const cannot = "its data is to be kept, and an install cannot start in the rescue system: "
	const running = "its data is to be kept: it can be installed, not claimed"
	for _, tc := range []struct {
		name  string
		w     *v1alpha1.HostWaiting
		wrote v1alpha1.InstallState
		says  string
	}{
		{"it runs", nil, "", running},
		{"it left", &v1alpha1.HostWaiting{State: v1alpha1.WaitingNotThere, Clean: new(true)}, "", running},
		{"shut down", &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Clean: new(true)}, "", "its data is to be kept: it can be installed from the rescue system that it waits in, not claimed"},
		{"reset", &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Clean: new(false)}, "",
			cannot + "its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: " + v1alpha1.ThenInstall},
		{"nobody knows", &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady}, "", cannot + "nobody knows whether its old system was shut down cleanly: " + v1alpha1.ThenInstall},
		{"an install wrote", &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Clean: new(true)}, v1alpha1.InstallFailed,
			cannot + "an earlier install may have left its disks half-written, and what the installer saved of its old system is not in the rescue system that it is in: switch it off, then install again"},
	} {
		k := kept(t, s, disks.Wish{Way: disks.WayKeep}, now, false)
		h := installedHost(tc.wrote, "another", now.Add(-time.Hour))
		h.Status.Waiting = tc.w
		d := &v1alpha1.MeshiHostDisks{Spec: v1alpha1.MeshiHostDisksSpec{Decision: k}}
		if d.Status.Survey = encoded; tc.wrote != "" {
			d.Status.Written = &v1alpha1.DisksWritten{OperationID: "op-1"}
		}
		if v := Free(h, d, now); v.Reason != v1alpha1.DisksFreeKeepsData || v.Status != metav1.ConditionFalse || v.State != v1alpha1.DecisionDecided || v.Message != tc.says {
			t.Errorf("%s: %+v", tc.name, v)
		}
	}
}

// TestHalfWritten: whose disks an install may have left half-written: those that
// it wrote and did not finish, also where the host does not know it any more, or
// where nothing but the host does.
func TestHalfWritten(t *testing.T) {
	now := time.Date(2026, 12, 17, 19, 12, 0, 0, time.UTC)
	wrote := &v1alpha1.MeshiHostDisks{}
	wrote.Status.Written = &v1alpha1.DisksWritten{OperationID: "op-1"}
	forgotten := installedHost(v1alpha1.InstallSucceeded, "x", now)
	forgotten.Status.Installs = nil
	held := func(state v1alpha1.InstallState, id string) *v1alpha1.MeshiHost {
		h := installedHost(state, "x", now)
		h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, OperationID: id}
		return h
	}
	for name, tc := range map[string]struct {
		h    *v1alpha1.MeshiHost
		d    *v1alpha1.MeshiHostDisks
		want bool
	}{
		"held, nothing is kept":    {held(v1alpha1.InstallFailed, "op-1"), nil, true},
		"held, nothing is written": {held(v1alpha1.InstallFailed, "op-1"), &v1alpha1.MeshiHostDisks{}, true},
		"held, went through":       {held(v1alpha1.InstallSucceeded, "op-1"), &v1alpha1.MeshiHostDisks{}, false},
		"held for one that began":  {held(v1alpha1.InstallFailed, "op-2"), &v1alpha1.MeshiHostDisks{}, false},
		"nobody looked":            {installedHost(v1alpha1.InstallFailed, "x", now), nil, false},
		"wrote nothing":            {installedHost(v1alpha1.InstallFailed, "x", now), &v1alpha1.MeshiHostDisks{}, false},
		"failed":                   {installedHost(v1alpha1.InstallFailed, "x", now), wrote, true},
		"runs":                     {installedHost(v1alpha1.InstallRunning, "x", now), wrote, true},
		"went through":             {installedHost(v1alpha1.InstallSucceeded, "x", now), wrote, false},
		"not known more":           {forgotten, wrote, true},
	} {
		if got := HalfWritten(tc.h, tc.d); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// TestNotUnmounted: of the file systems that a look found not unmounted cleanly,
// those are told apart that the old system had mounted: its root, and what the new
// one mounts again.
func TestNotUnmounted(t *testing.T) {
	s := lvmServer(t)
	d := decided(t, s, disks.Wish{Way: disks.WayKeep})
	uuid := func(name string) string {
		t.Helper()
		for _, it := range append(slices.Clone(d.Stays), d.Keep.Root) {
			if it.Name != name {
				continue
			}
			for _, id := range it.Contents {
				if id.Kind == disks.IDFS {
					return id.Value
				}
			}
		}
		t.Fatalf("nothing is named %s in %+v", name, d.Stays)
		return ""
	}
	var root, mounted string
	root = d.Keep.Root.Name
	for _, it := range d.Stays {
		if len(d.Keep.Mounts) > 0 && knownBy(it, d.Keep.Mounts[0].ID) {
			mounted = it.Name
		}
	}
	if mounted == "" {
		t.Fatalf("the old system mounts nothing of %+v", d.Stays)
	}
	found := map[string]string{uuid(root): "/dev/mapper/a", strings.ToUpper(uuid(mounted)): "/dev/mapper/b", "0d9e8f7a-6b5c-4d3e-8f1a-2b3c4d5e6f70": "/dev/sdz1"}
	lower := map[string]string{}
	for id, device := range found {
		lower[strings.ToLower(id)] = device
	}
	old, others := NotUnmounted(d, lower)
	if want := []string{root + " (/)", mounted + " (" + d.Keep.Mounts[0].At + ")"}; !slices.Equal(old, want) || !slices.Equal(others, []string{"/dev/sdz1"}) {
		t.Errorf("mounted %q, want %q; others %q", old, want, others)
	}
	if old, others := NotUnmounted(d, nil); len(old) != 0 || len(others) != 0 {
		t.Errorf("of none: %q, %q", old, others)
	}
	if old, others := NotUnmounted(decided(t, s, disks.Wish{Way: disks.WayErase}), lower); len(old) != 0 || len(others) != 3 {
		t.Errorf("another way: %q, %q", old, others)
	}
}
