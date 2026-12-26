// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

var t1 = time.Date(2026, 12, 12, 9, 14, 3, 123456789, time.UTC)

// lines decodes the JSON lines of buf.
func lines(t *testing.T, buf *syncBuffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) Bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.b.Bytes())
}

func TestRecorderEncoding(t *testing.T) {
	var buf syncBuffer
	r := NewRecorder(&buf, RecorderOptions{Now: func() time.Time { return t1 }})
	full := Event{
		Time:      time.Date(2026, 12, 12, 10, 14, 3, 0, time.FixedZone("CET", 3600)),
		Event:     BindingUpdated,
		Outcome:   Success,
		Actor:     Actor{Name: "user:alice", Kind: "User", Method: "local", Provider: "", SessionID: "s-1"},
		Source:    NewSource("203.0.113.7"),
		RequestID: "r-1",
		Target:    &Target{Kind: "MeshiRoleBinding", Namespace: "meshi-system", Name: "platform-admins"},
		Reason:    "on-call change",
		Details:   map[string]string{"z": "last", "a": "first", "before": `{"role":"viewer"}`},
	}
	bare := Event{Event: Throttled, Outcome: Failure, Actor: SystemActor("throttle")}
	r.Record(context.Background(), full)
	r.Record(context.Background(), bare)
	r.Record(context.Background(), Event{Event: TokenRotated, Outcome: Success, Actor: OSActor("meshi", "jane")})

	raw := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	if len(raw) != 3 {
		t.Fatalf("%d lines:\n%s", len(raw), buf.Bytes())
	}
	want := `{"level":"info","logger":"audit","msg":"binding.updated","time":"2026-12-12T09:14:03Z","event":"binding.updated","outcome":"success",` +
		`"actor":{"name":"user:alice","kind":"User","method":"local","session":"s-1"},"source":{"address":"203.0.113.7"},` +
		`"requestID":"r-1","target":{"kind":"MeshiRoleBinding","namespace":"meshi-system","name":"platform-admins"},"reason":"on-call change",` +
		`"details":{"a":"first","before":"{\"role\":\"viewer\"}","z":"last"}}`
	if string(raw[0]) != want {
		t.Errorf("line\n%s\nwant\n%s", raw[0], want)
	}
	want = `{"level":"info","logger":"audit","msg":"auth.throttled","time":"2026-12-12T09:14:03.123456789Z","event":"auth.throttled","outcome":"failure",` +
		`"actor":{"name":"meshi:throttle","kind":"System"},"source":{}}`
	if string(raw[1]) != want {
		t.Errorf("line\n%s\nwant\n%s", raw[1], want)
	}

	want = `{"level":"info","logger":"audit","msg":"auth.token.rotated","time":"2026-12-12T09:14:03.123456789Z","event":"auth.token.rotated","outcome":"success",` +
		`"actor":{"name":"os:meshi","kind":"OSUser","sudoUser":"jane"},"source":{}}`
	if string(raw[2]) != want {
		t.Errorf("line\n%s\nwant\n%s", raw[2], want)
	}

	// A line decodes into the event it records.
	var got Event
	if err := json.Unmarshal(raw[0], &got); err != nil {
		t.Fatal(err)
	}
	full.Time = full.Time.UTC()
	if !reflect.DeepEqual(got, full) {
		t.Errorf("decoded %+v\nwant %+v", got, full)
	}
}

// TestRecorderOwnLevel: the audit log does not follow meshi's log level or
// encoder.
func TestRecorderOwnLevel(t *testing.T) {
	var buf syncBuffer
	prev := zap.L()
	defer zap.ReplaceGlobals(prev)
	zap.ReplaceGlobals(ctrlzap.NewRaw(ctrlzap.Level(zapcore.ErrorLevel), ctrlzap.WriteTo(io.Discard)))
	r := NewRecorder(&buf, RecorderOptions{})
	before := time.Now().UTC()
	r.Record(context.Background(), Event{Event: LoginSuccess, Outcome: Success, Actor: SystemActor("x")})
	ls := lines(t, &buf)
	if len(ls) != 1 || ls[0]["logger"] != LoggerName || ls[0]["level"] != "info" {
		t.Fatalf("lines %v", ls)
	}
	at, err := time.Parse(time.RFC3339Nano, ls[0]["time"].(string))
	if err != nil || at.Before(before.Add(-time.Second)) || at.Location() != time.UTC {
		t.Errorf("time %v: %v", ls[0]["time"], err)
	}
}

type failingWriter struct{ short bool }

func (f failingWriter) Write(p []byte) (int, error) {
	if f.short {
		return len(p) / 2, nil
	}
	return 0, errors.New("disk full")
}

func TestRecorderWriteErrors(t *testing.T) {
	for _, w := range []failingWriter{{}, {short: true}} {
		before := value(t, writeErrors)
		r := NewRecorder(w, RecorderOptions{})
		r.Record(context.Background(), Event{Event: LoginFailure, Outcome: Failure})
		r.Record(context.Background(), Event{Event: LoginFailure, Outcome: Failure})
		if got := value(t, writeErrors) - before; got != 2 {
			t.Errorf("short %v: %v write errors counted", w.short, got)
		}
		if err := r.Sync(); err != nil {
			t.Errorf("Sync: %v", err)
		}
	}
}

func TestRecorderStart(t *testing.T) {
	var buf syncBuffer
	r := NewRecorder(&buf, RecorderOptions{})
	if r.NeedLeaderElection() {
		t.Error("the recorder needs the leader")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.Start(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for len(lines(t, &buf)) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ls := lines(t, &buf)
	if len(ls) != 2 || ls[0]["event"] != AuditStarted || ls[1]["event"] != AuditStopping {
		t.Fatalf("lines %v", ls)
	}
	if a := ls[1]["actor"].(map[string]any); a["name"] != "meshi:audit" || a["kind"] != KindSystem {
		t.Errorf("actor %v", a)
	}
}

// TestRecorderEnd: a process that ends without stopping its runnables records
// what they have only counted, and audit.stopping after it.
func TestRecorderEnd(t *testing.T) {
	var buf syncBuffer
	r := NewRecorder(&buf, RecorderOptions{})
	a, over := NewAggregator(r, AggregatorOptions{Limit: 1}), NewAggregator(r, AggregatorOptions{Limit: 1})
	start := func(a *Aggregator) (stop func()) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = a.Start(ctx)
		}()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			started := false
			counting.each(func(o *Aggregator) { started = started || o == a })
			if started {
				break
			}
			if time.Now().After(end) {
				t.Fatal("the aggregator did not start")
			}
		}
		return func() { cancel(); <-done }
	}
	start(over)()
	defer start(a)()
	for i := range 5 {
		a.Record(context.Background(), "k", failure("192.0.2.1", i))
		over.Record(context.Background(), "k", failure("192.0.2.2", i))
	}
	r.End(context.Background())
	ls := lines(t, &buf)
	if len(ls) != 4 || ls[2]["details"].(map[string]any)["count"] != "4" || ls[2]["source"].(map[string]any)["address"] != "192.0.2.1" || ls[3]["event"] != AuditStopping {
		t.Errorf("lines %v", ls)
	}
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func failure(addr string, i int) Event {
	return Event{Event: TokenFailure, Outcome: Failure, Source: Source{Address: addr}, Reason: "invalid_token", Details: map[string]string{"i": fmt.Sprint(i)}}
}

func TestAggregator(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 12, 9, 14, 0, 0, time.UTC)
	c := &clock{now: start.Add(10 * time.Second)}
	var m MemoryRecorder
	a := NewAggregator(&m, AggregatorOptions{Now: c.Now})
	if a.NeedLeaderElection() {
		t.Error("the aggregator needs the leader")
	}
	for i := range 25 {
		a.Record(ctx, "203.0.113.7", failure("203.0.113.7", i))
	}
	a.Record(ctx, "198.51.100.1", failure("198.51.100.1", 0))
	if n := len(m.Events()); n != DefaultAggregateLimit+1 {
		t.Fatalf("%d events recorded one by one", n)
	}
	// Within the window, Flush records nothing.
	a.Flush(ctx)
	if n := len(m.Events()); n != DefaultAggregateLimit+1 {
		t.Fatalf("Flush within the window recorded %d", n-DefaultAggregateLimit-1)
	}
	// The window ends: one event with the count.
	c.Set(start.Add(time.Minute + time.Second))
	a.Flush(ctx)
	ev := m.Events()
	if len(ev) != DefaultAggregateLimit+2 {
		t.Fatalf("%d events", len(ev))
	}
	s := ev[len(ev)-1]
	if s.Details["count"] != "15" || s.Details["window"] != "2026-12-12T09:14:00Z" || s.Details["i"] != "24" ||
		s.Source.Address != "203.0.113.7" || s.Event != TokenFailure || !s.Time.Equal(start.Add(time.Minute+time.Second)) {
		t.Errorf("aggregated event %+v", s)
	}
	// The details of the events are not changed.
	if _, ok := ev[0].Details["count"]; ok {
		t.Error("an event recorded one by one has a count")
	}

	// A new window starts again with events one by one; the next event of
	// a key whose window ended records that window's count first.
	m.Reset()
	for i := range 12 {
		a.Record(ctx, "203.0.113.7", failure("203.0.113.7", i))
	}
	c.Set(start.Add(2*time.Minute + time.Second))
	a.Record(ctx, "203.0.113.7", failure("203.0.113.7", 99))
	ev = m.Events()
	if len(ev) != 12 || ev[10].Details["count"] != "2" || ev[10].Details["window"] != "2026-12-12T09:15:00Z" || ev[11].Details["i"] != "99" {
		t.Errorf("events %+v", ev)
	}
}

func TestAggregatorLimitOne(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}
	var m MemoryRecorder
	a := NewAggregator(&m, AggregatorOptions{Limit: 1, Window: time.Minute, Now: c.Now})
	for range 5 {
		a.Record(ctx, "k", Event{Event: Unavailable, Outcome: Failure})
	}
	// Stopping records every count, ended or not.
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if err := a.Start(stop); err != nil {
		t.Fatal(err)
	}
	ev := m.Events()
	if len(ev) != 2 || ev[1].Details["count"] != "4" {
		t.Errorf("events %+v", ev)
	}
	// Nothing counted, nothing to record.
	m.Reset()
	a.Record(ctx, "k", Event{Event: Unavailable})
	a.Flush(ctx)
	stop, cancel = context.WithCancel(ctx)
	cancel()
	_ = a.Start(stop)
	if len(m.Events()) != 1 {
		t.Errorf("events %+v", m.Events())
	}
}

func TestAggregatorMaxKeys(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}
	var m MemoryRecorder
	a := NewAggregator(&m, AggregatorOptions{Limit: 1, MaxKeys: 2, Now: c.Now})
	for i := range 6 {
		addr := fmt.Sprintf("192.0.2.%d", i)
		a.Record(ctx, addr, failure(addr, i))
	}
	if n := len(m.Events()); n != 2 {
		t.Fatalf("%d events recorded one by one, want 2", n)
	}
	c.Set(c.Now().Add(time.Minute))
	a.Flush(ctx)
	ev := m.Events()
	if len(ev) != 3 {
		t.Fatalf("events %+v", ev)
	}
	s := ev[2]
	if s.Details["count"] != "4" || s.Details["sources"] != "many" || s.Source != (Source{}) {
		t.Errorf("overflow event %+v", s)
	}
	// After the flush, keys have room again.
	m.Reset()
	a.Record(ctx, "192.0.2.9", failure("192.0.2.9", 9))
	if len(m.Events()) != 1 {
		t.Error("a new key after the flush was not recorded")
	}
}

func TestAggregatorConcurrent(t *testing.T) {
	var m MemoryRecorder
	a := NewAggregator(&m, AggregatorOptions{Window: time.Hour})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 100 {
				a.Record(context.Background(), fmt.Sprint(g%2), failure("x", i))
			}
		}()
	}
	wg.Wait()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = a.Start(ctx)
	total := 0
	for _, e := range m.Events() {
		if n, ok := e.Details["count"]; ok {
			var k int
			fmt.Sscan(n, &k)
			total += k
		} else {
			total++
		}
	}
	if total != 800 || len(m.Events()) != 2*DefaultAggregateLimit+2 {
		t.Errorf("%d events in %d records", total, len(m.Events()))
	}
}

func TestAggregatorTicks(t *testing.T) {
	var m MemoryRecorder
	a := NewAggregator(&m, AggregatorOptions{Limit: 1, Window: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- a.Start(ctx) }()
	a.Record(ctx, "k", Event{Event: Throttled})
	a.Record(ctx, "k", Event{Event: Throttled})
	deadline := time.Now().Add(10 * time.Second)
	for len(m.Events()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if ev := m.Events(); len(ev) != 2 || ev[1].Details["count"] != "1" {
		t.Errorf("events %+v", ev)
	}
}

func TestNameHasher(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	h := NewNameHasher(NameKeyFunc(func() ([]byte, bool) { return key, true }))
	pattern := regexp.MustCompile(`^hmac:[0-9a-f]{16}$`)
	a := h.Hash("alice")
	if !pattern.MatchString(a) {
		t.Fatalf("hash %q", a)
	}
	if h.Hash("alice") != a {
		t.Error("the hash of one name changes")
	}
	if h.Hash("bob") == a || h.Hash("Alice") == a {
		t.Error("two names have one hash")
	}
	// NFKC: the full-width form is the same name.
	if h.Hash("ａｌｉｃｅ") != a {
		t.Error("NFKC forms differ")
	}
	if strings.Contains(a, "alice") {
		t.Error("the hash holds the name")
	}
	other := NewNameHasher(NameKeyFunc(func() ([]byte, bool) { return bytes.Repeat([]byte{8}, 32), true }))
	if other.Hash("alice") == a {
		t.Error("the hash does not depend on the key")
	}
	// HMAC-SHA256 of "alice" with 32 bytes of 0x07, its first 8 bytes.
	if a != "hmac:6a8851c590ddeb5a" {
		t.Errorf("hash %s is not HMAC-SHA256", a)
	}
	for _, h := range []*NameHasher{
		nil,
		NewNameHasher(nil),
		NewNameHasher(NameKeyFunc(func() ([]byte, bool) { return nil, false })),
		NewNameHasher(NameKeyFunc(func() ([]byte, bool) { return nil, true })),
		NewNameHasher(NameKeyFunc(func() ([]byte, bool) { return key, false })),
	} {
		if got := h.Hash("alice"); got != NameHashUnavailable {
			t.Errorf("without a key: %q", got)
		}
		if got := h.HashSubject("alice"); got != NameHashUnavailable {
			t.Errorf("subject without a key: %q", got)
		}
	}
}

// TestNameHasherSubject: a subject is hashed as it is, so the fullwidth
// 'ａｄｍｉｎ' and 'admin' are two subjects in the audit log too.
func TestNameHasherSubject(t *testing.T) {
	h := NewNameHasher(NameKeyFunc(func() ([]byte, bool) { return bytes.Repeat([]byte{7}, 32), true }))
	a := h.HashSubject("admin")
	if !regexp.MustCompile(`^hmac:[0-9a-f]{16}$`).MatchString(a) {
		t.Fatalf("hash %q", a)
	}
	if h.HashSubject("admin") != a {
		t.Error("the hash of one subject changes")
	}
	if h.HashSubject("ａｄｍｉｎ") == a {
		t.Error("a fullwidth subject has the hash of its NFKC form")
	}
	if h.Hash("admin") != a {
		t.Error("an ASCII subject and the same name hash differently")
	}
}

// value is the value of a counter or gauge.
func value(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()
	var d dto.Metric
	if err := m.Write(&d); err != nil {
		t.Fatal(err)
	}
	if d.Counter != nil {
		return d.Counter.GetValue()
	}
	return d.Gauge.GetValue()
}
