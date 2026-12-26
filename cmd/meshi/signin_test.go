// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/testport"
	"github.com/ofzhur/meshi/internal/testsignin"
)

// noTokens checks that meshi has made no shared token.
func (s *site) noTokens(when string) {
	s.t.Helper()
	if _, err := os.Lstat(s.file("tokens")); !errors.Is(err, fs.ErrNotExist) {
		s.t.Errorf("%s there is a directory for the shared tokens (%v)", when, err)
	}
}

// admin is the first administrator with the password that the command prints.
func (s *site) admin() *testsignin.Person {
	s.t.Helper()
	p := &testsignin.Person{Name: "admin", Password: strings.TrimSpace(s.must("", "user", "initial-password")), Next: "sentence 1 of the test"}
	s.secrets["the one-time password"], s.secrets["the password"] = p.Password, p.Next
	return p
}

// signsIn signs p in, with these steps after the password, and checks that the
// rights of an administrator are there.
func (s *site) signsIn(p *testsignin.Person, steps ...string) {
	s.t.Helper()
	session, err := p.SignIn(s.t.Context(), "http://"+s.api, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	s.secrets["the secret of the app"] = p.Seed
	if !slices.Equal(session.Steps, steps) {
		s.t.Errorf("the sign-in has the steps %v, want %v", session.Steps, steps)
	}
	if err := session.Do(s.t.Context(), http.MethodGet, "/api/v1/users", nil, nil); err != nil {
		s.t.Errorf("the users: %v", err)
	}
}

// TestFirstStart: the program with nothing but a new database. From its first
// moment on nobody gets in without the one-time password, whatever they try,
// and no log, no file of others' and no command line has a secret.
func TestFirstStart(t *testing.T) {
	s := newSite(t)
	ctx, stop := context.WithCancel(t.Context())
	open := make(chan string, 1)
	go func() {
		defer close(open)
		for ctx.Err() == nil {
			for _, path := range []string{"/api/v1/info", "/api/v1/accounts", "/api/v1/users"} {
				res, err := http.Get("http://" + s.api + path)
				if err != nil {
					continue // it does not listen yet
				}
				_ = res.Body.Close()
				if res.StatusCode < http.StatusBadRequest {
					open <- path + ": " + res.Status
					return
				}
			}
		}
	}()
	m := s.start(nil)
	admin := s.admin()
	s.signsIn(admin, "mfa-enrollment", "password-change")
	stop()
	if at, ok := <-open; ok {
		t.Errorf("without a sign-in, %s", at)
	}
	s.noTokens("after the first start")
	s.refuses(`the role admin has no token.*People sign in with accounts of their own here.*'meshi user initial-password'.*'meshi token rotate admin'`, "token", "show", "admin")
	s.refuses(`one-time password`, "user", "initial-password") // it has been used
	s.checkNoLeak("after the first sign-in")
	m.stop()

	// The next start, on another port: the same account.
	s.api = testport.Addr(t)
	m = s.start(nil)
	s.signsIn(admin, "mfa")
	s.noTokens("after the second start")
	m.stop()
	s.checkNoLeak("at the end")
}

// TestKilledFirstStart: whenever the first start is killed, the next one is
// with people: somebody can sign in as admin, and no token has appeared.
func TestKilledFirstStart(t *testing.T) {
	s := newSite(t)
	begin := time.Now()
	m := s.start(nil)
	whole := time.Since(begin)
	m.stop()
	killed := 0
	for range 12 {
		s := newSite(t)
		m := start(t, []string{"HOME=" + s.home}, s.args()...)
		after := time.Duration(rand.Int64N(int64(whole)))
		time.Sleep(after)
		if err := m.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		m.wait()
		if !strings.Contains(m.log.String(), "meshi is ready: ") {
			killed++
		}
		s.noTokens("after a start that was killed")
		m = s.start(nil)
		s.signsIn(s.admin(), "mfa-enrollment", "password-change")
		s.noTokens("after the start that followed")
		m.stop()
		if t.Failed() {
			t.Fatalf("it was killed after %s", after)
		}
	}
	if killed == 0 {
		t.Error("no start was killed before it was ready")
	}
}

// TestTwoFirstStarts: two starts at once on a new database, as from two
// terminals. One ends and says why, and the other goes on with people.
func TestTwoFirstStarts(t *testing.T) {
	s := newSite(t)
	other := newSite(t)
	other.dir = s.dir
	one := start(t, []string{"HOME=" + s.home}, s.args()...)
	two := start(t, []string{"HOME=" + other.home}, other.args()...)
	ready := func(m *meshi) bool { return strings.Contains(m.log.String(), "meshi is ready: ") }
	waitFor(t, "one of them", func() error {
		if !ready(one) && !ready(two) {
			return errors.New("none is ready")
		}
		return nil
	})
	first, second := one, two
	if ready(two) {
		first, second, s = two, one, other
	}
	if code := second.wait(); code == 0 || !strings.Contains(second.log.String(), "another meshi") {
		t.Errorf("the other one ended with the code %d:\n%s", code, second.log)
	}
	s.signsIn(s.admin(), "mfa-enrollment", "password-change")
	s.noTokens("after two starts")
	first.stop()
}

// TestUpdatedProgram: a database that a meshi has left which did not know
// --sign-in. Nothing changes with the update, and with the flag people sign in,
// for good, and the token goes on.
func TestUpdatedProgram(t *testing.T) {
	s := newSite(t)
	s.secretsIn(1)
	s.older()
	m := s.start(nil)
	s.secrets["the admin token"] = strings.TrimSpace(s.must("", "token", "show", "admin"))
	s.want(http.MethodGet, "/api/v1/info", nil, nil)
	s.refuses(`people sign in with the shared tokens here.*'meshi token show admin'.*--sign-in=two-factor where it listens on 127\.0\.0\.1 only; where other machines reach it, put HTTPS in front of it, and say in an auth\.yaml how people sign in \(--auth-config\)`, "user", "initial-password")
	if strings.Contains(m.log.String(), "second factor") {
		t.Errorf("the log warns of something new:\n%s", m.log)
	}
	m.stop()
	m = s.start(nil, "--sign-in=two-factor")
	admin := s.admin()
	s.signsIn(admin, "mfa-enrollment", "password-change")
	s.want(http.MethodGet, "/api/v1/info", nil, nil)
	m.stop()
	m = s.start(nil)
	s.signsIn(admin, "mfa")
	s.want(http.MethodGet, "/api/v1/info", nil, nil)
	m.stop()
	s.checkNoLeak("at the end")
}
