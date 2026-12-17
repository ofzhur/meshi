// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"os"

	"golang.org/x/sys/windows"
)

// errLockHeld is the system's error when somebody else has the lock.
const errLockHeld = windows.ERROR_LOCK_VIOLATION

// noFollow has an open fail for a symbolic link on the other systems.
const noFollow = 0

// lockFile takes the lock of f, or fails at once when another process, or
// another open file of this one, has it.
func lockFile(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
}
