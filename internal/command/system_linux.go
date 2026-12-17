// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"os"

	"golang.org/x/sys/unix"
)

// maxSocketName is the longest name of a socket: 108 bytes with the zero
// at the end.
const maxSocketName = 107

// peerOf is the user of the process at the other end of the socket fd.
// known is false where the system does not tell.
func peerOf(fd int) (uid int, known bool, err error) {
	c, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, true, err
	}
	return int(c.Uid), true, nil
}

// isTerminal says whether f is a terminal, where a person can answer.
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}
