// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package token holds the shared API tokens of the roles admin and viewer
// and checks bearer tokens against them (docs/api.md).
//
// Each role's token comes from a Source: by default a file per role in
// --tokens-dir, the mounted Secret <fullname>-api-tokens. A file holds the
// token, at least 32 characters after trimming white space, or a
// verifier: "sha256:" and the 64 hex digits of the token's SHA-256, for
// a token kept elsewhere (the length rule does not apply to verifiers). A
// shorter token turns its role off with an ERROR line. The store keeps
// only SHA-256 sums, compares a presented token with every role's sum in
// constant time, and reads a file again when it changes (Kubernetes
// updates a mounted Secret in place).
//
// The package also holds the throttle of failed authentications per
// source address, which bearer tokens, session cookies and local
// sign-ins share, and the Authenticator of bearer tokens with its log of
// failures: the first 10 per address and minute one by one, the rest as
// one line with their count.
package token

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
)

// Roles are the roles with a shared token, in the order they are
// checked: when two roles have the same token, it is admin's.
var Roles = []authz.Role{authz.RoleAdmin, authz.RoleViewer}

const (
	// MinLength is the fewest characters a token may have. The chart
	// makes tokens of 48; openssl rand -hex 32 makes one of 64.
	MinLength = 32
	// DefaultCheckInterval is how often, at most, the store looks at its
	// source for changes.
	DefaultCheckInterval = 5 * time.Second
	// VerifierPrefix starts a verifier: "sha256:" and the 64 hex digits
	// of the token's SHA-256. The prefix is matched without case.
	VerifierPrefix = "sha256:"
	// MaxFileSize is the most bytes of a token file the store reads;
	// a larger file turns its role off.
	MaxFileSize = 4096
)

// State is what a role's token file holds, as the metric
// meshi_auth_token_files{role, state} shows it.
type State string

const (
	// StateOK is a token of at least MinLength characters: the role is
	// on.
	StateOK State = "ok"
	// StateVerifier is a verifier: the role is on.
	StateVerifier State = "verifier"
	// StateMissing is no file, or an empty one: the role is off.
	StateMissing State = "missing"
	// StateTooShort is a token of fewer than MinLength characters: the
	// role is off.
	StateTooShort State = "too_short"
	// StateInvalid is a file that could not be read, is larger than
	// MaxFileSize, or starts with "sha256:" without 64 hex digits after
	// it: the role is off.
	StateInvalid State = "invalid"
)

// States are every state, for the metric.
var States = []State{StateOK, StateVerifier, StateMissing, StateTooShort, StateInvalid}

// Enabled says whether a role whose file is in state s is on.
func (s State) Enabled() bool { return s == StateOK || s == StateVerifier }

var (
	tokenFiles = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "meshi_auth_token_files",
		Help: "The state of each shared token's file: 1 for the current state (ok, verifier, missing, too_short, invalid), 0 for the others.",
	}, []string{"role", "state"})
	tokenUses = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "meshi_api_token_uses_total",
		Help: "Requests and sign-ins authenticated with a shared token, per role (alert on the admin token's use as break-glass).",
	}, []string{"role"})
)

func init() {
	metrics.Registry.MustRegister(tokenFiles, tokenUses, throttled)
}

// Source reads the roles' tokens.
type Source interface {
	// Read returns role's token as stored (a token or a verifier, white
	// space around it included) and its version, which changes when the
	// token does. When the version equals known, Read may return a nil
	// value with that version: the store keeps what it read before. A
	// role without a token is an error that wraps fs.ErrNotExist. Errors
	// never hold the token.
	Read(ctx context.Context, role authz.Role, known string) (value []byte, version string, err error)
	// Where names the place of role's token for log lines: a file's
	// path.
	Where(role authz.Role) string
}

// Files is the Source of a directory with one file per role, named after
// it (admin, viewer): the tokens Secret mounted at --tokens-dir. A file's
// version is its modification time and size; Kubernetes replaces a
// mounted Secret's files with a new symbolic link, which changes both.
type Files struct {
	// Dir is the directory.
	Dir string
}

var _ Source = Files{}

// Where is the path of role's file.
func (f Files) Where(role authz.Role) string { return filepath.Join(f.Dir, string(role)) }

// Read reads role's file unless its version is known.
func (f Files) Read(_ context.Context, role authz.Role, known string) ([]byte, string, error) {
	p := f.Where(role)
	fi, err := os.Stat(p)
	if err != nil {
		return nil, "", err
	}
	if !fi.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%s is not a regular file", p)
	}
	version := strconv.FormatInt(fi.ModTime().UnixNano(), 10) + "-" + strconv.FormatInt(fi.Size(), 10)
	if version == known {
		return nil, version, nil
	}
	file, err := os.Open(p)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = file.Close() }()
	b, err := io.ReadAll(io.LimitReader(file, MaxFileSize+1))
	if err != nil {
		return nil, "", fmt.Errorf("reading %s: %w", p, err)
	}
	if len(b) > MaxFileSize {
		return nil, "", fmt.Errorf("%s holds more than %d bytes", p, MaxFileSize)
	}
	return b, version, nil
}

// Options configure a Store.
type Options struct {
	// Source reads the tokens. Nil means no shared tokens: every role is
	// off (an empty --tokens-dir with --auth-config).
	Source Source
	// CheckInterval is how often, at most, Source is read;
	// DefaultCheckInterval when not positive.
	CheckInterval time.Duration
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Log receives a line when a token appears, changes, goes away or is
	// refused; never the token.
	Log logr.Logger
	// Recorder receives auth.tokens.changed; nil records nothing.
	Recorder audit.Recorder
}

// Store holds the roles' tokens as SHA-256 sums and reads them again,
// at most every CheckInterval, when a request needs them. It is safe for
// concurrent use: requests read the last snapshot without waiting while
// one of them reads the source.
type Store struct {
	src      Source
	interval time.Duration
	now      func() time.Time
	log      logr.Logger
	rec      audit.Recorder

	// refreshMu lets one request at a time read the source.
	refreshMu sync.Mutex
	snap      atomic.Pointer[snapshot]
}

// snapshot is the tokens as last read.
type snapshot struct {
	checked time.Time
	roles   map[authz.Role]roleToken
}

// roleToken is what the store keeps of a role's token.
type roleToken struct {
	state   State
	version string
	// sum is the token's SHA-256 (StateOK, StateVerifier).
	sum [sha256.Size]byte
	// length is a token's length in characters (StateOK, StateTooShort).
	length int
	// empty says a StateMissing file exists but holds only white space.
	empty bool
	// problem says why the role is off (StateInvalid); never the token.
	problem string
}

// NewStore makes a store. It reads nothing until a request needs it, or
// Enabled is called.
func NewStore(opts Options) *Store {
	s := &Store{src: opts.Source, interval: opts.CheckInterval, now: opts.Now, log: opts.Log, rec: opts.Recorder}
	if s.interval <= 0 {
		s.interval = DefaultCheckInterval
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log.GetSink() == nil {
		s.log = logr.Discard()
	}
	if s.rec == nil {
		s.rec = audit.NopRecorder{}
	}
	return s
}

// current returns the tokens, read again when the interval has passed
// since the last look (always on the first call, and when the clock went
// back). While one request reads the source, the others use the last
// snapshot.
func (s *Store) current(ctx context.Context) *snapshot {
	snap := s.snap.Load()
	if snap != nil && !s.due(snap, s.now()) {
		return snap
	}
	if snap == nil {
		s.refreshMu.Lock()
	} else if !s.refreshMu.TryLock() {
		return snap
	}
	defer s.refreshMu.Unlock()
	snap = s.snap.Load()
	now := s.now()
	if snap != nil && !s.due(snap, now) {
		return snap
	}
	next := s.refresh(ctx, snap, now)
	s.snap.Store(next)
	return next
}

func (s *Store) due(snap *snapshot, now time.Time) bool {
	// A clock that went back is no reason to stop looking.
	return now.Sub(snap.checked) >= s.interval || now.Before(snap.checked)
}

// refresh reads every role's token and reports the changes from old
// (nil on the first call).
func (s *Store) refresh(ctx context.Context, old *snapshot, now time.Time) *snapshot {
	next := &snapshot{checked: now, roles: make(map[authz.Role]roleToken, len(Roles))}
	changed := old == nil
	for _, role := range Roles {
		var prev roleToken
		if old != nil {
			prev = old.roles[role]
		}
		t := s.read(ctx, role, prev)
		next.roles[role] = t
		if old == nil || t.state != prev.state || t.sum != prev.sum || t.length != prev.length || t.empty != prev.empty || t.problem != prev.problem {
			changed = true
			s.report(ctx, role, prev, t, old == nil)
		}
	}
	if changed {
		for _, role := range Roles {
			for _, st := range States {
				v := 0.0
				if next.roles[role].state == st {
					v = 1
				}
				tokenFiles.WithLabelValues(string(role), string(st)).Set(v)
			}
		}
		admin, viewer := next.roles[authz.RoleAdmin], next.roles[authz.RoleViewer]
		if admin.state.Enabled() && viewer.state.Enabled() && admin.sum == viewer.sum {
			s.log.Info("WARNING: the admin and viewer tokens are the same; the token is admin's. Give the viewer role a token of its own.")
		}
	}
	return next
}

// read reads role's token from the source; prev is what the store held.
func (s *Store) read(ctx context.Context, role authz.Role, prev roleToken) roleToken {
	if s.src == nil {
		return roleToken{state: StateMissing}
	}
	value, version, err := s.src.Read(ctx, role, prev.version)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return roleToken{state: StateMissing}
	case err != nil:
		// The version stays empty, so the next look reads it again.
		return roleToken{state: StateInvalid, problem: err.Error()}
	case value == nil && prev.version != "" && version == prev.version:
		return prev
	}
	t := parse(value)
	t.version = version
	return t
}

// parse reads a token file's content.
func parse(value []byte) roleToken {
	v := bytes.TrimSpace(value)
	if len(v) == 0 {
		return roleToken{state: StateMissing, empty: true}
	}
	if len(v) >= len(VerifierPrefix) && bytes.EqualFold(v[:len(VerifierPrefix)], []byte(VerifierPrefix)) {
		digits := v[len(VerifierPrefix):]
		var t roleToken
		if len(digits) != 2*sha256.Size {
			return roleToken{state: StateInvalid, problem: fmt.Sprintf("the file starts with %q but does not hold %d hex digits after it", VerifierPrefix, 2*sha256.Size)}
		}
		if _, err := hex.Decode(t.sum[:], digits); err != nil {
			return roleToken{state: StateInvalid, problem: fmt.Sprintf("the file starts with %q but does not hold %d hex digits after it", VerifierPrefix, 2*sha256.Size)}
		}
		t.state = StateVerifier
		return t
	}
	n := utf8.RuneCount(v)
	if n < MinLength {
		return roleToken{state: StateTooShort, length: n}
	}
	return roleToken{state: StateOK, length: n, sum: sha256.Sum256(v)}
}

// report logs and records a role's token that appeared, changed, went
// away or was refused. Nothing of the token is logged; the audit event
// carries the first 8 hex digits of the SHA-256 of a token in use.
func (s *Store) report(ctx context.Context, role authz.Role, prev, t roleToken, first bool) {
	where := ""
	if s.src != nil {
		where = s.src.Where(role)
	}
	log := s.log.WithValues("role", string(role))
	if where != "" {
		log = log.WithValues("path", where)
	}
	switch t.state {
	case StateOK:
		if prev.state.Enabled() {
			log.Info("token changed")
		} else {
			log.Info("token loaded")
		}
	case StateVerifier:
		if prev.state.Enabled() {
			log.Info("token verifier changed")
		} else {
			log.Info("token verifier loaded")
		}
	case StateMissing:
		switch {
		case s.src == nil:
			if first {
				log.Info("no tokens directory; the role has no shared token")
			}
		case t.empty:
			log.Info("token file is empty; the role is off")
		default:
			log.Info("token file not found; the role is off")
		}
	case StateTooShort:
		log.Error(nil, fmt.Sprintf("token file %s has %d characters; at least %d are required; the role is off", role, t.length, MinLength),
			"hint", "make a longer token, for example with: openssl rand -hex 32")
	case StateInvalid:
		log.Error(errors.New(t.problem), "token file cannot be used; the role is off")
	}

	// Nothing to record when there was no token and still is none.
	if t.state == StateMissing && (first || prev.state == StateMissing) {
		return
	}
	e := audit.Event{
		Event:   audit.TokensChanged,
		Outcome: audit.Success,
		Actor:   audit.SystemActor("tokens"),
		Target:  &audit.Target{Kind: "Token", Name: string(role)},
		Details: map[string]string{"role": string(role), "state": string(t.state)},
	}
	if t.state.Enabled() {
		e.Details["sha256"] = hex.EncodeToString(t.sum[:4])
	}
	if t.state == StateTooShort || t.state == StateInvalid {
		// A short token's hash, even 8 digits of it, helps guess it
		// offline: none is recorded.
		e.Outcome = audit.Failure
		e.Reason = string(t.state)
	}
	s.rec.Record(ctx, e)
}

// Authenticate returns the role whose token this is and counts a use of
// the role (meshi_api_token_uses_total). Every role's sum is compared, in
// constant time, whatever matches; when two roles share a token, it is
// admin's.
func (s *Store) Authenticate(ctx context.Context, token string) (authz.Role, bool) {
	role, ok := s.Lookup(ctx, token)
	if ok {
		tokenUses.WithLabelValues(string(role)).Inc()
	}
	return role, ok
}

// Lookup is Authenticate without counting a use: for a token checked
// again (an event stream before each write).
func (s *Store) Lookup(ctx context.Context, token string) (authz.Role, bool) {
	snap := s.current(ctx)
	if token == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(token))
	var found authz.Role
	for _, role := range Roles {
		t := snap.roles[role]
		match := subtle.ConstantTimeCompare(sum[:], t.sum[:]) == 1
		if match && t.state.Enabled() && found == "" {
			found = role
		}
	}
	return found, found != ""
}

// Enabled returns the roles that have a token now, in the order of Roles.
func (s *Store) Enabled(ctx context.Context) []authz.Role {
	snap := s.current(ctx)
	var out []authz.Role
	for _, role := range Roles {
		if snap.roles[role].state.Enabled() {
			out = append(out, role)
		}
	}
	return out
}

// State returns the state of role's token file now; StateMissing for a
// role without a file.
func (s *Store) State(ctx context.Context, role authz.Role) State {
	t, ok := s.current(ctx).roles[role]
	if !ok {
		return StateMissing
	}
	return t.state
}

// Fingerprint returns the keyed fingerprint of role's token as the store
// holds it now: the hex HMAC-SHA256, with key (the keyring's
// token-fingerprint subkey), of the token's SHA-256. A token session keeps
// the fingerprint of the token it was made with, and ends when its role's
// fingerprint changes (the token was rotated, or the role turned off). ok
// is false when the role has no token.
func (s *Store) Fingerprint(ctx context.Context, role authz.Role, key []byte) (fingerprint string, ok bool) {
	t := s.current(ctx).roles[role]
	if !t.state.Enabled() {
		return "", false
	}
	return fingerprintOf(key, t.sum), true
}

// Fingerprint returns the keyed fingerprint of a token someone presented.
// It equals Store.Fingerprint of the token's role, with the same key,
// while the role's file holds the token or its verifier.
func Fingerprint(key []byte, token string) string {
	return fingerprintOf(key, sha256.Sum256([]byte(token)))
}

func fingerprintOf(key []byte, sum [sha256.Size]byte) string {
	m := hmac.New(sha256.New, key)
	m.Write(sum[:])
	return hex.EncodeToString(m.Sum(nil))
}

// Verifier returns the verifier of a token: "sha256:" and the hex digits
// of its SHA-256, which a token file may hold instead of the token.
func Verifier(token string) string {
	sum := sha256.Sum256([]byte(token))
	return VerifierPrefix + hex.EncodeToString(sum[:])
}
