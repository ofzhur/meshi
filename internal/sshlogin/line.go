// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshlogin

import (
	"errors"
	"io"
	"net"
	"sync"
)

// The bounds of what a Line takes from the server.
const (
	// maxLogin is how much may come before somebody is logged in: keys, methods
	// and a banner. A login that was refused can leave what came last behind, in
	// goroutines of x/crypto that nothing ends.
	maxLogin = 1 << 20
	// maxAhead is how much may come while something of a terminal lies unread. It
	// is more than SSH's window of 2 MiB costs a server that sends its output in
	// usual pieces.
	maxAhead = 3 << 20
)

var errTooMuch = errors.New("the server sent more than a login needs")

// Line is the connection to the server of a terminal. SSH's window bounds the text
// that nobody has read yet, and x/crypto keeps each packet of it as a piece of its
// own: 2 MiB in packets of one byte take more than 90 MiB. So a Line counts what
// comes in, however it is packed, and takes no more than maxAhead ahead of the
// reader. TCP stops the server then.
type Line struct {
	net.Conn

	mu sync.Mutex
	// change wakes who waits to read: something was read, or the line is closed.
	change *sync.Cond
	// came counts what the server sent.
	came int64
	// outputs are those of the terminal, once there is one.
	outputs []*output
	closed  bool
	tooMuch bool
}

// NewLine is the Line on conn.
func NewLine(conn net.Conn) *Line {
	l := &Line{Conn: conn}
	l.change = sync.NewCond(&l.mu)
	return l
}

func (l *Line) Read(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for !l.closed && l.full() {
		l.change.Wait()
	}
	switch {
	case l.closed:
		return 0, net.ErrClosed
	case l.outputs == nil && l.came >= maxLogin:
		l.tooMuch = true
		return 0, errTooMuch
	}
	l.mu.Unlock()
	n, err := l.Conn.Read(b)
	l.mu.Lock()
	l.came += int64(n)
	return n, err
}

func (l *Line) Close() error {
	l.mu.Lock()
	l.closed = true
	l.change.Broadcast()
	l.mu.Unlock()
	return l.Conn.Close()
}

// TooMuch says that the login ended since the server sent more than one needs.
func (l *Line) TooMuch() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tooMuch
}

// Full says that the line takes nothing from the server until more of the terminal
// was read: a sign of life cannot come through either.
func (l *Line) Full() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.full()
}

func (l *Line) full() bool {
	for _, o := range l.outputs {
		if !o.reading && l.came-o.empty > maxAhead {
			return true
		}
	}
	return false
}

// output has a Line know what of from, an output of its terminal, was read. from
// is a channel of x/crypto: it gives all that it has, so whoever gets less than
// they asked for, or has to wait, has left nothing in it.
func (l *Line) output(from io.Reader) io.Reader {
	l.mu.Lock()
	defer l.mu.Unlock()
	o := &output{line: l, from: from, empty: l.came}
	l.outputs = append(l.outputs, o)
	return o
}

type output struct {
	line *Line
	from io.Reader
	// reading says that somebody waits for more, and empty is what had come when
	// nothing was left to read last.
	reading bool
	empty   int64
}

func (o *output) Read(b []byte) (int, error) {
	o.is(true, false)
	n, err := o.from.Read(b)
	o.is(false, n < len(b) || err != nil)
	return n, err
}

func (o *output) is(reading, empty bool) {
	o.line.mu.Lock()
	defer o.line.mu.Unlock()
	if o.reading = reading; empty {
		o.empty = o.line.came
	}
	o.line.change.Broadcast()
}
