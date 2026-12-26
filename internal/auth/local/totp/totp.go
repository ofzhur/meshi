// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package totp is RFC 6238 as authenticator apps use it: HMAC-SHA1, 6
// digits, 30-second steps, a 20-byte random seed, and one step of drift
// either way. Verify takes a code only for a step later than the last one
// accepted; the caller records the step it returns (status.mfa.lastStep,
// written with the object's resourceVersion), so that a code works once
// even across replicas.
//
// A seed or a code never appears in an error.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // RFC 6238 as authenticator apps compute it
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Key is the key of a local user's credentials secret that holds the
// seed, in base32.
const Key = "totp"

// The parameters, fixed: what every authenticator app computes.
const (
	// Digits of a code.
	Digits = 6
	// Period is the length of a step.
	Period = 30 * time.Second
	// SeedSize is the seed's length in bytes (160 bits, RFC 4226's
	// recommendation).
	SeedSize = 20
	// Skew is how many steps before and after the current one a code may
	// be for.
	Skew = 1
)

// Values of the otpauth URI's parameters.
const (
	algorithm = "SHA1"
)

// ErrMalformedSeed says that a stored seed is not base32 of SeedSize
// bytes.
var ErrMalformedSeed = errors.New("totp: the stored seed is malformed")

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSeed makes a random seed of SeedSize bytes.
func NewSeed() []byte {
	b := make([]byte, SeedSize)
	_, _ = rand.Read(b) // crypto/rand does not fail
	return b
}

// EncodeSeed writes a seed as the credentials secret keeps it and the UI
// shows it: base32, upper case, without padding (32 characters).
func EncodeSeed(seed []byte) string { return b32.EncodeToString(seed) }

// DecodeSeed reads a seed EncodeSeed wrote. Lower case, spaces and
// padding are accepted, as people copy seeds; anything else, or a seed of
// another length, is ErrMalformedSeed.
func DecodeSeed(s string) ([]byte, error) {
	s = strings.ToUpper(strings.TrimRight(strings.ReplaceAll(s, " ", ""), "="))
	seed, err := b32.DecodeString(s)
	// The decoder takes a stray character at the end, or other bits after
	// the last byte; only the form EncodeSeed writes is a seed.
	if err != nil || len(seed) != SeedSize || b32.EncodeToString(seed) != s {
		return nil, ErrMalformedSeed
	}
	return seed, nil
}

// StepAt is the step of t: the number of whole periods since the Unix
// epoch.
func StepAt(t time.Time) int64 {
	return floorDiv(t.Unix(), int64(Period/time.Second))
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// CodeAt is the code of a step: Digits decimal digits, leading zeros
// kept.
func CodeAt(seed []byte, step int64) string {
	return hotp(seed, uint64(step), Digits)
}

// hotp is RFC 4226's HOTP with HMAC-SHA1: the dynamic truncation of the
// counter's HMAC, modulo 10^digits.
func hotp(seed []byte, counter uint64, digits int) string {
	mac := hmac.New(sha1.New, seed)
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], counter)
	mac.Write(c[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, bin%mod)
}

// NormalizeCode takes a code as people type it: digits, with spaces or a
// hyphen between groups ("123 456"). ok is false unless Digits digits
// remain.
func NormalizeCode(s string) (code string, ok bool) {
	if len(s) > 2*Digits+8 {
		return "", false
	}
	var b strings.Builder
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			b.WriteRune(c)
		case c == ' ' || c == '-' || c == '\t':
		default:
			return "", false
		}
	}
	if b.Len() != Digits {
		return "", false
	}
	return b.String(), true
}

// Verify checks a code against the steps from Skew before now to Skew
// after it, and accepts it only for a step later than lastStep, the step
// of the last code accepted (0 for none). It returns the step to record.
// Every step of the window is computed and compared in constant time,
// whatever matches.
func Verify(seed []byte, code string, now time.Time, lastStep int64) (step int64, ok bool) {
	c, valid := NormalizeCode(code)
	cur := StepAt(now)
	for s := cur - Skew; s <= cur+Skew; s++ {
		match := subtle.ConstantTimeCompare([]byte(CodeAt(seed, s)), []byte(c)) == 1
		if valid && match && s > lastStep && s > step {
			step, ok = s, true
		}
	}
	if !ok {
		return 0, false
	}
	return step, true
}

// MaxOff is how far from now OffBy looks for the time of a code.
const MaxOff = 10 * time.Minute

// OffBy says for which time code would be right, of a code that Verify does not
// take now: off is how far from now that is, in whole periods, below 0 for the
// past, and the nearest one of several. ok is false when there is none within
// MaxOff. It is for the first code of an app whose seed was just shown, and only
// for a message: one code in about 26,000 is right for such a time by chance,
// and whoever guesses learns when. The caller limits the tries.
func OffBy(seed []byte, code string, now time.Time) (off time.Duration, ok bool) {
	c, valid := NormalizeCode(code)
	cur := StepAt(now)
	for d := int64(MaxOff / Period); d > Skew; d-- {
		for _, n := range [...]int64{d, -d} {
			match := subtle.ConstantTimeCompare([]byte(CodeAt(seed, cur+n)), []byte(c)) == 1
			if valid && match {
				off, ok = time.Duration(n)*Period, true
			}
		}
	}
	return off, ok
}

// URI is the otpauth URI an authenticator app reads from the QR code:
//
//	otpauth://totp/<issuer>:<account>?secret=<seed>&issuer=<issuer>&algorithm=SHA1&digits=6&period=30
//
// issuer and account are percent-encoded, a colon in either too.
func URI(issuer, account string, seed []byte) string {
	return fmt.Sprintf("otpauth://totp/%s:%s?secret=%s&issuer=%s&algorithm=%s&digits=%d&period=%d",
		escape(issuer), escape(account), EncodeSeed(seed), escape(issuer), algorithm, Digits, int(Period/time.Second))
}

// escape percent-encodes everything but RFC 3986's unreserved
// characters, so that a space is %20 (not +) and a colon is %3A in the
// label and the query alike.
func escape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}
