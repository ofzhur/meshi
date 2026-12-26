// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspecttest

import "strings"

// AsksDiskUse says whether a command line is one of those that ask whether the
// server's disks are in use for writing (inspect.DiskUseCommand,
// HoldDisksCommand and ReleaseDisksCommand, which this package cannot import).
func AsksDiskUse(line string) bool { return strings.HasPrefix(line, "sh -s -- disks-") }

// DiskUseAnswer is what a rescue system answers to one of them: a line for each
// of the uses, with its fields as inspect.DiskUse has them, or "unclean", the
// device and the UUID of a file system; none for disks that nothing uses.
func DiskUseAnswer(uses ...[]string) string {
	var b strings.Builder
	for _, use := range append(uses[:len(uses):len(uses)], []string{"end"}) {
		fields := append([]string{"meshi-disks"}, use...)
		for len(fields) < 5 {
			fields = append(fields, "")
		}
		b.WriteString(strings.Join(fields, "\t") + "\n")
	}
	return b.String()
}
