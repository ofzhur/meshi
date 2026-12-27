// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// This file is the way to a terminal on a host: the route, who may take it, and
// how many at once (docs/security.md, "The terminal"). terminal_open.go decides
// whether one opens, and terminal_run.go carries it until it ends.

// terminalPath is the route of terminals: a GET that becomes a WebSocket.
const terminalPath = "/api/v1/hosts/{namespace}/{name}/terminal"

// maxTerminalsPerSession is how many terminals a session has open at once on a
// replica.
const maxTerminalsPerSession = 10

// terminalMessageLimit is the longest message that a page may send, and
// terminalPiece the longest piece of what the shell shows in one to the page.
const (
	terminalMessageLimit = 64 << 10
	terminalPiece        = 32 << 10
)

// terminalLimits are the times of a terminal that no setting changes.
type terminalLimits struct {
	// first is how long the page has for its first message.
	first time.Duration
	// read bounds each reading of the session, the bindings and the host, and
	// write each writing to the host.
	read, write time.Duration
	// login is how long it may take to connect, to log in and to start a shell.
	login time.Duration
	// look is how often meshi looks whether the terminal may go on, and live how
	// often it does so past the cache.
	look, live time.Duration
	// alive is how often the server and the page have to give a sign of life;
	// after terminalMisses without an answer the terminal ends.
	alive time.Duration
	// clock is how often the limits of idleness and time are looked at.
	clock time.Duration
	// drain is how long the last output of a shell that ended may take to the
	// page.
	drain time.Duration
	// parting is how long each of the last steps may take: that what carries the
	// terminal ends, that the page learns why, and that it hangs up.
	parting time.Duration
	// stop is how long Start waits for the terminals when meshi stops.
	stop time.Duration
}

var defaultTerminalLimits = terminalLimits{
	first: 5 * time.Second, read: 10 * time.Second, write: 5 * time.Second, login: 20 * time.Second,
	look: 5 * time.Second, live: time.Minute, alive: 25 * time.Second, clock: time.Second,
	drain: 10 * time.Second, parting: 1500 * time.Millisecond, stop: 5 * time.Second,
}

// terminalMisses is how many signs of life in a row may stay out, and
// terminalFailures how many looks past the cache may fail in a row.
const (
	terminalMisses   = 3
	terminalFailures = 2
)

// terminalsOn says whether meshi gives terminals: auth.yaml turns them on, and
// people sign in. Without that the route answers as one that is not there.
func (s *Server) terminalsOn() bool {
	site := s.site.Load()
	return s.opts.AuthMode == AuthModeToken && s.opts.Sessions != nil && site.publicURL != "" && site.config.TerminalsEnabled()
}

// terminalFor says whether p may open terminals at all: a signed-in person, while
// there are any.
func (s *Server) terminalFor(p *authz.Principal) bool {
	return s.terminalsOn() && p.Kind == authz.KindUser && p.SessionID != ""
}

// serveTerminal is the handler of terminalPath. It takes a session's cookie and
// nothing else, the right hosts.shell and an Origin that is meshi's own, before
// anything becomes a WebSocket. A page learns nothing of a handshake that is
// refused, so what comes after that is said in messages.
func (s *Server) serveTerminal(w http.ResponseWriter, r *http.Request) {
	if !s.terminalsOn() {
		s.handleNoRoute(w, r)
		return
	}
	ps, err := s.opts.Sessions.PersonSession(r)
	if err != nil {
		var only *authz.PersonsOnlyError
		if errors.As(err, &only) {
			r = askedBy(r, only.Principal)
		}
		s.answer(w, r, err)
		return
	}
	p := ps.Principal()
	r = askedBy(r, p)
	if err := s.checkRoute(r, p, authz.HostsShell); err != nil {
		s.answer(w, r, err)
		return
	}
	if err := checkHandshake(r); err != nil {
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "websocket")
		s.answer(w, r, err)
		return
	}
	if err := s.checkOrigin(r); err != nil {
		s.recordCSRFDenied(r, authz.CodeForbidden)
		writeError(w, err)
		return
	}

	s.terminalsOpen.Add(1)
	defer s.terminalsOpen.Add(-1)
	key := p.SessionID
	free, _ := s.terminalPlaces.acquire(key, maxTerminalsPerSession, math.MaxInt)
	if free {
		defer s.terminalPlaces.release(key)
	}
	// The origin is checked: the library's own check lets a request without one
	// pass, and ignores the scheme.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		s.opts.Log.V(1).Info("a terminal did not become a WebSocket", "error", err.Error(), "requestID", requestID(r))
		return
	}
	ws.SetReadLimit(terminalMessageLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.ending, cancel)()
	newTerminal(s, r.WithContext(ctx), ps, ws, free).run()
}

// askedBy is r with who asks, for its answer, the audit log and the request log.
func askedBy(r *http.Request, p *authz.Principal) *http.Request {
	if info := RequestInfoFrom(r.Context()); info != nil {
		info.SetPrincipal(p)
	}
	return r.WithContext(authz.WithPrincipal(r.Context(), p))
}

// serveTerminalRoute is serveTerminal for the table of routes.
func (s *Server) serveTerminalRoute() http.Handler { return http.HandlerFunc(s.serveTerminal) }

// checkHandshake checks what a WebSocket's handshake needs, as the library does:
// that would answer in plain text.
func checkHandshake(r *http.Request) *apiError {
	has := func(header, token string) bool {
		for _, v := range r.Header.Values(header) {
			if slices.ContainsFunc(strings.Split(v, ","), func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), token) }) {
				return true
			}
		}
		return false
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key")))
	if r.Method != http.MethodGet || !r.ProtoAtLeast(1, 1) || r.ProtoMajor > 1 || !has("Connection", "Upgrade") || !has("Upgrade", "websocket") ||
		r.Header.Get("Sec-WebSocket-Version") != "13" || len(r.Header.Values("Sec-WebSocket-Key")) != 1 || err != nil || len(key) != 16 {
		return newError(http.StatusUpgradeRequired, CodeBadRequest,
			"%s is a WebSocket: this request is not the handshake of one, or a proxy between you and meshi does not pass them", r.URL.Path)
	}
	return nil
}

// checkOrigin refuses the handshake of a page that is not meshi's own. The CSRF
// guard lets every GET pass, and a browser asks nobody before it opens a WebSocket
// to another site, with that site's cookies. So the Origin must be there, and be
// that of publicURL to the letter. Where publicURL is a name of this machine, a
// tunnel may use another name and port of it: there it has to be the very address
// that was asked.
func (s *Server) checkOrigin(r *http.Request) error {
	publicURL := s.site.Load().publicURL
	want, err := originOf(publicURL)
	if names := config.LoopbackNames(publicURL); err == nil && names != nil {
		want = ""
		if slices.Contains(names, normalizeHost(r.Host)) {
			want, err = originOf("http://" + r.Host)
		}
	}
	if got := r.Header.Values("Origin"); err != nil || want == "" || len(got) != 1 || got[0] != want {
		return errForbidden("%s %s from another site is refused", r.Method, r.URL.Path)
	}
	return nil
}

// ownAddress says whether address leads to the machine that meshi runs on, as far
// as meshi can tell: one of its network interfaces has it, or it is one of
// Options.NodeAddresses. Root there can take any role. Where meshi cannot look, it
// counts as its own.
func (s *Server) ownAddress(address string) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() || slices.ContainsFunc(s.opts.NodeAddresses, func(a string) bool {
		node, err := netip.ParseAddr(a)
		return err == nil && node.Unmap() == ip
	}) {
		return true
	}
	addrs, err := s.machineAddrs()
	return err != nil || slices.ContainsFunc(addrs, func(a net.Addr) bool {
		prefix, err := netip.ParsePrefix(a.String())
		return err == nil && prefix.Addr().Unmap() == ip
	})
}

// machineAddrs are the addresses of the network interfaces of this machine. That
// they cannot be read is in the log once a minute at most, and as soon as terminals
// are on.
func (s *Server) machineAddrs() ([]net.Addr, error) {
	addrs, err := s.interfaceAddrs()
	if err != nil {
		if ok, skipped := s.addrsLog.Allow(s.now()); ok {
			s.opts.Log.Error(err, "cannot read the addresses of this machine: every server counts as the one that meshi runs on, and a terminal needs hosts.shell in all namespaces",
				"skipped", skipped)
		}
	}
	return addrs, err
}

// waitForTerminals waits until the open terminals have ended, so that each end is
// in the audit log, or until their time is up.
func (s *Server) waitForTerminals() {
	if n := s.terminalsLeft(s.terminalLimits.stop); n > 0 {
		s.opts.Log.Info("meshi stops, and some terminals have not ended: their end is not in the audit log", "terminals", n)
	}
}

// terminalsLeft waits until every terminal has ended, for no longer than that, and
// says how many have not.
func (s *Server) terminalsLeft(within time.Duration) int64 {
	for end := time.Now().Add(within); s.terminalsOpen.Load() > 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	return s.terminalsOpen.Load()
}

// EndTerminals ends the terminals of a process that ends all of a sudden, while
// Start goes on: their pages learn that meshi stops, and their ends are in the audit
// log. It waits for that no longer than within, whatever holds one of them.
func (s *Server) EndTerminals(within time.Duration) {
	s.endAll()
	s.terminalsLeft(within)
}

// recordShell records an event of a terminal.
func (t *terminal) recordShell(event, outcome, reason string, details map[string]string) {
	o := RequestOrigin(t.r)
	details = maps.Clone(details)
	details["id"] = t.id
	t.s.recorder.Record(t.r.Context(), audit.Event{
		Time: t.s.now(), Event: event, Outcome: outcome, Actor: audit.ActorOf(t.ps.Principal()), Source: o.Source(), RequestID: o.RequestID,
		Target: targetOf(t.r), Reason: reason, Details: details,
	})
}

// inWords is a limit in a sentence: "15 minutes", "1 hour", "1 hour and 30
// minutes".
func inWords(d time.Duration) string {
	var parts []string
	for _, unit := range []struct {
		of   time.Duration
		name string
	}{{time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		n := d / unit.of
		d -= n * unit.of
		switch {
		case n == 1:
			parts = append(parts, "1 "+unit.name)
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", n, unit.name))
		}
	}
	if len(parts) == 0 {
		return "0 seconds"
	}
	return strings.Join(parts, " and ")
}
