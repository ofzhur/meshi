//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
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

// keepRights gives the new file f the owner, the group and the rights of the file
// old, whose place it takes. Without its group it gives none of its rights to
// one: only root may give a file to a group that this user is not in.
func keepRights(f *os.File, old fs.FileInfo) error {
	mode := old.Mode().Perm()
	if sys, ok := old.Sys().(*syscall.Stat_t); ok && f.Chown(int(sys.Uid), int(sys.Gid)) != nil {
		if uid, _ := Owner(old); uid != os.Geteuid() {
			return errors.New("it belongs to another user, who would lose it")
		}
		mode &^= 0o070
	}
	return f.Chmod(mode)
}
