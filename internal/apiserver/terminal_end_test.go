// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// changeHostNow changes the host behind the terminal, as somebody else does.
func (st *site) changeHostNow(change func(*v1alpha1.MeshiHost), status bool) {
	st.t.Helper()
	h := st.getHost(ns, "robot-main-2345678")
	change(h)
	var err error
	if status {
		err = st.client.Status().Update(context.Background(), h)
	} else {
		err = st.client.Update(context.Background(), h)
	}
	if err != nil {
		st.t.Fatal(err)
	}
}

// TestTerminalEnds: every reason that ends a terminal does so, says it to the page
// and to the audit log, and leaves nothing, neither here nor on the server.
func TestTerminalEnds(t *testing.T) {
	status := func(change func(*v1alpha1.MeshiHost)) func(*site, *inspecttest.ShellSession) {
		return func(st *site, _ *inspecttest.ShellSession) { st.changeHostNow(change, true) }
	}
	spec := func(change func(*v1alpha1.MeshiHost)) func(*site, *inspecttest.ShellSession) {
		return func(st *site, _ *inspecttest.ShellSession) { st.changeHostNow(change, false) }
	}
	const sessionYML = "publicURL: https://meshi.example.com\nterminal:\n  enabled: true\n  maxDuration: 1h30m\n  idleTimeout: 4h\n"
	for _, tt := range []struct {
		name    string
		config  string
		do      func(*site, *inspecttest.ShellSession)
		reason  string
		message string
	}{
		{"the connection breaks", "", func(_ *site, s *inspecttest.ShellSession) { _ = s.Conn.Close() }, "server-gone", "The server does not answer any more."},
		{"nobody types", "", func(st *site, _ *inspecttest.ShellSession) { st.clock.Add(15 * time.Minute) }, "idle", "No key for 15 minutes."},
		{"the time is up", sessionYML, func(st *site, _ *inspecttest.ShellSession) { st.clock.Add(90 * time.Minute) }, "time-limit", "The time limit of 1 hour and 30 minutes is over."},
		{"the session was ended", "", func(st *site, _ *inspecttest.ShellSession) { st.people.end("s-alice") }, "session-ended", ""},
		{"the right is gone", "", func(st *site, _ *inspecttest.ShellSession) {
			st.people.setRoles("alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{authz.AllNamespaces}})
		}, "not-allowed", "You may not open terminals on this host any more."},
		{"turned off", "", func(st *site, _ *inspecttest.ShellSession) {
			st.config.set(parseConfig(t, "publicURL: https://meshi.example.com\n"))
		}, "turned-off", "Terminals were turned off."},
		{"nobody can check the session", "", func(st *site, _ *inspecttest.ShellSession) {
			st.people.set(func(ps *people) { ps.unread = errors.New("no way to the API server") })
		}, "not-checked", "meshi cannot check your session now."},
		{"an install began", "", status(func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "i1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: "prepare", RequestedBy: "user:bob"}
		}), "host-changed", "An install began on this server, asked for by bob."},
		{"archived", "", spec(func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{} }), "host-changed", "This host was archived."},
		{"deleted", "", func(st *site, _ *inspecttest.ShellSession) {
			if err := st.client.Delete(context.Background(), st.getHost(ns, "robot-main-2345678")); err != nil {
				t.Fatal(err)
			}
		}, "host-changed", "This host was deleted from meshi."},
		{"another address", "", status(func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "192.0.2.99" }), "host-changed", "This host has another address now."},
		{"another key", "", status(func(h *v1alpha1.MeshiHost) { h.Status.Inspection.HostKey = fingerprint("n") }), "host-changed", "The login of this host changed."},
		{"the key was forgotten", "", status(func(h *v1alpha1.MeshiHost) { h.Status.Inspection = nil }), "host-changed", "meshi was told to forget the host key of this server."},
		{"another login", "", spec(func(h *v1alpha1.MeshiHost) {
			h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "ops", Port: 22, HostKey: h.Status.Inspection.HostKey}
		}), "host-changed", "The login of this host changed."},
		{"the page sends nonsense", "", nil, "closed", "The page sent something that meshi does not know."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sshd := startSSH(t)
			started, over := make(chan *inspecttest.ShellSession, 1), make(chan struct{})
			sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
				defer close(over)
				started <- s
				return inspecttest.Echo(s)
			}})
			st := newSite(t, sshd, hostMods(knownKey(sshd)))
			if tt.config != "" {
				st.config.set(parseConfig(t, tt.config))
			}
			st.listen()
			p := st.opens()
			if e := st.lastShell(1); e.Outcome != audit.Success {
				t.Fatalf("the event is %+v", e)
			}
			if tt.do != nil {
				tt.do(st, <-started)
			} else {
				p.send(map[string]any{"type": "exec"})
			}
			p.ended(tt.reason, "", tt.message)
			if e := st.lastShell(2); e.Event != audit.ShellClosed || e.Reason != tt.reason || e.Details["id"] == "" {
				t.Errorf("the event is %+v", e)
			}
			select {
			case <-over:
			case <-time.After(10 * time.Second):
				t.Error("the shell on the server goes on")
			}
			st.nothingLeft()
		})
	}
}

// TestTerminalChecksTwice: one failed look at the session ends nothing, the look in
// the cache never does, and the count begins anew after one that went through.
func TestTerminalChecksTwice(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.srv.terminalLimits.live = 300 * time.Millisecond
	st.listen()
	p := st.opens()
	st.people.set(func(ps *people) { ps.stale = errors.New("no") })
	for range 2 {
		before, _ := st.people.counts()
		looks := func(more int) {
			t.Helper()
			for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
				if n, _ := st.people.counts(); n >= before+more {
					return
				}
				if time.Now().After(end) {
					t.Fatal("nobody looks at the session any more")
				}
			}
		}
		st.people.set(func(ps *people) { ps.unread = errors.New("no") })
		looks(1)
		st.people.set(func(ps *people) { ps.unread = nil })
		looks(2)
	}
	p.typed("still here")
	p.shows("still here")
}

// TestTerminalSessionLimit: no terminal outlives its session, and the page knows
// the end from the beginning.
func TestTerminalSessionLimit(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.people.endsAt = t0.Add(10 * time.Minute)
	st.listen()
	p := st.enter("s-alice")
	p.send(st.openMessage())
	if m := p.next(); m["type"] != "opened" || m["endsAt"] != "2026-12-12T10:10:00Z" {
		t.Fatalf("got %v", m)
	}
	st.clock.Add(10*time.Minute - time.Second)
	p.typed("x")
	p.shows("x")
	st.clock.Add(time.Second)
	p.ended("session-ended", "", "Your session ended. Sign in again.")
	st.nothingLeft()
}

// TestTerminalExtend: a new proof of the second factor moves the end, and nothing
// else does; one that does not hold ends nothing.
func TestTerminalExtend(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.config.set(parseConfig(t, terminalsYML+"  idleTimeout: 8h\n"))
	st.listen()
	p := st.opens()
	st.clock.Add(50 * time.Minute)
	p.send(map[string]any{"type": "extend", "ticket": "ticket-of-another"})
	if m := p.next(); m["type"] != "not-extended" || m["factor"] != "code" || m["message"] != "A terminal needs a code." {
		t.Fatalf("got %v", m)
	}
	p.send(map[string]any{"type": "extend", "ticket": goodTicket})
	if m := p.next(); m["type"] != "opened" || m["endsAt"] != "2026-12-12T11:50:00Z" {
		t.Fatalf("got %v", m)
	}
	st.clock.Add(59 * time.Minute)
	p.typed("x")
	p.shows("x")
	st.clock.Add(time.Minute)
	p.ended("time-limit", "")
}

// TestTerminalExtendOnce: while meshi looks at one proof it looks at no other: a
// page that asks again and again gets one answer, and is one question.
func TestTerminalExtendOnce(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p := st.opens()
	asked, answer := make(chan struct{}, 8), make(chan struct{})
	st.people.set(func(ps *people) { ps.proving = func() { asked <- struct{}{}; <-answer } })
	for range 3 {
		p.send(map[string]any{"type": "extend", "ticket": goodTicket})
	}
	p.typed("one")
	p.shows("one") // so the three were read
	close(answer)
	if m := p.next(); m["type"] != "opened" {
		t.Fatalf("got %v", m)
	}
	p.typed("two")
	p.shows("two")
	select {
	case m := <-p.messages:
		t.Errorf("another answer: %v", m)
	default:
	}
	if n := len(asked); n != 1 {
		t.Errorf("meshi looked at %d proofs at once", n)
	}
}

// TestTerminalLastOutput: a shell that ended keeps nothing open for a page that
// does not draw the last of what it showed.
func TestTerminalLastOutput(t *testing.T) {
	sshd := startSSH(t)
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		_, _ = io.WriteString(s, strings.Repeat("y", 3*maxUndrawn))
		return 0
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.srv.terminalLimits.drain = 300 * time.Millisecond
	st.listen()
	p := st.enter("s-alice")
	p.mu.Lock()
	p.silent = true
	p.mu.Unlock()
	p.send(st.openMessage())
	if m := p.next(); m["type"] != "opened" {
		t.Fatalf("got %v", m)
	}
	p.ended("exited", "")
	st.nothingLeft()
}

// TestTerminalIdle: only a person's keys count as use. What the server shows, and
// what the terminal answers by itself, keep neither the terminal nor the session
// alive.
func TestTerminalIdle(t *testing.T) {
	sshd := startSSH(t)
	var chat atomic.Int64
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		// asks the terminal what it is, all the time
		go func() { _, _ = io.Copy(io.Discard, s) }()
		for {
			if _, err := io.WriteString(s, "\x1b[c"); err != nil {
				return 0
			}
			chat.Add(1)
			time.Sleep(time.Millisecond)
		}
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p := st.opens()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				p.typed("\x1b[?1;2c")
			}
		}
	}()
	touches := func() int { _, n := st.people.counts(); return n }
	for end := time.Now().Add(10 * time.Second); (touches() == 0 || chat.Load() < 100) && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if n := touches(); n != 1 {
		t.Errorf("the session was noted as in use %d times, want once: when somebody opened the terminal", n)
	}
	// a key counts
	st.clock.Add(14 * time.Minute)
	p.send(map[string]any{"type": "active"})
	for end := time.Now().Add(10 * time.Second); touches() < 2 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if n := touches(); n != 2 {
		t.Errorf("the session was noted as in use %d times, want 2: a key was pressed", n)
	}
	st.clock.Add(14 * time.Minute)
	time.Sleep(100 * time.Millisecond)
	st.clock.Add(time.Minute)
	p.ended("idle", "", "No key for 15 minutes.")
	if n := touches(); n != 2 {
		t.Errorf("the session was noted as in use %d times by a server that talks", n)
	}
	st.nothingLeft()
}

// TestTerminalPing: a page that asks whether meshi is still there gets an answer,
// also from a shell that says nothing, and that keeps neither the terminal nor the
// session alive.
func TestTerminalPing(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p := st.opens()
	touches := func() int { _, n := st.people.counts(); return n }
	for end := time.Now().Add(10 * time.Second); touches() == 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	st.clock.Add(14 * time.Minute)
	for range 3 {
		p.send(map[string]any{"type": "ping"})
		if m := p.next(); m["type"] != "pong" || len(m) != 1 {
			t.Fatalf("got %v", m)
		}
	}
	st.clock.Add(time.Minute)
	p.ended("idle", "", "No key for 15 minutes.")
	if n := touches(); n != 1 {
		t.Errorf("the session was noted as in use %d times, want once: when somebody opened the terminal", n)
	}
	st.nothingLeft()
}

// TestTerminalIdleLonger: where a terminal may be idle for longer than its session,
// the open terminal keeps the session until its own clock ran out.
func TestTerminalIdleLonger(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.config.set(parseConfig(t, terminalsYML+"  maxDuration: 8h\n  idleTimeout: 1h\n"))
	st.listen()
	p := st.opens()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if _, n := st.people.counts(); n >= 5 {
			break
		}
	}
	if _, n := st.people.counts(); n < 5 {
		t.Errorf("the session was noted as in use %d times", n)
	}
	st.clock.Add(59 * time.Minute)
	p.typed("x")
	p.shows("x")
	st.clock.Add(time.Minute)
	p.ended("idle", "", "No key for 1 hour.")
}

// TestTerminalStop: when meshi stops, each open terminal ends with that reason in
// the audit log before meshi has ended, and the page learns it.
func TestTerminalStop(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	pages := []*page{st.opens(), st.opens(), st.enter("s-alice")}
	st.stop()
	select {
	case <-st.stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("meshi does not stop")
	}
	closed := 0
	for _, e := range st.shellEvents() {
		if e.Event == audit.ShellClosed {
			closed++
			if e.Reason != "stopping" {
				t.Errorf("the event is %+v", e)
			}
		}
	}
	if closed != 2 {
		t.Errorf("%d ends of terminals in the audit log when meshi had stopped, want 2", closed)
	}
	for _, p := range pages {
		p.ended("stopping", "", "meshi stops here, or restarts for an update or new settings. Try again in a moment.")
	}
	st.nothingLeft()

	// what breaks since meshi stops is no other reason
	ctx, cancel := context.WithCancel(context.Background())
	broken := newTerminal(st.srv, httptest.NewRequest(http.MethodGet, termPath, nil).WithContext(ctx), nil, nil, true)
	cancel()
	broken.end(over(endServerGone, "The server does not answer any more."))
	if broken.ended.Reason != endStopping {
		t.Errorf("the reason is %s", broken.ended.Reason)
	}
}

// TestTerminalEndsAtOnce: a meshi that ends without stopping first, for it has lost
// the lead, ends its terminals too: their ends are in the audit log when it goes on,
// and their pages learn it. One that a server holds does not keep it, and nobody
// opens another one.
func TestTerminalEndsAtOnce(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	pages := []*page{st.opens(), st.opens()}
	st.srv.EndTerminals(time.Minute)
	reasons := []string{}
	for _, e := range st.shellEvents() {
		if e.Event == audit.ShellClosed {
			reasons = append(reasons, e.Reason)
		}
	}
	if !slices.Equal(reasons, []string{"stopping", "stopping"}) {
		t.Errorf("the ends of terminals in the audit log are %v", reasons)
	}
	for _, p := range append(pages, st.enter("s-alice")) {
		p.ended("stopping", "", "meshi stops here, or restarts for an update or new settings. Try again in a moment.")
	}
	st.nothingLeft()

	st.srv.terminalsOpen.Add(1)
	defer st.srv.terminalsOpen.Add(-1)
	began := time.Now()
	if st.srv.EndTerminals(10 * time.Millisecond); time.Since(began) > 30*time.Second {
		t.Errorf("it waited %v for one that does not end", time.Since(began))
	}
}

// TestTerminalDeaf: a server that answers nothing any more loses its terminal
// after three signs of life that it left out, and one that refuses them does not.
func TestTerminalDeaf(t *testing.T) {
	for _, deaf := range []bool{true, false} {
		sshd := startSSH(t)
		sshd.SetShell(&inspecttest.Shell{Deaf: deaf})
		st := newSite(t, sshd, hostMods(knownKey(sshd)))
		st.srv.terminalLimits.alive = 50 * time.Millisecond
		st.listen()
		p := st.opens()
		if deaf {
			p.ended("server-gone", "", "The server does not answer any more.")
			st.nothingLeft()
			continue
		}
		time.Sleep(500 * time.Millisecond)
		p.typed("still here")
		p.shows("still here")
	}
}

// TestTerminalPageGone: a page that answers no sign of life has gone: its terminal
// ends, and with it the connection to the server.
func TestTerminalPageGone(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.srv.terminalLimits.alive = 50 * time.Millisecond
	st.listen()
	p, _, err := st.dialPage("s-alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	// nobody reads there, so nobody answers
	p.send(st.openMessage())
	if e := st.lastShell(2); e.Event != audit.ShellClosed || e.Reason != "closed" {
		t.Errorf("the event is %+v", e)
	}
	st.nothingLeft()
}

// TestTerminalFlood: a server that sends as much as it can, to a page that reads
// nothing or draws nothing, is stopped: meshi keeps a few MiB of it at most. Ctrl+C
// gets through, and the terminal ends as any other.
func TestTerminalFlood(t *testing.T) {
	const flood = 100 << 20
	for _, reads := range []bool{true, false} {
		sshd := startSSH(t)
		var sent atomic.Int64
		interrupted := make(chan struct{})
		sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
			go func() {
				b := make([]byte, 64)
				for {
					n, err := s.Read(b)
					if bytes.ContainsRune(b[:n], 3) {
						close(interrupted)
						return
					}
					if err != nil {
						return
					}
				}
			}()
			piece := []byte(strings.Repeat("y", 32<<10))
			for sent.Load() < flood {
				n, err := s.Write(piece)
				sent.Add(int64(n))
				if err != nil {
					return 1
				}
			}
			return 0
		}})
		st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
		var before, during runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		p, _, err := st.dialPage("s-alice", nil)
		if err != nil {
			t.Fatal(err)
		}
		p.silent = true
		if reads {
			go p.read()
		}
		p.send(st.openMessage())
		st.lastShell(1)
		// it flows until nobody takes more
		for last := int64(-1); sent.Load() != last; time.Sleep(300 * time.Millisecond) {
			last = sent.Load()
		}
		runtime.GC()
		runtime.ReadMemStats(&during)
		// 512 KiB for the page, SSH's window of 2 MiB, and what the kernel holds
		// of the two connections on this machine
		if n := sent.Load(); n > 16<<20 {
			t.Errorf("the page reads: %t: meshi took %d MiB from the server", reads, n>>20)
		}
		if grown := int64(during.HeapAlloc) - int64(before.HeapAlloc); grown > 12<<20 {
			t.Errorf("the page reads: %t: the memory grew by %d MiB", reads, grown>>20)
		}
		if reads {
			p.typed("\x03")
			select {
			case <-interrupted:
			case <-time.After(10 * time.Second):
				t.Error("Ctrl+C did not reach the server")
			}
		}
		st.people.end("s-alice")
		if e := st.lastShell(2); e.Reason != "session-ended" {
			t.Errorf("the event is %+v", e)
		}
		if reads {
			p.next()
		}
		st.nothingLeft()
	}
}

// TestTerminalStuckPage: a page that reads nothing, with a way to it that takes no
// more, holds no terminal that has ended.
func TestTerminalStuckPage(t *testing.T) {
	sshd := startSSH(t)
	var sent atomic.Int64
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		piece := []byte(strings.Repeat("y", 32<<10))
		for {
			n, err := s.Write(piece)
			sent.Add(int64(n))
			if err != nil {
				return 1
			}
		}
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.narrow = true
	st.listen()
	p, _, err := st.dialPage("s-alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.send(st.openMessage())
	st.lastShell(1)
	for last := int64(-1); sent.Load() != last; time.Sleep(300 * time.Millisecond) {
		last = sent.Load()
	}
	st.people.end("s-alice")
	if e := st.lastShell(2); e.Reason != "session-ended" {
		t.Errorf("the event is %+v", e)
	}
	st.nothingLeft()
	if st.keptSomething() {
		t.Error("the log blames the server")
	}
}

// TestTerminalLeavesRescue: a terminal in the rescue system ends when the server
// waits there no more, whatever else changed with that.
func TestTerminalLeavesRescue(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd), func(h *v1alpha1.MeshiHost) {
		h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Address: "192.0.2.18", HostKey: sshd.HostKeyLine()}
	})).listen()
	p := st.opens()
	st.changeHostNow(func(h *v1alpha1.MeshiHost) { h.Status.Waiting = nil }, true)
	p.ended("host-changed", "", "This server left the rescue system.")
	st.nothingLeft()
}

// TestTerminalTyped: what is pasted waits for the server only up to a bound, and
// the page learns how much of it went on.
func TestTerminalTyped(t *testing.T) {
	sshd := startSSH(t)
	read := make(chan struct{})
	var got atomic.Int64
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		<-read
		n, _ := io.Copy(io.Discard, s)
		got.Store(n)
		return 0
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p := st.opens()
	const pasted = 4 << 20
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(read)
	}()
	// a page that keeps to the bound: 256 KiB at most are on their way
	piece := strings.Repeat("p", 32<<10)
	sent, confirmed := 0, 0
	for confirmed < pasted {
		for sent < pasted && sent-confirmed < maxTyped-len(piece) {
			p.typed(piece)
			sent += len(piece)
		}
		m := p.next()
		if m["type"] != "typed" {
			t.Fatalf("got %v", m)
		}
		confirmed += int(m["bytes"].(float64))
	}
	_ = p.ws.CloseNow()
	if e := st.lastShell(2); e.Details["bytesToServer"] != "4194304" {
		t.Errorf("details %v", e.Details)
	}
	st.nothingLeft()

	// one that does not is ended
	sshd = startSSH(t)
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		_ = s.Conn.Wait()
		return 0
	}})
	st = newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p = st.opens()
	go func() {
		for range 400 {
			p.typed(piece)
		}
	}()
	p.ended("closed", "", "The page sent more at once than meshi takes")
	st.nothingLeft()
}

// TestTerminalServerAsks: a server gets nothing beside the terminal: a channel that
// it opens is refused, and a request of its own gets no.
func TestTerminalServerAsks(t *testing.T) {
	sshd := startSSH(t)
	answers := make(chan string, 8)
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		for _, kind := range []string{"session", "forwarded-tcpip", "x11", "auth-agent@openssh.com", "direct-tcpip"} {
			ch, _, err := s.Conn.OpenChannel(kind, nil)
			if err == nil {
				_ = ch.Close()
				answers <- "meshi opened the channel " + kind
			}
		}
		if ok, _, err := s.Conn.SendRequest("tcpip-forward", true, nil); ok || err != nil {
			answers <- "meshi answered a request for forwarding"
		}
		if ok, err := s.SendRequest("shell", true, nil); ok || err != nil {
			answers <- "meshi answered a request for a shell"
		}
		close(answers)
		return inspecttest.Echo(s)
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p := st.opens()
	for a := range answers {
		t.Error(a)
	}
	p.typed("still here")
	p.shows("still here")
}

// TestTerminalHistory: the host's history keeps the last 20 terminals, and none of
// them pushes out what else is there.
func TestTerminalHistory(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd), func(h *v1alpha1.MeshiHost) {
		h.Status.History = append(h.Status.History, v1alpha1.HistoryEntry{Time: metav1.NewTime(t0.Add(-time.Hour)), Type: v1alpha1.HistoryDiscovered})
		for range v1alpha1.MaxTerminalHistory {
			h.Status.History = append(h.Status.History, v1alpha1.HistoryEntry{Time: metav1.NewTime(t0), Type: v1alpha1.HistoryTerminal, By: "user:bob", Message: "as root"})
		}
	})).listen()
	st.opens()
	h := st.getHost(ns, "robot-main-2345678")
	if n := len(h.Status.History); n != v1alpha1.MaxTerminalHistory+1 || h.Status.History[0].Type != v1alpha1.HistoryDiscovered || h.Status.History[n-1].By != "user:alice" {
		t.Errorf("the history is %+v", h.Status.History)
	}
}

// TestTerminalWritesFail: a host that cannot be written does not keep a terminal
// from opening; the next one is asked about the key again.
func TestTerminalWritesFail(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)), func(o *Options) { o.Client = &writesNothing{o.Client, false} })
	st.listen()
	p := st.opens()
	p.typed("x")
	p.shows("x")
	again := st.openMessage()
	delete(again, "looked")
	st.refuses(again, "not-opened", "not-looked")
}

// TestTerminalWritesHang: a store that takes its time costs the terminal that, and
// not the connection: the limit of the login is for the login.
func TestTerminalWritesHang(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)), func(o *Options) { o.Client = &writesNothing{o.Client, true} })
	st.srv.terminalLimits.login, st.srv.terminalLimits.write = 2*time.Second, 2200*time.Millisecond
	st.listen()
	p := st.opens()
	p.typed("still here")
	p.shows("still here")
}

// TestTerminalAnswersLost: what a store has stored without saying so is there once, as
// nothing is written again, and the log does not say that it is missing.
func TestTerminalAnswersLost(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)), func(o *Options) { o.Client = losesAnswers{o.Client} })
	st.listen()
	st.opens()
	h := st.getHost(ns, "robot-main-2345678")
	if login := st.openMessage()["login"]; len(h.Status.History) != 1 || h.Status.History[0].Type != v1alpha1.HistoryTerminal || h.Annotations[v1alpha1.AnnotationTerminalLogin] != login {
		t.Errorf("the history is %+v, and the login %q, want %q", h.Status.History, h.Annotations[v1alpha1.AnnotationTerminalLogin], login)
	}
	for _, line := range []string{"the host may not remember that somebody confirmed", "a terminal may be missing in the host's history"} {
		if !slices.ContainsFunc(st.logs.all(), func(l string) bool { return strings.Contains(l, line) }) {
			t.Errorf("the log lacks %q", line)
		}
	}
}

// losesAnswers is a client whose patches are stored, and whose store does not say so.
type losesAnswers struct{ client.Client }

func (c losesAnswers) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	return errors.Join(c.Client.Patch(ctx, obj, patch, opts...), inprocess.Unknown("the connection was lost"))
}

func (c losesAnswers) Status() client.SubResourceWriter {
	return losesStatusAnswers{c.Client.Status()}
}

type losesStatusAnswers struct{ client.SubResourceWriter }

func (s losesStatusAnswers) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	return errors.Join(s.SubResourceWriter.Patch(ctx, obj, patch, opts...), inprocess.Unknown("the connection was lost"))
}

// writesNothing is a client whose patches fail, late where hangs says so.
type writesNothing struct {
	client.Client
	hangs bool
}

func (c *writesNothing) fail(ctx context.Context) error {
	if c.hangs {
		<-ctx.Done()
	}
	return errors.New("no write")
}

func (c *writesNothing) Patch(ctx context.Context, _ client.Object, _ client.Patch, _ ...client.PatchOption) error {
	return c.fail(ctx)
}

func (c *writesNothing) Status() client.SubResourceWriter {
	return writesNoStatus{c.Client.Status(), c}
}

type writesNoStatus struct {
	client.SubResourceWriter
	c *writesNothing
}

func (s writesNoStatus) Patch(ctx context.Context, _ client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
	return s.c.fail(ctx)
}

// TestHostSSH: the host's detail says where a terminal would log in, and what
// keeps one from it; the same to everybody who may read the host.
func TestHostSSH(t *testing.T) {
	sshd := startSSH(t)
	key := sshd.HostKeyFingerprint()
	const path = "/api/v1/hosts/default/robot-main-2345678"
	for _, tt := range []struct {
		name string
		mods []func(*v1alpha1.MeshiHost)
		want HostSSH
	}{
		{"known", hostMods(knownKey(sshd)), HostSSH{User: "root", Address: "192.0.2.17", Port: 22, Whose: "account", HostKey: key, Login: "root 22 " + key}},
		{"no key", nil, HostSSH{User: "root", Address: "192.0.2.17", Port: 22, Whose: "account"}},
		{"looked at", hostMods(knownKey(sshd), func(h *v1alpha1.MeshiHost) {
			h.Annotations = map[string]string{v1alpha1.AnnotationTerminalLogin: "root 22 " + key}
		}), HostSSH{User: "root", Address: "192.0.2.17", Port: 22, Whose: "account", HostKey: key, Login: "root 22 " + key, LookedAt: true, ConfirmedLogin: "root 22 " + key}},
		{"another one looked at", hostMods(knownKey(sshd), func(h *v1alpha1.MeshiHost) {
			h.Annotations = map[string]string{v1alpha1.AnnotationTerminalLogin: "ops 2222 SHA256:before"}
		}), HostSSH{User: "root", Address: "192.0.2.17", Port: 22, Whose: "account", HostKey: key, Login: "root 22 " + key, ConfirmedLogin: "ops 2222 SHA256:before"}},
		{"Talos", hostMods(func(h *v1alpha1.MeshiHost) {
			h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "i1", State: v1alpha1.InstallSucceeded, System: "Talos (v1.13.0)"}}
		}), HostSSH{User: "root", Address: "192.0.2.17", Port: 22, Whose: "account", TerminalProblem: "no-ssh",
			TerminalMessage: "This server does not accept SSH, so there is no terminal for it. Some systems have no SSH at all, Talos for example: use talosctl there."}},
	} {
		st := newSite(t, sshd, tt.mods)
		for _, session := range []string{"s-alice", "s-vera"} {
			got := decode[HostDetail](t, st.as(session, http.MethodGet, path, nil))
			if got.SSH == nil || *got.SSH != tt.want {
				t.Errorf("%s, %s: got %+v, want %+v", tt.name, session, got.SSH, tt.want)
			}
		}
	}
	st := newSite(t, sshd, hostMods(func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{} }))
	if got := decode[HostDetail](t, st.as("s-alice", http.MethodGet, path, nil)); got.SSH != nil {
		t.Errorf("an archived host has %+v", got.SSH)
	}
}
