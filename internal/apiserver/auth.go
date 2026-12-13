// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
)

// Role is what a caller may do.
type Role string

// Roles.
const (
	// RoleAdmin may do everything.
	RoleAdmin Role = "admin"
	// RoleViewer may only read.
	RoleViewer Role = "viewer"
)

// Auth modes.
const (
	// AuthModeToken checks bearer tokens against the token files.
	AuthModeToken = "token"
	// AuthModeNone takes every request for an admin's; only behind an
	// authenticating proxy.
	AuthModeNone = "none"
)

// tokenCheckInterval is how often, at most, the token files are looked at
// for changes.
const tokenCheckInterval = 5 * time.Second

// minTokenLength is the length below which a token is logged as weak (the
// chart makes tokens of 48 characters).
const minTokenLength = 32

// roles are the roles with token files, in the order they are checked.
var roles = []Role{RoleAdmin, RoleViewer}

// tokenFile is the state of one role's token file.
type tokenFile struct {
	path    string
	exists  bool
	modTime time.Time
	size    int64
	enabled bool
	sum     [sha256.Size]byte
}

// tokenStore holds the roles' tokens and re-reads their files when they
// change (Kubernetes updates a mounted Secret in place).
type tokenStore struct {
	dir      string
	interval time.Duration
	now      func() time.Time
	log      logr.Logger

	mu        sync.Mutex
	lastCheck time.Time
	loaded    bool
	files     map[Role]*tokenFile
}

func newTokenStore(dir string, now func() time.Time, log logr.Logger) *tokenStore {
	t := &tokenStore{dir: dir, interval: tokenCheckInterval, now: now, log: log, files: map[Role]*tokenFile{}}
	for _, r := range roles {
		t.files[r] = &tokenFile{path: filepath.Join(dir, string(r))}
	}
	return t
}

// refresh re-reads the token files that changed since the last look, at
// most every interval (always on the first call).
func (t *tokenStore) refresh() {
	now := t.now()
	// A clock that went back is no reason to stop looking.
	if t.loaded && now.Sub(t.lastCheck) < t.interval && !now.Before(t.lastCheck) {
		return
	}
	t.lastCheck = now
	first := !t.loaded
	t.loaded = true
	for _, r := range roles {
		f := t.files[r]
		fi, err := os.Stat(f.path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if f.exists || first {
				t.log.Info("token file not found; role disabled", "role", r, "path", f.path)
			}
			*f = tokenFile{path: f.path}
			continue
		case err != nil:
			t.log.Error(err, "reading token file; role disabled", "role", r, "path", f.path)
			*f = tokenFile{path: f.path}
			continue
		}
		if f.exists && fi.ModTime().Equal(f.modTime) && fi.Size() == f.size {
			continue
		}
		b, err := os.ReadFile(f.path)
		if err != nil {
			t.log.Error(err, "reading token file; role disabled", "role", r, "path", f.path)
			*f = tokenFile{path: f.path}
			continue
		}
		token := bytes.TrimSpace(b)
		*f = tokenFile{path: f.path, exists: true, modTime: fi.ModTime(), size: fi.Size(), enabled: len(token) > 0, sum: sha256.Sum256(token)}
		if f.enabled {
			t.log.Info("token loaded", "role", r, "path", f.path)
			if len(token) < minTokenLength {
				t.log.Info("WARNING: the token is short and can be guessed; use a random one of at least 32 characters (openssl rand -hex 24)", "role", r, "path", f.path, "length", len(token))
			}
		} else {
			t.log.Info("token file is empty; role disabled", "role", r, "path", f.path)
		}
	}
}

// authenticate returns the role whose token it is. Every role's token is
// compared, in constant time, whatever matches.
func (t *tokenStore) authenticate(token string) (Role, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh()
	if token == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(token))
	var found Role
	for _, r := range roles {
		f := t.files[r]
		match := subtle.ConstantTimeCompare(sum[:], f.sum[:]) == 1
		if match && f.enabled && found == "" {
			found = r
		}
	}
	return found, found != ""
}

// enabledRoles says which roles have a token, for the startup log.
func (t *tokenStore) enabledRoles() []Role {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh()
	var out []Role
	for _, r := range roles {
		if t.files[r].enabled {
			out = append(out, r)
		}
	}
	return out
}

type roleKey struct{}

// RoleFrom returns the role of an authenticated request's context.
func RoleFrom(ctx context.Context) Role {
	r, _ := ctx.Value(roleKey{}).(Role)
	return r
}

func withRole(ctx context.Context, r Role) context.Context {
	return context.WithValue(ctx, roleKey{}, r)
}

// bearerToken returns the token of an Authorization: Bearer header.
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	scheme, token, ok := strings.Cut(strings.TrimSpace(h), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// isSafeMethod says whether a method only reads.
func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// fromOtherOrigin says whether a browser sent a request from a page of
// another origin (Fetch Metadata). same-site is another origin too: a
// sibling host name under the same site, whose requests carry the
// cookies of an authenticating proxy, SameSite ones included. Only
// same-origin (the UI), none (typed, a bookmark) and no header (not a
// browser, or an old one) pass.
func fromOtherOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return false
	}
	return true
}

// authenticate wraps an API handler: it finds the caller's role, refuses
// unknown callers (401) and viewers' changes (403), and refuses changes a
// browser sends from another site (a defense when an authenticating proxy
// uses cookies).
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var role Role
		if s.opts.AuthMode == AuthModeNone {
			role = RoleAdmin
		} else {
			var ok bool
			role, ok = s.tokens.authenticate(bearerToken(r))
			if !ok {
				writeError(w, newError(http.StatusUnauthorized, CodeUnauthorized, "a valid bearer token is required (Authorization: Bearer <token>)"))
				return
			}
		}
		if !isSafeMethod(r.Method) {
			if role != RoleAdmin {
				writeError(w, errForbidden("role %s may only read; %s %s needs the admin role", role, r.Method, r.URL.Path))
				return
			}
			if fromOtherOrigin(r) {
				writeError(w, errForbidden("%s %s from another site is refused", r.Method, r.URL.Path))
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(withRole(r.Context(), role)))
	})
}
