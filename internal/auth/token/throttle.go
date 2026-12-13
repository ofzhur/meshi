// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
)

// Kinds of meshi_auth_throttled_total.
const (
	// ThrottleAddress is the throttle of failed authentications per
	// source address (Throttle).
	ThrottleAddress = "address"
	// ThrottleUser is the throttle of password attempts per user name.
	ThrottleUser = "user"
	// ThrottleProviderStart is the throttle of provider sign-in starts
	// per source address.
	ThrottleProviderStart = "provider_start"
)

var throttled = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "meshi_auth_throttled_total",
	Help: "Requests refused by a throttle with 429 too_many_failures, per kind (address, user, provider_start).",
}, []string{"kind"})

// CountThrottled counts a request a throttle of kind refused, in
// meshi_auth_throttled_total. Throttle counts its own refusals; the
// throttles per user name and of provider sign-in starts call this.
func CountThrottled(kind string) { throttled.WithLabelValues(kind).Inc() }

// Origin is where a request came from, as the throttle, the failure logs
// and audit events record it.
type Origin struct {
	// Address is the source address: the peer, or the right-most address
	// in X-Forwarded-For that is not a trusted proxy (the API server's
	// requestInfo finds it).
	Address string
	// RequestID is the request's ID, which log lines, audit events and
	// error pages carry.
	RequestID string
}

// Source is the origin as an audit event's source.
func (o Origin) Source() audit.Source { return audit.NewSource(o.Address) }

// PeerOrigin is where r came from as the connection shows it: the peer's
// address without the port, and no request ID. It serves where no better
// function is given; meshi's API server gives the origin its requestInfo
// found (apiserver.RequestOrigin).
func PeerOrigin(r *http.Request) Origin {
	return Origin{Address: PeerAddress(r.RemoteAddr)}
}

// PeerAddress is the address of a request's RemoteAddr without the port,
// in canonical form ("::ffff:192.0.2.1" is "192.0.2.1"); RemoteAddr as it
// is when it is no address.
func PeerAddress(remoteAddr string) string {
	if a, ok := ParsePeer(remoteAddr); ok {
		return a.String()
	}
	return remoteAddr
}

// ParsePeer reads the address of a RemoteAddr ("192.0.2.1:1234",
// "[2001:db8::1]:1234", or an address alone), unmapped and without a
// zone.
func ParsePeer(remoteAddr string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Unmap().WithZone(""), true
	}
	return netip.Addr{}, false
}

// nat64 is the well-known NAT64 prefix (RFC 6052): its addresses embed an
// IPv4 client in their last 32 bits.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// ThrottleKey is what the throttles per address count an address under:
// an IPv4 address alone, an IPv6 address by its /64 ("2001:db8:1:2::/64"),
// since one IPv6 client usually holds a whole /64. An address in the
// well-known NAT64 prefix 64:ff9b::/96 counts as the IPv4 address it
// embeds; other NAT64 prefixes, such as 64:ff9b:1::/48, by /64. Anything
// that is no address is its own key.
func ThrottleKey(address string) string {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	a = a.Unmap().WithZone("")
	if nat64.Contains(a) {
		b := a.As16()
		a = netip.AddrFrom4([4]byte(b[12:]))
	}
	if a.Is4() {
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return a.String()
	}
	return p.String()
}

// ThrottleOptions configure a Throttle.
type ThrottleOptions struct {
	// Limit is the most failed authentications of one address in Window;
	// config.DefaultFailuresPerAddress (30) when not positive.
	Limit int
	// Window is config.FailureWindow (10 minutes) when not positive.
	Window time.Duration
	// MaxKeys bounds the addresses kept; ratelimit.DefaultMaxKeys when
	// not positive.
	MaxKeys int
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Recorder receives auth.throttled, the first refusal per address and
	// window, and one more with the count of the others; nil records
	// nothing.
	Recorder audit.Recorder
	// Log receives a line for each of those events.
	Log logr.Logger
}

// Throttle counts failed authentications per source address, in memory,
// per replica: bearer tokens, session cookies, passwords and codes. An
// IPv6 address counts with its /64, one in 64:ff9b::/96 as its IPv4
// address (ThrottleKey). Past
// Limit failures in Window, the address gets 429 too_many_failures with
// Retry-After until it has not failed for long enough. Requests with
// valid credentials are not throttled: the throttle slows guessing and
// limits log noise; it does not lock out people who hold a working
// credential. It is safe for concurrent use.
type Throttle struct {
	opts     ThrottleOptions
	limit    atomic.Int64
	failures atomic.Pointer[ratelimit.Window]
	refusals *audit.Aggregator
}

// NewThrottle makes a throttle.
func NewThrottle(opts ThrottleOptions) *Throttle {
	if opts.Limit <= 0 {
		opts.Limit = config.DefaultFailuresPerAddress
	}
	if opts.Window <= 0 {
		opts.Window = config.FailureWindow
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Recorder == nil {
		opts.Recorder = audit.NopRecorder{}
	}
	if opts.Log.GetSink() == nil {
		opts.Log = logr.Discard()
	}
	t := &Throttle{opts: opts}
	t.limit.Store(int64(opts.Limit))
	t.failures.Store(ratelimit.NewWindow(opts.Limit, opts.Window, opts.MaxKeys, opts.Now))
	log, rec := opts.Log, opts.Recorder
	t.refusals = audit.NewAggregator(audit.RecorderFunc(func(ctx context.Context, e audit.Event) {
		if n := e.Details["count"]; n != "" {
			log.Info("more requests refused by the throttle of failed authentications", "address", aggregateAddress(e), "count", n, "window", e.Details["window"])
		} else {
			log.Info("too many failed authentications from an address; it is refused for a while", "address", e.Source.Address, "requestID", e.RequestID, "retryAfter", e.Details["retryAfter"])
		}
		rec.Record(ctx, e)
	}), audit.AggregatorOptions{Limit: 1, Window: opts.Window, MaxKeys: opts.MaxKeys, Now: opts.Now})
	return t
}

// SetLimit changes the limit (auth.yaml's throttle.failuresPerAddress;
// config.DefaultFailuresPerAddress when not positive). A changed limit
// starts the counts afresh.
func (t *Throttle) SetLimit(limit int) {
	if limit <= 0 {
		limit = config.DefaultFailuresPerAddress
	}
	if int64(limit) == t.limit.Swap(int64(limit)) {
		return
	}
	t.failures.Store(ratelimit.NewWindow(limit, t.opts.Window, t.opts.MaxKeys, t.opts.Now))
}

// Limit is the most failed authentications of one address in a window.
func (t *Throttle) Limit() int { return int(t.limit.Load()) }

// Check says whether o's address may try to authenticate: nil, or a 429
// too_many_failures *authz.AuthError with RetryAfter. It counts nothing.
// Password and code attempts call it first, and are refused without being
// checked.
func (t *Throttle) Check(ctx context.Context, o Origin) error {
	res := t.failures.Load().Check(ThrottleKey(o.Address))
	if res.Allowed {
		return nil
	}
	return t.refuse(ctx, o, res.RetryAfter)
}

// Fail counts a failed authentication of o's address: nil while the
// address is within its limit (the caller answers its 401), else the 429
// to answer instead. A refused request counts too, so an address that
// goes on failing stays refused.
func (t *Throttle) Fail(ctx context.Context, o Origin) error {
	res := t.failures.Load().Add(ThrottleKey(o.Address))
	if res.Allowed {
		return nil
	}
	return t.refuse(ctx, o, res.RetryAfter)
}

func (t *Throttle) refuse(ctx context.Context, o Origin, retryAfter time.Duration) error {
	CountThrottled(ThrottleAddress)
	t.refusals.Record(ctx, ThrottleKey(o.Address), audit.Event{
		Event:     audit.Throttled,
		Outcome:   audit.Failure,
		Actor:     audit.ActorOf(nil),
		Source:    o.Source(),
		RequestID: o.RequestID,
		Reason:    authz.CodeTooManyFailures,
		Details:   map[string]string{"kind": ThrottleAddress, "retryAfter": fmt.Sprintf("%ds", ratelimit.RetryAfterSeconds(retryAfter))},
	})
	return TooManyFailures(retryAfter)
}

// TooManyFailures is the 429 of a throttled request, with Retry-After.
func TooManyFailures(retryAfter time.Duration) *authz.AuthError {
	return &authz.AuthError{
		Status:     http.StatusTooManyRequests,
		Code:       authz.CodeTooManyFailures,
		Message:    fmt.Sprintf("too many failed authentications from this address; try again in %d seconds", ratelimit.RetryAfterSeconds(retryAfter)),
		RetryAfter: retryAfter,
	}
}

// Start records the counts of refusals past the first of each address
// and window, every window until ctx ends. It is a manager runnable on
// every replica.
func (t *Throttle) Start(ctx context.Context) error { return t.refusals.Start(ctx) }

// NeedLeaderElection is false: every replica throttles its own requests.
func (t *Throttle) NeedLeaderElection() bool { return false }

// aggregateAddress is the address of an aggregated event; "many" when it
// counts the addresses past the aggregator's cap.
func aggregateAddress(e audit.Event) string {
	if s := e.Details["sources"]; s != "" {
		return s
	}
	return e.Source.Address
}
