// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestVersions: what a tag, and a build after one, are called. That dpkg
// and rpm sort them so is in packaging/test/files.sh.
func TestVersions(t *testing.T) {
	for version, want := range map[string][2]string{
		"v0.2.0":                          {"0.2.0", "0.2.0"},
		"v0.2.0-rc.1":                     {"0.2.0-rc.1", "0.2.0~rc.1"},
		"v0.2.0-3-gabc1234":               {"0.2.0+3.gabc1234", "0.2.0+3.gabc1234"},
		"v0.2.0-rc.1-3-gabc1234":          {"0.2.0-rc.1+3.gabc1234", "0.2.0~rc.1+3.gabc1234"},
		"v0.2.0-rc.1-3-gabc1234-dirty":    {"0.2.0-rc.1+3.gabc1234.dirty", "0.2.0~rc.1+3.gabc1234.dirty"},
		"v0.2.0-dirty":                    {"0.2.0+dirty", "0.2.0+dirty"},
		"v10.20.30-alpha.2-100-g0123abcd": {"10.20.30-alpha.2+100.g0123abcd", "10.20.30~alpha.2+100.g0123abcd"},
	} {
		release, packaged, err := versions(version)
		if err != nil || release != want[0] || packaged != want[1] {
			t.Errorf("%s: %q and %q (%v), want %q", version, release, packaged, err, want)
		}
	}
	for _, version := range []string{"", "dev", "deb9859", "deb9859-dirty", "0.2.0", "v0.2", "v0.2.0-rc_1", "v0.2.0+build", "v0.2.0 ", "v0.2.0/../x"} {
		if release, packaged, err := versions(version); err == nil || !strings.Contains(err.Error(), "use a tag such as v0.2.0") {
			t.Errorf("%q: %q and %q (%v)", version, release, packaged, err)
		}
	}
}

// TestArchive: the files have their rights and belong to root, and two
// archives of the same are the same.
func TestArchive(t *testing.T) {
	dir := t.TempDir()
	program, text := filepath.Join(dir, "program"), filepath.Join(dir, "text")
	for _, name := range []string{program, text} {
		if err := os.WriteFile(name, []byte("this is "+filepath.Base(name)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Unix(1797500000, 0).UTC()
	write := func(name string) []byte {
		t.Helper()
		if err := writeArchive(filepath.Join(dir, name), "meshi_0.2.0_linux_amd64", []file{{"meshi", program, 0o755}, {"LICENSE", text, 0o644}}, at); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := write("a.tar.gz")
	if err := os.Chtimes(program, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, write("b.tar.gz")) {
		t.Error("two archives of the same files differ")
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		name, text string
		mode       int64
	}{{"meshi_0.2.0_linux_amd64/", "", 0o755}, {"meshi_0.2.0_linux_amd64/meshi", "this is program", 0o755}, {"meshi_0.2.0_linux_amd64/LICENSE", "this is text", 0o644}}
	r := tar.NewReader(z)
	for _, w := range want {
		h, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(r)
		if err != nil || h.Name != w.name || string(text) != w.text || h.Mode != w.mode || h.Uid != 0 || h.Uname != "root" || !h.ModTime.Equal(at) {
			t.Errorf("%+v with %q (%v), want %+v", h, text, err, w)
		}
	}
	if h, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("there is also %+v (%v)", h, err)
	}
}

// TestCheckUI: a binary without the UI, or with a part of it, is not built.
func TestCheckUI(t *testing.T) {
	dist := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(dist, name)), 0o755), os.WriteFile(filepath.Join(dist, name), []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(want string) {
		t.Helper()
		if err := checkUI(dist); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %s", err, want)
		}
	}
	write(".gitkeep", "")
	refused("make ui-deps ui-build")
	write("index.html", "<html></html>")
	refused("loads no assets")
	write("index.html", `<script type="module" src="/assets/index-1.js"></script><link rel="stylesheet" href="/assets/index-2.css">`)
	write("assets/index-1.js", "x")
	refused("index-2.css")
	write("assets/index-2.css", "x")
	if err := checkUI(dist); err != nil {
		t.Error(err)
	}
}

// TestRefused: what is of no commit, or no version, is refused before
// anything is built or removed.
func TestRefused(t *testing.T) {
	out := t.TempDir()
	old := filepath.Join(out, "SHA256SUMS")
	if err := os.WriteFile(old, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for version, want := range map[string]string{"v0.2.0-dirty": "FORCE=1", "v0.2.0-3-gabc1234-dirty": "FORCE=1", "deb9859": "use a tag", "v0.2.0": "-nfpm-version is missing"} {
		if err := (&builder{version: version, out: out}).run(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", version, err)
		}
	}
	if _, err := os.Stat(old); err != nil {
		t.Error(err)
	}
}

// TestCompose: the files of a release name its image, and nothing else in
// them changes.
func TestCompose(t *testing.T) {
	t.Chdir("..")
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "mine.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b := builder{version: "v0.2.0-rc.1", out: out}
	if err := b.compose(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"compose.yaml", "compose.https.yaml", "Caddyfile"} {
		source, err := os.ReadFile(filepath.Join("deploy", "compose", name))
		if err != nil {
			t.Fatal(err)
		}
		text, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.ReplaceAll(string(source), "ghcr.io/ofzhur/meshi:dev", "ghcr.io/ofzhur/meshi:v0.2.0-rc.1"); string(text) != want {
			t.Errorf("%s is\n%s", name, text)
		}
	}
	if err := b.checksums(); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if err != nil || strings.Count(string(sums), "\n") != 3 || strings.Contains(string(sums), "mine") {
		t.Errorf("the sums are\n%s(%v)", sums, err)
	}
	if err := b.empty(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 1 || entries[0].Name() != "mine.txt" {
		t.Errorf("after emptying there are %v (%v)", entries, err)
	}
}

// TestLicences: every part of the binary has its licence. It needs the UI's
// npm packages.
func TestLicences(t *testing.T) {
	t.Chdir("..")
	if _, err := os.Stat(filepath.Join("ui", "node_modules", "react")); err != nil {
		t.Skip("the UI's packages are not installed (make ui-deps)")
	}
	name := filepath.Join(t.TempDir(), "licences")
	if err := writeLicences(name); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\nGo go1.", "\nk8s.io/client-go v", "\nmodernc.org/sqlite v", "\nreact 1", "\ntailwindcss ", "\nCopyright 2009 The Go Authors."} {
		if !bytes.Contains(text, []byte(want)) {
			t.Errorf("it lacks %q", want)
		}
	}
}
