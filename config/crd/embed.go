// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package crd embeds meshi's CRDs. The database store (internal/sqlstore)
// takes the kinds it keeps from them, with their schemas, defaults and
// rules.
package crd

import "embed"

// Bases are the CRD files of bases/, which make generate writes from the
// API types.
//
//go:embed bases/*.yaml
var Bases embed.FS
