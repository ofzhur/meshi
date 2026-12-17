// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// source is something of other people that the binary has in it, and the
// directory with its licence.
type source struct{ name, dir string }

// licenceFiles are the names of the files that come with a copy.
var licenceFiles = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice|patents)`)

// writeLicences writes the licences of everything that the binary has in
// it. Something without one is an error: meshi may not go out with it.
func writeLicences(name string) error {
	modules, err := goModules()
	if err != nil {
		return err
	}
	packages, err := npmPackages("ui")
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("meshi contains Go, the Go modules and the npm packages below, each under its\nown licence. THIRD_PARTY_NOTICES.md lists what else it contains.\n")
	for _, s := range slices.Concat(modules, packages) {
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			return fmt.Errorf("the licence of %s: %w", s.name, err)
		}
		fmt.Fprintf(&b, "\n%s\n%s\n", strings.Repeat("=", 72), s.name)
		found := false
		for _, e := range entries {
			if !e.Type().IsRegular() || !licenceFiles.MatchString(e.Name()) {
				continue
			}
			text, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
			if err != nil {
				return err
			}
			found = true
			fmt.Fprintf(&b, "\n--- %s\n\n%s\n", e.Name(), strings.TrimSpace(strings.ReplaceAll(string(text), "\r\n", "\n")))
		}
		if !found {
			return fmt.Errorf("%s has no licence in %s", s.name, s.dir)
		}
	}
	return os.WriteFile(name, []byte(b.String()), 0o644)
}

// goModules are Go itself and the modules that the binary is built from, on
// either system.
func goModules() ([]source, error) {
	out, err := exec.Command("go", "env", "GOVERSION", "GOROOT").Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	version, root, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if _, err := os.Stat(filepath.Join(root, "LICENSE")); err != nil {
		root = filepath.Dir(root) // where Homebrew has it
	}
	modules := map[string]string{}
	for _, system := range []string{"linux", "darwin"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/meshi")
		cmd.Env = append(os.Environ(), "GOOS="+system, "CGO_ENABLED=0")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		for line := range strings.Lines(string(out)) {
			if name, dir, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
				modules[name] = dir
			}
		}
	}
	sources := []source{{"Go " + version, root}}
	for _, name := range slices.Sorted(maps.Keys(modules)) {
		sources = append(sources, source{name, modules[name]})
	}
	return sources, nil
}

// npmPackages are the packages that the build of the UI in dir bundles:
// those that are there for more than development, and Tailwind CSS, whose
// styles it has.
func npmPackages(dir string) ([]source, error) {
	text, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
	if err != nil {
		return nil, err
	}
	var lock struct {
		Packages map[string]struct {
			Version string
			Dev     bool
		}
	}
	if err := json.Unmarshal(text, &lock); err != nil {
		return nil, fmt.Errorf("%s/package-lock.json: %w", dir, err)
	}
	const modules = "node_modules/"
	var sources []source
	for _, path := range slices.Sorted(maps.Keys(lock.Packages)) {
		p := lock.Packages[path]
		if path == "" || p.Dev && path != modules+"tailwindcss" {
			continue
		}
		name := path[strings.LastIndex(path, modules)+len(modules):]
		sources = append(sources, source{name + " " + p.Version, filepath.Join(dir, filepath.FromSlash(path))})
	}
	return sources, nil
}
