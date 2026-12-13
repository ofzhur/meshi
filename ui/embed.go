// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package ui holds the web UI's build (dist, made by `npm run build`),
// embedded into the meshi binary.
package ui

import (
	"embed"
	"fmt"
	"io/fs"
)

// dist is the build. A checkout without one holds only dist/.gitkeep,
// which keeps the directory and this package compiling.
//
//go:embed all:dist
var dist embed.FS

// Dist returns the UI's build with index.html and assets/ at its root.
// Without a build it holds only .gitkeep (no index.html).
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// fs.Sub fails only on an invalid path; "dist" is a valid one.
		panic(fmt.Sprintf("ui: opening the embedded dist directory: %v", err))
	}
	return sub
}
