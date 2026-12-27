// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshlogin

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

func startSSH(t *testing.T) *inspecttest.Server {
	t.Helper()
	srv, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

// TestShell: whose login a terminal takes, and what it says when meshi has nothing
// to log in with. It goes to the host key that meshi knows, whatever the account
// allows its password.
func TestShell(t *testing.T) {
	srv := startSSH(t)
	line, shown := srv.HostKeyLine(), srv.HostKeyFingerprint()
	withKey := &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}, User: "admin", Port: 2200}
	withPassword := &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-password"}, PasswordToNewHostKey: true}
	own := &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: "ops", Port: 2222, HostKey: keyOf("c")}
	installed := []v1alpha1.HostInstall{{Admin: "deploy", State: v1alpha1.InstallSucceeded}}
	inspected := &v1alpha1.InspectionStatus{HostKey: keyOf("a")}
	ready := &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Address: "192.0.2.18", HostKey: line}
	for _, tt := range []struct {
		name       string
		inspection *v1alpha1.InspectionSpec
		login      *v1alpha1.HostLogin
		status     v1alpha1.MeshiHostStatus
		want       Shell
		missing    string
		password   string
	}{
		{name: "the account's", inspection: withKey, status: v1alpha1.MeshiHostStatus{Inspection: inspected},
			want: Shell{WhoseAccount, "admin", "192.0.2.17", 2200, keyOf("a")}},
		{name: "the account's password", inspection: withPassword, status: v1alpha1.MeshiHostStatus{Inspection: inspected},
			want: Shell{WhoseAccount, "root", "192.0.2.17", 22, keyOf("a")}, password: accountPassword},
		{name: "the host's own", inspection: withKey, login: own, status: v1alpha1.MeshiHostStatus{Inspection: inspected, Installs: installed},
			want: Shell{WhoseHost, "ops", "192.0.2.17", 2222, keyOf("c")}, password: ownPassword},
		{name: "a system that meshi installed", inspection: withKey, status: v1alpha1.MeshiHostStatus{Inspection: inspected, Installs: installed},
			want: Shell{WhoseInstalled, "deploy", "192.0.2.17", 22, keyOf("a")}},
		{name: "a system that meshi installed, without a key", inspection: withPassword, status: v1alpha1.MeshiHostStatus{Inspection: inspected, Installs: installed},
			want: Shell{WhoseInstalled, "deploy", "192.0.2.17", 22, keyOf("a")}, missing: "the system that meshi installed lets in the account's key only"},
		{name: "in the rescue system", inspection: withKey, login: own, status: v1alpha1.MeshiHostStatus{Inspection: inspected, Installs: installed, Waiting: ready},
			want: Shell{WhoseRescue, "root", "192.0.2.18", 22, shown}},
		{name: "in the rescue system, without a key", inspection: withPassword, status: v1alpha1.MeshiHostStatus{Waiting: ready},
			want: Shell{WhoseRescue, "root", "192.0.2.18", 22, shown}, missing: "the rescue system that the server waits in lets in the account's key only"},
		{name: "no settings", status: v1alpha1.MeshiHostStatus{Inspection: inspected},
			want: Shell{WhoseAccount, "root", "192.0.2.17", 22, keyOf("a")}, missing: "the account has no inspection settings"},
	} {
		h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-1", UID: "u"}, Spec: v1alpha1.MeshiHostSpec{Login: tt.login}, Status: tt.status}
		h.Spec.AccountRef.Name = "robot-main"
		h.Status.Addresses.IPv4 = "192.0.2.17"
		acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main"}, Spec: v1alpha1.MeshiAccountSpec{Inspection: tt.inspection}}
		s := ShellOf(h, acct)
		if s != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, s, tt.want)
			continue
		}
		if why := s.Missing(h, acct); (why == "") != (tt.missing == "") || !strings.Contains(why, tt.missing) {
			t.Errorf("%s: missing %q, want %q", tt.name, why, tt.missing)
		}
		l := logins(t, acct,
			secret("robot-main-ssh", map[string]string{corev1.SSHAuthPrivateKey: string(srv.ClientKeyPEM)}),
			secret("robot-main-password", map[string]string{"password": accountPassword}),
			secret("robot-main-1-login", map[string]string{"login": "Password ops 2222 " + keyOf("c"), "password": ownPassword}))
		target, err := l.ShellTarget(context.Background(), s, h, acct)
		if tt.missing != "" {
			if err == nil || !strings.Contains(err.Error(), tt.missing) {
				t.Errorf("%s: %v", tt.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if target.Address != tt.want.Address || target.Port != tt.want.Port || target.User != tt.want.User || target.KnownHostKey != tt.want.HostKey ||
			target.PasswordToNewHostKey || target.Password != tt.password {
			t.Errorf("%s: the target is %s@%s:%d, key %s, password %q, to a new key %t", tt.name, target.User, target.Address, target.Port, target.KnownHostKey, target.Password, target.PasswordToNewHostKey)
		}
		// the login that a person saw is not this one any more
		other := s
		if other.Port++; s.Whose != WhoseRescue {
			if _, err := l.ShellTarget(context.Background(), other, h, acct); err == nil {
				t.Errorf("%s: another login than the one that was seen", tt.name)
			}
		}
		s.HostKey = ""
		if _, err := l.ShellTarget(context.Background(), s, h, acct); err == nil || !strings.Contains(err.Error(), "no host key") {
			t.Errorf("%s: without a host key: %v", tt.name, err)
		}
	}
	if s := (Shell{User: "root", Port: 22}); s.Text() != "" {
		t.Errorf("a login without a host key has the text %q", s.Text())
	}
	if got, want := (Shell{User: "ops", Port: 2222, HostKey: keyOf("a")}).Text(), "ops 2222 "+keyOf("a"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestOpenTerminal: a terminal is a pty of the size of the page and a shell in it,
// and nothing else; its size changes, its end is seen, and a server that gives none
// has an error of its own.
func TestOpenTerminal(t *testing.T) {
	srv := startSSH(t)
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	open := func(cols, rows int) (*Terminal, error) {
		t.Helper()
		var line *Line
		in, err := inspect.LogIn(ctx, inspect.Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner, KnownHostKey: srv.HostKeyFingerprint(),
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := new(net.Dialer).DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				line = NewLine(conn)
				return line, nil
			}}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(in.Close)
		return OpenTerminal(ctx, in, line, cols, rows)
	}
	sizes := make(chan [2]int, 1)
	srv.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		sizes <- <-s.Sizes
		return inspecttest.Echo(s)
	}})
	term, err := open(120, 40)
	if err != nil {
		t.Fatal(err)
	}
	seen := srv.Shells()
	if len(seen) != 1 || seen[0].Term != "xterm-256color" || seen[0].Cols != 120 || seen[0].Rows != 40 {
		t.Errorf("the server saw %+v", seen)
	}
	if got := srv.Requests(); !slices.Equal(got, []string{"pty-req", "shell"}) {
		t.Errorf("the server was asked for %v", got)
	}
	if err := term.Resize(80, 24); err != nil {
		t.Fatal(err)
	}
	if got := <-sizes; got != [2]int{80, 24} {
		t.Errorf("the new size is %v", got)
	}
	if err := term.Alive(); err != nil {
		t.Errorf("a sign of life: %v", err)
	}
	if _, err := term.Input.Write([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := out.ReadFrom(term.Output); err != nil || !strings.Contains(out.String(), "$ ") {
		t.Errorf("output %q (%v)", out.String(), err)
	}
	if !term.Wait() {
		t.Error("a shell that ended counts as a connection that broke")
	}

	srv.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		_ = s.Conn.Close()
		return 0
	}})
	if term, err = open(80, 24); err != nil {
		t.Fatal(err)
	}
	if term.Wait() {
		t.Error("a connection that broke counts as a shell that ended")
	}
	if term.Alive() == nil {
		t.Error("a connection that ended gives a sign of life")
	}

	srv.SetShell(&inspecttest.Shell{Restricted: true})
	if _, err := open(80, 24); !errors.Is(err, ErrNoTerminal) {
		t.Errorf("a key without a terminal: %v", err)
	}

	// a server that says nothing
	ends := make(chan struct{})
	t.Cleanup(func() { close(ends) })
	srv.SetShell(&inspecttest.Shell{Before: func(ssh.Channel) {
		stop()
		<-ends
	}})
	if _, err := open(80, 24); !errors.Is(err, context.Canceled) {
		t.Errorf("a server that does not answer: %v", err)
	}
}
