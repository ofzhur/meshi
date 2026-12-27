// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestLogIn: a login is the connection and what let meshi in. It ends with its
// context, unless it is released.
func TestLogIn(t *testing.T) {
	srv := startServer(t, inspecttest.AmpereArm64)
	srv.SetPassword("Planted-Pw-7Qx")
	target := Target{Address: srv.Host, Port: srv.Port, Signer: srv.ClientSigner, Password: "Planted-Pw-7Qx", KnownHostKey: srv.HostKeyFingerprint()}
	run := func(in *Login) error {
		session, err := in.Client.NewSession()
		if err != nil {
			return err
		}
		defer session.Close()
		return session.Run("true")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	in, err := LogIn(ctx, target, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !in.ByKey || in.ByPassword || in.HostKey != srv.HostKeyFingerprint() {
		t.Errorf("by key: %t, by password: %t, host key %s", in.ByKey, in.ByPassword, in.HostKey)
	}
	if err := run(in); err != nil {
		t.Errorf("a command: %v", err)
	}
	cancel()
	if err := in.Client.Wait(); err == nil {
		t.Error("the connection outlived the context of its login")
	}
	in.Close()

	// released, it does
	target.Signer = nil
	short, end := context.WithTimeout(context.Background(), time.Minute)
	defer end()
	if in, err = LogIn(short, target, time.Minute); err != nil {
		t.Fatal(err)
	}
	if in.ByKey || !in.ByPassword {
		t.Errorf("the password let meshi in, and the login says by key: %t, by password: %t", in.ByKey, in.ByPassword)
	}
	in.Release()
	end()
	if err := run(in); err != nil {
		t.Errorf("a command after the context of the login: %v", err)
	}
	in.Close()
	if err := run(in); err == nil {
		t.Error("the connection is there after Close")
	}

	// and nothing goes to another host key
	seen := len(srv.Attempts())
	target.KnownHostKey = "SHA256:other"
	_, err = LogIn(context.Background(), target, time.Minute)
	var other *HostKeyError
	if !errors.Is(err, ErrHostKeyMismatch) || !errors.As(err, &other) || other.Shown != srv.HostKeyFingerprint() || other.Known != "SHA256:other" {
		t.Errorf("got %v (%+v)", err, other)
	}
	if n := len(srv.Attempts()); n != seen {
		t.Errorf("%d attempts at a server with another host key", n-seen)
	}
}

// TestTriedOf: a login that the server refused says what it brought, for whoever
// tells a person in words of their own.
func TestTriedOf(t *testing.T) {
	const password = "Planted-Pw-7Qx"
	other := startServer(t, inspecttest.AmpereArm64)
	for _, tt := range []struct {
		name     string
		server   func(*inspecttest.Server)
		key      bool
		password string
		want     Tried
	}{
		{"the key alone", nil, true, "", Tried{Key: true}},
		{"the password alone", nil, false, "another", Tried{Password: true}},
		{"both", nil, true, "another", Tried{Key: true, Password: true}},
		{"a server that takes no key", func(s *inspecttest.Server) { s.SetMethods(inspecttest.MethodPassword) }, true, "another", Tried{Password: true}},
		{"neither", func(s *inspecttest.Server) { s.SetMethods(inspecttest.MethodPassword) }, true, "", Tried{}},
		{"a server that asks for more", func(s *inspecttest.Server) {
			s.SetMethods(inspecttest.MethodKeyboardInteractive)
			s.SetSecondFactor("New password: ")
		}, false, password, Tried{Password: true, MoreAsked: true}},
	} {
		srv := startServer(t, inspecttest.AmpereArm64)
		srv.SetPassword(password)
		if tt.server != nil {
			tt.server(srv)
		}
		target := Target{Address: srv.Host, Port: srv.Port, Password: tt.password, KnownHostKey: srv.HostKeyFingerprint()}
		if tt.key {
			// a key that is not on the server
			target.Signer = other.ClientSigner
		}
		_, err := LogIn(context.Background(), target, time.Minute)
		if got := TriedOf(err); !errors.Is(err, ErrLoginRefused) || got != tt.want {
			t.Errorf("%s: %v, %+v, want %+v", tt.name, err, got, tt.want)
		}
	}
	if got := TriedOf(errors.New("another error")); got != (Tried{}) {
		t.Errorf("got %+v", got)
	}
}
