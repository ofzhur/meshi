// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// testKey is a new key of meshi's for an account: its private and its
// public half.
func testKey(t *testing.T, ns, account string) ([]byte, ssh.PublicKey) {
	t.Helper()
	priv, pub, err := sshkey.Generate(ns, account)
	if err != nil {
		t.Fatal(err)
	}
	return priv, pub
}

// managedLabels are the labels the API puts on the Secrets it makes for
// an account.
func managedLabels(account string) map[string]string {
	return map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelAccount: account}
}

// keySecret creates or replaces a key Secret: its data and labels.
func (s *testSuite) keySecret(t *testing.T, ns, name string, data map[string][]byte, labels map[string]string) {
	t.Helper()
	ctx := context.Background()
	var sec corev1.Secret
	err := s.c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &sec)
	if err != nil {
		sec = corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels}, Data: data}
		if err := s.c.Create(ctx, &sec); err != nil {
			t.Fatalf("creating secret %s: %v", name, err)
		}
		return
	}
	s.changeSecret(t, ns, name, func(sec *corev1.Secret) { sec.Labels, sec.Data = labels, data })
}

// annotateKey sets the account's ssh-key annotation, as the API does
// when it writes a key.
func (s *testSuite) annotateKey(t *testing.T, ns, name, value string) {
	t.Helper()
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, v1alpha1.AnnotationSSHKey, value)
	if err := s.c.Patch(context.Background(), acct, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		t.Fatalf("annotating account %s: %v", name, err)
	}
}

// waitSSH waits until the account's status.ssh is want (nil: absent).
func (s *testSuite) waitSSH(t *testing.T, ns, name string, want *v1alpha1.AccountSSH) *v1alpha1.MeshiAccount {
	t.Helper()
	what := "no status.ssh"
	if want != nil {
		what = fmt.Sprintf("status.ssh %+v", *want)
	}
	return s.waitAccount(t, ns, name, what, func(a *v1alpha1.MeshiAccount) error {
		got := a.Status.SSH
		switch {
		case want == nil && got == nil:
			return nil
		case want == nil || got == nil || *got != *want:
			return fmt.Errorf("status.ssh %+v", got)
		}
		return nil
	})
}

// sshOf is the status.ssh of a key.
func sshOf(pub ssh.PublicKey, ns, account string, generated bool) *v1alpha1.AccountSSH {
	d := sshkey.Describe(pub, ns, account)
	return &v1alpha1.AccountSSH{PublicKey: d.Line, FingerprintSHA256: d.SHA256, FingerprintMD5: d.MD5, Generated: generated}
}

// syncFields are the fields of an account's status that syncs write.
func syncFields(a *v1alpha1.MeshiAccount) string {
	st := a.Status.DeepCopy()
	st.SSH = nil
	b, _ := json.Marshal(st)
	return string(b)
}

// TestAccountSSHStatus: the sync worker shows the public half of the
// account's key in status.ssh: a key meshi made as generated, a pasted
// one or one changed with kubectl as given. A new key the API writes
// shows at once (its annotation wakes the account), with no sync and no
// request to the ISP.
func TestAccountSSHStatus(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	priv1, pub1 := testKey(t, ns, "robot-main")
	s.keySecret(t, ns, "robot-main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv1}, managedLabels("robot-main"))
	robot := s.robotAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) {
		a.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: sshkey.Annotation(true, pub1)}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
	})
	s.waitSettled(t, ns, "robot-main", 10)
	s.waitAccount(t, ns, "robot-main", "synced", func(a *v1alpha1.MeshiAccount) error {
		return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced)
	})
	acct := s.waitSSH(t, ns, "robot-main", sshOf(pub1, ns, "robot-main", true))
	if !strings.HasSuffix(acct.Status.SSH.PublicKey, " meshi:"+ns+"/robot-main") {
		t.Errorf("public key %q", acct.Status.SSH.PublicKey)
	}
	before, requests := syncFields(acct), robot.TotalRequests()

	// A new key, as the API writes it: the Secret, then the annotation.
	priv2, pub2 := testKey(t, ns, "robot-main")
	s.keySecret(t, ns, "robot-main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv2}, managedLabels("robot-main"))
	s.annotateKey(t, ns, "robot-main", sshkey.Annotation(true, pub2))
	acct = s.waitSSH(t, ns, "robot-main", sshOf(pub2, ns, "robot-main", true))
	if after := syncFields(acct); after != before {
		t.Errorf("a new key changed the sync fields:\n%s\n%s", before, after)
	}

	// A pasted key is given.
	pasted, err := ssh.MarshalPrivateKey(ed25519.NewKeyFromSeed([]byte(strings.Repeat("p", 32))), "pasted")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(pem.EncodeToMemory(pasted))
	if err != nil {
		t.Fatal(err)
	}
	s.keySecret(t, ns, "robot-main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: pem.EncodeToMemory(pasted)}, managedLabels("robot-main"))
	s.annotateKey(t, ns, "robot-main", sshkey.Annotation(false, signer.PublicKey()))
	acct = s.waitSSH(t, ns, "robot-main", sshOf(signer.PublicKey(), ns, "robot-main", false))
	if after := syncFields(acct); after != before {
		t.Errorf("a pasted key changed the sync fields:\n%s\n%s", before, after)
	}
	// Neither made a request to the ISP.
	time.Sleep(200 * time.Millisecond)
	if got := robot.TotalRequests(); got != requests {
		t.Errorf("%d requests to Robot while the key changed", got-requests)
	}

	// A generated key changed with kubectl alone is given from the
	// account's next reconcile on (a sync here).
	priv3, pub3 := testKey(t, ns, "robot-main")
	s.keySecret(t, ns, "robot-main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv3}, managedLabels("robot-main"))
	s.annotateKey(t, ns, "robot-main", sshkey.Annotation(true, pub3))
	s.waitSSH(t, ns, "robot-main", sshOf(pub3, ns, "robot-main", true))
	priv4, pub4 := testKey(t, ns, "robot-main")
	s.keySecret(t, ns, "robot-main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv4}, managedLabels("robot-main"))
	s.syncAndWait(t, ns, "robot-main")
	acct = s.waitSSH(t, ns, "robot-main", sshOf(pub4, ns, "robot-main", false))

	// The private halves are nowhere in the account.
	b, err := json.Marshal(acct)
	if err != nil {
		t.Fatal(err)
	}
	for _, priv := range [][]byte{priv1, priv2, priv3, priv4, pem.EncodeToMemory(pasted)} {
		if strings.Contains(string(b), string(priv)) || strings.Contains(string(b), pemBody(priv)) {
			t.Error("a private key is in the account")
		}
	}
	// Without a key Secret, no status.ssh.
	s.secret(t, ns, "robot-main-root-password", map[string]string{v1alpha1.SSHPassword: "pw-right-4Ht8Zr1Nm6Q"})
	s.changeAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-root-password"}}
	})
	s.waitSSH(t, ns, "robot-main", nil)
}

// TestAccountSSHKeepsAtISP: what a sync found out of the key at the ISP stays
// in status.ssh as long as the account has the same key and has its syncs
// keep it there; the account is paused, so no sync writes anything here.
func TestAccountSSHKeepsAtISP(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	priv, pub := testKey(t, ns, "robot-main")
	_, given := testKey(t, ns, "robot-main")
	s.keySecret(t, ns, "robot-main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, managedLabels("robot-main"))
	robot := s.robotAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) {
		a.Spec.Paused = true
		a.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: sshkey.Annotation(false, given)}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}, RegisterKey: true}
	})
	at := v1alpha1.SSHKeyAtISP{Name: "ops laptop", Message: "meshi could not ask the ISP for the key: x; it tries again at the next sync"}
	// atISP waits until status.ssh is of the key pub, generated or not, and
	// checks what it says of the key at the ISP.
	atISP := func(what string, pub ssh.PublicKey, generated bool, want *v1alpha1.SSHKeyAtISP) {
		t.Helper()
		key := sshOf(pub, ns, "robot-main", generated)
		acct := s.waitAccount(t, ns, "robot-main", what, func(a *v1alpha1.MeshiAccount) error {
			if a.Status.SSH == nil {
				return errors.New("no status.ssh")
			}
			got := *a.Status.SSH
			if got.AtISP = nil; got != *key {
				return fmt.Errorf("status.ssh %+v", got)
			}
			return nil
		})
		if got := acct.Status.SSH.AtISP; (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s: the key at the ISP %+v, want %+v", what, got, want)
		}
	}
	remember := func() {
		t.Helper()
		s.setAccountStatus(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) { a.Status.SSH.AtISP = at.DeepCopy() })
	}

	atISP("a key no sync has looked for", pub, false, nil)
	remember()
	// Another reconcile that writes status.ssh, with the key as it was.
	s.annotateKey(t, ns, "robot-main", sshkey.Annotation(true, pub))
	atISP("the same key", pub, true, &at)

	priv2, pub2 := testKey(t, ns, "robot-main")
	s.keySecret(t, ns, "robot-main-ssh", map[string][]byte{v1alpha1.SSHPrivateKey: priv2}, managedLabels("robot-main"))
	s.annotateKey(t, ns, "robot-main", sshkey.Annotation(true, pub2))
	atISP("a new key", pub2, true, nil)

	remember()
	s.changeAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.RegisterKey = false })
	s.waitAccount(t, ns, "robot-main", "status.ssh without the key at the ISP", func(a *v1alpha1.MeshiAccount) error {
		if a.Status.SSH == nil || a.Status.SSH.AtISP != nil {
			return fmt.Errorf("status.ssh %+v", a.Status.SSH)
		}
		return nil
	})
	if n := robot.TotalRequests(); n != 0 {
		t.Errorf("a paused account made %d requests", n)
	}
}

// pemBody is the base64 body of a PEM block on one line.
func pemBody(b []byte) string {
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && !strings.HasPrefix(l, "-----") {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "")
}

// TestAccountSSHStatusMessages: a paused account shows its key too, and
// what is wrong with its key Secret, in meshi's words, never key
// material; it makes no request to the ISP.
func TestAccountSSHStatusMessages(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	priv, pub := testKey(t, ns, "robot-main")
	s.keySecret(t, ns, "my-key", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, nil)
	robot := s.robotAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) {
		a.Spec.Paused = true
		// a generated annotation does not make a Secret of your own meshi's
		a.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: sshkey.Annotation(true, pub)}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "my-key"}}
	})
	s.waitSSH(t, ns, "robot-main", sshOf(pub, ns, "robot-main", false))

	passphrase, err := ssh.MarshalPrivateKeyWithPassphrase(ed25519.NewKeyFromSeed([]byte(strings.Repeat("q", 32))), "k", []byte("secret words"))
	if err != nil {
		t.Fatal(err)
	}
	s.keySecret(t, ns, "no-key", map[string][]byte{"id_ed25519": priv}, nil)
	s.keySecret(t, ns, "broken-key", map[string][]byte{v1alpha1.SSHPrivateKey: []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nbm90IGEga2V5\n-----END OPENSSH PRIVATE KEY-----\n")}, nil)
	s.keySecret(t, ns, "passphrase-key", map[string][]byte{v1alpha1.SSHPrivateKey: pem.EncodeToMemory(passphrase)}, nil)
	s.keySecret(t, ns, "meshi-keyring", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue})
	for _, tt := range []struct{ secret, message string }{
		{"missing-key", "secret missing-key is not there"},
		{"no-key", "secret no-key has no ssh-privatekey"},
		{"broken-key", "the ssh-privatekey of secret broken-key is no private key meshi can read (OpenSSH or PEM; ed25519, ECDSA or RSA)"},
		{"passphrase-key", "the ssh-privatekey of secret passphrase-key is protected by a passphrase; meshi needs a key without one"},
		{"meshi-keyring", "secret meshi-keyring is one meshi writes for itself (label meshi.zhurko.de/system-secret); an account cannot use it"},
	} {
		s.changeAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef.Name = tt.secret })
		acct := s.waitSSH(t, ns, "robot-main", &v1alpha1.AccountSSH{Message: tt.message})
		b, err := json.Marshal(acct)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), pemBody(priv)) || strings.Contains(string(b), "bm90IGEga2V5") {
			t.Errorf("%s: key material is in the account", tt.secret)
		}
	}
	// A Secret that comes later shows at the next reconcile: here, when
	// the account is resumed.
	s.changeAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef.Name = "later-key" })
	s.waitSSH(t, ns, "robot-main", &v1alpha1.AccountSSH{Message: "secret later-key is not there"})
	if robot.TotalRequests() != 0 {
		t.Errorf("a paused account made %d requests", robot.TotalRequests())
	}
	s.keySecret(t, ns, "later-key", map[string][]byte{v1alpha1.SSHPrivateKey: priv}, nil)
	s.changeAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = false })
	s.waitSSH(t, ns, "robot-main", sshOf(pub, ns, "robot-main", false))
}

// TestAccountSSHStatusUnreadable: when the key Secret cannot be read
// (the API server fails), status.ssh stays as it was.
func TestAccountSSHStatusUnreadable(t *testing.T) {
	var fail bool
	h := newSyncHarness(t, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Secret); ok && fail && key.Name == "robot-main-ssh" {
				return errors.New("connection refused")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	priv, pub := testKey(t, "inventory", "robot-main")
	ctx := context.Background()
	if err := h.c.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "inventory", Name: "robot-main-ssh", Labels: managedLabels("robot-main")},
		Data:       map[string][]byte{v1alpha1.SSHPrivateKey: priv},
	}); err != nil {
		t.Fatal(err)
	}
	acct := h.account(t)
	acct.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: sshkey.Annotation(true, pub)}
	acct.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}}
	if err := h.c.Update(ctx, acct); err != nil {
		t.Fatal(err)
	}
	h.reconcile(t)
	want := sshOf(pub, "inventory", "robot-main", true)
	if got := h.account(t).Status.SSH; got == nil || *got != *want {
		t.Fatalf("status.ssh %+v, want %+v", got, want)
	}
	fail = true
	h.r.Options.Clock = shiftedClock(2 * time.Hour)
	h.reconcile(t)
	if got := h.account(t).Status.SSH; got == nil || *got != *want {
		t.Errorf("status.ssh %+v after a failed read, want it kept", got)
	}
}
