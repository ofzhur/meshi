// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ratelimit

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// clock is a fake clock that moves only when told.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) step(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestWindowEdges(t *testing.T) {
	c := newClock()
	w := NewWindow(3, 10*time.Minute, 0, c.now)
	const addr = "203.0.113.7"

	for i := 1; i <= 3; i++ {
		if r := w.Check(addr); !r.Allowed {
			t.Fatalf("event %d: refused before the limit: %+v", i, r)
		}
		if r := w.Add(addr); !r.Allowed || r.Count != i {
			t.Fatalf("event %d: Add = %+v, want allowed with count %d", i, r, i)
		}
		c.step(time.Minute)
	}
	// Three events at 0, 1 and 2 minutes; now is 3 minutes.
	r := w.Check(addr)
	if r.Allowed || r.RetryAfter != 7*time.Minute || r.Count != 3 {
		t.Fatalf("after the limit: Check = %+v, want refused for 7m", r)
	}
	if got := RetryAfterSeconds(r.RetryAfter); got != 420 {
		t.Errorf("Retry-After = %d, want 420", got)
	}

	// One nanosecond before the first event leaves the window.
	c.step(7*time.Minute - time.Nanosecond)
	r = w.Check(addr)
	if r.Allowed || r.RetryAfter != time.Nanosecond {
		t.Fatalf("1ns before the edge: Check = %+v, want refused for 1ns", r)
	}
	if got := RetryAfterSeconds(r.RetryAfter); got != 1 {
		t.Errorf("Retry-After of 1ns = %d, want 1", got)
	}
	// Exactly the window's length after the first event: it is out.
	c.step(time.Nanosecond)
	if r := w.Check(addr); !r.Allowed || r.Count != 2 {
		t.Fatalf("at the edge: Check = %+v, want allowed with 2 events", r)
	}
	// Other keys are not affected.
	if r := w.Check("198.51.100.1"); !r.Allowed || r.Count != 0 {
		t.Errorf("another key: %+v", r)
	}
}

func TestWindowAddPastTheLimit(t *testing.T) {
	c := newClock()
	w := NewWindow(2, time.Minute, 0, c.now)
	w.Add("k")
	c.step(10 * time.Second)
	w.Add("k")
	c.step(10 * time.Second)
	// Past the limit Add still counts: the window now holds the events
	// at 10s and 20s, so the key waits until 70s.
	r := w.Add("k")
	if r.Allowed || r.RetryAfter != 50*time.Second || r.Count != 2 {
		t.Fatalf("Add past the limit = %+v, want refused for 50s", r)
	}
	c.step(49 * time.Second)
	if r := w.Check("k"); r.Allowed {
		t.Fatalf("a key that went on is free before its window passed: %+v", r)
	}
	c.step(time.Second)
	if r := w.Check("k"); !r.Allowed {
		t.Fatalf("Check after the window = %+v", r)
	}
}

func TestWindowAllow(t *testing.T) {
	c := newClock()
	w := NewWindow(1, time.Second, 0, c.now)
	if r := w.Allow("alice"); !r.Allowed {
		t.Fatalf("first attempt refused: %+v", r)
	}
	for range 5 {
		c.step(100 * time.Millisecond)
		if r := w.Allow("alice"); r.Allowed {
			t.Fatalf("second attempt within a second allowed: %+v", r)
		}
	}
	// Refused attempts do not count: one second after the first, one
	// more fits.
	c.step(500 * time.Millisecond)
	if r := w.Allow("alice"); !r.Allowed {
		t.Fatalf("attempt a second later refused: %+v", r)
	}
}

func TestWindowForgetsExpiredKeys(t *testing.T) {
	c := newClock()
	w := NewWindow(5, time.Minute, 0, c.now)
	w.Add("a")
	if w.Len() != 1 {
		t.Fatalf("Len = %d, want 1", w.Len())
	}
	c.step(time.Minute)
	if r := w.Check("a"); !r.Allowed || r.Count != 0 {
		t.Fatalf("Check after the window = %+v", r)
	}
	if w.Len() != 0 {
		t.Errorf("a key whose events all left the window is kept: Len = %d", w.Len())
	}
	w.Add("b")
	w.Reset("b")
	if r := w.Check("b"); r.Count != 0 || w.Len() != 0 {
		t.Errorf("Reset kept the key: %+v, Len %d", r, w.Len())
	}
}

func TestWindowEviction(t *testing.T) {
	c := newClock()
	w := NewWindow(1, time.Hour, 2, c.now)
	w.Add("a")
	w.Add("b")
	// a is used again, so b is the least recently used.
	w.Check("a")
	w.Add("c")
	if w.Len() != 2 {
		t.Fatalf("Len = %d, want the cap of 2", w.Len())
	}
	if r := w.Check("a"); r.Allowed {
		t.Errorf("a was evicted: %+v", r)
	}
	if r := w.Check("c"); r.Allowed {
		t.Errorf("c was evicted: %+v", r)
	}
	if r := w.Check("b"); !r.Allowed || r.Count != 0 {
		t.Errorf("b, the least recently used, was kept: %+v", r)
	}
}

func TestBucket(t *testing.T) {
	c := newClock()
	// Twenty a second, twenty at once.
	b := NewBucket(50*time.Millisecond, 20, 0, c.now)
	for i := range 20 {
		if r := b.Allow(""); !r.Allowed {
			t.Fatalf("token %d of the burst refused: %+v", i+1, r)
		}
	}
	r := b.Allow("")
	if r.Allowed || r.RetryAfter != 50*time.Millisecond {
		t.Fatalf("after the burst: %+v, want refused for 50ms", r)
	}
	c.step(49 * time.Millisecond)
	if r := b.Allow(""); r.Allowed || r.RetryAfter != time.Millisecond {
		t.Fatalf("1ms before the next token: %+v", r)
	}
	c.step(time.Millisecond)
	if r := b.Allow(""); !r.Allowed {
		t.Fatalf("the next token refused: %+v", r)
	}
	if r := b.Allow(""); r.Allowed {
		t.Fatalf("two tokens after 50ms: %+v", r)
	}
	// A second of quiet fills the bucket, and no more.
	c.step(10 * time.Second)
	for i := range 20 {
		if r := b.Allow(""); !r.Allowed {
			t.Fatalf("token %d after a quiet time refused: %+v", i+1, r)
		}
	}
	if r := b.Allow(""); r.Allowed {
		t.Fatalf("the bucket holds more than its burst")
	}
}

func TestBucketOncePerSecond(t *testing.T) {
	c := newClock()
	b := NewBucket(time.Second, 1, 0, c.now)
	if !b.Allow("ring").Allowed {
		t.Fatal("first read refused")
	}
	r := b.Allow("ring")
	if r.Allowed || r.RetryAfter != time.Second || RetryAfterSeconds(r.RetryAfter) != 1 {
		t.Fatalf("second read at once: %+v", r)
	}
	c.step(time.Second)
	if !b.Allow("ring").Allowed {
		t.Fatal("read a second later refused")
	}
	b.Reset("ring")
	if !b.Allow("ring").Allowed {
		t.Fatal("read after Reset refused")
	}
}

func TestBucketEviction(t *testing.T) {
	c := newClock()
	b := NewBucket(time.Hour, 1, 2, c.now)
	b.Allow("a")
	b.Allow("b")
	b.Allow("c")
	if b.Len() != 2 {
		t.Fatalf("Len = %d, want 2", b.Len())
	}
	if !b.Allow("a").Allowed {
		t.Error("a, the least recently used, was kept")
	}
	if b.Allow("c").Allowed {
		t.Error("c was evicted")
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	for d, want := range map[time.Duration]int{
		0:                       1,
		-time.Second:            1,
		time.Nanosecond:         1,
		time.Second:             1,
		time.Second + 1:         2,
		1500 * time.Millisecond: 2,
		10 * time.Minute:        600,
	} {
		if got := RetryAfterSeconds(d); got != want {
			t.Errorf("RetryAfterSeconds(%v) = %d, want %d", d, got, want)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	w := NewWindow(100, time.Minute, 50, nil)
	b := NewBucket(time.Millisecond, 10, 50, nil)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 500 {
				key := fmt.Sprintf("k%d", (g*500+i)%80)
				w.Add(key)
				w.Allow(key)
				w.Check(key)
				b.Allow(key)
			}
		}()
	}
	wg.Wait()
	if w.Len() > 50 || b.Len() > 50 {
		t.Errorf("more keys than the cap: window %d, bucket %d", w.Len(), b.Len())
	}
}
