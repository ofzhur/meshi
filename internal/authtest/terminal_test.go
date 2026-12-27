// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-logr/logr"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/idp/oidctest"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// shellPage is a page with a terminal on a host.
type shellPage struct {
	b    *browser
	ws   *websocket.Conn
	msgs chan map[string]any

	mu    sync.Mutex
	shown strings.Builder
}

// terminal opens a terminal on host (its address in the API) through replica r, on
// the login that the host has, looked at now. Its first answer waits in msgs.
func (b *browser) terminal(r *replica, host, login string) *shellPage {
	b.t.Helper()
	target := mustURL(b.t, r.api+host+"/terminal")
	header := http.Header{"Origin": {r.api}}
	req := &http.Request{Header: header}
	for _, c := range b.jar.Cookies(&url.URL{Scheme: "http", Host: target.Host, Path: target.Path}) {
		req.AddCookie(c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ws, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(target.String(), "http"), &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		b.t.Fatalf("a terminal on %s: %v (%v)", r.name, err, res)
	}
	b.t.Cleanup(func() { _ = ws.CloseNow() })
	p := &shellPage{b: b, ws: ws, msgs: make(chan map[string]any, 16)}
	go p.read()
	p.send(map[string]any{"type": "open", "page": b.pageValue(), "ticket": b.factorTicket(), "login": login, "looked": true, "cols": 100, "rows": 30})
	return p
}

func (p *shellPage) read() {
	defer close(p.msgs)
	for {
		kind, data, err := p.ws.Read(context.Background())
		if err != nil {
			return
		}
		if kind == websocket.MessageBinary {
			p.mu.Lock()
			p.shown.Write(data)
			p.mu.Unlock()
			p.send(map[string]any{"type": "shown", "bytes": len(data)})
			continue
		}
		p.b.in.record("a message of a terminal " + string(data))
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		p.msgs <- m
	}
}

func (p *shellPage) send(m map[string]any) {
	data, _ := json.Marshal(m)
	_ = p.ws.Write(context.Background(), websocket.MessageText, data)
}

// next is the next message, and expects its type.
func (p *shellPage) next(kind string) map[string]any {
	p.b.t.Helper()
	select {
	case m := <-p.msgs:
		if m["type"] != kind {
			p.b.t.Fatalf("got %v, want %s", m, kind)
		}
		return m
	case <-time.After(time.Minute):
		p.b.t.Fatalf("no message %s", kind)
	}
	return nil
}

// echoes types text and waits until the terminal shows it.
func (p *shellPage) echoes(text string) {
	p.b.t.Helper()
	if err := p.ws.Write(context.Background(), websocket.MessageBinary, []byte(text+"\r")); err != nil {
		p.b.t.Fatal(err)
	}
	eventually(p.b.t, "what was typed shows", 30*time.Second, func() error {
		p.mu.Lock()
		defer p.mu.Unlock()
		if !strings.Contains(p.shown.String(), text) {
			return fmt.Errorf("the terminal shows %d bytes without it", p.shown.Len())
		}
		return nil
	})
}

// shellServer is a server at a cloud, behind which an SSH server gives a shell to
// whoever knows its password.
type shellServer struct {
	in              *installation
	sshd            *inspecttest.Server
	token, password string
	// name is that of its host, host the host's address in the API, and login what
	// a page says that it has seen of the login.
	name, host, login string
}

// shellServer starts one, for the replicas that start after it.
func (in *installation) shellServer() *shellServer {
	in.t.Helper()
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		in.t.Fatal(err)
	}
	in.t.Cleanup(func() { _ = sshd.Close() })
	name := v1alpha1.HostName("with-shell", "52000071")
	s := &shellServer{
		in: in, sshd: sshd, token: in.sentinel("cloud token", "cloud-token"), password: in.sentinel("the server's password", "server-password"),
		name: name, host: "/api/v1/hosts/" + in.inv[0] + "/" + name, login: "root 22 " + sshd.HostKeyFingerprint(),
	}
	in.secret("the server's password in base64", base64.StdEncoding.EncodeToString([]byte(s.password)))
	sshd.SetPassword(s.password)
	sshd.SetShell(&inspecttest.Shell{})
	in.fakeCloudWith(fakehetzner.NewCloud(s.token, []fakehetzner.CloudServer{{
		ID: 52000071, Name: "with-shell", Type: "cpx31", Location: "nbg1", IPv4: "203.0.113.71", IPv6Net: "2001:db8:c2:7::/64", Image: "ubuntu-24.04",
	}}))
	return s
}

// dial is the way of a replica to its servers.
func (s *shellServer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if addr != "203.0.113.71:22" {
		return nil, fmt.Errorf("a test connects to %s", addr)
	}
	return new(net.Dialer).DialContext(ctx, network, s.sshd.Addr)
}

// add adds its account through replica r, and gives its host the login.
func (s *shellServer) add(r *replica) {
	t := s.in.t
	t.Helper()
	expect(t, s.in.bearer(r, s.in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": s.in.inv[0], "name": "with-shell", "type": "hetzner-cloud", "credentials": map[string]string{"token": s.token}, "acquisition": map[string]any{"enabled": false},
	}), http.StatusCreated)
	eventually(t, "the host's login set", time.Minute, func() error {
		if got := s.in.bearer(r, s.in.adminToken, http.MethodPut, s.host+"/login", map[string]any{"auth": "Password", "password": s.password, "hostKey": s.sshd.HostKeyFingerprint()}); got.code != http.StatusOK {
			return fmt.Errorf("%v", got)
		}
		return nil
	})
}

// sees waits until replica r has the login of the host.
func (s *shellServer) sees(b *browser, r *replica) {
	t := s.in.t
	t.Helper()
	eventually(t, "the host's login on replica "+r.name, 30*time.Second, func() error {
		var h struct{ SSH struct{ Login, Whose string } }
		expect(t, b.get(r, s.host), http.StatusOK).decode(t, &h)
		if h.SSH.Login != s.login || h.SSH.Whose != "host" {
			return fmt.Errorf("%+v", h.SSH)
		}
		return nil
	})
}

const terminalConfig = `publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
terminal: {enabled: %t}
local: {enabled: true}
identityProviders:
  - id: corp
    displayName: Example Corp
    oidc: {issuer: %q, restrictedByProvider: true}
    clientID: %s
    clientSecretRef: {name: corp-oidc, key: clientSecret}
roleBindings:
  - name: corp-admins
    role: admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-admins}]
  - name: corp-user-admins
    role: user-admin
    namespaces: ["*"]
    subjects: [{kind: Group, provider: corp, name: meshi-admins}]
`

// TestTerminals runs two replicas of a meshi and a server with SSH. Without the
// setting there is no terminal. Once auth.yaml has it, without a restart, whoever
// signed in with an app opens one, on the replica that leads and on the other, with
// the ticket that either gave; a role that is taken away ends it, and so does a
// replica that stops, and the audit log says so. Whoever cannot prove a second
// factor lets nobody in any more. What was typed and shown, the ticket and the
// login's password are nowhere.
func TestTerminals(t *testing.T) {
	needEnv(t)
	t.Parallel()
	ctx := context.Background()
	in := newInstallation(t, "terminals")
	corpSecret := in.sentinel("client secret of corp", "corp-secret")
	corp := oidctest.Start(t, oidctest.Options{Identities: oidctest.People(oidctest.Generic), TokenPrefix: "MESHI-LEAK-corp-", ClientSecret: corpSecret})
	t.Cleanup(func() { in.secret("a code or token of corp", corp.IssuedSecrets()...) })
	in.createSecret("corp-oidc", map[string]string{"clientSecret": corpSecret})
	configure := func(terminals bool) {
		in.writeConfig(fmt.Sprintf(terminalConfig, terminals, corp.Issuer(), corp.ClientID()))
	}
	configure(false)

	server := in.shellServer()
	dials := func(o *manager.Options) {
		*o = o.WithTesting(manager.Testing{
			SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: cheapHash, Dial: server.dial,
		})
	}
	a, b := in.startReplica("a", dials), in.startReplica("b", dials)
	a.waitSessions()
	b.waitSessions()
	both := []*replica{a, b}

	server.add(a)
	host, login := server.host, server.login

	t.Log("off: no route, and somebody without a second factor that meshi can check makes an administrator")
	alice := in.browser("alice")
	alice.mustProviderSignIn(a, a, "corp", corp.Authorize, "alice")
	tara := alice.createUser(a, "tara")
	alice.bind(a, "tara-admin", "admin", []string{"*"}, userSubject("tara"))
	alice.bind(a, "tara-user-admin", "user-admin", []string{"*"}, userSubject("tara"))
	alice.seen(b, "tara", "with a password", func(u apiUser) bool { return u.PasswordMustChange })
	page := in.browser("tara")
	page.localSignIn(b, tara)
	terminalOn := func(r *replica) bool {
		var info struct{ Terminal bool }
		expect(t, page.get(r, "/api/v1/info"), http.StatusOK).decode(t, &info)
		return info.Terminal
	}
	for _, r := range both {
		expectError(t, page.get(r, host+"/terminal"), http.StatusNotFound, "not_found", "")
		if terminalOn(r) {
			t.Errorf("replica %s says that there are terminals", r.name)
		}
	}

	t.Log("on: the page that shows no second factor lets nobody in any more, and an app does")
	configure(true)
	for _, r := range both {
		eventually(t, "terminals on replica "+r.name, 30*time.Second, func() error {
			if !terminalOn(r) {
				return fmt.Errorf("they are off")
			}
			return nil
		})
		in.waitLog("terminals on hosts are on (terminal.enabled)")
		expectError(t, alice.post(r, "/api/v1/users", map[string]string{"name": "mallory"}), http.StatusForbidden, "second_factor_unavailable", "no_max_auth_age")
	}
	expect(t, page.do(a, call{method: http.MethodPost, path: "/api/v1/users", body: map[string]string{"name": "peter"}, oneTime: true}), http.StatusCreated)
	expectError(t, page.get(a, host+"/terminal"), http.StatusUpgradeRequired, "bad_request", "")

	t.Log("a shared token opens none, and one that is wrong writes no event of its own each time")
	expectError(t, in.bearer(a, in.adminToken, http.MethodGet, host+"/terminal", nil), http.StatusForbidden, "forbidden", "")
	for range 30 {
		expectError(t, in.bearer(a, "nobody", http.MethodGet, host+"/terminal", nil), http.StatusUnauthorized, "invalid_token", "")
	}
	events := map[string]int{}
	for _, e := range a.auditEvents() {
		if path := e.Details["path"]; e.Event == audit.TokenFailure || e.Event == audit.AccessDenied && path == host+"/terminal" {
			events[e.Event+" "+e.Actor.Name]++
		}
	}
	// ten a minute, and one that counts the others: a minute may begin among them
	if n := events["auth.token.failure anonymous"]; events["access.denied token:admin"] != 1 || events["access.denied anonymous"] != 0 || n < 10 || n > 21 {
		t.Errorf("the events are %v", events)
	}

	t.Log("a terminal on each replica")
	typed := in.sentinel("what was typed", "typed")
	pages := map[string]*shellPage{}
	for _, r := range both {
		server.sees(page, r)
		p := page.terminal(r, host, login)
		p.next("opened")
		p.echoes(typed)
		pages[r.name] = p
	}
	in.waitEvent("shell.opened", func(e audit.Event) bool {
		return e.Event == audit.ShellOpened && e.Outcome == audit.Success && e.Actor.Name == "user:tara" && e.Actor.SessionID == page.sessionName() &&
			e.Details["with"] == "password" && e.Details["login"] == "host" && e.Details["factor"] == "code" && e.Details["looked"] == "now"
	})

	t.Log("the replica that stops ends its own, and says so before it is gone")
	a.stop()
	if m := pages["a"].next("ended"); m["reason"] != "stopping" {
		t.Errorf("got %v", m)
	}
	closed := 0
	for _, e := range a.auditEvents() {
		if e.Event == audit.ShellClosed && e.Reason == "stopping" {
			closed++
		}
	}
	if closed != 1 {
		t.Errorf("replica a stopped, and its audit log has %d ends of terminals, want 1", closed)
	}
	pages["b"].echoes("still here")

	t.Log("a role that is taken away with kubectl ends the other")
	if err := in.client.Delete(ctx, &authv1alpha1.MeshiRoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: "tara-admin"}}); err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	if m := pages["b"].next("ended"); m["reason"] != "not-allowed" || time.Since(since) > 20*time.Second {
		t.Errorf("after %s: %v", time.Since(since), m)
	}
	in.waitEvent("shell.closed", isEvent(audit.ShellClosed, "not-allowed"))

	var h v1alpha1.MeshiHost
	if err := in.client.Get(ctx, client.ObjectKey{Namespace: in.inv[0], Name: server.name}, &h); err != nil {
		t.Fatal(err)
	}
	terminals := 0
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryTerminal && e.By == "user:tara" {
			terminals++
		}
	}
	if terminals != 2 || h.Annotations[v1alpha1.AnnotationTerminalLogin] != login {
		t.Errorf("%d terminals in the history, and the host remembers %q", terminals, h.Annotations[v1alpha1.AnnotationTerminalLogin])
	}
	if got := len(server.sshd.Shells()); got != 2 {
		t.Errorf("%d shells on the server, want 2", got)
	}
	in.checkDatabase(v1alpha1.HostLoginSecretName(server.name))
}

// TestTerminalsApart runs two meshis on one PostgreSQL database, each with a store of
// its own, as on two machines. A role that is taken away through one of them ends
// the terminal on the other. When the leader loses the lead it ends all of a sudden,
// and its terminal with it: the page learns it, and the audit log has it. The terminal
// on the other one goes on, and the host has each of them once in its history.
func TestTerminalsApart(t *testing.T) {
	if testenv.Database() != testenv.Postgres {
		t.Skip("only one process at a time has a database file open")
	}
	t.Parallel()
	ctx := context.Background()
	opens := sharedDatabase(t)
	own := opens("the test")
	t.Cleanup(func() {
		if err := own.Close(); err != nil {
			t.Error(err)
		}
	})
	c, err := client.New(own.Config(), client.Options{Scheme: testClient.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	in := newInstallationOn(t, own.Config(), c, "apart")
	in.opens = opens
	in.writeConfig(`publicURL: {{publicURL}}
throttle: {failuresPerAddress: 1000}
terminal: {enabled: true}
local:
  enabled: true
  bootstrap: {username: admin}
`)
	server := in.shellServer()
	exited := make(chan struct{}, 1)
	start := func(name string) *replica {
		r := in.startReplica(name, func(o *manager.Options) {
			*o = o.WithTesting(manager.Testing{
				SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: cheapHash, Dial: server.dial,
				Exit: func(int) { exited <- struct{}{} },
			})
		})
		r.waitSessions()
		return r
	}
	a := start("a")
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Namespace: manager.DatabaseSystemNamespace, Name: manager.LeaderElectionID}}
	eventually(t, "the lead of a", time.Minute, func() error { return c.Get(ctx, client.ObjectKeyFromObject(lease), lease) })
	b := start("b")
	server.add(a)

	root := in.browser("admin")
	root.localSignIn(a, in.bootstrapUser())
	tara := root.createUser(a, "tara")
	root.bind(a, "tara-admin", "admin", []string{"*"}, userSubject("tara"))
	root.seen(b, "tara", "with a password", func(u apiUser) bool { return u.PasswordMustChange })
	page := in.browser("tara")
	page.localSignIn(b, tara)
	opened := func(who *browser, r *replica) *shellPage {
		t.Helper()
		server.sees(who, r)
		p := who.terminal(r, server.host, server.login)
		p.next("opened")
		p.echoes("anybody there")
		return p
	}
	onLeader, onOther, withdrawn := opened(root, a), opened(root, b), opened(page, b)

	expect(t, root.do(a, call{method: http.MethodDelete, path: "/api/v1/rolebindings/tara-admin"}), http.StatusNoContent)
	since := time.Now()
	if m := withdrawn.next("ended"); m["reason"] != "not-allowed" || time.Since(since) > 20*time.Second {
		t.Errorf("after %s: %v", time.Since(since), m)
	}

	if err := c.Patch(ctx, lease, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"holderIdentity":"","leaseDurationSeconds":1}}`))); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(2 * time.Minute):
		t.Fatal("the leader that has lost the lead does not end")
	}
	// a is still there, as this is a test, and it has not been told to stop.
	if m := onLeader.next("ended"); m["reason"] != "stopping" {
		t.Errorf("got %v", m)
	}
	eventually(t, "the end of its terminal in the audit log", 30*time.Second, func() error {
		for _, e := range a.auditEvents() {
			if e.Event == audit.ShellClosed && e.Reason == "stopping" {
				return nil
			}
		}
		return errors.New("it is not there")
	})
	a.stop()
	onOther.echoes("still here")

	var h v1alpha1.MeshiHost
	if err := c.Get(ctx, client.ObjectKey{Namespace: in.inv[0], Name: server.name}, &h); err != nil {
		t.Fatal(err)
	}
	by := map[string]int{}
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryTerminal {
			by[e.By]++
		}
	}
	if by["user:admin"] != 2 || by["user:tara"] != 1 || len(by) != 2 {
		t.Errorf("the terminals in the history are %v", by)
	}
}

// sharedDatabase makes a PostgreSQL database that is empty, and what opens it as one
// more process does.
func sharedDatabase(t *testing.T) func(name string) *manager.Database {
	t.Helper()
	at, drop, err := testpostgres.Create()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Error(err)
		}
	})
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(t.TempDir(), "meshi.key")
	sockets, err := os.MkdirTemp("", "m") // the path of a socket is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	return func(name string) *manager.Database {
		t.Helper()
		store, err := sqlstore.Open(t.Context(), sqlstore.Options{Postgres: testenv.Server(at), KeyFile: keys, CRDs: crds, Log: logr.Discard()})
		if err != nil {
			t.Fatal(err)
		}
		return manager.TestDatabase(store, filepath.Join(sockets, name+".db"), logr.Discard())
	}
}
