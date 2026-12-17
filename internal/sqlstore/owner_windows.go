// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import "io/fs"

// OtherOwner says whether a file or directory belongs to another user than
// the one who runs this process. Windows keeps no such number in a file's
// information.
func OtherOwner(fs.FileInfo) (uid int, other bool) { return 0, false }
