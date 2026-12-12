// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/session/ulid"
)

// Names of meshi's cookies. With an https publicURL they carry
// HostPrefix (and Secure, Path=/, no Domain); with an http loopback
// publicURL they do not, since browsers refuse __Host- cookies, and may
// refuse Secure ones, over http://localhost.
const (
	// SessionCookie holds the session: "v1.<name>.<secret>".
	SessionCookie = "meshi-session"
	// LoginCookie holds the sealed state of one provider sign-in.
	LoginCookie = "meshi-login"
	// StepCookie holds the sealed state of one local sign-in between the
	// password and the session, or of one TOTP enrolment.
	StepCookie = "meshi-step"
	// HostPrefix is the prefix of the cookies' names with an https
	// publicURL.
	HostPrefix = "__Host-"
)

// CookieName is the name of the cookie base (SessionCookie, LoginCookie,
// StepCookie): with HostPrefix when secure (an https publicURL).
func CookieName(base string, secure bool) string {
	if secure {
		return HostPrefix + base
	}
	return base
}

const (
	// NamePrefix starts a session's name: "s-" and a ULID.
	NamePrefix = "s-"
	// SecretSize is the bytes of a session cookie's secret.
	SecretSize = 32
	// cookieVersion starts a session cookie's value.
	cookieVersion = "v1"
	// cookieLen is the length of a session cookie's value: "v1", the
	// name, the secret in unpadded base64url, and two dots.
	cookieLen = len(cookieVersion) + 1 + len(NamePrefix) + ulid.Len + 1 + 43
)

// errInvalidCookie is the cause of every ParseCookie error.
var errInvalidCookie = errors.New("not a session cookie")

// Cookie is a session cookie's value: the session's name and the secret
// whose SHA-256 the record holds. It formats as the name alone; Value
// gives the cookie's value with the secret.
type Cookie struct {
	// Name is the session's name, "s-<ULID>".
	Name   string
	id     ulid.ULID
	secret []byte
}

// NewCookie makes a session's name of time now and a random secret, read
// from r (nil is crypto/rand).
func NewCookie(now time.Time, r io.Reader) (Cookie, error) {
	if r == nil {
		r = rand.Reader
	}
	id, err := ulid.NewFrom(now, r)
	if err != nil {
		return Cookie{}, err
	}
	c := Cookie{Name: NamePrefix + id.String(), id: id, secret: make([]byte, SecretSize)}
	if _, err := io.ReadFull(r, c.secret); err != nil {
		return Cookie{}, fmt.Errorf("session: making a secret: %w", err)
	}
	return c, nil
}

// ParseCookie reads a session cookie's value: "v1." and the session's
// name "s-<ULID>", a dot, and 32 bytes in unpadded base64url. The error
// never repeats the value.
func ParseCookie(value string) (Cookie, error) {
	if len(value) != cookieLen {
		return Cookie{}, fmt.Errorf("%w: %d characters, not %d", errInvalidCookie, len(value), cookieLen)
	}
	version, rest, _ := strings.Cut(value, ".")
	name, secret, ok := strings.Cut(rest, ".")
	if version != cookieVersion || !ok {
		return Cookie{}, fmt.Errorf("%w: not v1.<name>.<secret>", errInvalidCookie)
	}
	id, ok := parseName(name)
	if !ok {
		return Cookie{}, fmt.Errorf("%w: the name is not s-<ULID>", errInvalidCookie)
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(secret)
	if err != nil || len(b) != SecretSize {
		return Cookie{}, fmt.Errorf("%w: the secret is not %d bytes of base64url", errInvalidCookie, SecretSize)
	}
	return Cookie{Name: name, id: id, secret: b}, nil
}

// parseName reads a session's name, "s-<ULID>".
func parseName(name string) (ulid.ULID, bool) {
	s, ok := strings.CutPrefix(name, NamePrefix)
	if !ok {
		return ulid.ULID{}, false
	}
	id, err := ulid.Parse(s)
	return id, err == nil
}

// ValidName says whether name is a session's name meshi makes.
func ValidName(name string) bool {
	_, ok := parseName(name)
	return ok
}

// Value is the cookie's value, secret included: for Set-Cookie only.
func (c Cookie) Value() string {
	return cookieVersion + "." + c.Name + "." + base64.RawURLEncoding.EncodeToString(c.secret)
}

// Verifier is what the session's record holds of the secret: its SHA-256
// in standard base64.
func (c Cookie) Verifier() string {
	sum := sha256.Sum256(c.secret)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Time is when the session's name was made.
func (c Cookie) Time() time.Time { return c.id.Time() }

// String is the session's name, never the secret.
func (c Cookie) String() string { return c.Name }

// GoString is String, for %#v.
func (c Cookie) GoString() string { return c.Name }
