//go:build unix

// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// TestPrivateFiles: other users have no right on any of the files, also
// when the umask would give them some, and when somebody gave them some.
func TestPrivateFiles(t *testing.T) {
	old := unix.Umask(0)
	defer unix.Umask(old)
	opts := fileOptions(t)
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
	log := &logLines{}
	opts.Log = log.logger()
	s = openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("y", planted)))
	check("opened again")
	// The lock file is empty: nobody has read anything in it.
	if text := log.String(); strings.Count(text, "WARNING: other users had rights on this file") != 2 || strings.Contains(text, ".lock") {
		t.Errorf("the log warns of other files than the database and its key: %s", text)
	}
}

// TestReadOnlyFiles: a database that may not be written, as one copied
// back from a backup may be, is refused, and the start leaves nothing
// beside it that would fail the next one, when its rights are back. The
// error names the file that lacks them, also when it is one of SQLite's.
func TestReadOnlyFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("this user may write every file")
	}
	opts := fileOptions(t)
	s := openTest(t, opts)
	must(t, newClient(t, s).Create(t.Context(), newSecret("x", planted)))
	closeTest(t, s)
	wal, shm := opts.File+"-wal", opts.File+"-shm"

	must(t, os.Chmod(opts.File, 0o400))
	wantText(t, refused(t, opts), filepath.Base(opts.File)+": permission denied: the user who runs meshi needs the right to read and write this file")
	for _, name := range []string{wal, shm} {
		if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the refused start left %s (error %v)", name, err)
		}
	}
	must(t, os.Chmod(opts.File, 0o600))
	closeTest(t, openTest(t, opts))

	for _, name := range []string{wal, shm} {
		must(t, os.WriteFile(name, nil, 0o400))
		wantText(t, refused(t, opts), filepath.Base(name)+": permission denied: the user who runs meshi needs the right to read and write this file")
		must(t, os.Chmod(name, 0o600))
	}
	must(t, newClient(t, openTest(t, opts)).Create(t.Context(), newSecret("y", planted)))
}

// TestKeyFileOfAnotherUser: the log says once that a key file belongs to another
// user, however often it is read again, and also while it cannot be used. When
// somebody has changed the file, it says that again.
func TestKeyFileOfAnotherUser(t *testing.T) {
	log := &logLines{}
	r := &keyring{file: filepath.Join(t.TempDir(), "meshi.key"), shared: true, log: log.logger()}
	key := base64Key(t)
	must(t, os.WriteFile(r.file, []byte(key+"\n"), 0o600))
	keys, err := readKeys(r.file, r.log)
	must(t, err)
	r.hold(keys)
	// Its rights stay as they are then: only its owner can change them. So each
	// look begins again.
	must(t, os.Chmod(r.file, 0o644))
	const nobody = "65534"
	if out, err := exec.Command("sudo", "-n", "chown", nobody, r.file).CombinedOutput(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("%v: %s", err, out)
		}
		t.Skip("this test needs sudo without a password")
	}
	const owner = "this file belongs to another user"
	says := func(what string, want int) {
		t.Helper()
		for range 5 {
			r.refresh(false)
			_, err := r.find("aaaaaaaa")
			wantText(t, fmt.Sprint(err), "the key aaaaaaaa is not in the key file")
		}
		text := log.String()
		if n := strings.Count(text, owner); n != want {
			t.Errorf("%s: the log says it %d times, want %d:\n%s", what, n, want, text)
		}
		if strings.Count(text, "the key file of the database cannot be used") != 1 {
			t.Errorf("%s: the log does not say once that the file cannot be used:\n%s", what, text)
		}
	}
	says("the same file", 1)
	if out, err := exec.Command("sudo", "-n", "sh", "-c", "echo '"+base64Key(t)+"' >> '"+r.file+"'").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	says("a file that has changed", 2)
}

// ownedFile is a file of the user uid.
type ownedFile struct {
	fs.FileInfo
	uid int
}

func (f ownedFile) Sys() any { return &syscall.Stat_t{Uid: uint32(f.uid)} }

// TestOtherOwner: whose files are nobody else's are root's and one's own.
func TestOtherOwner(t *testing.T) {
	st, err := os.Stat(t.TempDir())
	must(t, err)
	if uid, other := OtherOwner(st); other || uid != os.Geteuid() {
		t.Errorf("a directory of one's own belongs to %d, another: %v", uid, other)
	}
	for uid, want := range map[int]bool{0: false, os.Geteuid(): false, os.Geteuid() + 1: true} {
		if got, other := OtherOwner(ownedFile{st, uid}); got != uid || other != want {
			t.Errorf("a file of %d belongs to %d, another: %v, want %v", uid, got, other, want)
		}
	}
}
