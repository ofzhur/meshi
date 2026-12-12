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

	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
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

// streamEvent is the data of one server-sent event.
type streamEvent struct {
	Type   EventType `json:"type"`
	Object any       `json:"object"`
}

// encodeEvent renders an event as a server-sent event; ok is false for
// an object of no known kind.
func (s *Server) encodeEvent(e Event) ([]byte, bool) {
	var name string
	var obj any
	switch o := e.Object.(type) {
	case *v1alpha1.MeshiHost:
		name, obj = "host", NewHost(o)
	case *v1alpha1.MeshiAccount:
		name, obj = "account", NewAccount(o, s.opts.DefaultSyncInterval)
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

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) error {
	if s.opts.Events == nil {
		return newError(http.StatusServiceUnavailable, CodeUnavailable, "this server has no event stream; poll the lists instead")
	}
	rc := http.NewResponseController(w)
	// The stream lasts: no deadlines of the server's.
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	ctx := r.Context()
	events := s.opts.Events.Subscribe(ctx)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	write := func(b []byte) error {
		if _, err := w.Write(b); err != nil {
			return err
		}
		return rc.Flush()
	}
	if err := write([]byte("event: ready\ndata: {}\n\n")); err != nil {
		return nil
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
			b, ok := s.encodeEvent(e)
			if !ok {
				continue
			}
			if err := write(b); err != nil {
				if !errors.Is(err, context.Canceled) {
					s.opts.Log.V(1).Info("event stream ended", "error", err.Error())
				}
				return nil
			}
		case <-keepalive.C:
			if err := write([]byte(": keepalive\n\n")); err != nil {
				return nil
			}
		}
	}
}
