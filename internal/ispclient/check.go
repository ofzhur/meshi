// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ispclient

import (
	"net"
	"net/http"
	"time"
)

// asking is c with every request asking check first. One call of a provider may
// be several requests, and it tries some of them again. nil is a client with
// the times of ump's own.
func asking(c *http.Client, check func() error) *http.Client {
	if c == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		t.TLSHandshakeTimeout = 10 * time.Second
		c = &http.Client{Timeout: time.Minute, Transport: t}
	}
	asks := *c
	if asks.Transport == nil {
		asks.Transport = http.DefaultTransport
	}
	asks.Transport = &askingTransport{next: asks.Transport, check: check}
	return &asks
}

type askingTransport struct {
	next  http.RoundTripper
	check func() error
}

func (t *askingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.check(); err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	return t.next.RoundTrip(r)
}
