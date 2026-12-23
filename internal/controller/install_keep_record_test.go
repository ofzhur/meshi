// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// TestInstallKeepSystems: a system that cannot be put into the partitions
// of another one is refused in check, in ump's words, with nothing done.
func TestInstallKeepSystems(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name, message string
		params        map[string]string
	}{
		{name: "Arch Linux", params: map[string]string{v1alpha1.ParamProfile: "archlinux"}, message: "Arch Linux cannot be put into existing partitions yet"},
		{name: "NixOS", params: map[string]string{v1alpha1.ParamProfile: "web", v1alpha1.ParamProfileSource: v1alpha1.ProfileOwn}, message: "NixOS cannot be put into existing partitions yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType}, nil)
			before := d.srv.Disks()
			d.ownProfile("os: nixos-25.11\ntimezone: UTC\ndisks: lvm-linear\nusers: [ump]\n")
			params := map[string]string{v1alpha1.ParamHostname: "web-01", v1alpha1.ParamDecision: decision.Hash}
			for k, v := range tc.params {
				params[k] = v
			}
			d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionInstall, params)
			h := d.run("")
			op := h.Status.LastOperation
			if !failedInCheck(op) || !strings.Contains(op.Message, tc.message) {
				t.Errorf("ended %s, cleanup %+v: %s", op.State, op.Cleanup, op.Message)
			}
			d.expectEffects()
			d.expectNotHeld(h)
			d.expectDataKept(before)
		})
	}
}

// TestInstallKeepRecord: the cleanup of an install that keeps the data
// follows from its record: a server that was told to shut down is started
// again, one whose system stayed is not, and nothing starts one from a new
// system that may be half-written; one that an earlier install wrote
// completely is started again. The message adds what is to know of the
// server.
func TestInstallKeepRecord(t *testing.T) {
	at := metav1.NewTime(time.Now())
	const (
		later   = shutsDownLater
		unknown = "the server may be shut down: look at it at its provider, and reset it there if nothing runs"
		other   = inAnotherSystem
		again   = newSystemNote
		down    = "; the server may be shut down: switch it off at its provider before you install again"
		lost    = "the new system may be half-written: decide about its disks again, disk by disk, or release"
		waits   = "the server stays in the rescue system: install again, or release the host and reset it"
		boots   = "; the server stays in the rescue system: a reset starts the new system"
		rescue  = "it runs the rescue system: a reset starts it from its disks again"
	)
	leave, back, restore := v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack, v1alpha1.StepRestoreHold
	record := func(cp install.Checkpoint, change func(*installRecord)) installRecord {
		if cp.Rescue == nil {
			cp.Rescue = &install.Rescue{Armed: true}
		}
		rec := installRecord{Way: umpdisks.WayKeep, rescueRecord: rescueRecord{Rescue: &cp}}
		if change != nil {
			change(&rec)
		}
		return rec
	}
	entering := install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseShutdown, Started: true}
	hangs := install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseArm, Rescue: &install.Rescue{Halted: true}}
	// after an install that failed while it wrote, or wrote its system
	// completely; with half the decision is that install's
	halfWritten := func(half bool, change func(*installRecord)) func(*installRecord) {
		return func(r *installRecord) {
			if r.Earlier, r.Half = true, half; change != nil {
				change(r)
			}
		}
	}
	written := func(half bool, change func(*installRecord)) func(*installRecord) {
		return halfWritten(half, func(r *installRecord) {
			if r.Prev = (&writtenSystem{Admin: "ops"}); change != nil {
				change(r)
			}
		})
	}
	shut := func(r *installRecord) { r.ShutAt = &at }
	leftAs := func(left string) func(*installRecord) {
		return func(r *installRecord) { r.ShutAt, r.BackSince, r.Left = &at, &at, left }
	}
	// the server was reset into the rescue system, which answered; and as the
	// look at the cleanup's end found it
	reset := func(left string) func(*installRecord) {
		return func(r *installRecord) {
			r.ShutAt, r.ResetAt, r.Left = &at, &at, left
			r.Rescue.HostKeys.Rescue = "ssh-ed25519 AAAA"
		}
	}
	unanswered := func(r *installRecord) { r.ShutAt, r.ResetAt = &at, &at }
	looking := install.Checkpoint{Step: install.StepCheckDisks}
	writing := install.Checkpoint{Step: install.StepRunInstaller, Started: true}
	for _, tc := range []struct {
		name string
		rec  installRecord
		want []string
		note string
	}{
		{"nothing armed", installRecord{Way: umpdisks.WayKeep}, []string{restore}, ""},
		{"armed", record(install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseArm}, nil), []string{leave, restore}, ""},
		{"told to shut down", record(entering, func(r *installRecord) { r.ShutAt = &at }), []string{leave, back, restore}, unknown},
		{"stayed", record(install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseArm, Rescue: &install.Rescue{}}, nil), []string{leave, restore}, ""},
		{"took the shutdown and stayed", record(hangs, nil), []string{leave, restore}, later},
		{"reset", record(install.Checkpoint{Step: install.StepCheckDisks}, func(r *installRecord) { r.ShutAt, r.ResetAt = &at, &at }), []string{leave, back, restore}, ""},
		{"left while it hangs", record(entering, func(r *installRecord) { r.ShutAt, r.Left = &at, leftHangs }), []string{leave, back, restore}, later},
		{"left unknown", record(entering, func(r *installRecord) { r.ShutAt, r.Left = &at, leftUnknown }), []string{leave, back, restore}, unknown},
		{"left in another system", record(entering, func(r *installRecord) { r.ShutAt, r.Left = &at, leftOther }), []string{leave, back, restore}, other},
		{"started again", record(entering, func(r *installRecord) { r.ShutAt, r.Left = &at, leftRuns }), []string{leave, back, restore}, ""},
		{"stayed, and may have taken it", record(install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseArm}, func(r *installRecord) { r.Told, r.Left = true, leftUnknown }), []string{leave, restore}, unknown},
		{"stayed, and answers", record(hangs, func(r *installRecord) { r.Told, r.Left = true, leftRuns }), []string{leave, restore}, ""},
		{"stayed, and somebody started the rescue system", record(hangs, func(r *installRecord) { r.Told, r.Left = true, leftRescue }), []string{leave, restore}, rescue},
		{"left alone, reset", record(looking, reset(leftOther)), []string{leave, back, restore}, other},
		{"off before, asked to shut down, and its system still runs", record(looking, reset(leftOn)), []string{leave, back, restore}, stillRuns},
		{"off before, asked to shut down, and still on", record(looking, reset(leftOnUnseen)), []string{leave, back, restore}, mayRun},
		{"writing", record(writing, reset("")), []string{leave}, again},
		{"writing, in the rescue system", record(writing, reset(leftRescue)), []string{leave}, staysNote},
		{"writing, somebody started it", record(writing, reset(leftRuns)), []string{leave}, again + "; the server was started from its disks meanwhile, and its system runs"},
		{"writing, left in another system", record(writing, reset(leftOther)), []string{leave}, again + "; the server runs a system that meshi does not know: look at it"},
		{"writing, does not answer", record(writing, reset(leftUnknown)), []string{leave}, silentNote},
		{"installed, still in the rescue system", record(install.Checkpoint{Step: install.StepBootFromDisks}, reset(leftRescue)), []string{leave}, writtenNote + boots},
		{"installed, rebooted", record(install.Checkpoint{Step: install.StepVerify, Started: true}, reset(leftUnknown)), []string{leave}, writtenNote},
		{"after one that wrote", record(install.Checkpoint{Step: install.StepCheckDisks}, func(r *installRecord) { r.ResetAt, r.Earlier, r.Half = &at, true, true }), []string{leave, restore}, again},
		{"going on, before its installer", record(writing, func(r *installRecord) { r.Resumed, r.Earlier, r.Half = true, true, true }), []string{leave, restore}, again},
		{"going on, at its installer", record(writing, func(r *installRecord) { r.Resumed, r.Began, r.Earlier, r.Half = true, true, true, true }), []string{leave}, again},
		{"going on, at its installer, does not answer", record(writing, func(r *installRecord) {
			r.Resumed, r.Began, r.Earlier, r.Half, r.Left = true, true, true, true, leftUnknown
		}), []string{leave}, silentNote},
		{"half-written, told to shut down", record(entering, halfWritten(true, shut)), []string{leave, restore}, again + down},
		{"half-written, took the shutdown and stayed", record(hangs, halfWritten(true, nil)), []string{leave, restore}, halfShutsDownLater},
		{"half-written, left while it hangs", record(entering, halfWritten(true, leftAs(leftHangs))), []string{leave, restore}, halfShutsDownLater},
		{"half-written, left unknown", record(entering, halfWritten(true, leftAs(leftUnknown))), []string{leave, restore}, again + down},
		{"half-written, stayed, and answers", record(hangs, halfWritten(true, leftAs(leftRuns))), []string{leave, restore}, again},
		{"half-written, left in another system", record(entering, halfWritten(true, leftAs(leftOther))), []string{leave, restore}, again + "; the server runs a system that meshi does not know: look at it before you install again"},
		{"half-written by another decision, told to shut down", record(entering, halfWritten(false, shut)), []string{leave, restore}, "the disks may be half-written: install again, or release" + down},
		{"written, told to shut down", record(entering, written(false, shut)), []string{leave, back, restore}, unknown},
		{"written, started again", record(entering, written(false, leftAs(leftRuns))), []string{leave, back, restore}, ""},
		{"written, left while it hangs", record(entering, written(false, leftAs(leftHangs))), []string{leave, back, restore}, later},
		{"written, on its way back from the rescue system", record(entering, written(false, func(r *installRecord) { r.ShutAt, r.BackSince, r.ResetAt = &at, &at, &at })), []string{leave, back, restore}, ""},
		{"written, took the shutdown and stayed", record(hangs, written(false, nil)), []string{leave, restore}, later},
		{"half-written, reset without an answer", record(entering, halfWritten(true, unanswered)), []string{leave, restore}, again + down},
		{"half-written, in the rescue system", record(looking, halfWritten(true, reset(leftRescue))), []string{leave, restore}, again},
		{"written, reset without an answer", record(entering, written(false, unanswered)), []string{leave, back, restore}, ""},
		{"written, reset", record(looking, written(false, reset(""))), []string{leave, restore}, waits},
		{"written, in the rescue system", record(looking, written(false, reset(leftRescue))), []string{leave, restore}, waits},
		{"written, somebody started it", record(looking, written(false, reset(leftRuns))), []string{leave, restore}, ""},
		{"written, does not answer", record(looking, written(false, reset(leftUnknown))), []string{leave, restore}, unknown},
		{"written, ump's rescue system starts", record(install.Checkpoint{Step: install.StepWaitImage}, written(false, reset(leftUnknown))), []string{leave, restore}, waits},
		{"written by the same decision, told to shut down", record(entering, written(true, shut)), []string{leave, back, restore}, writtenNote + "; " + unknown},
		{"written by the same decision, reset", record(looking, written(true, reset(""))), []string{leave, restore}, writtenNote + boots},
		{"written by the same decision, somebody started it", record(looking, written(true, reset(leftRuns))), []string{leave, restore}, writtenNote},
		{"the old system lost", record(install.Checkpoint{Step: install.StepCheckDisks}, func(r *installRecord) { r.ResetAt, r.Earlier, r.Half, r.Lost = &at, true, true, true }), []string{leave, restore}, lost},
	} {
		if got := tc.rec.cleanup(true); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if got := installNote(&v1alpha1.OperationStatus{Checkpoint: tc.rec.String()}); got != tc.note {
			t.Errorf("%s: note %q, want %q", tc.name, got, tc.note)
		}
	}
}

// TestNoteShutdown: the shutdown is noted as ump records that it goes out,
// and taken back where ump does.
func TestNoteShutdown(t *testing.T) {
	now := time.Now()
	rec := installRecord{Way: umpdisks.WayKeep, rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepEnterProviderRescue, Phase: install.PhaseShutdown, Rescue: &install.Rescue{}}}}
	note := func(at time.Time) *metav1.Time { rec.noteShutdown(at); return rec.ShutAt }
	if got := note(now); got != nil || rec.Told {
		t.Errorf("before the shutdown: %v, told %v", got, rec.Told)
	}
	rec.Rescue.Started = true
	if got := note(now); got == nil || !got.Time.Equal(now) {
		t.Errorf("as it goes out: %v", got)
	}
	if got := note(now.Add(time.Minute)); got == nil || !got.Time.Equal(now) {
		t.Errorf("in a later call: %v", got)
	}
	rec.Rescue.Rescue.Down, rec.Rescue.Phase, rec.Rescue.Started = true, install.PhaseReset, false
	if got := note(now); got == nil {
		t.Error("once it is down it is forgotten")
	}
	rec.Rescue.Rescue.Down, rec.Rescue.Phase = false, install.PhaseArm
	if got := note(now); got != nil || !rec.Told {
		t.Errorf("once ump took it back: %v, told %v", got, rec.Told)
	}
	other := installRecord{Way: umpdisks.WayErase, rescueRecord: rec.rescueRecord}
	other.Rescue.Phase, other.Rescue.Started = install.PhaseShutdown, true
	if other.noteShutdown(now); other.ShutAt != nil {
		t.Error("noted for an install that erases")
	}
}

// TestSightOf: what the error of a connection says of the server: only one
// of the server's own address does.
func TestSightOf(t *testing.T) {
	const addr = "192.0.2.11"
	at := func(ip string, err error) error {
		return &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 22}, Err: err}
	}
	for _, tc := range []struct {
		name string
		err  error
		want sight
	}{
		{"open", nil, sightOpen},
		{"refused", at(addr, syscall.ECONNREFUSED), sightRefused},
		{"refused by a jump host", at("198.51.100.7", syscall.ECONNREFUSED), sightUnsure},
		{"no answer", at(addr, context.DeadlineExceeded), sightSilent},
		{"no host there", at(addr, syscall.EHOSTUNREACH), sightSilent},
		{"no way from here", at(addr, syscall.ENETUNREACH), sightUnsure},
		{"a name without an address", &net.DNSError{Err: "no such host", Name: "node-1.example.com"}, sightUnsure},
		{"behind a jump host", fmt.Errorf("through the jump host: %w", at("198.51.100.7", at(addr, syscall.EHOSTUNREACH))), sightUnsure},
		{"anything else", errors.New("the proxy says no"), sightUnsure},
	} {
		if got := sightOf(tc.err, addr); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestAsideFolder: the folder with the old system's files, from the
// installer's record; the record keeps it, and nothing else of that fact.
func TestAsideFolder(t *testing.T) {
	for aside, want := range map[string]string{
		"": "",
		"/dev/mapper/system-root:/old-root-20261222-101500":                                 "/old-root-20261222-101500",
		"/dev/mapper/system-root:/old-root-20261222-101500 /dev/mapper/system-var:/var.old": "/old-root-20261222-101500",
		"/dev/mapper/system-var:/var.old":                                                   "",
		"/dev/nvme0n1p3:@-old-20261222-101500":                                              "@-old-20261222-101500",
	} {
		if got := asideFolder(aside); got != want {
			t.Errorf("%q: %q, want %q", aside, got, want)
		}
		rec := installRecord{Way: umpdisks.WayKeep}
		rec.keep(install.Checkpoint{Step: install.StepReboot, Recorded: &install.Recorded{Facts: map[string]string{"aside": aside}}}, time.Now())
		if rec.KeptRoot != want || want != "" && rec.newSystem("Debian 13").keptRoot != want {
			t.Errorf("%q: the record has %q", aside, rec.KeptRoot)
		}
	}
}

// TestNotAsBefore: what the look afterwards found missing, as the
// install's message says it.
func TestNotAsBefore(t *testing.T) {
	const (
		pg   = "data/pg is there and unchanged, but not mounted at /var/lib/postgresql"
		home = "system/home is there and unchanged, but not mounted at /home"
		gone = "data/backup was to stay, and it is not there"
	)
	for _, tc := range []struct {
		missing []string
		want    string
	}{
		{[]string{pg}, "Installed, but /var/lib/postgresql is not mounted: data/pg is there and unchanged"},
		{[]string{pg, home}, "Installed, but /var/lib/postgresql is not mounted: data/pg is there and unchanged; /home is not mounted: system/home is there and unchanged"},
		{[]string{gone, home}, "Installed, but not mounted or not there: " + gone + "; " + home},
	} {
		if got := notAsBefore(tc.missing); got != tc.want {
			t.Errorf("%q: %s", tc.missing, got)
		}
	}
}

// TestNotShut: a server that was not shut down ends the install with what
// happened and what to do; an error that also met the provider's rate
// limit does not begin the step anew.
func TestNotShut(t *testing.T) {
	h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Provider: v1alpha1.ProviderInfo{ServerName: "ax41-05"}}}
	hangs := fmt.Errorf("%w: ax41-05 did not shut down within 5 minutes. Nothing was written and it was not reset: stop what hangs there, or choose another way", install.ErrRefused)
	got := notShut(h, hangs)
	if got.Error() != "ax41-05 did not shut down. Nothing was written, and it was not reset. Stop what hangs there, or look through the rescue system" {
		t.Errorf("hangs: %s", got)
	}
	limited := errors.New("rate limited")
	got = notShut(h, errors.Join(fmt.Errorf("%w: ax41-05 could not be shut down", install.ErrRefused), limited))
	if errors.Is(got, limited) || !strings.Contains(got.Error(), "ax41-05 could not be shut down") {
		t.Errorf("rate limited: %s", got)
	}
	got = notShut(h, fmt.Errorf("%w: there is no way to it from here. It was not reset; calling again goes on from here", install.ErrWaited))
	if strings.Contains(got.Error(), "calling again") {
		t.Errorf("no way there: %s", got)
	}
}

// TestSavedRun: an install takes the checkpoint of an earlier one only
// where it is of the same server at its installer; the rescue system it
// was in is not armed for this one, and an installer that had another
// specification is not followed.
func TestSavedRun(t *testing.T) {
	s := needSuite(t)
	d, _, _ := s.keepHalfWritten(t, rescueSetup{typ: robotType})
	written := d.s.hostDisks(t, d.key).Status.Written.Run
	var kept savedRun
	if err := json.Unmarshal([]byte(written), &kept); err != nil {
		t.Fatal(err)
	}
	was, err := install.ParseCheckpoint(kept.Rescue)
	if err != nil || was.Run == nil || was.Disks == nil {
		t.Fatalf("%+v: %v", was, err)
	}
	run := &installRun{s: &stepRun{host: d.host()}, rec: &installRecord{Spec: kept.Spec}}
	text := func(spec string, change func(*install.Checkpoint)) string {
		one := was
		change(&one)
		raw, err := json.Marshal(one)
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(savedRun{Spec: spec, Rescue: raw})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := run.saved(written); got == nil || got.Rescue.Armed || got.Run == nil || !got.Wrote {
		t.Errorf("the same install: %+v", got)
	}
	if got := run.saved(text(kept.Spec, func(c *install.Checkpoint) { c.Rescue = &install.Rescue{Armed: true} })); got == nil || got.Rescue.Armed {
		t.Errorf("armed: %+v", got)
	}
	if got := run.saved(text("another", func(*install.Checkpoint) {})); got == nil || got.Run != nil {
		t.Errorf("another specification: %+v", got)
	}
	for name, one := range map[string]string{
		"none":                 "",
		"no JSON":              "{",
		"another address":      text(kept.Spec, func(c *install.Checkpoint) { c.Address = "192.0.2.12" }),
		"another server":       text(kept.Spec, func(c *install.Checkpoint) { c.Server = "hetzner-robot/main/322" }),
		"another step":         text(kept.Spec, func(c *install.Checkpoint) { c.Step = install.StepCheckDisks }),
		"no host key":          text(kept.Spec, func(c *install.Checkpoint) { c.HostKeys.Image = "" }),
		"done, another system": text("another", func(c *install.Checkpoint) { c.Format, c.Disks = install.CheckpointFormat, nil }),
	} {
		if got := run.saved(one); got != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// TestOwnPort: an install that keeps the data goes by the port that it
// recorded. One that a meshi without that field began goes by what meshi
// knows now, and so does any other action.
func TestOwnPort(t *testing.T) {
	h := &v1alpha1.MeshiHost{Spec: v1alpha1.MeshiHostSpec{Login: &v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey, Port: 2222}}}
	for name, tc := range map[string]struct {
		rec  installRecord
		want int
	}{
		"recorded":           {installRecord{Way: umpdisks.WayKeep, Port: 2022}, 2022},
		"without a record":   {installRecord{Way: umpdisks.WayKeep}, 2222},
		"the data is erased": {installRecord{Way: umpdisks.WayErase, Port: 2022}, 2222},
	} {
		if got := tc.rec.trip(&stepRun{host: h, account: &v1alpha1.MeshiAccount{}}).ownPort(); got != tc.want {
			t.Errorf("%s: port %d, want %d", name, got, tc.want)
		}
	}
}

// TestKnowServer: the host keys that may answer before the shutdown are the
// one that inspections recorded and those of an earlier install's systems on
// this very server; and an install whose installer was done left a system
// that meshi can log in to.
func TestKnowServer(t *testing.T) {
	keys := map[string]ssh.PublicKey{}
	line := func(name string) string {
		if keys[name] == nil {
			_, pub, err := sshkey.Generate("default", name)
			if err != nil {
				t.Fatal(err)
			}
			keys[name] = pub
		}
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(keys[name])))
	}
	print := func(name string) string { line(name); return ssh.FingerprintSHA256(keys[name]) }
	h := &v1alpha1.MeshiHost{Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "main"}, ServerID: "321"}}
	h.Status.Provider.Type, h.Status.Inspection = robotType, &v1alpha1.InspectionStatus{HostKey: print("inspected")}
	saved := func(server string, step install.Step, more ...string) string {
		raw, err := json.Marshal(install.Checkpoint{
			Format: install.CheckpointFormat, Server: server, Step: step, HostKeys: install.HostKeys{Rescue: line("rescue"), Image: line("image"), System: line("system")},
			Recorded: &install.Recorded{HostKeys: []string{line("system"), line("system-rsa")}},
		})
		if err != nil {
			t.Fatal(err)
		}
		text, err := json.Marshal(savedRun{Admin: "ops", Rescue: raw, Keys: more})
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	this := ispclient.Machine(h).Ref()
	for _, tc := range []struct {
		name, left string
		want       []string
		prev       *writtenSystem
	}{
		{"nothing before", "", []string{"inspected"}, nil},
		{"no JSON", "{", []string{"inspected"}, nil},
		{"failed while it wrote", saved(this, install.StepRunInstaller), []string{"inspected", "rescue", "image", "system", "system-rsa"}, nil},
		{"tried again since", saved(this, install.StepRunInstaller, print("later")), []string{"inspected", "later", "rescue", "image", "system", "system-rsa"}, nil},
		{"written completely", saved(this, install.StepVerify), []string{"inspected", "rescue", "image", "system", "system-rsa"}, &writtenSystem{Admin: "ops", HostKey: line("system")}},
		{"another server", saved("hetzner-robot/main/999", install.StepVerify), []string{"inspected"}, nil},
	} {
		rec := installRecord{Way: umpdisks.WayKeep, Keys: []string{"of another time"}, Prev: &writtenSystem{}}
		rec.knowServer(h, tc.left)
		var want []string
		for _, name := range tc.want {
			want = append(want, print(name))
		}
		if !slices.Equal(rec.Keys, want) || !reflect.DeepEqual(rec.Prev, tc.prev) {
			t.Errorf("%s: keys %q, want %q; system %+v, want %+v", tc.name, rec.Keys, want, rec.Prev, tc.prev)
		}
		if line("stranger"); rec.checkRunning("", nil, keys["inspected"]) != nil || rec.checkRunning("", nil, keys["stranger"]) == nil {
			t.Errorf("%s: another host key passes, or the server's does not", tc.name)
		}
	}
	h.Status.Inspection = nil
	var none installRecord
	if none.knowServer(h, ""); none.checkRunning("", nil, keys["inspected"]) == nil {
		t.Error("a server of which no key is known is trusted")
	}
}

// TestWithKeys: a saved run keeps the newest host keys of the rescue systems
// that later installs left the server in, each once; it stays as it is where
// it would grow too long to be stored.
func TestWithKeys(t *testing.T) {
	text := func(spec string) string {
		raw, err := json.Marshal(savedRun{Spec: spec, Admin: "ump"})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	run := text("a")
	if got := withKeys(run, nil); got != run {
		t.Errorf("no keys: %s", got)
	}
	var want []string
	for n := range maxSavedKeys + 3 {
		key := fmt.Sprintf("SHA256:key-%d", n)
		want = append(want, key)
		run = withKeys(withKeys(run, []string{key}), []string{key})
	}
	kept, _ := readSavedRun(run)
	if want = want[3:]; !slices.Equal(kept.Keys, want) || kept.Spec != "a" || kept.Admin != "ump" {
		t.Errorf("%+v, want the keys %q", kept, want)
	}
	long := text(strings.Repeat("a", v1alpha1.MaxWrittenRun-40))
	if got := withKeys(long, want); got != long {
		t.Errorf("%d bytes are %d with the keys", len(long), len(got))
	}
}
