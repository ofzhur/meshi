// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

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

func TestRunFailures(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	ctx := context.Background()

	// a key the server does not take
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(other)
	_, err := Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: signer})
	if err == nil || !strings.Contains(err.Error(), "logging in as root") {
		t.Errorf("wrong key: %v", err)
	}

	// the script fails before its end
	srv.SetOutput("==== meshi-inspect: uname ====\nx86_64\n", 127)
	_, err = Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner})
	if err == nil || !strings.Contains(err.Error(), "running the inspection script") {
		t.Errorf("failed script: %v", err)
	}
	// it exits 0 with garbage
	srv.SetOutput("hello\n", 0)
	_, err = Run(ctx, Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner})
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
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
	if err == nil || !strings.Contains(err.Error(), "connecting") {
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
