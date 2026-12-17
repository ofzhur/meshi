//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"io/fs"
	"os"
	"syscall"
)

// Owner is the user who owns a file or directory.
func Owner(st fs.FileInfo) (uid int, ok bool) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(sys.Uid), true
}

// OtherOwner says whether a file or directory belongs to another user than
// the one who runs this process, and to whom. root does not count: root
// can do everything with every file anyway.
func OtherOwner(st fs.FileInfo) (uid int, other bool) {
	uid, ok := Owner(st)
	return uid, ok && uid != 0 && uid != os.Geteuid()
}
