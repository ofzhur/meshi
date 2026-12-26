// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package contract

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// watcher is a watch of the hosts of the case's namespace.
type watcher struct {
	h *harness
	w watch.Interface
}

// watchFrom starts a watch after the revision rv, or with everything
// there is when it is empty.
func (h *harness) watchFrom(rv string, opts ...client.ListOption) *watcher {
	h.Helper()
	w, err := h.c.Watch(h.ctx, &v1alpha1.MeshiHostList{}, append(opts, client.InNamespace(h.ns), &client.ListOptions{Raw: &metav1.ListOptions{ResourceVersion: rv}})...)
	h.must(err)
	h.Cleanup(w.Stop)
	return &watcher{h: h, w: w}
}

// next waits for the next event.
func (w *watcher) next() watch.Event {
	w.h.Helper()
	select {
	case e, ok := <-w.w.ResultChan():
		if !ok {
			w.h.Fatal("the watch ended")
		}
		return e
	case <-time.After(10 * time.Second):
		w.h.Fatal("no event within 10 seconds")
	}
	panic("not reached")
}

// want waits for the next event and checks its type and its object's
// name.
func (w *watcher) want(typ watch.EventType, name string) *v1alpha1.MeshiHost {
	w.h.Helper()
	e := w.next()
	o, ok := e.Object.(*v1alpha1.MeshiHost)
	if !ok || e.Type != typ || o.Name != name {
		w.h.Fatalf("event %s %+v, want %s %s", e.Type, e.Object, typ, name)
	}
	return o
}

// wantExpired waits for the error 410 Expired. An API server gives it as
// an event of the watch.
func (w *watcher) wantExpired() {
	w.h.Helper()
	e := w.next()
	if err := apierrors.FromObject(e.Object); e.Type != watch.Error || !apierrors.IsResourceExpired(err) {
		w.h.Fatalf("event %s %v, want 410 Expired", e.Type, err)
	}
}

// revision is the newest revision, from an empty list.
func (h *harness) revision() string {
	h.Helper()
	var list v1alpha1.MeshiAccountList
	h.must(h.c.List(h.ctx, &list, client.InNamespace(h.ns)))
	return list.ResourceVersion
}

func (h *harness) patch(o client.Object, body string) {
	h.Helper()
	h.must(h.c.Patch(h.ctx, o, client.RawPatch(types.MergePatchType, []byte(body))))
}

func testWatch(h *harness) {
	w := h.watchFrom(h.revision())
	other := *h
	other.ns = h.namespace()
	created(h, other.host("elsewhere"))

	o := h.host("robot-main-1")
	o.Finalizers = []string{"meshi.zhurko.de/test"}
	created(h, o)
	if got := w.want(watch.Added, "robot-main-1"); got.ResourceVersion != o.ResourceVersion || got.Spec.ServerID != "2345678" {
		h.Errorf("added: %+v", got)
	}
	h.patch(o, `{"spec":{"maintenance":true}}`)
	if got := w.want(watch.Modified, "robot-main-1"); got.ResourceVersion != o.ResourceVersion || !got.Spec.Maintenance {
		h.Errorf("modified: %+v", got)
	}
	h.must(h.c.Delete(h.ctx, o))
	if got := w.want(watch.Modified, "robot-main-1"); got.DeletionTimestamp == nil {
		h.Errorf("marked as deleted: %+v", got)
	}
	last := get(h, o)
	h.patch(last, `{"metadata":{"finalizers":null}}`)
	gone := w.want(watch.Deleted, "robot-main-1")
	if before, after := number(h, last.ResourceVersion), number(h, gone.ResourceVersion); !gone.Spec.Maintenance || after < before {
		h.Errorf("deleted: %+v", gone)
	}
	// The same name again is a new object.
	created(h, h.host("robot-main-1"))
	if got := w.want(watch.Added, "robot-main-1"); got.UID == o.UID {
		h.Error("the new object has the uid of the old one")
	}
}

func number(h *harness, rv string) int64 {
	h.Helper()
	n, err := strconv.ParseInt(rv, 10, 64)
	h.must(err)
	return n
}

// testWatchResume: a watch from a revision gets everything after it, in
// order, and nothing before.
func testWatchResume(h *harness) {
	before := created(h, h.host("before"))
	kept := created(h, h.host("kept"))
	deleted := created(h, h.host("deleted"))
	from := h.revision()
	h.patch(kept, `{"spec":{"maintenance":true}}`)
	h.must(h.c.Delete(h.ctx, deleted))
	created(h, h.host("after"))

	w := h.watchFrom(from)
	w.want(watch.Modified, "kept")
	middle := w.want(watch.Deleted, "deleted")
	w.want(watch.Added, "after")

	// And from the revision of any event.
	w = h.watchFrom(middle.ResourceVersion)
	w.want(watch.Added, "after")
	h.patch(before, `{"spec":{"maintenance":true}}`)
	w.want(watch.Modified, "before")
}

// testWatchFromStart: without a revision, a watch begins with what there
// is.
func testWatchFromStart(h *harness) {
	created(h, h.host("robot-main-1"))
	created(h, h.host("robot-main-2"))
	for _, rv := range []string{"", "0"} {
		w := h.watchFrom(rv)
		got := []string{w.next().Object.(*v1alpha1.MeshiHost).Name, w.next().Object.(*v1alpha1.MeshiHost).Name}
		slices.Sort(got)
		if !slices.Equal(got, []string{"robot-main-1", "robot-main-2"}) {
			h.Errorf("from %q: %v", rv, got)
		}
		late := created(h, h.host("late"))
		w.want(watch.Added, "late")
		h.must(h.c.Delete(h.ctx, late))
		w.want(watch.Deleted, "late")
	}
}

// testWatchSelector: an object that no longer matches is deleted for the
// watcher, and one that begins to match is added.
func testWatchSelector(h *harness) {
	in, out := h.host("in"), h.host("out")
	in.Labels = map[string]string{"rack": "a"}
	created(h, in)
	created(h, out)
	untouched := h.host("untouched")
	untouched.Labels = map[string]string{"rack": "a"}
	created(h, untouched)
	from := h.revision()

	w := h.watchFrom(from, client.MatchingLabels{"rack": "a"})
	h.patch(in, `{"spec":{"maintenance":true}}`)
	w.want(watch.Modified, "in")
	// Not for this watcher, which has begun now: before its first read the
	// store may not know that, and sends a DELETED too many.
	h.patch(out, `{"spec":{"maintenance":true}}`)
	h.patch(in, `{"metadata":{"labels":{"rack":"b"}}}`)
	w.want(watch.Deleted, "in")
	h.patch(in, `{"spec":{"maintenance":false}}`)
	h.patch(out, `{"metadata":{"labels":{"rack":"a"}}}`)
	w.want(watch.Added, "out")
	h.patch(in, `{"metadata":{"labels":{"rack":"a"}}}`)
	w.want(watch.Added, "in")
	h.must(h.c.Delete(h.ctx, in))
	w.want(watch.Deleted, "in")
	h.must(h.c.Delete(h.ctx, untouched))
	w.want(watch.Deleted, "untouched")

	// One that left the selection before the watch began.
	from = h.revision()
	h.patch(out, `{"metadata":{"labels":{"rack":"b"}}}`)
	w = h.watchFrom(from, client.MatchingLabels{"rack": "a"})
	w.want(watch.Deleted, "out")

	// By field.
	w = h.watchFrom(h.revision(), client.MatchingFields{"metadata.name": "second"})
	created(h, h.host("first"))
	created(h, h.host("second"))
	w.want(watch.Added, "second")
}

func testWatchExpired(h *harness) {
	if !h.database() {
		// An API server forgets by the time, and by the number of changes.
		h.Skip("envtest's API server keeps its history for minutes; internal/sqlstore tests what a compaction does")
	}
	// A revision that the database has not reached is of another one.
	h.watchFrom("999999999").wantExpired()
}

func testWatchOptions(h *harness) {
	created(h, h.host("robot-main-1"))
	watchPath := h.hostsPath() + "?watch=true&"
	for query, want := range map[string]int{
		"labelSelector=a%20b%20":      http.StatusBadRequest,
		"fieldSelector=spec.none%3D1": http.StatusBadRequest,
	} {
		if r := h.raw(http.MethodGet, watchPath+query, "", ""); r.code != want {
			h.Errorf("%s: %d %s, want %d", query, r.code, r.body, want)
		}
	}
	// The end of the time the client gives is the end of the stream.
	start := time.Now()
	r := h.raw(http.MethodGet, watchPath+"timeoutSeconds=1", "", "")
	if took := time.Since(start); r.code != http.StatusOK || took < 900*time.Millisecond || took > 8*time.Second {
		h.Errorf("a watch of one second: %d after %s", r.code, took)
	}
	if body := string(r.body); !strings.HasPrefix(body, `{"type":"ADDED","object":{`) || !strings.HasSuffix(body, "}\n") {
		h.Errorf("the stream: %s", body)
	}
	if h.database() {
		// An API server has a 500 for this.
		if r := h.raw(http.MethodGet, watchPath+"resourceVersion=x", "", ""); r.code != http.StatusBadRequest {
			h.Errorf("a resourceVersion that is none: %d %s", r.code, r.body)
		}
		// The clients ask for this, and list when they are refused.
		r := h.raw(http.MethodGet, watchPath+"sendInitialEvents=true&allowWatchBookmarks=true&resourceVersionMatch=NotOlderThan&timeoutSeconds=1", "", "")
		if r.code != http.StatusUnprocessableEntity || !strings.Contains(r.status.Message, "sendInitialEvents") {
			h.Errorf("sendInitialEvents: %d %s", r.code, r.body)
		}
	}
}

// testInformers runs the cache of controller-runtime, which is what meshi
// reads from.
func testInformers(h *harness) {
	created(h, h.host("before"))
	ca, err := cache.New(h.cfg, cache.Options{Scheme: h.scheme, DefaultNamespaces: map[string]cache.Config{h.ns: {}}})
	h.must(err)
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan error, 1)
	defer func() {
		cancel()
		h.must(<-done)
	}()
	inf, err := ca.GetInformer(ctx, &v1alpha1.MeshiHost{}, cache.BlockUntilSynced(false))
	h.must(err)
	seen := make(chan string, 100)
	_, err = inf.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { seen <- "add " + o.(*v1alpha1.MeshiHost).Name },
		UpdateFunc: func(_, o any) { seen <- "update " + o.(*v1alpha1.MeshiHost).Name },
		DeleteFunc: func(o any) { seen <- "delete " + o.(*v1alpha1.MeshiHost).Name },
	})
	h.must(err)
	go func() { done <- ca.Start(ctx) }()
	want := func(events ...string) {
		h.Helper()
		for _, e := range events {
			select {
			case got := <-seen:
				if got != e {
					h.Fatalf("the informer saw %q, want %q", got, e)
				}
			case <-time.After(20 * time.Second):
				h.Fatalf("the informer did not see %q", e)
			}
		}
	}
	want("add before")
	for i := range 3 {
		o := created(h, h.host(fmt.Sprintf("host-%d", i)))
		want("add " + o.Name)
		h.patch(o, `{"spec":{"maintenance":true}}`)
		want("update " + o.Name)
		h.must(h.c.Delete(h.ctx, o))
		want("delete " + o.Name)
	}
	var list v1alpha1.MeshiHostList
	h.must(ca.List(ctx, &list))
	if len(list.Items) != 1 {
		h.Errorf("the cache has %+v", list.Items)
	}
}
