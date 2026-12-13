// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestStartServesAndShutsDown(t *testing.T) {
	hub := NewHub(10)
	e := newEnvWith(t, envConfig{opts: func(o *Options) {
		o.BindAddress = "127.0.0.1:0"
		o.Events = hub
	}})
	srv, err := New(e.srv.opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()
	waitFor(t, func() bool { return srv.Addr() != nil })
	base := "http://" + srv.Addr().String()

	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("healthz %d %q", resp.StatusCode, body)
	}

	// An open event stream does not hold the shutdown up.
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	r := &sseReader{t: t, r: bufio.NewReader(stream.Body)}
	if ev, _ := r.next(); ev != "ready" {
		t.Fatalf("first event %q", ev)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return after its context ended")
	}
	if _, err := http.Get(base + "/healthz"); err == nil {
		t.Error("the server still answers after shutdown")
	}
}

func TestStartFailsOnBusyAddress(t *testing.T) {
	e := newEnvWith(t, envConfig{opts: func(o *Options) { o.BindAddress = "127.0.0.1:0" }})
	first, _ := New(e.srv.opts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = first.Start(ctx) }()
	waitFor(t, func() bool { return first.Addr() != nil })
	opts := e.srv.opts
	opts.BindAddress = first.Addr().String()
	second, _ := New(opts)
	if err := second.Start(ctx); err == nil {
		t.Error("Start on a busy address succeeded")
	}
}
