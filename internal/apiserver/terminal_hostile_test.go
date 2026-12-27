// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of servers that do what no SSH server does, to hold a terminal, or the
// memory of meshi, for good.

// nonsense sends an end that says nothing, and then requests that nobody knows:
// more than x/crypto holds for somebody who does not read them.
func nonsense(ch ssh.Channel, end string) {
	_, _ = ch.SendRequest(end, false, nil)
	for range 200 {
		if _, err := ch.SendRequest("x@example.com", false, nil); err != nil {
			return
		}
	}
}

// TestTerminalNonsense: a server that sends an end that cannot be read, and more
// requests than anybody takes, keeps no terminal from any of its ends.
func TestTerminalNonsense(t *testing.T) {
	for name, tt := range map[string]struct {
		request string
		end     func(*site, *page)
		reason  string
	}{
		"the page is closed":  {"exit-status", func(_ *site, p *page) { _ = p.ws.CloseNow() }, "closed"},
		"the session ends":    {"exit-signal", func(st *site, _ *page) { st.people.end("s-alice") }, "session-ended"},
		"the time is up":      {"exit-status", func(st *site, _ *page) { st.clock.Add(time.Hour) }, "time-limit"},
		"meshi stops":         {"exit-status", func(st *site, _ *page) { st.stop() }, "stopping"},
		"the server hangs up": {"exit-signal", nil, "exited"},
	} {
		t.Run(name, func(t *testing.T) {
			sshd := startSSH(t)
			sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
				nonsense(s, tt.request)
				_, _ = io.WriteString(s, "all sent")
				if tt.end != nil {
					_ = s.Conn.Wait()
				}
				return 0
			}})
			st := newSite(t, sshd, hostMods(knownKey(sshd)))
			if name == "the time is up" {
				st.config.set(parseConfig(t, terminalsYML+"  idleTimeout: 8h\n"))
			}
			st.listen()
			p := st.opens()
			if tt.end != nil {
				p.shows("all sent")
				tt.end(st, p)
			}
			if tt.reason != "closed" {
				p.ended(tt.reason, "")
			}
			if e := st.lastShell(2); e.Event != audit.ShellClosed || e.Reason != tt.reason {
				t.Errorf("the event is %+v", e)
			}
			st.nothingLeft()
		})
	}
}

// TestTerminalNonsenseBefore: neither does it keep one from opening, or from not
// opening in time.
func TestTerminalNonsenseBefore(t *testing.T) {
	sshd := startSSH(t)
	sshd.SetShell(&inspecttest.Shell{Before: func(ch ssh.Channel) { nonsense(ch, "exit-status") }})
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p := st.opens()
	p.typed("exit\r")
	p.ended("exited", "")

	never := make(chan struct{})
	defer close(never)
	sshd.SetShell(&inspecttest.Shell{Before: func(ch ssh.Channel) { nonsense(ch, "exit-status"); <-never }})
	st.refuses(st.openMessage(), "not-opened", "no-answer", "The server let meshi in, and started no shell in 2 seconds.")
	if e := st.lastShell(3); e.Event != audit.ShellOpened || e.Outcome != audit.Failure || e.Reason != "no-answer" || e.Details["with"] == "" {
		t.Errorf("the event is %+v", e)
	}
	st.nothingLeft()
}

// aheadOf is a context whose time is over and that does not say so yet: the clock of
// the connection was a moment ahead.
type aheadOf struct{ context.Context }

func (aheadOf) Err() error { return nil }

// TestTimeIsUp: a login that the connection's own limit ended has run out of time, too.
func TestTimeIsUp(t *testing.T) {
	past, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	ahead, cancel := context.WithTimeout(context.Background(), time.Hour)
	for name, tt := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"over":               {past, true},
		"over, not said yet": {aheadOf{past}, true},
		"time is left":       {ahead, false},
		"without a limit":    {context.Background(), false},
	} {
		if got := timeIsUp(tt.ctx); got != tt.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	cancel()
	if !timeIsUp(ahead) {
		t.Error("a login that somebody ended goes on")
	}
}

// stuckConn is a connection from which nothing comes any more once it is stuck,
// not even that it was closed. That is how x/crypto looks from outside when a
// server brought it to a stop.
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

// keptSomething says whether the log blames a server for what is left of a terminal.
func (st *site) keptSomething() bool {
	return slices.ContainsFunc(st.logs.all(), func(line string) bool { return strings.Contains(line, "keeps a part of its connection") })
}

// TestTerminalStuck: where x/crypto itself does not notice that the connection was
// closed, the terminal ends all the same: with its event and its last message, and
// with its place free. The log says what is left.
func TestTerminalStuck(t *testing.T) {
	start := func(shell func(stick func()) *inspecttest.Shell) (*site, func()) {
		sshd := startSSH(t)
		conn := &stuckConn{freed: make(chan struct{})}
		sshd.SetShell(shell(func() { conn.stuck.Store(true) }))
		st := newSite(t, sshd, hostMods(knownKey(sshd)))
		st.dial = func(ctx context.Context) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, "tcp", sshd.Addr)
			conn.Conn = c
			return conn, err
		}
		return st.listen(), sync.OnceFunc(func() { close(conn.freed) })
	}
	places := func(st *site) int {
		st.srv.terminalPlaces.mu.Lock()
		defer st.srv.terminalPlaces.mu.Unlock()
		return st.srv.terminalPlaces.total
	}
	gone := func(st *site) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); places(st) > 0 || st.srv.terminalsOpen.Load() > 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the terminal keeps its place")
			}
		}
	}
	for _, reason := range []string{"session-ended", "stopping"} {
		stuck := make(chan struct{})
		st, free := start(func(stick func()) *inspecttest.Shell {
			return &inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
				_, _ = s.Read(make([]byte, 1)) // the page has the terminal
				stick()
				_, _ = io.WriteString(s, "the last that comes")
				close(stuck)
				_ = s.Conn.Wait()
				return 0
			}}
		})
		defer free()
		p := st.opens()
		p.typed("x")
		<-stuck
		if reason == "stopping" {
			st.stop()
			<-st.stopped // it stops in time
		} else {
			st.people.end("s-alice")
		}
		p.ended(reason, "")
		if e := st.lastShell(2); e.Event != audit.ShellClosed || e.Reason != reason {
			t.Errorf("the event is %+v", e)
		}
		gone(st)
		if !st.keptSomething() {
			t.Error("the log does not say that something is left")
		}
		free()
		st.nothingLeft()
	}

	st, free := start(func(stick func()) *inspecttest.Shell {
		return &inspecttest.Shell{Before: func(ssh.Channel) { stick() }}
	})
	defer free()
	st.refuses(st.openMessage(), "not-opened", "no-answer", "started no shell in 2 seconds")
	if e := st.lastShell(1); e.Outcome != audit.Failure || e.Reason != "no-answer" {
		t.Errorf("the event is %+v", e)
	}
	gone(st)
	free()
	st.nothingLeft()
}

// countingConn counts what was read from it.
type countingConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.read.Add(int64(n))
	return n, err
}

// smallPieces is a terminal whose server sends n packets of size bytes after what
// the page has not drawn, and then "the end". The page is silent: it draws nothing.
func smallPieces(t *testing.T, n, size int, change func(*site)) (*site, *page, *countingConn) {
	t.Helper()
	sshd := startSSH(t)
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		_, _ = s.Write([]byte(strings.Repeat("y", maxUndrawn)))
		for i := range n {
			if _, err := s.Write([]byte(strings.Repeat(string(rune('0'+i%10)), size))); err != nil {
				return 1
			}
		}
		_, _ = io.WriteString(s, "the end")
		_ = s.Conn.Wait()
		return 0
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	conn := &countingConn{}
	st.dial = func(ctx context.Context) (_ net.Conn, err error) {
		conn.Conn, err = new(net.Dialer).DialContext(ctx, "tcp", sshd.Addr)
		return conn, err
	}
	change(st)
	st.listen()
	p, _, err := st.dialPage("s-alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.silent = true
	go p.read()
	p.send(st.openMessage())
	if m := p.next(); m["type"] != "opened" {
		t.Fatalf("got %v", m)
	}
	return st, p, conn
}

// TestTerminalSmallPieces: a server that sends its output in packets of one byte is
// stopped as one that floods with large ones, though SSH lets it send a hundred
// times as much. While meshi waits for the page it does not miss the server's signs
// of life, and all that the shell showed reaches the page in the end.
func TestTerminalSmallPieces(t *testing.T) {
	const (
		small = 160_000 // of 36 bytes on the wire
		most  = 5 << 20
	)
	settles := func(conn *countingConn) {
		t.Helper()
		for last := int64(0); conn.read.Load() != last && last <= most; time.Sleep(500 * time.Millisecond) {
			last = conn.read.Load()
		}
		if n := conn.read.Load(); n > most {
			t.Fatalf("meshi took %d bytes, though nobody reads what is in them; want %d at most", n, most)
		}
	}
	// some more bytes in each packet, so that they are fewer: it is about time here
	const alive = 700 * time.Millisecond
	st, p, conn := smallPieces(t, 60_000, 32, func(st *site) { st.srv.terminalLimits.alive = alive })
	settles(conn)
	time.Sleep((terminalMisses + 1) * alive)
	if n := st.srv.terminalsOpen.Load(); n != 1 {
		t.Fatalf("%d terminals open: %v", n, p.next())
	}
	_ = p.ws.CloseNow()
	st.lastShell(2)
	st.nothingLeft()

	st, p, conn = smallPieces(t, small, 1, func(*site) {})
	settles(conn)
	p.mu.Lock()
	p.silent = false
	drawn := p.output.Len()
	p.mu.Unlock()
	p.send(map[string]any{"type": "shown", "bytes": drawn})
	want := maxUndrawn + small + len("the end")
	for got, since := 0, time.Now(); got < want; time.Sleep(10 * time.Millisecond) {
		p.mu.Lock()
		n := p.output.Len()
		p.mu.Unlock()
		if n != got {
			got, since = n, time.Now()
		} else if time.Since(since) > 10*time.Second {
			t.Fatalf("the page got %d bytes, want %d; %d terminals open", got, want, st.srv.terminalsOpen.Load())
		}
	}
	p.shows("the end")
	_ = p.ws.CloseNow()
	st.lastShell(2)
	st.nothingLeft()
}

// TestTerminalLoginFlood: a server that sends without end while meshi logs in is
// hung up on, before the time of the login is over.
func TestTerminalLoginFlood(t *testing.T) {
	sshd := startSSH(t)
	stop := make(chan struct{})
	defer close(stop)
	var sent atomic.Int64
	banner := strings.Repeat("b", 32<<10)
	sshd.SetShell(&inspecttest.Shell{Login: func(c ssh.ServerPreAuthConn) {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if c.SendAuthBanner(banner) != nil {
				return
			}
			sent.Add(int64(len(banner)))
		}
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.srv.terminalLimits.login = time.Minute
	st.listen()
	st.refuses(st.openMessage(), "not-opened", "broken", "What answers on port 22 sent more than a login needs, and meshi hung up.")
	if n := sent.Load(); n > 32<<20 {
		t.Errorf("meshi took %d MiB before it hung up", n>>20)
	}
}

// TestTerminalMemory: what a terminal costs meshi is bounded for a server that does
// all it can: output in packets of one byte that the page does not draw, or
// requests as long as SSH has them, whose answers it does not take.
func TestTerminalMemory(t *testing.T) {
	long := []byte(strings.Repeat("x", 250<<10))
	for _, tt := range []struct {
		name  string
		block bool
		run   func(s *inspecttest.ShellSession, sent *atomic.Int64)
		most  int64
	}{
		{"small pieces", false, func(s *inspecttest.ShellSession, sent *atomic.Int64) {
			_, _ = s.Write([]byte(strings.Repeat("y", maxUndrawn)))
			for {
				if _, err := s.Write([]byte{'z'}); err != nil {
					return
				}
				sent.Add(1)
			}
		}, 8 << 20},
		{"long requests", true, func(s *inspecttest.ShellSession, sent *atomic.Int64) {
			// x/crypto holds 16 of each kind while an answer to the one before them
			// is on its way
			var all sync.WaitGroup
			for i := range 17 {
				if i == 0 {
					all.Go(func() { _, _ = s.SendRequest("x@example.com", true, long) })
					all.Go(func() { _, _, _ = s.Conn.SendRequest("x@example.com", true, long) })
					time.Sleep(300 * time.Millisecond)
					continue
				}
				_, _ = s.SendRequest("x@example.com", false, long)
				_, _, _ = s.Conn.SendRequest("x@example.com", false, long)
				sent.Add(2)
			}
			for range 36 {
				all.Go(func() { _, _, _ = s.Conn.OpenChannel("x@example.com", long) })
				sent.Add(1)
			}
			all.Wait()
		}, 24 << 20},
	} {
		sshd := startSSH(t)
		var sent atomic.Int64
		conn := &blockedConn{closed: make(chan struct{})}
		sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
			conn.blocked.Store(tt.block)
			tt.run(s, &sent)
			return 0
		}})
		st := newSite(t, sshd, hostMods(knownKey(sshd)))
		st.dial = func(ctx context.Context) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, "tcp", sshd.Addr)
			conn.Conn = c
			return conn, err
		}
		st.listen()
		p, _, err := st.dialPage("s-alice", http.Header{"Origin": {termOrigin}})
		if err != nil {
			t.Fatal(err)
		}
		p.silent = true
		go p.read()
		heap := func() int64 {
			var m runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m)
			return int64(m.HeapAlloc)
		}
		before := heap()
		p.send(st.openMessage())
		if m := p.next(); m["type"] != "opened" {
			t.Fatalf("got %v", m)
		}
		for last := int64(-1); sent.Load() != last; time.Sleep(time.Second) {
			last = sent.Load()
		}
		during := heap()
		st.people.end("s-alice")
		p.ended("session-ended", "")
		st.nothingLeft()
		grown := during - before
		t.Logf("%s: %d sent, the heap grew by %d KiB", tt.name, sent.Load(), grown>>10)
		if grown > tt.most {
			t.Errorf("%s: the heap grew by %d MiB, want %d at most", tt.name, grown>>20, tt.most>>20)
		}
	}
}
