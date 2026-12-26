// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

const (
	adminToken  = "admin-token-for-tests-0123456789abcdef"
	viewerToken = "viewer-token-for-tests-9876543210fedcba"
)

// t0 is the tests' "now".
var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock { return &fakeClock{now: t0} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// logLines collects a logger's lines.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 10})
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *logLines) containing(s string) []string {
	var out []string
	for _, line := range l.all() {
		if strings.Contains(line, s) {
			out = append(out, line)
		}
	}
	return out
}

func writeFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// touch gives a file a new modification time, as a replaced Secret has.
func touch(t testing.TB, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// storeEnv is a store on a temporary directory with both tokens set.
type storeEnv struct {
	dir   string
	clock *fakeClock
	logs  *logLines
	rec   *audit.MemoryRecorder
	store *Store
	// changes counts the files changed, for distinct modification times.
	changes int
}

func newStoreEnv(t *testing.T, admin, viewer string) *storeEnv {
	t.Helper()
	e := &storeEnv{dir: t.TempDir(), clock: newClock(), logs: &logLines{}, rec: &audit.MemoryRecorder{}}
	if admin != "" {
		writeFile(t, filepath.Join(e.dir, "admin"), admin)
	}
	if viewer != "" {
		writeFile(t, filepath.Join(e.dir, "viewer"), viewer)
	}
	e.store = NewStore(Options{Source: Files{Dir: e.dir}, Now: e.clock.Now, Log: e.logs.logger(), Recorder: e.rec})
	return e
}

// change rewrites a role's file with a later modification time.
func (e *storeEnv) change(t *testing.T, role authz.Role, content string) {
	t.Helper()
	p := filepath.Join(e.dir, string(role))
	writeFile(t, p, content)
	e.changes++
	touch(t, p, time.Now().Add(time.Duration(e.changes)*time.Minute))
}

func gaugeValue(t testing.TB, v *prometheus.GaugeVec, labels ...string) float64 {
	t.Helper()
	var m dto.Metric
	if err := v.WithLabelValues(labels...).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetGauge().GetValue()
}

func counterValue(t testing.TB, v *prometheus.CounterVec, labels ...string) float64 {
	t.Helper()
	var m dto.Metric
	if err := v.WithLabelValues(labels...).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

func shortSum(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:4])
}

func TestLengthRule(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		content string
		token   string
		want    State
	}{
		{"31 characters", strings.Repeat("a", 31), strings.Repeat("a", 31), StateTooShort},
		{"32 characters", strings.Repeat("a", 32), strings.Repeat("a", 32), StateOK},
		{"48 characters, a newline", strings.Repeat("b", 48) + "\n", strings.Repeat("b", 48), StateOK},
		{"white space does not count", "  " + strings.Repeat("c", 31) + " \n\t", strings.Repeat("c", 31), StateTooShort},
		{"characters, not bytes", strings.Repeat("é", 31), strings.Repeat("é", 31), StateTooShort},
		{"32 two-byte characters", strings.Repeat("é", 32), strings.Repeat("é", 32), StateOK},
		{"empty", "", "", StateMissing},
		{"white space only", " \n", "", StateMissing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newStoreEnv(t, "", viewerToken)
			writeFile(t, filepath.Join(e.dir, "admin"), tt.content)
			if got := e.store.State(ctx, authz.RoleAdmin); got != tt.want {
				t.Fatalf("state %q, want %q", got, tt.want)
			}
			role, ok, _ := e.store.Authenticate(ctx, tt.token)
			if wantOK := tt.want == StateOK; ok != wantOK || (ok && role != authz.RoleAdmin) {
				t.Errorf("Authenticate: %q %v, want ok %v", role, ok, wantOK)
			}
			if got := gaugeValue(t, tokenFiles, "admin", string(tt.want)); got != 1 {
				t.Errorf("meshi_auth_token_files{role=admin,state=%s} = %v, want 1", tt.want, got)
			}
			for _, st := range States {
				if st != tt.want && gaugeValue(t, tokenFiles, "admin", string(st)) != 0 {
					t.Errorf("meshi_auth_token_files{role=admin,state=%s} is not 0", st)
				}
			}
			// The viewer's token is not affected.
			if role, ok, _ := e.store.Authenticate(ctx, viewerToken); !ok || role != authz.RoleViewer {
				t.Errorf("viewer token: %q %v", role, ok)
			}
		})
	}
}

func TestShortTokenRefused(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, "admin-password1\n", viewerToken)
	if _, ok, _ := e.store.Authenticate(ctx, "admin-password1"); ok {
		t.Fatal("a token of 15 characters was accepted")
	}
	if got, _ := e.store.Enabled(ctx); len(got) != 1 || got[0] != authz.RoleViewer {
		t.Errorf("enabled roles %v, want [viewer]", got)
	}
	lines := e.logs.containing("token file admin has 15 characters; at least 32 are required; the role is off")
	if len(lines) != 1 {
		t.Fatalf("ERROR lines %q, want one; all lines: %q", lines, e.logs.all())
	}
	if !strings.Contains(lines[0], `"error"=null`) || !strings.Contains(lines[0], "openssl rand -hex 32") || !strings.Contains(lines[0], `"role"="admin"`) {
		t.Errorf("ERROR line %q lacks the error level, the hint or the role", lines[0])
	}
	// The refusal is recorded without any of the token's hash.
	events := e.rec.Named(audit.TokensChanged)
	var refused []audit.Event
	for _, ev := range events {
		if ev.Details["role"] == "admin" {
			refused = append(refused, ev)
		}
	}
	if len(refused) != 1 || refused[0].Outcome != audit.Failure || refused[0].Reason != string(StateTooShort) || refused[0].Details["sha256"] != "" {
		t.Errorf("auth.tokens.changed for admin: %+v, want one failure too_short without a hash", refused)
	}
	// Checked again, the same short file logs nothing more.
	e.clock.Add(DefaultCheckInterval)
	e.store.Authenticate(ctx, "x")
	if got := len(e.logs.containing("at least 32 are required")); got != 1 {
		t.Errorf("%d ERROR lines after a second look, want 1", got)
	}
}

func TestVerifiers(t *testing.T) {
	ctx := context.Background()
	short := "eight-ch"
	for _, tt := range []struct {
		name    string
		content string
		token   string
		want    State
	}{
		{"verifier", Verifier(adminToken), adminToken, StateVerifier},
		{"upper-case digits and prefix", "SHA256:" + strings.ToUpper(strings.TrimPrefix(Verifier(adminToken), VerifierPrefix)) + "\n", adminToken, StateVerifier},
		{"the length rule does not apply", Verifier(short), short, StateVerifier},
		{"63 digits", Verifier(adminToken)[:len(Verifier(adminToken))-1], adminToken, StateInvalid},
		{"65 digits", Verifier(adminToken) + "0", adminToken, StateInvalid},
		{"not hex", VerifierPrefix + strings.Repeat("g", 64), adminToken, StateInvalid},
		{"prefix alone", VerifierPrefix, adminToken, StateInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newStoreEnv(t, tt.content, viewerToken)
			if got := e.store.State(ctx, authz.RoleAdmin); got != tt.want {
				t.Fatalf("state %q, want %q", got, tt.want)
			}
			role, ok, _ := e.store.Authenticate(ctx, tt.token)
			if wantOK := tt.want == StateVerifier; ok != wantOK || (ok && role != authz.RoleAdmin) {
				t.Errorf("Authenticate: %q %v, want ok %v", role, ok, wantOK)
			}
			// The verifier itself is no token.
			if _, ok, _ := e.store.Authenticate(ctx, strings.TrimSpace(tt.content)); ok {
				t.Error("the file's content was accepted as a token")
			}
			if tt.want == StateInvalid {
				if lines := e.logs.containing("token file cannot be used; the role is off"); len(lines) != 1 {
					t.Errorf("ERROR lines %q, want one", e.logs.all())
				}
			}
		})
	}
}

func TestVerifierFormat(t *testing.T) {
	v := Verifier("x")
	if v != "sha256:2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881" {
		t.Errorf("Verifier(x) = %q", v)
	}
}

func TestFilesChange(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, adminToken+"\n", viewerToken)
	auth := func(token string) authz.Role {
		role, _, _ := e.store.Authenticate(ctx, token)
		return role
	}
	if auth(adminToken) != authz.RoleAdmin || auth(viewerToken) != authz.RoleViewer {
		t.Fatal("the tokens do not work")
	}

	// Rotate the admin token (a mounted Secret is replaced in place).
	rotated := "rotated-admin-token-0000000000000000000"
	e.change(t, authz.RoleAdmin, rotated)
	e.clock.Add(DefaultCheckInterval - time.Second)
	if auth(adminToken) != authz.RoleAdmin {
		t.Fatal("the old token stopped working before the interval passed")
	}
	e.clock.Add(time.Second)
	if auth(adminToken) != "" || auth(rotated) != authz.RoleAdmin {
		t.Fatal("the rotated token was not picked up after the interval")
	}
	if len(e.logs.containing(`"msg"="token changed" "role"="admin"`)) != 1 {
		t.Errorf("no line for the changed token: %q", e.logs.all())
	}

	// A clock that went back is no reason to stop looking.
	e.change(t, authz.RoleAdmin, adminToken)
	e.clock.Add(-time.Hour)
	if auth(adminToken) != authz.RoleAdmin {
		t.Fatal("the store stopped looking after the clock went back")
	}

	// A missing file turns the role off; a new one turns it on.
	if err := os.Remove(filepath.Join(e.dir, "viewer")); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(DefaultCheckInterval)
	if auth(viewerToken) != "" {
		t.Fatal("the viewer token works without its file")
	}
	if len(e.logs.containing("token file not found; the role is off")) != 1 {
		t.Errorf("no line for the missing file: %q", e.logs.all())
	}
	if got := gaugeValue(t, tokenFiles, "viewer", "missing"); got != 1 {
		t.Errorf("meshi_auth_token_files{viewer,missing} = %v", got)
	}
	e.change(t, authz.RoleViewer, viewerToken)
	e.clock.Add(DefaultCheckInterval)
	if auth(viewerToken) != authz.RoleViewer {
		t.Fatal("the viewer token does not work after its file came back")
	}

	// A file touched without a change logs and records nothing.
	before := len(e.rec.Events())
	touch(t, filepath.Join(e.dir, "viewer"), time.Now().Add(time.Hour))
	e.clock.Add(DefaultCheckInterval)
	auth(viewerToken)
	if got := len(e.rec.Events()); got != before {
		t.Errorf("%d events after a touch, want %d", got, before)
	}

	// Every change was recorded with 8 hex digits of the token's sum.
	var got []string
	for _, ev := range e.rec.Named(audit.TokensChanged) {
		got = append(got, fmt.Sprintf("%s:%s:%s:%s", ev.Details["role"], ev.Details["state"], ev.Details["sha256"], ev.Outcome))
		if ev.Actor.Kind != audit.KindSystem || ev.Target == nil || ev.Target.Name != ev.Details["role"] {
			t.Errorf("event %+v: wrong actor or target", ev)
		}
	}
	want := []string{
		"admin:ok:" + shortSum(adminToken) + ":success",
		"viewer:ok:" + shortSum(viewerToken) + ":success",
		"admin:ok:" + shortSum(rotated) + ":success",
		"admin:ok:" + shortSum(adminToken) + ":success",
		"viewer:missing::success",
		"viewer:ok:" + shortSum(viewerToken) + ":success",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("auth.tokens.changed:\n got %q\nwant %q", got, want)
	}
}

// Kubernetes mounts a Secret as symbolic links into a directory it
// replaces at once: admin -> ..data/admin, ..data -> ..2026_12_12_10_00.
func TestFilesSymlinkSwap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdata := func(name, admin string) {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name, "admin"), admin)
	}
	mkdata("..v1", adminToken)
	if err := os.Symlink("..v1", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/admin", filepath.Join(dir, "admin")); err != nil {
		t.Fatal(err)
	}
	clock := newClock()
	s := NewStore(Options{Source: Files{Dir: dir}, Now: clock.Now})
	if role, ok, _ := s.Authenticate(ctx, adminToken); !ok || role != authz.RoleAdmin {
		t.Fatalf("admin token through the links: %q %v", role, ok)
	}

	rotated := "rotated-admin-token-1111111111111111111"
	mkdata("..v2", rotated)
	touch(t, filepath.Join(dir, "..v2", "admin"), time.Now().Add(time.Minute))
	if err := os.Symlink("..v2", filepath.Join(dir, "..data_tmp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	clock.Add(DefaultCheckInterval)
	if _, ok, _ := s.Authenticate(ctx, adminToken); ok {
		t.Error("the old token still works after the swap")
	}
	if role, ok, _ := s.Authenticate(ctx, rotated); !ok || role != authz.RoleAdmin {
		t.Errorf("the new token after the swap: %q %v", role, ok)
	}
}

func TestFilesInvalid(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "admin"), strings.Repeat("a", MaxFileSize+1))
	if err := os.Mkdir(filepath.Join(dir, "viewer"), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := &logLines{}
	s := NewStore(Options{Source: Files{Dir: dir}, Log: logs.logger()})
	for _, role := range Roles {
		if got := s.State(ctx, role); got != StateInvalid {
			t.Errorf("%s: state %q, want invalid", role, got)
		}
	}
	if _, ok, _ := s.Authenticate(ctx, strings.Repeat("a", MaxFileSize+1)); ok {
		t.Error("the token of an oversized file was accepted")
	}
	if got := logs.containing("token file cannot be used"); len(got) != 2 {
		t.Errorf("ERROR lines %q, want two", logs.all())
	}
	for _, l := range logs.all() {
		if strings.Contains(l, strings.Repeat("a", 64)) {
			t.Errorf("a line holds the file's content: %q", l)
		}
	}
}

func TestSameTokenIsAdmins(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, adminToken, adminToken)
	if role, ok, _ := e.store.Authenticate(ctx, adminToken); !ok || role != authz.RoleAdmin {
		t.Errorf("the shared token: %q %v, want admin", role, ok)
	}
	if len(e.logs.containing("WARNING: the admin and viewer tokens are the same")) != 1 {
		t.Errorf("no warning: %q", e.logs.all())
	}
}

func TestNoSource(t *testing.T) {
	ctx := context.Background()
	logs := &logLines{}
	s := NewStore(Options{Log: logs.logger()})
	if got, _ := s.Enabled(ctx); len(got) != 0 {
		t.Errorf("enabled roles %v, want none", got)
	}
	for _, tok := range []string{"", "anything", adminToken} {
		if _, ok, _ := s.Authenticate(ctx, tok); ok {
			t.Errorf("token %q accepted without a source", tok)
		}
	}
	if got := logs.containing("no tokens directory"); len(got) != 2 {
		t.Errorf("lines %q, want one per role", logs.all())
	}
	if got := s.State(ctx, "operator"); got != StateMissing {
		t.Errorf("state of a role without a file: %q", got)
	}
}

func TestMissingDirectory(t *testing.T) {
	ctx := context.Background()
	s := NewStore(Options{Source: Files{Dir: filepath.Join(t.TempDir(), "missing")}})
	if got, _ := s.Enabled(ctx); len(got) != 0 {
		t.Errorf("enabled roles %v, want none", got)
	}
	if _, ok, _ := s.Authenticate(ctx, ""); ok {
		t.Error("the empty token was accepted")
	}
}

func TestTokenUses(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, adminToken, viewerToken)
	before := counterValue(t, tokenUses, "viewer")
	e.store.Authenticate(ctx, viewerToken)
	e.store.Authenticate(ctx, viewerToken)
	e.store.Lookup(ctx, viewerToken)
	e.store.Authenticate(ctx, "not-a-token-of-any-role-000000000000")
	if got := counterValue(t, tokenUses, "viewer") - before; got != 2 {
		t.Errorf("meshi_api_token_uses_total{viewer} grew by %v, want 2 (Lookup counts no use)", got)
	}
}

func TestFingerprints(t *testing.T) {
	ctx := context.Background()
	key := []byte("token-fingerprint-subkey-0123456")
	other := []byte("token-fingerprint-subkey-6543210")

	e := newStoreEnv(t, adminToken, Verifier(viewerToken))
	for role, tok := range map[authz.Role]string{authz.RoleAdmin: adminToken, authz.RoleViewer: viewerToken} {
		fp := Fingerprint(key, tok)
		if ok, err := e.store.HasFingerprint(ctx, role, key, fp); !ok || err != nil || len(fp) != 64 {
			t.Errorf("%s: %q is that of its token: %v %v", role, fp, ok, err)
		}
		if strings.Contains(fp, shortSum(tok)) {
			t.Errorf("%s: the fingerprint holds the unkeyed sum", role)
		}
		if Fingerprint(other, tok) == fp {
			t.Errorf("%s: the fingerprint does not depend on the key", role)
		}
	}

	e.change(t, authz.RoleAdmin, "rotated-admin-token-2222222222222222222")
	e.clock.Add(DefaultCheckInterval)
	if ok, err := e.store.HasFingerprint(ctx, authz.RoleAdmin, key, Fingerprint(key, adminToken)); ok || err != nil {
		t.Errorf("the fingerprint did not change with the token: %v", err)
	}
	if ok, err := e.store.HasFingerprint(ctx, authz.RoleAdmin, key, Fingerprint(key, "rotated-admin-token-2222222222222222222")); !ok || err != nil {
		t.Errorf("the new token's fingerprint is none: %v", err)
	}
	e.change(t, authz.RoleAdmin, "")
	e.clock.Add(DefaultCheckInterval)
	for _, fp := range []string{"", Fingerprint(key, ""), fingerprintOf(key, [32]byte{})} {
		if ok, err := e.store.HasFingerprint(ctx, authz.RoleAdmin, key, fp); ok || err != nil {
			t.Errorf("a role that is off has the fingerprint %q (%v)", fp, err)
		}
	}
}

// No log line, audit event or error holds a token, short or long.
func TestStoreLogsNoToken(t *testing.T) {
	ctx := context.Background()
	secrets := []string{"MESHI-LEAK-short", "MESHI-LEAK-" + strings.Repeat("x", 40), "MESHI-LEAK-" + strings.Repeat("y", 40)}
	e := newStoreEnv(t, secrets[0], secrets[1])
	e.store.Authenticate(ctx, secrets[1])
	e.change(t, authz.RoleAdmin, secrets[2])
	e.change(t, authz.RoleViewer, Verifier(secrets[0]))
	e.clock.Add(DefaultCheckInterval)
	e.store.Authenticate(ctx, secrets[2])
	e.change(t, authz.RoleViewer, VerifierPrefix+"MESHI-LEAK-not-hex")
	e.clock.Add(DefaultCheckInterval)
	e.store.Authenticate(ctx, secrets[2])

	b, err := json.Marshal(e.rec.Events())
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(e.logs.all(), "\n") + "\n" + string(b)
	if strings.Contains(all, "MESHI-LEAK") {
		t.Errorf("a token leaked:\n%s", all)
	}
}

func TestStoreConcurrent(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, adminToken, viewerToken)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if i%2 == 0 {
					e.store.Authenticate(ctx, adminToken)
				} else {
					e.store.HasFingerprint(ctx, authz.RoleViewer, []byte("k"), "f")
				}
				e.clock.Add(time.Second)
			}
		}()
	}
	for i := range 20 {
		e.change(t, authz.RoleAdmin, fmt.Sprintf("%s-%02d", adminToken, i))
	}
	wg.Wait()
	e.clock.Add(DefaultCheckInterval)
	if role, ok, _ := e.store.Authenticate(ctx, adminToken+"-19"); !ok || role != authz.RoleAdmin {
		t.Errorf("the last token: %q %v", role, ok)
	}
}
