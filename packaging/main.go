// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command packaging builds the files of a release that run meshi without
// Kubernetes, from the root of the repository, into dist/:
//
//		go run ./packaging -nfpm-version v2.48.0 -version v0.1.0              # make dist
//		go run ./packaging -nfpm-version v2.48.0 -version v0.1.0 -packages    # make packages
//
//	  - meshi_0.1.0_linux_amd64.tar.gz and the like for linux and darwin,
//	    amd64 and arm64: the binary with the licences, and for linux the
//	    service's unit and settings;
//	  - meshi_0.1.0_amd64.deb, meshi-0.1.0-1.x86_64.rpm and the like;
//	  - compose.yaml, compose.https.yaml and Caddyfile, with the image of
//	    this version;
//	  - SHA256SUMS of these.
//
// With -packages it builds the deb and rpm packages only. They come from
// nfpm, which it builds into a temporary directory. Two runs for one commit
// write the same files.
package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func main() {
	b := builder{}
	var archs string
	flag.StringVar(&b.version, "version", "", "the version, such as v0.1.0 or what git describe says")
	flag.StringVar(&b.out, "out", "dist", "the directory to write to")
	flag.StringVar(&archs, "arch", "amd64,arm64", "the architectures")
	flag.BoolVar(&b.packagesOnly, "packages", false, "only the deb and rpm packages")
	flag.StringVar(&b.nfpmVersion, "nfpm-version", "", "the version of nfpm, such as v2.48.0")
	show := flag.Bool("show-versions", false, "build nothing, and print the arguments as the packages have them in their versions")
	flag.BoolVar(&b.dirty, "dirty", false, "take a version that ends with -dirty")
	flag.Parse()
	b.archs = strings.Split(archs, ",")
	run := b.run
	if *show {
		run = func() error { return showVersions(flag.Args()) }
	}
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "packaging: %v\n", err)
		os.Exit(1)
	}
}

// builder builds the files of one version.
type builder struct {
	version, out, nfpmVersion string
	archs                     []string
	packagesOnly, dirty       bool

	// work is a temporary directory.
	work string
	// release is the version as the names of the files have it, and
	// packaged as the packages do.
	release, packaged string
	// time is the one of the commit, which all files get.
	time time.Time
}

func (b *builder) run() (err error) {
	if strings.HasSuffix(b.version, "-dirty") && !b.dirty {
		return fmt.Errorf("the version %s is of no commit: commit the changes first, give a version, or say that it does not matter (make dist FORCE=1)", b.version)
	}
	if b.release, b.packaged, err = versions(b.version); err != nil {
		return err
	}
	if b.nfpmVersion == "" {
		return errors.New("-nfpm-version is missing: the Makefile has the version (NFPM_VERSION)")
	}
	if err := checkUI(filepath.Join("ui", "dist")); err != nil {
		return err
	}
	if b.time, err = commitTime(); err != nil {
		return err
	}
	if b.work, err = os.MkdirTemp("", "meshi-packaging-"); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(b.work)) }()
	if err := b.empty(); err != nil {
		return err
	}
	if err := writeLicences(b.licences()); err != nil {
		return err
	}
	systems := []string{"linux", "darwin"}
	if b.packagesOnly {
		systems = systems[:1]
	}
	for _, system := range systems {
		for _, arch := range b.archs {
			if err := command([]string{"GOOS=" + system, "GOARCH=" + arch, "VERSION=" + b.version}, filepath.Join("hack", "build.sh"), b.binary(system, arch)); err != nil {
				return err
			}
			if !b.packagesOnly {
				if err := b.archive(system, arch); err != nil {
					return err
				}
			}
		}
	}
	if err := b.packages(); err != nil {
		return err
	}
	if !b.packagesOnly {
		if err := b.compose(); err != nil {
			return err
		}
	}
	return b.checksums()
}

func (b *builder) binary(system, arch string) string {
	return filepath.Join(b.work, "meshi-"+system+"-"+arch)
}

// licences is the file with the licences of what is in the binary.
func (b *builder) licences() string { return filepath.Join(b.work, "THIRD_PARTY_LICENSES") }

// built are the names of the files that this program writes.
var built = regexp.MustCompile(`^(meshi[_-].*\.(tar\.gz|deb|rpm)|compose\.yaml|compose\.https\.yaml|Caddyfile|SHA256SUMS)$`)

// empty removes what an earlier run has left in the output directory.
func (b *builder) empty() error {
	if err := os.MkdirAll(b.out, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(b.out)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if built.MatchString(e.Name()) {
			if err := os.Remove(filepath.Join(b.out, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// archive writes the archive for one system.
func (b *builder) archive(system, arch string) error {
	files := []file{
		{"meshi", b.binary(system, arch), 0o755},
		{"LICENSE", "LICENSE", 0o644},
		{"THIRD_PARTY_NOTICES.md", "THIRD_PARTY_NOTICES.md", 0o644},
		{"THIRD_PARTY_LICENSES", b.licences(), 0o644},
	}
	if system == "linux" {
		files = append(files,
			file{"meshi.service", filepath.Join("packaging", "meshi.service"), 0o644},
			file{"meshi.env", filepath.Join("packaging", "meshi.env"), 0o644})
	}
	name := fmt.Sprintf("meshi_%s_%s_%s", b.release, system, arch)
	return writeArchive(filepath.Join(b.out, name+".tar.gz"), name, files, b.time)
}

// rpmArchs are the names that rpm has for go's architectures.
var rpmArchs = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}

// packages writes the deb and rpm packages.
func (b *builder) packages() error {
	if err := command([]string{"GOBIN=" + b.work, "CGO_ENABLED=0"}, "go", "install", "github.com/goreleaser/nfpm/v2/cmd/nfpm@"+b.nfpmVersion); err != nil {
		return err
	}
	for _, arch := range b.archs {
		for format, name := range map[string]string{
			"deb": fmt.Sprintf("meshi_%s_%s.deb", b.release, arch),
			"rpm": fmt.Sprintf("meshi-%s-1.%s.rpm", b.release, rpmArchs[arch]),
		} {
			env := []string{
				"ARCH=" + arch, "VERSION=" + b.packaged, "BINARY=" + b.binary("linux", arch), "LICENCES=" + b.licences(),
				"SOURCE_DATE_EPOCH=" + strconv.FormatInt(b.time.Unix(), 10),
			}
			if err := command(env, filepath.Join(b.work, "nfpm"), "package", "--config", filepath.Join("packaging", "nfpm.yaml"), "--packager", format, "--target", filepath.Join(b.out, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// developmentImage is the image that the files in deploy/compose name, as
// make docker-build VERSION=dev tags it.
const developmentImage = "image: ghcr.io/ofzhur/meshi:dev\n"

// compose writes the files for Docker Compose.
func (b *builder) compose() error {
	dir := filepath.Join("deploy", "compose")
	for _, name := range []string{"compose.yaml", "compose.https.yaml", "Caddyfile"} {
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if strings.HasSuffix(name, ".yaml") {
			if n := bytes.Count(text, []byte(developmentImage)); n != 1 {
				return fmt.Errorf("%s has %d lines %q, and not one", filepath.Join(dir, name), n, developmentImage)
			}
			text = bytes.Replace(text, []byte(developmentImage), []byte("image: ghcr.io/ofzhur/meshi:"+b.version+"\n"), 1)
		}
		if err := os.WriteFile(filepath.Join(b.out, name), text, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// checksums writes SHA256SUMS, for sha256sum -c, of the files that the
// output directory has.
func (b *builder) checksums() error {
	entries, err := os.ReadDir(b.out)
	if err != nil {
		return err
	}
	var sums strings.Builder
	for _, e := range entries {
		if !built.MatchString(e.Name()) {
			continue
		}
		text, err := os.ReadFile(filepath.Join(b.out, e.Name()))
		if err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(text), e.Name())
		fmt.Println(filepath.Join(b.out, e.Name()))
	}
	return os.WriteFile(filepath.Join(b.out, "SHA256SUMS"), []byte(sums.String()), 0o644)
}

// assets are the files that index.html loads.
var assets = regexp.MustCompile(`(?:src|href)="/?(assets/[^"]+)"`)

// checkUI refuses a directory without a build of the UI, which the binary
// would have too.
func checkUI(dist string) error {
	index, err := os.ReadFile(filepath.Join(dist, "index.html"))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s has no build of the UI, so meshi would have none: make ui-deps ui-build", dist)
	}
	if err != nil {
		return err
	}
	found := assets.FindAllSubmatch(index, -1)
	if len(found) == 0 {
		return fmt.Errorf("%s loads no assets, so it is no build of the UI: make ui-deps ui-build", filepath.Join(dist, "index.html"))
	}
	for _, m := range found {
		if _, err := os.Stat(filepath.Join(dist, filepath.FromSlash(string(m[1])))); err != nil {
			return fmt.Errorf("the build of the UI is not complete: %w", err)
		}
	}
	return nil
}

// commitTime is the time that the files get: $SOURCE_DATE_EPOCH, else that
// of the commit.
func commitTime() (time.Time, error) {
	text := os.Getenv("SOURCE_DATE_EPOCH")
	if text == "" {
		out, err := exec.Command("git", "log", "-1", "--format=%ct").Output()
		if err != nil {
			return time.Time{}, fmt.Errorf("asking git for the time of the commit: %w (outside a checkout, set SOURCE_DATE_EPOCH)", err)
		}
		text = strings.TrimSpace(string(out))
	}
	seconds, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("the time of the files: %w", err)
	}
	return time.Unix(seconds, 0).UTC(), nil
}

// command runs a program with env added to this one's environment.
func command(env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Env = slices.Concat(os.Environ(), env)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(cmd.Args, " "), err)
	}
	return nil
}
