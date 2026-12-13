// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package version holds meshi's version, stamped at build time:
//
//	go build -ldflags "-X github.com/ofzhur/meshi/internal/version.Version=v0.1.0" ./cmd/meshi
package version

// Version is meshi's version; "dev" for a build that was not stamped.
var Version = "dev"
