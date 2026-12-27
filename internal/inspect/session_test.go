// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// TestRunAsSession: however a command ends, connection says of it what x/crypto's own
// Session says.
func TestRunAsSession(t *testing.T) {
	type request struct {
		kind    string
		payload []byte
	}
	status := func(n uint32) request {
		return request{"exit-status", ssh.Marshal(struct{ Status uint32 }{n})}
	}
	signal := func(name, message string) request {
		return request{"exit-signal", ssh.Marshal(struct {
			Signal      string
			CoreDumped  bool
			Error, Lang string
		}{name, false, message, "en"})}
	}
	srv := startServer(t, "")
	in, err := LogIn(t.Context(), targetOf(srv), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	for name, tt := range map[string]struct {
		ends []request
		want string // a part of the error; "" for none
		code int
	}{
		"0":                          {[]request{status(0)}, "", 0},
		"1":                          {[]request{status(1)}, "Process exited with status 1", 1},
		"the highest":                {[]request{status(1<<32 - 1)}, "Process exited with status 4294967295", 1<<32 - 1},
		"two":                        {[]request{status(3), status(0)}, "", 0},
		"none":                       {nil, "exited without exit status or exit signal", 0},
		"a signal":                   {[]request{signal("KILL", "")}, `Process exited with status 137 from signal "KILL"`, 137},
		"a signal with a message":    {[]request{signal("X@example.com", "no")}, `Process exited with status 128 from signal "X@example.com". Reason was: "no"`, 128},
		"a signal and a status":      {[]request{signal("TERM", ""), status(3)}, `Process exited with status 3 from signal "TERM"`, 3},
		"a status with more in it":   {[]request{{"exit-status", []byte{0, 0, 0, 2, 9}}}, "Process exited with status 2", 2},
		"a status without a number":  {[]request{{"exit-status", nil}, status(0)}, "malformed exit-status", 0},
		"a status cut":               {[]request{status(4), {"exit-status", []byte{0, 0, 0}}, status(0)}, "malformed exit-status", 0},
		"a signal without a name":    {[]request{{"exit-signal", nil}, status(0)}, "ssh: ", 0},
		"a signal cut":               {[]request{{"exit-signal", []byte{0, 0, 0, 4, 'K', 'I'}}, status(0)}, "ssh: ", 0},
		"a signal with more in it":   {[]request{{"exit-signal", append(signal("KILL", "").payload, 1)}, status(0)}, "ssh: ", 0},
		"an unknown request, status": {[]request{{"x@example.com", nil}, status(5)}, "Process exited with status 5", 5},
	} {
		srv.SetHostile(inspecttest.Hostile{Started: func(_ string, ch ssh.Channel, _ ssh.Conn) {
			for _, r := range tt.ends {
				_, _ = ch.SendRequest(r.kind, false, r.payload)
			}
			_ = ch.Close()
		}})
		session, err := in.Client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		theirs := session.Run("true")
		session.Close()
		c := connection{client: in.Client, from: newIntake(nil)}
		ours := c.run(t.Context(), "true", strings.NewReader(""), io.Discard, io.Discard)
		if fmt.Sprintf("%T %v", ours, ours) != fmt.Sprintf("%T %v", theirs, theirs) {
			t.Errorf("%s: got %T %v, and x/crypto says %T %v", name, ours, ours, theirs, theirs)
		}
		if tt.want == "" && ours != nil || tt.want != "" && (ours == nil || !strings.Contains(ours.Error(), tt.want)) {
			t.Errorf("%s: got %v, want %q", name, ours, tt.want)
		}
		code, err := c.Run(t.Context(), "true", strings.NewReader(""), io.Discard, io.Discard)
		var exit *ssh.ExitError
		if code != tt.code || (err == nil) != (ours == nil || errors.As(ours, &exit)) {
			t.Errorf("%s: got the exit code %d and %v, want %d", name, code, err, tt.code)
		}
	}
}

// TestEnds: ends waits for f, and a moment longer than the context for one that ends with
// the connection; one that never does stays behind. A panic is the caller's.
func TestEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		after := func(d time.Duration, limit time.Duration) (bool, time.Duration) {
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			began := time.Now()
			ended := ends(ctx, func() { time.Sleep(d) })
			return ended, time.Since(began)
		}
		for _, tt := range []struct {
			takes, limit time.Duration
			ended        bool
			want         time.Duration
		}{
			{time.Second, time.Minute, true, time.Second},
			{time.Minute + endTakes/2, time.Minute, true, time.Minute + endTakes/2},
			{time.Hour, time.Minute, false, time.Minute + endTakes},
		} {
			if ended, took := after(tt.takes, tt.limit); ended != tt.ended || took != tt.want {
				t.Errorf("%s within %s: ended %t after %s, want %t after %s", tt.takes, tt.limit, ended, took, tt.ended, tt.want)
			}
		}
		func() {
			defer func() {
				if got := recover(); got != "broken" {
					t.Errorf("the caller got the panic %v", got)
				}
			}()
			ends(t.Context(), func() { panic("broken") })
		}()
		time.Sleep(time.Until(start.Add(2 * time.Hour))) // for the one that stayed behind
	})
}

// endless is a server that sends as much as anybody takes, until it is closed.
type endless struct {
	net.Conn
	closed chan struct{}
}

func (e *endless) Read(b []byte) (int, error) {
	select {
	case <-e.closed:
		return 0, net.ErrClosed
	default:
		return len(b), nil
	}
}

func (e *endless) Close() error {
	close(e.closed)
	return nil
}

// TestIntake: an inspection takes no more than maxLogin until it is logged in, then no
// more than maxUnread beside the output that it reads, and maxTaken in all; whoever waits
// for more learns that the connection was closed.
func TestIntake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const piece = 32 << 10
		in := newIntake(&endless{closed: make(chan struct{})})
		var taken int64
		over := make(chan error)
		go func() {
			b := make([]byte, piece)
			for {
				n, err := in.Read(b)
				if err != nil {
					over <- err
					return
				}
				taken += int64(n)
			}
		}()
		out := in.output(io.Discard)
		synctest.Wait()
		if taken != maxLogin {
			t.Errorf("nobody is logged in, and it took %d bytes, want %d", taken, maxLogin)
		}
		in.loggedIn()
		synctest.Wait()
		if taken != maxUnread {
			t.Errorf("nobody reads, and it took %d bytes, want %d", taken, maxUnread)
		}
		if _, err := out.Write(make([]byte, 3*piece)); err != nil {
			t.Error(err)
		}
		synctest.Wait()
		if want := int64(maxUnread + 3*piece); taken != want {
			t.Errorf("%d bytes were read, and it took %d, want %d", 3*piece, taken, want)
		}
		for range 2 * maxTaken / piece {
			_, _ = out.Write(make([]byte, piece))
		}
		synctest.Wait()
		if taken != maxTaken {
			t.Errorf("all that comes is read, and it took %d bytes, want %d", taken, maxTaken)
		}
		_ = in.Close()
		if err := <-over; !errors.Is(err, net.ErrClosed) {
			t.Errorf("a connection that was closed: %v", err)
		}
	})
}
