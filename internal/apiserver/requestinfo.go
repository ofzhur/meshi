// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"

	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
)

// maxForwardedHops is how many entries of X-Forwarded-For, from the right,
// are read at most.
const maxForwardedHops = 32

// RequestInfo is what meshi knows of a request before it authenticates
// it: an ID, where it came from, and, once authenticate found out, who
// sent it. requestInfo puts it in the request's context, outside the
// request log, so that the log line names the principal.
type RequestInfo struct {
	// ID identifies the request in log lines, audit events and the
	// sign-in page's error reference: 16 hex digits.
	ID string
	// Address is the source address: the peer, or, when the peer is a
	// trusted proxy, the right-most address in X-Forwarded-For that is not
	// one. In canonical form, without a port.
	Address string
	// Peer is the connection's address, without the port.
	Peer string

	principal atomic.Pointer[authz.Principal]
}

// SetPrincipal records who sent the request; authenticate calls it.
func (i *RequestInfo) SetPrincipal(p *authz.Principal) { i.principal.Store(p) }

// Principal is who sent the request: nil before authenticate ran, and
// for requests without credentials.
func (i *RequestInfo) Principal() *authz.Principal { return i.principal.Load() }

// PrincipalName is the principal's name for the request log ("user:alice",
// "token:admin"); "" while there is none.
func (i *RequestInfo) PrincipalName() string {
	if p := i.Principal(); p != nil {
		return p.Name
	}
	return ""
}

// Origin is where the request came from, for the throttle, the failure
// logs and audit events.
func (i *RequestInfo) Origin() token.Origin {
	return token.Origin{Address: i.Address, RequestID: i.ID}
}

type requestInfoKey struct{}

// RequestInfoFrom returns the request info of a request's context; nil
// when requestInfo did not see the request.
func RequestInfoFrom(ctx context.Context) *RequestInfo {
	i, _ := ctx.Value(requestInfoKey{}).(*RequestInfo)
	return i
}

// WithRequestInfo returns a context that carries i.
func WithRequestInfo(ctx context.Context, i *RequestInfo) context.Context {
	return context.WithValue(ctx, requestInfoKey{}, i)
}

// RequestOrigin is where r came from: what requestInfo found, or the
// peer's address for a request it did not see (token.PeerOrigin). It is
// the Origin function of the authenticators and the sign-in endpoints.
func RequestOrigin(r *http.Request) token.Origin {
	if i := RequestInfoFrom(r.Context()); i != nil {
		return i.Origin()
	}
	return token.PeerOrigin(r)
}

// newRequestID makes a request ID: 16 hex digits. It need not be secret,
// only distinct.
func newRequestID() string { return fmt.Sprintf("%016x", rand.Uint64()) }

// requestInfo is the middleware that gives every request its RequestInfo.
// The trusted proxies are those of --trusted-proxies and those of
// auth.yaml, which may change while meshi runs.
type requestInfo struct {
	flag   []netip.Prefix
	config atomic.Pointer[[]netip.Prefix]
}

// newRequestInfo makes the middleware with the proxies of
// --trusted-proxies.
func newRequestInfo(trusted []netip.Prefix) *requestInfo {
	ri := &requestInfo{flag: trusted}
	ri.config.Store(&[]netip.Prefix{})
	return ri
}

// setConfigProxies sets the proxies auth.yaml lists (trustedProxies);
// they count together with --trusted-proxies.
func (ri *requestInfo) setConfigProxies(prefixes []netip.Prefix) {
	p := append([]netip.Prefix(nil), prefixes...)
	ri.config.Store(&p)
}

// trusted returns the trusted proxies now.
func (ri *requestInfo) trusted() []netip.Prefix {
	config := *ri.config.Load()
	if len(config) == 0 {
		return ri.flag
	}
	return append(append(make([]netip.Prefix, 0, len(ri.flag)+len(config)), ri.flag...), config...)
}

// wrap gives each request its RequestInfo.
func (ri *requestInfo) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := &RequestInfo{ID: newRequestID()}
		info.Address, info.Peer = sourceAddress(r.RemoteAddr, r.Header.Values("X-Forwarded-For"), ri.trusted())
		next.ServeHTTP(w, r.WithContext(WithRequestInfo(r.Context(), info)))
	})
}

// sourceAddress finds a request's source address. When the peer is not a
// trusted proxy, it is the peer, and X-Forwarded-For is not read (anyone
// can send it). Otherwise the entries of X-Forwarded-For are read from the
// right, where each proxy appends the address it received the request
// from: the first address that is not a trusted proxy is the source. An
// entry that is no address stops the walk at the last address read, a
// trusted proxy; when every entry is a trusted proxy, the source is the
// left-most. peer is the connection's address without the port (as it is,
// when it is no address).
func sourceAddress(remoteAddr string, forwardedFor []string, trusted []netip.Prefix) (address, peer string) {
	p, ok := token.ParsePeer(remoteAddr)
	if !ok {
		return remoteAddr, remoteAddr
	}
	peer = p.String()
	if !isTrusted(p, trusted) {
		return peer, peer
	}
	addr := p
	hops := 0
	for i := len(forwardedFor) - 1; i >= 0 && hops < maxForwardedHops; i-- {
		entries := strings.Split(forwardedFor[i], ",")
		for j := len(entries) - 1; j >= 0 && hops < maxForwardedHops; j-- {
			hops++
			a, ok := parseForwarded(entries[j])
			if !ok {
				return addr.String(), peer
			}
			addr = a
			if !isTrusted(a, trusted) {
				return addr.String(), peer
			}
		}
	}
	return addr.String(), peer
}

// parseForwarded reads one entry of X-Forwarded-For: an address, with a
// port or not, IPv6 in brackets or not.
func parseForwarded(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap().WithZone(""), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	if len(s) > 2 && s[0] == '[' && s[len(s)-1] == ']' {
		if a, err := netip.ParseAddr(s[1 : len(s)-1]); err == nil {
			return a.Unmap().WithZone(""), true
		}
	}
	return netip.Addr{}, false
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ParseTrustedProxies reads the CIDRs of --trusted-proxies or auth.yaml's
// trustedProxies: "10.0.0.0/8", or an address alone for that address. An
// IPv4 range written as IPv6 ("::ffff:10.0.0.0/104") is taken as IPv4,
// since source addresses are compared unmapped.
func ParseTrustedProxies(cidrs []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, c := range cidrs {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		p, err := netip.ParsePrefix(c)
		if err != nil {
			a, aerr := netip.ParseAddr(c)
			if aerr != nil || a.Zone() != "" {
				return nil, fmt.Errorf("trusted proxy %q is not a CIDR (10.0.0.0/8) or an IP address", c)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p.Addr().Is4In6() {
			if p.Bits() < 96 {
				return nil, fmt.Errorf("trusted proxy %q mixes IPv4 and IPv6; give the IPv4 range", c)
			}
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}
