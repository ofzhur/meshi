// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// reader is an API with these servers.
func reader(t testing.TB, servers ...*server) client.Client {
	t.Helper()
	scheme, err := newScheme()
	must(t, err)
	var all []client.Object
	accounts := map[string]bool{}
	for _, s := range servers {
		all = append(all, s.host)
		if s.acct != nil && !accounts[s.acct.Namespace+"/"+s.acct.Name] {
			accounts[s.acct.Namespace+"/"+s.acct.Name] = true
			all = append(all, s.acct)
		}
		if s.kept != nil {
			all = append(all, s.kept)
		}
		for i := range s.others {
			all = append(all, &s.others[i])
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(all...).Build()
}

func anywhere(context.Context, *v1alpha1.MeshiHost, *v1alpha1.MeshiAccount) refusal { return fits }

// workers is a machine that takes a host with the label role=worker anywhere.
func workers() want {
	return want{selector: labels.SelectorFromSet(labels.Set{"role": "worker"}), installs: anywhere}
}

func inventoryOf(c client.Reader) inventory {
	return inventory{cache: c, live: c, namespace: stock, now: func() time.Time { return lookedAt.Add(time.Hour) }}
}

// TestChooseRefuses has a server fail each single condition, and nothing else.
func TestChooseRefuses(t *testing.T) {
	now := metav1.NewTime(lookedAt)
	erase := disks.Wish{Way: disks.WayErase}
	set := func(kind string, status metav1.ConditionStatus) func(*testing.T, *server) {
		return func(_ *testing.T, s *server) {
			s.host.Status.Conditions = append(slices.DeleteFunc(s.host.Status.Conditions, func(c metav1.Condition) bool { return c.Type == kind }),
				metav1.Condition{Type: kind, Status: status, Reason: "Test", LastTransitionTime: now})
		}
	}
	free := func(t *testing.T, s *server) {
		s.look(t, disk("sda", disks.DiskSSD, disks.HasData))
		s.decide(t, v1alpha1.DecisionByPerson, true, erase)
	}
	byRule := func(t *testing.T, s *server) {
		s.look(t, disk("sda", disks.DiskSSD, disks.HasData))
		s.decide(t, v1alpha1.DecisionByPolicy, true, erase)
		s.host.Status.Acquisition = &v1alpha1.HostAcquisition{Arrival: v1alpha1.ArrivalNew}
	}
	twin := func(ns, acct, id string, kind v1alpha1.ProviderType) func(*testing.T, *server) {
		return func(_ *testing.T, s *server) {
			s.others = append(s.others, v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: acct + "-" + id},
				Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: acct}, ServerID: id}, Status: v1alpha1.MeshiHostStatus{Provider: v1alpha1.ProviderInfo{Type: kind}}})
		}
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, *server)
		want   refusal
	}{
		"nothing": {change: func(*testing.T, *server) {}},

		// the phase, and what it is made of
		"claimed": {func(_ *testing.T, s *server) { s.host.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine"} }, refusedClaimed},
		"claimed, with its phase": {func(_ *testing.T, s *server) {
			s.host.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine"}
			s.host.Status.Phase = v1alpha1.HostClaimed
		}, refusedClaimed},
		"held":                  {func(_ *testing.T, s *server) { s.host.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} }, refusedHeld},
		"held after an install": {func(_ *testing.T, s *server) { s.host.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall} }, refusedHeld},
		"archived":              {func(_ *testing.T, s *server) { s.host.Spec.Archive = &v1alpha1.HostArchive{ArchivedAt: now} }, refusedArchived},
		"in maintenance":        {func(_ *testing.T, s *server) { s.host.Spec.Maintenance = true }, refusedMaintenance},
		"not listed any more":   {set(v1alpha1.ConditionListed, metav1.ConditionFalse), refusedMissing},
		"never described":       {func(_ *testing.T, s *server) { s.host.Status.DetailsUpdated = nil }, refusedPending},
		"not acquired":          {set(v1alpha1.ConditionAcquired, metav1.ConditionFalse), refusedPending},
		"not in the rescue system, as its account wants": {set(v1alpha1.ConditionInRescue, metav1.ConditionFalse), refusedPending},
		"another phase in its status":                    {func(_ *testing.T, s *server) { s.host.Status.Phase = v1alpha1.HostPending }, refusedPending},
		"being deleted": {func(_ *testing.T, s *server) {
			s.host.DeletionTimestamp, s.host.Finalizers = &now, []string{"example.com/kept"}
		}, refusedDeleted},

		// an operation, asked for or open
		"an operation is asked for": {func(_ *testing.T, s *server) {
			s.host.Annotations = map[string]string{v1alpha1.AnnotationOperation: `{"id":"a","action":"refresh"}`}
		}, refusedBusy},
		"an operation is open": {func(_ *testing.T, s *server) {
			s.host.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: v1alpha1.StepHold}
		}, refusedBusy},
		"an operation has ended": {change: func(_ *testing.T, s *server) {
			s.host.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationFailed, Step: v1alpha1.StepHold}
		}},

		// the account
		"no such account": {func(_ *testing.T, s *server) { s.acct = nil }, refusedNoAccount},
		"the account is deleted": {func(_ *testing.T, s *server) {
			s.acct.DeletionTimestamp, s.acct.Finalizers = &now, []string{"example.com/kept"}
		}, refusedNoAccount},
		"the account is paused":      {func(_ *testing.T, s *server) { s.acct.Spec.Paused = true }, refusedPaused},
		"the account has no rescue":  {func(_ *testing.T, s *server) { s.acct.Status.Capabilities = []string{v1alpha1.CapabilityPower} }, refusedAccount},
		"the account has no power":   {func(_ *testing.T, s *server) { s.acct.Status.Capabilities = []string{v1alpha1.CapabilityRescue} }, refusedAccount},
		"nobody knows the account":   {func(_ *testing.T, s *server) { s.acct.Status.Capabilities = nil }, refusedAccount},
		"the account has no SSH key": {func(_ *testing.T, s *server) { s.acct.Spec.Inspection = nil }, refusedAccount},
		"no address":                 {func(_ *testing.T, s *server) { s.host.Status.Addresses.IPv4 = "" }, refusedNoAddress},

		// the disks
		"nobody looked": {func(_ *testing.T, s *server) { s.kept = nil }, refusedNotLooked},
		"nobody looked, and a person freed it": {func(t *testing.T, s *server) {
			s.kept.Status.Survey, s.host.Status.Disks = nil, nil
			s.decide(t, v1alpha1.DecisionByPerson, true, disks.Wish{Way: disks.WayErase, Allow: disks.AllowAnything})
		}, refusedNotLooked},
		"an install wrote since the look": {func(_ *testing.T, s *server) {
			later := metav1.NewTime(lookedAt.Add(time.Minute))
			s.host.Status.Installs = []v1alpha1.HostInstall{{OperationID: "a", State: v1alpha1.InstallSucceeded, StartedAt: &later}}
		}, refusedNotLooked},
		"data, and nobody decided": {func(t *testing.T, s *server) { s.look(t, disk("sda", disks.DiskSSD, disks.HasData)) }, refusedDisks},
		"data that a person decided about for an install of their own": {func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.HasData))
			s.decide(t, v1alpha1.DecisionByPerson, false, erase)
		}, refusedDisks},
		"data that a person freed": {change: free},
		"data that a person freed 31 days ago": {func(t *testing.T, s *server) {
			free(t, s)
			s.host.Status.Waiting = nil // (a server that waits keeps its decision)
			d := s.kept.Spec.Decision
			at := metav1.NewTime(lookedAt.Add(-31 * 24 * time.Hour))
			end := metav1.NewTime(at.Add(v1alpha1.DecisionLife))
			d.At, d.Expires = at, &end
		}, refusedDisks},
		"data that the account's rule freed": {change: byRule},
		"data that the account's rule freed, elsewhere": {func(t *testing.T, s *server) {
			byRule(t, s)
			s.host.Status.Waiting = nil
		}, refusedElsewhere},
		"data that the rule freed, and the server is no new one": {func(t *testing.T, s *server) {
			byRule(t, s)
			s.host.Status.Acquisition = nil
		}, refusedDisks},
		"a decision that nobody can read": {func(t *testing.T, s *server) {
			s.decide(t, v1alpha1.DecisionByPerson, true, erase)
			s.kept.Spec.Decision.Text = "{"
		}, refusedDisks},
		"a volume with data": {func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskVolume, disks.HasData))
		}, refusedLeaves},
		"a volume that nobody could read": {func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskVolume, disks.CannotTell))
		}, refusedLeaves},
		"a disk with data that a person left alone": {func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.HasData), disk("sdb", disks.DiskSSD, disks.HasData))
			s.decide(t, v1alpha1.DecisionByPerson, true, disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: diskKey("sda"), Use: disks.UseSystem}, {Key: diskKey("sdb"), Use: disks.UseLeave}}})
		}, refusedLeaves},
		"two disks for the system": {func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.HasData), disk("sdb", disks.DiskSSD, disks.HasData))
			s.decide(t, v1alpha1.DecisionByPerson, true, disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: diskKey("sda"), Use: disks.UseSystem}, {Key: diskKey("sdb"), Use: disks.UseSystem}}})
		}, refusedSystemDisks},

		// the same server once more
		"another account has it":                     {twin(stock, "robot-two", "2345678", v1alpha1.ProviderHetznerRobot), refusedTwin},
		"another account has it, elsewhere":          {twin("team-b", "robot-two", "2345678", v1alpha1.ProviderHetznerRobot), refusedTwin},
		"an account of the same name has it":         {twin("team-b", account, "2345678", v1alpha1.ProviderHetznerRobot), refusedTwin},
		"another account has it, of an unknown kind": {twin("team-b", "robot-two", "2345678", ""), refusedTwin},
		"another account has it, in the archive": {change: func(t *testing.T, s *server) {
			twin("team-b", "robot-two", "2345678", v1alpha1.ProviderHetznerRobot)(t, s)
			s.others[0].Spec.Archive = &v1alpha1.HostArchive{ArchivedAt: now}
		}},
		"another ISP has a server of the same number": {change: twin("team-b", "cloud", "2345678", v1alpha1.ProviderHetznerCloud)},
		"another account has another server":          {change: twin("team-b", "robot-two", "2345679", v1alpha1.ProviderHetznerRobot)},
	} {
		t.Run(name, func(t *testing.T) {
			s, before := freeServer(t, "node-1", "2345678"), freeServer(t, "node-1", "2345678")
			tc.change(t, s)
			before.others = s.others
			at := inventoryOf(reader(t, s))
			late := at
			late.cache = reader(t, before) // it does not show the change yet
			for cache, in := range map[string]inventory{"": at, "with an old cache: ": late} {
				got, err := in.choose(t.Context(), workers())
				must(t, err)
				switch {
				case tc.want == fits:
					if got.host == nil || got.host.Name != "node-1" {
						t.Errorf("%schose nothing: %s", cache, got)
					}
				case got.host != nil:
					t.Errorf("%schose %s, which is %s", cache, got.host.Name, tc.want)
				case len(got.refused) != 1 || got.refused[tc.want] != 1:
					t.Errorf("%s%s, want %s", cache, got, tc.want)
				}
			}
			if tc.want != fits && !slices.Contains(refusals, tc.want) {
				t.Errorf("a count leaves out %q", tc.want)
			}
		})
	}
}

// TestChooseWanted: the labels, the location, the namespace of the inventory, and what the
// machine's own system says of a server.
func TestChooseWanted(t *testing.T) {
	node := freeServer(t, "node-1", "2345678")
	elsewhere := freeServer(t, "node-2", "2345679")
	elsewhere.host.Namespace, elsewhere.kept.Namespace, elsewhere.acct.Namespace = "team-b", "team-b", "team-b"
	in := inventoryOf(reader(t, node, elsewhere))
	for name, tc := range map[string]struct {
		change func(*want)
		text   string
	}{
		"it fits":                       {change: func(*want) {}},
		"in its location":               {change: func(w *want) { w.location = "fsn1" }},
		"in another location":           {func(w *want) { w.location = "nbg1" }, "1 host has these labels: 1 in another location"},
		"other labels":                  {func(w *want) { w.selector = labels.SelectorFromSet(labels.Set{"role": "control-plane"}) }, "no host has these labels"},
		"another architecture":          {func(w *want) { w.installs = refusing(refusedArch) }, "1 host has these labels: 1 of another architecture"},
		"an address that would be lost": {func(w *want) { w.installs = refusing(refusedNetwork) }, "1 host has these labels: 1 whose address is not in the network of the machine configuration"},
	} {
		t.Run(name, func(t *testing.T) {
			w := workers()
			tc.change(&w)
			got, err := in.choose(t.Context(), w)
			must(t, err)
			if tc.text == "" && (got.host == nil || got.host.Name != "node-1" || got.host.Namespace != stock) {
				t.Errorf("chose %v: %s", got.host, got)
			}
			if tc.text != "" && (got.host != nil || got.String() != tc.text) {
				t.Errorf("chose %v: %s", got.host, got)
			}
		})
	}
}

func refusing(why refusal) func(context.Context, *v1alpha1.MeshiHost, *v1alpha1.MeshiAccount) refusal {
	return func(context.Context, *v1alpha1.MeshiHost, *v1alpha1.MeshiAccount) refusal { return why }
}

// TestChooseOrder: those that wait in the rescue system first, then by name; and one that
// does not fit does not keep a machine from the next.
func TestChooseOrder(t *testing.T) {
	var all []*server
	for i, name := range []string{"node-5", "node-4", "node-3", "node-2", "node-1"} {
		all = append(all, freeServer(t, name, "234567"+string(rune('0'+i))))
	}
	for _, s := range all {
		if s.host.Name < "node-3" {
			s.host.Status.Waiting = nil
		}
	}
	for _, next := range []string{"node-3", "node-4", "node-5", "node-1", "node-2"} {
		got, err := inventoryOf(reader(t, all...)).choose(t.Context(), workers())
		must(t, err)
		if got.host == nil || got.host.Name != next {
			t.Fatalf("chose %v, want %s", got.host, next)
		}
		for _, s := range all {
			if s.host.Name == next {
				s.kept = nil
			}
		}
	}
	got, err := inventoryOf(reader(t, all...)).choose(t.Context(), workers())
	must(t, err)
	if got.host != nil || got.String() != "5 hosts have these labels: 5 whose disks nobody looked at" {
		t.Errorf("chose %v: %s", got.host, got)
	}
	all[0].host.Spec.ConsumerRef, all[1].host.Spec.ConsumerRef = &corev1.ObjectReference{}, &corev1.ObjectReference{}
	all[2].host.Status.Phase = v1alpha1.HostPending
	got, err = inventoryOf(reader(t, all...)).choose(t.Context(), workers())
	must(t, err)
	if got.host != nil || got.String() != "5 hosts have these labels: 2 claimed, 1 pending, 2 whose disks nobody looked at" {
		t.Errorf("chose %v: %s", got.host, got)
	}
}

// TestChooseReadsPastTheCache: what the cache does not show yet counts all the same.
func TestChooseReadsPastTheCache(t *testing.T) {
	seen, one, two := freeServer(t, "node-1", "2345678"), freeServer(t, "node-1", "2345678"), freeServer(t, "node-2", "2345679")
	one.host.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Name: "first-1"}
	cached := reader(t, seen, freeServer(t, "node-2", "2345679"), freeServer(t, "node-0", "2345677"))
	in := inventoryOf(cached)
	in.live = reader(t, one, two) // and node-0 is gone
	got, err := in.choose(t.Context(), workers())
	must(t, err)
	if got.host == nil || got.host.Name != "node-2" || got.refused[refusedClaimed] != 1 {
		t.Fatalf("chose %v: %s", got.host, got)
	}
	two.host.Labels["role"] = "storage"
	in.live = reader(t, one, two)
	if got, err = in.choose(t.Context(), workers()); err != nil || got.host != nil || got.String() != "1 host has these labels: 1 claimed" {
		t.Errorf("chose %v: %s, %v", got.host, got, err)
	}
}

// TestChooseAsksLittle: a host that is not free by what the cache knows is no request.
func TestChooseAsksLittle(t *testing.T) {
	var all []*server
	for i, reason := range []string{v1alpha1.DisksFreeUndecided, v1alpha1.DisksFreeNotLooked, ""} {
		s := freeServer(t, fmt.Sprintf("node-%d", i), fmt.Sprintf("234567%d", i))
		if reason != "" {
			s.host.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionDisksFree, Status: metav1.ConditionFalse, Reason: reason}}
		} else {
			s.acct.Name, s.host.Spec.AccountRef.Name, s.acct.Spec.Paused = "robot-other", "robot-other", true
		}
		all = append(all, s)
	}
	in := inventoryOf(reader(t, all...))
	in.live = nobody{}
	got, err := in.choose(t.Context(), workers())
	must(t, err)
	if got.String() != "3 hosts have these labels: 1 of a paused account, 1 whose disks nobody looked at, 1 whose disks are not free" {
		t.Errorf("chose %v: %s", got.host, got)
	}
}

// nobody answers no question.
type nobody struct{ client.Reader }

func (nobody) Get(_ context.Context, key client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	return fmt.Errorf("asked for %s", key)
}
