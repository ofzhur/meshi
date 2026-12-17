// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package fakehetzner fakes the Hetzner Robot web service and the Hetzner
// Cloud API, as far as ump's clients (and so meshi) use them: the same
// paths, methods, authentication, JSON shapes, pagination and error
// format. Power actions change the fakes' state, so a power-off is seen
// as off afterwards, and a server that boots with its rescue system armed
// runs that once (Booted). A server may be an installtest.Machine
// (SetMachine), which a test logs in to over SSH.
//
// Robot and Cloud are http.Handlers; serve them with httptest (tests) or
// any http.Server (the dev server). Their mutators are safe for
// concurrent use: tests add and remove servers, switch their power,
// count requests and inject failures (a rate limit, a server error) while
// the fake serves.
//
// The data is made up: addresses are from the documentation ranges
// (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32), names
// are invented, and DefaultRobot and DefaultCloud seed a realistic fleet.
package fakehetzner

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path"
)

// Failure is an error answer a fake gives instead of serving a request,
// in the API's error format.
type Failure struct {
	// Method is the request method it applies to; empty for every method.
	Method string
	// Path is a path.Match pattern of the request paths it applies to
	// ("/server", "/reset/*", "/servers/*/actions/*"); empty for every path.
	Path string
	// Status is the HTTP status of the answer.
	Status int
	// Code and Message are the error's code and message; empty: the
	// API's usual ones for the status.
	Code    string
	Message string
	// Times is how many requests fail; 0: every request until the
	// failures are cleared.
	Times int
}

func (f *Failure) matches(r *http.Request) bool {
	if f.Method != "" && f.Method != r.Method {
		return false
	}
	if f.Path == "" {
		return true
	}
	ok, err := path.Match(f.Path, r.URL.Path)
	return err == nil && ok
}

// recorder counts requests and holds the injected failures; the fakes
// embed it and guard it with their own mutex.
type recorder struct {
	failures []*Failure
	requests map[string]int
	total    int
}

// note counts a request and returns the failure to answer it with, if
// any; the caller holds the fake's mutex.
func (rec *recorder) note(r *http.Request) *Failure {
	if rec.requests == nil {
		rec.requests = map[string]int{}
	}
	rec.requests[r.URL.Path]++
	rec.total++
	for i, f := range rec.failures {
		if !f.matches(r) {
			continue
		}
		out := *f
		if f.Times > 0 {
			f.Times--
			if f.Times == 0 {
				rec.failures = append(rec.failures[:i], rec.failures[i+1:]...)
			}
		}
		return &out
	}
	return nil
}

func (rec *recorder) fail(f Failure) {
	rec.failures = append(rec.failures, &f)
}

// writeJSON answers with v as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// randomHex returns n random bytes in hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// stringsOrEmpty returns list, or an empty list for nil, so that JSON has
// [] where the APIs send [].
func stringsOrEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
