// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// lineLog collects a logger's lines.
type lineLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *lineLog) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 1})
}

func (l *lineLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// okHandler answers 204 to whatever reaches it.
var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

// checkErrorAnswer checks an error answer's status and code.
func checkErrorAnswer(t testing.TB, rec *httptest.ResponseRecorder, status int, code string) errorDetail {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d, want %d; body %s", rec.Code, status, rec.Body.String())
	}
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body %q: %v", rec.Body.String(), err)
	}
	if body.Error.Code != code {
		t.Fatalf("code %q, want %q; message %q", body.Error.Code, code, body.Error.Message)
	}
	return body.Error
}

func TestHostCheck(t *testing.T) {
	c, err := newHostCheck([]string{"meshi.example.com", "LOCALHOST", "127.0.0.1", "[::1]", "meshi", "meshi.meshi-system.svc"}, "", logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	h := c.wrap(okHandler)
	for _, tt := range []struct {
		host string
		path string
		want int
	}{
		{"meshi.example.com", "/api/v1/hosts", http.StatusNoContent},
		{"MESHI.Example.COM:8443", "/api/v1/hosts", http.StatusNoContent},
		{"meshi.example.com.", "/", http.StatusNoContent},
		{"localhost:8080", "/", http.StatusNoContent},
		{"127.0.0.1:8080", "/", http.StatusNoContent},
		{"[::1]:8080", "/", http.StatusNoContent},
		{"[::1]", "/", http.StatusNoContent},
		{"::1", "/", http.StatusNoContent},
		{"[0:0:0:0:0:0:0:1]:80", "/", http.StatusNoContent},
		{"[::ffff:127.0.0.1]:80", "/", http.StatusNoContent},
		{"meshi", "/", http.StatusNoContent},
		{"meshi.meshi-system.svc:8080", "/", http.StatusNoContent},
		{"evil.example", "/api/v1/hosts", http.StatusMisdirectedRequest},
		{"evil.example:8080", "/", http.StatusMisdirectedRequest},
		{"meshi.example.com.evil.example", "/", http.StatusMisdirectedRequest},
		{"xmeshi.example.com", "/", http.StatusMisdirectedRequest},
		{"127.0.0.2", "/", http.StatusMisdirectedRequest},
		{"[::2]:80", "/", http.StatusMisdirectedRequest},
		{"", "/", http.StatusMisdirectedRequest},
		{"evil.example", "/healthz", http.StatusNoContent},
		{"evil.example", "/readyz", http.StatusNoContent},
		{"10.244.0.7:8080", "/readyz", http.StatusNoContent},
		{"evil.example", "/healthz/", http.StatusMisdirectedRequest},
		{"evil.example", "/api/healthz", http.StatusMisdirectedRequest},
	} {
		r := httptest.NewRequest(http.MethodGet, tt.path, nil)
		r.Host = tt.host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if tt.want == http.StatusMisdirectedRequest {
			d := checkErrorAnswer(t, rec, http.StatusMisdirectedRequest, authz.CodeMisdirectedHost)
			if tt.host != "" && !strings.Contains(d.Message, tt.host) {
				t.Errorf("host %q: message %q does not name it", tt.host, d.Message)
			}
		} else if rec.Code != tt.want {
			t.Errorf("host %q path %s: status %d, want %d", tt.host, tt.path, rec.Code, tt.want)
		}
	}
}

func TestHostCheckConfigHosts(t *testing.T) {
	c, err := newHostCheck([]string{"meshi"}, "", logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	if c.allowed("public.example.com") {
		t.Fatal("a host of auth.yaml allowed before it was set")
	}
	c.setConfigHosts("https://Public.Example.com:8443", []string{"extra.example.com", "not a host"})
	for _, h := range []string{"public.example.com", "public.example.com:8443", "extra.example.com", "meshi"} {
		if !c.allowed(h) {
			t.Errorf("%q not allowed", h)
		}
	}
	// A new configuration replaces the old one; the flag's hosts stay.
	c.setConfigHosts("http://127.0.0.1:9090", nil)
	if c.allowed("public.example.com") || c.allowed("extra.example.com") || !c.allowed("127.0.0.1:9090") || !c.allowed("meshi") {
		t.Error("the configuration's hosts were not replaced")
	}
	// The three names of this machine are one place for an http publicURL,
	// and not for one of another machine.
	for _, h := range []string{"localhost:9090", "[::1]:9090"} {
		if !c.allowed(h) {
			t.Errorf("%q not allowed beside http://127.0.0.1:9090", h)
		}
	}
	c.setConfigHosts("https://public.example.com", nil)
	if c.allowed("localhost") || c.allowed("127.0.0.1") {
		t.Error("the names of this machine are allowed beside an https publicURL")
	}
	c.setConfigHosts("", nil)
	if c.allowed("127.0.0.1") {
		t.Error("the host of a removed publicURL is still allowed")
	}
}

// An empty --allowed-hosts turns the check off, whatever auth.yaml says.
func TestHostCheckOff(t *testing.T) {
	logs := &lineLog{}
	c, err := newHostCheck(nil, "", logs.logger())
	if err != nil {
		t.Fatal(err)
	}
	c.setConfigHosts("https://meshi.example.com", []string{"other.example.com"})
	r := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	r.Host = "evil.example"
	rec := httptest.NewRecorder()
	c.wrap(okHandler).ServeHTTP(rec, r)
	if rec.Code != http.StatusNoContent {
		t.Errorf("status %d with the check off", rec.Code)
	}
	lines := logs.all()
	if len(lines) != 2 || !strings.Contains(lines[0], "the Host header check is off") || strings.Contains(lines[0], "WARNING") || !strings.Contains(lines[1], "WARNING") {
		t.Errorf("lines %q, want the start line, then one WARNING once publicURL is set", lines)
	}
	c.setConfigHosts("https://meshi.example.com", nil)
	if got := len(logs.all()); got != 2 {
		t.Errorf("%d lines after another change, want the WARNING once", got)
	}

	logs = &lineLog{}
	if _, err := newHostCheck([]string{"", " "}, "https://meshi.example.com", logs.logger()); err != nil {
		t.Fatal(err)
	}
	if lines := logs.all(); len(lines) != 1 || !strings.Contains(lines[0], "WARNING: the Host header check is off") {
		t.Errorf("lines %q, want one WARNING", lines)
	}
}

func TestHostCheckLongHost(t *testing.T) {
	c, err := newHostCheck([]string{"meshi"}, "", logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = strings.Repeat("a", 5000) + ".example"
	rec := httptest.NewRecorder()
	c.wrap(okHandler).ServeHTTP(rec, r)
	d := checkErrorAnswer(t, rec, http.StatusMisdirectedRequest, authz.CodeMisdirectedHost)
	if len(d.Message) > 300 {
		t.Errorf("the message repeats %d bytes", len(d.Message))
	}
}

func TestParseAllowedHosts(t *testing.T) {
	got, err := ParseAllowedHosts([]string{"Meshi.Example.COM", "", " localhost ", "[::1]", "::ffff:127.0.0.1", "10.0.0.1", "meshi.meshi-system.svc.cluster.local."})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"meshi.example.com", "localhost", "::1", "127.0.0.1", "10.0.0.1", "meshi.meshi-system.svc.cluster.local"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, bad := range []string{"https://meshi.example.com", "meshi.example.com:443", "meshi.example.com/ui", "a b", "fe80::1%eth0", "under_score.example", "-meshi", "."} {
		if _, err := ParseAllowedHosts([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := newHostCheck([]string{"https://x"}, "", logr.Discard()); err == nil {
		t.Error("newHostCheck accepted a URL")
	}
}

func FuzzHostHeader(f *testing.F) {
	for _, s := range []string{
		"meshi.example.com", "MESHI.example.com:443", "meshi.example.com.", "[::1]:8080", "::1", "127.0.0.1:80",
		"[::ffff:127.0.0.1]", "", ":", "[", "]", "[]:80", "a:b:c", "evil.example", "meshi.example.com\x00", "[fe80::1%25eth0]:1",
		"meshi.example.com:8080:9090", " meshi.example.com ",
	} {
		f.Add(s)
	}
	allowed := []string{"meshi.example.com", "localhost", "127.0.0.1", "::1", "meshi"}
	c, err := newHostCheck(allowed, "", logr.Discard())
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, host string) {
		n := normalizeHost(host)
		// A host is allowed exactly when its normalized form is listed.
		if got, want := c.allowed(host), slices.Contains(allowed, n); got != want {
			t.Fatalf("allowed(%q) = %v, normalized %q", host, got, n)
		}
		// Case, a port and a trailing dot do not change the answer for a
		// host name.
		if name, err := parseAllowedHost(host); err == nil && !strings.Contains(name, ":") {
			one, _ := newHostCheck([]string{name}, "", logr.Discard())
			for _, v := range []string{name, strings.ToUpper(name), name + ":8443", name + "."} {
				if !one.allowed(v) {
					t.Fatalf("%q not allowed with %q listed", v, name)
				}
			}
			if one.allowed("x" + name) {
				t.Fatalf("x%s allowed with %q listed", name, name)
			}
		}
	})
}
