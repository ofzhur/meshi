//go:build !linux && !darwin

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import "os"

// maxSocketName is the longest name of a socket that every system takes.
const maxSocketName = 103

// peerOf is the user of the process at the other end of the socket fd.
// known is false where the system does not tell: there the rights on the
// socket alone keep others out.
func peerOf(int) (uid int, known bool, err error) { return 0, false, nil }

// isTerminal says whether f is a terminal, where a person can answer. Here
// nobody is asked: the commands want --yes.
func isTerminal(*os.File) bool { return false }
