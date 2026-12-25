// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/inspect"
)

// chosenDisks is a person's decision on an archiveSurvey server: the system
// on nvme0n1, sda erased, sdb with its files left alone.
func (d *rescueHost) chosenDisks() *v1alpha1.DiskDecision {
	d.t.Helper()
	if err := d.srv.SetDisks(archiveSurvey(d.srv.Disks())); err != nil {
		d.t.Fatal(err)
	}
	survey := d.keepSurvey()
	uses := map[string]string{"nvme0n1": umpdisks.UseSystem, "sda": umpdisks.UseErase, "sdb": umpdisks.UseLeave}
	w := umpdisks.Wish{Way: umpdisks.WayDisks}
	for _, disk := range survey.Disks {
		w.Disks = append(w.Disks, umpdisks.DiskWish{Key: disk.Key, Use: uses[disk.Name]})
	}
	return d.decideInstall(w)
}

// expectInstalled checks that the host runs the system the install put on
// it, as status.installs, the inspection's host key and the history say.
func (d *rescueHost) expectInstalled(h *v1alpha1.MeshiHost, req v1alpha1.OperationRequest) {
	d.t.Helper()
	if got := d.srv.System(); got != installtest.SystemInstalled {
		d.t.Errorf("the server runs %s", got)
	}
	in := v1alpha1.LatestInstall(h)
	if in == nil || in.OperationID != req.ID || in.State != v1alpha1.InstallSucceeded || in.Admin == "" || in.FinishedAt == nil || !v1alpha1.RunsInstalledSystem(h) {
		d.t.Errorf("install %+v", in)
	}
	if h.Status.Inspection == nil || !strings.HasPrefix(h.Status.Inspection.HostKey, "SHA256:") {
		d.t.Errorf("inspection %+v", h.Status.Inspection)
	}
	if !slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool {
		return e.Type == v1alpha1.HistoryInstalled && e.OperationID == req.ID
	}) {
		d.t.Errorf("history %+v", h.Status.History)
	}
}

// TestInstallLookAfterRestarts: meshi stops in look-after once it kept
// what it found, before the install's end is written. The step runs again,
// ends with what the first run found, and looks no second time: a sdb lost
// after the stop does not count. A look that passed, one that found sdb
// gone, and none: the hold was removed, and the step says so again.
func TestInstallLookAfterRestarts(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		// change changes the server or the host before look-after.
		change func(d *rescueHost)
		// stopAt is the write of the host's status in look-after at which
		// meshi stops.
		stopAt  int
		result  v1alpha1.AfterwardsResult
		message string
	}{
		{name: "passed", stopAt: 1, result: v1alpha1.AfterwardsPassed, message: "is installed as web-01. Held until someone releases it"},
		{
			name: "sdb gone", stopAt: 1, result: v1alpha1.AfterwardsFailed, message: "Installed, but not mounted or not there: ",
			change: func(d *rescueHost) {
				if err := d.srv.LoseDisk("sdb"); err != nil {
					d.t.Fatal(err)
				}
			},
		},
		{
			name: "the hold removed", stopAt: 2, result: v1alpha1.AfterwardsNotLooked,
			message: "is installed as web-01, but nobody could look at its disks afterwards (the hold on node-1 was removed during the install). The hold was removed during the install",
			change: func(d *rescueHost) {
				d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Hold = nil })
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType})
			req := d.install(d.chosenDisks())
			d.run(v1alpha1.StepLookAfter)
			if tc.change != nil {
				tc.change(d)
			}
			n := 0
			d.atWrite = func(*rescueAcquisition) error {
				if n++; n != tc.stopAt {
					return nil
				}
				if tc.result != v1alpha1.AfterwardsFailed {
					// a second look would find it gone
					if err := d.srv.LoseDisk("sdb"); err != nil {
						d.t.Error(err)
					}
				}
				d.cancel()
				return errors.New("meshi stops")
			}
			h := d.run("")
			if n < tc.stopAt {
				t.Fatalf("meshi did not stop: %d writes", n)
			}
			op := h.Status.LastOperation
			if op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, tc.message) {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			kept := d.s.hostDisks(t, d.key)
			if a := kept.Status.Afterwards; a == nil || a.OperationID != req.ID || a.Result != tc.result {
				t.Errorf("afterwards %+v", a)
			}
			if kept.Spec.Decision != nil || kept.Status.Written != nil {
				t.Errorf("after the install: decision %+v, written %+v", kept.Spec.Decision, kept.Status.Written)
			}
			d.expectInstalled(h, req)
		})
	}
}

// TestInstallStoppedInLookAfter: a person cancels the install while it
// looks at the new system's disks, or it runs into its deadline there. The
// new system answered: the install's entry says it is installed, with the
// new system's host key and its history entry, and the cleanup undoes
// nothing.
func TestInstallStoppedInLookAfter(t *testing.T) {
	s := needSuite(t)
	for _, cancel := range []bool{true, false} {
		name := "deadline"
		if cancel {
			name = "cancelled"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType})
			d.keepSurvey()
			req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
			d.run(v1alpha1.StepLookAfter)
			effects := d.srv.Effects()
			if cancel {
				d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
			} else {
				info, _ := v1alpha1.LookupAction(v1alpha1.ActionInstall)
				d.clock.Add(info.Deadline)
			}
			h := d.run("")
			op := h.Status.LastOperation
			if op.ID != req.ID || op.State == v1alpha1.OperationSucceeded || strings.Contains(op.Message, "half-written") {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if op.Cleanup != nil && len(op.Cleanup.Steps) > 0 {
				t.Errorf("cleanup %+v", op.Cleanup)
			}
			d.expectEffects(effects...)
			d.expectInstalled(h, req)
			if in := v1alpha1.LatestInstall(h); in != nil && !strings.Contains(in.Message, "but nobody could look at its disks afterwards") {
				t.Errorf("install message %q", in.Message)
			}
			if h.Spec.Hold == nil || h.Spec.Hold.OperationID != req.ID || v1alpha1.HalfWritten(h) {
				t.Errorf("hold %+v", h.Spec.Hold)
			}
		})
	}
}

// TestInstallAfterInstalled: an install went through, and was cancelled or
// ran into its deadline while it looked at the new system's disks: its
// decision and what it wrote (status.written) are left. The new system is
// no half-written disks: an install again with that decision compares it
// with the disks as they are, finds the new system, and writes nothing:
// the database a person put on the new system meanwhile stays, and the
// server is on or off as it was.
func TestInstallAfterInstalled(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name   string
		cancel bool
		off    bool
		// data adds a partition with a database to the new system's disk.
		data bool
	}{
		{name: "cancelled, data added, off", cancel: true, off: true, data: true},
		{name: "deadline, data added, off", off: true, data: true},
		{name: "cancelled, data added, on", cancel: true, data: true},
		{name: "deadline, nothing changed, on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType})
			d.keepSurvey()
			decision := d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase})
			first := d.install(decision)
			d.run(v1alpha1.StepLookAfter)
			if tc.cancel {
				d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
			} else {
				info, _ := v1alpha1.LookupAction(v1alpha1.ActionInstall)
				d.clock.Add(info.Deadline)
			}
			h := d.run("")
			d.expectInstalled(h, first)
			left := d.s.hostDisks(t, d.key)
			if left.Spec.Decision == nil || left.Spec.Decision.Hash != decision.Hash || left.Status.Written == nil || left.Status.Written.OperationID != first.ID {
				t.Fatalf("the install left decision %+v, written %+v", left.Spec.Decision, left.Status.Written)
			}
			if tc.data {
				d.addDatabase()
			}
			system := installtest.SystemInstalled
			if tc.off {
				d.srv.PowerOff()
				system = installtest.SystemOff
			}
			before := d.srv.Disks()
			installs, resets := d.srv.Count("install"), d.srv.Count("reset")

			again := d.install(decision)
			h = d.run("")
			op := h.Status.LastOperation
			if op.ID != again.ID || op.State != v1alpha1.OperationFailed ||
				strings.Contains(op.Message, "half-written") || strings.Contains(strings.ToLower(op.Message), "rescue system") {
				t.Errorf("again: ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if d.srv.Count("install") != installs || d.srv.Count("reset") > resets+2 {
				t.Errorf("the server saw %q", d.srv.Effects())
			}
			d.expectServer(system)
			if diffs := hostdisks.Differences(installDecisionFor(t, before).Check(d.srv.Disks(), nil)); len(diffs) > 0 {
				t.Errorf("the disks changed: %q", diffs)
			}
			if v1alpha1.HalfWritten(h) {
				t.Errorf("installs %+v", h.Status.Installs)
			}
			end := "Nothing was written. node-1 starts its old system again. Since anna decided: "
			if tc.off {
				end = "Nothing was written. node-1 is switched off again. Since anna decided: "
			}
			if !strings.Contains(op.Message, end) || op.Cleanup == nil || !slices.Equal(op.Cleanup.Steps, wayBack) {
				t.Errorf("again: cleanup %+v: %s", op.Cleanup, op.Message)
			}
			if !v1alpha1.RunsInstalledSystem(h) && !tc.off {
				t.Errorf("the host does not run the installed system: %+v", h.Status.Installs)
			}
			if h.Spec.Hold == nil || h.Spec.Hold.OperationID != first.ID {
				t.Errorf("hold %+v", h.Spec.Hold)
			}
		})
	}
}

// addDatabase puts a partition with a database on the disk the new system
// runs from, as somebody would who used the system.
func (d *rescueHost) addDatabase() {
	d.t.Helper()
	survey := d.srv.Disks()
	i := slices.IndexFunc(survey.Disks, func(disk umpdisks.Disk) bool { return disk.Table != "" })
	if i < 0 {
		d.t.Fatalf("no disk with a partition table: %+v", survey.Disks)
	}
	disk := &survey.Disks[i]
	// what a look says of the disk follows from what is on it
	disk.Word = ""
	survey.Things = append(survey.Things, umpdisks.Thing{
		Key: "pgdata", On: []string{disk.Key}, Kind: umpdisks.KindPartition, Name: disk.Name + "p9", Holds: "ext4", Label: "pgdata",
		Start: disk.Size - 40<<30, Size: 20 << 30, Used: 3 << 30,
		Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "5a6b7c8d-9e0f-4a1b-8c2d-3e4f5a6b7c8d"}},
		Place:    []umpdisks.Identity{{Kind: umpdisks.IDPartition, Value: "7d8e9f0a-1b2c-4d3e-9f4a-5b6c7d8e9f0a"}},
	})
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
}

// TestInstallOldSystemStarts: the firmware starts the system the server
// ran before after the installer was done. Nothing is half-written, and
// the message says so; where the old system's disk was left alone, it
// names it by its serial number.
func TestInstallOldSystemStarts(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name string
		uses map[string]string
		// from is the disk the message names; "" for none.
		from string
	}{
		{name: "erase"},
		{name: "the old system's disk left alone", uses: map[string]string{"nvme0n1": umpdisks.UseLeave, "sda": umpdisks.UseSystem}, from: "S675NX0T123456"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) { o.OldSystemStarts = true }})
			survey := d.keepSurvey()
			w := umpdisks.Wish{Way: umpdisks.WayErase}
			if tc.uses != nil {
				w = umpdisks.Wish{Way: umpdisks.WayDisks}
				for _, disk := range survey.Disks {
					w.Disks = append(w.Disks, umpdisks.DiskWish{Key: disk.Key, Use: tc.uses[disk.Name]})
				}
			}
			req := d.install(d.decideInstall(w))
			h := d.run("")
			op := h.Status.LastOperation
			want := "The new system is installed, but node-1 started the old one. Nothing is lost"
			if tc.from != "" {
				want = "The new system is installed, but node-1 started the old one from " + tc.from + ". Nothing is lost"
			}
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, want) || strings.Contains(op.Message, "half-written") {
				t.Errorf("ended %s at %s: %s", op.State, op.Step, op.Message)
			}
			if got := d.srv.System(); got != installtest.SystemRunning {
				t.Errorf("the server runs %s", got)
			}
		})
	}
}

// loginPassword is the password of the accounts that have one beside their
// key: no login to an installed system sends it.
const loginPassword = "login-password-planted-0453"

// loginsAfter has the installed system answer what an inspection and an
// acquire run, as the running system does, and meshi's logins be kept:
// what each was to log in as, and who the server let in.
type loginsAfter struct {
	mu      sync.Mutex
	targets []inspect.Target
	users   []string
	// in are the host keys of the rescue systems that the server ran as each of
	// the logins began, "" for another system, and at is when.
	in []string
	at []time.Time
}

// watchLogins has d's server answer the logins of an inspection and an
// acquire in the installed system too, and returns what it saw.
func (d *rescueHost) watchLogins() *loginsAfter {
	d.t.Helper()
	l := &loginsAfter{}
	d.srv.Configure(func(o *installtest.Options) {
		prev := o.Exec
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.System != installtest.SystemInstalled || c.Line != inspect.Command && c.Line != inspect.AcquireCommand {
				return prev(c)
			}
			_, _ = io.Copy(io.Discard, c.Stdin)
			l.mu.Lock()
			l.users = append(l.users, c.User)
			l.mu.Unlock()
			d.mu.Lock()
			out := d.output
			d.mu.Unlock()
			_, _ = io.WriteString(c.Stdout, out)
			return 0, true
		}
	})
	options := d.options
	d.options = func(o *Options) {
		if options != nil {
			options(o)
		}
		o.Inspect = func(ctx context.Context, t inspect.Target) (*inspect.Result, error) {
			in, at := d.runningIn(), d.clock.Now()
			l.mu.Lock()
			l.targets, l.in, l.at = append(l.targets, t), append(l.in, in), append(l.at, at)
			l.mu.Unlock()
			return inspect.Run(ctx, t)
		}
	}
	d.restart()
	return l
}

func (l *loginsAfter) seen() ([]inspect.Target, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.targets), slices.Clone(l.users)
}

// where is what the server ran as each of the logins began, and when that was.
func (l *loginsAfter) where() ([]string, []time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.in), slices.Clone(l.at)
}

// installedLogin is a host whose install went through: the system it ran
// before answered on port 2222, which its account names, and the account
// has a password beside its key.
func (s *testSuite) installedLogin(t *testing.T, typ v1alpha1.ProviderType, machine func(*installtest.Options)) (*rescueHost, *loginsAfter, v1alpha1.OperationRequest) {
	t.Helper()
	d := s.installHost(t, rescueSetup{
		typ: typ,
		machine: func(o *installtest.Options) {
			o.RunningPort = 2222
			if machine != nil {
				machine(o)
			}
		},
		account: func(a *v1alpha1.MeshiAccount) {
			a.Spec.Inspection.Port, a.Spec.Inspection.PasswordRef = 2222, &v1alpha1.SecretReference{Name: "rescue-password"}
		},
	})
	d.s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: loginPassword})
	logins := d.watchLogins()
	d.keepSurvey()
	req := d.install(d.decideInstall(umpdisks.Wish{Way: umpdisks.WayErase}))
	h := d.run("")
	if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("the install ended %s: %s", op.State, op.Message)
	}
	if got := d.srv.System(); got != installtest.SystemInstalled || !v1alpha1.RunsInstalledSystem(h) {
		t.Fatalf("the server runs %s, installs %+v", got, h.Status.Installs)
	}
	return d, logins, req
}

// TestInstallLogins: once an install went through, an inspection and an
// acquire log in to the new system as its administrator, on port 22
// whatever port the account names, with the account's key and never its
// password, to the host key the install recorded: the one of its keys the
// server shows them, its ECDSA key. An account without a key is refused
// before anything connects.
func TestInstallLogins(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, action := range []string{v1alpha1.ActionInspect, v1alpha1.ActionAcquire} {
			t.Run(string(typ)+", "+action, func(t *testing.T) {
				t.Parallel()
				d, logins, install := s.installedLogin(t, typ, nil)
				h := d.host()
				d.expectInstalled(h, install)
				admin := v1alpha1.LatestInstall(h).Admin
				pinned := ssh.FingerprintSHA256(d.srv.HostKeys(installtest.SystemInstalled)[1])
				if got := h.Status.Inspection.HostKey; got != pinned {
					t.Errorf("the install recorded the host key %s, want the ECDSA key %s", got, pinned)
				}
				targets, _ := logins.seen()
				before := len(targets)

				d.action = action
				req := d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, action, nil)
				h = d.run("")
				if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded {
					t.Fatalf("%s ended %s: %s", action, op.State, op.Message)
				}
				targets, users := logins.seen()
				if len(targets) != before+1 {
					t.Fatalf("%d logins", len(targets)-before)
				}
				got := targets[before]
				if got.Port != 22 || got.User != admin || got.Signer == nil || got.Password != "" || got.PasswordToNewHostKey || got.KnownHostKey != pinned {
					t.Errorf("the login: port %d, user %q, key %v, password %v, to a new host key %v, host key %s",
						got.Port, got.User, got.Signer != nil, got.Password != "", got.PasswordToNewHostKey, got.KnownHostKey)
				}
				if !slices.Equal(users, []string{admin}) {
					t.Errorf("the new system let in %q, want %s", users, admin)
				}
				if h.Status.Inspection.HostKey != pinned {
					t.Errorf("the recorded host key became %s", h.Status.Inspection.HostKey)
				}
				if raw, err := json.Marshal([]any{h, d.audit.Events(), drain(d.events)}); err != nil || strings.Contains(string(raw), loginPassword) {
					t.Errorf("the password shows in what meshi wrote (%v)", err)
				}
			})
		}
	}
	t.Run("an account without a key", func(t *testing.T) {
		t.Parallel()
		d, logins, _ := s.installedLogin(t, robotType, nil)
		targets, _ := logins.seen()
		d.s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef = nil })
		d.action = v1alpha1.ActionInspect
		d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionInspect, nil)
		h := d.run("")
		admin := v1alpha1.LatestInstall(h).Admin
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "node-1 runs a system meshi installed, which lets in "+admin+" with the account's key only") {
			t.Errorf("ended %s: %s", op.State, op.Message)
		}
		if after, _ := logins.seen(); len(after) != len(targets) {
			t.Errorf("meshi logged in: %+v", after[len(targets):])
		}
	})
}

// TestInstallAcquireRescueInstalled: an acquire-rescue of a host whose
// install went through looks for the system on its disks on port 22, not
// on the account's port, before and after the rescue system, and leaves
// the installed system running.
func TestInstallAcquireRescueInstalled(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d, _, _ := s.installedLogin(t, typ, nil)
			effects := len(d.srv.Effects())
			d.action = v1alpha1.ActionAcquireRescue
			req := d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionAcquireRescue, nil)
			h := d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "the server starts from its disks") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if got := d.srv.Effects()[effects:]; !slices.Equal(got, []string{"arm", "power-off", "power-on", "reset"}) {
				t.Errorf("the server saw %q", got)
			}
			d.expectServer(installtest.SystemInstalled)
			if !v1alpha1.RunsInstalledSystem(h) || h.Status.Inspection.HostKey != ssh.FingerprintSHA256(d.srv.HostKeys(installtest.SystemInstalled)[1]) {
				t.Errorf("installs %+v, inspection %+v", h.Status.Installs, h.Status.Inspection)
			}
		})
	}
}

// TestInstallRecordWithoutHostKeys: an installer whose record holds no
// host keys. The install takes the new system's key on first use: the
// host's recorded host key is cleared and its history says so; the next
// inspection records the key the new system shows.
func TestInstallRecordWithoutHostKeys(t *testing.T) {
	s := needSuite(t)
	d, logins, req := s.installedLogin(t, robotType, func(o *installtest.Options) { o.NoRecordKeys = true })
	h := d.host()
	if h.Status.Inspection == nil || h.Status.Inspection.HostKey != "" {
		t.Errorf("inspection %+v", h.Status.Inspection)
	}
	if !slices.ContainsFunc(h.Status.History, func(e v1alpha1.HistoryEntry) bool {
		return e.Type == v1alpha1.HistoryInstalled && e.OperationID == req.ID && strings.HasSuffix(e.Message, "; host key taken on first use")
	}) {
		t.Errorf("history %+v", h.Status.History)
	}
	d.action = v1alpha1.ActionInspect
	d.s.requestOperationWith(t, d.key.Namespace, d.key.Name, v1alpha1.ActionInspect, nil)
	h = d.run("")
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("the inspection ended %s: %s", op.State, op.Message)
	}
	if want := ssh.FingerprintSHA256(d.srv.HostKeys(installtest.SystemInstalled)[1]); h.Status.Inspection.HostKey != want {
		t.Errorf("the inspection recorded %q, want %s", h.Status.Inspection.HostKey, want)
	}
	if targets, _ := logins.seen(); len(targets) == 0 || targets[len(targets)-1].KnownHostKey != "" || targets[len(targets)-1].Port != 22 {
		t.Errorf("logins %+v", targets)
	}
}

// TestLoginHostKey: of the host keys an installer recorded, inspections
// pin the one an SSH client with x/crypto's default algorithms is shown,
// which is the one meshi's logins meet: ECDSA, then RSA, then Ed25519.
func TestLoginHostKey(t *testing.T) {
	ed, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ssh.NewSignerFromKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	line := func(s ssh.Signer) string {
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) + " root@web-01"
	}
	for _, tc := range []struct {
		name string
		keys []ssh.Signer
	}{
		{"Ed25519, ECDSA, RSA", []ssh.Signer{ed, ec, rs}},
		{"Ed25519, RSA", []ssh.Signer{ed, rs}},
		{"Ed25519", []ssh.Signer{ed}},
		{"RSA, ECDSA", []ssh.Signer{rs, ec}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines []string
			for _, k := range tc.keys {
				lines = append(lines, line(k))
			}
			got := loginHostKey(append(lines, "not a key"))
			if want := shownKey(t, tc.keys); got == nil || ssh.FingerprintSHA256(got) != want {
				t.Errorf("pinned %v, a login is shown %s", got, want)
			}
		})
	}
	if loginHostKey(nil) != nil || loginHostKey([]string{"not a key"}) != nil {
		t.Error("a key out of nothing")
	}
}

// shownKey is the fingerprint of the host key an SSH server with keys
// shows a client with x/crypto's default algorithms, as an inspection is.
func shownKey(t *testing.T, keys []ssh.Signer) string {
	t.Helper()
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	for _, k := range keys {
		cfg.AddHostKey(k)
	}
	// a pipe would block: both ends write their version first
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		server, err := ln.Accept()
		if err != nil {
			return
		}
		defer server.Close()
		if conn, _, _, err := ssh.NewServerConn(server, cfg); err == nil {
			conn.Close()
		}
	}()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var shown string
	_, _, _, err = ssh.NewClientConn(client, "web-01:22", &ssh.ClientConfig{
		User: "ump",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			shown = ssh.FingerprintSHA256(key)
			return errors.New("seen")
		},
	})
	if shown == "" {
		t.Fatalf("no host key shown: %v", err)
	}
	return shown
}
