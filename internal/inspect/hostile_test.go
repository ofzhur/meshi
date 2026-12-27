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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of servers that do what no SSH server does, to hold an inspection and the
// worker that runs it, or the memory of meshi, for good.

// returns is what Run gives back; a Run that does not return ends the test.
func returns(t *testing.T, ctx context.Context, target Target) (*Result, error) {
	t.Helper()
	type result struct {
		res *Result
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := Run(ctx, target)
		done <- result{res, err}
	}()
	select {
	case r := <-done:
		return r.res, r.err
	case <-time.After(30 * time.Second):
		t.Fatal("the inspection does not return")
	}
	return nil, nil
}

// stages are the commands of an inspection by what they are for.
var stages = map[string]string{"hardware": Command, "acquisition": AcquireCommand, "disks": LookCommand, "age": AgeCommand}

// whole is an inspection with all of its commands, of which one is at command.
func whole(srv *inspecttest.Server, command string) Target {
	target := targetOf(srv)
	target.Age = true
	if command == AcquireCommand {
		target.Mode = ModeAcquire
	}
	return target
}

// overIn fails unless res and err are those of an inspection whose time was over in
// the command.
func overIn(t *testing.T, srv *inspecttest.Server, command string, res *Result, err error) {
	t.Helper()
	switch command {
	case Command, AcquireCommand:
		want := "inspecting " + srv.Addr + ": the inspection script did not finish in time (an inspection may take 1m0s)"
		if command == AcquireCommand {
			want = "inspecting " + srv.Addr + ": the acquisition script did not finish in time (an acquisition may take 3m0s)"
		}
		if err == nil || err.Error() != want {
			t.Errorf("got %v, want %q", err, want)
		}
		return
	}
	switch {
	case err != nil:
		t.Error(err)
	case len(res.Hardware.Disks) != 2 || res.Age == nil || res.Age.Problem != ageNoAnswer:
		t.Errorf("got %+v, %+v", res.Hardware, res.Age)
	case command == LookCommand && res.Disks.Reason != "the look did not end within 60 seconds",
		command == AgeCommand && res.Disks.Survey == nil:
		t.Errorf("the look came to %+v", res.Disks)
	}
}

// TestRunNonsense: a server that sends an end that cannot be read, and more requests
// than x/crypto keeps for somebody who does not read them, keeps no inspection from
// its end: not when the time is over, and not when the command ends as it should.
func TestRunNonsense(t *testing.T) {
	for name, command := range stages {
		for _, end := range []string{"exit-status", "exit-signal"} {
			for _, asked := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, before the command: %t", name, end, asked), func(t *testing.T) {
					t.Parallel()
					srv := startServer(t, inspecttest.AMDRyzenNVMe)
					hostile := func(f func(string, ssh.Channel, ssh.Conn)) {
						if asked {
							srv.SetHostile(inspecttest.Hostile{Asked: f})
						} else {
							srv.SetHostile(inspecttest.Hostile{Started: f})
						}
					}
					ctx, late := lateContext(t)
					hostile(func(is string, ch ssh.Channel, conn ssh.Conn) {
						if is != command {
							return
						}
						inspecttest.Nonsense(ch, end)
						time.Sleep(200 * time.Millisecond) // for what came to be read
						late()
						_ = conn.Wait()
					})
					res, err := returns(t, ctx, whole(srv, command))
					overIn(t, srv, command, res, err)

					// what the command says counts all the same, as it did for a server
					// that sends fewer requests
					hostile(func(is string, ch ssh.Channel, _ ssh.Conn) {
						if is == command {
							inspecttest.Nonsense(ch, end)
						}
					})
					res, err = returns(t, t.Context(), whole(srv, command))
					switch {
					case err != nil || len(res.Hardware.Disks) != 2:
						t.Errorf("got %+v, %v", res, err)
					case (res.Disks.Reason == "the server refused the look, or the connection to it ended") != (command == LookCommand):
						t.Errorf("the look came to %+v", res.Disks)
					case (res.Age.Problem == ageNoAnswer) != (command == AgeCommand):
						t.Errorf("the age came to %+v", res.Age)
					}
				})
			}
		}
	}
}

// stuckConn is a connection from which nothing comes any more once it is stuck, not
// even that it was closed: so x/crypto looks from outside when a server brought it to a
// stop.
type stuckConn struct {
	net.Conn
	stuck atomic.Bool
	freed chan struct{}
}

func (c *stuckConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if c.stuck.Load() {
		<-c.freed
		return 0, io.EOF
	}
	return n, err
}

// TestRunStuck: where x/crypto itself does not notice that the connection was closed,
// an inspection ends all the same.
func TestRunStuck(t *testing.T) {
	const login = "login"
	for name, command := range stages {
		for _, at := range []string{login, "asked", "started"} {
			if at == login && command != Command {
				continue
			}
			t.Run(name+", "+at, func(t *testing.T) {
				t.Parallel()
				srv := startServer(t, inspecttest.AMDRyzenNVMe)
				conn := &stuckConn{freed: make(chan struct{})}
				conn.stuck.Store(at == login)
				t.Cleanup(func() { close(conn.freed) })
				ctx, late := lateContext(t)
				stick := func(is string, _ ssh.Channel, c ssh.Conn) {
					if is != command {
						return
					}
					conn.stuck.Store(true)
					late()
					_ = c.Wait()
				}
				if at == "asked" {
					srv.SetHostile(inspecttest.Hostile{Asked: stick})
				} else {
					srv.SetHostile(inspecttest.Hostile{Started: stick})
				}
				target := whole(srv, command)
				target.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					c, err := new(net.Dialer).DialContext(ctx, network, addr)
					conn.Conn = c
					if at == login {
						late()
					}
					return conn, err
				}
				res, err := returns(t, ctx, target)
				if at == login {
					want := "inspecting " + srv.Addr + ": no SSH handshake in time (an inspection may take 1m0s)"
					if err == nil || err.Error() != want {
						t.Errorf("got %v, want %q", err, want)
					}
					return
				}
				overIn(t, srv, command, res, err)
			})
		}
	}
}

// greedyConn is the connection to a server that takes no answers from meshi once it is
// deaf. It counts what meshi reads.
type greedyConn struct {
	net.Conn
	deaf   atomic.Bool
	read   atomic.Int64
	closed chan struct{}
	once   sync.Once
}

func (c *greedyConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.read.Add(int64(n))
	return n, err
}

func (c *greedyConn) Write(b []byte) (int, error) {
	if c.deaf.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(b)
}

func (c *greedyConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// TestRunMemory: what an inspection costs meshi is bounded for a server that does all it
// can and takes no answers: output in packets of one byte, or requests as long as SSH
// has them. So is what x/crypto keeps of it for good, where such a server fills the queue
// of the packets that came and brings the library to stop reading it. The inspection ends
// as ever.
func TestRunMemory(t *testing.T) {
	const mostTaken, most, mostLeft = 4 << 20, 6 << 20, 4 << 20
	long := []byte(strings.Repeat("x", 250<<10))
	// full fills the queue with packets of that size. Output of a kind that nobody knows
	// has the library's loop answer it, which waits as the server takes no answers; that
	// this fails in the end is what ends the loop.
	full := func(size int) func(ssh.Channel, ssh.Conn) error {
		return func(ch ssh.Channel, conn ssh.Conn) error {
			if _, err := ch.(interface{ Extended(uint32) io.ReadWriter }).Extended(7).Write(long[:100<<10]); err != nil {
				return err
			}
			for {
				if _, _, err := conn.SendRequest("x@example.com", false, long[:size]); err != nil {
					return err
				}
			}
		}
	}
	for name, send := range map[string]func(ssh.Channel, ssh.Conn) error{
		"a queue of the longest packets": full(250 << 10),
		"a queue that is let in whole":   full(160 << 10),
		"small pieces": func(ch ssh.Channel, _ ssh.Conn) error {
			_, err := ch.Write(long[:100<<10]) // whoever reads that waits to give the window back
			for err == nil {
				_, err = ch.Write([]byte{'z'})
			}
			return err
		},
		"long requests": func(ch ssh.Channel, conn ssh.Conn) error {
			_, err := ch.SendRequest("x@example.com", false, long)
			_, _, errAll := conn.SendRequest("x@example.com", false, long)
			go func() { _, _, _ = conn.OpenChannel("x@example.com", long) }()
			return errors.Join(err, errAll)
		},
	} {
		srv := startServer(t, inspecttest.AMDRyzenNVMe)
		conn := &greedyConn{closed: make(chan struct{})}
		began := make(chan struct{})
		srv.SetHostile(inspecttest.Hostile{Started: func(_ string, ch ssh.Channel, c ssh.Conn) {
			conn.deaf.Store(true)
			close(began)
			go func() { _, _ = ch.SendRequest("x@example.com", true, long) }() // its answer waits
			for send(ch, c) == nil {
			}
		}})
		target := targetOf(srv)
		target.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, network, addr)
			conn.Conn = c
			return conn, err
		}
		heap := func() int64 {
			var m runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m)
			return int64(m.HeapAlloc)
		}
		before := heap()
		ctx, late := lateContext(t)
		during := make(chan int64, 1)
		go func() {
			<-began
			for last := int64(-1); conn.read.Load() != last; time.Sleep(time.Second) {
				last = conn.read.Load()
			}
			during <- heap()
			late()
		}()
		res, err := returns(t, ctx, target)
		overIn(t, srv, Command, res, err)
		grown, read := <-during-before, conn.read.Load()
		left := heap() - before
		for end := time.Now().Add(10 * time.Second); left > mostLeft && time.Now().Before(end); left = heap() - before {
			time.Sleep(50 * time.Millisecond) // for what ends with the connection
		}
		t.Logf("%s: meshi took %d KiB, the heap grew by %d KiB, and %d KiB stay", name, read>>10, grown>>10, left>>10)
		if read > mostTaken || grown > most {
			t.Errorf("%s: meshi took %d KiB, and the heap grew by %d KiB, want %d and %d at most", name, read>>10, grown>>10, mostTaken>>10, most>>10)
		}
		if left > mostLeft {
			t.Errorf("%s: %d KiB stay behind, want %d at most", name, left>>10, mostLeft>>10)
		}
	}
}

// TestRunInPieces: the bounds leave room for a server that sends its answers in packets of
// one byte, and more of them than any real server has to say.
func TestRunInPieces(t *testing.T) {
	srv := startServer(t, inspecttest.AMDRyzenNVMe)
	srv.SetHostile(inspecttest.Hostile{Started: func(_ string, ch ssh.Channel, _ ssh.Conn) {
		for range 20 << 10 {
			if _, err := ch.Write([]byte{'\n'}); err != nil {
				return
			}
		}
	}})
	target := targetOf(srv)
	target.Age = true
	res, err := returns(t, t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hardware.Disks) != 2 || res.Disks.Survey == nil || res.Age.Problem != "" {
		t.Errorf("got %+v, %+v, %+v", res.Hardware, res.Disks, res.Age)
	}
}
