// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"net/url"
	"strings"
	"testing"
	"unicode"
)

// FuzzReturnPath checks that every return path ReturnPath accepts
// resolves to meshi's own origin, whatever page it is resolved against,
// and that it is a fixed point.
func FuzzReturnPath(f *testing.F) {
	for _, s := range []string{
		"", "/", "/hosts", "/hosts/", "/hosts?ns=lab", "//example.com", "/\\example.com", "/.//example.com",
		"/..//example.com", "https://example.com", "javascript:alert(1)", "/\t/example.com", "/%2F%2Fexample.com",
		"/a/../../b", "/@example.com", "/:80", "/?//x", "/#//x", "/a?b#c", "/　/x", "/%5C%5Cexample.com",
	} {
		f.Add(s)
	}
	bases := []*url.URL{
		mustParse(f, "https://meshi.example.com/"),
		mustParse(f, "https://meshi.example.com/admin/users/alice"),
		mustParse(f, "http://localhost:5173/hosts/"),
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got := ReturnPath(raw)
		if got == "/" {
			return
		}
		if len(got) > MaxReturnLength || !strings.HasPrefix(got, "/") || strings.HasPrefix(got, "//") || strings.ContainsRune(got, '\\') {
			t.Fatalf("ReturnPath(%q) = %q", raw, got)
		}
		for _, c := range got {
			if unicode.IsControl(c) {
				t.Fatalf("ReturnPath(%q) = %q holds a control character", raw, got)
			}
		}
		if again := ReturnPath(got); again != got {
			t.Fatalf("ReturnPath(%q) = %q, but ReturnPath of that is %q", raw, got, again)
		}
		ref, err := url.Parse(got)
		if err != nil {
			t.Fatalf("ReturnPath(%q) = %q does not parse: %v", raw, got, err)
		}
		for _, base := range bases {
			res := base.ResolveReference(ref)
			if res.Scheme != base.Scheme || res.Host != base.Host || res.User != nil {
				t.Fatalf("ReturnPath(%q) = %q resolves to %s against %s", raw, got, res, base)
			}
		}
	})
}

func mustParse(f *testing.F, s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		f.Fatal(err)
	}
	return u
}
