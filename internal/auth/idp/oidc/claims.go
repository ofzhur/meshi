// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package oidc

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"time"
)

// claims are the claims of an ID token or a userinfo answer, each kept as
// JSON until it is read: providers differ in the types they send.
type claims map[string]json.RawMessage

// parseClaims reads a JSON object of claims.
func parseClaims(b []byte) (claims, error) {
	var c claims
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if c == nil {
		c = claims{}
	}
	return c, nil
}

// has says whether the claim is there and not null.
func (c claims) has(name string) bool {
	v, ok := c[name]
	return ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

// str is a claim that is a string, or a number in its JSON form.
func (c claims) str(name string) (string, bool) {
	v, ok := c[name]
	if !ok {
		return "", false
	}
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		return s, true
	}
	var n json.Number
	if err := json.Unmarshal(v, &n); err == nil {
		return n.String(), true
	}
	return "", false
}

// boolean is a claim that is true, or the string "true" (some providers
// send email_verified as a string).
func (c claims) boolean(name string) bool {
	v, ok := c[name]
	if !ok {
		return false
	}
	var b bool
	if err := json.Unmarshal(v, &b); err == nil {
		return b
	}
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		b, _ := strconv.ParseBool(s)
		return b
	}
	return false
}

// strs is a claim that is a list of strings (other entries skipped), or
// one string.
func (c claims) strs(name string) []string {
	v, ok := c[name]
	if !ok {
		return nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(v, &list); err != nil {
		if s, ok := c.str(name); ok && s != "" {
			return []string{s}
		}
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// unix is a claim that is a time in seconds since the epoch.
func (c claims) unix(name string) (time.Time, bool) {
	v, ok := c[name]
	if !ok {
		return time.Time{}, false
	}
	var f float64
	if err := json.Unmarshal(v, &f); err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > 1e11 {
		return time.Time{}, false
	}
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(frac*1e9)), true
}

// object is a claim that is a JSON object.
func (c claims) object(name string) (claims, bool) {
	v, ok := c[name]
	if !ok {
		return nil, false
	}
	var o claims
	if err := json.Unmarshal(v, &o); err != nil || o == nil {
		return nil, false
	}
	return o, true
}

// first is the first of names that is a string claim and not empty.
func (c claims) first(names []string) string {
	for _, n := range names {
		if s, ok := c.str(n); ok && s != "" {
			return s
		}
	}
	return ""
}

// names are the claims' names.
func (c claims) names() []string {
	out := make([]string, 0, len(c))
	for k := range c {
		out = append(out, k)
	}
	return out
}
