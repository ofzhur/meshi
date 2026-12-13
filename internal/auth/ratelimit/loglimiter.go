// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ratelimit

import (
	"sync"
	"time"
)

// LogInterval is how often, at most, a LogLimiter lets a line through.
const LogInterval = time.Minute

// LogLimiter lets a log line through at most once per LogInterval and
// counts the lines it held back, for lines that anyone can cause on every
// request: a forged cookie, a store that does not answer. Its zero value
// is ready to use. It is safe for concurrent use.
type LogLimiter struct {
	mu   sync.Mutex
	last time.Time
	held int
}

// Allow says whether to log a line at now, and how many lines were held
// back since the last one let through (the line's "skipped"). A clock
// that went back by LogInterval or more lets the line through; a time a
// little before the last line's is a caller that read the clock before
// that one took the lock, and is held back.
func (l *LogLimiter) Allow(now time.Time) (ok bool, skipped int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := now.Sub(l.last); !l.last.IsZero() && d < LogInterval && d > -LogInterval {
		l.held++
		return false, 0
	}
	skipped = l.held
	l.last, l.held = now, 0
	return true, skipped
}
