// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ratelimit

import (
	"sync"
	"testing"
	"time"
)

func TestLogLimiter(t *testing.T) {
	var l LogLimiter
	t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	steps := []struct {
		at      time.Duration
		ok      bool
		skipped int
	}{
		{0, true, 0},
		{time.Second, false, 0},
		{30 * time.Second, false, 0},
		{59 * time.Second, false, 0},
		{time.Minute, true, 3},
		{time.Minute + time.Second, false, 0},
		{3 * time.Minute, true, 1},
		// A clock that went back lets the line through.
		{2 * time.Minute, true, 0},
	}
	for _, s := range steps {
		ok, skipped := l.Allow(t0.Add(s.at))
		if ok != s.ok || skipped != s.skipped {
			t.Errorf("at %s: (%v, %d), want (%v, %d)", s.at, ok, skipped, s.ok, s.skipped)
		}
	}
}

func TestLogLimiterConcurrent(t *testing.T) {
	var l LogLimiter
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	var mu sync.Mutex
	passed := 0
	for range 50 {
		wg.Go(func() {
			if ok, _ := l.Allow(now); ok {
				mu.Lock()
				passed++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if passed != 1 {
		t.Errorf("%d lines let through at one moment, want 1", passed)
	}
	if ok, skipped := l.Allow(now.Add(LogInterval)); !ok || skipped != 49 {
		t.Errorf("a minute later: (%v, %d), want (true, 49)", ok, skipped)
	}
}

// Callers read the clock before they take the lock, so one that read it
// a moment before the caller let through comes after it: that is no
// clock that went back, and its line is held back too.
func TestLogLimiterLateCaller(t *testing.T) {
	var l LogLimiter
	t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	if ok, _ := l.Allow(t0.Add(time.Millisecond)); !ok {
		t.Fatal("the first line was held back")
	}
	if ok, _ := l.Allow(t0); ok {
		t.Error("a caller that read the clock a moment before the last line was let through")
	}
	if ok, skipped := l.Allow(t0.Add(time.Millisecond + LogInterval)); !ok || skipped != 1 {
		t.Errorf("a minute later: (%v, %d), want (true, 1)", ok, skipped)
	}
}

// As the API server calls it: many requests at once, each with the time
// it read.
func TestLogLimiterConcurrentClock(t *testing.T) {
	var l LogLimiter
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	passed := 0
	for range 200 {
		wg.Go(func() {
			<-start
			if ok, _ := l.Allow(time.Now()); ok {
				mu.Lock()
				passed++
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	if passed != 1 {
		t.Errorf("%d lines let through within a moment, want 1", passed)
	}
}
