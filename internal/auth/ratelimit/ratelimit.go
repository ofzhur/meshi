// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package ratelimit counts events per key in memory, per replica: a
// sliding window (at most a number of events in a time window, such as 30
// failed sign-ins of an address in 10 minutes) and a token bucket (a rate
// with a burst, such as 20 live reads a second). Both take the clock as a
// function, for tests, and keep at most a fixed number of keys: when one
// more comes, the least recently used key is forgotten, and starts afresh
// when it comes back. The cap bounds memory, not guessing: someone with
// many addresses can push their own out of the table. A LogLimiter lets a
// log line through once a minute and counts the rest.
package ratelimit

import (
	"container/list"
	"sync"
	"time"
)

// DefaultMaxKeys is the number of keys a limiter keeps when its maximum
// is not positive.
const DefaultMaxKeys = 10000

// Result is a limiter's answer for one key.
type Result struct {
	// Allowed says whether the event is within the limit.
	Allowed bool
	// RetryAfter is, when not allowed, how long until one more event
	// fits.
	RetryAfter time.Duration
	// Count is, for a Window, the events it holds for the key (at most
	// its limit).
	Count int
}

// RetryAfterSeconds is d in whole seconds, rounded up and at least 1, for
// a Retry-After header.
func RetryAfterSeconds(d time.Duration) int {
	s := int((d + time.Second - 1) / time.Second)
	return max(s, 1)
}

// Window allows at most limit events per key in any window of the given
// length (a sliding window, exact: it keeps the times of the last limit
// events of each key). An event leaves the window when exactly the
// window's length has passed.
type Window struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu   sync.Mutex
	keys *lru[[]time.Time]
}

// NewWindow makes a sliding window of limit events (at least 1) per
// window and key, for at most maxKeys keys. now is the clock; nil is
// time.Now.
func NewWindow(limit int, window time.Duration, maxKeys int, now func() time.Time) *Window {
	if now == nil {
		now = time.Now
	}
	return &Window{limit: max(limit, 1), window: window, now: now, keys: newLRU[[]time.Time](maxKeys)}
}

// events returns the key's events still in the window, oldest first; the
// caller holds mu.
func (w *Window) events(key string, now time.Time) []time.Time {
	p, ok := w.keys.get(key)
	if !ok {
		return nil
	}
	ev := *p
	cut := 0
	for cut < len(ev) && !ev[cut].After(now.Add(-w.window)) {
		cut++
	}
	if cut == len(ev) {
		w.keys.remove(key)
		return nil
	}
	if cut > 0 {
		ev = append(ev[:0], ev[cut:]...)
		*p = ev
	}
	return ev
}

func (w *Window) result(ev []time.Time, now time.Time) Result {
	if len(ev) < w.limit {
		return Result{Allowed: true, Count: len(ev)}
	}
	return Result{RetryAfter: ev[0].Add(w.window).Sub(now), Count: len(ev)}
}

// Check says whether one more event of key fits now, without counting
// one.
func (w *Window) Check(key string) Result {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	return w.result(w.events(key, now), now)
}

// Add counts an event of key, also past the limit, and says whether it
// was within the limit. Past the limit the window keeps the newest limit
// events, so a key that goes on stays refused until it stops for a
// window's length.
func (w *Window) Add(key string) Result {
	return w.add(key, true)
}

// Allow counts an event of key only when it fits, and says whether it
// did: a refused event does not count.
func (w *Window) Allow(key string) Result {
	return w.add(key, false)
}

func (w *Window) add(key string, always bool) Result {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	ev := w.events(key, now)
	fits := len(ev) < w.limit
	if !fits && !always {
		return w.result(ev, now)
	}
	if !fits {
		ev = append(ev[:0], ev[1:]...)
	}
	ev = append(ev, now)
	w.keys.put(key, ev)
	if fits {
		return Result{Allowed: true, Count: len(ev)}
	}
	return w.result(ev, now)
}

// Reset forgets key's events.
func (w *Window) Reset(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.keys.remove(key)
}

// Len is the number of keys the window keeps.
func (w *Window) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.keys.len()
}

// Bucket is a token bucket per key: one token every interval, at most
// burst at once (GCRA, the generic cell rate algorithm).
type Bucket struct {
	interval  time.Duration
	tolerance time.Duration
	now       func() time.Time

	mu sync.Mutex
	// tat is each key's theoretical arrival time: when its bucket is
	// full again.
	tat *lru[time.Time]
}

// NewBucket makes a token bucket that refills one token every interval
// and holds at most burst (at least 1), for at most maxKeys keys. Twenty a
// second with bursts of twenty is NewBucket(50*time.Millisecond, 20, ...).
// now is the clock; nil is time.Now.
func NewBucket(interval time.Duration, burst int, maxKeys int, now func() time.Time) *Bucket {
	if now == nil {
		now = time.Now
	}
	burst = max(burst, 1)
	return &Bucket{
		interval:  interval,
		tolerance: time.Duration(burst-1) * interval,
		now:       now,
		tat:       newLRU[time.Time](maxKeys),
	}
}

// Allow takes a token of key if there is one, and says whether there
// was.
func (b *Bucket) Allow(key string) Result {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	tat := now
	if p, ok := b.tat.get(key); ok && p.After(now) {
		tat = *p
	}
	if wait := tat.Sub(now) - b.tolerance; wait > 0 {
		return Result{RetryAfter: wait}
	}
	b.tat.put(key, tat.Add(b.interval))
	return Result{Allowed: true}
}

// Reset fills key's bucket.
func (b *Bucket) Reset(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tat.remove(key)
}

// Len is the number of keys the bucket keeps.
func (b *Bucket) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tat.len()
}

// lru is a map of at most max keys that forgets the least recently used
// one. It is not safe for concurrent use.
type lru[V any] struct {
	max   int
	order *list.List // of *entry[V], the most recently used first
	items map[string]*list.Element
}

type entry[V any] struct {
	key string
	val V
}

func newLRU[V any](maxKeys int) *lru[V] {
	if maxKeys <= 0 {
		maxKeys = DefaultMaxKeys
	}
	return &lru[V]{max: maxKeys, order: list.New(), items: map[string]*list.Element{}}
}

// get returns a pointer to key's value, which stays valid until the key
// is removed, and marks the key used.
func (c *lru[V]) get(key string) (*V, bool) {
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return &el.Value.(*entry[V]).val, true
}

// put sets key's value and marks it used, forgetting the least recently
// used key when there are too many.
func (c *lru[V]) put(key string, val V) {
	if el, ok := c.items[key]; ok {
		el.Value.(*entry[V]).val = val
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&entry[V]{key: key, val: val})
	for c.order.Len() > c.max {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*entry[V]).key)
	}
}

func (c *lru[V]) remove(key string) {
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
		delete(c.items, key)
	}
}

func (c *lru[V]) len() int { return c.order.Len() }
