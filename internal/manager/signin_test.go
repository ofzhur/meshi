// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/httpauth"
	"github.com/ofzhur/meshi/internal/testport"
	"github.com/ofzhur/meshi/internal/testsignin"
)

const aDatabase = "--database=sqlite:/srv/meshi/meshi.db"

// inContainer are the options of a command line in a container of meshi's
// image.
func inContainer(t *testing.T, args ...string) (Options, error) {
	t.Helper()
	o := DefaultOptions()
	fs := flag.NewFlagSet("meshi", flag.ContinueOnError)
	o.BindFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := o.CompleteFlags(fs, func(name string) string {
		if name == ContainerVariable {
			return "true"
		}
		return ""
	}); err != nil {
		return o, err
	}
	return o.Complete()
}

// TestSignInOfADatabase: what a new database notes, and how people sign in
// with each note and each flag. In the lines below, "tokens because" has words
// of the reason that the log gives at each start.
func TestSignInOfADatabase(t *testing.T) {
	const (
		here     = "http://127.0.0.1:8080"
		first    = "the database has noted that at its first start"
		mayReach = "listens on :8080, which other machines may reach, and http does not keep a password from the network"
	)
	for _, c := range []struct {
		name      string
		container bool
		args      []string
		first     string // what a new database notes
		noted     string // what the database notes that is there
		word, url string
		why       string
		only      bool
	}{
		{name: "a new one", first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here},
		{name: "one from before", first: SignInTwoFactor, word: SignInToken},
		{name: "one with tokens", first: SignInTwoFactor, noted: SignInToken, word: SignInToken, why: first},
		{name: "another port", args: []string{"--api-bind-address=127.0.0.1:9000"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: "http://127.0.0.1:9000"},
		{name: "a port with a name", args: []string{"--api-bind-address=127.0.0.1:http"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: "http://127.0.0.1:80"},
		{name: "::1", args: []string{"--api-bind-address=[::1]:8080"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: "http://[::1]:8080"},
		{name: "localhost", args: []string{"--api-bind-address=Localhost:8080"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: "http://localhost:8080"},

		// The flag.
		{name: "two-factor", args: []string{"--sign-in=two-factor"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here},
		{name: "two-factor on one from before", args: []string{"--sign-in=two-factor"}, first: SignInTwoFactor, word: SignInTwoFactor, url: here},
		{name: "two-factor on one with tokens", args: []string{"--sign-in=two-factor"}, first: SignInTwoFactor, noted: SignInToken, word: SignInTwoFactor, url: here},
		{name: "password", args: []string{"--sign-in=password"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInPassword, url: here},
		{name: "password on one from before", args: []string{"--sign-in=password"}, first: SignInTwoFactor, word: SignInPassword, url: here},
		{name: "token", args: []string{"--sign-in=token"}, first: SignInToken, noted: SignInToken, word: SignInToken},
		{name: "token for a time", args: []string{"--sign-in=token"}, first: SignInToken, noted: SignInTwoFactor, word: SignInToken},
		{name: "the flag and a note of a newer meshi", args: []string{"--sign-in=two-factor"}, first: SignInTwoFactor, noted: "passkey", word: SignInTwoFactor, url: here},

		// In the network.
		{name: "all addresses", args: []string{"--api-bind-address=:8080"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: mayReach},
		{name: "0.0.0.0", args: []string{"--api-bind-address=0.0.0.0:8080"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "listens on 0.0.0.0:8080, which other machines may reach"},
		{name: "[::]", args: []string{"--api-bind-address=[::]:8080"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "which other machines may reach"},
		{name: "one from before, in the network", args: []string{"--api-bind-address=:8080"}, first: SignInToken, word: SignInToken, why: mayReach},
		{name: "an address of its own", args: []string{"--api-bind-address=192.0.2.7:8080"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "listens on 192.0.2.7:8080, an address in the network"},
		{name: "a name in the network", args: []string{"--api-bind-address=meshi.example.com:8080"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "an address in the network"},
		{name: "a name of the machine", args: []string{"--allowed-hosts=meshi.example.com"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "answers for meshi.example.com (--allowed-hosts), and http does not keep a password from the network"},
		{name: "names of this machine", args: []string{"--allowed-hosts=localhost,127.0.0.1,::1"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here},
		{name: "a port that nobody knows", args: []string{"--api-bind-address=127.0.0.1:0"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "whose port is not known before it starts"},
		{name: "another loopback address", args: []string{"--api-bind-address=127.0.0.2:8080"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "over http people sign in at 127.0.0.1, [::1] or localhost only"},
		{name: "tokens that somebody wants, in the network", args: []string{"--api-bind-address=:8080", "--sign-in=token"}, first: SignInToken, noted: SignInToken, word: SignInToken},
		{name: "two-factor in the network", args: []string{"--api-bind-address=:8080", "--sign-in=two-factor"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here, only: true},
		{name: "password in the network", args: []string{"--allowed-hosts=meshi.example.com", "--sign-in=password"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInPassword, url: here, only: true},
		// A database with people that is moved to an address in the network.
		{name: "moved to all addresses", args: []string{"--api-bind-address=:8080"}, first: SignInToken, noted: SignInTwoFactor, word: SignInTwoFactor, url: here, only: true},
		{name: "moved to an address", args: []string{"--api-bind-address=192.0.2.7:8080"}, first: SignInToken, noted: SignInTwoFactor, word: SignInToken, why: "an address in the network"},

		// In a container, which has its own addresses.
		{name: "container", container: true, args: []string{"--api-bind-address=:8080"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here, only: true},
		{name: "container from before", container: true, args: []string{"--api-bind-address=:8080"}, first: SignInTwoFactor, word: SignInToken},
		{name: "container, names in the network", container: true, args: []string{"--api-bind-address=:8080", "--allowed-hosts=meshi.example.com"}, first: SignInToken, noted: SignInToken, word: SignInToken, why: "answers for meshi.example.com"},

		// Who has said with another flag how people sign in.
		{name: "auth.yaml", args: []string{"--auth-config=/a/auth.yaml"}},
		{name: "auth.yaml on one with people", args: []string{"--auth-config=/a/auth.yaml"}, noted: SignInTwoFactor},
		{name: "auth.yaml and a note of a newer meshi", args: []string{"--auth-config=/a/auth.yaml"}, noted: "passkey"},
		{name: "nobody signs in", args: []string{"--auth-mode=none"}, noted: SignInTwoFactor},
		{name: "a tokens directory", args: []string{"--tokens-dir=/t"}, word: SignInToken},
		{name: "a tokens directory in the network", args: []string{"--tokens-dir=/t", "--api-bind-address=:8080"}, word: SignInToken},
		{name: "a tokens directory on one with people", args: []string{"--tokens-dir=/t"}, noted: SignInTwoFactor, word: SignInTwoFactor, url: here},
		{name: "a tokens directory and people", args: []string{"--tokens-dir=/t", "--sign-in=two-factor"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here},
		{name: "a tokens directory on one with tokens", args: []string{"--tokens-dir=/t"}, noted: SignInToken, word: SignInToken},
		{name: "people and no tokens", args: []string{"--tokens-dir=", "--sign-in=password"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInPassword, url: here},
		{name: "no tokens", args: []string{"--tokens-dir="}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here},
		{name: "no tokens, in the network", args: []string{"--tokens-dir=", "--api-bind-address=:8080"}, first: SignInTwoFactor, noted: SignInTwoFactor, word: SignInTwoFactor, url: here, only: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{aDatabase}, c.args...)
			opts, err := completed(t, "", args...)
			if c.container {
				opts, err = inContainer(t, args...)
			}
			if err != nil {
				t.Fatal(err)
			}
			if first := opts.firstSignIn(); first != c.first {
				t.Errorf("a new database notes %q, want %q", first, c.first)
			}
			switch objects := opts.firstObjects(); {
			case c.first == "" && len(objects) != 0:
				t.Errorf("a new database begins with %v", objects)
			case c.first != "" && (len(objects) != 1 || objects[0].GetNamespace() != opts.SystemNamespace || objects[0].GetAnnotations()[signInAnnotation] != c.first):
				t.Errorf("a new database begins with %v", objects)
			}
			got, err := opts.decideSignIn(c.noted)
			if err != nil {
				t.Fatal(err)
			}
			if got.word != c.word || (got.why == "") != (c.why == "") || !strings.Contains(got.why, c.why) || (got.only != "") != c.only || c.only && got.only != c.url {
				t.Errorf("the sign-in is %+v", got)
			}
			if got.here != (c.why == first) {
				t.Errorf("people could sign in here all the same: %t", got.here)
			}
			if (got.settings != nil) != (c.url != "") {
				t.Fatalf("the settings are %+v", got.settings)
			}
			if got.settings == nil {
				return
			}
			local := got.settings.File.Local
			if got.settings.File.PublicURL != c.url || !got.settings.BuiltIn || !local.Enabled || local.Bootstrap.Username != "admin" ||
				local.MFA.Required == nil || *local.MFA.Required != (c.word == SignInTwoFactor) {
				t.Errorf("the settings are %+v", got.settings.File)
			}
			if length := local.Password.MinLength; c.word == SignInPassword && length < 15 || length < 12 {
				t.Errorf("a password has %d characters at least", length)
			}
		})
	}
}

// TestSignInOfANewerMeshi: a word that this meshi does not know does not
// become tokens, and the error says what to do.
func TestSignInOfANewerMeshi(t *testing.T) {
	opts, err := completed(t, "", aDatabase)
	if err != nil {
		t.Fatal(err)
	}
	_, err = opts.decideSignIn("passkey")
	if err == nil || !strings.Contains(err.Error(), `"passkey", which this meshi does not know`) || !strings.Contains(err.Error(), "--sign-in") || !strings.Contains(err.Error(), signInValues) {
		t.Errorf("the error is %v", err)
	}
}

// TestSignInRefused: a value that does not go with the others is refused
// before anything is made, with a sentence that says what to do.
func TestSignInRefused(t *testing.T) {
	db := "--database=sqlite:" + filepath.Join(t.TempDir(), "meshi.db")
	for _, c := range []struct {
		container bool
		args      []string
		want      []string
	}{
		{args: []string{db, "--sign-in=2fa"}, want: []string{`--sign-in "2fa": use two-factor, password or token`}},
		{args: []string{db, "--sign-in=Token"}, want: []string{"use two-factor, password or token"}},
		{args: []string{db, "--sign-in="}, want: []string{"--sign-in is empty: use two-factor, password or token, or leave the flag out"}},
		{args: []string{"--sign-in=two-factor"}, want: []string{"--sign-in is for a meshi with --database", "chart's value api.auth.signIn", "auth.yaml"}},
		{args: []string{"--sign-in=token"}, want: []string{"--sign-in is for a meshi with --database"}},
		{args: []string{db, "--auth-config=/a/auth.yaml", "--sign-in=two-factor"}, want: []string{"--sign-in does not go with --auth-config", "Leave --sign-in out", "local.mfa.required: false"}},
		{args: []string{db, "--auth-config=/a/auth.yaml", "--sign-in=token"}, want: []string{"--sign-in does not go with --auth-config"}},
		{args: []string{db, "--auth-mode=none", "--sign-in=password"}, want: []string{"--sign-in does not go with --auth-mode none, where nobody signs in"}},
		{args: []string{db, "--api-bind-address=192.0.2.7:8080", "--sign-in=two-factor"}, want: []string{"--sign-in=two-factor is not possible here: meshi listens on 192.0.2.7:8080, an address in the network",
			"--api-bind-address=127.0.0.1:8080", "HTTPS", "--auth-config"}},
		{args: []string{db, "--api-bind-address=127.0.0.1:0", "--sign-in=password"}, want: []string{"--sign-in=password is not possible here", "whose port is not known"}},
		{container: true, args: []string{db, "--api-bind-address=192.0.2.7:8080", "--sign-in=two-factor"}, want: []string{"is not possible here"}},
		{args: []string{db, "--tokens-dir=", "--api-bind-address=192.0.2.7:8080"}, want: []string{"--tokens-dir is empty, so there are no shared tokens, and nobody can sign in with an account either: meshi listens on 192.0.2.7:8080, an address in the network"}},
		{args: []string{db, "--tokens-dir=", "--sign-in=token"}, want: []string{"--tokens-dir is empty"}},
		{args: []string{db, "--api-bind-address=127.0.0.1"}, want: []string{"--api-bind-address: address 127.0.0.1: missing port in address: write it with a port, as in 127.0.0.1:8080"}},
		{args: []string{db, "--api-bind-address=127.0.0.1:80800"}, want: []string{"--api-bind-address: address 80800: invalid port: write it with a port"}},
		{args: []string{db, "--api-bind-address=127.0.0.1:no-such-port"}, want: []string{"--api-bind-address: "}},
		{args: []string{db, "--auth-config=/a/auth.yaml", "--api-bind-address=127.0.0.1"}, want: []string{"--api-bind-address: "}},
		{args: []string{db, "--sign-in=two-factor", "--tokens-dir=", "--api-bind-address=127.0.0.1"}, want: []string{"--api-bind-address: "}},
	} {
		_, err := completed(t, "", c.args...)
		if c.container {
			_, err = inContainer(t, c.args...)
		}
		for _, want := range c.want {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%v: %v, want %q", c.args[1:], err, want)
			}
		}
		if err != nil && strings.Contains(err.Error(), "\n") {
			t.Errorf("%v: more than one reason: %v", c.args[1:], err)
		}
	}
}

// TestAddressThatFails: how people sign in to a new database depends on the
// address, and tokens are made for one in the network. So a start that cannot
// listen where the flags say makes neither, and the next one with the right
// address is as if there had been none.
func TestAddressThatFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	dir := shortDir(t)
	fails := func(when string) {
		t.Helper()
		for _, address := range []string{"192.0.2.7:8080", other.Addr().String()} { // no address of this machine, and one that somebody has
			opts, err := completed(t, "", "--database=sqlite:"+filepath.Join(dir, "meshi.db"), "--api-bind-address="+address)
			if err != nil {
				t.Fatal(err)
			}
			opts.Logger = logr.Discard()
			db, err := OpenDatabase(t.Context(), opts)
			if err == nil {
				_ = db.Close()
			}
			if err == nil || !strings.HasPrefix(err.Error(), "the API and the UI (--api-bind-address): listen tcp "+address+": ") {
				t.Errorf("%s, %s: %v", when, address, err)
			}
			noTokens(t, dir)
		}
	}
	fails("the first start")
	for _, name := range []string{"meshi.db", "meshi.db.key"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the first start has made %s (%v)", name, err)
		}
	}
	m := startOnDatabase(t, dir)
	if noted := m.note(); noted != SignInTwoFactor {
		t.Errorf("the database notes %q", noted)
	}
	admin := firstPassword(t, dir)
	m.administers(m.signIn(admin, "mfa-enrollment", "password-change"))
	m.stop()
	fails("a start of a meshi with people")
	m = startOnDatabase(t, dir)
	m.administers(m.signIn(admin, "mfa"))
	noTokens(t, dir)
}

// TestWithoutTokensDirectory: --tokens-dir= means that there are no shared
// tokens. A database whose people have accounts starts with it, with
// --sign-in and without, and one that has only tokens says what to do.
func TestWithoutTokensDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	for _, args := range [][]string{{"--tokens-dir="}, {"--tokens-dir=", "--sign-in=two-factor"}} {
		dir := shortDir(t)
		m := startOnDatabase(t, dir, args...)
		admin := firstPassword(t, dir)
		m.administers(m.signIn(admin, "mfa-enrollment", "password-change"))
		if code, _, words := tryCommand(t.Context(), "token", "rotate", "admin", "--database=sqlite:"+filepath.Join(dir, "meshi.db")); code != 1 || !strings.Contains(words, "this meshi has no shared tokens") {
			t.Errorf("token rotate admin: the code %d\n%s", code, words)
		}
		m.stop()
		m = startOnDatabase(t, dir, "--tokens-dir=")
		m.administers(m.signIn(admin, "mfa"))
		m.stop()
		noTokens(t, dir)
	}
	dir := shortDir(t)
	fromRelease(t, dir, "v0.1.0-rc.5")
	opts, err := completed(t, "", "--database=sqlite:"+filepath.Join(dir, "meshi.db"), "--api-bind-address="+testport.Addr(t), "--tokens-dir=")
	if err != nil {
		t.Fatal(err)
	}
	opts.Logger = logr.Discard()
	db, err := OpenDatabase(t.Context(), opts)
	if err == nil {
		_ = db.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "--tokens-dir is empty, and the shared tokens are the way to sign in") || !strings.Contains(err.Error(), "--sign-in=two-factor") {
		t.Errorf("a database with tokens: %v", err)
	}
	m := startOnDatabase(t, dir) // as before
	if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
		t.Errorf("with the admin token: %d %s (%v)", code, body, err)
	}
	if noted := m.note(); noted != "" {
		t.Errorf("the database notes %q", noted)
	}
}

// noTokens checks that the directory of the shared tokens is not there.
func noTokens(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, "tokens")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("there is a directory for the shared tokens (%v)", err)
	}
}

// ready is what the log says that m is ready with.
func (m *databaseMeshi) ready() string {
	m.t.Helper()
	word := regexp.MustCompile(`"msg":"meshi is ready: (.*?)"[,}]`)
	waitFor(m.t, "the word that meshi is ready", 10*time.Second, func() error {
		if l := m.log.String(); !word.MatchString(l) {
			return fmt.Errorf("the log has\n%s", l)
		}
		return nil
	})
	return word.FindStringSubmatch(m.log.String())[1]
}

// note is what the database of m notes.
func (m *databaseMeshi) note() string {
	m.t.Helper()
	c, err := client.New(m.db.Config(), client.Options{})
	if err != nil {
		m.t.Fatal(err)
	}
	noted, err := notedSignIn(m.t.Context(), c, m.opts.SystemNamespace)
	if err != nil {
		m.t.Fatal(err)
	}
	return noted
}

// kept is a password that a person has chosen in these tests.
const kept = "sentence 1 of the test"

// signIn signs p in, or fails the test. steps are those that the sign-in has
// after the password.
func (m *databaseMeshi) signIn(p *testsignin.Person, steps ...string) *testsignin.Session {
	m.t.Helper()
	s, err := p.SignIn(m.t.Context(), m.api, nil)
	if err != nil {
		m.t.Fatal(err)
	}
	if !slices.Equal(s.Steps, steps) {
		m.t.Errorf("the sign-in of %s has the steps %v, want %v", p.Name, s.Steps, steps)
	}
	var me httpauth.Session
	err = s.Do(m.t.Context(), http.MethodGet, "/api/v1/session", nil, &me)
	if withApp := p.Seed != ""; err != nil || me.Principal.User != p.Name || me.Principal.MFA != withApp {
		m.t.Errorf("the session is that of %+v (%v), want %s with a second factor: %t", me.Principal, err, p.Name, withApp)
	}
	return s
}

// administers checks that s has the rights of an administrator, everywhere.
func (m *databaseMeshi) administers(s *testsignin.Session) {
	m.t.Helper()
	for _, path := range []string{"/api/v1/users", "/api/v1/accounts"} {
		if err := s.Do(m.t.Context(), http.MethodGet, path, nil, nil); err != nil {
			m.t.Errorf("%s: %v", path, err)
		}
	}
}

// firstPassword is the first administrator with the password of the command.
func firstPassword(t *testing.T, dir string, more ...string) *testsignin.Person {
	t.Helper()
	out := runCommand(t, append([]string{"user", "initial-password", "--database=sqlite:" + filepath.Join(dir, "meshi.db")}, more...)...)
	return &testsignin.Person{Name: "admin", Password: strings.TrimSpace(out), Next: kept}
}

// TestNewDatabase: a new meshi with a database of its own starts with one
// person, admin, who has a password and an app. It makes no shared token, and
// the log says where the one-time password is, never the password.
func TestNewDatabase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	dir := shortDir(t)
	m := startOnDatabase(t, dir)
	said := m.ready()
	show := "'meshi user initial-password --database sqlite:" + filepath.Join(dir, "meshi.db") + "'"
	if !regexp.MustCompile(`^open ` + regexp.QuoteMeta(m.api) + ` and sign in as admin with the one-time password, which is in the database and works until \d{4}-\d\d-\d\d \d\d:\d\d UTC: ` +
		regexp.QuoteMeta(show) + ` shows it$`).MatchString(said) {
		t.Errorf("the log says\n%s", said)
	}
	noTokens(t, dir)
	if code, _, words := tryCommand(t.Context(), "token", "show", "admin", "--database=sqlite:"+filepath.Join(dir, "meshi.db")); code != 1 ||
		!strings.Contains(words, "the role admin has no token") || !strings.Contains(words, "People sign in with accounts of their own here") ||
		!strings.Contains(words, "'meshi user initial-password'") || !strings.Contains(words, "'meshi token rotate admin' makes a token") {
		t.Errorf("token show admin: the code %d\n%s", code, words)
	}
	// Nobody gets in without the password, and no token works.
	for _, bearer := range []string{"", "admin", strings.Repeat("0", 64)} {
		if code, body, err := get(m.api+"/api/v1/info", bearer); err != nil || code != http.StatusUnauthorized {
			t.Errorf("with the token %q: %d %s (%v)", bearer, code, body, err)
		}
	}
	guess := &testsignin.Person{Name: "admin", Password: "not that one"}
	if _, err := guess.SignIn(t.Context(), m.api, nil); err == nil {
		t.Error("another password works")
	}
	admin := firstPassword(t, dir)
	oneTime := admin.Password
	s := m.signIn(admin, "mfa-enrollment", "password-change")
	m.administers(s)
	m.signIn(admin, "mfa")
	if noted := m.note(); noted != SignInTwoFactor {
		t.Errorf("the database notes %q", noted)
	}
	m.stop()

	// Again, without a flag: the same person, the same app, no token.
	m2 := startOnDatabase(t, dir)
	if said := m2.ready(); said != "open "+m2.api+" and sign in; if nobody can, "+show+" says what to do" {
		t.Errorf("the second start says\n%s", said)
	}
	m2.administers(m2.signIn(admin, "mfa"))
	noTokens(t, dir)
	m2.stop()
	for _, log := range []string{m.log.String(), m2.log.String()} {
		for what, secret := range map[string]string{"one-time password": oneTime, "password": kept, "app's secret": admin.Seed} {
			if strings.Contains(log, secret) {
				t.Errorf("the log has the %s", what)
			}
		}
		if strings.Contains(log, "WARNING") {
			t.Errorf("the log warns:\n%s", log)
		}
	}
}

// TestSignInFlag: what each value does to a database that is there, and what
// is left of it when the flag is gone. A second factor that is off, and tokens
// in the place of people, are there while the flag says so.
func TestSignInFlag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	dir := shortDir(t)
	m := startOnDatabase(t, dir, "--sign-in=password")
	admin := firstPassword(t, dir)
	short := *admin
	short.Next = "fourteen char1" // a password that is all there is has 15
	if _, err := short.SignIn(t.Context(), m.api, nil); err == nil || !strings.Contains(err.Error(), "15") {
		t.Errorf("a password of 14 characters: %v", err)
	}
	m.administers(m.signIn(admin, "password-change"))
	if l := m.log.String(); !strings.Contains(l, "WARNING: no second factor: with --sign-in=password a password is enough") || !strings.Contains(l, "WARNING auth setting below its floor: mfa.required=false") {
		t.Errorf("without a second factor, the log does not say so:\n%s", l)
	}
	noTokens(t, dir)
	m.stop()

	// Without the flag, the sign-in asks for an app; the password stays.
	m = startOnDatabase(t, dir)
	m.administers(m.signIn(admin, "mfa-enrollment"))
	m.stop()

	// Tokens for a time: nobody signs in with an account, and nobody is lost.
	m = startOnDatabase(t, dir, "--sign-in=token")
	if said := m.ready(); !strings.Contains(said, "sign in with the admin token") {
		t.Errorf("the log says %s", said)
	}
	if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
		t.Errorf("with the admin token: %d %s (%v)", code, body, err)
	}
	if _, err := admin.SignIn(t.Context(), m.api, nil); err == nil {
		t.Error("admin signs in where the shared tokens are the way to sign in")
	}
	if noted := m.note(); noted != SignInTwoFactor {
		t.Errorf("the database notes %q", noted)
	}
	m.stop()

	// Who has an app is asked for its code also where nobody needs one.
	m = startOnDatabase(t, dir, "--sign-in=password")
	m.administers(m.signIn(admin, "mfa"))
	m.stop()

	// And back. The tokens that it made go on, and the log says that.
	m = startOnDatabase(t, dir)
	m.administers(m.signIn(admin, "mfa"))
	if said := m.ready(); !strings.Contains(said, "The admin token works too") {
		t.Errorf("the log says %s", said)
	}
	if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
		t.Errorf("with the admin token: %d %s (%v)", code, body, err)
	}
}

// fromRelease makes the database that a release has left in dir, with the
// tokens that it made beside it.
func fromRelease(t *testing.T, dir, release string) {
	t.Helper()
	statements, err := os.ReadFile(filepath.Join("..", "sqlstore", "testdata", release+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "meshi.db")
	db, err := sql.Open("sqlite", "file:"+file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), string(statements)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(file, 0o600), makeTokens(filepath.Join(dir, "tokens"), logr.Discard())); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateKeepsTheTokens: a meshi whose database is from a release that did
// not know --sign-in goes on with its tokens, also when only the database has
// been moved to a new place, and its log says nothing new. With the flag it
// goes over to people, for good, and the tokens go on for scripts.
func TestUpdateKeepsTheTokens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	for _, release := range []string{"v0.1.0-rc.4", "v0.1.0-rc.5"} {
		t.Run(release, func(t *testing.T) {
			dir := shortDir(t)
			fromRelease(t, dir, release)
			m := startOnDatabase(t, dir)
			token := m.token("admin")
			// The token works, and its holder reads how people get accounts.
			works := func(how string) {
				t.Helper()
				if code, body, err := get(m.api+"/api/v1/info", token); err != nil || code != http.StatusOK || !strings.Contains(body, `"people":{"how":"`+how+`"}`) {
					t.Errorf("with the admin token: %d %s (%v)", code, body, err)
				}
			}
			works(apiserver.PeopleByFlag)
			if said := m.ready(); !strings.Contains(said, " and sign in with the admin token; it is in the file ") {
				t.Errorf("the log says %s", said)
			}
			if code, _, words := tryCommand(t.Context(), "user", "initial-password", "--database=sqlite:"+filepath.Join(dir, "meshi.db")); code != 1 ||
				!strings.Contains(words, "people sign in with the shared tokens here") || !strings.Contains(words, "meshi token show admin") {
				t.Errorf("user initial-password: the code %d\n%s", code, words)
			}
			if noted := m.note(); noted != "" {
				t.Errorf("the update has noted %q", noted)
			}
			m.stop()
			if l := m.log.String(); strings.Contains(l, "second factor") || strings.Contains(l, "people sign in") {
				t.Errorf("the log has something new:\n%s", l)
			}

			// The database alone, in another place.
			elsewhere := shortDir(t)
			for _, name := range []string{"meshi.db", "meshi.db.key"} {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(elsewhere, name), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			moved := startOnDatabase(t, elsewhere)
			if code, body, err := get(moved.api+"/api/v1/info", moved.token("admin")); err != nil || code != http.StatusOK {
				t.Errorf("at the new place: %d %s (%v)", code, body, err)
			}
			moved.stop()

			// The one line with which it goes over.
			m = startOnDatabase(t, dir, "--sign-in=two-factor")
			works(apiserver.PeopleHere)
			if l := m.log.String(); !strings.Contains(l, "people sign in with accounts of their own from now on, also without --sign-in") {
				t.Errorf("the log says nothing of it:\n%s", l)
			}
			if said := m.ready(); !strings.Contains(said, " and sign in as admin with the one-time password") || !strings.Contains(said, "The admin token works too") {
				t.Errorf("the log says %s", said)
			}
			admin := firstPassword(t, dir)
			m.administers(m.signIn(admin, "mfa-enrollment", "password-change"))
			m.stop()
			m = startOnDatabase(t, dir)
			works(apiserver.PeopleHere)
			m.administers(m.signIn(admin, "mfa"))
			if l := m.log.String(); strings.Contains(l, "from now on") {
				t.Errorf("it says so again:\n%s", l)
			}
		})
	}
}

// TestOtherWaysStay: --auth-config, --auth-mode none and --tokens-dir say how
// people sign in to a new database, and it notes nothing. An auth.yaml that no
// flag names changes nothing.
func TestOtherWaysStay(t *testing.T) {
	dir := shortDir(t)
	auth, tokens := filepath.Join(dir, "auth.yaml"), filepath.Join(dir, "of-mine")
	const mine = "placeholder-placeholder-placeholder-1"
	if err := errors.Join(os.WriteFile(auth, []byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: https://meshi.example.com\n"+
		"local: {enabled: true, bootstrap: {username: alice}}\n"), 0o600),
		os.Mkdir(tokens, 0o700), os.WriteFile(filepath.Join(tokens, "admin"), []byte(mine), 0o600)); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		args  []string
		token string
		code  int
	}{
		{[]string{"--auth-config=" + auth}, mine, http.StatusUnauthorized},
		{[]string{"--auth-mode=none"}, "", http.StatusOK},
		{[]string{"--tokens-dir=" + tokens}, mine, http.StatusOK},
	} {
		next := filepath.Join(dir, fmt.Sprint(i))
		if err := os.Mkdir(next, 0o700); err != nil {
			t.Fatal(err)
		}
		m := startOnDatabase(t, next, c.args...)
		if code, body, err := get(m.api+"/api/v1/info", c.token); err != nil || code != c.code {
			t.Errorf("%v: %d %s (%v)", c.args, code, body, err)
		}
		if noted := m.note(); noted != "" {
			t.Errorf("%v: the database notes %q", c.args, noted)
		}
		noTokens(t, next)
		m.stop()
		// The next start without the flag has a database that is there, so
		// it has tokens. The auth.yaml is beside it, and nobody names it.
		if err := os.WriteFile(filepath.Join(next, "auth.yaml"), []byte("no settings"), 0o600); err != nil {
			t.Fatal(err)
		}
		m = startOnDatabase(t, next)
		if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
			t.Errorf("after %v: %d %s (%v)", c.args, code, body, err)
		}
		m.stop()
	}
}

// TestInTheNetwork: a new meshi that other machines may reach over http makes
// tokens, as before, and says at each start why there is no second factor and
// what to do.
func TestInTheNetwork(t *testing.T) {
	dir := t.TempDir()
	for range 2 {
		m := startOnDatabase(t, dir, "--allowed-hosts=meshi.example.com,127.0.0.1")
		if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
			t.Errorf("with the admin token: %d %s (%v)", code, body, err)
		}
		l := m.log.String()
		for _, want := range []string{"WARNING: no second factor: the shared tokens are the way to sign in, because meshi answers for meshi.example.com (--allowed-hosts)",
			"put HTTPS in front of meshi, and say in an auth.yaml how people sign in (--auth-config; docs/install.md"} {
			if !strings.Contains(l, want) {
				t.Errorf("the log lacks %q:\n%s", want, l)
			}
		}
		if noted := m.note(); noted != SignInToken {
			t.Errorf("the database notes %q", noted)
		}
		m.stop()
	}
	// Later on this machine alone: it stays with its tokens, and says so until
	// somebody decides.
	for _, c := range []struct {
		args  []string
		warns bool
	}{{nil, true}, {[]string{"--sign-in=token"}, false}, {nil, true}} {
		m := startOnDatabase(t, dir, c.args...)
		if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
			t.Errorf("with the admin token: %d %s (%v)", code, body, err)
		}
		l := m.log.String()
		if warns := strings.Contains(l, "WARNING: no second factor: the shared tokens are the way to sign in, because the database has noted that at its first start. For accounts with a second factor, start meshi once with --sign-in=two-factor; "); warns != c.warns || strings.Contains(l, "put HTTPS") {
			t.Errorf("%v: the log says\n%s", c.args, l)
		}
		m.stop()
	}
	// Somebody asks for people all the same: they sign in on this machine, and
	// the log says so.
	m := startOnDatabase(t, dir, "--allowed-hosts=meshi.example.com,127.0.0.1", "--sign-in=two-factor")
	if want := "people sign in at " + m.api + " only, on the machine where that leads to meshi"; !strings.Contains(m.log.String(), want) {
		t.Errorf("the log lacks %q:\n%s", want, m.log)
	}
}

// TestNotAfterAFailure: what a start that failed half way leaves is a new
// database, or one that knows how people sign in. A note that cannot be read
// stops the start: tokens are no way out.
func TestNotAfterAFailure(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "meshi.db")
	if err := os.WriteFile(file, nil, 0o600); err != nil { // as a start leaves it that ended before it made the tables
		t.Fatal(err)
	}
	open := func(ctx context.Context) (*Database, error) {
		opts, err := completed(t, "", "--database=sqlite:"+file, "--api-bind-address="+testport.Addr(t))
		if err != nil {
			t.Fatal(err)
		}
		opts.Logger = logr.Discard()
		return OpenDatabase(ctx, opts)
	}
	db, err := open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(db.Config(), client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if noted, err := notedSignIn(t.Context(), c, "meshi"); err != nil || noted != SignInTwoFactor || db.signIn.word != SignInTwoFactor {
		t.Errorf("an empty file notes %q (%v), and people sign in with %+v", noted, err, db.signIn)
	}
	// Somebody writes another word, or a newer meshi does.
	var note coordinationv1.Lease
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "meshi", Name: signInNote}, &note); err != nil {
		t.Fatal(err)
	}
	metav1.SetMetaDataAnnotation(&note.ObjectMeta, signInAnnotation, "passkey")
	if err := errors.Join(c.Update(t.Context(), &note), db.Close()); err != nil {
		t.Fatal(err)
	}
	if db, err := open(t.Context()); err == nil || !strings.Contains(err.Error(), "passkey") {
		t.Errorf("with an unknown word: %+v, %v", db, err)
	}
	noTokens(t, dir)
}

// TestOverToHTTPS: a meshi that began with the built-in settings gets HTTPS
// and an auth.yaml of its own. The account admin goes along, with its password,
// its app and its rights, and no other administrator is made.
func TestOverToHTTPS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	dir := shortDir(t)
	m := startOnDatabase(t, dir)
	admin := firstPassword(t, dir)
	m.administers(m.signIn(admin, "mfa-enrollment", "password-change"))
	m.stop()

	// The browser is at https, and the proxy that ends it speaks http with
	// meshi.
	front := newTLSFront(t, testport.Addr(t))
	auth := filepath.Join(dir, "auth.yaml")
	if err := os.WriteFile(auth, []byte("apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: "+front.url+"\n"+
		"local: {enabled: true, bootstrap: {username: admin}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m = startOnDatabase(t, dir, "--auth-config="+auth, "--api-bind-address="+front.behind)
	s, err := admin.SignIn(t.Context(), front.url, front.transport)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Steps, []string{"mfa"}) {
		t.Errorf("the sign-in has the steps %v", s.Steps)
	}
	m.administers(s)
	var users struct {
		Items []struct{ Name string }
	}
	if err := s.Do(t.Context(), http.MethodGet, "/api/v1/users", nil, &users); err != nil || len(users.Items) != 1 || users.Items[0].Name != "admin" {
		t.Errorf("the users are %+v (%v)", users, err)
	}
	noTokens(t, dir)
	m.stop()
}

// TestBackupOfPeople: the backup of a meshi with people is put back at another
// place, without the directory of the first one, and people sign in there as
// before; no token appears. A backup from before --sign-in has tokens there.
func TestBackupOfPeople(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	dir, there := shortDir(t), shortDir(t)
	m := startOnDatabase(t, dir)
	admin := firstPassword(t, dir)
	m.signIn(admin, "mfa-enrollment", "password-change")
	backup, database := filepath.Join(dir, "backup.db"), "--database=sqlite:"+filepath.Join(dir, "meshi.db")
	runCommand(t, "database", "backup", backup, database)
	m.stop()

	restored := "--database=sqlite:" + filepath.Join(there, "meshi.db")
	keys, err := os.ReadFile(filepath.Join(dir, "meshi.db.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(there, "meshi.db.key"), keys, 0o600); err != nil {
		t.Fatal(err)
	}
	runCommand(t, "database", "restore", backup, "--yes", restored)
	m = startOnDatabase(t, there)
	m.administers(m.signIn(admin, "mfa"))
	noTokens(t, there)
	m.stop()

	// Over a database with people, one from before. It holds no secret, so it
	// needs no key.
	old := shortDir(t)
	fromRelease(t, old, "v0.1.0-rc.5")
	before := filepath.Join(old, "backup.db")
	if err := os.Rename(filepath.Join(old, "meshi.db"), before); err != nil {
		t.Fatal(err)
	}
	runCommand(t, "database", "restore", before, "--yes", restored)
	m = startOnDatabase(t, there)
	if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
		t.Errorf("with the admin token: %d %s (%v)", code, body, err)
	}
}

// TestCommandsOnAStoppedMeshi: the commands know from the database that people
// sign in with accounts of their own, and a token for scripts goes on when
// meshi starts again.
func TestCommandsOnAStoppedMeshi(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	dir := shortDir(t)
	m := startOnDatabase(t, dir)
	m.ready() // so that the one-time password is there
	m.stop()
	database := "--database=sqlite:" + filepath.Join(dir, "meshi.db")
	admin := firstPassword(t, dir)
	code, out, words := tryCommand(t.Context(), "user", "list", database)
	if code != 0 || !strings.Contains(out, "admin") || strings.Contains(words, "nobody has named its auth.yaml") {
		t.Errorf("user list: the code %d\n%s%s", code, out, words)
	}
	reset := runCommand(t, "user", "reset-password", "admin", "--reason=lost", "--yes", database)
	if strings.TrimSpace(reset) == admin.Password {
		t.Error("the reset gave the same password")
	}
	code, _, words = tryCommand(t.Context(), "token", "show", "admin", database)
	if code != 1 || !strings.Contains(words, "meshi makes none where people sign in with accounts of their own") || !strings.Contains(words, "'meshi user initial-password'") ||
		!strings.Contains(words, "'meshi token rotate admin'") || !strings.Contains(words, "If meshi is started with --tokens-dir") {
		t.Errorf("token show admin: the code %d\n%s", code, words)
	}
	// A token for scripts, and people as before.
	runCommand(t, "token", "rotate", "admin", "--yes", database)
	m = startOnDatabase(t, dir)
	if code, body, err := get(m.api+"/api/v1/info", m.token("admin")); err != nil || code != http.StatusOK {
		t.Errorf("with the admin token: %d %s (%v)", code, body, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "tokens", "viewer")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("there is a viewer token too (%v)", err)
	}
	admin.Password = strings.TrimSpace(reset)
	m.administers(m.signIn(admin, "mfa-enrollment", "password-change"))
}

// TestCommandBeforeTheTables: a command may be the first to make the tables,
// when a start ended between the key file and them. The next start is with
// people all the same.
func TestCommandBeforeTheTables(t *testing.T) {
	dir := shortDir(t)
	m := startOnDatabase(t, dir)
	m.stop()
	file := filepath.Join(dir, "meshi.db")
	if err := os.WriteFile(file, nil, 0o600); err != nil { // the key file stays
		t.Fatal(err)
	}
	if out := runCommand(t, "user", "list", "--database=sqlite:"+file); strings.Contains(out, "admin") {
		t.Fatalf("the database is not a new one:\n%s", out)
	}
	m = startOnDatabase(t, dir)
	if noted := m.note(); noted != SignInTwoFactor {
		t.Errorf("the database notes %q", noted)
	}
	noTokens(t, dir)
}

// TestRotateWhileItRuns: a script gets its token from a running meshi with
// people, which has none before.
func TestRotateWhileItRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a running meshi takes no commands")
	}
	if testing.Short() {
		t.Skip("meshi looks at the files every 5 seconds only")
	}
	dir := shortDir(t)
	m := startOnDatabase(t, dir)
	database := "--database=sqlite:" + filepath.Join(dir, "meshi.db")
	if code, _, words := tryCommand(t.Context(), "token", "rotate", "admin", database); code != 0 || !strings.Contains(words, "without a password and a second factor") {
		t.Errorf("token rotate admin: the code %d\n%s", code, words)
	}
	token := strings.TrimSpace(runCommand(t, "token", "show", "admin", database))
	waitFor(t, "the new token", 30*time.Second, func() error {
		if code, body, err := get(m.api+"/api/v1/info", token); err != nil || code != http.StatusOK {
			return fmt.Errorf("%d %s (%v)", code, body, err)
		}
		return nil
	})
	if strings.Contains(m.log.String(), token) {
		t.Error("the log has the token")
	}
	for name, want := range map[string]os.FileMode{"tokens": 0o700, "tokens/admin": 0o600} {
		if st, err := os.Stat(filepath.Join(dir, name)); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v (%v), want %v", name, st, err, want)
		}
	}
}

// TestNoteCannotBeWritten: the flag holds although the database takes no note,
// as with a full disk, and the log says that it holds only while it is there.
func TestNoteCannotBeWritten(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a lock")
	}
	dir := t.TempDir()
	fromRelease(t, dir, "v0.1.0-rc.5")
	file := filepath.Join(dir, "meshi.db")
	opts, err := completed(t, "", "--database=sqlite:"+file, "--api-bind-address="+testport.Addr(t))
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	opts.Logger = ctrlzap.New(ctrlzap.WriteTo(log))
	db, err := OpenDatabase(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	other, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	with, err := completed(t, "", "--database=sqlite:"+file, "--sign-in=password")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.settleSignIn(t.Context(), with); err != nil || db.signIn.word != SignInPassword {
		t.Errorf("people sign in with %+v (%v)", db.signIn, err)
	}
	if l := log.String(); !strings.Contains(l, "it holds only while --sign-in is there") || strings.Contains(l, "from now on") {
		t.Errorf("the log says\n%s", l)
	}
	if _, err := other.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	// The next start with the flag notes it, and a password alone is not noted.
	if err := db.settleSignIn(t.Context(), with); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(db.Config(), client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if noted, err := notedSignIn(t.Context(), c, "meshi"); err != nil || noted != SignInTwoFactor {
		t.Errorf("the database notes %q (%v)", noted, err)
	}
}

// tlsFront ends HTTPS in front of a meshi, as a proxy does.
type tlsFront struct {
	url, behind string
	transport   http.RoundTripper
}

// newTLSFront passes what it gets on to the address behind.
func newTLSFront(t *testing.T, behind string) tlsFront {
	t.Helper()
	server := httptest.NewTLSServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: "http", Host: behind})
		r.SetXForwarded()
		r.Out.Host = r.In.Host
	}})
	t.Cleanup(server.Close)
	return tlsFront{url: server.URL, behind: behind, transport: server.Client().Transport}
}
