// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// This file runs a command on a server that meshi is logged in to, so that it ends in
// time whatever the server does (docs/design.md, "Inspection").

// connection is a Session on the SSH connection of an inspection.
type connection struct {
	client *ssh.Client
	// from counts what comes on it.
	from *intake
}

// Run runs a command in a session of its own. When ctx ends it closes the
// connection, as nothing else ends a command that hangs.
func (c connection) Run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	err := c.run(ctx, command, stdin, stdout, stderr)
	var notOpened *notOpenedError
	var exit *ssh.ExitError
	switch {
	case errors.As(err, &notOpened):
		return 0, err
	case ctx.Err() != nil:
		return 0, ctx.Err()
	case errors.As(err, &exit):
		return exit.ExitStatus(), nil
	}
	return 0, err
}

// run is Run with the errors of ssh.Session's own Run, and a notOpenedError where the
// server opened no session. After ctx ended, what waits on the library may go on for
// itself (ends): stdout and stderr are nobody else's then.
func (c connection) run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) error {
	stop := context.AfterFunc(ctx, func() { c.client.Close() })
	defer stop()
	var err error
	if !ends(ctx, func() {
		client := &ssh.Client{Conn: listening{c.client.Conn}}
		var session *ssh.Session
		if session, err = client.NewSession(); err != nil {
			err = &notOpenedError{err}
			return
		}
		defer session.Close()
		session.Stdin, session.Stdout, session.Stderr = stdin, c.from.output(stdout), c.from.output(stderr)
		err = session.Run(command)
	}) {
		return ctx.Err()
	}
	return err
}

// notOpenedError is the error of a command whose session the server did not open.
type notOpenedError struct{ err error }

func (e *notOpenedError) Error() string { return "opening a session: " + e.err.Error() }
func (e *notOpenedError) Unwrap() error { return e.err }

// endTakes is how long what waits on a connection gets to end once that is closed.
const endTakes = time.Second

// ends runs f, which waits for a server on a connection that is closed when ctx ends,
// and says whether f ended. That it does not end soon after the connection is one state
// of x/crypto: it asked the server for new keys, which it does after 1 GiB, and the
// server does not answer that, but has the library answer it 64 times more and then
// sends something else. No inspection takes as much (maxTaken), nor does a login of a
// terminal. Should it come to it all the same, f stays behind, with what the library
// holds of the connection, and the caller goes on.
func ends(ctx context.Context, f func()) bool {
	done := make(chan struct{})
	var panicked any
	go func() {
		defer close(done)
		// a panic is the caller's, whose controller goes on after it
		defer func() { panicked = recover() }()
		f()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		select {
		case <-done:
		case <-time.After(endTakes):
			return false
		}
	}
	if panicked != nil {
		panic(panicked)
	}
	return true
}

// listening is a connection of x/crypto that reads what the server asks for in a
// session as long as the session is there.
//
// ssh.Session does not: it stops at an exit status or an exit signal that it cannot
// read. 16 more requests, and the library reads nothing of the connection any more, also
// not that it ended. Whoever waits there then waits for good.
type listening struct{ ssh.Conn }

func (c listening) OpenChannel(kind string, data []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	ch, requests, err := c.Conn.OpenChannel(kind, data)
	if err != nil {
		return nil, nil, err
	}
	heard := make(chan *ssh.Request)
	go func() {
		defer close(heard)
		for r := range requests {
			heard <- r
			if unreadable(r) {
				ssh.DiscardRequests(requests)
			}
		}
	}()
	return ch, heard, nil
}

// unreadable says whether ssh.Session reads no request after r.
func unreadable(r *ssh.Request) bool {
	switch r.Type {
	case "exit-status":
		return len(r.Payload) < 4
	case "exit-signal":
		var signal struct {
			Signal      string
			CoreDumped  bool
			Error, Lang string
		}
		return ssh.Unmarshal(r.Payload, &signal) != nil
	}
	return false
}

// The bounds of what an inspection takes from a server. What it keeps is far less
// (maxOutput, disks.MaxOutput, maxAge).
//
// What came last can stay behind until meshi restarts, whether the server let meshi in or
// not. x/crypto stops reading its queue of packets at the first that breaks the protocol,
// or when it cannot send an answer. If the queue is full then, the goroutine that fills it
// waits for good, and up to three more wait for that one. Only the library could end them,
// so maxLogin and maxUnread bound what they hold.
const (
	// maxTaken is how much it takes in all: half of what has x/crypto ask for new
	// keys (ends).
	maxTaken = 512 << 20
	// maxUnread is how much of that may be anything but output that was read: what
	// the library holds, and what the packets are beside their text. It is more than
	// SSH's window of 2 MiB costs a server that sends its output in usual pieces.
	maxUnread = 3 << 20
	// maxLogin is how much may come before somebody is logged in: keys, methods and a
	// banner.
	maxLogin = 1 << 20
)

// intake is the connection of an inspection. SSH's window bounds the text that nobody
// has read yet, but x/crypto keeps each packet by itself: 2 MiB in packets of one byte
// take more than 90 MiB, and a server that takes no answers from meshi has it hold them.
// So an intake counts what comes, however it is packed, and reads no more beyond its
// bounds: the server waits then, until the time is over. (sshlogin.Line, for a terminal,
// cannot count so: that is open for hours, and may show more than any bound.)
type intake struct {
	net.Conn

	mu sync.Mutex
	// change wakes who waits to read: output was read, or the connection is closed.
	change *sync.Cond
	// came counts what the server sent, and read the output of commands in it that was
	// read. The difference is less than unread: maxLogin, and then maxUnread.
	came, read, unread int64
	closed             bool
}

func newIntake(conn net.Conn) *intake {
	in := &intake{Conn: conn, unread: maxLogin}
	in.change = sync.NewCond(&in.mu)
	return in
}

func (in *intake) Read(b []byte) (int, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for !in.closed && (in.came >= maxTaken || in.came-in.read >= in.unread) {
		in.change.Wait()
	}
	in.mu.Unlock()
	n, err := in.Conn.Read(b)
	in.mu.Lock()
	in.came += int64(n)
	return n, err
}

// loggedIn has the intake take what an inspection needs that is logged in.
func (in *intake) loggedIn() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.unread = maxUnread
	in.change.Broadcast()
}

func (in *intake) Close() error {
	in.mu.Lock()
	in.closed = true
	in.change.Broadcast()
	in.mu.Unlock()
	return in.Conn.Close()
}

// output has the intake count what is written to w as read. It has Write alone, as
// limitedBuffer does.
func (in *intake) output(w io.Writer) io.Writer { return &counted{w, in} }

type counted struct {
	to io.Writer
	in *intake
}

func (c *counted) Write(b []byte) (int, error) {
	n, err := c.to.Write(b)
	c.in.mu.Lock()
	defer c.in.mu.Unlock()
	c.in.read += int64(len(b))
	c.in.change.Broadcast()
	return n, err
}
