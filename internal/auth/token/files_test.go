// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package token

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/auth/authz"
)

// TestFilesReplace: a new token is there in one step, for this user only,
// with the directory when there is none, and where a symbolic link leads.
func TestFilesReplace(t *testing.T) {
	f := Files{Dir: filepath.Join(t.TempDir(), "tokens")}
	if had, err := f.Replace(authz.RoleAdmin); had || err != nil {
		t.Fatalf("the first one: %v %v", had, err)
	}
	first, err := f.Show(authz.RoleAdmin)
	if err != nil || len(first) != 2*tokenBytes {
		t.Fatalf("a token of %d characters (%v)", len(first), err)
	}
	// Files that others could read before become private.
	if err := os.Chmod(f.Where(authz.RoleAdmin), 0o644); err != nil {
		t.Fatal(err)
	}
	if had, err := f.Replace(authz.RoleAdmin); !had || err != nil {
		t.Fatalf("the second one: %v %v", had, err)
	}
	if second, err := f.Show(authz.RoleAdmin); err != nil || second == first {
		t.Errorf("the token has not changed (%v)", err)
	}
	if runtime.GOOS != "windows" {
		for name, want := range map[string]fs.FileMode{f.Dir: 0o700, f.Where(authz.RoleAdmin): 0o600} {
			if st, err := os.Stat(name); err != nil || st.Mode().Perm() != want {
				t.Errorf("%s has the mode %v (%v)", name, st.Mode(), err)
			}
		}
		elsewhere := filepath.Join(t.TempDir(), "viewer-token")
		if err := errors.Join(os.WriteFile(elsewhere, []byte("placeholder\n"), 0o600), os.Symlink(elsewhere, f.Where(authz.RoleViewer))); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Replace(authz.RoleViewer); err != nil {
			t.Fatal(err)
		}
		if st, err := os.Lstat(f.Where(authz.RoleViewer)); err != nil || st.Mode().Type() != fs.ModeSymlink {
			t.Errorf("the link is %v now (%v)", st.Mode(), err)
		}
		if b, err := os.ReadFile(elsewhere); err != nil || len(strings.TrimSpace(string(b))) != 2*tokenBytes {
			t.Errorf("where the link leads there are %d bytes (%v)", len(b), err)
		}
	}
	if entries, err := os.ReadDir(f.Dir); err != nil || len(entries) > 2 {
		t.Errorf("the directory has %v (%v)", entries, err)
	}
	if err := f.Make(authz.RoleAdmin); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Make over a file: %v", err)
	}
}

// TestFilesShow: what is no token is not shown as one, nor repeated in the
// error.
func TestFilesShow(t *testing.T) {
	f := Files{Dir: t.TempDir()}
	if _, err := f.Show(authz.RoleAdmin); err == nil || !strings.Contains(err.Error(), "there is no file "+f.Where(authz.RoleAdmin)) {
		t.Errorf("without a file: %v", err)
	}
	for _, c := range []struct {
		text, want string
		has        bool
	}{
		{"\n", "is empty", false},
		{"planted-too-short\n", "holds 17 characters, which is too short", true},
		{VerifierPrefix + strings.Repeat("a", 64), "holds only the SHA-256", true},
		{strings.Repeat("x", MaxFileSize+1), "holds more than", false}, // which turns the role off
	} {
		writeFile(t, f.Where(authz.RoleAdmin), c.text)
		got, err := f.Show(authz.RoleAdmin)
		if err == nil || got != "" || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "planted") {
			t.Errorf("%.20q: %q %v, want %q", c.text, got, err, c.want)
		}
		if f.Has(authz.RoleAdmin) != c.has {
			t.Errorf("%.20q: Has is %v", c.text, !c.has)
		}
	}
	if f.Has(authz.RoleViewer) {
		t.Error("a role without a file has something in it")
	}
}
