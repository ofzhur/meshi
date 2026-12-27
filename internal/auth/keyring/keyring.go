// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package keyring holds the session keyring: at most three random keys
// in the secret store (SystemManagedRef("auth/keyring"); in kubernetes
// the Secret meshi-auth-keyring, key "keys"), and the subkeys meshi
// derives from each key per purpose with HKDF-SHA256: the MACs of
// session records and of their activity, the sealed login and step
// cookies, the sealed ticket of a second factor proved again, the
// fingerprints of shared tokens in token sessions, and the hash of names in
// the audit log.
//
// Every replica reads the ring again every 30 seconds when its version
// changed; the first that finds none makes it. The leader adds a key
// every keyRotationInterval (Rotator). Replicas sign and seal with the
// newest key whose notBefore has passed, and verify with any key of the
// ring: a new key's notBefore is 90 seconds after it was made, three
// reading intervals, so every replica knows a key before anyone uses it.
//
// When the store does not answer, the ring stays in memory as last read,
// and nobody is signed out. When the Secret is gone (someone deleted it
// to end every session), the replica makes a new ring, and every session
// ends. A replica that never read a ring answers 503 auth_unavailable to
// everything that needs one (ErrUnavailable), never 401, so the UI keeps
// its session and asks again.
package keyring

import (
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/session/ulid"
	"github.com/ofzhur/meshi/internal/secrets"
)

// Purpose is what a subkey is for. Each key of the ring has one subkey
// per purpose: HKDF-SHA256 of the key's secret with the info
// "meshi/v1/<purpose>".
type Purpose string

const (
	// SessionMAC signs session records (MeshiSession spec.mac).
	SessionMAC Purpose = "session-mac"
	// ActivityMAC signs a session's last activity (status.activityMAC).
	ActivityMAC Purpose = "activity-mac"
	// LoginSeal seals the login cookie of a provider sign-in.
	LoginSeal Purpose = "login-seal"
	// StepSeal seals the step cookie of a local sign-in.
	StepSeal Purpose = "step-seal"
	// TokenFingerprint keys the fingerprint of a shared token in a token
	// session (spec.tokenFingerprint).
	TokenFingerprint Purpose = "token-fingerprint"
	// AuditName keys the hash of names in the audit log.
	AuditName Purpose = "audit-name"
	// PageValue makes the value that only the page of a cookie has, with an
	// http publicURL.
	PageValue Purpose = "page-value"
	// FactorSeal seals the ticket of a person who proved their second factor
	// again.
	FactorSeal Purpose = "factor-seal"
)

// Purposes are every purpose.
var Purposes = []Purpose{SessionMAC, ActivityMAC, LoginSeal, StepSeal, TokenFingerprint, AuditName, PageValue, FactorSeal}

func (p Purpose) index() int { return slices.Index(Purposes, p) }

const (
	// DataKey is the key of the ring in the secret: a JSON list of
	// {id, created, notBefore, secret}.
	DataKey = "keys"
	// MaxKeys is the most keys the ring holds: the oldest leaves when a
	// fourth would be added.
	MaxKeys = 3
	// SecretSize is the bytes of a key's secret.
	SecretSize = 32
	// SubkeySize is the bytes of a subkey: an HMAC-SHA256 key, or an
	// AES-256 key.
	SubkeySize = 32
	// IDPrefix starts a key's ID: "k-" and a ULID.
	IDPrefix = "k-"
	// DefaultReadInterval is how often every replica reads the ring
	// again (when its version changed).
	DefaultReadInterval = 30 * time.Second
	// ActivationDelay is how long after it was made a new key is used:
	// three reading intervals.
	ActivationDelay = 90 * time.Second
	// RereadInterval is how often, at most, a key ID newer than the ring's
	// newest makes a replica read the ring at once. Only these reads count:
	// one of the ReadInterval may have come just before another replica wrote
	// the new key.
	RereadInterval = time.Second
	// complainInterval is how often, at most, a failing read is logged as
	// an ERROR line and recorded as auth.unavailable.
	complainInterval = time.Minute
)

// Errors of Signing and Key. They are *authz.AuthError values, compared
// by pointer (errors.Is); do not change them.
var (
	// ErrUnavailable: there is no ring in memory (the replica started
	// while the store did not answer), or a key another replica uses
	// cannot be read. 503 auth_unavailable with Retry-After, never 401.
	ErrUnavailable = &authz.AuthError{
		Status:     http.StatusServiceUnavailable,
		Code:       authz.CodeAuthUnavailable,
		Message:    "The session keys cannot be read now; try again.",
		RetryAfter: authz.UnavailableRetryAfter,
	}
	// ErrKeyRetired: the key left the ring; what it signed is no longer
	// valid.
	ErrKeyRetired = &authz.AuthError{
		Status:  http.StatusUnauthorized,
		Code:    authz.CodeSessionEnded,
		Reason:  authz.ReasonKeyRetired,
		Message: "You were signed out: the key of your session was retired. Sign in again.",
	}
	// ErrInvalidKeyID: the key ID is not one meshi makes ("k-<ULID>").
	ErrInvalidKeyID = &authz.AuthError{
		Status:  http.StatusUnauthorized,
		Code:    authz.CodeInvalidSession,
		Message: "The session is not valid. Sign in again.",
	}
)

var (
	staleSeconds = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "meshi_auth_keyring_stale_seconds",
		Help: "0 while the keyring is read; otherwise the seconds since the last good read (alert on it: a replica without a keyring serves no sessions).",
	})
	newestKeyAge = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "meshi_auth_keyring_newest_key_age_seconds",
		Help: "Age of the keyring's newest key; it drops when the leader adds a key (every sessions.keyRotationInterval).",
	})
)

func init() {
	metrics.Registry.MustRegister(staleSeconds, newestKeyAge)
}

// entry is a key as the secret holds it.
type entry struct {
	ID        string    `json:"id"`
	Created   time.Time `json:"created"`
	NotBefore time.Time `json:"notBefore"`
	Secret    []byte    `json:"secret"`
}

// String names the key without its secret, should an entry ever be
// formatted.
func (e entry) String() string { return e.ID }

// GoString is String, for %#v.
func (e entry) GoString() string { return e.ID }

// KeyInfo is what may be shown of a key: no secret.
type KeyInfo struct {
	ID        string    `json:"id"`
	Created   time.Time `json:"created"`
	NotBefore time.Time `json:"notBefore"`
}

// key is a key of the ring in memory: its subkeys, not its secret.
type key struct {
	id        string
	created   time.Time
	notBefore time.Time
	sub       [][]byte // by Purpose.index
}

// ring is the keyring as last read.
type ring struct {
	// version is the secret's version the ring was read at.
	version string
	// keys, oldest first (by ID, which sorts by time).
	keys []*key
}

func (r *ring) find(id string) *key {
	for _, k := range r.keys {
		if k.id == id {
			return k
		}
	}
	return nil
}

func (r *ring) newest() *key { return r.keys[len(r.keys)-1] }

// signing is the newest key whose notBefore has passed; the oldest when
// none has (another replica's clock is ahead of this one's).
func (r *ring) signing(now time.Time) *key {
	for i := len(r.keys) - 1; i >= 0; i-- {
		if !now.Before(r.keys[i].notBefore) {
			return r.keys[i]
		}
	}
	return r.keys[0]
}

func (r *ring) ids() []string {
	out := make([]string, len(r.keys))
	for i, k := range r.keys {
		out[i] = k.id
	}
	return out
}

// Options configure a Keyring.
type Options struct {
	// Store holds the ring. Required.
	Store secrets.Store
	// Backend is the backend of the ring's secret; secrets.Kubernetes when
	// empty.
	Backend secrets.Backend
	// ReadInterval is how often Start reads the ring again;
	// DefaultReadInterval when not positive.
	ReadInterval time.Duration
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Rand gives the keys' secrets and IDs; nil is crypto/rand.
	Rand io.Reader
	// Log receives a line when the ring is made, read, changed or rotated
	// (key IDs only), and an ERROR line once a minute while it cannot be
	// read.
	Log logr.Logger
	// Recorder receives keyring.created, keyring.rotated and, once a
	// minute while the ring cannot be read, auth.unavailable; nil records
	// nothing.
	Recorder audit.Recorder
}

// Keyring is the session keyring of one replica. It is safe for
// concurrent use.
type Keyring struct {
	store    secrets.Store
	ref      secrets.Ref
	interval time.Duration
	now      func() time.Time
	rand     io.Reader
	log      logr.Logger
	rec      audit.Recorder
	started  time.Time

	ring atomic.Pointer[ring]

	rotation atomic.Int64 // time.Duration
	absolute atomic.Int64 // time.Duration

	// readMu lets one read of the store at a time change the ring; the
	// fields below it are guarded by it.
	readMu     sync.Mutex
	lastReread time.Time
	lastGood   time.Time
	complained time.Time
}

// New makes a keyring. It holds no ring until Load or Start reads one.
func New(opts Options) *Keyring {
	k := &Keyring{store: opts.Store, interval: opts.ReadInterval, now: opts.Now, rand: opts.Rand, log: opts.Log, rec: opts.Recorder}
	if opts.Backend == "" {
		opts.Backend = secrets.Kubernetes
	}
	k.ref = secrets.SystemManagedRef(opts.Backend, secrets.ItemKeyring)
	if k.interval <= 0 {
		k.interval = DefaultReadInterval
	}
	if k.now == nil {
		k.now = time.Now
	}
	if k.rand == nil {
		k.rand = rand.Reader
	}
	if k.log.GetSink() == nil {
		k.log = logr.Discard()
	}
	if k.rec == nil {
		k.rec = audit.NopRecorder{}
	}
	k.started = k.now()
	k.SetLimits(config.DefaultKeyRotationInterval, config.DefaultAbsoluteTimeout)
	return k
}

var _ audit.NameKey = (*Keyring)(nil)

// SetLimits sets sessions.keyRotationInterval and
// sessions.absoluteTimeout from auth.yaml: how old the newest key gets
// before the leader adds one, and how long a key stays after its
// successor's notBefore. Values that are not positive keep the current
// ones.
func (k *Keyring) SetLimits(rotationInterval, absoluteTimeout time.Duration) {
	if rotationInterval > 0 {
		k.rotation.Store(int64(rotationInterval))
	}
	if absoluteTimeout > 0 {
		k.absolute.Store(int64(absoluteTimeout))
	}
}

func (k *Keyring) limits() (rotation, absolute time.Duration) {
	return time.Duration(k.rotation.Load()), time.Duration(k.absolute.Load())
}

// Ready says whether a ring is in memory.
func (k *Keyring) Ready() bool { return k.ring.Load() != nil }

// Info lists the ring's keys, oldest first, without their secrets; nil
// without a ring.
func (k *Keyring) Info() []KeyInfo {
	r := k.ring.Load()
	if r == nil {
		return nil
	}
	out := make([]KeyInfo, len(r.keys))
	for i, kk := range r.keys {
		out[i] = KeyInfo{ID: kk.id, Created: kk.created, NotBefore: kk.notBefore}
	}
	return out
}

// Signing returns the key to sign or seal with now, the newest whose
// notBefore has passed, and its subkey for purpose. ErrUnavailable when
// there is no ring.
func (k *Keyring) Signing(purpose Purpose) (keyID string, subkey []byte, err error) {
	i := purpose.index()
	if i < 0 {
		return "", nil, fmt.Errorf("keyring: unknown purpose %q", purpose)
	}
	r := k.ring.Load()
	if r == nil {
		return "", nil, ErrUnavailable
	}
	kk := r.signing(k.now())
	return kk.id, kk.sub[i], nil
}

// Key returns the subkey for purpose of the key keyID, to verify or open
// what it signed or sealed. A key ID newer than the ring's newest key
// means another replica rotated, or made a new ring, first: the ring is
// read at once (at most once a second), and a key still unknown is
// ErrUnavailable. A key ID older than the newest that the ring does not
// hold left it: ErrKeyRetired. No ring is ErrUnavailable; a key ID meshi
// does not make is ErrInvalidKeyID.
func (k *Keyring) Key(ctx context.Context, keyID string, purpose Purpose) ([]byte, error) {
	i := purpose.index()
	if i < 0 {
		return nil, fmt.Errorf("keyring: unknown purpose %q", purpose)
	}
	if !ValidID(keyID) {
		return nil, ErrInvalidKeyID
	}
	r := k.ring.Load()
	if r == nil {
		return nil, ErrUnavailable
	}
	if kk := r.find(keyID); kk != nil {
		return kk.sub[i], nil
	}
	if keyID > r.newest().id {
		k.reread(ctx)
		if r = k.ring.Load(); r == nil {
			return nil, ErrUnavailable
		}
		if kk := r.find(keyID); kk != nil {
			return kk.sub[i], nil
		}
		if keyID > r.newest().id {
			return nil, ErrUnavailable
		}
	}
	return nil, ErrKeyRetired
}

// AuditNameKey returns the audit-name subkey of the signing key, for
// audit.NewNameHasher; ok is false without a ring.
func (k *Keyring) AuditNameKey() ([]byte, bool) {
	_, sub, err := k.Signing(AuditName)
	if err != nil {
		return nil, false
	}
	return sub, true
}

// ValidID says whether id is a key ID meshi makes: "k-" and a ULID.
func ValidID(id string) bool {
	s, ok := strings.CutPrefix(id, IDPrefix)
	if !ok {
		return false
	}
	_, err := ulid.Parse(s)
	return err == nil
}

// Start reads the ring at once (making it when there is none) and again
// every ReadInterval, until ctx ends. It runs on every replica.
func (k *Keyring) Start(ctx context.Context) error {
	_ = k.Load(ctx)
	t := time.NewTicker(k.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			_ = k.Load(ctx)
		}
	}
}

// NeedLeaderElection is false: every replica reads the ring.
func (k *Keyring) NeedLeaderElection() bool { return false }

// Load reads the ring from the store when its version changed, once.
// When the store does not answer (ErrUnavailable, ErrSealed, ErrAuth,
// ErrForbidden, or anything else), the ring in memory stays as it is and
// the error is returned. When the secret is gone (ErrNotFound,
// ErrDeleted), the ring in memory is dropped at once and a new one made
// (or the one another replica made first is read).
func (k *Keyring) Load(ctx context.Context) error {
	k.readMu.Lock()
	defer k.readMu.Unlock()
	return k.read(ctx)
}

// reread reads the ring for a key ID it does not hold, unless it did so less
// than RereadInterval ago: a forged cookie can name any key.
func (k *Keyring) reread(ctx context.Context) {
	k.readMu.Lock()
	defer k.readMu.Unlock()
	now := k.now()
	if !k.lastReread.IsZero() && !now.Before(k.lastReread) && now.Sub(k.lastReread) < RereadInterval {
		return
	}
	k.lastReread = now
	_ = k.read(ctx)
}

// read is Load; the caller holds readMu.
func (k *Keyring) read(ctx context.Context) error {
	now := k.now()
	cur := k.ring.Load()
	known := ""
	if cur != nil {
		known = cur.version
	}
	meta, data, err := secrets.ReadIfChanged(ctx, k.store, k.ref, known)
	switch {
	case err == nil && data == nil && cur != nil:
		k.good(now, cur)
		return nil
	case err == nil:
		entries, derr := decode(data)
		if derr != nil {
			k.complain(ctx, now, derr, "invalid", meta.Location)
			return derr
		}
		r, derr := newRing(meta.Version, entries)
		if derr != nil {
			k.complain(ctx, now, derr, "invalid", meta.Location)
			return derr
		}
		k.ring.Store(r)
		k.good(now, r)
		switch {
		case cur == nil:
			k.log.Info("keyring read", "secret", meta.Location, "keys", r.ids())
		case !slices.Equal(cur.ids(), r.ids()):
			k.log.Info("keyring changed", "secret", meta.Location, "keys", r.ids())
		}
		return nil
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, secrets.ErrDeleted):
		if cur != nil {
			k.ring.Store(nil)
			k.log.Info("WARNING: the keyring is gone; every session signed with its keys ends; making a new keyring",
				"secret", location(meta, k.ref), "keys", cur.ids())
		}
		return k.create(ctx, now, meta, errors.Is(err, secrets.ErrDeleted))
	default:
		k.complain(ctx, now, err, reasonOf(err), location(meta, k.ref))
		return err
	}
}

// create makes a ring of one key, usable at once. A secret whose current
// version is deleted (vault) gets a new version instead. When another
// replica made the ring first, create reads that one.
func (k *Keyring) create(ctx context.Context, now time.Time, old secrets.Meta, deleted bool) error {
	e, err := k.newEntry(now, now)
	if err != nil {
		k.complain(ctx, now, err, "invalid", location(old, k.ref))
		return err
	}
	data, err := encode([]entry{e})
	if err != nil {
		return err
	}
	var meta secrets.Meta
	if deleted {
		meta, err = k.store.Update(ctx, k.ref, data, secrets.AuthOwner, old.Version)
	} else {
		meta, err = k.store.Create(ctx, k.ref, data, secrets.AuthOwner)
	}
	switch {
	case err == nil:
		r, rerr := newRing(meta.Version, []entry{e})
		if rerr != nil {
			return rerr
		}
		k.ring.Store(r)
		k.good(now, r)
		k.log.Info("keyring made", "secret", meta.Location, "keys", r.ids())
		k.rec.Record(ctx, audit.Event{
			Event:   audit.KeyringCreated,
			Outcome: audit.Success,
			Actor:   audit.SystemActor("keyring"),
			Target:  k.target(),
			Details: map[string]string{"keyID": e.ID, "location": meta.Location},
		})
		return nil
	case errors.Is(err, secrets.ErrExists), errors.Is(err, secrets.ErrConflict):
		// Another replica was first. The store checks that the secret is
		// meshi's keyring before it returns it.
		meta, data, err = k.store.Get(ctx, k.ref, "")
		if err != nil {
			k.complain(ctx, now, err, reasonOf(err), location(meta, k.ref))
			return err
		}
		entries, derr := decode(data)
		if derr != nil {
			k.complain(ctx, now, derr, "invalid", meta.Location)
			return derr
		}
		r, derr := newRing(meta.Version, entries)
		if derr != nil {
			k.complain(ctx, now, derr, "invalid", meta.Location)
			return derr
		}
		k.ring.Store(r)
		k.good(now, r)
		k.log.Info("keyring read", "secret", meta.Location, "keys", r.ids())
		return nil
	default:
		k.complain(ctx, now, err, reasonOf(err), location(meta, k.ref))
		return err
	}
}

// newEntry makes a key with a random secret.
func (k *Keyring) newEntry(created, notBefore time.Time) (entry, error) {
	id, err := ulid.NewFrom(created, k.rand)
	if err != nil {
		return entry{}, fmt.Errorf("keyring: making a key ID: %w", err)
	}
	e := entry{ID: IDPrefix + id.String(), Created: created.UTC(), NotBefore: notBefore.UTC(), Secret: make([]byte, SecretSize)}
	if _, err := io.ReadFull(k.rand, e.Secret); err != nil {
		return entry{}, fmt.Errorf("keyring: making a key: %w", err)
	}
	return e, nil
}

// good records a successful read; the caller holds readMu.
func (k *Keyring) good(now time.Time, r *ring) {
	k.lastGood = now
	k.complained = time.Time{}
	staleSeconds.Set(0)
	newestKeyAge.Set(max(now.Sub(r.newest().created).Seconds(), 0))
}

// complain records a failed read: the ring stays; an ERROR line and
// auth.unavailable once a minute; the stale metric grows. The caller
// holds readMu.
func (k *Keyring) complain(ctx context.Context, now time.Time, err error, reason, where string) {
	since := k.lastGood
	if since.IsZero() {
		since = k.started
	}
	staleSeconds.Set(max(now.Sub(since).Seconds(), 0))
	if !k.complained.IsZero() && now.Sub(k.complained) < complainInterval && !now.Before(k.complained) {
		return
	}
	k.complained = now
	kept := k.ring.Load() != nil
	msg := "cannot read the keyring; no session can be checked or made on this replica until it can"
	if kept {
		msg = "cannot read the keyring; keeping the keys in memory"
	}
	k.log.Error(err, msg, "secret", where, "lastRead", formatTime(k.lastGood))
	k.rec.Record(ctx, audit.Event{
		Event:   audit.Unavailable,
		Outcome: audit.Failure,
		Actor:   audit.SystemActor("keyring"),
		Target:  k.target(),
		Reason:  reason,
		Details: map[string]string{"error": err.Error(), "keptInMemory": fmt.Sprint(kept)},
	})
}

func (k *Keyring) target() *audit.Target {
	return &audit.Target{Kind: "Secret", Name: k.ref.Name}
}

// reasonOf names the cause of a store error for auth.unavailable.
func reasonOf(err error) string {
	for _, c := range []struct {
		err    error
		reason string
	}{
		{secrets.ErrUnavailable, secrets.StateUnavailable},
		{secrets.ErrSealed, secrets.StateSealed},
		{secrets.ErrAuth, secrets.StateAuthFailed},
		{secrets.ErrForbidden, "forbidden"},
		{secrets.ErrNotConfigured, secrets.StateNotConfigured},
		{secrets.ErrInvalid, "invalid"},
		{secrets.ErrConflict, "conflict"},
		{secrets.ErrNotManaged, "not_managed"},
	} {
		if errors.Is(err, c.err) {
			return c.reason
		}
	}
	return "error"
}

func location(m secrets.Meta, ref secrets.Ref) string {
	if m.Location != "" {
		return m.Location
	}
	return ref.Name
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format(time.RFC3339)
}

// errInvalidRing is the cause of every error of decode and newRing. The
// errors never hold a key's secret, nor any text of the secret's value.
var errInvalidRing = errors.New("the keyring is not valid")

// decode reads the ring's secret.
func decode(data map[string][]byte) ([]entry, error) {
	raw, ok := data[DataKey]
	if !ok {
		return nil, fmt.Errorf("%w: it has no key %q", errInvalidRing, DataKey)
	}
	var entries []entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		// The JSON error may quote the value: it is not repeated.
		return nil, fmt.Errorf("%w: the key %q is not a JSON list of keys", errInvalidRing, DataKey)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: it holds no key", errInvalidRing)
	}
	seen := map[string]bool{}
	for i, e := range entries {
		switch {
		case !ValidID(e.ID):
			return nil, fmt.Errorf("%w: key %d has no ID of the form k-<ULID>", errInvalidRing, i)
		case seen[e.ID]:
			return nil, fmt.Errorf("%w: key %s appears twice", errInvalidRing, e.ID)
		case len(e.Secret) != SecretSize:
			return nil, fmt.Errorf("%w: key %s has a secret of %d bytes, not %d", errInvalidRing, e.ID, len(e.Secret), SecretSize)
		case e.Created.IsZero() || e.NotBefore.IsZero():
			return nil, fmt.Errorf("%w: key %s has no created or notBefore time", errInvalidRing, e.ID)
		}
		seen[e.ID] = true
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.ID, b.ID) })
	return entries, nil
}

// encode writes the ring's secret.
func encode(entries []entry) (map[string][]byte, error) {
	b, err := json.Marshal(entries)
	if err != nil {
		return nil, fmt.Errorf("keyring: encoding the keys: %w", errInvalidRing)
	}
	return map[string][]byte{DataKey: b}, nil
}

// newRing derives the subkeys of entries (sorted, valid).
func newRing(version string, entries []entry) (*ring, error) {
	r := &ring{version: version, keys: make([]*key, len(entries))}
	for i, e := range entries {
		kk := &key{id: e.ID, created: e.Created, notBefore: e.NotBefore, sub: make([][]byte, len(Purposes))}
		for j, p := range Purposes {
			sub, err := Subkey(e.Secret, p)
			if err != nil {
				return nil, fmt.Errorf("%w: deriving a subkey of key %s", errInvalidRing, e.ID)
			}
			kk.sub[j] = sub
		}
		r.keys[i] = kk
	}
	return r, nil
}

// Subkey derives the subkey of a key's secret for purpose: HKDF-SHA256
// with no salt and the info "meshi/v1/<purpose>", 32 bytes.
func Subkey(secret []byte, purpose Purpose) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, "meshi/v1/"+string(purpose), SubkeySize)
}
