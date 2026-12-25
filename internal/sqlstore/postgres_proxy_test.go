// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ofzhur/meshi/internal/testpostgres"
)

// fault is what a proxy does with a message of a client.
type fault int

const (
	// deliver is no fault.
	deliver fault = iota
	// cut ends the connection. The server never sees the message.
	cut
	// swallow lets the server do what the message says, and ends the
	// connection instead of handing over the answer.
	swallow
	// silence lets the server do it, and says nothing more.
	silence
	// lie lets the server do it, and hands over p.lies in place of the answer.
	lie
	// hold keeps the message back until p.held is closed.
	hold
)

// proxy stands between a store and its server. It reads what the store says,
// so a test can break the connection at a certain message.
type proxy struct {
	ln  net.Listener
	all sync.WaitGroup

	// closed says that the server cannot be reached.
	closed atomic.Bool
	// cancels counts the requests to cancel a statement.
	cancels atomic.Int32
	// deaf has the connections that listen from now on hear nothing: to the
	// server they listen for something else.
	deaf atomic.Bool
	// made counts the connections, and those up to the number lost are dead:
	// see lose.
	made, lost atomic.Int64
	// lies is the answer of a lie, and held ends a hold. They are set before
	// the script.
	lies []byte
	held chan struct{}

	mu sync.Mutex
	// server is where new connections lead to.
	server string
	// on is the script, and onListener the one of the connections that listen,
	// if they have one of their own.
	on, onListener func(message string) fault
	conns          map[net.Conn]bool
}

// throughProxy lets opts lead through a new proxy.
func throughProxy(t testing.TB, opts Options) (Options, *proxy) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	at := *opts.Postgres
	p := &proxy{server: addressOf(at), ln: ln, conns: map[net.Conn]bool{}}
	p.all.Go(p.accept)
	t.Cleanup(func() {
		must(t, ln.Close())
		p.cutAll()
		p.all.Wait()
	})
	at.Host, at.Port = "127.0.0.1", uint16(ln.Addr().(*net.TCPAddr).Port)
	opts.Postgres = &at
	return opts, p
}

func addressOf(at Postgres) string { return net.JoinHostPort(at.Host, strconv.Itoa(int(at.Port))) }

// lead has the connections that are made from now on lead to another server.
// Those that are there stay where they are.
func (p *proxy) lead(to Options) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.server = addressOf(*to.Postgres)
}

func (p *proxy) leadsTo() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.server
}

// script is what the proxy does with the messages from now on. A message is
// its letter in the protocol and what follows it: "QCOMMIT", say.
func (p *proxy) script(on func(message string) fault) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.on = on
}

// listenerScript is script for the connections that listen. They have it from
// the message on that follows their LISTEN.
func (p *proxy) listenerScript(on func(message string) fault) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onListener = on
}

// onCommit does f to every message that ends a write, and hands over the
// others.
func (p *proxy) onCommit(f fault) {
	p.script(func(message string) fault {
		if commits(message) {
			return f
		}
		return deliver
	})
}

// commits says whether message ends a write. The question about such an end
// ends with a COMMIT too, which has nothing before it.
func commits(message string) bool {
	return strings.HasPrefix(message, "Q") && strings.HasSuffix(message, "; COMMIT\x00")
}

// away lets the server be out of reach, or in reach again.
func (p *proxy) away(yes bool) {
	p.closed.Store(yes)
	if yes {
		p.cutAll()
	}
}

// lose lets nothing more through on the connections that are there, in neither
// direction, and tells nobody. New ones work. So it is when a firewall between
// has forgotten them.
func (p *proxy) lose() { p.lost.Store(p.made.Load()) }

func (p *proxy) cutAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		_ = c.Close()
	}
}

func (p *proxy) fault(message string, listening bool) fault {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case listening && p.onListener != nil:
		return p.onListener(message)
	case p.on != nil:
		return p.on(message)
	}
	return deliver
}

// keep closes conns when the proxy ends, and forget when they are done.
func (p *proxy) keep(conns ...net.Conn) (forget func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range conns {
		p.conns[c] = true
	}
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
			delete(p.conns, c)
		}
	}
}

func (p *proxy) accept() {
	for {
		c, err := p.ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue
		}
		if p.closed.Load() {
			_ = c.Close()
			continue
		}
		p.all.Go(func() { p.serve(c) })
	}
}

// listens is the message with which a store listens.
const listens = "QLISTEN " + channel + "\x00"

// looks says whether message is a look at the row of meta, on the connection
// that listens or, without one, on that of a reader.
func looks(message string) bool { return strings.HasPrefix(message, "QLOCK TABLE meta") }

// cancelRequest is the first number of a connection that is to cancel a
// statement of another one.
const cancelRequest = 80877102

func (p *proxy) serve(c net.Conn) {
	s, err := net.Dial("tcp", p.leadsTo())
	if err != nil {
		_ = c.Close()
		return
	}
	forget := p.keep(c, s)
	number := p.made.Add(1)
	lost := func() bool { return number <= p.lost.Load() }
	var muted, ends, lying atomic.Bool
	var answers sync.WaitGroup
	answers.Go(func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := s.Read(buf)
			if n > 0 && lying.CompareAndSwap(true, false) {
				n = copy(buf, p.lies)
			}
			if (muted.Load() || lost()) && n > 0 {
				n = 0
				if ends.Load() {
					forget()
				}
			}
			if _, werr := c.Write(buf[:n]); err != nil || werr != nil {
				break
			}
		}
		if !muted.Load() && !lost() || ends.Load() {
			forget() // else the client learns nothing about it
		}
	})
	defer answers.Wait()
	defer forget()

	first, listening := true, false
	for {
		head := make([]byte, 5)
		if first { // the only message without a letter
			head = head[:4]
		}
		if _, err := io.ReadFull(c, head); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(head[len(head)-4:])-4)
		if _, err := io.ReadFull(c, body); err != nil {
			return
		}
		if lost() {
			continue
		}
		if first && binary.BigEndian.Uint32(body) == cancelRequest {
			p.cancels.Add(1)
		}
		if !first {
			message := string(head[:1]) + string(body)
			switch p.fault(message, listening) {
			case cut:
				return
			case swallow:
				ends.Store(true)
				muted.Store(true)
			case silence:
				muted.Store(true)
			case lie:
				lying.Store(true)
			case hold:
				<-p.held
			}
			if message == listens {
				listening = true
				if p.deaf.Load() {
					copy(body, `LISTEN other`)
				}
			}
		}
		first = false
		if _, err := s.Write(append(head, body...)); err != nil {
			return
		}
	}
}

// endSessions ends all sessions of the database, as a server does that
// ends, and waits until they are gone.
func endSessions(t *testing.T, opts Options) {
	t.Helper()
	server, err := testpostgres.Server()
	must(t, err)
	must(t, testpostgres.Run(server, `SELECT pg_terminate_backend(pid, 10000) FROM pg_stat_activity WHERE datname = '`+opts.Postgres.Database+`'`))
}
