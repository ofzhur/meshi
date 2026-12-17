//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// TestPrivateFiles: other users have no right on any of the files, also
// when the umask would give them some, and when somebody gave them some.
func TestPrivateFiles(t *testing.T) {
	old := unix.Umask(0)
	defer unix.Umask(old)
	opts := testOptions(t)
	check := func(when string) {
		t.Helper()
		files, err := os.ReadDir(filepath.Dir(opts.File))
		must(t, err)
		var names []string
		for _, f := range files {
			st, err := f.Info()
			must(t, err)
			names = append(names, f.Name())
			if st.Mode().Perm() != 0o600 {
				t.Errorf("%s, %s has the mode %v", when, f.Name(), st.Mode())
			}
		}
		if got := strings.Join(names, " "); got != "meshi.db meshi.db-shm meshi.db-wal meshi.db.lock meshi.key" {
			t.Errorf("%s, there are %s", when, got)
		}
	}
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
	check("new")
	closeTest(t, s)

	for _, name := range []string{opts.File, opts.File + ".lock", opts.KeyFile} {
		must(t, os.Chmod(name, 0o644))
	}
	s = openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("y", planted)))
	check("opened again")
}
