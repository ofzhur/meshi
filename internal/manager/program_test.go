// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-logr/logr"
	coordinationv1 "k8s.io/api/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/testenv"
	"github.com/ofzhur/meshi/internal/testport"
	"github.com/ofzhur/meshi/internal/testpostgres"
)

// These tests run the program itself on a database on PostgreSQL, as people do:
// several processes, and the commands as the log and the answers print them.
// Everything secret is planted, and looked for in all that comes out.

// program is the meshi that buildProgram made.
var program struct {
	once sync.Once
	dir  string
	err  error
}

func buildProgram(t *testing.T) string {
	t.Helper()
	program.once.Do(func() {
		if program.dir, program.err = os.MkdirTemp("", "meshi-program-"); program.err != nil {
			return
		}
		args := []string{"build", "-o", filepath.Join(program.dir, "meshi")}
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				if s.Key == "-race" && s.Value == "true" {
					args = append(args, "-race") // its packages are built already
				}
			}
		}
		if out, err := exec.Command("go", append(args, "github.com/ofzhur/meshi/cmd/meshi")...).CombinedOutput(); err != nil {
			program.err = fmt.Errorf("%w: %s", err, out)
		}
	})
	if program.err != nil {
		t.Fatalf("building meshi: %v", program.err)
	}
	return filepath.Join(program.dir, "meshi")
}

// installation are machines with a meshi on one database.
type installation struct {
	*sharedDatabase
	dir, passwords string
	// env are what every process has in its environment. None of it may count.
	env []string
	// secrets are what must not be in said, which is all that came out.
	secrets map[string]string
	said    []fmt.Stringer
}

const plantedElsewhere = "planted-by-an-environment-0123456789"

func newInstallation(t *testing.T) *installation {
	t.Helper()
	s := newSharedDatabase(t)
	i := &installation{sharedDatabase: s, dir: filepath.Dir(s.keys), secrets: map[string]string{"the password": s.at.Password, "a password of the environment": plantedElsewhere}}
	i.passwords = filepath.Join(i.dir, "db-password")
	pass := filepath.Join(i.dir, ".pgpass")
	if err := errors.Join(os.WriteFile(i.passwords, []byte(s.at.Password+"\n"), 0o600), os.WriteFile(pass, []byte("*:*:*:*:"+plantedElsewhere+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	i.env = []string{
		"HOME=" + i.dir, "PATH=" + os.Getenv("PATH"),
		"PGHOST=" + testport.Addr(t), "PGPORT=1", "PGUSER=nobody", "PGPASSWORD=" + plantedElsewhere, "PGPASSFILE=" + pass, "PGDATABASE=nothing", "PGSERVICE=nothing",
		"PGSSLMODE=verify-full", "PGSSLROOTCERT=" + pass, "PGOPTIONS=-c search_path=nowhere", "PGTARGETSESSIONATTRS=standby", "PGAPPNAME=psql", "PGCONNECT_TIMEOUT=1",
	}
	t.Cleanup(i.checkSecrets)
	return i
}

func (i *installation) checkSecrets() {
	for what, secret := range i.secrets {
		for _, said := range i.said {
			for form, text := range map[string]string{"": secret, " in base64": base64.StdEncoding.EncodeToString([]byte(secret))} {
				if at := strings.Index(said.String(), text); at >= 0 {
					i.t.Errorf("%s%s came out, after %q", what, form, said.String()[max(0, at-200):at])
				}
			}
		}
	}
}

// flags are those that find the database, with the key file keys.
func (i *installation) flags(keys string) []string {
	return []string{"--database=" + strings.Replace(i.url(), ":"+i.at.Password+"@", "@", 1), "--database-password-file=" + i.passwords, "--database-key-file=" + keys}
}

// served is a meshi that serves.
type served struct {
	t    *testing.T
	api  string
	cmd  *exec.Cmd
	log  *syncBuffer
	done chan struct{}
}

// serve starts a meshi with args beside its addresses.
func (i *installation) serve(args ...string) *served {
	i.t.Helper()
	p := startProgram(i.t, i.dir, i.env, args...)
	i.said = append(i.said, p.log)
	return p
}

// startProgram starts the program in dir, with args beside its addresses.
func startProgram(t *testing.T, dir string, env []string, args ...string) *served {
	t.Helper()
	p := &served{t: t, api: "http://" + testport.Addr(t), log: &syncBuffer{}, done: make(chan struct{})}
	p.cmd = exec.Command(buildProgram(t), append([]string{"--api-bind-address=" + strings.TrimPrefix(p.api, "http://"), "--health-probe-bind-address=0", "--metrics-bind-address=0",
		"--ump-storage=" + noStorage}, args...)...)
	p.cmd.Env, p.cmd.Stdout, p.cmd.Stderr, p.cmd.Dir = env, p.log, p.log, dir
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		<-p.done
		if t.Failed() {
			t.Logf("the log of the meshi at %s:\n%s", p.api, p.log)
		}
	})
	return p
}

// ready waits until p says that it is ready, and returns what it says then.
func (p *served) ready() string {
	p.t.Helper()
	const word = "meshi is ready: "
	waitFor(p.t, "the word that meshi is ready", 2*time.Minute, func() error {
		select {
		case <-p.done:
			p.t.Fatalf("meshi has ended with the code %d", p.cmd.ProcessState.ExitCode())
		default:
		}
		if !strings.Contains(p.log.String(), word) {
			return errors.New("it is not there")
		}
		return nil
	})
	_, text, _ := strings.Cut(p.log.String(), word)
	text, _, _ = strings.Cut(text, "\n")
	return text
}

// end waits for the end of p, and returns its exit code.
func (p *served) end(within time.Duration) int {
	p.t.Helper()
	select {
	case <-p.done:
	case <-time.After(within):
		p.t.Fatalf("meshi did not end within %v", within)
	}
	return p.cmd.ProcessState.ExitCode()
}

func (p *served) stop() {
	p.t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		p.t.Fatal(err)
	}
	if code := p.end(time.Minute); code != 0 {
		p.t.Errorf("after SIGTERM meshi ended with the code %d", code)
	}
}

// shell runs line, in which meshi is the program, as a person types it. env is
// added to that of everybody.
func (i *installation) shell(line, stdin string, env ...string) (code int, out, errs string) {
	i.t.Helper()
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.Env = append(append([]string{}, i.env...), env...)
	cmd.Env = append(cmd.Env, "PATH="+filepath.Dir(buildProgram(i.t))+":"+os.Getenv("PATH"))
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Dir = strings.NewReader(stdin), stdout, stderr, i.dir
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		i.t.Fatal(err)
	}
	i.said = append(i.said, stderr)
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}

// command runs a command of meshi's with the flags for the database, and wants
// it to end well.
func (i *installation) command(words, stdin string) (out, errs string) {
	i.t.Helper()
	code, out, errs := i.shell("meshi "+words+" "+strings.Join(i.flags(i.keys), " "), stdin)
	if code != 0 {
		i.t.Fatalf("meshi %s: the code %d\n%s%s", words, code, out, errs)
	}
	return out, errs
}

func wantLines(t *testing.T, what, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !regexp.MustCompile(w).MatchString(text) {
			t.Errorf("%s has nothing like\n  %s\nbut\n%s", what, w, text)
		}
	}
}

// copyKeys is the key file as a person copies it to another machine.
func (i *installation) copyKeys() string {
	i.t.Helper()
	text, err := os.ReadFile(i.keys)
	other := filepath.Join(i.t.TempDir(), "meshi.key")
	if err := errors.Join(err, os.WriteFile(other, text, 0o600)); err != nil {
		i.t.Fatal(err)
	}
	return other
}

// TestProgramOnPostgres: a person follows what meshi says: the first start, the
// administrator, a second machine, and each of the commands, beside both. What a
// command changes counts for both meshis at once.
func TestProgramOnPostgres(t *testing.T) {
	i := newInstallation(t)
	t.Parallel()
	here := i.serve(i.flags(i.keys)...)
	welcome := here.ready()
	wantLines(t, "the log of the first start", here.log.String(), `made the tables in the empty database`)
	wantLines(t, "the word that meshi is ready", welcome, `^open `+here.api+` and sign in as admin with the one-time password, .*'meshi user initial-password --database postgres://`)
	_, show, _ := strings.Cut(welcome, "'")
	show, _, _ = strings.Cut(show, "' shows it")
	code, password, errs := i.shell(strings.ReplaceAll(show, `\"`, `"`), "")
	if code != 0 || len(strings.TrimSpace(password)) < 15 {
		t.Fatalf("%s: the code %d and %q %q", show, code, password, errs)
	}
	i.secrets["the one-time password"] = strings.TrimSpace(password)

	there := i.serve(i.flags(i.copyKeys())...)
	there.ready()
	wantLines(t, "the log of the second machine", there.log.String(), `opened the database`)
	if text := here.log.String() + there.log.String(); strings.Contains(text, "WARNING") || strings.Contains(text, "meshi.sock") {
		t.Error("a start warns of something, or speaks of a socket")
	}

	out, _ := i.command("user list", "")
	wantLines(t, "user list", out, `(?m)^NAME +STATE`, `(?m)^admin +`)

	// People have accounts, so there is no token until somebody makes one.
	if code, out, errs := i.shell("meshi token show admin "+strings.Join(i.flags(i.keys), " "), ""); code != 1 || out != "" {
		t.Errorf("token show without a token: the code %d and %q", code, out)
	} else {
		wantLines(t, "token show without a token", errs, `the role admin has no token: there is none in the key admin of the Secret meshi/meshi-api-tokens\. .*meshi token rotate admin`)
	}
	token := func() string {
		t.Helper()
		out, errs := i.command("token rotate admin --yes", "")
		wantLines(t, "token rotate", out, `^The role admin has a new token, in the database, for every meshi on it\.`)
		wantLines(t, "the audit log of token rotate", errs, `"event":"auth.token.rotated"`, `To end it, run 'meshi token rotate admin' again`)
		out, _ = i.command("token show admin", "")
		tok := strings.TrimSpace(out)
		i.secrets["the token "+fmt.Sprint(len(i.secrets))] = tok
		return tok
	}
	answers := func(what, tok string, want int) {
		t.Helper()
		for _, p := range []*served{here, there} {
			waitFor(t, what, 30*time.Second, func() error {
				code, body, err := get(p.api+"/api/v1/info", tok)
				if err != nil || code != want {
					return fmt.Errorf("%s: %d %s %v", p.api, code, body, err)
				}
				if want == http.StatusOK && !strings.Contains(body, `"storage":"postgres"`) {
					return errors.New("the storage is another one in " + body)
				}
				return nil
			})
		}
	}
	old := token()
	answers("the token", old, http.StatusOK)
	newer := token()
	answers("the next token", newer, http.StatusOK)
	answers("the token until now", old, http.StatusUnauthorized)

	// The commands that need nothing of their own here.
	const clientSecret = "planted-client-secret-0123456789"
	i.secrets["a client secret"] = clientSecret
	out, _ = i.command("secret set meshi-idp-corp clientSecret", clientSecret+"\n")
	wantLines(t, "secret set", out, `^Wrote the key clientSecret of the Secret meshi/meshi-idp-corp`)
	out, _ = i.command("keyring rotate --yes", "")
	wantLines(t, "keyring rotate", out, `(?m)^Every session has ended \(0\)\.`, `(?m)^Each meshi on the database takes the new key within 30 seconds\. Until then a sign-in can fail, or its session can end again\.$`)
	code, _, errs = i.shell("meshi host forget-key default/robot-main-2345678 "+strings.Join(i.flags(i.keys), " "), "")
	if code != 1 || !strings.Contains(errs, "there is no host default/robot-main-2345678") {
		t.Errorf("host forget-key: the code %d and %s", code, errs)
	}

	out, _ = i.command("database check", "")
	wantLines(t, "database check", out, `(?m)^Database:  postgres://\S+@\S+/\S+ \(\S+ [KM]iB\)$`, `(?m)^Server:    PostgreSQL \d\S*.*, the primary, with no standby connected$`,
		`(?m)^Way there: no TLS, and no network between$`, `(?m)^Durable:   fsync on, synchronous_commit local, `, `(?m)^Clock:     as that of this machine$`,
		`(?m)^Version:   \d+ of the tables and \d+ of the objects; `, `(?m)^Contents:  .*1 user`, `(?m)^Meshis:    \S`, `(?m)^Key file:  `+regexp.QuoteMeta(i.keys)+`$`,
		`(?m)^Key:       \S+ encrypts \d+ secrets$`, `(?m)^Backups:   they need the key \S+, which is not in them`, `(?m)^It is in order\.$`)

	// What PostgreSQL's own programs do is printed.
	code, out, errs = i.shell("meshi database backup meshi.dump "+strings.Join(i.flags(i.keys), " "), "")
	if code != 1 || !strings.Contains(errs, "nothing has changed: a database on a PostgreSQL server is copied and put back with PostgreSQL's own programs") {
		t.Errorf("database backup: the code %d and %s", code, errs)
	}
	wantLines(t, "database backup", out, `(?m)^  pg_dump --format=custom --file='`+regexp.QuoteMeta(filepath.Join(i.dir, "meshi.dump"))+`' 'postgres://\S+'$`, regexp.QuoteMeta(i.keys))
	code, out, _ = i.shell("meshi database restore meshi.dump --yes "+strings.Join(i.flags(i.keys), " "), "")
	host, _ := os.Hostname()
	if code != 1 {
		t.Errorf("database restore ends with %d", code)
	}
	wantLines(t, "database restore", out, `(?m)^1\. Stop every meshi on the database\. Connected now: .*`+regexp.QuoteMeta(strings.Split(host, ".")[0]), `(?m)^     ALTER DATABASE (\S+) RENAME TO \S+_before;$`,
		`(?m)^     pg_restore --exit-on-error --single-transaction --no-owner --dbname='postgres://\S+_restored' '/\S+/meshi\.dump'$`, `(?m)^     meshi database check --database postgres://\S+_restored --database-password-file `)
	for _, p := range []*served{here, there} { // which read it by themselves
		waitFor(t, "the new key of the sessions", 2*time.Minute, func() error {
			if !strings.Contains(p.log.String(), "keyring changed") {
				return errors.New("no word of it at " + p.api)
			}
			return nil
		})
	}
	here.stop()
	answersOne := func(p *served) {
		t.Helper()
		if code, _, err := get(p.api+"/api/v1/info", newer); err != nil || code != http.StatusOK {
			t.Errorf("after the other one has stopped: %d %v", code, err)
		}
	}
	answersOne(there)
	there.stop()
}

// TestProgramFirstTogether: of several first starts at once, with copies of one
// key file, each gets ready, one makes the tables, and there is one pair of
// tokens. Of two that would each make a key of their own one works, and
// the other one ends and says which key it needs.
func TestProgramFirstTogether(t *testing.T) {
	i := newInstallation(t)
	var all []*served
	// With the file on a disk that all of them see, the first to come makes it.
	for range 3 {
		all = append(all, i.serve(append(i.flags(i.keys), "--sign-in=token")...))
	}
	logs := ""
	for _, p := range all {
		p.ready()
		logs += p.log.String()
	}
	if n := strings.Count(logs, "made the tables in the empty database"); n != 1 {
		t.Errorf("%d of them have made the tables", n)
	}
	if n := strings.Count(logs, "made new tokens for the API and the UI"); n != 1 {
		t.Errorf("%d of them have made the tokens", n)
	}
	out, _ := i.command("token show viewer", "")
	i.secrets["the viewer token"] = strings.TrimSpace(out)
	for _, p := range all {
		if code, _, err := get(p.api+"/api/v1/info", strings.TrimSpace(out)); err != nil || code != http.StatusOK {
			t.Errorf("the token: %d %v", code, err)
		}
		p.stop()
	}

	other := newInstallation(t)
	keys := []string{filepath.Join(other.dir, "a.key"), filepath.Join(other.dir, "b.key")}
	two := []*served{other.serve(other.flags(keys[0])...), other.serve(other.flags(keys[1])...)}
	var loser *served
	waitFor(t, "the end of one", 2*time.Minute, func() error {
		for _, p := range two {
			select {
			case <-p.done:
				loser = p
				return nil
			default:
			}
		}
		return errors.New("both run")
	})
	winner := two[0]
	if loser == winner {
		winner = two[1]
	}
	winner.ready()
	if code := loser.end(time.Minute); code != 1 {
		t.Errorf("the other one ends with the code %d", code)
	}
	wantLines(t, "the last line of the other one", loser.log.String(), `(?m)^meshi: .*the database has secrets under the key \S+, .*key file`)
	winner.stop()
}

// TestProgramFirstPeople: of several first starts at once each lets the same
// administrator in, with the same password, and everything was made once.
func TestProgramFirstPeople(t *testing.T) {
	i := newInstallation(t)
	t.Parallel()
	var all []*served
	for range 3 {
		all = append(all, i.serve(i.flags(i.keys)...))
	}
	for _, p := range all {
		wantLines(t, "the word that meshi is ready", p.ready(), `^open `+p.api+` and sign in as admin with the one-time password, `)
	}
	out, _ := i.command("user initial-password", "")
	i.secrets["the one-time password"] = strings.TrimSpace(out)
	for _, p := range all {
		b := (&authMeshi{t: t, api: p.api}).browser()
		if code, _, body := b.do(http.MethodPost, "/api/v1/auth/login/password", map[string]string{"username": "admin", "password": strings.TrimSpace(out)}); code != http.StatusOK || !strings.Contains(body, "mfa-enrollment") {
			t.Errorf("%s: the sign-in as admin: %d %s", p.api, code, body)
		}
	}
	if noted := i.noted(); noted != SignInTwoFactor {
		t.Errorf("the database notes %q", noted)
	}
	logs := ""
	for _, p := range all {
		p.stop()
		logs += p.log.String()
	}
	// The administrator's two roles are two bindings.
	for event, want := range map[string]int{audit.KeyringCreated: 1, audit.BootstrapCreated: 1, audit.BindingCreated: 2} {
		if n := strings.Count(logs, `"event":"`+event+`"`); n != want {
			t.Errorf("the audit logs have %s %d times, want %d", event, n, want)
		}
	}
}

// noted is how people sign in, as the database notes it.
func (i *installation) noted() string {
	i.t.Helper()
	word, err := notedSignIn(i.t.Context(), clientOf(i.t, i.open(i.at, logr.Discard())), DatabaseSystemNamespace)
	if err != nil {
		i.t.Fatal(err)
	}
	return word
}

// TestProgramFirstDiffer: of two first starts at once only one wants the shared
// tokens. It has them, and the other one goes by what the database notes, which is
// the way of the one that made the tables.
func TestProgramFirstDiffer(t *testing.T) {
	i := newInstallation(t)
	t.Parallel()
	tokens, plain := i.serve(append(i.flags(i.keys), "--sign-in=token")...), i.serve(i.flags(i.keys)...)
	wantLines(t, "the one with the flag", tokens.ready(), `^open `+tokens.api+` and sign in with the admin token`)
	want := map[string]string{SignInTwoFactor: "sign in as admin with the one-time password", SignInToken: "sign in with the admin token"}[i.noted()]
	if said := plain.ready(); want == "" || !strings.Contains(said, want) {
		t.Errorf("the database notes %q, and the other one says %q", i.noted(), said)
	}
	tok, _ := i.command("token show admin", "")
	i.secrets["the admin token"] = strings.TrimSpace(tok)
	for _, p := range []*served{tokens, plain} {
		waitFor(t, "the token", 30*time.Second, func() error {
			if code, body, err := get(p.api+"/api/v1/info", strings.TrimSpace(tok)); err != nil || code != http.StatusOK {
				return fmt.Errorf("%s: %d %s %v", p.api, code, body, err)
			}
			return nil
		})
		p.stop()
	}
}

// TestPostgresSignInWords: what the log says of the way to sign in holds for every
// meshi on the database: how the others follow, and that each needs an auth.yaml.
func TestPostgresSignInWords(t *testing.T) {
	i := newInstallation(t)
	ownMetrics(t)
	const others = "The other meshis on the database do the same once they are started again without a --sign-in of their own"
	for _, c := range []struct {
		what  string
		flags []string
		want  string // "" is no word of the other meshis
	}{
		{"the first start, with tokens", []string{"--sign-in=token"}, ""},
		{"without the flag", nil, "For accounts with a second factor, start meshi once with --sign-in=two-factor; the tokens go on working. " + others + ". If you want the tokens"},
		{"over to people", []string{"--sign-in=two-factor"}, "The shared tokens that are there go on working. " + others},
		{"once more", nil, ""},
		{"in the network", []string{"--allowed-hosts=meshi.example.com"}, "how people sign in (--auth-config; docs/install.md, \\\"Sign-in for people\\\"). Every meshi on the database needs the same file"},
	} {
		log, db, err := startOnServer(t, "", slices.Concat(i.flags(i.keys), c.flags)...)
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
		if c.want == "" && (strings.Contains(log, others) || strings.Contains(log, "Every meshi on the database needs")) || !strings.Contains(log, c.want) {
			t.Errorf("%s: the log says\n%s\nwant %q", c.what, log, c.want)
		}
	}
}

// TestProgramLosesTheLead: a leader that cannot reach the database for so long
// that another meshi may lead ends itself, with the code that has the service
// start it again, and a line that says that this is all right. Started again, it
// works on.
func TestProgramLosesTheLead(t *testing.T) {
	if testing.Short() {
		t.Skip("takes more than a minute")
	}
	i := newInstallation(t)
	t.Parallel()
	direct := i.at
	at, l := i.through()
	i.at = at
	p := i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	p.ready()
	db := i.open(direct, logr.Discard())
	waitFor(t, "the lead", time.Minute, func() error {
		lease := &coordinationv1.Lease{}
		return clientOf(t, db).Get(t.Context(), client.ObjectKey{Namespace: DatabaseSystemNamespace, Name: LeaderElectionID}, lease)
	})
	l.set(true, false)
	began := time.Now()
	if code := p.end(3 * time.Minute); code != 1 {
		t.Errorf("it ends with the code %d", code)
	}
	t.Logf("it has ended after %v", time.Since(began))
	// The end of the audit log comes after it.
	lines := strings.Split(strings.TrimSpace(p.log.String()), "\n")
	if last := strings.Join(lines[max(0, len(lines)-2):], "\n"); !strings.Contains(last, "it has lost the lead; its service starts it again") {
		t.Errorf("its last lines are\n%s", last)
	}
	l.set(false, false)
	again := i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	again.ready()
	again.stop()
}

// TestProgramCommandsWait: a command that comes right after a first start waits
// for what that is about to make, when the settings name the database; and it
// makes nothing itself. A database that is empty, or older or newer than this
// meshi, gets a sentence.
func TestProgramCommandsWait(t *testing.T) {
	i := newInstallation(t)
	variable := "MESHI_DATABASE=" + i.url()
	empty := func(env ...string) time.Duration {
		t.Helper()
		began := time.Now()
		words := []string{"meshi", "token", "show", "admin", "--database-key-file=" + i.keys}
		if len(env) == 0 {
			words = append(words[:4], i.flags(i.keys)...)
		}
		code, out, errs := i.shell(strings.Join(words, " "), "", env...)
		if code != 1 || out != "" || !strings.Contains(errs, "it is empty, and only a meshi that starts makes the tables: start the service first, or name the right database") {
			t.Errorf("an empty database: the code %d, %q and %s", code, out, errs)
		}
		took := time.Since(began)
		if _, err := os.Stat(i.keys); err == nil {
			t.Error("a command has made a key file")
		}
		return took
	}
	// A machine with other tests may be slow, but not each time.
	const wait = 5 * time.Second
	for try := 1; ; try++ {
		took := empty()
		if took < wait {
			break
		}
		if try == 5 {
			t.Fatalf("the command waits, although only the flags name the database: %v", took)
		}
	}
	if took := empty(variable); took < wait {
		t.Errorf("the command waits only %v for a first start", took)
	}

	type result struct {
		code      int
		out, errs string
	}
	done := make(chan result, 1)
	p := i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	waitFor(t, "the tables", time.Minute, func() error {
		_, err := os.Stat(i.keys)
		return err
	})
	go func() {
		code, out, errs := i.shell("meshi token show admin --database-key-file="+i.keys, "", variable)
		done <- result{code, out, errs}
	}()
	if r := <-done; r.code != 0 || len(strings.TrimSpace(r.out)) != 48 {
		t.Errorf("right after the start: the code %d, %d characters and %s", r.code, len(r.out), r.errs)
	} else {
		i.secrets["the admin token"] = strings.TrimSpace(r.out)
	}
	p.ready()
	p.stop()

	for _, c := range []struct{ change, want string }{
		{`UPDATE meta SET object_version = object_version - 1, written_by = 'v0.0.1'`, "it is that of an older meshi (v0.0.1): only a meshi that starts brings it up to date: start the service of this version first"},
		{`UPDATE meta SET object_version = object_version + 2, written_by = 'v9.9.9'`, "a newer meshi (v9.9.9) has taken it over"},
	} {
		if err := testpostgres.Run(i.at, c.change); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := i.shell("meshi user list "+strings.Join(i.flags(i.keys), " "), ""); code != 1 || !strings.Contains(errs, c.want) {
			t.Errorf("%s: the code %d and %s", c.change, code, errs)
		}
	}
}

// TestProgramRestoreLines: what restore prints for the administrator of the
// server is what that takes, line by line. A machine that is gone may have left
// sessions there, and the database gets its name all the same.
func TestProgramRestoreLines(t *testing.T) {
	i := newInstallation(t)
	p := i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	p.ready()
	p.stop()
	server, err := testpostgres.Server()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, other := range []string{"_before", "_restored"} {
			if err := testpostgres.Run(server, `DROP DATABASE IF EXISTS `+i.at.Database+other+` WITH (FORCE)`); err != nil {
				t.Error(err)
			}
		}
	})
	left, err := testpostgres.Open(i.at)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = left.Close() }()
	if err := left.Ping(); err != nil {
		t.Fatal(err)
	}
	code, out, _ := i.shell("meshi database restore meshi.dump --yes "+strings.Join(i.flags(i.keys), " "), "")
	var lines []string
	for line := range strings.Lines(out) {
		if line = strings.TrimSpace(line); strings.HasSuffix(line, ";") {
			lines = append(lines, line)
		}
	}
	if code != 1 || len(lines) != 5 {
		t.Fatalf("the code %d and the lines\n%s", code, strings.Join(lines, "\n"))
	}
	rename, makes, revokes, ends, back := lines[0], lines[1], lines[2], lines[3], lines[4]
	if err := testpostgres.Run(server, rename); err == nil || !strings.Contains(err.Error(), "is being accessed by other users") {
		t.Errorf("%s beside a session: %v", rename, err)
	}
	// A session that was told to end takes a moment.
	waitFor(t, "the database gets another name", time.Minute, func() error { return testpostgres.Run(server, ends, rename) })
	if err := testpostgres.Run(server, makes, revokes, back); err != nil {
		t.Fatal(err)
	}
	// The role of meshi can still get in, and make its tables.
	p = i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	p.ready()
	wantLines(t, "the log of the start on the new database", p.log.String(), `made the tables in the empty database`)
	_, out, _ = i.shell("meshi database check "+strings.Join(i.flags(i.keys), " "), "")
	if strings.Contains(out, "REVOKE CONNECT") {
		t.Errorf("the check finds that everybody may connect:\n%s", out)
	}
	p.stop()
}

// TestProgramCheck: what database check finds: a copy of the key file that lacks
// the key of the database, and a database that was put back. Whoever writes there
// first, a start or a command, has the line about it in its audit log, and nobody
// else.
func TestProgramCheck(t *testing.T) {
	i := newInstallation(t)
	p := i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	p.ready()
	check := func(keys string, want int, lines ...string) {
		t.Helper()
		code, out, errs := i.shell("meshi database check "+strings.Join(i.flags(keys), " "), "")
		if code != want {
			t.Errorf("the code is %d, want %d: %s", code, want, errs)
		}
		wantLines(t, "database check", out, lines...)
	}
	missing := filepath.Join(i.dir, "missing.key")
	check(missing, 1, `(?m)^Problem:   the database has secrets under the key \S+, and the key file `+regexp.QuoteMeta(missing)+` does not exist: copy the key file of another meshi on this database there`)
	if err := os.WriteFile(missing, []byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("k"), 32))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(missing, 1, `(?m)^Problem:   the database has secrets under the key \S+, which is not in the key file `)
	p.stop()
	check(i.keys, 0, `(?m)^Meshis:    none is connected$`, `(?m)^It is in order\.$`)

	// As pg_restore leaves it, in a table with another number.
	if err := testpostgres.Run(i.at, `UPDATE meta SET origin = 'another'`); err != nil {
		t.Fatal(err)
	}
	i.wantLoss("its log before", p.log.String(), false)
	check(i.keys, 0, `(?m)^Note:      it is on another server than when a meshi last wrote, or was put back from a backup\. .*The last change that is there from before is of 20\d\d-\d\d-\d\d .*, by the clock of the server: what was changed after it is missing\..*'meshi token rotate admin'`, `(?m)^It is in order\.$`)
	p = i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	p.ready()
	waitFor(t, "the loss is noted", time.Minute, func() error {
		_, out, _ := i.shell("meshi database check "+strings.Join(i.flags(i.keys), " "), "")
		if !strings.Contains(out, "it may have lost its last changes on ") {
			return errors.New("it is not in\n" + out)
		}
		return nil
	})
	var info struct{ Storage string }
	tok, _ := i.command("token show admin", "")
	i.secrets["the admin token"] = strings.TrimSpace(tok)
	if _, body, err := get(p.api+"/api/v1/info", strings.TrimSpace(tok)); err != nil || json.Unmarshal([]byte(body), &info) != nil || info.Storage != "postgres" {
		t.Errorf("%s %v", body, err)
	}
	p.stop()
	i.wantLoss("the log of the start", p.log.String(), true)

	// A command may be the first that writes, and is the one that tells it then.
	if err := testpostgres.Run(i.at, `UPDATE meta SET origin = 'one more'`); err != nil {
		t.Fatal(err)
	}
	_, errs := i.command("token rotate viewer --yes", "")
	i.wantLoss("what the command says", errs, true)
	p = i.serve(append(i.flags(i.keys), "--sign-in=token")...)
	p.ready()
	p.stop()
	i.wantLoss("the log of the start after it", p.log.String(), false)
}

// wantLoss checks that text, which is what has a name, has one line of the audit
// log about a loss, that of now, or none.
func (i *installation) wantLoss(what, text string, there bool) {
	i.t.Helper()
	var found []audit.Event
	for line := range strings.Lines(text) {
		var e audit.Event
		if strings.Contains(line, `"logger":"audit"`) && json.Unmarshal([]byte(line), &e) == nil && e.Event == audit.DatabaseChangesLost {
			found = append(found, e)
		}
	}
	if !there {
		if len(found) != 0 {
			i.t.Errorf("%s: %+v", what, found)
		}
		return
	}
	if len(found) != 1 {
		i.t.Fatalf("%s has %d lines about a loss, want 1:\n%s", what, len(found), text)
	}
	db, err := testpostgres.Open(i.at)
	if err != nil {
		i.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var lost, last int64
	if err := db.QueryRowContext(i.t.Context(), `SELECT lost_at, (SELECT max(written) FROM commits WHERE rev < history_began) FROM meta`).Scan(&lost, &last); err != nil {
		i.t.Fatal(err)
	}
	e := found[0]
	want := audit.Event{
		Time: e.Time, Event: audit.DatabaseChangesLost, Outcome: audit.Failure, Actor: audit.Actor{Name: "meshi:database", Kind: audit.KindSystem},
		Target: &audit.Target{Kind: "Database", Name: testenv.Server(i.at).String()},
		Details: map[string]string{
			"lostAt":       time.UnixMicro(lost).UTC().Format(time.RFC3339),
			"lastChangeAt": time.Unix(last, 0).UTC().Format(time.RFC3339),
			"message":      "another server has taken over, or the database is a copy, or was put back from a backup. Changes may be missing: all since the last one that is there",
		},
	}
	if !reflect.DeepEqual(e, want) || strings.Contains(want.Target.Name, i.at.Password) {
		i.t.Errorf("%s:\n%+v %+v, want\n%+v %+v", what, e, e.Target, want, want.Target)
	}
}
