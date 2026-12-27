// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package totp

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
)

// rfcSeed is the SHA-1 seed of RFC 6238's appendix B and RFC 4226's
// appendix D.
var rfcSeed = []byte("12345678901234567890")

// RFC 4226, appendix D: HOTP values of counters 0 to 9.
func TestHOTPVectors(t *testing.T) {
	want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for c, w := range want {
		if got := hotp(rfcSeed, uint64(c), 6); got != w {
			t.Errorf("HOTP(%d) = %s, want %s", c, got, w)
		}
	}
}

// RFC 6238, appendix B: the SHA-1 rows, 8 digits as the RFC prints them,
// and their last 6 digits as Verify computes them.
func TestRFC6238Vectors(t *testing.T) {
	for _, v := range []struct {
		unix int64
		step int64
		code string
	}{
		{59, 0x1, "94287082"},
		{1111111109, 0x23523EC, "07081804"},
		{1111111111, 0x23523ED, "14050471"},
		{1234567890, 0x273EF07, "89005924"},
		{2000000000, 0x3F940AA, "69279037"},
		{20000000000, 0x27BC86AA, "65353130"},
	} {
		at := time.Unix(v.unix, 0)
		if got := StepAt(at); got != v.step {
			t.Errorf("StepAt(%d) = %#x, want %#x", v.unix, got, v.step)
		}
		if got := hotp(rfcSeed, uint64(v.step), 8); got != v.code {
			t.Errorf("TOTP 8 digits at %d = %s, want %s", v.unix, got, v.code)
		}
		six := v.code[2:]
		if got := CodeAt(rfcSeed, v.step); got != six {
			t.Errorf("CodeAt at %d = %s, want %s", v.unix, got, six)
		}
		step, ok := Verify(rfcSeed, six, at, 0)
		if !ok || step != v.step {
			t.Errorf("Verify at %d = %d, %v; want %d, true", v.unix, step, ok, v.step)
		}
	}
}

func TestStepAt(t *testing.T) {
	for _, tc := range []struct {
		unix int64
		step int64
	}{
		{0, 0}, {29, 0}, {30, 1}, {59, 1}, {60, 2}, {-1, -1}, {-30, -1}, {-31, -2},
	} {
		if got := StepAt(time.Unix(tc.unix, 0)); got != tc.step {
			t.Errorf("StepAt(%d) = %d, want %d", tc.unix, got, tc.step)
		}
	}
	if StepAt(time.Unix(59, 999999999)) != 1 {
		t.Error("StepAt rounds fractions of a second up")
	}
}

// One step either way is accepted; two steps are not.
func TestWindow(t *testing.T) {
	seed := NewSeed()
	now := time.Unix(1_800_000_000, 0)
	cur := StepAt(now)
	for _, tc := range []struct {
		offset int64
		ok     bool
	}{
		{-2, false}, {-1, true}, {0, true}, {1, true}, {2, false},
	} {
		step, ok := Verify(seed, CodeAt(seed, cur+tc.offset), now, 0)
		if ok != tc.ok {
			// A code of a step outside the window can equal one inside by
			// chance (one in a million); then the test says so.
			if CodeAt(seed, cur+tc.offset) == CodeAt(seed, cur-1) || CodeAt(seed, cur+tc.offset) == CodeAt(seed, cur) || CodeAt(seed, cur+tc.offset) == CodeAt(seed, cur+1) {
				t.Skip("codes of two steps are equal by chance")
			}
			t.Errorf("offset %d: ok = %v, want %v", tc.offset, ok, tc.ok)
		}
		if ok && step != cur+tc.offset {
			t.Errorf("offset %d: step = %d, want %d", tc.offset, step, cur+tc.offset)
		}
	}
	// The edges of a step: a code of the previous step works until the
	// end of the current one.
	start := time.Unix(cur*30, 0)
	if _, ok := Verify(seed, CodeAt(seed, cur-1), start.Add(29*time.Second), 0); !ok {
		t.Error("the previous step's code is refused before the current step ends")
	}
	if _, ok := Verify(seed, CodeAt(seed, cur-1), start.Add(60*time.Second), 0); ok && CodeAt(seed, cur-1) != CodeAt(seed, cur+1) {
		t.Error("a code two steps old is accepted")
	}
}

// A code is accepted only for a step later than the last one accepted:
// the same code twice, or an older one after a newer, is refused.
func TestReplay(t *testing.T) {
	seed := NewSeed()
	now := time.Unix(1_800_000_000, 0)
	cur := StepAt(now)
	code := CodeAt(seed, cur)

	step, ok := Verify(seed, code, now, 0)
	if !ok || step != cur {
		t.Fatalf("first use = %d, %v", step, ok)
	}
	if _, ok := Verify(seed, code, now, step); ok {
		t.Error("the same code is accepted twice")
	}
	if _, ok := Verify(seed, CodeAt(seed, cur-1), now, step); ok {
		t.Error("an older code is accepted after a newer one")
	}
	next, ok := Verify(seed, CodeAt(seed, cur+1), now, step)
	if !ok || next != cur+1 {
		t.Errorf("the next step's code = %d, %v; want %d, true", next, ok, cur+1)
	}
	if _, ok := Verify(seed, code, now.Add(30*time.Second), next); ok {
		t.Error("an older code is accepted after the next step's")
	}
}

func TestNormalizeCode(t *testing.T) {
	for _, tc := range []struct {
		in, out string
		ok      bool
	}{
		{"123456", "123456", true},
		{"123 456", "123456", true},
		{" 123-456\t", "123456", true},
		{"012345", "012345", true},
		{"12345", "", false},
		{"1234567", "", false},
		{"12345a", "", false},
		{"", "", false},
		{"\uff11\uff12\uff13\uff14\uff15\uff16", "", false},
		{"123456\n", "", false},
		{strings.Repeat(" ", 100) + "123456", "", false},
	} {
		out, ok := NormalizeCode(tc.in)
		if out != tc.out || ok != tc.ok {
			t.Errorf("NormalizeCode(%q) = %q, %v; want %q, %v", tc.in, out, ok, tc.out, tc.ok)
		}
	}
	seed := NewSeed()
	now := time.Unix(1_800_000_000, 0)
	c := CodeAt(seed, StepAt(now))
	if _, ok := Verify(seed, c[:3]+" "+c[3:], now, 0); !ok {
		t.Error("a code typed in two groups is refused")
	}
}

func TestSeed(t *testing.T) {
	a, b := NewSeed(), NewSeed()
	if len(a) != SeedSize || bytes.Equal(a, b) {
		t.Fatal("seeds are not 20 random bytes")
	}
	enc := EncodeSeed(rfcSeed)
	if enc != "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" {
		t.Errorf("EncodeSeed = %s", enc)
	}
	for _, s := range []string{enc, strings.ToLower(enc), "GEZD GNBV GY3T QOJQ GEZD GNBV GY3T QOJQ", enc + "===="} {
		got, err := DecodeSeed(s)
		if err != nil || !bytes.Equal(got, rfcSeed) {
			t.Errorf("DecodeSeed of a form of the seed: %v", err)
		}
	}
	for _, s := range []string{"", "GEZDGNBV", enc + "A", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJ1", enc[:31] + "!"} {
		_, err := DecodeSeed(s)
		if !errors.Is(err, ErrMalformedSeed) {
			t.Errorf("DecodeSeed accepted malformed seed of %d characters", len(s))
		}
		if err != nil && strings.Contains(err.Error(), "GEZD") {
			t.Error("the error shows the seed")
		}
	}
}

func TestURI(t *testing.T) {
	got := URI("meshi (meshi.example.com)", "alice", rfcSeed)
	want := "otpauth://totp/meshi%20%28meshi.example.com%29:alice?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=meshi%20%28meshi.example.com%29&algorithm=SHA1&digits=6&period=30"
	if got != want {
		t.Errorf("URI =\n%s\nwant\n%s", got, want)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" || u.Path != "/meshi (meshi.example.com):alice" {
		t.Errorf("parsed: scheme %q host %q path %q", u.Scheme, u.Host, u.Path)
	}
	q := u.Query()
	if q.Get("issuer") != "meshi (meshi.example.com)" || q.Get("secret") != EncodeSeed(rfcSeed) || q.Get("digits") != "6" || q.Get("period") != "30" || q.Get("algorithm") != "SHA1" {
		t.Errorf("query: %v", q)
	}
	// A colon in the issuer or the account would split the label.
	got = URI("a:b", "c:d+e&f", rfcSeed)
	if !strings.HasPrefix(got, "otpauth://totp/a%3Ab:c%3Ad%2Be%26f?") || !strings.Contains(got, "&issuer=a%3Ab&") {
		t.Errorf("URI with colons = %s", got)
	}
}

// FuzzTOTPCode: Verify never panics on any input; it accepts a code only
// when the code, normalised, is the code of a step in the window later
// than lastStep, and then returns that step.
func FuzzTOTPCode(f *testing.F) {
	now := time.Unix(1_800_000_000, 0)
	cur := StepAt(now)
	for _, s := range []string{
		CodeAt(rfcSeed, cur), CodeAt(rfcSeed, cur-1), CodeAt(rfcSeed, cur+1), CodeAt(rfcSeed, cur+2),
		"", "000000", "123 456", "12345", "1234567", "abcdef", "\uff11\uff12\uff13\uff14\uff15\uff16", "\x00\x00\x00\x00\x00\x00",
	} {
		f.Add(s, int64(0))
		f.Add(s, cur)
	}
	f.Fuzz(func(t *testing.T, code string, lastStep int64) {
		step, ok := Verify(rfcSeed, code, now, lastStep)
		norm, valid := NormalizeCode(code)
		if valid && (len(norm) != Digits || strings.Trim(norm, "0123456789") != "") {
			t.Fatalf("NormalizeCode gave %q", norm)
		}
		var want int64
		var wantOK bool
		if valid {
			for s := cur - Skew; s <= cur+Skew; s++ {
				if s > lastStep && CodeAt(rfcSeed, s) == norm {
					want, wantOK = s, true
				}
			}
		}
		if ok != wantOK || step != want {
			t.Fatalf("Verify = %d, %v; want %d, %v", step, ok, want, wantOK)
		}
	})
}

// OffBy finds the time of a code that Verify refuses, up to ten minutes either
// way, and no further.
func TestOffBy(t *testing.T) {
	seed := []byte("0123456789abcdefghij")
	now := time.Unix(1_800_000_007, 0)
	cur := StepAt(now)
	for d := int64(-23); d <= 23; d++ {
		code := CodeAt(seed, cur+d)
		off, ok := OffBy(seed, code[:3]+" "+code[3:], now)
		want := d < -Skew && d >= -20 || d > Skew && d <= 20
		if ok != want || ok && off != time.Duration(d)*Period {
			t.Errorf("a code %d steps from now: off by %s, %v; want %v", d, off, ok, want)
		}
		if _, taken := Verify(seed, code, now, 0); taken && ok {
			t.Errorf("a code %d steps from now is taken, and off by %s too", d, off)
		}
	}
	for _, code := range []string{"", "12345", "abcdef", "1234567"} {
		if off, ok := OffBy(seed, code, now); ok {
			t.Errorf("%q is off by %s", code, off)
		}
	}

	// The seed has a code twice within ten minutes: the nearer time counts.
	steps := map[string]int64{}
	for step := cur; ; step++ {
		code := CodeAt(seed, step)
		before, ok := steps[code]
		steps[code] = step
		if !ok || step-before < 2*Skew+4 || step-before > 20 {
			continue
		}
		for _, d := range []int64{Skew + 1, -(Skew + 1)} {
			// d steps from one of the two times, and further from the other.
			at := before - d
			if d < 0 {
				at = step - d
			}
			if off, ok := OffBy(seed, code, time.Unix(at*int64(Period/time.Second), 0)); !ok || off != time.Duration(d)*Period {
				t.Errorf("a code %d steps from now, and of another time: off by %s, %v", d, off, ok)
			}
		}
		return
	}
}
