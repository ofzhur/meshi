// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// drivers are the modules of the drivers, and how the names of the files
// begin that may import them: those of the driver's dialect.
var drivers = map[string]string{
	"modernc.org/sqlite":      "internal/sqlstore/sqlite",
	"github.com/jackc/pgx/v5": "internal/sqlstore/postgres",
}

// TestDriver: nothing in meshi but its dialect knows a database's driver. So
// everything that depends on the kind of database is in those files, or in
// the interface. (A test may know the driver: some need the codes of its
// errors.)
func TestDriver(t *testing.T) {
	root := filepath.Join("..", "..")
	imports := map[string]int{}
	must(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "node_modules" || name != ".." && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		file, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file = filepath.ToSlash(file)
		for _, spec := range parsed.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			for driver, files := range drivers {
				if imported != driver && !strings.HasPrefix(imported, driver+"/") {
					continue
				}
				imports[driver]++
				if !strings.HasPrefix(file, files) {
					t.Errorf("%s imports %s: only %s*.go may know it. What the store needs of it goes into the interface dialect", file, imported, files)
				}
			}
		}
		return nil
	}))
	for driver := range drivers {
		if imports[driver] == 0 {
			t.Errorf("no file imports %s: this test tests nothing", driver)
		}
	}
}
