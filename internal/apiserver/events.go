// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// EventType says what happened to an object.
type EventType string

// Event types.
const (
	EventAdded    EventType = "ADDED"
	EventModified EventType = "MODIFIED"
	EventDeleted  EventType = "DELETED"
)

// Event is a change to a MeshiHost or a MeshiAccount.
type Event struct {
	Type EventType
	// Object is a *v1alpha1.MeshiHost or a *v1alpha1.MeshiAccount, as it
	// is after the change (before it, for a deletion). Subscribers must
	// not change it.
	Object client.Object
}

// EventSource hands out the changes to hosts and accounts.
type EventSource interface {
	// Subscribe returns the events from now on. The channel is closed
	// when ctx is done, when the source stops, or when the subscriber
	// fell too far behind (it should then reconnect and refetch).
	Subscribe(ctx context.Context) <-chan Event
}

// DefaultHubBuffer is how many events a subscriber may fall behind before
// it is dropped.
const DefaultHubBuffer = 256

// Hub is an EventSource that fans events out to its subscribers, each
// with a buffered channel. A subscriber whose buffer is full is dropped
// rather than slowing the others down.
type Hub struct {
	buffer int

	mu      sync.Mutex
	subs    map[chan Event]struct{}
	closed  bool
	dropped int
}

var _ EventSource = (*Hub)(nil)

// NewHub returns a hub whose subscribers may fall buffer events behind
// (DefaultHubBuffer when buffer < 1).
func NewHub(buffer int) *Hub {
	if buffer < 1 {
		buffer = DefaultHubBuffer
	}
	return &Hub{buffer: buffer, subs: map[chan Event]struct{}{}}
}

// Subscribe implements EventSource.
func (h *Hub) Subscribe(ctx context.Context) <-chan Event {
	ch := make(chan Event, h.buffer)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		close(ch)
		return ch
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	context.AfterFunc(ctx, func() { h.unsubscribe(ch) })
	return ch
}

func (h *Hub) unsubscribe(ch chan Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

// Publish hands an event to every subscriber, dropping those that are
// full.
func (h *Hub) Publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
			delete(h.subs, ch)
			close(ch)
			h.dropped++
		}
	}
}

// Close ends every subscription; later ones end at once.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}

// Subscribers is the number of subscribers.
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Dropped is the number of subscribers dropped for falling behind.
func (h *Hub) Dropped() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dropped
}

// NewInformerEventSource is an EventSource fed by the cache's informers
// of MeshiHosts and MeshiAccounts (the manager's cache: the events cost
// no watch of their own). It stops, closing its subscriptions, when ctx
// is done. It does not wait for the cache to start.
func NewInformerEventSource(ctx context.Context, c cache.Cache) (EventSource, error) {
	hub := NewHub(DefaultHubBuffer)
	type registration struct {
		informer cache.Informer
		handle   toolscache.ResourceEventHandlerRegistration
	}
	var regs []registration
	remove := func() {
		for _, r := range regs {
			_ = r.informer.RemoveEventHandler(r.handle)
		}
	}
	for _, obj := range []client.Object{&v1alpha1.MeshiHost{}, &v1alpha1.MeshiAccount{}} {
		inf, err := c.GetInformer(ctx, obj, cache.BlockUntilSynced(false))
		if err != nil {
			remove()
			return nil, fmt.Errorf("event source: getting the informer of %T: %w", obj, err)
		}
		handle, err := inf.AddEventHandler(informerHandler{hub: hub})
		if err != nil {
			remove()
			return nil, fmt.Errorf("event source: adding a handler to the informer of %T: %w", obj, err)
		}
		regs = append(regs, registration{informer: inf, handle: handle})
	}
	context.AfterFunc(ctx, func() {
		remove()
		hub.Close()
	})
	return hub, nil
}

// informerHandler publishes an informer's notifications to a hub.
type informerHandler struct {
	hub *Hub
}

var _ toolscache.ResourceEventHandler = informerHandler{}

// OnAdd implements toolscache.ResourceEventHandler. The objects of the
// informer's first listing are left out: they are no change, and a
// subscriber reads the lists after its stream's ready event anyway.
func (h informerHandler) OnAdd(obj any, isInInitialList bool) {
	if isInInitialList {
		return
	}
	h.publish(EventAdded, obj)
}

// OnUpdate implements toolscache.ResourceEventHandler; resyncs (the same
// resource version) are left out.
func (h informerHandler) OnUpdate(oldObj, newObj any) {
	o, ok1 := oldObj.(client.Object)
	n, ok2 := newObj.(client.Object)
	if ok1 && ok2 && o.GetResourceVersion() == n.GetResourceVersion() {
		return
	}
	h.publish(EventModified, newObj)
}

// OnDelete implements toolscache.ResourceEventHandler, also for objects
// whose deletion the informer only noticed on a relist.
func (h informerHandler) OnDelete(obj any) {
	if tomb, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tomb.Obj
	}
	h.publish(EventDeleted, obj)
}

func (h informerHandler) publish(t EventType, obj any) {
	switch o := obj.(type) {
	case *v1alpha1.MeshiHost:
		h.hub.Publish(Event{Type: t, Object: o})
	case *v1alpha1.MeshiAccount:
		h.hub.Publish(Event{Type: t, Object: o})
	}
}

// Caps on the event streams open at once (the UI opens one per browser
// tab). Past one, a new stream gets 429 too_many_streams.
const (
	// defaultMaxEventStreams bounds the streams of the replica.
	defaultMaxEventStreams = 500
	// defaultMaxStreamsPerSession bounds the streams of one sign-in
	// session.
	defaultMaxStreamsPerSession = 10
	// defaultMaxStreamsPerToken bounds the streams of one shared token
	// role used as a bearer token.
	defaultMaxStreamsPerToken = 50
	// defaultMaxStreamsPerAddress bounds the streams of one source address
	// in auth mode none.
	defaultMaxStreamsPerAddress = 50
	// streamRetryAfter is the Retry-After of a stream refused for a cap.
	streamRetryAfter = 30 * time.Second
)

// Kinds of meshi_api_event_streams.
const (
	streamKindSession   = "session"
	streamKindToken     = "token"
	streamKindAnonymous = "anonymous"
)

var eventStreams = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "meshi_api_event_streams",
	Help: "Event streams open, per kind of principal (session, token, anonymous).",
}, []string{"kind"})

func init() {
	metrics.Registry.MustRegister(eventStreams)
}

// streamCounter counts the event streams open, in all and per key.
type streamCounter struct {
	mu    sync.Mutex
	total int
	open  map[string]int
}

// acquire counts a new stream of key, unless that would pass the cap of
// key or the cap in all; it says which cap refused it.
func (c *streamCounter) acquire(key string, limit, total int) (ok, overTotal bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total >= total {
		return false, true
	}
	if c.open[key] >= limit {
		return false, false
	}
	if c.open == nil {
		c.open = map[string]int{}
	}
	c.total++
	c.open[key]++
	return true, false
}

// release counts a stream of key that ended.
func (c *streamCounter) release(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total--
	if c.open[key]--; c.open[key] <= 0 {
		delete(c.open, key)
	}
}

// streamSlot is what a stream counts against: its key, its cap and the
// kind of its principal.
type streamSlot struct {
	key   string
	limit int
	kind  string
	// whose names the cap in a refusal.
	whose string
}

// streamSlotOf is the cap a principal's stream counts against: its
// session's, its shared token role's, or, in auth mode none, its source
// address's.
func (s *Server) streamSlotOf(r *http.Request, p *authz.Principal) streamSlot {
	switch {
	case s.opts.AuthMode == AuthModeNone:
		addr := RequestOrigin(r).Address
		return streamSlot{key: "address:" + addr, limit: s.maxStreamsPerAddress, kind: streamKindAnonymous, whose: "this address"}
	case p.SessionID != "":
		return streamSlot{key: "session:" + p.SessionID, limit: s.maxStreamsPerSession, kind: streamKindSession, whose: "this session"}
	case p.Kind == authz.KindToken:
		return streamSlot{key: "token:" + string(p.TokenRole), limit: s.maxStreamsPerToken, kind: streamKindToken, whose: "the " + string(p.TokenRole) + " token"}
	}
	return streamSlot{key: "principal:" + p.Name, limit: s.maxStreamsPerSession, kind: streamKindSession, whose: p.Name}
}

// openStream counts a new stream of p: a release function, or the 429 of
// a cap.
func (s *Server) openStream(r *http.Request, p *authz.Principal) (func(), error) {
	slot := s.streamSlotOf(r, p)
	ok, overTotal := s.streams.acquire(slot.key, slot.limit, s.maxStreams)
	if !ok {
		limit, whose := slot.limit, slot.whose
		if overTotal {
			limit, whose = s.maxStreams, "this server"
		}
		ae := newError(http.StatusTooManyRequests, authz.CodeTooManyStreams, "too many event streams are open for %s (%d); close a tab, or poll the lists, and try again later", whose, limit)
		ae.RetryAfter = streamRetryAfter
		return nil, ae
	}
	eventStreams.WithLabelValues(slot.kind).Inc()
	return func() {
		eventStreams.WithLabelValues(slot.kind).Dec()
		s.streams.release(slot.key)
	}, nil
}

// recheck checks again that a stream's principal still holds: its token
// or session (an error ends the stream, as a new request gets a 401
// then), and inventory.read in some namespace. It returns what the
// principal holds now. Auth mode none has nothing to check.
func (s *Server) recheck(r *http.Request, p *authz.Principal) (authz.Grants, error) {
	if s.opts.AuthMode != AuthModeNone {
		if err := s.rechecker.Recheck(r, p); err != nil {
			return authz.Grants{}, err
		}
	}
	g := s.grantsOf(p)
	if all, names := g.Namespaces(authz.InventoryRead); !all && len(names) == 0 {
		return g, errNoInventoryRead
	}
	return g, nil
}

// errNoInventoryRead ends a stream whose principal no longer reads any
// namespace.
var errNoInventoryRead = errors.New("the stream's principal no longer holds inventory.read in any namespace")

// streamEvent is the data of one server-sent event.
type streamEvent struct {
	Type   EventType `json:"type"`
	Object any       `json:"object"`
}

// encodeEvent renders an event as a server-sent event; ok is false for
// an object of no known kind.
func (s *Server) encodeEvent(ctx context.Context, e Event) ([]byte, bool) {
	var name string
	var obj any
	switch o := e.Object.(type) {
	case *v1alpha1.MeshiHost:
		h := NewHost(o)
		if err := s.places(ctx, &h); err != nil {
			s.opts.Log.Error(err, "encoding an event", "type", e.Type, "object", client.ObjectKeyFromObject(o).String())
			return nil, false
		}
		name, obj = "host", h
	case *v1alpha1.MeshiAccount:
		a, err := s.accountAnswer(ctx, o)
		if err != nil {
			s.opts.Log.Error(err, "encoding an event", "type", e.Type, "object", client.ObjectKeyFromObject(o).String())
			return nil, false
		}
		name, obj = "account", a
	default:
		return nil, false
	}
	data, err := json.Marshal(streamEvent{Type: e.Type, Object: obj})
	if err != nil {
		s.opts.Log.Error(err, "encoding an event", "type", e.Type, "object", client.ObjectKeyFromObject(e.Object).String())
		return nil, false
	}
	var b bytes.Buffer
	b.WriteString("event: ")
	b.WriteString(name)
	b.WriteString("\ndata: ")
	b.Write(data)
	b.WriteString("\n\n")
	return b.Bytes(), true
}

// handleEvents streams the changes to hosts and accounts as server-sent
// events, each to principals that hold inventory.read in its namespace.
// Before every write the stream checks its principal again, and ends
// when its token or session no longer holds.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) error {
	if s.opts.Events == nil {
		return newError(http.StatusServiceUnavailable, CodeUnavailable, "this server has no event stream; poll the lists instead")
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	// HEAD has no body to stream.
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	ctx := r.Context()
	p, ok := authz.FromContext(ctx)
	if !ok {
		h.Del("Content-Type")
		return authz.ErrNoCredentials
	}
	release, err := s.openStream(r, p)
	if err != nil {
		h.Del("Content-Type")
		return err
	}
	defer release()

	rc := http.NewResponseController(w)
	// The stream lasts: no read deadline of the server's (ReadTimeout),
	// which would end the request's context once it passed. Each write
	// has its own deadline instead, so a client that stops reading does
	// not hold the stream for good.
	_ = rc.SetReadDeadline(time.Time{})

	events := s.opts.Events.Subscribe(ctx)
	w.WriteHeader(http.StatusOK)
	write := func(b []byte) error {
		_ = rc.SetWriteDeadline(time.Now().Add(s.streamWriteTimeout))
		if _, err := w.Write(b); err != nil {
			return err
		}
		return rc.Flush()
	}
	ended := func(err error) error {
		if !errors.Is(err, context.Canceled) {
			s.opts.Log.V(1).Info("event stream ended", "requestID", requestID(r), "principal", p.Name, "error", err.Error())
		}
		return nil
	}
	if _, err := s.recheck(r, p); err != nil {
		return ended(err)
	}
	if err := write([]byte("event: ready\ndata: {}\n\n")); err != nil {
		return ended(err)
	}
	keepalive := time.NewTicker(s.keepalive)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-events:
			if !ok {
				return nil
			}
			g, err := s.recheck(r, p)
			if err != nil {
				return ended(err)
			}
			if !g.Can(authz.InventoryRead, e.Object.GetNamespace()) {
				continue
			}
			b, ok := s.encodeEvent(ctx, e)
			if !ok {
				continue
			}
			if err := write(b); err != nil {
				return ended(err)
			}
		case <-keepalive.C:
			if _, err := s.recheck(r, p); err != nil {
				return ended(err)
			}
			if err := write([]byte(": keepalive\n\n")); err != nil {
				return ended(err)
			}
		}
	}
}
