// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/provider"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

func TestRepeatable(t *testing.T) {
	// The list is written out here, not taken from repeatableActions: an
	// action added later is not repeatable unless someone decides it is
	// safe to run twice and puts it on both lists.
	for _, action := range v1alpha1.Actions {
		want := slices.Contains([]string{"refresh", "inspect", "acquire", "accept", "power-on", "power-off", "power-off-hard", "set-rdns", "hold", "release"}, action)
		if got := repeatable(action); got != want {
			t.Errorf("repeatable(%s) = %v, want %v", action, got, want)
		}
	}
	// an action meshi does not know (a later one, read by an older meshi)
	// is never run twice
	for _, action := range []string{"install", "rescue", "", "Refresh"} {
		if repeatable(action) {
			t.Errorf("repeatable(%q) = true", action)
		}
	}
}

func TestPTRSet(t *testing.T) {
	set := ptrSet{
		{IP: "192.0.2.11", Name: "w1.example.com"},
		{IP: "::ffff:192.0.2.12", Name: ""},
		{IP: "2001:DB8::1", Name: "v6.example.com."},
		{IP: "", Name: "nowhere.example.com"},
		{IP: "192.0.2.13", Name: strings.Repeat("a", 256)},
	}
	want := []v1alpha1.PTRRecord{
		{Address: "192.0.2.11", Name: "w1.example.com"},
		{Address: "192.0.2.12"},
		{Address: "2001:db8::1", Name: "v6.example.com."},
	}
	if got := set.records(); !slices.Equal(got, want) {
		t.Errorf("records %+v, want %+v", got, want)
	}
	if got := (ptrSet{}).records(); got != nil {
		t.Errorf("records of none %+v, want nil", got)
	}
	if got := set.summary(); got != "4 names" {
		t.Errorf("summary %q", got)
	}
	if got := (ptrSet{{IP: "192.0.2.11"}}).summary(); got != "no names" {
		t.Errorf("summary %q", got)
	}
	if !sameName("W1.example.com.", "w1.example.com") || sameName("w1.example.com", "w2.example.com") {
		t.Error("sameName")
	}
}

func TestCloudDefaultPTR(t *testing.T) {
	v4 := netip.MustParseAddr("198.51.100.11")
	for name, want := range map[string]bool{
		"static.11.100.51.198.clients.your-server.de":  true,
		"Static.11.100.51.198.Clients.Your-Server.de.": true,
		"static.12.100.51.198.clients.your-server.de":  false,
		"static.198.51.100.11.clients.your-server.de":  false,
		"static.11.100.51.198.clients.example.com":     false,
		"web-1.example.com":                            false,
		"":                                             false,
	} {
		if got := cloudDefaultPTR(v4, name); got != want {
			t.Errorf("cloudDefaultPTR(%s, %q) = %v, want %v", v4, name, got, want)
		}
	}
	if !cloudDefaultPTR(netip.MustParseAddr("::ffff:198.51.100.11"), "static.11.100.51.198.clients.your-server.de") {
		t.Error("a mapped IPv4 address")
	}
	if cloudDefaultPTR(netip.MustParseAddr("2001:db8::1"), "static.11.100.51.198.clients.your-server.de") {
		t.Error("an IPv6 address has no default name")
	}
}

// ptrOf is the name status.reverseDNS records for an address.
func ptrOf(h *v1alpha1.MeshiHost, addr string) (string, bool) {
	for _, e := range h.Status.ReverseDNS {
		if e.Address == addr {
			return e.Name, true
		}
	}
	return "", false
}

func operationsInHistory(h *v1alpha1.MeshiHost, action string) []string {
	var out []string
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryOperation && e.Action == action {
			out = append(out, e.State+" "+e.By)
		}
	}
	return out
}

func TestRobotReverseDNS(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := s.robotAccount(t, ns, "robot-main", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	name := robotHost(fakehetzner.RobotWorker1)
	const v4, v6 = "192.0.2.11", "2001:db8:10:1::1"

	// the refresh read the entries
	h, _ := s.getHost(ns, name)
	if got, ok := ptrOf(h, v4); !ok || got != "fsn-worker-01.example.net" {
		t.Errorf("reverse DNS after the refresh %+v", h.Status.ReverseDNS)
	}
	if h.Status.Addresses.IPv4 != v4 {
		t.Fatalf("addresses %+v", h.Status.Addresses)
	}
	req := s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "reverse DNS: 1 name") {
		t.Errorf("refresh: %+v", op)
	}

	// set the IPv4's entry, with a trailing dot and upper case
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "W1.Example.com."})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "set the reverse DNS of 192.0.2.11 to W1.Example.com" {
		t.Errorf("set-rdns: %+v", op)
	}
	if got, ok := robot.PTR(v4); !ok || got != "W1.Example.com" {
		t.Errorf("the fake's entry %q %v", got, ok)
	}
	if got, _ := ptrOf(h, v4); got != "W1.Example.com" {
		t.Errorf("reverse DNS %+v", h.Status.ReverseDNS)
	}
	s.waitEvent(t, ns, name, EventOperationSucceeded)
	if got := operationsInHistory(h, v1alpha1.ActionSetRDNS); !slices.Equal(got, []string{"Succeeded admin"}) {
		t.Errorf("set-rdns in the history %q", got)
	}

	// an address of the IPv6 prefix that has no entry yet, then remove it
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v6, "name": "w1-v6.example.com"})
	h = s.waitOperation(t, ns, name, req)
	if got, _ := ptrOf(h, v6); h.Status.LastOperation.State != v1alpha1.OperationSucceeded || got != "w1-v6.example.com" {
		t.Errorf("set-rdns IPv6: %+v, reverse DNS %+v", h.Status.LastOperation, h.Status.ReverseDNS)
	}
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v6, "name": ""})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "removed the reverse DNS entry of 2001:db8:10:1::1" {
		t.Errorf("removal: %+v", op)
	}
	if _, ok := ptrOf(h, v6); ok {
		t.Errorf("reverse DNS after the removal %+v", h.Status.ReverseDNS)
	}
	if _, ok := robot.PTR(v6); ok {
		t.Error("the fake still has the entry")
	}
	if got, _ := ptrOf(h, v4); got != "W1.Example.com" || h.Status.Addresses.IPv4 != v4 {
		t.Errorf("the IPv4 entry or address changed: %+v, %+v", h.Status.ReverseDNS, h.Status.Addresses)
	}
	// a sync rewrites the addresses, not the entries
	s.syncAndWait(t, ns, "robot-main")
	if h, _ = s.getHost(ns, name); len(h.Status.ReverseDNS) == 0 {
		t.Errorf("the sync dropped the reverse DNS")
	}

	// an address of another server, asked for past the API
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": "192.0.2.12", "name": "evil.example.com"})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "192.0.2.12 is not one of the host's public addresses") {
		t.Errorf("foreign address: %+v", op)
	}
	if got, _ := robot.PTR("192.0.2.12"); got != "fsn-worker-02.example.net" {
		t.Errorf("the other server's entry is %q", got)
	}

	// parameters the action does not take: the request is refused
	s.annotateOperation(t, ns, name, `{"id":"bad-params","action":"set-rdns","requestedBy":"admin","requestedAt":"2026-03-14T09:26:53Z","params":{"ip":"192.0.2.11","name":"bad_name.example.com"}}`)
	s.waitHost(t, ns, name, "bad parameters refused", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.ID != "bad-params" || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "params.name") {
			return fmt.Errorf("last operation %+v", op)
		}
		if h.Annotations[v1alpha1.AnnotationOperation] != "" {
			return errors.New("the request is still there")
		}
		return nil
	})
	if got, _ := robot.PTR(v4); got != "W1.Example.com" {
		t.Errorf("a refused request changed the entry to %q", got)
	}

	// reading the entries fails: the set-rdns succeeds and says so, and a
	// refresh reads them at once when that works again, although ump's
	// provider keeps such a failure for a minute
	broken := fakehetzner.Failure{Method: http.MethodGet, Path: "/rdns", Status: http.StatusInternalServerError, Code: "INTERNAL_ERROR", Message: "rdns list broken"}
	robot.Fail(broken)
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "w1.example.com"})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "reading the entries again failed") || !strings.Contains(op.Message, "rdns list broken") {
		t.Errorf("set-rdns without the read: %+v", op)
	}
	if got, _ := robot.PTR(v4); got != "w1.example.com" {
		t.Errorf("the fake's entry %q", got)
	}
	robot.ClearFailures()
	req = s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	h = s.waitOperation(t, ns, name, req)
	if got, _ := ptrOf(h, v4); got != "w1.example.com" {
		t.Errorf("reverse DNS after the failure ended %+v", h.Status.ReverseDNS)
	}
	// it fails for the refresh too: the entries read before stay
	robot.Fail(broken)
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "w1b.example.com"})
	s.waitOperation(t, ns, name, req)
	req = s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "reading the reverse DNS failed, the entries read before stay") {
		t.Errorf("refresh without the entries: %+v", op)
	}
	if got, _ := ptrOf(h, v4); got != "w1.example.com" {
		t.Errorf("the entries read before were dropped: %+v", h.Status.ReverseDNS)
	}
	// a set-rdns drops the failure the provider keeps
	robot.ClearFailures()
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "w1c.example.com"})
	h = s.waitOperation(t, ns, name, req)
	if got, _ := ptrOf(h, v4); got != "w1c.example.com" {
		t.Errorf("reverse DNS after the failures %+v, operation %+v", h.Status.ReverseDNS, h.Status.LastOperation)
	}

	// a set-rdns that was Running when meshi stopped runs again
	started := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	req = v1alpha1.OperationRequest{ID: "interrupted-rdns", Action: v1alpha1.ActionSetRDNS, RequestedBy: "admin", RequestedAt: started.Time,
		Params: map[string]string{"ip": v4, "name": "again.example.com"}}
	h, _ = s.getHost(ns, name)
	h.Status.LastOperation = &v1alpha1.OperationStatus{ID: req.ID, Action: req.Action, State: v1alpha1.OperationRunning, RequestedBy: "admin", StartedAt: &started}
	if err := s.c.Status().Update(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	s.annotateOperation(t, ns, name, req.String())
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Errorf("interrupted set-rdns: %+v", op)
	}
	if got, _ := robot.PTR(v4); got != "again.example.com" {
		t.Errorf("the interrupted set-rdns did not run again: %q", got)
	}

	// a rate limit refuses the change: the request waits
	robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/rdns/*", Status: http.StatusForbidden, Code: "RATE_LIMIT_EXCEEDED", Message: "Rate limit exceeded"})
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "later.example.com"})
	s.waitHost(t, ns, name, "rate-limited set-rdns waits", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		switch {
		case op == nil || op.ID != req.ID || op.State != v1alpha1.OperationPending:
			return fmt.Errorf("last operation %+v", op)
		case !strings.Contains(op.Message, "setting the reverse DNS hit the provider's rate limit"):
			return fmt.Errorf("message %q", op.Message)
		case h.Annotations[v1alpha1.AnnotationOperation] == "":
			return errors.New("the waiting request was removed")
		}
		return nil
	})
	robot.ClearFailures()
}

func TestCloudReverseDNS(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	cloud := s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)
	name := cloudHost(fakehetzner.CloudWebFSN)
	const v4, v6 = "198.51.100.11", "2001:db8:c1:1::1"

	h, _ := s.getHost(ns, name)
	want := []v1alpha1.PTRRecord{{Address: v4, Name: "web-fsn-1.example.net"}, {Address: v6, Name: "web-fsn-1.example.net"}}
	if !slices.Equal(h.Status.ReverseDNS, want) {
		t.Errorf("reverse DNS after the refresh %+v, want %+v", h.Status.ReverseDNS, want)
	}

	// Hetzner Cloud changes the entry in an action that takes a moment:
	// the host controller waits for it
	cloud.SetActionDuration(time.Second)
	req := s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "www.example.com"})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "set the reverse DNS of 198.51.100.11 to www.example.com" {
		t.Errorf("set-rdns: %+v", op)
	}
	if srv, _ := cloud.Server(fakehetzner.CloudWebFSN); srv.PTRv4 != "www.example.com" {
		t.Errorf("the fake's entry %q", srv.PTRv4)
	}
	if got, _ := ptrOf(h, v4); got != "www.example.com" {
		t.Errorf("reverse DNS %+v", h.Status.ReverseDNS)
	}
	cloud.SetActionDuration(0)

	// removing the IPv4's entry gives it Hetzner's default name again
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": ""})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "the provider shows its default name static.") {
		t.Errorf("removal: %+v", op)
	}
	const defaultName = "static.11.100.51.198.clients.your-server.de"
	if got, _ := ptrOf(h, v4); got != defaultName {
		t.Errorf("reverse DNS after the removal %+v", h.Status.ReverseDNS)
	}
	// removing it again, when it has the default name: the default name
	// counts as arrived, so the host controller reads the entries once
	// instead of waiting for a change that never shows
	path := fmt.Sprintf("/servers/%d", fakehetzner.CloudWebFSN)
	before := cloud.Requests(path)
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": ""})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded ||
		op.Message != "removed the reverse DNS entry of 198.51.100.11; the provider shows its default name "+defaultName+" for it" {
		t.Errorf("removal of the default name: %+v", op)
	}
	if n := cloud.Requests(path) - before; n > 2 {
		t.Errorf("the removal of the default name read the server %d times, want 2 (the change and one read)", n)
	}
	// an IPv6 entry is gone once removed
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v6, "name": ""})
	h = s.waitOperation(t, ns, name, req)
	if _, ok := ptrOf(h, v6); ok || h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("IPv6 removal: %+v, reverse DNS %+v", h.Status.LastOperation, h.Status.ReverseDNS)
	}

	// an action that fails at the ISP after its answer: the change never
	// shows, and the message says so (the suite waits ptrSettle, short)
	cloud.FailNextAction(fakehetzner.CloudWebFSN, "dns_error", "the name does not resolve to the address")
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "mail.example.com"})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || !strings.Contains(op.Message, "the provider does not show it yet") {
		t.Errorf("failed action: %+v", op)
	}
	if got, _ := ptrOf(h, v4); !strings.HasPrefix(got, "static.") {
		t.Errorf("reverse DNS after the failed action %+v", h.Status.ReverseDNS)
	}

	// a change the ISP refuses fails the operation with its message
	cloud.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/servers/*/actions/change_dns_ptr", Status: http.StatusUnprocessableEntity, Code: "invalid_input", Message: "dns_ptr is not a valid hostname"})
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "mail.example.com"})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "dns_ptr is not a valid hostname") {
		t.Errorf("refused change: %+v", op)
	}
	cloud.ClearFailures()
	s.waitEvent(t, ns, name, EventOperationFailed)
}

// consoleSetsPTR changes an entry at the fake Hetzner Cloud directly, as
// the Cloud Console does, without meshi reading it.
func consoleSetsPTR(t *testing.T, cloud *fakehetzner.Cloud, id int64, ip, name string) {
	t.Helper()
	srv, ok := cloud.Server(id)
	if !ok {
		t.Fatalf("no server %d", id)
	}
	if netip.MustParseAddr(ip).Is4() {
		srv.PTRv4 = name
	} else {
		if srv.PTRv6 == nil {
			srv.PTRv6 = map[string]string{}
		}
		srv.PTRv6[ip] = name
	}
	cloud.AddServer(srv)
}

// recordPTRs replaces the entries status.reverseDNS records for a host,
// as if meshi had read them so.
func (s *testSuite) recordPTRs(t *testing.T, ns, name string, ptrs []v1alpha1.PTRRecord) {
	t.Helper()
	eventually(t, "record the entries", func() error {
		h, err := s.getHost(ns, name)
		if err != nil {
			return err
		}
		h.Status.ReverseDNS = ptrs
		return s.c.Status().Update(context.Background(), h)
	})
}

// TestCloudRemovalWaitsForTheAction: Hetzner Cloud removes an entry in an
// action that takes a moment, and shows the old name until it is done.
// The host controller waits for the removal whatever status.reverseDNS
// recorded for the address before: nothing, or a name the Console has
// changed since.
func TestCloudRemovalWaitsForTheAction(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	cloud := s.cloudAccount(t, ns, "cloud-main", nil, nil)
	s.waitSettled(t, ns, "cloud-main", 8)
	name := cloudHost(fakehetzner.CloudWebFSN)
	const v4, v6 = "198.51.100.11", "2001:db8:c1:1::25"
	const defaultName = "static.11.100.51.198.clients.your-server.de"

	// an IPv6 entry set in the Console after the last refresh: no record
	consoleSetsPTR(t, cloud, fakehetzner.CloudWebFSN, v6, "old.example.com")
	cloud.SetActionDuration(time.Second)
	req := s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v6, "name": ""})
	h := s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "removed the reverse DNS entry of 2001:db8:c1:1::25" {
		t.Errorf("IPv6 removal: %+v", op)
	}
	if got, ok := ptrOf(h, v6); ok {
		t.Errorf("status.reverseDNS keeps %s -> %q: %+v", v6, got, h.Status.ReverseDNS)
	}
	if srv, _ := cloud.Server(fakehetzner.CloudWebFSN); srv.PTRv6[v6] != "" {
		t.Errorf("the fake still has %q", srv.PTRv6[v6])
	}

	// a host whose entries were never read: the IPv4's custom name gives
	// way to Hetzner's default name, not at the first read
	s.recordPTRs(t, ns, name, nil)
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": ""})
	h = s.waitOperation(t, ns, name, req)
	want := "removed the reverse DNS entry of 198.51.100.11; the provider shows its default name " + defaultName + " for it"
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != want {
		t.Errorf("IPv4 removal without a record: %+v", op)
	}
	if got, _ := ptrOf(h, v4); got != defaultName {
		t.Errorf("reverse DNS after the removal %+v", h.Status.ReverseDNS)
	}

	// a stale record: meshi read a.example.com, the Console set
	// b.example.com since
	consoleSetsPTR(t, cloud, fakehetzner.CloudWebFSN, v4, "b.example.com")
	s.recordPTRs(t, ns, name, []v1alpha1.PTRRecord{{Address: v4, Name: "a.example.com"}})
	req = s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": ""})
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != want {
		t.Errorf("IPv4 removal with a stale record: %+v", op)
	}
	if got, _ := ptrOf(h, v4); got != defaultName {
		t.Errorf("reverse DNS after the removal %+v", h.Status.ReverseDNS)
	}
	cloud.SetActionDuration(0)
}

// TestCloudReadTokenCannotSetReverseDNS: a Hetzner Cloud token with Read
// permission lists and refreshes, and the ISP refuses the change.
func TestCloudReadTokenCannotSetReverseDNS(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	cloud := fakehetzner.NewCloud("cloud-token-write", fakehetzner.DefaultCloud())
	cloud.SetActionDuration(0)
	cloud.SetReadToken("cloud-token-read")
	s.secret(t, ns, "cloud-read-credentials", map[string]string{"token": "cloud-token-read", "url": newServer(t, cloud)})
	s.account(t, ns, "cloud-read", "hetzner-cloud", "cloud-read-credentials", nil)
	s.waitSettled(t, ns, "cloud-read", 8)
	name := v1alpha1.HostName("cloud-read", fmt.Sprint(fakehetzner.CloudWebFSN))
	if h, _ := s.getHost(ns, name); len(h.Status.ReverseDNS) == 0 {
		t.Errorf("a Read token reads no reverse DNS: %+v", h.Status)
	}
	req := s.requestOperationWith(t, ns, name, v1alpha1.ActionSetRDNS, map[string]string{"ip": "198.51.100.11", "name": "www.example.com"})
	h := s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "insufficient permissions") {
		t.Errorf("set-rdns with a Read token: %+v", op)
	}
	if srv, _ := cloud.Server(fakehetzner.CloudWebFSN); srv.PTRv4 != "web-fsn-1.example.net" {
		t.Errorf("the fake's entry changed to %q", srv.PTRv4)
	}
	s.waitEvent(t, ns, name, EventOperationFailed)
}

// The capability names the API and the CRD use are ump's.
func TestActionCapabilities(t *testing.T) {
	for want, got := range map[provider.Capability]string{
		provider.CapDescribe:   v1alpha1.CapabilityDescribe,
		provider.CapPower:      v1alpha1.CapabilityPower,
		provider.CapReverseDNS: v1alpha1.CapabilityReverseDNS,
	} {
		if string(want) != got {
			t.Errorf("capability %q, ump's is %q", got, want)
		}
	}
}

// robotFront stands before a fake Robot. It signals each change of a
// reverse DNS entry, holds it until a read of the account's list arrives
// (for hold at most) and counts the reads that came during a change;
// with swallow set it answers changes itself, as if Robot accepted them
// and its list did not show them yet.
type robotFront struct {
	next       http.Handler
	hold       time.Duration
	swallow    atomic.Bool
	changed    chan struct{}
	listed     chan struct{}
	changing   atomic.Int32
	overlapped atomic.Int32
}

func newRobotFront(next http.Handler, hold time.Duration) *robotFront {
	return &robotFront{next: next, hold: hold, changed: make(chan struct{}, 1), listed: make(chan struct{}, 1)}
}

func (f *robotFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet && req.URL.Path == "/rdns" {
		if f.changing.Load() > 0 {
			f.overlapped.Add(1)
		}
		select {
		case f.listed <- struct{}{}:
		default:
		}
	}
	if req.Method != http.MethodGet && strings.HasPrefix(req.URL.Path, "/rdns/") {
		f.changing.Add(1)
		defer f.changing.Add(-1)
		select { // a read before this change does not count
		case <-f.listed:
		default:
		}
		select {
		case f.changed <- struct{}{}:
		default:
		}
		if f.swallow.Load() {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"rdns":{}}`))
			return
		}
		select {
		case <-f.listed:
		case <-time.After(f.hold):
		}
	}
	f.next.ServeHTTP(w, req)
}

// TestRobotSetRDNSDuringRead: a refresh of one host reads Robot's list
// while a set-rdns of another host of the account changes an entry. The
// read waits for the change, so the list Robot's provider keeps has it,
// and the set-rdns sees its change at once.
func TestRobotSetRDNSDuringRead(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := fakehetzner.NewDefaultRobot("#ws+meshitest", "robot-password")
	front := newRobotFront(robot, 2*time.Second)
	s.secret(t, ns, "robot-main-credentials", map[string]string{"login": "#ws+meshitest", "password": "robot-password", "url": newServer(t, front)})
	s.account(t, ns, "robot-main", "hetzner-robot", "robot-main-credentials", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	a, b := robotHost(fakehetzner.RobotWorker1), robotHost(fakehetzner.RobotWorker2)
	const v4 = "192.0.2.11"

	set := s.requestOperationWith(t, ns, a, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "new-a.example.com"})
	select {
	case <-front.changed:
	case <-time.After(waitTimeout):
		t.Fatal("the set-rdns sent no change")
	}
	refresh := s.requestOperation(t, ns, b, v1alpha1.ActionRefresh, false)

	h := s.waitOperation(t, ns, a, set)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.Message != "set the reverse DNS of 192.0.2.11 to new-a.example.com" {
		t.Errorf("set-rdns: %+v", op)
	}
	if got, _ := ptrOf(h, v4); got != "new-a.example.com" {
		t.Errorf("reverse DNS of %s: %+v", a, h.Status.ReverseDNS)
	}
	if op := s.waitOperation(t, ns, b, refresh).Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Errorf("refresh: %+v", op)
	}
	if n := front.overlapped.Load(); n != 0 {
		t.Errorf("the list was read %d times during the change", n)
	}
	refresh = s.requestOperation(t, ns, a, v1alpha1.ActionRefresh, false)
	if got, _ := ptrOf(s.waitOperation(t, ns, a, refresh), v4); got != "new-a.example.com" {
		t.Errorf("a refresh read %q", got)
	}

	// Robot accepts a change that its list does not show: the host
	// controller reads the list once, not for ptrSettle, and builds the
	// provider again, so that a refresh reads the list afresh.
	front.swallow.Store(true)
	before := robot.Requests("/rdns")
	set = s.requestOperationWith(t, ns, a, v1alpha1.ActionSetRDNS, map[string]string{"ip": v4, "name": "late.example.com"})
	h = s.waitOperation(t, ns, a, set)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded ||
		op.Message != "set the reverse DNS of 192.0.2.11 to late.example.com; the provider does not show it yet: a refresh reads the entries again" {
		t.Errorf("set-rdns not shown: %+v", op)
	}
	if n := robot.Requests("/rdns") - before; n != 1 {
		t.Errorf("the list was read %d times after the change, want 1", n)
	}
	front.swallow.Store(false)
	robot.SetPTR(v4, "late.example.com") // Robot shows it now
	refresh = s.requestOperation(t, ns, a, v1alpha1.ActionRefresh, false)
	if got, _ := ptrOf(s.waitOperation(t, ns, a, refresh), v4); got != "late.example.com" {
		t.Errorf("the refresh after it read %q", got)
	}
}
