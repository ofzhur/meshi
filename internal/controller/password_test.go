// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/secrets"
)

// attempts are the login attempts an SSH server saw from the index on,
// "+" after those it let in.
func attempts(srv *inspecttest.Server, from int) string {
	var out []string
	for _, a := range srv.Attempts()[from:] {
		m := a.Method
		if a.Accepted {
			m += "+"
		}
		out = append(out, m)
	}
	return strings.Join(out, " ")
}

// noSecretIn fails when a value is in the host (status, conditions,
// history, last operation), in the namespace's events or in the audit
// events of its hosts' operations.
func (s *testSuite) noSecretIn(t *testing.T, ns, host string, values ...string) {
	t.Helper()
	h, err := s.getHost(ns, host)
	if err != nil {
		t.Fatal(err)
	}
	var events eventsv1.EventList
	if err := s.c.List(context.Background(), &events, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	var audited []audit.Event
	for _, e := range s.audit.Events() {
		if e.Target != nil && e.Target.Namespace == ns {
			audited = append(audited, e)
		}
	}
	for where, v := range map[string]any{"the host": h, "the events": events, "the audit log": audited} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range values {
			if strings.Contains(string(b), secret) {
				t.Errorf("a password is in %s", where)
			}
		}
	}
}

// waitAddress waits until the sync has written the host's IPv4 address:
// it asks for the first refresh before it writes the listing's status,
// so a settled host may have none for a moment.
func (s *testSuite) waitAddress(t *testing.T, ns, name string) {
	t.Helper()
	s.waitHost(t, ns, name, "an IPv4 address", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Addresses.IPv4 == "" {
			return errors.New("no IPv4 address yet")
		}
		return nil
	})
}

// TestInspectionPassword: an account with a password only. The password
// goes to no server whose host key is not recorded, unless the account
// allows it; then the key it saw is pinned as with a key. A wrong
// password and a changed host key fail, and the password is nowhere.
func TestInspectionPassword(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	const password, wrong = "pw-right-4Ht8Zr1Nm6Q", "pw-wrong-7Kq2Lx9Vw3P"
	sshd.SetPassword(password)
	// a line break at the end of the Secret's value is not the password's
	s.secret(t, ns, "inspection-password", map[string]string{v1alpha1.SSHPassword: password + "\n"})

	servers := []fakehetzner.CloudServer{{
		ID: 52000011, Name: "password-only", Type: "cpx31", Location: "nbg1", IPv4: sshd.Host, IPv6Net: "2001:db8:c2:2::/64", Image: "ubuntu-24.04",
	}}
	s.cloudAccount(t, ns, "cloud-main", servers, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{
			PasswordRef: &v1alpha1.SecretReference{Name: "inspection-password"}, User: "root", Port: int32(sshd.Port),
		}
	})
	s.waitSettled(t, ns, "cloud-main", 1)
	name := cloudHost(52000011)
	s.waitAddress(t, ns, name)
	setOptIn := func(on bool) {
		t.Helper()
		acct, err := s.getAccount(ns, "cloud-main")
		if err != nil {
			t.Fatal(err)
		}
		acct.Spec.Inspection.PasswordToNewHostKey = on
		if err := s.c.Update(context.Background(), acct); err != nil {
			t.Fatal(err)
		}
	}

	// No host key recorded: the password is not sent, nobody is dialed.
	req := s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h := s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "passwordToNewHostKey") {
		t.Errorf("password to an unknown host key: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonHostKeyUnknown); err != nil {
		t.Error(err)
	}
	if in := h.Status.Inspection; in == nil || in.HostKey != "" || h.Status.Hardware != nil && h.Status.Hardware.Source == v1alpha1.HardwareSourceSSH {
		t.Errorf("inspection %+v, hardware %+v", in, h.Status.Hardware)
	}
	if a := attempts(sshd, 0); a != "" {
		t.Errorf("the server saw logins: %s", a)
	}

	// With the account's permission, the first key is trusted and pinned.
	setOptIn(true)
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("inspection with passwordToNewHostKey: %+v", op)
	}
	if in := h.Status.Inspection; in == nil || in.HostKey != sshd.HostKeyFingerprint() {
		t.Errorf("inspection %+v", in)
	}
	if hw := h.Status.Hardware; hw == nil || hw.Source != v1alpha1.HardwareSourceSSH || hw.CPU.Cores != 6 {
		t.Errorf("hardware %+v", hw)
	}
	if a := attempts(sshd, 0); a != "password+" {
		t.Errorf("attempts %q, want password+", a)
	}

	// The recorded key needs no permission.
	setOptIn(false)
	n := len(sshd.Attempts())
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	if h = s.waitOperation(t, ns, name, req); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("inspection with the recorded key: %+v", h.Status.LastOperation)
	}

	// A wrong password: refused, saying so, the password nowhere.
	s.updateSecret(t, ns, "inspection-password", map[string]string{v1alpha1.SSHPassword: wrong})
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server refused the password") {
		t.Errorf("wrong password: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonLoginRefused); err != nil {
		t.Error(err)
	}
	if h.Status.Hardware == nil || h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH {
		t.Errorf("a failed inspection lost the hardware: %+v", h.Status.Hardware)
	}
	if a := attempts(sshd, n+1); a != "password keyboard-interactive" {
		t.Errorf("attempts %q after the wrong password", a)
	}
	// the sync asks for no automatic inspection within the hour after it
	// (as for a host without SSH hardware: one that has it is never due)
	hc := h.DeepCopy()
	hc.Status.Hardware = nil
	done := hc.Status.LastOperation.FinishedAt.Time
	if inspectionDue(hc, done.Add(InspectionRetry/2)) {
		t.Error("an automatic inspection is due right after a refused password")
	}
	if !inspectionDue(hc, done.Add(InspectionRetry+time.Minute)) {
		t.Error("no automatic inspection is due an hour after a refused password")
	}

	// A server that changed its host key gets no password at all.
	s.updateSecret(t, ns, "inspection-password", map[string]string{v1alpha1.SSHPassword: password})
	if err := sshd.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	n = len(sshd.Attempts())
	setOptIn(true)
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonHostKeyMismatch); err != nil {
		t.Error(err)
	}
	if a := attempts(sshd, n); a != "" {
		t.Errorf("a server with another host key saw logins: %s", a)
	}
	s.noSecretIn(t, ns, name, password, wrong)
}

// TestInspectionKeyAndPassword: with both, the key goes first and the
// password only when the server refuses the key.
func TestInspectionKeyAndPassword(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd, err := inspecttest.Start(inspecttest.IntelSATAHDD)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	const password = "pw-both-2Wd5Yt8Gc1K"
	sshd.SetPassword(password)
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})
	s.secret(t, ns, "inspection-password", map[string]string{v1alpha1.SSHPassword: password})
	other, err := inspecttest.Start(inspecttest.IntelSATAHDD)
	if err != nil {
		t.Fatal(err)
	}
	_ = other.Close()
	s.secret(t, ns, "other-key", map[string]string{v1alpha1.SSHPrivateKey: string(other.ClientKeyPEM)})

	servers := []fakehetzner.CloudServer{{
		ID: 52000021, Name: "key-and-password", Type: "cpx31", Location: "nbg1", IPv4: sshd.Host, IPv6Net: "2001:db8:c2:3::/64", Image: "ubuntu-24.04",
	}}
	s.cloudAccount(t, ns, "cloud-main", servers, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{
			SSHKeyRef:   &v1alpha1.SecretReference{Name: "inspection-key"},
			PasswordRef: &v1alpha1.SecretReference{Name: "inspection-password"},
			User:        "root", Port: int32(sshd.Port),
		}
	})
	s.waitSettled(t, ns, "cloud-main", 1)
	name := cloudHost(52000021)
	s.waitAddress(t, ns, name)

	// The key goes first and is taken: no password.
	req := s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h := s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("inspection: %+v", op)
	}
	if a := attempts(sshd, 0); a != "publickey+" {
		t.Errorf("attempts %q, want the key alone", a)
	}

	// A key the server refuses: the password follows, to the recorded key.
	acct, err := s.getAccount(ns, "cloud-main")
	if err != nil {
		t.Fatal(err)
	}
	acct.Spec.Inspection.SSHKeyRef.Name = "other-key"
	if err := s.c.Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	n := len(sshd.Attempts())
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("inspection with a refused key: %+v", op)
	}
	if a := attempts(sshd, n); a != "publickey password+" {
		t.Errorf("attempts %q, want the key, then the password", a)
	}

	// No host key recorded (cleared, as after a reinstall), no
	// permission: the key is refused and the password not sent. The
	// account change above starts a sync that can write the host's status
	// meanwhile, so the write is made on a fresh copy and made again on a
	// conflict.
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh, err := s.getHost(ns, name)
		if err != nil {
			return err
		}
		fresh.Status.Inspection.HostKey = ""
		return s.c.Status().Update(context.Background(), fresh)
	}); err != nil {
		t.Fatal(err)
	}
	n = len(sshd.Attempts())
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "the server refused the key") ||
		!strings.Contains(op.Message, "the password was not sent") {
		t.Errorf("refused key, no recorded host key: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonLoginRefused); err != nil {
		t.Error(err)
	}
	if a := attempts(sshd, n); a != "publickey" {
		t.Errorf("attempts %q, want the key alone", a)
	}

	// A password Secret that meshi writes for itself is refused before
	// any login, as a key Secret is.
	var sec corev1.Secret
	if err := s.c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "inspection-password"}, &sec); err != nil {
		t.Fatal(err)
	}
	sec.Labels = map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}
	if err := s.c.Update(context.Background(), &sec); err != nil {
		t.Fatal(err)
	}
	n = len(sshd.Attempts())
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "system-secret") {
		t.Errorf("inspection with a system Secret's password: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ispclient.ReasonSecretNotAllowed); err != nil {
		t.Error(err)
	}
	if a := attempts(sshd, n); a != "" {
		t.Errorf("the server saw logins with a system Secret's password: %s", a)
	}

	// Nor does an account's ISP credentials Secret (a Robot user's holds
	// a password): its value would go in clear to every server.
	s.cloudAccount(t, ns, "cloud-other", []fakehetzner.CloudServer{}, nil)
	acct, err = s.getAccount(ns, "cloud-main")
	if err != nil {
		t.Fatal(err)
	}
	acct.Spec.Inspection.PasswordRef.Name = "cloud-other-credentials"
	if err := s.c.Update(context.Background(), acct); err != nil {
		t.Fatal(err)
	}
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "holds the ISP credentials of account cloud-other") {
		t.Errorf("inspection with an account's credentials as the password: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ispclient.ReasonSecretNotAllowed); err != nil {
		t.Error(err)
	}
	if a := attempts(sshd, n); a != "" {
		t.Errorf("the server saw logins with an account's credentials: %s", a)
	}
	s.noSecretIn(t, ns, name, password, "cloud-token-meshitest")
}
