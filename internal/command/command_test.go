// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/command"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/sqlstore"
	"github.com/ofzhur/meshi/internal/testport"
)

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// take returns what was written since the last time.
func (b *buffer) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.b.Reset()
	return b.b.String()
}

// site is a meshi with a database that its tests look at with commands.
type site struct {
	t   *testing.T
	dir string
	// signIn is --sign-in of the meshi that has made the database. Where people
	// have accounts, two-factor, there is no auth.yaml.
	signIn string
	// audit is the audit log of a running meshi: nil while it is stopped.
	audit *buffer
	// server are the flags of a database on a server (newServerSite), which there
	// is instead of the file.
	server []string
	// terminal has the commands ask, and typed, if it is not nil, is where they
	// read the answers.
	terminal bool
	typed    io.Reader
	// said is everything that the commands said on the standard error, and
	// what was in the audit log. printed is their output.
	said, printed strings.Builder
}

const authYAML = `apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: https://meshi.example.com
local:
  enabled: true
  mfa: {required: false}
roleBindings:
  - {name: ops, role: admin, namespaces: ["*"], subjects: [{kind: User, name: alice}]}
`

func newSite(t *testing.T) *site { return newSiteWith(t, manager.SignInToken) }

func newSiteWith(t *testing.T, signIn string) *site {
	t.Helper()
	// A short name: there has to be room for that of a socket.
	dir, err := os.MkdirTemp("", "m")
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := &site{t: t, dir: dir, signIn: signIn}
	if err := os.WriteFile(s.file("auth.yaml"), []byte(authYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	s.store(func(client.Client) {}) // makes the files
	return s
}

func (s *site) file(name string) string { return filepath.Join(s.dir, name) }

func (s *site) database() string { return "sqlite:" + s.file("meshi.db") }

// store opens the database as a meshi that starts does.
func (s *site) store(do func(c client.Client)) {
	s.t.Helper()
	opts := manager.DefaultOptions()
	opts.Logger, opts.SignIn = logr.Discard(), s.signIn
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	opts.BindCommandFlags(fs)
	if err := errors.Join(fs.Parse(s.server), opts.CompleteFlags(fs, s.getenv)); err != nil {
		s.t.Fatal(err)
	}
	opts.APIBindAddress = testport.Addr(s.t)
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
	do(c)
}

// getenv names the database in the environment, unless a flag does.
func (s *site) getenv(string) string {
	if s.server != nil {
		return ""
	}
	return s.database()
}

// main is meshi with a command, whose standard error gets the audit log
// of a stopped meshi.
func (s *site) main(in io.Reader, out, errs io.Writer, env string) *command.Main {
	opts := manager.DefaultOptions()
	opts.AuditLog, opts.Logger = errs, logr.Discard()
	return &command.Main{In: in, Out: out, Err: errs, Flags: func(fs *flag.FlagSet) func() (*command.Site, error) {
		opts.BindCommandFlags(fs)
		return func() (*command.Site, error) {
			if err := opts.CompleteFlags(fs, func(string) string { return env }); err != nil {
				return nil, err
			}
			return manager.CommandSite(opts)
		}
	}}
}

// run runs a command, and returns its exit code, its output, and what it
// said beside that, with the audit log.
func (s *site) run(in string, args ...string) (code int, out, errs string) {
	s.t.Helper()
	var o, e bytes.Buffer
	if s.signIn == manager.SignInToken {
		args = append(args, "--auth-config="+s.file("auth.yaml"))
	}
	m := s.main(strings.NewReader(in), &o, &e, s.getenv(""))
	if s.terminal {
		m.AtTerminal()
	}
	if s.typed != nil {
		m.In = s.typed
	}
	code = m.Run(s.t.Context(), append(args, s.server...))
	errs = e.String()
	if s.audit != nil {
		errs += s.audit.take()
	}
	s.said.WriteString(errs)
	s.printed.WriteString(o.String())
	return code, o.String(), errs
}

// want runs a command that must end with code, and whose output and whose
// other words must match: each of the latter's expressions, which have
// " && " between them.
func (s *site) want(code int, out, errs, in string, args ...string) string {
	s.t.Helper()
	gotCode, gotOut, gotErrs := s.run(in, args...)
	ok := gotCode == code && regexp.MustCompile("(?s)^(?:"+out+")$").MatchString(gotOut)
	for _, e := range strings.Split(errs, " && ") {
		ok = ok && regexp.MustCompile("(?s)"+e).MatchString(gotErrs)
	}
	if !ok {
		s.t.Errorf("meshi %s: the code %d\n%s\n%s\nwant %d\n%s\n%s", strings.Join(args, " "), gotCode, gotOut, gotErrs, code, out, errs)
	}
	return gotOut
}

// start has the commands carried out by another part of this process, as
// by a running meshi.
func (s *site) start() (stop func()) {
	s.t.Helper()
	s.audit = &buffer{}
	opts := manager.DefaultOptions()
	opts.AuditLog, opts.Logger = s.audit, logr.Discard()
	if s.signIn == manager.SignInToken {
		opts.AuthConfig = s.file("auth.yaml")
	}
	if err := opts.CompleteFlags(flag.NewFlagSet("", flag.ContinueOnError), func(string) string { return s.database() }); err != nil {
		s.t.Fatal(err)
	}
	where, err := manager.CommandSite(opts)
	if err != nil {
		s.t.Fatal(err)
	}
	file, err := sqlstore.OpenFile(s.file("meshi.db"), false)
	if err != nil {
		s.t.Fatal(err)
	}
	where.Files.DefaultTokensDir = false // a running meshi knows where they are
	env, closeStore, err := where.Open(s.t.Context(), file, where.Files)
	if err != nil {
		s.t.Fatal(err)
	}
	env.NoAuthConfig = false // and whether it has an auth.yaml
	ctx, cancel := context.WithCancel(s.t.Context())
	done := make(chan error, 1)
	go func() { done <- (&command.Server{Env: env, Version: "v1", Log: logr.Discard()}).Start(ctx) }()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(s.file("meshi.db.sock")); err == nil {
			break
		}
		if time.Now().After(end) {
			s.t.Fatal("there is no socket")
		}
	}
	return func() {
		cancel()
		if err := errors.Join(<-done, closeStore()); err != nil {
			s.t.Error(err)
		}
		s.audit = nil
	}
}

// each runs a test with meshi stopped, and with meshi running.
func each(t *testing.T, test func(t *testing.T, s *site)) {
	t.Run("stopped", func(t *testing.T) { test(t, newSite(t)) })
	t.Run("running", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("there is no socket")
		}
		s := newSite(t)
		test(t, s)
	})
}

// as starts meshi when the test is the one with a running meshi.
func (s *site) as(t *testing.T) (stop func()) {
	if strings.HasSuffix(t.Name(), "/running") {
		return s.start()
	}
	return func() {}
}

// byWhom is the operating system's user in the audit log.
const byWhom = `"actor":\{"name":"os:[^"]+","kind":"OSUser"\}`

func TestToken(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		defer s.as(t)()
		token := func(role string) string {
			b, err := os.ReadFile(s.file("tokens/" + role))
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(string(b))
		}
		old := token("admin")
		s.want(0, old+"\n", `^$`, "", "token", "show", "admin")
		s.want(1, "", `^meshi token rotate: nothing has changed\. With --yes, the admin token until now stops working[^\n]*\n$`, "", "token", "rotate", "admin")
		if token("admin") != old {
			t.Error("the token has changed without --yes")
		}
		s.want(0, `The role admin has a new token, in the file \S+/tokens/admin\.\nThe one until now ends within 5 seconds.*meshi token show admin\n`,
			`"event":"auth.token.rotated","outcome":"success",`+byWhom+`.*"target":\{"kind":"Token","name":"admin"\},"reason":"meshi token rotate"`,
			"", "token", "rotate", "admin", "--yes")
		if now := token("admin"); now == old || len(now) != 64 {
			t.Error("there is no new token")
		}
		s.want(0, token("admin")+"\n", `^$`, "", "token", "show", "admin")

		// A role that is off, and one whose token is known by its hash only.
		if err := os.Remove(s.file("tokens/viewer")); err != nil {
			t.Fatal(err)
		}
		if s.audit != nil {
			s.want(1, "", `^meshi token show: the role viewer has no token: there is no file \S+/tokens/viewer\. 'meshi token rotate viewer' makes one\n$`, "", "token", "show", "viewer")
			s.want(0, `.*The role had none, and was off\. It is on within 5 seconds\..*`, `^\{.*auth.token.rotated`, "", "token", "rotate", "viewer")
		} else {
			// A stopped meshi may have its tokens elsewhere, and nobody has
			// said so: the one that should go might go on working.
			s.want(1, "", `there is no file \S+/tokens/viewer\. meshi makes none where people sign in with accounts of their own.*'meshi user initial-password'.*'meshi token rotate viewer' makes a token\. If meshi is started with --tokens-dir, name that directory here too\n$`, "", "token", "show", "viewer")
			s.want(1, "", `nothing has changed\. With --yes, a new viewer token goes into the directory \S+/tokens, where the role has none\. If meshi is started with --tokens-dir, its tokens are elsewhere and go on working`,
				"", "token", "rotate", "viewer")
			if _, err := os.Stat(s.file("tokens/viewer")); err == nil {
				t.Error("there is a token without --yes")
			}
			s.want(0, `The role viewer has a new token, in the file \S+/tokens/viewer\.\nTo see it: meshi token show viewer\n`,
				`auth.token.rotated && the directory that it uses without --tokens-dir\. If it is started with that flag, its tokens are elsewhere, and the old one goes on working\.`,
				"", "token", "rotate", "viewer", "--yes")
			s.want(0, `The role viewer has a new token, in the file (\S+)/tokens/viewer\.\nThe one until now ends .*`, `^\{[^\n]*auth.token.rotated[^\n]*\n$`,
				"", "token", "rotate", "viewer", "--yes", "--tokens-dir="+s.file("tokens"))
		}
		s.want(0, token("viewer")+"\n", `^$`, "", "token", "show", "viewer")
		if err := os.WriteFile(s.file("tokens/viewer"), []byte("sha256:"+strings.Repeat("0", 64)), 0o600); err != nil {
			t.Fatal(err)
		}
		s.want(1, "", `holds only the SHA-256`, "", "token", "show", "viewer")
		for _, secret := range []string{old, token("admin")} {
			if strings.Contains(s.said.String(), secret) {
				t.Error("a token is beside the output or in the audit log")
			}
		}
	})
}

// TestAccounts: where the database notes that people sign in with accounts of
// their own, the commands go by the settings that meshi has built in, and say
// where there is no token why that is so and both ways on.
func TestAccounts(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		s.signIn = manager.SignInTwoFactor
		for _, name := range []string{"meshi.db", "meshi.db.key", "tokens"} {
			if err := os.RemoveAll(s.file(name)); err != nil {
				t.Fatal(err)
			}
		}
		s.store(func(c client.Client) { user(t, c, "alice", func(*authv1alpha1.MeshiUser) {}) })
		if _, err := os.Lstat(s.file("tokens")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the first start has made tokens (%v)", err)
		}
		stop := s.as(t)
		const ways = `For a person, 'meshi user initial-password' prints the first administrator's one-time password\. For a script, 'meshi token rotate admin' makes a token`
		why, list, reset, backup := `People sign in with accounts of their own here, so meshi has made none\. `+ways+`\n$`, `^$`, `one-time password of alice`, ``
		if s.audit == nil {
			why = `meshi makes none where people sign in with accounts of their own, as they do with a new database\. ` + ways + `\. If meshi is started with --tokens-dir, name that directory here too\n$`
			// It may have an auth.yaml since.
			const file = `If meshi is started with --auth-config, name the file here too: `
			list, reset = `^`+file+`the roles that it gives are missing here\.\n$`, reset+`.*`+file+`its rules for passwords may be others\.`
			backup = `The shared tokens, where there are any, are not in it: .*`
		}
		s.want(1, "", `^meshi token show: the role admin has no token: there is no file \S+/tokens/admin\. `+why, "", "token", "show", "admin")
		s.want(0, `.*alice +NoCredentials +none +a password +never\n`, list, "", "user", "list")
		s.want(0, `\S{20,}\n`, reset, "", "user", "reset-password", "alice", "--yes", "--reason=ticket 123")
		// The note is no thing that somebody has put into the database.
		s.want(0, `.*\nContents:  1 user, 1 secret\n.*It is in order\.\n`, `^$`, "", "database", "check")
		out := s.want(0, `Wrote the backup .*`, `^$`, "", "database", "backup", s.file("before.db"))
		if !regexp.MustCompile(`(?s)`+backup).MatchString(out) || s.audit != nil && strings.Contains(out, "token") {
			t.Errorf("the backup without a token says\n%s", out)
		}

		const open = `Whoever has it can do what the role admin can, over the API and on the sign-in page, without a password and a second factor\. To end it, empty the file\.`
		rotate := []string{"token", "rotate", "admin", "--yes"}
		if s.audit != nil {
			s.want(0, `The role admin has a new token, in the file \S+/tokens/admin\.\nThe role had none, and was off\. .*`, `auth.token.rotated && `+open, "", rotate...)
		} else {
			s.want(0, `The role admin has a new token, in the file \S+/tokens/admin\.\n.*`, `auth.token.rotated`, "", rotate...)
		}
		token := strings.TrimSpace(s.want(0, `[0-9a-f]{64}\n`, `^$`, "", "token", "show", "admin"))
		if strings.Contains(s.said.String(), token) {
			t.Error("the token is beside the output or in the audit log")
		}
		if _, err := os.Lstat(s.file("tokens/viewer")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("there is a token that nobody has asked for (%v)", err)
		}
		s.want(0, `Wrote the backup .*\nThe shared tokens.* are not in it: .*/tokens.*`, `^$`, "", "database", "backup", s.file("after.db"))
		stop()
	})
}

// user makes a local user as kubectl does: without a password.
func user(t *testing.T, c client.Client, name string, change func(*authv1alpha1.MeshiUser)) {
	t.Helper()
	u := &authv1alpha1.MeshiUser{ObjectMeta: metav1.ObjectMeta{Namespace: "meshi", Name: name}, Spec: authv1alpha1.MeshiUserSpec{Type: authv1alpha1.UserLocal}}
	status := u.Status
	change(u)
	want := u.Status
	u.Status = status
	if err := c.Create(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	u.Status = want
	if err := c.Status().Update(t.Context(), u); err != nil {
		t.Fatal(err)
	}
}

func TestUser(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		long := metav1.NewTime(time.Now().Add(-365 * 24 * time.Hour))
		s.store(func(c client.Client) {
			user(t, c, "alice", func(*authv1alpha1.MeshiUser) {})
			user(t, c, "bob", func(u *authv1alpha1.MeshiUser) {
				u.Spec.Disabled = true
				u.Status.LastSignIn = &authv1alpha1.SignInRecord{Time: long, Method: "local"}
				u.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true}
			})
			user(t, c, "dave", func(u *authv1alpha1.MeshiUser) { u.Spec.Disabled, u.Status.State = true, authv1alpha1.UserInactive })
			user(t, c, "erin", func(u *authv1alpha1.MeshiUser) {
				u.Status.LastSignIn, u.Status.State = &authv1alpha1.SignInRecord{Time: long, Method: "local"}, authv1alpha1.UserInactive
			})
			user(t, c, "corp-4711", func(u *authv1alpha1.MeshiUser) {
				u.Spec.Type = authv1alpha1.UserExternal
				u.Spec.External = &authv1alpha1.ExternalIdentity{Provider: "corp", Subject: "4711"}
			})
		})
		defer s.as(t)()
		s.want(0, `NAME +STATE +ROLES +SIGNS IN WITH +LAST SIGN-IN\n`+
			`alice +NoCredentials +admin\(\*\) +a password +never\n`+
			`bob +Disabled +none +a password +20[^\n]+\n`+
			`corp-4711 +Active +none +corp +never\n`+
			`dave +Disabled +none +a password +never\n`+
			`erin +(\S+) +none +a password +20[^\n]+\n`, `^$`, "", "user", "list")
		s.want(1, "", `^meshi user initial-password: there is no one-time password: [^\n]*meshi user reset-password NAME --reason WHY\n$`, "", "user", "initial-password")

		s.want(1, "", `^meshi user reset-password: nothing has changed\. With --yes, the password of alice stops working, and every session of alice ends\n$`, "", "user", "reset-password", "alice", "--reason=lost phone")
		s.want(2, "", `^meshi user reset-password: say why with --reason, for the audit log, such as --reason "lost phone, ticket 123"\n$`, "", "user", "reset-password", "alice", "--yes")
		s.want(2, "", `say why with --reason`, "", "user", "reset-password", "alice", "--yes", "--reason= ")
		password := s.want(0, `\S{20,}\n`, `^.*"event":"auth.password.reset","outcome":"success",`+byWhom+`.*"reason":"lost phone, ticket 123".*`,
			"", "user", "reset-password", "--reason", "lost phone, ticket 123", "alice", "--yes")
		if strings.Contains(s.said.String(), strings.TrimSpace(password)) {
			t.Error("the password is beside the output or in the audit log")
		}
		s.want(0, `.*alice +PendingPasswordChange +.*`, `^$`, "", "user", "list")
		s.want(0, `\S{20,}\n`, `one-time password of bob, valid until .*The second factor stays.*bob is disabled.*meshi user enable bob && "reason":"ticket 124"`, "", "user", "reset-password", "bob", "--yes", "--reason=ticket 124")
		s.want(0, `\S{20,}\n`, `The second factor and the recovery codes are gone\. && auth.mfa.reset`, "", "user", "reset-password", "bob", "--yes", "--reset-mfa", "--reason=ticket 124")
		if out := s.want(0, `\S{20,}\n`, `erin was inactive after a long time without a sign-in, and can sign in again\. && "event":"user.reactivated","outcome":"success",`+byWhom,
			"", "user", "reset-password", "erin", "--yes", "--reason=ticket 124"); strings.Contains(out, "inactive") {
			t.Error("the output has more than the password")
		}
		s.want(1, "", `^meshi user reset-password: no user carol\n$`, "", "user", "reset-password", "carol", "--yes", "--reason=ticket 124")
		s.want(1, "", `^meshi user reset-password: corp-4711 is a provider user`, "", "user", "reset-password", "corp-4711", "--yes", "--reason=ticket 124")
		s.want(1, "", `^meshi user reset-password: a reason of 3 to 500 characters is required\n$`, "", "user", "reset-password", "alice", "--yes", "--reason=x")

		s.want(0, `bob was disabled and can sign in again\.\n`, `"event":"user.enabled","outcome":"success",`+byWhom, "", "user", "enable", "bob")
		s.want(0, `dave was disabled and inactive and can sign in again\.\n`, `"event":"user.enabled" && "event":"user.reactivated","outcome":"success",`+byWhom+` && dave has no password yet: meshi user reset-password dave --reason WHY\n && "reason":"meshi user enable"`, "", "user", "enable", "dave")
		s.want(0, `bob is neither disabled nor inactive: nothing has changed\.\n`, `^$`, "", "user", "enable", "bob")
		s.want(1, "", `^meshi user enable: no user carol\n$`, "", "user", "enable", "carol")
	})
}

// TestInitialPasswordIsOver: the command says why the first administrator's
// one-time password works no more, and names the one that makes another.
func TestInitialPasswordIsOver(t *testing.T) {
	for _, c := range []struct {
		name, why string
		password  authv1alpha1.PasswordStatus
	}{
		{"used", `admin has used it, and has a password of their own`, authv1alpha1.PasswordStatus{}},
		{"ran out", `that of admin ran out at 20\S+Z, unused`, authv1alpha1.PasswordStatus{MustChange: true, ExpiresAt: &metav1.Time{Time: time.Now().Add(-time.Minute)}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			each(t, func(t *testing.T, s *site) {
				s.store(func(cl client.Client) {
					user(t, cl, "admin", func(u *authv1alpha1.MeshiUser) {
						c.password.ChangedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
						u.Status.CreatedBy, u.Status.Password = "meshi", &c.password
					})
				})
				defer s.as(t)()
				s.want(1, "", `^meshi user initial-password: there is no one-time password: `+c.why+`\. This makes a new one: meshi user reset-password admin --reason WHY\n$`,
					"", "user", "initial-password")
				s.want(0, `\S{20,}\n`, `one-time password of admin`, "", "user", "reset-password", "admin", "--yes", "--reason=ticket 125")
			})
		})
	}
}

// TestInitialPasswordOfLostAccess: the auth.yaml that gave the first
// administrator of an older meshi the role is gone. A new password alone does
// not help then, and the command says what does, where it knows that there is
// no such file.
func TestInitialPasswordOfLostAccess(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		s.signIn = manager.SignInTwoFactor
		s.store(func(c client.Client) {
			user(t, c, "alice", func(u *authv1alpha1.MeshiUser) {
				u.Status.CreatedBy, u.Status.Password = "meshi", &authv1alpha1.PasswordStatus{ChangedAt: &metav1.Time{Time: time.Now().Add(-time.Hour)}}
			})
		})
		defer s.as(t)()
		lost := ""
		if s.audit != nil {
			lost = `No user here can manage access\. [^\n]*start this version once with it \(--auth-config, and no --sign-in\)[^\n]*\n`
		}
		s.want(1, "", `^`+lost+`meshi user initial-password: there is no one-time password: alice has used it, and has a password of their own\. This makes a new one: meshi user reset-password alice --reason WHY\n$`,
			"", "user", "initial-password")
	})
}

func TestSecretSet(t *testing.T) {
	const value = "planted-client-secret-4711"
	each(t, func(t *testing.T, s *site) {
		s.store(func(c client.Client) {
			for _, o := range []*corev1.Secret{
				{ObjectMeta: metav1.ObjectMeta{Namespace: "meshi", Name: "cloud-main", Labels: map[string]string{v1alpha1.LabelAccount: "cloud-main"}}},
				{ObjectMeta: metav1.ObjectMeta{Namespace: "meshi", Name: "kept", Labels: map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}}},
			} {
				if err := c.Create(t.Context(), o); err != nil {
					t.Fatal(err)
				}
			}
		})
		stop := s.as(t)
		set := func(code int, out, errs, in string, args ...string) {
			t.Helper()
			s.want(code, out, errs, in, append([]string{"secret", "set"}, args...)...)
		}
		set(0, `Wrote the key client-secret of the Secret meshi/meshi-idp-corp \(made a new Secret\)\.\n.*clientSecretRef: \{name: meshi-idp-corp, key: client-secret\}.*`,
			`"event":"secret.set","outcome":"success",`+byWhom+`.*"target":\{"kind":"Secret","namespace":"meshi","name":"meshi-idp-corp"\}.*"key":"client-secret"`,
			value+"\n", "meshi-idp-corp", "client-secret")
		set(0, `.*has this value already: nothing has changed\.\n`, `^$`, value, "meshi-idp-corp", "client-secret")
		set(1, "", `nothing has changed\. With --yes, the value that the key client-secret .* has now is lost`, "another\n\n", "meshi-idp-corp", "client-secret")
		set(0, `.*\(replaced a value\).*`, `secret.set`, "another\n\n", "meshi-idp-corp", "client-secret", "--yes")
		set(0, `.*\(added a key\).*`, `secret.set`, value+"\r\n", "meshi-idp-corp", "other")
		set(1, "", `the standard input is empty`, "\n", "meshi-idp-corp", "client-secret")
		set(1, "", `a Secret holds 1048576 at most`, strings.Repeat("x", 1<<20+1), "meshi-idp-corp", "client-secret")
		set(0, `.*made a new Secret.*`, `secret.set`, strings.Repeat("x", 1<<20)+"\n", "large", "value")
		set(1, "", `belongs to an account or to meshi itself`, value, "cloud-main", "token", "--yes")
		set(1, "", `belongs to an account or to meshi itself`, value, "kept", "password", "--yes")
		set(2, "", `meshi writes the Secret meshi-auth-keyring itself`, value, "meshi-auth-keyring", "password")
		set(2, "", `is not the name of a Secret`, value, "Meshi_IDP", "client-secret")
		set(2, "", `is not a key of a Secret`, value, "meshi-idp-corp", "client/secret")
		stop()
		s.store(func(c client.Client) {
			var got corev1.Secret
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: "meshi-idp-corp"}, &got); err != nil {
				t.Fatal(err)
			}
			if string(got.Data["client-secret"]) != "another\n" || string(got.Data["other"]) != value || len(got.Data) != 2 {
				t.Errorf("the Secret has %q", got.Data)
			}
		})
		if strings.Contains(s.said.String(), value) {
			t.Error("the value is beside the output or in the audit log")
		}
	})
}

func TestHostForgetKey(t *testing.T) {
	const key = "SHA256:4fQ0000000000000000000000000000000000000000"
	each(t, func(t *testing.T, s *site) {
		at := client.ObjectKey{Namespace: "default", Name: "robot-main-2345678"}
		change := func(do func(h *v1alpha1.MeshiHost)) {
			t.Helper()
			s.store(func(c client.Client) {
				var h v1alpha1.MeshiHost
				if err := c.Get(t.Context(), at, &h); err != nil {
					t.Fatal(err)
				}
				do(&h)
				if err := c.Status().Update(t.Context(), &h); err != nil {
					t.Fatal(err)
				}
			})
		}
		s.store(func(c client.Client) {
			h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: at.Namespace, Name: at.Name}}
			h.Spec.AccountRef.Name, h.Spec.ServerID = "robot-main", "2345678"
			if err := c.Create(t.Context(), h); err != nil {
				t.Fatal(err)
			}
		})
		forget := func(code int, out, errs string, args ...string) {
			t.Helper()
			stop := s.as(t)
			defer stop()
			s.want(code, out, errs, "", append([]string{"host", "forget-key"}, args...)...)
		}
		forget(0, `meshi has no SSH host key recorded for default/robot-main-2345678: nothing has changed.*`, `^$`, at.String())
		now := metav1.NewTime(time.Now().Truncate(time.Second))
		change(func(h *v1alpha1.MeshiHost) {
			h.Status.Inspection = &v1alpha1.InspectionStatus{HostKey: key, LastInspected: &now, LastError: "the SSH host key differs"}
			h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "1", Action: v1alpha1.ActionInspect, State: v1alpha1.OperationRunning}
		})
		forget(1, "", `an operation is requested or running on the host default/robot-main-2345678`, at.String(), "--yes")
		change(func(h *v1alpha1.MeshiHost) { h.Status.LastOperation.State = v1alpha1.OperationFailed })
		forget(1, "", `nothing has changed\. With --yes, meshi forgets the SSH host key `+regexp.QuoteMeta(key)+` of default/robot-main-2345678`, at.String())
		forget(0, `meshi has forgotten the SSH host key `+regexp.QuoteMeta(key)+` of default/robot-main-2345678\.\n.*`,
			`"event":"host.key.forgotten","outcome":"success",`+byWhom+`.*"hostKey":"`+regexp.QuoteMeta(key)+`"`, at.String(), "--yes")
		s.store(func(c client.Client) {
			var h v1alpha1.MeshiHost
			if err := c.Get(t.Context(), at, &h); err != nil {
				t.Fatal(err)
			}
			if i := h.Status.Inspection; i == nil || i.HostKey != "" || i.LastError == "" || !i.LastInspected.Equal(&now) {
				t.Errorf("the host's inspection is %+v", i)
			}
		})

		// a host with a login of its own: that one's key goes as well, but
		// not while the login names a key
		const seen, confirmed = "SHA256:5fQ0000000000000000000000000000000000000000", "SHA256:6fQ0000000000000000000000000000000000000000"
		spec := func(login *v1alpha1.HostLogin) {
			t.Helper()
			s.store(func(c client.Client) {
				var h v1alpha1.MeshiHost
				if err := c.Get(t.Context(), at, &h); err != nil {
					t.Fatal(err)
				}
				h.Spec.Login = login
				if err := c.Update(t.Context(), &h); err != nil {
					t.Fatal(err)
				}
			})
		}
		inspection := func(hostKey, loginHostKey string) {
			t.Helper()
			change(func(h *v1alpha1.MeshiHost) {
				h.Status.Inspection.HostKey, h.Status.Inspection.LoginHostKey = hostKey, loginHostKey
			})
		}
		expect := func(hostKey, loginHostKey string) {
			t.Helper()
			s.store(func(c client.Client) {
				var h v1alpha1.MeshiHost
				if err := c.Get(t.Context(), at, &h); err != nil {
					t.Fatal(err)
				}
				if i := h.Status.Inspection; i == nil || i.HostKey != hostKey || i.LoginHostKey != loginHostKey || !i.LastInspected.Equal(&now) {
					t.Errorf("the host's inspection is %+v", i)
				}
			})
		}
		inspection(key, seen)
		spec(&v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, HostKey: confirmed})
		forget(1, "", `the login of default/robot-main-2345678 names its host key: set the login again with the new key, or remove it`, at.String(), "--yes")
		expect(key, seen)
		spec(&v1alpha1.HostLogin{User: "debian"})
		both := regexp.QuoteMeta(seen + " and " + key)
		forget(1, "", `With --yes, meshi forgets the SSH host keys `+both+` of default/robot-main-2345678`, at.String())
		forget(0, `meshi has forgotten the SSH host keys `+both+` of default/robot-main-2345678\.\n.*`,
			`"event":"host.key.forgotten","outcome":"success",`+byWhom+`.*"hostKey":"`+regexp.QuoteMeta(key)+`","loginHostKey":"`+regexp.QuoteMeta(seen)+`"`, at.String(), "--yes")
		expect("", "")
		inspection("", seen)
		forget(0, `meshi has forgotten the SSH host key `+regexp.QuoteMeta(seen)+` of default/robot-main-2345678\.\n.*`,
			`"event":"host.key.forgotten","outcome":"success",`+byWhom+`.*"loginHostKey":"`+regexp.QuoteMeta(seen)+`"`, at.String(), "--yes")
		expect("", "")
		forget(1, "", `^meshi host forget-key: there is no host default/nowhere\n$`, "default/nowhere")
		forget(2, "", `names no host`, "robot-main-2345678")
	})
}

func TestKeyringRotate(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		stop := s.as(t)
		s.want(0, `There are no session keys yet.*nothing has changed\.\n`, `^$`, "", "keyring", "rotate", "--yes")
		stop()
		// That a session made with the old key ends is in the tests of the
		// whole program: here the keyring is one that nobody can read.
		s.store(func(c client.Client) {
			item := secrets.ItemKeyring
			ring := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Namespace: "meshi", Name: secrets.KubernetesSecretName(item),
				Labels:      map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue},
				Annotations: map[string]string{secrets.AnnotationSystemItem: item},
			}, Data: map[string][]byte{"keyring": []byte("nonsense")}}
			if err := c.Create(t.Context(), ring); err != nil {
				t.Fatal(err)
			}
		})
		defer s.as(t)()
		s.want(1, "", `nothing has changed\. With --yes, every session ends \(0 now\)`, "", "keyring", "rotate")
		s.want(0, `The sessions have a new key, k-\w+, and none of the old ones\.\nEvery session has ended \(0\)\. Everybody has to sign in again\.\n`, `"event":"keyring.replaced","outcome":"success",`+byWhom+`.*"reason":"meshi keyring rotate"`, "", "keyring", "rotate", "--yes")
	})
}

// keyID is the id of the database's key.
func (s *site) keyID() string {
	s.t.Helper()
	found := regexp.MustCompile(`(?m)^Key: +(\w{8}) encrypts`).FindStringSubmatch(s.want(0, `.*`, `^$`, "", "database", "check"))
	if found == nil {
		s.t.Fatal("the database has no key")
	}
	return found[1]
}

func TestDatabase(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		s.store(func(c client.Client) {
			if err := c.Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cloud-main"}, Data: map[string][]byte{"token": []byte("placeholder")}}); err != nil {
				t.Fatal(err)
			}
		})
		stop := s.as(t)
		backup := s.file("backup.db")
		// Relative names are the command's, whoever carries it out.
		t.Chdir(s.dir)
		tokens := `The shared tokens are not in it: they are in \S+/tokens`
		if s.audit == nil {
			tokens = `The shared tokens, where there are any, are not in it: they are in \S+/tokens, or in the directory that meshi's flag --tokens-dir names`
		}
		s.want(0, `Wrote the backup `+backup+` \(\d+ KiB\)\.\nThe secrets in it are encrypted, and their key `+s.keyID()+` is not in it\. It is in \S+/meshi\.db\.key, and belongs to the backup.*\n`+
			tokens+`\.\nauth\.yaml is not in it: it is \S+/auth\.yaml\.\n`, `^$`,
			"", "database", "backup", "backup.db")
		s.want(1, "", `there is a file `+backup+` already`, "", "database", "backup", backup)
		s.want(1, "", s.dir+` is a directory: name a file in it`, "", "database", "backup", s.dir)
		s.want(0, `Database:  \S+/meshi\.db \([^\n]+\)\nVersion:   [^\n]+\nContents:  1 secret\nKey file:  \S+\.key\nKey:       \w{8} encrypts 1 secret\nIt is in order\.\n`, `^$`, "", "database", "check")
		s.want(1, "", `nothing has changed\. With --yes, the old key goes out of the key file`, "", "database", "rotate-key")
		s.want(0, `The database has the new key \w{8}, in the file \S+\.key\.\n1 secret has been encrypted with it again\.\nNo longer in the file, as nothing needs it: the old key \w{8}\.\n.*`,
			`"event":"database.key.rotated","outcome":"success",`+byWhom+`.*"target":\{"kind":"Database","name":"\S+/meshi\.db"\}.*"secrets":"1"`, "", "database", "rotate-key", "--yes")
		if s.audit != nil {
			s.want(1, "", `^meshi database restore: meshi runs on the database \S+: stop it first`, "", "database", "restore", backup, "--yes")
			stop()
		}
		s.want(1, "", `cannot be restored, and nothing has changed: .*which is not in the key file`, "", "database", "restore", backup, "--yes")
		s.want(0, `Wrote the backup .*`, `^$`, "", "database", "backup", "second.db")
		s.want(1, "", `nothing has changed\. With --yes, the backup \S+/second\.db \(1 secret\) takes the place of the database`, "", "database", "restore", "second.db")
		s.want(0, `The database \S+/meshi\.db is now what is in the backup \S+/second\.db\.\nThe database until now is kept as \S+/meshi\.db\.before-\w+\..*meshi keyring rotate\nOperations that waited or ran at the time of the backup can run again when meshi starts, such as a reboot that went through since\.\n`,
			`"event":"database.restored","outcome":"success",`+byWhom+`.*"from":"\S+/second\.db"`, "", "database", "restore", "second.db", "--yes")
		s.want(0, `.*It is in order\.\n`, `^$`, "", "database", "check")

		if err := os.Remove(s.file("meshi.db.key")); err != nil {
			t.Fatal(err)
		}
		s.want(1, `.*Problem:   the key file \S+ is missing.*`, `^meshi database check: the database \S+ has 1 problem\n$`, "", "database", "check")
		s.want(1, `Wrote the backup \S+/keyless\.db .*`, `the backup is written, but the key \w{8}, which encrypts secrets in it, could not be looked up: .*\.key.*name the right one with --database-key-file: without the key, nobody can read them again\n$`,
			"", "database", "backup", "keyless.db")
		if err := os.WriteFile(s.file("meshi.db.key"), []byte(strings.Repeat("A", 43)+"=\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s.want(1, `Wrote the backup .*`, `the backup is written, but the key \w{8}, which encrypts secrets in it, is not in the key file \S+\.key: without it, nobody can read them again`,
			"", "database", "backup", "other.db")
	})
}

// TestRestoreBesideLog: the newest changes of a database that somebody has
// moved away are kept, and the command says where.
func TestRestoreBesideLog(t *testing.T) {
	s := newSite(t)
	s.want(0, `Wrote the backup .*`, `^$`, "", "database", "backup", s.file("backup.db"))
	const newest = "the newest changes"
	if err := errors.Join(os.Rename(s.file("meshi.db"), s.file("moved.db")), os.WriteFile(s.file("meshi.db-wal"), []byte(newest), 0o600)); err != nil {
		t.Fatal(err)
	}
	s.want(0, `The database \S+/meshi\.db is now .*\nThere was no database, but changes that belong to one: they are kept as \S+/meshi\.db\.before-\w+-wal\..*`,
		`"event":"database.restored".*"kept":"\S+/meshi\.db\.before-\w+-wal"`, "", "database", "restore", s.file("backup.db"))
	kept, err := filepath.Glob(s.file("meshi.db.before-*"))
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept are %v (%v)", kept, err)
	}
	if b, err := os.ReadFile(kept[0]); err != nil || string(b) != newest {
		t.Errorf("%s has %q (%v)", kept[0], b, err)
	}
}

// TestRestoreWithServersThatWaited: the command says what a restore changes for the
// servers that waited in the ISP's rescue system, where the backup has any.
func TestRestoreWithServersThatWaited(t *testing.T) {
	s := newSite(t)
	s.store(func(c client.Client) {
		h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "node-1"}, Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "main"}, ServerID: "4711"}}
		if err := c.Create(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		at := metav1.Now()
		h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Since: at, ReadyAt: &at}
		if err := c.Status().Update(t.Context(), h); err != nil {
			t.Fatal(err)
		}
	})
	s.want(0, `Wrote the backup .*`, `^$`, "", "database", "backup", s.file("backup.db"))
	const said = `such as a reboot that went through since\.\n`
	s.want(0, `The database \S+/meshi\.db is now .*`+said+`Servers that waited in the rescue system at the time of the backup may be in use since: meshi moves none of them back there by itself until it has found it there again\.\n`,
		`"event":"database.restored"`, "", "database", "restore", s.file("backup.db"), "--yes")
}

// TestStoppedFlags: what a running meshi knows, a stopped one has to be
// told.
func TestStoppedFlags(t *testing.T) {
	s := newSite(t)
	s.store(func(c client.Client) { user(t, c, "alice", func(*authv1alpha1.MeshiUser) {}) })
	run := func(args ...string) (int, string, string) {
		var out, errs bytes.Buffer
		code := s.main(strings.NewReader(""), &out, &errs, "").Run(t.Context(), args)
		return code, out.String(), errs.String()
	}
	database := "--database=" + s.database()
	if code, out, errs := run("user", "list", database); code != 0 || !regexp.MustCompile(`alice +NoCredentials +none`).MatchString(out) ||
		!strings.Contains(errs, "nobody has named its auth.yaml (--auth-config)") || !strings.Contains(errs, "count as inactive after 90 days without a sign-in") {
		t.Errorf("without auth.yaml: %d\n%s\n%s", code, out, errs)
	}
	if code, out, errs := run("user", "reset-password", "alice", "--yes", "--reason=ticket 123", database); code != 1 || out != "" || !strings.Contains(errs, "name the file with --auth-config") {
		t.Errorf("without auth.yaml: %d\n%s\n%s", code, out, errs)
	}
	if code, _, errs := run("user", "list", database, "--auth-config="+s.file("nowhere.yaml")); code != 1 || !strings.Contains(errs, "nowhere.yaml") {
		t.Errorf("with an auth.yaml that is not there: %d %s", code, errs)
	}
	if code, out, errs := run("token", "show", "admin", database, "--tokens-dir="+s.file("elsewhere")); code != 1 || out != "" || !strings.Contains(errs, "elsewhere") {
		t.Errorf("with other tokens: %d\n%s\n%s", code, out, errs)
	}
	for _, args := range [][]string{{"user", "list", "--database=sqlite:" + s.file("nowhere.db")}, {"database", "check", "--database=sqlite:" + s.file("nowhere.db")}} {
		if code, _, errs := run(args...); code != 1 || !strings.Contains(errs, "there is no database "+s.file("nowhere.db")) {
			t.Errorf("%v: %d %s", args, code, errs)
		}
	}
	if left, err := filepath.Glob(s.file("nowhere*")); err != nil || len(left) != 0 {
		t.Errorf("there is %v (%v)", left, err)
	}
}

// TestFirstStart: a command that comes before the first start of meshi has
// made what it needs waits for that when the settings or the variable name
// the database, as right after docker compose up. A name that somebody has
// typed and that leads nowhere is an error at once.
func TestFirstStart(t *testing.T) {
	s := newSite(t)
	for _, gone := range [][]string{{"meshi.db", "meshi.db.key", "tokens"}, {"tokens"}} {
		for _, name := range gone {
			if err := os.RemoveAll(s.file(name)); err != nil {
				t.Fatal(err)
			}
		}
		started := make(chan struct{})
		time.AfterFunc(500*time.Millisecond, func() {
			defer close(started)
			s.store(func(client.Client) {})
		})
		s.want(0, `\S{32,}\n`, `^$`, "", "token", "show", "admin")
		<-started
	}
	var out, errs bytes.Buffer
	begin := time.Now()
	if code := s.main(strings.NewReader(""), &out, &errs, "").Run(t.Context(), []string{"token", "show", "admin", "--database=sqlite:" + s.file("nowhere.db")}); code != 1 || !strings.Contains(errs.String(), "there is no database ") {
		t.Errorf("a name that leads nowhere: %d %s", code, &errs)
	}
	if took := time.Since(begin); took > 3*time.Second {
		t.Errorf("that took %v", took)
	}
}

// TestStoppedKey: a command that is not told where the key file is makes
// none. It would seal with a key of its own, and meshi would not start any
// more with the one it has.
func TestStoppedKey(t *testing.T) {
	s := newSite(t)
	beside, key := s.file("meshi.db.key"), s.file("keys/meshi.key")
	if err := errors.Join(os.Mkdir(filepath.Dir(key), 0o700), os.Rename(beside, key)); err != nil {
		t.Fatal(err)
	}
	const value = "planted-client-secret-4711"
	refused := func() {
		t.Helper()
		for _, args := range [][]string{{"user", "list"}, {"secret", "set", "meshi-idp-corp", "other"}, {"database", "rotate-key", "--yes"}} {
			s.want(1, "", `^meshi `+args[0]+` `+args[1]+`: there is no key file `+regexp.QuoteMeta(beside)+`: name the one that meshi is started with \(--database-key-file\), or put it back from its backup\. Only when no copy of the key is left: see 'meshi help database forget-key'\n$`, value, args...)
		}
		if made, err := filepath.Glob(s.file("*.key*")); err != nil || len(made) != 0 {
			t.Errorf("beside the database is %v (%v)", made, err)
		}
	}
	refused() // the database holds no secret yet
	s.want(0, `.*made a new Secret.*`, `secret.set`, value, "secret", "set", "meshi-idp-corp", "client-secret", "--database-key-file="+key)
	refused()
	s.want(1, `Wrote the backup .*`, `could not be looked up: .*\. Put the key file back, or name the right one with --database-key-file: without the key, nobody can read them again\n$`,
		"", "database", "backup", s.file("backup.db"))

	// meshi starts with the key that it had.
	if err := os.Rename(key, beside); err != nil {
		t.Fatal(err)
	}
	s.store(func(c client.Client) {
		var got corev1.Secret
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: "meshi-idp-corp"}, &got); err != nil || string(got.Data["client-secret"]) != value {
			t.Errorf("the Secret has %d bytes (%v)", len(got.Data["client-secret"]), err)
		}
	})
}

// TestEnableInactive: when a user is inactive is in auth.yaml. Without it a
// stopped meshi would say of one whom the next sign-in refuses that he can
// sign in.
func TestEnableInactive(t *testing.T) {
	s := newSite(t)
	if err := os.WriteFile(s.file("auth.yaml"), []byte(authYAML+"users: {inactiveAfter: 720h}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.store(func(c client.Client) {
		last := metav1.NewTime(time.Now().Add(-45 * 24 * time.Hour))
		user(t, c, "bob", func(u *authv1alpha1.MeshiUser) {
			u.Spec.Disabled = true
			u.Status.LastSignIn = &authv1alpha1.SignInRecord{Time: last, Method: "local"}
		})
	})
	// Being made counts as being active, and the store dates that itself.
	db, err := sql.Open("sqlite", s.file("meshi.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `UPDATE objects SET data = json_set(data, '$.metadata.creationTimestamp', '2025-01-01T00:00:00Z') WHERE name = 'bob'`)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := s.main(strings.NewReader(""), &out, &errs, s.database()).Run(t.Context(), []string{"user", "enable", "bob"}); code != 1 || out.Len() != 0 ||
		!strings.Contains(errs.String(), "users.inactiveAfter") || !strings.Contains(errs.String(), "name the file with --auth-config") {
		t.Errorf("without auth.yaml: %d\n%s\n%s", code, &out, &errs)
	}
	s.want(0, `.*bob +Disabled +.*`, `^$`, "", "user", "list")
	s.want(0, `bob was disabled and inactive and can sign in again\.\n`, `"event":"user.enabled" && "event":"user.reactivated"`, "", "user", "enable", "bob")
	s.want(0, `bob is neither disabled nor inactive: nothing has changed\.\n`, `has no password yet`, "", "user", "enable", "bob")
}

// TestBesideLock: beside a running meshi a command that only reads the
// database makes nothing and changes nobody's rights, whatever lies in the
// place of the lock file. Such a command may be root's, and the directory
// another user's.
func TestBesideLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no socket")
	}
	s := newSite(t)
	lock, theirs := s.file("meshi.db.lock"), s.file("theirs")
	if err := os.WriteFile(theirs, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer s.start()()
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	look := func(backup string) {
		t.Helper()
		s.want(0, `.*It is in order\.\n`, `^$`, "", "database", "check")
		s.want(0, `Wrote the backup .*`, `^$`, "", "database", "backup", s.file(backup))
	}
	look("first.db")
	if _, err := os.Lstat(lock); err == nil {
		t.Error("the commands have made a lock file")
	}
	for backup, target := range map[string]string{"second.db": theirs, "third.db": s.file("nowhere")} {
		if err := os.Symlink(target, lock); err != nil {
			t.Fatal(err)
		}
		look(backup)
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := os.Stat(theirs); err != nil || st.Mode().Perm() != 0o644 {
		t.Errorf("the other file is %v (%v)", st, err)
	}
	if _, err := os.Lstat(s.file("nowhere")); err == nil {
		t.Error("the commands have made the file that the link names")
	}
}

// TestKubernetes: without a database every command says in what way
// Kubernetes does the same, and does nothing.
func TestKubernetes(t *testing.T) {
	s := newSite(t)
	run := func(args []string, want string) {
		t.Helper()
		var out, errs bytes.Buffer
		code := s.main(strings.NewReader("placeholder"), &out, &errs, "").Run(t.Context(), args)
		if code != 2 || out.Len() != 0 || !strings.HasSuffix(errs.String(), "On Kubernetes, do the same with:\n  "+want+"\n") {
			t.Errorf("%v: the code %d\n%s\n%s\nwant %s", args, code, &out, &errs, want)
		}
	}
	for _, c := range command.Commands {
		if c.Name == "version" {
			continue
		}
		if c.Kubernetes == "" {
			t.Errorf("%s says nothing about Kubernetes", c.Name)
		}
		args := strings.Fields(c.Name)
		if slices.Contains(c.Args, "admin|viewer") {
			for _, role := range []string{"admin", "viewer"} {
				if strings.Contains(c.Kubernetes, role) || !strings.Contains(c.Kubernetes, "ROLE") {
					t.Errorf("%s is for one role: %s", c.Name, c.Kubernetes)
				}
				run(append(args[:len(args):len(args)], role), strings.ReplaceAll(c.Kubernetes, "ROLE", role))
			}
			continue
		}
		for _, a := range c.Args {
			args = append(args, map[string]string{"NAME": "name", "NAMESPACE/NAME": "default/robot-main-2345678", "KEY": "key", "FILE": "backup.db"}[a])
		}
		run(args, c.Kubernetes)
	}
}

// TestUsage: words that are no command, and arguments that cannot be, are
// refused before anything happens, and help is there for all.
func TestUsage(t *testing.T) {
	s := newSite(t)
	for _, c := range []struct {
		args string
		code int
		out  string
		errs string
	}{
		{"serve", 2, "", `^meshi: unexpected arguments: \[serve\]\. meshi has no command serve: meshi help lists them\n$`},
		{"token", 2, "", `^meshi token has these commands:\n  meshi token show admin\|viewer\n`},
		{"token forget admin", 2, "", `^meshi: unexpected arguments: \[token forget admin\]\. meshi token has these commands:\n`},
		{"token show", 2, "", `^meshi token show: it needs 1 argument: meshi token show admin\|viewer\n$`},
		{"token show admin viewer", 2, "", `it needs 1 argument`},
		{"token show jane", 2, "", `"jane" has no shared token: name the role admin or viewer`},
		{"user list alice", 2, "", `it needs no arguments`},
		{"token show admin --reset-mfa", 2, "", `flag provided but not defined: -reset-mfa; its flags: meshi token show -h`},
		{"token show admin --database=mysql://meshi:planted@db.example.com/meshi", 2, "", `--database must be sqlite:<file>`},
		{"token show admin --database=", 2, "", `--database is empty`},
		{"version", 0, `\S+\n`, `^$`},
		{"help", 0, `Usage: meshi <command> .*meshi database restore FILE\n.*`, `^$`},
		{"help token", 0, `  meshi token show admin\|viewer\n.*`, `^$`},
		{"token -h", 0, `  meshi token show admin\|viewer\n.*`, `^$`},
		{"help nowhere", 2, "", `meshi has no command nowhere`},
		{"help keyring rotate", 0, `Usage: meshi keyring rotate \[flags\]\n.*On Kubernetes:\n  kubectl .*-yes\n.*`, `^$`},
		{"user reset-password -h", 0, `Usage: meshi user reset-password NAME --reason WHY \[flags\]\n.*-reason string\n\s+why, for the audit log \(required\)\n.*-reset-mfa\n.*`, `^$`},
		{"user reset-password alice --yes", 2, "", `^meshi user reset-password: say why with --reason`},
		{"help token rotate", 0, `Usage: meshi token rotate admin\|viewer \[flags\]\n.*On Kubernetes:\n  kubectl [^\n]*ROLE.*`, `^$`},
		{"version -h", 0, `Usage: meshi version\n.*`, `^$`},
		// The URL of a database where it does not belong, or in pieces.
		{"%s", 2, "", `^meshi: there is an argument that is no command \(meshi help lists them\)\. It is not repeated here, as a password may be in it\. The URL of a database goes into \$MESHI_DATABASE`},
		{"database %s", 2, "", `^meshi: there is an argument that is no command`},
		{"help token %s", 2, "", `^meshi: there is an argument that is no command`},
		{"token show %s", 2, "", `^meshi token show: there is an argument that it does not take \(how to use it: meshi token show admin\|viewer\)\. It is not repeated here`},
		{"token show admin %s", 2, "", `^meshi token show: there is an argument that it does not take`},
		{"token show admin --databse=%s", 2, "", `^meshi token show: there is a flag, or a value of one, that it does not take \(its flags: meshi token show -h\)\. It is not repeated here`},
		{"token rotate admin --yes=%s", 2, "", `^meshi token rotate: there is a flag, or a value of one, that it does not take`},
		{"token show --database postgres://meshi:x planted@db.example.com/meshi", 2, "", `^meshi token show: there is an argument that it does not take`},
		{"token show meshi:planted@db.example.com/meshi", 2, "", `^meshi token show: there is an argument that it does not take`},
	} {
		c.args = strings.ReplaceAll(c.args, "%s", "postgres://meshi:planted@db.example.com/meshi")
		var out, errs bytes.Buffer
		code := s.main(strings.NewReader(""), &out, &errs, s.database()).Run(t.Context(), strings.Fields(c.args))
		if code != c.code || !regexp.MustCompile("(?s)^(?:"+c.out+")$").MatchString(out.String()) || !regexp.MustCompile("(?s)"+c.errs).MatchString(errs.String()) {
			t.Errorf("meshi %s: the code %d\n%s\n%s", c.args, code, &out, &errs)
		}
		if strings.Contains(errs.String(), "planted") {
			t.Errorf("meshi %s repeats a password: %s", c.args, &errs)
		}
	}
}

// TestWriteFails: a value that could not be written anywhere is no success.
func TestWriteFails(t *testing.T) {
	s := newSite(t)
	r, w := io.Pipe()
	_ = r.Close()
	var errs bytes.Buffer
	if code := s.main(strings.NewReader(""), w, &errs, s.database()).Run(t.Context(), []string{"token", "show", "admin"}); code != 1 || !strings.Contains(errs.String(), "writing the output") {
		t.Errorf("the code is %d: %s", code, &errs)
	}
}

// TestAuditLines: what a command writes on the standard error of a stopped
// meshi's are whole lines of the audit log beside its own.
func TestAuditLines(t *testing.T) {
	s := newSite(t)
	_, _, errs := s.run("", "token", "rotate", "viewer", "--yes")
	lines := strings.Split(strings.TrimSpace(errs), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "{") })
	var line struct{ Logger, Event string }
	if i < 0 || json.Unmarshal([]byte(lines[i]), &line) != nil || line.Logger != "audit" || line.Event != "auth.token.rotated" {
		t.Errorf("the command says %q", errs)
	}
}
