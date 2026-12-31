// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap/zapcore"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
)

// pollEvery is how often eventually checks.
const pollEvery = 50 * time.Millisecond

// eventually calls check every pollEvery until it returns nil and fails
// the test with its last error once timeout has passed.
func eventually(t testing.TB, what string, timeout time.Duration, check func() error) {
	t.Helper()
	eventuallyEvery(t, what, timeout, pollEvery, check)
}

// eventuallyEvery is eventually with checks every interval.
func eventuallyEvery(t testing.TB, what string, timeout, interval time.Duration, check func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(interval)
	}
}

// randomString is n random lower-case letters and digits.
func randomString(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	r := make([]byte, n)
	if _, err := rand.Read(r); err != nil {
		panic(err)
	}
	for i := range r {
		r[i] = alphabet[int(r[i])%len(alphabet)]
	}
	return string(r)
}

// cheapHash makes local users' password hashes cheap: the tests hash
// many passwords, under -race.
var cheapHash = password.Options{Argon2: &password.Argon2Params{Memory: 8, Time: 1, Threads: 1}}

// installation is one meshi installation on the shared store: its own
// system namespace, inventory namespaces, auth.yaml and shared tokens,
// and the replicas that run with them. It keeps every secret value the
// test handed out or saw, and every answer of meshi's API, and checks at
// the end that no secret is where it must not be (checkLeaks).
type installation struct {
	t *testing.T
	// cfg is the store the replicas use, and client a client of it.
	cfg    *rest.Config
	client client.Client
	// opens opens the database for one more replica, where each has a store of
	// its own, as on a machine of its own; nil: they share cfg. The wire of such a
	// replica leads nowhere.
	opens func(name string) *manager.Database
	// ns is meshi's own namespace; inv the namespaces it watches.
	ns  string
	inv []string
	// publicURL is http://127.0.0.1 on a port nothing listens on: the
	// replicas answer on 127.0.0.1 too, and meshi ignores the port of
	// its host check (cookies do too).
	publicURL  string
	configPath string
	tokensDir  string
	// adminToken and viewerToken are the shared tokens.
	adminToken, viewerToken string
	// metrics serves each replica's metrics (the leak test reads them).
	metrics bool
	// providerURLs are the fake Hetzner APIs of the accounts.
	providerURLs map[v1alpha1.ProviderType]string

	mu       sync.Mutex
	replicas []*replica
	secrets  []secretValue
	codes    []secretValue // codes of an app: searched as numbers of their own
	answers  []string
	ispGot   []string // of recordRequests
}

// secretValue is a value that must never be in a log, an answer or an
// object, with a label for the messages (never the value).
type secretValue struct {
	label, value string
}

// runs counts the installations of the process, for their namespaces.
var runs atomic.Int64

// newInstallation makes the namespaces (ns for meshi, inv to watch;
// none is ns-inv) and the shared tokens, and checks for leaks when the
// test ends. Every installation watches its own namespaces only: one that
// watched all would sync the accounts of the others against the real
// Hetzner APIs.
func newInstallation(t *testing.T, ns string, inv ...string) *installation {
	t.Helper()
	return newInstallationOn(t, testCfg, testClient, ns, inv...)
}

// newInstallationOn is newInstallation on another store than the shared
// one.
func newInstallationOn(t *testing.T, cfg *rest.Config, c client.Client, ns string, inv ...string) *installation {
	t.Helper()
	if len(inv) == 0 {
		inv = []string{ns + "-inv"}
	}
	// envtest never removes a namespace (it runs no namespace
	// controller): each run of a test (-count) takes new ones.
	run := fmt.Sprint(runs.Add(1))
	ns += "-" + run
	inv = slices.Clone(inv)
	for i := range inv {
		inv[i] += "-" + run
	}
	in := &installation{
		t: t, cfg: cfg, client: c, ns: ns, inv: inv,
		publicURL:  "http://" + testport.Addr(t),
		configPath: filepath.Join(t.TempDir(), "auth.yaml"),
		tokensDir:  t.TempDir(),
	}
	for _, name := range append([]string{ns}, inv...) {
		if err := testenv.CreateNamespace(context.Background(), c, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
			t.Fatalf("creating namespace %s: %v", name, err)
		}
	}
	in.adminToken = in.sentinel("admin token", "token-admin")
	in.viewerToken = in.sentinel("viewer token", "token-viewer")
	in.writeToken("admin", in.adminToken)
	in.writeToken("viewer", in.viewerToken)
	t.Cleanup(in.checkLeaks)
	return in
}

// writeToken writes the token file of role (meshi reads it again every
// few seconds).
func (in *installation) writeToken(role, value string) {
	in.t.Helper()
	path := filepath.Join(in.tokensDir, role)
	if err := os.WriteFile(path+".tmp", []byte(value+"\n"), 0o600); err != nil {
		in.t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		in.t.Fatal(err)
	}
}

// writeConfig writes auth.yaml: body after the kind, where {{publicURL}}
// stands for the installation's publicURL.
func (in *installation) writeConfig(body string) {
	in.t.Helper()
	body = strings.ReplaceAll(body, "{{publicURL}}", in.publicURL)
	data := "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\n" + body
	if err := os.WriteFile(in.configPath+".tmp", []byte(data), 0o600); err != nil {
		in.t.Fatal(err)
	}
	if err := os.Rename(in.configPath+".tmp", in.configPath); err != nil {
		in.t.Fatal(err)
	}
}

// secret registers values that must not leak.
func (in *installation) secret(label string, values ...string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, v := range values {
		// Shorter values (TOTP codes) would match by chance.
		if len(v) >= 8 {
			in.secrets = append(in.secrets, secretValue{label: label, value: v})
		}
	}
}

// oneTimeCode registers a code of an app, which must not leak either. Its six
// digits are searched as a number of their own, or they would match a part of
// a time or of a longer number by chance.
func (in *installation) oneTimeCode(label, code string) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.codes = append(in.codes, secretValue{label: label, value: code})
	return code
}

// sentinel is a new secret value that names itself: MESHI-LEAK, kind and
// random letters and digits (a token, a wrong password, a client secret;
// not a password to set, see newPassword).
func (in *installation) sentinel(label, kind string) string {
	v := "MESHI-LEAK-" + kind + "-" + randomString(24) + "-7q"
	in.secret(label, v)
	return v
}

// newPassword is a new password, registered as a secret. It cannot be a
// sentinel: the password policy refuses one that contains "meshi". Its
// letters and digits alternate, because the policy also refuses one that
// contains the user name, and a run of random letters held a user name
// of three letters (uma, vic) now and then.
func (in *installation) newPassword(label string) string {
	v := "pw-" + alternating(28) + "-7Q"
	in.secret(label, v)
	return v
}

// alternating is n random characters, a letter then a digit: no two
// letters in a row.
func alternating(n int) string {
	const letters, digits = "abcdefghijklmnopqrstuvwxyz", "0123456789"
	r := make([]byte, n)
	if _, err := rand.Read(r); err != nil {
		panic(err)
	}
	for i := range r {
		if i%2 == 0 {
			r[i] = letters[int(r[i])%len(letters)]
		} else {
			r[i] = digits[int(r[i])%len(digits)]
		}
	}
	return string(r)
}

// createSecret creates a Secret in meshi's namespace.
func (in *installation) createSecret(name string, data map[string]string) {
	in.t.Helper()
	if err := in.client.Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: in.ns, Name: name}, StringData: data,
	}); err != nil {
		in.t.Fatal(err)
	}
}

// fakeCloud starts a fake Hetzner Cloud for the accounts of the
// installation's replicas started after it.
func (in *installation) fakeCloud(token string) {
	in.t.Helper()
	in.fakeCloudWith(fakehetzner.NewDefaultCloud(token))
}

// fakeCloudWith serves a fake Hetzner Cloud for the accounts of the
// installation's replicas started after it.
func (in *installation) fakeCloudWith(cloud *fakehetzner.Cloud) {
	in.t.Helper()
	srv := httptest.NewServer(cloud)
	in.t.Cleanup(srv.Close)
	in.providerURLs = map[v1alpha1.ProviderType]string{v1alpha1.ProviderHetznerCloud: srv.URL}
}

// recordRequests serves isp and keeps the path, the query and the body of
// each request for the leak check; the token belongs in a header alone. It
// calls seen with the method and the path, and with the body, and returns
// the server's URL.
func (in *installation) recordRequests(isp http.Handler, seen func(req, body string)) string {
	in.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		what := r.Method + " " + r.URL.Path
		in.mu.Lock()
		in.ispGot = append(in.ispGot, what+"?"+r.URL.RawQuery+"\n"+string(body))
		in.mu.Unlock()
		seen(what, string(body))
		isp.ServeHTTP(w, r)
	}))
	in.t.Cleanup(srv.Close)
	return srv.URL
}

// createAccount creates a hetzner-cloud account and its Secret in ns.
func (in *installation) createAccount(ns, name, token string) {
	in.t.Helper()
	ctx := context.Background()
	if err := in.client.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-credentials"},
		StringData: map[string]string{"token": token},
	}); err != nil {
		in.t.Fatal(err)
	}
	if err := in.client.Create(ctx, &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerCloud, CredentialsRef: v1alpha1.SecretReference{Name: name + "-credentials"},
		},
	}); err != nil {
		in.t.Fatal(err)
	}
}

// acquiresLater waits until a sync of an account (its address in the API)
// went through with its acquisition on: the servers that come from then on
// were not there before, so meshi acquires them by itself.
func (in *installation) acquiresLater(r *replica, account string) {
	in.t.Helper()
	eventually(in.t, "the first sync of "+account, time.Minute, func() error {
		got := in.bearer(r, in.adminToken, http.MethodGet, account, nil)
		var a struct {
			Acquisition *struct{ EnabledSince *time.Time }
		}
		if got.code == http.StatusOK {
			got.decode(in.t, &a)
		}
		if a.Acquisition == nil || a.Acquisition.EnabledSince == nil {
			return fmt.Errorf("%d: acquisition %+v", got.code, a.Acquisition)
		}
		return nil
	})
}

// replica is one meshi process: a manager built by manager.New, with
// its own cache, API server, log and audit log.
type replica struct {
	in      *installation
	name    string
	api     string
	health  string
	metrics string
	logs    *syncBuffer
	audit   *syncBuffer
	wire    *wire
	stop    func()
}

// startReplica runs a replica of the installation until the test ends
// (or stop) and waits until it is ready. edit changes its options first,
// and prepare the replica (its wire) before it starts.
func (in *installation) startReplica(name string, edit func(*manager.Options), prepare ...func(*replica)) *replica {
	t := in.t
	t.Helper()
	r := &replica{
		in: in, name: name,
		api: "http://" + testport.Addr(t), health: "http://" + testport.Addr(t),
		logs: &syncBuffer{}, audit: &syncBuffer{}, wire: &wire{},
	}
	opts := manager.DefaultOptions()
	opts.APIBindAddress = strings.TrimPrefix(r.api, "http://")
	opts.HealthProbeBindAddress = strings.TrimPrefix(r.health, "http://")
	opts.MetricsBindAddress = "0"
	if in.metrics {
		r.metrics = "http://" + testport.Addr(t)
		opts.MetricsBindAddress = strings.TrimPrefix(r.metrics, "http://")
	}
	opts.LeaderElect = true
	opts.LeaderElectionNamespace = in.ns
	opts.WatchNamespaces = in.inv
	opts.TokensDir = in.tokensDir
	opts.AuthConfig = in.configPath
	opts.AllowedHosts = []string{"127.0.0.1"}
	opts.SystemNamespace = in.ns
	opts.DevelopmentProviderURLs = in.providerURLs
	// nothing answers there: no test reads ump's storage
	opts.UmpStorage = "http://127.0.0.1:9"
	// Up to V(7): the leak checks read what meshi logs at V(1) (debug)
	// and client-go up to its request headers. From V(8) on, client-go
	// logs the bodies of requests and answers, Secrets included, as
	// kubectl -v=8 does: meshi never logs there unless --zap-log-level
	// asks for it.
	opts.Logger = ctrlzap.New(ctrlzap.WriteTo(r.logs), ctrlzap.Level(zapcore.Level(-7))).WithValues("replica", name)
	opts.AuditLog = r.audit
	opts = opts.WithTesting(manager.Testing{
		SkipNameValidation: true,
		AuthConfigInterval: 100 * time.Millisecond,
		PasswordHash:       cheapHash,
	})
	if edit != nil {
		edit(&opts)
	}
	for _, p := range prepare {
		p(r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var run func(context.Context) error
	if in.opens != nil {
		db := in.opens(name)
		opts.LeaderElect, opts.LeaderElectionNamespace = false, "" // there is an election in any case
		run = func(ctx context.Context) error { return errors.Join(db.Run(ctx, opts), db.Close()) }
	} else {
		cfg := rest.CopyConfig(in.cfg)
		cfg.Wrap(r.wire.wrap)
		mgr, err := manager.New(ctx, cfg, opts)
		if err != nil {
			cancel()
			t.Fatalf("replica %s: %v", name, err)
		}
		run = mgr.Start
	}
	done := make(chan struct{})
	var stopped error // once done is closed
	go func() {
		stopped = run(ctx)
		close(done)
	}()
	var once sync.Once
	r.stop = func() {
		once.Do(func() {
			// A held watch would keep the cache from stopping.
			r.wire.release()
			r.wire.secretsDown.Store(false)
			cancel()
			select {
			case <-done:
				if stopped != nil {
					t.Errorf("replica %s stopped with %v", name, stopped)
				}
			case <-time.After(30 * time.Second):
				t.Errorf("replica %s did not stop within 30s", name)
			}
		})
	}
	t.Cleanup(func() {
		r.stop()
		if t.Failed() {
			t.Logf("the log of replica %s (end):\n%s", name, tail(in.mask(r.logs.String()), 40000))
		}
	})
	in.mu.Lock()
	in.replicas = append(in.replicas, r)
	in.mu.Unlock()
	eventually(t, "replica "+name+" ready", time.Minute, func() error {
		select {
		case <-done:
			t.Fatalf("replica %s stopped before it was ready: %v", name, stopped)
		default:
		}
		code, body, err := plainGet(r.health + "/readyz")
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("/readyz %d: %s", code, body)
		}
		return nil
	})
	return r
}

// tail is the end of s, at most n bytes.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "...\n" + s[len(s)-n:]
}

// plainGet is a GET without credentials.
func plainGet(url string) (int, string, error) {
	resp, err := http.Get(url)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

// sessionsOn is GET /api/v1/auth/methods: whether sign-in sessions are on.
func (r *replica) sessionsOn() (bool, error) {
	code, body, err := plainGet(r.api + "/api/v1/auth/methods")
	if err != nil {
		return false, err
	}
	if code != http.StatusOK {
		return false, fmt.Errorf("/api/v1/auth/methods %d: %s", code, body)
	}
	var out struct{ Sessions bool }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return false, err
	}
	return out.Sessions, nil
}

// waitSessions waits until the replica serves sign-in sessions.
func (r *replica) waitSessions() {
	r.in.t.Helper()
	eventually(r.in.t, "sign-in sessions on replica "+r.name, time.Minute, func() error {
		on, err := r.sessionsOn()
		if err != nil {
			return err
		}
		if !on {
			return fmt.Errorf("sessions are off")
		}
		return nil
	})
}

// auditEvents are the replica's audit events.
func (r *replica) auditEvents() []audit.Event {
	var out []audit.Event
	sc := bufio.NewScanner(strings.NewReader(r.audit.String()))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var e audit.Event
		if err := json.Unmarshal(sc.Bytes(), &e); err == nil && e.Event != "" {
			out = append(out, e)
		}
	}
	return out
}

// auditEvents are the audit events of every replica.
func (in *installation) auditEvents() []audit.Event {
	in.mu.Lock()
	rs := append([]*replica(nil), in.replicas...)
	in.mu.Unlock()
	var out []audit.Event
	for _, r := range rs {
		out = append(out, r.auditEvents()...)
	}
	return out
}

// countEvents is the number of audit events of every replica for which
// match holds.
func (in *installation) countEvents(match func(audit.Event) bool) int {
	n := 0
	for _, e := range in.auditEvents() {
		if match(e) {
			n++
		}
	}
	return n
}

// waitEvent waits until an audit event of a replica matches.
func (in *installation) waitEvent(what string, match func(audit.Event) bool) audit.Event {
	in.t.Helper()
	var found audit.Event
	eventually(in.t, "the audit event "+what, 30*time.Second, func() error {
		for _, e := range in.auditEvents() {
			if match(e) {
				found = e
				return nil
			}
		}
		return fmt.Errorf("not in the audit logs")
	})
	return found
}

// isEvent matches an audit event by name and reason ("" for any).
func isEvent(name, reason string) func(audit.Event) bool {
	return func(e audit.Event) bool {
		return e.Event == name && (reason == "" || e.Reason == reason)
	}
}

// logsOf is the log of every replica.
func (in *installation) logsOf() string {
	in.mu.Lock()
	defer in.mu.Unlock()
	var b strings.Builder
	for _, r := range in.replicas {
		b.WriteString(r.logs.String())
	}
	return b.String()
}

// record keeps an answer of meshi's API for the leak check.
func (in *installation) record(what string) {
	in.mu.Lock()
	in.answers = append(in.answers, what)
	in.mu.Unlock()
}

// leakPattern finds the sentinels' marker, for masking.
var leakPattern = regexp.MustCompile(`MESHI-LEAK-[A-Za-z0-9_-]*`)

// mask replaces every secret value in s, for messages.
func (in *installation) mask(s string) string {
	if in == nil {
		return leakPattern.ReplaceAllString(s, "MESHI-LEAK-<...>")
	}
	in.mu.Lock()
	vals := append([]secretValue(nil), in.secrets...)
	in.mu.Unlock()
	for _, v := range vals {
		s = strings.ReplaceAll(s, v.value, "<"+v.label+">")
	}
	return leakPattern.ReplaceAllString(s, "MESHI-LEAK-<...>")
}

// leakSources are the texts the leak check searches, by name.
func (in *installation) leakSources() map[string]string {
	t := in.t
	ctx := context.Background()
	in.mu.Lock()
	rs := append([]*replica(nil), in.replicas...)
	answers, ispGot := strings.Join(in.answers, "\n"), strings.Join(in.ispGot, "\n")
	in.mu.Unlock()
	src := map[string]string{
		"the API's answers":   answers,
		"what the ISP got":    ispGot,
		"the process log":     processLog.String(),
		"the Kubernetes data": "",
	}
	for _, r := range rs {
		src["the log of replica "+r.name] = r.logs.String()
		src["the audit log of replica "+r.name] = r.audit.String()
	}
	var objs strings.Builder
	add := func(list client.ObjectList, ns string) {
		if err := in.client.List(ctx, list, client.InNamespace(ns)); err != nil {
			t.Errorf("listing %T in %s: %v", list, ns, err)
			return
		}
		b, err := json.Marshal(list)
		if err != nil {
			t.Error(err)
			return
		}
		objs.Write(b)
		objs.WriteByte('\n')
	}
	add(&authv1alpha1.MeshiUserList{}, in.ns)
	add(&authv1alpha1.MeshiSessionList{}, in.ns)
	add(&authv1alpha1.MeshiRoleBindingList{}, in.ns)
	for _, ns := range append([]string{in.ns}, in.inv...) {
		add(&corev1.EventList{}, ns)
		add(&eventsv1.EventList{}, ns)
		// the accounts' settings, the hosts' status: conditions, the
		// last operation, the history
		add(&v1alpha1.MeshiAccountList{}, ns)
		add(&v1alpha1.MeshiHostList{}, ns)
		add(&v1alpha1.MeshiHostDisksList{}, ns)
	}
	src["the Kubernetes data"] = objs.String()
	return src
}

// checkLeaks fails the test when a secret value, or a sentinel's marker,
// is in a log, an audit log, an answer of the API, a Kubernetes event, an
// auth object, an account, a host or what was on its disks of the
// installation. It names the value by its label.
func (in *installation) checkLeaks() { in.search(in.leakSources()) }

// search is checkLeaks for these texts, by name.
func (in *installation) search(sources map[string]string) {
	t := in.t
	in.mu.Lock()
	vals := append([]secretValue(nil), in.secrets...)
	codes := append([]secretValue(nil), in.codes...)
	in.mu.Unlock()
	size := 0
	for _, text := range sources {
		size += len(text)
	}
	t.Logf("the leak check searches %d texts (%d bytes) for %d secret values, %d codes and MESHI-LEAK", len(sources), size, len(vals), len(codes))
	for where, text := range sources {
		for _, v := range vals {
			if i := strings.Index(text, v.value); i >= 0 {
				t.Errorf("the %s is in %s: %s", v.label, where, in.mask(excerpt(text, i)))
			}
		}
		for _, c := range codes {
			alone := regexp.MustCompile(`(^|[^0-9A-Za-z.])` + c.value + `($|[^0-9A-Za-z])`)
			if at := alone.FindStringIndex(text); at != nil {
				t.Errorf("the %s is in %s: %s", c.label, where, in.mask(strings.ReplaceAll(excerpt(text, at[0]), c.value, "<"+c.label+">")))
			}
		}
		if i := strings.Index(text, "MESHI-LEAK"); i >= 0 {
			t.Errorf("a sentinel (MESHI-LEAK) is in %s: %s", where, in.mask(excerpt(text, i)))
		}
	}
}

// excerpt is the text around position i.
func excerpt(s string, i int) string {
	from, to := max(0, i-200), min(len(s), i+200)
	return s[from:to]
}

// wire is a replica's connection to the API server, which a test can
// disturb: hold the watch of the sessions (the replica's cache falls
// behind), answer every request for a Secret with 503 (the secret
// store does not answer), or answer whatever makes a Secret itself.
type wire struct {
	secretsDown atomic.Bool
	// makesSecret answers a request that makes a Secret, in the store's place;
	// nil: the store does.
	makesSecret atomic.Pointer[func(*http.Request) *http.Response]

	mu   sync.Mutex
	held chan struct{}
}

// hold stops the watch of the sessions from delivering events until
// release.
func (w *wire) hold() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.held == nil {
		w.held = make(chan struct{})
	}
}

// release lets the watch of the sessions deliver again.
func (w *wire) release() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.held != nil {
		close(w.held)
		w.held = nil
	}
}

// wait blocks while the watch is held.
func (w *wire) wait() {
	w.mu.Lock()
	ch := w.held
	w.mu.Unlock()
	if ch != nil {
		<-ch
	}
}

// wrap is the replica's rest.Config's transport wrapper.
func (w *wire) wrap(rt http.RoundTripper) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if w.secretsDown.Load() && strings.Contains(req.URL.Path, "/secrets") {
			return storeDown(req), nil
		}
		if f := w.makesSecret.Load(); f != nil && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/secrets") {
			return (*f)(req), nil
		}
		resp, err := rt.RoundTrip(req)
		if err != nil || !isSessionWatch(req) {
			return resp, err
		}
		resp.Body = &heldBody{ReadCloser: resp.Body, w: w}
		return resp, nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// isSessionWatch says whether req watches the MeshiSessions.
func isSessionWatch(req *http.Request) bool {
	w := req.URL.Query().Get("watch")
	return strings.HasSuffix(req.URL.Path, "/meshisessions") && (w == "true" || w == "1")
}

// heldBody is a watch's body that delivers nothing while its wire holds.
type heldBody struct {
	io.ReadCloser
	w *wire
}

func (b *heldBody) Read(p []byte) (int, error) {
	b.w.wait()
	n, err := b.ReadCloser.Read(p)
	// What arrived while held waits too.
	b.w.wait()
	return n, err
}

// storeDown is the API server's answer when it cannot serve: 503 without
// Retry-After, which client-go does not retry.
func storeDown(req *http.Request) *http.Response {
	return storeAnswer(req, http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, "the API server does not answer (authtest)")
}

// storeAnswer is the API server's answer when it does not do what req asks.
func storeAnswer(req *http.Request, code int, reason metav1.StatusReason, message string) *http.Response {
	body, _ := json.Marshal(&metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Message: message, Reason: reason, Code: int32(code),
	})
	return &http.Response{
		Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), StatusCode: code,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}
