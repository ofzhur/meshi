// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestHostKey: the key is the one that a login records, also of a host
// certificate, and the server sees no login.
func TestHostKey(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetPassword("correct horse battery staple")
	for _, name := range []string{"a key", "a certificate", "another key"} {
		switch name {
		case "a certificate":
			if err := srv.PresentCertificate(); err != nil {
				t.Fatal(err)
			}
		case "another key":
			if err := srv.RotateHostKey(); err != nil {
				t.Fatal(err)
			}
		}
		before := len(srv.Attempts())
		print, typ, err := HostKey(t.Context(), srv.Host, srv.Port, nil)
		if err != nil || typ != ssh.KeyAlgoED25519 || print != srv.HostKeyFingerprint() {
			t.Errorf("%s: %s %s (%v), want %s", name, print, typ, err, srv.HostKeyFingerprint())
		}
		if a := srv.Attempts(); len(a) != before {
			t.Errorf("%s: the server saw logins: %s", name, methods(a[before:]))
		}
		if res, err := Run(t.Context(), targetOf(srv)); err != nil || res.HostKey != print {
			t.Errorf("%s: a login records %+v (%v), want %s", name, res, err, print)
		}
	}
	if n := len(srv.Commands()); n != 3 {
		t.Errorf("%d commands ran, want those of the 3 logins", n)
	}
}

// listen answers each connection with handle.
func listen(t *testing.T, handle func(net.Conn)) (port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				handle(c)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// TestHostKeyOfSeveral: of a server's keys HostKey reads the one that a
// login sees, ECDSA first and then RSA, as docs say for who confirms a key
// by hand. The server hears no user name: SSH says it in the first request
// to log in, and there is none.
func TestHostKeyOfSeveral(t *testing.T) {
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		want string
		keys []any
	}{
		{ssh.KeyAlgoECDSA256, []any{ed, rs, ec}},
		{ssh.KeyAlgoRSA, []any{ed, rs}},
		{ssh.KeyAlgoED25519, []any{ed}},
	} {
		requests, ended := make(chan string, 8), make(chan error, 8)
		cfg := &ssh.ServerConfig{
			PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, errors.New("refused") },
			AuthLogCallback:   func(c ssh.ConnMetadata, method string, _ error) { requests <- c.User() + " " + method },
		}
		var want ssh.PublicKey
		for _, key := range tt.keys {
			signer, err := ssh.NewSignerFromKey(key)
			if err != nil {
				t.Fatal(err)
			}
			cfg.AddHostKey(signer)
			if signer.PublicKey().Type() == tt.want {
				want = signer.PublicKey()
			}
		}
		port := listen(t, func(c net.Conn) {
			_, _, _, err := ssh.NewServerConn(c, cfg)
			ended <- err
		})
		print, typ, err := HostKey(t.Context(), "127.0.0.1", port, nil)
		if err != nil || typ != tt.want || print != ssh.FingerprintSHA256(want) {
			t.Errorf("%d keys: %s %s (%v), want the one of %s", len(tt.keys), print, typ, err, tt.want)
		}
		if err := <-ended; err == nil || len(requests) != 0 {
			t.Errorf("%d keys: the server had %d requests to log in (%v)", len(tt.keys), len(requests), err)
		}
		// a login to that key goes on, one to any other does not
		target := Target{Address: "127.0.0.1", Port: port, User: "debian", Signer: otherSigner(t), KnownHostKey: print}
		if _, err := Run(t.Context(), target); !errors.Is(err, ErrLoginRefused) {
			t.Errorf("%d keys: a login to the key it read: %v", len(tt.keys), err)
		}
		if got := <-requests; got != "debian none" {
			t.Errorf("%d keys: the login's first request is %q", len(tt.keys), got)
		}
	}
}

// TestHostKeyProblems: why there is no key, in meshi's own words.
func TestHostKeyProblems(t *testing.T) {
	const planted = "planted-by-the-server"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	silent := listen(t, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
	hangs := func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	unreachable := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New(planted) }
	for _, tt := range []struct {
		name string
		port int
		dial func(context.Context, string, string) (net.Conn, error)
		want string
	}{
		{"refused", closed, nil, "the server refuses connections on port "},
		{"takes the connection and says nothing", silent, nil, "nothing answered on port "},
		{"no answer to the connection", 22, hangs, "nothing answered on port "},
		{"no way there", 22, unreachable, "nothing answered on port "},
		{"not SSH", listen(t, func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 400 "+planted+"\r\n\r\n") }), nil, "what answers on port "},
		{"hangs up", listen(t, func(net.Conn) {}), nil, "what answers on port "},
		{"SSH, and then something else", listen(t, func(c net.Conn) { _, _ = io.WriteString(c, "SSH-2.0-x\r\n"+planted+planted) }), nil, "what answers on port "},
	} {
		// as long as the machine needs for the ones that do answer
		limit := HostKeyTimeout
		want := tt.want + strconv.Itoa(tt.port)
		switch tt.want {
		case "nothing answered on port ":
			limit = time.Second
			want += " within 1 seconds"
		case "what answers on port ":
			want += " did not show an SSH host key"
		}
		key, err := hostKey(t.Context(), "127.0.0.1", tt.port, tt.dial, limit)
		if key != nil || !errors.Is(err, ErrNoHostKey) || err.Error() != want {
			t.Errorf("%s: %v, %v, want %q", tt.name, key, err, want)
		}
		if silent := errors.Is(err, ErrNoAnswer); silent != (tt.want == "nothing answered on port ") {
			t.Errorf("%s: a server that did not answer: %t", tt.name, silent)
		}
	}

	// whoever asked went away: that is no word about the server
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, dial := range map[string]func(context.Context, string, string) (net.Conn, error){"dialing": hangs, "connected": func(_ context.Context, network, addr string) (net.Conn, error) { return net.Dial(network, addr) }} {
		if _, _, err := HostKey(ctx, "127.0.0.1", silent, dial); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoHostKey) {
			t.Errorf("%s: %v, want the context's error", name, err)
		}
	}
	if got := noHostKey("nothing answered on port %d within %s", 22, inWords(HostKeyTimeout)).Error(); !strings.HasSuffix(got, "within 10 seconds") {
		t.Errorf("%q", got)
	}
}
