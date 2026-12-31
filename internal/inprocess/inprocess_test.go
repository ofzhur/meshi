// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inprocess

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// logLines is a logger whose lines a test can read.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(_, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, args)
	}, funcr.Options{})
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// serve returns an HTTP client of h, and its server and log.
func serve(t *testing.T, h http.HandlerFunc) (*http.Client, *Server, *logLines) {
	t.Helper()
	log := &logLines{}
	s := NewServer(log.logger())
	t.Cleanup(s.Close)
	c, err := rest.HTTPClientFor(s.Config(h))
	if err != nil {
		t.Fatal(err)
	}
	return c, s, log
}

func get(t *testing.T, ctx context.Context, c *http.Client) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestWholeResponse(t *testing.T) {
	c, _, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Test", "yes")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(append([]byte("got "), b...))
	})
	resp, err := c.Post(host+"/x", "text/plain", strings.NewReader("this"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != "got this" || resp.StatusCode != http.StatusCreated || resp.Header.Get("X-Test") != "yes" || resp.ContentLength != 8 {
		t.Errorf("response %d %v %q (length %d), %v", resp.StatusCode, resp.Header, b, resp.ContentLength, err)
	}
}

func TestStream(t *testing.T) {
	next := make(chan string)
	ended := make(chan struct{})
	c, _, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		w.(http.Flusher).Flush()
		for {
			select {
			case line := <-next:
				_, _ = io.WriteString(w, line+"\n")
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	resp := get(t, t.Context(), c)
	lines := bufio.NewScanner(resp.Body)
	for _, want := range []string{"one", "two"} {
		next <- want
		if !lines.Scan() || lines.Text() != want {
			t.Fatalf("line %q (%v), want %q", lines.Text(), lines.Err(), want)
		}
	}
	// Hanging up ends the handler.
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ended, "the handler after the client hung up")
}

// TestStreamEnds: the end of a handler is the end of the body, not an
// error, however late the client reads it.
func TestStreamEnds(t *testing.T) {
	ended := make(chan struct{})
	c, _, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		defer close(ended)
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "last")
	})
	resp := get(t, t.Context(), c)
	waitFor(t, ended, "the handler")
	time.Sleep(10 * time.Millisecond)
	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != "last" {
		t.Errorf("read %q, %v", b, err)
	}
}

// TestUnreadResponse: a client that never reads does not keep a handler
// that does not stream.
func TestUnreadResponse(t *testing.T) {
	c, s, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 1<<20)) })
	get(t, t.Context(), c)
	closeInTime(t, s)
}

func TestPanic(t *testing.T) {
	t.Run("before the response", func(t *testing.T) {
		c, _, log := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Test", "yes")
			_, _ = io.WriteString(w, "half of a")
			panic("a mistake")
		})
		resp := get(t, t.Context(), c)
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusInternalServerError || strings.Contains(string(b), "half") || strings.Contains(string(b), "mistake") {
			t.Errorf("response %d %q", resp.StatusCode, b)
		}
		if l := log.String(); !strings.Contains(l, "a mistake") || !strings.Contains(l, "inprocess_test.go") {
			t.Errorf("the log lacks the panic or its stack: %s", l)
		}
	})
	t.Run("while streaming", func(t *testing.T) {
		c, _, log := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.(http.Flusher).Flush()
			panic(errors.New("a mistake"))
		})
		resp := get(t, t.Context(), c)
		if _, err := io.ReadAll(resp.Body); err == nil {
			t.Error("the stream ended without an error")
		}
		if l := log.String(); !strings.Contains(l, "a mistake") {
			t.Errorf("the log lacks the panic: %s", l)
		}
	})
	t.Run("abort", func(t *testing.T) {
		c, _, log := serve(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
		if resp := get(t, t.Context(), c); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("status %d", resp.StatusCode)
		}
		if l := log.String(); l != "" {
			t.Errorf("the log has %s", l)
		}
	})
}

// TestCancelledRequest: the caller does not wait for a handler that is
// slow to notice, and the handler not for the caller when it streams what
// nobody will read.
func TestCancelledRequest(t *testing.T) {
	release, ended := make(chan struct{}), make(chan struct{})
	c, s, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		defer close(ended)
		<-release
		for range 2 {
			_, _ = io.WriteString(w, "line\n")
			w.(http.Flusher).Flush()
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, host+"/x", nil)
	if _, err := c.Do(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v", err)
	}
	close(release)
	waitFor(t, ended, "the handler of the cancelled request")
	closeInTime(t, s)
}

// slowCaller is the context of a caller on a busy machine: before it comes to
// look at it, other things happen.
type slowCaller struct {
	context.Context
	before func()
}

func (c slowCaller) Done() <-chan struct{} {
	c.before()
	return c.Context.Done()
}

// TestEndAndAnswer: of the end of a request and its answer the first one counts,
// also when both are there before the caller looks. So the answer of a handler
// that gave up for the end is no failure of the store.
func TestEndAndAnswer(t *testing.T) {
	for _, first := range []string{"the end", "the answer"} {
		for range 20 { // who takes any of the two gets the right one half of the time
			// Each request has its own server: the handler of the one before may still run.
			var asked atomic.Pointer[http.Request]
			c, _, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
				asked.Store(r)
				answerFailure(w, http.StatusServiceUnavailable, "the request ended before there was an answer")
			})
			ctx, cancel := context.WithCancel(t.Context())
			if first == "the end" {
				cancel()
			}
			req, err := http.NewRequestWithContext(slowCaller{ctx, func() {
				time.Sleep(time.Millisecond) // (the handler runs meanwhile, once it was called)
				if r := asked.Load(); r != nil {
					<-r.Context().Done() // it has answered, or the request has ended already
					cancel()
				}
			}}, http.MethodGet, host+"/x", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := c.Do(req)
			cancel()
			if err == nil {
				_ = resp.Body.Close()
			}
			if first == "the end" && !errors.Is(err, context.Canceled) || first == "the answer" && err != nil {
				t.Fatalf("%s came first, and the caller got the answer: %t, the error: %v", first, err == nil, err)
			}
		}
	}
}

func TestClose(t *testing.T) {
	started := make(chan struct{}, 2)
	c, s, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost { // an ordinary request
			started <- struct{}{}
			<-r.Context().Done()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// A watch whose client does not read.
		w.(http.Flusher).Flush()
		started <- struct{}{}
		for r.Context().Err() == nil {
			_, _ = io.WriteString(w, "line\n")
			w.(http.Flusher).Flush()
		}
	})
	watch := get(t, t.Context(), c)
	codes := make(chan int)
	go func() {
		resp, err := c.Post(host+"/x", "text/plain", nil)
		if err != nil {
			codes <- 0
			return
		}
		_ = resp.Body.Close()
		codes <- resp.StatusCode
	}()
	<-started
	<-started
	closeInTime(t, s)
	if code := <-codes; code != http.StatusServiceUnavailable {
		t.Errorf("the running request got %d", code)
	}
	if _, err := io.ReadAll(watch.Body); err != nil && !errors.Is(err, errClosed) {
		t.Errorf("the watch ended with %v", err)
	}
	if resp := get(t, t.Context(), c); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a request after Close got %d", resp.StatusCode)
	}
	closeInTime(t, s) // once more does no harm
}

// TestCloseRace: requests that begin while the server closes are answered
// or refused, and none is left behind.
func TestCloseRace(t *testing.T) {
	c, s, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				resp, err := c.Get(host + "/x")
				if err != nil {
					t.Errorf("a request while closing: %v", err)
					return
				}
				_ = resp.Body.Close()
			}
		})
	}
	closeInTime(t, s)
	wg.Wait()
}

func TestIsConfig(t *testing.T) {
	s := NewServer(logr.Discard())
	defer s.Close()
	cfg := s.Config(http.NotFoundHandler())
	wrapped := rest.CopyConfig(cfg)
	wrapped.Wrap(func(rt http.RoundTripper) http.RoundTripper { return rt })
	for name, c := range map[string]*rest.Config{"a configuration": cfg, "a wrapped copy": wrapped} {
		if !IsConfig(c) {
			t.Errorf("%s is not known", name)
		}
	}
	for name, c := range map[string]*rest.Config{"none": nil, "a cluster's": {Host: "https://192.0.2.1:6443"}} {
		if IsConfig(c) {
			t.Errorf("%s counts as in-process", name)
		}
	}
}

func waitFor(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not end", what)
	}
}

func closeInTime(t *testing.T, s *Server) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	waitFor(t, done, "Close")
}

// secretGetter returns what reads a Secret from h with a client of the
// API, as meshi does.
func secretGetter(t *testing.T, s *Server, h http.HandlerFunc) func(ctx context.Context) error {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	api, err := client.New(s.Config(h), client.Options{Mapper: mapper, Scheme: clientgoscheme.Scheme})
	if err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context) error {
		return api.Get(ctx, client.ObjectKey{Namespace: "meshi", Name: "x"}, &corev1.Secret{})
	}
}

// TestFailureLate: no answer in the time that a request has is a failure
// of the store too. A caller that goes away before is none, and neither is
// another server that is late.
func TestFailureLate(t *testing.T) {
	s := NewServer(logr.Discard())
	release := make(chan struct{})
	defer s.Close()
	defer close(release)
	get := secretGetter(t, s, func(http.ResponseWriter, *http.Request) { <-release })

	late, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	err := get(late)
	if !errors.Is(err, context.DeadlineExceeded) || !IsFailure(err) || !IsFailure(fmt.Errorf("reading: %w", err)) {
		t.Errorf("a request whose time is over: %v is no failure", err)
	}
	gone, cancel := context.WithCancel(t.Context())
	time.AfterFunc(10*time.Millisecond, cancel)
	if err := get(gone); !errors.Is(err, context.Canceled) || IsFailure(err) {
		t.Errorf("a cancelled request: %v is a failure", err)
	}
	if err := (&url.Error{Op: "Get", URL: "https://192.0.2.1:6443/api", Err: context.DeadlineExceeded}); IsFailure(err) {
		t.Errorf("a cluster that is late: %v is a failure", err)
	}
}

// TestFailure: a client of the API knows a store's own failure from every
// other error, also with words around it; and one that the handler has
// not answered itself counts too.
func TestFailure(t *testing.T) {
	answer := func(w http.ResponseWriter, st metav1.Status) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(st.Code))
		st.TypeMeta = metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}
		_ = json.NewEncoder(w).Encode(&st)
	}
	secrets := schema.GroupResource{Resource: "secrets"}
	for name, c := range map[string]struct {
		handle http.HandlerFunc
		want   bool
		code   int32
	}{
		"full":    {func(w http.ResponseWriter, _ *http.Request) { answer(w, Failure(503, "the disk is full").Status()) }, true, 503},
		"damaged": {func(w http.ResponseWriter, _ *http.Request) { answer(w, Failure(500, "the file is damaged").Status()) }, true, 500},
		"panic":   {func(http.ResponseWriter, *http.Request) { panic("a mistake") }, true, 500},
		"unavailable": {func(w http.ResponseWriter, _ *http.Request) {
			answer(w, apierrors.NewServiceUnavailable("later").Status())
		}, false, 503},
		"not found": {func(w http.ResponseWriter, _ *http.Request) { answer(w, apierrors.NewNotFound(secrets, "x").Status()) }, false, 404},
		"plain":     {func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusServiceUnavailable) }, false, 503},
	} {
		s := NewServer(logr.Discard())
		get := secretGetter(t, s, c.handle)
		check := func(when string, want bool, code int32) {
			t.Helper()
			err := get(t.Context())
			if IsFailure(err) != want || IsFailure(fmt.Errorf("reading: %w", err)) != want {
				t.Errorf("%s: IsFailure(%v) is not %v", when, err, want)
			}
			if st, ok := err.(apierrors.APIStatus); !ok || st.Status().Code != code {
				t.Errorf("%s: %v has not the code %d", when, err, code)
			}
		}
		check(name, c.want, c.code)
		s.Close()
		check(name+", closed", true, http.StatusServiceUnavailable)
	}
	if IsFailure(nil) || IsFailure(errClosed) {
		t.Error("an error of no request counts as a failure of the store")
	}
}

// TestLost: a client knows a write that is wrong after a loss, and which the store
// refused for that, from every failure. A write that nobody says that of is right.
func TestLost(t *testing.T) {
	s := NewServer(logr.Discard())
	defer s.Close()
	err := secretGetter(t, s, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(Lost().ErrStatus.Code))
		_ = json.NewEncoder(w).Encode(Lost().ErrStatus)
	})(t.Context())
	if err = fmt.Errorf("writing: %w", err); !IsLost(err) || IsFailure(err) || IsUnknown(err) || apierrors.IsConflict(err) {
		t.Errorf("%v: IsLost %v, IsFailure %v, IsUnknown %v, IsConflict %v", err, IsLost(err), IsFailure(err), IsUnknown(err), apierrors.IsConflict(err))
	}
	if IsLost(nil) || IsLost(Failure(http.StatusServiceUnavailable, "the disk is full")) || IsLost(Unknown("no answer to the COMMIT")) {
		t.Error("another error counts as a loss")
	}
	at := time.Date(2026, 12, 25, 14, 3, 7, 0, time.UTC)
	if WrongSince(t.Context(), at) {
		t.Error("a write that nobody says anything of is wrong")
	}
	if ctx := UnlessLost(t.Context(), at.Equal); !WrongSince(ctx, at) || WrongSince(ctx, at.Add(1)) {
		t.Error("the write is not asked with the time of the loss")
	}
}

// TestUnknown: a client knows a write whose end is not known, and an object that
// cannot be opened, from other failures of the store. People are told of the
// first.
func TestUnknown(t *testing.T) {
	for _, c := range []struct {
		st                  *apierrors.StatusError
		unknown, unreadable bool
		message             string
	}{
		{Unknown("no answer to the COMMIT"), true, false, UnknownMessage},
		{Failure(http.StatusServiceUnavailable, "the disk is full"), false, false, UnavailableMessage},
		{Unreadable(http.StatusServiceUnavailable, "its key is missing"), false, true, UnavailableMessage},
	} {
		s := NewServer(logr.Discard())
		err := secretGetter(t, s, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(int(c.st.ErrStatus.Code))
			_ = json.NewEncoder(w).Encode(c.st.ErrStatus)
		})(t.Context())
		s.Close()
		err = fmt.Errorf("writing: %w", err)
		if !IsFailure(err) || IsUnknown(err) != c.unknown || IsUnreadable(err) != c.unreadable || FailureMessage(err) != c.message || !apierrors.IsServiceUnavailable(err) {
			t.Errorf("%v: IsFailure %v, IsUnknown %v, IsUnreadable %v, message %q", err, IsFailure(err), IsUnknown(err), IsUnreadable(err), FailureMessage(err))
		}
	}
	if IsUnknown(nil) {
		t.Error("the end of no request is unknown")
	}

	// A request that ends before there is an answer: that comes after the last
	// of them.
	s := NewServer(logr.Discard())
	defer s.Close()
	answer := make(chan struct{})
	defer close(answer)
	c, err := rest.HTTPClientFor(s.Config(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-answer })))
	if err != nil {
		t.Fatal(err)
	}
	for method, unknown := range map[string]bool{http.MethodGet: false, http.MethodPost: true, http.MethodPut: true, http.MethodPatch: true, http.MethodDelete: true} {
		for why, end := range map[string]func(ctx context.Context) (context.Context, context.CancelFunc){
			"its time": func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, time.Millisecond)
			},
			"its caller": func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(time.Millisecond, cancel)
				return ctx, cancel
			},
		} {
			ctx, cancel := end(t.Context())
			req, err := http.NewRequestWithContext(ctx, method, host+"/api/v1/x", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Do(req)
			cancel()
			if err == nil || IsUnknown(fmt.Errorf("writing: %w", err)) != unknown {
				t.Errorf("a %s that %s ended: IsUnknown(%v) is not %v", method, why, err, unknown)
			}
		}
	}
	if err := (&url.Error{Op: "Post", URL: "https://192.0.2.1:6443/api", Err: context.DeadlineExceeded}); IsUnknown(err) {
		t.Errorf("a cluster that is late: %v is an Unknown", err)
	}
}

// TestMayBeStored: only an answer that refuses a change says that it was not
// stored.
func TestMayBeStored(t *testing.T) {
	hosts := schema.GroupResource{Resource: "meshihosts"}
	cluster := func(err error) error {
		return &url.Error{Op: "Post", URL: "https://192.0.2.1:6443/api", Err: err}
	}
	for want, errs := range map[bool][]error{
		false: {
			nil,
			Failure(http.StatusServiceUnavailable, "the database is locked"),
			Failure(http.StatusInternalServerError, "the disk is full"),
			Unreadable(http.StatusInternalServerError, "the object is damaged"),
			Lost(),
			apierrors.NewAlreadyExists(hosts, "x"),
			apierrors.NewConflict(hosts, "x", errors.New("changed")),
			apierrors.NewBadRequest("no"),
			apierrors.NewTooManyRequests("later", 1),
			apierrors.NewForbidden(hosts, "x", errors.New("no right")),
		},
		true: {
			Unknown("no answer to the COMMIT"),
			&url.Error{Op: "Post", URL: host + "/api/v1/x", Err: context.DeadlineExceeded},
			&url.Error{Op: "Post", URL: host + "/api/v1/x", Err: context.Canceled},
			cluster(context.DeadlineExceeded),
			cluster(io.ErrUnexpectedEOF),
			apierrors.NewTimeoutError("no answer in time", 0),
			apierrors.NewServerTimeout(hosts, "create", 1),
			apierrors.NewInternalError(errors.New("etcdserver: request timed out")),
			apierrors.NewServiceUnavailable("away"),
			errors.New("something else"),
		},
	} {
		for _, err := range errs {
			if MayBeStored(err) != want || err != nil && MayBeStored(fmt.Errorf("writing: %w", err)) != want {
				t.Errorf("MayBeStored(%v) is not %v", err, want)
			}
		}
	}
}
