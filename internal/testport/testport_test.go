// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package testport

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestPools: two pools, as two test processes have them, share no port,
// also when both need more than one block.
func TestPools(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for i := range 2 {
		p := newPool()
		t.Cleanup(func() {
			for _, l := range p.owned {
				_ = l.Close()
			}
		})
		for range 4 {
			wg.Go(func() {
				for range blockSize {
					addr, err := p.addr()
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					if by, ok := seen[addr]; ok {
						t.Errorf("%s given to pool %d and to pool %d", addr, by, i)
					}
					seen[addr] = i
					mu.Unlock()
				}
			})
		}
	}
	wg.Wait()
	for addr := range seen {
		_, port, err := net.SplitHostPort(addr)
		if n, _ := strconv.Atoi(port); err != nil || n <= first || n >= last {
			t.Errorf("%s is not between %d and %d", addr, first, last)
		}
	}
}

// TestInUse: a port another program listens on is left out, and a pool
// without blocks says so.
func TestInUse(t *testing.T) {
	p := newPool()
	addr, err := p.addr()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.owned[0].Close() })
	l, err := net.Listen("tcp", loopback(p.next))
	if err != nil {
		t.Skipf("the next port is another program's already: %v", err)
	}
	defer l.Close()
	if got, err := p.addr(); err != nil || got == addr || got == l.Addr().String() {
		t.Errorf("got %s, %v after %s, with %s in use", got, err, addr, l.Addr())
	}
	p.next, p.blocks = p.end, nil
	if got, err := p.addr(); err == nil || !strings.Contains(err.Error(), "no free block") {
		t.Errorf("an empty pool gave %q, %v", got, err)
	}
}

func TestAddr(t *testing.T) {
	l, err := net.Listen("tcp", Addr(t))
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
}
