// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"context"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var writeErrors = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "meshi_audit_write_errors_total",
	Help: "Audit events that could not be written; meshi goes on serving (PCI DSS 10.7.2: alert on it).",
})

func init() {
	metrics.Registry.MustRegister(writeErrors)
}

// RecorderOptions configure a ZapRecorder.
type RecorderOptions struct {
	// Now is the clock of events recorded without a time; nil is
	// time.Now.
	Now func() time.Time
}

// ZapRecorder writes each event as one JSON line, through a zap logger of
// its own named "audit": a JSON encoder at level info, so that
// --zap-log-level, --zap-devel and --zap-encoder change meshi's other
// logs, not this one. A line looks like
//
//	{"level":"info","logger":"audit","msg":"auth.login.success","time":"2026-12-12T09:14:03Z","event":"auth.login.success","outcome":"success","actor":{...},"source":{...}}
//
// A failed write counts in meshi_audit_write_errors_total and is not
// returned. It is safe for concurrent use.
type ZapRecorder struct {
	log *zap.Logger
	now func() time.Time
}

var _ Recorder = (*ZapRecorder)(nil)

// NewRecorder makes a recorder that writes to w (meshi's stderr).
func NewRecorder(w io.Writer, opts RecorderOptions) *ZapRecorder {
	enc := zapcore.NewJSONEncoder(zapcore.EncoderConfig{
		LevelKey:       "level",
		NameKey:        "logger",
		MessageKey:     "msg",
		LineEnding:     zapcore.DefaultLineEnding,
		EncodeLevel:    zapcore.LowercaseLevelEncoder,
		EncodeName:     zapcore.FullNameEncoder,
		EncodeDuration: zapcore.StringDurationEncoder,
		EncodeTime:     zapcore.RFC3339NanoTimeEncoder,
	})
	core := zapcore.NewCore(enc, zapcore.Lock(&countingWriter{w: w}), zapcore.InfoLevel)
	r := &ZapRecorder{
		log: zap.New(core, zap.ErrorOutput(zapcore.AddSync(io.Discard))).Named(LoggerName),
		now: opts.Now,
	}
	if r.now == nil {
		r.now = time.Now
	}
	return r
}

// Record writes e. An event without a time gets the current one; times
// are written in UTC.
func (r *ZapRecorder) Record(_ context.Context, e Event) {
	if e.Time.IsZero() {
		e.Time = r.now()
	}
	fields := make([]zap.Field, 0, 9)
	fields = append(fields,
		zap.String("time", e.Time.UTC().Format(time.RFC3339Nano)),
		zap.String("event", e.Event),
		zap.String("outcome", e.Outcome),
		zap.Object("actor", actorField(e.Actor)),
		zap.Object("source", sourceField(e.Source)),
	)
	if e.RequestID != "" {
		fields = append(fields, zap.String("requestID", e.RequestID))
	}
	if e.Target != nil {
		fields = append(fields, zap.Object("target", targetField(*e.Target)))
	}
	if e.Reason != "" {
		fields = append(fields, zap.String("reason", e.Reason))
	}
	if len(e.Details) > 0 {
		fields = append(fields, zap.Object("details", detailsField(e.Details)))
	}
	r.log.Info(e.Event, fields...)
}

// Sync flushes the writer, when it can.
func (r *ZapRecorder) Sync() error { return r.log.Sync() }

// Start records audit.started, waits for ctx to end, then records
// audit.stopping: the start and end of the audit log (PCI DSS 10.2.1.6).
// It is a manager runnable on every replica.
func (r *ZapRecorder) Start(ctx context.Context) error {
	r.Record(ctx, Event{Event: AuditStarted, Outcome: Success, Actor: SystemActor("audit")})
	<-ctx.Done()
	r.stopping(context.WithoutCancel(ctx))
	return nil
}

func (r *ZapRecorder) stopping(ctx context.Context) {
	r.Record(ctx, Event{Event: AuditStopping, Outcome: Success, Actor: SystemActor("audit")})
	_ = r.Sync()
}

// End records what the recorders of this process have only counted so far, and
// audit.stopping. It is for a process that ends without stopping its runnables
// first. Nothing else is kept back: Record writes at once.
func (r *ZapRecorder) End(ctx context.Context) {
	counting.each(func(a *Aggregator) { a.flushAll(ctx) })
	r.stopping(ctx)
}

// NeedLeaderElection is false: every replica writes its audit log.
func (r *ZapRecorder) NeedLeaderElection() bool { return false }

type actorField Actor

func (a actorField) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	enc.AddString("name", a.Name)
	enc.AddString("kind", a.Kind)
	addOptional(enc, "method", a.Method)
	addOptional(enc, "provider", a.Provider)
	addOptional(enc, "session", a.SessionID)
	addOptional(enc, "sudoUser", a.SudoUser)
	return nil
}

type sourceField Source

func (s sourceField) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	addOptional(enc, "address", s.Address)
	return nil
}

type targetField Target

func (t targetField) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	enc.AddString("kind", t.Kind)
	addOptional(enc, "namespace", t.Namespace)
	enc.AddString("name", t.Name)
	return nil
}

type detailsField map[string]string

func (d detailsField) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	for _, k := range slices.Sorted(maps.Keys(d)) {
		enc.AddString(k, d[k])
	}
	return nil
}

func addOptional(enc zapcore.ObjectEncoder, key, value string) {
	if value != "" {
		enc.AddString(key, value)
	}
}

// countingWriter counts failed writes in meshi_audit_write_errors_total.
type countingWriter struct{ w io.Writer }

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		writeErrors.Inc()
	}
	return n, err
}

func (c *countingWriter) Sync() error {
	if s, ok := c.w.(interface{ Sync() error }); ok {
		return s.Sync()
	}
	return nil
}

// Aggregation defaults: the first 10 events of a key (a source address)
// per minute are recorded one by one, the rest as one event with their
// count.
const (
	DefaultAggregateLimit  = 10
	DefaultAggregateWindow = time.Minute
	defaultAggregateKeys   = 10000
)

// aggregateOverflowKey holds the events of keys past the aggregator's cap.
const aggregateOverflowKey = "\x00overflow"

// AggregatorOptions configure an Aggregator.
type AggregatorOptions struct {
	// Limit is how many events of a key per window are recorded one by
	// one; DefaultAggregateLimit when not positive. 1 records the first
	// event of each window, as auth.throttled and auth.unavailable need.
	Limit int
	// Window is the length of a window, aligned to the clock (a window of
	// a minute starts at a full minute); DefaultAggregateWindow when not
	// positive.
	Window time.Duration
	// MaxKeys bounds the keys held at once; past it, new keys share one
	// window whose aggregated event has no source. 10,000 when not
	// positive.
	MaxKeys int
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Aggregator records the first events of a key per window one by one and
// counts the rest: when the window has ended, one event records their
// count. auth.token.failure and auth.session.failure use it per source
// address (10 a minute), auth.throttled and auth.unavailable with a
// limit of 1. The aggregated event is the last one counted, with the
// details "count" (the events not recorded one by one) and "window" (the
// window's start). It is safe for concurrent use.
type Aggregator struct {
	rec     Recorder
	limit   int
	window  time.Duration
	maxKeys int
	now     func() time.Time

	mu   sync.Mutex
	keys map[string]*aggregate
}

type aggregate struct {
	start   time.Time
	passed  int
	counted int
	last    Event
}

// NewAggregator makes an aggregator that records into rec.
func NewAggregator(rec Recorder, opts AggregatorOptions) *Aggregator {
	a := &Aggregator{rec: rec, limit: opts.Limit, window: opts.Window, maxKeys: opts.MaxKeys, now: opts.Now, keys: map[string]*aggregate{}}
	if a.limit <= 0 {
		a.limit = DefaultAggregateLimit
	}
	if a.window <= 0 {
		a.window = DefaultAggregateWindow
	}
	if a.maxKeys <= 0 {
		a.maxKeys = defaultAggregateKeys
	}
	if a.now == nil {
		a.now = time.Now
	}
	return a
}

// Record records e for key (a source address): one by one while the key
// is within its limit in the current window, counted otherwise.
func (a *Aggregator) Record(ctx context.Context, key string, e Event) {
	var out []Event
	a.mu.Lock()
	now := a.now()
	start := now.Truncate(a.window)
	g := a.keys[key]
	if g != nil && !g.start.Equal(start) {
		out = append(out, a.summary(key, g, now)...)
		delete(a.keys, key)
		g = nil
	}
	if g == nil {
		if len(a.keys) >= a.maxKeys {
			out = append(out, a.flushLocked(now, false)...)
		}
		if len(a.keys) >= a.maxKeys {
			key = aggregateOverflowKey
			if g = a.keys[key]; g != nil && !g.start.Equal(start) {
				out = append(out, a.summary(key, g, now)...)
				g = nil
			}
		}
		if g == nil {
			g = &aggregate{start: start}
			a.keys[key] = g
		}
	}
	if g.passed < a.limit && key != aggregateOverflowKey {
		g.passed++
		out = append(out, e)
	} else {
		g.counted++
		g.last = e
	}
	a.mu.Unlock()
	for _, ev := range out {
		a.rec.Record(ctx, ev)
	}
}

// Flush records the counts of the windows that have ended.
func (a *Aggregator) Flush(ctx context.Context) {
	a.mu.Lock()
	out := a.flushLocked(a.now(), false)
	a.mu.Unlock()
	for _, ev := range out {
		a.rec.Record(ctx, ev)
	}
}

// Start flushes every window until ctx ends, then records every count,
// ended or not. It is a manager runnable on every replica.
func (a *Aggregator) Start(ctx context.Context) error {
	counting.add(a)
	defer counting.remove(a)
	t := time.NewTicker(a.window)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			a.flushAll(context.WithoutCancel(ctx))
			return nil
		case <-t.C:
			a.Flush(ctx)
		}
	}
}

// flushAll records every count, also of windows that have not ended.
func (a *Aggregator) flushAll(ctx context.Context) {
	a.mu.Lock()
	out := a.flushLocked(a.now(), true)
	a.mu.Unlock()
	for _, ev := range out {
		a.rec.Record(ctx, ev)
	}
}

// aggregators are those that run.
type aggregators struct {
	mu  sync.Mutex
	set map[*Aggregator]bool
}

// counting are those of this process.
var counting = aggregators{set: map[*Aggregator]bool{}}

func (s *aggregators) add(a *Aggregator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set[a] = true
}

func (s *aggregators) remove(a *Aggregator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.set, a)
}

func (s *aggregators) each(fn func(a *Aggregator)) {
	s.mu.Lock()
	all := slices.Collect(maps.Keys(s.set))
	s.mu.Unlock()
	for _, a := range all {
		fn(a)
	}
}

// NeedLeaderElection is false: every replica counts its own requests.
func (a *Aggregator) NeedLeaderElection() bool { return false }

// flushLocked removes the windows that ended at now (all of them with
// all) and returns their aggregated events, by key; the caller holds mu.
func (a *Aggregator) flushLocked(now time.Time, all bool) []Event {
	var out []Event
	for _, k := range slices.Sorted(maps.Keys(a.keys)) {
		g := a.keys[k]
		if all || !now.Before(g.start.Add(a.window)) {
			out = append(out, a.summary(k, g, now)...)
			delete(a.keys, k)
		}
	}
	return out
}

// summary is the aggregated event of a window, if it counted any, at
// now.
func (a *Aggregator) summary(key string, g *aggregate, now time.Time) []Event {
	if g.counted == 0 {
		return nil
	}
	e := g.last
	e.Time = now.UTC()
	e.Details = maps.Clone(e.Details)
	if e.Details == nil {
		e.Details = map[string]string{}
	}
	e.Details["count"] = strconv.Itoa(g.counted)
	e.Details["window"] = g.start.UTC().Format(time.RFC3339)
	if key == aggregateOverflowKey {
		e.Source = Source{}
		e.Details["sources"] = "many"
	}
	return []Event{e}
}
