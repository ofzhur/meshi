// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/machineconfig"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// talosProfile is the published profile of Talos in the fake storage.
const talosProfile = "talos-1.15"

// talosHost is an installHost that Talos goes on.
type talosHost struct {
	*rescueHost
	talos *installtest.Talos
	// config is the machine configuration of the next install.
	config string
	// logged is what the host controller logged.
	logged *lineLog
}

// lineLog keeps the lines of a log.
type lineLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lineLog) add(prefix, args string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text.WriteString(prefix + " " + args + "\n")
}

func (l *lineLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// talosHost makes a server that becomes a machine of the type in a cluster, and
// what answers there then.
func (s *testSuite) talosHost(t *testing.T, setup rescueSetup, machine string, answer installtest.TalosAnswer) *talosHost {
	t.Helper()
	talos, config := talosCluster(t, machine, answer)
	change := setup.machine
	setup.machine = func(o *installtest.Options) {
		o.Talos = talos
		if change != nil {
			change(o)
		}
	}
	return s.installHost(t, setup).takesTalos(talos, config)
}

// talosCluster is a cluster, with a machine configuration for a machine of the
// type.
func talosCluster(t *testing.T, machine string, answer installtest.TalosAnswer) (*installtest.Talos, string) {
	t.Helper()
	talos, err := installtest.NewTalos(machine)
	if err != nil {
		t.Fatal(err)
	}
	talos.Answer = answer
	config, err := talos.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	return talos, string(config)
}

func (d *rescueHost) takesTalos(talos *installtest.Talos, config string) *talosHost {
	out := &talosHost{rescueHost: d, talos: talos, config: config, logged: &lineLog{}}
	d.log = funcr.New(out.logged.add, funcr.Options{Verbosity: 7})
	return out
}

// addConfig puts lines below machine: in the machine configuration.
func (d *talosHost) addConfig(lines string) {
	d.t.Helper()
	was := d.config
	if d.config = strings.Replace(was, "\ncluster:", "\n"+strings.TrimSuffix(lines, "\n")+"\ncluster:", 1); d.config == was {
		d.t.Fatal("the machine configuration has no place for it")
	}
}

// secretName is the Secret of the host's machine configuration.
func (d *talosHost) secretName() string { return v1alpha1.HostInstallSecretName(d.key.Name) }

// secret is that Secret; nil for none.
func (d *talosHost) secret() *corev1.Secret {
	d.t.Helper()
	var sec corev1.Secret
	key := d.key
	key.Name = d.secretName()
	switch err := d.s.c.Get(context.Background(), key, &sec); {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		d.t.Fatal(err)
	}
	return &sec
}

// expectSecret checks for which operation there is a machine configuration; ""
// for none.
func (d *talosHost) expectSecret(id string) {
	d.t.Helper()
	got := ""
	if sec := d.secret(); sec != nil {
		got = string(sec.Data[v1alpha1.InstallSecretOperation])
	}
	if got != id {
		d.t.Errorf("a machine configuration is stored for the operation %q, want %q", got, id)
	}
}

// asks requests an install of Talos, without storing the file.
func (d *talosHost) asks(decision *v1alpha1.DiskDecision, params ...string) v1alpha1.OperationRequest {
	d.t.Helper()
	all := map[string]string{v1alpha1.ParamProfile: talosProfile, v1alpha1.ParamHostname: "web-01"}
	if decision != nil {
		all[v1alpha1.ParamDecision] = decision.Hash
	}
	for i := 0; i+1 < len(params); i += 2 {
		all[params[i]] = params[i+1]
	}
	return d.ask(v1alpha1.ActionInstall, all)
}

// stores stores the file for a request, as the API does right after it.
func (d *talosHost) stores(id string) {
	d.t.Helper()
	if err := machineconfig.Put(context.Background(), d.s.c, d.s.c, d.host(), id, []byte(d.config)); err != nil {
		d.t.Fatal(err)
	}
}

// installs requests an install of Talos, as the API does.
func (d *talosHost) installs(decision *v1alpha1.DiskDecision, params ...string) v1alpha1.OperationRequest {
	d.t.Helper()
	req := d.asks(decision, params...)
	d.stores(req.ID)
	return req
}

// erases has a person look at the disks and decide to erase them all.
func (d *talosHost) erases() *v1alpha1.DiskDecision {
	d.t.Helper()
	d.keepSurvey()
	return d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
}

// expectNowhere looks for the machine configuration in everything that meshi wrote
// (expectUnsaid). And neither the installer's file nor the specification is in the
// memory of the rescue system still.
func (d *talosHost) expectNowhere() {
	d.t.Helper()
	d.expectUnsaid()
	for path := range d.srv.Files() {
		d.t.Errorf("%s is still in the memory of the rescue system", path)
	}
}

// expectUnsaid looks for the machine configuration, its token and the
// authority's key in everything that meshi wrote but the one Secret: the host,
// what is kept of its disks, the account, every checkpoint and every progress
// line, the audit log, the events and the log.
func (d *talosHost) expectUnsaid() {
	d.t.Helper()
	acct, err := d.s.getAccount(d.key.Namespace, "rescue")
	if err != nil {
		d.t.Fatal(err)
	}
	events := drain(d.events)
	for _, e := range events {
		d.events.Events <- e
	}
	h, kept := d.host(), d.s.hostDisks(d.t, d.key)
	d.mu.Lock()
	raw, err := json.Marshal([]any{h, kept, acct, d.checkpoints, d.says, d.audit.Events(), events})
	d.mu.Unlock()
	if err != nil {
		d.t.Fatal(err)
	}
	logged := d.logged.String()
	if !strings.Contains(logged, "operation") {
		d.t.Errorf("the log says nothing of an operation: %q", logged)
	}
	written := string(raw) + "\n" + logged
	words := []string{installtest.PlantedToken, d.config}
	if _, key, ok := strings.Cut(d.config, "key: \""); ok {
		if key, _, _ = strings.Cut(key, "\""); key != "" {
			words = append(words, key)
		}
	}
	for i, word := range words {
		for form, text := range map[string]string{"as it is": word, "as JSON": quotedText(word), "in base64": base64.StdEncoding.EncodeToString([]byte(word))} {
			if strings.Contains(written, text) {
				d.t.Errorf("word %d of the machine configuration shows %s in what meshi wrote", i, form)
			}
		}
	}
	d.expectNoSecrets()
}

// quotedText is a text as it is within one of JSON.
func quotedText(s string) string {
	raw, _ := json.Marshal(s)
	return strings.Trim(string(raw), `"`)
}

// expectTalos checks what is known of a server with Talos on it, after an
// install that went through: said is what the message says between the host's
// name and the hold.
func (d *talosHost) expectTalos(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest, said string) {
	d.t.Helper()
	op := h.Status.LastOperation
	want := "Talos (v1.15.0) is installed as web-01" + said + ". Held until someone releases it"
	if op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || op.Message != want {
		d.t.Fatalf("ended %s at %s: %s\nwant: %s", op.State, op.Step, op.Message, want)
	}
	d.expectServer(installtest.SystemInstalled)
	if n := d.srv.Count("install"); n != 1 {
		d.t.Errorf("%d installers", n)
	}
	if h.Spec.Hold == nil || h.Spec.Hold.OperationID != req.ID || h.Status.Phase != v1alpha1.HostHeld {
		d.t.Errorf("hold %+v, %s", h.Spec.Hold, h.Status.Phase)
	}
	in := v1alpha1.LatestInstall(h)
	if in == nil || in.OperationID != req.ID || in.State != v1alpha1.InstallSucceeded || in.System != "Talos (v1.15.0)" || in.Admin != "" ||
		in.ImageVersion != "1.15.0" || in.Message != want || in.Hostname != "web-01" || in.Profile != talosProfile {
		d.t.Errorf("install %+v", in)
	}
	if !v1alpha1.RunsWithoutSSH(h) || v1alpha1.HalfWritten(h) {
		d.t.Errorf("the host does not say that it runs a system without SSH: %+v", h.Status.Installs)
	}
	if !slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool {
		return e.Type == v1alpha1.HistoryInstalled && e.OperationID == req.ID && e.Message == "Talos (v1.15.0) as web-01, profile published/talos-1.15; no SSH"
	}) {
		d.t.Errorf("history %+v", h.Status.History)
	}
	if i := h.Status.Inspection; i == nil || i.HostKey != "" || i.LoginHostKey != "" {
		d.t.Errorf("the host key of the old system is kept: %+v", i)
	}

	// nobody has looked at its disks, and the look before is of another system
	const noSSH = "Talos has no SSH, so nobody can look at its disks while it runs"
	if on := h.Status.Disks; on == nil || on.Word != v1alpha1.DisksNotLooked || on.Reason != noSSH || on.Sentence != "" || on.Decision != "" || !on.Gate {
		d.t.Errorf("status.disks %+v", on)
	}
	if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Status != metav1.ConditionUnknown || c.Reason != v1alpha1.DisksFreeNotLooked {
		d.t.Errorf("DisksFree %+v", c)
	}
	kept := d.s.hostDisks(d.t, d.key)
	if kept.Status.Survey != nil || kept.Status.LastCheck != nil || kept.Status.Written != nil || kept.Spec.Decision != nil {
		d.t.Errorf("of the disks is kept: survey %v, last check %v, written %v, decision %v", kept.Status.Survey, kept.Status.LastCheck, kept.Status.Written, kept.Spec.Decision)
	}
	if a := kept.Status.Afterwards; a == nil || a.OperationID != req.ID || a.Result != v1alpha1.AfterwardsNotLooked {
		d.t.Errorf("afterwards %+v", a)
	}
	d.expectSecret("")
}

// waitsForTalos is the progress while nobody answers.
func (d *talosHost) waitsForTalos() string {
	return "waiting for Talos to answer on port 50000 of " + d.address + ", for up to 15 minutes"
}

// aWorker is what the message says of a worker that nobody could ask.
const aWorker = ", and nobody has seen it run: a worker answers once it reaches its control plane at https://192.0.2.10:6443. " +
	"If it does not come up, try one hard reboot, then look at the network in its machine configuration and at a firewall before port 50000"

// TestInstallTalos: Talos on a server of Robot and of Hetzner Cloud: a control
// plane and a worker that answer, and a worker that nobody can ask yet, which is
// installed all the same once verify waited its 15 minutes. Afterwards the host
// says what runs there and that nobody can look at its disks; and once it is
// released it is Pending, until somebody decides about them.
func TestInstallTalos(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, tc := range []struct {
			name, machine string
			answer        installtest.TalosAnswer
			off           bool
		}{
			{name: "a control plane", machine: "controlplane"},
			{name: "a worker", machine: "worker", off: true},
			{name: "a silent worker", machine: "worker", answer: installtest.TalosSilent},
		} {
			t.Run(string(typ)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				d := s.talosHost(t, rescueSetup{typ: typ, off: tc.off}, tc.machine, tc.answer)
				req := d.installs(d.erases())
				h := d.run(v1alpha1.StepVerify)
				d.expectSecret(req.ID)
				d.expectNowhere()
				began := d.clock.Now()
				h, lines := d.follow(nil)
				said, waited := "", d.clock.Now().Sub(began)
				if tc.answer == installtest.TalosSilent {
					said = aWorker
					if waited < waitWindow || waited > waitWindow+2*installLook {
						t.Errorf("it waited %s", waited)
					}
					if got := lines[v1alpha1.StepVerify]; !slices.Contains(got, d.waitsForTalos()) {
						t.Errorf("verify said %q", got)
					}
				} else if waited > time.Minute {
					t.Errorf("it waited %s for one that answers", waited)
				}
				d.expectTalos(h, req, said)
				ev := d.expectAudit(req)
				if _, ok := ev.Details["machineConfig"]; ok || strings.Contains(ev.Details["params"], "machineConfig") {
					t.Errorf("audit details %v", ev.Details)
				}
				d.expectNowhere()

				d.ask(v1alpha1.ActionRelease, nil)
				d.action = v1alpha1.ActionRelease
				if h = d.run(""); h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostPending || !v1alpha1.DisksGated(h) {
					t.Errorf("after the release: hold %+v, %s, %s", h.Spec.Hold, h.Status.Phase, h.Status.LastOperation.Message)
				}
			})
		}
	}
}

// TestInstallTalosUnseen: what does not show itself as the cluster's Talos once
// verify waited 15 minutes: a control plane that does not answer, another
// cluster's, one that has the certificate without its key, another system. A Talos
// without a configuration ends the install at once. Each is written completely, so
// the server stays as it is and the host held, and meshi restarts nothing.
func TestInstallTalosUnseen(t *testing.T) {
	s := needSuite(t)
	const (
		note = "; cleanup: done; the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release"
		hint = " (where the server's screen stands still, one hard reboot helps)"
	)
	for _, tc := range []struct {
		name, machine string
		answer        installtest.TalosAnswer
		// said is ump's sentence, with the address and the name of the server.
		said   func(address, name string) string
		atOnce bool
	}{
		{name: "a silent control plane", machine: "controlplane", answer: installtest.TalosSilent, said: func(address, _ string) string {
			return "Talos does not answer on port 50000 of " + address + " within 15 minutes: look at the server's console; " +
				"a firewall in front of that port and the network in the machine configuration are the usual causes" + hint
		}},
		{name: "a control plane without TLS", machine: "controlplane", answer: installtest.TalosNoTLS, said: func(address, _ string) string {
			return "Talos does not answer on port 50000 of " + address + " within 15 minutes: look at the server's console; " +
				"a firewall in front of that port and the network in the machine configuration are the usual causes; " +
				"something answers there that is no Talos with a certificate" + hint
		}},
		{name: "another cluster", machine: "controlplane", answer: installtest.TalosOtherCluster, said: func(address, _ string) string {
			return "another cluster's Talos answers at " + address + hint
		}},
		{name: "a worker of another cluster", machine: "worker", answer: installtest.TalosOtherCluster, said: func(address, _ string) string {
			return "another cluster's Talos answers at " + address + hint
		}},
		{name: "an open Talos", machine: "worker", answer: installtest.TalosOpen, atOnce: true, said: func(_, name string) string {
			return name + " runs Talos without a configuration and can be taken over by anyone who reaches port 50000: switch it off or install it again"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.talosHost(t, rescueSetup{typ: robotType}, tc.machine, tc.answer)
			req := d.installs(d.erases())
			d.run(v1alpha1.StepVerify)
			effects, began := d.srv.Effects(), d.clock.Now()
			h, lines := d.follow(nil)
			waited := d.clock.Now().Sub(began)
			op := h.Status.LastOperation
			want := "verify of install failed: " + tc.said(d.address, ispclient.Machine(h).Name) + note
			if op.State != v1alpha1.OperationFailed || op.Message != want {
				t.Errorf("ended %s: %s\nwant: %s", op.State, op.Message, want)
			}
			if tc.atOnce != (waited < time.Minute) || waited > waitWindow+2*installLook {
				t.Errorf("it waited %s", waited)
			}
			if got := lines[v1alpha1.StepVerify]; !tc.atOnce && !slices.Contains(got, d.waitsForTalos()) {
				t.Errorf("verify said %q", got)
			}
			if got := d.srv.Effects(); !slices.Equal(got, effects) {
				t.Errorf("the server saw %q after %q", got, effects)
			}
			d.expectServer(installtest.SystemInstalled)
			d.expectHeldFor(h, req)
			if in := v1alpha1.LatestInstall(h); in == nil || in.State != v1alpha1.InstallFailed || in.System != "" {
				t.Errorf("install %+v", in)
			}
			if h.Status.Disks == nil || !h.Status.Disks.Gate {
				t.Errorf("status.disks %+v", h.Status.Disks)
			}
			d.expectSecret("")
			d.expectNowhere()

			// a person restarts the server in vain, then installs again, with the
			// decision of before
			d.srv.Configure(func(o *installtest.Options) { o.Talos.Answer = installtest.TalosConfirmed })
			d.clock.Add(time.Minute)
			kept := d.s.hostDisks(t, d.key)
			if kept.Spec.Decision == nil {
				t.Fatal("the decision is gone")
			}
			d.installs(kept.Spec.Decision)
			if h = d.run(""); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
				t.Errorf("the next install ended %s: %s", h.Status.LastOperation.State, h.Status.LastOperation.Message)
			}
			d.expectSecret("")
		})
	}
}

// TestInstallTalosComesLate: a control plane that answers after some minutes, as
// once somebody opened its port, is found by the next look of verify.
func TestInstallTalosComesLate(t *testing.T) {
	s := needSuite(t)
	d := s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosSilent)
	req := d.installs(d.erases())
	d.run(v1alpha1.StepVerify)
	for range 5 {
		d.clock.Add(d.once().RequeueAfter)
	}
	if got := d.op().Progress; got != d.waitsForTalos() {
		t.Errorf("progress %q", got)
	}
	d.srv.Configure(func(o *installtest.Options) { o.Talos.Answer = installtest.TalosConfirmed })
	d.expectTalos(d.run(""), req, "")
	d.expectNowhere()
}

// TestInstallTalosLooks: how long a look of verify asks for Talos. The first one
// takes as long as for every other system, as the rescue system may still answer
// right after the reboot. The later ones take a few seconds: many silent workers
// would hold meshi's workers otherwise, for a quarter of an hour. And the message
// names the whole wait, not the last look.
func TestInstallTalosLooks(t *testing.T) {
	s := needSuite(t)
	short := installWaits
	t.Cleanup(func() { installWaits = short })
	// asked is for how long the next look asks who answers on port 50000; it finds
	// the cluster's Talos there.
	asked := func(d *talosHost) (longest time.Duration) {
		dial := d.r.Options.Dial
		d.r.Options.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if strings.HasSuffix(addr, ":50000") {
				if end, ok := ctx.Deadline(); ok {
					longest = max(longest, time.Until(end))
				}
				d.srv.Configure(func(o *installtest.Options) { o.Talos.Answer = installtest.TalosConfirmed })
			}
			return dial(ctx, network, addr)
		}
		installWaits = hostWaits
		defer func() { installWaits = short }()
		d.once()
		if op := d.op(); op.Step == v1alpha1.StepVerify {
			t.Errorf("Talos was not seen: %s", op.Progress)
		}
		return longest
	}
	// (one try of ump's takes 15 seconds at most)
	d := s.talosHost(t, rescueSetup{typ: robotType}, "worker", installtest.TalosSilent)
	d.installs(d.erases())
	d.run(v1alpha1.StepVerify)
	if got := asked(d); got <= talosTry {
		t.Errorf("the first look asks for %s", got)
	}

	d = s.talosHost(t, rescueSetup{typ: robotType}, "worker", installtest.TalosSilent)
	d.installs(d.erases())
	d.run(v1alpha1.StepVerify)
	d.once()
	d.clock.Add(hostWaits.System + installLook)
	if got := asked(d); got <= 0 || got > talosTry {
		t.Errorf("a later look asks for %s", got)
	}

	d = s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosSilent)
	d.installs(d.erases())
	d.run(v1alpha1.StepVerify)
	d.once()
	d.clock.Add(waitWindow)
	installWaits = hostWaits
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, " within 15 minutes: ") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
}

// TestInstallTalosOldSystem: the server starts what it ran before, from another
// disk: as with any other system, nothing is lost.
func TestInstallTalosOldSystem(t *testing.T) {
	s := needSuite(t)
	d := s.talosHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.OldSystemStarts = true }}, "controlplane", installtest.TalosConfirmed)
	d.installs(d.erases())
	h := d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || op.Message != "The new system is installed, but node-1 started the old one. Nothing is lost; cleanup: done" {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	d.expectSecret("")
	d.expectNowhere()
}

// failingReader fails the reads that fail names.
type failingReader struct {
	client.Reader
	fail func(obj client.Object, key client.ObjectKey) error
}

func (r failingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.fail(obj, key); err != nil {
		return err
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

// secretFails has the next n reads of the machine configuration fail.
func (d *talosHost) secretFails(n int) {
	name, left := d.secretName(), n
	d.r.APIReader = failingReader{Reader: d.s.c, fail: func(obj client.Object, key client.ObjectKey) error {
		if _, ok := obj.(*corev1.Secret); !ok || key.Name != name || left == 0 {
			return nil
		}
		left--
		return errors.New("the store is away")
	}}
}

// TestInstallTalosCheck: what check says of an install that cannot work, before
// anything is changed: the file is not there, or cannot be read; ump refuses it,
// its host name or, on Robot, its network; and the storage has no Talos for the
// machine, or an old installer.
func TestInstallTalosCheck(t *testing.T) {
	s := needSuite(t)
	const gone = "the machine configuration of this install is not there: ask for the install again, with the file"
	network := "    network:\n        interfaces:\n            - interface: eth0\n              dhcp: true"
	for _, tc := range []struct {
		name string
		typ  v1alpha1.ProviderType
		// ask asks for the install; nil asks as the API does.
		ask func(*talosHost, *v1alpha1.DiskDecision)
		// change changes the file, storage ump's storage.
		change  func(*talosHost)
		storage func(*osprofiletest.Storage)
		params  []string
		// want is what check says; "" for an install that goes through.
		want string
	}{
		{name: "no file", ask: func(d *talosHost, dec *v1alpha1.DiskDecision) { d.asks(dec) }, want: gone},
		{name: "the file of another request", ask: func(d *talosHost, dec *v1alpha1.DiskDecision) {
			d.installs(dec)
			d.asks(dec)
		}, want: gone},
		{name: "a file made by hand", ask: func(d *talosHost, dec *v1alpha1.DiskDecision) {
			req := d.asks(dec)
			d.s.secret(d.t, d.key.Namespace, d.secretName(), map[string]string{v1alpha1.InstallSecretConfig: d.config, v1alpha1.InstallSecretOperation: req.ID})
		}},
		{name: "no YAML", change: func(d *talosHost) { d.config = "machine: [\n# " + installtest.PlantedToken }, want: "the machine configuration is not valid YAML near line 2 (the text is not shown: it may hold a secret)"},
		{name: "another host name", change: func(d *talosHost) { d.addConfig("    network:\n        hostname: db-02") },
			want: "machine.network.hostname (line 10) names the host itself, and not web-01: leave the name out on one side"},
		{name: "a network without the address", change: func(d *talosHost) { d.addConfig(network) }, want: "(networkFromConfig)"},
		{name: "a network that is right", change: func(d *talosHost) { d.addConfig(network) }, params: []string{v1alpha1.ParamNetworkFromConfig, "true"}},
		{name: "a network on Hetzner Cloud", typ: cloudType, change: func(d *talosHost) { d.addConfig(network) }},
		{name: "no Talos in the storage", storage: func(st *osprofiletest.Storage) {
			for _, arch := range []string{"amd64", "arm64"} { // (nobody has read the server's own)
				st.Remove("/os/talos-1.15/" + arch + "/manifest.json")
			}
		},
			want: "the storage has no Talos 1.15 for amd64: "},
		{name: "an old installer", storage: func(st *osprofiletest.Storage) {
			st.Set("/install/capabilities.json", `{"format": 1, "features": ["exact-disks", "writing-begins", "checked", "keep-plan"]}`)
		}, want: "the installer in ump's storage is too old for this: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.typ == "" {
				tc.typ = robotType
			}
			d := s.talosHost(t, rescueSetup{typ: tc.typ}, "controlplane", installtest.TalosConfirmed)
			if tc.storage != nil {
				d.storage(tc.storage)
			}
			decision := d.erases()
			before := d.srv.Disks()
			if tc.change != nil {
				tc.change(d)
			}
			if tc.ask != nil {
				tc.ask(d, decision)
			} else {
				d.installs(decision, tc.params...)
			}
			began := d.clock.Now()
			h, lines := d.follow(nil)
			op := h.Status.LastOperation
			if tc.want == "" {
				if op.State != v1alpha1.OperationSucceeded {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if made := tc.name == "a file made by hand"; made != (d.secret() != nil) {
					t.Errorf("the Secret afterwards: %v", d.secret() != nil)
				}
				return
			}
			if !failedInCheck(op) || !strings.Contains(op.Message, tc.want) || strings.Contains(op.Message, "install: ") || strings.Contains(op.Message, "not covered") {
				t.Errorf("ended %s: %s\nwant: %s", op.State, op.Message, tc.want)
			}
			if strings.HasPrefix(op.Message, "check of install failed: the installer in ump's storage") != (tc.name == "an old installer") {
				t.Errorf("a newer installer is no help: %s", op.Message)
			}
			if waited := d.clock.Now().Sub(began); tc.want == gone != (waited >= configWait) || waited > configWait+configLook {
				t.Errorf("it waited %s", waited)
			}
			if got := lines[v1alpha1.StepCheck]; tc.want == gone && !slices.Contains(got, "waiting for the machine configuration of this install") {
				t.Errorf("check said %q", got)
			}
			d.expectOld(false, before)
			d.expectNotHeld(h)
			if len(d.srv.Effects()) > 0 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			d.expectSecret("")
			d.expectNowhere()
		})
	}
}

// TestInstallTalosFileComesLate: the file is stored after check looked for it,
// as with an API that is slower than the host controller; what check waited
// is not counted as verify's wait.
func TestInstallTalosFileComesLate(t *testing.T) {
	s := needSuite(t)
	d := s.talosHost(t, rescueSetup{typ: robotType}, "worker", installtest.TalosSilent)
	req := d.asks(d.erases())
	d.run(v1alpha1.StepCheck)
	for range 5 {
		if after := d.once().RequeueAfter; after != configLook {
			t.Errorf("check looks again after %s", after)
		}
		d.clock.Add(configLook)
	}
	d.stores(req.ID)
	d.run(v1alpha1.StepVerify)
	began := d.clock.Now()
	d.expectTalos(d.run(""), req, aWorker)
	if waited := d.clock.Now().Sub(began); waited < waitWindow {
		t.Errorf("verify waited %s", waited)
	}
}

// TestInstallTalosUnread: the store does not say what the machine
// configuration is: check looks three times, and a later step for as long as the
// operation may run.
func TestInstallTalosUnread(t *testing.T) {
	s := needSuite(t)
	const waits = "the machine configuration cannot be read now; meshi looks again in 1m0s"
	t.Run("in check, for good", func(t *testing.T) {
		t.Parallel()
		d := s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosConfirmed)
		d.installs(d.erases())
		d.run(v1alpha1.StepCheck)
		d.secretFails(storageTries)
		h, lines := d.follow(nil)
		want := "check of install failed: the machine configuration could not be read 3 times: "
		if op := h.Status.LastOperation; !failedInCheck(op) || !strings.HasPrefix(op.Message, want) || !strings.Contains(op.Message, "the store is away") {
			t.Errorf("ended %s: %s", op.State, op.Message)
		}
		if got := lines[v1alpha1.StepCheck]; !slices.Contains(got, waits) {
			t.Errorf("check said %q", got)
		}
	})
	t.Run("in check, twice", func(t *testing.T) {
		t.Parallel()
		d := s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosConfirmed)
		req := d.installs(d.erases())
		d.run(v1alpha1.StepCheck)
		d.secretFails(storageTries - 1)
		d.expectTalos(d.run(""), req, "")
	})
	for _, step := range []string{v1alpha1.StepLook, v1alpha1.StepLoadImage, v1alpha1.StepTakeDecision, v1alpha1.StepRunInstaller} {
		t.Run("at "+step, func(t *testing.T) {
			t.Parallel()
			d := s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosConfirmed)
			req := d.installs(d.erases())
			d.run(step)
			d.secretFails(storageTries + 2)
			for range storageTries + 2 {
				if after := d.once().RequeueAfter; after != storageLook {
					t.Errorf("%s looks again after %s", step, after)
				}
				if op := d.op(); op.Step != step || op.Progress != waits {
					t.Errorf("at %s: %q", op.Step, op.Progress)
				}
				d.clock.Add(storageLook)
			}
			d.expectTalos(d.run(""), req, "")
			d.expectNowhere()
		})
	}
}

// TestInstallTalosFileGoes: the file is deleted, or belongs to another request,
// after check read it. Before the first write the install ends with nothing
// written, and the message says whether the server was restarted. Once writing may
// have begun it stays in ump's rescue system. After the installer nobody needs the
// file any more.
func TestInstallTalosFileGoes(t *testing.T) {
	s := needSuite(t)
	const (
		gone = "the machine configuration of this install is not there any more"
		back = "node-1 starts its old system again"
	)
	for _, tc := range []struct {
		step string
		// where the server is, as the message says; "" where the install goes
		// through.
		end string
		off bool
	}{
		{step: v1alpha1.StepLook, end: "node-1 was not restarted"},
		{step: v1alpha1.StepEnterProviderRescue, end: "node-1 was not restarted"},
		{step: v1alpha1.StepLoadImage, end: back},
		{step: v1alpha1.StepWaitImage, end: back},
		{step: v1alpha1.StepCheckDisks, end: "node-1 is switched off again", off: true},
		{step: v1alpha1.StepTakeDecision, end: back},
		{step: v1alpha1.StepRunInstaller, end: back},
		{step: v1alpha1.StepBootFromDisks},
		{step: v1alpha1.StepReboot},
		{step: v1alpha1.StepVerify},
	} {
		for _, how := range []string{"deleted", "another request's"} {
			t.Run(tc.step+", "+how, func(t *testing.T) {
				t.Parallel()
				d := s.talosHost(t, rescueSetup{typ: robotType, off: tc.off}, "controlplane", installtest.TalosConfirmed)
				decision := d.erases()
				before := d.srv.Disks()
				req := d.installs(decision)
				d.run(tc.step)
				d.s.deleteSecret(t, d.key.Namespace, d.secretName())
				if how != "deleted" {
					d.s.secret(t, d.key.Namespace, d.secretName(), map[string]string{v1alpha1.InstallSecretConfig: d.config, v1alpha1.InstallSecretOperation: "another"})
				}
				h := d.run("")
				op := h.Status.LastOperation
				if tc.end == "" {
					if op.State != v1alpha1.OperationSucceeded || op.ID != req.ID {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					return
				}
				want := tc.step + " of install failed: " + gone + ": ask for the install again, with the file; nothing was written: " + tc.end + "; cleanup: done"
				if op.State != v1alpha1.OperationFailed || op.Message != want {
					t.Errorf("ended %s: %s\nwant: %s", op.State, op.Message, want)
				}
				d.expectOld(tc.off, before)
				d.expectNotHeld(h)
				if h.Status.Disks != nil && h.Status.Disks.Gate {
					t.Error("the host waits for a decision about disks that nobody wrote to")
				}
			})
		}
	}
	t.Run("while the installer runs", func(t *testing.T) {
		t.Parallel()
		d := s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosConfirmed)
		req := d.installs(d.erases())
		d.stopEffect = "install 1"
		d.until(v1alpha1.StepRunInstaller, func(*v1alpha1.MeshiHost) bool { return d.stopped })
		d.s.deleteSecret(t, d.key.Namespace, d.secretName())
		h := d.run("")
		want := "Writing had begun: " + gone + ". The old system is gone. It waits in the rescue system; cleanup: done; the disks may be half-written: install again, or release"
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || op.Message != want {
			t.Errorf("ended %s: %s\nwant: %s", op.State, op.Message, want)
		}
		d.expectServer(installtest.SystemImage)
		d.expectHeldFor(h, req)
		if !v1alpha1.HalfWritten(h) || h.Status.Disks == nil || !h.Status.Disks.Gate {
			t.Errorf("half-written %v, status.disks %+v", v1alpha1.HalfWritten(h), h.Status.Disks)
		}
	})
	// a server that waited in the provider's rescue system, or that an earlier
	// install left in ump's: which of the two it is in depends on how far this one
	// came
	const (
		stays = "node-1 was not restarted"
		inUmp = "node-1 stays in ump's rescue system"
	)
	for _, tc := range []struct {
		step, end string
		earlier   bool
	}{
		{step: v1alpha1.StepLook, end: stays},
		{step: v1alpha1.StepLoadImage, end: stays},
		{step: v1alpha1.StepWaitImage, end: inUmp},
		{step: v1alpha1.StepRunInstaller, end: inUmp},
		{step: v1alpha1.StepLook, end: inUmp, earlier: true},
		{step: v1alpha1.StepLoadImage, end: "node-1 stays in the provider's rescue system", earlier: true},
		{step: v1alpha1.StepWaitImage, end: inUmp, earlier: true},
	} {
		where := "on a server that waits, at "
		if tc.earlier {
			where = "after an install that failed while it wrote, at "
		}
		t.Run(where+tc.step, func(t *testing.T) {
			t.Parallel()
			var d *talosHost
			var decision *v1alpha1.DiskDecision
			if tc.earlier {
				d = s.talosHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.Install = installtest.Fail }}, "controlplane", installtest.TalosConfirmed)
				decision = d.erases()
				d.installs(decision)
				d.run("")
				d.clock.Add(time.Minute)
			} else {
				var w *rescueHost
				w, decision = s.waitingInstallHost(t, robotType, umpdisks.Wish{Way: umpdisks.WayErase}, nil)
				d = w.takesTalos(talosCluster(t, "controlplane", installtest.TalosConfirmed))
			}
			d.installs(decision)
			d.run(tc.step)
			d.awaitBoot()
			at := d.srv.System()
			d.s.deleteSecret(t, d.key.Namespace, d.secretName())
			h := d.run("")
			want := tc.step + " of install failed: " + gone + ": ask for the install again, with the file; nothing was written: " + tc.end + "; cleanup: done"
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, want) {
				t.Errorf("ended %s: %s\nwant: %s", op.State, op.Message, want)
			}
			if is := map[bool]string{true: installtest.SystemImage, false: installtest.SystemRescue}[tc.end == inUmp]; at != is {
				t.Errorf("the server was in %s, want %s", at, is)
			}
			d.expectServer(at)
		})
	}
}

// TestInstallTalosOtherFile: the Secret has the request's ID and another file
// than the one that check read. ump refuses it, and the message does not send the
// person to the rescue image.
func TestInstallTalosOtherFile(t *testing.T) {
	s := needSuite(t)
	for _, step := range []string{v1alpha1.StepWaitImage, v1alpha1.StepRunInstaller} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			d := s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosConfirmed)
			decision := d.erases()
			before := d.srv.Disks()
			req := d.installs(decision)
			d.run(step)
			d.s.deleteSecret(t, d.key.Namespace, d.secretName())
			d.s.secret(t, d.key.Namespace, d.secretName(), map[string]string{
				v1alpha1.InstallSecretConfig: strings.Replace(d.config, "clusterName: example", "clusterName: another", 1), v1alpha1.InstallSecretOperation: req.ID,
			})
			h := d.run("")
			want := step + " of install failed: the checkpoint does not fit: it was started with another machine configuration; cleanup: done"
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || op.Message != want {
				t.Errorf("ended %s: %s\nwant: %s", op.State, op.Message, want)
			}
			d.expectOld(false, before)
			d.expectNowhere()
		})
	}
}

// TestInstallTalosWaiting: on a server that waits in the rescue system: Talos
// goes on from there, without another restart by the provider.
func TestInstallTalosWaiting(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			w, decision := s.waitingInstallHost(t, typ, umpdisks.Wish{Way: umpdisks.WayErase}, nil)
			talos, config := talosCluster(t, "controlplane", installtest.TalosConfirmed)
			d := w.takesTalos(talos, config)
			d.srv.Configure(func(o *installtest.Options) { o.Talos = talos })
			before := d.srv.Effects()
			req := d.installs(decision)
			h := d.run("")
			d.expectTalos(h, req, "")
			if got := d.srv.Effects()[len(before):]; !slices.Equal(got, fromThere) {
				t.Errorf("the server saw %q", got)
			}
			if w := h.Status.Waiting; w.State != v1alpha1.WaitingNotThere || w.Message != "admin installed "+talosProfile+" on it" {
				t.Errorf("the host says %+v", w)
			}
			d.expectNowhere()
		})
	}
}

// TestInstallTalosDisks: Talos goes on one disk: the first of empty ones that
// nobody decided about, or the one that a person chose, and the others stay.
func TestInstallTalosDisks(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		uses map[string]string
		want string
	}{
		{name: "empty disks", want: "/dev/nvme0n1"},
		{name: "the second disk", uses: map[string]string{"nvme0n1": umpdisks.UseLeave, "sda": umpdisks.UseSystem}, want: "/dev/sda"},
		{name: "two disks", uses: map[string]string{"nvme0n1": umpdisks.UseSystem, "sda": umpdisks.UseSystem}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.talosHost(t, rescueSetup{typ: robotType}, "controlplane", installtest.TalosConfirmed)
			var decision *v1alpha1.DiskDecision
			if tc.uses == nil {
				if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
					t.Fatal(err)
				}
				d.keepSurvey()
			} else {
				survey := d.keepSurvey()
				w := umpdisks.Wish{Way: umpdisks.WayDisks}
				for _, disk := range survey.Disks {
					w.Disks = append(w.Disks, umpdisks.DiskWish{Key: disk.Key, Use: tc.uses[disk.Name]})
				}
				decision = d.decideInstall(w)
			}
			req := d.installs(decision)
			h := d.run("")
			if tc.want == "" {
				if op := h.Status.LastOperation; !failedInCheck(op) || !strings.Contains(op.Message, "Talos takes one disk: ") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				return
			}
			d.expectTalos(h, req, "")
			var spec struct {
				Disks []string `json:"disks"`
			}
			if err := json.Unmarshal(d.srv.Spec(), &spec); err != nil || !slices.Equal(spec.Disks, []string{tc.want}) {
				t.Errorf("the installer got the disks %q (%v)", spec.Disks, err)
			}
		})
	}
}

// TestInstallOverTalos: another system over Talos, after a look in the rescue
// system: it has SSH again.
func TestInstallOverTalos(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.talosHost(t, rescueSetup{typ: typ}, "controlplane", installtest.TalosConfirmed)
			d.expectTalos(d.runs(d.installs(d.erases())), v1alpha1.OperationRequest{ID: d.op().ID}, "")
			d.clock.Add(time.Hour)

			d.action = v1alpha1.ActionAcquireRescue
			d.ask(v1alpha1.ActionAcquireRescue, nil)
			h := d.run("")
			if h.Status.Disks == nil || h.Status.Disks.Word == v1alpha1.DisksNotLooked || !h.Status.Disks.Gate {
				t.Errorf("after a look in the rescue system: %s; status.disks %+v", h.Status.LastOperation.Message, h.Status.Disks)
			}

			d.clock.Add(time.Hour)
			d.action = v1alpha1.ActionInstall
			d.install(d.erases())
			h = d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || v1alpha1.RunsWithoutSSH(h) || !v1alpha1.RunsInstalledSystem(h) {
				t.Errorf("ended %s: %s; installs %+v", op.State, op.Message, h.Status.Installs)
			}
			if h.Status.Disks == nil || h.Status.Disks.Word == v1alpha1.DisksNotLooked {
				t.Errorf("status.disks %+v", h.Status.Disks)
			}
			d.expectNowhere()
		})
	}
}

// runs has a requested operation go to its end.
func (d *talosHost) runs(v1alpha1.OperationRequest) *v1alpha1.MeshiHost { return d.run("") }

// leavesFile has the rescue system fail to take the machine configuration out
// of its memory, while on is set.
func (d *talosHost) leavesFile(on *atomic.Bool) {
	d.srv.Configure(func(o *installtest.Options) {
		exec := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if on.Load() && strings.HasPrefix(c.Line, "umount -R -l /run/ump-talos") {
				return 1, true
			}
			return exec(c)
		}
	})
}

// TestInstallTalosFails: the installer refuses, or fails while it writes, and
// the rescue system lets the machine configuration be taken out of its memory or
// not: that stays at the end of the message, whose words are those of any other
// system otherwise. The next install with the decision goes through.
func TestInstallTalosFails(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name   string
		ends   installtest.Outcome
		wrote  bool
		before string
		note   string
	}{
		{name: "refuses", ends: installtest.Refuse,
			before: "; nothing was written: node-1 starts its old system again", note: "; cleanup: done"},
		{name: "fails while it writes", ends: installtest.Fail, wrote: true,
			before: ". The old system is gone. It waits in the rescue system", note: "; cleanup: done; the disks may be half-written: install again, or release"},
	} {
		for _, left := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: ", and the file may be left"}[left], func(t *testing.T) {
				t.Parallel()
				d := s.talosHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.Install = tc.ends }}, "controlplane", installtest.TalosConfirmed)
				var stays atomic.Bool
				stays.Store(left)
				d.leavesFile(&stays)
				decision := d.erases()
				before := d.srv.Disks()
				req := d.installs(decision)
				h := d.run("")
				op := h.Status.LastOperation
				end := tc.before + tc.note
				if left {
					end = tc.before + "; the machine configuration may still be in the memory of the rescue system of " + ispclient.Machine(h).Name + ": restart it" + tc.note
				}
				if op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, end) || strings.Contains(op.Message, "stays in UMP's") || strings.HasPrefix(op.Message, "Writing had begun: ") != tc.wrote {
					t.Errorf("ended %s: %s\nwant at its end: %s", op.State, op.Message, end)
				}
				if tc.wrote {
					d.expectServer(installtest.SystemImage)
					d.expectHeldFor(h, req)
				} else {
					d.expectOldSystem(before)
					d.expectNotHeld(h)
				}
				d.expectSecret("")
				if !left {
					d.expectNowhere()
				}

				stays.Store(false)
				d.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
				d.clock.Add(time.Minute)
				d.installs(decision)
				if h = d.run(""); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
					t.Errorf("the next install ended %s: %s", h.Status.LastOperation.State, h.Status.LastOperation.Message)
				}
				d.expectNowhere()
			})
		}
	}
}

// expectOldSystem is expectOld where the installer ran.
func (d *talosHost) expectOldSystem(before *umpdisks.Survey) {
	d.t.Helper()
	d.expectServer(installtest.SystemRunning)
	if diffs := hostdisks.Differences(installDecisionFor(d.t, before).Check(d.srv.Disks(), nil)); len(diffs) > 0 {
		d.t.Errorf("the disks changed: %q", diffs)
	}
}

// TestInstallTalosCancelled: somebody withdraws the request while check waits
// for the file, while the installer runs, and once it is done. The file goes with
// the operation, and the message says where the server is.
func TestInstallTalosCancelled(t *testing.T) {
	s := needSuite(t)
	const unseen = "the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release"
	for _, tc := range []struct {
		step, end, server string
		// late: the file is not there yet.
		late bool
	}{
		{step: v1alpha1.StepCheck, late: true, end: "cleanup: done", server: installtest.SystemRunning},
		{step: v1alpha1.StepRunInstaller, end: "the disks may be half-written: install again, or release", server: installtest.SystemImage},
		{step: v1alpha1.StepBootFromDisks, end: unseen + "; the server stays in the rescue system: a reset starts the new system", server: installtest.SystemImage},
		{step: v1alpha1.StepVerify, end: unseen, server: installtest.SystemInstalled},
	} {
		t.Run(tc.step, func(t *testing.T) {
			t.Parallel()
			d := s.talosHost(t, rescueSetup{typ: robotType}, "worker", installtest.TalosSilent)
			decision := d.erases()
			if tc.late {
				d.asks(decision)
			} else {
				d.installs(decision)
			}
			if tc.step == v1alpha1.StepRunInstaller {
				d.stopEffect = "install 1"
				d.until(tc.step, func(*v1alpha1.MeshiHost) bool { return d.stopped })
			} else {
				d.run(tc.step)
				d.once()
			}
			d.withdraw()
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !cancelled(op) || !strings.HasSuffix(op.Message, "; "+tc.end) {
				t.Errorf("ended %s: %s\nwant at its end: %s", op.State, op.Message, tc.end)
			}
			d.expectServer(tc.server)
			d.expectSecret("")
		})
	}
}

// TestInstallTalosSecretGoes: the file goes as the operation ends, also where
// another request waits by then, which runs before the host is synced again; and
// that one's own file stays.
func TestInstallTalosSecretGoes(t *testing.T) {
	s := needSuite(t)
	for _, name := range []string{"another request", "another install"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.talosHost(t, rescueSetup{typ: robotType}, "worker", installtest.TalosSilent)
			decision := d.erases()
			first := d.installs(decision)
			d.run(v1alpha1.StepLook)
			d.expectSecret(first.ID)
			// it takes the place of the first, which is cancelled by that
			want := ""
			if name == "another install" {
				next := d.asks(decision)
				want = next.ID
				d.stores(next.ID)
			} else {
				d.ask(v1alpha1.ActionRefresh, nil)
			}
			h := d.until("", func(*v1alpha1.MeshiHost) bool { return false })
			if op := h.Status.LastOperation; op.ID != first.ID || op.State != v1alpha1.OperationFailed {
				t.Fatalf("%s %s: %s", op.Action, op.State, op.Message)
			}
			if h.Annotations[v1alpha1.AnnotationOperation] == "" {
				t.Error("the other request is gone")
			}
			d.expectSecret(want)
		})
	}

	t.Run("withdrawn before it ran", func(t *testing.T) {
		t.Parallel()
		d := s.talosHost(t, rescueSetup{typ: robotType}, "worker", installtest.TalosSilent)
		req := d.installs(d.erases())
		d.expectSecret(req.ID)
		d.withdraw()
		d.once()
		d.expectSecret("")
	})

	t.Run("a meshi that stopped as the operation ended", func(t *testing.T) {
		t.Parallel()
		d := s.talosHost(t, rescueSetup{typ: robotType}, "worker", installtest.TalosConfirmed)
		d.installs(d.erases())
		h := d.run("")
		if h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
			t.Fatal(h.Status.LastOperation.Message)
		}
		// the file is there still: the next sync of the host takes it
		d.leftFor(h.Status.LastOperation.ID)
		d.once()
		d.expectSecret("")
	})
}

// leftFor puts the Secret back that was stored for an operation.
func (d *talosHost) leftFor(id string) {
	d.t.Helper()
	h := d.host()
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: d.key.Namespace, Name: d.secretName(),
			Labels: map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelHost: v1alpha1.LabelValue(d.key.Name)},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: h.Name, UID: h.UID,
			}},
		},
		StringData: map[string]string{v1alpha1.InstallSecretConfig: d.config, v1alpha1.InstallSecretOperation: id},
	}
	if err := d.s.c.Create(context.Background(), sec); err != nil {
		d.t.Fatal(err)
	}
}

// TestInstallTalosRestarts: meshi stops right after each of its writes, of the
// operation's record and of the host's MeshiHostDisks, and after every side
// effect; a new one reads the file again and goes on. The installer runs once.
func TestInstallTalosRestarts(t *testing.T) {
	s := needSuite(t)
	starts := func(t *testing.T, machine string) (*talosHost, v1alpha1.OperationRequest) {
		answer := installtest.TalosConfirmed
		if machine == "worker" {
			answer = installtest.TalosSilent
		}
		d := s.talosHost(t, rescueSetup{typ: robotType}, machine, answer)
		return d, d.installs(d.erases())
	}
	for _, machine := range []string{"controlplane", "worker"} {
		said := map[string]string{"worker": aWorker}[machine]
		first, req := starts(t, machine)
		first.expectTalos(first.run(""), req, said)
		effects := first.srv.Effects()
		if first.writes < 10 || first.diskWrites < 3 {
			t.Fatalf("%d writes, %d of the disks: nothing to stop at", first.writes, first.diskWrites)
		}
		check := func(t *testing.T, d *talosHost, req v1alpha1.OperationRequest) {
			t.Helper()
			h := d.run("")
			d.once() // (a meshi that starts looks at every host)
			op := h.Status.LastOperation
			if op.State != v1alpha1.OperationSucceeded {
				// an arm or a reset that was recorded may have gone out: meshi does
				// not send it again
				if !strings.Contains(op.Message, "look at the server") && !strings.Contains(op.Message, startedOwn+" again, not into the rescue system, or the reset did not restart it") {
					t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
				}
				if d.srv.Count("arm") > 1 || d.srv.Count("install") > 1 {
					t.Errorf("the server saw %q", d.srv.Effects())
				}
				d.expectSecret("")
				return
			}
			d.expectTalos(h, req, said)
			if got := d.srv.Effects(); !slices.Equal(got, effects) {
				t.Errorf("the server saw %q, want %q", got, effects)
			}
			d.expectNowhere()
		}
		last := map[string]bool{v1alpha1.StepVerify: true, v1alpha1.StepLookAfter: true}
		for n := 1; n <= first.writes; n++ {
			if machine == "worker" && !last[first.writeSteps[n-1]] {
				continue // (as the control plane's)
			}
			if waits := n < first.writes && n > 1 && first.writeSteps[n-2] == v1alpha1.StepVerify && first.writeSteps[n] == v1alpha1.StepVerify; waits {
				continue // (one look of verify is as the next)
			}
			t.Run(fmt.Sprintf("%s, after write %d", machine, n), func(t *testing.T) {
				t.Parallel()
				d, req := starts(t, machine)
				d.stopWrite = n
				check(t, d, req)
			})
		}
		for n := 1; n <= first.diskWrites; n++ {
			t.Run(fmt.Sprintf("%s, after disk write %d", machine, n), func(t *testing.T) {
				t.Parallel()
				d, req := starts(t, machine)
				d.stopDiskWrite = n
				check(t, d, req)
				if !d.stopped {
					t.Error("meshi did not stop")
				}
			})
		}
		if machine == "worker" {
			continue
		}
		counts := map[string]int{}
		for _, e := range effects {
			counts[e]++
			stop := fmt.Sprintf("%s %d", e, counts[e])
			t.Run("at "+stop, func(t *testing.T) {
				t.Parallel()
				d, req := starts(t, machine)
				d.stopEffect = stop
				check(t, d, req)
				if !d.stopped {
					t.Error("meshi did not stop")
				}
			})
		}
	}

	t.Run("the installer is done, its record unread, and the file gone", func(t *testing.T) {
		t.Parallel()
		d, req := starts(t, "controlplane")
		var dropped atomic.Bool
		d.srv.Configure(func(o *installtest.Options) {
			exec := o.Exec
			o.Exec = func(c *installtest.Command) (int, bool) {
				if strings.HasPrefix(c.Line, "d=") && strings.Contains(c.Line, "/ssh_host_*_key.pub") && dropped.CompareAndSwap(false, true) {
					return -1, true // the connection breaks as the record is read
				}
				return exec(c)
			}
		})
		d.stopRecord = func(rec *rescueAcquisition) bool {
			return rec.Rescue != nil && rec.Rescue.Run != nil && rec.Rescue.Run.RecordUnread
		}
		d.until(v1alpha1.StepRunInstaller, func(*v1alpha1.MeshiHost) bool { return d.stopped })
		rec, err := readInstallRecord(d.op().Checkpoint)
		if err != nil || !rec.recordUnread() {
			t.Fatalf("the record: %+v, %v", rec, err)
		}
		d.s.deleteSecret(t, d.key.Namespace, d.secretName())
		d.expectTalos(d.run(""), req, "")
		d.expectNowhere()
	})
}

// TestTalosWords: how the messages word ump's errors, with the word on a file
// that may be left and without it.
func TestTalosWords(t *testing.T) {
	const left = "the machine configuration may still be in the memory of the rescue system of ax41-05: restart it"
	host := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Name: "ax41-05"}}
	run := func(step install.Step, started bool, warnings ...string) *installRun {
		cp := &install.Checkpoint{Step: step, Started: started, Address: "203.0.113.10", Talos: &install.TalosCheckpoint{Machine: "controlplane"}}
		return &installRun{
			s:   &stepRun{r: &HostReconciler{Options: Options{RescueVersion: "2026.12.01"}}, host: host, account: &v1alpha1.MeshiAccount{}},
			rec: &installRecord{rescueRecord: rescueRecord{Rescue: cp}, Warnings: warnings},
		}
	}
	with := func(kind error, text string) error { return &loginError{err: kind, msg: text} }
	for _, tc := range []struct {
		name string
		run  *installRun
		step string
		err  error
		want string
	}{
		{"refused", run(install.StepRunInstaller, false), v1alpha1.StepRunInstaller,
			with(install.ErrRefused, "the installer on ax41-05 refused (exit status 2): install.sh: no such disk"+umpStays),
			"the installer on ax41-05 refused (exit status 2): install.sh: no such disk; nothing was written: ax41-05 starts its old system again"},
		{"failed", run(install.StepRunInstaller, true), v1alpha1.StepRunInstaller,
			with(install.ErrFailed, "the installation on ax41-05 failed (exit status 1): install.sh: writing the image failed; the disks may be half-written"+umpStays),
			"Writing had begun: install.sh: writing the image failed. The old system is gone. It waits in the rescue system"},
		{"not fetched", run(install.StepRunInstaller, false, "a firewall"), v1alpha1.StepRunInstaller,
			with(install.ErrFetch, "203.0.113.10 could not fetch the installer"),
			"203.0.113.10 could not fetch the installer; the provider said before: a firewall"},
		{"an old image", run(install.StepRunInstaller, false), v1alpha1.StepRunInstaller,
			with(install.ErrNotCovered, "it has no runner"), "it has no runner; meshi loads the rescue image of --ump-rescue-version (2026.12.01)"},
		{"another file", run(install.StepRunInstaller, false), v1alpha1.StepRunInstaller,
			with(install.ErrCheckpoint, "it was started with another machine configuration"), "it was started with another machine configuration"},
		{"another file for the image", run(install.StepWaitImage, false), v1alpha1.StepWaitImage,
			with(install.ErrCheckpoint, "it was started with another machine configuration"), "it was started with another machine configuration"},
		{"no file", run(install.StepWaitImage, false), v1alpha1.StepWaitImage,
			with(install.ErrNeedsMachineConfig, "it needs one"), "it needs one"},
		{"another network", run(install.StepRunInstaller, false), v1alpha1.StepRunInstaller,
			with(errors.Join(install.ErrNotCovered, install.ErrMachineConfigNetwork), "its network"), "its network"},
		{"the reboot did not take", run(install.StepReboot, false), v1alpha1.StepVerify,
			with(install.ErrWaited, "Talos does not answer within 30s: the reboot did not take"), "Talos does not answer within 30s: the reboot did not take"},
	} {
		for tail, want := range map[string]string{
			"": tc.want, "; " + left: tc.want + "; " + left, "; unless this is called again, " + left: tc.want + "; " + left,
		} {
			err := with(tc.err, tc.err.Error()+tail)
			got := tc.run.failed(tc.step, err)
			if got.Error() != want {
				t.Errorf("%s, with %q: %s\nwant: %s", tc.name, tail, got, want)
			}
			if !errors.Is(got, errors.Unwrap(tc.err)) {
				t.Errorf("%s, with %q: it is another error", tc.name, tail)
			}
			if text := (*endMessage)(nil); errors.As(got, &text) != (tc.name == "failed") {
				t.Errorf("%s, with %q: %T", tc.name, tail, got)
			}
		}
	}
}

// TestTalosNotes: what a failed install adds about a Talos that was written
// completely, by the step that it ended at and what the cleanup saw there.
func TestTalosNotes(t *testing.T) {
	const unseen = "the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release"
	const there = "; the server stays in the rescue system: a reset starts the new system"
	reset := metav1.Now()
	for _, tc := range []struct {
		name string
		from install.Step
		left string
		want string
	}{
		{"before the start, nobody looked", install.StepBootFromDisks, "", unseen + there},
		{"before the start, seen there", install.StepBootFromDisks, leftRescue, unseen + there},
		{"the reboot did not take", install.StepReboot, leftRescue, unseen + there},
		{"nothing answers", install.StepVerify, leftUnknown, unseen},
		{"another system runs", install.StepVerify, leftOther, unseen},
		{"while the installer wrote", install.StepRunInstaller, "", "the disks may be half-written: install again, or release"},
	} {
		rec := &installRecord{
			rescueRecord: rescueRecord{ResetAt: &reset, Left: tc.left, Rescue: &install.Checkpoint{
				Step: install.StepDone, HostKeys: install.HostKeys{Rescue: "ssh-ed25519 AAAA"}, Talos: &install.TalosCheckpoint{Machine: "worker"},
			}},
			LeftFrom: tc.from, LeftStarted: true,
		}
		if got := rec.endNote(v1alpha1.ActionInstall, nil, ""); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
