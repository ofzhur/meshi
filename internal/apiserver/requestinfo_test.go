// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

func mustProxies(t testing.TB, cidrs ...string) []netip.Prefix {
	t.Helper()
	p, err := ParseTrustedProxies(cidrs)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSourceAddress(t *testing.T) {
	trusted := mustProxies(t, "10.0.0.0/8", "192.168.0.0/16", "2001:db8:aaaa::/48")
	many := make([]string, 40)
	for i := range many {
		many[i] = fmt.Sprintf("10.0.1.%d", i)
	}
	for _, tt := range []struct {
		name   string
		remote string
		xff    []string
		want   string
	}{
		{"untrusted peer, no header", "203.0.113.5:1234", nil, "203.0.113.5"},
		{"untrusted peer: the header is not read", "203.0.113.5:1234", []string{"198.51.100.1"}, "203.0.113.5"},
		{"trusted peer, no header", "10.0.0.1:1234", nil, "10.0.0.1"},
		{"trusted peer", "10.0.0.1:1234", []string{"203.0.113.9"}, "203.0.113.9"},
		{"a client's own entry is skipped", "10.0.0.1:1234", []string{"198.51.100.1, 203.0.113.9"}, "203.0.113.9"},
		{"through two proxies", "10.0.0.1:1234", []string{"198.51.100.1, 203.0.113.9, 10.0.0.5"}, "203.0.113.9"},
		{"every hop trusted", "10.0.0.1:1234", []string{"10.0.0.7, 192.168.1.1"}, "10.0.0.7"},
		{"garbage stops at the last proxy", "10.0.0.1:1234", []string{"garbage, 10.0.0.5"}, "10.0.0.5"},
		{"garbage right away", "10.0.0.1:1234", []string{"garbage"}, "10.0.0.1"},
		{"empty header", "10.0.0.1:1234", []string{""}, "10.0.0.1"},
		{"entry with a port", "10.0.0.1:1234", []string{"203.0.113.9:4711"}, "203.0.113.9"},
		{"IPv6 entry with a port", "10.0.0.1:1234", []string{"[2001:db8::9]:4711"}, "2001:db8::9"},
		{"IPv6 entry in brackets", "10.0.0.1:1234", []string{"[2001:db8::9]"}, "2001:db8::9"},
		{"IPv6 entry", "10.0.0.1:1234", []string{" 2001:DB8::9 "}, "2001:db8::9"},
		{"mapped entry", "10.0.0.1:1234", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		{"several headers", "10.0.0.1:1234", []string{"198.51.100.1", "203.0.113.9, 10.0.0.5"}, "203.0.113.9"},
		{"several headers, right one trusted", "10.0.0.1:1234", []string{"203.0.113.9", "10.0.0.5"}, "203.0.113.9"},
		{"IPv6 trusted peer", "[2001:db8:aaaa::1]:443", []string{"203.0.113.9"}, "203.0.113.9"},
		{"mapped trusted peer", "[::ffff:10.0.0.1]:443", []string{"203.0.113.9"}, "203.0.113.9"},
		{"peer that is no address", "pipe", []string{"203.0.113.9"}, "pipe"},
		{"at most 32 hops", "10.0.0.1:1234", []string{"203.0.113.9, " + strings.Join(many, ", ")}, "10.0.1.8"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, peer := sourceAddress(tt.remote, tt.xff, trusted)
			if got != tt.want {
				t.Errorf("source %q, want %q", got, tt.want)
			}
			if want := token.PeerAddress(tt.remote); peer != want {
				t.Errorf("peer %q, want %q", peer, want)
			}
		})
	}
}

func TestRequestInfo(t *testing.T) {
	ri := newRequestInfo(mustProxies(t, "10.0.0.0/8"))
	var seen []*RequestInfo
	var origins []token.Origin
	h := ri.wrap(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		info := RequestInfoFrom(r.Context())
		if info == nil {
			t.Fatal("no request info")
		}
		info.SetPrincipal(authz.NewTokenPrincipal(authz.RoleViewer))
		seen = append(seen, info)
		origins = append(origins, RequestOrigin(r))
	}))
	for _, remote := range []string{"10.0.0.1:1", "203.0.113.5:2", "192.168.0.1:3"} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", "198.51.100.7")
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	if len(seen) != 3 {
		t.Fatalf("%d requests seen", len(seen))
	}
	want := []string{"198.51.100.7", "203.0.113.5", "192.168.0.1"}
	hex16 := regexp.MustCompile(`^[0-9a-f]{16}$`)
	for i, info := range seen {
		if info.Address != want[i] || !hex16.MatchString(info.ID) {
			t.Errorf("request %d: %+v", i, info)
		}
		if info.PrincipalName() != "token:viewer" || info.Principal().TokenRole != authz.RoleViewer {
			t.Errorf("request %d: principal %v", i, info.Principal())
		}
		if origins[i] != (token.Origin{Address: info.Address, RequestID: info.ID}) {
			t.Errorf("request %d: origin %+v", i, origins[i])
		}
	}
	if seen[0].ID == seen[1].ID || seen[1].ID == seen[2].ID {
		t.Error("two requests have the same ID")
	}

	// auth.yaml's proxies count with the flag's.
	ri.setConfigProxies(mustProxies(t, "192.168.0.0/16"))
	if !slices.Equal(ri.trusted(), mustProxies(t, "10.0.0.0/8", "192.168.0.0/16")) {
		t.Errorf("trusted %v", ri.trusted())
	}
	seen = nil
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "192.168.0.1:3"
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if seen[0].Address != "198.51.100.7" {
		t.Errorf("address %q behind a proxy of auth.yaml", seen[0].Address)
	}
	ri.setConfigProxies(nil)
	if !slices.Equal(ri.trusted(), mustProxies(t, "10.0.0.0/8")) {
		t.Errorf("trusted after the configuration's proxies went %v", ri.trusted())
	}
}

func TestRequestInfoAbsent(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "[2001:db8::7]:5555"
	if RequestInfoFrom(r.Context()) != nil {
		t.Fatal("request info without the middleware")
	}
	if got := RequestOrigin(r); got != (token.Origin{Address: "2001:db8::7"}) {
		t.Errorf("RequestOrigin without the middleware: %+v", got)
	}
	var info RequestInfo
	if info.Principal() != nil || info.PrincipalName() != "" {
		t.Error("a fresh request info has a principal")
	}
}

func TestParseTrustedProxies(t *testing.T) {
	got, err := ParseTrustedProxies([]string{"10.0.0.0/8", " 10.1.2.3 ", "", "2001:db8::/32", "::1", "10.9.9.9/16", "::ffff:172.16.0.0/108"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.0/8", "10.1.2.3/32", "2001:db8::/32", "::1/128", "10.9.0.0/16", "172.16.0.0/12"}
	var gotS []string
	for _, p := range got {
		gotS = append(gotS, p.String())
	}
	if !slices.Equal(gotS, want) {
		t.Errorf("got %q, want %q", gotS, want)
	}
	for _, bad := range []string{"ten", "10.0.0.0/33", "::ffff:0.0.0.0/64", "fe80::1%eth0", "10.0.0.0/8/8"} {
		if _, err := ParseTrustedProxies([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func FuzzForwardedFor(f *testing.F) {
	for _, s := range []struct{ remote, xff string }{
		{"10.0.0.1:1", "203.0.113.9"},
		{"10.0.0.1:1", "198.51.100.1, 203.0.113.9, 10.0.0.5"},
		{"10.0.0.1:1", "garbage, 10.0.0.5"},
		{"10.0.0.1:1", "[2001:db8::9]:4711, ::ffff:10.0.0.2"},
		{"203.0.113.5:1", "10.0.0.1"},
		{"[::ffff:10.0.0.1]:1", ",,,"},
		{"pipe", "1.2.3.4"},
		{"10.0.0.1:1", strings.Repeat("10.0.0.2,", 50)},
	} {
		f.Add(s.remote, s.xff)
	}
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8:aaaa::/48")}
	f.Fuzz(func(t *testing.T, remote, xff string) {
		headers := strings.Split(xff, "\n")
		got, peer := sourceAddress(remote, headers, trusted)
		p, ok := token.ParsePeer(remote)
		if !ok {
			if got != remote || peer != remote {
				t.Fatalf("peer %q is no address, got %q %q", remote, got, peer)
			}
			return
		}
		if peer != p.String() {
			t.Fatalf("peer %q, want %q", peer, p)
		}
		if !isTrusted(p, trusted) {
			if got != peer {
				t.Fatalf("an untrusted peer's header was read: %q", got)
			}
			return
		}
		a, err := netip.ParseAddr(got)
		if err != nil {
			t.Fatalf("source %q is no address", got)
		}
		if got == peer {
			return
		}
		// The source is one of the entries, in canonical form.
		found := false
		for _, h := range headers {
			for _, e := range strings.Split(h, ",") {
				if b, ok := parseForwarded(e); ok && b == a {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("source %q is in no entry of %q", got, xff)
		}
	})
}
