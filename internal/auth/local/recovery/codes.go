// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package recovery makes and checks the recovery codes of local users:
// 10 codes, shown once, each an index digit and 15 characters of
// Crockford's base32 (75 bits), as 3-7KQ2M-9TX4H-PDZ8W. Each is stored
// as a password hash under its index (Argon2id, or PBKDF2-HMAC-SHA256
// where hash.algorithm asks for it), so that one attempt costs one hash;
// a used code is replaced by its time of use with a check-and-set write
// on the secret's version, so that it works once across replicas.
//
// A code never appears in an error, and neither does a hash.
package recovery

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/secrets"
)

// Key is the key of a local user's credentials secret that holds the
// codes: one line per index, "<index> <PHC>" or "<index> used <time>".
const Key = "recovery"

// Count is the number of codes a user gets at a time.
const Count = 10

// Length is the number of Crockford base32 characters of a code, after
// its index digit: 75 bits.
const Length = 15

// alphabet is Crockford's base32: digits and upper-case letters without
// I, L, O and U.
const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// maxInput bounds what ParseCode reads: a code with generous spacing.
const maxInput = 64

// ErrInvalidCode says that a code is malformed, unknown or used already.
var ErrInvalidCode = errors.New("recovery: the code is not valid")

// ErrMalformed says that the stored codes cannot be read.
var ErrMalformed = errors.New("recovery: the stored codes are malformed")

// maxConsumeAttempts bounds Consume's check-and-set writes when other
// writes move the secret's version in between.
const maxConsumeAttempts = 3

// Hasher hashes and checks codes: a *password.Hasher, whose slots bound
// the memory of recovery code checks with the passwords'.
type Hasher interface {
	Hash(ctx context.Context, secret string) (string, error)
	Verify(ctx context.Context, encoded, secret string) (ok, rehash bool, err error)
	VerifyDummy(ctx context.Context, secret string) error
}

// Code is a parsed recovery code.
type Code struct {
	// Index selects the stored hash: 0 to Count-1.
	Index int
	// Chars are the Length characters of Crockford base32, upper case.
	Chars string
}

// String writes the code as it is shown: "3-7KQ2M-9TX4H-PDZ8W".
func (c Code) String() string {
	return fmt.Sprintf("%d-%s-%s-%s", c.Index, c.Chars[0:5], c.Chars[5:10], c.Chars[10:15])
}

// secret is what is hashed: the index and the characters, so that a code
// counts only under its own index.
func (c Code) secret() string { return strconv.Itoa(c.Index) + c.Chars }

// ParseCode reads a code as people type it: case, spaces and hyphens
// ignored, and Crockford's look-alikes taken for what they look like (O
// as 0, I and L as 1). ok is false unless an index digit and Length
// characters remain.
func ParseCode(s string) (Code, bool) {
	if len(s) > maxInput {
		return Code{}, false
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '-' || c == ' ' || c == '\t':
			continue
		case c >= 'a' && c <= 'z':
			c -= 'a' - 'A'
		}
		switch c {
		case 'O':
			c = '0'
		case 'I', 'L':
			c = '1'
		}
		if strings.IndexByte(alphabet, c) < 0 {
			return Code{}, false
		}
		b.WriteByte(c)
	}
	n := b.String()
	if len(n) != 1+Length || n[0] < '0' || n[0] > '9' || int(n[0]-'0') >= Count {
		return Code{}, false
	}
	return Code{Index: int(n[0] - '0'), Chars: n[1:]}, true
}

// entry is one index's stored state: a hash, or the time the code was
// used.
type entry struct {
	hash   string
	usedAt time.Time
}

// Set is a user's recovery codes as stored: per index a hash, a time of
// use, or nothing.
type Set struct {
	entries [Count]*entry
}

// Generate makes Count new codes, as they are shown
// ("3-7KQ2M-9TX4H-PDZ8W"), and their Set: one hash each, through h's
// slots. The codes are shown once and never stored.
func Generate(ctx context.Context, h Hasher) ([]string, *Set, error) {
	codes := make([]string, Count)
	s := &Set{}
	for i := range codes {
		c := Code{Index: i, Chars: randomChars(Length)}
		hash, err := h.Hash(ctx, c.secret())
		if err != nil {
			return nil, nil, err
		}
		codes[i] = c.String()
		s.entries[i] = &entry{hash: hash}
	}
	return codes, s, nil
}

// randomChars returns n characters of the alphabet: 32 letters, 5 bits
// of a random byte each, without bias.
func randomChars(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand does not fail
	for i := range b {
		b[i] = alphabet[b[i]&31]
	}
	return string(b)
}

// Parse reads the Key of the credentials secret. An empty value is a set
// without codes.
func Parse(value []byte) (*Set, error) {
	s := &Set{}
	for line := range bytes.SplitSeq(value, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		f := strings.Fields(string(line))
		if len(f) < 2 || len(f[0]) != 1 || f[0][0] < '0' || f[0][0] > '9' {
			return nil, ErrMalformed
		}
		i := int(f[0][0] - '0')
		if i >= Count || s.entries[i] != nil {
			return nil, ErrMalformed
		}
		switch {
		case len(f) == 2:
			if _, err := password.ParsePHC(f[1]); err != nil {
				return nil, ErrMalformed
			}
			s.entries[i] = &entry{hash: f[1]}
		case len(f) == 3 && f[1] == "used":
			t, err := time.Parse(time.RFC3339, f[2])
			if err != nil {
				return nil, ErrMalformed
			}
			s.entries[i] = &entry{usedAt: t}
		default:
			return nil, ErrMalformed
		}
	}
	return s, nil
}

// Encode writes the set as the Key of the credentials secret, by index.
func (s *Set) Encode() []byte {
	var b bytes.Buffer
	for i, e := range s.entries {
		switch {
		case e == nil:
		case e.hash != "":
			fmt.Fprintf(&b, "%d %s\n", i, e.hash)
		default:
			fmt.Fprintf(&b, "%d used %s\n", i, e.usedAt.UTC().Format(time.RFC3339))
		}
	}
	return b.Bytes()
}

// Left is the number of unused codes.
func (s *Set) Left() int {
	n := 0
	for _, e := range s.entries {
		if e != nil && e.hash != "" {
			n++
		}
	}
	return n
}

// Verify checks a code typed by a person. It returns the code's index
// when it matches an unused code. Every attempt costs one hash: a
// malformed code, or one whose index is used or empty, is checked against
// h's dummy hash. err is only h's (password.ErrBusy, the context's); a
// stored hash that cannot be read does not match.
func (s *Set) Verify(ctx context.Context, h Hasher, input string) (index int, ok bool, err error) {
	c, valid := ParseCode(input)
	var e *entry
	if valid {
		e = s.entries[c.Index]
	}
	if e == nil || e.hash == "" {
		return 0, false, h.VerifyDummy(ctx, input)
	}
	ok, _, err = h.Verify(ctx, e.hash, c.secret())
	if errors.Is(err, password.ErrMalformed) {
		return 0, false, nil
	}
	if err != nil || !ok {
		return 0, false, err
	}
	return c.Index, true, nil
}

// Use marks the code of index as used at a time. ErrInvalidCode when it
// is not an unused code.
func (s *Set) Use(index int, at time.Time) error {
	if index < 0 || index >= Count || s.entries[index] == nil || s.entries[index].hash == "" {
		return ErrInvalidCode
	}
	s.entries[index] = &entry{usedAt: at.UTC().Truncate(time.Second)}
	return nil
}

// hashAt is the hash of an unused code at index, "" for none.
func (s *Set) hashAt(index int) string {
	if e := s.entries[index]; e != nil {
		return e.hash
	}
	return ""
}

// Store is what Consume needs of a secrets.Store.
type Store interface {
	Get(ctx context.Context, ref secrets.Ref, version string) (secrets.Meta, map[string][]byte, error)
	Update(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner, ifVersion string) (secrets.Meta, error)
}

// Consume uses a code typed by a person at sign-in: it reads the
// credentials secret ref, checks the code (one hash), and writes the code
// as used with Update on the version it read, keeping the secret's other
// keys. When the version moved in between, it reads again, and writes
// only if the same hash is still unused at the index (a second hash is
// not needed). So of two replicas given one code at once, one succeeds;
// the other gets ErrInvalidCode.
//
// It returns the number of codes left. ErrInvalidCode for a malformed,
// unknown or used code; ErrMalformed when the stored codes cannot be
// read; otherwise the store's errors (ErrUnavailable is 503 at sign-in)
// or h's (password.ErrBusy, the context's).
func Consume(ctx context.Context, st Store, ref secrets.Ref, owner secrets.Owner, h Hasher, input string, now time.Time) (left int, err error) {
	meta, data, err := st.Get(ctx, ref, "")
	if err != nil {
		return 0, err
	}
	set, err := Parse(data[Key])
	if err != nil {
		return 0, err
	}
	index, ok, err := set.Verify(ctx, h, input)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, ErrInvalidCode
	}
	hash := set.hashAt(index)
	for attempt := 1; ; attempt++ {
		if err := set.Use(index, now); err != nil {
			return 0, err
		}
		next := maps.Clone(data)
		next[Key] = set.Encode()
		_, err := st.Update(ctx, ref, next, owner, meta.Version)
		if err == nil {
			return set.Left(), nil
		}
		if !errors.Is(err, secrets.ErrConflict) || attempt == maxConsumeAttempts {
			return 0, err
		}
		if meta, data, err = st.Get(ctx, ref, ""); err != nil {
			return 0, err
		}
		if set, err = Parse(data[Key]); err != nil {
			return 0, err
		}
		if set.hashAt(index) != hash {
			return 0, ErrInvalidCode
		}
	}
}
