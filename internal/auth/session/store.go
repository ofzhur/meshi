// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package session holds meshi's sign-in sessions: the MeshiSession
// records in meshi's namespace, the session cookie that names one and
// carries its secret, the checks of a session on every request, its
// activity, and the sealed login and step cookies.
//
// A session's record holds the SHA-256 of the cookie's secret and an
// HMAC of every other field with a keyring subkey, so a record written
// by anyone but meshi is refused. Sessions end after 15 minutes without
// activity and 8 hours after sign-in (sessions.idleTimeout and
// absoluteTimeout), when the user is disabled, deleted or their
// credentials change, when a local user began one without the second factor
// that is required now, when the token of a token session changes, when
// their key leaves the keyring, and when their record is deleted: on
// every replica at once, through the informer.
package session

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/auth/ratelimit"
	"github.com/ofzhur/meshi/internal/auth/token"
)

const (
	// MaxGroups is the most groups a session keeps.
	MaxGroups = authv1alpha1.MaxGroups
	// MaxGroupLength is the longest group name a session keeps.
	MaxGroupLength = authv1alpha1.MaxGroupLength
	// MaxTokenSessions is the most sessions of one shared token role; a
	// new one ends the oldest.
	MaxTokenSessions = 50
	// maxAddressLength is the CRD's limit of spec.address.
	maxAddressLength = 64
)

// HolderIndex is the field index of sessions by whose they are:
// "user/<MeshiUser UID>" or "token/<role>" (Holder). The store lists a
// user's or a token role's sessions through it; AddIndexes registers it
// with the manager's cache.
const HolderIndex = "auth.meshi.zhurko.de/holder"

// ErrTooManyGroups: a sign-in brought more than MaxGroups groups, or a
// group name longer than MaxGroupLength.
var ErrTooManyGroups = errors.New("too many groups for a session")

// Keys are the keyring's keys, as *keyring.Keyring gives them.
type Keys interface {
	// Signing returns the key to sign with now and its subkey for
	// purpose; keyring.ErrUnavailable without a ring.
	Signing(purpose keyring.Purpose) (keyID string, subkey []byte, err error)
	// Key returns the subkey for purpose of the key keyID:
	// keyring.ErrUnavailable, ErrKeyRetired or ErrInvalidKeyID when it
	// cannot.
	Key(ctx context.Context, keyID string, purpose keyring.Purpose) ([]byte, error)
}

// Tokens give the fingerprints of the shared tokens, as *token.Store
// does.
type Tokens interface {
	// HasFingerprint says whether fingerprint is the keyed one of role's token
	// now. The error is token.ErrUnavailable when it is not that of the token
	// that was read last, and nobody can tell whether it is that of a newer one.
	HasFingerprint(ctx context.Context, role authz.Role, key []byte, fingerprint string) (ok bool, err error)
}

var (
	_ Keys   = (*keyring.Keyring)(nil)
	_ Tokens = (*token.Store)(nil)
)

// Options configure a Store.
type Options struct {
	// Namespace is meshi's own namespace (--system-namespace), where the
	// records are. Required.
	Namespace string
	// Client reads sessions and users from the manager's cache, which
	// watches the auth kinds in Namespace with HolderIndex, and writes
	// them. Required.
	Client client.Client
	// APIReader reads a session the cache does not hold yet, created a
	// moment ago on another replica. Nil makes no live reads.
	APIReader client.Reader
	// Keys are the keyring's. Required.
	Keys Keys
	// Tokens are the shared tokens, for token sessions; nil ends every
	// token session (token_rotated).
	Tokens Tokens
	// Absences are the times in which the store of the records did not answer
	// this replica, each from one time to another. They count as activity for
	// every session that had not ended before (lastActivity). Nil: none.
	Absences func() [][2]time.Time
	// Recorder receives session.created, session.ended and
	// session.mac_invalid; nil records nothing.
	Recorder audit.Recorder
	// Log receives lines about sessions (names, never secrets).
	Log logr.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Rand gives names and secrets; nil is crypto/rand.
	Rand io.Reader
}

// Limits are the settings of auth.yaml's sessions section that new
// sessions get, and what every session of a local user needs now.
type Limits struct {
	// IdleTimeout ends a session without activity.
	IdleTimeout time.Duration
	// AbsoluteTimeout ends a session after sign-in.
	AbsoluteTimeout time.Duration
	// MaxPerUser is the most sessions of one user.
	MaxPerUser int
	// MFARequired ends the sessions of local users that began without a
	// second factor (local.mfa.required), existing ones too.
	MFARequired bool
}

// DefaultLimits are auth.yaml's defaults: 15 minutes, 8 hours, 5.
func DefaultLimits() Limits {
	return Limits{IdleTimeout: config.DefaultIdleTimeout, AbsoluteTimeout: config.DefaultAbsoluteTimeout, MaxPerUser: config.DefaultMaxPerUser}
}

// Store creates, checks and ends sessions. It is safe for concurrent
// use.
type Store struct {
	ns     string
	client client.Client
	api    client.Reader
	keys   Keys
	tokens Tokens
	rec    audit.Recorder
	log    logr.Logger
	now    func() time.Time
	rand   io.Reader
	// absences is Options.Absences.
	absences func() [][2]time.Time

	limits atomic.Pointer[Limits]
	live   *liveReads
	// macWarnings limits the WARNING of records that fail their MAC to
	// one a minute (MACWarningInterval).
	macWarnings ratelimit.LogLimiter

	// activity is the last activity this replica wrote per session, until
	// the cache shows it.
	activityMu sync.Mutex
	activity   map[string]time.Time
}

// NewStore makes a store.
func NewStore(opts Options) *Store {
	s := &Store{
		ns: opts.Namespace, client: opts.Client, api: opts.APIReader, keys: opts.Keys, tokens: opts.Tokens,
		rec: opts.Recorder, log: opts.Log, now: opts.Now, rand: opts.Rand, absences: opts.Absences, activity: map[string]time.Time{},
	}
	if s.absences == nil {
		s.absences = func() [][2]time.Time { return nil }
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.rand == nil {
		s.rand = rand.Reader
	}
	if s.rec == nil {
		s.rec = audit.NopRecorder{}
	}
	if s.log.GetSink() == nil {
		s.log = logr.Discard()
	}
	s.live = newLiveReads(s.now)
	s.SetLimits(DefaultLimits())
	return s
}

// SetLimits sets the limits new sessions get, from auth.yaml. A value
// that is not positive keeps its default. Existing sessions keep the
// idle timeout and the end they were made with; MFARequired holds for them
// too.
func (s *Store) SetLimits(l Limits) {
	d := DefaultLimits()
	if l.IdleTimeout <= 0 {
		l.IdleTimeout = d.IdleTimeout
	}
	if l.AbsoluteTimeout <= 0 {
		l.AbsoluteTimeout = d.AbsoluteTimeout
	}
	if l.MaxPerUser <= 0 {
		l.MaxPerUser = d.MaxPerUser
	}
	s.limits.Store(&l)
}

// Limits returns the limits new sessions get.
func (s *Store) Limits() Limits { return *s.limits.Load() }

// Sealer returns a Sealer with the store's keys and clock.
func (s *Store) Sealer() *Sealer { return NewSealer(s.keys, s.now) }

// Holder is whose a session is, the value of HolderIndex:
// "user/<MeshiUser UID>" or "token/<role>".
func Holder(rec *authv1alpha1.MeshiSession) string {
	if rec.Spec.Kind == authv1alpha1.SessionToken {
		return tokenHolder(authz.Role(rec.Spec.TokenRole))
	}
	if rec.Spec.User == nil {
		return ""
	}
	return userHolder(rec.Spec.User.UID)
}

func userHolder(uid types.UID) string    { return "user/" + string(uid) }
func tokenHolder(role authz.Role) string { return "token/" + string(role) }

// HolderValues is the indexer function of HolderIndex.
func HolderValues(obj client.Object) []string {
	rec, ok := obj.(*authv1alpha1.MeshiSession)
	if !ok {
		return nil
	}
	if h := Holder(rec); h != "" {
		return []string{h}
	}
	return nil
}

// AddIndexes registers HolderIndex with the manager's cache. Call it
// before the cache starts.
func AddIndexes(ctx context.Context, indexer client.FieldIndexer) error {
	return indexer.IndexField(ctx, &authv1alpha1.MeshiSession{}, HolderIndex, HolderValues)
}

// NewSession is what a sign-in gives a session.
type NewSession struct {
	// User is the MeshiUser of a User session: its name, UID and
	// credential generation are recorded.
	User *authv1alpha1.MeshiUser
	// TokenRole is the role of a Token session's shared token; Token is
	// the token typed, of which only a keyed fingerprint is kept.
	TokenRole authz.Role
	Token     string
	// Method is how the person signed in (authv1alpha1.Method*); method
	// token for Token sessions.
	Method string
	// Provider is the identity provider's ID (methods oidc and github).
	Provider string
	// Groups are the provider's groups at sign-in, at most MaxGroups.
	Groups []string
	// MFA says whether a second factor was used.
	MFA bool
	// AuthTime is when the person signed in; zero is now. The session
	// ends AbsoluteTimeout after it.
	AuthTime time.Time
	// Origin is where the sign-in came from: its address is recorded.
	Origin token.Origin
}

// Create makes a session at the end of a sign-in: it ends the holder's
// oldest sessions beyond MaxPerUser - 1 (token roles: MaxTokenSessions -
// 1), makes a name "s-<ULID>" and a 32-byte secret, records the
// secret's SHA-256 and the MAC of the record, and creates it. The cookie
// is the caller's to set, and only after Create succeeded. Without a ring
// it is keyring.ErrUnavailable and nothing is written.
func (s *Store) Create(ctx context.Context, in NewSession) (*Session, Cookie, error) {
	now := s.now()
	spec, holder, err := s.newSpec(in, now)
	if err != nil {
		return nil, Cookie{}, err
	}
	keyID, macKey, err := s.keys.Signing(keyring.SessionMAC)
	if err != nil {
		return nil, Cookie{}, err
	}
	spec.KeyID = keyID
	if spec.Kind == authv1alpha1.SessionToken {
		fpKey, err := s.keys.Key(ctx, keyID, keyring.TokenFingerprint)
		if err != nil {
			return nil, Cookie{}, err
		}
		spec.TokenFingerprint = token.Fingerprint(fpKey, in.Token)
		if current, err := s.tokenCurrent(ctx, in.TokenRole, fpKey, spec.TokenFingerprint); err != nil {
			return nil, Cookie{}, err
		} else if !current {
			return nil, Cookie{}, errors.New("session: the token is not the role's token now")
		}
	}

	limit := s.Limits().MaxPerUser
	if spec.Kind == authv1alpha1.SessionToken {
		limit = MaxTokenSessions
	}
	actor := audit.Actor{Name: in.principalName(), Kind: string(kindOf(spec.Kind)), Method: spec.Method, Provider: spec.Provider}
	if err := s.evict(ctx, holder, spec.CredentialGeneration, limit-1, actor, in.Origin); err != nil {
		return nil, Cookie{}, err
	}

	cookie, err := NewCookie(now, s.rand)
	if err != nil {
		return nil, Cookie{}, err
	}
	spec.Verifier = cookie.Verifier()
	spec.MAC = RecordMAC(macKey, cookie.Name, &spec)
	rec := &authv1alpha1.MeshiSession{
		ObjectMeta: metav1.ObjectMeta{Name: cookie.Name, Namespace: s.ns},
		Spec:       spec,
	}
	if err := s.client.Create(ctx, rec); err != nil {
		return nil, Cookie{}, fmt.Errorf("session: creating %s: %w", cookie.Name, err)
	}
	actor.SessionID = rec.Name
	details := map[string]string{"method": spec.Method, "mfa": fmt.Sprint(spec.MFA)}
	if spec.Provider != "" {
		details["provider"] = spec.Provider
	}
	s.rec.Record(ctx, audit.Event{
		Event: audit.SessionCreated, Outcome: audit.Success,
		Actor: actor, Source: in.Origin.Source(), RequestID: in.Origin.RequestID,
		Target: s.target(rec.Name), Details: details,
	})
	sess := &Session{Record: rec.DeepCopy(), LastActivity: spec.AuthTime.Time}
	if in.User != nil {
		sess.User = in.User.DeepCopy()
	}
	sess.fill()
	return sess, cookie, nil
}

// newSpec checks a sign-in's facts and makes the spec without key,
// verifier and MAC.
func (s *Store) newSpec(in NewSession, now time.Time) (authv1alpha1.MeshiSessionSpec, string, error) {
	l := s.Limits()
	authTime := in.AuthTime
	if authTime.IsZero() || authTime.After(now) {
		authTime = now
	}
	authTime = authTime.UTC().Truncate(time.Second)
	spec := authv1alpha1.MeshiSessionSpec{
		Method:      in.Method,
		Provider:    in.Provider,
		MFA:         in.MFA,
		AuthTime:    metav1.NewTime(authTime),
		ExpiresAt:   metav1.NewTime(authTime.Add(l.AbsoluteTimeout)),
		IdleTimeout: metav1.Duration{Duration: l.IdleTimeout},
		Address:     audit.Truncate(in.Origin.Address, maxAddressLength),
	}
	if len(in.Groups) > MaxGroups {
		return spec, "", fmt.Errorf("%w: %d groups, at most %d", ErrTooManyGroups, len(in.Groups), MaxGroups)
	}
	for _, g := range in.Groups {
		if len(g) > MaxGroupLength {
			return spec, "", fmt.Errorf("%w: a group name of %d bytes, at most %d", ErrTooManyGroups, len(g), MaxGroupLength)
		}
	}
	if len(in.Groups) > 0 {
		spec.Groups = slices.Clone(in.Groups)
	}
	switch {
	case in.User != nil && in.TokenRole == "":
		if in.User.Name == "" || in.User.UID == "" {
			return spec, "", errors.New("session: the user has no name or UID")
		}
		if in.Method == authv1alpha1.MethodToken || in.Method == "" {
			return spec, "", fmt.Errorf("session: a user session cannot have method %q", in.Method)
		}
		spec.Kind = authv1alpha1.SessionUser
		spec.User = &authv1alpha1.UserRef{Name: in.User.Name, UID: in.User.UID}
		spec.CredentialGeneration = in.User.Status.CredentialGeneration
		return spec, userHolder(in.User.UID), nil
	case in.User == nil && in.TokenRole != "":
		if in.TokenRole != authz.RoleAdmin && in.TokenRole != authz.RoleViewer {
			return spec, "", fmt.Errorf("session: %q is not a shared token's role", in.TokenRole)
		}
		if in.Method != authv1alpha1.MethodToken || in.Token == "" || in.Provider != "" || len(in.Groups) > 0 {
			return spec, "", errors.New("session: a token session has method token, a token, and no provider or groups")
		}
		spec.Kind = authv1alpha1.SessionToken
		spec.TokenRole = string(in.TokenRole)
		return spec, tokenHolder(in.TokenRole), nil
	default:
		return spec, "", errors.New("session: a session is a user's or a token role's")
	}
}

func (in NewSession) principalName() string {
	if in.User != nil {
		return authz.UserName(in.User.Name)
	}
	return authz.TokenName(in.TokenRole)
}

func kindOf(k authv1alpha1.SessionKind) authz.Kind {
	if k == authv1alpha1.SessionToken {
		return authz.KindToken
	}
	return authz.KindUser
}

// tokenCurrent says whether fingerprint is role's token's now. The error is
// token.ErrUnavailable when it is not that of the token that was read last,
// and nobody can tell whether it is that of a newer one.
func (s *Store) tokenCurrent(ctx context.Context, role authz.Role, key []byte, fingerprint string) (bool, error) {
	if s.tokens == nil {
		return false, nil
	}
	return s.tokens.HasFingerprint(ctx, role, key, fingerprint)
}

// evict ends the holder's oldest sessions until at most keep are left. Those
// of another credential generation than generation have ended, and take no
// place while their record stays (EndedKept).
func (s *Store) evict(ctx context.Context, holder string, generation int64, keep int, by audit.Actor, origin token.Origin) error {
	recs, err := s.list(ctx, holder)
	if err != nil {
		return err
	}
	recs = slices.DeleteFunc(recs, func(rec authv1alpha1.MeshiSession) bool { return rec.Spec.CredentialGeneration != generation })
	for len(recs) > max(keep, 0) {
		if err := s.End(ctx, &recs[0], authz.ReasonEvicted, by, origin); err != nil {
			return err
		}
		recs = recs[1:]
	}
	return nil
}

// list returns a holder's sessions from the cache, oldest first.
func (s *Store) list(ctx context.Context, holder string) ([]authv1alpha1.MeshiSession, error) {
	var l authv1alpha1.MeshiSessionList
	if err := s.client.List(ctx, &l, client.InNamespace(s.ns), client.MatchingFields{HolderIndex: holder}); err != nil {
		return nil, fmt.Errorf("session: listing the sessions of %s: %w", holder, err)
	}
	sortOldestFirst(l.Items)
	return l.Items, nil
}

func sortOldestFirst(recs []authv1alpha1.MeshiSession) {
	slices.SortFunc(recs, func(a, b authv1alpha1.MeshiSession) int {
		if c := a.Spec.AuthTime.Compare(b.Spec.AuthTime.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
}

// UserSessions returns the sessions of the MeshiUser with uid, from the
// cache, oldest first.
func (s *Store) UserSessions(ctx context.Context, uid types.UID) ([]authv1alpha1.MeshiSession, error) {
	return s.list(ctx, userHolder(uid))
}

// TokenSessions returns the sessions of a shared token role, from the
// cache, oldest first.
func (s *Store) TokenSessions(ctx context.Context, role authz.Role) ([]authv1alpha1.MeshiSession, error) {
	return s.list(ctx, tokenHolder(role))
}

// End deletes a session's record and records session.ended with reason
// (authz.Reason*), by whom and from where. A record that is gone already
// is no error and records nothing.
func (s *Store) End(ctx context.Context, rec *authv1alpha1.MeshiSession, reason string, by audit.Actor, origin token.Origin) error {
	obj := &authv1alpha1.MeshiSession{ObjectMeta: metav1.ObjectMeta{Name: rec.Name, Namespace: s.ns}}
	if err := s.client.Delete(ctx, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("session: ending %s: %w", rec.Name, err)
	}
	s.forgetActivity(rec.Name)
	details := map[string]string{"method": rec.Spec.Method}
	if u := rec.Spec.User; u != nil {
		details["user"] = u.Name
	}
	if rec.Spec.TokenRole != "" {
		details["tokenRole"] = rec.Spec.TokenRole
	}
	s.rec.Record(ctx, audit.Event{
		Event: audit.SessionEnded, Outcome: audit.Success,
		Actor: by, Source: origin.Source(), RequestID: origin.RequestID,
		Target: s.target(rec.Name), Reason: reason, Details: details,
	})
	return nil
}

// EndUser ends every session of the MeshiUser with uid (the user was
// disabled, deleted, or their credentials changed) and returns how many
// it ended.
func (s *Store) EndUser(ctx context.Context, uid types.UID, reason string, by audit.Actor, origin token.Origin) (int, error) {
	recs, err := s.UserSessions(ctx, uid)
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range recs {
		if err := s.End(ctx, &recs[i], reason, by, origin); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (s *Store) target(name string) *audit.Target {
	return &audit.Target{Kind: "MeshiSession", Namespace: s.ns, Name: name}
}

// RecordMAC is a session record's MAC: HMAC-SHA256, with the key's
// session-mac subkey, over the session's name and every field of the
// spec but MAC, in a fixed encoding (each field in order, strings and
// lists with their length, times in Unix seconds), in standard base64.
func RecordMAC(key []byte, name string, spec *authv1alpha1.MeshiSessionSpec) string {
	m := hmac.New(sha256.New, key)
	w := macWriter{m}
	w.str("meshi/v1/session")
	w.str(name)
	w.str(string(spec.Kind))
	if u := spec.User; u != nil {
		w.bool(true)
		w.str(u.Name)
		w.str(string(u.UID))
	} else {
		w.bool(false)
	}
	w.str(spec.TokenRole)
	w.str(spec.TokenFingerprint)
	w.str(spec.Method)
	w.str(spec.Provider)
	w.int(int64(len(spec.Groups)))
	for _, g := range spec.Groups {
		w.str(g)
	}
	w.bool(spec.MFA)
	w.int(spec.AuthTime.Unix())
	w.int(spec.ExpiresAt.Unix())
	w.int(int64(spec.IdleTimeout.Duration))
	w.int(spec.CredentialGeneration)
	w.str(spec.Verifier)
	w.str(spec.KeyID)
	w.str(spec.Address)
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// ActivityMAC is the MAC of a session's last activity: HMAC-SHA256, with
// the key's activity-mac subkey, over the session's name and the time in
// Unix seconds, in standard base64.
func ActivityMAC(key []byte, name string, at time.Time) string {
	m := hmac.New(sha256.New, key)
	w := macWriter{m}
	w.str("meshi/v1/activity")
	w.str(name)
	w.int(at.Unix())
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// macWriter writes fields with their lengths, so that no two different
// records encode the same.
type macWriter struct{ w io.Writer }

func (m macWriter) int(v int64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(v))
	_, _ = m.w.Write(b[:])
}

func (m macWriter) str(s string) {
	m.int(int64(len(s)))
	_, _ = io.WriteString(m.w, s)
}

func (m macWriter) bool(b bool) {
	if b {
		_, _ = m.w.Write([]byte{1})
	} else {
		_, _ = m.w.Write([]byte{0})
	}
}

// macEqual compares a MAC in base64 with the one computed, in constant
// time.
func macEqual(stored, computed string) bool {
	return hmac.Equal([]byte(stored), []byte(computed))
}

// LastTestTTL is how long a test sign-in's result is kept in the
// tester's session.
const LastTestTTL = 15 * time.Minute

// MaxLastTestSize is the most bytes of a test sign-in's result in JSON.
const MaxLastTestSize = 8 << 10

// SetLastTest writes the result of a test sign-in into the tester's
// session (status.lastTest), cut to MaxLastTestSize: groups first, then
// the permissions and the matching bindings, with a warning that says so.
// The new result replaces the old one: it is removed first, since a JSON
// merge patch would keep the old result's fields the new one leaves out
// (a code, permissions in other namespaces).
func (s *Store) SetLastTest(ctx context.Context, name string, result *authv1alpha1.ProviderTestResult) error {
	r := fitLastTest(result.DeepCopy())
	if r == nil {
		return fmt.Errorf("session: the test result does not fit in %d bytes", MaxLastTestSize)
	}
	if err := s.patchStatus(ctx, name, map[string]any{"lastTest": nil}); err != nil {
		return err
	}
	return s.patchStatus(ctx, name, map[string]any{"lastTest": r})
}

// LastTest returns the test sign-in result a session holds, nil when it
// holds none or one older than LastTestTTL.
func (s *Store) LastTest(rec *authv1alpha1.MeshiSession) *authv1alpha1.ProviderTestResult {
	t := rec.Status.LastTest
	if t == nil || !s.now().Before(t.At.Add(LastTestTTL)) {
		return nil
	}
	return t.DeepCopy()
}

// fitLastTest cuts r until its JSON fits MaxLastTestSize; nil when even
// the cut result does not.
func fitLastTest(r *authv1alpha1.ProviderTestResult) *authv1alpha1.ProviderTestResult {
	size := func() int {
		b, _ := json.Marshal(r)
		return len(b)
	}
	if size() <= MaxLastTestSize {
		return r
	}
	const note = "the result was cut to fit 8 KiB"
	if len(r.Warnings) >= 32 {
		r.Warnings = r.Warnings[:31]
	}
	r.Warnings = append(r.Warnings, note)
	for len(r.Groups) > 0 && size() > MaxLastTestSize {
		r.Groups = r.Groups[:len(r.Groups)/2]
	}
	if size() > MaxLastTestSize {
		r.Permissions = nil
	}
	for len(r.Matches) > 0 && size() > MaxLastTestSize {
		r.Matches = r.Matches[:len(r.Matches)/2]
	}
	for i := range r.Checks {
		if size() <= MaxLastTestSize {
			break
		}
		r.Checks[i].Detail = ""
	}
	if size() > MaxLastTestSize {
		return nil
	}
	return r
}

// patchStatus merges fields into a session's status.
func (s *Store) patchStatus(ctx context.Context, name string, status map[string]any) error {
	body, err := json.Marshal(map[string]any{"status": status})
	if err != nil {
		return fmt.Errorf("session: encoding the status of %s: %w", name, err)
	}
	obj := &authv1alpha1.MeshiSession{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.ns}}
	if err := s.client.Status().Patch(ctx, obj, client.RawPatch(types.MergePatchType, body)); err != nil {
		return fmt.Errorf("session: writing the status of %s: %w", name, err)
	}
	return nil
}
