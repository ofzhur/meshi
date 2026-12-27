// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"go.uber.org/zap/zapcore"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// The tests in this file run several meshis on one database on PostgreSQL in
// one process, and open it themselves. Those of the whole program, with its
// flags, are in program_test.go.

// sharedDatabase is such a database with its key file.
type sharedDatabase struct {
	t    *testing.T
	at   testpostgres.Database
	keys string
}

func newSharedDatabase(t *testing.T) *sharedDatabase {
	t.Helper()
	if testenv.Database() != testenv.Postgres {
		t.Skip("only one process at a time has a database file open")
	}
	at, drop, err := testpostgres.Create()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Error(err)
		}
	})
	return &sharedDatabase{t: t, at: at, keys: filepath.Join(t.TempDir(), "meshi.key")}
}

// options are those of a process that finds the database at at.
func (s *sharedDatabase) options(at testpostgres.Database, log logr.Logger) sqlstore.Options {
	s.t.Helper()
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		s.t.Fatal(err)
	}
	return sqlstore.Options{Postgres: testenv.Server(at), KeyFile: s.keys, CRDs: crds, Log: log}
}

// open opens it as one more process does, until the test ends.
func (s *sharedDatabase) open(at testpostgres.Database, log logr.Logger) *Database {
	s.t.Helper()
	db, err := s.tryOpen(at, log)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() {
		if err := db.Close(); err != nil {
			s.t.Error(err)
		}
	})
	return db
}

func (s *sharedDatabase) tryOpen(at testpostgres.Database, log logr.Logger) (*Database, error) {
	store, err := sqlstore.Open(s.t.Context(), s.options(at, log))
	if err != nil {
		return nil, err
	}
	return &Database{store: store, log: log, path: filepath.Join(shortDir(s.t), "meshi.db"), keyFile: s.keys, tokenFiles: map[string]fs.FileInfo{}}, nil
}

// clientOf reads and writes db past every cache.
func clientOf(t *testing.T, db *Database) client.Client {
	t.Helper()
	scheme, err := NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(db.Config(), client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// sharedOptions has a meshi take its shared tokens from the database.
func sharedOptions(o *Options) {
	o.TokensDir, o.tokenSecret, o.SystemNamespace = "", true, authSystemNS
}

// tokensOf are the shared tokens in db.
func tokensOf(t *testing.T, c client.Client) (admin, viewer string) {
	t.Helper()
	sec := &corev1.Secret{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: authSystemNS, Name: "meshi-api-tokens"}, sec); err != nil {
		t.Fatal(err)
	}
	return string(sec.Data["admin"]), string(sec.Data["viewer"])
}

// setToken gives role another token, as `meshi token rotate` will.
func setToken(t *testing.T, c client.Client, role, value string) {
	t.Helper()
	sec := &corev1.Secret{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: authSystemNS, Name: "meshi-api-tokens"}, sec); err != nil {
		t.Fatal(err)
	}
	sec.Data[role] = []byte(value)
	if err := c.Update(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
}

// line is the network between a meshi and the server of its database.
type line struct {
	ln  net.Listener
	to  string
	all sync.WaitGroup

	mu    sync.Mutex
	cut   bool          // nobody answers
	still chan struct{} // while it is there, nothing goes through; closed when it ends
	conns map[net.Conn]bool
}

// through has at lead over a new line.
func (s *sharedDatabase) through() (testpostgres.Database, *line) {
	s.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.t.Fatal(err)
	}
	l := &line{ln: ln, to: net.JoinHostPort(s.at.Host, strconv.Itoa(int(s.at.Port))), conns: map[net.Conn]bool{}}
	l.all.Go(l.accept)
	s.t.Cleanup(func() {
		_ = ln.Close()
		l.set(false, true)
		l.all.Wait()
	})
	at := s.at
	at.Host, at.Port = "127.0.0.1", uint16(ln.Addr().(*net.TCPAddr).Port)
	return at, l
}

// set has the line say nothing any more, or end every connection, or, with
// neither, work again.
func (l *line) set(still, cut bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.still != nil {
		close(l.still)
		l.still = nil
	}
	if still {
		l.still = make(chan struct{})
	}
	l.cut = cut
	if cut {
		for c := range l.conns {
			_ = c.Close()
		}
	}
}

func (l *line) accept() {
	for {
		c, err := l.ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err == nil {
			l.all.Go(func() { l.serve(c) })
		}
	}
}

func (l *line) serve(c net.Conn) {
	defer c.Close()
	s, err := net.Dial("tcp", l.to)
	if err != nil {
		return
	}
	defer s.Close()
	l.mu.Lock()
	cut := l.cut
	if !cut {
		l.conns[c], l.conns[s] = true, true
	}
	l.mu.Unlock()
	if cut {
		return
	}
	var both sync.WaitGroup
	both.Go(func() { l.copy(c, s) })
	both.Go(func() { l.copy(s, c) })
	both.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.conns, c)
	delete(l.conns, s)
}

func (l *line) copy(to, from net.Conn) {
	defer to.Close()
	defer from.Close()
	buf := make([]byte, 64<<10)
	for {
		n, err := from.Read(buf)
		l.mu.Lock()
		still := l.still
		l.mu.Unlock()
		if still != nil {
			<-still
		}
		if _, werr := to.Write(buf[:n]); err != nil || werr != nil {
			return
		}
	}
}

// problem is the code of the API's error in body.
func problem(body string) string {
	var e struct{ Error struct{ Code, Reason string } }
	_ = json.Unmarshal([]byte(body), &e)
	return strings.TrimSpace(e.Error.Code + " " + e.Error.Reason)
}

// bearer is the answer to a request with a token: its status, and the code of
// its error.
func (m *authMeshi) bearer(token string) string {
	m.t.Helper()
	code, body, err := get(m.api+"/api/v1/hosts", token)
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(fmt.Sprint(code, " ", problem(body)))
}

// records is the number of lines in the audit log, without what the keyring
// says there of itself when the database is away: nobody has signed in or out
// with that.
func (m *authMeshi) records() int {
	text := m.audit.String()
	return strings.Count(text, "\n") - strings.Count(text, `"event":"auth.unavailable"`)
}

const (
	answerOK          = "200"
	answerUnavailable = "503 auth_unavailable"
	answerInvalid     = "401 invalid_token"
)

func wantAnswer(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %s, want %s", what, got, want)
	}
}

// waitAnswer waits until token gets want of m, as long as a changed token may
// take, and with time to spare for a slow machine.
func (m *authMeshi) waitAnswer(what, token, want string) {
	m.t.Helper()
	waitFor(m.t, what, 30*time.Second, func() error {
		if got := m.bearer(token); got != want {
			return fmt.Errorf("%s, want %s", got, want)
		}
		return nil
	})
}

// sharedAuth is an auth.yaml with sessions.
const sharedAuth = "publicURL: {{publicURL}}\nlocal: {enabled: false}\n"

// TestPostgresFirstTokens: two first starts at once make one pair of tokens,
// in the form of the chart's. Both meshis take them, and the log says where
// they are and never what they are.
func TestPostgresFirstTokens(t *testing.T) {
	s := newSharedDatabase(t)
	log := &syncBuffer{}
	logger := ctrlzap.New(ctrlzap.WriteTo(log))
	addr, health := testport.Addr(t), testport.Addr(t)
	opts := DefaultOptions()
	sharedOptions(&opts)
	opts.APIBindAddress, opts.HealthProbeBindAddress, opts.MetricsBindAddress = addr, health, "0"
	opts.UmpStorage, opts.Logger, opts.AuditLog, opts.skipNameValidation = noStorage, logger, log, true
	opts.makeTokens = true
	opts.Database, opts.databaseFrom, opts.DatabaseKeyFile = s.url(), "$MESHI_DATABASE", s.keys

	// The key file is one: whoever has it on two machines has copied it.
	dbs := []*Database{s.open(s.at, logger), s.open(s.at, logger)}
	var both sync.WaitGroup
	for _, db := range dbs {
		both.Go(func() {
			if err := db.makeTokens(t.Context(), opts); err != nil {
				t.Error(err)
			}
		})
	}
	both.Wait()
	admin, viewer := tokensOf(t, clientOf(t, dbs[0]))
	if form := regexp.MustCompile(`^[A-Za-z0-9]{48}$`); !form.MatchString(admin) || !form.MatchString(viewer) || admin == viewer {
		t.Errorf("the tokens have %d and %d characters, or another form", len(admin), len(viewer))
	}
	if n := strings.Count(log.String(), "made new tokens for the API and the UI"); n != 1 {
		t.Errorf("%d starts say that they made tokens", n)
	}
	// Every later start leaves them, and what somebody has made of them.
	setToken(t, clientOf(t, dbs[1]), "viewer", "")
	for _, db := range dbs {
		if err := db.makeTokens(t.Context(), opts); err != nil {
			t.Error(err)
		}
	}
	if a, v := tokensOf(t, clientOf(t, dbs[0])); a != admin || v != "" {
		t.Error("a later start has changed the tokens")
	}
	if n := strings.Count(log.String(), "made new tokens for the API and the UI"); n != 1 {
		t.Errorf("after the later starts the log says %d times that there are new tokens", n)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- dbs[1].Run(ctx, opts) }()
	waitFor(t, "the message that meshi is ready", time.Minute, func() error {
		if !strings.Contains(log.String(), "meshi is ready: ") {
			return errors.New("it is not there")
		}
		return nil
	})
	if want := "meshi is ready: open http://" + addr + " and sign in with the admin token; 'meshi token show admin --database-key-file " + s.keys + " --system-namespace " + opts.SystemNamespace + "' shows it"; !strings.Contains(log.String(), want) {
		t.Errorf("the log lacks %q", want)
	}
	if code, body, err := get("http://"+addr+"/api/v1/info", admin); err != nil || code != http.StatusOK {
		t.Errorf("with the admin token: %d %s %v", code, body, err)
	}
	if code, _, err := get("http://"+addr+"/api/v1/info", viewer); err != nil || code != http.StatusUnauthorized {
		t.Errorf("with the token of a role that is off: %d %v", code, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if text := log.String(); strings.Contains(text, admin) || strings.Contains(text, viewer) {
		t.Error("the log has a token")
	}
	if t.Failed() {
		t.Logf("the log:\n%s", log)
	}
}

// TestPostgresTokensAway: the database is away for a minute, by the clock and
// with the real times, while somebody polls with a token and with a session of
// one, and holds a stream open. Nobody is signed out, not even as idle, nobody
// is locked out, and the audit log has nothing of it. What has changed
// meanwhile counts soon after, on both meshis.
func TestPostgresTokensAway(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a minute")
	}
	s := newSharedDatabase(t)
	t.Parallel()
	away, l := s.through()
	here, there := s.open(s.at, logr.Discard()), s.open(away, logr.Discard())
	opts := DefaultOptions()
	sharedOptions(&opts)
	if err := here.makeTokens(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	c := clientOf(t, here)
	old, viewer := tokensOf(t, c)
	near := startAuthMeshi(t, here.Config(), sharedAuth, func(o *Options) {
		sharedOptions(o)
		o.database = here
	})
	// It has to lead: the other one would end itself soon, as nobody could tell it
	// whether it still does.
	waitFor(t, "the lead", time.Minute, func() error {
		lease := &coordinationv1.Lease{}
		return c.Get(t.Context(), client.ObjectKey{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}, lease)
	})
	// Its sessions would be idle long before the database is back.
	far := startAuthMeshi(t, there.Config(), sharedAuth, func(o *Options) {
		sharedOptions(o)
		o.database, o.DevelopmentIdleTimeout = there, 25*time.Second
	})
	for _, m := range []*authMeshi{near, far} {
		m.waitSessions()
		wantAnswer(t, "the admin token", m.bearer(old), answerOK)
		wantAnswer(t, "the viewer token", m.bearer(viewer), answerOK)
	}
	signIn := func(m *authMeshi) *browser {
		t.Helper()
		b := m.browser()
		if code, _, body := b.do(http.MethodPost, "/api/v1/auth/login/token", map[string]string{"token": old}); code != http.StatusOK {
			t.Fatalf("signing in with the token: %d %s", code, body)
		}
		return b
	}
	browsers := map[*authMeshi]*browser{near: signIn(near), far: signIn(far)}
	session := func(m *authMeshi) string {
		t.Helper()
		code, _, body := browsers[m].do(http.MethodGet, "/api/v1/hosts", nil)
		return strings.TrimSpace(fmt.Sprint(code, " ", problem(body)))
	}
	wantAnswer(t, "the session", session(far), answerOK)
	stream := openStream(t, far, old)

	before := far.records()
	const newer = "newer-admin-token-of-the-other-meshi-0123456789"
	l.set(false, true)
	start, changed := time.Now(), false
	for polls := 0; time.Since(start) < time.Minute; polls++ {
		wantAnswer(t, "the token without the database", far.bearer(old), answerOK)
		wantAnswer(t, "the session without the database", session(far), answerOK)
		if !changed && time.Since(start) > 20*time.Second {
			changed = true
			setToken(t, c, "admin", newer)
			near.waitAnswer("the new token where the database is", newer, answerOK)
			wantAnswer(t, "the old token where the database is", near.bearer(old), answerInvalid)
			wantAnswer(t, "the session of the old token where the database is", session(near), "401 session_ended token_rotated")
			// A server that says nothing takes longer to notice.
			l.set(true, false)
		}
		if changed {
			wantAnswer(t, "the new token without the database", far.bearer(newer), answerUnavailable)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if strings.Count(far.logs.String(), "the shared tokens cannot be read now") != 1 {
		t.Error("the log does not say once that the tokens cannot be read")
	}
	if n := far.records(); n != before {
		t.Errorf("the audit log has %d lines more:\n%s", n-before, far.audit.String())
	}
	select {
	case <-stream:
		t.Error("the stream has ended")
	default:
	}

	l.set(false, false)
	far.waitAnswer("the new token after it", newer, answerOK)
	wantAnswer(t, "the old token after it", far.bearer(old), answerInvalid)
	// Its end is right after the token's, or the other meshi has cleaned it up.
	if got := session(far); got != "401 session_ended token_rotated" && got != "401 session_ended revoked" {
		t.Errorf("the session of the old token after it: %s", got)
	}
	wantAnswer(t, "the token of the other role", far.bearer(viewer), answerOK)

	// A role whose token is taken away is off everywhere.
	setToken(t, c, "viewer", "")
	for _, m := range []*authMeshi{near, far} {
		m.waitAnswer("a token that was taken away", viewer, answerInvalid)
		wantAnswer(t, "the token of the other role", m.bearer(newer), answerOK)
	}
}

// TestPostgresTerminals: a meshi that turns terminals on, or off, says that the others
// on its database need the same.
func TestPostgresTerminals(t *testing.T) {
	s := newSharedDatabase(t)
	t.Parallel()
	db := s.open(s.at, logr.Discard())
	with := func(enabled bool) string { return fmt.Sprintf("%sterminal: {enabled: %t}\n", sharedAuth, enabled) }
	m := startAuthMeshi(t, db.Config(), with(false), func(o *Options) { o.database = db })
	said := func(enabled bool, times int) {
		t.Helper()
		waitFor(t, "the line about the others", 30*time.Second, func() error {
			line := regexp.MustCompile(fmt.Sprintf(`every other one on the database needs the same.*"enabled":%t`, enabled))
			if n := len(line.FindAllString(m.logs.String(), -1)); n != times {
				return fmt.Errorf("it is there %d times with enabled=%t, want %d", n, enabled, times)
			}
			return nil
		})
	}
	m.waitSessions()
	said(true, 0)
	said(false, 0)
	m.writeConfig(with(true))
	said(true, 1)
	m.writeConfig(with(false))
	said(false, 1)
	said(true, 1)
}

// openStream opens an event stream with a token, and closes the channel when
// it ends.
func openStream(t *testing.T, m *authMeshi, token string) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.api+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(resp.Body)
	if first, err := lines.ReadString('\n'); err != nil || first != "event: ready\n" {
		t.Fatalf("the stream begins with %q (%v), status %d", first, err, resp.StatusCode)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, lines)
	}()
	return ended
}

// TestPostgresTokensUnreadable: the Secret with the tokens is in the database,
// and cannot be opened. meshi starts all the same, and answers 503 until it can
// be: it neither lets anybody in nor refuses anybody. So it is too when that
// happens while it runs, however long ago the database went away for the last
// time.
func TestPostgresTokensUnreadable(t *testing.T) {
	s := newSharedDatabase(t)
	log := &syncBuffer{}
	at, l := s.through()
	db := s.open(at, ctrlzap.New(ctrlzap.WriteTo(log)))
	opts := DefaultOptions()
	sharedOptions(&opts)
	start := func() error { return db.makeTokens(t.Context(), opts) }
	if err := start(); err != nil {
		t.Fatal(err)
	}
	admin, _ := tokensOf(t, clientOf(t, db))
	const damage, repair = "sealed || '\\x00'", "substring(sealed for length(sealed) - 1)"
	set := func(sealed string) {
		t.Helper()
		if err := testpostgres.Run(s.at, `UPDATE objects SET sealed = `+sealed+` WHERE name = 'meshi-api-tokens'`); err != nil {
			t.Fatal(err)
		}
	}

	set(damage)
	if err := start(); err != nil {
		t.Errorf("a start with tokens that cannot be read: %v", err)
	}
	if n := strings.Count(log.String(), "the shared tokens are in the database, and cannot be read"); n != 1 {
		t.Errorf("the start says it %d times:\n%s", n, log)
	}
	m := startAuthMeshi(t, db.Config(), sharedAuth, sharedOptions)
	m.waitSessions()
	before := m.records()
	nobody := func(when string) {
		t.Helper()
		for range 40 { // more than the throttle lets through
			wantAnswer(t, when+": the token", m.bearer(admin), answerUnavailable)
			wantAnswer(t, when+": something else", m.bearer("no-token-of-any-role-0123456789-0123456789"), answerUnavailable)
		}
		if code, _, body := m.browser().do(http.MethodPost, "/api/v1/auth/login/token", map[string]string{"token": admin}); code != http.StatusServiceUnavailable || problem(body) != "auth_unavailable" {
			t.Errorf("%s: signing in: %d %s", when, code, body)
		}
		if n := m.records(); n != before {
			t.Errorf("%s: the audit log has %d lines more:\n%s", when, n-before, m.audit.String())
		}
	}
	nobody("at the start")

	set(repair)
	m.waitAnswer("the token once it was read", admin, answerOK)
	wantAnswer(t, "something else", m.bearer("no-token-of-any-role-0123456789-0123456789"), answerInvalid)
	before = m.records()
	set(damage)
	m.waitAnswer("the token when it cannot be read any more", admin, answerUnavailable)
	nobody("later")

	// When it is the database that does not answer, nobody knows whether there
	// are tokens, and the start ends.
	l.set(false, true)
	if err := start(); err == nil {
		t.Error("a start without the database says nothing")
	}
}

// TestPostgresSecrets: the password of the database, its keys, the shared
// tokens and a credential are planted, and looked for in all that meshi says
// while everything goes wrong: logs, answers, the audit log, metrics, errors,
// events, the tables, and what the server shows of the sessions.
func TestPostgresSecrets(t *testing.T) {
	s := newSharedDatabase(t)
	log := &syncBuffer{}
	// As far as client-go logs no bodies.
	logger := ctrlzap.New(ctrlzap.WriteTo(log), ctrlzap.Level(zapcore.Level(-7)))
	var said strings.Builder // answers and errors
	say := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: no error", what)
			return
		}
		fmt.Fprintf(&said, "%s: %v\n", what, err)
	}

	seen, stopWatching := watchSessions(t, s)
	at, l := s.through()
	db := s.open(at, logger)
	opts := DefaultOptions()
	sharedOptions(&opts)
	if err := db.makeTokens(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	c := clientOf(t, db)
	admin, viewer := tokensOf(t, c)
	const credential = "planted-credential-of-an-account-0123456789"
	account := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "robot-main-credentials"}, Data: map[string][]byte{"password": []byte(credential)}}
	if err := c.Create(t.Context(), account); err != nil {
		t.Fatal(err)
	}

	metricsAt := testport.Addr(t)
	m := startAuthMeshi(t, db.Config(), sharedAuth, func(o *Options) {
		sharedOptions(o)
		o.Logger, o.MetricsBindAddress = logger, metricsAt
	})
	m.waitSessions()
	b := m.browser()
	ask := func() {
		t.Helper()
		for _, tok := range []string{admin, viewer, admin + "x", ""} {
			code, body, err := get(m.api+"/api/v1/accounts", tok)
			fmt.Fprintln(&said, code, body, err)
		}
		for _, tok := range []string{admin, viewer + "x"} {
			code, _, body := b.do(http.MethodPost, "/api/v1/auth/login/token", map[string]string{"token": tok})
			fmt.Fprintln(&said, code, body)
		}
		code, _, body := b.do(http.MethodPost, "/api/v1/osprofiles", map[string]string{"name": "web", "yaml": "os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n"})
		fmt.Fprintln(&said, code, body)
	}
	ask()

	// Another key: added, used, and one that a file lacks.
	firstKeys, err := os.ReadFile(s.keys)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.store.AddKey(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.store.SwitchKey(t.Context()); err != nil {
		t.Fatal(err)
	}
	allKeys, err := os.ReadFile(s.keys)
	if err != nil {
		t.Fatal(err)
	}
	ask()
	without := *s
	without.keys = filepath.Join(t.TempDir(), "meshi.key")
	_, err = without.tryOpen(s.at, logger)
	say("without the key file", err)
	if err := os.WriteFile(without.keys, firstKeys, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = without.tryOpen(s.at, logger)
	say("with the key file of before", err)
	wrong := s.at
	wrong.Password = "planted-wrong-password-0123456789"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = sqlstore.Open(ctx, s.options(wrong, logger))
	say("with a wrong password", err)

	// The password changes, and the connections end.
	server, err := testpostgres.Server()
	if err != nil {
		t.Fatal(err)
	}
	const changed = "planted-new-password-0123456789"
	if err := testpostgres.Run(server, `ALTER ROLE `+s.at.User+` PASSWORD '`+changed+`'`); err != nil {
		t.Fatal(err)
	}
	l.set(false, true)
	ask()
	l.set(false, false)
	waitFor(t, "the server refuses the password", time.Minute, func() error {
		if err := db.store.Ping(t.Context()); err != nil && strings.Contains(log.String(), "28P01") {
			return nil
		}
		return errors.New("it does not")
	})
	waitFor(t, "the tokens cannot be read", time.Minute, func() error {
		ask()
		if !strings.Contains(log.String(), "the shared tokens cannot be read now") {
			return errors.New("nobody says so")
		}
		return nil
	})
	say("reading a Secret", c.Get(t.Context(), client.ObjectKeyFromObject(account), account))
	say("writing a Secret", c.Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "other"}, Data: map[string][]byte{"password": []byte(credential)}}))
	if err := testpostgres.Run(server, `ALTER ROLE `+s.at.User+` PASSWORD '`+s.at.Password+`'`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the database is back", time.Minute, func() error { return db.store.Ping(t.Context()) })
	ask()

	_, metrics, err := get("http://"+metricsAt+"/metrics", "")
	if err != nil {
		t.Fatal(err)
	}
	tables, err := testpostgres.Dump(s.at)
	if err != nil {
		t.Fatal(err)
	}
	stopWatching()
	places := map[string]string{
		"the log": log.String(), "the audit log": m.audit.String(), "an answer or an error": said.String(),
		"the metrics": metrics, "the tables": tables, "the sessions that the server shows": seen(),
	}
	// Each of them is found where it is.
	for place, text := range map[string]string{
		"the log": "the shared tokens cannot be read now", "the audit log": "auth.token.failure", "an answer or an error": "which is not in the key file", "the metrics": "meshi_auth_token_files",
		"the tables": "meshi-api-tokens", "the sessions that the server shows": "INSERT INTO",
	} {
		if !strings.Contains(places[place], text) {
			t.Errorf("%s: this test does not see %q", place, text)
		}
	}
	planted := map[string]string{
		"the password": s.at.Password, "the wrong password": wrong.Password, "the new password": changed,
		"the admin token": admin, "the viewer token": viewer, "a credential": credential,
	}
	keys := regexp.MustCompile(`(?m)^[A-Za-z0-9+/]{43}=$`).FindAllString(string(allKeys), -1)
	if len(keys) != 2 {
		t.Fatalf("the key file has %d keys", len(keys))
	}
	for i, key := range keys {
		raw, err := base64.StdEncoding.DecodeString(key)
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("key %d", i+1)
		planted[name], planted[name+", raw"] = key, string(raw)
	}
	for what, secret := range planted {
		for form, text := range map[string]string{
			"": secret, " in base64": base64.StdEncoding.EncodeToString([]byte(secret)), " in hexadecimal digits": hex.EncodeToString([]byte(secret)),
		} {
			for place, said := range places {
				if i := strings.Index(said, text); i >= 0 {
					t.Errorf("%s%s is in %s, after %q", what, form, place, said[max(0, i-200):i])
				}
			}
		}
	}
}

// watchSessions collects the names and statements that the server shows of
// the sessions on s, as its superuser sees them.
func watchSessions(t *testing.T, s *sharedDatabase) (seen func() string, stop func()) {
	t.Helper()
	server, err := testpostgres.Server()
	if err != nil {
		t.Fatal(err)
	}
	pool, err := testpostgres.Open(server)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rows := map[string]bool{}
	var done sync.WaitGroup
	done.Go(func() {
		defer pool.Close()
		for ctx.Err() == nil {
			var text *string
			err := pool.QueryRow(`SELECT string_agg(application_name || E'\t' || query, E'\n') FROM pg_stat_activity WHERE datname = '` + s.at.Database + `'`).Scan(&text)
			if err != nil {
				t.Errorf("the sessions: %v", err)
				return
			}
			if text != nil {
				rows[*text] = true
			}
			time.Sleep(time.Millisecond)
		}
	})
	stop = sync.OnceFunc(func() { cancel(); done.Wait() })
	t.Cleanup(stop)
	return func() string {
		var out strings.Builder
		for r := range rows {
			out.WriteString(r + "\n")
		}
		return out.String()
	}, stop
}
