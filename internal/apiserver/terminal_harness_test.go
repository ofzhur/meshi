// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The parts of a test of a terminal: people and their tickets (people), a meshi
// that listens (site), and the page of a person (page). The server behind the host
// is one of inspecttest, at the host's address and port.

const (
	termOrigin   = "https://meshi.example.com"
	goodTicket   = "ticket-0123456789"
	typedSecret  = "typed-secret-4711"
	terminalsYML = "publicURL: https://meshi.example.com\nterminal:\n  enabled: true\n"
)

// people are the sessions of signed-in people, for terminals too.
type people struct {
	*testSessions

	mu sync.Mutex
	// page is the value that each session needs of its page; "" for none.
	page string
	// refusal is the answer to a ticket that is not goodTicket.
	refusal *authz.AuthError
	// endsAt and idle are the limits of every session.
	endsAt time.Time
	idle   time.Duration
	// unread is the answer of every check past the cache, and stale of every
	// other one; nil: they work.
	unread, stale error
	// proving, when set, runs before each look at a ticket.
	proving func()
	// lives, touches count the checks past the cache and the notes of activity.
	lives, touches int
}

func newPeople() *people {
	return &people{
		testSessions: newTestSessions(), endsAt: t0.Add(8 * time.Hour), idle: 15 * time.Minute,
		refusal: &authz.AuthError{Status: http.StatusForbidden, Code: authz.CodeSecondFactorRequired, Reason: "code", Message: "A terminal needs a code."},
	}
}

func (ps *people) set(change func(*people)) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	change(ps)
}

func (ps *people) counts() (lives, touches int) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.lives, ps.touches
}

func (ps *people) PersonSession(r *http.Request) (authz.PersonSession, error) {
	if r.Header.Get("Authorization") == "Bearer "+adminToken {
		return nil, &authz.PersonsOnlyError{
			Principal: authz.NewTokenPrincipal(authz.RoleAdmin), Err: &authz.AuthError{Status: http.StatusForbidden, Code: authz.CodeForbidden, Message: "no tokens"},
		}
	}
	p, err := ps.Authenticate(r)
	if err != nil {
		return nil, err
	}
	p.SetGrants(ps.Grants(p))
	return &personOf{ps: ps, r: r, p: p}, nil
}

type personOf struct {
	ps *people
	r  *http.Request

	mu sync.Mutex
	p  *authz.Principal
}

func (o *personOf) Principal() *authz.Principal {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.p
}

func (o *personOf) EndsAt() time.Time {
	o.ps.mu.Lock()
	defer o.ps.mu.Unlock()
	return o.ps.endsAt
}

func (o *personOf) IdleTimeout() time.Duration {
	o.ps.mu.Lock()
	defer o.ps.mu.Unlock()
	return o.ps.idle
}

func (o *personOf) CheckPage(_ context.Context, value string) error {
	o.ps.mu.Lock()
	defer o.ps.mu.Unlock()
	if o.ps.page != value {
		return &authz.AuthError{Status: http.StatusUnauthorized, Code: authz.CodePageValueRequired, Message: "Reload this page."}
	}
	return nil
}

func (o *personOf) Check(_ context.Context, live bool) error {
	o.ps.mu.Lock()
	err := o.ps.stale
	if live {
		o.ps.lives++
		err = o.ps.unread
	}
	o.ps.mu.Unlock()
	if err != nil {
		return err
	}
	p, err := o.ps.Authenticate(o.r)
	if err != nil {
		return err
	}
	p.SetGrants(o.ps.Grants(p))
	o.mu.Lock()
	defer o.mu.Unlock()
	o.p = p
	return nil
}

func (o *personOf) CheckFactor(_ context.Context, ticket string) (authz.FactorProof, error) {
	o.ps.mu.Lock()
	proving := o.ps.proving
	o.ps.mu.Unlock()
	if proving != nil {
		proving()
	}
	if ticket != goodTicket {
		return authz.FactorProof{}, o.ps.refusal
	}
	return authz.FactorProof{Kind: "code", At: t0.Add(-time.Minute)}, nil
}

func (o *personOf) Touch(context.Context) error {
	o.ps.mu.Lock()
	defer o.ps.mu.Unlock()
	o.ps.touches++
	return nil
}

// site is a meshi that listens, with one host behind which sshd answers.
type site struct {
	*testEnv
	people *people
	config *testConfig
	sshd   *inspecttest.Server
	addr   string
	// stop ends meshi, and stopped is closed once it has ended.
	stop    context.CancelFunc
	stopped chan struct{}

	// narrow says that the way to a page takes little, and nothing after that.
	narrow bool

	mu     sync.Mutex
	dialed []string
	// dial, when set, takes the place of the way to sshd.
	dial func(ctx context.Context) (net.Conn, error)
}

// termSecret is the Secret of the account's key that sshd lets in.
func termSecret(sshd *inspecttest.Server) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "robot-main-ssh"}, Data: map[string][]byte{corev1.SSHAuthPrivateKey: sshd.ClientKeyPEM}}
}

// keyFingerprint is the fingerprint of the key that sshd lets in.
func keyFingerprint(sshd *inspecttest.Server) string {
	return ssh.FingerprintSHA256(must(ssh.ParsePrivateKey(sshd.ClientKeyPEM)).PublicKey())
}

// must is v of a call that does not fail.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func startSSH(t *testing.T) *inspecttest.Server {
	t.Helper()
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	sshd.SetShell(&inspecttest.Shell{})
	t.Cleanup(func() { _ = sshd.Close() })
	return sshd
}

// knownKey records the key of sshd on a host, as an inspection does.
func knownKey(sshd *inspecttest.Server) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: sshd.HostKeyFingerprint()}
	}
}

// newSite starts a meshi with terminals on. alice is an admin, olga an operator
// and vera a viewer, in every namespace. Nothing takes longer than a moment there.
func newSite(t *testing.T, sshd *inspecttest.Server, mods []func(*v1alpha1.MeshiHost), change ...func(*Options)) *site {
	t.Helper()
	st := &site{people: newPeople(), config: &testConfig{conf: parseConfig(t, terminalsYML)}, sshd: sshd, stopped: make(chan struct{})}
	all := []string{authz.AllNamespaces}
	st.people.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleAdmin, Namespaces: all})
	st.people.add("s-olga", "olga", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: all})
	st.people.add("s-vera", "vera", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: all})
	opts := func(o *Options) {
		withSessions(st.people.testSessions)(o)
		o.Sessions, o.AuthConfig = st.people, st.config
		o.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			st.mu.Lock()
			st.dialed = append(st.dialed, addr)
			other := st.dial
			st.mu.Unlock()
			if other != nil {
				return other(ctx)
			}
			return new(net.Dialer).DialContext(ctx, network, sshd.Addr)
		}
		for _, c := range change {
			c(o)
		}
	}
	objs := []client.Object{robotAccount(withKeyRef), robotHost("2345678", mods...)}
	if sshd != nil {
		objs = append(objs, termSecret(sshd))
	}
	st.testEnv = newEnvWith(t, envConfig{opts: opts}, objs...)
	st.srv.terminalLimits = terminalLimits{
		first: 2 * time.Second, read: 2 * time.Second, write: 2 * time.Second, login: 2 * time.Second,
		look: 20 * time.Millisecond, live: 50 * time.Millisecond, alive: time.Hour, clock: 10 * time.Millisecond,
		drain: time.Second, parting: 500 * time.Millisecond, stop: 5 * time.Second,
	}
	return st
}

// listen starts it, on a port of its own.
func (st *site) listen() *site {
	st.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		st.t.Fatal(err)
	}
	st.addr = ln.Addr().String()
	if st.narrow {
		ln = narrowListener{ln}
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := st.srv.httpServer(ctx)
	st.stop = cancel
	go func() {
		defer close(st.stopped)
		defer st.srv.waitForTerminals()
		go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
		_ = srv.Serve(ln)
		<-ctx.Done()
	}()
	st.t.Cleanup(func() {
		cancel()
		<-st.stopped
	})
	return st
}

// narrowListener takes connections that take 64 KiB from meshi and nothing after
// that, as when a page far away reads nothing and the kernel holds no more for it.
type narrowListener struct{ net.Listener }

func (l narrowListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &narrowConn{blockedConn: blockedConn{Conn: conn, closed: make(chan struct{})}, takes: 64 << 10}, nil
}

type narrowConn struct {
	blockedConn
	takes int
}

func (c *narrowConn) Write(b []byte) (int, error) {
	if c.takes -= len(b); c.takes < 0 {
		c.blocked.Store(true)
	}
	return c.blockedConn.Write(b)
}

// blockedConn is a connection that takes nothing more from meshi once it is blocked.
type blockedConn struct {
	net.Conn
	blocked atomic.Bool
	closed  chan struct{}
	once    sync.Once
}

func (c *blockedConn) Write(b []byte) (int, error) {
	if c.blocked.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(b)
}

func (c *blockedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// page is a person's page with a terminal on it.
type page struct {
	t  *testing.T
	ws *websocket.Conn
	// messages gets what is no output; closed is closed at the connection's end.
	messages chan map[string]any
	closed   chan struct{}

	mu     sync.Mutex
	output bytes.Buffer
	// silent says that the page does not tell what it has drawn.
	silent bool
}

const termPath = "/api/v1/hosts/default/robot-main-2345678/terminal"

// dial opens the WebSocket of a session; the answer is that of a refused handshake.
func (st *site) dialPage(session string, header http.Header) (*page, *http.Response, error) {
	st.t.Helper()
	if header == nil {
		header = http.Header{"Origin": {termOrigin}}
	}
	if session != "" {
		header.Set(sessionHeader, session)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	opts := &websocket.DialOptions{HTTPHeader: header}
	ws, res, err := websocket.Dial(ctx, "ws://"+st.addr+termPath, opts)
	if err != nil {
		return nil, res, err
	}
	ws.SetReadLimit(1 << 20)
	p := &page{t: st.t, ws: ws, messages: make(chan map[string]any, 64), closed: make(chan struct{})}
	st.t.Cleanup(func() { _ = ws.CloseNow() })
	return p, res, nil
}

// enter opens the page of a session, without its first message.
func (st *site) enter(session string) *page {
	st.t.Helper()
	p, _, err := st.dialPage(session, nil)
	if err != nil {
		st.t.Fatal(err)
	}
	go p.read()
	return p
}

func (p *page) read() {
	defer close(p.closed)
	for {
		kind, data, err := p.ws.Read(context.Background())
		if err != nil {
			return
		}
		if kind == websocket.MessageBinary {
			p.mu.Lock()
			p.output.Write(data)
			silent := p.silent
			p.mu.Unlock()
			if !silent {
				p.send(map[string]any{"type": "shown", "bytes": len(data)})
			}
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			p.t.Errorf("a message that is no JSON: %q", data)
			return
		}
		p.messages <- m
	}
}

func (p *page) send(message any) {
	data, err := json.Marshal(message)
	if err != nil {
		p.t.Error(err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = p.ws.Write(ctx, websocket.MessageText, data)
}

func (p *page) typed(text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = p.ws.Write(ctx, websocket.MessageBinary, []byte(text))
}

// next is the next message of meshi.
func (p *page) next() map[string]any {
	p.t.Helper()
	select {
	case m := <-p.messages:
		return m
	case <-time.After(15 * time.Second):
		buf := make([]byte, 1<<20)
		p.t.Fatalf("no message\n%s", buf[:runtime.Stack(buf, true)])
	}
	return nil
}

// ended waits for the last message, checks its reason and problem, and that the
// connection ends then.
func (p *page) ended(reason, problem string, parts ...string) map[string]any {
	p.t.Helper()
	m := p.next()
	for end := time.Now().Add(15 * time.Second); m["type"] == "typed" && time.Now().Before(end); {
		m = p.next()
	}
	got, _ := m["problem"].(string)
	if m["type"] != "ended" || m["reason"] != reason || got != problem {
		p.t.Fatalf("got %v, want the end %s %s", m, reason, problem)
	}
	for _, part := range parts {
		if text, _ := m["message"].(string); !strings.Contains(text, part) {
			p.t.Errorf("the message %q does not hold %q", text, part)
		}
	}
	select {
	case <-p.closed:
	case <-time.After(10 * time.Second):
		p.t.Fatal("the connection to the page did not end")
	}
	return m
}

// shows waits until the terminal showed text.
func (p *page) shows(text string) {
	p.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p.mu.Lock()
		got := p.output.String()
		p.mu.Unlock()
		if strings.Contains(got, text) {
			return
		}
		if time.Now().After(end) {
			p.t.Fatalf("the terminal shows %q, not %q", got, text)
		}
	}
}

// openMessage is a first message for the login that the host has, looked at now.
func (st *site) openMessage() map[string]any {
	return map[string]any{"type": "open", "ticket": goodTicket, "login": "root 22 " + st.sshd.HostKeyFingerprint(), "looked": true, "cols": 120, "rows": 40}
}

// opens opens a terminal of alice's and waits for its shell.
func (st *site) opens() *page {
	st.t.Helper()
	p := st.enter("s-alice")
	p.send(st.openMessage())
	if m := p.next(); m["type"] != "opened" {
		st.t.Fatalf("got %v, want opened", m)
	}
	return p
}

// refuses sends a first message, and checks that nothing opens.
func (st *site) refuses(message map[string]any, reason, problem string, parts ...string) map[string]any {
	st.t.Helper()
	p := st.enter("s-alice")
	p.send(message)
	return p.ended(reason, problem, parts...)
}

// nothingLeft checks that no terminal is open, none has a place in the limit, and
// that no goroutine of one runs.
func (st *site) nothingLeft() {
	st.t.Helper()
	left := ""
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		buf := make([]byte, 4<<20)
		stacks := string(buf[:runtime.Stack(buf, true)])
		st.srv.terminalPlaces.mu.Lock()
		places := st.srv.terminalPlaces.total
		st.srv.terminalPlaces.mu.Unlock()
		if left = fmt.Sprintf("%d terminals open, %d places taken", st.srv.terminalsOpen.Load(), places); left == "0 terminals open, 0 places taken" {
			if !strings.Contains(stacks, "apiserver.(*terminal)") && !strings.Contains(stacks, "x/crypto/ssh.(*Client)") {
				return
			}
			left = stacks
		}
	}
	st.t.Fatalf("something of a terminal is left: %s", left)
}

// shellEvents are the events of terminals in the audit log.
func (st *site) shellEvents() []audit.Event {
	var out []audit.Event
	for _, e := range st.audit.Events() {
		if strings.HasPrefix(e.Event, "shell.") {
			out = append(out, e)
		}
	}
	return out
}

// lastShell waits for n events of terminals, and gives back the last.
func (st *site) lastShell(n int) audit.Event {
	st.t.Helper()
	var got []audit.Event
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if got = st.shellEvents(); len(got) == n {
			return got[n-1]
		}
	}
	st.t.Fatalf("%d events of terminals, want %d: %+v", len(got), n, got)
	return audit.Event{}
}
