// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ofzhur/meshi/internal/version"
)

// TestRunRepeatsNoPassword: whoever starts meshi with the URL of a database
// where it does not belong hears what to do, and the journal has nothing of it.
func TestRunRepeatsNoPassword(t *testing.T) {
	t.Setenv("KUBECONFIG", "/dev/null")
	before := settingsFile
	settingsFile = filepath.Join(t.TempDir(), "meshi.env")
	defer func() { settingsFile = before }()
	const url, keys = "postgres://meshi:Planted-7@db.example.com/meshi", "--database-key-file=/k"
	for _, tc := range []struct {
		variable string
		args     []string
		want     string
	}{
		{"", []string{url}, "meshi: there is an argument that is no command (meshi help lists them). It is not repeated here, as a password may be in it. The URL of a database goes into $MESHI_DATABASE, or without the password right behind --database="},
		{"", []string{keys, url}, "meshi: there is an argument that it does not take. It is not repeated here"},
		{"", []string{keys, url, "token", "show", "admin"}, "meshi: there is an argument that it does not take. It is not repeated here"},
		{"", []string{"--database", "postgres://meshi:x", "Planted-7@db.example.com/meshi", keys}, "meshi: there is an argument that it does not take. It is not repeated here"},
		{"", []string{"--database=postgres://meshi@db.example.com/meshi", keys, "meshi:Planted-7@db.example.com/meshi"}, "meshi: there is an argument that it does not take. It is not repeated here"},
		{"", []string{"---database=" + url}, "meshi: there is a flag, or a value of one, that it does not take. It is not repeated here"},
		{"", []string{"-" + url + "?sslmode=disable"}, "meshi: there is a flag, or a value of one, that it does not take."},
		{"", []string{"--leader-elect=" + url}, "meshi: there is a flag, or a value of one, that it does not take."},
		{"", []string{"--default-sync-interval=" + url}, "meshi: there is a flag, or a value of one, that it does not take."},
		{"", []string{"--database-key-file=" + url}, "meshi: --database-key-file has the URL of a database, which is not repeated here"},
		{"", []string{"--auth-mode=" + url}, "meshi: --auth-mode has the URL of a database, which is not repeated here"},
		{"", []string{"--database=" + url, keys}, "meshi: --database has a password in it"},
		{"", []string{"--database=sqlite:" + url}, "meshi: --database has a URL behind sqlite:, which is for a file"},
		{"sqlite:" + url, nil, "meshi: $MESHI_DATABASE has a URL behind sqlite:, which is for a file: for a database on a PostgreSQL server leave that word out"},
		{"postgre://meshi:Planted-7@db.example.com/meshi", nil, "meshi: $MESHI_DATABASE must be sqlite:<file>"},
		{"postgres://meshi@db.example.com/meshi", []string{keys, "--database-password-file=Planted-7"}, "--database-password-file names no file that is there: write its whole path"},
	} {
		t.Setenv("MESHI_DATABASE", tc.variable)
		var stdout, stderr bytes.Buffer
		code := run(tc.args, strings.NewReader(""), &stdout, &stderr)
		if code == 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q %q: the code %d and\n%.600s\nwant\n%s", tc.variable, tc.args, code, &stderr, tc.want)
		}
		if strings.Contains(stdout.String()+stderr.String(), "Planted-7") {
			t.Errorf("%q %q: the password comes out:\n%.600s", tc.variable, tc.args, &stderr)
		}
	}
}

func TestRunFlags(t *testing.T) {
	// Should meshi take a flag here that it must refuse, it does not go on
	// to the tester's own cluster or database, nor to the meshi that a
	// package has installed.
	t.Setenv("KUBECONFIG", "/dev/null")
	t.Setenv("MESHI_DATABASE", "")
	before := settingsFile
	settingsFile = filepath.Join(t.TempDir(), "meshi.env")
	defer func() { settingsFile = before }()
	for _, tc := range []struct {
		name     string
		args     []string
		code     int
		stdout   string
		stderrIn string
	}{
		{"version", []string{"--version"}, 0, version.Version + "\n", ""},
		{"help", []string{"-h"}, 0, "", "-watch-namespaces"},
		{"help names the zap flags", []string{"-h"}, 0, "", "-zap-log-level"},
		{"help names kubeconfig", []string{"-h"}, 0, "", "-kubeconfig"},
		{"unknown flag", []string{"--no-such-flag"}, 2, "", "flag provided but not defined: -no-such-flag"},
		{"arguments", []string{"serve"}, 2, "", "unexpected arguments: [serve]"},
		{"arguments after flags", []string{"--auth-mode=none", "serve"}, 2, "", "unexpected arguments: [serve]\n"},
		{"an empty argument", []string{""}, 2, "", "unexpected arguments: []"},
		{"help explains the commands", []string{"-h"}, 0, "", "meshi help lists them"},
		{"version as a command", []string{"version"}, 0, version.Version + "\n", ""},
		{"a command after flags", []string{"--database=sqlite:meshi.db", "token", "show", "admin"}, 2, "", "The flags go after the command"},
		{"a command without a database", []string{"token", "show", "admin"}, 2, "", "neither --database nor $MESHI_DATABASE nor /etc/meshi/meshi.env names one. On Kubernetes, do the same with:\n  kubectl "},
		{"a command with a flag of the server", []string{"token", "show", "admin", "--leader-elect"}, 2, "", "flag provided but not defined: -leader-elect"},
		{"bad option", []string{"--auth-mode=basic"}, 2, "", `--auth-mode "basic": use token or none`},
		{"bad interval", []string{"--default-sync-interval=10s"}, 2, "", "--default-sync-interval 10s is shorter than 1m0s"},
		{"help names the auth config", []string{"-h"}, 0, "", "-auth-config"},
		{"help names the allowed hosts", []string{"-h"}, 0, "", "-allowed-hosts"},
		{"help names the trusted proxies", []string{"-h"}, 0, "", "-trusted-proxies"},
		{"help names the proxy user header", []string{"-h"}, 0, "", "-proxy-user-header"},
		{"help names the system namespace", []string{"-h"}, 0, "", "-system-namespace"},
		{"help explains sign-in", []string{"-h"}, 0, "", "when it sets\npublicURL, people also sign in"},
		{"help names the database", []string{"-h"}, 0, "", "-database-key-file"},
		{"help explains the database", []string{"-h"}, 0, "", "With --database sqlite:<file> it needs no Kubernetes"},
		{"help explains a server", []string{"-h"}, 0, "", "With --database postgres://<role>@<host>/<database> it keeps everything there"},
		{"a database of another kind", []string{"--database=mysql://db.example.com/meshi"}, 2, "", "--database must be sqlite:<file>"},
		{"a server without a key file", []string{"--database=postgres://db.example.com/meshi"}, 2, "", "a database on a PostgreSQL server needs --database-key-file"},
		{"a server and leader election", []string{"--database=postgres://db.example.com/meshi", "--database-key-file=/k", "--leader-elect"}, 2, "", "--leader-elect and --leader-election-namespace do not go with this database"},
		{"an empty database", []string{"--database="}, 2, "", "--database is empty"},
		{"a database without a file", []string{"--database=sqlite:"}, 2, "", "--database names no file"},
		{"a database and a kubeconfig", []string{"--database=sqlite:meshi.db", "--kubeconfig=/dev/null"}, 2, "", "--kubeconfig does not go with --database"},
		{"a database and leader election", []string{"--database=sqlite:meshi.db", "--leader-elect"}, 2, "", "--leader-elect does not go with --database"},
		{"a key file without a database", []string{"--database-key-file=meshi.db.key"}, 2, "", "--database-key-file"},
		{"bad allowed host", []string{"--allowed-hosts=https://meshi.example.com"}, 2, "", "--allowed-hosts: allowed host"},
		{"bad trusted proxy", []string{"--trusted-proxies=10.0.0.0/40"}, 2, "", "--trusted-proxies: trusted proxy"},
		{"proxy user header in auth mode token", []string{"--proxy-user-header=X-Forwarded-User"}, 2, "", "needs --auth-mode none"},
		{"bad system namespace", []string{"--system-namespace=Meshi"}, 2, "", `--system-namespace: "Meshi" is not a namespace name`},
		{"no tokens without auth config", []string{"--tokens-dir="}, 2, "", "it may be empty only with --auth-config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.args, strings.NewReader(""), &stdout, &stderr)
			if code != tc.code {
				t.Errorf("exit code %d, want %d (stderr: %s)", code, tc.code, stderr.String())
			}
			if tc.stdout != "" && stdout.String() != tc.stdout {
				t.Errorf("stdout %q, want %q", stdout.String(), tc.stdout)
			}
			if tc.stderrIn != "" && !strings.Contains(stderr.String(), tc.stderrIn) {
				t.Errorf("stderr does not have %q:\n%s", tc.stderrIn, stderr.String())
			}
		})
	}
}
