// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// completed are the options of a command line, with $MESHI_DATABASE.
func completed(t *testing.T, variable string, args ...string) (Options, error) {
	t.Helper()
	o := DefaultOptions()
	fs := flag.NewFlagSet("meshi", flag.ContinueOnError)
	o.BindFlags(fs)
	config.RegisterFlags(fs) // --kubeconfig
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parsing %v: %v", args, err)
	}
	getenv := func(name string) string {
		switch name {
		case DatabaseVariable:
			return variable
		case ContainerVariable: // and this is none
		default:
			t.Errorf("$%s was read", name)
		}
		return ""
	}
	if err := o.CompleteFlags(fs, getenv); err != nil {
		return o, err
	}
	return o.Complete()
}

// TestCommandSite: a command knows which files the flags name, and that a
// meshi that does not run may have its tokens elsewhere when none does.
func TestCommandSite(t *testing.T) {
	const db = "--database=sqlite:/srv/meshi/inventory.db"
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want command.Files
	}{
		{[]string{db}, command.Files{KeyFile: "/srv/meshi/inventory.db.key", TokensDir: "/srv/meshi/tokens", DefaultTokensDir: true}},
		{[]string{db, "--tokens-dir=/t", "--auth-config=auth.yaml"}, command.Files{KeyFile: "/srv/meshi/inventory.db.key", TokensDir: "/t", AuthConfig: filepath.Join(dir, "auth.yaml")}},
	} {
		opts, err := completed(t, "", c.args...)
		if err != nil {
			t.Fatal(err)
		}
		site, err := CommandSite(opts)
		if err != nil {
			t.Fatal(err)
		}
		if site.Files != c.want {
			t.Errorf("%v: the files are %+v, want %+v", c.args, site.Files, c.want)
		}
		if files := opts.commandFiles("/srv/meshi/inventory.db"); files.DefaultTokensDir {
			t.Errorf("%v: a running meshi does not know where its tokens are", c.args)
		}
	}
	if site, err := CommandSite(DefaultOptions()); site != nil || err != nil {
		t.Errorf("without a database: %+v %v", site, err)
	}
}

// TestDatabaseFlags: what --database and $MESHI_DATABASE change, and that
// a flag that is given counts.
func TestDatabaseFlags(t *testing.T) {
	const db = "--database=sqlite:/srv/meshi/inventory.db"
	for _, c := range []struct {
		name, variable string
		args           []string
		want           func(o *Options)
		makeTokens     bool
	}{
		{name: "none", want: func(*Options) {}},
		{name: "none, with other flags", args: []string{"--tokens-dir=/t", "--leader-elect"}, want: func(o *Options) { o.TokensDir, o.LeaderElect = "/t", true }},
		{name: "the flag", args: []string{db}, makeTokens: true, want: func(o *Options) { onDatabase(o, "/srv/meshi/inventory.db") }},
		{name: "the variable", variable: "sqlite:/srv/meshi/inventory.db", makeTokens: true, want: func(o *Options) {
			onDatabase(o, "/srv/meshi/inventory.db")
			o.databaseFrom = "$MESHI_DATABASE"
		}},
		{name: "both", variable: "sqlite:/other.db", args: []string{db}, makeTokens: true, want: func(o *Options) { onDatabase(o, "/srv/meshi/inventory.db") }},
		{name: "addresses", args: []string{db, "--api-bind-address=:8080", "--metrics-bind-address=0"}, makeTokens: true, want: func(o *Options) {
			onDatabase(o, "/srv/meshi/inventory.db")
			o.APIBindAddress, o.MetricsBindAddress = ":8080", "0"
		}},
		{name: "a tokens directory", args: []string{db, "--tokens-dir=/t"}, want: func(o *Options) {
			onDatabase(o, "/srv/meshi/inventory.db")
			o.TokensDir, o.defaultTokens = "/t", false
		}},
		{name: "auth.yaml", args: []string{db, "--auth-config=/a/auth.yaml"}, want: func(o *Options) {
			onDatabase(o, "/srv/meshi/inventory.db")
			o.AuthConfig = "/a/auth.yaml"
		}},
		{name: "auth mode none", args: []string{db, "--auth-mode=none"}, want: func(o *Options) {
			onDatabase(o, "/srv/meshi/inventory.db")
			o.AuthMode = "none"
		}},
		{name: "auth mode token", args: []string{db, "--auth-mode=token"}, makeTokens: true, want: func(o *Options) { onDatabase(o, "/srv/meshi/inventory.db") }},
		{name: "a system namespace and a key file", args: []string{db, "--system-namespace=team-a", "--database-key-file=/k/key"}, makeTokens: true, want: func(o *Options) {
			onDatabase(o, "/srv/meshi/inventory.db")
			o.SystemNamespace, o.DatabaseKeyFile = "team-a", "/k/key"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := completed(t, c.variable, c.args...)
			if err != nil {
				t.Fatal(err)
			}
			want := DefaultOptions()
			want.DefaultNamespace, want.makeTokens = "default", c.makeTokens
			c.want(&want)
			if g, w := fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want); g != w {
				t.Errorf("options\n got %s\nwant %s", g, w)
			}
		})
	}
}

// onDatabase changes the defaults in o to those of a database in file.
func onDatabase(o *Options, file string) {
	o.Database = "sqlite:" + file
	o.APIBindAddress, o.HealthProbeBindAddress, o.MetricsBindAddress = "127.0.0.1:8080", "127.0.0.1:8081", "127.0.0.1:8082"
	o.TokensDir, o.SystemNamespace = filepath.Join(filepath.Dir(file), "tokens"), "meshi"
	o.defaultTokens = true
}

// TestDatabaseFlagsRefused: one that means nothing with a database is
// refused with a reason, and no value is repeated that could hold a
// password.
func TestDatabaseFlagsRefused(t *testing.T) {
	for _, c := range []struct {
		variable string
		args     []string
		want     string
	}{
		{args: []string{"--database=postgres:/meshi:" + "planted-password@db.example.com/meshi"}, want: "--database must be sqlite:<file>, such as sqlite:/var/lib/meshi/meshi.db, or the URL of a database on a PostgreSQL server, such as postgres://"},
		{variable: "mysql://meshi:planted-password@db.example.com/meshi", want: "$MESHI_DATABASE must be sqlite:<file>"},
		{args: []string{"--database=/srv/meshi.db"}, want: "--database must be sqlite:<file>"},
		{variable: "/srv/meshi.db", want: "$MESHI_DATABASE must be sqlite:<file>"},
		{args: []string{"--database="}, want: "--database is empty: write sqlite:<file>"},
		{variable: "sqlite:m.db", args: []string{"--database="}, want: "--database is empty: write sqlite:<file>"},
		{args: []string{"--database=", "--kubeconfig=/k"}, want: "--database is empty: write sqlite:<file>"},
		{args: []string{"--database=sqlite:"}, want: "--database names no file"},
		{variable: "sqlite:", want: "$MESHI_DATABASE names no file"},
		{args: []string{"--database=sqlite:///srv/meshi.db"}, want: "--database is no URL"},
		{args: []string{"--database-key-file=/k"}, want: "--database-key-file needs --database"},
		{args: []string{"--database-password-file=/p"}, want: "--database-password-file needs --database with the URL"},
		{args: []string{"--database=sqlite:m.db", "--database-password-file=/p"}, want: "--database-password-file does not go with --database: the database is a file"},
		{variable: "sqlite:m.db", args: []string{"--database-password-file="}, want: "--database-password-file is empty: name a file"},
		{args: []string{"--database=sqlite:m.db", "--database-key-file="}, want: "--database-key-file is empty: name a file"},
		{args: []string{"--database=sqlite:m.db", "--kubeconfig=/k"}, want: "--kubeconfig does not go with --database"},
		{variable: "sqlite:m.db", args: []string{"--kubeconfig=/k"}, want: "--kubeconfig does not go with $MESHI_DATABASE"},
		{args: []string{"--database=sqlite:m.db", "--leader-elect"}, want: "--leader-elect does not go with --database: only one meshi at a time has a database open"},
		{variable: "sqlite:m.db", args: []string{"--leader-elect"}, want: "--leader-elect does not go with $MESHI_DATABASE"},
		{args: []string{"--database=sqlite:m.db", "--leader-election-namespace=a"}, want: "--leader-election-namespace does not go with --database"},
		{variable: "sqlite:m.db", args: []string{"--leader-election-namespace=a"}, want: "--leader-election-namespace does not go with $MESHI_DATABASE"},
		{args: []string{"--database=sqlite:m.db", "--cluster-namespaces=clusters"}, want: "--cluster-namespaces does not go with --database: clusters need a meshi that runs in Kubernetes"},
		{variable: "sqlite:m.db", args: []string{"--cluster-namespaces=clusters"}, want: "--cluster-namespaces does not go with $MESHI_DATABASE"},
	} {
		_, err := completed(t, c.variable, c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("$MESHI_DATABASE=%s %v: %v, want %q", c.variable, c.args, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), "planted-password") {
			t.Errorf("%v: the message shows the password: %v", c.args, err)
		}
	}
}

// TestEveryFlagWithDatabase: for every flag there is a decision whether it
// works with a database or is refused. A new flag needs one too, here and
// in docs/design.md.
func TestEveryFlagWithDatabase(t *testing.T) {
	works := map[string]string{
		"api-bind-address": ":0", "health-probe-bind-address": ":0", "metrics-bind-address": ":0", "watch-namespaces": "a,b",
		"default-namespace": "a", "multi-namespace": "true", "default-sync-interval": "1h", "max-concurrent-operations": "2",
		"max-automatic-operations-per-account": "1", "acquisition-for-new-accounts": "false", "ump-storage": "http://127.0.0.1:9", "ump-rescue-version": "2026.12.16",
		"auth-mode": "none", "tokens-dir": "/t", "ui-dir": "/u", "auth-config": "/a/auth.yaml", "allowed-hosts": "meshi.example.com",
		"trusted-proxies": "192.0.2.0/24", "node-addresses": "192.0.2.8", "proxy-user-header": "", "system-namespace": "a", "database-key-file": "/k",
		"sign-in": "password",
	}
	refused := map[string]string{"kubeconfig": "/k", "leader-elect": "true", "leader-election-namespace": "a", "cluster-namespaces": "c", "database-password-file": "/p"}
	fs := flag.NewFlagSet("meshi", flag.ContinueOnError)
	o := DefaultOptions()
	o.BindFlags(fs)
	config.RegisterFlags(fs)
	fs.VisitAll(func(f *flag.Flag) {
		if f.Name == "database" {
			return
		}
		value, ok := works[f.Name]
		bad, no := refused[f.Name]
		if ok == no {
			t.Errorf("--%s: decide whether it works with --database", f.Name)
			return
		}
		_, err := completed(t, "", "--database=sqlite:m.db", "--"+f.Name+"="+value+bad)
		if ok && err != nil {
			t.Errorf("--%s=%s: %v", f.Name, value, err)
		}
		if no && (err == nil || !strings.Contains(err.Error(), "--"+f.Name)) {
			t.Errorf("--%s=%s: %v", f.Name, bad, err)
		}
		// On a server the password is the only difference.
		_, err = completed(t, "", "--database=postgres://meshi@db.example.com/meshi", "--database-key-file=/k", "--"+f.Name+"="+value+bad)
		if (ok || f.Name == "database-password-file") && err != nil {
			t.Errorf("on a server, --%s=%s: %v", f.Name, value+bad, err)
		}
		if no && f.Name != "database-password-file" && (err == nil || !strings.Contains(err.Error(), "--"+f.Name)) {
			t.Errorf("on a server, --%s=%s: %v", f.Name, bad, err)
		}
	})
}

// TestMakeTokens: new ones where there is nothing, private, and never in
// the place of others. An empty directory stays where it is, and so does a
// symbolic link to one: an operator has put it there.
func TestMakeTokens(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	log := &syncBuffer{}
	logger := ctrlzap.New(ctrlzap.WriteTo(log))
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, there := range []string{"nothing", "a directory", "a link"} {
		before := dir
		switch there {
		case "a directory":
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		case "a link":
			before = filepath.Join(t.TempDir(), "elsewhere")
			if err := errors.Join(os.Mkdir(before, 0o755), os.Symlink(before, dir)); err != nil {
				if runtime.GOOS == "windows" {
					continue // which may not allow it
				}
				t.Fatal(err)
			}
		}
		old, _ := os.Lstat(dir)
		empty, _ := os.Stat(before)
		if err := makeTokens(dir, logger); err != nil {
			t.Fatal(err)
		}
		if now, err := os.Lstat(dir); err != nil || old != nil && !os.SameFile(old, now) {
			t.Errorf("%s was replaced by %v (%v)", there, now, err)
		}
		if now, err := os.Stat(dir); err != nil || empty != nil && !os.SameFile(empty, now) {
			t.Errorf("%s: the tokens are in another directory, %v (%v)", there, now, err)
		}
		admin, viewer := read("admin"), read("viewer")
		for _, token := range []string{admin, viewer} {
			if !regexp.MustCompile(`^[0-9a-f]{64}\n$`).MatchString(token) {
				t.Errorf("a token has %d characters, or others than hexadecimal digits", len(token))
			}
			if strings.Contains(log.String(), strings.TrimSpace(token)) {
				t.Error("the log has a token")
			}
		}
		if admin == viewer {
			t.Error("both roles have the same token")
		}
		if l := log.String(); !strings.Contains(l, filepath.Join(dir, "admin")) || !strings.Contains(l, filepath.Join(dir, "viewer")) {
			t.Errorf("the log does not name the files: %s", l)
		}
		if runtime.GOOS != "windows" {
			for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "admin"): 0o600, filepath.Join(dir, "viewer"): 0o600} {
				if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
					t.Errorf("%s: %v, %v, want %v", path, st, err, want)
				}
			}
		}
		// Again, and without the viewer's: nothing changes.
		if err := os.Remove(filepath.Join(dir, "viewer")); err != nil {
			t.Fatal(err)
		}
		if err := makeTokens(dir, logger); err != nil {
			t.Fatal(err)
		}
		if read("admin") != admin {
			t.Error("a second start replaced the admin token")
		}
		if entries, err := os.ReadDir(filepath.Dir(dir)); err != nil || len(entries) != 1 {
			t.Errorf("beside the directory there are %v, %v", entries, err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Errorf("a role that was off got a token: %v, %v", entries, err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
}

// TestMakeTokensFails: the error says where, and nothing half made stays
// that the next start would take for an operator's.
func TestMakeTokensFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("this user may write everywhere")
	}
	dir := filepath.Join(t.TempDir(), "tokens")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), dir); err != nil {
		t.Fatal(err)
	}
	if err := makeTokens(dir, logr.Discard()); err == nil || !strings.Contains(err.Error(), dir+" is a symbolic link that leads to no directory") {
		t.Errorf("a link to nothing: %v", err)
	}
	if _, err := os.Readlink(dir); err != nil {
		t.Errorf("the link is gone: %v", err)
	}

	// Both names are taken already, as when somebody writes a token at the
	// same moment: theirs stays, and one of meshi's does not.
	dir = t.TempDir()
	const theirs = "a token of an operator"
	if err := os.WriteFile(filepath.Join(dir, "viewer"), []byte(theirs), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fillTokens(dir); !errors.Is(err, os.ErrExist) {
		t.Errorf("a name that is taken: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "viewer")); err != nil || string(b) != theirs {
		t.Errorf("the operator's token is now %q (%v)", b, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("after the failure there are %v (%v)", entries, err)
	}
}

// databaseMeshi is a meshi in this process that keeps everything in a
// database of the test.
type databaseMeshi struct {
	t                    *testing.T
	opts                 Options
	log                  *syncBuffer
	db                   *Database
	stop                 func()
	api, health, metrics string // URLs
}

// startOnDatabase starts a meshi on the database in dir.
func startOnDatabase(t *testing.T, dir string, args ...string) *databaseMeshi {
	t.Helper()
	m := &databaseMeshi{t: t, log: &syncBuffer{}}
	api, health, metrics := testport.Addr(t), testport.Addr(t), testport.Addr(t)
	m.api, m.health, m.metrics = "http://"+api, "http://"+health, "http://"+metrics
	opts, err := completed(t, "", slices.Concat([]string{
		"--database=sqlite:" + filepath.Join(dir, "meshi.db"), "--ump-storage=" + noStorage,
		"--api-bind-address=" + api, "--health-probe-bind-address=" + health, "--metrics-bind-address=" + metrics,
	}, args)...)
	if err != nil {
		t.Fatal(err)
	}
	opts.Logger, opts.AuditLog, opts.skipNameValidation = ctrlzap.New(ctrlzap.WriteTo(m.log)), m.log, true
	m.opts = opts
	if m.db, err = OpenDatabase(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.db.Run(ctx, opts) }()
	stopped := false
	m.stop = func() {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := errors.Join(<-done, m.db.Close()); err != nil {
			t.Errorf("stopping: %v", err)
		}
	}
	t.Cleanup(m.stop)
	waitFor(t, "readiness", time.Minute, func() error {
		code, body, err := get(m.health+"/readyz", "")
		if err == nil && code != http.StatusOK {
			err = fmt.Errorf("/readyz %d: %s", code, body)
		}
		return err
	})
	return m
}

// token is the token that meshi made for role.
func (m *databaseMeshi) token(role string) string {
	m.t.Helper()
	b, err := os.ReadFile(filepath.Join(m.opts.TokensDir, role))
	if err != nil {
		m.t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// send sends a request with the admin token, and returns the status and
// the body.
func (m *databaseMeshi) send(method, path, body string) (int, string) {
	m.t.Helper()
	return m.request(method, path, body, m.token("admin"))
}

// post is send for somebody who has no token yet.
func (m *databaseMeshi) post(path, body string) (int, string) {
	m.t.Helper()
	return m.request(http.MethodPost, path, body, "")
}

func (m *databaseMeshi) request(method, path, body, token string) (int, string) {
	m.t.Helper()
	req, err := http.NewRequest(method, m.api+path, strings.NewReader(body))
	if err != nil {
		m.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apiserver.CSRFHeader, "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		m.t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// notifySocket is systemd's socket for what a service says: each call
// returns the next word.
func notifySocket(t *testing.T) func() string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "notify")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	t.Setenv("NOTIFY_SOCKET", socket)
	return func() string {
		b := make([]byte, 100)
		_ = l.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := l.Read(b)
		if err != nil {
			t.Error(err)
		}
		return string(b[:n])
	}
}

// TestRunOnDatabase: the tokens that the first start made, the readiness
// check, the metrics, the word that meshi is ready, in the log and for
// systemd, and everything again after a second start.
func TestRunOnDatabase(t *testing.T) {
	dir := t.TempDir()
	systemd := notifySocket(t)
	m := startOnDatabase(t, dir, "--sign-in=token")
	var info struct{ Role, Storage string }
	code, body := m.send(http.MethodGet, "/api/v1/info", "")
	if err := json.Unmarshal([]byte(body), &info); err != nil || code != http.StatusOK || info.Role != "admin" || info.Storage != "sqlite" {
		t.Errorf("info: %d %s (%v)", code, body, err)
	}
	if code, body, err := get(m.api+"/api/v1/info", m.token("viewer")); err != nil || code != http.StatusOK || !strings.Contains(body, `"role":"viewer"`) {
		t.Errorf("info for the viewer: %d %s (%v)", code, body, err)
	}
	if code, body, err := get(m.health+"/readyz/database", ""); err != nil || code != http.StatusOK {
		t.Errorf("the readiness check of the database: %d %s (%v)", code, body, err)
	}
	if code, body, err := get(m.api+"/readyz", ""); err != nil || code != http.StatusOK || body != "ok" {
		t.Errorf("readiness on the API port: %d %s (%v)", code, body, err)
	}
	if code, _, _ := get(m.health+"/healthz/database", ""); code != http.StatusNotFound {
		t.Errorf("the liveness has a check of the database: %d", code)
	}
	if code, body := m.send(http.MethodPost, "/api/v1/osprofiles", `{"name":"web","yaml":"os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n"}`); code != http.StatusCreated {
		t.Fatalf("a profile: %d %s", code, body)
	}
	code, text, err := get(m.metrics+"/metrics", "")
	if err != nil || code != http.StatusOK {
		t.Fatalf("the metrics: %d, %v", code, err)
	}
	for _, want := range []string{`meshi_database_size_bytes{file="database"} `, `meshi_database_size_bytes{file="log"} `,
		`meshi_database_request_duration_seconds_count{type="read"} `, `meshi_database_request_duration_seconds_count{type="write"} `,
		`meshi_database_errors_total{type="write"} 0`, "meshi_database_last_write_timestamp_seconds "} {
		if !strings.Contains(text, "\n"+want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	waitFor(t, "the word that meshi is ready", 10*time.Second, func() error {
		if l := m.log.String(); !strings.Contains(l, "meshi is ready: open "+m.api+" and sign in with the admin token; it is in the file "+filepath.Join(dir, "tokens", "admin")) {
			return fmt.Errorf("the log has\n%s", l)
		}
		return nil
	})
	if n := strings.Count(m.log.String(), "Back this file up, and apart from the database"); n != 1 {
		t.Errorf("the log speaks of the key file's backup %d times", n)
	}
	admin := m.token("admin")
	if got := systemd(); got != "READY=1" {
		t.Errorf("systemd got %q", got)
	}
	m.stop()
	if got := systemd(); got != "STOPPING=1" {
		t.Errorf("systemd got %q at the end", got)
	}
	if strings.Contains(m.log.String(), admin) {
		t.Error("the log has the admin token")
	}

	m = startOnDatabase(t, dir)
	if m.token("admin") != admin {
		t.Error("the second start made another admin token")
	}
	if code, body := m.send(http.MethodGet, "/api/v1/osprofiles/default/web", ""); code != http.StatusOK || !strings.Contains(body, "lvm-linear") {
		t.Errorf("the profile after the second start: %d %s", code, body)
	}
	if l := m.log.String(); strings.Contains(l, "made ") {
		t.Errorf("the second start made something:\n%s", l)
	}
	// A database that is gone is not ready, and still alive. The log has
	// the cause, once, and the metrics count it.
	if err := m.db.store.Close(); err != nil {
		t.Error(err)
	}
	for range 2 {
		if code, body, _ := get(m.health+"/readyz", ""); code != http.StatusInternalServerError || !strings.Contains(body, "[-]database failed") {
			t.Errorf("readiness without the database: %d %s", code, body)
		}
	}
	// The API port says so too, and no more: anybody can ask it. Its answers
	// count for a second.
	waitFor(t, "/readyz of the API port without the database", 30*time.Second, func() error {
		if code, body, err := get(m.api+"/readyz", ""); err != nil || code != http.StatusServiceUnavailable || body != "not ready" {
			return fmt.Errorf("%d %q (%v)", code, body, err)
		}
		return nil
	})
	if code, body, err := get(m.api+"/healthz", ""); err != nil || code != http.StatusOK || body != "ok" {
		t.Errorf("liveness on the API port without the database: %d %q (%v)", code, body, err)
	}
	if l := m.log.String(); len(regexp.MustCompile(`"level":"error".*"logger":"database".*the database cannot be read.*"error":"sql: database is closed"`).FindAllString(l, -1)) != 1 {
		t.Errorf("the log lacks the cause, or repeats it:\n%s", l)
	}
	if _, text, _ := get(m.metrics+"/metrics", ""); !regexp.MustCompile(`meshi_database_errors_total\{type="read"\} [1-9]`).MatchString(text) {
		t.Error("the metrics count no failed read")
	}
	if code, _, _ := get(m.health+"/healthz", ""); code != http.StatusOK {
		t.Errorf("liveness without the database: %d", code)
	}
}

// TestMetricsAddressTaken: a meshi that cannot listen for its metrics does
// not start, and systemd never hears that it is ready.
func TestMetricsAddressTaken(t *testing.T) {
	systemd, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: filepath.Join(shortDir(t), "notify"), Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer systemd.Close()
	t.Setenv("NOTIFY_SOCKET", systemd.LocalAddr().String())
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	log := &syncBuffer{}
	opts, err := completed(t, "", "--database=sqlite:"+filepath.Join(t.TempDir(), "meshi.db"), "--ump-storage="+noStorage,
		"--api-bind-address=127.0.0.1:0", "--health-probe-bind-address=0", "--metrics-bind-address="+other.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	opts.Logger, opts.AuditLog, opts.skipNameValidation = ctrlzap.New(ctrlzap.WriteTo(log)), log, true
	db, err := OpenDatabase(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err = db.Run(ctx, opts)
	if err == nil || !strings.HasPrefix(err.Error(), "the metrics (--metrics-bind-address): listen tcp "+other.Addr().String()+": ") {
		t.Errorf("with the port taken: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
	_ = systemd.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	word := make([]byte, 100)
	if n, err := systemd.Read(word); err == nil {
		t.Errorf("systemd got %q", word[:n])
	}
	if l := log.String(); strings.Contains(l, "meshi is ready") {
		t.Errorf("the log has\n%s", l)
	}
}

// TestDatabaseOver: a newer meshi takes over the database while this one runs
// on it. It stops as when somebody stops it, and Run says why. That is about
// PostgreSQL alone. The test makes both of them, so the store comes in here.
func TestDatabaseOver(t *testing.T) {
	if testenv.Database() != testenv.Postgres {
		t.Skip("only one process at a time has a database file open")
	}
	dir, addr, health := shortDir(t), testport.Addr(t), testport.Addr(t)
	log := &syncBuffer{}
	opts, err := completed(t, "", "--database=sqlite:"+filepath.Join(dir, "meshi.db"), "--ump-storage="+noStorage,
		"--api-bind-address="+addr, "--health-probe-bind-address="+health, "--metrics-bind-address=0")
	if err != nil {
		t.Fatal(err)
	}
	opts.Logger, opts.AuditLog, opts.skipNameValidation = ctrlzap.New(ctrlzap.WriteTo(log)), log, true
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		t.Fatal(err)
	}
	at, drop, err := testpostgres.Create()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := drop(); err != nil {
			t.Error(err)
		}
	}()
	keys := filepath.Join(dir, "meshi.key")
	store, err := sqlstore.Open(t.Context(), sqlstore.Options{Postgres: testenv.Server(at), KeyFile: keys, CRDs: crds, Log: opts.Logger})
	if err != nil {
		t.Fatal(err)
	}
	db := &Database{store: store, log: opts.Logger, path: filepath.Join(dir, "meshi.db"), keyFile: keys, tokenFiles: map[string]fs.FileInfo{}}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- db.Run(ctx, opts) }()
	waitFor(t, "readiness", time.Minute, func() error {
		code, body, err := get("http://"+health+"/readyz", "")
		if err == nil && code != http.StatusOK {
			err = fmt.Errorf("/readyz %d: %s", code, body)
		}
		return err
	})
	if err := testpostgres.Run(at, `UPDATE meta SET object_version = object_version + 1, written_by = 'v0.2.0'`); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if want := "a newer meshi (v0.2.0) has taken over the database: update this one"; err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("it stopped with %v, want %q", err, want)
		}
	case <-time.After(time.Minute):
		t.Error("it goes on")
	}
	if t.Failed() {
		t.Logf("the log:\n%s", log)
	}
}

// TestDatabaseFailure: while the database takes no write, whoever wants
// one gets a 503 without the cause, which is in the log; reads go on; and
// when the reason is gone, writes do too. Here another program has locked
// the file, but a full disk ends in the same answer (internal/sqlstore,
// TestFullDisk).
func TestDatabaseFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a lock")
	}
	dir := t.TempDir()
	auth := filepath.Join(dir, "auth.yaml")
	addr := testport.Addr(t)
	if err := os.WriteFile(auth, []byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: http://"+addr+"\nlocal: {enabled: true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := filepath.Join(dir, "tokens")
	if err := os.Mkdir(tokens, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokens, "admin"), []byte(strings.Repeat("placeholder-", 4)), 0o600); err != nil {
		t.Fatal(err)
	}
	m := startOnDatabase(t, dir, "--auth-config="+auth, "--api-bind-address="+addr)
	m.api = "http://" + addr
	// What writes: one of the inventory's, and one of the sign-in's, which
	// makes a session.
	writes := map[string]string{
		"/api/v1/osprofiles":       `{"name":"web","yaml":"os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n"}`,
		"/api/v1/auth/login/token": `{"token":"` + m.token("admin") + `"}`,
	}

	other, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "meshi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	for path, body := range writes {
		code, answer := m.send(http.MethodPost, path, body)
		var e struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal([]byte(answer), &e); err != nil || code != http.StatusServiceUnavailable || e.Error.Code != "unavailable" ||
			!strings.HasPrefix(e.Error.Message, inprocess.UnavailableMessage) {
			t.Errorf("%s: %d %s (%v)", path, code, answer, err)
		}
		for _, word := range []string{"locked", "sqlite", "SQL", dir} {
			if strings.Contains(answer, word) {
				t.Errorf("%s: the answer names the cause (%s): %s", path, word, answer)
			}
		}
	}
	if l := m.log.String(); !strings.Contains(l, "the database failed") || !strings.Contains(l, "database is locked") {
		t.Errorf("the log lacks the cause:\n%s", l)
	}
	if code, body := m.send(http.MethodGet, "/api/v1/osprofiles", ""); code != http.StatusOK {
		t.Errorf("a read: %d %s", code, body)
	}
	for _, port := range []string{m.health, m.api} {
		if code, body, err := get(port+"/readyz", ""); err != nil || code != http.StatusOK || body != "ok" {
			t.Errorf("readiness, %s: %d %s (%v)", port, code, body, err)
		}
	}
	if _, text, _ := get(m.metrics+"/metrics", ""); !regexp.MustCompile(`meshi_database_errors_total\{type="write"\} [1-9]`).MatchString(text) {
		t.Error("the metrics count no error")
	}
	if _, err := other.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	for path, body := range writes {
		if code, answer := m.send(http.MethodPost, path, body); code != http.StatusCreated && code != http.StatusOK {
			t.Errorf("%s, with the lock gone: %d %s", path, code, answer)
		}
	}
	if l := m.log.String(); !strings.Contains(l, "meshi is ready: open "+m.api+" and sign in; the admin token is one way, and it is in the file ") {
		t.Errorf("the log has another word that meshi is ready:\n%s", l)
	}
}

// TestSignInWithoutTokens: with --auth-config meshi makes no tokens. The
// word that meshi is ready has the commands that let the first person in,
// and they do. Where auth.yaml has turned tokens off, it names none.
func TestSignInWithoutTokens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	for _, uiSignIn := range []bool{true, false} {
		dir := shortDir(t)
		auth, addr := filepath.Join(dir, "auth.yaml"), testport.Addr(t)
		if err := os.WriteFile(auth, fmt.Appendf(nil, "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: http://%s\n"+
			"local: {enabled: true, bootstrap: {username: alice}}\ntokens: {uiSignIn: %v}\n", addr, uiSignIn), 0o600); err != nil {
			t.Fatal(err)
		}
		m := startOnDatabase(t, dir, "--auth-config="+auth, "--api-bind-address="+addr)
		m.api = "http://" + addr
		ready := regexp.MustCompile(`"msg":"meshi is ready: (.*?)"`)
		waitFor(t, "the word that meshi is ready", 10*time.Second, func() error {
			if l := m.log.String(); !ready.MatchString(l) {
				return fmt.Errorf("the log has\n%s", l)
			}
			return nil
		})
		said := ready.FindStringSubmatch(m.log.String())[1]
		database := " --database sqlite:" + filepath.Join(dir, "meshi.db") + "'"
		want := "open " + m.api + " and sign in; 'meshi user initial-password" + database + " shows the first administrator's one-time password while there is one"
		if uiSignIn {
			want = "open " + m.api + " and sign in; if nobody can yet, 'meshi user initial-password" + database + " shows the first administrator's one-time password, " +
				"and 'meshi token rotate admin" + database + " makes an admin token"
		}
		if said != want {
			t.Errorf("with uiSignIn %v the log says\n%s, want\n%s", uiSignIn, said, want)
		}
		// They work as soon as the log has them.
		commands := regexp.MustCompile(`'meshi ([^']+)'`).FindAllStringSubmatch(said, -1)
		password := strings.TrimSpace(runCommand(t, strings.Fields(commands[0][1])...))
		if code, body := m.post("/api/v1/auth/login/password", `{"username":"alice","password":"`+password+`"}`); code != http.StatusOK {
			t.Errorf("the sign-in of alice: %d %s", code, body)
		}
		if uiSignIn {
			runCommand(t, strings.Fields(commands[1][1])...)
			waitFor(t, "the sign-in with the new token", 30*time.Second, func() error {
				if code, body := m.post("/api/v1/auth/login/token", `{"token":"`+m.token("admin")+`"}`); code != http.StatusOK {
					return fmt.Errorf("%d %s", code, body)
				}
				return nil
			})
		}
		m.stop()
		if l := m.log.String(); strings.Contains(l, password) || !strings.Contains(l, `"command":"user initial-password"`) {
			t.Errorf("the log has the password, or no word of the command:\n%s", l)
		}
	}
}

// TestInitialPasswordAtOnce: the command that shows the first
// administrator's password works from the moment on that meshi has its
// socket, which is before that password is there. People type it right
// after docker compose up.
func TestInitialPasswordAtOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	dir := shortDir(t)
	auth, database := filepath.Join(dir, "auth.yaml"), filepath.Join(dir, "meshi.db")
	if err := os.WriteFile(auth, []byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: https://meshi.example.com\n"+
		"local: {enabled: true, bootstrap: {username: alice}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		code      int
		out, errs string
	}
	done := make(chan result, 1)
	go func() {
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if _, err := os.Lstat(database + ".sock"); err == nil {
				break
			}
		}
		code, out, errs := tryCommand(t.Context(), "user", "initial-password", "--database=sqlite:"+database)
		done <- result{code, out, errs}
	}()
	startOnDatabase(t, dir, "--auth-config="+auth)
	if got := <-done; got.code != 0 || len(strings.TrimSpace(got.out)) < 10 || !strings.Contains(got.errs, "This is the one-time password of alice") {
		t.Errorf("the code %d\n%s", got.code, got.errs)
	}
}

// shortDir is a directory whose name has room for that of a socket in it.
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

// runCommand runs one of meshi's commands, and returns its output.
func runCommand(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errs := tryCommand(t.Context(), args...)
	if code != 0 {
		t.Fatalf("meshi %v: the code %d\n%s", args, code, errs)
	}
	return out
}

// tryCommand is runCommand for a command that may fail.
func tryCommand(ctx context.Context, args ...string) (code int, output, words string) {
	var out, errs strings.Builder
	opts := DefaultOptions()
	opts.AuditLog, opts.Logger = &errs, logr.Discard()
	m := command.Main{In: strings.NewReader(""), Out: &out, Err: &errs, Flags: func(fs *flag.FlagSet) func() (*command.Site, error) {
		opts.BindCommandFlags(fs)
		return func() (*command.Site, error) {
			if err := opts.CompleteFlags(fs, func(string) string { return "" }); err != nil {
				return nil, err
			}
			return CommandSite(opts)
		}
	}}
	code = m.Run(ctx, args)
	return code, out.String(), errs.String()
}

// TestNewTokenFiles: an operator writes a token while meshi runs, and with
// the usual umask everybody on the machine can read it. meshi takes it,
// and the log warns once of each such file, with auth.yaml and without.
// Of a private one it does not.
func TestNewTokenFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("files have no such modes")
	}
	if testing.Short() {
		t.Skip("meshi looks at the files every 5 seconds only")
	}
	for _, withAuth := range []bool{true, false} {
		t.Run(fmt.Sprintf("auth.yaml %v", withAuth), func(t *testing.T) {
			dir := t.TempDir()
			tokens := filepath.Join(dir, "tokens")
			args := []string{"--tokens-dir=" + tokens} // meshi makes none in one that is named
			if withAuth {
				auth := filepath.Join(dir, "auth.yaml")
				if err := os.WriteFile(auth, []byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--auth-config="+auth)
			}
			m := startOnDatabase(t, dir, args...)
			waitFor(t, "the word about the missing token", 10*time.Second, func() error {
				const want = "but there is no admin token to sign in with: 'meshi token rotate admin --database sqlite:"
				if l := m.log.String(); !strings.Contains(l, want) {
					return fmt.Errorf("the log has\n%s", l)
				}
				return nil
			})
			if err := os.Mkdir(tokens, 0o700); err != nil {
				t.Fatal(err)
			}
			// write puts new tokens into the files of the roles, as new files,
			// and waits until meshi takes them.
			write := func(modes map[string]os.FileMode) {
				t.Helper()
				values := map[string]string{}
				for role, mode := range modes {
					file := filepath.Join(tokens, role)
					values[role] = fmt.Sprintf("placeholder-token-%s-%d", role, time.Now().UnixNano())
					if err := errors.Join(os.WriteFile(file+".new", []byte(values[role]), 0o600), os.Chmod(file+".new", mode), os.Rename(file+".new", file)); err != nil {
						t.Fatal(err)
					}
				}
				for role, value := range values {
					waitFor(t, "the new token of "+role, 30*time.Second, func() error {
						code, body, err := get(m.api+"/api/v1/info", value)
						if err == nil && code == http.StatusOK {
							return nil
						}
						// Not too often: meshi refuses an address for a while after
						// 30 tokens that it does not know.
						time.Sleep(time.Second)
						return fmt.Errorf("%d %s (%v)", code, body, err)
					})
					if strings.Contains(m.log.String(), value) {
						t.Error("the log has the token")
					}
				}
			}
			warnings := func() (roles []string) {
				for _, w := range regexp.MustCompile(`WARNING: other users have rights on this token file, and whoever reads it can use the API as (\w+): .*?"file":"(.*?)"`).FindAllStringSubmatch(m.log.String(), -1) {
					if w[2] != filepath.Join(tokens, w[1]) {
						t.Errorf("the warning of %s names %s", w[1], w[2])
					}
					roles = append(roles, w[1])
				}
				return roles
			}
			check := func(when string, want ...string) {
				t.Helper()
				if got := warnings(); !slices.Equal(got, want) {
					t.Errorf("%s the log warns of %v, want %v", when, got, want)
				}
			}
			write(map[string]os.FileMode{"admin": 0o600, "viewer": 0o644})
			check("with a private token and an open one", "viewer")
			write(map[string]os.FileMode{"admin": 0o640}) // and no second word of the viewer's
			check("with another one", "viewer", "admin")

			m.stop()
			m = startOnDatabase(t, dir, args...)
			if code, body := m.send(http.MethodGet, "/api/v1/info", ""); code != http.StatusOK {
				t.Errorf("info after the second start: %d %s", code, body)
			}
			check("after the second start", "admin", "viewer")
		})
	}
}

// TestDatabaseInUseForAMoment: a start waits for the command that has the
// database open, and the log says of a database that the command has made,
// as a restore does, that meshi has opened it. Who stops meshi meanwhile
// does not wait.
func TestDatabaseInUseForAMoment(t *testing.T) {
	dir := t.TempDir()
	open := func(ctx context.Context, name string) (string, error) {
		t.Helper()
		opts, err := completed(t, "", "--database=sqlite:"+filepath.Join(dir, name), "--database-key-file="+filepath.Join(dir, "key"), "--api-bind-address="+testport.Addr(t))
		if err != nil {
			t.Fatal(err)
		}
		log := &syncBuffer{}
		opts.Logger = ctrlzap.New(ctrlzap.WriteTo(log))
		db, err := OpenDatabase(ctx, opts)
		if err == nil {
			err = db.Close()
		}
		return log.String(), err
	}
	if l, err := open(t.Context(), "first.db"); err != nil || !strings.Contains(l, "made a new, empty database") {
		t.Fatalf("the first start: %v\n%s", err, l)
	}
	file := filepath.Join(dir, "meshi.db")
	lock, err := sqlstore.OpenFile(file, true)
	if err != nil || lock.InUse() {
		t.Fatalf("the lock: %v", err)
	}

	stopped, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	begin := time.Now()
	if _, err := open(stopped, "meshi.db"); !errors.Is(err, sqlstore.ErrInUse) || time.Since(begin) > lockWait/2 {
		t.Errorf("a start that is stopped ended after %v with %v", time.Since(begin), err)
	}

	done := make(chan error, 1)
	time.AfterFunc(time.Second, func() {
		done <- errors.Join(os.Rename(filepath.Join(dir, "first.db"), file), lock.Close())
	})
	l, err := open(t.Context(), "meshi.db")
	if err := errors.Join(err, <-done); err != nil {
		t.Fatalf("a start beside a command: %v", err)
	}
	if !strings.Contains(l, "opened the database") || strings.Contains(l, "made a new, empty database") {
		t.Errorf("the log says\n%s", l)
	}
}

// TestOpenDatabaseWarnings: rights that others have on the files are taken
// away from meshi's own, and named for an operator's. Those on the
// directories are the operator's too, and mean as much.
func TestOpenDatabaseWarnings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("files have no such modes")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // whatever the umask
		t.Fatal(err)
	}
	open := func(args ...string) string {
		t.Helper()
		opts, err := completed(t, "", append([]string{"--database=sqlite:" + filepath.Join(dir, "meshi.db"), "--api-bind-address=" + testport.Addr(t)}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		log := &syncBuffer{}
		opts.Logger = ctrlzap.New(ctrlzap.WriteTo(log))
		db, err := OpenDatabase(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		// Its configuration works, and no request is for a cluster.
		if c, err := client.New(db.Config(), client.Options{}); err != nil || !inprocess.IsConfig(db.Config()) {
			t.Errorf("the client %v, %v", c, err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
		return log.String()
	}
	if l := open("--sign-in=token"); strings.Contains(l, "WARNING") {
		t.Errorf("the first start warns:\n%s", l)
	}
	admin, file, key := filepath.Join(dir, "tokens", "admin"), filepath.Join(dir, "meshi.db"), filepath.Join(dir, "meshi.db.key")
	for _, name := range []string{admin, file, key} {
		if err := os.Chmod(name, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := open("--tokens-dir=" + filepath.Join(dir, "tokens"))
	for name, want := range map[string]string{admin: "-rw-r--r--", file: "-rw-------", key: "-rw-------"} {
		if !regexp.MustCompile(`WARNING: .*` + regexp.QuoteMeta(name+`"`)).MatchString(l) {
			t.Errorf("no warning of %s:\n%s", name, l)
		}
		if st, err := os.Stat(name); err != nil || st.Mode().String() != want {
			t.Errorf("%s is now %v (%v), want %s", name, st.Mode(), err, want)
		}
	}
	if strings.Contains(l, "this directory") {
		t.Errorf("a warning of a private directory:\n%s", l)
	}

	// Others may write where the database, the key and the tokens are; and
	// in the directory that the database's name is a link in.
	shared, tokens, links := filepath.Join(dir, "shared"), filepath.Join(dir, "tokens"), filepath.Join(dir, "links")
	link := filepath.Join(links, "meshi.db")
	if err := errors.Join(os.Mkdir(shared, 0o700), os.Mkdir(links, 0o700), os.Symlink(file, link), os.Rename(key, filepath.Join(shared, "key"))); err != nil {
		t.Fatal(err)
	}
	dirs := []string{dir, shared, tokens, links}
	args := []string{"--database=sqlite:" + link, "--database-key-file=" + filepath.Join(shared, "key"), "--tokens-dir=" + tokens}
	warned := func() (names []string) {
		for _, m := range regexp.MustCompile(`WARNING: other users can write in this directory.*?"directory":"(.*?)"`).FindAllStringSubmatch(open(args...), -1) {
			names = append(names, m[1])
		}
		return names
	}
	if got := warned(); len(got) != 0 {
		t.Errorf("warnings of private directories: %v", got)
	}
	for _, name := range dirs {
		if err := os.Chmod(name, 0o777); err != nil {
			t.Fatal(err)
		}
		got := warned()
		want := name
		if name == dir { // which the link leads to
			want, _ = filepath.EvalSymlinks(dir)
		}
		if !slices.Equal(got, []string{want}) {
			t.Errorf("with %s open to others, there are warnings of %v", name, got)
		}
		if st, err := os.Stat(name); err != nil || st.Mode().Perm() != 0o777 {
			t.Errorf("the mode of %s is now %v (%v)", name, st.Mode(), err)
		}
		if err := os.Chmod(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}
