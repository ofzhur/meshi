// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// patchedSpec sends a merge patch of the host's spec, as kubectl does.
func (s *testSuite) patchedSpec(key types.NamespacedName, spec string) error {
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
	return s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(`{"spec":{`+spec+`}}`)))
}

// TestGiveBackRules: which orders the CRD takes, whoever writes. Only a claimed host is
// given back; while it is, its claim does not change, and what is to happen to its disks
// neither; and an order goes only together with the claim, so that nobody can take one
// back that has erased half of the disks.
func TestGiveBackRules(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	const claim = `"consumerRef":{"kind":"MeshiMachine","namespace":"clusters","name":"worker-1"}`
	const other = `"consumerRef":{"kind":"MeshiMachine","namespace":"clusters","name":"worker-2"}`
	const erase, keep, giveUp = `"giveBack":{"disks":"Erase"}`, `"giveBack":{"disks":"Keep"}`, `"giveBack":{"giveUp":true}`
	const noClaim, noOrder = `"consumerRef":null`, `"giveBack":null`
	const only, change, disks, together = "only a claimed host is given back", "the claim cannot change while the host is given back",
		"giveBack.disks cannot change once the give-back was ordered", "an order to give a host back goes only together with the claim; set giveBack.giveUp"
	for _, step := range []struct{ write, refused string }{
		{erase, only},
		{claim, ""},
		{giveUp, "disks"}, // (an order that says nothing of the disks is none)
		{`"giveBack":{"disks":"Wipe"}`, "disks"},
		{`"giveBack":{"disks":"Erase","by":"anna\n"}`, "by"},
		{`"giveBack":{"disks":"Erase","thenHold":"` + strings.Repeat("x", 257) + `"}`, "thenHold"},
		{other + "," + erase, ""}, // both in one write
		{claim, change},
		{noClaim, only},
		{noOrder, together},
		{keep, disks},
		{`"giveBack":{"by":"anna","provisioned":true}`, ""},
		{giveUp, ""},
		{`"giveBack":{"giveUp":false}`, ""},
		{claim + "," + noOrder, together},
		{noClaim + "," + noOrder, ""},
		{claim + "," + keep, ""},
	} {
		err := s.patchedSpec(d.key, step.write)
		switch {
		case step.refused == "" && err != nil:
			t.Fatalf("%s: %v", step.write, err)
		case step.refused != "" && (!apierrors.IsInvalid(err) || !strings.Contains(err.Error(), step.refused)):
			t.Fatalf("%s: %v, want %q", step.write, err, step.refused)
		}
	}
}

// documented are the changes in the commands of docs/hosts.md that begin so, each once.
func documented(t *testing.T, command string) []string {
	t.Helper()
	page, err := os.ReadFile("../../docs/hosts.md")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(regexp.QuoteMeta(command)+`[^']*'(\{[^']*\})'`).FindAllStringSubmatch(string(page), -1) {
		if !seen[m[1]] && strings.Contains(m[1], "giveBack") {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// TestGiveBackCommands: the commands of docs/hosts.md do what it says, as they are
// written there: one gives a claimed host back, and one gives up on it.
func TestGiveBackCommands(t *testing.T) {
	s := needSuite(t)
	commands := documented(t, "kubectl patch meshihost ")
	if len(commands) != 2 || !strings.Contains(commands[0], `"disks":"Erase"`) || !strings.Contains(commands[1], `"giveUp":true`) {
		t.Fatalf("docs/hosts.md has the changes %q", commands)
	}
	runs := func(d *takenHost, change string) {
		d.t.Helper()
		h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
		if err := s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(change))); err != nil {
			d.t.Fatal(err)
		}
	}
	t.Run("gives back", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		runs(d, commands[0])
		d.expectFree(d.given())
	})
	t.Run("gives up", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		runs(d, commands[0])
		d.erasing()
		runs(d, commands[1])
		h := d.given()
		d.expectEnded(h, notErasedNote)
		d.expectHeldBack(h, notErasedNote)
	})
}

// someHosts is a store that lists these hosts.
type someHosts struct {
	client.Reader
	items []v1alpha1.MeshiHost
}

func (s someHosts) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	list.(*v1alpha1.MeshiHostList).Items = s.items
	return nil
}

// TestGiveBackCounted: the metric counts the claimed hosts that are being given back, by
// how far that is, with a zero for each state that no host has.
func TestGiveBackCounted(t *testing.T) {
	host := func(ordered bool, state v1alpha1.GiveBackState) v1alpha1.MeshiHost {
		var h v1alpha1.MeshiHost
		if ordered {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
			h.Spec.GiveBack = &v1alpha1.HostGiveBack{Disks: v1alpha1.GiveBackErase}
		}
		if state != "" {
			h.Status.GiveBack = &v1alpha1.HostGiveBackStatus{State: state}
		}
		return h
	}
	archived := host(true, v1alpha1.GiveBackErasing)
	archived.Spec.Archive = &v1alpha1.HostArchive{}
	var hosts client.Reader = someHosts{items: []v1alpha1.MeshiHost{
		host(true, ""), host(true, v1alpha1.GiveBackEnded), host(true, v1alpha1.GiveBackErasing), host(true, v1alpha1.GiveBackErasing), host(false, v1alpha1.GiveBackEnded), host(false, ""), archived,
	}}
	c := &hostCounts{words: hostsCounted.words, free: hostsCounted.free, rescue: hostsCounted.rescue, giving: hostsCounted.giving}
	c.hosts.Store(&hosts)
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, f := range families {
		if f.GetName() != "meshi_hosts_give_back" {
			continue
		}
		for _, m := range f.GetMetric() {
			got[labelOf(m, "state")] = m.GetGauge().GetValue()
		}
	}
	if want := map[string]float64{"Stopping": 2, "Erasing": 2, "Waiting": 0}; len(got) != len(want) || got["Stopping"] != 2 || got["Erasing"] != 2 {
		t.Errorf("counted %v, want %v", got, want)
	}
}

// labelOf is the value of a metric's label.
func labelOf(m *dto.Metric, name string) string {
	for _, l := range m.GetLabel() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}

// TestHoldNote: what the order wants to have in the note of the hold stays whole, in
// characters of whatever script, and what meshi knows of the disks gives way: the host's
// status, the history and the audit log have that. A note is empty only where neither
// says anything.
func TestHoldNote(t *testing.T) {
	long, kept := strings.Repeat("d", 300), "its disks were kept: the old node of clusters/worker-1 runs again when the server starts from them"
	for name, tc := range map[string]struct{ then, says, want string }{
		"neither":                      {},
		"what the order says":          {then: "replace the fan", want: "replace the fan"},
		"what meshi knows":             {says: kept, want: kept},
		"both":                         {then: "replace the fan", says: kept, want: kept + "; replace the fan"},
		"more than meshi has room for": {says: long, want: long[:253] + "..."},
		"an order of 200 characters":   {then: long[:200], says: kept, want: kept[:51] + "...; " + long[:200]},
		"an order of 230 characters":   {then: long[:230], says: kept, want: "its disks were kept...; " + long[:230]},
		"an order of 231 characters":   {then: long[:231], says: kept, want: long[:231]},
		"an order of 256 characters":   {then: long[:256], says: kept, want: long[:256]},
		"another script":               {then: strings.Repeat("д", 200), says: kept, want: kept[:51] + "...; " + strings.Repeat("д", 200)},
		"another script, and no room":  {then: strings.Repeat("д", 256), says: kept, want: strings.Repeat("д", 256)},
	} {
		got := holdNote(&v1alpha1.HostGiveBack{ThenHold: tc.then}, tc.says)
		if got != tc.want || utf8.RuneCountInString(got) > v1alpha1.MaxHoldNote {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := holdNote(nil, kept); got != kept {
		t.Errorf("without an order: %q", got)
	}
}
