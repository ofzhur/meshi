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

// OtherOwner says whether a file or directory belongs to another user than
// the one who runs this process, and to whom. root does not count: root
// can do everything with every file anyway.
func OtherOwner(st fs.FileInfo) (uid int, other bool) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	uid = int(sys.Uid)
	return uid, uid != 0 && uid != os.Geteuid()
}
