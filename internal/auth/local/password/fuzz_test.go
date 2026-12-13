// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package password

import (
	"context"
	"errors"
	"testing"
)

// FuzzPHC: ParsePHC never panics; a string it accepts is written back
// unchanged, has parameters within bounds, and verifies without error
// when its parameters are cheap enough to compute in a fuzz run; a
// string it refuses is ErrMalformed for Verify too.
func FuzzPHC(f *testing.F) {
	for _, ka := range knownAnswers {
		f.Add(ka.argon2id, ka.password)
		f.Add(ka.pbkdf2, ka.password)
	}
	for _, s := range []string{
		"",
		"$",
		"$argon2id",
		"$argon2id$v=19$m=8,t=1,p=1$c29tZXNhbHQ$c29tZXNhbHRzb21lc2FsdA",
		"$argon2id$v=19$m=64,t=1,p=8$c29tZXNhbHQ$c29tZXNhbHRzb21lc2FsdA",
		"$argon2id$v=19$m=019456,t=2,p=1$c29tZXNhbHQ$c29tZXNhbHRzb21lc2FsdA",
		"$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHQ=$c29tZXNhbHRzb21lc2FsdA",
		"$pbkdf2-sha256$i=1$c29tZXNhbHQ$c29tZXNhbHRzb21lc2FsdA",
		"$pbkdf2-sha256$i=1,l=16$c29tZXNhbHQ$c29tZXNhbHRzb21lc2FsdA",
		"$pbkdf2-sha256$i=99999999999$c29tZXNhbHQ$c29tZXNhbHRzb21lc2FsdA",
		"$2b$12$R9h/cIPz0gi.URNNX3kh2OPST9/PgBkqquzi.Ss7KIUgO2t0jWMUW",
		"$argon2id$v=19$m=10,t=1,p=1$00000000\r000$00000000000000000000000",
	} {
		f.Add(s, "password")
	}
	h, err := NewHasher(Options{Argon2: &Argon2Params{Memory: 8, Time: 1, Threads: 1}})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, s, secret string) {
		p, err := ParsePHC(s)
		if err != nil {
			if !errors.Is(err, ErrMalformed) || err.Error() != ErrMalformed.Error() {
				t.Fatalf("ParsePHC error is not exactly ErrMalformed: %v", err)
			}
			if _, _, err := h.Verify(context.Background(), s, secret); !errors.Is(err, ErrMalformed) {
				t.Fatalf("Verify of a refused string = %v, want ErrMalformed", err)
			}
			return
		}
		if p.String() != s {
			t.Fatalf("round trip: %q became %q", s, p.String())
		}
		switch p.Algorithm {
		case Argon2id:
			a := p.Argon2
			if a.Memory < 8*uint32(a.Threads) || a.Memory > maxArgon2Memory || a.Time < 1 || a.Time > maxArgon2Time || a.Threads < 1 || a.Threads > maxArgon2Threads {
				t.Fatalf("Argon2id parameters out of bounds: %+v", a)
			}
		case PBKDF2SHA256:
			if p.PBKDF2.Iterations < 1 || p.PBKDF2.Iterations > maxPBKDF2Iterations {
				t.Fatalf("PBKDF2 iterations out of bounds: %d", p.PBKDF2.Iterations)
			}
		default:
			t.Fatalf("unknown algorithm %q", p.Algorithm)
		}
		if len(p.Salt) < minSaltLength || len(p.Salt) > maxSaltLength || len(p.Key) < minKeyLength || len(p.Key) > maxKeyLength {
			t.Fatalf("salt %d or key %d bytes out of bounds", len(p.Salt), len(p.Key))
		}
		cheap := (p.Algorithm == Argon2id && uint64(p.Argon2.Memory)*uint64(p.Argon2.Time) <= 1024) ||
			(p.Algorithm == PBKDF2SHA256 && p.PBKDF2.Iterations <= 1000)
		if !cheap {
			return
		}
		ok, rehash, err := h.Verify(context.Background(), s, secret)
		if err != nil {
			t.Fatalf("Verify of an accepted string: %v", err)
		}
		if rehash && !ok {
			t.Fatal("rehash without a match")
		}
		// The key of secret, put into the string, matches.
		k, err := p.derive(Normalize(secret))
		if err != nil {
			t.Fatal(err)
		}
		p.Key = k
		if ok, _, err := h.Verify(context.Background(), p.String(), secret); err != nil || !ok {
			t.Fatalf("a string with the secret's key does not match: %v, %v", ok, err)
		}
	})
}
