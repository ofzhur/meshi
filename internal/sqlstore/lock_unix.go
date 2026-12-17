//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"os"

	"golang.org/x/sys/unix"
)

// errLockHeld is the system's error when somebody else has the lock.
const errLockHeld = unix.EWOULDBLOCK

// noFollow has an open fail for a symbolic link.
const noFollow = unix.O_NOFOLLOW

// lockFile takes the lock of f, or fails at once when another process, or
// another open file of this one, has it.
func lockFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
