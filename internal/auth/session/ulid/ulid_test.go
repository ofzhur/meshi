// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ulid

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestKnownValue(t *testing.T) {
	// The ULID specification's example time, 1469918176385 ms, is
	// 01ARYZ6S41 in upper case.
	at := time.UnixMilli(1469918176385)
	random := []byte{0x84, 0x66, 0x9b, 0x7b, 0x16, 0xd8, 0xa7, 0x2b, 0xdc, 0x9b}
	u, err := NewFrom(at, bytes.NewReader(random))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := u.String()[:10], "01aryz6s41"; got != want {
		t.Errorf("time part %q, want %q", got, want)
	}
	if !u.Time().Equal(at) {
		t.Errorf("Time() = %s, want %s", u.Time(), at)
	}
	back, err := Parse(u.String())
	if err != nil {
		t.Fatal(err)
	}
	if back != u {
		t.Errorf("Parse(String()) = %x, want %x", back, u)
	}
}

func TestEdges(t *testing.T) {
	var zero ULID
	if got := zero.String(); got != strings.Repeat("0", Len) {
		t.Errorf("zero = %q", got)
	}
	var full ULID
	for i := range full {
		full[i] = 0xff
	}
	if got, want := full.String(), "7"+strings.Repeat("z", Len-1); got != want {
		t.Errorf("all ones = %q, want %q", got, want)
	}
	for _, u := range []ULID{zero, full} {
		back, err := Parse(u.String())
		if err != nil || back != u {
			t.Errorf("Parse(%q) = %x, %v", u.String(), back, err)
		}
	}
}

func TestNewIsRandomAndOrdered(t *testing.T) {
	base := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	seen := map[string]bool{}
	prev := ""
	for i := range 1000 {
		u, err := New(base.Add(time.Duration(i) * time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		s := u.String()
		if len(s) != Len || s != strings.ToLower(s) {
			t.Fatalf("%q is not 26 lower-case characters", s)
		}
		if seen[s] {
			t.Fatalf("%q twice", s)
		}
		seen[s] = true
		if s <= prev {
			t.Fatalf("%q does not sort after %q", s, prev)
		}
		prev = s
	}
}

func TestTimeRange(t *testing.T) {
	if _, err := New(time.Unix(-1, 0)); err == nil {
		t.Error("a time before 1970 was accepted")
	}
	if _, err := New(time.UnixMilli(maxTime + 1)); err == nil {
		t.Error("a time past 48 bits was accepted")
	}
	if _, err := New(time.UnixMilli(maxTime)); err != nil {
		t.Errorf("the last millisecond: %v", err)
	}
}

func TestShortRandom(t *testing.T) {
	if _, err := NewFrom(time.Now(), bytes.NewReader([]byte{1, 2, 3})); err == nil {
		t.Error("NewFrom accepted 3 random bytes")
	}
}

func TestParseRefuses(t *testing.T) {
	good := "01jf3k9w2q8x7ah4m6bdt5r0zc"
	if _, err := Parse(good); err != nil {
		t.Fatalf("Parse(%q): %v", good, err)
	}
	for _, s := range []string{
		"",
		good[:25],
		good + "0",
		strings.ToUpper(good),
		"81jf3k9w2q8x7ah4m6bdt5r0zc", // first character past 7
		"01jf3k9w2q8x7ah4m6bdt5r0zi", // i is not in the alphabet
		"01jf3k9w2q8x7ah4m6bdt5r0zl",
		"01jf3k9w2q8x7ah4m6bdt5r0zo",
		"01jf3k9w2q8x7ah4m6bdt5r0zu",
		"01jf3k9w2q8x7ah4m6bdt5r0z-",
		"01jf3k9w2q8x7ah4m6bdt5r0z\x00",
	} {
		_, err := Parse(s)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("Parse(%q) = %v, want ErrInvalid", s, err)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add("01jf3k9w2q8x7ah4m6bdt5r0zc")
	f.Add("7zzzzzzzzzzzzzzzzzzzzzzzzz")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		u, err := Parse(s)
		if err != nil {
			return
		}
		if u.String() != s {
			t.Fatalf("Parse(%q).String() = %q", s, u.String())
		}
	})
}
