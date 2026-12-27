// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshlogin

import (
	"bytes"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
)

// endless is a server that sends as much as anybody takes.
type endless struct{ net.Conn }

func (endless) Read(b []byte) (int, error) { return len(b), nil }

func (endless) Close() error { return nil }

// unread is an output of a terminal as x/crypto keeps it: a Read gives what there
// is, and waits where there is nothing.
type unread struct {
	mu   sync.Mutex
	come *sync.Cond
	buf  bytes.Buffer
}

func (u *unread) Read(b []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for u.buf.Len() == 0 {
		u.come.Wait()
	}
	return u.buf.Read(b)
}

func (u *unread) add(b []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.buf.Write(b)
	u.come.Broadcast()
}

// TestLine: a line takes what a login needs and no more, and with a terminal on it
// no more than maxAhead ahead of who reads, whatever they read at once.
func TestLine(t *testing.T) {
	b := make([]byte, 1024)
	l := NewLine(endless{})
	var n int
	var err error
	for err == nil {
		var got int
		got, err = l.Read(b)
		n += got
	}
	if !errors.Is(err, errTooMuch) || n != maxLogin || !l.TooMuch() {
		t.Errorf("a login took %d bytes (%v), want %d", n, err, maxLogin)
	}

	for _, size := range []int{1024, 3000, maxAhead} {
		synctest.Test(t, func(t *testing.T) {
			l := NewLine(endless{})
			u := &unread{}
			u.come = sync.NewCond(&u.mu)
			out := l.output(u)
			var taken int
			ended := make(chan error)
			go func() {
				b := make([]byte, 1024)
				for {
					n, err := l.Read(b)
					if err == nil && taken > 256<<20 {
						err = errors.New("it takes without end")
					}
					if err != nil {
						ended <- err
						return
					}
					u.add(b[:n])
					taken += n
				}
			}()
			synctest.Wait()
			if !l.Full() || taken <= maxAhead || taken > maxAhead+len(b) || l.TooMuch() {
				t.Errorf("nobody reads, and the line took %d bytes, want %d", taken, maxAhead)
			}
			// all that came is read, in pieces of size, and there is more then
			want := taken
			got := make([]byte, size)
			for read := 0; read <= want; {
				n, err := out.Read(got)
				if err != nil {
					t.Fatal(err)
				}
				read += n
			}
			synctest.Wait()
			// whoever waits there learns that the line was closed
			_ = l.Close()
			if err := <-ended; !errors.Is(err, net.ErrClosed) {
				t.Errorf("a line that was closed: %v", err)
			}
		})
	}
}
