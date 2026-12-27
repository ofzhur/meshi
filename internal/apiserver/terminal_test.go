// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

func hostMods(mods ...func(*v1alpha1.MeshiHost)) []func(*v1alpha1.MeshiHost) { return mods }

// TestTerminal: an administrator with a proof of their second factor gets a shell
// on the server, on a login that they looked at; the host remembers that, its
// history has the terminal, and the audit log has its beginning and its end.
func TestTerminal(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.srv.terminalLimits.drain = time.Minute // a shell that ended is over at once
	st.listen()
	text := "root 22 " + sshd.HostKeyFingerprint()

	p := st.enter("s-alice")
	p.send(st.openMessage())
	opened := p.next()
	if opened["type"] != "opened" || opened["endsAt"] != "2026-12-12T11:00:00Z" || opened["idleSeconds"] != float64(900) {
		t.Fatalf("got %v", opened)
	}
	p.shows("$ ")
	p.typed("ls " + typedSecret + "\r")
	p.shows("ls " + typedSecret)
	p.send(map[string]any{"type": "resize", "cols": 80, "rows": 24})
	p.typed("exit\r")
	p.ended("exited", "", "The shell ended.")
	st.nothingLeft()

	shells := sshd.Shells()
	if len(shells) != 1 || shells[0].User != "root" || shells[0].Term != "xterm-256color" || shells[0].Cols != 120 || shells[0].Rows != 40 {
		t.Fatalf("the server saw %+v", shells)
	}
	if got := sshd.Requests(); !slices.Equal(got, []string{"pty-req", "shell"}) {
		t.Errorf("meshi asked the server for %v: more than a terminal and a shell", got)
	}
	if want := []string{"192.0.2.17:22"}; !slices.Equal(st.dialed, want) {
		t.Errorf("meshi connected to %v, want %v", st.dialed, want)
	}
	h := st.getHost(ns, "robot-main-2345678")
	if got := h.Annotations[v1alpha1.AnnotationTerminalLogin]; got != text {
		t.Errorf("the host remembers %q, want %q", got, text)
	}
	if last := h.Status.History[len(h.Status.History)-1]; last.Type != "Terminal" || last.By != "user:alice" || last.Message != "as root" {
		t.Errorf("the history ends with %+v", last)
	}

	st.lastShell(2)
	events := st.shellEvents()
	first, last := events[0], events[1]
	want := map[string]string{
		"id": opened["id"].(string), "user": "root", "address": "192.0.2.17", "port": "22", "login": "account", "hostKey": sshd.HostKeyFingerprint(),
		"looked": "now", "with": keyFingerprint(sshd), "localAddress": shells[0].From, "factor": "code", "factorAt": "2026-12-12T09:59:00Z", "endsAt": "2026-12-12T11:00:00Z",
	}
	if first.Event != audit.ShellOpened || first.Outcome != audit.Success || first.Actor.Name != "user:alice" || first.Actor.SessionID != "s-alice" || first.Target.Name != "robot-main-2345678" {
		t.Errorf("the first event is %+v", first)
	}
	if got, _ := json.Marshal(first.Details); string(got) != string(must(json.Marshal(want))) {
		t.Errorf("details\n%s, want\n%s", got, must(json.Marshal(want)))
	}
	if last.Event != audit.ShellClosed || last.Reason != "exited" || last.Details["id"] != want["id"] || last.Details["bytesToServer"] != "26" || last.Details["bytesFromServer"] == "0" || last.Details["duration"] != "0s" {
		t.Errorf("the last event is %+v", last)
	}
	for _, line := range append(st.logs.all(), string(must(json.Marshal(st.audit.Events()))), string(must(json.Marshal(h)))) {
		for _, secret := range []string{typedSecret, goodTicket} {
			if strings.Contains(line, secret) {
				t.Errorf("%s is in %s", secret, line)
			}
		}
	}

	// from now on nobody is asked about the key, as long as the login is that one
	again := st.openMessage()
	delete(again, "looked")
	p = st.enter("s-alice")
	p.send(again)
	if m := p.next(); m["type"] != "opened" {
		t.Fatalf("got %v", m)
	}
	if e := st.lastShell(3); e.Details["looked"] != "before" {
		t.Errorf("details %v", e.Details)
	}
	_ = p.ws.CloseNow()
	if e := st.lastShell(4); e.Reason != "closed" {
		t.Errorf("the page was closed, and the reason is %s", e.Reason)
	}
	st.nothingLeft()
}

// TestTerminalWho: only a signed-in person with hosts.shell in the host's namespace
// gets as far as a WebSocket, and only from meshi's own page.
func TestTerminalWho(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	st.people.add("s-lab", "lab", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{"lab"}})
	st.people.add("s-here", "here", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
	origin := func(values ...string) http.Header { return http.Header{"Origin": values} }
	for _, tt := range []struct {
		name, session string
		header        http.Header
		status        int
		denied        int
	}{
		{"nobody", "", nil, 401, 0},
		{"a session that ended", "s-gone", nil, 401, 0},
		{"the shared admin token", "", http.Header{"Origin": {termOrigin}, "Authorization": {"Bearer " + adminToken}}, 403, 1},
		{"another token", "", http.Header{"Origin": {termOrigin}, "Authorization": {"Bearer nobody"}}, 401, 0},
		{"an operator", "s-olga", nil, 403, 1},
		{"a viewer", "s-vera", nil, 403, 1},
		{"an admin of another namespace", "s-lab", nil, 404, 1},
		{"no origin", "s-alice", http.Header{}, 403, 1},
		{"http for https", "s-alice", origin("http://meshi.example.com"), 403, 1},
		{"another host", "s-alice", origin("https://other.example.com"), 403, 1},
		{"another port", "s-alice", origin("https://meshi.example.com:8443"), 403, 1},
		{"no page", "s-alice", origin("null"), 403, 1},
		{"two origins", "s-alice", origin(termOrigin, "https://other.example.com"), 403, 1},
	} {
		denied := len(st.audit.Named(audit.AccessDenied))
		who := cmpOr(strings.Replace(tt.session, "s-", "user:", 1), "token:admin")
		_, res, err := st.dialPage(tt.session, tt.header)
		if err == nil || res == nil || res.StatusCode != tt.status {
			t.Errorf("%s: %v (%v), want %d", tt.name, res, err, tt.status)
		}
		if n := len(st.audit.Named(audit.AccessDenied)) - denied; n != tt.denied {
			t.Errorf("%s: %d access.denied events, want %d", tt.name, n, tt.denied)
		} else if n > 0 {
			if got := st.audit.Named(audit.AccessDenied)[denied].Actor.Name; got != who {
				t.Errorf("%s: the event is of %s, want %s", tt.name, got, who)
			}
		}
	}
	if len(st.dialed) != 0 || len(sshd.Attempts()) != 0 || len(st.shellEvents()) != 0 {
		t.Errorf("connections %v, logins %v, events %v", st.dialed, sshd.Attempts(), st.shellEvents())
	}
	p := st.enter("s-here")
	p.send(st.openMessage())
	if m := p.next(); m["type"] != "opened" {
		t.Errorf("an admin of the host's namespace: %v", m)
	}

	// and it is a WebSocket or nothing
	for name, wrong := range map[string]map[string]string{
		"a plain request": {"Connection": "", "Upgrade": "", "Sec-WebSocket-Version": "", "Sec-WebSocket-Key": ""}, "a proxy that closes": {"Connection": "close"},
		"no upgrade": {"Upgrade": ""}, "another protocol": {"Upgrade": "h2c"}, "an old version": {"Sec-WebSocket-Version": "8"},
		"no key": {"Sec-WebSocket-Key": ""}, "a short key": {"Sec-WebSocket-Key": "c2hvcnQ="}, "a key that is none": {"Sec-WebSocket-Key": "???"},
	} {
		req := httptest.NewRequest(http.MethodGet, termPath, nil)
		for k, v := range map[string]string{sessionHeader: "s-alice", "Origin": termOrigin, "Connection": "keep-alive, Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "MDEyMzQ1Njc4OWFiY2RlZg=="} {
			req.Header.Set(k, v)
		}
		for k, v := range wrong {
			req.Header.Set(k, v)
		}
		rec := serve(st.testEnv, req)
		expectError(t, rec, http.StatusUpgradeRequired, CodeBadRequest, "WebSocket")
		if rec.Header().Get("Upgrade") != "websocket" {
			t.Errorf("%s: the answer does not say what is needed: %v", name, rec.Header())
		}
	}
}

// TestTerminalOff: without the setting, without people and in auth mode none the
// route is not there, whoever asks and however: the answer is the one of a path
// that no meshi knows.
func TestTerminalOff(t *testing.T) {
	sshd := startSSH(t)
	off := func(yml string) func(*Options) {
		return func(o *Options) { o.AuthConfig = &testConfig{conf: parseConfig(t, yml)} }
	}
	for name, change := range map[string]func(*Options){
		"the default":    off("publicURL: https://meshi.example.com\n"),
		"off":            off("publicURL: https://meshi.example.com\nterminal:\n  enabled: false\n"),
		"no publicURL":   off("terminal:\n  enabled: true\n"),
		"no auth.yaml":   func(o *Options) { o.AuthConfig = nil },
		"tokens alone":   func(o *Options) { o.Sessions = nil },
		"auth mode none": func(o *Options) { o.AuthMode, o.Authenticator, o.Authorizer = AuthModeNone, nil, nil },
	} {
		st := newSite(t, sshd, hostMods(knownKey(sshd)), change)
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete} {
			answer := func(path string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, nil)
				req.Header.Set(sessionHeader, "s-alice")
				req.Header.Set(CSRFHeader, "1")
				for k, v := range map[string]string{"Origin": termOrigin, "Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "MDEyMzQ1Njc4OWFiY2RlZg=="} {
					req.Header.Set(k, v)
				}
				req.Host = "meshi.example.com"
				return serve(st.testEnv, req)
			}
			got, unknown := answer(termPath), answer(termPath+"s")
			if got.Code != http.StatusNotFound || got.Code != unknown.Code || strings.ReplaceAll(unknown.Body.String(), "/terminals", "/terminal") != got.Body.String() || got.Header().Get("Allow") != "" {
				t.Errorf("%s, %s: %d %s, and an unknown path %d %s", name, method, got.Code, got.Body, unknown.Code, unknown.Body)
			}
		}
		info := decode[Info](t, st.as("s-alice", http.MethodGet, "/api/v1/info", nil))
		if info.Terminal {
			t.Errorf("%s: info says that there are terminals", name)
		}
	}
	// on, another method than GET is the usual 405
	st := newSite(t, sshd, nil)
	expectError(t, st.as("s-alice", http.MethodPost, termPath, nil), http.StatusMethodNotAllowed, CodeMethodNotAllowed)
	for session, want := range map[string]bool{"s-alice": true, "s-vera": true} {
		if info := decode[Info](t, st.as(session, http.MethodGet, "/api/v1/info", nil)); info.Terminal != want {
			t.Errorf("%s: info says %t", session, info.Terminal)
		}
	}
	// a shared token opens none, not even of a session that somebody began with it
	shared := authz.NewTokenPrincipal(authz.RoleAdmin)
	for _, id := range []string{"", "s-token"} {
		if shared.SessionID = id; st.srv.terminalFor(shared) {
			t.Errorf("info says to a shared token, session %q, that there are terminals", id)
		}
	}
}

// TestTerminalLoopbackOrigin: where publicURL is a name of this machine, a tunnel
// may lead there from another port: the origin has to be the address that was
// asked, name and port, and no other one of this machine.
func TestTerminalLoopbackOrigin(t *testing.T) {
	st := newSite(t, nil, nil)
	st.config.set(parseConfig(t, "publicURL: http://127.0.0.1:8080\nterminal:\n  enabled: true\n"))
	for _, tt := range []struct {
		host, origin string
		ok           bool
	}{
		{"127.0.0.1:8080", "http://127.0.0.1:8080", true},
		{"localhost:9000", "http://localhost:9000", true},
		{"[::1]:9000", "http://[::1]:9000", true},
		{"localhost", "http://localhost", true},
		{"127.0.0.1:9000", "http://127.0.0.1:8080", false},
		{"localhost:9000", "http://127.0.0.1:9000", false},
		{"127.0.0.1:8080", "http://127.0.0.1:3000", false},
		{"127.0.0.1:8080", "https://127.0.0.1:8080", false},
		{"127.0.0.1:8080", "", false},
		{"meshi.example.com", "http://meshi.example.com", false},
	} {
		req := httptest.NewRequest(http.MethodGet, termPath, nil)
		req.Host = tt.host
		if tt.origin != "" {
			req.Header.Set("Origin", tt.origin)
		}
		if err := st.srv.checkOrigin(req); (err == nil) != tt.ok {
			t.Errorf("%s from %q: %v", tt.host, tt.origin, err)
		}
	}
}

// TestTerminalOwnServer: a terminal on the machine that meshi runs on needs the
// right in every namespace, and says why.
func TestTerminalOwnServer(t *testing.T) {
	sshd := startSSH(t)
	has := func(address string) func(*site) {
		return func(st *site) {
			st.srv.interfaceAddrs = func() ([]net.Addr, error) {
				return []net.Addr{&net.IPNet{IP: net.ParseIP(address), Mask: net.CIDRMask(24, 32)}}, nil
			}
		}
	}
	for name, change := range map[string]func(*site){
		"an interface": has("192.0.2.17"),
		// the server waits in a rescue system that has an address of its own
		"the address of the host":   has("192.0.2.17"),
		"the address of the rescue": has("192.0.2.18"),
		"the node":                  func(st *site) { st.srv.opts.NodeAddresses = []string{"198.51.100.1", "192.0.2.17"} },
		"meshi cannot find out": func(st *site) {
			st.srv.interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("no list") }
		},
	} {
		st := newSite(t, sshd, hostMods(knownKey(sshd), func(h *v1alpha1.MeshiHost) {
			if strings.HasPrefix(name, "the address of") {
				h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Address: "192.0.2.18", HostKey: sshd.HostKeyLine()}
			}
		}))
		change(st)
		st.people.add("s-here", "here", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: []string{ns}})
		st.listen()
		p := st.enter("s-here")
		p.send(st.openMessage())
		p.ended("not-allowed", "own-server", "meshi itself runs on this server", "or --node-addresses names it", "admin in all namespaces")
		denied := st.audit.Named(audit.AccessDenied)
		if len(denied) != 1 || denied[0].Details["permission"] != "hosts.shell" || denied[0].Details["namespace"] != "*" || len(st.dialed) != 0 {
			t.Errorf("%s: events %+v, connections %v", name, denied, st.dialed)
		}
		if p := st.opens(); p == nil {
			t.Errorf("%s: not for an admin of all namespaces", name)
		}
	}
}

// TestTerminalAddressesUnread: a meshi that cannot read the addresses of its machine
// says so when terminals are turned on, and not once more for each.
func TestTerminalAddressesUnread(t *testing.T) {
	const line = "cannot read the addresses of this machine"
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	said := func() int {
		return len(slices.DeleteFunc(slices.Clone(st.logs.all()), func(l string) bool { return !strings.Contains(l, line) }))
	}
	st.srv.interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("no list") }
	st.config.set(parseConfig(t, "publicURL: https://meshi.example.com\n"))
	if n := said(); n != 0 {
		t.Errorf("terminals are off, and the log says %d times that the addresses cannot be read", n)
	}
	st.config.set(parseConfig(t, terminalsYML))
	if n := said(); n != 1 {
		t.Errorf("terminals are on, and the log says it %d times, want once", n)
	}
	st.listen()
	st.opens()
	st.opens()
	if n := said(); n != 1 {
		t.Errorf("after two terminals the log says it %d times, want once", n)
	}
}

// TestTerminalNotOpened: whatever stands in the way has a sentence of its own, is
// in the audit log, and sends nothing to the server that this need not get.
func TestTerminalNotOpened(t *testing.T) {
	sshd := startSSH(t)
	other := "root 22 " + fingerprint("x")
	with := func(change map[string]any) func(map[string]any) {
		return func(m map[string]any) {
			for k, v := range change {
				m[k] = v
			}
		}
	}
	asIs := func(map[string]any) {}
	known := knownKey(sshd)
	installed := func(system string) func(*v1alpha1.MeshiHost) {
		return func(h *v1alpha1.MeshiHost) {
			h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "i1", State: v1alpha1.InstallSucceeded, System: system}}
		}
	}
	refusing := func(context.Context) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	}
	unreachable := func(context.Context) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Err: syscall.EHOSTUNREACH}
	}
	silent := func(ctx context.Context) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
	for _, tt := range []struct {
		name    string
		host    []func(*v1alpha1.MeshiHost)
		site    func(*site)
		message func(map[string]any)
		reason  string
		problem string
		parts   []string
		// dials and logins are what the server may see.
		dials, logins int
	}{
		{"an install runs", hostMods(known, func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "i1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: "write", RequestedBy: "user:bob"}
		}), nil, asIs, "not-opened", "operation", []string{"An install is under way, asked for by bob: wait for it."}, 0, 0},
		{"an install was cut off", hostMods(known, func(h *v1alpha1.MeshiHost) {
			h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInstall, OperationID: "i1"}
			h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "i1", State: v1alpha1.InstallFailed}}
		}), nil, asIs, "not-opened", "half-written", []string{"install again or release it"}, 0, 0},
		{"no address", hostMods(known, func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "" }), nil, asIs, "not-opened", "no-ipv4", []string{"no IPv4 address"}, 0, 0},
		{"a name for an address", hostMods(known, func(h *v1alpha1.MeshiHost) { h.Status.Addresses.IPv4 = "db.example.com" }), nil, asIs, "not-opened", "no-ipv4", nil, 0, 0},
		{"nothing to log in with", hostMods(known, func(h *v1alpha1.MeshiHost) { h.Spec.AccountRef.Name = "gone" }), nil, asIs, "not-opened", "no-login", []string{"nothing to log in with"}, 0, 0},
		{"archived", hostMods(known, func(h *v1alpha1.MeshiHost) { h.Spec.Archive = &v1alpha1.HostArchive{} }), nil, asIs, "not-opened", "no-host", []string{"archived"}, 0, 0},
		{"Talos that meshi installed", hostMods(known, installed("Talos (v1.13.0)")), nil, asIs, "not-opened", "no-ssh", []string{"does not accept SSH", "talosctl"}, 0, 0},
		{"no key known, no SSH", nil, func(st *site) { st.dial = refusing }, with(map[string]any{"ticket": ""}), "not-opened", "no-ssh", []string{"does not accept SSH", "talosctl"}, 1, 0},
		{"no key known", nil, nil, with(map[string]any{"ticket": ""}), "not-opened", "no-host-key", []string{"Inspect it first"}, 1, 0},
		{"no key known, no answer", nil, func(st *site) { st.dial = unreachable }, with(map[string]any{"ticket": ""}), "not-opened", "no-answer", []string{"No answer on port 22.", "talosctl"}, 1, 0},
		{"no ticket", hostMods(known), nil, with(map[string]any{"ticket": ""}), "not-opened", "factor", []string{"A terminal needs a code."}, 0, 0},
		{"another ticket", hostMods(known), nil, with(map[string]any{"ticket": "ticket-of-another"}), "not-opened", "factor", nil, 0, 0},
		{"another login", hostMods(known), nil, with(map[string]any{"login": other}), "not-opened", "login-changed", []string{"root, port 22"}, 0, 0},
		{"no login", hostMods(known), nil, with(map[string]any{"login": ""}), "not-opened", "login-changed", nil, 0, 0},
		{"a key that nobody looked at", hostMods(known), nil, with(map[string]any{"looked": false}), "not-opened", "not-looked", []string{"Nobody has confirmed"}, 0, 0},
		{"another key was looked at", hostMods(known, func(h *v1alpha1.MeshiHost) {
			h.Annotations = map[string]string{v1alpha1.AnnotationTerminalLogin: other}
		}), nil, with(map[string]any{"looked": false}), "not-opened", "not-looked", nil, 0, 0},
		{"a server of a cluster", hostMods(known, func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "Machine", Namespace: ns, Name: "worker-3"}
		}), nil, with(map[string]any{"confirm": "worker-3"}), "not-opened", "confirm", []string{"machine default/worker-3", "robot-main-2345678"}, 0, 0},
		{"no page value", hostMods(known), func(st *site) { st.people.page = "page-1" }, asIs, "session-ended", "", []string{"Reload this page."}, 0, 0},
		{"nobody can check the session", hostMods(known), func(st *site) { st.people.unread = errors.New("the database is away") }, asIs, "not-checked", "", nil, 0, 0},
		{"the server refuses the connection", hostMods(known), func(st *site) { st.dial = refusing }, asIs, "not-opened", "no-ssh", []string{"Nothing takes SSH on port 22 now.", "restarting", "sshd"}, 1, 0},
		{"the server does not answer", hostMods(known, func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOff }), func(st *site) { st.dial = silent }, asIs, "not-opened", "no-answer",
			[]string{"No answer on port 22 in 2 seconds.", "firewall", "off"}, 1, 0},
		{"the key is not on the server", hostMods(known), func(st *site) {
			if err := st.client.Update(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-ssh"}, Data: map[string][]byte{corev1.SSHAuthPrivateKey: startSSH(t).ClientKeyPEM}}); err != nil {
				t.Fatal(err)
			}
		}, asIs, "not-opened", "refused", []string{"refused root with the account's key", "Put meshi's key on the server"}, 1, 1},
		{"no Secret", hostMods(known), func(st *site) {
			if err := st.client.Delete(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-ssh"}}); err != nil {
				t.Fatal(err)
			}
		}, asIs, "not-opened", "credentials", []string{"robot-main-ssh"}, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := newSite(t, sshd, tt.host)
			if tt.site != nil {
				tt.site(st)
			}
			st.listen()
			before := len(sshd.Attempts())
			m := st.openMessage()
			tt.message(m)
			st.refuses(m, tt.reason, tt.problem, tt.parts...)
			st.nothingLeft()
			e := st.lastShell(1)
			if want := cmpOr(tt.problem, tt.reason); e.Event != audit.ShellOpened || e.Outcome != audit.Failure || e.Reason != want {
				t.Errorf("the event is %+v, want %s", e, want)
			}
			if n := len(sshd.Attempts()) - before; len(st.dialed) != tt.dials || n != tt.logins || len(sshd.Shells()) != 0 {
				t.Errorf("%d connections and %d logins, want %d and %d", len(st.dialed), n, tt.dials, tt.logins)
			}
			if got := st.getHost(ns, "robot-main-2345678"); len(got.Status.History) != 0 {
				t.Errorf("the history has %+v", got.Status.History)
			}
		})
	}
	// the name of the host opens the one of a cluster
	st := newSite(t, sshd, hostMods(known, func(h *v1alpha1.MeshiHost) {
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "Machine", Namespace: ns, Name: "worker-3"}
	})).listen()
	p := st.enter("s-alice")
	m := st.openMessage()
	m["confirm"] = "robot-main-2345678"
	p.send(m)
	if m := p.next(); m["type"] != "opened" {
		t.Errorf("got %v", m)
	}
}

// ahead is a reader past the cache, on which the host is another one than in it.
type ahead struct {
	client.Reader
	change func(*v1alpha1.MeshiHost)
}

func (a ahead) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	err := a.Reader.Get(ctx, key, obj, opts...)
	if h, ok := obj.(*v1alpha1.MeshiHost); ok && err == nil {
		a.change(h)
	}
	return err
}

// TestTerminalReadsPastTheCache: what decides about a terminal is what is there
// now, not what this process was told of so far.
func TestTerminalReadsPastTheCache(t *testing.T) {
	sshd := startSSH(t)
	for name, tt := range map[string]struct {
		change  func(*v1alpha1.MeshiHost)
		problem string
	}{
		"an install began": {func(h *v1alpha1.MeshiHost) {
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "i1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: "prepare", RequestedBy: "user:bob"}
		}, "operation"},
		"the login changed": {func(h *v1alpha1.MeshiHost) {
			h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginKey, User: "ops", Port: 22, HostKey: h.Status.Inspection.HostKey}
		}, "login-changed"},
		"a cluster claimed it": {func(h *v1alpha1.MeshiHost) {
			h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "Machine", Namespace: ns, Name: "worker-3"}
		}, "confirm"},
	} {
		st := newSite(t, sshd, hostMods(knownKey(sshd)), func(o *Options) { o.APIReader = ahead{o.Client, tt.change} }).listen()
		st.refuses(st.openMessage(), "not-opened", tt.problem)
		if len(st.dialed) != 0 {
			t.Errorf("%s: meshi connected to %v", name, st.dialed)
		}
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TestTerminalLogins: a terminal logs in where an inspection does, with the host's
// own login, as the administrator of a system that meshi installed, with the
// account's settings, or in the rescue system that the server waits in; and to
// the host key of that login alone.
func TestTerminalLogins(t *testing.T) {
	const password = "Planted-Pw-7Qx"
	sshd := startSSH(t)
	sshd.SetPassword(password)
	key := sshd.HostKeyFingerprint()
	ownPassword := func(h *v1alpha1.MeshiHost) {
		h.UID = "uid-host"
		h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: "ops", Port: 2222, HostKey: key}
	}
	secret := loginSecretOf("uid-host", map[string]string{corev1.BasicAuthPasswordKey: password, v1alpha1.LoginSecretLogin: "Password ops 2222 " + key})
	installed := func(h *v1alpha1.MeshiHost) {
		h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: key}
		h.Status.Installs = []v1alpha1.HostInstall{{OperationID: "i1", State: v1alpha1.InstallSucceeded, System: "Debian GNU/Linux 13", Admin: "admin"}}
	}
	waits := func(h *v1alpha1.MeshiHost) {
		// the login of the host's own system does not count there
		h.Spec.Login = &v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, User: "ops", Port: 2222, HostKey: fingerprint("o")}
		h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: fingerprint("i")}
		h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Address: "192.0.2.18", HostKey: sshd.HostKeyLine()}
	}
	for _, tt := range []struct {
		name  string
		host  func(*v1alpha1.MeshiHost)
		login string
		addr  string
		whose string
		with  string
	}{
		{"account", knownKey(sshd), "root 22 " + key, "192.0.2.17:22", "account", keyFingerprint(sshd)},
		{"the host's own", ownPassword, "ops 2222 " + key, "192.0.2.17:2222", "host", keyFingerprint(sshd)},
		{"installed", installed, "admin 22 " + key, "192.0.2.17:22", "installed", keyFingerprint(sshd)},
		{"rescue", waits, "root 22 " + key, "192.0.2.18:22", "rescue", keyFingerprint(sshd)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := newSite(t, sshd, hostMods(tt.host))
			if err := st.client.Create(context.Background(), secret.DeepCopy()); err != nil {
				t.Fatal(err)
			}
			st.listen()
			detail := decode[HostDetail](t, st.as("s-vera", http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", nil))
			if detail.SSH == nil || detail.SSH.Login != tt.login || detail.SSH.Whose != tt.whose || detail.SSH.LookedAt || detail.SSH.TerminalProblem != "" {
				t.Fatalf("the host's detail says %+v", detail.SSH)
			}
			p := st.enter("s-alice")
			m := st.openMessage()
			m["login"] = detail.SSH.Login
			p.send(m)
			if m := p.next(); m["type"] != "opened" {
				t.Fatalf("got %v", m)
			}
			e := st.lastShell(1)
			if e.Details["login"] != tt.whose || e.Details["with"] != tt.with || !slices.Equal(st.dialed, []string{tt.addr}) {
				t.Errorf("details %v, connections %v", e.Details, st.dialed)
			}
			shells := sshd.Shells()
			if got := shells[len(shells)-1]; got.User != strings.Fields(tt.login)[0] {
				t.Errorf("the server saw %+v", got)
			}
			if detail = decode[HostDetail](t, st.as("s-vera", http.MethodGet, "/api/v1/hosts/default/robot-main-2345678", nil)); !detail.SSH.LookedAt {
				t.Error("the detail does not say that somebody looked at the login")
			}
			noPassword(t, st, password)
		})
	}

	t.Run("by password", func(t *testing.T) {
		sshd.SetMethods(inspecttest.MethodPassword)
		defer sshd.SetMethods()
		st := newSite(t, sshd, hostMods(ownPassword))
		if err := st.client.Create(context.Background(), secret.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		st.listen()
		p := st.enter("s-alice")
		m := st.openMessage()
		m["login"] = "ops 2222 " + key
		p.send(m)
		if m := p.next(); m["type"] != "opened" {
			t.Fatalf("got %v", m)
		}
		if e := st.lastShell(1); e.Details["with"] != "password" {
			t.Errorf("details %v", e.Details)
		}
		noPassword(t, st, password)

		// another password there
		sshd.SetPassword("another-one")
		defer sshd.SetPassword(password)
		st.refuses(m, "not-opened", "refused", "The server refused ops with", "the password of the host's login.")
		noPassword(t, st, password)
	})
	t.Run("a second question", func(t *testing.T) {
		sshd.SetMethods(inspecttest.MethodKeyboardInteractive)
		sshd.SetSecondFactor("New password: ")
		defer sshd.SetMethods()
		defer sshd.SetSecondFactor("")
		st := newSite(t, sshd, hostMods(ownPassword))
		if err := st.client.Create(context.Background(), secret.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		st.listen()
		m := st.openMessage()
		m["login"] = "ops 2222 " + key
		st.refuses(m, "not-opened", "new-password", "Log in once by hand and set a new password")
		noPassword(t, st, password)
	})
	t.Run("no terminal for the key", func(t *testing.T) {
		sshd.SetShell(&inspecttest.Shell{Restricted: true})
		defer sshd.SetShell(&inspecttest.Shell{})
		st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
		st.refuses(st.openMessage(), "not-opened", "no-terminal", "Write restrict,pty in its authorized_keys.")
		st.nothingLeft()
	})
	t.Run("another host key", func(t *testing.T) {
		st := newSite(t, sshd, hostMods(func(h *v1alpha1.MeshiHost) {
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: fingerprint("r")}
		})).listen()
		before := len(sshd.Attempts())
		m := st.openMessage()
		m["login"] = "root 22 " + fingerprint("r")
		got := st.refuses(m, "not-opened", "host-key", "another key than the one meshi knows", "If not, do not go on.")
		if got["hostKey"] != key || got["knownHostKey"] != fingerprint("r") {
			t.Errorf("the keys are %v", got)
		}
		if n := len(sshd.Attempts()); n != before {
			t.Errorf("%d logins at a server with another host key", n-before)
		}
		if a := st.getHost(ns, "robot-main-2345678").Annotations; a[v1alpha1.AnnotationTerminalLogin] != "" {
			t.Errorf("the host remembers a login that did not go through: %v", a)
		}
	})
}

// noPassword checks that a password is in nothing that meshi keeps or says.
func noPassword(t *testing.T, st *site, password string) {
	t.Helper()
	lines := append(st.logs.all(), string(must(json.Marshal(st.audit.Events()))), string(must(json.Marshal(st.getHost(ns, "robot-main-2345678")))))
	for _, line := range lines {
		if strings.Contains(line, password) {
			t.Errorf("the password is in %s", line)
		}
	}
}

// TestTerminalResize: a page of another size gives the shell that size.
func TestTerminalResize(t *testing.T) {
	sshd := startSSH(t)
	sshd.SetShell(&inspecttest.Shell{Run: func(s *inspecttest.ShellSession) uint32 {
		select {
		case size := <-s.Sizes:
			_, _ = fmt.Fprintf(s, "%d columns, %d rows", size[0], size[1])
		case <-time.After(10 * time.Second):
		}
		return 0
	}})
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	p := st.opens()
	p.send(map[string]any{"type": "resize", "cols": 81, "rows": 24})
	p.shows("81 columns, 24 rows")
	p.ended("exited", "")
}

// TestTerminalLimit: a session has ten terminals at once; the next one says so, and
// a place is free again as soon as one ended.
func TestTerminalLimit(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	var pages []*page
	for range maxTerminalsPerSession {
		pages = append(pages, st.opens())
	}
	st.enter("s-alice").ended("not-opened", "too-many", "You have 10 terminals open. Close one.")
	if n := len(st.dialed); n != maxTerminalsPerSession {
		t.Errorf("%d connections to the server", n)
	}
	pages[0].typed("exit\r")
	pages[0].ended("exited", "")
	for end := time.Now().Add(5 * time.Second); st.srv.terminalsOpen.Load() == maxTerminalsPerSession && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	st.opens()
}

// TestTerminalMessages: a page that says nothing in time, or something that meshi
// does not know, has no terminal.
func TestTerminalMessages(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd)))
	st.srv.terminalLimits.first = 100 * time.Millisecond
	st.listen()
	st.enter("s-alice").ended("not-opened", "message", "did not say")
	for name, message := range map[string]any{
		"no object": "open", "an unknown field": map[string]any{"type": "open", "cols": 80, "rows": 24, "user": "root"},
		"no size": map[string]any{"type": "open", "ticket": goodTicket}, "too large": map[string]any{"type": "open", "cols": 80, "rows": 100000},
		"an unknown type": map[string]any{"type": "exec"},
	} {
		p := st.enter("s-alice")
		p.send(message)
		if m := p.ended("not-opened", "message"); strings.Contains(m["message"].(string), "root") {
			t.Errorf("%s: %v", name, m)
		}
	}
	if len(st.dialed) != 0 {
		t.Errorf("connections %v", st.dialed)
	}
	st.nothingLeft()
}

// TestTerminalWrongMessages: a page whose later messages cannot be true, or are not
// known, loses its terminal.
func TestTerminalWrongMessages(t *testing.T) {
	sshd := startSSH(t)
	st := newSite(t, sshd, hostMods(knownKey(sshd))).listen()
	for name, message := range map[string]any{
		"another first message": st.openMessage(), "no size": map[string]any{"type": "resize", "cols": 0, "rows": 24},
		"more drawn than there was": map[string]any{"type": "shown", "bytes": 1 << 20}, "less than nothing drawn": map[string]any{"type": "shown", "bytes": -1},
	} {
		p := st.opens()
		p.send(message)
		if m := p.ended("closed", ""); !strings.Contains(m["message"].(string), "does not know") {
			t.Errorf("%s: %v", name, m)
		}
	}
	st.nothingLeft()
}
