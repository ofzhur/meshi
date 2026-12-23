// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// The passwords of these tests, to look for in everything that meshi
// writes: a server's own, one that the server does not take, and that of
// the account.
const (
	ownPassword     = "own-password-planted-5Yq8"
	wrongPassword   = "wrong-password-planted-7Tb2"
	accountPassword = "account-password-planted-2Kd7"
)

// otherHostKey is the fingerprint of no server's host key.
var otherHostKey = "SHA256:" + strings.Repeat("A", 43)

// giveLogin gives a host a login of its own, as the API stores one: the
// host first, and what the login goes with into its Secret then.
func (s *testSuite) giveLogin(t *testing.T, key types.NamespacedName, l v1alpha1.HostLogin, credential string) {
	t.Helper()
	ctx := context.Background()
	h, err := s.getHost(key.Namespace, key.Name)
	if err != nil {
		t.Fatal(err)
	}
	have, err := hostlogin.Read(ctx, s.c, h)
	if err != nil {
		t.Fatal(err)
	}
	s.changeHost(t, key.Namespace, key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = l.DeepCopy() })
	if h, err = s.getHost(key.Namespace, key.Name); err == nil {
		err = hostlogin.Put(ctx, s.c, h, have, []byte(credential))
	}
	if err != nil {
		t.Fatalf("storing the login's Secret: %v", err)
	}
}

// loginByHand makes the Secret of a host's login as somebody does who sets
// the login with kubectl.
func (s *testSuite) loginByHand(t *testing.T, key types.NamespacedName, l v1alpha1.HostLogin, password string) {
	t.Helper()
	s.secret(t, key.Namespace, v1alpha1.HostLoginSecretName(key.Name), map[string]string{
		v1alpha1.SSHPassword: password, v1alpha1.LoginSecretLogin: v1alpha1.LoginText(&l),
	})
	s.changeHost(t, key.Namespace, key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = l.DeepCopy() })
}

// hasLoginSecret says whether the Secret of a host's login is there.
func (s *testSuite) hasLoginSecret(t *testing.T, key types.NamespacedName) bool {
	t.Helper()
	sec, err := hostlogin.Read(context.Background(), s.c, &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}})
	if err != nil {
		t.Fatal(err)
	}
	return sec != nil
}

// expectLogin checks whether the host has its login and that login its
// Secret.
func (d *directHost) expectLogin(login, secret bool) {
	d.t.Helper()
	if got := d.host().Spec.Login != nil; got != login {
		d.t.Errorf("the host has a login of its own: %v, want %v", got, login)
	}
	if got := d.s.hasLoginSecret(d.t, d.key); got != secret {
		d.t.Errorf("the login's Secret is there: %v, want %v", got, secret)
	}
}

// expectNowhere looks for secrets in what meshi wrote: the host, what was
// on its disks, the audit log and the events.
func (d *directHost) expectNowhere(secrets ...string) {
	d.t.Helper()
	raw, err := json.Marshal([]any{d.host(), d.s.hostDisks(d.t, d.key), d.audit.Events(), drain(d.events)})
	if err != nil {
		d.t.Fatal(err)
	}
	for i, secret := range secrets {
		if strings.Contains(string(raw), secret) {
			d.t.Errorf("secret %d shows in what meshi wrote", i)
		}
	}
}

// watchTargets keeps what each login of the host controller was to go to
// and with what.
func (d *lookHost) watchTargets() func() []inspect.Target {
	d.t.Helper()
	var mu sync.Mutex
	var targets []inspect.Target
	d.options = func(o *Options) {
		o.Inspect = func(ctx context.Context, t inspect.Target) (*inspect.Result, error) {
			mu.Lock()
			targets = append(targets, t)
			mu.Unlock()
			return inspect.Run(ctx, t)
		}
	}
	d.restart()
	return func() []inspect.Target {
		mu.Lock()
		defer mu.Unlock()
		return targets
	}
}

// askFor runs an action to its end, whatever that is.
func (d *lookHost) askFor(action string) *v1alpha1.MeshiHost {
	d.t.Helper()
	d.action = action
	d.clock.Add(time.Minute)
	req := d.request(false)
	d.reconcile()
	h := d.host()
	if op := h.Status.LastOperation; op == nil || op.ID != req.ID || !isFinal(op.State) {
		d.t.Fatalf("%s: %+v", action, op)
	}
	return h
}

// TestHostLogin: a host with a login of its own is logged in to with that
// one, as a whole: its user and port, its password or key, and the host key
// confirmed for it. The account's SSH settings do not count, but for its
// key, and its password goes nowhere. What does not fit sends nothing.
func TestHostLogin(t *testing.T) {
	s := needSuite(t)
	noSettings := func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }
	password := v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword}
	for _, tc := range []struct {
		name string
		// account changes the account, which has a key that the server
		// takes, a password, and lets that go to a new host key.
		account func(*v1alpha1.MeshiAccount)
		// login goes to the server's host key and port where it names none;
		// anyKey: it names no host key.
		login  v1alpha1.HostLogin
		anyKey bool
		// credential is the login's password, or "own" and "other" for the
		// key that the server takes and one that it does not.
		credential string
		// broken breaks the account's key; past changes the host's login
		// after that, past the API.
		broken string
		past   func(d *lookHost, h *v1alpha1.MeshiHost)
		action string
		// attempts are what the server saw; message and reason are of a
		// login that failed, "" for one that went through.
		attempts, message, reason string
	}{
		{name: "a password, an account without SSH settings", account: noSettings, login: password, credential: ownPassword, attempts: "password+"},
		{name: "the account's key goes first", login: password, credential: ownPassword, attempts: "publickey+"},
		{name: "a password after the account's key", login: password, credential: ownPassword, broken: "refused", attempts: "publickey password+"},
		{name: "a password without the account's key, which cannot be read", login: password, credential: ownPassword, broken: "unreadable", attempts: "password+"},
		{
			name: "a wrong password", account: noSettings, login: password, credential: wrongPassword,
			attempts: "password keyboard-interactive", message: "the server refused the password", reason: ReasonLoginRefused,
		},
		{
			name: "a password for another host key", login: v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey}, credential: ownPassword,
			message: "this host's login was set for " + otherHostKey, reason: ReasonHostKeyMismatch,
		},
		{name: "a key of its own", broken: "refused", login: v1alpha1.HostLogin{Auth: v1alpha1.LoginKey}, credential: "own", anyKey: true, attempts: "publickey+"},
		{
			name: "a key that the server refuses", login: v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "debian"}, credential: "other", action: v1alpha1.ActionAcquire,
			attempts: "publickey", message: "the server does not take the private key of this host's login for debian: set the login again", reason: ReasonLoginRefused,
		},
		{
			name: "the account's key for another user and port", login: v1alpha1.HostLogin{User: "debian"}, anyKey: true,
			account:  func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port, a.Spec.Inspection.User = 1, "nobody" },
			attempts: "publickey+",
		},
		{
			name: "the account's key, which the server refuses", login: v1alpha1.HostLogin{User: "debian"}, broken: "refused", action: v1alpha1.ActionAcquire,
			attempts: "publickey", message: "add the account's public key (on the account's card) to debian's authorized_keys", reason: ReasonLoginRefused,
		},
		{
			name: "the account's key, which cannot be read", login: v1alpha1.HostLogin{}, broken: "unreadable",
			message: "is no usable private key", reason: ReasonInspectionFailed,
		},
		{
			name: "the account's key, and it has none", login: v1alpha1.HostLogin{}, account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef = nil },
			message: "the host's login uses the account's key, and the account has none", reason: ReasonInspectionFailed,
		},
		{
			name: "the port changed past the API", account: noSettings, login: v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, Port: 2222}, credential: ownPassword,
			past:    func(d *lookHost, h *v1alpha1.MeshiHost) { h.Spec.Login.Port = int32(d.sshd.Port) },
			message: "-login is not for this login: set the login again", reason: ReasonInspectionFailed,
		},
		{
			name: "the host key changed past the API", account: noSettings, login: v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey}, credential: ownPassword,
			past:    func(d *lookHost, h *v1alpha1.MeshiHost) { h.Spec.Login.HostKey = d.sshd.HostKeyFingerprint() },
			message: "-login is not for this login: set the login again", reason: ReasonInspectionFailed,
		},
		{
			name: "no Secret", account: noSettings, login: password,
			message: "-login of this host's login is not there: set the login again", reason: ReasonInspectionFailed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.lookHost(t)
			targets := d.watchTargets()
			d.sshd.SetPassword(ownPassword)
			other := startSSH(t, "")
			s.secret(t, d.key.Namespace, "disks-password", map[string]string{v1alpha1.SSHPassword: accountPassword})
			s.changeAccount(t, d.key.Namespace, "disks", func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection.PasswordRef, a.Spec.Inspection.PasswordToNewHostKey = &v1alpha1.SecretReference{Name: "disks-password"}, true
				if tc.account != nil {
					tc.account(a)
				}
			})
			if key := map[string]string{"refused": string(other.ClientKeyPEM), "unreadable": "no key"}[tc.broken]; key != "" {
				s.updateSecret(t, d.key.Namespace, "disks-ssh", map[string]string{v1alpha1.SSHPrivateKey: key})
			}
			login := tc.login
			if login.Port == 0 {
				login.Port = int32(d.sshd.Port)
			}
			if login.HostKey == "" && !tc.anyKey {
				login.HostKey = d.sshd.HostKeyFingerprint()
			}
			credential := tc.credential
			switch credential {
			case "":
				d.s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = &login })
			case "own":
				credential = string(d.sshd.ClientKeyPEM)
			case "other":
				credential = string(other.ClientKeyPEM)
			}
			if credential != "" {
				s.giveLogin(t, d.key, login, credential)
			}
			if tc.past != nil {
				s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { tc.past(d, h) })
			}
			action := tc.action
			if action == "" {
				action = v1alpha1.ActionInspect
			}
			h := d.askFor(action)
			op, in := h.Status.LastOperation, h.Status.Inspection
			if got := attempts(d.sshd, 0); got != tc.attempts {
				t.Errorf("the server saw %q, want %q (%s)", got, tc.attempts, op.Message)
			}
			if in == nil || in.HostKey != "" {
				t.Errorf("the account's login recorded a host key: %+v", in)
			}
			want := d.sshd.HostKeyFingerprint()
			if tc.message != "" {
				want = ""
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.message) {
					t.Errorf("%s: %s, want %q", op.State, op.Message, tc.message)
				}
				if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, tc.reason); err != nil {
					t.Error(err)
				}
			} else if op.State != v1alpha1.OperationSucceeded {
				t.Errorf("%s: %s", op.State, op.Message)
			}
			if in != nil && in.LoginHostKey != want {
				t.Errorf("the host's login saw %q, want %q", in.LoginHostKey, want)
			}
			for _, target := range targets() {
				user := login.User
				if user == "" {
					user = "root"
				}
				if target.User != user || target.Port != int(login.Port) || target.Password == accountPassword || target.PasswordToNewHostKey {
					t.Errorf("logged in as %s on port %d, with the account's password: %v, which may go to a new host key: %v",
						target.User, target.Port, target.Password == accountPassword, target.PasswordToNewHostKey)
				}
			}
			secrets := []string{ownPassword, wrongPassword, accountPassword}
			for _, pem := range [][]byte{d.sshd.ClientKeyPEM, other.ClientKeyPEM} {
				secrets = append(secrets, strings.Split(string(pem), "\n")[2])
			}
			d.expectNowhere(secrets...)
		})
	}
}

// TestHostLoginSentBack: a server whose host has a login of its own may know
// the account's password all the same, which that login does not send. Where
// the server says it, meshi writes it nowhere, and neither does it where nobody
// can tell: without the account's password it does not log in.
func TestHostLoginSentBack(t *testing.T) {
	s := needSuite(t)
	const model = "SAMSUNG MZVL2512HCJQ-00B00"
	for _, auth := range []string{v1alpha1.LoginPassword, v1alpha1.LoginKey, v1alpha1.LoginAccountKey} {
		t.Run(auth, func(t *testing.T) {
			t.Parallel()
			d := s.lookHost(t)
			d.sshd.SetPassword(ownPassword)
			s.secret(t, d.key.Namespace, "disks-password", map[string]string{v1alpha1.SSHPassword: accountPassword})
			s.changeAccount(t, d.key.Namespace, "disks", func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: "disks-password"}
				if auth == v1alpha1.LoginPassword {
					a.Spec.Inspection.SSHKeyRef = nil // the host's password goes out
				}
			})
			login := v1alpha1.HostLogin{Auth: auth, Port: int32(d.sshd.Port), HostKey: d.sshd.HostKeyFingerprint()}
			switch auth {
			case v1alpha1.LoginPassword:
				s.giveLogin(t, d.key, login, ownPassword)
			case v1alpha1.LoginKey:
				s.giveLogin(t, d.key, login, string(d.sshd.ClientKeyPEM))
			default:
				s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = &login })
			}
			fails := func(message string) {
				t.Helper()
				if op := d.askFor(v1alpha1.ActionInspect).Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, message) {
					t.Errorf("%s: %s, want %q", op.State, op.Message, message)
				}
				d.expectNowhere(ownPassword, accountPassword)
			}
			d.sshd.SetOutput("", 1)
			d.sshd.SetStderr("sh: " + accountPassword + ": not found\n")
			fails("Process exited with status 1; meshi leaves out what the server said: it may know a password that this login does not send")
			d.sshd.SetStderr("")
			d.sshd.SetOutput(strings.ReplaceAll(inspecttest.AcquireAMDRyzenNVMe, model, accountPassword), 0)
			fails("the server's answer holds the password; meshi records none of it")

			d.sshd.SetOutput(inspecttest.AcquireAMDRyzenNVMe, 0)
			d.sshd.SetDisks(ofMachine(strings.ReplaceAll(inspecttest.DisksOldSystem, strings.ReplaceAll(model, " ", `\040`), accountPassword)))
			h := d.askFor(v1alpha1.ActionInspect)
			if op, disks := h.Status.LastOperation, h.Status.Disks; op.State != v1alpha1.OperationSucceeded || disks == nil || !strings.Contains(disks.Reason, "holds the password") {
				t.Errorf("%s: %s, disks %+v", op.State, op.Message, disks)
			}
			d.expectNowhere(ownPassword, accountPassword)

			seen := len(d.sshd.Attempts())
			s.updateSecret(t, d.key.Namespace, "disks-password", map[string]string{"another": "value"})
			fails("the account's password could not be read, so meshi could not tell whether the server's answer holds it: the inspection secret ")
			if got := attempts(d.sshd, seen); got != "" {
				t.Errorf("the server saw %q", got)
			}
		})
	}
}

// TestHostLoginAccountPassword: a login of a host's own, set and removed
// again, does not say where the account's password goes. That password goes
// to the host key that the account's login recorded, and what the host's own
// login saw does not stand in for it.
func TestHostLoginAccountPassword(t *testing.T) {
	s := needSuite(t)
	for name, recorded := range map[string]string{"no recorded key": "", "another recorded key": otherHostKey} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.lookHost(t)
			s.secret(t, d.key.Namespace, "disks-password", map[string]string{v1alpha1.SSHPassword: accountPassword})
			s.changeAccount(t, d.key.Namespace, "disks", func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection.SSHKeyRef, a.Spec.Inspection.PasswordRef = nil, &v1alpha1.SecretReference{Name: "disks-password"}
			})
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: recorded} })

			d.sshd.SetPassword(ownPassword)
			s.giveLogin(t, d.key, v1alpha1.HostLogin{
				Auth: v1alpha1.LoginPassword, Port: int32(d.sshd.Port), HostKey: d.sshd.HostKeyFingerprint(),
			}, ownPassword)
			h := d.askFor(v1alpha1.ActionInspect)
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || attempts(d.sshd, 0) != "password+" {
				t.Fatalf("with the host's own login: %s, the server saw %q", op.Message, attempts(d.sshd, 0))
			}
			if in := h.Status.Inspection; in.HostKey != recorded || in.LoginHostKey != d.sshd.HostKeyFingerprint() {
				t.Errorf("inspection %+v", in)
			}

			// the server would take the account's password now
			d.sshd.SetPassword(accountPassword)
			s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = nil })
			d.reconcile()
			d.expectLogin(false, false)
			reason := map[bool]string{true: ReasonHostKeyUnknown, false: ReasonHostKeyMismatch}[recorded == ""]
			h = d.askFor(v1alpha1.ActionInspect)
			if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, reason); err != nil {
				t.Errorf("without the host's own login: %v (%s)", err, h.Status.LastOperation.Message)
			}
			if got := attempts(d.sshd, 1); got != "" {
				t.Errorf("the server saw the account's login: %s", got)
			}
			if in := h.Status.Inspection; in.HostKey != recorded {
				t.Errorf("inspection %+v", in)
			}

			// once the account's login went through, it alone counts
			d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = d.sshd.HostKeyFingerprint() })
			h = d.askFor(v1alpha1.ActionInspect)
			if in := h.Status.Inspection; h.Status.LastOperation.State != v1alpha1.OperationSucceeded || in.HostKey != d.sshd.HostKeyFingerprint() || in.LoginHostKey != "" {
				t.Errorf("%s: inspection %+v", h.Status.LastOperation.Message, in)
			}
			d.expectNowhere(ownPassword, accountPassword)
		})
	}
}

// setStatus changes the host's status, as a controller does.
func (d *directHost) setStatus(mutate func(*v1alpha1.MeshiHost)) {
	d.t.Helper()
	if err := patchStatus(context.Background(), patcher{c: d.s.c, reader: d.s.c}, d.host(), mutate); err != nil {
		d.t.Fatal(err)
	}
}

// TestHostLoginAcquires: with a login of its own, a host is acquired by
// itself although its account has no SSH settings. What it waits for changes
// with the login, without a sync. From then on its password goes to that
// server's host key and to no other.
func TestHostLoginAcquires(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd := startSSH(t, inspecttest.AcquireCloudVM)
	sshd.SetDisks(inspecttest.DisksEmptyRunning)
	sshd.SetPassword(ownPassword)
	s.cloudAccount(t, ns, "cloud-main", []fakehetzner.CloudServer{
		{ID: 53000031, Name: "node-1", Type: "cx22", Location: "nbg1", IPv4: sshd.Host, Image: "debian-12"},
	}, func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true} })
	s.waitSettled(t, ns, "cloud-main", 1)
	key := types.NamespacedName{Namespace: ns, Name: cloudHost(53000031)}
	waiting := func(what string) {
		t.Helper()
		s.waitHost(t, ns, key.Name, "waiting: "+what, func(h *v1alpha1.MeshiHost) error {
			if c := v1alpha1.AcquiredCondition(h); c == nil || c.Reason != v1alpha1.AcquiredWaiting || c.Message != what || h.Status.Addresses.IPv4 == "" {
				return fmt.Errorf("condition %+v", c)
			}
			return nil
		})
	}
	const none = "the account has no SSH settings: give it a key or a password, enter this server's own login, or accept the host"
	waiting(none)
	s.changeHost(t, ns, key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = &v1alpha1.HostLogin{} })
	waiting("the host's login uses the account's key, and the account has none")
	s.changeHost(t, ns, key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = nil })
	waiting(none)
	s.giveLogin(t, key, v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, Port: int32(sshd.Port), HostKey: sshd.HostKeyFingerprint()}, ownPassword)
	waiting("meshi logs in to it by itself, at most 2 hosts of the account at a time")

	s.syncUntilAcquiring(t, ns, "cloud-main")
	h := s.waitHost(t, ns, key.Name, "acquired", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredAcquired {
			return fmt.Errorf("phase %s, condition %+v, last operation %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h), h.Status.LastOperation)
		}
		return nil
	})
	if got, in := attempts(sshd, 0), h.Status.Inspection; got != "password+" || in.HostKey != "" || in.LoginHostKey != sshd.HostKeyFingerprint() {
		t.Errorf("the server saw %q, inspection %+v", got, in)
	}

	if err := sshd.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	req := s.requestOperation(t, ns, key.Name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, key.Name, req)
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonHostKeyMismatch); err != nil {
		t.Error(err)
	}
	if got := attempts(sshd, 1); got != "" {
		t.Errorf("a server with another host key saw %q", got)
	}
	s.noSecretIn(t, ns, key.Name, ownPassword)
}

// TestHostLoginArchived: archiving a host removes its own login and the
// login's Secret, through the API and with kubectl alike; a Secret that
// somebody made stays. A Secret that is left of a login goes once meshi
// starts.
func TestHostLoginArchived(t *testing.T) {
	s := needSuite(t)
	archive := func(h *v1alpha1.MeshiHost) {
		h.Spec.Archive = &v1alpha1.HostArchive{Reason: "returned", ArchivedBy: "admin", ArchivedAt: metav1.Now().Rfc3339Copy()}
	}
	login := v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey}
	for _, tc := range []struct {
		name   string
		byHand bool
		change func(*v1alpha1.MeshiHost)
		// login and secret say what stays.
		login, secret bool
	}{
		{name: "through the API", change: func(h *v1alpha1.MeshiHost) { archive(h); h.Spec.Login = nil }},
		{name: "with kubectl", change: archive},
		{name: "a Secret made by hand", byHand: true, change: archive, secret: true},
		{name: "the login removed with kubectl", change: func(h *v1alpha1.MeshiHost) { h.Spec.Login = nil }},
		{name: "the login is still there", change: func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = true }, login: true, secret: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.stepsHost(t, true, nil)
			if tc.byHand {
				s.loginByHand(t, d.key, login, ownPassword)
			} else {
				s.giveLogin(t, d.key, login, ownPassword)
			}
			d.reconcile()
			d.expectLogin(true, true)
			s.changeHost(t, d.key.Namespace, d.key.Name, tc.change)
			// a meshi that starts: it looks at each host once
			d.restart()
			d.reconcile()
			d.expectLogin(tc.login, tc.secret)
			if archived := d.host().Spec.Archive != nil; archived != (d.host().Status.Phase == v1alpha1.HostArchived) {
				t.Errorf("phase %s", d.host().Status.Phase)
			}
		})
	}
}

// TestTidyLoginFails: a Secret that meshi may not delete holds up neither
// the host's phase nor an operation; meshi tries again.
func TestTidyLoginFails(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	refused := errors.New("secrets is forbidden")
	fail := true
	d.c = interceptor.NewClient(s.c.(client.WithWatch), interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.Secret); ok && fail {
				return refused
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	d.restart()
	s.giveLogin(t, d.key, v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey}, ownPassword)
	s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login, h.Spec.Maintenance = nil, true })
	if _, err := d.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: d.key}); !errors.Is(err, refused) {
		t.Errorf("reconcile: %v, want the error of the delete", err)
	}
	if h := d.host(); h.Status.Phase != v1alpha1.HostMaintenance {
		t.Errorf("phase %s", h.Status.Phase)
	}
	s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false })
	d.do(v1alpha1.ActionInspect)
	d.expectLogin(false, true)
	fail = false
	d.reconcile()
	d.expectLogin(false, false)
}

// TestWaitingChangesWithLogin: what a host waits for is worked out again at
// every look at it, while its account's acquisition is on.
func TestWaitingChangesWithLogin(t *testing.T) {
	g := newGate(t, []int{101}, func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection = nil }, nil)
	g.discover(101)
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "the account has no SSH settings")
	login := func(l *v1alpha1.HostLogin) {
		t.Helper()
		g.changeHost(101, func(h *v1alpha1.MeshiHost) { h.Spec.Login = l })
		g.run(101)
	}
	login(&v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey})
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "meshi logs in to it by itself")
	login(nil)
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "the account has no SSH settings")
	g.setAcquisition(false)
	login(&v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey})
	g.want(101, v1alpha1.HostPending, v1alpha1.AcquiredWaiting, "the account has no SSH settings")
}

// TestQueueTidyFails: a host whose login left a Secret that meshi may not
// delete keeps no place in the queue of the acquisitions: its request is
// withdrawn, and the next host is asked, although the look at it fails.
func TestQueueTidyFails(t *testing.T) {
	g := newGate(t, []int{101, 102}, nil, func(o *Options) { o.MaxAutomaticOperationsPerAccount = 1 })
	g.discover(101, 102)
	g.sync()
	h := g.host(101)
	h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey}
	if err := hostlogin.Put(context.Background(), g.c, h, nil, []byte(ownPassword)); err != nil {
		t.Fatal(err)
	}
	g.failSecrets = true
	// not due again meanwhile
	g.setHost(101, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerUnknown })
	g.changeHost(101, func(h *v1alpha1.MeshiHost) { delete(h.Annotations, v1alpha1.AnnotationOperation) })
	if _, err := g.hosts.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h)}); err == nil {
		t.Error("the Secret was deleted")
	}
	if got := g.underWay()["cloud-main"]; !slices.Equal(got, []string{cloudHost(102)}) {
		t.Errorf("under way %v, want %d", got, 102)
	}
}

// TestAccountUsesHostLogin: an account does not log in with the Secret of a
// host's login, as its password, its key or its ISP credentials, whoever
// wrote the account.
func TestAccountUsesHostLogin(t *testing.T) {
	s := needSuite(t)
	d := s.lookHost(t)
	d.sshd.SetPassword(ownPassword)
	s.giveLogin(t, d.key, v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: otherHostKey}, ownPassword)
	// the login of another host of the account; this one has none
	other := v1alpha1.HostLoginSecretName(d.key.Name)
	s.changeSecret(t, d.key.Namespace, other, func(sec *corev1.Secret) {
		sec.OwnerReferences = nil
		sec.Labels[v1alpha1.LabelHost] = "disks-1"
	})
	s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.Login = nil })
	for name, mutate := range map[string]func(*v1alpha1.MeshiAccount){
		"password": func(a *v1alpha1.MeshiAccount) {
			a.Spec.Inspection.SSHKeyRef, a.Spec.Inspection.PasswordRef, a.Spec.Inspection.PasswordToNewHostKey = nil, &v1alpha1.SecretReference{Name: other}, true
		},
		"key": func(a *v1alpha1.MeshiAccount) {
			a.Spec.Inspection.SSHKeyRef, a.Spec.Inspection.PasswordRef = &v1alpha1.SecretReference{Name: other}, nil
		},
	} {
		s.changeAccount(t, d.key.Namespace, "disks", mutate)
		h := d.askFor(v1alpha1.ActionInspect)
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "it is the Secret of a host's own login") {
			t.Errorf("%s: %s: %s", name, op.State, op.Message)
		}
		if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ispclient.ReasonSecretNotAllowed); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := attempts(d.sshd, 0); got != "" {
		t.Errorf("the server saw %q", got)
	}
	if !s.hasLoginSecret(t, d.key) {
		t.Error("a Secret that is not this host's was deleted")
	}
	d.expectNowhere(ownPassword)
}

// TestHostLoginNeedsHostKey: a password without a host key that somebody
// confirmed for it goes nowhere. The API and the CRD refuse such a login; this
// is what stands behind them.
func TestHostLoginNeedsHostKey(t *testing.T) {
	h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{
		Addresses: v1alpha1.HostAddresses{IPv4: "192.0.2.11"}, Inspection: &v1alpha1.InspectionStatus{HostKey: otherHostKey, LoginHostKey: otherHostKey},
	}}
	h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword}
	acct := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Inspection: &v1alpha1.InspectionSpec{PasswordToNewHostKey: true}}}
	// without a reader, a read of the Secret would fail the test
	if _, err := new(HostReconciler).loginTarget(context.Background(), h, acct, inspect.ModeInspect); !errors.Is(err, inspect.ErrPasswordNeedsHostKey) {
		t.Errorf("got %v", err)
	}
}

// TestLoginRecord: which host keys a login leaves in the host's status.
func TestLoginRecord(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		was       *v1alpha1.InspectionStatus
		login     login
		want, own string
	}{
		{"the account's first", nil, login{hostKey: "new"}, "new", ""},
		{"the host's first", nil, login{hostKey: "new", own: true}, "", "new"},
		{"the account's, after the host's", &v1alpha1.InspectionStatus{HostKey: "a", LoginHostKey: "b", LastError: "x"}, login{hostKey: "new"}, "new", ""},
		{"the host's, after the account's", &v1alpha1.InspectionStatus{HostKey: "a", LoginHostKey: "b"}, login{hostKey: "new", own: true}, "a", "new"},
		{"a rescue system's", &v1alpha1.InspectionStatus{HostKey: "a", LoginHostKey: "b"}, login{}, "a", "b"},
	} {
		h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{Inspection: tc.was}}
		tc.login.hw, tc.login.at = &v1alpha1.HostHardware{}, at
		tc.login.record(h)
		want := &v1alpha1.InspectionStatus{HostKey: tc.want, LoginHostKey: tc.own, LastInspected: ptrTime(at)}
		if !reflect.DeepEqual(h.Status.Inspection, want) {
			t.Errorf("%s: %+v, want %+v", tc.name, h.Status.Inspection, want)
		}
	}
}
