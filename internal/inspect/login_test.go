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
	if !in.ByKey || in.HostKey != srv.HostKeyFingerprint() {
		t.Errorf("by key: %t, host key %s", in.ByKey, in.HostKey)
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
	if in.ByKey {
		t.Error("the password let meshi in, and the login says it was the key")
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
	if _, err := LogIn(context.Background(), target, time.Minute); !errors.Is(err, ErrHostKeyMismatch) {
		t.Errorf("got %v", err)
	}
	if n := len(srv.Attempts()); n != seen {
		t.Errorf("%d attempts at a server with another host key", n-seen)
	}
}
