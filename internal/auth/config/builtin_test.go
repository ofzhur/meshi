// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/auth/audit"
)

// TestBuiltIn: the settings without a file are those of a file with the same
// three lines, and none of them is below its floor but the second factor when
// somebody has turned it off.
func TestBuiltIn(t *testing.T) {
	for _, second := range []bool{true, false} {
		c, err := BuiltIn("http://127.0.0.1:8080", second)
		if err != nil {
			t.Fatal(err)
		}
		l := c.File.Local
		if !c.BuiltIn || !c.SessionsEnabled() || !l.Enabled || l.Bootstrap.Username != "admin" || c.MFARequired() != second || len(c.File.RoleBindings) != 0 || len(c.Providers) != 0 {
			t.Errorf("second factor %v: %+v", second, c.File)
		}
		text := "apiVersion: auth.meshi.zhurko.de/v1alpha1\nkind: AuthConfig\npublicURL: http://127.0.0.1:8080\nlocal: {enabled: true, bootstrap: {username: admin}"
		want := FloorMinLength
		if !second {
			text += ", mfa: {required: false}, password: {minLength: 15}"
			want = FloorMinLengthNoMFA
		}
		file, err := Parse([]byte(text + "}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if g, w := file.File.Local.Password, l.Password; g != w {
			t.Errorf("second factor %v: the rules for passwords are %+v, and with a file %+v", second, w, g)
		}
		if g, w := file.File.Sessions, c.File.Sessions; g != w {
			t.Errorf("second factor %v: the sessions are %+v, and with a file %+v", second, w, g)
		}
		if int(l.Password.MinLength) < want {
			t.Errorf("second factor %v: a password has %d characters at least, want %d", second, l.Password.MinLength, want)
		}
		var below []string
		for _, b := range c.BelowFloor {
			below = append(below, b.Setting)
		}
		// Without a second factor PCI DSS asks for a new password every 90 days
		// too. The settings page says both.
		if got := strings.Join(below, " "); second && got != "" || !second && got != "mfa.required password.maxAge" {
			t.Errorf("second factor %v: below their floor are %q", second, got)
		}
	}
	// A password never goes over http in the network.
	for _, url := range []string{"http://192.0.2.7:8080", "http://meshi.example.com", ""} {
		if c, err := BuiltIn(url, true); err == nil && url != "" {
			t.Errorf("%s: %+v", url, c.File)
		}
	}
}

// TestBuiltInWatcher: the settings come with the first Reload, as those of a
// file do, with the same words in the audit log and the same warnings, and
// once.
func TestBuiltInWatcher(t *testing.T) {
	c, err := BuiltIn("http://127.0.0.1:8080", false)
	if err != nil {
		t.Fatal(err)
	}
	var logs logLines
	rec := &audit.MemoryRecorder{}
	w := NewBuiltInWatcher(c, WatcherOptions{Log: logs.logger(), Recorder: rec})
	if w.Current().SessionsEnabled() {
		t.Error("the settings are there before the first read")
	}
	var seen []*Config
	w.Subscribe(func(c *Config) { seen = append(seen, c) })
	for range 3 {
		if got := w.Reload(context.Background()); got != c || !w.Valid() {
			t.Errorf("the settings are %+v, valid %v", got, w.Valid())
		}
	}
	if len(seen) != 2 || seen[1] != c {
		t.Errorf("the subscriber saw %d settings", len(seen))
	}
	ev := rec.Named(audit.ConfigLoaded)
	if len(ev) != 1 || ev[0].Target.Name != "built-in" || ev[0].Details["secondFactor"] != "false" || !strings.Contains(ev[0].Details["belowFloor"], "mfa.required=false") {
		t.Errorf("the audit log has %+v", ev)
	}
	if n := logs.count("WARNING auth setting below its floor: mfa.required=false"); n != 1 {
		t.Errorf("%d lines warn of it", n)
	}
	if value(t, configBelowFloor.WithLabelValues("mfa.required")) != 1 {
		t.Error("the metric does not know of it")
	}
}
