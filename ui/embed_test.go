// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ui

import (
	"errors"
	"io/fs"
	"testing"
)

func TestDist(t *testing.T) {
	d := Dist()
	if _, err := fs.Stat(d, ".gitkeep"); err != nil {
		t.Fatalf("stat .gitkeep in the embedded dist: %v", err)
	}
	// index.html is there only after `npm run build`; when it is, the
	// assets it loads are too.
	_, err := fs.Stat(d, "index.html")
	switch {
	case err == nil:
		entries, err := fs.ReadDir(d, "assets")
		if err != nil {
			t.Fatalf("reading assets of the embedded build: %v", err)
		}
		if len(entries) == 0 {
			t.Fatal("the embedded build has index.html but no assets")
		}
	case errors.Is(err, fs.ErrNotExist):
		t.Log("no UI build embedded (dist holds only .gitkeep)")
	default:
		t.Fatalf("stat index.html in the embedded dist: %v", err)
	}
}
