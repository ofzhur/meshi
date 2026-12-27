// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"io/fs"
	"os"
)

// Owner is the user who owns a file or directory. Windows keeps no such
// number in a file's information.
func Owner(fs.FileInfo) (uid int, ok bool) { return 0, false }

// OtherOwner says whether a file or directory belongs to another user than
// the one who runs this process.
func OtherOwner(fs.FileInfo) (uid int, other bool) { return 0, false }

// keepRights has nothing to do: a new file has the rights that its directory
// gives.
func keepRights(*os.File, fs.FileInfo) error { return nil }
