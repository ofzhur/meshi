// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package ulid makes the IDs of sessions (s-<ULID>) and keyring keys
// (k-<ULID>): 128 bits, the first 48 the time in milliseconds and the
// other 80 random, written as 26 characters of lower-case Crockford
// base32. The text sorts as the time does, so the newer of two IDs is
// the greater string.
package ulid

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// Len is the length of a ULID's text.
const Len = 26

// alphabet is Crockford's base32, in lower case: no i, l, o or u.
const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// maxTime is the last millisecond 48 bits hold (the year 10889).
const maxTime = 1<<48 - 1

// decoding maps a character to its value; 0xff for characters outside
// the alphabet. Upper case is refused: meshi writes lower case only.
var decoding = func() [256]byte {
	var d [256]byte
	for i := range d {
		d[i] = 0xff
	}
	for i := range len(alphabet) {
		d[alphabet[i]] = byte(i)
	}
	return d
}()

// ULID is a time-ordered random ID.
type ULID [16]byte

// ErrInvalid is the cause of every Parse error.
var ErrInvalid = errors.New("not a ULID")

// New makes a ULID of time t with 80 random bits from crypto/rand.
func New(t time.Time) (ULID, error) { return NewFrom(t, rand.Reader) }

// NewFrom makes a ULID of time t with 80 random bits read from r. A time
// before 1970 or after the year 10889 is an error.
func NewFrom(t time.Time, r io.Reader) (ULID, error) {
	var u ULID
	ms := t.UnixMilli()
	if ms < 0 || ms > maxTime {
		return u, fmt.Errorf("ulid: time %s is out of range", t.UTC().Format(time.RFC3339))
	}
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(ms))
	copy(u[:6], b[2:])
	if _, err := io.ReadFull(r, u[6:]); err != nil {
		return ULID{}, fmt.Errorf("ulid: reading random bits: %w", err)
	}
	return u, nil
}

// Time is the ULID's time, to the millisecond, in UTC.
func (u ULID) Time() time.Time {
	var b [8]byte
	copy(b[2:], u[:6])
	return time.UnixMilli(int64(binary.BigEndian.Uint64(b[:]))).UTC()
}

// String is the ULID's 26 characters.
func (u ULID) String() string {
	var out [Len]byte
	// 130 bits of text for 128 bits of ID: the first character holds the
	// top 3 bits, every other one 5.
	hi := binary.BigEndian.Uint64(u[:8])
	lo := binary.BigEndian.Uint64(u[8:])
	for i := Len - 1; i >= 0; i-- {
		out[i] = alphabet[lo&0x1f]
		lo = lo>>5 | hi<<59
		hi >>= 5
	}
	return string(out[:])
}

// Parse reads the 26 lower-case characters of a ULID. Anything else is
// an error that wraps ErrInvalid; the error does not repeat the text.
func Parse(s string) (ULID, error) {
	if len(s) != Len {
		return ULID{}, fmt.Errorf("%w: %d characters, not %d", ErrInvalid, len(s), Len)
	}
	// The first character holds 3 bits: 7 is the greatest.
	if decoding[s[0]] > 7 {
		return ULID{}, fmt.Errorf("%w: the first character is out of range", ErrInvalid)
	}
	var hi, lo uint64
	for i := range Len {
		v := decoding[s[i]]
		if v == 0xff {
			return ULID{}, fmt.Errorf("%w: a character outside lower-case Crockford base32", ErrInvalid)
		}
		hi = hi<<5 | lo>>59
		lo = lo<<5 | uint64(v)
	}
	var u ULID
	binary.BigEndian.PutUint64(u[:8], hi)
	binary.BigEndian.PutUint64(u[8:], lo)
	return u, nil
}
