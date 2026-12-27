//go:build !unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import "errors"

// become makes this process one of another user. Here no user is root.
func become(int) error { return errors.ErrUnsupported }
