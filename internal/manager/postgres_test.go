// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/testport"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// exampleKeys is the flag that every meshi on a server needs.
const exampleKeys = "--database-key-file=/var/lib/meshi/meshi.key"

// TestPostgresFlags: what the URL of a server changes.
func TestPostgresFlags(t *testing.T) {
	const db = "--database=postgres://meshi@db.example.com/meshi"
	for _, c := range []struct {
		name, variable string
		args           []string
		want           func(o *Options)
	}{
		{name: "the flag", args: []string{db, exampleKeys, "--database-password-file=/p"}, want: func(o *Options) {
			o.DatabasePasswordFile, o.makeTokens = "/p", true
		}},
		{name: "the variable, with a password", variable: "postgresql://meshi:planted@db.example.com/meshi", args: []string{exampleKeys}, want: func(o *Options) {
			o.Database, o.databaseFrom, o.makeTokens = "postgresql://meshi:planted@db.example.com/meshi", "$MESHI_DATABASE", true
		}},
		{name: "a tokens directory", args: []string{db, exampleKeys, "--tokens-dir=/t"}, want: func(o *Options) {
			o.TokensDir, o.tokenSecret, o.defaultTokens = "/t", false, false
		}},
		{name: "no tokens", args: []string{db, exampleKeys, "--tokens-dir="}, want: func(o *Options) {
			o.tokenSecret, o.defaultTokens = false, false
		}},
		// They are read, and nobody makes them.
		{name: "auth.yaml", args: []string{db, exampleKeys, "--auth-config=/a/auth.yaml"}, want: func(o *Options) { o.AuthConfig = "/a/auth.yaml" }},
		{name: "auth mode none", args: []string{db, exampleKeys, "--auth-mode=none"}, want: func(o *Options) { o.AuthMode = "none" }},
		{name: "an address in the network", args: []string{db, exampleKeys, "--api-bind-address=:8080"}, want: func(o *Options) {
			o.APIBindAddress, o.makeTokens = ":8080", true
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := completed(t, c.variable, c.args...)
			if err != nil {
				t.Fatal(err)
			}
			want := DefaultOptions()
			onDatabase(&want, "/f")
			want.DefaultNamespace, want.Database, want.DatabaseKeyFile, want.TokensDir, want.tokenSecret = "default", "postgres://meshi@db.example.com/meshi", "/var/lib/meshi/meshi.key", "", true
			c.want(&want)
			if g, w := fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want); g != w {
				t.Errorf("options\n got %s\nwant %s", g, w)
			}
		})
	}
}

// TestPostgresFlagsRefused: what is wrong is refused with a reason that has
// nothing of the URL.
func TestPostgresFlagsRefused(t *testing.T) {
	const db = "--database=postgres://meshi@db.example.com/meshi"
	for _, c := range []struct {
		variable string
		args     []string
		want     string
	}{
		{args: []string{"--database=postgres://meshi:planted@db.example.com/meshi", exampleKeys}, want: "--database has a password in it, and everybody on this machine can see the flags of a program"},
		{variable: "postgres://meshi:planted@db.example.com/meshi", args: []string{exampleKeys, "--database-password-file=/p"}, want: "$MESHI_DATABASE has a password in it, and --database-password-file names a file with one"},
		{variable: "postgres://meshi:planted@db.example.com/meshi?sslmode=prefer", args: []string{exampleKeys}, want: "$MESHI_DATABASE has sslmode=prefer, with which a connection may go on without TLS"},
		{variable: "postgres://meshi:planted@db.example.com/meshi?options=planted", args: []string{exampleKeys}, want: "$MESHI_DATABASE has the parameter options, which meshi does not take"},
		{variable: "postgres://meshi:planted/planted@db.example.com/meshi", args: []string{exampleKeys}, want: "$MESHI_DATABASE has an @ where none may be"},
		{args: []string{"--database=postgres://db.example.com", exampleKeys}, want: "--database names no database"},
		{variable: "sqlite:postgres://meshi:planted@db.example.com/meshi", args: []string{exampleKeys}, want: "$MESHI_DATABASE has a URL behind sqlite:, which is for a file: for a database on a PostgreSQL server leave that word out"},
		{args: []string{db, "--database-key-file=postgres://meshi:planted@db.example.com/meshi"}, want: "--database-key-file has the URL of a database, which is not repeated here"},
		{args: []string{"--allowed-hosts=postgresql://meshi:planted@db.example.com/meshi"}, want: "--allowed-hosts has the URL of a database, which is not repeated here"},
		{args: []string{db}, want: "a database on a PostgreSQL server needs --database-key-file"},
		{args: []string{db, "--database-key-file="}, want: "--database-key-file is empty"},
		{args: []string{db, exampleKeys, "--database-password-file="}, want: "--database-password-file is empty"},
		{args: []string{db, exampleKeys, "--leader-elect"}, want: "--leader-elect and --leader-election-namespace do not go with this database: every meshi on it takes part in an election in any case"},
		{args: []string{db, exampleKeys, "--leader-election-namespace=a"}, want: "do not go with this database"},
		{args: []string{db, exampleKeys, "--kubeconfig=/k"}, want: "--kubeconfig does not go with --database"},
		{args: []string{db, exampleKeys, "--tokens-dir=", "--sign-in=token"}, want: "--tokens-dir is empty"},
		{args: []string{db, exampleKeys, "--sign-in=two-factor", "--api-bind-address=192.0.2.7:8080"}, want: "--sign-in=two-factor is not possible here"},
	} {
		_, err := completed(t, c.variable, c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("$MESHI_DATABASE=%s %v: %v, want %q", c.variable, c.args, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), "planted") {
			t.Errorf("%v: the message shows the password: %v", c.args, err)
		}
	}
}

// TestCommandLine: a command that meshi prints finds the database, and has no
// password in it.
func TestCommandLine(t *testing.T) {
	was := serviceSettings
	t.Cleanup(func() { serviceSettings = was })
	serviceSettings = filepath.Join(t.TempDir(), "meshi.env")
	const passwordFile = "--database-password-file=/etc/meshi/db password"
	for _, c := range []struct {
		name, variable, settings string
		args                     []string
		want                     string
	}{
		{name: "flags", args: []string{"--database=postgres://meshi@db.example.com/meshi?sslrootcert=/etc/meshi/ca.pem&sslmode=verify-ca", exampleKeys, passwordFile},
			want: `meshi token show admin --database "postgres://meshi@db.example.com:5432/meshi?sslmode=verify-ca&sslrootcert=/etc/meshi/ca.pem" --database-password-file "/etc/meshi/db password" --database-key-file /var/lib/meshi/meshi.key`},
		{name: "a password in the variable", variable: "postgres://meshi:planted@db.example.com/meshi", args: []string{exampleKeys, "--auth-config=/a.yaml", "--system-namespace=team-a"},
			want: "meshi token show admin --database-key-file /var/lib/meshi/meshi.key --auth-config /a.yaml --system-namespace team-a"},
		{name: "a variable without one", variable: "postgres://db.example.com/meshi", args: []string{exampleKeys},
			want: "meshi token show admin --database postgres://meshi@db.example.com:5432/meshi --database-key-file /var/lib/meshi/meshi.key"},
		{name: "the service", variable: "postgres://meshi@db.example.com/meshi", args: []string{exampleKeys, passwordFile},
			settings: "MESHI_DATABASE=postgres://db.example.com:5432/meshi\nMESHI_ARGS=" + exampleKeys, want: "meshi token show admin"},
		{name: "another database than the service's", variable: "postgres://db.example.com/other", args: []string{exampleKeys},
			settings: "MESHI_DATABASE=postgres://db.example.com/meshi\nMESHI_ARGS=" + exampleKeys,
			want:     "meshi token show admin --database postgres://meshi@db.example.com:5432/other --database-key-file /var/lib/meshi/meshi.key"},
		{name: "a service on a file", variable: "postgres://db.example.com/meshi", args: []string{exampleKeys}, settings: "MESHI_DATABASE=sqlite:/var/lib/meshi/meshi.db",
			want: "meshi token show admin --database postgres://meshi@db.example.com:5432/meshi --database-key-file /var/lib/meshi/meshi.key"},
	} {
		if err := os.WriteFile(serviceSettings, []byte(c.settings), 0o600); err != nil {
			t.Fatal(err)
		}
		opts, err := completed(t, c.variable, c.args...)
		if err != nil {
			t.Fatal(err)
		}
		if got := opts.commandLine("token show admin"); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// TestPostgresSite: what a command knows of a database on a server.
func TestPostgresSite(t *testing.T) {
	opts, err := completed(t, "", "--database=postgres://meshi@db.example.com/meshi", exampleKeys)
	if err != nil {
		t.Fatal(err)
	}
	site, err := CommandSite(opts)
	if err != nil {
		t.Fatal(err)
	}
	if want := (command.Files{KeyFile: "/var/lib/meshi/meshi.key"}); site.Files != want || site.Database != "postgres://meshi@db.example.com:5432/meshi" || site.Postgres == nil || site.Postgres.Tokens == nil {
		t.Errorf("the site is %+v", site)
	}
	if got, want := site.Postgres.Line("meshi_restored", "database check"), "meshi database check --database postgres://meshi@db.example.com:5432/meshi_restored --database-key-file /var/lib/meshi/meshi.key"; got != want {
		t.Errorf("the line for another database is %s, want %s", got, want)
	}
	if opts, err = completed(t, "postgres://meshi:planted@db.example.com/meshi", exampleKeys, "--tokens-dir=/t"); err != nil {
		t.Fatal(err)
	}
	if site, err = CommandSite(opts); err != nil {
		t.Fatal(err)
	}
	if site.Postgres.Tokens != nil || site.Files.TokensDir != "/t" {
		t.Errorf("with a directory for the tokens the site is %+v", site)
	}
	if got, want := site.Postgres.Line("meshi_restored", "database check"), "meshi database check, with meshi_restored as the name of the database in the URL in $MESHI_DATABASE"; got != want {
		t.Errorf("the line for another database is %s, want %s", got, want)
	}
	// Its own database needs no such words.
	if got, want := site.Postgres.Line("meshi", "database check"), opts.commandLine("database check"); got != want || strings.Contains(got, "as the name of the database") {
		t.Errorf("the line for the same database is %s, want %s", got, want)
	}
}

// url is the database as somebody writes it who gives it to meshi, with the
// password.
func (s *sharedDatabase) url() string { return urlOf(s.at, s.at.Password) }

func urlOf(at testpostgres.Database, password string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(at.User, password), Host: at.Host + ":" + strconv.Itoa(int(at.Port)), Path: "/" + at.Database}
	return u.String()
}

// start is what the first moments of a meshi leave: the log, and an error.
func startOnServer(t *testing.T, variable string, args ...string) (log string, db *Database, err error) {
	t.Helper()
	opts, err := completed(t, variable, append([]string{"--api-bind-address=" + testport.Addr(t)}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	out := &syncBuffer{}
	opts.Logger = ctrlzap.New(ctrlzap.WriteTo(out))
	db, err = OpenDatabase(t.Context(), opts)
	if err == nil {
		t.Cleanup(func() { _ = db.Close() })
	}
	return out.String(), db, err
}

// ownMetrics gives a test a registry of its own: one registry never takes the
// metrics of both kinds of database, whose help texts differ.
func ownMetrics(t *testing.T) {
	t.Helper()
	was := metrics.Registry
	t.Cleanup(func() { metrics.Registry = was })
	metrics.Registry = prometheus.NewRegistry()
}

// quickly has a start wait less for a server.
func quickly(t *testing.T, wait time.Duration) {
	t.Helper()
	was, pause := databaseWait, databasePause
	t.Cleanup(func() { databaseWait, databasePause = was, pause })
	databaseWait, databasePause = wait, 50*time.Millisecond
}

// TestPostgresOpen: the first start makes the tables, the key file and the note
// of the sign-in, and says what a person has to do before the next machine; a
// later one says only which database it is. An empty database beside a key file
// is worth a warning.
func TestPostgresOpen(t *testing.T) {
	ownMetrics(t)
	s := newSharedDatabase(t)
	passwords := filepath.Join(t.TempDir(), "db-password")
	if err := os.WriteFile(passwords, []byte(s.at.Password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--database=" + strings.Replace(s.url(), ":"+s.at.Password+"@", "@", 1), "--database-password-file=" + passwords, "--database-key-file=" + s.keys}
	check := func(what, log string, want, not []string) {
		t.Helper()
		for _, text := range want {
			if !strings.Contains(log, text) {
				t.Errorf("%s: the log lacks %q:\n%s", what, text, log)
			}
		}
		for _, text := range append(not, s.at.Password) {
			if strings.Contains(log, text) {
				t.Errorf("%s: the log has %q:\n%s", what, text, log)
			}
		}
	}
	name := "postgres://" + s.at.User + "@" + s.at.Host + ":" + strconv.Itoa(int(s.at.Port)) + "/" + s.at.Database
	const made, opened, empty = "made the tables in the empty database. Every other meshi on it needs a copy of the key file", "opened the database", "the database was empty, and the key file was there before"

	log, db, err := startOnServer(t, "", args...)
	if err != nil {
		t.Fatal(err)
	}
	check("the first start", log, []string{made, `"database":"` + name + `"`, `"keyFile":"` + s.keys + `"`}, []string{opened, empty, "WARNING"})
	if db.path != "" || db.signIn.word != SignInTwoFactor {
		t.Errorf("the socket is beside %q, and people sign in with %q", db.path, db.signIn.word)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
	log, db, err = startOnServer(t, "", args...)
	if err != nil {
		t.Fatal(err)
	}
	check("the second start", log, []string{opened, name}, []string{made, empty})
	if err := db.Close(); err != nil {
		t.Error(err)
	}

	other := newSharedDatabase(t)
	log, db, err = startOnServer(t, other.url(), "--database-key-file="+s.keys, "--sign-in=token")
	if err != nil {
		t.Fatal(err)
	}
	check("an empty one beside a key file", log, []string{made, empty, "made new tokens for the API and the UI", `"admin":"meshi token show admin --database-key-file ` + s.keys + `"`}, []string{other.at.Password})
	if err := db.Close(); err != nil {
		t.Error(err)
	}
}

// TestPostgresOpenLater: a start waits for a database that is not there yet, and
// for the right password, and says why once. After a while it ends, and the
// error has the reason. What waiting does not mend ends it at once.
func TestPostgresOpenLater(t *testing.T) {
	ownMetrics(t)
	s := newSharedDatabase(t)
	quickly(t, 30*time.Second)
	server, err := testpostgres.Server()
	if err != nil {
		t.Fatal(err)
	}
	later := s.at
	later.Database += "_later"
	t.Cleanup(func() { _ = testpostgres.Run(server, `DROP DATABASE IF EXISTS `+later.Database+` WITH (FORCE)`) })
	done := make(chan error, 1)
	go func() {
		time.Sleep(2 * time.Second)
		done <- testpostgres.Run(server, `CREATE DATABASE `+later.Database+` OWNER `+later.User+` TEMPLATE template0 ENCODING 'UTF8'`)
	}()
	log, db, err := startOnServer(t, urlOf(later, later.Password), "--database-key-file="+s.keys)
	if err := errors.Join(err, <-done); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(log, "the database does not open yet; trying again, for 30 seconds at most"); n != 1 || !strings.Contains(log, "3D000") {
		t.Errorf("the log says %d times that there is no database:\n%s", n, log)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}

	quickly(t, 300*time.Millisecond)
	const wrong = "planted-wrong-password"
	log, _, err = startOnServer(t, urlOf(s.at, wrong), "--database-key-file="+s.keys)
	if err == nil || !strings.HasPrefix(err.Error(), "after 0 seconds of waiting: ") || !strings.Contains(err.Error(), "28P01") || strings.Contains(err.Error()+log, wrong) {
		t.Errorf("with the wrong password: %v\n%s", err, log)
	}

	quickly(t, time.Minute)
	for what, c := range map[string]struct {
		args []string
		want string
	}{
		"no password file": {[]string{"--database-key-file=" + s.keys, "--database-password-file=" + s.keys + ".missing"}, "the password file " + s.keys + ".missing: no such file"},
		"another key file": {[]string{"--database-key-file=" + s.keys + ".other"}, "copy the key file of another meshi on this database there"},
	} {
		variable := urlOf(later, later.Password)
		if what == "no password file" {
			variable = strings.Replace(variable, ":"+later.Password+"@", "@", 1)
		}
		began := time.Now()
		if _, _, err := startOnServer(t, variable, c.args...); err == nil || !strings.Contains(err.Error(), c.want) || time.Since(began) > 20*time.Second {
			t.Errorf("%s: %v after %v, want %s", what, err, time.Since(began), c.want)
		}
		if _, err := os.Stat(s.keys + ".other"); err == nil {
			t.Error("a second machine has made a key of its own")
		}
	}
	for _, c := range []struct{ what, damage string }{
		{"of a newer meshi", `UPDATE meta SET schema_version = schema_version + 1`},
		{"of another program", `ALTER TABLE meta RENAME TO meta_of_somebody`},
	} {
		if err := testpostgres.Run(later, c.damage); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		_, _, err := startOnServer(t, urlOf(later, later.Password), "--database-key-file="+s.keys)
		if err == nil || time.Since(began) > 20*time.Second || strings.Contains(err.Error(), "waiting") {
			t.Errorf("the database %s: %v after %v", c.what, err, time.Since(began))
		}
		t.Logf("the database %s: %v", c.what, err)
	}
}

// TestPostgresStopped: who stops a start that waits gets what they asked for.
func TestPostgresStopped(t *testing.T) {
	quickly(t, time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	opts, err := completed(t, "postgres://meshi@"+testport.Addr(t)+"/meshi", "--api-bind-address="+testport.Addr(t), "--database-key-file="+filepath.Join(t.TempDir(), "meshi.key"))
	if err != nil {
		t.Fatal(err)
	}
	opts.Logger = logr.Discard()
	began := time.Now()
	if _, err := OpenDatabase(ctx, opts); err == nil || ctx.Err() == nil || time.Since(began) > 10*time.Second {
		t.Errorf("%v after %v", err, time.Since(began))
	}
}

// TestPostgresUnprotected: a way without TLS, or without a checked
// certificate, is there only when somebody wrote so, and then every start warns
// of it.
func TestPostgresUnprotected(t *testing.T) {
	quickly(t, 0)
	for parameters, want := range map[string]string{"?sslmode=disable": "sslmode=disable: whoever is on the way", "?sslmode=require": "sslmode=require: the certificate of the server is not checked", "": ""} {
		// Nobody has such an address (RFC 5737), and nobody waits for it.
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		opts, err := completed(t, "postgres://meshi:planted@192.0.2.1:1/meshi"+parameters, "--api-bind-address="+testport.Addr(t), "--database-key-file="+filepath.Join(t.TempDir(), "meshi.key"))
		if err != nil {
			t.Fatal(err)
		}
		out := &syncBuffer{}
		opts.Logger = ctrlzap.New(ctrlzap.WriteTo(out))
		_, err = OpenDatabase(ctx, opts)
		cancel()
		if err == nil {
			t.Fatal("somebody has answered")
		}
		log := out.String()
		if (want == "") != !strings.Contains(log, "WARNING: the way to the database is not protected") || !strings.Contains(log, want) || strings.Contains(log+err.Error(), "planted") {
			t.Errorf("%q: %v and the log\n%s", parameters, err, log)
		}
	}
}
