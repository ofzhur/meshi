// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"testing"
)

func TestLoopbackNames(t *testing.T) {
	for url, want := range map[string]bool{
		"http://localhost:8080":           true,
		"http://127.0.0.1:8080":           true,
		"HTTP://LocalHost":                true,
		"http://[::1]:8080":               true,
		"https://localhost:8080":          false,
		"https://meshi.example.com":       false,
		"http://127.0.0.1.example.com":    false,
		"http://localhost.example.com:80": false,
		"":                                false,
		"://":                             false,
	} {
		got := LoopbackNames(url)
		if want != slices.Equal(got, []string{"localhost", "127.0.0.1", "::1"}) || !want && got != nil {
			t.Errorf("of %q: %v", url, got)
		}
	}
	LoopbackNames("http://localhost")[0] = "evil.example"
	if got := LoopbackNames("http://localhost"); got[0] != "localhost" {
		t.Error("a caller changes the names for everybody")
	}
}
