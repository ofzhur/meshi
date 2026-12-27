// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTerminalSettings: a terminal waits for a key as long as its session, unless
// the file says otherwise, and without publicURL nobody has one.
func TestTerminalSettings(t *testing.T) {
	for _, tc := range []struct {
		name      string
		doc       string
		on        bool
		max, idle time.Duration
	}{
		{"nothing about them", minimalFile, false, time.Hour, 15 * time.Minute},
		{"on", minimalFile + "terminal: {enabled: true}\n", true, time.Hour, 15 * time.Minute},
		{"as idle as the session", minimalFile + "sessions: {idleTimeout: 5m}\nterminal: {enabled: true}\n", true, time.Hour, 5 * time.Minute},
		{"its own times", minimalFile + "terminal: {enabled: true, maxDuration: 8h, idleTimeout: 2h}\n", true, 8 * time.Hour, 2 * time.Hour},
		{"without publicURL", header + "terminal: {enabled: true}\n", false, time.Hour, 15 * time.Minute},
	} {
		c := mustParse(t, tc.doc)
		if f := c.File.Terminal; c.TerminalsEnabled() != tc.on || f.MaxDuration.Duration != tc.max || f.IdleTimeout.Duration != tc.idle {
			t.Errorf("%s: on %t, %+v", tc.name, c.TerminalsEnabled(), f)
		}
	}
}

// TestTerminalsInTheLog: turning terminals on says in the log what else changes,
// and who still changes access; a provider that may not ask its people is named
// with what that means then.
func TestTerminalsInTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.yaml")
	write := func(doc string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	provider := "identityProviders:\n  - id: long\n    keycloak: {url: \"https://sso.example.com/\", realm: platform, restrictedByProvider: true}\n" +
		"    clientID: meshi\n    clientSecretRef: {name: s, key: k}\n    maxAuthAge: 12h\n"
	var logs logLines
	w := NewWatcher(path, WatcherOptions{Log: logs.logger(), Now: func() time.Time { return t0 }})
	expect := func(step string, want map[string]int) {
		t.Helper()
		w.Reload(context.Background())
		w.Reload(context.Background())
		for text, n := range want {
			if got := logs.count(text); got != n {
				t.Errorf("%s: %q is there %d times, want %d\n%s", step, text, got, n, strings.Join(logs.lines, "\n"))
			}
		}
	}
	const (
		on       = "terminals on hosts are on (terminal.enabled)"
		off      = "terminals on hosts are off (terminal.enabled)"
		nothing  = "terminal.enabled does nothing without publicURL"
		unasked  = "WARNING: the maxAuthAge of an identity provider is longer"
		notTaken = "While terminals are on, meshi does not take that for a second factor"
	)
	write(minimalFile + provider)
	expect("off", map[string]int{on: 0, off: 0, nothing: 0, unasked: 1, notTaken: 0})
	write(minimalFile + "terminal: {enabled: true}\n" + provider)
	expect("on", map[string]int{on: 1, off: 0, unasked: 2, notTaken: 1, "auth.yaml, meshi's commands and, on Kubernetes, kubectl still can": 1, `"maxDuration"="1h" "idleTimeout"="15m"`: 1})
	write(minimalFile)
	expect("off again", map[string]int{on: 1, off: 1, unasked: 2})
	write(header + "terminal: {enabled: true}\n")
	expect("without publicURL", map[string]int{on: 1, off: 1, nothing: 1})
}
