// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/keyring"
)

// A page value belongs to one cookie, and is known to the page that got the
// cookie only: with an http publicURL a browser sends meshi's cookies to every
// program of the machine, whatever its port, but the value to meshi alone.
// It is an HMAC of what names the cookie, with a subkey of the key that
// signed or sealed it. So nothing is stored, every replica can check it, and
// whoever has the cookie, or reads the session's record, cannot make it.

// What a page value belongs to.
const (
	pageOfSession = "session"
	pageOfStep    = "step"
)

func pageValue(key []byte, kind string, parts ...string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(kind))
	for _, p := range parts {
		m.Write([]byte{0})
		m.Write([]byte(p))
	}
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// SamePageValue compares a page value a request brought with the right one,
// in constant time.
func SamePageValue(got, want string) bool {
	return want != "" && hmac.Equal([]byte(got), []byte(want))
}

// PageValue is the page value of the session of rec, a record that passed
// Check or that Create returned.
func (s *Store) PageValue(ctx context.Context, rec *authv1alpha1.MeshiSession) (string, error) {
	key, err := s.keys.Key(ctx, rec.Spec.KeyID, keyring.PageValue)
	if err != nil {
		return "", keyError(err)
	}
	return pageValue(key, pageOfSession, rec.Name, rec.Spec.Verifier), nil
}

// PageValue is the page value of a sealed cookie's value. The error is
// ErrSealedInvalid for a value no key of the ring sealed, and
// keyring.ErrUnavailable when the key cannot be read now.
func (s *Sealer) PageValue(ctx context.Context, value string) (string, error) {
	version, rest, _ := strings.Cut(value, ".")
	keyID, _, ok := strings.Cut(rest, ".")
	if version != cookieVersion || !ok || !keyring.ValidID(keyID) {
		return "", fmt.Errorf("%w: not v1.<key>.<data>", ErrSealedInvalid)
	}
	key, err := s.keys.Key(ctx, keyID, keyring.PageValue)
	if err != nil {
		return "", sealKeyError(err)
	}
	return pageValue(key, pageOfStep, value), nil
}
