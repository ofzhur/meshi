// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func parse(t *testing.T, args ...string) Options {
	t.Helper()
	o := DefaultOptions()
	fs := flag.NewFlagSet("meshi", flag.ContinueOnError)
	o.BindFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parsing %v: %v", args, err)
	}
	return o
}

func TestFlagsDefaults(t *testing.T) {
	o, err := parse(t).Complete()
	if err != nil {
		t.Fatal(err)
	}
	want := Options{
		APIBindAddress: ":8080", HealthProbeBindAddress: ":8081", MetricsBindAddress: ":8082",
		DefaultNamespace: "default", DefaultSyncInterval: 15 * time.Minute, MaxConcurrentOperations: 4,
		AuthMode: "token", TokensDir: "/etc/meshi/tokens",
	}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("defaults:\n got %+v\nwant %+v", o, want)
	}
}

func TestFlagsAll(t *testing.T) {
	o, err := parse(t,
		"--api-bind-address=127.0.0.1:9080", "--health-probe-bind-address=:9081", "--metrics-bind-address=0",
		"--leader-elect", "--leader-election-namespace=meshi-system", "--watch-namespaces= team-a,team-b,,team-a ",
		"--default-namespace=team-b", "--default-sync-interval=30m", "--max-concurrent-operations=8",
		"--auth-mode=none", "--tokens-dir=/run/tokens", "--ui-dir=/srv/ui",
	).Complete()
	if err != nil {
		t.Fatal(err)
	}
	want := Options{
		APIBindAddress: "127.0.0.1:9080", HealthProbeBindAddress: ":9081", MetricsBindAddress: "0",
		LeaderElect: true, LeaderElectionNamespace: "meshi-system", WatchNamespaces: []string{"team-a", "team-b"},
		DefaultNamespace: "team-b", DefaultSyncInterval: 30 * time.Minute, MaxConcurrentOperations: 8,
		AuthMode: "none", TokensDir: "/run/tokens", UIDir: "/srv/ui",
	}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("flags:\n got %+v\nwant %+v", o, want)
	}
}

func TestDefaultNamespaceFromWatchNamespaces(t *testing.T) {
	o, err := parse(t, "--watch-namespaces=team-a,team-b").Complete()
	if err != nil {
		t.Fatal(err)
	}
	if o.DefaultNamespace != "team-a" {
		t.Errorf("default namespace %q, want the first watched one, team-a", o.DefaultNamespace)
	}
	// Zero values take the defaults too (programs that embed the manager).
	o, err = Options{APIBindAddress: ":8080", TokensDir: "/t"}.Complete()
	if err != nil {
		t.Fatal(err)
	}
	if o.DefaultNamespace != "default" || o.DefaultSyncInterval != 15*time.Minute || o.MaxConcurrentOperations != 4 || o.AuthMode != "token" {
		t.Errorf("zero values: %+v", o)
	}
}

func TestOptionsRefused(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--auth-mode=basic"}, `--auth-mode "basic": use token or none`},
		{[]string{"--tokens-dir="}, "--tokens-dir is empty"},
		{[]string{"--api-bind-address=0"}, "--api-bind-address is empty"},
		{[]string{"--default-sync-interval=30s"}, "--default-sync-interval 30s is shorter than 1m0s"},
		{[]string{"--max-concurrent-operations=-1"}, "--max-concurrent-operations -1"},
		{[]string{"--watch-namespaces=Team_A"}, `--watch-namespaces: "Team_A" is not a namespace name`},
		{[]string{"--default-namespace=a.b"}, `--default-namespace: "a.b" is not a namespace name`},
		{[]string{"--leader-election-namespace=-x"}, `--leader-election-namespace: "-x" is not a namespace name`},
		{[]string{"--watch-namespaces=team-a", "--default-namespace=default"}, `--default-namespace "default" is not one of --watch-namespaces team-a`},
	} {
		_, err := parse(t, tc.args...).Complete()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: got %v, want an error with %q", tc.args, err, tc.want)
		}
	}
	// Every problem is named at once.
	_, err := parse(t, "--auth-mode=x", "--max-concurrent-operations=-2").Complete()
	if err == nil || !strings.Contains(err.Error(), "--auth-mode") || !strings.Contains(err.Error(), "--max-concurrent-operations") {
		t.Errorf("two problems: %v", err)
	}
}

func TestLeaderElectionNamespace(t *testing.T) {
	old := namespaceFile
	t.Cleanup(func() { namespaceFile = old })
	dir := t.TempDir()

	if ns, err := leaderElectionNamespace("from-flag"); err != nil || ns != "from-flag" {
		t.Errorf("flag: %q, %v", ns, err)
	}
	namespaceFile = filepath.Join(dir, "missing")
	if _, err := leaderElectionNamespace(""); err == nil || !strings.Contains(err.Error(), "--leader-election-namespace") {
		t.Errorf("outside a pod: %v", err)
	}
	namespaceFile = filepath.Join(dir, "namespace")
	if err := os.WriteFile(namespaceFile, []byte("meshi-system\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ns, err := leaderElectionNamespace(""); err != nil || ns != "meshi-system" {
		t.Errorf("in a pod: %q, %v", ns, err)
	}
	if err := os.WriteFile(namespaceFile, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := leaderElectionNamespace(""); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("empty namespace file: %v", err)
	}
}

func TestUIFS(t *testing.T) {
	embedded, err := uiFS("")
	if err != nil || embedded == nil {
		t.Fatalf("embedded: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	fsys, err := uiFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := fs.ReadFile(fsys, "index.html"); err != nil || string(b) != "<!doctype html>" {
		t.Errorf("--ui-dir: %q, %v", b, err)
	}
	if _, err := uiFS(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "--ui-dir") {
		t.Errorf("missing directory: %v", err)
	}
	if _, err := uiFS(filepath.Join(dir, "index.html")); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a file: %v", err)
	}
}
