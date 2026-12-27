// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/testport"
)

// These tests build meshi and run it as a person does who has no
// Kubernetes: with --database, an empty home directory and nothing of a
// cluster in its environment. The ISP is a fake in this process.

// binary is the meshi that buildMeshi made.
var binary struct {
	once sync.Once
	dir  string
	err  error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if binary.dir != "" {
		_ = os.RemoveAll(binary.dir)
	}
	os.Exit(code)
}

// buildMeshi builds this package once, and returns the program's path.
func buildMeshi(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds meshi and runs it")
	}
	if runtime.GOOS == "windows" {
		t.Skip("stops meshi with signals")
	}
	binary.once.Do(func() {
		if binary.dir, binary.err = os.MkdirTemp("", "meshi-binary-"); binary.err != nil {
			return
		}
		if out, err := exec.Command("go", "build", "-o", filepath.Join(binary.dir, "meshi"), ".").CombinedOutput(); err != nil {
			binary.err = fmt.Errorf("%w: %s", err, out)
		}
	})
	if binary.err != nil {
		t.Fatalf("building meshi: %v", binary.err)
	}
	return filepath.Join(binary.dir, "meshi")
}

// localOnly are the words before a command that keep it from reaching
// anything but this machine. They exist on macOS; elsewhere nothing does.
func localOnly() []string {
	const program = "/usr/bin/sandbox-exec"
	if _, err := os.Stat(program); err != nil {
		return nil
	}
	return []string{program, "-p", `(version 1)(allow default)(deny network-outbound (remote ip))(allow network-outbound (remote ip "localhost:*"))`}
}

// meshi is a running program.
type meshi struct {
	t    *testing.T
	cmd  *exec.Cmd
	log  *lockedBuffer
	done chan error
	// ended is set once wait has the result of done.
	ended bool
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// start runs meshi with only env as its environment, and with a umask
// that takes no right away from anybody. When env names no home directory
// it gets an empty one: without any, meshi would ask the system for the
// tester's, and read the clusters in it.
func start(t *testing.T, env []string, args ...string) *meshi {
	t.Helper()
	line := slices.Concat(localOnly(), []string{"/bin/sh", "-c", `umask 000; exec "$0" "$@"`, buildMeshi(t)}, args)
	m := &meshi{t: t, cmd: exec.Command(line[0], line[1:]...), log: &lockedBuffer{}, done: make(chan error, 1)}
	m.cmd.Env = append([]string{"HOME=" + t.TempDir()}, env...) // the last one counts
	m.cmd.Stdout, m.cmd.Stderr, m.cmd.Dir = m.log, m.log, t.TempDir()
	if err := m.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { m.done <- m.cmd.Wait() }()
	t.Cleanup(func() {
		if !m.ended {
			_ = m.cmd.Process.Kill()
			<-m.done
		}
		if t.Failed() {
			t.Logf("the log of meshi %s:\n%s", strings.Join(args, " "), m.log)
		}
	})
	return m
}

// wait waits for the end of the program and returns its exit code, -1 for
// one that a signal ended.
func (m *meshi) wait() int {
	m.t.Helper()
	select {
	case <-m.done:
		m.ended = true
	case <-time.After(40 * time.Second):
		m.t.Fatal("meshi did not end")
	}
	return m.cmd.ProcessState.ExitCode()
}

// stop ends meshi as a service manager does.
func (m *meshi) stop() {
	m.t.Helper()
	if err := m.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		m.t.Fatal(err)
	}
	if code := m.wait(); code != 0 {
		m.t.Errorf("after SIGTERM meshi ended with the code %d:\n%s", code, m.log)
	}
}

// waitFor calls check until it returns nil.
func waitFor(t *testing.T, what string, check func() error) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

// site is one installation: its directory, its addresses, and everything
// secret that the test knows of it.
type site struct {
	t                    *testing.T
	home, dir            string
	api, health, metrics string // addresses
	secrets              map[string]string
	logs                 []*lockedBuffer
	// pages are the values of the browsers' pages beside their cookies.
	pages map[*http.Client]string
}

func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{t: t, home: t.TempDir(), dir: shortDir(t), secrets: map[string]string{}, pages: map[*http.Client]string{}}
	s.api, s.health, s.metrics = testport.Addr(t), testport.Addr(t), testport.Addr(t)
	return s
}

// shortDir is a directory whose name leaves room for that of a socket,
// which t.TempDir does not for a test with a long name.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "m")
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (s *site) file(name string) string { return filepath.Join(s.dir, name) }

func (s *site) args(more ...string) []string {
	return append([]string{"--database=sqlite:" + s.file("meshi.db"),
		"--api-bind-address=" + s.api, "--health-probe-bind-address=" + s.health, "--metrics-bind-address=" + s.metrics,
		// Nothing answers there: meshi must start without ump's storage.
		"--ump-storage=http://127.0.0.1:9"}, more...)
}

// withTokens starts a new meshi with the shared tokens, which are the way in
// for the tests of everything but the sign-in (signin_test.go).
const withTokens = "--sign-in=token"

// start starts meshi on the site, and returns when it is ready.
func (s *site) start(env []string, more ...string) *meshi {
	s.t.Helper()
	m := start(s.t, append([]string{"HOME=" + s.home}, env...), s.args(more...)...)
	s.logs = append(s.logs, m.log)
	waitFor(s.t, "the word that meshi is ready", func() error {
		if !strings.Contains(m.log.String(), "meshi is ready: ") {
			return fmt.Errorf("the log is\n%s", m.log)
		}
		return nil
	})
	for _, port := range []string{s.health, s.api} {
		if code, body := s.do(http.DefaultClient, http.MethodGet, "http://"+port+"/readyz", nil); code != http.StatusOK || body != "ok" {
			s.t.Fatalf("readiness, %s: %d %s", port, code, body)
		}
	}
	return m
}

// do sends a request, and returns the status and the body. A path alone
// is one of the API, asked with the admin token unless c has cookies.
func (s *site) do(c *http.Client, method, target string, body any) (int, string) {
	s.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	api := strings.HasPrefix(target, "/")
	if api {
		target = "http://" + s.api + target
	}
	req, err := http.NewRequest(method, target, bytes.NewReader(data))
	if err != nil {
		s.t.Fatal(err)
	}
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(apiserver.CSRFHeader, "1")
	}
	if api && c.Jar == nil {
		req.Header.Set("Authorization", "Bearer "+s.secrets["the admin token"])
	}
	if v := s.pages[c]; v != "" {
		req.Header.Set(httpauth.PageHeader, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	if v := resp.Header.Get(httpauth.PageHeader); v != "" {
		s.pages[c] = v
		s.secrets[fmt.Sprintf("the value of a page %d", len(s.secrets))] = v
	}
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.StatusCode, string(answer)
}

// want sends a request of the administrator that must succeed, and reads
// the answer into v unless it is nil.
func (s *site) want(method, path string, body, v any) {
	s.t.Helper()
	code, answer := s.do(http.DefaultClient, method, path, body)
	if code < 200 || code > 299 {
		s.t.Fatalf("%s %s: %d %s", method, path, code, answer)
	}
	if v != nil {
		if err := json.Unmarshal([]byte(answer), v); err != nil {
			s.t.Fatalf("%s %s: %v in %s", method, path, err, answer)
		}
	}
}

// host is what the tests read of a host.
type host struct {
	Name, Power, ServerID string
	LastOperation         *struct{ ID, Action, State, Message string }
}

// hosts are the hosts by the ID of their server.
func (s *site) hosts() map[string]host {
	s.t.Helper()
	var list struct{ Items []host }
	s.want(http.MethodGet, "/api/v1/hosts", nil, &list)
	out := map[string]host{}
	for _, h := range list.Items {
		out[h.ServerID] = h
	}
	return out
}

// act asks for an action on a host. The request before it goes away just
// after its operation has ended; until then the API answers 409.
func (s *site) act(id int64, action string) {
	s.t.Helper()
	path := "/api/v1/hosts/default/" + s.hosts()[fmt.Sprint(id)].Name + "/actions"
	waitFor(s.t, "asking for the "+action, func() error {
		switch code, body := s.do(http.DefaultClient, http.MethodPost, path, map[string]string{"action": action}); code {
		case http.StatusAccepted:
			return nil
		case http.StatusConflict:
			return fmt.Errorf("%d %s", code, body)
		default:
			s.t.Fatalf("POST %s: %d %s", path, code, body)
			return nil
		}
	})
}

// waitOperation waits until the last operation of a host is action, in
// state.
func (s *site) waitOperation(id int64, action, state string) host {
	s.t.Helper()
	var h host
	waitFor(s.t, action+" "+state, func() error {
		h = s.hosts()[fmt.Sprint(id)]
		if o := h.LastOperation; o == nil || o.Action != action || o.State != state {
			return fmt.Errorf("the host is %+v with the operation %+v", h, o)
		}
		return nil
	})
	return h
}

// store opens the database of a meshi that does not run, for what people
// do with kubectl where there is Kubernetes.
func (s *site) store(do func(c client.Client) error) {
	s.t.Helper()
	opts := manager.DefaultOptions()
	opts.Database, opts.APIBindAddress = "sqlite:"+s.file("meshi.db"), s.api
	db, err := manager.OpenDatabase(s.t.Context(), opts)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			s.t.Error(err)
		}
	}()
	scheme, err := manager.NewScheme()
	if err != nil {
		s.t.Fatal(err)
	}
	c, err := client.New(db.Config(), client.Options{Scheme: scheme})
	if err != nil {
		s.t.Fatal(err)
	}
	if err := do(c); err != nil {
		s.t.Fatal(err)
	}
}

// checkPrivate checks that no other user has a right on what meshi made.
func (s *site) checkPrivate(when string) {
	s.t.Helper()
	var names []string
	if err := filepath.WalkDir(s.dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || path == s.dir {
			return err
		}
		st, err := e.Info()
		if err != nil {
			return err
		}
		names = append(names, strings.TrimPrefix(path, s.dir+"/"))
		want := os.FileMode(0o600)
		if e.IsDir() {
			want = 0o700
		}
		if e.Name() != "auth.yaml" && st.Mode().Perm() != want {
			s.t.Errorf("%s, %s has the mode %v", when, path, st.Mode())
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	for _, name := range []string{"meshi.db", "meshi.db.key", "meshi.db.lock", "tokens", "tokens/admin", "tokens/viewer"} {
		if !slices.Contains(names, name) {
			s.t.Errorf("%s, there is no %s (%v)", when, name, names)
		}
	}
}

// checkNoLeak looks for every secret in the files of the database, its
// backups, the logs, and what the commands have said.
func (s *site) checkNoLeak(when string) {
	s.t.Helper()
	places := map[string]string{}
	files, err := filepath.Glob(s.file("*.db*"))
	if err != nil {
		s.t.Fatal(err)
	}
	for _, f := range files {
		if st, err := os.Lstat(f); err != nil || strings.HasSuffix(f, ".key") || !st.Mode().IsRegular() { // such as the socket
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			s.t.Fatal(err)
		}
		places[filepath.Base(f)] = string(b)
	}
	for i, l := range s.logs {
		places[fmt.Sprintf("log %d", i+1)] = l.String()
	}
	for where, text := range places {
		for what, secret := range s.secrets {
			for _, form := range []string{secret, base64.StdEncoding.EncodeToString([]byte(secret))} {
				if strings.Contains(text, form) {
					s.t.Errorf("%s, %s has %s", when, where, what)
				}
			}
		}
	}
}

// gate is the fake ISP's door: while it is shut, the power requests that
// come stay there, and the ISP does not hear of them before it opens.
type gate struct {
	isp http.Handler

	mu      sync.Mutex
	open    chan struct{}   // closed when the door is open
	waiting map[string]bool // the paths of the requests before it
	passed  map[string]int
}

func (g *gate) shut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open, g.waiting, g.passed = make(chan struct{}), map[string]bool{}, map[string]int{}
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		g.mu.Lock()
		open := g.open
		if open != nil {
			g.waiting[r.URL.Path] = true
		}
		g.mu.Unlock()
		if open != nil {
			<-open
		}
		g.mu.Lock()
		if g.passed != nil {
			g.passed[r.URL.Path]++
		}
		g.mu.Unlock()
	}
	g.isp.ServeHTTP(w, r)
}

// TestStandalone is the life of a meshi without Kubernetes: the first
// start, an account and its hosts, power, an OS profile, a local user, a
// stop and a start, a kill in the middle of two operations, and what is
// there after it.
func TestStandalone(t *testing.T) {
	const providerToken, password = "planted-provider-token-4711", "planted-ssh-password-4711"
	cloud := fakehetzner.NewDefaultCloud(providerToken)
	cloud.SetActionDuration(0)
	door := &gate{isp: cloud}
	isp := httptest.NewServer(door)
	defer isp.Close()
	s := newSite(t)
	s.secrets["the ISP's token"], s.secrets["the SSH password"] = providerToken, password

	// The first start makes what is missing, and says so without a secret.
	m := s.start(nil, withTokens)
	s.checkPrivate("after the first start")
	for what, name := range map[string]string{"the admin token": "tokens/admin", "the viewer token": "tokens/viewer", "the key": "meshi.db.key"} {
		b, err := os.ReadFile(s.file(name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n") // the key file begins with a comment
		s.secrets[what] = lines[len(lines)-1]
	}
	raw, err := base64.StdEncoding.DecodeString(s.secrets["the key"])
	if err != nil || len(raw) != 32 {
		t.Fatalf("the key file has a key of %d bytes (%v)", len(raw), err)
	}
	s.secrets["the key's bytes"] = string(raw)
	for _, want := range []string{
		"open http://" + s.api + " and sign in with the admin token; it is in the file " + s.file("tokens/admin"),
		"made a new, empty database", s.file("meshi.db.key"), "Back this file up, and apart from the database",
	} {
		if !strings.Contains(m.log.String(), want) {
			t.Errorf("the log lacks %q", want)
		}
	}
	var info struct{ Role, Storage string }
	if s.want(http.MethodGet, "/api/v1/info", nil, &info); info.Role != "admin" || info.Storage != "sqlite" {
		t.Errorf("info: %+v", info)
	}
	// A second one on the same file is refused in a line.
	second := start(t, nil, s.args()...)
	if code, text := second.wait(), second.log.String(); code != 1 || strings.Count(text, "\n") != 1 || !strings.HasPrefix(text, "meshi: another meshi has the database ") {
		t.Errorf("a second meshi ended with the code %d and said %q", code, text)
	}
	s.want(http.MethodGet, "/api/v1/info", nil, &info)
	m.stop()

	// The API takes no URL of an ISP, so the account's Secret is there
	// before the account. The other settings go through the API.
	s.store(func(c client.Client) error {
		return c.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "fake-isp"},
			Data:       map[string][]byte{"token": []byte(providerToken), "url": []byte(isp.URL)},
		})
	})
	auth := s.file("auth.yaml")
	if err := os.WriteFile(auth, []byte(`apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: http://`+s.api+`
local:
  enabled: true
  bootstrap: {username: alice}
  mfa: {required: false}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The variable does what the flag does; both name the same file here.
	m = s.start([]string{"MESHI_DATABASE=sqlite:" + s.file("meshi.db")}, "--auth-config="+auth, "--acquisition-for-new-accounts=false")
	s.want(http.MethodPost, "/api/v1/accounts", map[string]any{
		"name": "cloud-main", "type": "hetzner-cloud", "existingSecret": "fake-isp",
		"inspection": map[string]any{"password": password},
	}, nil)
	waitFor(t, "the account's hosts", func() error {
		if n := len(s.hosts()); n != len(cloud.Servers()) {
			return fmt.Errorf("there are %d, want %d", n, len(cloud.Servers()))
		}
		return nil
	})
	power := func(id int64) string {
		server, _ := cloud.Server(id)
		return server.Status
	}
	const web, api = fakehetzner.CloudWebFSN, fakehetzner.CloudAPI
	for _, c := range []struct{ action, status string }{{"power-off", "off"}, {"power-on", "running"}} {
		s.act(web, c.action)
		s.waitOperation(web, c.action, "Succeeded")
		if got := power(web); got != c.status {
			t.Errorf("after the %s the server is %s", c.action, got)
		}
	}
	// A profile of one's own, checked, changed, and one deleted again.
	const first, profile = "os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n", "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"
	s.want(http.MethodPost, "/api/v1/osprofiles?dryRun=true", map[string]string{"name": "web", "yaml": first}, nil)
	s.want(http.MethodPost, "/api/v1/osprofiles", map[string]string{"name": "web", "yaml": first}, nil)
	s.want(http.MethodPost, "/api/v1/osprofiles", map[string]string{"name": "other", "yaml": first}, nil)
	s.want(http.MethodPatch, "/api/v1/osprofiles/default/web", map[string]string{"yaml": profile}, nil)
	s.want(http.MethodDelete, "/api/v1/osprofiles/default/other", nil, nil)
	var catalogue struct{ Error string }
	if s.want(http.MethodGet, "/api/v1/osprofile-catalogue", nil, &catalogue); catalogue.Error == "" {
		t.Error("without ump's storage the published profiles have no error")
	}
	s.secrets["the one-time password"] = strings.TrimSpace(s.must("", "user", "initial-password"))
	m.stop()
	m = s.start(nil, "--auth-config="+auth)
	s.checkAll(profile)
	alice := s.browser()
	const own = "Planted-Passphrase-4711"
	s.secrets["alice's password"] = own
	s.signIn(alice, s.secrets["the one-time password"], "password-change")
	if code, body := s.do(alice, http.MethodPost, "/api/v1/auth/login/password-change", map[string]string{"newPassword": own}); code != http.StatusOK || !strings.Contains(body, `"next":"done"`) {
		t.Fatalf("a password of one's own: %d %s", code, body)
	}
	if code, body := s.do(alice, http.MethodGet, "/api/v1/session", nil); code != http.StatusOK || !strings.Contains(body, `"user:alice"`) {
		t.Errorf("alice's session: %d %s", code, body)
	}

	// Killed while the ISP has not answered: one operation may run again,
	// the other one may not (docs/design.md, "Host controller").
	door.shut()
	s.act(web, "power-off")
	s.act(api, "reset")
	waitFor(t, "both operations at the ISP", func() error {
		door.mu.Lock()
		defer door.mu.Unlock()
		if len(door.waiting) != 2 {
			return fmt.Errorf("there are %v", door.waiting)
		}
		return nil
	})
	if err := m.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.wait()
	s.checkPrivate("after the kill")
	s.checkNoLeak("after the kill")
	// The ISP gets the requests of the dead meshi late, as it may happen.
	door.mu.Lock()
	passed, open := door.passed, door.open
	door.open = nil
	door.mu.Unlock()
	close(open)
	waitFor(t, "the late requests", func() error {
		door.mu.Lock()
		defer door.mu.Unlock()
		if len(passed) != 2 {
			return fmt.Errorf("there are %v", passed)
		}
		return nil
	})

	m = s.start(nil, "--auth-config="+auth)
	if h := s.waitOperation(web, "power-off", "Succeeded"); power(web) != "off" {
		t.Errorf("the server is %s, and the host %+v", power(web), h)
	}
	if h := s.waitOperation(api, "reset", "Failed"); !strings.HasPrefix(h.LastOperation.Message, "interrupted: meshi stopped") {
		t.Errorf("the interrupted reset ended with %q", h.LastOperation.Message)
	}
	door.mu.Lock()
	for path, n := range passed {
		if strings.HasSuffix(path, "/reset") && n != 1 {
			t.Errorf("the ISP got the reset %d times", n)
		}
	}
	door.mu.Unlock()
	s.checkAll(profile)
	// The session of before the kill, and a new one.
	if code, body := s.do(alice, http.MethodGet, "/api/v1/hosts", nil); code != http.StatusOK {
		t.Errorf("alice's session after the kill: %d %s", code, body)
	}
	s.signIn(s.browser(), own, "done")
	// A backup while meshi runs and writes.
	s.must("", "database", "backup", s.file("backup.db"))
	s.act(web, "power-on")
	s.waitOperation(web, "power-on", "Succeeded")
	s.checkNoLeak("at the end, with meshi running")
	m.stop()
	s.checkPrivate("at the end")
	s.checkNoLeak("at the end")
	if left, err := os.ReadDir(s.home); err != nil || len(left) != 0 {
		t.Errorf("the home directory has %v (%v)", left, err)
	}

	// The backup of docs/install.md, in another place: the database alone
	// is refused, and with its key and the tokens it is this meshi again,
	// as it was then.
	from := s.dir
	s.dir = shortDir(t)
	code, out, text := s.command("", "database", "restore", filepath.Join(from, "backup.db"))
	if code != 1 || out != "" || strings.Count(text, "\n") != 1 || !strings.Contains(text, "key") {
		t.Errorf("without its key, the code is %d and the message %q", code, text)
	}
	for _, name := range []string{"meshi.db", "meshi.db.key"} {
		if _, err := os.Stat(s.file(name)); !os.IsNotExist(err) {
			t.Errorf("after the refusal there is a new %s (%v)", name, err)
		}
	}
	copyFile(t, filepath.Join(from, "meshi.db.key"), s.file("meshi.db.key"))
	if err := os.Mkdir(s.file("tokens"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"admin", "viewer"} {
		copyFile(t, filepath.Join(from, "tokens", role), s.file("tokens/"+role))
	}
	s.must("", "database", "restore", filepath.Join(from, "backup.db"))
	m = s.start(nil, "--auth-config="+auth)
	s.checkAll(profile)
	s.checkPrivate("after the restore")
	if o := s.hosts()[fmt.Sprint(web)].LastOperation; o == nil || o.Action != "power-off" {
		t.Errorf("the last operation is not the one of before the backup: %+v", o)
	}
	s.act(web, "reboot") // which needs the ISP's token
	s.waitOperation(web, "reboot", "Succeeded")
	s.signIn(s.browser(), own, "done")
	s.checkNoLeak("after the restore")
	m.stop()
}

// copyFile copies a file that only its user may read.
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// checkAll checks that the account, its hosts and the profile are there.
func (s *site) checkAll(profile string) {
	s.t.Helper()
	var account struct{ CredentialsSecret string }
	if s.want(http.MethodGet, "/api/v1/accounts/default/cloud-main", nil, &account); account.CredentialsSecret != "fake-isp" {
		s.t.Errorf("the account is %+v", account)
	}
	if n := len(s.hosts()); n != len(fakehetzner.DefaultCloud()) {
		s.t.Errorf("there are %d hosts", n)
	}
	var p struct{ YAML string }
	if s.want(http.MethodGet, "/api/v1/osprofiles/default/web", nil, &p); p.YAML != profile {
		s.t.Errorf("the profile is %+v", p)
	}
	if code, body := s.do(http.DefaultClient, http.MethodGet, "/api/v1/osprofiles/default/other", nil); code != http.StatusNotFound {
		s.t.Errorf("the deleted profile: %d %s", code, body)
	}
}

// browser is a client with cookies of its own.
func (s *site) browser() *http.Client {
	s.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return &http.Client{Jar: jar}
}

// signIn sends alice's password from a browser; next is the step that
// must follow.
func (s *site) signIn(c *http.Client, password, next string) {
	s.t.Helper()
	var code int
	var body string
	waitFor(s.t, "alice's sign-in", func() error {
		code, body = s.do(c, http.MethodPost, "/api/v1/auth/login/password", map[string]string{"username": "alice", "password": password})
		if code == http.StatusTooManyRequests { // a test is faster than a person
			return errors.New(body)
		}
		return nil
	})
	if code != http.StatusOK || !strings.Contains(body, `"next":"`+next+`"`) {
		s.t.Fatalf("alice's sign-in: %d %s", code, body)
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+s.api, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, cookie := range c.Jar.Cookies(req.URL) {
		s.secrets[fmt.Sprintf("the cookie %s %d", cookie.Name, len(s.secrets))] = cookie.Value
	}
}

// TestNoCluster: with --database, meshi does not connect to a cluster that
// its environment names in every way there is. Without it, it does: the
// trap works.
func TestNoCluster(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var connections atomic.Int32
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	s := newSite(t)
	cluster := filepath.Join(s.home, ".kube", "config")
	if err := os.Mkdir(filepath.Dir(cluster), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cluster, []byte(`apiVersion: v1
kind: Config
clusters: [{name: trap, cluster: {server: "http://`+listener.Addr().String()+`"}}]
users: [{name: trap, user: {token: placeholder}}]
contexts: [{name: trap, context: {cluster: trap, user: trap}}]
current-context: trap
`), 0o600); err != nil {
		t.Fatal(err)
	}
	address, port, _ := net.SplitHostPort(listener.Addr().String())
	env := []string{"KUBECONFIG=" + cluster, "KUBERNETES_SERVICE_HOST=" + address, "KUBERNETES_SERVICE_PORT=" + port}

	m := s.start(env, "--watch-namespaces=team-a,team-b", withTokens)
	b, err := os.ReadFile(s.file("tokens/admin"))
	if err != nil {
		t.Fatal(err)
	}
	s.secrets["the admin token"] = strings.TrimSpace(string(b))
	s.want(http.MethodPost, "/api/v1/osprofiles", map[string]string{"name": "web", "namespace": "team-b", "yaml": "os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n"}, nil)
	if code, body := s.do(http.DefaultClient, http.MethodPost, "/api/v1/osprofiles", map[string]string{"name": "web", "namespace": "team-c", "yaml": "os: ubuntu-24.04\n"}); code != http.StatusUnprocessableEntity || !strings.Contains(body, "does not watch") {
		t.Errorf("a namespace that meshi does not watch: %d %s", code, body)
	}
	m.stop()
	if n := connections.Load(); n != 0 {
		t.Errorf("meshi connected to the cluster %d times", n)
	}

	for _, env := range [][]string{{"KUBECONFIG=" + cluster}, {"HOME=" + s.home}} {
		connections.Store(0)
		without := start(t, env, "--api-bind-address="+s.api, "--health-probe-bind-address=0", "--metrics-bind-address=0", "--ump-storage=http://127.0.0.1:9")
		waitFor(t, "a connection without --database", func() error {
			if connections.Load() == 0 {
				return fmt.Errorf("there is none; the log is\n%s", without.log)
			}
			return nil
		})
		_ = without.cmd.Process.Kill()
		without.wait()
	}
}

// TestStartErrors: each is one line that names the place and what to do,
// and the exit code says that it was no good.
func TestStartErrors(t *testing.T) {
	dir, here := t.TempDir(), "--api-bind-address="+testport.Addr(t)
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	letter, key := filepath.Join(dir, "letter"), filepath.Join(dir, "wrong.key")
	for file, text := range map[string]string{letter: "This is a letter, and nothing of meshi's.", key: "cGxhbnRlZC1rZXk="} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--database="}, 2, `^meshi: --database is empty: write sqlite:<file> or postgres://<role>@<host>/<database>, or leave the flag out`},
		{[]string{"--database=sqlite:" + filepath.Join(dir, "missing", "meshi.db")}, 1, `^meshi: the directory \S+/missing of the database does not exist: make it, `},
		{[]string{"--database=sqlite:" + dir}, 1, `^meshi: opening the database \S+: it is a directory: name a file in it`},
		{[]string{"--database=sqlite:" + letter, here}, 1, `^meshi: opening the database \S+/letter: .*not a database.*: name the database of a meshi, or a file that does not exist yet`},
		{[]string{"--database=sqlite:" + filepath.Join(dir, "meshi.db"), "--database-key-file=" + key, here}, 1, `^meshi: the database's key file: \S+/wrong.key, line 1: .*: name the key file of this database, or put it back`},
		{[]string{"--database=sqlite:" + filepath.Join(dir, "meshi.db"), "--api-bind-address=127.0.0.1"}, 2, `^meshi: --api-bind-address: address 127.0.0.1: missing port in address: write it with a port, as in 127.0.0.1:8080`},
		{[]string{"--database=sqlite:" + filepath.Join(dir, "meshi.db"), "--api-bind-address=" + other.Addr().String()}, 1, `^meshi: the API and the UI \(--api-bind-address\): listen tcp \S+: bind: address already in use`},
		{[]string{"--database=mysql://meshi:planted@db.example.com/meshi"}, 2, `^meshi: --database must be sqlite:<file>`},
		{[]string{"--database=sqlite:meshi.db", "--kubeconfig=x"}, 2, `^meshi: --kubeconfig does not go with --database`},
		{[]string{"--database=sqlite:meshi.db", "--leader-elect"}, 2, `^meshi: --leader-elect does not go with --database`},
	} {
		m := start(t, nil, c.args...)
		code, text := m.wait(), m.log.String()
		if code != c.code || strings.Count(text, "\n") != 1 || !regexp.MustCompile(c.want).MatchString(text) {
			t.Errorf("%v: the code %d and %q, want %d and %s", c.args, code, text, c.code, c.want)
		}
		if strings.Contains(text, "planted") || strings.Contains(text, "cGxhbnRlZC1rZXk=") {
			t.Errorf("%v: the message has a secret: %s", c.args, text)
		}
	}
}

// TestStopWhileOpening: who stops meshi before its database is open gets
// what they asked for, and no error. The next start is as any other.
func TestStopWhileOpening(t *testing.T) {
	opts := manager.DefaultOptions()
	opts.Database, opts.APIBindAddress = "sqlite:"+filepath.Join(t.TempDir(), "meshi.db"), testport.Addr(t)
	stopped, stop := context.WithCancel(t.Context())
	stop()
	var out bytes.Buffer
	if code := runOnDatabase(stopped, opts, logr.Discard(), &out); code != 0 || out.Len() != 0 {
		t.Errorf("the code is %d, and meshi said %q", code, &out)
	}
	db, err := manager.OpenDatabase(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
	opts.Database = "sqlite:" + t.TempDir()
	if code := runOnDatabase(t.Context(), opts, logr.Discard(), &out); code != 1 || !strings.HasPrefix(out.String(), "meshi: opening the database ") {
		t.Errorf("without a stop, the code is %d, and meshi said %q", code, &out)
	}
}
