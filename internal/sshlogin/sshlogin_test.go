// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshlogin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

const (
	accountPassword = "Account-Pw-7Qx"
	ownPassword     = "Own-Pw-9Zk"
)

func keyOf(letter string) string { return "SHA256:" + strings.Repeat(letter, 43) }

func secret(name string, data map[string]string) *corev1.Secret {
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}, Data: map[string][]byte{}}
	for k, v := range data {
		sec.Data[k] = []byte(v)
	}
	return sec
}

// logins reads objs, the accounts and the Secrets, through two readers of
// their own, so that a Secret asked of the cache is not found.
func logins(t *testing.T, objs ...client.Object) Logins {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, v1alpha1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	accounts, secrets := fake.NewClientBuilder().WithScheme(s), fake.NewClientBuilder().WithScheme(s)
	for _, o := range objs {
		if _, ok := o.(*corev1.Secret); ok {
			secrets.WithObjects(o)
		} else {
			accounts.WithObjects(o)
		}
	}
	return Logins{Accounts: accounts.Build(), Secrets: secrets.Build()}
}

// TestTarget: who logs in to a host's server, on which port, with what, and
// the host key that has to answer.
func TestTarget(t *testing.T) {
	accountPEM, accountPub, err := sshkey.Generate("default", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	ownPEM, ownPub, err := sshkey.Generate("default", "own")
	if err != nil {
		t.Fatal(err)
	}
	key, password := &v1alpha1.SecretReference{Name: "robot-main-ssh"}, &v1alpha1.SecretReference{Name: "robot-main-password"}
	ownLogin := func(auth, hostKey string) *v1alpha1.HostLogin {
		return &v1alpha1.HostLogin{Auth: auth, User: "ops", Port: 2222, HostKey: hostKey}
	}
	installed := v1alpha1.MeshiHostStatus{Installs: []v1alpha1.HostInstall{{Admin: "deploy", State: v1alpha1.InstallSucceeded}}}
	for _, tc := range []struct {
		name       string
		inspection *v1alpha1.InspectionSpec
		login      *v1alpha1.HostLogin
		status     v1alpha1.MeshiHostStatus
		secrets    []client.Object
		// what must come
		user     string
		port     int
		key      ssh.PublicKey
		password string
		others   []string
		hostKey  string
		held     bool
		toNew    bool
		problem  string
	}{
		{name: "no settings at all", problem: "account robot-main has no inspection settings (spec.inspection)"},
		{name: "neither a key nor a password", inspection: &v1alpha1.InspectionSpec{}, problem: "account robot-main has neither a key nor a password for inspections"},
		{name: "the account's key", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key}, user: "root", port: 22, key: accountPub, hostKey: keyOf("a")},
		{name: "the account's key and password", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key, PasswordRef: password, User: "admin", Port: 2200, PasswordToNewHostKey: true},
			user: "admin", port: 2200, key: accountPub, password: accountPassword, hostKey: keyOf("a"), toNew: true},
		{name: "a server that may run a rescue system", inspection: &v1alpha1.InspectionSpec{PasswordRef: password, PasswordToNewHostKey: true},
			status: v1alpha1.MeshiHostStatus{Waiting: &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady}},
			user:   "root", port: 22, password: accountPassword, hostKey: keyOf("a"), toNew: true, held: true},
		{name: "a system that meshi installed", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key, PasswordRef: password, User: "admin", Port: 2200}, status: installed,
			user: "deploy", port: 22, key: accountPub, hostKey: keyOf("a")},
		{name: "a system that meshi installed, without a key", inspection: &v1alpha1.InspectionSpec{PasswordRef: password}, status: installed,
			problem: "which lets in deploy with the account's key only"},
		{name: "a login of its own with the account's key", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key, PasswordRef: password}, login: ownLogin(v1alpha1.LoginAccountKey, ""),
			user: "ops", port: 2222, key: accountPub, others: []string{accountPassword}, hostKey: keyOf("b")},
		{name: "a login of its own with a key", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key}, login: ownLogin(v1alpha1.LoginKey, keyOf("c")),
			secrets: []client.Object{secret("robot-main-1-login", map[string]string{"login": "Key ops 2222 " + keyOf("c"), "ssh-privatekey": string(ownPEM)})},
			user:    "ops", port: 2222, key: ownPub, hostKey: keyOf("c")},
		{name: "a login of its own with a password", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key, PasswordRef: password, PasswordToNewHostKey: true}, login: ownLogin(v1alpha1.LoginPassword, keyOf("c")),
			secrets: []client.Object{secret("robot-main-1-login", map[string]string{"login": "Password ops 2222 " + keyOf("c"), "password": ownPassword + "\n"})},
			user:    "ops", port: 2222, key: accountPub, password: ownPassword, others: []string{accountPassword}, hostKey: keyOf("c")},
		{name: "a password without a host key", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key}, login: ownLogin(v1alpha1.LoginPassword, ""), problem: "this host's login names none"},
		{name: "a login with a key that the account does not have", inspection: &v1alpha1.InspectionSpec{PasswordRef: password}, login: ownLogin(v1alpha1.LoginAccountKey, ""),
			problem: "the host's login uses the account's key, and the account has none"},
		{name: "an account's password that is gone", inspection: &v1alpha1.InspectionSpec{SSHKeyRef: key, PasswordRef: &v1alpha1.SecretReference{Name: "gone"}}, login: ownLogin(v1alpha1.LoginAccountKey, ""),
			problem: "the account's password could not be read, so meshi could not tell whether the server's answer holds it"},
		{name: "a password that is the ISP's", inspection: &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-credentials"}},
			problem: "holds the ISP credentials of account robot-main; meshi does not send ISP credentials over SSH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main"},
				Spec: v1alpha1.MeshiAccountSpec{Inspection: tc.inspection, CredentialsRef: v1alpha1.SecretReference{Name: "robot-main-credentials"}}}
			h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-1"}, Spec: v1alpha1.MeshiHostSpec{Login: tc.login}, Status: tc.status}
			h.Status.Addresses.IPv4 = "192.0.2.11"
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: keyOf("a"), LoginHostKey: keyOf("b")}
			l := logins(t, append(tc.secrets, acct,
				secret("robot-main-ssh", map[string]string{"ssh-privatekey": string(accountPEM)}),
				secret("robot-main-password", map[string]string{"password": accountPassword + "\r\n"}),
				secret("robot-main-credentials", map[string]string{"password": "isp"}))...)
			target, err := l.Target(context.Background(), h, acct)
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) {
					t.Fatalf("got %v, want %q", err, tc.problem)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if target.Address != "192.0.2.11" || target.User != tc.user || target.Port != tc.port || target.KnownHostKey != tc.hostKey {
				t.Errorf("logs in as %s to %s, port %d, key %s", target.User, target.Address, target.Port, target.KnownHostKey)
			}
			switch {
			case tc.key == nil && target.Signer != nil, tc.key != nil && target.Signer == nil:
				t.Errorf("the key is %v", target.Signer)
			case tc.key != nil && ssh.FingerprintSHA256(tc.key) != ssh.FingerprintSHA256(target.Signer.PublicKey()):
				t.Error("logs in with another key")
			}
			others := slices.DeleteFunc(target.OtherPasswords, func(p string) bool { return p == "" })
			if target.Password != tc.password || !slices.Equal(others, tc.others) {
				t.Errorf("the password is %q, the others %q", target.Password, others)
			}
			if target.PasswordToNewHostKey != tc.toNew || (target.PasswordHeld != "") != tc.held {
				t.Errorf("the password to a new host key: %t, held: %q", target.PasswordToNewHostKey, target.PasswordHeld)
			}
			if target.Confirmed != (tc.login != nil && tc.login.HostKey != "") {
				t.Errorf("confirmed: %t", target.Confirmed)
			}
		})
	}
}

// counted counts what is read.
type counted struct {
	client.Reader
	n int
}

func (c *counted) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.n++
	return c.Reader.Get(ctx, key, obj, opts...)
}

// TestTargetWithoutSSH: to a server on which meshi installed Talos nothing is
// offered, and no Secret is read: whatever answers there on port 22 is another
// system. Once the server is in the rescue system, or somebody says that another
// system runs there, it is a server like any other.
func TestTargetWithoutSSH(t *testing.T) {
	pem, _, err := sshkey.Generate("default", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main"},
		Spec: v1alpha1.MeshiAccountSpec{Inspection: &v1alpha1.InspectionSpec{
			SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}, PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-password"}, PasswordToNewHostKey: true}}}
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-1"},
		Status: v1alpha1.MeshiHostStatus{Installs: []v1alpha1.HostInstall{{System: "Talos (v1.13.0)", State: v1alpha1.InstallSucceeded}}}}
	h.Status.Addresses.IPv4 = "192.0.2.11"
	l := logins(t, acct, secret("robot-main-ssh", map[string]string{"ssh-privatekey": string(pem)}),
		secret("robot-main-password", map[string]string{"password": accountPassword}))
	secrets := &counted{Reader: l.Secrets}
	l.Secrets = secrets
	target, err := l.Target(context.Background(), h, acct)
	if err == nil || err.Error() != v1alpha1.NoLogin(h, acct) || !strings.HasPrefix(err.Error(), "Talos has no SSH: ") {
		t.Errorf("got %v", err)
	}
	if target.Signer != nil || target.Password != "" || target.Address != "" || secrets.n != 0 {
		t.Errorf("logs in to %q as %q with %v, after %d Secrets", target.Address, target.User, target.Signer, secrets.n)
	}

	h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady}
	if target, err = l.Target(context.Background(), h, acct); err != nil || target.Signer == nil || secrets.n == 0 {
		t.Errorf("in the rescue system: %v, after %d Secrets", err, secrets.n)
	}
	h.Status.Waiting, h.Spec.Login = nil, &v1alpha1.HostLogin{Auth: v1alpha1.LoginAccountKey, User: "root", Port: 22}
	if target, err = l.Target(context.Background(), h, acct); err != nil || target.Signer == nil {
		t.Errorf("with a login of its own: %v", err)
	}
}

// TestTargetWithoutAddress: a server without an IPv4 address has no login.
func TestTargetWithoutAddress(t *testing.T) {
	acct := &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Inspection: &v1alpha1.InspectionSpec{}}}
	if _, err := logins(t).Target(context.Background(), &v1alpha1.MeshiHost{}, acct); err == nil || err.Error() != "the host has no IPv4 address to inspect" {
		t.Errorf("got %v", err)
	}
}

// TestPasswords: both passwords that a server may know, whichever of them
// meshi logs in with; one that cannot be read is an error that says so.
func TestPasswords(t *testing.T) {
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main"},
		Spec: v1alpha1.MeshiAccountSpec{Inspection: &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-password"}}}}
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-1"},
		Spec: v1alpha1.MeshiHostSpec{Login: &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: keyOf("c")}}}
	account, own := secret("robot-main-password", map[string]string{"password": accountPassword}),
		secret("robot-main-1-login", map[string]string{"login": "Password root 22 " + keyOf("c"), "password": ownPassword})
	got, err := logins(t, acct, account, own).Passwords(context.Background(), h, acct)
	if err != nil || !slices.Equal(got, []string{accountPassword, ownPassword}) {
		t.Errorf("got %q, %v", got, err)
	}
	// a Secret that meshi may not send is none that it cannot read: the error
	// keeps its reason
	account.Labels = map[string]string{v1alpha1.LabelHost: "another"}
	_, err = logins(t, acct, account, own).Passwords(context.Background(), h, acct)
	var isp *ispclient.Error
	if !errors.As(err, new(*UnknownPassword)) || !errors.As(err, &isp) || isp.Reason != ispclient.ReasonSecretNotAllowed {
		t.Errorf("got %v", err)
	}
	if err != nil && strings.Contains(err.Error(), accountPassword) {
		t.Errorf("the error holds the password: %v", err)
	}
	if errors.Is(err, inspect.ErrPasswordNeedsHostKey) {
		t.Errorf("got %v", err)
	}
}
