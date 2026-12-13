// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package password hashes and checks the passwords of local users: PHC
// strings of Argon2id (m=19456 KiB, t=2, p=1, OWASP's parameters) or,
// for installations that must use FIPS-approved algorithms,
// PBKDF2-HMAC-SHA256 with 600,000 iterations. A Hasher runs at most 4
// hashes at once; a fifth waits up to 2 seconds, then gets ErrBusy (503
// with Retry-After: 2). The policy checks a new password: its length in
// characters after NFKC, letters and digits, an embedded list of common
// passwords, words of the user's name, and the user's last passwords.
//
// A password never appears in an error, and neither does a hash.
package password

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"

	"github.com/ofzhur/meshi/internal/auth/config"
)

// Keys of a local user's credentials secret that this package reads and
// writes: the password's PHC string, and the earlier ones (PHC lines,
// newest first).
const (
	Key        = "password"
	HistoryKey = "history"
)

// Names of the algorithms in PHC strings; the same as the values of
// hash.algorithm in auth.yaml.
const (
	Argon2id     = config.HashArgon2id
	PBKDF2SHA256 = config.HashPBKDF2SHA256
)

// OWASP's parameters: Argon2id with 19 MiB, 2 passes and one lane;
// PBKDF2-HMAC-SHA256 with 600,000 iterations. Both with a 16-byte salt
// and a 32-byte key.
const (
	DefaultArgon2Memory     = 19456 // KiB
	DefaultArgon2Time       = 2
	DefaultArgon2Threads    = 1
	DefaultPBKDF2Iterations = 600000
	DefaultSaltLength       = 16
	DefaultKeyLength        = 32
)

// The hasher's limits: at most DefaultConcurrency hashes at once (about
// 76 MiB with Argon2id), and a hash waits up to DefaultWait for a slot.
const (
	DefaultConcurrency = 4
	DefaultWait        = 2 * time.Second
)

// RetryAfter is the Retry-After of the 503 answer to ErrBusy.
const RetryAfter = 2 * time.Second

// ErrBusy says that every hash slot stayed taken for the hasher's wait.
// The API answers 503 with Retry-After: 2; nothing was checked.
var ErrBusy = errors.New("password: too many password checks at once")

// ErrMalformed says that a stored hash is not a PHC string this package
// reads: another algorithm, a bad encoding, or parameters out of bounds.
var ErrMalformed = errors.New("password: the stored hash is malformed")

// Bounds of the parameters a PHC string may carry. meshi writes only
// OWASP's parameters; the bounds keep a hash that someone wrote into the
// secret from taking the replica's memory or CPU.
const (
	maxArgon2Memory     = 65536 // KiB, RFC 9106's second choice
	maxArgon2Time       = 16
	maxArgon2Threads    = 16
	maxPBKDF2Iterations = 10000000
	minSaltLength       = 8
	maxSaltLength       = 64
	minKeyLength        = 16
	maxKeyLength        = 64
	maxPHCLength        = 512
)

// argon2Version is the only Argon2 version golang.org/x/crypto computes:
// 1.3, "v=19".
const argon2Version = argon2.Version

// Argon2Params are Argon2id's parameters.
type Argon2Params struct {
	// Memory in KiB.
	Memory uint32
	// Time is the number of passes.
	Time uint32
	// Threads is the number of lanes.
	Threads uint8
}

// PBKDF2Params are PBKDF2-HMAC-SHA256's parameters.
type PBKDF2Params struct {
	Iterations int
}

// PHC is a parsed PHC string:
//
//	$argon2id$v=19$m=19456,t=2,p=1$<salt>$<key>
//	$pbkdf2-sha256$i=600000$<salt>$<key>
//
// Salt and key are in standard base64 without padding.
type PHC struct {
	// Algorithm is Argon2id or PBKDF2SHA256.
	Algorithm string
	// Argon2 is set for Argon2id.
	Argon2 Argon2Params
	// PBKDF2 is set for PBKDF2SHA256.
	PBKDF2 PBKDF2Params
	Salt   []byte
	Key    []byte
}

var b64 = base64.RawStdEncoding.Strict()

// ParsePHC reads a PHC string of Argon2id or PBKDF2-HMAC-SHA256. It
// accepts only the form String writes, so that a string it accepts is
// written back unchanged, and parameters within bounds. The error is
// always ErrMalformed, without the string.
func ParsePHC(s string) (PHC, error) {
	// The base64 decoder skips CR and LF, even strict: a string with
	// them would not be the one String writes.
	if len(s) > maxPHCLength || !strings.HasPrefix(s, "$") || strings.ContainsAny(s, "\r\n") {
		return PHC{}, ErrMalformed
	}
	parts := strings.Split(s[1:], "$")
	var p PHC
	var salt, key string
	switch {
	case parts[0] == Argon2id && len(parts) == 5:
		p.Algorithm = Argon2id
		v, ok := param(parts[1], "v", 0, argon2Version)
		if !ok || v != argon2Version {
			return PHC{}, ErrMalformed
		}
		mtp := strings.Split(parts[2], ",")
		if len(mtp) != 3 {
			return PHC{}, ErrMalformed
		}
		m, okM := param(mtp[0], "m", 1, maxArgon2Memory)
		t, okT := param(mtp[1], "t", 1, maxArgon2Time)
		th, okP := param(mtp[2], "p", 1, maxArgon2Threads)
		if !okM || !okT || !okP || m < 8*th {
			return PHC{}, ErrMalformed
		}
		p.Argon2 = Argon2Params{Memory: uint32(m), Time: uint32(t), Threads: uint8(th)}
		salt, key = parts[3], parts[4]
	case parts[0] == PBKDF2SHA256 && len(parts) == 4:
		p.Algorithm = PBKDF2SHA256
		i, ok := param(parts[1], "i", 1, maxPBKDF2Iterations)
		if !ok {
			return PHC{}, ErrMalformed
		}
		p.PBKDF2 = PBKDF2Params{Iterations: i}
		salt, key = parts[2], parts[3]
	default:
		return PHC{}, ErrMalformed
	}
	var err error
	if p.Salt, err = b64.DecodeString(salt); err != nil || len(p.Salt) < minSaltLength || len(p.Salt) > maxSaltLength {
		return PHC{}, ErrMalformed
	}
	if p.Key, err = b64.DecodeString(key); err != nil || len(p.Key) < minKeyLength || len(p.Key) > maxKeyLength {
		return PHC{}, ErrMalformed
	}
	return p, nil
}

// param reads "name=value", value a decimal from lo to hi without a sign
// or leading zeros.
func param(s, name string, lo, hi int) (int, bool) {
	v, ok := strings.CutPrefix(s, name+"=")
	if !ok || v == "" || len(v) > 10 || (len(v) > 1 && v[0] == '0') {
		return 0, false
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, false
	}
	return n, true
}

// String writes the PHC string.
func (p PHC) String() string {
	switch p.Algorithm {
	case Argon2id:
		return fmt.Sprintf("$%s$v=%d$m=%d,t=%d,p=%d$%s$%s", Argon2id, argon2Version,
			p.Argon2.Memory, p.Argon2.Time, p.Argon2.Threads, b64.EncodeToString(p.Salt), b64.EncodeToString(p.Key))
	case PBKDF2SHA256:
		return fmt.Sprintf("$%s$i=%d$%s$%s", PBKDF2SHA256, p.PBKDF2.Iterations,
			b64.EncodeToString(p.Salt), b64.EncodeToString(p.Key))
	}
	return ""
}

// derive computes the key of secret with p's algorithm, parameters, salt
// and key length.
func (p PHC) derive(secret string) ([]byte, error) {
	switch p.Algorithm {
	case Argon2id:
		return argon2.IDKey([]byte(secret), p.Salt, p.Argon2.Time, p.Argon2.Memory, p.Argon2.Threads, uint32(len(p.Key))), nil
	case PBKDF2SHA256:
		k, err := pbkdf2.Key(sha256.New, secret, p.Salt, p.PBKDF2.Iterations, len(p.Key))
		if err != nil {
			// Only in FIPS 140-only mode, for parameters meshi does not
			// write.
			return nil, ErrMalformed
		}
		return k, nil
	}
	return nil, ErrMalformed
}

// sameParameters says whether a and b hash alike: algorithm, parameters,
// salt and key lengths.
func sameParameters(a, b PHC) bool {
	return a.Algorithm == b.Algorithm && a.Argon2 == b.Argon2 && a.PBKDF2 == b.PBKDF2 &&
		len(a.Salt) == len(b.Salt) && len(a.Key) == len(b.Key)
}

// Normalize is how a password is taken: as Unicode, normalised to NFKC,
// spaces kept, nothing cut off. Hash, Verify and the policy normalise
// alike, so a password typed in another normalisation form is the same
// password.
func Normalize(s string) string { return norm.NFKC.String(s) }

// Options configure a Hasher. The zero value is OWASP's Argon2id with 4
// hashes at once and a 2-second wait.
type Options struct {
	// Algorithm of new hashes: Argon2id ("" too) or PBKDF2SHA256.
	Algorithm string
	// Concurrency is the most hashes at once; DefaultConcurrency when not
	// positive.
	Concurrency int
	// Wait is how long a hash waits for a slot; DefaultWait when not
	// positive.
	Wait time.Duration
	// Argon2 and PBKDF2 replace OWASP's parameters of new hashes, for
	// tests that need fast hashes. auth.yaml cannot set them.
	Argon2 *Argon2Params
	PBKDF2 *PBKDF2Params
}

// Hasher hashes and verifies passwords, and the recovery codes of
// package recovery, at most Concurrency at once. It is safe for
// concurrent use; one per replica.
type Hasher struct {
	// current is the form of new hashes: algorithm and parameters, with a
	// zero salt and key of the lengths new hashes have.
	current PHC
	// dummy has the current parameters and a random salt and key, which
	// no secret matches in practice: VerifyDummy's hash.
	dummy PHC
	sem   chan struct{}
	wait  time.Duration
}

// NewHasher makes a Hasher. It refuses an unknown algorithm and
// parameters out of bounds.
func NewHasher(o Options) (*Hasher, error) {
	cur := PHC{Algorithm: o.Algorithm, Salt: make([]byte, DefaultSaltLength), Key: make([]byte, DefaultKeyLength)}
	switch o.Algorithm {
	case "", Argon2id:
		cur.Algorithm = Argon2id
		cur.Argon2 = Argon2Params{Memory: DefaultArgon2Memory, Time: DefaultArgon2Time, Threads: DefaultArgon2Threads}
		if o.Argon2 != nil {
			cur.Argon2 = *o.Argon2
		}
	case PBKDF2SHA256:
		cur.PBKDF2 = PBKDF2Params{Iterations: DefaultPBKDF2Iterations}
		if o.PBKDF2 != nil {
			cur.PBKDF2 = *o.PBKDF2
		}
	default:
		return nil, fmt.Errorf("password: unknown hash algorithm %q (want %s or %s)", o.Algorithm, Argon2id, PBKDF2SHA256)
	}
	if _, err := ParsePHC(cur.String()); err != nil {
		return nil, errors.New("password: hash parameters out of bounds")
	}
	h := &Hasher{current: cur, wait: o.Wait}
	if h.wait <= 0 {
		h.wait = DefaultWait
	}
	n := o.Concurrency
	if n <= 0 {
		n = DefaultConcurrency
	}
	h.sem = make(chan struct{}, n)
	h.dummy = cur
	h.dummy.Salt = random(DefaultSaltLength)
	h.dummy.Key = random(DefaultKeyLength)
	return h, nil
}

// Algorithm is the algorithm of new hashes.
func (h *Hasher) Algorithm() string { return h.current.Algorithm }

// Hash hashes a secret (normalised to NFKC) with a new random salt and
// returns the PHC string.
func (h *Hasher) Hash(ctx context.Context, secret string) (string, error) {
	p := h.current
	p.Salt = random(len(p.Salt))
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer h.release()
	k, err := p.derive(Normalize(secret))
	if err != nil {
		return "", err
	}
	p.Key = k
	return p.String(), nil
}

// Verify checks a secret (normalised to NFKC) against a PHC string. ok
// says whether it matches; rehash says, with ok, that the hash has other
// parameters or another algorithm than new hashes, and should be
// replaced by Hash of the same secret. A malformed hash is ErrMalformed,
// after a dummy hash so that it takes as long.
func (h *Hasher) Verify(ctx context.Context, encoded, secret string) (ok, rehash bool, err error) {
	p, perr := ParsePHC(encoded)
	if perr != nil {
		if err := h.VerifyDummy(ctx, secret); err != nil {
			return false, false, err
		}
		return false, false, perr
	}
	if err := h.acquire(ctx); err != nil {
		return false, false, err
	}
	defer h.release()
	k, err := p.derive(Normalize(secret))
	if err != nil {
		return false, false, err
	}
	if subtle.ConstantTimeCompare(k, p.Key) != 1 {
		return false, false, nil
	}
	return true, !sameParameters(p, h.current), nil
}

// VerifyDummy checks secret against a hash that nothing matches, with
// the parameters of new hashes, so that a sign-in of an unknown user
// name, a provider user, a locked user or a user without credentials
// takes as long as a wrong password. It returns only ErrBusy or the
// context's error.
func (h *Hasher) VerifyDummy(ctx context.Context, secret string) error {
	if err := h.acquire(ctx); err != nil {
		return err
	}
	defer h.release()
	k, err := h.dummy.derive(Normalize(secret))
	if err == nil {
		subtle.ConstantTimeCompare(k, h.dummy.Key)
	}
	return nil
}

// NeedsRehash says whether a PHC string has other parameters or another
// algorithm than new hashes. A malformed string needs one too.
func (h *Hasher) NeedsRehash(encoded string) bool {
	p, err := ParsePHC(encoded)
	return err != nil || !sameParameters(p, h.current)
}

// MatchesAny says whether secret matches one of the PHC strings, as the
// password history asks: one hash per string until one matches.
// Malformed strings are skipped.
func (h *Hasher) MatchesAny(ctx context.Context, secret string, encoded []string) (bool, error) {
	for _, e := range encoded {
		ok, _, err := h.Verify(ctx, e, secret)
		switch {
		case errors.Is(err, ErrMalformed):
			continue
		case err != nil:
			return false, err
		case ok:
			return true, nil
		}
	}
	return false, nil
}

// acquire takes a hash slot, waiting up to h.wait. A request whose
// context has ended starts no hash.
func (h *Hasher) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case h.sem <- struct{}{}:
		return nil
	default:
	}
	t := time.NewTimer(h.wait)
	defer t.Stop()
	select {
	case h.sem <- struct{}{}:
		return nil
	case <-t.C:
		return ErrBusy
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Hasher) release() { <-h.sem }

// random returns n bytes from crypto/rand, which does not fail.
func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}
