// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package keyring

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/session/ulid"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

// t0 is the tests' "now".
var t0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

var ref = secrets.SystemManagedRef(secrets.Kubernetes, secrets.ItemKeyring)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 10})
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *logLines) containing(s string) []string {
	var out []string
	for _, line := range l.all() {
		if strings.Contains(line, s) {
			out = append(out, line)
		}
	}
	return out
}

// env is a memory store and a clock that keyrings (replicas) share.
type env struct {
	store *memory.Store
	clock *fakeClock
}

func newEnv() *env {
	e := &env{store: memory.New(secrets.Kubernetes), clock: &fakeClock{now: t0}}
	e.store.SetClock(e.clock.Now)
	return e
}

// replica is a keyring with its own log and audit trail.
type replica struct {
	*Keyring
	logs *logLines
	rec  *audit.MemoryRecorder
}

func (e *env) replica() *replica {
	r := &replica{logs: &logLines{}, rec: &audit.MemoryRecorder{}}
	r.Keyring = New(Options{Store: e.store, Now: e.clock.Now, Log: r.logs.logger(), Recorder: r.rec})
	return r
}

func (e *env) calls(op string) int {
	n := 0
	for _, c := range e.store.Calls() {
		if c.Op == op {
			n++
		}
	}
	return n
}

// stored returns the ring's entries as the store holds them.
func (e *env) stored(t *testing.T) []entry {
	t.Helper()
	_, data, err := e.store.Get(context.Background(), ref, "")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := decode(data)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func ids(infos []KeyInfo) []string {
	out := make([]string, len(infos))
	for i, k := range infos {
		out[i] = k.ID
	}
	return out
}

func gauge(t testing.TB, g prometheus.Gauge) float64 {
	t.Helper()
	var m dto.Metric
	if err := g.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetGauge().GetValue()
}

func mustLoad(t *testing.T, r *replica) {
	t.Helper()
	if err := r.Load(context.Background()); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

func signingID(t *testing.T, r *replica) string {
	t.Helper()
	id, _, err := r.Signing(SessionMAC)
	if err != nil {
		t.Fatalf("Signing: %v", err)
	}
	return id
}

// futureID is a key ID newer than any key made before at.
func futureID(t *testing.T, at time.Time) string {
	t.Helper()
	u, err := ulid.New(at)
	if err != nil {
		t.Fatal(err)
	}
	return IDPrefix + u.String()
}

func TestSubkeys(t *testing.T) {
	secret := bytes.Repeat([]byte{0x42}, SecretSize)
	seen := map[string]Purpose{}
	for _, p := range Purposes {
		sub, err := Subkey(secret, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(sub) != SubkeySize {
			t.Fatalf("%s: %d bytes", p, len(sub))
		}
		// RFC 5869 by hand: no salt is a salt of 32 zero bytes; one block
		// of output.
		ext := hmac.New(sha256.New, make([]byte, sha256.Size))
		ext.Write(secret)
		exp := hmac.New(sha256.New, ext.Sum(nil))
		exp.Write([]byte("meshi/v1/" + string(p)))
		exp.Write([]byte{1})
		if want := exp.Sum(nil); !bytes.Equal(sub, want) {
			t.Errorf("%s: subkey %x, want HKDF-SHA256 %x", p, sub, want)
		}
		if other, ok := seen[hex.EncodeToString(sub)]; ok {
			t.Errorf("%s and %s have the same subkey", p, other)
		}
		seen[hex.EncodeToString(sub)] = p
		other, _ := Subkey(bytes.Repeat([]byte{0x43}, SecretSize), p)
		if bytes.Equal(sub, other) {
			t.Errorf("%s: two secrets give the same subkey", p)
		}
	}
	if _, _, err := (&Keyring{}).Signing("nonsense"); err == nil {
		t.Error("Signing accepted an unknown purpose")
	}
}

func TestFirstReplicaMakesTheRing(t *testing.T) {
	e := newEnv()
	a, b := e.replica(), e.replica()
	mustLoad(t, a)
	if !a.Ready() {
		t.Fatal("no ring after Load")
	}
	infos := a.Info()
	if len(infos) != 1 || !infos[0].Created.Equal(t0) || !infos[0].NotBefore.Equal(t0) || !ValidID(infos[0].ID) {
		t.Fatalf("Info() = %+v, want one key made and usable at %s", infos, t0)
	}
	if got := e.calls(secrets.OpCreate); got != 1 {
		t.Errorf("%d creates, want 1", got)
	}
	created := a.rec.Named(audit.KeyringCreated)
	if len(created) != 1 || created[0].Details["keyID"] != infos[0].ID || created[0].Actor.Name != "meshi:keyring" {
		t.Errorf("keyring.created events: %+v", created)
	}
	if stored := e.stored(t); len(stored) != 1 || stored[0].ID != infos[0].ID {
		t.Errorf("stored ring %v", stored)
	}
	if gauge(t, staleSeconds) != 0 {
		t.Error("stale seconds not 0 after a good read")
	}

	// The second replica reads the first one's ring.
	mustLoad(t, b)
	if got := e.calls(secrets.OpCreate); got != 1 {
		t.Errorf("%d creates after the second replica, want 1", got)
	}
	if len(b.rec.Named(audit.KeyringCreated)) != 0 {
		t.Error("the second replica recorded keyring.created")
	}
	aid, akey, _ := a.Signing(SessionMAC)
	bid, bkey, _ := b.Signing(SessionMAC)
	if aid != bid || !bytes.Equal(akey, bkey) {
		t.Errorf("replicas sign with %s and %s", aid, bid)
	}

	// Nothing changed: a read asks for the version only.
	gets := e.calls(secrets.OpGet)
	mustLoad(t, b)
	if e.calls(secrets.OpGet) != gets+1 {
		t.Error("a read of an unchanged ring did not use one call")
	}
}

func TestCreateRace(t *testing.T) {
	for i := range 20 {
		e := newEnv()
		a, b := e.replica(), e.replica()
		var wg sync.WaitGroup
		for _, r := range []*replica{a, b} {
			wg.Go(func() {
				if err := r.Load(context.Background()); err != nil {
					t.Errorf("round %d: %v", i, err)
				}
			})
		}
		wg.Wait()
		if got, want := ids(a.Info()), ids(b.Info()); len(got) != 1 || got[0] != want[0] {
			t.Fatalf("round %d: rings %v and %v", i, got, want)
		}
		if n := len(a.rec.Named(audit.KeyringCreated)) + len(b.rec.Named(audit.KeyringCreated)); n != 1 {
			t.Fatalf("round %d: %d keyring.created events", i, n)
		}
	}
}

func TestCreateFindsAnotherReplicasRing(t *testing.T) {
	e := newEnv()
	a, b := e.replica(), e.replica()
	mustLoad(t, a)
	// b reads before a's create lands, then meets a's ring on Create.
	remove := e.store.Inject(memory.Fault{Ref: ref, Ops: []string{secrets.OpGet}, Err: secrets.ErrNotFound, Count: 1})
	defer remove()
	mustLoad(t, b)
	if got, want := ids(b.Info()), ids(a.Info()); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("b holds %v, a %v", got, want)
	}
	if len(b.rec.Named(audit.KeyringCreated)) != 0 {
		t.Error("b recorded keyring.created for a's ring")
	}
	if e.calls(secrets.OpCreate) != 2 {
		t.Errorf("%d creates, want 2 (one refused)", e.calls(secrets.OpCreate))
	}
}

func TestStoreErrorsKeepTheRing(t *testing.T) {
	for _, tt := range []struct {
		name   string
		fail   func(e *env) func()
		want   error
		reason string
	}{
		{"unavailable", func(e *env) func() {
			e.store.SetState(secrets.StateUnavailable)
			return func() { e.store.SetState(secrets.StateAvailable) }
		}, secrets.ErrUnavailable, secrets.StateUnavailable},
		{"sealed", func(e *env) func() {
			e.store.SetState(secrets.StateSealed)
			return func() { e.store.SetState(secrets.StateAvailable) }
		}, secrets.ErrSealed, secrets.StateSealed},
		{"auth", func(e *env) func() {
			e.store.SetState(secrets.StateAuthFailed)
			return func() { e.store.SetState(secrets.StateAvailable) }
		}, secrets.ErrAuth, secrets.StateAuthFailed},
		{"forbidden", func(e *env) func() {
			return e.store.Inject(memory.Fault{Err: secrets.ErrForbidden})
		}, secrets.ErrForbidden, "forbidden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv()
			r := e.replica()
			mustLoad(t, r)
			before := ids(r.Info())
			sid := signingID(t, r)
			restore := tt.fail(e)

			e.clock.Add(30 * time.Second)
			if err := r.Load(context.Background()); !errors.Is(err, tt.want) {
				t.Fatalf("Load = %v, want %v", err, tt.want)
			}
			if !r.Ready() || fmt.Sprint(ids(r.Info())) != fmt.Sprint(before) || signingID(t, r) != sid {
				t.Fatalf("the ring changed: %v, want %v", ids(r.Info()), before)
			}
			if _, err := r.Key(context.Background(), sid, SessionMAC); err != nil {
				t.Errorf("Key of the ring's key: %v", err)
			}
			if got := gauge(t, staleSeconds); got != 30 {
				t.Errorf("stale seconds %v, want 30", got)
			}
			errs := r.logs.containing("cannot read the keyring; keeping the keys in memory")
			events := r.rec.Named(audit.Unavailable)
			if len(errs) != 1 || len(events) != 1 || events[0].Reason != tt.reason || events[0].Outcome != audit.Failure {
				t.Fatalf("%d ERROR lines, events %+v", len(errs), events)
			}

			// Once a minute.
			e.clock.Add(30 * time.Second)
			_ = r.Load(context.Background())
			if len(r.logs.containing("cannot read the keyring")) != 1 || len(r.rec.Named(audit.Unavailable)) != 1 {
				t.Error("complained twice within a minute")
			}
			if got := gauge(t, staleSeconds); got != 60 {
				t.Errorf("stale seconds %v, want 60", got)
			}
			e.clock.Add(31 * time.Second)
			_ = r.Load(context.Background())
			if len(r.logs.containing("cannot read the keyring")) != 2 || len(r.rec.Named(audit.Unavailable)) != 2 {
				t.Error("did not complain again after a minute")
			}

			restore()
			mustLoad(t, r)
			if gauge(t, staleSeconds) != 0 {
				t.Error("stale seconds not 0 after the store answered again")
			}
			if fmt.Sprint(ids(r.Info())) != fmt.Sprint(before) {
				t.Error("the ring changed after the store answered again")
			}
		})
	}
}

func TestFreshStartWithoutStore(t *testing.T) {
	e := newEnv()
	r := e.replica()
	e.store.SetState(secrets.StateUnavailable)
	if err := r.Load(context.Background()); !errors.Is(err, secrets.ErrUnavailable) {
		t.Fatalf("Load = %v", err)
	}
	if r.Ready() {
		t.Fatal("a ring without a store")
	}
	_, _, err := r.Signing(SessionMAC)
	var ae *authz.AuthError
	if !errors.Is(err, ErrUnavailable) || !errors.As(err, &ae) || ae.Status != http.StatusServiceUnavailable ||
		ae.Code != authz.CodeAuthUnavailable || ae.RetryAfter != 30*time.Second {
		t.Fatalf("Signing = %v, want 503 auth_unavailable with Retry-After 30s", err)
	}
	if _, err := r.Key(context.Background(), futureID(t, t0), SessionMAC); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Key = %v, want ErrUnavailable", err)
	}
	if _, ok := r.AuditNameKey(); ok {
		t.Error("an audit name key without a ring")
	}
	if e.calls(secrets.OpCreate) != 0 {
		t.Error("a ring was made while the store did not answer")
	}
	if len(r.logs.containing("no session can be checked or made")) != 1 {
		t.Errorf("logs: %v", r.logs.all())
	}

	e.clock.Add(30 * time.Second)
	e.store.SetState(secrets.StateAvailable)
	mustLoad(t, r)
	if !r.Ready() {
		t.Fatal("no ring once the store answered")
	}
}

func TestDeletedSecretReplacesTheRing(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	a, b := e.replica(), e.replica()
	mustLoad(t, a)
	mustLoad(t, b)
	old := signingID(t, a)

	// kubectl delete secret meshi-auth-keyring
	if err := e.store.Destroy(ctx, ref, secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(30 * time.Second)
	mustLoad(t, a)
	fresh := signingID(t, a)
	if fresh == old || len(a.Info()) != 1 {
		t.Fatalf("ring after deletion: %v", ids(a.Info()))
	}
	if len(a.logs.containing("the keyring is gone")) != 1 || len(a.rec.Named(audit.KeyringCreated)) != 2 {
		t.Errorf("no WARNING or keyring.created for the new ring")
	}
	if _, err := a.Key(ctx, old, SessionMAC); !errors.Is(err, ErrKeyRetired) {
		t.Errorf("Key(old) = %v, want ErrKeyRetired", err)
	}

	// b still holds the old ring; a session signed with the new key makes
	// it read the ring at once.
	if _, err := b.Key(ctx, fresh, SessionMAC); err != nil {
		t.Fatalf("b: Key(fresh) = %v", err)
	}
	if _, err := b.Key(ctx, old, SessionMAC); !errors.Is(err, ErrKeyRetired) {
		t.Errorf("b: Key(old) = %v, want ErrKeyRetired", err)
	}
	if e.calls(secrets.OpCreate) != 2 {
		t.Errorf("%d creates, want 2: b must not make a third ring", e.calls(secrets.OpCreate))
	}
}

func TestDeletedSecretWhileStoreRefusesCreate(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	r := e.replica()
	mustLoad(t, r)
	if err := e.store.Destroy(ctx, ref, secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}
	remove := e.store.Inject(memory.Fault{Ops: []string{secrets.OpCreate}, Err: secrets.ErrUnavailable})
	if err := r.Load(ctx); !errors.Is(err, secrets.ErrUnavailable) {
		t.Fatalf("Load = %v", err)
	}
	// Whoever deleted the ring wanted every session to end: the old ring
	// is not kept.
	if r.Ready() {
		t.Fatal("the deleted ring was kept")
	}
	remove()
	mustLoad(t, r)
	if !r.Ready() {
		t.Fatal("no ring once the store answered")
	}
}

func TestSoftDeletedRing(t *testing.T) {
	e := newEnv()
	r := e.replica()
	mustLoad(t, r)
	old := signingID(t, r)
	e.store.SoftDelete(ref)
	mustLoad(t, r)
	if fresh := signingID(t, r); fresh == old {
		t.Fatal("the ring was not replaced")
	}
	if e.calls(secrets.OpUpdate) != 1 {
		t.Errorf("%d updates, want 1 (a new version over the deleted one)", e.calls(secrets.OpUpdate))
	}
	other := e.replica()
	mustLoad(t, other)
	if signingID(t, other) != signingID(t, r) {
		t.Error("another replica reads another ring")
	}
}

func TestPremadeSecretIsNotUsed(t *testing.T) {
	e := newEnv()
	// Someone made meshi-auth-keyring before meshi did.
	premade, _ := json.Marshal([]entry{{ID: futureID(t, t0), Created: t0, NotBefore: t0, Secret: bytes.Repeat([]byte{1}, SecretSize)}})
	e.store.Put(ref, map[string][]byte{DataKey: premade})
	r := e.replica()
	if err := r.Load(context.Background()); !errors.Is(err, secrets.ErrForbidden) {
		t.Fatalf("Load = %v, want ErrForbidden", err)
	}
	if r.Ready() || e.calls(secrets.OpCreate) != 0 || e.calls(secrets.OpUpdate) != 0 {
		t.Fatal("the pre-made Secret was used or overwritten")
	}
	if len(r.logs.containing(ref.Name)) == 0 {
		t.Error("the ERROR line does not name the Secret")
	}
}

func TestInvalidRingIsNotUsed(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	r := e.replica()
	mustLoad(t, r)
	before := ids(r.Info())
	garbage := "MESHI-LEAK-not-json"
	if _, err := e.store.Update(ctx, ref, map[string][]byte{DataKey: []byte(garbage)}, secrets.AuthOwner, ""); err != nil {
		t.Fatal(err)
	}
	err := r.Load(ctx)
	if !errors.Is(err, errInvalidRing) || strings.Contains(err.Error(), garbage) {
		t.Fatalf("Load = %v", err)
	}
	if fmt.Sprint(ids(r.Info())) != fmt.Sprint(before) {
		t.Error("an invalid ring replaced the one in memory")
	}
	fresh := e.replica()
	if err := fresh.Load(ctx); !errors.Is(err, errInvalidRing) || fresh.Ready() {
		t.Fatalf("a fresh replica: %v, ready %v", err, fresh.Ready())
	}
	if e.calls(secrets.OpCreate) != 1 {
		t.Error("an invalid ring was overwritten with a new one")
	}
	for _, line := range append(r.logs.all(), fresh.logs.all()...) {
		if strings.Contains(line, garbage) {
			t.Errorf("a log line holds the secret's value: %s", line)
		}
	}
}

func TestDecodeRefuses(t *testing.T) {
	leak := []byte("MESHI-LEAK-0123456789abcdef")
	good := entry{ID: futureID(t, t0), Created: t0, NotBefore: t0, Secret: bytes.Repeat([]byte{7}, SecretSize)}
	enc := func(es ...entry) map[string][]byte {
		b, _ := json.Marshal(es)
		return map[string][]byte{DataKey: b}
	}
	withID := good
	withID.ID = "k-NOTAULID"
	short := good
	short.Secret = leak
	noTime := good
	noTime.Created = time.Time{}
	for name, data := range map[string]map[string][]byte{
		"no key":       {"other": []byte("[]")},
		"not JSON":     {DataKey: append([]byte("{"), leak...)},
		"empty":        enc(),
		"bad ID":       enc(withID),
		"twice":        enc(good, good),
		"short secret": enc(short),
		"no time":      enc(noTime),
	} {
		_, err := decode(data)
		if !errors.Is(err, errInvalidRing) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), string(leak)) || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString(leak)) {
			t.Errorf("%s: the error holds the secret: %v", name, err)
		}
	}
	if _, err := decode(enc(good)); err != nil {
		t.Errorf("a valid ring: %v", err)
	}
}

func TestKeyIDs(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	r := e.replica()
	mustLoad(t, r)
	for _, id := range []string{"", "k-", "x-01jf3k9w2q8x7ah4m6bdt5r0zc", "k-01JF3K9W2Q8X7AH4M6BDT5R0ZC", "k-01jf3k9w2q8x7ah4m6bdt5r0z"} {
		if _, err := r.Key(ctx, id, SessionMAC); !errors.Is(err, ErrInvalidKeyID) {
			t.Errorf("Key(%q) = %v, want ErrInvalidKeyID", id, err)
		}
	}
	// Older than the ring's oldest key: retired.
	if _, err := r.Key(ctx, futureID(t, t0.Add(-time.Hour)), SessionMAC); !errors.Is(err, ErrKeyRetired) {
		t.Errorf("an old key: %v, want ErrKeyRetired", err)
	}
	if _, err := r.Key(ctx, signingID(t, r), "nonsense"); err == nil {
		t.Error("Key accepted an unknown purpose")
	}
}

func TestNewerKeyIDRereadsTheRingOnce(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	leader, follower := e.replica(), e.replica()
	mustLoad(t, leader)
	mustLoad(t, follower)

	e.clock.Add(31 * 24 * time.Hour)
	if ok, err := leader.Rotator(0).Rotate(ctx); !ok || err != nil {
		t.Fatalf("Rotate = %v, %v", ok, err)
	}
	infos := leader.Info()
	newest := infos[len(infos)-1].ID

	// The follower has not read the ring since: the new key makes one
	// read.
	gets := e.calls(secrets.OpGet)
	if _, err := follower.Key(ctx, newest, ActivityMAC); err != nil {
		t.Fatalf("Key(newest) = %v", err)
	}
	if got := e.calls(secrets.OpGet) - gets; got != 1 {
		t.Errorf("%d reads, want 1", got)
	}

	// A key nobody has: one read, then 503; another within a second does
	// not read again.
	unknown := futureID(t, e.clock.Now().Add(time.Hour))
	e.clock.Add(2 * time.Second)
	gets = e.calls(secrets.OpGet)
	for range 3 {
		if _, err := follower.Key(ctx, unknown, SessionMAC); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Key(unknown newer) = %v, want ErrUnavailable", err)
		}
	}
	if got := e.calls(secrets.OpGet) - gets; got != 1 {
		t.Errorf("%d reads within a second, want 1", got)
	}
	e.clock.Add(RereadInterval)
	_, _ = follower.Key(ctx, unknown, SessionMAC)
	if got := e.calls(secrets.OpGet) - gets; got != 2 {
		t.Errorf("%d reads after a second, want 2", got)
	}
}

// TestNewerKeyIDRightAfterARead: somebody deletes the ring, and another
// replica makes the new one, right after this replica has read the old one.
// Who signed in on the other one is known here at once all the same.
func TestNewerKeyIDRightAfterARead(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	a, b := e.replica(), e.replica()
	mustLoad(t, a)
	mustLoad(t, b)
	old := signingID(t, a)
	e.clock.Add(DefaultReadInterval)
	mustLoad(t, a)
	if err := e.store.Destroy(ctx, ref, secrets.AuthOwner); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(RereadInterval / 10)
	mustLoad(t, b)
	fresh := signingID(t, b)

	gets := e.calls(secrets.OpGet)
	if _, err := a.Key(ctx, fresh, SessionMAC); err != nil {
		t.Fatalf("Key(fresh) = %v", err)
	}
	if _, err := a.Key(ctx, old, SessionMAC); !errors.Is(err, ErrKeyRetired) {
		t.Errorf("Key(old) = %v, want ErrKeyRetired", err)
	}
	// Keys that nobody has cost no more reads for it: one a second.
	for range 3 {
		if _, err := a.Key(ctx, futureID(t, e.clock.Now().Add(time.Hour)), SessionMAC); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Key(unknown newer) = %v, want ErrUnavailable", err)
		}
	}
	if got := e.calls(secrets.OpGet) - gets; got != 1 {
		t.Errorf("%d reads within a second, want 1", got)
	}
}

func TestRotationAcrossReplicas(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	leader, follower := e.replica(), e.replica()
	rot := leader.Rotator(0)
	mustLoad(t, leader)
	mustLoad(t, follower)
	k1 := signingID(t, leader)

	if ok, err := rot.Rotate(ctx); ok || err != nil {
		t.Fatalf("Rotate of a new ring = %v, %v", ok, err)
	}

	e.clock.Add(30 * 24 * time.Hour)
	if ok, err := rot.Rotate(ctx); !ok || err != nil {
		t.Fatalf("Rotate after 30 days = %v, %v", ok, err)
	}
	if ok, _ := rot.Rotate(ctx); ok {
		t.Fatal("rotated twice")
	}
	infos := leader.Info()
	if len(infos) != 2 {
		t.Fatalf("ring %v", ids(infos))
	}
	k2 := infos[1].ID
	if !infos[1].NotBefore.Equal(e.clock.Now().Add(ActivationDelay)) {
		t.Errorf("notBefore %s, want 90 s from now", infos[1].NotBefore)
	}
	rotated := leader.rec.Named(audit.KeyringRotated)
	if len(rotated) != 1 || rotated[0].Details["keyID"] != k2 || rotated[0].Details["removed"] != "" {
		t.Errorf("keyring.rotated: %+v", rotated)
	}
	if gauge(t, newestKeyAge) != 0 {
		t.Errorf("newest key age %v after a rotation", gauge(t, newestKeyAge))
	}

	// Until notBefore both replicas sign with k1; the follower learns k2
	// at its next read.
	if signingID(t, leader) != k1 {
		t.Error("the leader signs with the new key before its notBefore")
	}
	e.clock.Add(30 * time.Second)
	mustLoad(t, follower)
	if len(follower.Info()) != 2 || signingID(t, follower) != k1 {
		t.Fatalf("follower: ring %v, signs with %s", ids(follower.Info()), signingID(t, follower))
	}
	e.clock.Add(60 * time.Second)
	if signingID(t, leader) != k2 || signingID(t, follower) != k2 {
		t.Fatal("not both replicas sign with the new key after its notBefore")
	}
	// k1 still verifies.
	if _, err := follower.Key(ctx, k1, SessionMAC); err != nil {
		t.Fatalf("Key(k1) = %v", err)
	}

	// Two more rotations: the fourth key retires k1.
	e.clock.Add(30 * 24 * time.Hour)
	if ok, err := rot.Rotate(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e.clock.Add(30 * 24 * time.Hour)
	if ok, err := rot.Rotate(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	infos = leader.Info()
	if len(infos) != MaxKeys || infos[0].ID != k2 {
		t.Fatalf("ring %v, want 3 keys from %s", ids(infos), k2)
	}
	if got := leader.rec.Named(audit.KeyringRotated); got[len(got)-1].Details["removed"] != k1 {
		t.Errorf("the last rotation removed %q, want %s", got[len(got)-1].Details["removed"], k1)
	}
	if _, err := leader.Key(ctx, k1, SessionMAC); !errors.Is(err, ErrKeyRetired) {
		t.Errorf("leader: Key(k1) = %v, want ErrKeyRetired", err)
	}
	mustLoad(t, follower)
	if _, err := follower.Key(ctx, k1, SessionMAC); !errors.Is(err, ErrKeyRetired) {
		t.Errorf("follower: Key(k1) = %v, want ErrKeyRetired", err)
	}
	if stored := e.stored(t); len(stored) != MaxKeys {
		t.Errorf("the store holds %d keys", len(stored))
	}
}

func TestRotationWaitsForTheOldestKey(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	r := e.replica()
	r.SetLimits(time.Hour, 8*time.Hour)
	rot := r.Rotator(0)
	mustLoad(t, r)
	for range 2 {
		e.clock.Add(time.Hour)
		if ok, err := rot.Rotate(ctx); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	k2 := r.Info()[1]
	e.clock.Add(time.Hour)
	for range 2 {
		if ok, err := rot.Rotate(ctx); ok || err != nil {
			t.Fatalf("Rotate = %v, %v; want a wait: the oldest key is in use", ok, err)
		}
		e.clock.Add(time.Minute)
	}
	if n := len(r.logs.containing("keyring rotation waits")); n != 1 {
		t.Errorf("%d lines about the wait, want 1", n)
	}
	e.clock.Add(k2.NotBefore.Add(8 * time.Hour).Sub(e.clock.Now()))
	if ok, err := rot.Rotate(ctx); !ok || err != nil {
		t.Fatalf("Rotate once the oldest key is unused = %v, %v", ok, err)
	}
	if got := r.Info(); len(got) != MaxKeys || got[0].ID != k2.ID {
		t.Errorf("ring %v", ids(got))
	}
}

func TestRotationConflictAndErrors(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	r := e.replica()
	rot := r.Rotator(0)
	// Without a ring there is nothing to rotate, and no call.
	if ok, err := rot.Rotate(ctx); ok || err != nil || len(e.store.Calls()) != 0 {
		t.Fatalf("Rotate without a ring = %v, %v", ok, err)
	}
	mustLoad(t, r)
	e.clock.Add(31 * 24 * time.Hour)

	remove := e.store.Inject(memory.Fault{Ops: []string{secrets.OpUpdate}, Err: secrets.ErrConflict, Count: 1})
	if ok, err := rot.Rotate(ctx); ok || err != nil {
		t.Fatalf("Rotate on a conflict = %v, %v", ok, err)
	}
	remove()

	e.store.SetState(secrets.StateUnavailable)
	if ok, err := rot.Rotate(ctx); ok || !errors.Is(err, secrets.ErrUnavailable) {
		t.Fatalf("Rotate without the store = %v, %v", ok, err)
	}
	if len(r.Info()) != 1 {
		t.Fatal("the ring changed")
	}
	e.store.SetState(secrets.StateAvailable)
	if ok, err := rot.Rotate(ctx); !ok || err != nil {
		t.Fatalf("Rotate = %v, %v", ok, err)
	}

	// Another leader rotated a moment ago: this one sees it in the store
	// and does not add a second key.
	other := e.replica()
	other.SetLimits(time.Hour, 0)
	mustLoad(t, other)
	e.clock.Add(2 * time.Hour)
	otherRot := other.Rotator(0)
	if ok, _ := otherRot.Rotate(ctx); !ok {
		t.Fatal("other: no rotation")
	}
	r.SetLimits(time.Hour, 0)
	if ok, err := rot.Rotate(ctx); ok || err != nil {
		t.Fatalf("a second rotation in the same hour = %v, %v", ok, err)
	}
}

func TestSigningPicksTheNewestUsableKey(t *testing.T) {
	mk := func(id string, notBefore time.Time) entry {
		return entry{ID: id, Created: notBefore, NotBefore: notBefore, Secret: bytes.Repeat([]byte(id[len(id)-1:]), SecretSize)}
	}
	a := mk(futureID(t, t0), t0)
	b := mk(futureID(t, t0.Add(time.Hour)), t0.Add(time.Hour))
	c := mk(futureID(t, t0.Add(2*time.Hour)), t0.Add(2*time.Hour))
	r, err := newRing("1", []entry{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		now  time.Time
		want string
	}{
		{t0.Add(-time.Minute), a.ID}, // none usable yet: the oldest
		{t0, a.ID},
		{t0.Add(time.Hour - time.Second), a.ID},
		{t0.Add(time.Hour), b.ID},
		{t0.Add(3 * time.Hour), c.ID},
	} {
		if got := r.signing(tt.now).id; got != tt.want {
			t.Errorf("at %s: %s, want %s", tt.now, got, tt.want)
		}
	}
}

func TestAuditNameKey(t *testing.T) {
	e := newEnv()
	r := e.replica()
	hasher := audit.NewNameHasher(r)
	if got := hasher.Hash("alice"); got != audit.NameHashUnavailable {
		t.Errorf("without a ring: %s", got)
	}
	mustLoad(t, r)
	key, ok := r.AuditNameKey()
	_, want, _ := r.Signing(AuditName)
	if !ok || !bytes.Equal(key, want) {
		t.Fatal("AuditNameKey is not the signing key's audit-name subkey")
	}
	h := hasher.Hash("alice")
	if !strings.HasPrefix(h, audit.NameHashPrefix) || h == audit.NameHashUnavailable || h != hasher.Hash("alice") || h == hasher.Hash("bob") {
		t.Errorf("Hash = %s", h)
	}
}

func TestRunnables(t *testing.T) {
	e := newEnv()
	r := New(Options{Store: e.store, Now: e.clock.Now, ReadInterval: 5 * time.Millisecond})
	if r.NeedLeaderElection() {
		t.Error("every replica reads the ring")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Start(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !r.Ready() || e.calls(secrets.OpGet) < 3 {
		if time.Now().After(deadline) {
			t.Fatal("Start did not read the ring again")
		}
		time.Sleep(time.Millisecond)
	}

	rec := &audit.MemoryRecorder{}
	r.rec = rec
	rot := r.Rotator(5 * time.Millisecond)
	if !rot.NeedLeaderElection() {
		t.Error("only the leader rotates")
	}
	e.clock.Add(31 * 24 * time.Hour)
	rdone := make(chan error, 1)
	go func() { rdone <- rot.Start(ctx) }()
	for len(rec.Named(audit.KeyringRotated)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the Rotator did not rotate")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	for _, ch := range []chan error{done, rdone} {
		if err := <-ch; err != nil {
			t.Errorf("Start = %v", err)
		}
	}
	if len(rec.Named(audit.KeyringRotated)) != 1 {
		t.Errorf("%d rotations, want 1", len(rec.Named(audit.KeyringRotated)))
	}
}

func TestNoSecretInLogsOrEvents(t *testing.T) {
	ctx := context.Background()
	e := newEnv()
	a, b := e.replica(), e.replica()
	mustLoad(t, a)
	mustLoad(t, b)
	rot := a.Rotator(0)
	for range 4 {
		e.clock.Add(31 * 24 * time.Hour)
		if _, err := rot.Rotate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mustLoad(t, b)
	entries := e.stored(t)
	e.store.SetState(secrets.StateUnavailable)
	_ = b.Load(ctx)
	e.store.SetState(secrets.StateAvailable)
	_ = e.store.Destroy(ctx, ref, secrets.AuthOwner)
	mustLoad(t, b)
	mustLoad(t, a)
	entries = append(entries, e.stored(t)...)

	var secretsSeen [][]byte
	for _, en := range entries {
		secretsSeen = append(secretsSeen, en.Secret)
		for _, p := range Purposes {
			sub, _ := Subkey(en.Secret, p)
			secretsSeen = append(secretsSeen, sub)
		}
		if s := fmt.Sprintf("%v %+v %#v %s", en, en, en, en); strings.Contains(s, base64.StdEncoding.EncodeToString(en.Secret)) {
			t.Errorf("formatting a key shows its secret: %s", s)
		}
	}
	var text []string
	for _, r := range []*replica{a, b} {
		text = append(text, r.logs.all()...)
		for _, ev := range r.rec.Events() {
			j, _ := json.Marshal(ev)
			text = append(text, string(j))
		}
	}
	for _, s := range secretsSeen {
		for _, form := range []string{
			base64.StdEncoding.EncodeToString(s), base64.RawURLEncoding.EncodeToString(s), hex.EncodeToString(s),
		} {
			for _, line := range text {
				if strings.Contains(line, form) {
					t.Errorf("a log line or event holds a secret: %s", line)
				}
			}
		}
	}
}
