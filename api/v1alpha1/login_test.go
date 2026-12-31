// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Fingerprints of host keys: the one somebody confirmed for the host's
// login, the one that login saw, the one the account's login recorded.
var (
	confirmedKey = "SHA256:" + strings.Repeat("c", 43)
	loginKey     = "SHA256:" + strings.Repeat("l", 43)
	accountsKey  = "SHA256:" + strings.Repeat("a", 43)
)

// loginHost is a host with a login and installs.
func loginHost(login *HostLogin, installs ...HostInstall) *MeshiHost {
	h := &MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-2345678"}, Spec: MeshiHostSpec{Login: login}}
	h.Status.Installs = installs
	return h
}

// loginAccount is an account with these SSH settings.
func loginAccount(in *InspectionSpec) *MeshiAccount {
	return &MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main"}, Spec: MeshiAccountSpec{Inspection: in}}
}

// TestLoginUserPort: the host's login goes first and counts as a whole,
// then a system meshi installed, then the account. Without a login, a
// system meshi installed has its administrator on port 22, whatever the
// account says, and an account that names no user or port means root and 22.
func TestLoginUserPort(t *testing.T) {
	installed := HostInstall{State: InstallSucceeded, Admin: "ops"}
	failed := HostInstall{State: InstallFailed, Admin: "ops"}
	unnamed := HostInstall{State: InstallSucceeded}
	refused := HostInstall{State: InstallFailed, OldSystem: true}
	full := &InspectionSpec{User: "meshi", Port: 2200}
	for _, tt := range []struct {
		name     string
		login    *HostLogin
		installs []HostInstall
		account  *InspectionSpec
		wantUser string
		wantPort int
	}{
		{"nothing set", nil, nil, nil, "root", 22},
		{"the account's defaults", nil, nil, &InspectionSpec{}, "root", 22},
		{"the account's", nil, nil, full, "meshi", 2200},
		{"the account's user alone", nil, nil, &InspectionSpec{User: "meshi"}, "meshi", 22},
		{"the account's port alone", nil, nil, &InspectionSpec{Port: 2200}, "root", 2200},
		{"an installed system", nil, []HostInstall{installed}, full, "ops", 22},
		{"an installed system, no settings of the account", nil, []HostInstall{installed}, nil, "ops", 22},
		{"an install that failed", nil, []HostInstall{failed}, full, "meshi", 2200},
		{"an install that failed after one that did not", nil, []HostInstall{installed, failed}, full, "meshi", 2200},
		{"an install after one that failed", nil, []HostInstall{failed, installed}, full, "ops", 22},
		{"an install without an administrator", nil, []HostInstall{unnamed}, full, "meshi", 2200},
		{"an install that left the installed system", nil, []HostInstall{installed, refused}, full, "ops", 22},
		{"an install that left a system of somebody else's", nil, []HostInstall{refused}, full, "meshi", 2200},
		{"an install refused after one that failed", nil, []HostInstall{installed, failed, refused}, full, "meshi", 2200},

		{"the host's", &HostLogin{User: "debian", Port: 2222}, nil, full, "debian", 2222},
		{"the host's, no settings of the account", &HostLogin{User: "debian", Port: 2222}, nil, nil, "debian", 2222},
		{"the host's over an installed system", &HostLogin{User: "debian", Port: 2222}, []HostInstall{installed}, full, "debian", 2222},
		// As a whole: what it leaves out has its default, not the account's
		// value or the installed system's.
		{"the host's without a port", &HostLogin{User: "debian"}, nil, full, "debian", 22},
		{"the host's without a user", &HostLogin{Port: 2222}, nil, full, "root", 2222},
		{"the host's with nothing", &HostLogin{}, []HostInstall{installed}, full, "root", 22},
	} {
		h, acct := loginHost(tt.login, tt.installs...), loginAccount(tt.account)
		if got := LoginUser(h, acct); got != tt.wantUser {
			t.Errorf("%s: user %q, want %q", tt.name, got, tt.wantUser)
		}
		if got := LoginPort(h, acct); got != tt.wantPort {
			t.Errorf("%s: port %d, want %d", tt.name, got, tt.wantPort)
		}
	}
}

// TestLoginHostKeys: which keys a login must see, which show the server's
// own system, and which can tell that a system is not it. Without a login
// of the host's own, a login must see the recorded key and no other,
// whatever a removed one saw.
func TestLoginHostKeys(t *testing.T) {
	c, l, a := confirmedKey, loginKey, accountsKey
	for _, tt := range []struct {
		name       string
		login      *HostLogin
		inspection *InspectionStatus
		known      string
		all, seen  []string
	}{
		{"nothing recorded", nil, nil, "", nil, nil},
		{"nothing recorded but an error", nil, &InspectionStatus{LastError: "x"}, "", nil, nil},
		{"the account's", nil, &InspectionStatus{HostKey: a}, a, []string{a}, []string{a}},
		// The login was removed. Its key gets no password of the account's,
		// and still tells the server's own system from a rescue system.
		{"a removed login's", nil, &InspectionStatus{LoginHostKey: l}, "", []string{l}, []string{l}},
		{"the account's and a removed login's", nil, &InspectionStatus{HostKey: a, LoginHostKey: l}, a, []string{l, a}, []string{l, a}},

		{"a login, nothing recorded", &HostLogin{}, nil, "", nil, nil},
		{"a login, the account's", &HostLogin{}, &InspectionStatus{HostKey: a}, a, []string{a}, []string{a}},
		{"a login, its own", &HostLogin{}, &InspectionStatus{HostKey: a, LoginHostKey: l}, l, []string{l, a}, []string{l, a}},
		{"a confirmed key alone", &HostLogin{HostKey: c}, nil, c, []string{c}, nil},
		{"a confirmed key, the account's", &HostLogin{HostKey: c}, &InspectionStatus{HostKey: a}, c, []string{c, a}, []string{a}},
		{"all three", &HostLogin{HostKey: c}, &InspectionStatus{HostKey: a, LoginHostKey: l}, c, []string{c, l, a}, []string{l, a}},
		{"one key three times", &HostLogin{HostKey: c}, &InspectionStatus{HostKey: c, LoginHostKey: c}, c, []string{c}, []string{c}},
		{"the confirmed key is the account's", &HostLogin{HostKey: a}, &InspectionStatus{HostKey: a, LoginHostKey: l}, a, []string{a, l}, []string{l, a}},
	} {
		h := loginHost(tt.login)
		h.Status.Inspection = tt.inspection
		if got := KnownHostKey(h); got != tt.known {
			t.Errorf("%s: a login must see %q, want %q", tt.name, got, tt.known)
		}
		if got := HostKeys(h); !slices.Equal(got, tt.all) {
			t.Errorf("%s: all keys %q, want %q", tt.name, got, tt.all)
		}
		if got := SeenHostKeys(h); !slices.Equal(got, tt.seen) {
			t.Errorf("%s: seen keys %q, want %q", tt.name, got, tt.seen)
		}
	}
}

func TestNoLogin(t *testing.T) {
	key := &InspectionSpec{SSHKeyRef: &SecretReference{Name: "robot-main-ssh"}}
	password := &InspectionSpec{PasswordRef: &SecretReference{Name: "robot-main-ssh-password"}}
	const (
		none      = "the account has no inspection settings (a key or a password for SSH), and the host has no login of its own"
		noAccount = "the host's login uses the account's key, and the account has none"
	)
	for _, tt := range []struct {
		name    string
		login   *HostLogin
		account *InspectionSpec
		want    string
	}{
		{"nothing", nil, nil, none},
		{"settings without a key and a password", nil, &InspectionSpec{User: "root"}, none},
		{"the account's key", nil, key, ""},
		{"the account's password", nil, password, ""},
		{"a password of the host's", &HostLogin{Auth: LoginPassword, HostKey: confirmedKey}, nil, ""},
		{"a key of the host's", &HostLogin{Auth: LoginKey}, nil, ""},
		{"the account's key for the host's login", &HostLogin{Auth: LoginAccountKey}, key, ""},
		{"the account's key, which it has not", &HostLogin{Auth: LoginAccountKey}, nil, noAccount},
		{"the account's key, which has a password", &HostLogin{Auth: LoginAccountKey}, password, noAccount},
		{"a login that does not say", &HostLogin{}, password, noAccount},
	} {
		if got := NoLogin(loginHost(tt.login), loginAccount(tt.account)); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestNoLoginWithoutSSH: to a server on which meshi installed Talos the account's
// key and password open nothing, whether the account has them or not. A login of
// the host's own says that another system runs there, and one that may be in a
// rescue system may be logged in to.
func TestNoLoginWithoutSSH(t *testing.T) {
	const none = "Talos has no SSH: acquire-rescue restarts the server into the rescue system and looks at it there; " +
		"if another system runs on it by now, set a login of its own"
	talos := HostInstall{State: InstallSucceeded, System: "Talos (v1.13.0)"}
	account := loginAccount(&InspectionSpec{SSHKeyRef: &SecretReference{Name: "robot-main-ssh"}, PasswordRef: &SecretReference{Name: "robot-main-ssh-password"}})
	for _, tt := range []struct {
		name    string
		login   *HostLogin
		waiting *HostWaiting
		want    string
	}{
		{"it runs", nil, nil, none},
		{"a login of its own", &HostLogin{Auth: LoginKey}, nil, ""},
		{"ready in the rescue system", nil, &HostWaiting{State: WaitingReady}, ""},
		{"no answer from there", nil, &HostWaiting{State: WaitingNoAnswer}, ""},
		{"started from its disks", nil, &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsLeaving}, none},
		{"its own system runs", nil, &HostWaiting{State: WaitingNotThere}, none},
		{"a rescue system runs", nil, &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsRescue}, ""},
		{"nobody knows what runs", nil, &HostWaiting{State: WaitingNotThere, Runs: WaitingRunsUnknown}, ""},
	} {
		h := loginHost(tt.login, talos)
		h.Status.Waiting = tt.waiting
		if got := NoLogin(h, account); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
		if got := NoLogin(h, loginAccount(nil)); tt.want != "" && got != tt.want {
			t.Errorf("%s, an account without settings: %q", tt.name, got)
		}
	}
}

// TestLoginText: what a Secret must say to be used, so it stays as it is.
func TestLoginText(t *testing.T) {
	for _, tt := range []struct {
		login HostLogin
		want  string
	}{
		{HostLogin{Auth: LoginPassword, User: "root", Port: 22, HostKey: confirmedKey}, "Password root 22 " + confirmedKey},
		{HostLogin{Auth: LoginKey, User: "debian", Port: 2222}, "Key debian 2222"},
		{HostLogin{Auth: LoginKey, User: "debian", Port: 2222, HostKey: confirmedKey}, "Key debian 2222 " + confirmedKey},
		{HostLogin{Auth: LoginPassword, HostKey: confirmedKey}, "Password root 22 " + confirmedKey},
		{HostLogin{}, "AccountKey root 22"},
	} {
		if got := LoginText(&tt.login); got != tt.want {
			t.Errorf("%+v: %q, want %q", tt.login, got, tt.want)
		}
	}
}

func TestHostLoginSecretName(t *testing.T) {
	if got := HostLoginSecretName("robot-main-2345678"); got != "robot-main-2345678-login" {
		t.Errorf("%q", got)
	}
	// "-login" has 6 characters: a host's name of 247 is the longest that
	// stays whole.
	whole := strings.Repeat("a", 247)
	if got := HostLoginSecretName(whole); got != whole+"-login" {
		t.Errorf("a name of 247 characters: %q", got)
	}
	cut := regexp.MustCompile(`^a+-[0-9a-f]{8}$`)
	seen := map[string]bool{}
	for _, host := range []string{strings.Repeat("a", 248), strings.Repeat("a", 253), strings.Repeat("a", 252) + "b"} {
		got := HostLoginSecretName(host)
		if len(got) != 253 || !cut.MatchString(got) || len(validation.IsDNS1123Subdomain(got)) > 0 || seen[got] {
			t.Errorf("a name of %d characters: %q", len(host), got)
		}
		seen[got] = true
	}
}
