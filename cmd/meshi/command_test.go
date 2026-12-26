// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// These tests run meshi's commands as a person does, with meshi running
// and with meshi stopped. What each command says in which case is in the
// tests of internal/command.

// shows are the commands whose output is a secret.
var shows = []string{"token show", "user initial-password", "user reset-password"}

// commandLine is a command for the site's database.
func (s *site) commandLine(args ...string) *exec.Cmd {
	line := slices.Concat(localOnly(), []string{buildMeshi(s.t)}, args)
	cmd := exec.CommandContext(s.t.Context(), line[0], line[1:]...)
	cmd.Env = []string{"HOME=" + s.home, "MESHI_DATABASE=sqlite:" + s.file("meshi.db")}
	return cmd
}

// command runs a command, and returns its exit code, its output, and what
// it said on the standard error. checkNoLeak looks at both, except at the
// output of a command that is there to show a secret.
func (s *site) command(in string, args ...string) (code int, out, errs string) {
	s.t.Helper()
	cmd := s.commandLine(args...)
	output, notes := &lockedBuffer{}, &lockedBuffer{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(in), output, notes
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		s.t.Fatal(err)
	}
	s.logs = append(s.logs, notes)
	if !slices.Contains(shows, strings.Join(args[:min(2, len(args))], " ")) {
		s.logs = append(s.logs, output)
	}
	return cmd.ProcessState.ExitCode(), output.String(), notes.String()
}

// must runs a command that must succeed, and returns its output.
func (s *site) must(in string, args ...string) string {
	s.t.Helper()
	code, out, errs := s.command(in, args...)
	if code != 0 {
		s.t.Fatalf("meshi %s: the code %d\n%s%s", strings.Join(args, " "), code, out, errs)
	}
	return out
}

// refuses runs a command that must fail with a line that matches want.
func (s *site) refuses(want string, args ...string) {
	s.t.Helper()
	code, out, errs := s.command("", args...)
	if code != 1 || out != "" || strings.Count(errs, "\n") != 1 || !regexp.MustCompile(want).MatchString(errs) {
		s.t.Errorf("meshi %s: the code %d\n%s%s, want %s", strings.Join(args, " "), code, out, errs, want)
	}
}

// TestCommands: each command does its work on a meshi that runs, which
// goes on with what it has changed, and on one that is stopped, which the
// next start shows.
func TestCommands(t *testing.T) {
	const providerToken, clientSecret = "planted-provider-token-4712", "planted-client-secret-4712"
	const hostKey = "SHA256:4fQ0000000000000000000000000000000000000000"
	cloud := fakehetzner.NewDefaultCloud(providerToken)
	cloud.SetActionDuration(0)
	isp := httptest.NewServer(cloud)
	defer isp.Close()
	s := newSite(t)
	s.secrets["the ISP's token"], s.secrets["the client secret"] = providerToken, clientSecret
	token := func(role string) string {
		t.Helper()
		b, err := os.ReadFile(s.file("tokens/" + role))
		if err != nil {
			t.Fatal(err)
		}
		value := strings.TrimSpace(string(b))
		s.secrets[fmt.Sprintf("the %s token %d", role, len(s.secrets))] = value
		return value
	}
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
	withAuth := "--auth-config=" + auth

	m := s.start(nil, withTokens)
	s.secrets["the admin token"] = token("admin")
	m.stop()
	s.store(func(c client.Client) error {
		return c.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "fake-isp"},
			Data:       map[string][]byte{"token": []byte(providerToken), "url": []byte(isp.URL)},
		})
	})
	start := func() *meshi { return s.start(nil, withAuth, "--acquisition-for-new-accounts=false") }
	m = start()
	s.want(http.MethodPost, "/api/v1/accounts", map[string]any{"name": "cloud-main", "type": "hetzner-cloud", "existingSecret": "fake-isp"}, nil)
	waitFor(t, "the account's hosts", func() error {
		if n := len(s.hosts()); n != len(cloud.Servers()) {
			return fmt.Errorf("there are %d, want %d", n, len(cloud.Servers()))
		}
		return nil
	})
	host := client.ObjectKey{Namespace: "default", Name: s.hosts()[fmt.Sprint(fakehetzner.CloudWebFSN)].Name}

	own := strings.TrimSpace(s.must("", "user", "initial-password"))
	s.secrets["the first one-time password"] = own
	// signIn signs alice in with a one-time password, and gives her one of
	// her own.
	n := 0
	signIn := func(password string) *http.Client {
		t.Helper()
		n++
		own = fmt.Sprintf("Planted-Passphrase-%d", 4712+n)
		s.secrets[own] = own
		alice := s.browser()
		s.signIn(alice, password, "password-change")
		if code, body := s.do(alice, http.MethodPost, "/api/v1/auth/login/password-change", map[string]string{"newPassword": own}); code != http.StatusOK {
			t.Fatalf("a password of one's own: %d %s", code, body)
		}
		return alice
	}
	session := func(c *http.Client) int {
		t.Helper()
		code, _ := s.do(c, http.MethodGet, "/api/v1/hosts", nil)
		return code
	}
	alice := signIn(own)

	for _, running := range []bool{true, false} {
		when := map[bool]string{true: "with meshi running", false: "with meshi stopped"}[running]
		m.stop()
		// What people and controllers have done before.
		s.store(func(c client.Client) error {
			var u authv1alpha1.MeshiUser
			var h v1alpha1.MeshiHost
			if err := errors.Join(c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: "alice"}, &u), c.Get(t.Context(), host, &h)); err != nil {
				return err
			}
			u.Spec.Disabled = true
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: hostKey}
			return errors.Join(c.Update(t.Context(), &u), c.Status().Update(t.Context(), &h))
		})
		// up is there while meshi should run, and down while it should not.
		up := func() { m = start() }
		down := func() {}
		if running {
			up, down = func() {}, func() { m = start() }
		}
		down()

		if out := s.must("", "version"); strings.TrimSpace(out) == "" {
			t.Error("there is no version")
		}
		if out := s.must("", "user", "list", withAuth); !regexp.MustCompile(`(?m)^alice +Disabled +\S.*admin\(\*\)`).MatchString(out) {
			t.Errorf("%s, the users are\n%s", when, out)
		}
		s.refuses("there is no one-time password: alice has used it, .*: meshi user reset-password alice --reason WHY", "user", "initial-password", withAuth)
		s.must("", "user", "enable", "alice", withAuth)
		s.refuses("With --yes, the password of alice stops working", "user", "reset-password", "alice", "--reason=ticket 123", withAuth)
		password := strings.TrimSpace(s.must("", "user", "reset-password", "alice", "--yes", "--reason=ticket 123", withAuth))
		s.secrets["the one-time password "+when] = password
		if out := s.must(clientSecret+"\n", "secret", "set", "meshi-idp-corp", "client-secret-"+fmt.Sprint(running)); !strings.Contains(out, "meshi/meshi-idp-corp") {
			t.Errorf("%s, setting a secret says %s", when, out)
		}
		s.refuses(regexp.QuoteMeta(hostKey), "host", "forget-key", host.String())
		if out := s.must("", "host", "forget-key", host.String(), "--yes"); !strings.Contains(out, hostKey) {
			t.Errorf("%s, forgetting a key says %s", when, out)
		}

		old := token("admin")
		if got := s.must("", "token", "show", "admin"); got != old+"\n" {
			t.Errorf("%s, the token shown is not the one there is", when)
		}
		s.must("", "token", "rotate", "admin", "--yes")
		s.secrets["the admin token"] = token("admin")
		// Only a running meshi knows for sure where its tokens are.
		if code, _, errs := s.command("", "token", "rotate", "viewer", "--yes"); code != 0 || strings.Contains(errs, "uses without --tokens-dir") == running {
			t.Errorf("%s, a new viewer token: %d %s", when, code, errs)
		}
		token("viewer")

		if out := s.must("", "database", "check"); !strings.Contains(out, "1 account, ") || !strings.HasSuffix(out, "It is in order.\n") {
			t.Errorf("%s, the check says\n%s", when, out)
		}
		keyed := regexp.MustCompile(`new key (\w{8}), in the file`).FindStringSubmatch(s.must("", "database", "rotate-key", "--yes"))
		if keyed == nil || !strings.Contains(s.must("", "database", "check"), "Key:       "+keyed[1]+" encrypts ") {
			t.Errorf("%s, the new key is %v", when, keyed)
		}
		if b, err := os.ReadFile(s.file("meshi.db.key")); err != nil {
			t.Error(err)
		} else {
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			s.secrets["the key "+when] = lines[len(lines)-1]
			if n := len(regexp.MustCompile(`(?m)^[A-Za-z0-9+/]{43}=`).FindAll(b, -1)); n != 1 {
				t.Errorf("%s, there are %d keys in the file", when, n)
			}
		}
		backup := s.file(fmt.Sprintf("backup-%v.db", running))
		s.must("", "database", "backup", backup)
		s.refuses("there is a file .* already", "database", "backup", backup)
		if running {
			s.refuses("^meshi database restore: meshi runs on the database .*: stop it first", "database", "restore", backup, "--yes")
		} else {
			s.refuses(`With --yes, the backup .*1 account, .* takes the place of the database`, "database", "restore", backup)
			if out := s.must("", "database", "restore", backup, "--yes"); !strings.Contains(out, "is kept as "+s.file("meshi.db.before-")) {
				t.Errorf("the restore says %s", out)
			}
		}

		up()
		// alice's session and the old token are over, and the new ones work,
		// also for what the running meshi has in its memory.
		if code := session(alice); code != http.StatusUnauthorized {
			t.Errorf("%s, alice's session after the reset: %d", when, code)
		}
		alice = signIn(password)
		waitFor(t, "the end of the old token", func() error {
			req, err := http.NewRequest(http.MethodGet, "http://"+s.api+"/api/v1/info", nil)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+old)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				return fmt.Errorf("%d", resp.StatusCode)
			}
			return nil
		})
		s.act(fakehetzner.CloudWebFSN, "reboot") // which needs a token that works, and the ISP's
		s.waitOperation(fakehetzner.CloudWebFSN, "reboot", "Succeeded")
		if !running {
			m.stop()
		}
		s.refuses(`With --yes, every session ends \([1-9]\d* now\)`, "keyring", "rotate")
		s.must("", "keyring", "rotate", "--yes")
		if !running {
			m = start()
		}
		if code := session(alice); code != http.StatusUnauthorized {
			t.Errorf("%s, alice's session after new session keys: %d", when, code)
		}
		alice = s.browser()
		s.signIn(alice, own, "done")
		if code := session(alice); code != http.StatusOK {
			t.Errorf("%s, alice's new session: %d", when, code)
		}
		s.checkPrivate(when)
		s.checkNoLeak(when)
	}
	m.stop()
	if _, err := os.Lstat(s.file("meshi.db.sock")); !os.IsNotExist(err) {
		t.Errorf("a stopped meshi has left its socket (%v)", err)
	}
	s.store(func(c client.Client) error {
		var secret corev1.Secret
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: "meshi-idp-corp"}, &secret); err != nil {
			return err
		}
		for _, key := range []string{"client-secret-true", "client-secret-false"} {
			if string(secret.Data[key]) != clientSecret {
				t.Errorf("the key %s has %d bytes", key, len(secret.Data[key]))
			}
		}
		return nil
	})
	var audit strings.Builder
	for _, l := range s.logs {
		audit.WriteString(l.String())
	}
	for _, event := range []string{"user.enabled", "auth.password.reset", "secret.set", "host.key.forgotten", "auth.token.rotated", "database.key.rotated", "keyring.replaced"} {
		if n := len(regexp.MustCompile(`"event":"`+regexp.QuoteMeta(event)+`","outcome":"success","time"|"event":"`+regexp.QuoteMeta(event)+`","outcome":"success","actor":\{"name":"os:`).FindAllString(audit.String(), -1)); n < 2 {
			t.Errorf("the audit log has %s %d times, want it once with meshi running and once without", event, n)
		}
	}
}

// secretsIn puts n Secrets into the site's database, whose values are
// known.
func (s *site) secretsIn(n int) {
	s.t.Helper()
	s.store(func(c client.Client) error {
		for i := range n {
			if err := c.Create(s.t.Context(), &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: fmt.Sprintf("secret-%d", i)},
				Data:       map[string][]byte{"value": fmt.Appendf(nil, "placeholder-%d-%s", i, strings.Repeat("x", 2000))},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// checkSecretsIn checks that all of them can be read.
func (s *site) checkSecretsIn(n int) {
	s.t.Helper()
	s.store(func(c client.Client) error {
		var list corev1.SecretList
		if err := c.List(s.t.Context(), &list, client.InNamespace("default")); err != nil {
			return err
		}
		for _, secret := range list.Items {
			if want := strings.TrimPrefix(secret.Name, "secret-"); !strings.HasPrefix(string(secret.Data["value"]), "placeholder-"+want+"-x") {
				s.t.Errorf("the Secret %s has another value", secret.Name)
			}
		}
		if len(list.Items) != n {
			s.t.Errorf("there are %d Secrets, want %d", len(list.Items), n)
		}
		return nil
	})
}

// killed runs a command again and again and kills it at a random moment of
// the time that it takes, and calls check each time.
func (s *site) killed(rounds int, args []string, check func()) {
	s.t.Helper()
	s.must("", "version") // builds meshi, which does not count
	begin := time.Now()
	s.must("", args...)
	takes := time.Since(begin)
	check()
	killed := 0
	for range rounds {
		cmd := s.commandLine(args...)
		if err := cmd.Start(); err != nil {
			s.t.Fatal(err)
		}
		time.Sleep(time.Duration(rand.Int64N(int64(takes))))
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if cmd.ProcessState.ExitCode() == -1 {
			killed++
		}
		check()
		if s.t.Failed() {
			return
		}
	}
	if killed == 0 {
		s.t.Error("no command was killed before it was done")
	}
}

// TestKilledKey: whenever a rotate-key is killed, the database opens with
// its key file and every Secret in it, and the next rotate-key clears up.
func TestKilledKey(t *testing.T) {
	const n = 300
	s := newSite(t)
	s.secretsIn(n)
	s.killed(12, []string{"database", "rotate-key", "--yes"}, func() {
		s.must("", "database", "check")
		s.checkSecretsIn(n)
	})
	s.must("", "database", "rotate-key", "--yes")
	if out := s.must("", "database", "check"); strings.Count(out, "Key:  ") != 1 || !strings.Contains(out, fmt.Sprintf("encrypts %d secrets", n)) {
		t.Errorf("at the end, the check says\n%s", out)
	}
	if left, err := filepath.Glob(s.file("meshi.db.key?*")); err != nil || len(left) != 0 {
		t.Errorf("there is %v left (%v)", left, err)
	}

	// The same in a meshi that runs.
	for range 4 {
		m := s.start(nil)
		cmd := s.commandLine("database", "rotate-key", "--yes")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(rand.Int64N(int64(400 * time.Millisecond))))
		if err := m.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		m.wait()
		_ = cmd.Wait()
		// The socket of the dead meshi is no obstacle.
		s.must("", "database", "check")
		s.checkSecretsIn(n)
	}
}

// TestKilledRestore: whenever a restore is killed, there is a database that
// opens: the one of before, or the backup.
func TestKilledRestore(t *testing.T) {
	const before, after = 300, 301
	s := newSite(t)
	s.secretsIn(before)
	backup := s.file("backup.db")
	s.must("", "database", "backup", backup)
	count := func() int {
		out := s.must("", "database", "check")
		m := regexp.MustCompile(`Contents:  (\d+) secrets`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("the check says\n%s", out)
		}
		var n int
		_, _ = fmt.Sscan(m[1], &n)
		return n
	}
	one := func() {
		s.store(func(c client.Client) error {
			return c.Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "secret-300"}, Data: map[string][]byte{"value": []byte("placeholder-300-x")}})
		})
	}
	one()
	s.killed(12, []string{"database", "restore", backup, "--yes"}, func() {
		switch n := count(); n {
		case before:
			s.checkSecretsIn(before)
			one() // for the next one
		case after:
			s.checkSecretsIn(after)
		default:
			t.Errorf("there are %d Secrets", n)
		}
		// Each is kept under a name of its own, of one second.
		time.Sleep(1100 * time.Millisecond)
	})
	s.must("", "database", "restore", backup, "--yes")
	s.checkSecretsIn(before)
	kept, err := filepath.Glob(s.file("meshi.db.before-*"))
	if err != nil || len(kept) == 0 {
		t.Errorf("the kept databases are %v (%v)", kept, err)
	}
	if left, err := filepath.Glob(s.file("meshi.db.restoring*")); err != nil || len(left) != 0 {
		t.Errorf("there is %v left (%v)", left, err)
	}
}

// TestCommandBesideStart: a command that comes while meshi starts waits for
// it, and one that needs a stopped meshi is refused.
func TestCommandBesideStart(t *testing.T) {
	s := newSite(t)
	m := start(t, []string{"HOME=" + s.home}, s.args()...)
	waitFor(t, "the database", func() error {
		if !strings.Contains(m.log.String(), "made a new, empty database") {
			return errors.New("it is not there yet")
		}
		return nil
	})
	if out := s.must("", "user", "initial-password"); len(strings.TrimSpace(out)) != 20 {
		t.Errorf("the one-time password has %d characters", len(strings.TrimSpace(out)))
	}
	m.stop()
	// Once the database is there, the command may have it open first. meshi
	// waits for it then.
	for range 5 {
		m := start(t, []string{"HOME=" + s.home}, s.args()...)
		s.must("", "user", "list")
		waitFor(t, "a later start", func() error {
			text := m.log.String()
			if strings.HasPrefix(text, "meshi: ") {
				t.Fatalf("meshi has ended: %s", text)
			}
			if !strings.Contains(text, "meshi is ready: ") {
				return errors.New("meshi is not ready")
			}
			return nil
		})
		m.stop()
	}
	// With flags in place of the variable, and the ones of the server
	// first: that is refused.
	cmd := s.commandLine("--database=sqlite:"+s.file("meshi.db"), "token", "show", "admin")
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "The flags go after the command") {
		t.Errorf("%v: %s", err, out)
	}
}
