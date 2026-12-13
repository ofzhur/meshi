// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// NameHashPrefix starts every name hash: "hmac:" and 16 hex digits.
const NameHashPrefix = "hmac:"

// NameHashUnavailable stands for a name when no key is in memory (no
// keyring yet): nothing of the name is recorded.
const NameHashUnavailable = NameHashPrefix + "unavailable"

// nameHashBytes is the length of a name hash: 8 bytes, 16 hex digits.
const nameHashBytes = 8

// NameKey gives the key of the name hash: the keyring's audit-name
// subkey. ok is false when no keyring is in memory.
type NameKey interface {
	AuditNameKey() (key []byte, ok bool)
}

// NameKeyFunc is a function that is a NameKey.
type NameKeyFunc func() ([]byte, bool)

// AuditNameKey calls f.
func (f NameKeyFunc) AuditNameKey() ([]byte, bool) { return f() }

// NameHasher records names that must not appear in the audit log as they
// are, such as an unknown user name typed at a failed sign-in (which may
// be a password typed into the wrong field) or a provider's subject of a
// person without access: as "hmac:<16 hex digits>", an HMAC-SHA256 with
// the keyring's audit-name subkey. The hash cannot be reversed from the
// log alone, and is the same for one name while the key lives, so
// attempts on one name can be followed.
type NameHasher struct {
	key NameKey
}

// NewNameHasher makes a hasher with the key of k.
func NewNameHasher(k NameKey) *NameHasher { return &NameHasher{key: k} }

// Hash returns the hash of name, in Unicode normalization form NFKC;
// NameHashUnavailable when there is no key.
func (h *NameHasher) Hash(name string) string { return h.hash(authz.Normalize(name)) }

// HashSubject returns the hash of a provider's subject as it is, without
// NFKC: a subject is opaque, and two subjects that differ only in
// fullwidth letters are two people. NameHashUnavailable when there is no
// key.
func (h *NameHasher) HashSubject(subject string) string { return h.hash(subject) }

func (h *NameHasher) hash(s string) string {
	if h == nil || h.key == nil {
		return NameHashUnavailable
	}
	key, ok := h.key.AuditNameKey()
	if !ok || len(key) == 0 {
		return NameHashUnavailable
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return NameHashPrefix + hex.EncodeToString(m.Sum(nil)[:nameHashBytes])
}
