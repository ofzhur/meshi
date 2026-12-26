// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/testport"
)

// fakeReadiness has one check, which counts its runs.
func fakeReadiness(t *testing.T, check func(ctx context.Context) error) (r *readiness, runs *atomic.Int32, log *syncBuffer) {
	t.Helper()
	runs, log = &atomic.Int32{}, &syncBuffer{}
	r = newReadiness(t.Context(), nil, ctrlzap.New(ctrlzap.WriteTo(log)))
	r.checks = []readyCheck{
		{"first", func(*http.Request) error { return nil }},
		{"store", func(req *http.Request) error { runs.Add(1); return check(req.Context()) }},
	}
	return r, runs, log
}

// logged checks how often the log has each of these.
func logged(t *testing.T, log *syncBuffer, want map[string]int) {
	t.Helper()
	for text, n := range want {
		if got := strings.Count(log.String(), text); got != n {
			t.Errorf("the log has %q %d times, want %d:\n%s", text, got, n, log)
		}
	}
}

// TestReadinessOnceForMany: whoever asks at once, or soon after, gets the
// answer of one run. The log has each change once.
func TestReadinessOnceForMany(t *testing.T) {
	release, fails := make(chan struct{}), atomic.Bool{}
	r, runs, log := fakeReadiness(t, func(context.Context) error {
		<-release
		if fails.Load() {
			return errors.New("nobody can read it")
		}
		return nil
	})
	r.age, r.limit = time.Hour, time.Hour
	var all sync.WaitGroup
	for range 100 {
		all.Go(func() {
			if err := r.answer(); err != nil {
				t.Error(err)
			}
		})
	}
	close(release)
	all.Wait()
	if n := runs.Load(); n != 1 {
		t.Errorf("a hundred callers had the checks run %d times", n)
	}
	fails.Store(true)
	if err := r.answer(); err != nil || runs.Load() != 1 {
		t.Errorf("an answer that still counts: %v, after %d runs", err, runs.Load())
	}

	r.age = 0 // it does not any more
	for range 3 {
		if err := r.answer(); err == nil || err.Error() != "nobody can read it" {
			t.Errorf("a check that fails: %v", err)
		}
	}
	fails.Store(false)
	for range 3 {
		if err := r.answer(); err != nil {
			t.Errorf("a check that passes again: %v", err)
		}
	}
	if n := runs.Load(); n != 7 {
		t.Errorf("the checks ran %d times, want 7", n)
	}
	logged(t, log, map[string]int{
		`"msg":"meshi is not ready, and /readyz says so","check":"store","cause":"nobody can read it"`: 1,
		`"msg":"meshi is ready now, and /readyz says so"`:                                              1,
	})
}

// TestReadinessHangs: a check that does not come back, and does not look at
// its context, is a no in time. Nothing more is started while it hangs.
func TestReadinessHangs(t *testing.T) {
	release := make(chan struct{})
	r, runs, log := fakeReadiness(t, func(context.Context) error {
		<-release
		return nil
	})
	r.age, r.limit = 0, 200*time.Millisecond
	start := time.Now()
	for range 100 {
		if err := r.answer(); err == nil || err.Error() != "no answer within 200ms" {
			t.Fatalf("a check that hangs: %v", err)
		}
	}
	// Only the first one waits. If each did, it would be twenty seconds.
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("a hundred answers took %s", took)
	}
	if n := runs.Load(); n != 1 {
		t.Errorf("the check that hangs was started %d times", n)
	}
	close(release)
	waitFor(t, "the check that hangs no more", time.Minute, r.answer)
	logged(t, log, map[string]int{
		`"msg":"meshi is not ready, and /readyz says so","check":"store","cause":"no answer within 200ms"`: 1,
		`"msg":"meshi is ready now, and /readyz says so"`:                                                  1,
	})
}

// TestReadinessPastTheLimit: checks that passed in time stay a yes for as
// long as their answer counts, also when the limit since their start is over
// by then, as it is soon after a slow run.
func TestReadinessPastTheLimit(t *testing.T) {
	r, runs, log := fakeReadiness(t, func(context.Context) error { return nil })
	r.age, r.limit = time.Hour, time.Hour
	if err := r.answer(); err != nil {
		t.Fatal(err)
	}
	r.limit = time.Nanosecond
	for range 1000 {
		if err := r.answer(); err != nil {
			t.Fatalf("an answer that still counts: %v", err)
		}
	}
	if n := runs.Load(); n != 1 {
		t.Errorf("the checks ran %d times", n)
	}
	logged(t, log, map[string]int{`"msg"`: 0})
}

// readyServer is an API server that has its /readyz from r. before gets each
// request first.
func readyServer(t *testing.T, r *readiness, before func(*http.Request)) *httptest.Server {
	t.Helper()
	api, err := apiserver.New(apiserver.Options{Client: fake.NewClientBuilder().Build(), AuthMode: apiserver.AuthModeNone, Ready: r.answer})
	if err != nil {
		t.Fatal(err)
	}
	h := api.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		before(req)
		h.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// askReady sends a request for /readyz, and leaves the connection open.
func askReady(t *testing.T, srv *httptest.Server) *net.TCPConn {
	t.Helper()
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := io.WriteString(conn, "GET /readyz HTTP/1.0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	return conn.(*net.TCPConn)
}

// TestReadinessCallerGone: who asks and goes away changes nothing for the
// others.
func TestReadinessCallerGone(t *testing.T) {
	begun, release, gone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r, runs, log := fakeReadiness(t, func(ctx context.Context) error {
		close(begun)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	})
	r.age, r.limit = time.Hour, time.Hour
	var first sync.Once
	srv := readyServer(t, r, func(req *http.Request) {
		first.Do(func() {
			go func() {
				<-req.Context().Done()
				close(gone)
			}()
		})
	})
	conn := askReady(t, srv)
	<-begun
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	<-gone
	close(release)
	if code, body, err := get(srv.URL+"/readyz", ""); err != nil || code != http.StatusOK || body != "ok" {
		t.Errorf("the next one got %d %q (%v)", code, body, err)
	}
	if n := runs.Load(); n != 1 {
		t.Errorf("the checks ran %d times", n)
	}
	logged(t, log, map[string]int{`"msg"`: 0})
}

// TestReadinessHalfClosed: a client may close its sending side after the
// request, as some monitors and scripts do, and wait for the answer. Go ends
// the request's context then, as if the client had gone. The answer is the
// true one all the same.
func TestReadinessHalfClosed(t *testing.T) {
	r, runs, log := fakeReadiness(t, func(context.Context) error { return nil })
	r.age, r.limit = time.Hour, time.Hour
	srv := readyServer(t, r, func(req *http.Request) { <-req.Context().Done() })
	for i := range 30 {
		conn := askReady(t, srv)
		if err := conn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Errorf("request %d: %d %q (%v)", i, resp.StatusCode, body, err)
		}
	}
	if n := runs.Load(); n != 1 {
		t.Errorf("the checks ran %d times", n)
	}
	logged(t, log, map[string]int{`"msg"`: 0})
}

// TestReadinessAtTheEnd: when meshi ends, the checks end too, and the log
// has no complaint.
func TestReadinessAtTheEnd(t *testing.T) {
	r, _, log := fakeReadiness(t, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	r.limit = time.Hour
	end, cancel := context.WithCancel(t.Context())
	r.ctx = end
	cancel()
	if err := r.answer(); !errors.Is(err, context.Canceled) {
		t.Errorf("at the end: %v", err)
	}
	logged(t, log, map[string]int{`"msg"`: 0})
}

// slowStore holds back a store's answers about the sessions until told, and
// then can fail every request.
type slowStore struct {
	held chan struct{}
	down atomic.Bool
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func (s *slowStore) wrap(rt http.RoundTripper) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/meshisessions") {
			select {
			case <-s.held:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
		if s.down.Load() {
			return nil, errors.New("connection refused")
		}
		return rt.RoundTrip(req)
	})
}

// otherLeader has somebody else hold the Lease in ns, for longer than a
// test takes. The function it returns checks that nobody took it over.
func otherLeader(t *testing.T, c client.Client, ns string) func() {
	t.Helper()
	const other = "another-replica"
	name, seconds, now := other, int32(3600), metav1.NowMicro()
	lease := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: LeaderElectionID},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &name, LeaseDurationSeconds: &seconds, AcquireTime: &now, RenewTime: &now},
	}
	if err := c.Create(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		var got coordinationv1.Lease
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(lease), &got); err != nil || got.Spec.HolderIdentity == nil || *got.Spec.HolderIdentity != other {
			t.Errorf("the Lease is held by %v (%v): this meshi was to follow", got.Spec.HolderIdentity, err)
		}
	}
}

// TestReadyOnBothPorts: a replica that does not lead says for itself
// whether it is ready, with the same answer on both ports, and the API port
// says nothing else. It is not ready while it cannot check the sessions
// that people come with, and stays ready when the store does not answer, as
// it shows everything from its memory then.
func TestReadyOnBothPorts(t *testing.T) {
	cfg, c := startEnv(t)
	createNamespace(t, c, authSystemNS)
	follows := otherLeader(t, c, authSystemNS)
	store := &slowStore{held: make(chan struct{})}
	cfg.Wrap(store.wrap)

	// startAuthMeshi returns when meshi is ready, so this looks before that:
	// as soon as the API port answers at all.
	type answer struct {
		code int
		body string
	}
	early := make(chan [2]answer, 1)
	look := func(o *Options) {
		o.LeaderElect, o.LeaderElectionNamespace = true, authSystemNS
		api, probe := "http://"+o.APIBindAddress, "http://"+o.HealthProbeBindAddress
		go func() {
			defer close(store.held)
			for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				code, body, err := get(api+"/readyz", "")
				if err != nil {
					continue
				}
				probeCode, probeBody, _ := get(probe+"/readyz", "")
				early <- [2]answer{{code, body}, {probeCode, probeBody}}
				return
			}
			early <- [2]answer{}
		}()
	}
	m := startAuthMeshi(t, cfg, "publicURL: {{publicURL}}\n", look)
	got := <-early
	if got[0] != (answer{http.StatusServiceUnavailable, "not ready"}) {
		t.Errorf("the API port, while the sessions are not there: %d %q", got[0].code, got[0].body)
	}
	if got[1].code != http.StatusInternalServerError || !strings.Contains(got[1].body, "[-]auth failed") {
		t.Errorf("the probe port at that time: %d %q", got[1].code, got[1].body)
	}

	ready := func(when string) {
		t.Helper()
		waitFor(t, "the API port, "+when, 30*time.Second, func() error {
			if code, body, err := get(m.api+"/readyz", ""); err != nil || code != http.StatusOK || body != "ok" {
				return fmt.Errorf("/readyz %d %q (%v)", code, body, err)
			}
			return nil
		})
		if code, body, err := get(m.health+"/readyz", ""); err != nil || code != http.StatusOK {
			t.Errorf("the probe port, %s: %d %q (%v)", when, code, body, err)
		}
	}
	ready("when they are there")
	// The probe port names its checks to who asks for them.
	if code, body, _ := get(m.health+"/readyz?verbose", ""); code != http.StatusOK || !strings.Contains(body, "[+]cache ok") {
		t.Errorf("the probe port with ?verbose: %d %q", code, body)
	}
	if code, body, _ := get(m.api+"/readyz?verbose&exclude=cache", ""); code != http.StatusOK || body != "ok" {
		t.Errorf("the API port with ?verbose: %d %q", code, body)
	}

	store.down.Store(true)
	for range 3 { // answers that count for a second, so new runs of the checks too
		ready("while the store does not answer")
		time.Sleep(600 * time.Millisecond)
	}
	if code, body, err := get(m.api+"/api/v1/hosts", authAdminToken); err != nil || code != http.StatusOK {
		t.Errorf("the hosts while the store does not answer: %d %s (%v)", code, body, err)
	}
	store.down.Store(false)

	follows()
	logged(t, m.logs, map[string]int{
		`"msg":"meshi is not ready, and /readyz says so","check":"auth","cause":"sign-in sessions are starting"`: 1,
		`"msg":"meshi is ready now, and /readyz says so"`:                                                        1,
		`"path":"/readyz"`: 0,
	})
}

// TestReadyWithoutTheLead: a meshi with a database that does not lead tells
// systemd and the log that it is ready, as it serves the UI and the
// commands. With a file nobody can ask for an election, as there is no
// second replica: this keeps the word apart from who leads.
func TestReadyWithoutTheLead(t *testing.T) {
	systemd := notifySocket(t)
	dir, addr, health := shortDir(t), testport.Addr(t), testport.Addr(t)
	auth := filepath.Join(dir, "auth.yaml")
	if err := os.WriteFile(auth, []byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: http://"+addr+"\n"+
		"local: {enabled: true, bootstrap: {username: alice}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	opts, err := completed(t, "", "--database=sqlite:"+filepath.Join(dir, "meshi.db"), "--auth-config="+auth, "--ump-storage="+noStorage,
		"--api-bind-address="+addr, "--health-probe-bind-address="+health, "--metrics-bind-address=0")
	if err != nil {
		t.Fatal(err)
	}
	opts.Logger, opts.AuditLog, opts.skipNameValidation = ctrlzap.New(ctrlzap.WriteTo(log)), log, true
	db, err := OpenDatabase(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	scheme, err := NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(db.Config(), client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	follows := otherLeader(t, c, opts.SystemNamespace)

	// The flags refuse the two together, so the database comes in by
	// Database.Run only.
	opts.Database, opts.LeaderElect, opts.LeaderElectionNamespace = "", true, opts.SystemNamespace
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- db.Run(ctx, opts) }()
	defer func() {
		cancel()
		if err := errors.Join(<-done, db.Close()); err != nil {
			t.Errorf("stopping: %v", err)
		}
		if t.Failed() {
			t.Logf("the log:\n%s", log)
		}
	}()
	if got := systemd(); got != "READY=1" {
		t.Errorf("systemd got %q", got)
	}
	if code, body, err := get("http://"+addr+"/readyz", ""); err != nil || code != http.StatusOK || body != "ok" {
		t.Errorf("/readyz of a meshi that has just said that it is ready: %d %q (%v)", code, body, err)
	}
	logged(t, log, map[string]int{`"msg":"meshi is ready: open http://` + addr: 1})
	follows()
}
