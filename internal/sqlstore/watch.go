// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/watch"
)

// A watch reads the changes of a kind from the database: the rows with a
// newer revision than the last it has seen, and the tombstones. A write
// only wakes it (hub), so writers never wait for a watcher, and a slow
// watcher loses nothing: it finds everything when it reads again.
//
// What it finds is the newest state. Of several changes of an object that
// came while the watcher was busy it sees one, with the last state; the
// API server sends each. A watcher that resumes in the middle may get
// MODIFIED for an object it has never had. Informers, which are what
// meshi's controllers and its cache use, treat that as ADDED.

// hub wakes the watches of a kind when it has changed.
type hub struct {
	mu    sync.Mutex
	wakes map[string]chan struct{}
}

// wait returns a channel that the next wake of the kind closes. Take it
// before reading: then a write after the read is not missed.
func (h *hub) wait(kind string) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.wakes == nil {
		h.wakes = map[string]chan struct{}{}
	}
	if h.wakes[kind] == nil {
		h.wakes[kind] = make(chan struct{})
	}
	return h.wakes[kind]
}

func (h *hub) wake(kind string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.wakes[kind]; c != nil {
		close(c)
		delete(h.wakes, kind)
	}
}

// event is one event of a watch, as the client gets it.
type event struct {
	Type   watch.EventType `json:"type"`
	Object any             `json:"object"`
}

// eventStream writes events to a response, one JSON object a line.
type eventStream struct {
	w   http.ResponseWriter
	enc *json.Encoder
}

func (s *eventStream) send(e event) {
	// The client is in this process: what fails here is its going away.
	_ = s.enc.Encode(e)
}

func (s *eventStream) flush() {
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

// follow sends what f reads until ctx ends or a read fails. The client
// gets the error as the last event.
func (s *Store) follow(ctx context.Context, f *feed, out *eventStream) {
	for {
		changed := s.changes.wait(f.kind.id())
		events, err := f.next(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			st := s.status(accessRead, err)
			events = []event{{watch.Error, &st}}
		}
		for _, e := range events {
			out.send(e)
		}
		out.flush()
		if err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// feed is what one watcher has still to see.
type feed struct {
	store     *Store
	kind      *kind
	namespace string // "" is all
	selection *selection

	// since is the revision up to which the watcher has seen everything.
	// 0 is a watcher that has seen nothing: it gets every object first.
	since int64
	// shown are the objects the watcher has, by namespace and name. It is
	// kept only with a selector, where an object that no longer matches
	// must be deleted for the watcher; nil until the first read.
	shown map[string]bool
}

func newFeed(s *Store, k *kind, namespace string, sel *selection, since int64) *feed {
	return &feed{store: s, kind: k, namespace: namespace, selection: sel, since: since}
}

// next reads the events since the last call, in the order of their
// revisions.
func (f *feed) next(ctx context.Context) ([]event, error) {
	if limit := f.store.db.limit(accessRead); limit > 0 {
		// Not Store.limited, which ends a little before ctx to leave time for
		// an answer. When the time of a watch is over nobody waits for one, and
		// a read that ends before that is a failure of the database.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	var out []event
	err := f.store.read(ctx, func(tx querier) error {
		rev, err := revision(ctx, tx)
		if err != nil {
			return err
		}
		if f.since == 0 {
			out, err = f.everything(ctx, tx)
		} else {
			out, err = f.changes(ctx, tx, rev)
		}
		if err != nil {
			return err
		}
		f.since = rev
		return nil
	})
	return out, err
}

// everything is every selected object, as added.
func (f *feed) everything(ctx context.Context, tx querier) ([]event, error) {
	records, err := f.store.list(ctx, tx, f.kind, f.namespace)
	if err != nil {
		return nil, err
	}
	f.shown = map[string]bool{}
	var out []event
	for _, r := range f.selection.selected(records) {
		f.show(r, true)
		out = append(out, event{watch.Added, r.object.Object})
	}
	return out, nil
}

// changes are the events between f.since and rev.
func (f *feed) changes(ctx context.Context, tx querier, rev int64) ([]event, error) {
	forgotten, err := compacted(ctx, tx, f.kind)
	if err != nil {
		return nil, err
	}
	// A revision that the database has not reached is of another history,
	// for example from before a backup was put back.
	if f.since < forgotten || f.since > rev {
		return nil, apierrors.NewResourceExpired(fmt.Sprintf("too old resource version: %d (%d)", f.since, max(forgotten, rev)))
	}
	first := f.shown == nil
	if first {
		if err := f.resume(ctx, tx); err != nil {
			return nil, err
		}
	}
	if f.since == rev {
		return nil, nil
	}
	changed, err := f.store.query(ctx, tx, f.kind, `rev > ? AND (? = '' OR namespace = ?) ORDER BY rev`, f.since, f.namespace, f.namespace)
	if err != nil {
		return nil, err
	}
	deleted, err := f.deleted(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []event
	for _, d := range deleted {
		n, _ := slices.BinarySearchFunc(changed, d.rev, func(r *record, rev int64) int { return cmp.Compare(r.rev, rev) })
		for _, r := range changed[:n] {
			out = append(out, f.changedEvents(r, first)...)
		}
		changed = changed[n:]
		out = append(out, f.deletedEvents(d, first)...)
	}
	for _, r := range changed {
		out = append(out, f.changedEvents(r, first)...)
	}
	return out, nil
}

// resume fills in shown for a watcher that begins at f.since. An object
// that has not changed after it is one the watcher has if it matches now.
// For the others nobody knows: see hadBefore.
func (f *feed) resume(ctx context.Context, tx querier) error {
	f.shown = map[string]bool{}
	if f.selection.everything() {
		return nil
	}
	records, err := f.store.query(ctx, tx, f.kind, `rev <= ? AND (? = '' OR namespace = ?)`, f.since, f.namespace, f.namespace)
	if err != nil {
		return err
	}
	for _, r := range f.selection.selected(records) {
		f.show(r, true)
	}
	return nil
}

// deleted are the tombstones after f.since, as records with the last
// state of the object.
func (f *feed) deleted(ctx context.Context, tx querier) ([]*record, error) {
	rows, err := tx.QueryContext(ctx, `SELECT namespace, name, created, rev, data FROM tombstones
		WHERE kind = ? AND rev > ? AND (? = '' OR namespace = ?) ORDER BY rev`, f.kind.id(), f.since, f.namespace, f.namespace)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*record
	for rows.Next() {
		r := &record{kind: f.kind}
		var data sql.RawBytes
		if err := rows.Scan(&r.namespace, &r.name, &r.created, &r.rev, &data); err != nil {
			return nil, err
		}
		if err := f.store.decode(r, data, nil); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// hadBefore says whether the watcher has had r before this read. In the
// first read of a watcher with a selector this is not known for an object
// that changed since: it counts as had, because a DELETED too many does no
// harm, and one that is missing leaves a ghost.
func (f *feed) hadBefore(r *record, first bool) bool {
	if f.selection.everything() || first && !f.shown[r.key()] {
		return r.created <= f.since
	}
	return f.shown[r.key()]
}

// changedEvents are the events for an object that was created or changed.
func (f *feed) changedEvents(r *record, first bool) []event {
	had, matches := f.hadBefore(r, first), f.selection.matches(r.object)
	f.show(r, matches)
	switch {
	case matches && had:
		return []event{{watch.Modified, r.object.Object}}
	case matches:
		return []event{{watch.Added, r.object.Object}}
	case had:
		return []event{{watch.Deleted, r.object.Object}}
	}
	return nil
}

// deletedEvents are the events for an object that was deleted. One that
// was also created since the last read comes as added first, with the
// revision before its deletion: a watcher that resumes from there still
// gets the deletion.
func (f *feed) deletedEvents(r *record, first bool) []event {
	had := f.hadBefore(r, first)
	f.show(r, false)
	deleted := event{watch.Deleted, r.object.Object}
	if had {
		return []event{deleted}
	}
	if r.created <= f.since || !f.selection.matches(r.object) {
		return nil
	}
	added := &unstructured.Unstructured{Object: r.object.DeepCopy().Object}
	added.SetResourceVersion(strconv.FormatInt(r.rev-1, 10))
	return []event{{watch.Added, added.Object}, deleted}
}

// show notes whether the watcher has r from now on.
func (f *feed) show(r *record, has bool) {
	switch {
	case f.selection.everything():
	case has:
		f.shown[r.key()] = true
	default:
		delete(f.shown, r.key())
	}
}

// key names the object within its kind.
func (r *record) key() string { return r.namespace + "/" + r.name }
