// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package httpauth

import (
	"net/url"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxReturnLength is the longest return path meshi takes, in bytes.
const MaxReturnLength = 512

// ReturnPath is where a sign-in returns to: raw when it is a path on
// meshi, else "/". A path on meshi starts with one "/", not "//" or
// "/\", holds no scheme, no control character and no backslash, and is
// at most MaxReturnLength bytes. Its path part (before "?" or "#") is
// then cleaned (path.Clean, keeping a trailing slash) and checked again:
// "/.//example.com" becomes "/example.com". The UI uses the path with its
// router only, never with location.href.
func ReturnPath(raw string) string {
	if !onMeshi(raw) {
		return "/"
	}
	p, rest := raw, ""
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		p, rest = raw[:i], raw[i:]
	}
	cleaned := path.Clean(p)
	if strings.HasSuffix(p, "/") && cleaned != "/" {
		cleaned += "/"
	}
	out := cleaned + rest
	if !onMeshi(out) {
		return "/"
	}
	return out
}

// onMeshi says whether p is a path on meshi's own origin, by the rules
// of ReturnPath, before cleaning.
func onMeshi(p string) bool {
	if p == "" || len(p) > MaxReturnLength || p[0] != '/' || !utf8.ValidString(p) {
		return false
	}
	if strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") {
		return false
	}
	for _, c := range p {
		if c == '\\' || unicode.IsControl(c) || c == utf8.RuneError {
			return false
		}
	}
	u, err := url.Parse(p)
	return err == nil && u.Scheme == "" && u.Host == "" && u.User == nil && u.Opaque == ""
}
