// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/auth/keyring"
)

const (
	// SealedMaxAge is the life of the login and step cookies: their
	// Max-Age, and the age Open accepts.
	SealedMaxAge = 10 * time.Minute
	// MaxSealedSize is the most bytes of a sealed cookie's value; a
	// browser keeps 4096 bytes per cookie, name and attributes included.
	MaxSealedSize = 4000
	// sealedSkew is how far in the future a sealed time may be: another
	// replica's clock may be ahead.
	sealedSkew = time.Minute
)

// Errors of Open, besides keyring.ErrUnavailable (503: no ring, or a key
// another replica uses cannot be read).
var (
	// ErrSealedInvalid: the value is not a cookie meshi sealed with this
	// name and purpose, or its key left the ring.
	ErrSealedInvalid = errors.New("the sealed cookie is not valid")
	// ErrSealedExpired: the cookie is older than its maximum age.
	ErrSealedExpired = errors.New("the sealed cookie expired")
)

// Sealer seals and opens the login and step cookies, and the ticket of a
// second factor proved again, which is in no cookie: AES-256-GCM with a
// random nonce (cipher.NewGCMWithRandomNonce), with a subkey of the
// keyring's signing key, the cookie's name as additional data, and the
// time of sealing inside, which Open checks. The value is
// "v1.<key ID>.<base64url of nonce, ciphertext and tag>". The browser
// holds the state of an unfinished sign-in, so a request that is not
// signed in writes nothing on the server.
type Sealer struct {
	keys Keys
	now  func() time.Time
}

// NewSealer makes a sealer with the keyring's keys. now is the clock;
// nil is time.Now.
func NewSealer(keys Keys, now func() time.Time) *Sealer {
	if now == nil {
		now = time.Now
	}
	return &Sealer{keys: keys, now: now}
}

func sealPurpose(p keyring.Purpose) error {
	if p != keyring.LoginSeal && p != keyring.StepSeal && p != keyring.FactorSeal {
		return fmt.Errorf("session: %s is not a sealing purpose", p)
	}
	return nil
}

// Seal encodes v as JSON and seals it for the cookie name, with the
// subkey for purpose (keyring.LoginSeal, keyring.StepSeal or
// keyring.FactorSeal).
// keyring.ErrUnavailable when there is no ring.
func (s *Sealer) Seal(purpose keyring.Purpose, name string, v any) (string, error) {
	if err := sealPurpose(purpose); err != nil {
		return "", err
	}
	payload, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("session: encoding the %s cookie: %w", name, err)
	}
	keyID, sub, err := s.keys.Signing(purpose)
	if err != nil {
		return "", err
	}
	aead, err := newAEAD(sub)
	if err != nil {
		return "", err
	}
	plain := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint64(plain, uint64(s.now().Unix()))
	plain = append(plain, payload...)
	value := cookieVersion + "." + keyID + "." + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, plain, []byte(name)))
	if len(value) > MaxSealedSize {
		return "", fmt.Errorf("session: the %s cookie would hold %d bytes, more than %d", name, len(value), MaxSealedSize)
	}
	return value, nil
}

// Open opens a value Seal made for the cookie name and purpose, decodes
// its JSON into v, and returns when it was sealed. A value older than
// maxAge (SealedMaxAge when not positive) is ErrSealedExpired; any value
// that is not one meshi sealed for this name and purpose, or whose key
// left the ring, is ErrSealedInvalid; keyring.ErrUnavailable when the key
// cannot be read now. The errors never repeat the value.
func (s *Sealer) Open(ctx context.Context, purpose keyring.Purpose, name, value string, maxAge time.Duration, v any) (time.Time, error) {
	if err := sealPurpose(purpose); err != nil {
		return time.Time{}, err
	}
	if maxAge <= 0 {
		maxAge = SealedMaxAge
	}
	if len(value) > MaxSealedSize {
		return time.Time{}, fmt.Errorf("%w: %d bytes", ErrSealedInvalid, len(value))
	}
	version, rest, _ := strings.Cut(value, ".")
	keyID, body, ok := strings.Cut(rest, ".")
	if version != cookieVersion || !ok || !keyring.ValidID(keyID) {
		return time.Time{}, fmt.Errorf("%w: not v1.<key>.<data>", ErrSealedInvalid)
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: the data is not base64url", ErrSealedInvalid)
	}
	sub, err := s.keys.Key(ctx, keyID, purpose)
	if err != nil {
		return time.Time{}, sealKeyError(err)
	}
	aead, err := newAEAD(sub)
	if err != nil {
		return time.Time{}, err
	}
	plain, err := aead.Open(nil, nil, sealed, []byte(name))
	if err != nil || len(plain) < 8 {
		return time.Time{}, fmt.Errorf("%w: it does not open with its key and name", ErrSealedInvalid)
	}
	at := time.Unix(int64(binary.BigEndian.Uint64(plain[:8])), 0).UTC()
	now := s.now()
	switch {
	case at.After(now.Add(sealedSkew)):
		return time.Time{}, fmt.Errorf("%w: sealed in the future", ErrSealedInvalid)
	case !now.Before(at.Add(maxAge)):
		return time.Time{}, fmt.Errorf("%w: sealed at %s", ErrSealedExpired, at.Format(time.RFC3339))
	}
	if err := json.Unmarshal(plain[8:], v); err != nil {
		return time.Time{}, fmt.Errorf("%w: its content does not decode", ErrSealedInvalid)
	}
	return at, nil
}

// sealKeyError maps a keyring error to that of a sealed value.
func sealKeyError(err error) error {
	if errors.Is(err, keyring.ErrUnavailable) {
		return err
	}
	return fmt.Errorf("%w: its key is not in the ring", ErrSealedInvalid)
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	return aead, nil
}
