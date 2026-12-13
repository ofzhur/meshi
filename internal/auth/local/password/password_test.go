// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package password

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ofzhur/meshi/internal/auth/config"
)

// fastHasher hashes with the smallest parameters the bounds allow, for
// tests that hash often.
func fastHasher(t testing.TB, o Options) *Hasher {
	t.Helper()
	if o.Argon2 == nil {
		o.Argon2 = &Argon2Params{Memory: 8, Time: 1, Threads: 1}
	}
	if o.PBKDF2 == nil {
		o.PBKDF2 = &PBKDF2Params{Iterations: 1}
	}
	h, err := NewHasher(o)
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	return h
}

// defaultHasher hashes with OWASP's parameters. Its wait is long, so
// that parallel tests under the race detector never get ErrBusy.
func defaultHasher(t testing.TB, alg string) *Hasher {
	t.Helper()
	h, err := NewHasher(Options{Algorithm: alg, Wait: time.Minute})
	if err != nil {
		t.Fatalf("NewHasher: %v", err)
	}
	return h
}

// Known answers from other implementations: Argon2id from the reference C
// implementation (argon2-cffi), PBKDF2 from Python's hashlib, both with
// the salt "somesaltsomesalt" and OWASP's parameters. The third password
// is "Pässwörd ﬁ 12" in NFKC ("Pässwörd fi 12").
var knownAnswers = []struct {
	name     string
	password string
	argon2id string
	pbkdf2   string
}{
	{
		"ascii", "password",
		"$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHRzb21lc2FsdA$K13EBUiG7JV+9ZxztmHFTdb7J0WQsnj2V8bZaqyPptE",
		"$pbkdf2-sha256$i=600000$c29tZXNhbHRzb21lc2FsdA$ivf+fieW0XSkO4ug266G8XCK0Fb1q2B2QH0uwQrFHLw",
	},
	{
		"spaces", "correct horse battery staple",
		"$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHRzb21lc2FsdA$ISO7kkvFzh19GM8qB7patN3C3Y9HHsjlVTfEZ9T600Y",
		"$pbkdf2-sha256$i=600000$c29tZXNhbHRzb21lc2FsdA$lZgWqBEGaykP6Hio/NwtEM5MqscyptewbNckCMALbUs",
	},
	{
		"nfkc", "P\u00e4ssw\u00f6rd fi 12",
		"$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHRzb21lc2FsdA$Iaol/DoJVlJkUWB350n2KGRgesXteGn+5VKwWURQJU0",
		"$pbkdf2-sha256$i=600000$c29tZXNhbHRzb21lc2FsdA$f6R8EMOluPBnDtqaHxVqOSXyWeRq2Ja8YLS1dvoBafM",
	},
}

func TestKnownAnswers(t *testing.T) {
	ctx := context.Background()
	for _, alg := range []string{Argon2id, PBKDF2SHA256} {
		h := defaultHasher(t, alg)
		for i, ka := range knownAnswers {
			t.Run(alg+"/"+ka.name, func(t *testing.T) {
				t.Parallel()
				encoded := ka.argon2id
				if alg == PBKDF2SHA256 {
					encoded = ka.pbkdf2
				}
				ok, rehash, err := h.Verify(ctx, encoded, ka.password)
				if err != nil || !ok || rehash {
					t.Errorf("Verify = %v, %v, %v; want true, false, nil", ok, rehash, err)
				}
				if i > 0 {
					return
				}
				ok, _, err = h.Verify(ctx, encoded, ka.password+"x")
				if err != nil || ok {
					t.Errorf("Verify of another password = %v, %v; want false, nil", ok, err)
				}
			})
		}
	}
}

// RFC 7914, section 11: PBKDF2-HMAC-SHA256 vectors.
func TestPBKDF2RFC7914(t *testing.T) {
	for _, v := range []struct {
		password, salt string
		iterations     int
		hex            string
	}{
		{"passwd", "salt", 1, "55ac046e56e3089fec1691c22544b605f94185216dde0465e68b9d57c20dacbc49ca9cccf179b645991664b39d77ef317c71b845b1e30bd509112041d3a19783"},
		{"Password", "NaCl", 80000, "4ddcd8f60b98be21830cee5ef22701f9641a4418d04c0414aeff08876b34ab56a1d425a1225833549adb841b51c9b3176a272bdebba1d078478f62b397f33c8d"},
	} {
		p := PHC{Algorithm: PBKDF2SHA256, PBKDF2: PBKDF2Params{Iterations: v.iterations}, Salt: []byte(v.salt), Key: make([]byte, 64)}
		k, err := p.derive(v.password)
		if err != nil {
			t.Fatal(err)
		}
		if got := hexString(k); got != v.hex {
			t.Errorf("PBKDF2(%d iterations) = %s, want %s", v.iterations, got, v.hex)
		}
	}
}

// The reference implementation's Argon2id vector with password
// "password", salt "somesalt", t=1, m=64, p=1, 24 bytes.
func TestArgon2idReference(t *testing.T) {
	p := PHC{Algorithm: Argon2id, Argon2: Argon2Params{Memory: 64, Time: 1, Threads: 1}, Salt: []byte("somesalt"), Key: make([]byte, 24)}
	k, err := p.derive("password")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hexString(k), "655ad15eac652dc59f7170a7332bf49b8469be1fdb9c28bb"; got != want {
		t.Errorf("Argon2id = %s, want %s", got, want)
	}
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	s := make([]byte, 0, 2*len(b))
	for _, c := range b {
		s = append(s, digits[c>>4], digits[c&15])
	}
	return string(s)
}

func TestHashFormat(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		alg, prefix string
	}{
		{"", "$argon2id$v=19$m=19456,t=2,p=1$"},
		{Argon2id, "$argon2id$v=19$m=19456,t=2,p=1$"},
		{PBKDF2SHA256, "$pbkdf2-sha256$i=600000$"},
	} {
		h := defaultHasher(t, tc.alg)
		encoded, err := h.Hash(ctx, "a password of some length 1")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(encoded, tc.prefix) {
			t.Errorf("Hash with %q = %s, want the prefix %s", tc.alg, encoded, tc.prefix)
		}
		p, err := ParsePHC(encoded)
		if err != nil || len(p.Salt) != DefaultSaltLength || len(p.Key) != DefaultKeyLength {
			t.Errorf("ParsePHC of a new hash: salt %d, key %d, err %v", len(p.Salt), len(p.Key), err)
		}
		if h.NeedsRehash(encoded) {
			t.Error("a new hash needs a rehash")
		}
		again, _ := h.Hash(ctx, "a password of some length 1")
		if again == encoded {
			t.Error("two hashes of one password are equal: the salt is not random")
		}
	}
}

func TestNormalization(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, Options{})
	// "Pässwörd ﬁ 12" composed, decomposed, and with full-width digits:
	// one password in NFKC.
	composed := "P\u00e4ssw\u00f6rd \ufb01 12"
	forms := []string{
		"P\u00e4ssw\u00f6rd fi 12",
		"Pa\u0308sswo\u0308rd \ufb01 12",
		"P\u00e4ssw\u00f6rd \ufb01 \uff11\uff12",
	}
	encoded, err := h.Hash(ctx, composed)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range forms {
		if ok, _, err := h.Verify(ctx, encoded, f); err != nil || !ok {
			t.Errorf("form %d: Verify = %v, %v; want a match", i, ok, err)
		}
	}
	// Spaces are kept and nothing is trimmed or cut off.
	for i, other := range []string{composed + " ", " " + composed, "P\u00e4ssw\u00f6rd  fi 12", "p\u00e4ssw\u00f6rd fi 12"} {
		if ok, _, _ := h.Verify(ctx, encoded, other); ok {
			t.Errorf("variant %d matches: spaces or case were changed", i)
		}
	}
	long := strings.Repeat("ab1", 400)
	encoded, _ = h.Hash(ctx, long)
	if ok, _, _ := h.Verify(ctx, encoded, long[:len(long)-1]); ok {
		t.Error("a long password matches without its last character: it was cut off")
	}
}

func TestRehash(t *testing.T) {
	ctx := context.Background()
	argon := defaultHasher(t, Argon2id)
	pbkdf := defaultHasher(t, PBKDF2SHA256)
	pw := "password"
	for _, tc := range []struct {
		name    string
		h       *Hasher
		encoded string
		rehash  bool
	}{
		{"argon2id current", argon, knownAnswers[0].argon2id, false},
		{"pbkdf2 under argon2id", argon, knownAnswers[0].pbkdf2, true},
		{"argon2id under pbkdf2", pbkdf, knownAnswers[0].argon2id, true},
		{"pbkdf2 current", pbkdf, knownAnswers[0].pbkdf2, false},
		{"argon2id weaker", argon, mustHash(t, &Argon2Params{Memory: 8, Time: 1, Threads: 1}, nil, Argon2id, pw), true},
		{"pbkdf2 weaker", pbkdf, mustHash(t, nil, &PBKDF2Params{Iterations: 1000}, PBKDF2SHA256, pw), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ok, rehash, err := tc.h.Verify(ctx, tc.encoded, pw)
			if err != nil || !ok || rehash != tc.rehash {
				t.Errorf("Verify = %v, %v, %v; want true, %v, nil", ok, rehash, err, tc.rehash)
			}
			if got := tc.h.NeedsRehash(tc.encoded); got != tc.rehash {
				t.Errorf("NeedsRehash = %v, want %v", got, tc.rehash)
			}
			if !tc.rehash {
				return
			}
			if ok, rehash, _ := tc.h.Verify(ctx, tc.encoded, "wrong"); ok || rehash {
				t.Errorf("Verify of a wrong password = %v, %v; want false, false", ok, rehash)
			}
		})
	}
	if !argon.NeedsRehash("not a hash") {
		t.Error("a malformed hash needs no rehash")
	}
}

func mustHash(t *testing.T, a *Argon2Params, p *PBKDF2Params, alg, pw string) string {
	t.Helper()
	h, err := NewHasher(Options{Algorithm: alg, Argon2: a, PBKDF2: p})
	if err != nil {
		t.Fatal(err)
	}
	s, err := h.Hash(context.Background(), pw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNewHasherRefuses(t *testing.T) {
	for _, o := range []Options{
		{Algorithm: "bcrypt"},
		{Algorithm: "ARGON2ID"},
		{Argon2: &Argon2Params{Memory: 7, Time: 1, Threads: 1}},
		{Argon2: &Argon2Params{Memory: 1 << 20, Time: 1, Threads: 1}},
		{Argon2: &Argon2Params{Memory: 64, Time: 0, Threads: 1}},
		{Argon2: &Argon2Params{Memory: 64, Time: 1, Threads: 0}},
		{Algorithm: PBKDF2SHA256, PBKDF2: &PBKDF2Params{Iterations: 0}},
		{Algorithm: PBKDF2SHA256, PBKDF2: &PBKDF2Params{Iterations: 1 << 30}},
	} {
		if _, err := NewHasher(o); err == nil {
			t.Errorf("NewHasher(%+v) accepted", o)
		}
	}
}

func TestParsePHCRefuses(t *testing.T) {
	good := knownAnswers[0].argon2id
	for i, s := range []string{
		"",
		"$",
		"password",
		"argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHRzb21lc2FsdA$K13EBUiG7JV+9ZxztmHFTdb7J0WQsnj2V8bZaqyPptE",
		good + "$",
		good + "=",
		strings.Replace(good, "argon2id", "argon2i", 1),
		strings.Replace(good, "v=19", "v=16", 1),
		strings.Replace(good, "v=19$", "", 1),
		strings.Replace(good, "m=19456,t=2,p=1", "t=2,m=19456,p=1", 1),
		strings.Replace(good, "m=19456", "m=019456", 1),
		strings.Replace(good, "m=19456", "m=+19456", 1),
		strings.Replace(good, "m=19456", "m=", 1),
		strings.Replace(good, "m=19456", "m=4194304", 1),
		strings.Replace(good, "m=19456", "m=7", 1),
		strings.Replace(good, "t=2", "t=0", 1),
		strings.Replace(good, "t=2", "t=99", 1),
		strings.Replace(good, "p=1", "p=0", 1),
		strings.Replace(good, "p=1", "p=200", 1),
		strings.Replace(good, "c29tZXNhbHRzb21lc2FsdA", "c29tZXNhbA", 1), // 7-byte salt
		strings.Replace(good, "c29tZXNhbHRzb21lc2FsdA", "c29tZXNhbHRzb21lc2FsdA==", 1),
		strings.Replace(good, "c29tZXNhbHRzb21lc2FsdA", "c29tZXNhbHRzb21lc2FsdB", 1), // non-zero trailing bits
		strings.Replace(good, "K13EBUiG7JV+9ZxztmHFTdb7J0WQsnj2V8bZaqyPptE", "K13EBUiG7JV-9ZxztmHFTdb7J0WQsnj2V8bZaqyPptE", 1),
		strings.Replace(good, "K13EBUiG7JV+9ZxztmHFTdb7J0WQsnj2V8bZaqyPptE", "K13EBUiG7JV", 1), // 8-byte key
		"$pbkdf2-sha256$i=0$c29tZXNhbHRzb21lc2FsdA$ivf+fieW0XSkO4ug266G8XCK0Fb1q2B2QH0uwQrFHLw",
		"$pbkdf2-sha256$i=99999999$c29tZXNhbHRzb21lc2FsdA$ivf+fieW0XSkO4ug266G8XCK0Fb1q2B2QH0uwQrFHLw",
		"$pbkdf2-sha256$600000$c29tZXNhbHRzb21lc2FsdA$ivf+fieW0XSkO4ug266G8XCK0Fb1q2B2QH0uwQrFHLw",
		"$pbkdf2-sha256$i=600000,l=32$c29tZXNhbHRzb21lc2FsdA$ivf+fieW0XSkO4ug266G8XCK0Fb1q2B2QH0uwQrFHLw",
		"$pbkdf2-sha512$i=600000$c29tZXNhbHRzb21lc2FsdA$ivf+fieW0XSkO4ug266G8XCK0Fb1q2B2QH0uwQrFHLw",
		"$2b$12$R9h/cIPz0gi.URNNX3kh2OPST9/PgBkqquzi.Ss7KIUgO2t0jWMUW",
		good + strings.Repeat("A", maxPHCLength),
		strings.Replace(good, "c29tZXNh", "c29t\rZXNh", 1), // the decoder skips CR and LF
		strings.Replace(good, "K13EBUiG", "K13E\nBUiG", 1),
	} {
		if _, err := ParsePHC(s); !errors.Is(err, ErrMalformed) {
			t.Errorf("ParsePHC accepted malformed string %d", i)
		}
	}
	for _, s := range []string{knownAnswers[0].argon2id, knownAnswers[0].pbkdf2} {
		p, err := ParsePHC(s)
		if err != nil || p.String() != s {
			t.Errorf("round trip of a good string: %v", err)
		}
	}
}

func TestVerifyMalformed(t *testing.T) {
	h := fastHasher(t, Options{})
	ok, rehash, err := h.Verify(context.Background(), "$argon2id$garbage", "tram grape 7")
	if ok || rehash || !errors.Is(err, ErrMalformed) {
		t.Errorf("Verify of a malformed hash = %v, %v, %v; want false, false, ErrMalformed", ok, rehash, err)
	}
	if strings.Contains(err.Error(), "garbage") || strings.Contains(err.Error(), "tram") {
		t.Errorf("the error shows the hash or the password: %v", err)
	}
}

func TestVerifyDummy(t *testing.T) {
	ctx := context.Background()
	for _, alg := range []string{Argon2id, PBKDF2SHA256} {
		h := fastHasher(t, Options{Algorithm: alg})
		if err := h.VerifyDummy(ctx, "anything"); err != nil {
			t.Errorf("%s: VerifyDummy: %v", alg, err)
		}
		if !sameParameters(h.dummy, h.current) {
			t.Errorf("%s: the dummy hash has other parameters than new hashes", alg)
		}
		if ok, _, _ := h.Verify(ctx, h.dummy.String(), "anything"); ok {
			t.Errorf("%s: the dummy hash matches", alg)
		}
	}
	// The dummy takes a slot like any hash.
	h := fastHasher(t, Options{Concurrency: 1, Wait: 10 * time.Millisecond})
	h.sem <- struct{}{}
	if err := h.VerifyDummy(ctx, "anything"); !errors.Is(err, ErrBusy) {
		t.Errorf("VerifyDummy with every slot taken = %v, want ErrBusy", err)
	}
}

// With every slot taken, a hash waits Wait, then gets ErrBusy; a freed
// slot lets a waiting hash run; a cancelled context ends the wait.
func TestSemaphore(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, Options{Concurrency: 2, Wait: 50 * time.Millisecond})
	if cap(h.sem) != 2 {
		t.Fatalf("slots = %d, want 2", cap(h.sem))
	}
	h.sem <- struct{}{}
	h.sem <- struct{}{}

	start := time.Now()
	_, err := h.Hash(ctx, "password")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Hash with every slot taken = %v, want ErrBusy", err)
	}
	if d := time.Since(start); d < 50*time.Millisecond {
		t.Errorf("ErrBusy after %v, before the wait of 50ms", d)
	}
	if _, _, err := h.Verify(ctx, knownAnswers[0].argon2id, "password"); !errors.Is(err, ErrBusy) {
		t.Errorf("Verify with every slot taken = %v, want ErrBusy", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := h.Hash(cctx, "password"); !errors.Is(err, context.Canceled) {
		t.Errorf("Hash with a cancelled context = %v, want context.Canceled", err)
	}

	h.wait = 5 * time.Second
	done := make(chan error)
	go func() {
		_, err := h.Hash(ctx, "password")
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	<-h.sem
	if err := <-done; err != nil {
		t.Errorf("Hash after a slot was freed: %v", err)
	}
	<-h.sem
	if len(h.sem) != 0 {
		t.Errorf("%d slots still taken", len(h.sem))
	}
}

func TestDefaults(t *testing.T) {
	h, err := NewHasher(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if cap(h.sem) != DefaultConcurrency || h.wait != DefaultWait {
		t.Errorf("slots %d, wait %v; want %d, %v", cap(h.sem), h.wait, DefaultConcurrency, DefaultWait)
	}
	if DefaultConcurrency != 4 || DefaultWait != 2*time.Second || RetryAfter != 2*time.Second {
		t.Error("the limits differ from the design: 4 hashes at once, a 2-second wait, Retry-After 2")
	}
	if h.Algorithm() != Argon2id || defaultHasher(t, PBKDF2SHA256).Algorithm() != PBKDF2SHA256 {
		t.Error("Algorithm names another algorithm")
	}
}

// Concurrent hashes never run more than the slots allow.
func TestConcurrencyBound(t *testing.T) {
	h := fastHasher(t, Options{Concurrency: 3, Wait: 5 * time.Second})
	var wg sync.WaitGroup
	var mu sync.Mutex
	peak := 0
	for range 20 {
		wg.Go(func() {
			if _, err := h.Hash(context.Background(), "password"); err != nil {
				t.Error(err)
			}
			mu.Lock()
			peak = max(peak, len(h.sem))
			mu.Unlock()
		})
	}
	wg.Wait()
	if peak > 3 {
		t.Errorf("%d hashes at once, want at most 3", peak)
	}
}

func TestMatchesAny(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, Options{})
	var hashes []string
	for _, pw := range []string{"first password 1", "second password 2", "third password 3"} {
		s, _ := h.Hash(ctx, pw)
		hashes = append(hashes, s)
	}
	withBad := append([]string{"malformed"}, hashes...)
	for _, tc := range []struct {
		pw   string
		want bool
	}{
		{"first password 1", true},
		{"third password 3", true},
		{"fourth password 4", false},
	} {
		got, err := h.MatchesAny(ctx, tc.pw, withBad)
		if err != nil || got != tc.want {
			t.Errorf("MatchesAny = %v, %v; want %v", got, err, tc.want)
		}
	}
}

func TestPolicyCheck(t *testing.T) {
	alice := User{Username: "alice", DisplayName: "Alice van der Berg", Email: "avdb@example.com"}
	justName := User{Username: "alice"}
	def := DefaultPolicy()
	nist := Policy{MinLength: 15, MaxLength: 64, Composition: config.CompositionNone, History: 4}
	for _, tc := range []struct {
		name   string
		p      Policy
		pw     string
		u      User
		rules  []string
		reason string
	}{
		{"fine", def, "tram grape 7 lantern", alice, nil, ""},
		{"too short", def, "short 1a", alice, []string{RuleTooShort}, "shorter than 12 characters"},
		{"empty", def, "", alice, []string{RuleTooShort, RuleLettersAndDigits}, ""},
		{"too long", def, strings.Repeat("ab1", 43), alice, []string{RuleTooLong}, "longer than 128 characters"},
		{"max length exactly", def, strings.Repeat("ab1", 42) + "xy", alice, nil, ""},
		{"min length in code points", def, "\u00e4\u00f6\u00fc\u00df\u00e9\u00e8\u00ea\u00f11234", alice, nil, ""},
		{"length after NFKC", def, "\ufb01\ufb01\ufb01\ufb01\ufb01\ufb011", alice, nil, ""},
		{"too short after NFKC", def, "\ufb01\ufb01\ufb01\ufb011", alice, []string{RuleTooShort}, ""},
		{"no digit", def, "only letters here", alice, []string{RuleLettersAndDigits}, "needs a letter and a digit"},
		{"no letter", def, "1234 5678 9012", alice, []string{RuleLettersAndDigits}, ""},
		{"digits of another script", def, "lantern grape \u0663", alice, nil, ""},
		{"full-width digit", def, "lantern grape \uff17", alice, nil, ""},
		{"no composition rule", nist, "only letters here please", alice, nil, ""},
		{"nist length", nist, "fourteen chars", alice, []string{RuleTooShort}, "shorter than 15 characters"},
		{"common", def, "password1234", alice, []string{RuleCommon}, "on the list of common passwords"},
		{"common, case ignored", def, "PassWord1234", alice, []string{RuleCommon}, ""},
		{"common, full width", def, "\uff50\uff41\uff53\uff53\uff57\uff4f\uff52\uff44\uff11\uff12\uff13\uff14", alice, []string{RuleCommon}, ""},
		{"common, short list entry", nist, "1q2w3e4r", alice, []string{RuleTooShort, RuleCommon}, ""},
		{"user name", def, "my alice pass 9", justName, []string{RuleContext}, "contains the user name"},
		{"user name, case ignored", def, "my ALICE pass 9", justName, []string{RuleContext}, ""},
		{"user name of 2 characters", def, "tram grape 7 al lantern", User{Username: "al"}, nil, ""},
		{"user name of 3 characters", def, "tram grape 7 bob lantern", User{Username: "bob"}, []string{RuleContext}, ""},
		{"part of the user name", def, "tram grape 7 berg", User{Username: "x-berg"}, []string{RuleContext}, "contains a part of the user name"},
		{"display name word", def, "tram grape 7 Berg", alice, []string{RuleContext}, "contains a word of the display name"},
		{"short display name word", def, "tram grape 7 van", alice, nil, ""},
		{"email word", def, "zyx tram grape 7", User{Username: "zz", Email: "zyxw@example.com"}, nil, ""},
		{"email local part", def, "zyxw tram grape 7", User{Username: "zz", Email: "zyxw@example.com"}, []string{RuleContext}, "contains a word of the email address"},
		{"meshi", def, "tram grape 7 MeShI", alice, []string{RuleContext}, `contains "meshi"`},
		{"several", def, "alice", alice, []string{RuleTooShort, RuleLettersAndDigits, RuleContext, RuleContext}, ""},
		{"invalid UTF-8", def, "tram grape 7 \xff\xfe", alice, []string{RuleInvalid}, "not valid UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.p.Check(tc.pw, tc.u)
			var rules []string
			for _, x := range v {
				rules = append(rules, x.Rule)
				if tc.pw != "" && strings.Contains(x.Message, tc.pw) {
					t.Errorf("the message shows the password: %q", x.Message)
				}
			}
			if strings.Join(rules, ",") != strings.Join(tc.rules, ",") {
				t.Errorf("rules = %v, want %v (%v)", rules, tc.rules, v)
			}
			if tc.reason != "" && (len(v) == 0 || v[0].Message != tc.reason) {
				t.Errorf("message = %v, want %q", v, tc.reason)
			}
		})
	}
}

func TestPolicyFrom(t *testing.T) {
	c := config.PasswordPolicy{MinLength: 15, MaxLength: 256, Composition: config.CompositionNone, History: 6}
	want := Policy{MinLength: 15, MaxLength: 256, Composition: config.CompositionNone, History: 6}
	if got := PolicyFrom(c); got != want {
		t.Errorf("PolicyFrom = %+v, want %+v", got, want)
	}
	want = Policy{MinLength: 12, MaxLength: 128, Composition: config.CompositionLettersAndDigits, History: 4}
	if got := DefaultPolicy(); got != want {
		t.Errorf("DefaultPolicy = %+v, want %+v", got, want)
	}
}

func TestBlocklist(t *testing.T) {
	list := blocklist()
	if n := len(list); n < 35000 || n > 45000 {
		t.Errorf("%d passwords of 8 characters or more on the list, want about 39,000", n)
	}
	for i := 1; i < len(list); i++ {
		if list[i-1] >= list[i] {
			t.Fatalf("the list is not sorted or has duplicates at %d", i)
		}
	}
	for _, s := range list {
		if utf8.RuneCountInString(s) < minListedLength || s != fold(Normalize(s)) {
			t.Fatalf("an entry is short or not folded: %q", s)
		}
	}
	for _, pw := range []string{"password", "PASSWORD", "qwertyuiop", "iloveyou", "1q2w3e4r5t"} {
		if !common(fold(Normalize(pw))) {
			t.Errorf("%q is not on the list", pw)
		}
	}
	if common("tram grape 7 lantern") {
		t.Error("a random phrase is on the list")
	}
}

func TestHistory(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, Options{})
	hash := func(pw string) string {
		s, err := h.Hash(ctx, pw)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// The user's passwords, oldest first; the last is the current one.
	pws := []string{"old one 1 lantern", "old two 2 lantern", "old three 3 lantern", "old four 4 lantern", "current 5 lantern"}
	var history []string
	current := ""
	for _, pw := range pws {
		history = NextHistory(current, history, 4)
		current = hash(pw)
	}
	if len(history) != 3 {
		t.Fatalf("history holds %d, want 3 (4 with the current password)", len(history))
	}
	parsed := ParseHistory(FormatHistory(history))
	if strings.Join(parsed, "|") != strings.Join(history, "|") {
		t.Error("the history does not survive FormatHistory and ParseHistory")
	}
	recent := Recent(current, parsed, 4)
	p := DefaultPolicy()
	for i, pw := range pws {
		v, err := p.CheckHistory(ctx, h, pw, recent)
		if err != nil {
			t.Fatal(err)
		}
		reused := v != nil
		if want := i >= 1; reused != want {
			t.Errorf("password %d of %d: reused = %v, want %v", i+1, len(pws), reused, want)
		}
		if reused && (v.Rule != RuleReused || v.Message != "one of the last 4 passwords") {
			t.Errorf("violation = %+v", v)
		}
	}

	p.History = 1
	if v, _ := p.CheckHistory(ctx, h, pws[3], recent); v != nil {
		t.Error("history 1 compares more than the current password")
	}
	if v, _ := p.CheckHistory(ctx, h, pws[4], recent); v == nil || v.Message != "the current password" {
		t.Errorf("history 1: %+v", v)
	}
	p.History = 0
	if v, _ := p.CheckHistory(ctx, h, pws[4], recent); v != nil {
		t.Error("history 0 compares passwords")
	}

	if got := NextHistory(current, history, 1); len(got) != 0 {
		t.Errorf("NextHistory with history 1 keeps %d", len(got))
	}
	if got := NextHistory(current, history, 0); len(got) != 0 {
		t.Errorf("NextHistory with history 0 keeps %d", len(got))
	}
	if got := Recent("", history, 10); len(got) != 3 {
		t.Errorf("Recent without a current password = %d, want 3", len(got))
	}
	if FormatHistory(nil) != nil || len(ParseHistory(nil)) != 0 || len(ParseHistory([]byte("\n \n"))) != 0 {
		t.Error("an empty history is not empty")
	}
}

func TestValidate(t *testing.T) {
	ctx := context.Background()
	h := fastHasher(t, Options{Concurrency: 1, Wait: time.Millisecond})
	p := DefaultPolicy()
	u := User{Username: "alice"}
	recent := []string{mustHashFast(t, h, "tram grape 7 lantern")}

	v, err := p.Validate(ctx, h, "tram grape 7 lantern", u, recent)
	if err != nil || len(v) != 1 || v[0].Rule != RuleReused {
		t.Errorf("Validate of the current password = %v, %v", v, err)
	}
	v, err = p.Validate(ctx, h, "tram grape 8 lantern", u, recent)
	if err != nil || len(v) != 0 {
		t.Errorf("Validate of a new password = %v, %v", v, err)
	}
	// A password that breaks another rule costs no hash: with every slot
	// taken it still gets its answer.
	h.sem <- struct{}{}
	v, err = p.Validate(ctx, h, "short", u, recent)
	if err != nil || len(v) == 0 || v[0].Rule != RuleTooShort {
		t.Errorf("Validate of a short password = %v, %v", v, err)
	}
	if _, err := p.Validate(ctx, h, "tram grape 9 lantern", u, recent); !errors.Is(err, ErrBusy) {
		t.Errorf("Validate with every slot taken = %v, want ErrBusy", err)
	}
	<-h.sem
}

func mustHashFast(t *testing.T, h *Hasher, pw string) string {
	t.Helper()
	s, err := h.Hash(context.Background(), pw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestGenerate(t *testing.T) {
	seen := map[string]bool{}
	p := DefaultPolicy()
	for range 200 {
		pw := Generate(TemporaryLength)
		if len(pw) != 20 || seen[pw] {
			t.Fatalf("a temporary password of %d characters, or seen before", len(pw))
		}
		seen[pw] = true
		if !lettersAndDigits(pw) {
			t.Fatal("a temporary password without a letter or a digit")
		}
		for _, c := range pw {
			if !strings.ContainsRune(temporaryAlphabet, c) {
				t.Fatal("a temporary password with a character outside the alphabet")
			}
		}
		for _, v := range p.Check(pw, User{}) {
			if v.Rule != RuleContext { // "meshi" may come up by chance
				t.Fatalf("a temporary password breaks %s", v.Rule)
			}
		}
	}
	if n := len(Generate(0)); n != 2 {
		t.Errorf("Generate(0) has %d characters, want 2", n)
	}
	// Every character of the alphabet comes up: no bias toward a part.
	counts := map[rune]int{}
	for range 2000 {
		for _, c := range Generate(20) {
			counts[c]++
		}
	}
	if len(counts) != len(temporaryAlphabet) {
		t.Errorf("%d characters of %d came up", len(counts), len(temporaryAlphabet))
	}
}
