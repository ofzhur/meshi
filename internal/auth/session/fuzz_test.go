// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package session

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/meshi/internal/auth/keyring"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/secrets/memory"
)

func FuzzSessionCookie(f *testing.F) {
	c, err := NewCookie(t0, nil)
	if err != nil {
		f.Fatal(err)
	}
	v := c.Value()
	for _, seed := range []string{
		v,
		"v1.s-01jf3k9w2q8x7ah4m6bdt5r0zc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"v1.s-01JF3K9W2Q8X7AH4M6BDT5R0ZC.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"v1.s-81jf3k9w2q8x7ah4m6bdt5r0zc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"v1.s-01jf3k9w2q8x7ah4m6bdt5r0zc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAB",
		"v1.s-01jf3k9w2q8x7ah4m6bdt5r0zc.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA==",
		"",
		"v1..",
		strings.Repeat("v1.", 25),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		c, err := ParseCookie(value)
		if err != nil {
			if len(value) == 75 && strings.Contains(err.Error(), value[32:]) {
				t.Fatal("the error repeats the secret")
			}
			return
		}
		if c.Value() != value {
			t.Fatalf("ParseCookie(%q).Value() = %q", value, c.Value())
		}
		if !ValidName(c.Name) || !strings.HasPrefix(value, "v1."+c.Name+".") {
			t.Fatalf("name %q of %q", c.Name, value)
		}
		back, err := ParseCookie(c.Value())
		if err != nil || back.Name != c.Name || back.Verifier() != c.Verifier() {
			t.Fatal("a parsed cookie does not parse again")
		}
		if c.Time().Before(time.Unix(0, 0)) {
			t.Fatalf("time %s", c.Time())
		}
	})
}

func FuzzSealedCookie(f *testing.F) {
	now := t0
	clock := func() time.Time { return now }
	ring := keyring.New(keyring.Options{Store: memory.New(secrets.Kubernetes), Now: clock})
	if err := ring.Load(context.Background()); err != nil {
		f.Fatal(err)
	}
	type content struct {
		State string `json:"state"`
	}
	name := CookieName(LoginCookie, true)
	sealer := NewSealer(ring, func() time.Time { return now.Add(-time.Minute) })
	originals := map[string]content{}
	for _, state := range []string{"", "a", strings.Repeat("s", 300)} {
		v, err := sealer.Seal(keyring.LoginSeal, name, content{State: state})
		if err != nil {
			f.Fatal(err)
		}
		originals[v] = content{State: state}
		f.Add(name, v)
		f.Add(CookieName(StepCookie, true), v)
		f.Add(name, v[:len(v)-1])
		f.Add(name, v+"A")
		f.Add(name, strings.Replace(v, "v1.", "v2.", 1))
	}
	f.Add(name, "v1.k-01jf3k9w2q8x7ah4m6bdt5r0zc.AAAA")
	f.Add(name, "v1.k-zzzzzzzzzzzzzzzzzzzzzzzzzz.AAAA")
	f.Add(name, "")
	opener := NewSealer(ring, clock)
	f.Fuzz(func(t *testing.T, cookieName, value string) {
		var out content
		at, err := opener.Open(context.Background(), keyring.LoginSeal, cookieName, value, 0, &out)
		if err != nil {
			if !errors.Is(err, ErrSealedInvalid) && !errors.Is(err, ErrSealedExpired) && !errors.Is(err, keyring.ErrUnavailable) {
				t.Fatalf("Open: %v", err)
			}
			if len(value) > 20 && strings.Contains(err.Error(), value) {
				t.Fatal("the error repeats the value")
			}
			return
		}
		want, ok := originals[value]
		if !ok || cookieName != name {
			t.Fatalf("Open accepted a value it did not seal: name %q, value %q", cookieName, value)
		}
		if out != want || !at.Equal(now.Add(-time.Minute)) {
			t.Fatalf("Open = %+v at %s", out, at)
		}
	})
}
