// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package testenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

// roundTripper is an http.RoundTripper made of a function.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// Unreachable is cfg for a store that is not there: every request fails
// as when a connection is refused.
func Unreachable(cfg *rest.Config) *rest.Config {
	return wrap(cfg, func(http.RoundTripper) http.RoundTripper {
		return roundTripper(func(req *http.Request) (*http.Response, error) {
			closeBody(req)
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		})
	})
}

// Forbidden is cfg for somebody without any right: every request is
// answered 403, as Kubernetes answers such a user.
func Forbidden(cfg *rest.Config) *rest.Config {
	return wrap(cfg, func(http.RoundTripper) http.RoundTripper {
		return roundTripper(func(req *http.Request) (*http.Response, error) {
			closeBody(req)
			st := apierrors.NewForbidden(schema.GroupResource{}, "", errors.New("the user has no rights")).Status()
			st.TypeMeta = metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}
			b, err := json.Marshal(st)
			if err != nil {
				return nil, err
			}
			return &http.Response{
				Status: "403 Forbidden", StatusCode: http.StatusForbidden, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: req,
			}, nil
		})
	})
}

func wrap(cfg *rest.Config, fn func(http.RoundTripper) http.RoundTripper) *rest.Config {
	out := rest.CopyConfig(cfg)
	out.Wrap(fn)
	return out
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// delayWatches is cfg with every watch later by delay.
func delayWatches(cfg *rest.Config, delay time.Duration) *rest.Config {
	return wrap(cfg, func(next http.RoundTripper) http.RoundTripper {
		return roundTripper(func(req *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(req)
			if err != nil || req.URL.Query().Get("watch") == "" || resp.StatusCode != http.StatusOK {
				return resp, err
			}
			resp.Body = newDelayedBody(resp.Body, delay)
			return resp, nil
		})
	})
}

// delayedBody hands on what it reads from a body a while later. It reads
// all the time, so several events in quick succession are late by the
// delay once, and not each.
type delayedBody struct {
	io.ReadCloser // what the client reads
	source        io.Closer
	closed        chan struct{}
	once          sync.Once
}

func newDelayedBody(source io.ReadCloser, delay time.Duration) *delayedBody {
	r, w := io.Pipe()
	b := &delayedBody{ReadCloser: r, source: source, closed: make(chan struct{})}
	type chunk struct {
		data []byte
		err  error
		due  time.Time
	}
	chunks := make(chan chunk, 1024)
	go func() {
		defer close(chunks)
		for {
			buf := make([]byte, 32<<10)
			n, err := source.Read(buf)
			select {
			case chunks <- chunk{data: buf[:n], err: err, due: time.Now().Add(delay)}:
			case <-b.closed:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		for c := range chunks {
			select {
			case <-time.After(time.Until(c.due)):
			case <-b.closed:
				return
			}
			if len(c.data) > 0 {
				if _, err := w.Write(c.data); err != nil {
					return
				}
			}
			if c.err != nil {
				_ = w.CloseWithError(c.err)
			}
		}
	}()
	return b
}

func (b *delayedBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return errors.Join(b.source.Close(), b.ReadCloser.Close())
}
