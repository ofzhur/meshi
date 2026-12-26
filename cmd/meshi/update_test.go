// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"database/sql"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// older has the database of a stopped meshi say that a release before this
// version has written it.
func (s *site) older() {
	s.t.Helper()
	db, err := sql.Open("sqlite", "file:"+s.file("meshi.db"))
	if err != nil {
		s.t.Fatal(err)
	}
	_, err = db.ExecContext(s.t.Context(), `UPDATE meta SET object_version = object_version - 1`)
	if err := errors.Join(err, db.Close()); err != nil {
		s.t.Fatal(err)
	}
}

// copies are the databases from before an update.
func (s *site) copies() []string {
	s.t.Helper()
	names, err := filepath.Glob(s.file("meshi.db.for-*"))
	if err != nil {
		s.t.Fatal(err)
	}
	return names
}

// TestUpdate updates a database as people do, with a new version on what
// an older one has written: by a command or by the start, whichever comes
// first. It says where the copy is, and the copy can be put back.
func TestUpdate(t *testing.T) {
	const n = 3
	said := regexp.MustCompile(`"msg":"WARNING: this meshi has brought the database up to date,[^\n]*"copy":"([^"]+)"`)
	s := newSite(t)
	s.secretsIn(n)
	s.older()
	if code, out, errs := s.command("", "database", "check"); code != 0 || len(s.copies()) != 0 || said.MatchString(errs) {
		t.Errorf("a check updates the database, or fails: the code %d\n%s%s", code, out, errs)
	}
	// Nor does a command with another name of the key file.
	s.refuses("there is no key file", "user", "list", "--database-key-file="+s.file("other.key"))
	if names := s.copies(); len(names) != 0 {
		t.Errorf("a command that was refused has left %q", names)
	}

	code, out, errs := s.command("", "user", "list")
	first := s.copies()
	if m := said.FindStringSubmatch(errs); code != 0 || len(first) != 1 || m == nil || m[1] != first[0] || strings.Contains(out, "WARNING") {
		t.Fatalf("the command ended with %d, the copies are %q, and it said\n%s%s", code, first, out, errs)
	}
	m := s.start(nil)
	if said.MatchString(m.log.String()) {
		t.Errorf("the start says it again:\n%s", m.log)
	}
	m.stop()

	// Back, and on again with the start.
	s.must("", "database", "restore", first[0], "--yes")
	m = s.start(nil)
	names := s.copies()
	if len(names) != 2 || !slices.Contains(names, first[0]) {
		t.Errorf("the copies are %q", names)
	}
	if found := said.FindAllStringSubmatch(m.log.String(), -1); len(found) != 1 || found[0][1] == first[0] || !slices.Contains(names, found[0][1]) {
		t.Errorf("the start says of the copies %q", found)
	}
	s.checkPrivate("after the update")
	s.checkNoLeak("after the update")
	m.stop()
	s.checkSecretsIn(n)
	if again := s.copies(); !slices.Equal(again, names) {
		t.Errorf("without an update the copies became %q", again)
	}
}
