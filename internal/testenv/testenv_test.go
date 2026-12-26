// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package testenv

import (
	"errors"
	"strings"
	"testing"
)

// TestSelection: a suite skips when its store cannot run here, and fails
// when somebody selected that store, or one that there is not.
func TestSelection(t *testing.T) {
	for _, c := range []struct {
		store, assets string
		skip, fail    string // what the reason or the error says
	}{
		{store: "", skip: "KUBEBUILDER_ASSETS is not set"},
		{store: "envtest", fail: noAssets},
		{store: "envtest", assets: "bin/k8s"},
		{store: "sqlite"},
		{store: "postgres", fail: "MESHI_TEST_POSTGRES is not set: the tests on PostgreSQL need the URL of a server, with a superuser (docs/development.md)"},
		{store: "sqlite3", fail: "MESHI_TEST_STORE=sqlite3: there are envtest, sqlite and postgres"},
		{store: "SQLite", assets: "bin/k8s", fail: "MESHI_TEST_STORE=SQLite: there are envtest, sqlite and postgres"},
	} {
		t.Setenv(storeVariable, c.store)
		t.Setenv("KUBEBUILDER_ASSETS", c.assets)
		t.Setenv("MESHI_TEST_POSTGRES", "")
		if testing.Short() {
			c.skip = "-short"
		}
		if got := SkipReason(); c.skip == "" && got != "" || !strings.Contains(got, c.skip) {
			t.Errorf("%+v: the reason to skip is %q", c, got)
		}
		if c.fail == "" {
			continue
		}
		stores := []Store{""}
		if _, err := Selected(); err != nil {
			stores = append(stores, SQLite) // also for a test that names its store itself
		}
		for _, own := range stores {
			if _, err := (&Environment{Store: own}).Start(); err == nil || err.Error() != c.fail {
				t.Errorf("%+v: the start with the store %q says %v", c, own, err)
			}
		}
	}
}

// TestDatabaseLog: the errors, and not the word about the new key that
// every database begins with.
func TestDatabaseLog(t *testing.T) {
	var out strings.Builder
	log := databaseLog(&out)
	log.Info("made a new key")
	log.Error(errors.New("disk I/O error"), "the database failed")
	if got := out.String(); strings.Contains(got, "key") || !strings.Contains(got, "disk I/O error") || !strings.Contains(got, "the database failed") {
		t.Errorf("the log has %q", got)
	}
}

// TestNewName: as many names as many suites make, and none twice. Of five
// random characters alone some would be the same.
func TestNewName(t *testing.T) {
	seen := map[string]bool{}
	for range 20000 {
		name := newName("meshi-test-")
		if seen[name] {
			t.Fatalf("%s came twice", name)
		}
		seen[name] = true
	}
}
