// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package recovery

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/local/password"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

// fastHasher hashes with the smallest Argon2id parameters, for tests.
func fastHasher(t testing.TB, o password.Options) *password.Hasher {
	t.Helper()
	o.Argon2 = &password.Argon2Params{Memory: 8, Time: 1, Threads: 1}
	h, err := password.NewHasher(o)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

var codeFormat = regexp.MustCompile(`^[0-9]-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}$`)

func TestGenerate(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, password.Options{})
	codes, set, err := Generate(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != Count || set.Left() != Count {
		t.Fatalf("%d codes, %d left; want %d", len(codes), set.Left(), Count)
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if !codeFormat.MatchString(c) {
			t.Errorf("code %d is not like 3-7KQ2M-9TX4H-PDZ8W", i)
		}
		if c[0] != byte('0'+i) {
			t.Errorf("code %d has index %c", i, c[0])
		}
		if seen[c[2:]] {
			t.Error("two codes are equal")
		}
		seen[c[2:]] = true
	}
	enc := set.Encode()
	for _, c := range codes {
		if bytes.Contains(enc, []byte(c[2:7])) {
			t.Error("the stored set holds a code")
		}
	}
	lines := strings.Split(strings.TrimSuffix(string(enc), "\n"), "\n")
	if len(lines) != Count {
		t.Fatalf("the stored set has %d lines", len(lines))
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, string(rune('0'+i))+" $argon2id$v=19$") {
			t.Errorf("line %d is not \"<index> <PHC>\"", i)
		}
	}
	// Each code matches its own index only.
	for i, c := range codes {
		idx, ok, err := set.Verify(ctx, h, c)
		if err != nil || !ok || idx != i {
			t.Errorf("code %d: Verify = %d, %v, %v", i, idx, ok, err)
		}
		other := string(rune('0'+(i+1)%Count)) + c[1:]
		if _, ok, _ := set.Verify(ctx, h, other); ok {
			t.Errorf("code %d matches under another index", i)
		}
	}
}

func TestEntropy(t *testing.T) {
	// 15 characters of 32: 75 bits. Every character comes up.
	counts := map[byte]int{}
	for range 500 {
		for _, c := range []byte(randomChars(Length)) {
			counts[c]++
		}
	}
	if len(counts) != len(alphabet) {
		t.Errorf("%d characters of %d came up", len(counts), len(alphabet))
	}
}

func TestParseCode(t *testing.T) {
	want := Code{Index: 3, Chars: "7KQ2M9TX4HPDZ8W"}
	for _, in := range []string{
		"3-7KQ2M-9TX4H-PDZ8W",
		"3-7kq2m-9tx4h-pdz8w",
		"37KQ2M9TX4HPDZ8W",
		" 3 7KQ2M 9TX4H PDZ8W ",
		"3--7KQ2M--9TX4H--PDZ8W",
	} {
		c, ok := ParseCode(in)
		if !ok || c != want {
			t.Errorf("ParseCode of a form = %+v, %v", c, ok)
		}
	}
	// Crockford's look-alikes.
	c, ok := ParseCode("O-OIL00-11111-00000")
	if !ok || c.Index != 0 || c.Chars != "011001111100000" {
		t.Errorf("look-alikes: %+v, %v", c, ok)
	}
	for _, in := range []string{
		"",
		"3-7KQ2M-9TX4H-PDZ8",
		"3-7KQ2M-9TX4H-PDZ8WW",
		"3-7KQ2M-9TX4H-PDZ8U",
		"X-7KQ2M-9TX4H-PDZ8W",
		"3_7KQ2M_9TX4H_PDZ8W",
		"3-7KQ2M-9TX4H-PDZ8é",
		strings.Repeat(" ", 60) + "3-7KQ2M-9TX4H-PDZ8W",
	} {
		if _, ok := ParseCode(in); ok {
			t.Errorf("ParseCode accepted a malformed code of %d bytes", len(in))
		}
	}
	if s := want.String(); s != "3-7KQ2M-9TX4H-PDZ8W" {
		t.Errorf("String = %s", s)
	}
}

func TestUse(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, password.Options{})
	codes, set, err := Generate(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 12, 9, 30, 15, 500, time.FixedZone("CET", 3600))
	if err := set.Use(4, at); err != nil {
		t.Fatal(err)
	}
	if set.Left() != Count-1 {
		t.Errorf("left = %d", set.Left())
	}
	if err := set.Use(4, at); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("Use twice = %v, want ErrInvalidCode", err)
	}
	for _, i := range []int{-1, Count} {
		if err := set.Use(i, at); !errors.Is(err, ErrInvalidCode) {
			t.Errorf("Use(%d) = %v", i, err)
		}
	}
	if _, ok, _ := set.Verify(ctx, h, codes[4]); ok {
		t.Error("a used code matches")
	}
	enc := set.Encode()
	if !bytes.Contains(enc, []byte("\n4 used 2026-12-12T08:30:15Z\n")) {
		t.Errorf("the used code is not stored as its time of use:\n%s", enc)
	}
	again, err := Parse(enc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Encode(), enc) || again.Left() != Count-1 {
		t.Error("Parse and Encode do not round-trip")
	}
	if _, ok, _ := again.Verify(ctx, h, codes[5]); !ok {
		t.Error("an unused code does not match after a round trip")
	}
}

func TestParse(t *testing.T) {
	h := fastHasher(t, password.Options{})
	hash, err := h.Hash(context.Background(), "07KQ2M9TX4HPDZ8W")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"", "\n", "0 " + hash + "\n", "9 used 2026-12-12T08:30:15Z", "0 " + hash + "\n\n3 used 2026-12-12T08:30:15Z\n"} {
		if _, err := Parse([]byte(v)); err != nil {
			t.Errorf("Parse refused a good value: %v", err)
		}
	}
	for i, v := range []string{
		"0",
		"x " + hash,
		"10 " + hash,
		"0 " + hash + "\n0 " + hash,
		"0 not-a-hash",
		"0 used",
		"0 used yesterday",
		"0 " + hash + " extra",
		"0 spent 2026-12-12T08:30:15Z",
	} {
		_, err := Parse([]byte(v))
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("Parse accepted malformed value %d", i)
		}
		if err != nil && strings.Contains(err.Error(), "$argon2id") {
			t.Error("the error shows a hash")
		}
	}
	empty, _ := Parse(nil)
	if empty.Left() != 0 || len(empty.Encode()) != 0 {
		t.Error("an empty value is not an empty set")
	}
}

// counting is a Hasher that counts the hashes it runs.
type counting struct {
	Hasher
	mu      sync.Mutex
	hashes  int
	dummies int
}

func (c *counting) Verify(ctx context.Context, encoded, secret string) (bool, bool, error) {
	c.mu.Lock()
	c.hashes++
	c.mu.Unlock()
	return c.Hasher.Verify(ctx, encoded, secret)
}

func (c *counting) VerifyDummy(ctx context.Context, secret string) error {
	c.mu.Lock()
	c.dummies++
	c.mu.Unlock()
	return c.Hasher.VerifyDummy(ctx, secret)
}

// Every attempt costs one hash: a malformed code, an empty or a used
// index are checked against the dummy hash, so that they take as long.
func TestVerifyCostsOneHash(t *testing.T) {
	ctx := context.Background()
	h := &counting{Hasher: fastHasher(t, password.Options{})}
	codes, set, err := Generate(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	_ = set.Use(2, time.Now())
	lines := bytes.SplitAfter(set.Encode(), []byte("\n"))
	without9, err := Parse(bytes.Join(lines[:9], nil))
	if err != nil || without9.Left() != 8 {
		t.Fatalf("a set without index 9: %v", err)
	}
	for _, tc := range []struct {
		name    string
		set     *Set
		in      string
		hashes  int
		dummies int
		ok      bool
	}{
		{"unused code", set, codes[3], 1, 0, true},
		{"wrong code", set, "3-00000-00000-00000", 1, 0, false},
		{"used code", set, codes[2], 0, 1, false},
		{"malformed code", set, "garbage", 0, 1, false},
		{"empty index", without9, codes[9], 0, 1, false},
	} {
		h.hashes, h.dummies = 0, 0
		_, ok, err := tc.set.Verify(ctx, h, tc.in)
		if err != nil || ok != tc.ok || h.hashes != tc.hashes || h.dummies != tc.dummies {
			t.Errorf("%s: ok %v, err %v, %d hashes and %d dummies; want %v, nil, %d and %d",
				tc.name, ok, err, h.hashes, h.dummies, tc.ok, tc.hashes, tc.dummies)
		}
	}
	// ErrBusy and the context's error come through.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	busy := fastHasher(t, password.Options{Concurrency: 1, Wait: time.Millisecond})
	for _, in := range []string{codes[3], "garbage"} {
		if _, _, err := set.Verify(cctx, busy, in); !errors.Is(err, context.Canceled) {
			t.Errorf("Verify under a cancelled context = %v", err)
		}
	}
}

// memoryRef makes a user's credentials secret in a memory store.
func memoryRef(t *testing.T, st *memory.Store, data map[string][]byte) (secrets.Ref, secrets.Owner) {
	t.Helper()
	ref := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem("uid-1"))
	owner := secrets.UserOwner("meshi-system", "alice", "uid-1")
	if _, err := st.Create(context.Background(), ref, data, owner); err != nil {
		t.Fatal(err)
	}
	return ref, owner
}

func TestConsume(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, password.Options{})
	codes, set, err := Generate(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	st := memory.New(secrets.Kubernetes)
	ref, owner := memoryRef(t, st, map[string][]byte{"password": []byte("$argon2id$..."), "totp": []byte("SEED"), Key: set.Encode()})
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

	left, err := Consume(ctx, st, ref, owner, h, strings.ToLower(codes[7]), now)
	if err != nil || left != Count-1 {
		t.Fatalf("Consume = %d, %v; want %d, nil", left, err, Count-1)
	}
	if _, err := Consume(ctx, st, ref, owner, h, codes[7], now); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("Consume of a used code = %v, want ErrInvalidCode", err)
	}
	for _, in := range []string{"", "garbage", "7-00000-00000-00000"} {
		if _, err := Consume(ctx, st, ref, owner, h, in, now); !errors.Is(err, ErrInvalidCode) {
			t.Errorf("Consume of a wrong code = %v, want ErrInvalidCode", err)
		}
	}
	_, data, err := st.Get(ctx, ref, "")
	if err != nil {
		t.Fatal(err)
	}
	if string(data["password"]) != "$argon2id$..." || string(data["totp"]) != "SEED" {
		t.Error("Consume changed another key")
	}
	if !bytes.Contains(data[Key], []byte("7 used 2026-12-12T09:00:00Z")) {
		t.Errorf("the stored set does not mark the code used:\n%s", data[Key])
	}
	got, _ := Parse(data[Key])
	if got.Left() != Count-1 {
		t.Errorf("left in the store = %d", got.Left())
	}
}

// Of replicas given one code at once, one succeeds; the others get
// ErrInvalidCode, and the code is used once.
func TestConsumeOnce(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, password.Options{Concurrency: 8})
	codes, set, err := Generate(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	st := memory.New(secrets.Kubernetes)
	ref, owner := memoryRef(t, st, map[string][]byte{Key: set.Encode()})
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ok, invalid int
	for range n {
		wg.Go(func() {
			_, err := Consume(ctx, st, ref, owner, h, codes[0], time.Now())
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrInvalidCode):
				invalid++
			default:
				t.Errorf("Consume: %v", err)
			}
		})
	}
	wg.Wait()
	if ok != 1 || invalid != n-1 {
		t.Errorf("%d succeeded and %d were refused; want 1 and %d", ok, invalid, n-1)
	}
}

// racing writes to the secret between Consume's read and its write, as
// another replica would.
type racing struct {
	*memory.Store
	before func()
}

func (r *racing) Update(ctx context.Context, ref secrets.Ref, data map[string][]byte, owner secrets.Owner, ifVersion string) (secrets.Meta, error) {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	return r.Store.Update(ctx, ref, data, owner, ifVersion)
}

func TestConsumeAfterConflict(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, password.Options{})
	codes, set, err := Generate(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

	// Another key changes in between (a rehash of the password): the code
	// is still unused, so the second write goes through and keeps the
	// other change.
	st := memory.New(secrets.Kubernetes)
	ref, owner := memoryRef(t, st, map[string][]byte{"password": []byte("old"), Key: set.Encode()})
	r := &racing{Store: st}
	r.before = func() {
		_, data, _ := st.Get(ctx, ref, "")
		data["password"] = []byte("new")
		if _, err := st.Update(ctx, ref, data, owner, ""); err != nil {
			t.Error(err)
		}
	}
	left, err := Consume(ctx, r, ref, owner, h, codes[1], now)
	if err != nil || left != Count-1 {
		t.Fatalf("Consume after an unrelated write = %d, %v", left, err)
	}
	_, data, _ := st.Get(ctx, ref, "")
	if string(data["password"]) != "new" {
		t.Error("Consume overwrote the other write")
	}

	// Another replica uses the same code in between: refused.
	r.before = func() {
		if _, err := Consume(ctx, st, ref, owner, h, codes[2], now); err != nil {
			t.Error(err)
		}
	}
	if _, err := Consume(ctx, r, ref, owner, h, codes[2], now); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("Consume of a code used in between = %v, want ErrInvalidCode", err)
	}

	// New codes in between: the hash at the index differs, refused.
	_, fresh, _ := Generate(ctx, h)
	r.before = func() {
		_, data, _ := st.Get(ctx, ref, "")
		data[Key] = fresh.Encode()
		if _, err := st.Update(ctx, ref, data, owner, ""); err != nil {
			t.Error(err)
		}
	}
	if _, err := Consume(ctx, r, ref, owner, h, codes[3], now); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("Consume of an old code after new codes = %v, want ErrInvalidCode", err)
	}
}

func TestConsumeStoreErrors(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, password.Options{})
	codes, set, err := Generate(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	st := memory.New(secrets.Kubernetes)
	ref, owner := memoryRef(t, st, map[string][]byte{Key: set.Encode()})
	now := time.Now()

	st.SetState(secrets.StateUnavailable)
	if _, err := Consume(ctx, st, ref, owner, h, codes[0], now); !errors.Is(err, secrets.ErrUnavailable) {
		t.Errorf("Consume with the store unavailable = %v", err)
	}
	st.SetState(secrets.StateAvailable)

	remove := st.Inject(memory.Fault{Ops: []string{secrets.OpUpdate}, Err: secrets.ErrConflict})
	if _, err := Consume(ctx, st, ref, owner, h, codes[0], now); !errors.Is(err, secrets.ErrConflict) {
		t.Errorf("Consume with every write in conflict = %v, want ErrConflict", err)
	}
	updates := 0
	for _, c := range st.Calls() {
		if c.Op == secrets.OpUpdate {
			updates++
		}
	}
	if updates != maxConsumeAttempts {
		t.Errorf("%d writes, want %d", updates, maxConsumeAttempts)
	}
	remove()
	if left, err := Consume(ctx, st, ref, owner, h, codes[0], now); err != nil || left != Count-1 {
		t.Errorf("Consume after the conflicts = %d, %v; the code was not used by them", left, err)
	}

	bad := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem("uid-2"))
	if _, err := Consume(ctx, st, bad, owner, h, codes[1], now); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Consume without a secret = %v", err)
	}
	ref3 := secrets.SystemManagedRef(secrets.Kubernetes, secrets.UserItem("uid-3"))
	if _, err := st.Create(ctx, ref3, map[string][]byte{Key: []byte("garbage")}, secrets.UserOwner("meshi-system", "bob", "uid-3")); err != nil {
		t.Fatal(err)
	}
	if _, err := Consume(ctx, st, ref3, owner, h, codes[1], now); !errors.Is(err, ErrMalformed) {
		t.Errorf("Consume of a malformed set = %v", err)
	}
}

// FuzzRecoveryCode: ParseCode never panics; a code it accepts is written
// back in the canonical form and parses to itself; Verify accepts a
// fuzzed code only when it is, canonically, one of the generated codes.
func FuzzRecoveryCode(f *testing.F) {
	h := fastHasher(f, password.Options{})
	codes, set, err := Generate(context.Background(), h)
	if err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{
		codes[0], strings.ToLower(codes[1]), strings.ReplaceAll(codes[2], "-", ""), codes[3] + "-",
		"", "3-7KQ2M-9TX4H-PDZ8W", "O-OIL00-11111-00000", "U-UUUUU-UUUUU-UUUUU", "\x00", "3-7KQ2M-9TX4H-PDZ8é",
	} {
		f.Add(s)
	}
	canonical := map[string]int{}
	for i, c := range codes {
		canonical[c] = i
	}
	f.Fuzz(func(t *testing.T, in string) {
		c, ok := ParseCode(in)
		if ok {
			if c.Index < 0 || c.Index >= Count || len(c.Chars) != Length || strings.Trim(c.Chars, alphabet) != "" {
				t.Fatalf("ParseCode gave %+v", c)
			}
			again, ok2 := ParseCode(c.String())
			if !ok2 || again != c {
				t.Fatalf("the canonical form %q parses to %+v", c.String(), again)
			}
		}
		idx, match, err := set.Verify(context.Background(), h, in)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		want, isCode := -1, false
		if ok {
			want, isCode = canonical[c.String()]
		}
		if match != isCode || (match && idx != want) {
			t.Fatalf("Verify = %d, %v; want %d, %v", idx, match, want, isCode)
		}
	})
}
