// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"sync"
)

// Signing algorithms of the fake's keys (Options.KeyAlgorithm).
const (
	// RS256 is RSASSA-PKCS1-v1_5 with SHA-256 and a 2048-bit key, what
	// most providers sign with.
	RS256 = "RS256"
	// ES256 is ECDSA with P-256 and SHA-256.
	ES256 = "ES256"
)

// Algorithm faults (Faults.Algorithm).
const (
	// AlgNone sends the ID token unsigned, with "alg": "none".
	AlgNone = "none"
	// AlgHS256PublicKey signs the ID token with HMAC-SHA256, keyed with
	// the PEM of the current public key: the key confusion attack on
	// verifiers that take the algorithm from the token.
	AlgHS256PublicKey = "HS256-public-key"
)

// signingKey is one of the fake's keys.
type signingKey struct {
	kid    string
	alg    string
	signer crypto.Signer
}

// keyPool holds the keys of every fake in the process, generated once:
// an RSA key takes long enough, under the race detector, to slow down
// suites that start a fake per test. Two fakes may sign with the same
// key; their issuers differ.
var keyPool struct {
	mu   sync.Mutex
	keys map[string][]*signingKey
}

// poolKey returns the i-th key of the algorithm, generating it on first
// use.
func poolKey(alg string, i int) (*signingKey, error) {
	keyPool.mu.Lock()
	defer keyPool.mu.Unlock()
	if keyPool.keys == nil {
		keyPool.keys = map[string][]*signingKey{}
	}
	for len(keyPool.keys[alg]) <= i {
		k, err := newSigningKey(alg)
		if err != nil {
			return nil, err
		}
		keyPool.keys[alg] = append(keyPool.keys[alg], k)
	}
	return keyPool.keys[alg][i], nil
}

// keyFor returns the i-th signing key of a fake with opts: a new key of
// its own with OwnKeys, else the pool's.
func keyFor(opts Options, i int) (*signingKey, error) {
	if opts.OwnKeys {
		return newSigningKey(opts.KeyAlgorithm)
	}
	return poolKey(opts.KeyAlgorithm, i)
}

// newSigningKey generates a key; its ID is its RFC 7638 thumbprint.
func newSigningKey(alg string) (*signingKey, error) {
	var signer crypto.Signer
	var err error
	switch alg {
	case RS256:
		signer, err = rsa.GenerateKey(rand.Reader, 2048)
	case ES256:
		signer, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		return nil, fmt.Errorf("key algorithm %q is not RS256 or ES256", alg)
	}
	if err != nil {
		return nil, fmt.Errorf("generating an %s key: %w", alg, err)
	}
	k := &signingKey{alg: alg, signer: signer}
	k.kid, err = thumbprint(k.jwk())
	if err != nil {
		return nil, err
	}
	return k, nil
}

// jwk is the public key as a JSON Web Key with the members RFC 7638
// hashes, in its order.
func (k *signingKey) jwk() map[string]any {
	switch pub := k.signer.Public().(type) {
	case *rsa.PublicKey:
		return map[string]any{
			"e":   b64(big.NewInt(int64(pub.E)).Bytes()),
			"kty": "RSA",
			"n":   b64(pub.N.Bytes()),
		}
	case *ecdsa.PublicKey:
		raw, err := pub.Bytes()
		if err != nil || len(raw) != 65 {
			return nil
		}
		return map[string]any{
			"crv": "P-256",
			"kty": "EC",
			"x":   b64(raw[1:33]),
			"y":   b64(raw[33:]),
		}
	}
	return nil
}

// published is the key as the JWKS lists it.
func (k *signingKey) published() map[string]any {
	j := k.jwk()
	j["kid"] = k.kid
	j["alg"] = k.alg
	j["use"] = "sig"
	return j
}

// thumbprint is the RFC 7638 thumbprint of a JWK: SHA-256 over its
// required members, encoded without spaces in lexical order (which
// encoding/json gives a map).
func thumbprint(jwk map[string]any) (string, error) {
	if jwk == nil {
		return "", fmt.Errorf("the key has no JWK form")
	}
	b, err := json.Marshal(jwk)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return b64(sum[:]), nil
}

// publicPEM is the PEM of the PKIX public key, the HMAC key of
// AlgHS256PublicKey.
func (k *signingKey) publicPEM() ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(k.signer.Public())
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// sign makes a compact JWS of claims: signed with k, or as alg (AlgNone,
// AlgHS256PublicKey) says.
func (k *signingKey) sign(claims map[string]any, alg string) (string, error) {
	header := map[string]any{"typ": "JWT"}
	switch alg {
	case "":
		header["alg"] = k.alg
		header["kid"] = k.kid
	case AlgNone:
		header["alg"] = "none"
	case AlgHS256PublicKey:
		header["alg"] = "HS256"
		header["kid"] = k.kid
	default:
		return "", fmt.Errorf("algorithm fault %q is not %q or %q", alg, AlgNone, AlgHS256PublicKey)
	}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("encoding the claims: %w", err)
	}
	input := b64(hb) + "." + b64(cb)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	switch alg {
	case AlgNone:
	case AlgHS256PublicKey:
		key, err := k.publicPEM()
		if err != nil {
			return "", err
		}
		m := hmac.New(sha256.New, key)
		m.Write([]byte(input))
		sig = m.Sum(nil)
	default:
		switch priv := k.signer.(type) {
		case *rsa.PrivateKey:
			sig, err = rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
		case *ecdsa.PrivateKey:
			var r, s *big.Int
			r, s, err = ecdsa.Sign(rand.Reader, priv, digest[:])
			if err == nil {
				sig = make([]byte, 64)
				r.FillBytes(sig[:32])
				s.FillBytes(sig[32:])
			}
		}
		if err != nil {
			return "", fmt.Errorf("signing: %w", err)
		}
	}
	return input + "." + b64(sig), nil
}

// atHash is the at_hash of an access token: the left half of its SHA-256
// (both key algorithms hash with SHA-256).
func atHash(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return b64(sum[:len(sum)/2])
}

// b64 is base64url without padding, as JOSE writes it.
func b64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}
