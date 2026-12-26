// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"net/url"
	"slices"
	"strings"
)

// LoopbackNames are the names under which a browser reaches meshi at an http
// publicURL, which is of this machine: localhost, 127.0.0.1 and ::1. None of
// them can be the name of another site. nil for an https publicURL or none.
func LoopbackNames(publicURL string) []string {
	u, err := url.Parse(publicURL)
	if err != nil || !strings.EqualFold(u.Scheme, "http") || !isLoopback(u.Hostname()) {
		return nil
	}
	return slices.Clone(loopbackHosts)
}
