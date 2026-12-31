// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package inprocess connects a Kubernetes client to an http.Handler of
// the same process. There is no port and no socket: a request is a call of
// the handler, so nothing outside the process can send one, and the client
// cannot reach anything else.
//
// The package knows nothing of what the handler serves. internal/sqlstore
// answers with it, and internal/manager asks IsConfig whether it runs on
// such a store.
package inprocess

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"sync"

	"github.com/go-logr/logr"
	"k8s.io/client-go/rest"
)

// host is the address in the requests' URLs. Nothing ever looks it up;
// the domain .invalid (RFC 2606) makes sure of it.
const host = "http://in-process.invalid"

// errClosed ends what still runs when a Server is closed.
var errClosed = errors.New("the store is closed")

// Server runs the requests of its configurations (Config) and knows which
// are still running, so that Close can end them all.
type Server struct {
	log logr.Logger
	// ctx ends with Close, and every request's context with it.
	ctx    context.Context
	cancel context.CancelCauseFunc

	// mu guards closed, and makes running.Add impossible after Close began
	// to wait.
	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
}

// NewServer returns a Server that logs to log.
func NewServer(log logr.Logger) *Server {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &Server{log: log, ctx: ctx, cancel: cancel}
}

// Config is a client configuration whose requests h answers. It sends and
// accepts JSON only, and has no limit on the rate of requests.
func (s *Server) Config(h http.Handler) *rest.Config {
	return &rest.Config{
		Host:      host,
		Transport: &transport{server: s, handler: h},
		QPS:       -1,
		ContentConfig: rest.ContentConfig{
			ContentType:        "application/json",
			AcceptContentTypes: "application/json",
		},
	}
}

// IsConfig says whether cfg is a configuration of a Server, or a copy of
// one: wrapping the transport (rest.Config.Wrap) does not hide it.
func IsConfig(cfg *rest.Config) bool {
	if cfg == nil {
		return false
	}
	_, ok := cfg.Transport.(*transport)
	return ok
}

// Close ends the running requests and waits for their handlers. Every
// later request is answered with 503 Service Unavailable (Failure).
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel(errClosed)
	s.running.Wait()
}

// start counts a request in, unless the server is closed.
func (s *Server) start() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.running.Add(1)
	return true
}

// transport is the http.RoundTripper of a configuration.
type transport struct {
	server  *Server
	handler http.Handler
}

// RoundTrip calls the handler. It returns once the handler returned or
// flushed for the first time; from then on the response streams, as a
// watch does.
//
// Where the request's context ends too, what came first counts, however late
// the caller looks: that end, or an answer that was complete. A handler that
// returns after the end may have given up for it, and its answer would tell the
// caller that the store has failed.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	w := newResponse()
	if !t.server.start() {
		closeBody(req)
		answerFailure(w, http.StatusServiceUnavailable, errClosed.Error())
		return w.whole(req), nil
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	stop := context.AfterFunc(t.server.ctx, func() { cancel(errClosed) })
	done := make(chan struct{})
	var ended error // that of req's context, if it ended before the handler did
	go func() {
		defer t.server.running.Done()
		defer cancel(nil)
		defer stop()
		defer close(done)
		defer closeBody(req)
		t.serve(w, req.WithContext(ctx))
		ended = req.Context().Err()
	}()
	select {
	case <-w.streaming:
		return w.stream(req, ctx, cancel), nil
	case <-done:
	case <-req.Context().Done():
		select {
		case <-done:
		default:
			// Nobody will read what the handler flushes, now or later: it must
			// not wait for that.
			_ = w.r.CloseWithError(req.Context().Err())
			return nil, req.Context().Err()
		}
	}
	if ended != nil {
		return nil, ended
	}
	select {
	case <-w.streaming: // flushed, and ended before anybody looked
		return w.stream(req, ctx, cancel), nil
	default:
	}
	return w.whole(req), nil
}

// serve runs the handler. As in net/http, a panic ends this request only:
// it goes to the log with its stack, and the client gets a 500, or, once
// the response streams, an end that is an error. http.ErrAbortHandler
// does the same without a log line.
func (t *transport) serve(w *response, req *http.Request) {
	defer func() {
		v := recover()
		if v == nil {
			w.end(nil)
			return
		}
		if err, ok := v.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
			t.server.log.Error(fmt.Errorf("panic: %v", v), "a request to the store failed",
				"method", req.Method, "path", req.URL.Path, "stack", string(debug.Stack()))
		}
		w.fail()
	}()
	t.handler.ServeHTTP(w, req)
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// response is the http.ResponseWriter of one request. It keeps the whole
// body until the handler flushes: a handler that never does is not slowed
// by a client that reads late, and leaves nothing behind when the client
// does not read at all.
type response struct {
	header http.Header
	code   int
	buf    bytes.Buffer

	// streaming is closed by the first Flush. From then on sent is the
	// header as it was, and what is written goes through the pipe.
	streaming chan struct{}
	sent      http.Header
	r         *io.PipeReader
	w         *io.PipeWriter
}

var _ http.Flusher = (*response)(nil)

func newResponse() *response {
	r, w := io.Pipe()
	return &response{header: http.Header{}, streaming: make(chan struct{}), r: r, w: w}
}

func (w *response) Header() http.Header { return w.header }

func (w *response) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}

func (w *response) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.buf.Write(b)
}

// Flush hands what was written to the client, and waits until it has read
// it or has gone.
func (w *response) Flush() {
	w.WriteHeader(http.StatusOK)
	if w.sent == nil {
		w.sent = w.header.Clone()
		close(w.streaming)
	}
	if w.buf.Len() > 0 {
		_, _ = w.w.Write(w.buf.Bytes())
		w.buf.Reset()
	}
}

// end ends the body, with err for the client's next read if it is not nil.
func (w *response) end(err error) {
	if w.sent != nil {
		w.Flush()
	}
	_ = w.w.CloseWithError(err)
}

// fail ends the response of a handler that panicked.
func (w *response) fail() {
	if w.sent != nil {
		w.end(io.ErrUnexpectedEOF)
		return
	}
	w.header, w.code = http.Header{}, 0
	w.buf.Reset()
	answerFailure(w, http.StatusInternalServerError, "the store failed to answer; its log says why")
}

// whole is the response of a handler that returned without a Flush.
func (w *response) whole(req *http.Request) *http.Response {
	w.WriteHeader(http.StatusOK)
	return newHTTPResponse(req, w.code, w.header, int64(w.buf.Len()), io.NopCloser(&w.buf))
}

// stream is the response of a handler that still runs.
func (w *response) stream(req *http.Request, ctx context.Context, cancel context.CancelCauseFunc) *http.Response {
	// A request that ends while nobody reads must not leave the handler
	// waiting in Flush. After the handler's own end this changes nothing.
	context.AfterFunc(ctx, func() { _ = w.w.CloseWithError(context.Cause(ctx)) })
	return newHTTPResponse(req, w.code, w.sent, -1, &streamBody{PipeReader: w.r, cancel: cancel})
}

func newHTTPResponse(req *http.Request, code int, header http.Header, length int64, body io.ReadCloser) *http.Response {
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", code, http.StatusText(code)),
		StatusCode:    code,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          body,
		ContentLength: length,
		Request:       req,
	}
}

// streamBody is the body of a streamed response. Closing it ends the
// request, as hanging up does.
type streamBody struct {
	*io.PipeReader
	cancel context.CancelCauseFunc
}

func (b *streamBody) Close() error {
	b.cancel(nil)
	return b.PipeReader.Close()
}
