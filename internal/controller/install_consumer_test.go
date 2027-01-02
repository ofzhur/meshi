// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// The tests of an install that the machine of a cluster asks for, on the host that
// it claimed.

// byMachine is under which name the machine asks that directHost.claim claims
// for.
const byMachine = "machine:clusters/worker-1"

// clusterHost is a host that a machine of a cluster claimed.
type clusterHost struct {
	*talosHost
	attempt int
}

// firstDisk wishes for the system on the server's first disk, and that the others stay
// as they are; its disks are those of the host's last look (wishFor).
var firstDisk = umpdisks.Wish{Way: umpdisks.WayDisks}

// wishFor names the disks of firstDisk; any other wish stays as it is.
func (d *rescueHost) wishFor(wish umpdisks.Wish) umpdisks.Wish {
	if wish.Way != umpdisks.WayDisks {
		return wish
	}
	for i, disk := range d.srv.Disks().Disks {
		use := umpdisks.UseLeave
		if i == 0 {
			use = umpdisks.UseSystem
		}
		wish.Disks = append(wish.Disks, umpdisks.DiskWish{Key: disk.Key, Use: use})
	}
	return wish
}

// clusterHost makes a server that the machine claimed, with a decision about its
// disks; without a wish nothing is on them, and nobody decided.
func (s *testSuite) clusterHost(t *testing.T, setup rescueSetup, wish *umpdisks.Wish) (*clusterHost, *v1alpha1.DiskDecision) {
	t.Helper()
	d := &clusterHost{talosHost: s.talosHost(t, setup, "controlplane", installtest.TalosConfirmed)}
	if wish == nil {
		if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
			t.Fatal(err)
		}
	}
	d.keepSurvey()
	var decision *v1alpha1.DiskDecision
	if wish != nil {
		decision = d.decideInstall(d.wishFor(*wish))
	}
	d.claimed("worker-1")
	return d, decision
}

// ruledHost is a clusterHost whose server came new to its account and waits in the
// rescue system: the account's rule decided about its disks.
func (s *testSuite) ruledHost(t *testing.T, typ v1alpha1.ProviderType) (*clusterHost, *v1alpha1.DiskDecision) {
	t.Helper()
	w, decision := s.waitingInstallSetup(t, rescueSetup{typ: typ, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = takesNewServers(true) }}, eraseWish, nil)
	talos, config := talosCluster(t, "controlplane", installtest.TalosConfirmed)
	d := &clusterHost{talosHost: w.takesTalos(talos, config)}
	d.srv.Configure(func(o *installtest.Options) { o.Talos = talos })
	d.setStatus(func(h *v1alpha1.MeshiHost) { acquisitionRecord(h).Arrival = v1alpha1.ArrivalNew })
	d.changeDisks(func(k *v1alpha1.MeshiHostDisks) {
		k.Spec.Decision.Source, k.Spec.Decision.Policy, k.Spec.Decision.By = v1alpha1.DecisionByPolicy, v1alpha1.PolicyNewServers, RequestedBy
		k.Spec.Decision.Free, k.Spec.Decision.Expires = true, nil
	})
	d.once()
	if h := d.host(); !v1alpha1.CameNew(h) || v1alpha1.DisksFreeCondition(h).Reason != v1alpha1.DisksFreePolicy {
		t.Fatalf("before the claim: %+v, %+v", h.Status.Acquisition, v1alpha1.DisksFreeCondition(h))
	}
	d.claimed("worker-1")
	return d, decision
}

// claimed has the machine of that name have the host, whoever had it; "" for none.
func (d *clusterHost) claimed(name string) {
	d.t.Helper()
	ref := &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: name}
	if name == "" {
		ref = nil
	}
	d.claimIs(ref)
}

func (d *clusterHost) claimIs(ref *corev1.ObjectReference) {
	d.t.Helper()
	d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = ref })
}

// asksAs requests an install under a name, without storing the file.
func (d *clusterHost) asksAs(by string, decision *v1alpha1.DiskDecision, force bool) v1alpha1.OperationRequest {
	d.t.Helper()
	d.attempt++
	req := v1alpha1.OperationRequest{
		ID: fmt.Sprintf("machine-4f1c2d3e-5a6b-4c7d-8e9f-0a1b2c3d4e5f-%d", d.attempt), Action: v1alpha1.ActionInstall, RequestedBy: by, RequestedAt: d.clock.Now(), Force: force,
		Params: map[string]string{v1alpha1.ParamProfile: talosProfile, v1alpha1.ParamHostname: "web-01"},
	}
	if decision != nil {
		req.Params[v1alpha1.ParamDecision] = decision.Hash
	}
	d.annotate(req.String())
	return req
}

// tries is an attempt of the machine: its request, and then the file.
func (d *clusterHost) tries(decision *v1alpha1.DiskDecision) v1alpha1.OperationRequest {
	d.t.Helper()
	req := d.asksAs(byMachine, decision, false)
	d.stores(req.ID)
	return req
}

// kept is what is kept of the host's disks.
func (d *clusterHost) kept() *v1alpha1.MeshiHostDisks {
	d.t.Helper()
	return d.s.hostDisks(d.t, d.key)
}

// expectTook checks the record of what the machine took, by the operation: the
// server's own disks, one of which is the system's.
func (d *clusterHost) expectTook(id string) *v1alpha1.DisksClaimed {
	d.t.Helper()
	c := d.kept().Status.Claimed
	if c == nil {
		d.t.Fatal("nothing says what the cluster took")
	}
	if !c.Consumer.Same(v1alpha1.HostConsumer{Namespace: "clusters", Name: "worker-1"}) || c.OperationID != id || c.At.IsZero() || len(c.Tables) == 0 {
		d.t.Errorf("the cluster took %+v", c)
	}
	var system int
	for _, disk := range d.srv.Disks().Disks {
		n := 0
		for _, w := range c.Disks {
			if w.Size == disk.Size && slices.ContainsFunc(w.IDs, func(a v1alpha1.DiskIdentity) bool {
				// (of two NVMe disks each has the namespace 1)
				return a.Kind != umpdisks.IDNamespace && slices.ContainsFunc(disk.IDs, func(b umpdisks.Identity) bool { return a.Kind == b.Kind && a.Value == b.Value })
			}) {
				if n++; w.Use == "system" {
					system++
				}
			}
		}
		if n != 1 {
			d.t.Errorf("%s is there %d times: %+v", disk.Name, n, c.Disks)
		}
	}
	if len(c.Disks) != len(d.srv.Disks().Disks) || system != 1 {
		d.t.Errorf("%d disks, %d of them the system's: %+v", len(c.Disks), system, c.Disks)
	}
	return c
}

// expectCluster checks what is known of a server that the cluster's Talos runs on: as
// after an install that a person asked for (expectTalos), but that the claim and not a
// hold keeps it, that the node has an ID, and that what the cluster took is written down.
func (d *clusterHost) expectCluster(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest) *v1alpha1.DisksClaimed {
	d.t.Helper()
	const want = "Talos (v1.15.0) is installed as web-01"
	op := h.Status.LastOperation
	if op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || op.Message != want || op.RequestedBy != byMachine {
		d.t.Fatalf("%s, asked for by %s, ended %s at %s: %s\nwant: %s", op.ID, op.RequestedBy, op.State, op.Step, op.Message, want)
	}
	d.expectServer(installtest.SystemInstalled)
	if h.Spec.Hold != nil || h.Spec.ConsumerRef == nil || h.Spec.ConsumerRef.Name != "worker-1" || h.Status.Phase != v1alpha1.HostClaimed {
		d.t.Errorf("hold %+v, claim %+v, %s", h.Spec.Hold, h.Spec.ConsumerRef, h.Status.Phase)
	}
	in := v1alpha1.LatestInstall(h)
	if in == nil || in.OperationID != req.ID || in.State != v1alpha1.InstallSucceeded || in.By != byMachine || in.Message != want || in.Hostname != "web-01" {
		d.t.Errorf("install %+v", in)
	}
	if !slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool {
		return e.Type == v1alpha1.HistoryInstalled && e.OperationID == req.ID && e.By == byMachine
	}) {
		d.t.Errorf("the history does not say what the machine installed: %+v", h.Status.History)
	}
	if ev := d.expectAudit(req); ev.Details["requestedBy"] != byMachine {
		d.t.Errorf("audit event %+v", ev)
	}
	kept := d.kept()
	if kept.Status.Survey != nil || kept.Status.Written != nil || kept.Spec.Decision != nil {
		d.t.Errorf("of the disks is kept: survey %v, written %v, decision %v", kept.Status.Survey, kept.Status.Written, kept.Spec.Decision)
	}
	if on := h.Status.Disks; on == nil || !on.Gate {
		d.t.Errorf("status.disks %+v", on)
	}
	took := d.expectTook(req.ID)
	for _, disk := range d.srv.Disks().Disks {
		if disk.Table != "" && !slices.ContainsFunc(took.Tables, func(t string) bool { return strings.EqualFold(t, disk.Table) }) {
			d.t.Errorf("%s has the partition table %s, and the record has %q", disk.Name, disk.Table, took.Tables)
		}
	}
	var spec struct {
		Talos struct {
			Config []byte `json:"machine_config"`
		} `json:"talos"`
	}
	id := v1alpha1.ProviderID(d.typ, h.Spec.ServerID)
	if err := json.Unmarshal(d.srv.Spec(), &spec); err != nil || strings.Count(string(spec.Talos.Config), `providerID: "`+id+`"`) != 1 {
		d.t.Errorf("the installer got a file without the provider ID %s (%v): %s", id, err, spec.Talos.Config)
	}
	d.expectSecret("")
	d.expectNowhere()
	return took
}

// expectUntouched checks that the install wrote nothing, and that nothing of it is left on
// the host: no hold, no mark on the decision, no file.
func (d *clusterHost) expectUntouched(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest, before *umpdisks.Survey, why string) {
	d.t.Helper()
	op := h.Status.LastOperation
	if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, why) {
		d.t.Errorf("%s ended %s at %s: %s\nwant in it: %s", op.ID, op.State, op.Step, op.Message, why)
	}
	d.expectNotHeld(h)
	if v1alpha1.HalfWritten(h) || len(h.Status.Installs) > 0 {
		d.t.Errorf("installs %+v", h.Status.Installs)
	}
	if kept := d.kept(); kept.Status.Written != nil || kept.Spec.Decision != nil && kept.Spec.Decision.UsedBy != "" {
		d.t.Errorf("the decision is %+v, written is %+v", kept.Spec.Decision, kept.Status.Written)
	}
	d.expectOld(false, before)
	d.once() // (a file that nobody waits for goes with the next look at the host)
	d.expectSecret("")
}

// expectHalf checks a claimed host whose server the install may have half-written: it is
// held for it beside the claim, and what the cluster took is written down.
func (d *clusterHost) expectHalf(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest) {
	d.t.Helper()
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed {
		d.t.Errorf("%s ended %s: %s", op.ID, op.State, op.Message)
	}
	if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldInstall || hold.OperationID != req.ID || hold.By != byMachine {
		d.t.Errorf("hold %+v", hold)
	}
	if on := h.Status.Disks; on == nil || !on.Gate {
		d.t.Errorf("status.disks %+v", on)
	}
	d.expectTook(req.ID)
	d.expectSecret("")
}

// TestInstallForCluster: a machine has Talos installed on the host that it claimed: on
// empty disks, which nobody decided about, on those that a person decided to erase, and on
// one of two. While it runs the hold stands beside the claim, and what the cluster takes is
// written down before anything is. Afterwards the hold is gone, and once the claim is too,
// the host waits for a decision about its disks.
func TestInstallForCluster(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, on := range []string{"empty disks", "disks to erase", "one disk", "a server that waits"} {
			t.Run(string(typ)+", "+on, func(t *testing.T) {
				t.Parallel()
				var d *clusterHost
				var decision *v1alpha1.DiskDecision
				left := 0
				switch on {
				case "empty disks":
					d, decision = s.clusterHost(t, rescueSetup{typ: typ}, nil)
				case "disks to erase":
					d, decision = s.clusterHost(t, rescueSetup{typ: typ}, &eraseWish)
				case "one disk":
					d, decision = s.clusterHost(t, rescueSetup{typ: typ}, &firstDisk)
					left = 1
				default:
					if typ != robotType {
						t.Skip("as with Robot")
					}
					d, decision = s.ruledHost(t, robotType)
				}
				req := d.tries(decision)
				h := d.run(v1alpha1.StepTakeDecision)
				if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldInstall || hold.OperationID != req.ID || hold.By != byMachine || h.Status.Phase != v1alpha1.HostClaimed {
					t.Errorf("meanwhile: hold %+v, %s", hold, h.Status.Phase)
				}
				if c := d.kept().Status.Claimed; c != nil {
					t.Errorf("before the decision is taken the cluster took %+v", c)
				}
				if by := d.kept().Spec.Decision.By; v1alpha1.DecidedByRule(d.kept().Spec.Decision) || decision == nil && by != byMachine {
					t.Errorf("the decision is %+v", d.kept().Spec.Decision)
				}
				h = d.run(v1alpha1.StepRunInstaller)
				if d.srv.Spec() != nil || !h.Status.Disks.Gate {
					t.Errorf("before the installer: status.disks %+v, the installer got %s", h.Status.Disks, d.srv.Spec())
				}
				first := d.expectTook(req.ID)
				d.expectNowhere()
				took := d.expectCluster(d.run(""), req)
				if !slices.Equal(took.Tables, first.Tables) || len(took.Tables) != 1 {
					t.Errorf("the partition tables %q, before the installer %q", took.Tables, first.Tables)
				}
				if n := len(slices.DeleteFunc(slices.Clone(took.Disks), func(w v1alpha1.WrittenDisk) bool { return w.Use != "" })); n != left {
					t.Errorf("%d disks are left alone, want %d: %+v", n, left, took.Disks)
				}

				d.claimed("")
				d.once()
				if h = d.host(); h.Status.Phase == v1alpha1.HostAvailable || !v1alpha1.DisksGated(h) || h.Spec.Hold != nil {
					t.Errorf("after the claim: %s, %+v, hold %+v", h.Status.Phase, h.Status.Conditions, h.Spec.Hold)
				}
				if c := d.kept().Status.Claimed; c == nil || c.OperationID != req.ID {
					t.Errorf("after the claim the record is %+v", c)
				}
			})
		}
	}
}

// TestInstallForClusterPlain: a profile that is not Talos is refused to a machine, and
// a person's install of Talos goes without a provider ID and leaves no record of a
// cluster.
func TestInstallForClusterPlain(t *testing.T) {
	s := needSuite(t)
	t.Run("another system", func(t *testing.T) {
		t.Parallel()
		d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
		before := d.srv.Disks()
		req := v1alpha1.OperationRequest{ID: "machine-1", Action: v1alpha1.ActionInstall, RequestedBy: byMachine, RequestedAt: d.clock.Now(),
			Params: map[string]string{v1alpha1.ParamProfile: installProfile, v1alpha1.ParamHostname: "web-01"}}
		d.annotate(req.String())
		d.expectUntouched(d.run(""), req, before, "meshi installs nothing but Talos for a cluster")
		d.expectEffects()
	})
	t.Run("a person's", func(t *testing.T) {
		t.Parallel()
		d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
		d.claimed("")
		req := d.installs(nil)
		d.expectTalos(d.run(""), req, "")
		if strings.Contains(string(d.srv.Spec()), "providerID") || d.kept().Status.Claimed != nil {
			t.Errorf("the installer got %s; the cluster took %+v", d.srv.Spec(), d.kept().Status.Claimed)
		}
	})
}

// TestInstallForClusterRefused: nobody but the machine that claimed the host has it
// installed, whatever force says: another machine, one whose name merely begins alike, a
// person, whoever asks where the claim names no machine whole. Nothing is done to the
// server, and nothing is held.
func TestInstallForClusterRefused(t *testing.T) {
	s := needSuite(t)
	const never = "install never runs on a claimed host"
	const only = "it runs only for the machine that claimed the host"
	whole := corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1"}
	noNamespace, otherKind := whole, whole
	noNamespace.Namespace, otherKind.Kind = "", "Metal3Machine"
	slash := corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters/worker-1", Name: "x"}
	for _, tc := range []struct {
		name  string
		claim *corev1.ObjectReference
		by    map[string]string
	}{
		{"claimed", &whole, map[string]string{
			"machine:clusters/worker-2": only, "machine:others/worker-1": only, "machine:clusters/worker-10": only, "machine:clusters/worker-": only,
			"machine:clusters2/worker-1": only, "machine:clusters/worker-1/x": only, "machine:Clusters/Worker-1": only, "machine:/worker-1": only, "machine:worker-1": only, "machine:": only,
			"user:anna": never, "token:admin": never, "proxy:" + byMachine: never, "admin": never, "meshi": never, "": never, "clusters/worker-1": never,
		}},
		{"claimed without a namespace", &noNamespace, map[string]string{"machine:/worker-1": only, byMachine: only, "machine:worker-1": only, "user:anna": never}},
		{"claimed by another kind", &otherKind, map[string]string{byMachine: only, "user:anna": never}},
		{"a claim that reads as two machines'", &slash, map[string]string{"machine:clusters/worker-1/x": only, byMachine: only}},
		{"not claimed", nil, map[string]string{byMachine: "is not claimed: an install that " + byMachine + " asks for runs only on the host that it claimed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
			d.claimIs(tc.claim)
			before := d.srv.Disks()
			for by, want := range tc.by {
				for _, force := range []bool{false, true} {
					req := d.asksAs(by, nil, force)
					d.stores(req.ID)
					h := d.run("")
					d.expectUntouched(h, req, before, want)
					if h.Status.LastOperation.Step != "" || (h.Spec.ConsumerRef == nil) != (tc.claim == nil) {
						t.Errorf("by %q: it came to %s; claim %+v", by, h.Status.LastOperation.Step, h.Spec.ConsumerRef)
					}
				}
			}
			d.expectEffects()
			if kept := d.kept(); kept.Spec.Decision != nil || kept.Status.Claimed != nil {
				t.Errorf("the decision is %+v, the cluster took %+v", kept.Spec.Decision, kept.Status.Claimed)
			}
		})
	}
}

// TestInstallForClusterClaimEnds: the claim ends, or another machine gets the host, before
// the install, in it and after it. Before the installer starts nothing is written, and the
// host is not held. From then on it stays held, whoever has the claim, until the server
// answered; and what the first machine took stays written down, with the gate, so that
// nobody gets the server without a decision about its disks.
func TestInstallForClusterClaimEnds(t *testing.T) {
	s := needSuite(t)
	const atHold, inInstaller, atEnd = "at its hold", "while the installer runs", "as it ends"
	const ended = "the claim of " + byMachine + " on node-1 ended during the install"
	for _, next := range []string{"", "worker-2"} {
		for _, at := range []string{atHold, v1alpha1.StepCheck, v1alpha1.StepLook, v1alpha1.StepCheckDisks, v1alpha1.StepTakeDecision, v1alpha1.StepRunInstaller,
			inInstaller, v1alpha1.StepBootFromDisks, v1alpha1.StepVerify, v1alpha1.StepLookAfter, atEnd} {
			t.Run(fmt.Sprintf("%s, then %q", at, next), func(t *testing.T) {
				t.Parallel()
				d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
				before := d.srv.Disks()
				req := d.tries(nil)
				why := ended
				switch at {
				case atHold:
					if why = "is not claimed"; next != "" {
						why = "is claimed by MeshiMachine clusters/worker-2, and " + byMachine + " asked for the install"
					}
					done := false
					d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
						Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
							if h, ok := obj.(*v1alpha1.MeshiHost); ok && h.Spec.Hold != nil && !done {
								done = true
								d.claimed(next)
							}
							return c.Patch(ctx, obj, patch, opts...)
						},
					})
					d.restart()
				case inInstaller:
					d.stopEffect = "install 1"
					d.untilStopped()
					d.claimed(next)
				case atEnd:
					d.stopRecord = nil
					d.atWrite = func(*rescueAcquisition) error {
						if op := d.host().Status.LastOperation; op != nil && op.Step == v1alpha1.StepLookAfter {
							d.atWrite = nil
							d.claimed(next)
						}
						return nil
					}
				default:
					d.run(at)
					d.claimed(next)
				}
				h := d.run("")
				op := h.Status.LastOperation
				t.Logf("%s: %s", op.State, op.Message)
				if c := h.Spec.ConsumerRef; (c == nil) != (next == "") || c != nil && c.Name != next {
					t.Errorf("claim %+v", c)
				}
				took := d.kept().Status.Claimed
				switch at {
				case atHold, v1alpha1.StepCheck, v1alpha1.StepLook, v1alpha1.StepCheckDisks, v1alpha1.StepTakeDecision:
					d.expectUntouched(h, req, before, why)
					if took != nil {
						t.Errorf("the cluster took %+v", took)
					}
				case v1alpha1.StepRunInstaller:
					// (written down, and then not written to)
					d.expectUntouched(h, req, before, why)
					d.expectTook(req.ID)
				default:
					if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldInstall || hold.OperationID != req.ID {
						t.Errorf("hold %+v", hold)
					}
					want := v1alpha1.HostHeld
					if next != "" {
						want = v1alpha1.HostClaimed
					}
					if h.Status.Phase != want || h.Status.Disks == nil || !h.Status.Disks.Gate {
						t.Errorf("%s, status.disks %+v", h.Status.Phase, h.Status.Disks)
					}
					d.expectTook(req.ID)
					written := at != inInstaller && at != v1alpha1.StepBootFromDisks
					if system := map[bool]string{true: installtest.SystemInstalled, false: installtest.SystemImage}[written]; d.srv.System() != system {
						t.Errorf("the server runs %s, want %s", d.srv.System(), system)
					}
					if in := v1alpha1.InstallOf(h, req.ID); in == nil || v1alpha1.HalfWritten(h) != (in.State != v1alpha1.InstallSucceeded) {
						t.Errorf("half-written %v: %+v", v1alpha1.HalfWritten(h), in)
					}
				}
				d.expectSecret("")
				if at == inInstaller {
					// as after a cancel, nobody stops the installer, which has the file
					d.expectUnsaid()
				} else {
					d.expectNowhere()
				}

				if next == "" {
					return
				}
				// the other machine did not ask for that, and does not get it either
				d.clock.Add(time.Hour)
				d.once()
				if now := d.host(); (now.Spec.Hold == nil) != (h.Spec.Hold == nil) {
					t.Errorf("later the hold is %+v", now.Spec.Hold)
				}
			})
		}
	}
}

// TestInstallForClusterAgain: an attempt fails before the installer, as the installer
// refuses, or while it writes. The next one goes through, with the same decision, also where
// that was the account's rule's, which says nothing of a server that is no new one any
// more. What an attempt recorded stays: the disks once, and the table of each.
func TestInstallForClusterAgain(t *testing.T) {
	s := needSuite(t)
	for _, on := range []string{"empty disks", "disks to erase", "by the rule"} {
		for _, fails := range []string{"before the disks are looked at", "before the installer", "the installer refuses", "it fails while it writes"} {
			t.Run(on+", "+fails, func(t *testing.T) {
				t.Parallel()
				var d *clusterHost
				var decision *v1alpha1.DiskDecision
				switch on {
				case "empty disks":
					d, decision = s.clusterHost(t, rescueSetup{typ: robotType, host: ownKeyUnknown}, nil)
				case "disks to erase":
					d, decision = s.clusterHost(t, rescueSetup{typ: robotType, host: ownKeyUnknown}, &eraseWish)
				default:
					d, decision = s.ruledHost(t, robotType)
					d.setStatus(ownKeyUnknown)
				}
				first, tables := d.tries(decision), 0
				switch fails {
				case "before the disks are looked at":
					d.run(v1alpha1.StepCheckDisks)
					d.withdraw()
				case "before the installer":
					d.run(v1alpha1.StepRunInstaller)
					d.withdraw()
					tables = 1
				case "the installer refuses":
					d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Refuse })
					tables = 1
				default:
					d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Fail })
					tables = 1
				}
				h := d.run("")
				t.Log(h.Status.LastOperation.Message)
				wrote := fails == "it fails while it writes"
				if wrote {
					d.expectHalf(h, first)
					if msg := h.Status.LastOperation.Message; !strings.Contains(msg, "the disks may be half-written: its cluster installs again, or release it once the claim is gone") || strings.Contains(msg, "install again, or release") {
						t.Errorf("the message is %q", msg)
					}
				} else {
					d.expectNotHeld(h)
				}
				if h.Status.Phase != v1alpha1.HostClaimed {
					t.Errorf("the host is %s", h.Status.Phase)
				}
				took := d.kept().Status.Claimed
				if (took == nil) != (tables == 0) || took != nil && len(took.Tables) != tables {
					t.Errorf("the first attempt took %+v", took)
				}
				if dec := d.kept().Spec.Decision; dec == nil || on != "disks to erase" && (dec.By != byMachine || dec.Source != v1alpha1.DecisionByPerson || dec.Free || dec.Policy != "") ||
					decision != nil && (dec.Hash != decision.Hash || dec.Text != decision.Text) {
					t.Errorf("the decision is %+v, before %+v", dec, decision)
				}

				d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
				d.clock.Add(time.Minute)
				d.once()
				h = d.run("")
				second := d.tries(decision)
				h = d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("the second attempt ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				now := d.kept().Status.Claimed
				if now == nil || now.OperationID != second.ID {
					t.Fatalf("the second attempt took %+v", now)
				}
				if took != nil {
					for _, table := range took.Tables {
						if !slices.Contains(now.Tables, table) {
							t.Errorf("the table %s of the first attempt is gone: %q", table, now.Tables)
						}
					}
					if len(now.Disks) != len(took.Disks) {
						t.Errorf("the disks were %+v, and are %+v", took.Disks, now.Disks)
					}
				}
				d.expectServer(installtest.SystemInstalled)
				if h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostClaimed || !h.Status.Disks.Gate {
					t.Errorf("hold %+v, %s, status.disks %+v", h.Spec.Hold, h.Status.Phase, h.Status.Disks)
				}
				for _, disk := range d.srv.Disks().Disks {
					if disk.Table != "" && !slices.ContainsFunc(now.Tables, func(t string) bool { return strings.EqualFold(t, disk.Table) }) {
						t.Errorf("%s has the partition table %s, and the record has %q", disk.Name, disk.Table, now.Tables)
					}
				}
				d.expectNowhere()
			})
		}
	}
}

// TestInstallForClusterDiskLeft: the installer leaves a disk alone, and that has to look
// empty right before anything is written: data that came since the look, a partition table
// that nobody can read more of, or data that a person chose to keep end the install, and
// nothing is written.
func TestInstallForClusterDiskLeft(t *testing.T) {
	s := needSuite(t)
	table := func(survey *umpdisks.Survey) {
		survey.Disks[1].Table, survey.Disks[1].Samples, survey.Disks[1].Word = "7d1e2f3a-4b5c-4d6e-8f70-81920a3b4c5d", "", ""
	}
	mail := func(survey *umpdisks.Survey) {
		table(survey)
		survey.Things = append(survey.Things, umpdisks.Thing{
			Key: "mail", On: []string{survey.Disks[1].Key}, Kind: umpdisks.KindPartition, Name: survey.Disks[1].Name + "1", Holds: "ext4", Label: "mail",
			Start: 1 << 20, Size: 40 << 30, Used: 30 << 30,
			Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "3f2b1c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"}},
			Place:    []umpdisks.Identity{{Kind: umpdisks.IDPartition, Value: "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"}},
		})
	}
	for _, tc := range []struct {
		name   string
		was    func(*umpdisks.Survey)
		comes  func(*umpdisks.Survey)
		at     string
		person bool
	}{
		{name: "data since the look", comes: mail, at: v1alpha1.StepCheckDisks},
		{name: "a partition table since the look", comes: table, at: v1alpha1.StepCheckDisks},
		{name: "data that somebody keeps", was: mail},
		{name: "data that somebody keeps, for a person", was: mail, person: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, &firstDisk)
			set := func(change func(*umpdisks.Survey)) {
				survey := d.srv.Disks()
				change(survey)
				if err := d.srv.SetDisks(survey); err != nil {
					t.Fatal(err)
				}
			}
			if tc.was != nil {
				set(tc.was)
				d.keepSurvey()
			}
			decision := d.decideInstall(d.wishFor(firstDisk))
			if tc.person {
				d.claimed("")
				req := d.installs(decision)
				if op := d.run("").Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
					t.Errorf("a person's install ended %s: %s", op.State, op.Message)
				}
				return
			}
			req := d.tries(decision)
			if tc.comes != nil {
				d.run(tc.at)
				set(tc.comes)
			}
			before := d.srv.Disks()
			h := d.run("")
			t.Log(h.Status.LastOperation.Message)
			d.expectUntouched(h, req, before, "Nothing was written")
			if c := d.kept().Status.Claimed; c != nil {
				t.Errorf("the cluster took %+v", c)
			}
			if msg := h.Status.LastOperation.Message; tc.comes == nil && !strings.Contains(msg, "The install leaves a disk alone that does not look empty: ") {
				t.Errorf("the message is %q", msg)
			}
			d.expectNowhere()
		})
	}
}

// claimWrites has each write of status.claimed go through write, with the number that it
// has.
func (d *clusterHost) claimWrites(write func(n int, do func() error) error) *int {
	n := 0
	d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			do := func() error { return c.SubResource(sub).Patch(ctx, obj, patch, opts...) }
			if _, ok := obj.(*v1alpha1.MeshiHostDisks); !ok {
				return do()
			}
			if data, err := patch.Data(obj); err != nil || !strings.Contains(string(data), `"claimed":`) {
				return errors.Join(err, do())
			}
			n++
			return write(n, do)
		},
	})
	d.restart()
	return &n
}

// TestInstallForClusterRecord: what the cluster takes is written down before anything is
// written to the disks, or the install stops: where the write fails, also one whose answer
// alone was lost, where the CRD does not know the field, and where somebody removed the
// record before the installer started. A conflict is none of that.
func TestInstallForClusterRecord(t *testing.T) {
	s := needSuite(t)
	change := func(d *clusterHost, mutate func(*v1alpha1.MeshiHostDisks)) {
		kept := d.kept()
		mutate(kept)
		if err := d.s.c.Status().Update(context.Background(), kept); err != nil {
			d.t.Fatal(err)
		}
	}
	t.Run("a conflict", func(t *testing.T) {
		t.Parallel()
		d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
		n := d.claimWrites(func(n int, do func() error) error {
			if n == 1 {
				change(d, func(k *v1alpha1.MeshiHostDisks) { k.Status.Survey.OperationID = "another-look" })
			}
			return do()
		})
		req := d.tries(nil)
		d.expectCluster(d.run(""), req)
		if *n != 2 {
			t.Errorf("%d writes", *n)
		}
	})
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("it fails, written %v", lost), func(t *testing.T) {
			t.Parallel()
			d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
			fail := true
			d.claimWrites(func(_ int, do func() error) error {
				if !fail {
					return do()
				}
				if lost {
					if err := do(); err != nil {
						return err
					}
				}
				return apierrors.NewInternalError(errors.New("the store is down"))
			})
			before := d.srv.Disks()
			req := d.tries(nil)
			d.expectUntouched(d.run(""), req, before, "recording which disks the cluster takes failed: ")
			if c := d.kept().Status.Claimed; (c != nil) != lost {
				t.Errorf("the cluster took %+v", c)
			}
			fail = false
			d.clock.Add(time.Minute)
			req = d.tries(nil)
			if op := d.run("").Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
				t.Errorf("the next attempt ended %s: %s", op.State, op.Message)
			}
		})
	}
	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
		before := d.srv.Disks()
		req := d.tries(nil)
		d.run(v1alpha1.StepRunInstaller)
		change(d, func(k *v1alpha1.MeshiHostDisks) { k.Status.Claimed = nil })
		d.expectUntouched(d.run(""), req, before, "the record of the disks of node-1 that the cluster takes was removed during the install")
	})
	t.Run("an older CRD", func(t *testing.T) {
		t.Parallel()
		old := s.withOlderCRD(t, "meshihostdisks", func(schema map[string]any) {
			properties := schema["status"].(map[string]any)["properties"].(map[string]any)
			if _, ok := properties["claimed"]; !ok {
				t.Fatal("the CRD has no status.claimed to take away")
			}
			delete(properties, "claimed")
		})
		old.storage = s.storage
		d, _ := old.clusterHost(t, rescueSetup{typ: robotType}, nil)
		before := d.srv.Disks()
		req := d.tries(nil)
		d.expectUntouched(d.run(""), req, before, "is older than meshi and does not know status.claimed; upgrade meshi's CRDs")
	})
	t.Run("an older CRD of the host", func(t *testing.T) {
		t.Parallel()
		old := s.withOlderHosts(t, func(schema map[string]any) {
			spec := schema["spec"].(map[string]any)
			spec["x-kubernetes-validations"] = append(slices.DeleteFunc(spec["x-kubernetes-validations"].([]any), func(r any) bool {
				return strings.Contains(r.(map[string]any)["rule"].(string), "self.consumerRef) || ")
			}), map[string]any{"rule": "!has(self.hold) || !has(self.consumerRef)", "message": "a held host cannot be claimed; release it first"})
		})
		old.storage = s.storage
		d, _ := old.clusterHost(t, rescueSetup{typ: robotType}, nil)
		before := d.srv.Disks()
		req := d.tries(nil)
		d.expectUntouched(d.run(""), req, before, "takes no hold beside a claim: it may be older than meshi; upgrade meshi's CRDs")
		d.expectEffects()
	})
}

// TestInstallForClusterCancelled: a person withdraws the cluster's request. The hold goes
// where nothing was written, and stays else; the message says that a claimed host is
// neither installed nor released by a person.
func TestInstallForClusterCancelled(t *testing.T) {
	s := needSuite(t)
	const unseen = "the new system is written completely, but meshi did not see it run: look at it with talosctl; its cluster installs again, or release it once the claim is gone"
	for _, tc := range []struct{ step, end, server string }{
		{step: v1alpha1.StepCheck, end: "cleanup: done", server: installtest.SystemRunning},
		{step: v1alpha1.StepRunInstaller, end: "the disks may be half-written: its cluster installs again, or release it once the claim is gone", server: installtest.SystemImage},
		{step: v1alpha1.StepBootFromDisks, end: unseen + "; the server stays in the rescue system: a reset starts the new system", server: installtest.SystemImage},
		{step: v1alpha1.StepVerify, end: unseen, server: installtest.SystemInstalled},
	} {
		t.Run(tc.step, func(t *testing.T) {
			t.Parallel()
			d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
			var req v1alpha1.OperationRequest
			if tc.step == v1alpha1.StepCheck {
				req = d.asksAs(byMachine, nil, false)
			} else {
				req = d.tries(nil)
			}
			if tc.step == v1alpha1.StepRunInstaller {
				d.stopEffect = "install 1"
				d.untilStopped()
			} else {
				d.run(tc.step)
				if tc.step == v1alpha1.StepCheck {
					d.once()
				}
			}
			d.withdraw()
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !cancelled(op) || !strings.HasSuffix(op.Message, "; "+tc.end) {
				t.Errorf("ended %s: %s\nwant at its end: %s", op.State, op.Message, tc.end)
			}
			d.expectServer(tc.server)
			if tc.step == v1alpha1.StepCheck {
				d.expectNotHeld(h)
				d.expectSecret("")
				return
			}
			d.expectHalf(h, req)
		})
	}
}

// TestInstallForClusterRestarts: meshi stops right after each of its writes, of the
// operation's record and of the host's MeshiHostDisks, and after every side effect; a new
// one goes on, and ends where the first would have: the record of the disks, the gate, the
// node's ID, and no hold.
func TestInstallForClusterRestarts(t *testing.T) {
	s := needSuite(t)
	starts := func(t *testing.T, on string) (*clusterHost, v1alpha1.OperationRequest) {
		var d *clusterHost
		var decision *v1alpha1.DiskDecision
		if on == "by the rule" {
			d, decision = s.ruledHost(t, robotType)
		} else {
			d, decision = s.clusterHost(t, rescueSetup{typ: robotType}, nil)
		}
		d.writes, d.diskWrites, d.writeSteps = 0, 0, nil
		return d, d.tries(decision)
	}
	for _, on := range []string{"empty disks", "by the rule"} {
		first, req := starts(t, on)
		seen := len(first.srv.Effects())
		first.expectCluster(first.run(""), req)
		effects := first.srv.Effects()[seen:]
		if first.writes < 10 || first.diskWrites < 4 {
			t.Fatalf("%d writes, %d of the disks: nothing to stop at", first.writes, first.diskWrites)
		}
		check := func(t *testing.T, d *clusterHost, req v1alpha1.OperationRequest) {
			t.Helper()
			h := d.run("")
			d.once() // (a meshi that starts looks at every host)
			h = d.host()
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				// an arm or a reset that was recorded may have gone out: meshi does
				// not send it again
				if !strings.Contains(op.Message, "look at the server") && !strings.Contains(op.Message, startedOwn+" again, not into the rescue system, or the reset did not restart it") {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				if d.srv.Count("arm") > 1 || d.srv.Count("install") > 1 {
					t.Errorf("the server saw %q", d.srv.Effects())
				}
				d.expectNotHeld(h)
				d.expectSecret("")
				return
			}
			d.expectCluster(h, req)
			if got := d.srv.Effects()[seen:]; !slices.Equal(got, effects) {
				t.Errorf("the server saw %q, want %q", got, effects)
			}
		}
		for n := 1; n <= first.writes; n++ {
			t.Run(fmt.Sprintf("%s, after write %d", on, n), func(t *testing.T) {
				t.Parallel()
				d, req := starts(t, on)
				d.stopWrite = n
				check(t, d, req)
			})
		}
		for n := 1; n <= first.diskWrites; n++ {
			t.Run(fmt.Sprintf("%s, after disk write %d", on, n), func(t *testing.T) {
				t.Parallel()
				d, req := starts(t, on)
				d.stopDiskWrite = n
				check(t, d, req)
				if !d.stopped {
					t.Error("meshi did not stop")
				}
			})
		}
		counts := map[string]int{}
		for _, e := range first.srv.Effects()[:seen] {
			counts[e]++
		}
		for _, e := range effects {
			counts[e]++
			stop := fmt.Sprintf("%s %d", e, counts[e])
			t.Run(on+", at "+stop, func(t *testing.T) {
				t.Parallel()
				d, req := starts(t, on)
				d.stopEffect = stop
				check(t, d, req)
				if !d.stopped {
					t.Error("meshi did not stop")
				}
			})
		}
	}

	// the operation has ended, and the write that removes the hold has not come
	t.Run("the hold is still there", func(t *testing.T) {
		t.Parallel()
		d, _ := s.clusterHost(t, rescueSetup{typ: robotType}, nil)
		fail := true
		d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if data, err := patch.Data(obj); err == nil && fail && strings.Contains(string(data), `"hold":null`) {
					return apierrors.NewInternalError(errors.New("the store is down"))
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		d.restart()
		req := d.tries(nil)
		h := d.run("")
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Spec.Hold == nil {
			t.Fatalf("ended %s: %s; hold %+v", op.State, op.Message, h.Spec.Hold)
		}
		fail = false
		d.restart()
		d.once()
		d.expectCluster(d.host(), req)
	})
}

// TestInstallForClusterLost: the database loses the last records of a cluster's install.
// The host stays claimed and held, with the gate, and says what the cluster took where
// that is known still: where the write of it was lost too, from the record of the look
// that it was made from.
func TestInstallForClusterLost(t *testing.T) {
	s := needSuite(t)
	// what a state has: status.claimed, and what that is made from
	has := func(t *testing.T, states *lostStates, i int) (written, known bool) {
		t.Helper()
		rec := &installRecord{}
		if left := states.hosts[i].Status.LastOperation; left != nil {
			var err error
			if rec, err = readInstallRecord(left.Checkpoint); err != nil {
				t.Fatal(err)
			}
		}
		return states.disks[i].Status.Claimed != nil, rec.Rescue != nil && rec.writes() != nil && rec.Look != ""
	}
	for _, on := range []string{"empty disks", "disks to erase"} {
		starts := func(t *testing.T) (*clusterHost, *lostStates, v1alpha1.OperationRequest) {
			wish := &eraseWish
			if on == "empty disks" {
				wish = nil
			}
			d, decision := s.clusterHost(t, rescueSetup{typ: robotType}, wish)
			req := d.tries(decision)
			return d, d.keepStates(), req
		}
		first, _, _ := starts(t)
		if op := first.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
			t.Fatalf("ended %s: %s", op.State, op.Message)
		}
		counts, stops := map[string]int{}, []string{}
		for _, e := range first.srv.Effects() {
			counts[e]++
			stops = append(stops, fmt.Sprintf("%s %d", e, counts[e]))
		}
		// goesBack has meshi stop, and the database go back to the state that at names of
		// so many; -1 where there is none.
		goesBack := func(t *testing.T, stop string, at func(*testing.T, *lostStates) int) {
			t.Parallel()
			d, states, req := starts(t)
			d.stopEffect = stop
			d.untilStopped()
			i := at(t, states)
			if i < 0 {
				t.Skip("there is no such state")
			}
			d.awaitShutdown()
			d.awaitBoot()
			installs := d.srv.Count("install")
			written, known := has(t, states, i)
			d.lose(states, i)
			h := d.run("")
			op := h.Status.LastOperation
			t.Logf("%s: %s", op.State, op.Message)
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "interrupted: the database lost its last changes at ") || d.srv.Count("install") > max(installs, 1) {
				t.Errorf("%s ended %s: %s; %q", op.ID, op.State, op.Message, d.srv.Effects())
			}
			if hold := h.Spec.Hold; hold == nil || hold.Reason != v1alpha1.HoldInstall || hold.OperationID != req.ID || !v1alpha1.HalfWritten(h) || h.Status.Phase != v1alpha1.HostClaimed || h.Spec.ConsumerRef == nil {
				t.Errorf("hold %+v, claim %+v, %s, installs %+v", hold, h.Spec.ConsumerRef, h.Status.Phase, h.Status.Installs)
			}
			if h.Status.Disks == nil || !h.Status.Disks.Gate {
				t.Errorf("status.disks %+v", h.Status.Disks)
			}
			if written || known {
				d.expectTook(req.ID)
			} else if c := d.kept().Status.Claimed; c != nil {
				t.Errorf("nobody knows the disks any more, and the cluster took %+v", c)
			}
			d.clock.Add(time.Hour)
			d.once()
			if h = d.host(); h.Spec.Hold == nil {
				t.Error("later the host is not held")
			}
		}
		for _, stop := range stops {
			for i := range lostAt(1 << 10) {
				t.Run(fmt.Sprintf("%s, %s, state %d", on, stop, i), func(t *testing.T) {
					goesBack(t, stop, func(_ *testing.T, states *lostStates) int {
						if at := lostAt(len(states.hosts)); i < len(at) {
							return at[i]
						}
						return -1
					})
				})
			}
		}

		// the installer runs, and the write of what the cluster takes is among those that
		// the database lost: each state that has only what that was made from
		const installer = "install 1"
		probe, states, _ := starts(t)
		probe.stopEffect = installer
		probe.untilStopped()
		unwritten := func(t *testing.T, states *lostStates) (out []int) {
			t.Helper()
			for i := range states.hosts {
				if written, known := has(t, states, i); known && !written {
					out = append(out, i)
				}
			}
			return out
		}
		n := len(unwritten(t, states))
		if n == 0 {
			t.Errorf("%s: no state has what status.claimed is made from without that itself", on)
		}
		for i := range n {
			t.Run(fmt.Sprintf("%s, before the record of the disks, state %d", on, i), func(t *testing.T) {
				goesBack(t, installer, func(t *testing.T, states *lostStates) int {
					at := unwritten(t, states)
					if i >= len(at) {
						t.Fatalf("there are %d such states, want %d", len(at), n)
					}
					return at[i]
				})
			})
		}
	}
}

// TestClaimAndHoldRules: which claims and holds the CRD lets stand beside each other,
// whoever writes: an install's hold comes beside a claim, and no other; a claim never
// begins beside a hold, not even beside that.
func TestClaimAndHoldRules(t *testing.T) {
	s := needSuite(t)
	d := s.stepsHost(t, true, nil)
	const claim = `"consumerRef":{"kind":"MeshiMachine","namespace":"clusters","name":"worker-1"}`
	const other = `"consumerRef":{"kind":"MeshiMachine","namespace":"clusters","name":"worker-2"}`
	const install, inUse, later = `"hold":{"reason":"Install"}`, `"hold":{"reason":"InUse"}`, `"hold":{"reason":"GivenBack"}`
	const noClaim, noHold = `"consumerRef":null`, `"hold":null`
	const beside, begins = "a claimed host cannot be held, but for an install", "a held host cannot be claimed; release it first"
	for _, step := range []struct{ write, refused string }{
		{claim, ""},
		{inUse, beside},
		{later, beside},
		{install, ""},
		{inUse, beside},
		{other, ""},                 // as a restore writes it, beside the hold
		{noClaim, ""},               // the hold outlasts the claim
		{claim, begins},             // and no claim begins beside it
		{inUse, ""},                 //
		{claim, beside},             //
		{claim + "," + noHold, ""},  // both in one write
		{noClaim + "," + inUse, ""}, //
		{claim + "," + install, begins},
		{noHold, ""},
		{claim + "," + install, begins},
		{claim + "," + inUse, beside},
	} {
		h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: d.key.Namespace, Name: d.key.Name}}
		err := s.c.Patch(context.Background(), h, client.RawPatch(types.MergePatchType, []byte(`{"spec":{`+step.write+`}}`)))
		switch {
		case step.refused == "" && err != nil:
			t.Fatalf("%s: %v", step.write, err)
		case step.refused != "" && (!apierrors.IsInvalid(err) || !strings.Contains(err.Error(), step.refused)):
			t.Fatalf("%s: %v, want %q", step.write, err, step.refused)
		}
	}
}
