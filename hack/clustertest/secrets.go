// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"sync"
)

// secrets are texts that may stand in no log, event or condition: the
// credentials of the accounts, and what the clusters' machine configurations
// keep to themselves.
type secrets struct {
	mu    sync.Mutex
	parts map[string][]string
}

// enough is how long a piece of a secret is that no other text has by chance.
const enough = 16

// add has find look for a secret, in every form that a program would write it:
// as it is, in base64, and in parts where it has lines, as a key has.
func (s *secrets) add(name, value string) {
	value = strings.TrimSpace(value)
	parts := []string{value, base64.StdEncoding.EncodeToString([]byte(value))}
	texts := []string{value}
	if plain, err := base64.StdEncoding.DecodeString(value); err == nil && bytes.Contains(plain, []byte("-----BEGIN")) {
		texts = append(texts, string(plain))
	}
	for _, text := range texts {
		for _, line := range strings.Split(text, "\n") {
			if line = strings.TrimSpace(line); !strings.HasPrefix(line, "-----") {
				parts = append(parts, line)
			}
		}
	}
	if quoted, err := json.Marshal(value); err == nil {
		parts = append(parts, strings.Trim(string(quoted), `"`))
	}
	parts = slices.DeleteFunc(parts, func(p string) bool { return len(p) < enough })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parts == nil {
		s.parts = map[string][]string{}
	}
	s.parts[name] = append(s.parts[name], parts...)
}

// find names the secrets of which a text has something.
func (s *secrets) find(text []byte) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []string
	for name, parts := range s.parts {
		if slices.ContainsFunc(parts, func(p string) bool { return bytes.Contains(text, []byte(p)) }) {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	return found
}

// count is how many secrets find looks for.
func (s *secrets) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.parts)
}
