// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// receive waits for the next event of a subscription.
func receive(t *testing.T, ch <-chan Event) (Event, bool) {
	t.Helper()
	select {
	case e, ok := <-ch:
		return e, ok
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return Event{}, false
}

func TestHubFanOut(t *testing.T) {
	hub := NewHub(2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := hub.Subscribe(ctx)
	bctx, bcancel := context.WithCancel(context.Background())
	b := hub.Subscribe(bctx)
	if n := hub.Subscribers(); n != 2 {
		t.Fatalf("subscribers %d, want 2", n)
	}
	host := robotHost("1")
	hub.Publish(Event{Type: EventAdded, Object: host})
	for _, ch := range []<-chan Event{a, b} {
		if e, ok := receive(t, ch); !ok || e.Type != EventAdded || e.Object != host {
			t.Errorf("event %+v %v", e, ok)
		}
	}

	// b goes away: its channel closes, a goes on.
	bcancel()
	if _, ok := receive(t, b); ok {
		t.Error("b's channel is open after its context ended")
	}
	hub.Publish(Event{Type: EventModified, Object: host})
	if e, _ := receive(t, a); e.Type != EventModified {
		t.Errorf("a got %v", e.Type)
	}
	if n := hub.Subscribers(); n != 1 {
		t.Errorf("subscribers %d, want 1", n)
	}
}

func TestHubDropsSlowSubscriber(t *testing.T) {
	hub := NewHub(1)
	ctx := t.Context()
	slow := hub.Subscribe(ctx)
	fast := hub.Subscribe(ctx)
	var got []string
	for _, typ := range []EventType{EventAdded, EventModified, EventDeleted} {
		hub.Publish(Event{Type: typ, Object: robotHost("1")})
		// The fast subscriber keeps up; the slow one reads nothing.
		e, ok := receive(t, fast)
		if !ok {
			t.Fatal("the fast subscriber was dropped")
		}
		got = append(got, string(e.Type))
	}
	if strings.Join(got, ",") != "ADDED,MODIFIED,DELETED" {
		t.Errorf("fast subscriber got %v", got)
	}
	// The slow one got the first event, then was dropped.
	if e, ok := receive(t, slow); !ok || e.Type != EventAdded {
		t.Errorf("slow subscriber's first event %+v %v", e, ok)
	}
	if _, ok := receive(t, slow); ok {
		t.Error("the slow subscriber was not dropped")
	}
	if hub.Dropped() != 1 {
		t.Errorf("dropped %d, want 1", hub.Dropped())
	}
}

func TestHubClose(t *testing.T) {
	hub := NewHub(0)
	ch := hub.Subscribe(t.Context())
	hub.Close()
	if _, ok := receive(t, ch); ok {
		t.Error("open after Close")
	}
	if _, ok := receive(t, hub.Subscribe(t.Context())); ok {
		t.Error("a subscription after Close is open")
	}
	hub.Publish(Event{Type: EventAdded, Object: robotHost("1")}) // no panic
}

func TestInformerHandler(t *testing.T) {
	hub := NewHub(10)
	ch := hub.Subscribe(t.Context())
	h := informerHandler{hub: hub}
	host := robotHost("1")
	host.ResourceVersion = "5"
	newer := host.DeepCopy()
	newer.ResourceVersion = "6"

	h.OnAdd(host, true) // the first listing: no event
	h.OnAdd(host, false)
	h.OnUpdate(host, host.DeepCopy()) // a resync: no event
	h.OnUpdate(host, newer)
	h.OnDelete(toolscache.DeletedFinalStateUnknown{Key: "default/robot-main-1", Obj: newer})
	h.OnDelete(robotAccount())
	h.OnAdd("not an object", false)
	hub.Close()

	var got []string
	for e := range ch {
		got = append(got, string(e.Type)+" "+e.Object.GetName()+" "+e.Object.GetResourceVersion())
	}
	want := []string{"ADDED robot-main-1 5", "MODIFIED robot-main-1 6", "DELETED robot-main-1 6", "DELETED robot-main "}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("events %q, want %q", got, want)
	}
}

func TestInformerEventSource(t *testing.T) {
	informers := &informertest.FakeInformers{Scheme: testScheme(t)}
	ctx, cancel := context.WithCancel(context.Background())
	src, err := NewInformerEventSource(ctx, informers)
	if err != nil {
		t.Fatal(err)
	}
	sub := src.Subscribe(t.Context())
	hostInformer, err := informers.FakeInformerFor(ctx, &v1alpha1.MeshiHost{})
	if err != nil {
		t.Fatal(err)
	}
	acctInformer, err := informers.FakeInformerFor(ctx, &v1alpha1.MeshiAccount{})
	if err != nil {
		t.Fatal(err)
	}
	hostInformer.Add(robotHost("1"))
	acctInformer.Delete(robotAccount())
	if e, _ := receive(t, sub); e.Type != EventAdded || e.Object.GetName() != "robot-main-1" {
		t.Errorf("event %+v", e)
	}
	if e, _ := receive(t, sub); e.Type != EventDeleted || e.Object.GetName() != "robot-main" {
		t.Errorf("event %+v", e)
	}
	// The source stops with its context.
	cancel()
	if _, ok := receive(t, sub); ok {
		t.Error("subscription open after the source stopped")
	}
}

// sseReader reads server-sent events.
type sseReader struct {
	t *testing.T
	r *bufio.Reader
}

// next reads the next event or comment block: its event name and data,
// or the comment.
func (s *sseReader) next() (event, data string) {
	s.t.Helper()
	type result struct {
		event, data string
		err         error
	}
	ch := make(chan result, 1)
	go func() {
		var res result
		for {
			line, err := s.r.ReadString('\n')
			if err != nil {
				res.err = err
				ch <- res
				return
			}
			line = strings.TrimSuffix(line, "\n")
			switch {
			case line == "":
				ch <- res
				return
			case strings.HasPrefix(line, ":"):
				res.event = "comment"
				res.data = strings.TrimSpace(strings.TrimPrefix(line, ":"))
			case strings.HasPrefix(line, "event: "):
				res.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				res.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			s.t.Fatalf("reading the stream: %v", res.err)
		}
		return res.event, res.data
	case <-time.After(5 * time.Second):
		s.t.Fatal("no event within 5s")
	}
	return "", ""
}

func TestEventStream(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub }})
	e.srv.keepalive = 100 * time.Millisecond
	ts := httptest.NewServer(e.handler)
	defer ts.Close()

	// Unauthenticated: 401, no stream.
	resp, err := http.Get(ts.URL + "/api/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+viewerToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, headers %v", resp.StatusCode, resp.Header)
	}
	r := &sseReader{t: t, r: bufio.NewReader(resp.Body)}
	if ev, data := r.next(); ev != "ready" || data != "{}" {
		t.Fatalf("first event %q %q, want ready {}", ev, data)
	}

	// A host change arrives as a host event.
	waitFor(t, func() bool { return hub.Subscribers() == 1 })
	host := robotHost("2345678")
	host.Spec.Maintenance = true
	hub.Publish(Event{Type: EventModified, Object: host})
	ev, data := r.next()
	if ev != "host" {
		t.Fatalf("event %q, want host", ev)
	}
	var got struct {
		Type   string `json:"type"`
		Object Host   `json:"object"`
	}
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatalf("data %q: %v", data, err)
	}
	if got.Type != "MODIFIED" || got.Object.Name != "robot-main-2345678" || got.Object.Phase != "Maintenance" || got.Object.IPv4 != "192.0.2.17" {
		t.Errorf("host event %+v", got)
	}

	hub.Publish(Event{Type: EventDeleted, Object: robotAccount()})
	ev, data = r.next()
	if ev != "account" || !strings.Contains(data, `"type":"DELETED"`) || !strings.Contains(data, `"name":"robot-main"`) || !strings.Contains(data, `"syncInterval":"15m0s"`) {
		t.Errorf("account event %q %q", ev, data)
	}
	if strings.Contains(data, "credentials\":") {
		t.Errorf("account event shows credentials: %s", data)
	}

	// Idle: keepalive comments.
	if ev, data := r.next(); ev != "comment" || data != "keepalive" {
		t.Errorf("idle stream sent %q %q, want the keepalive comment", ev, data)
	}

	// The client goes: the subscription ends.
	cancel()
	waitFor(t, func() bool { return hub.Subscribers() == 0 })
}

func TestEventStreamEndsWhenDropped(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub }})
	ts := httptest.NewServer(e.handler)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := &sseReader{t: t, r: bufio.NewReader(resp.Body)}
	r.next()
	hub.Close()
	done := make(chan error, 1)
	go func() {
		_, err := r.r.ReadString('\n')
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("the stream went on after the source closed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end")
	}
}

func TestEventStreamWithoutSource(t *testing.T) {
	e := newEnv(t)
	rec := e.admin(http.MethodGet, "/api/v1/events", nil)
	expectError(t, rec, http.StatusServiceUnavailable, CodeUnavailable)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// openStream opens GET /api/v1/events on a test server with a token.
func openStream(t *testing.T, url, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// expectStreamEnd fails unless the stream's body ends within 5s.
func expectStreamEnd(t *testing.T, resp *http.Response, why string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("the stream went on: %s", why)
	}
}

// A stream ends once its token no longer holds (rotated, or its role
// turned off), as a new request would get a 401; the client reconnects
// and gets it.
func TestEventStreamEndsWhenTokenRevoked(t *testing.T) {
	for _, tt := range []struct{ name, content string }{
		{"rotated", "rotated-viewer-token-000000000000000"},
		{"role off", "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			hub := NewHub(10)
			e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub }})
			e.srv.keepalive = 20 * time.Millisecond
			ts := httptest.NewServer(e.handler)
			// Before the streams' cleanups (which close them), so after.
			t.Cleanup(ts.Close)
			viewer := openStream(t, ts.URL, viewerToken)
			admin := openStream(t, ts.URL, adminToken)
			r := &sseReader{t: t, r: bufio.NewReader(viewer.Body)}
			if ev, _ := r.next(); ev != "ready" {
				t.Fatalf("first event %q, want ready", ev)
			}
			if ev, _ := r.next(); ev != "comment" {
				t.Fatalf("second event %q, want the keepalive", ev)
			}

			path := filepath.Join(e.dir, "viewer")
			writeFile(t, path, tt.content)
			later := time.Now().Add(time.Minute)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
			e.clock.Add(token.DefaultCheckInterval)
			expectStreamEnd(t, viewer, "its token was revoked")

			// Other tokens' streams go on.
			ar := &sseReader{t: t, r: bufio.NewReader(admin.Body)}
			ar.next()
			for range 3 {
				if ev, _ := ar.next(); ev != "comment" {
					t.Fatalf("admin stream: %q, want keepalives", ev)
				}
			}
		})
	}
}

// HEAD has no body to stream: the headers, and the request is done.
func TestEventStreamHead(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodHead, "/api/v1/events", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+viewerToken)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		e.handler.ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Fatal("HEAD /api/v1/events did not return")
	}
	expectStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type %q", ct)
	}
	if rec.Body.Len() != 0 || hub.Subscribers() != 0 {
		t.Errorf("HEAD subscribed or wrote a body: %q, %d subscribers", rec.Body.String(), hub.Subscribers())
	}
}

// The streams open at once are bounded; past the bound the answer is 429
// too_many_streams with Retry-After (the UI polls and retries).
func TestEventStreamLimit(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub }})
	e.srv.maxStreams = 2
	ts := httptest.NewServer(e.handler)
	t.Cleanup(ts.Close)
	first := openStream(t, ts.URL, viewerToken)
	second := openStream(t, ts.URL, adminToken)
	for _, resp := range []*http.Response{first, second} {
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, want 200", resp.StatusCode)
		}
	}
	expectStreamRefused(t, openStream(t, ts.URL, adminToken), "this server (2)")

	// A stream that ends frees its place.
	first.Body.Close()
	waitFor(t, func() bool {
		resp := openStream(t, ts.URL, viewerToken)
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return false
		}
		return true
	})
}

// expectStreamRefused fails unless a stream was refused with 429
// too_many_streams, Retry-After and a message that holds want.
func expectStreamRefused(t *testing.T, resp *http.Response, want string) {
	t.Helper()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "30" ||
		!strings.Contains(string(body), authz.CodeTooManyStreams) || !strings.Contains(string(body), want) {
		t.Fatalf("a stream past the limit: status %d, Retry-After %q, body %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
}

// Each shared token role has its own cap; so has each session, and in
// auth mode none each source address.
func TestEventStreamCapsPerPrincipal(t *testing.T) {
	t.Run("token role", func(t *testing.T) {
		hub := NewHub(10)
		e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub }})
		e.srv.maxStreamsPerToken = 2
		ts := httptest.NewServer(e.handler)
		t.Cleanup(ts.Close)
		for range 2 {
			if resp := openStream(t, ts.URL, viewerToken); resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d", resp.StatusCode)
			}
		}
		expectStreamRefused(t, openStream(t, ts.URL, viewerToken), "the viewer token (2)")
		if resp := openStream(t, ts.URL, adminToken); resp.StatusCode != http.StatusOK {
			t.Fatalf("the admin token's stream: %d", resp.StatusCode)
		}
		if got := streamGauge(t, "token"); got != 3 {
			t.Errorf("meshi_api_event_streams{kind=token} %v, want 3", got)
		}
	})
	t.Run("session", func(t *testing.T) {
		sessions := newTestSessions()
		sessions.add("s-1", "alice", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"*"}})
		sessions.add("s-2", "alice", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"*"}})
		hub := NewHub(10)
		e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub; withSessions(sessions)(o) }})
		e.srv.maxStreamsPerSession = 1
		ts := httptest.NewServer(e.handler)
		t.Cleanup(ts.Close)
		if resp := openSessionStream(t, ts.URL, "s-1"); resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		expectStreamRefused(t, openSessionStream(t, ts.URL, "s-1"), "this session (1)")
		if resp := openSessionStream(t, ts.URL, "s-2"); resp.StatusCode != http.StatusOK {
			t.Fatalf("another session's stream: %d", resp.StatusCode)
		}
	})
	t.Run("address in auth mode none", func(t *testing.T) {
		hub := NewHub(10)
		e := newEnvWith(t, envConfig{opts: func(o *Options) {
			o.Events = hub
			o.AuthMode = AuthModeNone
			o.TrustedProxies = []string{"127.0.0.1"}
		}})
		e.srv.maxStreamsPerAddress = 1
		ts := httptest.NewServer(e.handler)
		t.Cleanup(ts.Close)
		open := func(forwardedFor string) *http.Response {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/events", nil)
			req.Header.Set("X-Forwarded-For", forwardedFor)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { resp.Body.Close() })
			return resp
		}
		if resp := open("203.0.113.1"); resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		expectStreamRefused(t, open("203.0.113.1"), "this address (1)")
		if resp := open("203.0.113.2"); resp.StatusCode != http.StatusOK {
			t.Fatalf("another address's stream: %d", resp.StatusCode)
		}
	})
}

// streamGauge reads meshi_api_event_streams of a kind.
func streamGauge(t *testing.T, kind string) float64 {
	t.Helper()
	m := &dto.Metric{}
	if err := eventStreams.WithLabelValues(kind).Write(m); err != nil {
		t.Fatal(err)
	}
	return m.GetGauge().GetValue()
}

// openSessionStream opens GET /api/v1/events with a test session.
func openSessionStream(t *testing.T, url, session string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(sessionHeader, session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// Each event goes only to principals that read its namespace. A stream
// ends when its principal no longer reads any namespace, and when its
// session ends.
func TestEventStreamNamespaces(t *testing.T) {
	sessions := newTestSessions()
	sessions.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{"team-a"}})
	sessions.add("s-bob", "bob", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{"team-b"}})
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub; withSessions(sessions)(o) }})
	e.srv.keepalive = time.Hour
	ts := httptest.NewServer(e.handler)
	t.Cleanup(ts.Close)
	alice := &sseReader{t: t, r: bufio.NewReader(openSessionStream(t, ts.URL, "s-alice").Body)}
	bobResp := openSessionStream(t, ts.URL, "s-bob")
	bob := &sseReader{t: t, r: bufio.NewReader(bobResp.Body)}
	for _, r := range []*sseReader{alice, bob} {
		if ev, _ := r.next(); ev != "ready" {
			t.Fatalf("first event %q", ev)
		}
	}
	waitFor(t, func() bool { return hub.Subscribers() == 2 })
	hub.Publish(Event{Type: EventModified, Object: robotHost("1")})
	hub.Publish(Event{Type: EventModified, Object: cloudHost("team-b", "cloud-b", "2")})
	hub.Publish(Event{Type: EventModified, Object: cloudHost("team-a", "cloud-a", "1")})
	if _, data := alice.next(); !strings.Contains(data, `"namespace":"team-a"`) {
		t.Errorf("alice got %s, want the host of team-a only", data)
	}
	if _, data := bob.next(); !strings.Contains(data, `"namespace":"team-b"`) {
		t.Errorf("bob got %s, want the host of team-b only", data)
	}

	// Bob's binding goes: his stream ends at the next event.
	sessions.setRoles("bob")
	hub.Publish(Event{Type: EventModified, Object: cloudHost("team-a", "cloud-a", "1")})
	expectStreamEnd(t, bobResp, "bob reads no namespace any more")
	if _, data := alice.next(); !strings.Contains(data, `"namespace":"team-a"`) {
		t.Errorf("alice got %s", data)
	}

	// Alice's session ends: so does her stream.
	sessions.end("s-alice")
	hub.Publish(Event{Type: EventModified, Object: cloudHost("team-a", "cloud-a", "1")})
	done := make(chan error, 1)
	go func() {
		_, err := alice.r.ReadString('\n')
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("alice's stream went on after her session ended")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("alice's stream did not end")
	}
}

// A stream outlives the server's ReadTimeout: it clears the read deadline
// before it streams, else the deadline would end the request's context.
func TestEventStreamOutlivesReadTimeout(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.BindAddress = "127.0.0.1:0"
		o.Events = hub
	}})
	e.srv.readTimeout = 100 * time.Millisecond
	e.srv.keepalive = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.srv.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	waitFor(t, func() bool { return e.srv.Addr() != nil })
	resp := openStream(t, "http://"+e.srv.Addr().String(), viewerToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	r := &sseReader{t: t, r: bufio.NewReader(resp.Body)}
	if ev, _ := r.next(); ev != "ready" {
		t.Fatalf("first event %q", ev)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ev, _ := r.next(); ev != "comment" {
			t.Fatalf("event %q, want keepalives", ev)
		}
	}
	hub.Publish(Event{Type: EventModified, Object: robotHost("1")})
	for {
		if ev, _ := r.next(); ev == "host" {
			break
		}
	}
}

// A client that stops reading does not hold its stream (a goroutine, a
// connection and its buffers) for good: a write that cannot go out ends
// the stream after the write timeout.
func TestEventStreamWriteTimeout(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.Events = hub }})
	e.srv.streamWriteTimeout = 200 * time.Millisecond
	returned := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.handler.ServeHTTP(w, r)
		returned <- struct{}{}
	}))
	defer ts.Close()
	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.(*net.TCPConn).SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /api/v1/events HTTP/1.1\r\nHost: meshi.example.com\r\nAuthorization: Bearer %s\r\n\r\n", viewerToken)
	waitFor(t, func() bool { return hub.Subscribers() == 1 })

	// Large events until the server's writes block and the hub drops the
	// subscriber.
	big := robotHost("2345678", func(h *v1alpha1.MeshiHost) { h.Spec.Description = strings.Repeat("x", 64<<10) })
	deadline := time.Now().Add(30 * time.Second)
	for hub.Dropped() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the server's writes never blocked")
		}
		hub.Publish(Event{Type: EventModified, Object: big})
		time.Sleep(time.Millisecond)
	}
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("a stream whose client reads nothing stayed open")
	}
}
