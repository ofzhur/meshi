// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"os"

	"golang.org/x/sys/unix"
)

// maxSocketName is the longest name of a socket: 104 bytes with the zero
// at the end.
const maxSocketName = 103

// peerOf is the user of the process at the other end of the socket fd.
// known is false where the system does not tell.
func peerOf(fd int) (uid int, known bool, err error) {
	c, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, true, err
	}
	return int(c.Uid), true, nil
}

// isTerminal says whether f is a terminal, where a person can answer.
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}
