// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

func newTestThrottle(t *testing.T, limit int) (*Throttle, *fakeClock, *audit.MemoryRecorder, *logLines) {
	t.Helper()
	clock, rec, logs := newClock(), &audit.MemoryRecorder{}, &logLines{}
	return NewThrottle(ThrottleOptions{Limit: limit, Now: clock.Now, Recorder: rec, Log: logs.logger()}), clock, rec, logs
}

func TestThrottleCheckCountsNothing(t *testing.T) {
	ctx := context.Background()
	th, _, _, _ := newTestThrottle(t, 3)
	o := Origin{Address: "192.0.2.1"}
	for range 100 {
		if err := th.Check(ctx, o); err != nil {
			t.Fatalf("Check refused an address without failures: %v", err)
		}
	}
	for i := range 3 {
		if err := th.Fail(ctx, o); err != nil {
			t.Fatalf("failure %d refused: %v", i+1, err)
		}
	}
	// The limit is reached: a password attempt is refused before it is
	// checked, and counts nothing.
	ae := asAuthError(t, th.Check(ctx, o))
	if ae.Status != http.StatusTooManyRequests || ae.Code != authz.CodeTooManyFailures || ae.RetryAfter != config.FailureWindow {
		t.Errorf("Check at the limit: %+v, want 429 with Retry-After of the window", ae)
	}
	if !strings.Contains(ae.Message, "try again in 600 seconds") {
		t.Errorf("message %q", ae.Message)
	}
	if err := th.Check(ctx, Origin{Address: "192.0.2.2"}); err != nil {
		t.Errorf("another address: %v", err)
	}
}

func TestThrottleFail(t *testing.T) {
	ctx := context.Background()
	th, clock, rec, logs := newTestThrottle(t, 0)
	if th.Limit() != config.DefaultFailuresPerAddress {
		t.Fatalf("default limit %d", th.Limit())
	}
	o := Origin{Address: "203.0.113.7", RequestID: "r-1"}
	before := counterValue(t, throttled, ThrottleAddress)
	for i := range 30 {
		if err := th.Fail(ctx, o); err != nil {
			t.Fatalf("failure %d: %v", i+1, err)
		}
		clock.Add(10 * time.Second)
	}
	for range 5 {
		ae := asAuthError(t, th.Fail(ctx, o))
		if ae.Status != http.StatusTooManyRequests {
			t.Fatalf("past the limit: %+v", ae)
		}
	}
	if err := th.Check(ctx, o); err == nil {
		t.Error("Check passed a throttled address")
	}
	if got := counterValue(t, throttled, ThrottleAddress) - before; got != 6 {
		t.Errorf("meshi_auth_throttled_total{address} grew by %v, want 6", got)
	}

	// The first refusal is recorded at once, the others counted.
	events := rec.Named(audit.Throttled)
	if len(events) != 1 || events[0].Source.Address != o.Address || events[0].RequestID != "r-1" || events[0].Details["kind"] != ThrottleAddress || events[0].Details["retryAfter"] == "" {
		t.Fatalf("auth.throttled %+v, want one", events)
	}
	if len(logs.containing("too many failed authentications from an address")) != 1 {
		t.Errorf("lines %q, want one for the first refusal", logs.all())
	}
	clock.Add(config.FailureWindow)
	th.refusals.Flush(ctx)
	events = rec.Named(audit.Throttled)
	if len(events) != 2 || events[1].Details["count"] != "5" {
		t.Errorf("auth.throttled after the window %+v, want a second with count 5", events)
	}
	if got := logs.containing("more requests refused by the throttle"); len(got) != 1 || !strings.Contains(got[0], `"count"="5"`) {
		t.Errorf("aggregated lines %q", got)
	}
}

func TestThrottleSetLimit(t *testing.T) {
	ctx := context.Background()
	th, _, _, _ := newTestThrottle(t, 30)
	o := Origin{Address: "192.0.2.1"}
	for range 10 {
		_ = th.Fail(ctx, o)
	}
	th.SetLimit(30) // unchanged: the counts stay
	th.SetLimit(5)  // changed: they start afresh
	if th.Limit() != 5 {
		t.Fatalf("limit %d", th.Limit())
	}
	for i := range 5 {
		if err := th.Fail(ctx, o); err != nil {
			t.Fatalf("failure %d after the change: %v", i+1, err)
		}
	}
	if err := th.Fail(ctx, o); err == nil {
		t.Error("the sixth failure passed a limit of 5")
	}
	th.SetLimit(0)
	if th.Limit() != config.DefaultFailuresPerAddress {
		t.Errorf("SetLimit(0) gave %d", th.Limit())
	}
	if err := th.Fail(ctx, o); err != nil {
		t.Errorf("after SetLimit(0): %v", err)
	}
}

func TestThrottleUnchangedLimitKeepsCounts(t *testing.T) {
	ctx := context.Background()
	th, _, _, _ := newTestThrottle(t, 2)
	o := Origin{Address: "192.0.2.1"}
	_ = th.Fail(ctx, o)
	_ = th.Fail(ctx, o)
	th.SetLimit(2)
	if err := th.Fail(ctx, o); err == nil {
		t.Error("SetLimit with the same limit reset the counts")
	}
}

func TestCountThrottled(t *testing.T) {
	before := counterValue(t, throttled, ThrottleUser)
	CountThrottled(ThrottleUser)
	if got := counterValue(t, throttled, ThrottleUser) - before; got != 1 {
		t.Errorf("meshi_auth_throttled_total{user} grew by %v", got)
	}
}

func TestThrottleRunnable(t *testing.T) {
	th, _, _, _ := newTestThrottle(t, 1)
	if th.NeedLeaderElection() {
		t.Error("NeedLeaderElection is true")
	}
	ctx, cancel := context.WithCancel(context.Background())
	_ = th.Fail(ctx, Origin{Address: "192.0.2.1"})
	_ = th.Fail(ctx, Origin{Address: "192.0.2.1"})
	_ = th.Fail(ctx, Origin{Address: "192.0.2.1"})
	done := make(chan error, 1)
	go func() { done <- th.Start(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after its context ended")
	}
}

func TestTooManyFailures(t *testing.T) {
	ae := TooManyFailures(1500 * time.Millisecond)
	if ae.Status != http.StatusTooManyRequests || ae.Code != authz.CodeTooManyFailures || ae.RetryAfter != 1500*time.Millisecond || !strings.Contains(ae.Message, "2 seconds") {
		t.Errorf("TooManyFailures: %+v", ae)
	}
}

func TestThrottleKey(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.1":                  "192.0.2.1",
		"::ffff:192.0.2.1":           "192.0.2.1",
		"2001:db8:1:2::1":            "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:ffff:0:1": "2001:db8:1:2::/64",
		"fe80::1%eth0":               "fe80::/64",
		"::1":                        "::/64",
		// The well-known NAT64 prefix (RFC 6052) embeds an IPv4 client.
		"64:ff9b::192.0.2.1":      "192.0.2.1",
		"64:ff9b::c000:202":       "192.0.2.2",
		"64:ff9b::192.0.2.1%eth0": "192.0.2.1",
		// Outside the /96, and the local-use prefix (RFC 8215): by /64.
		"64:ff9b::1:c000:201":  "64:ff9b::/64",
		"64:ff9b:1::192.0.2.1": "64:ff9b:1::/64",
		"not an address":       "not an address",
		"":                     "",
	} {
		if got := ThrottleKey(in); got != want {
			t.Errorf("ThrottleKey(%q) = %q, want %q", in, got, want)
		}
	}
}

// An IPv6 client usually holds a whole /64: its addresses share one
// count. IPv4 addresses count one by one.
func TestThrottleGroupsIPv6By64(t *testing.T) {
	ctx := context.Background()
	th, _, rec, _ := newTestThrottle(t, 3)
	for i, a := range []string{"2001:db8:1:2::1", "2001:db8:1:2::2", "2001:db8:1:2:abcd::3"} {
		if err := th.Fail(ctx, Origin{Address: a}); err != nil {
			t.Fatalf("failure %d: %v", i+1, err)
		}
	}
	ae := asAuthError(t, th.Check(ctx, Origin{Address: "2001:db8:1:2:ffff::9"}))
	if ae.Status != http.StatusTooManyRequests {
		t.Errorf("another address of the /64: %+v, want 429", ae)
	}
	if err := th.Check(ctx, Origin{Address: "2001:db8:1:3::1"}); err != nil {
		t.Errorf("an address of the next /64: %v", err)
	}
	// The event names the address that was refused, not the prefix.
	if ev := rec.Named(audit.Throttled); len(ev) != 1 || ev[0].Source.Address != "2001:db8:1:2:ffff::9" {
		t.Errorf("auth.throttled %+v, want one with the refused address", ev)
	}
	// A refusal of another address of the /64 is counted, not recorded.
	if th.Check(ctx, Origin{Address: "2001:db8:1:2::77"}) == nil {
		t.Error("a third address of the /64 passed")
	}
	if ev := rec.Named(audit.Throttled); len(ev) != 1 {
		t.Errorf("auth.throttled %d events, want one per /64 and window", len(ev))
	}

	for i, a := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"} {
		if err := th.Fail(ctx, Origin{Address: a}); err != nil {
			t.Fatalf("IPv4 failure %d: %v", i+1, err)
		}
	}
	if err := th.Check(ctx, Origin{Address: "192.0.2.4"}); err != nil {
		t.Errorf("IPv4 addresses share a count: %v", err)
	}
}

// Behind a NAT64 gateway, IPv4 clients come in 64:ff9b::/96: each counts
// as its IPv4 address, not with the gateway's /64.
func TestThrottleKeysNAT64ByIPv4(t *testing.T) {
	ctx := context.Background()
	th, _, rec, _ := newTestThrottle(t, 3)
	for i := range 3 {
		if err := th.Fail(ctx, Origin{Address: "64:ff9b::192.0.2.1"}); err != nil {
			t.Fatalf("failure %d: %v", i+1, err)
		}
	}
	if err := th.Check(ctx, Origin{Address: "64:ff9b::192.0.2.2"}); err != nil {
		t.Errorf("another IPv4 client of the gateway: %v", err)
	}
	if th.Check(ctx, Origin{Address: "64:ff9b::192.0.2.1"}) == nil {
		t.Error("the throttled client passed")
	}
	// The event names the full address that was refused.
	if ev := rec.Named(audit.Throttled); len(ev) != 1 || ev[0].Source.Address != "64:ff9b::192.0.2.1" {
		t.Errorf("auth.throttled %+v, want one with the refused address", ev)
	}
	// The embedded client shares its count with itself over IPv4.
	if th.Check(ctx, Origin{Address: "192.0.2.1"}) == nil {
		t.Error("the throttled client passed over IPv4")
	}
}
