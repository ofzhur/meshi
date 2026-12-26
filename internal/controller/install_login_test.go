// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// The tests of a host's own login (spec.login) where meshi enters the rescue
// system or installs a system: what its host key proves of a server, and
// when the login goes.

// runningKey is the fingerprint of the host key that meshi's logins see of the
// server's running system: they ask for an ECDSA key first.
func (d *rescueHost) runningKey() string {
	return ssh.FingerprintSHA256(d.srv.HostKeys(installtest.SystemRunning)[1])
}

// ownLogin gives the host a password of its own, for the host key of its
// running system, which a login of its own saw as well.
func (d *rescueHost) ownLogin() {
	d.t.Helper()
	key := d.runningKey()
	d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.LoginHostKey = key })
	d.s.giveLogin(d.t, d.key, v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: key}, ownPassword)
}

// TestInstallTakesLogin: an install that took the old system away removes the
// host's own login, its Secret and the host key it saw, also where meshi stops
// between the login and the end; the audit log says so. One that failed once
// it may have written the disks removes it as well, and one that is cancelled
// in the look afterwards. One that wrote nothing leaves it, and one after
// which the server runs its old system.
func TestInstallTakesLogin(t *testing.T) {
	s := needSuite(t)
	erase := umpdisks.Wish{Way: umpdisks.WayErase}
	for _, tc := range []struct {
		name string
		// start asks for the install and takes it as far as the test wants.
		start func(d *rescueHost) v1alpha1.OperationRequest
		stop  bool // meshi stops right after it removed the login
		fails bool // the installer
		old   bool // the server starts its old system after the install
		state v1alpha1.OperationState
		// gone: the login goes; seen: the host key that it saw stays.
		gone, seen bool
	}{
		{name: "installed", state: v1alpha1.OperationSucceeded, gone: true},
		{name: "meshi stops before the end", stop: true, state: v1alpha1.OperationSucceeded, gone: true},
		{
			name: "cancelled in the look afterwards", state: v1alpha1.OperationFailed, gone: true,
			start: func(d *rescueHost) v1alpha1.OperationRequest {
				req := d.install(d.decideInstall(erase))
				d.run(v1alpha1.StepLookAfter)
				d.withdraw()
				return req
			},
		},
		{name: "half-written", fails: true, state: v1alpha1.OperationFailed, gone: true, seen: true},
		{name: "the old system starts", old: true, state: v1alpha1.OperationFailed, seen: true},
		{name: "nobody decided", state: v1alpha1.OperationFailed, start: func(d *rescueHost) v1alpha1.OperationRequest { return d.install(nil) }, seen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.installHost(t, rescueSetup{typ: robotType, machine: func(o *installtest.Options) {
				o.OldSystemStarts = tc.old
				if tc.fails {
					o.Install = installtest.Fail
				}
			}})
			d.keepSurvey()
			d.ownLogin()
			removed := 0
			d.c = interceptor.NewClient(d.c.(client.WithWatch), interceptor.Funcs{
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					data, _ := patch.Data(obj)
					err := c.Patch(ctx, obj, patch, opts...)
					if _, ok := obj.(*v1alpha1.MeshiHost); ok && err == nil && strings.Contains(string(data), `"login":null`) {
						removed++
						if tc.stop {
							d.cancel()
						}
					}
					return err
				},
			})
			d.restart()
			var req v1alpha1.OperationRequest
			if tc.start != nil {
				req = tc.start(d)
			} else {
				req = d.install(d.decideInstall(erase))
			}
			h := d.run("")
			if op := h.Status.LastOperation; op.ID != req.ID || op.State != tc.state {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			if want := map[bool]int{true: 1}[tc.gone]; removed != want {
				t.Errorf("the login was removed %d times, want %d", removed, want)
			}
			// the Secret goes with the next look at the host
			d.once()
			d.expectLogin(!tc.gone, !tc.gone)
			if got := h.Status.Inspection.LoginHostKey != ""; got != tc.seen {
				t.Errorf("the host key that the login saw is there: %v, want %v", got, tc.seen)
			}
			// after a restart in between nobody knows any more who removed it
			if got, want := d.expectAudit(req).Details["login"], map[bool]string{true: "removed"}[tc.gone && !tc.stop]; got != want {
				t.Errorf("the audit log says of the login %q, want %q", got, want)
			}
			d.expectNowhere(ownPassword)
			d.expectNoSecrets()
		})
	}
}

// TestOldSystemGone: when an install took away the system that the server ran.
func TestOldSystemGone(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC))
	rec := func(step install.Step, old bool) *installRecord {
		return &installRecord{OldSystem: old, rescueRecord: rescueRecord{ResetAt: &at, Rescue: &install.Checkpoint{Step: step, Started: true}}}
	}
	// as leave-rescue leaves the record of an install that came to a step
	left := func(from install.Step, how string) *installRecord {
		out := rec(install.StepDone, false)
		out.LeftFrom, out.LeftStarted, out.Left = from, true, how
		return out
	}
	for _, tc := range []struct {
		name string
		rec  *installRecord
		want bool
	}{
		{"nothing done", &installRecord{}, false},
		{"in ump's rescue system", rec(install.StepWaitImage, false), false},
		{"writing", rec(install.StepRunInstaller, false), true},
		{"written, and not verified", rec(install.StepVerify, false), true},
		{"the old system started", rec(install.StepVerify, true), false},
		{"verified", &installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Step: install.StepDone, System: &install.System{}}}}, true},
		{"writing, and still in the rescue system", left(install.StepRunInstaller, leftRescue), true},
		{"writing, and nothing says what runs", left(install.StepRunInstaller, leftUnknown), true},
		{"writing, and started from its disks", left(install.StepRunInstaller, leftRuns), false},
		{"written, and started from its disks", left(install.StepReboot, leftRuns), true},
	} {
		op := &v1alpha1.OperationStatus{Checkpoint: tc.rec.String()}
		if got := oldSystemGone(op); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if oldSystemGone(&v1alpha1.OperationStatus{Checkpoint: "{"}) {
		t.Error("a checkpoint that nobody can read says that the system is gone")
	}
}

// TestInstallKeepConfirmedKey: a server that was off when the install looked,
// and that somebody switched on before the shutdown. A person confirmed a host
// key for the host's own login, and no login saw it: it may be that of any
// machine that answers there, so that it proves nothing. The server is neither
// shut down nor reset, as without any key.
func TestInstallKeepConfirmedKey(t *testing.T) {
	s := needSuite(t)
	for name, recorded := range strangeKeys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType, off: true, host: func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = recorded }}, nil)
			before := d.srv.Disks()
			d.s.giveLogin(t, d.key, v1alpha1.HostLogin{
				Auth: v1alpha1.LoginPassword, HostKey: d.runningKey(),
			}, ownPassword)
			d.install(decision)
			d.run(v1alpha1.StepEnterProviderRescue)
			d.srv.PowerOn()
			d.expectServer(installtest.SystemRunning)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if d.srv.Count("shutdown") > 0 || len(d.restarted) > 0 {
				t.Errorf("the server saw %q; the provider was asked for %q", d.srv.Effects(), d.restarted)
			}
			d.expectServer(installtest.SystemRunning)
			d.expectDataKept(before)
			d.expectNotHeld(h)
			d.expectLogin(true, true)
		})
	}
}

// TestInstallKeepOwnLogin: the way keep on a host with a login of its own:
// meshi looks at the server and shuts it down as the login's user, on its
// port, and with the account's key, since ump's library knows no password.
// Where the server does not take that key for that user, the message says
// so, and nothing happened.
func TestInstallKeepOwnLogin(t *testing.T) {
	s := needSuite(t)
	for _, allowed := range []bool{true, false} {
		t.Run(fmt.Sprintf("the account's key: %v", allowed), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var users []string // who ran something in the old system
			d, decision := s.keepHost(t, rescueSetup{
				typ: robotType, machine: func(o *installtest.Options) {
					o.RunningPort = 2222
					exec := o.Exec
					o.Exec = func(c *installtest.Command) (int, bool) {
						if c.System == installtest.SystemRunning {
							mu.Lock()
							users = append(users, c.User)
							mu.Unlock()
						}
						return exec(c)
					}
				},
				host: func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = "" },
			}, nil)
			before := d.srv.Disks()
			if allowed {
				key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
				if err != nil {
					t.Fatal(err)
				}
				d.srv.Allow(installtest.SystemRunning, "debian", key)
			}
			d.s.giveLogin(t, d.key, v1alpha1.HostLogin{
				User: "debian", Port: 2222, Auth: v1alpha1.LoginPassword, HostKey: d.runningKey(),
			}, ownPassword)
			d.install(decision)
			h := d.run("")
			op := h.Status.LastOperation
			d.expectDataKept(before)
			d.expectLogin(!allowed, true)
			mu.Lock()
			defer mu.Unlock()
			if slices.ContainsFunc(users, func(user string) bool { return user != "debian" }) || allowed != (len(users) > 0) {
				t.Errorf("logged in as %q", users)
			}
			if allowed {
				if op.State != v1alpha1.OperationSucceeded || d.srv.Count("shutdown") != 1 {
					t.Errorf("ended %s: %s; the server saw %q", op.State, op.Message, d.srv.Effects())
				}
				return
			}
			if want := "node-1 lets nobody in, so it cannot be shut down cleanly: meshi shuts it down with the account's key only. Put that key on the server"; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, want) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectEffects()
			d.expectNotHeld(h)
		})
	}
}

// TestInstallKeepSentBack: the look before the shutdown of an install that
// keeps the data sends no password, and the server may know both the one of the
// host's own login and the account's. Where it says one of them, meshi writes
// it nowhere and does not go on, as where it cannot read one.
func TestInstallKeepSentBack(t *testing.T) {
	s := needSuite(t)
	const unseen = "Nothing was written and node-1 was not restarted. Its disks could not be looked at before the shutdown: "
	const held = "the server's answer holds the password; meshi records none of it"
	for _, tc := range []struct {
		name, stderr, facts, label string
		noSecret, noAccountSecret  bool
		message                    string
	}{
		{name: "an error with the host's", stderr: ownPassword, message: "Process exited with status 1; meshi leaves out what the server said: "},
		{name: "an error with the account's", stderr: accountPassword, message: "Process exited with status 1; meshi leaves out what the server said: "},
		{name: "the hardware", facts: accountPassword, message: unseen + "inspecting 192.0.2.11:2222: " + held},
		{name: "the disks", label: ownPassword, message: unseen + held},
		{name: "no Secret of the host's login", noSecret: true, message: unseen + "the password of the host's own login could not be read, so "},
		{name: "no Secret of the account's password", noAccountSecret: true, message: unseen + "the account's password could not be read, so "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, decision := s.keepHost(t, rescueSetup{typ: robotType, login: true, machine: func(o *installtest.Options) {
				exec := o.Exec
				o.Exec = func(c *installtest.Command) (int, bool) {
					if tc.stderr == "" || c.System != installtest.SystemRunning || c.Line != inspect.Command {
						return exec(c)
					}
					_, _ = io.Copy(io.Discard, c.Stdin)
					_, _ = io.WriteString(c.Stderr, "sh: "+tc.stderr+": not found\n")
					return 1, true
				}
			}}, nil)
			if !tc.noAccountSecret {
				s.secret(t, d.key.Namespace, "rescue-password", map[string]string{v1alpha1.SSHPassword: accountPassword})
			}
			s.changeAccount(t, d.key.Namespace, "rescue", func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "rescue-password"}
			})
			if tc.facts != "" {
				d.output = strings.ReplaceAll(d.output, "SAMSUNG MZVL2512HCJQ-00B00", tc.facts)
			}
			if tc.label != "" {
				d.changeSurvey(func(s *umpdisks.Survey) { s.Things[len(s.Things)-1].Label = tc.label })
			}
			if tc.noSecret {
				d.deleteLoginSecret()
			}
			d.install(decision)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.message) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			d.expectEffects()
			d.expectNotHeld(h)
			d.expectNowhere(ownPassword, accountPassword)
		})
	}
}

// deleteLoginSecret deletes the Secret of the host's own login, as somebody
// with kubectl does.
func (d *rescueHost) deleteLoginSecret() {
	d.t.Helper()
	if err := d.s.c.Delete(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Namespace: d.key.Namespace, Name: v1alpha1.HostLoginSecretName(d.key.Name),
	}}); err != nil {
		d.t.Fatal(err)
	}
}

// TestAcquireRescueOwnPort: a server starts from its disks and not into the
// rescue system, since somebody disarmed that, and only the host's own login
// says on which port its system answers. meshi sees that it runs, and does not
// reset it again. Nor does it where somebody archives the host with kubectl
// meanwhile, and meshi stops right before it writes the end: the login goes
// only after that, and the look that takes it follows without a request too.
func TestAcquireRescueOwnPort(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, archived := range []bool{false, true} {
			t.Run(string(typ)+map[bool]string{true: ", archived"}[archived], func(t *testing.T) {
				t.Parallel()
				d := s.rescueHost(t, rescueSetup{typ: typ, login: true})
				ending := 0
				d.atWrite = func(cp *rescueAcquisition) error {
					switch starts := d.srv.Count("power-on"); {
					case cp.ResetAt != nil && starts == 0:
						d.srv.Disarm()
					case archived && cp.Rescue == nil && starts > 0:
						if ending++; ending == 1 {
							d.cancel()
							return context.Canceled
						}
					}
					return nil
				}
				d.request(false)
				d.until("the start", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("power-on") > 0 })
				if archived {
					d.archive()
					d.withdraw()
				}
				h := d.run("")
				if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				d.expectServer(installtest.SystemRunning)
				if len(d.restarted) != 2 {
					t.Errorf("the provider was asked for %q, want the shutdown and the start", d.restarted)
				}
				d.expectLogin(true, true)
				if !archived {
					return
				}
				if ending != 2 || d.again <= 0 {
					t.Errorf("the end was written %d times, want 2, and the next look is in %s", ending, d.again)
				}
				d.once()
				d.expectLogin(false, false)
			})
		}
	}
}

// TestAcquireRescueOwnPassword: a look in the rescue system is not kept where
// its answer holds the password of the host's own login, or where nobody can
// tell. Both host keys known of the server's own system stay as they are.
func TestAcquireRescueOwnPassword(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name, answer string
		noSecret     bool
		reason       string
	}{
		{name: "in the answer", answer: "a line with " + ownPassword + "\n", reason: "password"},
		{name: "unreadable", noSecret: true, reason: "the password could not be read, so meshi could not tell whether the answer holds it"},
		{name: "not in it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			answer := *d.disks + tc.answer
			d.disks = &answer
			d.ownLogin()
			if tc.noSecret {
				d.deleteLoginSecret()
			}
			before := d.host()
			d.request(false)
			h := d.run("")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
				t.Fatalf("ended %s: %s", op.State, op.Message)
			}
			kept := d.s.hostDisks(t, d.key)
			if got := kept != nil && kept.Status.Survey != nil; got != (tc.reason == "") {
				t.Errorf("the look was kept: %v", got)
			}
			if got := h.Status.Disks; tc.reason != "" && (got == nil || !strings.Contains(got.Reason, tc.reason)) {
				t.Errorf("status.disks %+v, want the reason %q", got, tc.reason)
			}
			if was, now := before.Status.Inspection, h.Status.Inspection; now.HostKey != was.HostKey || now.LoginHostKey != was.LoginHostKey {
				t.Errorf("host keys %+v, before %+v", now, was)
			}
			d.expectLogin(true, !tc.noSecret)
			d.expectNowhere(ownPassword)
			d.expectNoSecrets()
		})
	}
}

// TestRescueKnownKeys: what the host keys known of a server say about the
// system that it shows, for each of the three: the one that the account's
// logins recorded, the one that the host's own login saw, and the one that a
// person confirmed for that. All of them tell the system on the disks. One that
// shows none of them is asked what it runs from. Where it cannot be asked, it
// is a rescue system only where a login saw the newest key: a confirmed key
// that nobody saw may be wrong, and what is there may be the server's own
// system. Where the data stays, an answer is needed as well.
func TestRescueKnownKeys(t *testing.T) {
	private, pub, err := sshkey.Generate("meshi-test", "cloud-main")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	acct, cache := robotAccount(t, 1)
	const address = "198.51.100.11"
	// what answers lets root in with the account's key, as a rescue system
	// does and an old system may
	start := func(root installtest.Root, rescue bool) (*installtest.Machine, []ssh.PublicKey) {
		srv, err := installtest.Start(installtest.Options{Address: address, RescueRoot: root, BootTime: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		srv.Allow(installtest.SystemRunning, "root", pub)
		if !rescue {
			return srv, srv.HostKeys(installtest.SystemRunning)
		}
		if _, err := srv.Arm([]string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))}); err != nil {
			t.Fatal(err)
		}
		srv.PowerOff()
		srv.PowerOn()
		for end := time.Now().Add(waitTimeout); srv.System() != installtest.SystemRescue; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the rescue system did not start")
			}
		}
		return srv, srv.HostKeys(installtest.SystemRescue)
	}
	srv, keys := start(installtest.RootInMemory, false)
	inMemory, memoryKeys := start(installtest.RootInMemory, true)
	unsure, unsureKeys := start(installtest.RootUnknown, true)
	its := []string{ssh.FingerprintSHA256(keys[0]), ssh.FingerprintSHA256(keys[1])}
	const older = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	// partly shows one host key and answers no more
	partly := func() func(context.Context, string, string) (net.Conn, error) {
		n := 0
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if n++; n > 1 {
				return nil, errors.New("connection refused")
			}
			return srv.Dial(ctx, network, addr)
		}
	}
	for _, tc := range []struct {
		name                      string
		account, login, confirmed string
		partly                    bool
		// disks: the key shown is known of the system on the disks. notOld: a
		// login saw that one's key, so that another one shown is not its.
		disks, notOld bool
	}{
		{name: "no key"},
		{name: "the account's logins saw it", account: its[1], disks: true, notOld: true},
		{name: "the host's login saw it", account: older, login: its[1], disks: true, notOld: true},
		{name: "a person confirmed it", account: older, confirmed: its[1], disks: true},
		{name: "the first of them", confirmed: its[0], disks: true},
		{name: "the account's logins saw another", account: older, notOld: true},
		{name: "the host's login saw another", login: older, notOld: true},
		{name: "a person confirmed another", confirmed: older},
		{name: "a person confirmed another since", account: older, confirmed: otherHostKey},
		{name: "confirmed and seen", login: older, confirmed: older, notOld: true},
		{name: "one key shown, one confirmed", confirmed: older, partly: true},
		{name: "one key shown, one seen", login: older, partly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &v1alpha1.MeshiHost{Spec: v1alpha1.MeshiHostSpec{ServerID: "2345678"}, Status: v1alpha1.MeshiHostStatus{
				Addresses:  v1alpha1.HostAddresses{IPv4: address},
				Inspection: &v1alpha1.InspectionStatus{HostKey: tc.account, LoginHostKey: tc.login},
			}}
			if tc.confirmed != "" {
				h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: tc.confirmed}
			}
			kept := &keptDisks{knows: func(ssh.PublicKey) bool { return false }, wrote: func() bool { return false }}
			trip := func(at *installtest.Machine, asks bool, keep *keptDisks) *rescueTrip {
				dial := at.Dial
				if tc.partly {
					dial = partly()
				}
				noKey := func(context.Context) (ssh.Signer, error) { return nil, errors.New("no key") }
				tr := &rescueTrip{
					s:    &stepRun{r: &HostReconciler{Options: Options{Dial: dial, Cache: cache}}, host: h, account: acct},
					rec:  &rescueRecord{Power: v1alpha1.PowerOn, Rescue: &install.Checkpoint{}},
					keep: keep, signer: noKey,
				}
				if asks {
					tr.signer = func(context.Context) (ssh.Signer, error) { return signer, nil }
				}
				return tr
			}
			ctx := context.Background()
			// where nobody can ask the system, only its key tells
			want := systemUnknown
			if tc.disks {
				want = systemDisks
			}
			for _, keep := range []*keptDisks{nil, kept} {
				if got, _ := trip(srv, false, keep).look(ctx); got != want {
					t.Errorf("the server runs %v, want %v (the data stays: %v)", got, want, keep != nil)
				}
			}
			if tc.partly {
				return
			}
			for _, keep := range []*keptDisks{nil, kept} {
				tr := trip(srv, true, keep)
				if got, _ := tr.look(ctx); got != systemDisks || (tr.says == "") != tc.disks {
					t.Errorf("asked, the server runs %v, and says %q (the data stays: %v)", got, tr.says, keep != nil)
				}
				for name, at := range map[string]*installtest.Machine{"memory": inMemory, "nothing it can tell": unsure} {
					want := systemInRescue
					if keep != nil && !tc.notOld {
						want = systemUnknown
					}
					if got, _ := trip(at, true, keep).look(ctx); got != want {
						t.Errorf("a system from %s is %v, want %v (the data stays: %v)", name, got, want, keep != nil)
					}
				}
			}
			// once the disks may have been written, a system on them may be the new one
			if got, _ := trip(srv, true, &keptDisks{knows: kept.knows, wrote: func() bool { return true }}).look(ctx); (got == systemDisks) != tc.disks {
				t.Errorf("after the installer, the server runs %v", got)
			}
			if err := trip(srv, false, nil).notDisks(ctx, keys[0]); (err != nil) != tc.disks {
				t.Errorf("notDisks: %v, want an error: %v", err, tc.disks)
			}
			rec := &installRecord{rescueRecord: rescueRecord{Rescue: &install.Checkpoint{Rescue: &install.Rescue{}}}}
			if got := rec.answers(ctx, trip(srv, true, kept), view{open: []int{rescuePort}}); (got.system == systemDisks) != tc.disks {
				t.Errorf("answers %v, want the system on the disks: %v", got.system, tc.disks)
			}
		})
	}
	// a key that a meshi kept as the rescue system's which did not ask
	for _, tc := range []struct {
		name  string
		at    *installtest.Machine
		key   ssh.PublicKey
		asked bool
		want  rescueSystem
	}{
		{"the server's own, not asked", srv, keys[0], false, systemDisks},
		{"the rescue system's, not asked", inMemory, memoryKeys[0], false, systemInRescue},
		{"one that cannot tell, not asked", unsure, unsureKeys[0], false, systemInRescue},
		{"the rescue system's", inMemory, memoryKeys[0], true, systemInRescue},
	} {
		for _, keep := range []*keptDisks{nil, {knows: func(ssh.PublicKey) bool { return false }, wrote: func() bool { return false }}} {
			trip := &rescueTrip{
				s: &stepRun{
					r: &HostReconciler{Options: Options{Dial: tc.at.Dial, Cache: cache}}, account: acct,
					host: &v1alpha1.MeshiHost{Spec: v1alpha1.MeshiHostSpec{ServerID: "2345678"}, Status: v1alpha1.MeshiHostStatus{Addresses: v1alpha1.HostAddresses{IPv4: address}}},
				},
				rec:    &rescueRecord{Asked: tc.asked, Rescue: &install.Checkpoint{HostKeys: install.HostKeys{Rescue: string(ssh.MarshalAuthorizedKey(tc.key))}}},
				signer: func(context.Context) (ssh.Signer, error) { return signer, nil }, keep: keep,
			}
			if got, _ := trip.look(context.Background()); got != tc.want {
				t.Errorf("%s: %v, want %v (the data stays: %v)", tc.name, got, tc.want, keep != nil)
			}
		}
	}
}

// TestKnowServerOwnLogin: the host keys that may take the shutdown are those
// that a login saw, the host's own among them, and not one that a person
// confirmed and no login saw.
func TestKnowServerOwnLogin(t *testing.T) {
	h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Inspection: &v1alpha1.InspectionStatus{HostKey: "account", LoginHostKey: "login"}}}
	h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: "confirmed"}
	rec := installRecord{Way: umpdisks.WayKeep}
	if rec.knowServer(h, ""); !slices.Contains(rec.Keys, "account") || !slices.Contains(rec.Keys, "login") || len(rec.Keys) != 2 {
		t.Errorf("keys %q", rec.Keys)
	}
}

// TestInstalledDropsLoginKey: of an installed system only its own host key
// counts: what the host's login saw of the old one goes.
func TestInstalledDropsLoginKey(t *testing.T) {
	for _, key := range []string{"new", ""} {
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Inspection: &v1alpha1.InspectionStatus{HostKey: "account", LoginHostKey: "login"}}}
		markInstalled(h, "0123456789abcdef", "admin", nil, newSystem{hostKey: key}, "installed", time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC))
		if in := h.Status.Inspection; in.HostKey != key || in.LoginHostKey != "" {
			t.Errorf("inspection %+v, want the host key %q alone", in, key)
		}
	}
}
