//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"fmt"
	"os/signal"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// TestUpdateWithoutRoom: when the copy does not get onto the disk whole,
// the database stays as it was, nothing of the copy is left, and the error
// says what to do. A limit on the size of files takes the place of the full
// disk: SQLite sees a write that fails in the middle of the copy.
func TestUpdateWithoutRoom(t *testing.T) {
	opts := fileOptions(t)
	log := &logLines{}
	opts.Log = log.logger()
	fill(t, opts, "robot-main-1")
	s := openTest(t, opts)
	large(t, s, 8)
	closeTest(t, s)
	makeOlder(t, opts.File)
	before := rowsIn(t, opts.File)

	signal.Ignore(syscall.SIGXFSZ) // the write returns an error then
	defer signal.Reset(syscall.SIGXFSZ)
	var was unix.Rlimit
	must(t, unix.Getrlimit(unix.RLIMIT_FSIZE, &was))
	limit := was
	limit.Cur = 4 << 20
	must(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &limit))
	s, err := Open(t.Context(), opts)
	must(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &was))
	if err == nil {
		closeTest(t, s)
		t.Fatal("the database was updated without a copy")
	}
	wantText(t, fmt.Sprint(err), "opening the database ", "this one updates it only once there is a copy of it from before",
		"Writing the copy ", "meshi.db.for-"+olderRelease+"-", "make room on it", "Nothing has changed, and the older meshi still opens the database")
	if got := copiesOf(t, opts.File); len(got) != 0 {
		t.Errorf("left are the copies %q", got)
	}
	if got := rowsIn(t, opts.File); got != before {
		t.Errorf("the database has\n%s\nand had\n%s", got, before)
	}

	// With room again it goes on by itself.
	if got := contents(t, opts); got != holds("robot-main-1") {
		t.Errorf("the database holds %s", got)
	}
	if got := copiesOf(t, opts.File); len(got) != 1 {
		t.Errorf("the copies are %q", got)
	}
}
