// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

func startServer(t *testing.T, output string) *inspecttest.Server {
	t.Helper()
	s, err := inspecttest.Start(output)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestRunTrustOnFirstUse(t *testing.T) {
	srv := startServer(t, inspecttest.AmpereArm64)
	ctx := context.Background()
	target := Target{Address: srv.Host, Port: srv.Port, User: "root", Signer: srv.ClientSigner}

	res, err := Run(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if res.HostKey != srv.HostKeyFingerprint() || !strings.HasPrefix(res.HostKey, "SHA256:") {
		t.Errorf("host key %q, want %q", res.HostKey, srv.HostKeyFingerprint())
	}
	if res.Hardware.Source != "ssh" || res.Hardware.Arch != "arm64" || res.Hardware.CPU.Cores != 80 || len(res.Hardware.Disks) != 2 {
		t.Errorf("hardware %+v", res.Hardware)
	}
	if cmds := srv.Commands(); len(cmds) != 1 || cmds[0] != Command {
		t.Errorf("commands %q", cmds)
	}
	if stdins := srv.Stdins(); len(stdins) != 1 || stdins[0] != Script {
		t.Error("the script did not arrive on standard input")
	}

	// the recorded key is accepted
	target.KnownHostKey = res.HostKey
	if _, err := Run(ctx, target); err != nil {
		t.Errorf("with the recorded key: %v", err)
	}

	// a server that changed its key is refused, before the script runs
	if err := srv.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	_, err = Run(ctx, target)
	if !errors.Is(err, ErrHostKeyMismatch) || !strings.Contains(err.Error(), res.HostKey) || !strings.Contains(err.Error(), srv.HostKeyFingerprint()) {
		t.Errorf("changed host key: %v", err)
	}
	if n := len(srv.Commands()); n != 2 {
		t.Errorf("%d commands ran, want 2 (none after the key changed)", n)
	}
}

// TestRunModes: an inspection runs the script with sh -s, the
// acquisition mode with sh -s -- acquire; the same script comes on the
// standard input, and the result says what its facts were read from.
func TestRunModes(t *testing.T) {
	srv := startServer(t, inspecttest.AcquireAMDRyzenNVMe)
	ctx := context.Background()
	target := Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner, Mode: ModeAcquire}
	res, err := Run(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	hw := res.Hardware
	if hw.BMC == nil || hw.BMC.Present != "yes" || hw.BMC.MAC != "00:00:5e:00:53:1a" || hw.BMC.IPv4 != "192.0.2.41" ||
		hw.DMI == nil || hw.DMI.BoardSerial != "M80-C1000100001" || hw.Firmware != "bios" ||
		len(hw.Disks) != 2 || hw.Disks[0].Health != "ok" || hw.Disks[0].WWN != "eui.002538b111b00001" {
		t.Errorf("hardware %+v", hw)
	}
	if res.Readings != (Readings{Root: true, MemoryFrom: MemoryFromLsmem, DisksRead: true}) {
		t.Errorf("readings %+v", res.Readings)
	}

	srv.SetOutput(inspecttest.AMDRyzenNVMe, 0)
	target.Mode = ModeInspect
	res, err = Run(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if res.Hardware.BMC != nil || res.Hardware.Disks[0].Health != "" || res.Hardware.DMI == nil {
		t.Errorf("inspection's hardware %+v", res.Hardware)
	}
	if cmds := srv.Commands(); len(cmds) != 2 || cmds[0] != "sh -s -- acquire" || cmds[1] != "sh -s" {
		t.Errorf("commands %q", cmds)
	}
	if stdins := srv.Stdins(); len(stdins) != 2 || stdins[0] != Script || stdins[1] != Script {
		t.Error("the script did not arrive on standard input")
	}

	// a login as another user than root reads less, and says so
	srv.SetOutput(inspecttest.AcquireNonRoot, 0)
	target.Mode, target.User = ModeAcquire, "meshi"
	res, err = Run(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if res.Readings.Root || res.Hardware.DMI.SystemSerial != "" || res.Hardware.Disks[0].HealthMessage != "the login user is not root" {
		t.Errorf("as another user: %+v %+v", res.Readings, res.Hardware)
	}
}

// TestRunHostCertificate: a server that presents a host certificate is
// pinned by the certificate's key, so a renewed certificate of the same
// key is the same server.
func TestRunHostCertificate(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	if err := srv.PresentCertificate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	target := Target{Address: srv.Host, Port: srv.Port, User: "root", Signer: srv.ClientSigner}
	res, err := Run(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if res.HostKey != srv.HostKeyFingerprint() {
		t.Errorf("recorded %q, want the fingerprint of the certificate's key %q", res.HostKey, srv.HostKeyFingerprint())
	}

	if err := srv.PresentCertificate(); err != nil {
		t.Fatal(err)
	}
	target.KnownHostKey = res.HostKey
	if _, err := Run(ctx, target); err != nil {
		t.Errorf("after the certificate was renewed: %v", err)
	}

	// another key in a certificate is still refused
	if err := srv.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	if err := srv.PresentCertificate(); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, target); !errors.Is(err, ErrHostKeyMismatch) {
		t.Errorf("another key: %v", err)
	}
}

// TestRunFailures: a look that does not come about, whether the server lets meshi in
// (LetIn) or not.
func TestRunFailures(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	ctx := context.Background()

	// a key the server does not take
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(other)
	_, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: signer})
	if err == nil || !strings.Contains(err.Error(), "logging in as root") || LetIn(err) {
		t.Errorf("wrong key: %v", err)
	}

	// the script fails before its end
	srv.SetOutput("==== meshi-inspect: uname ====\nx86_64\n", 127)
	_, err = Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner})
	if err == nil || !strings.Contains(err.Error(), "running the inspection script") || !LetIn(err) {
		t.Errorf("failed script: %v", err)
	}
	// it exits 0 with garbage
	srv.SetOutput("hello\n", 0)
	_, err = Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner})
	if err == nil || !strings.Contains(err.Error(), "incomplete") || !LetIn(err) {
		t.Errorf("garbage: %v", err)
	}

	if _, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port}); err == nil {
		t.Error("ran without a key")
	}

	// nothing listens
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().(*net.TCPAddr)
	ln.Close()
	_, err = Run(ctx, Target{Address: "127.0.0.1", Port: addr.Port, Signer: srv.ClientSigner})
	if err == nil || !strings.Contains(err.Error(), "connecting") || LetIn(err) {
		t.Errorf("closed port: %v", err)
	}
}

func TestRunTimeout(t *testing.T) {
	// a server that accepts and never speaks
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = Run(ctx, Target{Address: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Signer: signer})
	if err == nil || !strings.Contains(err.Error(), "no SSH handshake") || time.Since(start) > 5*time.Second {
		t.Errorf("silent server: %v after %s", err, time.Since(start))
	}
}

// otherSigner is a key no test server lets in.
func otherSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// methods are the methods of attempts, with "+" for those let in.
func methods(attempts []inspecttest.Attempt) string {
	var out []string
	for _, a := range attempts {
		m := a.Method
		if a.Accepted {
			m += "+"
		}
		out = append(out, m)
	}
	return strings.Join(out, " ")
}

// TestRunPassword: a password goes only to a recorded host key, unless
// the target lets it go to a new one; a server that changed its key gets
// no password.
func TestRunPassword(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	const password = "correct horse battery staple"
	srv.SetPassword(password)
	ctx := context.Background()
	target := Target{Address: srv.Host, Port: srv.Port, Password: password}

	// no recorded key: no connection at all
	_, err := Run(ctx, target)
	if !errors.Is(err, ErrPasswordNeedsHostKey) || !strings.Contains(err.Error(), "passwordToNewHostKey") {
		t.Errorf("password to an unknown host key: %v", err)
	}
	if a := srv.Attempts(); len(a) != 0 {
		t.Errorf("the server saw logins: %s", methods(a))
	}

	// allowed: the first key is trusted and recorded
	target.PasswordToNewHostKey = true
	res, err := Run(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if res.HostKey != srv.HostKeyFingerprint() || res.Hardware.CPU.Cores != 6 {
		t.Errorf("result %+v", res)
	}
	if got := methods(srv.Attempts()); got != "password+" {
		t.Errorf("attempts %q, want password+", got)
	}

	// a recorded key needs no permission
	target.PasswordToNewHostKey = false
	target.KnownHostKey = res.HostKey
	if _, err := Run(ctx, target); err != nil {
		t.Errorf("password to the recorded key: %v", err)
	}

	// a key that changed is refused before the password goes out, with
	// or without the permission
	if err := srv.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	before := len(srv.Attempts())
	for _, allow := range []bool{false, true} {
		target.PasswordToNewHostKey = allow
		if _, err := Run(ctx, target); !errors.Is(err, ErrHostKeyMismatch) {
			t.Errorf("changed key (passwordToNewHostKey %v): %v", allow, err)
		}
	}
	if a := srv.Attempts(); len(a) != before {
		t.Errorf("a server with another key saw logins: %s", methods(a[before:]))
	}
}

// TestRunKeyThenPassword: with both, the key goes first; the password
// only when the server refuses the key, and only to a recorded host key.
func TestRunKeyThenPassword(t *testing.T) {
	const password = "correct horse battery staple"
	ctx := context.Background()

	t.Run("the key is taken", func(t *testing.T) {
		srv := startServer(t, inspecttest.AMDRyzenNVMe)
		srv.SetPassword(password)
		res, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner, Password: password})
		if err != nil {
			t.Fatal(err)
		}
		if res.HostKey != srv.HostKeyFingerprint() {
			t.Errorf("host key %q", res.HostKey)
		}
		if got := methods(srv.Attempts()); got != "publickey+" {
			t.Errorf("attempts %q, want the key alone", got)
		}
	})

	t.Run("the key is refused, the password taken", func(t *testing.T) {
		srv := startServer(t, inspecttest.AMDRyzenNVMe)
		srv.SetPassword(password)
		target := Target{Address: srv.Host, Port: srv.Port, Signer: otherSigner(t), Password: password, KnownHostKey: srv.HostKeyFingerprint()}
		if _, err := Run(ctx, target); err != nil {
			t.Fatal(err)
		}
		if got := methods(srv.Attempts()); got != "publickey password+" {
			t.Errorf("attempts %q, want the key, then the password", got)
		}
	})

	t.Run("the key is refused, no host key recorded", func(t *testing.T) {
		srv := startServer(t, inspecttest.AMDRyzenNVMe)
		srv.SetPassword(password)
		target := Target{Address: srv.Host, Port: srv.Port, Signer: otherSigner(t), Password: password}
		_, err := Run(ctx, target)
		if !errors.Is(err, ErrLoginRefused) || !strings.Contains(err.Error(), "the server refused the key") ||
			!strings.Contains(err.Error(), "the password was not sent") || !strings.Contains(err.Error(), "passwordToNewHostKey") {
			t.Errorf("error %v", err)
		}
		if got := methods(srv.Attempts()); got != "publickey" {
			t.Errorf("attempts %q, want the key alone", got)
		}
		// with the permission, the password follows
		target.PasswordToNewHostKey = true
		if _, err := Run(ctx, target); err != nil {
			t.Errorf("with passwordToNewHostKey: %v", err)
		}
	})
}

// TestRunPasswordHeld: a password that is held goes to a recorded host key and to
// no other, whatever the target allows, and the error says why in place of a
// word about the setting that allows it.
func TestRunPasswordHeld(t *testing.T) {
	const password = "correct horse battery staple"
	const why = "it may run another system than its own"
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(password)
	target := Target{Address: srv.Host, Port: srv.Port, Password: password, PasswordToNewHostKey: true, PasswordHeld: why}
	held := func(err, want error, logins string) {
		t.Helper()
		if !errors.Is(err, want) || !strings.Contains(err.Error(), why) || strings.Contains(err.Error(), "passwordToNewHostKey") {
			t.Errorf("error %v", err)
		}
		if got := methods(srv.Attempts()); got != logins {
			t.Errorf("attempts %q, want %q", got, logins)
		}
	}
	_, err := Run(ctx, target)
	held(err, ErrPasswordNeedsHostKey, "")
	target.Signer = otherSigner(t)
	_, err = Run(ctx, target)
	held(err, ErrLoginRefused, "publickey")
	target.KnownHostKey = srv.HostKeyFingerprint()
	if _, err := Run(ctx, target); err != nil {
		t.Errorf("the password to the recorded key: %v", err)
	}
}

// TestRunPasswordMethods: a server that offers only one of the password
// logins gets the password by that one.
func TestRunPasswordMethods(t *testing.T) {
	const password = "correct horse battery staple"
	ctx := context.Background()
	for _, method := range []string{inspecttest.MethodPassword, inspecttest.MethodKeyboardInteractive} {
		t.Run(method, func(t *testing.T) {
			srv := startServer(t, inspecttest.IntelSATAHDD)
			srv.SetPassword(password)
			srv.SetMethods(inspecttest.MethodPublicKey, method)
			target := Target{Address: srv.Host, Port: srv.Port, Signer: otherSigner(t), Password: password, PasswordToNewHostKey: true}
			res, err := Run(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			if res.Hardware.CPU.Cores != 4 {
				t.Errorf("hardware %+v", res.Hardware)
			}
			if got, want := methods(srv.Attempts()), "publickey "+method+"+"; got != want {
				t.Errorf("attempts %q, want %q", got, want)
			}
		})
	}
}

// TestRunRefusals: what a refused login says, and that it never holds
// the password.
func TestRunRefusals(t *testing.T) {
	const password = "correct horse battery staple"
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword("another password")
	known := srv.HostKeyFingerprint()
	tests := []struct {
		name     string
		methods  []string
		target   Target
		want     []string
		attempts string
	}{
		{"wrong password", nil, Target{Password: password, KnownHostKey: known},
			[]string{"logging in as root: the server refused the password"}, "password keyboard-interactive"},
		{"wrong key and password", nil, Target{Signer: otherSigner(t), Password: password, KnownHostKey: known},
			[]string{"the server refused the key and the password"}, "publickey password keyboard-interactive"},
		{"no password logins", []string{inspecttest.MethodPublicKey}, Target{Password: password, KnownHostKey: known},
			[]string{"the server took none of meshi's ways to log in (it offers publickey)", "it takes no password logins"}, ""},
		{"no key logins", []string{inspecttest.MethodPassword}, Target{Signer: otherSigner(t), Password: password, KnownHostKey: known},
			[]string{"the server refused the password (it offers password)", "it takes no key logins"}, "password"},
		{"a second factor", []string{inspecttest.MethodKeyboardInteractive}, Target{Password: "another password", KnownHostKey: known},
			[]string{"logging in as root: the server asks for more than the password (a second factor, or a new password), which meshi does not answer"},
			"keyboard-interactive"},
		{"a second factor after the key", []string{inspecttest.MethodPublicKey, inspecttest.MethodKeyboardInteractive},
			Target{Signer: otherSigner(t), Password: "another password", KnownHostKey: known},
			[]string{"the server asks for more than the password (a second factor, or a new password), which meshi does not answer; it refused the key"},
			"publickey keyboard-interactive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv.SetMethods(tt.methods...)
			srv.SetSecondFactor("")
			if strings.HasPrefix(tt.name, "a second factor") {
				srv.SetSecondFactor("Verification code: ")
			}
			before := len(srv.Attempts())
			tt.target.Address, tt.target.Port = srv.Host, srv.Port
			_, err := Run(ctx, tt.target)
			if !errors.Is(err, ErrLoginRefused) {
				t.Fatalf("error %v, want a refused login", err)
			}
			if got, want := errors.Is(err, ErrKeyRefused), strings.Contains(tt.attempts, inspecttest.MethodPublicKey); got != want {
				t.Errorf("error %v: the key refused %v, want %v", err, got, want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
			if strings.Contains(err.Error(), password) {
				t.Errorf("the error holds the password: %q", err)
			}
			if strings.HasPrefix(tt.name, "a second factor") && strings.Contains(err.Error(), "refused the password") {
				// the password was right: the server asked for more
				t.Errorf("error %q says the password was refused", err)
			}
			if got := methods(srv.Attempts()[before:]); got != tt.attempts {
				t.Errorf("attempts %q, want %q", got, tt.attempts)
			}
		})
	}
}

// TestRunPasswordSentBack: a server that got the password and sends it
// back, on its standard error or in its answer, gets none of it into
// what Run returns, which ends up in the host's status, events and logs.
func TestRunPasswordSentBack(t *testing.T) {
	const password = "pw-sent-back-5Rt8Wq2Zx"
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(password)
	target := Target{Address: srv.Host, Port: srv.Port, Password: password, KnownHostKey: srv.HostKeyFingerprint()}
	if _, err := Run(ctx, target); err != nil {
		t.Fatalf("the server as it is: %v", err)
	}

	// on its standard error, with a failing script
	srv.SetOutput("==== meshi-inspect: uname ====\nx86_64\n", 1)
	srv.SetStderr("login as root with " + password + "\n")
	_, err := Run(ctx, target)
	if err == nil || strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), "holds the password, so meshi does not show it") {
		t.Errorf("stderr: %v", err)
	}
	// a key's failure says the same as ever
	_, err = Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner})
	if err == nil || !strings.Contains(err.Error(), "login as root with") {
		t.Errorf("stderr without a password: %v", err)
	}
	// with blanks in it, which come back as line breaks, tabs or other
	// control characters: the host's status has an error on one line, and
	// spaces in place of those
	const blanks = "Blue horse-Battery 5Rt8"
	srv.SetPassword(blanks)
	target.Password = blanks
	for name, sent := range map[string]string{
		"as it is": blanks, "a word a line": "Blue\nhorse-Battery\r\n5Rt8", "control characters": "Blue\thorse-Battery\x015Rt8",
		"line separators": "Blue\u2028horse-Battery\u00855Rt8", "capitals on lines": "BLUE\nHORSE-BATTERY\n5RT8",
	} {
		srv.SetStderr("login with\n" + sent + "\n")
		_, err := Run(ctx, target)
		if err == nil || !strings.HasSuffix(err.Error(), "Process exited with status 1; "+noteHeld) {
			t.Errorf("%s: %q", name, err)
		}
	}
	srv.SetStderr("a horse on a line\nand a Battery on another\n")
	if _, err := Run(ctx, target); err == nil || !strings.Contains(err.Error(), "and a Battery on another") {
		t.Errorf("some words of the password: %v", err)
	}
	srv.SetPassword(password)
	target.Password = password

	// in its answer: a disk's model, a CPU model, a DMI value, a disk's
	// WWN, in either mode
	srv.SetStderr("")
	for _, answer := range []string{
		strings.ReplaceAll(inspecttest.AMDRyzenNVMe, "AMD Ryzen 5 3600 6-Core Processor", "AMD "+password),
		strings.Replace(inspecttest.IntelSATAHDD, `"model": "SAMSUNG MZ7LM480HMHQ-00005"`, `"model": "`+password+`"`, 1),
		strings.Replace(inspecttest.AMDRyzenNVMe, "board_serial=M80-C1000100001", "board_serial="+password, 1),
		strings.Replace(inspecttest.AcquireAMDRyzenNVMe, "bios_version=P4.30", "bios_version=P4.30 "+password, 1),
		strings.Replace(inspecttest.AcquireFailingDisks, `"wwn": "0x5002538e40000001"`, `"wwn": "`+password+`"`, 1),
	} {
		srv.SetOutput(answer, 0)
		for _, mode := range []Mode{ModeInspect, ModeAcquire} {
			target.Mode = mode
			res, err := Run(ctx, target)
			if !errors.Is(err, ErrPasswordInAnswer) || res != nil || strings.Contains(err.Error(), password) {
				t.Errorf("answer: %v, %+v", err, res)
			}
		}
	}
	target.Mode = ModeInspect

	// in its answer, to a key login: the password did not go to the
	// server in this connection, but it may know it from an earlier one
	keyTarget := Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner, Password: password, KnownHostKey: srv.HostKeyFingerprint()}
	srv.SetOutput(strings.ReplaceAll(inspecttest.AMDRyzenNVMe, "AMD Ryzen 5 3600 6-Core Processor", "AMD "+password), 0)
	n := len(srv.Attempts())
	if res, err := Run(ctx, keyTarget); !errors.Is(err, ErrPasswordInAnswer) || res != nil || strings.Contains(err.Error(), password) {
		t.Errorf("answer to a key login: %v, %+v", err, res)
	}
	if got := methods(srv.Attempts()[n:]); got != "publickey+" {
		t.Errorf("attempts %q, want the key alone", got)
	}
}

// TestRunConfirmedKey: a key that somebody confirmed for the host's login
// is as good as a recorded one, and a server with another key gets no
// login. The message says to set the login again: forgetting the recorded
// key would change nothing.
func TestRunConfirmedKey(t *testing.T) {
	const password = "correct horse battery staple"
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(password)
	known := srv.HostKeyFingerprint()
	target := Target{Address: srv.Host, Port: srv.Port, Password: password, KnownHostKey: known, Confirmed: true}
	if _, err := Run(ctx, target); err != nil {
		t.Fatalf("the confirmed key: %v", err)
	}
	if err := srv.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	before := len(srv.Attempts())
	_, err := Run(ctx, target)
	want := "the server answers with " + srv.HostKeyFingerprint() + ", this host's login was set for " + known +
		"; refusing to log in (if the server was reinstalled or replaced, set the login again)"
	if !errors.Is(err, ErrHostKeyMismatch) || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("another key: %v, want %q", err, want)
	}
	if a := srv.Attempts(); len(a) != before {
		t.Errorf("a server with another key saw logins: %s", methods(a[before:]))
	}
}

// TestRunPasswordExpired: a server that lets the password in and runs
// nothing, as it must be changed first, gets a message of its own; only in a
// connection that the password went to, and only when the script did not
// run.
func TestRunPasswordExpired(t *testing.T) {
	const password = "correct horse battery staple"
	const words = "the server wants this password changed at the first login, which meshi does not do: log in once by hand, set a new password, and enter that one"
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(password)
	srv.SetOutput("", 1)
	srv.SetStderr("WARNING: Your password has expired.\nPassword change required but no TTY available.\n")
	known := srv.HostKeyFingerprint()

	for name, target := range map[string]Target{
		"the password":                {Password: password, KnownHostKey: known},
		"after a key it did not take": {Signer: otherSigner(t), Password: password, KnownHostKey: known, Mode: ModeAcquire},
	} {
		target.Address, target.Port = srv.Host, srv.Port
		_, err := Run(ctx, target)
		if !errors.Is(err, ErrLoginRefused) || !strings.HasSuffix(err.Error(), "logging in as root: "+words) {
			t.Errorf("%s: %v", name, err)
		}
		if got, want := errors.Is(err, ErrKeyRefused), target.Signer != nil; got != want {
			t.Errorf("%s: the key refused %v, want %v", name, got, want)
		}
	}
	for name, target := range map[string]Target{
		"a key":                           {Signer: srv.ClientSigner},
		"a key, with a password not sent": {Signer: srv.ClientSigner, Password: password, KnownHostKey: known},
	} {
		target.Address, target.Port = srv.Host, srv.Port
		_, err := Run(ctx, target)
		if err == nil || errors.Is(err, ErrLoginRefused) || strings.Contains(err.Error(), "changed at the first login") || !strings.Contains(err.Error(), "running the inspection script") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a server that ran the script has let meshi in, whatever else it said
	srv.SetOutput(inspecttest.AMDRyzenNVMe, 0)
	if _, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Password: password, KnownHostKey: known}); err != nil {
		t.Errorf("a script that ran: %v", err)
	}
}

// TestRunPasswordCleaned: the parsers clean what they record (trim,
// cut to 256 bytes, drop invalid UTF-8, lower-case a UUID or a MAC
// address, close up the spaces of a CPU model), so a value recorded may
// hold the password changed, or most of it; an answer that holds the
// password, as it is or in any letter case, is refused in either mode
// all the same, a password that is not valid UTF-8 too, and one that the
// login does not send.
func TestRunPasswordCleaned(t *testing.T) {
	ctx := context.Background()
	long := "Long-Pw-" + strings.Repeat("k7Q", 100) // 308 bytes
	for _, tc := range []struct {
		name, password, answer string
	}{
		{"a UUID's letter case", "Pw-Sent-Back-5Rt8Wq2Zx",
			strings.Replace(inspecttest.AMDRyzenNVMe, "product_uuid=A1B2C3D4-0000-1000-8000-D05099000001", "product_uuid=Pw-Sent-Back-5Rt8Wq2Zx", 1)},
		{"a password in a UUID's form", "4C4C4544-0042-3010-8051-B2C04F4E3199",
			strings.Replace(inspecttest.AMDRyzenNVMe, "product_uuid=A1B2C3D4-0000-1000-8000-D05099000001", "product_uuid=4C4C4544-0042-3010-8051-B2C04F4E3199", 1)},
		{"a MAC address's letter case", "00:00:5E:00:53:Ab",
			strings.Replace(inspecttest.AMDRyzenNVMe, "enp35s0 00:00:5e:00:53:11 1000", "enp35s0 00:00:5E:00:53:Ab 1000", 1)},
		{"cut at 256 bytes", long,
			strings.Replace(inspecttest.AcquireAMDRyzenNVMe, "bios_version=P4.30", "bios_version="+long, 1)},
		{"a space at the end, trimmed", "Ends-With-Space-7Qx ",
			strings.Replace(inspecttest.AMDRyzenNVMe, "board_serial=M80-C1000100001", "board_serial=Ends-With-Space-7Qx ", 1)},
		{"a disk's WWN, trimmed", " Wwn-Pass-4Z",
			strings.Replace(inspecttest.AMDRyzenNVMe, `"wwn": "eui.002538b111b00001"`, `"wwn": " Wwn-Pass-4Z"`, 1)},
		{"written with a JSON escape", "Escaped-Pass-2J",
			strings.Replace(inspecttest.AMDRyzenNVMe, `"wwn": "eui.002538b111b00001"`, `"wwn": "E\u0073caped-Pass-2J"`, 1)},
		{"invalid UTF-8 within, dropped", "Utf8-Pass-6W",
			strings.Replace(inspecttest.AMDRyzenNVMe, "board_serial=M80-C1000100001", "board_serial=Utf8-Pa\xffss-6W", 1)},
		{"a CPU model's spaces closed up", "Two  Spaces-8R",
			strings.ReplaceAll(inspecttest.AMDRyzenNVMe, "AMD Ryzen 5 3600 6-Core Processor", "AMD Two  Spaces-8R")},
		// a password that is not valid UTF-8, whose bytes the answer
		// holds within valid UTF-8: lower-cased, the copies differ
		{"a Latin-1 password within valid UTF-8", "Pw-Latin1-caf\xe9",
			strings.Replace(inspecttest.AMDRyzenNVMe, "board_serial=M80-C1000100001", "board_serial=Pw-Latin1-caf\xe9\x80\x80", 1)},
		{"a password that starts with a continuation byte", "\xa9-Cont-Pw-3K",
			strings.Replace(inspecttest.AMDRyzenNVMe, "board_serial=M80-C1000100001", "board_serial=Caf\xc3\xa9-Cont-Pw-3K", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.answer, "meshi-inspect: end") || tc.answer == inspecttest.AMDRyzenNVMe || tc.answer == inspecttest.AcquireAMDRyzenNVMe {
				t.Fatal("the answer was not changed")
			}
			srv := startServer(t, tc.answer)
			srv.SetPassword(tc.password)
			for _, mode := range []Mode{ModeInspect, ModeAcquire} {
				for what, target := range map[string]Target{
					"sent": {Password: tc.password}, "not sent": {Signer: srv.ClientSigner, OtherPasswords: []string{tc.password}},
				} {
					target.Address, target.Port, target.KnownHostKey, target.Mode = srv.Host, srv.Port, srv.HostKeyFingerprint(), mode
					res, err := Run(ctx, target)
					if !errors.Is(err, ErrPasswordInAnswer) || res != nil || strings.Contains(err.Error(), tc.password) {
						t.Errorf("mode %d, %s: %v, %+v", mode, what, err, res)
					}
				}
			}
		})
	}

	// what the server answers without the password is recorded, in
	// either mode
	for _, out := range []string{inspecttest.AMDRyzenNVMe, inspecttest.AcquireAMDRyzenNVMe, inspecttest.AcquireFailingDisks,
		inspecttest.AcquireCloudVM, inspecttest.AcquireUtilLinux223, inspecttest.AcquireNonRoot} {
		srv := startServer(t, out)
		srv.SetPassword("Pw-Sent-Back-5Rt8Wq2Zx")
		for _, mode := range []Mode{ModeInspect, ModeAcquire} {
			target := Target{Address: srv.Host, Port: srv.Port, Password: "Pw-Sent-Back-5Rt8Wq2Zx", KnownHostKey: srv.HostKeyFingerprint(), Mode: mode}
			if _, err := Run(ctx, target); err != nil {
				t.Errorf("mode %d: %v", mode, err)
			}
		}
	}

	// the facts are checked in any letter case too
	hw := v1alpha1.HostHardware{DMI: &v1alpha1.HostDMI{SystemUUID: "pw-sent-back-5rt8wq2zx"}}
	if !holdsText(hw, "Pw-Sent-Back-5Rt8Wq2Zx") {
		t.Error("a fact in lower case does not hold the password")
	}
	if holdsText(hw, "Pw-Sent-Back-5Rt8Wq2Zy") {
		t.Error("a fact holds another password")
	}
}

// TestRunPasswordQuoted: x/crypto quotes what the server says when it
// ends a command or hangs up (%q); a password with a quote and a
// backslash, sent back so, shows neither as it is nor quoted.
func TestRunPasswordQuoted(t *testing.T) {
	const password = `pa"ss\word-9`
	quoted := strconv.Quote(password)
	quoted = quoted[1 : len(quoted)-1]
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(password)
	target := Target{Address: srv.Host, Port: srv.Port, Password: password, KnownHostKey: srv.HostKeyFingerprint()}

	// an exit-signal whose message holds it
	srv.SetOutput("", 0)
	srv.SetExitSignal("KILL", "bye "+password)
	_, err := Run(ctx, target)
	if err == nil || strings.Contains(err.Error(), password) || strings.Contains(err.Error(), quoted) ||
		!strings.Contains(err.Error(), `Process exited with status 137 from signal "KILL"`) || !strings.Contains(err.Error(), noteHeld) {
		t.Errorf("exit-signal: %v", err)
	}
	// one that does not is shown
	srv.SetExitSignal("KILL", "out of memory")
	if _, err := Run(ctx, target); err == nil || !strings.Contains(err.Error(), `Reason was: "out of memory"`) || strings.Contains(err.Error(), "leaves out") {
		t.Errorf("exit-signal without the password: %v", err)
	}
	// a signal name of the server's own that holds it
	srv.SetExitSignal("X"+password, "")
	if _, err := Run(ctx, target); err == nil || strings.Contains(err.Error(), quoted) || !strings.Contains(err.Error(), "from a signal") {
		t.Errorf("signal name: %v", err)
	}

	// a disconnect after the password went out: the message is found in
	// x/crypto's error, unquoted and checked
	l := &logins{target: &target, passwordSent: true}
	disconnect := fmt.Errorf("ssh: handshake failed: ssh: disconnect, reason 2: %q", "bye "+password)
	if got := l.cause(disconnect) + l.note(); got != "ssh: disconnect, reason 2; "+noteHeld {
		t.Errorf("disconnect: %q", got)
	}
	l = &logins{target: &target, passwordSent: true}
	if got := l.cause(fmt.Errorf("ssh: disconnect, reason 2: %q", `too many "tries"`)) + l.note(); got != `ssh: disconnect, reason 2: "too many \"tries\""` {
		t.Errorf("disconnect without the password: %q", got)
	}
}

// disconnectingServer is someone between meshi and a server, before
// the host key is checked: it answers every connection with a version
// line and, in clear, a disconnect message with the text Set gave it.
type disconnectingServer struct {
	host string
	port int
	mu   sync.Mutex
	text string
}

func startDisconnecting(t *testing.T) *disconnectingServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	d := &disconnectingServer{host: "127.0.0.1", port: ln.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				d.mu.Lock()
				text := d.text
				d.mu.Unlock()
				_, _ = c.Write([]byte("SSH-2.0-between\r\n"))
				buf := make([]byte, 256)
				_, _ = c.Read(buf) // the client's version line
				// SSH_MSG_DISCONNECT (1), reason 11, the text, no language
				payload := []byte{1}
				payload = binary.BigEndian.AppendUint32(payload, 11)
				payload = binary.BigEndian.AppendUint32(payload, uint32(len(text)))
				payload = append(payload, text...)
				payload = binary.BigEndian.AppendUint32(payload, 0)
				pad := 8 - (len(payload)+5)%8
				if pad < 4 {
					pad += 8
				}
				packet := binary.BigEndian.AppendUint32(nil, uint32(1+len(payload)+pad))
				packet = append(packet, byte(pad))
				packet = append(packet, payload...)
				packet = append(packet, make([]byte, pad)...)
				_, _ = c.Write(packet)
				_, _ = c.Read(buf)
			}(c)
		}
	}()
	return d
}

func (d *disconnectingServer) Set(text string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.text = text
}

// TestRunServerWordsNotSent: for a login with a password, what a
// server says in a connection that the password did not go to never
// shows, so the host's status does not tell whether it held the
// password: someone between meshi and a server with a recorded host
// key, who cannot get the password, could otherwise test guesses at it.
func TestRunServerWordsNotSent(t *testing.T) {
	const password = "summer2024"
	ctx := context.Background()
	d := startDisconnecting(t)
	for _, target := range []Target{
		{Password: password, KnownHostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{Signer: otherSigner(t), Password: password, KnownHostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{Signer: otherSigner(t), Password: password},
	} {
		target.Address, target.Port = d.host, d.port
		var msgs []string
		for _, text := range []string{"bye winter2023 letmein hunter2", "bye winter2023 letmein " + password + " hunter2"} {
			d.Set(text)
			_, err := Run(ctx, target)
			if err == nil || strings.Contains(err.Error(), "winter2023") || !strings.Contains(err.Error(), noteNotSent) {
				t.Errorf("disconnect %q: %v", text, err)
				continue
			}
			msgs = append(msgs, err.Error())
		}
		if len(msgs) == 2 && msgs[0] != msgs[1] {
			t.Errorf("the error tells the guesses apart:\n%s\n%s", msgs[0], msgs[1])
		}
	}
	// a target without a password says what the server said, as ever
	d.Set("bye winter2023")
	if _, err := Run(ctx, Target{Address: d.host, Port: d.port, Signer: otherSigner(t)}); err == nil || !strings.Contains(err.Error(), "bye winter2023") {
		t.Errorf("without a password: %v", err)
	}

	// the script's error output and exit message after a key login
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(password)
	target := Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner, Password: password, KnownHostKey: srv.HostKeyFingerprint()}
	srv.SetOutput("", 0)
	var msgs []string
	for _, text := range []string{"winter2023", password} {
		srv.SetStderr("tried " + text)
		srv.SetExitSignal("TERM", "tried "+text)
		_, err := Run(ctx, target)
		if err == nil || strings.Contains(err.Error(), "tried") || !strings.Contains(err.Error(), noteNotSent) ||
			!strings.Contains(err.Error(), `from signal "TERM"`) {
			t.Errorf("script with %q: %v", text, err)
			continue
		}
		msgs = append(msgs, err.Error())
	}
	if len(msgs) == 2 && msgs[0] != msgs[1] {
		t.Errorf("the error tells the texts apart:\n%s\n%s", msgs[0], msgs[1])
	}

	// lsblk's JSON errors quote the output; for a password, only the place
	srv.SetStderr("")
	srv.SetExitSignal("", "")
	srv.SetOutput("==== meshi-inspect: uname ====\nx86_64\n==== meshi-inspect: lsblk ====\n{x"+password+"\n==== meshi-inspect: end ====\n", 0)
	if _, err := Run(ctx, target); err == nil || !strings.HasSuffix(err.Error(), "reading lsblk's output: not valid JSON (at byte 2)") {
		t.Errorf("lsblk: %v", err)
	}
	if _, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner}); err == nil || !strings.Contains(err.Error(), "invalid character 'x'") {
		t.Errorf("lsblk without a password: %v", err)
	}

	// of the methods a server offers, only the standard ones are named
	l := &logins{target: &target, started: true, offered: []string{"publickey", "x-" + password}, keyTried: true}
	if got := l.refusal(nil); strings.Contains(got, "x-") || !strings.Contains(got, "it offers publickey") {
		t.Errorf("offered methods: %q", got)
	}
}

// TestRunOtherPasswords: a server may know a password that the login does
// not send, as that of the account where the host has a login of its own.
// Nothing that the server says shows then, whatever it is and also where the
// login sent another password, and an answer with any of them is refused.
func TestRunOtherPasswords(t *testing.T) {
	const sent, other = "sent-5Rt8Wq2Zx", "Other-7Kd2Mv9"
	ctx := context.Background()
	between := startDisconnecting(t)
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(sent)
	for name, target := range map[string]Target{
		"a key": {Signer: srv.ClientSigner}, "a password": {Password: sent}, "both": {Signer: srv.ClientSigner, Password: sent},
	} {
		target.Address, target.Port, target.KnownHostKey = srv.Host, srv.Port, srv.HostKeyFingerprint()
		target.OtherPasswords = []string{"", other}
		same := func(what string, fails func(text string) (string, error)) {
			t.Helper()
			var msgs []string
			for _, text := range []string{"winter2023", "winter2023 " + other} {
				note, err := fails(text)
				if err == nil || strings.Contains(err.Error(), "winter2023") || !strings.HasSuffix(err.Error(), note) {
					t.Errorf("%s: %s with %q: %v", name, what, text, err)
					continue
				}
				msgs = append(msgs, err.Error())
			}
			if len(msgs) == 2 && msgs[0] != msgs[1] {
				t.Errorf("%s: the error tells the texts apart:\n%s\n%s", name, msgs[0], msgs[1])
			}
		}
		same("the script", func(text string) (string, error) {
			srv.SetOutput("", 0)
			srv.SetStderr("tried " + text)
			srv.SetExitSignal("TERM", "tried "+text)
			_, err := Run(ctx, target)
			return "; " + noteOther, err
		})
		same("a disconnect", func(text string) (string, error) {
			between.Set("bye " + text)
			hung := target
			hung.Address, hung.Port = between.host, between.port
			_, err := Run(ctx, hung)
			return "; " + noteOther, err
		})
		srv.SetStderr("")
		srv.SetExitSignal("", "")
		same("lsblk", func(text string) (string, error) {
			srv.SetOutput("==== meshi-inspect: uname ====\nx86_64\n==== meshi-inspect: lsblk ====\n{"+text+"\n==== meshi-inspect: end ====\n", 0)
			_, err := Run(ctx, target)
			return "not valid JSON (at byte 2)", err
		})
		for _, password := range []string{strings.ToLower(other), other, target.Password} {
			if password == "" {
				continue
			}
			srv.SetOutput(strings.ReplaceAll(inspecttest.AMDRyzenNVMe, "AMD Ryzen 5 3600 6-Core Processor", "AMD "+password), 0)
			if res, err := Run(ctx, target); !errors.Is(err, ErrPasswordInAnswer) || res != nil {
				t.Errorf("%s: an answer with %q: %v", name, password, err)
			}
		}
		srv.SetOutput(inspecttest.AMDRyzenNVMe, 0)
		srv.SetDisks(strings.Replace(inspecttest.DisksData, "label=backup", "label="+other, 1))
		if res, err := Run(ctx, target); err != nil || res.Disks.Survey != nil || res.Disks.Reason != ErrPasswordInAnswer.Error() {
			t.Errorf("%s: the disks: %v, %+v", name, err, res)
		}
		srv.SetDisks(inspecttest.DisksData)
		if res, err := Run(ctx, target); err != nil || res.Disks.Survey == nil {
			t.Errorf("%s: the server as it is: %v, %+v", name, err, res)
		}
		l := &logins{target: &target, started: true, offered: []string{"publickey", "x-" + other}}
		if got := l.refusal(nil); strings.Contains(got, "x-") {
			t.Errorf("%s: offered methods: %q", name, got)
		}
	}

	// "" is no password
	srv.SetOutput("", 1)
	srv.SetStderr("winter2023")
	target := targetOf(srv)
	target.OtherPasswords = []string{""}
	if _, err := Run(ctx, target); err == nil || !strings.HasSuffix(err.Error(), ": winter2023") {
		t.Errorf("no other password: %v", err)
	}
}

// TestRunOwnWordsNotChecked: meshi's own words are never looked at for
// the password, so a password that is one of them ("refused",
// "password", "root") gives the same message as any other.
func TestRunOwnWordsNotChecked(t *testing.T) {
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword("the-one-on-the-server")
	want := ""
	for _, pw := range []string{"Xk7#pQ2!vL9z", "refused", "password", "root", "the server"} {
		_, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Password: pw, PasswordToNewHostKey: true})
		if !errors.Is(err, ErrLoginRefused) {
			t.Fatalf("password %q: %v", pw, err)
		}
		if want == "" {
			want = err.Error()
			if !strings.HasSuffix(want, "logging in as root: the server refused the password") {
				t.Errorf("refusal %q", want)
			}
		} else if err.Error() != want {
			t.Errorf("password %q: %q, want %q", pw, err, want)
		}
	}
}

// TestRunStderrCut: the error output is kept to maxStderr bytes; for a
// target with a password, an error output that was cut is left out, so
// that a password across the cut does not show in part.
func TestRunStderrCut(t *testing.T) {
	const password = "Correct-Horse-Battery-Staple-42"
	ctx := context.Background()
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword(password)
	srv.SetOutput("==== meshi-inspect: uname ====\nx86_64\n", 1)
	srv.SetStderr(strings.Repeat("x", maxStderr-12) + " " + password + "\n")
	_, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Password: password, KnownHostKey: srv.HostKeyFingerprint()})
	if err == nil || strings.Contains(err.Error(), password[:8]) || strings.Contains(err.Error(), "xxxx") || !strings.Contains(err.Error(), noteCut) {
		t.Errorf("cut error output: %v", err)
	}
	// without a password, the kept part shows, no more
	_, err = Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner})
	if err == nil || !strings.Contains(err.Error(), "xxxx") || len(err.Error()) > maxStderr+200 {
		t.Errorf("cut error output without a password: %d bytes, %.200v", len(err.Error()), err)
	}
}

// TestLimitedBuffer: io.Copy (as x/crypto fills a session's output)
// keeps max bytes and reads the rest.
func TestLimitedBuffer(t *testing.T) {
	for _, tt := range []struct {
		n   int
		cut bool
	}{{10, false}, {9, false}, {11, true}, {100000, true}} {
		b := &limitedBuffer{max: 10}
		src := strings.NewReader(strings.Repeat("y", tt.n))
		n, err := io.Copy(b, src)
		if err != nil || n != int64(tt.n) || b.Len() != min(tt.n, 10) || b.cut != tt.cut || src.Len() != 0 {
			t.Errorf("%d bytes: copied %d (%v), kept %d, cut %v", tt.n, n, err, b.Len(), b.cut)
		}
	}
}
