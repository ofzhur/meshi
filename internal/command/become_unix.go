//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"os/user"
	"strconv"
	"syscall"
)

// become makes this process, which is root's, one of the user uid, for good.
// The groups come first: nobody but root can change them. A user whom the system
// has no name for has the group with the same number and no other one, as a
// container gives it.
func become(uid int) error {
	gid := uid
	var groups []int
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		if n, err := strconv.Atoi(u.Gid); err == nil {
			gid = n
		}
		ids, _ := u.GroupIds() // without them there is the one above
		for _, id := range ids {
			if n, err := strconv.Atoi(id); err == nil {
				groups = append(groups, n)
			}
		}
	}
	if err := syscall.Setgroups(groups); err != nil || len(groups) == 0 {
		// Some systems take a few only.
		if err := syscall.Setgroups([]int{gid}); err != nil {
			return err
		}
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	return syscall.Setuid(uid)
}
