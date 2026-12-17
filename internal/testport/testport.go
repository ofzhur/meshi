// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package testport gives tests a port for a program they start, where the
// test must know the port before the program listens on it.
//
// To listen on port 0, close the listener and pass its port on is not
// safe: the system takes such a port from the range it also uses for
// outgoing connections and for everybody else's port 0, so it can be in
// use again before the program starts. The ports here are below that
// range, and the test processes that go test runs side by side share them
// out among themselves.
//
// Only tests import this package.
package testport

import (
	"fmt"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"testing"
)

const (
	// The ports from first to last-1, below the ranges of Linux (from
	// 32768), macOS and Windows (from 49152).
	first, last = 10000, 30000
	// A process takes blocks of this many ports.
	blockSize = 50
)

// pool gives each port once. It owns a block while it listens on the
// block's first port, and keeps that listener until the process ends.
type pool struct {
	mu     sync.Mutex
	owned  []net.Listener
	next   int
	end    int
	blocks []int // the first ports of the blocks not tried yet
}

func newPool() *pool {
	p := &pool{}
	for _, i := range rand.Perm((last - first) / blockSize) {
		p.blocks = append(p.blocks, first+i*blockSize)
	}
	return p
}

var process = newPool()

// Addr returns an address of 127.0.0.1 that nothing listens on and that no
// other call gets, in this process or in another one that uses Addr.
func Addr(t testing.TB) string {
	t.Helper()
	addr, err := process.addr()
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

func (p *pool) addr() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		for p.next < p.end {
			addr := loopback(p.next)
			p.next++
			// another program of this machine may listen there
			if l, err := net.Listen("tcp", addr); err == nil {
				return addr, l.Close()
			}
		}
		if err := p.take(); err != nil {
			return "", err
		}
	}
}

// take makes the next free block the pool's.
func (p *pool) take() error {
	var cause error
	for len(p.blocks) > 0 {
		start := p.blocks[0]
		p.blocks = p.blocks[1:]
		l, err := net.Listen("tcp", loopback(start))
		if err != nil {
			cause = err
			continue
		}
		p.owned = append(p.owned, l)
		p.next, p.end = start+1, start+blockSize
		return nil
	}
	return fmt.Errorf("testport: no free block of ports from %d to %d; the last one tried: %v", first, last-1, cause)
}

func loopback(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
